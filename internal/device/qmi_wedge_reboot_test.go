package device

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/yibaiba/hideck/internal/config"
)

func TestQMIErrorIndicatesModemQMIReset(t *testing.T) {
	cases := []struct {
		msg  string
		want bool
	}{
		{"QMI: read failed: EOF", true},
		{"connection closed", true},
		{"read failed: connection reset by peer", true},
		{"write failed: broken pipe", true},
		{"", false},
		{"allocate client ID request failed after retries: context deadline exceeded", false},
		{"no such device", false},
	}
	for _, tc := range cases {
		if got := qmiErrorIndicatesModemQMIReset(tc.msg); got != tc.want {
			t.Fatalf("qmiErrorIndicatesModemQMIReset(%q)=%v want %v", tc.msg, got, tc.want)
		}
	}
}

// 两条升级路径必须互斥：「CTL 失步」走连续失败计数后的 AT 复位，「模组自己
// 重启了 QMI 栈」走 qmiResetStreak 快速升级；同一个错误不能同时命中两边。
func TestModemQMIResetAndCTLWedgeClassifiersAreDisjoint(t *testing.T) {
	for _, msg := range []string{
		"QMI: read failed: EOF",
		"connection closed",
		"write failed: write unix @->@qmi-proxy: write: broken pipe",
		"allocate client ID request failed after retries: context deadline exceeded",
		"CTL GET_VERSION_INFO 请求失败: context deadline exceeded",
		"QMI 服务未就绪: DMS",
	} {
		if qmiErrorIndicatesModemQMIReset(msg) && qmiErrorIndicatesCTLWedged(msg) {
			t.Fatalf("%q 同时命中两类判据", msg)
		}
	}
}

