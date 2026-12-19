package calls

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-faster/errors"
	"github.com/gotd/log"
	"github.com/gotd/td/tg"
	"github.com/pion/interceptor"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
)

const (
	// Connection states reported by Conn.OnStateChange.
	StateConnecting = "connecting"
	StateConnected  = "connected"
	StateClosed     = "closed"

	audioMID       = "0"
	signalQueueLen = 64
)

// Conn is the media transport of an established call. It turns the Telegram
// signaling messages into a pion PeerConnection: the ICE credentials and DTLS
// fingerprint of the peer's InitialSetup become the remote description, the
// candidates are trickled, and the channel negotiation runs beside it.
//
// Outgoing audio is written as Opus RTP to AudioTrack. Incoming audio is
// delivered to the OnAudioTrack callback.
type Conn struct {
	log      log.Helper
	isCaller bool
	options  transportOptions

	// emit sends one JSON signaling message to the peer.
	emit func(payload []byte)

	pc    *webrtc.PeerConnection
	track *webrtc.TrackLocalStaticRTP
	ssrc  uint32

	signals chan []byte
	done    chan struct{}

	mu             sync.Mutex
	negotiation    *negotiator
	remoteClaimed  bool     // an InitialSetup is being applied or was
	remoteSet      bool     // remote candidates can be added directly
	pending        []string // remote candidates that came before that
	connected      bool
	closed         bool
	state          string
	onConnected    func()
	onDisconnected func()
	onStateChange  func(state string)
	onAudioTrack   func(*webrtc.TrackRemote)
}

// transportOptions is what the Client passes to every connection.
type transportOptions struct {
	udpPort         int
	stunServers     []string
	includeLoopback bool // tests: both peers on one host
}

func newConn(isCaller bool, logger log.Helper, options transportOptions) *Conn {
	return &Conn{
		log: logger, isCaller: isCaller, options: options, state: StateConnecting,
		signals: make(chan []byte, signalQueueLen), done: make(chan struct{}),
	}
}

// AudioTrack returns the local audio track; write Opus RTP packets to it.
func (c *Conn) AudioTrack() *webrtc.TrackLocalStaticRTP { return c.track }

// AudioSSRC returns the SSRC of the local audio track.
func (c *Conn) AudioSSRC() uint32 { return c.ssrc }

// OnAudioTrack registers the receiver of the peer's audio. Set it before the
// connection is up: a track that arrives earlier is not replayed.
func (c *Conn) OnAudioTrack(handler func(*webrtc.TrackRemote)) {
	c.mu.Lock()
	c.onAudioTrack = handler
	c.mu.Unlock()
}

// OnConnected registers a callback for the moment the media path is up. If
// it already is, the callback runs at once.
func (c *Conn) OnConnected(handler func()) {
	c.mu.Lock()
	c.onConnected = handler
	already := c.connected
	c.mu.Unlock()
	if already && handler != nil {
		handler()
	}
}

// OnDisconnected registers a callback for the loss of the media path.
func (c *Conn) OnDisconnected(handler func()) {
	c.mu.Lock()
	c.onDisconnected = handler
	c.mu.Unlock()
}

// OnStateChange registers a callback for every state change.
func (c *Conn) OnStateChange(handler func(state string)) {
	c.mu.Lock()
	c.onStateChange = handler
	c.mu.Unlock()
}

// State returns StateConnecting, StateConnected or StateClosed.
func (c *Conn) State() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

// Done is closed when the connection is closed or lost.
func (c *Conn) Done() <-chan struct{} { return c.done }

func opusCapability() webrtc.RTPCodecCapability {
	return webrtc.RTPCodecCapability{
		MimeType: webrtc.MimeTypeOpus, ClockRate: opusClockRate, Channels: opusChannels,
		SDPFmtpLine: "minptime=10;useinbandfec=1",
	}
}

