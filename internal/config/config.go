package config

import (
	"fmt"
	"os"
	"strings"

	"github.com/yibaiba/hideck/internal/outbound"

	"github.com/spf13/viper"
)

const (
	ESIMTransportAT             = "at"
	ESIMTransportQMI            = "qmi"
	ESIMTransportMBIM           = "mbim"
	ESIMTransportPCSC           = "pcsc"
	MBIMTransportAuto           = "auto"
	MBIMTransportProxy          = "proxy"
	MBIMTransportDirect         = "direct"
	DefaultWebhookTextTemplate  = "{{device_label}} {{text}}"
	TelegramRecordingModeVoice  = "voice"
	TelegramRecordingModeAudio  = "audio"
	DefaultWeComPayloadTemplate = `{
  "msgtype": "text",
  "text": {
    "content": {{message}}
  }
}`
	WebPasswordEnvironmentVariable = "PROXY_WEB_PASSWORD"
)

type WebPasswordSource string

const (
	WebPasswordSourceDefault     WebPasswordSource = "default"
	WebPasswordSourceConfigFile  WebPasswordSource = "config_file"
	WebPasswordSourceEnvironment WebPasswordSource = "environment"
)

func NormalizeESIMTransport(in string) string {
	switch strings.ToLower(strings.TrimSpace(in)) {
	case "", ESIMTransportAT:
		return ESIMTransportAT
	case ESIMTransportQMI:
		return ESIMTransportQMI
	case ESIMTransportMBIM:
		return ESIMTransportMBIM
	case ESIMTransportPCSC:
		return ESIMTransportPCSC
	default:
		return strings.ToLower(strings.TrimSpace(in))
	}
}

func ValidateESIMTransport(in string) error {
	switch NormalizeESIMTransport(in) {
	case ESIMTransportAT, ESIMTransportQMI, ESIMTransportMBIM, ESIMTransportPCSC:
		return nil
	default:
		return fmt.Errorf("invalid esim transport: %q", strings.TrimSpace(in))
	}
}

func NormalizeTelegramRecordingMode(in string) string {
	mode := strings.ToLower(strings.TrimSpace(in))
	if mode == "" {
		return TelegramRecordingModeVoice
	}
	return mode
}

func ValidateTelegramRecordingMode(in string) error {
	switch NormalizeTelegramRecordingMode(in) {
	case TelegramRecordingModeVoice, TelegramRecordingModeAudio:
		return nil
	default:
		return fmt.Errorf("无效的 Telegram 录音发送样式: %q (允许 voice|audio)", strings.TrimSpace(in))
	}
}

func NormalizeMBIMTransport(in string) string {
	switch strings.ToLower(strings.TrimSpace(in)) {
	case "", MBIMTransportAuto:
		return MBIMTransportAuto
	case MBIMTransportProxy:
		return MBIMTransportProxy
	case MBIMTransportDirect:
		return MBIMTransportDirect
	default:
		return MBIMTransportAuto
	}
}

// ResolveIPFamily parses DeviceConfig.IPVersion into IPv4/IPv6 enable flags.
// Empty input preserves the legacy IPv4-only behavior.
func ResolveIPFamily(in string) (enableV4 bool, enableV6 bool, err error) {
	switch strings.ToLower(strings.TrimSpace(in)) {
	case "", "v4", "ipv4":
		return true, false, nil
	case "v6", "ipv6":
		return false, true, nil
	case "v4v6", "v6v4", "dual", "ipv4v6":
		return true, true, nil
	default:
		return false, false, fmt.Errorf("无效的 ip_version: %q (允许 v4|v6|v4v6)", in)
	}
}

