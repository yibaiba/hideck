package volte

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/yibaiba/hideck/internal/phone"
	"github.com/yibaiba/hideck/pkg/logger"
)

// alsaOpenBudget 覆盖"端点激活（最坏 2×1.2s）+ 打开正式流"。这个预算一旦
// 超时，callPCM 会把 alsaUnavailable 永久置位，后续所有通话都无音频，
// 所以必须留足余量。
const alsaOpenBudget = 3 * time.Second

func openCallSoundCard(ctx context.Context, device string, format pcmFormat) (PCMPort, error) {
	return openPCMBounded(ctx, func() (PCMPort, error) { return openALSAPCM(device, format) }, alsaOpenBudget)
}

func openPCMBounded(ctx context.Context, open func() (PCMPort, error), budget time.Duration) (PCMPort, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if budget <= 0 {
		budget = alsaOpenBudget
	}
	type result struct {
		pcm PCMPort
		err error
	}
	ch := make(chan result)
	done := make(chan struct{})
	defer close(done)
	go func() {
		pcm, err := open()
		select {
		case ch <- result{pcm: pcm, err: err}:
		case <-done:
			if pcm != nil {
				if err := pcm.Close(); err != nil {
					logger.Warn("关闭已取消的 VoLTE 声卡失败", "err", err)
				}
			}
		}
	}()
	timer := time.NewTimer(budget)
	defer timer.Stop()
	select {
	case r := <-ch:
		return r.pcm, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, fmt.Errorf("volte: open sound card timed out after %s", budget)
	}
}

type pcmOpenRequest struct {
	format           pcmFormat
	ctx              context.Context
	deviceID, callID string
}

func (c *Controller) acquireCallPCM(request pcmOpenRequest) (PCMPort, error) {
	if c == nil || c.host == nil || c.openPCM == nil {
		return nil, errors.New("volte: sound card opener is unavailable")
	}
	var device string
	err := c.withDevice(request.deviceID, func() error {
		if err := request.ctx.Err(); err != nil {
			return err
		}
		call, exists := c.lookup(request.deviceID, request.callID)
		if !exists || call.State == "completed" {
			return errors.New("volte: call retired before sound card setup")
		}
		if c.usbAudioUnusable(request.deviceID) || c.alsaUnavailable(request.deviceID) {
			return ErrAudioUnsupported
		}
		c.armVoicePCM(request.deviceID)
		device = strings.TrimSpace(c.host.AudioDevice(request.deviceID))
		if device == "" {
			return errors.New("volte: modem sound card is unavailable")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	pcm, err := c.openPCM(request.ctx, device, request.format)
	if err != nil {
		return nil, fmt.Errorf("volte: open sound card %s: %w", device, err)
	}
	return pcm, nil
}

func (c *Controller) callPCM(ctx context.Context, deviceID string) PCMPort {
	if c == nil || c.host == nil {
		return nullPCM{}
	}
	if c.usbAudioUnusable(deviceID) {
		c.markALSAUnavailable(deviceID)
		logger.Info("VoLTE 跳过不支持的模组声卡，继续无音频通话", "device", deviceID)
		return nullPCM{}
	}
	c.ensureVoicePCM(deviceID)
	if c.alsaUnavailable(deviceID) {
		return nullPCM{}
	}
	dev := strings.TrimSpace(c.host.AudioDevice(deviceID))
	if dev == "" {
		c.markALSAUnavailable(deviceID)
		logger.Info("VoLTE 无模组声卡，本次通话无音频", "device", deviceID)
		return nullPCM{}
	}
	var format pcmFormat
	if phone.NativeWidebandRequested(ctx) {
		format = c.usbFormat(dev)
	}
	pcm, err := c.openPCM(ctx, dev, format)
	if err != nil {
		c.markALSAUnavailable(deviceID)
		logger.Warn("VoLTE 打开模组声卡失败，本次通话无音频，后续不再打开",
			"device", deviceID, "alsa", dev, "err", err)
		return nullPCM{}
	}
	return pcm
}

func (c *Controller) alsaUnavailable(deviceID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.sess[strings.TrimSpace(deviceID)]
	return s != nil && s.alsaUnavailable
}

func (c *Controller) markALSAUnavailable(deviceID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.ensureLocked(deviceID)
	s.alsaUnavailable = true
}
