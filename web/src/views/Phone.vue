<script setup lang="ts">
import PhoneMcpConnection from '../components/phone/PhoneMcpConnection.vue'
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import {
  Backspace24Regular,
  Call24Regular,
  CallDismiss24Regular,
  CallEnd24Regular,
  Dialpad24Regular,
  LockClosed24Regular,
  Mic24Regular,
  MicOff24Regular,
  Pause24Regular,
  PersonAdd24Regular,
  Play24Regular,
  Speaker224Regular
} from '@vicons/fluent'
import PhoneAudioSettings from '../components/phone/PhoneAudioSettings.vue'
import PageHeader from '../components/PageHeader.vue'
import { t } from '../i18n'
import PhoneCallHistory from '../components/PhoneCallHistory.vue'
import PhoneContactsPanel from '../components/PhoneContactsPanel.vue'
import PhoneDialPad from '../components/PhoneDialPad.vue'
import type { PhoneCall, PhoneDevice } from '../services/phone'
import { phoneService } from '../services/phone'
import { devicesService } from '../services/devices'
import { usePhoneStore } from '../stores/phone'
import { usePhoneIdentity } from '../composables/usePhoneIdentity'
import { usePhoneDeviceSelection } from '../composables/usePhoneDeviceSelection'
import { phoneContactsService } from '../services/phone-contacts'
import { dialNumberError, formatCallDuration, phoneCallStatusLabel, phoneErrorMessage } from '../utils/phone'
import { confirmPhoneModeChange, phoneModeDisabledReason } from '../utils/phoneModeSwitch'

const phone = usePhoneStore()
const identities = usePhoneIdentity()
const { selectedDevice, rememberDevice } = usePhoneDeviceSelection({
  devices: () => phone.devices,
  isReady: isDeviceReady,
  storage: () => window.localStorage,
  onStorageError: () => ElMessage.warning(t('calls.phone.storageError'))
})
const callee = ref('')
const action = ref('')
const keypadVisible = ref(false)
const lastDTMF = ref('')

const call = computed(() => phone.currentCall)
const callEnding = computed(() => call.value ? phone.isCallEnding(call.value.call_id) : false)
const connected = computed(() => call.value?.status === 'connected')
const handsetStatus = computed(() => {
  if (phone.mediaReady) {
    return phone.mediaMode === 'listen-only'
      ? t('calls.phone.listenOnlyConnected')
      : t('calls.phone.twoWayConnected')
  }
  if (phone.mediaState === 'requesting' || phone.mediaState === 'connecting') {
    return t('calls.phone.handsetConnecting')
  }
  if (!call.value && phone.mediaState === 'idle') return t('calls.phone.handsetIdle')
  return t('calls.phone.handsetDisconnected')
})
const modemCall = computed(() => call.value?.call_id.startsWith('modemvoice-') === true)
const incoming = computed(() => call.value?.direction === 'inbound'
  && (call.value.status === 'ringing' || call.value.status === 'waiting')
  && !call.value.read_only)
const waitingCall = computed(() => phone.calls.find((item) =>
  item.status === 'waiting' && item.call_id !== call.value?.call_id))
const selected = computed(() => phone.devices.find((device) => device.id === selectedDevice.value))
const calleeError = computed(() => dialNumberError(callee.value, selected.value?.phone_region))
const canPlaceCall = computed(() => !!callee.value && !calleeError.value
  && !!selected.value
  && !selectedModeBlocked.value
  && (isDeviceReady(selected.value) || selected.value.phone_mode === 'cellular' || selected.value.phone_mode === 'volte')
  && !isDeviceBusy(selected.value))
watch(call, (current) => {
  if (!current || current.status !== 'connected') keypadVisible.value = false
  if (current?.peer) void identities.resolve(current.peer, current.device_id)
  if (waitingCall.value?.peer) void identities.resolve(waitingCall.value.peer, waitingCall.value.device_id)
})
watch(() => phone.history.map((item) => `${item.device_id}\u0000${item.peer}`).join('|'), () => {
  for (const record of phone.history) {
    if (record.peer) void identities.resolve(record.peer, record.device_id)
  }
}, { immediate: true })
watch([callee, selectedDevice], ([value, deviceId]) => {
  if (value && !dialNumberError(value, selected.value?.phone_region)) void identities.resolve(value, deviceId)
})

onMounted(async () => {
  if (!phone.initialized) await phone.initialize()
  else {
    try { await phone.refreshDevices() }
    catch (error) { phone.error = phoneErrorMessage(error, t('calls.store.loadFailed')) }
    await phone.syncActiveCalls()
  }
})

