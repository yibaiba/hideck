package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/iniwex5/vowifi-go/runtimehost"
	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/yibaiba/hideck/internal/automation"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/pkg/logger"
	"github.com/yibaiba/hideck/pkg/smscodec"
)

const automationPollInterval = 500 * time.Millisecond

type automaticTaskExecutor struct{ server *Server }

type automaticTaskProfileAction uint8

const (
	automaticTaskUseCurrentSIM automaticTaskProfileAction = iota
	automaticTaskSwitchESIM
)

func (e *automaticTaskExecutor) Execute(
	ctx context.Context,
	task automation.Task,
	progress func(string) error,
) (output string, executeErr error) {
	if e == nil || e.server == nil || e.server.pool == nil {
		return "", errors.New("device pool is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	worker := e.server.pool.GetWorker(task.DeviceID)
	if worker == nil {
		return "", fmt.Errorf("device %s is offline", task.DeviceID)
	}
	if task.TaskType == automation.TaskTypeCall && task.Environment == automation.EnvironmentCellular {
		if err := worker.CheckPhoneModeSupported(device.PhoneModeVoLTE); err != nil {
			return "", automation.Permanent(err)
		}
	}
	owner := captureAutomaticTaskDeviceOwner(e.server.pool, worker)
	profileAction, err := resolveAutomaticTaskProfile(task, worker.CurrentICCID())
	if err != nil {
		return "", automation.Permanent(err)
	}
	if profileAction == automaticTaskUseCurrentSIM {
		if err := reportAutomationProgress(progress, "正在使用设备当前 SIM"); err != nil {
			return "", err
		}
	} else {
		if err := e.switchTaskESIM(ctx, task, progress); err != nil {
			return "", err
		}
		worker = e.server.pool.GetWorker(task.DeviceID)
		if worker == nil {
			return "", fmt.Errorf("device %s went offline after switching profiles", task.DeviceID)
		}
		owner = captureAutomaticTaskDeviceOwner(e.server.pool, worker)
	}

	if task.TaskType == automation.TaskTypeSMS && task.Environment == automation.EnvironmentCellular {
		reuse, err := e.server.pool.CanReuseCellularSMSRuntime(task.DeviceID)
		if err != nil {
			return "", err
		}
		if reuse {
			worker, err := owner.resolve(e.server.pool, task.DeviceID, task.ProfileICCID)
			if err != nil {
				return "", err
			}
			return e.executeSMS(ctx, worker, task, progress)
		}
	}

	snapshot, err := db.ResolveCardPolicy(task.ProfileICCID)
	if err != nil {
		return "", fmt.Errorf("resolve card policy: %w", err)
	}
	actionStarted := false
	var before, written db.CardPolicy
	var claim *device.CardPolicyFieldClaim
	defer func() {
		restoreErr := e.restoreEnvironment(automaticTaskRestore{
			DeviceID: task.DeviceID, ICCID: task.ProfileICCID,
			Snapshot: restoreSnapshot(snapshot, before, written), Written: written, Claim: claim, Owner: owner,
		})
		if restoreErr != nil {
			executeErr = errors.Join(executeErr, fmt.Errorf("restore card policy: %w", restoreErr))
			if actionStarted && (task.TaskType == automation.TaskTypeSMS || task.TaskType == automation.TaskTypeCall) {
				executeErr = automation.Permanent(executeErr)
			}
		}
	}()
	if before, written, claim, err = e.prepareEnvironment(ctx, task, snapshot.ICCID, progress); err != nil {
		return "", err
	}

	worker, err = owner.resolve(e.server.pool, task.DeviceID, task.ProfileICCID)
	if err != nil {
		return "", err
	}
	actionStarted = true
	switch task.TaskType {
	case automation.TaskTypeSMS:
		return e.executeSMS(ctx, worker, task, progress)
	case automation.TaskTypeCall:
		return e.executeCall(ctx, worker, task, progress)
	case automation.TaskTypePublicIP:
		return executePublicIP(worker, progress)
	default:
		return "", fmt.Errorf("unsupported automatic task type %q", task.TaskType)
	}
}

func resolveAutomaticTaskProfile(task automation.Task, currentICCID string) (automaticTaskProfileAction, error) {
	if strings.TrimSpace(task.ProfileAID) != "" {
		return automaticTaskSwitchESIM, nil
	}
	target := normalizeAutomaticTaskICCID(task.ProfileICCID)
	current := normalizeAutomaticTaskICCID(currentICCID)
	if current == "" {
		return automaticTaskUseCurrentSIM, errors.New("device current SIM ICCID is unavailable")
	}
	if current != target {
		return automaticTaskUseCurrentSIM, fmt.Errorf(
			"task SIM %s is not active on the device; an eSIM AID is required to switch profiles",
			target,
		)
	}
	return automaticTaskUseCurrentSIM, nil
}

func normalizeAutomaticTaskICCID(value string) string {
	return db.CanonicalICCID(value)
}

func (e *automaticTaskExecutor) switchTaskESIM(
	ctx context.Context,
	task automation.Task,
	progress func(string) error,
) error {
	if err := reportAutomationProgress(progress, "正在切换目标 eSIM profile"); err != nil {
		return err
	}
	return e.server.pool.SwitchESIMProfileAndWait(
		ctx, task.DeviceID, task.ProfileICCID, task.ProfileAID,
	)
}

func (e *automaticTaskExecutor) prepareEnvironment(
	ctx context.Context,
	task automation.Task,
	iccid string,
	progress func(string) error,
) (before, written db.CardPolicy, claim *device.CardPolicyFieldClaim, err error) {
	if before, written, claim, err = saveAutomaticTaskCardPolicy(e.server.pool, iccid, task); err != nil {
		return db.CardPolicy{}, db.CardPolicy{}, nil, fmt.Errorf("persist automatic task card policy: %w", err)
	}
	// Returned with any later error too: the restore puts this write back.
	if err := reportAutomationProgress(progress, "正在准备 "+task.Environment+" 运行环境"); err != nil {
		return before, written, claim, err
	}
	if task.Environment == automation.EnvironmentVoWiFi {
		return before, written, claim, e.prepareVoWiFi(ctx, task)
	}
	return before, written, claim, e.prepareCellular(task)
}

func (e *automaticTaskExecutor) prepareVoWiFi(ctx context.Context, task automation.Task) error {
	// A task that already gave up neither projects the policy nor starts VoWiFi.
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("enable VoWiFi: %w", err)
	}
	if err := e.server.pool.ApplyCurrentCardPolicy(task.DeviceID, "automatic_task_prepare_vowifi"); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("enable VoWiFi: %w", err)
	}
	// The start runs with the pool lifecycle; the task only waits for it.
	start, err := e.server.pool.FollowOrStartVoWiFi(ctx, task.DeviceID, "automatic_task")
	if err == nil {
		err = e.server.pool.WaitVoWiFiStart(ctx, start)
	}
	if err != nil {
		return fmt.Errorf("enable VoWiFi: %w", err)
	}
	requireSMS := task.TaskType == automation.TaskTypeSMS
	return waitForVoWiFiReady(ctx, e.server.pool, task.DeviceID, requireSMS)
}

