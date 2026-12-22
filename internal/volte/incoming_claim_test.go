package volte

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/iniwex5/quectel-qmi-go/pkg/qmi"
	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
)

type incomingAnswerHost struct {
	*FakeModem
	answers atomic.Int32
	failure error
}

func (h *incomingAnswerHost) VOICEAnswer(ctx context.Context, deviceID string, callID uint8) error {
	h.answers.Add(1)
	if h.failure != nil {
		return h.failure
	}
	return h.FakeModem.VOICEAnswer(ctx, deviceID, callID)
}

func incomingClaimFixture(t *testing.T) (*Controller, *incomingAnswerHost, voicehost.AnswerRequest) {
	t.Helper()
	host := &incomingAnswerHost{FakeModem: newFakeModem()}
	host.IMS, host.VoLTE, host.Audio = 1, 1, "hw:hideck_test_card"
	host.USB[len(host.USB)-1] = "1"
	controller := NewControllerWithBackup(host, t.TempDir())
	if err := controller.Enable(context.Background(), "wwan1"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { controller.Disable("wwan1") })
	var id string
	controller.SubscribeIncomingCalls(func(call voicehost.IncomingCall) { id = call.CallID })
	host.fireVoice(&qmi.VoiceAllCallInfo{Calls: []qmi.VoiceCallInfo{{ID: 1, State: qmiCallIncoming, Direction: qmiDirMT}}})
	if id == "" {
		t.Fatal("missing incoming call")
	}
	return controller, host, voicehost.AnswerRequest{DeviceID: "wwan1", CallID: id}
}

func TestIncomingMediaClaimOpensOnceAndKeepsTheOffer(t *testing.T) {
	controller, host, request := incomingClaimFixture(t)
	remote := rebindUDP(t)
	request.SDP = rebindSDP(remote)
	pcm := &rebindPCM{written: make(chan []int16, 128), closed: make(chan struct{})}
	var opens atomic.Int32
	controller.openPCM = func(context.Context, string, pcmFormat) (PCMPort, error) { opens.Add(1); return pcm, nil }
	before := controller.media.get(request.CallID).sdp
	answer, err := controller.AnswerIncomingCall(context.Background(), request)
	if err != nil || answer.OfferSDP != before || opens.Load() != 1 || host.answers.Load() != 1 {
		t.Fatalf("answer did not claim its original offer: opens=%d answer=%+v err=%v", opens.Load(), answer, err)
	}
	readRebindAudio(t, remote)
	next := rebindUDP(t)
	if err := controller.UpdateCallMedia(request.DeviceID, request.CallID, rebindSDP(next)); err != nil {
		t.Fatal(err)
	}
	readRebindAudio(t, next)
	media := controller.media.get(request.CallID)
	sendRebindAudio(t, next, media.conn.LocalAddr(), -3000)
	assertNewPCMPlayback(t, pcm)
	if opens.Load() != 1 {
		t.Fatal("media takeover reopened the claimed sound card")
	}
}

func TestIncomingMediaBusyFailureDoesNotAnswerOrDisableFutureAudio(t *testing.T) {
	controller, host, request := incomingClaimFixture(t)
	remote := rebindUDP(t)
	request.SDP = rebindSDP(remote)
	failure := errors.New("sound card is busy")
	controller.openPCM = func(context.Context, string, pcmFormat) (PCMPort, error) { return nil, failure }
	if _, err := controller.AnswerIncomingCall(context.Background(), request); !errors.Is(err, failure) {
		t.Fatalf("sound card failure was hidden: %v", err)
	}
	if host.answers.Load() != 0 || controller.alsaUnavailable(request.DeviceID) {
		t.Fatal("failed media answered the call or permanently disabled audio")
	}
	_ = remote.SetReadDeadline(time.Now().Add(30 * time.Millisecond))
	if _, _, err := remote.ReadFromUDP(make([]byte, 2048)); err == nil {
		t.Fatal("unopened PCM emitted synthetic audio")
	}
	pcm := &rebindPCM{written: make(chan []int16, 128), closed: make(chan struct{})}
	controller.openPCM = func(context.Context, string, pcmFormat) (PCMPort, error) { return pcm, nil }
	if _, err := controller.AnswerIncomingCall(context.Background(), request); err != nil {
		t.Fatalf("explicit answer retry did not acquire the available card: %v", err)
	}
	readRebindAudio(t, remote)
}

