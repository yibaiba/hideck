package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/vowifihost"
	"github.com/yibaiba/hideck/pkg/logger"

	"github.com/gin-gonic/gin"
)

func (s *Server) useDeviceMgmtStartNetwork(c businessContext) {
	deviceID := deviceIDParam(c)
	if deviceID == "" || s == nil || s.pool == nil {
		c.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "设备参数无效"})
		return
	}
	releaseMutation := s.pool.AcquireManagedDeviceMutation(deviceID)
	defer releaseMutation()
	s.useDeviceMgmtStartNetworkLocked(c, deviceID)
}

func (s *Server) useDeviceMgmtStartNetworkLocked(c businessContext, deviceID string) {
	worker := s.pool.GetWorker(deviceID)
	if worker == nil {
		c.JSON(http.StatusNotFound, gin.H{"status": "error", "message": "设备未找到"})
		return
	}
	nc := worker.NetworkController()
	if nc == nil {
		c.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "当前设备不支持网络控制"})
		return
	}
	if s.pool.VoWiFiInUse(deviceID) && !device.PhoneModeCampsOnCell(worker.Config.PhoneMode) {
		c.JSON(http.StatusConflict, gin.H{"status": "error", "message": "VoWiFi 运行中，无法启动数据网络"})
		return
	}
	if err := worker.StartNetwork(); err != nil {
		if writeLebaraUKRFLockError(c, err) {
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "message": "启动数据网络失败: " + err.Error()})
		return
	}
	go s.refreshManagedWorkerRuntime(worker, "start_network")
	c.JSON(http.StatusOK, gin.H{
		"status":            "ok",
		"message":           "数据网络已启动",
		"device":            deviceID,
		"network_connected": worker.NetworkConnected(),
		"private_ip":        nc.GetPrivateIP(),
		"private_ipv6":      nc.GetPrivateIPv6(),
		"public_ip":         worker.GetCachedIP(),
		"public_ipv6":       worker.GetCachedIPv6(),
	})
}

func (s *Server) useDeviceMgmtStopNetwork(c businessContext) {
	deviceID := deviceIDParam(c)
	if deviceID == "" || s == nil || s.pool == nil {
		c.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "设备参数无效"})
		return
	}
	releaseMutation := s.pool.AcquireManagedDeviceMutation(deviceID)
	defer releaseMutation()
	s.useDeviceMgmtStopNetworkLocked(c, deviceID)
}

func (s *Server) useDeviceMgmtStopNetworkLocked(c businessContext, deviceID string) {
	worker := s.pool.GetWorker(deviceID)
	if worker == nil {
		c.JSON(http.StatusNotFound, gin.H{"status": "error", "message": "设备未找到"})
		return
	}
	nc := worker.NetworkController()
	if nc == nil {
		c.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "当前设备不支持网络控制"})
		return
	}
	if err := worker.StopNetwork(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "message": "停止数据网络失败: " + err.Error()})
		return
	}
	go s.refreshManagedWorkerRuntime(worker, "stop_network")
	c.JSON(http.StatusOK, gin.H{
		"status":            "ok",
		"message":           "数据网络已停止",
		"device":            deviceID,
		"network_connected": worker.NetworkConnected(),
		"private_ip":        "",
		"private_ipv6":      "",
		"public_ip":         "",
		"public_ipv6":       "",
	})
}

// voWiFiStartWaitBudget bounds how long an enable or reconnect request waits
// for its start after releasing the device locks.
var voWiFiStartWaitBudget = 40 * time.Second

// voWiFiStart is a start registered under the device locks, answered by
// respondVoWiFiStart once they are released.
type voWiFiStart struct {
	task      *device.VoWiFiStartTask
	message   string
	errPrefix string
	saved     bool // the request saved the card policy before the start
}

// startVoWiFiLocked writes the response itself and returns nil when nothing
// runs in the background.
func (s *Server) startVoWiFiLocked(c businessContext, deviceID string) *voWiFiStart {
	if deviceID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "请指定设备 ID"})
		return nil
	}

	if s.pool == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"status": "error", "message": "服务未就绪"})
		return nil
	}

	// The policy is saved: the start is accepted for the pool, not for this
	// HTTP request, and a client that disconnects does not cancel it.
	task, err := s.pool.StartVoWiFiAsync(nil, deviceID, "api_enable")
	if errors.Is(err, device.ErrVoWiFiOldTaskExiting) {
		writeVoWiFiOldTaskExiting(c, deviceID, err)
		return nil
	}
	if errors.Is(err, device.ErrVoWiFiStartSuperseded) {
		c.JSON(http.StatusConflict, gin.H{
			"status":  "error",
			"code":    "VOWIFI_START_SUPERSEDED",
			"message": "设置已保存，启动在准备期间被后续操作取代，运行时以后续操作为准: " + err.Error(),
			"device":  deviceID,
		})
		return nil
	}
	if err != nil {
		writeVoWiFiSavedFailure(c, deviceID, "VoWiFi 启用失败，运行时未应用", err)
		return nil
	}

	message := "VoWiFi 已启用，设备已进入飞行模式"
	if worker := s.pool.GetWorker(deviceID); worker != nil && worker.Config.PhoneMode == "cellular" {
		if worker.Config.NetworkEnabled || worker.Config.DataStrategy == "always" {
			message = "蜂窝数据通话已启用"
		} else {
			message = "蜂窝模式已设置，会正常驻网。打开「网络」后才会走流量"
		}
	}
	if task == nil {
		c.JSON(http.StatusOK, gin.H{
			"status":  "ok",
			"message": message,
			"device":  deviceID,
		})
		return nil
	}
	return &voWiFiStart{task: task, message: message, errPrefix: "VoWiFi 启用失败: ", saved: true}
}

