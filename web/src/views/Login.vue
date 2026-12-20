<script setup lang="ts">
import { ref } from 'vue'
import { useAuthStore } from '../stores/auth'
import { useRoute, useRouter } from 'vue-router'
import { Person24Regular, LockClosed24Regular, ArrowRight24Regular } from '@vicons/fluent'
import { systemService } from '../services/system'
import { t } from '../i18n'
import type { PasswordCredentialStatus } from '../types/credentials'

const auth = useAuthStore()
const router = useRouter()
const route = useRoute()
const form = ref({ username: '', password: '' })
const loading = ref(false)
const passwordChangeOpen = ref(false)
const changingPassword = ref(false)
const passwordChangeError = ref('')
const newPasswordInput = ref<{ focus: () => void } | null>(null)
const passwordChangeForm = ref({ old_password: '', new_password: '', confirm_password: '' })

async function handleLogin() {
  const { ElMessage } = await import('element-plus')
  if (!form.value.username || !form.value.password) {
    ElMessage.warning(t('login.needCredentials'))
    return
  }

  loading.value = true
  const result = await auth.login(form.value.username, form.value.password)
  loading.value = false
  if (!result.ok) {
    ElMessage.error(t('login.failed'))
    return
  }

  if (await startPasswordRemediation(result.credential)) {
    return
  }
  await completeLogin(t('login.welcome'))
}

async function startPasswordRemediation(status: PasswordCredentialStatus): Promise<boolean> {
  if (!status.change_required) return false
  const { ElMessageBox } = await import('element-plus')
  if (status.management === 'environment') {
    const variable = status.environment_variable || 'PROXY_WEB_PASSWORD'
    await ElMessageBox.alert(
      t('login.weakPasswordEnv', { variable }),
      t('login.weakPasswordTitle'),
      { confirmButtonText: t('login.weakPasswordAck'), showClose: false, closeOnClickModal: false, closeOnPressEscape: false, type: 'warning' }
    )
    return false
  }
  passwordChangeForm.value = {
    old_password: form.value.password,
    new_password: '',
    confirm_password: ''
  }
  form.value.password = ''
  passwordChangeError.value = ''
  passwordChangeOpen.value = true
  return true
}

async function submitPasswordChange() {
  passwordChangeError.value = validatePasswordChange()
  if (passwordChangeError.value) return

  changingPassword.value = true
  const result = await systemService.changePassword(passwordChangeForm.value)
  changingPassword.value = false
  if (!result.ok) {
    passwordChangeError.value = result.error.message || t('shell.login.passwordUpdateFailed')
    return
  }
  auth.applyToken(result.data.token)
  await completeLogin(t('login.passwordUpdated'))
}

function validatePasswordChange(): string {
  if (!passwordChangeForm.value.old_password || !passwordChangeForm.value.new_password) {
    return t('shell.login.passwordsRequired')
  }
  if (passwordChangeForm.value.new_password !== passwordChangeForm.value.confirm_password) {
    return t('shell.login.passwordMismatch')
  }
  return ''
}

async function completeLogin(message: string) {
  const { ElMessage } = await import('element-plus')
  passwordChangeOpen.value = false
  passwordChangeForm.value = { old_password: '', new_password: '', confirm_password: '' }
  passwordChangeError.value = ''
  form.value.password = ''
  ElMessage.success(message)
  await redirectAfterLogin()
}

async function redirectAfterLogin() {
  const queryRedirect = typeof route.query.redirect === 'string' ? route.query.redirect : ''
  let redirect = queryRedirect ? decodeURIComponent(queryRedirect) : ''
  if (!redirect) {
    try {
      redirect = sessionStorage.getItem('post_login_redirect') || ''
    } catch {
      // Storage can be unavailable in hardened browser contexts.
    }
  }
  if (redirect) {
    try {
      sessionStorage.removeItem('post_login_redirect')
    } catch {
      // Storage can be unavailable in hardened browser contexts.
    }
    await router.push(redirect)
    return
  }
  await router.push('/')
}
</script>

