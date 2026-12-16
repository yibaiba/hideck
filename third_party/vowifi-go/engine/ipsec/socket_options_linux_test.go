//go:build linux

package ipsec

import (
	"errors"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func controlSocketManager(t *testing.T, s *SocketManager, read func(fd int)) {
	t.Helper()
	raw, err := s.Conn.SyscallConn()
	if err != nil {
		t.Fatalf("SyscallConn: %v", err)
	}
	if err := raw.Control(func(fd uintptr) { read(int(fd)) }); err != nil {
		t.Fatalf("Control: %v", err)
	}
}

func TestSocketManagerEnablesAddressAndPortReuse(t *testing.T) {
	s, err := NewSocketManager("reuse", "127.0.0.1:0", "127.0.0.1:4500", "")
	if err != nil {
		t.Fatalf("NewSocketManager: %v", err)
	}
	defer s.Stop()
	controlSocketManager(t, s, func(fd int) {
		for _, option := range []struct {
			name string
			opt  int
		}{{"SO_REUSEADDR", unix.SO_REUSEADDR}, {"SO_REUSEPORT", unix.SO_REUSEPORT}} {
			value, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, option.opt)
			if err != nil || value != 1 {
				t.Errorf("%s = %d, %v; want 1", option.name, value, err)
			}
		}
	})
}

func TestSocketManagerBindToDevice(t *testing.T) {
	s, err := NewSocketManagerWithOptions("bind", "127.0.0.1:0", "127.0.0.1:4500", "",
		SocketOptions{BindToDevice: "lo"})
	if errors.Is(err, syscall.EPERM) {
		t.Skipf("SO_BINDTODEVICE needs privileges on this kernel: %v", err)
	}
	if err != nil {
		t.Fatalf("binding to lo: %v", err)
	}
	defer s.Stop()
	controlSocketManager(t, s, func(fd int) {
		device, err := unix.GetsockoptString(fd, unix.SOL_SOCKET, unix.SO_BINDTODEVICE)
		if err != nil || device != "lo" {
			t.Errorf("SO_BINDTODEVICE = %q, %v; want lo", device, err)
		}
	})

	_, err = NewSocketManagerWithOptions("bind", "127.0.0.1:0", "127.0.0.1:4500", "",
		SocketOptions{BindToDevice: "hideck-nodev0"})
	if !errors.Is(err, syscall.ENODEV) {
		t.Fatalf("binding to a missing device: err = %v, want ENODEV", err)
	}
}