type Config struct {
	MCP            MCPConfig        `mapstructure:"mcp"`
	ModemVoice     ModemVoiceConfig `mapstructure:"modem_voice"`
	OutboundLimits outbound.Config  `mapstructure:"outbound_limits"`
	Archive        ArchiveConfig    `mapstructure:"archive"`
	Server         ServerConfig     `mapstructure:"server"`
	System         SystemConfig     `mapstructure:"system"`
	Devices        []DeviceConfig   `mapstructure:"devices"`
	Telegram       TelegramConfig   `mapstructure:"telegram"`
	Feishu         FeishuConfig     `mapstructure:"feishu"`
	QQ             QQConfig         `mapstructure:"qq"`
	Weixin         WeixinConfig     `mapstructure:"weixin"`
	WeComBot       WeComBotConfig   `mapstructure:"wecom_bot"`
	Webhook        WebhookConfig    `mapstructure:"webhook"`

	// TelegramCall forwards inbound calls to a Telegram contact as a Telegram
	// voice call. It signs in as a user account, apart from the bot above.
	TelegramCall TelegramCallConfig `mapstructure:"telegram_call"`

	Bark     BarkConfig     `mapstructure:"bark"`
	Email    EmailConfig    `mapstructure:"email"`
	Pushplus PushplusConfig `mapstructure:"pushplus"`
	WeCom    WeComConfig    `mapstructure:"wecom"`
	Web      WebConfig      `mapstructure:"web"`
	Proxy    ProxyConfig    `mapstructure:"proxy"`
	VoWiFi   VoWiFiConfig   `mapstructure:"vowifi"`

	// NotificationDeviceFilters limits SMS and call notifications per channel
	// to the listed device IDs. A channel without an entry gets every device.
	// Notifications without a device, such as IP changes, go to every channel.
	NotificationDeviceFilters map[string][]string `mapstructure:"notification_device_filters"`
}

type ArchiveConfig struct {
	Enabled           bool   `mapstructure:"enabled" json:"enabled"`
	Endpoint          string `mapstructure:"endpoint" json:"endpoint"`
	Username          string `mapstructure:"username" json:"username"`
	Password          string `mapstructure:"password" json:"-"`
	BasePath          string `mapstructure:"base_path" json:"base_path"`
	IntervalHours     int    `mapstructure:"interval_hours" json:"interval_hours"`
	RetentionDays     int    `mapstructure:"retention_days" json:"retention_days"`
	AutoCleanup       bool   `mapstructure:"auto_cleanup" json:"auto_cleanup"`
	IncludeSMS        bool   `mapstructure:"include_sms" json:"include_sms"`
	IncludeCalls      bool   `mapstructure:"include_calls" json:"include_calls"`
	IncludeRecordings bool   `mapstructure:"include_recordings" json:"include_recordings"`
}

type SystemConfig struct {
	OpenWRTDynamicInterfaces bool             `mapstructure:"openwrt_dynamic_interfaces" json:"openwrt_dynamic_interfaces"`
	AutoAnswer               AutoAnswerConfig `mapstructure:"auto_answer" json:"auto_answer"`
}

type AutoAnswerConfig struct {
	AudioFile string                            `mapstructure:"audio_file" json:"audio_file"`
	Devices   map[string]AutoAnswerDeviceConfig `mapstructure:"devices" json:"devices"`
}

type AutoAnswerDeviceConfig struct {
	Enabled      bool `mapstructure:"enabled" json:"enabled"`
	DelaySeconds int  `mapstructure:"delay_seconds" json:"delay_seconds"`
}

// ProxyConfig 定义代理服务配置
type ProxyConfig struct {
	Instances []ProxyInstance `mapstructure:"instances"` // 代理实例列表
}

type VoWiFiConfig struct {
	Enabled  bool   `mapstructure:"enabled"`
	DeviceID string `mapstructure:"device_id"` // 留空则取第一个
	Mode     string `mapstructure:"mode"`      // vowifi|volte(当前会回退为 vowifi)，默认 vowifi
}

// ProxyInstance 定义一个代理实例配置
type ProxyInstance struct {
	ID          string `mapstructure:"id" json:"id"`                   // 实例唯一标识
	Name        string `mapstructure:"name" json:"name"`               // 显示名称
	DeviceID    string `mapstructure:"device_id" json:"device_id"`     // 绑定设备 ID（强制绑定对应网卡）
	Enabled     bool   `mapstructure:"enabled" json:"enabled"`         // 是否启用
	Mode        string `mapstructure:"mode" json:"mode"`               // 代理模式: socks5|http
	ListenAddr  string `mapstructure:"listen_addr" json:"listen_addr"` // 监听地址
	ListenPort  int    `mapstructure:"listen_port" json:"listen_port"` // 监听端口
	AuthEnabled bool   `mapstructure:"auth_enabled" json:"auth_enabled"`
	Username    string `mapstructure:"username" json:"username"`
	Password    string `mapstructure:"password" json:"password"`
}

