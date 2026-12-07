package device

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

type wwanDiscoveryPaths struct {
	devDir   string
	classDir string
}

type wwanMBIMPorts struct {
	controls []string
	at       []string
}

// Enumerate mapped control ports without opening hardware. WWAN class numbers
// identify the parent, not a data interface; only publish NICs present in sysfs.
func discoverWWANMBIMDevicesAt(paths wwanDiscoveryPaths) ([]CompatibleModem, error) {
	entries, err := os.ReadDir(paths.devDir)
	if err != nil {
		return nil, fmt.Errorf("读取 WWAN MBIM 设备节点失败: %w", err)
	}
	groups := collectWWANMBIMPorts(entries, paths.devDir)
	parents := make([]string, 0, len(groups))
	for parent, group := range groups {
		if len(group.controls) > 0 {
			parents = append(parents, parent)
		}
	}
	sort.Strings(parents)
	devices := make([]CompatibleModem, 0, len(parents))
	for _, parent := range parents {
		device, err := describeWWANMBIM(parent, groups[parent], paths)
		if err != nil {
			return nil, err
		}
		devices = append(devices, device)
	}
	return devices, nil
}

func collectWWANMBIMPorts(entries []os.DirEntry, devDir string) map[string]*wwanMBIMPorts {
	groups := make(map[string]*wwanMBIMPorts)
	for _, entry := range entries {
		parent, kind := splitWWANPortName(entry.Name())
		if entry.IsDir() || parent == "" || (kind != "mbim" && kind != "at") {
			continue
		}
		group := groups[parent]
		if group == nil {
			group = &wwanMBIMPorts{}
			groups[parent] = group
		}
		port := filepath.Join(devDir, entry.Name())
		if kind == "mbim" {
			group.controls = append(group.controls, port)
		} else {
			group.at = append(group.at, port)
		}
	}
	return groups
}

func describeWWANMBIM(parent string, ports *wwanMBIMPorts, paths wwanDiscoveryPaths) (CompatibleModem, error) {
	atPorts := normalizeATPorts(ports.at)
	primary, _ := chooseStaticATPorts(atPorts, "")
	controls := dedupSortedNonEmpty(ports.controls)
	device := CompatibleModem{
		ControlPath: controls[0], ATPorts: atPorts, ATPort: primary,
		Mode: "mbim", TransportType: "mbim", NetworkCapable: true,
	}
	classPath := filepath.Join(paths.classDir, parent)
	if _, err := os.Stat(classPath); err != nil {
		if os.IsNotExist(err) {
			return device, nil
		}
		return CompatibleModem{}, fmt.Errorf("读取 WWAN 父设备 %s 失败: %w", classPath, err)
	}
	device.USBPath = classPath // Same attachment key as the existing WWAN QMI scanner.
	physical, err := filepath.EvalSymlinks(filepath.Join(classPath, "device"))
	if err != nil && !os.IsNotExist(err) {
		return CompatibleModem{}, fmt.Errorf("读取 WWAN 硬件路径 %s 失败: %w", classPath, err)
	}
	if physical != "" {
		device.DriverName = determineDriver(physical)
	}
	device.NetInterface, err = wwanMBIMDataInterface(wwanMBIMNetwork{parent: parent, classPath: classPath, physical: physical})
	return device, err
}

type wwanMBIMNetwork struct {
	parent, classPath, physical string
}

func wwanMBIMDataInterface(network wwanMBIMNetwork) (string, error) {
	// The MBIM data path uses session 0. Do not attach a nonzero session link
	// simply because its name starts with the same WWAN parent.
	for _, root := range []string{network.classPath, network.physical} {
		if root == "" {
			continue
		}
		for _, name := range []string{network.parent, network.parent + "-0"} {
			path := filepath.Join(root, "net", name)
			entry, err := os.Stat(path)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return "", fmt.Errorf("读取 MBIM 数据网卡 %s 失败: %w", path, err)
			}
			if entry.IsDir() {
				return name, nil
			}
		}
	}
	return "", nil
}
