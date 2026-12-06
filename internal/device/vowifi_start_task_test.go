package device

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/iniwex5/vowifi-go/runtimehost"
	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/config"
	mbimcore "github.com/yibaiba/hideck/internal/mbim"
	"github.com/yibaiba/hideck/internal/vowifihost"
)

// blockingVoWiFiStart makes enable commands run until canceled, like a start
// that never gets an ePDG or keeps failing authentication.
type blockingVoWiFiStart struct {
	runs      atomic.Int32
	entered   chan struct{}
	cancelled chan struct{}
	kinds     chan vowifihost.LifecycleCommand
}

func installBlockingVoWiFiStart(p *Pool) *blockingVoWiFiStart {
	b := &blockingVoWiFiStart{
		entered:   make(chan struct{}, 8),
		cancelled: make(chan struct{}, 8),
		kinds:     make(chan vowifihost.LifecycleCommand, 8),
	}
	p.voWiFiHost().LifecycleControllerForTest().TestRun = func(ctx context.Context, cmd vowifihost.LifecycleCommand) error {
		b.kinds <- cmd
		if cmd.Kind != vowifihost.LifecycleCommandEnable && cmd.Kind != vowifihost.LifecycleCommandRestart {
			return nil
		}
		b.runs.Add(1)
		b.entered <- struct{}{}
		<-ctx.Done()
		b.cancelled <- struct{}{}
		return ctx.Err()
	}
	return b
}

func waitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func startVoWiFiUnderMutation(t *testing.T, p *Pool) *VoWiFiStartTask {
	t.Helper()
	release := p.AcquireManagedDeviceMutation("dev-1")
	task, err := p.StartVoWiFiAsync(context.Background(), "dev-1", "test")
	release()
	if err != nil || task == nil {
		t.Fatalf("StartVoWiFiAsync = %v, %v", task, err)
	}
	return task
}

