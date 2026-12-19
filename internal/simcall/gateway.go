// Package simcall adds simulated calls to a voice gateway. A simulated call
// needs no modem: it rings, can be answered, plays a test tone, echoes what it
// hears one second later and plays back every DTMF digit it is sent. An
// outbound call dialed on the simulated device reaches the same far end, which
// rings for a moment and then picks up.
// It exists to try the call paths (the web page, Telegram call forwarding and
// dialing from Telegram) before a device with a baseband module is available.
// Simulated calls are off until SetEnabled switches them on.
package simcall

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
)

const (
	// CallIDPrefix marks the calls this package owns. Every other call is
	// passed to the wrapped gateway untouched.
	CallIDPrefix = "sim-"
	// DefaultDeviceID is the device a simulated call rings on when the caller
	// does not name a real one.
	DefaultDeviceID = "sim"

	defaultCaller      = "10000000000"
	defaultRingTimeout = 60 * time.Second
	defaultMaxDuration = 10 * time.Minute
	maxRingTimeout     = 5 * time.Minute
	maxCallDuration    = time.Hour
	finishedCallsKept  = 8

	// BusyCalleeSuffix and NoAnswerCalleeSuffix are endings of a dialed number
	// that make the simulated far end decline the call or never pick it up,
	// so those outcomes can be tried too. Any other number is picked up.
	BusyCalleeSuffix     = "486"
	NoAnswerCalleeSuffix = "408"

	defaultAnswerDelay = 4 * time.Second
	busyAfter          = 2 * time.Second
	noAnswerAfter      = 20 * time.Second
	alertingAfter      = 200 * time.Millisecond
)

// Backend is the voice gateway behind the simulator.
type Backend interface {
	SubscribeIncomingCalls(func(voicehost.IncomingCall)) func()
	SubscribeCallEvents(func(voicehost.CallEvent)) func()
	BeginCall(context.Context, voicehost.BeginCallRequest) (voicehost.CallSnapshot, error)
	ActiveCall(deviceID string) *voicehost.CallSnapshot
	AnswerIncomingCall(context.Context, voicehost.AnswerRequest) (voicehost.AnswerResult, error)
	RejectIncomingCall(voicehost.RejectRequest) error
	HangupCall(context.Context, string, string) error
	SendCallDTMF(string, string, string) error
	HoldCall(context.Context, string, string) error
	ResumeCall(context.Context, string, string) error
	SwitchCall(string, string) error
	StartCallCapture(string, string, string) error
}

// Request describes one simulated inbound call.
type Request struct {
	DeviceID    string
	Caller      string
	Callee      string
	RingTimeout time.Duration
	MaxDuration time.Duration
}

// Status is what a simulated call looks like from outside.
type Status struct {
	CallID   string `json:"call_id"`
	DeviceID string `json:"device_id"`
	// Direction is "inbound" for a call that rings on the device and
	// "outbound" for one dialed from it. Caller is empty on an outbound call.
	Direction  string     `json:"direction"`
	Caller     string     `json:"caller"`
	Callee     string     `json:"callee,omitempty"`
	State      string     `json:"state"`
	StartedAt  time.Time  `json:"started_at"`
	AnsweredAt *time.Time `json:"answered_at,omitempty"`
	EndedAt    *time.Time `json:"ended_at,omitempty"`
	EndReason  string     `json:"end_reason,omitempty"`
	// Digits are the DTMF digits the call received, in order.
	Digits string `json:"digits"`
	// FramesReceived and PeakLevel describe the audio the answering side sent:
	// 20 ms frames and the loudest sample (0-32767).
	FramesReceived uint64 `json:"frames_received"`
	PeakLevel      int    `json:"peak_level"`
	Held           bool   `json:"held"`
}

// Gateway serves simulated calls itself and everything else from inner.
type Gateway struct {
	inner Backend
	// OutboundAnswerDelay is how long the far end of an outbound simulated
	// call rings before it picks up. Zero means four seconds. Set it before
	// the gateway is used.
	OutboundAnswerDelay time.Duration

	mu       sync.Mutex
	enabled  bool
	nextSub  uint64
	incoming map[uint64]func(voicehost.IncomingCall)
	events   map[uint64]func(voicehost.CallEvent)
	calls    map[string]*call
	finished []Status
}

// New wraps inner. inner may be nil, which leaves only simulated calls.
func New(inner Backend) *Gateway {
	return &Gateway{
		inner:    inner,
		incoming: make(map[uint64]func(voicehost.IncomingCall)),
		events:   make(map[uint64]func(voicehost.CallEvent)),
		calls:    make(map[string]*call),
	}
}

