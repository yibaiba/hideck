package tgcall

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gotdlog "github.com/gotd/log"
	"github.com/gotd/log/logslog"
	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/dcs"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/yibaiba/hideck/internal/global"
	"github.com/yibaiba/hideck/internal/tgcall/calls"
	"github.com/yibaiba/hideck/pkg/logger"
	"golang.org/x/net/proxy"
)

// AuthState is where the Telegram account stands.
type AuthState string

const (
	// AuthUnconfigured means api_id and api_hash are not set.
	AuthUnconfigured AuthState = "unconfigured"
	// AuthConnecting means the connection to Telegram is being made.
	AuthConnecting AuthState = "connecting"
	// AuthError means Telegram cannot be reached; it is retried.
	AuthError AuthState = "error"
	// AuthLoggedOut means the connection is up and nobody is signed in.
	AuthLoggedOut AuthState = "logged_out"
	// AuthWaitCode means a login code was sent and is awaited.
	AuthWaitCode AuthState = "wait_code"
	// AuthWaitEmailCode means a login code was sent by e-mail.
	AuthWaitEmailCode AuthState = "wait_email_code"
	// AuthWaitPassword means the two-step verification password is awaited.
	AuthWaitPassword AuthState = "wait_password"
	// AuthReady means the account is signed in.
	AuthReady AuthState = "ready"
)

const (
	connectTimeout      = 45 * time.Second
	keepAliveInterval   = 90 * time.Second
	statusRetryInterval = 20 * time.Second
	rpcTimeout          = 30 * time.Second
)

// UserInfo describes a Telegram user.
type UserInfo struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Username string `json:"username,omitempty"`
	Phone    string `json:"phone,omitempty"`
}

// TargetStatus says whether the configured contact was found.
type TargetStatus struct {
	Input    string    `json:"input"`
	Resolved bool      `json:"resolved"`
	User     *UserInfo `json:"user,omitempty"`
	Error    string    `json:"error,omitempty"`
}

// AccountStatus is the state of the Telegram account for the settings page.
type AccountStatus struct {
	State AuthState `json:"state"`
	Error string    `json:"error,omitempty"`
	Self  *UserInfo `json:"self,omitempty"`
	// LoginPhone, CodeDelivery, CodeLength and PasswordHint describe a login
	// in progress.
	LoginPhone   string       `json:"login_phone,omitempty"`
	CodeDelivery string       `json:"code_delivery,omitempty"`
	CodeLength   int          `json:"code_length,omitempty"`
	PasswordHint string       `json:"password_hint,omitempty"`
	Target       TargetStatus `json:"target"`
}

type accountSettings struct {
	apiID       int
	apiHash     string
	proxy       string
	sessionFile string
	udpPort     int
}

type resolvedPeer struct {
	Target     string   `json:"target"`
	UserID     int64    `json:"user_id"`
	AccessHash int64    `json:"access_hash"`
	Info       UserInfo `json:"info"`
}

// Account is the Telegram user account the forwarder calls from.
type Account struct {
	// lifecycle serialises connection restarts; mu guards the fields.
	lifecycle sync.Mutex

	mu         sync.Mutex
	settings   accountSettings
	target     string
	configured bool
	closed     bool
	generation uint64 // counts restarts, so a superseded one does nothing
	cancel     context.CancelFunc
	done       chan struct{}

	client *telegram.Client
	api    *tg.Client
	calls  *calls.Client

	state    AuthState
	stateErr string
	self     *UserInfo

	login        *auth.Session
	loginPhone   string
	codeDelivery string
	codeLength   int
	passwordHint string

	peer      *resolvedPeer
	peerErr   string
	resolving bool
	seen      map[int64]int64 // user ID -> access hash, from the updates
	active    *accountCall

	loginMu     sync.Mutex
	textHandler atomic.Pointer[func(string)]
}

// NewAccount returns an account that is not connected yet.
func NewAccount() *Account {
	return &Account{state: AuthUnconfigured, seen: make(map[int64]int64)}
}

