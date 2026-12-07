package api

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/pcsc"
)

func TestDiscoveredWWANMBIMUsesProtocolIdentityWithoutAT(t *testing.T) {
	path := writeDeviceMgmtDiscoveryConfig(t, "server:\n  port: \":7575\"\ndevices: []")
	if err := config.InitGlobalManager(path); err != nil {
		t.Fatal(err)
	}
	restoreDiscoveryStubs(t)
	discoverQMIForMgmtFn = func() ([]device.QMIDevice, error) { return nil, nil }
	discoverPCSCReadersForMgmtFn = func(context.Context) ([]pcsc.Reader, error) { return nil, nil }
	discoverCompatibleModemsFromQMIFn = func([]device.QMIDevice) ([]device.CompatibleModem, error) {
		return []device.CompatibleModem{
			{ControlPath: "/dev/wwan0mbim0", Mode: "mbim", TransportType: "mbim", NetworkCapable: true},
			{ControlPath: "/dev/wwan1mbim0", NetInterface: "wwan1", Mode: "mbim", TransportType: "mbim", NetworkCapable: true},
		}, nil
	}
	enrichDiscoveredCompatibleModemFn = func(modem device.CompatibleModem, options device.CompatibleModemEnrichOptions) (device.CompatibleModem, string) {
		if options.EnableQMIIMEIProbe {
			t.Error("management discovery requested QMI on a WWAN MBIM endpoint")
		}
		return modem, ""
	}
	var probes atomic.Int32
	probeIMEIViaMBIMForMgmtFn = func(control string) (string, error) {
		probes.Add(1)
		switch control {
		case "/dev/wwan0mbim0":
			return "111111111111111", nil
		case "/dev/wwan1mbim0":
			return "222222222222222", nil
		default:
			return "", fmt.Errorf("unexpected control %q", control)
		}
	}
	server := &Server{pool: device.NewPool(&config.Config{}), configPath: path}
	static := requestDiscoveredDevicesWithQuery(t, server, "")
	if len(static.Devices) != 2 || probes.Load() != 0 || static.Devices[0].DiscoveryKey == static.Devices[1].DiscoveryKey {
		t.Fatalf("static scan probed hardware or collapsed devices: %+v probes=%d", static.Devices, probes.Load())
	}
	live := requestDiscoveredDevices(t, server)
	if len(live.Devices) != 2 || probes.Load() != 2 {
		t.Fatalf("MBIM identity was not queried on request: %+v probes=%d", live.Devices, probes.Load())
	}
	for _, modem := range live.Devices {
		if modem.IMEI == "" || modem.Mode != "mbim" || modem.Degraded || modem.ATPort != "" {
			t.Fatalf("valid MBIM control was rejected without AT: %+v", modem)
		}
	}
}
