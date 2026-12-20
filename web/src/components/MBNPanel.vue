<script setup lang="ts">
import { intlLocale, t } from '../i18n'
import { computed, ref, toRef, watch } from 'vue'
import { ElMessageBox } from 'element-plus'
import { ArrowSync24Regular, Document24Regular } from '@vicons/fluent'
import { useMBN } from '../composables/useMBN'
import { mbnStatusLabel, mbnStageLabel, mbnKindLabel, type MBNProfile } from '../services/mbn'
import MBNFileLibrary from './MBNFileLibrary.vue'
import MBNPolicyEditor from './MBNPolicyEditor.vue'

const props = defineProps<{ deviceId: string }>()
const { snapshot, operations, assets, error, loading, submitting, active, inspect, refreshJobs, refreshFiles, start, cancel, bindCurrent, report } = useMBN(toRef(props, 'deviceId'))
const selected = ref(''), auto = ref(false), candidates = ref<string[]>([]), goal = ref('registration'), target = ref('')
const recovery = ref(180), registration = ref(120), stability = ref(30), page = ref(1)
const probeURL = ref(''), allowData = ref(false), allowNativeIMS = ref(false)
const blocked = computed(() => !!active.value || submitting.value || loading.value)
const current = computed(() => snapshot.value?.profiles.find(item => item.activated)?.name || t('esimOps.mbnPanel.unconfirmed'))
const history = computed(() => operations.value.slice((page.value - 1) * 8, page.value * 8))
watch(() => props.deviceId, () => { selected.value = ''; candidates.value = []; page.value = 1 })
async function remove(profile: MBNProfile) {
  if (blocked.value) return
  const original = snapshot.value, id = props.deviceId, replacement = selected.value
  try {
    const result = await ElMessageBox.prompt(t('esimOps.mbnPanel.removeFromTheModemThis', { name: profile.name }), t('esimOps.mbnPanel.deleteModemProfile'), { inputValidator: value => value === profile.name || t('esimOps.mbnPanel.enterTheFullProfileName'), confirmButtonText: t('esimOps.mbnPanel.confirmDeletion'), cancelButtonText: t('common.cancel'), type: 'warning' })
    if (props.deviceId !== id || snapshot.value !== original) return
    await start({ kind: 'delete', profile: profile.name, confirm_name: result.value, accept_no_backup: true, replacement }, t('esimOps.mbnPanel.theOperationHistoryStoresThe'))
  } catch (err) { if (err !== 'cancel' && err !== 'close') report(err) }
}
function move(index: number, delta: number) {
  const next = [...candidates.value], other = index + delta
  if (other < 0 || other >= next.length) return
  ;[next[index], next[other]] = [next[other]!, next[index]!]; candidates.value = next
}
</script>

