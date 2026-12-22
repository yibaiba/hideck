package volte

import (
	"context"
	"errors"
	"fmt"

	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
)

func (c *Controller) AnswerIncomingCall(ctx context.Context, request voicehost.AnswerRequest) (voicehost.AnswerResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return voicehost.AnswerResult{}, err
	}
	media, err := c.prepareIncomingAnswer(request)
	if err != nil {
		return voicehost.AnswerResult{}, err
	}
	if request.SDP != "" {
		if err := c.updateCallMedia(mediaUpdate{ctx: ctx, deviceID: request.DeviceID, callID: request.CallID, sdp: request.SDP}); err != nil {
			return voicehost.AnswerResult{}, err
		}
	}
	err = c.withDevice(request.DeviceID, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		call, exists := c.lookup(request.DeviceID, request.CallID)
		if !exists || call.State == "completed" || (media != nil && c.media.get(call.ID) != media) {
			return errors.New("volte: incoming call changed while preparing media")
		}
		// Re-arm the USB voice route before changing the QMI call state.
		if request.SDP == "" || media.deferred == nil {
			c.armVoicePCM(request.DeviceID)
		}
		return c.host.VOICEAnswer(ctx, request.DeviceID, call.QMI)
	})
	if err != nil {
		if owned := c.media.takeIf(request.CallID, media); owned != nil {
			err = errors.Join(err, owned.Close())
		}
		return voicehost.AnswerResult{}, err
	}
	answer := voicehost.AnswerResult{CallID: request.CallID, State: "connected"}
	if media != nil {
		answer.OfferSDP = media.currentSDP()
	}
	return answer, nil
}

// Reserve only SDP/RTP under the device lock. PCM activation and rebind happen
// outside it so retirement can close a blocked endpoint and cancel its opener.
func (c *Controller) prepareIncomingAnswer(request voicehost.AnswerRequest) (*callMedia, error) {
	if c == nil || c.host == nil {
		return nil, errors.New("volte: controller is unavailable")
	}
	var media *callMedia
	err := c.withDevice(request.DeviceID, func() error {
		call, exists := c.lookup(request.DeviceID, request.CallID)
		if !exists || call.State == "completed" {
			return fmt.Errorf("volte: active call %s not found", request.CallID)
		}
		media = c.media.get(call.ID)
		if media != nil || request.SDP == "" {
			return nil
		}
		var err error
		media, err = c.media.ensure(call.ID, func() (*callMedia, error) {
			current, exists := c.lookup(request.DeviceID, call.ID)
			if !exists || current.State == "completed" {
				return nil, errors.New("volte: incoming call ended before media creation")
			}
			return c.startIncomingMedia(request.DeviceID, call.ID)
		})
		return err
	})
	return media, err
}
