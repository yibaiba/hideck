package device

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/damonto/euicc-go/driver"
	"github.com/yibaiba/hideck/internal/apduarbiter"
	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/esim"
	"github.com/yibaiba/hideck/internal/pcsc"
	"github.com/yibaiba/hideck/pkg/logger"
	"github.com/yibaiba/hideck/pkg/smscodec"
)

var pcscCardReadTimeout = 3 * time.Second

func pcscSelector(cfg config.DeviceConfig) pcsc.Selector {
	return pcsc.Selector{
		USBPath: strings.TrimSpace(cfg.PCSCUSBPath), ReaderName: strings.TrimSpace(cfg.PCSCReaderName),
	}
}

func (p *Pool) addPCSCWorkerFromConfig(devCfg config.DeviceConfig, attempt uint64) (*Worker, error) {
	service := p.sharedPCSCService()
	selection, err := resolvePCSCReader(p.ctx, service, pcscSelector(devCfg))
	if err != nil {
		return nil, err
	}
	reader := selection.reader
	devCfg = bindPCSCReader(devCfg, reader)
	deviceBackend, err := newPCSCDeviceBackend(service, pcscSelector(devCfg), devCfg.SIMPINEnv)
	if err != nil {
		return nil, err
	}
	w := newPCSCWorker(p, devCfg, service, deviceBackend)
	deviceBackend.onClosed = func() { p.releasePCSCReader(w) }
	p.assignWorkerGeneration(w)
	w.EsimMgr = p.newPCSCEsimManager(w, service, pcscSelector(devCfg))
	if !p.isRebuildAttemptCurrent(devCfg.ID, attempt) {
		_ = deviceBackend.Close()
		return nil, fmt.Errorf("设备 %s 启动流程已超时放弃", devCfg.ID)
	}
	if err := p.registerWorkerStartingChecked(w, func() error {
		return p.claimPCSCReaderLocked(w, selection)
	}); err != nil {
		logger.Warn("PC/SC 读卡器登记失败", "device", w.ID, "reader", reader.Name, "usb_path", reader.USBPath, "err", err)
		_ = deviceBackend.Close()
		return nil, err
	}
	if err := w.RefreshIdentityLive(nil, "pcsc_startup"); err != nil {
		p.removeWorkerRegistrationIfCurrent(w)
		_ = deviceBackend.Close()
		return nil, err
	}
	w.setCachedHealthy(true)
	p.PersistIdentityState(w)
	if w.CurrentICCID() != "" {
		p.resolveAndApplyPolicy(w, "pcsc_startup")
	}
	logger.Info("PC/SC 读卡器设备已启动", "device", devCfg.ID, "reader", reader.Name, "usb_path", reader.USBPath,
		"stable_usb_path", reader.StableUSBPath, "path_error", reader.PathError, "bound_by", devCfg.PCSCUSBPath)
	return w, nil
}

func (p *Pool) sharedPCSCService() *pcsc.Service {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pcscService == nil {
		p.pcscService = pcsc.New()
	}
	return p.pcscService
}

// ReadPCSCCard identifies the card in one of the scanned readers. The worker that holds the reader already
// knows its card, so only a free reader is opened. PC/SC calls ignore ctx, so the wait is
// bounded here: one stuck card must not block the whole reader list.
func (p *Pool) ReadPCSCCard(ctx context.Context, reader pcsc.Reader, readers []pcsc.Reader) (pcsc.Identity, error) {
	if owner := p.pcscReaderOwner(pcscReaderSelection{reader: reader, readers: readers}); owner != nil {
		status := owner.ProjectDeviceStatus()
		return pcsc.Identity{ICCID: status.ICCID, SPN: status.NativeSPN}, nil
	}
	selector := reader.Selector()
	if reader.StableUSBPath != "" {
		selector.USBPath = reader.StableUSBPath
	}
	ctx, cancel := context.WithTimeout(ctx, pcscCardReadTimeout)
	defer cancel()
	type result struct {
		identity pcsc.Identity
		err      error
	}
	done := make(chan result, 1)
	go func() {
		identity, err := p.sharedPCSCService().ReadPublicIdentity(ctx, selector)
		done <- result{identity, err}
	}()
	select {
	case read := <-done:
		return read.identity, read.err
	case <-ctx.Done():
		return pcsc.Identity{}, fmt.Errorf("读卡没有完成，上限 %s: %w", pcscCardReadTimeout, ctx.Err())
	}
}

