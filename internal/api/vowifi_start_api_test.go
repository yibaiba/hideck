package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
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

// Maintainer 12-02 decision 2 "改目标应在 PR 2 完成取消、退出确认、按新目标准备的转换":
// changing the data strategy while a start this service accepted is still
// connecting saves the policy, cancels that start and runs a reconnect for the
// new target, through the full PATCH handler.
func TestVoWiFiPatchChangesTargetOverStartInFlight(t *testing.T) {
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
	expectRestart := func(what string) {
		t.Helper()
		waitAPISignal(t, cancelled, what+": the start in flight being canceled")
		select {
		case kind := <-kinds:
			if kind != vowifihost.LifecycleCommandRestart {
				t.Fatalf("%s: replacement command = %v, want restart", what, kind)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: no reconnect ran for the new target", what)
		}
	}
	firstGeneration, _ := pool.VoWiFiStartPending(cfg.ID)
	rec := patch(`{"enabled":true,"mode":"wifi","data_strategy":"always"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("changed-target status=%d body=%s; want 202", rec.Code, rec.Body.String())
	}
	if store.policy.DataStrategy != "always" || w.Config.DataStrategy != "always" {
		t.Fatalf("target change not saved: policy=%q worker=%q", store.policy.DataStrategy, w.Config.DataStrategy)
	}
	expectRestart("changed target")
	if generation, pending := pool.VoWiFiStartPending(cfg.ID); !pending || generation == firstGeneration {
		t.Fatalf("VoWiFiStartPending = %d, %v; want a new task after %d", generation, pending, firstGeneration)
	}

	// The same holds when the request omits the fields and the saved policy
	// is ahead of the worker: the effective target is what counts.
	store.policy.DataStrategy = "on_demand"
	rec = patch(`{"enabled":true}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("effective target change status=%d body=%s; want 202", rec.Code, rec.Body.String())
	}
	if w.Config.DataStrategy != "on_demand" {
		t.Fatalf("effective target change did not reach the worker: %q", w.Config.DataStrategy)
	}
	expectRestart("effective target change")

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
	mu       sync.Mutex // concurrent requests share the stub, as they share the database
}

func (s *upsertHookStore) Get(iccid string) (db.CardPolicy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cardPolicyStoreStub.Get(iccid)
}

// Upsert runs the hook first, outside the lock, so the hook can let another
// request read the store.
func (s *upsertHookStore) Upsert(policy db.CardPolicy) error {
	if s.onUpsert != nil {
		s.onUpsert()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cardPolicyStoreStub.Upsert(policy)
}

func (s *upsertHookStore) ClearMWIRejections(iccid string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cardPolicyStoreStub.ClearMWIRejections(iccid)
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
	// The PATCH saved the policy before starting: the answer says so.
	if !strings.Contains(rec.Body.String(), cardPolicySavedVoWiFiFailedCode) ||
		!strings.Contains(rec.Body.String(), "设置已保存，VoWiFi 启用失败，运行时未应用: ") {
		t.Fatalf("body=%s; want %s saying the settings are saved", rec.Body.String(), cardPolicySavedVoWiFiFailedCode)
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
	start, err := pool.StartVoWiFiAsync(context.Background(), "dev-1", "test")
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
	if _, err := pool.StartVoWiFiAsync(context.Background(), "dev-1", "test"); err != nil {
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
// as it is and the request reports the stop failure: 409 saying flight mode
// is saved (maintainer 12-02 decision 3 "已经保存的情况则必须明确区分").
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
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "VOWIFI_OLD_TASK_EXITING") ||
		!strings.Contains(rec.Body.String(), "飞行模式已保存") || !strings.Contains(rec.Body.String(), "old runner still holds the modem") {
		t.Fatalf("status=%d body=%s; want 409 VOWIFI_OLD_TASK_EXITING carrying the stop error", rec.Code, rec.Body.String())
	}
	if len(radio.modes) != 0 {
		t.Fatalf("radio switched to %v before the VoWiFi task stopped", radio.modes)
	}
}

// vowifiPatchTest serves the VoWiFi PATCH for an AT worker in WiFi mode with
// on_demand data whose lifecycle commands run run.
type vowifiPatchTest struct {
	pool  *device.Pool
	host  *vowifihost.Manager
	store *cardPolicyStoreStub
	hook  *upsertHookStore
	s     *Server
	w     *device.Worker
	patch func(body string) *httptest.ResponseRecorder
	// do serves the network, flight mode and card policy routes too.
	do func(method, path, body string) *httptest.ResponseRecorder
}

func newVoWiFiPatchTest(t *testing.T, run func(context.Context, vowifihost.LifecycleCommand) error) *vowifiPatchTest {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cfg := config.DeviceConfig{ID: "test-phone", DeviceBackend: "at", ATPort: "/dev/test-phone", PhoneMode: "wifi", DataStrategy: "on_demand"}
	manager, err := modem.NewWithATProfile(cfg, modem.ATProfileDefault)
	if err != nil {
		t.Fatal(err)
	}
	pool := device.NewPool(&config.Config{})
	host := vowifihost.NewManager()
	host.LifecycleControllerForTest().TestRun = run
	setNestedPrivateField(t, pool, []string{"vowifiHost"}, host)
	w := &device.Worker{ID: cfg.ID, Config: cfg, Modem: manager}
	policy := db.CardPolicy{ICCID: "8986012345678901234", PhoneMode: "wifi", DataStrategy: "on_demand", Source: "auto"}
	setNestedPrivateField(t, w, []string{"state", "Identity", "ICCID"}, policy.ICCID)
	setNestedPrivateField(t, w, []string{"state", "Identity", "IMSI"}, "530010000000001")
	injectWorker(pool, w)
	store := &cardPolicyStoreStub{policy: policy}
	hook := &upsertHookStore{cardPolicyStoreStub: store}
	s := &Server{pool: pool, cardPolicies: hook}
	r := gin.New()
	r.PATCH("/api/devices/:device_id/vowifi", s.handleDeviceVoWiFiPatch)
	r.PATCH("/api/devices/:device_id/network", s.handleDeviceNetworkPatch)
	r.PATCH("/api/devices/:device_id/flight-mode", s.handleDeviceMgmtSetFlightMode)
	r.PUT("/api/cards/:iccid/policy", s.handlePutCardPolicy)
	do := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(rec, req)
		return rec
	}
	return &vowifiPatchTest{pool: pool, host: host, store: store, hook: hook, s: s, w: w, do: do, patch: func(body string) *httptest.ResponseRecorder {
		return do(http.MethodPatch, "/api/devices/"+cfg.ID+"/vowifi", body)
	}}
}

// stuckStart runs enable and restart commands until release closes, ignoring
// the cancel like a runner that does not exit.
func stuckStart(entered chan<- struct{}, release <-chan struct{}) func(context.Context, vowifihost.LifecycleCommand) error {
	return func(ctx context.Context, cmd vowifihost.LifecycleCommand) error {
		if cmd.Kind != vowifihost.LifecycleCommandEnable && cmd.Kind != vowifihost.LifecycleCommandRestart {
			return nil
		}
		entered <- struct{}{}
		<-release
		return ctx.Err()
	}
}

// Maintainer 12-02 decision 3 "已经保存的情况则必须明确区分「设置已保存」和「运行时未应用」"
// and decision 2 "旧任务确实未交还资源或停止超时时可以明确报冲突": a target change
// whose old start does not exit in time answers 409 VOWIFI_OLD_TASK_EXITING
// saying the settings are saved, and the policy keeps the new target. This
// holds for a reconnect to WiFi calling and for cellular on_demand, which stops
// the runtime instead.
func TestVoWiFiPatchReportsSavedWhenOldStartDoesNotExit(t *testing.T) {
	defer device.SetVoWiFiStopWaitTimeoutForTest(100 * time.Millisecond)()
	previous := voWiFiStartWaitBudget
	defer func() { voWiFiStartWaitBudget = previous }()
	for _, tt := range []struct{ name, body, mode, strategy string }{
		{"wifi_always", `{"enabled":true,"mode":"wifi","data_strategy":"always"}`, "wifi", "always"},
		{"cellular_on_demand", `{"enabled":true,"mode":"cellular","data_strategy":"on_demand"}`, "cellular", "on_demand"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			entered := make(chan struct{}, 4)
			release := make(chan struct{})
			defer close(release)
			tc := newVoWiFiPatchTest(t, stuckStart(entered, release))
			voWiFiStartWaitBudget = 100 * time.Millisecond
			if rec := tc.patch(`{"enabled":true,"mode":"wifi"}`); rec.Code != http.StatusAccepted {
				t.Fatalf("first enable status=%d body=%s", rec.Code, rec.Body.String())
			}
			waitAPISignal(t, entered, "first enable run")
			voWiFiStartWaitBudget = 2 * time.Second // longer than the old task's exit wait

			rec := tc.patch(tt.body)
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "VOWIFI_OLD_TASK_EXITING") ||
				!strings.Contains(rec.Body.String(), "设置已保存") || !strings.Contains(rec.Body.String(), "运行时未应用") {
				t.Fatalf("status=%d body=%s; want 409 VOWIFI_OLD_TASK_EXITING saying the settings are saved and not applied", rec.Code, rec.Body.String())
			}
			if tc.store.policy.PhoneMode != tt.mode || tc.store.policy.DataStrategy != tt.strategy {
				t.Fatalf("policy = %q/%q, want the saved new target %q/%q", tc.store.policy.PhoneMode, tc.store.policy.DataStrategy, tt.mode, tt.strategy)
			}
			if target := tc.pool.WorkerPhoneTarget("test-phone"); target.Mode != "wifi" || target.DataStrategy != "on_demand" {
				t.Fatalf("old task still owns resources but effective target changed: %+v", target)
			}
		})
	}
}

