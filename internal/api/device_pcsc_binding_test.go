package api

import (
	"testing"

	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/pcsc"
)

func TestPCSCDiscoveryDoesNotClaimReaderByStaleName(t *testing.T) {
	readers := []pcsc.Reader{{Name: "Reader 01 00", USBPath: "5-6", CardPresent: true}}
	managed := []config.DeviceConfig{{ID: "offline", DeviceBackend: "pcsc", PCSCUSBPath: "3-4", PCSCReaderName: "Reader 01 00"}}
	got := buildDiscoveredPCSCDevices(readers, managed)
	if len(got) != 1 || got[0].Configured {
		t.Fatalf("stale name claimed a different USB reader: %+v", got)
	}
}

func TestPCSCConfigBindingsIgnoreStaleNamesAcrossUSBPaths(t *testing.T) {
	old := config.DeviceConfig{ID: "old", DeviceBackend: "pcsc", PCSCUSBPath: "3-4", PCSCReaderName: "Reader 01 00", ControlDevice: "Reader 01 00", USBPath: "3-4"}
	newReader := config.DeviceConfig{ID: "new", DeviceBackend: "pcsc", PCSCUSBPath: "5-6", PCSCReaderName: "Reader 01 00", ControlDevice: "Reader 01 00", USBPath: "5-6"}
	if conflict := detectDeviceBindingConflictInList(newReader, "", []config.DeviceConfig{old}); conflict != nil {
		t.Fatalf("different explicit USB reader rejected by an old name: %v", conflict)
	}
	newReader.PCSCUSBPath = old.PCSCUSBPath
	if conflict := detectDeviceBindingConflictInList(newReader, "", []config.DeviceConfig{old}); conflict == nil {
		t.Fatal("same reader binding was allowed twice")
	}
}

func TestPCSCDiscoveryKeepsSlotsDistinct(t *testing.T) {
	readers := []pcsc.Reader{{Name: "Reader 00 00", USBPath: "1-2"}, {Name: "Reader 00 01", USBPath: "1-2"}}
	managed := []config.DeviceConfig{{ID: "slot-1", DeviceBackend: "pcsc", PCSCUSBPath: "1-2", PCSCReaderName: "Reader 00 01"}}
	got := buildDiscoveredPCSCDevices(readers, managed)
	if got[0].Configured || got[1].ConfiguredID != "slot-1" {
		t.Fatalf("slot ownership was collapsed to the USB port: %+v", got)
	}
	if got[0].DiscoveryKey == got[1].DiscoveryKey {
		t.Fatal("different slots have the same discovery key")
	}
}
