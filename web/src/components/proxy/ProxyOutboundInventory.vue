<script setup lang="ts">
import { t } from '../../i18n'
import {
  ArrowSync24Regular,
  Delete24Regular,
  Edit24Regular,
  Play24Regular,
  Router24Regular,
  Stop24Regular
} from '@vicons/fluent'
import type { OutboundProxyPresentation } from '../../utils/proxyPresentation'
import ProxyInventoryShell from './ProxyInventoryShell.vue'
import ProxyStatusBadge from './ProxyStatusBadge.vue'

defineProps<{
  loading: boolean
  refreshing: boolean
  rows: readonly OutboundProxyPresentation[]
}>()

defineEmits<{
  add: []
  delete: [id: string]
  edit: [id: string]
  refresh: []
  restart: [id: string]
  start: [id: string]
  stop: [id: string]
}>()
</script>

<template>
  <ProxyInventoryShell
    :add-label="t('proxyOps.outbound.addLabel')"
    :empty="rows.length === 0"
    :empty-subtitle="t('proxyOps.outbound.emptySubtitle')"
    :empty-title="t('proxyOps.outbound.emptyTitle')"
    :kicker="t('proxyOps.outbound.kicker')"
    :loading="loading"
    :refreshing="refreshing"
    :subtitle="t('proxyOps.outbound.subtitle')"
    :title="t('proxyOps.outbound.title')"
    title-id="outbound-inventory-title"
    tone="primary"
    @add="$emit('add')"
    @refresh="$emit('refresh')"
  >
    <template #icon><el-icon><Router24Regular /></el-icon></template>

    <div class="proxy-table-wrap">
      <table class="proxy-inventory-table">
        <thead>
          <tr>
            <th scope="col">{{ t('proxyOps.outbound.instanceName') }}</th>
            <th scope="col">{{ t('proxyOps.outbound.listenAddress') }}</th>
            <th scope="col">{{ t('proxyOps.outbound.runningState') }}</th>
            <th scope="col">{{ t('proxyOps.table.enabledState') }}</th>
            <th scope="col">{{ t('proxyOps.outbound.modeAuth') }}</th>
            <th scope="col">{{ t('proxyOps.outbound.deviceBinding') }}</th>
            <th scope="col"><span class="sr-only">{{ t('proxyOps.table.actions') }}</span></th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="row in rows" :key="row.id">
            <td :data-label="t('proxyOps.outbound.instanceName')">
              <strong>{{ row.name }}</strong>
              <small class="proxy-row-id">{{ row.id || t('proxyOps.table.noId') }}</small>
            </td>
            <td :data-label="t('proxyOps.outbound.listenAddress')"><code>{{ row.endpoint }}</code></td>
            <td :data-label="t('proxyOps.outbound.runningState')">
              <ProxyStatusBadge :label="row.runningLabel" :tone="row.runningTone" />
              <small v-if="row.lastError" class="proxy-runtime-error">{{ row.lastError }}</small>
            </td>
            <td :data-label="t('proxyOps.table.enabledState')">
              <ProxyStatusBadge :label="row.enabledLabel" :tone="row.enabledTone" />
            </td>
            <td :data-label="t('proxyOps.outbound.modeAuth')">
              <strong>{{ row.modeLabel }}</strong>
              <small>{{ row.authenticationLabel }}</small>
            </td>
            <td :data-label="t('proxyOps.outbound.deviceBinding')">{{ row.deviceLabel }}</td>
            <td :data-label="t('proxyOps.table.actions')">
              <span class="proxy-row-actions">
                <button
                  v-if="!row.running"
                  type="button"
                  :disabled="!row.enabled"
                  :aria-label="t('proxyOps.outbound.startRow', { name: row.name })"
                  :title="t('proxyOps.outbound.startRow', { name: row.name })"
                  @click="$emit('start', row.id)"
                ><Play24Regular aria-hidden="true" /></button>
                <button
                  v-else
                  type="button"
                  :aria-label="t('proxyOps.outbound.stopRow', { name: row.name })"
                  :title="t('proxyOps.outbound.stopRow', { name: row.name })"
                  @click="$emit('stop', row.id)"
                ><Stop24Regular aria-hidden="true" /></button>
                <button
                  type="button"
                  :disabled="!row.enabled"
                  :aria-label="t('proxyOps.outbound.restartRow', { name: row.name })"
                  :title="t('proxyOps.outbound.restartRow', { name: row.name })"
                  @click="$emit('restart', row.id)"
                ><ArrowSync24Regular aria-hidden="true" /></button>
                <button type="button" :aria-label="t('proxyOps.table.editRow', { name: row.name })" :title="t('proxyOps.table.editRow', { name: row.name })" @click="$emit('edit', row.id)">
                  <Edit24Regular aria-hidden="true" />
                </button>
                <button type="button" class="is-danger" :aria-label="t('proxyOps.table.deleteRow', { name: row.name })" :title="t('proxyOps.table.deleteRow', { name: row.name })" @click="$emit('delete', row.id)">
                  <Delete24Regular aria-hidden="true" />
                </button>
              </span>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </ProxyInventoryShell>
