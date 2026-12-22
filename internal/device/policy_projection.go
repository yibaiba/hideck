package device

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/cardpolicy"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/pkg/logger"
)

// cellularDataAllowed reports whether the software IMS path may bring up data.
// 驻网和流量分开：飞行关射频；网络只控制数据。
var suppressHostInternetPath = func(worker *Worker) {
	if worker == nil || worker.QMICore == nil {
		return
	}
	worker.QMICore.SuppressHostDataInterface()
}

func cellularDataAllowed(phoneMode, dataStrategy string, networkEnabled bool) bool {
	if strings.TrimSpace(phoneMode) != "cellular" {
		return false
	}
	return dataStrategy == "always" || networkEnabled
}

func shouldSuppressCellularRadio(cfg config.DeviceConfig) bool {
	if cfg.AirplaneEnabled {
		return true
	}
	// WiFi calling 关射频。蜂窝软件电话和原生 VoLTE 都要驻网。
	return PhoneServiceEnabled(cfg) && !PhoneModeCampsOnCell(cfg.PhoneMode)
}

// shouldEnterAirplaneOnDeviceBind 绑定设备时就要关射频：默认 VoWiFi / 飞行都不能先驻网。
func shouldEnterAirplaneOnDeviceBind(cfg config.DeviceConfig) bool {
	return shouldSuppressCellularRadio(cfg)
}

// effectiveCardPhonePolicy applies the RF lock before checking the mode.
func effectiveCardPhonePolicy(w *Worker, p cardpolicy.Policy, class LebaraUKClass) cardpolicy.Policy {
	if class.IsLebara {
		p.PhoneMode = PhoneModeWiFi
		p.AirplaneEnabled = true
		p.NetworkEnabled = false
	}
	if w.CheckPhoneModeSupported(p.PhoneMode) != nil {
		p.VoWiFiEnabled = false
	}
	return p
}

// applyPolicyToWorker projects the effective policy without persisting it.
func applyPolicyToWorker(w *Worker, p cardpolicy.Policy, class LebaraUKClass) {
	if w == nil {
		return
	}
	w.Config.NetworkEnabled = p.NetworkEnabled
	w.Config.VoWiFiEnabled = p.VoWiFiEnabled
	w.Config.AirplaneEnabled = p.AirplaneEnabled
	w.Config.PhoneMode = p.PhoneMode
	w.Config.DataStrategy = p.DataStrategy
	if PhoneServiceEnabled(w.Config) {
		if PhoneModeCampsOnCell(p.PhoneMode) {
			if p.AirplaneEnabled {
				w.Config.NetworkEnabled = false
			} else if cellularAlwaysData(w.Config) {
				w.Config.NetworkEnabled = true
			}
		} else {
			w.Config.AirplaneEnabled = true
			w.Config.NetworkEnabled = false
		}
	}
	if !class.IsLebara {
		forceSoftwareIMSBlockedToVoLTE(w, p)
	}
	w.Config.IPVersion = strings.TrimSpace(p.IPVersion)
	if w.Config.IPVersion == "" {
		w.Config.IPVersion = "v4"
	}
	w.Config.APN = strings.TrimSpace(p.APN)
	w.Config.SMSEnabled = true // SMS 恒开
	// 用投影后的有效网络开关。WiFi calling 已强制关流量，启动失败不得借此把射频拉回来。
	w.restoreNetworkAfterVoWiFi = w.Config.NetworkEnabled
	w.setCellularRadioSuppressed(shouldSuppressCellularRadio(w.Config))
}

func withConnectHoldRF(cfg config.DeviceConfig) config.DeviceConfig {
	cfg.ConnectHoldRF = true
	return cfg
}

func (p *Pool) clearConnectHoldRF(w *Worker) {
	if w != nil {
		p.updateWorkerConfig(w, func(c *config.DeviceConfig) { c.ConnectHoldRF = false })
	}
}

