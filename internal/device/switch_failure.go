package device

import (
	"errors"
	"fmt"

	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/pkg/logger"
)

func (p *Pool) handleESIMSwitchFailed(id string, token uint64) {
	s, ok := p.resolvePostSwitchSnapshotIfToken(id, token)
	if !ok {
		return
	}
	defer p.endSwitch(id, s.SwitchToken)
	w := p.GetWorker(id)
	if w == nil {
		return
	}
	r, err := p.switchRecoveryFor(w, s)
	if err != nil {
		p.failSwitch(s, id, err)
		return
	}
	defer p.broadcastVoWiFiStateChange(id)
	live, err := readSwitchIdentity(p.Context(), w)
	if previous, _ := s.matchFailedProfile(live.iccid); err == nil && !previous {
		err = errors.New("切卡失败后未确认仍是原卡")
	}
	if err != nil {
		if r.holdUnknown(err) {
			r.scheduleFailedIdentityRetry()
		}
		return
	}
	r.restoreAfterFailure(live, true)
}

func (r switchRecovery) restoreAfterFailure(live liveSwitchIdentity, rollback bool) {
	owner, err := r.publish(live, rollback)
	if err != nil {
		r.pool.failSwitch(r.snapshot, r.worker.ID, err)
		return
	}
	if rollback {
		r.snapshot.TargetICCID = live.iccid
		r.snapshot.TargetLebaraCandidate = IsLebaraUKHomeIMSI(r.snapshot.IMSIBefore) || owner.protectedSIM
	}
	if err := r.applyConfirmed(owner); err != nil {
		r.pool.failSwitch(r.snapshot, r.worker.ID, err)
	}
}

// A superseded recovery may neither change the radio nor schedule new reads.
func (r switchRecovery) holdUnknown(cause error) bool {
	if !errors.Is(cause, errPolicyOwnerChanged) {
		cause = r.markDegraded(cause)
	}
	if !errors.Is(cause, errPolicyOwnerChanged) {
		cause = errors.Join(cause, r.suppressUnconfirmed())
	}
	r.pool.failSwitch(r.snapshot, r.worker.ID, cause)
	return !errors.Is(cause, errPolicyOwnerChanged)
}

// The temporary hold is not a user policy. A replaced worker or a newer
// identity must never receive this recovery's RF command.
func (r switchRecovery) suppressUnconfirmed() error {
	p, w := r.pool, r.worker
	t := p.policyTransitionFor(w.ID)
	t.Lock()
	defer t.Unlock()
	if !r.currentLocked(t) || w.SIMIdentityGeneration() != r.snapshot.IdentityGeneration {
		return errPolicyOwnerChanged
	}
	if resolvedBackendMode(p.workerConfig(w)) == backend.BackendPCSC {
		return nil
	}
	p.prepareAirplaneMode(w, "switch_identity_unconfirmed")
	t.effects.Lock()
	defer t.effects.Unlock()
	if !r.currentLocked(t) || w.SIMIdentityGeneration() != r.snapshot.IdentityGeneration {
		return errPolicyOwnerChanged
	}
	var dataErr error
	if nc := w.NetworkController(); nc != nil && nc.IsConnected() {
		dataErr = w.StopNetwork()
	}
	if w.Backend == nil {
		return errors.Join(dataErr, errors.New("身份未确认且设备后端不可用，无法关闭射频"))
	}
	if err := p.airplaneModeOverQMI(w, "switch_identity_unconfirmed"); err != nil {
		logger.Warn("身份未确认，关闭射频失败", "device", w.ID, "err", err)
		return errors.Join(dataErr, fmt.Errorf("关闭射频失败: %w", err))
	}
	return dataErr
}
