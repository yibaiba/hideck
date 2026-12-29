package device

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/iniwex5/vowifi-go/runtimehost"
	"github.com/iniwex5/vowifi-go/runtimehost/messaging"
	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/yibaiba/hideck/internal/apduarbiter"
	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/cardpolicy"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/esim"
	mbimcore "github.com/yibaiba/hideck/internal/mbim"
	"github.com/yibaiba/hideck/internal/mbn"
	"github.com/yibaiba/hideck/internal/modem"
	modemvoicehost "github.com/yibaiba/hideck/internal/modemvoice/host"
	"github.com/yibaiba/hideck/internal/pcsc"
	"github.com/yibaiba/hideck/internal/proxy/server"
	qmicore "github.com/yibaiba/hideck/internal/qmi"
	"github.com/yibaiba/hideck/internal/volte"
	"github.com/yibaiba/hideck/internal/vowifihost"
	"github.com/yibaiba/hideck/pkg/logger"
	"github.com/yibaiba/hideck/pkg/smscodec"

	qmimanager "github.com/iniwex5/quectel-qmi-go/pkg/manager"
	"github.com/iniwex5/quectel-qmi-go/pkg/qmi"
)

// smsMode 短信工作模式枚举
type smsMode int

const (
	smsModeAT     smsMode = iota // AT URC 驱动（+CMTI → AT+CMGR）
	smsModeQMI                   // QMI WMS 驱动（EventNewSMS + 定时轮询）
	smsModeVoWiFi                // IMS 驱动，AT/QMI 短信全禁
)

const qmiSMSStorageUnknown uint8 = 0xFF

type qmiSMSCore interface {
	OnNewSMSWithStorage(func(storage uint8, index uint32))
	OnNewSMSRaw(func(qmicore.RawSMSIndication))
	ListSMS(storageType uint8, tag qmi.MessageTagType) ([]struct {
		Index uint32
		Tag   qmi.MessageTagType
	}, error)
	ReadSMS(preferredStorage uint8, index uint32) (*qmimanager.DecodedSMS, error)
	WMSDeleteMessage(ctx context.Context, storageType uint8, index uint32) error
	AckRawSMS(ctx context.Context, info qmicore.RawSMSIndication, success bool) error
}

type liveSIMIdentityReader interface {
	GetICCIDLive(ctx context.Context) (string, error)
	GetIMSILive(ctx context.Context) (string, error)
}

type liveSIMSPNReader interface {
	GetNativeSPNLive(ctx context.Context) (string, error)
}

type liveSIMMetadataReader interface {
	GetSIMMetadataLive(ctx context.Context) (*backend.SIMMetadata, error)
}

type liveSIMIdentitySnapshot struct {
	ICCID     string
	IMSI      string
	NativeSPN string
	Metadata  *backend.SIMMetadata
}

type liveSIMIdentitySnapshotReader interface {
	ReadSIMIdentityLive(ctx context.Context) (liveSIMIdentitySnapshot, error)
}

const publicIPLookupWait = 6 * time.Second

const (
	defaultESIMPostSwitchMinDelay = time.Second
	qmiHealthFailureThreshold     = 3
	qmiHealthGraceAfterSwitch     = 2 * time.Minute
	qmiHealthGraceAfterReset      = 90 * time.Second
)

func (m smsMode) String() string {
	switch m {
	case smsModeAT:
		return "AT"
	case smsModeQMI:
		return "QMI"
	case smsModeVoWiFi:
		return "VoWiFi"
	default:
		return "unknown"
	}
}

type Worker struct {
	ID          string
	Config      config.DeviceConfig
	generation  uint64
	Modem       *modem.Manager
	Backend     backend.DeviceBackend // 双模后端接口（AT / QMI / Auto）
	QMICore     *qmicore.Manager
	MBIMCore    *mbimcore.Manager
	PCSCService *pcsc.Service
	netOverride NetworkController
	APDUArbiter *apduarbiter.Arbiter
	qmiSMS      qmiSMSCore
	// ESIMQMITransport 仅在未创建共享 QMI Core、但 eSIM 仍需走 QMI transport 时使用。
	// 复用 QMICore/QMI Core 场景下为 nil。
	ESIMQMITransport esim.QMIAPDUTransportLifecycle
	Proxy            *server.Server
	Pool             *Pool
	EsimMgr          *esim.Manager
	stop             chan struct{}
	stopOnce         sync.Once

	cachedIP            string
	cachedPublicIPv6    string
	cacheTime           time.Time
	cacheMu             sync.RWMutex
	state               deviceStateStore
	rotateMu            sync.Mutex // 防止并发换 IP
	consecutiveFailures int        // 连续切换失败次数

	publicIPRetryMu    sync.Mutex
	publicIPRetryCount int
	publicIPRetryTimer *time.Timer

	ipRefreshMu       sync.Mutex
	ipRefreshInFlight bool
	ipRefreshLast     time.Time

	qmiRegistrationMu       sync.Mutex
	qmiRegistrationInFlight bool
	qmiRegistrationRun      *registrationReconcileRun
	qmiCoreStarting         atomic.Bool
	qmiUSBUnstickUntil      atomic.Int64
	qmiLastUSBUnstick       atomic.Int64
	qmiUSBNeedsReauthorize  atomic.Bool
	cellularRadioSuppressed atomic.Bool

	// qmiBootGateReady 记录「模组自报开机完成」的起始时间：CPIN READY 之后
	// 还要连续稳定一段窗口才允许打开控制口（见 qmi_boot_gate.go）。
	qmiBootGateMu    sync.Mutex
	qmiBootGateReady time.Time

	// AT 口活性缓存：配置/快照里的主 AT 口可能在模组异常复位后失效，需要在
	// 本设备的候选串口里重新探测（见 at_port_live.go）。
	atPortLiveMu sync.Mutex
	atPortLive   string
	atPortLiveAt time.Time

	operatorScanMu      sync.Mutex
	operatorScanCurrent OperatorScanResult
	operatorScanCancel  context.CancelFunc
	operatorScanActive  bool

	reassembler      *smscodec.Reassembler
	storedSMSNotices storedSMSNotices

	// 短信工作模式：AT / QMI / VoWiFi（三模完全隔离）。MBIM 网络使用 AT 短信模式。
	smsMode smsMode

	// 记录离开 VoWiFi 后是否应按配置恢复数据网络。
	restoreNetworkAfterVoWiFi bool

	healthMu                  sync.Mutex
	healthConsecutiveFailures int
	healthGraceUntil          time.Time
	healthSnapshot            HealthSnapshot

	streamSubs          atomic.Int32 // 单设备的流订阅计数器
	uimIndicationsReady atomic.Bool  // worker 完成启动注册后才处理 UIM 事件触发的重扫/重载
	// switchEvents receives UIM indications for the active eSIM switch; nil outside switch convergence.
	switchEvents atomic.Pointer[switchEventSource]
	// Protected by the device transition lock. Identity can be ready while
	// policy and phone recovery for this exact SIM are still outstanding.
	pendingSwitchRecovery *policyOwner
}

type workerLifecycleOwner struct {
	worker     *Worker
	generation uint64
}

type Pool struct {
	// qmiUSBUnsticks keeps the last USB control-plane reset per USB path. A
	// reset drops the modem and the Worker is rebuilt, so the cooldown cannot
	// live on the Worker alone (hideck#94: 173 resets about 38 s apart).
	qmiUSBUnsticksMu sync.Mutex
	qmiUSBUnsticks   map[string]*qmiUSBUnstickRecord

	// qmiWedgeReboots 记录每个 USB 路径最近一次「CTL 失步 → AT+CFUN=1,1 模组
	// 复位」。与 qmiUSBUnsticks 同理：复位后 Worker 会被重建，冷却必须挂在
	// Pool 上，否则新 Worker 会立刻再来一次。
	qmiWedgeRebootsMu sync.Mutex
	qmiWedgeReboots   map[string]*qmiWedgeRebootRecord

	// modemPostResetAt 记录每个 USB 路径最近一次「我们自己主动复位模组」的时刻。
	modemPostResetMu sync.Mutex
	modemPostResetAt map[string]time.Time

	mbnService      *mbn.Service
	outboundLimiter OutboundLimiter
	workers         map[string]*Worker
	rebuilding      map[string]bool // 标记设备是否正在重载
	// rebuildAttempt 记录每个设备最近一次 AddWorkerFromConfig 尝试的递增 token。
	// 用于让启动看门狗超时强制释放 rebuilding 后，滞后完成的旧启动流程能识别自己
	// 已被新一轮尝试取代，从而放弃注册而不是用过期路径覆盖最新状态。
	rebuildAttempt map[string]uint64
	// workerGenerations records the latest accepted worker generation per device.
	// It prevents stale callbacks from an old Worker from driving recovery for a newer Worker.
	workerGenerations map[string]uint64
	transportRecovery *TransportRecoveryController
	// modemRebootRecovering 只用于模组重启恢复去重；不能复用 rebuilding，
	// 否则恢复扫描内的 AddWorkerFromConfig 会被自己的标记挡住。
	modemRebootRecovering     map[string]bool
	modemRebootWakeups        map[string]chan struct{}
	modemRebootCancels        map[string]chan struct{}
	modemRebootGeneration     map[string]uint64
	cfg                       *config.Config
	managedDeviceSource       func() []config.DeviceConfig
	notifier                  Notifier
	mu                        sync.RWMutex
	managedMutationMu         sync.Mutex
	managedMutations          map[string]*managedDeviceMutation
	voWiFiStartNextID         uint64
	voWiFiStartMu             sync.Mutex
	voWiFiStarts              map[string]*VoWiFiStartTask
	voWiFiStartsLive          map[*VoWiFiStartTask]struct{} // launched, command not returned yet (replaced ones too)
	policyTransitionsMu       sync.Mutex
	policyTransitions         map[string]*policyTransition
	cardPolicyCommitsMu       sync.Mutex
	cardPolicyCommits         map[string]*sync.Mutex // by canonical ICCID; see cardPolicyCommitFor
	cardPolicyClaims          map[string]map[*CardPolicyFieldClaim]struct{}
	policyPendingMu           sync.Mutex
	policyPending             map[string]*pendingPolicyApply
	policyPendingRoundHook    func() // tests: runs before each continued round
	policyPendingEndHook      func() // tests: runs before a continuation checks whether to end
	dataStartRegisteredHook   func() // tests: runs after a policy data start's registration wait
	airplanePreparedHook      func() // tests: runs after flight mode stopped registration, before the effect
	ctx                       context.Context
	cancel                    context.CancelFunc
	dataConnectHandlersMu     sync.RWMutex
	dataConnectHandlers       []func(deviceID string)
	inboundSMSHandlersMu      sync.RWMutex
	inboundSMSHandlers        []InboundSMSHandler
	rescanAndReconnectForTest func() error

	voiceGateway           *voicehost.Gateway
	volteCtl               *volte.Controller
	modemVoiceCtl          *modemvoicehost.Controller
	nativeVoLTEScheduleMu  sync.Mutex
	nativeVoLTEScheduled   map[string]*nativeVoLTEStart
	nativeVoLTETransitions map[string]*nativeVoLTETransition
	atPortMu               sync.Mutex
	atPortLocks            map[string]chan struct{}
	openATSession          func(string) (atSerialSession, error)

	// VoWiFi host 侧整合（多实例）
	vowifiHost         *vowifihost.Manager
	lifecycle          *lifecycleCoordinator
	simEventMu         sync.Mutex
	simEventTimers     map[string]*time.Timer
	deviceEventWakeMu  sync.Mutex
	deviceEventWakeups map[string]*deviceEventRecoverWakeup

	switchMu         sync.Mutex
	switchingDevices map[string]bool
	switchContexts   map[string]esimSwitchContext
	switchTokens     map[string]uint64
	// switchWatches: per device, one watch for each SwitchESIMProfileAndWait
	// waiting there, with the outcome of each switch begun meanwhile, by token.
	// Under switchMu.
	switchWatches map[string][]*esimSwitchWatch
	switchSeq     uint64
	// switchWaitPollHook, for tests, runs in SwitchESIMProfileAndWait before
	// each observation of its switch, outside the transition lock.
	switchWaitPollHook func()
	// switchWaitObserveHook, for tests, runs inside an observation, holding the
	// transition lock, between reading the epoch and reading the outcome.
	switchWaitObserveHook func()

	lebaraRecoverMu sync.Mutex
	lebaraRecover   map[string]*lebaraUKIdentityRecoverState

	// routedSMS test overrides; nil in production.
	routedVoWiFiSMSSend func(context.Context, string, string, string, smscodec.SubmitOptions) (messaging.SendOutcome, error)
	routedCSSMSSend     func(string, string, string) error

	vowifiMWIMu sync.RWMutex
	vowifiMWI   map[string]VoWiFiMWIState

	smscCacheMu sync.RWMutex
	smscCache   map[string]string

	// 概览监控页面流定阅数统计
	overviewSubs atomic.Int32

	// 热插拔监听
	udevWatcher            *UdevWatcher
	rescanMu               sync.Mutex
	startOnce              sync.Once
	policyResolver         cardpolicy.Resolver
	smsIdentities          smsIdentityStore
	dynamicInterfaceMapper DynamicInterfaceMapper
	// runtimeQMIAttachments 记住 Worker 上次成功用过的 QMI 路径。
	// 配置文件不持久化 control_device，拔掉 Worker 后恢复只能靠这份内存快照做路径兜底。
	runtimeQMIAttachments map[string]config.DeviceConfig
	pcscReaderClaims      map[*Worker]pcsc.Reader
	pcscService           *pcsc.Service
	pcscReconcileMu       sync.Mutex
}

func NewPool(cfg *config.Config) *Pool {
	return NewPoolWithDynamicInterfaceMapper(cfg, disabledDynamicInterfaceMapper{})
}

