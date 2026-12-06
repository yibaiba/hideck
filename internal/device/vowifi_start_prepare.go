package device

import (
	"context"
	"fmt"

	"github.com/yibaiba/hideck/internal/vowifihost"
)

type voWiFiStartRequest struct {
	deviceID     string
	reason       string
	generation   uint64
	owned        func() error
	cellularCall bool
}

// Accept the task before hardware preparation. Its preparation and start share
// the same cancellable lifecycle slot; API callers can release management locks.
func (p *Pool) startVoWiFiOwned(ctx context.Context, req voWiFiStartRequest) (*VoWiFiStartTask, error) {
	if ctx == nil {
		ctx = p.ctx
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := p.CheckMBNIdle(req.deviceID); err != nil {
		return nil, err
	}
	if p.IsESIMSwitching(req.deviceID) {
		return nil, fmt.Errorf("设备 %s 正在切卡，暂不允许启动 VoWiFi", req.deviceID)
	}
	p.voWiFiStartMu.Lock()
	if err := ctx.Err(); err != nil {
		p.voWiFiStartMu.Unlock()
		return nil, err
	}
	if err := req.owned(); err != nil {
		p.voWiFiStartMu.Unlock()
		return nil, err
	}
	if task := p.runningVoWiFiStartLocked(req.deviceID, false); task != nil {
		p.voWiFiStartMu.Unlock()
		return task, nil
	}
	if p.liveVoWiFiCommandLocked(req.deviceID) || stoppedRuntime(p.voWiFiHost(), req.deviceID) {
		p.voWiFiStartMu.Unlock()
		return nil, fmt.Errorf("%w: 设备 %s", ErrVoWiFiOldTaskExiting, req.deviceID)
	}
	task := p.registerVoWiFiStartLocked(vowifihost.LifecycleCommand{
		DeviceID: req.deviceID, Kind: vowifihost.LifecycleCommandEnable,
		Reason: req.reason, Generation: req.generation,
		Prepare: p.prepareOwnedVoWiFi(req),
	})
	task.cellularCall = req.cellularCall
	p.voWiFiStartMu.Unlock()
	p.voWiFiHost().ClearIdleStartupState(req.deviceID)
	p.launchVoWiFiStart(task, req.reason)
	return task, nil
}

func (p *Pool) prepareOwnedVoWiFi(req voWiFiStartRequest) func(context.Context) (bool, error) {
	return func(ctx context.Context) (proceed bool, err error) {
		defer func() { p.voWiFiHost().RecordCommandFailure(ctx, req.deviceID, err) }()
		owned := func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return req.owned()
		}
		if err = owned(); err != nil {
			return false, err
		}
		w := p.GetWorker(req.deviceID)
		if req.cellularCall && w != nil && p.workerConfig(w).PhoneMode == "cellular" {
			if err = p.EnsureCellularData(ctx, req.deviceID); err != nil {
				return false, err
			}
		}
		proceed, err = p.prepareVoWiFiEnable(ctx, req.deviceID, owned)
		if err == nil {
			err = owned()
		}
		return proceed, err
	}
}

func (p *Pool) stopCellularIdleDuringPreparation(ctx context.Context, deviceID string) error {
	if !vowifihost.InLifecycle(ctx, deviceID) {
		return p.StopVoWiFiRuntimeForCellularIdle(deviceID)
	}
	if err := p.voWiFiHost().DrainRuntime(ctx, deviceID, "cellular_on_demand_idle"); err != nil {
		return err
	}
	return p.RestoreRadioAfterVoWiFi(deviceID)
}

func (p *Pool) followOrStartVoWiFiOwned(ctx context.Context, req voWiFiStartRequest) (*VoWiFiStartTask, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := req.owned(); err != nil {
		return nil, err
	}
	p.voWiFiStartMu.Lock()
	task := p.runningVoWiFiStartLocked(req.deviceID, false)
	p.voWiFiStartMu.Unlock()
	if task != nil || p.IsVoWiFiActive(req.deviceID) {
		return task, nil
	}
	return p.startVoWiFiOwned(ctx, req)
}
