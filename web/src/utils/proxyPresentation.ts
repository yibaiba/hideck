import type {
  ProxyDevice,
  ProxyInstance,
  ProxyInstanceStatus,
  UpstreamProxy
} from '../types/api'
import type { UpstreamProxyHealth } from './upstreamProxyHealth'
import { presentProxyEgress, type ProxyEgressPresentation } from './proxyEgressPresentation'
import { t } from '../i18n'

export type ProxyPresentationTone = 'danger' | 'neutral' | 'success' | 'warning'

export type UpstreamProxyPresentation = Readonly<{
  id: string
  name: string
  address: string
  enabled: boolean
  enabledLabel: string
  enabledTone: ProxyPresentationTone
  healthLabel: string
  healthTone: ProxyPresentationTone
  healthDetail: string
  authenticationLabel: string
  ruleCount: number
  ruleCountries: string
  egress: ProxyEgressPresentation
}>

export type OutboundProxyPresentation = Readonly<{
  id: string
  name: string
  endpoint: string
  enabled: boolean
  enabledLabel: string
  enabledTone: ProxyPresentationTone
  running: boolean
  runningLabel: string
  runningTone: ProxyPresentationTone
  modeLabel: string
  authenticationLabel: string
  deviceLabel: string
  lastError: string
}>

type UpstreamPresentationInput = Readonly<{
  proxy: UpstreamProxy
  ruleCount: number
  ruleCountryCodes?: readonly string[]
  health?: UpstreamProxyHealth
}>

type OutboundPresentationInput = Readonly<{
  instance: ProxyInstance
  status?: ProxyInstanceStatus
  device?: ProxyDevice
}>

export function createUpstreamProxyPresentation({
  proxy,
  ruleCount,
  ruleCountryCodes = [],
  health
}: UpstreamPresentationInput): UpstreamProxyPresentation {
  const healthPresentation = presentUpstreamHealth(proxy.enabled, health)
  return Object.freeze({
    id: proxy.id,
    name: normalizedText(proxy.name) || normalizedText(proxy.id) || t('proxyOps.presentation.unnamedProxy'),
    address: normalizedText(proxy.addr) || t('common.unavailable'),
    enabled: proxy.enabled,
    enabledLabel: proxy.enabled ? t('proxyOps.presentation.enabled') : t('proxyOps.presentation.disabled'),
    enabledTone: proxy.enabled ? 'success' : 'neutral',
    healthLabel: healthPresentation.label,
    healthTone: healthPresentation.tone,
    healthDetail: healthPresentation.detail,
    authenticationLabel: normalizedText(proxy.username) ? t('proxyOps.presentation.accountAuth') : t('proxyOps.presentation.noAuth'),
    egress: presentProxyEgress(proxy.enabled, health),
    ruleCountries: [...new Set(ruleCountryCodes)].join(' / '),
    ruleCount: Math.max(0, Math.trunc(ruleCount))
  })
}

function presentUpstreamHealth(
  enabled: boolean,
  health: UpstreamProxyHealth | undefined
): Readonly<{ label: string; tone: ProxyPresentationTone; detail: string }> {
  if (!enabled || health?.state === 'disabled') {
    return { label: t('proxyOps.presentation.notEnabled'), tone: 'neutral', detail: health?.detail || t('proxyOps.presentation.proxyNotEnabled') }
  }
  if (!health || health.state === 'checking') {
    return { label: t('proxyOps.presentation.checking'), tone: 'warning', detail: health?.detail || t('proxyOps.presentation.checkingDnsUdp') }
  }
  if (health.state === 'unhealthy') {
    return { label: t('proxyOps.presentation.probeFailed'), tone: 'danger', detail: health.detail }
  }

  const duration = health.durationMs == null ? '' : ` · ${health.durationMs} ms`
  return { label: t('proxyOps.presentation.dnsUdpOk', { duration }), tone: 'success', detail: health.detail }
}

export function createOutboundProxyPresentation({
  instance,
  status,
  device
}: OutboundPresentationInput): OutboundProxyPresentation {
  const running = status?.running === true
  const lastError = normalizedText(status?.last_error)

  return Object.freeze({
    id: instance.id,
    name: normalizedText(instance.name) || normalizedText(instance.id) || t('proxyOps.presentation.unnamedInstance'),
    endpoint: formatEndpoint(instance.listen_addr, instance.listen_port),
    enabled: instance.enabled,
    enabledLabel: instance.enabled ? t('proxyOps.presentation.enabled') : t('proxyOps.presentation.disabled'),
    enabledTone: instance.enabled ? 'success' : 'neutral',
    running,
    runningLabel: lastError ? t('proxyOps.presentation.runningError') : running ? t('proxyOps.presentation.running') : t('proxyOps.presentation.stopped'),
    runningTone: lastError ? 'danger' : running ? 'success' : 'neutral',
    modeLabel: instance.mode === 'http' ? 'HTTP' : 'SOCKS5',
    authenticationLabel: instance.auth_enabled ? t('proxyOps.presentation.accountAuth') : t('proxyOps.presentation.noAuth'),
    deviceLabel: formatDevice(instance.device_id, device),
    lastError
  })
}

function formatEndpoint(address: string | undefined, port: number | undefined): string {
  const normalizedAddress = normalizedText(address)
  if (!normalizedAddress || !Number.isInteger(port) || Number(port) <= 0) return t('common.unavailable')
  return `${normalizedAddress}:${port}`
}

function formatDevice(deviceId: string | undefined, device: ProxyDevice | undefined): string {
  if (device) {
    const name = normalizedText(device.name) || normalizedText(device.id)
    const deviceInterface = normalizedText(device.interface)
    return [name, deviceInterface].filter(Boolean).join(' / ') || t('common.unavailable')
  }
  return normalizedText(deviceId) || t('proxyOps.presentation.unbound')
}

function normalizedText(value: unknown): string {
  return typeof value === 'string' ? value.trim() : ''
}
