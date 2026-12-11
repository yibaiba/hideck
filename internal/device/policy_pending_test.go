package device

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	qmimanager "github.com/iniwex5/quectel-qmi-go/pkg/manager"
	"github.com/iniwex5/quectel-qmi-go/pkg/qmi"
	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/cardpolicy"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/modemvoice/host"
)

// switchPolicyBackend reports the switch target ready and takes radio commands.
type switchPolicyBackend struct {
	*workerStatusBackendStub
	iccid string
}

func (b switchPolicyBackend) GetUIMReadiness(context.Context) (qmimanager.UIMReadiness, error) {
	return qmimanager.UIMReadiness{
		TransportReady: true, ControlReady: true, UIMReady: true,
		SIMStatus: qmi.SIMReady, Reason: qmimanager.UIMReadinessReady,
		ICCID: b.iccid, IMSI: "imsi-target",
	}, nil
}

// savesDuringFirstRounds saves the policy on each of the first n reads: every
// round then reads a policy that is no longer current when it checks it.
func savesDuringFirstRounds(store *revisionResolver, n int) {
	store.onRead = func(reads int) {
		if reads <= n {
			store.save(store.pol)
		}
	}
}

// hideck#132 review: a switch whose policy apply is left pending by saves is not
// ready until the policy coordination has applied the latest revision.
func TestPendingPolicyIsAppliedBeforeSwitchReady(t *testing.T) {
	const iccid = "8986001111111111111"
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: iccid, AirplaneEnabled: true, Revision: 1}}
	savesDuringFirstRounds(store, 2*maxPolicyApplyRounds) // a read and a check per round
	stub := &workerStatusBackendStub{opMode: backend.ModeOnline}
	p, w := policyRevisionPool(t, store, switchPolicyBackend{workerStatusBackendStub: stub, iccid: iccid})
	continued := 0
	p.policyPendingRoundHook = func() { continued++ }

	result := p.runPostSwitchConvergence(w.ID, 7, w, esimSwitchContext{TargetICCID: iccid})

	if !result.Ready || result.PolicyUnapplied {
		t.Fatalf("result = %+v; want ready once the latest revision is applied", result)
	}
	if continued == 0 {
		t.Fatal("the apply never fell behind: the test did not reach the pending branch")
	}
	if !w.Config.AirplaneEnabled || len(stub.setOpModeCalls) != 1 || stub.setOpModeCalls[0] != backend.ModeRFOff {
		t.Fatalf("airplane=%v radio commands=%v; want the latest airplane policy applied", w.Config.AirplaneEnabled, stub.setOpModeCalls)
	}
}

// The continuation ends when its owner is gone; the switch's apply after the
// identity refresh then reports the policy unapplied instead of ready. (Before
// the refresh an owner change is left to the finalize's token and owner checks,
// see TestPolicyBeforeIdentityLeavesUnconfirmedOwnerToRefresh.)
func TestPendingPolicyEndsWhenOwnerChanges(t *testing.T) {
	const iccid = "8986001111111111111"
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: iccid, AirplaneEnabled: true, Revision: 1}}
	savesDuringFirstRounds(store, 2*maxPolicyApplyRounds)
	stub := &workerStatusBackendStub{opMode: backend.ModeOnline}
	p, w := policyRevisionPool(t, store, switchPolicyBackend{workerStatusBackendStub: stub, iccid: iccid})
	p.policyPendingRoundHook = func() {
		p.policyTransitionFor(w.ID).switchEpoch++ // a newer switch took the device
	}

	res := p.applySwitchPolicy(w.ID, 7, w)

	if !policyLeftUnapplied(res) || res.Reason != "owner_changed" {
		t.Fatalf("result = %+v; want the policy reported unapplied for the owner change", res)
	}
	if len(stub.setOpModeCalls) != 0 {
		t.Fatalf("radio commands = %v; want none from the old owner", stub.setOpModeCalls)
	}
}

