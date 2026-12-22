package device

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/yibaiba/hideck/pkg/logger"
)

// A recovery may finish only the switch and SIM generation it started with.
type switchRecovery struct {
	pool     *Pool
	worker   *Worker
	snapshot esimSwitchContext
}

func (r switchRecovery) currentLocked(t *policyTransition) bool {
	w, s := r.worker, r.snapshot
	if !r.pool.esimSwitchOwnerCurrent(w.ID, w, s) || t.switchEpoch != s.Epoch {
		return false
	}
	if s.SwitchToken != 0 && !r.pool.isLatestSwitchToken(w.ID, s.SwitchToken) {
		return false
	}
	select {
	case <-w.stop:
		return false
	default:
	}
	return true
}

func (r switchRecovery) current() bool {
	t := r.pool.policyTransitionFor(r.worker.ID)
	t.Lock()
	defer t.Unlock()
	return r.currentLocked(t) && currentSIMOwnership(r.worker).generation == r.snapshot.IdentityGeneration
}

func (p *Pool) switchRecoveryFor(w *Worker, s esimSwitchContext) (switchRecovery, error) {
	t := p.policyTransitionFor(w.ID)
	t.Lock()
	defer t.Unlock()
	if s.Owner.worker == nil {
		s.Epoch = t.switchEpoch
	}
	r := switchRecovery{pool: p, worker: w, snapshot: s}
	if !r.currentLocked(t) {
		return r, errPolicyOwnerChanged
	}
	if s.IdentityGeneration == 0 {
		r.snapshot.IdentityGeneration = w.EnsureSIMIdentityTransition(s.TargetICCID, "post_switch_finalize")
		p.updateESIMSwitchIdentityGeneration(w.ID, s.SwitchToken, r.snapshot.IdentityGeneration)
	} else if currentSIMOwnership(w).generation != s.IdentityGeneration {
		return r, errPolicyOwnerChanged
	}
	return r, nil
}

type liveSwitchIdentity struct {
	iccid, imsi string
	snapshot    *liveSIMIdentitySnapshot
}

func readSwitchIdentity(ctx context.Context, w *Worker) (liveSwitchIdentity, error) {
	reader, ok := w.Backend.(liveSIMIdentityReader)
	if !ok {
		return liveSwitchIdentity{}, errors.New("live_identity_not_supported")
	}
	const readTimeout = 5 * time.Second
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	var id liveSwitchIdentity
	if snapshots, ok := w.Backend.(liveSIMIdentitySnapshotReader); ok {
		snapshot, err := snapshots.ReadSIMIdentityLive(ctx)
		if err != nil {
			return id, fmt.Errorf("读取实时 SIM 身份失败: %w", err)
		}
		id = liveSwitchIdentity{normalizeSIMIdentity(snapshot.ICCID), normalizeSIMIdentity(snapshot.IMSI), &snapshot}
	} else {
		iccid, err := reader.GetICCIDLive(ctx)
		if err != nil {
			return id, fmt.Errorf("读取实时 ICCID 失败: %w", err)
		}
		imsi, err := reader.GetIMSILive(ctx)
		if err != nil {
			return id, fmt.Errorf("读取实时 IMSI 失败: %w", err)
		}
		id.iccid, id.imsi = normalizeSIMIdentity(iccid), normalizeSIMIdentity(imsi)
	}
	if id.iccid == "" {
		return id, errors.New("post_switch_iccid_empty")
	}
	if id.imsi == "" {
		return id, errors.New("post_switch_imsi_empty")
	}
	return id, nil
}

func (r switchRecovery) pollIdentity(timeout, interval time.Duration) (policyOwner, error) {
	target := normalizeSIMIdentityForCompare(r.snapshot.TargetICCID)
	old := normalizeSIMIdentityForCompare(r.snapshot.ICCIDBefore)
	deadline := time.Now().Add(timeout)
	for {
		if !r.current() {
			return policyOwner{}, errPolicyOwnerChanged
		}
		id, err := readSwitchIdentity(r.pool.Context(), r.worker)
		key := normalizeSIMIdentityForCompare(id.iccid)
		if target != "" && key != "" && key != target {
			err = errors.New("post_switch_target_iccid_not_active")
		}
		if err == nil && (target != "" || old == "" || old != key || !time.Now().Before(deadline)) {
			return r.publish(id, false)
		}
		if target == "" && old == "" || !time.Now().Before(deadline) {
			if err == nil {
				return r.publish(id, false)
			}
			return policyOwner{}, r.markDegraded(err)
		}
		select {
		case <-r.pool.Context().Done():
			return policyOwner{}, r.pool.Context().Err()
		case <-r.worker.stop:
			return policyOwner{}, errPolicyOwnerChanged
		case <-time.After(interval):
		}
	}
}

