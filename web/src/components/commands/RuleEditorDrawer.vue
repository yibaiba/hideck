<script setup lang="ts">
import { t } from '../../i18n'
import { computed, nextTick, reactive, ref, watch } from 'vue'
import type { CarrierQueryRule } from '../../types/commands'
import {
  Add24Regular,
  ArrowReset24Regular,
  ArrowSync24Regular,
  Database24Regular,
  Delete24Regular,
  Edit24Regular,
  Save24Regular
} from '@vicons/fluent'
import { carrierReplySenderError } from '../../utils/commandInput'
import { editableCarrierRule, isCarrierRuleOperationBlocked } from '../../utils/carrierRuleRuntime'

const props = defineProps<{
  modelValue: boolean
  builtIn: CarrierQueryRule[]
  custom: CarrierQueryRule[]
  saving: boolean
  loading: boolean
  loaded: boolean
  error: string
  deletingId: string
  initialRule?: CarrierQueryRule | null
  initialTab: 'custom' | 'builtin'
}>()

const emit = defineEmits<{
  'update:modelValue': [value: boolean]
  save: [rule: CarrierQueryRule, updating: boolean]
  delete: [id: string]
  restore: [id: string]
  refresh: []
}>()

const activeTab = ref('custom')
const editingID = ref('')
const sendersText = ref('')
const limitationsText = ref('')
const submitAttempted = ref(false)
const restorePendingID = ref('')
const restoreInteractionError = ref('')
const restoreCancelButton = ref<{ $el?: HTMLElement } | null>(null)
let restoreTriggerElement: HTMLElement | null = null
const form = reactive<CarrierQueryRule>(blankRule())
const isExisting = computed(() => props.custom.some((rule) => rule.id === editingID.value))
const isBuiltInOverride = computed(() => !isExisting.value && props.builtIn.some((rule) => rule.id === editingID.value))
const builtInRuleIDs = computed(() => new Set(props.builtIn.map((rule) => rule.id)))
const isCurrentOverride = computed(() => isExisting.value && builtInRuleIDs.value.has(editingID.value))
const mutationBusy = computed(() => isCarrierRuleOperationBlocked({
  loading: props.loading,
  saving: props.saving,
  deletingId: props.deletingId
}))
const sendersError = computed(() => submitAttempted.value
  ? carrierReplySenderError(form.response_mode, sendersText.value)
  : '')
const formError = computed(() => submitAttempted.value ? validateRequiredFields() : '')

watch(() => props.modelValue, (open) => {
  if (!open) return
  restorePendingID.value = ''
  restoreInteractionError.value = ''
  restoreTriggerElement = null
  if (props.initialRule) startEditing(props.initialRule)
  else resetEditor(props.initialTab)
})

watch(() => props.initialRule, (rule) => {
  if (props.modelValue && rule) startEditing(rule)
})

watch(() => props.initialTab, (tab) => {
  if (props.modelValue && !props.initialRule) resetEditor(tab)
})

watch(() => props.custom.map((rule) => rule.id).join('\n'), () => {
  if (restorePendingID.value && !props.custom.some((rule) => rule.id === restorePendingID.value)) {
    const restoredID = restorePendingID.value
    restorePendingID.value = ''
    activeTab.value = 'builtin'
    restoreTriggerElement = null
    void focusBuiltInRule(restoredID)
  }
  if (!editingID.value || isExisting.value) return
  const restored = props.builtIn.find((rule) => rule.id === editingID.value)
  if (restored) assignRule(restored)
  else startNew()
})

watch(() => props.builtIn.map((rule) => rule.id).join('\n'), () => {
  const pendingID = restorePendingID.value
  if (!pendingID || isOverride(pendingID)) return
  restoreInteractionError.value = t('commandCenter.rules.sourceChanged')
  void cancelRestore()
})

