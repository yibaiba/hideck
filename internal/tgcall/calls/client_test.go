package calls_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/tg"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/yibaiba/hideck/internal/tgcall/calls"
	"github.com/yibaiba/hideck/internal/tgcall/calls/callstest"
)

const (
	callerID = 1001
	calleeID = 2002
)

type party struct {
	client *calls.Client
}

// newParty connects one account to the test server. Both parties run on this
// host, so loopback candidates are enough and no STUN server is asked.
func newParty(t *testing.T, ctx context.Context, server *callstest.Server, userID int64) *party {
	t.Helper()
	dispatcher := tg.NewUpdateDispatcher()
	invoker := server.Account(ctx, userID, func(update tg.UpdateClass) {
		_ = dispatcher.Handle(ctx, &tg.UpdateShort{Update: update})
	})
	client := calls.NewClient(tg.NewClient(invoker), calls.Options{
		IncludeLoopback: true, STUNServers: []string{}, SignalingResendAfter: 300 * time.Millisecond,
	})
	client.Register(dispatcher)
	return &party{client: client}
}

func callee() tg.InputUserClass { return &tg.InputUser{UserID: calleeID, AccessHash: 1} }

func waitClosed(t *testing.T, channel <-chan struct{}, timeout time.Duration, what string) {
	t.Helper()
	select {
	case <-channel:
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// sendTone writes Opus-shaped RTP until stop is closed. The payload is not
// decoded by anyone here; the test is about the path, not the codec.
func sendTone(conn *calls.Conn, marker byte, stop <-chan struct{}) {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	var sequence uint16
	var timestamp uint32
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
		}
		sequence++
		timestamp += 960
		_ = conn.AudioTrack().WriteRTP(&rtp.Packet{
			Header:  rtp.Header{Version: 2, PayloadType: 111, SequenceNumber: sequence, Timestamp: timestamp},
			Payload: []byte{marker, marker, marker, marker},
		})
	}
}

func expectAudio(conn *calls.Conn, marker byte) <-chan struct{} {
	received := make(chan struct{})
	var once sync.Once
	conn.OnAudioTrack(func(track *webrtc.TrackRemote) {
		go func() {
			for {
				packet, _, err := track.ReadRTP()
				if err != nil {
					return
				}
				if len(packet.Payload) == 4 && packet.Payload[0] == marker {
					once.Do(func() { close(received) })
				}
			}
		}()
	})
	return received
}

func TestCallConnectsAndCarriesAudioBothWays(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := callstest.NewServer()
	caller, answerer := newParty(t, ctx, server, callerID), newParty(t, ctx, server, calleeID)

	type accepted struct {
		call *calls.Call
		conn *calls.Conn
		err  error
	}
	incoming := make(chan accepted, 1)
	answererHeard := make(chan (<-chan struct{}), 1)
	answerer.client.OnIncoming(func(request *calls.IncomingCall) {
		if request.UserID() != callerID {
			t.Errorf("incoming call from %d, want %d", request.UserID(), callerID)
		}
		go func() {
			call, conn, err := request.Accept(ctx)
			if err == nil {
				answererHeard <- expectAudio(conn, 0xAA)
			}
			incoming <- accepted{call: call, conn: conn, err: err}
		}()
	})

	call, err := caller.client.Dial(ctx, callee())
	if err != nil {
		t.Fatal(err)
	}
	waitClosed(t, call.Ringing(), 5*time.Second, "the callee's device to ring")
	if _, err := caller.client.Dial(ctx, callee()); !errors.Is(err, calls.ErrBusy) {
		t.Fatalf("a second call while one is active returned %v, want ErrBusy", err)
	}

	conn, err := call.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	callerHeard := expectAudio(conn, 0xBB)
	callerUp := make(chan struct{})
	conn.OnConnected(func() { close(callerUp) })

	remote := <-incoming
	if remote.err != nil {
		t.Fatalf("accept: %v", remote.err)
	}
	answererUp := make(chan struct{})
	remote.conn.OnConnected(func() { close(answererUp) })
	waitClosed(t, callerUp, 20*time.Second, "the caller's media path")
	waitClosed(t, answererUp, 20*time.Second, "the callee's media path")

	stop := make(chan struct{})
	defer close(stop)
	go sendTone(conn, 0xAA, stop)
	go sendTone(remote.conn, 0xBB, stop)
	waitClosed(t, <-answererHeard, 10*time.Second, "the caller's audio at the callee")
	waitClosed(t, callerHeard, 10*time.Second, "the callee's audio at the caller")

	// The caller hangs up: the callee learns why, and Telegram holds no call.
	if err := call.Discard(ctx, calls.EndHangup); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, remote.call.Ended(), 5*time.Second, "the callee to see the hangup")
	if reason, fromPeer := remote.call.EndReason(); reason != calls.EndHangup || !fromPeer {
		t.Fatalf("callee saw end reason %v (from peer: %v)", reason, fromPeer)
	}
	if reason, fromPeer := call.EndReason(); reason != calls.EndHangup || fromPeer {
		t.Fatalf("caller recorded end reason %v (from peer: %v)", reason, fromPeer)
	}
	waitClosed(t, conn.Done(), 5*time.Second, "the caller's transport to close")
	waitClosed(t, remote.conn.Done(), 5*time.Second, "the callee's transport to close")
	if active := server.ActiveCalls(); len(active) != 0 {
		t.Fatalf("calls left on the server: %v", active)
	}
	if caller.client.Active() != nil || answerer.client.Active() != nil {
		t.Fatal("a client still holds the ended call")
	}
}

