package calls

import (
	"encoding/json"
	"strings"
	"testing"
)

func sequentialIDs(start uint32) func() uint32 {
	next := start
	return func() uint32 {
		next++
		return next
	}
}

func audioFrom(ssrc uint32, codecs ...string) mediaContent {
	content := mediaContent{Type: contentAudio, Ssrc: flexU32(ssrc)}
	for index, name := range codecs {
		content.PayloadTypes = append(content.PayloadTypes, sigPayloadType{
			ID: 111 + index, Name: name, Clockrate: 48000, Channels: 2,
			FeedbackTypes: []sigFeedback{{Type: "transport-cc"}},
			Parameters:    map[string]string{"minptime": "10"},
		})
	}
	content.RtpExtensions = []sigExtension{{ID: 2, URI: "http://www.webrtc.org/experiments/rtp-hdrext/abs-send-time"}}
	return content
}

func TestCallerOffersItsOwnChannelOnce(t *testing.T) {
	caller := newNegotiator(true, 4242, sequentialIDs(10))
	offer := caller.offer()
	if offer == nil || len(offer.Contents) != 1 {
		t.Fatalf("caller offer = %+v", offer)
	}
	if content := offer.Contents[0]; content.Type != contentAudio || uint32(content.Ssrc) != 4242 {
		t.Fatalf("the offer must list the caller's own audio channel, got %+v", content)
	}
	if again := caller.offer(); again != nil {
		t.Fatalf("an unanswered offer must not be repeated, got %+v", again)
	}
}

// The rule a Telegram client depends on: the answer names the SSRC that was
// offered. An answer with the answerer's own SSRC is not recognised, and the
// client never starts sending audio.
func TestAnswerRepeatsTheOfferedSSRC(t *testing.T) {
	callee := newNegotiator(false, 4242, sequentialIDs(10))
	answer := callee.handle(&negotiateChannelsMessage{
		Type: typeNegotiateChannels, ExchangeID: 99,
		Contents: []mediaContent{audioFrom(777, "opus", "PCMU")},
	})
	if answer == nil || uint32(answer.ExchangeID) != 99 || len(answer.Contents) != 1 {
		t.Fatalf("answer = %+v", answer)
	}
	content := answer.Contents[0]
	if uint32(content.Ssrc) != 777 {
		t.Fatalf("answer names SSRC %d, want the offered 777", content.Ssrc)
	}
	if len(content.PayloadTypes) != 1 || !strings.EqualFold(content.PayloadTypes[0].Name, "opus") {
		t.Fatalf("answer must accept Opus only, got %+v", content.PayloadTypes)
	}
	if got := callee.incomingAudioSSRCs(); len(got) != 1 || got[0] != 777 {
		t.Fatalf("incoming audio SSRCs = %v, want [777]", got)
	}

	// Telegram's parser needs these keys present even when they are empty.
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{`"exchangeId":"99"`, `"ssrc":"777"`, `"rtpExtensions":[]`, `"feedbackTypes":[]`, `"parameters":{`} {
		if !strings.Contains(string(encoded), fragment) {
			t.Fatalf("answer JSON lacks %s: %s", fragment, encoded)
		}
	}
}

func TestCalleeOffersOnlyAfterAnsweringTheCaller(t *testing.T) {
	callee := newNegotiator(false, 4242, sequentialIDs(10))
	// The callee has an offer due from the start, but the caller's comes
	// first on the wire; handling it must not lose the callee's own.
	if answer := callee.handle(&negotiateChannelsMessage{ExchangeID: 5, Contents: []mediaContent{audioFrom(777, "opus")}}); answer == nil {
		t.Fatal("the callee must answer the caller's offer")
	}
	offer := callee.offer()
	if offer == nil || uint32(offer.Contents[0].Ssrc) != 4242 {
		t.Fatalf("the callee must offer its own channel after answering, got %+v", offer)
	}
}

