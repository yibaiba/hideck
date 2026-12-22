package device

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/cardpolicy"
)

type retryIdentityBackend struct {
	*finalIdentityBackend
	reads  int
	onRead func(int) error
}

func (b *retryIdentityBackend) GetIMSILive(context.Context) (string, error) {
	b.reads++
	return b.liveIMSI, b.onRead(b.reads)
}

type failedIdentityCase struct {
	name, before, active string
	confirmed, online    bool
}

func TestFailedSwitchRechecksLiveCardBeforeRestoringPolicy(t *testing.T) {
	for _, tc := range []failedIdentityCase{
		{"previous card", switchOldCard, switchOldCard, true, true},
		{"target after timeout", switchOldCard, switchNewCard, true, false},
		{"target without snapshot", "", switchNewCard, true, false},
		{"unknown previous card", "", switchOldCard, false, false},
		{"unrelated profile", switchOldCard, "8986000000000000003", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, tc.check)
		})
	}
}

func (tc failedIdentityCase) check(t *testing.T) {
	p, w, be := switchFinalizePool(t)
	defer p.cancel()
	postSwitchIdentityRetryDelays = []time.Duration{time.Second, 3 * time.Second}
	w.state.Identity.ICCID, w.state.Identity.Ready = tc.before, tc.before != ""
	be.liveICCID = tc.active
	ready := make(chan struct{})
	w.Backend = &retryIdentityBackend{finalIdentityBackend: be, onRead: func(n int) error {
		if n < 3 {
			return context.DeadlineExceeded
		}
		<-ready
		be.getMode = backend.ModeRFOff
		return nil
	}}
	p.SetPolicyResolver(&revisionResolver{pol: cardpolicy.Policy{ICCID: tc.active, AirplaneEnabled: !tc.online, Revision: 1}})
	watch, stop := p.watchESIMSwitches(w.ID)
	defer stop()
	token := p.handleESIMSwitchBefore(w.ID, switchNewCard)
	p.handleESIMSwitchFailedWithError(w.ID, token, context.DeadlineExceeded)
	time.Sleep(2 * time.Second)
	synctest.Wait()
	if p.IsESIMSwitching(w.ID) || !w.cellularRadioIsSuppressed() || w.state.Identity.Ready || hasOperatingMode(be.setCalls, backend.ModeOnline) {
		t.Fatalf("unconfirmed identity restored: %v", be.setCalls)
	}
	close(ready)
	time.Sleep(4 * time.Second)
	synctest.Wait()
	if p.IsESIMSwitching(w.ID) || w.state.Identity.Ready != tc.confirmed || hasOperatingMode(be.setCalls, backend.ModeOnline) != tc.online {
		t.Fatalf("ready=%t modes=%v", w.state.Identity.Ready, be.setCalls)
	}
	if tc.confirmed && (!confirmedSwitchTarget(w, tc.active) || w.Config.AirplaneEnabled == tc.online) {
		t.Fatal("confirmed profile policy was not applied")
	}
	if _, _, err := p.esimSwitchResult(w.ID, watch, token); err == nil {
		t.Fatal("late read erased the original failure")
	}
}

func TestFailedSwitchLateReadCannotReplaceNewSwitch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, w, be := switchFinalizePool(t)
		defer p.cancel()
		postSwitchIdentityRetryDelays = []time.Duration{time.Second}
		var next uint64
		w.Backend = &retryIdentityBackend{finalIdentityBackend: be, onRead: func(n int) error {
			if n == 2 {
				next = p.handleESIMSwitchBefore(w.ID, switchOldCard)
			}
			return nil
		}}
		token := p.handleESIMSwitchBefore(w.ID, switchNewCard)
		p.handleESIMSwitchFailedWithError(w.ID, token, context.DeadlineExceeded)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if next == 0 || !p.isLatestSwitchToken(w.ID, next) || w.state.Identity.Ready || hasOperatingMode(be.setCalls, backend.ModeOnline) {
			t.Fatalf("next=%d ready=%v modes=%v", next, w.state.Identity.Ready, be.setCalls)
		}
	})
}

func TestFailedSwitchRetryProtectsFlippedLebara(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, w, be := switchFinalizePool(t)
		defer p.cancel()
		postSwitchIdentityRetryDelays = []time.Duration{time.Second}
		w.state.Identity.Ready, w.state.Identity.IMSI = true, "234870000000001"
		be.liveICCID, be.liveIMSI = switchOldCard, "204040000000001"
		w.Backend = &retryIdentityBackend{finalIdentityBackend: be, onRead: func(n int) error {
			if n == 1 {
				return context.DeadlineExceeded
			}
			return nil
		}}
		p.SetPolicyResolver(&revisionResolver{pol: cardpolicy.Policy{ICCID: switchOldCard, NetworkEnabled: true, Revision: 1}})
		token := p.handleESIMSwitchBefore(w.ID, switchNewCard)
		p.handleESIMSwitchFailed(w.ID, token)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if !confirmedSwitchTarget(w, switchOldCard) || !w.cellularRadioIsSuppressed() || w.Config.NetworkEnabled || hasOperatingMode(be.setCalls, backend.ModeOnline) {
			t.Fatalf("ready=%t network=%t modes=%v", w.state.Identity.Ready, w.Config.NetworkEnabled, be.setCalls)
		}
	})
}
