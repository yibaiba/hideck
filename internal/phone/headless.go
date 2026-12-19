package phone

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/yibaiba/hideck/pkg/logger"
)

const (
	// HeadlessSampleRate and HeadlessFrameSamples describe the PCM a headless
	// call exchanges: mono 16-bit at 8 kHz in 20 ms frames, the same audio the
	// browser path carries as PCMU.
	HeadlessSampleRate   = browserClockRate
	HeadlessFrameSamples = browserSamplesPerFrame

	headlessSourceFrames  = 10 // 200 ms: more than this is latency, not safety
	headlessPrebufferSize = 2
)

// HeadlessAudio is the audio of a call answered or dialed without a browser. A
// bridge (for example the Telegram call forwarder) pushes what the local party
// says and receives what the far end says.
type HeadlessAudio struct {
	CallID  string
	MediaID string
	Owner   string
	// Lease is the control lease of the call. Hangup and DTMF take it together
	// with Owner, exactly like a browser that answered the call.
	Lease   string
	session *MediaSession
}

// OnFarFrame installs the consumer of far-end audio. It is called once per
// 20 ms tick from the media loop: with one frame of HeadlessFrameSamples
// samples, or with nil when there is nothing to play (silence suppression,
// loss, the call is on hold). The handler must not block.
func (a *HeadlessAudio) OnFarFrame(handler func(pcm []int16)) {
	if a == nil || a.session == nil {
		return
	}
	if handler == nil {
		a.session.headlessSink.Store(nil)
		return
	}
	a.session.headlessSink.Store(&handler)
}

// Push queues one frame of local audio for the far end. Frames are sent at a
// steady 20 ms pace; when the queue is full the oldest frame is dropped so the
// conversation does not lag behind. It reports false once the call is gone.
func (a *HeadlessAudio) Push(pcm []int16) bool {
	if a == nil || a.session == nil || len(pcm) != HeadlessFrameSamples {
		return false
	}
	session := a.session
	if sessionClosed(session.closed) || session.headlessSource == nil {
		return false
	}
	frame := append([]int16(nil), pcm...)
	for {
		select {
		case session.headlessSource <- frame:
			return true
		default:
		}
		select {
		case <-session.headlessSource:
		default:
		}
	}
}

// Done is closed when the audio path is torn down: the call ended, or a
// browser took the call over.
func (a *HeadlessAudio) Done() <-chan struct{} {
	if a == nil || a.session == nil {
		closed := make(chan struct{})
		close(closed)
		return closed
	}
	return a.session.closed
}

func (s *MediaSession) deliverHeadlessFrame(pcmu []byte) {
	sink := s.headlessSink.Load()
	if sink == nil {
		return
	}
	if len(pcmu) != browserSamplesPerFrame {
		(*sink)(nil)
		return
	}
	(*sink)(decodePCMU(pcmu))
}

// startHeadlessSource sends the pushed frames to the far end, 20 ms apart, and
// silence while there is nothing to send.
func (s *MediaSession) startHeadlessSource(onError func(error)) {
	s.mu.Lock()
	if s.silentStarted || sessionClosed(s.closed) {
		s.mu.Unlock()
		return
	}
	s.silentStarted = true
	s.headlessSource = make(chan []int16, headlessSourceFrames)
	s.silentWorker.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.silentWorker.Done()
		if err := s.forwardHeadlessSource(); err != nil && onError != nil {
			onError(err)
		}
	}()
}

func (s *MediaSession) forwardHeadlessSource() error {
	ticker := time.NewTicker(jitterTick)
	defer ticker.Stop()
	silence := encodePCMU(make([]int16, browserSamplesPerFrame))
	sequence := uint16(1)
	// Attach primes sequence 1 at one frame. Continue from that RTP position.
	timestamp := uint32(browserSamplesPerFrame)
	// After the queue runs dry, wait for a little audio to build up again so
	// network jitter on the bridged side does not chop every other frame.
	buffering := true
	for {
		select {
		case <-s.closed:
			return nil
		case <-ticker.C:
		}
		// A dialed call has no far end to send to until the backend names
		// one. What was pushed meanwhile is dropped, not played late.
		if _, _, attached := s.endpoint(); !attached {
			select {
			case <-s.headlessSource:
			default:
			}
			continue
		}
		payload := silence
		if buffering && len(s.headlessSource) >= headlessPrebufferSize {
			buffering = false
		}
		if !buffering {
			select {
			case frame := <-s.headlessSource:
				payload = encodePCMU(frame)
			default:
				buffering = true
			}
		}
		sequence++
		timestamp += browserSamplesPerFrame
		if err := s.writePromptRTP(sequence, timestamp, payload); err != nil {
			return err
		}
	}
}

