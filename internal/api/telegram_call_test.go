package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/simcall"
	"github.com/yibaiba/hideck/internal/tgcall"
)

type telegramCallStub struct {
	config    tgcall.Config
	account   *tgcall.Account
	configure int
}

func (s *telegramCallStub) Config() tgcall.Config { return s.config }

func (s *telegramCallStub) Configure(next tgcall.Config) error {
	if err := next.Validate(); err != nil {
		return err
	}
	s.config = next.Normalized()
	s.configure++
	return nil
}

func (s *telegramCallStub) Status() tgcall.Status {
	return tgcall.Status{Account: s.account.Status()}
}

func (s *telegramCallStub) Account() *tgcall.Account { return s.account }

func telegramCallTestRouter(server *Server) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	server.registerTelegramCallRoutes(router.Group("/api"))
	return router
}

func performTelegramCallRequest(t *testing.T, router *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}

func TestTelegramCallSettingsNeverReturnTheHashAndKeepItOnSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("server:\n  port: 7575\ndevices: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	forwarder := &telegramCallStub{account: tgcall.NewAccount(), config: tgcall.Config{
		APIID: 123456, APIHash: "0123456789abcdef0123456789abcdef", RingSeconds: 45,
		SessionFile: tgcall.DefaultSessionFile,
	}}
	gateway := simcall.New(nil)
	defer gateway.Close()
	server := &Server{telegramCall: forwarder, simulatedCalls: gateway, configPath: path, fullCfg: &config.Config{}}
	router := telegramCallTestRouter(server)

	response := performTelegramCallRequest(t, router, http.MethodGet, "/api/settings/telegram-call", "")
	if response.Code != http.StatusOK || strings.Contains(response.Body.String(), "0123456789abcdef") {
		t.Fatalf("GET status=%d body=%s", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), `"api_hash_set":true`) || !strings.Contains(response.Body.String(), `"state":"unconfigured"`) {
		t.Fatalf("GET body lacks hash state or account state: %s", response.Body.String())
	}

	// Saving without re-typing the hash keeps it; the phone number target is
	// written as a string.
	payload := `{"enabled":true,"api_id":123456,"api_hash":"","target":"+8613800138000","proxy":"","devices":["dev-1"],"ring_seconds":30,"media_port":50000}`
	response = performTelegramCallRequest(t, router, http.MethodPut, "/api/settings/telegram-call", payload)
	if response.Code != http.StatusOK {
		t.Fatalf("PUT status=%d body=%s", response.Code, response.Body.String())
	}
	if forwarder.configure != 1 || forwarder.config.APIHash != "0123456789abcdef0123456789abcdef" || !forwarder.config.Enabled {
		t.Fatalf("runtime config = %+v", forwarder.config)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	stored := loaded.TelegramCall
	if stored.APIHash != "0123456789abcdef0123456789abcdef" || stored.Target != "+8613800138000" ||
		stored.RingSeconds != 30 || stored.MediaPort != 50000 || len(stored.Devices) != 1 || !stored.Enabled {
		t.Fatalf("persisted = %+v", stored)
	}
	if server.fullCfg.TelegramCall.Target != "+8613800138000" {
		t.Fatalf("in-memory config not updated: %+v", server.fullCfg.TelegramCall)
	}

	// A configuration that cannot work is refused and nothing changes.
	bad := `{"enabled":true,"api_id":123456,"api_hash":"","target":"","ring_seconds":30}`
	response = performTelegramCallRequest(t, router, http.MethodPut, "/api/settings/telegram-call", bad)
	if response.Code != http.StatusBadRequest || forwarder.configure != 1 {
		t.Fatalf("invalid PUT status=%d configure calls=%d body=%s", response.Code, forwarder.configure, response.Body.String())
	}
	bad = `{"enabled":false,"api_id":123456,"proxy":"http://127.0.0.1:8080","ring_seconds":30}`
	response = performTelegramCallRequest(t, router, http.MethodPut, "/api/settings/telegram-call", bad)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "SOCKS5") {
		t.Fatalf("proxy PUT status=%d body=%s", response.Code, response.Body.String())
	}

	// Dialing out is its own switch, with the device it dials on. The
	// simulated device needs simulated calls switched on.
	dial := `{"enabled":false,"api_id":123456,"api_hash":"","target":"+8613800138000","ring_seconds":30,"dial_enabled":true,"dial_device":" sim "}`
	response = performTelegramCallRequest(t, router, http.MethodPut, "/api/settings/telegram-call", dial)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "模拟通话") {
		t.Fatalf("simulated dial device while simulation is off: status=%d body=%s", response.Code, response.Body.String())
	}
	dial = `{"enabled":false,"api_id":123456,"api_hash":"","target":"+8613800138000","ring_seconds":30,"dial_enabled":true,"dial_device":""}`
	response = performTelegramCallRequest(t, router, http.MethodPut, "/api/settings/telegram-call", dial)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "外拨使用的设备") {
		t.Fatalf("dial without a device: status=%d body=%s", response.Code, response.Body.String())
	}
	dial = `{"enabled":false,"api_id":123456,"api_hash":"","target":"+8613800138000","ring_seconds":30,"dial_enabled":true,"dial_device":" sim ","simulation_enabled":true}`
	response = performTelegramCallRequest(t, router, http.MethodPut, "/api/settings/telegram-call", dial)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"dial_enabled":true`) ||
		!strings.Contains(response.Body.String(), `"dial_device":"sim"`) || !strings.Contains(response.Body.String(), `"simulation_enabled":true`) {
		t.Fatalf("dial PUT status=%d body=%s", response.Code, response.Body.String())
	}
	if forwarder.config.Enabled || !forwarder.config.DialEnabled || forwarder.config.DialDevice != "sim" || !forwarder.config.SimulationEnabled {
		t.Fatalf("runtime dial config = %+v", forwarder.config)
	}
	if !gateway.Enabled() {
		t.Fatal("saving simulation_enabled must switch simulated calls on")
	}
	if loaded, err = config.Load(path); err != nil {
		t.Fatal(err)
	}
	if !loaded.TelegramCall.DialEnabled || loaded.TelegramCall.DialDevice != "sim" || loaded.TelegramCall.Enabled ||
		!loaded.TelegramCall.SimulationEnabled {
		t.Fatalf("persisted dial settings = %+v", loaded.TelegramCall)
	}
	// It needs the contact just like forwarding does.
	bad = `{"enabled":false,"api_id":123456,"api_hash":"","target":"","ring_seconds":30,"dial_enabled":true}`
	response = performTelegramCallRequest(t, router, http.MethodPut, "/api/settings/telegram-call", bad)
	if response.Code != http.StatusBadRequest || !forwarder.config.DialEnabled {
		t.Fatalf("dial without a contact: status=%d config=%+v", response.Code, forwarder.config)
	}

	// The hash can be removed on purpose.
	clear := `{"enabled":false,"api_id":0,"clear_api_hash":true,"ring_seconds":45}`
	response = performTelegramCallRequest(t, router, http.MethodPut, "/api/settings/telegram-call", clear)
	if response.Code != http.StatusOK || forwarder.config.APIHash != "" {
		t.Fatalf("clear status=%d hash=%q", response.Code, forwarder.config.APIHash)
	}
	if gateway.Enabled() {
		t.Fatal("saving without simulation_enabled must switch simulated calls off")
	}
}

func TestTelegramCallLoginNeedsAConnectionAndAValidPhone(t *testing.T) {
	forwarder := &telegramCallStub{account: tgcall.NewAccount()}
	router := telegramCallTestRouter(&Server{telegramCall: forwarder})

	response := performTelegramCallRequest(t, router, http.MethodPost, "/api/telegram-call/login/start", `{"phone":"13800138000"}`)
	if response.Code != http.StatusUnprocessableEntity || !strings.Contains(response.Body.String(), "国家码") {
		t.Fatalf("local number: status=%d body=%s", response.Code, response.Body.String())
	}
	response = performTelegramCallRequest(t, router, http.MethodPost, "/api/telegram-call/login/start", `{"phone":"+8613800138000"}`)
	if response.Code != http.StatusUnprocessableEntity || !strings.Contains(response.Body.String(), "尚未连接") {
		t.Fatalf("unconnected: status=%d body=%s", response.Code, response.Body.String())
	}
	response = performTelegramCallRequest(t, router, http.MethodPost, "/api/telegram-call/login/code", `{"code":"12345"}`)
	if response.Code != http.StatusUnprocessableEntity || !strings.Contains(response.Body.String(), "没有进行中的登录") {
		t.Fatalf("stray code: status=%d body=%s", response.Code, response.Body.String())
	}
	response = performTelegramCallRequest(t, router, http.MethodPost, "/api/telegram-call/login/cancel", "")
	if response.Code != http.StatusOK {
		t.Fatalf("cancel: status=%d body=%s", response.Code, response.Body.String())
	}
	response = performTelegramCallRequest(t, router, http.MethodGet, "/api/telegram-call/status", "")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"state":"unconfigured"`) {
		t.Fatalf("status: status=%d body=%s", response.Code, response.Body.String())
	}

	unavailable := telegramCallTestRouter(&Server{})
	response = performTelegramCallRequest(t, unavailable, http.MethodGet, "/api/settings/telegram-call", "")
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing forwarder: status=%d", response.Code)
	}
}

