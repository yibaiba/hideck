// Package tgcall forwards inbound cellular calls to a Telegram contact as a
// Telegram voice call. Picking the call up on Telegram answers the cellular
// call, declining or hanging up ends it, and digits sent as chat messages are
// played to the caller as DTMF.
//
// It also dials out: the contact names a number in the chat, the account
// calls them on Telegram, and picking that call up places the cellular call.
// Declining it, or not answering, cancels the call.
//
// Telegram does not let bots place calls, so the forwarder signs in as a
// regular user account (MTProto) and calls the contact from that account.
package tgcall

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/yibaiba/hideck/internal/simcall"
)

const (
	// BridgeOwner names the forwarder as the controller of the calls it answers.
	BridgeOwner = "hideck-telegram-call"

	DefaultRingSeconds  = 45
	minRingSeconds      = 10
	maxRingSeconds      = 90
	DefaultSessionFile  = "data/telegram-call/session.json"
	mediaConnectTimeout = 25 * time.Second
	digitGap            = 220 * time.Millisecond
	pauseDuration       = time.Second
	maxDigitsPerMessage = 64
)

// Config is the user-facing configuration of the forwarder.
type Config struct {
	Enabled bool
	// APIID and APIHash identify the Telegram application, from my.telegram.org.
	APIID   int
	APIHash string
	// Target is who gets called: "@username", "+8613800138000" or a numeric
	// user ID the account has talked to.
	Target string
	// Proxy is an optional SOCKS5 proxy for the Telegram connection, for
	// example "socks5://user:pass@127.0.0.1:1080".
	Proxy string
	// Devices limits forwarding to these device IDs. Empty forwards every
	// device. Simulated calls are always forwarded.
	Devices []string
	// RingSeconds is how long Telegram rings before the forwarder gives up
	// and leaves the cellular call to the web page and auto-answer.
	RingSeconds int
	// SessionFile stores the Telegram login. It is as sensitive as a password.
	SessionFile string
	// MediaPort pins the UDP port of the call audio, so it can be forwarded
	// on a router. Zero lets the system choose.
	MediaPort int
	// DialEnabled lets the contact place calls from the chat with
	// "/call <number>".
	DialEnabled bool
	// DialDevice is the device those calls are dialed on. The simulated
	// device (simcall.DefaultDeviceID) reaches a simulated far end and no
	// real phone; it needs SimulationEnabled.
	DialDevice string
	// SimulationEnabled allows simulated calls: ringing one from the
	// settings page or the API, and dialing on the simulated device. They are
	// for trying the call paths without a baseband module.
	SimulationEnabled bool
}

// Normalized returns the configuration with defaults applied and input trimmed.
func (c Config) Normalized() Config {
	c.APIHash = strings.TrimSpace(c.APIHash)
	c.Target = strings.TrimSpace(c.Target)
	c.Proxy = strings.TrimSpace(c.Proxy)
	c.SessionFile = strings.TrimSpace(c.SessionFile)
	c.DialDevice = strings.TrimSpace(c.DialDevice)
	if c.SessionFile == "" {
		c.SessionFile = DefaultSessionFile
	}
	if c.RingSeconds == 0 {
		c.RingSeconds = DefaultRingSeconds
	}
	devices := make([]string, 0, len(c.Devices))
	seen := make(map[string]struct{}, len(c.Devices))
	for _, device := range c.Devices {
		device = strings.TrimSpace(device)
		if _, duplicate := seen[device]; device == "" || duplicate {
			continue
		}
		seen[device] = struct{}{}
		devices = append(devices, device)
	}
	c.Devices = devices
	return c
}

