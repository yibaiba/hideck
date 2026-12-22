package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/esim"
)

func TestSwitchConflictDoesNotQueueAnotherProfileChange(t *testing.T) {
	pool := device.NewPool(&config.Config{})
	t.Cleanup(func() { _ = pool.Shutdown() })
	mgr := esim.NewManagerWithChannelFactoryCallbacks("dev", nil, nil, esim.ChannelFactorySwitchCallbacks{})
	mgr.SetSwitchLeaseAcquirer(func(esim.SwitchOperation, string) (func(), error) {
		return nil, device.ErrESIMSwitching
	})
	injectWorker(pool, &device.Worker{ID: "dev", EsimMgr: mgr})
	s := &Server{pool: pool}
	for _, handle := range []func(*gin.Context){s.handleEsimSwitchProfile, s.handleEsimDisableProfile} {
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Params = gin.Params{{Key: "device_id", Value: "dev"}}
		ctx.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"iccid":"8986000000000000001"}`))
		ctx.Request.Header.Set("Content-Type", "application/json")
		handle(ctx)
		var result struct {
			Code string
			Busy bool
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if recorder.Code != http.StatusConflict || result.Code != "ESIM_SWITCHING" || result.Busy {
			t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body)
		}
	}
}
