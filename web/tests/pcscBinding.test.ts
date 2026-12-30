import test from 'node:test'
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { bindingLabel, pcscBinding, readerLabel, rebindableReaders } from '../src/utils/pcscBinding'
import type { DiscoveredDevice } from '../src/types/api'

const read = (path: string) => readFile(new URL(`../src/${path}`, import.meta.url), 'utf8')
const reader = {
  hardware_kind: 'pcsc' as const,
  control_path: 'Example Reader 01 00',
  reader_name: 'Example Reader 01 00',
  usb_path: '5-4',
  stable_usb_path: '0000:00:14.0/usb2/4'
}

test('a new reader is bound by its stable path, or by the sysfs name when it has none', () => {
  assert.deepEqual(pcscBinding(reader), {
    pcsc_reader_name: 'Example Reader 01 00',
    pcsc_usb_path: '0000:00:14.0/usb2/4'
  })
  assert.equal(pcscBinding({ ...reader, stable_usb_path: undefined }).pcsc_usb_path, '5-4')
})

test('the add dialog saves the stable binding', async () => {
  assert.match(await read('views/Devices.vue'), /Object\.assign\(addConfig\.value, pcscBinding\(d\)\)/)
})

test('a device can be rebound to a free reader or its own, not to another device\'s reader or a modem', () => {
  const found = [
    { discovery_key: 'free', hardware_kind: 'pcsc', configured: false },
    { discovery_key: 'own', hardware_kind: 'pcsc', configured: true, configured_id: 'reader-a' },
    { discovery_key: 'taken', hardware_kind: 'pcsc', configured: true, configured_id: 'reader-b' },
    { discovery_key: 'modem', mode: 'qmi', configured: false }
  ] as DiscoveredDevice[]
  assert.deepEqual(rebindableReaders(found, 'reader-a').map((item) => item.discovery_key), ['free', 'own'])
})

test('the config tab writes the chosen reader into the config that Save sends', async () => {
  const tab = await read('components/DeviceConfigTab.vue')
  assert.match(tab, /@change="rebindReader"/)
  assert.match(tab, /Object\.assign\(props\.editConfig, pcscBinding\(reader\)\)/)
})

test('only the latest reader scan is shown, and only it asks for card details', async () => {
  const tab = await read('components/DeviceConfigTab.vue')
  assert.match(tab, /listDiscovered\(true\)\s+if \(request !== discoverRequest\) return/)
  assert.match(tab, /onBeforeUnmount\(\(\) => \{ discoverRequest\+\+ \}\)/)
  assert.match(await read('views/Devices.vue'), /<DeviceConfigTab\s+v-else\s+:key="editConfig\?\.id"/)
  assert.match(await read('stores/devices.ts'), /listDiscovered\(\)/)
})

test('a reader is shown by its card and port, without the controller path', () => {
  const card = { ...reader, card_present: true } as DiscoveredDevice
  const at = 'Example Reader 01 00 · 插口 4'
  for (const [fields, want] of [
    [{ card_operator: 'Operator A', phone_tail: '1234', iccid_tail: '1111' }, `Operator A · 尾号 1234 · ${at}`],
    [{ card_operator: 'Operator A', iccid_tail: '1111' }, `Operator A · ICCID 尾号 1111 · ${at}`],
    [{ phone_tail: '1234', iccid_tail: '1111' }, `尾号 1234 · ${at}`],
    [{ iccid_tail: '1111' }, `ICCID 尾号 1111 · ${at}`],
    [{}, `卡片无法读取 · ${at}`],
    [{ card_present: false }, `未插卡 · ${at}`]
  ] as const) assert.equal(readerLabel({ ...card, ...fields }), want)
})

test('the current binding shows the port number of every path form', () => {
  assert.equal(bindingLabel('Reader', '0000:00:14.0/usb2/4.2'), 'Reader · 插口 4.2')
  assert.equal(bindingLabel('Reader', '5-4'), 'Reader · 插口 4')
  assert.equal(bindingLabel('Reader 01 00', 'pcsc:Reader 01 00'), 'Reader 01 00')
  assert.equal(bindingLabel('Reader', undefined), 'Reader')
})
