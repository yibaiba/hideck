<script setup lang="ts">
import { t, intlLocale } from '../../i18n'
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { Call24Regular, Save24Regular } from '@vicons/fluent'
import { devicesService } from '../../services/devices'
import {
  telegramCallService,
  type SimulatedCall,
  type TelegramCallAccount,
  type TelegramCallSettings,
  type TelegramCallSettingsPayload,
  type TelegramCallStatus,
} from '../../services/telegram-call'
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
} from '../../utils/telegramCallPresentation'

const STATUS_POLL_MS = 3000
const SIMULATED_DEVICE = 'sim'
const MIN_MEDIA_PORT = 1024

const emptyAccount = (): TelegramCallAccount => ({ state: 'unconfigured', target: { input: '', resolved: false } })

const form = reactive<TelegramCallSettingsPayload>({
  enabled: false,
  api_id: 0,
  api_hash: '',
  clear_api_hash: false,
  target: '',
  proxy: '',
  devices: [],
  ring_seconds: 45,
  media_port: 0,
  dial_enabled: false,
  dial_device: '',
  simulation_enabled: false,
})
const status = ref<TelegramCallStatus>({ account: emptyAccount() })
const apiHashSet = ref(false)
// Simulated calls can be started once the switch is saved.
const simulationSaved = ref(false)
const devices = ref<Array<{ id: string; name: string }>>([])
const simulatedCalls = ref<SimulatedCall[]>([])
const loading = ref(true)
const loadError = ref('')
const saving = ref(false)
const loginBusy = ref(false)
const simulating = ref(false)
const savedSnapshot = ref('')
const loginPhone = ref('')
const loginCode = ref('')
const loginPassword = ref('')
const simulatedDevice = ref(SIMULATED_DEVICE)
const simulatedCaller = ref('')
let pollTimer: number | undefined

// An unset api_id is an empty field, not a zero the user has to delete.
const apiIdText = computed({
  get: () => (form.api_id > 0 ? String(form.api_id) : ''),
  set: (value: string) => {
    const digits = value.replace(/[^0-9]/g, '').slice(0, 12)
    form.api_id = digits ? Number(digits) : 0
  },
})
const account = computed(() => status.value.account)
const accountLabel = computed(() => accountStateLabel(account.value))
const hasUnsavedChanges = computed(() => savedSnapshot.value !== JSON.stringify(form))
const credentialsReady = computed(() => form.api_id > 0 && (apiHashSet.value || form.api_hash.trim() !== ''))
const waitingForCode = computed(() => account.value.state === 'wait_code' || account.value.state === 'wait_email_code')
const liveSimulatedCalls = computed(() => simulatedCalls.value.filter(call => call.state !== 'ended'))
const recentSimulatedCalls = computed(() => simulatedCalls.value.filter(call => call.state === 'ended').slice(0, 3))
const deviceName = (id: string) => {
  if (id === SIMULATED_DEVICE) return t('telegramCall.simDevice')
  return devices.value.find(device => device.id === id)?.name || id
}

function applySettings(settings: TelegramCallSettings) {
  Object.assign(form, {
    enabled: settings.enabled,
    api_id: settings.api_id,
    api_hash: '',
    clear_api_hash: false,
    target: settings.target,
    proxy: settings.proxy,
    devices: [...(settings.devices || [])],
    ring_seconds: settings.ring_seconds,
    media_port: settings.media_port,
    dial_enabled: settings.dial_enabled,
    dial_device: settings.dial_device || '',
    simulation_enabled: settings.simulation_enabled,
  })
  apiHashSet.value = settings.api_hash_set
  simulationSaved.value = settings.simulation_enabled
  if (!settings.simulation_enabled) simulatedCalls.value = []
  status.value = settings.status
  savedSnapshot.value = JSON.stringify(form)
}

async function load() {
  loading.value = true
  loadError.value = ''
  const [settingsResult, devicesResult] = await Promise.all([
    telegramCallService.getSettings(),
    devicesService.listManaged(),
  ])
  loading.value = false
  if (!settingsResult.ok) {
    loadError.value = settingsResult.error.message || t('telegramCall.loadFailed')
    return
  }
  applySettings(settingsResult.data)
  if (devicesResult.ok) {
    devices.value = devicesResult.data.devices.map(device => ({ id: device.id, name: device.name || device.id }))
  }
  await refreshSimulatedCalls()
}

