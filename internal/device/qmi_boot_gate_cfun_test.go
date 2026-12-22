package device

import (
	"testing"

	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/config"
)

func TestBootGateRadioExpectedOff(t *testing.T) {
	if bootGateRadioExpectedOff(nil) {
		t.Fatal("nil worker must not expect radio off")
	}
	cases := []struct {
		name string
		cfg  config.DeviceConfig
		flag bool
		want bool
	}{
		{"default online", config.DeviceConfig{}, false, false},
		{"connect hold rf", config.DeviceConfig{ConnectHoldRF: true}, false, true},
		{"airplane policy", config.DeviceConfig{AirplaneEnabled: true}, false, true},
		{"runtime suppressed flag", config.DeviceConfig{}, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := &Worker{Config: tc.cfg}
			if tc.flag {
				w.setCellularRadioSuppressed(true)
			}
			if got := bootGateRadioExpectedOff(w); got != tc.want {
				t.Fatalf("bootGateRadioExpectedOff() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestBootGateCFUNConverged(t *testing.T) {
	online := &Worker{Config: config.DeviceConfig{}}
	holdRF := &Worker{Config: config.DeviceConfig{ConnectHoldRF: true}}
	airplane := &Worker{Config: config.DeviceConfig{AirplaneEnabled: true}}

	cases := []struct {
		name string
		w    *Worker
		cfun int
		want bool
	}{
		// 期望在线：只有 CFUN=1 收敛。
		{"online cfun1", online, int(backend.ModeOnline), true},
		{"online cfun0 not converged", online, int(backend.ModeLowPower), false},
		{"online cfun4 not converged", online, int(backend.ModeRFOff), false},
		// 期望射频关（connect_hold_rf）：CFUN=4 与降级的 CFUN=0 都收敛，
		// 但 CFUN=1（还没扣下去）不算收敛。
		{"holdrf cfun4", holdRF, int(backend.ModeRFOff), true},
		{"holdrf cfun0 lowpower fallback", holdRF, int(backend.ModeLowPower), true},
		{"holdrf cfun1 not yet held", holdRF, int(backend.ModeOnline), false},
		// 飞行策略同样认射频关。
		{"airplane cfun4", airplane, int(backend.ModeRFOff), true},
		{"airplane cfun1 not converged", airplane, int(backend.ModeOnline), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := bootGateCFUNConverged(tc.w, tc.cfun); got != tc.want {
				t.Fatalf("bootGateCFUNConverged(cfun=%d) = %v, want %v", tc.cfun, got, tc.want)
			}
		})
	}
}
