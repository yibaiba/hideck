package mbimcore

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/yibaiba/hideck/pkg/mbim"
)

// stagedTestManager is an opened manager whose transport answers like
// TestAnswerConnectAndIPv4Config and counts CONNECT deactivate commands.
func stagedTestManager(t *testing.T) (*Manager, *fakeNetcfg, *atomic.Int32) {
	t.Helper()
	var deactivates atomic.Int32
	tr := mbim.NewFakeTransport(func(written []byte) ([]byte, bool) {
		if h, err := mbim.DecodeHeaderForTest(written); err == nil && h.Type == mbim.MessageTypeCommand && len(written) >= 56 {
			var svc mbim.UUID
			copy(svc[:], written[20:36])
			if svc.Equal(mbim.UUIDBasicConnect) && mbim.ReadU32ForTest(written[36:]) == mbim.CIDBasicConnectConnect &&
				mbim.ReadU32ForTest(written[40:]) == uint32(mbim.CommandTypeSet) &&
				mbim.ReadU32ForTest(written[52:]) == mbim.ActivationCommandDeactivate {
				deactivates.Add(1)
			}
		}
		return mbim.TestAnswerConnectAndIPv4Config(written)
	})
	m := New("/dev/cdc-wdm0", "auto")
	fnc := &fakeNetcfg{}
	m.netcfg = fnc
	m.SetDataConfig(DataConfig{APN: "internet", Interface: "wwan0", IPVersion: "v4"})
	if err := m.openWithTransport(context.Background(), tr); err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m, fnc, &deactivates
}

func desired(m *Manager) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.desiredConnection
}

// A prepared bearer is not put on the host, nor reconnected by the manager,
// until commit.
func TestPrepareConnectLeavesHostUntilCommit(t *testing.T) {
	m, fnc, _ := stagedTestManager(t)
	commit, _, err := m.PrepareConnect()
	if err != nil {
		t.Fatalf("PrepareConnect: %v", err)
	}
	if m.IsConnected() || fnc.up || fnc.v4addr != "" || desired(m) {
		t.Fatalf("prepared: connected=%v netcfg=%+v desired=%v; want nothing on the host", m.IsConnected(), fnc, desired(m))
	}
	if err := commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if !m.IsConnected() || !fnc.up || fnc.v4addr != "10.0.0.5" || !desired(m) {
		t.Fatalf("committed: connected=%v netcfg=%+v desired=%v; want on the host", m.IsConnected(), fnc, desired(m))
	}
}

// Abort deactivates the prepared bearer and leaves the host alone.
func TestPreparedConnectAbortDeactivates(t *testing.T) {
	m, fnc, deactivates := stagedTestManager(t)
	commit, abort, err := m.PrepareConnect()
	if err != nil {
		t.Fatalf("PrepareConnect: %v", err)
	}
	if err := abort(); err != nil {
		t.Fatalf("abort: %v", err)
	}
	if deactivates.Load() != 1 || m.IsConnected() || fnc.up {
		t.Fatalf("deactivates=%d connected=%v netcfg=%+v; want one deactivate, nothing on the host", deactivates.Load(), m.IsConnected(), fnc)
	}
	if err := commit(); !errors.Is(err, ErrStagedConnectSuperseded) {
		t.Fatalf("commit after abort = %v; want superseded", err)
	}
}

// A Disconnect before commit tears the prepared bearer down; the commit then
// fails and the abort does nothing more.
func TestDisconnectSupersedesPreparedConnect(t *testing.T) {
	m, fnc, deactivates := stagedTestManager(t)
	commit, abort, err := m.PrepareConnect()
	if err != nil {
		t.Fatalf("PrepareConnect: %v", err)
	}
	if err := m.Disconnect(); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	if deactivates.Load() != 1 {
		t.Fatalf("deactivates = %d; want the prepared bearer deactivated", deactivates.Load())
	}
	if err := commit(); !errors.Is(err, ErrStagedConnectSuperseded) {
		t.Fatalf("commit after Disconnect = %v; want superseded", err)
	}
	if err := abort(); err != nil || deactivates.Load() != 1 {
		t.Fatalf("abort = %v deactivates=%d; want nothing more", err, deactivates.Load())
	}
	if m.IsConnected() || fnc.v4addr != "" {
		t.Fatalf("connected=%v netcfg=%+v; want nothing on the host", m.IsConnected(), fnc)
	}
}

