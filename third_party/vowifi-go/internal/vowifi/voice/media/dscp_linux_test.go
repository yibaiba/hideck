//go:build linux

package media

import (
	"errors"
	"net"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// efTrafficClass is DSCP EF (46) in the upper six bits of the TOS/traffic class byte.
const efTrafficClass = 46 << 2

func TestSetDSCPMarksIPv4AndIPv6Sockets(t *testing.T) {
	for _, tc := range []struct {
		network, address, name string
		level, opt             int
	}{
		{"udp4", "127.0.0.1:0", "IP_TOS", unix.IPPROTO_IP, unix.IP_TOS},
		{"udp6", "[::1]:0", "IPV6_TCLASS", unix.IPPROTO_IPV6, unix.IPV6_TCLASS},
	} {
		t.Run(tc.network, func(t *testing.T) {
			conn, err := net.ListenPacket(tc.network, tc.address)
			if tc.network == "udp6" && (errors.Is(err, syscall.EAFNOSUPPORT) || errors.Is(err, syscall.EADDRNOTAVAIL)) {
				t.Skipf("IPv6 loopback unavailable: %v", err)
			}
			if err != nil {
				t.Fatalf("listen %s: %v", tc.network, err)
			}
			defer conn.Close()
			if err := setDSCP(conn); err != nil {
				t.Fatalf("setDSCP: %v", err)
			}
			raw, err := conn.(*net.UDPConn).SyscallConn()
			if err != nil {
				t.Fatalf("SyscallConn: %v", err)
			}
			var value int
			var readErr error
			if err := raw.Control(func(fd uintptr) { value, readErr = unix.GetsockoptInt(int(fd), tc.level, tc.opt) }); err != nil {
				t.Fatalf("Control: %v", err)
			}
			if readErr != nil || value != efTrafficClass {
				t.Fatalf("%s = %d, %v; want %d", tc.name, value, readErr, efTrafficClass)
			}
		})
	}
}

// invalidFDConn hands setDSCP a descriptor that every setsockopt rejects.
type invalidFDConn struct{ net.PacketConn }
type invalidFDRawConn struct{}

func (invalidFDConn) SyscallConn() (syscall.RawConn, error) { return invalidFDRawConn{}, nil }
func (invalidFDRawConn) Control(f func(uintptr)) error      { f(^uintptr(0)); return nil }
func (invalidFDRawConn) Read(func(uintptr) bool) error      { return nil }
func (invalidFDRawConn) Write(func(uintptr) bool) error     { return nil }

func TestSetDSCPReportsWhenBothFamiliesFail(t *testing.T) {
	err := setDSCP(invalidFDConn{})
	if err == nil || !strings.Contains(err.Error(), "IPv4 TOS") || !strings.Contains(err.Error(), "IPv6 TCLASS") {
		t.Fatalf("setDSCP on an invalid descriptor: err = %v", err)
	}
}
