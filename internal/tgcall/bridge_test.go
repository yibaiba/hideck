package tgcall

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yibaiba/hideck/internal/phone"
	"github.com/yibaiba/hideck/internal/simcall"
)

// fakeTelegram stands in for the Telegram account: it records the calls and
// chat messages the forwarder makes, and lets a test play the contact.
type fakeTelegram struct {
	mu      sync.Mutex
	dialErr error
	calls   []*fakeCall
	texts   []string
	handler func(string)
	dialed  chan *fakeCall
}

func newFakeTelegram() *fakeTelegram {
	return &fakeTelegram{dialed: make(chan *fakeCall, 4)}
}

func (f *fakeTelegram) Dial(context.Context) (Call, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dialErr != nil {
		return nil, f.dialErr
	}
	call := &fakeCall{
		answered: make(chan struct{}), done: make(chan struct{}), hungUp: make(chan struct{}),
	}
	f.calls = append(f.calls, call)
	f.dialed <- call
	return call, nil
}

func (f *fakeTelegram) SendText(_ context.Context, text string) error {
	f.mu.Lock()
	f.texts = append(f.texts, text)
	f.mu.Unlock()
	return nil
}

func (f *fakeTelegram) SetTextHandler(handler func(string)) {
	f.mu.Lock()
	f.handler = handler
	f.mu.Unlock()
}

// write plays a chat message from the contact.
func (f *fakeTelegram) write(text string) {
	f.mu.Lock()
	handler := f.handler
	f.mu.Unlock()
	if handler != nil {
		handler(text)
	}
}

func (f *fakeTelegram) said(fragment string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, text := range f.texts {
		if strings.Contains(text, fragment) {
			return true
		}
	}
	return false
}

func (f *fakeTelegram) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type fakeCall struct {
	answered, done, hungUp chan struct{}
	endOnce, hangupOnce    sync.Once

	mu      sync.Mutex
	outcome Outcome
	err     error
	handler func([]int16)
	sent    [][]int16
}

func (c *fakeCall) Answered() <-chan struct{} { return c.answered }
func (c *fakeCall) Done() <-chan struct{}     { return c.done }

func (c *fakeCall) Result() (Outcome, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.outcome, c.err
}

func (c *fakeCall) OnAudio(handler func([]int16)) {
	c.mu.Lock()
	c.handler = handler
	c.mu.Unlock()
}

func (c *fakeCall) Send(pcm []int16) {
	if pcm == nil {
		return
	}
	c.mu.Lock()
	c.sent = append(c.sent, pcm)
	c.mu.Unlock()
}

func (c *fakeCall) Hangup() {
	c.hangupOnce.Do(func() { close(c.hungUp) })
	c.end(OutcomeLocalHangup, nil)
}

// end finishes the call as the contact or Telegram would.
func (c *fakeCall) end(outcome Outcome, err error) {
	c.endOnce.Do(func() {
		c.mu.Lock()
		c.outcome, c.err = outcome, err
		c.mu.Unlock()
		close(c.done)
	})
}

// speak plays the contact's voice into the call.
func (c *fakeCall) speak(pcm []int16) {
	c.mu.Lock()
	handler := c.handler
	c.mu.Unlock()
	if handler != nil {
		handler(pcm)
	}
}

func (c *fakeCall) heard(match func([]int16) bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, frame := range c.sent {
		if match(frame) {
			return true
		}
	}
	return false
}

type bridgeFixture struct {
	gateway  *simcall.Gateway
	phone    *phone.Service
	telegram *fakeTelegram
	bridge   *Bridge
	config   Config
	// prepare stands in for getting a device ready to dial. Optional.
	prepare func(deviceID string) error
	mu      sync.Mutex
}