// A second caller left pending under the same owner joins the running
// continuation, which applies once more for it.
func TestPendingPolicyJoinsRunForSameOwner(t *testing.T) {
	const iccid = "8986001111111111111"
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: iccid, Revision: 1}}
	be := &workerStatusBackendStub{opMode: backend.ModeOnline}
	p, w := policyRevisionPool(t, store, be)
	transition := p.policyTransitionFor(w.ID)
	transition.Lock()
	owner := capturePolicyOwner(w, transition)
	transition.Unlock()
	req := policyApplyRequest{owner: owner, reason: "test"}

	release := make(chan struct{})
	rounds := 0
	p.policyPendingRoundHook = func() {
		rounds++
		if rounds == 1 {
			<-release
		}
	}
	first := p.continuePolicyApply(req)
	second := p.continuePolicyApply(req)
	close(release)

	if first != second {
		t.Fatal("a caller with the same owner started a second continuation")
	}
	if res := first.wait(); !res.Applied {
		t.Fatalf("continuation = %+v; want applied", res)
	}
	if rounds != 2 {
		t.Fatalf("continued rounds = %d; want one more for the joining caller", rounds)
	}
	p.policyPendingMu.Lock()
	left := len(p.policyPending)
	p.policyPendingMu.Unlock()
	if left != 0 {
		t.Fatalf("%d continuations left registered after the run ended", left)
	}
}

// hideck#132 round 2: a save after the coordination's last check of a round
// makes it apply once more, rather than report the older revision applied.
func TestPendingPolicyAppliesSaveAfterItsLastCheck(t *testing.T) {
	const iccid = "8986001111111111111"
	run := func(saveAtRead int) (rounds, reads int) {
		store := &revisionResolver{pol: cardpolicy.Policy{ICCID: iccid, Revision: 1}}
		p, w := policyRevisionPool(t, store, &workerStatusBackendStub{opMode: backend.ModeOnline})
		transition := p.policyTransitionFor(w.ID)
		transition.Lock()
		owner := capturePolicyOwner(w, transition)
		transition.Unlock()
		p.policyPendingRoundHook = func() { rounds++ }
		store.onRead = func(n int) {
			if n == saveAtRead { // returns the revision read before this save
				store.save(cardpolicy.Policy{ICCID: iccid})
				p.NoteCardPolicySaved(iccid)
			}
		}
		if res := p.continuePolicyApply(policyApplyRequest{owner: owner, reason: "test"}).wait(); !res.Applied {
			t.Fatalf("continuation = %+v; want applied", res)
		}
		store.mu.Lock()
		defer store.mu.Unlock()
		return rounds, store.reads
	}
	_, readsPerRound := run(0)
	if rounds, _ := run(readsPerRound); rounds != 2 {
		t.Fatalf("rounds = %d after a save at the last check; want one more round for it", rounds)
	}
}

// hideck#132 round 3: a save written but not yet reported when the coordination
// ends its last round is applied, not passed over with the older revision
// published as applied.
func TestPendingPolicyWaitsForSaveBeingReported(t *testing.T) {
	const iccid = "8986001111111111111"
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: iccid, Revision: 1}}
	p, w := policyRevisionPool(t, store, &workerStatusBackendStub{opMode: backend.ModeOnline})
	transition := p.policyTransitionFor(w.ID)
	transition.Lock()
	owner := capturePolicyOwner(w, transition)
	transition.Unlock()
	rounds := 0
	p.policyPendingRoundHook = func() { rounds++ }
	var run *pendingPolicyApply
	runSet := make(chan struct{})
	var once sync.Once
	p.policyPendingEndHook = func() {
		once.Do(func() {
			saved := make(chan struct{})
			go func() {
				_ = p.WithCardPolicyCommit(iccid, func() error {
					store.save(cardpolicy.Policy{ICCID: iccid})
					close(saved)
					<-runSet
					select { // the run must not end with this save written and unreported
					case <-run.done:
					case <-time.After(300 * time.Millisecond):
					}
					p.NoteCardPolicySaved(iccid)
					return nil
				})
			}()
			<-saved
		})
	}

	run = p.continuePolicyApply(policyApplyRequest{owner: owner, reason: "test"})
	close(runSet)
	if res := run.wait(); !res.Applied || rounds != 2 {
		t.Fatalf("continuation = %+v after %d rounds; want the save applied in a second round", res, rounds)
	}
}