// AnswerHeadless answers a ringing inbound call without a browser and returns
// its PCM audio. owner names the component that answers; it becomes the
// controller of the call, so the web page shows the call as read-only until a
// browser takes it over.
func (s *Service) AnswerHeadless(ctx context.Context, callID, owner string) (*HeadlessAudio, error) {
	callID, owner = strings.TrimSpace(callID), strings.TrimSpace(owner)
	if owner == "" {
		return nil, errors.New("phone: headless answer requires an owner")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	call, err := s.claimHeadless(callID)
	if err != nil {
		return nil, err
	}
	media, lease, err := s.answerHeadlessClaim(ctx, call, owner)
	if err != nil {
		s.releaseAutoAnswerClaim(call)
		return nil, err
	}
	s.startMixedRecording(call, media)
	media.startHeadlessSource(func(sendErr error) {
		logger.Error("桥接通话音频发送失败", "call_id", callID, "err", sendErr)
		s.failMediaAttachment(callID, sendErr)
	})
	return &HeadlessAudio{CallID: callID, MediaID: media.ID, Owner: owner, Lease: lease, session: media}, nil
}

func (s *Service) claimHeadless(callID string) (*activeCall, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	call := s.calls[callID]
	if call == nil || call.terminal || call.view.Direction != "inbound" ||
		call.view.Status != StatusRinging || call.controlPending {
		return nil, errors.New("phone: pending incoming call not found")
	}
	if !call.unbound() {
		return nil, errors.New("phone: call is controlled by another browser")
	}
	call.controlPending = true
	if call.autoAnswerTimer != nil {
		call.autoAnswerTimer.Stop()
		call.autoAnswerTimer = nil
	}
	return call, nil
}

func (s *Service) answerHeadlessClaim(ctx context.Context, call *activeCall, owner string) (*MediaSession, string, error) {
	lease, err := randomToken(32)
	if err != nil {
		return nil, "", err
	}
	media, err := s.media.CreateHeadless(owner)
	if err != nil {
		return nil, "", err
	}
	media.Lease = lease
	s.mu.RLock()
	deviceID, callID, incomingSDP := call.view.DeviceID, call.view.CallID, call.incomingSDP
	s.mu.RUnlock()
	// Same rule as a browser answer: a modem-voice call carries no offer, the
	// backend opens its endpoint while answering and hands it back.
	if incomingSDP != "" || !strings.HasPrefix(callID, "modemvoice-") {
		if err := media.Attach(incomingSDP); err != nil {
			s.media.Remove(media.ID)
			return nil, "", err
		}
	}
	answer, err := s.gateway.AnswerIncomingCall(ctx, voicehost.AnswerRequest{
		DeviceID: deviceID, CallID: callID, SDP: media.PlainSDP(),
	})
	if err != nil {
		s.media.Remove(media.ID)
		return nil, "", err
	}
	if incomingSDP == "" || (answer.OfferSDP != "" && answer.OfferSDP != incomingSDP) {
		if err := media.Attach(answer.OfferSDP); err != nil {
			s.media.Remove(media.ID)
			return nil, "", errors.Join(err, s.gateway.HangupCall(ctx, deviceID, callID))
		}
	}
	s.mu.Lock()
	if s.calls[callID] != call || call.terminal {
		s.mu.Unlock()
		s.media.Remove(media.ID)
		go s.hangupAutoAnsweredCall(deviceID, callID)
		return nil, "", errors.New("phone: incoming call ended while it was being answered")
	}
	call.controlPending = false
	call.owner, call.lease, call.mediaID = owner, lease, media.ID
	s.mediaCalls[media.ID] = callID
	s.mu.Unlock()
	return media, lease, nil
}

// DialHeadless places an outbound call without a browser and returns its PCM
// audio. The audio is up as soon as the backend has an endpoint for it, so a
// ringback tone or an announcement is heard before the far end answers. owner
// names the component that dials; it controls the call like a browser that
// dialed it, and the web page shows the call as read-only until a browser
// takes it over.
func (s *Service) DialHeadless(ctx context.Context, deviceID, callee, owner string) (*HeadlessAudio, error) {
	deviceID, callee, owner = strings.TrimSpace(deviceID), strings.TrimSpace(callee), strings.TrimSpace(owner)
	if owner == "" {
		return nil, errors.New("phone: headless dial requires an owner")
	}
	if deviceID == "" || !calleePattern.MatchString(callee) {
		return nil, errors.New("phone: device and a valid callee are required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	lease, err := randomToken(32)
	if err != nil {
		return nil, err
	}
	media, err := s.media.CreateHeadless(owner)
	if err != nil {
		return nil, err
	}
	media.Lease = lease
	if err := s.reserveDevice(deviceID); err != nil {
		s.media.Remove(media.ID)
		return nil, err
	}
	startedAt := time.Now()
	snapshot, dialErr := s.gateway.BeginCall(ctx, voicehost.BeginCallRequest{
		DeviceID: deviceID, Callee: callee, SDP: media.PlainSDP(),
		CaptureBasePath: s.captureBase(deviceID, startedAt),
	})
	if snapshot.CallID == "" {
		s.releaseDeviceReservation(deviceID)
		s.media.Remove(media.ID)
		if dialErr == nil {
			dialErr = errors.New("phone: the backend did not start the call")
		}
		return nil, dialErr
	}
	call := s.newOutboundCall(StartCallRequest{
		Owner: owner, DeviceID: deviceID, Callee: callee, MediaID: media.ID, Lease: lease,
	}, snapshot, startedAt)
	callID := call.view.CallID
	s.mu.Lock()
	s.calls[callID] = call
	s.deviceCalls[deviceID] = callID
	s.mediaCalls[media.ID] = callID
	pendingEvents := s.pendingEvents[callID]
	delete(s.pendingEvents, callID)
	s.mu.Unlock()
	// Same as a browser dial: a backend that already has an endpoint lets the
	// ringback through before the answer.
	var attachErr error
	if dialErr == nil && snapshot.ClientSDP != "" {
		attachErr = media.Attach(snapshot.ClientSDP)
	}
	s.persist(call.record)
	s.publish("call_started", call)
	for _, event := range pendingEvents {
		s.dispatchCallEvent(event)
	}
	if dialErr != nil || attachErr != nil {
		// A backend may keep the physical call after a failed dial. There is
		// no browser to hang it up, so it is ended here.
		s.abandonHeadlessDial(deviceID, callID, errors.Join(dialErr, attachErr))
		return nil, errors.Join(dialErr, attachErr)
	}
	media.startHeadlessSource(func(sendErr error) {
		logger.Error("桥接通话音频发送失败", "call_id", callID, "err", sendErr)
		s.failMediaAttachment(callID, sendErr)
	})
	return &HeadlessAudio{CallID: callID, MediaID: media.ID, Owner: owner, Lease: lease, session: media}, nil
}

func (s *Service) abandonHeadlessDial(deviceID, callID string, cause error) {
	// Finished first, so the record keeps the cause and not our own hangup.
	s.finishCall(voicehost.CallEvent{
		Type: "CallFailed", DeviceID: deviceID, CallID: callID, Reason: cause.Error(), Time: time.Now(),
	})
	ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
	defer cancel()
	if err := s.gateway.HangupCall(ctx, deviceID, callID); err != nil {
		logger.Error("结束未能拨出的通话失败", "device_id", deviceID, "call_id", callID, "err", err)
	}
}

// RejectUnanswered declines a ringing inbound call that nobody answered yet.
func (s *Service) RejectUnanswered(callID string) error {
	return s.Reject(ControlRequest{CallID: strings.TrimSpace(callID)})
}

// CallSnapshot returns the current view of one call, including a call that
// just ended and is still being finalized.
func (s *Service) CallSnapshot(callID string) (CallView, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	call := s.calls[strings.TrimSpace(callID)]
	if call == nil {
		return CallView{}, false
	}
	return call.snapshot(""), true
}
