# 慢启动模组的冷启动：QMI 控制口就绪门与失步恢复

本文说明 HiDeck 在打开 QMI 控制口之前的「开机就绪门」、失步之后的恢复链，以及非 root 部署下 QMI 传输的选择。适用于所有 Qualcomm 平台模组；其中的时间参数来自一台慢启动模组的现场实测，不代表所有型号。

## 现象

现场环境：OpenWrt x86-64，大疆 IG830（佰旺 EG25G-QDC507，USB `2c7c:0125`），HiDeck 以普通用户运行，冷启动。

| 主机 uptime | 事件 |
| --- | --- |
| ≈ 20s | USB 枚举完成，`/dev/ttyUSB*`、`wwan0`、`/dev/cdc-wdm0` 都已出现 |
| ≈ 50s | `AT+CPIN?` 返回 `READY` |
| ≈ 82s | HiDeck 打开控制口并申请 client ID |
| ≈ 90s | 模组自己又做了一次模组级 QMI 栈重启 |

结果：CTL 通道从此错位。`qmicli` 侧能看到同一形态的错误：

```
Unexpected response of type 0x0027 ... request of type 0x0022
```

也就是**上一笔超时请求的迟到应答，被配给了下一笔事务**。此后重开设备、重绑 `qmi_wwan`、重启 HiDeck 都不能恢复，只有复位模组（或物理插拔）有效；应用日志里表现为 `CTL GET_VERSION_INFO ... context deadline exceeded` 与 `启动 QMI Core 失败(重试中)` 无限重复。

根因不是「等得不够久」，而是**在模组内部 QMI 服务尚未就绪时就去申请 client ID**：请求在模组侧排队，本地超时返回，应答迟到。等待期间不碰 `cdc-wdm` 才不会留下挂起事务，这是避免失步的关键。

## 开机就绪门

`internal/device/qmi_boot_gate.go`。在打开控制口之前先用 AT 口判断模组是否已经开机完成：

* 判据是 `AT+CPIN?`，SIM 初始化本身要求模组的 UIM 服务在线，因此这是一个与厂商无关的通用信号；
* `+CPIN: READY`、`SIM PIN` / `SIM PUK` / `PH-SIM PIN`（上锁）、`+CME ERROR: 10/13/15`、`SIM NOT INSERTED`（没卡/卡故障）都算「模组已开机」——上锁与没卡是业务问题，不该继续挡着 QMI；
* 其它 `+CPIN:` 状态与 `ERROR` / 空应答算「还没就绪」，继续等；
* 探测走「本设备当前真正能应答 AT 的端口」，而不是配置里记死的那一个（见下文 AT 口活性）。

这道门是尽力而为的，以下情况直接放行、保持原有行为：

| 情况 | 放行状态 |
| --- | --- |
| 设备没有 AT 口（纯 QMI / MBIM） | `no_at_port` |
| AT 管理器尚未就绪（Worker 正在启动） | `at_unavailable` |
| 进程正在退出 | `at_unavailable` |

启动路径上的试探预算是 2.5s（模组早就开机完成的设备第一次探测就通过），等不到就转入后台重试循环，每轮最多等 75s，不阻塞启动。

### 稳定窗口

「自报就绪」之后还要**连续稳定**一段时间才打开控制口，用来躲开上文那次模组级 QMI 重启。窗口内：

* 每 2s 复探一次 `AT+CPIN?`，任何一次失败都重置窗口；
* 每 4 次轮询抽查一次 `AT+CFUN?`，判据是「是否收敛到本进程期望的射频模式」，而不是「必须 online」：期望在线时只认 `CFUN=1`；期望关射频时（飞行模式、纯 VoWiFi、`connect_hold_rf`）`CFUN=4` 与降级后的 `CFUN=0` 都算收敛。若按「必须 online」判断，任何主动扣留射频的部署都会与策略层互斥，窗口永远计不满、预算被烧光。

窗口只在「模组刚枚举出来」时启用，判据是控制口节点的 mtime：udev / procd / mdev 都在处理 uevent 时重建设备节点，节点重建时刻≈模组（重新）枚举时刻。**只重启 HiDeck 时节点已经存在很久，仍然是秒级恢复。** 节点取不到或 mtime 异常时按「不需要窗口」处理，即保持原有行为。

### 窗口长度与覆盖

