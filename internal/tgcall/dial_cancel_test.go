package tgcall

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/yibaiba/hideck/internal/phone"
	"github.com/yibaiba/hideck/internal/simcall"
)

type blockedCellularDial struct {
	Phone
	started  chan struct{}
	canceled chan struct{}
	release  chan struct{}
}

func (p *blockedCellularDial) DialHeadless(ctx context.Context, _, _, _ string) (*phone.HeadlessAudio, error) {
	close(p.started)
	select {
	case <-ctx.Done():
		close(p.canceled)
		return nil, ctx.Err()
	case <-p.release:
		return nil, errors.New("dial released by test cleanup")
	}
}
func TestTelegramHangupCancelsPendingCellularDial(t *testing.T) {
	for _, source := range []string{"call", "chat"} {
		t.Run(source, func(t *testing.T) { checkDialCancellation(t, source) })
	}
}

func checkDialCancellation(t *testing.T, source string) {
	config := Config{DialEnabled: true, DialDevice: simcall.DefaultDeviceID}
	fixture := newBridgeFixture(t, config)
	blocked := &blockedCellularDial{Phone: fixture.phone, started: make(chan struct{}), canceled: make(chan struct{}), release: make(chan struct{})}
	telegram := newFakeTelegram()
	bridge, err := NewBridge(BridgeOptions{Phone: blocked, Telegram: telegram, Config: func() Config { return config }})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { close(blocked.release); bridge.Close() }()
	bridge.startDial("10086")
	var call *fakeCall
	select {
	case call = <-telegram.dialed:
	case <-time.After(time.Second):
		t.Fatal("Telegram did not ring")
	}
	close(call.answered)
	select {
	case <-blocked.started:
	case <-time.After(time.Second):
		t.Fatal("cellular dial did not start")
	}
	if source == "call" {
		call.end(OutcomeRemoteHangup, nil)
	} else {
		telegram.write("/hangup")
	}
	select {
	case <-blocked.canceled:
	case <-time.After(time.Second):
		t.Fatal("Telegram ended but pending cellular dial context remains live")
	}
}