func (p *Pool) reconcilePCSCReaders(opts rescanReconnectOptions, allDevices, devices []config.DeviceConfig) error {
	if len(devices) == 0 {
		return nil
	}
	p.pcscReconcileMu.Lock()
	defer p.pcscReconcileMu.Unlock()
	readers, err := p.sharedPCSCService().Readers(p.ctx)
	if err != nil {
		return fmt.Errorf("PC/SC 读卡器重扫失败: %w", err)
	}
	for _, snapshot := range devices {
		p.reconcilePCSCReader(opts, allDevices, snapshot, readers)
	}
	return nil
}

func (p *Pool) reconcilePCSCReader(
	opts rescanReconnectOptions,
	fallback []config.DeviceConfig,
	snapshot config.DeviceConfig,
	readers []pcsc.Reader,
) {
	releaseMutation := p.AcquireManagedDeviceMutation(snapshot.ID)
	defer releaseMutation()
	devices := p.managedDevicesAfterLease(fallback)
	cfg, ok := configuredDeviceByID(devices, snapshot.ID)
	if !ok || resolvedBackendMode(cfg) != backend.BackendPCSC ||
		!FreeDeviceLimitAllowsConfiguredDevice(devices, cfg.ID) || !opts.allowWorkerMutation(cfg.ID) {
		return
	}
	reader, found := pcsc.MatchReader(readers, pcscSelector(cfg))
	worker := p.GetWorker(cfg.ID)
	if !found || !reader.CardPresent {
		if worker == nil && opts.quiet {
			return
		}
		reason := pcsc.ErrNoCard
		if !found {
			reason = pcsc.NotFoundError(readers, pcscSelector(cfg))
		}
		logger.Info("PC/SC 读卡器未就绪", "device", cfg.ID, "reason", reason)
		p.removeMissingPCSCWorker(opts, cfg, worker)
		return
	}
	if worker != nil {
		return
	}
	logger.Info("检测到 PC/SC 卡片上线，自动启动", "device", cfg.ID, "reader", reader.Name)
	startedWorker, err := p.AddWorkerFromConfig(cfg)
	if err != nil {
		logger.Warn("自动启动 PC/SC 设备失败", "device", cfg.ID, "err", err)
		return
	}
	if startedWorker.Config.VoWiFiEnabled {
		start := p.captureVoWiFiReadyStart(startedWorker)
		go p.enablePCSCVoWiFiAfterRecovery(start)
	}
}

func (p *Pool) RetryPCSCPIN(ctx context.Context, deviceID string) error {
	releaseMutation := p.AcquireManagedDeviceMutation(deviceID)
	defer releaseMutation()
	cfg, err := config.GetDeviceByID(deviceID)
	if err != nil {
		return fmt.Errorf("读取设备 %s 配置失败: %w", deviceID, err)
	}
	if cfg == nil {
		return fmt.Errorf("设备 %s 不存在", deviceID)
	}
	if resolvedBackendMode(*cfg) != backend.BackendPCSC {
		return errors.New("只有 PC/SC 读卡器设备支持重新尝试 SIM PIN")
	}
	_, err = p.sharedPCSCService().AllowPINRetry(ctx, pcscSelector(*cfg))
	if err != nil {
		return fmt.Errorf("允许当前 SIM 重新验证 PIN 失败: %w", err)
	}
	logger.Info("已按用户请求允许当前 SIM 重新验证 PIN", "device", deviceID)
	return p.RebuildWorker(deviceID)
}

func (p *Pool) pcscMonitorLoop() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-ticker.C:
			devices := p.managedDevices()
			_, readers := partitionManagedDevices(devices)
			if err := p.reconcilePCSCReaders(rescanReconnectOptions{quiet: true}, devices, readers); err != nil {
				logger.Debug("PC/SC 卡片状态轮询失败", "err", err)
			}
		}
	}
}