// #119 point 1 "在锁内登记启动任务、归属和取消入口后就释放锁，连接就绪的等待放在锁外"
// and point 5 "避免 HTTP 请求结束就误取消已接受的后台启动": the start returns
// before the runtime is ready, the caller's wait ends as pending without
// canceling it, and the start command's return completes a later wait.
func TestStartVoWiFiAsyncRunsPastCallerWaitUntilStarted(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	b := installBlockingVoWiFiStart(p)
	tunnelUp := make(chan struct{})
	p.voWiFiHost().LifecycleControllerForTest().TestRun = func(ctx context.Context, cmd vowifihost.LifecycleCommand) error {
		b.entered <- struct{}{}
		select {
		case <-tunnelUp:
			return nil
		case <-ctx.Done():
			b.cancelled <- struct{}{}
			return ctx.Err()
		}
	}

	task := startVoWiFiUnderMutation(t, p)
	waitSignal(t, b.entered, "enable run")
	if generation, pending := p.VoWiFiStartPending("dev-1"); !pending || generation != task.Generation {
		t.Fatalf("VoWiFiStartPending = %d, %v; want %d, true", generation, pending, task.Generation)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	err := p.WaitVoWiFiStart(ctx, task)
	cancel()
	if !errors.Is(err, ErrVoWiFiStartPending) {
		t.Fatalf("WaitVoWiFiStart = %v, want ErrVoWiFiStartPending", err)
	}
	select {
	case <-b.cancelled:
		t.Fatal("ending the caller's wait canceled the background start")
	case <-time.After(50 * time.Millisecond):
	}

	close(tunnelUp)
	ctx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := p.WaitVoWiFiStart(ctx, task); err != nil {
		t.Fatalf("WaitVoWiFiStart after the start returned = %v", err)
	}
}

// #119 point 1 "重复开启同一个目标时复用正在进行的任务".
func TestStartVoWiFiAsyncReusesRunningStart(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	b := installBlockingVoWiFiStart(p)

	first := startVoWiFiUnderMutation(t, p)
	waitSignal(t, b.entered, "enable run")
	second := startVoWiFiUnderMutation(t, p)
	if second != first {
		t.Fatalf("second start = %+v, want the running task %+v", second, first)
	}
	time.Sleep(50 * time.Millisecond)
	if runs := b.runs.Load(); runs != 1 {
		t.Fatalf("enable runs = %d, want 1", runs)
	}
}

// PR 2 coverage "持续启动失败时的关闭、重连、切卡、重启、删除": each entry point
// takes over a start that never becomes ready, cancels it and returns, and the
// waiting caller learns that its start was superseded.
func TestVoWiFiEntryPointsTakeOverPendingStart(t *testing.T) {
	for name, takeOver := range map[string]func(p *Pool) error{
		"disable": func(p *Pool) error { return p.DisableVoWiFi("dev-1") },
		"reconnect": func(p *Pool) error {
			p.RestartVoWiFiAsync("dev-1", "test_reconnect", false)
			return nil
		},
		"switch": func(p *Pool) error { return p.voWiFiHost().SwitchBegin(context.Background(), "dev-1") },
		"reboot": func(p *Pool) error {
			_, err := p.StopVoWiFiBeforeReboot(context.Background(), "dev-1")
			return err
		},
		"delete": func(p *Pool) error {
			return p.voWiFiHost().Disable(context.Background(), "dev-1", "remove_worker", false)
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := NewPool(&config.Config{})
			defer p.cancel()
			b := installBlockingVoWiFiStart(p)
			task := startVoWiFiUnderMutation(t, p)
			waitSignal(t, b.entered, "enable run")

			// The API lock is free while the start runs.
			release := p.AcquireManagedDeviceMutation("dev-1")
			result := make(chan error, 1)
			go func() { result <- takeOver(p) }()
			select {
			case err := <-result:
				if err != nil {
					t.Fatalf("%s = %v", name, err)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("%s did not return while a start was pending", name)
			}
			release()
			waitSignal(t, b.cancelled, "pending start cancellation")

			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := p.WaitVoWiFiStart(ctx, task); !errors.Is(err, ErrVoWiFiStartSuperseded) {
				t.Fatalf("WaitVoWiFiStart after %s = %v, want ErrVoWiFiStartSuperseded", name, err)
			}
		})
	}
}

// A reconnect replaces the pending start with a restart under a newer
// generation; a second reconnect reuses it.
func TestRestartVoWiFiAsyncReplacesPendingStart(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	b := installBlockingVoWiFiStart(p)
	start := startVoWiFiUnderMutation(t, p)
	waitSignal(t, b.entered, "enable run")

	restart := p.RestartVoWiFiAsync("dev-1", "test_reconnect", false)
	waitSignal(t, b.cancelled, "pending start cancellation")
	waitSignal(t, b.entered, "restart run")
	if restart.Generation <= start.Generation || !restart.Restart {
		t.Fatalf("restart task = %+v, start = %+v", restart, start)
	}
	if again := p.RestartVoWiFiAsync("dev-1", "test_reconnect", false); again != restart {
		t.Fatalf("second reconnect = %+v, want the running restart %+v", again, restart)
	}
}

// A start that fails reports its error to the waiting caller.
func TestWaitVoWiFiStartReturnsStartFailure(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	startErr := errors.New("IKE_AUTH failed: AUTHENTICATION_FAILED")
	p.voWiFiHost().LifecycleControllerForTest().TestRun = func(context.Context, vowifihost.LifecycleCommand) error {
		return startErr
	}
	task := startVoWiFiUnderMutation(t, p)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := p.WaitVoWiFiStart(ctx, task)
	if !errors.Is(err, startErr) {
		t.Fatalf("WaitVoWiFiStart = %v, want %v", err, startErr)
	}
	if _, pending := p.VoWiFiStartPending("dev-1"); pending {
		t.Fatal("a finished start is still reported as pending")
	}
}

// #119 point 5 "pending、超时或取消都不能当作可拨号": the call path returns an
// error when its context ends before IMS registration, without canceling the
// background start.
func TestStartSoftwareIMSForCallFailsWhenCallerGivesUp(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	b := installBlockingVoWiFiStart(p)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- p.startSoftwareIMSForCall(ctx, "dev-1", "cellular_call") }()
	waitSignal(t, b.entered, "enable run")
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, ErrVoWiFiStartPending) {
			t.Fatalf("startSoftwareIMSForCall = %v, want ErrVoWiFiStartPending", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("startSoftwareIMSForCall ignored the caller's cancellation")
	}
	select {
	case <-b.cancelled:
		t.Fatal("the caller's cancellation canceled the background start")
	case <-time.After(50 * time.Millisecond):
	}
}

