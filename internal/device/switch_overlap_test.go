package device

import (
	"context"
	"errors"
	"testing"

	"github.com/damonto/euicc-go/lpa"
	"github.com/yibaiba/hideck/internal/esim"
)

func TestProfileRequestsDuringResetLeaveFirstSwitchIntact(t *testing.T) {
	p, w, _ := switchFinalizePool(t)
	token := p.handleESIMSwitchBefore(w.ID, switchNewCard)
	p.markESIMSwitchPhaseIfToken(w.ID, token, esim.SwitchPhaseCardResetSettling)
	before, ok := p.finishESIMSwitch(w.ID)
	if !ok || w.ProjectDeviceStatus().ICCID != "" {
		t.Fatal("expected a pending switch with cleared identity")
	}
	_, _, _, _, onPhase := p.newLeasedESIMSwitchCallbacksForWorker(w.ID, w)
	mgr := esim.NewManagerWithChannelFactoryCallbacks(w.ID, func([]byte) (*lpa.Client, error) {
		t.Fatal("second request opened an APDU channel")
		return nil, errors.New("unexpected channel")
	}, nil, esim.ChannelFactorySwitchCallbacks{
		OnSwitchPhase: func(_ esim.SwitchOperation, token uint64, phase esim.SwitchPhase) { onPhase(token, phase) },
	})
	mgr.SetSwitchLeaseAcquirer(p.newESIMSwitchLeaseAcquirer(w.ID, w))
	ctx := context.Background()
	const aid = "A0000005591010FFFFFFFF8900000100"
	for _, request := range []func(context.Context, string, string) error{mgr.SwitchProfile, mgr.DisableProfile} {
		if err := request(ctx, switchOldCard, aid); !errors.Is(err, ErrESIMSwitching) {
			t.Fatalf("expected conflict during reset, got %v", err)
		}
	}
	// Scheduled and notification commands must stop before dispatch to the manager.
	err := p.SwitchWorkerProfileAndWait(ctx, w, ProfileTarget{ICCID: switchNewCard})
	if !errors.Is(err, ErrESIMSwitching) {
		t.Fatalf("same-target request during reset: %v", err)
	}
	after, ok := p.finishESIMSwitch(w.ID)
	if !ok || after.SwitchToken != token || after.Phase != before.Phase || after.IdentityGeneration != before.IdentityGeneration || p.DeviceOwnershipEpoch(w.ID) != before.Epoch {
		t.Fatalf("rejected request changed the active switch: %+v", after)
	}
	p.handleESIMSwitchAfter(w.ID, token)
	if p.IsESIMSwitching(w.ID) || !confirmedSwitchTarget(w, switchNewCard) {
		t.Fatal("first switch failed to finish")
	}
	release, err := p.newESIMSwitchLeaseAcquirer(w.ID, w)(esim.SwitchOperationEnableProfile, switchOldCard)
	if err != nil {
		t.Fatal(err)
	}
	release()
}
