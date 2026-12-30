package api

import (
	"context"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/device"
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

func TestPCSCDiscoveryOffersStablePathAndRecognizesBothForms(t *testing.T) {
	const stable = "0000:00:14.0/usb2/4"
	readers := []pcsc.Reader{{Name: "Reader 00 00", USBPath: "4-4", StableUSBPath: stable, CardPresent: true}}
	for _, path := range []string{stable, "4-4"} {
		managed := []config.DeviceConfig{{ID: "a", DeviceBackend: "pcsc", PCSCUSBPath: path, PCSCReaderName: "Reader 02 00"}}
		got := buildDiscoveredPCSCDevices(readers, managed)
		if len(got) != 1 || got[0].ConfiguredID != "a" || got[0].USBPath != "4-4" || got[0].StableUSBPath != stable {
			t.Fatalf("pcsc_usb_path=%s: %+v", path, got)
		}
	}
}

func TestPCSCOnlyDiscoveryReadsCardsAndSkipsModems(t *testing.T) {
	const knownICCID, newICCID = "8900000000000001111", "8900000000000003333"
	gin.SetMode(gin.TestMode)
	initDeviceMgmtPhoneTestDB(t)
	path := writeDeviceMgmtDiscoveryConfig(t, `
server:
  port: ":7575"
devices: []
`)
	if err := config.InitGlobalManager(path); err != nil {
		t.Fatal(err)
	}
	if err := db.DB.Create(&db.SIMSubscription{IMSI: "001010000000001", CurrentICCID: knownICCID, PhoneNumber: "+15550001234"}).Error; err != nil {
		t.Fatal(err)
	}
	restoreDiscoveryStubs(t)
	modemScans := 0
	discoverQMIForMgmtFn = func() ([]device.QMIDevice, error) { modemScans++; return nil, nil }
	discoverCompatibleModemsFromQMIFn = func([]device.QMIDevice) ([]device.CompatibleModem, error) { return nil, nil }
	discoverPCSCReadersForMgmtFn = func(context.Context) ([]pcsc.Reader, error) {
		return []pcsc.Reader{
			{Name: "Empty", USBPath: "1-3"},
			{Name: "Known", USBPath: "1-1", StableUSBPath: "0000:00:14.0/usb2/1", CardPresent: true},
			{Name: "New", USBPath: "1-4", CardPresent: true},
			{Name: "Broken", USBPath: "1-5", CardPresent: true},
		}, nil
	}
	var reads atomic.Int32
	previous := readPCSCCardForMgmtFn
	t.Cleanup(func() { readPCSCCardForMgmtFn = previous })
	readPCSCCardForMgmtFn = func(_ *device.Pool, _ context.Context, reader pcsc.Reader, _ []pcsc.Reader) (pcsc.Identity, error) {
		reads.Add(1)
		switch reader {
		case pcsc.Reader{Name: "Known", USBPath: "1-1", StableUSBPath: "0000:00:14.0/usb2/1", CardPresent: true}:
			return pcsc.Identity{ICCID: knownICCID, SPN: "Operator A"}, nil
		case pcsc.Reader{Name: "New", USBPath: "1-4", CardPresent: true}:
			return pcsc.Identity{ICCID: newICCID}, pcsc.ErrUSIMUnavailable
		}
		return pcsc.Identity{}, pcsc.ErrNoCard
	}
	srv := &Server{pool: device.NewPool(&config.Config{}), configPath: path}

	if got := requestDiscoveredDevices(t, srv).Devices; len(got) != 4 || reads.Load() != 0 || modemScans != 1 {
		t.Fatalf("ordinary discovery: %d devices, %d card reads, %d modem scans", len(got), reads.Load(), modemScans)
	}
	got := map[string][3]string{}
	for _, reader := range requestDiscoveredDevicesWithQuery(t, srv, "?pcsc_only=1").Devices {
		got[reader.ReaderName] = [3]string{reader.CardOperator, reader.PhoneTail, reader.ICCIDTail}
	}
	want := map[string][3]string{"Empty": {}, "Known": {"Operator A", "1234", "1111"}, "New": {"", "", "3333"}, "Broken": {}}
	if !reflect.DeepEqual(got, want) || reads.Load() != 3 || modemScans != 1 {
		t.Fatalf("cards = %v, want %v; %d card reads, %d modem scans", got, want, reads.Load(), modemScans)
	}

	discoverPCSCReadersForMgmtFn = func(context.Context) ([]pcsc.Reader, error) {
		return []pcsc.Reader{{Name: "Partial", USBPath: "1-1", CardPresent: true}}, context.Canceled
	}
	if got := requestDiscoveredDevicesWithQuery(t, srv, "?pcsc_only=1"); got.Devices == nil || len(got.Devices) != 0 || got.PCSCError == "" || reads.Load() != 3 {
		t.Fatalf("failed scan: devices=%v error=%q card reads=%d", got.Devices, got.PCSCError, reads.Load())
	}
}

func TestPCSCDiscoveryMasksFormattedNumbers(t *testing.T) {
	for value, want := range map[string]string{"": "", "未知": "", "+44 1234 56-78": "5678", "8901234567890001234": "1234"} {
		if got := lastFour(value); got != want {
			t.Fatalf("lastFour(%q)=%q, want %q", value, got, want)
		}
	}
}
