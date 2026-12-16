package ipsec

import (
	"errors"
	"fmt"
)

// setListenSocketOptions sets no reuse option, like a default Go UDP socket,
// and reports device binding as unsupported. Winsock has no SO_REUSEPORT, and
// its SO_REUSEADDR lets another socket forcibly bind the same port, after
// which delivery is indeterminate, so it is not used as a stand-in; a second
// listener on the same address and port fails with WSAEADDRINUSE instead.
func setListenSocketOptions(_ uintptr, bindToDevice string) error {
	if bindToDevice != "" {
		return fmt.Errorf("SO_BINDTODEVICE %q is not supported on windows: %w", bindToDevice, errors.ErrUnsupported)
	}
	return nil
}
