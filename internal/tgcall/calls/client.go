package calls

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"io"
	"math/big"
	"sync"
	"time"

	"github.com/go-faster/errors"
	"github.com/gotd/log"
	"github.com/gotd/td/tg"
)

// Library versions advertised in phone.requestCall and acceptCall. The server
// picks the best one both sides list, and that string selects the signaling
// protocol in tgcalls: "8.0.0" and "9.0.0" mean V2, sequenced messages sent
// through phone.sendSignalingData. Newer strings select V3, which gzips the
// messages and tunnels them over SCTP, and is not implemented here.
var libraryVersions = []string{"9.0.0", "8.0.0"}

const (
	minLayer = 65
	maxLayer = 92

	earlySignalLimit = 64

	// A message without an acknowledgement is repeated after
	// defaultResendAfter, as tgcalls does, at most maxSignalSends times.
	defaultResendAfter = 3 * time.Second
	maxSignalSends     = 8
)

var defaultSTUNServers = []string{"stun.l.google.com:19302", "stun.cloudflare.com:3478"}

var (
	// ErrBusy is returned when a call is requested while another is active.
	ErrBusy = errors.New("another call is in progress")
	// ErrNoRelay is returned when the peer's privacy settings forbid a
	// direct connection and Telegram offers no relay this package can use.
	ErrNoRelay = errors.New("the peer does not allow peer-to-peer calls and no usable relay is offered")
)

// Options configures a Client.
type Options struct {
	// Logger is used for diagnostics. Defaults to a no-op logger.
	Logger log.Logger
	// Random is the entropy source for DH exponents. Defaults to crypto/rand.
	Random io.Reader
	// UDPPort pins the local media port, so it can be forwarded on a router.
	// Zero lets the system choose.
	UDPPort int
	// STUNServers are asked for the public address after the servers
	// Telegram names for the call. Nil uses public defaults; an empty,
	// non-nil list uses none.
	STUNServers []string
	// SignalingResendAfter is how long a signaling message may stay
	// unacknowledged before it is sent again. Zero means three seconds.
	SignalingResendAfter time.Duration

	// IncludeLoopback offers loopback candidates, for tests that run both
	// peers on one host.
	IncludeLoopback bool
}

func (o *Options) setDefaults() {
	if o.Logger == nil {
		o.Logger = log.Nop
	}
	if o.Random == nil {
		o.Random = rand.Reader
	}
	if o.STUNServers == nil {
		o.STUNServers = defaultSTUNServers
	}
	if o.SignalingResendAfter <= 0 {
		o.SignalingResendAfter = defaultResendAfter
	}
}

// EndReason says why a call ended.
type EndReason int

const (
	// EndNone means the call has not ended.
	EndNone EndReason = iota
	// EndBusy means the peer declined the call or was busy.
	EndBusy
	// EndMissed means the call was not answered.
	EndMissed
	// EndHangup means a party hung up.
	EndHangup
	// EndDisconnect means the connection was lost.
	EndDisconnect
	// EndFailed means the call could not be set up.
	EndFailed
)

func (r EndReason) String() string {
	switch r {
	case EndBusy:
		return "busy"
	case EndMissed:
		return "missed"
	case EndHangup:
		return "hangup"
	case EndDisconnect:
		return "disconnect"
	case EndFailed:
		return "failed"
	default:
		return "none"
	}
}

func (r EndReason) tl() tg.PhoneCallDiscardReasonClass {
	switch r {
	case EndBusy:
		return &tg.PhoneCallDiscardReasonBusy{}
	case EndMissed:
		return &tg.PhoneCallDiscardReasonMissed{}
	case EndDisconnect, EndFailed:
		return &tg.PhoneCallDiscardReasonDisconnect{}
	default:
		return &tg.PhoneCallDiscardReasonHangup{}
	}
}

func endReasonOf(reason tg.PhoneCallDiscardReasonClass) EndReason {
	switch reason.(type) {
	case *tg.PhoneCallDiscardReasonBusy:
		return EndBusy
	case *tg.PhoneCallDiscardReasonMissed:
		return EndMissed
	case *tg.PhoneCallDiscardReasonDisconnect:
		return EndDisconnect
	default:
		return EndHangup
	}
}

