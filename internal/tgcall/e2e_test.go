package tgcall

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/tg"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/yibaiba/hideck/internal/phone"
	"github.com/yibaiba/hideck/internal/simcall"
	"github.com/yibaiba/hideck/internal/tgcall/calls"
	"github.com/yibaiba/hideck/internal/tgcall/calls/callstest"
)

const (
	forwarderUserID = 5001
	contactUserID   = 6002
)

// loopbackTelegram is the forwarder's Telegram account with the real call
// engine underneath, talking to an in-memory Telegram instead of the network.
type loopbackTelegram struct {
	client *calls.Client
	*fakeTelegram
}

func (l *loopbackTelegram) Dial(ctx context.Context) (Call, error) {
	call, err := l.client.Dial(ctx, &tg.InputUser{UserID: contactUserID, AccessHash: 1})
	if err != nil {
		return nil, err
	}
	active, err := newAccountCall(call)
	if err != nil {
		return nil, err
	}
	go active.run()
	return active, nil
}

// contact is the person who gets called: it picks up, says a 1 kHz tone and
// listens, all through its own Opus encoder and decoder.
type contact struct {
	mu     sync.Mutex
	call   *calls.Call
	frames [][]int16
	stop   chan struct{}
}

func (c *contact) heard(match func([]int16) bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, frame := range c.frames {
		if match(frame) {
			return true
		}
	}
	return false
}

func (c *contact) answer(t *testing.T, ctx context.Context, incoming *calls.IncomingCall) {
	call, conn, err := incoming.Accept(ctx)
	if err != nil {
		t.Errorf("the contact could not accept the call: %v", err)
		return
	}
	c.mu.Lock()
	c.call = call
	c.mu.Unlock()
	conn.OnAudioTrack(func(track *webrtc.TrackRemote) {
		go func() {
			decoder, err := newVoiceDecoder()
			if err != nil {
				return
			}
			for {
				packet, _, err := track.ReadRTP()
				if err != nil {
					return
				}
				frames := decoder.Accept(packet.SequenceNumber, packet.Payload)
				c.mu.Lock()
				c.frames = append(c.frames, frames...)
				c.mu.Unlock()
			}
		}()
	})
	conn.OnConnected(func() {
		go func() {
			encoder, err := newVoiceEncoder()
			if err != nil {
				return
			}
			ticker := time.NewTicker(20 * time.Millisecond)
			defer ticker.Stop()
			var sequence uint16
			var timestamp uint32
			for {
				select {
				case <-c.stop:
					return
				case <-conn.Done():
					return
				case <-ticker.C:
				}
				payload, err := encoder.Encode(tone(1000))
				if err != nil {
					return
				}
				sequence++
				timestamp += opusTimestampStep
				_ = conn.AudioTrack().WriteRTP(&rtp.Packet{
					Header:  rtp.Header{Version: 2, PayloadType: 111, SequenceNumber: sequence, Timestamp: timestamp},
					Payload: payload,
				})
			}
		}()
	})
}

// loopbackFixture is everything short of Telegram's servers: the simulated
// cellular side, the phone service, the bridge, the call engine with Opus over
// SRTP, and a second call client playing the person who is called.
type loopbackFixture struct {
	ctx      context.Context
	server   *callstest.Server
	gateway  *simcall.Gateway
	service  *phone.Service
	telegram *loopbackTelegram
	bridge   *Bridge
	person   *contact
}

