package device

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/cardpolicy"
	"github.com/yibaiba/hideck/internal/mbn"
)

// revisionResolver is a card policy store whose saves advance the revision.
// onRead runs, unlocked, on every read with the number of reads so far.
type revisionResolver struct {
	mu     sync.Mutex
	pol    cardpolicy.Policy
	reads  int
	onRead func(reads int)
	errAt  int // the read that fails, if any
}

func (r *revisionResolver) Resolve(string) (cardpolicy.Policy, error) {
	r.mu.Lock()
	r.reads++
	n, pol, errAt := r.reads, r.pol, r.errAt
	r.mu.Unlock()
	if r.onRead != nil {
		r.onRead(n)
	}
	if n == errAt {
		return cardpolicy.Policy{}, errors.New("database is locked")
	}
	return pol, nil
}

func (r *revisionResolver) save(pol cardpolicy.Policy) {
	r.mu.Lock()
	defer r.mu.Unlock()
	pol.Revision = r.pol.Revision + 1
	r.pol = pol
}

type hookedModeBackend struct {
	*workerStatusBackendStub
	onSetMode func(backend.OperatingMode)
}

func (b hookedModeBackend) SetOperatingMode(ctx context.Context, mode backend.OperatingMode) error {
	if b.onSetMode != nil {
		b.onSetMode(mode)
	}
	return b.workerStatusBackendStub.SetOperatingMode(ctx, mode)
}

func policyRevisionPool(t *testing.T, store *revisionResolver, be backend.DeviceBackend) (*Pool, *Worker) {
	t.Helper()
	p := &Pool{ctx: context.Background()}
	p.SetPolicyResolver(store)
	w := &Worker{ID: "wwan0", Backend: be}
	w.state.Identity.ICCID = "8986001111111111111"
	p.workers = map[string]*Worker{w.ID: w}
	return p, w
}

// A save landing after the policy was read ends that round before any effect of
// the old decision; the next round applies the saved policy.
func TestPolicyApplyAppliesRevisionSavedAfterRead(t *testing.T) {
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: "8986001111111111111", AirplaneEnabled: true, Revision: 1}}
	store.onRead = func(reads int) {
		if reads == 1 { // the apply has read the airplane policy; the user saves online
			store.save(cardpolicy.Policy{ICCID: "8986001111111111111"})
		}
	}
	be := &workerStatusBackendStub{opMode: backend.ModeLowPower}
	p, w := policyRevisionPool(t, store, be)

	res := p.resolveAndApplyPolicy(w, "test")

	if !res.Applied {
		t.Fatalf("result = %+v; want the saved policy applied", res)
	}
	if w.Config.AirplaneEnabled {
		t.Fatal("the old airplane decision was projected")
	}
	if want := []backend.OperatingMode{backend.ModeOnline}; !reflect.DeepEqual(be.setOpModeCalls, want) {
		t.Fatalf("radio commands = %v; want %v (the old decision sends none)", be.setOpModeCalls, want)
	}
}

// While an effect of a decision runs its hardware command, a save of the same
// card waits: it cannot land between the final revision check and the command.
func TestPolicyEffectHoldsCardCommitDuringCommand(t *testing.T) {
	const iccid = "8986001111111111111"
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: iccid, AirplaneEnabled: true, Revision: 1}}
	var p *Pool
	held := false
	be := hookedModeBackend{workerStatusBackendStub: &workerStatusBackendStub{opMode: backend.ModeOnline}}
	be.onSetMode = func(mode backend.OperatingMode) {
		commit := p.cardPolicyCommitFor(iccid)
		if held = !commit.TryLock(); !held {
			commit.Unlock()
		}
	}
	p, w := policyRevisionPool(t, store, be)

	if res := p.resolveAndApplyPolicy(w, "test"); !res.Applied {
		t.Fatalf("result = %+v", res)
	}
	if !held {
		t.Fatal("a save of the card could run during the radio command")
	}
}

