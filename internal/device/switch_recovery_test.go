package device

import (
	"context"
	"errors"
	"testing"

	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/cardpolicy"
)

// Expose the AT capabilities without the QMI readiness method on the fixture.
type switchATReader struct {
	backend.DeviceBackend
	liveSIMIdentityReader
}

func TestSwitchATVerifiesLiveIdentityWithoutUIM(t *testing.T) {
	for _, tc := range []struct {
		name, iccid, imsi string
		radioCycle, ready bool
	}{
		{name: "online", iccid: switchNewCard, imsi: "460001234567890", ready: true},
		{name: "old card during radio cycle", iccid: switchOldCard, imsi: "460011234567890", radioCycle: true},
		{name: "missing IMSI", iccid: switchNewCard},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, w, be := switchFinalizePool(t)
			be.mode, be.liveICCID, be.liveIMSI = backend.BackendAT, tc.iccid, tc.imsi
			w.Backend = switchATReader{DeviceBackend: be, liveSIMIdentityReader: be}
			w.Config.ESIMSwitch.RadioCycle = tc.radioCycle
			p.SetPolicyResolver(&revisionResolver{pol: cardpolicy.Policy{ICCID: switchNewCard, Revision: 1}})
			watch, stop := p.watchESIMSwitches(w.ID)
			defer stop()
			token := p.handleESIMSwitchBefore(w.ID, switchNewCard)
			p.handleESIMSwitchAfter(w.ID, token)
			_, _, err := p.esimSwitchResult(w.ID, watch, token)
			if (err == nil) != tc.ready || confirmedSwitchTarget(w, switchNewCard) != tc.ready {
				t.Fatalf("identity=%+v err=%v", w.state.Identity, err)
			}
			if tc.ready && hasOperatingMode(be.setCalls, backend.ModeRFOff) || !tc.ready && hasOperatingMode(be.setCalls, backend.ModeOnline) {
				t.Fatalf("unexpected RF change: %v", be.setCalls)
			}
		})
	}
}

func failedOnlineSwitch(t *testing.T) (*Pool, *Worker, *finalIdentityBackend) {
	t.Helper()
	p, w, be := switchFinalizePool(t)
	be.getMode = backend.ModeLowPower
	be.onlineErr = errors.New("modem refused online")
	p.SetPolicyResolver(&revisionResolver{pol: cardpolicy.Policy{ICCID: switchNewCard, Revision: 1}})
	watch, stop := p.watchESIMSwitches(w.ID)
	defer stop()
	token := p.handleESIMSwitchBefore(w.ID, switchNewCard)
	p.handleESIMSwitchAfter(w.ID, token)
	_, _, err := p.esimSwitchResult(w.ID, watch, token)
	if !errors.Is(err, be.onlineErr) || !confirmedSwitchTarget(w, switchNewCard) {
		t.Fatalf("first switch failed for an unexpected reason: %v", err)
	}
	return p, w, be
}

func TestSwitchRetryOnlyRestoresPendingPolicy(t *testing.T) {
	p, w, be := failedOnlineSwitch(t)
	retry := func() error {
		return p.SwitchESIMProfileAndWait(t.Context(), w.ID, switchNewCard, "")
	}
	before := len(be.setCalls)
	if err := retry(); !errors.Is(err, be.onlineErr) || len(be.setCalls) <= before {
		t.Fatalf("failed retry err=%v modes=%v", err, be.setCalls)
	}
	be.onlineErr = nil
	before = len(be.setCalls)
	if err := retry(); err != nil || !hasOperatingMode(be.setCalls[before:], backend.ModeOnline) {
		t.Fatalf("retry err=%v modes=%v", err, be.setCalls)
	}
	before = len(be.setCalls)
	if err := retry(); err != nil || len(be.setCalls) != before {
		t.Fatalf("completed recovery ran again: err=%v modes=%v", err, be.setCalls)
	}
}

func TestSwitchRetryUsesUpdatedFlightPolicy(t *testing.T) {
	p, w, be := failedOnlineSwitch(t)
	p.SetPolicyResolver(&revisionResolver{pol: cardpolicy.Policy{ICCID: switchNewCard, Revision: 2, AirplaneEnabled: true}})
	before := len(be.setCalls)
	err := p.SwitchESIMProfileAndWait(t.Context(), w.ID, switchNewCard, "")
	if err != nil || !w.Config.AirplaneEnabled || hasOperatingMode(be.setCalls[before:], backend.ModeOnline) {
		t.Fatalf("retry err=%v modes=%v", err, be.setCalls)
	}
}

type switchPhoneReader struct {
	*finalIdentityBackend
	duringRead func()
}

func (b switchPhoneReader) GetMSISDN(context.Context) (string, error) {
	b.duringRead()
	return "+8613800138000", nil
}

func TestSwitchPhoneReadReleasesTransitionAndRejectsStaleResult(t *testing.T) {
	initDevicePhoneNumberTestDB(t)
	p, w, be := switchFinalizePool(t)
	w.state.Identity.IMEI = "865100000000012"
	var next uint64
	w.Backend = switchPhoneReader{be, func() {
		tr := p.policyTransitionFor(w.ID)
		if !tr.TryLock() {
			t.Fatal("transition locked during GetMSISDN")
		}
		tr.Unlock()
		next = p.handleESIMSwitchBefore(w.ID, switchOldCard)
	}}
	token := p.handleESIMSwitchBefore(w.ID, switchNewCard)
	p.handleESIMSwitchAfter(w.ID, token)
	if !p.isLatestSwitchToken(w.ID, next) {
		t.Fatal("phone read did not allow the next switch to take ownership")
	}
	sub := loadDeviceTestSIMSubscriptionByIMSI(t, be.liveIMSI)
	if sub.ModemPhoneNumber != "" {
		t.Fatal("stale phone read was persisted")
	}
}
