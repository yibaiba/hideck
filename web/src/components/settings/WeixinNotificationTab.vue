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
const { weixinForm } = storeToRefs(settingsStore)
const boundUsers = computed(() => splitIDs(weixinForm.value.allowed_user_ids))
const waitingForBinding = computed(() => weixinForm.value.enabled && boundUsers.value.length === 0)
const refreshingBinding = ref(false)

async function refreshBinding() {
  refreshingBinding.value = true
  try {
    await settingsStore.refreshNotificationBinding('weixin')
  } finally {
    refreshingBinding.value = false
  }
}
const qr = useNotificationQR('weixin', {
  onApplied: async (session) => {
    await settingsStore.refreshNotificationChannel('weixin')
    const userID = String(session.bot_user_id || '').trim()
    if (userID) {
      weixinForm.value.allowed_user_ids = splitIDs(`${weixinForm.value.allowed_user_ids},${userID}`).join(',')
    }
  }
})

useNotificationBindingPoll({
  shouldPoll: waitingForBinding,
  refresh: () => settingsStore.refreshNotificationBinding('weixin')
})

function start() {
  return qr.start({ base_url: weixinForm.value.base_url })
}
</script>

<template>
  <div class="grid min-w-0 grid-cols-1 gap-6 xl:grid-cols-[minmax(260px,340px)_minmax(0,1fr)]">
    <NotificationQrConnect
      :title="t('settingsPage.weixin.qrTitle')"
      :connected="weixinForm.enabled"
      :session="qr.session.value"
      :busy="qr.loading.value"
      :polling="qr.polling.value"
      :error="qr.error.value"
      :activate-hint="t('settingsPage.weixin.activate')"
      @start="start"
      @cancel="qr.cancel()"
    />

    <section class="min-w-0" aria-labelledby="weixin-manual-title">
      <div class="mb-5 flex items-center justify-between gap-4">
        <div class="min-w-0">
          <div class="flex flex-wrap items-center gap-2">
            <h4 id="weixin-manual-title" class="text-base font-semibold text-[var(--ui-text)]">{{ t('settingsPage.weixin.title') }}</h4>
            <span class="rounded-[var(--ui-radius-sm)] border border-amber-500/40 bg-amber-500/10 px-2 py-1 text-xs font-semibold leading-none text-amber-700 dark:text-amber-300">
              {{ t('settingsPage.weixin.conversationChannel') }}
            </span>
          </div>
          <p class="mt-2 max-w-2xl text-sm leading-6 text-[var(--ui-muted)]" role="note">
            {{ t('settingsPage.weixin.conversationHint') }}
          </p>
        </div>
        <el-switch v-model="weixinForm.enabled" :aria-label="t('settingsPage.weixin.enable')" />
      </div>
      <div class="mb-4 flex min-h-11 flex-wrap items-center justify-between gap-3 text-sm text-[var(--ui-text)]" aria-live="polite">
        <span class="min-w-0 break-all">
          {{ boundUsers.length ? t('settingsPage.weixin.bound', { targets: boundUsers.join(', ') }) : t('settingsPage.weixin.unbound') }}
        </span>
        <RefreshButton :loading="refreshingBinding" @click="refreshBinding" />
      </div>
      <div class="space-y-4">
        <div class="space-y-1">
          <label class="text-xs font-semibold text-[var(--ui-muted)]">{{ t('settingsPage.weixin.serviceUrl') }}</label>
          <el-input v-model="weixinForm.base_url" placeholder="https://ilinkai.weixin.qq.com" />
        </div>
        <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <div class="space-y-1">
            <label class="text-xs font-semibold text-[var(--ui-muted)]">{{ t('settingsPage.common.allowedUsers') }}</label>
            <el-input v-model="weixinForm.allowed_user_ids" :placeholder="t('settingsPage.common.commaSeparated')" />
          </div>
          <div class="space-y-1">
            <label class="text-xs font-semibold text-[var(--ui-muted)]">{{ t('settingsPage.common.allowedGroups') }}</label>
            <el-input v-model="weixinForm.allowed_group_ids" :placeholder="t('settingsPage.common.commaSeparated')" />
          </div>
        </div>
      </div>
    </section>
  </div>
</template>
