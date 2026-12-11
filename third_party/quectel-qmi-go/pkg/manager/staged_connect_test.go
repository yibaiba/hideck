package manager

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/iniwex5/quectel-qmi-go/pkg/qmi"
)

// newStagedConnectTestManager dials an IPv4 call with handle 0x11 and records
// the stopped handles.
func newStagedConnectTestManager(t *testing.T) (*Manager, *recordingNetworkConfigurator, *[]uint32) {
	t.Helper()
	network := &recordingNetworkConfigurator{}
	m := newDataPlaneTestManager(network)
	m.coreReady = true
	m.state = StateDisconnected
	m.cfg.AutoReconnect = true
	m.cfg.EnableIPv4, m.cfg.EnableIPv6 = true, false
	m.wda = &qmi.WDAService{} // data format already set
	m.querySignalStrength = func(context.Context) (*qmi.SignalStrength, error) { return nil, errors.New("not in test") }
	m.queryServingSystem = func(context.Context) (*qmi.ServingSystem, error) { return nil, errors.New("not in test") }
	m.ensureNASServiceHook = func() (*qmi.NASService, error) { return nil, errors.New("not in test") }
	m.startNetworkInterfaceHook = func(context.Context, *qmi.WDSService, uint8) (uint32, error) { return 0x11, nil }
	m.getRuntimeSettingsHook = runtimeSettingsHook(new(string))
	stopped := &[]uint32{}
	m.stopNetworkInterfaceHook = func(_ context.Context, _ *qmi.WDSService, handle uint32) error {
		*stopped = append(*stopped, handle)
		return nil
	}
	return m, network, stopped
}

func hasNetworkOperation(calls []networkCall, operation string) bool {
	return slices.ContainsFunc(calls, func(c networkCall) bool { return c.operation == operation })
}

func assertNoReconnectScheduled(t *testing.T, m *Manager) {
	t.Helper()
	select {
	case event := <-m.eventCh:
		t.Fatalf("unexpected internal event %v", event)
	default:
	}
	if n := m.reconnectScheduled.Load(); n != 0 {
		t.Fatalf("reconnects scheduled = %d, want 0", n)
	}
}

func TestPrepareConnectConfiguresHostOnlyOnCommit(t *testing.T) {
	m, network, _ := newStagedConnectTestManager(t)

	commit, _, err := m.PrepareConnect()
	if err != nil {
		t.Fatalf("PrepareConnect() error = %v", err)
	}
	if hasNetworkOperation(network.calls, "set-v4") {
		t.Fatal("prepared connect configured the host before commit")
	}
	if m.state != StateConnecting || m.desiredConnection || m.handleV4 != 0x11 {
		t.Fatalf("prepared: state=%s desired=%v handle=%#x, want Connecting, not desired, 0x11", m.state, m.desiredConnection, m.handleV4)
	}

	// A status check meanwhile must leave the prepared call alone.
	m.client = &qmi.Client{}
	m.queryPacketServiceState = func(context.Context) (qmi.ConnectionStatus, error) {
		t.Fatal("status check queried the prepared data call")
		return qmi.StatusConnected, nil
	}
	m.doStatusCheck(true)
	m.queryPacketServiceState = nil
	if hasNetworkOperation(network.calls, "set-v4") || m.state != StateConnecting {
		t.Fatalf("status check put the prepared call online: state=%s", m.state)
	}

	if err := commit(); err != nil {
		t.Fatalf("commit() error = %v", err)
	}
	if !hasNetworkOperation(network.calls, "set-v4") {
		t.Fatal("commit did not configure the host")
	}
	if m.state != StateConnected || !m.desiredConnection {
		t.Fatalf("committed: state=%s desired=%v, want Connected and desired", m.state, m.desiredConnection)
	}
}

