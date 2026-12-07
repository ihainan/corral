import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const loadTs = async (rel) => {
  const { outputText } = ts.transpileModule(readSrc(rel), {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

const { isTerminalCopyShortcut, handleTerminalCopyShortcut } = await loadTs('../src/terminal/copyShortcut.ts')

const makeEvent = (overrides = {}) => {
  let prevented = false
  let stopped = false
  return {
    type: 'keydown',
    key: 'C',
    code: 'KeyC',
    ctrlKey: true,
    shiftKey: true,
    altKey: false,
    metaKey: false,
    isComposing: false,
    keyCode: 67,
    preventDefault() {
      prevented = true
    },
    stopPropagation() {
      stopped = true
    },
    get prevented() {
      return prevented
    },
    get stopped() {
      return stopped
    },
    ...overrides,
  }
}

// 1. Non-macOS with selection: copies selection, prevents default, consumes event (no PTY send).
{
  const e = makeEvent()
  const copied = []
  const results = []
  const handled = handleTerminalCopyShortcut(e, {
    isMac: false,
    term: { hasSelection: () => true, getSelection: () => 'selected text' },
    copy: async (text) => {
      copied.push(text)
      return true
    },
    onResult: (ok) => results.push(ok),
    stopPropagation: true,
  })
  await Promise.resolve()
  assert.equal(handled, true)
  assert.equal(e.prevented, true)
  assert.equal(e.stopped, true)
  assert.deepEqual(copied, ['selected text'])
  assert.deepEqual(results, [true])
}

// 2. Non-macOS copy failure: still consumes event and reports failure to fallback handler.
{
  const e = makeEvent()
  const results = []
  const handled = handleTerminalCopyShortcut(e, {
    isMac: false,
    term: { hasSelection: () => true, getSelection: () => 'fail text' },
    copy: async () => false,
    onResult: (ok) => results.push(ok),
  })
  await Promise.resolve()
  assert.equal(handled, true)
  assert.equal(e.prevented, true)
  assert.deepEqual(results, [false])
}

// 3. Non-macOS copy rejection: safely caught and reported as failure.
{
  const e = makeEvent()
  const results = []
  const handled = handleTerminalCopyShortcut(e, {
    isMac: false,
    term: { hasSelection: () => true, getSelection: () => 'reject text' },
    copy: async () => {
      throw new Error('blocked')
    },
    onResult: (ok) => results.push(ok),
  })
  await new Promise((r) => setTimeout(r, 0))
  assert.equal(handled, true)
  assert.deepEqual(results, [false])
}

// 4. Non-macOS without selection: passes through (existing behavior preserved).
for (const term of [
  { hasSelection: () => false, getSelection: () => '' },
  { hasSelection: () => true, getSelection: () => '' },
]) {
  const e = makeEvent()
  let copied = false
  const handled = handleTerminalCopyShortcut(e, {
    isMac: false,
    term,
    copy: async () => {
      copied = true
      return true
    },
  })
  assert.equal(handled, false)
  assert.equal(e.prevented, false)
  assert.equal(copied, false)
}

// 5. macOS: never triggers Ctrl+Shift+C copy (Cmd+C/Cmd+V stays native).
{
  const e = makeEvent()
  let copied = false
  const handled = handleTerminalCopyShortcut(e, {
    isMac: true,
    term: { hasSelection: () => true, getSelection: () => 'mac text' },
    copy: async () => {
      copied = true
      return true
    },
  })
  assert.equal(handled, false)
  assert.equal(e.prevented, false)
  assert.equal(copied, false)
}

// 6. Ctrl+C (no Shift) and Ctrl+Shift+V do not trigger copy.
assert.equal(isTerminalCopyShortcut(makeEvent({ key: 'c', shiftKey: false }), false), false)
assert.equal(isTerminalCopyShortcut(makeEvent({ key: 'V', code: 'KeyV' }), false), false)
assert.equal(isTerminalCopyShortcut(makeEvent({ type: 'keyup' }), false), false)
assert.equal(isTerminalCopyShortcut(makeEvent({ type: 'keypress' }), false), false)
assert.equal(isTerminalCopyShortcut(makeEvent({ isComposing: true }), false), false)
assert.equal(isTerminalCopyShortcut(makeEvent({ keyCode: 229 }), false), false)
assert.equal(isTerminalCopyShortcut(makeEvent({ altKey: true }), false), false)
assert.equal(isTerminalCopyShortcut(makeEvent({ metaKey: true }), false), false)

// 7. Layout handling: non-Latin KeyC matches; Dvorak Ctrl+Shift+I (code KeyC) does not.
assert.equal(isTerminalCopyShortcut(makeEvent({ key: 'С', code: 'KeyC' }), false), true)
assert.equal(isTerminalCopyShortcut(makeEvent({ key: 'I', code: 'KeyC' }), false), false)

// 8. Both Terminal.tsx and PaneTerminal.tsx wire handleTerminalCopyShortcut using copyToClipboard + remoteCopyFailed fallback.
for (const rel of ['../src/pages/Terminal.tsx', '../src/terminal/PaneTerminal.tsx']) {
  const src = readSrc(rel)
  assert.match(src, /handleTerminalCopyShortcut\(e,\s*\{[\s\S]*isMac[\s\S]*copy:\s*copyToClipboard[\s\S]*term\.remoteCopyFailed/)
}

console.log('copy-shortcut: all tests passed')
