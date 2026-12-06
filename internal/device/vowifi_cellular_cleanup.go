package device

import (
	"context"

	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/vowifihost"
	"github.com/yibaiba/hideck/pkg/logger"
)

func (p *Pool) cleanupOnDemandCellularCall(w *Worker, checkOwner func() error) {
	if p == nil || w == nil || checkOwner == nil {
		return
	}
	release, err := p.acquireOutboundOperation(w)
	if err != nil {
		logger.Info("蜂窝 on_demand：设备已进入切换流程，跳过旧通话清理", "device", w.ID, "err", err)
		return
	}
	defer release()
	if err = checkOwner(); err != nil {
		logger.Info("蜂窝 on_demand：设备或 SIM 已更换，跳过旧通话清理", "device", w.ID, "err", err)
		return
	}
	generation := p.voWiFiHost().CurrentOrInitLifecycleGeneration(w.ID)
	stopCtx, cancel := p.voWiFiStopContext()
	defer cancel()
	err = p.voWiFiHost().SubmitLifecycle(stopCtx, vowifihost.LifecycleCommand{
		DeviceID: w.ID, Kind: vowifihost.LifecycleCommandDisable, Generation: generation,
		Reason: "cellular_call_finished", QueueTimeout: voWiFiStopWaitTimeout,
		Prepare: func(ctx context.Context) (bool, error) {
			return false, p.finishOnDemandCall(ctx, w, checkOwner)
		},
	})
	if err != nil {
		logger.Warn("蜂窝 on_demand 通话收尾失败", "device", w.ID, "err", err)
	}
}

func (p *Pool) finishOnDemandCall(ctx context.Context, w *Worker, checkOwner func() error) error {
	return p.withPolicyEffect(w, func(cfg config.DeviceConfig) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := checkOwner(); err != nil {
			return err
		}
		if cfg.PhoneMode != "cellular" || cfg.DataStrategy == "always" {
			return nil
		}
		if err := p.voWiFiHost().DrainRuntime(ctx, w.ID, "cellular_call_finished"); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if nc := w.NetworkController(); nc != nil && nc.IsConnected() {
			return w.StopNetwork()
		}
		return nil
	})
}
