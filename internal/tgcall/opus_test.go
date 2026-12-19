package tgcall

import (
	"math"
	"testing"
)

// voiceLike is a voiced signal with a moving pitch and two formants, the kind
// of audio the speech modes of Opus are built for.
func voiceLike(seconds float64) []int16 {
	total := int(seconds * 8000)
	pcm := make([]int16, total)
	phase := 0.0
	for index := range pcm {
		at := float64(index) / 8000
		pitch := 120 + 40*math.Sin(2*math.Pi*0.7*at)
		phase += 2 * math.Pi * pitch / 8000
		envelope := 0.5 + 0.5*math.Sin(2*math.Pi*2.5*at)
		value := 0.0
		for harmonic := 1; harmonic <= 20 && pitch*float64(harmonic) < 3400; harmonic++ {
			frequency := pitch * float64(harmonic)
			gain := 1/(1+math.Pow((frequency-700)/500, 2)) + 0.6/(1+math.Pow((frequency-1800)/400, 2))
			value += gain * math.Sin(float64(harmonic)*phase)
		}
		pcm[index] = int16(math.Max(-32000, math.Min(32000, value*envelope*3000)))
	}
	return pcm
}

// similarity is the best normalised correlation of two signals over a short
// range of delays; codecs delay their output by a few milliseconds.
func similarity(reference, decoded []int16) float64 {
	best := 0.0
	for delay := 0; delay <= 400; delay++ {
		var cross, first, second float64
		for index := 0; index < len(reference) && index+delay < len(decoded); index++ {
			a, b := float64(reference[index]), float64(decoded[index+delay])
			cross, first, second = cross+a*b, first+a*a, second+b*b
		}
		if value := cross / math.Sqrt(first*second+1); value > best {
			best = value
		}
	}
	return best
}

func encodeAll(t *testing.T, source []int16) [][]byte {
	t.Helper()
	encoder, err := newVoiceEncoder()
	if err != nil {
		t.Fatal(err)
	}
	var packets [][]byte
	for offset := 0; offset+frameSamples <= len(source); offset += frameSamples {
		packet, err := encoder.Encode(source[offset : offset+frameSamples])
		if err != nil {
			t.Fatal(err)
		}
		packets = append(packets, packet)
	}
	return packets
}

func TestVoiceSurvivesTheOpusRoundTrip(t *testing.T) {
	source := voiceLike(2)
	packets := encodeAll(t, source)
	decoder, err := newVoiceDecoder()
	if err != nil {
		t.Fatal(err)
	}
	var decoded []int16
	bytes := 0
	for index, packet := range packets {
		bytes += len(packet)
		// SILK-only, narrow-band, 20 ms: configuration 1 of RFC 6716.
		if config := packet[0] >> 3; config != 1 {
			t.Fatalf("packet %d has Opus configuration %d, want SILK narrow-band 20 ms", index, config)
		}
		for _, frame := range decoder.Accept(uint16(index), packet) {
			decoded = append(decoded, frame...)
		}
	}
	if len(decoded) != len(packets)*frameSamples {
		t.Fatalf("decoded %d samples from %d packets", len(decoded), len(packets))
	}
	if score := similarity(source, decoded); score < 0.95 {
		t.Fatalf("decoded voice correlates %.3f with the source, want at least 0.95", score)
	}
	if kbps := float64(bytes) * 8 / float64(len(packets)) / 20; kbps > 32 {
		t.Fatalf("voice costs %.1f kbit/s, want a telephone-grade rate", kbps)
	}
}

func TestDecoderFillsShortLossAndDropsLateAndRepeatedPackets(t *testing.T) {
	packets := encodeAll(t, voiceLike(1))
	decoder, err := newVoiceDecoder()
	if err != nil {
		t.Fatal(err)
	}
	if frames := decoder.Accept(100, packets[0]); len(frames) != 1 {
		t.Fatalf("first packet gave %d frames", len(frames))
	}
	if frames := decoder.Accept(100, packets[0]); frames != nil {
		t.Fatal("a repeated packet must be dropped")
	}
	if frames := decoder.Accept(99, packets[0]); frames != nil {
		t.Fatal("a late packet must be dropped")
	}
	// Two packets are lost before this one: three frames come out, the two
	// that were made up and the one that arrived.
	if frames := decoder.Accept(103, packets[3]); len(frames) != 3 {
		t.Fatalf("a two-packet loss gave %d frames, want 3", len(frames))
	}
	// A long silence is not concealed, and the sequence number may wrap.
	decoder.lastSeq = 65530
	if frames := decoder.Accept(40, packets[4]); len(frames) != 1 {
		t.Fatalf("a long gap gave %d frames, want only the new one", len(frames))
	}
	if frames := decoder.Accept(41, nil); frames != nil {
		t.Fatal("an empty payload must be ignored")
	}
	if frames := decoder.Accept(42, []byte{0xff, 0xff, 0xff}); frames != nil {
		// A packet the decoder refuses yields no audio and no panic.
		t.Fatalf("a malformed packet gave %d frames", len(frames))
	}
}

func TestEncoderRefusesOtherFrameSizes(t *testing.T) {
	encoder, err := newVoiceEncoder()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := encoder.Encode(make([]int16, 80)); err == nil {
		t.Fatal("a 10 ms frame must be refused")
	}
}
