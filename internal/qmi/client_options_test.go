package qmicore

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yibaiba/hideck/internal/config"
)

// stubQMIProxyReachable 覆盖「本进程能不能用 qmi-proxy」的判定。
//
// qmi-proxy 只接受 root 客户端，而 CI 与多数容器/服务化部署都以普通用户运行；
// 不替换这个判定的话，下面这些代理路径的断言在非 root 环境里会全部落空
// （见 client_options.go 的 qmiProxyReachableFn）。
func stubQMIProxyReachable(t *testing.T, reachable bool) {
	t.Helper()
	orig := qmiProxyReachableFn
	qmiProxyReachableFn = func() bool { return reachable }
	t.Cleanup(func() { qmiProxyReachableFn = orig })
}

func TestClientOptionsFromDeviceConfigKeepsRuntimeDefaultsAndProxy(t *testing.T) {
	stubQMIProxyReachable(t, true)
	proxyExecutable := filepath.Join(t.TempDir(), "qmi-proxy")
	writeExecutableForTest(t, proxyExecutable)

	opts := ClientOptionsFromDeviceConfig(config.DeviceConfig{
		QMIUseProxy:        true,
		QMIProxyPath:       "custom-qmi-proxy",
		QMIProxyExecutable: proxyExecutable,
	})

	if !opts.UseProxy {
		t.Fatal("UseProxy=false, want true")
	}
	if opts.ProxyFallbackToRaw {
		t.Fatal("ProxyFallbackToRaw=true, want false for explicit proxy mode")
	}
	if opts.ProxyPath != "custom-qmi-proxy" {
		t.Fatalf("ProxyPath=%q, want custom-qmi-proxy", opts.ProxyPath)
	}
	if opts.ProxyExecutable != proxyExecutable {
		t.Fatalf("ProxyExecutable=%q, want %s", opts.ProxyExecutable, proxyExecutable)
	}
	if !opts.SyncOnOpen {
		t.Fatal("SyncOnOpen=false, want true")
	}
	if opts.ReadDeadline != 100*time.Millisecond {
		t.Fatalf("ReadDeadline=%s, want 100ms", opts.ReadDeadline)
	}
	if opts.DefaultRequestTimeout != 30*time.Second {
		t.Fatalf("DefaultRequestTimeout=%s, want 30s", opts.DefaultRequestTimeout)
	}
	if opts.TxQueueSize != 128 {
		t.Fatalf("TxQueueSize=%d, want 128", opts.TxQueueSize)
	}
	if opts.IndicationQueueSize != 256 {
		t.Fatalf("IndicationQueueSize=%d, want 256", opts.IndicationQueueSize)
	}
}

func TestClientOptionsFromDeviceConfigDefaultsQMIBackendToProxyWhenControlDeviceUnused(t *testing.T) {
	stubQMIProxyReachable(t, true)
	proxyExecutable := filepath.Join(t.TempDir(), "qmi-proxy")
	writeExecutableForTest(t, proxyExecutable)
	restore := stubQMIControlDeviceHolders(t, qmiControlDeviceHolders{})
	defer restore()

	opts := ClientOptionsFromDeviceConfig(config.DeviceConfig{
		DeviceBackend:      "qmi",
		ControlDevice:      "/dev/cdc-wdm0",
		QMIProxyExecutable: proxyExecutable,
	})

	if !opts.UseProxy {
		t.Fatal("UseProxy=false, want true for unused qmi control device")
	}
	if opts.ProxyFallbackToRaw {
		t.Fatal("ProxyFallbackToRaw=true, want no raw fallback in auto proxy mode")
	}
}

func TestClientOptionsFromDeviceConfigUsesProxyForQMIBackendWhenControlDeviceHasHolders(t *testing.T) {
	stubQMIProxyReachable(t, true)
	proxyExecutable := filepath.Join(t.TempDir(), "qmi-proxy")
	writeExecutableForTest(t, proxyExecutable)
	restore := stubQMIControlDeviceHolders(t, qmiControlDeviceHolders{
		Holders: []qmiControlDeviceHolder{{PID: 1234, Command: "qmi-proxy"}},
	})
	defer restore()

	opts := ClientOptionsFromDeviceConfig(config.DeviceConfig{
		DeviceBackend:      "qmi",
		ControlDevice:      "/dev/cdc-wdm0",
		QMIProxyExecutable: proxyExecutable,
	})

	if !opts.UseProxy {
		t.Fatal("UseProxy=false, want true when qmi control device has holders")
	}
	if opts.ProxyFallbackToRaw {
		t.Fatal("ProxyFallbackToRaw=true, want no raw fallback when holders are present")
	}
}