func NewPoolWithDynamicInterfaceMapper(cfg *config.Config, mapper DynamicInterfaceMapper) *Pool {
	ctx, cancel := context.WithCancel(context.Background())
	if mapper == nil {
		mapper = disabledDynamicInterfaceMapper{}
	}
	p := &Pool{
		workers:                make(map[string]*Worker),
		rebuilding:             make(map[string]bool),
		rebuildAttempt:         make(map[string]uint64),
		workerGenerations:      make(map[string]uint64),
		managedMutations:       make(map[string]*managedDeviceMutation),
		modemRebootRecovering:  make(map[string]bool),
		modemRebootWakeups:     make(map[string]chan struct{}),
		modemRebootCancels:     make(map[string]chan struct{}),
		modemRebootGeneration:  make(map[string]uint64),
		cfg:                    cfg,
		ctx:                    ctx,
		cancel:                 cancel,
		vowifiHost:             vowifihost.NewManager(),
		simEventTimers:         make(map[string]*time.Timer),
		deviceEventWakeups:     make(map[string]*deviceEventRecoverWakeup),
		switchingDevices:       make(map[string]bool),
		switchContexts:         make(map[string]esimSwitchContext),
		switchTokens:           make(map[string]uint64),
		lebaraRecover:          make(map[string]*lebaraUKIdentityRecoverState),
		lifecycle:              newLifecycleCoordinator(),
		smsIdentities:          databaseSMSIdentityStore{},
		dynamicInterfaceMapper: mapper,
		pcscService:            pcsc.New(),
		runtimeQMIAttachments:  make(map[string]config.DeviceConfig),
		vowifiMWI:              make(map[string]VoWiFiMWIState),
		smscCache:              make(map[string]string),
		atPortLocks:            make(map[string]chan struct{}),
		openATSession:          openDeviceATSession,
	}
	p.managedDeviceSource = newManagedDeviceSource(cfg)
	p.transportRecovery = NewTransportRecoveryController(p)
	p.voWiFiHost().ConfigureAdapter(p)
	p.voWiFiHost().ConfigureRuntimeRecycleHandler(p.handleVoWiFiRuntimeRecycle)
	p.voWiFiHost().ConfigureRuntimeDependencies(p.GetVoiceGateway(), vowifiDeliveryStore{}, poolVoWiFiRuntimeDispatcher{pool: p})
	p.volteCtl = volte.NewController(p)
	p.modemVoiceCtl = p.newModemVoiceController()

	return p
}

func newManagedDeviceSource(cfg *config.Config) func() []config.DeviceConfig {
	// The production pool follows config reloads; isolated pools retain their injected source.
	if cfg != nil && cfg == config.GetConfig() {
		return func() []config.DeviceConfig {
			return append([]config.DeviceConfig(nil), config.ListDevices()...)
		}
	}
	return func() []config.DeviceConfig {
		if cfg == nil {
			return nil
		}
		return append([]config.DeviceConfig(nil), cfg.Devices...)
	}
}

func (p *Pool) managedDevices() []config.DeviceConfig {
	if p == nil || p.managedDeviceSource == nil {
		return nil
	}
	return p.managedDeviceSource()
}

func (p *Pool) OnDataConnected(handler func(deviceID string)) {
	if p == nil || handler == nil {
		return
	}
	p.dataConnectHandlersMu.Lock()
	p.dataConnectHandlers = append(p.dataConnectHandlers, handler)
	p.dataConnectHandlersMu.Unlock()
}

func (p *Pool) notifyDataConnected(deviceID string) {
	if p == nil {
		return
	}
	p.dataConnectHandlersMu.RLock()
	handlers := append([]func(string){}, p.dataConnectHandlers...)
	p.dataConnectHandlersMu.RUnlock()
	for _, handler := range handlers {
		h := handler
		go h(deviceID)
	}
}

func (p *Pool) nextWorkerGenerationLocked(deviceID string) uint64 {
	if p.workerGenerations == nil {
		p.workerGenerations = make(map[string]uint64)
	}
	next := p.workerGenerations[deviceID] + 1
	p.workerGenerations[deviceID] = next
	return next
}

func (p *Pool) assignWorkerGeneration(worker *Worker) uint64 {
	if p == nil || worker == nil {
		return 0
	}
	p.mu.Lock()
	generation := p.nextWorkerGenerationLocked(worker.ID)
	p.mu.Unlock()
	worker.generation = generation
	return generation
}

func (p *Pool) captureWorkerLifecycleOwner(deviceID string) workerLifecycleOwner {
	if p == nil {
		return workerLifecycleOwner{}
	}
	worker := p.GetWorker(strings.TrimSpace(deviceID))
	if worker == nil {
		return workerLifecycleOwner{}
	}
	return workerLifecycleOwner{worker: worker, generation: worker.generation}
}

func (p *Pool) workerLifecycleOwnerCurrent(owner workerLifecycleOwner) bool {
	if p == nil || owner.worker == nil {
		return false
	}
	current := p.GetWorker(owner.worker.ID)
	return current == owner.worker && current.generation == owner.generation
}

func (p *Pool) registerWorkerStarting(worker *Worker) error {
	return p.registerWorkerStartingChecked(worker, nil)
}

// check runs under p.mu with publication so physical resource claims also
// exclude other workers that are still initializing.
func (p *Pool) registerWorkerStartingChecked(worker *Worker, check func() error) error {
	if p == nil || worker == nil || strings.TrimSpace(worker.ID) == "" {
		return fmt.Errorf("worker_nil")
	}
	transition := p.policyTransitionFor(worker.ID)
	transition.Lock()
	defer transition.Unlock()
	p.mu.Lock()
	if current := p.workers[worker.ID]; current != nil && current != worker {
		p.mu.Unlock()
		return fmt.Errorf("设备已存在")
	}
	if check != nil {
		if err := check(); err != nil {
			p.mu.Unlock()
			return err
		}
	}
	if worker.generation == 0 {
		worker.generation = p.nextWorkerGenerationLocked(worker.ID)
	}
	generation := worker.generation
	if p.transportRecovery != nil {
		p.transportRecovery.SetWorkerGeneration(worker.ID, generation)
	}
	p.workers[worker.ID] = worker
	p.mu.Unlock()
	return nil
}

func (p *Pool) removeWorkerRegistrationIfCurrent(worker *Worker) {
	if p == nil || worker == nil || strings.TrimSpace(worker.ID) == "" {
		return
	}
	transition := p.policyTransitionFor(worker.ID)
	transition.Lock()
	defer transition.Unlock()
	p.mu.Lock()
	if current := p.workers[worker.ID]; current == worker {
		delete(p.workers, worker.ID)
	}
	p.mu.Unlock()
	p.cancelNativeVoLTEWorkerStart(worker)
}

func (w *Worker) IncStreamSub() {
	w.streamSubs.Add(1)
}

func (w *Worker) DecStreamSub() {
	w.streamSubs.Add(-1)
}

func (w *Worker) StreamSubCount() int32 {
	return w.streamSubs.Load()
}

func normalizeNotifier(n Notifier) Notifier {
	if n == nil {
		return nil
	}
	v := reflect.ValueOf(n)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Ptr, reflect.Slice:
		if v.IsNil() {
			return nil
		}
	}
	return n
}

func (p *Pool) getNotifier() Notifier {
	p.mu.RLock()
	n := p.notifier
	p.mu.RUnlock()
	return normalizeNotifier(n)
}

func (p *Pool) SetNotifier(n Notifier) {
	n = normalizeNotifier(n)

	p.mu.Lock()
	p.notifier = n
	p.mu.Unlock()

	instances := p.voWiFiHost().Instances()
	apps := make([]*runtimehost.Instance, 0, len(instances))
	for _, app := range instances {
		apps = append(apps, app)
	}

	for _, app := range apps {
		if n == nil {
			app.SetNotifier(nil)
			app.SetSMSNotifier(nil)
			continue
		}
		notifier := n
		app.SetNotifier(func(msg string) {
			notifier.NotifyRaw(msg)
		})
		app.SetSMSNotifier(func(deviceID, sender, content string, ts time.Time) {
			if withSource, ok := notifier.(SMSSourceNotifier); ok {
				withSource.NotifySMSWithSource(deviceID, sender, content, "VoWiFi", ts)
				return
			}
			notifier.NotifySMS(deviceID, sender, content, ts)
		})
	}
}

// IsESIMSwitching reports whether the specified device is in an eSIM switch flow.
func (p *Pool) IsESIMSwitching(deviceID string) bool {
	p.switchMu.Lock()
	defer p.switchMu.Unlock()
	return p.switchingDevices[deviceID]
}

func atRadioReadOptionsForReason(reason string) ATRadioReadOptions {
	switch strings.TrimSpace(reason) {
	case "overview_detail", "startup_post_apply", "startup_warm_runtime", "startup_radio_warmup", "manual_refresh":
		return ATRadioReadOptions{Attempts: 3, Delay: 500 * time.Millisecond}
	default:
		return ATRadioReadOptions{Attempts: 1}
	}
}

func (w *Worker) collectRuntimeStatus(ctx context.Context, reason string) modem.DeviceStatus {
	if w.Backend != nil && w.Backend.Mode() != "at" {
		if ctx == nil {
			ctx = context.Background()
		}

		status := modem.DeviceStatus{}
		var mu sync.Mutex
		var wg sync.WaitGroup

		call := func(f func()) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				f()
			}()
		}

		call(func() {
			if v, err := w.Backend.GetIMEI(ctx); err == nil {
				mu.Lock()
				status.IMEI = v
				mu.Unlock()
			}
		})
		call(func() {
			if v, err := w.Backend.GetRevision(ctx); err == nil {
				mu.Lock()
				status.Firmware = v
				mu.Unlock()
			}
		})
		call(func() {
			if sig, err := w.Backend.GetSignalInfo(ctx); err == nil && sig != nil {
				mu.Lock()
				status.SignalDBM = backend.DisplaySignalDBM(sig.RSSI, sig.RSRP)
				status.SignalRSRP = sig.RSRP
				status.SignalRSRQ = sig.RSRQ
				status.SignalSINR = sig.SINR
				status.NR5GSignalSINR = sig.NR5GSINR
				mu.Unlock()
			}
		})
		call(func() {
			if ss, err := w.Backend.GetServingSystem(ctx); err == nil && ss != nil {
				mu.Lock()
				status.Operator = ss.Operator
				status.NetworkMode = ss.NetworkMode
				status.NetworkDuplex = ss.NetworkDuplex
				status.RadioBand = ss.RadioBand
				status.RadioChannel = ss.RadioChannel
				status.RegStatus = ss.RegStatus
				status.RegStatusText = ss.RegStatusText
				status.PSAttached = ss.PSAttached
				status.LAC = ss.LAC
				status.CellID = ss.CellID
				mu.Unlock()
			}
		})
		call(func() {
			if inserted, err := w.Backend.IsSimInserted(ctx); err == nil {
				mu.Lock()
				status.SimInserted = inserted
				mu.Unlock()
			}
		})
		call(func() {
			if opMode, err := w.Backend.GetOperatingMode(ctx); err == nil {
				m := int(opMode)
				mu.Lock()
				status.OperatingMode = &m
				mu.Unlock()
			}
		})

		wg.Wait()
		return status
	}

	status := modem.DeviceStatus{}
	if w.Modem != nil {
		status = w.Modem.GetFullStatus()
	}
	if w.Modem != nil {
		snapshot := ReadATRadioSnapshot(ctx, w.Modem, atRadioReadOptionsForReason(reason))
		status = snapshot.ApplyToStatus(status)
	}
	if w.Backend != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		if opMode, err := w.Backend.GetOperatingMode(ctx); err == nil {
			m := int(opMode)
			status.OperatingMode = &m
		}
	}
	status.ICCID = ""
	status.IMSI = ""
	return status
}

func (w *Worker) RefreshRuntime(ctx context.Context, reason string) error {
	if w == nil {
		return fmt.Errorf("worker_nil")
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
	}

	status := w.collectRuntimeStatus(ctx, reason)
	healthy := w.IsDeviceHealthy()

	w.cacheMu.Lock()
	updated := w.mergeRuntimeStateLocked(status, healthy)
	if !updated {
		w.state.Meta.Healthy = healthy
	}
	w.cacheMu.Unlock()
	return nil
}

type liveSIMIdentityRefreshResult struct {
	ICCID string
	IMSI  string
}

func (w *Worker) RefreshIdentityLive(ctx context.Context, reason string) error {
	_, err := w.refreshIdentityLive(ctx, reason)
	return err
}

func (w *Worker) refreshIdentityLive(ctx context.Context, reason string) (liveSIMIdentityRefreshResult, error) {
	return w.refreshIdentityLiveWithPresence(ctx, reason, false)
}

