package device

// 打开 QMI 控制口之前，先确认模组自己已经开机完成。
//
// 背景（大疆 Cellular Dongle / 佰旺 EG25G-QDC507 / IG830 冷启动实测）：
// USB 枚举完成后，AT 口（ttyUSB*）、qmi_wwan 网卡和 /dev/cdc-wdm* 会先出现，
// 而模组内部的 QMI 服务（CTL/DMS/UIM/NAS）还要几十秒才就绪。这个窗口里申请
// client ID 会变成：
//
//   * 请求在模组侧排队 → 本地超时 → 应答迟到；
//   * 迟到的应答被配给下一笔事务（qmicli 报
//     "Unexpected response of type 0x0027 ... request of type 0x0022"）；
//   * CTL 通道从此错位，重开设备、重绑 qmi_wwan 都不恢复，只有复位模组才行。
//
// 所以先用 AT 口判断「模组是否已经开机完成」，没完成就等着，期间完全不碰
// cdc-wdm——等待不会在模组侧留下挂起事务，这才是避免失步的关键。判据是 AT
// 能应答且 SIM 已经就绪（+CPIN: READY）：SIM 初始化本身要求模组的 UIM 服务
// 在线，对高通平台模组是一个与厂商无关的通用信号。
//
// 这道门是「尽力而为」的，任何无法探测的情况都直接放行，保持原有行为：
//   * 设备没有 AT 口（纯 QMI / MBIM 模组）；
//   * AT 口存在但被本进程的 AT 管理器独占且尚未就绪；
//   * 进程正在退出。
// 只有「AT 无应答」「SIM 尚未初始化」才等待。
//
// 「自报就绪之后还要观察多久」（稳定窗口）用来躲开部分模组在 CPIN READY 之后
// 还会自我重启一次 QMI 栈的竞态；窗口长度按模组画像选择，见
// modem_boot_profile.go 的 qmiBootGateSettlePlan。

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/yibaiba/hideck/internal/backend"

	"github.com/yibaiba/hideck/pkg/logger"
)

const (
	// qmiBootGateQuickBudget 是 worker 启动路径上的一次试探预算：模组早就
	// 开机完成的设备在第一次探测就通过，只有冷启动才需要等待。
	qmiBootGateQuickBudget = 2500 * time.Millisecond
	// qmiBootGateRetryBudget 是重试循环里每轮等待模组开机完成的上限。
	// 必须大于稳定窗口，否则窗口永远等不满。
	qmiBootGateRetryBudget = 75 * time.Second
	// qmiBootGatePollInterval 是两次探测之间的间隔。
	qmiBootGatePollInterval = 2 * time.Second
	// qmiBootGateATTimeout 是单条 AT 探测指令的超时。
	qmiBootGateATTimeout = 3 * time.Second
	// qmiBootGateCFUNQueryInterval 是稳定窗口内检查射频状态的间隔（每 N 次
	// 轮询查一次 AT+CFUN?，避免窗口内 AT 流量过大）。
	qmiBootGateCFUNQueryInterval = 4
)

// qmiBootGateStatFn 便于测试替换。
var qmiBootGateStatFn = os.Stat

// qmiModemBootProbe 描述一次开机探测的结果。
type qmiModemBootProbe struct {
	Ready   bool
	State   string
	Skipped bool // 无法/无需探测，按就绪处理
	ATPort  string
	CFUN    int // -1 表示本次没有查询
}

// qmiBootReadySince 记录每个 Worker 的「连续 ready 起点」，用于稳定窗口判定。
func (w *Worker) qmiBootReadySince(now time.Time) time.Time {
	w.qmiBootGateMu.Lock()
	defer w.qmiBootGateMu.Unlock()
	if w.qmiBootGateReady.IsZero() {
		w.qmiBootGateReady = now
	}
	return w.qmiBootGateReady
}

func (w *Worker) resetQMIBootReady() {
	w.qmiBootGateMu.Lock()
	w.qmiBootGateReady = time.Time{}
	w.qmiBootGateMu.Unlock()
}

