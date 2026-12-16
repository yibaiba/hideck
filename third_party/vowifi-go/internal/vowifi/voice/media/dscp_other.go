//go:build !windows

package media

import (
	"fmt"
	"syscall"
)

func setSocketDSCP(fd uintptr, dscp int) error {
	ipv4Err := syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_TOS, dscp<<2)
	ipv6Err := syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IPV6, syscall.IPV6_TCLASS, dscp<<2)
	if ipv4Err != nil && ipv6Err != nil {
		return fmt.Errorf("IPv4 TOS: %v, IPv6 TCLASS: %v", ipv4Err, ipv6Err)
	}
	return nil
}
