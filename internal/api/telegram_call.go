package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/simcall"
	"github.com/yibaiba/hideck/internal/tgcall"
	"github.com/yibaiba/hideck/pkg/logger"
)

const telegramCallLoginTimeout = 60 * time.Second

// telegramCallForwarder is the Telegram call forwarder as the API uses it.
type telegramCallForwarder interface {
	Config() tgcall.Config
	Configure(tgcall.Config) error
	Status() tgcall.Status
	Account() *tgcall.Account
}

// simulatedCallGateway rings simulated inbound calls.
type simulatedCallGateway interface {
	SetEnabled(bool)
	Start(simcall.Request) (simcall.Status, error)
	Calls() []simcall.Status
	RemoteHangup(callID string) error
}

type telegramCallSettingsRequest struct {
	Enabled bool   `json:"enabled"`
	APIID   int    `json:"api_id"`
	APIHash string `json:"api_hash"`
	// ClearAPIHash removes the stored hash. An empty api_hash alone keeps it,
	// because the hash is never sent back to the page.
	ClearAPIHash bool     `json:"clear_api_hash"`
	Target       string   `json:"target"`
	Proxy        string   `json:"proxy"`
	Devices      []string `json:"devices"`
	RingSeconds  int      `json:"ring_seconds"`
	MediaPort    int      `json:"media_port"`
	// DialEnabled lets the contact dial out from the chat; DialDevice is the
	// device those calls use, "sim" for the simulated device.
	DialEnabled bool   `json:"dial_enabled"`
	DialDevice  string `json:"dial_device"`
	// SimulationEnabled allows simulated calls, for trying the call paths.
	SimulationEnabled bool `json:"simulation_enabled"`
}

type telegramCallSettingsResponse struct {
	Enabled     bool     `json:"enabled"`
	APIID       int      `json:"api_id"`
	APIHashSet  bool     `json:"api_hash_set"`
	Target      string   `json:"target"`
	Proxy       string   `json:"proxy"`
	Devices     []string `json:"devices"`
	RingSeconds int      `json:"ring_seconds"`
	MediaPort   int      `json:"media_port"`
	DialEnabled bool     `json:"dial_enabled"`
	DialDevice  string   `json:"dial_device"`
	// SimulationEnabled allows simulated calls, for trying the call paths.
	SimulationEnabled bool          `json:"simulation_enabled"`
	Status            tgcall.Status `json:"status"`
}

type telegramCallLoginRequest struct {
	Phone    string `json:"phone"`
	Code     string `json:"code"`
	Password string `json:"password"`
}

type simulatedCallRequest struct {
	DeviceID    string `json:"device_id"`
	Caller      string `json:"caller"`
	Callee      string `json:"callee"`
	RingSeconds int    `json:"ring_seconds"`
}

// SetTelegramCall injects the Telegram call forwarder.
func (s *Server) SetTelegramCall(forwarder telegramCallForwarder) {
	s.telegramCall = forwarder
}

// SetSimulatedCalls injects the simulated call gateway.
func (s *Server) SetSimulatedCalls(gateway simulatedCallGateway) {
	s.simulatedCalls = gateway
}

func (s *Server) registerTelegramCallRoutes(api *gin.RouterGroup) {
	api.GET("/settings/telegram-call", s.handleGetTelegramCallSettings)
	api.PUT("/settings/telegram-call", s.handleUpdateTelegramCallSettings)
	api.GET("/telegram-call/status", s.handleTelegramCallStatus)
	api.POST("/telegram-call/login/start", s.handleTelegramCallLoginStart)
	api.POST("/telegram-call/login/code", s.handleTelegramCallLoginCode)
	api.POST("/telegram-call/login/password", s.handleTelegramCallLoginPassword)
	api.POST("/telegram-call/login/cancel", s.handleTelegramCallLoginCancel)
	api.POST("/telegram-call/logout", s.handleTelegramCallLogout)
	api.GET("/phone/simulated-calls", s.handleListSimulatedCalls)
	api.POST("/phone/simulated-calls", s.handleStartSimulatedCall)
	api.DELETE("/phone/simulated-calls/:call_id", s.handleEndSimulatedCall)
}

func (s *Server) requireTelegramCall(c *gin.Context) bool {
	if s.telegramCall != nil {
		return true
	}
	c.JSON(http.StatusServiceUnavailable, gin.H{
		"status": "error", "code": "telegram_call_unavailable", "message": "Telegram 通话转接未启用",
	})
	return false
}

