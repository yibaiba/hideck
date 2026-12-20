<script setup lang="ts">
import { t } from '../../i18n'
import { computed, onMounted, ref } from 'vue'
import { ElMessageBox, type InputInstance } from 'element-plus'
import { mcpService, type McpToken } from '../../services/mcp'
import type { McpClientId } from '../../services/mcp-clients'
import { errorMessage } from '../../services/http'
import { formatDeviceDateTime } from '../../utils/deviceTime'
import { copyToClipboard } from '../../utils/clipboard'
import McpClientSetup from './McpClientSetup.vue'
import McpDiagnostics from './McpDiagnostics.vue'

const enabled = ref(false)
const loading = ref(true)
const saving = ref(false)
const creating = ref(false)
const revoking = ref('')
const deleting = ref('')
const error = ref('')
const name = ref('')
const nameInput = ref<InputInstance>()
const nameError = ref('')
const tokens = ref<McpToken[]>([])
const secret = ref('')
const showSecret = ref(false)
const selectedClient = ref<McpClientId>('codex')
const endpoint = computed(() => `${window.location.origin}/mcp`)
const diagnosticsKey = computed(() => JSON.stringify([enabled.value, tokens.value.map(token => [token.id, token.revoked_at])]))

async function load() {
  loading.value = true
  error.value = ''
  try {
    const [settings, list] = await Promise.all([mcpService.settings(), mcpService.tokens()])
    enabled.value = settings.enabled
    tokens.value = list
  } catch (cause) { error.value = errorMessage(cause, t('voiceOps.mcpSettings.loadFailed')) }
  finally { loading.value = false }
}
async function toggle(value: string | number | boolean) {
  saving.value = true
  error.value = ''
  try { enabled.value = (await mcpService.configure(Boolean(value))).enabled }
  catch (cause) { error.value = errorMessage(cause, t('voiceOps.mcpSettings.saveFailed')) }
  finally { saving.value = false }
}
async function create() {
  if (creating.value) return
  const tokenName = name.value.trim()
  if (!tokenName) {
    nameError.value = t('voiceOps.mcpSettings.nameRequired')
    nameInput.value?.focus()
    return
  }
  nameError.value = ''
  creating.value = true
  error.value = ''
  try {
    const created = await mcpService.createToken(tokenName)
    tokens.value = [created.token, ...tokens.value]
    secret.value = created.secret
    showSecret.value = true
    name.value = ''
  } catch (cause) { error.value = errorMessage(cause, t('voiceOps.mcpSettings.createFailed')) }
  finally { creating.value = false }
}
async function revoke(id: string) {
  revoking.value = id
  error.value = ''
  try {
    await mcpService.revokeToken(id)
    tokens.value = tokens.value.map(token => token.id === id ? { ...token, revoked_at: new Date().toISOString() } : token)
  } catch (cause) { error.value = errorMessage(cause, t('voiceOps.mcpSettings.revokeFailed')) }
  finally { revoking.value = '' }
}
async function deleteToken(token: McpToken) {
  const message = token.revoked_at
    ? t('voiceOps.mcpSettings.deleteRecordConfirm', { name: token.name })
    : t('voiceOps.mcpSettings.deleteActiveConfirm', { name: token.name })
  try {
    await ElMessageBox.confirm(message, t('voiceOps.mcpSettings.deleteTitle'), {
      confirmButtonText: t('common.delete'), cancelButtonText: t('common.cancel'), type: 'warning'
    })
  } catch (cause) {
    if (cause !== 'cancel' && cause !== 'close') error.value = errorMessage(cause, t('voiceOps.mcpSettings.deleteConfirmFailed'))
    return
  }
  deleting.value = token.id
  error.value = ''
  try {
    await mcpService.deleteToken(token.id)
    tokens.value = tokens.value.filter(item => item.id !== token.id)
  } catch (cause) { error.value = errorMessage(cause, t('voiceOps.mcpSettings.deleteFailed')) }
  finally { deleting.value = '' }
}
async function copy(value: string) {
  error.value = ''
  if (!await copyToClipboard(value)) error.value = t('voiceOps.mcpSettings.copyFailed')
}
onMounted(load)
</script>

