package backend

import (
	"testing"

	"github.com/iniwex5/quectel-qmi-go/pkg/qmi"
)

func TestScannedMNCWidthReachesManualNASRegistration(t *testing.T) {
	for _, tc := range []struct {
		mcc, mnc string
		pcs      bool
	}{{"460", "01", false}, {"310", "001", true}} {
		c := qmiNetworkScanResultsToOperatorCandidates([]qmi.NetworkScanResult{{MCC: tc.mcc, MNC: tc.mnc}})[0]
		sel, err := NormalizeManualOperatorSelection(c.PLMN, OperatorRATLTE, &c.IncludesPCSDigit)
		if err != nil {
			t.Fatal(err)
		}
		req, err := BuildManualNASRegisterRequest(sel)
		if err != nil || req.IncludesPCSDigit != tc.pcs || req.MNC != 1 || c.MNCLength != len(tc.mnc) {
			t.Fatalf("scan=%+v register=%+v err=%v", c, req, err)
		}
	}
}
