package phone

import (
	"context"
	"math"
	"net"
	"slices"
	"testing"

	"github.com/pion/opus"
	"github.com/pion/rtp"
)

func TestOpusVariablePacketDuration(t *testing.T) {
	for _, rate := range []int{8000, 16000} {
		encoder, err := opus.NewEncoder(opus.WithBitrate(opusBitrate))
		if err != nil {
			t.Fatal(err)
		}
		mic := microphoneStream{session: &MediaSession{audio: browserAudioStream{BrowserAudio: BrowserAudio{Wideband: true}}}}
		var ts uint32 = math.MaxUint32 - 959
		var next uint16 = math.MaxUint16
		buf := make([]byte, maxOpusPacketBytes)
		for i, frames := range []int{1, 2, 3, 1} {
			n, err := encoder.EncodeSILK(make([]int16, wideSamples*frames), opus.BandwidthWideband, buf)
			if err != nil {
				t.Fatal(err)
			}
			packet := &rtp.Packet{Header: rtp.Header{Timestamp: ts, SequenceNumber: uint16(65535 + i)}, Payload: buf[:n]}
			batch, err := mic.unpack(packet, rate)
			if err != nil {
				t.Fatal(err)
			}
			if len(batch) != frames {
				t.Fatalf("wanted %d frames, got %d", frames, len(batch))
			}
			for _, frame := range batch {
				if frame.seq != next || frame.time != ts || len(frame.pcm) != rate/50 {
					t.Fatalf("seq=%d time=%d length=%d", frame.seq, frame.time, len(frame.pcm))
				}
				next++
				ts += 960
			}
		}
	}
}

func TestAMRMultiFramePlayout(t *testing.T) {
	for _, wide := range []bool{false, true} {
		for _, rate := range []int{8000, 16000} {
			audio, err := newBrowserAudioStream(BrowserAudio{Wideband: wide})
			if err != nil {
				t.Fatal(err)
			}
			endpoint := rtpEndpoint{Codec: "AMR", ClockRate: rate, Address: &net.UDPAddr{}}
			if rate == wideRate {
				endpoint.Codec = "AMR-WB"
			}
			codec := &vectorRealtimeCodec{sampleRate: rate, pcmSamples: rate / 25}
			session := &MediaSession{audio: audio, remote: endpoint, realtimeCodec: codec, attached: true}
			player := browserPlayout{session: session}
			buffer := newIMSJitterBuffer()
			for i := range 2 {
				buffer.push(&rtp.Packet{Header: rtp.Header{SequenceNumber: uint16(i + 1), Timestamp: uint32(i * rate / 25)}})
			}
			for i := range 4 {
				pkt, err := player.next(buffer)
				if err != nil || pkt == nil {
					t.Fatalf("rate=%d wide=%t tick=%d err=%v", rate, wide, i, err)
				}
				want := uint32(i) * audio.codec().ClockRate / 50
				if pkt.Timestamp != want || pkt.SequenceNumber != uint16(i+1) {
					t.Fatalf("packet %d: %+v", i, pkt.Header)
				}
				if !wide && len(pkt.Payload) != 160 {
					t.Fatalf("PCMU length %d", len(pkt.Payload))
				}
			}
		}
	}
}

func TestDownsampleRejectsAliasing(t *testing.T) {
	for _, hz := range []int{1000, 3000, 5000, 7000} {
		pcm := make([]int16, wideSamples*3)
		for i := range pcm {
			pcm[i] = int16(11000 * math.Sin(2*math.Pi*float64(hz*i)/wideRate))
		}
		samples := downsamplePCM(pcm)[browserSamplesPerFrame:]
		power := 0.0
		for _, v := range samples {
			power += float64(v) * float64(v)
		}
		amplitude := math.Sqrt(2 * power / float64(len(samples)))
		if hz < 4000 && amplitude < 10500 || hz > 4000 && amplitude > 100 {
			t.Errorf("%d Hz output amplitude %.0f", hz, amplitude)
		}
	}
}

func TestOpusShortPacketsDoNotJoinAcrossGap(t *testing.T) {
	mic := microphoneStream{session: &MediaSession{audio: browserAudioStream{BrowserAudio: BrowserAudio{Wideband: true}}}}
	// Single 10 ms CELT silence packet, followed by a gap and two adjacent packets.
	for i, ts := range []uint32{0, 960, 1440} {
		packet := rtp.Packet{Header: rtp.Header{SequenceNumber: uint16(i), Timestamp: ts}, Payload: []byte{0xf0, 0xff, 0xfe}}
		frames, err := mic.unpack(&packet, wideRate)
		if err != nil {
			t.Fatal(err)
		}
		if i < 2 && len(frames) != 0 {
			t.Fatal("joined non-contiguous audio")
		}
		if i == 2 && (len(frames) != 1 || frames[0].time != 960 || len(frames[0].pcm) != wideSamples) {
			t.Fatal("missing combined 20 ms frame")
		}
	}
}

func TestNativeVoicePreferenceAndTakeover(t *testing.T) {
	offer := "c=IN IP4 127.0.0.1\r\nm=audio 40000 RTP/AVP 0 112 101\r\na=rtpmap:0 PCMU/8000\r\na=rtpmap:112 L16/16000\r\n"
	for _, wide := range []bool{false, true} {
		session := MediaSession{audio: browserAudioStream{BrowserAudio: BrowserAudio{Wideband: wide}}}
		if NativeWidebandRequested(session.dialContext(context.Background())) != wide {
			t.Fatal("dial preference lost")
		}
		selected, err := parseMediaEndpoint(offer, nil, wide)
		if err != nil || (selected.Codec == "L16") != wide {
			t.Fatalf("unexpected selection %+v, %v", selected, err)
		}
		fixed := plainSelectedAudioSDP(40000, selected)
		rebound, err := parseMediaEndpoint(fixed, nil, !wide)
		if err != nil || rebound.Codec != selected.Codec {
			t.Fatal("takeover changed the active rate")
		}
	}
}

func TestDownsampleMaintainsHistoryAcrossFrames(t *testing.T) {
	pcm := append(wideTone(), wideTone()...)
	var filter halfRateFilter
	got := append(filter.process(pcm[:wideSamples]), filter.process(pcm[wideSamples:])...)
	if !slices.Equal(got, downsamplePCM(pcm)) {
		t.Fatal("filter reset at packet boundary")
	}
}
