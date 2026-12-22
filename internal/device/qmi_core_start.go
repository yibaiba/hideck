package device

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/yibaiba/hideck/pkg/logger"
)

const qmiCoreStartupInlineBudget = 1500 * time.Millisecond
const qmiCoreRetryAttemptBudget = 15 * time.Second

// qmiCoreQMIResetEscalateAfter 是「模组 QMI 栈重启」类错误（EOF / 连接关闭）
// 连续出现的轮数上限：达到即不再等核心恢复耗尽，直接 AT+CFUN=1,1 复位模组。
// 取 2 而不是 1，是为了让偶发的瞬时 EOF（重新打开后能自愈）先有一次机会，
// 同时仍比「等核心恢复耗尽（约 90s）」快得多。
const qmiCoreQMIResetEscalateAfter = 2

type qmiCoreStartResult struct {
	err   error
	retry bool
	abort bool
}

func runQMIStartCoreAttempt(parent context.Context, startCore func(context.Context) error, budget time.Duration) qmiCoreStartResult {
	if parent == nil {
		parent = context.Background()
	}
	if budget <= 0 {
		budget = qmiCoreStartupInlineBudget
	}
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()

	err := startCore(ctx)
	if err == nil {
		return qmiCoreStartResult{}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return qmiCoreStartResult{err: err, retry: true}
	}
	if qmiStartCoreFailureShouldAbortWorker(err.Error()) {
		return qmiCoreStartResult{err: err, abort: true}
	}
	return qmiCoreStartResult{err: err, retry: true}
}

func runQMIStartCoreRetryAttempt(parent context.Context, startCore func(context.Context) error, budget time.Duration) error {
	if parent == nil {
		parent = context.Background()
	}
	if budget <= 0 {
		budget = qmiCoreRetryAttemptBudget
	}
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	return startCore(ctx)
}

func (p *Pool) startQMICoreWithStartupBudget(worker *Worker, reason string) error {
	if worker == nil || worker.QMICore == nil {
		return nil
	}
	worker.markQMICoreStarting()
	p.markQMILifecycleStarting(worker, reason)

	// 模组可能还没开机完成：USB 枚举之后，模组内部的 QMI 服务还要一段时间才
	// 就绪，这时申请 client ID 会让迟到的应答与下一笔事务错配，CTL 从此失步
	// 且只有复位模组能恢复。先等模组开机完成再打开控制口；等不到就交给下面的
	// 重试循环，不在启动路径上耗着。
	if !p.waitQMIModuleBootReady(p.ctx, worker, qmiBootGateQuickBudget) {
		p.startQMICoreRetryLoop(worker)
		return nil
	}

	result := runQMIStartCoreAttempt(p.ctx, worker.QMICore.StartCoreContext, qmiCoreStartupInlineBudget)
	if result.err == nil {
		cleanupWorkerStartupSIMAuthLogicalChannels(worker)
		if _, resetErr := p.resetExistingQMIDataConnectionBeforePreference(worker, reason); resetErr != nil {
			logger.Warn(fmt.Sprintf("[%s] QMI Core 启动后清理已有数据连接失败，继续启动", worker.ID), "err", resetErr)
		}
		worker.clearQMICoreStarting()
		p.markQMIControlRecovered(worker, reason)
		logger.Debug(fmt.Sprintf("[%s] QMI Core 已启动，网络偏好将异步应用", worker.ID))
		return nil
	}
	if result.abort {
		worker.clearQMICoreStarting()
		return result.err
	}

	logger.Warn(fmt.Sprintf("[%s] 启动 QMI Core 未就绪，转入后台重试", worker.ID),
		"err", result.err,
		"startup_budget", qmiCoreStartupInlineBudget.String())
	p.startQMICoreRetryLoop(worker)
	return nil
}

func (p *Pool) markQMILifecycleStarting(worker *Worker, reason string) {
	if p == nil || worker == nil || p.lifecycle == nil {
		return
	}
	if reason = strings.TrimSpace(reason); reason == "" {
		reason = "qmi_start_core"
	}
	p.lifecycle.BeginRecovery(worker.ID, LifecyclePhaseQMIStarting, reason, qmiLifecycleRecoveryTTL)
}