func newLoopbackFixture(t *testing.T, config Config) *loopbackFixture {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	server := callstest.NewServer()
	options := calls.Options{IncludeLoopback: true, STUNServers: []string{}}

	forwarderDispatcher := tg.NewUpdateDispatcher()
	forwarder := calls.NewClient(tg.NewClient(server.Account(ctx, forwarderUserID, func(update tg.UpdateClass) {
		_ = forwarderDispatcher.Handle(ctx, &tg.UpdateShort{Update: update})
	})), options)
	forwarder.Register(forwarderDispatcher)

	person := &contact{stop: make(chan struct{})}
	t.Cleanup(func() { close(person.stop) })
	contactDispatcher := tg.NewUpdateDispatcher()
	contactClient := calls.NewClient(tg.NewClient(server.Account(ctx, contactUserID, func(update tg.UpdateClass) {
		_ = contactDispatcher.Handle(ctx, &tg.UpdateShort{Update: update})
	})), options)
	contactClient.Register(contactDispatcher)
	contactClient.OnIncoming(func(incoming *calls.IncomingCall) { go person.answer(t, ctx, incoming) })

	gateway := simcall.New(nil)
	gateway.SetEnabled(true)
	service, err := phone.NewService(phone.ServiceOptions{
		Gateway: gateway, RecordingDir: t.TempDir(), WebRTCUDPAddress: "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	telegram := &loopbackTelegram{client: forwarder, fakeTelegram: newFakeTelegram()}
	bridge, err := NewBridge(BridgeOptions{
		Phone: service, Telegram: telegram, Config: func() Config { return config },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		bridge.Close()
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer closeCancel()
		_ = service.Close(closeCtx)
		gateway.Close()
	})
	return &loopbackFixture{
		ctx: ctx, server: server, gateway: gateway, service: service, telegram: telegram, bridge: bridge, person: person,
	}
}

// The whole path short of Telegram's servers: a simulated cellular call, the
// phone service, the forwarder, the call engine with Opus over SRTP, and a
// second call client playing the person who is called.
func TestForwardedCallCarriesVoiceEndToEnd(t *testing.T) {
	fixture := newLoopbackFixture(t, forwardAll)
	ctx, server, gateway, service := fixture.ctx, fixture.server, fixture.gateway, fixture.service
	telegram, bridge, person := fixture.telegram, fixture.bridge, fixture.person

	status, err := gateway.Start(simcall.Request{Caller: "13800138000"})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, 20*time.Second, "the cellular call to be answered once the contact picked up", func() bool {
		view, _ := service.CallSnapshot(status.CallID)
		return view.Status == phone.StatusConnected
	})

	// Caller -> contact: the simulator's chime, through PCMU, Opus and SRTP.
	eventually(t, 10*time.Second, "the caller's chime at the contact", func() bool {
		return person.heard(func(frame []int16) bool { return level(frame, 523.25) > 1000 })
	})
	// Contact -> caller: the 1 kHz tone arrives at the simulated far end...
	eventually(t, 10*time.Second, "the contact's voice at the caller", func() bool {
		current, _ := gateway.Call(status.CallID)
		return current.FramesReceived > 25 && current.PeakLevel > 4000
	})
	// ...and its echo comes all the way back to the contact.
	eventually(t, 10*time.Second, "the echo of the contact's own voice", func() bool {
		return person.heard(func(frame []int16) bool { return level(frame, 1000) > 1000 })
	})

	// A digit typed in the chat is played to the caller.
	telegram.write("5")
	eventually(t, 3*time.Second, "the digit at the caller", func() bool {
		current, _ := gateway.Call(status.CallID)
		return current.Digits == "5"
	})

	// The contact hangs up on Telegram: the cellular call ends.
	person.mu.Lock()
	contactCall := person.call
	person.mu.Unlock()
	if err := contactCall.Discard(ctx, calls.EndHangup); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "the cellular call to end", func() bool {
		current, _ := gateway.Call(status.CallID)
		return current.State == "ended" && current.EndReason == "local_hangup"
	})
	eventually(t, 5*time.Second, "the forward to finish", func() bool {
		active, last := bridge.Status()
		return active == nil && last != nil && last.Outcome == ResultCompleted
	})
	if active := server.ActiveCalls(); len(active) != 0 {
		t.Fatalf("Telegram calls left open: %v", active)
	}
}

// The same path the other way: the contact asks for a number in the chat,
// picks up the Telegram call that confirms it, and talks to the far end the
// simulated device dialed.
func TestDialedCallCarriesVoiceEndToEnd(t *testing.T) {
	fixture := newLoopbackFixture(t, dialAll)
	fixture.gateway.OutboundAnswerDelay = 1500 * time.Millisecond
	gateway, person := fixture.gateway, fixture.person

	fixture.telegram.write("/call 10086")
	var callID string
	eventually(t, 20*time.Second, "the number to be dialed once the contact picked up", func() bool {
		active, _ := fixture.bridge.Status()
		if active == nil || active.CallID == "" {
			return false
		}
		callID = active.CallID
		return true
	})
	if dialed, ok := gateway.Call(callID); !ok || dialed.Direction != "outbound" || dialed.Callee != "10086" {
		t.Fatalf("dialed call = %+v (found %v)", dialed, ok)
	}
	// The ringback tone reaches the contact before the far end picks up.
	eventually(t, 10*time.Second, "the ringback tone at the contact", func() bool {
		return person.heard(func(frame []int16) bool { return level(frame, 450) > 1000 })
	})
	eventually(t, 10*time.Second, "the far end to pick up", func() bool {
		active, _ := fixture.bridge.Status()
		return active != nil && active.State == ForwardConnected
	})
	// Far end -> contact: the chime. Contact -> far end: the 1 kHz tone, and
	// its echo all the way back.
	eventually(t, 10*time.Second, "the far end's chime at the contact", func() bool {
		return person.heard(func(frame []int16) bool { return level(frame, 523.25) > 1000 })
	})
	eventually(t, 10*time.Second, "the contact's voice at the far end", func() bool {
		current, _ := gateway.Call(callID)
		return current.FramesReceived > 25 && current.PeakLevel > 4000
	})
	eventually(t, 10*time.Second, "the echo of the contact's own voice", func() bool {
		return person.heard(func(frame []int16) bool { return level(frame, 1000) > 1000 })
	})
	fixture.telegram.write("9")
	eventually(t, 3*time.Second, "the digit at the far end", func() bool {
		current, _ := gateway.Call(callID)
		return current.Digits == "9"
	})

	// The far end hangs up: the Telegram call ends with it.
	if err := gateway.RemoteHangup(callID); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "the call to finish", func() bool {
		active, last := fixture.bridge.Status()
		return active == nil && last != nil && last.Outcome == ResultCompleted && last.Direction == DirectionOutbound
	})
	eventually(t, 5*time.Second, "the Telegram call to be closed", func() bool {
		return len(fixture.server.ActiveCalls()) == 0
	})
}
