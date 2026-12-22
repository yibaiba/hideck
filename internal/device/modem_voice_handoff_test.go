package device

import (
	"context"
	"errors"
	"testing"

	"github.com/iniwex5/quectel-qmi-go/pkg/qmi"
	"github.com/yibaiba/hideck/internal/cardpolicy"
	"github.com/yibaiba/hideck/internal/volte"
)

type failingHandoffHost struct {
	volte.Host
	failure error
}

// Stop provisioning before touching hardware; the real controller retains
// the failed native session, as it does after a runtime initialization error.
func (h *failingHandoffHost) StopSoftwareIMS(string) error { return h.failure }
func (h *failingHandoffHost) AudioDevice(string) string    { return "" }
func (h *failingHandoffHost) VOICEGetAllCallInfo(context.Context, string) (*qmi.VoiceAllCallInfo, error) {
	return nil, h.failure
}

func TestNativeHandoffFailureDoesNotProjectModemVoicePolicy(t *testing.T) {
	p, port := testModemVoicePort(t)
	port.worker.Config.PhoneMode = PhoneModeVoLTE
	failure := errors.New("native call query failed")
	p.volteCtl = volte.NewControllerWithBackup(&failingHandoffHost{failure: failure}, t.TempDir())
	if err := p.volteCtl.Enable(p.Context(), port.worker.ID); !errors.Is(err, failure) {
		t.Fatal("failed native session not installed", err)
	}
	p.SetPolicyResolver(&stubPolicyResolver{pol: cardpolicy.Policy{
		ICCID: port.iccid, PhoneMode: PhoneModeModemVoice, VoWiFiEnabled: true,
	}})
	result := p.resolveAndApplyPolicy(port.worker, "test_handoff")
	if result.Applied || result.Reason != "native_volte_stop_failed" || !errors.Is(result.Err, failure) {
		t.Fatalf("handoff failure lost: %+v", result)
	}
	if port.worker.Config.PhoneMode != PhoneModeVoLTE || !port.worker.Config.VoWiFiEnabled {
		t.Fatal("failed native cleanup changed effective phone policy")
	}
	if p.volteCtl.Status(port.worker.ID).Phase == volte.PhaseIdle {
		t.Fatal("failed native cleanup discarded session")
	}
}

// handoffSaveHost installs a failed native session, then answers the handoff
// with no calls, running onCalls while the handoff waits for them.
type handoffSaveHost struct {
	failingHandoffHost
	onCalls func()
}

func (h *handoffSaveHost) VOICEGetAllCallInfo(context.Context, string) (*qmi.VoiceAllCallInfo, error) {
	if h.failure != nil {
		return nil, h.failure
	}
	if h.onCalls != nil {
		h.onCalls()
	}
	return &qmi.VoiceAllCallInfo{}, nil
}
func (h *handoffSaveHost) ReleaseIMSClients(string) error { return nil }

// hideck#132 round 3: a save while the native VoLTE handoff waits stops modem
// voice there: software IMS is not stopped and modem voice not enabled for the
// stale decision.
func TestModemVoiceHandoffStopsForSaveDuringIt(t *testing.T) {
	p, port := testModemVoicePort(t)
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: port.iccid, PhoneMode: PhoneModeModemVoice, VoWiFiEnabled: true, Revision: 1}}
	p.SetPolicyResolver(store)
	h := &handoffSaveHost{failingHandoffHost: failingHandoffHost{failure: errors.New("installs a session only")}}
	p.volteCtl = volte.NewControllerWithBackup(h, t.TempDir())
	_ = p.volteCtl.Enable(p.Context(), port.worker.ID) // a native session to hand off
	h.failure = nil
	h.onCalls = func() { store.save(store.pol) }
	owner := capturePolicyOwner(port.worker, p.policyTransitionFor(port.worker.ID))

	err := p.reconcileModemVoice(port.worker, policyDecision{owner: owner, revision: 1})

	if !errors.Is(err, errPolicyRevisionChanged) {
		t.Fatalf("reconcile = %v; want it stopped for the save during the handoff", err)
	}
	if phase := p.modemVoiceCtl.DeviceStatus(port.worker.ID)["phase"]; phase != "idle" {
		t.Fatalf("modem voice phase = %v; want not enabled for the stale decision", phase)
	}
}