// Validate reports the first reason the configuration cannot be used. With
// forwarding and dialing both off it may be saved half-filled, but what is
// filled in must be well formed.
func (c Config) Validate() error {
	c = c.Normalized()
	if c.APIID < 0 {
		return errors.New("api_id 不能为负数")
	}
	if c.RingSeconds < minRingSeconds || c.RingSeconds > maxRingSeconds {
		return fmt.Errorf("Telegram 响铃时长需在 %d 到 %d 秒之间", minRingSeconds, maxRingSeconds)
	}
	if c.MediaPort != 0 && (c.MediaPort < 1024 || c.MediaPort > 65535) {
		return errors.New("通话音频端口需在 1024 到 65535 之间，或留 0 由系统选择")
	}
	if c.Proxy != "" {
		if _, err := parseProxy(c.Proxy); err != nil {
			return err
		}
	}
	if c.Target != "" {
		if _, err := parseTarget(c.Target); err != nil {
			return err
		}
	}
	if !c.Enabled && !c.DialEnabled {
		return nil
	}
	if !c.HasCredentials() {
		return errors.New("启用前需要填写 api_id 和 api_hash")
	}
	if c.Target == "" {
		return errors.New("启用前需要填写接听人")
	}
	if c.DialEnabled {
		switch c.DialDevice {
		case "":
			return errors.New("开启外拨前需要选择外拨使用的设备")
		case simcall.DefaultDeviceID:
			if !c.SimulationEnabled {
				return errors.New("外拨使用模拟设备前需要先开启模拟通话")
			}
		}
	}
	return nil
}

// HasCredentials reports whether the Telegram application is configured, which
// is what signing in needs.
func (c Config) HasCredentials() bool {
	return c.APIID > 0 && strings.TrimSpace(c.APIHash) != ""
}

// Forwards reports whether a call on deviceID is to be forwarded.
func (c Config) Forwards(deviceID string, simulated bool) bool {
	if !c.Enabled {
		return false
	}
	if simulated || len(c.Devices) == 0 {
		return true
	}
	for _, device := range c.Devices {
		if device == deviceID {
			return true
		}
	}
	return false
}

func (c Config) ringTimeout() time.Duration {
	return time.Duration(c.Normalized().RingSeconds) * time.Second
}

type targetKind int

const (
	targetUsername targetKind = iota + 1
	targetPhone
	targetUserID
)

type target struct {
	kind     targetKind
	username string
	phone    string
	userID   int64
}

func parseTarget(raw string) (target, error) {
	raw = strings.TrimSpace(raw)
	switch {
	case raw == "":
		return target{}, errors.New("接听人不能为空")
	case strings.HasPrefix(raw, "@"), strings.HasPrefix(strings.ToLower(raw), "https://t.me/"), strings.HasPrefix(strings.ToLower(raw), "t.me/"):
		username := raw
		for _, prefix := range []string{"https://t.me/", "t.me/", "@"} {
			if len(username) >= len(prefix) && strings.EqualFold(username[:len(prefix)], prefix) {
				username = username[len(prefix):]
			}
		}
		if !validUsername(username) {
			return target{}, fmt.Errorf("接听人用户名 %q 不合法", raw)
		}
		return target{kind: targetUsername, username: username}, nil
	case strings.HasPrefix(raw, "+"):
		digits := strings.NewReplacer(" ", "", "-", "", "(", "", ")", "").Replace(raw[1:])
		if len(digits) < 6 || len(digits) > 16 || !allDigits(digits) {
			return target{}, fmt.Errorf("接听人手机号 %q 不合法，需带国家码，例如 +8613800138000", raw)
		}
		return target{kind: targetPhone, phone: digits}, nil
	case allDigits(raw):
		userID, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || userID <= 0 {
			return target{}, fmt.Errorf("接听人用户 ID %q 不合法", raw)
		}
		return target{kind: targetUserID, userID: userID}, nil
	default:
		return target{}, fmt.Errorf("接听人 %q 无法识别：请填写 @用户名、带 + 的手机号或数字用户 ID", raw)
	}
}

func validUsername(username string) bool {
	if len(username) < 4 || len(username) > 32 {
		return false
	}
	for _, char := range username {
		if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '_') {
			return false
		}
	}
	return true
}

func allDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, char := range value {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

func parseProxy(raw string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("代理地址无法解析: %w", err)
	}
	switch strings.ToLower(parsed.Scheme) {
	case "socks5", "socks5h":
	default:
		return nil, errors.New("Telegram 通话转接只支持 SOCKS5 代理，例如 socks5://127.0.0.1:1080")
	}
	if parsed.Hostname() == "" || parsed.Port() == "" {
		return nil, errors.New("代理地址需要包含主机和端口，例如 socks5://127.0.0.1:1080")
	}
	return parsed, nil
}