type WebConfig struct {
	Username       string            `mapstructure:"username"`
	Password       string            `mapstructure:"password"`
	PasswordSource WebPasswordSource `mapstructure:"-"`
}

type ServerConfig struct {
	Port             string   `mapstructure:"port"`
	HTTPSEnabled     bool     `mapstructure:"https_enabled"`
	HTTPSPort        string   `mapstructure:"https_port"`
	WebRTCUDPAddress string   `mapstructure:"webrtc_udp_address"`
	WebRTCPublicHost string   `mapstructure:"webrtc_public_host"`
	TLSCertFile      string   `mapstructure:"tls_cert_file"`
	TLSKeyFile       string   `mapstructure:"tls_key_file"`
	TLSDataDir       string   `mapstructure:"tls_data_dir"`
	ICEServers       []string `mapstructure:"ice_servers"`
	Debug            bool     `mapstructure:"debug"`
	// Deprecated: startup warns; outbound_limits now controls per-SIM quotas.
	SMSRateLimitDisabled bool `mapstructure:"sms_rate_limit_disabled"`
}

type ESIMSwitchConfig struct {
	// UseRefreshTrue uses refresh=true for the main switch path. Default false preserves current behavior.
	UseRefreshTrue bool `mapstructure:"use_refresh_true"`
	// EventGatedConverge uses UIM indication events to gate post-switch convergence. Default false.
	EventGatedConverge bool `mapstructure:"event_gated_converge"`
	// RadioCycle performs LowPower -> Online radio cycling around switch. Default false.
	RadioCycle bool `mapstructure:"radio_cycle"`
	// ReinitWindowMS is the expected UIM reinitialization window in milliseconds. Default 0 disables the window.
	// Only effective when EventGatedConverge=true; ReinitWindow marks the period during which GetUIMReadiness
	// timeouts do not trigger whole-core recovery (to avoid triggering on firmware reinitialization stalls).
	// If EventGatedConverge=false, ReinitWindowMS is silently ignored.
	ReinitWindowMS int `mapstructure:"reinit_window_ms"`
	// NASAttachTimeoutMS bounds optional attach waiting after Online in milliseconds. Default 0 means do not block.
	NASAttachTimeoutMS int `mapstructure:"nas_attach_timeout_ms"`
}

type DeviceConfig struct {
	ID            string `mapstructure:"id"`
	Name          string `mapstructure:"name"` // 设备显示名称
	ModemIMEI     string `mapstructure:"modem_imei"`
	USBPath       string `mapstructure:"-"` // Deprecated: 运行时按 IMEI 现解析,绝不从文件读取
	ATPort        string `mapstructure:"-"` // Deprecated: 运行时解析;AT 终端用 Worker.ResolvedATPort()
	ProxyPort     int    `mapstructure:"proxy_port"`
	ManagePort    string `mapstructure:"-"`              // Deprecated: 运行时解析,绝不从文件读取
	Interface     string `mapstructure:"-"`              // Deprecated: 运行时解析,绝不从文件读取
	QMIDevice     string `mapstructure:"-"`              // Deprecated: 运行时解析,绝不从文件读取
	ControlDevice string `mapstructure:"-"`              // Deprecated: 运行时按 IMEI 现解析,绝不从文件读取
	MBIMTransport string `mapstructure:"mbim_transport"` // MBIM 传输: auto|proxy|direct，默认 auto
	QMIUseProxy   bool   `mapstructure:"qmi_use_proxy"`  // 是否通过 libqmi qmi-proxy 打开 QMI 控制口
	// 可选：qmi-proxy abstract socket 名称和可执行文件路径。留空使用 quectel-qmi-go 默认值。
	QMIProxyPath       string `mapstructure:"qmi_proxy_path"`
	QMIProxyExecutable string `mapstructure:"qmi_proxy_executable"`
	ESIMTransport      string `mapstructure:"esim_transport"` // eSIM 传输通道: at|qmi|mbim|pcsc，默认 at
	DeviceBackend      string `mapstructure:"device_backend"` // 设备后端模式: at|qmi|mbim|pcsc，默认 at
	PCSCReaderName     string `mapstructure:"pcsc_reader_name"`
	PCSCUSBPath        string `mapstructure:"pcsc_usb_path"`
	SIMPINEnv          string `mapstructure:"sim_pin_env"`
	USBNetMode         *int   `mapstructure:"usbnet_mode"` // 可选：用于校验/设置 Quectel USBNET 模式
	// ESIMSwitch controls deterministic eSIM switch behavior. Zero values preserve current behavior.
	ESIMSwitch ESIMSwitchConfig `mapstructure:"esim_switch"`

	OperatorSelectionMode string `mapstructure:"operator_selection_mode"`
	OperatorSelectionPLMN string `mapstructure:"operator_selection_plmn"`
	OperatorSelectionRAT  string `mapstructure:"operator_selection_rat"`

	// Serial config
	BaudRate int    `mapstructure:"baud_rate"`
	DataBits int    `mapstructure:"data_bits"`
	StopBits int    `mapstructure:"stop_bits"`
	Parity   string `mapstructure:"parity"`

	// 以下为运行时有效策略（投影自 card_policies，按 ICCID），不再从配置文件加载
	APN             string `mapstructure:"-"`
	NetworkEnabled  bool   `mapstructure:"-"`
	IPVersion       string `mapstructure:"-"`
	VoWiFiEnabled   bool   `mapstructure:"-"`
	AirplaneEnabled bool   `mapstructure:"-"`
	ConnectHoldRF   bool   `mapstructure:"-"` // USB 热插/控制口重建时暂扣射频，不落文件
	SMSEnabled      bool   `mapstructure:"-"` // SMS 恒开，运行时强制 true
	PhoneMode       string `mapstructure:"-"` // wifi | cellular | volte
	DataStrategy    string `mapstructure:"-"` // always | on_demand

	// USB Audio (自动发现，无需手动配置)
	AudioDevice string `mapstructure:"-"` // Deprecated: 运行时解析,绝不从文件读取
}

