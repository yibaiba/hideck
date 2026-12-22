package qmicore

import (
	"os"
	"strings"

	qmiq "github.com/iniwex5/quectel-qmi-go/pkg/qmi"
	"github.com/yibaiba/hideck/internal/config"
)

// qmiProxyReachableFn 报告本进程能不能用 qmi-proxy。
//
// qmi-proxy 以 root 运行，并按 SO_PEERCRED 校验客户端 uid：非 root 进程既启动
// 不了它，也连不上它。这种部署（容器里以普通用户运行、systemd 的
// DynamicUser、OpenWrt 的 procd + ujail 等）每次打开控制口都要白等一次代理
// 超时，QMI 初始化预算被吃光，现场表现为 CTL GET_VERSION_INFO
// context deadline exceeded，而 AT 侧一切正常。
//
// 抽成变量是为了让「能用代理」和「不能用代理」两条路径都能在单元测试里覆盖：
// CI 通常以普通用户运行，只按真实 euid 断言的话，代理路径永远不会被测到。
var qmiProxyReachableFn = func() bool { return os.Geteuid() == 0 }

func ClientOptionsFromDeviceConfig(cfg config.DeviceConfig) qmiq.ClientOptions {
	opts, _ := clientOptionsFromDeviceConfig(cfg)
	return opts
}

func clientOptionsFromDeviceConfig(cfg config.DeviceConfig) (qmiq.ClientOptions, qmiTransportDecision) {
	opts := qmiq.DefaultClientOptions()
	backend := strings.ToLower(strings.TrimSpace(cfg.DeviceBackend))
	if proxyPath := strings.TrimSpace(cfg.QMIProxyPath); proxyPath != "" {
		opts.ProxyPath = proxyPath
	}
	if proxyExecutable := strings.TrimSpace(cfg.QMIProxyExecutable); proxyExecutable != "" {
		opts.ProxyExecutable = proxyExecutable
	}
	decision := decideQMITransport(cfg, backend)
	applyQMITransportDecision(&opts, decision)
	return opts, decision
}

func DiscoveryClientOptionsForControlDevice(controlDevice string) (qmiq.ClientOptions, bool) {
	opts := qmiq.DefaultClientOptions()
	controlDevice = strings.TrimSpace(controlDevice)
	if controlDevice == "" {
		return opts, true
	}
	holders, err := detectQMIControlDeviceHolders(controlDevice)
	if err != nil || holders.Unknown {
		forceProxy(&opts)
		return opts, true
	}
	if len(holders.Holders) == 0 {
		// 空闲控制口也走 qmi-proxy：双模组时直连探测会让一张卡占 fd、另一张被判 unused 后直连打开。
		forceProxy(&opts)
		return opts, true
	}
	if holders.onlyQMIProxy() {
		forceProxy(&opts)
		return opts, true
	}
	return opts, false
}

// RecoveryClientOptionsForControlDevice never skips an IMEI probe.
// USB replug can reuse /dev/cdc-wdmN while hideck still appears as a stale
// holder; recovery still needs IMEI to rematch the configured device.
func RecoveryClientOptionsForControlDevice(controlDevice string) qmiq.ClientOptions {
	opts, ok := DiscoveryClientOptionsForControlDevice(controlDevice)
	if ok {
		return opts
	}
	opts = qmiq.DefaultClientOptions()
	forceProxy(&opts)
	return opts
}

func clientOpenModeSummary(cfg config.DeviceConfig) []any {
	opts, decision := clientOptionsFromDeviceConfig(cfg)
	controlDevice := strings.TrimSpace(cfg.ControlDevice)
	if controlDevice == "" {
		controlDevice = strings.TrimSpace(cfg.QMIDevice)
	}

	fields := []any{
		"device", strings.TrimSpace(cfg.ID),
		"control_device", controlDevice,
		"qmi_use_proxy", opts.UseProxy,
		"qmi_transport_selected", qmiTransportName(opts.UseProxy),
	}
	if decision.ControlDeviceScanned {
		if decision.HolderScanError != "" {
			fields = append(fields, "qmi_control_holder_scan_error", decision.HolderScanError)
		} else {
			fields = append(fields,
				"qmi_control_holder_count", decision.HolderCount,
				"qmi_control_holder_scan_unknown", decision.HolderScanUnknown)
		}
	}
	if opts.UseProxy {
		fields = append(fields,
			"qmi_proxy_fallback_to_raw", opts.ProxyFallbackToRaw,
			"qmi_proxy_path", opts.ProxyPath,
			"qmi_proxy_executable", opts.ProxyExecutable,
		)
	}
	return fields
}

func qmiTransportName(useProxy bool) string {
	if useProxy {
		return "proxy"
	}
	return "direct"
}

type qmiTransportDecision struct {
	UseProxy             bool
	ControlDeviceScanned bool
	HolderCount          int
	HolderScanUnknown    bool
	HolderScanError      string
}

func decideQMITransport(cfg config.DeviceConfig, backend string) qmiTransportDecision {
	decision := qmiTransportDecision{}
	controlDevice := strings.TrimSpace(cfg.ControlDevice)
	if controlDevice == "" {
		controlDevice = strings.TrimSpace(cfg.QMIDevice)
	}
	if controlDevice != "" {
		decision.ControlDeviceScanned = true
		holders, err := detectQMIControlDeviceHolders(controlDevice)
		if err != nil {
			decision.HolderScanError = err.Error()
		} else {
			decision.HolderCount = len(holders.Holders)
			decision.HolderScanUnknown = holders.Unknown
		}
	}

	if cfg.QMIUseProxy {
		decision.UseProxy = true
		return decision
	}
	// QMI 后端一律走 qmi-proxy，不再按「控制口是否空闲」自动直连。
	// p11 的 unused→direct 会让第二张卡直连打开，启动期 UIM reset/AKA 把模组 QMI 卡死。
	if backend == "qmi" {
		decision.UseProxy = true
	}
	return decision
}

func applyQMITransportDecision(opts *qmiq.ClientOptions, decision qmiTransportDecision) {
	if opts == nil {
		return
	}
	if decision.UseProxy {
		forceProxy(opts)
		return
	}
	opts.UseProxy = false
	opts.ProxyFallbackToRaw = false
}

// forceProxy 按决策走 qmi-proxy；进程用不了代理时退回直连控制口。
func forceProxy(opts *qmiq.ClientOptions) {
	if opts == nil {
		return
	}
	if !qmiProxyReachableFn() {
		// 直连是这类部署唯一可行的路径，代价是失去 qmi-proxy 的多客户端
		// 串行化（请求重叠的兼容模式见 docs/qmi-serial-requests.md）。
		opts.UseProxy = false
		opts.ProxyFallbackToRaw = false
		return
	}
	opts.UseProxy = true
	opts.ProxyFallbackToRaw = false
}
