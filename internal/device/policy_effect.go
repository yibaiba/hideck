package device

import "github.com/yibaiba/hideck/internal/config"

// Policy effects hold only this device's lock during I/O. Configuration writers
// use the same lock, so a successful policy commit cannot be followed by an old
// effect that was authorized against its predecessor.
func (p *Pool) withPolicyEffect(w *Worker, effect func(config.DeviceConfig) error) error {
	lock := &p.policyTransitionFor(w.ID).effects
	lock.Lock()
	defer lock.Unlock()
	if p.GetWorker(w.ID) != w {
		return errPolicyOwnerChanged
	}
	return effect(p.workerConfig(w))
}

func (p *Pool) stopIdleCellularData(w *Worker) error {
	nc := w.NetworkController()
	if nc == nil || !nc.IsConnected() {
		return nil
	}
	return p.withPolicyEffect(w, func(cfg config.DeviceConfig) error {
		if cfg.PhoneMode != "cellular" || cfg.DataStrategy == "always" {
			return nil
		}
		return w.StopNetwork()
	})
}

func (p *Pool) stopAirplaneData(w *Worker) error {
	if nc := w.NetworkController(); nc == nil || !nc.IsConnected() {
		return nil
	}
	return p.withPolicyEffect(w, func(cfg config.DeviceConfig) error {
		if !cfg.AirplaneEnabled {
			return nil
		}
		return w.StopNetwork()
	})
}