<template>
  <main class="login-page">
    <section class="login-identity" :aria-label="t('login.productAria')">
      <div class="network-map" aria-hidden="true">
        <span class="network-line line-a" />
        <span class="network-line line-b" />
        <span class="network-line line-c" />
        <span class="network-line line-d" />
        <span class="network-node node-a" />
        <span class="network-node node-b" />
        <span class="network-node node-c" />
        <span class="network-node node-d" />
        <span class="network-label label-a">CORE-01</span>
        <span class="network-label label-b">GW-02</span>
        <span class="network-label label-c">BTS-07</span>
      </div>

      <div class="identity-topline">
        <span class="identity-mark">H</span>
        <div>
          <strong>HiDeck</strong>
          <span>{{ t('shell.display.modemControl') }}</span>
        </div>
      </div>

      <div class="identity-copy">
        <span class="identity-kicker">{{ t('shell.display.telecomOperations') }}</span>
        <h1>{{ t('login.headline') }}</h1>
        <p>{{ t('login.lede') }}</p>
      </div>

      <div class="signal-panel" :aria-label="t('login.statusAria')">
        <div class="signal-bars" aria-hidden="true">
          <i /><i /><i /><i />
        </div>
        <div>
          <strong>{{ t('shell.display.controlPlaneReady') }}</strong>
          <span>QMI · MBIM · AT · IMS</span>
        </div>
        <span class="ready-dot" aria-hidden="true" />
      </div>
    </section>

    <section class="login-access">
      <div class="login-form-wrap">
        <header>
          <span class="form-kicker">{{ t('shell.display.secureAccess') }}</span>
          <h2>{{ t('login.title') }}</h2>
          <p>{{ t('login.subtitle') }}</p>
        </header>

        <form @submit.prevent="handleLogin">
          <label for="login-username">{{ t('login.username') }}</label>
          <div class="field-shell">
            <Person24Regular aria-hidden="true" />
            <input
              id="login-username"
              v-model.trim="form.username"
              type="text"
              name="username"
              autocomplete="username"
              :placeholder="t('login.usernamePlaceholder')"
            />
          </div>

          <label for="login-password">{{ t('login.password') }}</label>
          <div class="field-shell">
            <LockClosed24Regular aria-hidden="true" />
            <input
              id="login-password"
              v-model="form.password"
              type="password"
              name="password"
              autocomplete="current-password"
              :placeholder="t('login.passwordPlaceholder')"
            />
          </div>

          <button type="submit" :disabled="loading">
            <span v-if="loading" class="login-spinner" aria-hidden="true" />
            <span>{{ loading ? t('login.verifying') : t('login.submit') }}</span>
            <ArrowRight24Regular v-if="!loading" aria-hidden="true" />
          </button>
        </form>

        <footer>HiDeck · 2026</footer>
      </div>
    </section>

    <el-dialog
      v-model="passwordChangeOpen"
      :title="t('login.changePassword')"
      width="min(440px, calc(100vw - 32px))"
      :show-close="false"
      :close-on-click-modal="false"
      :close-on-press-escape="false"
      @opened="newPasswordInput?.focus()"
    >
      <form class="password-change-form" @submit.prevent="submitPasswordChange">
        <p class="password-change-notice">{{ t('shell.login.passwordChangeNotice') }}</p>

        <div class="space-y-1">
          <label for="login-current-password">{{ t('shell.login.currentPassword') }}</label>
          <el-input
            id="login-current-password"
            v-model="passwordChangeForm.old_password"
            type="password"
            show-password
            autocomplete="current-password"
          />
        </div>
        <div class="space-y-1">
          <label for="login-new-password">{{ t('shell.login.newPassword') }}</label>
          <el-input
            id="login-new-password"
            ref="newPasswordInput"
            v-model="passwordChangeForm.new_password"
            type="password"
            show-password
            autocomplete="new-password"
            :placeholder="t('shell.login.newPasswordPlaceholder')"
          />
        </div>
        <div class="space-y-1">
          <label for="login-confirm-password">{{ t('shell.login.confirmNewPassword') }}</label>
          <el-input
            id="login-confirm-password"
            v-model="passwordChangeForm.confirm_password"
            type="password"
            show-password
            autocomplete="new-password"
          />
        </div>

        <p v-if="passwordChangeError" class="password-change-error" role="alert">
          {{ passwordChangeError }}
        </p>
        <div class="password-change-actions">
          <el-button native-type="button" :disabled="changingPassword" @click="completeLogin(t('login.welcome'))">
            {{ t('shell.login.later') }}
          </el-button>
          <el-button type="primary" native-type="submit" :loading="changingPassword">
            {{ t('shell.login.updateAndEnter') }}
          </el-button>
        </div>
      </form>
    </el-dialog>
  </main>
</template>

