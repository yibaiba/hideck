package phone

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
)

func newAnnouncementTestService(t *testing.T, gateway *fakeVoiceGateway) *Service {
	t.Helper()
	service, err := NewService(ServiceOptions{
		Gateway: gateway, Store: newMemoryCallStore(), RecordingDir: t.TempDir(),
		WebRTCUDPAddress: "127.0.0.1:0", PromptDecoder: promptDecoderStub{
			pcm: make([]int16, browserSamplesPerFrame*2), sampleRate: 8000,
		},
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

func TestAnnouncementCallPlaysPromptAfterAnswerThenHangsUp(t *testing.T) {
	target, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	gateway := newFakeVoiceGateway()
	modemSDP := fmt.Sprintf("v=0\r\nc=IN IP4 127.0.0.1\r\nm=audio %d RTP/AVP 0\r\n", target.LocalAddr().(*net.UDPAddr).Port)
	gateway.beginSnapshot.ClientSDP = modemSDP
	gateway.activeSnapshots["dev-1"] = voicehost.CallSnapshot{CallID: "outbound-1", DeviceID: "dev-1", ClientSDP: modemSDP}
	service := newAnnouncementTestService(t, gateway)

	view, err := service.StartAnnouncementCall(AnnouncementRequest{
		DeviceID: "dev-1", Callee: "01000000000", AudioPath: "notice.wav", ListenAfter: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if view.CallID != "outbound-1" || view.Direction != "outbound" || view.Status != StatusCalling {
		t.Fatalf("announcement call view = %+v", view)
	}
	buffer := make([]byte, 2048)
	if err := target.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	for {
		// Attach primes the relay with one packet; the prompt itself must wait for the answer.
		n, _, readErr := target.ReadFromUDP(buffer)
		if readErr != nil {
			break
		}
		if n > 12 && buffer[8] == 0x48 && buffer[9] == 0x49 {
			t.Fatal("prompt RTP was sent before the callee answered")
		}
	}

	gateway.emitEvent(voicehost.CallEvent{Type: "CallAnswered", DeviceID: "dev-1", CallID: "outbound-1", Time: time.Now()})
	if err := target.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := target.ReadFromUDP(buffer); err != nil {
		t.Fatalf("announcement sent no RTP after answer: %v", err)
	}
	select {
	case callID := <-gateway.hangupCalls:
		if callID != "outbound-1" {
			t.Fatalf("hung up %q", callID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("announcement call was not hung up after the prompt and listen window")
	}
}

func TestAnnouncementCallHangsUpWhenUnanswered(t *testing.T) {
	gateway := newFakeVoiceGateway()
	service := newAnnouncementTestService(t, gateway)
	if _, err := service.StartAnnouncementCall(AnnouncementRequest{
		DeviceID: "dev-1", Callee: "01000000000", AudioPath: "notice.wav", RingTimeout: 50 * time.Millisecond,
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case callID := <-gateway.hangupCalls:
		if callID != "outbound-1" {
			t.Fatalf("hung up %q", callID)
		}
	case <-time.After(time.Second):
		t.Fatal("unanswered announcement call was not hung up")
	}
}

func TestAnnouncementCallRejectsInvalidCalleeWithoutDialing(t *testing.T) {
	gateway := newFakeVoiceGateway()
	gateway.beginStarted = make(chan struct{}, 1)
	service := newAnnouncementTestService(t, gateway)
	if _, err := service.StartAnnouncementCall(AnnouncementRequest{
		DeviceID: "dev-1", Callee: "not-a-number", AudioPath: "notice.wav",
	}); err == nil {
		t.Fatal("invalid callee was accepted")
	}
	select {
	case <-gateway.beginStarted:
		t.Fatal("invalid announcement reached the gateway")
	default:
	}
	service.media.mu.RLock()
	sessions := len(service.media.sessions)
	service.media.mu.RUnlock()
	if sessions != 0 {
		t.Fatalf("headless media leaked: %d sessions", sessions)
	}
}
