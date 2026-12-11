package device

import (
	"github.com/yibaiba/hideck/internal/config"
	mbimcore "github.com/yibaiba/hideck/internal/mbim"
	qmicore "github.com/yibaiba/hideck/internal/qmi"
)

type NetworkController interface {
	ApplyNetworkConfig(config.DeviceConfig) (changed bool, err error)
	Connect() error
	Disconnect() error
	IsConnected() bool
	RotateIP() error
	GetPrivateIP() string
	GetPrivateIPv6() string
	GetPublicIPv4AndV6NoCache() (publicV4 string, publicV6 string)
}

// stagedConnector connects data in two steps: PrepareConnect does the slow
// part (registration, bearer activation) and sets no host addresses or routes;
// commit puts the connection online, abort tears a prepared one down. QMI's
// QMAP preparation still sets raw IP and creates the mux interface, and its
// abort flushes the interface and sets it down.
type stagedConnector interface {
	PrepareConnect() (commit func() error, abort func() error, err error)
}

var (
	_ NetworkController = (*qmicore.Manager)(nil)
	_ NetworkController = (*mbimcore.Manager)(nil)
	_ stagedConnector   = (*qmicore.Manager)(nil)
	_ stagedConnector   = (*mbimcore.Manager)(nil)
)

func (w *Worker) NetworkController() NetworkController {
	if w == nil {
		return nil
	}
	if w.netOverride != nil {
		return w.netOverride
	}
	if w.QMICore != nil {
		return w.QMICore
	}
	if w.MBIMCore != nil {
		return w.MBIMCore
	}
	return nil
}
