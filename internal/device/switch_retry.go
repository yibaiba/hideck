package device

import (
	"context"
	"fmt"
	"time"
)

// A confirmed ICCID only completes the request if the previous recovery for
// that identity also succeeded. Never send another EnableProfile to retry it.
func (p *Pool) startProfileRequest(ctx context.Context, w *Worker, target ProfileTarget) (token uint64, done bool, err error) {
	t := p.policyTransitionFor(w.ID)
	t.Lock()
	if p.GetWorker(w.ID) != w {
		t.Unlock()
		return 0, false, errPolicyOwnerChanged
	}
	if err := ctx.Err(); err != nil {
		t.Unlock()
		return 0, false, err
	}
	if p.IsESIMSwitching(w.ID) {
		t.Unlock()
		return 0, false, ErrESIMSwitching
	}
	if confirmedSwitchTarget(w, target.ICCID) {
		defer t.Unlock()
		pending := w.pendingSwitchRecovery
		if pending == nil || pending.switchEpoch != t.switchEpoch || pending.identityGeneration != w.SIMIdentityGeneration() {
			return 0, true, nil
		}
		if err := p.validatePolicyOwner(*pending, t); err != nil {
			return 0, false, err
		}
		return p.retrySwitchRecoveryLocked(t, *pending), false, nil
	}
	t.Unlock()
	if w.EsimMgr == nil {
		return 0, false, fmt.Errorf("device %s has no eSIM manager", w.ID)
	}
	started := &esimSwitchStarted{}
	err = switchProfileForWait(withESIMSwitchStarted(ctx, started), w, target.ICCID, target.AID)
	return started.token, false, err
}

func (p *Pool) retrySwitchRecoveryLocked(t *policyTransition, owner policyOwner) uint64 {
	w := owner.worker
	t.switchEpoch++
	owner.switchEpoch = t.switchEpoch
	w.pendingSwitchRecovery = &owner
	s := p.registerESIMSwitchLocked(w.ID, esimSwitchContext{
		Owner: workerLifecycleOwner{worker: w, generation: w.generation},
		Epoch: owner.switchEpoch, IdentityGeneration: owner.identityGeneration,
		TargetICCID: owner.iccid, CapturedAt: time.Now(),
	})
	r := switchRecovery{pool: p, worker: w, snapshot: s}
	go func() {
		defer p.endSwitch(w.ID, s.SwitchToken)
		if err := r.applyConfirmed(owner); err != nil {
			p.failSwitch(s, w.ID, err)
		}
	}()
	return s.SwitchToken
}

// Clear the marker before exposing an idle device to another requester.
func (r switchRecovery) completeLocked() {
	w, s := r.worker, r.snapshot
	if pending := w.pendingSwitchRecovery; pending != nil && pending.switchEpoch == s.Epoch && pending.identityGeneration == s.IdentityGeneration {
		w.pendingSwitchRecovery = nil
	}
	r.pool.endSwitch(w.ID, s.SwitchToken)
}