const statusAbort = new AbortController()
let statusPending = false
let modeRevision = 0
let pollError = ''
const statusTimer = window.setInterval(async () => {
  const device = selected.value
  // Modem voice, and a software IMS start that answered 202 and is still
  // connecting: the connection result arrives through these refreshes.
  // Cellular on_demand starts only for a call and airplane mode stays idle;
  // neither is polled.
  const softwareIMS = (device?.phone_mode || 'wifi') === 'wifi'
    || (device?.phone_mode === 'cellular' && device.data_strategy === 'always' && device.network_enabled === true)
  const connecting = device?.vowifi_enabled === true && softwareIMS && !isDeviceReady(device)
  if ((device?.phone_mode !== 'modem_voice' && !connecting) || statusPending || modePending.value) return
  statusPending = true
  const revision = modeRevision
  try {
    const devices = await phoneService.devices(statusAbort.signal)
    if (!statusAbort.signal.aborted && !modePending.value && revision === modeRevision) {
      phone.devices = devices
      if (pollError && phone.error === pollError) phone.clearError()
      pollError = ''
    }
  } catch (error) {
    if (!statusAbort.signal.aborted && !modePending.value && revision === modeRevision) {
      pollError = phoneErrorMessage(error, t('calls.phone.refreshFailed'))
      phone.error = pollError
    }
  } finally { statusPending = false }
}, 2_000)
onUnmounted(() => { window.clearInterval(statusTimer); statusAbort.abort() })

function isDeviceReady(device: PhoneDevice) {
  if (device.phone_mode === 'volte') {
    if (device.native_volte?.voice_indications_ready === false) return false
    return device.voice.ready === true || device.native_volte?.ims_registered === true
      || device.native_volte?.phase === 'registered'
  }
  return device.voice.ready === true || device.voice.registered === true
}

function isDeviceBusy(device: PhoneDevice) {
  return phone.calls.some((item) => item.device_id === device.id)
}

function deviceModeLabel(device?: PhoneDevice) {
  if (device?.phone_mode === 'modem_voice') return t('calls.phone.modemVoice')
  if (device?.phone_mode === 'volte') return t('calls.shared.volte')
  return device?.phone_mode === 'cellular' ? t('calls.phone.cellularData') : t('calls.shared.wifiCalling')
}

function deviceStatus(device?: PhoneDevice) {
  if (!device) return t('calls.phone.noSelection')
  if (isDeviceBusy(device)) return t('calls.phone.deviceBusy')
  if ((device.native_voice_unavailable_reason || device.cellular_ims_unavailable_reason)
    && phoneModeDisabledReason(device, device.phone_mode || 'wifi')) {
    return t('calls.phone.modeUnavailable')
  }
  const mode = deviceModeLabel(device)
  if (device.phone_mode === 'modem_voice') {
    if (device.voice.phase === 'restarting') return t('calls.phone.modeStatus', { mode, status: t('calls.phone.modemRestarting') })
    if (device.voice.last_error) return t('calls.phone.modeStatus', { mode, status: t('calls.phone.prepareFailed') })
    if (device.voice.phase === 'preparing') return t('calls.phone.modeStatus', { mode, status: t('calls.phone.preparingAudio') })
    return t('calls.phone.modeStatus', { mode, status: device.voice.ready ? t('calls.phone.ready') : t('calls.phone.notReady') })
  }
  if (device.phone_mode === 'volte' && device.native_volte?.voice_indications_ready === false) {
    return t('calls.phone.modeStatus', { mode, status: t('calls.phone.callNotReady') })
  }
  if (isDeviceReady(device) || device.vowifi_active) return t('calls.phone.modeStatus', { mode, status: t('calls.phone.ready') })
  if (device.phone_mode === 'volte' && device.vowifi_enabled) {
    if (device.native_volte?.ims_registered || device.native_volte?.phase === 'registered') return t('calls.phone.modeStatus', { mode, status: t('calls.phone.imsRegistered') })
    if (device.native_volte?.phase === 'registering') return t('calls.phone.modeStatus', { mode, status: t('calls.phone.imsRegistering') })
    if (device.native_volte?.phase === 'failed') return t('calls.phone.modeStatus', { mode, status: t('common.failed') })
    if (device.native_volte?.reboot_required) return t('calls.phone.modeStatus', { mode, status: t('calls.phone.rebootRequired') })
    if (device.native_volte?.last_error) return t('calls.phone.modeStatus', { mode, status: device.native_volte.last_error })
    return t('calls.phone.modeStatus', { mode, status: t('calls.phone.connecting') })
  }
  if (device.phone_mode === 'cellular' && device.vowifi_enabled) {
    if (!device.network_enabled && device.data_strategy !== 'always') return t('calls.phone.modeStatus', { mode, status: t('calls.phone.registeredWithoutData') })
    return device.data_strategy === 'always' ? t('calls.phone.modeStatus', { mode, status: t('calls.phone.connecting') }) : t('calls.phone.modeStatus', { mode, status: t('calls.phone.dataOnDemand') })
  }
  if (device.vowifi_enabled) return t('calls.phone.modeStatus', { mode, status: t('calls.phone.connecting') })
  return t('calls.phone.modeStatus', { mode, status: t('calls.phone.notEnabled') })
}

