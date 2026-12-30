import { t } from '../i18n'
import { api } from '../stores/auth'
import { callService } from './http'
import type { CarrierWebsheetInfo, DeviceConfigDTO, DiscoveredDevice, EsimNotificationItem, EsimOverviewResponse, EsimSpaceDelta } from '../types/api'
import type { DeviceDetailVM, DeviceListVM } from '../types/view-model'
import axios from 'axios'

type UpdateConfigResponse = {
  requires_restart?: boolean
  warning?: string
  backend_switch?: {
    target_backend?: string
    worker_started?: boolean
  }
}

type AddDeviceResponse = {
  warning?: string
  started?: boolean
}

type DeleteEsimProfileResponse = {
  warning?: string
  warning_code?: string
  space_delta?: EsimSpaceDelta
}

type NetworkControlResponse = {
  network_connected?: boolean
  private_ip?: string
  public_ip?: string
}

type FlightModeResponse = {
  operating_mode?: number
  flight_mode?: boolean
  message?: string
}

type AtCommandResponse = {
  ok?: boolean
  response?: string
  result?: string
}

type UssdResult = {
  status?: number
  text?: string
  raw_text?: string
  raw_xml?: string
  dcs?: number
  session_id?: string
}

type UssdResponse = {
  result?: UssdResult
  channel?: string
}

const ESIM_BUSY_CODE = 'ESIM_BUSY'
const ESIM_BUSY_RETRY_DELAYS = [300, 600, 1200]

type EsimBusyErrorMeta = {
  busy: boolean
  retryAfterMs: number
}

function sleep(ms: number) {
  return new Promise<void>((resolve) => {
    window.setTimeout(resolve, ms)
  })
}

function parseEsimBusyError(err: unknown): EsimBusyErrorMeta {
  if (!axios.isAxiosError(err)) return { busy: false, retryAfterMs: 0 }
  if (err.response?.status !== 409) return { busy: false, retryAfterMs: 0 }
  const data = err.response?.data
  if (!data || typeof data !== 'object') return { busy: false, retryAfterMs: 0 }
  const payload = data as Record<string, unknown>
  const code = typeof payload.code === 'string' ? payload.code : ''
  const busy = payload.busy === true || code === ESIM_BUSY_CODE
  if (!busy) return { busy: false, retryAfterMs: 0 }
  const retryAfterMs = typeof payload.retryAfterMs === 'number' && payload.retryAfterMs > 0
    ? Math.floor(payload.retryAfterMs)
    : 0
  return { busy: true, retryAfterMs }
}

async function withEsimBusyRetry<T>(fn: () => Promise<T>) {
  let lastErr: unknown
  for (let attempt = 0; attempt <= ESIM_BUSY_RETRY_DELAYS.length; attempt++) {
    try {
      return await fn()
    } catch (err) {
      const busy = parseEsimBusyError(err)
      if (!busy.busy || attempt === ESIM_BUSY_RETRY_DELAYS.length) {
        throw err
      }
      lastErr = err
      const fallbackDelay = ESIM_BUSY_RETRY_DELAYS[attempt]
      const delay = busy.retryAfterMs > 0 ? busy.retryAfterMs : fallbackDelay
      await sleep(delay)
    }
  }
  throw lastErr instanceof Error ? lastErr : new Error('eSIM operation failed after retries')
}

// 202: the policy is saved and the start keeps running; the connection result
// arrives through the device state, not this response.
function voWiFiStartResult(httpStatus: number) {
  return { pending: httpStatus === 202 }
}