<template>
  <section class="mbn-panel" :aria-label="t('esimOps.mbnPanel.carrierConfigurationMbn')">
    <header class="mbn-panel-header"><p>{{ t('esimOps.mbnPanel.mbnControlsModemRegistrationAnd') }}</p><el-button :loading="loading" :disabled="!!active" @click="inspect()"><el-icon><ArrowSync24Regular /></el-icon>{{ snapshot ? t('esimOps.mbnPanel.refreshProfiles') : t('esimOps.mbnPanel.readProfiles') }}</el-button></header>
    <el-alert v-if="error" :title="error" type="error" show-icon :closable="false" />
    <el-alert v-if="active" :title="`${mbnStatusLabel(active.status)} · ${mbnStageLabel(active.stage)}`" type="info" :closable="false"><p>{{ t('esimOps.mbnPanel.theOperationContinuesAfterYou') }}</p><el-button :disabled="active.cancel_requested" @click="cancel">{{ active.cancel_requested ? t('esimOps.mbnPanel.cancelling') : t('esimOps.mbnPanel.cancelOperation') }}</el-button></el-alert>
    <div v-if="!snapshot" class="mbn-empty"><el-icon aria-hidden="true"><Document24Regular /></el-icon><div><strong>{{ t('esimOps.mbnPanel.profilesNotLoaded') }}</strong><p>{{ t('esimOps.mbnPanel.selectReadProfilesToView') }}</p></div></div>
    <template v-if="snapshot">
      <div class="mbn-summary">
        <div class="mbn-summary-current"><span>{{ t('esimOps.mbnPanel.activeProfile') }}</span><strong>{{ current }}</strong></div>
        <div><span>{{ t('esimOps.mbnPanel.modemAndFirmware') }}</span><strong>{{ snapshot.owner.model }}</strong><small>{{ snapshot.owner.firmware }}</small></div>
        <div><span>{{ t('esimOps.mbnPanel.modemAutoSelection') }}</span><strong>{{ snapshot.autosel ? t('esimOps.mbnPanel.enabled') : t('esimOps.mbnPanel.disabled') }}</strong><small>AutoSel</small></div>
      </div>
      <el-tabs>
        <el-tab-pane :label="t('esimOps.mbnPanel.modemProfiles')">
          <el-form label-position="top" class="mbn-controls" :disabled="blocked">
            <el-form-item :label="t('esimOps.mbnPanel.profileToUse')"><el-select v-model="selected" filterable :placeholder="t('esimOps.mbnPanel.selectAnMbnProfile')"><el-option v-for="p in snapshot.profiles" :key="p.name" :label="p.name" :value="p.name" /></el-select><p class="mbn-field-hint">{{ t('esimOps.mbnPanel.selectAReplacementHereBefore') }}</p></el-form-item>
            <el-form-item :label="t('esimOps.mbnPanel.autoSelectionAutoSel')"><el-switch v-model="auto" /><span>{{ t('esimOps.mbnPanel.theModemSelectsAnMbn') }}</span></el-form-item>
            <el-button type="primary" :disabled="!snapshot.capabilities.autosel || (!auto && (!selected || !snapshot.capabilities.select))" :loading="submitting" @click="start({ kind: 'apply', profile: selected, autosel: auto }, t('esimOps.mbnPanel.applyingTheProfileRestartsThe'))">{{ t('esimOps.mbnPanel.applyAndRestart') }}</el-button>
          </el-form>
          <div class="mbn-list-heading"><h4>{{ t('esimOps.mbnPanel.profilesOnModem') }}</h4><span>{{ snapshot.profiles.length }} {{ t('esimOps.mbnPanel.profiles') }}</span></div>
          <ul class="mbn-profiles"><li v-for="p in snapshot.profiles" :key="p.name"><div><strong>{{ p.name }}</strong><small>{{ t('esimOps.mbnPanel.version') }} {{ p.version || t('esimOps.mbnPanel.unknown') }} {{ t('esimOps.mbnPanel.date') }} {{ p.date || t('esimOps.mbnPanel.unknown') }}</small><div class="mbn-profile-status"><span v-if="p.activated" class="is-current">{{ t('esimOps.mbnPanel.inUse') }}</span><span v-if="p.selected">{{ t('esimOps.mbnPanel.selected') }}</span><span v-if="!p.selected && !p.activated">{{ t('esimOps.mbnPanel.inactive') }}</span></div></div><el-button type="danger" plain :disabled="blocked || !snapshot.capabilities.delete" @click="remove(p)">{{ t('common.delete') }}</el-button></li></ul>
        </el-tab-pane>
        <el-tab-pane :label="t('esimOps.mbnPanel.fileLibrary')"><MBNFileLibrary :assets="assets" :blocked="blocked" :can-import="snapshot.capabilities.add" @refresh="refreshFiles" @error="report" @import="id => start({ kind: 'import', asset_id: id, accept_unknown_compatibility: true }, t('esimOps.mbnPanel.verifyThatTheFileMatches'))" /></el-tab-pane>
        <el-tab-pane :label="t('esimOps.mbnPanel.simBinding')"><MBNPolicyEditor :device-id="deviceId" :snapshot="snapshot" :assets="assets" :blocked="blocked" @error="report" /><el-button :disabled="blocked" @click="bindCurrent">{{ t('esimOps.mbnPanel.bindCurrentProfileToThis') }}</el-button></el-tab-pane>
        <el-tab-pane :label="t('esimOps.mbnPanel.automaticTrial')">
          <p>{{ t('esimOps.mbnPanel.triesTheSelectedProfilesIn') }}</p>
          <el-form label-position="top" :disabled="blocked">
            <el-form-item :label="t('esimOps.mbnPanel.profilesToTestInSelection')"><el-checkbox-group v-model="candidates"><el-checkbox v-for="p in snapshot.profiles" :key="p.name" :value="p.name">{{ p.name }}</el-checkbox></el-checkbox-group></el-form-item>
            <ol class="mbn-order"><li v-for="(name, index) in candidates" :key="name"><span>{{ name }}</span><el-button :disabled="index === 0" @click="move(index, -1)">{{ t('esimOps.mbnPanel.moveUp') }}</el-button><el-button :disabled="index === candidates.length - 1" @click="move(index, 1)">{{ t('esimOps.mbnPanel.moveDown') }}</el-button></li></ol>
            <el-form-item :label="t('esimOps.mbnPanel.testGoal')"><el-select v-model="goal"><el-option :label="t('esimOps.mbnPanel.stableNetworkRegistration')" value="registration" /><el-option :label="t('esimOps.mbnPanel.dataConnectionAndWebAccess')" value="data" /><el-option :label="t('esimOps.mbnPanel.nativeImsRegistrationRequiresVoLTE')" value="ims" /></el-select></el-form-item>
            <template v-if="goal === 'data'"><el-form-item :label="t('esimOps.mbnPanel.testUrlAccessedUsingThis')"><el-input v-model="probeURL" placeholder="https://…" /></el-form-item><el-checkbox v-model="allowData">{{ t('esimOps.mbnPanel.allowTheTestToUse') }}</el-checkbox></template>
            <el-checkbox v-if="goal === 'ims'" v-model="allowNativeIMS">{{ t('esimOps.mbnPanel.allowTestingNativeImsRegistration') }}</el-checkbox>
            <el-form-item :label="t('esimOps.mbnPanel.restrictToPlmnOptionalE')"><el-input v-model="target" /></el-form-item>
            <div class="mbn-times"><el-form-item :label="t('esimOps.mbnPanel.modemRecoverySeconds')"><el-input-number v-model="recovery" :min="1" /></el-form-item><el-form-item :label="t('esimOps.mbnPanel.registrationTimeoutSeconds')"><el-input-number v-model="registration" :min="1" /></el-form-item><el-form-item :label="t('esimOps.mbnPanel.requiredStablePeriodSeconds')"><el-input-number v-model="stability" :min="1" /></el-form-item></div>
            <el-button type="primary" :disabled="!candidates.length || (goal === 'data' && (!allowData || !probeURL)) || (goal === 'ims' && !allowNativeIMS)" @click="start({ kind: 'trial', candidates, goal, target_plmn: target, recovery_seconds: recovery, registration_seconds: registration, stability_seconds: stability, probe_url: probeURL, allow_data: allowData, allow_native_ims: allowNativeIMS }, t('esimOps.mbnPanel.theTestSwitchesProfilesOne'))">{{ t('esimOps.mbnPanel.startTrial') }}</el-button>
          </el-form>
        </el-tab-pane>
      </el-tabs>
    </template>
    <section class="mbn-history"><header><h4>{{ t('esimOps.mbnPanel.operationHistory') }}</h4><el-button @click="refreshJobs()">{{ t('esimOps.mbnPanel.refreshHistory') }}</el-button></header><p v-if="!operations.length">{{ t('esimOps.mbnPanel.noOperationsYet') }}</p><article v-for="op in history" :key="op.id"><header><strong>{{ mbnKindLabel(op.request.kind) }} · {{ mbnStatusLabel(op.status) }}</strong><time>{{ new Date(op.created_at).toLocaleString(intlLocale()) }}</time></header><p>{{ mbnStageLabel(op.stage) }}</p><p v-if="op.error" role="alert" class="mbn-error">{{ op.error }}</p><p v-if="op.warning">{{ op.warning }}</p><ul v-if="op.results?.length"><li v-for="result in op.results" :key="result.profile">{{ result.profile }}：{{ result.passed ? t('esimOps.mbnPanel.goalMet') : result.error }} {{ result.plmn }}</li></ul><el-button v-if="op.original?.profiles?.length && !['queued', 'running', 'cancelling'].includes(op.status)" :disabled="blocked" @click="start({ kind: 'restore', restore_operation: op.id }, t('esimOps.mbnPanel.restoreTheMbnAndAutoSel'))">{{ t('esimOps.mbnPanel.restorePreOperationSettings') }}</el-button></article><el-pagination v-if="operations.length > 8" v-model:current-page="page" :page-size="8" :total="operations.length" layout="prev, pager, next" /></section>
  </section>