func (w *Worker) refreshIdentityLiveWithPresence(ctx context.Context, reason string, presenceConfirmed bool) (liveSIMIdentityRefreshResult, error) {
	if w == nil {
		return liveSIMIdentityRefreshResult{}, fmt.Errorf("worker_nil")
	}
	if w.Backend == nil {
		return liveSIMIdentityRefreshResult{}, fmt.Errorf("backend_not_available")
	}
	reader, ok := w.Backend.(liveSIMIdentityReader)
	if !ok {
		return liveSIMIdentityRefreshResult{}, fmt.Errorf("live_identity_not_supported")
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
	}

	strictSIMIdentity := w.atDeviceRules().strictSIMIdentity
	var generation uint64
	if strictSIMIdentity {
		generation = w.SIMIdentityGeneration()
	}
	if strictSIMIdentity && !presenceConfirmed {
		inserted, err := w.Backend.IsSimInserted(ctx)
		if err != nil {
			if errors.Is(err, modem.ErrSIMPINRequired) {
				w.recordStrictSIMLock(generation, reason)
			}
			return liveSIMIdentityRefreshResult{}, err
		}
		if !inserted {
			w.recordStrictSIMAbsence(generation, reason)
			return liveSIMIdentityRefreshResult{}, errATNoSIM
		}
	}

	iccid, imsi, nativeSPN := "", "", ""
	var simMetadata *backend.SIMMetadata
	spnReadOK, metadataReadOK := false, false
	if snapshotReader, supported := w.Backend.(liveSIMIdentitySnapshotReader); supported {
		snapshot, err := snapshotReader.ReadSIMIdentityLive(ctx)
		if err != nil {
			if strictSIMIdentity {
				w.degradeStrictSIMIdentity(generation, reason, err)
			}
			return liveSIMIdentityRefreshResult{}, err
		}
		iccid = strings.TrimSpace(snapshot.ICCID)
		imsi = strings.TrimSpace(snapshot.IMSI)
		nativeSPN = strings.TrimSpace(snapshot.NativeSPN)
		simMetadata = snapshot.Metadata
		spnReadOK = true
		metadataReadOK = true
	} else if v, err := reader.GetICCIDLive(ctx); err == nil {
		iccid = strings.TrimSpace(v)
		if iccid == "" {
			logger.Debug("读取 ICCID 为空", "device", w.ID, "reason", reason)
		}
	} else {
		logger.Debug("读取 ICCID 失败", "device", w.ID, "reason", reason, "err", err)
	}
	if _, supported := w.Backend.(liveSIMIdentitySnapshotReader); !supported {
		if v, err := reader.GetIMSILive(ctx); err == nil {
			imsi = strings.TrimSpace(v)
			if imsi == "" {
				logger.Debug("读取 IMSI 为空", "device", w.ID, "reason", reason)
			}
		} else {
			logger.Debug("读取 IMSI 失败", "device", w.ID, "reason", reason, "err", err)
		}
		if spnReader, ok := w.Backend.(liveSIMSPNReader); ok {
			if v, err := spnReader.GetNativeSPNLive(ctx); err == nil {
				nativeSPN = strings.TrimSpace(v)
				spnReadOK = true
			} else {
				logger.Debug("读取 EF_SPN 失败", "device", w.ID, "reason", reason, "err", err)
			}
		}
		if metadataReader, ok := w.Backend.(liveSIMMetadataReader); ok {
			if meta, err := metadataReader.GetSIMMetadataLive(ctx); err == nil {
				simMetadata = meta
				metadataReadOK = true
			}
		}
	}
	if strictSIMIdentity && (iccid == "" || imsi == "") {
		err := errors.New("live_identity_incomplete")
		w.degradeStrictSIMIdentity(generation, reason, err)
		return liveSIMIdentityRefreshResult{}, err
	}
	_, snapshotSupported := w.Backend.(liveSIMIdentitySnapshotReader)
	if !snapshotSupported && (simMetadata == nil ||
		strings.TrimSpace(simMetadata.NativeMCC) == "" ||
		strings.TrimSpace(simMetadata.NativeMNC) == "") {
		if mcc, mnc, err := w.Backend.GetNativeMCCMNC(ctx); err == nil {
			mcc = strings.TrimSpace(mcc)
			mnc = strings.TrimSpace(mnc)
			if mcc != "" && mnc != "" {
				if simMetadata == nil {
					simMetadata = &backend.SIMMetadata{}
				}
				simMetadata.NativeMCC = mcc
				simMetadata.NativeMNC = mnc
				metadataReadOK = true
			}
		} else {
			logger.Debug("读取 SIM 归属 MCC/MNC 失败", "device", w.ID, "reason", reason, "err", err)
		}
	}
	imei := ""
	if (iccid == "" || imsi == "") && !strictSIMIdentity {
		if ident, atErr := probeWorkerATIdentity(ctx, w); atErr == nil {
			if iccid == "" {
				iccid = strings.TrimSpace(ident.ICCID)
			}
			if imsi == "" {
				imsi = strings.TrimSpace(ident.IMSI)
			}
			imei = strings.TrimSpace(ident.IMEI)
			if iccid != "" && imsi != "" {
				logger.Info("QMI 身份不完整，已用 AT 口补齐 SIM",
					"device", w.ID, "reason", reason, "at", w.ResolvedATPort())
			}
		} else if atErr != nil && !errors.Is(atErr, errATIdentityUnavailable) {
			logger.Debug("AT 身份回退失败", "device", w.ID, "reason", reason, "err", atErr)
		}
	}
	if imei == "" {
		imei = strings.TrimSpace(w.Config.ModemIMEI)
	}
	if (simMetadata == nil || strings.TrimSpace(simMetadata.NativeMCC) == "" ||
		strings.TrimSpace(simMetadata.NativeMNC) == "") && imsi != "" {
		if mcc, mnc, _, _, err := modem.HomeMCCMNCFromIMSIAndEFAD(imsi, nil); err == nil {
			if simMetadata == nil {
				simMetadata = &backend.SIMMetadata{}
			}
			if strings.TrimSpace(simMetadata.NativeMCC) == "" {
				simMetadata.NativeMCC = mcc
			}
			if strings.TrimSpace(simMetadata.NativeMNC) == "" {
				simMetadata.NativeMNC = mnc
			}
			metadataReadOK = true
		}
	}
	result := liveSIMIdentityRefreshResult{ICCID: iccid, IMSI: imsi}
	if iccid == "" && imsi == "" && nativeSPN == "" && !hasSIMMetadata(simMetadata) {
		return result, fmt.Errorf("live_identity_empty")
	}

	now := time.Now()
	w.cacheMu.Lock()
	if strictSIMIdentity && w.state.Identity.Generation != generation {
		w.cacheMu.Unlock()
		return liveSIMIdentityRefreshResult{}, ErrSMSIdentityTransitioning
	}
	identityIncomplete := (iccid == "") != (imsi == "")
	hasCachedIdentity := strings.TrimSpace(w.state.Identity.ICCID) != "" ||
		strings.TrimSpace(w.state.Identity.IMSI) != ""
	if identityIncomplete && hasCachedIdentity {
		err := fmt.Errorf("live_identity_incomplete")
		w.state.Identity.LastReason = strings.TrimSpace(reason)
		w.state.Identity.LastError = err.Error()
		w.state.Meta.IdentityUpdatedAt = now
		w.state.Meta.UpdatedAt = now
		w.cacheMu.Unlock()
		return result, err
	}
	phase := w.state.Identity.Phase
	targetICCID := normalizeSIMIdentityForCompare(w.state.Identity.TargetICCID)
	if targetICCID != "" && (phase == simIdentityPhaseTransitioning || phase == simIdentityPhaseDegraded) &&
		normalizeSIMIdentityForCompare(iccid) != targetICCID {
		err := fmt.Errorf("live_identity_target_not_active")
		w.state.Identity.LastReason = strings.TrimSpace(reason)
		w.state.Identity.LastError = err.Error()
		w.state.Meta.IdentityUpdatedAt = now
		w.state.Meta.UpdatedAt = now
		w.cacheMu.Unlock()
		return result, err
	}
	identityChangedForSPN := (iccid != "" && iccid != strings.TrimSpace(w.state.Identity.ICCID)) ||
		(imsi != "" && imsi != strings.TrimSpace(w.state.Identity.IMSI))
	// Physical swaps do not necessarily pass through the eSIM transition hook.
	// Retain a generation change even if the original ICCID later returns.
	iccidChanged := iccid != "" && w.state.Identity.ICCID != "" &&
		normalizeSIMIdentityForCompare(iccid) != normalizeSIMIdentityForCompare(w.state.Identity.ICCID)
	if iccidChanged || (strictSIMIdentity && imsi != "" && w.state.Identity.IMSI != "" &&
		imsi != strings.TrimSpace(w.state.Identity.IMSI)) {
		w.state.Identity.Generation++
	}
	if iccid != "" {
		w.state.Identity.ICCID = iccid
	}
	if imsi != "" {
		w.state.Identity.IMSI = imsi
	}
	if imei != "" {
		w.state.Identity.IMEI = imei
	}
	if nativeSPN != "" {
		w.state.Identity.NativeSPN = nativeSPN
	} else if identityChangedForSPN && spnReadOK {
		w.state.Identity.NativeSPN = ""
	}
	if w.mergeSIMMetadataLocked(simMetadata) || metadataReadOK {
		if identityChangedForSPN && !hasSIMMetadata(simMetadata) {
			w.clearSIMMetadataLocked()
		}
	} else if identityChangedForSPN {
		w.clearSIMMetadataLocked()
	}
	w.state.Identity.Ready = true
	w.state.Identity.Phase = simIdentityPhaseReady
	w.state.Identity.TargetICCID = ""
	w.state.Identity.LastReason = strings.TrimSpace(reason)
	w.state.Identity.LastError = ""
	w.state.Meta.IdentityUpdatedAt = now
	w.state.Meta.UpdatedAt = now
	w.cacheMu.Unlock()
	return result, nil
}

// bindQMIStateIndications 订阅 SIM 卡与驻网状态变化事件。
// 切卡场景的身份刷新已收敛到 post_switch_finalize 单路径，这里不再触发补刷新。
func (p *Pool) bindQMIStateIndications(worker *Worker) {
	if p == nil || worker == nil || worker.QMICore == nil {
		return
	}

	owner := workerLifecycleOwner{worker: worker, generation: worker.generation}
	worker.QMICore.OnSimStatusChanged(func() {
		logger.Info("[事件驱动] SIM 状态变化", "device", worker.ID)
		p.handleSIMStatusEventForOwner(owner, "qmi_sim_status", nil, "")
	})

	worker.QMICore.OnNASServingSystemChanged(func(info *qmi.ServingSystem) {
		p.handleNASServingSystemChanged(worker, info)
	})
}

func (p *Pool) handleNASServingSystemChanged(worker *Worker, info *qmi.ServingSystem) {
	if p == nil || worker == nil || !p.workerLifecycleOwnerCurrent(workerLifecycleOwner{worker: worker, generation: worker.generation}) {
		return
	}
	if worker.shouldAbortCellularRegistration() {
		if servingSystemIsCamped(info) {
			p.enterAirplaneModeFromPolicy(worker, "vowifi_uncamp")
		}
		return
	}
	if !shouldRecoverQMIRegistration(info) {
		return
	}
	if worker.StartQMIRegistrationReconcile(p.ctx, "nas_registration_lost") {
		logger.Info("[事件驱动] QMI 驻网状态需要恢复", "device", worker.ID, "registration_state", info.RegistrationState.String(), "ps_attached", info.PSAttached)
	}
}

func (p *Pool) bindMBIMStateIndications(worker *Worker) {
	if worker == nil || worker.MBIMCore == nil {
		return
	}

	owner := workerLifecycleOwner{worker: worker, generation: worker.generation}
	worker.MBIMCore.OnSimStatusChanged(func() {
		logger.Info("[事件驱动] MBIM SIM 状态变化", "device", worker.ID)
		p.handleSIMStatusEventForOwner(owner, "mbim_sim_status", nil, "")
	})
}

func (p *Pool) bindMBIMSlotIndications(worker *Worker) {
	if worker == nil || worker.MBIMCore == nil {
		return
	}
	owner := workerLifecycleOwner{worker: worker, generation: worker.generation}
	worker.MBIMCore.OnSlotStatus(func(slotIndex, state uint32) {
		logger.Debug("收到 MBIM 卡槽状态指示", "device", worker.ID, "slot", slotIndex, "state", state)
		p.wakeDesiredVoWiFiRecoverForOwner(owner, "mbim_slot_status")
	})
}

func (p *Pool) bindMBIMHealthIndications(worker *Worker) {
	if worker == nil || worker.MBIMCore == nil {
		return
	}
	owner := workerLifecycleOwner{worker: worker, generation: worker.generation}
	worker.MBIMCore.OnRecoveryExhausted(func(reason string, err error) {
		if !p.workerLifecycleOwnerCurrent(owner) {
			return
		}
		p.maybeScheduleTransportRebuild(worker, HealthLayerMBIM, reason, err)
	})
	worker.MBIMCore.OnHealth(func(event mbimcore.HealthEvent) {
		if !p.workerLifecycleOwnerCurrent(owner) {
			return
		}
		switch event.State {
		case mbimcore.HealthEventHealthy:
			worker.RecordWatchdogEvent(WatchdogEvent{
				Layer:     HealthLayerMBIM,
				State:     HealthStateHealthy,
				EventType: string(event.State),
				Reason:    event.Reason,
				At:        event.At,
			})
			worker.resetHealthFailureStreak()
		case mbimcore.HealthEventSuspect:
			worker.RecordWatchdogEvent(WatchdogEvent{
				Layer:     HealthLayerMBIM,
				State:     HealthStateSuspect,
				EventType: string(event.State),
				Reason:    event.Reason,
				At:        event.At,
			})
		case mbimcore.HealthEventRecovering:
			recoveryUntil := time.Now().Add(qmiHealthGraceAfterReset)
			worker.RecordWatchdogEvent(WatchdogEvent{
				Layer:         HealthLayerMBIM,
				State:         HealthStateRecovering,
				EventType:     string(event.State),
				Reason:        event.Reason,
				RecoveryUntil: recoveryUntil,
				At:            event.At,
			})
			if p.lifecycle != nil {
				p.lifecycle.BeginRecovery(worker.ID, LifecyclePhaseRecovering, event.Reason, qmiLifecycleRecoveryTTL)
			}
		}
	})
}

func (p *Pool) bindQMIHealthIndications(worker *Worker) {
	if worker == nil || worker.QMICore == nil {
		return
	}
	owner := workerLifecycleOwner{worker: worker, generation: worker.generation}
	worker.QMICore.OnRecoveryExhausted(func(reason string, err error) {
		if !p.workerLifecycleOwnerCurrent(owner) {
			return
		}
		p.maybeScheduleTransportRebuild(worker, HealthLayerQMI, reason, err)
	})
	worker.QMICore.OnHealthEvent(func(event qmicore.HealthEvent) {
		if !p.workerLifecycleOwnerCurrent(owner) {
			return
		}
		switch event.State {
		case qmicore.HealthEventHealthy:
			worker.RecordWatchdogEvent(WatchdogEvent{
				Layer:     HealthLayerQMI,
				State:     HealthStateHealthy,
				EventType: string(event.State),
				Reason:    event.Reason,
				At:        event.At,
			})
			worker.resetHealthFailureStreak()
		case qmicore.HealthEventSuspect:
			worker.RecordWatchdogEvent(WatchdogEvent{
				Layer:     HealthLayerQMI,
				State:     HealthStateSuspect,
				EventType: string(event.State),
				Reason:    event.Reason,
				At:        event.At,
			})
		case qmicore.HealthEventRecovering:
			recoveryUntil := time.Now().Add(qmiHealthGraceAfterReset)
			worker.RecordWatchdogEvent(WatchdogEvent{
				Layer:         HealthLayerQMI,
				State:         HealthStateRecovering,
				EventType:     string(event.State),
				Reason:        event.Reason,
				RecoveryUntil: recoveryUntil,
				At:            event.At,
			})
			if p != nil && p.lifecycle != nil {
				p.lifecycle.BeginRecovery(worker.ID, LifecyclePhaseRecovering, event.Reason, qmiLifecycleRecoveryTTL)
			}
		}
	})
}

func (p *Pool) handleSIMStatusEvent(deviceID, source string, insertedHint *bool, state string) {
	deviceID = strings.TrimSpace(deviceID)
	if p == nil || deviceID == "" {
		return
	}
	p.handleSIMStatusEventForOwner(p.captureWorkerLifecycleOwner(deviceID), source, insertedHint, state)
}

