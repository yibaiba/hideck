package device

import (
	"testing"

	"github.com/iniwex5/vowifi-go/runtimehost"
	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/config"
)

type policyChangeController struct {
	*fakeController
	onConnected func()
}

func TestOnDemandCallCleanupKeepsNewAlwaysPolicy(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	net := &fakeController{connected: true}
	w := &Worker{ID: "dev", netOverride: net,
		Config: config.DeviceConfig{ID: "dev", PhoneMode: "cellular", DataStrategy: "always"}}
	p.AttachWorkerForTest(w)
	inst := &runtimehost.Instance{}
	p.voWiFiHost().RuntimeStore().SetInstance(w.ID, inst)
	p.cleanupOnDemandCellularCall(w, p.outboundOwnerCheck(w))
	if !net.connected || p.voWiFiHost().Instance(w.ID) != inst {
		t.Fatal("old on-demand call cleanup stopped the new always service")
	}
}

func (c *policyChangeController) IsConnected() bool {
	if c.onConnected != nil {
		c.onConnected()
	}
	return c.fakeController.IsConnected()
}

func TestPolicyUpdateAlwaysKeepsDataDuringOldTeardown(t *testing.T) {
	p := NewPool(&config.Config{})
	defer p.cancel()
	net := &policyChangeController{fakeController: &fakeController{connected: true}}
	w := &Worker{ID: "dev-1", Pool: p, netOverride: net,
		Config: config.DeviceConfig{ID: "dev-1", PhoneMode: "cellular", DataStrategy: "on_demand"}}
	w.state.Identity.ICCID = "8963000000000000001"
	w.state.Identity.IMSI = "515660000000001"
	w.Backend = radioRestoreBackend{
		workerStatusBackendStub: &workerStatusBackendStub{mode: backend.BackendQMI, opMode: backend.ModeRFOff},
	}
	p.workers[w.ID] = w
	// Inject a later request after the teardown re-reads the strategy but
	// before it disconnects. This is ordered and does not rely on sleeps.
	net.onConnected = func() { p.SetWorkerPhoneTarget(w.ID, "cellular", "always") }
	if err := p.RestoreRadioAfterVoWiFi(w.ID); err != nil {
		t.Fatal(err)
	}
	if cfg := p.workerConfig(w); cfg.DataStrategy != "always" {
		t.Fatalf("later policy was not saved: %s", cfg.DataStrategy)
	}
	if !net.connected {
		t.Fatal("old teardown disconnected data after the new always policy was installed")
	}
}
