package tgcall

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/yibaiba/hideck/internal/phone"
	"github.com/yibaiba/hideck/internal/simcall"
	"github.com/yibaiba/hideck/pkg/logger"
)

// Phone is the part of the phone service the forwarder uses.
type Phone interface {
	Subscribe(afterID uint64) ([]phone.Event, <-chan phone.Event, func())
	CallSnapshot(callID string) (phone.CallView, bool)
	AnswerHeadless(ctx context.Context, callID, owner string) (*phone.HeadlessAudio, error)
	DialHeadless(ctx context.Context, deviceID, callee, owner string) (*phone.HeadlessAudio, error)
	RejectUnanswered(callID string) error
	Hangup(ctx context.Context, owner, callID, lease string) error
	DTMF(owner, callID, lease, digit string) error
}

// Forward states, as the settings page shows them.
const (
	// ForwardRinging: Telegram rings. An incoming cellular call still rings
	// too; an outbound one is not dialed yet.
	ForwardRinging = "ringing"
	// ForwardDialing: outbound only. Telegram was picked up and the number is
	// being called.
	ForwardDialing   = "dialing"
	ForwardConnected = "connected" // both sides talk
)

// Directions of a call through Telegram.
const (
	DirectionInbound  = "inbound"  // a cellular call forwarded to Telegram
	DirectionOutbound = "outbound" // a number dialed from the Telegram chat
)

// ForwardStatus describes the call going through Telegram. CallID is empty
// while an outbound call waits to be confirmed: nothing is dialed yet.
type ForwardStatus struct {
	CallID    string    `json:"call_id"`
	DeviceID  string    `json:"device_id"`
	Direction string    `json:"direction"`
	Peer      string    `json:"peer"`
	State     string    `json:"state"`
	StartedAt time.Time `json:"started_at"`
}

// ForwardResult describes how the last call through Telegram ended.
type ForwardResult struct {
	CallID    string    `json:"call_id"`
	DeviceID  string    `json:"device_id"`
	Direction string    `json:"direction"`
	Peer      string    `json:"peer"`
	Outcome   string    `json:"outcome"`
	Detail    string    `json:"detail,omitempty"`
	EndedAt   time.Time `json:"ended_at"`
}

// Outcomes of a call through Telegram, for ForwardResult. On an outbound call
// "declined", "no_answer" and "telegram_failed" all mean it was not dialed.
const (
	ResultCompleted       = "completed"        // answered on Telegram and talked
	ResultDeclined        = "declined"         // declined on Telegram: cellular call rejected, or not dialed
	ResultNoAnswer        = "no_answer"        // Telegram was not answered
	ResultCallerGaveUp    = "caller_gave_up"   // the caller hung up while Telegram rang
	ResultAnsweredOnWeb   = "answered_on_web"  // the web page answered first
	ResultTelegramFailed  = "telegram_failed"  // the Telegram call could not be made
	ResultAnswerFailed    = "answer_failed"    // the cellular call could not be answered
	ResultDialFailed      = "dial_failed"      // outbound: the number could not be dialed
	ResultNotConnected    = "not_connected"    // outbound: dialed, but over before the far end answered
	ResultForwarderClosed = "forwarder_closed" // the forwarder was stopped
)

// BridgeOptions wires a Bridge.
type BridgeOptions struct {
	Phone    Phone
	Telegram Telegram
	// Config returns the current configuration; it is read for every call.
	Config func() Config
	// DeviceLabel names a device in the chat messages. Optional.
	DeviceLabel func(deviceID string) string
	// PrepareDial gets a device ready for an outbound call and says why it
	// cannot dial, before the contact is rung to confirm the call. Optional.
	PrepareDial func(ctx context.Context, deviceID string) error
}

// Bridge forwards ringing cellular calls to the Telegram contact and dials
// the numbers they ask for, one call at a time.
type Bridge struct {
	phone       Phone
	telegram    Telegram
	config      func() Config
	deviceLabel func(string) string
	prepareDial func(context.Context, string) error
	// ringTimeout overrides the configured Telegram ring time. Tests only.
	ringTimeout time.Duration

	ctx     context.Context
	cancel  context.CancelFunc
	stopped chan struct{}
	notices chan string

	mu      sync.Mutex
	current *forward
	last    *ForwardResult
}

