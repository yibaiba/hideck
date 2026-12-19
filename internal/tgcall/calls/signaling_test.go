package calls

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"testing"
	"time"
)

func testKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, keySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	return key
}

func TestSignalingRoundTripBothWays(t *testing.T) {
	key := testKey(t)
	caller, callee := newSignalingEncryption(key, true), newSignalingEncryption(key, false)
	for _, direction := range []struct{ from, to *signalingEncryption }{{caller, callee}, {callee, caller}} {
		packet, err := direction.from.encryptMessage([]byte(`{"@type":"Candidates"}`))
		if err != nil {
			t.Fatal(err)
		}
		messages, err := direction.to.decryptMessages(packet)
		if err != nil {
			t.Fatal(err)
		}
		if len(messages) != 1 || string(messages[0]) != `{"@type":"Candidates"}` {
			t.Fatalf("decrypted %q", messages)
		}
		if _, err := direction.from.decryptMessages(packet); err == nil {
			t.Fatal("a packet must not decrypt with the sender's own direction")
		}
		if acks := direction.to.drainAcks(); len(acks) != 1 {
			t.Fatalf("message was not queued for acknowledgement: %v", acks)
		}
	}
}

func TestSignalingRejectsTamperedAndReplayedPackets(t *testing.T) {
	key := testKey(t)
	caller, callee := newSignalingEncryption(key, true), newSignalingEncryption(key, false)
	packet, err := caller.encryptMessage([]byte("hello"))
	if err != nil {
		t.Fatal(err)
	}
	tampered := append([]byte(nil), packet...)
	tampered[len(tampered)-1] ^= 1
	if _, err := callee.decryptMessages(tampered); err == nil {
		t.Fatal("a tampered packet must be refused")
	}
	if _, err := callee.decryptMessages(packet); err != nil {
		t.Fatal(err)
	}
	if _, err := callee.decryptMessages(packet); err == nil {
		t.Fatal("a replayed packet must be refused")
	}
	if _, err := callee.decryptMessages(packet[:10]); err == nil {
		t.Fatal("a truncated packet must be refused")
	}
}

func record(seq uint32, payload string) []byte {
	body := binary.BigEndian.AppendUint32(nil, seq)
	body = append(body, sigCustomID)
	body = binary.BigEndian.AppendUint32(body, uint32(len(payload)))
	return append(body, payload...)
}