// Configure applies the configuration. Changing the application, the proxy,
// the session file or the media port reconnects; changing only the contact
// looks the new contact up.
func (a *Account) Configure(config Config) {
	config = config.Normalized()
	next := accountSettings{
		apiID: config.APIID, apiHash: config.APIHash, proxy: config.Proxy,
		sessionFile: config.SessionFile, udpPort: config.MediaPort,
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	reconnect := next != a.settings || !a.configured
	targetChanged := config.Target != a.target
	a.settings, a.target, a.configured = next, config.Target, true
	if targetChanged {
		a.peer, a.peerErr = nil, ""
	}
	var generation uint64
	if reconnect {
		a.generation++
		generation = a.generation
	}
	a.mu.Unlock()

	if reconnect {
		// The page that saved the settings reads the state right away.
		if config.HasCredentials() {
			a.setState(AuthConnecting, "")
		} else {
			a.setState(AuthUnconfigured, "")
		}
		// Dropping a connection that is still being made can take seconds;
		// saving the settings must not wait for it.
		go a.restart(generation, next)
		return
	}
	if targetChanged {
		go a.resolveTarget()
	}
}

// restart replaces the connection with one for settings, unless a later
// change of the settings has superseded this one.
func (a *Account) restart(generation uint64, settings accountSettings) {
	a.lifecycle.Lock()
	defer a.lifecycle.Unlock()
	a.mu.Lock()
	stale := generation != a.generation || a.closed
	a.mu.Unlock()
	if stale {
		return
	}
	a.stop()
	if settings.apiID <= 0 || settings.apiHash == "" {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	a.mu.Lock()
	a.cancel, a.done = cancel, done
	a.mu.Unlock()
	go a.run(ctx, settings, done)
}

// Close disconnects from Telegram for good.
func (a *Account) Close() {
	a.mu.Lock()
	a.closed = true
	a.generation++
	a.mu.Unlock()
	a.lifecycle.Lock()
	defer a.lifecycle.Unlock()
	a.stop()
}

// stop ends the running connection and waits for it. The caller holds
// a.lifecycle.
func (a *Account) stop() {
	a.mu.Lock()
	cancel, done, active := a.cancel, a.done, a.active
	a.cancel, a.done = nil, nil
	a.mu.Unlock()
	if active != nil {
		active.Hangup()
	}
	if cancel == nil {
		return
	}
	cancel()
	<-done
}

// Status reports the account for the settings page.
func (a *Account) Status() AccountStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	status := AccountStatus{
		State: a.state, Error: a.stateErr, LoginPhone: a.loginPhone,
		CodeDelivery: a.codeDelivery, CodeLength: a.codeLength, PasswordHint: a.passwordHint,
		Target: TargetStatus{Input: a.target, Error: a.peerErr},
	}
	if a.self != nil {
		self := *a.self
		status.Self = &self
	}
	if a.peer != nil {
		info := a.peer.Info
		status.Target.Resolved, status.Target.User = true, &info
	}
	return status
}

func (a *Account) setState(state AuthState, message string) {
	a.mu.Lock()
	a.state, a.stateErr = state, message
	if state != AuthWaitCode && state != AuthWaitEmailCode && state != AuthWaitPassword {
		a.login, a.loginPhone, a.codeDelivery, a.codeLength, a.passwordHint = nil, "", "", 0, ""
	}
	if state != AuthReady {
		a.self = nil
	}
	a.mu.Unlock()
}

// run keeps one connection to Telegram alive until ctx is done.
func (a *Account) run(ctx context.Context, settings accountSettings, done chan struct{}) {
	defer close(done)
	backoff := 5 * time.Second
	failed := false
	for ctx.Err() == nil {
		// While it keeps failing, the reason stays on the settings page.
		if !failed {
			a.setState(AuthConnecting, "")
		}
		client, err := a.connect(ctx, settings)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			logger.Warn("Telegram 通话账号连接失败", "err", err.Error())
			a.setState(AuthError, describeError(err))
			failed = true
			sleep(ctx, backoff)
			backoff = min(backoff*2, time.Minute)
			continue
		}
		backoff, failed = 5*time.Second, false
		a.serve(ctx, client)
		a.detach()
		_ = client.Close()
		sleep(ctx, 3*time.Second)
	}
}

