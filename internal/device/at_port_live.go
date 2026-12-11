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

	"github.com/yibaiba/hideck/pkg/logger"
)

const (
	// liveATPortTTL 是活口结果的缓存时间：期间直接用，过期后重新探测。
	liveATPortTTL = 60 * time.Second
	// liveATPortProbeTimeout 是单个候选口的探测超时。
	liveATPortProbeTimeout = 1500 * time.Millisecond
	// liveATPortManagerProbeTimeout 是向 AT 管理器确认其端口仍可用的超时。
	liveATPortManagerProbeTimeout = 1500 * time.Millisecond
	// liveATPortGateWait 是在活口恰好是 AT 管理器持有的端口时，等待 AT 门
	// 空闲的上限。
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
	ports := make([]string, 0, 8)
	for _, port := range scanATPortsForUSBDevice(strings.TrimSpace(w.Config.USBPath)).candidates {
		if port != "" && !containsPort(ports, port) {
			ports = append(ports, port)
		}
	}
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

// liveATPort 返回本设备当前真正能应答 AT 的端口，找不到返回空。
func (w *Worker) liveATPort() string {
	if w == nil {
		return ""
	}
	now := time.Now()
	w.atPortLiveMu.Lock()
	if w.atPortLive != "" && now.Sub(w.atPortLiveAt) < liveATPortTTL {
		port := w.atPortLive
		w.atPortLiveMu.Unlock()
		return port
	}
	w.atPortLiveMu.Unlock()

	// 1) AT 管理器持有的端口：先问它自己，避免与它抢同一个 fd。
	if w.Modem != nil && w.Modem.OwnsATRuntime() && w.Modem.CanExecuteAT() {
		if _, err := w.Modem.ExecuteATSilent("AT", liveATPortManagerProbeTimeout); err == nil {
			if port := strings.TrimSpace(w.Modem.ATPort()); port != "" {
				w.rememberLiveATPort(port)
				return port
			}
		}
	}

	// 2) 本设备候选口依次探测（跳过管理器那个已经证明不通的口）。
	managed := ""
	if w.Modem != nil {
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

// executeATOnLivePort 在「本设备当前活着的 AT 口」上执行一条 AT 指令。
//
// 活口恰好是 AT 管理器持有的端口时走统一的 AT 门（executeATContextFor），
// 避免与 AT 管理器抢同一个 fd；否则说明管理器的端口已经失联，此时直接开
// 一个临时串口会话——这正是「主 AT 口被模组复位打哑、只剩备用口」的场景。
func (p *Pool) executeATOnLivePort(ctx context.Context, worker *Worker, command string, timeout time.Duration) (string, error) {
	if p == nil || worker == nil {
		return "", fmt.Errorf("%w: 设备未找到", ErrATUnavailable)
	}
	port := worker.liveATPort()
	if port == "" {
		return "", fmt.Errorf("%w: 本设备没有可应答的 AT 口", ErrATUnavailable)
	}
	managed := ""
	if worker.Modem != nil {
		managed = strings.TrimSpace(worker.Modem.ATPort())
	}
	if managed == "" || managed == port {
		return p.executeATContextFor(ctx,
			ATRequest{DeviceID: worker.ID, Command: command, Timeout: timeout},
			worker, liveATPortGateWait)
	}
	open := p.openATSession
	if open == nil {
		open = openDeviceATSession
	}
	session, err := open(port)
	if err != nil {
		return "", fmt.Errorf("打开 AT 端口 %s 失败: %w", port, err)
	}
	response, commandErr := executeTransientAT(ctx, session, ATRequest{DeviceID: worker.ID, Command: command, Timeout: timeout})
	return response, errors.Join(commandErr, session.Close())
}