// cardPolicySavedVoWiFiFailedCode marks a VoWiFi request whose card policy is
// saved but whose runtime step failed; clients reload the saved policy.
const cardPolicySavedVoWiFiFailedCode = "card_policy_saved_vowifi_failed"

// writeVoWiFiSavedFailure answers a request whose card policy is saved but
// whose runtime step failed: an old task that did not exit is a 409 as
// elsewhere, any other failure a 500 that says the settings are saved and
// what happened to the runtime.
func writeVoWiFiSavedFailure(c businessContext, deviceID, what string, err error) {
	if errors.Is(err, device.ErrVoWiFiOldTaskExiting) || vowifihost.IsOldTaskRunning(err) {
		writeVoWiFiOldTaskExiting(c, deviceID, err)
		return
	}
	c.JSON(http.StatusInternalServerError, gin.H{
		"status":  "error",
		"code":    cardPolicySavedVoWiFiFailedCode,
		"message": "设置已保存，" + what + ": " + err.Error(),
		"device":  deviceID,
	})
}

// writeVoWiFiOldTaskExiting answers a request whose policy is saved while an
// earlier VoWiFi command still holds the modem.
func writeVoWiFiOldTaskExiting(c businessContext, deviceID string, err error) {
	c.JSON(http.StatusConflict, gin.H{
		"status":  "error",
		"code":    "VOWIFI_OLD_TASK_EXITING",
		"message": "设置已保存，旧 VoWiFi 任务尚未退出，运行时未应用，请稍后重试: " + err.Error(),
		"device":  deviceID,
	})
}

// respondVoWiFiStart waits for the start within the budget: 200 once the start
// command returned (the point main answered at), 202 while it still runs, 409
// when a later operation took it over or the old task did not exit in time,
// 500 when it failed.
func (s *Server) respondVoWiFiStart(c businessContext, start *voWiFiStart) {
	ctx, cancel := context.WithTimeout(businessRequestContext(c), voWiFiStartWaitBudget)
	defer cancel()
	task := start.task
	waitStart := time.Now()
	err := s.pool.WaitVoWiFiStart(ctx, task)
	logger.Info("VoWiFi 开启/重连请求结果", "device", task.DeviceID, "generation", task.Generation,
		"wait_ms", time.Since(waitStart).Milliseconds(), "err", err)
	body := gin.H{"device": task.DeviceID, "task_generation": task.Generation}
	switch {
	case err == nil:
		body["status"], body["message"] = "ok", start.message
		c.JSON(http.StatusOK, body)
	case errors.Is(err, device.ErrVoWiFiStartSuperseded):
		body["status"], body["code"] = "error", "VOWIFI_START_SUPERSEDED"
		body["message"] = start.errPrefix + err.Error()
		if start.saved {
			body["message"] = "设置已保存，启动被后续操作取代，运行时以后续操作为准: " + err.Error()
		}
		c.JSON(http.StatusConflict, body)
	case errors.Is(err, device.ErrVoWiFiOldTaskExiting):
		body["status"], body["code"] = "error", "VOWIFI_OLD_TASK_EXITING"
		body["message"] = start.errPrefix + "旧 VoWiFi 任务未在期限内退出，运行时未应用: " + err.Error()
		if start.saved {
			body["message"] = "设置已保存，旧 VoWiFi 任务未在期限内退出，运行时未应用: " + err.Error()
		}
		c.JSON(http.StatusConflict, body)
	case errors.Is(err, device.ErrVoWiFiStartPending):
		body["status"], body["message"] = "pending", "正在连接 VoWiFi，连接结果见设备状态"
		c.JSON(http.StatusAccepted, body)
	default:
		body["status"], body["message"] = "error", start.errPrefix+err.Error()
		if start.saved {
			body["code"] = cardPolicySavedVoWiFiFailedCode
			body["message"] = "设置已保存，" + strings.TrimSuffix(start.errPrefix, ": ") + "，运行时未应用: " + err.Error()
		}
		c.JSON(http.StatusInternalServerError, body)
	}
}

// useVoWiFiDisableLocked turns VoWiFi off; saved tells that the request
// already saved the card policy, which a failure then says.
func (s *Server) useVoWiFiDisableLocked(c businessContext, deviceID string, saved bool) {
	if s.pool == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"status": "error", "message": "服务未就绪"})
		return
	}

	if err := s.pool.DisableVoWiFi(deviceID); err != nil {
		if saved {
			what := "VoWiFi 关闭失败，运行时未应用"
			if vowifihost.IsCleanupOnlyError(err) {
				what = "VoWiFi 已停止，本地资源清理失败" // the runner exited; only a local resource is left
			}
			writeVoWiFiSavedFailure(c, deviceID, what, err)
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{
			"status":  "error",
			"message": "VoWiFi 禁用失败: " + err.Error(),
			"device":  deviceID,
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"status":  "ok",
		"message": "VoWiFi 已禁用",
		"device":  deviceID,
	})
}