async function refreshStatus() {
  if (loading.value || loadError.value || document.hidden) return
  const result = await telegramCallService.getStatus()
  if (result.ok) status.value = result.data
  await refreshSimulatedCalls()
}

async function refreshSimulatedCalls() {
  if (!simulationSaved.value) return
  const result = await telegramCallService.listSimulatedCalls()
  if (result.ok) simulatedCalls.value = result.data
}

// The simulated dial device goes away with the simulation switch.
watch(() => form.simulation_enabled, enabled => {
  if (!enabled && form.dial_device === SIMULATED_DEVICE) form.dial_device = ''
})

async function save() {
  const inUse = form.enabled || form.dial_enabled
  if (inUse && !validTelegramTarget(form.target)) {
    ElMessage.warning(t('telegramCall.targetRequired'))
    return
  }
  if (inUse && !credentialsReady.value) {
    ElMessage.warning(t('telegramCall.credentials'))
    return
  }
  if (form.dial_enabled && !form.dial_device) {
    ElMessage.warning(t('telegramCall.deviceRequired'))
    return
  }
  if (form.media_port !== 0 && form.media_port < MIN_MEDIA_PORT) {
    ElMessage.warning(t('telegramCall.portRange', { min: MIN_MEDIA_PORT }))
    return
  }
  saving.value = true
  const result = await telegramCallService.saveSettings({ ...form, devices: [...form.devices] })
  saving.value = false
  if (!result.ok) {
    ElMessage.error(result.error.message || t('telegramCall.saveFailed'))
    return
  }
  applySettings(result.data)
  ElMessage.success(t('telegramCall.saved'))
}

async function runLogin(step: () => ReturnType<typeof telegramCallService.loginStart>, done?: string) {
  loginBusy.value = true
  const result = await step()
  loginBusy.value = false
  if (!result.ok) {
    ElMessage.error(result.error.message || t('telegramCall.signInFailed'))
    await refreshStatus()
    return false
  }
  status.value = { ...status.value, account: result.data.account }
  if (result.data.warning) ElMessage.warning(result.data.warning)
  else if (done && result.data.account.state === 'ready') ElMessage.success(done)
  return true
}

async function requestCode() {
  if (await runLogin(() => telegramCallService.loginStart(loginPhone.value.trim()))) loginCode.value = ''
}

async function submitCode() {
  if (await runLogin(() => telegramCallService.loginCode(loginCode.value.trim()), t('telegramCall.signedIn'))) loginCode.value = ''
}

async function submitPassword() {
  if (await runLogin(() => telegramCallService.loginPassword(loginPassword.value), t('telegramCall.signedIn'))) loginPassword.value = ''
}

async function cancelLogin() {
  await runLogin(() => telegramCallService.loginCancel())
  loginCode.value = ''
  loginPassword.value = ''
}

async function logout() {
  try {
    await ElMessageBox.confirm(
      t('telegramCall.logoutHint'),
      t('telegramCall.logoutTitle'),
      { type: 'warning', confirmButtonText: t('telegramCall.signOut'), cancelButtonText: t('telegramCall.cancel') },
    )
  } catch {
    return
  }
  if (await runLogin(() => telegramCallService.logout())) ElMessage.success(t('telegramCall.signedOut'))
}

async function startSimulatedCall() {
  simulating.value = true
  const result = await telegramCallService.startSimulatedCall({
    device_id: simulatedDevice.value === SIMULATED_DEVICE ? '' : simulatedDevice.value,
    caller: simulatedCaller.value.trim(),
  })
  simulating.value = false
  if (!result.ok) {
    ElMessage.error(result.error.message || t('telegramCall.simStartFailed'))
    return
  }
  ElMessage.success(form.enabled && !hasUnsavedChanges.value
    ? t('telegramCall.simForward')
    : t('telegramCall.simWeb'))
  await refreshSimulatedCalls()
}

async function endSimulatedCall(call: SimulatedCall) {
  const result = await telegramCallService.endSimulatedCall(call.call_id)
  if (!result.ok) ElMessage.error(result.error.message || t('telegramCall.simStopFailed'))
  await refreshSimulatedCalls()
}