func newBridgeFixture(t *testing.T, config Config) *bridgeFixture {
	t.Helper()
	fixture := &bridgeFixture{gateway: simcall.New(nil), telegram: newFakeTelegram(), config: config}
	fixture.gateway.SetEnabled(true)
	service, err := phone.NewService(phone.ServiceOptions{
		Gateway: fixture.gateway, RecordingDir: t.TempDir(), WebRTCUDPAddress: "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	fixture.phone = service
	bridge, err := NewBridge(BridgeOptions{
		Phone: service, Telegram: fixture.telegram,
		Config: func() Config {
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			return fixture.config
		},
		DeviceLabel: func(deviceID string) string {
			if deviceID == "dev-1" {
				return "主卡"
			}
			return ""
		},
		PrepareDial: func(_ context.Context, deviceID string) error {
			fixture.mu.Lock()
			prepare := fixture.prepare
			fixture.mu.Unlock()
			if prepare == nil {
				return nil
			}
			return prepare(deviceID)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	fixture.bridge = bridge
	t.Cleanup(func() {
		bridge.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = service.Close(ctx)
		fixture.gateway.Close()
	})
	return fixture
}

func (f *bridgeFixture) ring(t *testing.T, request simcall.Request) (simcall.Status, *fakeCall) {
	t.Helper()
	status, err := f.gateway.Start(request)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case call := <-f.telegram.dialed:
		return status, call
	case <-time.After(2 * time.Second):
		t.Fatal("the incoming call was not forwarded to Telegram")
		return simcall.Status{}, nil
	}
}

func eventually(t *testing.T, timeout time.Duration, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func tone(frequency float64) []int16 {
	pcm := make([]int16, frameSamples)
	for index := range pcm {
		pcm[index] = int16(9000 * math.Sin(2*math.Pi*frequency*float64(index)/8000))
	}
	return pcm
}

func level(pcm []int16, frequency float64) float64 {
	coefficient := 2 * math.Cos(2*math.Pi*frequency/8000)
	var previous, beforePrevious float64
	for _, sample := range pcm {
		current := float64(sample) + coefficient*previous - beforePrevious
		beforePrevious, previous = previous, current
	}
	power := previous*previous + beforePrevious*beforePrevious - coefficient*previous*beforePrevious
	return math.Sqrt(math.Max(power, 0)) / float64(len(pcm))
}

var forwardAll = Config{Enabled: true, APIID: 1, APIHash: "x", Target: "@hideck_owner"}

func TestAnsweringOnTelegramConnectsTheCallAndChatDrivesIt(t *testing.T) {
	fixture := newBridgeFixture(t, forwardAll)
	status, call := fixture.ring(t, simcall.Request{DeviceID: "dev-1", Caller: "13800138000"})
	eventually(t, time.Second, "the call announcement", func() bool {
		return fixture.telegram.said("13800138000") && fixture.telegram.said("主卡")
	})
	if active, _ := fixture.bridge.Status(); active == nil || active.State != ForwardRinging || active.Peer != "13800138000" {
		t.Fatalf("status while Telegram rings = %+v", active)
	}
	if view, _ := fixture.phone.CallSnapshot(status.CallID); view.Status != phone.StatusRinging {
		t.Fatalf("the cellular call must keep ringing until Telegram is answered, got %s", view.Status)
	}
	// Keys sent before the call is up are refused, not queued.
	fixture.telegram.write("1")
	eventually(t, time.Second, "the too-early notice", func() bool { return fixture.telegram.said("还没有接通") })

	close(call.answered)
	eventually(t, 2*time.Second, "the cellular call to be answered", func() bool {
		view, _ := fixture.phone.CallSnapshot(status.CallID)
		return view.Status == phone.StatusConnected
	})
	eventually(t, time.Second, "the connected notice", func() bool { return fixture.telegram.said("已接通") })
	if active, _ := fixture.bridge.Status(); active == nil || active.State != ForwardConnected {
		t.Fatalf("status while talking = %+v", active)
	}

	// The caller's side (the simulator's chime) reaches Telegram.
	eventually(t, 3*time.Second, "the caller's audio on Telegram", func() bool {
		return call.heard(func(frame []int16) bool { return level(frame, 523.25) > 1500 })
	})
	// The contact's voice reaches the caller.
	stop := make(chan struct{})
	go func() {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				call.speak(tone(1000))
			}
		}
	}()
	eventually(t, 3*time.Second, "the contact's voice at the caller", func() bool {
		current, _ := fixture.gateway.Call(status.CallID)
		return current.PeakLevel > 6000
	})
	close(stop)

	// Digits typed in the chat are played to the caller, in order.
	fixture.telegram.write("1 2 #")
	eventually(t, 3*time.Second, "the digits at the caller", func() bool {
		current, _ := fixture.gateway.Call(status.CallID)
		return current.Digits == "12#"
	})
	eventually(t, time.Second, "the key confirmation", func() bool { return fixture.telegram.said("已发送按键 12#") })
	fixture.telegram.write("how are you")
	eventually(t, time.Second, "the usage hint", func() bool { return fixture.telegram.said("只识别") })

	// "/hangup" in the chat ends both sides.
	fixture.telegram.write("/hangup")
	eventually(t, 2*time.Second, "the cellular call to end", func() bool {
		current, _ := fixture.gateway.Call(status.CallID)
		return current.State == "ended" && current.EndReason == "local_hangup"
	})
	select {
	case <-call.hungUp:
	case <-time.After(2 * time.Second):
		t.Fatal("the Telegram call was not ended")
	}
	eventually(t, time.Second, "the forward to finish", func() bool {
		active, last := fixture.bridge.Status()
		return active == nil && last != nil && last.Outcome == ResultCompleted
	})
	eventually(t, time.Second, "the summary", func() bool { return fixture.telegram.said("通话已结束") })
}

func TestDecliningOnTelegramRejectsTheCellularCall(t *testing.T) {
	fixture := newBridgeFixture(t, forwardAll)
	status, call := fixture.ring(t, simcall.Request{})
	call.end(OutcomeDeclined, nil)
	eventually(t, 2*time.Second, "the cellular call to be rejected", func() bool {
		current, _ := fixture.gateway.Call(status.CallID)
		return current.State == "ended" && current.EndReason == "local_reject"
	})
	eventually(t, time.Second, "the result", func() bool {
		_, last := fixture.bridge.Status()
		return last != nil && last.Outcome == ResultDeclined
	})
	if !fixture.telegram.said("已拒接") {
		t.Fatal("the contact was not told the call was rejected")
	}
}

func TestHangingUpOnTelegramEndsTheCellularCall(t *testing.T) {
	fixture := newBridgeFixture(t, forwardAll)
	status, call := fixture.ring(t, simcall.Request{})
	close(call.answered)
	eventually(t, 2*time.Second, "the cellular call to be answered", func() bool {
		view, _ := fixture.phone.CallSnapshot(status.CallID)
		return view.Status == phone.StatusConnected
	})
	call.end(OutcomeRemoteHangup, nil)
	eventually(t, 2*time.Second, "the cellular call to end", func() bool {
		current, _ := fixture.gateway.Call(status.CallID)
		return current.State == "ended" && current.EndReason == "local_hangup"
	})
}

func TestCallerHangingUpEndsTheTelegramCall(t *testing.T) {
	fixture := newBridgeFixture(t, forwardAll)

	// While Telegram still rings: a missed call.
	status, call := fixture.ring(t, simcall.Request{Caller: "10086"})
	if err := fixture.gateway.RemoteHangup(status.CallID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-call.hungUp:
	case <-time.After(2 * time.Second):
		t.Fatal("Telegram kept ringing after the caller gave up")
	}
	eventually(t, time.Second, "the missed-call notice", func() bool { return fixture.telegram.said("未接来电") })
	eventually(t, time.Second, "the result", func() bool {
		active, last := fixture.bridge.Status()
		return active == nil && last != nil && last.Outcome == ResultCallerGaveUp
	})

	// While talking: the Telegram call ends with the cellular one.
	status, call = fixture.ring(t, simcall.Request{Caller: "10086"})
	close(call.answered)
	eventually(t, 2*time.Second, "the cellular call to be answered", func() bool {
		view, _ := fixture.phone.CallSnapshot(status.CallID)
		return view.Status == phone.StatusConnected
	})
	if err := fixture.gateway.RemoteHangup(status.CallID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-call.hungUp:
	case <-time.After(2 * time.Second):
		t.Fatal("the Telegram call stayed up after the caller hung up")
	}
}

func TestUnansweredTelegramLeavesTheCellularCallRinging(t *testing.T) {
	fixture := newBridgeFixture(t, forwardAll)
	fixture.bridge.ringTimeout = 80 * time.Millisecond
	status, call := fixture.ring(t, simcall.Request{})
	select {
	case <-call.hungUp:
	case <-time.After(2 * time.Second):
		t.Fatal("Telegram kept ringing past the ring time")
	}
	eventually(t, time.Second, "the result", func() bool {
		_, last := fixture.bridge.Status()
		return last != nil && last.Outcome == ResultNoAnswer
	})
	if view, _ := fixture.phone.CallSnapshot(status.CallID); view.Status != phone.StatusRinging {
		t.Fatalf("the cellular call must stay for the web page, got %s", view.Status)
	}

	// Telegram giving up on its own has the same effect.
	_ = fixture.gateway.RemoteHangup(status.CallID)
	fixture.bridge.ringTimeout = 0
	status, call = fixture.ring(t, simcall.Request{})
	call.end(OutcomeMissed, nil)
	eventually(t, time.Second, "the second result", func() bool {
		_, last := fixture.bridge.Status()
		return last != nil && last.CallID == status.CallID && last.Outcome == ResultNoAnswer
	})
	if view, _ := fixture.phone.CallSnapshot(status.CallID); view.Status != phone.StatusRinging {
		t.Fatalf("the cellular call must stay for the web page, got %s", view.Status)
	}
}

func TestCallAnsweredElsewhereStopsTelegram(t *testing.T) {
	fixture := newBridgeFixture(t, forwardAll)
	status, call := fixture.ring(t, simcall.Request{})
	// Something else answers the cellular call, as the web page would.
	if _, err := fixture.phone.AnswerHeadless(context.Background(), status.CallID, "someone-else"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-call.hungUp:
	case <-time.After(2 * time.Second):
		t.Fatal("Telegram kept ringing after the call was answered elsewhere")
	}
	eventually(t, time.Second, "the result", func() bool {
		_, last := fixture.bridge.Status()
		return last != nil && last.Outcome == ResultAnsweredOnWeb
	})
	if current, _ := fixture.gateway.Call(status.CallID); current.State != "connected" {
		t.Fatalf("the call answered elsewhere must stay up, got %s", current.State)
	}
}

func TestTelegramFailureLeavesTheCellularCallRinging(t *testing.T) {
	fixture := newBridgeFixture(t, forwardAll)
	fixture.telegram.dialErr = errors.New("对方的隐私设置不允许")
	status, err := fixture.gateway.Start(simcall.Request{})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, 2*time.Second, "the failure result", func() bool {
		_, last := fixture.bridge.Status()
		return last != nil && last.Outcome == ResultTelegramFailed && strings.Contains(last.Detail, "隐私设置")
	})
	if view, _ := fixture.phone.CallSnapshot(status.CallID); view.Status != phone.StatusRinging {
		t.Fatalf("the cellular call must keep ringing, got %s", view.Status)
	}

	// A call that was picked up but never got audio is reported the same way.
	_ = fixture.gateway.RemoteHangup(status.CallID)
	fixture.telegram.mu.Lock()
	fixture.telegram.dialErr = nil
	fixture.telegram.mu.Unlock()
	status, call := fixture.ring(t, simcall.Request{})
	call.end(OutcomeFailed, errors.New("媒体连接在限定时间内没有建立"))
	eventually(t, 2*time.Second, "the media failure result", func() bool {
		_, last := fixture.bridge.Status()
		return last != nil && last.CallID == status.CallID && last.Outcome == ResultTelegramFailed
	})
	if view, _ := fixture.phone.CallSnapshot(status.CallID); view.Status != phone.StatusRinging {
		t.Fatalf("the cellular call must keep ringing, got %s", view.Status)
	}
}

func TestForwardingRespectsTheConfiguration(t *testing.T) {
	fixture := newBridgeFixture(t, Config{Enabled: false, APIID: 1, APIHash: "x", Target: "@hideck_owner"})
	first, err := fixture.gateway.Start(simcall.Request{DeviceID: "dev-1"})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if fixture.telegram.callCount() != 0 {
		t.Fatal("a disabled forwarder placed a Telegram call")
	}
	_ = fixture.gateway.RemoteHangup(first.CallID)

	// Turning it on takes effect for the next call, without a restart.
	fixture.mu.Lock()
	fixture.config.Enabled = true
	fixture.mu.Unlock()
	_, call := fixture.ring(t, simcall.Request{DeviceID: "dev-1"})

	// One call at a time: a second caller is announced, not forwarded.
	second, err := fixture.gateway.Start(simcall.Request{DeviceID: "dev-2", Caller: "10010"})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, time.Second, "the notice about the second caller", func() bool { return fixture.telegram.said("另有来电 10010") })
	if fixture.telegram.callCount() != 1 {
		t.Fatalf("Telegram calls placed = %d, want 1", fixture.telegram.callCount())
	}
	if view, _ := fixture.phone.CallSnapshot(second.CallID); view.Status != phone.StatusRinging {
		t.Fatalf("the second call must keep ringing, got %s", view.Status)
	}
	call.end(OutcomeDeclined, nil)
}

func TestChatWithoutACallExplainsItself(t *testing.T) {
	fixture := newBridgeFixture(t, forwardAll)
	fixture.telegram.write("123")
	eventually(t, time.Second, "the idle notice", func() bool { return fixture.telegram.said("没有正在进行的通话") })
	if fixture.telegram.said("/call") {
		t.Fatal("the call command must not be suggested while dialing is off")
	}
	fixture.telegram.write("/help")
	eventually(t, time.Second, "the help text", func() bool { return fixture.telegram.said("/call 号码") })
	fixture.telegram.mu.Lock()
	before := len(fixture.telegram.texts)
	fixture.telegram.mu.Unlock()
	fixture.telegram.write("good morning")
	time.Sleep(100 * time.Millisecond)
	fixture.telegram.mu.Lock()
	after := len(fixture.telegram.texts)
	fixture.telegram.mu.Unlock()
	if after != before {
		t.Fatal("ordinary chat outside a call must not be answered")
	}
}

var dialAll = Config{
	Enabled: true, APIID: 1, APIHash: "x", Target: "@hideck_owner",
	DialEnabled: true, DialDevice: "sim", SimulationEnabled: true,
}

// newDialFixture is a bridge that may dial out. The simulated far end only
// picks up when a test tells it to.
func newDialFixture(t *testing.T) *bridgeFixture {
	t.Helper()
	fixture := newBridgeFixture(t, dialAll)
	fixture.gateway.OutboundAnswerDelay = time.Hour
	return fixture
}

// ask sends a chat message that should make Telegram ring the contact.
func (f *bridgeFixture) ask(t *testing.T, text string) *fakeCall {
	t.Helper()
	f.telegram.write(text)
	select {
	case call := <-f.telegram.dialed:
		return call
	case <-time.After(2 * time.Second):
		t.Fatalf("%q did not make Telegram ring", text)
		return nil
	}
}

// dialing waits until the number is being called and returns the call's ID.
func (f *bridgeFixture) dialing(t *testing.T) string {
	t.Helper()
	var callID string
	eventually(t, 2*time.Second, "the number to be dialed", func() bool {
		active, _ := f.bridge.Status()
		if active == nil || active.State == ForwardRinging {
			return false
		}
		callID = active.CallID
		return callID != ""
	})
	return callID
}

func (f *bridgeFixture) lastOutcome(t *testing.T, outcome string) *ForwardResult {
	t.Helper()
	var result *ForwardResult
	eventually(t, 3*time.Second, "the result "+outcome, func() bool {
		active, last := f.bridge.Status()
		result = last
		return active == nil && last != nil && last.Outcome == outcome
	})
	return result
}

func TestCallCommandDialsOnceTelegramIsAnswered(t *testing.T) {
	fixture := newDialFixture(t)
	call := fixture.ask(t, "/call 138 0013 8000")
	eventually(t, time.Second, "the announcement", func() bool {
		return fixture.telegram.said("准备拨打 13800138000") && fixture.telegram.said("模拟设备")
	})
	active, _ := fixture.bridge.Status()
	if active == nil || active.Direction != DirectionOutbound || active.State != ForwardRinging ||
		active.Peer != "13800138000" || active.CallID != "" {
		t.Fatalf("status while Telegram rings = %+v", active)
	}
	// Nothing is dialed until the contact picks up.
	time.Sleep(100 * time.Millisecond)
	if calls := fixture.gateway.Calls(); len(calls) != 0 {
		t.Fatalf("the number was dialed before the call was confirmed: %+v", calls)
	}

	close(call.answered)
	callID := fixture.dialing(t)
	dialed, ok := fixture.gateway.Call(callID)
	if !ok || dialed.Direction != "outbound" || dialed.Callee != "13800138000" || dialed.State != "ringing" {
		t.Fatalf("dialed call = %+v (found %v)", dialed, ok)
	}
	if active, _ := fixture.bridge.Status(); active.State != ForwardDialing {
		t.Fatalf("status while the number rings = %+v", active)
	}
	eventually(t, time.Second, "the dialing notice", func() bool { return fixture.telegram.said("正在拨打 13800138000") })
	// The ringback tone is heard on Telegram while the far end rings.
	eventually(t, 2*time.Second, "the ringback tone on Telegram", func() bool {
		return call.heard(func(frame []int16) bool { return level(frame, 450) > 1500 })
	})
	// Keys are refused until the far end picked up.
	fixture.telegram.write("1")
	eventually(t, time.Second, "the too-early notice", func() bool { return fixture.telegram.said("对方还没有接听") })

	if err := fixture.gateway.RemoteAnswer(callID); err != nil {
		t.Fatal(err)
	}
	eventually(t, 2*time.Second, "the connected state", func() bool {
		active, _ := fixture.bridge.Status()
		return active != nil && active.State == ForwardConnected
	})
	eventually(t, time.Second, "the answered notice", func() bool { return fixture.telegram.said("13800138000（模拟设备） 已接听") })

	// Far end -> contact, and contact -> far end.
	eventually(t, 3*time.Second, "the far end's audio on Telegram", func() bool {
		return call.heard(func(frame []int16) bool { return level(frame, 523.25) > 1500 })
	})
	stop := make(chan struct{})
	go func() {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				call.speak(tone(1000))
			}
		}
	}()
	eventually(t, 3*time.Second, "the contact's voice at the far end", func() bool {
		current, _ := fixture.gateway.Call(callID)
		return current.PeakLevel > 6000
	})
	close(stop)

	fixture.telegram.write("1 2 #")
	eventually(t, 3*time.Second, "the digits at the far end", func() bool {
		current, _ := fixture.gateway.Call(callID)
		return current.Digits == "12#"
	})

	// "/hangup" ends both sides, as on a forwarded call.
	fixture.telegram.write("/hangup")
	eventually(t, 2*time.Second, "the cellular call to end", func() bool {
		current, _ := fixture.gateway.Call(callID)
		return current.State == "ended" && current.EndReason == "local_hangup"
	})
	select {
	case <-call.hungUp:
	case <-time.After(2 * time.Second):
		t.Fatal("the Telegram call was not ended")
	}
	last := fixture.lastOutcome(t, ResultCompleted)
	if last.Direction != DirectionOutbound || last.CallID != callID || last.Peer != "13800138000" {
		t.Fatalf("result = %+v", last)
	}
	eventually(t, time.Second, "the summary", func() bool { return fixture.telegram.said("通话已结束") })
}