// An asynchronous operation refused for a revision saved since, while its owner
// still holds the device, has the latest revision applied under that owner.
func TestStaleAsyncDecisionReappliesLatestRevision(t *testing.T) {
	const iccid = "8986001111111111111"
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: iccid, Revision: 1}}
	p, w := policyRevisionPool(t, store, &workerStatusBackendStub{opMode: backend.ModeOnline})
	transition := p.policyTransitionFor(w.ID)
	transition.Lock()
	owner := capturePolicyOwner(w, transition)
	transition.Unlock()
	store.save(cardpolicy.Policy{ICCID: iccid}) // a number saved: nothing projected
	d := policyDecision{owner: owner, revision: 1}
	pending := func() *pendingPolicyApply {
		p.policyPendingMu.Lock()
		defer p.policyPendingMu.Unlock()
		return p.policyPending[w.ID]
	}

	// A start its apply cancelled was replaced by that apply: no re-apply.
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.validateNativeVoLTEStart(w.ID, &nativeVoLTEStart{ctx: cancelled, decision: &d}); err == nil {
		t.Fatal("cancelled start: err = nil; want refused")
	}
	if _, err := p.prepareModemVoiceChecked(host.WithEnableToken(cancelled, d), w.ID); err == nil {
		t.Fatal("cancelled modem voice preparation: err = nil; want refused")
	}
	if run := pending(); run != nil {
		t.Fatal("a cancelled operation handed the policy to the coordination")
	}

	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	p.policyPendingRoundHook = func() { once.Do(func() { close(entered); <-release }) }
	if err := p.validateNativeVoLTEStart(w.ID, &nativeVoLTEStart{ctx: context.Background(), decision: &d}); !errors.Is(err, errPolicyRevisionChanged) {
		t.Fatalf("stale decision: err = %v; want refused", err)
	}
	select {
	case <-entered: // the coordination is held in its first round, still registered
	case <-time.After(5 * time.Second):
		t.Fatal("no one applies the latest revision after the refusal")
	}
	run := pending()
	close(release)
	if run == nil {
		t.Fatal("the coordination applying the latest revision is not registered")
	}
	if res := run.wait(); !res.Applied {
		t.Fatalf("re-apply = %+v; want the latest revision applied", res)
	}
}

// hideck#132 round 3: a continuation for an owner a switch has since replaced
// does not take the device's coordination from the newer owner's.
func TestOlderOwnerLeavesNewerPolicyContinuation(t *testing.T) {
	const iccid = "8986001111111111111"
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: iccid, Revision: 1}}
	p, w := policyRevisionPool(t, store, &workerStatusBackendStub{opMode: backend.ModeOnline})
	transition := p.policyTransitionFor(w.ID)
	transition.Lock()
	older := capturePolicyOwner(w, transition)
	transition.switchEpoch++ // a switch aborted before the identity moved
	newer := capturePolicyOwner(w, transition)
	transition.Unlock()
	release := make(chan struct{})
	p.policyPendingRoundHook = func() { <-release }

	newerRun := p.continuePolicyApply(policyApplyRequest{owner: newer, reason: "test"})
	olderRun := p.continuePolicyApply(policyApplyRequest{owner: older, reason: "async_decision_stale"})
	p.policyPendingMu.Lock()
	registered := p.policyPending[w.ID]
	p.policyPendingMu.Unlock()
	close(release)
	if registered != newerRun {
		t.Fatal("the older owner's continuation replaced the newer owner's")
	}
	if res := olderRun.wait(); res.Reason != "owner_changed" {
		t.Fatalf("older run = %+v; want it ended at its owner check", res)
	}
	if res := newerRun.wait(); !res.Applied {
		t.Fatalf("newer run = %+v; want the latest revision applied", res)
	}
}

