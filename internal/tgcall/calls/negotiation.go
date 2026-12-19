package calls

import "strings"

const (
	opusPayloadType = 111
	opusClockRate   = 48000
	opusChannels    = 2
)

// negotiator runs the channel negotiation of one call, the way Telegram
// clients do.
//
// Each side negotiates the channels it sends on. An offer lists the offerer's
// own channels with their SSRCs; the answer carries the same exchange ID and
// repeats every offered channel, with the offered SSRC and the codecs the
// answerer accepts. A Telegram client starts sending on a channel only after
// it got such an answer for it, so an answer that names any other SSRC leaves
// the call silent in that direction.
//
// The caller offers when the call starts. The callee offers after it answered
// the caller. If two offers cross, the caller's wins: the caller ignores the
// callee's offer, the callee drops its own, answers, and offers again.
type negotiator struct {
	isCaller      bool
	audioSSRC     uint32
	newExchangeID func() uint32

	needOffer     bool
	pending       uint32 // exchange ID of our unanswered offer, 0 if none
	outgoingReady bool
	incoming      []mediaContent
}

func newNegotiator(isCaller bool, audioSSRC uint32, newExchangeID func() uint32) *negotiator {
	return &negotiator{isCaller: isCaller, audioSSRC: audioSSRC, newExchangeID: newExchangeID, needOffer: true}
}

// offer returns the offer to send now, or nil when none is due: the callee
// has not answered the caller yet, an offer is still unanswered, or our
// channel is already agreed.
func (n *negotiator) offer() *negotiateChannelsMessage {
	if !n.needOffer || n.pending != 0 {
		return nil
	}
	n.needOffer = false
	n.pending = n.newExchangeID()
	return &negotiateChannelsMessage{
		Type:       typeNegotiateChannels,
		ExchangeID: flexU32(n.pending),
		Contents:   []mediaContent{audioOffer(n.audioSSRC)},
	}
}

// handle takes a message from the peer and returns the answer to send, if
// the message was an offer we accept.
func (n *negotiator) handle(message *negotiateChannelsMessage) *negotiateChannelsMessage {
	exchangeID := uint32(message.ExchangeID)
	if n.pending != 0 {
		if exchangeID == n.pending {
			n.applyAnswer(message)
			return nil
		}
		if n.isCaller {
			return nil
		}
		n.pending, n.needOffer = 0, true
	}
	return n.answer(message)
}

func (n *negotiator) applyAnswer(answer *negotiateChannelsMessage) {
	n.pending = 0
	n.outgoingReady = false
	for _, content := range answer.Contents {
		if uint32(content.Ssrc) == n.audioSSRC {
			n.outgoingReady = true
			return
		}
	}
	// The peer answered without our channel. Do not offer in a loop: nothing
	// about the offer would change.
}

func (n *negotiator) answer(offer *negotiateChannelsMessage) *negotiateChannelsMessage {
	contents := make([]mediaContent, 0, len(offer.Contents))
	for _, offered := range offer.Contents {
		// A channel without an SSRC cannot be received, and one that claims
		// ours is not the peer's to offer.
		if offered.Ssrc == 0 || uint32(offered.Ssrc) == n.audioSSRC {
			continue
		}
		if offered.Type != contentAudio && offered.Type != contentVideo {
			continue
		}
		contents = append(contents, acceptContent(offered))
	}
	// Every offer lists all of the peer's channels, so the latest replaces
	// what was known before.
	n.incoming = contents
	return &negotiateChannelsMessage{
		Type:       typeNegotiateChannels,
		ExchangeID: offer.ExchangeID,
		Contents:   contents,
	}
}

// incomingAudioSSRCs lists the SSRCs the peer sends audio on.
func (n *negotiator) incomingAudioSSRCs() []uint32 {
	ssrcs := make([]uint32, 0, len(n.incoming))
	for _, content := range n.incoming {
		if content.Type == contentAudio && len(content.PayloadTypes) > 0 {
			ssrcs = append(ssrcs, uint32(content.Ssrc))
		}
	}
	return ssrcs
}

// audioOffer describes our audio channel. It asks for no RTP header
// extensions and no transport-wide congestion control: one narrow-band voice
// stream has nothing to adapt, and receiver reports are enough.
func audioOffer(ssrc uint32) mediaContent {
	return mediaContent{
		Type: contentAudio,
		Ssrc: flexU32(ssrc),
		PayloadTypes: []sigPayloadType{{
			ID: opusPayloadType, Name: "opus", Clockrate: opusClockRate, Channels: opusChannels,
			FeedbackTypes: []sigFeedback{},
			Parameters:    map[string]string{"minptime": "10", "useinbandfec": "1"},
		}},
		RtpExtensions: []sigExtension{},
	}
}

// acceptContent builds the answer for one offered channel: the same SSRCs,
// the codecs we take, and no header extensions.
//
// Audio is accepted as Opus only. Video is accepted as offered, because a
// client that turns its camera on expects a usable answer; the packets are
// received and dropped.
func acceptContent(offered mediaContent) mediaContent {
	accepted := mediaContent{
		Type: offered.Type, Ssrc: offered.Ssrc,
		SsrcGroups:    offered.SsrcGroups,
		PayloadTypes:  make([]sigPayloadType, 0, len(offered.PayloadTypes)),
		RtpExtensions: []sigExtension{},
	}
	for _, payload := range offered.PayloadTypes {
		if offered.Type == contentAudio && !strings.EqualFold(payload.Name, "opus") {
			continue
		}
		accepted.PayloadTypes = append(accepted.PayloadTypes, normalizedPayload(payload, offered.Type == contentAudio))
	}
	return accepted
}

// normalizedPayload fills the fields a Telegram client requires to be present
// and, for audio, drops the congestion-control feedback we do not send.
func normalizedPayload(payload sigPayloadType, dropFeedback bool) sigPayloadType {
	feedback := make([]sigFeedback, 0, len(payload.FeedbackTypes))
	if !dropFeedback {
		feedback = append(feedback, payload.FeedbackTypes...)
	}
	parameters := make(map[string]string, len(payload.Parameters))
	for key, value := range payload.Parameters {
		parameters[key] = value
	}
	payload.FeedbackTypes, payload.Parameters = feedback, parameters
	return payload
}
