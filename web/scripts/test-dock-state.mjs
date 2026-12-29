import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const srcPath = fileURLToPath(new URL('../src/terminal/dockState.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const { DOCK_TABS, DOCK_W, dockKept, keepDock, normalizeDockTab, parseDockKept, shouldConfirmDockClose } = await import(
  `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
)

// 1. Phase 3 right context dock exposes 3 core tabs (changes, files, terminal) + info overview.
assert.deepEqual([...DOCK_TABS], ['changes', 'files', 'terminal', 'info'])
assert.equal(normalizeDockTab('changes'), 'changes')
assert.equal(normalizeDockTab('files'), 'files')
assert.equal(normalizeDockTab('terminal'), 'terminal')
assert.equal(normalizeDockTab('info'), 'info')
assert.equal(normalizeDockTab('unknown'), 'changes')
assert.equal(normalizeDockTab(null), 'changes')

// 2. Stored preferences preserve valid tabs including side-by-side 'terminal'.
assert.deepEqual(
  parseDockKept(JSON.stringify({ open: true, tab: 'terminal', width: 480, big: true })),
  { open: true, tab: 'terminal', width: 480, big: true },
)

// 3. Corrupt JSON or empty storage falls back safely to collapsed defaults (open: false).
assert.deepEqual(parseDockKept(null), { open: false, tab: 'changes', width: DOCK_W.at, big: false })
assert.deepEqual(parseDockKept('{bad json'), { open: false, tab: 'changes', width: DOCK_W.at, big: false })

// 4. Width clamping and storage round-trip through dockKept / keepDock.
const mem = new Map()
const fakeStorage = {
  getItem: (k) => mem.get(k) ?? null,
  setItem: (k, v) => mem.set(k, v),
}
fakeStorage.setItem('corral.dock', JSON.stringify({ open: true, tab: 'unknown-tab', width: 9999, big: false }))
assert.deepEqual(dockKept(fakeStorage), { open: true, tab: 'changes', width: DOCK_W.max, big: false })

keepDock({ open: false }, fakeStorage)
assert.deepEqual(JSON.parse(fakeStorage.getItem('corral.dock')), {
  open: false,
  tab: 'changes',
  width: DOCK_W.max,
  big: false,
})

// 5. Closing the dock requires confirmation while any file upload is running/queued (014).
assert.equal(shouldConfirmDockClose(0), false)
assert.equal(shouldConfirmDockClose(-1), false)
assert.equal(shouldConfirmDockClose(1), true)
assert.equal(shouldConfirmDockClose(3), true)

const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
assert.match(convoSrc, /onClick=\{\(\) => \(dockOpen \? requestCloseDock\(\) : setDockOpen\(true\)\)\}/)
assert.match(convoSrc, /onClose=\{requestCloseDock\}/)
assert.match(convoSrc, /onUploadingChange=\{setDockUploads\}/)
assert.match(convoSrc, /title=\{t\('files\.leaveTitle'\)\}/)

// 6. R4 P1-2 + P2-3: docked diff .no-lineno keeps 2-column grid (never overridden to 3 columns)
//    and TurnToolDiffBlock synthetic hunks use old_start: 0, new_start: 0 (no fabricated line numbers).
const termCss = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')
const dockSrc = readFileSync(fileURLToPath(new URL('../src/terminal/dock.tsx', import.meta.url)), 'utf8')
assert.match(
  termCss,
  /\.convo-tray \.convo-hunk-line:not\(\.no-lineno\)\s*\{\s*grid-template-columns:\s*2\.8em 1\.3em minmax\(0, 1fr\);/,
  'docked 3-column hunk rule must exclude .no-lineno so 2-column diffs keep full text width',
)
assert.doesNotMatch(
  termCss,
  /\.convo-tray \.convo-hunk-line\s*\{/,
  'must not override .convo-hunk-line.no-lineno with a 3-column grid inside .convo-tray',
)
assert.match(
  dockSrc,
  /const syntheticHunk: ConvoHunk = \{\s*old_start:\s*0,\s*new_start:\s*0,/,
  'TurnToolDiffBlock synthetic hunk must set old_start: 0, new_start: 0 instead of fabricating line 1',
)

console.log('dock state tests: ok')
