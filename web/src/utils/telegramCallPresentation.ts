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
      return { text: '已登录', tone: 'ok' }
    case 'connecting':
      return { text: '正在连接 Telegram', tone: 'pending' }
    case 'error':
      return { text: '无法连接 Telegram', tone: 'warn' }
    case 'logged_out':
      return { text: '未登录', tone: 'idle' }
    case 'wait_code':
    case 'wait_email_code':
      return { text: '等待验证码', tone: 'pending' }
    case 'wait_password':
      return { text: '等待两步验证密码', tone: 'pending' }
    default:
      return { text: '未配置', tone: 'idle' }
  }
}

export function userLabel(user?: TelegramCallUser): string {
  if (!user) return ''
  const name = user.name || (user.username ? `@${user.username}` : String(user.id))
  return user.username && user.name ? `${name}（@${user.username}）` : name
}

// Where Telegram sent the login code, in words the settings page can show.
export function codeDeliveryHint(account: TelegramCallAccount): string {
  const delivery = account.code_delivery || ''
  if (delivery.startsWith('email:')) return `验证码已发送到邮箱 ${delivery.slice('email:'.length)}`
  switch (delivery) {
    case 'app':
      return '验证码已发送到该账号已登录的 Telegram 客户端（来自“Telegram”官方账号的消息）'
    case 'sms':
      return '验证码已通过短信发送到该手机号'
    case 'call':
      return 'Telegram 将拨打该手机号并语音播报验证码'
    case 'fragment':
      return '验证码已发送到 Fragment 匿名号码的收件箱'
    default:
      return '验证码已发送，请查看该账号的 Telegram 客户端或手机短信'
  }
}

const outcomeLabels: Record<string, string> = {
  completed: '已在 Telegram 接听并通话',
  declined: '在 Telegram 拒接，来电已挂断',
  no_answer: 'Telegram 无人接听，来电未挂断',
  caller_gave_up: '对方在接听前挂断',
  answered_on_web: '已在网页端接听',
  telegram_failed: 'Telegram 通话未能建立',
  answer_failed: 'Telegram 已接听，但来电没能接通',
  forwarder_closed: '转接服务已停止',
}

// The same outcomes read differently on a call dialed from the chat: until
// Telegram is picked up nothing has been dialed.
const outboundOutcomeLabels: Record<string, string> = {
  completed: '已拨出并通话',
  declined: '在 Telegram 拒接，未拨出',
  no_answer: 'Telegram 无人接听，未拨出',
  telegram_failed: 'Telegram 通话未能建立，未拨出',
  dial_failed: '拨号失败',
  not_connected: '已拨出，未接通',
  forwarder_closed: '转接服务已停止',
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
  if (active.state === 'connected') return active.direction === 'outbound' ? '外拨通话中' : '通话中'
  if (active.state === 'dialing') return '正在拨打'
  return active.direction === 'outbound' ? '等待在 Telegram 接听以确认拨出' : 'Telegram 响铃中'
}

const simulatedEndReasons: Record<string, string> = {
  local_hangup: '本端挂断',
  local_reject: '本端拒接',
  remote_bye: '对方挂机',
  remote_cancel: '对方放弃（未接）',
  busy: '对方拒接',
  no_answer: '对方无人接听',
  service_stop: '服务停止',
}

// Who calls whom: a simulated caller rings the device, or the device dials a
// simulated far end.
export function simulatedCallTitle(call: SimulatedCall, deviceName: string): string {
  if (call.direction === 'outbound') return `${deviceName} → ${call.callee || '未知号码'}`
  return `${call.caller} → ${deviceName}`
}

export function simulatedCallStateLabel(call: SimulatedCall): string {
  if (call.state === 'ringing') return call.direction === 'outbound' ? '对方响铃中' : '响铃中'
  if (call.state === 'connected') return call.held ? '通话中（保持）' : '通话中'
  return `已结束 · ${simulatedEndReasons[call.end_reason || ''] || call.end_reason || '未知原因'}`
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
