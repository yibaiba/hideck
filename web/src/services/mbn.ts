import { t } from '../i18n'
import { api } from '../stores/auth'

export type MBNProfile = { index: number; name: string; version: string; date: string; selected: boolean; activated: boolean; origin: string }
export type MBNOwner = { device_id: string; imei: string; iccid: string; model: string; firmware: string; generation: number; identity_generation: number }
export type MBNSnapshot = { owner: MBNOwner; autosel: boolean; profiles: MBNProfile[]; capabilities: { list: boolean; select: boolean; autosel: boolean; add: boolean; delete: boolean; export: boolean } }
export type MBNAsset = { id: string; name: string; sha256: string; size: number; source: string; model: string; firmware: string }
export type MBNPolicy = { key: string; mode: string; model: string; firmware: string; profile: string; version: string; asset_id: string; allow_import: boolean }
export type MBNRequest = {
  expected_owner?: MBNOwner;
  request_id: string; kind: 'apply' | 'import' | 'delete' | 'trial' | 'restore'; profile?: string; autosel?: boolean; asset_id?: string;
  confirm_name?: string; accept_no_backup?: boolean; accept_unknown_compatibility?: boolean; replacement?: string;
  candidates?: string[]; goal?: string; target_plmn?: string; recovery_seconds?: number; registration_seconds?: number; stability_seconds?: number; restore_operation?: string;
  probe_url?: string; allow_data?: boolean; allow_native_ims?: boolean
}
export type MBNOperation = {
  id: string; device_id: string; status: string; stage: string; error?: string; warning?: string; cancel_requested: boolean; created_at: string;
  original: MBNSnapshot; current: MBNSnapshot; request: MBNRequest;
  results: { profile: string; passed: boolean; error?: string; plmn: string }[]
}
const base = (id: string) => `/devices/${encodeURIComponent(id)}/mbn`
export const mbnService = {
  async status(id: string) { return (await api.get<MBNSnapshot>(base(id))).data },
  async operations(id: string) { return (await api.get<{ items: MBNOperation[] | null }>(`${base(id)}/operations`)).data.items || [] },
  async start(id: string, request: MBNRequest) { return (await api.post<{ operation: MBNOperation }>(`${base(id)}/operations`, request)).data.operation },
  async cancel(id: string, operation: string) { await api.post(`${base(id)}/operations/${encodeURIComponent(operation)}/cancel`) },
  async files() { return (await api.get<{ items: MBNAsset[] | null }>('/mbn/files')).data.items || [] },
  async upload(file: File, metadata: { model: string; firmware: string; source: string }) {
    const data = new FormData(); data.append('file', file)
    Object.entries(metadata).forEach(([key, value]) => data.append(key, value))
    return (await api.post<MBNAsset>('/mbn/files', data)).data
  },
  async download(id: string) { return (await api.get<Blob>(`/mbn/files/${encodeURIComponent(id)}`, { responseType: 'blob' })).data },
  async deleteFile(id: string) { await api.delete(`/mbn/files/${encodeURIComponent(id)}`) },
  async policies(id: string) { return (await api.get<{ items: MBNPolicy[] }>(`${base(id)}/policies`)).data.items },
  async savePolicy(id: string, policy: MBNPolicy) { await api.put(`${base(id)}/policies`, policy) }
}

export const mbnRunning = (op: MBNOperation) => ['queued', 'running', 'cancelling'].includes(op.status)
const mbnStatusKeys: Readonly<Record<string, string>> = {
  queued: 'esimOps.mbn.queued',
  running: 'esimOps.mbn.running',
  cancelling: 'esimOps.mbn.cancelling',
  succeeded: 'esimOps.mbn.completed',
  failed: 'common.failed',
  cancelled: 'esimOps.mbn.cancelled',
  needs_attention: 'esimOps.mbn.needsAttention'
}

export function mbnStatusLabel(status: string): string {
  return Object.hasOwn(mbnStatusKeys, status) ? t(mbnStatusKeys[status]) : status
}

const mbnKindKeys: Readonly<Record<string, string>> = {
  apply: 'esimOps.mbn.applyProfile',
  import: 'esimOps.mbn.importToModem',
  delete: 'esimOps.mbn.deleteProfile',
  trial: 'esimOps.mbn.automaticTrial',
  restore: 'esimOps.mbn.restoreProfile'
}

export function mbnKindLabel(kind: string): string {
  return Object.hasOwn(mbnKindKeys, kind) ? t(mbnKindKeys[kind]) : kind
}

const mbnStageKeys: Readonly<Record<string, string>> = {
  queued: 'esimOps.mbn.waitingToRun',
  reading_original: 'esimOps.mbn.readingOriginalProfile',
  original_saved: 'esimOps.mbn.originalProfileRecorded',
  preparing: 'esimOps.mbn.pausingCallsAndData',
  applying: 'esimOps.mbn.writingProfile',
  waiting_reboot: 'esimOps.mbn.waitingForModemRestart',
  verifying: 'esimOps.mbn.verifyingActiveProfile',
  uploading_to_modem: 'esimOps.mbn.transferringFile',
  importing: 'esimOps.mbn.importingProfile',
  deleting: 'esimOps.mbn.deleteProfile',
  restoring: 'esimOps.mbn.restoringOriginalProfile',
  observing_registration: 'esimOps.mbn.waitingForStableNetworkRegistration',
  candidate_complete: 'esimOps.mbn.profileTestComplete',
  restored: 'esimOps.mbn.originalProfileRestored',
  resuming: 'esimOps.mbn.resumingCallsAndData'
}

export function mbnStageLabel(stage: string): string {
  return Object.hasOwn(mbnStageKeys, stage) ? t(mbnStageKeys[stage]) : stage
}
