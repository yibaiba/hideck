package device

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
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

// hideck#132 review: enforceLebaraUKRadioOff's AT fallback takes the AT port
// before the effects lock, as the owned fallback does. The owned fallback holds
// the port and waits for the effects lock while the Lebara protection tries QMI
// under it, and the SIM identity moves on meanwhile: the owned decision ends as
// stale without AT+CFUN=4, and the protection then sends it under the effects
// lock without waiting out radioOffATGateWait; the modem ends at CFUN 4.
func TestLebaraRadioOffAfterStaleOwnedATFallback(t *testing.T) {
	p, w, _, qmiTried, _ := ownedATFallbackPool(t, nil)
	var mu sync.Mutex
	var sent []string
	cfun, effectsHeldForSet, effectsHeldForQuery := 1, false, true
	effectsHeld := func() bool {
		effects := &p.policyTransitionFor(w.ID).effects
		if !effects.TryLock() {
			return true
		}
		effects.Unlock()
		return false
	}
	p.openATSession = func(string) (atSerialSession, error) {
		return &controlledATSession{execute: func(cmd string, _ time.Duration) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			sent = append(sent, cmd)
			switch cmd {
			case "AT+CFUN=4":
				effectsHeldForSet = effectsHeld()
				cfun = 4
			case "AT+CFUN?":
				effectsHeldForQuery = effectsHeld()
				return fmt.Sprintf("+CFUN: %d\r\nOK", cfun), nil
			}
			return "OK", nil
		}}, nil
	}
	be := w.Backend.(hookedModeBackend)
	previousHook := be.onSetMode
	insideLebara, resumeLebara := make(chan struct{}), make(chan struct{})
	var resumeOnce sync.Once
	resume := func() { resumeOnce.Do(func() { close(resumeLebara) }) }
	defer resume()
	var calls atomic.Int32
	be.onSetMode = func(mode backend.OperatingMode) {
		previousHook(mode)
		if calls.Add(1) == 2 { // the Lebara protection's QMI attempt, under the effects lock
			close(insideLebara)
			<-resumeLebara
		}
	}
	w.Backend = be
	releaseAT, err := p.acquireDeviceAT(context.Background(), w.ID)
	if err != nil {
		t.Fatal(err)
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(releaseAT) }
	defer release()
	ownedDone := startOwnedAirplane(p, w)
	<-qmiTried
	waitPolicyLocksFree(t, p, w)
	lebaraDone := make(chan struct{})
	go func() {
		p.enforceLebaraUKRadioOff(w, "test")
		close(lebaraDone)
	}()
	select {
	case <-insideLebara:
	case <-time.After(time.Second):
		t.Fatal("the Lebara protection did not reach its QMI attempt")
	}
	release()
	for deadline := time.Now().Add(time.Second); !atGateHeld(p, w.ID); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the owned fallback did not take the AT port")
		}
	}
	w.cacheMu.Lock()
	w.state.Identity.Generation++
	w.state.Identity.IMSI = "234870000000001"
	w.cacheMu.Unlock()
	resumed := time.Now()
	resume()

	select {
	case <-lebaraDone:
	case <-time.After(2 * radioOffATGateWait):
		t.Fatal("the Lebara radio-off did not finish")
	}
	if waited := time.Since(resumed); waited >= radioOffATGateWait/2 {
		t.Fatalf("the Lebara radio-off took %s; want it not to wait out the AT port wait of %s", waited, radioOffATGateWait)
	}
	if err := waitOwnedAirplane(t, ownedDone); !errors.Is(err, errPolicyOwnerChanged) {
		t.Fatalf("owned err = %v; want the stale decision refused", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"AT+CFUN=4", "AT+CFUN?"}; !reflect.DeepEqual(sent, want) || cfun != 4 || !effectsHeldForSet || effectsHeldForQuery {
		t.Fatalf("AT commands = %v cfun = %d effects held for AT+CFUN=4 = %v, for AT+CFUN? = %v; want %v from the Lebara protection, the set under the effects lock and the read-back after it, ending at CFUN 4",
			sent, cfun, effectsHeldForSet, effectsHeldForQuery, want)
	}
}

