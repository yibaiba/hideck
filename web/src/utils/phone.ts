import { t, intlLocale } from '../i18n'
import type { PhoneCall, PhoneRecord } from '../services/phone'

const DIAL_NUMBER_PATTERN = /^\+?[0-9]{1,32}$/

export function dialNumberError(number: string, region?: string): string {
  if (!number) return ''
  if (!DIAL_NUMBER_PATTERN.test(number)) return t('calls.status.invalidDialNumber')
  if (region === 'GB' && number.startsWith('+440')) {
    return t('calls.status.invalidUkNumber')
  }
  return ''
}

const phoneStatusLabels = new Map<string, () => string>([
  ['calling', () => t('calls.status.calling')],
  ['ringing', () => t('calls.status.ringing')],
  ['connected', () => t('calls.status.connected')],
  ['completed', () => t('calls.status.completed')],
  ['missed', () => t('calls.status.missed')],
  ['rejected', () => t('calls.status.rejected')],
  ['busy', () => t('calls.status.busy')],
  ['failed', () => t('calls.status.failed')],
  ['waiting', () => t('calls.status.waiting')]
])

export function phoneStatusLabel(status: string) {
  return phoneStatusLabels.get(status)?.() || status
}

export function phoneCallStatusLabel(call: Readonly<PhoneCall>, ending = false) {
  if (ending) return t('calls.status.hangingUp')
  if (call.status === 'connected' && call.held) return t('calls.status.held')
  return phoneStatusLabel(call.status)
}

export function phoneRecordStatusLabel(record: Readonly<PhoneRecord>) {
  if (record.end_reason === 'local_hangup') return t('calls.status.localHangup')
  if (record.end_reason === 'remote_bye') return t('calls.status.remoteHangup')
  return phoneStatusLabel(record.status)
}

export function formatCallDuration(call: PhoneCall, now = Date.now()) {
  const start = call.answered_at || call.started_at
  const end = call.ended_at || new Date(now).toISOString()
  const seconds = Math.max(0, Math.floor((Date.parse(end) - Date.parse(start)) / 1000))
  return formatDuration(seconds)
}

export function formatRecordDuration(record: PhoneRecord) {
  return formatDuration(record.duration_seconds)
}

export function formatCallTime(value: string) {
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return value
  return new Intl.DateTimeFormat(intlLocale(), {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit'
  }).format(date)
}

export function normalizeCallOwnership(call: PhoneCall, mediaId: string): PhoneCall {
  if (!call.media_id) return call
  return { ...call, read_only: call.media_id !== mediaId }
}

export function shouldRefreshCallMedia(call: PhoneCall | undefined, mediaId: string) {
  if (!call || call.media_id === mediaId) return false
  return !(call.direction === 'inbound' && call.status === 'ringing' && !call.media_id)
}

export function phoneErrorMessage(error: unknown, fallback: string) {
  const responseMessage = (error as { response?: { data?: { message?: unknown } } })?.response?.data?.message
  if (typeof responseMessage === 'string' && responseMessage) return localizeHoldError(responseMessage)
  if (error instanceof Error && error.message) return localizeHoldError(error.message)
  return fallback
}

function localizeHoldError(message: string) {
  if (message.includes('hold is not aligned')) return t('calls.status.holdUnavailable')
  return message
}

function formatDuration(seconds: number) {
  const whole = Math.max(0, Math.floor(seconds))
  const hours = Math.floor(whole / 3600)
  const minutes = Math.floor((whole % 3600) / 60)
  const remaining = whole % 60
  const parts = [minutes, remaining]
  if (hours > 0) parts.unshift(hours)
  return parts.map((part) => String(part).padStart(2, '0')).join(':')
}
