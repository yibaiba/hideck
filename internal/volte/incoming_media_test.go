package volte

import (
	"context"
	"errors"
	"testing"

	"github.com/iniwex5/quectel-qmi-go/pkg/qmi"
	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
)

func TestIncomingOfferAndRecordingDoNotAcquireSoundCard(t *testing.T) {
	host := newFakeModem()
	host.IMS, host.VoLTE = 1, 1
	host.USB[len(host.USB)-1] = "1"
	host.Audio = "hw:hideck_test_absent_card"
	controller := NewControllerWithBackup(host, t.TempDir())
	if err := controller.Enable(context.Background(), "wwan1"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { controller.Disable("wwan1") })
	controller.openPCM = func(context.Context, string, pcmFormat) (PCMPort, error) {
		t.Error("ringing or an external answer opened the sound card")
		return nil, errors.New("unexpected audio claim")
	}
	var incoming voicehost.IncomingCall
	controller.SubscribeIncomingCalls(func(call voicehost.IncomingCall) { incoming = call })
	info := &qmi.VoiceAllCallInfo{Calls: []qmi.VoiceCallInfo{{
		ID: 1, State: qmiCallIncoming, Direction: qmiDirMT,
	}}}
	host.fireVoice(info)
	if incoming.CallID == "" {
		t.Fatal("incoming call was not published")
	}
	if _, err := rtpPortFromSDP(incoming.OfferSDP); err != nil {
		t.Fatalf("ringing did not preserve SDP negotiation: %v", err)
	}
	if err := controller.StartCallCapture("wwan1", incoming.CallID, ""); err != nil {
		t.Fatal(err)
	}
	if controller.alsaUnavailable("wwan1") {
		t.Fatal("ringing/capture attempted to open an unclaimed sound card")
	}
	info.Calls[0].State = qmiCallConversation
	host.fireVoice(info)
	if controller.alsaUnavailable("wwan1") {
		t.Fatal("external answer attempted to open an unclaimed sound card")
	}
}