const selectedMode = computed(() => {
  const mode = selected.value?.phone_mode
  if (mode === 'cellular' || mode === 'volte' || mode === 'modem_voice') return mode
  return 'wifi'
})
const selectedDeviceModeReasons = computed(() => [
  selected.value?.native_voice_unavailable_reason,
  selected.value?.cellular_ims_unavailable_reason
].filter(Boolean).join(t('calls.phone.modeReasonSeparator')))
const selectedModeBlocked = computed(() => selectedDeviceModeReasons.value
  ? phoneModeDisabledReason(selected.value, selectedMode.value)
  : undefined)
const selectedStrategy = computed(() => selected.value?.data_strategy === 'always' ? 'always' : 'on_demand')
const modePending = ref(false)

function lebaraIdentityBusy(device?: PhoneDevice) {
  const status = device?.lebara_identity_status
  return status === 'recovering' || status === 'waiting_identity'
}

async function retryLebaraIdentity() {
  const iccid = selected.value?.lebara_identity_iccid || selected.value?.iccid
  if (!selectedDevice.value || !iccid || modePending.value) return
  modePending.value = true
  modeRevision++
  phone.clearError()
  try {
    const result = await devicesService.recoverLebaraIdentity(selectedDevice.value, iccid)
    if (!result.ok) throw new Error(result.error?.message || t('calls.phone.restoreUkFailed'))
    await phone.refresh()
    ElMessage.success(t('calls.phone.restoringUk'))
  } catch (error) {
    phone.error = phoneErrorMessage(error, t('calls.phone.restoreUkFailed'))
  } finally {
    modePending.value = false
  }
}

// A failed enable can still have saved the policy (old task exiting,
// superseded, start error): reload the devices in the background to show it.
function voWiFiChangeError(result: { error?: { message?: string } }, fallback: string) {
  const revision = modeRevision
  void phoneService.devices(statusAbort.signal).then((devices) => {
    if (revision === modeRevision) phone.devices = devices
  }).catch(() => undefined)
  return new Error(result.error?.message || fallback)
}

async function toggleWifiCalling(rawVal: string | number | boolean) {
  const enabled = rawVal === true
  if (!selectedDevice.value || !!call.value || modePending.value) return
  if (enabled === (selected.value?.vowifi_enabled === true)) return
  modePending.value = true
  modeRevision++
  phone.clearError()
  try {
    const result = enabled
      ? await devicesService.enableVoWiFi(selectedDevice.value, {
          mode: 'wifi',
          data_strategy: selectedStrategy.value
        })
      : await devicesService.disableVoWiFi(selectedDevice.value)
    if (!result.ok) throw voWiFiChangeError(result, enabled ? t('calls.phone.wifiEnableFailed') : t('calls.phone.wifiDisableFailed'))
    await phone.refresh()
    if (enabled && typeof result.data === 'object' && result.data.pending) {
      ElMessage.info(t('calls.phone.wifiEnabling'))
    } else {
      ElMessage.success(enabled ? t('calls.phone.wifiEnabled') : t('calls.phone.wifiDisabled'))
    }
  } catch (error) {
    phone.error = phoneErrorMessage(error, enabled ? t('calls.phone.wifiEnableFailed') : t('calls.phone.wifiDisableFailed'))
  } finally {
    modePending.value = false
  }
}

async function changePhoneMode(mode: string | number | boolean | undefined) {
  if (typeof mode !== 'string') return
  if (!selected.value || !!call.value || modePending.value) return
  const target = { ...selected.value }
  const strategy = selectedStrategy.value
  const disabledReason = phoneModeDisabledReason(target, mode)
  if (disabledReason) {
    ElMessage.warning(disabledReason)
    return
  }
  if (mode === selectedMode.value) {
    if (mode === 'wifi') return
    if (selected.value && (isDeviceReady(selected.value) || selected.value.vowifi_active)) return
  }
  modePending.value = true
  modeRevision++
  phone.clearError()
  try {
    let connecting = false
    const changed = await confirmPhoneModeChange({
      target, mode, current: () => selected.value, hasCall: () => !!call.value,
      confirm: ({ title, message }) => ElMessageBox.confirm(message, title, {
        confirmButtonText: t('calls.phone.confirmSwitch'), cancelButtonText: t('calls.phone.keepMode'), type: 'warning',
        distinguishCancelAndClose: true, closeOnClickModal: false
      }),
      apply: async () => {
        const result = await devicesService.enableVoWiFi(target.id, { mode, data_strategy: strategy })
        if (!result.ok) throw voWiFiChangeError(result, t('calls.phone.switchFailed'))
        connecting = result.data.pending
      }
    })
    if (!changed) return
    await phone.refresh()
    if (mode === 'cellular' && connecting) {
      ElMessage.info(t('calls.phone.cellularConnecting'))
    } else if (mode === 'cellular') {
      ElMessage.success(t('calls.phone.cellularRegistered'))
    } else if (mode === 'modem_voice') {
      ElMessage.success(t('calls.phone.modemSelected'))
    } else if (mode === 'volte') {
      ElMessage.success(t('calls.phone.volteSelected'))
    } else {
      if (connecting) {
        ElMessage.info(t('calls.phone.switchedWifiConnecting'))
      } else {
        ElMessage.success(t('calls.phone.switchedWifi'))
      }
    }
  } catch (error) {
    phone.error = phoneErrorMessage(error, t('calls.phone.switchFailed'))
  } finally {
    modePending.value = false
  }
}

