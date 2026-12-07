package device

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yibaiba/hideck/internal/cardpolicy"
	"github.com/yibaiba/hideck/pkg/logger"
)

func TestDesiredVoWiFiLogsOnlyWhenSoftwareServiceIsWanted(t *testing.T) {
	const logCaseEnv = "HIDECK_TEST_SWU_POLICY_LOG"
	if scenario := os.Getenv(logCaseEnv); scenario != "" {
		logger.Setup(logger.LogConfig{Filename: filepath.Join(t.TempDir(), "app.log")})
		enabled := scenario != "disabled"
		p := newDesiredVoWiFiTestPool(t, "dev", enabled, "460030000000001")
		defer p.cancel()
		mode := "wifi"
		if scenario == "native" {
			mode = "volte"
		} else if scenario == "modem_voice" {
			mode = "modem_voice"
		}
		p.GetWorker("dev").Config.PhoneMode = mode
		p.GetWorker("dev").state.Identity.NativeMCC = "460"
		p.GetWorker("dev").state.Identity.NativeMNC = "03"
		p.SetPolicyResolver(&stubPolicyResolver{pol: cardpolicy.Policy{
			ICCID: "iccid-dev", PhoneMode: mode, VoWiFiEnabled: enabled,
		}})
		for range 2 {
			if p.shouldReconcileVoWiFi(p.GetWorker("dev")) {
				t.Fatal("unexpected software IMS recovery on blocked MCC")
			}
		}
		_ = logger.ZapLogger().Sync()
		return
	}
	for _, scenario := range []string{"native", "modem_voice", "disabled", "enabled"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDesiredVoWiFiLogsOnlyWhenSoftwareServiceIsWanted$", "-test.timeout=60s")
			cmd.Env = append(os.Environ(), logCaseEnv+"="+scenario)
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("log probe failed: %v\n%s", err, output)
			}
			warned := strings.Contains(string(output), "VOWIFI_DESIRED_RECOVER_SKIPPED_POLICY")
			if warned != (scenario == "enabled") {
				t.Fatalf("unexpected software IMS policy warning for %s: warned=%v\n%s", scenario, warned, output)
			}
		})
	}
}
