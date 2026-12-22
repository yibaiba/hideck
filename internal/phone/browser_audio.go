package phone

import (
	"fmt"
	"math"

	"github.com/pion/opus"
	"github.com/pion/webrtc/v4"
)

const (
	wideRate           = 16000
	wideSamples        = wideRate / audioFramesPerSecond
	opusClockRate      = 48000 // RTP clock, independent of the decoded sample rate.
	opusPayloadType    = 111
	opusBitrate        = 24000
	maxOpusPacketBytes = 1500
	maxGainDB          = 12
)

type BrowserAudio struct {
	Wideband      bool `json:"wideband"`
	MicGainDB     int  `json:"mic_gain_db"`
	SpeakerGainDB int  `json:"speaker_gain_db"`
}

type BrowserOffer struct {
	SDP   string       `json:"sdp"`
	Audio BrowserAudio `json:"audio"`
}

func (a BrowserAudio) validate() error {
	if a.MicGainDB < -maxGainDB || a.MicGainDB > maxGainDB || a.SpeakerGainDB < -maxGainDB || a.SpeakerGainDB > maxGainDB {
		return fmt.Errorf("phone: audio gain must be within ±%d dB", maxGainDB)
	}
	return nil
}

func (a BrowserAudio) codec() webrtc.RTPCodecParameters {
	if a.Wideband {
		return webrtc.RTPCodecParameters{RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType: webrtc.MimeTypeOpus, ClockRate: opusClockRate, Channels: 2,
			SDPFmtpLine: "minptime=20;maxplaybackrate=16000;sprop-maxcapturerate=16000;stereo=0",
		}, PayloadType: opusPayloadType}
	}
	return webrtc.RTPCodecParameters{RTPCodecCapability: webrtc.RTPCodecCapability{
		MimeType: webrtc.MimeTypePCMU, ClockRate: browserClockRate, Channels: 1,
	}, PayloadType: pcmPayloadType}
}

// The playout worker owns this encoder. Each remote track owns its decoder.
type browserAudioStream struct {
	BrowserAudio
	encoder *opus.Encoder
}

func newBrowserAudioStream(a BrowserAudio) (browserAudioStream, error) {
	stream := browserAudioStream{BrowserAudio: a}
	if !a.Wideband {
		return stream, nil
	}
	encoder, err := opus.NewEncoder(opus.WithBitrate(opusBitrate))
	if err != nil {
		return stream, err
	}
	stream.encoder = encoder
	return stream, nil
}

func applyGain(samples []int16, db int) []int16 {
	if db == 0 {
		return samples
	}
	factor := math.Pow(10, float64(db)/20)
	result := make([]int16, len(samples))
	for i, s := range samples {
		result[i] = int16(max(math.MinInt16, min(math.MaxInt16, math.Round(float64(s)*factor))))
	}
	return result
}

func (s *MediaSession) notePeak(pcm []int16) {
	var peak uint64
	for _, sample := range pcm {
		peak = max(peak, uint64(math.Abs(float64(sample))))
	}
	for old := s.browserPeak.Load(); peak > old; old = s.browserPeak.Load() {
		if s.browserPeak.CompareAndSwap(old, peak) {
			break
		}
	}
}
