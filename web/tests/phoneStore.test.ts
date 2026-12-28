import assert from 'node:assert/strict'
import test from 'node:test'
import { setLocale } from '../src/i18n/index.ts'
import { createPinia, setActivePinia } from 'pinia'
import { phoneService, type PhoneCall, type PhoneDevice, type PhoneEvent, type PhoneRecord } from '../src/services/phone'
import { usePhoneStore } from '../src/stores/phone'
import {
  formatCallTime,
  normalizeCallOwnership,
  phoneCallStatusLabel,
  phoneErrorMessage,
  phoneRecordStatusLabel,
  shouldRefreshCallMedia
} from '../src/utils/phone'

function call(mediaId: string, overrides: Partial<PhoneCall> = {}): PhoneCall {
  return {
    call_id: 'call-1',
    device_id: 'wwan1',
    direction: 'outbound',
    peer: '888',
    status: 'connected',
    media_id: mediaId,
    started_at: '2026-08-13T12:00:00Z',
    read_only: false,
    ...overrides
  }
}

function event(id: number, value: PhoneCall): PhoneEvent {
  return { id, type: 'call_connected', call: value, time: '2026-08-13T12:00:00Z' }
}

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((done) => { resolve = done })
  return { promise, resolve }
}

async function withRefreshServices(
  active: () => Promise<PhoneCall[]>,
  run: () => Promise<void>
) {
  const originalDevices = phoneService.devices
  const originalActive = phoneService.active
  const originalHistory = phoneService.history
  phoneService.devices = async () => []
  phoneService.active = active
  phoneService.history = async () => []
  try {
    await run()
  } finally {
    phoneService.devices = originalDevices
    phoneService.active = originalActive
    phoneService.history = originalHistory
  }
}

test('normalizes broadcast ownership against the tab media session', () => {
  assert.equal(normalizeCallOwnership(call('other'), 'ours').read_only, true)
  assert.equal(normalizeCallOwnership(call('ours', { read_only: true }), 'ours').read_only, false)
  assert.equal(normalizeCallOwnership(call('', { read_only: false }), 'ours').read_only, false)
})

test('failed dial keeps the broadcast call visible and requires takeover after media release', () => {
  setActivePinia(createPinia())
  const store = usePhoneStore()
  store.mediaId = 'ours'
  store.lease = 'lease'
  store.handleEvent(event(1, call('ours', { status: 'calling' })))
  assert.equal(store.currentCall?.read_only, false)
  store.releaseMedia()
  assert.equal(store.calls.length, 1)
  assert.equal(store.currentCall?.read_only, true)
  assert.equal(store.lease, '')
})

test('store ignores replayed events and never grants another media session control', () => {
  setActivePinia(createPinia())
  const store = usePhoneStore()
  store.mediaId = 'ours'
  store.handleEvent(event(10, call('other')))
  assert.equal(store.calls[0].read_only, true)
  store.handleEvent(event(10, call('ours')))
  assert.equal(store.calls[0].media_id, 'other')
  store.handleEvent(event(11, call('ours')))
  assert.equal(store.calls[0].read_only, false)
})

test('removes an incoming call even when call_ended still says ringing', () => {
  setActivePinia(createPinia())
  const store = usePhoneStore()
  store.mediaId = 'media-1'
  store.handleEvent({
    id: 1,
    type: 'incoming_call',
    call: call('media-1', { direction: 'inbound', status: 'ringing', peer: '+15550001' }),
    time: '2026-08-13T12:00:00Z'
  })
  assert.equal(store.calls.length, 1)
  store.handleEvent({
    id: 2,
    type: 'call_ended',
    call: call('media-1', { direction: 'inbound', status: 'ringing', peer: '+15550001' }),
    time: '2026-08-13T12:00:20Z'
  })
  assert.equal(store.calls.length, 0)
})

test('applies call_ended after the event stream restarts with lower ids', () => {
  setActivePinia(createPinia())
  const store = usePhoneStore()
  store.mediaId = 'media-1'
  store.calls = [call('media-1')]
  store.endingCallIds = ['call-1']
  store.lastEventId = 9
  store.handleEvent({
    id: 1,
    type: 'call_ended',
    call: call('media-1', { status: 'completed' }),
    time: '2026-08-13T12:01:00Z'
  })
  assert.equal(store.calls.length, 0)
  assert.equal(store.lastEventId, 1)
  assert.equal(store.isCallEnding('call-1'), false)
})