func telegramCallSettingsPayload(current tgcall.Config, status tgcall.Status) telegramCallSettingsResponse {
	devices := current.Devices
	if devices == nil {
		devices = []string{}
	}
	return telegramCallSettingsResponse{
		Enabled: current.Enabled, APIID: current.APIID, APIHashSet: current.APIHash != "",
		Target: current.Target, Proxy: current.Proxy, Devices: devices,
		RingSeconds: current.RingSeconds, MediaPort: current.MediaPort,
		DialEnabled: current.DialEnabled, DialDevice: current.DialDevice,
		SimulationEnabled: current.SimulationEnabled, Status: status,
	}
}

func (s *Server) handleGetTelegramCallSettings(c *gin.Context) {
	if !s.requireTelegramCall(c) {
		return
	}
	c.JSON(http.StatusOK, telegramCallSettingsPayload(s.telegramCall.Config(), s.telegramCall.Status()))
}

func (s *Server) handleTelegramCallStatus(c *gin.Context) {
	if !s.requireTelegramCall(c) {
		return
	}
	c.JSON(http.StatusOK, s.telegramCall.Status())
}

func (s *Server) handleUpdateTelegramCallSettings(c *gin.Context) {
	if !s.requireTelegramCall(c) {
		return
	}
	var request telegramCallSettingsRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "参数错误"})
		return
	}
	s.telegramCallMu.Lock()
	defer s.telegramCallMu.Unlock()
	previous := s.telegramCall.Config()
	updated := mergeTelegramCallSettings(previous, request)
	if err := updated.Validate(); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": err.Error()})
		return
	}
	updated = updated.Normalized()
	if device := updated.DialDevice; device != "" && device != simcall.DefaultDeviceID &&
		s.pool != nil && s.pool.GetWorker(device) == nil {
		c.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "外拨设备不存在"})
		return
	}
	if err := config.UpdateTelegramCallInFile(s.configPath, telegramCallFileConfig(updated)); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "message": "写入 Telegram 通话转接配置失败: " + err.Error()})
		return
	}
	if err := s.telegramCall.Configure(updated); err != nil {
		rollbackErr := config.UpdateTelegramCallInFile(s.configPath, telegramCallFileConfig(previous))
		logger.Error("应用 Telegram 通话转接配置失败", "err", err, "rollback_err", rollbackErr)
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "message": "应用 Telegram 通话转接配置失败: " + err.Error()})
		return
	}
	if s.fullCfg != nil {
		s.fullCfg.TelegramCall = telegramCallFileConfig(updated)
	}
	if s.simulatedCalls != nil {
		// Switching simulated calls off also ends the ones still up.
		s.simulatedCalls.SetEnabled(updated.SimulationEnabled)
	}
	c.JSON(http.StatusOK, telegramCallSettingsPayload(s.telegramCall.Config(), s.telegramCall.Status()))
}

func mergeTelegramCallSettings(current tgcall.Config, request telegramCallSettingsRequest) tgcall.Config {
	updated := current
	updated.Enabled = request.Enabled
	updated.APIID = request.APIID
	if hash := strings.TrimSpace(request.APIHash); hash != "" {
		updated.APIHash = hash
	} else if request.ClearAPIHash {
		updated.APIHash = ""
	}
	updated.Target = request.Target
	updated.Proxy = request.Proxy
	updated.Devices = request.Devices
	updated.RingSeconds = request.RingSeconds
	updated.MediaPort = request.MediaPort
	updated.DialEnabled = request.DialEnabled
	updated.DialDevice = request.DialDevice
	updated.SimulationEnabled = request.SimulationEnabled
	return updated
}

func telegramCallFileConfig(current tgcall.Config) config.TelegramCallConfig {
	return config.TelegramCallConfig{
		Enabled: current.Enabled, APIID: current.APIID, APIHash: current.APIHash,
		Target: current.Target, Proxy: current.Proxy, Devices: append([]string(nil), current.Devices...),
		RingSeconds: current.RingSeconds, MediaPort: current.MediaPort, SessionFile: current.SessionFile,
		DialEnabled: current.DialEnabled, DialDevice: current.DialDevice,
		SimulationEnabled: current.SimulationEnabled,
	}
}

// TelegramCallRuntimeConfig converts the stored settings to the forwarder's.
func TelegramCallRuntimeConfig(stored config.TelegramCallConfig) tgcall.Config {
	return tgcall.Config{
		Enabled: stored.Enabled, APIID: stored.APIID, APIHash: stored.APIHash,
		Target: stored.Target, Proxy: stored.Proxy, Devices: append([]string(nil), stored.Devices...),
		RingSeconds: stored.RingSeconds, MediaPort: stored.MediaPort, SessionFile: stored.SessionFile,
		DialEnabled: stored.DialEnabled, DialDevice: stored.DialDevice,
		SimulationEnabled: stored.SimulationEnabled,
	}
}