func TestClientOptionsFromDeviceConfigUsesProxyWhenHolderScanUnknown(t *testing.T) {
	stubQMIProxyReachable(t, true)
	proxyExecutable := filepath.Join(t.TempDir(), "qmi-proxy")
	writeExecutableForTest(t, proxyExecutable)
	restore := stubQMIControlDeviceHolders(t, qmiControlDeviceHolders{Unknown: true})
	defer restore()

	opts := ClientOptionsFromDeviceConfig(config.DeviceConfig{
		DeviceBackend:      "qmi",
		ControlDevice:      "/dev/cdc-wdm0",
		QMIProxyExecutable: proxyExecutable,
	})

	if !opts.UseProxy {
		t.Fatal("UseProxy=false, want true when qmi holder scan is unknown")
	}
	if opts.ProxyFallbackToRaw {
		t.Fatal("ProxyFallbackToRaw=true, want no raw fallback when scan is unknown")
	}
}

func TestDiscoveryClientOptionsForControlDeviceSkipsWhenHeldByNonProxyProcess(t *testing.T) {
	restore := stubQMIControlDeviceHolders(t, qmiControlDeviceHolders{
		Holders: []qmiControlDeviceHolder{{PID: 4321, Command: "hideck"}},
	})
	defer restore()

	opts, ok := DiscoveryClientOptionsForControlDevice("/dev/cdc-wdm0")
	if ok {
		t.Fatal("ok=true, want false when control device is already held by a non-proxy process")
	}
	if opts.UseProxy {
		t.Fatal("UseProxy=true, want false because caller must skip optional discovery probe")
	}
	if opts.ProxyFallbackToRaw {
		t.Fatal("ProxyFallbackToRaw=true, want false")
	}
}

func TestRecoveryClientOptionsForControlDeviceProbesWhenHideckHoldsDevice(t *testing.T) {
	stubQMIProxyReachable(t, true)
	restore := stubQMIControlDeviceHolders(t, qmiControlDeviceHolders{
		Holders: []qmiControlDeviceHolder{{PID: 4321, Command: "hideck"}},
	})
	defer restore()

	opts := RecoveryClientOptionsForControlDevice("/dev/cdc-wdm0")
	if !opts.UseProxy {
		t.Fatal("UseProxy=false, want true so USB rematch can still probe IMEI via qmi-proxy")
	}
}

func TestDiscoveryClientOptionsForControlDeviceUsesProxyWhenUnused(t *testing.T) {
	stubQMIProxyReachable(t, true)
	restore := stubQMIControlDeviceHolders(t, qmiControlDeviceHolders{})
	defer restore()

	opts, ok := DiscoveryClientOptionsForControlDevice("/dev/cdc-wdm0")
	if !ok {
		t.Fatal("ok=false, want true when unused qmi control device is probed")
	}
	if !opts.UseProxy {
		t.Fatal("UseProxy=false, want true so unused control devices still open via qmi-proxy")
	}
	if opts.ProxyFallbackToRaw {
		t.Fatal("ProxyFallbackToRaw=true, want false")
	}
}

func TestDiscoveryClientOptionsForControlDeviceUsesProxyWhenOnlyProxyHoldsDevice(t *testing.T) {
	stubQMIProxyReachable(t, true)
	restore := stubQMIControlDeviceHolders(t, qmiControlDeviceHolders{
		Holders: []qmiControlDeviceHolder{{PID: 1234, Command: "/usr/libexec/qmi-proxy"}},
	})
	defer restore()

	opts, ok := DiscoveryClientOptionsForControlDevice("/dev/cdc-wdm0")
	if !ok {
		t.Fatal("ok=false, want true when qmi-proxy is the only holder")
	}
	if !opts.UseProxy {
		t.Fatal("UseProxy=false, want true when qmi-proxy is the only holder")
	}
	if opts.ProxyFallbackToRaw {
		t.Fatal("ProxyFallbackToRaw=true, want false")
	}
}