func owns(callID string) bool { return strings.HasPrefix(callID, CallIDPrefix) }

// SetEnabled switches simulated calls on or off. Switching them off ends the
// simulated calls that are still up; calls of the wrapped gateway go on.
func (g *Gateway) SetEnabled(enabled bool) {
	g.mu.Lock()
	g.enabled = enabled
	g.mu.Unlock()
	if !enabled {
		g.endAll("service_stop")
	}
}

// Enabled reports whether simulated calls can be started.
func (g *Gateway) Enabled() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.enabled
}

// Start rings a new simulated call. Only one simulated call rings or talks on
// a device at a time.
func (g *Gateway) Start(request Request) (Status, error) {
	if !g.Enabled() {
		return Status{}, ErrDisabled
	}
	request = normalizeRequest(request)
	token := make([]byte, 6)
	if _, err := rand.Read(token); err != nil {
		return Status{}, fmt.Errorf("simcall: generate call ID: %w", err)
	}
	connection, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return Status{}, fmt.Errorf("simcall: open RTP endpoint: %w", err)
	}
	created := newCall(g, CallIDPrefix+hex.EncodeToString(token), request, connection)
	// An unanswered call gives up like a real caller would.
	created.ringTimer = time.AfterFunc(request.RingTimeout, func() {
		g.finish(created.id, "CallCanceled", "remote_cancel", stateRinging)
	})
	g.mu.Lock()
	if err := g.admitLocked(request.DeviceID); err != nil {
		g.mu.Unlock()
		created.ringTimer.Stop()
		_ = connection.Close()
		return Status{}, err
	}
	g.calls[created.id] = created
	g.mu.Unlock()

	g.emitIncoming(voicehost.IncomingCall{
		DeviceID: created.deviceID, CallID: created.id, Caller: created.caller, Callee: created.callee,
		OfferSDP: created.offerSDP(), ReceivedAt: created.startedAt, State: "ringing",
	})
	return created.status(), nil
}

func normalizeRequest(request Request) Request {
	request.DeviceID = strings.TrimSpace(request.DeviceID)
	if request.DeviceID == "" {
		request.DeviceID = DefaultDeviceID
	}
	request.Caller = strings.TrimSpace(request.Caller)
	if request.Caller == "" {
		request.Caller = defaultCaller
	}
	request.Callee = strings.TrimSpace(request.Callee)
	if request.RingTimeout <= 0 {
		request.RingTimeout = defaultRingTimeout
	}
	request.RingTimeout = min(request.RingTimeout, maxRingTimeout)
	if request.MaxDuration <= 0 {
		request.MaxDuration = defaultMaxDuration
	}
	request.MaxDuration = min(request.MaxDuration, maxCallDuration)
	return request
}

// Calls lists the live simulated calls first, then the most recent finished
// ones, so the digits of a call that just ended can still be read.
func (g *Gateway) Calls() []Status {
	g.mu.Lock()
	live := make([]Status, 0, len(g.calls))
	for _, current := range g.calls {
		live = append(live, current.status())
	}
	finished := append([]Status(nil), g.finished...)
	g.mu.Unlock()
	sort.Slice(live, func(i, j int) bool { return live[i].StartedAt.After(live[j].StartedAt) })
	return append(live, finished...)
}

// Call returns one simulated call, live or recently finished.
func (g *Gateway) Call(callID string) (Status, bool) {
	for _, status := range g.Calls() {
		if status.CallID == callID {
			return status, true
		}
	}
	return Status{}, false
}

// RemoteHangup ends a simulated call the way the far end would: by hanging up
// while it talks, or by giving up while it still rings.
func (g *Gateway) RemoteHangup(callID string) error {
	g.mu.Lock()
	current := g.calls[callID]
	g.mu.Unlock()
	if current == nil {
		return fmt.Errorf("simcall: call %s not found", callID)
	}
	if current.currentState() == stateRinging {
		if current.outbound {
			// The far end of an outbound call declines it.
			g.finish(callID, "CallFailed", "busy", "")
			return nil
		}
		g.finish(callID, "CallCanceled", "remote_cancel", "")
		return nil
	}
	g.finish(callID, "CallEnded", "remote_bye", "")
	return nil
}