function blankRule(): CarrierQueryRule {
  return {
    id: '', mcc: '', mnc: '', operator: '', transport: 'sms', destination: '', payload: '',
    response_mode: 'sms', expected_senders: [], parser_pattern: '', currency: '', cost_status: 'unknown',
    evidence_type: 'user', evidence_url: '', limitations: [], alternative: '', enabled: true, built_in: false
  }
}

function assignRule(rule: CarrierQueryRule) {
  Object.assign(form, blankRule(), rule, {
    expected_senders: [...(rule.expected_senders || [])],
    limitations: [...(rule.limitations || [])],
    built_in: false
  })
  editingID.value = rule.id
  sendersText.value = (rule.expected_senders || []).join('\n')
  limitationsText.value = (rule.limitations || []).join('\n')
  submitAttempted.value = false
}

function startEditing(rule: CarrierQueryRule) {
  activeTab.value = 'custom'
  assignRule(editableCarrierRule(rule, props.custom))
}

function startNew() {
  resetEditor('custom')
}

function resetEditor(tab: 'custom' | 'builtin') {
  activeTab.value = tab
  Object.assign(form, blankRule())
  editingID.value = ''
  sendersText.value = ''
  limitationsText.value = ''
  submitAttempted.value = false
}

function isOverride(id: string): boolean {
  return builtInRuleIDs.value.has(id) && props.custom.some((rule) => rule.id === id)
}

function requestRestore(id: string, event: MouseEvent) {
  if (mutationBusy.value) return
  editingID.value = id
  restoreInteractionError.value = ''
  restoreTriggerElement = event.currentTarget instanceof HTMLElement ? event.currentTarget : null
  restorePendingID.value = id
  void focusRestoreCancel()
}

function confirmRestore() {
  if (!restorePendingID.value || mutationBusy.value) return
  if (!isOverride(restorePendingID.value)) {
    restoreInteractionError.value = t('commandCenter.rules.noLongerOverride')
    void cancelRestore()
    return
  }
  emit('restore', restorePendingID.value)
}

async function cancelRestore() {
  const trigger = restoreTriggerElement
  restorePendingID.value = ''
  restoreTriggerElement = null
  await nextTick()
  trigger?.focus()
}

async function focusRestoreCancel() {
  await nextTick()
  restoreCancelButton.value?.$el?.focus()
}

async function focusBuiltInRule(id: string) {
  await nextTick()
  const buttons = document.querySelectorAll<HTMLButtonElement>('.command-rule-drawer [data-builtin-rule-id]')
  for (const button of buttons) {
    if (button.dataset.builtinRuleId === id) {
      button.focus()
      return
    }
  }
}

function handleOpenChange(open: boolean) {
  if (!open && mutationBusy.value) return
  emit('update:modelValue', open)
}

function submit() {
  submitAttempted.value = true
  if (formError.value || sendersError.value) return
  emit('save', {
    ...form,
    expected_senders: lines(sendersText.value),
    limitations: lines(limitationsText.value),
    built_in: false
  }, isExisting.value)
}

function validateRequiredFields(): string {
  if (!form.id.trim()) return t('commandCenter.rules.validation.idRequired')
  if (!/^[A-Za-z0-9][A-Za-z0-9_.-]*$/.test(form.id.trim())) return t('commandCenter.rules.validation.idFormat')
  if (!form.operator.trim()) return t('commandCenter.rules.validation.operatorRequired')
  if (!/^\d{3}$/.test(form.mcc.trim())) return t('commandCenter.rules.validation.mccFormat')
  if (!/^\d{2,3}$/.test(form.mnc.trim())) return t('commandCenter.rules.validation.mncFormat')
  if (form.transport === 'sms' && (!form.destination?.trim() || !form.payload?.trim())) return t('commandCenter.rules.validation.smsRequired')
  if (form.transport === 'ussd' && !form.payload?.trim()) return t('commandCenter.rules.validation.ussdRequired')
  if (form.transport === 'unsupported' && !form.alternative?.trim()) return t('commandCenter.rules.validation.alternativeRequired')
  if (form.transport === 'unsupported' && form.response_mode !== 'none') return t('commandCenter.rules.validation.unsupportedResponseMode')
  return sendersError.value
}

