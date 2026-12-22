package device

import (
	"errors"
	"fmt"
	"time"

	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/esim"
	"github.com/yibaiba/hideck/pkg/logger"
)

func (p *Pool) handleESIMSwitchAfter(deviceID string, token uint64) {
	s, ok := p.resolvePostSwitchSnapshotIfToken(deviceID, token)
	if !ok {
		return
	}
	defer p.endSwitch(deviceID, s.SwitchToken)
	w := p.GetWorker(deviceID)
	if w == nil {
		p.failSwitch(s, deviceID, errPolicyOwnerChanged)
		return
	}
	r, err := p.switchRecoveryFor(w, s)
	if err != nil {
		p.failSwitch(s, deviceID, err)
		return
	}
	p.broadcastVoWiFiStateChange(deviceID)
	owner, err := r.confirmTarget()
	if err != nil {
		if r.holdUnknown(err) && r.snapshot.TargetICCID != "" {
			p.schedulePostSwitchIdentityRefreshes(w.ID, r.snapshot)
		}
		return
	}
	if err := r.applyConfirmed(owner); err != nil {
		p.failSwitch(s, deviceID, err)
		return
	}
	p.markESIMSwitchPhaseIfToken(deviceID, s.SwitchToken, esim.SwitchPhaseDone)
	if w.EsimMgr != nil && p.esimSwitchOwnerCurrent(deviceID, w, s) {
		w.EsimMgr.WarmOverviewAsync("post_switch_finalize")
	}
}

func (p *Pool) endSwitch(id string, token uint64) {
	if token != 0 {
		p.clearESIMSwitchIfToken(id, token)
		return
	}
	p.switchMu.Lock()
	defer p.switchMu.Unlock()
	if p.switchTokens[id] == 0 {
		delete(p.switchContexts, id)
		delete(p.switchingDevices, id)
	}
}

func (r switchRecovery) confirmTarget() (policyOwner, error) {
	p, w, s := r.pool, r.worker, r.snapshot
	start := time.Now()
	if !p.waitPostSwitchCoreReady(w.ID, w, s) || !r.current() {
		return policyOwner{}, errPolicyOwnerChanged
	}
	coreMS := time.Since(start).Milliseconds()
	result := p.runPostSwitchConvergence(w.ID, s.SwitchToken, w, s)
	if !r.current() {
		return policyOwner{}, errPolicyOwnerChanged
	}
	if !result.Ready {
		return policyOwner{}, fmt.Errorf("SIM 收敛失败: %s", result.Reason)
	}
	p.markESIMSwitchPhaseIfToken(w.ID, s.SwitchToken, esim.SwitchPhaseIdentityRefresh)
	identityStart := time.Now()
	owner, err := r.pollIdentity(postSwitchIdentityPollTimeout, postSwitchIdentityPollInterval)
	if err != nil {
		return policyOwner{}, err
	}
	identityMS := time.Since(identityStart).Milliseconds()
	if !r.current() {
		return policyOwner{}, errPolicyOwnerChanged
	}
	p.markESIMSwitchPhaseIfToken(w.ID, s.SwitchToken, esim.SwitchPhaseRuntimeRestore)
	runtimeMS := p.refreshPostSwitchRuntime(w.ID, w)
	logger.Info("切卡后 finalize 阶段耗时", "device", w.ID, "identity_ready", true, "core_ready_wait_ms", coreMS,
		"identity_refresh_ms", identityMS, "runtime_refresh_ms", runtimeMS, "finalize_total_ms", time.Since(start).Milliseconds())
	return owner, nil
}

// Apply only the confirmed profile's policy. The old flight and data state
// describes the previous profile, and cannot authorize a new connection.
func (r switchRecovery) applyConfirmed(owner policyOwner) error {
	if err := r.restoreConfirmed(owner); err != nil {
		return err
	}
	t := r.pool.policyTransitionFor(r.worker.ID)
	t.Lock()
	defer t.Unlock()
	if r.currentLocked(t) {
		r.completeLocked()
	}
	return nil
}

func (r switchRecovery) restoreConfirmed(owner policyOwner) error {
	if !r.current() {
		return errPolicyOwnerChanged
	}
	if r.pool.policyResolver == nil {
		return r.applyDeviceConfig(owner)
	}
	for r.current() {
		err := r.applyRevision(owner)
		if !errors.Is(err, errPolicyRevisionChanged) {
			return err
		}
	}
	return errPolicyOwnerChanged
}

func (r switchRecovery) applyRevision(owner policyOwner) error {
	p, w, s := r.pool, r.worker, r.snapshot
	res := p.applySwitchPolicy(owner, s.SwitchToken)
	if policyLeftUnapplied(res) {
		p.failESIMSwitchPolicyUnapplied(w.ID, s.SwitchToken, res.Reason, res.Err)
		if res.Err != nil {
			return fmt.Errorf("卡策略未应用（%s）: %w", res.Reason, res.Err)
		}
		return fmt.Errorf("卡策略未应用（%s）", res.Reason)
	}
	if !r.current() {
		return errPolicyOwnerChanged
	}
	if !res.Applied { // MBN owns the next policy application.
		return nil
	}
	return r.finishRevision(policyDecision{owner: owner, revision: res.revision}, res.recoverVoWiFi)
}

func (p *Pool) applySwitchPolicy(owner policyOwner, token uint64) policyApplyResult {
	id := owner.worker.ID
	transition := p.policyTransitionFor(id)
	transition.Lock()
	if token != 0 && !p.isLatestSwitchToken(id, token) {
		transition.Unlock()
		return policyApplyResult{Reason: "owner_changed", Err: errPolicyOwnerChanged}
	}
	p.setESIMSwitchPolicyPendingIfToken(id, token, true)
	transition.Unlock()
	defer p.setESIMSwitchPolicyPendingIfToken(id, token, false)
	res := p.applyPolicyOwned(policyApplyRequest{owner: owner, reason: "esim_switched"})
	if res.pending != nil {
		return res.pending.wait()
	}
	return res
}