// Read the modem outside the transition lock. Compare and publish in one
// critical section so a delayed read cannot be adopted by a newer switch.
func (r switchRecovery) publish(id liveSwitchIdentity, rollback bool) (policyOwner, error) {
	p, w := r.pool, r.worker
	t := p.policyTransitionFor(w.ID)
	t.Lock()
	owner, err := r.publishLocked(t, id, rollback)
	if err != nil {
		t.Unlock()
		return policyOwner{}, err
	}
	target := p.persistIdentityBinding(w)
	t.Unlock()
	if target == nil {
		return owner, nil
	}

	phone := w.getPhoneNumberWithContext(p.Context())
	t.Lock()
	defer t.Unlock()
	if !r.currentLocked(t) || p.validatePolicyOwner(owner, t) != nil {
		return policyOwner{}, errPolicyOwnerChanged
	}
	target.record(phone)
	return owner, nil
}

func (r switchRecovery) publishLocked(t *policyTransition, id liveSwitchIdentity, rollback bool) (policyOwner, error) {
	p, w, s := r.pool, r.worker, r.snapshot
	if !r.currentLocked(t) {
		return policyOwner{}, errPolicyOwnerChanged
	}
	w.cacheMu.Lock()
	if w.state.Identity.Generation != s.IdentityGeneration || w.state.Identity.Phase == simIdentityPhaseReady {
		w.cacheMu.Unlock()
		return policyOwner{}, errPolicyOwnerChanged
	}
	iccidChanged := normalizeSIMIdentityForCompare(s.ICCIDBefore) != normalizeSIMIdentityForCompare(id.iccid)
	imsiChanged := s.IMSIBefore != id.imsi
	owner := w.publishConfirmedIdentityLocked(id, s.Epoch, "post_switch_finalize")
	w.cacheMu.Unlock()
	owner.protectedSIM = IsLebaraUKFlippedIMSI(id.imsi) && ((!iccidChanged && IsLebaraUKHomeIMSI(s.IMSIBefore)) || (!rollback && (s.TargetLebaraCandidate || s.TargetClassifyFailed)))
	if rollback {
		p.switchMu.Lock()
		if snap, ok := p.switchContexts[w.ID]; ok && snap.SwitchToken == s.SwitchToken {
			snap.TargetICCID = id.iccid
			p.switchContexts[w.ID] = snap
		}
		p.switchMu.Unlock()
	}
	if s.SwitchToken != 0 {
		w.pendingSwitchRecovery = &owner
	}
	logger.Info("切卡后身份刷新完成，VoWiFi 恢复前已同步当前设备身份", "device", w.ID, "identity_ready", true, "iccid_changed", iccidChanged, "imsi_changed", imsiChanged)
	return owner, nil
}

func (w *Worker) publishConfirmedIdentityLocked(id liveSwitchIdentity, epoch uint64, reason string) policyOwner {
	identity := &w.state.Identity
	if identity.ICCID != id.iccid || identity.IMSI != id.imsi {
		w.clearSIMMetadataLocked()
		identity.NativeSPN = ""
	}
	if id.snapshot != nil {
		identity.NativeSPN = id.snapshot.NativeSPN
		w.mergeSIMMetadataLocked(id.snapshot.Metadata)
	}
	now := time.Now()
	identity.ICCID, identity.IMSI = id.iccid, id.imsi
	identity.Ready, identity.Phase = true, simIdentityPhaseReady
	identity.TargetICCID, identity.LastError, identity.LastReason = "", "", reason
	w.state.Meta.IdentityUpdatedAt, w.state.Meta.UpdatedAt = now, now
	return policyOwner{worker: w, iccid: id.iccid, imsi: id.imsi, identityGeneration: identity.Generation, switchEpoch: epoch}
}

func (r switchRecovery) markDegraded(cause error) error {
	t := r.pool.policyTransitionFor(r.worker.ID)
	t.Lock()
	defer t.Unlock()
	if !r.currentLocked(t) {
		return errPolicyOwnerChanged
	}
	w := r.worker
	w.cacheMu.Lock()
	defer w.cacheMu.Unlock()
	if w.state.Identity.Generation != r.snapshot.IdentityGeneration || w.state.Identity.Phase == simIdentityPhaseReady {
		return errPolicyOwnerChanged
	}
	w.markSIMIdentityDegradedLocked("post_switch_finalize", cause, time.Now())
	return cause
}

func (p *Pool) refreshPostSwitchIdentityWithPolling(deviceID string, w *Worker, s esimSwitchContext, timeout, interval time.Duration) (bool, error) {
	r, err := p.switchRecoveryFor(w, s)
	if err != nil {
		return false, err
	}
	_, err = r.pollIdentity(timeout, interval)
	return err == nil, err
}
