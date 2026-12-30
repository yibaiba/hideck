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

func TestPCSCStableBindingRecoversAfterBusRenumbering(t *testing.T) {
	cfg := config.DeviceConfig{ID: "a", DeviceBackend: "pcsc", PCSCUSBPath: "0000:00:14.0/usb2/4", PCSCReaderName: "Reader 02 00"}
	before := pcsc.Reader{Name: "Reader 02 00", USBPath: "5-4", StableUSBPath: cfg.PCSCUSBPath, CardPresent: true}
	after := pcsc.Reader{Name: "Reader 00 00", USBPath: "4-4", StableUSBPath: cfg.PCSCUSBPath, CardPresent: true}
	running := pcscSelector(bindPCSCReader(cfg, before))
	service := pcsc.NewWithBackend(&pcscReaderStateBackend{readers: []pcsc.Reader{after}})
	for name, selector := range map[string]pcsc.Selector{"configured": pcscSelector(cfg), "running": running} {
		selection, err := resolvePCSCReader(context.Background(), service, selector)
		if err != nil || selection.reader != after {
			t.Fatalf("%s binding lost its reader: %+v, %v", name, selection.reader, err)
		}
	}
	old := pcsc.Selector{USBPath: "5-4", ReaderName: "Reader 02 00"}
	if _, err := resolvePCSCReader(context.Background(), service, old); !errors.Is(err, pcsc.ErrReaderNotFound) {
		t.Fatalf("stale bus number was rebound by guessing: %v", err)
	}
}

func TestPCSCClaimsTreatBothPathFormsAsOneReader(t *testing.T) {
	const stable = "0000:00:14.0/usb2/4"
	single := []pcsc.Reader{{Name: "Reader 00 00", USBPath: "5-4", StableUSBPath: stable}}
	renamedSlots := []pcsc.Reader{{Name: "New 00 00", USBPath: "5-4", StableUSBPath: stable}, {Name: "New 00 01", USBPath: "5-4", StableUSBPath: stable}}
	for name, readers := range map[string][]pcsc.Reader{"single": single, "renamed slots": renamedSlots} {
		for _, paths := range [][2]string{{stable, "5-4"}, {"5-4", stable}} {
			p := NewPool(&config.Config{})
			t.Cleanup(p.cancel)
			owner := &Worker{ID: "owner", Config: config.DeviceConfig{ID: "owner", DeviceBackend: "pcsc", PCSCUSBPath: paths[0], PCSCReaderName: "Reader 00 00"}}
			p.workers[owner.ID] = owner
			next := &Worker{ID: "next", Config: bindPCSCReader(config.DeviceConfig{ID: "next", PCSCUSBPath: paths[1]}, readers[0])}
			err := p.registerWorkerStartingChecked(next, func() error {
				return p.claimPCSCReaderLocked(next, pcscReaderSelection{reader: readers[0], readers: readers})
			})
			if !errors.Is(err, ErrPCSCReaderInUse) {
				t.Fatalf("%s: owner=%s next=%s shared one reader: %v", name, paths[0], paths[1], err)
			}
		}
	}
}

func TestPCSCClosingStableClaimFollowsARenumberedBus(t *testing.T) {
	const stable = "0000:00:14.0/usb2/4"
	p := NewPool(&config.Config{})
	t.Cleanup(p.cancel)
	register := func(id string, reader pcsc.Reader) (*Worker, error) {
		w := &Worker{ID: id, Config: bindPCSCReader(config.DeviceConfig{ID: id, PCSCUSBPath: stable}, reader)}
		return w, p.registerWorkerStartingChecked(w, func() error {
			return p.claimPCSCReaderLocked(w, pcscReaderSelection{reader: reader, readers: []pcsc.Reader{reader}})
		})
	}
	closing, err := register("closing", pcsc.Reader{Name: "Reader 02 00", USBPath: "5-4", StableUSBPath: stable})
	if err != nil {
		t.Fatal(err)
	}
	p.removeWorkerRegistrationIfCurrent(closing)
	renumbered := pcsc.Reader{Name: "Reader 00 00", USBPath: "4-4", StableUSBPath: stable}
	if _, err := register("next", renumbered); !errors.Is(err, ErrPCSCReaderInUse) {
		t.Fatalf("reader was handed over before its old worker closed: %v", err)
	}
	p.releasePCSCReader(closing)
	if _, err := register("next", renumbered); err != nil {
		t.Fatalf("closed worker kept the reader: %v", err)
	}
}

