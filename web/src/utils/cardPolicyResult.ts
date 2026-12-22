import { t } from '../i18n'
// Results of a card policy action (a toggle, a phone mode, a policy field).
//
// A 409 whose policy was saved (a later operation took the start over, or the
// old VoWiFi task did not exit) and the card_policy_saved_* errors mean the
// saved policy is not the old value any more, but the runtime did not do what
// the request asked: the UI reloads the saved policy instead of keeping the
// requested values or reverting to the old ones.
export function savedButNotApplied(code?: string): boolean {
  return !!code && (code.startsWith('card_policy_saved_') ||
    code === 'VOWIFI_START_SUPERSEDED' || code === 'VOWIFI_OLD_TASK_EXITING')
}

type ServiceResult = { ok: boolean; data?: unknown; error?: { code?: string; message?: string } }

export type PolicyActionOutcome = {
  ok: boolean
  resync?: boolean
  notice?: { level: 'info' | 'warning'; message: string }
}

// policyActionOutcome classifies a service result: 202 (VoWiFi still
// connecting) is a success with a notice; a saved-but-not-applied error asks
// for a resync; anything else that failed changed nothing.
export function policyActionOutcome(r: ServiceResult): PolicyActionOutcome {
  if (r.ok) {
    const data = r.data as { pending?: boolean; status?: string; message?: string } | undefined
    if (data && typeof data === 'object' && (data.pending || data.status === 'pending')) {
      // The server's message may say more (e.g. that MWI was not redetected).
      const message = typeof data.message === 'string' && data.message ? data.message : t('esimOps.cardPolicyResult.cardPolicySavedVoWiFiIs')
      return { ok: true, notice: { level: 'info', message } }
    }
    return { ok: true }
  }
  if (savedButNotApplied(r.error?.code)) {
    return { ok: true, resync: true, notice: { level: 'warning', message: r.error?.message || t('esimOps.cardPolicyResult.cardPolicySavedButNot') } }
  }
  return { ok: false }
}