// open builds the peer connection. relayOnly keeps the local addresses out of
// the call, for a peer whose privacy settings forbid a direct connection.
func (c *Conn) open(servers []webrtc.ICEServer, relayOnly bool) error {
	media := &webrtc.MediaEngine{}
	if err := media.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: opusCapability(), PayloadType: opusPayloadType,
	}, webrtc.RTPCodecTypeAudio); err != nil {
		return errors.Wrap(err, "register opus")
	}
	registry := &interceptor.Registry{}
	if err := webrtc.ConfigureRTCPReports(registry); err != nil {
		return errors.Wrap(err, "configure RTCP reports")
	}

	settings := webrtc.SettingEngine{}
	settings.SetICETimeouts(30*time.Second, 60*time.Second, 2*time.Second)
	settings.SetSrflxAcceptanceMinWait(0)
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4, webrtc.NetworkTypeUDP6})
	// The remote description names no SSRC, so the peer's audio is always an
	// "undeclared" stream; without this pion drops it on the calling side.
	settings.SetHandleUndeclaredSSRCWithoutAnswer(true)
	// The callee is the DTLS server, as its "passive" InitialSetup says.
	if err := settings.SetAnsweringDTLSRole(webrtc.DTLSRoleServer); err != nil {
		return errors.Wrap(err, "set DTLS role")
	}
	if port := c.options.udpPort; port > 0 {
		if err := settings.SetEphemeralUDPPortRange(uint16(port), uint16(port)); err != nil {
			return errors.Wrap(err, "set UDP port")
		}
	}
	if c.options.includeLoopback {
		settings.SetIncludeLoopbackCandidate(true)
	}

	api := webrtc.NewAPI(
		webrtc.WithMediaEngine(media),
		webrtc.WithInterceptorRegistry(registry),
		webrtc.WithSettingEngine(settings),
	)
	configuration := webrtc.Configuration{ICEServers: servers}
	if relayOnly {
		configuration.ICETransportPolicy = webrtc.ICETransportPolicyRelay
	}
	pc, err := api.NewPeerConnection(configuration)
	if err != nil {
		return errors.Wrap(err, "new peer connection")
	}
	track, err := webrtc.NewTrackLocalStaticRTP(opusCapability(), "audio", "hideck-call")
	if err != nil {
		_ = pc.Close()
		return errors.Wrap(err, "new audio track")
	}
	sender, err := pc.AddTrack(track)
	if err != nil {
		_ = pc.Close()
		return errors.Wrap(err, "add audio track")
	}
	encodings := sender.GetParameters().Encodings
	if len(encodings) == 0 || encodings[0].SSRC == 0 {
		_ = pc.Close()
		return errors.New("audio sender has no SSRC")
	}
	go drainRTCP(sender)

	c.pc, c.track, c.ssrc = pc, track, uint32(encodings[0].SSRC)
	c.negotiation = newNegotiator(c.isCaller, c.ssrc, randomExchangeID)

	pc.OnICECandidate(func(candidate *webrtc.ICECandidate) {
		if candidate == nil {
			return // gathering is complete
		}
		line := candidate.ToJSON().Candidate
		if line == "" {
			return
		}
		c.emitJSON(candidatesMessage{
			Type:       typeCandidates,
			Candidates: []candidateDescription{{SdpString: line}},
		})
	})
	pc.OnConnectionStateChange(c.handleConnectionState)
	pc.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) { c.handleTrack(remote) })
	go c.sendSignals()
	return nil
}

func drainRTCP(sender *webrtc.RTPSender) {
	buffer := make([]byte, 1500)
	for {
		if _, _, err := sender.Read(buffer); err != nil {
			return
		}
	}
}

// start begins the handshake. The caller describes itself and offers its
// audio channel; the callee waits for the caller's InitialSetup.
func (c *Conn) start() error {
	if !c.isCaller {
		return nil
	}
	offer, err := c.pc.CreateOffer(nil)
	if err != nil {
		return errors.Wrap(err, "create offer")
	}
	if err := c.pc.SetLocalDescription(offer); err != nil {
		return errors.Wrap(err, "set local description")
	}
	if err := c.sendInitialSetup(); err != nil {
		return err
	}
	c.sendChannelOffer()
	return nil
}

func (c *Conn) sendInitialSetup() error {
	description := c.pc.LocalDescription()
	if description == nil {
		return errors.New("local description is not set")
	}
	local, err := parseTransport(description.SDP)
	if err != nil {
		return errors.Wrap(err, "read local description")
	}
	c.emitJSON(initialSetupMessage{
		Type: typeInitialSetup, Ufrag: local.ufrag, Pwd: local.pwd,
		Fingerprints: []sigFingerprint{{Hash: local.hash, Setup: local.setup, Fingerprint: local.fingerprint}},
	})
	return nil
}

func (c *Conn) sendChannelOffer() {
	c.mu.Lock()
	offer := c.negotiation.offer()
	c.mu.Unlock()
	if offer != nil {
		c.emitJSON(offer)
	}
}

