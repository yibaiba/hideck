import { t } from '../i18n'
import type { VoWiFiRuntimeState } from '../types/api'

// Port-s closed or timed out while registration is up; the P-CSCF reopens it
// before its next request (TS 33.203 7.1), so this is not a failure yet.
const portSAwaitingPeerReason = 'IMS registered; port-s closed or timed out, awaiting the P-CSCF reconnect'

function portSAwaitingPeer(runtime?: VoWiFiRuntimeState): boolean {
  return runtime?.sms_ready_reason === portSAwaitingPeerReason
}

export function smsReceptionPending(runtime?: VoWiFiRuntimeState): boolean {
  return runtime?.ims_ready === true && runtime.sms_ready !== true &&
    (runtime.sms_rx_pending === true || portSAwaitingPeer(runtime))
}

export function smsReceptionDetail(runtime?: VoWiFiRuntimeState): string {
  if (smsReceptionPending(runtime)) {
    return portSAwaitingPeer(runtime) ? t('messaging.reception.portClosedAwaiting') : t('messaging.reception.imsRegisteredPending')
  }
  if (runtime?.sms_ready && runtime.sms_ready_reason === 'IMS SMS receiver verified on registered TCP flow') {
    return t('messaging.reception.verified')
  }
  if (runtime?.sms_ready && (runtime.sms_ready_reason === 'IMS SMS receiver ready; port-s timed out, P-CSCF reconnects on demand' ||
    runtime.sms_ready_reason === 'IMS SMS receiver ready; port-s timed out, REGISTER probing the P-CSCF')) {
    return t('messaging.reception.portClosedOnDemand')
  }
  return ''
}