func TestIncomingAnswerFailureReleasesOnlyItsMedia(t *testing.T) {
	controller, host, request := incomingClaimFixture(t)
	request.SDP = rebindSDP(rebindUDP(t))
	pcm := &rebindPCM{written: make(chan []int16, 128), closed: make(chan struct{})}
	controller.openPCM = func(context.Context, string, pcmFormat) (PCMPort, error) { return pcm, nil }
	host.failure = errors.New("QMI answer rejected")
	if _, err := controller.AnswerIncomingCall(context.Background(), request); !errors.Is(err, host.failure) {
		t.Fatalf("modem error was hidden: %v", err)
	}
	if controller.media.get(request.CallID) != nil {
		t.Fatal("failed answer retained its sound card")
	}
	select {
	case <-pcm.closed:
	default:
		t.Fatal("failed answer did not close PCM")
	}
	host.failure = nil
	nextPCM := &rebindPCM{written: make(chan []int16, 128), closed: make(chan struct{})}
	controller.openPCM = func(context.Context, string, pcmFormat) (PCMPort, error) { return nextPCM, nil }
	answer, err := controller.AnswerIncomingCall(context.Background(), request)
	if err != nil || answer.OfferSDP == "" {
		t.Fatalf("answer retry did not return its recreated endpoint: %+v %v", answer, err)
	}
}

func TestIncomingMediaRejectsBadSDPAndCanceledAnswerBeforeOpening(t *testing.T) {
	for _, scenario := range []string{"SDP", "canceled"} {
		t.Run(scenario, func(t *testing.T) {
			controller, host, request := incomingClaimFixture(t)
			controller.openPCM = func(context.Context, string, pcmFormat) (PCMPort, error) {
				t.Error("invalid request opened sound card")
				return nil, errors.New("unexpected open")
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			request.SDP = "invalid SDP"
			if scenario == "canceled" {
				request.SDP = rebindSDP(rebindUDP(t))
				cancel()
			}
			if _, err := controller.AnswerIncomingCall(ctx, request); err == nil || host.answers.Load() != 0 {
				t.Fatalf("invalid answer reached modem: answers=%d err=%v", host.answers.Load(), err)
			}
		})
	}
}

func TestIncomingMediaRetirementCancelsAnOpeningSoundCard(t *testing.T) {
	controller, host, request := incomingClaimFixture(t)
	request.SDP = rebindSDP(rebindUDP(t))
	entered := make(chan struct{})
	controller.openPCM = func(ctx context.Context, _ string, _ pcmFormat) (PCMPort, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	answered := make(chan error, 1)
	go func() { _, err := controller.AnswerIncomingCall(context.Background(), request); answered <- err }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("answer did not start PCM activation")
	}
	retired := make(chan error, 1)
	go func() { retired <- controller.RetireDevice(request.DeviceID) }()
	select {
	case err := <-retired:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("retirement blocked behind PCM activation")
	}
	select {
	case err := <-answered:
		if err == nil || host.answers.Load() != 0 || controller.media.get(request.CallID) != nil {
			t.Fatalf("retired answer continued: answers=%d err=%v", host.answers.Load(), err)
		}
	case <-time.After(time.Second):
		t.Fatal("retired PCM activation did not exit")
	}
}

func TestRetiredIncomingCallCannotPrepareAudioOnAReplacementSession(t *testing.T) {
	controller, host, request := incomingClaimFixture(t)
	if err := controller.RetireDevice(request.DeviceID); err != nil {
		t.Fatal(err)
	}
	if err := controller.Enable(context.Background(), request.DeviceID); err != nil {
		t.Fatal(err)
	}
	before := countFakeCommands(host.FakeModem, qpcmvCommand)
	controller.openPCM = func(context.Context, string, pcmFormat) (PCMPort, error) {
		t.Error("retired call opened replacement session's sound card")
		return nil, errors.New("unexpected open")
	}
	_, err := controller.acquireCallPCM(pcmOpenRequest{ctx: context.Background(), deviceID: request.DeviceID, callID: request.CallID})
	if err == nil || countFakeCommands(host.FakeModem, qpcmvCommand) != before {
		t.Fatalf("retired call changed the replacement USB voice route: %v", err)
	}
}
