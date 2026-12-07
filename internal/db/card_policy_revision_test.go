package db

import "testing"

// Creating the default row never overwrites a row saved in the meantime.
func TestDefaultCardPolicyDoesNotOverwriteSavedRow(t *testing.T) {
	openTestDB(t)
	const iccid = "8986001111111111113"
	if err := UpsertCardPolicy(CardPolicy{ICCID: iccid, NetworkEnabled: true, Source: "user"}); err != nil {
		t.Fatal(err)
	}
	if err := createDefaultCardPolicyIfAbsent(iccid); err != nil {
		t.Fatal(err)
	}
	got, _ := GetCardPolicy(iccid)
	if !got.NetworkEnabled || got.Source != "user" {
		t.Fatalf("stored = %+v; the saved row must stay", got)
	}
}