// waitQMIModuleBootReady 在 budget 内等待模组开机完成。
// 返回 true 表示可以打开 QMI 控制口（含「无需探测」的情况）。
func (p *Pool) waitQMIModuleBootReady(ctx context.Context, worker *Worker, budget time.Duration) bool {
	if p == nil || worker == nil {
		return true
	}
	if ctx == nil {
		ctx = p.ctx
	}
	if budget <= 0 {
		budget = qmiBootGateQuickBudget
	}

	deadline := time.Now().Add(budget)
	settleWindow, settleProfile := p.qmiBootGateSettlePlan(worker)
	needsSettle := p.qmiBootGateNeedsSettleWindow(worker, settleWindow)
	probe := p.probeQMIModuleBoot(ctx, worker)
	cfunQueries := 0
	for {
		if probe.Ready {
			if probe.Skipped && probe.State != "no_at_port" {
				logger.Debug(fmt.Sprintf("[%s] 跳过 QMI 开机就绪门：%s", worker.ID, probe.State))
			}
			if probe.Skipped {
				return true
			}
			if !needsSettle {
				// 模组早就枚举完成（例如只是重启了 hideck），直接放行。
				return true
			}
			// 「自报就绪」之后还要连续稳定 settleWindow 才算开机完成，
			// 躲开慢启动模组在 CPIN READY 之后的那次模组级 QMI 重启。
			since := worker.qmiBootReadySince(time.Now())
			if settled := time.Since(since); settled >= settleWindow {
				logger.Info(fmt.Sprintf("[%s] 模组已稳定就绪，开始打开 QMI 控制口", worker.ID),
					"at_port", probe.ATPort,
					"cfun", probe.CFUN,
					"settled", settled.Round(time.Second).String(),
					"settle_window", settleWindow.String(),
					"settle_profile", settleProfile,
					"radio_expected_off", bootGateRadioExpectedOff(worker))
				return true
			}
			// 窗口内抽查射频状态：判据是「模组是否收敛到本进程期望的射频模式」，
			// 而不是「必须 online」。恢复期 hideck 自己会经 connect_hold_rf /
			// 飞行策略把射频扣成 CFUN=4（或降级 CFUN=0）——那是服务请求的正确
			// 状态，不能当成「模组还没就绪」去重置窗口（否则与策略层互斥，窗口
			// 永远计不满）。这与模组型号无关，任何会扣留射频的部署都适用。
			cfunQueries++
			if cfunQueries%qmiBootGateCFUNQueryInterval == 0 {
				if cfun, ok := p.queryModemCFUN(ctx, worker); ok && !bootGateCFUNConverged(worker, cfun) {
					logger.Debug(fmt.Sprintf("[%s] 模组射频状态未收敛到期望值，重置开机稳定窗口", worker.ID),
						"cfun", cfun,
						"radio_expected_off", bootGateRadioExpectedOff(worker))
					worker.resetQMIBootReady()
				}
			}
		} else {
			worker.resetQMIBootReady()
		}
		if !time.Now().Before(deadline) {
			logger.Info(fmt.Sprintf("[%s] 模组尚未开机完成，暂不打开 QMI 控制口", worker.ID),
				"state", probe.State,
				"at_port", probe.ATPort,
				"cfun", probe.CFUN,
				"waited", budget.String(),
				"settle_window", settleWindow.String(),
				"settle_profile", settleProfile,
				"control_device", strings.TrimSpace(worker.Config.ControlDevice))
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-worker.stop:
			return false
		case <-time.After(qmiBootGatePollInterval):
		}
		probe = p.probeQMIModuleBoot(ctx, worker)
	}
}

// qmiBootGateNeedsSettleWindow 判断模组是否「刚枚举出来」（需要稳定窗口）。
//
// 判据用控制口节点的 mtime：udev / procd / mdev 都是在处理 uevent 时重建设备
// 节点的，节点重建的时刻≈模组（重新）枚举的时刻；模组每做一次 AT+CFUN=1,1
// 或 USB 重枚举，节点都会被删掉再建。节点已经存在很久 → 模组早就跑稳（只是
// 重启了 hideck）→ 不需要稳定窗口。
//
// 这是尽力而为的启发式：节点取不到、mtime 异常（例如挂在未来的时间）都按
// 「不需要窗口」处理，即保持原有行为。
func (p *Pool) qmiBootGateNeedsSettleWindow(worker *Worker, window time.Duration) bool {
	if worker == nil || window <= 0 {
		return false
	}
	control := strings.TrimSpace(worker.Config.ControlDevice)
	if control == "" {
		return false
	}
	info, err := qmiBootGateStatFn(control)
	if err != nil {
		return false
	}
	age := time.Since(info.ModTime())
	return age >= 0 && age < window
}

// qmiBootGateSettleWindowFor 返回本次要用的稳定窗口长度（画像与覆盖值的选择
// 见 modem_boot_profile.go 的 qmiBootGateSettlePlan）。重试循环用它给每轮预算
// 留够等满窗口的时间。
func (p *Pool) qmiBootGateSettleWindowFor(worker *Worker) time.Duration {
	window, _ := p.qmiBootGateSettlePlan(worker)
	return window
}

// bootGateRadioExpectedOff 判断「本进程当前是否期望射频关闭」。
// 来源都是 hideck 自己的策略量，与模组型号无关：
//   - cellularRadioIsSuppressed()：运行期标志，connect_hold_rf / 飞行 / 纯
//     VoWiFi / Lebara 等任何主动扣射频的动作都会置位；
//   - Config.ConnectHoldRF：连接期暂扣射频的意图；
//   - shouldSuppressCellularRadio()：飞行 / 纯 VoWiFi 的卡策略判定。
func bootGateRadioExpectedOff(w *Worker) bool {
	if w == nil {
		return false
	}
	return w.cellularRadioIsSuppressed() ||
		w.Config.ConnectHoldRF ||
		shouldSuppressCellularRadio(w.Config)
}