func sleep(ctx context.Context, duration time.Duration) {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

func (a *Account) connect(ctx context.Context, settings accountSettings) (*telegram.Client, error) {
	if err := os.MkdirAll(filepath.Dir(settings.sessionFile), 0o700); err != nil {
		return nil, fmt.Errorf("创建 Telegram 会话目录失败: %w", err)
	}
	dispatcher := tg.NewUpdateDispatcher()
	options := telegram.Options{
		SessionStorage: &session.FileStorage{Path: settings.sessionFile},
		UpdateHandler: telegram.UpdateHandlerFunc(func(ctx context.Context, updates tg.UpdatesClass) error {
			return a.handleUpdates(ctx, dispatcher, updates)
		}),
		Device: telegram.DeviceConfig{
			DeviceModel: "HiDeck", SystemVersion: runtime.GOOS + "/" + runtime.GOARCH,
			AppVersion: appVersion(), SystemLangCode: "en", LangCode: "en",
		},
		// The MTProto client reports every reconnect attempt as a warning
		// with a stack trace; the state above already says what matters.
		Logger: leveled{inner: logslog.New(slog.Default()), min: gotdlog.LevelError},
		// Losing the login is not fatal: the connection stays up so the
		// user can sign in again from the settings page.
		OnAuthLost: func(context.Context, error) error {
			logger.Warn("Telegram 通话账号的登录已失效，需要重新登录")
			a.setState(AuthLoggedOut, "登录已失效，请重新登录")
			return nil
		},
	}
	if settings.proxy != "" {
		dial, err := proxyDialer(settings.proxy)
		if err != nil {
			return nil, err
		}
		options.Resolver = dcs.Plain(dcs.PlainOptions{Dial: dial})
	}
	client := telegram.NewClient(settings.apiID, settings.apiHash, options)
	callClient := calls.NewClient(client.API(), calls.Options{
		Logger: logslog.New(slog.Default()), UDPPort: settings.udpPort,
	})
	callClient.Register(dispatcher)
	dispatcher.OnNewMessage(func(_ context.Context, entities tg.Entities, update *tg.UpdateNewMessage) error {
		a.handleNewMessage(entities, update)
		return nil
	})

	startCtx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	if err := client.Start(startCtx, telegram.WithLifetime(ctx)); err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.client, a.api, a.calls = client, client.API(), callClient
	a.mu.Unlock()
	return client, nil
}

func appVersion() string {
	if version := strings.TrimSpace(global.Version); version != "" {
		return version
	}
	return "dev"
}

// serve runs while the connection lives: it finds out who is signed in, then
// keeps the update stream awake.
func (a *Account) serve(ctx context.Context, client *telegram.Client) {
	known := a.checkAuthorization(ctx, client)
	keepAlive := time.NewTicker(keepAliveInterval)
	defer keepAlive.Stop()
	retry := time.NewTicker(statusRetryInterval)
	defer retry.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-client.Done():
			logger.Warn("Telegram 通话账号的连接已停止，稍后重连")
			return
		case <-retry.C:
			// The first answer may have failed on a network hiccup.
			if !known {
				known = a.checkAuthorization(ctx, client)
			}
		case <-keepAlive.C:
			a.keepAlive(ctx)
		}
	}
}

// checkAuthorization asks Telegram who is signed in. It reports false when
// the question could not be answered.
func (a *Account) checkAuthorization(ctx context.Context, client *telegram.Client) bool {
	statusCtx, cancel := context.WithTimeout(ctx, rpcTimeout)
	defer cancel()
	status, err := client.Auth().Status(statusCtx)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			logger.Warn("查询 Telegram 登录状态失败", "err", err.Error())
			a.setState(AuthError, describeError(err))
		}
		return false
	case status.Authorized:
		a.signedIn(status.User)
	default:
		a.setState(AuthLoggedOut, "")
	}
	return true
}

// keepAlive asks for the update state. Telegram sends updates to a session
// that shows interest in them, and a reconnect can silently end that.
func (a *Account) keepAlive(ctx context.Context) {
	a.mu.Lock()
	api, ready := a.api, a.state == AuthReady
	a.mu.Unlock()
	if api == nil || !ready {
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, rpcTimeout)
	defer cancel()
	if _, err := api.UpdatesGetState(callCtx); err != nil && ctx.Err() == nil {
		logger.Debug("Telegram 通话账号保活失败", "err", err)
	}
}

func (a *Account) detach() {
	a.mu.Lock()
	active := a.active
	a.client, a.api, a.calls, a.active = nil, nil, nil, nil
	a.mu.Unlock()
	if active != nil {
		active.fail(errors.New("与 Telegram 的连接中断"))
	}
}

func (a *Account) signedIn(user *tg.User) {
	info := userInfo(user)
	a.mu.Lock()
	a.state, a.stateErr, a.self = AuthReady, "", &info
	a.login, a.loginPhone, a.codeDelivery, a.codeLength, a.passwordHint = nil, "", "", 0, ""
	a.remember(user)
	a.mu.Unlock()
	logger.Info("Telegram 通话账号已登录", "user_id", info.ID, "name", info.Name)
	a.keepAlive(context.Background())
	go a.resolveTarget()
}

