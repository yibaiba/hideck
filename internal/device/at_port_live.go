package device

// AT 口活性解析：配置里记住的主 AT 口可能在模组异常复位后失效。
//
// 现场实测（佰旺 EG25G-QDC507 / IG830）：在模组启动中途给它发 AT+CFUN=1,1，
// 会把 USB 接口 1.2（/dev/ttyUSB2）打哑，只有 1.3（/dev/ttyUSB3）还能应答 AT，
// 而 QMI 侧仍然是 online。此时如果代码只用创建 Worker 时记下的那一个端口，
// 所有 AT 交互（开机就绪探测、射频控制、模组复位）都会永远失败——探测一直报
// at_no_response，QMI 永远打不开。
//
// 按 USB 拓扑顺序选 AT 口（见 usb_at_port_scan.go）解决的是「一开始选哪个」，
// 这里解决的是「选好的那个哑了之后怎么办」：在本设备 USB 拓扑内的候选口里
// 依次探测，不跨设备取口。
//
//  1. AT 管理器自己持有的端口先问一次（不抢它的 fd）；
//  2. 否则按 USB 拓扑顺序探测本设备的其它 ttyUSB*/ttyACM*（与
//     sortATPortCandidates 同一优先级）；
//  3. 结果缓存 liveATPortTTL，避免每条 AT 指令都去开一次串口。
//
// 探测用 IMEI 读取（probeIMEICachedFn），它同时验证「串口能用」和「模组 AT 层
// 在线」，比只发一个 AT 更强。

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/pkg/logger"
)

const (
	// liveATPortTTL 是活口结果的缓存时间：期间直接用，过期后重新探测。
	liveATPortTTL = 60 * time.Second
	// liveATPortProbeTimeout 是单个候选口的探测超时。
	liveATPortProbeTimeout = 1500 * time.Millisecond
	// liveATPortManagerProbeTimeout 是向 AT 管理器确认其端口仍可用的超时。
	liveATPortManagerProbeTimeout = 1500 * time.Millisecond
	// liveATPortGateWait 是等待设备 AT 门空闲的上限。
	liveATPortGateWait = 2 * time.Second
)

// liveATPortProbeFn 探测某个端口是否是活的 AT 口（可测试替换）。
var liveATPortProbeFn = func(port string) bool {
	imei, err := probeIMEICachedFn(port, liveATPortProbeTimeout)
	return err == nil && strings.TrimSpace(imei) != ""
}

// atPortCandidates 返回本设备按优先级排序的 AT 口候选。
// 只允许本设备自己的端口：优先 USB 拓扑内的串口，其次配置/管理器快照。
func (w *Worker) atPortCandidates() []string {
	if w == nil {
		return nil
	}
	if usbPath := strings.TrimSpace(w.Config.USBPath); usbPath != "" {
		if ports := scanATPortsForUSBDevice(usbPath).candidates; len(ports) > 0 {
			return orderedATPortCandidates(w.ResolvedATPort(), ports)
		}
	}
	var ports []string
	for _, port := range []string{
		strings.TrimSpace(w.Config.ATPort),
		strings.TrimSpace(w.Config.ManagePort),
	} {
		if port != "" && !containsPort(ports, port) {
			ports = append(ports, port)
		}
	}
	if w.Modem != nil {
		if port := strings.TrimSpace(w.Modem.ATPort()); port != "" && !containsPort(ports, port) {
			ports = append(ports, port)
		}
	}
	return ports
}

// forgetLiveATPort 清掉活口缓存（例如该口刚刚失效时）。
func (w *Worker) forgetLiveATPort() {
	if w == nil {
		return
	}
	w.atPortLiveMu.Lock()
	w.atPortLive, w.atPortLiveAt = "", time.Time{}
	w.atPortLiveMu.Unlock()
}

func (w *Worker) cachedLiveATPort() string {
	w.atPortLiveMu.Lock()
	defer w.atPortLiveMu.Unlock()
	if time.Since(w.atPortLiveAt) >= liveATPortTTL {
		return ""
	}
	return w.atPortLive
}

