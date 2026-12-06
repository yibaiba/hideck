package manager

import (
	"encoding/hex"
	"testing"
)

// 线上曾出现：阿里云告警短信入库后发送方变成 145 个字符的乱码、
// 时间戳解成 2005 年。原因是候选分支只看首字节低位就当成 TPDU，
// 地址长度读错之后仍然“解码成功”。以下用例锁住这条路径。

func fixturePDU(t *testing.T) []byte {
	t.Helper()
	raw, err := hex.DecodeString(fixedSlotPaddedRawPDU)
	if err != nil {
		t.Fatalf("fixture hex: %v", err)
	}
	return raw
}

func TestDecodeIncomingSMSPDUKeepsAlphanumericSender(t *testing.T) {
	raw := fixturePDU(t)
	sms, err := DecodeIncomingSMSPDU(raw, 1, 7)
	if err != nil {
		t.Fatalf("DecodeIncomingSMSPDU() error = %v", err)
	}
	if sms.Sender != "giffgaff" {
		t.Fatalf("sender = %q, want giffgaff", sms.Sender)
	}
	if len(sms.Sender) > 20 {
		t.Fatalf("sender length %d exceeds TP-OA limit", len(sms.Sender))
	}
}

// 未知前缀没有协议依据，不能通过逐字节试读把损坏数据当成短信。
func TestDecodeIncomingSMSPDURejectsShiftedTPDU(t *testing.T) {
	raw := append([]byte{0xAA, 0x55}, fixturePDU(t)...)
	if sms, err := DecodeIncomingSMSPDU(raw, 1, 7); err == nil {
		t.Fatalf("accepted unknown framing: %+v", sms)
	}
}

// 地址长度超过 TP-OA 上限（20 半字节）时必须拒绝。
func TestDecodeIncomingSMSPDURejectsAbsurdAddressLength(t *testing.T) {
	raw := fixturePDU(t)
	smscLen := int(raw[0])
	tpdu := append([]byte(nil), raw[1+smscLen:]...)
	if len(tpdu) < 2 {
		t.Fatal("fixture TPDU too short")
	}
	tpdu[1] = 0x9B // 155 半字节，远超 3GPP 上限

	_, err := DecodeIncomingSMSPDU(tpdu, 1, 7)
	if err == nil {
		t.Fatal("DecodeIncomingSMSPDU() accepted an impossible address length")
	}
}