// The network deactivating a prepared bearer ends it: no reconnect, and the
// commit fails instead of configuring a dead bearer.
func TestDeactivationSupersedesPreparedConnect(t *testing.T) {
	m, fnc, _ := stagedTestManager(t)
	commit, _, err := m.PrepareConnect()
	if err != nil {
		t.Fatalf("PrepareConnect: %v", err)
	}
	m.handleConnectIndication(mbim.ConnectState{ActivationState: mbim.ActivationStateDeactivated})
	if m.reconnectGate.Load() {
		t.Fatal("a prepared bearer's deactivation started a reconnect")
	}
	if err := commit(); !errors.Is(err, ErrStagedConnectSuperseded) {
		t.Fatalf("commit after deactivation = %v; want superseded", err)
	}
	if m.IsConnected() || fnc.v4addr != "" {
		t.Fatalf("connected=%v netcfg=%+v; want nothing on the host", m.IsConnected(), fnc)
	}
}

// failingNetcfg fails to put the IPv4 address on the host.
type failingNetcfg struct{ *fakeNetcfg }

func (f failingNetcfg) SetIPv4(string, string, int) error { return errors.New("netlink refused") }

// hideck#132 round 2: commit runs inside the policy locks. It does not wait for
// a data operation in progress, and a host failure leaves the deactivation to
// abort, run after those locks are released.
func TestPreparedCommitWaitsForNothing(t *testing.T) {
	m, _, deactivates := stagedTestManager(t)
	commit, abort, err := m.PrepareConnect()
	if err != nil {
		t.Fatalf("PrepareConnect: %v", err)
	}
	m.dataMu.Lock() // another data operation running
	err = commit()
	m.dataMu.Unlock()
	if !errors.Is(err, ErrStagedConnectBusy) || m.IsConnected() {
		t.Fatalf("commit during a data operation: err=%v connected=%v; want busy, not connected", err, m.IsConnected())
	}
	if err := abort(); err != nil || deactivates.Load() != 1 {
		t.Fatalf("abort: err=%v deactivates=%d; want the bearer deactivated", err, deactivates.Load())
	}

	m.netcfg = failingNetcfg{&fakeNetcfg{}}
	commit, abort, err = m.PrepareConnect()
	if err != nil {
		t.Fatalf("PrepareConnect: %v", err)
	}
	if err := commit(); err == nil || m.IsConnected() || desired(m) {
		t.Fatalf("commit with host failure: err=%v connected=%v desired=%v; want failed, nothing set", err, m.IsConnected(), desired(m))
	}
	if n := deactivates.Load(); n != 1 {
		t.Fatalf("deactivates after the failed commit = %d; want none sent by commit", n-1)
	}
	if err := abort(); err != nil || deactivates.Load() != 2 {
		t.Fatalf("abort after the failed commit: err=%v deactivates=%d; want the bearer deactivated", err, deactivates.Load())
	}
}

// hideck#132 round 3: a deactivation while the activated bearer's IP
// configuration is read already ends the prepared connect.
func TestDeactivationDuringIPQuerySupersedesPreparedConnect(t *testing.T) {
	var m *Manager
	tr := mbim.NewFakeTransport(func(written []byte) ([]byte, bool) {
		if h, err := mbim.DecodeHeaderForTest(written); err == nil && h.Type == mbim.MessageTypeCommand && len(written) >= 40 {
			var svc mbim.UUID
			copy(svc[:], written[20:36])
			if svc.Equal(mbim.UUIDBasicConnect) && mbim.ReadU32ForTest(written[36:]) == mbim.CIDBasicConnectIPConfiguration {
				m.handleConnectIndication(mbim.ConnectState{ActivationState: mbim.ActivationStateDeactivated})
			}
		}
		return mbim.TestAnswerConnectAndIPv4Config(written)
	})
	m = New("/dev/cdc-wdm0", "auto")
	fnc := &fakeNetcfg{}
	m.netcfg = fnc
	m.SetDataConfig(DataConfig{APN: "internet", Interface: "wwan0", IPVersion: "v4"})
	if err := m.openWithTransport(context.Background(), tr); err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })

	commit, abort, err := m.PrepareConnect()
	if err != nil {
		t.Fatalf("PrepareConnect: %v", err)
	}
	if err := commit(); !errors.Is(err, ErrStagedConnectSuperseded) {
		t.Fatalf("commit after a deactivation during the IP query = %v; want superseded", err)
	}
	if m.IsConnected() || fnc.v4addr != "" {
		t.Fatalf("connected=%v netcfg=%+v; want nothing on the host", m.IsConnected(), fnc)
	}
	_ = abort()
}
