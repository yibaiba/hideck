package device

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
	switchProfileForWait = func(_ context.Context, _ *Worker, iccid, _ string) error {
		token, err := onBefore(esim.SwitchOperationEnableProfile, iccid)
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

// A finalize the timeout guard ends before it reached the card policy gives
// the switch's waiter a failure, not a success on the target SIM; a guard after
// the policy was applied records none.
func TestSwitchTimeoutGuardReportsUnappliedPolicyToWaiter(t *testing.T) {
	for _, tc := range []struct {
		name        string
		policyEnded time.Time
		wantErr     bool
	}{
		{"before policy", time.Time{}, true},
		{"after policy", time.Now().Add(-time.Hour), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := NewPool(&config.Config{})
			defer p.cancel()
			before := policySwitchEpoch(p.policyTransitionFor("dev-1"))
			snapshot := p.beginESIMSwitch("dev-1", "8944000000000000087")
			p.switchMu.Lock()
			current := p.switchContexts["dev-1"]
			current.PolicyEndedAt = tc.policyEnded
			p.switchContexts["dev-1"] = current
			p.switchMu.Unlock()

			p.guardESIMSwitchTimeout("dev-1", snapshot.CapturedAt, time.Millisecond, time.Millisecond)

			switching, err := p.esimSwitchResult("dev-1", before, snapshot.Epoch)
			if switching || (err != nil) != tc.wantErr || (err != nil && !strings.Contains(err.Error(), "switch_timeout_guard")) {
				t.Fatalf("switching=%v err=%v; want the guard's failure=%v", switching, err, tc.wantErr)
			}
		})
	}
}