test('accepts a reused first event ID after reconnect and deduplicates within that stream', async () => {
  await withRefreshServices(async () => [], async () => {
    setActivePinia(createPinia())
    const store = usePhoneStore()
    store.lastEventId = 1
    const original = phoneService.events
    const delivered = deferred<number>()
    phoneService.events = async (cursor, signal, emit, open) => {
      await open!(0)
      const ringing = call('', { direction: 'inbound', status: 'ringing' })
      emit({ ...event(1, ringing), type: 'incoming_call' })
      emit(event(1, call('duplicate')))
      delivered.resolve(cursor)
      await new Promise<void>((resolve) => signal.addEventListener('abort', () => resolve(), { once: true }))
    }
    try {
      store.startEventStream()
      assert.equal(await delivered.promise, 1)
      assert.equal(store.calls.length, 1)
      assert.equal(store.calls[0].status, 'ringing')
    } finally {
      store.dispose()
      phoneService.events = original
    }
  })
})

test('does not let an in-flight active snapshot overwrite a newer SSE state', async () => {
  const pending = deferred<PhoneCall[]>()
  await withRefreshServices(() => pending.promise, async () => {
    setActivePinia(createPinia())
    const store = usePhoneStore()
    store.calls = [call('media-1', { status: 'ringing' })]
    const refresh = store.refresh()
    store.handleEvent(event(1, call('media-1', { status: 'connected' })))
    pending.resolve([call('media-1', { status: 'ringing' })])
    await refresh
    assert.equal(store.calls[0]?.status, 'connected')
  })
})

test('applies an active snapshot when no local call mutation happened', async () => {
  await withRefreshServices(async () => [], async () => {
    setActivePinia(createPinia())
    const store = usePhoneStore()
    store.calls = [call('media-1')]
    await store.refresh()
    assert.equal(store.calls.length, 0)
  })
})

test('does not resurrect a call ended while an active snapshot was in flight', async () => {
  const pending = deferred<PhoneCall[]>()
  await withRefreshServices(() => pending.promise, async () => {
    setActivePinia(createPinia())
    const store = usePhoneStore()
    store.calls = [call('media-1', { status: 'connected' })]
    const refresh = store.refresh()
    store.handleEvent({
      id: 1,
      type: 'call_ended',
      call: call('media-1', { status: 'completed' }),
      time: '2026-08-13T12:01:00Z'
    })
    pending.resolve([call('media-1', { status: 'connected' })])
    await refresh
    assert.equal(store.calls.length, 0)
  })
})

test('does not resurrect an ended call that was never present in this tab', async () => {
  const pending = deferred<PhoneCall[]>()
  await withRefreshServices(() => pending.promise, async () => {
    setActivePinia(createPinia())
    const store = usePhoneStore()
    const unseen = call('other-tab', { call_id: 'unseen-call', status: 'ringing', read_only: true })
    const refresh = store.refresh()
    store.handleEvent({
      id: 1,
      type: 'call_ended',
      call: { ...unseen, status: 'completed' },
      time: '2026-08-13T12:01:00Z'
    })
    pending.resolve([unseen])
    await refresh
    assert.equal(store.calls.length, 0)
  })
})

test('toggleHold keeps mute local and only talks to IMS hold APIs', async () => {
  const originalHold = phoneService.hold
  const originalResume = phoneService.resume
  const calls: string[] = []
  phoneService.hold = async (callId) => { calls.push(`hold:${callId}`) }
  phoneService.resume = async (callId) => { calls.push(`resume:${callId}`) }
  try {
    setActivePinia(createPinia())
    const store = usePhoneStore()
    store.lease = 'lease-1'
    store.mediaId = 'media-1'
    store.mediaMode = 'two-way'
    store.calls = [call('media-1')]
    await store.toggleHold()
    assert.equal(store.currentCall?.held, true)
    assert.deepEqual(calls, ['hold:call-1'])
    await store.toggleHold()
    assert.equal(store.currentCall?.held, false)
    assert.deepEqual(calls, ['hold:call-1', 'resume:call-1'])
    store.toggleMute()
    assert.equal(store.muted, true)
  } finally {
    phoneService.hold = originalHold
    phoneService.resume = originalResume
  }
})

