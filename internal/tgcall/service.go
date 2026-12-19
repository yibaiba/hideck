package tgcall

import (
	"context"
	"errors"
	"sync"

	"github.com/yibaiba/hideck/pkg/logger"
)

// ServiceOptions wires the forwarder into the application.
type ServiceOptions struct {
	Phone Phone
	// DeviceLabel names a device in the chat messages. Optional.
	DeviceLabel func(deviceID string) string
	// PrepareDial gets a device ready for an outbound call. Optional.
	PrepareDial func(ctx context.Context, deviceID string) error
	Config      Config
}

// Status is everything the settings page shows about the forwarder.
type Status struct {
	Account AccountStatus  `json:"account"`
	Active  *ForwardStatus `json:"active,omitempty"`
	Last    *ForwardResult `json:"last,omitempty"`
}

// Service is the Telegram call forwarder: the Telegram account, and the
// bridge that moves ringing cellular calls onto it and dials out from it.
type Service struct {
	account *Account
	bridge  *Bridge

	mu     sync.RWMutex
	config Config
}

// NewService starts the forwarder with the stored configuration. A
// configuration that is not valid is kept but leaves forwarding and dialing
// off, so a mistake in the file does not stop the application from starting.
func NewService(options ServiceOptions) (*Service, error) {
	if options.Phone == nil {
		return nil, errors.New("tgcall: a phone service is required")
	}
	service := &Service{account: NewAccount()}
	config := options.Config.Normalized()
	if err := config.Validate(); err != nil {
		logger.Warn("Telegram 通话配置无效，来电转接和外拨保持关闭", "err", err)
		config.Enabled, config.DialEnabled = false, false
	}
	service.config = config
	bridge, err := NewBridge(BridgeOptions{
		Phone: options.Phone, Telegram: service.account, Config: service.Config, DeviceLabel: options.DeviceLabel,
		PrepareDial: options.PrepareDial,
	})
	if err != nil {
		return nil, err
	}
	service.bridge = bridge
	service.account.Configure(config)
	return service, nil
}

// Config returns the configuration in use.
func (s *Service) Config() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	config := s.config
	config.Devices = append([]string(nil), config.Devices...)
	return config
}

// Configure validates and applies a new configuration.
func (s *Service) Configure(config Config) error {
	config = config.Normalized()
	if err := config.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	s.config = config
	s.mu.Unlock()
	s.account.Configure(config)
	return nil
}

// Account returns the Telegram account, for signing in and out.
func (s *Service) Account() *Account { return s.account }

// Status reports the account and the forwarded calls.
func (s *Service) Status() Status {
	active, last := s.bridge.Status()
	return Status{Account: s.account.Status(), Active: active, Last: last}
}

// Close ends any forwarded call and disconnects from Telegram.
func (s *Service) Close() {
	s.bridge.Close()
	s.account.Close()
}