func TestClientOptionsFromDeviceConfigKeepsATBackendRawByDefault(t *testing.T) {
	opts := ClientOptionsFromDeviceConfig(config.DeviceConfig{
		DeviceBackend: "at",
	})

	if opts.UseProxy {
		t.Fatal("UseProxy=true, want false for at backend")
	}
	if opts.ProxyFallbackToRaw {
		t.Fatal("ProxyFallbackToRaw=true, want false for at backend")
	}
}

func TestClientOpenModeSummaryReportsProxy(t *testing.T) {
	stubQMIProxyReachable(t, true)
	proxyExecutable := filepath.Join(t.TempDir(), "qmi-proxy")
	writeExecutableForTest(t, proxyExecutable)
	restore := stubQMIControlDeviceHolders(t, qmiControlDeviceHolders{
		Holders: []qmiControlDeviceHolder{{PID: 1234, Command: "qmi-proxy"}},
	})
	defer restore()

	fields := clientOpenModeSummary(config.DeviceConfig{
		ID:                 "dev-qmi",
		ControlDevice:      "/dev/cdc-wdm0",
		DeviceBackend:      "qmi",
		QMIProxyPath:       "@qmi-proxy",
		QMIProxyExecutable: proxyExecutable,
	})
	got := fieldsToMap(fields)

	if got["device"] != "dev-qmi" {
		t.Fatalf("device=%v, want dev-qmi", got["device"])
	}
	if got["control_device"] != "/dev/cdc-wdm0" {
		t.Fatalf("control_device=%v, want /dev/cdc-wdm0", got["control_device"])
	}
	if got["qmi_use_proxy"] != true {
		t.Fatalf("qmi_use_proxy=%v, want true", got["qmi_use_proxy"])
	}
	if got["qmi_transport_selected"] != "proxy" {
		t.Fatalf("qmi_transport_selected=%v, want proxy", got["qmi_transport_selected"])
	}
	if got["qmi_control_holder_count"] != 1 {
		t.Fatalf("qmi_control_holder_count=%v, want 1", got["qmi_control_holder_count"])
	}
	if got["qmi_proxy_fallback_to_raw"] != false {
		t.Fatalf("qmi_proxy_fallback_to_raw=%v, want false", got["qmi_proxy_fallback_to_raw"])
	}
	if got["qmi_proxy_path"] != "@qmi-proxy" {
		t.Fatalf("qmi_proxy_path=%v, want @qmi-proxy", got["qmi_proxy_path"])
	}
	if got["qmi_proxy_executable"] != proxyExecutable {
		t.Fatalf("qmi_proxy_executable=%v, want %s", got["qmi_proxy_executable"], proxyExecutable)
	}
}

func TestClientOpenModeSummaryReportsProxyForUnusedQMIBackend(t *testing.T) {
	stubQMIProxyReachable(t, true)
	proxyExecutable := filepath.Join(t.TempDir(), "qmi-proxy")
	writeExecutableForTest(t, proxyExecutable)
	restore := stubQMIControlDeviceHolders(t, qmiControlDeviceHolders{})
	defer restore()

	fields := clientOpenModeSummary(config.DeviceConfig{
		ID:                 "dev-qmi",
		ControlDevice:      "/dev/cdc-wdm0",
		DeviceBackend:      "qmi",
		QMIProxyPath:       "@qmi-proxy",
		QMIProxyExecutable: proxyExecutable,
	})
	got := fieldsToMap(fields)

	if got["qmi_use_proxy"] != true {
		t.Fatalf("qmi_use_proxy=%v, want true for unused qmi backend", got["qmi_use_proxy"])
	}
	if got["qmi_transport_selected"] != "proxy" {
		t.Fatalf("qmi_transport_selected=%v, want proxy", got["qmi_transport_selected"])
	}
	if got["qmi_control_holder_count"] != 0 {
		t.Fatalf("qmi_control_holder_count=%v, want 0", got["qmi_control_holder_count"])
	}
}

