package api

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/yibaiba/hideck/internal/automation"
	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/device"
)

type automaticSMSBackend struct {
	backend.DeviceBackend
	iccid string
	sends int
	err   error
}

func (*automaticSMSBackend) Mode() string                               { return backend.BackendQMI }
func (b *automaticSMSBackend) GetICCID(context.Context) (string, error) { return b.iccid, nil }
func (*automaticSMSBackend) GetIMSI(context.Context) (string, error)    { return "460030000000001", nil }
func (b *automaticSMSBackend) SendSMS(context.Context, string, string) error {
	b.sends++
	return b.err
}

type automaticSMSFixture struct {
	executor *automaticTaskExecutor
	worker   *device.Worker
	backend  *automaticSMSBackend
	policy   db.CardPolicy
	cfg      config.DeviceConfig
	task     automation.Task
}

func newAutomaticSMSFixture(t *testing.T, mode string) automaticSMSFixture {
	t.Helper()
	openTestDB(t)
	policy := db.DefaultCardPolicy("8986030000000000001")
	policy.PhoneMode, policy.VoWiFiEnabled, policy.AirplaneEnabled = mode, true, false
	policy.NetworkEnabled, policy.Source = true, "user"
	if err := db.UpsertCardPolicy(policy); err != nil {
		t.Fatal(err)
	}
	policy, err := db.GetCardPolicy(policy.ICCID)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DeviceConfig{ID: "modem", PhoneMode: mode, VoWiFiEnabled: true, NetworkEnabled: true}
	pool := device.NewPool(&config.Config{})
	b := &automaticSMSBackend{iccid: policy.ICCID}
	w := &device.Worker{ID: cfg.ID, Config: cfg, Backend: b, Pool: pool}
	setNestedPrivateField(t, w, []string{"state", "Identity", "ICCID"}, policy.ICCID)
	setNestedPrivateField(t, w, []string{"state", "Identity", "IMSI"}, "460030000000001")
	pool.AttachWorkerForTest(w)
	return automaticSMSFixture{
		executor: &automaticTaskExecutor{server: &Server{pool: pool}}, worker: w, backend: b, policy: policy, cfg: cfg,
		task: automation.Task{DeviceID: w.ID, ProfileICCID: policy.ICCID, TaskType: automation.TaskTypeSMS,
			Environment: automation.EnvironmentCellular, Payload: automation.Payload{Phone: "10001", Message: "102"}},
	}
}

func (f automaticSMSFixture) assertPolicyUnchanged(t *testing.T) {
	t.Helper()
	after, err := db.GetCardPolicy(f.policy.ICCID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.policy, after) || !reflect.DeepEqual(f.worker.Config, f.cfg) {
		t.Fatal("cellular SMS changed or restored the native phone/network policy")
	}
}

func TestAutomaticCellularSMSPreservesNativePhoneEnvironment(t *testing.T) {
	for _, mode := range []string{"volte", "modem_voice"} {
		t.Run(mode, func(t *testing.T) {
			f := newAutomaticSMSFixture(t, mode)
			var steps []string
			output, err := f.executor.Execute(context.Background(), f.task, func(step string) error {
				steps = append(steps, step)
				if strings.Contains(step, "准备") {
					return errors.New("unexpected environment projection")
				}
				return nil
			})
			if err != nil || f.backend.sends != 1 || !strings.Contains(output, "短信") {
				t.Fatalf("SMS did not use existing runtime: sends=%d output=%q err=%v steps=%v", f.backend.sends, output, err, steps)
			}
			f.assertPolicyUnchanged(t)
		})
	}
}

func TestAutomaticCellularSMSKeepsRealSendFailure(t *testing.T) {
	f := newAutomaticSMSFixture(t, "volte")
	f.backend.err = errors.New("modem rejected SMS submission")
	_, err := f.executor.Execute(context.Background(), f.task, nil)
	if !errors.Is(err, f.backend.err) || f.backend.sends != 1 || automation.IsRetryable(err) {
		t.Fatalf("send error was hidden or retried: sends=%d err=%v", f.backend.sends, err)
	}
	f.assertPolicyUnchanged(t)
}

func TestCanceledAutomaticCellularSMSStartsNothing(t *testing.T) {
	f := newAutomaticSMSFixture(t, "volte")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := f.executor.Execute(ctx, f.task, nil)
	if !errors.Is(err, context.Canceled) || f.backend.sends != 0 {
		t.Fatalf("canceled SMS sent: %v", err)
	}
	f.assertPolicyUnchanged(t)
}
