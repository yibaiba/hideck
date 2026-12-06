package device

import (
	"context"
	"errors"
	"github.com/yibaiba/hideck/internal/config"
	"testing"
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
