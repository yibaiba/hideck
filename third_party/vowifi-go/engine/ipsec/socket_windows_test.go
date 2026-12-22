package ipsec

import (
	"errors"
	"net"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestSocketManagerListensUnsharedOnWindows(t *testing.T) {
	s, err := NewSocketManager("plain", "127.0.0.1:0", "127.0.0.1:4500", "")
	if err != nil {
		t.Fatalf("listener without device: %v", err)
	}
	defer s.Stop()
	same := net.JoinHostPort("127.0.0.1", strconv.Itoa(int(s.LocalPort())))
	second, err := NewSocketManager("same-port", same, "127.0.0.1:4500", "")
	if err == nil {
		second.Stop()
		t.Fatalf("second listener on %s succeeded", same)
	}
	if !errors.Is(err, windows.WSAEADDRINUSE) {
		t.Fatalf("second listener on %s: err = %v, want WSAEADDRINUSE", same, err)
	}
	t.Logf("second listener on %s: %v", same, err)
	_, err = NewSocketManagerWithOptions("bind", "127.0.0.1:0", "127.0.0.1:4500", "",
		SocketOptions{BindToDevice: "wwan0"})
	if !errors.Is(err, errors.ErrUnsupported) || !strings.Contains(err.Error(), `SO_BINDTODEVICE "wwan0"`) {
		t.Fatalf("listener bound to wwan0: err = %v", err)
	}
}
