import assert from 'node:assert/strict'
import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative } from 'node:path'
import { fileURLToPath } from 'node:url'
import test from 'node:test'
import { catalogs, t } from '../src/i18n/index.ts'

test('interpolation inserts user text literally without expanding nested placeholders', () => {
  assert.equal(t('{value} / {other}', { value: '$& {other}', other: '$1' }), '$& {other} / $1')
})

function leaves(tree: unknown, path = '', out = new Map<string, string>()): Map<string, string> {
  if (typeof tree === 'string') {
    out.set(path, tree)
    return out
  }
  for (const [key, value] of Object.entries(tree as Record<string, unknown>)) {
    leaves(value, path ? `${path}.${key}` : key, out)
  }
  return out
}

function placeholders(text: string): string[] {
  return [...text.matchAll(/\{(\w+)\}/g)].map((match) => match[1]).sort()
}

test('zh-CN and en catalogs define the same keys and placeholders', () => {
  const zh = leaves(catalogs['zh-CN'])
  const en = leaves(catalogs.en)
  assert.deepEqual([...en.keys()].filter((key) => !zh.has(key)), [], 'keys only in en')
  assert.deepEqual([...zh.keys()].filter((key) => !en.has(key)), [], 'keys only in zh-CN')
  for (const [key, text] of zh) {
    const english = en.get(key) ?? ''
    assert.ok(english.trim().length > 0, `empty en text: ${key}`)
    assert.deepEqual(placeholders(english), placeholders(text), `placeholders differ: ${key}`)
  }
})

const sourceRoot = fileURLToPath(new URL('../src/', import.meta.url))
const cjk = /[\u4e00-\u9fff]/
const comment = /^\s*(\/\/|\*|\/\*|<!--)/
// Lines that must keep Chinese for non-UI reasons (parsing carrier/backend data)
// carry an `i18n-exempt` comment explaining why.
const exempt = /i18n-exempt/

function sourceFiles(directory: string): string[] {
  return readdirSync(directory).flatMap((name) => {
    const path = join(directory, name)
    if (statSync(path).isDirectory()) return name === 'i18n' ? [] : sourceFiles(path)
    return /\.(vue|ts)$/.test(name) ? [path] : []
  })
}

test('user-visible text in web/src comes from the i18n catalogs', () => {
  const offenders: string[] = []
  for (const file of sourceFiles(sourceRoot)) {
    readFileSync(file, 'utf8').split('\n').forEach((line, index) => {
      if (!cjk.test(line) || comment.test(line) || exempt.test(line) || line.includes('console.')) return
      // Ignore Chinese that appears only inside a trailing line comment.
      const code = line.replace(/\s\/\/.*$/, '').replace(/<!--.*?-->/g, '')
      if (cjk.test(code)) offenders.push(`${relative(sourceRoot, file)}:${index + 1}`)
    })
  }
  assert.deepEqual(offenders, [], `${offenders.length} lines still hard-code Chinese text`)
})
