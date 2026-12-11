package api

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/yibaiba/hideck/internal/backend"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/modem"
)

func TestFlightModeSuccessMessageUsesRequestedState(t *testing.T) {
	tests := []struct {
		name    string
		enabled bool
		want    string
	}{
		{name: "enable", enabled: true, want: "飞行模式已开启"},
		{name: "disable", enabled: false, want: "飞行模式已关闭"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := flightModeSuccessMessage(tt.enabled); got != tt.want {
				t.Fatalf("flightModeSuccessMessage(%v)=%q want %q", tt.enabled, got, tt.want)
			}
		})
	}
}

func TestSetWorkerFlightModeFailsWhenBackendMissingEvenWithATModem(t *testing.T) {
	m, err := modem.New(config.DeviceConfig{
		ID:            "dev-qmi",
		DeviceBackend: "qmi",
		ATPort:        "/dev/ttyUSB-test",
	})
	if err != nil {
		t.Fatalf("modem.New() error = %v", err)
	}

	_, _, err = setWorkerFlightMode(context.Background(), &device.Worker{Modem: m}, false)
	if err == nil {
		t.Fatal("setWorkerFlightMode() error = nil, want backend initialization error")
	}
	if !strings.Contains(err.Error(), "设备后端未初始化") {
		t.Fatalf("setWorkerFlightMode() error = %q, want backend initialization error", err.Error())
	}
	if strings.Contains(err.Error(), "AT 管理器") || strings.Contains(err.Error(), "AT 端口") {
		t.Fatalf("setWorkerFlightMode() error = %q, must not come from legacy AT fallback", err.Error())
	}
}

// staleFlightModeBackend 模拟「SetOperatingMode 已经成功、GetOperatingMode 还读回
// 切换前旧值」的模组：前 staleReads 次读回返回 staleValue，之后返回 settled
// （hasSettled 为 false 时返回最后一次 SetOperatingMode 的模式）。
type staleFlightModeBackend struct {
	*ussdDeviceBackendStub
	staleReads int
	staleValue backend.OperatingMode
	// ModeLowPower 的值恰好是 0，不能拿零值当「未设置」，因此单独给个开关。
	hasSettled bool
	settled    backend.OperatingMode
	readErr    error
	setErr     error
	modes      []backend.OperatingMode
	reads      int
}

func (s *staleFlightModeBackend) SetOperatingMode(_ context.Context, mode backend.OperatingMode) error {
	if s.setErr != nil {
		return s.setErr
	}
	s.modes = append(s.modes, mode)
	return nil
}

func (s *staleFlightModeBackend) GetOperatingMode(_ context.Context) (backend.OperatingMode, error) {
	s.reads++
	if s.readErr != nil {
		return backend.ModeOnline, s.readErr
	}
	if s.reads <= s.staleReads {
		return s.staleValue, nil
	}
	if s.hasSettled {
		return s.settled, nil
	}
	if len(s.modes) == 0 {
		return backend.ModeOnline, nil
	}
	return s.modes[len(s.modes)-1], nil
}

// 读回重试之间不要真的等 300ms。
func shortenFlightModeReadbackInterval(t *testing.T) {
	t.Helper()
	orig := flightModeReadbackInterval
	flightModeReadbackInterval = time.Millisecond
	t.Cleanup(func() { flightModeReadbackInterval = orig })
}

// SetOperatingMode 成功但读回滞后时，响应必须收敛到目标射频状态：旧实现直接
// 返回滞后读到的值，于是出现 {"flight_mode":false,"operating_mode":1} 却写着
// 「飞行模式已开启」这种自相矛盾的结果。
func TestSetWorkerFlightModeRetriesStaleReadback(t *testing.T) {
	shortenFlightModeReadbackInterval(t)
	be := &staleFlightModeBackend{
		ussdDeviceBackendStub: &ussdDeviceBackendStub{},
		staleReads:            1,
		staleValue:            backend.ModeOnline, // 打开飞行之前的值
	}
	worker := &device.Worker{ID: "dev-qmi", Backend: be}

	mode, flight, err := setWorkerFlightMode(context.Background(), worker, true)
	if err != nil {
		t.Fatalf("setWorkerFlightMode() error = %v", err)
	}
	if mode != int(backend.ModeRFOff) || !flight {
		t.Fatalf("mode=%d flight=%v, want %d/true", mode, flight, int(backend.ModeRFOff))
	}
	if be.reads != 2 {
		t.Fatalf("reads=%d, want 2（第一次读到旧值后应重试）", be.reads)
	}
	if len(be.modes) != 1 || be.modes[0] != backend.ModeRFOff {
		t.Fatalf("modes=%v, want a single ModeRFOff", be.modes)
	}
}