func TestOwnChannelIsAgreedOnlyByAnAnswerThatNamesIt(t *testing.T) {
	caller := newNegotiator(true, 4242, sequentialIDs(10))
	offer := caller.offer()

	wrong := newNegotiator(true, 4242, sequentialIDs(10))
	wrong.offer()
	wrong.handle(&negotiateChannelsMessage{ExchangeID: offer.ExchangeID, Contents: []mediaContent{audioFrom(555, "opus")}})
	if wrong.outgoingReady {
		t.Fatal("an answer for another SSRC must not agree our channel")
	}

	if reply := caller.handle(&negotiateChannelsMessage{ExchangeID: offer.ExchangeID, Contents: []mediaContent{audioFrom(4242, "opus")}}); reply != nil {
		t.Fatalf("an answer must not be answered, got %+v", reply)
	}
	if !caller.outgoingReady {
		t.Fatal("the answer that names our SSRC must agree our channel")
	}
	if got := caller.incomingAudioSSRCs(); len(got) != 0 {
		t.Fatalf("an answer must not be mistaken for the peer's channel, got %v", got)
	}
}

func TestCrossingOffersAreResolvedInFavourOfTheCaller(t *testing.T) {
	caller := newNegotiator(true, 1, sequentialIDs(100))
	callee := newNegotiator(false, 2, sequentialIDs(200))
	callerOffer, calleeOffer := caller.offer(), callee.offer()

	if reply := caller.handle(calleeOffer); reply != nil {
		t.Fatalf("the caller must ignore an offer that crossed its own, got %+v", reply)
	}
	answer := callee.handle(callerOffer)
	if answer == nil || uint32(answer.Contents[0].Ssrc) != 1 {
		t.Fatalf("the callee must give way and answer the caller, got %+v", answer)
	}
	caller.handle(answer)
	if !caller.outgoingReady {
		t.Fatal("the caller's channel was not agreed")
	}
	retry := callee.offer()
	if retry == nil || retry.ExchangeID == calleeOffer.ExchangeID {
		t.Fatalf("the callee must offer again under a new exchange ID, got %+v", retry)
	}
	callee.handle(caller.handle(retry))
	if !callee.outgoingReady {
		t.Fatal("the callee's channel was not agreed after the retry")
	}
}

func TestVideoIsAcceptedAsOfferedAndOwnSSRCIsRefused(t *testing.T) {
	callee := newNegotiator(false, 4242, sequentialIDs(10))
	video := mediaContent{
		Type: contentVideo, Ssrc: 900,
		SsrcGroups: []sigSsrcGroup{{Semantics: "FID", Ssrcs: []flexU32{900, 901}}},
		PayloadTypes: []sigPayloadType{
			{ID: 100, Name: "VP8", Clockrate: 90000, FeedbackTypes: []sigFeedback{{Type: "nack", Subtype: "pli"}}},
			{ID: 101, Name: "rtx", Clockrate: 90000, Parameters: map[string]string{"apt": "100"}},
		},
	}
	answer := callee.handle(&negotiateChannelsMessage{ExchangeID: 7, Contents: []mediaContent{
		audioFrom(777, "opus"), video, audioFrom(4242, "opus"), {Type: "data", Ssrc: 5},
	}})
	if len(answer.Contents) != 2 {
		t.Fatalf("answer must cover the audio and the video channel only, got %+v", answer.Contents)
	}
	accepted := answer.Contents[1]
	if accepted.Type != contentVideo || uint32(accepted.Ssrc) != 900 || len(accepted.PayloadTypes) != 2 || len(accepted.SsrcGroups) != 1 {
		t.Fatalf("video must be accepted as offered, got %+v", accepted)
	}
	if accepted.PayloadTypes[0].FeedbackTypes[0].Subtype != "pli" {
		t.Fatalf("video feedback was not kept: %+v", accepted.PayloadTypes[0])
	}
	if got := callee.incomingAudioSSRCs(); len(got) != 1 || got[0] != 777 {
		t.Fatalf("incoming audio SSRCs = %v, want [777]", got)
	}
}

// referencePeer is a minimal model of a Telegram client's side of the
// negotiation: it sends audio only once an answer named its own SSRC, and
// answers by repeating the offer.
type referencePeer struct {
	isCaller  bool
	ssrc      uint32
	nextID    uint32
	pending   uint32
	needOffer bool
	sending   bool
	receiving map[uint32]bool
}

