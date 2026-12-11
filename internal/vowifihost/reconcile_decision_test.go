package vowifihost

import (
	"context"
	"errors"
	"testing"
	"time"
)

var errDecisionStale = errors.New("card policy saved since")

// hideck#132 review: a recover whose policy decision went stale before it ran
// neither runs nor publishes, and leaves the device free for a newer recover.
func TestDesiredRecoverForStaleDecisionNeitherRunsNorPublishes(t *testing.T) {
	m := NewManager()
	ran, reported, stale, newer := false, false, 0, false
	m.SetLifecycleRunForTest(func(context.Context, LifecycleCommand) error { ran = true; return nil })
	token := m.desiredRecoverStore().begin("dev", time.Now())

	m.runDesiredRecover(context.Background(), DesiredRecoverRequest{
		DeviceID: "dev", Generation: m.CurrentOrInitLifecycleGeneration("dev"), token: token,
		Validate: func() error { return errDecisionStale },
		// The re-apply OnStale starts schedules a recover of its own.
		OnStale:  func(error) { stale++; newer = m.BeginDesiredRecover("dev", time.Now()) },
		OnResult: func(string, string, error) { reported = true },
	})

	if ran || reported {
		t.Fatalf("ran=%v reported=%v; want neither for a stale decision", ran, reported)
	}
	if stale != 1 || !newer {
		t.Fatalf("stale reported %d times, newer recover began=%v; want once, after the stale one left the device free", stale, newer)
	}
}

// A decision that goes stale while its recover runs publishes no result, and
// a newer recover begun meanwhile stays in flight.
func TestDesiredRecoverStaleResultLeavesNewerRecover(t *testing.T) {
	m := NewManager()
	newer, reported := false, false
	m.SetLifecycleRunForTest(func(context.Context, LifecycleCommand) error {
		// A newer apply clears the recover state and begins its own recover.
		m.ClearDesiredRecoverState("dev")
		newer = m.BeginDesiredRecover("dev", time.Now())
		return errors.New("recover failed")
	})
	token := m.desiredRecoverStore().begin("dev", time.Now())
	checks := 0

	m.runDesiredRecover(context.Background(), DesiredRecoverRequest{
		DeviceID: "dev", Generation: m.CurrentOrInitLifecycleGeneration("dev"), token: token,
		Validate: func() error {
			if checks++; checks > 1 {
				return errDecisionStale
			}
			return nil
		},
		OnResult: func(string, string, error) { reported = true },
	})

	if !newer || reported {
		t.Fatalf("newer began=%v reported=%v; want the stale result unpublished", newer, reported)
	}
	if m.BeginDesiredRecover("dev", time.Now()) {
		t.Fatal("the stale result took the newer recover out of flight")
	}
	if state, _ := m.DesiredRecoverState("dev"); state.Attempt != 0 || state.LastErr != "" {
		t.Fatalf("recover state = %+v; want no failure recorded from the stale decision", state)
	}
}
