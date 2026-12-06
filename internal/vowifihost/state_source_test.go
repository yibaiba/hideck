package vowifihost

import (
	"context"
	"errors"
	"testing"

	"github.com/iniwex5/vowifi-go/runtimehost"
)

func TestRuntimeSnapshotDistinguishesRetriesInOneGeneration(t *testing.T) {
	m := NewManager()
	ctx := lifecycleCommandContext(context.Background(), LifecycleCommand{DeviceID: "dev", Generation: 1, StateSourceID: 10})
	first, err := m.beginRuntimeStart(ctx, "dev")
	if err != nil || !first.Accepted {
		t.Fatalf("first claim = %+v, %v", first, err)
	}
	m.FailStart("dev", first.Epoch, runtimehost.State{Phase: "error"}, errors.New("old failure"))
	old, _ := m.Snapshot("dev")
	ctx = lifecycleCommandContext(context.Background(), LifecycleCommand{DeviceID: "dev", Generation: 1, StateSourceID: 11})
	second, err := m.beginRuntimeStart(ctx, "dev")
	if err != nil || !second.Accepted {
		t.Fatalf("second claim = %+v, %v", second, err)
	}
	current, ok := m.Snapshot("dev")
	if !ok || current.SourceID != 11 || current.Generation != 1 || current.State.LastError != "" || current.State.Phase != "" {
		t.Fatalf("new snapshot inherited an old failure: %+v", current)
	}
	if old.SourceID != 10 || old.State.LastError != "old failure" {
		t.Fatalf("queued snapshot lost its original source: %+v", old)
	}
}

func TestTakeoverReturnsItsOwnGeneration(t *testing.T) {
	m := NewManager()
	reserved := m.InvalidateForCommand("dev", "restart")
	m.InvalidateRuntime("dev", "disable")
	if reserved == 0 || reserved == m.CurrentLifecycleGeneration("dev") {
		t.Fatal("restart adopted the later disable generation")
	}
	called := false
	m.SetLifecycleRunForTest(func(context.Context, LifecycleCommand) error { called = true; return nil })
	if err := m.SubmitLifecycle(context.Background(), LifecycleCommand{DeviceID: "dev", Kind: LifecycleCommandRestart, Generation: reserved}); err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("retired restart ran after the later disable")
	}
}
