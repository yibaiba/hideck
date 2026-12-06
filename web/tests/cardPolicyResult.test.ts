import assert from 'node:assert/strict'
import test from 'node:test'
import { nextTick, ref } from 'vue'
import { useCardPolicyFields } from '../src/composables/useCardPolicyFields'
import { useCardPolicyToggles, type PolicyMirror, type ToggleResult } from '../src/composables/useCardPolicyToggles'
import { policyActionOutcome } from '../src/utils/cardPolicyResult'
import type { CardPolicy } from '../src/types/api'

// Maintainer 12-02 (#127): "两个卡策略面板对 SUPERSEDED、已保存但停止失败等结果要统一处理。
// 不能简单回滚成旧值，也不能把 superseded 当作普通 ok=true 后继续回写旧请求的乐观目标；
// 需要按当前保存值重同步，并阻止旧回包覆盖后续操作。"

function mirror(partial: Partial<PolicyMirror> = {}): PolicyMirror {
  return {
    network_enabled: false,
    vowifi_enabled: false,
    airplane_enabled: false,
    phone_mode: 'wifi',
    data_strategy: 'on_demand',
    ...partial
  }
}

test('a saved policy whose runtime step did not finish asks for a resync', () => {
  for (const code of ['VOWIFI_START_SUPERSEDED', 'VOWIFI_OLD_TASK_EXITING', 'card_policy_saved_restart_failed']) {
    const o = policyActionOutcome({ ok: false, error: { code, message: '设置已保存' } })
    assert.deepEqual({ ok: o.ok, resync: o.resync, level: o.notice?.level }, { ok: true, resync: true, level: 'warning' }, code)
  }
  assert.deepEqual(policyActionOutcome({ ok: false, error: { message: '什么都没有改' } }), { ok: false })
  // 202 from a device action ({pending}) and from the card policy PUT ({status: 'pending'}).
  assert.equal(policyActionOutcome({ ok: true, data: { pending: true } }).notice?.level, 'info')
  assert.equal(policyActionOutcome({ ok: true, data: { status: 'pending' } }).notice?.level, 'info')
  assert.equal(policyActionOutcome({ ok: true, data: { status: 'pending', message: '连上后请再点一次' } }).notice?.message,
    '连上后请再点一次', 'the 202 notice dropped the server message')
  assert.deepEqual(policyActionOutcome({ ok: true, data: true }), { ok: true })
})

test('a resync result neither writes the requested values nor reverts them, and reloads', async () => {
  const source = ref<PolicyMirror | null>(mirror({ network_enabled: true }))
  let reloads = 0
  const toggles = useCardPolicyToggles(source, {
    applyNetwork: async () => ({ ok: true }),
    applyVoWiFi: async () => ({ ok: true, resync: true }),
    applyAirplane: async () => ({ ok: true }),
    applyPhoneMode: async () => ({ ok: true, resync: true }),
    onChanged: () => { reloads++ }
  })
  await nextTick()

  // Turning WiFi calling on would also turn data off and airplane on.
  await toggles.onVoWiFiToggle(true)
  assert.equal(toggles.local.value.network_enabled, true)
  assert.equal(toggles.local.value.airplane_enabled, false)
  assert.equal(toggles.vowifiFailed.value, false)
  assert.equal(reloads, 1)

  // The phone mode is written optimistically; a resync does not revert it.
  await toggles.onPhoneModeChange('cellular')
  assert.equal(toggles.local.value.phone_mode, 'cellular')
  assert.equal(toggles.phoneModeFailed.value, false)
  assert.equal(reloads, 2)

  // The reload brings the saved policy in.
  source.value = mirror({ vowifi_enabled: true, phone_mode: 'cellular' })
  await nextTick()
  assert.equal(toggles.local.value.vowifi_enabled, true)
  assert.equal(toggles.local.value.network_enabled, false)
})