func userInfo(user *tg.User) UserInfo {
	if user == nil {
		return UserInfo{}
	}
	name := strings.TrimSpace(user.FirstName + " " + user.LastName)
	if name == "" {
		name = user.Username
	}
	return UserInfo{ID: user.ID, Name: name, Username: user.Username, Phone: user.Phone}
}

// remember keeps the access hash of a user seen in an update. The caller
// holds a.mu.
func (a *Account) remember(user *tg.User) {
	if user != nil && !user.Min && user.AccessHash != 0 {
		a.seen[user.ID] = user.AccessHash
	}
}

func (a *Account) handleUpdates(ctx context.Context, dispatcher tg.UpdateDispatcher, updates tg.UpdatesClass) error {
	switch update := updates.(type) {
	case *tg.UpdateShortMessage:
		// A plain private message arrives in this short form, which the
		// dispatcher does not unpack.
		if !update.Out {
			a.receiveText(update.UserID, update.Message)
		}
		return nil
	case *tg.Updates:
		a.rememberAll(update.Users)
	case *tg.UpdatesCombined:
		a.rememberAll(update.Users)
	}
	return dispatcher.Handle(ctx, updates)
}

func (a *Account) rememberAll(users []tg.UserClass) {
	a.mu.Lock()
	for _, entry := range users {
		if user, ok := entry.(*tg.User); ok {
			a.remember(user)
		}
	}
	a.mu.Unlock()
}

func (a *Account) handleNewMessage(entities tg.Entities, update *tg.UpdateNewMessage) {
	message, ok := update.Message.(*tg.Message)
	if !ok || message.Out {
		return
	}
	peer, ok := message.PeerID.(*tg.PeerUser)
	if !ok {
		return // only private chats control a call
	}
	a.mu.Lock()
	for _, user := range entities.Users {
		a.remember(user)
	}
	a.mu.Unlock()
	a.receiveText(peer.UserID, message.Message)
}

// receiveText passes a private message on if it is from the contact. Anyone
// else is ignored: only the contact may steer a call.
func (a *Account) receiveText(userID int64, text string) {
	a.mu.Lock()
	peer, raw, ready := a.peer, a.target, a.state == AuthReady
	a.mu.Unlock()
	if peer == nil {
		// A contact set by numeric ID becomes reachable once they write:
		// their message brings the access hash a call needs.
		if parsed, err := parseTarget(raw); ready && err == nil && parsed.kind == targetUserID && parsed.userID == userID {
			go a.resolveTarget()
		}
		return
	}
	if peer.UserID != userID {
		return
	}
	if handler := a.textHandler.Load(); handler != nil {
		(*handler)(text)
	}
}

// SetTextHandler installs the receiver of the contact's chat messages.
func (a *Account) SetTextHandler(handler func(text string)) {
	if handler == nil {
		a.textHandler.Store(nil)
		return
	}
	a.textHandler.Store(&handler)
}

// SendText sends a chat message to the contact.
func (a *Account) SendText(ctx context.Context, text string) error {
	a.mu.Lock()
	api, peer, ready := a.api, a.peer, a.state == AuthReady
	a.mu.Unlock()
	if api == nil || peer == nil || !ready {
		return ErrNotReady
	}
	ctx, cancel := context.WithTimeout(ctx, rpcTimeout)
	defer cancel()
	_, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
		Peer:      &tg.InputPeerUser{UserID: peer.UserID, AccessHash: peer.AccessHash},
		Message:   text,
		RandomID:  randomID(),
		NoWebpage: true,
	})
	if err != nil {
		return errors.New(describeError(err))
	}
	return nil
}

func randomID() int64 {
	var buffer [8]byte
	_, _ = rand.Read(buffer[:])
	return int64(binary.LittleEndian.Uint64(buffer[:]))
}

// LoginStart asks Telegram to send a login code for the phone number.
func (a *Account) LoginStart(ctx context.Context, phone string) (AccountStatus, error) {
	phone = strings.NewReplacer(" ", "", "-", "", "(", "", ")", "").Replace(strings.TrimSpace(phone))
	if !strings.HasPrefix(phone, "+") || !allDigits(phone[1:]) || len(phone) < 7 {
		return a.Status(), errors.New("请填写带国家码的手机号，例如 +8613800138000")
	}
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	a.mu.Lock()
	client, state := a.client, a.state
	a.mu.Unlock()
	switch {
	case client == nil:
		return a.Status(), errors.New("尚未连接到 Telegram，请先保存 api_id 和 api_hash，并确认网络或代理可用")
	case state == AuthReady:
		return a.Status(), errors.New("已登录；如需更换账号请先退出登录")
	}
	login := auth.NewSession(client.Auth(), phone, auth.SessionOptions{})
	next, err := login.Start(ctx)
	if err != nil {
		return a.Status(), errors.New(describeError(err))
	}
	return a.applyLoginState(login, phone, next)
}

