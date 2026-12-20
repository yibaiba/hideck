import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import test from 'node:test'

const esimTab = await readFile(
  new URL('../src/components/DeviceEsimTab.vue', import.meta.url),
  'utf8'
)

test('eSIM install leads with QR activation code, not a bare SM-DP+ field', () => {
  assert.match(esimTab, /parseEsimActivationInput/)
  assert.match(esimTab, /decodeEsimActivation/)
  assert.match(esimTab, /esimQrImage/)
  assert.match(esimTab, /\{\{ t\('esimOps\.esimTab\.activationCodeQrCodeContents'\) \}\}/)
  assert.match(esimTab, /\{\{ t\('esimOps\.esimTab\.readImageOrPdf'\) \}\}/)
  assert.match(esimTab, /onQrDrop/)
  assert.match(esimTab, /onQrPaste/)
  assert.match(esimTab, /LPA:1\$/)
  assert.match(esimTab, /\{\{ t\('esimOps\.esimTab\.activationCodeDragPasteOr'\) \}\}/)
  assert.doesNotMatch(esimTab, /params\.set\('activation_code'/)
})