// EndedError is returned by Wait when the call ended before it connected.
type EndedError struct {
	Reason EndReason
	// Remote is true when the peer or the server ended the call.
	Remote bool
}

func (e *EndedError) Error() string { return "call ended: " + e.Reason.String() }

// Client places and answers Telegram 1:1 voice calls, one at a time, and
// routes the call updates of the account into the active call.
type Client struct {
	api     *tg.Client
	log     log.Helper
	rand    io.Reader
	options Options

	mu         sync.Mutex
	onIncoming func(*IncomingCall)
	call       *Call
}

// NewClient returns a Client that sends its requests through api.
func NewClient(api *tg.Client, options Options) *Client {
	options.setDefaults()
	return &Client{api: api, log: log.For(options.Logger), rand: options.Random, options: options}
}

// OnIncoming registers a callback for calls requested by a peer. Without it
// incoming calls are left alone, for another device of the account to answer.
func (c *Client) OnIncoming(handler func(*IncomingCall)) {
	c.mu.Lock()
	c.onIncoming = handler
	c.mu.Unlock()
}

// Register installs the call update handlers on the dispatcher.
func (c *Client) Register(dispatcher tg.UpdateDispatcher) {
	dispatcher.OnPhoneCall(func(ctx context.Context, _ tg.Entities, update *tg.UpdatePhoneCall) error {
		return c.Handle(ctx, update)
	})
	dispatcher.OnPhoneCallSignalingData(func(ctx context.Context, _ tg.Entities, update *tg.UpdatePhoneCallSignalingData) error {
		return c.HandleSignalingData(ctx, update)
	})
}

// Active returns the call in progress, or nil.
func (c *Client) Active() *Call {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.call
}

func (c *Client) activeWithID(id int64) *Call {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.call == nil || c.call.ID() != id {
		return nil
	}
	return c.call
}

// Handle routes an updatePhoneCall. Updates of a call other than the active
// one are ignored, so a late update of an earlier call cannot end this one.
func (c *Client) Handle(ctx context.Context, update *tg.UpdatePhoneCall) error {
	if c.deferUntilDialed(update) {
		return nil
	}
	switch phoneCall := update.PhoneCall.(type) {
	case *tg.PhoneCallRequested:
		c.mu.Lock()
		handler := c.onIncoming
		c.mu.Unlock()
		if handler != nil {
			handler(&IncomingCall{client: c, request: phoneCall})
		}
	case *tg.PhoneCallWaiting:
		if call := c.activeWithID(phoneCall.ID); call != nil && phoneCall.ReceiveDate != 0 {
			call.ringOnce.Do(func() { close(call.ringing) })
		}
	case *tg.PhoneCallAccepted:
		if call := c.activeWithID(phoneCall.ID); call != nil {
			trySend(call.accepted, phoneCall)
		}
	case *tg.PhoneCall:
		if call := c.activeWithID(phoneCall.ID); call != nil {
			trySend(call.confirmed, phoneCall)
		}
	case *tg.PhoneCallDiscarded:
		if call := c.activeWithID(phoneCall.ID); call != nil {
			call.finish(endReasonOf(phoneCall.Reason), true)
		}
	default:
		c.log.Debug(ctx, "Unhandled phone call update", log.String("type", update.PhoneCall.TypeName()))
	}
	return nil
}

// deferUntilDialed keeps an update that arrives while our own call request is
// still in flight. Until phone.requestCall has answered, the ID of the call is
// not known, so the update cannot be matched yet; the answer and the updates
// travel separately and may be handled in either order.
func (c *Client) deferUntilDialed(update *tg.UpdatePhoneCall) bool {
	if _, requested := update.PhoneCall.(*tg.PhoneCallRequested); requested {
		return false
	}
	c.mu.Lock()
	call := c.call
	c.mu.Unlock()
	if call == nil || !call.isCaller {
		return false
	}
	call.mu.Lock()
	defer call.mu.Unlock()
	if call.peer.ID != 0 || call.reason != EndNone {
		return false
	}
	if len(call.deferred) < earlySignalLimit {
		call.deferred = append(call.deferred, update)
	}
	return true
}

