package phone

import (
	"errors"
	"net"

	"github.com/pion/opus"
	"github.com/pion/rtp"
	"github.com/yibaiba/hideck/pkg/logger"
)

// One decoder packet can hold several voice frames. Only consume the next
// jitter-buffer packet after the last 20 ms of this one has played.
type browserPlayout struct {
	session *MediaSession
	clock   browserRTPClock
	filter  halfRateFilter
	header  rtp.Header
	pending []int16
	samples int
	target  *net.UDPAddr
}

func (p *browserPlayout) reset() {
	p.pending = nil
	p.filter = halfRateFilter{}
}

func (p *browserPlayout) next(buffer *imsJitterBuffer) (*rtp.Packet, error) {
	endpoint, codec, ok := p.session.endpoint()
	if !ok {
		return nil, nil
	}
	if p.target != endpoint.Address {
		p.reset()
		p.target = endpoint.Address
	}
	if len(p.pending) == 0 {
		packet, gap := buffer.pop()
		if gap {
			p.session.lost.Add(1)
			p.clock.skip()
			return nil, nil
		}
		if packet == nil {
			p.clock.idle()
			return nil, nil
		}
		p.header = packet.Header
		p.header.Timestamp = scaleTimestamp(packet.Timestamp, endpoint.ClockRate, int(p.session.audio.codec().ClockRate))
		if codec == nil {
			payload, err := g711ForBrowser(packet.Payload, endpoint.Codec)
			if err != nil {
				return nil, err
			}
			return p.playG711(payload)
		}
		if err := p.queueDecoded(packet.Payload, codec); err != nil {
			return nil, err
		}
	}
	frame := p.pending[:p.samples]
	p.pending = p.pending[p.samples:]
	return p.playPCM(frame)
}

func (p *browserPlayout) queueDecoded(payload []byte, codec RealtimeCodec) error {
	pcm, err := codec.Decode(payload)
	if err != nil {
		return err
	}
	p.samples = codec.SampleRate() / audioFramesPerSecond
	if (p.samples != browserSamplesPerFrame && p.samples != wideSamples) || len(pcm) == 0 || len(pcm)%p.samples != 0 {
		return errors.New("phone: incomplete or unsupported decoded voice frame")
	}
	p.pending = pcm
	return nil
}

func (p *browserPlayout) playG711(payload []byte) (*rtp.Packet, error) {
	if !p.session.audio.Wideband && p.session.audio.SpeakerGainDB == 0 {
		p.session.recordMixedFrame(mixFromIMS, payload)
		return p.packet(payload), nil
	}
	return p.playPCM(decodePCMU(payload))
}

func (p *browserPlayout) playPCM(frame []int16) (*rtp.Packet, error) {
	audio := p.session.audio
	pcm := applyGain(frame, audio.SpeakerGainDB)
	narrow := p.filter.narrowFrame(pcm)
	p.session.recordMixedFrame(mixFromIMS, narrow)
	if !audio.Wideband {
		return p.packet(narrow), nil
	}
	bandwidth := opus.BandwidthWideband
	if len(pcm) == browserSamplesPerFrame {
		bandwidth = opus.BandwidthNarrowband
	}
	buf := make([]byte, maxOpusPacketBytes)
	n, err := audio.encoder.EncodeSILK(pcm, bandwidth, buf)
	if err != nil {
		return nil, err
	}
	return p.packet(buf[:n]), nil
}

func (p *browserPlayout) packet(payload []byte) *rtp.Packet {
	browser := p.session.audio.codec()
	out := &rtp.Packet{Header: p.header, Payload: payload}
	p.header.Marker = false
	out.PayloadType = uint8(browser.PayloadType)
	p.clock.stamp(out, int(browser.ClockRate)/audioFramesPerSecond)
	return out
}

func (p *browserPlayout) tick(buffer *imsJitterBuffer) []byte {
	s := p.session
	packet, err := p.next(buffer)
	if err != nil {
		if s.imsRejected.Add(1) == 1 {
			logger.Warn("IMS 下行语音包未转发", "media_id", s.ID, "payload_type", p.header.PayloadType, "err", err)
		}
		s.lost.Add(1)
		p.clock.skip()
		return nil
	}
	if packet == nil {
		return nil
	}
	if s.track != nil {
		if err := s.track.WriteRTP(packet); err != nil {
			s.lost.Add(1)
			return nil
		}
	}
	s.fromIMS.Add(1)
	return packet.Payload
}