func (e *automaticTaskExecutor) prepareCellular(task automation.Task) error {
	if e.server.pool.VoWiFiInUse(task.DeviceID) {
		if err := e.server.pool.DisableVoWiFi(task.DeviceID); err != nil {
			return fmt.Errorf("disable VoWiFi: %w", err)
		}
	}
	if err := e.server.pool.ApplyCurrentCardPolicy(task.DeviceID, "automatic_task_prepare_cellular"); err != nil {
		return err
	}
	worker := e.server.pool.GetWorker(task.DeviceID)
	if worker == nil || !strings.EqualFold(worker.Config.DeviceBackend, "pcsc") {
		return nil
	}
	return errors.New("PCSC reader devices do not provide a cellular environment")
}

func (e *automaticTaskExecutor) restoreEnvironment(request automaticTaskRestore) error {
	// A task that saved no policy has no policy to restore; the device still
	// follows the snapshot below.
	if request.Written.ICCID != "" {
		stored, err := restoreAutomaticTaskCardPolicy(e.server.pool, request.Snapshot, request.Written, request.Claim)
		if err != nil {
			return err
		}
		request.Snapshot = stored // the device follows what is stored now
	}
	if _, err := request.Owner.resolve(e.server.pool, request.DeviceID, request.ICCID); err != nil {
		return fmt.Errorf("skip device restore after ownership changed: %w", err)
	}
	if !request.Snapshot.VoWiFiEnabled && e.server.pool.VoWiFiInUse(request.DeviceID) {
		if err := e.server.pool.DisableVoWiFi(request.DeviceID); err != nil {
			return err
		}
	}
	if err := e.server.pool.ApplyCurrentCardPolicy(request.DeviceID, "automatic_task_restore"); err != nil {
		return err
	}
	if !request.Snapshot.VoWiFiEnabled || device.UsesModemPhoneControl(e.server.pool.WorkerPhoneMode(request.DeviceID)) {
		return nil
	}
	// The start runs with the pool lifecycle; the restore only waits for it.
	start, err := e.server.pool.FollowOrStartVoWiFi(nil, request.DeviceID, "automatic_task_restore") // nil: the pool context, as before
	if err != nil {
		return err
	}
	// The deadline covers the connection, not the checks before it.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := e.server.pool.WaitVoWiFiStart(ctx, start); err != nil {
		return err
	}
	return waitForVoWiFiReady(ctx, e.server.pool, request.DeviceID, false)
}

