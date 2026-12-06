package vowifihost

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/iniwex5/vowifi-go/runtimehost"
)

// InvalidateForCommand returns the generation reserved by this takeover,
// without re-reading a generation that a later disable may have advanced.
func (m *Manager) InvalidateForCommand(deviceID, reason string) uint64 {
	generation, _ := m.invalidateLifecycle(deviceID, reason)
	return generation
}

func (m *Manager) invalidateLifecycle(deviceID, reason string) (uint64, uint64) {
	if m == nil || strings.TrimSpace(deviceID) == "" {
		return 0, 0
	}
	mu := m.stateLock(deviceID)
	mu.Lock()
	defer mu.Unlock()
	generation := m.lifecycleController().Invalidate(deviceID)
	m.ClearDesiredRecoverState(deviceID)
	return generation, m.invalidateRuntimeStateLocked(deviceID, reason)
}

// DrainRuntime is called only by an owner already holding the lifecycle slot.
func (m *Manager) DrainRuntime(ctx context.Context, deviceID, reason string) error {
	if !InLifecycle(ctx, deviceID) {
		return fmt.Errorf("device %s runtime teardown requires the lifecycle resource slot", deviceID)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := m.teardownSession(ctx, deviceID, TeardownOptions{Reason: reason, RestoreSMS: true})
	return err
}

// RecordCommandFailure exposes preparation failures that happen before a
// runtime start claim exists, preserving their command's source identity.
func (m *Manager) RecordCommandFailure(ctx context.Context, deviceID string, err error) {
	cmd, ok := ctx.Value(lifecycleContextKey{}).(LifecycleCommand)
	if !ok || ctx.Err() != nil || err == nil {
		return
	}
	mu := m.stateLock(deviceID)
	mu.Lock()
	defer mu.Unlock()
	if m.CurrentLifecycleGeneration(deviceID) != cmd.Generation || m.Active(deviceID) {
		return
	}
	m.bindRuntimeStateSource(ctx, deviceID, m.CurrentEpoch(deviceID))
	m.RecordStartupState(deviceID, runtimehost.State{
		DeviceID: deviceID, Phase: "error", LastError: err.Error(), UpdatedAt: time.Now(),
	})
}
