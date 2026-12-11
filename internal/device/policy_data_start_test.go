package device

import (
	"errors"
	"testing"

	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/cardpolicy"
)

// hideck#132 review: the slow part of a policy data start runs outside the
// card's commit lock; a save meanwhile tears the prepared connection down and
// the next round connects under the saved revision.
func TestPolicyDataStartPreparesOutsideCommitLock(t *testing.T) {
	const iccid = "8986001111111111111"
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: iccid, NetworkEnabled: true, Revision: 1}}
	p, w := policyRevisionPool(t, store, &workerStatusBackendStub{opMode: backend.ModeOnline})
	prepares, aborts := 0, 0
	nc := &fakeController{abortHook: func() { aborts++ }}
	nc.connectHook = func() {
		prepares++
		if p.CardPolicyCommitHeldForTest(iccid) {
			t.Error("the slow connect ran under the card's commit lock")
			return
		}
		if effects := &p.policyTransitionFor(w.ID).effects; !effects.TryLock() {
			t.Error("the slow connect ran under the device's effects lock")
		} else {
			effects.Unlock()
		}
		if prepares == 1 { // the user saves while the bearer comes up
			_ = p.WithCardPolicyCommit(iccid, func() error {
				store.save(cardpolicy.Policy{ICCID: iccid, NetworkEnabled: true})
				return nil
			})
		}
	}
	w.netOverride = nc

	res := p.resolveAndApplyPolicy(w, "test")

	if !res.Applied {
		t.Fatalf("result = %+v; want the saved policy applied", res)
	}
	if prepares != 2 || aborts != 1 || !nc.connected {
		t.Fatalf("prepares=%d aborts=%d connected=%v; want the first start torn down and the second committed", prepares, aborts, nc.connected)
	}
}

// The radio permission is checked again at commit: a radio suppressed while
// the bearer came up keeps the prepared connection off the host.
func TestPolicyDataStartAbortsWhenRadioSuppressedMeanwhile(t *testing.T) {
	const iccid = "8986001111111111111"
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: iccid, NetworkEnabled: true, Revision: 1}}
	p, w := policyRevisionPool(t, store, &workerStatusBackendStub{opMode: backend.ModeOnline})
	aborts := 0
	nc := &fakeController{abortHook: func() { aborts++ }}
	nc.connectHook = func() { w.cellularRadioSuppressed.Store(true) }
	w.netOverride = nc

	if res := p.resolveAndApplyPolicy(w, "test"); res.Reason == "data_start_failed" {
		t.Fatalf("result = %+v; a radio suppressed meanwhile is not a failed start", res)
	}

	if nc.connected || aborts != 1 {
		t.Fatalf("connected=%v aborts=%d; want the prepared start torn down", nc.connected, aborts)
	}
}

// hideck#132 round 2: the effect never dials. Data that dropped between the
// prepare and the effect is prepared again outside the locks, then committed.
func TestPolicyDataStartNeverDialsInsideEffect(t *testing.T) {
	const iccid = "8986001111111111111"
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: iccid, NetworkEnabled: true, Revision: 1}}
	p, w := policyRevisionPool(t, store, &workerStatusBackendStub{opMode: backend.ModeOnline})
	prepares, answers := 0, 0
	nc := &fakeController{}
	nc.connectHook = func() { prepares++ }
	nc.connectedHook = func() bool {
		answers++
		return answers == 1 || nc.connected // up when prepared, dropped before the effect
	}
	w.netOverride = nc

	res := p.resolveAndApplyPolicy(w, "test")

	if !res.Applied || nc.fullConnects != 0 || prepares != 1 || !nc.connected {
		t.Fatalf("result=%+v full connects=%d prepares=%d connected=%v; want one prepared start committed, no dial in the effect",
			res, nc.fullConnects, prepares, nc.connected)
	}
}

// A decision gone stale during the registration wait activates no bearer.
func TestPolicyDataStartRechecksDecisionAfterRegistrationWait(t *testing.T) {
	const iccid = "8986001111111111111"
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: iccid, NetworkEnabled: true, Revision: 1}}
	p, w := policyRevisionPool(t, store, &workerStatusBackendStub{opMode: backend.ModeOnline})
	var prepareRevisions []uint64
	nc := &fakeController{}
	nc.connectHook = func() { prepareRevisions = append(prepareRevisions, store.pol.Revision) }
	w.netOverride = nc
	saved := false
	p.dataStartRegisteredHook = func() {
		if !saved { // the user saves while the first round waits for registration
			saved = true
			store.save(cardpolicy.Policy{ICCID: iccid, NetworkEnabled: true})
		}
	}

	res := p.resolveAndApplyPolicy(w, "test")

	if !res.Applied || len(prepareRevisions) != 1 || prepareRevisions[0] != 2 {
		t.Fatalf("result=%+v bearers prepared at revisions %v; want one, for the saved revision 2", res, prepareRevisions)
	}
}