function lines(value: string) {
  return value.split('\n').map((item) => item.trim()).filter(Boolean)
}
</script>

<template>
  <el-drawer
    :model-value="modelValue"
    class="command-rule-drawer"
    modal-class="command-rule-tray-scrim"
    :title="t('commandCenter.rules.title')"
    direction="rtl"
    size="min(720px, 100vw)"
    append-to-body
    :close-on-click-modal="!mutationBusy"
    :close-on-press-escape="!mutationBusy"
    :show-close="!mutationBusy"
    @update:model-value="handleOpenChange"
  >
    <section class="source-banner" :aria-label="t('commandCenter.rules.sourceAria')">
      <el-icon aria-hidden="true"><Database24Regular /></el-icon>
      <div>
        <strong>{{ t('commandCenter.rules.liveLibrary') }}</strong>
        <span>{{ t('commandCenter.rules.liveLibraryHint') }}</span>
      </div>
      <div class="source-summary">
        <small>{{ t('commandCenter.common.builtInCount', { count: loaded ? builtIn.length : '—' }) }}</small>
        <small>{{ t('commandCenter.common.customCount', { count: loaded ? custom.length : '—' }) }}</small>
      </div>
      <el-button text :loading="loading" :disabled="mutationBusy" @click="emit('refresh')">
        <el-icon v-if="!loading"><ArrowSync24Regular /></el-icon><span>{{ t('common.refresh') }}</span>
      </el-button>
    </section>

    <div v-if="error" class="source-error" role="alert">
      <span>{{ error }}</span>
      <el-button text :disabled="loading || mutationBusy" @click="emit('refresh')">{{ t('commandCenter.rules.reload') }}</el-button>
    </div>
    <div v-if="restoreInteractionError" class="source-error" role="alert">
      <span>{{ restoreInteractionError }}</span>
      <el-button text @click="restoreInteractionError = ''">{{ t('commandCenter.rules.close') }}</el-button>
    </div>

    <section
      v-if="restorePendingID"
      class="restore-confirmation"
      role="alertdialog"
      aria-modal="false"
      aria-labelledby="restore-built-in-title"
      aria-describedby="restore-built-in-description"
    >
      <div>
        <strong id="restore-built-in-title">{{ t('commandCenter.rules.restoreTitle', { id: restorePendingID }) }}</strong>
        <span id="restore-built-in-description">{{ t('commandCenter.rules.restoreDescription') }}</span>
      </div>
      <el-button ref="restoreCancelButton" :disabled="mutationBusy" @click="cancelRestore">{{ t('common.cancel') }}</el-button>
      <el-button
        type="warning"
        :loading="deletingId === restorePendingID"
        :disabled="mutationBusy"
        @click="confirmRestore"
      >
        {{ t('commandCenter.rules.confirmRestore') }}
      </el-button>
    </section>

    <el-tabs v-model="activeTab" class="rule-tabs">
      <el-tab-pane :label="t('commandCenter.rules.customTab', { count: loaded ? custom.length : '—' })" name="custom">
        <div class="inventory-heading">
          <div>
            <strong>{{ t('commandCenter.rules.customTitle') }}</strong>
            <span>{{ t('commandCenter.rules.customHint') }}</span>
          </div>
          <el-button :disabled="mutationBusy" @click="startNew">
            <el-icon><Add24Regular /></el-icon>{{ t('commandCenter.rules.newRule') }}
          </el-button>
        </div>

        <div v-if="loading && !loaded" class="inventory-state">{{ t('commandCenter.rules.customLoading') }}</div>
        <div v-else-if="!loaded" class="inventory-state">{{ t('commandCenter.rules.customNotLoaded') }}</div>
        <div v-else-if="!custom.length" class="inventory-state">{{ t('commandCenter.rules.customEmpty') }}</div>
        <div v-else class="custom-list" :aria-label="t('commandCenter.rules.customListAria')">
          <article v-for="rule in custom" :key="rule.id" :class="{ selected: editingID === rule.id }">
            <button type="button" class="rule-select" :disabled="mutationBusy" @click="assignRule(rule)">
              <span>
                <strong>{{ rule.operator || rule.id }}</strong>
                <small>{{ rule.id }} · {{ rule.mcc }}/{{ rule.mnc }} · {{ isOverride(rule.id) ? t('commandCenter.rules.overrideBadge') : t('commandCenter.rules.customBadge') }}</small>
              </span>
              <em :class="{ disabled: !rule.enabled }">{{ rule.enabled ? t('commandCenter.rules.enabled') : t('commandCenter.rules.disabled') }}</em>
            </button>
            <div class="row-actions">
              <el-button text :aria-label="t('commandCenter.rules.editAria', { id: rule.id })" :disabled="mutationBusy" @click="assignRule(rule)">
                <el-icon><Edit24Regular /></el-icon>
              </el-button>
              <el-button
                v-if="isOverride(rule.id)"
                text
                type="warning"
                :aria-label="t('commandCenter.rules.restoreAria', { id: rule.id })"
                :title="t('commandCenter.rules.restoreAria', { id: rule.id })"
                :loading="deletingId === rule.id"
                :disabled="mutationBusy"
                @click="requestRestore(rule.id, $event)"
              >
                <el-icon v-if="deletingId !== rule.id"><ArrowReset24Regular /></el-icon>
              </el-button>
              <el-button
                v-else
                text
                type="danger"
                :aria-label="t('commandCenter.rules.deleteAria', { id: rule.id })"
                :loading="deletingId === rule.id"
                :disabled="mutationBusy"
                @click="emit('delete', rule.id)"
              >
                <el-icon v-if="deletingId !== rule.id"><Delete24Regular /></el-icon>
              </el-button>
            </div>
          </article>
        </div>

        <div class="editor-heading">
          <div>
            <span>{{ isExisting ? 'EDIT CUSTOM RULE' : isBuiltInOverride ? 'OVERRIDE BUILT-IN RULE' : 'CREATE CUSTOM RULE' }}</span>
            <h3>{{ isExisting ? t('commandCenter.rules.editingTitle', { id: editingID }) : isBuiltInOverride ? t('commandCenter.rules.overrideTitle', { id: editingID }) : t('commandCenter.rules.newTitle') }}</h3>
          </div>
          <el-button v-if="isExisting" text :disabled="mutationBusy" @click="startNew">{{ t('commandCenter.rules.exitEdit') }}</el-button>
        </div>

        <el-form label-position="top" class="rule-form" @submit.prevent="submit">
          <div v-if="formError && !sendersError" class="form-error" role="alert">{{ formError }}</div>
          <div class="form-grid">
            <el-form-item :label="t('commandCenter.rules.fields.id')" required>
              <el-input v-model="form.id" :disabled="isExisting || isBuiltInOverride || mutationBusy" placeholder="carrier_variant" />
            </el-form-item>
            <el-form-item :label="t('commandCenter.rules.fields.operator')" required><el-input v-model="form.operator" :disabled="mutationBusy" /></el-form-item>
            <el-form-item label="MCC" required><el-input v-model="form.mcc" :disabled="mutationBusy" maxlength="3" /></el-form-item>
            <el-form-item label="MNC" required><el-input v-model="form.mnc" :disabled="mutationBusy" maxlength="3" /></el-form-item>
            <el-form-item :label="t('commandCenter.rules.fields.spn')"><el-input v-model="form.spn" :disabled="mutationBusy" /></el-form-item>
            <el-form-item :label="t('commandCenter.rules.fields.variant')"><el-input v-model="form.variant" :disabled="mutationBusy" /></el-form-item>
            <el-form-item :label="t('commandCenter.rules.fields.transport')" required>
              <el-select v-model="form.transport" :disabled="mutationBusy">
                <el-option label="SMS" value="sms" /><el-option label="USSD / USSI" value="ussd" />
                <el-option :label="t('commandCenter.rules.fields.transportUnsupported')" value="unsupported" />
              </el-select>
            </el-form-item>
            <el-form-item :label="t('commandCenter.rules.fields.responseMode')" required>
              <el-select v-model="form.response_mode" :disabled="mutationBusy">
                <el-option :label="t('commandCenter.rules.fields.responseSms')" value="sms" /><el-option :label="t('commandCenter.rules.fields.responseDirect')" value="direct" />
                <el-option :label="t('commandCenter.rules.fields.responseNone')" value="none" />
              </el-select>
            </el-form-item>
            <el-form-item :label="t('commandCenter.rules.fields.destination')"><el-input v-model="form.destination" :disabled="mutationBusy" /></el-form-item>
            <el-form-item :label="t('commandCenter.rules.fields.payload')"><el-input v-model="form.payload" :disabled="mutationBusy" /></el-form-item>
            <el-form-item :label="t('commandCenter.rules.fields.currency')"><el-input v-model="form.currency" :disabled="mutationBusy" placeholder="GBP" /></el-form-item>
            <el-form-item :label="t('commandCenter.rules.fields.costStatus')"><el-input v-model="form.cost_status" :disabled="mutationBusy" /></el-form-item>
          </div>
          <el-form-item :label="t('commandCenter.rules.fields.senders')" :required="form.response_mode === 'sms'" :error="sendersError">
            <el-input v-model="sendersText" type="textarea" :rows="2" :disabled="mutationBusy" />
          </el-form-item>
          <el-form-item :label="t('commandCenter.rules.fields.parser')"><el-input v-model="form.parser_pattern" type="textarea" :rows="2" :disabled="mutationBusy" /></el-form-item>
          <el-form-item :label="t('commandCenter.rules.fields.evidenceType')"><el-input v-model="form.evidence_type" :disabled="mutationBusy" /></el-form-item>
          <el-form-item :label="t('commandCenter.rules.fields.evidenceUrl')"><el-input v-model="form.evidence_url" :disabled="mutationBusy" /></el-form-item>
          <el-form-item :label="t('commandCenter.rules.fields.limitations')"><el-input v-model="limitationsText" type="textarea" :rows="2" :disabled="mutationBusy" /></el-form-item>
          <el-form-item :label="t('commandCenter.rules.fields.alternative')"><el-input v-model="form.alternative" type="textarea" :rows="2" :disabled="mutationBusy" /></el-form-item>
          <el-form-item><el-switch v-model="form.enabled" :disabled="mutationBusy" :active-text="t('commandCenter.rules.fields.enable')" /></el-form-item>
          <div class="form-actions">
            <el-button
              v-if="isCurrentOverride"
              type="warning"
              plain
              :loading="deletingId === form.id"
              :disabled="mutationBusy"
              @click="requestRestore(form.id, $event)"
            >
              {{ t('commandCenter.rules.restoreBuiltIn') }}
            </el-button>
            <el-button
              v-else-if="isExisting"
              type="danger"
              plain
              :loading="deletingId === form.id"
              :disabled="mutationBusy"
              @click="emit('delete', form.id)"
            >
              <el-icon v-if="deletingId !== form.id"><Delete24Regular /></el-icon>{{ t('common.delete') }}
            </el-button>
            <el-button type="primary" native-type="submit" :loading="saving" :disabled="mutationBusy">
              <el-icon v-if="!saving"><Save24Regular /></el-icon>{{ isExisting ? t('commandCenter.rules.saveChanges') : isBuiltInOverride ? t('commandCenter.rules.saveOverride') : t('commandCenter.rules.createRule') }}
            </el-button>
          </div>
        </el-form>
      </el-tab-pane>

      <el-tab-pane :label="t('commandCenter.rules.builtInTab', { count: loaded ? builtIn.length : '—' })" name="builtin">
        <div class="readonly-note">
          <strong>{{ t('commandCenter.rules.builtInTitle') }}</strong>
          <span>{{ t('commandCenter.rules.builtInHint') }}</span>
        </div>
        <div v-if="loading && !loaded" class="inventory-state">{{ t('commandCenter.rules.builtInLoading') }}</div>
        <div v-else-if="!loaded" class="inventory-state">{{ t('commandCenter.rules.builtInNotLoaded') }}</div>
        <div v-else-if="!builtIn.length" class="inventory-state">{{ t('commandCenter.rules.builtInEmpty') }}</div>
        <div v-else class="builtin-list">
          <article v-for="rule in builtIn" :key="rule.id" :class="{ overridden: isOverride(rule.id) }">
            <div>
              <span class="builtin-identity">
                <strong>{{ rule.operator }}</strong>
                <small v-if="isOverride(rule.id)">{{ t('commandCenter.rules.overriding') }}</small>
              </span>
              <code>{{ rule.mcc }}/{{ rule.mnc }}</code>
              <span class="builtin-actions">
                <el-button
                  text
                  :disabled="mutationBusy"
                  :data-builtin-rule-id="rule.id"
                  @click="startEditing(rule)"
                >
                  <el-icon><Edit24Regular /></el-icon>{{ isOverride(rule.id) ? t('commandCenter.rules.editOverride') : t('commandCenter.rules.overrideEdit') }}
                </el-button>
                <el-button
                  v-if="isOverride(rule.id)"
                  text
                  type="warning"
                  :loading="deletingId === rule.id"
                  :disabled="mutationBusy"
                  @click="requestRestore(rule.id, $event)"
                >
                  {{ t('commandCenter.rules.restoreShort') }}
                </el-button>
              </span>
            </div>
            <p v-if="rule.transport !== 'unsupported'">{{ rule.transport.toUpperCase() }} · {{ rule.destination || rule.payload }} · {{ rule.payload }}</p>
            <p v-else>{{ rule.alternative }}</p>
            <a v-if="rule.evidence_url" :href="rule.evidence_url" target="_blank" rel="noreferrer">{{ t('commandCenter.rules.evidence') }}</a>
          </article>
        </div>
      </el-tab-pane>
    </el-tabs>
  </el-drawer>