</template>

<style scoped>
.proxy-table-wrap { min-width: 0; }
.proxy-inventory-table { width: 100%; border-collapse: collapse; table-layout: fixed; }
.proxy-inventory-table th { height: 40px; padding: 0 10px; border-bottom: 1px solid var(--ui-border); color: var(--ui-text-muted); font-size: var(--ui-font-caption); font-weight: 600; text-align: left; }
.proxy-inventory-table td { min-width: 0; min-height: 58px; padding: 11px 10px; border-bottom: 1px solid var(--ui-border-muted); color: var(--ui-text); font-size: var(--ui-font-body-sm); vertical-align: middle; overflow-wrap: anywhere; }
.proxy-inventory-table tr:last-child td { border-bottom: 0; }
.proxy-inventory-table th:nth-child(1) { width: 14%; }
.proxy-inventory-table th:nth-child(2) { width: 17%; }
.proxy-inventory-table th:nth-child(3) { width: 14%; }
.proxy-inventory-table th:nth-child(4) { width: 11%; }
.proxy-inventory-table th:nth-child(5) { width: 13%; }
.proxy-inventory-table th:nth-child(6) { width: 14%; }
.proxy-inventory-table th:nth-child(7) { width: 172px; }
.proxy-inventory-table strong { display: block; font-weight: 650; }
.proxy-inventory-table small { display: block; margin-top: 3px; color: var(--ui-text-muted); font-size: var(--ui-font-caption); }
.proxy-row-id,
.proxy-inventory-table code { color: var(--ui-text-muted); font: var(--ui-font-body-sm)/1.5 "v-mono", ui-monospace, monospace; }
.proxy-inventory-table code { color: var(--ui-text); font-size: var(--ui-font-body-sm); }
.proxy-runtime-error { color: var(--ui-danger) !important; overflow-wrap: anywhere; }
.proxy-row-actions { display: flex; justify-content: flex-end; gap: 3px; }
.proxy-row-actions button { width: 36px; height: 36px; display: grid; place-items: center; border: 1px solid transparent; border-radius: var(--ui-radius-sm); background: transparent; color: var(--ui-text-muted); cursor: pointer; }
.proxy-row-actions button:hover,
.proxy-row-actions button:focus-visible { border-color: var(--ui-border); background: var(--ui-surface-muted); color: var(--ui-text); }
.proxy-row-actions button:disabled { opacity: .35; cursor: not-allowed; }
.proxy-row-actions button.is-danger:hover,
.proxy-row-actions button.is-danger:focus-visible { color: var(--ui-danger); }
.proxy-row-actions svg { width: 16px; height: 16px; }

@media (max-width: 900px) {
  .proxy-inventory-table th:nth-child(6),
  .proxy-inventory-table td:nth-child(6) { display: none; }
  .proxy-inventory-table th:nth-child(7) { width: 172px; }
}

@media (max-width: 900px) {
  .proxy-inventory-table thead { display: none; }
  .proxy-inventory-table,
  .proxy-inventory-table tbody { display: grid; gap: 10px; }
  .proxy-inventory-table tr { margin: 0 12px; display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); border: 1px solid var(--ui-border); border-radius: var(--ui-radius-lg); overflow: hidden; background: var(--ui-surface-strong); }
  .proxy-inventory-table tr:first-child { margin-top: 12px; }
  .proxy-inventory-table tr:last-child { margin-bottom: 12px; }
  .proxy-inventory-table td,
  .proxy-inventory-table td:nth-child(6) { min-height: 66px; padding: 11px 12px; display: grid; align-content: center; gap: 6px; border-bottom: 1px solid var(--ui-border-muted) !important; }
  .proxy-inventory-table td:nth-child(odd) { border-right: 1px solid var(--ui-border-muted); }
  .proxy-inventory-table td::before { content: attr(data-label); color: var(--ui-text-muted); font: 700 var(--ui-font-caption) "v-mono", ui-monospace, monospace; letter-spacing: .06em; }
  .proxy-inventory-table td:nth-last-child(-n+2) { border-bottom: 0 !important; }
  .proxy-row-actions { justify-content: flex-start; }
  .proxy-row-actions button { width: 44px; height: 44px; }
}

@media (max-width: 460px) {
  .proxy-inventory-table tr { grid-template-columns: minmax(0, 1fr); }
  .proxy-inventory-table td:nth-child(odd) { border-right: 0; }
  .proxy-inventory-table td:nth-last-child(2) { border-bottom: 1px solid var(--ui-border-muted) !important; }
}
</style>