// forward is one cellular call on its way through Telegram.
type forward struct {
	// callID is empty on an outbound call until it is dialed. It is guarded
	// by the bridge's mutex.
	callID    string
	deviceID  string
	peer      string
	outbound  bool
	startedAt time.Time

	cellEnded    chan struct{} // the cellular call is over
	cellAnswered chan struct{} // outbound: the far end picked up
	elsewhere    chan struct{} // someone else answered the cellular call
	hangup       chan struct{} // the contact asked to end it by chat
	keys         chan string
	finished     chan struct{}

	endOnce       sync.Once
	answeredOnce  sync.Once
	elsewhereOnce sync.Once
	hangupOnce    sync.Once

	mu        sync.Mutex
	state     string
	call      Call
	audio     *phone.HeadlessAudio
	answering bool
	hinted    bool
	talking   time.Time
	ended     phone.CallView // how the cellular call ended, once cellEnded is closed
}

// NewBridge starts a forwarder. Stop it with Close.
func NewBridge(options BridgeOptions) (*Bridge, error) {
	if options.Phone == nil || options.Telegram == nil || options.Config == nil {
		return nil, errors.New("tgcall: bridge needs a phone service, a Telegram account and a configuration")
	}
	ctx, cancel := context.WithCancel(context.Background())
	bridge := &Bridge{
		phone: options.Phone, telegram: options.Telegram, config: options.Config, deviceLabel: options.DeviceLabel,
		prepareDial: options.PrepareDial,
		ctx:         ctx, cancel: cancel, stopped: make(chan struct{}), notices: make(chan string, 32),
	}
	options.Telegram.SetTextHandler(bridge.handleText)
	// Subscribe before returning, so a call that rings right away is seen.
	backlog, events, unsubscribe := bridge.phone.Subscribe(0)
	go bridge.sendNotices()
	go bridge.watch(lastEventID(backlog), events, unsubscribe)
	return bridge, nil
}

// Close stops the bridge. A call in progress is ended on both sides.
func (b *Bridge) Close() {
	b.cancel()
	<-b.stopped
	b.mu.Lock()
	current := b.current
	b.mu.Unlock()
	if current != nil {
		<-current.finished
	}
	b.telegram.SetTextHandler(nil)
}

// Status reports the call being forwarded and how the last one ended.
func (b *Bridge) Status() (active *ForwardStatus, last *ForwardResult) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.current != nil {
		b.current.mu.Lock()
		active = &ForwardStatus{
			CallID: b.current.callID, DeviceID: b.current.deviceID, Direction: b.current.direction(),
			Peer: b.current.peer, State: b.current.state, StartedAt: b.current.startedAt,
		}
		b.current.mu.Unlock()
	}
	if b.last != nil {
		result := *b.last
		last = &result
	}
	return active, last
}

func lastEventID(events []phone.Event) uint64 {
	if len(events) == 0 {
		return 0
	}
	return events[len(events)-1].ID
}

// watch follows the phone service. The event stream drops a subscriber that
// falls behind, so it resubscribes from the last event it handled.
func (b *Bridge) watch(lastID uint64, events <-chan phone.Event, unsubscribe func()) {
	defer close(b.stopped)
	for {
		lastID = b.consume(lastID, events)
		unsubscribe()
		if b.ctx.Err() != nil {
			return
		}
		var backlog []phone.Event
		backlog, events, unsubscribe = b.phone.Subscribe(lastID)
		for _, event := range backlog {
			b.handleEvent(event)
			lastID = event.ID
		}
	}
}

func (b *Bridge) consume(lastID uint64, events <-chan phone.Event) uint64 {
	for {
		select {
		case <-b.ctx.Done():
			return lastID
		case event, open := <-events:
			if !open {
				return lastID
			}
			b.handleEvent(event)
			lastID = event.ID
		}
	}
}

