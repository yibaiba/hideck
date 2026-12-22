import { t } from '../i18n'
import { phoneService } from './phone'
import { defaultPhoneAudio, microphoneConstraints, microphoneOptions, readPhoneAudio, relayAudio, supportsOpus, type PhoneAudio } from './phone-audio'

export type PhoneMediaState = 'idle' | 'requesting' | 'connecting' | 'connected' | 'disconnected' | 'failed'

type MediaCallbacks = {
  onState: (state: PhoneMediaState) => void
  onError: (message: string) => void
}

export type PhoneMediaDependencies = {
  audioSettings?: () => PhoneAudio
  secureContext: () => boolean
  getUserMedia: (constraints: MediaStreamConstraints) => Promise<MediaStream>
  createPeer: () => RTCPeerConnection
  createAudio: () => HTMLAudioElement
  createMedia: typeof phoneService.createMedia
  releaseMedia: typeof phoneService.releaseMedia
  setTimer: (handler: () => void, timeout: number) => number
  clearTimer: (timer: number) => void
}

export type PreparedPhoneMedia = {
  mediaId: string
  lease: string
}

type PrepareMediaOptions = { microphone?: boolean }

const ICE_GATHERING_TIMEOUT_MS = 10_000
const MEDIA_CONNECTION_TIMEOUT_MS = 15_000

export class PhoneMediaController {
  private settings: PhoneAudio = defaultPhoneAudio
  private microphone: MediaStream | null = null
  private peer: RTCPeerConnection | null = null
  private readonly audio: HTMLAudioElement

  constructor(
    private readonly callbacks: MediaCallbacks,
    private readonly dependencies: PhoneMediaDependencies = browserMediaDependencies()
  ) {
    this.audio = dependencies.createAudio()
    this.audio.autoplay = true
  }

  async prepare(options: PrepareMediaOptions = {}): Promise<PreparedPhoneMedia> {
    const useMicrophone = options.microphone !== false
    if (useMicrophone) this.assertSecureContext()
    else this.releaseMicrophone()
    this.callbacks.onState('requesting')
    let peer: RTCPeerConnection | null = null
    let answer: Awaited<ReturnType<typeof phoneService.createMedia>> | null = null
    try {
      const settings = this.dependencies.audioSettings?.() ?? defaultPhoneAudio
      if (microphoneOptions.some(key => settings[key] !== this.settings[key])) {
        this.releaseMicrophone()
      }
      this.settings = settings
      const microphone = useMicrophone ? await this.getMicrophone() : null
      peer = this.createPeer(microphone)
      this.replacePeer(peer)
      const offer = await this.createOffer(peer)
      this.callbacks.onState('connecting')
      answer = await this.dependencies.createMedia(offer, relayAudio(settings))
      await peer.setRemoteDescription({ type: 'answer', sdp: answer.sdp })
      await waitForMediaConnection(peer, this.dependencies)
      return { mediaId: answer.media_id, lease: answer.lease }
    } catch (error) {
      const cleanupError = await this.releaseFailedMedia(peer, answer)
      this.callbacks.onState('failed')
      if (cleanupError) throw mediaCleanupError(error, cleanupError)
      throw error
    }
  }

  setMuted(muted: boolean) {
    this.microphone?.getAudioTracks().forEach((track) => {
      track.enabled = !muted
    })
  }

  close() {
    this.peer?.close()
    this.peer = null
    this.releaseMicrophone()
    this.audio.srcObject = null
    this.callbacks.onState('idle')
  }

  private assertSecureContext() {
    if (!this.dependencies.secureContext()) {
      throw new Error(t('calls.media.httpsRequired'))
    }
  }

  private async getMicrophone() {
    if (this.microphone?.active) return this.microphone
    this.microphone = await this.dependencies.getUserMedia({
      audio: microphoneConstraints(this.settings),
      video: false
    })
    return this.microphone
  }

  private createPeer(microphone: MediaStream | null) {
    const peer = this.dependencies.createPeer()
    try {
      const transceiver = microphone
        ? this.addMicrophone(peer, microphone)
        : peer.addTransceiver('audio', { direction: 'recvonly' })
      this.preferAudioCodec(transceiver)
      peer.addEventListener('track', (event) => this.attachRemoteAudio(event))
      peer.addEventListener('connectionstatechange', () => this.reportPeerState(peer))
      return peer
    } catch (error) {
      peer.close()
      throw error
    }
  }

  private addMicrophone(peer: RTCPeerConnection, microphone: MediaStream) {
    const track = microphone.getAudioTracks()[0]
    if (!track) throw new Error(t('calls.media.noTrack'))
    const sender = peer.addTrack(track, microphone)
    const transceiver = peer.getTransceivers().find((item) => item.sender === sender)
    if (!transceiver) throw new Error(t('calls.media.noTransceiver'))
    return transceiver
  }

  private preferAudioCodec(transceiver: RTCRtpTransceiver) {
    const capabilities = typeof RTCRtpSender === 'undefined' ? null : RTCRtpSender.getCapabilities?.('audio')
    if (!transceiver.setCodecPreferences) return
    const codecs = this.settings.wideband
      ? capabilities?.codecs.filter(codec => codec.mimeType.toLowerCase() === 'audio/opus') || []
      : selectPCMUCodecs(capabilities)
    if (codecs.length > 0) transceiver.setCodecPreferences(codecs)
  }

