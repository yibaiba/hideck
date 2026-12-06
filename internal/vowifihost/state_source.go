package vowifihost

import (
	"context"
	"strings"

	"github.com/iniwex5/vowifi-go/runtimehost"
)

type lifecycleContextKey struct{}

type runtimeStateSource struct {
	Epoch      uint64
	Generation uint64
	SourceID   uint64
}

// StateSnapshot binds the state to the command that created its runtime.
// Invalidating a runtime does not give its remaining events a new owner.
type StateSnapshot struct {
	State      runtimehost.State
	Generation uint64
	SourceID   uint64
}

func (m *Manager) Snapshot(deviceID string) (StateSnapshot, bool) {
	deviceID = strings.TrimSpace(deviceID)
	mu := m.stateLock(deviceID)
	mu.Lock()
	defer mu.Unlock()
	state, ok := m.State(deviceID)
	snapshot := StateSnapshot{State: state}
	if value, found := m.stateSources.Load(deviceID); found {
		source := value.(runtimeStateSource)
		snapshot.Generation, snapshot.SourceID = source.Generation, source.SourceID
	}
	return snapshot, ok
}

func lifecycleCommandContext(ctx context.Context, cmd LifecycleCommand) context.Context {
	return context.WithValue(ctx, lifecycleContextKey{}, cmd)
}

// InLifecycle reports whether this device's serialized command owns ctx.
func InLifecycle(ctx context.Context, deviceID string) bool {
	cmd, ok := ctx.Value(lifecycleContextKey{}).(LifecycleCommand)
	return ok && cmd.DeviceID == deviceID
}

func (m *Manager) bindRuntimeStateSource(ctx context.Context, deviceID string, epoch uint64) {
	cmd, _ := ctx.Value(lifecycleContextKey{}).(LifecycleCommand)
	m.stateSources.Store(deviceID, runtimeStateSource{Epoch: epoch, Generation: cmd.Generation, SourceID: cmd.StateSourceID})
}
