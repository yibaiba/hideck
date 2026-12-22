package pcsc

import (
	"bytes"
	"context"
	"errors"
	"testing"
)

type selectMFCard struct {
	accessTestCard
	status uint16
}

func (c *selectMFCard) Transmit(_ context.Context, command []byte) ([]byte, uint16, error) {
	if !bytes.Equal(command, []byte{0, 0xa4, 0, 0x0c, 2, 0x3f, 0}) {
		return nil, 0x622f, nil
	}
	return nil, c.status, nil
}

func TestSelectMFWithoutFCP(t *testing.T) {
	if err := selectMF(t.Context(), &selectMFCard{status: 0x9000}); err != nil {
		t.Fatal(err)
	}
	if err := selectMF(t.Context(), &selectMFCard{status: 0x6982}); !errors.Is(err, ErrSecurityStatus) {
		t.Fatalf("security error lost: %v", err)
	}
}
