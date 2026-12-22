package device

import (
	"errors"
	"fmt"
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
	// pending comes with Reason policy_revision_pending: the device's policy
	// coordination keeps applying the latest revision under the same owner.
	pending *pendingPolicyApply
}

// policyLeftUnapplied reports whether res ended without the latest revision
// applied and without anyone to apply it: anything but applied, an MBN change
// handed to the MBN operation (which applies the policy again when it ends),
// or no card policy at all (no resolver). A caller must not go on as if the
// policy were applied.
func policyLeftUnapplied(res policyApplyResult) bool {
	switch {
	case res.Applied, res.Reason == "mbn_policy" && res.Err == nil, res.Reason == "" && res.Err == nil:
		return false
	}
	return true
}

// policyLeftUnappliedBeforeIdentity is policyLeftUnapplied for an apply that
// may run before the SIM identity is refreshed: no ICCID yet, or an owner the
// refresh has yet to confirm, leaves the apply to the one after the refresh.
// The finalize checks its own token and owner after each step.
func policyLeftUnappliedBeforeIdentity(res policyApplyResult) bool {
	return res.Reason != "iccid_empty" && res.Reason != "owner_changed" && policyLeftUnapplied(res)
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

// applyPolicyOwned applies the current revision of the owner's card policy.
// Still behind repeated saves, the result is pending, not applied, and the
// device's policy coordination goes on applying the latest revision.
func (p *Pool) applyPolicyOwned(req policyApplyRequest) policyApplyResult {
	res := p.applyPolicyRounds(req)
	if res.Reason == "policy_revision_pending" {
		res.pending = p.continuePolicyApply(req)
	}
	return res
}

// applyPolicyRounds applies the current revision of the owner's card policy. A
// save during the apply ends that round; the next round, under the same owner,
// applies the newer revision. Still behind after the last round, the result is
// pending.
func (p *Pool) applyPolicyRounds(req policyApplyRequest) policyApplyResult {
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
	decision := policyDecision{owner: owner, revision: pol.Revision} // carried by the background starts below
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
	// radioRes: a radio-off that failed while the policy still required it; the
	// round goes on and then reports it instead of applied.
	var radioRes policyApplyResult
	if radioSuppressed {
		res, stopped := p.policyRadioOff(owner, transition, pol.Revision, reason)
		if stopped {
			return res
		}
		radioRes = res
	}
	nativeEnabled := IsNativeVoLTEMode(effective.PhoneMode) && PhoneServiceEnabled(effective) && !effective.AirplaneEnabled
	if !nativeEnabled && !modemVoiceHandoff {
		if res, stopped := check(); stopped {
			return res
		}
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
	// dataRes: a data start that did not come up; the round goes on with the
	// phone services and then reports it instead of applied.
	var dataRes policyApplyResult
	switch {
	case effective.AirplaneEnabled:
		// 飞行优先：蜂窝软件电话可以保持开启，只关射频和流量。
	case PhoneServiceEnabled(effective) && PhoneModeCampsOnCell(effective.PhoneMode):
		// 蜂窝软件电话 / 原生 VoLTE：射频保持在线以驻网。网络开着才连上网数据。
		res, stopped := p.policyRadioOnline(owner, transition, pol.Revision, reason)
		if stopped {
			return res
		}
		dataRes = res
	case PhoneServiceEnabled(effective):
		// WiFi calling：先关射频，再停数据。不要等 VoWiFi 启动后再补飞。
		offRes, stopped := p.policyRadioOff(owner, transition, pol.Revision, reason)
		if stopped {
			return offRes
		}
		radioRes = offRes
		res, stopped := p.policyNetworkPreference(owner, transition, pol.Revision)
		if stopped {
			return res
		}
		dataRes = res
	default:
		// 在线待机或连网：飞行关着就驻网；网络开关只决定是否拉起数据。
		res, stopped := p.policyRadioOnline(owner, transition, pol.Revision, reason)
		if stopped {
			return res
		}
		dataRes = res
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
		p.scheduleNativeVoLTEFor(worker.ID, reason, &decision)
	} else {
		if PhoneServiceEnabled(effective) && !UsesModemPhoneControl(effective.PhoneMode) && !cellularSoftwarePhoneHeld(worker, pol) {
			p.scheduleDesiredVoWiFiRecoverFor(worker.ID, reason, time.Now(), &decision)
		} else {
			p.clearDesiredVoWiFiRecoverState(worker.ID)
		}
	}
	if res, stopped := check(); stopped {
		return res
	}
	if err := p.reconcileModemVoice(worker, decision); err != nil {
		if res, stopped := policyEffectStopped(iccid, err); stopped {
			return res
		}
		return policyApplyResult{ICCID: iccid, Reason: "modem_voice_failed", Err: err}
	}
	// A save during the steps above is applied by the next round, not reported
	// applied here.
	if res, stopped := check(); stopped {
		return res
	}
	if radioRes.Reason != "" {
		return radioRes
	}
	if mbnPending || mbnErr != nil {
		return policyApplyResult{ICCID: iccid, Reason: "mbn_policy", Err: mbnErr}
	}
	if dataRes.Reason != "" {
		return dataRes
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

// policyRadioOff turns the radio off as an effect of the decision made on
// revision. A non-stopped result with a Reason reports a radio-off that failed
// while the current config still required it; a refusal for ownership or
// revision stops the round, and a config that no longer turns the radio off is
// not a failure.
func (p *Pool) policyRadioOff(owner policyOwner, transition *policyTransition, revision uint64, reason string) (policyApplyResult, bool) {
	err := p.enterAirplaneModeOwned(owner, transition, revision, reason)
	if res, stopped := policyEffectStopped(owner.iccid, err); stopped {
		return res, true
	}
	if err != nil {
		return policyApplyResult{ICCID: owner.iccid, Reason: "radio_off_failed", Err: err}, false
	}
	return policyApplyResult{}, false
}

// policyRadioOnline leaves flight mode and applies the network preference, each
// as an effect of the decision made on revision. A non-stopped result with a
// Reason reports a data start that did not come up.
func (p *Pool) policyRadioOnline(owner policyOwner, transition *policyTransition, revision uint64, reason string) (policyApplyResult, bool) {
	if res, stopped := policyEffectStopped(owner.iccid, p.withOwnedPolicyEffect(owner, transition, revision, func(cfg config.DeviceConfig) error {
		if shouldSuppressCellularRadio(cfg) { // the config changed since, without a save
			logger.Info("当前配置要求关射频，不按策略退出飞行模式", "device", owner.worker.ID, "reason", reason)
			return nil
		}
		p.exitAirplaneModeIfNeeded(owner.worker, reason)
		return nil
	})); stopped {
		return res, true
	}
	return p.policyNetworkPreference(owner, transition, revision)
}

// maxDataStartAttempts bounds preparing a data start again after the effect
// found the state or the config changed since it was prepared.
const maxDataStartAttempts = 2

// policyNetworkPreference waits for cellular registration and prepares a data
// start outside the effect, then connects or disconnects data as an effect of
// the decision made on revision. A prepared start the effect did not take is
// torn down after the effect: its bearer never reaches the host. The effect
// never dials itself; a dial it finds needed is prepared again outside it. A
// prepared start that did not come up is reported, not only logged: no
// controller redials it.
func (p *Pool) policyNetworkPreference(owner policyOwner, transition *policyTransition, revision uint64) (policyApplyResult, bool) {
	w := owner.worker
	var err error
	for attempt := 1; ; attempt++ {
		var staged *stagedDataStart
		staged, err = p.prepareDataStartOwned(owner, transition, revision)
		if err == nil {
			err = p.withOwnedPolicyEffect(owner, transition, revision, func(cfg config.DeviceConfig) error {
				if staged != nil {
					return p.commitDataStart(w, cfg, staged)
				}
				if p.dataStartNeedsDial(w, cfg) {
					if w.shouldAbortCellularRegistration() {
						return errDataStartRadioSuppressed
					}
					return errDataStartNeedsPrepare
				}
				return p.networkPreferenceEffect(w, cfg, true)
			})
		}
		retry := errors.Is(err, errDataStartNeedsPrepare) ||
			(staged != nil && !staged.used && errors.Is(err, errDataStartFailed))
		if staged != nil && !staged.used {
			p.abortDataStart(w, staged, err)
		}
		if res, stopped := policyEffectStopped(owner.iccid, err); stopped {
			return res, true
		}
		if !retry || attempt == maxDataStartAttempts {
			break
		}
		logger.Info("数据连接预备后状态已变，重新预备", "device", w.ID, "attempt", attempt, "err", err)
	}
	if errors.Is(err, errDataStartFailed) || errors.Is(err, errDataStartNeedsPrepare) || errors.Is(err, errDataInterfaceMapping) {
		logger.Warn("按策略启动数据连接失败", "device", w.ID, "revision", revision, "err", err)
		return policyApplyResult{ICCID: owner.iccid, Reason: "data_start_failed", Err: err}, false
	}
	if err != nil {
		logger.Warn("应用网络偏好失败", "device", w.ID, "err", err)
	}
	return policyApplyResult{}, false
}

var (
	// errDataStartRadioSuppressed reports a data start the radio no longer allows.
	errDataStartRadioSuppressed = errors.New("射频已被飞行、WiFi calling 或 MBN 操作抑制，数据连接不上线")
	// errDataStartNeedsPrepare reports an effect that found a dial needed
	// without a prepared start, or a start prepared for a config changed since.
	errDataStartNeedsPrepare = errors.New("数据连接需要在锁外重新预备")
	// errDataStartFailed marks a prepared data start the controller failed to
	// prepare or to commit.
	errDataStartFailed = errors.New("数据连接未上线")
)

// stagedDataStart is a data connection prepared outside the policy effect.
type stagedDataStart struct {
	commit, abort func() error
	dial          dataStartConfig // the config the bearer was dialled for
	used          bool            // the effect committed it
}

// dataStartConfig is the part of the config a bearer is dialled for.
type dataStartConfig struct{ apn, ipVersion, iface string }

func dataStartConfigOf(cfg config.DeviceConfig) dataStartConfig {
	return dataStartConfig{apn: cfg.APN, ipVersion: cfg.IPVersion, iface: cfg.Interface}
}

// dataStartNeedsDial reports whether applying cfg's preference would dial on a
// controller that can prepare the dial instead.
func (p *Pool) dataStartNeedsDial(w *Worker, cfg config.DeviceConfig) bool {
	nc := w.NetworkController()
	_, ok := nc.(stagedConnector)
	return ok && cfg.NetworkEnabled && !p.IsVoWiFiActive(w.ID) && !nc.IsConnected()
}

// prepareDataStartOwned waits for registration, then prepares the data start
// the current config asks for, if the decision is still current after the
// wait: a stale one activates no bearer.
func (p *Pool) prepareDataStartOwned(owner policyOwner, transition *policyTransition, revision uint64) (*stagedDataStart, error) {
	w := owner.worker
	if err := p.ensureRegistrationForNetworkPreference(w, p.workerConfig(w)); err != nil {
		return nil, err
	}
	if p.dataStartRegisteredHook != nil {
		p.dataStartRegisteredHook()
	}
	if err := p.checkPolicyDecision(owner, transition, revision); err != nil {
		return nil, err
	}
	return p.prepareDataStart(w, p.workerConfig(w))
}

// prepareDataStart does the slow part of the data start cfg asks for, bearer
// activation, outside the policy effect so that a save is not held up by it.
// It returns nil when there is nothing to start or the controller cannot
// stage; the effect then applies the preference as before.
func (p *Pool) prepareDataStart(w *Worker, cfg config.DeviceConfig) (*stagedDataStart, error) {
	if !p.dataStartNeedsDial(w, cfg) {
		return nil, nil
	}
	if w.shouldAbortCellularRegistration() {
		return nil, errDataStartRadioSuppressed
	}
	nc := w.NetworkController()
	if err := w.beforeDataConnect(nc, cfg); err != nil {
		return nil, err
	}
	commit, abort, err := nc.(stagedConnector).PrepareConnect()
	if err != nil {
		if nc.IsConnected() { // the controller's own redial came up meanwhile
			return nil, fmt.Errorf("%w: %w", errDataStartNeedsPrepare, err)
		}
		return nil, fmt.Errorf("%w: %w", errDataStartFailed, err)
	}
	return &stagedDataStart{commit: commit, abort: abort, dial: dataStartConfigOf(cfg)}, nil
}

// commitDataStart puts a prepared data connection online as an effect: the
// owner and revision are checked, and the radio and the current config must
// still allow data. A config changed since without a save is applied instead,
// a changed APN or IP family by preparing again.
func (p *Pool) commitDataStart(w *Worker, cfg config.DeviceConfig, staged *stagedDataStart) error {
	nc := w.NetworkController()
	if !cfg.NetworkEnabled || p.IsVoWiFiActive(w.ID) || nc.IsConnected() {
		return p.networkPreferenceEffect(w, cfg, true)
	}
	if w.shouldAbortCellularRegistration() {
		return errDataStartRadioSuppressed
	}
	if staged.dial != dataStartConfigOf(cfg) {
		return errDataStartNeedsPrepare
	}
	// PrepareConnect has resolved the actual data interface. Only a current
	// policy may map it, and netifd must run before commit assigns addresses.
	if err := w.mapBeforeDataConnect(); err != nil {
		return err
	}
	if err := staged.commit(); err != nil {
		return fmt.Errorf("%w: %w", errDataStartFailed, err)
	}
	staged.used = true
	if err := w.afterDataConnect(nc); err != nil {
		return err
	}
	p.refreshIPs(w, true)
	return nil
}

// abortDataStart tears down a prepared start the effect did not take, after the
// effect, and says why and whether the teardown worked.
func (p *Pool) abortDataStart(w *Worker, staged *stagedDataStart, cause error) {
	if err := staged.abort(); err != nil {
		logger.Warn("撤销预备的数据连接失败", "device", w.ID, "cause", cause, "err", err)
		return
	}
	logger.Info("预备的数据连接未上线，已撤销", "device", w.ID, "cause", cause)
}

// enterAirplaneModeOwned stops the registration run outside the effect, then
// turns data and the radio off as an effect of the decision made on revision.
// A decision already stale does not stop the registration run either. It
// returns the decision's refusal, or why the radio is not off while the current
// config still turns it off.
func (p *Pool) enterAirplaneModeOwned(owner policyOwner, transition *policyTransition, revision uint64, reason string) error {
	if err := p.checkPolicyDecision(owner, transition, revision); err != nil {
		return err
	}
	p.prepareAirplaneMode(owner.worker, reason)
	if p.airplanePreparedHook != nil {
		p.airplanePreparedHook()
	}
	var qmiErr error
	if err := p.airplaneEffectOwned(owner, transition, revision, reason, func() {
		qmiErr = p.airplaneModeOverQMI(owner.worker, reason)
	}); err != nil || qmiErr == nil {
		return err
	}
	// The AT fallback waits for the AT port outside the policy locks.
	return p.radioOffOverATOwned(owner, transition, revision, reason, qmiErr)
}

// airplaneEffectOwned runs effect as an effect of the decision made on revision
// while the current config still turns the radio off.
func (p *Pool) airplaneEffectOwned(owner policyOwner, transition *policyTransition, revision uint64, reason string, effect func()) error {
	err := p.withOwnedPolicyEffect(owner, transition, revision, func(cfg config.DeviceConfig) error {
		if !shouldSuppressCellularRadio(cfg) { // the config changed since, without a save
			owner.worker.setCellularRadioSuppressed(false)
			logger.Info("当前配置不再要求关射频，不按策略进入飞行模式", "device", owner.worker.ID, "reason", reason)
			return nil
		}
		effect()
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
