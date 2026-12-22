package device

import (
	"fmt"
	"strings"

	"github.com/yibaiba/hideck/pkg/logger"
)

const qmiTransportFailureRecoveryReason = "qmi_transport_failed"

// qmiErrorIndicatesTransportDown 判断错误是否表示 QMI 控制面传输已断开
// （设备节点消失 / qmi-proxy socket 断裂 / 连接关闭等），即重连前不可能成功的状态。
func qmiErrorIndicatesTransportDown(message string) bool {
	message = strings.ToLower(strings.TrimSpace(message))
	if message == "" {
		return false
	}
	for _, fragment := range []string{
		"broken pipe",
		"read failed: eof",
		"connection closed",
		"no such device",
		"no such file or directory",
		"write failed",
		"failed to open qmi device",
	} {
		if strings.Contains(message, fragment) {
			return true
		}
	}
	return false
}

// qmiErrorIndicatesModemQMIReset 判断错误是否表示「模组侧的 QMI 栈刚刚重启过」。
//
// 典型形态：控制口还在、AT 也正常，但 QMI 通道读到 EOF 或 connection closed
// （模组自己重启了 QMI 服务，旧 fd 作废）。这类错误在同一条通道上重试没有意义，
// 重开也要等模组把服务拉起来；而「控制口节点消失」不在此列——那种情况等重新
// 枚举即可，不需要复位模组。
func qmiErrorIndicatesModemQMIReset(message string) bool {
	message = strings.ToLower(strings.TrimSpace(message))
	if message == "" {
		return false
	}
	for _, fragment := range []string{
		"read failed: eof",
		"connection closed",
		"read failed: connection reset",
		"broken pipe",
	} {
		if strings.Contains(message, fragment) {
			return true
		}
	}
	return false
}

// handleTransportRecoveryExhausted 是唯一的传输层 exhausted 事件驱动重建入口：
// 仅当底层核心恢复彻底失败/设备节点消失时调用。
func (p *Pool) handleTransportRecoveryExhausted(worker *Worker, generation uint64, layer HealthLayer, reason string, err error) bool {
	if p == nil || worker == nil {
		return false
	}
	if current := p.GetWorker(worker.ID); current != worker {
		return false
	}
	if generation != 0 && worker.generation != 0 && generation != worker.generation {
		return false
	}
	if err == nil {
		err = fmt.Errorf("qmi recovery exhausted: %s", reason)
	}
	logger.Warn("传输核心恢复已彻底失败，调度 worker 重建",
		"device", worker.ID, "layer", layer, "reason", reason, "err", err)
	p.clearDesiredVoWiFiRecoverState(worker.ID)
	// QMI 控制面失步（模组侧 CTL 卡死）不是「重建 Worker」能解决的：新 Worker
	// 打开的仍是同一个已经错位的模组。重建前先让模组自己复位一次
	// （AT+CFUN=1,1）；复位被拒（射频策略/通话/冷却/AT 不可用）时照旧重建。
	opts := make([]func(*modemRebootRecoveryOptions), 0, 1)
	if layer == HealthLayerQMI {
		opts = append(opts, func(o *modemRebootRecoveryOptions) { o.resetModem = true })
	}
	return p.scheduleWorkerRecoveryWithTransportEvent(worker.ID, qmiTransportFailureRecoveryReason, &TransportRecoveryEvent{
		DeviceID:         worker.ID,
		WorkerGeneration: worker.generation,
		Kind:             TransportRecoveryEventRecoveryExhausted,
		Source:           string(layer) + ":recovery_exhausted:" + reason,
		Err:              err,
	}, opts...)
}

// maybeScheduleTransportRebuild applies the sliding-window guard before
// scheduling a worker rebuild. Over-cap devices are marked Failed instead of
// looping rebuilds.
func (p *Pool) maybeScheduleTransportRebuild(worker *Worker, layer HealthLayer, reason string, err error) bool {
	if p == nil || worker == nil {
		return false
	}
	if p.transportRecovery != nil && !p.transportRecovery.AllowRebuild(worker.ID) {
		logger.Warn("传输恢复重建超过滑窗上限，置 Failed 等待人工/重枚举",
			"device", worker.ID, "layer", layer, "reason", reason, "err", err)
		worker.RecordWatchdogEvent(WatchdogEvent{
			Layer:     layer,
			State:     HealthStateFailed,
			EventType: "transport_recovery_giveup",
			Reason:    reason,
			Err:       err,
		})
		return false
	}
	return p.handleTransportRecoveryExhausted(worker, worker.generation, layer, reason, err)
}