func TestDialIsCancelledUnlessTelegramIsAnswered(t *testing.T) {
	fixture := newDialFixture(t)
	notDialed := func(what string) {
		t.Helper()
		if calls := fixture.gateway.Calls(); len(calls) != 0 {
			t.Fatalf("%s: the number was dialed anyway: %+v", what, calls)
		}
	}

	// Declined on Telegram.
	call := fixture.ask(t, "/call 10086")
	call.end(OutcomeDeclined, nil)
	if last := fixture.lastOutcome(t, ResultDeclined); last.Direction != DirectionOutbound || last.CallID != "" {
		t.Fatalf("declined result = %+v", last)
	}
	eventually(t, time.Second, "the cancel notice", func() bool { return fixture.telegram.said("已取消拨打 10086") })
	notDialed("declined")

	// Not answered until Telegram gave up.
	call = fixture.ask(t, "call 10086")
	call.end(OutcomeMissed, nil)
	fixture.lastOutcome(t, ResultNoAnswer)
	notDialed("missed")

	// Not answered within the ring time.
	fixture.bridge.ringTimeout = 80 * time.Millisecond
	call = fixture.ask(t, "/dial 10086")
	select {
	case <-call.hungUp:
	case <-time.After(2 * time.Second):
		t.Fatal("Telegram kept ringing past the ring time")
	}
	fixture.lastOutcome(t, ResultNoAnswer)
	eventually(t, time.Second, "the no-answer notice", func() bool { return fixture.telegram.said("无人接听，已取消拨打") })
	notDialed("ring timeout")
	fixture.bridge.ringTimeout = 0

	// Cancelled from the chat while Telegram rings.
	call = fixture.ask(t, "/call 10086")
	fixture.telegram.write("/hangup")
	select {
	case <-call.hungUp:
	case <-time.After(2 * time.Second):
		t.Fatal("Telegram kept ringing after the call was cancelled in the chat")
	}
	fixture.lastOutcome(t, ResultDeclined)
	notDialed("chat cancel")

	// Picked up, but the Telegram call never connected.
	call = fixture.ask(t, "/call 10086")
	call.end(OutcomeFailed, errors.New("媒体连接在限定时间内没有建立"))
	if last := fixture.lastOutcome(t, ResultTelegramFailed); !strings.Contains(last.Detail, "媒体连接") {
		t.Fatalf("failed result = %+v", last)
	}
	eventually(t, time.Second, "the not-dialed notice", func() bool { return fixture.telegram.said("没有拨出 10086") })
	notDialed("Telegram failure")

	// Telegram could not ring at all.
	fixture.telegram.mu.Lock()
	fixture.telegram.dialErr = errors.New("对方的隐私设置不允许")
	fixture.telegram.mu.Unlock()
	fixture.telegram.write("/call 10086")
	if last := fixture.lastOutcome(t, ResultTelegramFailed); !strings.Contains(last.Detail, "隐私设置") {
		t.Fatalf("unreachable result = %+v", last)
	}
	notDialed("Telegram unreachable")
}

