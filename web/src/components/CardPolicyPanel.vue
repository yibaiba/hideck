<script setup lang="ts">
import { t } from '../i18n'
import { computed, onMounted, toRef } from 'vue'
import { Sim24Regular } from '@vicons/fluent'
import { Loading } from '@element-plus/icons-vue'
import type { CardPolicy } from '../types/api'
import { devicesService } from '../services/devices'
import { ElMessage } from 'element-plus'
import { useCardPolicyToggles, type PolicyMirror, type ToggleResult } from '../composables/useCardPolicyToggles'
import { policyActionOutcome, savedButNotApplied } from '../utils/cardPolicyResult'
import { useCardPolicyFields } from '../composables/useCardPolicyFields'
import { cardsService } from '../services/cards'
import { phoneModeLabel } from '../utils/phoneMode'
import { useUpstreamProxyStore } from '../stores/upstream-proxy'

const props = defineProps<{
  deviceId: string | undefined
  iccid: string | undefined
  policy: CardPolicy | null
  deviceOnline: boolean
  rfLock?: string
}>()

const emit = defineEmits<{
  policyChanged: []
}>()

const canToggle = computed(() => props.deviceOnline && !!props.iccid)
const rfLocked = computed(() => !!props.rfLock)
const canEditPolicy = computed(() => !!props.iccid)

// 上游 policy → 三开关镜像（喂给 composable）
const mirror = computed<PolicyMirror | null>(() =>
  props.policy
    ? {
        network_enabled: props.policy.network_enabled,
        vowifi_enabled: props.policy.vowifi_enabled,
        airplane_enabled: props.policy.airplane_enabled,
        phone_mode: props.policy.phone_mode ?? 'wifi',
        data_strategy: props.policy.data_strategy ?? 'on_demand'
      }
    : null
)

const { ipVersion, apn, vowifiUpstreamProxyID, localPhoneOverride, mwiMode, pending: fieldPending, error: fieldError, errorCode: fieldErrorCode, errorField, saveIPVersion, saveAPN, saveVowifiUpstreamProxy, saveLocalPhoneOverride, saveMWIMode, redetectMWI } =
  useCardPolicyFields(toRef(props, 'policy'), async (patch) => {
    if (!props.iccid) return { ok: false, error: { message: t('esimOps.cardPolicyPanel.simIdentityNotReady') } }
    const r = await cardsService.putPolicy(props.iccid, patch)
    // A proxy change or MWI redetect answers 202 while WiFi calling reconnects;
    // a saved-but-not-applied error is told here too, as the reload that
    // follows may replace the panel and its inline error.
    const notice = policyActionOutcome(r).notice
    if (notice) ElMessage[notice.level](notice.message)
    return r
  }, () => emit('policyChanged'))

const upstreamStore = useUpstreamProxyStore()
const upstreamOptions = computed(() => upstreamStore.proxies.filter((proxy) => proxy.enabled))

onMounted(() => {
  void upstreamStore.fetchAll().catch(() => {})
})

function onAPNEnter(event: KeyboardEvent) {
  const target = event.target as HTMLInputElement | null
  target?.blur()
}

function onLocalPhoneEnter(event: KeyboardEvent) {
  const target = event.target as HTMLInputElement | null
  target?.blur()
}

// live 执行器：调设备动作端点，即时生效。network 携带本组件的 ip/apn。
// One result handling for every action of this panel: 202, and a 409 whose
// policy is saved (VOWIFI_START_SUPERSEDED, VOWIFI_OLD_TASK_EXITING), are
// classified by policyActionOutcome; the latter reloads the saved policy.
function outcome(r: { ok: boolean; data?: unknown; error?: { code?: string; message?: string } }): ToggleResult {
  const o = policyActionOutcome(r)
  if (o.notice) ElMessage[o.notice.level](o.notice.message)
  return { ok: o.ok, resync: o.resync }
}

