package device

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/cardpolicy"
	"github.com/yibaiba/hideck/internal/config"
)

const (
	switchOldCard = "8986000000000000001"
	switchNewCard = "8986000000000000002"
)

type finalIdentityBackend struct {
	*esimSwitchRestoreBackendStub
	afterRead  func()
	onModeRead func()
	onlineErr  error
	readErr    error
}

func (b *finalIdentityBackend) GetIMSILive(ctx context.Context) (string, error) {
	if b.afterRead != nil {
		f := b.afterRead
		b.afterRead = nil
		f()
	}
	return b.liveIMSI, b.readErr
}

func (b *finalIdentityBackend) GetOperatingMode(ctx context.Context) (backend.OperatingMode, error) {
	if b.onModeRead != nil {
		b.onModeRead()
	}
	return b.esimSwitchRestoreBackendStub.GetOperatingMode(ctx)
}

func (b *finalIdentityBackend) SetOperatingMode(ctx context.Context, mode backend.OperatingMode) error {
	if err := b.esimSwitchRestoreBackendStub.SetOperatingMode(ctx, mode); err != nil {
		return err
	}
	if mode == backend.ModeOnline {
		return b.onlineErr
	}
	return nil
}

func switchFinalizePool(t *testing.T) (*Pool, *Worker, *finalIdentityBackend) {
	t.Helper()
	withFastPostSwitchIdentityPolling(t)
	delays := postSwitchIdentityRetryDelays
	postSwitchIdentityRetryDelays = nil
	t.Cleanup(func() { postSwitchIdentityRetryDelays = delays })
	p := NewPool(&config.Config{})
	t.Cleanup(p.cancel)
	be := &finalIdentityBackend{esimSwitchRestoreBackendStub: &esimSwitchRestoreBackendStub{
		mode: backend.BackendQMI, getMode: backend.ModeOnline, liveICCID: switchNewCard, liveIMSI: "460001234567890"}}
	w := &Worker{ID: "dev", Config: config.DeviceConfig{ID: "dev"}, Backend: be, Pool: p}
	w.state.Identity.ICCID = switchOldCard
	w.state.Identity.IMSI = "460011234567890"
	p.workers[w.ID] = w
	p.SetPolicyResolver(&revisionResolver{pol: cardpolicy.Policy{ICCID: switchNewCard, AirplaneEnabled: true, Revision: 1}})
	return p, w, be
}

func TestFinalizeNewFlightPolicyNeverGoesOnline(t *testing.T) {
	p, w, be := switchFinalizePool(t)
	w.Config.ESIMSwitch.RadioCycle = true
	token := p.handleESIMSwitchBefore(w.ID, switchNewCard)
	p.handleESIMSwitchAfter(w.ID, token)
	if !w.Config.AirplaneEnabled || hasOperatingMode(be.setCalls, backend.ModeOnline) {
		t.Fatalf("flight=%v modes=%v", w.Config.AirplaneEnabled, be.setCalls)
	}
}

func TestFinalizeFailureDoesNotPublishSnapshotOnChangedCard(t *testing.T) {
	p, w, be := switchFinalizePool(t)
	token := p.handleESIMSwitchBefore(w.ID, switchNewCard)
	p.handleESIMSwitchFailedWithError(w.ID, token, context.DeadlineExceeded)
	if w.CurrentICCID() == switchOldCard || hasOperatingMode(be.setCalls, backend.ModeOnline) || !w.cellularRadioIsSuppressed() {
		t.Fatalf("restored old card or enabled radio: modes=%v", be.setCalls)
	}
}

func TestFinalizeLateIdentityCannotOverwriteNextSwitch(t *testing.T) {
	p, w, be := switchFinalizePool(t)
	token := p.handleESIMSwitchBefore(w.ID, switchNewCard)
	var next uint64
	be.afterRead = func() { next = p.handleESIMSwitchBefore(w.ID, switchOldCard) }
	p.handleESIMSwitchAfter(w.ID, token)
	if next == 0 || !p.isLatestSwitchToken(w.ID, next) || currentSIMOwnership(w).iccid != "" || len(be.setCalls) != 0 {
		t.Fatalf("late read accepted: next=%d modes=%v", next, be.setCalls)
	}
}