func TestDialedCallEndsWithEitherSide(t *testing.T) {
	fixture := newDialFixture(t)
	dial := func() (*fakeCall, string) {
		t.Helper()
		call := fixture.ask(t, "/call 10086")
		close(call.answered)
		return call, fixture.dialing(t)
	}
	telegramEnded := func(call *fakeCall, what string) {
		t.Helper()
		select {
		case <-call.hungUp:
		case <-time.After(3 * time.Second):
			t.Fatalf("the Telegram call stayed up after %s", what)
		}
	}
	cellularEnded := func(callID, reason, what string) {
		t.Helper()
		eventually(t, 2*time.Second, "the cellular call to end after "+what, func() bool {
			current, _ := fixture.gateway.Call(callID)
			return current.State == "ended" && current.EndReason == reason
		})
	}

	// The far end declines: Telegram ends, with the reason.
	call, callID := dial()
	if err := fixture.gateway.RemoteHangup(callID); err != nil {
		t.Fatal(err)
	}
	telegramEnded(call, "the far end declined")
	if last := fixture.lastOutcome(t, ResultNotConnected); last.Detail != "对方忙或拒接" || last.CallID != callID {
		t.Fatalf("declined-by-far-end result = %+v", last)
	}
	eventually(t, time.Second, "the not-reached notice", func() bool { return fixture.telegram.said("未接通：对方忙或拒接") })

	// The contact hangs up on Telegram while the number still rings.
	call, callID = dial()
	call.end(OutcomeRemoteHangup, nil)
	cellularEnded(callID, "local_hangup", "the contact hung up early")
	fixture.lastOutcome(t, ResultNotConnected)

	// The contact cancels from the chat while the number still rings.
	call, callID = dial()
	fixture.telegram.write("/hangup")
	telegramEnded(call, "the chat hangup")
	cellularEnded(callID, "local_hangup", "the chat hangup")
	fixture.lastOutcome(t, ResultNotConnected)

	// Talking, then the contact hangs up on Telegram.
	call, callID = dial()
	if err := fixture.gateway.RemoteAnswer(callID); err != nil {
		t.Fatal(err)
	}
	eventually(t, 2*time.Second, "the connected state", func() bool {
		active, _ := fixture.bridge.Status()
		return active != nil && active.State == ForwardConnected
	})
	call.end(OutcomeRemoteHangup, nil)
	cellularEnded(callID, "local_hangup", "the contact hung up")
	fixture.lastOutcome(t, ResultCompleted)

	// Talking, then the far end hangs up.
	call, callID = dial()
	if err := fixture.gateway.RemoteAnswer(callID); err != nil {
		t.Fatal(err)
	}
	eventually(t, 2*time.Second, "the connected state", func() bool {
		active, _ := fixture.bridge.Status()
		return active != nil && active.State == ForwardConnected
	})
	if err := fixture.gateway.RemoteHangup(callID); err != nil {
		t.Fatal(err)
	}
	telegramEnded(call, "the far end hung up")
	fixture.lastOutcome(t, ResultCompleted)
}