func (b *Bridge) handleEvent(event phone.Event) {
	switch event.Type {
	case "incoming_call":
		b.startForward(event.Call)
	case "call_answered":
		current := b.forwardOf(event.Call.CallID)
		switch {
		case current == nil:
		case current.outbound:
			current.answeredOnce.Do(func() { close(current.cellAnswered) })
		case !current.answeredByUs():
			current.elsewhereOnce.Do(func() { close(current.elsewhere) })
		}
	case "call_ended":
		if current := b.forwardOf(event.Call.CallID); current != nil {
			current.endOnce.Do(func() {
				current.mu.Lock()
				current.ended = event.Call
				current.mu.Unlock()
				close(current.cellEnded)
			})
		}
	}
}

func (b *Bridge) forwardOf(callID string) *forward {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.current == nil || callID == "" || b.current.callID != callID {
		return nil
	}
	return b.current
}

func (f *forward) direction() string {
	if f.outbound {
		return DirectionOutbound
	}
	return DirectionInbound
}

func newForward(deviceID, peer string) *forward {
	return &forward{
		deviceID: deviceID, peer: peer, startedAt: time.Now(),
		cellEnded: make(chan struct{}), cellAnswered: make(chan struct{}), elsewhere: make(chan struct{}),
		hangup: make(chan struct{}), keys: make(chan string, 8), finished: make(chan struct{}),
		state: ForwardRinging,
	}
}

// answeredByUs reports whether the forwarder itself is answering the call:
// the phone service announces the answer while ours is still in progress.
func (f *forward) answeredByUs() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.answering || f.audio != nil
}

func (b *Bridge) startForward(view phone.CallView) {
	config := b.config()
	if !config.Forwards(view.DeviceID, strings.HasPrefix(view.CallID, simcall.CallIDPrefix)) {
		return
	}
	// The event may be old by the time it is read: only a call that still
	// rings is forwarded.
	if current, ok := b.phone.CallSnapshot(view.CallID); !ok || current.Status != phone.StatusRinging {
		return
	}
	started := newForward(view.DeviceID, view.Peer)
	started.callID = view.CallID
	b.mu.Lock()
	if b.current != nil {
		busyWith, doing := b.current.peer, "转接"
		if b.current.outbound {
			doing = "拨打"
		}
		b.mu.Unlock()
		b.say(fmt.Sprintf("📞 另有来电 %s（%s）。当前正在%s %s，这通未转接，仍可在网页接听。",
			displayNumber(view.Peer), b.label(view.DeviceID), doing, displayNumber(busyWith)))
		return
	}
	b.current = started
	b.mu.Unlock()
	go b.run(started, config)
}

// startDial begins an outbound call the contact asked for in the chat.
func (b *Bridge) startDial(number string) {
	config := b.config()
	if !config.DialEnabled {
		b.say("外拨没有开启。请先在 HiDeck 设置页打开“从 Telegram 外拨”。")
		return
	}
	started := newForward(config.DialDevice, number)
	started.outbound = true
	b.mu.Lock()
	if b.ctx.Err() != nil {
		b.mu.Unlock()
		return
	}
	if b.current != nil {
		b.mu.Unlock()
		b.say("当前有通话在进行，结束后再拨打。")
		return
	}
	b.current = started
	b.mu.Unlock()
	go b.run(started, config)
}

func (b *Bridge) label(deviceID string) string {
	if b.deviceLabel != nil {
		if label := strings.TrimSpace(b.deviceLabel(deviceID)); label != "" {
			return label
		}
	}
	if deviceID == simcall.DefaultDeviceID {
		return "模拟设备"
	}
	return deviceID
}

func displayNumber(number string) string {
	if number = strings.TrimSpace(number); number != "" {
		return number
	}
	return "未知号码"
}

