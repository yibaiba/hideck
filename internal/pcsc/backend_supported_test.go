//go:build darwin || linux

package pcsc

import "testing"

func TestConnectSharedRetriesT0ForProtocolFailures(test *testing.T) {
	cases := []struct {
		name         string
		firstResult  pcscLong
		secondResult pcscLong
		wantModes    []pcscDword
		wantResult   pcscLong
	}{
		{
			name:        "normal negotiation succeeds",
			firstResult: 0,
			wantModes:   []pcscDword{pcscProtocolAny},
			wantResult:  0,
		},
		{
			name:         "unresponsive card retries T0",
			firstResult:  pcscLong(-2146434970),
			secondResult: 0,
			wantModes:    []pcscDword{pcscProtocolAny, pcscProtocolT0},
			wantResult:   0,
		},
		{
			name:         "protocol mismatch retries T0",
			firstResult:  pcscLong(-2146435057),
			secondResult: pcscLong(-2146435057),
			wantModes:    []pcscDword{pcscProtocolAny, pcscProtocolT0},
			wantResult:   pcscLong(-2146435057),
		},
		{
			name:        "no card does not retry",
			firstResult: pcscLong(-2146435060),
			wantModes:   []pcscDword{pcscProtocolAny},
			wantResult:  pcscLong(-2146435060),
		},
	}

	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			api := &winscardAPI{}
			var modes []pcscDword
			api.connect = func(_ pcscLong, _ string, share, preferred pcscDword, card *pcscLong, active *pcscDword) pcscLong {
				if share != pcscShareShared {
					test.Fatalf("share mode=%d, want shared", share)
				}
				modes = append(modes, preferred)
				if len(modes) == 1 {
					if testCase.firstResult == 0 {
						*card, *active = 7, preferred
					}
					return testCase.firstResult
				}
				*card, *active = 7, preferred
				return testCase.secondResult
			}

			card, _, result := api.connectShared(1, "reader")
			if result != testCase.wantResult {
				test.Fatalf("result=0x%08X, want 0x%08X", uint32(result), uint32(testCase.wantResult))
			}
			if len(modes) != len(testCase.wantModes) {
				test.Fatalf("protocol attempts=%v, want %v", modes, testCase.wantModes)
			}
			for index, mode := range modes {
				if mode != testCase.wantModes[index] {
					test.Fatalf("protocol attempts=%v, want %v", modes, testCase.wantModes)
				}
			}
			if result == 0 && card != 7 {
				test.Fatalf("card handle=%d, want 7", card)
			}
		})
	}
}