func TestFinalizeUnconfirmedIMSIReportsFailure(t *testing.T) {
	p, w, be := switchFinalizePool(t)
	be.readErr = errors.New("UIM unavailable")
	watch, stop := p.watchESIMSwitches(w.ID)
	defer stop()
	token := p.handleESIMSwitchBefore(w.ID, switchNewCard)
	p.handleESIMSwitchAfter(w.ID, token)
	_, _, err := p.esimSwitchResult(w.ID, watch, token)
	if !errors.Is(err, be.readErr) || w.state.Identity.Ready || hasOperatingMode(be.setCalls, backend.ModeOnline) {
		t.Fatalf("err=%v ready=%v modes=%v", err, w.state.Identity.Ready, be.setCalls)
	}
}

func TestFinalizeTimeoutAfterPolicyIsNotSuccess(t *testing.T) {
	p, w, _ := switchFinalizePool(t)
	watch, stop := p.watchESIMSwitches(w.ID)
	defer stop()
	snap := p.beginESIMSwitch(w.ID, switchNewCard)
	p.setESIMSwitchPolicyPendingIfToken(w.ID, snap.SwitchToken, false)
	p.guardESIMSwitchTimeout(w.ID, snap.CapturedAt, time.Millisecond, time.Millisecond)
	if _, _, err := p.esimSwitchResult(w.ID, watch, snap.SwitchToken); err == nil {
		t.Fatal("expired finalize reported success")
	}
}

func TestFinalizeLatestPolicyWinsDuringSIMAuth(t *testing.T) {
	p, w, be := switchFinalizePool(t)
	withFastPostSwitchSIMAuthRecovery(t)
	be.liveIMSI = "234150123456789" // Software IMS is supported on this carrier.
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: switchNewCard, VoWiFiEnabled: true, PhoneMode: PhoneModeWiFi, Revision: 1}}
	p.SetPolicyResolver(store)
	started, release, done := make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
	be.resolveStarted, be.resolveRelease = started, release
	watch, stop := p.watchESIMSwitches(w.ID)
	defer stop()
	be.resolvedSIMAuthAID = "A0000000871002FFFFFFFF8903020000"
	be.resolvedSIMAuthSrc = "qmi_card_status"
	token := p.handleESIMSwitchBefore(w.ID, switchNewCard)
	go func() { defer close(done); p.handleESIMSwitchAfter(w.ID, token) }()
	select {
	case <-started:
	case <-done:
		_, _, err := p.esimSwitchResult(w.ID, watch, token)
		t.Fatalf("no SIM auth attempt: %v, enabled=%v", err, w.Config.VoWiFiEnabled)
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("SIM auth stalled")
	}
	err := p.WithCardPolicyCommit(switchNewCard, func() error {
		store.save(cardpolicy.Policy{ICCID: switchNewCard, AirplaneEnabled: true, PhoneMode: PhoneModeWiFi})
		return nil
	})
	close(release)
	if err != nil {
		t.Fatal(err)
	}
	<-done
	if w.Config.VoWiFiEnabled || !w.Config.AirplaneEnabled || p.voWiFiHost().HasDesiredRecoverState(w.ID) {
		t.Fatal("late SIM auth overrode the new policy")
	}
}

func TestFinalizeFailedSwitchProtectsFlippedLebara(t *testing.T) {
	p, w, be := switchFinalizePool(t)
	w.state.Identity.IMSI = "234870000000001"
	be.liveICCID, be.liveIMSI = switchOldCard, "204040000000001"
	be.getMode = backend.ModeLowPower
	p.SetPolicyResolver(&revisionResolver{pol: cardpolicy.Policy{ICCID: switchOldCard, NetworkEnabled: true, Revision: 1}})
	token := p.handleESIMSwitchBefore(w.ID, switchNewCard)
	p.handleESIMSwitchFailed(w.ID, token)
	if !w.cellularRadioIsSuppressed() || hasOperatingMode(be.setCalls, backend.ModeOnline) || w.Config.NetworkEnabled {
		t.Fatalf("flipped Lebara went online: modes=%v", be.setCalls)
	}
}