test('listen-only mode cannot be presented as a muteable microphone', () => {
  setActivePinia(createPinia())
  const store = usePhoneStore()
  store.mediaMode = 'listen-only'
  store.toggleMute()
  assert.equal(store.muted, false)
  store.mediaMode = 'two-way'
  store.toggleMute()
  assert.equal(store.muted, true)
})

test('media reuse requires the requested privacy mode to match', () => {
  setActivePinia(createPinia())
  const store = usePhoneStore()
  store.mediaState = 'connected'
  store.mediaId = 'media-1'
  store.lease = 'lease-1'
  store.mediaMode = 'two-way'
  assert.equal(store.hasReusableMedia('two-way'), true)
  assert.equal(store.hasReusableMedia('listen-only'), false)
  store.mediaMode = 'listen-only'
  assert.equal(store.hasReusableMedia('listen-only'), true)
  assert.equal(store.hasReusableMedia('two-way'), false)
})

test('outbound calls prepare the explicitly selected media mode', async () => {
  const originalStartCall = phoneService.startCall
  const mediaRequests: string[] = []
  phoneService.startCall = async (_deviceId, callee, mediaId) => {
    mediaRequests.push(mediaId)
    return call(mediaId, { call_id: `call-${mediaId}`, peer: callee, status: 'calling' })
  }

  try {
    setActivePinia(createPinia())
    const listenStore = usePhoneStore()
    let listenPreparations = 0
    let microphonePreparations = 0
    listenStore.prepareReceiveOnlyMedia = async () => {
      listenPreparations += 1
      return { mediaId: 'listen-media', lease: 'listen-lease' }
    }
    listenStore.prepareMedia = async () => {
      microphonePreparations += 1
      return { mediaId: 'two-way-media', lease: 'two-way-lease' }
    }
    await listenStore.startListenOnlyCall('wwan1', '888')
    assert.equal(listenPreparations, 1)
    assert.equal(microphonePreparations, 0)

    setActivePinia(createPinia())
    const twoWayStore = usePhoneStore()
    twoWayStore.prepareReceiveOnlyMedia = async () => {
      listenPreparations += 1
      return { mediaId: 'unexpected-listen', lease: 'unexpected-lease' }
    }
    twoWayStore.prepareMedia = async () => {
      microphonePreparations += 1
      return { mediaId: 'two-way-media', lease: 'two-way-lease' }
    }
    await twoWayStore.startCall('wwan1', '888')
    assert.equal(listenPreparations, 1)
    assert.equal(microphonePreparations, 1)
    assert.deepEqual(mediaRequests, ['listen-media', 'two-way-media'])
  } finally {
    phoneService.startCall = originalStartCall
  }
})

test('listen-only outbound releases its media when call creation fails', async () => {
  const originalStartCall = phoneService.startCall
  phoneService.startCall = async () => {
    throw new Error('IMS rejected the call')
  }

  try {
    setActivePinia(createPinia())
    const store = usePhoneStore()
    let releases = 0
    store.prepareReceiveOnlyMedia = async () => ({ mediaId: 'listen-media', lease: 'listen-lease' })
    store.releaseMedia = () => { releases += 1 }

    await assert.rejects(store.startListenOnlyCall('wwan1', '888'), /IMS rejected the call/)
    assert.equal(releases, 1)
    assert.equal(store.calls.length, 0)
  } finally {
    phoneService.startCall = originalStartCall
  }
})

test('surfaces API error messages without hiding the underlying failure', () => {
  const error = { response: { data: { message: 'phone: media session is unavailable' } } }
  assert.equal(phoneErrorMessage(error, 'fallback'), 'phone: media session is unavailable')
  assert.equal(phoneErrorMessage(new Error('network down'), 'fallback'), 'network down')
  assert.equal(
    phoneErrorMessage(new Error('voice: hold is not aligned to 24.229/24.610 on the live network'), '保持失败'),
    '保持未对齐，暂不可用'
  )
})

