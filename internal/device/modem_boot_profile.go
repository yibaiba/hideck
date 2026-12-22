package device

// 模组「开机稳定窗口」的通用化选择。
//
// 背景：开机就绪门在 AT+CPIN? READY 之后还要观察一段稳定窗口才打开 QMI 控制
// 口，用来躲开「SIM 已就绪、但模组随后还会自我重启一次 QMI 栈」的竞态。这个
// 现象不是所有模组都有：实测只有大疆 IG830（佰旺 EG25G-QDC507）一类慢启动模组
// 会在上电后约 40s 再翻一次 QMI 栈；移远 EC20 / EC25 等常规模组没有这一步。
//
// 因此窗口长度按「模组画像」选择，而不是对所有模组一刀切：
//
//   - 默认（generic）：短窗口，只作为「CPIN READY 与 QMI 服务就绪之间可能存在
//     小间隙」的通用余量，对快启动模组几乎无感；
//   - 已知慢启动模组（slow-boot）：长窗口（冷启动 60s / 主动复位后 30s）。
//     识别是一张很小的数据表（sysfs 的 idVendor / product），与内核的 USB quirk
//     表、本仓库已有的 qdc507 语音包是同一类做法；新增型号只需扩表；
//   - 强制覆盖：环境变量 HIDECK_BOOT_SETTLE_SECONDS（冷启动）与
//     HIDECK_RESET_SETTLE_SECONDS（主动复位后），取值 0~600 秒，0 = 完全不等。
//     使用者对自己的模组最清楚，可以脱离画像直接指定，不必重新编译。
//
// 这样通用镜像里插 EC20 不会被慢启动模组的 60s 窗口拖累，而慢启动模组开箱
// 仍然受保护。识别不到模组时一律按 generic 处理：宁可窗口短一点（真撞上失步
// 还有 AT 复位兜底），也不让未知设备白等一分钟。

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	// qmiBootGateGenericSettleWindow 是常规模组的通用稳定余量（冷启动）。
	qmiBootGateGenericSettleWindow = 10 * time.Second
	// qmiBootGateGenericPostResetSettleWindow 是常规模组被我们主动复位后的余量。
	qmiBootGateGenericPostResetSettleWindow = 10 * time.Second
	// qmiBootGateSlowBootSettleWindow / qmiBootGateSlowBootPostResetSettleWindow
	// 是「已知慢启动模组」画像的窗口取值（冷启动 / 我们主动复位后）。
	//
	// 慢启动模组（实测：大疆 IG830 / 佰旺 EG25G-QDC507）在 SIM READY 之后约
	// 40s 还会做一次模组级 QMI 重启，就绪门只看 CPIN READY 会正好撞上它；
	// 主动复位是干净重启，不需要按冷启动的完整窗口再等一遍。
	qmiBootGateSlowBootSettleWindow          = 60 * time.Second
	qmiBootGateSlowBootPostResetSettleWindow = 30 * time.Second
	// qmiBootGatePostResetValidity 是「刚被我们主动复位过」这个判断的有效期。
	qmiBootGatePostResetValidity = 3 * time.Minute
	// qmiBootGateSettleOverrideEnv 覆盖冷启动窗口长度。
	qmiBootGateSettleOverrideEnv = "HIDECK_BOOT_SETTLE_SECONDS"
	// qmiBootGateResetSettleOverrideEnv 单独覆盖「主动复位后」的窗口；
	// 两个旋钮互不牵连，留空则按画像默认。
	qmiBootGateResetSettleOverrideEnv = "HIDECK_RESET_SETTLE_SECONDS"
	// qmiBootGateSettleOverrideMax 是覆盖值上限（秒），防止误配置把启动挂死。
	qmiBootGateSettleOverrideMax = 600
)

// modemUSBIdentityFn 读取模组 USB 身份（可测试替换）。
var modemUSBIdentityFn = defaultModemUSBIdentity

func defaultModemUSBIdentity(usbPath string) (vendor, product string) {
	usbPath = strings.TrimSpace(usbPath)
	if usbPath == "" {
		return "", ""
	}
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(usbPath, name))
		if err != nil {
			return ""
		}
		return strings.ToLower(strings.TrimSpace(string(data)))
	}
	return read("idVendor"), read("product")
}

// modemIsSlowBoot 判断模组是否属于「已知慢启动」画像。
// 识别不到（无 USBPath / sysfs 读失败）时按常规模组处理：宁可短窗口，
// 也不让未知设备白等一分钟；真撞上失步还有 AT 复位兜底。
func modemIsSlowBoot(usbPath string) bool {
	vendor, product := modemUSBIdentityFn(usbPath)
	// 大疆定制 VID（出厂形态 2ca3:4006）。
	if vendor == "2ca3" {
		return true
	}
	// 刷成移远 ID 的形态（2c7c:0125）靠 product 区分：EG25G-QDC507。
	// 注意不能按 2c7c:0125 匹配——普通 EC25 也是这个 ID。
	for _, marker := range []string{"qdc507", "ig830"} {
		if strings.Contains(product, marker) {
			return true
		}
	}
	return false
}

// qmiBootGateSettleOverride 解析冷启动窗口的强制覆盖值；未设置/非法时 ok=false。
func qmiBootGateSettleOverride() (time.Duration, bool) {
	return parseSettleSecondsEnv(qmiBootGateSettleOverrideEnv)
}

// qmiBootGateResetSettleOverride 解析「主动复位后」窗口的强制覆盖值。
func qmiBootGateResetSettleOverride() (time.Duration, bool) {
	return parseSettleSecondsEnv(qmiBootGateResetSettleOverrideEnv)
}

// parseSettleSecondsEnv 解析「秒」覆盖值；未设置/非法时返回 ok=false（回退画像）。
func parseSettleSecondsEnv(env string) (time.Duration, bool) {
	raw := strings.TrimSpace(os.Getenv(env))
	if raw == "" {
		return 0, false
	}
	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds < 0 || seconds > qmiBootGateSettleOverrideMax {
		return 0, false
	}
	return time.Duration(seconds) * time.Second, true
}

// qmiBootGateSettlePlan 给出本次要用的稳定窗口与画像名（画像名只用于日志）。
//
// 冷启动与「被我们主动复位之后」是两个独立场景，各自先查自己的覆盖值，
// 未设置再按画像取默认。
func (p *Pool) qmiBootGateSettlePlan(worker *Worker) (time.Duration, string) {
	postReset := p.modemPostResetWithin(worker.Config.USBPath, qmiBootGatePostResetValidity)
	slow := modemIsSlowBoot(worker.Config.USBPath)
	if postReset {
		if override, ok := qmiBootGateResetSettleOverride(); ok {
			return override, "override"
		}
		if slow {
			return qmiBootGateSlowBootPostResetSettleWindow, "slow-boot"
		}
		return qmiBootGateGenericPostResetSettleWindow, "generic"
	}
	if override, ok := qmiBootGateSettleOverride(); ok {
		return override, "override"
	}
	if slow {
		return qmiBootGateSlowBootSettleWindow, "slow-boot"
	}
	return qmiBootGateGenericSettleWindow, "generic"
}