// The switch timeout guard leaves a switch whose finalize waits on pending card
// policy marked in progress, and clears it once the wait is over.
func TestSwitchTimeoutGuardWaitsForPendingPolicy(t *testing.T) {
	now := time.Now()
	const guard, recheck = 2 * time.Minute, time.Minute
	cases := []struct {
		name    string
		current esimSwitchContext
		want    time.Duration
	}{
		{"policy being applied", esimSwitchContext{PolicyPending: true}, recheck},
		{"policy applied 10s ago", esimSwitchContext{PolicyEndedAt: now.Add(-10 * time.Second)}, guard - 10*time.Second},
		{"policy applied a guard ago", esimSwitchContext{PolicyEndedAt: now.Add(-guard)}, 0},
		{"no policy apply", esimSwitchContext{}, 0},
	}
	for _, tc := range cases {
		if got := esimSwitchGuardWait(tc.current, now, guard, recheck); got != tc.want {
			t.Errorf("%s: guard waits %v; want %v", tc.name, got, tc.want)
		}
	}
}

// hideck#132 round 2: the switch is marked policy pending for its whole apply,
// not only while it waits for the coordination, and the end is recorded.
func TestSwitchPolicyApplyMarksPendingThroughout(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	w := &Worker{ID: "wwan0", Config: config.DeviceConfig{ID: "wwan0"}}
	p.workers[w.ID] = w
	snapshot := p.beginESIMSwitch(w.ID, "8986001111111111111")
	var pendingDuringApply bool
	p.SetPolicyResolver(&revisionResolver{onRead: func(int) {
		current, _ := p.finishESIMSwitch(w.ID)
		pendingDuringApply = current.PolicyPending
	}})
	w.state.Identity.ICCID, w.state.Identity.Generation, w.state.Identity.Phase = "8986001111111111111", 1, simIdentityPhaseReady
	p.updateESIMSwitchIdentityGeneration(w.ID, snapshot.SwitchToken, 1) // the switch confirmed this identity

	p.applySwitchPolicy(w.ID, snapshot.SwitchToken, w)

	current, _ := p.finishESIMSwitch(w.ID)
	if !pendingDuringApply || current.PolicyPending || current.PolicyEndedAt.IsZero() {
		t.Fatalf("pending during apply=%v after=%v ended at %v; want pending throughout, then the end recorded",
			pendingDuringApply, current.PolicyPending, current.PolicyEndedAt)
	}
}

// A finalize whose policy apply failed (here the policy could not be read)
// ends degraded without the snapshot restore, and the switch's waiter gets the
// failure; a later switch's waiter does not.
func TestSwitchFinalizeReportsFailedPolicyToWaiter(t *testing.T) {
	const iccid = "460001234567890"
	p := NewPool(&config.Config{})
	defer p.cancel()
	p.SetPolicyResolver(&revisionResolver{pol: cardpolicy.Policy{ICCID: iccid, NetworkEnabled: true, Revision: 1}, errAt: 1})
	be := &esimSwitchRestoreBackendStub{mode: backend.BackendQMI, getMode: backend.ModeOnline, liveICCID: iccid, liveIMSI: iccid}
	w := &Worker{ID: "dev-1", Config: config.DeviceConfig{ID: "dev-1", NetworkEnabled: true}, Backend: be}
	p.workers["dev-1"] = w
	watch, stop := p.watchESIMSwitches("dev-1")
	defer stop()
	withSwitchSnapshot(p, "dev-1", esimSwitchContext{FlightModeBefore: true, Epoch: 7, SwitchToken: 3})
	p.switchMu.Lock()
	p.switchTokens["dev-1"] = 3 // a finalize without a token is checked as the other token-less steps are
	// The switch and a later one, as beginESIMSwitch records them.
	watch.outcomes[3] = &esimSwitchOutcome{epoch: 7}
	watch.outcomes[4] = &esimSwitchOutcome{epoch: 8}
	p.switchMu.Unlock()

	p.handleESIMSwitchAfter("dev-1", 0)

	if len(be.setCalls) != 0 {
		t.Fatalf("radio commands = %v; want the finalize ended at the failed policy, without a snapshot restore", be.setCalls)
	}
	if _, _, err := p.esimSwitchResult("dev-1", watch, 3); err == nil {
		t.Fatal("the switch's waiter got no failure")
	}
	if _, _, err := p.esimSwitchResult("dev-1", watch, 4); err != nil {
		t.Fatalf("a later switch's waiter got %v", err)
	}
	// round 3: a waiter whose request began no switch is not given an earlier one's failure.
	if _, _, err := p.esimSwitchResult("dev-1", watch, 0); err == nil || strings.Contains(err.Error(), "切卡后最新卡策略未应用") {
		t.Fatalf("a waiter whose request began no switch got %v; want the switch reported unregistered", err)
	}
}

