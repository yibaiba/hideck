package device

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/vowifihost"
	"github.com/yibaiba/hideck/pkg/logger"
)

func (p *Pool) stopVoWiFiAppForTeardown(ctx context.Context, deviceID, reason string) bool {
	host := p.voWiFiHost()
	host.EndWiFiCallingHealth(deviceID, reason)
	return host.StopInstanceForTeardown(ctx, deviceID, reason)
}

func (p *Pool) teardownVoWiFiForReconnect(deviceID string) bool {
	return p.voWiFiHost().TeardownForReconnect(p.ctx, deviceID)
}

// StopVoWiFiBeforeReboot cancels the device's VoWiFi start or session and waits
// until the old runner has exited, so the modem reset never races it.
// hadVoWiFi tells the reboot recovery whether to start VoWiFi again.
func (p *Pool) StopVoWiFiBeforeReboot(ctx context.Context, deviceID string) (hadVoWiFi bool, err error) {
	host := p.voWiFiHost()
	// A stopped instance whose runtime is still exiting was turned off before:
	// it must not be restarted after the reboot.
	hadVoWiFi = host.Running(deviceID)
	return hadVoWiFi, host.StopOrDrain(ctx, deviceID, "manual_reboot", false)
}

// voWiFiStopWaitTimeout bounds how long a caller waits for the old VoWiFi task
// before switching, rebooting or removing hardware; the task keeps the modem
// until it really exits, the caller gets an error instead of waiting forever.
var voWiFiStopWaitTimeout = 20 * time.Second

// SetVoWiFiStopWaitTimeoutForTest shortens voWiFiStopWaitTimeout for tests in
// other packages; the returned func restores it.
func SetVoWiFiStopWaitTimeoutForTest(d time.Duration) (restore func()) {
	previous := voWiFiStopWaitTimeout
	voWiFiStopWaitTimeout = d
	return func() { voWiFiStopWaitTimeout = previous }
}

func (p *Pool) voWiFiStopContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(p.Context(), voWiFiStopWaitTimeout)
}

func (p *Pool) RestoreSMSMode(deviceID string) {
	p.restoreSMSModeAfterVoWiFiTeardown(p.GetWorker(deviceID))
}

func (p *Pool) restoreSMSModeAfterVoWiFiTeardown(w *Worker) {
	if w == nil {
		return
	}

	mode := backend.BackendAT
	if w.Backend != nil {
		mode = backend.NormalizeBackendMode(w.Backend.Mode())
	}
	if mode == backend.BackendQMI {
		w.smsMode = smsModeQMI
		if w.Modem != nil {
			w.Modem.SetDisableURCRead(true)
		}
	} else if mode == backend.BackendPCSC {
		w.smsMode = smsModeVoWiFi
	} else {
		if err := resumeWorkerATSMS(w); err != nil {
			logger.Warn("恢复 AT 短信 URC 失败", "device", w.ID, "backend", mode, "err", err)
		}
	}

	logger.Info("短信模式已恢复", "device", w.ID, "sms_mode", w.smsMode.String())
	p.mu.Lock() // the config lock: a failing background start reads this flag
	w.restoreNetworkAfterVoWiFi = false
	p.mu.Unlock()
}