// HandleSignalingData decrypts a signaling packet of the active call, feeds
// its messages to the media connection and acknowledges them.
func (c *Client) HandleSignalingData(ctx context.Context, update *tg.UpdatePhoneCallSignalingData) error {
	call := c.activeWithID(update.PhoneCallID)
	if call == nil {
		c.log.Debug(ctx, "Dropping signaling data: no matching call")
		return nil
	}
	call.mu.Lock()
	sig, conn := call.sig, call.conn
	if sig == nil || conn == nil {
		// The peer may speak before our side of the transport exists.
		if len(call.early) < earlySignalLimit {
			call.early = append(call.early, append([]byte(nil), update.Data...))
		}
		call.mu.Unlock()
		return nil
	}
	call.mu.Unlock()
	c.deliverSignal(ctx, call, sig, conn, update.Data)
	return nil
}

func (c *Client) deliverSignal(ctx context.Context, call *Call, sig *signalingEncryption, conn *Conn, packet []byte) {
	messages, err := sig.decryptMessages(packet)
	if err != nil {
		c.log.Debug(ctx, "Drop signaling", log.Error(err))
		return
	}
	for _, plain := range messages {
		if err := conn.onSignal(plain); err != nil {
			c.log.Warn(ctx, "Handle signaling", log.Error(err))
		}
	}
	sequences := sig.drainAcks()
	if len(sequences) == 0 {
		return
	}
	acks, err := sig.encryptAcks(sequences)
	if err != nil || acks == nil {
		return
	}
	if _, err := c.api.PhoneSendSignalingData(ctx, &tg.PhoneSendSignalingDataRequest{
		Peer: call.input(), Data: acks,
	}); err != nil {
		c.log.Debug(ctx, "Send acks", log.Error(err))
	}
}

// Call is one phone call, from the request until it ends.
type Call struct {
	client   *Client
	isCaller bool

	dh     *dhConfig
	secret *big.Int
	gA     []byte

	accepted  chan *tg.PhoneCallAccepted
	confirmed chan *tg.PhoneCall
	ringing   chan struct{}
	ringOnce  sync.Once
	ended     chan struct{}

	mu          sync.Mutex
	peer        tg.InputPhoneCall
	sig         *signalingEncryption
	conn        *Conn
	early       [][]byte
	deferred    []*tg.UpdatePhoneCall
	reason      EndReason
	remoteEnded bool
	connectedAt time.Time
}

func newCall(client *Client, isCaller bool) *Call {
	return &Call{
		client: client, isCaller: isCaller,
		accepted:  make(chan *tg.PhoneCallAccepted, 1),
		confirmed: make(chan *tg.PhoneCall, 1),
		ringing:   make(chan struct{}),
		ended:     make(chan struct{}),
	}
}

// ID returns the Telegram ID of the call.
func (call *Call) ID() int64 { return call.input().ID }

func (call *Call) input() tg.InputPhoneCall {
	call.mu.Lock()
	defer call.mu.Unlock()
	return call.peer
}

// Ringing is closed once the peer's device reported that it rings.
func (call *Call) Ringing() <-chan struct{} { return call.ringing }

// Ended is closed when the call is over, whoever ended it.
func (call *Call) Ended() <-chan struct{} { return call.ended }

// EndReason reports why the call ended and whether the far side ended it.
// It returns EndNone while the call is alive.
func (call *Call) EndReason() (reason EndReason, remote bool) {
	call.mu.Lock()
	defer call.mu.Unlock()
	return call.reason, call.remoteEnded
}

func (call *Call) endedError() error {
	reason, remote := call.EndReason()
	return &EndedError{Reason: reason, Remote: remote}
}

// finish marks the call as over, closes its transport and frees the client
// for the next call. Only the first call has an effect.
func (call *Call) finish(reason EndReason, remote bool) bool {
	call.mu.Lock()
	if call.reason != EndNone {
		call.mu.Unlock()
		return false
	}
	call.reason, call.remoteEnded = reason, remote
	conn := call.conn
	close(call.ended)
	call.mu.Unlock()

	client := call.client
	client.mu.Lock()
	if client.call == call {
		client.call = nil
	}
	client.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
	return true
}

