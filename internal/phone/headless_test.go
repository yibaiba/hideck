package phone

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/pion/rtp"
)

const headlessTestOwner = "hideck-test-bridge"

func newHeadlessTestService(t *testing.T, gateway *fakeVoiceGateway) *Service {
	t.Helper()
	service, err := NewService(ServiceOptions{
		Gateway: gateway, Store: newMemoryCallStore(), RecordingDir: t.TempDir(),
		WebRTCUDPAddress: "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = service.Close(ctx)
	})
	return service
}

func listenFarEnd(t *testing.T) *net.UDPConn {
	t.Helper()
	target, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = target.Close() })
	return target
}

func farEndOffer(target *net.UDPConn) string {
	return fmt.Sprintf("v=0\r\nc=IN IP4 127.0.0.1\r\nm=audio %d RTP/AVP 0\r\n", target.LocalAddr().(*net.UDPAddr).Port)
}

func TestAnswerHeadlessBridgesPCMBothWays(t *testing.T) {
	target := listenFarEnd(t)
	gateway := newFakeVoiceGateway()
	service := newHeadlessTestService(t, gateway)
	gateway.emitIncoming(voicehost.IncomingCall{
		DeviceID: "dev-1", CallID: "bridge-1", Caller: "10010", ReceivedAt: time.Now(), OfferSDP: farEndOffer(target),
	})

	audio, err := service.AnswerHeadless(context.Background(), "bridge-1", headlessTestOwner)
	if err != nil {
		t.Fatal(err)
	}
	request := <-gateway.answerCalls
	if request.CallID != "bridge-1" || request.SDP == "" {
		t.Fatalf("answer request = %+v", request)
	}
	if audio.Lease == "" || audio.Owner != headlessTestOwner {
		t.Fatalf("headless audio has no control identity: %+v", audio)
	}

	var mu sync.Mutex
	var received [][]int16
	audio.OnFarFrame(func(pcm []int16) {
		if pcm == nil {
			return
		}
		mu.Lock()
		received = append(received, pcm)
		mu.Unlock()
	})

	// Far end -> bridge: a constant tone level must come out as PCM.
	local, err := parseRTPEndpoint(request.SDP)
	if err != nil {
		t.Fatal(err)
	}
	loud := make([]int16, HeadlessFrameSamples)
	for index := range loud {
		loud[index] = 8000
	}
	for sequence := uint16(1); sequence <= 5; sequence++ {
		writeUDPRTP(t, target, local.Address, &rtp.Packet{Header: rtp.Header{
			Version: 2, PayloadType: 0, SequenceNumber: sequence, Timestamp: uint32(sequence) * 160, SSRC: 7,
		}, Payload: encodePCMU(loud)})
		time.Sleep(20 * time.Millisecond)
	}
	deadline := time.Now().Add(time.Second)
	for {
		mu.Lock()
		count := len(received)
		var first []int16
		if count > 0 {
			first = received[0]
		}
		mu.Unlock()
		if count >= 3 {
			if len(first) != HeadlessFrameSamples || first[0] < 7000 || first[0] > 9000 {
				t.Fatalf("far-end frame was not decoded to the sent level: len=%d first=%d", len(first), first[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("bridge received %d far-end frames, want at least 3", count)
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Bridge -> far end: pushed PCM must arrive as RTP that is not silence.
	for range 6 {
		if !audio.Push(loud) {
			t.Fatal("push was refused on a live call")
		}
	}
	if !waitForLoudRTP(t, target, 2*time.Second) {
		t.Fatal("far end received no pushed audio")
	}

	// The bridge controls the call with its own lease, a stranger does not.
	if err := service.DTMF("someone-else", "bridge-1", "", "5"); err == nil {
		t.Fatal("DTMF without the bridge lease must be refused")
	}
	gateway.emitEvent(voicehost.CallEvent{Type: "CallAnswered", DeviceID: "dev-1", CallID: "bridge-1", Time: time.Now()})
	if err := service.DTMF(audio.Owner, "bridge-1", audio.Lease, "5"); err != nil {
		t.Fatalf("bridge DTMF: %v", err)
	}
	if got := <-gateway.dtmfCalls; got != "bridge-1:5" {
		t.Fatalf("DTMF reached the gateway as %q", got)
	}
	if err := service.Hangup(context.Background(), audio.Owner, "bridge-1", audio.Lease); err != nil {
		t.Fatalf("bridge hangup: %v", err)
	}
	select {
	case <-audio.Done():
	case <-time.After(time.Second):
		t.Fatal("headless audio stayed open after the call ended")
	}
	if audio.Push(loud) {
		t.Fatal("push must report a closed call")
	}
}

func waitForLoudRTP(t *testing.T, target *net.UDPConn, timeout time.Duration) bool {
	t.Helper()
	buffer := make([]byte, 2048)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if err := target.SetReadDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		read, _, err := target.ReadFromUDP(buffer)
		if err != nil {
			continue
		}
		packet := &rtp.Packet{}
		if packet.Unmarshal(buffer[:read]) != nil || len(packet.Payload) != HeadlessFrameSamples {
			continue
		}
		if pcm := decodePCMU(packet.Payload); pcm[0] > 7000 {
			return true
		}
	}
	return false
}

func TestAnswerHeadlessRefusesCallsItMustNotTake(t *testing.T) {
	target := listenFarEnd(t)
	gateway := newFakeVoiceGateway()
	service := newHeadlessTestService(t, gateway)

	if _, err := service.AnswerHeadless(context.Background(), "missing", headlessTestOwner); err == nil {
		t.Fatal("answering an unknown call must fail")
	}
	gateway.emitIncoming(voicehost.IncomingCall{
		DeviceID: "dev-1", CallID: "taken", Caller: "10010", ReceivedAt: time.Now(), OfferSDP: farEndOffer(target),
	})
	if _, err := service.AnswerHeadless(context.Background(), "taken", ""); err == nil {
		t.Fatal("a headless answer without an owner must fail")
	}
	addStubMedia(t, service, "media-1", "admin", "lease-1")
	if _, err := service.Answer(context.Background(), ControlRequest{
		Owner: "admin", CallID: "taken", MediaID: "media-1", Lease: "lease-1",
	}); err != nil {
		t.Fatal(err)
	}
	<-gateway.answerCalls
	if _, err := service.AnswerHeadless(context.Background(), "taken", headlessTestOwner); err == nil {
		t.Fatal("a call a browser already answered must not be answered again")
	}
	select {
	case request := <-gateway.answerCalls:
		t.Fatalf("gateway was asked to answer twice: %+v", request)
	default:
	}
}

func TestRejectUnansweredDeclinesRingingCall(t *testing.T) {
	gateway := newFakeVoiceGateway()
	store := newMemoryCallStore()
	service := newPhoneTestService(t, gateway, store, time.Second)
	gateway.emitIncoming(voicehost.IncomingCall{
		DeviceID: "dev-1", CallID: "decline-1", Caller: "10010", ReceivedAt: time.Now(), OfferSDP: testPlainSDP,
	})
	if err := service.RejectUnanswered("decline-1"); err != nil {
		t.Fatal(err)
	}
	if request := <-gateway.rejectCalls; request.CallID != "decline-1" || request.StatusCode != 486 {
		t.Fatalf("reject request = %+v", request)
	}
	waitForRecordStatus(t, store, "decline-1", StatusRejected)
}

func TestHeadlessAudioClosesWhenBrowserTakesOver(t *testing.T) {
	target := listenFarEnd(t)
	gateway := newFakeVoiceGateway()
	service := newHeadlessTestService(t, gateway)
	gateway.emitIncoming(voicehost.IncomingCall{
		DeviceID: "dev-1", CallID: "takeover-1", Caller: "10010", ReceivedAt: time.Now(), OfferSDP: farEndOffer(target),
	})
	audio, err := service.AnswerHeadless(context.Background(), "takeover-1", headlessTestOwner)
	if err != nil {
		t.Fatal(err)
	}
	<-gateway.answerCalls
	gateway.emitEvent(voicehost.CallEvent{Type: "CallAnswered", DeviceID: "dev-1", CallID: "takeover-1", Time: time.Now()})

	addStubMedia(t, service, "media-web", "admin", "lease-web")
	if _, _, err := service.RefreshMedia(RefreshRequest{
		Owner: "admin", CallID: "takeover-1", MediaID: "media-web", Takeover: true,
	}); err != nil {
		t.Fatalf("browser takeover: %v", err)
	}
	select {
	case <-audio.Done():
	case <-time.After(time.Second):
		t.Fatal("headless audio stayed open after a browser took the call")
	}
	if view, ok := service.CallSnapshot("takeover-1"); !ok || view.Status != StatusConnected {
		t.Fatalf("call did not survive the takeover: ok=%v view=%+v", ok, view)
	}
}

func TestDialHeadlessBridgesPCMOnceTheBackendNamesAnEndpoint(t *testing.T) {
	target := listenFarEnd(t)
	gateway := newFakeVoiceGateway()
	store := newMemoryCallStore()
	service, err := NewService(ServiceOptions{
		Gateway: gateway, Store: store, RecordingDir: t.TempDir(), WebRTCUDPAddress: "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = service.Close(ctx)
	})

	// This backend has no endpoint while it dials: it names one on answer.
	audio, err := service.DialHeadless(context.Background(), "dev-1", "10010", headlessTestOwner)
	if err != nil {
		t.Fatal(err)
	}
	if audio.CallID != "outbound-1" || audio.Lease == "" || audio.Owner != headlessTestOwner {
		t.Fatalf("headless dial returned %+v", audio)
	}
	view, ok := service.CallSnapshot(audio.CallID)
	if !ok || view.Direction != "outbound" || view.Peer != "10010" || view.Status != StatusCalling || !view.ReadOnly {
		t.Fatalf("dialed call = %+v (found %v)", view, ok)
	}
	loud := make([]int16, HeadlessFrameSamples)
	for index := range loud {
		loud[index] = 8000
	}
	// Audio pushed before there is a far end is dropped, and does not end the call.
	for range 4 {
		if !audio.Push(loud) {
			t.Fatal("push was refused on a dialing call")
		}
	}
	time.Sleep(80 * time.Millisecond)
	select {
	case callID := <-gateway.hangupCalls:
		t.Fatalf("call %s was hung up while it waited for its media endpoint", callID)
	default:
	}
	if err := service.DTMF(audio.Owner, audio.CallID, audio.Lease, "5"); err == nil {
		t.Fatal("DTMF before the answer must be refused")
	}

	gateway.mu.Lock()
	gateway.activeSnapshots["dev-1"] = voicehost.CallSnapshot{CallID: audio.CallID, DeviceID: "dev-1", ClientSDP: farEndOffer(target)}
	gateway.mu.Unlock()
	gateway.emitEvent(voicehost.CallEvent{Type: "CallAnswered", DeviceID: "dev-1", CallID: audio.CallID, Time: time.Now()})
	waitForRecordStatus(t, store, audio.CallID, StatusConnected)

	// Bridge -> far end.
	stop := make(chan struct{})
	go func() {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				audio.Push(loud)
			}
		}
	}()
	heard := waitForLoudRTP(t, target, 2*time.Second)
	close(stop)
	if !heard {
		t.Fatal("far end received no pushed audio after the answer")
	}
	// Far end -> bridge.
	var mu sync.Mutex
	received := 0
	audio.OnFarFrame(func(pcm []int16) {
		if pcm != nil && pcm[0] > 7000 {
			mu.Lock()
			received++
			mu.Unlock()
		}
	})
	local, err := parseRTPEndpoint(service.media.Get(audio.MediaID).PlainSDP())
	if err != nil {
		t.Fatal(err)
	}
	for sequence := uint16(1); sequence <= 5; sequence++ {
		writeUDPRTP(t, target, local.Address, &rtp.Packet{Header: rtp.Header{
			Version: 2, PayloadType: 0, SequenceNumber: sequence, Timestamp: uint32(sequence) * 160, SSRC: 9,
		}, Payload: encodePCMU(loud)})
		time.Sleep(20 * time.Millisecond)
	}
	deadline := time.Now().Add(time.Second)
	for {
		mu.Lock()
		count := received
		mu.Unlock()
		if count >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("bridge received %d far-end frames, want at least 3", count)
		}
		time.Sleep(5 * time.Millisecond)
	}

	if err := service.DTMF(audio.Owner, audio.CallID, audio.Lease, "5"); err != nil {
		t.Fatalf("bridge DTMF: %v", err)
	}
	if got := <-gateway.dtmfCalls; got != "outbound-1:5" {
		t.Fatalf("DTMF reached the gateway as %q", got)
	}
	if err := service.Hangup(context.Background(), audio.Owner, audio.CallID, audio.Lease); err != nil {
		t.Fatalf("bridge hangup: %v", err)
	}
	select {
	case <-audio.Done():
	case <-time.After(time.Second):
		t.Fatal("headless audio stayed open after the call ended")
	}
	waitForRecordStatus(t, store, audio.CallID, StatusCompleted)
}

func TestDialHeadlessHearsTheBackendBeforeTheAnswer(t *testing.T) {
	target := listenFarEnd(t)
	gateway := newFakeVoiceGateway()
	service := newHeadlessTestService(t, gateway)
	// A modem backend has its endpoint while it dials: ringback comes through.
	gateway.beginSnapshot.ClientSDP = farEndOffer(target)
	audio, err := service.DialHeadless(context.Background(), "dev-1", "10010", headlessTestOwner)
	if err != nil {
		t.Fatal(err)
	}
	heard := make(chan struct{}, 1)
	audio.OnFarFrame(func(pcm []int16) {
		if pcm != nil && pcm[0] > 7000 {
			select {
			case heard <- struct{}{}:
			default:
			}
		}
	})
	local, err := parseRTPEndpoint(service.media.Get(audio.MediaID).PlainSDP())
	if err != nil {
		t.Fatal(err)
	}
	loud := make([]int16, HeadlessFrameSamples)
	for index := range loud {
		loud[index] = 8000
	}
	for sequence := uint16(1); sequence <= 5; sequence++ {
		writeUDPRTP(t, target, local.Address, &rtp.Packet{Header: rtp.Header{
			Version: 2, PayloadType: 0, SequenceNumber: sequence, Timestamp: uint32(sequence) * 160, SSRC: 9,
		}, Payload: encodePCMU(loud)})
		time.Sleep(20 * time.Millisecond)
	}
	select {
	case <-heard:
	case <-time.After(time.Second):
		t.Fatal("audio sent before the answer did not reach the bridge")
	}
	if view, _ := service.CallSnapshot(audio.CallID); view.AnsweredAt != nil || view.Status != StatusCalling {
		t.Fatalf("early audio counted as an answer: %+v", view)
	}
}

type failingDialGateway struct {
	*fakeVoiceGateway
	keepCall bool
}

func (g failingDialGateway) BeginCall(_ context.Context, request voicehost.BeginCallRequest) (voicehost.CallSnapshot, error) {
	if g.keepCall {
		return voicehost.CallSnapshot{CallID: "kept-1", DeviceID: request.DeviceID}, errors.New("dial failed late")
	}
	return voicehost.CallSnapshot{}, errors.New("no service")
}

func TestDialHeadlessRefusesWhatItCannotDial(t *testing.T) {
	gateway := newFakeVoiceGateway()
	store := newMemoryCallStore()
	service := newPhoneTestService(t, gateway, store, time.Second)
	ctx := context.Background()

	if _, err := service.DialHeadless(ctx, "dev-1", "10010", ""); err == nil {
		t.Fatal("a headless dial without an owner must fail")
	}
	for _, callee := range []string{"", "abc", "*100#", "1 2 3"} {
		if _, err := service.DialHeadless(ctx, "dev-1", callee, headlessTestOwner); err == nil {
			t.Fatalf("callee %q must be refused", callee)
		}
	}
	if _, err := service.DialHeadless(ctx, "", "10010", headlessTestOwner); err == nil {
		t.Fatal("a dial without a device must fail")
	}

	// A device that already has a call is not dialed on.
	gateway.emitIncoming(voicehost.IncomingCall{
		DeviceID: "dev-1", CallID: "ringing-1", Caller: "10086", ReceivedAt: time.Now(), OfferSDP: testPlainSDP,
	})
	if _, err := service.DialHeadless(ctx, "dev-1", "10010", headlessTestOwner); err == nil {
		t.Fatal("a busy device must not be dialed on")
	}

	// A dial the backend refuses leaves the device free and no call behind.
	service.gateway = failingDialGateway{fakeVoiceGateway: gateway}
	if _, err := service.DialHeadless(ctx, "dev-2", "10010", headlessTestOwner); err == nil || err.Error() != "no service" {
		t.Fatalf("refused dial returned %v", err)
	}
	if len(service.Active("")) != 1 {
		t.Fatalf("a refused dial left a call behind: %+v", service.Active(""))
	}
	// A call the backend kept after a failed dial is hung up, since no
	// browser can do it, and recorded as failed with the cause.
	service.gateway = failingDialGateway{fakeVoiceGateway: gateway, keepCall: true}
	if _, err := service.DialHeadless(ctx, "dev-2", "10010", headlessTestOwner); err == nil {
		t.Fatal("a dial that failed late must report the failure")
	}
	if got := <-gateway.hangupCalls; got != "kept-1" {
		t.Fatalf("hung up %q, want the kept call", got)
	}
	if record := waitForRecordStatus(t, store, "kept-1", StatusFailed); record.EndReason != "dial failed late" {
		t.Fatalf("kept call recorded as %+v", record)
	}
	service.gateway = gateway
	if _, err := service.DialHeadless(ctx, "dev-2", "10010", headlessTestOwner); err != nil {
		t.Fatalf("the device stayed busy after the failed dials: %v", err)
	}
}