// holdRadioOffOnConnect 连接期暂扣射频：控制口刚恢复时先 RFOff，不改卡策略里的 AirplaneEnabled。
// 成功（已飞或刚切到 RFOff）后清掉 ConnectHoldRF，避免 QMI 后台重试再打一轮飞。
func (p *Pool) holdRadioOffOnConnect(w *Worker, reason string) {
	if w == nil {
		return
	}
	if reason == "" {
		reason = "connect_hold_rf"
	}
	w.setCellularRadioSuppressed(true)
	if p != nil && p.ctx != nil {
		_ = w.cancelRadioRegistrationReconcile(p.ctx, reason)
	}
	if nc := w.NetworkController(); nc != nil && nc.IsConnected() {
		_ = w.StopNetwork()
	}
	w.clearCachedIP()
	if w.Backend == nil {
		return
	}
	ctrl, ok := w.Backend.(backend.OperatingModeController)
	if !ok {
		logger.Warn("设备不支持射频控制，无法在连接期暂扣射频", "device", w.ID, "reason", reason)
		p.clearConnectHoldRF(w)
		return
	}
	if cur, err := ctrl.GetOperatingMode(p.ctx); err == nil && isPersistFlightOperatingMode(cur) {
		logger.Info("连接期射频已处于飞行，保持暂扣", "device", w.ID, "reason", reason)
		p.clearConnectHoldRF(w)
		return
	}
	if err := ctrl.SetOperatingMode(p.ctx, backend.ModeRFOff); err != nil {
		logger.Warn("连接期暂扣射频失败", "device", w.ID, "reason", reason, "err", err)
		if p.radioOffOverAT(w, reason, err) {
			// AT+CFUN=4 may not persist: keep ConnectHoldRF so the QMI
			// recovery path can hold the radio again.
			logger.Info("连接期已用 AT 暂扣射频，QMI 恢复后再补持久飞行", "device", w.ID, "reason", reason)
		}
		return
	}
	p.clearConnectHoldRF(w)
	logger.Info("连接期已暂扣射频", "device", w.ID, "reason", reason)
}

// applyAfterQMIControlReady QMI 后台起来后收口：身份已在则按卡策略投影，
// 不再无条件 RFOff。身份未到且仍要先飞时才 hold 一次。
func (p *Pool) applyAfterQMIControlReady(worker *Worker, reason string) {
	if p == nil || worker == nil {
		return
	}
	if worker.CurrentICCID() != "" {
		p.clearConnectHoldRF(worker)
		p.resolveAndApplyPolicy(worker, reason)
		return
	}
	if worker.Config.ConnectHoldRF {
		p.holdRadioOffOnConnect(worker, "connect_hold_rf")
	}
	if err := p.applyNetworkPreference(worker); err != nil {
		logger.Warn("QMI 控制面就绪后应用网络偏好失败", "device", worker.ID, "reason", reason, "err", err)
	}
}

// enterAirplaneModeFromPolicy 按策略进入纯飞行：先断数据网，再把射频切到 RFOff。
// 已处于飞行则跳过。设备不支持射频控制时仅告警。
func (p *Pool) enterAirplaneModeFromPolicy(w *Worker, reason string) {
	if w == nil {
		return
	}
	p.prepareAirplaneMode(w, reason)
	p.airplaneModeEffect(w, reason)
}

// prepareAirplaneMode suppresses cellular registration and waits for its run to
// stop: the slow part of entering flight mode.
func (p *Pool) prepareAirplaneMode(w *Worker, reason string) {
	w.setCellularRadioSuppressed(true)
	if p.ctx != nil {
		_ = w.cancelRadioRegistrationReconcile(p.ctx, reason)
	}
}

// airplaneModeEffect turns data and the radio off.
func (p *Pool) airplaneModeEffect(w *Worker, reason string) {
	if qmiErr := p.airplaneModeOverQMI(w, reason); qmiErr != nil && p.radioOffOverAT(w, reason, qmiErr) {
		logger.Info("已按策略进入飞行模式", "device", w.ID, "reason", reason)
	}
}