// RemoteAnswer makes the far end of an outbound simulated call pick up now,
// without waiting for its answer delay.
func (g *Gateway) RemoteAnswer(callID string) error {
	current, err := g.lookup(callID)
	if err != nil {
		return err
	}
	if !current.outbound {
		return fmt.Errorf("simcall: call %s is an incoming call", callID)
	}
	if !current.connect(nil) {
		return fmt.Errorf("simcall: call %s is not ringing", callID)
	}
	g.emitEvent(voicehost.CallEvent{
		Type: "CallAnswered", DeviceID: current.deviceID, CallID: current.id, Callee: current.callee,
		Direction: "outbound", State: "connected", AudioCodec: "PCMU", Time: time.Now(),
	})
	return nil
}

// dial places an outbound call from the simulated device. The far end rings,
// which the dialing side hears as a ringback tone, and then picks up; numbers
// ending in BusyCalleeSuffix or NoAnswerCalleeSuffix decline or never answer.
func (g *Gateway) dial(request voicehost.BeginCallRequest) (voicehost.CallSnapshot, error) {
	if !g.Enabled() {
		return voicehost.CallSnapshot{}, ErrDisabled
	}
	callee := strings.TrimSpace(request.Callee)
	if callee == "" {
		return voicehost.CallSnapshot{}, errors.New("simcall: a number to dial is required")
	}
	target, err := parseAudioTarget(request.SDP)
	if err != nil {
		return voicehost.CallSnapshot{}, err
	}
	token := make([]byte, 6)
	if _, err := rand.Read(token); err != nil {
		return voicehost.CallSnapshot{}, fmt.Errorf("simcall: generate call ID: %w", err)
	}
	connection, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return voicehost.CallSnapshot{}, fmt.Errorf("simcall: open RTP endpoint: %w", err)
	}
	id := CallIDPrefix + hex.EncodeToString(token)
	created := newCall(g, id, normalizeRequest(Request{DeviceID: DefaultDeviceID, Callee: callee}), connection)
	created.outbound, created.caller, created.target = true, "", target
	switch {
	case strings.HasSuffix(callee, BusyCalleeSuffix):
		created.ringTimer = time.AfterFunc(busyAfter, func() { g.finish(id, "CallFailed", "busy", stateRinging) })
	case strings.HasSuffix(callee, NoAnswerCalleeSuffix):
		created.ringTimer = time.AfterFunc(noAnswerAfter, func() { g.finish(id, "CallFailed", "no_answer", stateRinging) })
	default:
		delay := g.OutboundAnswerDelay
		if delay <= 0 {
			delay = defaultAnswerDelay
		}
		created.ringTimer = time.AfterFunc(delay, func() { _ = g.RemoteAnswer(id) })
	}
	g.mu.Lock()
	if err := g.admitLocked(created.deviceID); err != nil {
		g.mu.Unlock()
		created.ringTimer.Stop()
		_ = connection.Close()
		return voicehost.CallSnapshot{}, err
	}
	g.calls[id] = created
	g.mu.Unlock()
	go created.receive()
	go created.transmit()
	// The far end starts ringing a moment after the number is dialed.
	time.AfterFunc(alertingAfter, func() {
		if current, err := g.lookup(id); err == nil && current.currentState() == stateRinging {
			g.emitEvent(voicehost.CallEvent{
				Type: "CallRinging", DeviceID: created.deviceID, CallID: id, Callee: callee,
				Direction: "outbound", State: "ringing", Time: time.Now(),
			})
		}
	})
	return created.snapshot(), nil
}

// admitLocked reports why a new simulated call on deviceID cannot start, if
// it cannot. The caller holds g.mu.
func (g *Gateway) admitLocked(deviceID string) error {
	if !g.enabled {
		return ErrDisabled
	}
	for _, existing := range g.calls {
		if existing.deviceID == deviceID {
			return fmt.Errorf("%w: %s", ErrDeviceBusy, deviceID)
		}
	}
	return nil
}

// Close ends every simulated call. The wrapped gateway is not touched.
func (g *Gateway) Close() {
	g.endAll("service_stop")
}

func (g *Gateway) endAll(reason string) {
	g.mu.Lock()
	ids := make([]string, 0, len(g.calls))
	for id := range g.calls {
		ids = append(ids, id)
	}
	g.mu.Unlock()
	for _, id := range ids {
		g.finish(id, "CallEnded", reason, "")
	}
}

