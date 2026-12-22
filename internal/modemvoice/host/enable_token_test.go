package host

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/yibaiba/hideck/internal/modemvoice/media"
)

// hideck#132 round 2: a newer token replaces a preparation still running for an
// older one, so the older outcome is never published for the newer target; a
// session already running is kept for the newer token.
func TestEnableForReplacesPreparationOfOlderToken(t *testing.T) {
	p := &testPort{}
	started := make(chan any, 4)
	release := make(chan struct{})
	c := New(Options{Listen: listenTest, Prepare: func(ctx context.Context, _ string) (*Resources, error) {
		token := EnableToken(ctx)
		started <- token
		if token == "old" {
			<-release
			return nil, errors.New("old preparation failed")
		}
		return &Resources{Port: p, Check: func(context.Context) error { return nil },
			Route: func() (media.AudioRoute, error) { return &testRoute{}, nil }, Close: func(context.Context) error { return nil }}, nil
	}})
	t.Cleanup(func() { _ = c.Disable(context.Background(), "d") })

	c.EnableFor(context.Background(), "d", "old")
	if got := <-started; got != "old" {
		t.Fatalf("first preparation for %v; want old", got)
	}
	c.EnableFor(context.Background(), "d", "new")
	close(release)
	if got := <-started; got != "new" {
		t.Fatalf("second preparation for %v; want new", got)
	}
	waitFor(t, func() bool { return c.DeviceStatus("d")["ready"] == true })

	c.EnableFor(context.Background(), "d", "newer")
	select {
	case got := <-started:
		t.Fatalf("running session prepared again for %v; want it kept", got)
	default:
	}
	if c.DeviceStatus("d")["ready"] != true {
		t.Fatal("running session not kept for the newer token")
	}
}

// A preparation refused as stale reports no failure, while other preparation
// errors still do.
func TestStalePreparationReportsNoFailure(t *testing.T) {
	for _, tc := range []struct {
		err   error
		phase string
	}{
		{fmt.Errorf("%w：policy saved meanwhile", ErrPrepareStale), "stopped"},
		{errors.New("not in test"), "failed"},
	} {
		c := New(Options{Listen: listenTest, Prepare: func(context.Context, string) (*Resources, error) {
			return nil, tc.err
		}})
		c.EnableFor(context.Background(), "d", "old")
		waitFor(t, func() bool { return c.DeviceStatus("d")["phase"] != "preparing" })
		status := c.DeviceStatus("d")
		if status["phase"] != tc.phase || (tc.phase == "stopped") != (status["last_error"] == "") {
			t.Fatalf("prepare error %q: status = %v; want phase %s", tc.err, status, tc.phase)
		}
		_ = c.Disable(context.Background(), "d")
	}
}

// hideck#132 round 3: a run that failed but has not ended yet is not kept for a
// newer token; the newer token prepares once it ends.
func TestEnableForReplacesFailedRunNotYetEnded(t *testing.T) {
	started := make(chan any, 2)
	c := New(Options{Listen: listenTest, Prepare: func(ctx context.Context, _ string) (*Resources, error) {
		started <- EnableToken(ctx)
		return nil, errors.New("not in test")
	}})
	t.Cleanup(func() { _ = c.Disable(context.Background(), "d") })
	ctx, cancel := context.WithCancel(WithEnableToken(context.Background(), "old"))
	failed := &device{id: "d", identity: "d", ctx: ctx, cancel: cancel, done: make(chan struct{}), phase: "failed"}
	c.mu.Lock()
	c.devices["d"] = failed
	c.mu.Unlock()

	c.EnableFor(context.Background(), "d", "new")
	close(failed.done) // the failed run ends

	select {
	case got := <-started:
		if got != "new" {
			t.Fatalf("prepared for %v; want new", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the failed run was kept; the newer token never prepared")
	}
	// The cleanup's Disable waits for this preparation's failure cleanup.
	waitFor(t, func() bool { return c.DeviceStatus("d")["phase"] != "preparing" })
}
