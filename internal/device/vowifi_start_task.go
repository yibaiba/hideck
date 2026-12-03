package device

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/yibaiba/hideck/internal/vowifihost"
	"github.com/yibaiba/hideck/pkg/logger"
)

// ErrVoWiFiStartSuperseded reports that a later lifecycle operation (disable,
// reconnect, switch, restart, delete) took the device over before the start
// command returned.
var ErrVoWiFiStartSuperseded = errors.New("VoWiFi 启动已被后续操作取代")

// ErrVoWiFiOldTaskExiting reports that an earlier VoWiFi command or runtime
// of the device has been stopped but has not exited yet; the modem is not
// handed to a new start before it has.
var ErrVoWiFiOldTaskExiting = errors.New("旧 VoWiFi 任务尚未退出")

// ErrVoWiFiStartPending reports that the caller's wait ended before the start
// command returned; the start keeps running with the pool lifecycle.
var ErrVoWiFiStartPending = errors.New("VoWiFi 仍在连接")

// VoWiFiStartTask is a start or reconnect registered for a device.
// Generation is the lifecycle generation the command runs with; any later
// Invalidate or NextLifecycleGeneration retires it.
type VoWiFiStartTask struct {
	DeviceID   string
	Generation uint64
	Restart    bool
	cmd        vowifihost.LifecycleCommand
	// registeredAt orders the task against runtime states (State.UpdatedAt):
	// an earlier state belongs to what ran before it.
	registeredAt time.Time
	// done closes when the lifecycle command returns.
	done chan struct{}
	err  error
}

// StartVoWiFiAsync is EnableVoWiFi for callers that must not wait for the
// connection: the checks and the registration run now, the lifecycle command
// runs with the pool context, and the caller waits with WaitVoWiFiStart. A nil
// task means nothing runs in the background (native VoLTE, cellular idle).
// ctx is the caller's: canceling it before the registration starts nothing.
func (p *Pool) StartVoWiFiAsync(ctx context.Context, deviceID, reason string) (*VoWiFiStartTask, error) {
	deviceID = strings.TrimSpace(deviceID)
	if ctx == nil {
		ctx = p.ctx
	}
	host := p.voWiFiHost()
	p.voWiFiStartMu.Lock()
	task := p.runningVoWiFiStartLocked(deviceID, false)
	retiredLive := task == nil && p.liveVoWiFiCommandLocked(deviceID)
	p.voWiFiStartMu.Unlock()
	if task != nil {
		logger.Info("VoWiFi 开启复用进行中的启动", "device", deviceID, "generation", task.Generation, "reason", reason)
		return task, nil
	}
	// The preparation below hands voice over and may connect data: not while
	// a retired command or a stopped runtime still holds the modem.
	if stopped := stoppedRuntime(host, deviceID); retiredLive || stopped {
		logger.Warn("VoWiFi 开启被拒：旧任务尚未退出", "device", deviceID, "reason", reason,
			"retired_command_live", retiredLive, "stopped_runtime", stopped)
		return nil, fmt.Errorf("%w: 设备 %s", ErrVoWiFiOldTaskExiting, deviceID)
	}
	// The start belongs to the lifecycle generation, Worker and SIM it began
	// with: a disable, reconnect or switch during the preparation retires it.
	// Keep the current generation, as captureVoWiFiReadyStart does: a desired
	// recover already queued with it must still report its result (OnResult
	// clears inFlight), and any later takeover advances it anyway.
	generation, owned := p.voWiFiStartOwner(ctx, deviceID)
	// As in main, cellular "always" data comes up here, before the command:
	// the command's own EnsureCellularData then finds it connected.
	submit, err := p.prepareVoWiFiEnable(ctx, deviceID, owned)
	if err != nil || !submit {
		return nil, err
	}

	p.voWiFiStartMu.Lock()
	if err := owned(); err != nil {
		p.voWiFiStartMu.Unlock()
		logger.Info("VoWiFi 开启在准备期间被取消或取代，不登记", "device", deviceID, "generation", generation, "reason", reason, "err", err)
		return nil, err
	}
	if task := p.runningVoWiFiStartLocked(deviceID, false); task != nil {
		p.voWiFiStartMu.Unlock()
		logger.Info("VoWiFi 开启复用进行中的启动", "device", deviceID, "generation", task.Generation, "reason", reason)
		return task, nil
	}
	// A running runtime or a start the pool launched itself is not
	// short-cut: the enable queues behind it and the controller deduplicates
	// in its slot, as main's EnableVoWiFi does.
	task = p.registerVoWiFiStartLocked(vowifihost.LifecycleCommand{
		DeviceID:   deviceID,
		Kind:       vowifihost.LifecycleCommandEnable,
		Reason:     reason,
		Generation: generation,
	})
	p.voWiFiStartMu.Unlock()
	// A new start must not show the previous attempt's failure: cleared once
	// it is registered, outside the pool-wide registry lock (it waits for this
	// device's state lock).
	host.ClearIdleStartupState(deviceID)
	p.launchVoWiFiStart(task, reason)
	return task, nil
}

