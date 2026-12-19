package calls

import (
	"encoding/json"
	"strconv"

	"github.com/go-faster/errors"
)

// tgcalls JSON signaling message types (the "@type" discriminator).
const (
	typeInitialSetup      = "InitialSetup"
	typeCandidates        = "Candidates"
	typeMediaState        = "MediaState"
	typeNegotiateChannels = "NegotiateChannels"
)

const (
	contentAudio = "audio"
	contentVideo = "video"
)

type sigFingerprint struct {
	Hash        string `json:"hash"`
	Setup       string `json:"setup"`
	Fingerprint string `json:"fingerprint"`
}

// sigFeedback always carries both keys: the tgcalls parser rejects a
// feedback type without "subtype" and, with it, the whole message.
type sigFeedback struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
}

// sigPayloadType is serialized in full, as Telegram clients do.
type sigPayloadType struct {
	ID            int               `json:"id"`
	Name          string            `json:"name"`
	Clockrate     int               `json:"clockrate"`
	Channels      int               `json:"channels"`
	FeedbackTypes []sigFeedback     `json:"feedbackTypes"`
	Parameters    map[string]string `json:"parameters"`
}

type sigSsrcGroup struct {
	Semantics string    `json:"semantics"`
	Ssrcs     []flexU32 `json:"ssrcs"`
}

type sigExtension struct {
	ID  int    `json:"id"`
	URI string `json:"uri"`
}

// initialSetupMessage carries the ICE credentials and the DTLS fingerprint.
type initialSetupMessage struct {
	Type         string           `json:"@type"`
	Ufrag        string           `json:"ufrag"`
	Pwd          string           `json:"pwd"`
	Renomination bool             `json:"renomination"`
	Fingerprints []sigFingerprint `json:"fingerprints"`
}

type candidateDescription struct {
	SdpString string `json:"sdpString"`
}

// candidatesMessage carries trickled ICE candidates.
type candidatesMessage struct {
	Type       string                 `json:"@type"`
	Candidates []candidateDescription `json:"candidates"`
}

// mediaStateMessage reports microphone and camera state to the peer.
type mediaStateMessage struct {
	Type            string `json:"@type"`
	Muted           bool   `json:"muted"`
	LowBattery      bool   `json:"lowBattery"`
	VideoState      string `json:"videoState"`
	VideoRotation   int    `json:"videoRotation"`
	ScreencastState string `json:"screencastState"`
}

// mediaContent describes one media channel. In an offer it is a channel the
// sender transmits on; in an answer it repeats an offered channel.
type mediaContent struct {
	Type          string           `json:"type"`
	Ssrc          flexU32          `json:"ssrc"`
	SsrcGroups    []sigSsrcGroup   `json:"ssrcGroups,omitempty"`
	PayloadTypes  []sigPayloadType `json:"payloadTypes,omitempty"`
	RtpExtensions []sigExtension   `json:"rtpExtensions"`
}

// negotiateChannelsMessage is an offer or an answer of the channel negotiation.
type negotiateChannelsMessage struct {
	Type       string         `json:"@type"`
	ExchangeID flexU32        `json:"exchangeId"`
	Contents   []mediaContent `json:"contents"`
}

// flexU32 is a 32-bit number that Telegram clients write as a decimal string
// and accept as either a string or a number.
type flexU32 uint32

func (v flexU32) MarshalJSON() ([]byte, error) {
	return json.Marshal(strconv.FormatUint(uint64(v), 10))
}

func (v *flexU32) UnmarshalJSON(data []byte) error {
	var text string
	if err := json.Unmarshal(data, &text); err == nil {
		parsed, err := strconv.ParseUint(text, 10, 32)
		if err != nil {
			return errors.Wrap(err, "parse 32-bit number")
		}
		*v = flexU32(parsed)
		return nil
	}
	var number uint32
	if err := json.Unmarshal(data, &number); err != nil {
		return errors.Wrap(err, "parse 32-bit number")
	}
	*v = flexU32(number)
	return nil
}

// signalingType extracts the "@type" of a raw JSON control message.
func signalingType(data []byte) (string, error) {
	var envelope struct {
		Type string `json:"@type"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return "", errors.Wrap(err, "decode envelope")
	}
	if envelope.Type == "" {
		return "", errors.New("signaling message missing @type")
	}
	return envelope.Type, nil
}
