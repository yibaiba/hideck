package device

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/damonto/euicc-go/lpa"
	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/cardpolicy"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/esim"
)

// switchWaitResolver fails every read while fail is set.
type switchWaitResolver struct{ fail atomic.Bool }

func (r *switchWaitResolver) Resolve(iccid string) (cardpolicy.Policy, error) {
	if r.fail.Load() {
		return cardpolicy.Policy{}, errors.New("database is locked")
	}
	return cardpolicy.Policy{ICCID: iccid, Revision: 1}, nil
}

// switchWaitPool is a device whose eSIM switches run the pool's real switch
// callbacks without a card: the switch begins, the SIM becomes the target, and
// afterSwitch runs on its own goroutine, as the eSIM manager runs the finalize.
func switchWaitPool(t *testing.T, afterSwitch func(p *Pool, token uint64)) (*Pool, *Worker, *switchWaitResolver) {
	t.Helper()
	originalDelays := postSwitchIdentityRetryDelays
	postSwitchIdentityRetryDelays = nil // no background refresh reads the stub meanwhile
	t.Cleanup(func() { postSwitchIdentityRetryDelays = originalDelays })
	withFastPostSwitchIdentityPolling(t)

	p := NewPool(&config.Config{})
	t.Cleanup(p.cancel)
	resolver := &switchWaitResolver{}
	p.SetPolicyResolver(resolver)
	be := &esimSwitchRestoreBackendStub{mode: backend.BackendQMI, getMode: backend.ModeOnline, liveICCID: "8944000000000000001", liveIMSI: "234870000000001"}
	mgr := &esim.Manager{}
	setEsimOverviewCacheForTest(t, mgr, &esim.EsimOverview{}) // the finalize's overview reload reads the cache
	w := &Worker{ID: "dev-1", Config: config.DeviceConfig{ID: "dev-1"}, Backend: be, EsimMgr: mgr}
	w.state.Identity.ICCID = be.liveICCID
	p.workers[w.ID] = w

	onBefore, _, _, _, _ := p.buildESIMSwitchCallbacks(w.ID, w, false)
	original := switchProfileForWait
	switchProfileForWait = func(ctx context.Context, _ *Worker, iccid, _ string) error {
		token, err := onBefore(esim.SwitchOperationEnableProfile, iccid)
		reportESIMSwitchStarted(ctx, token)
		if err != nil {
			return err
		}
		be.liveICCID = iccid
		go afterSwitch(p, token)
		return nil
	}
	t.Cleanup(func() { switchProfileForWait = original })
	return p, w, resolver
}

// hideck#132 review: SwitchESIMProfileAndWait returns the failure of its own
// switch's finalize, with the original error, although the switch then ends on
// the target SIM; a Done phase event arriving after the finalize does not
// change it, and the next switch's waiter is not given that failure.
func TestSwitchAndWaitReportsItsOwnFinalizeFailure(t *testing.T) {
	finalized := make(chan struct{}, 1)
	var p *Pool
	p, w, resolver := switchWaitPool(t, func(p *Pool, token uint64) {
		_, onAfter, _, _, onPhase := p.buildESIMSwitchCallbacks("dev-1", p.GetWorker("dev-1"), false)
		onAfter(token)
		onPhase(token, esim.SwitchPhaseDone)
		finalized <- struct{}{}
	})
	const first, second = "8944000000000000087", "8944000000000000095"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	resolver.fail.Store(true)
	err := p.SwitchESIMProfileAndWait(ctx, w.ID, first, "")
	<-finalized
	if err == nil || !strings.Contains(err.Error(), "切卡后最新卡策略未应用") || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("err = %v; want the switch's policy failure with its cause", err)
	}
	if got := w.CurrentICCID(); got != first || p.IsESIMSwitching(w.ID) {
		t.Fatalf("iccid=%s switching=%v; want the switch ended on the target", got, p.IsESIMSwitching(w.ID))
	}

	resolver.fail.Store(false)
	err = p.SwitchESIMProfileAndWait(ctx, w.ID, second, "")
	<-finalized
	if err != nil {
		t.Fatalf("the next switch's waiter got %v", err)
	}
	if got := w.CurrentICCID(); got != second {
		t.Fatalf("iccid = %s; want %s", got, second)
	}
}