// RestartVoWiFiAsync is RestartVoWiFi without waiting for the connection: the
// running command is canceled now, the restart waits for it to exit in the
// background. A running reconnect is reused unless the request changed the
// target (phone mode, data strategy).
func (p *Pool) RestartVoWiFiAsync(deviceID, reason string, targetChanged bool) *VoWiFiStartTask {
	deviceID = strings.TrimSpace(deviceID)
	host := p.voWiFiHost()
	if !targetChanged {
		p.voWiFiStartMu.Lock()
		task := p.runningVoWiFiStartLocked(deviceID, true)
		p.voWiFiStartMu.Unlock()
		if task != nil {
			logger.Info("VoWiFi 重连复用进行中的重连", "device", deviceID, "generation", task.Generation, "reason", reason)
			return task
		}
	}
	// Outside the pool-wide registry lock: it waits for this device's state
	// lock. A concurrent restart registered later simply supersedes this one.
	host.InvalidateRuntime(deviceID, reason)
	p.voWiFiStartMu.Lock()
	task := p.registerVoWiFiStartLocked(vowifihost.LifecycleCommand{
		DeviceID:     deviceID,
		Kind:         vowifihost.LifecycleCommandRestart,
		Reason:       reason,
		Generation:   host.NextLifecycleGeneration(deviceID),
		QueueTimeout: voWiFiStopWaitTimeout,
	})
	p.voWiFiStartMu.Unlock()
	p.launchVoWiFiStart(task, reason)
	return task
}

// VoWiFiStartInFlight reports a start or reconnect this service launched that
// has not returned while no runtime runs, or a stopped runtime still exiting.
// A start the pool launched itself (auto start, recover) is not counted: main
// let other requests proceed while it ran. A command queued behind a running
// runtime is not counted either: a changed target restarts that runtime.
func (p *Pool) VoWiFiStartInFlight(deviceID string) bool {
	deviceID = strings.TrimSpace(deviceID)
	p.voWiFiStartMu.Lock()
	live := p.liveVoWiFiCommandLocked(deviceID)
	p.voWiFiStartMu.Unlock()
	inst := p.voWiFiHost().Instance(deviceID)
	return (inst != nil && inst.Stopped()) || (live && inst == nil)
}

// voWiFiStartOwner captures the lifecycle generation, Worker and SIM identity
// a start begins with; owned reports the caller's cancel, or
// ErrVoWiFiStartSuperseded once any of them changed.
func (p *Pool) voWiFiStartOwner(ctx context.Context, deviceID string) (uint64, func() error) {
	if ctx == nil {
		ctx = p.ctx
	}
	host := p.voWiFiHost()
	generation := host.CurrentOrInitLifecycleGeneration(deviceID)
	worker := p.GetWorker(deviceID)
	simGeneration := worker.SIMIdentityGeneration()
	return generation, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		current := p.GetWorker(deviceID)
		if host.CurrentLifecycleGeneration(deviceID) != generation || current != worker ||
			current.SIMIdentityGeneration() != simGeneration {
			return ErrVoWiFiStartSuperseded
		}
		return nil
	}
}

// VoWiFiLifecycleBusy reports a lifecycle command running for the device,
// including a start or recover the pool launched itself.
func (p *Pool) VoWiFiLifecycleBusy(deviceID string) bool {
	return p.voWiFiHost().LifecycleBusy(strings.TrimSpace(deviceID))
}

// StopSoftwareIMSForHandoff stops software IMS, whoever started it, and waits
// for it to exit before voice moves to or from the modem (native VoLTE, modem
// voice); the radio is left to what is applied next.
func (p *Pool) StopSoftwareIMSForHandoff(deviceID string) error {
	stopCtx, cancel := p.voWiFiStopContext()
	defer cancel()
	return p.voWiFiHost().StopOrDrain(stopCtx, strings.TrimSpace(deviceID), "phone_mode_handoff", false)
}