async function changeDataStrategy(strategy: string) {
  if (!selectedDevice.value || !!call.value || modePending.value) return
  modePending.value = true
  modeRevision++
  phone.clearError()
  try {
    const result = await devicesService.enableVoWiFi(selectedDevice.value, {
      mode: 'cellular',
      data_strategy: strategy
    })
    if (!result.ok) throw voWiFiChangeError(result, t('calls.phone.dataStrategyFailed'))
    await phone.refresh()
    const notice = strategy === 'always'
      ? t('calls.phone.dataAlwaysSaved')
      : t('calls.phone.dataOnDemandSaved')
    if (result.data.pending) {
      ElMessage.info(t('calls.phone.dataStrategyConnecting', { notice }))
    } else {
      ElMessage.success(notice)
    }
  } catch (error) {
    phone.error = phoneErrorMessage(error, t('calls.phone.dataStrategyFailed'))
  } finally {
    modePending.value = false
  }
}

function appendDigit(digit: string) {
  if (connected.value && keypadVisible.value) {
    void sendDTMF(digit)
    return
  }
  if (digit === '+') {
    if (!callee.value) callee.value = '+'
    return
  }
  if (callee.value.length < (callee.value.startsWith('+') ? 33 : 32)) callee.value += digit
}

function insertDevicePrefix() {
  if ((!callee.value || callee.value === '+') && selected.value?.phone_country_code) {
    callee.value = `+${selected.value.phone_country_code}`
  }
}

function eraseDigit() {
  callee.value = callee.value.slice(0, -1)
}

async function runAction(actionKey: string, task: () => Promise<unknown>, success?: string) {
  if (action.value) return
  action.value = actionKey
  phone.clearError()
  try {
    await task()
    if (success) ElMessage.success(success)
  } catch (error) {
    phone.error = phoneErrorMessage(error, t('calls.phone.actionFailed', { action: t(actionKey) }))
  } finally {
    action.value = ''
  }
}

async function savePeerContact(number?: string) {
  const peer = String(number || '').trim()
  if (!peer) return
  const deviceId = call.value?.device_id || selectedDevice.value
  const current = identities.identityFor(peer, deviceId)
  try {
    const { value } = await ElMessageBox.prompt(t('calls.phone.contactPrompt'), t('calls.contacts.addContact'), {
      confirmButtonText: t('common.save'),
      cancelButtonText: t('common.cancel'),
      inputPlaceholder: t('calls.contacts.namePlaceholder'),
      inputValue: current?.name || '',
      inputValidator: (v) => !!String(v || '').trim() || t('calls.contacts.nameRequired')
    })
    const ident = await phoneContactsService.save({
      number: peer,
      name: String(value).trim(),
      deviceId,
      contactId: current?.contact_id
    })
    identities.upsertLocal(ident, peer, deviceId)
    ElMessage.success(t('calls.contacts.saved'))
  } catch (error) {
    if (error === 'cancel' || error === 'close') return
    ElMessage.error(error instanceof Error ? error.message : t('calls.contacts.saveFailed'))
  }
}

function enableMedia() {
  return runAction('calls.phone.enableHandset', () => phone.enableMedia(), t('calls.phone.handsetEnabled'))
}

function enableListenOnlyMedia() {
  return runAction('calls.phone.restoreListenOnly', () => phone.enableListenOnlyMedia(), t('calls.phone.listenOnlyRestored'))
}

function startListenOnlyCall() {
  if (!canPlaceCall.value) return
  if (selected.value?.phone_mode === 'cellular') {
    return runAction('calls.phone.listenOnlyCall', async () => {
      const confirmed = await ElMessageBox.confirm(
        selected.value?.network_enabled
          ? t('calls.phone.dataChargeWarning')
          : t('calls.phone.dataTemporaryWarning'),
        t('calls.phone.dataWarningTitle'),
        { confirmButtonText: t('calls.phone.continueDialing'), cancelButtonText: t('common.cancel'), type: 'warning' }
      ).then(() => true).catch(() => false)
      if (!confirmed) return
      return phone.startListenOnlyCall(selectedDevice.value, callee.value)
    })
  }
  return runAction('calls.phone.listenOnlyCall', () => phone.startListenOnlyCall(selectedDevice.value, callee.value))
}