// onSignal handles one decrypted JSON control message from the peer.
func (c *Conn) onSignal(data []byte) error {
	kind, err := signalingType(data)
	if err != nil {
		return err
	}
	switch kind {
	case typeInitialSetup:
		return c.handleInitialSetup(data)
	case typeCandidates:
		return c.handleCandidates(data)
	case typeNegotiateChannels:
		return c.handleNegotiate(data)
	case typeMediaState:
		return nil
	default:
		c.log.Debug(context.Background(), "Ignoring signaling type", log.String("type", kind))
		return nil
	}
}

func (c *Conn) handleInitialSetup(data []byte) error {
	var message initialSetupMessage
	if err := json.Unmarshal(data, &message); err != nil {
		return errors.Wrap(err, "decode InitialSetup")
	}
	if message.Ufrag == "" || message.Pwd == "" || len(message.Fingerprints) == 0 {
		return errors.New("InitialSetup lacks ICE credentials or a DTLS fingerprint")
	}
	c.mu.Lock()
	if c.remoteClaimed || c.closed {
		c.mu.Unlock()
		return nil
	}
	c.remoteClaimed = true
	c.mu.Unlock()

	fingerprint := message.Fingerprints[0]
	remote := transportDescription{
		ufrag: message.Ufrag, pwd: message.Pwd,
		hash: fingerprint.Hash, fingerprint: fingerprint.Fingerprint, setup: fingerprint.Setup,
	}
	if c.isCaller {
		// An answer has to name one role. A peer that left it open is the
		// DTLS server: the caller connects.
		if remote.setup != "active" && remote.setup != "passive" {
			remote.setup = "passive"
		}
		if err := c.pc.SetRemoteDescription(webrtc.SessionDescription{
			Type: webrtc.SDPTypeAnswer, SDP: remote.sdp(),
		}); err != nil {
			c.unclaimRemote()
			return errors.Wrap(err, "apply the peer's InitialSetup")
		}
	} else {
		if remote.setup != "active" && remote.setup != "passive" {
			remote.setup = "actpass"
		}
		if err := c.pc.SetRemoteDescription(webrtc.SessionDescription{
			Type: webrtc.SDPTypeOffer, SDP: remote.sdp(),
		}); err != nil {
			c.unclaimRemote()
			return errors.Wrap(err, "apply the peer's InitialSetup")
		}
		answer, err := c.pc.CreateAnswer(nil)
		if err != nil {
			return errors.Wrap(err, "create answer")
		}
		if err := c.pc.SetLocalDescription(answer); err != nil {
			return errors.Wrap(err, "set local description")
		}
		if err := c.sendInitialSetup(); err != nil {
			return err
		}
	}

	// Candidates that arrive from here on are added directly; those that
	// came while the description was applied are added now. Both happen
	// under one lock, so none falls in between.
	c.mu.Lock()
	c.remoteSet = true
	pending := c.pending
	c.pending = nil
	c.mu.Unlock()
	for _, line := range pending {
		c.addRemoteCandidate(line)
	}
	return nil
}

// unclaimRemote lets a later InitialSetup be applied after this one failed.
func (c *Conn) unclaimRemote() {
	c.mu.Lock()
	c.remoteClaimed = false
	c.mu.Unlock()
}

func (c *Conn) handleCandidates(data []byte) error {
	var message candidatesMessage
	if err := json.Unmarshal(data, &message); err != nil {
		return errors.Wrap(err, "decode Candidates")
	}
	for _, candidate := range message.Candidates {
		c.mu.Lock()
		if !c.remoteSet {
			c.pending = append(c.pending, candidate.SdpString)
			c.mu.Unlock()
			continue
		}
		c.mu.Unlock()
		c.addRemoteCandidate(candidate.SdpString)
	}
	return nil
}

func (c *Conn) addRemoteCandidate(line string) {
	line = strings.TrimPrefix(strings.TrimSpace(line), "a=")
	// Telegram's own relays are advertised under "reflector-….reflector"
	// names. They speak a protocol of their own, so they cannot be used.
	if address := candidateAddress(line); address == "" || net.ParseIP(address) == nil {
		c.log.Debug(context.Background(), "Skipping a candidate without an IP address", log.String("address", address))
		return
	}
	mid, index := audioMID, uint16(0)
	if err := c.pc.AddICECandidate(webrtc.ICECandidateInit{
		Candidate: line, SDPMid: &mid, SDPMLineIndex: &index,
	}); err != nil {
		c.log.Debug(context.Background(), "Add remote candidate", log.Error(err))
	}
}

// candidateAddress returns the connection address of an SDP candidate line.
func candidateAddress(line string) string {
	line = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(line), "a="), "candidate:")
	// foundation component transport priority address port typ ...
	if fields := strings.Fields(line); len(fields) >= 5 {
		return fields[4]
	}
	return ""
}

