package tgcall

import (
	"fmt"

	"github.com/pion/opus"
	"github.com/yibaiba/hideck/internal/phone"
)

const (
	// The cellular side of a call is narrow-band: 8 kHz mono in 20 ms frames,
	// as the phone service exchanges it.
	frameSamples = phone.HeadlessFrameSamples
	// Opus RTP always counts time at 48 kHz, whatever the audio bandwidth.
	opusTimestampStep = 960
	opusBitrate       = 20000
	maxPacketSamples  = 960 // 120 ms at 8 kHz, the longest Opus packet
	// A gap longer than this is a pause in speech, not packet loss: nothing
	// is made up for it.
	maxConcealedFrames = 5
)

// voiceEncoder turns 8 kHz PCM frames into Opus packets. It writes SILK-only
// narrow-band packets, which is Opus' own mode for telephone-band speech, so
// nothing has to be resampled.
type voiceEncoder struct {
	encoder *opus.Encoder
	buffer  []byte
}

func newVoiceEncoder() (*voiceEncoder, error) {
	encoder, err := opus.NewEncoder(opus.WithBitrate(opusBitrate))
	if err != nil {
		return nil, fmt.Errorf("create Opus encoder: %w", err)
	}
	return &voiceEncoder{encoder: encoder, buffer: make([]byte, 1500)}, nil
}

// Encode returns one Opus packet for one 20 ms frame.
func (e *voiceEncoder) Encode(pcm []int16) ([]byte, error) {
	if len(pcm) != frameSamples {
		return nil, fmt.Errorf("Opus encoder needs %d samples per frame, got %d", frameSamples, len(pcm))
	}
	written, err := e.encoder.EncodeSILK(pcm, opus.BandwidthNarrowband, e.buffer)
	if err != nil {
		return nil, fmt.Errorf("encode Opus: %w", err)
	}
	return append([]byte(nil), e.buffer[:written]...), nil
}

// voiceDecoder turns the Opus packets of one RTP stream into 8 kHz PCM
// frames. Telegram clients send 48 kHz Opus in any mode; the decoder resamples
// to the telephone band itself.
type voiceDecoder struct {
	decoder  opus.Decoder
	scratch  []int16
	pending  []int16
	started  bool
	lastSeq  uint16
	lost     uint64
	rejected uint64
}

func newVoiceDecoder() (*voiceDecoder, error) {
	decoder, err := opus.NewDecoderWithOutput(phone.HeadlessSampleRate, 1)
	if err != nil {
		return nil, fmt.Errorf("create Opus decoder: %w", err)
	}
	return &voiceDecoder{decoder: decoder, scratch: make([]int16, maxPacketSamples)}, nil
}

// Accept decodes the packet with RTP sequence number seq and returns the
// whole 20 ms frames that are ready to play, in order. Packets that arrive
// late or twice are dropped. A short run of lost packets is filled first:
// the last one from the forward error correction inside this packet when it
// carries any, the others by concealment.
func (d *voiceDecoder) Accept(seq uint16, payload []byte) [][]int16 {
	if len(payload) == 0 {
		return nil
	}
	if d.started {
		gap := int(int16(seq - d.lastSeq))
		if gap <= 0 {
			return nil
		}
		if missing := gap - 1; missing > 0 {
			d.lost += uint64(missing)
			if missing <= maxConcealedFrames {
				d.conceal(missing, payload)
			}
		}
	}
	d.started, d.lastSeq = true, seq
	samples, err := d.decoder.DecodeToInt16(payload, d.scratch)
	if err != nil {
		d.rejected++
		return d.frames()
	}
	d.pending = append(d.pending, d.scratch[:samples]...)
	return d.frames()
}

func (d *voiceDecoder) conceal(missing int, next []byte) {
	frame := make([]int16, frameSamples)
	for index := 0; index < missing; index++ {
		var err error
		if index == missing-1 {
			err = d.decoder.DecodeFEC(next, frame)
		} else {
			err = d.decoder.DecodePLC(frame)
		}
		if err != nil {
			// Neither recovery applies to this packet shape: leave the gap.
			// The sender to the phone network fills it with silence.
			return
		}
		d.pending = append(d.pending, frame...)
	}
}

func (d *voiceDecoder) frames() [][]int16 {
	var frames [][]int16
	for len(d.pending) >= frameSamples {
		frames = append(frames, append([]int16(nil), d.pending[:frameSamples]...))
		d.pending = d.pending[frameSamples:]
	}
	if len(d.pending) == 0 {
		d.pending = nil
	}
	return frames
}
