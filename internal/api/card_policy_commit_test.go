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

// putCardPolicyForTest saves body through the card policy PUT, as the panel does.
func putCardPolicyForTest(t *testing.T, s *Server, iccid, body string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.PUT("/api/cards/:iccid/policy", s.handlePutCardPolicy)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/cards/"+iccid+"/policy", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT %s: code=%d body=%s", body, w.Code, w.Body.String())
	}
}

// startCellularTaskForTest stores before, then saves a cellular SMS task's
// policy over it the way the task does: airplane, VoWiFi and data off.
func startCellularTaskForTest(t *testing.T, pool *device.Pool, before db.CardPolicy) (db.CardPolicy, db.CardPolicy, *device.CardPolicyFieldClaim) {
	t.Helper()
	if _, err := db.SaveCardPolicy(before); err != nil {
		t.Fatal(err)
	}
	read, written, claim, err := saveAutomaticTaskCardPolicy(pool, before.ICCID, automation.Task{TaskType: automation.TaskTypeSMS, Environment: automation.EnvironmentCellular})
	if err != nil {
		t.Fatal(err)
	}
	if written.AirplaneEnabled || written.VoWiFiEnabled || written.NetworkEnabled || claim == nil {
		t.Fatalf("task wrote %+v claim=%v; want airplane, VoWiFi and data off, claimed", written, claim)
	}
	return read, written, claim
}

