<script setup lang="ts">
import { computed, h, onMounted, ref, watch } from 'vue'
import { storeToRefs } from 'pinia'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useSettingsStore } from '../stores/settings'
import { useAuthStore } from '../stores/auth'
import { useDevicesStore } from '../stores/devices'
import type { PasswordCredentialStatus } from '../types/credentials'
import WorkspaceStage from '../components/WorkspaceStage.vue'
import FieldRow from '../components/FieldRow.vue'
import QQNotificationTab from '../components/settings/QQNotificationTab.vue'
import TelegramNotificationTab from '../components/settings/TelegramNotificationTab.vue'
import WeComBotNotificationTab from '../components/settings/WeComBotNotificationTab.vue'
import WeixinNotificationTab from '../components/settings/WeixinNotificationTab.vue'
import FeishuNotificationTab from '../components/settings/FeishuNotificationTab.vue'
import AutoAnswerSettings from '../components/settings/AutoAnswerSettings.vue'
import McpSettings from '../components/settings/McpSettings.vue'
import WebDAVArchiveSettings from '../components/settings/WebDAVArchiveSettings.vue'
import TelegramCallSettings from '../components/settings/TelegramCallSettings.vue'
import { 
  Key24Regular, 
  Save24Regular,
  Server24Regular,
  Alert24Regular,
  Add20Regular,
  Delete20Regular,
  DocumentText24Regular
} from '@vicons/fluent'
import { formatDeviceDateTime } from '../utils/deviceTime'
import { useTheme } from '../composables/useTheme'
import { t, useLocale } from '../i18n'
import type { AppLocale } from '../utils/locale'

const settingsStore = useSettingsStore()
const devicesStore = useDevicesStore()
const authStore = useAuthStore()
const { isClassic, applyClassic, restoreNavyTheme } = useTheme()
const { locale, setLocale } = useLocale()
const { systemInfo, loadingNotifications, savingNotifications, testingWebhook, testingBark, testingEmail, testingWeCom, changingPassword, passwordForm, telegramForm, feishuForm, qqForm, weixinForm, weComBotForm, webhookSettings, barkSettings, emailForm, pushplusForm, weComSettings } = storeToRefs(settingsStore)
const activeNotifyTab = ref('telegram')
const notifyChannelLabels = computed<Record<string, string>>(() => ({
  telegram: 'Telegram Bot', feishu: t('settingsPage.view.feishu'), weixin: t('settingsPage.view.weixin'), 'wecom-bot': t('settingsPage.view.wecomBot'), qq: 'QQ Bot',
  bark: 'Bark', email: t('settingsPage.view.email'), pushplus: 'Pushplus', webhook: t('settingsPage.view.webhook'), wecom: t('settingsPage.view.wecomWebhook'),
}))

// Keep literal webhook tokens and environment variable names in <code> without rendering HTML from translations.
function textWithCode(key: string, values: Record<string, string>) {
  return t(key).split(/(\{\w+\})/g).map(text => {
    const name = text.slice(1, -1)
    const code = /^\{\w+\}$/.test(text) && Object.hasOwn(values, name)
    return { text: code ? values[name] : text, code }
  })
}

const webhookTokenNames = ['text', 'event', 'timestamp', 'device_id', 'device_name', 'device_label', 'local_number', 'title', 'message', 'content', 'number', 'time']
const webhookTokens = Object.fromEntries(webhookTokenNames.map(name => [name, `{{${name}}}`]))

// The WeCom Bot tab id differs from its config key.
const notifyFilterKey = computed(() => (activeNotifyTab.value === 'wecom-bot' ? 'wecom_bot' : activeNotifyTab.value))
const notifyDeviceFilter = computed<string[]>({
  get: () => settingsStore.deviceFilters[notifyFilterKey.value] || [],
  set: (devices) => {
    settingsStore.deviceFilters = { ...settingsStore.deviceFilters, [notifyFilterKey.value]: devices }
  },
})
const openWRTDynamicInterfaces = ref(false)
const loadingSystemSettings = ref(false)
const savingSystemSettings = ref(false)
const passwordStatus = ref<PasswordCredentialStatus | null>(null)
const loadingPasswordStatus = ref(false)
const passwordManagedByEnvironment = computed(() => passwordStatus.value?.management === 'environment')

const enabledNotificationCount = computed(() => [
  telegramForm.value.enabled,
  feishuForm.value.enabled,
  qqForm.value.enabled,
  weixinForm.value.enabled,
  weComBotForm.value.enabled,
  webhookSettings.value.enabled,
  barkSettings.value.enabled,
  emailForm.value.enabled,
  pushplusForm.value.enabled,
  weComSettings.value.enabled
].filter(Boolean).length)



const hasValidWebhookURLs = computed(() => {
  if (!Array.isArray(webhookSettings.value.urls)) {
    return false
  }
  return webhookSettings.value.urls.some((u) => String(u || '').trim().length > 0)
})

const hasValidBarkURLs = computed(() => {
  if (!Array.isArray(barkSettings.value.urls)) {
    return false
  }
  return barkSettings.value.urls.some((u) => String(u || '').trim().length > 0)
})

const hasValidEmailConfig = computed(() => {
  return !!(
    emailForm.value.smtp_host &&
    emailForm.value.smtp_port &&
    emailForm.value.username &&
    emailForm.value.password &&
    emailForm.value.from_address &&
    emailForm.value.to_addresses
  )
})

const MAX_WECOM_URLS = 8
const hasValidWeComConfig = computed(() => {
  return Array.isArray(weComSettings.value.urls) &&
    weComSettings.value.urls.some(url => String(url || '').trim()) &&
    !!String(weComSettings.value.payload_template || '').trim()
})


async function changePassword() {
  if (passwordManagedByEnvironment.value) {
    ElMessage.warning(t('settingsPage.view.managedPasswordWarning', { variable: passwordStatus.value?.environment_variable || 'PROXY_WEB_PASSWORD' }))
    return
  }
  if (passwordForm.value.new_password !== passwordForm.value.confirm_password) {
    ElMessage.error(t('settingsPage.view.passwordMismatch'))
    return
  }
  
  const result = await settingsStore.changePasswordFromForm()
  if (!result.ok) {
    ElMessage.error(result.error.message || t('settingsPage.view.passwordUpdateFailed'))
    return
  }
  authStore.applyToken(result.data.token)
  passwordStatus.value = result.data.credential
  ElMessage.success(t('login.passwordUpdated'))
  settingsStore.resetPasswordForm()
}

async function loadPasswordStatus() {
  loadingPasswordStatus.value = true
  const result = await systemService.getPasswordStatus()
  loadingPasswordStatus.value = false
  if (!result.ok) {
    passwordStatus.value = null
    ElMessage.error(result.error.message || t('settingsPage.view.passwordStatusFailed'))
    return
  }
  passwordStatus.value = result.data
}