窗口长度按模组画像选择（`internal/device/modem_boot_profile.go`），不对所有模组一刀切：

| 画像 | 识别方式 | 冷启动 | 我们主动复位后 |
| --- | --- | --- | --- |
| `slow-boot` | sysfs `idVendor` = `2ca3`（大疆定制 VID），或 `product` 含 `qdc507` / `ig830` | 60s | 30s |
| `generic` | 其余全部，含识别不到身份的设备 | 10s | 10s |
| `override` | 设置了下面的环境变量 | 由变量决定 | 由变量决定 |

| 环境变量 | 作用 | 取值 |
| --- | --- | --- |
| `HIDECK_BOOT_SETTLE_SECONDS` | 覆盖冷启动窗口 | `0`~`600` 秒，`0` = 完全不等；非法值忽略 |
| `HIDECK_RESET_SETTLE_SECONDS` | 覆盖「我们主动复位之后」的窗口 | 同上 |

两个旋钮互相独立。识别不到模组时一律按 `generic`：宁可窗口短一点（真撞上失步还有下面的 AT 复位兜底），也不让未知设备白等一分钟。注意 `2c7c:0125` 既可能是普通 EC25 也可能是刷成移远身份的 QDC507，因此画像不能按这个 USB ID 匹配，只能看 `product` 字符串。

放行与等待都会打日志，`settle_window` 与 `settle_profile` 字段可直接对照上表：

```
[wwan0] 模组已稳定就绪，开始打开 QMI 控制口 at_port=/dev/ttyUSB3 cfun=1 settled=1m0s settle_window=1m0s settle_profile=slow-boot radio_expected_off=false
[wwan0] 模组尚未开机完成，暂不打开 QMI 控制口 state=sim_not_ready waited=1m15s settle_window=1m0s settle_profile=slow-boot
```

## AT 口活性

`internal/device/at_port_live.go`。现场还观察到：在模组启动中途给它发 `AT+CFUN=1,1`，会把 USB 接口 1.2（`/dev/ttyUSB2`）打哑，只有 1.3（`/dev/ttyUSB3`）还能应答 AT，而 QMI 侧仍然 online。若代码只用创建 Worker 时记下的那一个端口，此后所有 AT 交互（就绪探测、射频控制、模组复位）都会永远失败，就绪门一直报 `at_no_response`。

解析顺序：

1. AT 管理器自己持有的端口先问它一次（`ExecuteATSilent("AT")`，不抢它的 fd）；
2. 否则在本设备 USB 拓扑内的候选口里依次探测（读 IMEI，单口 1.5s 超时），不跨设备取口；
3. 结果缓存 60s，避免每条 AT 指令都重新开串口。

切换到备用口时会打一条 WARN：`主 AT 口不可用，已切换到本设备的备用 AT 口`，带 `configured` 与 `live` 两个端口。

## 失步之后的恢复链

| 层级 | 触发条件 | 动作 |
| --- | --- | --- |
| USB 控制面复位 | CTL 卡死类错误连续 2 轮 | 写 `/sys/bus/usb/devices/<path>/authorized`（**需要 root**），冷却 10 分钟 |
| AT 复位（兜底） | CTL 卡死类错误连续 3 轮，或上一步报「需要 root」 | `AT+CFUN=1,1` 让模组自己重启，随后走既有的模组重启恢复（重新枚举 → 重扫 → 重建 Worker），冷却 15 分钟 |
| AT 复位（快速升级） | 连续 2 轮「模组侧 QMI 栈重启」类错误（`read failed: EOF` / `connection closed` / `broken pipe`） | 同上，不等核心恢复耗尽（约 90s） |
| 恢复耗尽前复位 | QMI 层传输恢复彻底失败（exhausted） | 重建 Worker 之前先复位模组：新 Worker 打开的仍是同一个已错位的模组，只重建解决不了 |

AT 复位受四重保护，任一不满足就跳过（跳过时留日志说明原因）：

1. 当前策略要求关射频（飞行模式、纯 VoWiFi 等）——复位会短暂把射频打开；
2. 设备上有进行中的通话；
3. 本设备没有任何能应答 AT 的端口（那是掉线，交给掉线恢复）；
4. 同一 USB 路径 15 分钟内已经复位过。

冷却与「刚复位过」的记录都挂在 Pool（按 USB 路径）而不是 Worker 上：复位之后 Worker 会被重建，挂在 Worker 上等于没有冷却。

