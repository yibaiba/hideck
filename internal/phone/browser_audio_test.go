package phone

import (
	"context"
	"fmt"
	"math"
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/pion/opus"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

func TestAudioGainValidationAndClipping(t *testing.T) {
	for _, a := range []BrowserAudio{{MicGainDB: 13}, {SpeakerGainDB: -13}} {
		if a.validate() == nil {
			t.Fatal("accepted out-of-range gain")
		}
	}
	in := []int16{-30000, -1000, 0, 1000, 30000}
	if got := applyGain(in, 6); !slices.Equal(got, []int16{-32768, -1995, 0, 1995, 32767}) {
		t.Fatal(got)
	}
	if got := applyGain(in, -6); got[3] != 501 {
		t.Fatal(got)
	}
	if !slices.Equal(in, applyGain(in, 0)) || in[0] != -30000 {
		t.Fatal("input modified")
	}
}

func TestLinearAudioRestrictedToLocalWideband(t *testing.T) {
	for _, sdp := range []string{strings.Replace(linearOffer(8888), "127.0.0.1", "192.0.2.1", 1), strings.ReplaceAll(linearOffer(8888), "16000", "8000")} {
		if _, err := parseRTPEndpoint(sdp); err == nil {
			t.Fatal("accepted unexpected L16 offer")
		}
	}
	if strings.Contains(plainAudioSDP(8888, nil), "L16") {
		t.Fatal("local codec offered to carrier")
	}
	if _, err := (LinearPCM{}).Decode(make([]byte, 639)); err == nil {
		t.Fatal("accepted partial frame")
	}
}

func linearOffer(port int) string {
	return fmt.Sprintf("c=IN IP4 127.0.0.1\r\nm=audio %d RTP/AVP 112\r\na=rtpmap:112 L16/16000\r\n", port)
}

func wideTone() []int16 {
	frame := make([]int16, wideSamples)
	for i := range frame {
		frame[i] = int16(11000 * math.Sin(2*math.Pi*5000*float64(i)/wideRate))
	}
	return frame
}

func toneLevel(pcm []int16, frequency float64) float64 {
	var x, y float64
	for i, sample := range pcm {
		angle := 2 * math.Pi * frequency * float64(i) / wideRate
		x += float64(sample) * math.Cos(angle)
		y += float64(sample) * math.Sin(angle)
	}
	return math.Hypot(x, y) * 2 / float64(len(pcm))
}

func TestBrowserOpusWidebandRoundTrip(t *testing.T) {
	audio := BrowserAudio{Wideband: true}
	// Use the browser's payload number and fmtp, independent of our local defaults.
	codec := audio.codec()
	codec.PayloadType = 109
	codec.SDPFmtpLine = "minptime=10;useinbandfec=1"
	peer, track, remote := newAudioBrowserPeer(t, codec)
	defer peer.Close()
	manager, err := NewMediaManager(MediaOptions{UDPAddress: ":0"})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	answer, err := manager.createBrowser(context.Background(), MediaRequest{Owner: "admin", BrowserOffer: BrowserOffer{SDP: completeLocalOffer(t, peer), Audio: audio}})
	if err != nil {
		t.Fatal(err)
	}
	if err = peer.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer.SDP}); err != nil {
		t.Fatal(err)
	}
	waitPeerConnected(t, peer)
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	session := manager.Get(answer.MediaID)
	if err = session.Attach(linearOffer(conn.LocalAddr().(*net.UDPAddr).Port)); err != nil {
		t.Fatal(err)
	}
	if len(readUDPRTP(t, conn).Payload) != 640 {
		t.Fatal("invalid prime")
	}
	browserToLinear(t, track, conn)
	linearToBrowser(t, conn, session.rtpConn.LocalAddr().(*net.UDPAddr))
	verifyBrowserAudio(t, waitRemoteTrack(t, remote))
}

func browserToLinear(t *testing.T, track *webrtc.TrackLocalStaticRTP, conn *net.UDPConn) {
	t.Helper()
	encoder, err := opus.NewEncoder(opus.WithBitrate(opusBitrate))
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, maxOpusPacketBytes)
	seq := 1
	for index, count := range []int{1, 2, 3, 1} {
		var pcm []int16
		for range count {
			pcm = append(pcm, wideTone()...)
		}
		size, err := encoder.EncodeSILK(pcm, opus.BandwidthWideband, buf)
		if err != nil {
			t.Fatal(err)
		}
		err = track.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: uint16(index + 1), Timestamp: uint32(seq * opusFrameTicks)}, Payload: buf[:size]})
		if err != nil {
			t.Fatal(err)
		}
		for range count {
			pkt := readUDPRTP(t, conn)
			frame, err := (LinearPCM{}).Decode(pkt.Payload)
			if err != nil || pkt.SequenceNumber != uint16(seq) || pkt.Timestamp != uint32(seq*wideSamples) || pkt.PayloadType != LinearPayloadType {
				t.Fatalf("invalid L16 frame %v %v", pkt.Header, err)
			}
			if seq >= 6 {
				checkHighTone(t, frame)
			}
			seq++
		}
	}
}

