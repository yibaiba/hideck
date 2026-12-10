package mbimcore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/netprobe"
	"github.com/yibaiba/hideck/pkg/mbim"
)

const (
	dataSessionID                    = 0
	defaultDataConnectCommandTimeout = 120 * time.Second
)

var (
	ErrNetworkNotRegistered = errors.New("mbimcore: network not registered")
	defaultPublicIPURLs     = []string{
		"https://api.ipify.org",
		"https://ident.me",
		"https://ifconfig.me/ip",
		"https://httpbin.org/ip",
	}
)

const (
	registerStateHome    uint32 = 3
	registerStateRoaming uint32 = 4
)

const (
	mbimStatusBusy                 uint32 = 0x01
	mbimStatusMaxActivatedContexts uint32 = 0x0d
)

type DataConfig struct {
	APN       string
	Interface string
	IPVersion string
	Username  string
	Password  string
}

// ApplyNetworkConfig updates the next MBIM data session and reports whether a
// connected session must be re-established.
func (m *Manager) ApplyNetworkConfig(cfg config.DeviceConfig) (bool, error) {
	if _, _, err := config.ResolveIPFamily(cfg.IPVersion); err != nil {
		return false, err
	}
	next := DataConfig{
		APN:       strings.TrimSpace(cfg.APN),
		Interface: strings.TrimSpace(cfg.Interface),
		IPVersion: strings.TrimSpace(cfg.IPVersion),
	}
	m.dataMu.Lock()
	defer m.dataMu.Unlock()
	m.mu.Lock()
	changed := m.dataCfg != next
	m.dataCfg = next
	if m.netcfg == nil {
		m.netcfg = realNetConfigurator{}
	}
	m.mu.Unlock()
	return changed, nil
}

func ipTypeFromVersion(v string) uint32 {
	enableV4, enableV6, err := config.ResolveIPFamily(v)
	switch {
	case err != nil, enableV4 && enableV6:
		return mbim.ContextIPTypeIPv4v6
	case enableV6:
		return mbim.ContextIPTypeIPv6
	default:
		return mbim.ContextIPTypeIPv4
	}
}

func (m *Manager) Connect() error {
	m.dataMu.Lock()
	defer m.dataMu.Unlock()
	return m.connectLocked()
}

// connectLocked performs the CONNECT/IP_CONFIGURATION exchange. Callers must
// hold m.dataMu.
func (m *Manager) connectLocked() error {
	m.mu.Lock()
	m.staged = nil // superseded: this connect brings the bearer up itself
	m.mu.Unlock()
	s, err := m.activateLocked(true)
	if err != nil {
		return err
	}
	return m.putOnHostLocked(s)
}

// activatedSession is a data bearer brought up, with the IP configuration
// the network assigned it, not yet configured on the host.
type activatedSession struct {
	d   *mbim.Device
	cfg DataConfig
	nc  netConfigurator
	ipc mbim.IPConfiguration
	// lost: the network deactivated the bearer before it was put on the host.
	lost bool // under mu
}

// activateLocked brings the data bearer up and reads its IP configuration:
// the slow part of a connect. markDesired sets desiredConnection once
// registered, as Connect always has. Callers must hold m.dataMu.
func (m *Manager) activateLocked(markDesired bool) (*activatedSession, error) {
	d, err := m.device()
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), m.connectTimeoutOrDefault())
	defer cancel()
	if err := m.ensureRegistered(ctx, d); err != nil {
		return nil, err
	}

	m.mu.Lock()
	cfg := m.dataCfg
	nc := m.netcfg
	if markDesired {
		m.desiredConnection = true
	}
	m.mu.Unlock()
	if nc == nil {
		nc = realNetConfigurator{}
	}

	st, err := m.activateDataSessionWithRetry(ctx, d, cfg)
	if errors.Is(err, context.DeadlineExceeded) {
		recoveryCtx, recoveryCancel := context.WithTimeout(context.Background(), m.connectTimeoutOrDefault())
		defer recoveryCancel()
		if reopenErr := m.reopenControlPlaneForDataConnect(recoveryCtx); reopenErr != nil {
			return nil, fmt.Errorf("mbimcore: CONNECT activate timeout recovery: %w", reopenErr)
		}
		ctx = recoveryCtx
		d, err = m.device()
		if err != nil {
			return nil, err
		}
		if err := m.ensureRegistered(ctx, d); err != nil {
			return nil, err
		}
		st, err = m.activateDataSessionWithRetry(ctx, d, cfg)
	}
	if err != nil {
		recovered, recoverErr := recoverStaleDataSession(ctx, d, err)
		if recoverErr != nil {
			return nil, recoverErr
		}
		if recovered {
			st, err = m.activateDataSessionWithRetry(ctx, d, cfg)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("mbimcore: CONNECT activate: %w", err)
	}
	if st.ActivationState != mbim.ActivationStateActivated {
		return nil, fmt.Errorf("mbimcore: CONNECT not activated (state=%d nwerror=%d)", st.ActivationState, st.NwError)
	}

	s := &activatedSession{d: d, cfg: cfg, nc: nc}
	if !markDesired {
		// A prepared connect is staged once activated: a deactivation during
		// the IP query marks it lost.
		m.mu.Lock()
		m.staged = s
		m.mu.Unlock()
	}
	ipc, err := mbim.QueryIPConfiguration(ctx, d, dataSessionID)
	if err != nil {
		err = fmt.Errorf("mbimcore: IP_CONFIGURATION: %w", err)
	} else if ipc.IPv4Address == "" && ipc.IPv6Address == "" {
		err = fmt.Errorf("mbimcore: no IP assigned")
	}
	if err != nil {
		if !markDesired {
			// The caller gets no abort for a failed prepare: deactivate its
			// bearer here, still under dataMu, so no later connect is touched.
			if abortErr := m.abortStagedLocked(s); abortErr != nil {
				err = fmt.Errorf("%w; deactivate failed prepare: %w", err, abortErr)
			} else {
				err = fmt.Errorf("%w (prepared bearer deactivated)", err)
			}
		}
		return nil, err
	}
	s.ipc = ipc
	return s, nil
}

