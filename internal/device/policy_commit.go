package device

import (
	"errors"
	"fmt"
	"sync"

	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/pkg/logger"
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

// CardPolicyFieldClaim is a writer's temporary hold on fields of one card's
// policy, such as an automatic task's network state for its run. A later save
// that sets a field, even to the same value, takes that field back. Live claims
// are kept in Pool.cardPolicyClaims by canonical ICCID, under cardPolicyCommitsMu.
type CardPolicyFieldClaim struct {
	iccid    string
	revision uint64          // the revision the claiming save produced
	fields   map[string]bool // still held
	reported uint64          // saves since revision that reported their fields
}

// ClaimCardPolicyFields records that the save which produced revision wrote
// fields only for a while. Call it inside WithCardPolicyCommit, after the save.
func (p *Pool) ClaimCardPolicyFields(iccid string, revision uint64, fields ...string) *CardPolicyFieldClaim {
	if p == nil {
		return nil
	}
	key := simidentity.CanonicalICCID(iccid)
	claim := &CardPolicyFieldClaim{iccid: key, revision: revision, fields: make(map[string]bool, len(fields))}
	for _, field := range fields {
		claim.fields[field] = true
	}
	p.cardPolicyCommitsMu.Lock()
	defer p.cardPolicyCommitsMu.Unlock()
	if p.cardPolicyClaims == nil {
		p.cardPolicyClaims = make(map[string]map[*CardPolicyFieldClaim]struct{})
	}
	if p.cardPolicyClaims[key] == nil {
		p.cardPolicyClaims[key] = make(map[*CardPolicyFieldClaim]struct{})
	}
	p.cardPolicyClaims[key][claim] = struct{}{}
	return claim
}

// NoteCardPolicySaved reports one save of the card's policy and the fields it
// set. Call it inside WithCardPolicyCommit, after the save. A save that does not
// report itself leaves no field to any claim. A policy coordination running for
// the card applies once more, so it does not report the revision before this
// save as the latest.
func (p *Pool) NoteCardPolicySaved(iccid string, fields ...string) {
	if p == nil {
		return
	}
	key := simidentity.CanonicalICCID(iccid)
	p.cardPolicyCommitsMu.Lock()
	for claim := range p.cardPolicyClaims[key] {
		claim.reported++
		for _, field := range fields {
			delete(claim.fields, field)
		}
	}
	p.cardPolicyCommitsMu.Unlock()
	p.policyPendingMu.Lock()
	for _, run := range p.policyPending {
		if simidentity.CanonicalICCID(run.owner.iccid) == key {
			run.again = true
		}
	}
	p.policyPendingMu.Unlock()
}

// ReleaseCardPolicyFields ends claim and returns the fields it still holds at
// the stored revision current: none unless every save since the claim reported
// its fields. Call it inside WithCardPolicyCommit.
func (p *Pool) ReleaseCardPolicyFields(claim *CardPolicyFieldClaim, current uint64) map[string]bool {
	if p == nil || claim == nil {
		return nil
	}
	p.cardPolicyCommitsMu.Lock()
	defer p.cardPolicyCommitsMu.Unlock()
	if claims := p.cardPolicyClaims[claim.iccid]; claims != nil {
		delete(claims, claim)
		if len(claims) == 0 {
			delete(p.cardPolicyClaims, claim.iccid)
		}
	}
	if current < claim.revision || current-claim.revision != claim.reported {
		if current != 0 { // 0: the caller could not read the stored revision and logs that
			logger.Info("卡策略字段归属：期间有未登记字段的保存，放弃恢复全部字段",
				"claim_revision", claim.revision, "stored_revision", current, "reported_saves", claim.reported)
		}
		return nil
	}
	return claim.fields
}

// withOwnedPolicyEffect runs one hardware effect of a decision made on revision
// of owner's card policy. It holds the device's effects lock and the card's
// commit lock, and runs effect only while owner still holds the device and the
// stored revision is still revision. The caller holds the transition lock and
// waits for nothing slow inside effect beyond its commands' own timeouts: the
// radio-off AT fallback holds both locks for AT+CFUN=4 alone, after a failed
// QMI attempt (see radioOffATGateWait). A physical SIM swapped between the owner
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
	// The revision read can overlap an unsolicited SIM identity update.
	if err := p.validatePolicyOwner(owner, transition); err != nil {
		return err
	}
	return effect(p.workerConfig(owner.worker))
}

// policyDecision is a decision made on revision of owner's card policy, carried
// by the asynchronous operations it starts.
type policyDecision struct {
	owner    policyOwner
	revision uint64
}