async function loadSystemInfo() {
  const result = await settingsStore.fetchSystemInfo()
  if (!result.ok) {
    console.error('系统信息读取失败', result.error)
  }
}

async function loadSystemSettings() {
  loadingSystemSettings.value = true
  const result = await systemService.getSystemSettings()
  loadingSystemSettings.value = false
  if (!result.ok) {
    ElMessage.error(result.error.message || t('settingsPage.view.systemLoadFailed'))
    return
  }
  openWRTDynamicInterfaces.value = !!result.data.openwrt_dynamic_interfaces
}

async function updateOpenWRTDynamicInterfaces(value: string | number | boolean) {
  const enabled = value === true
  const previous = !enabled
  if (enabled) {
    try {
      await ElMessageBox.confirm(
        t('settingsPage.view.openWrtConfirm'),
        t('settingsPage.view.openWrtEnableTitle'),
        { confirmButtonText: t('settingsPage.view.enable'), cancelButtonText: t('common.cancel'), type: 'warning' }
      )
    } catch {
      openWRTDynamicInterfaces.value = previous
      return
    }
  }
  savingSystemSettings.value = true
  const result = await systemService.saveSystemSettings({ openwrt_dynamic_interfaces: enabled })
  savingSystemSettings.value = false
  if (!result.ok) {
    openWRTDynamicInterfaces.value = previous
    ElMessage.error(result.error.message || t('settingsPage.view.openWrtUpdateFailed'))
    return
  }
  ElMessage.success(enabled ? t('settingsPage.view.openWrtEnabled') : t('settingsPage.view.openWrtDisabled'))
}

function applyClassicTheme(value: string | number | boolean) {
  if (value === true) {
    applyClassic()
    ElMessage.success(t('settingsPage.view.classicApplied'))
    return
  }
  restoreNavyTheme('navy-night')
  ElMessage.success(t('settingsPage.view.navyRestored'))
}


async function loadNotifications() {
  try {
    const result = await settingsStore.fetchNotifications()
    if (!result.ok) throw new Error(result.error.message || t('settingsPage.view.notificationsLoadFailed'))
    syncWebhookHeaderRowsFromSettings()
  } catch {
    ElMessage.error(t('settingsPage.view.notificationsLoadFailed'))
  }
}

function openAPIDocs() {
  const docsURL = String(systemInfo.value.docs?.swagger_ui || '').trim()
  if (!docsURL) {
    ElMessage.warning(t('settingsPage.view.apiDocsUnavailable'))
    return
  }
  window.open(docsURL, '_blank', 'noopener,noreferrer')
}

async function saveNotifications() {
  try {
    const result = await settingsStore.saveNotificationsFromForms()
    if (!result.ok) throw new Error(result.error.message || t('settingsPage.view.notificationsSaveFailed'))
    const applied = result.data.applied
    const warning = result.data.warning
    if (applied === false && warning) {
      ElMessage.warning(warning)
    } else {
      ElMessage.success(t('settingsPage.view.notificationsSaved'))
    }
  } catch (e: unknown) {
    ElMessage.error(e instanceof Error ? e.message : t('settingsPage.view.notificationsSaveFailed'))
  }
}

async function testWebhookNotification() {
  try {
    const result = await settingsStore.testWebhookFromForm()
    if (!result.ok) {
      throw new Error(result.error.message || t('settingsPage.view.webhookTestFailed'))
    }
    const data = result.data
    if (data.ok) {
      ElMessage.success(data.message || t('settingsPage.view.testNotificationSent'))
      return
    }
    if (Array.isArray(data.failed_urls) && data.failed_urls.length > 0) {
      ElMessage.error(t('settingsPage.view.failedUrls', { message: data.message, urls: data.failed_urls.join(', ') }))
      return
    }
    ElMessage.error(data.message || t('settingsPage.view.webhookTestFailed'))
  } catch (e: unknown) {
    ElMessage.error(e instanceof Error ? e.message : t('settingsPage.view.webhookTestFailed'))
  }
}

function addWebhookUrl() {
  if (!webhookSettings.value.urls) {
     webhookSettings.value.urls = []
  }
  webhookSettings.value.urls.push('')
}

function removeWebhookUrl(index: number) {
  webhookSettings.value.urls.splice(index, 1)
}

// 自定义请求头以「行」形式编辑（rows 为唯一编辑源），保存时单向回写为 map。
// 受保护的系统头由后端强制覆盖。
const PROTECTED_WEBHOOK_HEADERS = new Set(['content-type', 'x-hideck-signature'])
// 常用请求头预设，下拉可选；filterable + allow-create 也允许自行输入其它名称
const COMMON_WEBHOOK_HEADERS = [
  'Authorization',
  'X-Api-Key',
  'X-Auth-Token',
  'X-Webhook-Token',
  'X-Signature',
  'X-Request-Id',
  'Accept',
  'User-Agent'
]
// 每行带稳定 id，避免用数组下标作 v-for key 时，删除中间行后 el-select 复用实例残留选项
let webhookHeaderUid = 0
const webhookHeaderRows = ref<{ id: number; key: string; value: string }[]>([])

// 加载完成后调用，把已保存的 headers map 转换为可编辑的行
function syncWebhookHeaderRowsFromSettings() {
  const headers = webhookSettings.value.headers || {}
  webhookHeaderRows.value = Object.entries(headers).map(([key, value]) => ({
    id: webhookHeaderUid++,
    key,
    value: String(value ?? '')
  }))
}

// 行变化时单向回写为 map（丢弃空 key 与受保护头）。无反向 watch，故不会回环。
watch(
  webhookHeaderRows,
  (rows) => {
    const map: Record<string, string> = {}
    for (const row of rows) {
      const key = String(row.key || '').trim()
      if (!key || PROTECTED_WEBHOOK_HEADERS.has(key.toLowerCase())) continue
      map[key] = String(row.value ?? '')
    }
    webhookSettings.value.headers = map
  },
  { deep: true }
)

function addWebhookHeader() {
  webhookHeaderRows.value.push({ id: webhookHeaderUid++, key: '', value: '' })
}

function removeWebhookHeader(index: number) {
  webhookHeaderRows.value.splice(index, 1)
}

async function testBarkNotification() {
  try {
    const result = await settingsStore.testBarkFromForm()
    if (!result.ok) {
      throw new Error(result.error.message || t('settingsPage.view.barkTestFailed'))
    }
    const data = result.data
    if (data.ok) {
      ElMessage.success(data.message || t('settingsPage.view.testNotificationSent'))
      return
    }
    if (Array.isArray(data.failed_urls) && data.failed_urls.length > 0) {
      ElMessage.error(t('settingsPage.view.failedUrls', { message: data.message, urls: data.failed_urls.join(', ') }))
      return
    }
    ElMessage.error(data.message || t('settingsPage.view.barkTestFailed'))
  } catch (e: unknown) {
    ElMessage.error(e instanceof Error ? e.message : t('settingsPage.view.barkTestFailed'))
  }
}