func TestPrepareConnectAbortStopsCallsWithoutRedial(t *testing.T) {
	m, network, stopped := newStagedConnectTestManager(t)

	_, abort, err := m.PrepareConnect()
	if err != nil {
		t.Fatalf("PrepareConnect() error = %v", err)
	}
	if err := abort(); err != nil {
		t.Fatalf("abort() error = %v", err)
	}
	if !slices.Equal(*stopped, []uint32{0x11}) {
		t.Fatalf("stopped handles = %#v, want the prepared call", *stopped)
	}
	if hasNetworkOperation(network.calls, "set-v4") {
		t.Fatal("aborted connect configured the host")
	}
	if m.state != StateDisconnected || m.desiredConnection || m.handleV4 != 0 {
		t.Fatalf("aborted: state=%s desired=%v handle=%#x", m.state, m.desiredConnection, m.handleV4)
	}
	assertNoReconnectScheduled(t, m)
}

func TestPrepareConnectSupersededByDisconnect(t *testing.T) {
	m, network, stopped := newStagedConnectTestManager(t)

	commit, abort, err := m.PrepareConnect()
	if err != nil {
		t.Fatalf("PrepareConnect() error = %v", err)
	}
	if err := m.Disconnect(); err != nil {
		t.Fatalf("Disconnect() error = %v", err)
	}
	if err := commit(); !errors.Is(err, ErrStagedConnectSuperseded) {
		t.Fatalf("commit() after Disconnect error = %v, want ErrStagedConnectSuperseded", err)
	}
	if err := abort(); err != nil {
		t.Fatalf("abort() after Disconnect error = %v", err)
	}
	if !slices.Equal(*stopped, []uint32{0x11}) {
		t.Fatalf("stopped handles = %#v, want one stop by Disconnect", *stopped)
	}
	if hasNetworkOperation(network.calls, "set-v4") || m.state != StateDisconnected {
		t.Fatalf("superseded connect went online: state=%s", m.state)
	}
}

func TestPrepareConnectDialFailureIsReturnedNotRedialled(t *testing.T) {
	m, _, _ := newStagedConnectTestManager(t)
	dialErr := errors.New("dial rejected")
	m.startNetworkInterfaceHook = func(context.Context, *qmi.WDSService, uint8) (uint32, error) { return 0, dialErr }

	if _, _, err := m.PrepareConnect(); !errors.Is(err, dialErr) {
		t.Fatalf("PrepareConnect() error = %v, want %v", err, dialErr)
	}
	if m.state != StateDisconnected || m.staged || m.desiredConnection {
		t.Fatalf("after failed prepare: state=%s staged=%v desired=%v", m.state, m.staged, m.desiredConnection)
	}
	assertNoReconnectScheduled(t, m)
}

// hideck#132 round 2: commit runs inside the caller's policy locks. It reads
// nothing from the modem, does not wait for a data operation in progress, and
// a host failure leaves the calls staged for abort, run after those locks.
func TestPreparedCommitWaitsForNothing(t *testing.T) {
	m, network, stopped := newStagedConnectTestManager(t)
	var reads int
	readSettings := m.getRuntimeSettingsHook
	m.getRuntimeSettingsHook = func(ctx context.Context, wds *qmi.WDSService, family uint8) (*qmi.RuntimeSettings, error) {
		reads++
		return readSettings(ctx, wds, family)
	}
	commit, _, err := m.PrepareConnect()
	if err != nil {
		t.Fatalf("PrepareConnect() error = %v", err)
	}
	m.dataOpMu.Lock() // another data operation running
	err = commit()
	m.dataOpMu.Unlock()
	if !errors.Is(err, ErrStagedConnectBusy) || hasNetworkOperation(network.calls, "set-v4") {
		t.Fatalf("commit during a data operation: err=%v; want busy, host untouched", err)
	}
	readsAtPrepare := reads
	if err := commit(); err != nil {
		t.Fatalf("commit() error = %v", err)
	}
	if reads != readsAtPrepare || readsAtPrepare == 0 {
		t.Fatalf("runtime settings reads: %d at prepare, %d after commit; want all at prepare", readsAtPrepare, reads)
	}

	m, network, stopped = newStagedConnectTestManager(t)
	network.failures = map[string]error{"set-v4:" + m.dataPlaneInterface(): errors.New("netlink refused")}
	commit, abort, err := m.PrepareConnect()
	if err != nil {
		t.Fatalf("PrepareConnect() error = %v", err)
	}
	if err := commit(); err == nil || m.state == StateConnected || m.desiredConnection || len(*stopped) != 0 {
		t.Fatalf("commit with host failure: err=%v state=%s desired=%v stopped=%v; want failed, calls left to abort", err, m.state, m.desiredConnection, *stopped)
	}
	assertNoReconnectScheduled(t, m)
	if err := abort(); err != nil || !slices.Equal(*stopped, []uint32{0x11}) || m.state != StateDisconnected {
		t.Fatalf("abort after the failed commit: err=%v stopped=%v state=%s; want the call stopped", err, *stopped, m.state)
	}
}

