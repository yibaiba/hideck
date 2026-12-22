import { t } from '../i18n'

const storageKey = 'hideck.phone.audio.v1'
export const maxGainDB = 12
export const microphoneOptions = ['echoCancellation', 'noiseSuppression', 'autoGainControl'] as const

export const defaultPhoneAudio = Object.freeze({
  wideband: false,
  echoCancellation: true,
  noiseSuppression: true,
  autoGainControl: true,
  micGainDB: 0,
  speakerGainDB: 0
})

export type PhoneAudio = Record<typeof microphoneOptions[number] | 'wideband', boolean> & {
  micGainDB: number
  speakerGainDB: number
}

export type RelayAudio = { wideband: boolean; mic_gain_db: number; speaker_gain_db: number }

function validGain(value: unknown): value is number {
  return typeof value === 'number' && Number.isInteger(value) && Math.abs(value) <= maxGainDB
}

function validAudio(value: unknown): value is PhoneAudio {
  if (!value || typeof value !== 'object') return false
  const audio = value as Partial<PhoneAudio>
  return typeof audio.wideband === 'boolean' && microphoneOptions.every(key => typeof audio[key] === 'boolean')
    && validGain(audio.micGainDB) && validGain(audio.speakerGainDB)
}

export function readPhoneAudio(storage: Pick<Storage, 'getItem'>): PhoneAudio {
  const raw = storage.getItem(storageKey)
  if (raw === null) return { ...defaultPhoneAudio }
  let data: unknown
  try { data = JSON.parse(raw) }
  catch (cause) { throw new Error(t('calls.audio.invalid'), { cause }) }
  if (!validAudio(data)) throw new Error(t('calls.audio.invalid'))
  return data
}

export function savePhoneAudio(storage: Pick<Storage, 'setItem'>, audio: PhoneAudio) {
  if (!validAudio(audio)) throw new Error(t('calls.audio.invalid'))
  storage.setItem(storageKey, JSON.stringify(audio))
}

export function relayAudio(audio: PhoneAudio): RelayAudio {
  return { wideband: audio.wideband, mic_gain_db: audio.micGainDB, speaker_gain_db: audio.speakerGainDB }
}

export function microphoneConstraints(audio: PhoneAudio): MediaTrackConstraints {
  return {
    channelCount: 1,
    echoCancellation: audio.echoCancellation,
    noiseSuppression: audio.noiseSuppression,
    autoGainControl: audio.autoGainControl
  }
}

export function supportsOpus(sdp: string) {
  return /^a=rtpmap:\d+ opus\/48000\/2\s*$/im.test(sdp)
}
