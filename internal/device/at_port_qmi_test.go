package device

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/modem"
)

func TestLiveATPortProbesUnownedQMIManagerPort(t *testing.T) {
	cfg := config.DeviceConfig{ID: "qmi-device", DeviceBackend: "qmi", ATPort: "/dev/hideck-review-at"}
	manager, err := modem.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if manager.OwnsATRuntime() {
		t.Fatal("pure QMI should not own an AT runtime")
	}
	var calls []string
	stubLiveATPortProbe(t, map[string]bool{cfg.ATPort: true}, &calls)
	worker := &Worker{ID: cfg.ID, Config: cfg, Modem: manager}
	if got := worker.liveATPort(); got != cfg.ATPort {
		t.Fatalf("unowned configured AT port was skipped: port=%q probes=%v", got, calls)
	}
}

func TestModemResetValidatesLivePortAndResult(t *testing.T) {
	const bound = "123456789012345"
	for _, tc := range []struct {
		name, imei, response      string
		sendErr                   error
		sent, confirmed, cooldown bool
	}{
		{"confirmed", bound, "OK", nil, true, true, true},
		{"reassigned", "999999999999999", "OK", nil, false, false, false},
		{"rejected", bound, "ERROR", nil, true, false, false},
		{"timeout", bound, "", errors.New("timeout"), true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, w := atTestPool(t)
			w.Config.ModemIMEI = bound
			w.rememberLiveATPort(w.Config.ATPort)
			var sent bool
			session := &controlledATSession{execute: func(cmd string, _ time.Duration) (string, error) {
				switch cmd {
				case "AT+CGSN":
					return tc.imei + "\r\nOK\r\n", nil
				case wedgeResetCommand:
					sent = true
					return tc.response, tc.sendErr
				default:
					t.Fatalf("unexpected AT command %q", cmd)
					return "", nil
				}
			}}
			p.openATSession = func(string) (atSerialSession, error) { return session, nil }
			got := p.sendModemResetViaAT(w, "test", nil)
			if got != tc.confirmed || sent != tc.sent || !session.closed.Load() {
				t.Fatalf("sent=%t confirmed=%t closed=%t", sent, got, session.closed.Load())
			}
			if p.qmiWedgeRebootOnCooldown(w) != tc.cooldown {
				t.Fatalf("expected cooldown=%t", tc.cooldown)
			}
		})
	}
}

func TestModemResetOpenFailureIsNotAReboot(t *testing.T) {
	p, w := atTestPool(t)
	w.Config.USBPath = "1-1"
	w.rememberLiveATPort(w.Config.ATPort)
	p.openATSession = func(string) (atSerialSession, error) { return nil, errors.New("no such device") }
	if p.sendModemResetViaAT(w, "test", nil) || p.qmiWedgeRebootOnCooldown(w) || p.modemPostResetWithin(w.Config.USBPath, time.Minute) {
		t.Fatal("open failure recorded as a reset")
	}
}

func TestBootGateReplacedWorkerCannotProbeOrReportReady(t *testing.T) {
	p, w := atTestPool(t)
	w.rememberLiveATPort(w.Config.ATPort)
	p.workers[w.ID] = &Worker{ID: w.ID}
	p.openATSession = func(string) (atSerialSession, error) { t.Fatal("opened port of replaced worker"); return nil, nil }
	if probe := p.probeQMIModuleBoot(context.Background(), w); probe.Ready {
		t.Fatalf("replaced worker reported ready: %+v", probe)
	}
}
