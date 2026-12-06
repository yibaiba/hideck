package device

import (
	"context"
	"fmt"
	"time"

	qmimanager "github.com/iniwex5/quectel-qmi-go/pkg/manager"
	"github.com/yibaiba/hideck/pkg/logger"
)

type voWiFiReadyStart struct {
	owner               workerLifecycleOwner
	lifecycleGeneration uint64
}

func waitForCondition(ctx context.Context, interval time.Duration, check func() bool) error {
	if check() {
		return nil
	}
	if interval <= 0 {
		interval = 100 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if check() {
				return nil
			}
		}
	}
}

func (p *Pool) waitWorkerReady(deviceID string, timeout time.Duration) error {
	waitCtx, cancel := context.WithTimeout(p.ctx, timeout)
	defer cancel()
	return waitForCondition(waitCtx, 200*time.Millisecond, func() bool {
		w := p.GetWorker(deviceID)
		if w == nil {
			return false
		}
		return w.IsDeviceHealthy()
	})
}

func (p *Pool) waitRadioRecoveryReady(deviceID string, timeout time.Duration) error {
	w := p.GetWorker(deviceID)
	if w == nil {
		return fmt.Errorf("设备 %s 不存在", deviceID)
	}
	waitCtx, cancel := context.WithTimeout(p.ctx, timeout)
	defer cancel()

	if b, ok := w.Backend.(interface {
		GetUIMReadiness(context.Context) (qmimanager.UIMReadiness, error)
	}); ok {
		return waitForCondition(waitCtx, 500*time.Millisecond, func() bool {
			rdy, err := b.GetUIMReadiness(waitCtx)
			if err != nil {
				return false
			}
			return rdy.Reason == qmimanager.UIMReadinessReady
		})
	}
	if w.QMICore != nil {
		return w.QMICore.WaitIdentityReady(waitCtx)
	}
	if w.Modem != nil {
		if !w.Modem.WaitReady(timeout) {
			return context.DeadlineExceeded
		}
		return nil
	}
	return nil
}

func (p *Pool) waitQMICoreReady(deviceID string, timeout time.Duration) error {
	return p.waitQMICoreReadyContext(p.ctx, deviceID, timeout)
}

