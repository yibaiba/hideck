import { t } from '../i18n'
import type {
  SimulatedCall,
  TelegramCallAccount,
  TelegramCallForward,
  TelegramCallResult,
  TelegramCallUser,
} from '../services/telegram-call'

export type AccountTone = 'ok' | 'pending' | 'warn' | 'idle'

export function accountStateLabel(account: TelegramCallAccount): { text: string; tone: AccountTone } {
  switch (account.state) {
    case 'ready':
      return { text: t('telegramCall.ready'), tone: 'ok' }
    case 'connecting':
      return { text: t('telegramCall.connecting'), tone: 'pending' }
    case 'error':
      return { text: t('telegramCall.failed'), tone: 'warn' }
    case 'logged_out':
      return { text: t('telegramCall.loggedOut'), tone: 'idle' }
    case 'wait_code':
    case 'wait_email_code':
      return { text: t('telegramCall.waitingCode'), tone: 'pending' }
    case 'wait_password':
      return { text: t('telegramCall.waitingPassword'), tone: 'pending' }
    default:
      return { text: t('telegramCall.unconfigured'), tone: 'idle' }
  }
}

export function userLabel(user?: TelegramCallUser): string {
  if (!user) return ''
  const name = user.name || (user.username ? `@${user.username}` : String(user.id))
  return user.username && user.name ? t('telegramCall.user', { name, username: user.username }) : name
}

// Where Telegram sent the login code, in words the settings page can show.
export function codeDeliveryHint(account: TelegramCallAccount): string {
  const delivery = account.code_delivery || ''
  if (delivery.startsWith('email:')) return t('telegramCall.codeEmail', { email: delivery.slice('email:'.length) })
  switch (delivery) {
    case 'app':
      return t('telegramCall.codeApp')
    case 'sms':
      return t('telegramCall.codeSms')
    case 'call':
      return t('telegramCall.codeCall')
    case 'fragment':
      return t('telegramCall.codeFragment')
    default:
      return t('telegramCall.codeOther')
  }
}

const outcomeLabels: Record<string, string> = {
  get completed() { return t('telegramCall.answered') },
  get declined() { return t('telegramCall.declined') },
  get no_answer() { return t('telegramCall.noAnswer') },
  get caller_gave_up() { return t('telegramCall.callerEnded') },
  get answered_on_web() { return t('telegramCall.webAnswered') },
  get telegram_failed() { return t('telegramCall.noTelegram') },
  get answer_failed() { return t('telegramCall.noCellular') },
  get forwarder_closed() { return t('telegramCall.closed') },
}

// The same outcomes read differently on a call dialed from the chat: until
// Telegram is picked up nothing has been dialed.
const outboundOutcomeLabels: Record<string, string> = {
  get completed() { return t('telegramCall.dialed') },
  get declined() { return t('telegramCall.dialDeclined') },
  get no_answer() { return t('telegramCall.dialMissed') },
  get telegram_failed() { return t('telegramCall.dialFailed') },
  get dial_failed() { return t('telegramCall.dialError') },
  get not_connected() { return t('telegramCall.notConnected') },
  get forwarder_closed() { return t('telegramCall.closed') },
}

export function forwardResultLabel(result: TelegramCallResult): string {
  const labels = result.direction === 'outbound' ? outboundOutcomeLabels : outcomeLabels
  return labels[result.outcome] || result.outcome
}

export function forwardResultFailed(result: TelegramCallResult): boolean {
  return ['telegram_failed', 'answer_failed', 'dial_failed'].includes(result.outcome)
}

// What the call going through Telegram is doing right now.
export function forwardStateLabel(active: TelegramCallForward): string {
  if (active.state === 'connected') return active.direction === 'outbound' ? t('telegramCall.outgoing') : t('telegramCall.talking')
  if (active.state === 'dialing') return t('telegramCall.dialing')
  return active.direction === 'outbound' ? t('telegramCall.confirm') : t('telegramCall.ringing')
}

const simulatedEndReasons: Record<string, string> = {
  get local_hangup() { return t('telegramCall.localHangup') },
  get local_reject() { return t('telegramCall.localReject') },
  get remote_bye() { return t('telegramCall.remoteHangup') },
  get remote_cancel() { return t('telegramCall.remoteCancel') },
  get busy() { return t('telegramCall.busy') },
  get no_answer() { return t('telegramCall.missed') },
  get service_stop() { return t('telegramCall.stopped') },
}

// Who calls whom: a simulated caller rings the device, or the device dials a
// simulated far end.
export function simulatedCallTitle(call: SimulatedCall, deviceName: string): string {
  if (call.direction === 'outbound') return `${deviceName} → ${call.callee || t('telegramCall.unknown')}`
  return `${call.caller} → ${deviceName}`
}

export function simulatedCallStateLabel(call: SimulatedCall): string {
  if (call.state === 'ringing') return call.direction === 'outbound' ? t('telegramCall.remoteRinging') : t('telegramCall.ring')
  if (call.state === 'connected') return call.held ? t('telegramCall.held') : t('telegramCall.talking')
  const reason = call.end_reason || ''
  return t('telegramCall.ended', { reason: simulatedEndReasons[reason] || reason || t('telegramCall.unknownReason') })
}

// Whether the simulated far end heard the answering side at all: a quick way
// to tell that audio flows towards the caller.
export function simulatedCallHeardAudio(call: SimulatedCall): boolean {
  return call.frames_received > 0 && call.peak_level > 500
}

export function validTelegramTarget(raw: string): boolean {
  const value = raw.trim()
  if (!value) return false
  if (/^(@|https:\/\/t\.me\/|t\.me\/)[A-Za-z0-9_]{4,32}$/i.test(value)) return true
  if (/^\+[0-9 ()-]{6,24}$/.test(value)) return value.replace(/[^0-9]/g, '').length >= 6
  return /^[0-9]{1,19}$/.test(value)
}
