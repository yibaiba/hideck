package device

import (
	"testing"
	"time"

	"github.com/yibaiba/hideck/internal/config"
)

func stubModemUSBIdentity(t *testing.T, vendor, product string) {
	t.Helper()
	orig := modemUSBIdentityFn
	modemUSBIdentityFn = func(string) (string, string) { return vendor, product }
	t.Cleanup(func() { modemUSBIdentityFn = orig })
}

func TestModemIsSlowBoot(t *testing.T) {
	cases := []struct {
		name    string
		vendor  string
		product string
		want    bool
	}{
		{"dji factory id", "2ca3", "dji cellular dongle", true},
		{"quectel id with qdc507 product", "2c7c", "eg25g-qdc507", true},
		{"ig830 product", "2c7c", "ig830", true},
		{"plain ec25 same usb id", "2c7c", "ec25", false},
		{"plain ec20", "2c7c", "ec20", false},
		{"unknown modem", "1234", "some modem", false},
		{"no identity", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubModemUSBIdentity(t, tc.vendor, tc.product)
			if got := modemIsSlowBoot("/sys/bus/usb/devices/1-1"); got != tc.want {
				t.Fatalf("modemIsSlowBoot() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestQMIBootGateSettleOverride(t *testing.T) {
	cases := []struct {
		raw   string
		want  time.Duration
		valid bool
	}{
		{"", 0, false},
		{"0", 0, true},
		{"30", 30 * time.Second, true},
		{"600", 600 * time.Second, true},
		{"601", 0, false},
		{"-5", 0, false},
		{"abc", 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.raw, func(t *testing.T) {
			t.Setenv(qmiBootGateSettleOverrideEnv, tc.raw)
			got, ok := qmiBootGateSettleOverride()
			if ok != tc.valid || got != tc.want {
				t.Fatalf("override(%q) = %v,%v want %v,%v", tc.raw, got, ok, tc.want, tc.valid)
			}
		})
	}
}

func TestQMIBootGateSettlePlanProfiles(t *testing.T) {
	worker := &Worker{Config: config.DeviceConfig{USBPath: "/sys/bus/usb/devices/1-1"}}
	pool := &Pool{}

	t.Run("generic modem uses short window", func(t *testing.T) {
		stubModemUSBIdentity(t, "2c7c", "ec20")
		window, profile := pool.qmiBootGateSettlePlan(worker)
		if window != qmiBootGateGenericSettleWindow || profile != "generic" {
			t.Fatalf("plan = %v,%v want %v,generic", window, profile, qmiBootGateGenericSettleWindow)
		}
	})

	t.Run("slow boot modem uses long window", func(t *testing.T) {
		stubModemUSBIdentity(t, "2c7c", "eg25g-qdc507")
		window, profile := pool.qmiBootGateSettlePlan(worker)
		if window != qmiBootGateSlowBootSettleWindow || profile != "slow-boot" {
			t.Fatalf("plan = %v,%v want %v,slow-boot", window, profile, qmiBootGateSlowBootSettleWindow)
		}
	})

	t.Run("override wins over profile", func(t *testing.T) {
		stubModemUSBIdentity(t, "2c7c", "eg25g-qdc507")
		t.Setenv(qmiBootGateSettleOverrideEnv, "5")
		window, profile := pool.qmiBootGateSettlePlan(worker)
		if window != 5*time.Second || profile != "override" {
			t.Fatalf("plan = %v,%v want 5s,override", window, profile)
		}
	})

	t.Run("override zero disables waiting", func(t *testing.T) {
		stubModemUSBIdentity(t, "2c7c", "eg25g-qdc507")
		t.Setenv(qmiBootGateSettleOverrideEnv, "0")
		window, _ := pool.qmiBootGateSettlePlan(worker)
		if window != 0 {
			t.Fatalf("plan window = %v, want 0", window)
		}
		if pool.qmiBootGateNeedsSettleWindow(worker, window) {
			t.Fatal("zero window must not require settling")
		}
	})

	t.Run("boot override does not affect post reset", func(t *testing.T) {
		stubModemUSBIdentity(t, "2c7c", "ec20")
		t.Setenv(qmiBootGateSettleOverrideEnv, "120")
		pool.markModemPostReset(worker.Config.USBPath)
		window, profile := pool.qmiBootGateSettlePlan(worker)
		// 冷启动覆盖值不再牵连复位后窗口；复位后走自己的画像默认（generic 10s）。
		if window != qmiBootGateGenericPostResetSettleWindow || profile != "generic" {
			t.Fatalf("plan = %v,%v want %v,generic", window, profile, qmiBootGateGenericPostResetSettleWindow)
		}
	})

	t.Run("reset override independent", func(t *testing.T) {
		stubModemUSBIdentity(t, "2c7c", "eg25g-qdc507")
		t.Setenv(qmiBootGateResetSettleOverrideEnv, "45")
		pool.markModemPostReset(worker.Config.USBPath)
		window, profile := pool.qmiBootGateSettlePlan(worker)
		if window != 45*time.Second || profile != "override" {
			t.Fatalf("plan = %v,%v want 45s,override", window, profile)
		}
	})

	t.Run("reset override zero disables post reset wait", func(t *testing.T) {
		stubModemUSBIdentity(t, "2c7c", "eg25g-qdc507")
		t.Setenv(qmiBootGateResetSettleOverrideEnv, "0")
		pool.markModemPostReset(worker.Config.USBPath)
		window, _ := pool.qmiBootGateSettlePlan(worker)
		if window != 0 {
			t.Fatalf("plan window = %v, want 0", window)
		}
	})

	t.Run("post reset generic short window", func(t *testing.T) {
		stubModemUSBIdentity(t, "2c7c", "ec20")
		pool.markModemPostReset(worker.Config.USBPath)
		window, profile := pool.qmiBootGateSettlePlan(worker)
		if window != qmiBootGateGenericPostResetSettleWindow || profile != "generic" {
			t.Fatalf("plan = %v,%v want %v,generic", window, profile, qmiBootGateGenericPostResetSettleWindow)
		}
	})
}