func (p *referencePeer) offer() *negotiateChannelsMessage {
	if !p.needOffer || p.pending != 0 {
		return nil
	}
	p.needOffer = false
	p.nextID++
	p.pending = p.nextID
	return &negotiateChannelsMessage{Type: typeNegotiateChannels, ExchangeID: flexU32(p.pending), Contents: []mediaContent{audioFrom(p.ssrc, "opus")}}
}

func (p *referencePeer) handle(message *negotiateChannelsMessage) *negotiateChannelsMessage {
	if p.pending != 0 {
		if uint32(message.ExchangeID) == p.pending {
			p.pending = 0
			for _, content := range message.Contents {
				if uint32(content.Ssrc) == p.ssrc {
					p.sending = true
				}
			}
			return nil
		}
		if p.isCaller {
			return nil
		}
		p.pending = 0
	}
	p.receiving = make(map[uint32]bool)
	answer := &negotiateChannelsMessage{Type: typeNegotiateChannels, ExchangeID: message.ExchangeID}
	for _, content := range message.Contents {
		if uint32(content.Ssrc) == p.ssrc {
			continue
		}
		p.receiving[uint32(content.Ssrc)] = true
		answer.Contents = append(answer.Contents, content)
	}
	return answer
}

// roundTrip passes a message through JSON, as the signaling channel does.
func roundTrip(t *testing.T, message *negotiateChannelsMessage) *negotiateChannelsMessage {
	t.Helper()
	if message == nil {
		return nil
	}
	encoded, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	var decoded negotiateChannelsMessage
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	return &decoded
}

func TestNegotiationWithAReferencePeerOpensBothDirections(t *testing.T) {
	for _, weCall := range []bool{true, false} {
		ours := newNegotiator(weCall, 4242, sequentialIDs(10))
		peer := &referencePeer{isCaller: !weCall, ssrc: 777, nextID: 500, needOffer: true}

		// The caller offers when the call starts. The callee offers after
		// it handled a message, as the reference does.
		if weCall {
			if reply := roundTrip(t, peer.handle(roundTrip(t, ours.offer()))); reply != nil {
				ours.handle(reply)
			}
			if reply := roundTrip(t, ours.handle(roundTrip(t, peer.offer()))); reply != nil {
				peer.handle(reply)
			}
		} else {
			if reply := roundTrip(t, ours.handle(roundTrip(t, peer.offer()))); reply != nil {
				peer.handle(reply)
			}
			if reply := roundTrip(t, peer.handle(roundTrip(t, ours.offer()))); reply != nil {
				ours.handle(reply)
			}
		}

		if !peer.sending {
			t.Errorf("weCall=%v: the reference peer never got an answer for its channel, so it stays silent", weCall)
		}
		if !peer.receiving[4242] {
			t.Errorf("weCall=%v: the reference peer does not expect our audio", weCall)
		}
		if !ours.outgoingReady {
			t.Errorf("weCall=%v: our channel was not agreed", weCall)
		}
		if got := ours.incomingAudioSSRCs(); len(got) != 1 || got[0] != 777 {
			t.Errorf("weCall=%v: incoming audio SSRCs = %v, want [777]", weCall, got)
		}
	}
}

func TestSSRCsAreReadAsStringsOrNumbers(t *testing.T) {
	var message negotiateChannelsMessage
	raw := `{"@type":"NegotiateChannels","exchangeId":12,"contents":[{"type":"audio","ssrc":"3000000000","ssrcGroups":[{"semantics":"FID","ssrcs":[1,"2"]}]}]}`
	if err := json.Unmarshal([]byte(raw), &message); err != nil {
		t.Fatal(err)
	}
	if message.ExchangeID != 12 || message.Contents[0].Ssrc != 3000000000 {
		t.Fatalf("decoded %+v", message)
	}
	if groups := message.Contents[0].SsrcGroups; len(groups) != 1 || groups[0].Ssrcs[0] != 1 || groups[0].Ssrcs[1] != 2 {
		t.Fatalf("decoded groups %+v", groups)
	}
	if err := json.Unmarshal([]byte(`{"exchangeId":"x"}`), &message); err == nil {
		t.Fatal("a non-numeric exchange ID must be refused")
	}
}