func (p *Pool) handleSIMStatusEventForOwner(owner workerLifecycleOwner, source string, insertedHint *bool, state string) {
	if p == nil || owner.worker == nil || !p.workerLifecycleOwnerCurrent(owner) {
		return
	}
	state = strings.ToUpper(strings.TrimSpace(state))
	pinHint := false
	if owner.worker.atDeviceRules().strictSIMIdentity {
		pinHint = modem.IsSIMPINRequiredState(state)
		if insertedHint != nil {
			if *insertedHint && !owner.worker.SIMIdentityConvergenceMatches("", 0) {
				return
			}
			if !*insertedHint {
				owner.worker.cacheMu.RLock()
				confirmedAbsent := owner.worker.state.Identity.LastError == "sim_removed"
				owner.worker.cacheMu.RUnlock()
				if confirmedAbsent {
					return
				}
			}
		} else if !pinHint && state != "READY" && state != "SIM REMOVED" && state != "SIM NOT INSERTED" {
			return
		}
	} else if (insertedHint != nil && *insertedHint) || state == "READY" {
		return
	}
	deviceID := owner.worker.ID

	p.simEventMu.Lock()
	if p.simEventTimers == nil {
		p.simEventTimers = make(map[string]*time.Timer)
	}
	if timer := p.simEventTimers[deviceID]; timer != nil {
		// A pending status check will already detect a live PIN lock.
		if pinHint {
			p.simEventMu.Unlock()
			return
		}
		timer.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(1500*time.Millisecond, func() {
		p.confirmSIMStatusForOwner(owner, source, timer, pinHint)
	})
	p.simEventTimers[deviceID] = timer
	p.simEventMu.Unlock()
}

var deviceEventRecoverWakeDelay = 500 * time.Millisecond

type deviceEventRecoverWakeup struct {
	timer   *time.Timer
	owner   workerLifecycleOwner
	sources map[string]struct{}
}

func (p *Pool) wakeDesiredVoWiFiRecoverFromDeviceEvent(deviceID, reason string) {
	if p == nil || p.ctx.Err() != nil {
		return
	}
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return
	}
	owner := p.captureWorkerLifecycleOwner(deviceID)
	p.wakeDesiredVoWiFiRecoverForOwner(owner, reason)
}

func (p *Pool) wakeDesiredVoWiFiRecoverForOwner(owner workerLifecycleOwner, reason string) {
	if p == nil || p.ctx.Err() != nil || owner.worker == nil || !p.workerLifecycleOwnerCurrent(owner) {
		return
	}
	deviceID := owner.worker.ID
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = vowifiDesiredReconcileReason
	}

	delay := deviceEventRecoverWakeDelay
	if delay < 0 {
		delay = 0
	}
	p.deviceEventWakeMu.Lock()
	if p.deviceEventWakeups == nil {
		p.deviceEventWakeups = make(map[string]*deviceEventRecoverWakeup)
	}
	state := p.deviceEventWakeups[deviceID]
	if state == nil || state.owner != owner {
		if state != nil && state.timer != nil {
			state.timer.Stop()
		}
		state = &deviceEventRecoverWakeup{owner: owner, sources: make(map[string]struct{})}
		p.deviceEventWakeups[deviceID] = state
	}
	state.sources[reason] = struct{}{}
	if state.timer == nil {
		state.timer = time.AfterFunc(delay, func() {
			p.flushDesiredVoWiFiRecoverFromDeviceEvent(deviceID, state)
		})
	} else {
		state.timer.Reset(delay)
	}
	p.deviceEventWakeMu.Unlock()
}

func (p *Pool) flushDesiredVoWiFiRecoverFromDeviceEvent(deviceID string, expected *deviceEventRecoverWakeup) {
	if p == nil || p.ctx.Err() != nil {
		return
	}
	p.deviceEventWakeMu.Lock()
	state := p.deviceEventWakeups[deviceID]
	if state == nil || state != expected {
		p.deviceEventWakeMu.Unlock()
		return
	}
	delete(p.deviceEventWakeups, deviceID)
	sources := make([]string, 0, len(state.sources))
	for source := range state.sources {
		sources = append(sources, source)
	}
	p.deviceEventWakeMu.Unlock()
	if len(sources) == 0 {
		return
	}
	transition := p.policyTransitionFor(deviceID)
	transition.Lock()
	defer transition.Unlock()
	if !p.workerLifecycleOwnerCurrent(state.owner) {
		return
	}
	sort.Strings(sources)
	reason := sources[0]
	if len(sources) > 1 {
		reason = "post_switch_event_wakeup"
		logger.Debug("VoWiFi 事件唤醒恢复已合并",
			"device", deviceID,
			"sources", sources,
			"reason", reason)
	}

	p.mu.RLock()
	worker := p.workers[deviceID]
	p.mu.RUnlock()
	shouldRecover := p.shouldReconcileVoWiFiForReason(worker, reason)
	if !shouldRecover {
		return
	}
	p.scheduleDesiredVoWiFiRecover(deviceID, reason, time.Now())
}

func (p *Pool) confirmSIMRemovedAndStopVoWiFi(deviceID, source string) {
	p.confirmSIMRemovedForOwner(p.captureWorkerLifecycleOwner(deviceID), source, nil)
}

func (p *Pool) confirmSIMRemovedForOwner(owner workerLifecycleOwner, source string, expected *time.Timer) {
	p.confirmSIMStatusForOwner(owner, source, expected, false)
}

func (p *Pool) confirmSIMStatusForOwner(owner workerLifecycleOwner, source string, expected *time.Timer, pinHint bool) {
	if p == nil || owner.worker == nil {
		return
	}
	deviceID := owner.worker.ID
	if expected != nil && !p.consumeSIMEventTimer(deviceID, expected) {
		return
	}
	releaseMutation := p.AcquireManagedDeviceMutation(deviceID)
	defer releaseMutation()
	transition := p.policyTransitionFor(deviceID)
	transition.Lock()
	if !p.workerLifecycleOwnerCurrent(owner) {
		transition.Unlock()
		return
	}
	if expected == nil {
		p.consumeSIMEventTimer(deviceID, nil)
	}
	if p.IsESIMSwitching(deviceID) {
		transition.Unlock()
		logger.Info("SIM 状态变化发生在 eSIM 切换中，跳过 VoWiFi 自动停止", "device", deviceID, "source", source)
		return
	}
	w := owner.worker
	if w.Backend == nil {
		transition.Unlock()
		return
	}
	baseCtx := p.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(baseCtx, 3*time.Second)
	defer cancel()
	generation := w.SIMIdentityGeneration()
	inserted, err := w.Backend.IsSimInserted(ctx)
	if err != nil {
		if w.atDeviceRules().strictSIMIdentity && errors.Is(err, modem.ErrSIMPINRequired) {
			p.handleConfirmedSIMPINRequired(owner, generation)
			transition.Unlock()
			return
		}
		transition.Unlock()
		logger.Warn("SIM 拔卡确认失败，跳过 VoWiFi 自动停止", "device", deviceID, "source", source, "err", err)
		return
	}
	if inserted {
		if pinHint && !w.SIMIdentityConvergenceMatches("", 0) {
			transition.Unlock()
			return
		}
		result := p.refreshConfirmedSIMInsertion(owner)
		transition.Unlock()
		p.finishConfirmedSIMInsertion(owner, source, result)
		return
	}
	p.handleConfirmedSIMRemoval(owner, source, baseCtx, generation)
	transition.Unlock()
}

func (p *Pool) consumeSIMEventTimer(deviceID string, expected *time.Timer) bool {
	p.simEventMu.Lock()
	defer p.simEventMu.Unlock()
	if expected != nil && p.simEventTimers[deviceID] != expected {
		return false
	}
	delete(p.simEventTimers, deviceID)
	return true
}

type simInsertionRefreshResult struct {
	current         bool
	identityChanged bool
	err             error
}

// Caller holds the device policy transition lock.
func (p *Pool) refreshConfirmedSIMInsertion(owner workerLifecycleOwner) simInsertionRefreshResult {
	w := owner.worker
	previous := currentSIMOwnership(w)
	_, err := p.refreshWorkerIdentityState(w, "sim_status_inserted", true)
	return simInsertionRefreshResult{
		current:         p.workerLifecycleOwnerCurrent(owner),
		identityChanged: err == nil && currentSIMOwnership(w) != previous,
		err:             err,
	}
}

func (p *Pool) finishConfirmedSIMInsertion(owner workerLifecycleOwner, source string, result simInsertionRefreshResult) {
	w := owner.worker
	if !result.current || !p.workerLifecycleOwnerCurrent(owner) {
		return
	}
	p.broadcastVoWiFiStateChange(w.ID)
	if result.err != nil {
		logger.Warn("SIM 插入后刷新身份失败", "device", w.ID, "source", source, "err", result.err)
		return
	}
	if result.identityChanged {
		if err := p.retirePhoneRuntimesForSIMChange(owner); err != nil {
			logger.Warn("SIM 身份变化后停止旧电话运行时失败", "device", w.ID, "source", source, "err", err)
			return
		}
	}
	policyResult := p.resolveAndApplyPolicy(w, "sim_status_inserted")
	if policyResult.Err != nil {
		logger.Warn("SIM 插入后应用卡策略失败", "device", w.ID, "source", source, "err", policyResult.Err)
		return
	}
	if !policyResult.Applied {
		logger.Info("SIM 插入后卡策略尚未应用，等待后续收敛", "device", w.ID, "source", source, "reason", policyResult.Reason)
		return
	}
	if !p.workerLifecycleOwnerCurrent(owner) {
		return
	}
	p.wakeDesiredVoWiFiRecoverFromDeviceEvent(w.ID, "post_switch_"+strings.TrimSpace(source))
}

// Caller holds the device policy transition lock.
func (p *Pool) handleConfirmedSIMRemoval(owner workerLifecycleOwner, source string, baseCtx context.Context, generation uint64) {
	if !p.workerLifecycleOwnerCurrent(owner) {
		return
	}
	w := owner.worker
	deviceID := w.ID
	refreshCtx, cancel := context.WithTimeout(baseCtx, 3*time.Second)
	_ = w.RefreshRuntime(refreshCtx, "sim_removed")
	cancel()
	if !w.markSIMRemoved("sim_removed", generation) {
		return
	}
	p.detachPersistedSIMBinding(w)
	p.broadcastVoWiFiStateChange(deviceID)
	p.clearDesiredVoWiFiRecoverState(deviceID)
	p.stopNativeVoLTE(deviceID, "sim_removed")
	_ = p.stopModemVoice(deviceID)
	if !p.workerLifecycleOwnerCurrent(owner) {
		return
	}
	// Bounded: this runs under the device and policy transition locks.
	stopCtx, cancel := context.WithTimeout(baseCtx, voWiFiStopWaitTimeout)
	defer cancel()
	var err error
	if p.GetVoWiFiAppForDevice(deviceID) != nil {
		logger.Warn("检测到 SIM 已拔出，自动停止 VoWiFi", "device", deviceID, "source", source)
		err = p.voWiFiHost().Disable(stopCtx, deviceID, "sim_removed", false)
	} else {
		err = p.voWiFiHost().StopOrDrain(stopCtx, deviceID, "sim_removed", false)
	}
	if err != nil && !vowifihost.IsCleanupOnlyError(err) {
		logger.Warn("SIM 拔出后停止 VoWiFi 失败", "device", deviceID, "source", source, "err", err)
	}
}

func (p *Pool) cancelWorkerLifecycleTimers(deviceID string) {
	if p == nil {
		return
	}
	deviceID = strings.TrimSpace(deviceID)
	p.cancelLebaraUKIdentityRecover(deviceID)
	p.simEventMu.Lock()
	if timer := p.simEventTimers[deviceID]; timer != nil {
		timer.Stop()
	}
	delete(p.simEventTimers, deviceID)
	p.simEventMu.Unlock()

	p.deviceEventWakeMu.Lock()
	if state := p.deviceEventWakeups[deviceID]; state != nil && state.timer != nil {
		state.timer.Stop()
	}
	delete(p.deviceEventWakeups, deviceID)
	p.deviceEventWakeMu.Unlock()
}

func (p *Pool) bindESIMUIMIndications(worker *Worker) {
	if worker == nil || worker.QMICore == nil {
		return
	}

	owner := workerLifecycleOwner{worker: worker, generation: worker.generation}
	worker.QMICore.OnUIMRefresh(func(info *qmi.UIMRefreshIndication) {
		fileCount := 0
		stage := uint8(0)
		if info != nil {
			fileCount = len(info.Files)
			stage = info.Stage
		}
		logger.Debug("收到 UIM refresh 指示",
			"device", worker.ID,
			"stage", stage,
			"file_count", fileCount)
		if !p.workerLifecycleOwnerCurrent(owner) || !workerAcceptsRuntimeUIMIndication(worker) {
			logger.Debug("QMI 启动期 UIM refresh 指示已延后处理",
				"device", worker.ID,
				"stage", stage,
				"file_count", fileCount)
			return
		}
		if worker.EsimMgr != nil {
			worker.EsimMgr.NotifyUIMIndication("refresh")
		}
		if src := worker.currentSwitchEventSource(); src != nil {
			src.PublishRefresh(stage)
		}
		p.wakeDesiredVoWiFiRecoverForOwner(owner, "post_switch_uim_refresh")
	})

	worker.QMICore.OnUIMSlotStatus(func(info *qmi.UIMSlotStatus) {
		slotCount := 0
		if info != nil {
			slotCount = len(info.Slots)
		}
		logger.Debug("收到 UIM 卡槽状态指示", "device", worker.ID, "slot_count", slotCount)
		if !p.workerLifecycleOwnerCurrent(owner) || !workerAcceptsRuntimeUIMIndication(worker) {
			logger.Debug("QMI 启动期 UIM 卡槽状态指示已延后处理",
				"device", worker.ID,
				"slot_count", slotCount)
			return
		}
		if worker.EsimMgr != nil {
			worker.EsimMgr.NotifyUIMIndication("slot_status")
		}
		if src := worker.currentSwitchEventSource(); src != nil {
			src.PublishSlotStatus()
		}
		p.wakeDesiredVoWiFiRecoverForOwner(owner, "post_switch_uim_slot_status")
	})
}

func workerAcceptsRuntimeUIMIndication(worker *Worker) bool {
	return worker != nil && worker.uimIndicationsReady.Load()
}