test('hangup success drops the local call without waiting for events and ignores a second click', async () => {
  const originalHangup = phoneService.hangup
  let requests = 0
  let hangupStarted: ((value?: unknown) => void) | undefined
  phoneService.hangup = () => {
    requests += 1
    return new Promise((resolve) => { hangupStarted = resolve })
  }

  try {
    setActivePinia(createPinia())
    const store = usePhoneStore()
    const active = call('media-1')
    store.calls = [active]
    store.mediaId = 'media-1'
    store.lease = 'lease-1'
    let releases = 0
    store.releaseMedia = () => { releases += 1 }
    store.reloadHistory = async () => {}

    const first = store.hangup(active)
    await store.hangup(active)
    assert.equal(requests, 1)
    assert.equal(store.isCallEnding(active.call_id), true)
    hangupStarted?.()
    await first
    assert.equal(store.isCallEnding(active.call_id), false)
    assert.equal(store.calls.length, 0)
    assert.equal(releases, 1)
  } finally {
    phoneService.hangup = originalHangup
  }
})

test('clears the ending state but keeps the call when hangup fails', async () => {
  const originalHangup = phoneService.hangup
  phoneService.hangup = async () => { throw new Error('BYE rejected') }

  try {
    setActivePinia(createPinia())
    const store = usePhoneStore()
    const active = call('media-1')
    store.calls = [active]

    await assert.rejects(store.hangup(active), /BYE rejected/)
    assert.equal(store.isCallEnding(active.call_id), false)
    assert.equal(store.calls.length, 1)
  } finally {
    phoneService.hangup = originalHangup
  }
})

test('labels pending and ended calls from their real lifecycle data', () => {
  const active = call('media-1')
  const record = (endReason?: string): PhoneRecord => ({
    id: 1,
    call_id: active.call_id,
    device_id: active.device_id,
    direction: active.direction,
    peer: active.peer,
    status: 'completed',
    started_at: active.started_at,
    ended_at: '2026-08-13T12:01:00Z',
    duration_seconds: 60,
    end_reason: endReason
  })

  assert.equal(phoneCallStatusLabel(active), '通话中')
  assert.equal(phoneCallStatusLabel({ ...active, status: 'waiting' }), '呼叫等待')
  assert.equal(phoneCallStatusLabel({ ...active, held: true }), '保持中')
  assert.equal(phoneCallStatusLabel(active, true), '挂断中')
  assert.equal(phoneRecordStatusLabel(record('local_hangup')), '已挂断')
  assert.equal(phoneRecordStatusLabel(record('remote_bye')), '对方已挂断')
  assert.equal(phoneRecordStatusLabel(record()), '已结束')
})

test('history deletion mutates local state only after the server succeeds', async () => {
  const originalDelete = phoneService.deleteHistory
  const records: PhoneRecord[] = [1, 2].map((id) => ({
    id,
    call_id: `call-${id}`,
    device_id: 'wwan1',
    direction: 'outbound',
    peer: '888',
    status: 'completed',
    started_at: '2026-08-13T12:00:00Z',
    duration_seconds: 10
  }))
  try {
    setActivePinia(createPinia())
    const store = usePhoneStore()
    store.history = records
    phoneService.deleteHistory = async () => { throw new Error('database unavailable') }
    await assert.rejects(store.deleteHistory([1]), /database unavailable/)
    assert.deepEqual(store.history.map((record) => record.id), [1, 2])

    phoneService.deleteHistory = async () => 1
    assert.equal(await store.deleteHistory([1, 1, 0]), 1)
    assert.deepEqual(store.history.map((record) => record.id), [2])
  } finally {
    phoneService.deleteHistory = originalDelete
  }
})

test('keeps a waiting second call in the active list', () => {
  setActivePinia(createPinia())
  const store = usePhoneStore()
  store.mediaId = 'media-1'
  store.handleEvent(event(1, call('media-1')))
  store.handleEvent({
    id: 2,
    type: 'call_waiting',
    call: call('', { call_id: 'wait-1', status: 'waiting', direction: 'inbound', peer: '+15550002' }),
    time: '2026-08-13T12:01:00Z'
  })
  assert.equal(store.calls.some((item) => item.call_id === 'wait-1' && item.status === 'waiting'), true)
})

test('refreshes ringing outbound media but leaves an unclaimed incoming call unattached', () => {
  assert.equal(shouldRefreshCallMedia(call('old', { status: 'ringing' }), 'new'), true)
  assert.equal(shouldRefreshCallMedia(call('', { direction: 'inbound', status: 'ringing' }), 'new'), false)
  assert.equal(shouldRefreshCallMedia(call('old', { direction: 'inbound', status: 'ringing' }), 'new'), true)
  assert.equal(shouldRefreshCallMedia(call('new'), 'new'), false)
})