func TestReadPCSCCardGivesUpOnAStuckReader(t *testing.T) {
	previous := pcscCardReadTimeout
	pcscCardReadTimeout = 20 * time.Millisecond
	t.Cleanup(func() { pcscCardReadTimeout = previous })
	p := NewPool(&config.Config{})
	t.Cleanup(p.cancel)
	b := &blockedPCSCOpen{entered: make(chan struct{}), release: make(chan struct{})}
	p.pcscService = pcsc.NewWithBackend(b)
	reader := pcsc.Reader{Name: "Reader A", USBPath: "1-2"}
	readers := []pcsc.Reader{reader}
	for range 2 {
		if _, err := p.ReadPCSCCard(context.Background(), reader, readers); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want a timeout", err)
		}
	}
	if got := b.opens.Load(); got != 1 {
		t.Fatalf("a stuck reader was opened %d times, want 1", got)
	}
	close(b.release)
	pcscCardReadTimeout = 5 * time.Second
	if _, err := p.ReadPCSCCard(context.Background(), reader, readers); !errors.Is(err, pcsc.ErrNoCard) {
		t.Fatalf("err = %v, want the reader to be usable again", err)
	}
}

func TestReadPCSCCardAsksTheWorkerThatHoldsTheReader(t *testing.T) {
	p := NewPool(&config.Config{})
	t.Cleanup(p.cancel)
	b := &blockedPCSCOpen{entered: make(chan struct{}), release: make(chan struct{})}
	close(b.release)
	p.pcscService = pcsc.NewWithBackend(b)
	held := pcsc.Reader{Name: "Reader A", USBPath: "1-2", CardPresent: true}
	owner := &Worker{ID: "a", Config: bindPCSCReader(config.DeviceConfig{ID: "a"}, held)}
	owner.state.Identity.ICCID, owner.state.Identity.NativeSPN = "8900000000000001111", "Operator A"
	p.pcscReaderClaims = map[*Worker]pcsc.Reader{owner: held}
	renamed := pcsc.Reader{Name: "Reader B", USBPath: held.USBPath, CardPresent: true}
	for _, reader := range []pcsc.Reader{held, renamed} {
		got, err := p.ReadPCSCCard(context.Background(), reader, []pcsc.Reader{reader})
		if err != nil || got.ICCID != "8900000000000001111" || got.SPN != "Operator A" || b.opens.Load() != 0 {
			t.Fatalf("%s: identity=%+v err=%v opens=%d", reader.Name, got, err, b.opens.Load())
		}
	}
}

func TestPCSCReusedBusNumberDoesNotCarryAStableClaim(t *testing.T) {
	claimed := pcsc.Reader{Name: "Reader A", USBPath: "5-4", StableUSBPath: "0000:00:14.0/usb2/4", CardPresent: true}
	other := claimed
	other.StableUSBPath = "0000:07:10.0/usb2/4"
	p := NewPool(&config.Config{})
	t.Cleanup(p.cancel)
	owner := &Worker{ID: "old", Config: bindPCSCReader(config.DeviceConfig{ID: "old", PCSCUSBPath: claimed.StableUSBPath}, claimed)}
	p.pcscReaderClaims = map[*Worker]pcsc.Reader{owner: claimed}
	selection := pcscReaderSelection{reader: other, readers: []pcsc.Reader{other}}
	if got, err := p.pcscReaderOwner(selection); got != nil || err != nil {
		t.Error("reader on another controller inherited old worker identity")
	}
	p.mu.Lock()
	err := p.claimPCSCReaderLocked(&Worker{ID: "new"}, selection)
	p.mu.Unlock()
	if err != nil {
		t.Fatalf("reader on another controller inherited old claim: %v", err)
	}
}

func TestPCSCAmbiguousSlotDoesNotExposeCachedIdentity(t *testing.T) {
	p := NewPool(&config.Config{})
	t.Cleanup(p.cancel)
	held := pcsc.Reader{Name: "Old 00 00", USBPath: "1-2", StableUSBPath: "0000:00:14.0/usb2/2", CardPresent: true}
	owner := &Worker{ID: "old", Config: bindPCSCReader(config.DeviceConfig{ID: "old", PCSCUSBPath: held.StableUSBPath}, held)}
	owner.state.Identity.ICCID = "8900000000000001111"
	p.pcscReaderClaims = map[*Worker]pcsc.Reader{owner: held}
	unresolved := held
	unresolved.StableUSBPath = ""
	if identity, err := p.ReadPCSCCard(context.Background(), unresolved, []pcsc.Reader{unresolved}); !errors.Is(err, ErrPCSCReaderInUse) || identity.ICCID != "" {
		t.Fatalf("missing stable path exposed cached card or lost reservation: %v", err)
	}
	slots := []pcsc.Reader{held, held}
	slots[0].Name = "New 00 00"
	slots[1].Name = "New 00 01"
	for _, slot := range slots {
		identity, err := p.ReadPCSCCard(context.Background(), slot, slots)
		if !errors.Is(err, ErrPCSCReaderInUse) || identity.ICCID != "" {
			t.Fatalf("ambiguous slot returned a card identity or lost its reservation: %v", err)
		}
	}
}
