package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/yibaiba/hideck/internal/automation"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/device"
)

type commitCheckingStore struct {
	cardPolicyStoreStub
	pool *device.Pool
	held []bool
}

func (s *commitCheckingStore) Get(iccid string) (db.CardPolicy, error) {
	s.held = append(s.held, s.pool.CardPolicyCommitHeldForTest(iccid))
	return s.cardPolicyStoreStub.Get(iccid)
}

func (s *commitCheckingStore) Upsert(policy db.CardPolicy) error {
	s.held = append(s.held, s.pool.CardPolicyCommitHeldForTest(policy.ICCID))
	return s.cardPolicyStoreStub.Upsert(policy)
}

// A card policy PUT reads, changes and saves the row under the card's commit
// lock: it cannot land between an effect's final revision check and its
// hardware command, nor write an older read over a newer save.
func TestPutCardPolicySavesUnderCardCommit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	openTestDB(t)
	pool := device.NewPool(&config.Config{})
	store := &commitCheckingStore{cardPolicyStoreStub: cardPolicyStoreStub{policy: db.DefaultCardPolicy("8986005")}, pool: pool}
	s := &Server{pool: pool, cardPolicies: store}
	r := gin.Default()
	r.PUT("/api/cards/:iccid/policy", s.handlePutCardPolicy)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/cards/8986005/policy", strings.NewReader(`{"airplane_enabled":false}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	if len(store.held) != 2 || !store.held[0] || !store.held[1] {
		t.Fatalf("commit held during the read and the save = %v; want [true true]", store.held)
	}
}

// The restore puts back only what the task set and still holds the task's
// value; a field the user saved during the task keeps the user's value.
func TestAutomaticTaskRestoreKeepsFieldsSavedDuringTask(t *testing.T) {
	openTestDB(t)
	const iccid = "8944101234567890123"
	before := db.DefaultCardPolicy(iccid) // airplane on, network off, VoWiFi off
	before.PhoneMode = "wifi"
	if err := db.UpsertCardPolicy(before); err != nil {
		t.Fatal(err)
	}
	written := before // a cellular task: airplane off for its run
	written.AirplaneEnabled, written.Source = false, "automatic_task"
	if err := db.UpsertCardPolicy(written); err != nil {
		t.Fatal(err)
	}
	during := written // the user enables VoWiFi and changes the phone mode meanwhile
	during.VoWiFiEnabled, during.PhoneMode, during.Source = true, "cellular", "user"
	if err := db.UpsertCardPolicy(during); err != nil {
		t.Fatal(err)
	}

	stored, err := restoreAutomaticTaskCardPolicy(nil, before, written)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetCardPolicy(iccid)
	if !got.AirplaneEnabled || !got.VoWiFiEnabled || got.PhoneMode != "cellular" || got.Source != "user" {
		t.Fatalf("restored = %+v; want airplane restored, the user's VoWiFi, phone mode and source kept", got)
	}
	if stored.Revision != got.Revision || stored.VoWiFiEnabled != got.VoWiFiEnabled {
		t.Fatalf("returned = %+v; want the stored policy %+v", stored, got)
	}
}

// The device switches (network, VoWiFi, flight) read and save the card policy
// under the card's commit lock as well.
func TestDeviceCardPolicyPatchSavesUnderCardCommit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	pool := device.NewPool(&config.Config{})
	w := &device.Worker{ID: "wwan-commit"}
	setNestedPrivateField(t, w, []string{"state", "Identity", "ICCID"}, "8986commit001")
	injectWorker(pool, w)
	store := &commitCheckingStore{cardPolicyStoreStub: cardPolicyStoreStub{policy: db.DefaultCardPolicy("8986commit001")}, pool: pool}
	s := &Server{pool: pool, cardPolicies: store}

	if _, applied, err := s.patchCardPolicyForDevice("wwan-commit", func(pol *db.CardPolicy) { pol.NetworkEnabled = true }); err != nil || !applied {
		t.Fatalf("applied=%v err=%v", applied, err)
	}
	if len(store.held) != 2 || !store.held[0] || !store.held[1] {
		t.Fatalf("commit held during the read and the save = %v; want [true true]", store.held)
	}
}

// The task's write starts from the latest saved policy, so a save made while
// the task waited (for its eSIM switch) is neither lost nor raised to an older
// state; the restore later puts back that latest policy.
func TestAutomaticTaskPolicyStartsFromLatestSave(t *testing.T) {
	openTestDB(t)
	const iccid = "8944101234567890124"
	if _, err := db.SaveCardPolicy(db.CardPolicy{ICCID: iccid, AirplaneEnabled: true, Source: "user"}); err != nil {
		t.Fatal(err)
	}
	// The user saves a number and MWI after the task first read the policy.
	if _, err := db.SaveCardPolicy(db.CardPolicy{ICCID: iccid, AirplaneEnabled: true, LocalPhoneOverride: "+447911123456", MWIMode: db.MWIModeOff, Source: "user"}); err != nil {
		t.Fatal(err)
	}

	before, written, err := saveAutomaticTaskCardPolicy(device.NewPool(&config.Config{}), iccid, automation.Task{TaskType: automation.TaskTypeSMS, Environment: automation.EnvironmentCellular})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetCardPolicy(iccid)
	if got.LocalPhoneOverride != "+447911123456" || got.MWIMode != db.MWIModeOff || got.AirplaneEnabled {
		t.Fatalf("stored = %+v; want the latest save with the task's airplane off", got)
	}
	if before.LocalPhoneOverride != "+447911123456" || before.Revision != 2 || written.Revision != 3 {
		t.Fatalf("before = %+v written = %+v; want before at revision 2, the task's write at 3", before, written)
	}
}