  private async createOffer(peer: RTCPeerConnection) {
    await peer.setLocalDescription(await peer.createOffer())
    await waitForICEGathering(peer, this.dependencies)
    const sdp = peer.localDescription?.sdp
    if (!sdp) throw new Error(t('calls.media.noSdp'))
    if (this.settings.wideband && !supportsOpus(sdp)) throw new Error(t('calls.audio.noOpus'))
    if (!this.settings.wideband && !supportsPCMU(sdp)) throw new Error(t('calls.media.noPcmu'))
    return sdp
  }

  private replacePeer(peer: RTCPeerConnection) {
    const previous = this.peer
    this.peer = peer
    previous?.close()
  }

  private attachRemoteAudio(event: RTCTrackEvent) {
    const stream = event.streams[0] || new MediaStream([event.track])
    this.audio.srcObject = stream
    void this.audio.play().catch((error) => {
      this.callbacks.onError(toMediaError(error, t('calls.media.playbackBlocked')))
    })
  }

  private reportPeerState(peer: RTCPeerConnection) {
    if (this.peer !== peer) return
    const state = peer.connectionState
    if (state === 'connected') this.callbacks.onState('connected')
    else if (state === 'disconnected' || state === 'closed') this.callbacks.onState('disconnected')
    else if (state === 'failed') this.callbacks.onState('failed')
  }

  private async releaseFailedMedia(
    peer: RTCPeerConnection | null,
    answer: Awaited<ReturnType<typeof phoneService.createMedia>> | null
  ) {
    peer?.close()
    if (this.peer === peer) this.peer = null
    this.releaseMicrophone()
    this.audio.srcObject = null
    if (!answer) return null
    try {
      await this.dependencies.releaseMedia(answer.media_id, answer.lease)
      return null
    } catch (error) {
      return error
    }
  }

  private releaseMicrophone() {
    this.microphone?.getTracks().forEach((track) => track.stop())
    this.microphone = null
  }
}

export function selectPCMUCodecs(capabilities: RTCRtpCapabilities | null | undefined) {
  return capabilities?.codecs.filter((codec) => codec.mimeType.toLowerCase() === 'audio/pcmu') || []
}

export function supportsPCMU(sdp: string) {
  return /^a=rtpmap:\d+ PCMU\/8000(?:\/1)?\s*$/im.test(sdp)
}

export function isTrustedHTTPSContext(protocol: string, secure: boolean, mediaDevicesAvailable: boolean) {
  return protocol === 'https:' && secure && mediaDevicesAvailable
}

function waitForICEGathering(peer: RTCPeerConnection, dependencies: PhoneMediaDependencies) {
  if (peer.iceGatheringState === 'complete') return Promise.resolve()
  return new Promise<void>((resolve, reject) => {
    const timeout = dependencies.setTimer(
      () => finish(new Error(t('calls.media.iceTimeout'))),
      ICE_GATHERING_TIMEOUT_MS
    )
    const onChange = () => {
      if (peer.iceGatheringState === 'complete') finish()
    }
    const finish = (error?: Error) => {
      dependencies.clearTimer(timeout)
      peer.removeEventListener('icegatheringstatechange', onChange)
      if (error) reject(error)
      else resolve()
    }
    peer.addEventListener('icegatheringstatechange', onChange)
  })
}

function browserMediaDependencies(): PhoneMediaDependencies {
  return {
    audioSettings: () => readPhoneAudio(window.localStorage),
    secureContext: () => isTrustedHTTPSContext(
      window.location.protocol,
      window.isSecureContext,
      typeof navigator.mediaDevices?.getUserMedia === 'function'
    ),
    getUserMedia: (constraints) => navigator.mediaDevices.getUserMedia(constraints),
    createPeer: () => new RTCPeerConnection(),
    createAudio: () => new Audio(),
    createMedia: (sdp, audio) => phoneService.createMedia(sdp, audio),
    releaseMedia: (mediaId, lease) => phoneService.releaseMedia(mediaId, lease),
    setTimer: (handler, timeout) => window.setTimeout(handler, timeout),
    clearTimer: (timer) => window.clearTimeout(timer)
  }
}

function waitForMediaConnection(peer: RTCPeerConnection, dependencies: PhoneMediaDependencies) {
  if (peer.connectionState === 'connected') return Promise.resolve()
  return new Promise<void>((resolve, reject) => {
    const timeout = dependencies.setTimer(
      () => finish(new Error(t('calls.media.connectTimeout'))),
      MEDIA_CONNECTION_TIMEOUT_MS
    )
    const onChange = () => {
      if (peer.connectionState === 'connected') finish()
      else if (peer.connectionState === 'failed' || peer.connectionState === 'closed') {
        finish(new Error(t('calls.media.connectFailed')))
      }
    }
    const finish = (error?: Error) => {
      dependencies.clearTimer(timeout)
      peer.removeEventListener('connectionstatechange', onChange)
      if (error) reject(error)
      else resolve()
    }
    peer.addEventListener('connectionstatechange', onChange)
    onChange()
  })
}

function toMediaError(error: unknown, fallback: string) {
  return error instanceof Error && error.message ? `${fallback}：${error.message}` : fallback
}

function mediaCleanupError(primary: unknown, cleanup: unknown) {
  const primaryMessage = primary instanceof Error ? primary.message : String(primary)
  const cleanupMessage = cleanup instanceof Error ? cleanup.message : String(cleanup)
  return new Error(t('calls.media.cleanupFailed', { original: primaryMessage, cleanup: cleanupMessage }), { cause: primary })
}
