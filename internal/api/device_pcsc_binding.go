package api

import (
	"strings"

	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/pcsc"
)

func pcscDeviceBindingConflict(left, right config.DeviceConfig) (*deviceBindingConflict, bool) {
	leftPCSC := strings.EqualFold(strings.TrimSpace(left.DeviceBackend), pcsc.HardwareKind)
	rightPCSC := strings.EqualFold(strings.TrimSpace(right.DeviceBackend), pcsc.HardwareKind)
	if !leftPCSC && !rightPCSC {
		return nil, false
	}
	if !leftPCSC || !rightPCSC {
		return nil, true
	}
	selector := pcscSelectorFromConfig(left)
	if !selector.ConflictsWith(pcscSelectorFromConfig(right)) {
		return nil, true
	}
	field, value := "pcsc_reader_name", left.PCSCReaderName
	if selector.UsesUSBPath() {
		field, value = "pcsc_usb_path", left.PCSCUSBPath
	}
	return &deviceBindingConflict{Field: field, Value: strings.TrimSpace(value), OtherID: right.ID}, true
}
