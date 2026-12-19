package tgcall

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/yibaiba/hideck/internal/tgcall/calls"
	"github.com/yibaiba/hideck/pkg/logger"
)

// accountCall is one Telegram call placed from the account: the call itself,
// and the Opus audio in both directions.
type accountCall struct {
	call    *calls.Call
	encoder *voiceEncoder

	ctx      context.Context
	cancel   context.CancelFunc
	answered chan struct{}
	done     chan struct{}

	mu      sync.Mutex
	outcome Outcome
	err     error

	conn         atomic.Pointer[calls.Conn]
	audioHandler atomic.Pointer[func([]int16)]
	sequence     uint16
	timestamp    uint32
	afterPause   bool
	sendErrors   atomic.Uint64
}

func newAccountCall(call *calls.Call) (*accountCall, error) {
	encoder, err := newVoiceEncoder()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &accountCall{
		call: call, encoder: encoder, ctx: ctx, cancel: cancel,
		answered: make(chan struct{}), done: make(chan struct{}),
		// The first packet starts a talk spurt, like every one after a pause.
		afterPause: true,
	}, nil
}

func (c *accountCall) Answered() <-chan struct{} { return c.answered }
func (c *accountCall) Done() <-chan struct{}     { return c.done }

func (c *accountCall) Result() (Outcome, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.outcome, c.err
}

func (c *accountCall) finished() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func (c *accountCall) OnAudio(handler func(pcm []int16)) {
	if handler == nil {
		c.audioHandler.Store(nil)
		return
	}
	c.audioHandler.Store(&handler)
}

// settle records how the call ended. The first verdict stands.
func (c *accountCall) settle(outcome Outcome, err error) {
	c.mu.Lock()
	if c.outcome == OutcomeNone {
		c.outcome, c.err = outcome, err
	}
	c.mu.Unlock()
}

// Hangup ends the call from our side.
func (c *accountCall) Hangup() {
	c.settle(OutcomeLocalHangup, nil)
	c.cancel()
}

// fail ends the call because something broke underneath it.
func (c *accountCall) fail(err error) {
	c.settle(OutcomeFailed, err)
	c.cancel()
}

// run follows the call from ringing to its end.
func (c *accountCall) run() {
	defer close(c.done)
	defer c.release()

	conn, err := c.call.Wait(c.ctx)
	if err != nil {
		c.settleWaitError(err)
		return
	}
	conn.OnAudioTrack(func(track *webrtc.TrackRemote) { go c.receive(track) })
	connected := make(chan struct{})
	conn.OnConnected(func() { close(connected) })

	timeout := time.NewTimer(mediaConnectTimeout)
	defer timeout.Stop()
	select {
	case <-connected:
	case <-c.call.Ended():
		c.settleEnded()
		return
	case <-conn.Done():
		c.settle(OutcomeFailed, errors.New("通话的媒体连接建立失败"))
		return
	case <-timeout.C:
		c.settle(OutcomeFailed, errors.New("对方已接听，但媒体连接在限定时间内没有建立：双方网络之间可能无法直连"))
		return
	case <-c.ctx.Done():
		return
	}
	c.conn.Store(conn)
	close(c.answered)

	select {
	case <-c.call.Ended():
		c.settleEnded()
	case <-conn.Done():
		c.settle(OutcomeFailed, errors.New("通话的媒体连接中断"))
	case <-c.ctx.Done():
	}
}

// release ends the Telegram call if it is still up, with the reason that
// matches how we got here.
func (c *accountCall) release() {
	c.cancel()
	c.conn.Store(nil)
	outcome, _ := c.Result()
	reason := calls.EndHangup
	switch {
	case outcome == OutcomeFailed:
		reason = calls.EndDisconnect
	case !c.wasAnswered():
		// Ending a call that still rings shows as a missed call.
		reason = calls.EndMissed
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.call.Discard(ctx, reason); err != nil {
		logger.Debug("结束 Telegram 通话时出错", "err", err)
	}
	if errors := c.sendErrors.Load(); errors > 0 {
		logger.Warn("Telegram 通话有音频帧未能发送", "frames", errors)
	}
}

func (c *accountCall) wasAnswered() bool {
	select {
	case <-c.answered:
		return true
	default:
		return false
	}
}

func (c *accountCall) settleWaitError(err error) {
	var ended *calls.EndedError
	switch {
	case errors.As(err, &ended):
		c.settleEnded()
	case c.ctx.Err() != nil:
		c.settle(OutcomeLocalHangup, nil)
	default:
		c.settle(OutcomeFailed, errors.New(describeError(err)))
	}
}

// settleEnded reads why Telegram says the call ended.
func (c *accountCall) settleEnded() {
	reason, remote := c.call.EndReason()
	if !remote {
		c.settle(OutcomeLocalHangup, nil)
		return
	}
	switch reason {
	case calls.EndMissed:
		c.settle(OutcomeMissed, nil)
	case calls.EndDisconnect:
		c.settle(OutcomeFailed, errors.New("Telegram 通话连接中断"))
	case calls.EndBusy:
		c.settle(OutcomeDeclined, nil)
	default:
		// A hangup before the call was picked up is the contact declining.
		if c.wasAnswered() {
			c.settle(OutcomeRemoteHangup, nil)
		} else {
			c.settle(OutcomeDeclined, nil)
		}
	}
}

// Send plays one frame to the contact. It is called from one goroutine, the
// 20 ms clock of the cellular side, and that clock also drives the RTP time:
// a nil frame moves the time on without a packet, as a pause in speech.
func (c *accountCall) Send(pcm []int16) {
	c.timestamp += opusTimestampStep
	conn := c.conn.Load()
	if conn == nil || pcm == nil {
		c.afterPause = true
		return
	}
	payload, err := c.encoder.Encode(pcm)
	if err != nil {
		c.sendErrors.Add(1)
		return
	}
	c.sequence++
	packet := &rtp.Packet{Header: rtp.Header{
		Version: 2, PayloadType: 111, SequenceNumber: c.sequence, Timestamp: c.timestamp,
		Marker: c.afterPause,
	}, Payload: payload}
	c.afterPause = false
	if err := conn.AudioTrack().WriteRTP(packet); err != nil {
		c.sendErrors.Add(1)
	}
}

// receive decodes the contact's voice and hands it on frame by frame.
func (c *accountCall) receive(track *webrtc.TrackRemote) {
	decoder, err := newVoiceDecoder()
	if err != nil {
		logger.Error("创建 Opus 解码器失败", "err", err)
		return
	}
	for {
		packet, _, err := track.ReadRTP()
		if err != nil {
			if decoder.rejected > 0 || decoder.lost > 0 {
				logger.Debug("Telegram 通话下行音频统计", "lost", decoder.lost, "rejected", decoder.rejected)
			}
			return
		}
		frames := decoder.Accept(packet.SequenceNumber, packet.Payload)
		handler := c.audioHandler.Load()
		if handler == nil {
			continue
		}
		for _, frame := range frames {
			(*handler)(frame)
		}
	}
}
