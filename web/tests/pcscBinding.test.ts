import test from 'node:test'
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { pcscBinding } from '../src/utils/pcscBinding'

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
