package device

import (
	"context"
	"fmt"
	"strings"

	"github.com/iniwex5/vowifi-go/runtimehost"
	"github.com/iniwex5/vowifi-go/runtimehost/messaging"
	"github.com/yibaiba/hideck/internal/vowifihost"
	"github.com/yibaiba/hideck/pkg/smscodec"
)

type WiFiCallingHealthSnapshot = vowifihost.WiFiCallingHealthSnapshot

func (p *Pool) GetVoWiFiApp() *runtimehost.Instance {
	return p.GetVoWiFiAppForDevice()
}

func (p *Pool) GetVoWiFiAppForDevice(deviceID ...string) *runtimehost.Instance {
	if len(deviceID) > 0 && deviceID[0] != "" {
		return p.voWiFiHost().Instance(deviceID[0])
	} else {
		for _, app := range p.voWiFiHost().Instances() {
			return app
		}
	}

	return nil
}

func (p *Pool) GetAllVoWiFiApps() map[string]*runtimehost.Instance {
	return p.voWiFiHost().Instances()
}

func (p *Pool) SendVoWiFiSMS(ctx context.Context, deviceID, to, text string) error {
	_, err := p.SendVoWiFiSMSWithResult(ctx, deviceID, to, text)
	return err
}

func (p *Pool) SendVoWiFiSMSWithResult(ctx context.Context, deviceID, to, text string) (messaging.SendOutcome, error) {
	return p.SendVoWiFiSMSWithOptions(ctx, deviceID, to, text, smscodec.SubmitOptions{})
}

func (p *Pool) SendVoWiFiSMSWithOptions(ctx context.Context, deviceID, to, text string, opts smscodec.SubmitOptions) (messaging.SendOutcome, error) {
	worker := p.GetWorker(deviceID)
	check := p.outboundOwnerCheck(worker)
	if err := p.authorizeSMS(ctx, outboundSMSRequest{Worker: worker, To: to, Text: text, Options: opts}); err != nil {
		return messaging.SendOutcome{}, err
	}
	return p.sendVoWiFiSMS(ctx, voWiFiSMSSendRequest{
		DeviceID: deviceID, To: to, Text: text, Check: check,
		Acquire: func() (func(), error) { return p.acquireOutboundOperation(worker) },
		Options: messaging.SendOptions{Encoding: string(opts.Encoding)},
	})
}

func (p *Pool) sendVoWiFiSMS(ctx context.Context, request voWiFiSMSSendRequest) (messaging.SendOutcome, error) {
	waitCtx, cancel := context.WithTimeout(contextOrBackground(ctx), voWiFiSMSSendRecoveryTimeout)
	defer cancel()
	updates, unsubscribe := p.SubscribeVoWiFiState(request.DeviceID)
	defer unsubscribe()
	sendRequest := request
	sendRequest.Updates = updates
	sendRequest.Runtime = func() voWiFiSMSRuntime { return p.voWiFiHost().Instance(request.DeviceID) }
	return sendVoWiFiSMSWhenReady(waitCtx, sendRequest)
}

func (p *Pool) IsVoWiFiActive(deviceID string) bool {
	return p.voWiFiHost().Active(deviceID)
}

// SetVoWiFiSMSMemoryFull tells the IMS receiver whether the host can store MT SMS.
func (p *Pool) SetVoWiFiSMSMemoryFull(deviceID string, full bool) {
	if p == nil {
		return
	}
	if inst := p.voWiFiHost().Instance(deviceID); inst != nil {
		inst.SetSMSMemoryFull(full)
	}
}

func (p *Pool) ShouldRouteSMSViaVoWiFi(deviceID string) bool {
	if p == nil {
		return false
	}
	// An old IMS runtime may still be tearing down during a mode switch.
	if w := p.GetWorker(deviceID); w != nil && IsModemVoiceMode(w.Config.PhoneMode) {
		return false
	}
	if p.IsVoWiFiActive(deviceID) {
		return true
	}
	worker := p.GetWorker(deviceID)
	if worker == nil || !worker.Config.VoWiFiEnabled {
		return false
	}
	if IsNativeVoLTEMode(worker.Config.PhoneMode) {
		return false
	}
	return strings.TrimSpace(worker.Config.PhoneMode) != "cellular" ||
		strings.TrimSpace(worker.Config.DataStrategy) == "always"
}

