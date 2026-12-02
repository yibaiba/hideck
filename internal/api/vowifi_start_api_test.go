package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/gin-gonic/gin"
	"github.com/iniwex5/vowifi-go/runtimehost"
	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/modem"
	"github.com/yibaiba/hideck/internal/vowifihost"
)

// pendingStartHost makes enable and restart commands run until canceled, like
// a start that never gets an ePDG or keeps failing authentication.
func pendingStartHost(t *testing.T, p *device.Pool) (entered, cancelled chan struct{}) {
	t.Helper()
	field := reflect.ValueOf(p).Elem().FieldByName("vowifiHost")
	host := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Interface().(*vowifihost.Manager)
	entered = make(chan struct{}, 4)
	cancelled = make(chan struct{}, 4)
	host.LifecycleControllerForTest().TestRun = func(ctx context.Context, cmd vowifihost.LifecycleCommand) error {
		if cmd.Kind != vowifihost.LifecycleCommandEnable && cmd.Kind != vowifihost.LifecycleCommandRestart {
			return nil
		}
		entered <- struct{}{}
		<-ctx.Done()
		cancelled <- struct{}{}
		return ctx.Err()
	}
	return entered, cancelled
}

func newReconnectTestServer(t *testing.T) (*Server, *device.Pool) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	path := writeDeviceMgmtLimitConfig(t, `
server:
  port: ":7575"
devices:
  - id: dev-1
    interface: wwan0
    vowifi_enabled: true
`)
	if err := config.InitGlobalManager(path); err != nil {
		t.Fatalf("InitGlobalManager() error = %v", err)
	}
	pool := device.NewPool(&config.Config{})
	return &Server{pool: pool, configPath: path}, pool
}

func serveReconnect(s *Server) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(rec)
		ctx.Params = gin.Params{{Key: "device_id", Value: "dev-1"}}
		ctx.Request = httptest.NewRequest(http.MethodPost, "/devices/dev-1/vowifi/actions/reconnect", nil)
		s.handleDeviceMgmtReconnectVoWiFi(ctx)
		done <- rec
	}()
	return done
}

func waitAPISignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// #119 point 1 "连接就绪的等待放在锁外。40 秒可以作为接口等待预算的参考，但不能继续成为持有管理锁的时间"
// and point 3 "开启/重连尚未就绪时，建议返回 HTTP 202 和明确的处理中状态": while the
// reconnect waits, the device's management lock is free; when the budget ends
// before the start command returns the request answers 202 with the task generation.
func TestReconnectVoWiFiReleasesLockAndAnswersAcceptedWhilePending(t *testing.T) {
	previous := voWiFiStartWaitBudget
	voWiFiStartWaitBudget = 300 * time.Millisecond
	defer func() { voWiFiStartWaitBudget = previous }()
	s, pool := newReconnectTestServer(t)
	entered, cancelled := pendingStartHost(t, pool)

	done := serveReconnect(s)
	waitAPISignal(t, entered, "restart run")
	locked := make(chan struct{})
	go func() {
		release := pool.AcquireManagedDeviceMutation("dev-1")
		release()
		close(locked)
	}()
	select {
	case <-locked:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("the management lock is still held while the reconnect waits")
	}

	var rec *httptest.ResponseRecorder
	select {
	case rec = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("reconnect did not answer within its wait budget")
	}
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status=%d want=%d body=%s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
	var body struct {
		Status         string `json:"status"`
		TaskGeneration uint64 `json:"task_generation"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "pending" || body.TaskGeneration == 0 {
		t.Fatalf("body=%s want pending with task_generation", rec.Body.String())
	}
	if generation, pending := pool.VoWiFiStartPending("dev-1"); !pending || generation != body.TaskGeneration {
		t.Fatalf("VoWiFiStartPending = %d, %v; want %d, true", generation, pending, body.TaskGeneration)
	}
	select {
	case <-cancelled:
		t.Fatal("answering the request canceled the background reconnect")
	default:
	}
}

// A disable that takes the device over while the reconnect waits ends the
// wait with 409 instead of reporting the reconnect as accepted.
func TestReconnectVoWiFiAnswersConflictWhenDisabledWhileWaiting(t *testing.T) {
	s, pool := newReconnectTestServer(t)
	entered, cancelled := pendingStartHost(t, pool)

	done := serveReconnect(s)
	waitAPISignal(t, entered, "restart run")
	if err := pool.DisableVoWiFi("dev-1"); err != nil {
		t.Fatalf("DisableVoWiFi() = %v", err)
	}
	waitAPISignal(t, cancelled, "reconnect cancellation")
	var rec *httptest.ResponseRecorder
	select {
	case rec = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("reconnect kept waiting after it was superseded")
	}
	if rec.Code != http.StatusConflict {
		t.Fatalf("status=%d want=%d body=%s", rec.Code, http.StatusConflict, rec.Body.String())
	}
}

// The enable path shares the registration and the response: a start that is
// still running when the budget ends answers 202.
func TestStartVoWiFiAnswersAcceptedWhilePending(t *testing.T) {
	previous := voWiFiStartWaitBudget
	voWiFiStartWaitBudget = 100 * time.Millisecond
	defer func() { voWiFiStartWaitBudget = previous }()
	gin.SetMode(gin.TestMode)
	pool := device.NewPool(&config.Config{})
	s := &Server{pool: pool}
	entered, _ := pendingStartHost(t, pool)

	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	ctx.Request = httptest.NewRequest(http.MethodPatch, "/devices/dev-1/vowifi", nil)
	release := pool.AcquireManagedDeviceMutation("dev-1")
	start := s.startVoWiFiLocked(ctx, "dev-1")
	release()
	if start == nil {
		t.Fatalf("startVoWiFiLocked wrote %d %s instead of registering a start", rec.Code, rec.Body.String())
	}
	waitAPISignal(t, entered, "enable run")
	s.respondVoWiFiStart(ctx, start)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status=%d want=%d body=%s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
}

// Our choice under #119 point 1 "冲突操作是否需要 409，应按具体共享资源判断" (left to
// the maintainer in the PR text): changing the data strategy while a start this
// service accepted is still connecting is refused before the policy or the
// worker changes, and the start goes on, through the full PATCH handler.
func TestVoWiFiPatchRefusesTargetChangeWhileStartInFlight(t *testing.T) {
	previous := voWiFiStartWaitBudget
	voWiFiStartWaitBudget = 100 * time.Millisecond
	defer func() { voWiFiStartWaitBudget = previous }()
	gin.SetMode(gin.TestMode)
	cfg := config.DeviceConfig{ID: "test-phone", DeviceBackend: "at", ATPort: "/dev/test-phone", PhoneMode: "wifi", DataStrategy: "on_demand"}
	manager, err := modem.NewWithATProfile(cfg, modem.ATProfileDefault)
	if err != nil {
		t.Fatal(err)
	}
	pool := device.NewPool(&config.Config{})
	host := vowifihost.NewManager()
	kinds := make(chan vowifihost.LifecycleCommandKind, 4)
	cancelled := make(chan struct{}, 4)
	host.LifecycleControllerForTest().TestRun = func(ctx context.Context, cmd vowifihost.LifecycleCommand) error {
		kinds <- cmd.Kind
		<-ctx.Done()
		cancelled <- struct{}{}
		return ctx.Err()
	}
	setNestedPrivateField(t, pool, []string{"vowifiHost"}, host)
	w := &device.Worker{ID: cfg.ID, Config: cfg, Modem: manager}
	policy := db.CardPolicy{ICCID: "8986012345678901234", PhoneMode: "wifi", DataStrategy: "on_demand", Source: "auto"}
	setNestedPrivateField(t, w, []string{"state", "Identity", "ICCID"}, policy.ICCID)
	setNestedPrivateField(t, w, []string{"state", "Identity", "IMSI"}, "530010000000001")
	injectWorker(pool, w)
	store := &cardPolicyStoreStub{policy: policy}
	hooked := &upsertHookStore{cardPolicyStoreStub: store}
	s := &Server{pool: pool, cardPolicies: hooked}
	r := gin.New()
	r.PATCH("/api/devices/:device_id/vowifi", s.handleDeviceVoWiFiPatch)
	patch := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPatch, "/api/devices/"+cfg.ID+"/vowifi", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(rec, req)
		return rec
	}

	if rec := patch(`{"enabled":true,"mode":"wifi"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("first enable status=%d body=%s", rec.Code, rec.Body.String())
	}
	select {
	case kind := <-kinds:
		if kind != vowifihost.LifecycleCommandEnable {
			t.Fatalf("first command = %v, want enable", kind)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the first enable never ran")
	}
	rec := patch(`{"enabled":true,"mode":"wifi","data_strategy":"always"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "VOWIFI_START_IN_PROGRESS") {
		t.Fatalf("changed-target status=%d body=%s; want 409 VOWIFI_START_IN_PROGRESS", rec.Code, rec.Body.String())
	}
	if store.policy.DataStrategy != "on_demand" || w.Config.DataStrategy != "on_demand" {
		t.Fatalf("refused target change still saved: policy=%q worker=%q", store.policy.DataStrategy, w.Config.DataStrategy)
	}
	select {
	case <-cancelled:
		t.Fatal("the refused target change canceled the start in progress")
	case <-time.After(50 * time.Millisecond):
	}

	// The same holds when the request omits the fields and the saved policy
	// is ahead of the worker: the effective target is what counts.
	store.policy.DataStrategy = "always"
	rec = patch(`{"enabled":true}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "VOWIFI_START_IN_PROGRESS") {
		t.Fatalf("effective target change status=%d body=%s; want 409 VOWIFI_START_IN_PROGRESS", rec.Code, rec.Body.String())
	}
	if w.Config.DataStrategy != "on_demand" {
		t.Fatalf("refused effective target change still reached the worker: %q", w.Config.DataStrategy)
	}

	// #119 point 1 "请求改变了目标时，要走明确的生命周期转换": with a running instance
	// the change is accepted, and the start queued behind it is replaced by a
	// reconnect for the new target instead of being reused.
	inst := &runtimehost.Instance{}
	host.RuntimeStore().SetInstance(cfg.ID, inst)
	oldGeneration, _ := pool.VoWiFiStartPending(cfg.ID)
	rec = patch(`{"enabled":true,"mode":"wifi","data_strategy":"always"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("target change over a running instance status=%d body=%s; want 202", rec.Code, rec.Body.String())
	}
	waitAPISignal(t, cancelled, "the queued start being replaced")
	select {
	case kind := <-kinds:
		if kind != vowifihost.LifecycleCommandRestart {
			t.Fatalf("replacement command = %v, want restart", kind)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no reconnect ran for the new target")
	}
	if generation, pending := pool.VoWiFiStartPending(cfg.ID); !pending || generation == oldGeneration {
		t.Fatalf("VoWiFiStartPending = %d, %v; want a new task after %d", generation, pending, oldGeneration)
	}
	if w.Config.DataStrategy != "always" {
		t.Fatalf("accepted target change did not reach the worker: %q", w.Config.DataStrategy)
	}

	// The reconnect can take the old instance down after the check passed and
	// before the PATCH reads the state: the registered task alone still makes
	// the change replace it.
	oldGeneration, _ = pool.VoWiFiStartPending(cfg.ID)
	hooked.onUpsert = func() { host.RuntimeStore().DeleteInstance(cfg.ID, inst) }
	rec = patch(`{"enabled":true,"mode":"wifi","data_strategy":"on_demand"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("target change after the instance went away status=%d body=%s; want 202", rec.Code, rec.Body.String())
	}
	waitAPISignal(t, cancelled, "the in-flight reconnect being replaced")
	select {
	case kind := <-kinds:
		if kind != vowifihost.LifecycleCommandRestart {
			t.Fatalf("replacement command = %v, want restart", kind)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no reconnect ran for the new target after the instance went away")
	}
	if generation, pending := pool.VoWiFiStartPending(cfg.ID); !pending || generation == oldGeneration {
		t.Fatalf("VoWiFiStartPending = %d, %v; want a new task after %d", generation, pending, oldGeneration)
	}
}

// upsertHookStore runs onUpsert when the PATCH saves the policy, which is
// after its in-flight check and before it reads the runtime state.
type upsertHookStore struct {
	*cardPolicyStoreStub
	onUpsert func()
}

func (s *upsertHookStore) Upsert(policy db.CardPolicy) error {
	if s.onUpsert != nil {
		s.onUpsert()
	}
	return s.cardPolicyStoreStub.Upsert(policy)
}

// A start whose command fails answers with its error, as main did; only a
// start still running past the budget answers 202.
func TestStartVoWiFiFailureAnswersError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	pool := device.NewPool(&config.Config{})
	field := reflect.ValueOf(pool).Elem().FieldByName("vowifiHost")
	host := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Interface().(*vowifihost.Manager)
	host.LifecycleControllerForTest().TestRun = func(context.Context, vowifihost.LifecycleCommand) error {
		return errors.New("IKE_AUTH failed: AUTHENTICATION_FAILED")
	}
	s := &Server{pool: pool}
	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	ctx.Request = httptest.NewRequest(http.MethodPatch, "/devices/dev-1/vowifi", nil)
	start := s.startVoWiFiLocked(ctx, "dev-1")
	if start == nil {
		t.Fatalf("startVoWiFiLocked wrote %d %s instead of registering a start", rec.Code, rec.Body.String())
	}
	s.respondVoWiFiStart(ctx, start)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "AUTHENTICATION_FAILED") {
		t.Fatalf("status=%d body=%s; want 500 with the start error", rec.Code, rec.Body.String())
	}
}

// #119 point 3 "通过现有状态查询/SSE 获取真实结果": while a registered start runs,
// the runtime DTO says so with the generation the 202 carried; after it fails,
// it carries the start error.
func TestVoWiFiRuntimeDTOReportsPendingStartAndFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	pool := device.NewPool(&config.Config{})
	entered, _ := pendingStartHost(t, pool)
	s := &Server{pool: pool}
	release := pool.AcquireManagedDeviceMutation("dev-1")
	start, err := pool.StartVoWiFiAsync("dev-1", "test")
	release()
	if err != nil || start == nil {
		t.Fatalf("StartVoWiFiAsync = %v, %v", start, err)
	}
	waitAPISignal(t, entered, "enable run")
	dto := s.getVoWiFiRuntimeDTO("dev-1")
	if dto == nil || dto.Phase != "starting" || !dto.StartPending || dto.TaskGeneration != start.Generation {
		t.Fatalf("pending runtime DTO = %+v, want starting with task_generation %d", dto, start.Generation)
	}

	field := reflect.ValueOf(pool).Elem().FieldByName("vowifiHost")
	host := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Interface().(*vowifihost.Manager)
	host.InvalidateRuntime("dev-1", "test") // end the pending start
	host.FailStart("dev-1", host.BeginStart("dev-1").Epoch, runtimehost.State{}, errors.New("PrepareStart: SIM not ready"))
	dto = s.getVoWiFiRuntimeDTO("dev-1")
	if dto == nil || dto.Phase != "error" || dto.LastError != "PrepareStart: SIM not ready" {
		t.Fatalf("failed runtime DTO = %+v, want phase error with the start error", dto)
	}
}

// An enable while a retired start still holds the modem answers 409
// VOWIFI_OLD_TASK_EXITING and registers no new start.
func TestStartVoWiFiAnswersConflictWhileOldStartExits(t *testing.T) {
	gin.SetMode(gin.TestMode)
	pool := device.NewPool(&config.Config{})
	field := reflect.ValueOf(pool).Elem().FieldByName("vowifiHost")
	host := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Interface().(*vowifihost.Manager)
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	defer close(release)
	host.LifecycleControllerForTest().TestRun = func(ctx context.Context, cmd vowifihost.LifecycleCommand) error {
		entered <- struct{}{}
		<-release // ignores cancellation, like a runner still exiting
		return ctx.Err()
	}
	s := &Server{pool: pool}
	lock := pool.AcquireManagedDeviceMutation("dev-1")
	if _, err := pool.StartVoWiFiAsync("dev-1", "test"); err != nil {
		t.Fatal(err)
	}
	lock()
	waitAPISignal(t, entered, "first enable run")
	host.InvalidateRuntime("dev-1", "test_change")

	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	ctx.Request = httptest.NewRequest(http.MethodPatch, "/devices/dev-1/vowifi", nil)
	if start := s.startVoWiFiLocked(ctx, "dev-1"); start != nil {
		t.Fatal("a start was registered while the retired one still ran")
	}
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "VOWIFI_OLD_TASK_EXITING") {
		t.Fatalf("status=%d body=%s; want 409 VOWIFI_OLD_TASK_EXITING", rec.Code, rec.Body.String())
	}
}