// policyDecisionCurrent reports whether an asynchronous operation started by d
// may still run or publish its outcome: the owner still holds the device and
// its SIM, and revision is still the stored one. It takes no transition lock, as
// an apply holding that lock may be waiting for the operation. A switch shows as
// a changed SIM identity, not through the switch epoch: a switch that fails
// before the identity moves leaves the same card and revision, for which the
// decision still holds, and a VoWiFi recover the switch itself decided on the
// confirmed target identity may run before the switch ends. Native VoLTE and
// modem voice starts still refuse during a switch through their own checks.
func (p *Pool) policyDecisionCurrent(d policyDecision) error {
	w := d.owner.worker
	if p.GetWorker(w.ID) != w {
		return fmt.Errorf("%w: 设备已被替换", errPolicyOwnerChanged)
	}
	if w.GetCachedIMSI() != d.owner.imsi {
		return errPolicyOwnerChanged
	}
	if got := currentSIMOwnership(w); got != (simOwnership{iccid: d.owner.iccid, generation: d.owner.identityGeneration}) {
		return fmt.Errorf("%w: SIM 身份已变（代数 %d → %d）", errPolicyOwnerChanged, d.owner.identityGeneration, got.generation)
	}
	select {
	case <-w.stop:
		return fmt.Errorf("%w: 设备已停止", errPolicyOwnerChanged)
	default:
	}
	if p.policyResolver == nil {
		return nil
	}
	current, err := p.policyResolver.Resolve(d.owner.iccid)
	if err != nil {
		return fmt.Errorf("%w: %w", errPolicyEffectUnverified, err)
	}
	if current.Revision != d.revision {
		return errPolicyRevisionChanged
	}
	return nil
}

// reapplyIfStale hands the latest revision to the device's policy coordination
// when err refused d's operation for a newer save: a save that projects nothing
// (a number, MWI) leaves no one else to restart it. The caller runs it once, after
// releasing what a new round would wait for. An owner a switch or removal has
// replaced ends at the coordination's owner check; its epoch is not read here,
// as that takes the transition lock an apply may hold while waiting for the
// caller.
func (p *Pool) reapplyIfStale(d policyDecision, err error) {
	if errors.Is(err, errPolicyRevisionChanged) {
		p.continuePolicyApply(policyApplyRequest{owner: d.owner, reason: "async_decision_stale"})
	}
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

// pendingPolicyApply continues a policy apply that fell behind repeated saves.
// Under the owner its caller captured it applies the latest revision until a
// round applies it or ends for another reason; an owner gone ends it at the
// next round's owner check. One runs per device; a caller with the same owner
// joins it, and the run then applies once more for that caller's save.
type pendingPolicyApply struct {
	owner  policyOwner
	again  bool // under policyPendingMu
	done   chan struct{}
	result policyApplyResult // set before done closes
}

// wait returns the outcome once the continuation has ended.
func (a *pendingPolicyApply) wait() policyApplyResult {
	<-a.done
	return a.result
}

// continuePolicyApply hands req, left pending, to the device's policy
// coordination and returns the run that carries it on.
func (p *Pool) continuePolicyApply(req policyApplyRequest) *pendingPolicyApply {
	id := req.owner.worker.ID
	p.policyPendingMu.Lock()
	if run := p.policyPending[id]; run != nil && run.owner == req.owner {
		run.again = true
		p.policyPendingMu.Unlock()
		return run
	}
	run := &pendingPolicyApply{owner: req.owner, done: make(chan struct{})}
	if p.policyPending == nil {
		p.policyPending = make(map[string]*pendingPolicyApply)
	}
	// A run left for an older owner stays out of the map and ends at its owner
	// check; so does this one when the device's run is for a newer owner.
	if old := p.policyPending[id]; old == nil || !old.owner.newerThan(req.owner) {
		p.policyPending[id] = run
	}
	p.policyPendingMu.Unlock()
	logger.Info("卡策略待应用：交由设备策略协调继续应用最新修订", "device", id, "iccid", req.owner.iccid, "reason", req.reason)
	go func() {
		res := policyApplyResult{ICCID: req.owner.iccid, Reason: "policy_revision_pending"}
		for {
			for res.Reason == "policy_revision_pending" && (p.ctx == nil || p.ctx.Err() == nil) {
				if p.policyPendingRoundHook != nil {
					p.policyPendingRoundHook()
				}
				res = p.applyPolicyRounds(req)
			}
			if p.policyPendingEndHook != nil {
				p.policyPendingEndHook()
			}
			// A save writes and reports under the card's commit lock: one written
			// before this end has reported by now and runs another round.
			commit := p.cardPolicyCommitFor(req.owner.iccid)
			commit.Lock()
			p.policyPendingMu.Lock()
			if run.again && res.Reason != "owner_changed" && (p.ctx == nil || p.ctx.Err() == nil) {
				run.again = false
				p.policyPendingMu.Unlock()
				commit.Unlock()
				res.Reason = "policy_revision_pending"
				continue
			}
			run.result = res
			if p.policyPending[id] == run {
				delete(p.policyPending, id)
			}
			p.policyPendingMu.Unlock()
			commit.Unlock()
			close(run.done)
			logger.Info("卡策略待应用结束", "device", id, "iccid", req.owner.iccid, "reason", req.reason, "applied", res.Applied, "result", res.Reason, "err", res.Err)
			return
		}
	}()
	return run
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