func TestQMIWedgeRebootTolerable(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil means the command was accepted", nil, true},
		{"port closed while rebooting", errors.New("read failed: EOF"), true},
		{"timeout waiting for the reply", errors.New("context deadline exceeded"), true},
		{"node disappeared", errors.New("open /dev/ttyUSB2: no such file or directory"), true},
		{"permission denied is not tolerable", os.ErrPermission, false},
		{"invalid command is not tolerable", errors.New("AT command rejected"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := qmiWedgeRebootTolerable(tc.err); got != tc.want {
				t.Fatalf("qmiWedgeRebootTolerable(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// 连续失败没到阈值、或错误不属于 CTL 失步时，绝不能去复位模组。
func TestMaybeRebootModemForWedgedQMIStaysBelowThreshold(t *testing.T) {
	pool := &Pool{}
	worker := &Worker{ID: "wwan0", Config: config.DeviceConfig{USBPath: "1-1", ATPort: "/dev/ttyUSB2"}}
	wedged := errors.New("allocate client ID request failed after retries: context deadline exceeded")

	streak := qmiWedgeRebootAfter - 1
	if pool.maybeRebootModemForWedgedQMI(worker, wedged, &streak) {
		t.Fatal("阈值之前不应复位模组")
	}

	streak = qmiWedgeRebootAfter
	if pool.maybeRebootModemForWedgedQMI(worker, errors.New("some other failure"), &streak) {
		t.Fatal("非 CTL 失步的错误不应复位模组")
	}

	if pool.maybeRebootModemForWedgedQMI(nil, wedged, &streak) {
		t.Fatal("worker 为 nil 时不应动作")
	}
	if pool.maybeRebootModemForWedgedQMI(worker, nil, &streak) {
		t.Fatal("没有错误时不应动作")
	}
}

// 冷却状态挂在 Pool 上而不是 Worker 上：复位之后 Worker 会被重建，冷却必须
// 跟着 USB 路径走（与 qmiUSBUnsticks 同理）。
func TestModemPostResetWindowFollowsUSBPath(t *testing.T) {
	pool := &Pool{}
	if pool.modemPostResetWithin("1-1", time.Minute) {
		t.Fatal("没复位过就不该命中窗口")
	}
	pool.markModemPostReset("1-1")
	if !pool.modemPostResetWithin("1-1", time.Minute) {
		t.Fatal("刚复位过应命中窗口")
	}
	if pool.modemPostResetWithin("1-2", time.Minute) {
		t.Fatal("窗口只属于该 USB 路径")
	}
	if pool.modemPostResetWithin("1-1", 0) {
		t.Fatal("窗口为 0 表示不启用")
	}
	pool.markModemPostReset("")   // 空路径应被忽略
	pool.markModemPostReset("  ") // 同上
}

func TestQMIWedgeRebootCooldownIsPerUSBPath(t *testing.T) {
	pool := &Pool{}
	worker := &Worker{ID: "wwan0", Config: config.DeviceConfig{USBPath: "1-1"}}
	if pool.qmiWedgeRebootOnCooldown(worker) {
		t.Fatal("第一次复位之前不应处于冷却")
	}
	pool.recordQMIWedgeReboot(worker)
	if !pool.qmiWedgeRebootOnCooldown(worker) {
		t.Fatal("刚复位过应处于冷却")
	}
	other := &Worker{ID: "wwan1", Config: config.DeviceConfig{USBPath: "1-2"}}
	if pool.qmiWedgeRebootOnCooldown(other) {
		t.Fatal("冷却只属于该 USB 路径")
	}
	// 冷却窗内重复触发只记一条日志。
	pool.recordQMIWedgeReboot(worker)
	if got := pool.qmiWedgeReboots["1-1"].reboots; got != 2 {
		t.Fatalf("reboots = %d, want 2", got)
	}
}

func TestUSBResetIsPermissionError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"os.ErrPermission", os.ErrPermission, true},
		{"wrapped path error", &os.PathError{Op: "open", Path: "/sys/x", Err: os.ErrPermission}, true},
		{"message permission denied", errors.New("write /sys/bus/usb/devices/1-1/authorized: permission denied"), true},
		{"message operation not permitted", errors.New("operation not permitted"), true},
		{"unrelated error", errors.New("no such device"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := usbResetIsPermissionError(tc.err); got != tc.want {
				t.Fatalf("usbResetIsPermissionError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// 没有写 sysfs authorized 的权限时，USB 控制面复位要立刻报「走不通」，
// 让调用方升级到 AT 复位，而不是在冷却窗里反复重试。
func TestResetWorkerUSBModemReportsMissingPrivilege(t *testing.T) {
	orig := usbResetPrivilegedFn
	usbResetPrivilegedFn = func() bool { return false }
	t.Cleanup(func() { usbResetPrivilegedFn = orig })

	pool := &Pool{}
	worker := &Worker{ID: "wwan0", Config: config.DeviceConfig{USBPath: "1-1", ControlDevice: "/dev/cdc-wdm0"}}
	err := pool.resetWorkerUSBModem(worker)
	if !errors.Is(err, errUSBResetNeedsRoot) {
		t.Fatalf("resetWorkerUSBModem() error = %v, want errUSBResetNeedsRoot", err)
	}

	// maybeUnstickWedgedQMI 应把连续失败计数推到 AT 复位的阈值。
	// 让连续失败计数达到 USB 复位的阈值，才能走到 resetWorkerUSBModem。
	streak := qmiCTLWedgeUnstickAfter - 1
	worker.Config.ATPort = "/dev/ttyUSB2"
	stubLiveATPortProbe(t, map[string]bool{"/dev/ttyUSB2": true}, nil)
	if pool.maybeUnstickWedgedQMI(worker,
		errors.New("allocate client ID request failed after retries: context deadline exceeded"), &streak) {
		t.Fatal("USB 复位不可用时不应报告成功")
	}
	if streak < qmiWedgeRebootAfter {
		t.Fatalf("streak = %d, want at least %d so the next round escalates to an AT reset",
			streak, qmiWedgeRebootAfter)
	}
}