<style scoped>
.login-page {
  width: min(1080px, calc(100% - 40px));
  min-height: 650px;
  display: grid;
  grid-template-columns: minmax(0, 1.08fr) minmax(380px, .92fr);
  overflow: hidden;
  border: 1px solid var(--ui-border);
  border-radius: var(--ui-radius-xl);
  background: var(--ui-surface);
  box-shadow: var(--ui-shadow-lg);
}

.login-identity {
  position: relative;
  padding: 38px 42px;
  display: flex;
  flex-direction: column;
  justify-content: space-between;
  overflow: hidden;
  background:
    radial-gradient(circle at 76% 46%, color-mix(in srgb, var(--ui-accent) 8%, transparent), transparent 32%),
    var(--ui-bg);
  color: var(--ui-text);
}

.login-identity::before,
.login-identity::after {
  position: absolute;
  content: "";
  pointer-events: none;
}

.login-identity::before {
  inset: 0;
  opacity: .16;
  background-size: 54px 54px;
  background-image:
    linear-gradient(color-mix(in srgb, var(--ui-nav-muted) 20%, transparent) 1px, transparent 1px),
    linear-gradient(90deg, color-mix(in srgb, var(--ui-nav-muted) 20%, transparent) 1px, transparent 1px);
}

.login-identity::after {
  inset: 0;
  background: radial-gradient(circle at 70% 40%, color-mix(in srgb, var(--ui-accent) 8%, transparent), transparent 44%);
}

.network-map {
  position: absolute;
  inset: 0;
  z-index: 1;
  pointer-events: none;
}

.network-line {
  position: absolute;
  height: 1px;
  transform-origin: left center;
  background: color-mix(in srgb, var(--ui-accent) 42%, transparent);
}

.line-a { top: 18%; left: 8%; width: 44%; transform: rotate(9deg); }
.line-b { top: 36%; left: 46%; width: 42%; transform: rotate(-16deg); }
.line-c { top: 72%; left: 5%; width: 48%; transform: rotate(-7deg); }
.line-d { top: 60%; left: 63%; width: 34%; transform: rotate(21deg); }

.network-node {
  position: absolute;
  width: 7px;
  height: 7px;
  border: 1px solid var(--ui-accent);
  background: var(--ui-surface);
  box-shadow: 0 0 0 3px color-mix(in srgb, var(--ui-accent) 9%, transparent);
}

.node-a { top: 21%; left: 27%; }
.node-b { top: 30%; right: 17%; }
.node-c { bottom: 24%; left: 15%; }
.node-d { bottom: 15%; right: 9%; }

.network-label {
  position: absolute;
  color: color-mix(in srgb, var(--ui-accent) 66%, transparent);
  font: 9px/1 "v-mono", ui-monospace, monospace;
}

.label-a { top: 14%; left: 29%; }
.label-b { top: 26%; right: 9%; }
.label-c { bottom: 20%; left: 17%; }

.identity-topline,
.identity-copy,
.signal-panel {
  position: relative;
  z-index: 2;
}

.identity-topline {
  display: flex;
  align-items: center;
  gap: 12px;
}

.identity-mark {
  width: 38px;
  height: 38px;
  display: grid;
  place-items: center;
  border: 1px solid var(--ui-accent);
  border-radius: 50%;
  background: var(--ui-accent);
  color: #fff;
  font-size: 18px;
  font-weight: 700;
}

.identity-topline div {
  display: flex;
  flex-direction: column;
}

.identity-topline strong {
  font-size: 18px;
  line-height: 1.1;
}

.identity-topline div span,
.identity-kicker,
.form-kicker {
  font-family: "v-mono", ui-monospace, monospace;
  letter-spacing: 0;
}

.identity-topline div span {
  margin-top: 3px;
  color: var(--ui-nav-muted);
  font-size: 12px;
}

.identity-copy {
  max-width: 430px;
}

.identity-kicker,
.form-kicker {
  color: var(--ui-accent);
  font-size: 12px;
  font-weight: 700;
}

.identity-copy h1 {
  margin: 13px 0 14px;
  font-size: 44px;
  font-weight: 580;
  line-height: 1.15;
  letter-spacing: 0;
}

.identity-copy p {
  margin: 0;
  color: var(--ui-nav-muted);
  font-size: 15px;
}

.signal-panel {
  min-height: 72px;
  padding: 14px 16px;
  display: grid;
  grid-template-columns: 38px 1fr auto;
  align-items: center;
  gap: 14px;
  border: 1px solid var(--ui-border);
  border-radius: var(--ui-radius-xl);
  background: var(--ui-surface);
}

.signal-bars {
  height: 28px;
  display: flex;
  align-items: flex-end;
  gap: 3px;
}

