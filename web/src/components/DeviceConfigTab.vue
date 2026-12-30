<script setup lang="ts">
import { t } from '../i18n'
import { computed, onBeforeUnmount, ref } from 'vue'
import { ElMessage } from 'element-plus'
import {
  ArrowSync24Regular,
  Router24Regular,
  Delete24Regular,
  Save24Regular
} from '@vicons/fluent'
import type { DeviceConfigDTO, DeviceOverviewItem, DiscoveredDevice } from '../types/api'
import { devicesService } from '../services/devices'
import { normalizeManagedDeviceBackend } from '../utils/deviceBackend'
import { bindingLabel, pcscBinding, readerLabel, rebindableReaders } from '../utils/pcscBinding'
import MBNPanel from './MBNPanel.vue'

const props = defineProps<{
  editConfig: DeviceConfigDTO | null
  deviceStatus?: DeviceOverviewItem | null
  saving: boolean
  deleting: boolean
  retryingPin: boolean
}>()

const emit = defineEmits<{
  save: []
  delete: []
  retryPin: []
}>()

const activeControlDevice = computed(() => props.deviceStatus?.control_device || props.editConfig?.control_device)
const activeInterface = computed(() => props.deviceStatus?.interface || props.editConfig?.interface)
const activeATPort = computed(() => props.deviceStatus?.at_port || props.editConfig?.at_port)
const activeUsbPath = computed(() => props.deviceStatus?.usb_path || props.editConfig?.usb_path)

const configuredBackend = computed(() => String(props.editConfig?.device_backend || '').toLowerCase())
const isManagedBackend = computed(
  () => normalizeManagedDeviceBackend(configuredBackend.value) !== null
)
const isPCSCBackend = computed(() => configuredBackend.value === 'pcsc')
const expandedSettings = ref<string[]>([])
const discovered = ref<DiscoveredDevice[]>([])
const discovering = ref(false)
const readers = computed(() => rebindableReaders(discovered.value, props.editConfig?.id || ''))
let discoverRequest = 0
onBeforeUnmount(() => { discoverRequest++ })

async function discoverReaders() {
  const request = ++discoverRequest
  discovered.value = []
  discovering.value = true
  const result = await devicesService.listDiscovered(true)
  if (request !== discoverRequest) return
  discovering.value = false
  if (!result.ok) {
    ElMessage.error(result.error.message)
    return
  }
  discovered.value = result.data.devices
  if (result.data.pcscError) {
    ElMessage.warning(t('deviceOps.devices.pcScReaderDiscoveryFailed', { pcscDiscoveryError: result.data.pcscError }))
  }
}

function rebindReader(key: string) {
  const reader = readers.value.find((item) => item.discovery_key === key)
  if (reader && props.editConfig) Object.assign(props.editConfig, pcscBinding(reader))
}
</script>