// After the AT port wait the Lebara protection checks again that the same
// Worker, not stopping, holds the same SIM with a config that turns the radio
// off; otherwise it sends no AT+CFUN=4, and the log says which.
func TestLebaraRadioOffRechecksAfterPortWait(t *testing.T) {
	for _, tc := range []struct {
		name    string
		change  func(p *Pool, w *Worker)
		wantLog string
	}{
		{"replaced", func(p *Pool, w *Worker) {
			p.mu.Lock()
			p.workers[w.ID] = &Worker{ID: w.ID, Config: w.Config, Backend: w.Backend}
			p.mu.Unlock()
		}, "设备已被替换"},
		{"stopping", func(_ *Pool, w *Worker) {
			close(w.stop)
		}, "设备正在停止"},
		{"sim changed", func(_ *Pool, w *Worker) {
			w.cacheMu.Lock()
			w.state.Identity.ICCID = "8986002222222222222"
			w.cacheMu.Unlock()
		}, "SIM 已更换"},
		{"config", func(p *Pool, w *Worker) {
			p.SetWorkerAirplanePolicy(w.ID, false)
		}, "当前配置不再要求关射频"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logger.Setup(logger.LogConfig{Debug: true, Filename: filepath.Join(t.TempDir(), "app.log")})
			logs := logger.GlobalBroadcaster.Subscribe()
			defer logger.GlobalBroadcaster.Unsubscribe(logs)
			p, w, _, qmiTried, commands := ownedATFallbackPool(t, nil)
			w.stop = make(chan struct{})
			releaseAT, err := p.acquireDeviceAT(context.Background(), w.ID)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() {
				p.enforceLebaraUKRadioOff(w, "test")
				close(done)
			}()
			<-qmiTried
			waitPolicyLocksFree(t, p, w)
			tc.change(p, w)
			releaseAT()

			select {
			case <-done:
			case <-time.After(2 * radioOffATGateWait):
				t.Fatal("the Lebara radio-off did not finish")
			}
			if sent := commands(); len(sent) != 0 {
				t.Fatalf("AT commands = %v; want none", sent)
			}
			// The reason is the refusal's, not the AT port's error.
			waitLogEntry(t, logs, func(entry logger.LogEntry) bool {
				refusal, _ := readLogFields(t, entry)["refusal"].(string)
				return strings.Contains(entry.Message, tc.wantLog) || strings.Contains(refusal, tc.wantLog)
			})
		})
	}
}

