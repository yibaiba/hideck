import test from 'node:test'
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { en, zhCN } from '../src/i18n/messages/deviceOps'

const component = await readFile(
  new URL('../src/components/DeviceConfigTab.vue', import.meta.url),
  'utf8'
)
const view = await readFile(new URL('../src/views/Devices.vue', import.meta.url), 'utf8')
const service = await readFile(new URL('../src/services/devices.ts', import.meta.url), 'utf8')

test('PCSC PIN retry is an explicit confirmed action', () => {
  assert.match(component, /v-if="isPCSCBackend"[^>]+@click="emit\('retryPin'\)"/)
  assert.match(view, /async function retrySIMPin\(\) \{[^]*?if \(editDirty\.value\)[^]*?ElMessageBox\.confirm\(\s*t\('deviceOps\.devices\.retrySimPinWarning'\),\s*t\('deviceOps\.devices\.retrySimPin'\),[^]*?type: 'warning'[^]*?if \(!confirmed\) return[^]*?devicesService\.retrySIMPin\(id\)/)
  assert.match(zhCN.deviceOps.devices.retrySimPinWarning, /如果 PIN 仍不正确，可能消耗一次剩余尝试次数/)
  assert.match(en.deviceOps.devices.retrySimPinWarning, /If the PIN is still incorrect, it may use one of the remaining attempts/)
  assert.match(service, /\/devices\/\$\{id\}\/actions\/retry-sim-pin/)
})