// restoreSnapshot is the policy the restore starts from: the one read when the
// task wrote its own, or the one read when the task started if it wrote none.
func restoreSnapshot(started, before, written db.CardPolicy) db.CardPolicy {
	if written.ICCID == "" {
		return started
	}
	return before
}

// automaticTaskPolicyFields are the fields a task holds for its run.
var automaticTaskPolicyFields = []string{cardPolicyFieldAirplane, cardPolicyFieldVoWiFi, cardPolicyFieldNetwork}

// saveAutomaticTaskCardPolicy writes the task's policy for its run. Read and
// written under the card's commit lock: the write starts from the latest saved
// policy, and before is what the restore puts back. claim holds the fields the
// task wrote until a later save sets them.
func saveAutomaticTaskCardPolicy(pool *device.Pool, iccid string, task automation.Task) (before, written db.CardPolicy, claim *device.CardPolicyFieldClaim, err error) {
	err = pool.WithCardPolicyCommit(iccid, func() error {
		current, err := db.ResolveCardPolicy(iccid)
		if err != nil {
			return err
		}
		policy := current
		policy.Source = "automatic_task"
		policy.AirplaneEnabled = false
		policy.VoWiFiEnabled = task.Environment == automation.EnvironmentVoWiFi
		policy.NetworkEnabled = task.TaskType == automation.TaskTypePublicIP
		if policy.Revision, err = db.SaveCardPolicy(policy); err != nil {
			return err
		}
		pool.NoteCardPolicySaved(iccid, automaticTaskPolicyFields...)
		claim = pool.ClaimCardPolicyFields(iccid, policy.Revision, automaticTaskPolicyFields...)
		before, written = current, policy
		return nil
	})
	return before, written, claim, err
}

