<script setup lang="ts">
import { t } from '../../i18n'
import { storeToRefs } from 'pinia'
import { useNotificationQR } from '../../composables/useNotificationQR'
import { useSettingsStore } from '../../stores/settings'
import NotificationQrConnect from './NotificationQrConnect.vue'

const settingsStore = useSettingsStore()
const { qqForm } = storeToRefs(settingsStore)
const qr = useNotificationQR('qq', {
  onApplied: async () => { await settingsStore.refreshNotificationChannel('qq') }
})
</script>

<template>
  <div class="grid min-w-0 grid-cols-1 gap-6 xl:grid-cols-[minmax(260px,340px)_minmax(0,1fr)]">
    <NotificationQrConnect
      :title="t('settingsPage.qq.qrTitle')"
      :connected="qqForm.enabled"
      :session="qr.session.value"
      :busy="qr.loading.value"
      :polling="qr.polling.value"
      :error="qr.error.value"
      @start="qr.start()"
      @cancel="qr.cancel()"
    />

    <section class="min-w-0" aria-labelledby="qq-manual-title">
      <div class="mb-5 flex items-center justify-between gap-4">
        <h4 id="qq-manual-title" class="text-base font-semibold text-[var(--ui-text)]">{{ t('settingsPage.qq.title') }}</h4>
        <el-switch v-model="qqForm.enabled" :aria-label="t('settingsPage.qq.enable')" />
      </div>
      <div class="space-y-4">
        <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <div class="space-y-1">
            <label class="text-xs font-semibold text-[var(--ui-muted)]">{{ t('settingsPage.common.appId') }}</label>
            <el-input v-model="qqForm.app_id" :placeholder="t('settingsPage.qq.appIdPlaceholder')" />
          </div>
          <div class="space-y-1">
            <label class="text-xs font-semibold text-[var(--ui-muted)]">{{ t('settingsPage.common.appSecret') }}</label>
            <el-input v-model="qqForm.app_secret" type="password" show-password placeholder="********" />
          </div>
        </div>
        <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <div class="space-y-1">
            <label class="text-xs font-semibold text-[var(--ui-muted)]">{{ t('settingsPage.qq.groupId') }}</label>
            <el-input v-model="qqForm.group_ids" :placeholder="t('settingsPage.common.commaSeparated')" />
          </div>
          <div class="space-y-1">
            <label class="text-xs font-semibold text-[var(--ui-muted)]">{{ t('settingsPage.qq.directId') }}</label>
            <el-input v-model="qqForm.direct_ids" :placeholder="t('settingsPage.qq.directPlaceholder')" />
          </div>
        </div>
      </div>
    </section>
  </div>
</template>