<template>
  <section class="config-workspace">
    <header class="config-workspace-header">
      <div class="config-heading-icon" aria-hidden="true">
        <el-icon><Router24Regular /></el-icon>
      </div>
      <div>
        <span>{{ t('deviceOps.configTab.configEyebrow') }}</span>
        <h2>{{ t('deviceOps.configTab.deviceConfiguration') }}</h2>
        <p>{{ t('deviceOps.configTab.changeTheDeviceNameAnd') }}</p>
      </div>
    </header>

    <div v-if="editConfig" class="config-form-surface">
      <div class="config-columns">
        <section>
          <h3>{{ t('deviceOps.configTab.basicInformation') }}</h3>
          <div class="config-field">
            <label>{{ t('deviceOps.configTab.deviceName') }}</label>
            <el-input v-model="editConfig.name" :placeholder="t('deviceOps.configTab.displayName')" />
          </div>
          <div class="config-field">
            <label>{{ t('deviceOps.configTab.deviceId') }}</label>
            <el-input v-model="editConfig.id" disabled />
          </div>
          <div class="config-field">
            <label>{{ isPCSCBackend ? t('deviceOps.configTab.readerName') : t('deviceOps.configTab.imeiBinding') }}</label>
            <el-input :model-value="isPCSCBackend ? editConfig.pcsc_reader_name : editConfig.modem_imei" disabled :placeholder="t('deviceOps.configTab.detectedAutomaticallyAndBoundWhen')" />
          </div>
          <div v-if="isPCSCBackend" class="config-field" :title="editConfig.pcsc_usb_path">
            <label>{{ t('deviceOps.configTab.readerBinding') }}</label>
            <!-- No option has this text as its value, so the box always shows the binding that Save will write. -->
            <el-select
              :model-value="bindingLabel(editConfig.pcsc_reader_name, editConfig.pcsc_usb_path)"
              :loading="discovering"
              :disabled="saving"
              :no-data-text="t('deviceOps.configTab.noReaderAvailable')"
              :aria-label="t('deviceOps.configTab.readerBinding')"
              @visible-change="(open: boolean) => open && discoverReaders()"
              @change="rebindReader"
            >
              <el-option
                v-for="reader in readers"
                :key="reader.discovery_key"
                :value="reader.discovery_key"
                :label="readerLabel(reader)"
                :title="pcscBinding(reader).pcsc_usb_path"
              />
            </el-select>
          </div>

          <h3>{{ t('deviceOps.configTab.detectedPortsReadOnly') }}</h3>
          <div class="config-field">
            <label>{{ t('deviceOps.configTab.controlDevice') }}</label>
            <el-input :model-value="activeControlDevice || ''" disabled :placeholder="t('deviceOps.configTab.detectedAutomatically')" />
          </div>
          <div v-if="!isPCSCBackend" class="config-field">
            <label>{{ t('deviceOps.configTab.atPort') }}</label>
            <el-input :model-value="activeATPort || ''" disabled :placeholder="t('deviceOps.configTab.detectedAutomatically')" />
          </div>
        </section>

        <section>
          <h3>{{ t('deviceOps.configTab.connectionProtocol') }}</h3>
          <div class="config-protocol-field">
          <div>
              <strong>{{ t('deviceOps.configTab.deviceOperatingMode') }}</strong>
              <small>{{ t('deviceOps.configTab.theDeviceWillReconnectAfter') }}</small>
          </div>
          <el-radio-group
            v-if="isManagedBackend"
            v-model="editConfig.device_backend"
            size="small"
            :disabled="saving"
            :aria-label="t('deviceOps.configTab.deviceOperatingMode')"
          >
            <el-radio-button value="qmi">QMI</el-radio-button>
            <el-radio-button value="mbim">MBIM</el-radio-button>
          </el-radio-group>
          <el-select v-else v-model="editConfig.device_backend" style="width: 120px" disabled>
            <el-option v-if="isPCSCBackend" label="PC/SC" value="pcsc" />
            <el-option label="AT" value="at" />
          </el-select>
        </div>

          <div v-if="!isPCSCBackend" class="config-field">
            <label>{{ t('deviceOps.configTab.networkInterface') }}</label>
            <el-input :model-value="activeInterface || ''" disabled :placeholder="t('deviceOps.configTab.detectedAutomatically')" />
          </div>
          <div class="config-field">
            <label>{{ t('deviceOps.configTab.usbPath') }}</label>
            <el-input :model-value="activeUsbPath || ''" disabled :placeholder="t('deviceOps.configTab.detectedAutomatically')" />
          </div>
          <div v-if="isPCSCBackend" class="config-field">
            <label>{{ t('deviceOps.configTab.simPinEnvironmentVariableName') }}</label>
            <el-input v-model="editConfig.sim_pin_env" :placeholder="t('deviceOps.configTab.forExampleHideckSimPin')" />
          </div>
        </section>
      </div>

      <p class="config-notice">{{ t('deviceOps.configTab.theDeviceWillBrieflyGo') }}</p>
      <footer class="config-actions">
        <el-button type="danger" plain :loading="deleting" @click="emit('delete')">
          <el-icon><Delete24Regular /></el-icon>
          {{ t('deviceOps.configTab.deleteDevice') }}
        </el-button>
        <div class="config-primary-actions">
          <el-button v-if="isPCSCBackend" type="warning" plain :loading="retryingPin" :disabled="saving" @click="emit('retryPin')">
            <el-icon><ArrowSync24Regular /></el-icon>
            {{ t('deviceOps.configTab.retrySimPin') }}
          </el-button>
          <el-button type="primary" :loading="saving" :disabled="retryingPin" @click="emit('save')" class="!border-0">
            <el-icon><Save24Regular /></el-icon>
            {{ t('deviceOps.configTab.saveConfiguration') }}
          </el-button>
        </div>
      </footer>
    </div>
    <el-collapse v-if="editConfig && !isPCSCBackend" v-model="expandedSettings" class="mbn-settings">
      <el-collapse-item name="mbn">
        <template #title>
          <span class="mbn-entry">
            <span class="mbn-entry-copy">
              <strong>{{ t('deviceOps.configTab.carrierConfigurationMbn') }}</strong>
              <small>{{ t('deviceOps.configTab.switchModemConfigurationsUploadFiles') }}</small>
            </span>
            <span class="mbn-entry-action">{{ expandedSettings.includes('mbn') ? t('deviceOps.configTab.collapse') : t('deviceOps.configTab.expand') }}</span>
          </span>
        </template>
        <MBNPanel :device-id="editConfig.id" />
      </el-collapse-item>
    </el-collapse>
  </section>
</template>

