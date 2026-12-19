<script setup lang="ts">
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
  if (id === SIMULATED_DEVICE) return '模拟设备'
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
    loadError.value = settingsResult.error.message || 'Telegram 通话转接设置加载失败'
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
    ElMessage.warning('请填写接听人：@用户名、带 + 的手机号，或数字用户 ID')
    return
  }
  if (inUse && !credentialsReady.value) {
    ElMessage.warning('启用前需要填写 api_id 和 api_hash')
    return
  }
  if (form.dial_enabled && !form.dial_device) {
    ElMessage.warning('请选择外拨使用的设备')
    return
  }
  if (form.media_port !== 0 && form.media_port < MIN_MEDIA_PORT) {
    ElMessage.warning(`通话音频端口需在 ${MIN_MEDIA_PORT} 到 65535 之间，或填 0 由系统选择`)
    return
  }
  saving.value = true
  const result = await telegramCallService.saveSettings({ ...form, devices: [...form.devices] })
  saving.value = false
  if (!result.ok) {
    ElMessage.error(result.error.message || 'Telegram 通话转接设置保存失败')
    return
  }
  applySettings(result.data)
  ElMessage.success('Telegram 通话转接设置已保存')
}

async function runLogin(step: () => ReturnType<typeof telegramCallService.loginStart>, done?: string) {
  loginBusy.value = true
  const result = await step()
  loginBusy.value = false
  if (!result.ok) {
    ElMessage.error(result.error.message || 'Telegram 登录失败')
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
  if (await runLogin(() => telegramCallService.loginCode(loginCode.value.trim()), 'Telegram 账号已登录')) loginCode.value = ''
}

async function submitPassword() {
  if (await runLogin(() => telegramCallService.loginPassword(loginPassword.value), 'Telegram 账号已登录')) loginPassword.value = ''
}

async function cancelLogin() {
  await runLogin(() => telegramCallService.loginCancel())
  loginCode.value = ''
  loginPassword.value = ''
}

async function logout() {
  try {
    await ElMessageBox.confirm(
      '退出后 HiDeck 将不再把来电转接到 Telegram，也不能从 Telegram 外拨，本机保存的登录会话也会删除。',
      '退出 Telegram 账号',
      { type: 'warning', confirmButtonText: '退出登录', cancelButtonText: '取消' },
    )
  } catch {
    return
  }
  if (await runLogin(() => telegramCallService.logout())) ElMessage.success('已退出 Telegram 账号')
}

async function startSimulatedCall() {
  simulating.value = true
  const result = await telegramCallService.startSimulatedCall({
    device_id: simulatedDevice.value === SIMULATED_DEVICE ? '' : simulatedDevice.value,
    caller: simulatedCaller.value.trim(),
  })
  simulating.value = false
  if (!result.ok) {
    ElMessage.error(result.error.message || '模拟来电发起失败')
    return
  }
  ElMessage.success(form.enabled && !hasUnsavedChanges.value
    ? '模拟来电已响铃，Telegram 即将来电'
    : '模拟来电已响铃，可在电话页接听')
  await refreshSimulatedCalls()
}

async function endSimulatedCall(call: SimulatedCall) {
  const result = await telegramCallService.endSimulatedCall(call.call_id)
  if (!result.ok) ElMessage.error(result.error.message || '结束模拟来电失败')
  await refreshSimulatedCalls()
}

function formatTime(value?: string) {
  if (!value) return ''
  return new Intl.DateTimeFormat(undefined, { dateStyle: 'short', timeStyle: 'medium' }).format(new Date(value))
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
          <h3 id="telegram-call-title" class="text-lg font-bold text-[var(--ui-text)]">Telegram 通话：来电转接与外拨</h3>
          <p class="text-xs text-[var(--ui-muted)]">
            有来电时用一个 Telegram 账号给你打电话：接听即接通，拒接或挂断即结束来电，通话中在聊天里发数字即可按键。也可以在聊天里发号码，由它替你拨出
          </p>
        </div>
      </div>
      <el-switch v-model="form.enabled" :disabled="loading || saving || !!loadError" active-text="转接来电" />
    </div>

    <div v-if="loading" class="mt-6 text-sm text-[var(--ui-muted)]" role="status">正在加载 Telegram 通话转接设置…</div>
    <div v-else-if="loadError" class="tgcall-load-error mt-6" role="alert">
      <span>{{ loadError }}</span>
      <el-button @click="load">重新加载</el-button>
    </div>
    <div v-else class="mt-6 grid min-w-0 gap-6 xl:grid-cols-[minmax(0,1.25fr)_minmax(300px,0.75fr)]">
      <div class="grid min-w-0 content-start gap-4 sm:grid-cols-2">
        <p class="tgcall-note sm:col-span-2">
          Telegram 不允许机器人打电话，所以这里登录的是一个<strong>普通用户账号</strong>，由它呼叫你。
          它不能是你自己接电话用的那个账号（Telegram 不能自己打给自己），需要另外准备一个。
          应用凭据到 my.telegram.org 的 “API development tools” 申请。
        </p>
        <label class="tgcall-field">
          <span>api_id</span>
          <el-input v-model="apiIdText" size="large" inputmode="numeric" autocomplete="off" placeholder="例如 123456" />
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
            :placeholder="apiHashSet ? '留空保留现有值' : '32 位十六进制字符串'"
          />
          <el-checkbox v-if="apiHashSet" v-model="form.clear_api_hash">清除已保存的 api_hash</el-checkbox>
        </div>
        <label class="tgcall-field sm:col-span-2">
          <span>接听人</span>
          <el-input v-model="form.target" size="large" placeholder="@用户名，或 +8613800138000，或数字用户 ID" />
          <small v-if="account.target.resolved" class="tgcall-ok">已找到：{{ userLabel(account.target.user) }}</small>
          <small v-else-if="account.target.error" class="tgcall-warn">{{ account.target.error }}</small>
          <small v-else>来电时呼叫的 Telegram 用户，也只有他能在聊天里外拨。对方需允许这个账号给他打电话，并在 隐私与安全 → 通话 → 点对点 中允许它。</small>
        </label>
        <label class="tgcall-field sm:col-span-2">
          <span>转接哪些设备的来电</span>
          <el-select v-model="form.devices" multiple clearable size="large" placeholder="全部设备" class="!w-full">
            <el-option v-for="device in devices" :key="device.id" :label="device.name" :value="device.id" />
          </el-select>
          <small>留空表示全部设备。<template v-if="form.simulation_enabled">模拟来电不受此限制。</template></small>
        </label>
        <label class="tgcall-field">
          <span>Telegram 响铃时长（秒）</span>
          <el-input-number v-model="form.ring_seconds" :min="10" :max="90" controls-position="right" class="!w-full" size="large" />
          <small>超过后停止呼叫，来电留给网页或自动接听。</small>
        </label>
        <label class="tgcall-field">
          <span>通话音频 UDP 端口</span>
          <el-input-number v-model="form.media_port" :min="0" :max="65535" controls-position="right" class="!w-full" size="large" />
          <small>0 为随机，或填 1024–65535 的固定端口并在路由器上转发，可提高接通率。</small>
        </label>
        <div class="tgcall-dial sm:col-span-2">
          <div class="flex items-center justify-between gap-3">
            <strong>从 Telegram 外拨</strong>
            <el-switch v-model="form.dial_enabled" :disabled="saving" aria-label="从 Telegram 外拨" />
          </div>
          <p>
            接听人在与该账号的聊天里发送 <code>/call 号码</code>，它会先给接听人打 Telegram 电话：
            接听即拨出并接通，拒接、不接听或没连上则取消，不会拨出。挂断与来电转接相同，任意一方挂断即结束。
          </p>
          <label class="tgcall-field">
            <span>外拨使用的设备</span>
            <el-select v-model="form.dial_device" size="large" class="!w-full" placeholder="选择设备" :disabled="!form.dial_enabled">
              <el-option v-if="form.simulation_enabled" label="模拟设备（不会打出真实电话）" :value="SIMULATED_DEVICE" />
              <el-option v-for="device in devices" :key="device.id" :label="device.name" :value="device.id" />
            </el-select>
            <small v-if="form.simulation_enabled">模拟设备的对方先响铃约 4 秒再接听；号码以 486 结尾时对方拒接，以 408 结尾时无人接听。</small>
          </label>
        </div>
        <label class="tgcall-field sm:col-span-2">
          <span>SOCKS5 代理（可选）</span>
          <el-input v-model="form.proxy" size="large" placeholder="socks5://127.0.0.1:1080" autocomplete="off" />
          <small>只用于连接 Telegram 服务器；通话音频不走代理，由双方直连或经 Telegram 的 TURN 中继。</small>
        </label>
        <div class="tgcall-dial sm:col-span-2">
          <div class="flex items-center justify-between gap-3">
            <strong>模拟通话（测试用）</strong>
            <el-switch v-model="form.simulation_enabled" :disabled="saving" aria-label="模拟通话" />
          </div>
          <p>
            没有基带模块时用来演练：保存后可在右侧发起模拟来电，外拨也可以选择模拟设备。
            模拟来电和真实来电一样会写入通话记录、发送来电通知；在真实设备上模拟时，该设备在模拟结束前不能接打真实电话。
            关闭并保存会结束进行中的模拟通话。
          </p>
        </div>
        <div class="tgcall-actions sm:col-span-2">
          <el-button size="large" type="primary" :loading="saving" :disabled="saving || !hasUnsavedChanges" @click="save">
            <el-icon><Save24Regular /></el-icon>保存设置
          </el-button>
          <p v-if="hasUnsavedChanges" class="text-xs text-[var(--ui-muted)]">有未保存的修改。</p>
        </div>
      </div>

      <aside class="tgcall-side">
        <div class="tgcall-panel" aria-live="polite">
          <div class="flex items-center justify-between gap-3">
            <strong>Telegram 账号</strong>
            <span class="tgcall-badge" :class="`is-${accountLabel.tone}`">{{ accountLabel.text }}</span>
          </div>
          <p v-if="account.error" class="tgcall-warn mt-2 break-words">{{ account.error }}</p>

          <p v-if="account.state === 'unconfigured'" class="tgcall-hint">先填写并保存 api_id 和 api_hash，再登录账号。</p>
          <p v-else-if="account.state === 'connecting'" class="tgcall-hint">正在连接 Telegram 服务器…</p>
          <p v-else-if="account.state === 'error'" class="tgcall-hint">会自动重试。若所在网络无法直连 Telegram，请填写 SOCKS5 代理。</p>

          <form v-else-if="account.state === 'logged_out'" class="tgcall-login" @submit.prevent="requestCode">
            <label for="telegram-call-phone">登录用的手机号（带国家码）</label>
            <el-input id="telegram-call-phone" v-model="loginPhone" size="large" placeholder="+8613800138000" autocomplete="off" />
            <el-button native-type="submit" type="primary" :loading="loginBusy" :disabled="loginBusy || !loginPhone.trim()">获取验证码</el-button>
          </form>

          <form v-else-if="waitingForCode" class="tgcall-login" @submit.prevent="submitCode">
            <p class="tgcall-hint">{{ account.login_phone }}：{{ codeDeliveryHint(account) }}</p>
            <label for="telegram-call-code">验证码</label>
            <el-input
              id="telegram-call-code"
              v-model="loginCode"
              size="large"
              inputmode="numeric"
              autocomplete="one-time-code"
              :maxlength="account.code_length || 12"
            />
            <div class="tgcall-login-actions">
              <el-button native-type="submit" type="primary" :loading="loginBusy" :disabled="loginBusy || !loginCode.trim()">登录</el-button>
              <el-button :disabled="loginBusy" @click="cancelLogin">取消</el-button>
            </div>
          </form>

          <form v-else-if="account.state === 'wait_password'" class="tgcall-login" @submit.prevent="submitPassword">
            <p class="tgcall-hint">
              该账号开启了两步验证。<template v-if="account.password_hint">密码提示：{{ account.password_hint }}</template>
            </p>
            <label for="telegram-call-password">两步验证密码</label>
            <el-input id="telegram-call-password" v-model="loginPassword" size="large" type="password" show-password autocomplete="off" />
            <div class="tgcall-login-actions">
              <el-button native-type="submit" type="primary" :loading="loginBusy" :disabled="loginBusy || !loginPassword">登录</el-button>
              <el-button :disabled="loginBusy" @click="cancelLogin">取消</el-button>
            </div>
          </form>

          <div v-else-if="account.state === 'ready'" class="tgcall-login">
            <p class="tgcall-hint">当前账号：{{ userLabel(account.self) }}</p>
            <el-button :loading="loginBusy" :disabled="loginBusy" @click="logout">退出登录</el-button>
          </div>
        </div>

        <div class="tgcall-panel" aria-live="polite">
          <strong>通话状态</strong>
          <p v-if="status.active" class="mt-2">
            {{ forwardStateLabel(status.active) }}：{{ status.active.peer || '未知号码' }}（{{ deviceName(status.active.device_id) }}）
          </p>
          <p v-else class="tgcall-hint">当前没有经 Telegram 的通话。</p>
          <p v-if="status.last" class="mt-2 text-xs" :class="forwardResultFailed(status.last) ? 'tgcall-warn' : 'text-[var(--ui-muted)]'">
            上一通{{ status.last.direction === 'outbound' ? '外拨' : '来电' }} {{ formatTime(status.last.ended_at) }} · {{ status.last.peer || '未知号码' }}：{{ forwardResultLabel(status.last) }}
            <template v-if="status.last.detail">（{{ status.last.detail }}）</template>
          </p>
        </div>

        <div v-if="simulationSaved" class="tgcall-panel">
          <strong>模拟通话</strong>
          <p class="tgcall-hint">
            不需要基带模块，走与真实通话相同的流程。接通后对方会循环播放三声提示音、把你说的话延迟一秒回放，并把收到的每个按键用按键音回放。
            在模拟设备上外拨的通话也列在这里。
          </p>
          <div class="tgcall-simulate">
            <el-select v-model="simulatedDevice" size="large" aria-label="模拟来电的设备">
              <el-option label="模拟设备" :value="SIMULATED_DEVICE" />
              <el-option v-for="device in devices" :key="device.id" :label="device.name" :value="device.id" />
            </el-select>
            <el-input v-model="simulatedCaller" size="large" placeholder="主叫号码（可选）" aria-label="模拟来电的主叫号码" />
            <el-button type="primary" plain :loading="simulating" :disabled="simulating" @click="startSimulatedCall">发起模拟来电</el-button>
          </div>
          <ul v-if="liveSimulatedCalls.length || recentSimulatedCalls.length" class="tgcall-sim-list">
            <li v-for="call in [...liveSimulatedCalls, ...recentSimulatedCalls]" :key="call.call_id">
              <div class="min-w-0">
                <div class="font-semibold text-[var(--ui-text)]">{{ simulatedCallTitle(call, deviceName(call.device_id)) }}</div>
                <div class="text-xs text-[var(--ui-muted)]">
                  {{ simulatedCallStateLabel(call) }}
                  <template v-if="call.answered_at"> · {{ simulatedCallHeardAudio(call) ? '已收到你的声音' : '尚未收到你的声音' }}</template>
                  <template v-if="call.digits"> · 收到按键 <code>{{ call.digits }}</code></template>
                </div>
              </div>
              <el-button v-if="call.state !== 'ended'" size="small" @click="endSimulatedCall(call)">对方挂断</el-button>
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
