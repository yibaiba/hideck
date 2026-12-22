# Native VoLTE（模组 IMS）

`phone_mode=volte` 走模组原生 IMS / QMI VOICE，不建 ePDG/SWu，也不走软件 IMS。
`phone_mode=cellular` 仍是蜂窝数据上的软件 IMS；`wifi` 仍是 VoWiFi。

卡策略里的 `vowifi_enabled` 仍是“电话开”开关（库字段不改名）。蜂窝软件电话和原生 VoLTE 开电话时驻网、不强制飞行；只有 WiFi calling 会占射频。`GET` 设备状态里的 `native_volte` 是 `volte.Status`。

插卡前协议已经按下面顺序写完。插卡后只验证，不再改协议骨架。

## 启用顺序

1. 停软件 IMS
2. `AT+COPS?` 读驻网 PLMN
3. 只在 MBN 清单里有**唯一**画像时才 `QMBNCFG select/activate`（不猜 `ROW_Generic`）
4. 备份并写入 IMS / VoLTE / UAC（VID/PID 不变）；失败阶段不会声称已恢复
5. 等 `AT+CEREG` 注册到 LTE
6. 找到 APN 含 `ims` 的 PDP，必要时 `AT+CGACT=1,<cid>`
7. 按需分配 QMI IMS/IMSA/IMSP，订阅 IMSA 指示
8. 轮询 IMSA，直到 `registered` 或超时（超时保持 `registering`，不当成成功）

国内 PLMN 映射（必须出现在模块清单里）：

| PLMN | MBN |
|---|---|
| 460-00/02/04/07/08 | `Volte_OpenMkt-Commercial-CMCC` |
| 460-03/05/11 | `VoLTE_OPNMKT_CT` |
| 460-01/06/09 | `CU-VoLTE` |
| 460-15 广电 | 清单里的广电画像（`CBN-VoLTE` 等）；没有则用移动 `Volte_OpenMkt-Commercial-CMCC`（共建共享） |

234/xx 等没有唯一画像时启用失败，不会猜画像，也不会回退软件 IMS。

## 通话

- 仅 `IMS registered` 才允许拨号
- QMI VOICE 状态投影到现有 `/phone` 事件
- `CallSnapshot.ClientSDP` 描述本机音频端点，支持 PCMU 8 kHz 和 L16 16 kHz，网页 `MediaSession` 在接通后 Attach
- `Mode` 为 GSM/UMTS 时记 `cs_fallback`，不当成 VoLTE 接通
- 无 UAC 声卡时媒体仍给 PCMU 端点，上行是静音，录音错误说明缺声卡
- 大疆改身份 EC25（USB 产品名 Baiwang）会枚举声卡，但不能打开：打开 PCM 会把同口 QMI 打挂。这种模组跳过 QPCMV/ALSA，VoLTE 信令照常，没有模组音频。能用的 UAC 不受影响。

## 网页通话音质

在「电话 → 通话音质」中修改设置。设置只保存在当前浏览器，下次建立听筒连接时生效。如果已经连上听筒，等当前通话结束再重新连接。

- 默认使用 PCMU 8 kHz。打开「优先宽带语音」后，浏览器与 HiDeck 之间使用 Opus。浏览器不提供 Opus 时会提示关闭该选项。
- 回声消除、降噪和自动增益默认开启，可以分别关闭。浏览器和音频设备决定实际支持的处理方式。
- 麦克风和听筒增益独立调节，范围为 −12 至 +12 dB，默认 0 dB。若对方听到的音量忽大忽小，可以先关掉自动增益，再小幅调整麦克风增益。增益过高会削波失真。

原生 VoLTE 的无线侧编解码由模组和网络协商，网页无法强制运营商启用 AMR-WB。关闭「优先宽带语音」时，网页通话和模组声卡都保留 8 kHz。开启后还需要确认声卡能力。比如 `hw:1,0` 可以查看 `/proc/asound/card1/stream0`。开启宽带且播放和采集都明确列出单声道 `S16_LE` 的 16000 Hz 时，HiDeck 使用 16 kHz 声卡和本机 L16 转发。否则使用原来的 8 kHz 通路。仅支持 8 kHz 的 USB 声卡无法传递宽带语音。来电振铃时只读取能力描述，接听或首次接管媒体时才打开声卡。通话中换浏览器接管会沿用已打开的声卡采样率，避免中断音频。

浏览器上行的 Opus 短包会合并，长包和下行的 AMR 多帧包会拆成 20 ms 音频帧。宽带音频转成 8 kHz 录音前会先低通滤波。

实测时先确认「VoLTE USB 声卡已打开」日志中的 `sample_rate`，再查看「浏览器首个音频包」的 `codec`。宽带路径需要前者为 16000 且后者为 `audio/opus`。用同一设备和对端对比两次通话，分别检查双方听感。网页混音录音仍为 8 kHz，无法据此判断通话是否保留了 4 kHz 以上的声音。

## 回滚

`RestoreNativeVoLTE` 只还原 IMEI 且 VID/PID 匹配的备份。备份在 `data/volte-provision/`，文件名是 IMEI 的 SHA-256，权限 0600。不要按 ttyUSB 口写。

UAC 写入后通常要重枚举。本实现**不会**自动 `AT+CFUN=1,1`。

## 插卡后要看的

- `GET /api/phone/devices` 里 `native_volte.phase`、`plmn`、`mbn_name`、`lte_registered`、`ims_pdn_active`、`ims_registered`
- 模块 `AT+QCFG="ims"?`、`AT+QMBNCFG="list"`、`AT+CEREG?`、`AT+CGACT?`
- 通话接通时 QMI call mode 是否 LTE/WLAN