// finish ends a call once. onlyInState, when set, makes it a no-op unless the
// call is still in that state: a ring timeout must not end an answered call.
func (g *Gateway) finish(callID, eventType, reason string, onlyInState callState) {
	g.mu.Lock()
	current := g.calls[callID]
	if current == nil || (onlyInState != "" && current.currentState() != onlyInState) {
		g.mu.Unlock()
		return
	}
	delete(g.calls, callID)
	current.close(reason)
	g.finished = append([]Status{current.status()}, g.finished...)
	if len(g.finished) > finishedCallsKept {
		g.finished = g.finished[:finishedCallsKept]
	}
	g.mu.Unlock()
	now := time.Now()
	g.emitEvent(voicehost.CallEvent{
		Type: eventType, DeviceID: current.deviceID, CallID: callID, Caller: current.caller,
		Callee: current.callee, Reason: reason, Direction: current.direction(), State: "completed", Time: now,
	})
	g.emitEvent(voicehost.CallEvent{
		Type: "CallFinalized", DeviceID: current.deviceID, CallID: callID, AudioCodec: "PCMU", Time: now,
	})
}

func (g *Gateway) lookup(callID string) (*call, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	current := g.calls[callID]
	if current == nil {
		return nil, fmt.Errorf("simcall: call %s not found", callID)
	}
	return current, nil
}

func (g *Gateway) emitIncoming(incoming voicehost.IncomingCall) {
	g.mu.Lock()
	handlers := make([]func(voicehost.IncomingCall), 0, len(g.incoming))
	for _, handler := range g.incoming {
		handlers = append(handlers, handler)
	}
	g.mu.Unlock()
	for _, handler := range handlers {
		handler(incoming)
	}
}

func (g *Gateway) emitEvent(event voicehost.CallEvent) {
	g.mu.Lock()
	handlers := make([]func(voicehost.CallEvent), 0, len(g.events))
	for _, handler := range g.events {
		handlers = append(handlers, handler)
	}
	g.mu.Unlock()
	for _, handler := range handlers {
		handler(event)
	}
}

func (g *Gateway) SubscribeIncomingCalls(handler func(voicehost.IncomingCall)) func() {
	g.mu.Lock()
	g.nextSub++
	id := g.nextSub
	g.incoming[id] = handler
	g.mu.Unlock()
	var innerUnsubscribe func()
	if g.inner != nil {
		innerUnsubscribe = g.inner.SubscribeIncomingCalls(handler)
	}
	return func() {
		g.mu.Lock()
		delete(g.incoming, id)
		g.mu.Unlock()
		if innerUnsubscribe != nil {
			innerUnsubscribe()
		}
	}
}

func (g *Gateway) SubscribeCallEvents(handler func(voicehost.CallEvent)) func() {
	g.mu.Lock()
	g.nextSub++
	id := g.nextSub
	g.events[id] = handler
	g.mu.Unlock()
	var innerUnsubscribe func()
	if g.inner != nil {
		innerUnsubscribe = g.inner.SubscribeCallEvents(handler)
	}
	return func() {
		g.mu.Lock()
		delete(g.events, id)
		g.mu.Unlock()
		if innerUnsubscribe != nil {
			innerUnsubscribe()
		}
	}
}

var errNoBackend = errors.New("simcall: no voice backend is configured")

// ErrDeviceBusy is returned when the device already rings or talks on a
// simulated call.
var ErrDeviceBusy = errors.New("simcall: device already has a simulated call")

// ErrDisabled is returned while simulated calls are switched off.
var ErrDisabled = errors.New("simcall: simulated calls are switched off")

// BeginCall dials on the simulated device itself; every other device belongs
// to the wrapped gateway.
func (g *Gateway) BeginCall(ctx context.Context, request voicehost.BeginCallRequest) (voicehost.CallSnapshot, error) {
	if strings.TrimSpace(request.DeviceID) == DefaultDeviceID {
		return g.dial(request)
	}
	if g.inner == nil {
		return voicehost.CallSnapshot{}, errNoBackend
	}
	return g.inner.BeginCall(ctx, request)
}

func (g *Gateway) ActiveCall(deviceID string) *voicehost.CallSnapshot {
	g.mu.Lock()
	for _, current := range g.calls {
		if current.deviceID == deviceID {
			snapshot := current.snapshot()
			g.mu.Unlock()
			return &snapshot
		}
	}
	g.mu.Unlock()
	if g.inner == nil {
		return nil
	}
	return g.inner.ActiveCall(deviceID)
}

