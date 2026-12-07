package device

import (
	"errors"
	"time"

	"github.com/yibaiba/hideck/internal/cardpolicy"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/pkg/logger"
)

type policyApplyResult struct {
	Applied bool
	ICCID   string
	Reason  string
	Err     error
}

// resolveAndApplyPolicy 解析 worker 当前 ICCID 的策略，投影并复用现有 apply 路径。
// It captures the policy owner once and hands it to applyPolicyOwned.
func (p *Pool) resolveAndApplyPolicy(worker *Worker, reason string) policyApplyResult {
	if p == nil || worker == nil || p.policyResolver == nil {
		return policyApplyResult{}
	}
	transition := p.policyTransitionFor(worker.ID)
	transition.Lock()
	if transition.mbnSession.Load() != nil {
		transition.Unlock()
		return policyApplyResult{Reason: "mbn_operation_active"}
	}
	owner := capturePolicyOwner(worker, transition)
	ownerErr := p.validatePolicyOwner(owner, transition)
	transition.Unlock()
	iccid := owner.iccid
	if iccid == "" {
		logger.Info("跳过策略投影：ICCID 未就绪", "device", worker.ID, "reason", reason)
		return policyApplyResult{Reason: "iccid_empty"}
	}
	if ownerErr != nil {
		return policyApplyResult{ICCID: iccid, Reason: "owner_changed", Err: ownerErr}
	}
	return p.applyPolicyOwned(policyApplyRequest{owner: owner, reason: reason})
}

// policyApplyRequest carries the owner its caller captured once.
type policyApplyRequest struct {
	owner  policyOwner
	reason string
}

// maxPolicyApplyRounds bounds re-applying a policy saved while it was applied.
const maxPolicyApplyRounds = 3

// applyPolicyOwned applies the current revision of the owner's card policy. A
// save during the apply ends that round; the next round, under the same owner,
// applies the newer revision. Still behind after the last round, the result is
// pending, not applied.
func (p *Pool) applyPolicyOwned(req policyApplyRequest) policyApplyResult {
	for round := 1; ; round++ {
		res := p.applyPolicyRound(req)
		if !errors.Is(res.Err, errPolicyRevisionChanged) {
			if res.Reason == "owner_changed" || res.Reason == "policy_check_failed" {
				logger.Warn("卡策略应用中止", "device", req.owner.worker.ID, "iccid", res.ICCID, "reason", req.reason, "result", res.Reason, "err", res.Err)
			}
			return res
		}
		if round == maxPolicyApplyRounds {
			logger.Warn("卡策略应用期间反复被保存，最新修订尚未应用", "device", req.owner.worker.ID, "iccid", res.ICCID, "reason", req.reason, "rounds", round)
			return policyApplyResult{ICCID: res.ICCID, Reason: "policy_revision_pending", Err: res.Err}
		}
		logger.Info("卡策略在应用期间被保存，按新修订重新应用", "device", req.owner.worker.ID, "iccid", res.ICCID, "reason", req.reason, "round", round)
	}
}

