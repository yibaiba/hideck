import { t } from '../i18n'
import type { BalanceQuery, CommandEvent } from '../types/commands'

export type CommandEventTone = 'sent' | 'running' | 'success' | 'danger'
export type BalanceTone = 'running' | 'waiting' | 'parsed' | 'manual' | 'success' | 'danger'

export type CommandEventPresentation = Readonly<{
  title: string
  detail: string
  tone: CommandEventTone
}>

export type BalanceStatePresentation = Readonly<{
  label: string
  tone: BalanceTone
}>

const commandSourceKeys: Readonly<Record<string, string>> = Object.freeze({
  web: 'web',
  qq: 'qq',
  weixin: 'weixin',
  wecom_bot: 'wecomBot',
  telegram: 'telegram',
  feishu: 'feishu'
})

export function commandSourceLabel(source?: string): string {
  const normalized = source?.trim().toLowerCase() || 'web'
  const key = Object.hasOwn(commandSourceKeys, normalized) ? commandSourceKeys[normalized] : undefined
  return key ? t(`commandCenter.presentation.sources.${key}`) : normalized
}

export function presentCommandEvent(event: CommandEvent): CommandEventPresentation {
  if (event.kind === 'accepted') {
    return {
      title: event.execution?.source && event.execution.source !== 'web' ? t('commandCenter.presentation.event.received') : t('commandCenter.presentation.event.sent'),
      detail: event.execution?.input || event.text || t('commandCenter.presentation.event.submitted'),
      tone: 'sent'
    }
  }
  if (event.kind === 'progress' || event.execution?.state === 'running') {
    return { title: t('commandCenter.presentation.event.running'), detail: event.text || t('commandCenter.presentation.event.runningDetail'), tone: 'running' }
  }
  if (event.kind === 'error' || event.execution?.state === 'failed') {
    return {
      title: t('commandCenter.presentation.event.failed'),
      detail: event.text || event.execution?.error || t('commandCenter.presentation.event.failedDetail'),
      tone: 'danger'
    }
  }
  return { title: t('commandCenter.presentation.event.succeeded'), detail: event.text || t('commandCenter.presentation.event.succeededDetail'), tone: 'success' }
}

export function presentBalanceState(query: BalanceQuery): BalanceStatePresentation {
  if (query.transport === 'manual') return { label: t('commandCenter.presentation.balanceState.manual'), tone: 'manual' }
  if (query.state === 'failed') return { label: t('commandCenter.presentation.balanceState.failed'), tone: 'danger' }
  if (query.state === 'timed_out') return { label: t('commandCenter.presentation.balanceState.timedOut'), tone: 'danger' }
  if (query.state === 'awaiting_reply') return { label: t('commandCenter.presentation.balanceState.awaitingReply'), tone: 'waiting' }
  if (query.state === 'sending') return { label: t('commandCenter.presentation.balanceState.sending'), tone: 'running' }
  if (query.parse_state === 'parsed') return { label: t('commandCenter.presentation.balanceState.parsed'), tone: 'parsed' }
  return { label: t('commandCenter.presentation.balanceState.received'), tone: 'success' }
}

export function balanceResultText(query: BalanceQuery): string {
  if (query.amount) return [query.amount, query.currency].filter(Boolean).join(' ')
  if (query.summary) return query.summary
  if (query.state === 'completed') return t('commandCenter.presentation.balanceResult.carrierReplied')
  if (query.state === 'failed') return query.error || t('commandCenter.presentation.balanceResult.failed')
  if (query.state === 'timed_out') return query.error || t('commandCenter.presentation.balanceResult.timedOut')
  return t('commandCenter.presentation.balanceResult.waiting')
}

export function balanceTransportLabel(query: BalanceQuery): string {
  if (query.transport === 'manual') return t('commandCenter.presentation.transportManual')
  return query.transport === 'ussd' ? 'USSD' : 'SMS'
}
