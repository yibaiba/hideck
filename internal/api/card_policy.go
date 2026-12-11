package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/pkg/logger"
)

var errCardPolicyIdentityUnavailable = errors.New("SIM 身份未就绪，无法保存卡策略")

const cardPolicySavedRestartFailedCode = "card_policy_saved_restart_failed"
const cardPolicySavedMWIClearFailedCode = "card_policy_saved_mwi_clear_failed"

type cardPolicyStore interface {
	Get(string) (db.CardPolicy, error)
	Upsert(db.CardPolicy) error
	ClearMWIRejections(string) (bool, error)
}

type cardPolicyVoWiFiRestarter interface {
	RestartVoWiFiForICCID(string) ([]*device.VoWiFiStartTask, error)
}

type cardPolicyMWIRedetector interface {
	RedetectMWIForICCID(iccid string, reconnect bool) ([]*device.VoWiFiStartTask, error)
}

type databaseCardPolicyStore struct{}

func (databaseCardPolicyStore) Get(iccid string) (db.CardPolicy, error) {
	return db.GetCardPolicy(iccid)
}

func (databaseCardPolicyStore) Upsert(policy db.CardPolicy) error {
	return db.UpsertCardPolicy(policy)
}

func (databaseCardPolicyStore) ClearMWIRejections(iccid string) (bool, error) {
	return db.DeleteIMSMWIRejections(iccid)
}

func (s *Server) cardPolicyStore() cardPolicyStore {
	if s.cardPolicies != nil {
		return s.cardPolicies
	}
	return databaseCardPolicyStore{}
}

// patchCardPolicyForDevice 解析设备当前 ICCID，对 card_policies 行执行原地修改并落库。
// mutate 在 resolve 后的副本上改字段（source 会被强制为 "user"）。
func (s *Server) patchCardPolicyForDevice(deviceID string, mutate func(*db.CardPolicy)) (iccid string, applied bool, err error) {
	return s.patchCardPolicyForDeviceChecked(deviceID, func(p *db.CardPolicy) error {
		mutate(p)
		return nil
	})
}

// patchCardPolicyForDeviceChecked does not report the fields it set, so an
// automatic task running on the card gives up restoring all of its fields.
// Only tests call it and patchCardPolicyForDevice now; a caller that sets
// task-held fields uses patchCardPolicyFieldsForDevice.
func (s *Server) patchCardPolicyForDeviceChecked(deviceID string, mutate func(*db.CardPolicy) error) (iccid string, applied bool, err error) {
	return s.patchCardPolicyOnDevice(deviceID, func(p *db.CardPolicy) ([]string, error) {
		return nil, mutate(p)
	}, false)
}

// Card policy fields an automatic task holds for its run; a save reports the
// ones it set (see device.CardPolicyFieldClaim).
const (
	cardPolicyFieldAirplane = "airplane_enabled"
	cardPolicyFieldVoWiFi   = "vowifi_enabled"
	cardPolicyFieldNetwork  = "network_enabled"
)

// patchCardPolicyFieldsForDevice saves mutate's change and reports the
// task-held fields mutate returns: every field it assigned, even to the value
// already stored.
func (s *Server) patchCardPolicyFieldsForDevice(deviceID string, mutate func(*db.CardPolicy) ([]string, error)) (iccid string, applied bool, err error) {
	return s.patchCardPolicyOnDevice(deviceID, mutate, true)
}

