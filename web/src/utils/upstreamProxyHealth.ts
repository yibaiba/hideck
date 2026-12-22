import type { ServiceResult } from '../types/domain'
import type {
  UpstreamProxy,
  UpstreamProxyEgressProbe,
  UpstreamProxyProbeResponse,
  UpstreamProxyProbeResult
} from '../types/api'
import { intlLocale, t } from '../i18n'

export type UpstreamProxyHealthState = 'checking' | 'disabled' | 'healthy' | 'unhealthy'

export type UpstreamProxyHealth = Readonly<{
  state: UpstreamProxyHealthState
  detail: string
  durationMs?: number
  checkedAt?: string
  egress?: UpstreamProxyEgressProbe
  lastKnownEgress?: UpstreamProxyEgressProbe
  egressChange?: string
}>

export type UpstreamProxyHealthMap = Readonly<Record<string, UpstreamProxyHealth>>

type ProbeRunnerConfig = Readonly<{
  probe: (id: string) => Promise<ServiceResult<UpstreamProxyProbeResponse>>
  publish: (snapshot: UpstreamProxyHealthMap) => void
}>

type EgressChange = Readonly<{ from: string; to: string; checkedAt: string }>

export function createUpstreamProbeRunner(config: ProbeRunnerConfig) {
  let activeRun = 0
  let snapshot: UpstreamProxyHealthMap = Object.freeze({})
  const observations = new Map<string, {
    fingerprint: string
    last?: UpstreamProxyEgressProbe
    change?: EgressChange
  }>()

  function observe(proxy: UpstreamProxy, health: UpstreamProxyHealth): UpstreamProxyHealth {
    const fingerprint = JSON.stringify([proxy.addr, proxy.username, proxy.updated_at])
    const stored = observations.get(proxy.id)
    const previous = stored?.fingerprint === fingerprint ? stored : undefined
    const current = health.egress
    let change = previous?.change
    const successfulEgress = current?.reachable && current.ip && current.country_code && !current.error
    if (successfulEgress) {
      const last = previous?.last
      if (last && (last.ip !== current.ip || last.country_code !== current.country_code)) {
        change = {
          from: `${last.country_code} ${last.ip}`,
          to: `${current.country_code} ${current.ip}`,
          checkedAt: current.checked_at
        }
      }
    }
    observations.set(proxy.id, { fingerprint, last: successfulEgress ? current : previous?.last, change })
    return Object.freeze({
      ...health,
      lastKnownEgress: successfulEgress ? undefined : previous?.last,
      // Render cached probe details in the current locale, even between probes.
      get detail() { return health.detail },
      get egressChange() {
        return change && t('proxyOps.health.egressChange', {
          from: change.from,
          to: change.to,
          time: new Date(change.checkedAt).toLocaleString(intlLocale())
        })
      }
    })
  }

  async function run(proxies: readonly UpstreamProxy[]): Promise<void> {
    const runId = ++activeRun
    const enabledIDs = new Set(proxies.filter(proxy => proxy.enabled).map(proxy => proxy.id))
    for (const id of observations.keys()) {
      if (!enabledIDs.has(id)) observations.delete(id)
    }
    snapshot = initialHealthMap(proxies)
    config.publish(snapshot)

    await Promise.all(proxies.filter(proxy => proxy.enabled).map(async (proxy) => {
      let result: ServiceResult<UpstreamProxyProbeResponse>
      try {
        result = await config.probe(proxy.id)
      } catch (error) {
        result = {
          ok: false,
          error: { get message() { return error instanceof Error ? error.message : t('proxyOps.health.probeRequestFailed') } }
        }
      }
      if (runId !== activeRun) return
      snapshot = Object.freeze({ ...snapshot, [proxy.id]: observe(proxy, healthFromProbe(result)) })
      config.publish(snapshot)
    }))
  }

  function invalidate(): void {
    activeRun += 1
  }

  return Object.freeze({ invalidate, run })
}

function initialHealthMap(proxies: readonly UpstreamProxy[]): UpstreamProxyHealthMap {
  return Object.freeze(Object.fromEntries(proxies.map(proxy => [
    proxy.id,
    Object.freeze(proxy.enabled
      ? { state: 'checking', get detail() { return t('proxyOps.health.checkingDnsUdp') } }
      : { state: 'disabled', get detail() { return t('proxyOps.health.disabled') } })
  ])))
}

function healthFromProbe(
  result: ServiceResult<UpstreamProxyProbeResponse>
): UpstreamProxyHealth {
  if (!result.ok) {
    return Object.freeze({ state: 'unhealthy', get detail() { return result.error.message || t('proxyOps.health.probeFailed') }, checkedAt: new Date().toISOString() })
  }

  const probe = result.data.result
  const observation = { checkedAt: probe?.checked_at, egress: probe?.egress }
  if (!probe?.udp_relay_ok) {
    return Object.freeze({ ...observation, state: 'unhealthy', get detail() { return probeFailureDetail(probe) } })
  }

  return Object.freeze({
    ...observation,
    state: 'healthy',
    get detail() { return probe.diagnosis || t('proxyOps.health.dnsUdpOk') },
    durationMs: validDuration(probe.duration_ms)
  })
}

function probeFailureDetail(result: UpstreamProxyProbeResult | undefined): string {
  if (!result) return t('proxyOps.health.missingResult')
  return [result.diagnosis, result.hint, result.error]
    .map(value => value?.trim())
    .filter(Boolean)
    .join(t('proxyOps.health.detailSeparator')) || t('proxyOps.health.dnsUdpFailed')
}

function validDuration(value: number | undefined): number | undefined {
  return Number.isFinite(value) && Number(value) >= 0 ? Math.round(Number(value)) : undefined
}
