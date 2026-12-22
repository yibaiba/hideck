package qmi

import (
	"encoding/binary"
	"fmt"
)

// Only a full NAS network scan has the optional PCS digit array. Incremental
// indications use a different layout. Associate RATs before formatting MNCs.
func parseNetworkScanResponse(packet *Packet) ([]NetworkScanResult, error) {
	const pcsDigitTLV = 0x12
	results := parseNetworkScanResults(packet)
	tlv := FindTLV(packet.TLVs, pcsDigitTLV)
	if tlv == nil {
		return results, nil
	}
	widths, err := scanMNCWidths(tlv.Value)
	if err != nil {
		return nil, err
	}
	for i, result := range results {
		if width := widths[result.MCC+result.MNC]; width == 2 {
			results[i].MNC = result.MNC[1:]
		}
	}
	return results, nil
}

// The optional array is indexed by the numeric MCC/MNC pair, not position.
func scanMNCWidths(data []byte) (map[string]int, error) {
	const header, entry = 2, 5 // uint16 count, then MCC, MNC and a boolean
	if len(data) < header || len(data) != header+entry*int(binary.LittleEndian.Uint16(data)) {
		return nil, fmt.Errorf("NAS network scan: invalid PCS digit array length")
	}
	widths := make(map[string]int)
	for row := data[header:]; len(row) >= entry; row = row[entry:] {
		mcc := binary.LittleEndian.Uint16(row)
		mnc := binary.LittleEndian.Uint16(row[2:])
		pcs := row[4]
		if !validScanPLMN(mcc, mnc, pcs) {
			return nil, fmt.Errorf("NAS network scan: invalid MCC/MNC or PCS digit flag")
		}
		key := fmt.Sprintf("%03d%03d", mcc, mnc)
		width := 2 + int(pcs)
		if previous, ok := widths[key]; ok && previous != width {
			return nil, fmt.Errorf("NAS network scan: conflicting MNC widths for %s", key)
		}
		widths[key] = width
	}
	return widths, nil
}

func validScanPLMN(mcc, mnc uint16, pcs byte) bool {
	return mcc <= 999 && ((pcs == 0 && mnc <= 99) || (pcs == 1 && mnc <= 999))
}

func parseIncrementalScan(status []byte, networks *TLV) (*NASIncrementalNetworkScanInfo, error) {
	const complete, partial, aborted = 0, 1, 2
	if len(status) != 4 {
		return nil, fmt.Errorf("NAS incremental scan: invalid status length")
	}
	state := binary.LittleEndian.Uint32(status)
	if state == aborted {
		return nil, fmt.Errorf("NAS incremental scan aborted")
	}
	if state != complete && state != partial {
		return nil, fmt.Errorf("NAS incremental scan: unknown status %d", state)
	}
	info := &NASIncrementalNetworkScanInfo{ScanComplete: state == complete}
	if networks == nil {
		return info, nil
	}
	rows, err := incrementalNetworks(networks.Value)
	if err != nil {
		return nil, err
	}
	info.Results = rows
	return info, nil
}

func incrementalNetworks(data []byte) ([]NetworkScanResult, error) {
	const header, fixed = 2, 8 // count, then MCC/MNC, status, RAT, PCS, description length
	if len(data) < header {
		return nil, fmt.Errorf("NAS incremental scan: missing count")
	}
	count := int(binary.LittleEndian.Uint16(data))
	data = data[header:]
	var results []NetworkScanResult
	for i := 0; i < count; i++ {
		if len(data) < fixed || len(data) < fixed+int(data[fixed-1]) {
			return nil, fmt.Errorf("NAS incremental scan: truncated entry %d", i)
		}
		mcc, mnc, pcs := binary.LittleEndian.Uint16(data), binary.LittleEndian.Uint16(data[2:]), data[6]
		if !validScanPLMN(mcc, mnc, pcs) {
			return nil, fmt.Errorf("NAS incremental scan: invalid PLMN at entry %d", i)
		}
		end := fixed + int(data[fixed-1])
		results = append(results, NetworkScanResult{
			MCC: fmt.Sprintf("%03d", mcc), MNC: fmt.Sprintf("%0*d", 2+int(pcs), mnc),
			Status: data[4], RATs: []byte{data[5]}, Description: string(data[fixed:end]),
		})
		data = data[end:]
	}
	if len(data) != 0 {
		return nil, fmt.Errorf("NAS incremental scan: trailing network data")
	}
	return results, nil
}