func (p *Pool) waitQMICoreReadyContext(ctx context.Context, deviceID string, timeout time.Duration) error {
	w := p.GetWorker(deviceID)
	if w == nil {
		return fmt.Errorf("设备 %s 不存在", deviceID)
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if b, ok := w.Backend.(interface {
		GetUIMReadiness(context.Context) (qmimanager.UIMReadiness, error)
	}); ok {
		return waitForCondition(waitCtx, 500*time.Millisecond, func() bool {
			rdy, err := b.GetUIMReadiness(waitCtx)
			if err != nil {
				return false
			}
			return rdy.Reason == qmimanager.UIMReadinessReady
		})
	}
	if w.QMICore != nil {
		return w.QMICore.WaitIdentityReady(waitCtx)
	}
	return nil
}

func (p *Pool) WaitQMICoreReady(deviceID string, timeout time.Duration) error {
	return p.waitQMICoreReady(deviceID, timeout)
}

func (p *Pool) waitQMIControlReady(deviceID string, timeout time.Duration) error {
	w := p.GetWorker(deviceID)
	if w == nil {
		return fmt.Errorf("设备 %s 不存在", deviceID)
	}
	waitCtx, cancel := context.WithTimeout(p.ctx, timeout)
	defer cancel()

	if b, ok := w.Backend.(interface {
		GetUIMReadiness(context.Context) (qmimanager.UIMReadiness, error)
	}); ok {
		return waitForCondition(waitCtx, 500*time.Millisecond, func() bool {
			rdy, err := b.GetUIMReadiness(waitCtx)
			if err != nil {
				return false
			}
			return rdy.ControlReady
		})
	}
	if w.QMICore != nil {
		return w.QMICore.WaitControlReady(waitCtx)
	}
	return nil
}

func (p *Pool) WaitQMIControlReady(deviceID string, timeout time.Duration) error {
	return p.waitQMIControlReady(deviceID, timeout)
}

func (p *Pool) WaitWorkerReady(deviceID string, timeout time.Duration) error {
	return p.waitWorkerReady(deviceID, timeout)
}

func (p *Pool) WorkerExists(deviceID string) bool {
	return p.GetWorker(deviceID) != nil
}

func (p *Pool) IsSwitching(deviceID string) bool {
	return p.IsESIMSwitching(deviceID)
}

func (p *Pool) captureVoWiFiReadyStart(worker *Worker) voWiFiReadyStart {
	if p == nil || worker == nil {
		return voWiFiReadyStart{}
	}
	owner := workerLifecycleOwner{worker: worker, generation: worker.generation}
	if !p.workerLifecycleOwnerCurrent(owner) {
		return voWiFiReadyStart{}
	}
	generation := p.voWiFiHost().CurrentOrInitLifecycleGeneration(worker.ID)
	return voWiFiReadyStart{owner: owner, lifecycleGeneration: generation}
}

// enableVoWiFiWhenReady waits for the captured Worker, then submits an
// ownership-bound lifecycle command. Removal invalidates its generation.
func (p *Pool) enableVoWiFiWhenReady(start voWiFiReadyStart, timeout time.Duration, reason string) error {
	if !p.workerLifecycleOwnerCurrent(start.owner) || start.lifecycleGeneration == 0 {
		return fmt.Errorf("等待启动 VoWiFi 的设备已被移除或替换")
	}
	deviceID := start.owner.worker.ID
	if err := p.waitQMICoreReady(deviceID, timeout); err != nil {
		return fmt.Errorf("等待设备 %s 身份就绪失败(%s): %w", deviceID, reason, err)
	}
	if err := p.waitWorkerReady(deviceID, timeout); err != nil {
		return fmt.Errorf("等待设备 %s 就绪失败(%s): %w", deviceID, reason, err)
	}
	if !p.workerLifecycleOwnerCurrent(start.owner) {
		return fmt.Errorf("设备 %s 就绪期间已被移除或替换", deviceID)
	}
	if err := p.enableVoWiFi(deviceID, start.lifecycleGeneration); err != nil {
		return err
	}
	if !p.workerLifecycleOwnerCurrent(start.owner) ||
		p.voWiFiHost().CurrentLifecycleGeneration(deviceID) != start.lifecycleGeneration {
		return fmt.Errorf("设备 %s 的 VoWiFi 自动启动已因设备生命周期变化而失效", deviceID)
	}
	return nil
}

func (p *Pool) EnableVoWiFi(deviceID string) error {
	return p.enableVoWiFi(deviceID, 0)
}

// prepareVoWiFiEnable runs the checks and mode handoffs that precede the
// lifecycle command. It reports false when the request was handled without a
// software IMS start (native VoLTE, cellular idle). owned, when set, is checked
// before each hardware action: a retired caller changes nothing.
func (p *Pool) prepareVoWiFiEnable(ctx context.Context, deviceID string, owned func() error) (bool, error) {
	if owned == nil {
		owned = func() error { return nil }
	}
	if err := p.CheckMBNIdle(deviceID); err != nil {
		return false, err
	}
	if p.IsESIMSwitching(deviceID) {
		return false, fmt.Errorf("设备 %s 正在切卡，暂不允许启动 VoWiFi", deviceID)
	}
	if w := p.GetWorker(deviceID); w != nil {
		cfg := p.workerConfig(w)
		if err := w.CheckPhoneModeSupported(cfg.PhoneMode); err != nil {
			return false, err
		}
		if IsNativeVoLTEMode(cfg.PhoneMode) {
			if err := owned(); err != nil {
				return false, err
			}
			return false, p.EnableNativeVoLTE(deviceID)
		}
		if IsModemVoiceMode(cfg.PhoneMode) {
			return false, fmt.Errorf("设备 %s: %w", deviceID, ErrModemVoiceSoftwareIMS)
		}
	}
	if err := owned(); err != nil {
		return false, err
	}
	p.stopNativeVoLTE(deviceID, "enable_vowifi")
	if err := p.stopModemVoice(deviceID); err != nil {
		return false, err
	}
	if w := p.GetWorker(deviceID); w != nil && p.workerConfig(w).PhoneMode == "cellular" {
		if err := owned(); err != nil {
			return false, err
		}
		cfg := p.workerConfig(w)
		if cfg.AirplaneEnabled {
			logger.Info("蜂窝飞行：待机不建 SWu 隧道", "device", deviceID)
			return false, p.stopCellularIdleDuringPreparation(ctx, deviceID)
		}
		if cfg.DataStrategy != "always" {
			if nc := w.NetworkController(); nc == nil || !nc.IsConnected() {
				logger.Info("蜂窝 on_demand：待机不建 SWu 隧道，拨号时再连数据", "device", deviceID)
				return false, p.stopCellularIdleDuringPreparation(ctx, deviceID)
			}
		} else if err := p.EnsureCellularData(ctx, deviceID); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (p *Pool) enableVoWiFi(deviceID string, lifecycleGeneration uint64) error {
	generation, owned := p.voWiFiStartOwner(p.ctx, deviceID)
	if lifecycleGeneration != 0 && generation != lifecycleGeneration {
		return ErrVoWiFiStartSuperseded
	}
	if w := p.GetWorker(deviceID); w != nil && IsNativeVoLTEMode(p.workerConfig(w).PhoneMode) {
		_, err := p.prepareVoWiFiEnable(p.ctx, deviceID, owned)
		return err
	}
	task, err := p.startVoWiFiOwned(p.ctx, voWiFiStartRequest{
		deviceID: deviceID, reason: "enable_when_ready", generation: generation, owned: owned,
	})
	if err != nil {
		return err
	}
	return p.WaitVoWiFiStart(p.ctx, task)
}
