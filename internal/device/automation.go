package device

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/yibaiba/hideck/pkg/simidentity"
)

const automationStatePollInterval = 500 * time.Millisecond

// Native SMS uses the existing modem phone environment. It does not need to
// toggle phone service, host data, or the native IMS scheduler.
func (p *Pool) CanReuseCellularSMSRuntime(deviceID string) (bool, error) {
	w := p.GetWorker(deviceID)
	if w == nil {
		return false, nil
	}
	cfg := p.workerConfig(w)
	if !UsesModemPhoneControl(cfg.PhoneMode) || cfg.AirplaneEnabled || p.VoWiFiInUse(deviceID) {
		return false, nil
	}
	class, err := ClassifyWorkerLebaraUK(w)
	if err != nil {
		return false, err
	}
	return !class.IsLebara && !class.BlocksVoWiFi(), nil
}

type automationDeviceOwner struct {
	worker  *Worker
	imei    string
	usbPath string
}

// ApplyCurrentCardPolicy reapplies the persisted policy for the device's active ICCID.
func (p *Pool) ApplyCurrentCardPolicy(deviceID, reason string) error {
	if p == nil {
		return errors.New("device pool is unavailable")
	}
	worker := p.GetWorker(strings.TrimSpace(deviceID))
	if worker == nil {
		return fmt.Errorf("device %s is unavailable", deviceID)
	}
	result := p.resolveAndApplyPolicy(worker, strings.TrimSpace(reason))
	if result.pending != nil { // left to the coordination: its outcome is this apply's
		result = result.pending.wait()
	}
	if !result.Applied {
		if result.Reason == "" {
			result.Reason = "policy resolver is unavailable"
		}
		if result.Err != nil {
			return fmt.Errorf("apply card policy for device %s: %s: %w", deviceID, result.Reason, result.Err)
		}
		return fmt.Errorf("apply card policy for device %s: %s", deviceID, result.Reason)
	}
	return nil
}

// switchProfileForWait asks the eSIM manager for the switch and reports the
// switch's token for ctx; a test replaces it to drive the switch callbacks
// without a card.
var switchProfileForWait = func(ctx context.Context, w *Worker, iccid, aid string) error {
	result, err := w.EsimMgr.SwitchProfileWithResult(ctx, iccid, aid)
	reportESIMSwitchStarted(ctx, result.SwitchToken)
	return err
}

// SwitchESIMProfileAndWait waits for both the asynchronous recovery flow and
// the runtime ICCID projection, not only the initial EnableProfile response.
func (p *Pool) SwitchESIMProfileAndWait(ctx context.Context, deviceID, iccid, aid string) error {
	if p == nil {
		return errors.New("device pool is unavailable")
	}
	deviceID = strings.TrimSpace(deviceID) // the switch callbacks key by the Worker's ID
	releaseOperation, err := p.AcquireDeviceOperation(deviceID)
	if err != nil {
		return err
	}
	defer releaseOperation()
	target := normalizeAutomationICCID(iccid)
	if target == "" {
		return errors.New("target ICCID is empty")
	}
	worker := p.GetWorker(strings.TrimSpace(deviceID))
	if worker == nil {
		return fmt.Errorf("device %s is unavailable", deviceID)
	}
	if normalizeAutomationICCID(worker.CurrentICCID()) == target && !p.IsESIMSwitching(deviceID) {
		return nil
	}
	if worker.EsimMgr == nil {
		return fmt.Errorf("device %s has no eSIM manager", deviceID)
	}
	owner := captureAutomationDeviceOwner(worker)
	transition := p.policyTransitionFor(deviceID)
	// Watch before asking: the initiator hands back its switch's token, and the
	// switch's epoch and outcome stay on that token whatever begins after it.
	watch, stopWatching := p.watchESIMSwitches(deviceID)
	defer stopWatching()
	started := &esimSwitchStarted{}
	if err := switchProfileForWait(withESIMSwitchStarted(ctx, started), worker, target, strings.TrimSpace(aid)); err != nil {
		return fmt.Errorf("switch device %s to profile %s: %w", deviceID, target, err)
	}

	ticker := time.NewTicker(automationStatePollInterval)
	defer ticker.Stop()
	for {
		// The epoch before the outcome. A later switch moves the epoch and the
		// token in one transition critical section, and the finalize records a
		// failure only while its token is current, so once the epoch read here
		// has moved, the outcome read next is final. Its own failure is then
		// reported first: a later switch must not hide it.
		currentEpoch := policySwitchEpoch(transition)
		if p.switchWaitPollHook != nil {
			p.switchWaitPollHook()
		}
		switching, epoch, err := p.esimSwitchResult(deviceID, watch, started.token)
		if err != nil {
			return fmt.Errorf("wait for device %s profile %s: %w", deviceID, target, err)
		}
		if currentEpoch != epoch {
			return fmt.Errorf("wait for device %s profile %s: device operation was replaced", deviceID, target)
		}
		current := p.GetWorker(deviceID)
		if current != nil && !owner.matches(current) {
			return fmt.Errorf("wait for device %s profile %s: physical device was replaced", deviceID, target)
		}
		if current != nil && !switching && normalizeAutomationICCID(current.CurrentICCID()) == target {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for device %s profile %s: %w", deviceID, target, ctx.Err())
		case <-ticker.C:
		}
	}
}

func captureAutomationDeviceOwner(worker *Worker) automationDeviceOwner {
	if worker == nil {
		return automationDeviceOwner{}
	}
	worker.cacheMu.RLock()
	imei := strings.TrimSpace(worker.state.Identity.IMEI)
	worker.cacheMu.RUnlock()
	if imei == "" {
		imei = strings.TrimSpace(worker.Config.ModemIMEI)
	}
	return automationDeviceOwner{worker: worker, imei: imei, usbPath: strings.TrimSpace(worker.Config.USBPath)}
}

func (owner automationDeviceOwner) matches(worker *Worker) bool {
	current := captureAutomationDeviceOwner(worker)
	if owner.imei != "" {
		return current.imei == owner.imei
	}
	if owner.usbPath != "" {
		return current.usbPath == owner.usbPath
	}
	return worker == owner.worker
}

func policySwitchEpoch(transition *policyTransition) uint64 {
	transition.Lock()
	defer transition.Unlock()
	return transition.switchEpoch
}

// DeviceOwnershipEpoch changes whenever removal or a profile switch invalidates
// operations that were captured for an earlier device/SIM ownership interval.
func (p *Pool) DeviceOwnershipEpoch(deviceID string) uint64 {
	if p == nil {
		return 0
	}
	return policySwitchEpoch(p.policyTransitionFor(deviceID))
}

func normalizeAutomationICCID(value string) string {
	return simidentity.CanonicalICCID(value)
}
