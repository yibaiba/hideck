import { t } from '../i18n'
import type { DeviceMgmtListItem } from '../types/api'

export type SmsDeviceChannelPresentation = Readonly<{
  id: string
  label: string
  statusLabel: string
  detail: string
  online: boolean
  operator?: string
  accessibilityLabel: string
}>

export type SmsConversationThreadContext = Readonly<{
  deviceId?: string
  lastDeviceName?: string
}>

export type SmsConversationContext = Readonly<{
  deviceLabel: string
  operatorLabel: string
  smsLabel: string
  smsTone: 'success' | 'danger' | 'muted'
  imsLabel: string
  imsTone: 'success' | 'danger' | 'muted'
}>

export function createSmsDeviceChannels(
  devices: readonly DeviceMgmtListItem[]
): readonly SmsDeviceChannelPresentation[] {
  const rows = devices.map(createDeviceChannel)
  const onlineCount = rows.filter(row => row.online).length
  const allStatus = t('messaging.presentation.onlineCount', { online: onlineCount, total: rows.length })
  return Object.freeze([
    Object.freeze({
      id: 'all',
      label: t('messaging.presentation.allDevices'),
      statusLabel: allStatus,
      detail: t('messaging.presentation.deviceCount', { count: rows.length }),
      online: onlineCount > 0,
      accessibilityLabel: t('messaging.presentation.allDevicesAria', { status: allStatus })
    }),
    ...rows
  ])
}

export function createSmsConversationContext(options: Readonly<{
  selectedDeviceId: string
  thread: SmsConversationThreadContext | null
  devices: readonly DeviceMgmtListItem[]
}>): SmsConversationContext {
  const device = resolveConversationDevice(options)
  return Object.freeze({
    deviceLabel: device?.name || options.thread?.lastDeviceName || options.thread?.deviceId || t('messaging.presentation.allDevices'),
    operatorLabel: cleanValue(device?.modem?.operator) || t('messaging.presentation.operatorMissing'),
    ...readinessContext(device)
  })
}

export function smsUnreadBadge(unreadCount: number, readLocally = false): number {
  if (readLocally) return 0
  return Math.max(0, Number(unreadCount) || 0)
}

export function normalizeSmsUnreadCount(value: unknown): number {
  return Math.max(0, Number(value) || 0)
}

export function smsPeerInitial(peer: string): string {
  return Array.from(cleanValue(peer))[0]?.toLocaleUpperCase() || '—'
}

function createDeviceChannel(device: DeviceMgmtListItem): SmsDeviceChannelPresentation {
  const online = device.running && (device.control_online ?? device.healthy) === true
  const statusLabel = online ? t('common.online') : t('common.offline')
  const operator = cleanValue(device.modem?.operator)
  const label = cleanValue(device.name) || device.id
  return Object.freeze({
    id: device.id,
    label,
    statusLabel,
    detail: operator ? `${statusLabel} · ${operator}` : statusLabel,
    online,
    operator,
    accessibilityLabel: operator
      ? t('messaging.presentation.channelAriaWithOperator', { label, status: statusLabel, operator })
      : t('messaging.presentation.channelAria', { label, status: statusLabel })
  })
}

function resolveConversationDevice(options: Readonly<{
  selectedDeviceId: string
  thread: SmsConversationThreadContext | null
  devices: readonly DeviceMgmtListItem[]
}>): DeviceMgmtListItem | undefined {
  const targetId = options.selectedDeviceId === 'all'
    ? options.thread?.deviceId
    : options.selectedDeviceId
  if (!targetId) return undefined
  return options.devices.find(device => device.id === targetId)
}

function readinessContext(device: DeviceMgmtListItem | undefined) {
  const runtime = device?.vowifi_runtime
  const smsSendReady = runtime?.sms_mo_ready ?? runtime?.sms_ready
  return {
    smsLabel: runtime?.sms_mo_ready === true
      ? t('messaging.presentation.smsSendable')
      : readinessLabel(smsSendReady, 'SMS', runtime?.sms_ready_reason),
    smsTone: readinessTone(smsSendReady),
    imsLabel: readinessLabel(runtime?.ims_ready, 'IMS'),
    imsTone: readinessTone(runtime?.ims_ready)
  } as const
}

function readinessLabel(value: boolean | undefined, subject: string, reason?: string): string {
  if (value === true) return subject === 'SMS' ? t('messaging.presentation.smsReady') : t('messaging.presentation.imsRegistered')
  if (value === false) return cleanValue(reason) || t('messaging.presentation.notReady', { subject })
  return t('messaging.presentation.statusMissing', { subject })
}

function readinessTone(value: boolean | undefined): 'success' | 'danger' | 'muted' {
  if (value === true) return 'success'
  if (value === false) return 'danger'
  return 'muted'
}

function cleanValue(value: string | undefined): string {
  return String(value || '').trim()
}
