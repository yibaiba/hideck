<script setup lang="ts">
import { t } from '../../i18n'
import { reactive, ref, watch } from 'vue'
import type { DeviceMgmtListItem } from '../../types/api'
import type { BalanceQuery, ManualBalanceInput } from '../../types/commands'
import { prepareManualBalanceInput } from '../../utils/manualBalance'

const props = defineProps<{
  modelValue: boolean
  device?: DeviceMgmtListItem
  existing?: BalanceQuery
  saving: boolean
  clearing: boolean
}>()

const emit = defineEmits<{
  'update:modelValue': [value: boolean]
  save: [input: ManualBalanceInput]
  clear: []
}>()

const form = reactive({ amount: '', currency: '' })
const error = ref('')

watch(
  () => [props.modelValue, props.existing?.updated_at] as const,
  ([open]) => {
    if (!open) return
    form.amount = props.existing?.amount || ''
    form.currency = props.existing?.currency || ''
    error.value = ''
  }
)

function submit() {
  try {
    const input = prepareManualBalanceInput(form.amount, form.currency)
    error.value = ''
    emit('save', input)
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : t('commandCenter.manualBalance.formatInvalid')
  }
}
</script>

<template>
  <el-dialog
    :model-value="modelValue"
    :title="t('commandCenter.manualBalance.title')"
    width="min(440px, 92vw)"
    append-to-body
    :close-on-click-modal="!saving && !clearing"
    @update:model-value="emit('update:modelValue', $event)"
  >
    <div class="manual-balance-context">
      <strong>{{ device?.name || device?.id || t('commandCenter.manualBalance.noDevice') }}</strong>
      <span>{{ existing ? t('commandCenter.manualBalance.existingHint') : t('commandCenter.manualBalance.newHint') }}</span>
    </div>
    <el-form label-position="top" @submit.prevent="submit">
      <div v-if="error" class="manual-balance-error" role="alert">{{ error }}</div>
      <el-form-item :label="t('commandCenter.manualBalance.amount')" required>
        <el-input v-model="form.amount" inputmode="decimal" :placeholder="t('commandCenter.manualBalance.amountPlaceholder')" :disabled="saving || clearing" />
      </el-form-item>
      <el-form-item :label="t('commandCenter.manualBalance.currency')">
        <el-input v-model="form.currency" maxlength="12" :placeholder="t('commandCenter.manualBalance.currencyPlaceholder')" :disabled="saving || clearing" />
      </el-form-item>
      <p>{{ t('commandCenter.manualBalance.sourceNote') }}</p>
    </el-form>
    <template #footer>
      <div class="manual-balance-actions">
        <el-button v-if="existing" type="danger" plain :loading="clearing" :disabled="saving" @click="emit('clear')">
          {{ t('commandCenter.manualBalance.clear') }}
        </el-button>
        <span />
        <el-button :disabled="saving || clearing" @click="emit('update:modelValue', false)">{{ t('common.cancel') }}</el-button>
        <el-button type="primary" :loading="saving" :disabled="clearing" @click="submit">{{ t('commandCenter.manualBalance.save') }}</el-button>
      </div>
    </template>
  </el-dialog>
</template>

<style scoped>
.manual-balance-context { margin-bottom: 16px; padding: 12px; border: 1px solid var(--ui-border); border-radius: var(--ui-radius-lg); background: var(--ui-surface-muted); }
.manual-balance-context strong, .manual-balance-context span { display: block; }
.manual-balance-context strong { color: var(--ui-text); font-size: var(--ui-font-body); }
.manual-balance-context span, p { margin: 4px 0 0; color: var(--ui-text-muted); font-size: var(--ui-font-body-sm); line-height: 1.5; }
.manual-balance-error { margin-bottom: 12px; padding: 9px 11px; border: 1px solid color-mix(in srgb, var(--ui-danger) 38%, var(--ui-border)); color: var(--ui-danger); font-size: var(--ui-font-body-sm); }
.manual-balance-actions { width: 100%; display: grid; grid-template-columns: auto 1fr auto auto; gap: 8px; }
.manual-balance-actions :deep(.el-button) { min-height: 42px; margin: 0; }
@media (max-width: 520px) {
  .manual-balance-actions { grid-template-columns: 1fr 1fr; }
  .manual-balance-actions > span { display: none; }
  .manual-balance-actions :deep(.el-button) { min-height: 44px; }
}
</style>
