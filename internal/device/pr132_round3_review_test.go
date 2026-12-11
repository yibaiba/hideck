package device

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yibaiba/hideck/internal/backend"
)

func TestReview132ATLockInversionCanLeaveRadioOnline(t *testing.T) {
	p, w, _, qmiTried, commands := ownedATFallbackPool(t, nil)
	be := w.Backend.(hookedModeBackend)
	previousHook := be.onSetMode
	insideLebara := make(chan struct{})
	resumeLebara := make(chan struct{})
	var calls atomic.Int32
	var resumeOnce sync.Once
	resume := func() { resumeOnce.Do(func() { close(resumeLebara) }) }
	defer resume()
	be.onSetMode = func(mode backend.OperatingMode) {
		previousHook(mode)
		if calls.Add(1) == 2 {
			close(insideLebara)
			<-resumeLebara
		}
	}
	w.Backend = be
	releaseAT, err := p.acquireDeviceAT(context.Background(), w.ID)
	if err != nil {
		t.Fatal(err)
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(releaseAT) }
	defer release()
	ownedDone := startOwnedAirplane(p, w)
	<-qmiTried
	waitPolicyLocksFree(t, p, w)
	lebaraDone := make(chan struct{})
	go func() {
		p.enforceLebaraUKRadioOff(w, "review132")
		close(lebaraDone)
	}()
	select {
	case <-insideLebara:
	case <-time.After(time.Second):
		t.Fatal("Lebara effect was not reached")
	}
	release()
	for deadline := time.Now().Add(time.Second); !atGateHeld(p, w.ID); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("owned fallback did not acquire the AT gate")
		}
	}
	w.cacheMu.Lock()
	w.state.Identity.Generation++
	w.state.Identity.IMSI = "234870000000001"
	w.cacheMu.Unlock()
	resume()
	select {
	case <-lebaraDone:
	case <-time.After(2 * radioOffATGateWait):
		t.Fatal("Lebara radio-off did not finish")
	}
	if err := waitOwnedAirplane(t, ownedDone); !errors.Is(err, errPolicyOwnerChanged) {
		t.Fatalf("expected stale owned fallback, got %v", err)
	}
	if sent := commands(); len(sent) == 0 {
		t.Fatalf("both radio-off paths skipped AT after the lock inversion: commands=%v mode=%v", sent, be.opMode)
	}
}

func TestReview132OwnFailureSurvivesNewSwitchBeforeEpochCapture(t *testing.T) {
	finalized := make(chan struct{})
	p, w, resolver := switchWaitPool(t, func(p *Pool, token uint64) {
		defer close(finalized)
		_, onAfter, _, _, _ := p.buildESIMSwitchCallbacks("dev-1", p.GetWorker("dev-1"), false)
		onAfter(token)
		p.beginESIMSwitch("dev-1", "8944000000000000095")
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
	if err == nil || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("own finalize failure was hidden before the wait loop: %v", err)
	}
}
