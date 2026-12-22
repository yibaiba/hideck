package device

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yibaiba/hideck/internal/cardpolicy"
	"github.com/yibaiba/hideck/internal/modemvoice/host"
)

// hideck#132 review: a VoLTE start queued for a policy decision is refused once
// the card policy is saved again; the next decision replaces it.
func TestNativeVoLTEStartChecksPolicyDecision(t *testing.T) {
	p, port := testModemVoicePort(t)
	port.worker.Config.PhoneMode = PhoneModeVoLTE
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: port.iccid, PhoneMode: PhoneModeVoLTE, VoWiFiEnabled: true, Revision: 1}}
	p.SetPolicyResolver(store)
	owner := capturePolicyOwner(port.worker, p.policyTransitionFor(port.worker.ID))
	decided := policyDecision{owner: owner, revision: 1}
	old := p.beginNativeVoLTEScheduleFor(port.worker.ID, &decided)
	if err := p.validateNativeVoLTEStart(port.worker.ID, old); err != nil {
		t.Fatalf("start for the current decision refused: %v", err)
	}
	// The refusal hands the latest revision to the coordination, whose apply
	// schedules a start of its own: hold it until the starts below are checked.
	release := make(chan struct{})
	p.policyPendingRoundHook = func() { <-release }
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})

	store.save(store.pol)

	if err := p.validateNativeVoLTEStart(port.worker.ID, old); !errors.Is(err, errPolicyRevisionChanged) {
		t.Fatalf("start for the old decision: err = %v; want it refused for the save", err)
	}
	next := policyDecision{owner: owner, revision: 2}
	latest := p.beginNativeVoLTEScheduleFor(port.worker.ID, &next)
	if latest == nil || !errors.Is(old.ctx.Err(), context.Canceled) {
		t.Fatal("the newer decision did not replace and cancel the old start")
	}
	defer p.endNativeVoLTESchedule(port.worker.ID, latest)
	p.endNativeVoLTESchedule(port.worker.ID, old)
	if err := p.validateNativeVoLTEStart(port.worker.ID, latest); err != nil {
		t.Fatalf("start for the newer decision refused: %v", err)
	}
	// A start not made by a policy apply joins the decided one, not replaces it.
	if joined := p.beginNativeVoLTESchedule(port.worker.ID); joined != nil || latest.ctx.Err() != nil {
		t.Fatal("an undecided start replaced the decided one")
	}
	p.policyPendingMu.Lock()
	reapply := p.policyPending[port.worker.ID]
	p.policyPendingMu.Unlock()
	close(release)
	if reapply != nil {
		reapply.wait()
	}
}

// hideck#132 round 2: a decision the switch made on the confirmed target
// identity still holds while the switch finishes; the identity moving on, the
// worker being replaced or stopped each ends it.
func TestPolicyDecisionCurrentFollowsOwnerNotSwitchFlag(t *testing.T) {
	p, port := testModemVoicePort(t)
	p.SetPolicyResolver(&revisionResolver{pol: cardpolicy.Policy{ICCID: port.iccid, Revision: 1}})
	d := policyDecision{owner: capturePolicyOwner(port.worker, p.policyTransitionFor(port.worker.ID)), revision: 1}
	p.switchMu.Lock()
	if p.switchingDevices == nil {
		p.switchingDevices = make(map[string]bool)
	}
	p.switchingDevices[port.worker.ID] = true
	p.switchMu.Unlock()

	if err := p.policyDecisionCurrent(d); err != nil {
		t.Fatalf("decision on the switch's confirmed identity refused while it finishes: %v", err)
	}
	port.worker.cacheMu.Lock()
	port.worker.beginSIMIdentityTransitionLocked("", "test", time.Now())
	port.worker.cacheMu.Unlock()
	if err := p.policyDecisionCurrent(d); !errors.Is(err, errPolicyOwnerChanged) {
		t.Fatalf("decision after the identity moved: err = %v; want owner changed", err)
	}

	p2, port2 := testModemVoicePort(t)
	d2 := policyDecision{owner: capturePolicyOwner(port2.worker, p2.policyTransitionFor(port2.worker.ID))}
	port2.worker.stop = make(chan struct{})
	close(port2.worker.stop)
	if err := p2.policyDecisionCurrent(d2); !errors.Is(err, errPolicyOwnerChanged) {
		t.Fatalf("decision of a stopped worker: err = %v; want owner changed", err)
	}
}

// A modem voice start whose enabling decision went stale before it ran sends
// nothing to the modem; a later apply recording a newer decision lets it run.
func TestModemVoicePrepareChecksPolicyDecision(t *testing.T) {
	p, port := testModemVoicePort(t)
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: port.iccid, PhoneMode: PhoneModeModemVoice, VoWiFiEnabled: true, Revision: 1}}
	p.SetPolicyResolver(store)
	var commands atomic.Int32
	p.openATSession = func(string) (atSerialSession, error) {
		return &controlledATSession{execute: func(string, time.Duration) (string, error) {
			commands.Add(1)
			return "OK", nil
		}}, nil
	}
	owner := capturePolicyOwner(port.worker, p.policyTransitionFor(port.worker.ID))
	old := host.WithEnableToken(context.Background(), policyDecision{owner: owner, revision: 1})
	store.save(store.pol)
	// The refusal hands the latest revision to the coordination, whose apply
	// may command the modem: hold it until the old decision's count is read.
	release := make(chan struct{})
	p.policyPendingRoundHook = func() { <-release }

	if _, err := p.prepareModemVoiceChecked(old, port.worker.ID); !errors.Is(err, errPolicyRevisionChanged) || !errors.Is(err, host.ErrPrepareStale) {
		t.Fatalf("prepare for the old decision: err = %v; want it refused as stale for the save", err)
	}
	if n := commands.Load(); n != 0 {
		t.Fatalf("modem commands = %d; want none for the old decision", n)
	}
	p.policyPendingMu.Lock()
	reapply := p.policyPending[port.worker.ID]
	p.policyPendingMu.Unlock()
	close(release)
	if reapply != nil {
		reapply.wait() // before the next prepare, which reads the config it writes
	}

	next := host.WithEnableToken(context.Background(), policyDecision{owner: owner, revision: 2})
	if _, err := p.prepareModemVoiceChecked(next, port.worker.ID); errors.Is(err, errPolicyRevisionChanged) {
		t.Fatalf("prepare for the newer decision refused: %v", err)
	}
}