func TestCallCommandNeedsDialingOnAndAFreeLine(t *testing.T) {
	fixture := newDialFixture(t)

	// Off: the command is refused and Telegram does not ring.
	fixture.mu.Lock()
	fixture.config.DialEnabled = false
	fixture.mu.Unlock()
	fixture.telegram.write("/call 10086")
	eventually(t, time.Second, "the disabled notice", func() bool { return fixture.telegram.said("外拨没有开启") })
	if fixture.telegram.callCount() != 0 {
		t.Fatal("a call was placed while dialing is off")
	}
	fixture.mu.Lock()
	fixture.config.DialEnabled = true
	fixture.mu.Unlock()

	// A command without a usable number explains itself.
	fixture.telegram.write("/call")
	eventually(t, time.Second, "the usage", func() bool { return fixture.telegram.said("用法：/call 号码") })
	// A bare number is not dialed on a guess: the command is suggested.
	fixture.telegram.write("13800138000")
	eventually(t, time.Second, "the suggestion", func() bool { return fixture.telegram.said("请发送 /call 13800138000") })
	fixture.telegram.write("+81 90-1234-5678")
	eventually(t, time.Second, "the suggestion for a + number", func() bool { return fixture.telegram.said("请发送 /call +819012345678") })
	if fixture.telegram.callCount() != 0 {
		t.Fatal("a bare number placed a call")
	}

	// A device that cannot dial is reported before Telegram rings.
	fixture.mu.Lock()
	fixture.prepare = func(string) error { return errors.New("飞行模式已开启，无法拨号") }
	fixture.mu.Unlock()
	fixture.telegram.write("/call 10086")
	if last := fixture.lastOutcome(t, ResultDialFailed); !strings.Contains(last.Detail, "飞行模式") {
		t.Fatalf("unprepared result = %+v", last)
	}
	if fixture.telegram.callCount() != 0 {
		t.Fatal("Telegram rang for a device that cannot dial")
	}
	fixture.mu.Lock()
	fixture.prepare = nil
	fixture.mu.Unlock()

	// One call at a time, in both directions.
	call := fixture.ask(t, "/call +8613800138000")
	fixture.telegram.write("/call 10010")
	eventually(t, time.Second, "the busy notice", func() bool { return fixture.telegram.said("当前有通话在进行") })
	second, err := fixture.gateway.Start(simcall.Request{DeviceID: "dev-2", Caller: "10010"})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, time.Second, "the notice about the caller", func() bool {
		return fixture.telegram.said("另有来电 10010") && fixture.telegram.said("当前正在拨打 +8613800138000")
	})
	if fixture.telegram.callCount() != 1 {
		t.Fatalf("Telegram calls placed = %d, want 1", fixture.telegram.callCount())
	}
	_ = fixture.gateway.RemoteHangup(second.CallID)
	call.end(OutcomeDeclined, nil)
	fixture.lastOutcome(t, ResultDeclined)

	// The other way round: no dialing while a call is being forwarded.
	_, forwarded := fixture.ring(t, simcall.Request{Caller: "10000"})
	fixture.telegram.mu.Lock()
	fixture.telegram.texts = nil
	fixture.telegram.mu.Unlock()
	fixture.telegram.write("/call 10010")
	eventually(t, time.Second, "the busy notice during a forward", func() bool { return fixture.telegram.said("当前有通话在进行") })
	forwarded.end(OutcomeDeclined, nil)
	fixture.lastOutcome(t, ResultDeclined)
}

func TestDialUsesTheConfiguredDeviceAndReportsADialFailure(t *testing.T) {
	fixture := newDialFixture(t)
	fixture.mu.Lock()
	fixture.config.DialDevice = "dev-1"
	fixture.mu.Unlock()
	// The test gateway has no backend for real devices, so the dial fails:
	// Telegram, already answered, is hung up and told why.
	call := fixture.ask(t, "/call 10086")
	eventually(t, time.Second, "the device in the announcement", func() bool { return fixture.telegram.said("准备拨打 10086（主卡）") })
	close(call.answered)
	select {
	case <-call.hungUp:
	case <-time.After(2 * time.Second):
		t.Fatal("the Telegram call stayed up after the dial failed")
	}
	if last := fixture.lastOutcome(t, ResultDialFailed); last.DeviceID != "dev-1" || last.Detail == "" {
		t.Fatalf("dial failure result = %+v", last)
	}
	eventually(t, time.Second, "the failure notice", func() bool { return fixture.telegram.said("拨打 10086（主卡） 失败") })
}