// ForceRebuildingForTest marks a device as rebuilding for delete/recovery tests.
func (p *Pool) ForceRebuildingForTest(deviceID string) {
	if p == nil {
		return
	}
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return
	}
	p.mu.Lock()
	if p.rebuilding == nil {
		p.rebuilding = make(map[string]bool)
	}
	p.rebuilding[deviceID] = true
	p.mu.Unlock()
}

// AbandonDevice 作废该设备的恢复/启动并拆掉 Worker。
// 必须真正取消恢复 goroutine，否则删后重加同一 ID 会被旧循环拆掉。
func (p *Pool) AbandonDevice(deviceID string) error {
	deviceID = strings.TrimSpace(deviceID)
	if p == nil || deviceID == "" {
		return nil
	}
	p.abandonModemRebootRecovery(deviceID)
	p.mu.Lock()
	p.beginRebuildAttemptLocked(deviceID)
	delete(p.rebuilding, deviceID)
	p.mu.Unlock()
	transition := p.policyTransitionFor(deviceID)
	for {
		transition.Lock()
		p.clearESIMSwitch(deviceID)
		transition.switchEpoch++
		err := p.removeWorkerForPolicyTransition(deviceID)
		transition.Unlock()
		if !errors.Is(err, errWorkerInitializing) {
			if err != nil && !errors.Is(err, ErrWorkerNotFound) {
				return err
			}
			break
		}
		if !p.waitWorkerInitSettled(deviceID, 10*time.Second) {
			return fmt.Errorf("设备 %s 正在初始化中，等待停止超时", deviceID)
		}
	}
	p.forgetRuntimeQMIAttachment(deviceID)
	return nil
}

var ErrWorkerNotFound = errors.New("设备未找到")

var errWorkerInitializing = errors.New("device worker is initializing")

func (p *Pool) RemoveWorker(deviceID string) error {
	transition := p.policyTransitionFor(deviceID)
	for {
		transition.Lock()
		if !p.IsESIMSwitching(deviceID) {
			transition.switchEpoch++
		}
		err := p.removeWorkerForPolicyTransition(deviceID)
		transition.Unlock()
		if !errors.Is(err, errWorkerInitializing) {
			return err
		}
		// Initialization must be able to publish its Worker while we wait.
		if !p.waitWorkerInitSettled(deviceID, 10*time.Second) {
			return fmt.Errorf("设备 %s 正在初始化中，等待停止超时", deviceID)
		}
	}
}

func (p *Pool) removeWorkerForPolicyTransition(deviceID string) error {
	if err := p.stopModemVoice(deviceID); err != nil {
		return err
	}
	// Cancel and drain startup before removing the hardware it still owns.
	stopCtx, cancel := p.voWiFiStopContext()
	err := p.voWiFiHost().Disable(stopCtx, deviceID, "remove_worker", false)
	cancel()
	if vowifihost.IsCleanupOnlyError(err) {
		logger.Error("移除设备：旧 VoWiFi 任务已退出但本地清理失败，继续移除", "device", deviceID, "err", err)
		err = nil
	}
	if err != nil {
		return err
	}
	p.cancelWorkerLifecycleTimers(deviceID)
	p.mu.Lock()
	worker := p.workers[deviceID]
	alreadyRebuilding := p.rebuilding[deviceID]
	if worker != nil {
		delete(p.workers, deviceID)
		if !alreadyRebuilding {
			p.rebuilding[deviceID] = true
		}
	}
	p.mu.Unlock()

	if worker == nil && alreadyRebuilding {
		return errWorkerInitializing
	}
	if worker == nil {
		return ErrWorkerNotFound
	}
	p.cancelNativeVoLTEWorkerStart(worker)
	// Retire only local native state: the old QMI transport is stopped below.
	// No ID-based modem I/O may reach a replacement Worker during teardown.
	var nativeErr error
	if p.volteCtl != nil {
		nativeErr = p.volteCtl.RetireDevice(deviceID)
	}
	p.rememberRuntimeQMIAttachment(worker.Config)
	if !alreadyRebuilding {
		defer func() {
			p.mu.Lock()
			delete(p.rebuilding, deviceID)
			p.mu.Unlock()
		}()
	}

	worker.stopOnce.Do(func() {
		if worker.stop != nil {
			close(worker.stop)
		}
	})

	if worker.publicIPRetryTimer != nil {
		worker.publicIPRetryTimer.Stop()
	}
	mappingErr := p.removeDynamicInterfaceMapping(context.Background(), deviceID)

	if worker.Proxy != nil {
		worker.Proxy.Shutdown()
	}
	if worker.ESIMQMITransport != nil {
		_ = worker.ESIMQMITransport.Stop()
	}
	if worker.QMICore != nil {
		worker.QMICore.Stop()
	}
	if worker.MBIMCore != nil {
		_ = worker.MBIMCore.Close()
	}
	if worker.Backend != nil {
		_ = worker.Backend.Close()
	}
	if worker.Modem != nil {
		if !worker.Modem.StopAndWait(2 * time.Second) {
			logger.Warn("设备移除时等待 AT 管理器退出超时", "device", deviceID)
		}
	}
	if p.lifecycle != nil {
		snap := p.lifecycle.GetSnapshot(deviceID)
		if !snap.Recovering && snap.Phase != LifecyclePhaseEvicting {
			p.lifecycle.MarkOffline(deviceID, "worker_removed")
		}
	}
	return errors.Join(nativeErr, mappingErr)
}

// qmiWorkerBootstrapDeadline 是 AddWorkerFromConfig 单次执行的硬上限。
// 内部多数探测都带有名义上的 context 超时，但一旦某一层（包括 vendored QMI 库）
// 未正确响应取消，整条同步链路可能永久卡死，导致设备槽位既无法重试也无法删除。
// 看门狗以此为界强制兜底释放 rebuilding 标记。
var qmiWorkerBootstrapDeadline = 90 * time.Second

// beginRebuildAttemptLocked 标记设备进入新一轮启动/重建尝试，返回本次尝试的 token。
// 调用前必须已持有 p.mu 写锁。
func (p *Pool) beginRebuildAttemptLocked(deviceID string) uint64 {
	if p.rebuildAttempt == nil {
		p.rebuildAttempt = make(map[string]uint64)
	}
	p.rebuildAttempt[deviceID]++
	return p.rebuildAttempt[deviceID]
}

// isRebuildAttemptCurrent 判断给定 token 是否仍是该设备最新一次启动尝试。
func (p *Pool) isRebuildAttemptCurrent(deviceID string, attempt uint64) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.rebuildAttempt[deviceID] == attempt
}

// endRebuildAttemptIfCurrent 仅在 token 仍是该设备最新一次尝试时才清除 rebuilding 标记，
// 防止看门狗已强制放行后，滞后完成的旧启动流程误清新一轮尝试的状态。
func (p *Pool) endRebuildAttemptIfCurrent(deviceID string, attempt uint64) {
	p.mu.Lock()
	if p.rebuildAttempt[deviceID] == attempt {
		delete(p.rebuilding, deviceID)
	}
	p.mu.Unlock()
}

// startBootstrapWatchdog 为单次 AddWorkerFromConfig 执行设置硬上限看门狗。
// 如果启动流程在 deadline 内既没有成功完成、也没有被更新的尝试取代，
// 看门狗会强制释放 rebuilding 标记，让设备重新可以被重试或删除；
// 调用方应在自身正常返回时 close 掉返回的 stop channel 以避免看门狗误触发日志。
func (p *Pool) startBootstrapWatchdog(deviceID string, attempt uint64, deadline time.Duration) chan struct{} {
	stop := make(chan struct{})
	go func() {
		timer := time.NewTimer(deadline)
		defer timer.Stop()
		select {
		case <-stop:
			return
		case <-p.ctx.Done():
			return
		case <-timer.C:
		}
		p.mu.Lock()
		isCurrent := p.rebuildAttempt[deviceID] == attempt
		if isCurrent {
			delete(p.rebuilding, deviceID)
		}
		p.mu.Unlock()
		if isCurrent {
			logger.Warn("QMI worker 启动看门狗超时，强制释放 rebuilding 标记，设备可能仍在后台初始化",
				"device", deviceID,
				"deadline", deadline.String())
		}
	}()
	return stop
}

func (p *Pool) waitWorkerInitSettled(deviceID string, timeout time.Duration) bool {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	for {
		p.mu.RLock()
		worker := p.workers[deviceID]
		rebuilding := p.rebuilding[deviceID]
		p.mu.RUnlock()
		if worker != nil || !rebuilding {
			return true
		}

		select {
		case <-p.ctx.Done():
			return false
		case <-timer.C:
			return false
		case <-ticker.C:
		}
	}
}

func (p *Pool) refreshIdentityAndApplyCardPolicy(worker *Worker, reason string) (liveSIMIdentityRefreshResult, error) {
	if worker == nil {
		return liveSIMIdentityRefreshResult{}, nil
	}
	result, identityErr := p.refreshWorkerIdentityState(worker, reason, false)
	refreshErr := identityErr

	if p != nil {
		if identityErr == nil {
			if worker.CurrentICCID() != "" {
				policyResult := p.resolveAndApplyPolicy(worker, reason)
				switch {
				case policyResult.Reason == "radio_off_failed":
					// A failed radio-off is the policy's failure, not the identity's:
					// the loops that retry identity failures, and may rebuild the
					// Worker, must not retry it (hideck#132 review round 4: no new
					// automatic retries).
					logger.Warn("身份刷新后应用卡策略：关射频失败", "device", worker.ID, "reason", reason, "err", policyResult.Err)
				case policyResult.Err != nil:
					refreshErr = fmt.Errorf("应用卡策略: %w", policyResult.Err)
				}
			}
		}

		p.broadcastVoWiFiStateChange(worker.ID)
	}
	return result, refreshErr
}

func (p *Pool) refreshWorkerIdentityState(worker *Worker, reason string, presenceConfirmed bool) (liveSIMIdentityRefreshResult, error) {
	if worker == nil {
		return liveSIMIdentityRefreshResult{}, fmt.Errorf("worker_nil")
	}
	_ = worker.RefreshRuntime(nil, reason)
	result, err := worker.refreshIdentityLiveWithPresence(nil, reason, presenceConfirmed)
	if p != nil {
		p.PersistRuntimeState(worker)
		p.PersistIdentityState(worker)
	}
	return result, err
}

func (p *Pool) applyNetworkPreference(worker *Worker) error {
	if worker == nil {
		return fmt.Errorf("worker 不存在")
	}
	cfg := p.workerConfig(worker)
	if err := p.ensureRegistrationForNetworkPreference(worker, cfg); err != nil {
		return err
	}
	// Not an owned effect: nothing rechecked the decision since the wait, so
	// the start checks registration and the radio suppression again, as before.
	return p.networkPreferenceEffect(worker, cfg, false)
}

// ensureRegistrationForNetworkPreference waits for cellular registration when
// data is wanted: the slow part of applying the network preference.
func (p *Pool) ensureRegistrationForNetworkPreference(worker *Worker, cfg config.DeviceConfig) error {
	if !cfg.NetworkEnabled || worker.NetworkController() == nil {
		return nil
	}
	if worker.MBIMCore != nil {
		return worker.EnsureMBIMRegistration(p.ctx, true)
	}
	if worker.QMICore != nil {
		return worker.EnsureQMIRegistration(p.ctx, true)
	}
	return nil
}

// networkPreferenceEffect connects or disconnects data as cfg asks, once
// registration is in place. An owned effect, whose decision was rechecked after
// the wait, passes owned: it waits for no registration, and a dial on a
// controller that can prepare one is prepared outside the effect instead.
func (p *Pool) networkPreferenceEffect(worker *Worker, cfg config.DeviceConfig, owned bool) error {
	nc := worker.NetworkController()
	if nc == nil {
		if cfg.NetworkEnabled {
			return fmt.Errorf("当前设备缺少数据面能力")
		}
		return nil
	}

	if cfg.NetworkEnabled {
		if p.IsVoWiFiActive(worker.ID) {
			logger.Info("设备当前处于 VoWiFi 模式，跳过自动连接数据网络", "device", worker.ID)
			return nil
		}
		if nc.IsConnected() {
			if err := p.ensureDynamicInterfaceMapping(p.ctx, worker); err != nil {
				disconnectErr := nc.Disconnect()
				return errors.Join(fmt.Errorf("%w: %w", errDataInterfaceMapping, err), disconnectErr)
			}
			p.refreshIPs(worker, true)
			return nil
		}
		if _, staged := nc.(stagedConnector); owned && staged {
			return errDataStartNeedsPrepare // connected when checked, down since
		}
		if err := worker.startNetwork(!owned); err != nil {
			return err
		}
		p.refreshIPs(worker, true)
		return nil
	}

	if worker.shouldAbortCellularRegistration() {
		logger.Debug("射频被飞行/WiFi calling 抑制，跳过空闲驻网", "device", worker.ID)
	} else if worker.MBIMCore != nil {
		worker.StartMBIMRegistrationReconcile(p.ctx, "network_disabled_preference")
	} else {
		worker.StartQMIRegistrationReconcile(p.ctx, "network_disabled_preference")
	}
	if nc.IsConnected() {
		if err := worker.StopNetwork(); err != nil {
			logger.Warn("网络关闭时断开数据连接失败", "device", worker.ID, "err", err)
		}
	}
	suppressHostInternetPath(worker)
	worker.clearCachedIP()
	return nil
}

type existingQMIDataConnectionResetter interface {
	ResetExistingDataConnection(context.Context) (bool, error)
}