// Abort keeps the connect staged until its calls are stopped: a status check
// meanwhile does not put the call being stopped on the host.
func TestAbortKeepsStatusChecksOutUntilCallsStop(t *testing.T) {
	m, network, _ := newStagedConnectTestManager(t)
	_, abort, err := m.PrepareConnect()
	if err != nil {
		t.Fatalf("PrepareConnect() error = %v", err)
	}
	m.client = &qmi.Client{}
	m.queryPacketServiceState = func(context.Context) (qmi.ConnectionStatus, error) {
		t.Error("status check queried the call being aborted")
		return qmi.StatusConnected, nil
	}
	m.stopNetworkInterfaceHook = func(context.Context, *qmi.WDSService, uint32) error {
		m.doStatusCheck(true) // the modem still has the call up
		return nil
	}
	if err := abort(); err != nil {
		t.Fatalf("abort() error = %v", err)
	}
	if hasNetworkOperation(network.calls, "set-v4") || m.state != StateDisconnected {
		t.Fatalf("aborted: state=%s; want disconnected, host untouched", m.state)
	}
}

// Connect while a prepared connect is pending does not take it over: wanting
// the connection there would redial one its caller gave up.
func TestConnectLeavesPendingPreparedConnect(t *testing.T) {
	m, _, _ := newStagedConnectTestManager(t)
	_, abort, err := m.PrepareConnect()
	if err != nil {
		t.Fatalf("PrepareConnect() error = %v", err)
	}
	if err := m.Connect(); err == nil || m.desiredConnection {
		t.Fatalf("Connect during a prepared connect: err=%v desired=%v; want refused, not desired", err, m.desiredConnection)
	}
	if err := abort(); err != nil {
		t.Fatalf("abort() error = %v", err)
	}
	assertNoReconnectScheduled(t, m)
}

// A prepare that fails after dialling stays staged while its calls stop, as an
// abort does: no status check puts the failed call on the host meanwhile.
func TestFailedPrepareKeepsStatusChecksOutUntilCallsStop(t *testing.T) {
	m, network, _ := newStagedConnectTestManager(t)
	m.getRuntimeSettingsHook = func(context.Context, *qmi.WDSService, uint8) (*qmi.RuntimeSettings, error) {
		return nil, errors.New("settings query timed out")
	}
	m.queryPacketServiceState = func(context.Context) (qmi.ConnectionStatus, error) {
		t.Error("status check queried the call of the failed prepare")
		return qmi.StatusConnected, nil
	}
	m.stopNetworkInterfaceHook = func(context.Context, *qmi.WDSService, uint32) error {
		m.client = &qmi.Client{}
		m.doStatusCheck(true) // the modem still has the call up
		return nil
	}
	if _, _, err := m.PrepareConnect(); err == nil {
		t.Fatal("PrepareConnect() succeeded; want the settings failure")
	}
	if hasNetworkOperation(network.calls, "set-v4") || m.state != StateDisconnected || m.staged {
		t.Fatalf("failed prepare: state=%s staged=%v; want disconnected, not staged, host untouched", m.state, m.staged)
	}
}