func (p *Pool) RestoreRadioAfterVoWiFi(deviceID string) error {
	p.mu.RLock()
	isRebuilding := p.rebuilding[deviceID]
	p.mu.RUnlock()
	if isRebuilding {
		return fmt.Errorf("设备 %s 仍处于重建流程中", deviceID)
	}
	if p.IsESIMSwitching(deviceID) {
		return fmt.Errorf("设备 %s 正在切卡，暂不允许恢复射频", deviceID)
	}

	w := p.GetWorker(deviceID)
	if w == nil {
		return fmt.Errorf("设备 %s 不存在", deviceID)
	}
	if w.Backend == nil {
		return nil
	}
	if strings.EqualFold(w.Backend.Mode(), backend.BackendPCSC) {
		w.setCellularRadioSuppressed(true)
		return nil
	}
	blocked, guardErr := p.guardLebaraUKRadioRestore(w, "vowifi_teardown")
	if guardErr != nil {
		return guardErr
	}
	if blocked {
		return nil
	}

	cfg := p.workerConfig(w) // under the config lock: API requests change it meanwhile
	w.setCellularRadioSuppressed(shouldSuppressCellularRadio(cfg))

	if cfg.AirplaneEnabled {
		logger.Info("策略要求飞行，收尾不恢复射频", "device", deviceID)
		if nc := w.NetworkController(); nc != nil && nc.IsConnected() {
			_ = w.StopNetwork()
		}
		return nil
	}

	// Cellular mode: keep radio online so the card stays camped even without data.
	if cfg.PhoneMode == "cellular" {
		logger.Info("蜂窝模式收尾：保持射频在线", "device", deviceID)
		if err := w.Backend.SetOperatingMode(p.ctx, backend.ModeOnline); err != nil {
			logger.Warn("蜂窝模式恢复射频失败", "device", deviceID, "err", err)
		}
		if w.QMICore != nil {
			if err := w.QMICore.SetIMSServiceEnabled(p.ctx, true); err != nil {
				logger.Warn("蜂窝模式恢复原生 IMS 失败", "device", deviceID, "err", err)
			}
		}
		// on_demand: ensure data is closed (may already be closed by call flow).
		// Re-read: the strategy may have changed during the radio calls above.
		if p.workerConfig(w).DataStrategy != "always" {
			if nc := w.NetworkController(); nc != nil && nc.IsConnected() {
				_ = w.StopNetwork()
			}
		}
		return nil
	}

	logger.Info("退出飞行模式恢复射频", "device", deviceID, "backend", w.Backend.Mode())
	if err := w.Backend.SetOperatingMode(p.ctx, backend.ModeOnline); err != nil {
		return err
	}

	logger.Info("等待射频及基带完全启动重获端口控制权...", "device", deviceID)
	if err := p.waitRadioRecoveryReady(deviceID, 5*time.Second); err != nil {
		logger.Warn("等待射频恢复关键路径就绪超时", "device", deviceID, "err", err)
	}
	waitCtx, cancel := context.WithTimeout(p.ctx, 5*time.Second)
	defer cancel()
	if err := waitForCondition(waitCtx, 200*time.Millisecond, func() bool {
		return p.GetWorker(deviceID) != nil
	}); err != nil {
		logger.Warn("等待设备恢复健康超时，继续后续流程", "device", deviceID, "err", err)
	}
	return nil
}

func (p *Pool) RequestVoWiFiRecover(deviceID, reason string) error {
	return p.voWiFiHost().Recover(p.ctx, vowifihost.LifecycleRecoverRequest{DeviceID: deviceID, Reason: reason})
}

func (p *Pool) DisableVoWiFi(deviceID ...string) error {
	if len(deviceID) > 0 {
		target := strings.TrimSpace(deviceID[0])
		if target != "" {
			if p.IsESIMSwitching(target) {
				return fmt.Errorf("设备 %s 正在切卡，暂不允许停用 VoWiFi", target)
			}
			p.stopNativeVoLTE(target, "disable_vowifi")
			if err := p.stopModemVoice(target); err != nil {
				return err
			}
			return p.disableVoWiFiForDevice(target, "disable")
		}
	}

	// Every device gets its stop request; failures are reported together.
	var disableErr error
	for _, devID := range p.voWiFiHost().InstanceIDs() {
		disableErr = errors.Join(disableErr, p.disableVoWiFiForDevice(devID, "disable_all"))
	}
	return disableErr
}

// disableVoWiFiForDevice disables one device within voWiFiStopWaitTimeout. A
// cleanup-only failure still finishes the handover steps and is reported.
func (p *Pool) disableVoWiFiForDevice(deviceID, reason string) error {
	stopCtx, cancel := p.voWiFiStopContext()
	err := p.voWiFiHost().Disable(stopCtx, deviceID, reason, false)
	cancel()
	if err != nil && !vowifihost.IsCleanupOnlyError(err) {
		return err
	}
	p.ClearVoWiFiMWI(deviceID)
	p.applyCardPolicyAfterVoWiFiDisable(deviceID, "vowifi_disabled")
	return err
}

