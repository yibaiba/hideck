package manager

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/warthog618/sms"
	"github.com/warthog618/sms/encoding/tpdu"
)

type deliverFixtureOptions struct {
	sender string
	alpha  bool
	at     time.Time
}

func deliverFixture(t *testing.T, options deliverFixtureOptions) []byte {
	t.Helper()
	messages, err := sms.Encode([]byte("test message"), sms.AsDeliver, sms.From("+123456789"))
	if err != nil || len(messages) != 1 {
		t.Fatalf("encode fixture: %v", err)
	}
	address := tpdu.NewAddress(tpdu.FromNumber(options.sender))
	if options.alpha {
		address.SetTypeOfNumber(tpdu.TonAlphanumeric)
		address.Addr = options.sender
	}
	messages[0].OA = address
	messages[0].SCTS.Time = options.at
	raw, err := messages[0].MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestDecodeIncomingSMSPDUPreservesProtocolValidFields(t *testing.T) {
	for _, test := range []struct {
		name, sender string
		alpha        bool
		at           time.Time
	}{
		{"alphanumeric punctuation", "My-Bank", true, time.Now()},
		{"alphanumeric spaces", "My Bank", true, time.Now()},
		{"twenty digit international address", "+12345678901234567890", false, time.Now()},
		{"historic service centre date", "+123456789", false, time.Date(1999, 12, 31, 12, 30, 0, 0, time.UTC)},
		{"future service centre date", "+123456789", false, time.Now().Add(96 * time.Hour)},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := DecodeIncomingSMSPDU(deliverFixture(t, deliverFixtureOptions{sender: test.sender, alpha: test.alpha, at: test.at}), 1, 9)
			if err != nil {
				t.Fatalf("protocol-valid TPDU rejected: %v", err)
			}
			if !got.Timestamp.Equal(test.at.Truncate(time.Second)) {
				t.Fatalf("changed service-centre timestamp: got %v, want %v", got.Timestamp, test.at)
			}
			if got.Sender != test.sender || got.Message != "test message" {
				t.Fatalf("changed valid message: %+v", got)
			}
		})
	}
}

func TestDecodeIncomingSMSPDURejectsUnknownPrefix(t *testing.T) {
	raw := append([]byte{0xaa, 0x55}, deliverFixture(t, deliverFixtureOptions{sender: "+123456789", at: time.Now()})...)
	if got, err := DecodeIncomingSMSPDU(raw, 1, 9); err == nil {
		t.Fatalf("unknown framing accepted as message: %+v", got)
	}
}

func TestDecodeIncomingSMSPDUErrorDoesNotExposePayload(t *testing.T) {
	raw := bytes.Repeat([]byte{0xab}, 30)
	_, err := DecodeIncomingSMSPDU(raw, 1, 9)
	if err == nil {
		t.Fatal("invalid PDU accepted")
	}
	if strings.Contains(err.Error(), "abababab") || strings.Contains(err.Error(), "raw=") {
		t.Fatalf("payload exposed in error: %v", err)
	}
}

// A length-8 SMSC begins with the SMS-DELIVER MTI bits, while its TOA (0x91)
// can be mistaken for a 145-semi-octet sender by a permissive decoder.
func TestDecodeIncomingSMSPDURejectsSMSCAsOriginatingAddress(t *testing.T) {
	body := bytes.Repeat([]byte{0x11}, 120)
	segments, err := sms.Encode(body, sms.AsDeliver, sms.As8Bit, sms.From("+12345678901234"))
	if err != nil || len(segments) != 1 {
		t.Fatalf("encode: %v", err)
	}
	segments[0].SCTS.Time = time.Date(2011, 11, 11, 11, 11, 11, 0, time.UTC)
	encoded, err := segments[0].MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	smsc := []byte{8, 0x91, 0x21, 0x43, 0x65, 0x87, 0x09, 0x21, 0x43}
	raw := append(smsc, encoded...)
	// Supply the odd-address filler that lets the incorrect 145-digit parse
	// succeed, so this test covers the original successful-but-wrong decode.
	wrongAddressEnd := 3 + (int(smsc[1])+1)/2
	raw[wrongAddressEnd-1] = 0xf1
	payloadOffset := len(smsc) + len(encoded) - len(body)
	body[wrongAddressEnd-1-payloadOffset] = 0xf1
	got, err := DecodeIncomingSMSPDU(raw, 1, 9)
	if err != nil {
		t.Fatal(err)
	}
	if got.Sender != "+12345678901234" || got.Message != string(body) || !got.Timestamp.Equal(segments[0].SCTS.Time) {
		t.Fatalf("SMSC framing changed the message: sender=%q bytes=%d timestamp=%v", got.Sender, len(got.Message), got.Timestamp)
	}
}