// airplaneModeOverQMI turns data off, and the radio off over the backend. It
// returns the error of setting the mode, for the caller's AT fallback.
func (p *Pool) airplaneModeOverQMI(w *Worker, reason string) error {
	if nc := w.NetworkController(); nc != nil && nc.IsConnected() {
		_ = w.StopNetwork()
	}
	w.clearCachedIP()
	ctrl, ok := w.Backend.(backend.OperatingModeController)
	if !ok {
		logger.Warn("设备不支持射频控制，无法投影飞行模式", "device", w.ID, "reason", reason)
		return nil
	}
	if cur, err := ctrl.GetOperatingMode(p.ctx); err == nil && isPersistFlightOperatingMode(cur) {
		return nil
	}
	if err := ctrl.SetOperatingMode(p.ctx, backend.ModeRFOff); err != nil {
		logger.Warn("投影飞行模式失败", "device", w.ID, "reason", reason, "err", err)
		return err
	}
	logger.Info("已按策略进入飞行模式", "device", w.ID, "reason", reason)
	return nil
}

// exitAirplaneModeIfNeeded 当设备当前处于飞行(RFOff/LowPower)且策略不要求飞行时，切回 Online。
func (p *Pool) exitAirplaneModeIfNeeded(owner policyOwner, reason string) error {
	w := owner.worker
	if w == nil || resolvedBackendMode(w.Config) == backend.BackendPCSC {
		return nil
	}
	ctrl, ok := w.Backend.(backend.OperatingModeController)
	if !ok {
		return nil
	}
	cur, err := ctrl.GetOperatingMode(p.Context())
	if err != nil {
		return fmt.Errorf("读取飞行模式失败: %w", err)
	}
	if !isFlightOperatingMode(cur) {
		return nil
	}
	// A SIM indication may arrive while the modem reads its operating mode.
	if err := p.validatePolicyOwner(owner, p.policyTransitionFor(w.ID)); err != nil {
		return err
	}
	if err := ctrl.SetOperatingMode(p.Context(), backend.ModeOnline); err != nil {
		return fmt.Errorf("退出飞行模式失败: %w", err)
	}
	logger.Info("已按策略退出飞行模式", "device", w.ID, "reason", reason)
	return nil
}

// CurrentICCIDForDevice 返回指定设备当前 worker 的 ICCID（无 worker 或未就绪返回空串）。
func (p *Pool) CurrentICCIDForDevice(deviceID string) string {
	if p == nil {
		return ""
	}
	w := p.GetWorker(deviceID)
	if w == nil {
		return ""
	}
	return w.CurrentICCID()
}

// SetPolicyResolver 注入卡策略解析器（cmd/hideck 启动时调用）。
func (p *Pool) SetPolicyResolver(r cardpolicy.Resolver) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.policyResolver = r
	p.mu.Unlock()
}

const (
	radioOffATTimeout      = 15 * time.Second
	radioOffATQueryTimeout = 3 * time.Second
	// Wait for the AT port at most this long; the command timeouts above start
	// only once the port is held. radioOffOverAT waits wherever its caller is.
	// radioOffOverATThen, for the policy decisions and enforceLebaraUKRadioOff,
	// waits holding neither the effects lock nor the card commit lock, and
	// takes them (the commit lock for a policy decision only) to send
	// AT+CFUN=4, whose response timeout is radioOffATTimeout.
	radioOffATGateWait = 5 * time.Second
)

// radioOffOverAT turns the radio off over the AT port when QMI cannot reach
// the modem (hideck#94: the QMI control channel hung for two hours while the
// AT port kept answering). An explicit QMI failure, such as a DMS rejection, is
// the answer and is not retried over AT. The Quectel AT manual does not say
// whether AT+CFUN=4 survives a modem restart, so nothing relies on it; a later
// policy projection re-evaluates the policy. Both commands are bound to w and
// are refused when a new Worker with the same ID replaced it before or while
// waiting for the AT port.
func (p *Pool) radioOffOverAT(w *Worker, reason string, qmiErr error) bool {
	if !p.radioOffATEligible(w, reason, qmiErr) {
		return false
	}
	ctx := p.radioOffATContext()
	setResponse, err := p.executeATContextFor(ctx, radioOffATSetRequest(w), w, radioOffATGateWait)
	if radioOffATSet(w, reason, qmiErr, setResponse, err) != nil {
		return false
	}
	queryResponse, err := p.executeATContextFor(ctx, radioOffATQueryRequest(w), w, radioOffATGateWait)
	return radioOffATReadBack(w, reason, qmiErr, setResponse, queryResponse, err) == nil
}