// restoreAutomaticTaskCardPolicy puts back what the task changed for its run
// and returns the policy stored afterwards.
func restoreAutomaticTaskCardPolicy(pool *device.Pool, before, written db.CardPolicy, claim *device.CardPolicyFieldClaim) (db.CardPolicy, error) {
	var stored db.CardPolicy
	err := pool.WithCardPolicyCommit(before.ICCID, func() error {
		current, err := db.GetCardPolicy(before.ICCID)
		if err != nil {
			// The restore is the task's last step: end the claim either way.
			pool.ReleaseCardPolicyFields(claim, 0)
			return fmt.Errorf("read current card policy: %w", err)
		}
		// The task temporarily owns network state only, and only the fields it
		// still holds. A field saved during the task, even to the task's own
		// value, is a newer intent and stays (hideck#119); so does every field
		// when a save did not report what it set. Other fields are not the
		// task's: a number (hideck#97 for the voicemail setting as well) stays.
		held := pool.ReleaseCardPolicyFields(claim, current.Revision)
		merged := current
		var restored, kept []string
		restore := func(field string, cur *bool, wrote, was bool) {
			if held[field] && *cur == wrote {
				*cur = was
				restored = append(restored, field)
			} else {
				kept = append(kept, field)
			}
		}
		restore(cardPolicyFieldAirplane, &merged.AirplaneEnabled, written.AirplaneEnabled, before.AirplaneEnabled)
		restore(cardPolicyFieldVoWiFi, &merged.VoWiFiEnabled, written.VoWiFiEnabled, before.VoWiFiEnabled)
		restore(cardPolicyFieldNetwork, &merged.NetworkEnabled, written.NetworkEnabled, before.NetworkEnabled)
		if len(restored) > 0 && current.Source == written.Source {
			merged.Source = before.Source
		}
		if merged == current { // nothing left to put back
			logger.Info("自动任务恢复卡策略：任务写入的字段都已被重新保存，保留当前值", "iccid", before.ICCID, "kept", kept)
			stored = current
			return nil
		}
		revision, saved, err := db.SaveCardPolicyIfRevision(merged, current.Revision)
		if err != nil {
			return err
		}
		if saved {
			pool.NoteCardPolicySaved(before.ICCID, restored...)
		}
		if !saved { // a write outside the commit lock (a default or alias row) won
			logger.Warn("自动任务恢复卡策略时策略已被改写，保留当前值", "iccid", before.ICCID, "read_revision", current.Revision, "stored_revision", revision)
			stored, err = db.GetCardPolicy(before.ICCID)
			return err
		}
		if len(kept) > 0 {
			logger.Info("自动任务恢复卡策略：任务期间被修改的字段保留修改后的值", "iccid", before.ICCID, "kept", kept)
		}
		merged.Revision = revision
		stored = merged
		return nil
	})
	return stored, err
}

func (e *automaticTaskExecutor) executeSMS(
	ctx context.Context,
	worker *device.Worker,
	task automation.Task,
	progress func(string) error,
) (string, error) {
	if err := reportAutomationProgress(progress, "正在提交短信"); err != nil {
		return "", err
	}
	selector := device.SMSIdentity{ICCID: task.ProfileICCID}
	if task.Environment == automation.EnvironmentVoWiFi {
		routed, err := e.server.pool.SendRoutedSMSForIdentity(ctx, worker, task.Payload.Phone, task.Payload.Message, smscodec.SubmitOptions{}, selector)
		if err != nil {
			return "", automation.Permanent(fmt.Errorf("send VoWiFi SMS: %w", err))
		}
		via := "VoWiFi"
		if routed.Via == device.RoutedSMSViaCS {
			via = "蜂窝"
		}
		if routed.FellBackToCS {
			return fmt.Sprintf(
				"短信已提交（VoWiFi 回落 %s），message_id=%s，delivery_state=%s，parts=%d",
				via, routed.Outcome.MessageID, routed.Outcome.DeliveryState, routed.Outcome.PartsTotal,
			), nil
		}
		return fmt.Sprintf(
			"短信已提交，message_id=%s，delivery_state=%s，parts=%d",
			routed.Outcome.MessageID, routed.Outcome.DeliveryState, routed.Outcome.PartsTotal,
		), nil
	}
	if err := worker.SendSMSForIdentity(ctx, task.Payload.Phone, task.Payload.Message, smscodec.SubmitOptions{}, selector); err != nil {
		return "", automation.Permanent(fmt.Errorf("send cellular SMS: %w", err))
	}
	return "蜂窝短信已由模组提交", nil
}

