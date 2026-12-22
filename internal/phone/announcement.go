package phone

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/yibaiba/hideck/pkg/logger"
)

// announcementOwner owns the headless media of calls placed without a browser.
const announcementOwner = "hideck-announcement"

const (
	// AnnouncementMaxDuration caps the prompt audio played on an announcement call.
	AnnouncementMaxDuration = 2 * time.Minute
	// MaxAnnouncementListenAfter caps how long the call stays up after the prompt.
	MaxAnnouncementListenAfter = time.Minute

	defaultAnnouncementListenAfter = 5 * time.Second
	defaultAnnouncementRingTimeout = time.Minute
)

// AnnouncementRequest dials Callee without a browser, plays the decoded audio at
// AudioPath once the callee answers, keeps recording for ListenAfter, then hangs up.
type AnnouncementRequest struct {
	DeviceID    string
	Callee      string
	AudioPath   string
	ListenAfter time.Duration
	RingTimeout time.Duration
}

type announcementPlayback struct {
	pcm         []int16
	sampleRate  int
	listenAfter time.Duration
}

func (p *announcementPlayback) duration() time.Duration {
	return time.Duration(len(p.pcm)) * time.Second / time.Duration(p.sampleRate)
}

func (s *Service) StartAnnouncementCall(request AnnouncementRequest) (CallView, error) {
	request.DeviceID, request.Callee = strings.TrimSpace(request.DeviceID), strings.TrimSpace(request.Callee)
	if request.DeviceID == "" || !calleePattern.MatchString(request.Callee) {
		return CallView{}, errors.New("phone: device and a valid callee are required")
	}
	if request.ListenAfter < 0 || request.ListenAfter > MaxAnnouncementListenAfter {
		return CallView{}, errors.New("phone: announcement listen window must be between 0 and 60 seconds")
	}
	if request.ListenAfter == 0 {
		request.ListenAfter = defaultAnnouncementListenAfter
	}
	if request.RingTimeout <= 0 {
		request.RingTimeout = defaultAnnouncementRingTimeout
	}
	pcm, sampleRate, err := s.decodePromptAudio(strings.TrimSpace(request.AudioPath))
	if err != nil {
		return CallView{}, err
	}
	media, err := s.media.CreateHeadless(announcementOwner)
	if err != nil {
		return CallView{}, err
	}
	_, reservation, err := s.reserveOwnedMedia(announcementOwner, media.ID)
	if err != nil {
		s.media.Remove(media.ID)
		return CallView{}, err
	}
	view, err := s.beginOutboundCall(StartCallRequest{
		Owner: announcementOwner, DeviceID: request.DeviceID, Callee: request.Callee,
		announcement: &announcementPlayback{pcm: pcm, sampleRate: sampleRate, listenAfter: request.ListenAfter},
	}, media, reservation)
	if view.CallID == "" {
		s.media.Remove(media.ID)
		return view, err
	}
	s.armAnnouncementRingTimeout(view.CallID, request.RingTimeout)
	return view, err
}

func (s *Service) armAnnouncementRingTimeout(callID string, timeout time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	call := s.calls[callID]
	// An early answer has already armed the post-prompt hangup.
	if call == nil || call.announcement == nil || call.terminal || call.view.AnsweredAt != nil || call.announcementTimer != nil {
		return
	}
	s.scheduleAnnouncementEndLocked(call, timeout, "ring timeout")
}

// startAnnouncement plays the prompt on an answered announcement call and
// schedules the hangup after the prompt and listen window.
func (s *Service) startAnnouncement(call *activeCall, media *MediaSession) {
	s.mu.Lock()
	playback := call.announcement
	if playback == nil || call.terminal {
		s.mu.Unlock()
		return
	}
	callID := call.view.CallID
	if call.announcementTimer != nil {
		call.announcementTimer.Stop()
	}
	s.scheduleAnnouncementEndLocked(call, playback.duration()+playback.listenAfter, "announcement finished")
	s.mu.Unlock()
	media.StartPrompt(playback.pcm, playback.sampleRate, func(err error) {
		logger.Error("failed to play announcement", "call_id", callID, "err", err)
		s.failMediaAttachment(callID, err)
	})
	logger.Info("announcement call answered; playing prompt", "call_id", callID, "prompt", playback.duration())
}

// Timer.Stop cannot recall a callback that is already waiting for s.mu.
func (s *Service) scheduleAnnouncementEndLocked(call *activeCall, delay time.Duration, reason string) {
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		s.mu.Lock()
		callID, deviceID := call.view.CallID, call.view.DeviceID
		if s.calls[callID] != call || call.terminal || call.announcementTimer != timer {
			s.mu.Unlock()
			return
		}
		call.announcementTimer = nil
		s.mu.Unlock()
		s.endAnnouncementCall(deviceID, callID, reason)
	})
	call.announcementTimer = timer
}

func (s *Service) endAnnouncementCall(deviceID, callID, reason string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := s.hangupAndFinish(ctx, deviceID, callID); err != nil {
		logger.Error("failed to end announcement call", "device_id", deviceID, "call_id", callID, "reason", reason, "err", err)
		return
	}
	logger.Info("announcement call ended", "call_id", callID, "reason", reason)
}

// ConvertAnnouncementAudio converts uploaded audio to the mono PCM16 WAV the
// prompt player accepts, truncated to AnnouncementMaxDuration.
func (s *Service) ConvertAnnouncementAudio(sourcePath, targetPath string) error {
	return s.convertPromptAudio(sourcePath, targetPath, AnnouncementMaxDuration)
}