// #119 point 5 "只有真正就绪才继续执行": a call does not continue when the start
// command returned (tunnel up) but IMS has not registered.
func TestStartSoftwareIMSForCallWaitsForIMSAfterStart(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	p.voWiFiHost().LifecycleControllerForTest().TestRun = func(context.Context, vowifihost.LifecycleCommand) error { return nil }
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := p.startSoftwareIMSForCall(ctx, "dev-1", "cellular_call"); err == nil {
		t.Fatal("startSoftwareIMSForCall succeeded without IMS registration")
	}
	p.voWiFiHost().LifecycleControllerForTest().TestRun = func(context.Context, vowifihost.LifecycleCommand) error {
		p.voWiFiHost().RecordStartupState("dev-1", runtimehost.State{Phase: "ims_ready", IMSReady: true})
		return nil
	}
	if err := p.startSoftwareIMSForCall(context.Background(), "dev-1", "cellular_call"); err != nil {
		t.Fatalf("startSoftwareIMSForCall with IMS registered = %v", err)
	}
}

// #119 point 1 "请求改变了目标时，要走明确的生命周期转换": a reconnect for a changed
// target does not reuse the running reconnect.
func TestRestartVoWiFiAsyncWithChangedTargetStartsOver(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	b := installBlockingVoWiFiStart(p)
	first := p.RestartVoWiFiAsync("dev-1", "test_reconnect", false)
	waitSignal(t, b.entered, "first restart run")
	second := p.RestartVoWiFiAsync("dev-1", "phone_mode_change", true)
	if second == first || second.Generation <= first.Generation {
		t.Fatalf("changed-target restart = %+v, first = %+v", second, first)
	}
	waitSignal(t, b.cancelled, "first restart cancellation")
	waitSignal(t, b.entered, "second restart run")
}

// A running runtime is not started again and keeps its generation: the enable
// is deduplicated by the controller in its slot, as main's EnableVoWiFi is.
func TestStartVoWiFiAsyncLeavesRunningRuntime(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	b := installBlockingVoWiFiStart(p)
	p.voWiFiHost().RuntimeStore().SetInstance("dev-1", &runtimehost.Instance{})
	// A runtime that runs was started under some generation.
	generation := p.voWiFiHost().NextLifecycleGeneration("dev-1")
	task, err := p.StartVoWiFiAsync(context.Background(), "dev-1", "test")
	if err != nil {
		t.Fatalf("StartVoWiFiAsync on a running runtime = %v", err)
	}
	if err := p.WaitVoWiFiStart(context.Background(), task); err != nil {
		t.Fatalf("WaitVoWiFiStart on a running runtime = %v", err)
	}
	if got := p.voWiFiHost().CurrentLifecycleGeneration("dev-1"); got != generation {
		t.Fatalf("generation = %d, want %d", got, generation)
	}
	if runs := b.runs.Load(); runs != 0 {
		t.Fatalf("enable runs = %d, want 0", runs)
	}
}