### 非 root 部署

自动 AT 复位前会在同一串口会话中重新读取 IMEI，与配置绑定或当前设备已识别的身份核对。身份缺失或不匹配、通话中、策略要求关闭射频时均不会发送复位指令。只有模组返回 `OK` 才确认复位。发送后超时或断开时保留冷却并记录错误。没有 USB 路径时按设备 ID 记录冷却。

`/sys/bus/usb/devices/<path>/authorized` 是 `0644 root:root`，写它需要 `CAP_DAC_OVERRIDE`。容器 `DynamicUser`、systemd 沙箱、OpenWrt 的 procd + ujail 等以普通用户运行的部署拿不到这个权限，重试多少次都是 `EACCES`。HiDeck 会把这种情况识别成「这条路结构性不可用」（`usb reset requires root`），不再在冷却窗里反复尝试，直接把连续失败计数推到 AT 复位的阈值，下一轮就升级到 `AT+CFUN=1,1`。

同一类部署还用不了 `qmi-proxy`：它以 root 运行并按 `SO_PEERCRED` 校验客户端 uid，非 root 进程既启动不了它也连不上它，每次打开控制口都要白等一次代理超时（现场表现为 `CTL GET_VERSION_INFO context deadline exceeded`，而 AT 侧一切正常）。因此进程无 root 权限时直接走 raw QMI（`qmi_transport_selected=direct`）。代价是失去 qmi-proxy 的多客户端串行化，请求重叠环境需要另行评估 [QMI 请求串行兼容模式](qmi-serial-requests.md)。以 root 运行时行为不变，仍然优先 `qmi-proxy`。

### 服务级恢复不再静默跳过

`third_party/quectel-qmi-go` 里 DMS / WMS / VOICE 的 ensure / rebind / retry 失败分支此前只打一句 `core recovery skipped` 就返回，而 NAS 的同类分支一直会升级到核心恢复。模组侧 QMI 卡死时，前者会让调用方永远停在「控制面不健康、但没人推动恢复」的状态，现场表现为 `DMS ensure failed (core recovery skipped)` 无限重复、数据再也起不来。现在四个服务统一升级；核心恢复自带冷却、`core 未就绪不触发` 与事件去重，不会带来复位风暴。

被冷却挡住时的日志按 service 限流（30s 一条），并累计被抑制的条数，下次放行时带上：

```
DMS ensure failed; escalating to core recovery (core recovery deferred: cooldown or core not ready)
DMS ensure failed; escalating to core recovery (core recovery deferred: cooldown or core not ready) (suppressed 37 similar since last report)
```

限流键是 service 而不是 `service|op|phase`：DMS 的 `GetSIMStatus` / `GetICCID` / `GetIMSI` 等九个 op 各占一个槽的话，限流形同虚设。

## 验证边界

* 时间线、稳定窗口取值（60s / 30s / 10s）与「约 40s 后再翻一次 QMI 栈」都来自一台大疆 IG830（EG25G-QDC507）的冷启动实测，**不是对所有型号的测量**。其它型号应先用日志里的 `settle_profile` / `settle_window` 确认实际取值，必要时用环境变量覆盖；
* 就绪门与恢复链的逻辑有单元测试覆盖（CPIN 归类、稳定窗口判据、CFUN 收敛、画像选择、覆盖值解析、复位冷却与权限判定）；**没有**在真机上对全部型号做过验收，也没有长期稳定性数据；
* mtime 判据依赖「设备节点在重新枚举时被重建」。若某个 `/dev` 实现不重建节点，`needsSettle` 会恒为 false，行为退化为「只看 CPIN READY、不等稳定窗口」，即本改动之前的行为；
* 稳定窗口内的 CFUN 判据依赖策略量正确置位：若 `connect_hold_rf` 被误标而实际期望联网，窗口会过早放行。置位与清零在 `policy_projection.go` 中成对出现，放行日志的 `radio_expected_off` 字段可用于观察；
* 无硬件也能跑相关测试：

```bash
go test -timeout 60s ./internal/device/ -run 'BootGate|LiveATPort|WedgeReboot|ModemIsSlowBoot|ModemPostReset|ClassifyCPIN'
cd third_party/quectel-qmi-go && go test ./pkg/manager/ ./pkg/qmi/
```
