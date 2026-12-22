package device

import (
	"strings"
	"testing"

	"github.com/iniwex5/vowifi-go/runtimehost/identity"
	"github.com/yibaiba/hideck/internal/esim"
	"github.com/yibaiba/hideck/internal/modem"
)

func TestRedPocketSelectsHostTemplate(t *testing.T) {
	for _, tc := range []struct{ issuer, mnc, network, preset string }{
		{"8901410", "410", "GSMA", "LycaMobile_310410"},
		{"8901280", "280", "GSMA", "att_310280"},
		{"8901240", "240", "GSMT", "T-Mobile_240"},
		{"8901260", "260", "GSMT", "T-Mobile_260"},
	} {
		t.Run(tc.mnc, func(t *testing.T) {
			w := &Worker{ID: "test", Backend: &workerStatusBackendStub{nativeMCC: "310", nativeMNC: tc.mnc[:2]}}
			status := modem.DeviceStatus{IMSI: "310" + tc.mnc + "123456789", ICCID: tc.issuer + "123456789012F", NativeSPN: "RedPocket Mobile"}
			mcc, mnc, source := resolveVoWiFiProfileMCCMNC(t.Context(), w, status, status.IMSI, "test")
			if mcc != "310" || mnc != tc.mnc || source != "red_pocket_"+strings.ToLower(tc.network) {
				t.Fatalf("got %s/%s via %s", mcc, mnc, source)
			}
			prepared, err := identity.PrepareStart(identity.PrepareStartInput{
				DeviceID: w.ID, Profile: identity.Profile{ICCID: status.ICCID, IMSI: status.IMSI, MCC: mcc, MNC: mnc},
				IdentityProvider: vowifiIdentityTestModem{identity: identity.Identity{
					IMSI: status.IMSI, IMPI: "test@ims.example.org", IMPU: []string{"sip:test@ims.example.org"}, Domain: "ims.example.org",
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if prepared.EffectiveCarrier.PresetID != tc.preset || prepared.EPDGAddr == "" {
				t.Fatalf("preset=%q epdg=%q", prepared.EffectiveCarrier.PresetID, prepared.EPDGAddr)
			}
		})
	}
}

func TestRedPocketRequiresBrandAndMatchingHomeNetwork(t *testing.T) {
	w := &Worker{EsimMgr: &esim.Manager{}}
	const iccid = "8901260123456789012"
	setEsimOverviewCacheForTest(t, w.EsimMgr, &esim.EsimOverview{Profiles: []esim.EUICCProfiles{{Profiles: []esim.ProfileItem{{ICCID: iccid, Name: "Red Pocket GSMT"}}}}})
	if got := w.RedPocketVoWiFiTemplate(modem.DeviceStatus{ICCID: iccid + "F", IMSI: "310260123456789"}); got.Network != "GSMT" {
		t.Fatalf("eSIM match=%+v", got)
	}
	for _, status := range []modem.DeviceStatus{
		{NativeSPN: "T-Mobile", ICCID: "8901260123456789013", IMSI: "310260123456789"},
		{NativeSPN: "Red Pocket", ICCID: iccid, IMSI: "310410123456789"},
		{NativeSPN: "Red Pocket", ICCID: "8914801234567890123", IMSI: "311480123456789"},
		{NativeSPN: "Red Pocket GSMA", ICCID: iccid, IMSI: "310260123456789"},
		{NativeSPN: "Red Pocket", ICCID: "8901260x", IMSI: "310260123456789"},
	} {
		if got := w.RedPocketVoWiFiTemplate(status); got.Network != "" {
			t.Errorf("unexpected match %+v", got)
		}
	}
}
