package phone

import (
	"testing"
	"time"
)

func TestAnnouncementFinalizesSilentGatewayHangup(t *testing.T) {
	gateway := newFakeVoiceGateway()
	gateway.silentHangup = true
	service := newAnnouncementTestService(t, gateway)
	view, err := service.StartAnnouncementCall(AnnouncementRequest{
		DeviceID: "dev-1", Callee: "888", AudioPath: "notice.wav", RingTimeout: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-gateway.hangupCalls:
	case <-time.After(time.Second):
		t.Fatal("announcement did not attempt to hang up")
	}
	// A successful native hangup may produce no gateway event. Service.Hangup
	// already finalizes this case, so the announcement path must do so too.
	deadline := time.After(time.Second)
	for {
		service.mu.RLock()
		deviceCall := service.deviceCalls["dev-1"]
		service.mu.RUnlock()
		if deviceCall == "" && service.media.Get(view.MediaID) == nil {
			return
		}
		select {
		case <-deadline:
			t.Fatalf("hangup succeeded but deviceCall=%s mediaAlive=%v", deviceCall, service.media.Get(view.MediaID) != nil)
		case <-time.After(time.Millisecond):
		}
	}
}