type TelegramConfig struct {
	Enabled       bool   `mapstructure:"enabled"`
	BotToken      string `mapstructure:"bot_token"`
	ChatID        int64  `mapstructure:"chat_id"`
	AdminID       int64  `mapstructure:"admin_id"`
	RecordingMode string `mapstructure:"recording_mode"`
	BaseURL       string `mapstructure:"base_url"` // 反向代理地址 (例如 https://api.telegram.org/bot%s/%s)
	Proxy         string `mapstructure:"proxy"`    // HTTP 代理地址 (例如 http://127.0.0.1:7890)
}

// TelegramCallConfig 来电转接到 Telegram 通话、以及从 Telegram 外拨的配置。
//
// api_hash、target 等值手工编辑时请加引号：未加引号的纯数字或带 + 的号码会被
// YAML 解析成数字。
type TelegramCallConfig struct {
	Enabled bool `mapstructure:"enabled"`
	// APIID / APIHash 来自 my.telegram.org 的应用凭据。
	APIID   int    `mapstructure:"api_id"`
	APIHash string `mapstructure:"api_hash"`
	// Target 是接听人："@用户名"、"+8613800138000" 或数字用户 ID。
	Target string `mapstructure:"target"`
	// Proxy 是连接 Telegram 用的 SOCKS5 代理，例如 socks5://127.0.0.1:1080。
	Proxy string `mapstructure:"proxy"`
	// Devices 限定转接哪些设备的来电，留空表示全部。
	Devices []string `mapstructure:"devices"`
	// RingSeconds 是 Telegram 响铃多久无人接听后放弃转接。
	RingSeconds int `mapstructure:"ring_seconds"`
	// MediaPort 固定通话音频使用的 UDP 端口，便于在路由器上做端口转发；0 为随机。
	MediaPort int `mapstructure:"media_port"`
	// SessionFile 保存 Telegram 登录会话，等同于账号密码，请妥善保管。
	SessionFile string `mapstructure:"session_file"`
	// DialEnabled 允许接听人在聊天里发送 “/call 号码” 外拨。
	DialEnabled bool `mapstructure:"dial_enabled"`
	// DialDevice 是外拨使用的设备 ID；"sim" 为模拟设备（不会打出真实电话，需开启模拟通话）。
	DialDevice string `mapstructure:"dial_device"`
	// SimulationEnabled 允许模拟通话：发起模拟来电、在模拟设备上外拨，用于没有基带模块时演练。
	SimulationEnabled bool `mapstructure:"simulation_enabled"`
}

