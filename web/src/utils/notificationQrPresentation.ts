import { t } from '../i18n'
import type { NotificationQRSession } from '../services/notification-onboarding'

export type NotificationQRTone = 'neutral' | 'active' | 'success' | 'warning' | 'danger'

export type NotificationQRPresentation = {
  label: string
  tone: NotificationQRTone
}

export function notificationQRPresentation(
  session: NotificationQRSession | null,
  connected: boolean
): NotificationQRPresentation {
  if (!session) {
    return connected ? { label: t('settingsPage.qr.configured'), tone: 'success' } : { label: t('settingsPage.qr.disconnected'), tone: 'neutral' }
  }
  if (session.status === 'wait') return { label: t('settingsPage.qr.awaitingScan'), tone: 'active' }
  if (session.status === 'scaned') return { label: t('settingsPage.qr.awaitingConfirmation'), tone: 'active' }
  if (session.status === 'expired') return { label: t('settingsPage.qr.expired'), tone: 'warning' }
  if (session.status === 'error') return { label: t('settingsPage.qr.failed'), tone: 'danger' }
  if (session.applied) return { label: t('common.connected'), tone: 'success' }
  return { label: t('settingsPage.qr.pendingCredentials'), tone: 'warning' }
}

export function shouldShowQRActivateHint(
  session: NotificationQRSession | null,
  connected = false
): boolean {
  if (session?.status === 'scaned' || session?.status === 'confirmed' || session?.applied === true) {
    return true
  }
  return connected
}