func resetExistingQMIDataConnectionBeforePreference(ctx context.Context, deviceID string, reason string, resetter existingQMIDataConnectionResetter) (bool, error) {
	if resetter == nil {
		return false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return resetter.ResetExistingDataConnection(ctx)
}

func (p *Pool) resetExistingQMIDataConnectionBeforePreference(worker *Worker, reason string) (bool, error) {
	if worker == nil || worker.QMICore == nil {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(p.ctx, 10*time.Second)
	defer cancel()
	reset, err := resetExistingQMIDataConnectionBeforePreference(ctx, worker.ID, reason, worker.QMICore)
	if err != nil {
		logger.Warn("QMI 初始化后清理已有数据连接失败",
			"device", worker.ID,
			"reason", reason,
			"network_enabled", worker.Config.NetworkEnabled,
			"err", err)
		return false, err
	}
	if reset {
		worker.clearCachedIP()
		logger.Info("QMI 初始化时已清理既有数据连接",
			"device", worker.ID,
			"reason", reason,
			"network_enabled", worker.Config.NetworkEnabled)
	}
	return reset, nil
}

func (p *Pool) ApplyConfiguredNetwork(deviceID string) error {
	worker := p.GetWorker(deviceID)
	if worker == nil {
		return fmt.Errorf("设备 %s 未找到", deviceID)
	}
	return p.applyNetworkPreference(worker)
}

func shouldStartConfiguredQMIWithoutIMEIMatch(cfg config.DeviceConfig, staticQMIIndex StaticQMIDeviceIndex, discoveryAvailable bool) bool {
	if !requiresQMICore(cfg) {
		return false
	}
	controlPath := strings.TrimSpace(cfg.ControlDevice)
	if controlPath == "" {
		controlPath = strings.TrimSpace(cfg.QMIDevice)
	}
	if controlPath == "" && strings.TrimSpace(cfg.USBPath) == "" && strings.TrimSpace(cfg.Interface) == "" {
		return false
	}
	if !discoveryAvailable {
		return controlPath != ""
	}
	_, ok := staticQMIIndex.Lookup(controlPath, cfg.USBPath, cfg.Interface)
	return ok
}

func (p *Pool) StartAll() error {
	if p == nil || p.cfg == nil {
		return nil
	}
	p.startPoolBackgroundServicesOnce()

	devices := append([]config.DeviceConfig(nil), p.cfg.Devices...)
	for i := range devices {
		devCfg := devices[i]
		if !FreeDeviceLimitAllowsConfiguredDevice(devices, devCfg.ID) {
			logger.Warn("当前版本设备数量限制，跳过启动配置设备",
				"device", devCfg.ID,
				"limit", DefaultFreeDeviceLimit)
			continue
		}
		go p.startConfiguredDeviceBootstrap(devCfg, "start_all")
	}
	return nil
}

func (p *Pool) startPoolBackgroundServicesOnce() {
	if p == nil {
		return
	}
	p.startOnce.Do(func() {
		go p.healthCheckLoop()
		go p.overviewStreamLoop()
		go p.startVoWiFiDesiredReconcileLoop()
		go p.pcscMonitorLoop()
		p.startInitialDesiredVoWiFiAutoStart(5 * time.Second)

		p.udevWatcher = NewUdevWatcher(p)
		p.udevWatcher.Start()
	})
}

func (p *Pool) startConfiguredDeviceBootstrap(devCfg config.DeviceConfig, reason string) {
	if p == nil {
		return
	}
	select {
	case <-p.ctx.Done():
		return
	default:
	}
	if _, err := p.AddWorkerFromConfig(devCfg); err != nil {
		logger.Warn("配置设备异步启动失败，等待健康检查或重扫恢复",
			"device", devCfg.ID,
			"reason", reason,
			"err", err)
	}
}

func (p *Pool) bindModemReadyIndications(worker *Worker) {
	if worker == nil || worker.Modem == nil {
		return
	}
	owner := workerLifecycleOwner{worker: worker, generation: worker.generation}
	go func(w *Worker) {
		for {
			ch := w.Modem.SubscribeRDY()
			select {
			case <-p.ctx.Done():
				return
			case <-w.stop:
				return
			case <-ch:
				logger.Info("[事件驱动] Modem RDY（切卡补刷新已禁用）", "device", w.ID)
				p.wakeDesiredVoWiFiRecoverForOwner(owner, "post_switch_modem_ready")
			}
		}
	}(worker)
}

func qmiManagedAttachmentChanged(cfg config.DeviceConfig, dev QMIDevice) bool {
	if v := strings.TrimSpace(dev.ControlPath); v != "" && v != strings.TrimSpace(cfg.ControlDevice) {
		return true
	}
	if v := strings.TrimSpace(dev.NetInterface); v != "" && v != strings.TrimSpace(cfg.Interface) {
		return true
	}
	if v := strings.TrimSpace(dev.USBPath); v != "" && v != strings.TrimSpace(cfg.USBPath) {
		return true
	}
	return false
}

func applyQMIManagedAttachment(cfg config.DeviceConfig, dev QMIDevice) config.DeviceConfig {
	if v := strings.TrimSpace(dev.ControlPath); v != "" {
		cfg.ControlDevice = v
		cfg.QMIDevice = v
	}
	if v := strings.TrimSpace(dev.NetInterface); v != "" {
		cfg.Interface = v
	}
	if v := strings.TrimSpace(dev.USBPath); v != "" {
		cfg.USBPath = v
	}
	if v := strings.TrimSpace(dev.ATPort); v != "" {
		cfg.ATPort = v
		cfg.ManagePort = v
	}
	if v := strings.TrimSpace(dev.AudioDevice); v != "" {
		cfg.AudioDevice = v
	}
	return cfg
}

func qmiHealthyWorkerAttachmentUpdate(worker *Worker, live QMIDevice) (bool, config.DeviceConfig) {
	if worker == nil {
		return false, config.DeviceConfig{}
	}
	cfg := worker.Config
	if !requiresQMICore(cfg) {
		return false, cfg
	}
	if !qmiManagedAttachmentChanged(cfg, live) {
		return false, cfg
	}
	return true, applyQMIManagedAttachment(cfg, live)
}

type rescanReconnectOptions struct {
	targetDeviceID string
	manualReboot   bool
	quiet          bool // 2 秒一次的读卡器轮询：离线设备不重复记日志
}

func (opts rescanReconnectOptions) allowWorkerMutation(deviceID string) bool {
	if !opts.manualReboot || strings.TrimSpace(opts.targetDeviceID) == "" {
		return true
	}
	return strings.TrimSpace(deviceID) == strings.TrimSpace(opts.targetDeviceID)
}

// RescanAndReconnect 重新扫描硬件设备并根据 IMEI 自动重连
// 用于热插拔场景：设备插入后自动启动对应 Worker，设备拔出后标记离线
func (p *Pool) RescanAndReconnect() error {
	return p.rescanAndReconnect(rescanReconnectOptions{})
}

func (p *Pool) collectRescanHardware(discovered []QMIDevice, liveWorkerIndex WorkerDiscoveryIndex, scan compatibleATDiscoveryScope) (hardware []CompatibleModem, atObservations []atScanObservation) {
	for i := range discovered {
		raw := discovered[i]
		// Paths are attachment hints, never proof that the old worker still
		// owns this device after USB enumeration. Always read its identity.
		if liveInfo, ok := liveWorkerIndex.Lookup(raw.ControlPath, raw.USBPath, raw.NetInterface); ok && containsPort(raw.ATPorts, liveInfo.ATPort) {
			raw.ATPort = liveInfo.ATPort
		}
		raw, imei := enrichDiscoveredQMIDeviceATFirst(raw, 1600*time.Millisecond, true)
		logger.Debug("扫描到设备",
			"imei", imei,
			"interface", raw.NetInterface,
			"control", raw.ControlPath,
			"usb_path", raw.USBPath,
			"at", raw.ATPort)
		hardware = append(hardware, CompatibleModem{
			IMEI:          imei,
			ControlPath:   raw.ControlPath,
			NetInterface:  raw.NetInterface,
			USBPath:       raw.USBPath,
			ATPort:        raw.ATPort,
			TransportType: backend.BackendQMI,
			Mode:          "qmi",
		})
	}

	if scan != compatibleATDiscoveryNone {
		if compatList, err := DiscoverCompatibleModemsFromQMI(discovered); err == nil {
			seen := map[string]bool{}
			for _, hw := range hardware {
				if k := config.NormalizeIMEI(hw.IMEI); k != "" {
					seen[k] = true
				}
			}
			probe := func(dev CompatibleModem) (CompatibleModem, string) {
				return resolveDiscoveredCompatibleModemFn(dev, 1200*time.Millisecond)
			}
			for _, raw := range compatList {
				if scan == compatibleATDiscoveryLiveIdentity && !atDeviceRulesFor(raw.ATProfile()).verifyLiveIMEI {
					continue
				}
				m, observation := liveWorkerIndex.observeLiveATIdentity(raw, probe)
				imei := m.IMEI
				if observation == nil {
					m, imei = probe(raw)
				} else {
					atObservations = append(atObservations, *observation)
				}
				key := config.NormalizeIMEI(imei)
				if key == "" {
					continue
				}
				if seen[key] {
					continue
				}
				m.IMEI = imei
				hardware = append(hardware, m)
			}
		}
	}
	return hardware, atObservations
}

func (p *Pool) rescanAndReconnect(opts rescanReconnectOptions) error {
	p.rescanMu.Lock()
	defer p.rescanMu.Unlock()

	discovered, err := discoverQMIDevicesFn()
	if err != nil {
		logger.Warn("QMI 硬件扫描失败，将继续使用兼容扫描", "err", err)
		discovered = nil
	}

	liveWorkerIndex := BuildWorkerDiscoveryIndex(p.GetAllWorkers(), false)
	managed := p.managedDevices()
	modemDevices, pcscDevices := partitionManagedDevices(managed)
	hardware, atObservations := p.collectRescanHardware(discovered, liveWorkerIndex, configuredDevicesATDiscovery(modemDevices))
	resolved := ResolveDeviceIdentities(hardware, modemDevices)

	if len(resolved.Degraded) > 0 || len(resolved.Unmatched) > 0 {
		logger.Debug("rescan 发现未匹配或退化设备", "degraded", len(resolved.Degraded), "unmatched", len(resolved.Unmatched))
	}
	for _, pair := range resolved.Matched {
		p.reconcileMatchedRescanDevice(opts, pair, managed)
	}

	for _, snapshot := range resolved.Offline {
		p.reconcileOfflineRescanDevice(opts, snapshot, hardware, atObservations, managed)
	}

	return p.reconcilePCSCReaders(opts, managed, pcscDevices)
}

func partitionManagedDevices(devices []config.DeviceConfig) ([]config.DeviceConfig, []config.DeviceConfig) {
	modems := make([]config.DeviceConfig, 0, len(devices))
	readers := make([]config.DeviceConfig, 0)
	for _, device := range devices {
		if resolvedBackendMode(device) == backend.BackendPCSC {
			readers = append(readers, device)
			continue
		}
		modems = append(modems, device)
	}
	return modems, readers
}

// RebuildWorker 安全移除并重建指定设备的 Worker。
// 用于需要完全重新初始化的场景（如底盘模式切换或补建 QMI Core）。
func (p *Pool) RebuildWorker(deviceID string) error {
	p.mu.Lock()
	offline := p.workers[deviceID] == nil && !p.rebuilding[deviceID]
	p.rebuilding[deviceID] = true
	p.mu.Unlock()

	// 用于标记是否需要在 defer 中释放（如果提前释放了就置为 false）
	needRelease := true
	defer func() {
		if needRelease {
			p.mu.Lock()
			delete(p.rebuilding, deviceID)
			p.mu.Unlock()
		}
	}()

	cfg, err := config.GetDeviceByID(deviceID)
	if err != nil || cfg == nil {
		return fmt.Errorf("读取设备 %s 配置失败: %w", deviceID, err)
	}
	if !FreeDeviceLimitAllowsConfiguredDevice(config.ListDevices(), cfg.ID) {
		return fmt.Errorf("%s", FreeDeviceWorkerLimitMessage())
	}

	// 先停止 VoWiFi（如有），并让任何正在启动中的旧实例失效。
	p.voWiFiHost().InvalidateRuntime(deviceID, "rebuild_worker")
	if err := p.DisableVoWiFi(deviceID); err != nil {
		if vowifihost.IsOldTaskRunning(err) {
			// The old VoWiFi task still uses the modem: rebuilding now would
			// let the new Worker operate it at the same time.
			return fmt.Errorf("RebuildWorker 中止，旧 VoWiFi 任务未退出: %w", err)
		}
		logger.Warn("RebuildWorker 停止旧 VoWiFi 失败", "device", deviceID, "err", err)
	}

	// 移除旧 Worker。离线的 PC/SC 设备没有旧 Worker：RemoveWorker 会把上面的 rebuilding
	// 标记当成别处正在初始化，等满 10 秒才返回。
	if !offline || resolvedBackendMode(*cfg) != backend.BackendPCSC {
		if err := p.RemoveWorker(deviceID); err != nil {
			if vowifihost.IsOldTaskRunning(err) {
				return fmt.Errorf("RebuildWorker 中止，旧 VoWiFi 任务未退出: %w", err)
			}
			logger.Warn("RebuildWorker 移除旧 Worker 失败", "device", deviceID, "err", err)
		}
		time.Sleep(1 * time.Second) // 等待资源释放
	}

	// 在移交控制权给 AddWorkerFromConfig 之前，主动释放占坑锁。
	// 因为 AddWorkerFromConfig 内部也依赖这把锁来防御健康检查。
	// 虽然有几纳秒的真空期，但这是安全的移交方式。
	p.mu.Lock()
	delete(p.rebuilding, deviceID)
	needRelease = false // defer 无需再释放
	p.mu.Unlock()

	// 重建 Worker
	startedWorker, err := p.AddWorkerFromConfig(withConnectHoldRF(*cfg))
	if err != nil {
		return fmt.Errorf("RebuildWorker 重建失败: %w", err)
	}

	if err := p.waitWorkerReady(deviceID, 3*time.Second); err != nil {
		logger.Warn("RebuildWorker 后等待设备恢复健康超时", "device", deviceID, "err", err)
	}

	// 如果配置了 VoWiFi 自动启动
	if cfg.VoWiFiEnabled {
		start := p.captureVoWiFiReadyStart(startedWorker)
		go func() {
			if err := p.enableVoWiFiWhenReady(start, 5*time.Second, "rebuild_worker"); err != nil {
				logger.Error("RebuildWorker 后 VoWiFi 启动失败", "device", deviceID, "err", err)
			}
		}()
	}

	logger.Info("Worker 重建完成", "device", deviceID)
	return nil
}

func (p *Pool) overviewStreamLoop() {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-ticker.C:
			p.mu.RLock()
			workers := make([]*Worker, 0, len(p.workers))
			for _, w := range p.workers {
				workers = append(workers, w)
			}
			p.mu.RUnlock()

			var wg sync.WaitGroup
			for _, w := range workers {
				if w != nil && w.StreamSubCount() > 0 {
					wg.Add(1)
					go func(worker *Worker) {
						defer wg.Done()
						_ = worker.RefreshRuntime(nil, "overview_stream")
					}(w)
				}
			}
			wg.Wait()
		}
	}
}