const {
  local,
  networkPending,
  networkFailed,
  vowifiPending,
  vowifiFailed,
  airplanePending,
  airplaneFailed,
  onNetworkToggle,
  onVoWiFiToggle,
  onAirplaneToggle,
  wifiCallingLocksRadio,
  radioMode,
  phoneModePending,
  phoneModeFailed,
  onPhoneModeChange,
  onDataStrategyChange
} = useCardPolicyToggles(mirror, {
  async applyNetwork(enabled) {
    if (!props.deviceId) return { ok: false }
    const r = enabled
      ? await devicesService.startNetwork(props.deviceId, { ip_version: ipVersion.value, apn: apn.value })
      : await devicesService.stopNetwork(props.deviceId)
    return outcome(r)
  },
  async applyVoWiFi(enabled, next) {
    if (!props.deviceId) return { ok: false }
    const r = enabled
      ? await devicesService.enableVoWiFi(props.deviceId, {
          mode: next.phone_mode,
          data_strategy: next.data_strategy
        })
      : await devicesService.disableVoWiFi(props.deviceId)
    return outcome(r)
  },
  async applyPhoneMode(next) {
    if (!props.deviceId) return { ok: false }
    const r = await devicesService.enableVoWiFi(props.deviceId, {
      mode: next.phone_mode,
      data_strategy: next.data_strategy
    })
    return outcome(r)
  },
  async applyAirplane(enabled) {
    if (!props.deviceId) return { ok: false }
    const r = await devicesService.setFlightMode(props.deviceId, enabled)
    return outcome(r)
  },
  onChanged() {
    emit('policyChanged')
  }
})

const sourceLabel = computed(() => {
  if (!props.policy) return ''
  return props.policy.source === 'user' ? t('esimOps.cardPolicyPanel.manualSetting') : t('esimOps.cardPolicyPanel.automaticDefault')
})

const policyStatus = computed(() => {
  if (fieldError.value || networkFailed.value || vowifiFailed.value || airplaneFailed.value) {
    return { tone: 'is-error', label: t('esimOps.cardPolicyPanel.someSettingsWereNotApplied') }
  }
  if (fieldPending.value || networkPending.value || vowifiPending.value || airplanePending.value) {
    return { tone: 'is-pending', label: t('esimOps.cardPolicyPanel.syncing') }
  }
  return { tone: 'is-saved', label: props.policy ? t('esimOps.cardPolicyPanel.synced') : t('esimOps.cardPolicyPanel.waitingForPolicy') }
})

const policyProjection = computed(() => [
  t('esimOps.cardPolicyPanel.airplaneMode2', { state: radioMode.value === 'airplane' ? t('esimOps.cardPolicyPanel.on') : t('esimOps.cardPolicyPanel.off') }),
  t('esimOps.cardPolicyPanel.network2', { state: local.value.network_enabled ? t('esimOps.cardPolicyPanel.on') : t('esimOps.cardPolicyPanel.off') }),
  t('esimOps.cardPolicyPanel.calling', { mode: phoneModeLabel(local.value.phone_mode), service: local.value.vowifi_enabled ? t('esimOps.cardPolicyPanel.on') : t('esimOps.cardPolicyPanel.off') }),
  `IP ${ipVersion.value.toUpperCase()}`
].join(' · '))

const airplaneHint = computed(() => {
  if (rfLocked.value) {
    return t('esimOps.cardPolicyPanel.thisSharedLebaraUkSim')
  }
  if (wifiCallingLocksRadio.value) {
    return t('esimOps.cardPolicyPanel.wifiCallingIsUsingThe')
  }
  if (radioMode.value === 'airplane') {
    return t('esimOps.cardPolicyPanel.turningThisOnDisablesThe')
  }
  return t('esimOps.cardPolicyPanel.turningThisOffRegistersWith')
})
</script>