// stoppedRuntime reports a runtime that has been stopped but not exited yet,
// from one read of the instance.
func stoppedRuntime(host *vowifihost.Manager, deviceID string) bool {
	inst := host.Instance(deviceID)
	return inst != nil && inst.Stopped()
}

// FollowOrStartVoWiFi returns the device's registered start, nil for a
// running runtime, or a new start; the caller waits with WaitVoWiFiStart.
func (p *Pool) FollowOrStartVoWiFi(ctx context.Context, deviceID, reason string) (*VoWiFiStartTask, error) {
	deviceID = strings.TrimSpace(deviceID)
	p.voWiFiStartMu.Lock()
	task := p.runningVoWiFiStartLocked(deviceID, false)
	p.voWiFiStartMu.Unlock()
	// As main's callers skipped the enable while IsVoWiFiActive: a runtime that
	// exists, even one being torn down by a reconnect, is left to the
	// readiness wait that follows.
	if task != nil || p.voWiFiHost().Active(deviceID) {
		return task, nil
	}
	return p.StartVoWiFiAsync(ctx, deviceID, reason)
}

// VoWiFiInUse reports a running runtime, a start in progress or a launched
// command that has not returned (retired ones too): all own the radio and the
// data path. Starting is read before Active, as StopOrDrain does.
func (p *Pool) VoWiFiInUse(deviceID string) bool {
	deviceID = strings.TrimSpace(deviceID)
	// Launched commands first: one that publishes its runtime and leaves the
	// set between the reads below is then seen as Active.
	p.voWiFiStartMu.Lock()
	live := p.liveVoWiFiCommandLocked(deviceID)
	p.voWiFiStartMu.Unlock()
	if live {
		return true
	}
	host := p.voWiFiHost()
	return host.Starting(deviceID) || host.Active(deviceID)
}

// VoWiFiStartPending reports the generation of a start this pool registered
// and is still running for the device.
func (p *Pool) VoWiFiStartPending(deviceID string) (uint64, bool) {
	generation, _, pending := p.VoWiFiStartPendingSince(deviceID)
	return generation, pending
}

// VoWiFiStartPendingSince is VoWiFiStartPending with the time the start was
// registered; a runtime state updated before it is not this start's.
func (p *Pool) VoWiFiStartPendingSince(deviceID string) (uint64, time.Time, bool) {
	p.voWiFiStartMu.Lock()
	defer p.voWiFiStartMu.Unlock()
	task := p.runningVoWiFiStartLocked(strings.TrimSpace(deviceID), false)
	if task == nil {
		return 0, time.Time{}, false
	}
	return task.Generation, task.registeredAt, true
}

func (p *Pool) liveVoWiFiCommandLocked(deviceID string) bool {
	for task := range p.voWiFiStartsLive {
		if task.DeviceID == deviceID {
			return true
		}
	}
	return false
}

func (p *Pool) runningVoWiFiStartLocked(deviceID string, restart bool) *VoWiFiStartTask {
	task := p.voWiFiStarts[deviceID]
	if task == nil || (restart && !task.Restart) ||
		task.Generation != p.voWiFiHost().CurrentLifecycleGeneration(deviceID) {
		return nil
	}
	return task
}

func (p *Pool) registerVoWiFiStartLocked(cmd vowifihost.LifecycleCommand) *VoWiFiStartTask {
	task := &VoWiFiStartTask{
		DeviceID:     cmd.DeviceID,
		Generation:   cmd.Generation,
		Restart:      cmd.Kind == vowifihost.LifecycleCommandRestart,
		cmd:          cmd,
		registeredAt: time.Now(),
		done:         make(chan struct{}),
	}
	if p.voWiFiStarts == nil {
		p.voWiFiStarts = make(map[string]*VoWiFiStartTask)
		p.voWiFiStartsLive = make(map[*VoWiFiStartTask]struct{})
	}
	p.voWiFiStarts[cmd.DeviceID] = task
	p.voWiFiStartsLive[task] = struct{}{}
	return task
}