func linearToBrowser(t *testing.T, conn *net.UDPConn, addr *net.UDPAddr) {
	t.Helper()
	payload, err := (LinearPCM{}).Encode(wideTone())
	if err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= 6; n++ {
		writeUDPRTP(t, conn, addr, &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: LinearPayloadType, SequenceNumber: uint16(n), Timestamp: uint32(n * 320)}, Payload: payload})
	}
}

func verifyBrowserAudio(t *testing.T, track *webrtc.TrackRemote) {
	t.Helper()
	decoder, err := opus.NewDecoderWithOutput(wideRate, 1)
	if err != nil {
		t.Fatal(err)
	}
	frame := make([]int16, wideSamples)
	for n := 1; n <= 6; n++ {
		pkt := readRemoteRTP(t, track)
		count, err := decoder.DecodeToInt16(pkt.Payload, frame)
		if err != nil || count != wideSamples || pkt.Timestamp != uint32(n*960) || pkt.PayloadType != 109 {
			t.Fatalf("invalid Opus frame %v %v", pkt.Header, err)
		}
	}
	checkHighTone(t, frame)
}

func checkHighTone(t *testing.T, frame []int16) {
	t.Helper()
	// A detour through 8 kHz would alias this 5 kHz tone to 3 kHz.
	hi, alias := toneLevel(frame, 5000), toneLevel(frame, 3000)
	if hi < 1000 || hi <= alias {
		t.Fatalf("5 kHz lost: level %.0f, alias %.0f", hi, alias)
	}
}

func TestBrowserOpusWithNarrowEndpoint(t *testing.T) {
	audio, err := newBrowserAudioStream(BrowserAudio{Wideband: true})
	if err != nil {
		t.Fatal(err)
	}
	session := &MediaSession{audio: audio}
	endpoint := rtpEndpoint{Codec: "PCMU", ClockRate: 8000}
	opusData, err := (&browserPlayout{session: session}).playG711(repeatByte(0xff, 160))
	if err != nil {
		t.Fatal(err)
	}
	mic := microphoneStream{session: session}
	frames, err := mic.unpack(opusData, 8000)
	if err != nil || len(frames) != 1 {
		t.Fatalf("unpack: %d frames, %v", len(frames), err)
	}
	narrow, err := mic.encode(frames[0], opusData.Payload, audioTarget{endpoint: endpoint})
	if err != nil || len(narrow) != 160 {
		t.Fatalf("narrow endpoint: %d bytes, %v", len(narrow), err)
	}
}

func TestBrowserGainsApplyInSeparateDirections(t *testing.T) {
	session := &MediaSession{audio: browserAudioStream{BrowserAudio: BrowserAudio{MicGainDB: 6, SpeakerGainDB: -6}}}
	endpoint := rtpEndpoint{Codec: "PCMU", ClockRate: 8000}
	frame := repeatByte(pcmToMuLaw(1000), 160)
	mic, err := (&microphoneStream{session: session}).encode(microphoneFrame{pcm: decodePCMU(frame)}, frame, audioTarget{endpoint: endpoint})
	if err != nil {
		t.Fatal(err)
	}
	speaker, err := (&browserPlayout{session: session}).playG711(frame)
	if err != nil {
		t.Fatal(err)
	}
	if decodePCMU(mic)[0] < 1800 || decodePCMU(speaker.Payload)[0] > 550 {
		t.Fatal("incorrect gain directions")
	}
}

func TestOpusTimestampWrap(t *testing.T) {
	mic := microphoneStream{session: &MediaSession{audio: browserAudioStream{BrowserAudio: BrowserAudio{Wideband: true}}}}
	for _, rate := range []int{8000, 16000} {
		before := mic.timestamp(math.MaxUint32-479, rate)
		after := mic.timestamp(480, rate)
		if after-before != uint32(rate/50) {
			t.Fatalf("rate=%d step=%d", rate, after-before)
		}
	}
}