// Maintainer 12-02 decision 2 "改目标应在 PR 2 完成取消、退出确认、按新目标准备的转换"
// also for a start the pool launched itself (auto start, recover): a changed
// target cancels it and runs a reconnect for the new target instead of
// queueing an enable behind it.
func TestVoWiFiPatchChangesTargetOverPoolStart(t *testing.T) {
	previous := voWiFiStartWaitBudget
	voWiFiStartWaitBudget = 100 * time.Millisecond
	defer func() { voWiFiStartWaitBudget = previous }()
	kinds := make(chan vowifihost.LifecycleCommandKind, 4)
	cancelled := make(chan struct{}, 4)
	tc := newVoWiFiPatchTest(t, func(ctx context.Context, cmd vowifihost.LifecycleCommand) error {
		kinds <- cmd.Kind
		<-ctx.Done()
		cancelled <- struct{}{}
		return ctx.Err()
	})
	go func() {
		_ = tc.host.SubmitLifecycle(context.Background(), vowifihost.LifecycleCommand{DeviceID: "test-phone",
			Kind: vowifihost.LifecycleCommandRecover, Reason: "desired_recover",
			Generation: tc.host.CurrentOrInitLifecycleGeneration("test-phone")})
	}()
	select {
	case kind := <-kinds:
		if kind != vowifihost.LifecycleCommandRecover {
			t.Fatalf("pool command = %v, want recover", kind)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the pool's recover never ran")
	}
	if _, pending := tc.pool.VoWiFiStartPending("test-phone"); pending {
		t.Fatal("the pool's own recover is registered as a service start")
	}

	if rec := tc.patch(`{"enabled":true,"mode":"wifi","data_strategy":"always"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("changed-target status=%d body=%s; want 202", rec.Code, rec.Body.String())
	}
	waitAPISignal(t, cancelled, "the pool's recover being canceled")
	select {
	case kind := <-kinds:
		if kind != vowifihost.LifecycleCommandRestart {
			t.Fatalf("replacement command = %v, want restart", kind)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no reconnect ran for the new target")
	}
}

// Maintainer 12-02 "开数据……这会出现'已保存开数据/关 VoWiFi，旧启动却仍在继续'。请让拒绝或接管具有一致的副作用语义"
// and decision 3 "决定拒绝且声明什么都没改时，应在保存策略前检查": turning data on in
// WiFi mode while WiFi calling is starting is refused before the policy changes.
func TestNetworkPatchRefusesDataWhileWiFiCallingStartsBeforeSaving(t *testing.T) {
	previous := voWiFiStartWaitBudget
	voWiFiStartWaitBudget = 100 * time.Millisecond
	defer func() { voWiFiStartWaitBudget = previous }()
	entered := make(chan struct{}, 4)
	release := make(chan struct{})
	defer close(release)
	tc := newVoWiFiPatchTest(t, stuckStart(entered, release))
	tc.store.policy.VoWiFiEnabled = true
	if rec := tc.patch(`{"enabled":true,"mode":"wifi"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("enable status=%d body=%s", rec.Code, rec.Body.String())
	}
	waitAPISignal(t, entered, "enable run")
	before := tc.store.policy

	rec := tc.do(http.MethodPatch, "/api/devices/test-phone/network", `{"enabled":true}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s; want 409", rec.Code, rec.Body.String())
	}
	if tc.store.policy != before {
		t.Fatalf("policy changed by a refused request: %+v, was %+v", tc.store.policy, before)
	}

	// The saved mode and the worker's can differ, either way round; WiFi
	// calling in either one keeps data out.
	tc.w.Config.PhoneMode = "cellular"
	rec = tc.do(http.MethodPatch, "/api/devices/test-phone/network", `{"enabled":true}`)
	if rec.Code != http.StatusConflict || tc.store.policy != before {
		t.Fatalf("status=%d body=%s policy=%+v; want 409 and the policy unchanged", rec.Code, rec.Body.String(), tc.store.policy)
	}
	tc.w.Config.PhoneMode = "wifi"
	tc.store.policy.PhoneMode = "cellular"
	before = tc.store.policy
	rec = tc.do(http.MethodPatch, "/api/devices/test-phone/network", `{"enabled":true}`)
	if rec.Code != http.StatusConflict || tc.store.policy != before {
		t.Fatalf("saved cellular, worker WiFi: status=%d body=%s policy=%+v; want 409 and the policy unchanged", rec.Code, rec.Body.String(), tc.store.policy)
	}
}

// Maintainer 12-02 "卡策略 PUT 的代理变更……仍经 RestartVoWiFiForICCID -> RestartVoWiFi 同步等待，并持有外层 MBN 读租约……请接入同一套任务/等待语义":
// a proxy change registers the reconnect, releases the device lock and answers
// 202 with the task while it still connects, or 409 when a later operation
// takes it over.
func TestCardPolicyProxyChangeWaitsForReconnectOutsideTheLock(t *testing.T) {
	previous := voWiFiStartWaitBudget
	voWiFiStartWaitBudget = 300 * time.Millisecond
	defer func() { voWiFiStartWaitBudget = previous }()
	entered := make(chan struct{}, 4)
	tc := newVoWiFiPatchTest(t, func(ctx context.Context, cmd vowifihost.LifecycleCommand) error {
		if cmd.Kind != vowifihost.LifecycleCommandEnable && cmd.Kind != vowifihost.LifecycleCommandRestart {
			return nil
		}
		entered <- struct{}{}
		<-ctx.Done() // a reconnect that never gets an ePDG
		return ctx.Err()
	})
	tc.w.Config.VoWiFiEnabled = true
	put := func(body string) <-chan *httptest.ResponseRecorder {
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- tc.do(http.MethodPut, "/api/cards/"+tc.store.policy.ICCID+"/policy", body) }()
		return done
	}

	done := put(`{"vowifi_enabled":true,"vowifi_upstream_proxy_id":"direct"}`)
	waitAPISignal(t, entered, "proxy reconnect run")
	// An MBN write session needs the device operation lease the PUT held; it
	// gets past that wait (and fails later on the stub worker) once released.
	time.Sleep(50 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	_, err := device.MBNGateway{Pool: tc.pool}.Open(ctx, "test-phone", true)
	cancel()
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("the PUT still holds the device operation lease while its reconnect waits")
	}
	var rec *httptest.ResponseRecorder
	select {
	case rec = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the PUT did not answer within its wait budget")
	}
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"task_generation"`) {
		t.Fatalf("status=%d body=%s; want 202 with the reconnect task", rec.Code, rec.Body.String())
	}

	voWiFiStartWaitBudget = 2 * time.Second
	done = put(`{"vowifi_enabled":true,"vowifi_upstream_proxy_id":""}`)
	waitAPISignal(t, entered, "second proxy reconnect run")
	if err := tc.pool.DisableVoWiFi("test-phone"); err != nil {
		t.Fatalf("DisableVoWiFi() = %v", err)
	}
	select {
	case rec = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the PUT kept waiting after its reconnect was taken over")
	}
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "VOWIFI_START_SUPERSEDED") {
		t.Fatalf("status=%d body=%s; want 409 VOWIFI_START_SUPERSEDED", rec.Code, rec.Body.String())
	}
}

// A card policy reconnect registers under the device mutation lock, so it does
// not slip into a device operation (here a data start, between its check and
// its save) and leave "saved, then 409" behind (maintainer 12-02 "开数据……请让拒绝或接管具有一致的副作用语义").
func TestCardPolicyReconnectWaitsForDeviceOperation(t *testing.T) {
	previous := voWiFiStartWaitBudget
	voWiFiStartWaitBudget = 100 * time.Millisecond
	defer func() { voWiFiStartWaitBudget = previous }()
	kinds := make(chan vowifihost.LifecycleCommandKind, 8)
	tc := newVoWiFiPatchTest(t, func(ctx context.Context, cmd vowifihost.LifecycleCommand) error {
		kinds <- cmd.Kind
		if cmd.Kind == vowifihost.LifecycleCommandRestart {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	})
	tc.w.Config.VoWiFiEnabled = true
	putDone := make(chan *httptest.ResponseRecorder, 1)
	iccid := tc.store.policy.ICCID // read before the PUT races the store write
	tc.hook.onUpsert = func() {
		tc.hook.onUpsert = nil
		go func() {
			putDone <- tc.do(http.MethodPut, "/api/cards/"+iccid+"/policy", `{"vowifi_enabled":true,"vowifi_upstream_proxy_id":"direct"}`)
		}()
		select {
		case kind := <-kinds:
			t.Errorf("a %v command ran while the data start held the device", kind)
		case <-time.After(100 * time.Millisecond):
		}
	}
	tc.do(http.MethodPatch, "/api/devices/test-phone/network", `{"enabled":true}`)
	select {
	case <-putDone:
	case <-time.After(2 * time.Second):
		t.Fatal("the card policy PUT did not finish after the data start")
	}
}

// hideck#132 review 4: the device management lock alone holds a card policy
// reconnect back. The PUT has saved and released the card's commit lock when a
// device operation takes the device; the reconnect waits for it, then runs, and
// the PUT answers once it has.
func TestCardPolicyReconnectWaitsForDeviceManagementLock(t *testing.T) {
	previous := voWiFiStartWaitBudget
	voWiFiStartWaitBudget = 2 * time.Second
	defer func() { voWiFiStartWaitBudget = previous }()
	kinds := make(chan vowifihost.LifecycleCommandKind, 8)
	tc := newVoWiFiPatchTest(t, func(ctx context.Context, cmd vowifihost.LifecycleCommand) error {
		kinds <- cmd.Kind
		return nil
	})
	tc.w.Config.VoWiFiEnabled = true
	iccid := tc.store.policy.ICCID
	saved, resume := make(chan struct{}), make(chan struct{})
	tc.s.cardPolicySavedHook = func() {
		close(saved)
		<-resume
	}
	putDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		putDone <- tc.do(http.MethodPut, "/api/cards/"+iccid+"/policy", `{"vowifi_enabled":true,"vowifi_upstream_proxy_id":"direct"}`)
	}()
	waitAPISignal(t, saved, "card policy saved")
	if tc.pool.CardPolicyCommitHeldForTest(iccid) {
		t.Fatal("the PUT still holds the card's commit lock after its save")
	}

	release := tc.pool.AcquireManagedDeviceMutation("test-phone") // a device operation runs
	close(resume)
	for deadline := time.Now().Add(5 * time.Second); tc.pool.ManagedDeviceMutationRefsForTest("test-phone") < 2; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the reconnect did not wait for the device's management lock")
		}
	}
	select { // the reconnect now waits on the lock
	case kind := <-kinds:
		t.Errorf("a %v command ran while a device operation held the device", kind)
	default:
	}
	release()

	var rec *httptest.ResponseRecorder
	select {
	case rec = <-putDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the card policy PUT did not finish after the device operation")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT status=%d body=%s; want 200 once its reconnect returned", rec.Code, rec.Body.String())
	}
	select {
	case kind := <-kinds:
		if kind != vowifihost.LifecycleCommandRestart {
			t.Fatalf("command after the device operation = %v; want the reconnect", kind)
		}
	default:
		t.Fatal("the PUT answered without its reconnect having run")
	}
}

