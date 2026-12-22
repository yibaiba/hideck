import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

function source(relativePath: string): string {
  return readFileSync(new URL(relativePath, import.meta.url), 'utf8')
}

const settings = source('../src/views/Settings.vue')
const qrPanel = source('../src/components/settings/NotificationQrConnect.vue')
const weixinPanel = source('../src/components/settings/WeixinNotificationTab.vue')
const wecomPanel = source('../src/components/settings/WeComBotNotificationTab.vue')
const feishuPanel = source('../src/components/settings/FeishuNotificationTab.vue')
const telegramPanel = source('../src/components/settings/TelegramNotificationTab.vue')
const settingsStore = source('../src/stores/settings.ts')
const systemService = source('../src/services/system.ts')
const polling = source('../src/composables/useNotificationQR.ts')
const bindingPolling = source('../src/composables/useNotificationBindingPoll.ts')

test('settings separates personal Weixin, WeCom Bot, WeCom Webhook, and QQ', () => {
  assert.match(settings, /<el-tab-pane :label="t\('settingsPage\.view\.weixin'\)" name="weixin"/)
  assert.match(settings, /:aria-label="t\('settingsPage\.view\.weixinAria'\)"/)
  assert.match(settings, /<el-tab-pane :label="t\('settingsPage\.view\.wecomBot'\)" name="wecom-bot"/)
  assert.match(settings, /<el-tab-pane :label="t\('settingsPage\.view\.wecomWebhook'\)" name="wecom"/)
  assert.match(settings, /<el-tab-pane label="QQ Bot" name="qq"/)
})

test('Telegram uses token onboarding with an explicit private-chat binding state', () => {
  assert.match(settings, /<TelegramNotificationTab/)
  assert.match(telegramPanel, /@BotFather/)
  assert.match(telegramPanel, /boundTarget \? t\('settingsPage\.telegram\.bound', \{ target: boundTarget \}\) : t\('settingsPage\.telegram\.unbound'\)/)
  assert.match(telegramPanel, /<label for="telegram-chat-id"[^>]*>\{\{ t\('settingsPage\.telegram\.chatId'\) \}\}<\/label>/)
  assert.match(telegramPanel, /grid-cols-1 gap-4 sm:grid-cols-2/)
  assert.doesNotMatch(telegramPanel, /NotificationQrConnect|useNotificationQR|QrcodeVue|settingsPage\.qr\.|二维码/)
})

test('Telegram recording delivery defaults to a voice bubble and remains configurable', () => {
  assert.match(telegramPanel, /id="telegram-recording-mode-label"[^>]*>\{\{ t\('settingsPage\.telegram\.recordingMode'\) \}\}/)
  assert.match(telegramPanel, /label: t\('settingsPage\.telegram\.voice'\), value: 'voice'/)
  assert.match(telegramPanel, /label: t\('settingsPage\.telegram\.audio'\), value: 'audio'/)
  assert.match(telegramPanel, /v-model="telegramForm\.recording_mode"/)
  assert.match(settingsStore, /recording_mode: 'voice'/)
  assert.match(settingsStore, /recording_mode: telegramForm\.value\.recording_mode/)
  assert.match(systemService, /recording_mode: TelegramRecordingMode/)
})

test('WeCom QR reminds the user to message the bot after scan', () => {
  assert.match(weixinPanel, /:activate-hint="t\('settingsPage\.weixin\.activate'\)"/)
  assert.match(weixinPanel, /\{\{ t\('settingsPage\.weixin\.conversationChannel'\) \}\}/)
  assert.match(weixinPanel, /\{\{ t\('settingsPage\.weixin\.conversationHint'\) \}\}/)
  assert.match(weixinPanel, /boundUsers\.length \? t\('settingsPage\.weixin\.bound', \{ targets: boundUsers\.join\(', '\) \}\)/)
  assert.match(weixinPanel, /useNotificationBindingPoll/)
  assert.match(weixinPanel, /refreshNotificationBinding\('weixin'\)/)
  assert.doesNotMatch(weixinPanel, /fetchNotifications\(\{ silent: true \}\)/)
  assert.match(weixinPanel, /RefreshButton/)
  assert.match(wecomPanel, /:activate-hint="t\('settingsPage\.wecom\.activate'\)"/)
  assert.match(wecomPanel, /useNotificationBindingPoll/)
  assert.match(wecomPanel, /refreshNotificationBinding\('wecom-bot'\)/)
  assert.match(wecomPanel, /RefreshButton/)
  assert.match(feishuPanel, /useNotificationQR\('feishu'/)
  assert.match(feishuPanel, /:activate-hint="t\('settingsPage\.feishu\.activate'\)"/)
  assert.match(feishuPanel, /useNotificationBindingPoll/)
  assert.match(feishuPanel, /refreshNotificationBinding\('feishu'\)/)
  assert.match(feishuPanel, /RefreshButton/)
  assert.match(qrPanel, /showActivateHint/)
  assert.match(qrPanel, /role="status"/)
  assert.match(qrPanel, /ElMessage\.warning/)
  assert.match(qrPanel, /shouldShowQRActivateHint\(props\.session, props\.connected\)/)
})

test('binding polling coalesces snapshots while full refresh starts a fresh request', () => {
  assert.match(settingsStore, /notificationSnapshotRequest/)
  assert.match(settingsStore, /notificationBindingHandlers\[channel\]\[mode\]/)
  assert.match(settingsStore, /mergeIDs\(feishuForm\.value\.chat_ids/)
  assert.doesNotMatch(bindingPolling, /fetchNotifications/)
  assert.match(
    settingsStore,
    /async function fetchNotifications[\s\S]*?const result = await getNotificationSnapshot\(true\)/
  )
  assert.match(settingsStore, /getNotificationSnapshot\(mode === 'replace'\)/)
  assert.equal(settingsStore.match(/systemService\.getNotifications\(\)/g)?.length, 2)
})

test('QR panel renders a stable code and accessible status and actions', () => {
  assert.match(qrPanel, /QrcodeVue/)
  assert.match(qrPanel, /:size="184"/)
  assert.match(qrPanel, /aria-live="polite"/)
  assert.match(qrPanel, /:aria-label="t\('settingsPage\.qr\.cancelScan'\)"/)
  assert.match(qrPanel, /min-height: 216px/)
  assert.match(qrPanel, /:class="\{ 'is-visible': polling \}"/)
  assert.match(qrPanel, /min-width: 4em/)
  assert.match(qrPanel, /visibility: hidden/)
  assert.doesNotMatch(qrPanel, /v-if="polling"/)
})

test('QR polling cancels timers and active sessions on unmount', () => {
  assert.match(polling, /onBeforeUnmount/)
  assert.match(polling, /clearTimer\(\)/)
  assert.match(polling, /notificationOnboardingService\.cancel/)
})