// bootGateCFUNConverged 判断观测到的 CFUN 是否等于期望状态。
//   - 期望射频关：CFUN=4（RFOff/PersistLow）或 CFUN=0（LowPower 降级）都算
//     收敛——两者都表示射频已关，模组不接受 PersistLow 时会降级到 LowPower；
//   - 期望在线：只有 CFUN=1 算收敛。
//
// 不直接把 CFUN=4 当成「稳定」：比较的是「是否等于期望值」，模组真的还在
// 切模式（期望在线却停在 0/4，或期望关却停在 1）时仍会重置窗口。
func bootGateCFUNConverged(w *Worker, cfun int) bool {
	if bootGateRadioExpectedOff(w) {
		return cfun == int(backend.ModeRFOff) || cfun == int(backend.ModeLowPower)
	}
	return cfun == int(backend.ModeOnline)
}

// queryModemCFUN 读取 AT+CFUN? 的当前值（失败返回 ok=false）。
func (p *Pool) queryModemCFUN(ctx context.Context, worker *Worker) (int, bool) {
	response, err := p.executeATOnLivePort(ctx, worker, "AT+CFUN?", qmiBootGateATTimeout)
	if err != nil {
		return -1, false
	}
	return parseCFUN(response)
}

// probeQMIModuleBoot 用 AT 口判断模组是否已经开机完成。
func (p *Pool) probeQMIModuleBoot(ctx context.Context, worker *Worker) qmiModemBootProbe {
	if worker == nil {
		return qmiModemBootProbe{Ready: true, State: "no_worker", Skipped: true}
	}
	if strings.TrimSpace(worker.ResolvedATPort()) == "" {
		// 纯 QMI / MBIM 模组：没有 AT 口可用，这道门无从判断。
		return qmiModemBootProbe{Ready: true, State: "no_at_port", Skipped: true}
	}
	// 用「当前真正能应答 AT 的端口」，而不是创建 Worker 时记下的那一个：
	// 主 AT 口可能在异常复位后失效（只剩备用口），死等一个哑口会让门永远
	// 报 at_no_response。
	port := worker.liveATPort()
	if port == "" {
		return qmiModemBootProbe{State: "at_no_response"}
	}

	response, err := p.executeATOnLivePort(ctx, worker, "AT+CPIN?", qmiBootGateATTimeout)
	if err != nil {
		if errors.Is(err, ErrATUnavailable) || errors.Is(ctx.Err(), context.Canceled) {
			// AT 管理器尚未就绪（worker 正在启动）或本进程正在退出：
			// 无法判断就不要挡住 QMI。
			return qmiModemBootProbe{Ready: true, State: "at_unavailable", Skipped: true, ATPort: port}
		}
		worker.forgetLiveATPort()
		return qmiModemBootProbe{State: "at_no_response", ATPort: port}
	}
	cfun := -1
	if value, ok := p.queryModemCFUN(ctx, worker); ok {
		cfun = value
	}

	state, ready := classifyCPINForBootGate(response)
	return qmiModemBootProbe{Ready: ready, State: state, ATPort: port, CFUN: cfun}
}

// classifyCPINForBootGate 把 AT+CPIN? 的应答归类成「模组是否已经开机完成」。
//
// 只有 SIM 还在初始化、或 AT 层本身还没起来才算「没就绪」：能报出 CPIN 状态
// 就说明模组的 UIM 服务在线，上锁、没卡、卡故障都不该继续挡着 QMI。
func classifyCPINForBootGate(response string) (state string, ready bool) {
	upper := strings.ToUpper(response)
	switch {
	case strings.Contains(upper, "+CPIN: READY"):
		return "sim_ready", true
	case strings.Contains(upper, "+CPIN: SIM PIN"),
		strings.Contains(upper, "+CPIN: SIM PUK"),
		strings.Contains(upper, "+CPIN: PH-SIM PIN"):
		// SIM 上锁但模组已经开机：等 PIN 是业务问题，不是开机问题。
		return "sim_locked", true
	case strings.Contains(upper, "CME ERROR: 10"),
		strings.Contains(upper, "CME ERROR: 13"),
		strings.Contains(upper, "CME ERROR: 15"),
		strings.Contains(upper, "SIM NOT INSERTED"),
		strings.Contains(upper, "NO SIM"):
		// 没卡 / 卡故障：模组本身已经开机，QMI 该起来。
		return "sim_absent", true
	case strings.Contains(upper, "+CPIN:"):
		// 其它 CPIN 状态（NOT READY / NOT INSERTED 等）：继续等 SIM 初始化。
		return "sim_not_ready", false
	}
	// ERROR / 空应答：AT 层可能还没完全起来，继续等。
	return "at_not_ready", false
}
