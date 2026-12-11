package api

import (
	"testing"

	"github.com/yibaiba/hideck/internal/cardpolicy"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/device"
)

type automaticNativePolicyResolver struct{ policy cardpolicy.Policy }

func (r automaticNativePolicyResolver) Resolve(string) (cardpolicy.Policy, error) {
	return r.policy, nil
}

func TestAutomaticTaskRestoresNativeAirplaneWithoutSoftwareIMS(t *testing.T) {
	openTestDB(t)
	policy := db.DefaultCardPolicy("8986030000000000001")
	policy.PhoneMode, policy.VoWiFiEnabled = "volte", true
	if err := db.UpsertCardPolicy(policy); err != nil {
		t.Fatal(err)
	}
	pool := device.NewPool(&config.Config{})
	w := &device.Worker{ID: "modem", Pool: pool,
		// Online, as the task left it: only the restore puts flight mode back.
		Config:  config.DeviceConfig{ID: "modem", PhoneMode: "volte", VoWiFiEnabled: true, AirplaneEnabled: false},
		Backend: &ussdDeviceBackendStub{mode: "qmi"},
	}
	setNestedPrivateField(t, w, []string{"state", "Identity", "ICCID"}, policy.ICCID)
	setNestedPrivateField(t, w, []string{"state", "Identity", "IMSI"}, "460030000000001")
	pool.AttachWorkerForTest(w)
	pool.SetPolicyResolver(automaticNativePolicyResolver{policy: cardpolicy.Policy{
		ICCID: policy.ICCID, PhoneMode: "volte", VoWiFiEnabled: true, AirplaneEnabled: true,
	}})
	e := &automaticTaskExecutor{server: &Server{pool: pool}}
	if err := e.restoreEnvironment(automaticTaskRestore{
		DeviceID: w.ID, ICCID: policy.ICCID, Snapshot: policy, Owner: captureAutomaticTaskDeviceOwner(pool, w),
	}); err != nil {
		t.Fatal(err)
	}
	if !w.Config.AirplaneEnabled || !w.Config.VoWiFiEnabled || pool.IsVoWiFiActive(w.ID) {
		t.Fatal("native flight policy was not restored without software IMS")
	}
}
