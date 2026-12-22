package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTelegramCallDefaultsOff(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("server:\n  port: 7575\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	call := cfg.TelegramCall
	if call.Enabled || call.DialEnabled || call.DialDevice != "" || call.SimulationEnabled || call.APIID != 0 || call.Target != "" {
		t.Fatalf("call forwarding must be off by default: %+v", call)
	}
	if call.RingSeconds != 45 || call.SessionFile != "data/telegram-call/session.json" {
		t.Fatalf("defaults not applied: %+v", call)
	}
}

// 手机号和纯数字的 api_hash 若不加引号会被 YAML 读成数字，写回时必须保持字符串。
func TestUpdateTelegramCallInFileKeepsNumericLookingStrings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	original := "server:\n  port: 7575\ntelegram:\n  enabled: true\n  bot_token: keep-me\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	want := TelegramCallConfig{
		Enabled: true, APIID: 123456, APIHash: "01234567890123456789012345678901",
		Target: "+8613800138000", Proxy: "socks5://127.0.0.1:1080",
		Devices: []string{"dev-1", "007"}, RingSeconds: 30, MediaPort: 50000,
		SessionFile: "data/telegram-call/session.json",
		DialEnabled: true, DialDevice: "007", SimulationEnabled: true,
	}
	if err := UpdateTelegramCallInFile(path, want); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.TelegramCall
	if got.APIHash != want.APIHash || got.Target != want.Target {
		t.Fatalf("numeric-looking strings changed: hash %q target %q", got.APIHash, got.Target)
	}
	if got.Enabled != want.Enabled || got.APIID != want.APIID || got.Proxy != want.Proxy ||
		got.RingSeconds != want.RingSeconds || got.MediaPort != want.MediaPort || got.SessionFile != want.SessionFile {
		t.Fatalf("loaded %+v, want %+v", got, want)
	}
	if len(got.Devices) != 2 || got.Devices[0] != "dev-1" || got.Devices[1] != "007" {
		t.Fatalf("devices = %v", got.Devices)
	}
	if !got.DialEnabled || got.DialDevice != "007" || !got.SimulationEnabled {
		t.Fatalf("dial or simulation settings changed: %+v", got)
	}
	if cfg.Telegram.BotToken != "keep-me" || !cfg.Telegram.Enabled {
		t.Fatalf("the bot settings were not preserved: %+v", cfg.Telegram)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"+8613800138000"`) {
		t.Fatalf("the phone number must be written quoted:\n%s", data)
	}

	// 清空后不留下旧值。
	if err := UpdateTelegramCallInFile(path, TelegramCallConfig{RingSeconds: 45}); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TelegramCall.Enabled || cfg.TelegramCall.APIHash != "" || cfg.TelegramCall.Target != "" || len(cfg.TelegramCall.Devices) != 0 ||
		cfg.TelegramCall.DialEnabled || cfg.TelegramCall.DialDevice != "" || cfg.TelegramCall.SimulationEnabled {
		t.Fatalf("cleared settings still present: %+v", cfg.TelegramCall)
	}
}
