package volte

import (
	"context"
	"fmt"
	"net"
	"strings"

	"github.com/yibaiba/hideck/pkg/logger"
)

func (c *Controller) UpdateCallMedia(deviceID, callID, sdp string) error {
	return c.updateCallMedia(mediaUpdate{ctx: context.Background(), deviceID: deviceID, callID: callID, sdp: sdp})
}

type mediaUpdate struct {
	ctx                   context.Context
	deviceID, callID, sdp string
}

func (c *Controller) updateCallMedia(request mediaUpdate) error {
	deviceID, callID, sdp := request.deviceID, request.callID, request.sdp
	deviceID = strings.TrimSpace(deviceID)
	if c == nil || deviceID == "" {
		return fmt.Errorf("volte: controller or device is unavailable")
	}
	media, err := c.callMediaForUpdate(deviceID, callID)
	if err != nil {
		return err
	}
	port, err := rtpPortFromSDP(sdp)
	if err != nil {
		return err
	}
	if err := media.activate(request.ctx, sdp); err != nil {
		return fmt.Errorf("volte: activate call %s media: %w", callID, err)
	}
	// Never wait for media I/O with the device lock held: teardown needs that
	// lock to close PCM and unblock playback. The bridge reference stays valid;
	// swapRemote rejects it if teardown closes it before the update.
	remote := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}
	previous, err := media.bridge.swapRemote(remote)
	if err != nil {
		return fmt.Errorf("volte: update call %s media: %w", callID, err)
	}
	oldPort := 0
	if address, ok := previous.(*net.UDPAddr); ok {
		oldPort = address.Port
	}
	logger.Info("VoLTE 媒体端点已重绑定", "device", deviceID, "call_id", callID,
		"old_local_port", oldPort, "new_local_port", port)
	return nil
}

func (c *Controller) callMediaForUpdate(deviceID, callID string) (*callMedia, error) {
	var current *callMedia
	err := c.withDevice(deviceID, func() error {
		call, ok := c.lookup(deviceID, callID)
		if !ok || call.State == "completed" {
			return fmt.Errorf("volte: active call %s not found on device %s", callID, deviceID)
		}
		media := c.media.get(callID)
		if media == nil || media.bridge == nil {
			return fmt.Errorf("volte: call %s media bridge is unavailable", callID)
		}
		current = media
		return nil
	})
	return current, err
}
