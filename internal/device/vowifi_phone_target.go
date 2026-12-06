package device

import (
	"context"

	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/vowifihost"
)

type PhoneTarget struct {
	Mode         string
	DataStrategy string
}

func (p *Pool) PhoneTargetTransitionPending(deviceID string) bool {
	p.voWiFiStartMu.Lock()
	defer p.voWiFiStartMu.Unlock()
	task := p.runningVoWiFiStartLocked(deviceID, false)
	return task != nil && task.target != nil
}

func (p *Pool) WorkerPhoneTarget(deviceID string) PhoneTarget {
	w := p.GetWorker(deviceID)
	if w == nil {
		return PhoneTarget{}
	}
	cfg := p.workerConfig(w)
	target := PhoneTarget{Mode: cfg.PhoneMode, DataStrategy: cfg.DataStrategy}
	if target.Mode == "" {
		target.Mode = PhoneModeWiFi
	}
	if target.DataStrategy == "" {
		target.DataStrategy = "on_demand"
	}
	return target
}

// ChangePhoneTargetAsync saves no configuration until the previous command and
// runtime have really exited. The caller has already persisted the desired policy.
func (p *Pool) ChangePhoneTargetAsync(deviceID string, target PhoneTarget) *VoWiFiStartTask {
	host := p.voWiFiHost()
	p.voWiFiStartMu.Lock()
	if task := p.runningVoWiFiStartLocked(deviceID, false); task != nil && task.target != nil && *task.target == target {
		p.voWiFiStartMu.Unlock()
		return task
	}
	p.voWiFiStartMu.Unlock()
	worker := p.GetWorker(deviceID)
	simGeneration := worker.SIMIdentityGeneration()
	generation := host.InvalidateForCommand(deviceID, "phone_mode_change")
	owned := func() error {
		current := p.GetWorker(deviceID)
		if p.ctx.Err() != nil {
			return p.ctx.Err()
		}
		if current != worker || current.SIMIdentityGeneration() != simGeneration || host.CurrentLifecycleGeneration(deviceID) != generation {
			return ErrVoWiFiStartSuperseded
		}
		return nil
	}
	req := voWiFiStartRequest{deviceID: deviceID, reason: "phone_mode_change", generation: generation, owned: owned}
	p.voWiFiStartMu.Lock()
	task := p.registerVoWiFiStartLocked(vowifihost.LifecycleCommand{
		DeviceID: deviceID, Kind: vowifihost.LifecycleCommandRestart,
		Reason: req.reason, Generation: generation, QueueTimeout: voWiFiStopWaitTimeout,
		Prepare: p.preparePhoneTarget(req, target),
	})
	task.target = &target
	p.voWiFiStartMu.Unlock()
	p.launchVoWiFiStart(task, req.reason)
	return task
}

func (p *Pool) preparePhoneTarget(req voWiFiStartRequest, target PhoneTarget) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		if err := req.owned(); err != nil {
			return false, err
		}
		if err := p.voWiFiHost().DrainRuntime(ctx, req.deviceID, req.reason); err != nil {
			return false, err
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if err := req.owned(); err != nil {
			return false, err
		}
		if w := p.GetWorker(req.deviceID); w != nil {
			p.updateWorkerConfig(w, func(cfg *config.DeviceConfig) {
				cfg.PhoneMode, cfg.DataStrategy = target.Mode, target.DataStrategy
				cfg.VoWiFiEnabled = true
				applyPhoneRadioPolicy(cfg)
				w.setCellularRadioSuppressed(shouldSuppressCellularRadio(*cfg))
			})
		}
		return p.prepareOwnedVoWiFi(req)(ctx)
	}
}
