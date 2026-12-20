import type { UpstreamProxyHealth } from './upstreamProxyHealth'
import type { ProxyPresentationTone } from './proxyPresentation'
import { intlLocale, t } from '../i18n'

export type ProxyEgressPresentation = Readonly<{
  label: string
  tone: ProxyPresentationTone
  ip: string
  detail: string
  checkedAt: string
  change: string
}>

function formatTime(value?: string): string {
  if (!value || !Number.isFinite(Date.parse(value))) return ''
  return new Date(value).toLocaleString(intlLocale())
}

function countryName(code: string): string {
  if (!/^[A-Z]{2}$/.test(code)) return t('proxyOps.egress.unknownCountry')
  return `${new Intl.DisplayNames([intlLocale()], { type: 'region' }).of(code) || code} · ${code}`
}

export function presentProxyEgress(enabled: boolean, health?: UpstreamProxyHealth): ProxyEgressPresentation {
  const empty = { ip: '', checkedAt: '', change: '' }
  if (!enabled) return { ...empty, label: t('proxyOps.egress.notChecked'), tone: 'neutral', detail: t('proxyOps.presentation.proxyNotEnabled') }
  if (!health || health.state === 'checking') {
    return { ...empty, label: t('proxyOps.egress.checking'), tone: 'warning', detail: t('proxyOps.egress.checkingDetail') }
  }
  const egress = health.egress
  const last = health.lastKnownEgress
  const history = last ? t('proxyOps.egress.lastSuccess', {
    country: last.country_code ?? '',
    ip: last.ip ?? '',
    time: formatTime(last.checked_at)
  }) : ''
  const common = {
    ip: egress?.ip || '',
    checkedAt: formatTime(egress?.checked_at || health.checkedAt),
    change: health.egressChange || ''
  }
  if (!egress?.reachable || egress.error || !egress.country_code) {
    return {
      ...common, label: egress?.ip ? t('proxyOps.egress.unknownCountry') : t('proxyOps.egress.unconfirmed'), tone: 'warning',
      detail: (egress?.error || t('proxyOps.egress.checkIncomplete')) + history
    }
  }
  return {
    ...common, label: countryName(egress.country_code), tone: 'success',
    detail: t('proxyOps.egress.resultDetail', { source: egress.source })
  }
}
