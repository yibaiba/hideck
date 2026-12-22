<script setup lang="ts">
import { ref } from 'vue'
import { ElMessage } from 'element-plus'
import { t } from '../../i18n'
import {
  defaultPhoneAudio, maxGainDB, microphoneOptions, readPhoneAudio, savePhoneAudio, type PhoneAudio
} from '../../services/phone-audio'

const open = ref(false)
const draft = ref<PhoneAudio>({ ...defaultPhoneAudio })
const gains = ['micGainDB', 'speakerGainDB'] as const
const error = ref('')

function show() {
  open.value = true
  error.value = ''
  try { draft.value = readPhoneAudio(window.localStorage) }
  catch (cause) {
    draft.value = { ...defaultPhoneAudio }
    error.value = cause instanceof Error ? cause.message : t('calls.audio.invalid')
  }
}

function save() {
  try { savePhoneAudio(window.localStorage, draft.value) }
  catch {
    error.value = t('calls.audio.saveError')
    return
  }
  open.value = false
  ElMessage.success(t('calls.audio.saved'))
}

function decibels(value: number) {
  return `${value > 0 ? '+' : ''}${value} dB`
}
</script>

<template>
  <el-button plain @click="show">{{ t('calls.audio.title') }}</el-button>
  <el-dialog v-model="open" append-to-body width="min(460px, 94vw)" :title="t('calls.audio.title')">
    <div class="audio-settings">
      <p v-if="error" role="alert">{{ error }}</p>
      <div class="setting">
        <strong>{{ t('calls.audio.wideband') }}</strong>
        <el-switch v-model="draft.wideband" :aria-label="t('calls.audio.wideband')" />
      </div>
      <p>{{ draft.wideband ? t('calls.audio.opus') : t('calls.audio.pcmu') }}</p>
      <div class="processing">
        <div v-for="key in microphoneOptions" :key="key" class="setting">
          <span>{{ t(`calls.audio.${key}`) }}</span>
          <el-switch v-model="draft[key]" :aria-label="t(`calls.audio.${key}`)" />
        </div>
      </div>
      <div v-for="key in gains" :key="key">
        <div class="setting">
          <span>{{ t(`calls.audio.${key}`) }}</span>
          <output>{{ decibels(draft[key]) }}</output>
        </div>
        <el-slider v-model="draft[key]" :min="-maxGainDB" :max="maxGainDB"
          :format-tooltip="decibels" :aria-label="t(`calls.audio.${key}`)" />
      </div>
      <p>{{ t('calls.audio.hint') }}</p>
    </div>
    <template #footer>
      <div class="buttons">
        <el-button text @click="draft = { ...defaultPhoneAudio }">{{ t('calls.audio.reset') }}</el-button>
        <el-button type="primary" @click="save">{{ t('calls.audio.save') }}</el-button>
      </div>
    </template>
  </el-dialog>
</template>

<style scoped>
.audio-settings { display: grid; gap: 12px; padding: 0 6px; color: var(--ui-text); }
.setting, .buttons { display: flex; align-items: center; justify-content: space-between; gap: 12px; }
.processing { border-block: 1px solid var(--el-border-color-light); padding-block: 10px; }
.processing .setting { min-height: 38px; }
p { margin: 0; color: var(--el-text-color-secondary); font-size: 13px; line-height: 1.6; }
[role="alert"] { color: var(--el-color-danger); }
output { font-variant-numeric: tabular-nums; font-weight: 600; }
</style>
