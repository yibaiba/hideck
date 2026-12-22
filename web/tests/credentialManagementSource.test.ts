import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import test from 'node:test'

const [login, settings, authStore, systemService] = await Promise.all([
  readFile(new URL('../src/views/Login.vue', import.meta.url), 'utf8'),
  readFile(new URL('../src/views/Settings.vue', import.meta.url), 'utf8'),
  readFile(new URL('../src/stores/auth.ts', import.meta.url), 'utf8'),
  readFile(new URL('../src/services/system.ts', import.meta.url), 'utf8')
])

test('login surfaces config and environment password remediation', () => {
  assert.match(login, /status\.change_required/)
  assert.match(login, /status\.management === 'environment'/)
  assert.match(login, /PROXY_WEB_PASSWORD/)
  assert.match(login, /systemService\.changePassword\(passwordChangeForm\.value\)/)
  assert.match(login, /auth\.applyToken\(result\.data\.token\)/)
  assert.match(login, /old_password: form\.value\.password/)
  assert.match(login, /v-model="passwordChangeOpen"/)
  assert.match(login, /autocomplete="current-password"/)
  assert.match(login, /autocomplete="new-password"/)
  assert.doesNotMatch(login, /\/settings\?focus=password/)
  assert.match(login, /t\('shell\.login\.passwordChangeNotice'\)/)
  assert.doesNotMatch(login, /bcrypt|config\.yaml/)
})

test('settings disables ineffective changes for environment managed passwords', () => {
  assert.match(settings, /passwordManagedByEnvironment/)
  assert.match(settings, /v-else-if="passwordManagedByEnvironment"[^>]*>\s*<template v-for="\(part, index\) in textWithCode\('settingsPage\.view\.managedPassword', \{ variable: passwordStatus\.environment_variable \|\| 'PROXY_WEB_PASSWORD' \}\)/)
  assert.match(settings, /:disabled="!passwordStatus \|\| passwordManagedByEnvironment"/)
  assert.match(settings, /authStore\.applyToken\(result\.data\.token\)/)
  assert.doesNotMatch(settings, /bcrypt|哈希安全写入/)
})

test('credential APIs require typed login state and return replacement sessions', () => {
  assert.match(authStore, /isCredentialStatus/)
  assert.match(authStore, /isPasswordValidationError/)
  assert.match(authStore, /data\?\.code === 'invalid_password'/)
  assert.match(authStore, /t\('shell\.auth\.invalidLoginResponse'\)/)
  assert.match(systemService, /get<PasswordCredentialStatus>\('\/settings\/password'\)/)
  assert.match(systemService, /post<PasswordChangeResponse>\('\/settings\/password'/)
})