<template>
  <section class="policy-workspace">
    <header class="policy-workspace-header">
      <div class="policy-heading-icon" aria-hidden="true">
        <el-icon><Sim24Regular /></el-icon>
      </div>
      <div>
        <span>{{ t('esimOps.cardPolicyPanel.policyEyebrow') }}</span>
        <h2>{{ t('devices.policy') }}</h2>
        <p>{{ t('esimOps.cardPolicyPanel.networkAndVoWiFiSettingsFollow') }}</p>
      </div>
    </header>

    <!-- 无 ICCID 提示 -->
    <div v-show="!iccid" class="policy-empty-state ui-panel-muted">
      <el-icon><Sim24Regular /></el-icon>
      <strong>{{ t('esimOps.cardPolicyPanel.simIdentityNotReady') }}</strong>
      <span>{{ t('esimOps.cardPolicyPanel.noIccidHasBeenDetected') }}</span>
    </div>

    <!-- 离线提示（有 ICCID 但设备离线） -->
    <div v-show="iccid && !deviceOnline" class="mb-3 px-3 py-2 rounded-[var(--ui-radius-lg)] bg-yellow-50 dark:bg-yellow-900/20 text-xs text-yellow-700 dark:text-yellow-300">
      {{ t('esimOps.cardPolicyPanel.deviceOfflineRuntimeSwitchesAre') }}
    </div>

    <!-- 用 v-show 让 el-switch 始终挂载，避免 element-plus 2.13 在挂载前访问未就绪 input 而崩溃 -->
    <div v-show="iccid" class="policy-card">
      <!-- ICCID + 来源 -->
      <div class="policy-card-status">
        <div>
          <span>{{ t('esimOps.cardPolicyPanel.currentSimIccid') }}</span>
          <strong>{{ iccid }}</strong>
        </div>
        <div class="policy-status-meta">
          <el-tag v-if="sourceLabel" :type="policy?.source === 'user' ? 'primary' : 'info'" size="small">{{ sourceLabel }}</el-tag>
          <span class="policy-sync-state" :class="policyStatus.tone"><i aria-hidden="true" />{{ policyStatus.label }}</span>
        </div>
      </div>

      <div class="policy-setting-list">
        <div class="policy-setting-row">
          <span><strong>{{ t('esimOps.cardPolicyPanel.ipVersion') }}</strong><small>{{ t('esimOps.cardPolicyPanel.savedAutomaticallyAndAppliedThe') }}</small></span>
          <div class="policy-field-control">
          <el-select
            v-model="ipVersion"
            class="w-full"
            :disabled="!canEditPolicy || fieldPending !== null"
            @change="saveIPVersion"
          >
            <el-option label="IPv4" value="v4" />
            <el-option label="IPv6" value="v6" />
            <el-option :label="t('esimOps.cardPolicyPanel.ipv4IPv6DualStack')" value="v4v6" />
          </el-select>
          <small v-if="fieldPending === 'ip_version'">{{ t('esimOps.cardPolicyPanel.saving') }}</small>
          <div v-if="fieldError && errorField === 'ip_version'" role="alert" class="text-xs text-red-600 dark:text-red-400">
            {{ fieldError }}{{ t('esimOps.cardPolicyPanel.tryAgain') }}
          </div>
          </div>
        </div>

        <div class="policy-setting-row">
          <span><strong>APN</strong><small>{{ t('esimOps.cardPolicyPanel.leaveBlankToKeepThe') }}</small></span>
          <div class="policy-field-control">
          <el-input
            v-model="apn"
            :placeholder="t('esimOps.cardPolicyPanel.leaveBlankToDetectAutomatically')"
            :disabled="!canEditPolicy || fieldPending !== null"
            @blur="saveAPN"
            @keyup.enter="onAPNEnter"
          />
          <small v-if="fieldPending === 'apn'">{{ t('esimOps.cardPolicyPanel.saving') }}</small>
          <div v-if="fieldError && errorField === 'apn'" role="alert" class="text-xs text-red-600 dark:text-red-400">
            {{ fieldError }}{{ t('esimOps.cardPolicyPanel.tryAgain') }}
          </div>
          </div>
        </div>

        <div class="policy-setting-row">
          <span>
            <strong>{{ t('devices.localNumber') }}</strong>
            <small>{{ t('esimOps.cardPolicyPanel.usedForNotificationsDeviceOverview') }}</small>
          </span>
          <div class="policy-field-control">
          <el-input
            v-model="localPhoneOverride"
            :placeholder="t('esimOps.cardPolicyPanel.forExample447700900123')"
            maxlength="16"
            clearable
            :disabled="!canEditPolicy || fieldPending !== null"
            @blur="saveLocalPhoneOverride"
            @keyup.enter="onLocalPhoneEnter"
          />
          <small v-if="fieldPending === 'local_phone_override'">{{ t('esimOps.cardPolicyPanel.saving') }}</small>
          <div v-if="fieldError && errorField === 'local_phone_override'" role="alert" class="text-xs text-red-600 dark:text-red-400">
            {{ fieldError }}{{ t('esimOps.cardPolicyPanel.tryAgain') }}
          </div>
          </div>
        </div>

        <div class="policy-setting-row">
          <span>
            <strong>{{ t('esimOps.cardPolicyPanel.upstreamProxy') }}</strong>
            <small>{{ t('esimOps.cardPolicyPanel.chooseARouteForThis') }}</small>
          </span>
          <div class="policy-field-control">
            <el-select
              v-model="vowifiUpstreamProxyID"
              class="w-full"
              :disabled="!canEditPolicy || fieldPending !== null"
              @change="saveVowifiUpstreamProxy"
            >
              <el-option :label="t('esimOps.cardPolicyPanel.useCountryRules')" value="" />
              <el-option :label="t('esimOps.cardPolicyPanel.directConnection')" value="direct" />
              <el-option
                v-for="proxy in upstreamOptions"
                :key="proxy.id"
                :label="proxy.name || proxy.id"
                :value="proxy.id"
              />
            </el-select>
            <small v-if="fieldPending === 'vowifi_upstream_proxy_id'">{{ local.vowifi_enabled ? t('esimOps.cardPolicyPanel.savingAndReconnecting') : t('esimOps.cardPolicyPanel.saving') }}</small>
            <div v-if="fieldError && errorField === 'vowifi_upstream_proxy_id'" role="alert" class="text-xs text-red-600 dark:text-red-400">
              {{ fieldError }}<template v-if="!savedButNotApplied(fieldErrorCode)">{{ t('esimOps.cardPolicyPanel.tryAgain') }}</template>
            </div>
          </div>
        </div>

        <div class="policy-setting-row">
          <span>
            <strong>{{ t('esimOps.cardPolicyPanel.voicemailIndicator') }}</strong>
            <small>{{ t('esimOps.cardPolicyPanel.autoUsesTheCarrierDefault') }}</small>
            <small>{{ t('esimOps.cardPolicyPanel.enablingAfterClearingAnUnsupported') }}</small>
          </span>
          <div class="policy-field-control">
            <div class="flex items-center gap-3">
              <el-select
                v-model="mwiMode"
                class="min-w-0 flex-1"
                :disabled="!canEditPolicy || fieldPending !== null"
                @change="saveMWIMode"
              >
                <el-option :label="t('esimOps.cardPolicyPanel.automatic')" value="auto" />
                <el-option :label="t('esimOps.cardPolicyPanel.on')" value="on" />
                <el-option :label="t('esimOps.cardPolicyPanel.off')" value="off" />
              </el-select>
              <el-button
                v-if="mwiMode === 'on'"
                :disabled="!canEditPolicy || fieldPending !== null"
                @click="redetectMWI"
              >{{ t('esimOps.cardPolicyPanel.checkAgain') }}</el-button>
            </div>
            <small v-if="fieldPending === 'mwi_mode'">{{ t('esimOps.cardPolicyPanel.saving') }}</small>
            <div v-if="fieldError && errorField === 'mwi_mode'" role="alert" class="text-xs text-red-600 dark:text-red-400">
              {{ fieldError }}<template v-if="!savedButNotApplied(fieldErrorCode)">{{ t('esimOps.cardPolicyPanel.tryAgain') }}</template>
            </div>
          </div>
        </div>

        <div class="policy-setting-row" :class="{ 'is-active': radioMode === 'airplane' }">
          <span>
            <strong>{{ t('esimOps.cardPolicyPanel.airplaneMode') }}</strong>
            <small>{{ airplaneHint }}</small>
          </span>
          <div class="flex items-center gap-2">
            <span v-if="airplaneFailed" class="text-xs text-orange-500 dark:text-orange-400">{{ t('esimOps.cardPolicyPanel.notApplied') }}</span>
            <el-icon v-if="airplanePending" class="animate-spin text-[var(--ui-muted)]"><Loading /></el-icon>
            <el-switch
              :model-value="radioMode === 'airplane'"
              :disabled="!canToggle || airplanePending || wifiCallingLocksRadio || rfLocked"
              @change="onAirplaneToggle"
            />
          </div>
        </div>

        <div
          class="policy-setting-row"
          :class="{ 'is-active': local.network_enabled }"
        >
          <span><strong>{{ t('esimOps.cardPolicyPanel.network') }}</strong><small>{{ t('esimOps.cardPolicyPanel.controlsCellularDataOnlyUnavailable') }}</small></span>
            <div class="flex items-center gap-2">
              <span v-if="networkFailed" class="text-xs text-orange-500 dark:text-orange-400">{{ t('esimOps.cardPolicyPanel.notApplied') }}</span>
              <el-icon v-if="networkPending" class="animate-spin text-[var(--ui-muted)]"><Loading /></el-icon>
              <el-switch
                v-model="local.network_enabled"
                :disabled="!canToggle || radioMode === 'airplane' || networkPending || wifiCallingLocksRadio || rfLocked"
                @change="onNetworkToggle"
              />
          </div>
        </div>

        <div class="policy-setting-row" :class="{ 'is-active': local.phone_mode === 'cellular' || local.phone_mode === 'volte' }">
          <span><strong>{{ t('esimOps.cardPolicyPanel.callingMode') }}</strong><small>{{ t('esimOps.cardPolicyPanel.wifiCallingUsesAirplaneMode') }}</small></span>
          <div class="policy-field-control">
            <el-select
              :model-value="local.phone_mode ?? 'wifi'"
              class="w-full"
              :disabled="!canToggle || phoneModePending || rfLocked"
              @change="onPhoneModeChange"
            >
              <el-option label="WiFi calling" value="wifi" />
              <el-option :label="t('esimOps.cardPolicyPanel.cellularData')" value="cellular" :disabled="rfLocked" />
              <el-option label="VoLTE" value="volte" :disabled="rfLocked" />
              <el-option :label="t('esimOps.cardPolicyPanel.directModemCalling')" value="modem_voice" :disabled="rfLocked" />
            </el-select>
            <small v-if="phoneModePending">{{ t('esimOps.cardPolicyPanel.switching') }}</small>
            <div v-if="phoneModeFailed" class="text-xs text-orange-500 dark:text-orange-400">{{ t('esimOps.cardPolicyPanel.switchWasNotApplied') }}</div>
          </div>
        </div>

        <div
          class="policy-setting-row"
          :class="{ 'is-active': local.vowifi_enabled }"
        >
          <span>
            <strong>{{ (local.phone_mode ?? 'wifi') === 'wifi' ? t('esimOps.cardPolicyPanel.start') : t('esimOps.cardPolicyPanel.phoneService') }}</strong>
            <small>{{ (local.phone_mode ?? 'wifi') === 'wifi'
              ? t('esimOps.cardPolicyPanel.turningThisOnStartsRegistration')
              : t('esimOps.cardPolicyPanel.turnOnToMakeCalls') }}</small>
          </span>
            <div class="flex items-center gap-2">
              <span v-if="vowifiFailed" class="text-xs text-orange-500 dark:text-orange-400">{{ t('esimOps.cardPolicyPanel.notApplied') }}</span>
              <el-icon v-if="vowifiPending" class="animate-spin text-[var(--ui-muted)]"><Loading /></el-icon>
              <el-switch
                v-model="local.vowifi_enabled"
                :disabled="!canToggle || vowifiPending"
                :aria-label="t('esimOps.cardPolicyPanel.startWiFiCalling')"
                @change="onVoWiFiToggle"
              />
          </div>
        </div>

        <div v-if="(local.phone_mode ?? 'wifi') === 'cellular'" class="policy-setting-row">
          <span><strong>{{ t('esimOps.cardPolicyPanel.cellularDataPolicy') }}</strong><small>{{ t('esimOps.cardPolicyPanel.controlsDataOnlyInCall') }}</small></span>
          <div class="policy-field-control">
            <el-select
              :model-value="local.data_strategy ?? 'on_demand'"
              class="w-full"
              :disabled="!canToggle || phoneModePending || radioMode === 'airplane'"
              @change="onDataStrategyChange"
            >
              <el-option :label="t('esimOps.cardPolicyPanel.onDuringCallsOnly')" value="on_demand" />
              <el-option :label="t('esimOps.cardPolicyPanel.keepOn')" value="always" />
            </el-select>
          </div>
        </div>
      </div>

      <footer class="policy-projection">
        <div><span>{{ t('esimOps.cardPolicyPanel.policyPreview') }}</span><strong>{{ policyProjection }}</strong></div>
        <small>{{ t('esimOps.cardPolicyPanel.switchesApplyImmediatelyTextFields') }}</small>
      </footer>
    </div>
  </section>