func TestClientOpenModeSummaryReportsRawMode(t *testing.T) {
	fields := clientOpenModeSummary(config.DeviceConfig{
		ID:            "dev-qmi",
		ControlDevice: "/dev/cdc-wdm0",
	})
	got := fieldsToMap(fields)

	if got["control_device"] != "/dev/cdc-wdm0" {
		t.Fatalf("control_device=%v, want /dev/cdc-wdm0", got["control_device"])
	}
	if got["qmi_use_proxy"] != false {
		t.Fatalf("qmi_use_proxy=%v, want false", got["qmi_use_proxy"])
	}
	if _, ok := got["qmi_proxy_path"]; ok {
		t.Fatalf("qmi_proxy_path present in raw summary: %v", got["qmi_proxy_path"])
	}
	if _, ok := got["qmi_proxy_executable"]; ok {
		t.Fatalf("qmi_proxy_executable present in raw summary: %v", got["qmi_proxy_executable"])
	}
}

func fieldsToMap(fields []any) map[string]any {
	out := make(map[string]any, len(fields)/2)
	for i := 0; i+1 < len(fields); i += 2 {
		key, _ := fields[i].(string)
		out[key] = fields[i+1]
	}
	return out
}

func writeExecutableForTest(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write proxy executable: %v", err)
	}
}

func stubQMIControlDeviceHolders(t *testing.T, scan qmiControlDeviceHolders) func() {
	t.Helper()
	orig := detectQMIControlDeviceHolders
	detectQMIControlDeviceHolders = func(path string) (qmiControlDeviceHolders, error) {
		if path != "/dev/cdc-wdm0" {
			t.Fatalf("holder scan path=%q, want /dev/cdc-wdm0", path)
		}
		return scan, nil
	}
	return func() {
		detectQMIControlDeviceHolders = orig
	}
}

// 非 root 部署（容器 DynamicUser、systemd 沙箱、OpenWrt 的 procd + ujail 等）
// 连不上 qmi-proxy：即使配置显式要求代理，也只能直连控制口，否则每次打开都要
// 白等一次代理超时。
func TestClientOptionsUseDirectTransportWhenProxyIsUnreachable(t *testing.T) {
	stubQMIProxyReachable(t, false)
	proxyExecutable := filepath.Join(t.TempDir(), "qmi-proxy")
	writeExecutableForTest(t, proxyExecutable)
	cfg := config.DeviceConfig{
		ID:                 "dev-qmi",
		ControlDevice:      "/dev/cdc-wdm0",
		DeviceBackend:      "qmi",
		QMIUseProxy:        true,
		QMIProxyExecutable: proxyExecutable,
	}

	opts := ClientOptionsFromDeviceConfig(cfg)
	if opts.UseProxy {
		t.Fatalf("UseProxy=true, want false when qmi-proxy is unreachable: %+v", opts)
	}
	if opts.ProxyFallbackToRaw {
		t.Fatalf("ProxyFallbackToRaw=true, want false in direct mode: %+v", opts)
	}

	// 日志里的传输方式必须与实际一致，不能仍然报成 proxy。
	got := fieldsToMap(clientOpenModeSummary(cfg))
	if got["qmi_transport_selected"] != "direct" {
		t.Fatalf("qmi_transport_selected=%v, want direct", got["qmi_transport_selected"])
	}
	if got["qmi_use_proxy"] != false {
		t.Fatalf("qmi_use_proxy=%v, want false", got["qmi_use_proxy"])
	}
	if _, ok := got["qmi_proxy_executable"]; ok {
		t.Fatalf("直连时不应再报代理可执行文件: %v", got)
	}
}

func TestDiscoveryClientOptionsUseDirectTransportWhenProxyIsUnreachable(t *testing.T) {
	stubQMIProxyReachable(t, false)
	restore := stubQMIControlDeviceHolders(t, qmiControlDeviceHolders{})
	defer restore()

	opts, ok := DiscoveryClientOptionsForControlDevice("/dev/cdc-wdm0")
	if !ok {
		t.Fatal("ok=false, want true")
	}
	if opts.UseProxy {
		t.Fatalf("UseProxy=true, want false: %+v", opts)
	}
}