func (s *Server) patchCardPolicyOnDevice(deviceID string, mutate func(*db.CardPolicy) ([]string, error), report bool) (iccid string, applied bool, err error) {
	worker := s.pool.GetWorker(deviceID)
	if worker == nil {
		return "", false, fmt.Errorf("设备未找到")
	}
	iccid = worker.CurrentICCID()
	if iccid == "" {
		return "", false, errCardPolicyIdentityUnavailable
	}
	// Read, changed and written under the card's commit lock: no other save of
	// the card lands in between.
	err = s.pool.WithCardPolicyCommit(iccid, func() error {
		p, err := s.cardPolicyStore().Get(iccid)
		if errors.Is(err, db.ErrCardPolicyNotFound) {
			// Keep the default in memory until the mutation has been validated.
			p = db.DefaultCardPolicy(iccid)
		} else if err != nil {
			return fmt.Errorf("获取卡策略失败: %w", err)
		}
		fields, err := mutate(&p)
		if err != nil {
			return err
		}
		p.Source = "user"
		db.NormalizeCardPolicy(&p)
		if err := s.cardPolicyStore().Upsert(p); err != nil {
			return fmt.Errorf("保存卡策略失败: %w", err)
		}
		if report {
			s.pool.NoteCardPolicySaved(iccid, fields...)
		}
		return nil
	})
	if err != nil {
		return iccid, false, err
	}
	return iccid, true, nil
}

func (s *Server) handleGetCardPolicy(c *gin.Context) {
	s.useGetCardPolicy(c)
}

func (s *Server) useGetCardPolicy(c businessContext) {
	iccid := c.Param("iccid")
	pol, err := s.cardPolicyStore().Get(iccid)
	if errors.Is(err, db.ErrCardPolicyNotFound) {
		// 未建档则返回默认模板（不落库，读端点保持只读语义）
		c.JSON(http.StatusOK, db.DefaultCardPolicy(iccid))
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, pol)
}

func (s *Server) handleListCardPolicies(c *gin.Context) {
	s.useListCardPolicies(c)
}

func (s *Server) useListCardPolicies(c businessContext) {
	var out []db.CardPolicy
	if db.DB != nil {
		if err := db.DB.Order("updated_at desc").Find(&out).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
	}
	c.JSON(http.StatusOK, gin.H{"policies": out})
}

type cardPolicyPatchRequest struct {
	NetworkEnabled        *bool   `json:"network_enabled"`
	VoWiFiEnabled         *bool   `json:"vowifi_enabled"`
	AirplaneEnabled       *bool   `json:"airplane_enabled"`
	IPVersion             *string `json:"ip_version"`
	APN                   *string `json:"apn"`
	PhoneMode             *string `json:"phone_mode"`
	DataStrategy          *string `json:"data_strategy"`
	VowifiUpstreamProxyID *string `json:"vowifi_upstream_proxy_id"`
	LocalPhoneOverride    *string `json:"local_phone_override"`
	MWIMode               *string `json:"mwi_mode"`
	RedetectMWI           bool    `json:"redetect_mwi"`
}

func (s *Server) handlePutCardPolicy(c *gin.Context) {
	s.usePutCardPolicy(c)
}

