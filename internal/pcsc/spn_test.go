package pcsc

import (
	"bytes"
	"context"
	"testing"
)

func TestReadSPNDecodesEachStoredForm(t *testing.T) {
	pad := func(data ...byte) []byte {
		return append(data, bytes.Repeat([]byte{0xFF}, 17-len(data))...)
	}
	for want, data := range map[string][]byte{
		"One NZ": pad(append([]byte{0x01}, "One NZ"...)...),
		"中国移动":   pad(0x01, 0x80, 0x4E, 0x2D, 0x56, 0xFD, 0x79, 0xFB, 0x52, 0xA8),
		"Café":   pad(append([]byte{0x01}, "Café"...)...), // plain UTF-8, outside the standard
		"":       pad(0x01),
	} {
		card := &scriptedCard{replies: []scriptedReply{{sw: 0x9000}, {data: data, sw: 0x9000}}}
		if got, err := readSPN(context.Background(), card); err != nil || got != want {
			t.Errorf("readSPN(% X) = %q, %v, want %q", data, got, err, want)
		}
	}
}
