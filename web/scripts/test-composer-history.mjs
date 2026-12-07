import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const here = dirname(fileURLToPath(import.meta.url))
const srcDir = join(here, '..', 'src')

function transpile(relPath, rewrites = {}) {
  const src = readFileSync(join(srcDir, relPath), 'utf8')
  let { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  for (const [from, to] of Object.entries(rewrites)) {
    outputText = outputText.replaceAll(`'${from}'`, `'${to}'`).replaceAll(`"${from}"`, `"${to}"`)
  }
  return outputText
}

function toDataUrl(js) {
  return `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`
}

const {
  buildAgentHistory,
  composerHistoryKeyDirection,
  dedupeHistory,
  stepComposerHistory,
  terminalHistoryKey,
  userEntryText,
} = await import(toDataUrl(transpile('terminal/composerHistory.ts')))

// Helper to simulate a composer stepping Up/Down over a single session's history.
function makeStepper(history, initialDraft = '') {
  let pos = null
  let stash = initialDraft
  let shown = initialDraft
  return {
    get shown() {
      return shown
    },
    get pos() {
      return pos
    },
    step(dir) {
      const res = stepComposerHistory({
        history,
        currentPos: pos,
        stashedDraft: pos === null ? shown : stash,
        dir,
      })
      if (res.handled && res.changed) {
        if (pos === null) stash = shown
        pos = res.nextPos
        shown = res.nextText
      }
      return res
    },
  }
}

// ---------------------------------------------------------------------------
// 1. Two agent sessions are strictly isolated; Up stops at oldest, Down restores draft.
// ---------------------------------------------------------------------------
{
  const sessionA = buildAgentHistory({
    entries: [
      { role: 'user', parts: [{ kind: 'text', text: 'A: first prompt' }] },
      { role: 'assistant', parts: [{ kind: 'text', text: 'assistant reply ignored' }] },
      { role: 'note', parts: [{ kind: 'text', text: 'note ignored' }] },
      { role: 'user', parts: [{ kind: 'image', path: '/tmp/only-img.png' }] },
      { role: 'user', parts: [{ kind: 'text', text: 'A: second prompt' }, { kind: 'image', path: '/tmp/a.png' }] },
    ],
    queued: [
      { text: 'peer msg ignored', from: 'other-agent' },
      { text: 'system note ignored', note: true },
      { text: 'A: queued prompt' },
    ],
    pending: [{ shown: 'A: just sent', text: 'A: just sent' }],
  })

  const sessionB = buildAgentHistory({
    entries: [{ role: 'user', parts: [{ kind: 'text', text: 'B: only log prompt' }] }],
    pending: [{ text: 'B: just sent' }],
  })

  assert.deepEqual(sessionA, ['A: first prompt', 'A: second prompt', 'A: queued prompt', 'A: just sent'])
  assert.deepEqual(sessionB, ['B: only log prompt', 'B: just sent'])

  // Session A: step Up through all 4 items, stop at oldest, never see Session B.
  const stepA = makeStepper(sessionA, 'draft-A')
  assert.equal(stepA.step(1).handled, false, 'Down when not in history must not handle')
  assert.equal(stepA.step(-1).nextText, 'A: just sent')
  assert.equal(stepA.step(-1).nextText, 'A: queued prompt')
  assert.equal(stepA.step(-1).nextText, 'A: second prompt')
  assert.equal(stepA.step(-1).nextText, 'A: first prompt')
  // At oldest: stays on A: first prompt and never crosses to B.
  const atOldest = stepA.step(-1)
  assert.equal(atOldest.handled, true)
  assert.equal(atOldest.changed, false)
  assert.equal(stepA.shown, 'A: first prompt')
  // Step back Down to newest, then restore draft-A.
  assert.equal(stepA.step(1).nextText, 'A: second prompt')
  assert.equal(stepA.step(1).nextText, 'A: queued prompt')
  assert.equal(stepA.step(1).nextText, 'A: just sent')
  const backToDraft = stepA.step(1)
  assert.equal(backToDraft.handled, true)
  assert.equal(backToDraft.nextPos, null)
  assert.equal(backToDraft.nextText, 'draft-A')
  assert.equal(stepA.shown, 'draft-A')
  assert.equal(stepA.step(1).handled, false)

  // Session B: only sees B's messages.
  const stepB = makeStepper(sessionB, 'draft-B')
  assert.equal(stepB.step(-1).nextText, 'B: just sent')
  assert.equal(stepB.step(-1).nextText, 'B: only log prompt')
  const bOldest = stepB.step(-1)
  assert.equal(bOldest.handled, true)
  assert.equal(bOldest.changed, false)
  assert.equal(stepB.shown, 'B: only log prompt')
  assert.equal(stepB.step(1).nextText, 'B: just sent')
  assert.equal(stepB.step(1).nextText, 'draft-B')

  // Empty session history: Up does not handle and keeps draft untouched.
  const stepEmpty = makeStepper([], 'fresh-draft')
  const emptyRes = stepEmpty.step(-1)
  assert.equal(emptyRes.handled, false)
  assert.equal(stepEmpty.shown, 'fresh-draft')
}

// ---------------------------------------------------------------------------
// 2. Deduplication keeps latest occurrence, preserves oldest-to-newest order, caps at max.
// ---------------------------------------------------------------------------
{
  const deduped = buildAgentHistory({
    entries: [
      { role: 'user', parts: [{ kind: 'text', text: 'first' }] },
      { role: 'user', parts: [{ kind: 'text', text: 'second' }] },
      { role: 'user', parts: [{ kind: 'text', text: 'first' }] },
      { role: 'user', parts: [{ kind: 'text', text: '   ' }] },
    ],
    queued: [{ text: 'third' }],
    pending: [{ shown: 'second', text: 'second' }],
  })
  assert.deepEqual(deduped, ['first', 'third', 'second'])

  assert.deepEqual(dedupeHistory(['1', '2', '3', '4', '5'], 3), ['3', '4', '5'])
  assert.equal(
    userEntryText({
      role: 'user',
      parts: [
        { kind: 'text', text: 'line 1' },
        { kind: 'image', path: '/tmp/x.png' },
        { kind: 'text', text: 'line 2' },
      ],
    }),
    'line 1\nline 2',
  )
}

// ---------------------------------------------------------------------------
// 3. Reload (remount) of agent session still recalls user messages from conversation log.
// ---------------------------------------------------------------------------
{
  const reloadedLogEntries = [
    { role: 'user', parts: [{ kind: 'text', text: 'before reload 1' }] },
    { role: 'assistant', parts: [{ kind: 'text', text: 'ok' }] },
    { role: 'user', parts: [{ kind: 'text', text: 'before reload 2' }] },
  ]
  // Fresh remount with empty pending list still rebuilds full session history from log.
  const afterReload = buildAgentHistory({ entries: reloadedLogEntries, pending: [] })
  assert.deepEqual(afterReload, ['before reload 1', 'before reload 2'])
  const stepReload = makeStepper(afterReload, '')
  assert.equal(stepReload.step(-1).nextText, 'before reload 2')
  assert.equal(stepReload.step(-1).nextText, 'before reload 1')
  assert.equal(stepReload.step(-1).changed, false)
}

// ---------------------------------------------------------------------------
// 4. Terminal per-session/pane history in drafts.ts: isolated, survives reload
//    via tab sessionStorage only (never localStorage), cleared on account switch.
// ---------------------------------------------------------------------------
{
  const sessionStore = new Map()
  const localStore = new Map()
  const listeners = new Map()

  const makeStorage = (map) => ({
    getItem: (k) => (map.has(k) ? map.get(k) : null),
    setItem: (k, v) => void map.set(k, String(v)),
    removeItem: (k) => void map.delete(k),
  })

  globalThis.window = {
    sessionStorage: makeStorage(sessionStore),
    localStorage: makeStorage(localStore),
    addEventListener: (type, fn) => {
      if (!listeners.has(type)) listeners.set(type, new Set())
      listeners.get(type).add(fn)
    },
    removeEventListener: (type, fn) => listeners.get(type)?.delete(fn),
    dispatchEvent: () => true,
    setTimeout,
    clearTimeout,
  }
  globalThis.document = {
    hidden: false,
    addEventListener: () => {},
    removeEventListener: () => {},
  }
  if (typeof globalThis.Event === 'undefined') {
    globalThis.Event = class Event {
      constructor(type) {
        this.type = type
      }
    }
  }

  const leaveGuardUrl = toDataUrl(transpile('leaveGuard.ts'))
  const storageUrl = toDataUrl(transpile('storage.ts'))
  const sendTextUrl = toDataUrl(transpile('terminal/sendText.ts'))
  const draftsBaseJs = transpile('terminal/drafts.ts', {
    '../leaveGuard': leaveGuardUrl,
    '../storage': storageUrl,
    './sendText': sendTextUrl,
  })

  const loadFreshDrafts = (tag) => import(toDataUrl(`${draftsBaseJs}\n// reload:${tag}`))

  const drafts1 = await loadFreshDrafts('mount-1')
  drafts1.draftsFor(101)

  const keyPane1 = terminalHistoryKey('sess-1', 'pane-1')
  const keyPane2 = terminalHistoryKey('sess-1', 'pane-2')
  const keySess2 = terminalHistoryKey('sess-2')
  assert.notEqual(keyPane1, keyPane2)
  assert.notEqual(keyPane1, keySess2)

  drafts1.remember(keyPane1, 'ls -la')
  drafts1.remember(keyPane1, 'git status')
  drafts1.remember(keyPane2, 'pnpm test')
  drafts1.remember(keySess2, 'docker ps')
  drafts1.keepSent({ 'agent-row-1': [{ id: 1, text: 'pending msg', shown: 'pending msg', bind: 'b1', at: Date.now(), state: 'waiting' }] })

  // Each terminal session/pane only sees its own history.
  assert.deepEqual([...drafts1.sentHistory(keyPane1)], ['ls -la', 'git status'])
  assert.deepEqual([...drafts1.sentHistory(keyPane2)], ['pnpm test'])
  assert.deepEqual([...drafts1.sentHistory(keySess2)], ['docker ps'])

  // ArrowUp in pane-2 only steps through pane-2's history.
  const stepPane2 = makeStepper(drafts1.sentHistory(keyPane2), 'wip')
  assert.equal(stepPane2.step(-1).nextText, 'pnpm test')
  assert.equal(stepPane2.step(-1).changed, false)
  assert.equal(stepPane2.step(1).nextText, 'wip')

  // Flush to sessionStorage via pagehide (simulating tab reload).
  for (const fn of listeners.get('pagehide') ?? []) fn()
  assert.equal(localStore.size, 0, 'sensitive history must never be written to localStorage')
  assert.ok(sessionStore.has('corral.drafts'), 'history must persist in tab sessionStorage')

  // Simulate full page reload in the same tab for the same account (uid=101).
  const draftsReload = await loadFreshDrafts('mount-2')
  draftsReload.draftsFor(101)
  assert.deepEqual([...draftsReload.sentHistory(keyPane1)], ['ls -la', 'git status'])
  assert.deepEqual([...draftsReload.sentHistory(keyPane2)], ['pnpm test'])
  assert.deepEqual([...draftsReload.sentHistory(keySess2)], ['docker ps'])
  assert.equal(draftsReload.keptSent()['agent-row-1']?.length, 1, 'pending agent sends also survive reload')

  // Switching account (uid=202) clears all history, pending sends, and sessionStorage.
  draftsReload.draftsFor(202)
  assert.deepEqual([...draftsReload.sentHistory(keyPane1)], [])
  assert.deepEqual([...draftsReload.sentHistory(keyPane2)], [])
  assert.deepEqual([...draftsReload.sentHistory(keySess2)], [])
  assert.deepEqual(draftsReload.keptSent(), {})
  assert.equal(sessionStore.has('corral.drafts'), false, 'account switch must clear sessionStorage')

  // Signing out (uid=null) also clears any new history.
  draftsReload.remember(keyPane1, 'account 202 secret')
  for (const fn of listeners.get('pagehide') ?? []) fn()
  assert.deepEqual([...draftsReload.sentHistory(keyPane1)], ['account 202 secret'])
  draftsReload.draftsFor(null)
  assert.deepEqual([...draftsReload.sentHistory(keyPane1)], [])
  assert.equal(sessionStore.has('corral.drafts'), false)
}

// ---------------------------------------------------------------------------
// 5. IME composition (isComposing / keyCode 229), dictation, multiline cursor,
//    modifiers, and selection guards.
// ---------------------------------------------------------------------------
{
  // IME composing must never step history.
  assert.equal(
    composerHistoryKeyDirection({
      key: 'ArrowUp',
      isComposing: true,
      selectionStart: 0,
      selectionEnd: 0,
      valueLength: 0,
    }),
    0,
    'isComposing=true on ArrowUp must not step history',
  )
  assert.equal(
    composerHistoryKeyDirection({
      key: 'ArrowDown',
      isComposing: true,
      selectionStart: 5,
      selectionEnd: 5,
      valueLength: 5,
    }),
    0,
    'isComposing=true on ArrowDown must not step history',
  )
  assert.equal(
    composerHistoryKeyDirection({
      key: 'ArrowUp',
      keyCode: 229,
      selectionStart: 0,
      selectionEnd: 0,
      valueLength: 0,
    }),
    0,
    'keyCode=229 (IME) on ArrowUp must not step history',
  )
  assert.equal(
    composerHistoryKeyDirection({
      key: 'Process',
      selectionStart: 0,
      selectionEnd: 0,
      valueLength: 0,
    }),
    0,
  )

  // Dictation active must never step history.
  assert.equal(
    composerHistoryKeyDirection(
      { key: 'ArrowUp', selectionStart: 0, selectionEnd: 0, valueLength: 0 },
      true,
    ),
    0,
    'dictationBusy=true must not step history',
  )

  // Multiline text: cursor in middle moves lines normally; only start (Up) / end (Down) steps.
  const multiLen = 'line 1\nline 2'.length
  assert.equal(
    composerHistoryKeyDirection({ key: 'ArrowUp', selectionStart: 8, selectionEnd: 8, valueLength: multiLen }),
    0,
  )
  assert.equal(
    composerHistoryKeyDirection({ key: 'ArrowDown', selectionStart: 0, selectionEnd: 0, valueLength: multiLen }),
    0,
  )
  assert.equal(
    composerHistoryKeyDirection({ key: 'ArrowUp', selectionStart: 0, selectionEnd: 0, valueLength: multiLen }),
    -1,
  )
  assert.equal(
    composerHistoryKeyDirection({ key: 'ArrowDown', selectionStart: multiLen, selectionEnd: multiLen, valueLength: multiLen }),
    1,
  )

  // Non-collapsed selection or modifiers must not step history.
  assert.equal(
    composerHistoryKeyDirection({ key: 'ArrowUp', selectionStart: 0, selectionEnd: 3, valueLength: 5 }),
    0,
  )
  for (const mod of ['shiftKey', 'altKey', 'metaKey', 'ctrlKey']) {
    assert.equal(
      composerHistoryKeyDirection({ key: 'ArrowUp', [mod]: true, selectionStart: 0, selectionEnd: 0, valueLength: 0 }),
      0,
      `${mod} must not step history`,
    )
  }
}

// ---------------------------------------------------------------------------
// 6. Wiring checks on AgentsChat.tsx & Terminal.tsx
// ---------------------------------------------------------------------------
{
  const chatSrc = readFileSync(join(srcDir, 'pages/AgentsChat.tsx'), 'utf8')
  const termSrc = readFileSync(join(srcDir, 'pages/Terminal.tsx'), 'utf8')

  assert.doesNotMatch(chatSrc, /\bsentHistory\s*\(/, 'AgentsChat must not read global sentHistory()')
  assert.doesNotMatch(chatSrc, /\bremember\s*\(/, 'AgentsChat must not write global remember()')
  assert.match(chatSrc, /buildAgentHistory\(/, 'AgentsChat must build history from current session conversation + pending sends')
  assert.match(chatSrc, /composerHistoryKeyDirection\(/, 'AgentsChat must use shared history key guard')
  assert.match(chatSrc, /stepComposerHistory\(/, 'AgentsChat must use shared history stepper')
  assert.match(chatSrc, /hostHistory\.open/, 'AgentsChat must keep host history entry in menu')
  assert.match(chatSrc, /HostHistoryDialog/, 'AgentsChat must keep HostHistoryDialog')

  assert.match(termSrc, /terminalHistoryKey\(/, 'Terminal must key history per session/pane')
  assert.match(termSrc, /sentHistory\(historyKey\)/, 'Terminal must read per-session sentHistory(historyKey)')
  assert.match(termSrc, /remember\(historyKey,\s*draft\)/, 'Terminal must record per-session remember(historyKey, draft)')
  assert.match(termSrc, /composerHistoryKeyDirection\(/, 'Terminal must use shared history key guard')
  assert.match(termSrc, /stepComposerHistory\(/, 'Terminal must use shared history stepper')
}

console.log('composer history: all tests passed')