func (c *Conn) handleNegotiate(data []byte) error {
	var message negotiateChannelsMessage
	if err := json.Unmarshal(data, &message); err != nil {
		return errors.Wrap(err, "decode NegotiateChannels")
	}
	c.mu.Lock()
	answer := c.negotiation.handle(&message)
	c.mu.Unlock()
	if answer != nil {
		c.emitJSON(answer)
	}
	// The callee offers its own channel once it answered the caller.
	c.sendChannelOffer()
	return nil
}

func (c *Conn) handleTrack(remote *webrtc.TrackRemote) {
	if remote.Kind() != webrtc.RTPCodecTypeAudio || !strings.EqualFold(remote.Codec().MimeType, webrtc.MimeTypeOpus) {
		go discardTrack(remote)
		return
	}
	c.mu.Lock()
	handler := c.onAudioTrack
	c.mu.Unlock()
	if handler == nil {
		go discardTrack(remote)
		return
	}
	handler(remote)
}

func discardTrack(remote *webrtc.TrackRemote) {
	buffer := make([]byte, 1500)
	for {
		if _, _, err := remote.Read(buffer); err != nil {
			return
		}
	}
}

func (c *Conn) handleConnectionState(state webrtc.PeerConnectionState) {
	c.log.Debug(context.Background(), "Peer connection state", log.Stringer("state", state))
	switch state {
	case webrtc.PeerConnectionStateConnected:
		c.mu.Lock()
		first := !c.connected && !c.closed
		if first {
			c.connected, c.state = true, StateConnected
		}
		onConnected, onState := c.onConnected, c.onStateChange
		c.mu.Unlock()
		if !first {
			return
		}
		c.log.Debug(context.Background(), "Selected candidate pair", log.String("pair", c.selectedPair()))
		// The camera is off and stays off: without this a client may show
		// its video layout for a voice call.
		c.emitJSON(mediaStateMessage{Type: typeMediaState, VideoState: "inactive", ScreencastState: "inactive"})
		if onState != nil {
			onState(StateConnected)
		}
		if onConnected != nil {
			onConnected()
		}
	case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
		c.markClosed()
	}
}

func (c *Conn) markClosed() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed, c.state = true, StateClosed
	onDisconnected, onState := c.onDisconnected, c.onStateChange
	close(c.done)
	c.mu.Unlock()
	if onState != nil {
		onState(StateClosed)
	}
	if onDisconnected != nil {
		onDisconnected()
	}
}

// Close tears the transport down.
func (c *Conn) Close() error {
	c.markClosed()
	if c.pc == nil {
		return nil
	}
	return c.pc.Close()
}

func (c *Conn) emitJSON(value any) {
	data, err := json.Marshal(value)
	if err != nil {
		c.log.Warn(context.Background(), "Encode signaling", log.Error(err))
		return
	}
	select {
	case c.signals <- data:
	case <-c.done:
	default:
		c.log.Warn(context.Background(), "Signaling queue is full, dropping a message")
	}
}

// sendSignals delivers the queued messages one at a time, so they reach the
// peer in the order they were produced.
func (c *Conn) sendSignals() {
	for {
		select {
		case <-c.done:
			return
		case data := <-c.signals:
			if c.emit != nil {
				c.emit(data)
			}
		}
	}
}

// transportDescription is what an InitialSetup message carries.
type transportDescription struct {
	ufrag, pwd        string
	hash, fingerprint string
	setup             string
}

// sdp renders the description as the one audio section a pion PeerConnection
// needs as its remote description. It names no SSRC: the peer's SSRC is only
// known from the channel negotiation, and pion binds the single audio section
// to whatever SSRC arrives.
func (d transportDescription) sdp() string {
	return fmt.Sprintf("v=0\r\n"+
		"o=- 1 1 IN IP4 127.0.0.1\r\n"+
		"s=-\r\n"+
		"t=0 0\r\n"+
		"a=group:BUNDLE %[1]s\r\n"+
		"m=audio 9 UDP/TLS/RTP/SAVPF %[2]d\r\n"+
		"c=IN IP4 0.0.0.0\r\n"+
		"a=mid:%[1]s\r\n"+
		"a=ice-ufrag:%[3]s\r\n"+
		"a=ice-pwd:%[4]s\r\n"+
		"a=fingerprint:%[5]s %[6]s\r\n"+
		"a=setup:%[7]s\r\n"+
		"a=sendrecv\r\n"+
		"a=rtcp-mux\r\n"+
		"a=rtpmap:%[2]d opus/%[8]d/%[9]d\r\n"+
		"a=fmtp:%[2]d minptime=10;useinbandfec=1\r\n",
		audioMID, opusPayloadType, d.ufrag, d.pwd, d.hash, d.fingerprint, d.setup, opusClockRate, opusChannels)
}

