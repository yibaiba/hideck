import { locale } from '../src/i18n'
import assert from 'node:assert/strict'
import test from 'node:test'
import type { SimulatedCall, TelegramCallAccount } from '../src/services/telegram-call'
import {
  accountStateLabel,
  codeDeliveryHint,
  forwardResultFailed,
  forwardResultLabel,
  forwardStateLabel,
  simulatedCallHeardAudio,
  simulatedCallStateLabel,
  simulatedCallTitle,
  userLabel,
  validTelegramTarget,
} from '../src/utils/telegramCallPresentation'

const account = (overrides: Partial<TelegramCallAccount>): TelegramCallAccount => ({
  state: 'logged_out',
  target: { input: '', resolved: false },
  ...overrides,
})

const simulated = (overrides: Partial<SimulatedCall>): SimulatedCall => ({
  call_id: 'sim-1',
  device_id: 'sim',
  caller: '10000000000',
  state: 'ringing',
  started_at: '2026-01-01T00:00:00Z',
  digits: '',
  frames_received: 0,
  peak_level: 0,
  held: false,
  ...overrides,
})

test('account states read as what the user has to do next', () => {
  assert.deepEqual(accountStateLabel(account({ state: 'ready' })), { text: '已登录', tone: 'ok' })
  assert.equal(accountStateLabel(account({ state: 'error' })).tone, 'warn')
  assert.equal(accountStateLabel(account({ state: 'wait_password' })).text, '等待两步验证密码')
  assert.equal(accountStateLabel(account({ state: 'unconfigured' })).text, '未配置')
})

test('a user is named by name and username when both exist', () => {
  assert.equal(userLabel({ id: 1, name: 'Ada', username: 'ada_l' }), 'Ada（@ada_l）')
  assert.equal(userLabel({ id: 1, name: 'Ada' }), 'Ada')
  assert.equal(userLabel({ id: 7, name: '', username: 'only_name' }), '@only_name')
  assert.equal(userLabel({ id: 7, name: '' }), '7')
  assert.equal(userLabel(undefined), '')
})

test('the code hint says where Telegram sent the code', () => {
  assert.match(codeDeliveryHint(account({ code_delivery: 'app' })), /Telegram 客户端/)
  assert.match(codeDeliveryHint(account({ code_delivery: 'sms' })), /短信/)
  assert.match(codeDeliveryHint(account({ code_delivery: 'email:a**@g***.com' })), /a\*\*@g\*\*\*\.com/)
  assert.match(codeDeliveryHint(account({})), /已发送/)
})

test('forward results are labelled and failures are told apart', () => {
  const result = { call_id: 'c', device_id: 'd', peer: 'p', ended_at: '2026-01-01T00:00:00Z' }
  assert.equal(forwardResultLabel({ ...result, outcome: 'declined' }), '在 Telegram 拒接，来电已挂断')
  assert.equal(forwardResultLabel({ ...result, outcome: 'something_new' }), 'something_new')
  assert.equal(forwardResultFailed({ ...result, outcome: 'telegram_failed' }), true)
  assert.equal(forwardResultFailed({ ...result, outcome: 'no_answer' }), false)
})

test('a call dialed from the chat reads as dialing, not forwarding', () => {
  const result = { call_id: 'c', device_id: 'd', peer: 'p', ended_at: '2026-01-01T00:00:00Z', direction: 'outbound' as const }
  assert.equal(forwardResultLabel({ ...result, outcome: 'declined' }), '在 Telegram 拒接，未拨出')
  assert.equal(forwardResultLabel({ ...result, outcome: 'no_answer' }), 'Telegram 无人接听，未拨出')
  assert.equal(forwardResultLabel({ ...result, outcome: 'not_connected' }), '已拨出，未接通')
  assert.equal(forwardResultLabel({ ...result, outcome: 'something_new' }), 'something_new')
  assert.equal(forwardResultFailed({ ...result, outcome: 'dial_failed' }), true)
  assert.equal(forwardResultFailed({ ...result, outcome: 'not_connected' }), false)

  const active = { call_id: '', device_id: 'sim', peer: '10086', started_at: '2026-01-01T00:00:00Z' }
  assert.equal(forwardStateLabel({ ...active, direction: 'outbound', state: 'ringing' }), '等待在 Telegram 接听以确认拨出')
  assert.equal(forwardStateLabel({ ...active, direction: 'outbound', state: 'dialing' }), '正在拨打')
  assert.equal(forwardStateLabel({ ...active, direction: 'outbound', state: 'connected' }), '外拨通话中')
  assert.equal(forwardStateLabel({ ...active, direction: 'inbound', state: 'ringing' }), 'Telegram 响铃中')
  assert.equal(forwardStateLabel({ ...active, direction: 'inbound', state: 'connected' }), '通话中')
})

test('simulated calls name both ends in the direction of the call', () => {
  assert.equal(simulatedCallTitle(simulated({ caller: '13800138000' }), '模拟设备'), '13800138000 → 模拟设备')
  const dialed = simulated({ direction: 'outbound', caller: '', callee: '10086' })
  assert.equal(simulatedCallTitle(dialed, '模拟设备'), '模拟设备 → 10086')
  assert.equal(simulatedCallStateLabel(dialed), '对方响铃中')
  assert.equal(simulatedCallStateLabel({ ...dialed, state: 'ended', end_reason: 'busy' }), '已结束 · 对方拒接')
  assert.equal(simulatedCallStateLabel({ ...dialed, state: 'ended', end_reason: 'no_answer' }), '已结束 · 对方无人接听')
})

test('simulated calls show their state, end reason and whether audio arrived', () => {
  assert.equal(simulatedCallStateLabel(simulated({})), '响铃中')
  assert.equal(simulatedCallStateLabel(simulated({ state: 'connected', held: true })), '通话中（保持）')
  assert.equal(simulatedCallStateLabel(simulated({ state: 'ended', end_reason: 'remote_cancel' })), '已结束 · 对方放弃（未接）')
  assert.equal(simulatedCallStateLabel(simulated({ state: 'ended', end_reason: 'odd' })), '已结束 · odd')
  assert.equal(simulatedCallHeardAudio(simulated({ frames_received: 50, peak_level: 9000 })), true)
  assert.equal(simulatedCallHeardAudio(simulated({ frames_received: 50, peak_level: 8 })), false)
})

test('targets are accepted as username, phone number or numeric id', () => {
  for (const value of ['@hideck_owner', 'https://t.me/hideck_owner', 't.me/hideck_owner', '+86 138-0013-8000', '123456789']) {
    assert.equal(validTelegramTarget(value), true, value)
  }
  for (const value of ['', 'hideck_owner', '@ab', '+12', '13800138000x', 'not a target']) {
    assert.equal(validTelegramTarget(value), false, value)
  }
})

test('Telegram call outcomes follow the active language', () => {
  const original = locale.value
  try {
    locale.value = 'en'
    assert.equal(accountStateLabel(account({ state: 'ready' })).text, 'Signed in')
    const call = simulated({ state: 'ended', end_reason: 'local_hangup' })
    assert.equal(simulatedCallStateLabel(call), 'Ended · You hung up')
    locale.value = 'zh-CN'
    assert.equal(simulatedCallStateLabel(call), '已结束 · 本端挂断')
  } finally {
    locale.value = original
  }
})
