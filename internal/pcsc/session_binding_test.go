package pcsc

import (
	"context"
	"errors"
	"testing"
)

type renumberedBackend struct {
	before Reader
	after  []Reader
	opened Reader
}

func (b *renumberedBackend) Readers(context.Context) ([]Reader, error) {
	return []Reader{b.before}, nil
}

func (b *renumberedBackend) Open(_ context.Context, selector Selector) (Card, error) {
	current, ok := MatchReader(b.after, selector)
	if !ok {
		return nil, ErrReaderNotFound
	}
	b.opened = current
	return &scriptedCard{}, nil
}

func TestOpenSessionKeepsStablePortAcrossRescan(t *testing.T) {
	const binding = "0000:00:14.0/usb2/4"
	before := Reader{Name: "Reader A", USBPath: "5-4", StableUSBPath: binding, CardPresent: true}
	reused := before
	reused.StableUSBPath = "0000:07:10.0/usb2/4"
	moved := Reader{Name: "Reader B", USBPath: "3-4", StableUSBPath: binding, CardPresent: true}
	b := &renumberedBackend{before: before, after: []Reader{reused, moved}}
	service := NewWithBackend(b)
	session, err := service.OpenSession(context.Background(), Selector{USBPath: binding})
	if err != nil {
		t.Fatal(err)
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	if b.opened != moved {
		t.Errorf("opened %v after bus number reuse", b.opened)
	}
	b.after = []Reader{reused}
	if session, err = service.OpenSession(context.Background(), Selector{USBPath: binding}); !errors.Is(err, ErrReaderNotFound) {
		if session != nil {
			session.Close()
		}
		t.Fatalf("missing port resolved to a different controller: %v", err)
	}
}

func TestOpenSessionDoesNotOpenAfterDiscoveryCancelled(t *testing.T) {
	r := Reader{Name: "Reader", USBPath: "1-2", CardPresent: true}
	b := &renumberedBackend{before: r, after: []Reader{r}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	session, err := NewWithBackend(b).OpenSession(ctx, r.Selector())
	if session != nil {
		session.Close()
	}
	if !errors.Is(err, context.Canceled) || b.opened.CardPresent {
		t.Fatalf("cancelled discovery opened card: %v", err)
	}
}