function formatTime(value?: string) {
  if (!value) return ''
  return new Intl.DateTimeFormat(intlLocale(), { dateStyle: 'short', timeStyle: 'medium' }).format(new Date(value))
}

onMounted(async () => {
  await load()
  pollTimer = window.setInterval(refreshStatus, STATUS_POLL_MS)
})

onBeforeUnmount(() => {
  if (pollTimer !== undefined) window.clearInterval(pollTimer)
})
</script>

<template>
  <section class="tgcall-card p-5 sm:p-6" aria-labelledby="telegram-call-title">
    <div class="flex flex-col gap-4 sm:flex-row sm:items-center sm:justify-between">
      <div class="flex min-w-0 items-center gap-3">
        <div class="tgcall-icon"><el-icon size="24"><Call24Regular /></el-icon></div>
        <div class="min-w-0">
          <h3 id="telegram-call-title" class="text-lg font-bold text-[var(--ui-text)]">{{ t('telegramCall.title') }}</h3>
          <p class="text-xs text-[var(--ui-muted)]">
            {{ t('telegramCall.summary') }}
          </p>
        </div>
      </div>
      <el-switch v-model="form.enabled" :disabled="loading || saving || !!loadError" :active-text="t('telegramCall.forward')" />
    </div>

    <div v-if="loading" class="mt-6 text-sm text-[var(--ui-muted)]" role="status">{{ t('telegramCall.loading') }}</div>
    <div v-else-if="loadError" class="tgcall-load-error mt-6" role="alert">
      <span>{{ loadError }}</span>
      <el-button @click="load">{{ t('telegramCall.reload') }}</el-button>
    </div>
    <div v-else class="mt-6 grid min-w-0 gap-6 xl:grid-cols-[minmax(0,1.25fr)_minmax(300px,0.75fr)]">
      <div class="grid min-w-0 content-start gap-4 sm:grid-cols-2">
        <p class="tgcall-note sm:col-span-2">
          {{ t('telegramCall.accountHint') }}
        </p>
        <label class="tgcall-field">
          <span>api_id</span>
          <el-input v-model="apiIdText" size="large" inputmode="numeric" autocomplete="off" :placeholder="t('telegramCall.idExample')" />
        </label>
        <div class="tgcall-field">
          <label for="telegram-call-api-hash">api_hash</label>
          <el-input
            id="telegram-call-api-hash"
            v-model="form.api_hash"
            size="large"
            type="password"
            show-password
            autocomplete="off"
            :disabled="form.clear_api_hash"
            :placeholder="apiHashSet ? t('telegramCall.keepHash') : t('telegramCall.hashFormat')"
          />
          <el-checkbox v-if="apiHashSet" v-model="form.clear_api_hash">{{ t('telegramCall.clearHash') }}</el-checkbox>
        </div>
        <label class="tgcall-field sm:col-span-2">
          <span>{{ t('telegramCall.recipient') }}</span>
          <el-input v-model="form.target" size="large" :placeholder="t('telegramCall.recipientExample')" />
              <small v-if="account.target.resolved" class="tgcall-ok">{{ t('telegramCall.found', { user: userLabel(account.target.user) }) }}</small>
          <small v-else-if="account.target.error" class="tgcall-warn">{{ account.target.error }}</small>
          <small v-else>{{ t('telegramCall.who') }}</small>
        </label>
        <label class="tgcall-field sm:col-span-2">
          <span>{{ t('telegramCall.devices') }}</span>
          <el-select v-model="form.devices" multiple clearable size="large" :placeholder="t('telegramCall.allDevices')" class="!w-full">
            <el-option v-for="device in devices" :key="device.id" :label="device.name" :value="device.id" />
          </el-select>
          <small>{{ t('telegramCall.filterHint') }} <template v-if="form.simulation_enabled">{{ t('telegramCall.filterSim') }}</template></small>
        </label>
        <label class="tgcall-field">
          <span>{{ t('telegramCall.duration') }}</span>
          <el-input-number v-model="form.ring_seconds" :min="10" :max="90" controls-position="right" class="!w-full" size="large" />
          <small>{{ t('telegramCall.durationHint') }}</small>
        </label>
        <label class="tgcall-field">
          <span>{{ t('telegramCall.port') }}</span>
          <el-input-number v-model="form.media_port" :min="0" :max="65535" controls-position="right" class="!w-full" size="large" />
          <small>{{ t('telegramCall.portHint') }}</small>
        </label>
        <div class="tgcall-dial sm:col-span-2">
          <div class="flex items-center justify-between gap-3">
            <strong>{{ t('telegramCall.dial') }}</strong>
            <el-switch v-model="form.dial_enabled" :disabled="saving" :aria-label="t('telegramCall.dial')" />
          </div>
          <p>
          {{ t('telegramCall.dialHint') }}

          </p>
          <label class="tgcall-field">
            <span>{{ t('telegramCall.dialDevice') }}</span>
            <el-select v-model="form.dial_device" size="large" class="!w-full" :placeholder="t('telegramCall.select')" :disabled="!form.dial_enabled">
              <el-option v-if="form.simulation_enabled" :label="t('telegramCall.simOption')" :value="SIMULATED_DEVICE" />
              <el-option v-for="device in devices" :key="device.id" :label="device.name" :value="device.id" />
            </el-select>
            <small v-if="form.simulation_enabled">{{ t('telegramCall.simDialHint') }}</small>
          </label>
        </div>
        <label class="tgcall-field sm:col-span-2">
          <span>{{ t('telegramCall.proxy') }}</span>
          <el-input v-model="form.proxy" size="large" placeholder="socks5://127.0.0.1:1080" autocomplete="off" />
          <small>{{ t('telegramCall.proxyHint') }}</small>
        </label>
        <div class="tgcall-dial sm:col-span-2">
          <div class="flex items-center justify-between gap-3">
            <strong>{{ t('telegramCall.simulation') }}</strong>
            <el-switch v-model="form.simulation_enabled" :disabled="saving" :aria-label="t('telegramCall.simTitle')" />
          </div>
          <p>
          {{ t('telegramCall.simHint') }}
          </p>
        </div>
        <div class="tgcall-actions sm:col-span-2">
          <el-button size="large" type="primary" :loading="saving" :disabled="saving || !hasUnsavedChanges" @click="save">
            <el-icon><Save24Regular /></el-icon>{{ t('telegramCall.save') }}
          </el-button>
          <p v-if="hasUnsavedChanges" class="text-xs text-[var(--ui-muted)]">{{ t('telegramCall.unsaved') }}</p>
        </div>
      </div>

      <aside class="tgcall-side">
        <div class="tgcall-panel" aria-live="polite">
          <div class="flex items-center justify-between gap-3">
            <strong>{{ t('telegramCall.account') }}</strong>
            <span class="tgcall-badge" :class="`is-${accountLabel.tone}`">{{ accountLabel.text }}</span>
          </div>
          <p v-if="account.error" class="tgcall-warn mt-2 break-words">{{ account.error }}</p>

          <p v-if="account.state === 'unconfigured'" class="tgcall-hint">{{ t('telegramCall.setup') }}</p>
          <p v-else-if="account.state === 'connecting'" class="tgcall-hint">{{ t('telegramCall.server') }}</p>
          <p v-else-if="account.state === 'error'" class="tgcall-hint">{{ t('telegramCall.retry') }}</p>

          <form v-else-if="account.state === 'logged_out'" class="tgcall-login" @submit.prevent="requestCode">
            <label for="telegram-call-phone">{{ t('telegramCall.phone') }}</label>
            <el-input id="telegram-call-phone" v-model="loginPhone" size="large" placeholder="+8613800138000" autocomplete="off" />
            <el-button native-type="submit" type="primary" :loading="loginBusy" :disabled="loginBusy || !loginPhone.trim()">{{ t('telegramCall.getCode') }}</el-button>
          </form>

          <form v-else-if="waitingForCode" class="tgcall-login" @submit.prevent="submitCode">
            <p class="tgcall-hint">{{ account.login_phone }}：{{ codeDeliveryHint(account) }}</p>
            <label for="telegram-call-code">{{ t('telegramCall.code') }}</label>
            <el-input
              id="telegram-call-code"
              v-model="loginCode"
              size="large"
              inputmode="numeric"
              autocomplete="one-time-code"
              :maxlength="account.code_length || 12"
            />
            <div class="tgcall-login-actions">
              <el-button native-type="submit" type="primary" :loading="loginBusy" :disabled="loginBusy || !loginCode.trim()">{{ t('telegramCall.signIn') }}</el-button>
              <el-button :disabled="loginBusy" @click="cancelLogin">{{ t('telegramCall.cancel') }}</el-button>
            </div>
          </form>

          <form v-else-if="account.state === 'wait_password'" class="tgcall-login" @submit.prevent="submitPassword">
            <p class="tgcall-hint">
              {{ t('telegramCall.twoStep') }} <template v-if="account.password_hint">{{ t('telegramCall.hint', { hint: account.password_hint }) }}</template>
            </p>
            <label for="telegram-call-password">{{ t('telegramCall.password') }}</label>
            <el-input id="telegram-call-password" v-model="loginPassword" size="large" type="password" show-password autocomplete="off" />
            <div class="tgcall-login-actions">
              <el-button native-type="submit" type="primary" :loading="loginBusy" :disabled="loginBusy || !loginPassword">{{ t('telegramCall.signIn') }}</el-button>
              <el-button :disabled="loginBusy" @click="cancelLogin">{{ t('telegramCall.cancel') }}</el-button>
            </div>
          </form>

          <div v-else-if="account.state === 'ready'" class="tgcall-login">
            <p class="tgcall-hint">{{ t('telegramCall.current', { user: userLabel(account.self) }) }}</p>
            <el-button :loading="loginBusy" :disabled="loginBusy" @click="logout">{{ t('telegramCall.signOut') }}</el-button>
          </div>
        </div>

        <div class="tgcall-panel" aria-live="polite">
          <strong>{{ t('telegramCall.status') }}</strong>
          <p v-if="status.active" class="mt-2">
          {{ t('telegramCall.active', { state: forwardStateLabel(status.active), peer: status.active.peer || t('telegramCall.unknown'), device: deviceName(status.active.device_id) }) }}
          </p>
          <p v-else class="tgcall-hint">{{ t('telegramCall.noCall') }}</p>
          <p v-if="status.last" class="mt-2 text-xs" :class="forwardResultFailed(status.last) ? 'tgcall-warn' : 'text-[var(--ui-muted)]'">
            {{ status.last.direction === 'outbound' ? t('telegramCall.lastOutbound') : t('telegramCall.lastInbound') }} {{ formatTime(status.last.ended_at) }} · {{ status.last.peer || t('telegramCall.unknown') }} · {{ forwardResultLabel(status.last) }}
            <template v-if="status.last.detail">（{{ status.last.detail }}）</template>
          </p>
        </div>

        <div v-if="simulationSaved" class="tgcall-panel">
          <strong>{{ t('telegramCall.simTitle') }}</strong>
          <p class="tgcall-hint">
          {{ t('telegramCall.simHelp') }}

          </p>
          <div class="tgcall-simulate">
            <el-select v-model="simulatedDevice" size="large" :aria-label="t('telegramCall.simTarget')">
              <el-option :label="t('telegramCall.simDevice')" :value="SIMULATED_DEVICE" />
              <el-option v-for="device in devices" :key="device.id" :label="device.name" :value="device.id" />
            </el-select>
            <el-input v-model="simulatedCaller" size="large" :placeholder="t('telegramCall.caller')" :aria-label="t('telegramCall.callerLabel')" />
            <el-button type="primary" plain :loading="simulating" :disabled="simulating" @click="startSimulatedCall">{{ t('telegramCall.startSim') }}</el-button>
          </div>
          <ul v-if="liveSimulatedCalls.length || recentSimulatedCalls.length" class="tgcall-sim-list">
            <li v-for="call in [...liveSimulatedCalls, ...recentSimulatedCalls]" :key="call.call_id">
              <div class="min-w-0">
                <div class="font-semibold text-[var(--ui-text)]">{{ simulatedCallTitle(call, deviceName(call.device_id)) }}</div>
                <div class="text-xs text-[var(--ui-muted)]">
                  {{ simulatedCallStateLabel(call) }}
                  <template v-if="call.answered_at"> · {{ simulatedCallHeardAudio(call) ? t('telegramCall.heard') : t('telegramCall.notHeard') }}</template>
                  <template v-if="call.digits"> · {{ t('telegramCall.digits') }} <code>{{ call.digits }}</code></template>
                </div>
              </div>
              <el-button v-if="call.state !== 'ended'" size="small" @click="endSimulatedCall(call)">{{ t('telegramCall.hangup') }}</el-button>
            </li>
          </ul>
        </div>
      </aside>
    </div>
  </section>
