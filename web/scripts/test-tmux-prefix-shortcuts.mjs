import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const transpile = (code) =>
  ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
const toDataUrl = (js) => `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`

const keysUrl = toDataUrl(transpile(readSrc('../src/terminal/keys.ts')))
const macroSrc = readSrc('../src/terminal/macro.ts').replace("from './keys'", `from '${keysUrl}'`)
const macroUrl = toDataUrl(transpile(macroSrc))
const shortcutsUrl = toDataUrl(transpile(readSrc('../src/terminal/shortcuts.ts')))

const { parseMacro, macroBytes } = await import(macroUrl)
const { DEFAULT_TMUX_PREFIX, parseTmuxPrefix, normalizeTmuxPrefix, tmuxGroups, pageGroups, pageCommon } = await import(shortcutsUrl)

const toBytes = (keys) => {
  const parsed = parseMacro(keys)
  assert.ok('steps' in parsed, `parseMacro(${JSON.stringify(keys)}) failed: ${JSON.stringify(parsed)}`)
  return macroBytes(parsed.steps, false, null)
}

// 1. Default prefix (C-b)
assert.deepEqual(normalizeTmuxPrefix(undefined), DEFAULT_TMUX_PREFIX)
const defGroups = pageGroups('tmux')
const defItems = defGroups.flatMap((g) => g.items)
assert.equal(defItems.find((s) => s.id === 'c')?.label, '^B c')
assert.equal(toBytes(defItems.find((s) => s.id === 'c').keys), '\x02c')
assert.equal(toBytes(defItems.find((s) => s.id === '"').keys), '\x02"')
assert.equal(toBytes(defItems.find((s) => s.id === '%').keys), '\x02%')
assert.equal(toBytes(defItems.find((s) => s.id === '[').keys), '\x02[')

// 2. Custom prefix C-a
const caGroups = pageGroups('tmux', undefined, undefined, 'C-a')
const caItems = caGroups.flatMap((g) => g.items)
assert.equal(caItems.find((s) => s.id === 'c')?.label, '^A c')
assert.equal(caItems.find((s) => s.id === '"')?.label, '^A "')
assert.equal(toBytes(caItems.find((s) => s.id === 'c').keys), '\x01c')
assert.equal(toBytes(caItems.find((s) => s.id === '"').keys), '\x01"')
assert.equal(toBytes(caItems.find((s) => s.id === '%').keys), '\x01%')
assert.equal(toBytes(caItems.find((s) => s.id === '[').keys), '\x01[')
// Foot row (pageCommon) still finds all 6 common tmux actions with updated labels!
const caCommon = pageCommon(caGroups, 'tmux')
assert.equal(caCommon.length, 6)
assert.deepEqual(
  caCommon.map((s) => s.label),
  ['^A c', '^A n', '^A w', '^A %', '^A z', '^A ['],
)

// 3. Meta, Space, punctuation, and Ctrl+Meta prefixes
const extraCases = [
  { raw: 'M-a', wantLabel: '⌥A c', wantBytes: '\x1bac' },
  { raw: 'M-A', wantLabel: '⌥⇧A c', wantBytes: '\x1bAc' },
  { raw: 'M-1', wantLabel: '⌥1 c', wantBytes: '\x1b1c' },
  { raw: 'M-`', wantLabel: '⌥` c', wantBytes: '\x1b`c' },
  { raw: 'C-Space', wantLabel: '^␣ c', wantBytes: '\x00c' },
  { raw: 'C-]', wantLabel: '^] c', wantBytes: '\x1dc' },
  { raw: 'C-_', wantLabel: '^_ c', wantBytes: '\x1fc' },
  { raw: 'C-M-a', wantLabel: '^⌥A c', wantBytes: '\x1b\x01c' },
  { raw: 'M-C-a', wantLabel: '^⌥A c', wantBytes: '\x1b\x01c' },
  { raw: 'C-A', wantLabel: '^A c', wantBytes: '\x01c' },
]
for (const tc of extraCases) {
  const items = tmuxGroups(tc.raw).flatMap((g) => g.items)
  const newWin = items.find((s) => s.id === 'c')
  assert.equal(newWin?.label, tc.wantLabel, `label for ${tc.raw}`)
  assert.equal(toBytes(newWin.keys), tc.wantBytes, `bytes for ${tc.raw}`)
  // Every generated tmux shortcut must parse cleanly with macro.ts.
  for (const it of items) {
    assert.ok(toBytes(it.keys).length >= 2, `shortcut ${it.id} with prefix ${tc.raw}`)
  }
}

// 4. Invalid prefixes are strictly rejected and fall back to C-b.
for (const bad of ['', '   ', 'None', 'none', 'a', '`', 'F1', 'Enter', 'S-a', 'C-', 'M-', 'C-ab', 'C-1', 'C-0', 'C-\\', 'M-"', "M-'", 'M-\\', 'M-,', 'C-a c', 'C-a; ls', 'C-a\nC-b']) {
  assert.equal(parseTmuxPrefix(bad), null, `expected parseTmuxPrefix(${JSON.stringify(bad)}) to be null`)
  const fallback = tmuxGroups(bad).flatMap((g) => g.items).find((s) => s.id === 'c')
  assert.equal(fallback?.label, '^B c')
  assert.equal(toBytes(fallback.keys), '\x02c')
}

// 5. Wiring checks: Terminal.tsx passes tmuxPrefix to ShortcutPanel, and connection.ts does not claim size on first open.
const termSrc = readSrc('../src/pages/Terminal.tsx')
assert.match(termSrc, /<ShortcutPanel[\s\S]*tmuxPrefix=\{info\?\.tmux_prefix\}/)
const connSrc = readSrc('../src/terminal/connection.ts')
assert.doesNotMatch(connSrc, /first \|\| resend/)
assert.match(connSrc, /if \(this\.size\) this\.sendSize\(ws, resend\)/)

console.log('tmux-prefix-shortcuts: all tests passed')