.signal-bars i {
  width: 5px;
  border-radius: 1px;
  background: var(--ui-accent);
}

.signal-bars i:nth-child(1) { height: 8px; }
.signal-bars i:nth-child(2) { height: 14px; }
.signal-bars i:nth-child(3) { height: 21px; }
.signal-bars i:nth-child(4) { height: 28px; }

.signal-panel div:nth-child(2) {
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.signal-panel strong {
  font-family: "v-mono", ui-monospace, monospace;
  font-size: 12px;
}

.signal-panel div span {
  color: var(--ui-nav-muted);
  font-size: 12px;
}

.ready-dot {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  background: var(--ui-success);
  box-shadow: 0 0 0 4px color-mix(in srgb, var(--ui-success) 12%, transparent);
}

.login-access {
  padding: 52px;
  display: grid;
  place-items: center;
  background: var(--ui-surface);
}

.login-form-wrap {
  width: min(100%, 360px);
}

.login-form-wrap header {
  margin-bottom: 32px;
}

.login-form-wrap h2 {
  margin: 9px 0 7px;
  color: var(--ui-text);
  font-size: 26px;
  font-weight: 700;
  letter-spacing: 0;
}

.login-form-wrap header p {
  margin: 0;
  color: var(--ui-text-muted);
  font-size: 13px;
}

form {
  display: grid;
  gap: 9px;
}

label {
  margin-top: 7px;
  color: var(--ui-text);
  font-size: 13px;
  font-weight: 650;
}

.field-shell {
  height: 46px;
  padding: 0 16px;
  display: flex;
  align-items: center;
  gap: 10px;
  border: 1px solid var(--ui-border);
  border-radius: 16px;
  background: var(--ui-surface);
  color: var(--ui-text-muted);
  transition: border-color 160ms ease, box-shadow 160ms ease;
}

.field-shell:focus-within {
  border-color: var(--ui-primary);
  box-shadow: var(--ui-focus);
}

.field-shell svg {
  width: 19px;
  height: 19px;
  flex: 0 0 19px;
}

input {
  width: 100%;
  min-width: 0;
  border: 0;
  outline: 0;
  background: transparent;
  color: var(--ui-text);
  font-size: 14px;
}

button {
  height: 46px;
  margin-top: 18px;
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 9px;
  border: 0;
  border-radius: var(--ui-radius-pill);
  background: var(--ui-primary-solid);
  color: #fff;
  font-weight: 700;
  cursor: pointer;
  transition: background-color 160ms ease;
}

button:hover:not(:disabled) { background: var(--ui-primary-hover); }
button:disabled { opacity: .58; cursor: not-allowed; }
button svg { width: 18px; height: 18px; }

.login-spinner {
  width: 18px;
  height: 18px;
  border: 2px solid rgba(255, 255, 255, .36);
  border-top-color: #fff;
  border-radius: 50%;
  animation: spin .7s linear infinite;
}

.login-form-wrap footer {
  margin-top: 30px;
  color: var(--ui-text-muted);
  font-family: "v-mono", ui-monospace, monospace;
  font-size: 12px;
  text-align: center;
}

.password-change-form {
  display: grid;
  gap: 14px;
}

.password-change-notice {
  margin: 0 0 2px;
  color: var(--ui-text-muted);
  font-size: 13px;
  line-height: 1.6;
}

.password-change-error {
  margin: 0;
  color: var(--ui-danger);
  font-size: 13px;
  line-height: 1.5;
}

.password-change-actions {
  display: grid;
  grid-template-columns: minmax(0, 1fr) minmax(0, 1.4fr);
  gap: 10px;
  margin-top: 4px;
}

.password-change-actions :deep(.el-button) {
  width: 100%;
  height: 44px;
  margin: 0;
  border-radius: var(--ui-radius-pill);
}

.password-change-actions :deep(.el-button:not(.el-button--primary)) {
  border: 1px solid var(--ui-border);
  background: var(--ui-surface);
  color: var(--ui-text);
}

@keyframes spin { to { transform: rotate(360deg); } }

@media (max-width: 800px) {
  .login-page {
    width: min(520px, calc(100% - 24px));
    min-height: 0;
    grid-template-columns: 1fr;
  }

  .login-identity {
    min-height: 210px;
    padding: 24px;
  }

  .identity-copy h1 { font-size: 28px; }
  .identity-copy p { display: none; }
  .signal-panel { display: none; }
  .login-access { padding: 32px 24px; }
}
</style>