func TestSimulatedCallRoutesRingListAndEndACall(t *testing.T) {
	gateway := simcall.New(nil)
	gateway.SetEnabled(true)
	defer gateway.Close()
	router := telegramCallTestRouter(&Server{simulatedCalls: gateway})

	response := performTelegramCallRequest(t, router, http.MethodPost, "/api/phone/simulated-calls", `{"caller":"13800138000","ring_seconds":30}`)
	if response.Code != http.StatusCreated {
		t.Fatalf("start: status=%d body=%s", response.Code, response.Body.String())
	}
	var started simcall.Status
	if err := json.Unmarshal(response.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	if started.DeviceID != simcall.DefaultDeviceID || started.Caller != "13800138000" || started.State != "ringing" {
		t.Fatalf("started = %+v", started)
	}
	// One simulated call per device.
	response = performTelegramCallRequest(t, router, http.MethodPost, "/api/phone/simulated-calls", "")
	if response.Code != http.StatusConflict {
		t.Fatalf("second call: status=%d body=%s", response.Code, response.Body.String())
	}
	response = performTelegramCallRequest(t, router, http.MethodPost, "/api/phone/simulated-calls", `{"ring_seconds":9000}`)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("over-long ring: status=%d", response.Code)
	}
	response = performTelegramCallRequest(t, router, http.MethodGet, "/api/phone/simulated-calls", "")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), started.CallID) {
		t.Fatalf("list: status=%d body=%s", response.Code, response.Body.String())
	}
	response = performTelegramCallRequest(t, router, http.MethodDelete, "/api/phone/simulated-calls/"+started.CallID, "")
	if response.Code != http.StatusNoContent {
		t.Fatalf("end: status=%d body=%s", response.Code, response.Body.String())
	}
	response = performTelegramCallRequest(t, router, http.MethodDelete, "/api/phone/simulated-calls/"+started.CallID, "")
	if response.Code != http.StatusNotFound {
		t.Fatalf("end twice: status=%d", response.Code)
	}
	if ended, _ := gateway.Call(started.CallID); ended.State != "ended" || ended.EndReason != "remote_cancel" {
		t.Fatalf("ended = %+v", ended)
	}
}

func TestSimulatedCallsAreRefusedWhileSwitchedOff(t *testing.T) {
	gateway := simcall.New(nil)
	defer gateway.Close()
	router := telegramCallTestRouter(&Server{simulatedCalls: gateway})

	response := performTelegramCallRequest(t, router, http.MethodPost, "/api/phone/simulated-calls", "")
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "simulated_calls_disabled") {
		t.Fatalf("start while off: status=%d body=%s", response.Code, response.Body.String())
	}
	if calls := gateway.Calls(); len(calls) != 0 {
		t.Fatalf("a refused call was kept: %+v", calls)
	}
}
