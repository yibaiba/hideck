package volte

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/iniwex5/quectel-qmi-go/pkg/qmi"
	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/yibaiba/hideck/internal/phone"
)

func TestUSBVoiceFormatRequiresMatchingDuplexDescriptors(t *testing.T) {
	const mono = "\n    Altset 1\n    Format: S16_LE\n    Channels: 1\n    Rates: 8000, 16000\n"
	playback := "Playback:" + mono
	capture := "Capture:" + mono
	for _, tc := range []struct {
		descriptor string
		wide       bool
	}{
		{playback + capture, true},
		{playback, false},
		{playback + strings.Replace(capture, "16000", "48000", 1), false},
		{playback + strings.Replace(capture, "S16_LE", "S24_LE", 1), false},
		{strings.Replace(playback, "Channels: 1", "Channels: 2", 1) + capture, false},
		{playback + "Capture:\n    Altset 1\n    Format: S16_LE\n    Channels: 1\n    Rates: 8000\n    Altset 2\n    Rates: 16000\n", false},
	} {
		format := usbPCMFormat("hw:3,0", func(path string) ([]byte, error) {
			if path != "/proc/asound/card3/stream0" {
				t.Fatal(path)
			}
			return []byte(tc.descriptor), nil
		})
		if format.wide != tc.wide {
			t.Fatalf("format %+v for %s", format, tc.descriptor)
		}
	}
}

type wideTestPCM struct{ *memPCM }

func (*wideTestPCM) pcmFormat() pcmFormat { return pcmFormat{wide: true} }

func TestWidePCMBridgePreservesBothHalvesOfFrame(t *testing.T) {
	f := pcmFormat{wide: true}
	tone := make([]int16, 320)
	for i := range tone {
		tone[i] = int16(i - 160)
	}
	input := &wideTestPCM{&memPCM{toRead: [][]int16{tone, tone, tone, tone, tone}}}
	output := &wideTestPCM{&memPCM{}}
	left, right := net.Pipe()
	down := NewPCMBridge(newPacketPipe(left), addr{"peer"}, output, false)
	up := NewPCMBridge(newPacketPipe(right), addr{"peer"}, input, false)
	defer down.Close()
	defer up.Close()
	if down.format != f || !strings.Contains(f.offer(4000), "L16/16000") {
		t.Fatal("expected L16")
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if slices.Equal(output.lastWritten(), tone) {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("wideband audio did not survive the PCM bridge, samples=%d", len(output.lastWritten()))
}

func TestWidePCMRejectsWrongPacketAndRateChange(t *testing.T) {
	f := pcmFormat{wide: true}
	if _, ok := f.parseRTP(encodePCMURTP(1, 0, make([]byte, 160))); ok {
		t.Fatal("accepted PCMU as L16")
	}
	if _, ok := f.parseRTP(f.encodeRTP(1, 0, make([]byte, 320))); ok {
		t.Fatal("accepted a short L16 packet")
	}
	narrow := &memPCM{}
	pcm := newDeferredPCM(func(context.Context, pcmFormat) (PCMPort, error) { return narrow, nil })
	pcm.format = f
	defer pcm.Close()
	if err := pcm.activate(context.Background(), f); err == nil || !narrow.isClosed() {
		t.Fatal("accepted a different sampling rate after ringing")
	}
}

func TestOutgoingUSBDefaultsToNarrowOnWidebandCard(t *testing.T) {
	host := newFakeModem()
	host.IMS, host.VoLTE, host.Audio = 1, 1, "hw:1,0"
	host.USB[len(host.USB)-1] = "1"
	ctl := NewControllerWithBackup(host, t.TempDir())
	if err := ctl.Enable(context.Background(), "wwan1"); err != nil {
		t.Fatal(err)
	}
	defer ctl.Disable("wwan1")
	ctl.usbFormat = func(string) pcmFormat { return pcmFormat{wide: true} }
	openedRate := 0
	ctl.openPCM = func(_ context.Context, _ string, selected pcmFormat) (PCMPort, error) {
		openedRate = selected.rate()
		return &memPCM{}, nil
	}
	remote := rebindUDP(t)
	snapshot, err := ctl.BeginCall(context.Background(), voicehost.BeginCallRequest{
		DeviceID: "wwan1", Callee: "10010", SDP: pcmuOfferSDP(remote.LocalAddr().(*net.UDPAddr).Port),
	})
	if err != nil {
		t.Fatal(err)
	}
	rate, err := phone.NativeAudioRate(snapshot.ClientSDP)
	if err != nil || openedRate != pcmuClockRate || rate != openedRate {
		t.Fatalf("opened %d Hz, negotiated %d Hz, err=%v", openedRate, rate, err)
	}
	verifyActiveFormat(t, remote, pcmFormat{})
}

func TestIncomingUSBAudioRateSelectedAtClaim(t *testing.T) {
	for _, wide := range []bool{false, true} {
		t.Run(fmt.Sprint(wide), func(t *testing.T) {
			host := newFakeModem()
			host.IMS, host.VoLTE, host.Audio = 1, 1, "hw:1,0"
			host.USB[len(host.USB)-1] = "1"
			ctl := NewControllerWithBackup(host, t.TempDir())
			if err := ctl.Enable(context.Background(), "wwan1"); err != nil {
				t.Fatal(err)
			}
			defer ctl.Disable("wwan1")
			ctl.usbFormat = func(string) pcmFormat { return pcmFormat{wide: true} }
			opens := 0
			ctl.openPCM = func(_ context.Context, _ string, selected pcmFormat) (PCMPort, error) {
				opens++
				if selected.wide != wide {
					t.Fatalf("selected %d Hz", selected.rate())
				}
				if wide {
					return &wideTestPCM{&memPCM{}}, nil
				}
				return &memPCM{}, nil
			}
			var incoming voicehost.IncomingCall
			ctl.SubscribeIncomingCalls(func(c voicehost.IncomingCall) { incoming = c })
			host.fireVoice(&qmi.VoiceAllCallInfo{Calls: []qmi.VoiceCallInfo{{ID: 1, State: qmiCallIncoming, Direction: qmiDirMT}}})
			if opens != 0 || !strings.Contains(incoming.OfferSDP, "L16/16000") || !strings.Contains(incoming.OfferSDP, "PCMU/8000") {
				t.Fatal("expected both formats without opening PCM")
			}
			format := pcmFormat{wide: wide}
			remote := rebindUDP(t)
			selected := format.offer(remote.LocalAddr().(*net.UDPAddr).Port)
			answer, err := ctl.AnswerIncomingCall(context.Background(), voicehost.AnswerRequest{DeviceID: "wwan1", CallID: incoming.CallID, SDP: selected})
			rate, rateErr := phone.NativeAudioRate(answer.OfferSDP)
			if err != nil || rateErr != nil || opens != 1 || rate != format.rate() {
				t.Fatalf("answer %+v, opens=%d err=%v", answer, opens, err)
			}
			verifyActiveFormat(t, remote, format)
			next := rebindUDP(t)
			err = ctl.UpdateCallMedia("wwan1", incoming.CallID, format.offer(next.LocalAddr().(*net.UDPAddr).Port))
			if err != nil || opens != 1 {
				t.Fatalf("takeover opens=%d err=%v", opens, err)
			}
			verifyActiveFormat(t, next, format)
		})
	}
}

func verifyActiveFormat(t *testing.T, remote *net.UDPConn, format pcmFormat) {
	t.Helper()
	if err := remote.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2048)
	n, err := remote.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := format.parseRTP(buf[:n]); !ok {
		t.Fatalf("not %d Hz RTP", format.rate())
	}
}