// run takes one call from ringing to its end.
func (b *Bridge) run(current *forward, config Config) {
	var outcome, detail string
	if current.outbound {
		outcome, detail = b.dial(current, config)
	} else {
		outcome, detail = b.forward(current, config)
	}
	b.mu.Lock()
	result := ForwardResult{
		CallID: current.callID, DeviceID: current.deviceID, Direction: current.direction(), Peer: current.peer,
		Outcome: outcome, Detail: detail, EndedAt: time.Now(),
	}
	b.last = &result
	b.current = nil
	b.mu.Unlock()
	logger.Info("经 Telegram 的通话结束", "direction", result.Direction, "call_id", result.CallID,
		"device_id", result.DeviceID, "outcome", outcome, "detail", detail)
	close(current.finished)
}

func (b *Bridge) forward(current *forward, config Config) (outcome, detail string) {
	who := fmt.Sprintf("%s（%s）", displayNumber(current.peer), b.label(current.deviceID))
	logger.Info("开始把来电转接到 Telegram", "call_id", current.callID, "device_id", current.deviceID)
	b.say("📞 来电 " + who + "，正在呼叫你的 Telegram。接听即接通，拒接即挂断来电。")

	call, err := b.telegram.Dial(b.ctx)
	if err != nil {
		logger.Warn("发起 Telegram 通话失败", "call_id", current.callID, "err", err)
		b.say("⚠️ 无法发起 Telegram 通话：" + err.Error() + "。来电仍在响铃，可在网页接听。")
		return ResultTelegramFailed, err.Error()
	}
	current.mu.Lock()
	current.call = call
	current.mu.Unlock()

	ringTimeout := config.ringTimeout()
	if b.ringTimeout > 0 {
		ringTimeout = b.ringTimeout
	}
	ring := time.NewTimer(ringTimeout)
	defer ring.Stop()
	select {
	case <-call.Answered():
	case <-call.Done():
		return b.endedWhileRinging(current, call, who)
	case <-current.hangup:
		call.Hangup()
		return b.rejectCellular(current, who)
	case <-ring.C:
		call.Hangup()
		b.say("Telegram 无人接听，已停止呼叫。来电 " + who + " 未被挂断，仍可在网页接听。")
		return ResultNoAnswer, ""
	case <-current.cellEnded:
		call.Hangup()
		b.say("📵 未接来电 " + who + "：对方已挂断。")
		return ResultCallerGaveUp, ""
	case <-current.elsewhere:
		call.Hangup()
		b.say("来电 " + who + " 已在网页端接听。")
		return ResultAnsweredOnWeb, ""
	case <-b.ctx.Done():
		call.Hangup()
		return ResultForwarderClosed, ""
	}

	current.mu.Lock()
	current.answering = true
	current.mu.Unlock()
	audio, err := b.phone.AnswerHeadless(b.ctx, current.callID, BridgeOwner)
	if err != nil {
		call.Hangup()
		logger.Warn("Telegram 已接听，但接通来电失败", "call_id", current.callID, "err", err)
		b.say("⚠️ 来电 " + who + " 没能接通：" + err.Error())
		return ResultAnswerFailed, err.Error()
	}
	current.mu.Lock()
	current.audio, current.state, current.talking = audio, ForwardConnected, time.Now()
	current.mu.Unlock()
	b.say("✅ 已接通 " + who + "。直接发送数字、* 或 # 即可按键，发送 /hangup 结束通话。")
	return b.talk(current, call, audio, who)
}