</template>

<style scoped>
:global(.command-rule-tray-scrim) { background: color-mix(in srgb, #000 54%, transparent); }
:global(.command-rule-drawer) { border-radius: var(--ui-radius-lg) 0 0 var(--ui-radius-lg); background: var(--ui-surface); }
:global(.command-rule-drawer .el-drawer__header) { min-height: 64px; margin: 0; padding: 10px 18px; border-bottom: 1px solid var(--ui-border); color: var(--ui-text); }
:global(.command-rule-drawer .el-drawer__title) { font-size: 18px; font-weight: 650; }
:global(.command-rule-drawer .el-drawer__body) { min-height: 0; padding: 0 18px 24px; overflow-y: auto; }
.source-banner { min-width: 0; margin-bottom: 12px; padding: 11px 0; border-bottom: 1px solid var(--ui-border); display: grid; grid-template-columns: auto minmax(0, 1fr) auto auto; align-items: center; gap: 10px; }
.rule-tabs :deep(.el-tabs__item) { min-height: 44px; }
:global(.command-rule-drawer .el-drawer__close-btn) { width: 44px; height: 44px; display: grid; place-items: center; }
.source-banner > .el-icon { color: var(--ui-primary); font-size: 20px; }
.source-banner strong, .source-banner span { display: block; }
.source-banner strong { color: var(--ui-text); font-size: var(--ui-font-body-sm); }
.source-banner span { margin-top: 2px; color: var(--ui-muted); font-size: var(--ui-font-body-sm); }
.source-summary { display: flex; gap: 6px; }
.source-summary small { padding: 4px 8px; border: 1px solid var(--ui-border); border-radius: var(--ui-radius-sm); color: var(--ui-text-muted); font-size: var(--ui-font-caption); white-space: nowrap; }
.source-banner :deep(.el-button) { min-height: 40px; color: var(--ui-primary); }
.source-error, .form-error { padding: 10px 12px; border: 1px solid color-mix(in srgb, var(--ui-danger) 38%, var(--ui-border)); background: color-mix(in srgb, var(--ui-danger) 7%, transparent); color: var(--ui-danger); font-size: var(--ui-font-body-sm); }
.source-error { margin-bottom: 12px; display: flex; align-items: center; justify-content: space-between; gap: 10px; }
.source-error :deep(.el-button) { color: var(--ui-danger); }
.restore-confirmation { position: sticky; top: 8px; z-index: 4; margin: 12px 0; padding: 12px; border: 1px solid color-mix(in srgb, var(--ui-warning) 48%, var(--ui-border)); border-radius: var(--ui-radius-md); background: var(--ui-surface-strong); box-shadow: var(--ui-shadow-md); display: grid; grid-template-columns: minmax(0, 1fr) auto auto; align-items: center; gap: 8px; }
.restore-confirmation strong, .restore-confirmation span { display: block; }
.restore-confirmation strong { color: var(--ui-text); font-size: var(--ui-font-body); }
.restore-confirmation span { margin-top: 3px; color: var(--ui-text-muted); font-size: var(--ui-font-body-sm); line-height: 1.45; }
.restore-confirmation :deep(.el-button) { min-height: 40px; margin: 0; }
.inventory-heading, .editor-heading { display: flex; align-items: center; justify-content: space-between; gap: 12px; }
.inventory-heading { padding: 4px 0 12px; }
.inventory-heading strong, .inventory-heading span { display: block; }
.inventory-heading strong { color: var(--ui-text); font-size: 13px; }
.inventory-heading span { margin-top: 3px; color: var(--ui-muted); font-size: var(--ui-font-body-sm); }
.inventory-heading :deep(.el-button) { min-height: 40px; }
.inventory-state { min-height: 88px; border-block: 1px solid var(--ui-border); color: var(--ui-muted); display: grid; place-items: center; font-size: var(--ui-font-caption); }
.custom-list { border-top: 1px solid var(--ui-border); }
.custom-list article { min-width: 0; min-height: 56px; border-bottom: 1px solid var(--ui-border); display: grid; grid-template-columns: minmax(0, 1fr) auto; align-items: center; transition: background-color 120ms ease; }
.custom-list article.selected { background: color-mix(in srgb, var(--ui-primary) 8%, transparent); box-shadow: inset 2px 0 var(--ui-primary); }
.rule-select { min-width: 0; min-height: 55px; padding: 8px 10px; border: 0; background: transparent; color: inherit; display: flex; align-items: center; justify-content: space-between; gap: 10px; text-align: left; cursor: pointer; }
.rule-select:disabled { cursor: not-allowed; opacity: .5; }
.rule-select > span { min-width: 0; }
.rule-select strong, .rule-select small { display: block; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.rule-select strong { color: var(--ui-text); font-size: var(--ui-font-body-sm); }
.rule-select small { margin-top: 3px; color: var(--ui-muted); font: var(--ui-font-body-sm) "v-mono", monospace; }
.rule-select em { padding: 3px 6px; border: 1px solid color-mix(in srgb, var(--ui-success) 42%, var(--ui-border)); border-radius: 999px; color: var(--ui-success); font-size: var(--ui-font-caption); font-style: normal; white-space: nowrap; }
.rule-select em.disabled { border-color: var(--ui-border); color: var(--ui-muted); }
.row-actions { padding-right: 3px; display: flex; }
.row-actions :deep(.el-button) { width: 40px; height: 40px; margin: 0; padding: 0; }
.editor-heading { margin-top: 22px; padding: 15px 0 11px; border-top: 1px solid var(--ui-border); }
.editor-heading span { color: var(--ui-primary); font: var(--ui-font-caption)/1.2 "v-mono", monospace; letter-spacing: .14em; }
.editor-heading h3 { margin: 4px 0 0; color: var(--ui-text); font-size: 15px; }
.form-grid { display: grid; grid-template-columns: 1fr 1fr; gap: 0 14px; }
.form-error { margin-bottom: 14px; }
.rule-form :deep(.el-form-item) { margin-bottom: 15px; }
.rule-form :deep(.el-select) { width: 100%; }
.rule-form :deep(.el-input__wrapper), .rule-form :deep(.el-button) { min-height: 44px; }
.form-actions { position: sticky; bottom: 0; z-index: 2; padding: 12px 0; display: flex; justify-content: flex-end; gap: 8px; background: var(--el-bg-color); border-top: 1px solid var(--ui-border); }
.readonly-note { padding: 12px 0 14px; border-bottom: 1px solid var(--ui-border); }
.readonly-note strong, .readonly-note span { display: block; }
.readonly-note strong { color: var(--ui-primary); font-size: var(--ui-font-body-sm); }
.readonly-note span { margin-top: 4px; color: var(--ui-muted); font-size: var(--ui-font-body-sm); line-height: 1.5; }
.builtin-list article { padding: 13px 2px; border-bottom: 1px solid var(--ui-border); }
.builtin-list article.overridden { background: color-mix(in srgb, var(--ui-warning) 6%, transparent); box-shadow: inset 2px 0 var(--ui-warning); }
.builtin-list article > div { display: grid; grid-template-columns: minmax(0, 1fr) auto auto; align-items: center; gap: 12px; }
.builtin-identity strong, .builtin-identity small { display: block; }
.builtin-identity small { margin-top: 3px; color: var(--ui-warning); font-size: var(--ui-font-caption); }
.builtin-actions { display: flex; align-items: center; }
.builtin-actions :deep(.el-button) { margin-left: 0; }
.builtin-list article :deep(.el-button) { min-height: 40px; color: var(--ui-primary); }
.builtin-list code, .builtin-list p { color: var(--ui-muted); font-size: var(--ui-font-body-sm); }
.builtin-list p { margin: 6px 0; line-height: 1.5; }
.builtin-list a { color: var(--ui-primary); font-size: var(--ui-font-body-sm); }
@media (max-width: 560px) {
  :global(.command-rule-drawer) { border-radius: 0; }
  .source-banner { grid-template-columns: auto minmax(0, 1fr) auto; }
  .source-summary { grid-column: 2 / -1; flex-wrap: wrap; }
  .source-banner :deep(.el-button), .inventory-heading :deep(.el-button), .source-error :deep(.el-button), .row-actions :deep(.el-button) { min-height: 44px; }
  .restore-confirmation { grid-template-columns: 1fr 1fr; }
  .restore-confirmation > div { grid-column: 1 / -1; }
  .restore-confirmation :deep(.el-button) { min-height: 44px; }
  .form-grid { grid-template-columns: 1fr; }
  .inventory-heading { align-items: flex-start; }
  .inventory-heading span { max-width: 210px; }
  .rule-select { min-height: 60px; padding-inline: 8px; }
  .row-actions :deep(.el-button) { width: 44px; height: 44px; }
  .builtin-list article > div { grid-template-columns: minmax(0, 1fr) auto; }
  .builtin-actions { grid-column: 1 / -1; justify-self: start; flex-wrap: wrap; }
  .builtin-list article :deep(.el-button) { min-height: 44px; }
}
@media (prefers-reduced-motion: reduce) { .custom-list article { transition: none; } }
</style>