func (s *Server) telegramCallLogin(c *gin.Context, step func(context.Context, telegramCallLoginRequest) (tgcall.AccountStatus, error)) {
	if !s.requireTelegramCall(c) {
		return
	}
	var request telegramCallLoginRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "参数错误"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), telegramCallLoginTimeout)
	defer cancel()
	status, err := step(ctx, request)
	if err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"status": "error", "message": err.Error(), "account": status})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok", "account": status})
}

func (s *Server) handleTelegramCallLoginStart(c *gin.Context) {
	s.telegramCallLogin(c, func(ctx context.Context, request telegramCallLoginRequest) (tgcall.AccountStatus, error) {
		return s.telegramCall.Account().LoginStart(ctx, request.Phone)
	})
}

func (s *Server) handleTelegramCallLoginCode(c *gin.Context) {
	s.telegramCallLogin(c, func(ctx context.Context, request telegramCallLoginRequest) (tgcall.AccountStatus, error) {
		return s.telegramCall.Account().LoginCode(ctx, request.Code)
	})
}

func (s *Server) handleTelegramCallLoginPassword(c *gin.Context) {
	s.telegramCallLogin(c, func(ctx context.Context, request telegramCallLoginRequest) (tgcall.AccountStatus, error) {
		return s.telegramCall.Account().LoginPassword(ctx, request.Password)
	})
}

func (s *Server) handleTelegramCallLoginCancel(c *gin.Context) {
	if !s.requireTelegramCall(c) {
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok", "account": s.telegramCall.Account().LoginCancel()})
}

func (s *Server) handleTelegramCallLogout(c *gin.Context) {
	if !s.requireTelegramCall(c) {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), telegramCallLoginTimeout)
	defer cancel()
	if err := s.telegramCall.Account().Logout(ctx); err != nil {
		// The local session is gone either way; say what Telegram answered.
		c.JSON(http.StatusOK, gin.H{
			"status": "ok", "warning": err.Error(), "account": s.telegramCall.Account().Status(),
		})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok", "account": s.telegramCall.Account().Status()})
}

func (s *Server) requireSimulatedCalls(c *gin.Context) bool {
	if s.simulatedCalls != nil {
		return true
	}
	c.JSON(http.StatusServiceUnavailable, gin.H{
		"status": "error", "code": "simulated_calls_unavailable", "message": "模拟来电未启用",
	})
	return false
}

func (s *Server) handleListSimulatedCalls(c *gin.Context) {
	if !s.requireSimulatedCalls(c) {
		return
	}
	c.JSON(http.StatusOK, gin.H{"calls": s.simulatedCalls.Calls()})
}

func (s *Server) handleStartSimulatedCall(c *gin.Context) {
	if !s.requireSimulatedCalls(c) {
		return
	}
	var request simulatedCallRequest
	// An empty body rings the default simulated device.
	if c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&request); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "参数错误"})
			return
		}
	}
	if request.RingSeconds < 0 || request.RingSeconds > 300 {
		c.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "响铃时长需在 0 到 300 秒之间"})
		return
	}
	deviceID := strings.TrimSpace(request.DeviceID)
	if deviceID != "" && deviceID != simcall.DefaultDeviceID && s.pool != nil && s.pool.GetWorker(deviceID) == nil {
		c.JSON(http.StatusNotFound, gin.H{"status": "error", "message": "设备不存在"})
		return
	}
	status, err := s.simulatedCalls.Start(simcall.Request{
		DeviceID: deviceID, Caller: request.Caller, Callee: request.Callee,
		RingTimeout: time.Duration(request.RingSeconds) * time.Second,
	})
	if errors.Is(err, simcall.ErrDisabled) {
		c.JSON(http.StatusForbidden, gin.H{
			"status": "error", "code": "simulated_calls_disabled",
			"message": "模拟通话未开启：请先在 Telegram 通话设置中打开“模拟通话”并保存",
		})
		return
	}
	if errors.Is(err, simcall.ErrDeviceBusy) {
		c.JSON(http.StatusConflict, gin.H{"status": "error", "message": "该设备已有一通模拟来电，请先结束它"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "message": "模拟来电发起失败: " + err.Error()})
		return
	}
	logger.Info("已发起模拟来电", "call_id", status.CallID, "device_id", status.DeviceID, "caller", status.Caller)
	c.JSON(http.StatusCreated, status)
}

func (s *Server) handleEndSimulatedCall(c *gin.Context) {
	if !s.requireSimulatedCalls(c) {
		return
	}
	if err := s.simulatedCalls.RemoteHangup(c.Param("call_id")); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"status": "error", "message": "模拟通话不存在或已结束"})
		return
	}
	c.Status(http.StatusNoContent)
}