// An enable that finds a start the pool launched itself queues behind it and,
// when that start fails, makes its own attempt, as main's EnableVoWiFi does.
func TestStartVoWiFiAsyncQueuesBehindPoolStart(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	host := p.voWiFiHost()
	poolStart := make(chan struct{})
	release := make(chan struct{})
	enables := make(chan struct{}, 1)
	host.LifecycleControllerForTest().TestRun = func(_ context.Context, cmd vowifihost.LifecycleCommand) error {
		if cmd.Kind == vowifihost.LifecycleCommandRecover {
			close(poolStart)
			<-release
			return errors.New("IKE_AUTH failed")
		}
		enables <- struct{}{}
		return nil
	}
	go func() {
		_ = host.Recover(context.Background(), vowifihost.LifecycleRecoverRequest{DeviceID: "dev-1", Reason: "desired_recover"})
	}()
	waitSignal(t, poolStart, "pool start")
	task := startVoWiFiUnderMutation(t, p)
	select {
	case <-enables:
		t.Fatal("the enable ran while the pool start still owned the device")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	waitSignal(t, enables, "own enable after the pool start failed")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := p.WaitVoWiFiStart(ctx, task); err != nil {
		t.Fatalf("WaitVoWiFiStart = %v", err)
	}
}

// #119 point 3 "通过现有状态查询/SSE 获取真实结果": a start that fails after the
// request answered leaves its reason in the runtime state.
func TestFailedVoWiFiStartLeavesItsReasonInRuntimeState(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	host := p.voWiFiHost()
	host.LifecycleControllerForTest().TestRun = func(context.Context, vowifihost.LifecycleCommand) error {
		// As enableRuntime does when PrepareStart fails.
		err := errors.New("PrepareStart: SIM not ready")
		host.FailStart("dev-1", host.BeginStart("dev-1").Epoch, runtimehost.State{}, err)
		return err
	}
	task := startVoWiFiUnderMutation(t, p)
	_ = p.WaitVoWiFiStart(context.Background(), task)
	state, ok := p.GetVoWiFiRuntimeState("dev-1")
	if !ok || state.LastError != "PrepareStart: SIM not ready" {
		t.Fatalf("runtime state = %+v, %v; want the start failure", state, ok)
	}
}

// #119 point 5 "pending、超时或取消都不能当作可拨号": a running runtime whose IMS has
// not registered does not let a call through, and a canceled wait is not ready.
func TestCallWaitsForIMSOnRunningRuntime(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	installBlockingVoWiFiStart(p)
	p.voWiFiHost().RuntimeStore().SetInstance("dev-1", &runtimehost.Instance{})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := p.startSoftwareIMSForCall(ctx, "dev-1", "cellular_call"); err == nil {
		t.Fatal("call continued on a runtime without IMS registration")
	}

	p.voWiFiHost().RuntimeStore().DeleteInstance("dev-1", nil)
	p.voWiFiHost().RecordStartupState("dev-1", runtimehost.State{Phase: "ims_ready", IMSReady: true})
	canceled, stop := context.WithCancel(context.Background())
	stop()
	if err := p.WaitVoWiFiIMSReady(canceled, "dev-1"); err == nil {
		t.Fatal("a canceled wait reported IMS ready")
	}
}

// A start in progress owns the radio and data path like a running runtime,
// and a retired one keeps owning them until its command returns.
func TestVoWiFiInUseCoversPendingStart(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	entered := make(chan struct{}, 1)
	cancelled := make(chan struct{}, 1)
	release := make(chan struct{})
	p.voWiFiHost().LifecycleControllerForTest().TestRun = func(ctx context.Context, cmd vowifihost.LifecycleCommand) error {
		entered <- struct{}{}
		<-ctx.Done()
		cancelled <- struct{}{}
		<-release
		return ctx.Err()
	}
	if p.VoWiFiInUse("dev-1") {
		t.Fatal("idle device reported in use")
	}
	task := startVoWiFiUnderMutation(t, p)
	waitSignal(t, entered, "enable run")
	if !p.VoWiFiInUse("dev-1") {
		t.Fatal("a pending start is not reported in use")
	}
	p.voWiFiHost().InvalidateRuntime("dev-1", "test")
	waitSignal(t, cancelled, "retired start cancellation")
	if !p.VoWiFiInUse("dev-1") {
		t.Fatal("a retired start that has not returned is not reported in use")
	}
	close(release)
	waitSignal(t, task.done, "retired start return")
	if p.VoWiFiInUse("dev-1") {
		t.Fatal("device still reported in use after the retired start returned")
	}
}

// "后台按现有规则重试": a start keeps the current generation, so a desired
// recover queued with it still reports its result (runDesiredRecover skips
// OnResult, which clears inFlight, when the generation moved).
func TestStartVoWiFiAsyncKeepsCurrentGeneration(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	installBlockingVoWiFiStart(p)
	current := p.voWiFiHost().NextLifecycleGeneration("dev-1")
	task := startVoWiFiUnderMutation(t, p)
	if task.Generation != current || p.voWiFiHost().CurrentLifecycleGeneration("dev-1") != current {
		t.Fatalf("task generation = %d, current = %d; want both %d",
			task.Generation, p.voWiFiHost().CurrentLifecycleGeneration("dev-1"), current)
	}
}

// Service shutdown waits for every launched start command, including one a
// reconnect replaced, and reports one that does not return within its bound.
func TestShutdownWaitsForReplacedBackgroundStart(t *testing.T) {
	previous := voWiFiStopWaitTimeout
	voWiFiStopWaitTimeout = 100 * time.Millisecond
	defer func() { voWiFiStopWaitTimeout = previous }()
	p := NewPool(&config.Config{})
	defer p.cancel()
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	p.voWiFiHost().LifecycleControllerForTest().TestRun = func(ctx context.Context, cmd vowifihost.LifecycleCommand) error {
		entered <- struct{}{}
		<-ctx.Done()
		<-release // the runner still releases the modem
		return ctx.Err()
	}
	startVoWiFiUnderMutation(t, p)
	waitSignal(t, entered, "enable run")
	p.RestartVoWiFiAsync("dev-1", "test_reconnect", false) // replaces the enable in the registry
	p.cancel()
	if err := p.waitVoWiFiStartsExited(context.Background()); err == nil {
		t.Fatal("shutdown reported success while the replaced start had not exited")
	}
	close(release)
	voWiFiStopWaitTimeout = 2 * time.Second
	if err := p.waitVoWiFiStartsExited(context.Background()); err != nil {
		t.Fatalf("waitVoWiFiStartsExited after the starts exited = %v", err)
	}
}

// A start that failed on its own keeps its error for a waiter that reads it
// after a later operation took the device over.
func TestFinishedStartFailureIsNotReportedAsSuperseded(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	startErr := errors.New("IKE_AUTH failed")
	p.voWiFiHost().LifecycleControllerForTest().TestRun = func(context.Context, vowifihost.LifecycleCommand) error {
		return startErr
	}
	task := startVoWiFiUnderMutation(t, p)
	waitSignal(t, task.done, "start failure")
	p.voWiFiHost().InvalidateRuntime("dev-1", "test_disable")
	if err := p.WaitVoWiFiStart(context.Background(), task); !errors.Is(err, startErr) {
		t.Fatalf("WaitVoWiFiStart = %v, want the start's own error", err)
	}
}

// A new start does not hand voice over or connect data while a retired
// command still holds the modem; once it has returned, the start goes ahead.
func TestStartVoWiFiAsyncWaitsOutRetiredCommand(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	p.voWiFiHost().LifecycleControllerForTest().TestRun = func(ctx context.Context, cmd vowifihost.LifecycleCommand) error {
		entered <- struct{}{}
		<-ctx.Done()
		<-release
		return ctx.Err()
	}
	old := startVoWiFiUnderMutation(t, p)
	waitSignal(t, entered, "enable run")
	p.voWiFiHost().InvalidateRuntime("dev-1", "test_change")
	if _, err := p.StartVoWiFiAsync(context.Background(), "dev-1", "retry"); !errors.Is(err, ErrVoWiFiOldTaskExiting) {
		t.Fatalf("StartVoWiFiAsync while the retired command runs = %v, want ErrVoWiFiOldTaskExiting", err)
	}
	close(release)
	waitSignal(t, old.done, "retired command return")
	if task, err := p.StartVoWiFiAsync(context.Background(), "dev-1", "retry"); err != nil || task == nil {
		t.Fatalf("StartVoWiFiAsync after the retired command returned = %v, %v", task, err)
	}
}

// A first enable and a desired recover can both find generation 0. They must
// end up on the same generation, or the recover's result is dropped and its
// inFlight mark is never cleared.
func TestConcurrentFirstStartsShareGeneration(t *testing.T) {
	host := vowifihost.NewManager()
	got := make([]uint64, 16)
	var wg sync.WaitGroup
	for i := range got {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			got[i] = host.CurrentOrInitLifecycleGeneration("dev-1")
		}(i)
	}
	wg.Wait()
	for i, generation := range got {
		if generation != 1 {
			t.Fatalf("start %d got generation %d, want 1 for every first start", i, generation)
		}
	}
}