// putOnHostLocked configures an activated bearer on the host and marks the
// manager connected. Callers must hold m.dataMu.
func (m *Manager) putOnHostLocked(s *activatedSession) error {
	if err := m.applyIPConfig(s.nc, s.cfg.Interface, s.ipc); err != nil {
		ctx, cancel := context.WithTimeout(context.Background(), m.connectTimeoutOrDefault())
		defer cancel()
		_, _ = mbim.Connect(ctx, s.d, dataSessionID, mbim.ActivationCommandDeactivate, "", "", "", mbim.AuthProtocolNone, mbim.ContextIPTypeDefault)
		_ = s.nc.Flush(s.cfg.Interface)
		return fmt.Errorf("mbimcore: apply IP config: %w", err)
	}

	m.mu.Lock()
	m.privateIPv4 = s.ipc.IPv4Address
	m.privateIPv6 = s.ipc.IPv6Address
	m.connected = true
	m.mu.Unlock()
	return nil
}

// ErrStagedConnectSuperseded reports a prepared connect that a disconnect,
// close, reconnect or the network ended before it was committed.
var ErrStagedConnectSuperseded = errors.New("mbimcore: prepared data connect was superseded")

// ErrPrepareConnected reports a PrepareConnect while the manager is connected.
var ErrPrepareConnected = errors.New("mbimcore: cannot prepare a data connect while connected")

// PrepareConnect does the slow part of Connect — registration, bearer
// activation, IP configuration query — and returns commit, which configures
// the bearer on the host and marks the manager connected, and abort, which
// deactivates it. Until commit nothing is set on the host and the manager does
// not reconnect by itself. A Disconnect, Close, Connect or another
// PrepareConnect meanwhile supersedes it: commit then fails and abort does
// nothing.
func (m *Manager) PrepareConnect() (commit func() error, abort func() error, err error) {
	m.dataMu.Lock()
	defer m.dataMu.Unlock()
	m.mu.Lock()
	if m.connected { // a Connect or reconnect came up meanwhile: its bearer is not touched
		m.mu.Unlock()
		return nil, nil, ErrPrepareConnected
	}
	m.staged = nil
	m.mu.Unlock()
	s, err := m.activateLocked(false) // staged by it
	if err != nil {
		return nil, nil, err
	}
	return func() error { return m.commitStaged(s) }, func() error { return m.abortStaged(s) }, nil
}

// ErrStagedConnectBusy reports a commit that found another data operation
// running; the prepared connect is superseded rather than waited for.
var ErrStagedConnectBusy = fmt.Errorf("%w: another data operation is running", ErrStagedConnectSuperseded)

// commitStaged runs inside the caller's policy locks, so it waits for nothing:
// a data operation in progress makes it fail, and a failure leaves s staged
// for abort, run outside those locks, to deactivate.
func (m *Manager) commitStaged(s *activatedSession) error {
	if !m.dataMu.TryLock() {
		return ErrStagedConnectBusy
	}
	defer m.dataMu.Unlock()
	m.mu.Lock()
	current := m.staged == s && !s.lost && m.dev == s.d
	m.mu.Unlock()
	if !current {
		return ErrStagedConnectSuperseded
	}
	if err := m.applyIPConfig(s.nc, s.cfg.Interface, s.ipc); err != nil {
		_ = s.nc.Flush(s.cfg.Interface)
		return fmt.Errorf("mbimcore: apply IP config: %w", err)
	}
	m.mu.Lock()
	if s.lost { // deactivated by the network while the host was configured
		m.mu.Unlock()
		_ = s.nc.Flush(s.cfg.Interface)
		return ErrStagedConnectSuperseded
	}
	m.staged = nil
	m.privateIPv4 = s.ipc.IPv4Address
	m.privateIPv6 = s.ipc.IPv6Address
	m.connected = true
	m.desiredConnection = true
	m.mu.Unlock()
	return nil
}