// flightBackendStub records operating-mode changes.
type flightBackendStub struct {
	*ussdDeviceBackendStub
	modes []backend.OperatingMode
}

func (s *flightBackendStub) SetOperatingMode(ctx context.Context, mode backend.OperatingMode) error {
	s.modes = append(s.modes, mode)
	return nil
}

// A reconnect no longer holds the management lock, so turning airplane on
// can meet a VoWiFi task that does not stop in time. The radio is then left
// as it is and the request reports the stop failure.
func TestFlightModeKeepsRadioWhenVoWiFiStopFails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	pool := device.NewPool(&config.Config{})
	host := vowifihost.NewManager()
	host.LifecycleControllerForTest().TestRun = func(ctx context.Context, cmd vowifihost.LifecycleCommand) error {
		if cmd.Kind == vowifihost.LifecycleCommandDisable {
			return errors.New("old runner still holds the modem")
		}
		return nil
	}
	setNestedPrivateField(t, pool, []string{"vowifiHost"}, host)
	cfg := config.DeviceConfig{ID: "test-phone", PhoneMode: "cellular", DataStrategy: "always"}
	host.RuntimeStore().SetInstance(cfg.ID, &runtimehost.Instance{})
	radio := &flightBackendStub{ussdDeviceBackendStub: &ussdDeviceBackendStub{}}
	w := &device.Worker{ID: cfg.ID, Config: cfg, Backend: radio}
	policy := db.CardPolicy{ICCID: "8986012345678901234", PhoneMode: "cellular", DataStrategy: "always", VoWiFiEnabled: true, Source: "user"}
	setNestedPrivateField(t, w, []string{"state", "Identity", "ICCID"}, policy.ICCID)
	injectWorker(pool, w)
	s := &Server{pool: pool, cardPolicies: &cardPolicyStoreStub{policy: policy}}
	r := gin.New()
	r.PATCH("/api/devices/:device_id/flight-mode", s.handleDeviceMgmtSetFlightMode)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPatch, "/api/devices/"+cfg.ID+"/flight-mode", strings.NewReader(`{"enabled":true}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "old runner still holds the modem") {
		t.Fatalf("status=%d body=%s; want 500 carrying the stop error", rec.Code, rec.Body.String())
	}
	if len(radio.modes) != 0 {
		t.Fatalf("radio switched to %v before the VoWiFi task stopped", radio.modes)
	}
}
