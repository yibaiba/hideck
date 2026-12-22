package volte

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/yibaiba/hideck/internal/phone"
	"github.com/yibaiba/hideck/pkg/logger"
)

type pcmFormat struct{ wide bool }

func (f pcmFormat) rate() int {
	if f.wide {
		return (phone.LinearPCM{}).SampleRate()
	}
	return pcmuClockRate
}

func (f pcmFormat) samples() int { return f.rate() / int(time.Second/pcmuFrameDuration) }
func (f pcmFormat) payloadType() uint8 {
	if f.wide {
		return phone.LinearPayloadType
	}
	return pcmuPayloadType
}

func (f pcmFormat) offer(port int) string {
	codec := "PCMU"
	if f.wide {
		codec = "L16"
	}
	return fmt.Sprintf("v=0\r\no=hideck 0 0 IN IP4 127.0.0.1\r\ns=HiDeck VoLTE\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=audio %d RTP/AVP %d 101\r\na=rtpmap:%d %s/%d\r\na=rtpmap:101 telephone-event/8000\r\na=fmtp:101 0-15\r\na=ptime:20\r\na=sendrecv\r\n", port, f.payloadType(), f.payloadType(), codec, f.rate())
}

func (f pcmFormat) encode(frame []int16) ([]byte, error) {
	if f.wide {
		return (phone.LinearPCM{}).Encode(frame)
	}
	return phone.EncodePCMU(frame), nil
}

func (f pcmFormat) decode(payload []byte) ([]int16, error) {
	if f.wide {
		return (phone.LinearPCM{}).Decode(payload)
	}
	return phone.DecodePCMU(payload), nil
}

func formatForPCM(p PCMPort) pcmFormat {
	if provider, ok := p.(interface{ pcmFormat() pcmFormat }); ok {
		return provider.pcmFormat()
	}
	return pcmFormat{}
}

func readUSBFormat(device string) pcmFormat {
	return usbPCMFormat(device, os.ReadFile)
}

// Keep PCMU first for headless and default callers. A wideband browser
// selects L16 only when the local USB descriptors support both directions.
func (f pcmFormat) incomingOffer(port int) string {
	if !f.wide {
		return f.offer(port)
	}
	return fmt.Sprintf("v=0\r\no=hideck 0 0 IN IP4 127.0.0.1\r\ns=HiDeck VoLTE\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=audio %d RTP/AVP 0 %d 101\r\na=rtpmap:0 PCMU/8000\r\na=rtpmap:%d L16/%d\r\na=rtpmap:101 telephone-event/8000\r\na=fmtp:101 0-15\r\na=ptime:20\r\na=sendrecv\r\n", port, f.payloadType(), f.payloadType(), f.rate())
}

// Read the USB stream descriptors without opening either PCM endpoint while ringing.
func usbPCMFormat(device string, read func(string) ([]byte, error)) pcmFormat {
	card, dev, err := parseALSADevice(device)
	if err != nil {
		return pcmFormat{}
	}
	raw, err := read(fmt.Sprintf("/proc/asound/card%d/stream%d", card, dev))
	if err != nil {
		logger.Warn("VoLTE 无法读取 USB 声卡能力，使用原有 8 kHz 模式", "device", device, "err", err)
		return pcmFormat{}
	}
	return pcmFormat{wide: duplexWideband(string(raw))}
}

func duplexWideband(raw string) bool {
	section := ""
	wide := map[string]bool{}
	mono, s16 := false, false
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		key, value, _ := strings.Cut(line, ":")
		switch {
		case line == "Playback:" || line == "Capture:":
			section, mono, s16 = key, false, false
		case strings.HasPrefix(line, "Altset "):
			mono, s16 = false, false
		case key == "Format":
			s16 = strings.TrimSpace(value) == "S16_LE"
		case key == "Channels":
			mono = strings.TrimSpace(value) == "1"
		case key == "Rates" && mono && s16:
			wide[section] = wide[section] || hasWideRate(value)
		}
	}
	return wide["Playback"] && wide["Capture"]
}

func hasWideRate(rates string) bool {
	for _, rate := range strings.Split(rates, ",") {
		if strings.TrimSpace(rate) == "16000" {
			return true
		}
	}
	return false
}
