import test from 'node:test'
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'

const source = await readFile(
  new URL('../src/components/DeviceConfigTab.vue', import.meta.url),
  'utf8'
)

test('AT port field is read-only (no manual write to editConfig.at_port)', () => {
  assert.doesNotMatch(source, /editConfig\.at_port\s*=/)
})

test('AT port input is disabled like other auto-probed path fields', () => {
  assert.match(source, /<label>\{\{ t\('deviceOps\.configTab\.atPort'\) \}\}<\/label>\s*<el-input :model-value="activeATPort \|\| ''" disabled\b/)
})

test('activeATPort prefers runtime deviceStatus value', () => {
  assert.match(
    source,
    /activeATPort\s*=\s*computed\(\(\)\s*=>\s*props\.deviceStatus\?\.at_port\s*\|\|\s*props\.editConfig\?\.at_port\)/
  )
})

test('managed backend mode is selectable and is not forced from the control path', () => {
  assert.match(source, /<el-radio-button value="qmi">QMI<\/el-radio-button>/)
  assert.match(source, /<el-radio-button value="mbim">MBIM<\/el-radio-button>/)
  assert.doesNotMatch(source, /editConfig\.device_backend\s*=\s*['"]qmi['"]/)
})
