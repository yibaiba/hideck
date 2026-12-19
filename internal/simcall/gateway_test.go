package simcall

import (
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/yibaiba/hideck/internal/phone"
)

const testOwner = "hideck-simcall-test"

func newTestPhone(t *testing.T, gateway *Gateway) *phone.Service {
	t.Helper()
	service, err := phone.NewService(phone.ServiceOptions{
		Gateway: gateway, RecordingDir: t.TempDir(), WebRTCUDPAddress: "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = service.Close(ctx)
		gateway.Close()
	})
	return service
}

func waitFor(t *testing.T, timeout time.Duration, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func ringingCall(t *testing.T, service *phone.Service, callID string) phone.CallView {
	t.Helper()
	var view phone.CallView
	waitFor(t, time.Second, "the simulated call to ring", func() bool {
		current, ok := service.CallSnapshot(callID)
		view = current
		return ok && current.Status == phone.StatusRinging
	})
	return view
}

// goertzel measures how much of one frequency a frame holds.
func goertzel(pcm []int16, frequency float64) float64 {
	coefficient := 2 * math.Cos(2*math.Pi*frequency/sampleRate)
	var previous, beforePrevious float64
	for _, sample := range pcm {
		current := float64(sample) + coefficient*previous - beforePrevious
		beforePrevious, previous = previous, current
	}
	power := previous*previous + beforePrevious*beforePrevious - coefficient*previous*beforePrevious
	return math.Sqrt(math.Max(power, 0)) / float64(len(pcm))
}

type frameLog struct {
	mu     sync.Mutex
	frames [][]int16
}

func (l *frameLog) add(pcm []int16) {
	if pcm == nil {
		return
	}
	l.mu.Lock()
	l.frames = append(l.frames, pcm)
	l.mu.Unlock()
}

func (l *frameLog) any(match func([]int16) bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, frame := range l.frames {
		if match(frame) {
			return true
		}
	}
	return false
}

func TestSimulatedCallCarriesToneEchoAndDTMF(t *testing.T) {
	gateway := New(nil)
	gateway.SetEnabled(true)
	service := newTestPhone(t, gateway)

	status, err := gateway.Start(Request{Caller: "13800138000", Callee: "10086"})
	if err != nil {
		t.Fatal(err)
	}
	if status.DeviceID != DefaultDeviceID || status.State != "ringing" {
		t.Fatalf("new simulated call = %+v", status)
	}
	view := ringingCall(t, service, status.CallID)
	if view.Peer != "13800138000" || view.Direction != "inbound" {
		t.Fatalf("phone service saw the call as %+v", view)
	}

	audio, err := service.AnswerHeadless(context.Background(), status.CallID, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	log := &frameLog{}
	audio.OnFarFrame(log.add)
	waitFor(t, time.Second, "the call to connect", func() bool {
		current, _ := service.CallSnapshot(status.CallID)
		return current.Status == phone.StatusConnected
	})

	// The far end plays its chime: the first note is 523 Hz.
	waitFor(t, 3*time.Second, "the test chime", func() bool {
		return log.any(func(frame []int16) bool { return goertzel(frame, 523.25) > 1500 })
	})

	// What the answering side says comes back a second later. 1 kHz is not
	// part of the chime or of any DTMF digit, so hearing it proves the echo.
	spoken := make([]int16, phone.HeadlessFrameSamples)
	for index := range spoken {
		spoken[index] = int16(9000 * math.Sin(2*math.Pi*1000*float64(index)/sampleRate))
	}
	stopSpeaking := make(chan struct{})
	go func() {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopSpeaking:
				return
			case <-ticker.C:
				audio.Push(spoken)
			}
		}
	}()
	waitFor(t, 4*time.Second, "the echo of the pushed audio", func() bool {
		return log.any(func(frame []int16) bool { return goertzel(frame, 1000) > 1500 })
	})
	close(stopSpeaking)
	if current, _ := gateway.Call(status.CallID); current.FramesReceived == 0 || current.PeakLevel < 6000 {
		t.Fatalf("simulated far end did not hear the pushed audio: %+v", current)
	}

	// Digits are remembered in order and played back as their own tones.
	for _, digit := range []string{"1", "9", "#"} {
		if err := service.DTMF(audio.Owner, status.CallID, audio.Lease, digit); err != nil {
			t.Fatalf("DTMF %s: %v", digit, err)
		}
	}
	if current, _ := gateway.Call(status.CallID); current.Digits != "19#" {
		t.Fatalf("simulated far end recorded digits %q, want 19#", current.Digits)
	}
	waitFor(t, 3*time.Second, "the DTMF tone of digit 9", func() bool {
		return log.any(func(frame []int16) bool {
			return goertzel(frame, 852) > 1200 && goertzel(frame, 1477) > 1200
		})
	})

	// The far end hangs up: the phone service ends the call and the audio.
	if err := gateway.RemoteHangup(status.CallID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-audio.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("audio stayed open after the far end hung up")
	}
	finished, ok := gateway.Call(status.CallID)
	if !ok || finished.State != "ended" || finished.EndReason != "remote_bye" || finished.Digits != "19#" {
		t.Fatalf("finished call = %+v (found %v)", finished, ok)
	}
}