func (e *automaticTaskExecutor) executeCall(
	ctx context.Context,
	worker *device.Worker,
	task automation.Task,
	progress func(string) error,
) (string, error) {
	if err := reportAutomationProgress(progress, "正在发起通话"); err != nil {
		return "", err
	}
	if task.Environment == automation.EnvironmentVoWiFi {
		if e.server.voiceGW == nil {
			return "", errors.New("VoWiFi voice gateway is unavailable")
		}
		result, err := e.server.simulateCall(ctx, task.DeviceID, voicehost.SimulateCallRequest{
			Callee: task.Payload.Phone, HoldSeconds: task.Payload.HoldSeconds,
		})
		if err != nil {
			return "", automation.Permanent(fmt.Errorf("place VoWiFi call: %w", err))
		}
		if result == nil || !result.Success {
			return "", automation.Permanent(errors.New("VoWiFi call did not complete successfully"))
		}
		return fmt.Sprintf(
			"VoWiFi 通话已完成，duration_ms=%d，audio_path=%s",
			result.DurationMs, result.AudioPath,
		), nil
	}
	if worker.Modem == nil {
		return "", errors.New("cellular calling requires an AT modem channel")
	}
	if err := e.server.pool.DialAuthorizedCellularCall(ctx, worker, task.Payload.Phone); err != nil {
		return "", automation.Permanent(err)
	}
	timer := time.NewTimer(time.Duration(task.Payload.HoldSeconds) * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		_ = worker.Modem.HangupCall()
		return "", automation.Permanent(ctx.Err())
	case <-timer.C:
	}
	if err := worker.Modem.HangupCall(); err != nil {
		return "", automation.Permanent(err)
	}
	return "蜂窝通话已拨号并按计划挂机", nil
}

func executePublicIP(worker *device.Worker, progress func(string) error) (string, error) {
	if err := reportAutomationProgress(progress, "正在查询公网 IP"); err != nil {
		return "", err
	}
	controller := worker.NetworkController()
	if controller == nil {
		return "", errors.New("device has no cellular network controller")
	}
	if !controller.IsConnected() {
		// The task already requested data through ApplyCurrentCardPolicy.
		// A later user policy or switch can have taken it down since then.
		return "", errors.New("cellular data is no longer active for the task SIM")
	}
	publicV4, publicV6 := controller.GetPublicIPv4AndV6NoCache()
	if strings.TrimSpace(publicV4) == "" && strings.TrimSpace(publicV6) == "" {
		return "", errors.New("public IP query returned no address")
	}
	return fmt.Sprintf("public_ipv4=%s public_ipv6=%s", publicV4, publicV6), nil
}

func waitForVoWiFiReady(ctx context.Context, pool *device.Pool, deviceID string, requireSMS bool) error {
	ticker := time.NewTicker(automationPollInterval)
	defer ticker.Stop()
	for {
		// A canceled wait is not a ready one.
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("wait for VoWiFi readiness: %w", err)
		}
		state, ok := pool.GetVoWiFiRuntimeState(deviceID)
		if ok && voWiFiReadyForTask(state, requireSMS) {
			return nil
		}
		if ok && state.LastError != "" && (state.IMSState == "failed" || state.SessionState == "error") {
			return fmt.Errorf("VoWiFi startup failed: %s", state.LastError)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for VoWiFi readiness: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

func voWiFiReadyForTask(state runtimehost.State, requireSMS bool) bool {
	return state.IMSReady && (!requireSMS || state.SMSMOReady || state.SMSReady)
}

func reportAutomationProgress(progress func(string) error, value string) error {
	if progress == nil {
		return nil
	}
	return progress(value)
}
