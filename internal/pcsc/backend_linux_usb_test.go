//go:build linux

package pcsc

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type sysfsPort struct {
	controller, version, ports string
	bus                        int
}

// fakeSysfs lays out one reader (devnum 7) and its root hub the way the kernel does.
func fakeSysfs(t *testing.T, port sysfsPort) string {
	t.Helper()
	root := t.TempDir()
	bus := strconv.Itoa(port.bus)
	name := bus + "-" + port.ports
	for path, value := range map[string]string{
		"usb" + bus + "/busnum": bus, "usb" + bus + "/devnum": "1", "usb" + bus + "/devpath": "0",
		"usb" + bus + "/serial": port.controller, "usb" + bus + "/version": port.version,
		name + "/busnum": bus, name + "/devnum": "7", name + "/devpath": port.ports, name + "/version": " 1.10",
		name + "/idVendor": "2ce3", name + "/idProduct": "9563", name + "/product": "EMV Smartcard Reader",
	} {
		file := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(value+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func discoverPort(t *testing.T, port sysfsPort) Reader {
	t.Helper()
	previous := usbSysfsRoot
	usbSysfsRoot = fakeSysfs(t, port)
	defer func() { usbSysfsRoot = previous }()
	path, err := systemUSBPath(uint32(0x0020<<16 | port.bus<<8 | 7))
	if err != nil {
		t.Fatalf("reader was not found in sysfs: %+v: %v", port, err)
	}
	reader := Reader{Name: "Reader 00 00", USBPath: path}
	enrichUSBReader(&reader)
	return reader
}

func TestStableUSBPathSurvivesBusRenumbering(t *testing.T) {
	binding := Selector{USBPath: "0000:00:14.0/usb2/4", ReaderName: "Reader 02 00"}
	for _, bus := range []int{5, 4, 9, 1, 5} {
		reader := discoverPort(t, sysfsPort{controller: "0000:00:14.0", version: " 2.00", ports: "4", bus: bus})
		if reader.USBPath != strconv.Itoa(bus)+"-4" {
			t.Fatalf("bus %d: unexpected sysfs name %q", bus, reader.USBPath)
		}
		if _, ok := MatchReader([]Reader{reader}, binding); !ok {
			t.Fatalf("bus %d: binding lost, reader=%+v", bus, reader)
		}
		if reader.VendorID != "2ce3" || reader.ProductID != "9563" || reader.Product != "EMV Smartcard Reader" {
			t.Fatalf("bus %d: USB details were lost: %+v", bus, reader)
		}
	}
}

func TestStableUSBPathKeepsPortsApart(t *testing.T) {
	seen := map[string]sysfsPort{}
	for _, port := range []sysfsPort{
		{controller: "0000:00:14.0", version: " 2.00", ports: "4", bus: 1},
		{controller: "0000:00:14.0", version: " 3.10", ports: "4", bus: 2},
		{controller: "0000:03:00.0", version: " 2.00", ports: "4", bus: 3},
		{controller: "0000:00:14.0", version: " 2.00", ports: "4.2.1", bus: 1},
		{controller: "1e1c0000.xhci", version: " 2.00", ports: "4", bus: 1},
	} {
		path := discoverPort(t, port).StableUSBPath
		if other, ok := seen[path]; path == "" || ok {
			t.Fatalf("%+v and %+v share stable path %q", port, other, path)
		}
		seen[path] = port
	}
}

func TestStableUSBPathIsEmptyWhenTheControllerIsUnknown(t *testing.T) {
	for _, port := range []sysfsPort{
		{version: " 2.00", ports: "4", bus: 1},
		{controller: "0000:00:14.0", ports: "4", bus: 1},
		{controller: "xhci-hcd.0.auto", version: " 2.00", ports: "4", bus: 1},
	} {
		reader := discoverPort(t, port)
		if reader.StableUSBPath != "" || reader.USBPath != "1-4" || !strings.Contains(reader.PathError, strconv.Quote(port.controller)) {
			t.Fatalf("unreliable controller %+v: %+v", port, reader)
		}
	}
}

func TestReaderPathErrorTellsFailuresApart(t *testing.T) {
	previous := usbSysfsRoot
	defer func() { usbSysfsRoot = previous }()
	attribute := func(code, channel uint32) func(pcscLong, pcscDword, []byte, *pcscDword) pcscLong {
		return func(_ pcscLong, _ pcscDword, value []byte, length *pcscDword) pcscLong {
			binary.LittleEndian.PutUint32(value, channel)
			*length = 4
			return pcscLong(code)
		}
	}
	for want, test := range map[string]struct {
		connect   uint32
		getAttrib func(pcscLong, pcscDword, []byte, *pcscDword) pcscLong
		sysfs     string
	}{
		"direct=0x8010000B":            {connect: 0x8010000B},
		"result=0x80100022":            {getAttrib: attribute(0x80100022, 0)},
		"0x00010001 is not USB":        {getAttrib: attribute(0, 0x00010001)},
		"no such file or directory":    {getAttrib: attribute(0, 0x00200107), sysfs: "missing"},
		"no sysfs entry for USB bus 1": {getAttrib: attribute(0, 0x00200107)},
	} {
		usbSysfsRoot = filepath.Join(t.TempDir(), test.sysfs)
		api := &winscardAPI{
			connect: func(pcscLong, string, pcscDword, pcscDword, *pcscLong, *pcscDword) pcscLong {
				return pcscLong(test.connect)
			},
			disconnect: func(pcscLong, pcscDword) pcscLong { return 0 },
			status: func(pcscLong, []byte, *pcscDword, *pcscDword, *pcscDword, []byte, *pcscDword) pcscLong {
				return 1
			},
			getAttrib: test.getAttrib,
		}
		reader := Reader{Name: "Reader 00 00", USBPath: "pcsc:Reader 00 00"}
		api.enrichReader(0, &reader)
		if !strings.Contains(reader.PathError, want) || reader.USBPath != "pcsc:Reader 00 00" {
			t.Fatalf("want %q, got %+v", want, reader)
		}
	}
}