func TestSimulatedCallRingsOutAsMissed(t *testing.T) {
	gateway := New(nil)
	gateway.SetEnabled(true)
	service := newTestPhone(t, gateway)
	events := make(chan voicehost.CallEvent, 8)
	gateway.SubscribeCallEvents(func(event voicehost.CallEvent) { events <- event })

	status, err := gateway.Start(Request{RingTimeout: 60 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ringingCall(t, service, status.CallID)
	select {
	case event := <-events:
		if event.Type != "CallCanceled" || event.Reason != "remote_cancel" {
			t.Fatalf("ring timeout produced %+v", event)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("unanswered simulated call never gave up")
	}
	if _, err := service.AnswerHeadless(context.Background(), status.CallID, testOwner); err == nil {
		t.Fatal("a call that rang out must not be answerable")
	}
	finished, _ := gateway.Call(status.CallID)
	if finished.State != "ended" || finished.AnsweredAt != nil {
		t.Fatalf("rung-out call = %+v", finished)
	}
}

func TestSimulatedCallCanBeRejectedAndDeviceIsReusable(t *testing.T) {
	gateway := New(nil)
	gateway.SetEnabled(true)
	service := newTestPhone(t, gateway)

	first, err := gateway.Start(Request{DeviceID: "dev-7"})
	if err != nil {
		t.Fatal(err)
	}
	ringingCall(t, service, first.CallID)
	if _, err := gateway.Start(Request{DeviceID: "dev-7"}); err == nil {
		t.Fatal("a device must not ring two simulated calls at once")
	}
	if err := service.RejectUnanswered(first.CallID); err != nil {
		t.Fatal(err)
	}
	if finished, _ := gateway.Call(first.CallID); finished.EndReason != "local_reject" {
		t.Fatalf("rejected call = %+v", finished)
	}
	second, err := gateway.Start(Request{DeviceID: "dev-7"})
	if err != nil {
		t.Fatalf("device stayed busy after the rejected call: %v", err)
	}
	ringingCall(t, service, second.CallID)
}

// dialSimulated dials a number on the simulated device through the phone
// service, the way a bridge without a browser does.
func dialSimulated(t *testing.T, service *phone.Service, callee string) (*phone.HeadlessAudio, *frameLog) {
	t.Helper()
	audio, err := service.DialHeadless(context.Background(), DefaultDeviceID, callee, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	log := &frameLog{}
	audio.OnFarFrame(log.add)
	return audio, log
}

func TestDialedSimulatedCallRingsBackThenAnswers(t *testing.T) {
	gateway := New(nil)
	gateway.SetEnabled(true)
	gateway.OutboundAnswerDelay = 400 * time.Millisecond
	service := newTestPhone(t, gateway)

	audio, log := dialSimulated(t, service, "10086")
	status, ok := gateway.Call(audio.CallID)
	if !ok || status.Direction != "outbound" || status.Callee != "10086" || status.Caller != "" || status.State != "ringing" {
		t.Fatalf("dialed simulated call = %+v (found %v)", status, ok)
	}
	if view, _ := service.CallSnapshot(audio.CallID); view.Direction != "outbound" || view.Peer != "10086" {
		t.Fatalf("phone service saw the dialed call as %+v", view)
	}
	// Until the far end picks up the dialing side hears the ringback tone,
	// and the phone service shows the call as ringing, not answered.
	waitFor(t, time.Second, "the ringback tone", func() bool {
		return log.any(func(frame []int16) bool { return goertzel(frame, ringbackFrequency) > 1500 })
	})
	if view, _ := service.CallSnapshot(audio.CallID); view.AnsweredAt != nil {
		t.Fatalf("the call counted as answered while it still rang: %+v", view)
	}
	// Keys cannot be sent to a call nobody picked up.
	if err := service.DTMF(audio.Owner, audio.CallID, audio.Lease, "1"); err == nil {
		t.Fatal("DTMF before the answer must be refused")
	}

	waitFor(t, 2*time.Second, "the far end to pick up", func() bool {
		view, _ := service.CallSnapshot(audio.CallID)
		return view.Status == phone.StatusConnected
	})
	waitFor(t, 3*time.Second, "the test chime after the answer", func() bool {
		return log.any(func(frame []int16) bool { return goertzel(frame, 523.25) > 1500 })
	})
	spoken := make([]int16, phone.HeadlessFrameSamples)
	for index := range spoken {
		spoken[index] = int16(9000 * math.Sin(2*math.Pi*1000*float64(index)/sampleRate))
	}
	stopSpeaking := make(chan struct{})
	defer close(stopSpeaking)
	go func() {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopSpeaking:
				return
			case <-ticker.C:
				audio.Push(spoken)
			}
		}
	}()
	waitFor(t, 4*time.Second, "the echo of the pushed audio", func() bool {
		return log.any(func(frame []int16) bool { return goertzel(frame, 1000) > 1500 })
	})
	if err := service.DTMF(audio.Owner, audio.CallID, audio.Lease, "7"); err != nil {
		t.Fatalf("DTMF on the answered call: %v", err)
	}
	if current, _ := gateway.Call(audio.CallID); current.Digits != "7" || current.AnsweredAt == nil {
		t.Fatalf("simulated far end = %+v", current)
	}

	// The device is busy while the call lasts, and free again after it.
	if _, err := service.DialHeadless(context.Background(), DefaultDeviceID, "10010", testOwner); err == nil {
		t.Fatal("a second call on the busy simulated device must be refused")
	}
	if err := service.Hangup(context.Background(), audio.Owner, audio.CallID, audio.Lease); err != nil {
		t.Fatal(err)
	}
	select {
	case <-audio.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("audio stayed open after the hangup")
	}
	if finished, _ := gateway.Call(audio.CallID); finished.State != "ended" || finished.EndReason != "local_hangup" {
		t.Fatalf("finished call = %+v", finished)
	}
	again, _ := dialSimulated(t, service, "10010")
	if again.CallID == audio.CallID {
		t.Fatal("the second call reused the first call's ID")
	}
}

func TestDialedSimulatedCallCanBeDeclinedOrLeftRinging(t *testing.T) {
	gateway := New(nil)
	gateway.SetEnabled(true)
	gateway.OutboundAnswerDelay = time.Hour
	service := newTestPhone(t, gateway)
	// endOf waits for the phone service to announce how a call ended.
	endOf := func(audio *phone.HeadlessAudio) phone.CallView {
		t.Helper()
		var view phone.CallView
		waitFor(t, 4*time.Second, "the call to end", func() bool {
			backlog, _, unsubscribe := service.Subscribe(0)
			unsubscribe()
			for _, event := range backlog {
				if event.Type == "call_ended" && event.Call.CallID == audio.CallID {
					view = event.Call
					return true
				}
			}
			return false
		})
		return view
	}
	ended := func(audio *phone.HeadlessAudio, reason string) {
		t.Helper()
		if view := endOf(audio); view.Status != phone.StatusFailed || view.EndReason != reason || view.AnsweredAt != nil {
			t.Fatalf("unanswered call ended as %+v, want reason %q", view, reason)
		}
	}

	// The far end declines when asked to.
	audio, _ := dialSimulated(t, service, "10086")
	if err := gateway.RemoteHangup(audio.CallID); err != nil {
		t.Fatal(err)
	}
	ended(audio, "busy")

	// A number ending in the busy suffix declines on its own.
	audio, _ = dialSimulated(t, service, "13800000"+BusyCalleeSuffix)
	ended(audio, "busy")

	// The far end can be made to pick up early; an inbound call cannot.
	audio, _ = dialSimulated(t, service, "10086")
	if err := gateway.RemoteAnswer(audio.CallID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, "the early answer", func() bool {
		view, _ := service.CallSnapshot(audio.CallID)
		return view.Status == phone.StatusConnected
	})
	if err := gateway.RemoteAnswer(audio.CallID); err == nil {
		t.Fatal("a call that is already answered cannot be answered again")
	}
	if err := gateway.RemoteHangup(audio.CallID); err != nil {
		t.Fatal(err)
	}
	if view := endOf(audio); view.Status != phone.StatusCompleted || view.EndReason != "remote_bye" {
		t.Fatalf("answered call ended as %+v", view)
	}
	incoming, err := gateway.Start(Request{})
	if err != nil {
		t.Fatal(err)
	}
	if err := gateway.RemoteAnswer(incoming.CallID); err == nil {
		t.Fatal("an incoming call is answered by the device, not by the far end")
	}
}

type recordingBackend struct {
	Backend
	answered chan string
	dtmf     chan string
}

func (b *recordingBackend) SubscribeIncomingCalls(func(voicehost.IncomingCall)) func() {
	return func() {}
}

func (b *recordingBackend) SubscribeCallEvents(func(voicehost.CallEvent)) func() { return func() {} }

func (b *recordingBackend) ActiveCall(string) *voicehost.CallSnapshot { return nil }

func (b *recordingBackend) AnswerIncomingCall(_ context.Context, request voicehost.AnswerRequest) (voicehost.AnswerResult, error) {
	b.answered <- request.CallID
	return voicehost.AnswerResult{CallID: request.CallID}, nil
}

func (b *recordingBackend) SendCallDTMF(_, callID, digit string) error {
	b.dtmf <- callID + ":" + digit
	return nil
}

func (b *recordingBackend) StartCallCapture(string, string, string) error { return nil }

func TestSimulatedCallsNeedToBeSwitchedOn(t *testing.T) {
	gateway := New(nil)
	service := newTestPhone(t, gateway)
	if _, err := gateway.Start(Request{}); !errors.Is(err, ErrDisabled) {
		t.Fatalf("a call started while switched off: %v", err)
	}
	if _, err := service.DialHeadless(context.Background(), DefaultDeviceID, "10086", testOwner); err == nil {
		t.Fatal("the simulated device dialed while switched off")
	}

	gateway.SetEnabled(true)
	status, err := gateway.Start(Request{})
	if err != nil {
		t.Fatal(err)
	}
	ringingCall(t, service, status.CallID)
	// Switching off ends the calls that are still up.
	gateway.SetEnabled(false)
	waitFor(t, time.Second, "the call to end", func() bool {
		_, ok := service.CallSnapshot(status.CallID)
		return !ok
	})
	if ended, _ := gateway.Call(status.CallID); ended.State != "ended" || ended.EndReason != "service_stop" {
		t.Fatalf("call after switching off = %+v", ended)
	}
	if _, err := gateway.Start(Request{}); !errors.Is(err, ErrDisabled) {
		t.Fatalf("a call started after switching off: %v", err)
	}
}

func TestRealCallsPassThroughToTheWrappedGateway(t *testing.T) {
	inner := &recordingBackend{answered: make(chan string, 1), dtmf: make(chan string, 1)}
	gateway := New(inner)
	gateway.SetEnabled(true)
	if _, err := gateway.AnswerIncomingCall(context.Background(), voicehost.AnswerRequest{CallID: "volte-1"}); err != nil {
		t.Fatal(err)
	}
	if got := <-inner.answered; got != "volte-1" {
		t.Fatalf("wrapped gateway answered %q", got)
	}
	if err := gateway.SendCallDTMF("dev-1", "modemvoice-2", "5"); err != nil {
		t.Fatal(err)
	}
	if got := <-inner.dtmf; got != "modemvoice-2:5" {
		t.Fatalf("wrapped gateway got DTMF %q", got)
	}
	if err := gateway.StartCallCapture("dev-1", "sim-unknown", "base"); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("simulated calls have no packet capture, got %v", err)
	}
	if err := gateway.SendCallDTMF("sim", "sim-unknown", "5"); err == nil {
		t.Fatal("DTMF to an unknown simulated call must fail")
	}
}

func TestProgramPlaysDTMFToneForEveryDigit(t *testing.T) {
	for index := range len(dtmfDigits) {
		digit := dtmfDigits[index]
		low, high, ok := dtmfFrequencies(digit)
		if !ok {
			t.Fatalf("digit %c has no frequencies", digit)
		}
		voice := newProgram()
		voice.startTone(digit)
		voice.next() // the first frame fades in
		frame := voice.next()
		if goertzel(frame, low) < 1500 || goertzel(frame, high) < 1500 {
			t.Fatalf("digit %c tone is missing %v Hz or %v Hz", digit, low, high)
		}
	}
	if _, _, ok := dtmfFrequencies('A'); ok {
		t.Fatal("letters are not DTMF digits here")
	}
}
