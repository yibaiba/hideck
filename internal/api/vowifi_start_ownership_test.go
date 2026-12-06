package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/vowifihost"
)

func TestVoWiFiStartRejectsLateOldFailure(t *testing.T) {
	pool := device.NewPool(&config.Config{})
	s := &Server{pool: pool}
	entered, _ := pendingStartHost(t, pool)
	task, err := pool.StartVoWiFiAsync(context.Background(), "dev-1", "review_new_start")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.DisableVoWiFi("dev-1")
	waitAPISignal(t, entered, "new task")
	// An old instance can report a teardown failure after the replacement
	// task was registered. Its timestamp alone does not identify its owner.
	old := &voWiFiRuntimeDTO{
		DeviceID: "dev-1", Phase: "retrying", LastError: "old instance teardown failure",
		UpdatedAt: time.Now(),
	}
	mixed := s.attachVoWiFiStart(old, "dev-1")
	if mixed.TaskGeneration == task.Generation && mixed.LastError == old.LastError {
		t.Fatalf("old failure assigned to new task: generation=%d phase=%s error=%q", mixed.TaskGeneration, mixed.Phase, mixed.LastError)
	}
}

func TestVoWiFiTargetStaysOldUntilPreviousTaskExits(t *testing.T) {
	previous := voWiFiStartWaitBudget
	voWiFiStartWaitBudget = 100 * time.Millisecond
	defer func() { voWiFiStartWaitBudget = previous }()
	entered := make(chan struct{}, 2)
	observed := make(chan config.DeviceConfig, 1)
	release := make(chan struct{})
	var tc *vowifiPatchTest
	tc = newVoWiFiPatchTest(t, func(ctx context.Context, cmd vowifihost.LifecycleCommand) error {
		if cmd.Kind != vowifihost.LifecycleCommandEnable {
			return nil
		}
		entered <- struct{}{}
		<-ctx.Done()
		// Cancellation occurs after the PATCH config write, establishing
		// happens-before; this samples the still-running old task's config.
		observed <- tc.w.Config
		<-release
		return ctx.Err()
	})
	if rec := tc.patch(`{"enabled":true,"mode":"wifi"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("start status=%d body=%s", rec.Code, rec.Body.String())
	}
	waitAPISignal(t, entered, "old task")
	done := make(chan int, 1)
	go func() { done <- tc.patch(`{"enabled":true,"mode":"cellular","data_strategy":"always"}`).Code }()
	var cfg config.DeviceConfig
	select {
	case cfg = <-observed:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("old task was not canceled")
	}
	close(release)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("target change did not finish")
	}
	if cfg.PhoneMode != "wifi" || cfg.DataStrategy != "on_demand" {
		t.Fatalf("old task still owns resources but already observes replacement target %s/%s", cfg.PhoneMode, cfg.DataStrategy)
	}
}

func TestVoWiFiSnapshotDistinguishesRetriesAndPreservesOwnReadiness(t *testing.T) {
	pool := device.NewPool(&config.Config{})
	host := vowifihost.NewManager()
	setNestedPrivateField(t, pool, []string{"vowifiHost"}, host)
	firstRun := true
	entered := make(chan struct{}, 1)
	host.SetLifecycleRunForTest(func(ctx context.Context, cmd vowifihost.LifecycleCommand) error {
		if cmd.Kind != vowifihost.LifecycleCommandEnable {
			return nil
		}
		if firstRun {
			firstRun = false
			return nil
		}
		entered <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	first, err := pool.StartVoWiFiAsync(ctx, "dev-1", "first")
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.WaitVoWiFiStart(ctx, first); err != nil {
		t.Fatal(err)
	}
	second, err := pool.StartVoWiFiAsync(ctx, "dev-1", "retry")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.DisableVoWiFi("dev-1")
	waitAPISignal(t, entered, "second task")
	if first.Generation != second.Generation || first.SourceID == second.SourceID {
		t.Fatal("fixture must retry within one lifecycle using distinct state sources")
	}
	s := &Server{pool: pool}
	old := s.attachVoWiFiStart(&voWiFiRuntimeDTO{sourceID: first.SourceID, DeviceID: "dev-1", Phase: "error", LastError: "old failure", UpdatedAt: time.Now()}, "dev-1")
	if old.LastError != "" || old.Phase != "starting" {
		t.Fatalf("retry inherited previous attempt: %+v", old)
	}
	own := s.attachVoWiFiStart(&voWiFiRuntimeDTO{sourceID: second.SourceID, DeviceID: "dev-1", Phase: "ims_ready", IMSReady: true, UpdatedAt: time.Now()}, "dev-1")
	if !own.IMSReady || own.Phase != "ims_ready" || own.TaskGeneration != second.Generation {
		t.Fatalf("current source readiness was suppressed: %+v", own)
	}
}

func TestVoWiFiTargetRevertSupersedesPendingChange(t *testing.T) {
	previous := voWiFiStartWaitBudget
	voWiFiStartWaitBudget = 50 * time.Millisecond
	defer func() { voWiFiStartWaitBudget = previous }()
	release := make(chan struct{})
	defer close(release)
	tc := newVoWiFiPatchTest(t, func(ctx context.Context, cmd vowifihost.LifecycleCommand) error {
		if cmd.Kind == vowifihost.LifecycleCommandEnable {
			<-ctx.Done()
			<-release
		}
		return ctx.Err()
	})
	if rec := tc.patch(`{"enabled":true,"mode":"wifi"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("first status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := tc.patch(`{"enabled":true,"mode":"wifi","data_strategy":"always"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("change status=%d body=%s", rec.Code, rec.Body.String())
	}
	changedGeneration, _ := tc.pool.VoWiFiStartPending("test-phone")
	if rec := tc.patch(`{"enabled":true,"mode":"wifi","data_strategy":"on_demand"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("revert status=%d body=%s", rec.Code, rec.Body.String())
	}
	revertedGeneration, pending := tc.pool.VoWiFiStartPending("test-phone")
	if !pending || revertedGeneration == changedGeneration || tc.store.policy.DataStrategy != "on_demand" {
		t.Fatal("revert reused the pending always target instead of superseding it")
	}
}

func TestVoWiFiRepeatedOnDemandEnableDoesNotStopCallStart(t *testing.T) {
	previous := voWiFiStartWaitBudget
	voWiFiStartWaitBudget = 50 * time.Millisecond
	defer func() { voWiFiStartWaitBudget = previous }()
	entered, cancelled := make(chan struct{}, 1), make(chan struct{}, 1)
	tc := newVoWiFiPatchTest(t, func(ctx context.Context, cmd vowifihost.LifecycleCommand) error {
		if cmd.Kind != vowifihost.LifecycleCommandEnable {
			return nil
		}
		entered <- struct{}{}
		<-ctx.Done()
		cancelled <- struct{}{}
		return ctx.Err()
	})
	tc.pool.SetWorkerPhoneTarget("test-phone", "cellular", "on_demand")
	tc.pool.SetWorkerVoWiFiPolicy("test-phone", true)
	tc.store.policy.PhoneMode = "cellular"
	// A call has already accepted an IMS start; duplicate phone-enable must follow it.
	// Use a plain enable lifecycle command to keep the fixture independent of a bearer.
	go func() {
		_ = tc.host.SubmitLifecycle(context.Background(), vowifihost.LifecycleCommand{
			DeviceID: "test-phone", Kind: vowifihost.LifecycleCommandEnable,
			Generation: tc.host.CurrentOrInitLifecycleGeneration("test-phone"),
		})
	}()
	waitAPISignal(t, entered, "call start")
	defer tc.pool.DisableVoWiFi("test-phone")
	// BeginStart also represents the automatic/call runtime preparing outside the API registry.
	tc.host.BeginStart("test-phone")
	if rec := tc.patch(`{"enabled":true,"mode":"cellular","data_strategy":"on_demand"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("repeat status=%d body=%s", rec.Code, rec.Body.String())
	}
	select {
	case <-cancelled:
		t.Fatal("same-target phone enable canceled the call's startup")
	default:
	}
}
