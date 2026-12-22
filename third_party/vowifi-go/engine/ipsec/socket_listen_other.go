//go:build !linux && !windows

package ipsec

import "syscall"

// setListenSocketOptions enables address and port reuse. A requested device
// fails in setSockBindToDevice, since SO_BINDTODEVICE is Linux-only.
func setListenSocketOptions(fd uintptr, bindToDevice string) error {
	if err := syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1); err != nil {
		return err
	}
	if err := syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEPORT, 1); err != nil {
		return err
	}
	if bindToDevice != "" {
		return setSockBindToDevice(int(fd), bindToDevice)
	}
	return nil
}
