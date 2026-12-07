package device

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/pcsc"
)

func TestPCSCRescanRemovesMissingPathInsteadOfFollowingName(t *testing.T) {
	cfg := config.DeviceConfig{ID: "old", DeviceBackend: "pcsc", PCSCUSBPath: "3-4", PCSCReaderName: "Reader 01 00"}
	p := NewPool(&config.Config{Devices: []config.DeviceConfig{cfg}})
	t.Cleanup(p.cancel)
	p.pcscService = pcsc.NewWithBackend(&pcscReaderStateBackend{readers: []pcsc.Reader{{
		Name: "Reader 01 00", USBPath: "5-6", CardPresent: true,
	}}})
	b := &closingPCSCDeviceBackend{workerStatusBackendStub: &workerStatusBackendStub{mode: backend.BackendPCSC}}
	p.workers[cfg.ID] = &Worker{ID: cfg.ID, Config: cfg, Backend: b, Pool: p, stop: make(chan struct{})}
	if err := p.reconcilePCSCReaders(rescanReconnectOptions{}, []config.DeviceConfig{cfg}, []config.DeviceConfig{cfg}); err != nil {
		t.Fatal(err)
	}
	if p.GetWorker(cfg.ID) != nil || !b.closed {
		t.Fatal("missing reader worker was retained because another USB reader reused its name")
	}
}

type blockedPCSCOpen struct {
	entered chan struct{}
	release chan struct{}
	opens   atomic.Int32
}

func (*blockedPCSCOpen) Readers(context.Context) ([]pcsc.Reader, error) {
	return []pcsc.Reader{{Name: "Reader A", USBPath: "1-2", CardPresent: true}}, nil
}

func (b *blockedPCSCOpen) Open(context.Context, pcsc.Selector) (pcsc.Card, error) {
	if b.opens.Add(1) == 1 {
		close(b.entered)
		<-b.release
	}
	return nil, pcsc.ErrNoCard
}

func TestPCSCConcurrentStartsReserveTheResolvedReader(t *testing.T) {
	p := NewPool(&config.Config{})
	t.Cleanup(p.cancel)
	b := &blockedPCSCOpen{entered: make(chan struct{}), release: make(chan struct{})}
	p.pcscService = pcsc.NewWithBackend(b)
	first := config.DeviceConfig{ID: "a", DeviceBackend: "pcsc", PCSCReaderName: "Reader A"}
	second := config.DeviceConfig{ID: "b", DeviceBackend: "pcsc", PCSCUSBPath: "1-2"}
	done := make(chan error, 1)
	go func() { _, err := p.AddWorkerFromConfig(first); done <- err }()
	waitSignal(t, b.entered, "first reader identity transaction")
	other := make(chan error, 1)
	go func() { _, err := p.AddWorkerFromConfig(second); other <- err }()
	var conflict error
	select {
	case conflict = <-other:
	case <-time.After(2 * time.Second):
		close(b.release)
		t.Fatal("second startup reached the occupied reader instead of rejecting its claim")
	}
	close(b.release)
	if conflict == nil || b.opens.Load() != 1 {
		t.Fatalf("reader was not reserved before identity I/O: err=%v opens=%d", conflict, b.opens.Load())
	}
	if !errors.Is(<-done, pcsc.ErrNoCard) {
		t.Fatal("first startup did not expose its card-open error")
	}
	if _, err := p.AddWorkerFromConfig(second); !errors.Is(err, pcsc.ErrNoCard) {
		t.Fatalf("failed startup leaked a reader claim: %v", err)
	}
}

func TestPCSCClaimSurvivesUnregistrationUntilBackendClose(t *testing.T) {
	p := NewPool(&config.Config{})
	t.Cleanup(p.cancel)
	reader := pcsc.Reader{Name: "Reader A", USBPath: "1-2", CardPresent: true}
	selection := pcscReaderSelection{reader: reader, readers: []pcsc.Reader{reader}}
	cfg := bindPCSCReader(config.DeviceConfig{ID: "old"}, reader)
	b, err := newPCSCDeviceBackend(pcsc.NewWithBackend(&pcscReaderStateBackend{}), reader.Selector(), "")
	if err != nil {
		t.Fatal(err)
	}
	w := newPCSCWorker(p, cfg, b.service, b)
	b.onClosed = func() { p.releasePCSCReader(w) }
	if err := p.registerWorkerStartingChecked(w, func() error { return p.claimPCSCReaderLocked(w, selection) }); err != nil {
		t.Fatal(err)
	}
	p.removeWorkerRegistrationIfCurrent(w)
	next := &Worker{ID: "next", Config: bindPCSCReader(config.DeviceConfig{ID: "next"}, reader)}
	registerNext := func() error {
		return p.registerWorkerStartingChecked(next, func() error { return p.claimPCSCReaderLocked(next, selection) })
	}
	if err := registerNext(); !errors.Is(err, ErrPCSCReaderInUse) {
		t.Fatalf("closing backend lost its claim: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if err := registerNext(); err != nil {
		t.Fatalf("closed backend retained its claim: %v", err)
	}
	p.releasePCSCReader(w)
	if _, ok := p.pcscReaderClaims[next]; !ok {
		t.Fatal("late old-worker cleanup removed the replacement's claim")
	}
}

func TestPCSCClaimsDistinguishSlotsOnOneUSBReader(t *testing.T) {
	p := NewPool(&config.Config{})
	t.Cleanup(p.cancel)
	readers := []pcsc.Reader{{Name: "Reader 00 00", USBPath: "1-2"}, {Name: "Reader 00 01", USBPath: "1-2"}}
	for _, reader := range readers {
		w := &Worker{ID: reader.Name, Config: bindPCSCReader(config.DeviceConfig{ID: reader.Name}, reader)}
		selection := pcscReaderSelection{reader: reader, readers: readers}
		if err := p.registerWorkerStartingChecked(w, func() error { return p.claimPCSCReaderLocked(w, selection) }); err != nil {
			t.Fatalf("distinct slot rejected: %v", err)
		}
	}
}
