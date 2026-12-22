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
	worker := p.GetWorker(deviceID)
	if worker == nil {
		return fmt.Errorf("device %s is unavailable", deviceID)
	}
	return p.SwitchWorkerProfileAndWait(ctx, worker, ProfileTarget{ICCID: iccid, AID: aid})
}

// ProfileTarget identifies a profile from the selected worker's inventory.
type ProfileTarget struct{ ICCID, AID string }

// SwitchWorkerProfileAndWait keeps the worker that supplied the profile list
// pinned even when the command runs asynchronously.
func (p *Pool) SwitchWorkerProfileAndWait(ctx context.Context, worker *Worker, profile ProfileTarget) error {
	if p == nil || worker == nil {
		return errors.New("device unavailable")
	}
	deviceID := worker.ID
	releaseOperation, err := p.AcquireDeviceOperation(deviceID)
	if err != nil {
		return err
	}
	defer releaseOperation()
	target := normalizeAutomationICCID(profile.ICCID)
	if target == "" {
		return errors.New("target ICCID is empty")
	}
	transition := p.policyTransitionFor(deviceID)
	transition.Lock()
	if p.GetWorker(deviceID) != worker {
		transition.Unlock()
		return errPolicyOwnerChanged
	}
	alreadyActive := !p.IsESIMSwitching(deviceID) && confirmedSwitchTarget(worker, target)
	transition.Unlock()
	if alreadyActive {
		return nil
	}
	if worker.EsimMgr == nil {
		return fmt.Errorf("device %s has no eSIM manager", deviceID)
	}
	owner := captureAutomationDeviceOwner(worker)
	// Watch before asking: the initiator hands back its switch's token, and the
	// switch's epoch and outcome stay on that token whatever begins after it.
	watch, stopWatching := p.watchESIMSwitches(deviceID)
	defer stopWatching()
	started := &esimSwitchStarted{}
	if err := switchProfileForWait(withESIMSwitchStarted(ctx, started), worker, target, strings.TrimSpace(profile.AID)); err != nil {
		if started.token != 0 {
			_, _, recoveryErr := p.esimSwitchResult(deviceID, watch, started.token)
			err = errors.Join(err, recoveryErr)
		}
		return fmt.Errorf("switch device %s profile: %w", deviceID, err)
	}

	ticker := time.NewTicker(automationStatePollInterval)
	defer ticker.Stop()
	for {
		if p.switchWaitPollHook != nil {
			p.switchWaitPollHook()
		}
		done, err := p.switchWaitObserve(transition, deviceID, watch, started.token, owner, target)
		if err != nil {
			return fmt.Errorf("wait for device %s profile: %w", deviceID, err)
		}
		if done {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for device %s profile: %w", deviceID, ctx.Err())
		case <-ticker.C:
		}
	}
}

// switchWaitObserve reports whether the waiter's own switch has completed on
// target, judged in one transition critical section. A switch begins only under
// that lock and moves the epoch there, so no switch begins between the reads of
// the waiter's outcome, the epoch and the device's identity here: a completion
// seen while the epoch is still the switch's own is that switch's, never a
// later one's on the same target. The switch's own recorded failure is
// reported first, before any later switch.
func (p *Pool) switchWaitObserve(transition *policyTransition, deviceID string, watch *esimSwitchWatch, token uint64, owner automationDeviceOwner, target string) (bool, error) {
	transition.Lock()
	defer transition.Unlock()
	currentEpoch := transition.switchEpoch
	if p.switchWaitObserveHook != nil {
		p.switchWaitObserveHook()
	}
	switching, epoch, err := p.esimSwitchResult(deviceID, watch, token)
	if err != nil {
		return false, err
	}
	if currentEpoch != epoch {
		return false, errors.New("device operation was replaced")
	}
	current := p.GetWorker(deviceID)
	if current != nil && !owner.matches(current) {
		return false, errors.New("physical device was replaced")
	}
	return current != nil && !switching && confirmedSwitchTarget(current, target), nil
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

func confirmedSwitchTarget(w *Worker, target string) bool {
	w.cacheMu.RLock()
	defer w.cacheMu.RUnlock()
	id := w.state.Identity
	return id.Ready && id.Phase == simIdentityPhaseReady && id.IMSI != "" && normalizeAutomationICCID(id.ICCID) == target
}