func (p *Pool) applyPolicyRound(req policyApplyRequest) policyApplyResult {
	owner, reason := req.owner, req.reason
	worker, iccid := owner.worker, owner.iccid
	transition := p.policyTransitionFor(worker.ID)
	releaseOperation, err := p.AcquireDeviceOperation(worker.ID)
	if err != nil {
		return policyApplyResult{ICCID: iccid, Reason: "mbn_operation_active", Err: err}
	}
	defer releaseOperation()
	pol, err := p.policyResolver.Resolve(iccid)
	if err != nil {
		logger.Warn("解析卡策略失败", "device", worker.ID, "iccid", iccid, "err", err)
		return policyApplyResult{ICCID: iccid, Reason: "resolve_failed", Err: err}
	}
	transition.Lock()
	defer transition.Unlock()
	if err := p.validatePolicyOwner(owner, transition); err != nil {
		return policyApplyResult{ICCID: iccid, Reason: "owner_changed", Err: err}
	}
	class, err := ClassifyWorkerLebaraUK(worker)
	if err != nil {
		logger.Warn("识别 Lebara UK 射频策略失败", "device", worker.ID, "iccid", iccid, "err", err)
		return policyApplyResult{ICCID: iccid, Reason: "apply_failed", Err: err}
	}
	pol = effectiveCardPhonePolicy(worker, pol, class)
	// The steps below cannot be undone. Before each, the owner and the revision
	// are checked: a policy saved since it was read ends this round there.
	check := func() (policyApplyResult, bool) {
		return policyEffectStopped(iccid, p.checkPolicyDecision(owner, transition, pol.Revision))
	}
	if res, stopped := check(); stopped {
		return res
	}
	// Finish the old call before projecting a policy that disallows new calls.
	// Failed hangup leaves the current session and policy available for retry.
	var finishNativeTransition func()
	if !IsNativeVoLTEMode(pol.PhoneMode) || !pol.VoWiFiEnabled || pol.AirplaneEnabled {
		finishNativeTransition = p.beginNativeVoLTETransition(worker.ID)
		defer func() {
			if finishNativeTransition != nil {
				finishNativeTransition()
			}
		}()
	}
	if !IsModemVoiceMode(pol.PhoneMode) || !pol.VoWiFiEnabled || pol.AirplaneEnabled {
		if err := p.stopModemVoice(worker.ID); err != nil {
			return policyApplyResult{ICCID: iccid, Reason: "modem_voice_stop_failed", Err: err}
		}
	}
	modemVoiceHandoff := IsModemVoiceMode(pol.PhoneMode) && pol.VoWiFiEnabled && !pol.AirplaneEnabled
	if res, stopped := check(); stopped {
		return res
	}
	if modemVoiceHandoff {
		if err := p.stopNativeVoLTEForModemVoice(worker.ID); err != nil {
			return policyApplyResult{ICCID: iccid, Reason: "native_volte_stop_failed", Err: err}
		}
	}
	if res, stopped := check(); stopped {
		return res
	}
	if p.workerConfig(worker).PhoneMode != pol.PhoneMode || !pol.VoWiFiEnabled ||
		(pol.PhoneMode == "cellular" && (pol.AirplaneEnabled || pol.DataStrategy != "always")) {
		// A policy that keeps the radio off must not let the teardown bring it online first.
		// Otherwise the teardown still restores the radio and native IMS.
		if err := p.stopSoftwareIMS(worker.ID, !policyKeepsRadioOff(pol)); err != nil {
			return policyApplyResult{ICCID: iccid, Reason: "software_ims_stop_failed", Err: err}
		}
	}
	if res, stopped := check(); stopped {
		return res
	}
	var effective config.DeviceConfig
	if err := p.withOwnedPolicyEffect(owner, transition, pol.Revision, func(config.DeviceConfig) error {
		p.mu.Lock() // the config lock: a background start reads these fields
		applyPolicyToWorker(worker, pol, class)
		effective = worker.Config
		p.mu.Unlock()
		return nil
	}); err != nil {
		if res, stopped := policyEffectStopped(iccid, err); stopped {
			return res
		}
		return policyApplyResult{ICCID: iccid, Reason: "apply_failed", Err: err}
	}
	logger.Info("已投影卡策略", "device", worker.ID, "iccid", iccid,
		"network", effective.NetworkEnabled, "vowifi", effective.VoWiFiEnabled,
		"airplane", effective.AirplaneEnabled, "reason", reason)
	// Apply the current SIM's RF restrictions before inspecting or queuing MBN.
	// Keep the shared operation lease while temporarily releasing the transition
	// lock: inspection needs that lock, and a queued writer must wait for us.
	radioSuppressed := shouldSuppressCellularRadio(effective)
	if radioSuppressed {
		if res, stopped := policyEffectStopped(iccid, p.enterAirplaneModeOwned(owner, transition, pol.Revision, reason)); stopped {
			return res
		}
	}
	nativeEnabled := IsNativeVoLTEMode(effective.PhoneMode) && PhoneServiceEnabled(effective) && !effective.AirplaneEnabled
	if !nativeEnabled && !modemVoiceHandoff {
		p.stopNativeVoLTE(worker.ID, reason)
	}
	var mbnPending bool
	var mbnErr error
	if reason != "mbn_operation_finished" && p.mbnService != nil {
		transition.Unlock()
		mbnPending, mbnErr = p.reconcileMBN(worker)
		transition.Lock()
		// A save restarts the round; a config change without one is the caller's.
		if res, stopped := check(); stopped {
			return res
		}
		if p.workerConfig(worker) != effective {
			return policyApplyResult{ICCID: iccid, Reason: "policy_changed", Err: errors.New("MBN 检查期间设备策略已改变，请按当前策略重试")}
		}
		if (mbnPending || mbnErr != nil) && !radioSuppressed {
			return policyApplyResult{ICCID: iccid, Reason: "mbn_policy", Err: mbnErr}
		}
	}

	// 三态分支：VoWiFi / 纯飞行 / 在线(含连网)。射频模式按策略真正切换，
	// 补齐此前“airplane 字段被投影但从不执行”的缺口。
	switch {
	case effective.AirplaneEnabled:
		// 飞行优先：蜂窝软件电话可以保持开启，只关射频和流量。
	case PhoneServiceEnabled(effective) && PhoneModeCampsOnCell(effective.PhoneMode):
		// 蜂窝软件电话 / 原生 VoLTE：射频保持在线以驻网。网络开着才连上网数据。
		if res, stopped := p.policyRadioOnline(owner, transition, pol.Revision, reason); stopped {
			return res
		}
	case PhoneServiceEnabled(effective):
		// WiFi calling：先关射频，再停数据。不要等 VoWiFi 启动后再补飞。
		if res, stopped := policyEffectStopped(iccid, p.enterAirplaneModeOwned(owner, transition, pol.Revision, reason)); stopped {
			return res
		}
		if res, stopped := p.policyNetworkPreference(owner, transition, pol.Revision); stopped {
			return res
		}
	default:
		// 在线待机或连网：飞行关着就驻网；网络开关只决定是否拉起数据。
		if res, stopped := p.policyRadioOnline(owner, transition, pol.Revision, reason); stopped {
			return res
		}
	}
	if res, stopped := check(); stopped {
		return res
	}
	if nativeEnabled {
		// Carrier policy can project a software IMS mode into native VoLTE.
		if finishNativeTransition != nil {
			finishNativeTransition()
			finishNativeTransition = nil
		}
		p.clearDesiredVoWiFiRecoverState(worker.ID)
		p.scheduleNativeVoLTE(worker.ID, reason)
	} else {
		if PhoneServiceEnabled(effective) && !UsesModemPhoneControl(effective.PhoneMode) && !cellularSoftwarePhoneHeld(worker, pol) {
			p.scheduleDesiredVoWiFiRecover(worker.ID, reason, time.Now())
		} else {
			p.clearDesiredVoWiFiRecoverState(worker.ID)
		}
	}
	if res, stopped := check(); stopped {
		return res
	}
	if err := p.reconcileModemVoice(worker); err != nil {
		return policyApplyResult{ICCID: iccid, Reason: "modem_voice_failed", Err: err}
	}
	// A save during the steps above is applied by the next round, not reported
	// applied here.
	if res, stopped := check(); stopped {
		return res
	}
	if mbnPending || mbnErr != nil {
		return policyApplyResult{ICCID: iccid, Reason: "mbn_policy", Err: mbnErr}
	}
	return policyApplyResult{Applied: true, ICCID: iccid, Reason: reason}
}