<template>
  <section class="mcp-settings" aria-labelledby="mcp-settings-title" :aria-busy="loading">
    <div class="mcp-heading">
      <div><h3 id="mcp-settings-title">{{ t('voiceOps.mcpSettings.title') }}</h3><p>{{ t('voiceOps.mcpSettings.description') }}</p></div>
      <el-switch :model-value="enabled" :loading="saving" :disabled="loading || saving" :aria-label="t('voiceOps.mcpSettings.enableAria')" @change="toggle" />
    </div>
    <p v-if="error" class="mcp-error" role="alert">{{ error }} <el-button v-if="!loading" text @click="load">{{ t('voiceOps.mcpSettings.reload') }}</el-button></p>
    <p v-if="loading" role="status">{{ t('voiceOps.mcpSettings.loading') }}</p>
    <template v-else>
      <label class="mcp-label" for="mcp-endpoint">{{ t('voiceOps.mcpSettings.endpointLabel', { state: enabled ? t('voiceOps.mcpSettings.enabled') : t('voiceOps.mcpSettings.disabled') }) }}</label>
      <div class="mcp-row"><el-input id="mcp-endpoint" :model-value="endpoint" readonly /><el-button @click="copy(endpoint)">{{ t('voiceOps.mcpSettings.copyEndpoint') }}</el-button></div>
      <p class="mcp-help">{{ t('voiceOps.mcpSettings.tokenHelp') }}</p>
      <form @submit.prevent="create">
        <label class="mcp-label" for="mcp-token-name">{{ t('voiceOps.mcpSettings.tokenName') }} <span class="mcp-required">{{ t('voiceOps.mcpSettings.required') }}</span></label>
        <div class="mcp-row">
          <el-input id="mcp-token-name" ref="nameInput" v-model="name" :aria-label="t('voiceOps.mcpSettings.tokenNameAria')" aria-required="true" :aria-invalid="!!nameError" :aria-describedby="nameError ? 'mcp-token-name-error' : undefined" :placeholder="t('voiceOps.mcpSettings.tokenNamePlaceholder')" :disabled="creating" @input="nameError = ''" />
          <el-button type="primary" native-type="submit" :loading="creating" :disabled="loading || creating">{{ t('voiceOps.mcpSettings.createToken') }}</el-button>
        </div>
        <p v-if="nameError" id="mcp-token-name-error" class="mcp-name-error" role="alert">{{ nameError }}</p>
      </form>
      <ul class="mcp-token-list" :aria-label="t('voiceOps.mcpSettings.tokensAria')">
        <li v-for="token in tokens" :key="token.id">
          <div><strong>{{ token.name }}</strong><code>{{ token.prefix }}…</code><small>{{ formatDeviceDateTime(token.created_at) }} · {{ token.revoked_at ? t('voiceOps.mcpSettings.revoked') : t('voiceOps.mcpSettings.active') }}</small></div>
          <div class="mcp-token-actions">
            <el-button v-if="!token.revoked_at" plain :loading="revoking === token.id" :disabled="!!revoking || !!deleting" :aria-label="t('voiceOps.mcpSettings.revokeAria', { name: token.name })" @click="revoke(token.id)">{{ t('voiceOps.mcpSettings.revoke') }}</el-button>
            <el-button type="danger" plain :loading="deleting === token.id" :disabled="!!revoking || !!deleting" :aria-label="t('voiceOps.mcpSettings.deleteAria', { name: token.name })" @click="deleteToken(token)">{{ t('common.delete') }}</el-button>
          </div>
        </li>
      </ul>
      <p v-if="!tokens.length" class="mcp-help">{{ t('voiceOps.mcpSettings.noTokens') }}</p>
      <McpClientSetup v-model="selectedClient" :endpoint="endpoint" />
      <McpDiagnostics :key="diagnosticsKey" />
    </template>
    <el-dialog v-model="showSecret" :title="t('voiceOps.mcpSettings.saveTokenTitle')" width="min(620px, 92vw)" append-to-body :close-on-click-modal="false" @closed="secret = ''">
      <p>{{ t('voiceOps.mcpSettings.shownOnce') }}</p>
      <el-input :model-value="secret" readonly :aria-label="t('voiceOps.mcpSettings.secretAria')" />
      <div class="mcp-row mcp-secret-actions"><el-button @click="copy(secret)">{{ t('voiceOps.mcpSettings.copyToken') }}</el-button></div>
      <p v-if="error" class="mcp-error" role="alert">{{ error }}</p>
      <McpClientSetup v-model="selectedClient" :endpoint="endpoint" :token="secret || undefined" />
      <template #footer><el-button type="primary" @click="showSecret = false">{{ t('voiceOps.mcpSettings.savedClose') }}</el-button></template>
    </el-dialog>
  </section>
</template>

<style scoped>
.mcp-settings { grid-column: 1 / -1; min-width: 0; padding: 24px; border-top: 1px solid var(--ui-border); }
.mcp-heading, .mcp-row, .mcp-token-list li { display: flex; align-items: center; gap: 12px; }
.mcp-heading { justify-content: space-between; margin-bottom: 16px; }
.mcp-heading > div { min-width: 0; }
.mcp-heading :deep(.el-switch) { flex-shrink: 0; }
h3 { color: var(--ui-text); font-size: 18px; font-weight: 700; }
p, small { color: var(--ui-text-muted); }
.mcp-label { display: block; margin-bottom: 8px; font-weight: 600; }
.mcp-help { margin: 12px 0 16px; font-size: 13px; line-height: 1.6; }
.mcp-required { color: var(--ui-text-muted); font-size: 13px; font-weight: 400; }
.mcp-name-error { margin-top: 8px; color: var(--el-color-danger); font-size: 13px; line-height: 1.6; }
.mcp-error { color: var(--el-color-danger); margin-bottom: 12px; }
.mcp-token-list { margin: 16px 0; }
.mcp-token-list li { justify-content: space-between; padding: 12px 0; border-bottom: 1px solid var(--ui-border); }
.mcp-token-list li > div:first-child { display: grid; min-width: 0; gap: 4px; overflow-wrap: anywhere; }
.mcp-token-list .mcp-token-actions { display: flex; flex-shrink: 0; flex-wrap: wrap; gap: 8px; }
.mcp-token-actions :deep(.el-button + .el-button) { margin-left: 0; }
code { font-family: var(--font-mono, monospace); }
.mcp-secret-actions { margin-top: 12px; flex-wrap: wrap; }
@media (max-width: 640px) { .mcp-settings { padding: 16px; } .mcp-row { flex-wrap: wrap; } .mcp-row > .el-input { flex-basis: 100%; } .mcp-settings :deep(.el-button) { min-height: 44px; } }
</style>
