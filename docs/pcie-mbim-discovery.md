# PCIe WWAN MBIM 设备发现

发现流程支持内核 WWAN 字符端口（如 `/dev/wwan0mbim0`），与 USB 的 `cdc-wdm` / `cdc_mbim` 分开识别。静态扫描只枚举已映射到当前环境的设备节点、读取 sysfs，不打开模组或发送 AT/QMI 命令。

MBIM 控制口和同一 WWAN 父设备的可选 AT 口配对。现有 MBIM 数据通路使用 Session ID 0，自动识别同父设备下实际存在的 `wwanN` 或 `wwanN-0` 网卡；不会把 WWAN 父设备名字当作网卡，也不会选择非零会话的网卡。网卡尚未出现时仍可发现控制口；使用数据网络前需要实际网卡就绪，其他自定义网卡名可在设备配置中明确指定。

MBIM 控制和身份核验不要求 AT 口。没有 AT、网卡或 sysfs 父路径时，这些字段保留为空，多个设备按各自控制口区分；添加/重连仍通过 MBIM 确认 IMEI，不能把端口号当作设备身份。eSIM 是否可用继续取决于模组实际提供的 MBIM UICC 能力。

容器需要映射对应 WWAN 控制口；自动关联硬件及网卡还需要可见的 `/sys/class/wwan`。内核接口说明见 [Linux IOSM 文档](https://kernel.org/doc/html/v6.14/networking/device_drivers/wwan/iosm.html)。
