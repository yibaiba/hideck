package device

// QMI CTL 失步后的兜底恢复：用标准 3GPP 复位指令让模组自己重启。
//
// 「CTL 已卡死」原本的恢复手段是复位本模组的 USB 控制面（写
// /sys/bus/usb/devices/<path>/authorized），但那个节点是 0644 root:root，
// 写它需要 CAP_DAC_OVERRIDE：以普通用户运行时（容器 DynamicUser、systemd
// 沙箱、OpenWrt 的 procd + ujail 等）这条路结构性不可用，模组一旦失步就只能
// 人工插拔。
//
// 模组的 AT 口通常仍然是可用的，因此这里用 AT+CFUN=1,1 让模组自己重启——
// 这也是现场排障时唯一有效的做法：失步之后停进程、重绑 qmi_wwan 都无效。
//
// 触发条件刻意保守，避免把「模组还没就绪」误判成「失步」而反复重启：
//   * 已经连续 qmiWedgeRebootAfter 轮 allocate 失败，且错误属于 CTL 卡死；
//   * AT 口仍然可用（AT 都不通说明是掉线，交给掉线恢复）；
//   * 没有进行中的通话、策略没有要求关射频（否则复位会短暂把射频打开）；
//   * 同一 USB 路径 qmiWedgeRebootCooldown 内最多一次，冷却窗内只记一条日志。
//
// 复位后走已有的「模组重启恢复」流程（重新枚举 → 重扫 → 重建 Worker），
// 与 Web 上的手动重启按钮是同一条路径。

import (
	"context"
	"strings"
	"time"

	"github.com/yibaiba/hideck/pkg/logger"
)

const (
	// qmiWedgeRebootAfter 是触发模组复位前需要连续失败的轮数（重试循环里
	// 每轮之间已经指数退避，3 轮约为 1~2 分钟）。
	qmiWedgeRebootAfter = 3
	// qmiWedgeRebootCooldown 是同一模组两次复位之间的最小间隔。
	qmiWedgeRebootCooldown = 15 * time.Minute
	// qmiWedgeRebootSendTimeout 是 AT+CFUN=1,1 等待回应的上限。
	qmiWedgeRebootSendTimeout = 15 * time.Second
	// qmiWedgeRebootReenumerateWait 是复位之后等待模组重新枚举的时间。
	qmiWedgeRebootReenumerateWait = 20 * time.Second
)

type qmiWedgeRebootRecord struct {
	at         time.Time
	reboots    int
	skipLogged bool
}

// qmiWedgeRebootTolerable 判断「复位指令是否已经写下去」：模组重启时串口会
// 立刻断开，读到 EOF / 超时 / 端口消失都说明指令已经生效。
func qmiWedgeRebootTolerable(err error) bool {
	if err == nil {
		return true
	}
	message := strings.ToLower(err.Error())
	for _, fragment := range []string{
		"timeout",
		"deadline exceeded",
		"eof",
		"closed",
		"broken pipe",
		"no such file",
		"input/output error",
	} {
		if strings.Contains(message, fragment) {
			return true
		}
	}
	return false
}

func (p *Pool) qmiWedgeRebootOnCooldown(worker *Worker) bool {
	if p == nil || worker == nil {
		return false
	}
	path := strings.TrimSpace(worker.Config.USBPath)
	if path == "" {
		return false
	}
	now := time.Now()
	p.qmiWedgeRebootsMu.Lock()
	defer p.qmiWedgeRebootsMu.Unlock()
	record := p.qmiWedgeReboots[path]
	if record == nil || record.at.IsZero() {
		return false
	}
	since := now.Sub(record.at)
	if since >= qmiWedgeRebootCooldown {
		return false
	}
	if !record.skipLogged {
		record.skipLogged = true
		logger.Warn("QMI CTL 仍失步，模组复位在冷却中，暂不再复位",
			"device", worker.ID,
			"usb_path", path,
			"since_last_reboot", since.Round(time.Second).String(),
			"cooldown", qmiWedgeRebootCooldown.String(),
			"reboots_in_run", record.reboots)
	}
	return true
}

func (p *Pool) recordQMIWedgeReboot(worker *Worker) {
	if p == nil || worker == nil {
		return
	}
	path := strings.TrimSpace(worker.Config.USBPath)
	if path == "" {
		return
	}
	now := time.Now()
	p.qmiWedgeRebootsMu.Lock()
	defer p.qmiWedgeRebootsMu.Unlock()
	if p.qmiWedgeReboots == nil {
		p.qmiWedgeReboots = make(map[string]*qmiWedgeRebootRecord)
	}
	record := p.qmiWedgeReboots[path]
	if record == nil {
		record = &qmiWedgeRebootRecord{}
		p.qmiWedgeReboots[path] = record
	}
	// 两次复位间隔超过两个冷却窗，视为新的一轮。
	if record.at.IsZero() || now.Sub(record.at) > 2*qmiWedgeRebootCooldown {
		record.reboots = 0
	}
	record.at, record.reboots, record.skipLogged = now, record.reboots+1, false
}

