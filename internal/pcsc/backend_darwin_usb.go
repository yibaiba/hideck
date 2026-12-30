//go:build darwin

package pcsc

import "errors"

func systemUSBPath(uint32) (string, error) {
	return "", errors.New("USB paths are not available on macOS")
}

func enrichUSBReader(*Reader) {}
