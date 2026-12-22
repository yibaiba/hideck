package device

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestReview132ATRejectionMustNotReportPolicyApplied(t *testing.T) {
	p, w, _, _, _ := ownedATFallbackPool(t, nil)
	w.state.Identity.IMSI = "460011234567890"
	be := w.Backend.(hookedModeBackend)
	rejected := errors.New("modem rejected AT+CFUN=4")
	var rejectedWrites atomic.Int32
	p.openATSession = func(string) (atSerialSession, error) {
		return &controlledATSession{execute: func(cmd string, _ time.Duration) (string, error) {
			if cmd == "AT+CFUN=4" {
				rejectedWrites.Add(1)
			}
			return "+CME ERROR: 3\r\n", rejected
		}}, nil
	}
	err := p.ApplyCurrentCardPolicy(w.ID, "review132_failed_radio_off")
	if rejectedWrites.Load() != 1 {
		t.Fatalf("expected exactly one rejected radio-off write, got %d", rejectedWrites.Load())
	}
	if err == nil {
		t.Fatalf("policy reported success despite QMI and AT radio-off failure: mode=%v airplane=%v", be.opMode, p.workerConfig(w).AirplaneEnabled)
	}
	if !errors.Is(err, rejected) {
		t.Fatalf("radio failure lost its original cause: %v", err)
	}
}

func TestReview132WaitDoesNotAcceptLaterSameTargetSwitch(t *testing.T) {
	const target = "8944000000000000087"
	p, w, _ := switchWaitPool(t, func(*Pool, uint64) {})
	var once sync.Once
	p.switchWaitPollHook = func() {
		once.Do(func() {
			// The first waiter's epoch was read already. Another request
			// starts and finishes the same target before its outcome is read.
			next := p.beginESIMSwitch(w.ID, target)
			_, onAfter, _, _, _ := p.buildESIMSwitchCallbacks(w.ID, w, false)
			onAfter(next.SwitchToken)
			if p.IsESIMSwitching(w.ID) || w.CurrentICCID() != target {
				t.Fatalf("later switch did not finish: iccid=%s switching=%v", w.CurrentICCID(), p.IsESIMSwitching(w.ID))
			}
		})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := p.SwitchESIMProfileAndWait(ctx, w.ID, target, "")
	if err == nil || !strings.Contains(err.Error(), "replaced") {
		t.Fatalf("superseded waiter accepted the later operation's completion: %v", err)
	}
}