// radioOffOverATOwned is radioOffOverAT for a decision made on revision: the
// owner, revision and current config are checked again after the AT port wait.
// It returns the effect's refusal or why the radio is not off.
func (p *Pool) radioOffOverATOwned(owner policyOwner, transition *policyTransition, revision uint64, reason string, qmiErr error) error {
	return p.radioOffOverATThen(owner.worker, reason, qmiErr, func(send func()) error {
		return p.airplaneEffectOwned(owner, transition, revision, reason, send)
	})
}

// radioOffOverATThen is radioOffOverAT with the slow waits outside the policy
// locks. It holds the AT port first, then has commit take the effects lock,
// check that the radio-off is still due and call send for AT+CFUN=4, and reads
// the mode back after commit. Every radio-off AT fallback that holds the
// effects lock goes through here, so all take the AT port before the effects
// lock. It returns commit's refusal, nil when commit finds the radio-off no
// longer due, and otherwise why the radio is not off, wrapping the underlying
// errors: qmiErr when AT is not tried, or the AT port wait, AT+CFUN=4 or its
// read-back failing.
func (p *Pool) radioOffOverATThen(w *Worker, reason string, qmiErr error, commit func(send func()) error) error {
	if !p.radioOffATEligible(w, reason, qmiErr) {
		return qmiErr
	}
	ctx := p.radioOffATContext()
	set := radioOffATSetRequest(w)
	worker, release, err := p.acquireATFor(ctx, guardedAT{request: set, expected: w, wait: radioOffATGateWait})
	if err != nil {
		// A Worker replaced, a SIM changed or a save meanwhile is the decision's
		// refusal, and a config that no longer turns the radio off needs no
		// AT+CFUN=4 (commit logs it); otherwise the AT port could not be had.
		due := false
		if refusal := commit(func() { due = true }); refusal != nil {
			logRadioOffATRefused(w, reason, qmiErr, refusal, err)
			return refusal
		}
		if !due {
			return nil
		}
		logger.Warn("QMI 关射频失败，拿不到 AT 口，未发 AT+CFUN=4", "device", w.ID, "reason", reason,
			"qmi_err", qmiErr, "at_err", err)
		return fmt.Errorf("QMI 关射频失败（%w），拿不到 AT 口，未发 AT+CFUN=4: %w", qmiErr, err)
	}
	defer release()
	var setResponse string
	var setErr error
	sent := false
	if err := commit(func() {
		setResponse, setErr = p.executeWorkerAT(ctx, worker, set)
		sent = true
	}); !sent {
		if err != nil {
			logRadioOffATRefused(w, reason, qmiErr, err, nil)
		}
		return err
	}
	if err := radioOffATSet(w, reason, qmiErr, setResponse, setErr); err != nil {
		return err
	}
	queryResponse, err := p.executeWorkerAT(ctx, worker, radioOffATQueryRequest(w))
	if err := radioOffATReadBack(w, reason, qmiErr, setResponse, queryResponse, err); err != nil {
		return err
	}
	logger.Info("已按策略进入飞行模式", "device", w.ID, "reason", reason)
	return nil
}

func logRadioOffATRefused(w *Worker, reason string, qmiErr, refusal, atErr error) {
	logger.Info("QMI 关射频失败，等 AT 口期间决定已过期，不发 AT+CFUN=4", "device", w.ID, "reason", reason,
		"qmi_err", qmiErr, "refusal", refusal, "at_err", atErr)
}

// radioOffATEligible reports whether qmiErr calls for the AT fallback: QMI did
// not reach the modem, rather than answering with a failure.
func (p *Pool) radioOffATEligible(w *Worker, reason string, qmiErr error) bool {
	if p == nil || w == nil || w.Backend == nil || w.Backend.Mode() != backend.BackendQMI {
		return false
	}
	if p.ctx != nil && p.ctx.Err() != nil {
		// The Pool is shutting down: no warning here and no AT; the radio is
		// not off, so the caller still gets the QMI failure.
		return false
	}
	if message := fmt.Sprint(qmiErr); !qmiErrorIndicatesCTLWedged(message) && !qmiErrorIndicatesTransportDown(message) {
		logger.Warn("QMI 关射频收到明确失败，不改走 AT", "device", w.ID, "reason", reason, "qmi_err", qmiErr)
		return false
	}
	return true
}

