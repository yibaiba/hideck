package tgcall

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/tg"
	"github.com/yibaiba/hideck/internal/phone"
	"github.com/yibaiba/hideck/internal/simcall"
)

const contactUserIDForTest = 4242

// readyAccount is an account that is signed in and has found its contact,
// without any connection to Telegram.
func readyAccount(t *testing.T) (*Account, func() []string) {
	t.Helper()
	account := NewAccount()
	account.state, account.target = AuthReady, "@hideck_owner"
	account.peer = &resolvedPeer{Target: "@hideck_owner", UserID: contactUserIDForTest, AccessHash: 1}
	var mu sync.Mutex
	var received []string
	account.SetTextHandler(func(text string) {
		mu.Lock()
		received = append(received, text)
		mu.Unlock()
	})
	return account, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), received...)
	}
}

func privateMessage(fromUserID int64, text string, out bool) *tg.UpdateNewMessage {
	return &tg.UpdateNewMessage{Message: &tg.Message{
		Out: out, PeerID: &tg.PeerUser{UserID: fromUserID}, Message: text,
	}}
}

// Only the contact may steer a call: messages from anyone else, in groups,
// or sent by the account itself never reach the bridge.
func TestOnlyTheContactsPrivateMessagesAreHandled(t *testing.T) {
	account, received := readyAccount(t)

	account.handleNewMessage(tg.Entities{}, privateMessage(contactUserIDForTest, "/call 10086", false))
	account.handleNewMessage(tg.Entities{}, privateMessage(contactUserIDForTest+1, "/call 10010", false))
	account.handleNewMessage(tg.Entities{}, privateMessage(contactUserIDForTest, "/hangup", true))
	account.handleNewMessage(tg.Entities{}, &tg.UpdateNewMessage{Message: &tg.Message{
		PeerID: &tg.PeerChat{ChatID: 7}, FromID: &tg.PeerUser{UserID: contactUserIDForTest}, Message: "1",
	}})
	short := func(userID int64, text string, out bool) {
		if err := account.handleUpdates(context.Background(), tg.NewUpdateDispatcher(),
			&tg.UpdateShortMessage{UserID: userID, Message: text, Out: out}); err != nil {
			t.Fatal(err)
		}
	}
	short(contactUserIDForTest, "123#", false)
	short(contactUserIDForTest+1, "9", false)
	short(contactUserIDForTest, "0", true)

	if got := received(); len(got) != 2 || got[0] != "/call 10086" || got[1] != "123#" {
		t.Fatalf("handled messages = %q, want only the contact's two private messages", got)
	}
}

func TestMessagesAreIgnoredUntilTheContactIsFound(t *testing.T) {
	account, received := readyAccount(t)
	account.peer = nil
	account.handleNewMessage(tg.Entities{}, privateMessage(contactUserIDForTest, "/call 10086", false))
	if got := received(); len(got) != 0 {
		t.Fatalf("a message was handled before the contact was found: %q", got)
	}
}

// Without a connection there is nobody to sign out with: the stored session
// must still go, or the next connection would sign in again.
func TestLogoutWhileDisconnectedRemovesTheSession(t *testing.T) {
	dir := t.TempDir()
	sessionFile := filepath.Join(dir, "session.json")
	for _, path := range []string{sessionFile, peerCachePath(sessionFile)} {
		if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	account, _ := readyAccount(t)
	account.settings = accountSettings{sessionFile: sessionFile}
	t.Cleanup(account.Close)

	err := account.Logout(context.Background())
	if err == nil || !strings.Contains(err.Error(), "仍然有效") {
		t.Fatalf("logout while disconnected must warn that the login stays valid on Telegram, got %v", err)
	}
	for _, path := range []string{sessionFile, peerCachePath(sessionFile)} {
		if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
			t.Fatalf("%s is still there after logout: %v", filepath.Base(path), statErr)
		}
	}
	if status := account.Status(); status.State != AuthLoggedOut || status.Target.Resolved {
		t.Fatalf("status after logout = %+v", status)
	}
}

// A stored configuration that cannot be used must leave both forwarding and
// dialing off, not just forwarding.
func TestServiceStartsWithAnInvalidConfigurationSwitchedOff(t *testing.T) {
	gateway := simcall.New(nil)
	service, err := phone.NewService(phone.ServiceOptions{
		Gateway: gateway, RecordingDir: t.TempDir(), WebRTCUDPAddress: "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = service.Close(ctx)
		gateway.Close()
	})
	// No api_id or api_hash: nothing connects to Telegram.
	stored := Config{
		Enabled: true, DialEnabled: true, Target: "@hideck_owner", DialDevice: "dev-1",
		SessionFile: filepath.Join(t.TempDir(), "session.json"),
	}
	if stored.Validate() == nil {
		t.Fatal("the test configuration must be invalid")
	}
	forwarder, err := NewService(ServiceOptions{Phone: service, Config: stored})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(forwarder.Close)
	if config := forwarder.Config(); config.Enabled || config.DialEnabled {
		t.Fatalf("invalid configuration left switched on: enabled=%v dial=%v", config.Enabled, config.DialEnabled)
	}
	if config := forwarder.Config(); config.Target != "@hideck_owner" || config.DialDevice != "dev-1" {
		t.Fatalf("the stored values must be kept for the settings page: %+v", config)
	}
}
