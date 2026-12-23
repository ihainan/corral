import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

function transpileToDataURL(rel, transforms = []) {
  let src = readSrc(rel)
  for (const [from, to] of transforms) src = src.replace(from, to)
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

globalThis.localStorage = {
  getItem: () => null,
  setItem: () => {},
}

const sessionNameUrl = transpileToDataURL('../src/terminal/sessionName.ts', [
  ["import { t } from '../i18n'", 'const t = (k) => k'],
])
const sideStateUrl = transpileToDataURL('../src/terminal/sideState.ts')
const agentOrderUrl = transpileToDataURL('../src/terminal/agentOrder.ts')
const screenDecorUrl = transpileToDataURL('../src/terminal/screenDecor.ts')
const wrapWidthUrl = transpileToDataURL('../src/terminal/wrapWidth.ts')
const askScreenUrl = transpileToDataURL('../src/terminal/askScreen.ts', [
  ["'./screenDecor'", `'${screenDecorUrl}'`],
  ["'./wrapWidth'", `'${wrapWidthUrl}'`],
])
const menuUrl = transpileToDataURL('../src/terminal/menu.ts', [["'./screenDecor'", `'${screenDecorUrl}'`]])
const tmuxRowUrl = transpileToDataURL('../src/terminal/tmuxRow.ts', [
  ["import type { HerdrAgent, SessionInfo } from '../api'", ''],
  ["import { readAskScreen } from './askScreen'", `import { readAskScreen } from '${askScreenUrl}'`],
  ["from './menu'", `from '${menuUrl}'`],
])
const agentsUrl = transpileToDataURL('../src/terminal/agents.ts', [
  ["import { useEffect, useState } from 'react'", 'const useEffect = () => {}; const useState = (v) => [typeof v === "function" ? v() : v, () => {}]'],
  ["import { api, authGen, onAuthChange, type HerdrAgent, type HerdrSummary, type Host, type SessionInfo, type TmuxSummary } from '../api'", 'const api = () => Promise.resolve([]); const authGen = () => 1; const onAuthChange = () => () => {}'],
  [/import\s+\{[^}]*\}\s+from\s+['"]\.\.\/loadRetry['"]/, 'const bindLoadRetryBrowserEvents = () => () => {}; const createLoadRetryController = () => ({ trigger() {}, retryNow() {}, onVisibilityChange() {}, onOnline() {}, markLoaded() {}, reset() {}, cancel() {}, isAutoRetrying: () => false, isFatalStopped: () => false, isInFlight: () => false }); const isRetryableBootError = () => false'],
  ["import { getPrefs, usePrefs } from '../prefs'", 'const getPrefs = () => ({ notifySubagents: "needs" }); const usePrefs = getPrefs'],
  [
    "import { isPushConnected, isPushHostCovered, onPushAgents, onPushStateChange, watchPushHosts } from './pushEvents'",
    'const isPushConnected = () => false; const isPushHostCovered = () => false; const onPushAgents = () => () => {}; const onPushStateChange = () => () => {}; const watchPushHosts = () => () => {}',
  ],
  [
    /import\s+\{[^}]*\}\s+from\s+['"]\.\/pushEventsLogic['"]/,
    'const AGENTS_COVER_GAIN_THROTTLE_MS = 2500; const agentsNextPollDelay = () => 3000; const allVisibleHostsCovered = () => false; const createAgentsHintCoalescer = () => ({ trigger() {}, cancel() {} }); const createSessionsFreshness = () => ({ seq: 0, dirtySeq: 0, lastSuccessStartSeq: 0, lastFailed: false }); const markSessionsDirty = (s) => s; const beginSessionsRead = (s) => ({ state: s, startSeq: 1 }); const succeedSessionsRead = (s) => s; const failSessionsRead = (s) => s; const isSessionsListCurrent = () => false; const needsSessionsCatchUp = () => false',
  ],
  ["from './sessionName'", `from '${sessionNameUrl}'`],
  ["from './sideState'", `from '${sideStateUrl}'`],
  ["from './tmuxRow'", `from '${tmuxRowUrl}'`],
])
const remoteDirUrl = transpileToDataURL('../src/terminal/remoteDirPickerLogic.ts')
const reviewCommentsUrl = transpileToDataURL('../src/terminal/reviewComments.ts', [
  ["import { local, onClearUserStorage } from '../storage'", 'const local = { get: () => null, set: () => {}, remove: () => {} }; const onClearUserStorage = () => () => {}'],
])
const adminSettingsUrl = transpileToDataURL('../src/pages/adminSettingsLogic.ts', [
  ["import { hasKey, t, type I18nKey } from '../i18n'", 'const hasKey = () => false; const t = (k) => k'],
  ["import { formatPolicyDuration } from './pageText'", 'const formatPolicyDuration = (v) => String(v)'],
])
const paletteLogicUrl = transpileToDataURL('../src/paletteLogic.ts', [
  ["import { resolveAgentDisplayStatus } from './terminal/sideState'", `import { resolveAgentDisplayStatus } from '${sideStateUrl}'`],
])
const completeUrl = transpileToDataURL('../src/terminal/complete.ts', [
  ["import { getLang, t } from '../i18n'", 'const getLang = () => "en"; const t = (k) => k'],
])
const convoPerfUrl = transpileToDataURL('../src/terminal/convoPerf.ts')

const { listAgents } = await import(agentsUrl)
const { splitIdleChildEntries } = await import(agentOrderUrl)
const { extractVisibleDirs } = await import(remoteDirUrl)
const { sortReviewComments } = await import(reviewCommentsUrl)
const { groupSettings } = await import(adminSettingsUrl)
const { noteRecentAgent, readRecentAgents } = await import(paletteLogicUrl)
const { suggest } = await import(completeUrl)
const { selectDrawnTabEvictions } = await import(convoPerfUrl)

// 1. listAgents: same status, since, host_name, workspace -> deterministic tie-break by key.
{
  const mkAgent = (pane_id) => ({
    pane_id,
    agent: 'claude',
    status: 'idle',
    title: 'same',
    cwd: '/work',
    since: 1700000000000,
  })
  const mkSess = (agents) => ({
    id: 'sess-1',
    host_id: 1,
    host_name: 'box',
    state: 'running',
    created_at: 1700000000,
    viewers: 1,
    cols: 80,
    rows: 24,
    title: '',
    persistence: 'herdr',
    mux_session: 'main',
    meta: {
      t: 'herdr',
      workspaces: [{ id: 'w1', number: 1, label: 'proj', agents }],
    },
  })
  const r1 = listAgents([mkSess([mkAgent('pane-c'), mkAgent('pane-a'), mkAgent('pane-b')])]).rows
  const r2 = listAgents([mkSess([mkAgent('pane-b'), mkAgent('pane-c'), mkAgent('pane-a')])]).rows
  assert.deepEqual(
    r1.map((r) => r.a.pane_id),
    ['pane-a', 'pane-b', 'pane-c'],
  )
  assert.deepEqual(
    r2.map((r) => r.a.pane_id),
    ['pane-a', 'pane-b', 'pane-c'],
  )
}

// 2. splitIdleChildEntries: expanded idle children with identical recency sort deterministically.
{
  const mkChild = (key) => ({
    kind: 'row',
    row: {
      key,
      title: key,
      where: '',
      status: 'idle',
      since: 500,
      createdAt: 500,
      current: false,
      onPick: () => {},
    },
  })
  const e1 = splitIdleChildEntries([mkChild('k3'), mkChild('k1'), mkChild('k2')], true).visible
  const e2 = splitIdleChildEntries([mkChild('k2'), mkChild('k3'), mkChild('k1')], true).visible
  assert.deepEqual(
    e1.map((e) => e.row.key),
    ['k1', 'k2', 'k3'],
  )
  assert.deepEqual(
    e2.map((e) => e.row.key),
    ['k1', 'k2', 'k3'],
  )
}

// 3. extractVisibleDirs: case-only name collisions sort deterministically.
{
  const listA = { path: '/p', entries: [{ name: 'docs', type: 'dir', size: 0, mtime: 1, mode: '' }, { name: 'Docs', type: 'dir', size: 0, mtime: 1, mode: '' }] }
  const listB = { path: '/p', entries: [{ name: 'Docs', type: 'dir', size: 0, mtime: 1, mode: '' }, { name: 'docs', type: 'dir', size: 0, mtime: 1, mode: '' }] }
  const d1 = extractVisibleDirs(listA, false).dirs.map((d) => d.name)
  const d2 = extractVisibleDirs(listB, false).dirs.map((d) => d.name)
  assert.deepEqual(d1, d2)
  assert.deepEqual(d1, ['Docs', 'docs'])
}

// 4. sortReviewComments: same path, line, kind, createdAt tie-breaks by id.
{
  const mk = (id) => ({ id, path: 'a.ts', kind: 'add', line: 10, code: 'x', text: 'note', createdAt: 1000 })
  const s1 = sortReviewComments([mk('c3'), mk('c1'), mk('c2')]).map((c) => c.id)
  const s2 = sortReviewComments([mk('c2'), mk('c3'), mk('c1')]).map((c) => c.id)
  assert.deepEqual(s1, ['c1', 'c2', 'c3'])
  assert.deepEqual(s2, ['c1', 'c2', 'c3'])
}

// 5. groupSettings: unlisted keys in a known group sort deterministically by key.
{
  const mk = (key) => ({ key, group: 'security', type: 'bool', value: false, default: false })
  const g1 = groupSettings([mk('z_custom'), mk('a_custom'), mk('m_custom')])[0].items.map((x) => x.key)
  const g2 = groupSettings([mk('m_custom'), mk('z_custom'), mk('a_custom')])[0].items.map((x) => x.key)
  assert.deepEqual(g1, ['a_custom', 'm_custom', 'z_custom'])
  assert.deepEqual(g2, ['a_custom', 'm_custom', 'z_custom'])
}

// 6. noteRecentAgent: deterministic pruning when timestamps tie.
{
  const store = new Map()
  const storage = {
    getItem: (k) => store.get(k) ?? null,
    setItem: (k, v) => store.set(k, v),
  }
  for (let i = 84; i >= 0; i--) {
    noteRecentAgent(`agent-${String(i).padStart(2, '0')}`, 1000, storage)
  }
  const got = Object.keys(readRecentAgents(storage)).sort()
  assert.equal(got.length, 80)
  assert.equal(got[0], 'agent-00')
  assert.equal(got[79], 'agent-79')
}

// 7. suggest: equal-score file completions sort deterministically regardless of input order.
{
  const s1 = suggest({ kind: '@', query: 'ab', start: 0, end: 3 }, { files: ['ab3.ts', 'ab1.ts', 'ab2.ts'] }, null).map((x) => x.label)
  const s2 = suggest({ kind: '@', query: 'ab', start: 0, end: 3 }, { files: ['ab2.ts', 'ab3.ts', 'ab1.ts'] }, null).map((x) => x.label)
  assert.deepEqual(s1, ['ab1.ts', 'ab2.ts', 'ab3.ts'])
  assert.deepEqual(s2, ['ab1.ts', 'ab2.ts', 'ab3.ts'])
}

// 8. selectDrawnTabEvictions: identical `seen` timestamps evict deterministically by tabId order.
{
  const mkEntries = (ids) => [{ tabId: 'tab-vis', seen: 2000 }, ...ids.map((tabId) => ({ tabId, seen: 1000 }))]
  const visible = new Set(['tab-vis'])
  const nonWait1 = selectDrawnTabEvictions(mkEntries(['tab-c', 'tab-a', 'tab-b']), visible, new Set(), 2, 2)
  const nonWait2 = selectDrawnTabEvictions(mkEntries(['tab-b', 'tab-c', 'tab-a']), visible, new Set(), 2, 2)
  assert.deepEqual(nonWait1, ['tab-a', 'tab-b'])
  assert.deepEqual(nonWait2, ['tab-a', 'tab-b'])

  const waiting = new Set(['w-a', 'w-b', 'w-c', 'w-d'])
  const wait1 = selectDrawnTabEvictions(mkEntries(['w-d', 'w-b', 'w-a', 'w-c']), visible, waiting, 3, 2)
  const wait2 = selectDrawnTabEvictions(mkEntries(['w-a', 'w-c', 'w-d', 'w-b']), visible, waiting, 3, 2)
  assert.deepEqual(wait1, ['w-a', 'w-b'])
  assert.deepEqual(wait2, ['w-a', 'w-b'])
}

// 9. Source contracts for component-inline comparators.
{
  const termSrc = readSrc('../src/pages/Terminal.tsx')
  const createdSorts = termSrc.match(/\.sort\(\(a, b\) => a\.created_at - b\.created_at \|\| a\.id\.localeCompare\(b\.id\)\)/g) ?? []
  assert.equal(createdSorts.length, 2, 'Terminal.tsx session swipe and session switcher must tie-break by id')

  const newSessSrc = readSrc('../src/terminal/NewSessionDialog.tsx')
  assert.match(newSessSrc, /b\.last_connected_at - a\.last_connected_at \|\| a\.name\.localeCompare\(b\.name\) \|\| a\.id - b\.id/)

  const adminSrc = readSrc('../src/pages/Admin.tsx')
  const reasonSorts = adminSrc.match(/\.sort\(\(a, b\) => b\[1\] - a\[1\] \|\| a\[0\]\.localeCompare\(b\[0\]\)\)/g) ?? []
  assert.equal(reasonSorts.length, 2, 'Admin.tsx refusal reasons dropdown and chips must both tie-break by key')

  const filesSrc = readSrc('../src/terminal/FilesDialog.tsx')
  assert.match(filesSrc, /collator\.compare\(a\.name, b\.name\) \|\| \(a\.name < b\.name \? -1 : a\.name > b\.name \? 1 : 0\)/)

  const agentsChatSrc = readSrc('../src/pages/AgentsChat.tsx')
  assert.match(agentsChatSrc, /reconcileDrawnViewPool</)

  const convoPerfSrc = readSrc('../src/terminal/convoPerf.ts')
  assert.match(convoPerfSrc, /selectDrawnTabEvictions\(/)
  assert.match(convoPerfSrc, /\.sort\(\(a, b\) => a\.seen - b\.seen \|\| a\.slotId\.localeCompare\(b\.slotId\)\)/)
  assert.match(convoPerfSrc, /\.sort\(\(a, b\) => b\.seen - a\.seen \|\| b\.tabId\.localeCompare\(a\.tabId\)\)/)
  const evictSorts = convoPerfSrc.match(/\.sort\(\(a, b\) => a\.seen - b\.seen \|\| a\.tabId\.localeCompare\(b\.tabId\)\)/g) ?? []
  assert.equal(evictSorts.length, 2, 'convoPerf.ts nonWaiting and excessWaiting evictions must tie-break by tabId')

  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  assert.match(convoSrc, /pickMostUsedQuotaWindow\(groups, pick, now\)/)
}

console.log('stable-sort: all tests passed')