func (p *Pool) radioOffATContext() context.Context {
	if p.ctx == nil {
		return context.Background()
	}
	return p.ctx
}

func radioOffATSetRequest(w *Worker) ATRequest {
	return ATRequest{DeviceID: w.ID, Command: "AT+CFUN=4", Timeout: radioOffATTimeout}
}

func radioOffATQueryRequest(w *Worker) ATRequest {
	return ATRequest{DeviceID: w.ID, Command: "AT+CFUN?", Timeout: radioOffATQueryTimeout}
}

// radioOffATSet reports why AT+CFUN=4 was not answered with OK, and logs it.
func radioOffATSet(w *Worker, reason string, qmiErr error, setResponse string, err error) error {
	if err != nil {
		logger.Warn("QMI 关射频失败，AT+CFUN=4 也失败", "device", w.ID, "reason", reason,
			"qmi_err", qmiErr, "set_response", strings.TrimSpace(setResponse), "at_err", err)
		return fmt.Errorf("QMI 关射频失败（%w），AT+CFUN=4 也失败（响应 %q）: %w", qmiErr, strings.TrimSpace(setResponse), err)
	}
	// The serial session returns a bare ERROR as a plain response with no
	// error, so check the final result code here.
	if !atFinalOK(setResponse) {
		logger.Warn("QMI 关射频失败，AT+CFUN=4 没有返回 OK", "device", w.ID, "reason", reason,
			"qmi_err", qmiErr, "set_response", strings.TrimSpace(setResponse))
		return fmt.Errorf("QMI 关射频失败（%w），AT+CFUN=4 没有返回 OK: %q", qmiErr, strings.TrimSpace(setResponse))
	}
	return nil
}

// radioOffATReadBack reports why AT+CFUN? did not read back 4 after
// AT+CFUN=4, and logs the outcome.
func radioOffATReadBack(w *Worker, reason string, qmiErr error, setResponse, queryResponse string, err error) error {
	if err != nil {
		logger.Warn("QMI 关射频失败，AT+CFUN=4 后读回 AT+CFUN? 失败", "device", w.ID, "reason", reason,
			"qmi_err", qmiErr, "set_response", strings.TrimSpace(setResponse),
			"query_response", strings.TrimSpace(queryResponse), "at_err", err)
		return fmt.Errorf("QMI 关射频失败（%w），AT+CFUN=4 后读回 AT+CFUN? 失败（响应 %q）: %w", qmiErr, strings.TrimSpace(queryResponse), err)
	}
	if fun, ok := parseCFUN(queryResponse); !ok || fun != 4 {
		logger.Warn("QMI 关射频失败，AT+CFUN=4 后读回不是 4", "device", w.ID, "reason", reason,
			"qmi_err", qmiErr, "set_response", strings.TrimSpace(setResponse),
			"query_response", strings.TrimSpace(queryResponse))
		return fmt.Errorf("QMI 关射频失败（%w），AT+CFUN=4 后读回不是 4: %q", qmiErr, strings.TrimSpace(queryResponse))
	}
	logger.Warn("QMI 关射频失败，已改用 AT 关射频（不保证模组重启后保持）", "device", w.ID, "reason", reason,
		"qmi_err", qmiErr)
	return nil
}

// atFinalOK reports whether the first final result code in the response is
// OK. Lines before it (echo, intermediate results) and URCs after it are
// ignored.
func atFinalOK(response string) bool {
	for _, line := range strings.Split(response, "\n") {
		switch line = strings.TrimSpace(line); {
		case line == "OK":
			return true
		case line == "ERROR", strings.HasPrefix(line, "+CME ERROR:"), strings.HasPrefix(line, "+CMS ERROR:"):
			return false
		}
	}
	return false
}

// parseCFUN reads <fun> from the first "+CFUN: <fun>" line, skipping the
// echo and any URC lines.
func parseCFUN(response string) (int, bool) {
	for _, line := range strings.Split(response, "\n") {
		value, found := strings.CutPrefix(strings.TrimSpace(line), "+CFUN:")
		if !found {
			continue
		}
		fun, err := strconv.Atoi(strings.TrimSpace(value))
		return fun, err == nil
	}
	return 0, false
}