</template>

<style scoped>
.mbn-panel { display: grid; grid-template-columns: minmax(0, 1fr); gap: 22px; color: var(--ui-text); min-width: 0; }
header { display: flex; gap: 12px; flex-wrap: wrap; align-items: center; justify-content: space-between; }
h4, p { margin: 0; } h4 { font-size: var(--ui-font-body); font-weight: 650; } p { line-height: 1.6; color: var(--ui-text-muted); }
.mbn-panel-header > p { flex: 1; min-width: 200px; max-width: 60ch; font-size: var(--ui-font-body-sm); }
.mbn-panel-header :deep(.el-icon) { margin-right: 6px; }
.mbn-empty { display: flex; align-items: center; gap: 12px; padding: 16px; border: 1px solid var(--ui-border); border-radius: var(--ui-radius-md); background: var(--ui-surface-muted); }
.mbn-empty > .el-icon { font-size: 24px; color: var(--ui-text-muted); }
.mbn-empty strong { font-size: var(--ui-font-body-sm); }
.mbn-empty p { margin-top: 4px; font-size: var(--ui-font-body-sm); }
.mbn-summary { display: grid; grid-template-columns: minmax(0, 1.5fr) minmax(0, 1fr) minmax(0, .6fr); border: 1px solid var(--ui-border); border-radius: var(--ui-radius-md); background: var(--ui-surface-muted); overflow-wrap: anywhere; }
.mbn-summary > div { display: grid; align-content: start; gap: 6px; padding: 16px; min-width: 0; }
.mbn-summary > div + div { border-left: 1px solid var(--ui-border); }
.mbn-summary span { font-size: var(--ui-font-caption); color: var(--ui-text-muted); }
.mbn-summary strong { font-size: var(--ui-font-body-sm); font-weight: 650; }
.mbn-controls { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 0 22px; margin: 0 0 26px; }
.mbn-controls > .el-button { grid-column: 1 / -1; justify-self: start; }
.mbn-controls span { margin-left: 12px; color: var(--ui-text-muted); font-size: var(--ui-font-body-sm); }
.mbn-field-hint { margin-top: 6px; font-size: 12px; }
.mbn-list-heading { display: flex; align-items: center; justify-content: space-between; gap: 12px; }
.mbn-list-heading span { font-size: var(--ui-font-caption); color: var(--ui-text-muted); }
.mbn-profiles, .mbn-order { padding: 0; list-style: none; } .mbn-profiles li, .mbn-order li { display: flex; align-items: center; gap: 12px; padding: 16px 0; border-bottom: 1px solid var(--ui-border-muted); }
.mbn-profiles { margin: 12px 0 0; }
.mbn-profiles li:last-child { border-bottom: 0; }
.mbn-profiles li > div { display: grid; gap: 6px; flex: 1; overflow-wrap: anywhere; min-width: 0; } small { font-size: var(--ui-font-caption); color: var(--ui-text-muted); }
.mbn-profiles strong { font-size: var(--ui-font-body-sm); font-weight: 650; }
.mbn-profile-status { display: flex; flex-wrap: wrap; gap: 6px; }
.mbn-profile-status span { font-size: var(--ui-font-caption); color: var(--ui-text-muted); }
.mbn-profile-status span + span::before { content: '·'; margin-right: 6px; color: var(--ui-text-muted); }
.mbn-profile-status .is-current { color: var(--ui-success); }
.mbn-order li span { flex: 1; overflow-wrap: anywhere; } .mbn-times { display: flex; gap: 16px; flex-wrap: wrap; }
.mbn-history { display: grid; grid-template-columns: minmax(0, 1fr); gap: 12px; padding-top: 22px; border-top: 1px solid var(--ui-border); } article { display: grid; gap: 8px; padding: 16px; border: 1px solid var(--ui-border); border-radius: var(--ui-radius-md); overflow-wrap: anywhere; }
.mbn-error { color: var(--ui-danger); } time { font-size: var(--ui-font-caption); color: var(--ui-text-muted); }
:deep(.el-form-item__label) { height: auto; margin-bottom: 6px; padding: 0; color: var(--ui-text-muted); font: 700 var(--ui-font-caption) "v-mono", ui-monospace, monospace; line-height: 1.5; letter-spacing: .08em; }
:deep(.el-form-item__content) { min-width: 0; }
:deep(.el-button) { min-height: 44px; margin-left: 0; } :deep(.el-checkbox) { height: auto; min-height: 44px; max-width: 100%; } :deep(.el-checkbox__label) { white-space: normal; overflow-wrap: anywhere; }
:deep(.el-tabs__item.is-active) { color: var(--ui-text); font-weight: 650; }
:deep(.el-tabs) { min-width: 0; }
:deep(.el-tabs__active-bar) { background-color: var(--ui-accent); }
:deep(.el-tab-pane > .el-form) { margin-top: 16px; }
@media (max-width: 600px) {
  .mbn-summary { grid-template-columns: minmax(0, 1fr) minmax(0, 1fr); }
  .mbn-summary-current { grid-column: 1 / -1; }
  .mbn-summary > div:nth-child(2) { border-left: 0; }
  .mbn-summary > div:not(:first-child) { border-top: 1px solid var(--ui-border); }
  .mbn-empty { padding: 16px; align-items: flex-start; }
  .mbn-panel-header { flex-direction: column; align-items: stretch; }
  .mbn-panel-header > p { min-width: 0; }
  .mbn-controls { grid-template-columns: minmax(0, 1fr); }
  .mbn-times { display: grid; grid-template-columns: minmax(0, 1fr); gap: 0; }
  .mbn-times :deep(.el-input-number) { width: 100%; }
  :deep(.el-tabs__nav) { display: flex; width: 100%; }
  :deep(.el-tabs__item) { flex: 1; min-width: 0; height: 44px; padding: 0 6px; font-size: 13px; }
  :deep(.el-form-item__content > .el-button) { width: 100%; }
}
</style>