function startTwoWayCall() {
  if (!canPlaceCall.value || !phone.secureContext) return
  if (selected.value?.phone_mode === 'cellular') {
    return runAction('calls.phone.twoWayCall', async () => {
      const confirmed = await ElMessageBox.confirm(
        selected.value?.network_enabled
          ? t('calls.phone.dataChargeWarning')
          : t('calls.phone.dataTemporaryWarning'),
        t('calls.phone.dataWarningTitle'),
        { confirmButtonText: t('calls.phone.continueDialing'), cancelButtonText: t('common.cancel'), type: 'warning' }
      ).then(() => true).catch(() => false)
      if (!confirmed) return
      return phone.startCall(selectedDevice.value, callee.value)
    })
  }
  return runAction('calls.phone.twoWayCall', () => phone.startCall(selectedDevice.value, callee.value))
}

function answerCall(current: PhoneCall) {
  return runAction('calls.phone.micAnswer', () => phone.answer(current))
}

function answerListenOnly(current: PhoneCall) {
  return runAction('calls.phone.listenOnlyAnswer', () => phone.answerListenOnly(current))
}

function rejectCall(current: PhoneCall) {
  return runAction('calls.phone.reject', () => phone.reject(current))
}

function hangup(current: PhoneCall) {
  return runAction('calls.phone.hangup', () => phone.hangup(current), t('calls.phone.hangupSent'))
}

function toggleHold() {
  return runAction(call.value?.held ? 'calls.shared.resumeCall' : 'calls.phone.hold', () => phone.toggleHold())
}

function takeOver(current: PhoneCall, mode: 'listen-only' | 'two-way') {
  const actionKey = mode === 'listen-only' ? 'calls.phone.listenOnlyTakeOver' : 'calls.phone.twoWayTakeOver'
  return runAction(actionKey, () => phone.takeOver(current, mode), t('calls.phone.takeOverSucceeded', { action: t(actionKey) }))
}

async function sendDTMF(digit: string) {
  if (!connected.value) return
  try {
    await phone.sendDTMF(digit)
    lastDTMF.value = digit
  } catch (error) {
    phone.error = phoneErrorMessage(error, t('calls.shared.dtmfFailed'))
  }
}
</script>