func TestDeclinedCallReportsBusy(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := callstest.NewServer()
	caller, answerer := newParty(t, ctx, server, callerID), newParty(t, ctx, server, calleeID)
	answerer.client.OnIncoming(func(request *calls.IncomingCall) {
		go func() { _ = request.Reject(ctx) }()
	})

	call, err := caller.client.Dial(ctx, callee())
	if err != nil {
		t.Fatal(err)
	}
	_, err = call.Wait(ctx)
	var ended *calls.EndedError
	if !errors.As(err, &ended) || ended.Reason != calls.EndBusy || !ended.Remote {
		t.Fatalf("declined call returned %v, want a remote busy ending", err)
	}
	if caller.client.Active() != nil {
		t.Fatal("the caller still holds the declined call")
	}
	// The line is free again.
	next, err := caller.client.Dial(ctx, callee())
	if err != nil {
		t.Fatalf("dial after a declined call: %v", err)
	}
	_ = next.Discard(ctx, calls.EndMissed)
}

func TestUnansweredCallCanBeCancelledAndTimesOutRemotely(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := callstest.NewServer()
	caller := newParty(t, ctx, server, callerID)
	newParty(t, ctx, server, calleeID) // rings, never answers

	// Waiting can stop without ending the call: it keeps ringing.
	call, err := caller.client.Dial(ctx, callee())
	if err != nil {
		t.Fatal(err)
	}
	short, stop := context.WithTimeout(ctx, 50*time.Millisecond)
	_, err = call.Wait(short)
	stop()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Wait returned %v, want the deadline", err)
	}
	if len(server.ActiveCalls()) != 1 {
		t.Fatal("the call must keep ringing after Wait gave up")
	}
	if err := call.Discard(ctx, calls.EndMissed); err != nil {
		t.Fatal(err)
	}
	if len(server.ActiveCalls()) != 0 {
		t.Fatal("the cancelled call still rings")
	}
	if err := call.Discard(ctx, calls.EndMissed); err != nil {
		t.Fatalf("ending an ended call must be harmless, got %v", err)
	}

	// Telegram gives up on its own when nobody answers.
	call, err = caller.client.Dial(ctx, callee())
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(50 * time.Millisecond)
		server.EndCall(call.ID(), &tg.PhoneCallDiscardReasonMissed{})
	}()
	_, err = call.Wait(ctx)
	var ended *calls.EndedError
	if !errors.As(err, &ended) || ended.Reason != calls.EndMissed || !ended.Remote {
		t.Fatalf("timed-out call returned %v, want a remote missed ending", err)
	}
}

