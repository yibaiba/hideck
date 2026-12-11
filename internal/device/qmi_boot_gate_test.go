package device

import (
	"os"
	"testing"
	"time"

	"github.com/yibaiba/hideck/internal/config"
)

// AT+CPIN? 的应答归类：只有 SIM 仍在初始化或 AT 层还没起来才算「没就绪」。
func TestClassifyCPINForBootGate(t *testing.T) {
	cases := []struct {
		response  string
		wantState string
		wantReady bool
	}{
		{"\r\n+CPIN: READY\r\n\r\nOK\r\n", "sim_ready", true},
		{"+CPIN: SIM PIN", "sim_locked", true},
		{"+CPIN: SIM PUK", "sim_locked", true},
		{"+CPIN: PH-SIM PIN", "sim_locked", true},
		{"+CPIN: NOT READY", "sim_not_ready", false},
		{"\r\n+CME ERROR: 10\r\n", "sim_absent", true},
		{"\r\n+CME ERROR: 13\r\n", "sim_absent", true},
		{"\r\n+CME ERROR: 15\r\n", "sim_absent", true},
		{"NO SIM", "sim_absent", true},
		{"\r\nERROR\r\n", "at_not_ready", false},
		{"", "at_not_ready", false},
	}
	for _, tc := range cases {
		t.Run(tc.wantState+"_"+tc.response, func(t *testing.T) {
			state, ready := classifyCPINForBootGate(tc.response)
			if state != tc.wantState || ready != tc.wantReady {
				t.Fatalf("classifyCPINForBootGate(%q) = %q,%v want %q,%v",
					tc.response, state, ready, tc.wantState, tc.wantReady)
			}
		})
	}
}

type fakeFileInfo struct {
	os.FileInfo
	modTime time.Time
}

func (f fakeFileInfo) ModTime() time.Time { return f.modTime }

func stubBootGateStat(t *testing.T, modTime time.Time, err error) {
	t.Helper()
	orig := qmiBootGateStatFn
	qmiBootGateStatFn = func(string) (os.FileInfo, error) {
		if err != nil {
			return nil, err
		}
		return fakeFileInfo{modTime: modTime}, nil
	}
	t.Cleanup(func() { qmiBootGateStatFn = orig })
}

// 稳定窗口只在「模组刚枚举出来」时启用：只是重启 hideck 的话不应该再等一遍。
func TestQMIBootGateNeedsSettleWindow(t *testing.T) {
	pool := &Pool{}
	worker := &Worker{ID: "wwan0", Config: config.DeviceConfig{ControlDevice: "/dev/cdc-wdm0"}}
	window := 60 * time.Second

	t.Run("fresh node needs settling", func(t *testing.T) {
		stubBootGateStat(t, time.Now().Add(-5*time.Second), nil)
		if !pool.qmiBootGateNeedsSettleWindow(worker, window) {
			t.Fatal("刚枚举出来的控制口应需要稳定窗口")
		}
	})

	t.Run("old node skips settling", func(t *testing.T) {
		stubBootGateStat(t, time.Now().Add(-10*time.Minute), nil)
		if pool.qmiBootGateNeedsSettleWindow(worker, window) {
			t.Fatal("早就存在的控制口不应再等稳定窗口")
		}
	})

	t.Run("unreadable node skips settling", func(t *testing.T) {
		stubBootGateStat(t, time.Time{}, os.ErrNotExist)
		if pool.qmiBootGateNeedsSettleWindow(worker, window) {
			t.Fatal("节点取不到时应保持原有行为（不等）")
		}
	})

	t.Run("mtime in the future skips settling", func(t *testing.T) {
		stubBootGateStat(t, time.Now().Add(time.Hour), nil)
		if pool.qmiBootGateNeedsSettleWindow(worker, window) {
			t.Fatal("mtime 异常时应保持原有行为（不等）")
		}
	})

	t.Run("no control device skips settling", func(t *testing.T) {
		stubBootGateStat(t, time.Now(), nil)
		if pool.qmiBootGateNeedsSettleWindow(&Worker{ID: "mbim0"}, window) {
			t.Fatal("没有控制口的设备无从判断，不应等待")
		}
	})

	t.Run("zero window skips settling", func(t *testing.T) {
		stubBootGateStat(t, time.Now(), nil)
		if pool.qmiBootGateNeedsSettleWindow(worker, 0) {
			t.Fatal("窗口为 0 表示完全不等")
		}
	})
}