// Wait for the SIM without holding policy locks. Submit the asynchronous
// recovery only after ending this switch, with its original decision.
func (r switchRecovery) finishRevision(d policyDecision, recoverVoWiFi bool) error {
	p, w, s := r.pool, r.worker, r.snapshot
	var gateErr error
	recoverVoWiFi = recoverVoWiFi && !p.lebaraUKRecoverBlocksVoWiFi(w.ID)
	if recoverVoWiFi {
		p.markESIMSwitchPhaseIfToken(w.ID, s.SwitchToken, esim.SwitchPhaseVoWiFiRestore)
		gateErr = p.waitPostSwitchSIMAuthReady(w.ID, w)
		if !r.current() {
			return errPolicyOwnerChanged
		}
		if gateErr == nil && (d.owner.protectedSIM || p.shouldWaitLebaraUKHomeIdentity(w, s)) {
			gateErr = p.waitLebaraUKHomeIdentity(p.Context(), w, d.owner.iccid)
		}
	}
	t := p.policyTransitionFor(w.ID)
	t.Lock()
	defer t.Unlock()
	if !r.currentLocked(t) {
		return errPolicyOwnerChanged
	}
	return p.withOwnedPolicyEffect(d.owner, t, d.revision, func(cfg config.DeviceConfig) error {
		if gateErr != nil {
			if errors.Is(gateErr, ErrLebaraUKFlippedIMSI) {
				gateErr = errors.Join(gateErr, p.launchLebaraUKIdentityRecover(w, d.owner.iccid, false, true))
			}
			return fmt.Errorf("切卡后 SIM 鉴权未就绪: %w", gateErr)
		}
		p.markESIMSwitchPhaseIfToken(w.ID, s.SwitchToken, esim.SwitchPhaseDone)
		r.completeLocked()
		p.startConfirmedPhone(d, cfg, recoverVoWiFi)
		return nil
	})
}

// Called under the transition and policy commit locks after clearing the
// switch flag. The background starts still validate this exact decision.
func (p *Pool) startConfirmedPhone(d policyDecision, cfg config.DeviceConfig, recoverVoWiFi bool) {
	if !PhoneServiceEnabled(cfg) {
		return
	}
	id := d.owner.worker.ID
	switch {
	case IsNativeVoLTEMode(cfg.PhoneMode):
		if !cfg.AirplaneEnabled {
			p.scheduleNativeVoLTEFor(id, "esim_switched", &d)
		}
	case IsModemVoiceMode(cfg.PhoneMode):
		if !cfg.AirplaneEnabled && p.modemVoiceCtl != nil {
			p.modemVoiceCtl.EnableFor(p.Context(), id, d)
		}
	case recoverVoWiFi && !p.lebaraUKRecoverBlocksVoWiFi(id):
		p.clearDesiredVoWiFiRecoverState(id)
		if !p.scheduleDesiredVoWiFiRecoverFor(id, "esim_switched", time.Now(), &d) {
			logger.Info("切卡完成，已有 VoWiFi 任务或正在等待重试", "device", id)
		}
	}
}

// Pools without a card resolver use the device preference after confirming
// identity. A successful switch must never replay the previous SIM's settings.
func (r switchRecovery) applyDeviceConfig(owner policyOwner) error {
	p, w, s := r.pool, r.worker, r.snapshot
	cfg := p.workerConfig(w)
	if cfg.VoWiFiEnabled && !UsesModemPhoneControl(cfg.PhoneMode) {
		err := p.waitPostSwitchSIMAuthReady(w.ID, w)
		if !r.current() {
			return errPolicyOwnerChanged
		}
		return p.restorePostSwitchConnectivity(w.ID, w, s, err, true)
	}
	t := p.policyTransitionFor(w.ID)
	t.Lock()
	defer t.Unlock()
	if !r.currentLocked(t) {
		return errPolicyOwnerChanged
	}
	return p.withOwnedPolicyEffect(owner, t, 0, func(cfg config.DeviceConfig) error {
		if resolvedBackendMode(cfg) == backend.BackendPCSC {
			return nil
		}
		class, err := ClassifyWorkerLebaraUK(w)
		if err != nil {
			return err
		}
		if class.IsLebara || owner.protectedSIM || shouldSuppressCellularRadio(cfg) {
			w.setCellularRadioSuppressed(true)
			return p.airplaneModeOverQMI(w, "esim_switched")
		}
		if w.Backend == nil {
			return errors.New("设备后端不可用")
		}
		w.setCellularRadioSuppressed(false)
		if err := w.Backend.SetOperatingMode(p.Context(), backend.ModeOnline); err != nil {
			return err
		}
		if err := p.networkPreferenceEffect(w, cfg, false); err != nil {
			return err
		}
		if IsNativeVoLTEMode(cfg.PhoneMode) && PhoneServiceEnabled(cfg) {
			r.completeLocked()
			p.startConfirmedPhone(policyDecision{owner: owner}, cfg, false)
		}
		return nil
	})
}

func (p *Pool) failSwitch(s esimSwitchContext, id string, cause error) {
	p.switchMu.Lock()
	p.failESIMSwitchOutcomeLocked(id, s.SwitchToken, "switch_finalize_failed", cause)
	p.switchMu.Unlock()
	p.markESIMSwitchPhaseIfToken(id, s.SwitchToken, esim.SwitchPhaseDegraded)
	logger.Warn("切卡收尾未完成", "device", id, "switch_token", s.SwitchToken, "err", cause)
}