// LoginCode submits the login code that Telegram sent.
func (a *Account) LoginCode(ctx context.Context, code string) (AccountStatus, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return a.Status(), errors.New("请填写验证码")
	}
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	a.mu.Lock()
	login, phone, state := a.login, a.loginPhone, a.state
	a.mu.Unlock()
	if login == nil {
		return a.Status(), errors.New("没有进行中的登录，请重新获取验证码")
	}
	var next auth.State
	var err error
	if state == AuthWaitEmailCode {
		next, err = login.EmailCode(ctx, code)
	} else {
		next, err = login.Code(ctx, code)
	}
	if err != nil {
		return a.Status(), errors.New(describeError(err))
	}
	return a.applyLoginState(login, phone, next)
}

// LoginPassword submits the two-step verification password.
func (a *Account) LoginPassword(ctx context.Context, password string) (AccountStatus, error) {
	if password == "" {
		return a.Status(), errors.New("请填写两步验证密码")
	}
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	a.mu.Lock()
	login, phone := a.login, a.loginPhone
	a.mu.Unlock()
	if login == nil {
		return a.Status(), errors.New("没有进行中的登录，请重新获取验证码")
	}
	next, err := login.Password(ctx, auth.PasswordHashFor([]byte(password)))
	if err != nil {
		return a.Status(), errors.New(describeError(err))
	}
	return a.applyLoginState(login, phone, next)
}

// LoginCancel abandons a login in progress.
func (a *Account) LoginCancel() AccountStatus {
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	a.mu.Lock()
	waiting := a.state == AuthWaitCode || a.state == AuthWaitEmailCode || a.state == AuthWaitPassword
	a.mu.Unlock()
	if waiting {
		a.setState(AuthLoggedOut, "")
	}
	return a.Status()
}

func (a *Account) applyLoginState(login *auth.Session, phone string, next auth.State) (AccountStatus, error) {
	switch state := next.(type) {
	case auth.Ready:
		user, ok := state.Authorization.User.(*tg.User)
		if !ok {
			return a.Status(), errors.New("Telegram 返回了无法识别的账号信息")
		}
		a.signedIn(user)
	case auth.WaitCode:
		delivery, length := codeDelivery(state.Type)
		a.mu.Lock()
		a.state, a.stateErr, a.login, a.loginPhone = AuthWaitCode, "", login, phone
		a.codeDelivery, a.codeLength, a.passwordHint = delivery, length, ""
		a.mu.Unlock()
	case auth.WaitEmailCode:
		a.mu.Lock()
		a.state, a.stateErr, a.login, a.loginPhone = AuthWaitEmailCode, "", login, phone
		a.codeDelivery, a.codeLength, a.passwordHint = "email:"+state.Pattern, state.Length, ""
		a.mu.Unlock()
	case auth.WaitPassword:
		a.mu.Lock()
		a.state, a.stateErr, a.login, a.loginPhone = AuthWaitPassword, "", login, phone
		a.codeDelivery, a.codeLength, a.passwordHint = "", 0, state.Hint
		a.mu.Unlock()
	case auth.WaitRegistration:
		a.setState(AuthLoggedOut, "")
		return a.Status(), errors.New("该号码还没有注册 Telegram，请先用官方客户端注册")
	case auth.WaitEmailAddress:
		a.setState(AuthLoggedOut, "")
		return a.Status(), errors.New("Telegram 要求先为该账号绑定邮箱，请先在官方客户端完成")
	case auth.WaitPayment:
		a.setState(AuthLoggedOut, "")
		return a.Status(), errors.New("Telegram 要求付费才发送验证码，请改用已登录官方客户端的账号（验证码会发到客户端）")
	default:
		a.setState(AuthLoggedOut, "")
		return a.Status(), fmt.Errorf("暂不支持的登录步骤 %T", next)
	}
	return a.Status(), nil
}