async function testEmailNotification() {
  try {
    const result = await settingsStore.testEmailFromForm()
    if (!result.ok) {
      throw new Error(result.error.message || t('settingsPage.view.emailTestFailed'))
    }
    const data = result.data
    if (data.ok) {
      ElMessage.success(data.message || t('settingsPage.view.testEmailSent'))
      return
    }
    ElMessage.error(data.message || t('settingsPage.view.emailTestFailed'))
  } catch (e: unknown) {
    ElMessage.error(e instanceof Error ? e.message : t('settingsPage.view.emailTestFailed'))
  }
}

async function testWeComNotification() {
  try {
    const result = await settingsStore.testWeComFromForm()
    if (!result.ok) {
      throw new Error(result.error.message || t('settingsPage.view.wecomTestFailed'))
    }
    const data = result.data
    if (data.ok) {
      ElMessage.success(data.message || t('settingsPage.view.wecomTestSent'))
      return
    }
    const failure = data.failed_count ? t('settingsPage.view.failedTargets', { count: data.failed_count }) : ''
    ElMessage.error(`${data.message || t('settingsPage.view.wecomTestFailed')}${failure}`)
  } catch (e: unknown) {
    ElMessage.error(e instanceof Error ? e.message : t('settingsPage.view.wecomTestFailed'))
  }
}

function addWeComUrl() {
  if (weComSettings.value.urls.length >= MAX_WECOM_URLS) return
  weComSettings.value.urls.push('')
}

function removeWeComUrl(index: number) {
  weComSettings.value.urls.splice(index, 1)
}

function addBarkUrl() {
  if (!barkSettings.value.urls) {
     barkSettings.value.urls = []
  }
  barkSettings.value.urls.push('')
}

function removeBarkUrl(index: number) {
  barkSettings.value.urls.splice(index, 1)
}



watch(() => emailForm.value.smtp_port, (newPort) => {
  if (Number(newPort) === 465) {
    emailForm.value.use_ssl = true
  }
})



import { systemService, type UpdateInfo } from '../services/system'

const checkingUpdate = ref(false)
const updateInfo = ref<UpdateInfo | null>(null)

async function doCheckUpdate() {
  checkingUpdate.value = true
  try {
    const res = await systemService.checkUpdate()
    if (!res.ok) throw new Error(res.error.message || t('settingsPage.view.updateCheckFailed'))
    updateInfo.value = res.data
    if (!res.data.has_update) {
      ElMessage.info(res.data.release_note || t('settingsPage.view.upToDate'))
    }
  } catch (e: any) {
    ElMessage.error(e.message || t('settingsPage.view.updateCheckFailed'))
  } finally {
    checkingUpdate.value = false
  }
}

function showUpdateInstructions() {
  const info = updateInfo.value
  if (!info) return

  const instructions = info.is_docker
    ? 'docker compose pull\ndocker compose up -d'
    : t('settingsPage.view.redeployInstructions')
  const content = h('div', { class: 'space-y-3 text-sm leading-6' }, [
    h('p', t('settingsPage.view.versions', { current: info.current_version, latest: info.latest_version })),
    h('p', info.release_note),
    h('pre', {
      class: 'overflow-x-auto rounded-[var(--ui-radius-lg)] border border-[var(--el-border-color)] bg-[var(--el-fill-color-light)] p-3 text-xs whitespace-pre-wrap'
    }, instructions)
  ])
  ElMessageBox.alert(content, info.is_docker ? t('settingsPage.view.dockerUpdateTitle') : t('settingsPage.view.updateTitle'), {
    confirmButtonText: t('settingsPage.view.acknowledge'),
    type: 'warning'
  })
}

onMounted(() => {
  loadNotifications()
  if (devicesStore.list.length === 0) void devicesStore.fetchList()
  loadSystemInfo()
  loadSystemSettings()
  loadPasswordStatus()
})

</script>

