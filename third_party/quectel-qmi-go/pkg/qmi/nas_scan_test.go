package qmi

import "testing"

func TestFullScanMNCWidths(t *testing.T) {
	networks := TLV{Type: 0x10, Value: []byte{2, 0, 0xcc, 1, 1, 0, 2, 0, 0x36, 1, 1, 0, 2, 0}}
	rats := TLV{Type: 0x11, Value: []byte{1, 0, 0xcc, 1, 1, 0, 8}}
	pcs := TLV{Type: 0x12, Value: []byte{2, 0, 0x36, 1, 1, 0, 1, 0xcc, 1, 1, 0, 0}}
	got, err := parseNetworkScanResponse(&Packet{TLVs: []TLV{networks, rats, pcs}})
	if err != nil || len(got) != 2 || got[0].MCC+got[0].MNC != "46001" || got[1].MCC+got[1].MNC != "310001" || len(got[0].RATs) != 1 || got[0].RATs[0] != 8 {
		t.Fatalf("results=%+v err=%v", got, err)
	}
	got, err = parseNetworkScanResponse(&Packet{TLVs: []TLV{networks}})
	if err != nil || len(got) != 2 || got[0].MNC != "001" {
		t.Fatalf("without PCS: %+v %v", got, err)
	}
}

func TestFullScanInvalidPCS(t *testing.T) {
	for _, data := range [][]byte{{1}, {1, 0, 0, 0}, {1, 0, 0xcc, 1, 1, 0, 2}, {1, 0, 0xcc, 1, 101, 0, 0}, {2, 0, 0xcc, 1, 1, 0, 1, 0xcc, 1, 1, 0, 0}} {
		if _, err := parseNetworkScanResponse(&Packet{TLVs: []TLV{{Type: 0x12, Value: data}}}); err == nil {
			t.Fatalf("accepted invalid PCS %x", data)
		}
	}
}

func TestIncrementalScanInlinePCS(t *testing.T) {
	rows := []byte{2, 0, 0xcc, 1, 1, 0, 2, 8, 0, 1, 'A', 0x36, 1, 1, 0, 1, 8, 1, 0}
	packet := &Packet{TLVs: []TLV{{Type: 1, Value: []byte{1, 0, 0, 0}}, {Type: 0x10, Value: rows}}}
	info, err := ParseIncrementalNetworkScanIndication(packet)
	if err != nil || info.ScanComplete || len(info.Results) != 2 || info.Results[0].MNC != "01" || info.Results[0].Description != "A" || info.Results[1].MNC != "001" {
		t.Fatalf("incremental scan %+v err=%v", info, err)
	}
	packet.TLVs[1].Value = rows[:len(rows)-1]
	if _, err := ParseIncrementalNetworkScanIndication(packet); err == nil {
		t.Fatal("accepted truncated entry")
	}
	packet.TLVs = packet.TLVs[:1]
	packet.TLVs[0].Value[0] = 0
	if info, err := ParseIncrementalNetworkScanIndication(packet); err != nil || !info.ScanComplete {
		t.Fatalf("completion: %+v %v", info, err)
	}
}