// sendModemResetViaAT 用标准 3GPP 复位指令（AT+CFUN=1,1）让模组自己重启。
//
// 这里只负责「能不能发、发出去没有」，发完之后是否接管 Worker 重建由调用方
// 决定。返回 true 表示复位指令已发出（模组随后会掉线并重新枚举）。
func (p *Pool) sendModemResetViaAT(worker *Worker, reason string, cause error) bool {
	if p == nil || worker == nil {
		return false
	}
	if p.GetWorker(worker.ID) != worker {
		return false
	}
	if shouldSuppressCellularRadio(worker.Config) {
		logger.Warn("模组需要复位，但当前策略要求关闭射频，不发送 AT+CFUN=1,1",
			"device", worker.ID, "reason", reason, "err", cause)
		return false
	}
	if p.volteCtl != nil && p.volteCtl.ActiveCall(worker.ID) != nil {
		logger.Warn("模组需要复位，但设备上有进行中的通话，跳过",
			"device", worker.ID, "reason", reason)
		return false
	}
	if !workerATModemAlive(worker) {
		logger.Debug("模组需要复位，但 AT 口都不可用，跳过（交给掉线/重枚举恢复）",
			"device", worker.ID, "reason", reason)
		return false
	}
	if p.qmiWedgeRebootOnCooldown(worker) {
		return false
	}

	ctx, cancel := context.WithTimeout(p.ctx, 30*time.Second)
	defer cancel()
	port := worker.liveATPort()
	_, err := p.executeATOnLivePort(ctx, worker, "AT+CFUN=1,1", qmiWedgeRebootSendTimeout)
	if !qmiWedgeRebootTolerable(err) {
		logger.Warn("模组复位指令发送失败",
			"device", worker.ID, "reason", reason, "at_port", port, "err", err)
		return false
	}

	logger.Warn("用 AT+CFUN=1,1 重启模组以恢复 QMI 控制面",
		"device", worker.ID,
		"reason", reason,
		"at_port", port,
		"usb_path", worker.Config.USBPath,
		"control_device", worker.Config.ControlDevice,
		"cause", cause,
		"at_send_err", err)
	p.recordQMIWedgeReboot(worker)
	// 记下「这次是我们主动复位的」：随后重新枚举出来的模组是干净重启，
	// 开机就绪门不需要再按冷启动的完整窗口等一遍。
	p.markModemPostReset(worker.Config.USBPath)
	return true
}

// resetModemBeforeRecoveryScan 是「模组重启恢复」里可选的复位步骤：
// 重建 Worker 解决不了模组侧的 QMI 失步，必须在重扫之前先把模组复位。
func (p *Pool) resetModemBeforeRecoveryScan(opts modemRebootRecoveryOptions) {
	if p == nil {
		return
	}
	worker := opts.initialWorker
	if worker == nil {
		worker = p.GetWorker(opts.deviceID)
	}
	if worker == nil {
		return
	}
	if !p.sendModemResetViaAT(worker, opts.reason, nil) {
		logger.Debug("模组重启恢复：未能发送 AT+CFUN=1,1，继续按原流程重扫",
			"device", opts.deviceID, "reason", opts.reason)
		return
	}
	// 复位后模组要几十秒才重新枚举：给扫描多留一点时间。
	p.waitModemRebootRecoveryTrigger(opts.deviceID, qmiWedgeRebootReenumerateWait)
}

// markModemPostReset 记录「刚刚主动复位过这个模组」，供开机就绪门选择窗口。
func (p *Pool) markModemPostReset(usbPath string) {
	if p == nil {
		return
	}
	path := strings.TrimSpace(usbPath)
	if path == "" {
		return
	}
	p.modemPostResetMu.Lock()
	if p.modemPostResetAt == nil {
		p.modemPostResetAt = make(map[string]time.Time)
	}
	p.modemPostResetAt[path] = time.Now()
	p.modemPostResetMu.Unlock()
}

// modemPostResetWithin 判断该 USB 路径在 window 内是否被我们主动复位过。
func (p *Pool) modemPostResetWithin(usbPath string, window time.Duration) bool {
	if p == nil || window <= 0 {
		return false
	}
	path := strings.TrimSpace(usbPath)
	if path == "" {
		return false
	}
	p.modemPostResetMu.Lock()
	at, ok := p.modemPostResetAt[path]
	p.modemPostResetMu.Unlock()
	if !ok || at.IsZero() {
		return false
	}
	since := time.Since(at)
	return since >= 0 && since < window
}

// rebootModemViaAT 发送复位并立即接管恢复流程（重新枚举 → 重扫 → 重建
// Worker）。返回 true 表示恢复流程已接管，调用方不要再自己重建。
func (p *Pool) rebootModemViaAT(worker *Worker, reason string, cause error) bool {
	if p == nil || worker == nil {
		return false
	}
	if !p.sendModemResetViaAT(worker, reason, cause) {
		return false
	}
	// 复位后不能再用当前 Worker：走既有的模组重启恢复（重新枚举 → 重扫 →
	// 重建 Worker）。手动重启用的是同一套节奏，首轮先等 2s 让模组真正掉线。
	opts := defaultModemRebootRecoveryOptions(worker.ID, reason)
	opts.delays = manualRebootRecoveryDelays()
	opts.initialWorker = worker
	// 复位已经发过了，恢复流程里不要再发一次。
	opts.resetModem = false
	go p.runModemRebootRecovery(opts)
	return true
}

// maybeRebootModemForWedgedQMI 在「CTL 连续多轮卡死」时兜底复位模组。
// 是否真的动作由 sendModemResetViaAT 统一把关。
func (p *Pool) maybeRebootModemForWedgedQMI(worker *Worker, startErr error, wedgeStreak *int) bool {
	if p == nil || worker == nil || startErr == nil || wedgeStreak == nil {
		return false
	}
	if !qmiErrorIndicatesCTLWedged(startErr.Error()) {
		return false
	}
	if *wedgeStreak < qmiWedgeRebootAfter {
		return false
	}
	if !p.rebootModemViaAT(worker, "qmi_control_wedged", startErr) {
		return false
	}
	*wedgeStreak = 0
	return true
}