func (p *Pool) applyCardPolicyAfterVoWiFiDisable(deviceID, reason string) {
	if p == nil {
		return
	}
	w := p.GetWorker(deviceID)
	if w == nil {
		return
	}
	p.resolveAndApplyPolicy(w, reason)
}

func (p *Pool) RestartVoWiFi(deviceID string) error {
	// As in main, Restart cancels the current command first; only its wait for
	// that command is bounded, the new start keeps p.ctx.
	return p.voWiFiHost().RestartWithQueueTimeout(p.ctx, deviceID, voWiFiStopWaitTimeout)
}

// RedetectMWIForICCID clears the card's local MWI backoff, then has every
// running runtime that holds the card re-check MWI: reconnect registers a
// restart, otherwise it is woken. A device without a running runtime is not
// started; its next normal start reads the reset state (hideck#102). The caller
// waits for the returned restarts with WaitVoWiFiStart, outside its locks.
func (p *Pool) RedetectMWIForICCID(iccid string, reconnect bool) ([]*VoWiFiStartTask, error) {
	if p == nil {
		return nil, nil
	}
	iccid = db.CanonicalICCID(iccid)
	if iccid == "" {
		return nil, nil
	}
	var tasks []*VoWiFiStartTask
	host := p.voWiFiHost()
	host.ResetMWISubscriptionBackoff(func(value string) bool { return db.CanonicalICCID(value) == iccid })
	running := 0
	for _, w := range p.GetAllWorkers() {
		if w == nil || db.CanonicalICCID(w.CurrentICCID()) != iccid || !host.Active(w.ID) {
			continue
		}
		running++
		// Active is checked before Restart without holding the
		// lifecycle; a runtime that stops in between is started again.
		if reconnect {
			if task := p.restartVoWiFiUnderMutation(w, iccid, "mwi_redetect", true); task != nil {
				tasks = append(tasks, task)
				continue
			}
			// The wait for the device lock may have let a card switch in.
			if p.GetWorker(w.ID) != w || db.CanonicalICCID(w.CurrentICCID()) != iccid {
				continue
			}
		}
		host.WakeMWISubscription(w.ID)
	}
	if running == 0 {
		logger.Info("MWI 重新检测：这张卡没有运行中的 VoWiFi，只重置状态", "reconnect", reconnect)
	}
	return tasks, nil
}

// RestartVoWiFiForICCID registers a restart for every device holding the card
// with WiFi calling on; the caller waits for them with WaitVoWiFiStart,
// outside its locks.
func (p *Pool) RestartVoWiFiForICCID(iccid string) ([]*VoWiFiStartTask, error) {
	if p == nil {
		return nil, nil
	}
	iccid = db.CanonicalICCID(iccid)
	if iccid == "" {
		return nil, nil
	}
	var tasks []*VoWiFiStartTask
	for _, w := range p.GetAllWorkers() {
		if w == nil || db.CanonicalICCID(w.CurrentICCID()) != iccid {
			continue
		}
		if task := p.restartVoWiFiUnderMutation(w, iccid, "card_policy_proxy_change", false); task != nil {
			tasks = append(tasks, task)
		}
	}
	return tasks, nil
}

// restartVoWiFiUnderMutation registers a restart under the device mutation
// lock, as device operations do, so it does not slip into one (a phone mode
// handoff, a data start) between its checks and its hardware steps. The
// Worker, its card and its config are checked again there: the wait may have
// let a card switch or a Worker rebuild in. activeOnly skips a device without
// a runtime.
func (p *Pool) restartVoWiFiUnderMutation(w *Worker, iccid, reason string, activeOnly bool) *VoWiFiStartTask {
	release := p.AcquireManagedDeviceMutation(w.ID)
	defer release()
	if p.GetWorker(w.ID) != w || db.CanonicalICCID(w.CurrentICCID()) != iccid {
		logger.Info("卡策略重连跳过：等设备锁期间换了卡或重建了 Worker", "device", w.ID, "reason", reason)
		return nil
	}
	cfg := p.workerConfig(w)
	if !cfg.VoWiFiEnabled || UsesModemPhoneControl(cfg.PhoneMode) || (activeOnly && !p.voWiFiHost().Active(w.ID)) {
		return nil
	}
	return p.RestartVoWiFiAsync(w.ID, reason, true)
}
