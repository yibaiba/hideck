package media

import (
	"net"
	"strings"
	"testing"
)

// packetConnOnly hides SyscallConn, like the userspace netstack connections.
type packetConnOnly struct{ net.PacketConn }

func TestSetDSCPRequiresSyscallConn(t *testing.T) {
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer conn.Close()
	if err := setDSCP(packetConnOnly{conn}); err == nil || !strings.Contains(err.Error(), "RawConn") {
		t.Fatalf("setDSCP without SyscallConn: err = %v", err)
	}
}