// Dial requests a call to user. It returns once Telegram accepted the request,
// which is when the peer's devices start to ring. Follow it with Wait.
func (c *Client) Dial(ctx context.Context, user tg.InputUserClass) (*Call, error) {
	call := newCall(c, true)
	c.mu.Lock()
	if c.call != nil {
		c.mu.Unlock()
		return nil, ErrBusy
	}
	c.call = call
	c.mu.Unlock()

	fail := func(err error) (*Call, error) {
		call.finish(EndFailed, false)
		return nil, err
	}
	dh, serverRandom, err := getDHConfig(ctx, c.api)
	if err != nil {
		return fail(err)
	}
	secret, public, err := dh.randomExp(c.rand, serverRandom)
	if err != nil {
		return fail(err)
	}
	call.dh, call.secret, call.gA = dh, secret, pad(public)

	result, err := c.api.PhoneRequestCall(ctx, &tg.PhoneRequestCallRequest{
		UserID: user, RandomID: int(randomInt31()), GAHash: gAHash(call.gA), Protocol: callProtocol(),
	})
	if err != nil {
		return fail(errors.Wrap(err, "request call"))
	}
	switch phoneCall := result.PhoneCall.(type) {
	case *tg.PhoneCallWaiting:
		call.mu.Lock()
		call.peer = tg.InputPhoneCall{ID: phoneCall.ID, AccessHash: phoneCall.AccessHash}
		deferred := call.deferred
		call.deferred = nil
		call.mu.Unlock()
		if phoneCall.ReceiveDate != 0 {
			call.ringOnce.Do(func() { close(call.ringing) })
		}
		// Updates that overtook the answer to the request.
		for _, update := range deferred {
			_ = c.Handle(ctx, update)
		}
	case *tg.PhoneCallDiscarded:
		call.finish(endReasonOf(phoneCall.Reason), true)
		return nil, call.endedError()
	default:
		return fail(errors.Errorf("unexpected request-call response %T", result.PhoneCall))
	}
	return call, nil
}

func (call *Call) setPeer(peer tg.InputPhoneCall) {
	call.mu.Lock()
	call.peer = peer
	call.mu.Unlock()
}