// #119 point 5 "pending、超时或取消都不能当作可拨号": a call whose context is
// already canceled fails and starts nothing.
func TestStartSoftwareIMSForCallWithCanceledContextStartsNothing(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	b := installBlockingVoWiFiStart(p)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.startSoftwareIMSForCall(ctx, "dev-1", "cellular_call"); !errors.Is(err, context.Canceled) {
		t.Fatalf("startSoftwareIMSForCall = %v, want context.Canceled", err)
	}
	if _, pending := p.VoWiFiStartPending("dev-1"); pending {
		t.Fatal("a canceled call registered a start")
	}
	select {
	case <-b.entered:
		t.Fatal("a canceled call ran a start")
	case <-time.After(50 * time.Millisecond):
	}
}

// pausedCellularPreparation installs a cellular "always" worker whose data
// connect blocks until release is closed, as the maintainer's 12-02 check did
// with fakeController.connectHook.
func pausedCellularPreparation(t *testing.T, p *Pool) (connecting <-chan struct{}, release chan struct{}) {
	t.Helper()
	entered := make(chan struct{}, 1)
	release = make(chan struct{})
	fc := &fakeController{connectHook: func() {
		entered <- struct{}{}
		<-release
	}}
	p.workers["dev-1"] = &Worker{ID: "dev-1", netOverride: fc,
		Config: config.DeviceConfig{ID: "dev-1", PhoneMode: "cellular", DataStrategy: "always"}}
	return entered, release
}

