package simcall

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/pion/rtp"
	"github.com/yibaiba/hideck/pkg/g711"
)

type callState string

const (
	stateRinging   callState = "ringing"
	stateConnected callState = "connected"
	stateEnded     callState = "ended"
)

const (
	sampleRate   = 8000
	frameSamples = sampleRate / 50 // 20 ms
	frameTick    = 20 * time.Millisecond
	echoDelay    = 50  // frames: the caller hears itself one second later
	maxDigits    = 256 // digits remembered per call
	rtpSSRC      = 0x53494d43
)

type call struct {
	gateway  *Gateway
	id       string
	deviceID string
	caller   string
	callee   string
	// outbound marks a call dialed from the device: the simulated far end is
	// the one who rings and picks up.
	outbound bool
	conn     *net.UDPConn
	port     int

	maxDuration time.Duration
	startedAt   time.Time
	ringTimer   *time.Timer
	done        chan struct{}
	closeOnce   sync.Once

	mu         sync.Mutex
	state      callState
	target     *net.UDPAddr
	answeredAt time.Time
	endedAt    time.Time
	endReason  string
	held       bool
	digits     []byte
	tones      []byte // digits still to be played back
	heard      [][]int16
	frames     uint64
	peak       int
	stopTimer  *time.Timer
}

func newCall(gateway *Gateway, id string, request Request, connection *net.UDPConn) *call {
	return &call{
		gateway: gateway, id: id, deviceID: request.DeviceID, caller: request.Caller, callee: request.Callee,
		conn: connection, port: connection.LocalAddr().(*net.UDPAddr).Port,
		maxDuration: request.MaxDuration, startedAt: time.Now(), done: make(chan struct{}),
		state: stateRinging,
	}
}

// offerSDP is the endpoint of the simulated far end: PCMU only, so the audio
// path needs no codec library.
func (c *call) offerSDP() string {
	return fmt.Sprintf(
		"v=0\r\no=hideck-sim 0 0 IN IP4 127.0.0.1\r\ns=HiDeck simulated call\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\n"+
			"m=audio %d RTP/AVP 0\r\na=rtpmap:0 PCMU/8000\r\na=ptime:20\r\na=sendrecv\r\n", c.port)
}

func (c *call) currentState() callState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

func (c *call) direction() string {
	if c.outbound {
		return "outbound"
	}
	return "inbound"
}

// peer is the number of the simulated far end.
func (c *call) peer() string {
	if c.outbound {
		return c.callee
	}
	return c.caller
}

func (c *call) status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	status := Status{
		CallID: c.id, DeviceID: c.deviceID, Direction: c.direction(), Caller: c.caller, Callee: c.callee,
		State: string(c.state), StartedAt: c.startedAt, EndReason: c.endReason, Digits: string(c.digits),
		FramesReceived: c.frames, PeakLevel: c.peak, Held: c.held,
	}
	if !c.answeredAt.IsZero() {
		answered := c.answeredAt
		status.AnsweredAt = &answered
	}
	if !c.endedAt.IsZero() {
		ended := c.endedAt
		status.EndedAt = &ended
	}
	return status
}

func (c *call) snapshot() voicehost.CallSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	return voicehost.CallSnapshot{
		CallID: c.id, DeviceID: c.deviceID, State: string(c.state), Direction: c.direction(),
		Peer: c.peer(), StartTime: c.startedAt, ClientSDP: c.offerSDP(), Held: c.held,
	}
}

// answer picks an inbound call up: sdp says where the answering side listens.
func (c *call) answer(sdp string) error {
	if c.outbound {
		return fmt.Errorf("simcall: call %s was dialed, not received", c.id)
	}
	target, err := parseAudioTarget(sdp)
	if err != nil {
		return err
	}
	if !c.connect(target) {
		return fmt.Errorf("simcall: call %s is not ringing", c.id)
	}
	go c.receive()
	go c.transmit()
	return nil
}

// connect moves a ringing call to connected. target, when set, replaces where
// the audio is sent. It reports false when the call no longer rings.
func (c *call) connect(target *net.UDPAddr) bool {
	c.mu.Lock()
	if c.state != stateRinging {
		c.mu.Unlock()
		return false
	}
	c.state, c.answeredAt = stateConnected, time.Now()
	if target != nil {
		c.target = target
	}
	callID := c.id
	c.stopTimer = time.AfterFunc(c.maxDuration, func() {
		c.gateway.finish(callID, "CallEnded", "remote_bye", "")
	})
	c.mu.Unlock()
	if c.ringTimer != nil {
		c.ringTimer.Stop()
	}
	return true
}

func (c *call) setTarget(sdp string) error {
	target, err := parseAudioTarget(sdp)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.target = target
	c.mu.Unlock()
	return nil
}

func (c *call) setHeld(held bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state != stateConnected {
		return fmt.Errorf("simcall: call %s is not connected", c.id)
	}
	c.held = held
	return nil
}