</template>

<style scoped>
.policy-workspace-header { min-height: 82px; display: flex; align-items: center; gap: 12px; }
.policy-heading-icon { width: 44px; height: 44px; display: grid; place-items: center; border: 1px solid var(--ui-border); border-radius: var(--ui-radius-md); color: var(--ui-primary); font-size: 22px; }
.policy-workspace-header span,
.policy-card-status > div > span,
.policy-projection span { color: var(--ui-primary); font: 700 var(--ui-font-caption) "v-mono", ui-monospace, monospace; letter-spacing: .14em; text-transform: uppercase; }
.policy-workspace-header h2 { margin: 3px 0 0; color: var(--ui-text); font-size: 20px; font-weight: 650; }
.policy-workspace-header p { margin: 3px 0 0; color: var(--ui-text-muted); font-size: var(--ui-font-body-sm); }

.policy-empty-state { min-height: 220px; display: flex; align-items: center; justify-content: center; flex-direction: column; gap: 7px; color: var(--ui-text-muted); }
.policy-empty-state .el-icon { color: var(--ui-primary); font-size: 28px; }
.policy-empty-state strong { color: var(--ui-text); }
.policy-empty-state span { font-size: var(--ui-font-caption); }

.policy-card { overflow: hidden; border: 1px solid var(--ui-border); border-radius: var(--ui-radius-xl); background: var(--ui-surface-strong); }
.policy-card-status { min-height: 72px; padding: 14px 16px; display: flex; align-items: center; justify-content: space-between; gap: 16px; border-bottom: 1px solid var(--ui-border); background: color-mix(in srgb, var(--ui-primary) 5%, var(--ui-surface)); }
.policy-card-status strong { display: block; margin-top: 4px; color: var(--ui-text); font: var(--ui-font-body-sm) "v-mono", ui-monospace, monospace; overflow-wrap: anywhere; }
.policy-status-meta,
.policy-sync-state { display: flex; align-items: center; }
.policy-status-meta { flex-wrap: wrap; justify-content: flex-end; gap: 8px; }
.policy-sync-state { gap: 5px; color: var(--ui-text-muted); font-size: var(--ui-font-caption); }
.policy-sync-state i { width: 6px; height: 6px; border-radius: 50%; background: currentColor; }
.policy-sync-state.is-saved { color: var(--ui-success); }
.policy-sync-state.is-pending { color: var(--ui-warning); }
.policy-sync-state.is-error { color: var(--ui-danger); }

