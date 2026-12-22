<script setup lang="ts">
import { intlLocale, t } from '../i18n'
import { ref } from 'vue'
import { ElMessageBox } from 'element-plus'
import { ArrowUpload24Regular, Document24Regular } from '@vicons/fluent'
import { mbnService, type MBNAsset } from '../services/mbn'
const props = defineProps<{ assets: MBNAsset[]; blocked: boolean; canImport: boolean }>()
const emit = defineEmits<{ refresh: []; error: [unknown]; import: [string] }>()
const uploading = ref(false), model = ref(''), firmware = ref(''), source = ref('')
const fileInput = ref<HTMLInputElement | null>(null)
const fileName = ref(''), fileSaved = ref(false)
async function upload(event: Event) {
  const input = event.target as HTMLInputElement, file = input.files?.[0]
  if (!file || props.blocked || uploading.value) return
  fileName.value = file.name
  fileSaved.value = false
  uploading.value = true
  try { await mbnService.upload(file, { model: model.value, firmware: firmware.value, source: source.value }); fileSaved.value = true; emit('refresh') }
  catch (err) { emit('error', err) }
  finally { uploading.value = false; input.value = '' }
}
async function download(asset: MBNAsset) {
  try {
    const blob = await mbnService.download(asset.id), url = URL.createObjectURL(blob)
    const link = document.createElement('a'); link.href = url; link.download = asset.name; link.click()
    setTimeout(() => URL.revokeObjectURL(url), 1000)
  } catch (err) { emit('error', err) }
}
async function remove(asset: MBNAsset) {
  try {
    await ElMessageBox.confirm(t('esimOps.mbnFileLibrary.deleteThisOnlyRemovesThe', { name: asset.name }), t('esimOps.mbnFileLibrary.deleteFile'), { type: 'warning' })
    await mbnService.deleteFile(asset.id); emit('refresh')
  } catch (err) { if (err !== 'cancel' && err !== 'close') emit('error', err) }
}
</script>
<template>
  <div class="mbn-files">
    <p class="mbn-file-note">{{ t('esimOps.mbnFileLibrary.uploadingOnlyStoresTheFile') }}</p>
    <el-form label-position="top" class="mbn-file-form" :disabled="blocked || uploading">
      <el-form-item :label="t('esimOps.mbnFileLibrary.supportedModelOptional')"><el-input v-model="model" :placeholder="t('esimOps.mbnFileLibrary.forExampleEc20F')" /></el-form-item>
      <el-form-item :label="t('esimOps.mbnFileLibrary.supportedFirmwareOptional')"><el-input v-model="firmware" :placeholder="t('esimOps.mbnFileLibrary.firmwareVersionSupportedByThis')" /></el-form-item>
      <el-form-item :label="t('esimOps.mbnFileLibrary.fileSource')" class="mbn-source-field"><el-input v-model="source" :placeholder="t('esimOps.mbnFileLibrary.downloadUrlOrProvider')" /></el-form-item>
      <div class="mbn-upload">
        <el-icon class="mbn-upload-icon" aria-hidden="true"><ArrowUpload24Regular /></el-icon>
        <div class="mbn-upload-copy">
          <strong>{{ t('esimOps.mbnFileLibrary.uploadMbnFile') }}</strong>
          <p>{{ t('esimOps.mbnFileLibrary.chooseAnMbnFileIts') }}</p>
          <span v-if="fileName" class="mbn-selected-file" aria-live="polite">{{ uploading ? t('esimOps.mbnFileLibrary.uploading2') : fileSaved ? t('esimOps.mbnFileLibrary.saved') : t('esimOps.mbnFileLibrary.lastSelected') }}{{ fileName }}</span>
        </div>
        <el-button :loading="uploading" :disabled="blocked || uploading" @click="fileInput?.click()">{{ uploading ? t('esimOps.mbnFileLibrary.uploading') : t('esimOps.mbnFileLibrary.chooseFile') }}</el-button>
        <input ref="fileInput" class="mbn-file-input" type="file" accept=".mbn" :disabled="blocked || uploading" @change="upload" />
      </div>
    </el-form>
    <p class="mbn-file-hint">{{ t('esimOps.mbnFileLibrary.verifyThatTheModelAnd') }}</p>
    <div v-if="!assets.length" class="mbn-files-empty"><el-icon aria-hidden="true"><Document24Regular /></el-icon><strong>{{ t('esimOps.mbnFileLibrary.noFiles') }}</strong><p>{{ t('esimOps.mbnFileLibrary.selectChooseFileToUpload') }}</p></div>
    <article v-for="asset in assets" :key="asset.id"><strong>{{ asset.name }}</strong><span>{{ asset.size.toLocaleString(intlLocale()) }} {{ t('esimOps.mbnFileLibrary.bytes') }} {{ asset.model || t('esimOps.mbnFileLibrary.modelNotSpecified') }} · {{ asset.firmware || t('esimOps.mbnFileLibrary.firmwareNotSpecified') }}</span><small>SHA-256：{{ asset.sha256 }}</small><span>{{ t('esimOps.mbnFileLibrary.source') }}{{ asset.source || t('esimOps.mbnFileLibrary.notProvided') }}</span><div class="mbn-file-actions"><el-button @click="download(asset)">{{ t('esimOps.mbnFileLibrary.downloadOriginalFile') }}</el-button><el-button :disabled="blocked || !canImport" @click="emit('import', asset.id)">{{ t('esimOps.mbnFileLibrary.importToModem') }}</el-button><el-button type="danger" plain :disabled="blocked" @click="remove(asset)">{{ t('esimOps.mbnFileLibrary.deleteFile') }}</el-button></div></article>
  </div>