func codeDelivery(kind tg.AuthSentCodeTypeClass) (string, int) {
	switch sent := kind.(type) {
	case *tg.AuthSentCodeTypeApp:
		return "app", sent.Length
	case *tg.AuthSentCodeTypeSMS:
		return "sms", sent.Length
	case *tg.AuthSentCodeTypeCall:
		return "call", sent.Length
	case *tg.AuthSentCodeTypeFragmentSMS:
		return "fragment", sent.Length
	default:
		return "other", 0
	}
}

// Logout signs the account out and removes the stored session.
func (a *Account) Logout(ctx context.Context) error {
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	a.mu.Lock()
	client, active, sessionFile := a.client, a.active, a.settings.sessionFile
	a.peer, a.peerErr = nil, ""
	a.mu.Unlock()
	if active != nil {
		active.Hangup()
	}
	var err error
	if client != nil {
		// Signing out also wipes the stored session, whatever Telegram answers.
		ctx, cancel := context.WithTimeout(ctx, rpcTimeout)
		_, err = client.LogOut(ctx)
		cancel()
	} else {
		err = a.forgetSession()
	}
	if sessionFile != "" {
		_ = os.Remove(peerCachePath(sessionFile))
	}
	a.setState(AuthLoggedOut, "")
	if err != nil {
		return errors.New(describeError(err))
	}
	return nil
}

// forgetSession removes the stored login while there is no connection to sign
// out on, then connects again without it. Otherwise the next connection would
// load the session and be signed in again. The login stays valid on
// Telegram's side, which the returned error says.
func (a *Account) forgetSession() error {
	a.mu.Lock()
	a.generation++
	generation, settings := a.generation, a.settings
	a.mu.Unlock()
	a.lifecycle.Lock()
	// A connection being made may store the session again: stop it first.
	a.stop()
	removeErr := os.Remove(settings.sessionFile)
	a.lifecycle.Unlock()
	go a.restart(generation, settings)
	if removeErr != nil && !os.IsNotExist(removeErr) {
		return fmt.Errorf("删除本机登录会话失败: %w", removeErr)
	}
	return errors.New("未连上 Telegram，只删除了本机的登录会话；该登录在 Telegram 上仍然有效，可在官方客户端的 设置 → 设备 中结束它")
}

// resolveTarget finds the contact the configuration names.
func (a *Account) resolveTarget() {
	a.mu.Lock()
	raw, api, sessionFile := a.target, a.api, a.settings.sessionFile
	if a.state != AuthReady || api == nil || raw == "" || a.resolving {
		if raw == "" {
			a.peer, a.peerErr = nil, ""
		}
		a.mu.Unlock()
		return
	}
	a.resolving = true
	a.mu.Unlock()

	peer, err := a.lookupTarget(api, raw, sessionFile)
	a.mu.Lock()
	a.resolving = false
	if a.target == raw { // the contact may have been changed meanwhile
		if err != nil {
			a.peer, a.peerErr = nil, err.Error()
		} else {
			a.peer, a.peerErr = peer, ""
		}
	}
	changed := a.target != raw
	a.mu.Unlock()
	if err != nil {
		logger.Warn("Telegram 通话接听人解析失败", "err", err)
	} else {
		logger.Info("Telegram 通话接听人已就绪", "user_id", peer.UserID)
		storePeer(sessionFile, peer)
	}
	if changed {
		a.resolveTarget()
	}
}

func (a *Account) lookupTarget(api *tg.Client, raw, sessionFile string) (*resolvedPeer, error) {
	parsed, err := parseTarget(raw)
	if err != nil {
		return nil, err
	}
	// Looking a username up is rate limited hard, so a stored answer for
	// the same contact is used first.
	if cached := loadPeer(sessionFile); cached != nil && cached.Target == raw {
		return cached, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), rpcTimeout)
	defer cancel()
	var user *tg.User
	switch parsed.kind {
	case targetUsername:
		found, err := api.ContactsResolveUsername(ctx, &tg.ContactsResolveUsernameRequest{Username: parsed.username})
		if err != nil {
			return nil, errors.New(describeError(err))
		}
		user = firstUser(found)
	case targetPhone:
		found, err := api.ContactsResolvePhone(ctx, parsed.phone)
		if err != nil {
			return nil, errors.New(describeError(err))
		}
		user = firstUser(found)
	case targetUserID:
		user = a.lookupUserID(ctx, api, parsed.userID)
	}
	if user == nil {
		if parsed.kind == targetUserID {
			return nil, errors.New("按数字 ID 找不到该用户：请让对方先给这个账号发一条消息，或改填 @用户名 / 手机号")
		}
		return nil, errors.New("没有找到这个 Telegram 用户")
	}
	if user.Bot {
		return nil, errors.New("接听人不能是机器人账号")
	}
	a.mu.Lock()
	selfID := int64(0)
	if a.self != nil {
		selfID = a.self.ID
	}
	a.mu.Unlock()
	if user.ID == selfID {
		return nil, errors.New("接听人不能是登录的账号本身：Telegram 不能给自己打电话，需要另一个账号来呼叫你")
	}
	return &resolvedPeer{Target: raw, UserID: user.ID, AccessHash: user.AccessHash, Info: userInfo(user)}, nil
}