func (m *Manager) abortStaged(s *activatedSession) error {
	m.dataMu.Lock()
	defer m.dataMu.Unlock()
	return m.abortStagedLocked(s)
}

// abortStagedLocked deactivates s if it is still the staged connect. Callers
// must hold m.dataMu.
func (m *Manager) abortStagedLocked(s *activatedSession) error {
	m.mu.Lock()
	current := m.staged == s
	if current {
		m.staged = nil
	}
	m.mu.Unlock()
	if !current {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err := mbim.Connect(ctx, s.d, dataSessionID, mbim.ActivationCommandDeactivate, "", "", "", mbim.AuthProtocolNone, mbim.ContextIPTypeDefault)
	return err
}

func (m *Manager) connectTimeoutOrDefault() time.Duration {
	if m.connectTimeout > 0 {
		return m.connectTimeout
	}
	return defaultDataConnectCommandTimeout
}

func activateDataSession(ctx context.Context, d *mbim.Device, cfg DataConfig) (mbim.ConnectState, error) {
	return mbim.Connect(ctx, d, dataSessionID, mbim.ActivationCommandActivate, cfg.APN, cfg.Username, cfg.Password, mbim.AuthProtocolNone, ipTypeFromVersion(cfg.IPVersion))
}

func (m *Manager) activateDataSessionWithRetry(ctx context.Context, d *mbim.Device, cfg DataConfig) (mbim.ConnectState, error) {
	attempts := m.activateMaxAttempts
	if attempts <= 0 {
		attempts = 1
	}
	delay := m.activateRetryDelay
	if delay <= 0 {
		delay = time.Second
	}
	var st mbim.ConnectState
	var err error
	for attempt := 1; attempt <= attempts; attempt++ {
		st, err = activateDataSession(ctx, d, cfg)
		if err == nil || !isConnectStatus(err, mbimStatusBusy) || attempt == attempts {
			return st, err
		}
		if sleepErr := sleepContext(ctx, delay); sleepErr != nil {
			return st, sleepErr
		}
		if delay < 5*time.Second {
			delay *= 2
		}
	}
	return st, err
}

func recoverStaleDataSession(ctx context.Context, d *mbim.Device, activateErr error) (bool, error) {
	if !isConnectStatus(activateErr, mbimStatusMaxActivatedContexts) {
		return false, nil
	}
	if _, err := mbim.Connect(ctx, d, dataSessionID, mbim.ActivationCommandDeactivate, "", "", "", mbim.AuthProtocolNone, mbim.ContextIPTypeDefault); err != nil {
		return true, fmt.Errorf("mbimcore: CONNECT recover stale session: deactivate after max activated contexts: %w", err)
	}
	return true, nil
}

func isConnectStatus(err error, status uint32) bool {
	var se *mbim.StatusError
	return errors.As(err, &se) && se.Op == "CONNECT" && se.Status == status
}

func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (m *Manager) reopenControlPlaneForDataConnect(ctx context.Context) error {
	m.mu.Lock()
	dev, mon := m.dev, m.mon
	waiter := m.ussdWaiter
	healthDone := m.healthDone
	m.dev, m.mon, m.ussdWaiter = nil, nil, nil
	m.connected = false
	m.staged = nil
	m.privateIPv4, m.privateIPv6 = "", ""
	m.mu.Unlock()
	m.recoveryGate.Store(false)

	notifyUSSDWaiter(waiter, errUSSDClosed)
	if mon != nil {
		mon.Stop()
	}
	if healthDone != nil {
		m.healthOnce.Do(func() { close(healthDone) })
	}
	if dev != nil {
		_ = dev.Close()
	}

	return m.Open(ctx)
}

func (m *Manager) Disconnect() error {
	m.dataMu.Lock()
	defer m.dataMu.Unlock()
	return m.disconnectLocked()
}

// disconnectLocked performs the deactivate/flush sequence. Callers must hold
// m.dataMu.
func (m *Manager) disconnectLocked() error {
	m.mu.Lock()
	m.desiredConnection = false
	connected := m.connected
	staged := m.staged != nil // up, not on the host: deactivated as well
	m.staged = nil
	iface := m.dataCfg.Interface
	nc := m.netcfg
	m.mu.Unlock()
	if !connected && !staged {
		return nil
	}

	d, err := m.device()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err = mbim.Connect(ctx, d, dataSessionID, mbim.ActivationCommandDeactivate, "", "", "", mbim.AuthProtocolNone, mbim.ContextIPTypeDefault)
	if nc != nil {
		_ = nc.Flush(iface)
	}
	m.mu.Lock()
	m.connected = false
	m.privateIPv4, m.privateIPv6 = "", ""
	m.mu.Unlock()
	return err
}

func (m *Manager) RotateIP() error {
	if !m.IsConnected() {
		return fmt.Errorf("mbimcore: network_not_connected")
	}
	m.dataMu.Lock()
	defer m.dataMu.Unlock()
	if err := m.disconnectLocked(); err != nil {
		return fmt.Errorf("mbimcore: rotate disconnect: %w", err)
	}
	return m.connectLocked()
}

func (m *Manager) IsConnected() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.connected
}

