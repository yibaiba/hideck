package device

import (
	"os"
	"path/filepath"
	"testing"
)

func wwanMBIMFixture(t *testing.T, nodes ...string) wwanDiscoveryPaths {
	t.Helper()
	root := t.TempDir()
	paths := wwanDiscoveryPaths{devDir: filepath.Join(root, "dev"), classDir: filepath.Join(root, "class", "wwan")}
	for _, path := range []string{paths.devDir, paths.classDir} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, node := range nodes {
		if err := os.WriteFile(filepath.Join(paths.devDir, node), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return paths
}

func TestWWANMBIMDiscoveryUsesMappedPortsAndRealSessionZeroInterface(t *testing.T) {
	paths := wwanMBIMFixture(t, "wwan0mbim0", "wwan0at0", "wwan1qmi0", "wwan1at0", "wwan0qcdm0")
	physical := filepath.Join(t.TempDir(), "0000:01:00.0")
	parent := filepath.Join(physical, "wwan", "wwan0")
	for _, name := range []string{"wwan0-0", "wwan0-1"} {
		if err := os.MkdirAll(filepath.Join(parent, "net", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		filepath.Join(paths.classDir, "wwan0"): parent,
		filepath.Join(parent, "device"):        physical,
		filepath.Join(physical, "driver"):      "/sys/bus/pci/drivers/iosm",
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	devices, err := discoverWWANMBIMDevicesAt(paths)
	if err != nil || len(devices) != 1 {
		t.Fatalf("PCIe MBIM discovery: devices=%+v err=%v", devices, err)
	}
	device := devices[0]
	if device.Mode != "mbim" || device.TransportType != "mbim" || device.DriverName != "iosm" || !device.NetworkCapable {
		t.Fatalf("wrong control protocol: %+v", device)
	}
	if device.ControlPath != filepath.Join(paths.devDir, "wwan0mbim0") || device.NetInterface != "wwan0-0" {
		t.Fatalf("wrong MBIM control/data pairing: %+v", device)
	}
	if device.ATPort != filepath.Join(paths.devDir, "wwan0at0") || len(device.ATPorts) != 1 || device.IMEI != "" {
		t.Fatalf("scan invented identity or borrowed another modem's AT port: %+v", device)
	}
	qmi, err := discoverWWANQMIDevicesFromDev(paths.devDir)
	if err != nil || len(qmi) != 1 || qmi[0].ControlPath != filepath.Join(paths.devDir, "wwan1qmi0") {
		t.Fatalf("MBIM port leaked into QMI discovery: %+v %v", qmi, err)
	}
}

func TestWWANMBIMDiscoveryWithoutOptionalATOrNICDoesNotInventThem(t *testing.T) {
	paths := wwanMBIMFixture(t, "wwan0mbim0", "wwan1mbim0", "wwan2at0", "wwan0mbimbad")
	if err := os.RemoveAll(paths.classDir); err != nil {
		t.Fatal(err)
	}
	devices, err := discoverWWANMBIMDevicesAt(paths)
	if err != nil || len(devices) != 2 {
		t.Fatalf("mapped MBIM devices were lost without optional sysfs: %+v %v", devices, err)
	}
	for _, device := range devices {
		if device.ATPort != "" || len(device.ATPorts) != 0 || device.NetInterface != "" || device.USBPath != "" || device.IMEI != "" {
			t.Fatalf("discovery fabricated an attachment: %+v", device)
		}
	}
	if devices[0].DiscoveryKey() == devices[1].DiscoveryKey() {
		t.Fatal("control-only devices collapsed into one row")
	}
}

func TestWWANMBIMDiscoveryDoesNotUseAnotherDataSession(t *testing.T) {
	paths := wwanMBIMFixture(t, "wwan0mbim0")
	if err := os.MkdirAll(filepath.Join(paths.classDir, "wwan0", "net", "wwan0-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	devices, err := discoverWWANMBIMDevicesAt(paths)
	if err != nil || len(devices) != 1 || devices[0].NetInterface != "" {
		t.Fatalf("session 1 was presented as the session-0 data path: %+v %v", devices, err)
	}
}

func TestWWANMBIMDiscoveryReportsFilesystemFailure(t *testing.T) {
	paths := wwanMBIMFixture(t, "wwan0mbim0")
	if err := os.WriteFile(filepath.Join(paths.classDir, "wwan0"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := discoverWWANMBIMDevicesAt(paths); err == nil {
		t.Fatal("invalid sysfs topology was silently accepted")
	}
	paths.devDir = filepath.Join(t.TempDir(), "missing")
	if _, err := discoverWWANMBIMDevicesAt(paths); err == nil {
		t.Fatal("unreadable device directory was hidden")
	}
}

func TestWWANMBIMDiscoveryIntegratesWithTheCompatibleList(t *testing.T) {
	paths := wwanMBIMFixture(t, "wwan0mbim0")
	previous := discoverFallbackModemsFn
	t.Cleanup(func() { discoverFallbackModemsFn = previous })
	discoverFallbackModemsFn = func() ([]CompatibleModem, error) { return discoverWWANMBIMDevicesAt(paths) }
	devices, err := DiscoverCompatibleModemsFromQMI(nil)
	if err != nil || len(devices) != 1 || devices[0].Mode != "mbim" {
		t.Fatalf("compatible discovery still required QMI hardware: %+v %v", devices, err)
	}
}
