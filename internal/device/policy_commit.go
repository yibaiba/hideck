package device

import (
	"errors"
	"fmt"
	"sync"

	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/pkg/simidentity"
)

// errPolicyRevisionChanged reports a card policy saved after the decision being
// executed was made on an older revision.
var errPolicyRevisionChanged = errors.New("卡策略在应用期间已被保存，旧决定不再执行")

// errPolicyEffectUnverified reports an effect not run because its decision
// could not be checked (the stored revision could not be read).
var errPolicyEffectUnverified = errors.New("无法核对卡策略修订，效果未执行")

// cardPolicyCommitFor is the serialization point shared by saves of one card's
// policy and the hardware effects decided on it. Lock order: transition,
// effects, then this lock; a save takes only this lock.
func (p *Pool) cardPolicyCommitFor(iccid string) *sync.Mutex {
	p.cardPolicyCommitsMu.Lock()
	defer p.cardPolicyCommitsMu.Unlock()
	if p.cardPolicyCommits == nil {
		p.cardPolicyCommits = make(map[string]*sync.Mutex)
	}
	key := simidentity.CanonicalICCID(iccid)
	commit := p.cardPolicyCommits[key]
	if commit == nil {
		commit = &sync.Mutex{}
		p.cardPolicyCommits[key] = commit
	}
	return commit
}

// WithCardPolicyCommit runs save while no effect decided on this card's policy
// is executing. Effects that start afterwards see the revision save produced.
func (p *Pool) WithCardPolicyCommit(iccid string, save func() error) error {
	if p == nil {
		return save()
	}
	commit := p.cardPolicyCommitFor(iccid)
	commit.Lock()
	defer commit.Unlock()
	return save()
}

// withOwnedPolicyEffect runs one hardware effect of a decision made on revision
// of owner's card policy. It holds the device's effects lock and the card's
// commit lock, and runs effect only while owner still holds the device and the
// stored revision is still revision. The caller holds the transition lock and
// waits for nothing slow inside effect. A physical SIM swapped between the owner
// check and the command is out of scope: owner is checked, not held.
func (p *Pool) withOwnedPolicyEffect(owner policyOwner, transition *policyTransition, revision uint64, effect func(config.DeviceConfig) error) error {
	transition.effects.Lock()
	defer transition.effects.Unlock()
	commit := p.cardPolicyCommitFor(owner.iccid)
	commit.Lock()
	defer commit.Unlock()
	if err := p.validatePolicyOwner(owner, transition); err != nil {
		return err
	}
	if p.policyResolver != nil {
		current, err := p.policyResolver.Resolve(owner.iccid)
		if err != nil {
			return fmt.Errorf("%w: %w", errPolicyEffectUnverified, err)
		}
		if current.Revision != revision {
			return errPolicyRevisionChanged
		}
	}
	return effect(p.workerConfig(owner.worker))
}

// checkPolicyDecision reports whether the decision made on revision is still
// current and owned, without running an effect.
func (p *Pool) checkPolicyDecision(owner policyOwner, transition *policyTransition, revision uint64) error {
	return p.withOwnedPolicyEffect(owner, transition, revision, func(config.DeviceConfig) error { return nil })
}

// policyEffectStopped maps an effect refused for ownership or revision to the
// apply result that ends this round; other errors are the effect's own.
func policyEffectStopped(iccid string, err error) (policyApplyResult, bool) {
	switch {
	case errors.Is(err, errPolicyRevisionChanged):
		return policyApplyResult{ICCID: iccid, Reason: "policy_saved_meanwhile", Err: err}, true
	case errors.Is(err, errPolicyOwnerChanged):
		return policyApplyResult{ICCID: iccid, Reason: "owner_changed", Err: err}, true
	case errors.Is(err, errPolicyEffectUnverified):
		return policyApplyResult{ICCID: iccid, Reason: "policy_check_failed", Err: err}, true
	}
	return policyApplyResult{}, false
}

// CardPolicyCommitHeldForTest reports whether a save or an effect currently
// holds the card's commit lock.
func (p *Pool) CardPolicyCommitHeldForTest(iccid string) bool {
	commit := p.cardPolicyCommitFor(iccid)
	if commit.TryLock() {
		commit.Unlock()
		return false
	}
	return true
}
