import { t } from '../i18n'
import { defineStore } from 'pinia'
import { phoneService, type PhoneCall, type PhoneDevice, type PhoneEvent, type PhoneRecord } from '../services/phone'
import { PhoneEventListener } from '../services/phone-event-listener'
import { PhoneMediaController, type PhoneMediaState } from '../services/phone-media'
import {
  readPhoneControl,
  savePhoneControl,
  type SavedPhoneControl
} from '../services/phone-session'
import { normalizeCallOwnership, phoneErrorMessage, shouldRefreshCallMedia } from '../utils/phone'

const ACTIVE_STATUSES = new Set(['calling', 'ringing', 'waiting', 'connected'])
export type PhoneMediaMode = 'none' | 'listen-only' | 'two-way'

type PhoneState = {
  sessionRevision: number
  initialized: boolean
  loading: boolean
  deviceRequestSequence: number
  devices: PhoneDevice[]
  calls: PhoneCall[]
  callsRevision: number
  callsSnapshotSequence: number
  endingCallIds: string[]
  history: PhoneRecord[]
  mediaId: string
  lease: string
  mediaState: PhoneMediaState
  mediaMode: PhoneMediaMode
  muted: boolean
  error: string
  eventError: string
  listening: boolean
  lastEventId: number
  now: number
}

let clockTimer: number | null = null
let mediaController: PhoneMediaController | null = null
let eventListener: PhoneEventListener | null = null