</template>
<style scoped>
.mbn-files, article { display: grid; gap: 16px; min-width: 0; }
p { margin: 0; line-height: 1.6; color: var(--ui-text-muted); }
.mbn-file-note { font-size: 13px; max-width: 70ch; }
.mbn-file-form { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 0 16px; }
.mbn-source-field, .mbn-upload { grid-column: 1 / -1; }
.mbn-upload { display: flex; align-items: center; gap: 12px; padding: 16px; border: 1px solid var(--ui-border); border-radius: var(--ui-radius-md); background: var(--ui-surface-muted); }
.mbn-upload-icon { width: 24px; height: 24px; flex-shrink: 0; color: var(--ui-text-muted); font-size: 24px; }
.mbn-upload-copy { flex: 1; min-width: 0; }
.mbn-upload-copy strong { font-size: var(--ui-font-body-sm); font-weight: 650; }
.mbn-upload-copy p { margin-top: 4px; font-size: var(--ui-font-body-sm); }
.mbn-selected-file { display: block; margin-top: 8px; font-size: 12px; overflow-wrap: anywhere; color: var(--ui-text); }
.mbn-file-input { display: none; }
.mbn-file-hint { font-size: 12px; }
.mbn-files-empty { display: grid; justify-items: center; gap: 8px; padding: 24px 16px; border-radius: var(--ui-radius-md); background: var(--ui-surface-muted); text-align: center; }
.mbn-files-empty .el-icon { color: var(--ui-text-muted); font-size: 24px; }
.mbn-files-empty strong { font-size: var(--ui-font-body-sm); font-weight: 650; }
.mbn-files-empty p { max-width: 42ch; font-size: 13px; }
article { padding: 16px; border: 1px solid var(--ui-border); border-radius: var(--ui-radius-md); overflow-wrap: anywhere; }
.mbn-file-actions { display: flex; gap: 8px; flex-wrap: wrap; }
small { font-size: 13px; color: var(--ui-text-muted); }
:deep(.el-button) { min-height: 44px; margin-left: 0; }
@media (max-width: 600px) {
  .mbn-file-form { grid-template-columns: minmax(0, 1fr); }
  .mbn-upload { display: grid; grid-template-columns: 24px minmax(0, 1fr); gap: 12px; }
  .mbn-upload > .el-button { grid-column: 1 / -1; }
  .mbn-file-actions .el-button { flex: 1 1 120px; }
}
</style>