// talk carries a connected call, in either direction, until one side ends it.
func (b *Bridge) talk(current *forward, call Call, audio *phone.HeadlessAudio, who string) (outcome, detail string) {
	audio.OnFarFrame(call.Send)
	call.OnAudio(func(pcm []int16) { audio.Push(pcm) })
	stopKeys, keysDone := make(chan struct{}), make(chan struct{})
	go b.sendKeys(current, audio, stopKeys, keysDone)
	defer func() {
		close(stopKeys)
		<-keysDone
		audio.OnFarFrame(nil)
		call.OnAudio(nil)
	}()

	select {
	case <-call.Done():
		// The contact hung up, or the Telegram call broke: end the cellular
		// call too, there is nobody left to talk to.
		b.hangupCellular(audio)
		if result, callErr := call.Result(); result == OutcomeFailed && callErr != nil {
			ended := "来电已挂断"
			if current.outbound {
				ended = "通话已挂断"
			}
			b.say("⚠️ Telegram 通话中断：" + callErr.Error() + "。" + ended + "。")
			return ResultCompleted, callErr.Error()
		}
	case <-current.hangup:
		call.Hangup()
		b.hangupCellular(audio)
	case <-audio.Done():
		// The far end hung up, or a browser took the call over.
		call.Hangup()
		if view, ok := b.phone.CallSnapshot(audio.CallID); ok && view.Status == phone.StatusConnected {
			b.say("与 " + who + " 的通话已由网页端接管，Telegram 通话结束。")
			return ResultCompleted, "已由网页端接管"
		}
	case <-b.ctx.Done():
		call.Hangup()
		b.hangupCellular(audio)
		return ResultForwarderClosed, ""
	}
	b.say(fmt.Sprintf("📴 与 %s 的通话已结束，时长 %s。", who, formatDuration(time.Since(current.talking))))
	return ResultCompleted, ""
}

// hangupCellular ends the cellular side of a call the bridge controls.
func (b *Bridge) hangupCellular(audio *phone.HeadlessAudio) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := b.phone.Hangup(ctx, audio.Owner, audio.CallID, audio.Lease); err != nil {
		logger.Warn("挂断经 Telegram 的通话失败", "call_id", audio.CallID, "err", err)
	}
}

// dial places the call the contact asked for. Telegram rings them first:
// picking up confirms the call, anything else cancels it.
func (b *Bridge) dial(current *forward, config Config) (outcome, detail string) {
	who := fmt.Sprintf("%s（%s）", current.peer, b.label(current.deviceID))
	logger.Info("开始从 Telegram 外拨", "device_id", current.deviceID)
	if b.prepareDial != nil {
		if err := b.prepareDial(b.ctx, current.deviceID); err != nil {
			logger.Warn("外拨设备未就绪", "device_id", current.deviceID, "err", err)
			b.say("⚠️ 无法拨打 " + who + "：" + err.Error())
			return ResultDialFailed, err.Error()
		}
	}
	b.say("📞 准备拨打 " + who + "，正在呼叫你的 Telegram。接听即拨出，拒接或不接听则取消。")

	call, err := b.telegram.Dial(b.ctx)
	if err != nil {
		logger.Warn("发起 Telegram 通话失败", "device_id", current.deviceID, "err", err)
		b.say("⚠️ 无法发起 Telegram 通话：" + err.Error() + "。没有拨出 " + who + "。")
		return ResultTelegramFailed, err.Error()
	}
	current.mu.Lock()
	current.call = call
	current.mu.Unlock()

	ringTimeout := config.ringTimeout()
	if b.ringTimeout > 0 {
		ringTimeout = b.ringTimeout
	}
	ring := time.NewTimer(ringTimeout)
	defer ring.Stop()
	select {
	case <-call.Answered():
	case <-call.Done():
		return b.dialNotConfirmed(current, call, who)
	case <-current.hangup:
		call.Hangup()
		b.say("🚫 已取消拨打 " + who + "。")
		return ResultDeclined, ""
	case <-ring.C:
		call.Hangup()
		b.say("Telegram 无人接听，已取消拨打 " + who + "。")
		return ResultNoAnswer, ""
	case <-b.ctx.Done():
		call.Hangup()
		return ResultForwarderClosed, ""
	}
	audio, err := b.dialCellular(current, call)
	if errors.Is(err, context.Canceled) {
		call.Hangup()
		if b.ctx.Err() != nil {
			return ResultForwarderClosed, ""
		}
		b.say("已取消拨打 " + who + "。")
		return ResultNotConnected, err.Error()
	}
	if err != nil {
		call.Hangup()
		logger.Warn("从 Telegram 外拨失败", "device_id", current.deviceID, "err", err)
		b.say("⚠️ 拨打 " + who + " 失败：" + err.Error())
		return ResultDialFailed, err.Error()
	}
	b.mu.Lock()
	current.callID = audio.CallID
	b.mu.Unlock()
	current.mu.Lock()
	current.audio, current.state = audio, ForwardDialing
	current.mu.Unlock()
	// The audio is bridged from here on, so the ringback tone is heard.
	audio.OnFarFrame(call.Send)
	call.OnAudio(func(pcm []int16) { audio.Push(pcm) })
	defer func() {
		audio.OnFarFrame(nil)
		call.OnAudio(nil)
	}()
	b.say("📲 正在拨打 " + who + "，等待对方接听。")
	// The answer may have been announced before the call ID was known here.
	if view, ok := b.phone.CallSnapshot(audio.CallID); ok && view.Status == phone.StatusConnected {
		current.answeredOnce.Do(func() { close(current.cellAnswered) })
	}

	select {
	case <-current.cellAnswered:
	case <-audio.Done():
		// The number was not reached, or a browser took the call over.
		call.Hangup()
		return b.endedBeforeAnswer(current, audio, who)
	case <-call.Done():
		b.hangupCellular(audio)
		if result, callErr := call.Result(); result == OutcomeFailed && callErr != nil {
			b.say("⚠️ Telegram 通话中断：" + callErr.Error() + "。已取消拨打 " + who + "。")
			return ResultNotConnected, callErr.Error()
		}
		b.say("🚫 已取消拨打 " + who + "。")
		return ResultNotConnected, "对方接听前已挂断"
	case <-current.hangup:
		call.Hangup()
		b.hangupCellular(audio)
		b.say("🚫 已取消拨打 " + who + "。")
		return ResultNotConnected, "对方接听前已挂断"
	case <-b.ctx.Done():
		call.Hangup()
		b.hangupCellular(audio)
		return ResultForwarderClosed, ""
	}

	current.mu.Lock()
	current.state, current.talking = ForwardConnected, time.Now()
	current.mu.Unlock()
	b.say("✅ " + who + " 已接听。直接发送数字、* 或 # 即可按键，发送 /hangup 结束通话。")
	return b.talk(current, call, audio, who)
}