// SendVoWiFiUSSD 通过 VoWiFi 发送 USSD 请求（首轮）。
func (p *Pool) SendVoWiFiUSSD(ctx context.Context, deviceID, command string) (*messaging.USSDResult, error) {
	if inst := p.voWiFiHost().Instance(deviceID); inst != nil {
		svc := inst.Service()
		if svc == nil {
			return nil, fmt.Errorf("设备 %s 的 VoWiFi IMS 服务未就绪", deviceID)
		}
		return svc.SendUSSD(ctx, command)
	}
	return nil, fmt.Errorf("设备 %s 的 VoWiFi 未启动", deviceID)
}

// ContinueVoWiFiUSSD 在已有 VoWiFi USSD 会话中发送后续输入。
func (p *Pool) ContinueVoWiFiUSSD(ctx context.Context, deviceID, sessionID, input string) (*messaging.USSDResult, error) {
	if inst := p.voWiFiHost().Instance(deviceID); inst != nil {
		svc := inst.Service()
		if svc == nil {
			return nil, fmt.Errorf("设备 %s 的 VoWiFi IMS 服务未就绪", deviceID)
		}
		return svc.ContinueUSSD(ctx, sessionID, input)
	}
	return nil, fmt.Errorf("设备 %s 的 VoWiFi 未启动", deviceID)
}

// CancelVoWiFiUSSD 取消 VoWiFi USSD 会话。
func (p *Pool) CancelVoWiFiUSSD(ctx context.Context, deviceID, sessionID string) error {
	if inst := p.voWiFiHost().Instance(deviceID); inst != nil {
		svc := inst.Service()
		if svc == nil {
			return fmt.Errorf("设备 %s 的 VoWiFi IMS 服务未就绪", deviceID)
		}
		return svc.CancelUSSD(ctx, sessionID)
	}
	return fmt.Errorf("设备 %s 的 VoWiFi 未启动", deviceID)
}

func (p *Pool) GetVoWiFiStatus() (enabled bool, deviceID string, status string) {
	for devID, inst := range p.voWiFiHost().Instances() {
		if inst == nil {
			return true, devID, "VoWiFi: STOPPED"
		}
		return true, devID, inst.Status()
	}
	return false, "", "未初始化"
}

func (p *Pool) GetVoWiFiStatusAll() map[string]string {
	result := make(map[string]string)
	for devID, inst := range p.voWiFiHost().Instances() {
		result[devID] = inst.Status()
	}
	return result
}

func (p *Pool) GetVoWiFiObs(deviceID string) map[string]interface{} {
	if inst := p.voWiFiHost().Instance(deviceID); inst != nil {
		return inst.Obs()
	}
	return nil
}

func (p *Pool) GetVoWiFiRuntimeState(deviceID string) (runtimehost.State, bool) {
	return p.voWiFiHost().State(deviceID)
}

func (p *Pool) GetWiFiCallingHealth(deviceID string) (WiFiCallingHealthSnapshot, bool) {
	return p.voWiFiHost().WiFiCallingHealth(deviceID)
}

func (p *Pool) SubscribeVoWiFiState(deviceID string) (<-chan runtimehost.State, func()) {
	return p.voWiFiHost().SubscribeState(deviceID)
}

func (p *Pool) GetVoWiFiRuntimeSnapshot(deviceID string) (vowifihost.StateSnapshot, bool) {
	return p.voWiFiHost().Snapshot(deviceID)
}

func (p *Pool) recordVoWiFiStartupState(deviceID string, state runtimehost.State) {
	p.voWiFiHost().RecordStartupState(deviceID, state)
}

func (p *Pool) clearVoWiFiStartupState(deviceID string) {
	p.voWiFiHost().ClearStartupState(deviceID)
}

func (p *Pool) clearVoWiFiStartupStateAndBroadcast(deviceID string) {
	p.voWiFiHost().ClearStartupStateAndBroadcast(deviceID)
}

func (p *Pool) broadcastVoWiFiStateChange(deviceID string) {
	p.voWiFiHost().BroadcastState(deviceID)
}