// Hardware preparation starts after task acceptance. A canceled caller stops
// waiting, while a device takeover cancels and drains the accepted task.
func TestAcceptedVoWiFiPreparationOutlivesCallerWait(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	installBlockingVoWiFiStart(p)
	connecting, release := pausedCellularPreparation(t, p)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- p.startSoftwareIMSForCall(ctx, "dev-1", "cellular_call") }()
	waitSignal(t, connecting, "cellular data connect")
	if _, pending := p.VoWiFiStartPending("dev-1"); !pending {
		t.Fatal("preparation has no registered owner")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("caller result = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("caller cancellation did not end the wait")
	}
	disablePausedVoWiFiPreparation(t, p, release)
}

func TestStartVoWiFiAsyncDisabledDuringPreparationIsSuperseded(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	runs := installBlockingVoWiFiStart(p)
	connecting, release := pausedCellularPreparation(t, p)
	task, err := p.StartVoWiFiAsync(context.Background(), "dev-1", "test")
	if err != nil || task == nil {
		t.Fatalf("accept start = %v, %v", task, err)
	}
	waitSignal(t, connecting, "cellular data connect")
	disablePausedVoWiFiPreparation(t, p, release)
	waitSignal(t, task.done, "retired preparation exit")
	if err := p.voWiFiStartResult(task); !errors.Is(err, ErrVoWiFiStartSuperseded) {
		t.Fatalf("retired result = %v", err)
	}
	if task.Generation == p.voWiFiHost().CurrentLifecycleGeneration("dev-1") {
		t.Fatal("old task adopted the disable generation")
	}
	select {
	case <-runs.entered:
		t.Fatal("retired preparation ran a new start")
	default:
	}
}