// Pool API 适配
func (p *Pool) GetAllWorkers() []*Worker {
	p.mu.RLock()
	defer p.mu.RUnlock()

	workers := make([]*Worker, 0, len(p.workers))
	for _, w := range p.workers {
		workers = append(workers, w)
	}

	// 固定排序
	sort.Slice(workers, func(i, j int) bool {
		return workers[i].ID < workers[j].ID
	})

	return workers
}

func (p *Pool) GetWorker(id string) *Worker {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.workers[id]
}

func (p *Pool) LifecycleSnapshot(deviceID string) LifecycleSnapshot {
	if p == nil || p.lifecycle == nil {
		return LifecycleSnapshot{Phase: LifecyclePhaseOffline}
	}
	return p.lifecycle.GetSnapshot(deviceID)
}

func (p *Pool) MarkLifecycleRecovery(deviceID string, phase LifecyclePhase, reason string, ttl time.Duration) {
	if p == nil || p.lifecycle == nil {
		return
	}
	p.lifecycle.BeginRecovery(deviceID, phase, reason, ttl)
}

// workerConfig is a copy of w.Config read under p.mu, the lock its writers
// hold: paths that run beside API requests (a background VoWiFi start, a
// call) read the policy fields from it.
func (p *Pool) workerConfig(w *Worker) config.DeviceConfig {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return w.Config
}

// configSnapshot is the worker's config, read under the config lock when the
// worker belongs to a pool.
func (w *Worker) configSnapshot() config.DeviceConfig {
	if w.Pool != nil {
		return w.Pool.workerConfig(w)
	}
	return w.Config
}

// WorkerPhoneMode is the worker's phone mode read under the config lock.
func (p *Pool) WorkerPhoneMode(deviceID string) string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if w := p.workers[deviceID]; w != nil {
		return w.Config.PhoneMode
	}
	return ""
}

// updateWorkerConfig changes w.Config under p.mu, the config lock; a worker
// without a pool (tests) is changed directly.
func (p *Pool) updateWorkerConfig(w *Worker, update func(*config.DeviceConfig)) {
	if p != nil {
		effects := &p.policyTransitionFor(w.ID).effects
		effects.Lock()
		defer effects.Unlock()
		p.mu.Lock()
		defer p.mu.Unlock()
	}
	update(&w.Config)
}

// SetWorkerPhoneTarget sets the worker's phone mode and data strategy under
// p.mu and returns the previous ones.
func (p *Pool) SetWorkerPhoneTarget(deviceID, mode, strategy string) (prevMode, prevStrategy string) {
	effects := &p.policyTransitionFor(deviceID).effects
	effects.Lock()
	defer effects.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	w := p.workers[deviceID]
	if w == nil {
		return "", ""
	}
	prevMode, prevStrategy = w.Config.PhoneMode, w.Config.DataStrategy
	w.Config.PhoneMode, w.Config.DataStrategy = mode, strategy
	return prevMode, prevStrategy
}

// SetWorkerNetworkPolicy 在锁内同步 worker 运行时的网络策略字段（供热切换显示同步），
// 不触发任何应用动作；返回该 worker（不存在返回 nil）。ipVersion 为空时不改。
func (p *Pool) SetWorkerNetworkPolicy(deviceID string, networkEnabled bool, ipVersion, apn string) *Worker {
	effects := &p.policyTransitionFor(deviceID).effects
	effects.Lock()
	defer effects.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	w := p.workers[deviceID]
	if w == nil {
		return nil
	}
	w.Config.NetworkEnabled = networkEnabled
	if networkEnabled {
		w.Config.AirplaneEnabled = false
		// 蜂窝软件电话本身就要走 SIM 数据，允许和网络同时开。
		// WiFi calling 仍与数据互斥，避免射频/默认路由被两边抢。
		if !PhoneModeCampsOnCell(w.Config.PhoneMode) {
			w.Config.VoWiFiEnabled = false
		}
	}
	if strings.TrimSpace(ipVersion) != "" {
		w.Config.IPVersion = strings.TrimSpace(ipVersion)
	}
	w.Config.APN = strings.TrimSpace(apn)
	w.setCellularRadioSuppressed(shouldSuppressCellularRadio(w.Config))
	return w
}

// SetWorkerVoWiFiPolicy 同步 worker 运行时的电话开关（供热切换后概览即时反映模式面板）。
// 驻网模式（cellular/volte）开电话 ⇒ 关飞行；仅 cellular always 才强制开流量。
// WiFi calling 开电话 ⇒ airplane=true、network=false。
// 关电话仅清 vowifi，不在此清 airplane——airplane 反映用户的纯飞行意图，
// 由随后的 resolveAndApplyPolicy 按当前卡策略重投影回退。
func (p *Pool) SetWorkerVoWiFiPolicy(deviceID string, vowifiEnabled bool) *Worker {
	effects := &p.policyTransitionFor(deviceID).effects
	effects.Lock()
	defer effects.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	w := p.workers[deviceID]
	if w == nil {
		return nil
	}
	w.Config.VoWiFiEnabled = vowifiEnabled
	if vowifiEnabled {
		applyPhoneRadioPolicy(&w.Config)
	}
	w.setCellularRadioSuppressed(shouldSuppressCellularRadio(w.Config))
	return w
}

// SetWorkerAirplanePolicy 同步 worker 运行时的飞行(airplane)策略字段。
// 开飞行 ⇒ 关流量；WiFi calling 占用射频一并关掉；蜂窝软件电话可保持。关飞行仅清 airplane。
func (p *Pool) SetWorkerAirplanePolicy(deviceID string, airplaneEnabled bool) *Worker {
	effects := &p.policyTransitionFor(deviceID).effects
	effects.Lock()
	defer effects.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	w := p.workers[deviceID]
	if w == nil {
		return nil
	}
	w.Config.AirplaneEnabled = airplaneEnabled
	if airplaneEnabled {
		w.Config.NetworkEnabled = false
		if !PhoneModeCampsOnCell(w.Config.PhoneMode) {
			w.Config.VoWiFiEnabled = false
		}
	} else if cellularAlwaysData(w.Config) {
		w.Config.NetworkEnabled = true
	}
	w.setCellularRadioSuppressed(shouldSuppressCellularRadio(w.Config))
	return w
}

func (p *Pool) UpdateWorkerConfig(id string, cfg config.DeviceConfig, applyAll bool) bool {
	if p.GetWorker(id) == nil {
		return false
	}
	// Policy fields are replaced too: the same lock as the other config writers.
	effects := &p.policyTransitionFor(id).effects
	effects.Lock()
	p.mu.Lock()
	w := p.workers[id]
	if w == nil {
		p.mu.Unlock()
		effects.Unlock()
		return false
	}
	if applyAll {
		w.Config = cfg
		w.setCellularRadioSuppressed(shouldSuppressCellularRadio(cfg))
	} else {
		w.Config.Name = cfg.Name
	}
	p.mu.Unlock()
	effects.Unlock()

	p.resolveAndApplyPolicy(w, "config_update")
	return true
}

func newESIMIMEIProvider(w *Worker) func(ctx context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		return w.getIMEIWithContext(ctx), nil
	}
}

func configureWorkerAPDUArbiter(w *Worker, qmiTransport esim.QMIAPDUTransport) {
	if w == nil {
		return
	}
	arbiter := w.APDUArbiter
	if arbiter == nil {
		arbiter = apduarbiter.New(w.Config.ID, apduarbiter.Options{MaxLeaseHold: 10 * time.Minute, MaxSessions: 3, MaxQMITransports: 3})
		w.APDUArbiter = arbiter
	}
	if w.Modem != nil {
		w.Modem.SetAPDUArbiter(arbiter)
	}
	if w.QMICore != nil {
		w.QMICore.SetAPDUArbiter(arbiter)
	}
	if aware, ok := qmiTransport.(apduArbiterAwareTransport); ok {
		aware.SetAPDUArbiter(arbiter)
	}
}

func newESIMManagerForWorker(
	w *Worker,
	qmiTransport esim.QMIAPDUTransport,
	onBefore func(esim.SwitchOperation, string) (uint64, error),
	onAfter func(uint64),
	onFailed func(uint64, error),
	onDegraded func(uint64, esim.SwitchPhase, error),
	onPhase func(uint64, esim.SwitchPhase),
) (*esim.Manager, error) {
	if w == nil {
		return nil, fmt.Errorf("worker 不能为空")
	}

	var beforeWithOperation func(esim.SwitchOperation, string) (uint64, error)
	if onBefore != nil {
		beforeWithOperation = func(operation esim.SwitchOperation, targetICCID string) (uint64, error) {
			return onBefore(operation, targetICCID)
		}
	}
	var afterWithOperation func(esim.SwitchOperation, uint64)
	if onAfter != nil {
		afterWithOperation = func(_ esim.SwitchOperation, token uint64) {
			onAfter(token)
		}
	}
	var failedWithOperation func(esim.SwitchOperation, uint64, error)
	if onFailed != nil {
		failedWithOperation = func(_ esim.SwitchOperation, token uint64, err error) {
			onFailed(token, err)
		}
	}
	var degradedWithOperation func(esim.SwitchOperation, uint64, esim.SwitchPhase, error)
	if onDegraded != nil {
		degradedWithOperation = func(_ esim.SwitchOperation, token uint64, phase esim.SwitchPhase, err error) {
			onDegraded(token, phase, err)
		}
	}
	var phaseWithOperation func(esim.SwitchOperation, uint64, esim.SwitchPhase)
	if onPhase != nil {
		phaseWithOperation = func(_ esim.SwitchOperation, token uint64, phase esim.SwitchPhase) {
			onPhase(token, phase)
		}
	}

	mgr, err := esim.NewManager(esim.ManagerOptions{
		DeviceID:             w.Config.ID,
		Transport:            resolveESIMTransport(w.Config, qmiTransport != nil),
		Modem:                w.Modem,
		Backend:              w.Backend,
		QMITransport:         qmiTransport,
		OnBeforeSwitch:       beforeWithOperation,
		OnAfterSwitch:        afterWithOperation,
		OnSwitchFailed:       failedWithOperation,
		OnSwitchDegraded:     degradedWithOperation,
		OnSwitchPhase:        phaseWithOperation,
		APDUArbiter:          w.APDUArbiter,
		PostSwitchMinDelay:   defaultESIMPostSwitchMinDelay,
		SwitchUseRefreshTrue: w.Config.ESIMSwitch.UseRefreshTrue,
	})
	if err != nil {
		return nil, err
	}
	return mgr, nil
}

func (w *Worker) GetStats() map[string]interface{} {
	var rssi int
	if w.Backend != nil {
		if sig, err := w.Backend.GetSignalInfo(context.Background()); err == nil && sig != nil {
			rssi = backend.DisplaySignalDBM(sig.RSSI, sig.RSRP)
		}
	} else if w.Modem != nil {
		rssi, _ = w.Modem.CheckSignal()
	}
	stats := map[string]interface{}{
		"id":          w.ID,
		"public_ip":   w.GetCachedIP(),
		"public_ipv6": w.GetCachedIPv6(),
		"signal":      rssi,
		"interface":   w.Config.Interface,
	}
	return stats
}

func (w *Worker) GetTrafficStats() map[string]int64 {
	return nil
}

func (w *Worker) Rotate() (oldIP, newIP string, err error) {
	return w.RotateWithNotify()
}

func (w *Worker) StartNetwork() error {
	return w.startNetwork(true)
}

// startNetwork connects data. The cellular registration it needs is waited for
// here unless the caller already did, outside the locks it holds.
func (w *Worker) startNetwork(ensureRegistration bool) error {
	nc := w.NetworkController()
	if w == nil || nc == nil {
		return fmt.Errorf("network_not_available")
	}
	if err := w.beforeDataConnect(nc, w.configSnapshot()); err != nil {
		return err
	}
	if ensureRegistration {
		if w.QMICore != nil {
			if err := w.EnsureQMIRegistration(context.Background(), true); err != nil {
				return err
			}
		} else if w.MBIMCore != nil {
			if err := w.EnsureMBIMRegistration(context.Background(), true); err != nil {
				return err
			}
		}
	}
	if err := w.mapBeforeDataConnect(); err != nil {
		return err
	}
	if err := nc.Connect(); err != nil {
		return err
	}
	return w.afterDataConnect(nc)
}

// beforeDataConnect does what a data start checks and sets before it connects:
// the Lebara UK RF lock and cfg's data config.
func (w *Worker) beforeDataConnect(nc NetworkController, cfg config.DeviceConfig) error {
	class, err := ClassifyWorkerLebaraUKForControl(context.Background(), w)
	if err != nil {
		return fmt.Errorf("识别 Lebara UK 射频策略失败: %w", err)
	}
	if class.IsLebara {
		return ErrLebaraUKRFLocked
	}
	// Under the config lock: a background start connects data here.
	configChanged, err := nc.ApplyNetworkConfig(cfg)
	if err != nil {
		return fmt.Errorf("应用数据网络配置失败: %w", err)
	}
	if configChanged && nc.IsConnected() {
		if err := nc.Disconnect(); err != nil {
			return fmt.Errorf("重配数据网络前断开旧承载失败: %w", err)
		}
	}
	return nil
}

// netifd may flush existing addresses when it creates a dynamic interface.
// Map before Connect or the staged commit installs any host routes.
func (w *Worker) mapBeforeDataConnect() error {
	if err := w.Pool.ensureDynamicInterfaceMappingForConnect(context.Background(), w); err != nil {
		return fmt.Errorf("%w: %w", errDataInterfaceMapping, err)
	}
	return nil
}

// afterDataConnect maps the connected data interface for OpenWrt; a failed
// mapping takes the connection down again.
func (w *Worker) afterDataConnect(nc NetworkController) error {
	if w.Pool == nil {
		return nil
	}
	if err := w.Pool.ensureDynamicInterfaceMapping(context.Background(), w); err != nil {
		disconnectErr := nc.Disconnect()
		return errors.Join(fmt.Errorf("%w: %w", errDataInterfaceMapping, err), disconnectErr)
	}
	return nil
}

func (w *Worker) StopNetwork() error {
	nc := w.NetworkController()
	if w == nil || nc == nil {
		return fmt.Errorf("network_not_available")
	}
	var mappingErr error
	if w.Pool != nil {
		mappingErr = w.Pool.removeDynamicInterfaceMapping(context.Background(), w.ID)
	}
	disconnectErr := nc.Disconnect()
	w.clearCachedIP()
	return errors.Join(mappingErr, disconnectErr)
}

