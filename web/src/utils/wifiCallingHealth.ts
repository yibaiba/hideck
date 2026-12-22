import { t } from '../i18n'
import type {
  WiFiCallingHealthEvent,
  WiFiCallingHealthSnapshot,
  WiFiCallingHealthState
} from '../types/api'
import { formatDeviceDateTime } from './deviceTime'

export type WiFiCallingHealthTone = 'neutral' | 'success' | 'warning' | 'danger' | 'stopped'

const stateLabels: Readonly<Record<WiFiCallingHealthState, () => string>> = Object.freeze({
  checking: () => t('voiceOps.wifiHealth.states.checking'),
  pending: () => t('voiceOps.wifiHealth.states.pending'),
  healthy: () => t('voiceOps.wifiHealth.states.healthy'),
  recovering: () => t('voiceOps.wifiHealth.states.recovering'),
  unavailable: () => t('voiceOps.wifiHealth.states.unavailable'),
  stopped: () => t('voiceOps.wifiHealth.states.stopped')
})

const eventLabels: Readonly<Record<WiFiCallingHealthEvent['kind'], () => string>> = Object.freeze({
  started: () => t('voiceOps.wifiHealth.events.started'),
  interrupted: () => t('voiceOps.wifiHealth.events.interrupted'),
  recovered: () => t('voiceOps.wifiHealth.events.recovered'),
  failed: () => t('voiceOps.wifiHealth.events.failed'),
  stopped: () => t('voiceOps.wifiHealth.events.stopped')
})

export function wifiCallingHealthTone(state?: WiFiCallingHealthState): WiFiCallingHealthTone {
  switch (state) {
    case 'healthy': return 'success'
    case 'recovering': return 'warning'
    case 'unavailable': return 'danger'
    case 'stopped': return 'stopped'
    default: return 'neutral'
  }
}

export function wifiCallingHealthLabel(health?: WiFiCallingHealthSnapshot): string {
  if (!health) return t('voiceOps.wifiHealth.noData')
  return wifiCallingHealthStateLabel(health.state)
}

export function wifiCallingHealthStateLabel(state?: WiFiCallingHealthState): string {
  return state && Object.hasOwn(stateLabels, state)
    ? stateLabels[state]()
    : t('voiceOps.wifiHealth.unknownState')
}

export function wifiCallingHealthDetail(health?: WiFiCallingHealthSnapshot): string {
  if (!health) return t('voiceOps.wifiHealth.noRecords')
  if (!health.measured && health.state === 'unavailable') return health.last_reason || t('voiceOps.wifiHealth.startFailed')
  if (!health.active) return health.last_reason ? t('voiceOps.wifiHealth.stopReason', { reason: health.last_reason }) : t('voiceOps.wifiHealth.sessionEnded')
  if (health.state === 'pending') return t('voiceOps.wifiHealth.pendingDetail')
  if (!health.measured) return t('voiceOps.wifiHealth.unmeasuredDetail')
  if (health.state === 'healthy') return t('voiceOps.wifiHealth.stableFor', { duration: formatHealthDuration(health.stable_seconds) })
  return health.last_reason || t('voiceOps.wifiHealth.waitingRecovery')
}

export function formatHealthDuration(value: number | undefined): string {
  const seconds = Math.max(0, Math.floor(Number(value) || 0))
  if (seconds < 60) return t('voiceOps.wifiHealth.duration.seconds', { seconds })
  const minutes = Math.floor(seconds / 60)
  if (minutes < 60) return t('voiceOps.wifiHealth.duration.minutes', { minutes })
  const hours = Math.floor(minutes / 60)
  const remainderMinutes = minutes % 60
  if (hours < 24) return remainderMinutes ? t('voiceOps.wifiHealth.duration.hoursMinutes', { hours, minutes: remainderMinutes }) : t('voiceOps.wifiHealth.duration.hours', { hours })
  const days = Math.floor(hours / 24)
  const remainderHours = hours % 24
  return remainderHours ? t('voiceOps.wifiHealth.duration.daysHours', { days, hours: remainderHours }) : t('voiceOps.wifiHealth.duration.days', { days })
}

export function formatHealthAvailability(health?: WiFiCallingHealthSnapshot): string {
  if (!health?.measured) return '--'
  const availability = Math.max(0, Math.min(100, Number(health.availability) || 0))
  return `${availability.toFixed(availability === 100 ? 0 : 1)}%`
}

export function wifiCallingHealthEventLabel(event: WiFiCallingHealthEvent): string {
  return Object.hasOwn(eventLabels, event.kind)
    ? eventLabels[event.kind]()
    : t('voiceOps.wifiHealth.unknownEvent')
}

export function formatHealthEventTime(value?: string): string {
  if (!value) return '--'
  return formatDeviceDateTime(value, { fallback: value })
}

export function healthSegmentDuration(startedAt: string, endedAt: string): number {
  const start = Date.parse(startedAt)
  const end = Date.parse(endedAt)
  if (!Number.isFinite(start) || !Number.isFinite(end) || end <= start) return 1
  return Math.max(1, Math.round((end - start) / 1000))
}