.policy-setting-list { padding: 0 16px; }
.policy-setting-row { min-height: 72px; padding: 13px 0; display: flex; align-items: center; justify-content: space-between; gap: 18px; border-bottom: 1px solid var(--ui-border-muted); }
.policy-setting-row.is-active { background: linear-gradient(90deg, transparent, color-mix(in srgb, var(--ui-primary) 5%, transparent)); }
.policy-setting-row > span { min-width: 0; display: flex; flex-direction: column; }
.policy-setting-row > span strong { color: var(--ui-text); font-size: 13px; }
.policy-setting-row > span small { margin-top: 3px; color: var(--ui-text-muted); font-size: var(--ui-font-body-sm); }
.policy-field-control { width: min(360px, 52%); }
.policy-inline-status { color: var(--ui-text); font-size: 13px; font-weight: 650; }
.policy-notice { margin: 0 0 10px; padding: 10px 12px; border-radius: var(--ui-radius-md); font-size: var(--ui-font-body-sm); line-height: 1.45; }
.policy-notice.is-warn { background: color-mix(in srgb, var(--ui-warning) 12%, var(--ui-surface)); color: var(--ui-warning); }
.policy-notice.is-info { background: color-mix(in srgb, var(--ui-primary) 8%, var(--ui-surface)); color: var(--ui-text); }
.policy-field-control > small { color: var(--ui-warning); font-size: var(--ui-font-caption); }

.policy-projection { min-height: 74px; padding: 13px 16px; display: flex; align-items: center; justify-content: space-between; gap: 16px; background: var(--ui-surface-muted); }
.policy-projection strong { display: block; margin-top: 4px; color: var(--ui-text); font-size: var(--ui-font-body-sm); }
.policy-projection > small { max-width: 280px; color: var(--ui-text-muted); font-size: var(--ui-font-caption); text-align: right; }

@media (max-width: 620px) {
  .policy-workspace-header { align-items: flex-start; }
  .policy-card-status,
  .policy-setting-row,
  .policy-projection { align-items: stretch; flex-direction: column; }
  .policy-status-meta { justify-content: flex-start; }
  .policy-field-control { width: 100%; }
  .policy-projection > small { max-width: none; text-align: left; }
}
</style>