func TestUpdatesOfAnotherCallDoNotEndTheActiveOne(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := callstest.NewServer()
	caller := newParty(t, ctx, server, callerID)
	newParty(t, ctx, server, calleeID)

	call, err := caller.client.Dial(ctx, callee())
	if err != nil {
		t.Fatal(err)
	}
	stale := &tg.UpdatePhoneCall{PhoneCall: &tg.PhoneCallDiscarded{ID: call.ID() + 99, Reason: &tg.PhoneCallDiscardReasonHangup{}}}
	if err := caller.client.Handle(ctx, stale); err != nil {
		t.Fatal(err)
	}
	select {
	case <-call.Ended():
		t.Fatal("a discard of another call ended the active one")
	case <-time.After(100 * time.Millisecond):
	}
	_ = call.Discard(ctx, calls.EndMissed)
}

func TestCallWithoutDirectPathOrRelayIsRefused(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := callstest.NewServer()
	server.P2PDenied = true
	caller, answerer := newParty(t, ctx, server, callerID), newParty(t, ctx, server, calleeID)
	answerer.client.OnIncoming(func(request *calls.IncomingCall) {
		go func() { _, _, _ = request.Accept(ctx) }()
	})

	call, err := caller.client.Dial(ctx, callee())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := call.Wait(ctx); !errors.Is(err, calls.ErrNoRelay) {
		t.Fatalf("Wait returned %v, want ErrNoRelay", err)
	}
	waitClosed(t, call.Ended(), 5*time.Second, "the refused call to end")
	deadline := time.Now().Add(5 * time.Second)
	for len(server.ActiveCalls()) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the refused call was left ringing on the server")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A Telegram client drops the signaling that reaches it before its side of
// the call is set up. The call must still connect, by sending it again.
func TestCallConnectsWhenTheFirstSignalingIsLost(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := callstest.NewServer()
	server.LoseSignals = 3 // each side's setup, offer and first candidate
	caller, answerer := newParty(t, ctx, server, callerID), newParty(t, ctx, server, calleeID)

	accepted := make(chan *calls.Conn, 1)
	answerer.client.OnIncoming(func(request *calls.IncomingCall) {
		go func() {
			_, conn, err := request.Accept(ctx)
			if err != nil {
				t.Errorf("accept: %v", err)
				return
			}
			accepted <- conn
		}()
	})
	call, err := caller.client.Dial(ctx, callee())
	if err != nil {
		t.Fatal(err)
	}
	conn, err := call.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	callerHeard := expectAudio(conn, 0xBB)
	callerUp := make(chan struct{})
	conn.OnConnected(func() { close(callerUp) })
	remote := <-accepted
	answererHeard := expectAudio(remote, 0xAA)
	waitClosed(t, callerUp, 20*time.Second, "the media path after the lost signaling was repeated")

	stop := make(chan struct{})
	defer close(stop)
	go sendTone(conn, 0xAA, stop)
	go sendTone(remote, 0xBB, stop)
	waitClosed(t, answererHeard, 10*time.Second, "the caller's audio at the callee")
	waitClosed(t, callerHeard, 10*time.Second, "the callee's audio at the caller")
	_ = call.Discard(ctx, calls.EndHangup)
}

// The answer to phone.requestCall and the updates about the call travel
// separately. A callee that picks up at once must not be missed because its
// update was handled before the caller knew the ID of its own call.
func TestAcceptanceThatOvertakesTheRequestAnswerIsNotLost(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := callstest.NewServer()
	server.HoldRequest = 300 * time.Millisecond
	caller, answerer := newParty(t, ctx, server, callerID), newParty(t, ctx, server, calleeID)
	answerer.client.OnIncoming(func(request *calls.IncomingCall) {
		go func() { _, _, _ = request.Accept(ctx) }()
	})

	call, err := caller.client.Dial(ctx, callee())
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	conn, err := call.Wait(waitCtx)
	if err != nil {
		t.Fatalf("the acceptance was lost: %v", err)
	}
	up := make(chan struct{})
	conn.OnConnected(func() { close(up) })
	waitClosed(t, up, 20*time.Second, "the media path")
	_ = call.Discard(ctx, calls.EndHangup)
}