<template>
  <div class="app-page settings-page max-w-[1440px] mx-auto">
    <section class="settings-workspace-shell ui-card ui-workspace-glow">
    <WorkspaceStage
      class="settings-workspace-stage"
      compact
      :kicker="t('settingsPage.view.kicker')"
      title="HiDeck Gateway"
      :subtitle="t('settingsPage.view.subtitle')"
      :status="t('settingsPage.view.statusLoaded')"
      tone="success"
    >
      <div class="workspace-stage-pills">
        <span class="workspace-stage-pill">{{ t('settingsPage.view.notificationChannels') }} <strong>{{ enabledNotificationCount }} / 10</strong></span>
        <span class="workspace-stage-pill">{{ t('settingsPage.view.interfaceMapping') }} <strong>{{ openWRTDynamicInterfaces ? 'OPENWRT' : t('settingsPage.view.stateOff') }}</strong></span>
        <span class="workspace-stage-pill">{{ t('settingsPage.view.config') }} <strong>{{ systemInfo.config ? t('settingsPage.view.stateLoaded') : t('settingsPage.view.stateWaiting') }}</strong></span>
      </div>

      <template #aside>
        <dl class="workspace-stage-stats">
          <div><dt>{{ t('settingsPage.view.systemVersion') }}</dt><dd>{{ systemInfo.version || '--' }}</dd></div>
          <div><dt>{{ t('settingsPage.view.buildTime') }}</dt><dd>{{ formatDeviceDateTime(systemInfo.build_time, { fallback: '--' }) }}</dd></div>
          <div><dt>{{ t('settingsPage.view.notificationServices') }}</dt><dd>{{ t('settingsPage.view.enabledCount', { count: enabledNotificationCount }) }}</dd></div>
        </dl>
      </template>
    </WorkspaceStage>

    <div class="settings-workspace">
      <!-- Security Card -->
      <section id="password-settings" class="settings-security-card p-5 sm:p-6 relative overflow-hidden group">
         
         <div class="flex items-center gap-3 mb-6 relative z-10">
            <div class="section-icon section-icon-primary">
               <el-icon size="24"><Key24Regular /></el-icon>
            </div>
            <div>
               <h3 class="text-lg font-bold text-[var(--ui-text)]">{{ t('settingsPage.view.security') }}</h3>
               <p class="text-xs text-[var(--ui-muted)]">{{ t('settingsPage.view.securityHint') }}</p>
            </div>
         </div>

         <div class="space-y-4 relative z-10">
             <div v-if="loadingPasswordStatus" class="rounded-[var(--ui-radius-lg)] border border-[var(--ui-border)] bg-[var(--ui-surface-muted)] px-4 py-3 text-sm text-[var(--ui-muted)]">
               {{ t('settingsPage.view.credentialsLoading') }}
             </div>
             <div v-else-if="!passwordStatus" class="rounded-[var(--ui-radius-lg)] border border-red-300/60 bg-red-50/80 dark:border-red-500/30 dark:bg-red-500/10 px-4 py-3 text-sm text-red-700 dark:text-red-300">
               {{ t('settingsPage.view.credentialsUnavailable') }}
             </div>
             <div v-else-if="passwordManagedByEnvironment" class="rounded-[var(--ui-radius-lg)] border border-amber-300/60 bg-amber-50/80 dark:border-amber-500/30 dark:bg-amber-500/10 px-4 py-3 text-sm leading-6 text-amber-800 dark:text-amber-200">
               <template v-for="(part, index) in textWithCode('settingsPage.view.managedPassword', { variable: passwordStatus.environment_variable || 'PROXY_WEB_PASSWORD' })" :key="index"><code v-if="part.code">{{ part.text }}</code><template v-else>{{ part.text }}</template></template>
             </div>
             <div v-else-if="passwordStatus.change_required" class="rounded-[var(--ui-radius-lg)] border border-amber-300/60 bg-amber-50/80 dark:border-amber-500/30 dark:bg-amber-500/10 px-4 py-3 text-sm leading-6 text-amber-800 dark:text-amber-200">
               {{ t('settingsPage.view.weakPassword') }}
             </div>
             <div class="space-y-1">
                <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.currentPassword') }}</label>
                <el-input v-model="passwordForm.old_password" :disabled="!passwordStatus || passwordManagedByEnvironment" type="password" show-password placeholder="••••••••" size="large" />
             </div>
             <div class="space-y-1">
                <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.newPassword') }}</label>
                <el-input v-model="passwordForm.new_password" :disabled="!passwordStatus || passwordManagedByEnvironment" type="password" show-password :placeholder="t('settingsPage.view.newPasswordPlaceholder')" size="large" />
             </div>
             <div class="space-y-1">
                <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.confirmPassword') }}</label>
                <el-input v-model="passwordForm.confirm_password" :disabled="!passwordStatus || passwordManagedByEnvironment" type="password" show-password :placeholder="t('settingsPage.view.confirmPasswordPlaceholder')" size="large" />
             </div>
             
             <div class="pt-4">
                 <el-button type="primary" :loading="changingPassword" :disabled="!passwordStatus || passwordManagedByEnvironment" @click="changePassword" size="large" class="w-full !border-0">
                   <el-icon><Save24Regular /></el-icon>
                   {{ t('settingsPage.view.updateCredentials') }}
                 </el-button>
             </div>
         </div>
      </section>

      <!-- System Info Card -->
      <section class="settings-system-card p-5 sm:p-6 relative overflow-hidden group">

         <div class="flex items-center gap-3 mb-6 relative z-10">
            <div class="section-icon section-icon-success">
               <el-icon size="24"><Server24Regular /></el-icon>
            </div>
            <div>
               <h3 class="text-lg font-bold text-[var(--ui-text)]">{{ t('settingsPage.view.systemInfo') }}</h3>
               <p class="text-xs text-[var(--ui-muted)]">{{ t('settingsPage.view.runtime') }}</p>
            </div>
         </div>

         <div class="space-y-4 text-sm relative z-10">
            <div class="p-3 bg-[var(--ui-surface-muted)] rounded-[var(--ui-radius-lg)]">
              <FieldRow :label="t('settingsPage.view.version')" :value="systemInfo.version" monospace>
                <div class="flex items-center justify-end gap-3">
                  <el-button size="small" type="primary" class="!border-0" :loading="checkingUpdate" @click.stop="doCheckUpdate">
                    {{ t('settingsPage.view.checkUpdate') }}
                  </el-button>
                  <span>{{ systemInfo.version || 'Unknown' }}</span>
                </div>
              </FieldRow>
            </div>
            
            <div v-if="updateInfo?.has_update" class="p-4 bg-amber-50 dark:bg-amber-500/10 rounded-[var(--ui-radius-lg)] border border-amber-200 dark:border-amber-500/20">
               <div class="flex items-center gap-2 text-amber-800 dark:text-amber-200 mb-2 font-bold text-[13px]">
                 <el-icon><Alert24Regular /></el-icon>{{ t('settingsPage.view.newVersion', { version: updateInfo.latest_version }) }}
               </div>
               <div class="text-xs text-amber-700 dark:text-amber-300/80 mb-4 whitespace-pre-wrap max-h-32 overflow-y-auto pr-2 custom-scrollbar">
                 {{ updateInfo.release_note || t('settingsPage.view.noReleaseNotes') }}
               </div>
               <el-button type="warning" @click="showUpdateInstructions" class="w-full !border-0">
                 {{ updateInfo.is_docker ? t('settingsPage.view.showDockerUpdate') : t('settingsPage.view.showUpdate') }}
               </el-button>
            </div>
            <div class="p-3 bg-[var(--ui-surface-muted)] rounded-[var(--ui-radius-lg)]">
              <FieldRow
                :label="t('settingsPage.view.buildTime')"
                :value="formatDeviceDateTime(systemInfo.build_time, { fallback: systemInfo.build_time })"
                monospace
              />
            </div>
            <div class="p-3 bg-[var(--ui-surface-muted)] rounded-[var(--ui-radius-lg)]">
              <FieldRow :label="t('settingsPage.view.configPath')" :value="systemInfo.config" monospace copyable />
            </div>
            <div class="p-3 bg-[var(--ui-surface-muted)] rounded-[var(--ui-radius-lg)]">
              <FieldRow :label="t('settings.home')" value="https://github.com/yibaiba/hideck" monospace copyable />
            </div>
            <div class="ui-panel-muted px-4 py-4">
              <div class="flex flex-col sm:flex-row sm:items-center sm:justify-between gap-4">
                <div class="min-w-0">
                  <div class="flex items-center gap-3">
                    <div class="w-9 h-9 rounded-[var(--ui-radius-md)] bg-blue-50 dark:bg-blue-500/10 flex items-center justify-center text-blue-600 dark:text-blue-400">
                      <el-icon size="18"><DocumentText24Regular /></el-icon>
                    </div>
                    <div>
                      <div class="text-sm font-bold text-[var(--ui-text)]">{{ t('settings.apiDocs') }}</div>
                      <div class="text-xs text-[var(--ui-muted)]">{{ t('settings.apiDocsHint') }}</div>
                    </div>
                  </div>

                </div>
                <el-button
                  type="primary"
                  class="self-start sm:self-center shrink-0 !border-0"
                  :disabled="!systemInfo.docs?.swagger_ui"
                  @click="openAPIDocs"
                >
                  <el-icon><DocumentText24Regular /></el-icon>
                  {{ t('settings.openApiDocs') }}
                </el-button>
              </div>
            </div>
            <div class="border-t border-[var(--ui-border)] pt-4 flex items-center justify-between gap-4">
              <div class="min-w-0">
                <div class="text-sm font-bold text-[var(--ui-text)]">{{ t('settings.classic') }}</div>
                <div class="text-xs text-[var(--ui-muted)]">{{ t('settings.classicHint') }}</div>
              </div>
              <el-switch
                :model-value="isClassic"
                @change="applyClassicTheme"
              />
            </div>
            <div class="border-t border-[var(--ui-border)] pt-4 flex items-center justify-between gap-4">
              <div class="min-w-0">
                <div class="text-sm font-bold text-[var(--ui-text)]">{{ t('locale.label') }}</div>
                <div class="text-xs text-[var(--ui-muted)]">{{ t('locale.hint') }}</div>
              </div>
              <el-segmented
                :model-value="locale"
                :options="[
                  { label: t('locale.zh'), value: 'zh-CN' },
                  { label: t('locale.en'), value: 'en' }
                ]"
                @change="(value: string | number | boolean) => setLocale(String(value) as AppLocale)"
              />
            </div>
            <div class="border-t border-[var(--ui-border)] pt-4 flex items-center justify-between gap-4">
              <div class="min-w-0">
                <div class="text-sm font-bold text-[var(--ui-text)]">{{ t('settingsPage.view.openWrtMapping') }}</div>
                <div class="text-xs text-[var(--ui-muted)]">netifd</div>
              </div>
              <el-switch
                v-model="openWRTDynamicInterfaces"
                :loading="loadingSystemSettings || savingSystemSettings"
                :disabled="loadingSystemSettings || savingSystemSettings"
                @change="updateOpenWRTDynamicInterfaces"
              />
            </div>
            <div class="border-t border-[var(--ui-border)] pt-4">
              <AutoAnswerSettings />
            </div>
         </div>
      </section>

      <McpSettings />

      <WebDAVArchiveSettings />

      <TelegramCallSettings />

      <section class="notify-card p-4 sm:p-6 lg:p-8">
         <div class="flex flex-col sm:flex-row sm:items-center sm:justify-between gap-4 mb-6">
            <div class="flex items-center gap-3">
               <div class="w-12 h-12 rounded-[var(--ui-radius-md)] bg-[var(--ui-selected)] flex items-center justify-center text-[var(--ui-accent)]">
                  <el-icon size="24"><Alert24Regular /></el-icon>
               </div>
               <div>
                  <h3 class="text-lg font-bold text-[var(--ui-text)]">{{ t('settingsPage.view.notifications') }}</h3>
                  <p class="text-xs text-[var(--ui-muted)]">{{ t('settingsPage.view.notificationsHint') }}</p>
               </div>
            </div>
            <el-button type="primary" :loading="savingNotifications" :disabled="loadingNotifications" @click="saveNotifications" class="!border-0">
              <el-icon><Save24Regular /></el-icon>
              {{ t('settingsPage.view.saveNotifications') }}
            </el-button>
         </div>

         <div v-if="loadingNotifications" class="p-6 text-sm text-[var(--ui-muted)]">{{ t('settingsPage.view.notificationsLoading') }}</div>

         <div v-else class="w-full overflow-hidden">
            <el-tabs v-model="activeNotifyTab" class="settings-notify-tabs">
              <!-- Telegram -->
              <el-tab-pane label="Telegram Bot" name="telegram" class="pt-2">
                <TelegramNotificationTab />
              </el-tab-pane>

              <el-tab-pane :label="t('settingsPage.view.feishu')" name="feishu" class="pt-2">
                <FeishuNotificationTab />
              </el-tab-pane>

              <el-tab-pane :label="t('settingsPage.view.weixin')" name="weixin" class="pt-2">
                <template #label>
                  <span class="inline-flex items-center gap-2" :aria-label="t('settingsPage.view.weixinAria')">
                    <span>{{ t('settingsPage.view.weixin') }}</span>
                    <span class="rounded-[var(--ui-radius-sm)] border border-amber-500/40 bg-amber-500/10 px-1.5 py-0.5 text-xs font-semibold leading-none text-amber-700 dark:text-amber-300">
                      {{ t('settingsPage.view.conversationBased') }}
                    </span>
                  </span>
                </template>
                <WeixinNotificationTab />
              </el-tab-pane>

              <el-tab-pane :label="t('settingsPage.view.wecomBot')" name="wecom-bot" class="pt-2">
                <WeComBotNotificationTab />
              </el-tab-pane>

              <el-tab-pane label="QQ Bot" name="qq" class="pt-2">
                <QQNotificationTab />
              </el-tab-pane>

                            <!-- Bark -->
              <el-tab-pane label="Bark" name="bark" class="pt-2">
                <div class="flex items-center justify-between mb-4">
                  <div class="flex items-center gap-2">
                    <div class="font-bold text-[var(--ui-text)]">{{ t('settingsPage.view.enableBark') }}</div>
                  </div>
                  <div class="flex items-center gap-2">
                    <el-button
                      size="small"
                      type="primary"
                      plain
                      :loading="testingBark"
                      :disabled="!barkSettings.enabled || !hasValidBarkURLs"
                      @click="testBarkNotification"
                    >
                      {{ t('settingsPage.view.testNotification') }}
                    </el-button>
                    <el-switch v-model="barkSettings.enabled" />
                  </div>
                </div>

                <div class="space-y-4">
                  <div class="space-y-2">
                    <div class="flex items-center justify-between">
                      <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.targetUrls') }}</label>
                      <el-button size="small" type="primary" plain @click="addBarkUrl" :disabled="!barkSettings.enabled">
                         <el-icon><Add20Regular /></el-icon>
                         <span class="ml-1">{{ t('settingsPage.view.addUrl') }}</span>
                      </el-button>
                    </div>
                    
                    <div v-if="barkSettings.urls && barkSettings.urls.length === 0" class="text-xs text-[var(--ui-muted)] py-2 border border-dashed border-[var(--ui-border)] rounded-[var(--ui-radius-lg)] text-center bg-[var(--ui-surface-muted)]">
                      {{ t('settingsPage.view.noBarkUrls') }}
                    </div>

                    <div v-for="(url, index) in barkSettings.urls" :key="index" class="flex items-center gap-2">
                       <el-input v-model="barkSettings.urls[index]" :disabled="!barkSettings.enabled" placeholder="https://api.day.app/YOUR_KEY/" class="flex-1" />
                       <el-button type="danger" plain @click="removeBarkUrl(index)" :disabled="!barkSettings.enabled">
                          <el-icon><Delete20Regular /></el-icon>
                       </el-button>
                    </div>
                  </div>

                  <div class="space-y-1">
                    <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.barkGroup') }}</label>
                    <el-input v-model="barkSettings.group" :disabled="!barkSettings.enabled" :placeholder="t('settingsPage.view.barkGroupPlaceholder')" />
                    <div class="text-[10px] text-[var(--ui-muted)] mt-1">{{ t('settingsPage.view.barkGroupHint') }}</div>
                  </div>

                  <div class="space-y-1">
                    <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.barkLevel') }}</label>
                    <el-select v-model="barkSettings.level" :disabled="!barkSettings.enabled" :placeholder="t('settingsPage.view.chooseBarkLevel')" class="w-full">
                      <el-option :label="t('settingsPage.view.barkTimeSensitive')" value="timeSensitive" />
                      <el-option :label="t('settingsPage.view.barkActive')" value="active" />
                      <el-option :label="t('settingsPage.view.barkPassive')" value="passive" />
                    </el-select>
                    <div class="text-[10px] text-[var(--ui-muted)] mt-1">{{ t('settingsPage.view.barkLevelHint') }}</div>
                  </div>

                  <div class="space-y-1">
                    <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.barkIcon') }}</label>
                    <el-input v-model="barkSettings.icon" :disabled="!barkSettings.enabled" :placeholder="t('settingsPage.view.barkIconPlaceholder')" />
                  </div>
                </div>
              </el-tab-pane>

              <!-- Email -->
              <el-tab-pane :label="t('settingsPage.view.email')" name="email" class="pt-2">
                <div class="flex items-center justify-between mb-4">
                  <div class="flex items-center gap-2">
                    <div class="font-bold text-[var(--ui-text)]">{{ t('settingsPage.view.enableEmail') }}</div>
                  </div>
                  <div class="flex items-center gap-2">
                    <el-button
                      size="small"
                      type="primary"
                      plain
                      :loading="testingEmail"
                      :disabled="!emailForm.enabled || !hasValidEmailConfig"
                      @click="testEmailNotification"
                    >
                      {{ t('settingsPage.view.testNotification') }}
                    </el-button>
                    <el-switch v-model="emailForm.enabled" />
                  </div>
                </div>

                <div class="space-y-4">
                  <div class="grid grid-cols-1 sm:grid-cols-10 gap-4">
                    <div class="space-y-1 sm:col-span-5">
                      <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.smtpHost') }}</label>
                      <el-input v-model="emailForm.smtp_host" :disabled="!emailForm.enabled" placeholder="smtp.example.com" />
                    </div>
                    <div class="space-y-1 sm:col-span-3">
                      <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.smtpPort') }}</label>
                      <el-input v-model="emailForm.smtp_port" :disabled="!emailForm.enabled" type="number" inputmode="numeric" placeholder="465 / 587" />
                    </div>
                    <div class="space-y-1 sm:col-span-2">
                      <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider block">{{ t('settingsPage.view.smtpTls') }} </label>
                      <div class="h-10 flex items-center">
                        <el-switch v-model="emailForm.use_ssl" :disabled="!emailForm.enabled" />
                      </div>
                    </div>
                  </div>
                  <div class="grid grid-cols-1 sm:grid-cols-2 gap-4">
                    <div class="space-y-1">
                      <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.emailUsername') }}</label>
                      <el-input v-model="emailForm.username" :disabled="!emailForm.enabled" :placeholder="t('settingsPage.view.emailUsernamePlaceholder')" />
                    </div>
                    <div class="space-y-1">
                      <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.emailPassword') }}</label>
                      <el-input v-model="emailForm.password" :disabled="!emailForm.enabled" type="password" show-password :placeholder="t('settingsPage.view.emailPasswordPlaceholder')" />
                    </div>
                  </div>
                  <div class="space-y-1">
                    <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.emailFrom') }}</label>
                    <el-input v-model="emailForm.from_address" :disabled="!emailForm.enabled" :placeholder="t('settingsPage.view.emailFromPlaceholder')" />
                  </div>
                  <div class="space-y-1">
                    <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.emailTo') }}</label>
                    <el-input v-model="emailForm.to_addresses" :disabled="!emailForm.enabled" :placeholder="t('settingsPage.view.emailToPlaceholder')" />
                  </div>
                </div>
              </el-tab-pane>

              <!-- Pushplus -->
              <el-tab-pane label="Pushplus" name="pushplus" class="pt-2">
                <div class="flex items-center justify-between mb-4">
                  <div class="flex items-center gap-2">
                    <div class="font-bold text-[var(--ui-text)]">{{ t('settingsPage.view.enablePushplus') }}</div>
                  </div>
                  <el-switch v-model="pushplusForm.enabled" />
                </div>

                <div class="space-y-4">
                  <div class="space-y-1">
                    <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">Token</label>
                    <el-input v-model="pushplusForm.token" :disabled="!pushplusForm.enabled" :placeholder="t('settingsPage.view.pushplusToken')" />
                  </div>
                  <div class="space-y-1">
                    <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.pushplusTopic') }}</label>
                    <el-input v-model="pushplusForm.topic" :disabled="!pushplusForm.enabled" :placeholder="t('settingsPage.view.pushplusTopicPlaceholder')" />
                  </div>
                  <div class="space-y-1">
                    <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.pushplusChannel') }}</label>
                    <el-select v-model="pushplusForm.channel" :disabled="!pushplusForm.enabled" :placeholder="t('settingsPage.view.pushplusChannelPlaceholder')" class="w-full">
                      <el-option :label="t('settingsPage.view.pushplusWechat')" value="wechat" />
                      <el-option :label="t('settingsPage.view.webhookOption')" value="webhook" />
                      <el-option :label="t('settingsPage.view.pushplusWecom')" value="cp" />
                      <el-option :label="t('settingsPage.view.pushplusMail')" value="mail" />
                    </el-select>
                  </div>
                </div>
              </el-tab-pane>

              <!-- Webhook -->
              <el-tab-pane :label="t('settingsPage.view.webhook')" name="webhook" class="pt-2">
                <div class="flex items-center justify-between mb-4">
                  <div class="flex items-center gap-2">
                    <div class="font-bold text-[var(--ui-text)]">{{ t('settingsPage.view.enableWebhook') }}</div>
                  </div>
                  <div class="flex items-center gap-2">
                    <el-button
                      size="small"
                      type="primary"
                      plain
                      :loading="testingWebhook"
                      :disabled="!webhookSettings.enabled || !hasValidWebhookURLs"
                      @click="testWebhookNotification"
                    >
                      {{ t('settingsPage.view.testNotification') }}
                    </el-button>
                    <el-switch v-model="webhookSettings.enabled" />
                  </div>
                </div>

                <div class="space-y-4">
                  <div class="space-y-2">
                    <div class="flex items-center justify-between">
                      <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.targetUrls') }}</label>
                      <el-button size="small" type="primary" plain @click="addWebhookUrl" :disabled="!webhookSettings.enabled">
                         <el-icon><Add20Regular /></el-icon>
                         <span class="ml-1">{{ t('settingsPage.view.addUrl') }}</span>
                      </el-button>
                    </div>
                    
                    <div v-if="webhookSettings.urls && webhookSettings.urls.length === 0" class="text-xs text-[var(--ui-muted)] py-2 border border-dashed border-[var(--ui-border)] rounded-[var(--ui-radius-lg)] text-center bg-[var(--ui-surface-muted)]">
                      {{ t('settingsPage.view.noWebhookUrls') }}
                    </div>

                    <div v-for="(url, index) in webhookSettings.urls" :key="index" class="flex items-center gap-2">
                       <!-- 注意：el-input v-model="webhookSettings.urls[index]" 处理基本类型数组在 Vue3 中可能会有失去焦点问题。
                            -->
                        <!-- 但在这里作为简单的响应式数组依然可用，或者用更复杂的方式包裹。 -->
                       <el-input v-model="webhookSettings.urls[index]" :disabled="!webhookSettings.enabled" placeholder="https://..." class="flex-1" />
                       <el-button type="danger" plain @click="removeWebhookUrl(index)" :disabled="!webhookSettings.enabled">
                          <el-icon><Delete20Regular /></el-icon>
                       </el-button>
                    </div>
                  </div>

                  <div class="space-y-1">
                    <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.webhookSecret') }}</label>
                    <el-input v-model="webhookSettings.secret" :disabled="!webhookSettings.enabled" :placeholder="t('settingsPage.view.webhookSecretPlaceholder')" />
                    <div class="text-[10px] text-[var(--ui-muted)] mt-1">{{ t('settingsPage.view.webhookSecretHint') }}</div>
                  </div>

                  <div class="space-y-2">
                    <div class="flex items-center justify-between">
                      <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.webhookHeaders') }}</label>
                      <el-button size="small" type="primary" plain @click="addWebhookHeader" :disabled="!webhookSettings.enabled">
                        <el-icon><Add20Regular /></el-icon>
                        <span class="ml-1">{{ t('settingsPage.view.addHeader') }}</span>
                      </el-button>
                    </div>

                    <div v-if="webhookHeaderRows.length === 0" class="text-xs text-[var(--ui-muted)] py-2 border border-dashed border-[var(--ui-border)] rounded-[var(--ui-radius-lg)] text-center bg-[var(--ui-surface-muted)]">
                      {{ t('settingsPage.view.noHeaders') }}
                    </div>

                    <div v-for="(row, index) in webhookHeaderRows" :key="row.id" class="flex items-center gap-2">
                      <el-select
                        v-model="row.key"
                        :disabled="!webhookSettings.enabled"
                        filterable
                        allow-create
                        default-first-option
                        :placeholder="t('settingsPage.view.headerName')"
                        class="flex-1"
                      >
                        <el-option v-for="name in COMMON_WEBHOOK_HEADERS" :key="name" :label="name" :value="name" />
                      </el-select>
                      <el-input v-model="row.value" :disabled="!webhookSettings.enabled" :placeholder="t('settingsPage.view.headerValue')" class="flex-1" />
                      <el-button type="danger" plain @click="removeWebhookHeader(index)" :disabled="!webhookSettings.enabled">
                        <el-icon><Delete20Regular /></el-icon>
                      </el-button>
                    </div>
                    <div class="text-[10px] text-[var(--ui-muted)] mt-1">
                      {{ t('settingsPage.view.reservedHeaders') }}
                    </div>
                  </div>

                  <div class="space-y-1">
                    <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.textTemplate') }}</label>
                    <el-input
                      v-model="webhookSettings.text_template"
                      :disabled="!webhookSettings.enabled"
                      type="textarea"
                      :rows="2"
                      placeholder="{{device_label}} {{text}}"
                    />
                    <div class="text-[10px] text-[var(--ui-muted)] mt-1">
                      <template v-for="(part, index) in textWithCode('settingsPage.view.textTemplateHint', webhookTokens)" :key="index"><code v-if="part.code">{{ part.text }}</code><template v-else>{{ part.text }}</template></template>
                    </div>
                  </div>

                  <div class="space-y-1">
                    <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.payloadTemplate') }}</label>
                    <el-input
                      v-model="webhookSettings.payload_template"
                      :disabled="!webhookSettings.enabled"
                      type="textarea"
                      :rows="7"
                      resize="vertical"
                      :placeholder="t('settingsPage.view.defaultPayload')"
                      class="font-mono"
                    />
                    <div class="text-xs leading-relaxed text-[var(--ui-muted)] mt-1">
                      {{ t('settingsPage.view.payloadHint') }}
                      <code v-pre>{"title":{{title}},"desp":{{message}}}</code>{{ t('settingsPage.view.payloadExampleEnd') }}
                      <template v-for="(part, index) in textWithCode('settingsPage.view.webhookPayloadFields', webhookTokens)" :key="index"><code v-if="part.code">{{ part.text }}</code><template v-else>{{ part.text }}</template></template>
                    </div>
                  </div>
                  
                  <div class="grid grid-cols-1 sm:grid-cols-2 gap-4">
                    <div class="space-y-1">
                      <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.requestTimeout') }}</label>
                      <el-input-number v-model="webhookSettings.timeout_ms" :min="1000" :max="60000" :disabled="!webhookSettings.enabled" class="w-full !w-full" controls-position="right" />
                    </div>
                    <div class="space-y-1">
                      <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.maxRetries') }}</label>
                      <el-input-number v-model="webhookSettings.retry_max" :min="0" :max="10" :disabled="!webhookSettings.enabled" class="w-full !w-full" controls-position="right" />
                    </div>
                  </div>
                </div>
              </el-tab-pane>

              <!-- 企业微信消息推送 -->
              <el-tab-pane :label="t('settingsPage.view.wecomWebhook')" name="wecom" class="pt-2">
                <div class="flex items-center justify-between gap-3 mb-4">
                  <div class="font-bold text-[var(--ui-text)]">{{ t('settingsPage.view.enableWecom') }}</div>
                  <div class="flex items-center gap-2">
                    <el-button
                      size="small"
                      type="primary"
                      plain
                      :loading="testingWeCom"
                      :disabled="!weComSettings.enabled || !hasValidWeComConfig"
                      @click="testWeComNotification"
                    >
                      {{ t('settingsPage.view.testNotification') }}
                    </el-button>
                    <el-switch v-model="weComSettings.enabled" />
                  </div>
                </div>

                <div class="space-y-4">
                  <div class="space-y-2">
                    <div class="flex items-center justify-between gap-3">
                      <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.webhookUrls') }}</label>
                      <el-button
                        size="small"
                        type="primary"
                        plain
                        :disabled="!weComSettings.enabled || weComSettings.urls.length >= MAX_WECOM_URLS"
                        @click="addWeComUrl"
                      >
                        <el-icon><Add20Regular /></el-icon>
                        <span class="ml-1">{{ t('settingsPage.view.addUrl') }}</span>
                      </el-button>
                    </div>
                    <div v-if="weComSettings.urls.length === 0" class="text-xs text-[var(--ui-muted)] py-2 border border-dashed border-[var(--ui-border)] rounded-[var(--ui-radius-lg)] text-center bg-[var(--ui-surface-muted)]">
                      {{ t('settingsPage.view.noWecomUrls') }}
                    </div>
                    <div v-for="(_, index) in weComSettings.urls" :key="index" class="flex items-center gap-2">
                      <el-input
                        v-model="weComSettings.urls[index]"
                        :disabled="!weComSettings.enabled"
                        type="password"
                        show-password
                        placeholder="https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=..."
                        class="flex-1"
                      />
                      <el-button type="danger" plain :disabled="!weComSettings.enabled" :aria-label="t('settingsPage.view.removeUrl')" @click="removeWeComUrl(index)">
                        <el-icon><Delete20Regular /></el-icon>
                      </el-button>
                    </div>
                  </div>

                  <div class="space-y-1">
                    <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.payloadTemplate') }}</label>
                    <el-input
                      v-model="weComSettings.payload_template"
                      :disabled="!weComSettings.enabled"
                      type="textarea"
                      :rows="12"
                      class="wecom-template-input"
                    />
                    <div class="text-[10px] text-[var(--ui-muted)] mt-1">
                      <template v-for="(part, index) in textWithCode('settingsPage.view.wecomPayloadFields', webhookTokens)" :key="index"><code v-if="part.code">{{ part.text }}</code><template v-else>{{ part.text }}</template></template>
                    </div>
                  </div>
                </div>
              </el-tab-pane>
            </el-tabs>
            <div class="mt-4 space-y-2">
              <label class="text-xs font-bold text-[var(--ui-muted)] uppercase tracking-wider">{{ t('settingsPage.view.filterDevices', { channel: notifyChannelLabels[activeNotifyTab] || activeNotifyTab }) }}</label>
              <el-select
                v-model="notifyDeviceFilter"
                multiple
                clearable
                filterable
                class="w-full"
                :placeholder="t('settingsPage.view.allDevices')"
              >
                <el-option v-for="device in devicesStore.list" :key="device.id" :label="device.name || device.id" :value="device.id" />
              </el-select>
              <div class="text-[10px] text-[var(--ui-muted)]">{{ t('settingsPage.view.filterHint') }}</div>
            </div>
         </div>
      </section>
    </div>
    </section>
  </div>