export const usePhoneStore = defineStore('phone', {
  state: (): PhoneState => ({
    sessionRevision: 0,
    initialized: false,
    loading: false,
    deviceRequestSequence: 0,
    devices: [],
    calls: [],
    callsRevision: 0,
    callsSnapshotSequence: 0,
    endingCallIds: [],
    history: [],
    mediaId: '',
    lease: '',
    mediaState: 'idle',
    mediaMode: 'none',
    muted: false,
    error: '',
    eventError: '',
    listening: false,
    lastEventId: 0,
    now: Date.now()
  }),
  getters: {
    currentCall(state): PhoneCall | undefined {
      return state.calls.find((call) => call.media_id === state.mediaId)
        || state.calls.find((call) => !call.read_only)
        || state.calls.find((call) => call.status === 'ringing')
        || state.calls[0]
    },
    isCallEnding(state) {
      return (callId: string) => state.endingCallIds.includes(callId)
    },
    canSendDTMF(): boolean {
      const call = this.currentCall
      return !!call && call.status === 'connected' && !call.held && !call.read_only
        && !this.isCallEnding(call.call_id)
    },
    mediaReady(state) {
      return state.mediaState === 'connected'
    },
    secureContext() {
      return typeof window !== 'undefined' && window.location.protocol === 'https:' && window.isSecureContext
    }
  },
  actions: {
    async initialize() {
      if (this.initialized) return
      this.initialized = true
      this.loading = true
      this.restoreControl()
      this.ensureMediaController()
      const session = ++this.sessionRevision
      try {
        await this.refresh()
      } catch (error) {
        if (this.sessionRevision === session) this.error = phoneErrorMessage(error, t('calls.store.loadFailed'))
      }
      if (this.sessionRevision !== session) return
      this.loading = false
      this.startEventStream()
      this.startClock()
    },

    dispose() {
      this.sessionRevision += 1
      this.callsSnapshotSequence += 1
      this.calls = []
      this.history = []
      this.devices = []
      this.lastEventId = 0
      this.loading = false
      this.listening = false
      eventListener?.stop()
      eventListener = null
      if (clockTimer !== null) window.clearInterval(clockTimer)
      clockTimer = null
      mediaController?.close()
      mediaController = null
      this.mediaState = 'idle'
      this.mediaMode = 'none'
      this.endingCallIds = []
      this.initialized = false
    },

    async refresh() {
      await Promise.all([this.refreshActiveCalls(), this.refreshDetails()])
    },

    async refreshDetails() {
      const session = this.sessionRevision
      const [, history] = await Promise.all([this.refreshDevices(), phoneService.history()])
      if (this.sessionRevision !== session) return
      this.history = history
    },

    invalidateDeviceRequests() {
      this.deviceRequestSequence += 1
    },

    async refreshDevices(signal?: AbortSignal) {
      const session = this.sessionRevision
      const sequence = ++this.deviceRequestSequence
      const stale = () => signal?.aborted || this.sessionRevision !== session
        || this.deviceRequestSequence !== sequence
      try {
        const devices = await phoneService.devices(signal)
        if (stale()) return false
        this.devices = devices
        return true
      } catch (error) {
        if (stale()) return false
        throw error
      }
    },

    async refreshActiveCalls() {
      const revision = this.callsRevision
      const sequence = ++this.callsSnapshotSequence
      const calls = await phoneService.active(this.lease)
      if (revision !== this.callsRevision || sequence !== this.callsSnapshotSequence) return false
      const owned = this.mediaId && this.calls.some(call => call.media_id === this.mediaId)
      this.applyCallsSnapshot(calls)
      if (owned && !calls.some(call => call.media_id === this.mediaId)) this.releaseMedia()
      this.endingCallIds = this.endingCallIds.filter((id) => calls.some((call) => call.call_id === id))
      return true
    },

    async syncActiveCalls() {
      const session = this.sessionRevision
      try {
        return await this.refreshActiveCalls()
      } catch (error) {
        if (this.sessionRevision === session) this.eventError = phoneErrorMessage(error, t('calls.store.syncFailed'))
        return false
      }
    },

    applyCallsSnapshot(calls: PhoneCall[]) {
      this.calls = calls.map((call) => normalizeCallOwnership(call, this.mediaId))
    },

    async enableMedia() {
      return this.refreshCurrentMedia('two-way')
    },

    async enableListenOnlyMedia() {
      return this.refreshCurrentMedia('listen-only')
    },

    async refreshCurrentMedia(mode: Exclude<PhoneMediaMode, 'none'>) {
      const current = this.currentCall
      const previous: SavedPhoneControl = { mediaId: this.mediaId, lease: this.lease }
      const prepared = mode === 'two-way'
        ? await this.prepareMedia()
        : await this.prepareReceiveOnlyMedia()
      if (!current || !shouldRefreshCallMedia(current, prepared.mediaId)) return
      try {
        const result = await phoneService.refreshMedia(current.call_id, prepared.mediaId, previous.lease)
        this.lease = result.lease
        this.upsertCall(result.call)
        this.saveControl()
      } catch (error) {
        this.restoreSavedControl(previous)
        throw error
      }
    },

    async takeOver(call: PhoneCall, mode: Exclude<PhoneMediaMode, 'none'> = 'two-way') {
      const prepared = mode === 'listen-only'
        ? await this.prepareReceiveOnlyMedia()
        : await this.prepareMedia()
      try {
        const result = await phoneService.refreshMedia(call.call_id, prepared.mediaId, '', true)
        this.lease = result.lease
        this.upsertCall(result.call)
        this.saveControl()
      } catch (error) {
        this.releaseMedia()
        throw error
      }
    },

    async startCall(deviceId: string, callee: string) {
      return this.startCallWithMode(deviceId, callee, 'two-way')
    },

    async startListenOnlyCall(deviceId: string, callee: string) {
      return this.startCallWithMode(deviceId, callee, 'listen-only')
    },

    async startCallWithMode(
      deviceId: string,
      callee: string,
      mode: Exclude<PhoneMediaMode, 'none'>
    ) {
      this.error = ''
      if (this.calls.some((call) => ACTIVE_STATUSES.has(call.status) && !call.read_only)) {
        throw new Error(t('calls.store.alreadyActive'))
      }
      const media = mode === 'two-way'
        ? await this.prepareMedia()
        : await this.prepareReceiveOnlyMedia()
      try {
        const call = await phoneService.startCall(deviceId, callee, media.mediaId, media.lease)
        this.upsertCall(call)
        return call
      } catch (error) {
        this.releaseMedia()
        throw error
      }
    },

    async answer(call: PhoneCall) {
      const media = await this.prepareMedia()
      try {
        const answered = await phoneService.answer(call.call_id, media.mediaId, media.lease)
        this.upsertCall(answered)
      } catch (error) {
        this.releaseMedia()
        throw error
      }
    },

    async answerListenOnly(call: PhoneCall) {
      const media = await this.prepareReceiveOnlyMedia()
      try {
        const answered = await phoneService.answer(call.call_id, media.mediaId, media.lease)
        this.upsertCall(answered)
      } catch (error) {
        this.releaseMedia()
        throw error
      }
    },

    async reject(call: PhoneCall) {
      const media = await this.prepareControlMedia()
      await phoneService.reject(call.call_id, media.mediaId, media.lease)
      this.releaseMedia()
    },

    async hangup(call?: PhoneCall) {
      const target = call || this.currentCall
      if (!target || this.isCallEnding(target.call_id)) return
      this.endingCallIds = [...this.endingCallIds, target.call_id]
      try {
        await phoneService.hangup(target.call_id, this.lease)
        this.removeCall(target.call_id)
        this.clearEndingCall(target.call_id)
        if (target.media_id === this.mediaId) this.releaseMedia()
        void this.reloadHistory()
      } catch (error) {
        this.clearEndingCall(target.call_id)
        throw error
      }
    },

    async sendDTMF(digit: string) {
      const call = this.currentCall
      if (!call) throw new Error(t('calls.store.noActiveCall'))
      if (!this.canSendDTMF) throw new Error(t('calls.store.cannotSendDtmf'))
      await phoneService.dtmf(call.call_id, digit, this.lease)
    },

    async toggleHold() {
      const call = this.currentCall
      if (!call || call.status !== 'connected' || call.read_only) return
      if (call.held) {
        await phoneService.resume(call.call_id, this.lease)
        this.upsertCall({ ...call, held: false })
        return
      }
      await phoneService.hold(call.call_id, this.lease)
      this.upsertCall({ ...call, held: true })
    },

    toggleMute() {
      if (this.mediaMode !== 'two-way') return
      this.muted = !this.muted
      mediaController?.setMuted(this.muted)
    },

    clearError() {
      this.error = ''
    },

    clearEndingCall(callId: string) {
      this.endingCallIds = this.endingCallIds.filter((value) => value !== callId)
    },

    async recordingURL(name: string) {
      const blob = await phoneService.recording(name)
      return URL.createObjectURL(blob)
    },

    ensureMediaController() {
      if (mediaController) return
      mediaController = new PhoneMediaController({
        onState: (state) => { this.mediaState = state },
        onError: (message) => { this.error = message }
      })
    },

    hasReusableMedia(mode: Exclude<PhoneMediaMode, 'none'>) {
      return this.mediaReady && !!this.mediaId && !!this.lease && this.mediaMode === mode
    },

    async prepareMedia() {
      if (this.hasReusableMedia('two-way')) {
        return { mediaId: this.mediaId, lease: this.lease }
      }
      this.ensureMediaController()
      this.error = ''
      try {
        const prepared = await mediaController!.prepare()
        this.mediaId = prepared.mediaId
        this.lease = prepared.lease
        this.mediaMode = 'two-way'
        this.muted = false
        this.saveControl()
        return prepared
      } catch (error) {
        this.error = phoneErrorMessage(error, t('calls.store.mediaEnableFailed'))
        throw error
      }
    },

    async prepareControlMedia() {
      return this.prepareReceiveOnlyMedia()
    },

    async prepareReceiveOnlyMedia() {
      if (this.hasReusableMedia('listen-only')) {
        return { mediaId: this.mediaId, lease: this.lease }
      }
      this.ensureMediaController()
      const prepared = await mediaController!.prepare({ microphone: false })
      this.mediaId = prepared.mediaId
      this.lease = prepared.lease
      this.mediaMode = 'listen-only'
      this.saveControl()
      return prepared
    },

    upsertCall(call: PhoneCall) {
      const normalized = normalizeCallOwnership(call, this.mediaId)
      const index = this.calls.findIndex((item) => item.call_id === call.call_id)
      if (index >= 0) this.calls = this.calls.map((item, position) => position === index ? normalized : item)
      else this.calls = [normalized, ...this.calls]
      this.callsRevision += 1
    },

    removeCall(callId: string) {
      const calls = this.calls.filter((call) => call.call_id !== callId)
      if (calls.length !== this.calls.length) this.calls = calls
      // An end/removal observation is a state barrier even when this tab never saw
      // the call. Otherwise an older in-flight active snapshot can resurrect it.
      this.callsRevision += 1
    },

    handleEvent(event: PhoneEvent, firstOnStream = false) {
      if (!firstOnStream && event.id === this.lastEventId) return
      this.lastEventId = event.id
      const ended = event.type === 'call_ended' || !ACTIVE_STATUSES.has(event.call.status)
      if (ended) this.removeCall(event.call.call_id)
      else this.upsertCall(event.call)
      if (event.type === 'call_ended') {
        this.clearEndingCall(event.call.call_id)
        if (event.call.media_id === this.mediaId) this.releaseMedia()
        void this.reloadHistory()
      } else if (event.type === 'recording_ready' || event.type === 'recording_failed') {
        void this.reloadHistory()
      } else if (event.type === 'media_disconnected' && event.call.media_id === this.mediaId) {
        this.error = t('calls.store.mediaDisconnected')
      }
    },

    startEventStream() {
      if (this.listening) return
      this.listening = true
      const session = this.sessionRevision
      let firstOnStream = false
      eventListener = new PhoneEventListener({
        cursor: () => this.lastEventId,
        onEvent: (event) => {
          if (this.sessionRevision !== session) return
          this.handleEvent(event, firstOnStream)
          firstOnStream = false
        },
        onError: (message) => {
          this.eventError = message
          void this.refresh().catch((error) => {
            this.eventError = phoneErrorMessage(error, message)
          })
        },
        onOpen: async (backlogEnd) => {
          if (this.sessionRevision !== session) return false
          // The server filters the cursor on subscribe. After a restart its
          // first live event can reuse the previous stream's last ID.
          firstOnStream = true
          this.eventError = ''
          void this.refreshDetails().catch((error) => {
            if (this.sessionRevision === session) this.eventError = phoneErrorMessage(error, t('calls.store.syncFailed'))
          })
          if (!await this.syncActiveCalls()) return false
          if (backlogEnd) this.lastEventId = backlogEnd
          return true
        }
      })
      eventListener.start()
    },

    async reloadHistory() {
      try {
        this.history = await phoneService.history()
      } catch (error) {
        this.error = phoneErrorMessage(error, t('calls.store.historyLoadFailed'))
      }
    },

    async deleteHistory(ids: number[]) {
      const selected = [...new Set(ids.filter((id) => Number.isSafeInteger(id) && id > 0))]
      if (!selected.length) throw new Error(t('calls.store.selectRecords'))
      const deleted = await phoneService.deleteHistory(selected)
      const selectedIDs = new Set(selected)
      this.history = this.history.filter((record) => !selectedIDs.has(record.id))
      return deleted
    },

    startClock() {
      if (clockTimer !== null) return
      clockTimer = window.setInterval(() => { this.now = Date.now() }, 1_000)
    },

    restoreControl() {
      const saved = readPhoneControl()
      this.mediaId = saved.mediaId
      this.lease = saved.lease
    },

    saveControl() {
      savePhoneControl({ mediaId: this.mediaId, lease: this.lease })
    },

    restoreSavedControl(control: SavedPhoneControl) {
      mediaController?.close()
      mediaController = null
      this.mediaId = control.mediaId
      this.lease = control.lease
      this.mediaState = 'idle'
      this.mediaMode = 'none'
      this.muted = false
      this.saveControl()
    },

    releaseMedia() {
      mediaController?.close()
      mediaController = null
      this.mediaId = ''
      this.lease = ''
      this.calls = this.calls.map((call) => normalizeCallOwnership(call, ''))
      this.callsRevision += 1
      this.mediaState = 'idle'
      this.mediaMode = 'none'
      this.muted = false
      savePhoneControl({ mediaId: '', lease: '' })
    }
  }
})
