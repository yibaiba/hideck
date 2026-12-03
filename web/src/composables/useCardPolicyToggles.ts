import { computed, ref, watch, type Ref } from 'vue'
import { createLatestRequestGate } from '../utils/latestRequestGate'
import { isWifiCallingEnabled, phoneModeCampsOnCell } from '../utils/phoneMode'

// 卡策略三开关镜像（不含 ip/apn——那两项仅在独立"卡策略"页编辑）
export type PolicyMirror = {
  network_enabled: boolean
  vowifi_enabled: boolean
  airplane_enabled: boolean
  phone_mode?: string       // "wifi" | "cellular" | "volte"
  data_strategy?: string    // "always" | "on_demand"
}

// resync: the policy was saved but the runtime did not do what was asked
// (see utils/cardPolicyResult); the saved policy is reloaded through onChanged
// instead of keeping the requested values or reverting them.
export type ToggleResult = { ok: boolean; resync?: boolean }

// 执行器接收开关目标值 enabled 与互斥后的完整目标镜像 next。
// live 消费方只用 enabled（调设备动作端点）；stored 消费方 PUT 整个 next 三元组。
export type CardPolicyExecutors = {
  applyNetwork: (enabled: boolean, next: PolicyMirror) => Promise<ToggleResult>
  applyVoWiFi: (enabled: boolean, next: PolicyMirror) => Promise<ToggleResult>
  applyAirplane: (enabled: boolean, next: PolicyMirror) => Promise<ToggleResult>
  applyPhoneMode: (next: PolicyMirror) => Promise<ToggleResult>
  onChanged?: () => void
}

function campsOnCell(cur: PolicyMirror): boolean {
  return phoneModeCampsOnCell(cur.phone_mode)
}

function isWifiCalling(cur: PolicyMirror): boolean {
  return isWifiCallingEnabled(cur.phone_mode, cur.vowifi_enabled)
}

// 互斥规则（开关联动，避免用户点出冲突组合）：
// 开网络 ⇒ 必须驻网；WiFi calling 与数据互斥，蜂窝则保留软件电话
// 开 WiFi calling ⇒ 锁定飞行、关网络
// 开蜂窝软件电话 ⇒ 驻网；always 才顺手开网络
// 开飞行 ⇒ 关网络；WiFi calling 占用射频一并关掉；蜂窝软件电话可保持
// 关任一项 ⇒ 不动其它项
function nextMirror(
  cur: PolicyMirror,
  field: keyof PolicyMirror,
  val: boolean
): PolicyMirror {
  if (field === 'network_enabled') {
    if (!val) {
      return { ...cur, network_enabled: false }
    }
    return {
      network_enabled: true,
      vowifi_enabled: campsOnCell(cur) ? cur.vowifi_enabled : false,
      airplane_enabled: false,
      phone_mode: cur.phone_mode ?? 'wifi',
      data_strategy: cur.data_strategy ?? 'on_demand'
    }
  }
  if (field === 'vowifi_enabled') {
    if (val) {
      const camp = campsOnCell(cur)
      return {
        network_enabled: camp ? (cur.data_strategy === 'always' || cur.network_enabled) : false,
        vowifi_enabled: true,
        airplane_enabled: camp ? false : true,
        phone_mode: cur.phone_mode ?? 'wifi',
        data_strategy: cur.data_strategy ?? 'on_demand',
      }
    }
    return { ...cur, vowifi_enabled: false }
  }
  if (!val) {
    return {
      ...cur,
      airplane_enabled: false,
      network_enabled: campsOnCell(cur) && cur.data_strategy === 'always' ? true : cur.network_enabled
    }
  }
  return {
    network_enabled: false,
    vowifi_enabled: campsOnCell(cur) ? cur.vowifi_enabled : false,
    airplane_enabled: true,
    phone_mode: cur.phone_mode ?? 'wifi',
    data_strategy: cur.data_strategy ?? 'on_demand'
  }
}

