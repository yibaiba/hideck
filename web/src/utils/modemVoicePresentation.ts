import { t } from '../i18n'
import type { ModemVoiceStatus } from '../types/api'

export function modemVoicePresentation(status?: ModemVoiceStatus) {
  if (status?.phase === 'restarting') return { title: t('voiceOps.modemVoice.restartingTitle'), detail: t('voiceOps.modemVoice.restartingDetail'), tone: 'is-pending' as const }
  if (status?.last_error) return { title: t('voiceOps.modemVoice.failedTitle'), detail: status.last_error, tone: 'is-failed' as const }
  if (status?.ready) return { title: t('voiceOps.modemVoice.readyTitle'), detail: t('voiceOps.modemVoice.readyDetail'), tone: 'is-ready' as const }
  if (status?.phase === 'preparing') return { title: t('voiceOps.modemVoice.preparingTitle'), detail: t('voiceOps.modemVoice.preparingDetail'), tone: 'is-pending' as const }
  return { title: t('voiceOps.modemVoice.idleTitle'), detail: t('voiceOps.modemVoice.idleDetail'), tone: 'is-idle' as const }
}

export function modemVoiceStages(status?: ModemVoiceStatus) {
  if (status?.phase === 'restarting') return [{ key: t('voiceOps.modemVoice.audioStage'), ready: undefined }]
  return [{ key: t('voiceOps.modemVoice.audioStage'), ready: status?.last_error ? false : status?.ready ? true : undefined }]
}
