package device

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/cardpolicy"
	"github.com/yibaiba/hideck/pkg/logger"
)

const ownedATICCID = "8986001111111111111"

// ownedATFallbackPool is a QMI device whose airplane policy, revision 1, cannot
// turn the radio off over QMI (hideck#94), with an AT port that reads back
// CFUN 4. qmiTried is closed when QMI was tried, inside the policy effect;
// onCommand runs as each AT command is sent.
func ownedATFallbackPool(t *testing.T, onCommand func(string)) (p *Pool, w *Worker, store *revisionResolver, qmiTried <-chan struct{}, commands func() []string) {
	t.Helper()
	p, w = atTestPool(t)
	store = &revisionResolver{pol: cardpolicy.Policy{ICCID: ownedATICCID, AirplaneEnabled: true, Revision: 1}}
	p.SetPolicyResolver(store)
	w.state.Identity.ICCID = ownedATICCID
	w.Config.AirplaneEnabled = true
	tried := make(chan struct{})
	var once sync.Once
	w.Backend = hookedModeBackend{
		workerStatusBackendStub: &workerStatusBackendStub{mode: backend.BackendQMI, opMode: backend.ModeOnline, setOpModeErr: errors.New("QMI 服务未就绪: DMS")},
		onSetMode:               func(backend.OperatingMode) { once.Do(func() { close(tried) }) },
	}
	var mu sync.Mutex
	var sent []string
	p.openATSession = func(string) (atSerialSession, error) {
		return &controlledATSession{execute: func(cmd string, _ time.Duration) (string, error) {
			if onCommand != nil {
				onCommand(cmd)
			}
			mu.Lock()
			sent = append(sent, cmd)
			mu.Unlock()
			if cmd == "AT+CFUN?" {
				return "+CFUN: 4\r\nOK", nil
			}
			return "OK", nil
		}}, nil
	}
	return p, w, store, tried, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), sent...)
	}
}

// startOwnedAirplane runs the airplane decision made on revision 1 as a policy
// round does, holding the transition lock.
func startOwnedAirplane(p *Pool, w *Worker) <-chan error {
	done := make(chan error, 1)
	go func() {
		transition := p.policyTransitionFor(w.ID)
		transition.Lock()
		defer transition.Unlock()
		done <- p.enterAirplaneModeOwned(capturePolicyOwner(w, transition), transition, 1, "test")
	}()
	return done
}

// waitPolicyLocksFree waits until the effects and card commit locks are both
// free, well before radioOffATGateWait ends a port wait held under them.
func waitPolicyLocksFree(t *testing.T, p *Pool, w *Worker) {
	t.Helper()
	effects := &p.policyTransitionFor(w.ID).effects
	commit := p.cardPolicyCommitFor(ownedATICCID)
	for deadline := time.Now().Add(radioOffATGateWait / 2); ; {
		if effects.TryLock() {
			free := commit.TryLock()
			if free {
				commit.Unlock()
			}
			effects.Unlock()
			if free {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the policy locks stayed held while the AT fallback waited for the AT port")
		}
		time.Sleep(time.Millisecond)
	}
}

func atGateHeld(p *Pool, deviceID string) bool {
	p.atPortMu.Lock()
	defer p.atPortMu.Unlock()
	return len(p.atPortLocks[deviceID]) == 1
}

func waitOwnedAirplane(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(2 * radioOffATGateWait):
		t.Fatal("the airplane decision did not finish")
		return nil
	}
}

// The AT fallback of a policy decision waits for the AT port with the effects
// and card commit locks free, so a save of the card is not held up by it.
// AT+CFUN=4 runs under both locks; the read-back runs after them.
func TestOwnedATFallbackWaitsForPortOutsidePolicyLocks(t *testing.T) {
	var p *Pool
	var w *Worker
	var mu sync.Mutex
	held := map[string]string{}
	p, w, _, qmiTried, commands := ownedATFallbackPool(t, func(cmd string) {
		effects := &p.policyTransitionFor(w.ID).effects
		effectsHeld := !effects.TryLock()
		if !effectsHeld {
			effects.Unlock()
		}
		mu.Lock()
		held[cmd] = fmt.Sprintf("effects=%v commit=%v", effectsHeld, p.CardPolicyCommitHeldForTest(ownedATICCID))
		mu.Unlock()
	})
	releaseAT, err := p.acquireDeviceAT(context.Background(), w.ID)
	if err != nil {
		t.Fatal(err)
	}

	done := startOwnedAirplane(p, w)
	<-qmiTried
	waitPolicyLocksFree(t, p, w)
	if sent := commands(); len(sent) != 0 {
		t.Fatalf("AT commands = %v while the port was busy", sent)
	}
	releaseAT()

	if err := waitOwnedAirplane(t, done); err != nil {
		t.Fatalf("err = %v", err)
	}
	if got, want := commands(), []string{"AT+CFUN=4", "AT+CFUN?"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("AT commands = %v; want %v", got, want)
	}
	mu.Lock()
	defer mu.Unlock()
	if held["AT+CFUN=4"] != "effects=true commit=true" || held["AT+CFUN?"] != "effects=false commit=false" {
		t.Fatalf("locks held: %v; want both for AT+CFUN=4 only", held)
	}
}

