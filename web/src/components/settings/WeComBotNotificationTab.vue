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
const { weComBotForm } = storeToRefs(settingsStore)
const boundUsers = computed(() => splitIDs(weComBotForm.value.allowed_user_ids))
const waitingForBinding = computed(() => weComBotForm.value.enabled && boundUsers.value.length === 0)
const refreshingBinding = ref(false)

async function refreshBinding() {
  refreshingBinding.value = true
  try {
    await settingsStore.refreshNotificationBinding('wecom-bot')
  } finally {
    refreshingBinding.value = false
  }
}
const qr = useNotificationQR('wecom-bot', {
  onApplied: async () => {
    await settingsStore.refreshNotificationChannel('wecom-bot')
  }
})

useNotificationBindingPoll({
  shouldPoll: waitingForBinding,
  refresh: () => settingsStore.refreshNotificationBinding('wecom-bot')
})
</script>

<template>
  <div class="grid min-w-0 grid-cols-1 gap-6 xl:grid-cols-[minmax(260px,340px)_minmax(0,1fr)]">
    <NotificationQrConnect
      :title="t('settingsPage.wecom.qrTitle')"
      :connected="weComBotForm.enabled"
      :session="qr.session.value"
      :busy="qr.loading.value"
      :polling="qr.polling.value"
      :error="qr.error.value"
      :activate-hint="t('settingsPage.wecom.activate')"
      @start="qr.start()"
      @cancel="qr.cancel()"
    />

    <section class="min-w-0" aria-labelledby="wecom-bot-manual-title">
      <div class="mb-5 flex items-center justify-between gap-4">
        <h4 id="wecom-bot-manual-title" class="text-base font-semibold text-[var(--ui-text)]">{{ t('settingsPage.wecom.title') }}</h4>
        <el-switch v-model="weComBotForm.enabled" :aria-label="t('settingsPage.wecom.enable')" />
      </div>
      <div class="mb-4 flex min-h-11 flex-wrap items-center justify-between gap-3 text-sm text-[var(--ui-text)]" aria-live="polite">
        <span class="min-w-0 break-all">
          {{ boundUsers.length ? t('settingsPage.wecom.bound', { targets: boundUsers.join(', ') }) : t('settingsPage.wecom.unbound') }}
        </span>
        <RefreshButton :loading="refreshingBinding" @click="refreshBinding" />
      </div>
      <div class="space-y-4">
        <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <div class="space-y-1">
            <label class="text-xs font-semibold text-[var(--ui-muted)]">{{ t('settingsPage.common.botId') }}</label>
            <el-input v-model="weComBotForm.bot_id" :placeholder="t('settingsPage.wecom.botId')" />
          </div>
          <div class="space-y-1">
            <label class="text-xs font-semibold text-[var(--ui-muted)]">{{ t('settingsPage.common.secret') }}</label>
            <el-input v-model="weComBotForm.secret" type="password" show-password placeholder="********" />
          </div>
        </div>
        <div class="space-y-1">
          <label class="text-xs font-semibold text-[var(--ui-muted)]">{{ t('settingsPage.wecom.websocket') }}</label>
          <el-input v-model="weComBotForm.websocket_url" placeholder="wss://openws.work.weixin.qq.com" />
        </div>
        <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <div class="space-y-1">
            <label class="text-xs font-semibold text-[var(--ui-muted)]">{{ t('settingsPage.common.allowedUsers') }}</label>
            <el-input v-model="weComBotForm.allowed_user_ids" :placeholder="t('settingsPage.wecom.firstUser')" />
          </div>
          <div class="space-y-1">
            <label class="text-xs font-semibold text-[var(--ui-muted)]">{{ t('settingsPage.common.allowedGroups') }}</label>
            <el-input v-model="weComBotForm.allowed_group_ids" :placeholder="t('settingsPage.common.commaSeparated')" />
          </div>
        </div>
      </div>
    </section>
  </div>
</template>