// hideck#132 review: the switch finalize does not restore the pre-switch
// snapshot over a policy left unapplied; the radio stays as it is. The worker
// has no ICCID until the identity refresh, so the apply left pending here is
// the one after it.
func TestSwitchFinalizeSkipsSnapshotRestoreForUnappliedPolicy(t *testing.T) {
	const iccid = "460001234567890"
	p := NewPool(&config.Config{})
	defer p.cancel()
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: iccid, NetworkEnabled: true, Revision: 1}}
	saving := true
	store.onRead = func(int) {
		if saving {
			store.save(store.pol)
		}
	}
	p.SetPolicyResolver(store)
	be := &esimSwitchRestoreBackendStub{mode: backend.BackendQMI, getMode: backend.ModeOnline, liveICCID: iccid, liveIMSI: iccid}
	w := &Worker{ID: "dev-1", Config: config.DeviceConfig{ID: "dev-1", NetworkEnabled: true}, Backend: be}
	p.workers["dev-1"] = w
	withSwitchSnapshot(p, "dev-1", esimSwitchContext{FlightModeBefore: true})
	continued := 0
	p.policyPendingRoundHook = func() {
		continued++
		p.policyTransitionFor("dev-1").switchEpoch++ // the pending apply loses its owner
		saving = false
	}

	p.handleESIMSwitchAfter("dev-1", 0)

	if continued != 1 {
		t.Fatalf("continued rounds = %d; want one apply left pending", continued)
	}
	if len(be.setCalls) != 0 {
		t.Fatalf("radio commands = %v; want the finalize ended at the unapplied policy, without a snapshot restore", be.setCalls)
	}
}

// hideck#132 round 3: an apply before the identity refresh that finds no ICCID
// or an owner not yet confirmed leaves the policy to the apply after the
// refresh; other outcomes still end the switch as unapplied.
func TestPolicyBeforeIdentityLeavesUnconfirmedOwnerToRefresh(t *testing.T) {
	for _, tc := range []struct {
		res  policyApplyResult
		want bool
	}{
		{policyApplyResult{Reason: "iccid_empty"}, false},
		{policyApplyResult{Reason: "owner_changed", Err: errPolicyOwnerChanged}, false},
		{policyApplyResult{Reason: "resolve_failed", Err: errors.New("database is locked")}, true},
		{policyApplyResult{Reason: "policy_revision_pending", Err: errPolicyRevisionChanged}, true},
	} {
		if got := policyLeftUnappliedBeforeIdentity(tc.res); got != tc.want {
			t.Errorf("%s: left unapplied = %v; want %v", tc.res.Reason, got, tc.want)
		}
	}
}

// hideck#132 round 3: a direct apply left pending by saves reports the
// coordination's outcome, and a failure keeps its cause.
func TestApplyCurrentCardPolicyWaitsForPendingApply(t *testing.T) {
	const iccid = "8986001111111111111"
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: iccid, Revision: 1}}
	savesDuringFirstRounds(store, 2*maxPolicyApplyRounds) // a read and a check per round
	p, w := policyRevisionPool(t, store, &workerStatusBackendStub{opMode: backend.ModeOnline})
	continued := 0
	p.policyPendingRoundHook = func() { continued++ }

	if err := p.ApplyCurrentCardPolicy(w.ID, "test"); err != nil || continued == 0 {
		t.Fatalf("err = %v after %d continued rounds; want the pending apply's success", err, continued)
	}

	store.mu.Lock()
	store.onRead, store.errAt = nil, store.reads+1
	store.mu.Unlock()
	if err := p.ApplyCurrentCardPolicy(w.ID, "test"); err == nil || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("err = %v; want the resolver's error kept", err)
	}
}
