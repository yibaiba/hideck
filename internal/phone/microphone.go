package phone

import (
	"errors"
	"net"
	"time"

	"github.com/pion/opus"
	"github.com/pion/rtp"
)

// RFC 6716 allows up to 120 ms in one Opus packet.
const maxOpusDurationMS = 120
const opusFrameTicks = opusClockRate / audioFramesPerSecond

type microphoneStream struct {
	session     *MediaSession
	filter      halfRateFilter
	pending     []int16
	pendingTime uint32
	expected    uint32
	nextSeq     uint16
	started     bool
	lastSeq     uint16
	target      *net.UDPAddr
	decoder     *opus.Decoder
	rate        int
	// Extend the 48 kHz clock before dividing it down so a timestamp wrap
	// cannot create a discontinuity in the modem's 8 or 16 kHz clock.
	previous uint32
	extended int64
}

func (m *microphoneStream) timestamp(raw uint32, outRate int) uint32 {
	if !m.session.audio.Wideband {
		return scaleTimestamp(raw, browserClockRate, outRate)
	}
	if m.extended == 0 {
		m.extended = int64(raw)
	} else {
		m.extended += int64(int32(raw - m.previous))
	}
	m.previous = raw
	return uint32(m.extended * int64(outRate) / opusClockRate)
}

type microphoneFrame struct {
	pcm  []int16
	seq  uint16
	time uint32
}

func (m *microphoneStream) decodeOpus(payload []byte, rate int) ([]int16, error) {
	if len(payload) == 0 {
		return nil, errors.New("phone: empty Opus packet")
	}
	if m.decoder == nil || m.rate != rate {
		decoder, err := opus.NewDecoderWithOutput(rate, 1)
		if err != nil {
			return nil, err
		}
		m.decoder, m.rate = &decoder, rate
		m.pending = nil
		m.filter = halfRateFilter{}
	}
	pcm := make([]int16, rate*maxOpusDurationMS/1000)
	n, err := m.decoder.DecodeToInt16(payload, pcm)
	if err != nil {
		return nil, err
	}
	return pcm[:n], nil
}

func (m *microphoneStream) unpack(packet *rtp.Packet, rate int) ([]microphoneFrame, error) {
	if !m.session.audio.Wideband {
		if len(packet.Payload) != browserSamplesPerFrame {
			return nil, errors.New("phone: expected 20ms of PCMU")
		}
		return []microphoneFrame{{decodePCMU(packet.Payload), packet.SequenceNumber, packet.Timestamp}}, nil
	}
	if m.started && int16(packet.SequenceNumber-m.lastSeq) <= 0 {
		return nil, nil
	}
	pcm, err := m.decodeOpus(packet.Payload, rate)
	if err != nil {
		return nil, err
	}
	if !m.started {
		m.nextSeq = packet.SequenceNumber
	}
	if len(m.pending) == 0 || packet.Timestamp != m.expected {
		m.pending = nil
		m.pendingTime = packet.Timestamp
	}
	m.started, m.lastSeq = true, packet.SequenceNumber
	m.expected = packet.Timestamp + uint32(len(pcm)*opusClockRate/rate)
	m.pending = append(m.pending, pcm...)
	samples := rate / audioFramesPerSecond
	frames := make([]microphoneFrame, 0, len(m.pending)/samples)
	for len(m.pending) >= samples {
		frames = append(frames, microphoneFrame{m.pending[:samples], m.nextSeq, m.pendingTime})
		m.pending = m.pending[samples:]
		m.nextSeq++
		m.pendingTime += opusFrameTicks
	}
	return frames, nil
}

func (m *microphoneStream) encode(frame microphoneFrame, source []byte, target audioTarget) ([]byte, error) {
	s := m.session
	pcm := applyGain(frame.pcm, s.audio.MicGainDB)
	s.notePeak(pcm)
	if !s.audio.Wideband && s.audio.MicGainDB == 0 {
		s.recordMixedFrame(mixToIMS, source)
		return browserPayloadForIMS(source, target.endpoint, target.codec)
	}
	narrow := m.filter.narrowFrame(pcm)
	s.recordMixedFrame(mixToIMS, narrow)
	if target.codec == nil || !s.audio.Wideband {
		return browserPayloadForIMS(narrow, target.endpoint, target.codec)
	}
	return target.codec.Encode(pcm)
}

type audioTarget struct {
	endpoint rtpEndpoint
	codec    RealtimeCodec
}

func (m *microphoneStream) relay(packet *rtp.Packet, target audioTarget) error {
	if m.target != target.endpoint.Address {
		m.pending = nil
		m.filter = halfRateFilter{}
		m.target = target.endpoint.Address
	}
	rate := browserClockRate
	if target.codec != nil {
		rate = target.codec.SampleRate()
	}
	frames, err := m.unpack(packet, rate)
	if err != nil {
		return err
	}
	start := time.Now()
	for i, frame := range frames {
		if i > 0 && !m.waitUntil(start.Add(time.Duration(i)*jitterTick)) {
			return nil
		}
		if err := m.send(packet, frame, target); err != nil {
			return err
		}
	}
	return nil
}

func (m *microphoneStream) waitUntil(due time.Time) bool {
	select {
	case <-m.session.closed:
		return false
	case <-time.After(time.Until(due)):
		endpoint, _, ok := m.session.endpoint()
		return ok && endpoint.Address == m.target
	}
}

func (m *microphoneStream) send(source *rtp.Packet, frame microphoneFrame, target audioTarget) error {
	payload, err := m.encode(frame, source.Payload, target)
	if err != nil {
		return err
	}
	header := source.Header
	header.Marker = source.Marker && frame.time == source.Timestamp
	header.PayloadType = target.endpoint.PayloadType
	header.SequenceNumber = frame.seq
	header.Timestamp = m.timestamp(frame.time, target.endpoint.ClockRate)
	out := rtp.Packet{Header: header, Payload: payload}
	raw, err := out.Marshal()
	if err != nil {
		return err
	}
	if _, err = m.session.rtpConn.WriteToUDP(raw, target.endpoint.Address); err != nil {
		return err
	}
	m.session.toIMS.Add(1)
	return nil
}

func (f *halfRateFilter) narrowFrame(pcm []int16) []byte {
	if len(pcm) == wideSamples {
		return encodePCMU(f.process(pcm))
	}
	return encodePCMU(pcm)
}
