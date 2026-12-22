package calls

import (
	"testing"

	"github.com/gotd/log"
)

// Candidates that arrive while the peer's InitialSetup is still being applied
// must wait for it: adding them before the remote description is set fails,
// and the peer does not send them again.
func TestCandidatesWaitWhileInitialSetupIsApplied(t *testing.T) {
	conn := newConn(true, log.Helper{}, transportOptions{})
	conn.remoteClaimed = true // another signal is applying the InitialSetup

	candidates := []byte(`{"@type":"Candidates","candidates":[` +
		`{"sdpString":"candidate:1 1 udp 2130706431 192.0.2.10 40000 typ host"}]}`)
	if err := conn.handleCandidates(candidates); err != nil {
		t.Fatal(err)
	}
	if len(conn.pending) != 1 {
		t.Fatalf("pending candidates = %d, want the one that arrived", len(conn.pending))
	}
}