func (m *Manager) GetPrivateIP() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.privateIPv4
}

func (m *Manager) GetPrivateIPv6() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.privateIPv6
}

func (m *Manager) GetPublicIPv4AndV6NoCache() (publicV4 string, publicV6 string) {
	m.mu.Lock()
	cfg := m.dataCfg
	urls := append([]string(nil), m.publicIPURLs...)
	privateIPv6 := m.privateIPv6
	m.mu.Unlock()

	enableV4, enableV6, err := config.ResolveIPFamily(cfg.IPVersion)
	if err != nil {
		enableV4, enableV6 = true, false
	}
	if enableV6 && strings.TrimSpace(privateIPv6) == "" {
		enableV6 = false
	}

	prober := netprobe.New(netprobe.Config{Interface: cfg.Interface, URLs: urls, Timeout: 10 * time.Second})
	if enableV4 {
		publicV4 = prober.Probe(context.Background(), netprobe.FamilyV4)
	}
	if enableV6 {
		publicV6 = prober.Probe(context.Background(), netprobe.FamilyV6)
	}
	return publicV4, publicV6
}

func (m *Manager) applyIPConfig(nc netConfigurator, iface string, ipc mbim.IPConfiguration) error {
	if ipc.IPv4Address != "" {
		if err := nc.SetIPv4(iface, ipc.IPv4Address, int(ipc.IPv4PrefixLength)); err != nil {
			return err
		}
	}
	if ipc.IPv6Address != "" {
		if err := nc.SetIPv6(iface, ipc.IPv6Address, int(ipc.IPv6PrefixLength)); err != nil {
			return err
		}
	}
	if ipc.IPv4MTU > 0 {
		if err := nc.SetMTU(iface, int(ipc.IPv4MTU)); err != nil {
			return err
		}
	}
	if err := nc.BringUp(iface); err != nil {
		return err
	}
	if ipc.IPv4Gateway != "" {
		if err := nc.AddDefaultRoute(iface, ipc.IPv4Gateway); err != nil {
			return err
		}
	}
	dns := append(append([]string{}, ipc.IPv4DNS...), ipc.IPv6DNS...)
	if len(dns) > 0 {
		if err := nc.SetDNS(dns); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) handleConnectIndication(st mbim.ConnectState) {
	if st.ActivationState != mbim.ActivationStateDeactivated && st.ActivationState != mbim.ActivationStateDeactivating {
		return
	}
	m.mu.Lock()
	desired := m.desiredConnection
	m.connected = false
	if m.staged != nil {
		m.staged.lost = true
	}
	m.mu.Unlock()
	if !desired {
		return
	}
	go m.reconnectWithBackoff()
}

func (m *Manager) reconnectWithBackoff() {
	if !m.reconnectGate.CompareAndSwap(false, true) {
		return
	}
	defer m.reconnectGate.Store(false)
	backoff := time.Second
	for attempt := 0; attempt < 6; attempt++ {
		m.mu.Lock()
		desired := m.desiredConnection
		m.mu.Unlock()
		if !desired {
			return
		}
		if err := m.Connect(); err == nil {
			return
		}
		time.Sleep(backoff)
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func (m *Manager) ensureRegistered(ctx context.Context, d *mbim.Device) error {
	m.mu.Lock()
	timeout := m.registrationTimeout
	m.mu.Unlock()
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	deadline := time.Now().Add(timeout)
	for {
		rs, err := mbim.QueryRegisterState(ctx, d)
		if err == nil && (rs.RegisterState == registerStateHome || rs.RegisterState == registerStateRoaming) {
			return nil
		}
		if time.Now().After(deadline) {
			return ErrNetworkNotRegistered
		}
		time.Sleep(500 * time.Millisecond)
	}
}
