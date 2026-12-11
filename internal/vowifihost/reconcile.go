package vowifihost

import (
	"context"
	"strings"
	"time"

	"github.com/yibaiba/hideck/pkg/logger"
)

const defaultDesiredRecoverReason = "desired_reconcile"

type DesiredRecoverRequest struct {
	DeviceID     string
	Reason       string
	OverrideEPDG string
	Generation   uint64
	Now          time.Time
	// Validate, when set, reports whether the decision that asked for this
	// recover still holds. It is checked before the recover runs and before
	// its result is published; a stale recover publishes no result.
	Validate func() error
	// OnStale, when set, runs once with Validate's error after a stale recover
	// has ended, so a recover it schedules is not refused as in flight.
	OnStale  func(err error)
	OnResult func(deviceID, reason string, err error)

	token *desiredRecoverState // the in-flight state this recover began
}

func (m *Manager) DesiredRecoverable(deviceID string) bool {
	if m == nil {
		return false
	}
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return false
	}
	store := m.RuntimeStore()
	return !store.Active(deviceID) && !store.Starting(deviceID)
}

func (m *Manager) ScheduleDesiredRecover(ctx context.Context, req DesiredRecoverRequest) bool {
	if m == nil {
		return false
	}
	deviceID := strings.TrimSpace(req.DeviceID)
	if deviceID == "" {
		return false
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = defaultDesiredRecoverReason
	}
	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}
	stateMu := m.stateLock(deviceID)
	stateMu.Lock()
	defer stateMu.Unlock()
	if !m.DesiredRecoverable(deviceID) {
		return false
	}
	token := m.desiredRecoverStore().begin(deviceID, now)
	if token == nil {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	generation := req.Generation
	if generation == 0 {
		generation = m.CurrentOrInitLifecycleGeneration(deviceID)
	}

	logger.Warn("VoWiFi 目标态恢复开始", "event", "VOWIFI_DESIRED_RECOVER", "device", deviceID, "reason", reason)
	runRequest := req
	runRequest.DeviceID, runRequest.Reason, runRequest.Generation, runRequest.token = deviceID, reason, generation, token
	go m.runDesiredRecover(ctx, runRequest)
	return true
}

func (m *Manager) runDesiredRecover(ctx context.Context, req DesiredRecoverRequest) {
	var err error
	if req.Validate != nil {
		err = req.Validate()
	}
	if err == nil {
		err = m.Recover(ctx, LifecycleRecoverRequest{
			DeviceID: req.DeviceID, Reason: req.Reason,
			OverrideEPDG: req.OverrideEPDG, Generation: req.Generation,
		})
	}
	stateMu := m.stateLock(req.DeviceID)
	stateMu.Lock()
	defer stateMu.Unlock()
	if m.CurrentLifecycleGeneration(req.DeviceID) != req.Generation {
		return
	}
	if req.Validate != nil {
		if staleErr := req.Validate(); staleErr != nil {
			m.desiredRecoverStore().end(req.DeviceID, req.token)
			logger.Info("VoWiFi 目标态恢复：发起时的策略决定已失效，不发布结果", "event", "VOWIFI_DESIRED_RECOVER_STALE",
				"device", req.DeviceID, "reason", req.Reason, "err", err, "stale", staleErr)
			if req.OnStale != nil {
				req.OnStale(staleErr)
			}
			return
		}
	}
	if req.OnResult != nil {
		req.OnResult(req.DeviceID, req.Reason, err)
	}
}
