<script setup lang="ts">
import { t } from '../../i18n'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { usePhoneStore } from '../../stores/phone'
import { mcpService, type McpToken } from '../../services/mcp'
import { errorMessage } from '../../services/http'
import { useMcpAudioBinding } from './useMcpAudioBinding'

const phone = usePhoneStore()
const open = ref(false)
const tokens = ref<McpToken[]>([])
const tokenId = ref('')
const editedName = ref<string>()
const name = computed({
  get: () => editedName.value ?? t('voiceOps.phoneMcp.defaultName'),
  set: (value: string) => { editedName.value = value }
})
const binding = useMcpAudioBinding({ service: mcpService, enableMedia: () => phone.enableMedia(), media: () => phone })
const { connection } = binding
const busy = ref(false)
const error = ref('')
const status = computed(() => connection.value && phone.mediaReady ? t('voiceOps.phoneMcp.connected') : t('voiceOps.phoneMcp.connect'))
let synchronization = Promise.resolve()

async function show() {
  open.value = true
  error.value = ''
  busy.value = true
  try {
    tokens.value = (await mcpService.tokens()).filter(token => !token.revoked_at)
    if (connection.value && !tokens.value.some(token => token.id === connection.value?.token_id)) {
      binding.forget()
      error.value = t('voiceOps.phoneMcp.tokenRevoked')
    }
    if (!tokens.value.some(token => token.id === tokenId.value)) tokenId.value = tokens.value[0]?.id || ''
  } catch (cause) { error.value = errorMessage(cause, t('voiceOps.phoneMcp.tokensLoadFailed')) }
  finally { busy.value = false }
}
async function connect() {
  busy.value = true
  error.value = ''
  try {
    await binding.connect({ token_id: tokenId.value, name: name.value.trim() })
  } catch (cause) { error.value = errorMessage(cause, t('voiceOps.phoneMcp.connectFailed')) }
  finally { busy.value = false }
}
async function disconnect() {
  if (!connection.value) return
  busy.value = true
  error.value = ''
  try { await binding.disconnect() }
  catch (cause) { error.value = errorMessage(cause, t('voiceOps.phoneMcp.unbindFailed')) }
  finally { busy.value = false }
}
watch(() => [phone.mediaId, phone.lease, phone.mediaState], () => {
  synchronization = synchronization.then(binding.synchronize).catch(cause => { error.value = errorMessage(cause, t('voiceOps.phoneMcp.authorizationUpdateFailed')) })
})
function pageHide() {
  void binding.pageHide().catch(cause => { console.error('MCP 音频绑定解除失败', errorMessage(cause, '请求失败')) })
}
window.addEventListener('pagehide', pageHide)
window.addEventListener('pageshow', binding.pageShow)
onBeforeUnmount(() => {
  window.removeEventListener('pagehide', pageHide)
  window.removeEventListener('pageshow', binding.pageShow)
  pageHide()
})
</script>

<template>
  <el-button :type="connection && phone.mediaReady ? 'primary' : 'default'" plain @click="show">{{ status }}</el-button>
  <el-dialog v-model="open" :title="t('voiceOps.phoneMcp.dialogTitle')" width="min(520px, 92vw)">
    <p class="mcp-audio-help">{{ t('voiceOps.phoneMcp.help') }}</p>
    <p v-if="error" class="mcp-audio-error" role="alert">{{ error }}</p>
    <template v-if="connection">
      <p role="status">{{ phone.mediaReady ? t('voiceOps.phoneMcp.audioAuthorized') : t('voiceOps.phoneMcp.audioInterrupted') }} · {{ connection.name }}</p>
      <p class="mcp-audio-id">{{ t('voiceOps.phoneMcp.connectionId') }}<code>{{ connection.id }}</code></p>
      <p class="mcp-audio-help">{{ t('voiceOps.phoneMcp.unbindNote') }}</p>
      <el-button :loading="busy" type="danger" plain @click="disconnect">{{ t('voiceOps.phoneMcp.unbind') }}</el-button>
    </template>
    <el-form v-else label-position="top" @submit.prevent="connect">
      <el-form-item :label="t('voiceOps.phoneMcp.tokenLabel')"><el-select v-model="tokenId" :disabled="busy" :aria-label="t('voiceOps.phoneMcp.tokenAria')"><el-option v-for="token in tokens" :key="token.id" :value="token.id" :label="`${token.name} · ${token.prefix}…`" /></el-select></el-form-item>
      <el-form-item :label="t('voiceOps.phoneMcp.nameLabel')"><el-input v-model="name" :disabled="busy" :aria-label="t('voiceOps.phoneMcp.nameAria')" /></el-form-item>
      <p v-if="!busy && !tokens.length" class="mcp-audio-help">{{ t('voiceOps.phoneMcp.noTokens') }}</p>
      <el-button type="primary" native-type="submit" :loading="busy" :disabled="!tokenId || !name.trim()">{{ t('voiceOps.phoneMcp.connectAndAuthorize') }}</el-button>
    </el-form>
  </el-dialog>
</template>

<style scoped>
.mcp-audio-help { color: var(--ui-text-muted); line-height: 1.6; margin-bottom: 16px; }
.mcp-audio-error { color: var(--el-color-danger); margin-bottom: 12px; }
.mcp-audio-id { overflow-wrap: anywhere; margin: 12px 0; }
.el-select { width: 100%; }
@media (max-width: 640px) { :deep(.el-button) { min-height: 44px; } }
</style>