// A Telegram client repeats every message it has no acknowledgement for
// inside its next packet, under the message's original sequence number.
func TestRepeatedMessageInsideALaterPacketIsDeliveredOnce(t *testing.T) {
	key := testKey(t)
	peer, ours := newSignalingEncryption(key, true), newSignalingEncryption(key, false)

	first, err := peer.encryptRawPacket(record(1|sigRequiresAckBit, "setup"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := peer.encryptRawPacket(append(record(2|sigRequiresAckBit, "offer"), record(1|sigRequiresAckBit, "setup")...))
	if err != nil {
		t.Fatal(err)
	}

	messages, err := ours.decryptMessages(first)
	if err != nil || len(messages) != 1 || string(messages[0]) != "setup" {
		t.Fatalf("first packet: %q, %v", messages, err)
	}
	ours.drainAcks()
	messages, err = ours.decryptMessages(second)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 || string(messages[0]) != "offer" {
		t.Fatalf("second packet delivered %q, want only the new message", messages)
	}
	// Both are acknowledged: the repeat means the first ack was not seen.
	if acks := ours.drainAcks(); len(acks) != 2 {
		t.Fatalf("acknowledgements after the repeat = %v, want both", acks)
	}
}

func TestAcknowledgementPacketCarriesNoMessages(t *testing.T) {
	key := testKey(t)
	caller, callee := newSignalingEncryption(key, true), newSignalingEncryption(key, false)
	packet, _ := caller.encryptMessage([]byte("one"))
	if _, err := callee.decryptMessages(packet); err != nil {
		t.Fatal(err)
	}
	acks, err := callee.encryptAcks(callee.drainAcks())
	if err != nil || acks == nil {
		t.Fatalf("encrypt acks: %v", err)
	}
	messages, err := caller.decryptMessages(acks)
	if err != nil || len(messages) != 0 {
		t.Fatalf("ack packet decoded to %q, %v", messages, err)
	}
	if none, _ := callee.encryptAcks(nil); none != nil {
		t.Fatal("no acknowledgements must produce no packet")
	}
	if bytes.Equal(packet[:16], acks[:16]) {
		t.Fatal("two packets share a message key")
	}
}

// A message that was lost on the way is sent again, under its own sequence
// number, until the peer acknowledges it.
func TestUnacknowledgedMessagesAreResentUntilAcknowledged(t *testing.T) {
	key := testKey(t)
	ours, peer := newSignalingEncryption(key, true), newSignalingEncryption(key, false)
	start := time.Now()
	if _, err := ours.encryptMessage([]byte("setup")); err != nil { // lost
		t.Fatal(err)
	}
	if _, err := ours.encryptMessage([]byte("offer")); err != nil { // lost
		t.Fatal(err)
	}
	third, err := ours.encryptMessage([]byte("candidate"))
	if err != nil {
		t.Fatal(err)
	}

	if packet, _ := ours.encryptResend(start.Add(time.Second), 3*time.Second, 8); packet != nil {
		t.Fatal("nothing is due for a resend after one second")
	}
	// The third message arrives and is acknowledged.
	if messages, err := peer.decryptMessages(third); err != nil || len(messages) != 1 {
		t.Fatalf("third: %q, %v", messages, err)
	}
	acks, _ := peer.encryptAcks(peer.drainAcks())
	if _, err := ours.decryptMessages(acks); err != nil {
		t.Fatal(err)
	}
	if pending := ours.pendingCount(); pending != 2 {
		t.Fatalf("messages awaiting an acknowledgement = %d, want 2", pending)
	}

	// The two lost ones come again in one packet, in their first order.
	resend, err := ours.encryptResend(start.Add(4*time.Second), 3*time.Second, 8)
	if err != nil || resend == nil {
		t.Fatalf("resend: %v", err)
	}
	messages, err := peer.decryptMessages(resend)
	if err != nil || len(messages) != 2 || string(messages[0]) != "setup" || string(messages[1]) != "offer" {
		t.Fatalf("resent messages = %q, %v", messages, err)
	}
	// Not again before the next interval has passed.
	if packet, _ := ours.encryptResend(start.Add(5*time.Second), 3*time.Second, 8); packet != nil {
		t.Fatal("a message was resent twice within the interval")
	}
	acks, _ = peer.encryptAcks(peer.drainAcks())
	if _, err := ours.decryptMessages(acks); err != nil {
		t.Fatal(err)
	}
	if pending := ours.pendingCount(); pending != 0 {
		t.Fatalf("messages awaiting an acknowledgement = %d, want none", pending)
	}
	if packet, _ := ours.encryptResend(start.Add(time.Hour), 3*time.Second, 8); packet != nil {
		t.Fatal("an acknowledged message was resent")
	}
}

func TestResendGivesUpAfterTheSendLimit(t *testing.T) {
	ours := newSignalingEncryption(testKey(t), true)
	start := time.Now()
	if _, err := ours.encryptMessage([]byte("never acknowledged")); err != nil {
		t.Fatal(err)
	}
	resends := 0
	for step := 1; step <= 10; step++ {
		packet, err := ours.encryptResend(start.Add(time.Duration(step)*time.Minute), time.Second, 4)
		if err != nil {
			t.Fatal(err)
		}
		if packet != nil {
			resends++
		}
	}
	// One first send and three repeats make the four sends allowed.
	if resends != 3 || ours.pendingCount() != 0 {
		t.Fatalf("resends = %d, still pending = %d; want 3 and 0", resends, ours.pendingCount())
	}
	if _, err := ours.encryptMessage(make([]byte, sigMaxPacketSize)); err == nil {
		t.Fatal("a message larger than a packet must be refused")
	}
}

// A length that points past the packet must be refused, not sliced: on a
// 32-bit build the sum of position and length could wrap around.
func TestCustomPayloadLongerThanThePacketIsRejected(t *testing.T) {
	key := testKey(t)
	sender, receiver := newSignalingEncryption(key, true), newSignalingEncryption(key, false)
	for _, length := range []uint32{0x7fffffff, 0x7ffffffa, 0xfffffff0, 5} {
		body := binary.BigEndian.AppendUint32(nil, 1)
		body = append(body, sigCustomID)
		body = binary.BigEndian.AppendUint32(body, length)
		body = append(body, "abc"...)
		packet, err := sender.encryptRawPacket(body)
		if err != nil {
			t.Fatal(err)
		}
		if messages, err := receiver.decryptMessages(packet); err == nil {
			t.Fatalf("length %#x: decrypted %q, want an error", length, messages)
		}
	}
}