func (a *Account) lookupUserID(ctx context.Context, api *tg.Client, userID int64) *tg.User {
	a.mu.Lock()
	accessHash, known := a.seen[userID]
	a.mu.Unlock()
	if !known {
		if contacts, err := api.ContactsGetContacts(ctx, 0); err == nil {
			if list, ok := contacts.(*tg.ContactsContacts); ok {
				for _, entry := range list.Users {
					if user, ok := entry.(*tg.User); ok && user.ID == userID && !user.Min {
						return user
					}
				}
			}
		}
		return nil
	}
	users, err := api.UsersGetUsers(ctx, []tg.InputUserClass{&tg.InputUser{UserID: userID, AccessHash: accessHash}})
	if err != nil {
		return nil
	}
	for _, entry := range users {
		if user, ok := entry.(*tg.User); ok && user.ID == userID {
			return user
		}
	}
	return nil
}

func firstUser(found *tg.ContactsResolvedPeer) *tg.User {
	if found == nil {
		return nil
	}
	peer, ok := found.Peer.(*tg.PeerUser)
	if !ok {
		return nil
	}
	for _, entry := range found.Users {
		if user, ok := entry.(*tg.User); ok && user.ID == peer.UserID {
			return user
		}
	}
	return nil
}

func peerCachePath(sessionFile string) string {
	return filepath.Join(filepath.Dir(sessionFile), "contact.json")
}

func loadPeer(sessionFile string) *resolvedPeer {
	data, err := os.ReadFile(peerCachePath(sessionFile))
	if err != nil {
		return nil
	}
	var peer resolvedPeer
	if json.Unmarshal(data, &peer) != nil || peer.UserID == 0 || peer.AccessHash == 0 {
		return nil
	}
	return &peer
}

func storePeer(sessionFile string, peer *resolvedPeer) {
	data, err := json.Marshal(peer)
	if err != nil {
		return
	}
	if err := os.WriteFile(peerCachePath(sessionFile), data, 0o600); err != nil {
		logger.Warn("保存 Telegram 通话接听人缓存失败", "err", err)
	}
}

// Dial rings the contact.
func (a *Account) Dial(ctx context.Context) (Call, error) {
	a.mu.Lock()
	callClient, peer, ready := a.calls, a.peer, a.state == AuthReady
	if a.active != nil && !a.active.finished() {
		a.mu.Unlock()
		return nil, calls.ErrBusy
	}
	a.mu.Unlock()
	if callClient == nil || peer == nil || !ready {
		return nil, ErrNotReady
	}
	dialCtx, cancel := context.WithTimeout(ctx, rpcTimeout)
	defer cancel()
	call, err := callClient.Dial(dialCtx, &tg.InputUser{UserID: peer.UserID, AccessHash: peer.AccessHash})
	if err != nil {
		return nil, errors.New(describeError(err))
	}
	active, err := newAccountCall(call)
	if err != nil {
		_ = call.Discard(context.Background(), calls.EndFailed)
		return nil, err
	}
	a.mu.Lock()
	a.active = active
	a.mu.Unlock()
	go active.run()
	return active, nil
}