func (p *Pool) startQMICoreRetryLoop(worker *Worker) {
	if worker == nil || worker.QMICore == nil {
		return
	}
	go func() {
		defer worker.clearQMICoreStarting()
		delay := 2 * time.Second
		wedgeStreak := 0
		qmiResetStreak := 0
		for {
			select {
			case <-p.ctx.Done():
				return
			case <-worker.stop:
				return
			case <-time.After(delay):
			}

			select {
			case <-p.ctx.Done():
				return
			case <-worker.stop:
				return
			default:
			}

			p.markQMILifecycleStarting(worker, "qmi_start_core")
			// 每轮都先确认模组已经开机完成：冷启动时这里会安静地等到 SIM
			// 就绪，期间完全不碰 cdc-wdm（这是避免 CTL 失步的关键）。
			// 本轮预算随稳定窗口自适应：使用者把窗口调长时也要给够等满它的
			// 时间（默认 generic 10s 窗口远小于 qmiBootGateRetryBudget，行为不变）。
			gateBudget := qmiBootGateRetryBudget
			if window := p.qmiBootGateSettleWindowFor(worker); window+15*time.Second > gateBudget {
				gateBudget = window + 15*time.Second
			}
			if !p.waitQMIModuleBootReady(p.ctx, worker, gateBudget) {
				// 模组还没开机完成不算失败，也不计入 USB 复位 / 模组复位的
				// 连续失败计数。
				wedgeStreak = 0
				qmiResetStreak = 0
				continue
			}
			if err := runQMIStartCoreRetryAttempt(p.ctx, worker.QMICore.StartCoreContext, qmiCoreRetryAttemptBudget); err == nil {
				logger.Info(fmt.Sprintf("[%s] QMI Core 已恢复启动", worker.ID))
				cleanupWorkerStartupSIMAuthLogicalChannels(worker)
				if _, resetErr := p.resetExistingQMIDataConnectionBeforePreference(worker, "qmi_core_recovered"); resetErr != nil {
					logger.Warn(fmt.Sprintf("[%s] QMI Core 恢复后清理既有数据连接失败，跳过自动应用网络偏好", worker.ID), "err", resetErr)
				} else {
					p.applyAfterQMIControlReady(worker, "qmi_core_recovered")
				}
				worker.clearQMICoreStarting()
				p.markQMIControlRecovered(worker, "qmi_core_recovered")
				return
			} else {
				if errors.Is(err, context.Canceled) {
					return
				}
				// 模组 QMI 栈自己重启（EOF / connection closed）时，同一条通道
				// 已经没有意义；连续出现 qmiCoreQMIResetEscalateAfter 轮就复位
				// 模组，不必等核心恢复耗尽（约 90s）。
				if qmiErrorIndicatesModemQMIReset(err.Error()) {
					qmiResetStreak++
				} else {
					qmiResetStreak = 0
				}
				if p.maybeUnstickWedgedQMI(worker, err, &wedgeStreak) {
					delay = 2 * time.Second
					logger.Warn(fmt.Sprintf("[%s] 已复位本模组 USB，重新启动 QMI Core", worker.ID),
						"next_retry_in", delay.String())
					continue
				}
				// USB 控制面复位需要写 sysfs（只有 root 能写）；以普通用户运行
				// 时这条路走不通，退一步用 AT+CFUN=1,1 让模组自己重启，并接管
				// 之后的重新枚举与 Worker 重建。
				if p.maybeRebootModemForWedgedQMI(worker, err, &wedgeStreak) {
					return
				}
				if qmiResetStreak >= qmiCoreQMIResetEscalateAfter {
					if p.rebootModemViaAT(worker, "qmi_core_qmi_reset", err) {
						logger.Warn(fmt.Sprintf("[%s] 模组 QMI 栈重启后通道未恢复，改为 AT+CFUN=1,1 复位模组", worker.ID),
							"consecutive", qmiResetStreak)
						return
					}
					// 复位被拒（冷却/射频策略/通话/AT 不可用）：清零避免每轮都试。
					qmiResetStreak = 0
				}
				if delay < 60*time.Second {
					delay *= 2
					if delay > 60*time.Second {
						delay = 60 * time.Second
					}
				}
				logger.Warn(fmt.Sprintf("[%s] 启动 QMI Core 失败(重试中)", worker.ID), "err", err, "next_retry_in", delay.String())
			}
		}
	}()
}