test('phone status and timestamps follow locale switches', () => {
  const active = call('browser-a')
  const timestamp = active.started_at
  const options = { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' } as const
  try {
    setLocale('en')
    assert.equal(phoneCallStatusLabel(active), 'On call')
    assert.equal(formatCallTime(timestamp), new Intl.DateTimeFormat('en-US', options).format(new Date(timestamp)))
    setLocale('zh-CN')
    assert.equal(phoneCallStatusLabel(active), '通话中')
    assert.equal(formatCallTime(timestamp), new Intl.DateTimeFormat('zh-CN', options).format(new Date(timestamp)))
  } finally {
    setLocale('zh-CN')
  }
})

test('an empty active response clears a stale call even when history fails', async () => {
  await withRefreshServices(async () => [], async () => {
    setActivePinia(createPinia())
    const store = usePhoneStore()
    store.calls = [call('old', { status: 'calling' })]
    store.mediaId = 'old'
    store.lease = 'lease'
    store.endingCallIds = ['call-1']
    phoneService.history = async () => { throw new Error('history unavailable') }
    await assert.rejects(store.refresh(), /history unavailable/)
    assert.equal(store.currentCall, undefined)
    assert.deepEqual(store.endingCallIds, [])
    assert.equal(store.lease, '')
  })
})

test('refreshDevices reloads device changes when returning to the phone page', async () => {
  const originalDevices = phoneService.devices
  const device: PhoneDevice = {
    id: 'reader-1', name: 'SIM reader', iccid: '', voice: { ready: true }, phone_mode: 'wifi'
  }
  try {
    phoneService.devices = async () => [device]
    setActivePinia(createPinia())
    const store = usePhoneStore()
    store.devices = []

    await store.refreshDevices()

    assert.deepEqual(store.devices, [device])
  } finally {
    phoneService.devices = originalDevices
  }
})

test('resume supersedes an older request and disposal invalidates a pending response', async () => {
  const pending = deferred<PhoneCall[]>()
  await withRefreshServices(() => pending.promise, async () => {
    setActivePinia(createPinia())
    const store = usePhoneStore()
    store.calls = [call('old')]
    const first = store.refreshActiveCalls()
    phoneService.active = async () => []
    assert.equal(await store.syncActiveCalls(), true)
    pending.resolve([call('old')])
    await first
    assert.equal(store.currentCall, undefined)
    const late = deferred<PhoneCall[]>()
    phoneService.active = () => late.promise
    const resume = store.syncActiveCalls()
    store.dispose()
    late.resolve([call('late')])
    assert.equal(await resume, false)
    assert.equal(store.currentCall, undefined)
  })
})

test('late device list cannot overwrite a newer mode or a newer page refresh', async () => {
  await withRefreshServices(async () => [], async () => {
    setActivePinia(createPinia())
    const store = usePhoneStore()
    const stale: PhoneDevice = {
      id: 'wwan0', name: 'Modem', iccid: '', voice: { ready: true }, phone_mode: 'wifi'
    }
    for (const initial of ['page', 'details']) {
      const pending = deferred<PhoneDevice[]>()
      phoneService.devices = () => pending.promise
      const old = initial === 'page' ? store.refreshDevices() : store.refreshDetails()
      phoneService.devices = async () => [{ ...stale, phone_mode: 'volte' }]
      if (initial === 'page') await store.refreshDetails()
      else await store.refreshDevices()
      pending.resolve([stale])
      await old
      assert.equal(store.devices[0]?.phone_mode, 'volte')
    }
  })
})

test('device refresh ignores cancelled, superseded and disposed requests', async () => {
  await withRefreshServices(async () => [], async () => {
    setActivePinia(createPinia())
    const store = usePhoneStore()
    const pending = deferred<PhoneDevice[]>()
    phoneService.devices = () => pending.promise
    const controller = new AbortController()
    const cancelled = store.refreshDevices(controller.signal)
    controller.abort()
    pending.resolve([])
    assert.equal(await cancelled, false)

    const delayed = deferred<PhoneDevice[]>()
    phoneService.devices = () => delayed.promise
    const outdated = store.refreshDevices()
    store.invalidateDeviceRequests()
    delayed.resolve([])
    assert.equal(await outdated, false)

    const late = store.refreshDevices()
    store.dispose()
    assert.equal(await late, false)
    phoneService.devices = async () => { throw new Error('device error') }
    await assert.rejects(store.refreshDevices(), /device error/)
  })
})