func TestFinalizePolicyRejectsIMSIChangeDuringRead(t *testing.T) {
	p, w, be := switchFinalizePool(t)
	be.getMode = backend.ModeLowPower
	store := &revisionResolver{pol: cardpolicy.Policy{ICCID: switchNewCard, Revision: 1}}
	p.SetPolicyResolver(store)
	store.onRead = func(n int) {
		if n != 2 {
			return
		}
		w.cacheMu.Lock()
		w.state.Identity.IMSI = "204040000000001"
		w.cacheMu.Unlock()
	}
	watch, stop := p.watchESIMSwitches(w.ID)
	defer stop()
	token := p.handleESIMSwitchBefore(w.ID, switchNewCard)
	p.handleESIMSwitchAfter(w.ID, token)
	_, _, err := p.esimSwitchResult(w.ID, watch, token)
	if !errors.Is(err, errPolicyOwnerChanged) || hasOperatingMode(be.setCalls, backend.ModeOnline) {
		t.Fatalf("err=%v modes=%v", err, be.setCalls)
	}
}

func TestFinalizeReplacedWorkerCannotAcceptDelayedCommand(t *testing.T) {
	p, w, _ := switchFinalizePool(t)
	p.workers[w.ID] = &Worker{ID: w.ID}
	err := p.SwitchWorkerProfileAndWait(context.Background(), w, ProfileTarget{ICCID: switchNewCard})
	if !errors.Is(err, errPolicyOwnerChanged) {
		t.Fatalf("replacement received switch command: %v", err)
	}
}

func TestFinalizeIMSIFlipDuringRadioProbeStopsOnline(t *testing.T) {
	p, w, be := switchFinalizePool(t)
	be.getMode = backend.ModeLowPower
	p.SetPolicyResolver(&revisionResolver{pol: cardpolicy.Policy{ICCID: switchNewCard, Revision: 1}})
	watch, stop := p.watchESIMSwitches(w.ID)
	defer stop()
	token := p.handleESIMSwitchBefore(w.ID, switchNewCard)
	be.onModeRead = func() {
		w.cacheMu.Lock()
		if w.state.Identity.Ready {
			w.state.Identity.IMSI = "204040000000001"
		}
		w.cacheMu.Unlock()
	}
	p.handleESIMSwitchAfter(w.ID, token)
	_, _, err := p.esimSwitchResult(w.ID, watch, token)
	if !errors.Is(err, errPolicyOwnerChanged) || hasOperatingMode(be.setCalls, backend.ModeOnline) {
		t.Fatalf("err=%v modes=%v", err, be.setCalls)
	}
}

func TestFinalizeOnlineFailureReachesWaiter(t *testing.T) {
	p, w, be := switchFinalizePool(t)
	be.getMode = backend.ModeLowPower
	be.onlineErr = errors.New("modem refused online")
	p.SetPolicyResolver(&revisionResolver{pol: cardpolicy.Policy{ICCID: switchNewCard, Revision: 1}})
	watch, stop := p.watchESIMSwitches(w.ID)
	defer stop()
	token := p.handleESIMSwitchBefore(w.ID, switchNewCard)
	p.handleESIMSwitchAfter(w.ID, token)
	switching, _, err := p.esimSwitchResult(w.ID, watch, token)
	if switching || !errors.Is(err, be.onlineErr) || !hasOperatingMode(be.setCalls, backend.ModeOnline) {
		t.Fatalf("switching=%v err=%v modes=%v", switching, err, be.setCalls)
	}
}

func TestFinalizeLebaraCleanupCannotActOnLaterCard(t *testing.T) {
	p, w, be := switchFinalizePool(t)
	w.state.Identity.IMSI = "234870000000001"
	run := p.beginLebaraUKIdentityRecoverRun(w, switchOldCard, false)
	run.confirmed = capturePolicyOwner(w, p.policyTransitionFor(w.ID))
	next := p.handleESIMSwitchBefore(w.ID, switchNewCard)
	p.finishLebaraUKIdentityRecoverSuccessForRun(w, run)
	if !p.isLatestSwitchToken(w.ID, next) || len(be.setCalls) != 0 || w.Config.AirplaneEnabled {
		t.Fatalf("stale cleanup applied flight=%v modes=%v", w.Config.AirplaneEnabled, be.setCalls)
	}
}