export function useCardPolicyToggles(
  source: Ref<PolicyMirror | null>,
  executors: CardPolicyExecutors
) {
  const local = ref<PolicyMirror>({
    network_enabled: false,
    vowifi_enabled: false,
    airplane_enabled: false
  })

  // A response that comes back after a later action started leaves the
  // switches to that action; one that saved reloads the saved policy. A failure
  // reverts to the saved policy as last loaded (source), not to the values
  // before it: an earlier action may have reloaded them meanwhile.
  const gate = createLatestRequestGate()

  const networkPending = ref(false)
  const networkFailed = ref(false)
  const vowifiPending = ref(false)
  const vowifiFailed = ref(false)
  const airplanePending = ref(false)
  const airplaneFailed = ref(false)

  // 上游变化原地同步各字段（不整体替换对象，避免 el-switch 在 element-plus 2.13 崩溃）
  watch(
    source,
    (p) => {
      if (!p) return
      local.value.network_enabled = p.network_enabled
      local.value.vowifi_enabled = p.vowifi_enabled
      local.value.airplane_enabled = p.airplane_enabled
      local.value.phone_mode = p.phone_mode ?? 'wifi'
      local.value.data_strategy = p.data_strategy ?? 'on_demand'
      networkFailed.value = false
      vowifiFailed.value = false
      airplaneFailed.value = false
    },
    { immediate: true }
  )

  async function onNetworkToggle(rawVal: string | number | boolean) {
    const val = rawVal as boolean
    networkPending.value = true
    networkFailed.value = false
    const ticket = gate.begin()
    const next = nextMirror(local.value, 'network_enabled', val)
    const result = await executors.applyNetwork(val, next)
    networkPending.value = false
    if (!ticket.isCurrent()) {
      if (result.ok) executors.onChanged?.() // a later action owns the switches
      return
    }
    if (result.resync) {
      executors.onChanged?.()
      return
    }
    if (!result.ok) {
      local.value.network_enabled = source.value ? source.value.network_enabled : !val
      networkFailed.value = true
      return
    }
    local.value.network_enabled = next.network_enabled
    local.value.vowifi_enabled = next.vowifi_enabled
    local.value.airplane_enabled = next.airplane_enabled
    executors.onChanged?.()
  }

  async function onVoWiFiToggle(rawVal: string | number | boolean) {
    const val = rawVal as boolean
    vowifiPending.value = true
    vowifiFailed.value = false
    const ticket = gate.begin()
    const next = nextMirror(local.value, 'vowifi_enabled', val)
    const result = await executors.applyVoWiFi(val, next)
    vowifiPending.value = false
    if (!ticket.isCurrent()) {
      if (result.ok) executors.onChanged?.() // a later action owns the switches
      return
    }
    if (result.resync) {
      executors.onChanged?.()
      return
    }
    if (!result.ok) {
      local.value.vowifi_enabled = source.value ? source.value.vowifi_enabled : !val
      vowifiFailed.value = true
      return
    }
    local.value.network_enabled = next.network_enabled
    local.value.vowifi_enabled = next.vowifi_enabled
    local.value.airplane_enabled = next.airplane_enabled
    executors.onChanged?.()
  }

  async function onAirplaneToggle(rawVal: string | number | boolean) {
    const val = rawVal as boolean
    airplanePending.value = true
    airplaneFailed.value = false
    const ticket = gate.begin()
    const next = nextMirror(local.value, 'airplane_enabled', val)
    const result = await executors.applyAirplane(val, next)
    airplanePending.value = false
    if (!ticket.isCurrent()) {
      if (result.ok) executors.onChanged?.() // a later action owns the switches
      return
    }
    if (result.resync) {
      executors.onChanged?.()
      return
    }
    if (!result.ok) {
      local.value.airplane_enabled = source.value ? source.value.airplane_enabled : !val
      airplaneFailed.value = true
      return
    }
    local.value.network_enabled = next.network_enabled
    local.value.vowifi_enabled = next.vowifi_enabled
    local.value.airplane_enabled = next.airplane_enabled
    executors.onChanged?.()
  }

  const phoneModePending = ref(false)
  const phoneModeFailed = ref(false)

  function withPhoneMode(cur: PolicyMirror, mode: string, strategy: string): PolicyMirror {
    const next: PolicyMirror = {
      ...cur,
      phone_mode: mode,
      data_strategy: strategy,
      vowifi_enabled: true
    }
    if (mode === 'cellular') {
      next.network_enabled = strategy === 'always' || next.network_enabled
      next.airplane_enabled = false
    } else if (mode === 'volte' || mode === 'modem_voice') {
      next.airplane_enabled = false
    } else {
      next.airplane_enabled = true
      next.network_enabled = false
    }
    return next
  }

  const wifiCallingLocksRadio = computed(() => isWifiCalling(local.value))
  const radioMode = computed(() => (wifiCallingLocksRadio.value || local.value.airplane_enabled) ? 'airplane' : 'camp')

  async function onRadioModeChange(raw: string | number | boolean) {
    if (raw !== 'airplane' && isWifiCalling(local.value)) {
      return
    }
    await onAirplaneToggle(raw === 'airplane')
  }

  async function applyPhoneSettings(next: PolicyMirror) {
    phoneModePending.value = true
    phoneModeFailed.value = false
    const ticket = gate.begin()
    const prev = { ...local.value }
    local.value.phone_mode = next.phone_mode
    local.value.data_strategy = next.data_strategy
    local.value.network_enabled = next.network_enabled
    local.value.airplane_enabled = next.airplane_enabled
    local.value.vowifi_enabled = next.vowifi_enabled
    const result = await executors.applyPhoneMode(next)
    phoneModePending.value = false
    // The values written ahead of the response go back to the saved policy
    // when it fails.
    const saved = source.value ?? prev
    const revert = () => {
      local.value.phone_mode = saved.phone_mode ?? 'wifi'
      local.value.data_strategy = saved.data_strategy ?? 'on_demand'
      local.value.network_enabled = saved.network_enabled
      local.value.airplane_enabled = saved.airplane_enabled
      local.value.vowifi_enabled = saved.vowifi_enabled
    }
    if (!ticket.isCurrent()) {
      // A later action owns the switches: reload what is saved, which also
      // drops this request's optimistic values, instead of writing them back.
      executors.onChanged?.()
      return
    }
    if (result.resync) {
      executors.onChanged?.()
      return
    }
    if (!result.ok) {
      revert()
      phoneModeFailed.value = true
      return
    }
    executors.onChanged?.()
  }

  async function onPhoneModeChange(mode: string) {
    await applyPhoneSettings(withPhoneMode(local.value, mode, local.value.data_strategy ?? 'on_demand'))
  }

  async function onDataStrategyChange(strategy: string) {
    await applyPhoneSettings(withPhoneMode(local.value, local.value.phone_mode ?? 'wifi', strategy))
  }

  return {
    local,
    networkPending,
    networkFailed,
    vowifiPending,
    vowifiFailed,
    airplanePending,
    airplaneFailed,
    phoneModePending,
    phoneModeFailed,
    wifiCallingLocksRadio,
    radioMode,
    onNetworkToggle,
    onVoWiFiToggle,
    onAirplaneToggle,
    onRadioModeChange,
    onPhoneModeChange,
    onDataStrategyChange
  }
}
