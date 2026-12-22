package device

import (
	"time"

	"github.com/yibaiba/hideck/pkg/logger"
)

// The failed command stays failed. Release its token while waiting for the
// SIM to settle, but keep its worker, switch epoch and identity generation.
func (r switchRecovery) scheduleFailedIdentityRetry() {
	s := r.snapshot
	if len(postSwitchIdentityRetryDelays) == 0 || (s.ICCIDBefore == "" && s.TargetICCID == "") {
		return
	}
	r.pool.endSwitch(r.worker.ID, s.SwitchToken)
	r.snapshot.SwitchToken = 0
	go r.retryFailedIdentity(append([]time.Duration(nil), postSwitchIdentityRetryDelays...))
}

func (r switchRecovery) retryFailedIdentity(delays []time.Duration) {
	p, w, s := r.pool, r.worker, r.snapshot
	ctx := p.Context()
	start := time.Now()
	for _, delay := range delays {
		select {
		case <-ctx.Done():
			return
		case <-w.stop:
			return
		case <-time.After(time.Until(start.Add(delay))):
		}
		if !r.current() || !w.SIMIdentityConvergenceMatches(s.TargetICCID, s.IdentityGeneration) {
			return
		}
		live, err := readSwitchIdentity(ctx, w)
		if err != nil {
			logger.Debug("切卡失败后重读 SIM 身份失败", "device", w.ID, "err", err)
			continue
		}
		previous, known := s.matchFailedProfile(live.iccid)
		if !known {
			continue
		}
		r.resumeFailedIdentity(live, previous)
		return
	}
	logger.Warn("切卡失败后仍未确认原卡或目标卡，未恢复卡策略", "device", w.ID)
}

func (s esimSwitchContext) matchFailedProfile(iccid string) (previous, known bool) {
	active := normalizeSIMIdentityForCompare(iccid)
	if active == "" {
		return false, false
	}
	if active == normalizeSIMIdentityForCompare(s.ICCIDBefore) {
		return true, true
	}
	return false, active == normalizeSIMIdentityForCompare(s.TargetICCID)
}

// Reserve a separate recovery token only after the read. A newer profile
// request must be able to invalidate this read while modem I/O is pending.
func (r switchRecovery) resumeFailedIdentity(live liveSwitchIdentity, previous bool) {
	p, w, s := r.pool, r.worker, r.snapshot
	t := p.policyTransitionFor(w.ID)
	t.Lock()
	if p.Context().Err() != nil || !r.currentLocked(t) || p.IsESIMSwitching(w.ID) ||
		!w.SIMIdentityConvergenceMatches(s.TargetICCID, s.IdentityGeneration) {
		t.Unlock()
		return
	}
	s.CapturedAt = time.Now()
	r.snapshot = p.registerESIMSwitchLocked(w.ID, s)
	t.Unlock()
	defer p.broadcastVoWiFiStateChange(w.ID)
	defer p.endSwitch(w.ID, r.snapshot.SwitchToken)
	r.restoreAfterFailure(live, previous)
}