// The restore puts back the fields the task still holds; a field the user saved
// during the task keeps the user's value, and so do fields the task never held.
func TestAutomaticTaskRestoreKeepsFieldsSavedDuringTask(t *testing.T) {
	openTestDB(t)
	const iccid = "8986001234567890121"
	pool := device.NewPool(&config.Config{})
	s := &Server{pool: pool}
	before, written, claim := startCellularTaskForTest(t, pool, db.CardPolicy{ICCID: iccid, AirplaneEnabled: true, PhoneMode: "wifi", Source: "user"})
	putCardPolicyForTest(t, s, iccid, `{"vowifi_enabled":true,"phone_mode":"cellular"}`)

	stored, err := restoreAutomaticTaskCardPolicy(pool, before, written, claim)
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

// hideck#132 review: a user save of the value the task holds is the user's,
// told apart by who saved the field, not by its value. WiFi calling in flight
// mode before the task, so the restore turning VoWiFi back on shows it ran.
func TestAutomaticTaskRestoreTellsUserSavesFromTaskValues(t *testing.T) {
	const iccid = "8986001234567890122"
	original := db.CardPolicy{ICCID: iccid, AirplaneEnabled: true, VoWiFiEnabled: true, PhoneMode: "wifi", Source: "user"}
	cases := []struct {
		name         string
		during       func(t *testing.T, s *Server, pool *device.Pool)
		wantAirplane bool
		wantVoWiFi   bool // true only when the restore ran
	}{
		{
			name: "user saves the task's airplane off",
			during: func(t *testing.T, s *Server, _ *device.Pool) {
				putCardPolicyForTest(t, s, iccid, `{"airplane_enabled":false}`)
			},
			wantAirplane: false, wantVoWiFi: true, // VoWiFi is still the task's
		},
		{
			name: "user turns airplane on, then back off",
			during: func(t *testing.T, s *Server, _ *device.Pool) {
				putCardPolicyForTest(t, s, iccid, `{"airplane_enabled":true}`)
				putCardPolicyForTest(t, s, iccid, `{"airplane_enabled":false}`)
			},
			wantAirplane: false, wantVoWiFi: true,
		},
		{
			name: "user saves only a number",
			during: func(t *testing.T, s *Server, _ *device.Pool) {
				putCardPolicyForTest(t, s, iccid, `{"local_phone_override":"+447911123456"}`)
			},
			wantAirplane: true, wantVoWiFi: true,
		},
		{
			name: "device flight switch saves the task's airplane off",
			during: func(t *testing.T, s *Server, _ *device.Pool) {
				if _, _, err := s.patchCardPolicyFieldsForDevice("wwan-restore", func(p *db.CardPolicy) ([]string, error) {
					return applyAirplaneToCardPolicy(p, false), nil
				}); err != nil {
					t.Fatal(err)
				}
			},
			wantAirplane: false, wantVoWiFi: true,
		},
		{
			name: "a save that does not report its fields",
			during: func(t *testing.T, _ *Server, pool *device.Pool) {
				if err := pool.WithCardPolicyCommit(iccid, func() error {
					cur, err := db.GetCardPolicy(iccid)
					if err != nil {
						return err
					}
					cur.Source = "user"
					_, err = db.SaveCardPolicy(cur)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			},
			wantAirplane: false, wantVoWiFi: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			openTestDB(t)
			pool := device.NewPool(&config.Config{})
			w := &device.Worker{ID: "wwan-restore"}
			setNestedPrivateField(t, w, []string{"state", "Identity", "ICCID"}, iccid)
			injectWorker(pool, w)
			s := &Server{pool: pool}
			before, written, claim := startCellularTaskForTest(t, pool, original)
			tc.during(t, s, pool)
			userSaved, _ := db.GetCardPolicy(iccid)

			if _, err := restoreAutomaticTaskCardPolicy(pool, before, written, claim); err != nil {
				t.Fatal(err)
			}
			got, _ := db.GetCardPolicy(iccid)
			if got.AirplaneEnabled != tc.wantAirplane || got.VoWiFiEnabled != tc.wantVoWiFi {
				t.Fatalf("airplane=%v VoWiFi=%v; want %v %v (stored %+v)", got.AirplaneEnabled, got.VoWiFiEnabled, tc.wantAirplane, tc.wantVoWiFi, got)
			}
			if wrote := got.Revision != userSaved.Revision; wrote != tc.wantVoWiFi {
				t.Fatalf("restore wrote a revision = %v; want %v", wrote, tc.wantVoWiFi)
			}
			if got.LocalPhoneOverride != userSaved.LocalPhoneOverride || got.Source != userSaved.Source {
				t.Fatalf("stored = %+v; want the number and source the user saved, %+v", got, userSaved)
			}
		})
	}
}

// A device switch reports every field it sets, also one it sets to the task's
// value: turning data on writes airplane off along with it, and the restore
// must not turn airplane back on under the data the user just enabled.
func TestAutomaticTaskRestoreKeepsLinkedFieldOfDeviceSwitch(t *testing.T) {
	openTestDB(t)
	const iccid = "8986001234567890123"
	pool := device.NewPool(&config.Config{})
	w := &device.Worker{ID: "wwan-linked"}
	setNestedPrivateField(t, w, []string{"state", "Identity", "ICCID"}, iccid)
	injectWorker(pool, w)
	s := &Server{pool: pool}
	before, written, claim := startCellularTaskForTest(t, pool,
		db.CardPolicy{ICCID: iccid, AirplaneEnabled: true, VoWiFiEnabled: true, PhoneMode: "cellular", Source: "user"})

	if _, _, err := s.patchCardPolicyFieldsForDevice("wwan-linked", func(p *db.CardPolicy) ([]string, error) {
		return applyNetworkEnableToCardPolicy(p), nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := restoreAutomaticTaskCardPolicy(pool, before, written, claim); err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetCardPolicy(iccid)
	if got.AirplaneEnabled || !got.NetworkEnabled {
		t.Fatalf("airplane=%v data=%v; want the data the user enabled, airplane off with it", got.AirplaneEnabled, got.NetworkEnabled)
	}
	if !got.VoWiFiEnabled {
		t.Fatal("VoWiFi off; want the task's VoWiFi restored, showing the restore ran")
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

	before, written, _, err := saveAutomaticTaskCardPolicy(device.NewPool(&config.Config{}), iccid, automation.Task{TaskType: automation.TaskTypeSMS, Environment: automation.EnvironmentCellular})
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
