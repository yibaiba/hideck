package device

import (
	"fmt"

	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/config"
)

type radioRestoreResult struct {
	restored bool
	cellular bool
}

func (p *Pool) restoreRadioPolicy(w *Worker) (radioRestoreResult, error) {
	var result radioRestoreResult
	err := p.withPolicyEffect(w, func(cfg config.DeviceConfig) error {
		w.setCellularRadioSuppressed(shouldSuppressCellularRadio(cfg))
		if shouldSuppressCellularRadio(cfg) {
			return nil
		}
		if err := w.Backend.SetOperatingMode(p.ctx, backend.ModeOnline); err != nil {
			return fmt.Errorf("恢复蜂窝射频失败: %w", err)
		}
		result.restored = true
		result.cellular = cfg.PhoneMode == "cellular"
		if result.cellular && w.QMICore != nil {
			if err := w.QMICore.SetIMSServiceEnabled(p.ctx, true); err != nil {
				return fmt.Errorf("恢复原生 IMS 失败: %w", err)
			}
		}
		return nil
	})
	return result, err
}