</template>

<style scoped>
:deep(.notify-card .el-input-number) {
  width: 100%;
}
:deep(.wecom-template-input textarea) {
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  font-size: 12px;
}
:deep(.settings-notify-tabs) {
  border: none;
  background: transparent;
}
:deep(.settings-notify-tabs .el-tabs__header) {
  margin-bottom: 24px;
  background-color: var(--el-fill-color-light);
  border-radius: var(--ui-radius-md);
  border-bottom: none;
  display: block;
  width: 100%;
  padding: 4px;
}
:deep(.settings-notify-tabs .el-tabs__nav-wrap::after) {
  display: none;
}
:deep(.settings-notify-tabs .el-tabs__active-bar) {
  display: none;
}
:deep(.settings-notify-tabs .el-tabs__item) {
  height: 38px;
  line-height: 38px;
  padding: 0 14px !important;
  border-radius: var(--ui-radius-sm);
  margin-right: 4px;
  color: var(--el-text-color-regular);
  transition: background-color 160ms ease, color 160ms ease;
  font-weight: 500;
}
:deep(.settings-notify-tabs .el-tabs__item:last-child) {
  margin-right: 0;
}
:deep(.settings-notify-tabs .el-tabs__item:hover) {
  color: var(--el-color-primary);
}
:deep(.settings-notify-tabs .el-tabs__item.is-active) {
  background-color: var(--el-bg-color);
  color: var(--el-color-primary);
  font-weight: 600;
  box-shadow: inset 0 0 0 1px var(--ui-border);
}