// A switch's failure reaches its waiter even when another switch began right
// after it, not as "device operation was replaced".
func TestSwitchAndWaitKeepsItsFailureWhenAnotherSwitchBegins(t *testing.T) {
	finalized := make(chan struct{})
	p, w, resolver := switchWaitPool(t, func(p *Pool, token uint64) {
		defer close(finalized)
		_, onAfter, _, _, _ := p.buildESIMSwitchCallbacks("dev-1", p.GetWorker("dev-1"), false)
		onAfter(token)
		p.beginESIMSwitch("dev-1", "8944000000000000095") // the next switch begins
	})
	resolver.fail.Store(true)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	err := p.SwitchESIMProfileAndWait(ctx, w.ID, "8944000000000000087", "")
	<-finalized
	if err == nil || !strings.Contains(err.Error(), "切卡后最新卡策略未应用") {
		t.Fatalf("err = %v; want the switch's own policy failure", err)
	}
}

// hideck#132 review: each switch keeps its own outcome while its waiter waits.
// The next switch begins and fails too before the initiator of the first one
// returns: the waiter gets its own switch's failure, not the later one's.
func TestSwitchAndWaitKeepsItsFailureWhenALaterSwitchFails(t *testing.T) {
	finalized := make(chan struct{})
	p, w, resolver := switchWaitPool(t, func(p *Pool, token uint64) {
		defer close(finalized)
		_, onAfter, _, _, _ := p.buildESIMSwitchCallbacks("dev-1", p.GetWorker("dev-1"), false)
		onAfter(token)
		next := p.beginESIMSwitch("dev-1", "8944000000000000095")
		p.failESIMSwitchPolicyUnapplied("dev-1", next.SwitchToken, "next_switch", errors.New("next switch failure"))
	})
	resolver.fail.Store(true)
	start := switchProfileForWait
	switchProfileForWait = func(ctx context.Context, worker *Worker, iccid, aid string) error {
		err := start(ctx, worker, iccid, aid)
		<-finalized
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	err := p.SwitchESIMProfileAndWait(ctx, w.ID, "8944000000000000087", "")
	if err == nil || !strings.Contains(err.Error(), "database is locked") || strings.Contains(err.Error(), "next switch failure") {
		t.Fatalf("err = %v; want the waiter's own switch's failure", err)
	}
}

// hideck#132 review round 5: the waiter's own failure, recorded with the next
// switch begun before its observation, is reported, not "device operation was
// replaced".
func TestSwitchAndWaitReportsFailureRecordedWhilePolling(t *testing.T) {
	tokens := make(chan uint64, 1)
	p, w, resolver := switchWaitPool(t, func(_ *Pool, token uint64) { tokens <- token })
	resolver.fail.Store(true)
	var once sync.Once
	p.switchWaitPollHook = func() {
		once.Do(func() {
			_, onAfter, _, _, _ := p.buildESIMSwitchCallbacks("dev-1", p.GetWorker("dev-1"), false)
			onAfter(<-tokens)
			p.beginESIMSwitch("dev-1", "8944000000000000095")
		})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	err := p.SwitchESIMProfileAndWait(ctx, w.ID, "8944000000000000087", "")
	if err == nil || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("err = %v; want the waiter's own switch's failure", err)
	}
}

// The production initiator hands the eSIM manager's switch token back to the
// waiter, also when the switch is refused before the SIM is accessed.
func TestSwitchProfileForWaitReportsTheManagersToken(t *testing.T) {
	prepareErr := errors.New("old VoWiFi task still running")
	mgr := esim.NewManagerWithChannelFactoryCallbacks("dev-1",
		func([]byte) (*lpa.Client, error) { return nil, errors.New("the SIM was accessed") },
		func() {},
		esim.ChannelFactorySwitchCallbacks{OnBeforeSwitch: func(esim.SwitchOperation, string) (uint64, error) { return 7, prepareErr }})
	started := &esimSwitchStarted{}
	err := switchProfileForWait(withESIMSwitchStarted(context.Background(), started), &Worker{ID: "dev-1", EsimMgr: mgr}, "8986001234567890123", "")
	if !errors.Is(err, prepareErr) || started.token != 7 {
		t.Fatalf("err=%v token=%d; want the prepare failure and token 7", err, started.token)
	}
}

// The device ID is trimmed once, so the waiter watches the key the switch
// callbacks use.
func TestSwitchAndWaitTrimsDeviceID(t *testing.T) {
	p, w, _ := switchWaitPool(t, func(p *Pool, token uint64) {
		_, onAfter, _, _, _ := p.buildESIMSwitchCallbacks("dev-1", p.GetWorker("dev-1"), false)
		onAfter(token)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := p.SwitchESIMProfileAndWait(ctx, " "+w.ID+" ", "8944000000000000087", ""); err != nil {
		t.Fatalf("err = %v", err)
	}
}

// Waiters on one device may overlap: each watch gets each switch's outcome,
// one waiter leaving does not drop the other's, and the first failure is kept.
func TestSwitchWatchesOverlap(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	watchA, stopA := p.watchESIMSwitches("dev-1")
	_, stopB := p.watchESIMSwitches("dev-1")
	snapshot := p.beginESIMSwitch("dev-1", "8944000000000000087")
	stopB()
	p.failESIMSwitchPolicyUnapplied("dev-1", snapshot.SwitchToken, "first", errors.New("database is locked"))
	p.failESIMSwitchPolicyUnapplied("dev-1", snapshot.SwitchToken, "second", nil)

	if _, _, err := p.esimSwitchResult("dev-1", watchA, snapshot.SwitchToken); err == nil || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("err = %v; want the first failure, kept after the other waiter left", err)
	}
	stopA()
	p.switchMu.Lock()
	defer p.switchMu.Unlock()
	if len(p.switchWatches) != 0 {
		t.Fatalf("watches = %v; want none after both waiters", p.switchWatches)
	}
}

// Outcomes are kept only while a waiter watches the device: a switch that
// failed before is not in the watch, and the watch is gone once the waiter is.
func TestSwitchOutcomesKeptOnlyWhileWatched(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	earlier := p.beginESIMSwitch("dev-1", "8944000000000000087")
	p.failESIMSwitchPolicyUnapplied("dev-1", earlier.SwitchToken, "unwatched", nil)

	watch, stop := p.watchESIMSwitches("dev-1")
	if _, _, err := p.esimSwitchResult("dev-1", watch, earlier.SwitchToken); err == nil || strings.Contains(err.Error(), "unwatched") {
		t.Fatalf("err = %v; want the unwatched switch unregistered, without its failure", err)
	}
	stop()
	p.switchMu.Lock()
	defer p.switchMu.Unlock()
	if len(p.switchWatches) != 0 {
		t.Fatalf("watches = %v; want none after the waiter", p.switchWatches)
	}
}

// A finalize the timeout guard ends before it reached the card policy gives
// the switch's waiter a failure, not a success on the target SIM; a guard after
// the policy was applied also means the remaining recovery did not finish.
func TestSwitchTimeoutGuardReportsUnappliedPolicyToWaiter(t *testing.T) {
	for _, tc := range []struct {
		name        string
		policyEnded time.Time
		wantErr     bool
	}{
		{"before policy", time.Time{}, true},
		{"after policy", time.Now().Add(-time.Hour), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := NewPool(&config.Config{})
			defer p.cancel()
			watch, stop := p.watchESIMSwitches("dev-1")
			defer stop()
			snapshot := p.beginESIMSwitch("dev-1", "8944000000000000087")
			p.switchMu.Lock()
			current := p.switchContexts["dev-1"]
			current.PolicyEndedAt = tc.policyEnded
			p.switchContexts["dev-1"] = current
			p.switchMu.Unlock()

			p.guardESIMSwitchTimeout("dev-1", snapshot.CapturedAt, time.Millisecond, time.Millisecond)

			switching, _, err := p.esimSwitchResult("dev-1", watch, snapshot.SwitchToken)
			if switching || (err != nil) != tc.wantErr || (err != nil && !strings.Contains(err.Error(), "switch_timeout_guard")) {
				t.Fatalf("switching=%v err=%v; want the guard's failure=%v", switching, err, tc.wantErr)
			}
		})
	}
}

// airplaneSwitchResolver gives every card an airplane policy.
type airplaneSwitchResolver struct{}

func (airplaneSwitchResolver) Resolve(iccid string) (cardpolicy.Policy, error) {
	return cardpolicy.Policy{ICCID: iccid, AirplaneEnabled: true, Revision: 1}, nil
}

// radioOffFailingBackend refuses to turn the radio off.
type radioOffFailingBackend struct {
	*esimSwitchRestoreBackendStub
	err error
}

func (b radioOffFailingBackend) SetOperatingMode(ctx context.Context, mode backend.OperatingMode) error {
	if mode == backend.ModeRFOff {
		return b.err
	}
	return b.esimSwitchRestoreBackendStub.SetOperatingMode(ctx, mode)
}

// hideck#132 review round 4: a switch whose finalize cannot turn the radio off
// for the card's airplane policy gives its waiter radio_off_failed with the
// modem's original error, not a success.
func TestSwitchAndWaitReportsRadioOffFailure(t *testing.T) {
	finalized := make(chan struct{}, 1)
	p, w, _ := switchWaitPool(t, func(p *Pool, token uint64) {
		_, onAfter, _, _, _ := p.buildESIMSwitchCallbacks("dev-1", p.GetWorker("dev-1"), false)
		onAfter(token)
		finalized <- struct{}{}
	})
	p.SetPolicyResolver(airplaneSwitchResolver{})
	rejected := errors.New("DMS SetOperatingMode: QMI_ERR_INVALID_TRANSITION") // QMI's answer: AT is not tried
	w.Backend = radioOffFailingBackend{esimSwitchRestoreBackendStub: w.Backend.(*esimSwitchRestoreBackendStub), err: rejected}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	err := p.SwitchESIMProfileAndWait(ctx, w.ID, "8944000000000000087", "")
	<-finalized
	if err == nil || !strings.Contains(err.Error(), "radio_off_failed") || !errors.Is(err, rejected) {
		t.Fatalf("err = %v; want radio_off_failed with the modem's error", err)
	}
}

// hideck#132 review round 4: the waiter reads the epoch, its outcome and the
// identity in one transition critical section, so a later switch to the same
// target cannot begin and complete between those reads. The observation holds
// that lock at its hook; a switch begun from there completes only after it, and
// the waiter then reports the replacement instead of taking the later
// completion for its own.
func TestSwitchWaitObservationExcludesALaterSwitch(t *testing.T) {
	const target = "8944000000000000087"
	p, w, _ := switchWaitPool(t, func(*Pool, uint64) {})
	completed := make(chan struct{})
	var once sync.Once
	p.switchWaitObserveHook = func() {
		once.Do(func() {
			if transition := p.policyTransitionFor(w.ID); transition.TryLock() {
				transition.Unlock()
				t.Error("the waiter's observation does not hold the transition lock")
			}
			go func() {
				next := p.beginESIMSwitch(w.ID, target)
				_, onAfter, _, _, _ := p.buildESIMSwitchCallbacks(w.ID, w, false)
				onAfter(next.SwitchToken)
				close(completed)
			}()
			// Correct code blocks the later switch on the transition lock held
			// here; the wait also gives a split observation the chance to let
			// it complete.
			select {
			case <-completed:
				t.Error("a later switch completed inside the waiter's observation")
			case <-time.After(300 * time.Millisecond):
			}
		})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	err := p.SwitchESIMProfileAndWait(ctx, w.ID, target, "")
	<-completed
	if err == nil || !strings.Contains(err.Error(), "replaced") {
		t.Fatalf("err = %v; want the later switch reported as a replacement", err)
	}
}