func (s *Server) usePutCardPolicy(c businessContext) {
	acquired, allowed := s.acquireBusinessMutation(c)
	if !allowed {
		return
	}
	// Released early too, before waiting for the reconnects this request registers.
	releaseOperation := sync.OnceFunc(acquired)
	defer releaseOperation()

	iccid := c.Param("iccid")
	var req cardPolicyPatchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	class, classifyErr := s.classifyLebaraUKForICCID(businessRequestContext(c), iccid)
	if classifyErr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "识别 Lebara UK 射频策略失败: " + classifyErr.Error()})
		return
	}
	if class.IsLebara {
		unlocksRadio := req.NetworkEnabled != nil && *req.NetworkEnabled
		if req.AirplaneEnabled != nil && !*req.AirplaneEnabled {
			unlocksRadio = true
		}
		if device.PhoneModeCampsOnCell(normalizePhoneMode(req.PhoneMode)) {
			unlocksRadio = true
		}
		if unlocksRadio {
			c.JSON(http.StatusConflict, gin.H{
				"error":   device.ErrLebaraUKRFLocked.Error(),
				"rf_lock": class.RFLock(),
			})
			return
		}
	}

	// The request alone is checked first: the row is then read, changed and
	// written under the card's commit lock, so no other save lands in between.
	var ipVersion, proxyID, phone, mwiMode string
	if req.IPVersion != nil {
		normalized, err := normalizeCardPolicyIPVersion(*req.IPVersion)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		ipVersion = normalized
	}
	if req.VowifiUpstreamProxyID != nil {
		id, err := normalizeCardVoWiFiUpstreamProxyID(*req.VowifiUpstreamProxyID)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		proxyID = id
	}
	if req.LocalPhoneOverride != nil {
		normalized, err := db.NormalizeManualPhoneNumber(*req.LocalPhoneOverride)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		phone = normalized
	}
	if req.MWIMode != nil {
		mwiMode = strings.ToLower(strings.TrimSpace(*req.MWIMode))
		if db.NormalizeMWIMode(mwiMode) != mwiMode {
			c.JSON(http.StatusBadRequest, gin.H{"error": "mwi_mode 只能是 auto、on 或 off"})
			return
		}
	}

	var pol db.CardPolicy
	var previousProxyID, previousMWIMode string
	if err := s.pool.WithCardPolicyCommit(iccid, func() error {
		var err error
		pol, err = s.cardPolicyStore().Get(iccid)
		if errors.Is(err, db.ErrCardPolicyNotFound) {
			pol = db.DefaultCardPolicy(iccid)
		} else if err != nil {
			return fmt.Errorf("获取卡策略失败: %w", err)
		}
		previousProxyID = pol.VowifiUpstreamProxyID
		previousMWIMode = db.NormalizeMWIMode(pol.MWIMode)
		if req.NetworkEnabled != nil {
			pol.NetworkEnabled = *req.NetworkEnabled
		}
		if req.VoWiFiEnabled != nil {
			pol.VoWiFiEnabled = *req.VoWiFiEnabled
		}
		if req.AirplaneEnabled != nil {
			pol.AirplaneEnabled = *req.AirplaneEnabled
		}
		if req.IPVersion != nil {
			pol.IPVersion = ipVersion
		}
		if req.APN != nil {
			pol.APN = strings.TrimSpace(*req.APN)
		}
		if req.PhoneMode != nil {
			pol.PhoneMode = normalizePhoneMode(req.PhoneMode)
		}
		if req.DataStrategy != nil {
			pol.DataStrategy = normalizeDataStrategy(req.DataStrategy)
		}
		if req.VowifiUpstreamProxyID != nil {
			pol.VowifiUpstreamProxyID = proxyID
		}
		if req.LocalPhoneOverride != nil {
			pol.LocalPhoneOverride = phone
		}
		if req.MWIMode != nil {
			pol.MWIMode = mwiMode
		}
		pol.Source = "user"
		if err := s.cardPolicyStore().Upsert(pol); err != nil {
			return err
		}
		var fields []string
		if req.AirplaneEnabled != nil {
			fields = append(fields, cardPolicyFieldAirplane)
		}
		if req.VoWiFiEnabled != nil {
			fields = append(fields, cardPolicyFieldVoWiFi)
		}
		if req.NetworkEnabled != nil {
			fields = append(fields, cardPolicyFieldNetwork)
		}
		s.pool.NoteCardPolicySaved(iccid, fields...)
		return nil
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if s.cardPolicySavedHook != nil {
		s.cardPolicySavedHook()
	}

	proxyChanged := req.VowifiUpstreamProxyID != nil && previousProxyID != pol.VowifiUpstreamProxyID && pol.VoWiFiEnabled
	reconnectFailed := func(err error, fields ...any) {
		logger.Warn("卡策略已保存，但 WiFi calling 重连失败", append([]any{"iccid", pol.ICCID, "err", err}, fields...)...)
		c.JSON(http.StatusInternalServerError, gin.H{
			"status":  "error",
			"code":    cardPolicySavedRestartFailedCode,
			"message": "卡策略已保存，但 WiFi calling 重连失败: " + err.Error(),
			"policy":  pol,
		})
	}

	// Choosing "on" re-detects MWI support by clearing the records left by an
	// explicit network rejection (405/489). The running registration still holds
	// that rejection in memory, so reconnect WiFi calling when a record was cleared.
	// Only identities stored in ims_mwi_rejections are known here; a message-summary
	// 489 left in the generic table before the upgrade expires with its registration.
	// Only a switch to "on" or the redetect button does this; saving "on" again
	// does not, and a device without a running runtime is not started (hideck#102).
	redetectMWI, mwiReconnect := false, false
	if pol.MWIMode == db.MWIModeOn && ((req.MWIMode != nil && previousMWIMode != db.MWIModeOn) || req.RedetectMWI) {
		redetectMWI = true
		cleared, err := s.cardPolicyStore().ClearMWIRejections(pol.ICCID)
		if err != nil {
			logger.Warn("卡策略已保存，但清除 MWI 拒绝记录失败", "iccid", pol.ICCID, "err", err)
			c.JSON(http.StatusInternalServerError, gin.H{
				"status":  "error",
				"code":    cardPolicySavedMWIClearFailedCode,
				"message": "卡策略已保存，但清除语音信箱不支持记录失败: " + err.Error(),
				"policy":  pol,
			})
			return
		}
		// The redetect button always reconnects: if the reconnect after an earlier
		// clear failed, the record is already gone and cleared alone would never retry.
		// A proxy change below reconnects anyway.
		mwiReconnect = (cleared || req.RedetectMWI) && pol.VoWiFiEnabled && !proxyChanged
		if cleared {
			logger.Info("已清除 MWI 拒绝记录，重新检测语音信箱提示", "iccid", pol.ICCID, "reconnect", mwiReconnect || proxyChanged)
		}
	}

	var restarts []*device.VoWiFiStartTask
	if proxyChanged {
		tasks, err := s.restartVoWiFiForCardPolicy(pol.ICCID)
		if err != nil {
			reconnectFailed(err, "upstream_proxy_id", pol.VowifiUpstreamProxyID, "proxy_changed", true)
			return
		}
		restarts = append(restarts, tasks...)
	}
	// The card's local MWI backoff is cleared in the host-held state before an
	// MWI reconnect, so the new runtime starts from it; after a proxy reconnect
	// the wake reaches the new runtime. A network wait or MWI stop state still
	// applies.
	// With a proxy change the MWI reset waits for that reconnect, as it did
	// when the reconnect was synchronous: an old runtime still exiting could
	// otherwise record a new backoff for the new one.
	mwiAfterProxy := redetectMWI && proxyChanged
	if redetectMWI && !mwiAfterProxy {
		tasks, err := s.redetectMWIForCardPolicy(pol.ICCID, mwiReconnect)
		if err != nil {
			reconnectFailed(err, "redetect_mwi", true)
			return
		}
		restarts = append(restarts, tasks...)
	}
	if len(restarts) == 0 && !mwiAfterProxy {
		c.JSON(http.StatusOK, pol)
		return
	}

	// As the reconnect endpoint: wait within the budget outside the business
	// lock and its MBN read lease; 200 once every restart returned, 202 while
	// one still runs, 409 when a later operation took one over.
	releaseOperation()
	ctx, cancel := context.WithTimeout(businessRequestContext(c), voWiFiStartWaitBudget)
	defer cancel()
	pending := make([]gin.H, 0, len(restarts))
	for _, task := range restarts {
		err := s.pool.WaitVoWiFiStart(ctx, task)
		logger.Info("卡策略保存后的 WiFi calling 重连结果", "iccid", pol.ICCID, "device", task.DeviceID, "generation", task.Generation, "err", err)
		switch {
		case err == nil:
		case errors.Is(err, device.ErrVoWiFiStartPending):
			pending = append(pending, gin.H{"device": task.DeviceID, "task_generation": task.Generation})
		case errors.Is(err, device.ErrVoWiFiStartSuperseded):
			c.JSON(http.StatusConflict, gin.H{
				"status":  "error",
				"code":    "VOWIFI_START_SUPERSEDED",
				"message": "卡策略已保存，WiFi calling 重连被后续操作取代，运行时以后续操作为准: " + err.Error(),
				"policy":  pol,
			})
			return
		case errors.Is(err, device.ErrVoWiFiOldTaskExiting):
			c.JSON(http.StatusConflict, gin.H{
				"status":  "error",
				"code":    "VOWIFI_OLD_TASK_EXITING",
				"message": "卡策略已保存，但旧 VoWiFi 任务尚未退出，运行时未应用，请稍后重试: " + err.Error(),
				"policy":  pol,
			})
			return
		default:
			reconnectFailed(err, "device", task.DeviceID, "generation", task.Generation)
			return
		}
	}
	// Not while the proxy reconnect still runs: the old runtime may still
	// record a backoff, and the reconnect may yet fail.
	if mwiAfterProxy && len(pending) == 0 {
		if _, err := s.redetectMWIForCardPolicy(pol.ICCID, false); err != nil {
			reconnectFailed(err, "redetect_mwi", true)
			return
		}
	}
	if len(pending) > 0 {
		message := "卡策略已保存，WiFi calling 正在重连，连接结果见设备状态"
		if mwiAfterProxy {
			message += "；语音信箱提示没有重新检测，连上后请再点一次"
		}
		c.JSON(http.StatusAccepted, gin.H{
			"status":  "pending",
			"message": message,
			"policy":  pol,
			"tasks":   pending,
		})
		return
	}
	c.JSON(http.StatusOK, pol)
}

func (s *Server) restartVoWiFiForCardPolicy(iccid string) ([]*device.VoWiFiStartTask, error) {
	if s.cardPolicyRestarter != nil {
		return s.cardPolicyRestarter.RestartVoWiFiForICCID(iccid)
	}
	if s.pool == nil {
		return nil, errors.New("设备池未初始化")
	}
	return s.pool.RestartVoWiFiForICCID(iccid)
}

func (s *Server) redetectMWIForCardPolicy(iccid string, reconnect bool) ([]*device.VoWiFiStartTask, error) {
	if s.cardPolicyMWIRedetector != nil {
		return s.cardPolicyMWIRedetector.RedetectMWIForICCID(iccid, reconnect)
	}
	if s.pool == nil {
		// Only tests run without a pool; resetting nothing is not a failure.
		if !reconnect {
			return nil, nil
		}
		return nil, errors.New("设备池未初始化")
	}
	return s.pool.RedetectMWIForICCID(iccid, reconnect)
}

func normalizeCardVoWiFiUpstreamProxyID(value string) (string, error) {
	id := db.NormalizeVoWiFiUpstreamProxyID(value)
	if id == "" || id == db.VoWiFiUpstreamProxyDirect {
		return id, nil
	}
	proxy, err := db.GetUpstreamProxyByID(id)
	if err != nil {
		return "", err
	}
	if proxy == nil {
		return "", fmt.Errorf("前置代理 %s 不存在", id)
	}
	if !proxy.Enabled {
		return "", fmt.Errorf("前置代理 %s 已禁用", id)
	}
	return proxy.ID, nil
}

func normalizeCardPolicyIPVersion(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	v4, v6, err := config.ResolveIPFamily(value)
	if err != nil {
		return "", err
	}
	switch {
	case v4 && v6:
		return "v4v6", nil
	case v6:
		return "v6", nil
	default:
		return "v4", nil
	}
}

func writeCardPolicyMutationError(c businessContext, err error) {
	if writeLebaraUKRFLockError(c, err) {
		return
	}
	status := http.StatusInternalServerError
	var unsupportedMode *device.PhoneModeUnsupportedError
	switch {
	case errors.Is(err, errCardPolicyIdentityUnavailable), errors.Is(err, errModemVoiceCallActive):
		status = http.StatusConflict
	case errors.As(err, &unsupportedMode):
		status = http.StatusUnprocessableEntity
	}
	c.JSON(status, gin.H{"status": "error", "message": err.Error()})
}