func (p *Pool) launchVoWiFiStart(task *VoWiFiStartTask, reason string) {
	host := p.voWiFiHost()
	cmd, kind := task.cmd, task.cmd.Kind
	if task.Restart || !host.Running(task.DeviceID) {
		// Overview streams push on state events; announce the pending start.
		host.BroadcastState(task.DeviceID)
	}
	logger.Info("VoWiFi 启动任务已登记", "device", task.DeviceID, "kind", kind.String(), "generation", task.Generation, "reason", reason)
	go func() {
		startedAt := time.Now()
		task.err = host.SubmitLifecycle(p.ctx, cmd)
		current := host.CurrentLifecycleGeneration(task.DeviceID) == task.Generation
		p.voWiFiStartMu.Lock()
		if p.voWiFiStarts[task.DeviceID] == task {
			delete(p.voWiFiStarts, task.DeviceID)
		}
		delete(p.voWiFiStartsLive, task)
		// Waiters see the result in the same step the overview stops showing it.
		close(task.done)
		p.voWiFiStartMu.Unlock()
		if task.err != nil {
			logger.Warn("VoWiFi 启动任务失败", "device", task.DeviceID, "kind", kind.String(), "generation", task.Generation,
				"current", current, "cost_ms", time.Since(startedAt).Milliseconds(), "err", task.err)
		} else {
			// current=false: the command was retired and returned without running.
			logger.Info("VoWiFi 启动任务结束", "device", task.DeviceID, "kind", kind.String(), "generation", task.Generation,
				"current", current, "cost_ms", time.Since(startedAt).Milliseconds())
		}
		host.BroadcastState(task.DeviceID)
	}()
}

// WaitVoWiFiStart waits until the task's start command has returned, which as
// in main means the start is past the SWu tunnel (WiFi) or the runtime is
// launched (reader mode); IMS registers after it (see WaitVoWiFiIMSReady).
// It returns ErrVoWiFiStartSuperseded when another operation retired the
// task, the command's error when it failed, and ErrVoWiFiStartPending when ctx
// ends first. Ending the wait never cancels the start.
func (p *Pool) WaitVoWiFiStart(ctx context.Context, task *VoWiFiStartTask) error {
	if task == nil {
		return nil
	}
	if ctx == nil {
		ctx = p.ctx
	}
	host := p.voWiFiHost()
	// Takeovers advance the generation without a signal; poll it.
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-task.done:
			return p.voWiFiStartResult(task)
		default:
		}
		if host.CurrentLifecycleGeneration(task.DeviceID) != task.Generation {
			return ErrVoWiFiStartSuperseded
		}
		select {
		case <-task.done:
			return p.voWiFiStartResult(task)
		case <-ticker.C:
		case <-p.ctx.Done():
			select {
			case <-task.done:
				return p.voWiFiStartResult(task)
			default:
			}
			return fmt.Errorf("服务正在停止: %w", p.ctx.Err())
		case <-ctx.Done():
			select {
			case <-task.done:
				return p.voWiFiStartResult(task)
			default:
			}
			if p.ctx.Err() != nil {
				return fmt.Errorf("服务正在停止: %w", p.ctx.Err())
			}
			if host.CurrentLifecycleGeneration(task.DeviceID) != task.Generation {
				return ErrVoWiFiStartSuperseded
			}
			return fmt.Errorf("%w: %w", ErrVoWiFiStartPending, ctx.Err())
		}
	}
}

func (p *Pool) voWiFiStartResult(task *VoWiFiStartTask) error {
	// A start that failed on its own keeps its error, even when a later
	// operation has taken the device over since.
	if task.err != nil && !errors.Is(task.err, context.Canceled) {
		// The old command or its runtime did not exit within the restart's wait.
		if vowifihost.IsOldTaskRunning(task.err) {
			return fmt.Errorf("%w: %w", ErrVoWiFiOldTaskExiting, task.err)
		}
		return task.err
	}
	// A takeover cancels the command (context.Canceled) or makes it return
	// without running (nil).
	if p.voWiFiHost().CurrentLifecycleGeneration(task.DeviceID) != task.Generation {
		return ErrVoWiFiStartSuperseded
	}
	return task.err
}

// waitVoWiFiStartsExited waits, within a bound, for every launched start
// command (replaced ones too) to return once p.ctx has been canceled; it
// reports the ones that did not.
func (p *Pool) waitVoWiFiStartsExited(ctx context.Context) error {
	p.voWiFiStartMu.Lock()
	live := make([]*VoWiFiStartTask, 0, len(p.voWiFiStartsLive))
	for task := range p.voWiFiStartsLive {
		live = append(live, task)
	}
	p.voWiFiStartMu.Unlock()
	waitCtx, cancel := context.WithTimeout(ctx, voWiFiStopWaitTimeout)
	defer cancel()
	for _, task := range live {
		select {
		case <-task.done:
		case <-waitCtx.Done():
			select {
			case <-task.done:
				continue
			default:
			}
			return fmt.Errorf("设备 %s 的 VoWiFi 启动任务（代数 %d）未在期限内退出: %w", task.DeviceID, task.Generation, waitCtx.Err())
		}
	}
	return nil
}