// A commit that fails leaves its bearer to the abort, and the start is
// prepared once more; a start that still does not come up is reported, not
// reported applied.
func TestPolicyDataStartFailureIsAbortedAndReported(t *testing.T) {
	const iccid = "8986001111111111111"
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: iccid, NetworkEnabled: true, Revision: 1}}
	p, w := policyRevisionPool(t, store, &workerStatusBackendStub{opMode: backend.ModeOnline})
	aborts := 0
	nc := &fakeController{abortHook: func() { aborts++ }, commitErrs: []error{errors.New("host refused")}}
	w.netOverride = nc
	if res := p.resolveAndApplyPolicy(w, "test"); !res.Applied || aborts != 1 || !nc.connected {
		t.Fatalf("result=%+v aborts=%d connected=%v; want the failed commit aborted and the second one up", res, aborts, nc.connected)
	}

	nc.connected = false
	nc.connErr = errors.New("dial rejected")
	res := p.resolveAndApplyPolicy(w, "test")
	if res.Applied || res.Reason != "data_start_failed" || !errors.Is(res.Err, errDataStartFailed) {
		t.Fatalf("result = %+v; want the failed start reported", res)
	}
}

// A config changed since the bearer was prepared, without a save, is applied
// by preparing again for it.
func TestPolicyDataStartPreparesAgainForChangedConfig(t *testing.T) {
	const iccid = "8986001111111111111"
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: iccid, NetworkEnabled: true, Revision: 1}}
	p, w := policyRevisionPool(t, store, &workerStatusBackendStub{opMode: backend.ModeOnline})
	aborts := 0
	var dialled []string
	nc := &fakeController{abortHook: func() { aborts++ }}
	nc.connectHook = func() {
		dialled = append(dialled, nc.appliedConfig.APN)
		if len(dialled) == 1 {
			p.mu.Lock()
			w.Config.APN = "changed"
			p.mu.Unlock()
		}
	}
	w.netOverride = nc

	res := p.resolveAndApplyPolicy(w, "test")

	if !res.Applied || aborts != 1 || len(dialled) != 2 || dialled[1] != "changed" || !nc.connected {
		t.Fatalf("result=%+v aborts=%d dialled=%q connected=%v; want the stale bearer aborted, one for the new APN committed", res, aborts, dialled, nc.connected)
	}
}

// hideck#132 round 3: data found up by the checks before the effect and down
// inside it is prepared again outside the locks, not dialled in the effect.
func TestPolicyDataStartDropInsideEffectIsPreparedOutside(t *testing.T) {
	const iccid = "8986001111111111111"
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: iccid, NetworkEnabled: true, Revision: 1}}
	p, w := policyRevisionPool(t, store, &workerStatusBackendStub{opMode: backend.ModeOnline})
	prepares, answers := 0, 0
	nc := &fakeController{}
	nc.connectHook = func() { prepares++ }
	nc.connectedHook = func() bool {
		answers++
		return answers <= 2 || nc.connected // up for the prepare and the effect's check, then dropped
	}
	w.netOverride = nc

	res := p.resolveAndApplyPolicy(w, "test")

	if !res.Applied || nc.fullConnects != 0 || prepares != 1 || !nc.connected {
		t.Fatalf("result=%+v full connects=%d prepares=%d connected=%v; want one prepared start committed, no dial in the effect",
			res, nc.fullConnects, prepares, nc.connected)
	}
}

// A prepare refused because the controller's own redial came up meanwhile is
// not a failed start: the connected data is taken as it is.
func TestPolicyDataStartTakesDataTheControllerBroughtUp(t *testing.T) {
	const iccid = "8986001111111111111"
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: iccid, NetworkEnabled: true, Revision: 1}}
	p, w := policyRevisionPool(t, store, &workerStatusBackendStub{opMode: backend.ModeOnline})
	nc := &fakeController{connErr: errors.New("cannot prepare a data connect in state connected")}
	nc.connectHook = func() { nc.connected = true }
	w.netOverride = nc

	if res := p.resolveAndApplyPolicy(w, "test"); !res.Applied || nc.fullConnects != 0 {
		t.Fatalf("result=%+v full connects=%d; want the data the controller brought up taken, no failure", res, nc.fullConnects)
	}
}

// The flight effect follows the config held under the effect lock: a config
// that no longer suppresses the radio, without a save, keeps the radio on.
func TestPolicyAirplaneEffectFollowsCurrentConfig(t *testing.T) {
	const iccid = "8986001111111111111"
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: iccid, AirplaneEnabled: true, Revision: 1}}
	be := &workerStatusBackendStub{opMode: backend.ModeOnline}
	p, w := policyRevisionPool(t, store, be)
	p.airplanePreparedHook = func() {
		p.mu.Lock()
		w.Config.AirplaneEnabled = false
		p.mu.Unlock()
	}

	p.resolveAndApplyPolicy(w, "test")

	for _, mode := range be.setOpModeCalls {
		if mode == backend.ModeRFOff {
			t.Fatalf("set calls %v; want no RFOff for a config that no longer asks for flight mode", be.setOpModeCalls)
		}
	}
	if w.cellularRadioSuppressed.Load() {
		t.Fatal("radio still suppressed; want the suppression to follow the current config")
	}
}
