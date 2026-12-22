package device

import (
	"context"
	"testing"

	"github.com/yibaiba/hideck/internal/cardpolicy"
	"github.com/yibaiba/hideck/internal/modemvoice/host"
)

// Keep the scheduler from contacting a modem and inspect the decision before
// and after the switch releases its token.
func TestFinalizeNativeStartWaitsForSwitchEnd(t *testing.T) {
	p, w, _ := switchFinalizePool(t)
	p.SetPolicyResolver(&revisionResolver{pol: cardpolicy.Policy{
		ICCID: switchNewCard, PhoneMode: PhoneModeVoLTE, VoWiFiEnabled: true, Revision: 1,
	}})
	release := p.beginNativeVoLTETransition(w.ID)
	defer release()
	defer p.cancel()
	scheduled := func() *nativeVoLTEStart {
		p.nativeVoLTEScheduleMu.Lock()
		defer p.nativeVoLTEScheduleMu.Unlock()
		return p.nativeVoLTEScheduled[w.ID]
	}
	token := p.handleESIMSwitchBefore(w.ID, switchNewCard)
	s, ok := p.resolvePostSwitchSnapshotIfToken(w.ID, token)
	if !ok {
		t.Fatal("switch not registered")
	}
	r, err := p.switchRecoveryFor(w, s)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := r.confirmTarget()
	if err != nil {
		t.Fatal(err)
	}
	res := p.applySwitchPolicy(owner, token)
	if !res.Applied || !p.IsESIMSwitching(w.ID) {
		t.Fatalf("unexpected policy result %+v", res)
	}
	if scheduled() != nil {
		t.Fatal("native start registered during switch")
	}
	d := policyDecision{owner: owner, revision: res.revision}
	if err := r.finishRevision(d, res.recoverVoWiFi); err != nil {
		t.Fatal(err)
	}
	start := scheduled()
	if p.IsESIMSwitching(w.ID) || start == nil || start.decision == nil || *start.decision != d {
		t.Fatal("confirmed VoLTE decision was not registered on switch completion")
	}
}

func TestFinalizeModemVoiceWaitsForSwitchEnd(t *testing.T) {
	p, w, _ := switchFinalizePool(t)
	p.SetPolicyResolver(&revisionResolver{pol: cardpolicy.Policy{
		ICCID: switchNewCard, PhoneMode: PhoneModeModemVoice, VoWiFiEnabled: true, Revision: 1,
	}})
	var switching []bool
	p.modemVoiceCtl = host.New(host.Options{
		Identity: func(id string) string {
			switching = append(switching, p.IsESIMSwitching(id))
			return id
		},
		Prepare: func(context.Context, string) (*host.Resources, error) { return nil, host.ErrPrepareStale },
	})
	token := p.handleESIMSwitchBefore(w.ID, switchNewCard)
	p.handleESIMSwitchAfter(w.ID, token)
	if len(switching) != 1 || switching[0] {
		t.Fatalf("switch flags at modem voice start = %v, want [false]", switching)
	}
}