// parseTransport reads the ICE credentials, the DTLS fingerprint and the DTLS
// role from a local description.
func parseTransport(raw string) (transportDescription, error) {
	var parsed sdp.SessionDescription
	if err := parsed.UnmarshalString(raw); err != nil {
		return transportDescription{}, errors.Wrap(err, "parse SDP")
	}
	var description transportDescription
	read := func(attributes []sdp.Attribute) {
		for _, attribute := range attributes {
			switch attribute.Key {
			case "ice-ufrag":
				description.ufrag = attribute.Value
			case "ice-pwd":
				description.pwd = attribute.Value
			case "setup":
				description.setup = attribute.Value
			case "fingerprint":
				if hash, value, found := strings.Cut(attribute.Value, " "); found {
					description.hash, description.fingerprint = hash, strings.TrimSpace(value)
				}
			}
		}
	}
	read(parsed.Attributes)
	for _, media := range parsed.MediaDescriptions {
		read(media.Attributes)
	}
	if description.ufrag == "" || description.pwd == "" || description.fingerprint == "" || description.setup == "" {
		return transportDescription{}, errors.New("SDP lacks ICE credentials, a fingerprint or a DTLS role")
	}
	return description, nil
}

// iceServers lists the standard STUN and TURN servers Telegram names for the
// call, followed by the public STUN servers. Telegram's reflectors
// (phoneConnection) are left out: they are not TURN servers.
func iceServers(connections []tg.PhoneConnectionClass, fallbackSTUN []string) []webrtc.ICEServer {
	var servers []webrtc.ICEServer
	for _, connection := range connections {
		server, ok := connection.(*tg.PhoneConnectionWebrtc)
		if !ok {
			continue
		}
		for _, host := range []string{server.IP, server.Ipv6} {
			if strings.TrimSpace(host) == "" {
				continue
			}
			address := net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(server.Port))
			if server.Turn && server.Username != "" {
				servers = append(servers, webrtc.ICEServer{
					URLs: []string{"turn:" + address + "?transport=udp"}, Username: server.Username, Credential: server.Password,
				})
			}
			if server.Stun {
				servers = append(servers, webrtc.ICEServer{URLs: []string{"stun:" + address}})
			}
		}
	}
	for _, address := range fallbackSTUN {
		if address = strings.TrimSpace(address); address != "" {
			servers = append(servers, webrtc.ICEServer{URLs: []string{"stun:" + strings.TrimPrefix(address, "stun:")}})
		}
	}
	return servers
}

// hasRelay reports whether the list holds a server that can relay media.
func hasRelay(servers []webrtc.ICEServer) bool {
	for _, server := range servers {
		for _, url := range server.URLs {
			if strings.HasPrefix(url, "turn:") || strings.HasPrefix(url, "turns:") {
				return true
			}
		}
	}
	return false
}

// countServers counts the TURN and STUN URLs among the ICE servers.
func countServers(servers []webrtc.ICEServer) (turn, stun int) {
	for _, server := range servers {
		for _, url := range server.URLs {
			switch {
			case strings.HasPrefix(url, "turn:") || strings.HasPrefix(url, "turns:"):
				turn++
			case strings.HasPrefix(url, "stun:"):
				stun++
			}
		}
	}
	return turn, stun
}

// countReflectors counts Telegram's own relays, which this engine cannot use.
func countReflectors(connections []tg.PhoneConnectionClass) int {
	reflectors := 0
	for _, connection := range connections {
		if _, ok := connection.(*tg.PhoneConnection); ok {
			reflectors++
		}
	}
	return reflectors
}

// selectedPair describes the candidate pair ICE settled on, so the debug log
// tells whether media goes direct or through a relay.
func (c *Conn) selectedPair() string {
	for _, sender := range c.pc.GetSenders() {
		if transport := sender.Transport(); transport != nil {
			if pair, err := transport.ICETransport().GetSelectedCandidatePair(); err == nil && pair != nil {
				return pair.String()
			}
		}
	}
	return ""
}

func randomExchangeID() uint32 {
	var buffer [4]byte
	_, _ = rand.Read(buffer[:])
	id := binary.BigEndian.Uint32(buffer[:]) & 0x7fffffff
	if id == 0 {
		id = 1
	}
	return id
}