<style scoped>
.config-workspace-header { min-height: 82px; display: flex; align-items: center; gap: 12px; }
.config-heading-icon { width: 44px; height: 44px; display: grid; place-items: center; border: 1px solid var(--ui-border); border-radius: var(--ui-radius-md); color: var(--ui-primary); font-size: 22px; }
.config-workspace-header span { color: var(--ui-primary); font: 700 var(--ui-font-caption) "v-mono", ui-monospace, monospace; letter-spacing: .15em; }
.config-workspace-header h2 { margin: 3px 0 0; color: var(--ui-text); font-size: 20px; font-weight: 650; }
.config-workspace-header p { margin: 3px 0 0; color: var(--ui-text-muted); font-size: var(--ui-font-body-sm); }

.config-form-surface { overflow: hidden; border: 1px solid var(--ui-border); border-radius: var(--ui-radius-xl); background: var(--ui-surface-strong); }
.config-columns { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); }
.config-columns > section { min-width: 0; padding: 22px; }
.config-columns > section + section { border-left: 1px solid var(--ui-border); }
.config-columns h3 { margin: 0 0 14px; color: var(--ui-text); font-size: var(--ui-font-body); font-weight: 650; }
.config-columns h3:not(:first-child) { margin-top: 26px; padding-top: 18px; border-top: 1px solid var(--ui-border-muted); }
.config-field { margin-top: 13px; }
.config-field label { display: block; margin-bottom: 5px; color: var(--ui-text-muted); font: 700 var(--ui-font-caption) "v-mono", ui-monospace, monospace; letter-spacing: .08em; }
.config-protocol-field { min-height: 62px; padding: 11px 12px; display: flex; align-items: center; justify-content: space-between; gap: 12px; border: 1px solid var(--ui-border); border-radius: var(--ui-radius-md); background: var(--ui-surface-muted); }
.config-protocol-field strong { display: block; color: var(--ui-text); font-size: var(--ui-font-body-sm); }
.config-protocol-field small { display: block; margin-top: 2px; color: var(--ui-text-muted); font-size: var(--ui-font-caption); }
.config-notice { margin: 0; padding: 11px 22px; border-top: 1px solid var(--ui-border); border-bottom: 1px solid var(--ui-border); background: color-mix(in srgb, var(--ui-warning) 6%, var(--ui-surface)); color: var(--ui-text-muted); font-size: var(--ui-font-body-sm); }
.mbn-settings { margin-top: 18px; border: 1px solid var(--ui-border); border-radius: var(--ui-radius-xl); overflow: hidden; background: var(--ui-surface-strong); }
.mbn-settings :deep(.el-collapse-item__header) { height: auto; min-height: 76px; padding: 18px 22px; line-height: 1.5; border: 0; background: var(--ui-surface-strong); color: var(--ui-text); }
.mbn-settings :deep(.el-collapse-item__header:hover) { background: var(--ui-surface-muted); }
.mbn-settings :deep(.el-collapse-item__header:focus-visible) { outline: 2px solid var(--ui-accent); outline-offset: -3px; }
.mbn-settings :deep(.el-collapse-item__title) { min-width: 0; flex: 1; }
.mbn-settings :deep(.el-collapse-item__wrap) { border: 0; background: var(--ui-surface-strong); }
.mbn-settings :deep(.el-collapse-item__content) { padding: 22px; border-top: 1px solid var(--ui-border); }
.mbn-entry { display: flex; flex: 1; align-items: center; gap: 12px; min-width: 0; text-align: left; }
.mbn-entry-copy { display: grid; flex: 1; gap: 4px; min-width: 0; }
.mbn-entry-copy strong { color: var(--ui-text); font-size: var(--ui-font-body); font-weight: 650; }
.mbn-entry-copy small { color: var(--ui-text-muted); font-size: var(--ui-font-body-sm); font-weight: 400; }
.mbn-entry-action { margin: 0 12px; color: var(--ui-text-muted); font-size: var(--ui-font-body-sm); font-weight: 400; }
.config-actions { min-height: 76px; padding: 16px 22px; display: flex; align-items: center; justify-content: space-between; gap: 12px; border-top: 1px solid var(--ui-border); }
.config-actions :deep(.el-button) { min-height: 44px; }
.config-actions :deep(.el-icon) { margin-right: 6px; }
.config-primary-actions { display: flex; align-items: center; gap: 10px; }

@media (max-width: 760px) {
  .config-columns { grid-template-columns: minmax(0, 1fr); }
  .config-columns > section { padding: 18px 16px; }
  .config-columns > section + section { border-top: 1px solid var(--ui-border); border-left: 0; }
  .mbn-settings :deep(.el-collapse-item__header), .mbn-settings :deep(.el-collapse-item__content) { padding: 18px 16px; }
}

@media (max-width: 520px) {
  .config-workspace-header { align-items: flex-start; }
  .config-protocol-field { align-items: stretch; flex-direction: column; }
  .config-actions { align-items: stretch; flex-direction: column-reverse; }
  .config-actions :deep(.el-button) { width: 100%; min-height: 44px; margin-left: 0; }
  .config-primary-actions { width: 100%; flex-direction: column-reverse; }
  .mbn-entry-action { display: none; }
}
</style>