func (g *Gateway) AnswerIncomingCall(ctx context.Context, request voicehost.AnswerRequest) (voicehost.AnswerResult, error) {
	if !owns(request.CallID) {
		if g.inner == nil {
			return voicehost.AnswerResult{}, errNoBackend
		}
		return g.inner.AnswerIncomingCall(ctx, request)
	}
	current, err := g.lookup(request.CallID)
	if err != nil {
		return voicehost.AnswerResult{}, err
	}
	if err := current.answer(request.SDP); err != nil {
		return voicehost.AnswerResult{}, err
	}
	g.emitEvent(voicehost.CallEvent{
		Type: "CallAnswered", DeviceID: current.deviceID, CallID: current.id, Caller: current.caller,
		Callee: current.callee, Direction: "inbound", State: "connected", AudioCodec: "PCMU", Time: time.Now(),
	})
	return voicehost.AnswerResult{CallID: current.id, OfferSDP: current.offerSDP(), State: "connected"}, nil
}

func (g *Gateway) RejectIncomingCall(request voicehost.RejectRequest) error {
	if !owns(request.CallID) {
		if g.inner == nil {
			return errNoBackend
		}
		return g.inner.RejectIncomingCall(request)
	}
	if _, err := g.lookup(request.CallID); err != nil {
		return err
	}
	g.finish(request.CallID, "CallCanceled", "local_reject", "")
	return nil
}

func (g *Gateway) HangupCall(ctx context.Context, deviceID, callID string) error {
	if !owns(callID) {
		if g.inner == nil {
			return errNoBackend
		}
		return g.inner.HangupCall(ctx, deviceID, callID)
	}
	// Hanging up a call that is already gone is not an error: the far end may
	// have left a moment earlier.
	g.finish(callID, "CallEnded", "local_hangup", "")
	return nil
}

func (g *Gateway) SendCallDTMF(deviceID, callID, digit string) error {
	if !owns(callID) {
		if g.inner == nil {
			return errNoBackend
		}
		return g.inner.SendCallDTMF(deviceID, callID, digit)
	}
	current, err := g.lookup(callID)
	if err != nil {
		return err
	}
	return current.receiveDigit(digit)
}

func (g *Gateway) HoldCall(ctx context.Context, deviceID, callID string) error {
	return g.setHold(ctx, deviceID, callID, true)
}

func (g *Gateway) ResumeCall(ctx context.Context, deviceID, callID string) error {
	return g.setHold(ctx, deviceID, callID, false)
}

func (g *Gateway) setHold(ctx context.Context, deviceID, callID string, held bool) error {
	if !owns(callID) {
		if g.inner == nil {
			return errNoBackend
		}
		if held {
			return g.inner.HoldCall(ctx, deviceID, callID)
		}
		return g.inner.ResumeCall(ctx, deviceID, callID)
	}
	current, err := g.lookup(callID)
	if err != nil {
		return err
	}
	if err := current.setHeld(held); err != nil {
		return err
	}
	g.emitEvent(voicehost.CallEvent{
		Type: "CallMediaUpdated", DeviceID: current.deviceID, CallID: callID,
		State: "connected", Held: held, Time: time.Now(),
	})
	return nil
}

func (g *Gateway) SwitchCall(deviceID, callID string) error {
	if !owns(callID) {
		if g.inner == nil {
			return errNoBackend
		}
		return g.inner.SwitchCall(deviceID, callID)
	}
	return errors.New("simcall: a simulated call has no second call to switch to")
}

func (g *Gateway) StartCallCapture(deviceID, callID, basePath string) error {
	if !owns(callID) {
		if g.inner == nil {
			return errors.ErrUnsupported
		}
		return g.inner.StartCallCapture(deviceID, callID, basePath)
	}
	return errors.ErrUnsupported
}

// UpdateCallMedia follows a media session change, for example a browser that
// takes an answered call over.
func (g *Gateway) UpdateCallMedia(deviceID, callID, sdp string) error {
	if !owns(callID) {
		if updater, ok := g.inner.(interface {
			UpdateCallMedia(string, string, string) error
		}); ok {
			return updater.UpdateCallMedia(deviceID, callID, sdp)
		}
		return nil
	}
	current, err := g.lookup(callID)
	if err != nil {
		return err
	}
	return current.setTarget(sdp)
}

// AttachCallMedia belongs to backends whose calls carry no offer. Simulated
// calls always carry one, so only the wrapped gateway can need it.
func (g *Gateway) AttachCallMedia(deviceID, callID, sdp string) (string, error) {
	if owns(callID) {
		current, err := g.lookup(callID)
		if err != nil {
			return "", err
		}
		return current.offerSDP(), nil
	}
	if attacher, ok := g.inner.(interface {
		AttachCallMedia(deviceID, callID, sdp string) (string, error)
	}); ok {
		return attacher.AttachCallMedia(deviceID, callID, sdp)
	}
	return "", nil
}