// FeishuConfig 飞书通知配置
type FeishuConfig struct {
	Enabled   bool     `mapstructure:"enabled"`
	AppID     string   `mapstructure:"app_id"`     // 飞书开放平台应用 App ID
	AppSecret string   `mapstructure:"app_secret"` // 飞书开放平台应用 App Secret
	ChatIDs   []string `mapstructure:"chat_ids"`   // 飞书群聊 chat_id 列表
	ChatID    string   `mapstructure:"chat_id"`    // 兼容旧配置：单个 chat_id
}

type QQConfig struct {
	Enabled   bool   `mapstructure:"enabled"`
	AppID     string `mapstructure:"app_id"`
	AppSecret string `mapstructure:"app_secret"`
	GroupIDs  string `mapstructure:"group_ids"`  // 逗号分隔的群组 OpenID
	DirectIDs string `mapstructure:"direct_ids"` // 逗号分隔的私聊 OpenID
}

type WeixinConfig struct {
	Enabled         bool     `mapstructure:"enabled"`
	BaseURL         string   `mapstructure:"base_url"`
	CDNBaseURL      string   `mapstructure:"cdn_base_url"`
	AllowedUserIDs  []string `mapstructure:"allowed_user_ids"`
	AllowedGroupIDs []string `mapstructure:"allowed_group_ids"`
}

type WeComBotConfig struct {
	Enabled         bool     `mapstructure:"enabled"`
	BotID           string   `mapstructure:"bot_id"`
	Secret          string   `mapstructure:"secret"`
	WebSocketURL    string   `mapstructure:"websocket_url"`
	AllowedUserIDs  []string `mapstructure:"allowed_user_ids"`
	AllowedGroupIDs []string `mapstructure:"allowed_group_ids"`
}

type WebhookConfig struct {
	Enabled         bool              `mapstructure:"enabled"`
	URLs            []string          `mapstructure:"urls"`
	Secret          string            `mapstructure:"secret"`
	TimeoutMs       int               `mapstructure:"timeout_ms"`
	RetryMax        int               `mapstructure:"retry_max"`
	TextTemplate    string            `mapstructure:"text_template"`
	PayloadTemplate string            `mapstructure:"payload_template"`
	Headers         map[string]string `mapstructure:"headers,omitempty" json:"headers,omitempty"`
}

type BarkConfig struct {
	Enabled bool     `mapstructure:"enabled"`
	URLs    []string `mapstructure:"urls"`
	Group   string   `mapstructure:"group"`
	Icon    string   `mapstructure:"icon"`
	Level   string   `mapstructure:"level"`
}

type EmailConfig struct {
	Enabled     bool     `mapstructure:"enabled"`
	UseSSL      bool     `mapstructure:"use_ssl"`
	SMTPHost    string   `mapstructure:"smtp_host"`
	SMTPPort    int      `mapstructure:"smtp_port"`
	Username    string   `mapstructure:"username"`
	Password    string   `mapstructure:"password"`
	FromAddress string   `mapstructure:"from_address"`
	ToAddresses []string `mapstructure:"to_addresses"`
}

type PushplusConfig struct {
	Enabled bool   `mapstructure:"enabled"`
	Token   string `mapstructure:"token"`
	Topic   string `mapstructure:"topic"`
	Channel string `mapstructure:"channel"`
}

type WeComConfig struct {
	Enabled         bool     `mapstructure:"enabled"`
	URLs            []string `mapstructure:"urls"`
	PayloadTemplate string   `mapstructure:"payload_template"`
}

type NotificationConfigs struct {
	Telegram TelegramConfig
	Feishu   FeishuConfig
	QQ       QQConfig
	Weixin   WeixinConfig
	WeComBot WeComBotConfig
	Webhook  WebhookConfig
	Bark     BarkConfig
	Email    EmailConfig
	Pushplus PushplusConfig
	WeCom    WeComConfig

	DeviceFilters map[string][]string
}