// Wait blocks until the peer picked the call up and the keys are confirmed,
// then returns the media connection; watch its OnConnected for the moment
// audio can flow. If the call ends first it returns an *EndedError. A done
// context only stops the waiting: the call keeps ringing until Discard.
func (call *Call) Wait(ctx context.Context) (*Conn, error) {
	if !call.isCaller {
		return nil, errors.New("Wait is for outgoing calls")
	}
	c := call.client
	var accepted *tg.PhoneCallAccepted
	select {
	case accepted = <-call.accepted:
	case <-call.ended:
		return nil, call.endedError()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	key, fingerprint, err := call.dh.computeKey(accepted.GB, call.secret)
	if err != nil {
		call.abort(ctx)
		return nil, err
	}
	call.setPeer(tg.InputPhoneCall{ID: accepted.ID, AccessHash: accepted.AccessHash})
	confirmation, err := c.api.PhoneConfirmCall(ctx, &tg.PhoneConfirmCallRequest{
		Peer: call.input(), GA: call.gA, KeyFingerprint: fingerprint, Protocol: callProtocol(),
	})
	if err != nil {
		call.abort(ctx)
		return nil, errors.Wrap(err, "confirm call")
	}
	phoneCall, ok := confirmation.PhoneCall.(*tg.PhoneCall)
	if !ok {
		call.abort(ctx)
		return nil, errors.Errorf("unexpected confirm-call response %T", confirmation.PhoneCall)
	}
	conn, err := call.startConn(key, phoneCall)
	if err != nil {
		call.abort(ctx)
		return nil, err
	}
	return conn, nil
}

// abort ends a call that failed locally, telling the peer it was cut off.
func (call *Call) abort(ctx context.Context) {
	_ = call.Discard(context.WithoutCancel(ctx), EndFailed)
}

// startConn creates the transport of an agreed call and starts the handshake.
func (call *Call) startConn(key []byte, phoneCall *tg.PhoneCall) (*Conn, error) {
	c := call.client
	servers := iceServers(phoneCall.Connections, c.options.STUNServers)
	relayOnly := !phoneCall.P2PAllowed
	turn, stun := countServers(servers)
	c.log.Debug(context.Background(), "Call transport",
		log.Bool("p2p_allowed", phoneCall.P2PAllowed), log.Int("turn", turn), log.Int("stun", stun),
		log.Int("reflectors", countReflectors(phoneCall.Connections)))
	if relayOnly && !hasRelay(servers) {
		return nil, ErrNoRelay
	}
	conn := newConn(call.isCaller, c.log, transportOptions{
		udpPort: c.options.UDPPort, stunServers: c.options.STUNServers,
		includeLoopback: c.options.IncludeLoopback,
	})
	sig := newSignalingEncryption(key, call.isCaller)
	conn.emit = func(payload []byte) {
		ctx := context.Background()
		packet, err := sig.encryptMessage(payload)
		if err != nil {
			c.log.Warn(ctx, "Encrypt signaling", log.Error(err))
			return
		}
		if _, err := c.api.PhoneSendSignalingData(ctx, &tg.PhoneSendSignalingDataRequest{
			Peer: call.input(), Data: packet,
		}); err != nil {
			c.log.Warn(ctx, "Send signaling", log.Error(err))
		}
	}
	if err := conn.open(servers, relayOnly); err != nil {
		return nil, errors.Wrap(err, "open transport")
	}
	conn.OnStateChange(func(state string) {
		if state == StateConnected {
			call.mu.Lock()
			call.connectedAt = time.Now()
			call.mu.Unlock()
		}
	})

	call.mu.Lock()
	if call.reason != EndNone {
		call.mu.Unlock()
		_ = conn.Close()
		return nil, call.endedError()
	}
	call.sig, call.conn = sig, conn
	early := call.early
	call.early = nil
	call.mu.Unlock()

	go call.resendSignals(sig)
	if err := conn.start(); err != nil {
		return nil, errors.Wrap(err, "start transport")
	}
	for _, packet := range early {
		c.deliverSignal(context.Background(), call, sig, conn, packet)
	}
	return conn, nil
}

// resendSignals repeats the signaling messages the peer has not acknowledged,
// until the call ends. A Telegram client ignores signaling that reaches it
// before its side of the call exists, so the first messages can be lost.
func (call *Call) resendSignals(sig *signalingEncryption) {
	c := call.client
	after := c.options.SignalingResendAfter
	ticker := time.NewTicker(max(after/3, 50*time.Millisecond))
	defer ticker.Stop()
	for {
		select {
		case <-call.ended:
			return
		case now := <-ticker.C:
			packet, err := sig.encryptResend(now, after, maxSignalSends)
			if err != nil || packet == nil {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			if _, err := c.api.PhoneSendSignalingData(ctx, &tg.PhoneSendSignalingDataRequest{
				Peer: call.input(), Data: packet,
			}); err != nil {
				c.log.Debug(ctx, "Resend signaling", log.Error(err))
			}
			cancel()
		}
	}
}

// Discard ends the call and tells Telegram why. It is safe to call on a call
// that already ended; then nothing is sent.
func (call *Call) Discard(ctx context.Context, reason EndReason) error {
	call.mu.Lock()
	peer, connectedAt := call.peer, call.connectedAt
	call.mu.Unlock()
	if !call.finish(reason, false) {
		return nil
	}
	if peer.ID == 0 {
		return nil
	}
	duration := 0
	if !connectedAt.IsZero() {
		duration = int(time.Since(connectedAt) / time.Second)
	}
	if _, err := call.client.api.PhoneDiscardCall(ctx, &tg.PhoneDiscardCallRequest{
		Peer: peer, Duration: duration, Reason: reason.tl(),
	}); err != nil {
		return errors.Wrap(err, "discard call")
	}
	return nil
}

// IncomingCall is a call a peer requested. Answer it with Accept or turn it
// down with Reject.
type IncomingCall struct {
	client  *Client
	request *tg.PhoneCallRequested
}

// UserID returns the caller's user ID.
func (incoming *IncomingCall) UserID() int64 { return incoming.request.AdminID }

// Video reports whether the caller asked for a video call.
func (incoming *IncomingCall) Video() bool { return incoming.request.Video }

// Reject declines the call as busy.
func (incoming *IncomingCall) Reject(ctx context.Context) error {
	_, err := incoming.client.api.PhoneDiscardCall(ctx, &tg.PhoneDiscardCallRequest{
		Peer:   tg.InputPhoneCall{ID: incoming.request.ID, AccessHash: incoming.request.AccessHash},
		Reason: &tg.PhoneCallDiscardReasonBusy{},
	})
	return errors.Wrap(err, "discard call")
}

// Accept answers the call: it runs the key exchange and returns the call and
// its media connection once the caller confirmed the keys.
func (incoming *IncomingCall) Accept(ctx context.Context) (*Call, *Conn, error) {
	c := incoming.client
	call := newCall(c, false)
	call.peer = tg.InputPhoneCall{ID: incoming.request.ID, AccessHash: incoming.request.AccessHash}
	c.mu.Lock()
	if c.call != nil {
		c.mu.Unlock()
		return nil, nil, ErrBusy
	}
	c.call = call
	c.mu.Unlock()

	fail := func(err error) (*Call, *Conn, error) {
		call.abort(ctx)
		return nil, nil, err
	}
	dh, serverRandom, err := getDHConfig(ctx, c.api)
	if err != nil {
		return fail(err)
	}
	secret, public, err := dh.randomExp(c.rand, serverRandom)
	if err != nil {
		return fail(err)
	}
	if _, err := c.api.PhoneAcceptCall(ctx, &tg.PhoneAcceptCallRequest{
		Peer: call.input(), GB: pad(public), Protocol: acceptProtocol(incoming.request.Protocol),
	}); err != nil {
		return fail(errors.Wrap(err, "accept call"))
	}

	var phoneCall *tg.PhoneCall
	select {
	case phoneCall = <-call.confirmed:
	case <-call.ended:
		return nil, nil, call.endedError()
	case <-ctx.Done():
		return fail(ctx.Err())
	}
	// The caller committed to g_a with a hash before it saw g_b.
	if !bytes.Equal(gAHash(phoneCall.GAOrB), incoming.request.GAHash) {
		return fail(errors.New("g_a does not match the hash the caller committed to"))
	}
	key, fingerprint, err := dh.computeKey(phoneCall.GAOrB, secret)
	if err != nil {
		return fail(err)
	}
	if phoneCall.KeyFingerprint != fingerprint {
		return fail(errors.New("key fingerprint mismatch"))
	}
	call.setPeer(tg.InputPhoneCall{ID: phoneCall.ID, AccessHash: phoneCall.AccessHash})
	conn, err := call.startConn(key, phoneCall)
	if err != nil {
		return fail(err)
	}
	return call, conn, nil
}

func callProtocol() tg.PhoneCallProtocol {
	return tg.PhoneCallProtocol{
		UDPP2P: true, UDPReflector: true,
		MinLayer: minLayer, MaxLayer: maxLayer,
		LibraryVersions: libraryVersions,
	}
}

// acceptProtocol narrows the library versions to those the caller also lists.
func acceptProtocol(caller tg.PhoneCallProtocol) tg.PhoneCallProtocol {
	protocol := callProtocol()
	offered := make(map[string]struct{}, len(caller.LibraryVersions))
	for _, version := range caller.LibraryVersions {
		offered[version] = struct{}{}
	}
	var shared []string
	for _, version := range protocol.LibraryVersions {
		if _, ok := offered[version]; ok {
			shared = append(shared, version)
		}
	}
	if len(shared) > 0 {
		protocol.LibraryVersions = shared
	}
	return protocol
}

func trySend[T any](channel chan T, value T) {
	select {
	case channel <- value:
	default:
	}
}

func randomInt31() int32 {
	var buffer [4]byte
	_, _ = rand.Read(buffer[:])
	return int32(binary.LittleEndian.Uint32(buffer[:]) & 0x7fffffff)
}
