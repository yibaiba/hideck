package device

import (
	"context"
	"errors"
	"github.com/yibaiba/hideck/internal/config"
	"testing"
	"time"
)

func TestVoWiFiCanceledBeforeAcceptanceStartsNothing(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	task, err := p.StartVoWiFiAsync(ctx, "dev-1", "test")
	if err != context.Canceled || task != nil {
		t.Fatalf("canceled acceptance = %v, %v", task, err)
	}
	if _, pending := p.VoWiFiStartPending("dev-1"); pending {
		t.Fatal("canceled request registered a start")
	}
}

func TestLegacyVoWiFiEnableRegistersAndDrainsPreparation(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	installBlockingVoWiFiStart(p)
	connecting, release := pausedCellularPreparation(t, p)
	result := make(chan error, 1)
	go func() { result <- p.EnableVoWiFi("dev-1") }()
	waitSignal(t, connecting, "legacy cellular preparation")
	if _, pending := p.VoWiFiStartPending("dev-1"); !pending {
		t.Fatal("legacy preparation bypassed the shared task registry")
	}
	disablePausedVoWiFiPreparation(t, p, release)
	select {
	case err := <-result:
		if !errors.Is(err, ErrVoWiFiStartSuperseded) {
			t.Fatalf("retired legacy start = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("legacy start did not retire")
	}
}

func TestVoWiFiCallPreparationCannotAdoptLaterDisable(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	generation, owned := p.voWiFiStartOwner(p.ctx, "dev")
	p.voWiFiHost().InvalidateRuntime("dev", "disable")
	task, err := p.startVoWiFiOwned(context.Background(), voWiFiStartRequest{
		deviceID: "dev", reason: "old_call", generation: generation, owned: owned, cellularCall: true,
	})
	if task != nil || !errors.Is(err, ErrVoWiFiStartSuperseded) {
		t.Fatalf("old call adopted the new generation: task=%v err=%v", task, err)
	}
}