// As the reconnect endpoint: a card policy reconnect whose old task does not
// exit in time answers 409 VOWIFI_OLD_TASK_EXITING saying the policy is saved.
func TestCardPolicyReconnectReportsOldTaskThatDoesNotExit(t *testing.T) {
	defer device.SetVoWiFiStopWaitTimeoutForTest(100 * time.Millisecond)()
	previous := voWiFiStartWaitBudget
	defer func() { voWiFiStartWaitBudget = previous }()
	entered := make(chan struct{}, 4)
	release := make(chan struct{})
	defer close(release)
	tc := newVoWiFiPatchTest(t, stuckStart(entered, release))
	voWiFiStartWaitBudget = 100 * time.Millisecond
	if rec := tc.patch(`{"enabled":true,"mode":"wifi"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("enable status=%d body=%s", rec.Code, rec.Body.String())
	}
	waitAPISignal(t, entered, "enable run")
	voWiFiStartWaitBudget = 2 * time.Second // longer than the old task's exit wait

	rec := tc.do(http.MethodPut, "/api/cards/"+tc.store.policy.ICCID+"/policy", `{"vowifi_enabled":true,"vowifi_upstream_proxy_id":"direct"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "VOWIFI_OLD_TASK_EXITING") ||
		!strings.Contains(rec.Body.String(), "卡策略已保存") {
		t.Fatalf("status=%d body=%s; want 409 VOWIFI_OLD_TASK_EXITING saying the policy is saved", rec.Code, rec.Body.String())
	}
}

// Maintainer 12-02 problem 3 "过期快照不能在发送时附上新编号……需要覆盖重连开始帧、旧帧晚到和新任务完成":
// while a registered start runs, a snapshot from before it (the frame a start
// broadcasts as it begins, a queued old frame) or one claiming IMS readiness
// (an old instance still being torn down) is not shown under its task number;
// the start's own progress and errors are; once it returned no number is
// attached.
func TestAttachVoWiFiStartKeepsOldSnapshotsOffTheNewTask(t *testing.T) {
	pool := device.NewPool(&config.Config{})
	s := &Server{pool: pool}
	entered, _ := pendingStartHost(t, pool)
	before := time.Now()
	release := pool.AcquireManagedDeviceMutation("dev-1")
	task, err := pool.StartVoWiFiAsync(context.Background(), "dev-1", "test")
	release()
	if err != nil || task == nil {
		t.Fatalf("StartVoWiFiAsync = %v, %v", task, err)
	}
	waitAPISignal(t, entered, "enable run")

	old := s.attachVoWiFiStart(&voWiFiRuntimeDTO{DeviceID: "dev-1", Phase: "ims_ready", IMSReady: true, LastError: "old failure", UpdatedAt: before}, "dev-1")
	if old.Phase != "starting" || old.IMSReady || old.LastError != "" || !old.StartPending || old.TaskGeneration != task.Generation {
		t.Fatalf("old snapshot under the new start = %+v; want only starting with task %d", old, task.Generation)
	}
	// The old instance can still update after the start was registered.
	later := s.attachVoWiFiStart(&voWiFiRuntimeDTO{DeviceID: "dev-1", Phase: "ims_ready", IMSReady: true, UpdatedAt: time.Now()}, "dev-1")
	if later.Phase != "starting" || later.IMSReady || later.TaskGeneration != task.Generation {
		t.Fatalf("IMS readiness while the start runs = %+v; want only starting with task %d", later, task.Generation)
	}
	// The start's own attempts stay visible: a persistent failure shows why.
	own := s.attachVoWiFiStart(&voWiFiRuntimeDTO{sourceID: task.SourceID, DeviceID: "dev-1", Phase: "retrying", LastError: "IKE_AUTH rejected", UpdatedAt: time.Now()}, "dev-1")
	if own.Phase != "retrying" || own.LastError != "IKE_AUTH rejected" || own.TaskGeneration != task.Generation {
		t.Fatalf("the start's own retry = %+v; want it shown with task %d", own, task.Generation)
	}

	if err := pool.DisableVoWiFi("dev-1"); err != nil {
		t.Fatalf("DisableVoWiFi() = %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = pool.WaitVoWiFiStart(ctx, task)
	done := s.attachVoWiFiStart(&voWiFiRuntimeDTO{DeviceID: "dev-1", Phase: "ims_ready", IMSReady: true, UpdatedAt: before}, "dev-1")
	if done.StartPending || done.TaskGeneration != 0 || !done.IMSReady {
		t.Fatalf("snapshot after the start returned = %+v; want it unchanged, without a task number", done)
	}
}

// With a proxy change, MWI is re-detected only once the proxy reconnect
// returned: while it still connects the old runtime may record a backoff and
// the reconnect may yet fail, so the 202 says to re-detect again later.
func TestCardPolicyMWIRedetectWaitsForProxyReconnect(t *testing.T) {
	previous := voWiFiStartWaitBudget
	voWiFiStartWaitBudget = 100 * time.Millisecond
	defer func() { voWiFiStartWaitBudget = previous }()
	entered := make(chan struct{}, 4)
	tc := newVoWiFiPatchTest(t, func(ctx context.Context, cmd vowifihost.LifecycleCommand) error {
		if cmd.Kind != vowifihost.LifecycleCommandEnable && cmd.Kind != vowifihost.LifecycleCommandRestart {
			return nil
		}
		entered <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	})
	tc.w.Config.VoWiFiEnabled = true
	redetector := &cardPolicyMWIRedetectorStub{}
	tc.s.cardPolicyMWIRedetector = redetector

	rec := tc.do(http.MethodPut, "/api/cards/"+tc.store.policy.ICCID+"/policy", `{"vowifi_enabled":true,"vowifi_upstream_proxy_id":"direct","mwi_mode":"on"}`)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), "语音信箱") {
		t.Fatalf("status=%d body=%s; want 202 saying to re-detect MWI later", rec.Code, rec.Body.String())
	}
	if len(redetector.iccids) != 0 {
		t.Fatalf("MWI re-detected while the proxy reconnect was still connecting: %v", redetector.iccids)
	}
	if err := tc.pool.DisableVoWiFi("test-phone"); err != nil {
		t.Fatal(err)
	}
}

// A card policy reconnect that waited for the device lock checks the card
// again: a switch to another card meanwhile is not reconnected for this one.
func TestCardPolicyReconnectSkipsADeviceThatChangedCards(t *testing.T) {
	previous := voWiFiStartWaitBudget
	voWiFiStartWaitBudget = 100 * time.Millisecond
	defer func() { voWiFiStartWaitBudget = previous }()
	kinds := make(chan vowifihost.LifecycleCommandKind, 8)
	tc := newVoWiFiPatchTest(t, func(ctx context.Context, cmd vowifihost.LifecycleCommand) error {
		kinds <- cmd.Kind
		return nil
	})
	tc.w.Config.VoWiFiEnabled = true
	release := tc.pool.AcquireManagedDeviceMutation("test-phone")
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- tc.do(http.MethodPut, "/api/cards/"+tc.store.policy.ICCID+"/policy", `{"vowifi_enabled":true,"vowifi_upstream_proxy_id":"direct"}`)
	}()
	time.Sleep(100 * time.Millisecond) // the PUT waits for the device lock
	tc.w.BeginSIMIdentityTransition("8986019999999999999", "test_switch")
	release()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the PUT did not finish")
	}
	select {
	case kind := <-kinds:
		t.Fatalf("a %v ran for the card the device no longer holds", kind)
	case <-time.After(50 * time.Millisecond):
	}
}