export const devicesService = {
  listManaged(signal?: AbortSignal) {
    return callService(async () => {
      const res = await api.get('/devices', { signal })
      return {
        devices: (res.data?.devices || []) as DeviceListVM[],
        deviceLimit: (typeof res.data?.device_limit === 'number' ? res.data.device_limit : 0) as number,
      }
    })
  },
  getOverviewLite(id: string, signal?: AbortSignal) {
    return callService(async () => {
      const res = await api.get(`/devices/${id}/overview`, { signal })
      return ((res.data?.devices || [])[0] || null) as DeviceDetailVM | null
    })
  },
  getConfig(id: string) {
    return callService(async () => {
      const res = await api.get(`/devices/${id}/config`)
      return (res?.data?.config || null) as DeviceConfigDTO | null
    })
  },
  /** With pcscOnly the server skips the modems and reads the card in each reader. */
  listDiscovered(pcscOnly = false) {
    return callService(async () => {
      const res = await api.get('/devices/discovered', { params: pcscOnly ? { pcsc_only: 1 } : { with_imei: 1 } })
      return {
        devices: (res.data?.devices || []) as DiscoveredDevice[],
        pcscError: typeof res.data?.pcsc_error === 'string' ? res.data.pcsc_error : ''
      }
    })
  },
  refreshInfo(id: string) {
    return callService(async () => {
      await api.post(`/devices/${id}/actions/refresh`)
      return true
    })
  },
  retrySIMPin(id: string) {
    return callService(async () => {
      await api.post(`/devices/${id}/actions/retry-sim-pin`)
      return true
    })
  },
  setFlightMode(id: string, flightModeEnabled: boolean) {
    return callService(async () => {
      const res = await api.patch<FlightModeResponse>(`/devices/${id}/flight-mode`, { enabled: flightModeEnabled })
      return {
        operatingMode: res.data?.operating_mode,
        flightMode: res.data?.flight_mode === true,
        message: res.data?.message || ''
      }
    })
  },
  rotateIP(id: string) {
    return callService(async () => {
      await api.post('/rotateip', { device_id: id })
      return true
    })
  },
  startNetwork(id: string, opts?: { ip_version?: string; apn?: string }) {
    return callService(async () => {
      const res = await api.patch<NetworkControlResponse>(`/devices/${id}/network`, {
        enabled: true,
        ip_version: opts?.ip_version,
        apn: opts?.apn
      })
      return {
        networkConnected: res.data?.network_connected === true,
        privateIP: res.data?.private_ip || '',
        publicIP: res.data?.public_ip || ''
      }
    })
  },
  stopNetwork(id: string) {
    return callService(async () => {
      const res = await api.patch<NetworkControlResponse>(`/devices/${id}/network`, { enabled: false })
      return {
        networkConnected: res.data?.network_connected === true,
        privateIP: res.data?.private_ip || '',
        publicIP: res.data?.public_ip || ''
      }
    })
  },
  enableVoWiFi(id: string, opts?: { mode?: string; data_strategy?: string }) {
    return callService(async () => {
      const res = await api.patch(`/devices/${id}/vowifi`, { enabled: true, ...opts })
      return voWiFiStartResult(res.status)
    })
  },
  disableVoWiFi(id: string) {
    return callService(async () => {
      await api.patch(`/devices/${id}/vowifi`, { enabled: false })
      return true
    })
  },
  reconnectVoWiFi(id: string) {
    return callService(async () => {
      const res = await api.post(`/devices/${id}/vowifi/actions/reconnect`)
      return voWiFiStartResult(res.status)
    })
  },
  startE911Websheet(id: string) {
    return callService(async () => {
      const res = await api.post<CarrierWebsheetInfo>(`/devices/${id}/vowifi/e911/websheet`)
      return res.data
    })
  },
  rebootModem(id: string) {
    return callService(async () => {
      await api.post(`/devices/${id}/actions/reboot`)
      return true
    })
  },
  rescanAll() {
    return callService(async () => {
      await api.post('/devices/actions/rescan')
      return true
    })
  },
  updateConfig(id: string, config: DeviceConfigDTO) {
    return callService(async () => {
	  const res = await api.put<UpdateConfigResponse>(`/devices/${id}`, { config }, { timeout: 55_000 })
      return {
        requiresRestart: !!res.data?.requires_restart,
		warning: typeof res.data?.warning === 'string' ? res.data.warning : '',
		backendSwitch: res.data?.backend_switch
		  ? {
			  targetBackend: String(res.data.backend_switch.target_backend || ''),
			  workerStarted: res.data.backend_switch.worker_started === true
		    }
		  : undefined
      }
    })
  },
  deleteManaged(id: string) {
    return callService(async () => {
      await api.delete(`/devices/${id}`)
      return true
    })
  },
  setUSBNetMode(id: string, mode: number) {
    return callService(async () => {
      await api.patch(`/devices/${id}/usbnet-mode`, { mode })
      return true
    })
  },
  fixDiscoveredUSBNet(atPort: string) {
    return callService(async () => {
      await api.post('/device-mgmt/discovered/fix-usbnet', { at_port: atPort })
      return true
    })
  },
  addManaged(config: DeviceConfigDTO) {
    return callService(async () => {
      const {
        // eslint-disable-next-line @typescript-eslint/no-unused-vars
        apn: _apn,
        // eslint-disable-next-line @typescript-eslint/no-unused-vars
        ip_version: _ipVersion,
        // eslint-disable-next-line @typescript-eslint/no-unused-vars
        network_enabled: _networkEnabled,
        // eslint-disable-next-line @typescript-eslint/no-unused-vars
        vowifi_enabled: _voWiFiEnabled,
        ...deviceConfig
      } = config
      const res = await api.post<AddDeviceResponse>('/devices', { config: deviceConfig })
      return {
        warning: typeof res.data?.warning === 'string' ? res.data.warning : '',
        started: res.data?.started === true
      }
    })
  },
  sendAT(id: string, payload: { cmd: string; timeout_ms: number }) {
    return callService(async () => {
      const res = await api.post<AtCommandResponse>(`/devices/${id}/actions/at`, payload)
      return {
        ok: res.data?.ok ?? true,
        response: res.data?.response ?? res.data?.result ?? JSON.stringify(res.data || {})
      }
    })
  },
  sendUSSD(id: string, payload: { command: string; timeout_ms: number }, timeoutMs: number) {
    return callService(async () => {
      const res = await api.post<UssdResponse>(`/devices/${id}/actions/ussd`, payload, {
        timeout: timeoutMs
      })
      const result = res.data?.result || {}
      return {
        status: result.status,
        text: result.text || '',
        rawText: result.raw_text || result.raw_xml || '',
        dcs: result.dcs,
        sessionId: result.session_id || '',
        channel: res.data?.channel || ''
      }
    })
  },
  continueUSSD(id: string, payload: { session_id: string; input: string; timeout_ms: number }, timeoutMs: number) {
    return callService(async () => {
      const res = await api.post<UssdResponse>(`/devices/${id}/actions/ussd/continue`, payload, {
        timeout: timeoutMs
      })
      const result = res.data?.result || {}
      return {
        status: result.status,
        text: result.text || '',
        rawText: result.raw_text || result.raw_xml || '',
        dcs: result.dcs,
        sessionId: result.session_id || '',
        channel: res.data?.channel || ''
      }
    })
  },
  cancelUSSD(id: string, sessionId: string) {
    return callService(async () => {
      await api.post(`/devices/${id}/actions/ussd/cancel`, { session_id: sessionId })
      return true
    })
  },
  getEsimOverview(id: string, options?: { refresh?: boolean; signal?: AbortSignal }) {
    return callService(async () => {
      const res = await withEsimBusyRetry(() => api.get<EsimOverviewResponse>(`/devices/${id}/esim`, {
        signal: options?.signal,
        params: options?.refresh ? { refresh: true } : undefined
      }))
      return {
        chipInfo: res.data?.chip_info || null,
        profiles: res.data?.profiles || []
      }
    })
  },
  getEsimProfiles(id: string, options?: { refresh?: boolean; signal?: AbortSignal }) {
    return callService(async () => {
      const res = await withEsimBusyRetry(() => api.get(`/devices/${id}/esim/profiles`, {
        signal: options?.signal,
        params: options?.refresh ? { refresh: true } : undefined
      }))
      return (res.data || [])
    })
  },
  getEsimNotifications(id: string, options?: { aidHex?: string; signal?: AbortSignal }) {
    return callService(async () => {
      const res = await withEsimBusyRetry(() => api.get<{ items?: EsimNotificationItem[] }>(`/devices/${id}/esim/notifications`, {
        signal: options?.signal,
        params: options?.aidHex ? { aid_hex: options.aidHex } : undefined
      }))
      return res.data?.items || []
    })
  },
  retryEsimNotification(id: string, sequenceNumber: number, aidHex?: string) {
    return callService(async () => {
      const res = await withEsimBusyRetry(() => api.post<{ status?: string; message?: string }>(`/devices/${id}/esim/notifications/${sequenceNumber}/actions/retry`, null, {
        params: aidHex ? { aid_hex: aidHex } : undefined
      }))
      return {
        status: typeof res.data?.status === 'string' ? res.data.status : 'ok',
        message: typeof res.data?.message === 'string' ? res.data.message : t('deviceOps.devices.notificationResendSucceeded')
      }
    })
  },
  switchEsimProfile(id: string, payload: { iccid: string; aid_hex: string }) {
    return callService(async () => {
      await withEsimBusyRetry(() => api.post(`/devices/${id}/esim/actions/switch`, payload))
      return true
    })
  },
  disableEsimProfile(id: string, payload: { iccid: string; aid_hex: string }) {
    return callService(async () => {
      await withEsimBusyRetry(() => api.post(`/devices/${id}/esim/actions/disable`, payload))
      return true
    })
  },
  recoverLebaraIdentity(id: string, iccid: string) {
    return callService(async () => {
      await withEsimBusyRetry(() => api.post(`/devices/${id}/esim/profiles/${iccid}/actions/recover-lebara-identity`))
      return true
    })
  },
  renameEsimProfile(id: string, iccid: string, payload: { name: string; aid_hex: string }) {
    return callService(async () => {
      await withEsimBusyRetry(() => api.patch(`/devices/${id}/esim/profiles/${iccid}`, payload))
      return true
    })
  },
  deleteEsimProfile(id: string, iccid: string, aidHex: string) {
    return callService(async () => {
      const res = await withEsimBusyRetry(() => api.delete<DeleteEsimProfileResponse>(`/devices/${id}/esim/profiles/${iccid}`, {
        params: { aid_hex: aidHex }
      }))
      return {
        warning: typeof res.data?.warning === 'string' ? res.data.warning : '',
        warningCode: typeof res.data?.warning_code === 'string' ? res.data.warning_code : '',
        space_delta: res.data?.space_delta
      }
    })
  },
  decodeEsimActivation(id: string, file: File) {
    return callService(async () => {
      const form = new FormData()
      form.append('file', file)
      const res = await api.post<{
        text?: string
        smdp?: string
        matching_id?: string
        confirmation_required?: boolean
        confirmation_code?: string
      }>(`/devices/${id}/esim/actions/decode-activation`, form)
      const text = typeof res.data?.text === 'string' ? res.data.text.trim() : ''
      if (!text) {
        throw new Error(t('deviceOps.devices.noQrCodeFound'))
      }
      return {
        text,
        smdp: typeof res.data?.smdp === 'string' ? res.data.smdp : '',
        matchingId: typeof res.data?.matching_id === 'string' ? res.data.matching_id : '',
        confirmationRequired: res.data?.confirmation_required === true,
        confirmationCode: typeof res.data?.confirmation_code === 'string' ? res.data.confirmation_code : ''
      }
    })
  },
  downloadEsimProfile(id: string, payload: { smdp: string; matching_id?: string; confirmation_code?: string; aid_hex?: string; imei?: string }) {
    return callService(async () => {
      await api.get(`/devices/${id}/esim/actions/download`, { params: payload })
      return true
    })
  },
  scanOperators(id: string, signal?: AbortSignal) {
    return callService(async () => {
      const res = await api.get(`/devices/${id}/operator_selection/scan`, { signal })
      return res.data as import('../types/api').OperatorScanResult
    })
  },
  getOperatorSelection(id: string) {
    return callService(async () => {
      const res = await api.get(`/devices/${id}/operator_selection`)
      return res.data as import('../types/api').OperatorSelection
    })
  },
  setOperatorSelection(id: string, payload: import('../types/api').SetOperatorSelectionRequest) {
    return callService(async () => {
      const res = await api.post(`/devices/${id}/operator_selection`, payload)
      return res.data as import('../types/api').OperatorSelection
    })
  }
}
