<script setup lang="ts">
import { t } from '../../i18n'
import { computed, ref } from 'vue'
import { storeToRefs } from 'pinia'
import { useNotificationBindingPoll } from '../../composables/useNotificationBindingPoll'
import { useNotificationQR } from '../../composables/useNotificationQR'
import { splitIDs } from '../../stores/notificationChannelForms'
import { useSettingsStore } from '../../stores/settings'
import RefreshButton from '../RefreshButton.vue'
import NotificationQrConnect from './NotificationQrConnect.vue'

const settingsStore = useSettingsStore()
const { feishuForm } = storeToRefs(settingsStore)
const boundChats = computed(() => splitIDs(feishuForm.value.chat_ids))
const waitingForBinding = computed(() => feishuForm.value.enabled && boundChats.value.length === 0)
const refreshingBinding = ref(false)

async function refreshBinding() {
  refreshingBinding.value = true
  try {
    await settingsStore.refreshNotificationBinding('feishu')
  } finally {
    refreshingBinding.value = false
  }
}

const qr = useNotificationQR('feishu', {
  onApplied: async () => { await settingsStore.refreshNotificationChannel('feishu') }
})

useNotificationBindingPoll({
  shouldPoll: waitingForBinding,
  refresh: () => settingsStore.refreshNotificationBinding('feishu')
})
</script>

<template>
  <div class="grid min-w-0 grid-cols-1 gap-6 xl:grid-cols-[minmax(260px,340px)_minmax(0,1fr)]">
    <NotificationQrConnect
      :title="t('settingsPage.feishu.qrTitle')"
      :connected="feishuForm.enabled"
      :session="qr.session.value"
      :busy="qr.loading.value"
      :polling="qr.polling.value"
      :error="qr.error.value"
      :activate-hint="t('settingsPage.feishu.activate')"
      @start="qr.start()"
      @cancel="qr.cancel()"
    />

    <section class="min-w-0" aria-labelledby="feishu-manual-title">
      <div class="mb-5 flex items-center justify-between gap-4">
        <h4 id="feishu-manual-title" class="text-base font-semibold text-[var(--ui-text)]">{{ t('settingsPage.feishu.title') }}</h4>
        <el-switch v-model="feishuForm.enabled" :aria-label="t('settingsPage.feishu.enable')" />
      </div>
      <div class="mb-4 flex min-h-11 flex-wrap items-center justify-between gap-3 text-sm text-[var(--ui-text)]" aria-live="polite">
        <span class="min-w-0 break-all">
          {{ boundChats.length ? t('settingsPage.feishu.bound', { targets: boundChats.join(', ') }) : t('settingsPage.feishu.unbound') }}
        </span>
        <RefreshButton :loading="refreshingBinding" @click="refreshBinding" />
      </div>
      <div class="space-y-4">
        <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <div class="space-y-1">
            <label class="text-xs font-semibold text-[var(--ui-muted)]">{{ t('settingsPage.common.appId') }}</label>
            <el-input v-model="feishuForm.app_id" placeholder="cli_xxxx" />
          </div>
          <div class="space-y-1">
            <label class="text-xs font-semibold text-[var(--ui-muted)]">{{ t('settingsPage.common.appSecret') }}</label>
            <el-input v-model="feishuForm.app_secret" type="password" show-password placeholder="••••••••" />
          </div>
        </div>
        <div class="space-y-1">
          <label class="text-xs font-semibold text-[var(--ui-muted)]">{{ t('settingsPage.common.chatIds') }}</label>
          <el-input v-model="feishuForm.chat_ids" :placeholder="t('settingsPage.feishu.groupPlaceholder')" />
          <div class="text-xs text-[var(--ui-muted)]">{{ t('settingsPage.feishu.chatHint') }}</div>
        </div>
      </div>
    </section>
  </div>
</template>