// policyKeepsRadioOff reports whether projecting pol leaves the cellular radio off.
func policyKeepsRadioOff(pol cardpolicy.Policy) bool {
	return shouldSuppressCellularRadio(config.DeviceConfig{
		AirplaneEnabled: pol.AirplaneEnabled,
		VoWiFiEnabled:   pol.VoWiFiEnabled,
		PhoneMode:       pol.PhoneMode,
	})
}

// policyRadioOnline leaves flight mode and applies the network preference, each
// as an effect of the decision made on revision.
func (p *Pool) policyRadioOnline(owner policyOwner, transition *policyTransition, revision uint64, reason string) (policyApplyResult, bool) {
	if res, stopped := policyEffectStopped(owner.iccid, p.withOwnedPolicyEffect(owner, transition, revision, func(config.DeviceConfig) error {
		p.exitAirplaneModeIfNeeded(owner.worker, reason)
		return nil
	})); stopped {
		return res, true
	}
	return p.policyNetworkPreference(owner, transition, revision)
}

// policyNetworkPreference waits for cellular registration outside the effect,
// then connects or disconnects data as an effect of the decision made on revision.
func (p *Pool) policyNetworkPreference(owner policyOwner, transition *policyTransition, revision uint64) (policyApplyResult, bool) {
	w := owner.worker
	err := p.ensureRegistrationForNetworkPreference(w, p.workerConfig(w))
	if err == nil {
		err = p.withOwnedPolicyEffect(owner, transition, revision, func(cfg config.DeviceConfig) error {
			return p.networkPreferenceEffect(w, cfg, false)
		})
	}
	if res, stopped := policyEffectStopped(owner.iccid, err); stopped {
		return res, true
	}
	if err != nil {
		logger.Warn("应用网络偏好失败", "device", w.ID, "err", err)
	}
	return policyApplyResult{}, false
}

// enterAirplaneModeOwned stops the registration run outside the effect, then
// turns data and the radio off as an effect of the decision made on revision.
// A decision already stale does not stop the registration run either.
func (p *Pool) enterAirplaneModeOwned(owner policyOwner, transition *policyTransition, revision uint64, reason string) error {
	if err := p.checkPolicyDecision(owner, transition, revision); err != nil {
		return err
	}
	p.prepareAirplaneMode(owner.worker, reason)
	err := p.withOwnedPolicyEffect(owner, transition, revision, func(config.DeviceConfig) error {
		p.airplaneModeEffect(owner.worker, reason)
		return nil
	})
	if err != nil {
		// Refused: the suppression set for it follows the current config again,
		// under the lock the config writers take.
		transition.effects.Lock()
		owner.worker.setCellularRadioSuppressed(shouldSuppressCellularRadio(p.workerConfig(owner.worker)))
		transition.effects.Unlock()
	}
	return err
}