// A policy saved again on every round is reported pending, not applied.
func TestPolicyApplyReportsPendingAfterRepeatedSaves(t *testing.T) {
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: "8986001111111111111", AirplaneEnabled: true, Revision: 1}}
	release := make(chan struct{})
	saving := true
	store.onRead = func(int) {
		if saving {
			store.save(store.pol)
		}
	}
	be := &workerStatusBackendStub{opMode: backend.ModeOnline}
	p, w := policyRevisionPool(t, store, be)
	// The continuation's first round waits until the caller has seen pending.
	p.policyPendingRoundHook = func() {
		<-release
		saving = false
	}

	res := p.resolveAndApplyPolicy(w, "test")

	if res.Applied || res.Reason != "policy_revision_pending" || res.pending == nil {
		t.Fatalf("result = %+v; want pending, handed to the policy coordination", res)
	}
	if len(be.setOpModeCalls) != 0 {
		t.Fatalf("radio commands = %v; want none for a decision that is never current", be.setOpModeCalls)
	}
	close(release)
	if final := res.pending.wait(); !final.Applied {
		t.Fatalf("continuation = %+v; want the latest revision applied once saves stop", final)
	}
	if want := []backend.OperatingMode{backend.ModeRFOff}; !reflect.DeepEqual(be.setOpModeCalls, want) || !w.Config.AirplaneEnabled {
		t.Fatalf("radio commands = %v airplane=%v; want the latest airplane policy applied", be.setOpModeCalls, w.Config.AirplaneEnabled)
	}
}

// A decision whose revision cannot be read back runs no effect and is not
// reported applied.
func TestPolicyApplyFailsWhenRevisionCannotBeChecked(t *testing.T) {
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: "8986001111111111111", AirplaneEnabled: true, Revision: 1}, errAt: 2}
	be := &workerStatusBackendStub{opMode: backend.ModeOnline}
	p, w := policyRevisionPool(t, store, be)

	res := p.resolveAndApplyPolicy(w, "test")

	if res.Applied || res.Reason != "policy_check_failed" {
		t.Fatalf("result = %+v; want policy_check_failed", res)
	}
	if len(be.setOpModeCalls) != 0 {
		t.Fatalf("radio commands = %v; want none", be.setOpModeCalls)
	}
}

// Leaving flight mode and the data preference are effects of the decision as
// well: the card's commit lock is held while the radio goes online.
func TestPolicyRadioOnlineHoldsCardCommit(t *testing.T) {
	const iccid = "8986001111111111111"
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: iccid, Revision: 1}}
	var p *Pool
	held := false
	be := hookedModeBackend{workerStatusBackendStub: &workerStatusBackendStub{opMode: backend.ModeLowPower}}
	be.onSetMode = func(mode backend.OperatingMode) {
		if mode == backend.ModeOnline {
			held = p.CardPolicyCommitHeldForTest(iccid)
		}
	}
	p, w := policyRevisionPool(t, store, be)

	if res := p.resolveAndApplyPolicy(w, "test"); !res.Applied {
		t.Fatalf("result = %+v", res)
	}
	if !held {
		t.Fatal("a save of the card could run while the radio went online")
	}
}

// A refused flight-mode effect leaves the radio suppression to the current config.
func TestRefusedAirplaneEffectRestoresSuppression(t *testing.T) {
	const iccid = "8986001111111111111"
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: iccid, Revision: 1}}
	store.onRead = func(reads int) {
		if reads == 1 { // saved after the check before stopping registration
			store.save(cardpolicy.Policy{ICCID: iccid})
		}
	}
	be := &workerStatusBackendStub{opMode: backend.ModeOnline}
	p, w := policyRevisionPool(t, store, be)
	transition := p.policyTransitionFor(w.ID)
	transition.Lock()
	owner := capturePolicyOwner(w, transition)

	err := p.enterAirplaneModeOwned(owner, transition, 1, "test") // decided on revision 1
	transition.Unlock()

	if !errors.Is(err, errPolicyRevisionChanged) {
		t.Fatalf("err = %v; want the revision change", err)
	}
	if w.cellularRadioIsSuppressed() || len(be.setOpModeCalls) != 0 {
		t.Fatalf("suppressed=%v commands=%v; want neither for a refused decision", w.cellularRadioIsSuppressed(), be.setOpModeCalls)
	}
}

