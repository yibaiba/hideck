//go:build linux

package pcsc

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

var usbSysfsRoot = "/sys/bus/usb/devices"

func systemUSBPath(channel uint32) (string, error) {
	if channel>>16 != 0x0020 {
		return "", fmt.Errorf("channel 0x%08X is not USB", channel)
	}
	bus, device := int((channel>>8)&0xFF), int(channel&0xFF)
	entries, err := os.ReadDir(usbSysfsRoot)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		path := filepath.Join(usbSysfsRoot, entry.Name())
		if readSysfsInt(path, "busnum") == bus && readSysfsInt(path, "devnum") == device {
			return entry.Name(), nil
		}
	}
	return "", fmt.Errorf("no sysfs entry for USB bus %d device %d", bus, device)
}

// stableUSBPath identifies a port by its controller, root hub and port chain. The
// kernel reports the controller's device name as the root hub's serial. The USB
// version is needed because one xHCI controller has a USB 2 and a USB 3 root hub
// that both number their ports from 1. Names ending in ".auto" (dwc3 on many ARM
// boards) are numbered in probe order, so after a reboot one may belong to another
// controller.
func stableUSBPath(usbPath string) (string, error) {
	rootHub := "usb" + readSysfsText(usbPath, "busnum")
	controller := readSysfsText(rootHub, "serial")
	version, _, _ := strings.Cut(readSysfsText(rootHub, "version"), ".")
	ports := readSysfsText(usbPath, "devpath")
	if controller == "" || version == "" || ports == "" || strings.HasSuffix(controller, ".auto") {
		return "", fmt.Errorf("no stable path: %s serial=%q version=%q devpath=%q", rootHub, controller, version, ports)
	}
	return controller + "/usb" + version + "/" + ports, nil
}

func enrichUSBReader(reader *Reader) {
	stable, err := stableUSBPath(reader.USBPath)
	if err != nil {
		reader.PathError = err.Error()
	}
	reader.StableUSBPath = stable
	reader.VendorID = readSysfsText(reader.USBPath, "idVendor")
	reader.ProductID = readSysfsText(reader.USBPath, "idProduct")
	reader.Manufacturer = readSysfsText(reader.USBPath, "manufacturer")
	if product := readSysfsText(reader.USBPath, "product"); product != "" {
		reader.Product = product
	}
}

func readSysfsText(usbPath, name string) string {
	value, err := os.ReadFile(filepath.Join(usbSysfsRoot, usbPath, name))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(value))
}

func readSysfsInt(path, name string) int {
	value, err := os.ReadFile(filepath.Join(path, name))
	if err != nil {
		return -1
	}
	result, err := strconv.Atoi(strings.TrimSpace(string(value)))
	if err != nil {
		return -1
	}
	return result
}