// The controller's generation advances immediately; its resource slot remains
// held until the context-less data controller actually returns.
func disablePausedVoWiFiPreparation(t *testing.T, p *Pool, release chan struct{}) {
	t.Helper()
	generation := p.voWiFiHost().CurrentLifecycleGeneration("dev-1")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- p.voWiFiHost().Disable(ctx, "dev-1", "test_disable", false) }()
	if err := waitForCondition(ctx, 10*time.Millisecond, func() bool { return p.voWiFiHost().CurrentLifecycleGeneration("dev-1") != generation }); err != nil {
		close(release)
		t.Fatal(err)
	}
	select {
	case err := <-done:
		close(release)
		t.Fatalf("disable returned before preparation released resources: %v", err)
	default:
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

// Maintainer 12-02 decision 2 "旧任务确实未交还资源或停止超时时可以明确报冲突": a
// restart for a changed target whose old start does not exit in time reports
// ErrVoWiFiOldTaskExiting, not a plain failure.
func TestRestartVoWiFiAsyncReportsOldTaskThatDoesNotExit(t *testing.T) {
	previous := voWiFiStopWaitTimeout
	voWiFiStopWaitTimeout = 100 * time.Millisecond
	defer func() { voWiFiStopWaitTimeout = previous }()
	p := NewPool(&config.Config{})
	defer p.cancel()
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	defer close(release)
	p.voWiFiHost().LifecycleControllerForTest().TestRun = func(ctx context.Context, cmd vowifihost.LifecycleCommand) error {
		entered <- struct{}{}
		<-release // ignores the cancel, like a runner that does not exit
		return ctx.Err()
	}
	startVoWiFiUnderMutation(t, p)
	waitSignal(t, entered, "enable run")
	task := p.RestartVoWiFiAsync("dev-1", "phone_mode_change", true)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := p.WaitVoWiFiStart(ctx, task); !errors.Is(err, ErrVoWiFiOldTaskExiting) {
		t.Fatalf("WaitVoWiFiStart = %v, want ErrVoWiFiOldTaskExiting", err)
	}
}

// Maintainer 12-02 problem 1 "关闭后旧请求不能重新拉起" on the dial entry: a
// disable while the call connects cellular data retires the call, which then
// starts no software IMS.
func TestPrepareCellularCallDisabledDuringDataConnectStartsNothing(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	b := installBlockingVoWiFiStart(p)
	connecting, release := pausedCellularPreparation(t, p)
	result := make(chan error, 1)
	go func() { result <- p.PrepareCellularCall(context.Background(), "dev-1") }()
	waitSignal(t, connecting, "cellular data connect")
	disablePausedVoWiFiPreparation(t, p, release)
	select {
	case err := <-result:
		if !errors.Is(err, ErrVoWiFiStartSuperseded) {
			t.Fatalf("PrepareCellularCall = %v, want ErrVoWiFiStartSuperseded", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("PrepareCellularCall did not return")
	}
	if _, pending := p.VoWiFiStartPending("dev-1"); pending {
		t.Fatal("the retired call registered a start")
	}
	select {
	case <-b.entered:
		t.Fatal("the retired call ran a start")
	case <-time.After(50 * time.Millisecond):
	}
}

// Maintainer 12-02 problem 2: a background start's PrepareStart and the API's
// policy writes run at once (他的复现："并发调用 p.PrepareStart(...) 与
// p.SetWorkerNetworkPolicy(...)，go test -race 实际报告"). Under -race this
// reports nothing once the start reads a snapshot under the config lock.
func TestPrepareStartReadsConfigUnderTheConfigLock(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	p.workers["dev-1"] = &Worker{ID: "dev-1", Config: config.DeviceConfig{ID: "dev-1", PhoneMode: "wifi", VoWiFiEnabled: true}}
	done := make(chan struct{})
	writes := make(chan struct{})
	go func() {
		defer close(writes)
		for i := 0; ; i++ {
			select {
			case <-done:
				return
			default:
			}
			p.SetWorkerNetworkPolicy("dev-1", i%2 == 0, "", "")
			p.SetWorkerPhoneTarget("dev-1", "wifi", "on_demand")
			// A failing background start's recovery reads the flag PrepareStart sets.
			p.restoreNetworkAfterVoWiFiStartupFailure("race", "dev-1", p.GetWorker("dev-1"))
		}
	}()
	for i := 0; i < 200; i++ {
		_, _ = p.PrepareStart(context.Background(), "dev-1", "race", "")
		_ = p.PrepareCellularCall(context.Background(), "dev-1") // the dial entry reads the mode too
	}
	close(done)
	<-writes
}

// radioRestoreBackend runs a hook while the teardown turns the radio back on.
type radioRestoreBackend struct {
	*workerStatusBackendStub
	onSetMode func()
}

func (b radioRestoreBackend) SetOperatingMode(ctx context.Context, mode backend.OperatingMode) error {
	if b.onSetMode != nil {
		b.onSetMode()
	}
	return b.workerStatusBackendStub.SetOperatingMode(ctx, mode)
}

// A policy writer cannot commit while an earlier radio effect owns the
// device. Once it commits, the later data-cleanup stage observes always.
func TestRestoreRadioAfterVoWiFiSerializesPolicyAndEffects(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	saved := make(chan struct{})
	attempted := make(chan struct{})
	net := &policyChangeController{fakeController: &fakeController{connected: true}}
	w := &Worker{ID: "dev-1", netOverride: net,
		Config: config.DeviceConfig{ID: "dev-1", PhoneMode: "cellular", DataStrategy: "on_demand"}}
	w.state.Identity.ICCID = "8963000000000000001"
	w.state.Identity.IMSI = "515660000000001"
	w.Backend = radioRestoreBackend{
		workerStatusBackendStub: &workerStatusBackendStub{mode: backend.BackendQMI, opMode: backend.ModeRFOff},
		onSetMode: func() {
			go func() {
				close(attempted)
				p.SetWorkerPhoneTarget(w.ID, "cellular", "always")
				close(saved)
			}()
			<-attempted
			const policyWriteProbe = 50 * time.Millisecond
			select {
			case <-saved:
				t.Error("new policy committed before the old radio effect completed")
			case <-time.After(policyWriteProbe):
			}
		},
	}
	p.workers[w.ID] = w
	net.onConnected = func() { waitSignal(t, saved, "new policy commit") }
	if err := p.RestoreRadioAfterVoWiFi(w.ID); err != nil {
		t.Fatal(err)
	}
	if !net.connected {
		t.Fatal("old teardown disconnected new always policy")
	}
}

// Maintainer 12-02 issue 2: a background start connects data through
// StartNetwork, which hands the network config to the controller and to the
// registration step; both read it under the config lock while API requests
// change the policy.
func TestStartNetworkReadsConfigUnderTheConfigLock(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	events := []string{}
	w := &Worker{ID: "dev-1", Pool: p, netOverride: &fakeController{},
		Backend:  &startNetworkMBIMBackendStub{events: &events, serving: &backend.ServingSystem{RegStatus: 1, PSAttached: true}},
		MBIMCore: &mbimcore.Manager{},
		Config:   config.DeviceConfig{ID: "dev-1", DeviceBackend: backend.BackendMBIM, PhoneMode: "cellular", NetworkEnabled: true}}
	w.state.Identity.ICCID = "8963000000000000001"
	w.state.Identity.IMSI = "515660000000001"
	p.workers[w.ID] = w
	done := make(chan struct{})
	started := make(chan struct{})
	writes := make(chan struct{})
	go func() {
		defer close(writes)
		for i := 0; ; i++ {
			p.SetWorkerNetworkPolicy("dev-1", true, []string{"v4", "v6"}[i%2], "")
			if i == 0 {
				close(started) // the reads below overlap the writes even on one CPU
			}
			select {
			case <-done:
				return
			default:
			}
		}
	}()
	defer func() { close(done); <-writes }()
	<-started
	for i := 0; i < 50; i++ {
		runtime.Gosched() // let the writer run between reads on one CPU too
		if err := w.StartNetwork(); err != nil {
			t.Fatalf("StartNetwork() = %v", err)
		}
	}
}