// A flight-mode decision already stale does not stop the registration run.
func TestStaleAirplaneDecisionKeepsRegistrationRun(t *testing.T) {
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: "8986001111111111111", Revision: 2}}
	be := &workerStatusBackendStub{opMode: backend.ModeOnline}
	p, w := policyRevisionPool(t, store, be)
	cancelled := false
	done := make(chan struct{})
	close(done)
	w.qmiRegistrationRun = &registrationReconcileRun{cancel: func() { cancelled = true }, done: done}
	transition := p.policyTransitionFor(w.ID)
	transition.Lock()
	owner := capturePolicyOwner(w, transition)

	err := p.enterAirplaneModeOwned(owner, transition, 1, "test") // decided on revision 1
	transition.Unlock()

	if !errors.Is(err, errPolicyRevisionChanged) {
		t.Fatalf("err = %v; want the revision change", err)
	}
	if cancelled || w.cellularRadioIsSuppressed() || len(be.setOpModeCalls) != 0 {
		t.Fatalf("cancelled=%v suppressed=%v commands=%v; want none for a stale decision", cancelled, w.cellularRadioIsSuppressed(), be.setOpModeCalls)
	}
}

// A save landing after the phone services were scheduled is applied by the
// next round; the round that scheduled them is not reported applied.
func TestPolicySavedAfterServicesScheduledIsApplied(t *testing.T) {
	const iccid = "8986001111111111111"
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: iccid, Revision: 1}}
	be := hookedModeBackend{workerStatusBackendStub: &workerStatusBackendStub{opMode: backend.ModeLowPower}}
	var p *Pool
	var w *Worker
	// Scheduling the phone services of this policy clears the VoWiFi recover
	// state, which is set again once the radio is online. The save lands at the
	// first read after the clear, past the read: only a later check can see it.
	online, saved := false, false
	be.onSetMode = func(mode backend.OperatingMode) {
		if mode == backend.ModeOnline && !online {
			online = true
			p.voWiFiHost().MarkDesiredRecoverFailed(w.ID, time.Now(), errors.New("set after online"))
		}
	}
	store.onRead = func(int) {
		if online && !saved && !p.voWiFiHost().HasDesiredRecoverState(w.ID) {
			saved = true
			store.save(cardpolicy.Policy{ICCID: iccid, AirplaneEnabled: true})
		}
	}
	p, w = policyRevisionPool(t, store, be)

	res := p.resolveAndApplyPolicy(w, "test")

	if !res.Applied || !w.Config.AirplaneEnabled {
		t.Fatalf("result = %+v airplane=%v; want the saved flight policy applied", res, w.Config.AirplaneEnabled)
	}
	calls := be.setOpModeCalls
	if len(calls) != 2 || calls[0] != backend.ModeOnline || !isPersistFlightOperatingMode(calls[1]) {
		t.Fatalf("radio commands = %v; want online, then flight for the saved policy", calls)
	}
}

// The Lebara UK RF lock and turning the radio off run under the effects lock:
// no policy effect runs between them.
func TestEnforceLebaraUKRadioOffHoldsEffects(t *testing.T) {
	var p *Pool
	held := false
	be := hookedModeBackend{workerStatusBackendStub: &workerStatusBackendStub{opMode: backend.ModeOnline}}
	be.onSetMode = func(mode backend.OperatingMode) {
		if mode != backend.ModeRFOff {
			return
		}
		effects := &p.policyTransitionFor("wwan0").effects
		if held = !effects.TryLock(); !held {
			effects.Unlock()
		}
	}
	p, w := policyRevisionPool(t, &revisionResolver{}, be)

	p.enforceLebaraUKRadioOff(w, "test")

	if !held {
		t.Fatal("the radio was turned off outside the effects lock")
	}
}

// A policy saved during the MBN check restarts the round under the same owner,
// even where an MBN failure ends the round early (radio not suppressed): the
// saved policy is projected, not the one read before the check.
func TestPolicySavedDuringMBNCheckIsApplied(t *testing.T) {
	p, w, _ := mbnPolicyTestDevice()
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: "card", PhoneMode: PhoneModeWiFi, Revision: 1}}
	p.SetPolicyResolver(store)
	saved := false
	p.SetMBNService(mbn.New(mbn.Options{Context: p.ctx, Store: fixedMBNPolicyStore{}, Gateway: unavailableMBNGateway{onOpen: func() {
		if !saved {
			saved = true
			store.save(cardpolicy.Policy{ICCID: "card", PhoneMode: "cellular"})
		}
	}}}))

	p.resolveAndApplyPolicy(w, "identity_ready")

	if got := p.workerConfig(w).PhoneMode; got != "cellular" {
		t.Fatalf("phone mode = %q; want the policy saved during the MBN check", got)
	}
}