// proxyDialer returns a dial function that goes through a SOCKS5 proxy.
func proxyDialer(raw string) (dcs.DialFunc, error) {
	parsed, err := parseProxy(raw)
	if err != nil {
		return nil, err
	}
	var credentials *proxy.Auth
	if parsed.User != nil {
		password, _ := parsed.User.Password()
		credentials = &proxy.Auth{User: parsed.User.Username(), Password: password}
	}
	dialer, err := proxy.SOCKS5("tcp", parsed.Host, credentials, &net.Dialer{Timeout: 20 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("创建代理连接失败: %w", err)
	}
	contextDialer, ok := dialer.(proxy.ContextDialer)
	if !ok {
		return nil, errors.New("代理不支持带超时的连接")
	}
	return contextDialer.DialContext, nil
}

// leveled passes on only the records at or above a level. The MTProto client
// logs every request at debug level, which would drown the application log.
type leveled struct {
	inner gotdlog.Logger
	min   gotdlog.Level
}

func (l leveled) Enabled(ctx context.Context, level gotdlog.Level) bool {
	return level >= l.min && l.inner.Enabled(ctx, level)
}

func (l leveled) Log(ctx context.Context, level gotdlog.Level, message string, attrs ...gotdlog.Attr) {
	if level >= l.min {
		l.inner.Log(ctx, level, message, attrs...)
	}
}

// describeError turns a Telegram error into a message for the settings page.
func describeError(err error) string {
	if err == nil {
		return ""
	}
	if wait, ok := tgerr.AsFloodWait(err); ok {
		return fmt.Sprintf("Telegram 限制了操作频率，请在 %s 后重试", wait.Round(time.Second))
	}
	if rpcErr, ok := tgerr.As(err); ok {
		if message, known := telegramErrors[rpcErr.Type]; known {
			return message
		}
		return "Telegram 返回错误：" + rpcErr.Message
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "连接 Telegram 超时，请检查网络或代理"
	case errors.Is(err, calls.ErrBusy):
		return "已有一通 Telegram 通话在进行"
	case errors.Is(err, calls.ErrNoRelay):
		return "对方的隐私设置不允许点对点通话，而 Telegram 的专用中继暂不支持：请让对方在 设置 → 隐私与安全 → 通话 → 点对点 中允许这个账号"
	}
	return err.Error()
}

var telegramErrors = map[string]string{
	"API_ID_INVALID":               "api_id 或 api_hash 不正确",
	"API_ID_PUBLISHED_FLOOD":       "这个 api_id 被 Telegram 限制，请到 my.telegram.org 申请自己的",
	"PHONE_NUMBER_INVALID":         "手机号不正确",
	"PHONE_NUMBER_BANNED":          "这个手机号已被 Telegram 封禁",
	"PHONE_NUMBER_FLOOD":           "这个手机号请求验证码过于频繁，请稍后再试",
	"PHONE_NUMBER_UNOCCUPIED":      "该号码还没有注册 Telegram",
	"PHONE_CODE_INVALID":           "验证码不正确",
	"PHONE_CODE_EXPIRED":           "验证码已过期，请重新获取",
	"PHONE_CODE_EMPTY":             "请填写验证码",
	"PHONE_PASSWORD_FLOOD":         "尝试次数过多，请稍后再试",
	"PASSWORD_HASH_INVALID":        "两步验证密码不正确",
	"SESSION_PASSWORD_NEEDED":      "该账号开启了两步验证，需要输入密码",
	"EMAIL_VERIFY_EXPIRED":         "邮箱验证码已过期，请重新获取",
	"CODE_INVALID":                 "验证码不正确",
	"AUTH_KEY_UNREGISTERED":        "登录已失效，请重新登录",
	"SESSION_REVOKED":              "登录已被其他设备终止，请重新登录",
	"USER_DEACTIVATED":             "该 Telegram 账号已被停用",
	"USER_DEACTIVATED_BAN":         "该 Telegram 账号已被封禁",
	"USERNAME_NOT_OCCUPIED":        "没有这个用户名",
	"USERNAME_INVALID":             "用户名不合法",
	"PHONE_NOT_OCCUPIED":           "这个手机号没有对应的 Telegram 用户，或对方不允许通过手机号找到自己",
	"USER_PRIVACY_RESTRICTED":      "对方的隐私设置不允许这个账号给他打电话：请在 设置 → 隐私与安全 → 通话 中允许，或互相加为联系人",
	"USER_IS_BLOCKED":              "对方已屏蔽这个账号",
	"USER_ID_INVALID":              "接听人无效",
	"PEER_ID_INVALID":              "接听人无效，请让对方先给这个账号发一条消息",
	"INPUT_USER_DEACTIVATED":       "接听人的账号已被停用",
	"PARTICIPANT_VERSION_OUTDATED": "对方的 Telegram 版本过旧，不支持通话",
	"CALL_PROTOCOL_FLAGS_INVALID":  "Telegram 拒绝了通话协议参数",
	"CALL_ALREADY_DECLINED":        "通话已被拒接",
	"CALL_ALREADY_ACCEPTED":        "通话已在其他设备接听",
	"CALL_PEER_INVALID":            "通话已失效",
	"FROZEN_METHOD_INVALID":        "该 Telegram 账号被冻结，暂时不能使用",
}