// Scope cancellation to this dial. The modem may still return a live call
// after cancellation, so keep ownership until the dial result is known.
func (b *Bridge) dialCellular(current *forward, call Call) (*phone.HeadlessAudio, error) {
	ctx, cancel := context.WithCancel(b.ctx)
	defer cancel()
	select {
	case <-call.Done():
		return nil, context.Canceled
	case <-current.hangup:
		return nil, context.Canceled
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	go func() {
		select {
		case <-call.Done():
			cancel()
		case <-current.hangup:
			cancel()
		case <-ctx.Done():
		}
	}()
	audio, err := b.phone.DialHeadless(ctx, current.deviceID, current.peer, BridgeOwner)
	if err != nil {
		return nil, err
	}
	select {
	case <-call.Done():
	case <-current.hangup:
	case <-ctx.Done():
	default:
		return audio, nil
	}
	b.hangupCellular(audio)
	return nil, context.Canceled
}

// dialNotConfirmed handles a Telegram call that ended without being picked
// up: the number is not dialed.
func (b *Bridge) dialNotConfirmed(current *forward, call Call, who string) (string, string) {
	result, err := call.Result()
	switch result {
	case OutcomeDeclined:
		b.say("🚫 已取消拨打 " + who + "。")
		return ResultDeclined, ""
	case OutcomeMissed:
		b.say("Telegram 未接听，已取消拨打 " + who + "。")
		return ResultNoAnswer, ""
	default:
		detail := "Telegram 通话未能建立"
		if err != nil {
			detail = err.Error()
		}
		logger.Warn("Telegram 通话未能建立，外拨取消", "device_id", current.deviceID, "outcome", result.String(), "err", err)
		b.say("⚠️ " + detail + "。没有拨出 " + who + "。")
		return ResultTelegramFailed, detail
	}
}

// endedBeforeAnswer handles a dialed call whose audio went away before the far
// end picked up.
func (b *Bridge) endedBeforeAnswer(current *forward, audio *phone.HeadlessAudio, who string) (string, string) {
	view, ok := b.phone.CallSnapshot(audio.CallID)
	if ok && view.EndedAt == nil {
		b.say("对 " + who + " 的呼叫已由网页端接管，Telegram 通话结束。")
		return ResultCompleted, "已由网页端接管"
	}
	if !ok {
		// The phone service has let go of the call already; the event that
		// ended it says why, and is on its way.
		select {
		case <-current.cellEnded:
			current.mu.Lock()
			view = current.ended
			current.mu.Unlock()
		case <-time.After(2 * time.Second):
		case <-b.ctx.Done():
		}
	}
	detail := describeDialEnd(view.EndReason)
	b.say("📵 " + who + " 未接通：" + detail + "。")
	return ResultNotConnected, detail
}

// describeDialEnd puts the reason an outbound call was not answered into
// words. Backends name their reasons differently; one that is not known is
// shown as it is.
func describeDialEnd(reason string) string {
	reason = strings.TrimSpace(reason)
	lowered := strings.ToLower(reason)
	switch {
	case reason == "":
		return "对方未接听"
	case strings.Contains(lowered, "busy"), strings.Contains(lowered, "reject"), strings.Contains(lowered, "decline"):
		return "对方忙或拒接"
	case strings.Contains(lowered, "no_answer"), strings.Contains(lowered, "no answer"),
		strings.Contains(lowered, "timeout"), strings.Contains(lowered, "timed out"):
		return "无人接听"
	case lowered == "local_hangup":
		return "呼叫已被挂断"
	default:
		return reason
	}
}

// endedWhileRinging handles a Telegram call that ended before it was answered.
func (b *Bridge) endedWhileRinging(current *forward, call Call, who string) (string, string) {
	result, err := call.Result()
	switch result {
	case OutcomeDeclined:
		return b.rejectCellular(current, who)
	case OutcomeMissed:
		b.say("Telegram 未接听。来电 " + who + " 未被挂断，仍可在网页接听。")
		return ResultNoAnswer, ""
	default:
		detail := "Telegram 通话未能建立"
		if err != nil {
			detail = err.Error()
		}
		logger.Warn("Telegram 通话未能建立", "call_id", current.callID, "outcome", result.String(), "err", err)
		b.say("⚠️ " + detail + "。来电 " + who + " 仍在响铃，可在网页接听。")
		return ResultTelegramFailed, detail
	}
}

// rejectCellular declines the cellular call because the contact declined.
func (b *Bridge) rejectCellular(current *forward, who string) (string, string) {
	if err := b.phone.RejectUnanswered(current.callID); err != nil {
		logger.Warn("按 Telegram 的拒接挂断来电失败", "call_id", current.callID, "err", err)
		b.say("⚠️ 你已拒接，但挂断来电 " + who + " 失败：" + err.Error())
		return ResultDeclined, err.Error()
	}
	b.say("🚫 已拒接来电 " + who + "。")
	return ResultDeclined, ""
}

// sendKeys plays the digits of each chat message to the caller, one at a
// time: a modem needs a moment per tone.
func (b *Bridge) sendKeys(current *forward, audio *phone.HeadlessAudio, stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	for {
		var keys string
		select {
		case <-stop:
			return
		case keys = <-current.keys:
		}
		sent, err := b.playKeys(audio, keys)
		switch {
		case err != nil && sent == "":
			b.say("⚠️ 按键发送失败：" + err.Error())
		case err != nil:
			b.say("⚠️ 已发送按键 " + sent + "，其余失败：" + err.Error())
		default:
			b.say("⌨️ 已发送按键 " + sent)
		}
	}
}

func (b *Bridge) playKeys(audio *phone.HeadlessAudio, keys string) (string, error) {
	var sent strings.Builder
	for index := 0; index < len(keys); index++ {
		wait := digitGap
		if keys[index] == ',' {
			wait = pauseDuration
		} else {
			if err := b.phone.DTMF(audio.Owner, audio.CallID, audio.Lease, string(keys[index])); err != nil {
				return sent.String(), err
			}
			sent.WriteByte(keys[index])
		}
		if index == len(keys)-1 {
			break
		}
		select {
		case <-time.After(wait):
		case <-audio.Done():
			return sent.String(), errors.New("通话已结束")
		}
	}
	return sent.String(), nil
}

// handleText acts on a chat message from the contact.
func (b *Bridge) handleText(text string) {
	parsed := parseCommand(text)
	b.mu.Lock()
	current := b.current
	b.mu.Unlock()
	if parsed.kind == commandCall {
		if parsed.number == "" {
			b.say(callUsage)
			return
		}
		b.startDial(parsed.number)
		return
	}
	if current == nil {
		switch parsed.kind {
		case commandHelp:
			b.say(helpText)
		case commandDigits, commandHangup:
			b.say("当前没有正在进行的通话。" + b.dialHint(text))
		case commandNone:
			// A number written with a + is nobody's key press.
			if hint := b.dialHint(text); hint != "" {
				b.say(hint)
			}
		}
		return
	}
	current.mu.Lock()
	connected := current.state == ForwardConnected
	hinted := current.hinted
	if parsed.kind == commandNone {
		current.hinted = true
	}
	current.mu.Unlock()

	switch parsed.kind {
	case commandHangup:
		current.hangupOnce.Do(func() { close(current.hangup) })
	case commandHelp:
		b.say(helpText)
	case commandDigits:
		if !connected {
			if current.outbound {
				b.say("对方还没有接听，接通后再发送按键。")
			} else {
				b.say("来电还没有接通，接通后再发送按键。")
			}
			return
		}
		// A full queue means the line is still busy with earlier digits;
		// dropping these silently would leave the contact guessing.
		select {
		case current.keys <- parsed.keys:
		default:
			b.say("⚠️ 上一批按键还在发送，请稍后再发。")
		}
	case commandNone:
		if connected && !hinted {
			b.say("通话中只识别：数字、*、#（逗号表示停顿一秒），以及 /hangup。")
		}
	}
}

const helpText = "HiDeck 电话：\n" +
	"• 有来电时这个账号会给你打 Telegram 电话，接听即接通，拒接即挂断来电。\n" +
	"• 发送 /call 号码 拨打电话：这个账号先给你打 Telegram 电话，接听即拨出，拒接或不接听则取消。\n" +
	"• 通话中发送数字、* 或 # 即可按键，例如 1 或 123#；逗号表示停顿一秒。\n" +
	"• 发送 /hangup 结束通话，发送 /help 查看本说明。"

const callUsage = "用法：/call 号码，例如 /call 13800138000 或 /call +81 90-1234-5678。"

// dialHint suggests the call command when a message outside a call is a phone
// number: digits alone are keys, so a call is never placed on a guess.
func (b *Bridge) dialHint(text string) string {
	number, ok := dialNumber(text)
	if !ok || len(strings.TrimPrefix(number, "+")) < minSuggestedDialDigits || !b.config().DialEnabled {
		return ""
	}
	return "要拨打 " + number + "，请发送 /call " + number
}

// say queues a chat message for the contact. Messages are sent in order by
// one goroutine so they never hold a call up.
func (b *Bridge) say(text string) {
	select {
	case b.notices <- text:
	default:
		logger.Warn("Telegram 通知队列已满，丢弃一条消息")
	}
}

func (b *Bridge) sendNotices() {
	for {
		select {
		case <-b.ctx.Done():
			// Deliver what is already queued: the last messages of a call
			// are the ones that explain how it ended.
			for {
				select {
				case text := <-b.notices:
					b.sendNotice(text)
				default:
					return
				}
			}
		case text := <-b.notices:
			b.sendNotice(text)
		}
	}
}

func (b *Bridge) sendNotice(text string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := b.telegram.SendText(ctx, text); err != nil && !errors.Is(err, ErrNotReady) {
		logger.Warn("发送 Telegram 通知失败", "err", err)
	}
}

func formatDuration(duration time.Duration) string {
	seconds := int(duration.Round(time.Second) / time.Second)
	if seconds < 0 {
		seconds = 0
	}
	return fmt.Sprintf("%02d:%02d", seconds/60, seconds%60)
}