// Maintainer 12-02 decision 3 "已经保存的情况则必须明确区分「设置已保存」和「运行时未应用」":
// turning VoWiFi off saves the policy first; when the stop then fails the
// answer says so, with a code the panels treat as saved.
func TestVoWiFiPatchDisableFailureSaysSettingsSaved(t *testing.T) {
	for _, c := range []struct {
		err    error
		status int
		code   string
		want   string
	}{
		{errors.New("teardown failed"), http.StatusInternalServerError, cardPolicySavedVoWiFiFailedCode, "设置已保存，VoWiFi 关闭失败，运行时未应用: "},
		// The runner exited and only a local resource is left: VoWiFi is off.
		{fmt.Errorf("remove tun: %w", runtimehost.ErrCleanupFailed), http.StatusInternalServerError, cardPolicySavedVoWiFiFailedCode, "设置已保存，VoWiFi 已停止，本地资源清理失败: "},
		// The old runner still holds the modem.
		{fmt.Errorf("stop: %w", runtimehost.ErrRunnerNotExited), http.StatusConflict, "VOWIFI_OLD_TASK_EXITING", "设置已保存，旧 VoWiFi 任务尚未退出"},
	} {
		tc := newVoWiFiPatchTest(t, func(ctx context.Context, cmd vowifihost.LifecycleCommand) error {
			if cmd.Kind == vowifihost.LifecycleCommandDisable {
				return c.err
			}
			return nil
		})
		tc.host.RuntimeStore().SetInstance("test-phone", &runtimehost.Instance{})
		tc.store.policy.VoWiFiEnabled = true

		rec := tc.patch(`{"enabled":false}`)
		if rec.Code != c.status || !strings.Contains(rec.Body.String(), c.code) || !strings.Contains(rec.Body.String(), c.want) {
			t.Fatalf("status=%d body=%s; want %d %s with %q", rec.Code, rec.Body.String(), c.status, c.code, c.want)
		}
		if tc.store.policy.VoWiFiEnabled {
			t.Fatal("the policy was not saved")
		}
	}
}
