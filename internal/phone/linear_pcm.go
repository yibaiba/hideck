package phone

import (
	"context"
	"encoding/binary"
	"fmt"
)

// LinearPCM is the local mono L16 bridge between native VoLTE and the phone
// service. It is not advertised in offers sent to carriers.
type LinearPCM struct{}

const LinearPayloadType = 112

func (LinearPCM) SampleRate() int { return wideRate }
func (LinearPCM) Close() error    { return nil }
func (LinearPCM) Decode(payload []byte) ([]int16, error) {
	if len(payload) != wideSamples*2 {
		return nil, fmt.Errorf("phone: expected 20ms L16, got %d bytes", len(payload))
	}
	pcm := make([]int16, wideSamples)
	for i := range pcm {
		pcm[i] = int16(binary.BigEndian.Uint16(payload[2*i:]))
	}
	return pcm, nil
}

func (LinearPCM) Encode(pcm []int16) ([]byte, error) {
	if len(pcm) != wideSamples {
		return nil, fmt.Errorf("phone: expected 20ms L16, got %d samples", len(pcm))
	}
	payload := make([]byte, wideSamples*2)
	for i, v := range pcm {
		binary.BigEndian.PutUint16(payload[2*i:], uint16(v))
	}
	return payload, nil
}

func localLinearEndpoint(selection endpointSelection, pt int, codec rtpCodec) bool {
	return codec.name == "L16" && codec.clockRate == wideRate && pt == LinearPayloadType && selection.host == "127.0.0.1"
}

// Keep the local playback preference out of the carrier's SDP. The gateway
// forwards the call context to the backend selected at dial time.
type nativeWidebandKey struct{}

func (s *MediaSession) dialContext(ctx context.Context) context.Context {
	if !s.audio.Wideband {
		return ctx
	}
	return context.WithValue(ctx, nativeWidebandKey{}, true)
}

func NativeWidebandRequested(ctx context.Context) bool {
	wide, _ := ctx.Value(nativeWidebandKey{}).(bool)
	return wide
}

// NativeAudioRate checks the local answer without resolving the supplied host.
func NativeAudioRate(sdp string) (int, error) {
	selection := readAudioDescription(sdp)
	for _, pt := range selection.payloadTypes {
		codec, ok := selection.audioCodec(pt)
		if !ok {
			continue
		}
		if pt == pcmPayloadType && codec.name == "PCMU" && codec.clockRate == browserClockRate {
			return browserClockRate, nil
		}
		if codec.name == "L16" {
			return wideRate, nil
		}
	}
	return 0, fmt.Errorf("phone: native media answer has no usable audio format")
}