// After the AT port wait the decision is checked again: a save of the card, a
// replaced Worker, or a config that no longer turns the radio off means no
// AT+CFUN=4, and a refusal is returned to the policy round.
func TestOwnedATFallbackRechecksDecisionAfterPortWait(t *testing.T) {
	for _, tc := range []struct {
		name           string
		change         func(p *Pool, w *Worker, store *revisionResolver)
		wantErr        error
		wantSuppressed bool
	}{
		{"saved", func(_ *Pool, _ *Worker, store *revisionResolver) {
			store.save(cardpolicy.Policy{ICCID: ownedATICCID})
		}, errPolicyRevisionChanged, true}, // the config is projected by the next round
		{"replaced", func(p *Pool, w *Worker, _ *revisionResolver) {
			p.mu.Lock()
			p.workers[w.ID] = &Worker{ID: w.ID, Config: w.Config, Backend: w.Backend}
			p.mu.Unlock()
		}, errPolicyOwnerChanged, true},
		{"config", func(p *Pool, w *Worker, _ *revisionResolver) {
			p.SetWorkerAirplanePolicy(w.ID, false)
		}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, w, store, qmiTried, commands := ownedATFallbackPool(t, nil)
			releaseAT, err := p.acquireDeviceAT(context.Background(), w.ID)
			if err != nil {
				t.Fatal(err)
			}

			done := startOwnedAirplane(p, w)
			<-qmiTried
			waitPolicyLocksFree(t, p, w)
			tc.change(p, w, store)
			releaseAT()

			if err := waitOwnedAirplane(t, done); !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && err != nil) {
				t.Fatalf("err = %v; want %v", err, tc.wantErr)
			}
			if sent := commands(); len(sent) != 0 {
				t.Fatalf("AT commands = %v; want none for a decision no longer current", sent)
			}
			if got := w.cellularRadioIsSuppressed(); got != tc.wantSuppressed {
				t.Fatalf("suppressed = %v; want %v, from the current config", got, tc.wantSuppressed)
			}
		})
	}
}

// The owned fallback holds the AT port and then waits for the effects lock;
// enforceLebaraUKRadioOff's fallback holds the effects lock and then waits for
// the AT port. That wait is bounded by radioOffATGateWait, so both finish and
// the owned fallback sends AT+CFUN=4.
func TestOwnedATFallbackAndEffectsLockFallbackDoNotDeadlock(t *testing.T) {
	p, w, _, qmiTried, commands := ownedATFallbackPool(t, nil)
	releaseAT, err := p.acquireDeviceAT(context.Background(), w.ID)
	if err != nil {
		t.Fatal(err)
	}
	done := startOwnedAirplane(p, w)
	<-qmiTried
	waitPolicyLocksFree(t, p, w)

	// The effects lock is held, as enforceLebaraUKRadioOff holds it, before the
	// owned fallback gets the AT port and waits for that lock.
	effects := &p.policyTransitionFor(w.ID).effects
	effects.Lock()
	releaseAT()
	for deadline := time.Now().Add(radioOffATGateWait / 2); !atGateHeld(p, w.ID); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			effects.Unlock()
			t.Fatal("the owned fallback did not take the AT port")
		}
	}
	started := time.Now()
	p.radioOffOverAT(w, "lebara", errors.New("QMI 服务未就绪: DMS"))
	waited := time.Since(started)
	effects.Unlock()

	if waited > radioOffATGateWait+2*time.Second {
		t.Fatalf("the effects-lock fallback returned after %s; want it within its AT port wait of %s", waited, radioOffATGateWait)
	}
	if err := waitOwnedAirplane(t, done); err != nil {
		t.Fatalf("err = %v", err)
	}
	if got, want := commands(), []string{"AT+CFUN=4", "AT+CFUN?"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("AT commands = %v; want %v from the owned fallback", got, want)
	}
}

// A failed AT+CFUN=4 in the owned fallback is logged with its error, and
// nothing is read back.
func TestOwnedATFallbackLogsSetFailure(t *testing.T) {
	logger.Setup(logger.LogConfig{Debug: true, Filename: filepath.Join(t.TempDir(), "app.log")})
	logs := logger.GlobalBroadcaster.Subscribe()
	defer logger.GlobalBroadcaster.Unsubscribe(logs)
	p, w, _, _, _ := ownedATFallbackPool(t, nil)
	var sent []string // written by the decision's goroutine, read after it ends
	p.openATSession = func(string) (atSerialSession, error) {
		return &controlledATSession{execute: func(cmd string, _ time.Duration) (string, error) {
			sent = append(sent, cmd)
			return "+CME ERROR: 3\r\n", errors.New("timeout")
		}}, nil
	}

	if err := waitOwnedAirplane(t, startOwnedAirplane(p, w)); err != nil {
		t.Fatalf("err = %v", err)
	}
	if want := []string{"AT+CFUN=4"}; !reflect.DeepEqual(sent, want) {
		t.Fatalf("AT commands = %v; want %v", sent, want)
	}
	entry := waitLogEntry(t, logs, func(entry logger.LogEntry) bool {
		return strings.Contains(entry.Message, "AT+CFUN=4 也失败")
	})
	if fields := readLogFields(t, entry); fields["at_err"] == nil || fields["set_response"] != "+CME ERROR: 3" || fields["qmi_err"] == nil {
		t.Fatalf("log fields = %v", fields)
	}
}
