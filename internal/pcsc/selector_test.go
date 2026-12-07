package pcsc

import "testing"

func TestReaderSelectionKeepsExplicitUSBIdentity(t *testing.T) {
	readers := []Reader{
		{Name: "Reader 00 00", USBPath: "5-4"},
		{Name: "Reader 01 00", USBPath: "5-6"},
	}
	if got, ok := MatchReader(readers, Selector{USBPath: "3-4", ReaderName: "Reader 01 00"}); ok {
		t.Fatalf("missing USB path rebound to another reader: %+v", got)
	}
	got, ok := MatchReader(readers, Selector{USBPath: "5-4", ReaderName: "Reader 01 00"})
	if !ok || got.Name != "Reader 00 00" {
		t.Fatalf("reader renumbering lost the USB identity: %+v, %v", got, ok)
	}
	got, ok = MatchReader(readers, Selector{USBPath: "pcsc:Reader 01 00", ReaderName: "Reader 01 00"})
	if !ok || got.USBPath != "5-6" {
		t.Fatalf("name-only placeholder selection failed: %+v, %v", got, ok)
	}
}

func TestReaderSelectionDisambiguatesSlotsWithinUSBPath(t *testing.T) {
	readers := []Reader{
		{Name: "Other 00 01", USBPath: "1-3"},
		{Name: "Reader 00 00", USBPath: "1-2"},
		{Name: "Reader 00 01", USBPath: "1-2"},
	}
	got, ok := MatchReader(readers, Selector{USBPath: "1-2", ReaderName: "Reader 00 01"})
	if !ok || got.Name != "Reader 00 01" {
		t.Fatalf("wrong slot selected: %+v, %v", got, ok)
	}
	for _, selector := range []Selector{
		{USBPath: "1-2"},
		{USBPath: "1-2", ReaderName: "Other 00 01"},
	} {
		if got, ok := MatchReader(readers, selector); ok {
			t.Fatalf("ambiguous or foreign slot selected: %+v", got)
		}
	}
}