.settings-page :deep(.el-form-item__label),
.settings-page label {
  color: var(--ui-text-muted);
  letter-spacing: 0;
}

.settings-workspace-shell {
  min-width: 0;
  overflow: hidden;
  container-type: inline-size;
  animation: settings-panel-enter 240ms var(--ui-ease-out) both;
}

.settings-workspace-stage {
  margin-bottom: 0;
  border: 0;
  border-bottom: 1px solid var(--ui-border);
  border-radius: 0;
  animation: none;
}

.settings-workspace {
  display: grid;
  grid-template-columns: minmax(300px, 360px) minmax(0, 1fr);
  align-items: start;
}

.settings-workspace > section {
  min-width: 0;
  background: transparent;
  animation: settings-panel-enter 240ms var(--ui-ease-out) both;
}

.settings-security-card {
  border-right: 1px solid var(--ui-border);
}

.settings-system-card {
  animation-delay: 40ms !important;
}

.settings-page .notify-card {
  grid-column: 1 / -1;
  border-top: 1px solid var(--ui-border);
  background: transparent;
  animation-delay: 80ms;
}

@media (max-width: 640px) {
  :deep(.settings-notify-tabs .el-tabs__item) {
    height: 44px;
    line-height: 44px;
    padding: 0 12px !important;
  }
}

@keyframes settings-panel-enter {
  from { opacity: 0; transform: translateY(8px); }
  to { opacity: 1; transform: translateY(0); }
}

@media (max-width: 960px) {
  .settings-workspace {
    grid-template-columns: minmax(0, 1fr);
  }

  .settings-page .notify-card {
    grid-column: auto;
  }

  .settings-security-card {
    border-right: 0;
    border-bottom: 1px solid var(--ui-border);
  }
}

@container (max-width: 980px) {
  .settings-workspace-stage {
    grid-template-columns: minmax(0, 1fr);
  }

  .settings-workspace-stage :deep(.workspace-stage-aside) {
    padding: 12px 24px 16px;
    border-top: 1px solid var(--ui-border);
    border-left: 0;
  }

  .settings-workspace-stage :deep(.workspace-stage-stats) {
    grid-template-columns: repeat(3, minmax(0, 1fr));
  }
}

@media (prefers-reduced-motion: reduce) {
  .settings-workspace-shell,
  .settings-workspace > section {
    animation-name: settings-panel-fade;
  }

  @keyframes settings-panel-fade {
    from { opacity: 0; }
    to { opacity: 1; }
  }
}
</style>
