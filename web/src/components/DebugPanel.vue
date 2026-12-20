<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { debugCollector } from '../debug/collector'
import { copyToClipboard } from '../utils/clipboard'
import { deviceNow, formatDeviceDateTime } from '../utils/deviceTime'
import { t } from '../i18n'

const props = defineProps<{
  modelValue: boolean
}>()

const emit = defineEmits<{
  (e: 'update:modelValue', v: boolean): void
}>()

const open = computed({
  get: () => props.modelValue,
  set: (v: boolean) => emit('update:modelValue', v)
})

const currentHref = computed(() => {
  return typeof window !== 'undefined' ? window.location.href : ''
})

const autoOpen = ref(false)

onMounted(() => {
  autoOpen.value = localStorage.getItem('debug_panel_auto_open') === '1'
})

watch(
  () => autoOpen.value,
  (v) => {
    localStorage.setItem('debug_panel_auto_open', v ? '1' : '0')
  }
)

function fmtTs(ts: number) {
  return formatDeviceDateTime(ts, { clientClock: true })
}

async function copySnapshot() {
  await copyToClipboard(JSON.stringify(debugCollector.sanitizedSnapshot(), null, 2), t('shell.debug.copied'))
}

function downloadSnapshot() {
  try {
    const stamp = formatDeviceDateTime(deviceNow()).replaceAll('-', '').replace(' ', '-').replaceAll(':', '')
    const blob = new Blob([JSON.stringify(debugCollector.sanitizedSnapshot(), null, 2)], { type: 'application/json;charset=utf-8' })
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = `debug-${stamp}.json`
    document.body.appendChild(a)
    a.click()
    a.remove()
    URL.revokeObjectURL(url)
    ElMessage.success(t('shell.debug.downloaded'))
  } catch {
    ElMessage.error(t('shell.debug.exportFailed'))
  }
}

function clearAll() {
  debugCollector.clearAll()
  ElMessage.success(t('shell.debug.cleared'))
}
</script>

<template>
  <el-drawer v-model="open" direction="rtl" size="520px" :title="t('shell.debug.title')">
    <div class="flex items-center justify-between gap-2 mb-4">
      <div class="text-xs text-[var(--ui-muted)] font-mono truncate">
        {{ currentHref }}
      </div>
      <div class="flex items-center gap-2">
        <div class="flex items-center gap-2 px-2">
          <div class="text-xs text-[var(--ui-muted)]">{{ t('shell.debug.autoOpen') }}</div>
          <el-switch v-model="autoOpen" />
        </div>
        <el-button @click="clearAll" class="!border-0 !bg-white/70 dark:!bg-white/5">{{ t('shell.debug.clear') }}</el-button>
        <el-button @click="downloadSnapshot" class="!border-0 !bg-white/70 dark:!bg-white/5">{{ t('shell.debug.export') }}</el-button>
        <el-button type="primary" @click="copySnapshot" class="!border-0">{{ t('shell.debug.copy') }}</el-button>
      </div>
    </div>

    <div class="space-y-6">
      <div class="ui-panel-muted p-4">
        <div class="text-sm font-extrabold text-[var(--ui-text)] mb-2">{{ t('shell.debug.recentRoutes') }}</div>
        <div v-if="debugCollector.routes.value.length === 0" class="text-xs text-[var(--ui-muted)]">{{ t('shell.debug.noRecords') }}</div>
        <div v-else class="space-y-2 max-h-[220px] overflow-auto">
          <div v-for="r in debugCollector.routes.value.slice().reverse()" :key="r.ts" class="text-xs font-mono">
            <div class="text-[var(--ui-muted)]">{{ fmtTs(r.ts) }}</div>
            <div class="text-[var(--ui-text)] break-words">
              {{ r.from || '-' }} → {{ r.to || '-' }} <span v-if="r.name" class="text-[var(--ui-muted)]">({{ r.name }})</span>
            </div>
          </div>
        </div>
      </div>

      <div class="ui-panel-muted p-4">
        <div class="text-sm font-extrabold text-[var(--ui-text)] mb-2">{{ t('shell.debug.recentApiErrors') }}</div>
        <div v-if="debugCollector.apiErrors.value.length === 0" class="text-xs text-[var(--ui-muted)]">{{ t('shell.debug.noRecords') }}</div>
        <div v-else class="space-y-2 max-h-[260px] overflow-auto">
          <div v-for="a in debugCollector.apiErrors.value.slice().reverse()" :key="a.ts" class="text-xs font-mono">
            <div class="text-[var(--ui-muted)]">{{ fmtTs(a.ts) }}</div>
            <div class="text-[var(--ui-text)] break-words">
              <span v-if="a.status">HTTP {{ a.status }} · </span>
              <span v-if="a.method">{{ String(a.method).toUpperCase() }} </span>
              <span v-if="a.url">{{ a.url }}</span>
            </div>
            <div class="text-[var(--ui-muted)] break-words">{{ a.message }}</div>
          </div>
        </div>
      </div>

      <div class="ui-panel-muted p-4">
        <div class="text-sm font-extrabold text-[var(--ui-text)] mb-2">{{ t('shell.debug.recentJsErrors') }}</div>
        <div v-if="debugCollector.jsErrors.value.length === 0" class="text-xs text-[var(--ui-muted)]">{{ t('shell.debug.noRecords') }}</div>
        <div v-else class="space-y-2 max-h-[260px] overflow-auto">
          <div v-for="j in debugCollector.jsErrors.value.slice().reverse()" :key="j.ts" class="text-xs font-mono">
            <div class="text-[var(--ui-muted)]">{{ fmtTs(j.ts) }} <span v-if="j.source" class="text-[var(--ui-muted)]">· {{ j.source }}</span></div>
            <div class="text-[var(--ui-text)] break-words">{{ j.message }}</div>
            <div v-if="j.stack" class="text-[var(--ui-muted)] whitespace-pre-wrap break-words">{{ j.stack }}</div>
          </div>
        </div>
      </div>

      <div class="ui-panel-muted p-4">
        <div class="text-sm font-extrabold text-[var(--ui-text)] mb-2">{{ t('shell.debug.authEvents') }}</div>
        <div v-if="debugCollector.authEvents.value.length === 0" class="text-xs text-[var(--ui-muted)]">{{ t('shell.debug.noRecords') }}</div>
        <div v-else class="space-y-2 max-h-[160px] overflow-auto">
          <div v-for="e in debugCollector.authEvents.value.slice().reverse()" :key="e.ts" class="text-xs font-mono">
            <div class="text-[var(--ui-muted)]">{{ fmtTs(e.ts) }}</div>
            <div class="text-[var(--ui-text)] break-words">
              {{ e.kind }} <span v-if="e.redirectTo" class="text-[var(--ui-muted)]">· redirect={{ e.redirectTo }}</span>
            </div>
          </div>
        </div>
      </div>
    </div>
  </el-drawer>
</template>
