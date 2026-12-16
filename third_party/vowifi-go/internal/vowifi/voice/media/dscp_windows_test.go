package media

import (
	"errors"
	"net"
	"strings"
	"testing"
)

func TestSetDSCPUnsupportedOnWindows(t *testing.T) {
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer conn.Close()
	if err := setDSCP(conn); !errors.Is(err, errors.ErrUnsupported) || !strings.Contains(err.Error(), "DSCP 46") {
		t.Fatalf("setDSCP: err = %v, want errors.ErrUnsupported for DSCP 46", err)
	}
}