func Load(path string) (*Config, error) {
	viper.SetConfigFile(path)
	viper.SetConfigType("yaml")

	// 默认值设置
	viper.SetDefault("server.port", 7575)
	viper.SetDefault("system.openwrt_dynamic_interfaces", false)
	viper.SetDefault("system.auto_answer.audio_file", "data/phone/auto-answer.wav")
	viper.SetDefault("archive.base_path", "hideck")
	viper.SetDefault("archive.interval_hours", 24)
	viper.SetDefault("archive.retention_days", 30)
	viper.SetDefault("archive.include_sms", true)
	viper.SetDefault("archive.include_calls", true)
	viper.SetDefault("archive.include_recordings", true)
	viper.SetDefault("telegram.recording_mode", TelegramRecordingModeVoice)
	viper.SetDefault("telegram_call.enabled", false)
	viper.SetDefault("telegram_call.ring_seconds", 45)
	viper.SetDefault("telegram_call.session_file", "data/telegram-call/session.json")
	viper.SetDefault("telegram_call.dial_enabled", false)
	viper.SetDefault("telegram_call.dial_device", "")
	viper.SetDefault("telegram_call.simulation_enabled", false)
	viper.SetDefault("webhook.timeout_ms", 5000)
	viper.SetDefault("webhook.retry_max", 3)
	viper.SetDefault("webhook.text_template", DefaultWebhookTextTemplate)

	viper.SetDefault("bark.enabled", false)
	viper.SetDefault("bark.group", "hideck")
	viper.SetDefault("bark.level", "active")
	viper.SetDefault("email.enabled", false)
	viper.SetDefault("email.use_ssl", false)
	viper.SetDefault("pushplus.enabled", false)
	viper.SetDefault("wecom.enabled", false)
	viper.SetDefault("wecom.payload_template", DefaultWeComPayloadTemplate)
	viper.SetDefault("weixin.enabled", false)
	viper.SetDefault("weixin.base_url", "https://ilinkai.weixin.qq.com")
	viper.SetDefault("weixin.cdn_base_url", "https://novac2c.cdn.weixin.qq.com/c2c")
	viper.SetDefault("wecom_bot.enabled", false)
	viper.SetDefault("wecom_bot.websocket_url", "wss://openws.work.weixin.qq.com")
	viper.SetDefault("web.username", "admin")
	viper.SetDefault("web.password", "admin")
	// Missing values belong to legacy configurations, which always started HTTPS.
	// New installations explicitly set this to false in their generated template.
	viper.SetDefault("server.https_enabled", true)
	viper.SetDefault("server.https_port", 7576)
	viper.SetDefault("server.webrtc_udp_address", ":7580")
	viper.SetDefault("server.webrtc_public_host", "")
	viper.SetDefault("server.tls_data_dir", "data/tls")
	viper.SetDefault("vowifi.enabled", false)
	viper.SetDefault("vowifi.mode", "vowifi")
	viper.SetDefault("imscore.use_sipgo_udp", false)

	// 环境变量覆盖支持 (例如 PROXY_DEVICES_0_APN)
	viper.SetEnvPrefix("PROXY")
	viper.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	viper.AutomaticEnv()

	if err := viper.ReadInConfig(); err != nil {
		return nil, fmt.Errorf("读取配置文件失败: %w", err)
	}

	var cfg Config
	if err := viper.Unmarshal(&cfg); err != nil {
		return nil, fmt.Errorf("解析配置文件失败: %w", err)
	}
	cfg.Telegram.RecordingMode = NormalizeTelegramRecordingMode(cfg.Telegram.RecordingMode)
	if err := ValidateTelegramRecordingMode(cfg.Telegram.RecordingMode); err != nil {
		return nil, err
	}
	cfg.Web.PasswordSource = resolveWebPasswordSource()

	// 兼容旧版单值配置: feishu.chat_id
	if len(cfg.Feishu.ChatIDs) == 0 && strings.TrimSpace(cfg.Feishu.ChatID) != "" {
		cfg.Feishu.ChatIDs = []string{strings.TrimSpace(cfg.Feishu.ChatID)}
	}

	// 兼容 server.port 格式 (例如: 7575 和 :7575)
	if cfg.Server.Port != "" && !strings.Contains(cfg.Server.Port, ":") {
		cfg.Server.Port = ":" + cfg.Server.Port
	}
	if cfg.Server.HTTPSPort != "" && !strings.Contains(cfg.Server.HTTPSPort, ":") {
		cfg.Server.HTTPSPort = ":" + cfg.Server.HTTPSPort
	}
	return &cfg, nil
}

func resolveWebPasswordSource() WebPasswordSource {
	if value, exists := os.LookupEnv(WebPasswordEnvironmentVariable); exists && value != "" {
		return WebPasswordSourceEnvironment
	}
	if viper.InConfig("web.password") {
		return WebPasswordSourceConfigFile
	}
	return WebPasswordSourceDefault
}