// liveATPort 返回本设备当前真正能应答 AT 的端口，找不到返回空。
func (w *Worker) liveATPort() string {
	if w == nil {
		return ""
	}
	if port := w.cachedLiveATPort(); port != "" {
		return port
	}

	// 1) AT 管理器持有的端口：先问它自己，避免与它抢同一个 fd。
	if w.Modem != nil && w.Modem.OwnsATRuntime() && w.Modem.CanExecuteAT() {
		if _, err := w.Modem.ExecuteATSilent("AT", liveATPortManagerProbeTimeout); err == nil {
			if port := strings.TrimSpace(w.Modem.ATPort()); port != "" {
				w.rememberLiveATPort(port)
				return port
			}
		}
	}

	// 纯 QMI 管理器只记录串口路径，不占用串口。仅排除由常驻读线程管理的口。
	managed := ""
	if w.Modem.OwnsATRuntime() {
		managed = strings.TrimSpace(w.Modem.ATPort())
	}
	for _, port := range w.atPortCandidates() {
		if port == managed {
			continue
		}
		// 不先 stat 节点：探测函数（读 IMEI）自己会在节点不存在时立刻失败，
		// 少一次 syscall，也让测试可以只替换探测函数。
		if !liveATPortProbeFn(port) {
			continue
		}
		w.rememberLiveATPort(port)
		return port
	}

	w.forgetLiveATPort()
	return ""
}

func (w *Worker) rememberLiveATPort(port string) {
	w.atPortLiveMu.Lock()
	changed := w.atPortLive != port
	w.atPortLive, w.atPortLiveAt = port, time.Now()
	w.atPortLiveMu.Unlock()
	if !changed {
		return
	}
	configured := strings.TrimSpace(w.Config.ATPort)
	if w.Modem != nil {
		if managed := strings.TrimSpace(w.Modem.ATPort()); managed != "" {
			configured = managed
		}
	}
	if configured != "" && configured != port {
		logger.Warn("主 AT 口不可用，已切换到本设备的备用 AT 口",
			"device", w.ID,
			"configured", configured,
			"live", port,
			"usb_path", w.Config.USBPath)
	}
}

// 主口和备用口共用设备操作锁和 AT 门，避免和切卡、手动 AT 命令交错。
func (p *Pool) executeATOnLivePort(ctx context.Context, worker *Worker, request ATRequest) (string, error) {
	if p == nil || worker == nil {
		return "", fmt.Errorf("%w: 设备未找到", ErrATUnavailable)
	}
	request.DeviceID = worker.ID
	op := guardedAT{request: request, expected: worker, wait: liveATPortGateWait}
	return p.runGuardedAT(ctx, op, func(w *Worker) (string, error) {
		port := w.liveATPort()
		if port == "" {
			return "", fmt.Errorf("%w: 本设备没有可应答的 AT 口", ErrATUnavailable)
		}
		if w.Modem.OwnsATRuntime() && port == strings.TrimSpace(w.Modem.ATPort()) {
			return p.executeLiveCommand(op, func(r ATRequest) (string, error) { return p.executeWorkerAT(ctx, w, r) })
		}
		if p.openATSession == nil {
			return "", fmt.Errorf("%w: 未配置 AT 串口适配器", ErrATUnavailable)
		}
		session, err := p.openATSession(port)
		if err != nil {
			return "", fmt.Errorf("打开 AT 端口 %s 失败: %w", port, err)
		}
		response, err := p.executeLiveCommand(op, func(r ATRequest) (string, error) { return executeTransientAT(ctx, session, r) })
		return response, errors.Join(err, session.Close())
	})
}

func (p *Pool) executeLiveCommand(op guardedAT, execute func(ATRequest) (string, error)) (string, error) {
	if op.request.Command != wedgeResetCommand {
		return execute(op.request)
	}
	w := op.expected
	// USB 重新枚举后缓存的串口可能已归属其他模组，必须在同一会话内核对身份。
	response, err := execute(ATRequest{DeviceID: w.ID, Command: "AT+CGSN", Timeout: liveATPortProbeTimeout})
	if err != nil {
		return "", fmt.Errorf("复位前读取 IMEI 失败: %w", err)
	}
	imei, err := parseADBModemIMEI(response)
	if err != nil {
		return "", err
	}
	if !w.matchesResetIMEI(imei) {
		w.forgetLiveATPort()
		return "", errors.New("复位前 AT 端口与设备 IMEI 不匹配或缺少绑定")
	}
	if p.GetWorker(w.ID) != w || p.modemResetBlocked(w) || p.qmiWedgeRebootOnCooldown(w) {
		return "", errors.New("复位前设备、通话或射频状态已变化")
	}
	response, err = execute(op.request)
	if err != nil {
		// 超时或断开时指令可能已生效，保留冷却但不能宣称成功。
		p.recordQMIWedgeReboot(w)
		return "", fmt.Errorf("模组复位结果未确认: %w", err)
	}
	if !atFinalOK(response) {
		return "", errors.New("模组未确认复位指令")
	}
	p.recordQMIWedgeReboot(w)
	return response, nil
}

func (w *Worker) matchesResetIMEI(imei string) bool {
	expected := strings.TrimSpace(w.Config.ModemIMEI)
	if expected == "" {
		w.cacheMu.RLock()
		expected = w.state.Identity.IMEI
		w.cacheMu.RUnlock()
	}
	return config.IMEIMatches(imei, expected)
}
