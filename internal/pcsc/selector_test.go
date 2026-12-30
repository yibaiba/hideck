package pcsc

import (
	"errors"
	"strings"
	"testing"
)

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

func TestReaderSelectionAcceptsStablePathOnlyAsAWhole(t *testing.T) {
	readers := []Reader{
		{Name: "Reader 00 00", USBPath: "4-4", StableUSBPath: "0000:00:14.0/usb2/4"},
		{Name: "Reader 01 00", USBPath: "4-6", StableUSBPath: "0000:00:14.0/usb2/6"},
	}
	for _, path := range []string{"4-6", "0000:00:14.0/usb2/6"} {
		got, ok := MatchReader(readers, Selector{USBPath: path, ReaderName: "Reader 00 00"})
		if !ok || got.USBPath != "4-6" {
			t.Fatalf("%s selected %+v, %v", path, got, ok)
		}
	}
	for _, path := range []string{"5-4", "0000:03:00.0/usb2/4", "0000:00:14.0/usb3/4"} {
		if got, ok := MatchReader(readers, Selector{USBPath: path, ReaderName: "Reader 00 00"}); ok {
			t.Fatalf("%s was guessed from its port number: %+v", path, got)
		}
	}
}

func TestReaderNotFoundErrorShowsBindingAndConnectedReaders(t *testing.T) {
	err := NotFoundError([]Reader{
		{Name: "Reader 00 00", USBPath: "4-4", StableUSBPath: "0000:00:14.0/usb2/4"},
		{Name: "Reader 01 00", USBPath: "pcsc:Reader 01 00", PathError: "SCardGetAttrib(CHANNEL_ID) result=0x80100022 length=8"},
	}, Selector{USBPath: "5-4", ReaderName: "Reader 02 00"})
	if !errors.Is(err, ErrReaderNotFound) {
		t.Fatalf("error lost its identity: %v", err)
	}
	for _, want := range []string{`"5-4"`, `"Reader 02 00"`, `"4-4"`, `"0000:00:14.0/usb2/4"`, "0x80100022"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error does not mention %s: %v", want, err)
		}
	}
}
