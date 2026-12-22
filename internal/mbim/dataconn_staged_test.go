package mbimcore

import (
	"context"
	"errors"
	"strings"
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

// A prepare whose IP query fails after the bearer is activated deactivates
// that bearer itself: the caller gets no abort to end it. The error says
// whether the deactivation worked, and a failed one is returned with the
// original failure. A later prepare is not touched by it.
func TestFailedPrepareDeactivatesItsBearer(t *testing.T) {
	noAddress := func(tx uint32, svc mbim.UUID, cid uint32) []byte {
		// A valid fixed-size response with no assigned IP address.
		return mbim.BuildCommandDoneForTest(tx, svc, cid, make([]byte, 60))
	}
	cases := []struct {
		name           string
		answer         func(tx uint32, svc mbim.UUID, cid uint32) []byte
		failDeactivate bool
		wantErr        []string
	}{
		{"no address", noAddress, false, []string{"no IP assigned", "prepared bearer deactivated"}},
		// MBIM_STATUS_FAILURE (2).
		{"query error", func(tx uint32, svc mbim.UUID, cid uint32) []byte {
			return mbim.BuildCommandDoneStatusForTest(tx, svc, cid, 2, nil)
		}, false, []string{"IP_CONFIGURATION", "prepared bearer deactivated"}},
		{"deactivate fails", noAddress, true, []string{"no IP assigned", "deactivate failed prepare"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var failQuery atomic.Bool
			var activates, deactivates atomic.Int32
			tr := mbim.NewFakeTransport(func(written []byte) ([]byte, bool) {
				if h, err := mbim.DecodeHeaderForTest(written); err == nil && h.Type == mbim.MessageTypeCommand && len(written) >= 56 {
					var svc mbim.UUID
					copy(svc[:], written[20:36])
					cid := mbim.ReadU32ForTest(written[36:])
					if svc.Equal(mbim.UUIDBasicConnect) && cid == mbim.CIDBasicConnectConnect &&
						mbim.ReadU32ForTest(written[40:]) == uint32(mbim.CommandTypeSet) {
						if mbim.ReadU32ForTest(written[52:]) == mbim.ActivationCommandDeactivate {
							deactivates.Add(1)
							if tc.failDeactivate && failQuery.Load() {
								return mbim.BuildCommandDoneStatusForTest(h.TransactionID, svc, cid, 2, nil), true
							}
						} else {
							activates.Add(1)
						}
					}
					if svc.Equal(mbim.UUIDBasicConnect) && cid == mbim.CIDBasicConnectIPConfiguration && failQuery.Load() {
						return tc.answer(h.TransactionID, svc, cid), true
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

			failQuery.Store(true)
			commit, abort, err := m.PrepareConnect()
			for _, want := range tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("PrepareConnect err=%v; want it to report %q", err, want)
				}
			}
			m.mu.Lock()
			staged := m.staged
			m.mu.Unlock()
			if activates.Load() != 1 || deactivates.Load() != 1 || commit != nil || abort != nil || staged != nil {
				t.Fatalf("activates=%d deactivates=%d commit_nil=%v abort_nil=%v staged=%v; want the one activated bearer deactivated",
					activates.Load(), deactivates.Load(), commit == nil, abort == nil, staged)
			}
			if m.IsConnected() || desired(m) || fnc.up || fnc.v4addr != "" {
				t.Fatalf("connected=%v desired=%v netcfg=%+v; want nothing on the host", m.IsConnected(), desired(m), fnc)
			}

			failQuery.Store(false)
			commit, _, err = m.PrepareConnect()
			if err != nil {
				t.Fatalf("second PrepareConnect: %v", err)
			}
			if err := commit(); err != nil {
				t.Fatalf("commit: %v", err)
			}
			if !m.IsConnected() || deactivates.Load() != 1 {
				t.Fatalf("connected=%v deactivates=%d; want the later connect up and not deactivated", m.IsConnected(), deactivates.Load())
			}
		})
	}
}

// A prepare finding the manager connected, by a Connect or a reconnect that
// came up meanwhile, leaves that connection alone.
func TestPrepareConnectRefusesWhileConnected(t *testing.T) {
	m, _, deactivates := stagedTestManager(t)
	if err := m.Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	commit, abort, err := m.PrepareConnect()
	if !errors.Is(err, ErrPrepareConnected) || commit != nil || abort != nil {
		t.Fatalf("PrepareConnect err=%v commit_nil=%v abort_nil=%v; want ErrPrepareConnected", err, commit == nil, abort == nil)
	}
	if !m.IsConnected() || deactivates.Load() != 0 {
		t.Fatalf("connected=%v deactivates=%d; want the connection left up", m.IsConnected(), deactivates.Load())
	}
}