</template>

<style scoped>
.tgcall-card { grid-column: 1 / -1; border-top: 1px solid var(--ui-border); }
.tgcall-icon { width: 48px; height: 48px; flex: none; display: grid; place-items: center; border-radius: var(--ui-radius-md); color: var(--ui-accent); background: var(--ui-selected); }
.tgcall-note { padding: 12px 14px; border: 1px solid var(--ui-border); border-radius: var(--ui-radius-lg); background: var(--ui-surface-muted); color: var(--ui-text-muted); font-size: 13px; line-height: 1.6; }
.tgcall-note strong { color: var(--ui-text); }
.tgcall-field { display: grid; min-width: 0; align-content: start; gap: 8px; color: var(--ui-text-muted); font-size: 12px; font-weight: 700; }
.tgcall-field small { font-weight: 400; line-height: 1.5; }
.tgcall-dial { display: grid; min-width: 0; gap: 10px; padding: 14px; border: 1px solid var(--ui-border); border-radius: var(--ui-radius-lg); font-size: 13px; }
.tgcall-dial strong { color: var(--ui-text); }
.tgcall-dial p { color: var(--ui-text-muted); font-size: 12px; line-height: 1.6; }
.tgcall-dial code { font-family: var(--el-font-family-mono, ui-monospace, monospace); color: var(--ui-text); }
.tgcall-ok { color: var(--ui-success); }
.tgcall-warn { color: var(--ui-danger); }
.tgcall-actions { display: flex; flex-wrap: wrap; align-items: center; gap: 10px; }
.tgcall-actions :deep(.el-button) { min-height: 44px; }
.tgcall-side { display: grid; align-content: start; gap: 16px; min-width: 0; }
.tgcall-panel { min-width: 0; padding: 16px; border: 1px solid var(--ui-border); border-radius: var(--ui-radius-lg); background: var(--ui-surface-muted); font-size: 13px; }
.tgcall-hint { margin-top: 8px; color: var(--ui-text-muted); font-size: 12px; line-height: 1.6; }
.tgcall-badge { flex: none; padding: 2px 10px; border-radius: 999px; font-size: 12px; font-weight: 650; border: 1px solid var(--ui-border); color: var(--ui-text-muted); }
.tgcall-badge.is-ok { color: var(--ui-success); border-color: color-mix(in srgb, var(--ui-success) 45%, var(--ui-border)); }
.tgcall-badge.is-pending { color: var(--ui-accent); border-color: color-mix(in srgb, var(--ui-accent) 45%, var(--ui-border)); }
.tgcall-badge.is-warn { color: var(--ui-danger); border-color: color-mix(in srgb, var(--ui-danger) 45%, var(--ui-border)); }
.tgcall-login { display: grid; gap: 8px; margin-top: 10px; }
.tgcall-login label { color: var(--ui-text-muted); font-size: 12px; font-weight: 700; }
.tgcall-login :deep(.el-button) { min-height: 44px; margin-left: 0; }
.tgcall-login-actions { display: flex; gap: 8px; }
.tgcall-simulate { display: grid; gap: 8px; margin-top: 10px; }
.tgcall-simulate :deep(.el-button) { min-height: 44px; margin-left: 0; }
.tgcall-sim-list { display: grid; gap: 8px; margin-top: 12px; padding: 0; list-style: none; }
.tgcall-sim-list li { display: flex; align-items: center; justify-content: space-between; gap: 12px; padding: 10px; border-radius: var(--ui-radius-md); background: var(--el-bg-color); }
.tgcall-sim-list code { font-family: var(--el-font-family-mono, ui-monospace, monospace); color: var(--ui-text); }
.tgcall-load-error { display: flex; align-items: center; justify-content: space-between; gap: 12px; padding: 16px; border: 1px dashed var(--ui-border); border-radius: var(--ui-radius-md); color: var(--ui-danger); }
@media (max-width: 640px) {
  .tgcall-actions :deep(.el-button), .tgcall-login-actions :deep(.el-button) { width: 100%; }
  .tgcall-login-actions { flex-direction: column; }
  .tgcall-load-error { align-items: stretch; flex-direction: column; }
}
</style>