// 关飞行方向同理：读回滞后会一直报 ModeRFOff。
func TestSetWorkerFlightModeRetriesStaleReadbackWhenTurningRadioOn(t *testing.T) {
	shortenFlightModeReadbackInterval(t)
	be := &staleFlightModeBackend{
		ussdDeviceBackendStub: &ussdDeviceBackendStub{},
		staleReads:            2,
		staleValue:            backend.ModeRFOff,
	}
	worker := &device.Worker{ID: "dev-qmi", Backend: be}

	mode, flight, err := setWorkerFlightMode(context.Background(), worker, false)
	if err != nil {
		t.Fatalf("setWorkerFlightMode() error = %v", err)
	}
	if mode != int(backend.ModeOnline) || flight {
		t.Fatalf("mode=%d flight=%v, want %d/false", mode, flight, int(backend.ModeOnline))
	}
	if be.reads != 3 {
		t.Fatalf("reads=%d, want 3", be.reads)
	}
}

// 模组不接受 PersistLow 时会降级到 LowPower（CFUN=0）：它与 RFOff 一样表示射频
// 已关，应当按实测值回复，而不是硬写成请求的 RFOff。
func TestSetWorkerFlightModeAcceptsLowPowerAsFlightOn(t *testing.T) {
	shortenFlightModeReadbackInterval(t)
	be := &staleFlightModeBackend{
		ussdDeviceBackendStub: &ussdDeviceBackendStub{},
		hasSettled:            true,
		settled:               backend.ModeLowPower,
	}
	worker := &device.Worker{ID: "dev-qmi", Backend: be}

	mode, flight, err := setWorkerFlightMode(context.Background(), worker, true)
	if err != nil {
		t.Fatalf("setWorkerFlightMode() error = %v", err)
	}
	if mode != int(backend.ModeLowPower) || !flight {
		t.Fatalf("mode=%d flight=%v, want %d/true（实测值优先）", mode, flight, int(backend.ModeLowPower))
	}
	if be.reads != 1 {
		t.Fatalf("reads=%d, want 1（第一次就已收敛）", be.reads)
	}
}

// 重试耗尽或读回一直失败时按目标值回复：切换本身已经成功，返回旧值只会让前端
// 显示错状态。
func TestSetWorkerFlightModeFallsBackToTargetWhenReadbackNeverConverges(t *testing.T) {
	shortenFlightModeReadbackInterval(t)
	cases := []struct {
		name string
		be   *staleFlightModeBackend
	}{
		{"never converges", &staleFlightModeBackend{
			ussdDeviceBackendStub: &ussdDeviceBackendStub{},
			staleReads:            flightModeReadbackTries,
			staleValue:            backend.ModeOnline,
		}},
		{"readback keeps failing", &staleFlightModeBackend{
			ussdDeviceBackendStub: &ussdDeviceBackendStub{},
			readErr:               errors.New("AT timeout"),
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			worker := &device.Worker{ID: "dev-qmi", Backend: tc.be}
			mode, flight, err := setWorkerFlightMode(context.Background(), worker, true)
			if err != nil {
				t.Fatalf("setWorkerFlightMode() error = %v", err)
			}
			if mode != int(backend.ModeRFOff) || !flight {
				t.Fatalf("mode=%d flight=%v, want %d/true", mode, flight, int(backend.ModeRFOff))
			}
			if tc.be.reads != flightModeReadbackTries {
				t.Fatalf("reads=%d, want %d", tc.be.reads, flightModeReadbackTries)
			}
		})
	}
}

// 切换本身失败时仍然按原样报错，不能因为「按目标值回复」的兜底被吞掉。
func TestSetWorkerFlightModePropagatesSetError(t *testing.T) {
	shortenFlightModeReadbackInterval(t)
	be := &staleFlightModeBackend{
		ussdDeviceBackendStub: &ussdDeviceBackendStub{},
		setErr:                errors.New("CFUN rejected"),
	}
	worker := &device.Worker{ID: "dev-qmi", Backend: be}

	if _, _, err := setWorkerFlightMode(context.Background(), worker, true); err == nil {
		t.Fatal("setWorkerFlightMode() error = nil, want the SetOperatingMode failure")
	}
	if be.reads != 0 {
		t.Fatalf("reads=%d, 切换失败后不应再读回", be.reads)
	}
}
