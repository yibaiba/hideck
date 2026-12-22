package device

import (
	"errors"
	"testing"

	"github.com/yibaiba/hideck/internal/config"
)

// stubLiveATPortProbe 替换端口探测函数：live 里列出的端口算「能应答 AT」，
// calls 记录探测顺序与次数。
func stubLiveATPortProbe(t *testing.T, live map[string]bool, calls *[]string) {
	t.Helper()
	orig := liveATPortProbeFn
	liveATPortProbeFn = func(port string) bool {
		if calls != nil {
			*calls = append(*calls, port)
		}
		return live[port]
	}
	t.Cleanup(func() { liveATPortProbeFn = orig })
}

// 主 AT 口被打哑后必须能在本设备的其它端口里继续工作，否则开机就绪探测、
// 射频控制与模组复位会永远失败（见 at_port_live.go）。
func TestLiveATPortFallsBackToAnotherPortOfTheSameDevice(t *testing.T) {
	var calls []string
	stubLiveATPortProbe(t, map[string]bool{"/dev/ttyUSB3": true}, &calls)
	worker := &Worker{ID: "wwan0", Config: config.DeviceConfig{
		USBPath:    "1-1",
		ATPort:     "/dev/ttyUSB2",
		ManagePort: "/dev/ttyUSB3",
	}}

	if got := worker.liveATPort(); got != "/dev/ttyUSB3" {
		t.Fatalf("liveATPort() = %q, want /dev/ttyUSB3 (calls=%v)", got, calls)
	}

	// 结果在 TTL 内缓存：不要每条 AT 指令都重新开一遍串口。
	probed := len(calls)
	if got := worker.liveATPort(); got != "/dev/ttyUSB3" {
		t.Fatalf("cached liveATPort() = %q, want /dev/ttyUSB3", got)
	}
	if len(calls) != probed {
		t.Fatalf("liveATPort() re-probed inside the TTL: %v", calls)
	}

	// 缓存失效后可以重新探测（例如备用口也哑了）。
	worker.forgetLiveATPort()
	if got := worker.liveATPort(); got != "/dev/ttyUSB3" {
		t.Fatalf("liveATPort() after forget = %q, want /dev/ttyUSB3", got)
	}
	if len(calls) == probed {
		t.Fatal("forgetLiveATPort() 之后应重新探测")
	}
}

func TestLiveATPortEmptyWhenNoCandidateAnswers(t *testing.T) {
	var calls []string
	stubLiveATPortProbe(t, nil, &calls)
	worker := &Worker{ID: "wwan0", Config: config.DeviceConfig{ATPort: "/dev/ttyUSB2"}}

	if got := worker.liveATPort(); got != "" {
		t.Fatalf("liveATPort() = %q, want empty", got)
	}
	if len(calls) == 0 {
		t.Fatal("候选口一个都没有探测")
	}
}

func TestLiveATPortNilWorker(t *testing.T) {
	var worker *Worker
	if got := worker.liveATPort(); got != "" {
		t.Fatalf("liveATPort() = %q, want empty", got)
	}
	worker.forgetLiveATPort() // 不应该 panic
}

// 一个端口都探测不到时，AT 交互要以 ErrATUnavailable 失败，好让调用方区分
// 「模组 AT 层不可用」和其它错误。
func TestExecuteATOnLivePortWithoutAnyLivePort(t *testing.T) {
	stubLiveATPortProbe(t, nil, nil)
	pool := &Pool{}
	worker := &Worker{ID: "wwan0", Config: config.DeviceConfig{ATPort: "/dev/ttyUSB2"}}

	_, err := pool.executeATOnLivePort(nil, worker, ATRequest{Command: "AT+CPIN?", Timeout: liveATPortProbeTimeout})
	if err == nil {
		t.Fatal("expected an error when no AT port answers")
	}
	if !errors.Is(err, ErrATUnavailable) {
		t.Fatalf("error = %v, want ErrATUnavailable", err)
	}
}
