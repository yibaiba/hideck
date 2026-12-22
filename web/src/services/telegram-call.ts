import { api } from '../stores/auth'
import { callService } from './http'

export type TelegramCallUser = {
  id: number
  name: string
  username?: string
  phone?: string
}

export type TelegramCallAccountState =
  | 'unconfigured'
  | 'connecting'
  | 'error'
  | 'logged_out'
  | 'wait_code'
  | 'wait_email_code'
  | 'wait_password'
  | 'ready'

export type TelegramCallAccount = {
  state: TelegramCallAccountState
  error?: string
  self?: TelegramCallUser
  login_phone?: string
  code_delivery?: string
  code_length?: number
  password_hint?: string
  target: {
    input: string
    resolved: boolean
    user?: TelegramCallUser
    error?: string
  }
}

export type TelegramCallDirection = 'inbound' | 'outbound'

export type TelegramCallForward = {
  // Empty while an outbound call waits to be confirmed on Telegram.
  call_id: string
  device_id: string
  direction: TelegramCallDirection
  peer: string
  state: 'ringing' | 'dialing' | 'connected'
  started_at: string
}

export type TelegramCallResult = {
  call_id: string
  device_id: string
  direction?: TelegramCallDirection
  peer: string
  outcome: string
  detail?: string
  ended_at: string
}

export type TelegramCallStatus = {
  account: TelegramCallAccount
  active?: TelegramCallForward
  last?: TelegramCallResult
}

export type TelegramCallSettings = {
  enabled: boolean
  api_id: number
  api_hash_set: boolean
  target: string
  proxy: string
  devices: string[]
  ring_seconds: number
  media_port: number
  dial_enabled: boolean
  // Required when dialing is on; "sim" is the simulated device.
  dial_device: string
  // Simulated calls, for trying the call paths without a baseband module.
  simulation_enabled: boolean
  status: TelegramCallStatus
}

export type TelegramCallSettingsPayload = Omit<TelegramCallSettings, 'api_hash_set' | 'status'> & {
  api_hash: string
  clear_api_hash?: boolean
}

export type SimulatedCall = {
  call_id: string
  device_id: string
  // outbound: a call dialed on the simulated device; caller is empty then.
  direction?: TelegramCallDirection
  caller: string
  callee?: string
  state: 'ringing' | 'connected' | 'ended'
  started_at: string
  answered_at?: string
  ended_at?: string
  end_reason?: string
  digits: string
  frames_received: number
  peak_level: number
  held: boolean
}

type LoginResponse = { status: string; warning?: string; account: TelegramCallAccount }

export const telegramCallService = {
  getSettings() {
    return callService(async () => {
      const res = await api.get<TelegramCallSettings>('/settings/telegram-call')
      return res.data
    })
  },
  saveSettings(payload: TelegramCallSettingsPayload) {
    return callService(async () => {
      const res = await api.put<TelegramCallSettings>('/settings/telegram-call', payload)
      return res.data
    })
  },
  getStatus() {
    return callService(async () => {
      const res = await api.get<TelegramCallStatus>('/telegram-call/status')
      return res.data
    })
  },
  loginStart(phone: string) {
    return callService(async () => {
      const res = await api.post<LoginResponse>('/telegram-call/login/start', { phone })
      return res.data
    })
  },
  loginCode(code: string) {
    return callService(async () => {
      const res = await api.post<LoginResponse>('/telegram-call/login/code', { code })
      return res.data
    })
  },
  loginPassword(password: string) {
    return callService(async () => {
      const res = await api.post<LoginResponse>('/telegram-call/login/password', { password })
      return res.data
    })
  },
  loginCancel() {
    return callService(async () => {
      const res = await api.post<LoginResponse>('/telegram-call/login/cancel')
      return res.data
    })
  },
  logout() {
    return callService(async () => {
      const res = await api.post<LoginResponse>('/telegram-call/logout')
      return res.data
    })
  },
  listSimulatedCalls() {
    return callService(async () => {
      const res = await api.get<{ calls: SimulatedCall[] }>('/phone/simulated-calls')
      return res.data.calls || []
    })
  },
  startSimulatedCall(payload: { device_id?: string; caller?: string }) {
    return callService(async () => {
      const res = await api.post<SimulatedCall>('/phone/simulated-calls', payload)
      return res.data
    })
  },
  endSimulatedCall(callId: string) {
    return callService(async () => {
      await api.delete(`/phone/simulated-calls/${encodeURIComponent(callId)}`)
      return true
    })
  },
}