func (p *Pool) removeMissingPCSCWorker(opts rescanReconnectOptions, cfg config.DeviceConfig, worker *Worker) {
	if worker == nil || !opts.allowWorkerMutation(cfg.ID) {
		return
	}
	logger.Info("检测到 PC/SC 卡片离线，清理 Worker", "device", cfg.ID, "reader", cfg.PCSCReaderName)
	p.teardownVoWiFiForReconnect(cfg.ID)
	if p.lifecycle != nil {
		p.lifecycle.BeginRecovery(cfg.ID, LifecyclePhaseUSBWait, "pcsc_card_missing", qmiLifecycleRecoveryTTL)
	}
	if err := p.RemoveWorker(cfg.ID); err != nil {
		logger.Warn("清理 PC/SC Worker 失败", "device", cfg.ID, "err", err)
	}
}

func (p *Pool) enablePCSCVoWiFiAfterRecovery(start voWiFiReadyStart) {
	if err := p.enableVoWiFiWhenReady(start, 5*time.Second, "pcsc_card_recovery"); err != nil {
		deviceID := ""
		if start.owner.worker != nil {
			deviceID = start.owner.worker.ID
		}
		logger.Warn("PC/SC 卡片恢复后自动重启 VoWiFi 失败", "device", deviceID, "err", err)
	}
}

func resolvePCSCReader(ctx context.Context, service *pcsc.Service, selector pcsc.Selector) (pcscReaderSelection, error) {
	readers, err := service.Readers(ctx)
	if err != nil {
		return pcscReaderSelection{}, fmt.Errorf("发现 PC/SC 读卡器失败: %w", err)
	}
	reader, ok := pcsc.MatchReader(readers, selector)
	if !ok {
		return pcscReaderSelection{}, pcsc.NotFoundError(readers, selector)
	}
	if !reader.CardPresent {
		return pcscReaderSelection{}, pcsc.ErrNoCard
	}
	return pcscReaderSelection{reader: reader, readers: readers}, nil
}

func bindPCSCReader(cfg config.DeviceConfig, reader pcsc.Reader) config.DeviceConfig {
	cfg.PCSCReaderName = reader.Name
	// A stable binding stays valid if the bus is renumbered while the worker runs.
	if reader.StableUSBPath != "" && strings.TrimSpace(cfg.PCSCUSBPath) == reader.StableUSBPath {
		cfg.PCSCUSBPath = reader.StableUSBPath
	} else {
		cfg.PCSCUSBPath = reader.USBPath
	}
	cfg.ControlDevice = reader.Name
	cfg.USBPath = reader.USBPath
	cfg.DeviceBackend = config.ESIMTransportPCSC
	cfg.ESIMTransport = config.ESIMTransportPCSC
	return cfg
}

func newPCSCWorker(p *Pool, cfg config.DeviceConfig, service *pcsc.Service, deviceBackend *pcscDeviceBackend) *Worker {
	return &Worker{
		ID: cfg.ID, Config: cfg, Backend: deviceBackend, PCSCService: service,
		APDUArbiter: apduarbiter.New(cfg.ID, apduarbiter.Options{MaxLeaseHold: 10 * time.Minute, MaxSessions: 3}),
		Pool:        p, stop: make(chan struct{}), reassembler: smscodec.NewReassembler(), smsMode: smsModeVoWiFi,
	}
}

func (p *Pool) newPCSCEsimManager(worker *Worker, service *pcsc.Service, selector pcsc.Selector) *esim.Manager {
	channelFactory := func() (driver.SmartCardChannel, error) {
		return pcsc.NewChannel(service, selector, true), nil
	}
	onBefore, onAfter, onFailed, onDegraded, onPhase := p.newLeasedESIMSwitchCallbacksForWorker(worker.ID, worker)
	manager := esim.NewManagerWithSmartCardChannelFactoryCallbacks(worker.ID, channelFactory, nil, esim.ChannelFactorySwitchCallbacks{
		OnBeforeSwitch: onBefore,
		OnAfterSwitch: func(_ esim.SwitchOperation, token uint64) {
			onAfter(token)
		},
		OnSwitchFailed: func(_ esim.SwitchOperation, token uint64, err error) {
			onFailed(token, err)
		},
		OnSwitchDegraded: func(_ esim.SwitchOperation, token uint64, phase esim.SwitchPhase, err error) {
			onDegraded(token, phase, err)
		},
		OnSwitchPhase: func(_ esim.SwitchOperation, token uint64, phase esim.SwitchPhase) {
			onPhase(token, phase)
		},
	})
	manager.SetSwitchLeaseAcquirer(p.newESIMSwitchLeaseAcquirer(worker.ID, worker))
	return manager
}
