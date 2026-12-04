package manager

import (
	"encoding/hex"
	"strings"
	"testing"
	"time"
)

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	tm, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("time %q: %v", s, err)
	}
	return tm
}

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

// 前置几个无关字节会让常规候选全部落空，解码器应在少量偏移内重新对齐，
// 而不是把整条消息当作垃圾丢掉。
func TestDecodeIncomingSMSPDUResyncsShiftedTPDU(t *testing.T) {
	raw := append([]byte{0xAA, 0x55}, fixturePDU(t)...)
	sms, err := DecodeIncomingSMSPDU(raw, 1, 7)
	if err != nil {
		t.Fatalf("DecodeIncomingSMSPDU() error = %v", err)
	}
	if sms.Sender != "giffgaff" {
		t.Fatalf("sender = %q, want giffgaff after resync", sms.Sender)
	}
}

// 地址长度超过 TP-OA 上限（20 半字节）时必须拒绝，并把原始 PDU 带进错误信息，
// 方便调用方落盘取证。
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
	if !strings.Contains(err.Error(), "raw=") {
		t.Fatalf("error should carry the raw PDU for evidence, got %q", err.Error())
	}
}

func TestPlausibleSMSAddress(t *testing.T) {
	ok := []string{"10086", "+8613800000000", "106900000000000000", "giffgaff", "BANK", "*100#"}
	for _, s := range ok {
		if !plausibleSMSAddress(s) {
			t.Errorf("plausibleSMSAddress(%q) = false, want true", s)
		}
	}
	bad := []string{"", "1380000000000000*1069000000000000000000002611291838483228500030*74020a5", "未知号码", "10690000 00000045"}
	for _, s := range bad {
		if plausibleSMSAddress(s) {
			t.Errorf("plausibleSMSAddress(%q) = true, want false", s)
		}
	}
}

func TestSMSDecodeScoreRejectsGarbage(t *testing.T) {
	garbage := &DecodedSMS{
		Sender:    "1380000000000000*1069000000000000000000002611291838483228500030*74020a5*056a6674",
		Message:   "12345678 , 您的服务  发生告警  ，",
		Timestamp: mustTime(t, "2005-03-02T15:00:13Z"),
	}
	if got := smsDecodeScore(garbage); got >= minSMSDecodeScore {
		t.Fatalf("garbage score = %d, want below %d", got, minSMSDecodeScore)
	}
	good := &DecodedSMS{
		Sender:    "106900000000000000",
		Message:   "您的服务发生告警",
		Timestamp: mustTime(t, "2026-11-29T18:38:48+08:00"),
	}
	if got := smsDecodeScore(good); got < minSMSDecodeScore {
		t.Fatalf("valid score = %d, want at least %d", got, minSMSDecodeScore)
	}
}