func (c *call) receiveDigit(digit string) error {
	if len(digit) != 1 || !strings.Contains(dtmfDigits, digit) {
		return fmt.Errorf("simcall: %q is not a DTMF digit", digit)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state != stateConnected {
		return fmt.Errorf("simcall: call %s is not connected", c.id)
	}
	if len(c.digits) < maxDigits {
		c.digits = append(c.digits, digit[0])
		c.tones = append(c.tones, digit[0])
	}
	return nil
}

func (c *call) close(reason string) {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.state, c.endedAt, c.endReason = stateEnded, time.Now(), reason
		stopTimer := c.stopTimer
		c.mu.Unlock()
		if c.ringTimer != nil {
			c.ringTimer.Stop()
		}
		if stopTimer != nil {
			stopTimer.Stop()
		}
		close(c.done)
		_ = c.conn.Close()
	})
}

// receive collects what the answering side says. Each frame is echoed back a
// second later by transmit.
func (c *call) receive() {
	buffer := make([]byte, 2048)
	for {
		read, _, err := c.conn.ReadFromUDP(buffer)
		if err != nil {
			return
		}
		packet := &rtp.Packet{}
		if packet.Unmarshal(buffer[:read]) != nil || packet.PayloadType != 0 || len(packet.Payload) != frameSamples {
			continue
		}
		frame := g711.Decode(packet.Payload)
		peak := 0
		for _, sample := range frame {
			level := int(sample)
			if level < 0 {
				level = -level
			}
			peak = max(peak, level)
		}
		c.mu.Lock()
		// Nobody listens while an outbound call still rings at the far end.
		if c.state != stateConnected {
			c.mu.Unlock()
			continue
		}
		c.frames++
		c.peak = max(c.peak, peak)
		// Unread audio must not pile up while the call is on hold.
		if len(c.heard) < echoDelay*2 {
			c.heard = append(c.heard, frame)
		}
		c.mu.Unlock()
	}
}

func (c *call) transmit() {
	ticker := time.NewTicker(frameTick)
	defer ticker.Stop()
	voice := newProgram()
	echo := make([][]int16, echoDelay)
	var sequence uint16
	var timestamp uint32
	for tick := 0; ; tick++ {
		select {
		case <-c.done:
			return
		case <-ticker.C:
		}
		c.mu.Lock()
		target, held, ringing := c.target, c.held, c.state == stateRinging
		var heard []int16
		if len(c.heard) > 0 {
			heard, c.heard = c.heard[0], c.heard[1:]
		}
		if !ringing && !voice.playingTone() && len(c.tones) > 0 {
			voice.startTone(c.tones[0])
			c.tones = c.tones[1:]
		}
		c.mu.Unlock()

		slot := tick % echoDelay
		delayed := echo[slot]
		echo[slot] = heard
		var frame []int16
		switch {
		case ringing:
			// An outbound call that is not picked up yet: ringback only.
			frame = ringbackFrame(tick)
		case held:
			frame = make([]int16, frameSamples)
		default:
			frame = voice.next()
			mixInto(frame, delayed)
		}
		sequence++
		timestamp += frameSamples
		if target == nil {
			continue
		}
		packet := &rtp.Packet{Header: rtp.Header{
			Version: 2, PayloadType: 0, SequenceNumber: sequence, Timestamp: timestamp, SSRC: rtpSSRC,
		}, Payload: g711.Encode(frame)}
		raw, err := packet.Marshal()
		if err != nil {
			continue
		}
		if _, err := c.conn.WriteToUDP(raw, target); err != nil && errors.Is(err, net.ErrClosed) {
			return
		}
	}
}

func mixInto(frame, other []int16) {
	for index := range frame {
		if index >= len(other) {
			return
		}
		sum := int(frame[index]) + int(other[index])
		frame[index] = int16(max(-32768, min(32767, sum)))
	}
}

// parseAudioTarget reads where the answering side wants its RTP from a plain
// SDP: the connection address and the audio port.
func parseAudioTarget(sdp string) (*net.UDPAddr, error) {
	host, port := "", 0
	for _, line := range strings.Split(strings.ReplaceAll(sdp, "\r\n", "\n"), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		switch {
		case strings.HasPrefix(line, "c=") && len(fields) >= 3:
			host = fields[len(fields)-1]
		case strings.HasPrefix(line, "m=audio") && len(fields) >= 2:
			port, _ = strconv.Atoi(fields[1])
		}
	}
	if host == "" || port <= 0 {
		return nil, errors.New("simcall: answer SDP has no usable RTP endpoint")
	}
	address, err := net.ResolveUDPAddr("udp", net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(port)))
	if err != nil {
		return nil, fmt.Errorf("simcall: resolve RTP endpoint: %w", err)
	}
	return address, nil
}