// The AT port is not had within radioOffATGateWait and, meanwhile, the config
// stopped turning the radio off: the Lebara protection logs that no AT+CFUN=4
// is due, not that the AT port could not be had.
func TestLebaraRadioOffPortTimeoutAfterConfigChange(t *testing.T) {
	logger.Setup(logger.LogConfig{Debug: true, Filename: filepath.Join(t.TempDir(), "app.log")})
	logs := logger.GlobalBroadcaster.Subscribe()
	defer logger.GlobalBroadcaster.Unsubscribe(logs)
	p, w, _, qmiTried, commands := ownedATFallbackPool(t, nil)
	releaseAT, err := p.acquireDeviceAT(context.Background(), w.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseAT()
	done := make(chan struct{})
	go func() {
		p.enforceLebaraUKRadioOff(w, "test")
		close(done)
	}()
	<-qmiTried
	waitPolicyLocksFree(t, p, w)
	p.SetWorkerAirplanePolicy(w.ID, false)

	select {
	case <-done:
	case <-time.After(2 * radioOffATGateWait):
		t.Fatal("the Lebara radio-off did not finish")
	}
	if sent := commands(); len(sent) != 0 {
		t.Fatalf("AT commands = %v; want none", sent)
	}
	waitLogEntry(t, logs, func(entry logger.LogEntry) bool {
		return strings.Contains(entry.Message, "当前配置不再要求关射频")
	})
	for deadline := time.After(200 * time.Millisecond); ; {
		select {
		case entry := <-logs:
			if strings.Contains(entry.Message, "拿不到 AT 口") {
				t.Fatalf("logged %q; want only that no AT+CFUN=4 is due", entry.Message)
			}
			continue
		case <-deadline:
		}
		break
	}
}

// A backend panic inside the Lebara protection's QMI attempt does not leave
// the effects lock held (a caller recovers it).
func TestLebaraRadioOffReleasesEffectsLockOnPanic(t *testing.T) {
	p, w, _, _, _ := ownedATFallbackPool(t, nil)
	be := w.Backend.(hookedModeBackend)
	be.onSetMode = func(backend.OperatingMode) { panic("backend panic") }
	w.Backend = be
	recovered := func() (r any) {
		defer func() { r = recover() }()
		p.enforceLebaraUKRadioOff(w, "test")
		return nil
	}()
	if recovered == nil {
		t.Fatal("the backend did not panic")
	}
	effects := &p.policyTransitionFor(w.ID).effects
	if !effects.TryLock() {
		t.Fatal("the effects lock is still held after the panic")
	}
	effects.Unlock()
}

// A failed AT+CFUN=4 of the Lebara protection is logged with the modem's
// answer and the error, and nothing is read back.
func TestLebaraRadioOffLogsATSetFailure(t *testing.T) {
	logger.Setup(logger.LogConfig{Debug: true, Filename: filepath.Join(t.TempDir(), "app.log")})
	logs := logger.GlobalBroadcaster.Subscribe()
	defer logger.GlobalBroadcaster.Unsubscribe(logs)
	p, w, _, _, _ := ownedATFallbackPool(t, nil)
	var sent []string // written by enforceLebaraUKRadioOff, on this goroutine
	p.openATSession = func(string) (atSerialSession, error) {
		return &controlledATSession{execute: func(cmd string, _ time.Duration) (string, error) {
			sent = append(sent, cmd)
			return "+CME ERROR: 3\r\n", errors.New("timeout")
		}}, nil
	}

	p.enforceLebaraUKRadioOff(w, "test")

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

// A failed AT+CFUN=4 in the owned fallback is logged with its error and
// returned with it (hideck#132 review round 4), and nothing is read back.
func TestOwnedATFallbackLogsSetFailure(t *testing.T) {
	logger.Setup(logger.LogConfig{Debug: true, Filename: filepath.Join(t.TempDir(), "app.log")})
	logs := logger.GlobalBroadcaster.Subscribe()
	defer logger.GlobalBroadcaster.Unsubscribe(logs)
	p, w, _, _, _ := ownedATFallbackPool(t, nil)
	var sent []string // written by the decision's goroutine, read after it ends
	atErr := errors.New("timeout")
	p.openATSession = func(string) (atSerialSession, error) {
		return &controlledATSession{execute: func(cmd string, _ time.Duration) (string, error) {
			sent = append(sent, cmd)
			return "+CME ERROR: 3\r\n", atErr
		}}, nil
	}

	if err := waitOwnedAirplane(t, startOwnedAirplane(p, w)); !errors.Is(err, atErr) {
		t.Fatalf("err = %v; want the AT+CFUN=4 failure", err)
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

// hideck#132 review round 4: while the current config still turns the radio
// off, the owned fallback returns why the radio is not off with the underlying
// errors, and the round does not take it for a refusal: the backend's own
// failure when AT is not tried (an explicit QMI failure, or a backend other
// than QMI), AT+CFUN=4 failing or not answered with OK, and its read-back
// failing or not reading 4. The modem's response is kept in the error.
func TestOwnedATFallbackReturnsRadioOffFailure(t *testing.T) {
	atErr := errors.New("serial timeout")
	readCFUN := func(query string, queryErr error) func(string) (string, error) {
		return func(cmd string) (string, error) {
			if cmd == "AT+CFUN?" {
				return query, queryErr
			}
			return "OK", nil
		}
	}
	for _, tc := range []struct {
		name     string
		mode     string // "": QMI
		qmiErr   error  // nil: the pool's QMI transport failure
		answer   func(cmd string) (string, error)
		wantSent []string
		wantErr  error // besides the backend failure
		wantText string
	}{
		{"qmi rejected", "", errors.New("DMS SetOperatingMode: QMI_ERR_INVALID_TRANSITION"), readCFUN("+CFUN: 4\r\nOK", nil), nil, nil, "QMI_ERR_INVALID_TRANSITION"},
		{"mbim failed", backend.BackendMBIM, errors.New("MBIM radio state: failure"), readCFUN("+CFUN: 4\r\nOK", nil), nil, nil, "MBIM radio state"},
		{"set error", "", nil, func(string) (string, error) { return "+CME ERROR: 3\r\n", atErr }, []string{"AT+CFUN=4"}, atErr, `AT+CFUN=4 也失败（响应 "+CME ERROR: 3"）`},
		{"set not ok", "", nil, func(string) (string, error) { return "ERROR\r\n", nil }, []string{"AT+CFUN=4"}, nil, `没有返回 OK: "ERROR"`},
		{"read-back error", "", nil, readCFUN("+CF", atErr), []string{"AT+CFUN=4", "AT+CFUN?"}, atErr, `读回 AT+CFUN? 失败（响应 "+CF"）`},
		{"read-back not 4", "", nil, readCFUN("+CFUN: 1\r\nOK", nil), []string{"AT+CFUN=4", "AT+CFUN?"}, nil, `读回不是 4: "+CFUN: 1\r\nOK"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, w, _, _, _ := ownedATFallbackPool(t, nil)
			stub := w.Backend.(hookedModeBackend).workerStatusBackendStub
			if tc.mode != "" {
				stub.mode = tc.mode
			}
			if tc.qmiErr != nil {
				stub.setOpModeErr = tc.qmiErr
			}
			qmiErr := stub.setOpModeErr
			var sent []string // written by the decision's goroutine, read after it ends
			p.openATSession = func(string) (atSerialSession, error) {
				return &controlledATSession{execute: func(cmd string, _ time.Duration) (string, error) {
					sent = append(sent, cmd)
					return tc.answer(cmd)
				}}, nil
			}

			err := waitOwnedAirplane(t, startOwnedAirplane(p, w))
			if !errors.Is(err, qmiErr) || (tc.wantErr != nil && !errors.Is(err, tc.wantErr)) || !strings.Contains(fmt.Sprint(err), tc.wantText) {
				t.Fatalf("err = %v; want the QMI failure, %v and %q", err, tc.wantErr, tc.wantText)
			}
			if _, stopped := policyEffectStopped(ownedATICCID, err); stopped {
				t.Fatalf("err = %v taken for a refusal", err)
			}
			if !reflect.DeepEqual(sent, tc.wantSent) {
				t.Fatalf("AT commands = %v; want %v", sent, tc.wantSent)
			}
		})
	}
}

// hideck#132 review round 4: a Pool shutting down sends no AT+CFUN=4, and the
// owned fallback still returns the QMI failure, as the radio is not off.
func TestOwnedATFallbackReturnsQMIFailureWhilePoolCloses(t *testing.T) {
	p, w, _, _, commands := ownedATFallbackPool(t, nil)
	qmiErr := w.Backend.(hookedModeBackend).setOpModeErr
	p.cancel()

	err := waitOwnedAirplane(t, startOwnedAirplane(p, w))
	if !errors.Is(err, qmiErr) {
		t.Fatalf("err = %v; want the QMI failure", err)
	}
	if _, stopped := policyEffectStopped(ownedATICCID, err); stopped {
		t.Fatalf("err = %v taken for a refusal", err)
	}
	if sent := commands(); len(sent) != 0 {
		t.Fatalf("AT commands = %v; want none", sent)
	}
}

// hideck#132 review round 4: when the AT port cannot be had, the owned fallback
// returns the port failure with the QMI one while the radio-off is still due,
// nil once the current config no longer turns the radio off, and the refusal
// of a decision no longer current. No AT+CFUN=4 is sent.
func TestOwnedATFallbackPortFailureResult(t *testing.T) {
	for _, tc := range []struct {
		name    string
		change  func(p *Pool, w *Worker, store *revisionResolver)
		failed  bool  // the port failure is returned
		wantErr error // the refusal returned instead
	}{
		{"due", func(*Pool, *Worker, *revisionResolver) {}, true, nil},
		{"config", func(p *Pool, w *Worker, _ *revisionResolver) { p.SetWorkerAirplanePolicy(w.ID, false) }, false, nil},
		{"saved", func(_ *Pool, _ *Worker, store *revisionResolver) {
			store.save(cardpolicy.Policy{ICCID: ownedATICCID})
		}, false, errPolicyRevisionChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel() // each waits out radioOffATGateWait
			p, w, store, qmiTried, commands := ownedATFallbackPool(t, nil)
			qmiErr := w.Backend.(hookedModeBackend).setOpModeErr
			releaseAT, err := p.acquireDeviceAT(context.Background(), w.ID)
			if err != nil {
				t.Fatal(err)
			}
			defer releaseAT()

			done := startOwnedAirplane(p, w)
			<-qmiTried
			waitPolicyLocksFree(t, p, w)
			tc.change(p, w, store)
			err = waitOwnedAirplane(t, done)
			switch {
			case tc.failed:
				if !errors.Is(err, qmiErr) || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(fmt.Sprint(err), "拿不到 AT 口") {
					t.Fatalf("err = %v; want the port wait's deadline with the QMI failure", err)
				}
				if _, stopped := policyEffectStopped(ownedATICCID, err); stopped {
					t.Fatalf("err = %v taken for a refusal", err)
				}
			case tc.wantErr != nil:
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v; want %v", err, tc.wantErr)
				}
			default:
				if err != nil {
					t.Fatalf("err = %v; want nil for a radio-off no longer due", err)
				}
			}
			if sent := commands(); len(sent) != 0 {
				t.Fatalf("AT commands = %v; want none", sent)
			}
		})
	}
}

// hideck#132 review round 4: a policy round whose radio-off failed while the
// policy still required it ends radio_off_failed with the underlying error,
// which the switch finalize takes as unapplied and ApplyCurrentCardPolicy
// returns. The saved airplane policy stays projected, and AT+CFUN=4 is sent
// once: nothing retries it.
func TestPolicyRoundReportsRadioOffFailure(t *testing.T) {
	p, w, store, _, _ := ownedATFallbackPool(t, nil)
	readErr := errors.New("no response to AT+CFUN?")
	var sent atomic.Int32
	p.openATSession = func(string) (atSerialSession, error) {
		return &controlledATSession{execute: func(cmd string, _ time.Duration) (string, error) {
			if cmd == "AT+CFUN?" {
				return "", readErr
			}
			if cmd == "AT+CFUN=4" {
				sent.Add(1)
			}
			return "OK", nil
		}}, nil
	}

	res := p.resolveAndApplyPolicy(w, "test")
	if res.pending != nil {
		res = res.pending.wait()
	}
	if res.Applied || res.Reason != "radio_off_failed" || !errors.Is(res.Err, readErr) || !policyLeftUnapplied(res) {
		t.Fatalf("result = %+v; want radio_off_failed with the read-back error, unapplied", res)
	}
	if err := p.ApplyCurrentCardPolicy(w.ID, "test"); !errors.Is(err, readErr) || !strings.Contains(err.Error(), "radio_off_failed") {
		t.Fatalf("ApplyCurrentCardPolicy err = %v; want radio_off_failed with the read-back error", err)
	}
	if !p.workerConfig(w).AirplaneEnabled {
		t.Fatal("the airplane policy was withdrawn from the Worker")
	}
	if saved, err := store.Resolve(ownedATICCID); err != nil || !saved.AirplaneEnabled || saved.Revision != 1 {
		t.Fatalf("saved policy = %+v, %v; want the airplane policy at revision 1, untouched", saved, err)
	}
	if got := sent.Load(); got != 2 {
		t.Fatalf("AT+CFUN=4 sent %d times over two rounds; want once per round", got)
	}
}

// identityModeBackend is hookedModeBackend with a live SIM identity, for an
// identity refresh followed by the card policy.
type identityModeBackend struct {
	hookedModeBackend
	iccid, imsi string
}

func (b identityModeBackend) GetICCIDLive(context.Context) (string, error) { return b.iccid, nil }
func (b identityModeBackend) GetIMSILive(context.Context) (string, error)  { return b.imsi, nil }

// hideck#132 review round 4: a radio-off that failed in the policy applied after
// an identity refresh is not returned as an identity failure, so the startup,
// QMI convergence and reboot recovery loops that retry identity failures (and
// may rebuild the Worker) do not retry it. AT+CFUN=4 is sent once.
func TestRefreshIdentityDoesNotRetryRadioOffFailure(t *testing.T) {
	p, w, _, _, _ := ownedATFallbackPool(t, nil)
	w.Backend = identityModeBackend{hookedModeBackend: w.Backend.(hookedModeBackend), iccid: ownedATICCID, imsi: "530010000000001"}
	var writes atomic.Int32
	p.openATSession = func(string) (atSerialSession, error) {
		return &controlledATSession{execute: func(cmd string, _ time.Duration) (string, error) {
			if cmd == "AT+CFUN=4" {
				writes.Add(1)
			}
			return "+CME ERROR: 3\r\n", errors.New("modem rejected AT+CFUN=4")
		}}, nil
	}

	if _, err := p.refreshIdentityAndApplyCardPolicy(w, "startup_post_apply"); err != nil {
		t.Fatalf("refresh err = %v; want the radio-off failure kept out of the identity result", err)
	}
	if got := writes.Load(); got != 1 {
		t.Fatalf("AT+CFUN=4 sent %d times; want once", got)
	}
}