func (w *Worker) RotateWithNotify() (oldIP, newIP string, err error) {
	// 防止并发 IP 切换
	w.rotateMu.Lock()
	defer w.rotateMu.Unlock()

	nc := w.NetworkController()
	if nc == nil {
		return "", "", fmt.Errorf("network_not_available")
	}
	if !nc.IsConnected() {
		return "", "", fmt.Errorf("network_not_connected")
	}

	const maxHardRetries = 2
	const publicProbeRetries = 2
	start := time.Now()

	// 1. 并行获取旧 IP (不阻塞主流程)
	oldIPChan := make(chan string, 1)
	go func() {
		// 优先从数据库获取旧 IP (减少一次外网请求)
		var imeiForIP string
		if w.Backend != nil {
			if v, err := w.Backend.GetIMEI(context.Background()); err == nil {
				imeiForIP = v
			}
		}
		if imeiForIP == "" && w.Modem != nil {
			imeiForIP = w.Modem.GetIMEI()
		}
		if imeiForIP != "" {
			if ip, err := db.GetDevicePublicIP(imeiForIP); err == nil && ip != "" {
				oldIPChan <- ip
				return
			}
		}
		oldV4, oldV6 := nc.GetPublicIPv4AndV6NoCache()
		oldIPChan <- representativeIP(oldV4, oldV6)
	}()

	for attempt := 1; attempt <= maxHardRetries; attempt++ {
		// 等待旧 IP 获取完成 (仅第一次)
		if attempt == 1 {
			select {
			case oldIP = <-oldIPChan:
			case <-time.After(publicIPLookupWait):
				if cached := strings.TrimSpace(w.GetCachedIP()); cached != "" {
					oldIP = cached
				} else {
					oldIP = "Unknown"
				}
			}
			logger.Info(fmt.Sprintf("[%s] 请求切换 IP", w.ID), "old_ip", oldIP)
		}

		oldPrivateIP := strings.TrimSpace(nc.GetPrivateIP())

		if err := nc.RotateIP(); err != nil {
			logger.Error(fmt.Sprintf("[%s] IP 切换失败", w.ID), "err", err)

			w.consecutiveFailures++
			if w.consecutiveFailures >= 5 {
				logger.Error(fmt.Sprintf("[%s] 连续切换 IP 失败 5 次，尝试重启模组", w.ID))
				if err := w.Backend.Reboot(context.Background()); err != nil {
					logger.Error(fmt.Sprintf("[%s] 重启模组失败", w.ID), "err", err)
				}
				w.consecutiveFailures = 0
			}
			continue
		}
		w.consecutiveFailures = 0 // 重置失败计数
		newPrivateIP := strings.TrimSpace(nc.GetPrivateIP())

		// 4. 快速探测新外网 IP（最多探测两次，避免 rotate API 长时间阻塞）
		for j := 0; j < publicProbeRetries; j++ {
			publicV4, publicV6 := nc.GetPublicIPv4AndV6NoCache()
			newIP = representativeIP(publicV4, publicV6)
			if newIP != "" && newIP != "Unknown" && newIP != oldIP {
				duration := time.Since(start)
				logger.Info(fmt.Sprintf("[%s] 切换 IP 成功", w.ID), "new_ip", newIP, "duration", duration.String())
				w.Pool.NotifyIPChanged(w.ID, oldIP, newIP, duration)
				// 更新内存缓存
				w.cacheMu.Lock()
				if publicV4 != "" {
					w.cachedIP = publicV4
				}
				if publicV6 != "" {
					w.cachedPublicIPv6 = publicV6
				}
				w.cacheTime = time.Now()
				w.cacheMu.Unlock()

				// 更新数据库中的 IP
				if imei := w.getIMEI(); imei != "" {
					internalIP := nc.GetPrivateIP()
					internalIPv6 := nc.GetPrivateIPv6()
					if err := db.UpdateDeviceIPsV6(imei, publicV4, publicV6, internalIP, internalIPv6); err != nil {
						logger.Warn(fmt.Sprintf("[%s] 更新设备 IP 失败", w.ID), "err", err)
					}
				}

				if app := w.Pool.voWiFiHost().Instance(w.ID); app != nil {
					logger.Info(fmt.Sprintf("[%s] 指令级 IP 轮换完毕，正平滑触发底层 MOBIKE 漫游", w.ID), "new_ip", newIP)
					if err := app.TriggerMOBIKE(oldIP, newIP); err != nil {
						logger.Warn(fmt.Sprintf("[%s] MOBIKE 漫游触发失败", w.ID), "err", err)
					}
				}

				return oldIP, newIP, nil
			}
			logger.Debug(fmt.Sprintf("[%s] 探测外网 IP 中...", w.ID), "try", j+1)
			time.Sleep(200 * time.Millisecond)
		}

		// 5. 兜底：公网探测可能被限流/拦截，但若私网 IP 已切换则视作成功。
		// 公网 IP 交给后台 refresh 重试机制异步补齐，避免 rotate 误报失败。
		if newPrivateIP != "" && oldPrivateIP != "" && newPrivateIP != oldPrivateIP {
			duration := time.Since(start)
			logger.Info(fmt.Sprintf("[%s] 公网 IP 暂不可得，但私网 IP 已切换，按成功处理", w.ID),
				"old_private_ip", oldPrivateIP,
				"new_private_ip", newPrivateIP,
				"duration", duration.String(),
			)

			// 立即刷新数据库中的私网 IP；公网 IP 先沿用缓存值。
			cachedPublic := w.GetCachedIP()
			if imei := w.getIMEI(); imei != "" {
				if err := db.UpdateDeviceIPsV6(imei, cachedPublic, w.GetCachedIPv6(), newPrivateIP, nc.GetPrivateIPv6()); err != nil {
					logger.Warn(fmt.Sprintf("[%s] 更新设备 IP 失败", w.ID), "err", err)
				}
			}

			// 异步继续探测公网 IP，避免阻塞 rotate 接口。
			w.Pool.refreshIPs(w, true)

			if cachedPublic != "" {
				return oldIP, cachedPublic, nil
			}
			return oldIP, "Unknown", nil
		}
	}

	return oldIP, "Unknown", fmt.Errorf("切换超时")
}

func (p *Pool) NotifyIPChanged(id, oldIP, newIP string, duration time.Duration) {
	notifier := p.getNotifier()
	if notifier == nil {
		return
	}

	// 异步发送通知，不阻塞主流程
	go func() {
		notifier.NotifyIPRotated(id, oldIP, newIP, duration)
	}()
}

func (p *Pool) Shutdown() error {
	return p.ShutdownContext(context.Background())
}

func (p *Pool) ShutdownContext(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	p.voWiFiStartMu.Lock()
	hadStarts := len(p.voWiFiStartsLive) > 0
	p.voWiFiStartMu.Unlock()
	// 先关闭所有 VoWiFi 应用实例（确保 XFRMI 接口和 SA/SP 被清理）
	firstPass := p.voWiFiHost().Instances()
	devIDs := p.voWiFiHost().InstanceIDs()
	for _, devID := range devIDs {
		logger.Info("正在关闭 VoWiFi", "device", devID)
		_ = p.stopVoWiFiAppForTeardown(ctx, devID, "shutdown")
	}

	var voiceErr error
	if p.modemVoiceCtl != nil {
		for _, worker := range p.GetAllWorkers() {
			voiceErr = errors.Join(voiceErr, p.modemVoiceCtl.Disable(ctx, worker.ID))
		}
	}
	mappingErr := errors.Join(voiceErr, p.removeAllDynamicInterfaceMappings(ctx))
	p.mu.RLock()
	for _, w := range p.workers {
		w.stopOnce.Do(func() {
			if w.stop != nil {
				close(w.stop)
			}
		})
	}
	p.mu.RUnlock()
	p.cancel()
	// Starts accepted with 202 run with p.ctx, which no request waits for: let
	// them return, then tear down a runtime one published after the list above.
	p.voWiFiStartMu.Lock()
	hadStarts = hadStarts || len(p.voWiFiStartsLive) > 0
	p.voWiFiStartMu.Unlock()
	startErr := p.waitVoWiFiStartsExited(ctx)
	lateRuntime := false
	for devID, inst := range p.voWiFiHost().Instances() {
		if firstPass[devID] != inst {
			lateRuntime = true
			_ = p.stopVoWiFiAppForTeardown(ctx, devID, "shutdown")
		}
	}
	mappingErr = errors.Join(mappingErr, startErr)
	if hadStarts || lateRuntime {
		// A cellular start that connected meanwhile may have added a mapping again.
		mappingErr = errors.Join(mappingErr, p.removeAllDynamicInterfaceMappings(ctx))
	}
	var wg sync.WaitGroup
	p.mu.RLock()
	for _, w := range p.workers {
		wg.Add(1)
		go func(worker *Worker) {
			defer wg.Done()
			if worker.Proxy != nil {
				logger.Info(fmt.Sprintf("[%s] 正在关闭代理服务器", worker.ID))
				worker.Proxy.Shutdown()
			}
		}(w)

		// 停止 QMI Core
		wg.Add(1)
		go func(worker *Worker) {
			defer wg.Done()
			if worker.QMICore != nil {
				worker.QMICore.Stop()
			}
		}(w)

		wg.Add(1)
		go func(worker *Worker) {
			defer wg.Done()
			if worker.MBIMCore != nil {
				_ = worker.MBIMCore.Close()
			}
		}(w)

		// 停止独立 QMI UIM transport（若存在）
		wg.Add(1)
		go func(worker *Worker) {
			defer wg.Done()
			if worker.ESIMQMITransport != nil {
				_ = worker.ESIMQMITransport.Stop()
			}
		}(w)
	}
	p.mu.RUnlock()

	// 等待 5 秒强制退出
	c := make(chan struct{})
	go func() {
		wg.Wait()
		close(c)
	}()

	select {
	case <-c:
		logger.Info("所有工作器已正常关闭")
		qmi.StopStartedProxy()
		return mappingErr
	case <-ctx.Done():
		qmi.StopStartedProxy()
		return errors.Join(mappingErr, ctx.Err())
	case <-time.After(5 * time.Second):
		qmi.StopStartedProxy()
		return errors.Join(mappingErr, fmt.Errorf("关闭超时"))
	}
}

func (p *Pool) PersistRuntimeState(worker *Worker) {
	if worker == nil {
		return
	}
	if worker.generation != 0 && !p.workerLifecycleOwnerCurrent(workerLifecycleOwner{worker: worker, generation: worker.generation}) {
		logger.Debug("忽略已退役 Worker 的设备状态持久化", "device", worker.ID)
		return
	}
	if resolvedBackendMode(worker.Config) == backend.BackendPCSC || (worker.Backend != nil && worker.Backend.Mode() == backend.BackendPCSC) {
		return
	}

	status := worker.ProjectDeviceStatus()
	imei := strings.TrimSpace(status.IMEI)

	if imei == "" {
		logger.Warn(fmt.Sprintf("[%s] 无法同步设备信息：IMEI 为空", worker.ID))
		return
	}

	// 更新 Device 表
	model := worker.atDeviceRules().model
	if err := db.UpsertDevice(imei, worker.ID, model, worker.Config.ATPort); err != nil {
		logger.Warn(fmt.Sprintf("[%s] 更新设备信息失败", worker.ID), "err", err)
	}
}

func (p *Pool) PersistIdentityState(worker *Worker) {
	if target := p.persistIdentityBinding(worker); target != nil {
		target.record(worker.getPhoneNumberWithContext(p.Context()))
	}
}

type modemPhoneTarget struct {
	deviceID, imsi, iccid string
}

func (target modemPhoneTarget) record(phone string) {
	if phone = strings.TrimSpace(phone); phone == "" {
		return
	}
	if err := db.RecordModemPhoneNumber(target.imsi, target.iccid, phone); err != nil {
		logger.Warn(fmt.Sprintf("[%s] 更新调制解调器本机号码失败", target.deviceID), "err", err)
	}
}

// Keep the device-to-SIM binding ordered with identity publication. Reading
// the modem number is separate so it never needs a device transition lock.
func (p *Pool) persistIdentityBinding(worker *Worker) *modemPhoneTarget {
	if worker == nil {
		return nil
	}
	if worker.generation != 0 && !p.workerLifecycleOwnerCurrent(workerLifecycleOwner{worker: worker, generation: worker.generation}) {
		logger.Debug("忽略已退役 Worker 的 SIM 身份持久化", "device", worker.ID)
		return nil
	}

	status := worker.ProjectDeviceStatus()
	iccid := strings.TrimSpace(status.ICCID)
	imsi := strings.TrimSpace(status.IMSI)
	if iccid == "" {
		return nil
	}
	imei := strings.TrimSpace(status.IMEI)
	operator := strings.TrimSpace(status.Operator)

	if resolvedBackendMode(worker.Config) == backend.BackendPCSC || (worker.Backend != nil && worker.Backend.Mode() == backend.BackendPCSC) {
		if operator == "" {
			operator = strings.TrimSpace(status.NativeSPN)
		}
		// Under the card's commit lock: the upsert can merge aliased policy rows.
		if err := p.WithCardPolicyCommit(iccid, func() error { return db.UpsertSIMCard(iccid, imsi, "", operator, nil) }); err != nil {
			logger.Warn(fmt.Sprintf("[%s] 更新 SIM 卡信息失败", worker.ID), "err", err)
		}
		return nil
	}

	if imei == "" {
		logger.Warn(fmt.Sprintf("[%s] 无法同步设备 SIM 身份：IMEI 为空", worker.ID))
		return nil
	}

	if err := p.WithCardPolicyCommit(iccid, func() error { return db.UpsertSIMCard(iccid, imsi, "", operator, &imei) }); err != nil {
		logger.Warn(fmt.Sprintf("[%s] 更新 SIM 卡信息失败", worker.ID), "err", err)
	}
	if err := db.UpdateDeviceCurrentSIM(imei, &iccid); err != nil {
		logger.Warn(fmt.Sprintf("[%s] 更新设备 SIM 关联失败", worker.ID), "err", err)
	}

	logger.Info(fmt.Sprintf("[%s] 设备 SIM 身份已同步到数据库", worker.ID),
		"imei", imei, "iccid", iccid, "backend", func() string {
			if worker.Backend != nil {
				return worker.Backend.Mode()
			}
			return "none"
		}())
	return &modemPhoneTarget{deviceID: worker.ID, imsi: imsi, iccid: iccid}
}