<template>
  <div class="app-page phone-page">
    <PageHeader :title="t('phone.title')" :subtitle="t('phone.subtitle')">
      <template #actions>
        <PhoneAudioSettings />
        <PhoneMcpConnection />
        <span class="media-state" :class="`is-${phone.mediaState}`" :title="handsetStatus">
          <span aria-hidden="true" />{{ handsetStatus }}
        </span>
      </template>
    </PageHeader>

    <section v-if="!phone.secureContext" class="security-notice" role="alert">
      <div class="notice-icon"><el-icon><LockClosed24Regular /></el-icon></div>
      <div>
        <strong>{{ t('calls.phone.httpsRequired') }}</strong>
        <p>{{ t('calls.phone.httpListenOnlyHint') }}</p>
      </div>
    </section>

    <div v-if="phone.error || phone.eventError" class="phone-error" role="alert">
      <span>{{ phone.error || phone.eventError }}</span>
      <button type="button" :aria-label="t('calls.phone.dismissError')" @click="phone.clearError(); phone.eventError = ''">×</button>
    </div>

    <section class="phone-workspace ui-card ui-workspace-glow">
      <div class="phone-grid">
      <section class="phone-console" aria-labelledby="phone-console-title">
        <header class="console-header">
          <div>
            <span>{{ t('calls.phone.kicker') }}</span>
            <h2 id="phone-console-title">{{ call ? t('calls.shared.currentCall') : t('calls.phone.dial') }}</h2>
          </div>
          <div class="device-selector">
            <label for="phone-device">{{ t('calls.phone.voiceDevice') }}</label>
            <el-select
              id="phone-device"
              v-model="selectedDevice"
              :aria-label="t('calls.phone.voiceDevice')"
              :placeholder="t('calls.phone.selectVoiceDevice')"
              :disabled="!!call || modePending"
              popper-class="phone-device-dropdown"
              @change="rememberDevice"
            >
              <el-option v-if="!phone.devices.length" :label="t('calls.shared.noDevices')" value="" />
              <el-option
                v-for="device in phone.devices"
                :key="device.id"
                :label="`${device.name || device.id} · ${deviceStatus(device)}`"
                :value="device.id"
                :disabled="isDeviceBusy(device)"
              />
            </el-select>
            <div v-if="selectedDevice" class="phone-mode-bar">
              <el-radio-group
                :model-value="selectedMode"
                size="small"
                :disabled="!!call || modePending"
                @change="changePhoneMode"
              >
                <el-radio-button value="wifi" :disabled="!!phoneModeDisabledReason(selected, 'wifi')" :title="phoneModeDisabledReason(selected, 'wifi')">{{ t('calls.shared.wifiCalling') }}</el-radio-button>
                <el-radio-button value="cellular" :disabled="!!phoneModeDisabledReason(selected, 'cellular')" :title="phoneModeDisabledReason(selected, 'cellular')">{{ t('calls.phone.cellularData') }}</el-radio-button>
                <el-radio-button value="volte" :disabled="!!phoneModeDisabledReason(selected, 'volte')" :title="phoneModeDisabledReason(selected, 'volte')">{{ t('calls.shared.volte') }}</el-radio-button>
                <el-radio-button value="modem_voice" :disabled="!!phoneModeDisabledReason(selected, 'modem_voice')" :title="phoneModeDisabledReason(selected, 'modem_voice')">{{ t('calls.phone.modemVoice') }}</el-radio-button>
              </el-radio-group>
              <el-select
                v-if="selectedMode === 'cellular' && !selectedModeBlocked"
                :model-value="selectedStrategy"
                size="small"
                style="width: 160px"
                :disabled="!!call || modePending"
                @change="(val: string | number | boolean | undefined) => { if (typeof val === 'string') void changeDataStrategy(val) }"
              >
                <el-option :label="t('calls.phone.dataOnDemand')" value="on_demand" />
                <el-option :label="t('calls.phone.dataAlways')" value="always" />
              </el-select>
              <p v-if="selectedDeviceModeReasons" class="phone-mode-hint" role="status">
                {{ selectedModeBlocked || selectedDeviceModeReasons }}
              </p>
              <p v-if="selectedMode === 'cellular' && !selectedModeBlocked" class="phone-mode-hint">
                {{ selected?.network_enabled
                  ? (selectedStrategy === 'always' ? t('calls.phone.dataOnAlwaysHint') : t('calls.phone.dataOnDemandHint'))
                  : t('calls.phone.dataOffHint') }}
              </p>
              <div v-if="selectedMode === 'modem_voice' && !selectedModeBlocked" class="phone-mode-hint" role="status" aria-live="polite">
                <p>{{ t('calls.phone.modemVoiceHint') }}</p>
                <p v-if="selected?.voice.last_error" class="phone-mode-hint is-warn" role="alert">{{ selected.voice.last_error }}</p>
                <el-button v-if="selected?.voice.phase === 'failed'" :loading="modePending" :disabled="!!call" @click="void changePhoneMode('modem_voice')">{{ t('calls.phone.prepareAgain') }}</el-button>
              </div>
              <p v-if="selectedMode === 'volte' && !selectedModeBlocked" class="phone-mode-hint">
                {{ selected?.software_ims_blocked
                  ? t('calls.phone.nativeVoiceHint')
                  : selected?.native_volte?.uac_unusable
                    ? t('calls.phone.uacUnavailable')
                    : selected?.native_volte?.reboot_required
                      ? t('calls.phone.uacRestartHint')
                      : t('calls.phone.volteHint') }}
              </p>
              <div
                v-show="selectedMode === 'wifi'"
                class="phone-wifi-calling-switch"
                :class="{ 'is-on': selected?.vowifi_enabled === true }"
              >
                <span>
                  {{ t('calls.phone.startWifi') }}
                  <small>{{
                    selected?.vowifi_enabled
                      ? (selected.vowifi_active || isDeviceReady(selected) ? t('calls.phone.wifiRunning') : t('calls.phone.wifiRegistering'))
                      : t('calls.phone.wifiSwitchHint')
                  }}</small>
                </span>
                <el-switch
                  :model-value="selected?.vowifi_enabled === true"
                  :disabled="!!call || modePending || lebaraIdentityBusy(selected) || (!!selectedModeBlocked && !selected?.vowifi_enabled)"
                  :loading="modePending || lebaraIdentityBusy(selected)"
                  :aria-label="t('calls.phone.startWifiAria')"
                  @change="toggleWifiCalling"
                />
              </div>
              <p v-if="lebaraIdentityBusy(selected)" class="phone-mode-hint">
                {{ selected?.lebara_identity_message || t('calls.phone.ukRecoveryPending') }}
              </p>
              <p v-else-if="selected?.lebara_identity_status === 'failed'" class="phone-mode-hint is-warn">
                {{ selected.lebara_identity_message || t('calls.phone.ukRecoveryFailed') }}
                <button type="button" class="phone-lebara-retry" :disabled="modePending" @click="retryLebaraIdentity">{{ t('calls.phone.tryAgain') }}</button>
              </p>
              <p v-else-if="selected?.rf_lock" class="phone-mode-hint is-warn">
                {{ t('calls.phone.ukNetworkWarning') }}
              </p>
            </div>
          </div>
        </header>

        <div v-if="phone.loading" class="console-loading">{{ t('calls.phone.loading') }}</div>

        <div v-else-if="call" class="active-call">
          <div class="call-identity">
            <span>{{ call.direction === 'inbound' ? 'INCOMING' : 'OUTGOING' }}</span>
            <strong :class="{ 'is-named': !!identities.identityFor(call.peer, call.device_id)?.name }">{{ identities.titleFor(call.peer, call.device_id) }}</strong>
            <p v-if="identities.identityFor(call.peer, call.device_id)?.name" class="call-number">{{ identities.identityFor(call.peer, call.device_id)?.display_number }}</p>
            <p v-if="identities.subtitleFor(call.peer, call.device_id)" class="call-attribution">{{ identities.subtitleFor(call.peer, call.device_id) }}</p>
            <p>{{ phoneCallStatusLabel(call, callEnding) }} · {{ formatCallDuration(call, phone.now) }}</p>
            <p v-if="waitingCall" class="call-waiting-hint">{{ t('calls.phone.waitingCall', { name: identities.titleFor(waitingCall.peer, waitingCall.device_id) }) }}</p>
            <button type="button" class="contact-save" :disabled="!call.peer" @click="savePeerContact(call.peer)">
              <el-icon><PersonAdd24Regular /></el-icon>{{ identities.identityFor(call.peer, call.device_id)?.name ? t('calls.contacts.editContact') : t('calls.contacts.addContact') }}
            </button>
          </div>

          <dl class="call-meta">
            <div><dt>{{ t('calls.phone.device') }}</dt><dd>{{ call.device_id }}</dd></div>
            <div><dt>{{ t('calls.shared.codec') }}</dt><dd>{{ call.codec || t('calls.phone.negotiating') }}</dd></div>
            <div>
              <dt>{{ t('calls.phone.media') }}</dt>
              <dd>{{ phone.mediaReady
                ? phone.mediaMode === 'listen-only' ? t('calls.phone.listenOnly') : t('calls.phone.twoWay')
                : call.read_only ? t('calls.phone.otherBrowser') : t('calls.phone.waitingRestore') }}</dd>
            </div>
          </dl>

          <div v-if="incoming" class="incoming-actions">
            <button type="button" class="round-action is-reject" :disabled="!!action" @click="rejectCall(call)">
              <el-icon><CallDismiss24Regular /></el-icon><span>{{ t('calls.phone.reject') }}</span>
            </button>
            <button
              type="button"
              class="round-action is-listen"
              :disabled="!!action"
              :title="t('calls.phone.listenOnlyTitle')"
              @click="answerListenOnly(call)"
            >
              <el-icon><Speaker224Regular /></el-icon><span>{{ t('calls.phone.listenOnlyAnswer') }}</span><small>{{ t('calls.phone.cannotHearYou') }}</small>
            </button>
            <button
              type="button"
              class="round-action is-answer"
              :disabled="!!action || !phone.secureContext"
              :title="t('calls.phone.micRequiredTitle')"
              @click="answerCall(call)"
            >
              <el-icon><Call24Regular /></el-icon><span>{{ t('calls.phone.micAnswer') }}</span>
            </button>
          </div>

          <div v-else-if="call.read_only" class="takeover-panel">
            <strong>{{ t('calls.phone.takeOver') }}</strong>
            <p>{{ t('calls.phone.takeOverHint') }}</p>
            <div class="restore-actions">
              <button type="button" class="restore-button" :disabled="!!action || callEnding" @click="takeOver(call, 'listen-only')">
                <el-icon><Speaker224Regular /></el-icon>{{ t('calls.phone.listenOnlyTakeOver') }}
              </button>
              <button type="button" class="restore-button" :disabled="!!action || callEnding || !phone.secureContext" @click="takeOver(call, 'two-way')">
                <el-icon><Mic24Regular /></el-icon>{{ t('calls.phone.twoWayTakeOver') }}
              </button>
            </div>
          </div>

          <template v-else>
            <div v-if="!phone.mediaReady" class="restore-actions">
              <button
                type="button"
                class="restore-button"
                :disabled="!!action || callEnding"
                @click="enableListenOnlyMedia"
              >
                <el-icon><Speaker224Regular /></el-icon>{{ t('calls.phone.restoreListenOnlyCountdown') }}
              </button>
              <button
                type="button"
                class="restore-button"
                :disabled="!!action || callEnding || !phone.secureContext"
                @click="enableMedia"
              >
                <el-icon><Mic24Regular /></el-icon>{{ t('calls.phone.restoreTwoWay') }}
              </button>
            </div>

            <div v-else-if="phone.mediaMode === 'listen-only'" class="listen-only-panel" role="status">
              <div>
                <strong>{{ t('calls.phone.listenOnlyMode') }}</strong>
                <p>{{ t('calls.phone.listenOnlyHint') }}</p>
              </div>
              <button
                type="button"
                class="secondary-button"
                :disabled="!!action || callEnding || !phone.secureContext"
                @click="enableMedia"
              >
                <el-icon><Mic24Regular /></el-icon>{{ phone.secureContext ? t('calls.phone.enableMic') : t('calls.phone.enableMicHttps') }}
              </button>
            </div>

            <div v-if="connected && keypadVisible" class="active-keypad">
              <p aria-live="polite">{{ lastDTMF ? t('calls.shared.sentDtmf', { digit: lastDTMF }) : t('calls.shared.sendDtmf') }}</p>
              <PhoneDialPad :disabled="!!action || !phone.canSendDTMF" @digit="appendDigit" />
            </div>

            <div class="call-controls" :aria-label="t('calls.phone.controls')">
              <button
                type="button"
                class="control-button"
                :disabled="callEnding || !phone.mediaReady || phone.mediaMode !== 'two-way'"
                :aria-pressed="phone.muted"
                @click="phone.toggleMute"
              >
                <el-icon>
                  <Speaker224Regular v-if="phone.mediaMode === 'listen-only'" />
                  <MicOff24Regular v-else-if="phone.muted" />
                  <Mic24Regular v-else />
                </el-icon>
                <span>{{ phone.mediaMode === 'listen-only' ? t('calls.phone.listenOnlyMode') : phone.muted ? t('calls.shared.unmute') : t('calls.shared.mute') }}</span>
              </button>
              <button
                type="button"
                class="control-button"
                :disabled="!!action || callEnding || !connected || call.read_only || modemCall"
                :aria-pressed="!!call.held"
                @click="toggleHold"
              >
                <el-icon>
                  <Play24Regular v-if="call.held" />
                  <Pause24Regular v-else />
                </el-icon>
                <span>{{ call.held ? t('calls.phone.resume') : t('calls.phone.hold') }}</span>
              </button>
              <button
                type="button"
                class="control-button"
                :disabled="!phone.canSendDTMF"
                :aria-pressed="keypadVisible"
                @click="keypadVisible = !keypadVisible"
              >
                <el-icon><Dialpad24Regular /></el-icon><span>{{ t('calls.phone.keypad') }}</span>
              </button>
              <button type="button" class="control-button is-hangup" :disabled="!!action || callEnding" @click="hangup(call)">
                <el-icon><CallEnd24Regular /></el-icon><span>{{ action === 'calls.phone.hangup' || callEnding ? t('calls.phone.hangingUp') : t('calls.phone.hangup') }}</span>
              </button>
            </div>
          </template>
        </div>

        <div v-else class="dialer">
          <div class="selected-device-status" :class="{ 'is-ready': selected && isDeviceReady(selected) }">
            <span aria-hidden="true" />{{ deviceStatus(selected) }}
          </div>

          <div class="number-field">
            <div class="number-field-heading">
              <label for="callee">{{ t('calls.phone.phoneNumber') }}</label>
              <button
                v-if="selected?.phone_country_code"
                type="button"
                :disabled="!!callee && callee !== '+'"
                :aria-label="t('calls.phone.insertCountryCode', { code: selected.phone_country_code })"
                @click="insertDevicePrefix"
              >{{ t('calls.phone.countryCode', { code: selected.phone_country_code }) }}</button>
            </div>
            <div class="number-input">
              <input
                id="callee"
                v-model.trim="callee"
                type="tel"
                inputmode="tel"
                maxlength="33"
                autocomplete="tel"
                :placeholder="t('calls.phone.enterNumber')"
                :aria-invalid="!!calleeError"
                :aria-describedby="calleeError ? 'callee-error' : undefined"
              />
              <button type="button" :aria-label="t('calls.phone.eraseDigit')" :disabled="!callee" @click="eraseDigit">
                <el-icon><Backspace24Regular /></el-icon>
              </button>
            </div>
            <small v-if="calleeError" id="callee-error" role="alert">{{ calleeError }}</small>
            <small v-else-if="identities.subtitleFor(callee, selectedDevice)" class="callee-hint">{{ identities.titleFor(callee, selectedDevice) }}{{ identities.subtitleFor(callee, selectedDevice) ? ` · ${identities.subtitleFor(callee, selectedDevice)}` : '' }}</small>
          </div>

          <PhoneDialPad allow-plus :plus-disabled="!!callee" @digit="appendDigit" />

          <div class="call-mode-actions" :aria-label="t('calls.phone.callMode')">
            <button
              type="button"
              class="dial-button is-listen"
              :disabled="!canPlaceCall || !!action"
              :title="t('calls.phone.listenOnlyTitle')"
              @click="startListenOnlyCall"
            >
              <el-icon><Speaker224Regular /></el-icon>{{ action === 'calls.phone.listenOnlyCall' ? t('calls.phone.calling') : t('calls.phone.listenOnlyCall') }}
            </button>
            <button
              type="button"
              class="dial-button"
              :disabled="!canPlaceCall || !!action || !phone.secureContext"
              :title="t('calls.phone.micRequiredTitle')"
              @click="startTwoWayCall"
            >
              <el-icon><Call24Regular /></el-icon>{{ action === 'calls.phone.twoWayCall' ? t('calls.phone.calling') : t('calls.phone.twoWayCall') }}
            </button>
          </div>
          <p class="call-mode-help">
            {{ phone.secureContext
              ? t('calls.phone.callModeHint')
              : t('calls.phone.httpCallModeHint') }}
          </p>
        </div>
      </section>

        <div class="phone-side">
          <PhoneContactsPanel :device-id="selectedDevice" @dial="callee = $event" />
          <PhoneCallHistory :records="phone.history" />
        </div>
      </div>
    </section>
  </div>
</template>

<style scoped src="../styles/phone.css"></style>
