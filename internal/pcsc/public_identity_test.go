package pcsc

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

func TestReadPublicIdentityNeverTouchesThePIN(t *testing.T) {
	// A card that asks for a PIN before it shows the IMSI, and has no EF_SPN.
	card := &accessTestCard{fcp: pinTestFCP(0x80, 0x83, 1, 1), imsiStatus: 0x6982, queryStatus: 0x63C3}
	identity, err := NewWithBackend(&accessTestBackend{card: card}).ReadPublicIdentity(context.Background(), Selector{ReaderName: "Reader A"})
	if identity.ICCID == "" || err == nil || !strings.Contains(err.Error(), "EF_SPN") {
		t.Fatalf("identity=%+v err=%v, want the ICCID and the EF_SPN failure", identity, err)
	}
	for _, call := range card.calls {
		if call[1] == 0x20 || bytes.HasSuffix(call, []byte{0x6F, 0x07, 0x00}) {
			t.Fatalf("PIN or IMSI command sent: % X", call)
		}
	}
}

func TestReadPublicIdentityKeepsICCIDWithoutUSIM(t *testing.T) {
	iccid := []byte{0x98, 0x10, 0x32, 0x54, 0x76, 0x98, 0x10, 0x32, 0x54, 0x76}
	card := &scriptedCard{replies: []scriptedReply{
		{sw: 0x9000}, {sw: 0x9000}, {data: iccid, sw: 0x9000}, // MF, EF_ICCID
		{sw: 0x9000}, {sw: 0x9000}, {sw: 0x6A83}, // MF, EF_DIR, no record
	}}
	identity, err := NewWithBackend(&scriptedBackend{card: card}).ReadPublicIdentity(context.Background(), Selector{ReaderName: "Reader A"})
	if !errors.Is(err, ErrUSIMUnavailable) || identity.ICCID == "" || !card.closed {
		t.Fatalf("identity=%+v err=%v closed=%v", identity, err, card.closed)
	}
}
