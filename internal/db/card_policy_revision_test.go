package db

import "testing"

// Every save advances the card's revision in the same write.
func TestSaveCardPolicyAdvancesRevision(t *testing.T) {
	openTestDB(t)
	const iccid = "8986001111111111111"
	first, err := SaveCardPolicy(CardPolicy{ICCID: iccid, Source: "user"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := SaveCardPolicy(CardPolicy{ICCID: iccid, NetworkEnabled: true, Source: "user"})
	if err != nil {
		t.Fatal(err)
	}
	if first != 1 || second != 2 {
		t.Fatalf("revisions = %d, %d; want 1, 2", first, second)
	}
	got, err := GetCardPolicy(iccid)
	if err != nil {
		t.Fatal(err)
	}
	if got.Revision != 2 || !got.NetworkEnabled {
		t.Fatalf("stored = %+v; want revision 2 with the second save", got)
	}
}

// A conditional save writes only over the revision it read; a newer save wins
// and its fields stay.
func TestSaveCardPolicyIfRevisionRejectsStaleWrite(t *testing.T) {
	openTestDB(t)
	const iccid = "8986001111111111112"
	read, err := SaveCardPolicy(CardPolicy{ICCID: iccid, Source: "automatic_task"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SaveCardPolicy(CardPolicy{ICCID: iccid, AirplaneEnabled: true, Source: "user"}); err != nil {
		t.Fatal(err)
	}

	rev, ok, err := SaveCardPolicyIfRevision(CardPolicy{ICCID: iccid, NetworkEnabled: true, Source: "automatic_task"}, read)
	if err != nil {
		t.Fatal(err)
	}
	if ok || rev != 2 {
		t.Fatalf("stale conditional save = (%d, %v); want refused at revision 2", rev, ok)
	}
	got, _ := GetCardPolicy(iccid)
	if got.NetworkEnabled || !got.AirplaneEnabled || got.Source != "user" || got.Revision != 2 {
		t.Fatalf("stored = %+v; the newer save must stay", got)
	}

	rev, ok, err = SaveCardPolicyIfRevision(CardPolicy{ICCID: iccid, NetworkEnabled: true, Source: "automatic_task"}, 2)
	if err != nil || !ok || rev != 3 {
		t.Fatalf("current conditional save = (%d, %v, %v); want revision 3", rev, ok, err)
	}
}

// Creating the default row never overwrites a row saved in the meantime.
func TestDefaultCardPolicyDoesNotOverwriteSavedRow(t *testing.T) {
	openTestDB(t)
	const iccid = "8986001111111111113"
	if _, err := SaveCardPolicy(CardPolicy{ICCID: iccid, NetworkEnabled: true, Source: "user"}); err != nil {
		t.Fatal(err)
	}
	if err := createDefaultCardPolicyIfAbsent(iccid); err != nil {
		t.Fatal(err)
	}
	got, _ := GetCardPolicy(iccid)
	if !got.NetworkEnabled || got.Source != "user" || got.Revision != 1 {
		t.Fatalf("stored = %+v; the saved row must stay", got)
	}
}

// Merging aliased rows produces a revision newer than every merged one, so a
// decision made on any of them is seen as stale.
func TestMergedCardPolicyRevisionIsNewer(t *testing.T) {
	openTestDB(t)
	const canonical, alias = "8986001111111111114", "8986001111111111114F"
	for i := 0; i < 3; i++ {
		if _, err := SaveCardPolicy(CardPolicy{ICCID: canonical, Source: "user"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := DB.Create(&CardPolicy{ICCID: alias + "X", Revision: 5, Source: "auto"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := mergeAliasedCardPolicies(DB, map[string]string{alias + "X": canonical}); err != nil {
		t.Fatal(err)
	}
	got, err := GetCardPolicy(canonical)
	if err != nil {
		t.Fatal(err)
	}
	if got.Revision != 6 {
		t.Fatalf("merged revision = %d; want 6", got.Revision)
	}
}

// A row deleted and created again gets a revision above every row still in the
// table, here above the old row's while another row holds a newer one.
func TestRecreatedCardPolicyDoesNotReuseRevision(t *testing.T) {
	openTestDB(t)
	const iccid, other = "8986001111111111115", "8986001111111111116"
	old, err := SaveCardPolicy(CardPolicy{ICCID: iccid, Source: "user"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SaveCardPolicy(CardPolicy{ICCID: other, Source: "user"}); err != nil {
		t.Fatal(err)
	}
	if err := DB.Where("iccid = ?", iccid).Delete(&CardPolicy{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := createDefaultCardPolicyIfAbsent(iccid); err != nil {
		t.Fatal(err)
	}
	got, _ := GetCardPolicy(iccid)
	if got.Revision == old || got.Revision <= 2 {
		t.Fatalf("recreated revision = %d; want above every earlier one (old %d)", got.Revision, old)
	}
}