test('a response that returns after a later action does not overwrite it', async () => {
  const source = ref<PolicyMirror | null>(mirror())
  let finishNetwork: (r: ToggleResult) => void = () => {}
  const toggles = useCardPolicyToggles(source, {
    applyNetwork: () => new Promise((resolve) => { finishNetwork = resolve }),
    applyVoWiFi: async () => ({ ok: true }),
    applyAirplane: async () => ({ ok: true }),
    applyPhoneMode: async () => ({ ok: true })
  })
  await nextTick()

  const network = toggles.onNetworkToggle(true)
  await toggles.onAirplaneToggle(true)
  assert.equal(toggles.local.value.airplane_enabled, true)
  finishNetwork({ ok: true })
  await network

  assert.equal(toggles.local.value.airplane_enabled, true, 'the earlier data request turned airplane back off')
  assert.equal(toggles.local.value.network_enabled, false)
  assert.equal(toggles.networkPending.value, false)
})

test('a policy field saved but not applied reloads instead of reverting', async () => {
  const source = ref<CardPolicy | null>({
    iccid: '8986001', network_enabled: false, vowifi_enabled: true, airplane_enabled: true,
    ip_version: 'v4', apn: '', source: 'user', vowifi_upstream_proxy_id: ''
  })
  let reloads = 0
  const fields = useCardPolicyFields(source, async () => ({
    ok: false, error: { code: 'VOWIFI_START_SUPERSEDED', message: '卡策略已保存，WiFi calling 重连被后续操作取代' }
  }), () => { reloads++ })
  await nextTick()

  fields.vowifiUpstreamProxyID.value = 'direct'
  await fields.saveVowifiUpstreamProxy()

  assert.equal(fields.vowifiUpstreamProxyID.value, 'direct')
  assert.equal(reloads, 1)
})

test('a failure reverts to the saved policy and keeps its hint; a late response reloads only if it saved', async () => {
  for (const earlier of [{ ok: true }, { ok: false }]) {
    const source = ref<PolicyMirror | null>(mirror({ network_enabled: true }))
    let finishVoWiFi: (r: ToggleResult) => void = () => {}
    let reloads = 0
    const toggles = useCardPolicyToggles(source, {
      applyNetwork: async () => ({ ok: true }),
      applyVoWiFi: () => new Promise((resolve) => { finishVoWiFi = resolve }),
      applyAirplane: async () => ({ ok: true }),
      applyPhoneMode: async () => ({ ok: false }),
      onChanged: () => { reloads++ }
    })
    await nextTick()

    const vowifi = toggles.onVoWiFiToggle(true)
    await toggles.onPhoneModeChange('modem_voice') // later, fails
    assert.equal(toggles.local.value.phone_mode, 'wifi', 'the failed mode is not reverted to the saved one')
    assert.equal(toggles.local.value.network_enabled, true)
    assert.equal(reloads, 0, 'a failure reloads, which clears its hint')
    finishVoWiFi(earlier)
    await vowifi
    await nextTick()

    assert.equal(reloads, earlier.ok ? 1 : 0, `earlier ok=${earlier.ok}: only a saved late response reloads`)
    assert.equal(toggles.phoneModeFailed.value, true, 'the failure hint is gone')
    assert.equal(toggles.local.value.network_enabled, true, 'the stale response wrote the switches')
  }
})

test('an earlier optimistic change that fails late reloads instead of overwriting a later action', async () => {
  const source = ref<PolicyMirror | null>(mirror())
  let finishPhone: (r: ToggleResult) => void = () => {}
  let reloads = 0
  const toggles = useCardPolicyToggles(source, {
    applyNetwork: async () => ({ ok: true }),
    applyVoWiFi: async () => ({ ok: true }),
    applyAirplane: async () => ({ ok: true }),
    applyPhoneMode: () => new Promise((resolve) => { finishPhone = resolve }),
    onChanged: () => { reloads++ }
  })
  await nextTick()

  const phone = toggles.onPhoneModeChange('cellular') // writes cellular ahead of the response
  await toggles.onAirplaneToggle(true) // a later action, saved
  const reloadsBefore = reloads
  finishPhone({ ok: false })
  await phone

  assert.equal(reloads, reloadsBefore + 1, 'the late failure did not reload the saved policy')
  assert.equal(toggles.local.value.airplane_enabled, true, 'the late failure overwrote the later action')
  source.value = mirror({ airplane_enabled: true }) // what the reload brings
  await nextTick()
  assert.equal(toggles.local.value.phone_mode, 'wifi', 'the failed optimistic mode stayed on screen')
})
