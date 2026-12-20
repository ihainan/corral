import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function transpileToDataUrl(relPath, replacements = []) {
  const srcPath = fileURLToPath(new URL(relPath, import.meta.url))
  let src = readFileSync(srcPath, 'utf8')
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  let out = outputText
  for (const [pat, rep] of replacements) out = out.replace(pat, rep)
  return `data:text/javascript;base64,${Buffer.from(out).toString('base64')}`
}

function loadTs(relPath, replacements = []) {
  return import(transpileToDataUrl(relPath, replacements))
}

const sideStateUrl = transpileToDataUrl('../src/terminal/sideState.ts')

const {
  parsePaletteQuery,
  applyPalettePrefix,
  highlightMatches,
  sortPaletteAgents,
  capGroupItems,
  moreItemKey,
  initialPaletteSelection,
  stepPaletteSelection,
  agentPaletteStatus,
  readRecentAgents,
  noteRecentAgent,
  readRecentCommands,
  noteRecentCommand,
  clearRecentCommands,
  sortPaletteCommands,
  resolvePaletteContext,
  paletteGroupOrder,
  isPaletteShortcut,
  isPaletteCommandShortcut,
  splitShortcutCaps,
  resolveFocusedAgentKey,
  resolveActiveAgentTab,
  resolveInitialAgentSession,
  queuePendingPaletteAction,
  consumePendingPaletteAction,
  consumePendingPaletteActionEntry,
  currentPaletteUid,
  clearPendingPaletteAction,
  PENDING_PALETTE_ACTION_TTL_MS,
  PALETTE_CAPS,
} = await loadTs('../src/paletteLogic.ts', [[/from\s+['"]\.\/terminal\/sideState['"]/, `from '${sideStateUrl}'`]])

const { unpinAgentTab } = await loadTs('../src/terminal/agentTabPolicy.ts')

if (!globalThis.navigator) {
  Object.defineProperty(globalThis, 'navigator', { value: { platform: 'Linux' }, configurable: true, writable: true })
}
const pageKeysSrc = readFileSync(fileURLToPath(new URL('../src/terminal/pageKeys.ts', import.meta.url)), 'utf8')
  .replace(/^import .* from '\.\.\/storage'\r?\n/m, 'const local = { get: () => null, set: () => {} };\n')
  .replace(/^import .* from '\.\/railKeys'\r?\n/m, 'const railDigit = () => 0;\n')
const pageKeysJs = ts.transpileModule(pageKeysSrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
}).outputText
const {
  filesPanelKey,
  changesPanelKey,
  findInConvoKey,
  modelPickKey,
  tabStepKey,
  splitToggleKey,
  subsOpenKey,
  terminalHasKeys,
} = await import(`data:text/javascript;base64,${Buffer.from(pageKeysJs).toString('base64')}`)

// 1. Prefix parsing (ASCII + fullwidth + whitespace)
assert.deepEqual(parsePaletteQuery(''), { mode: 'all', prefix: '', query: '' })
assert.deepEqual(parsePaletteQuery('corral'), { mode: 'all', prefix: '', query: 'corral' })
assert.deepEqual(parsePaletteQuery('>'), { mode: 'commands', prefix: '>', query: '' })
assert.deepEqual(parsePaletteQuery('  > theme dark'), { mode: 'commands', prefix: '>', query: 'theme dark' })
assert.deepEqual(parsePaletteQuery('＞ 主题'), { mode: 'commands', prefix: '>', query: '主题' })
assert.deepEqual(parsePaletteQuery('@host-a'), { mode: 'hosts', prefix: '@', query: 'host-a' })
assert.deepEqual(parsePaletteQuery('＠prod'), { mode: 'hosts', prefix: '@', query: 'prod' })
assert.deepEqual(parsePaletteQuery('#blog'), { mode: 'agents', prefix: '#', query: 'blog' })
assert.deepEqual(parsePaletteQuery('＃ 会话'), { mode: 'agents', prefix: '#', query: '会话' })

// 2. Prefix toggle helper
assert.equal(applyPalettePrefix('', '>'), '>')
assert.equal(applyPalettePrefix('theme', '>'), '> theme')
assert.equal(applyPalettePrefix('> theme', '>'), 'theme')
assert.equal(applyPalettePrefix('> theme', '@'), '@ theme')
assert.equal(applyPalettePrefix('@', '@'), '')

// 3. Match highlighting (case-insensitive, multi-token, overlapping, Chinese)
assert.deepEqual(highlightMatches('Corral Dev', ''), [{ text: 'Corral Dev', hit: false }])
assert.deepEqual(highlightMatches('Corral Dev', 'ral'), [
  { text: 'Cor', hit: false },
  { text: 'ral', hit: true },
  { text: ' Dev', hit: false },
])
assert.deepEqual(highlightMatches('Acme Blog System', 'blog acm'), [
  { text: 'Acm', hit: true },
  { text: 'e ', hit: false },
  { text: 'Blog', hit: true },
  { text: ' System', hit: false },
])
assert.deepEqual(highlightMatches('abcdef', 'bcd cde'), [
  { text: 'a', hit: false },
  { text: 'bcde', hit: true },
  { text: 'f', hit: false },
])
assert.deepEqual(highlightMatches('主题：深色', '深色'), [
  { text: '主题：', hit: false },
  { text: '深色', hit: true },
])

// 4. Empty-query agent sorting: blocked -> working -> most recently used
const sorted = sortPaletteAgents([
  { key: 'idle-old', status: 'idle', since: 1000, hostName: 'h1', ws: 'a' },
  { key: 'done-recent', status: 'done', since: 2000, recentAt: 9000, hostName: 'h1', ws: 'b' },
  { key: 'working-1', status: 'working', since: 3000, hostName: 'h1', ws: 'c' },
  { key: 'blocked-1', status: 'blocked', since: 1500, hostName: 'h1', ws: 'd' },
  { key: 'blocked-newer', status: 'blocked', since: 5000, hostName: 'h1', ws: 'e' },
  { key: 'idle-mid', status: 'idle', since: 4000, hostName: 'h1', ws: 'f' },
  { key: 'lost-blocked', status: 'blocked', lost: true, since: 8000, hostName: 'h1', ws: 'g' },
])
assert.deepEqual(
  sorted.map((x) => x.key),
  ['blocked-newer', 'blocked-1', 'working-1', 'done-recent', 'lost-blocked', 'idle-mid', 'idle-old'],
)

// 5. Group capping + "N more" navigable option & expansion focus handoff
const capped = capGroupItems([1, 2, 3, 4, 5, 6, 7, 8], PALETTE_CAPS.all.agents, false)
assert.deepEqual(capped.shown, [1, 2, 3, 4, 5, 6])
assert.equal(capped.more, 2)
assert.equal(capped.firstMore, 7)
const expanded = capGroupItems([1, 2, 3, 4, 5, 6, 7, 8], PALETTE_CAPS.all.agents, true)
assert.equal(expanded.shown.length, 8)
assert.equal(expanded.more, 0)
assert.equal(expanded.firstMore, null)

// 5b. "N more" entry participates in ArrowDown/ArrowUp navigation
const singleKeys = Array.from({ length: 20 }, (_, i) => `a k${i}`)
const withMoreKeys = [...singleKeys, moreItemKey('agents')]
assert.equal(stepPaletteSelection(withMoreKeys, 19, null, 1), 20) // lands on more:agents
assert.equal(withMoreKeys[20], 'more:agents')
assert.equal(stepPaletteSelection(withMoreKeys, 20, null, 1), 0) // wraps back to first
assert.equal(stepPaletteSelection(withMoreKeys, 0, null, -1), 20) // ArrowUp reaches more:agents

// 5c. Split-view focused current session resolution & active tab consistency
const splitRows = [
  { key: 'k0', s: { id: 's0' }, a: { pane_id: 'p0' } },
  { key: 'k1', s: { id: 's1' }, a: { pane_id: 'p1' } },
  { key: 'k2', s: { id: 's2' }, a: { pane_id: 'p2' } },
]
const splitTabSec = { id: 'tab1', key: 'k0', s: 's0', pane: 'p0', split: 'k1', focus: 'secondary' }
const splitTabPri = { id: 'tab1', key: 'k0', s: 's0', pane: 'p0', split: 'k1', focus: 'primary' }
const otherTab = { id: 'tab2', key: 'k2', s: 's2', pane: 'p2' }
// Secondary pane focused -> current session is k1 even though URL stays on s0/p0
assert.equal(
  resolveFocusedAgentKey({ path: '/agents', search: '?s=s0&pane=p0', wide700: true, frontTab: splitTabSec, rows: splitRows }),
  'k1',
)
assert.equal(
  resolveFocusedAgentKey({ path: '/agents', search: '', wide700: true, frontTab: splitTabSec, rows: splitRows }),
  'k1',
)
// Primary pane focused -> current session is k0
assert.equal(
  resolveFocusedAgentKey({ path: '/agents', search: '?s=s0&pane=p0', wide700: true, frontTab: splitTabPri, rows: splitRows }),
  'k0',
)
// Explicit URL pointing to another session overrides frontTab
assert.equal(
  resolveFocusedAgentKey({ path: '/agents', search: '?s=s2&pane=p2', wide700: true, frontTab: splitTabSec, rows: splitRows }),
  'k2',
)
// resolveActiveAgentTab matches the owning tab for both primary, secondary split, and URL-addressed tabs
assert.equal(resolveActiveAgentTab([splitTabSec, otherTab], splitTabSec, 'k1')?.id, 'tab1')
assert.equal(resolveActiveAgentTab([splitTabSec, otherTab], splitTabSec, 'k2')?.id, 'tab2')
assert.equal(resolveFocusedAgentKey({ path: '/keys', search: '', wide700: true, frontTab: splitTabSec, rows: splitRows }), null)

// 5c-2. Exited historical agent tab + live agent tab on the same pane (?inst= disambiguation)
const mixedRows = [
  { key: '1||%1', s: { id: 's1' }, a: { pane_id: '%1', instance_id: 'inst_live', exited: false } },
  { key: 'exited-row|1||%1|inst_prev', s: { id: 's1' }, a: { pane_id: '%1', instance_id: 'inst_prev', exited: true } },
  {
    key: 'exited-inst|1|inst_solo',
    s: { id: 'exited:1:inst_solo', standalone_exited: true },
    a: { pane_id: '%9', instance_id: 'inst_solo', exited: true },
  },
]
const livePaneTab = { id: 'tab-live', key: '1||%1', s: 's1', pane: '%1' }
const exitedPaneTab = { id: 'tab-exited', key: 'exited-row|1||%1|inst_prev', s: 's1', pane: '%1' }
const exitedSplitTab = { ...exitedPaneTab, split: '1||%1', focus: 'secondary' }
const liveSplitTab = { ...livePaneTab, split: 'exited-row|1||%1|inst_prev', focus: 'secondary' }
const mixedTabs = [livePaneTab, exitedPaneTab]

// Viewing ?s=s1&pane=%251&inst=inst_prev resolves to the historical exited tab (not the live tab)
const histKey = resolveFocusedAgentKey({
  path: '/agents',
  search: '?s=s1&pane=%251&inst=inst_prev',
  wide700: true,
  frontTab: exitedPaneTab,
  rows: mixedRows,
})
assert.equal(histKey, 'exited-row|1||%1|inst_prev')
assert.equal(resolveActiveAgentTab(mixedTabs, exitedPaneTab, histKey)?.id, 'tab-exited')
// Even if frontTab was still pointing at the live (or split live) tab, explicit ?inst= selects historical tab
const histKeyFromLiveFront = resolveFocusedAgentKey({
  path: '/agents',
  search: '?s=s1&pane=%251&inst=inst_prev',
  wide700: true,
  frontTab: liveSplitTab,
  rows: mixedRows,
})
assert.equal(histKeyFromLiveFront, 'exited-row|1||%1|inst_prev')
assert.equal(resolveActiveAgentTab(mixedTabs, livePaneTab, histKeyFromLiveFront)?.id, 'tab-exited')

// Viewing ?s=s1&pane=%251 (no inst) resolves to the live tab even if frontTab was the historical exited tab
const liveKeyFromExitedFront = resolveFocusedAgentKey({
  path: '/agents',
  search: '?s=s1&pane=%251',
  wide700: true,
  frontTab: exitedSplitTab,
  rows: mixedRows,
})
assert.equal(liveKeyFromExitedFront, '1||%1')
assert.equal(resolveActiveAgentTab(mixedTabs, exitedPaneTab, liveKeyFromExitedFront)?.id, 'tab-live')

// Unknown ?inst= while rows are loaded must not fall through to matching the live pane row
assert.equal(
  resolveFocusedAgentKey({
    path: '/agents',
    search: '?s=s1&pane=%251&inst=inst_unknown',
    wide700: true,
    frontTab: livePaneTab,
    rows: mixedRows,
  }),
  null,
)
// Standalone exited row resolves by ?inst= even when s differs
assert.equal(
  resolveFocusedAgentKey({
    path: '/agents',
    search: '?s=old-sess&pane=%259&inst=inst_solo',
    wide700: true,
    frontTab: livePaneTab,
    rows: mixedRows,
  }),
  'exited-inst|1|inst_solo',
)
// While rows are still empty (loading), matching exited frontTab is preserved
assert.equal(
  resolveFocusedAgentKey({
    path: '/agents',
    search: '?s=s1&pane=%251&inst=inst_prev',
    wide700: true,
    frontTab: exitedPaneTab,
    rows: [],
  }),
  'exited-row|1||%1|inst_prev',
)

// 5c-3. Scoped pendingPaletteAction: same uid within TTL, rejected+cleared on uid change or expiry
const prevStorageUid = globalThis.__corralStorageUid
try {
  const isSubsRefresh = (a) => a.type === 'subs-refresh-all'
  globalThis.__corralStorageUid = 1
  queuePendingPaletteAction({ type: 'subs-refresh-all' }, 10_000)
  assert.deepEqual(consumePendingPaletteAction(isSubsRefresh, 10_000 + PENDING_PALETTE_ACTION_TTL_MS), {
    type: 'subs-refresh-all',
  })
  // Already consumed
  assert.equal(consumePendingPaletteAction(isSubsRefresh, 10_000 + PENDING_PALETTE_ACTION_TTL_MS), null)

  // Account switch (1 -> 2) rejects and clears (even if uid later returns to 1)
  globalThis.__corralStorageUid = 1
  queuePendingPaletteAction({ type: 'subs-refresh-all' }, 20_000)
  globalThis.__corralStorageUid = 2
  assert.equal(consumePendingPaletteAction(isSubsRefresh, 21_000), null)
  globalThis.__corralStorageUid = 1
  assert.equal(consumePendingPaletteAction(isSubsRefresh, 21_500), null)

  // Sign-out then sign-in (1 -> null -> 2) rejects and clears
  globalThis.__corralStorageUid = 1
  queuePendingPaletteAction({ type: 'keys-generate' }, 30_000)
  globalThis.__corralStorageUid = null
  assert.equal(consumePendingPaletteAction((a) => a.type === 'keys-generate', 30_500), null)
  globalThis.__corralStorageUid = 2
  assert.equal(consumePendingPaletteAction((a) => a.type === 'keys-generate', 31_000), null)

  // TTL expiry rejects and clears
  globalThis.__corralStorageUid = 1
  queuePendingPaletteAction({ type: 'subs-refresh-all' }, 40_000)
  assert.equal(consumePendingPaletteAction(isSubsRefresh, 40_000 + PENDING_PALETTE_ACTION_TTL_MS + 1), null)
  assert.equal(consumePendingPaletteAction(isSubsRefresh, 40_500), null)

  // Clock rollback (now < queuedAt) rejects and clears
  queuePendingPaletteAction({ type: 'subs-refresh-all' }, 50_000)
  assert.equal(consumePendingPaletteAction(isSubsRefresh, 49_999), null)
  assert.equal(consumePendingPaletteAction(isSubsRefresh, 50_001), null)

  // Explicit clear drops queued action
  queuePendingPaletteAction({ type: 'keys-import' }, 60_000)
  clearPendingPaletteAction()
  assert.equal(consumePendingPaletteAction((a) => a.type === 'keys-import', 60_100), null)

  // consumePendingPaletteActionEntry preserves uid, queuedAt, and expiresAt
  globalThis.__corralStorageUid = 7
  assert.equal(currentPaletteUid(), 7)
  queuePendingPaletteAction({ type: 'subs-refresh-all' }, 70_000)
  assert.deepEqual(consumePendingPaletteActionEntry(isSubsRefresh, 75_000), {
    action: { type: 'subs-refresh-all' },
    uid: 7,
    queuedAt: 70_000,
    expiresAt: 70_000 + PENDING_PALETTE_ACTION_TTL_MS,
  })
  assert.equal(consumePendingPaletteActionEntry(isSubsRefresh, 75_000), null)
  // Expired entry returns null and clears
  queuePendingPaletteAction({ type: 'subs-refresh-all' }, 80_000)
  assert.equal(consumePendingPaletteActionEntry(isSubsRefresh, 80_000 + PENDING_PALETTE_ACTION_TTL_MS + 1), null)
  globalThis.__corralStorageUid = null
  assert.equal(currentPaletteUid(), null)
} finally {
  if (prevStorageUid === undefined) delete globalThis.__corralStorageUid
  else globalThis.__corralStorageUid = prevStorageUid
  clearPendingPaletteAction()
}

// 5d. "New agent on Host B": never silently fall back to Host A when Host B has no mux session
const hostSessions = [
  { id: 'sess-a', host_id: 10 },
  { id: 'sess-c', host_id: 30 },
]
assert.deepEqual(resolveInitialAgentSession({ herdrs: hostSessions, initialHostId: 10 }), {
  sid: 'sess-a',
  hostMissing: false,
})
assert.deepEqual(resolveInitialAgentSession({ herdrs: hostSessions, initialHostId: 20 }), {
  sid: '',
  hostMissing: true,
})
assert.deepEqual(resolveInitialAgentSession({ herdrs: hostSessions }), {
  sid: 'sess-a',
  hostMissing: false,
})
assert.deepEqual(resolveInitialAgentSession({ herdrs: hostSessions, parentSessionId: 'sess-c', initialHostId: 20 }), {
  sid: 'sess-c',
  hostMissing: false,
})

// 6. Current session in list: not pre-selected when query empty, arrows step from current session
const keys = ['a 1', 'a 2', 'a 3', 'h 1']
assert.equal(initialPaletteSelection(keys, 'a 2', { hasQuery: false, mode: 'all' }), -1)
assert.equal(stepPaletteSelection(keys, -1, 'a 2', 1), 2) // ArrowDown starts from 'a 2' -> 'a 3'
assert.equal(stepPaletteSelection(keys, -1, 'a 2', -1), 0) // ArrowUp starts from 'a 2' -> 'a 1'
assert.equal(stepPaletteSelection(keys, -1, 'a 1', -1), 3) // wraps to last
assert.equal(stepPaletteSelection(keys, 2, 'a 2', 1), 3) // normal stepping once selected
assert.equal(stepPaletteSelection(keys, 3, 'a 2', 1), 0) // wraps to first
// With search query: first item is pre-selected
assert.equal(initialPaletteSelection(keys, 'a 2', { hasQuery: true, mode: 'all' }), 0)
// Current session not in list (e.g. > commands mode): first item is pre-selected
assert.equal(initialPaletteSelection(['c 1', 'c 2'], 'a 2', { hasQuery: false, mode: 'commands' }), 0)
// Empty list
assert.equal(initialPaletteSelection([], 'a 2', { hasQuery: false, mode: 'all' }), -1)
assert.equal(stepPaletteSelection([], -1, 'a 2', 1), -1)

// 7. Status mapping matches sidebar keys (convo.status.*) and unified priority
assert.deepEqual(agentPaletteStatus({ status: 'blocked' }), { tone: 'blocked', labelKey: 'convo.status.blocked' })
assert.deepEqual(agentPaletteStatus({ status: 'blocked', bg: 'running' }), { tone: 'blocked', labelKey: 'convo.status.blocked' })
assert.deepEqual(agentPaletteStatus({ status: 'done', failed: 'rate_limit', bg: 'running' }), { tone: 'failed', labelKey: 'convo.status.failed', hasBg: true })
assert.deepEqual(agentPaletteStatus({ status: 'done', bg: 'running' }), { tone: 'done', labelKey: 'convo.status.done', hasBg: true })
assert.deepEqual(agentPaletteStatus({ status: 'working' }), { tone: 'working', labelKey: 'convo.status.working' })
assert.deepEqual(agentPaletteStatus({ status: 'working', bg: 'running' }), { tone: 'working', labelKey: 'convo.status.working' })
assert.deepEqual(agentPaletteStatus({ status: 'idle', bg: 'running' }), { tone: 'bg', labelKey: 'convo.status.bg' })
assert.deepEqual(agentPaletteStatus({ status: 'done', bg: 'stale' }), { tone: 'stale', labelKey: 'convo.status.bgStale' })
assert.deepEqual(agentPaletteStatus({ status: 'idle', bg: 'stale' }), { tone: 'stale', labelKey: 'convo.status.bgStale' })
assert.deepEqual(agentPaletteStatus({ status: 'done' }), { tone: 'done', labelKey: 'convo.status.done' })
assert.deepEqual(agentPaletteStatus({ status: 'idle' }), { tone: 'idle', labelKey: 'convo.status.idle' })
assert.deepEqual(agentPaletteStatus({ status: 'blocked', lost: true }), { tone: '', labelKey: '' })

// 8. Recency storage helper
const mem = new Map()
const fakeStorage = {
  getItem: (k) => mem.get(k) ?? null,
  setItem: (k, v) => mem.set(k, v),
}
noteRecentAgent('agent-a', 1000, fakeStorage)
noteRecentAgent('agent-b', 2000, fakeStorage)
assert.deepEqual(readRecentAgents(fakeStorage), { 'agent-b': 2000, 'agent-a': 1000 })

// 9. Unpinning a tab preserves at-most-one preview tab invariant
const tabList = [
  { id: 't1', key: 'k1', s: 's1' },
  { id: 't2', key: 'k2', s: 's2', preview: true },
]
const unpinned = unpinAgentTab(tabList, 't1')
assert.equal(unpinned.changed, true)
assert.equal(unpinned.tabs[0].preview, true)
assert.equal('preview' in unpinned.tabs[1], false)
assert.equal(unpinAgentTab(unpinned.tabs, 't1').changed, false)

// 10. UI/CSS/i18n contract checks
const paletteSrc = readFileSync(fileURLToPath(new URL('../src/palette.tsx', import.meta.url)), 'utf8')
assert.match(paletteSrc, /me\?\.role === 'admin'/)
assert.match(paletteSrc, /showShortcuts/)
assert.match(paletteSrc, /palette-modes/)
assert.match(paletteSrc, /palette-more/)
// Tab / Shift+Tab must not move focus out of palette search input (even on touch with Close button + hardware keyboard)
assert.match(paletteSrc, /pinFocus='\[role="combobox"\]'/)
assert.match(paletteSrc, /className="palette-close-btn"\s+tabIndex=\{-1\}/)
assert.match(paletteSrc, /e\.key === 'Tab'[\s\S]*e\.preventDefault\(\)/)
// "N more" is rendered as an aria-selected listbox option
assert.match(paletteSrc, /it\.kind === 'more'[\s\S]*role="option"[\s\S]*className="palette-more"/)
// Admin commands remain in palette for admins without stale rail shortcuts
assert.doesNotMatch(paletteSrc, /order\.push\('users',\s*'audit',\s*'sysconf'\)/)
assert.doesNotMatch(paletteSrc, /shortcut:\s*railShortcut\.(users|audit|sysconf)/)
assert.match(paletteSrc, /key:\s*'c admin-users'[\s\S]*?用户管理[\s\S]*?navigate\('\/admin\/users'\)/)
assert.match(paletteSrc, /key:\s*'c admin-audit'[\s\S]*?navigate\('\/admin\/audit'\)/)
assert.match(paletteSrc, /key:\s*'c admin-settings'[\s\S]*?openSettingsModal\('sysconf'\)/)

const uiSrc = readFileSync(fileURLToPath(new URL('../src/components/ui.tsx', import.meta.url)), 'utf8')
assert.match(uiSrc, /button:not\(\[disabled\]\):not\(\[tabindex="-1"\]\)/)
assert.match(uiSrc, /pinRef\.current[\s\S]*e\.preventDefault\(\)[\s\S]*pinned\.focus\(\)/)

const newAgentSrc = readFileSync(fileURLToPath(new URL('../src/terminal/newAgent.tsx', import.meta.url)), 'utf8')
assert.match(newAgentSrc, /resolveInitialAgentSession/)
assert.match(newAgentSrc, /newAgent\.hostNoSession/)

const appCss = readFileSync(fileURLToPath(new URL('../src/styles/app.css', import.meta.url)), 'utf8')
assert.match(appCss, /@media \(max-width: 599\.98px\)[\s\S]*\.overlay:has\(> \.dialog\.palette\)/)
assert.match(appCss, /max-height:\s*var\(--vv-h,\s*100dvh\)/)
assert.match(appCss, /\.palette-more\[aria-selected='true'\]/)

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
for (const key of [
  'palette.modeCommands',
  'palette.modeHosts',
  'palette.modeAgents',
  'palette.current',
  'palette.opened',
  'palette.more',
  'palette.noneQuery',
  'palette.newAgentOn',
  'palette.openTerminalOn',
  'palette.closeTab',
  'palette.pinTab',
  'palette.unpinTab',
  'palette.toggleSidebar',
  'palette.themeLight',
  'palette.themeDark',
  'palette.themeSystem',
  'palette.switchLang',
  'palette.openFiles',
  'palette.openChanges',
  'palette.copyLink',
  'palette.adminUsers',
  'palette.adminAudit',
  'palette.adminSettings',
  'newAgent.hostNoSession',
  'newAgent.chooseOtherHost',
  'palette.ctx.agentConvo',
  'palette.ctx.terminal',
  'palette.ctx.hosts',
  'palette.recent',
  'palette.clearRecent',
  'palette.toggleTermView',
  'palette.findInConvo',
  'palette.switchModel',
  'palette.switchMode',
  'palette.foldAll',
  'palette.exportMarkdown',
  'palette.openFullTerminal',
  'palette.interruptAgent',
  'palette.splitRight',
  'palette.closeSplit',
  'palette.prevTab',
  'palette.nextTab',
  'palette.focusOtherSplit',
  'palette.closeOtherTabs',
  'palette.returnToAgents',
  'palette.termFiles',
  'palette.termPorts',
  'palette.termAppearance',
  'palette.termShortcuts',
  'palette.addHost',
  'palette.newKey',
  'palette.importKey',
  'palette.refreshSubs',
  'palette.showShortcuts',
  'palette.settingsGeneral',
  'palette.settingsChat',
  'palette.settingsNotifications',
  'palette.settingsTerminal',
  'palette.settingsTouch',
  'palette.settingsAccount',
  'palette.settingsShortcuts',
  'settings.general.scPaletteCmd',
  'settings.general.scFilesPanel',
  'settings.general.scChangesPanel',
  'settings.general.scFindConvo',
  'settings.general.scModelPick',
  'settings.general.scTabStep',
  'settings.general.scSplitToggle',
  'settings.general.scSubs',
]) {
  const hits = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g'))
  assert.equal(hits?.length, 2, `expected zh and en entries for ${key}`)
}

// 11. ⌘⇧P / Ctrl+Shift+P command-mode shortcut, openPalette('> '), and keycap splitting
const evBase = { key: '', code: '', metaKey: false, ctrlKey: false, shiftKey: false, altKey: false, isComposing: false, keyCode: 0 }
assert.equal(isPaletteShortcut({ ...evBase, key: 'k', code: 'KeyK', metaKey: true }, true), true)
assert.equal(isPaletteShortcut({ ...evBase, key: 'K', code: 'KeyK', ctrlKey: true, shiftKey: true }, false), true)
assert.equal(isPaletteCommandShortcut({ ...evBase, key: 'P', code: 'KeyP', metaKey: true, shiftKey: true }, true), true)
assert.equal(isPaletteCommandShortcut({ ...evBase, key: 'P', code: 'KeyP', ctrlKey: true, shiftKey: true }, true), false)
assert.equal(isPaletteCommandShortcut({ ...evBase, key: 'P', code: 'KeyP', ctrlKey: true, shiftKey: true }, false), true)
assert.equal(isPaletteCommandShortcut({ ...evBase, key: 'P', code: 'KeyP', metaKey: true, shiftKey: true }, false), false)
assert.equal(isPaletteCommandShortcut({ ...evBase, key: 'p', code: 'KeyP', metaKey: true, shiftKey: false }, true), false)
assert.equal(isPaletteCommandShortcut({ ...evBase, key: 'P', code: 'KeyP', metaKey: true, shiftKey: true, isComposing: true }, true), false)
assert.equal(isPaletteCommandShortcut({ ...evBase, key: 'P', code: 'KeyP', metaKey: true, shiftKey: true, keyCode: 229 }, true), false)
assert.equal(isPaletteCommandShortcut({ ...evBase, key: 'P', code: 'KeyP', metaKey: true, shiftKey: true, altKey: true }, true), false)
assert.deepEqual(splitShortcutCaps('⌘⇧P'), ['⌘', '⇧', 'P'])
assert.deepEqual(splitShortcutCaps('Ctrl+Shift+P'), ['Ctrl', 'Shift', 'P'])
assert.deepEqual(splitShortcutCaps('⌥⇧D'), ['⌥', '⇧', 'D'])
assert.deepEqual(splitShortcutCaps('Ctrl+`'), ['Ctrl', '`'])
assert.deepEqual(splitShortcutCaps('⌥1–9'), ['⌥', '1–9'])
assert.match(paletteSrc, /isPaletteCommandShortcut/)
assert.match(paletteSrc, /initialQuery:\s*'> '/)

// 12. MRU recent command storage & VS Code-style sorting (recency + contextBoost + query score)
const cmdMem = new Map()
const fakeCmdStorage = {
  getItem: (k) => cmdMem.get(k) ?? null,
  setItem: (k, v) => cmdMem.set(k, v),
  removeItem: (k) => cmdMem.delete(k),
}
noteRecentCommand('c theme-dark', 1000, fakeCmdStorage)
noteRecentCommand('c export-md', 3000, fakeCmdStorage)
noteRecentCommand('c files', 2000, fakeCmdStorage)
const recMap = readRecentCommands(fakeCmdStorage)
assert.deepEqual(recMap, { 'c export-md': 3000, 'c files': 2000, 'c theme-dark': 1000 })

const sampleCmds = [
  { key: 'c global', title: 'Open settings', sub: 'Settings', keywords: 'settings', contextBoost: 2 },
  { key: 'c theme-dark', title: 'Theme: Dark', sub: 'Appearance', keywords: 'theme dark', contextBoost: 2 },
  { key: 'c convo-new', title: 'Find in conversation', sub: 'Conversation', keywords: 'find search', contextBoost: 0 },
  { key: 'c files', title: 'Toggle files panel', sub: 'Conversation', keywords: 'files panel', contextBoost: 0 },
  { key: 'c export-md', title: 'Export conversation as Markdown', sub: 'Conversation', keywords: 'export md', contextBoost: 0 },
  { key: 'c tab-close', title: 'Close current tab', sub: 'Tabs', keywords: 'close tab', contextBoost: 1 },
  { key: 'c clear-recent', title: 'Clear recently used commands', sub: 'Settings', keywords: 'clear', contextBoost: 4, skipRecent: true },
]
const emptySorted = sortPaletteCommands(sampleCmds, { recent: recMap, context: 'agent-convo', hasQuery: false })
assert.deepEqual(
  emptySorted.map((c) => c.key),
  ['c export-md', 'c files', 'c theme-dark', 'c convo-new', 'c tab-close', 'c global', 'c clear-recent'],
)

// Query matching: title prefix > title substring > subtitle/keyword; MRU breaks ties
const queryCmds = [
  { key: 'c kw', title: 'Open panel', sub: 'Conversation', keywords: 'find', contextBoost: 0 },
  { key: 'c sub', title: 'Search messages', sub: 'Find in thread', keywords: 'find', contextBoost: 0 },
  { key: 'c mid', title: 'Quick find item', sub: 'General', keywords: 'find', contextBoost: 2 },
  { key: 'c pre-old', title: 'Find files', sub: 'General', keywords: 'find', contextBoost: 2 },
  { key: 'c pre-mru', title: 'Find in conversation', sub: 'Conversation', keywords: 'find', contextBoost: 0 },
]
const querySorted = sortPaletteCommands(queryCmds, {
  recent: { 'c pre-mru': 5000 },
  context: 'agent-convo',
  hasQuery: true,
  query: 'find',
})
assert.deepEqual(
  querySorted.map((c) => c.key),
  ['c pre-mru', 'c pre-old', 'c mid', 'c sub', 'c kw'],
)

clearRecentCommands(fakeCmdStorage)
assert.deepEqual(readRecentCommands(fakeCmdStorage), {})

// 13. Context resolution & context-aware group ordering
assert.equal(resolvePaletteContext({ path: '/agents', inAgentConvo: true }), 'agent-convo')
assert.equal(resolvePaletteContext({ path: '/agents', inAgentConvo: false }), 'agents-list')
assert.equal(resolvePaletteContext({ path: '/t/abc', inAgentConvo: false }), 'terminal')
assert.equal(resolvePaletteContext({ path: '/', inAgentConvo: false }), 'hosts')
assert.equal(resolvePaletteContext({ path: '/keys', inAgentConvo: false }), 'keys')
assert.equal(resolvePaletteContext({ path: '/subscriptions', inAgentConvo: false }), 'subscriptions')
assert.equal(resolvePaletteContext({ path: '/settings/general', inAgentConvo: false }), 'settings')
assert.equal(resolvePaletteContext({ path: '/admin/users', inAgentConvo: false }), 'admin')
assert.deepEqual(paletteGroupOrder('hosts', false), ['hosts', 'commands', 'agents'])
assert.deepEqual(paletteGroupOrder('terminal', false), ['commands', 'agents', 'hosts'])
assert.deepEqual(paletteGroupOrder('agent-convo', false), ['agents', 'commands', 'hosts'])

// 14. New competitor shortcuts: e.code matching (Mac Option mutated e.key), AltGr exclusion, IME exclusion, .xterm guard
// Files panel: ⌘⇧E / Ctrl+Shift+E
assert.equal(filesPanelKey({ ...evBase, key: 'E', code: 'KeyE', metaKey: true, shiftKey: true }, true), true)
assert.equal(filesPanelKey({ ...evBase, key: 'E', code: 'KeyE', ctrlKey: true, shiftKey: true }, false), true)
assert.equal(filesPanelKey({ ...evBase, key: 'E', code: 'KeyE', ctrlKey: true, shiftKey: true }, true), false)
assert.equal(filesPanelKey({ ...evBase, key: 'E', code: 'KeyE', metaKey: true, shiftKey: true, isComposing: true }, true), false)

// Git changes panel: ⌥⇧D / Alt+Shift+D (Mac Option+Shift+D yields 'Î')
assert.equal(changesPanelKey({ ...evBase, key: 'Î', code: 'KeyD', altKey: true, shiftKey: true }), true)
assert.equal(changesPanelKey({ ...evBase, key: 'D', code: 'KeyD', altKey: true, shiftKey: true, ctrlKey: true }), false) // AltGr excluded
assert.equal(changesPanelKey({ ...evBase, key: 'D', code: 'KeyD', altKey: true, shiftKey: true, metaKey: true }), false)
assert.equal(changesPanelKey({ ...evBase, key: 'Î', code: 'KeyD', altKey: true, shiftKey: true, keyCode: 229 }), false)

// Find in conversation: ⌥F / Alt+F (Mac Option+F yields 'ƒ')
assert.equal(findInConvoKey({ ...evBase, key: 'ƒ', code: 'KeyF', altKey: true }), true)
assert.equal(findInConvoKey({ ...evBase, key: 'f', code: 'KeyF', altKey: true, ctrlKey: true }), false) // AltGr excluded
assert.equal(findInConvoKey({ ...evBase, key: 'F', code: 'KeyF', altKey: true, shiftKey: true }), false)
assert.equal(findInConvoKey({ ...evBase, key: 'ƒ', code: 'KeyF', altKey: true, isComposing: true }), false)

// Model picker: ⌥M / Alt+M (Mac Option+M yields 'µ')
assert.equal(modelPickKey({ ...evBase, key: 'µ', code: 'KeyM', altKey: true }), true)
assert.equal(modelPickKey({ ...evBase, key: 'm', code: 'KeyM', altKey: true, ctrlKey: true }), false) // AltGr excluded
assert.equal(modelPickKey({ ...evBase, key: 'µ', code: 'KeyM', altKey: true, isComposing: true }), false)

// Tab step: ⌥[ / ⌥] (Mac yields '“' / '‘')
assert.equal(tabStepKey({ ...evBase, key: '“', code: 'BracketLeft', altKey: true }), -1)
assert.equal(tabStepKey({ ...evBase, key: '‘', code: 'BracketRight', altKey: true }), 1)
assert.equal(tabStepKey({ ...evBase, key: '[', code: 'BracketLeft', altKey: true, ctrlKey: true }), 0) // AltGr excluded
assert.equal(tabStepKey({ ...evBase, key: '{', code: 'BracketLeft', altKey: true, shiftKey: true }), 0)
assert.equal(tabStepKey({ ...evBase, key: '“', code: 'BracketLeft', altKey: true, keyCode: 229 }), 0)

// Split toggle: ⌥\ (Mac yields '«')
assert.equal(splitToggleKey({ ...evBase, key: '«', code: 'Backslash', altKey: true }), true)
assert.equal(splitToggleKey({ ...evBase, key: '\\', code: 'Backslash', altKey: true, ctrlKey: true }), false) // AltGr excluded
assert.equal(splitToggleKey({ ...evBase, key: '«', code: 'Backslash', altKey: true, isComposing: true }), false)

// Subscriptions open: ⌥U (Mac yields 'Dead')
assert.equal(subsOpenKey({ ...evBase, key: 'Dead', code: 'KeyU', altKey: true }), true)
assert.equal(subsOpenKey({ ...evBase, key: 'u', code: 'KeyU', altKey: true, ctrlKey: true }), false) // AltGr excluded
assert.equal(subsOpenKey({ ...evBase, key: 'Dead', code: 'KeyU', altKey: true, keyCode: 229 }), false)

// .xterm focus boundary: terminalHasKeys protects terminal readline keys (e.g. Alt+F) when keysFirst !== 'corral'
class FakeElement {
  constructor(inXterm) {
    this.inXterm = inXterm
  }
  closest(sel) {
    return sel === '.xterm' && this.inXterm ? this : null
  }
}
const prevElement = globalThis.Element
globalThis.Element = FakeElement
try {
  const xtermEv = { target: new FakeElement(true) }
  const pageEv = { target: new FakeElement(false) }
  assert.equal(terminalHasKeys(xtermEv, 'terminal'), true)
  assert.equal(terminalHasKeys(xtermEv, undefined), true)
  assert.equal(terminalHasKeys(xtermEv, 'corral'), false)
  assert.equal(terminalHasKeys(pageEv, 'terminal'), false)
} finally {
  if (prevElement === undefined) delete globalThis.Element
  else globalThis.Element = prevElement
}

// Verify Conversation.tsx, AgentsChat.tsx, app.tsx, and Settings.tsx wire new shortcuts safely
const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
assert.match(convoSrc, /filesPanelKey\(e,\s*mac\)[\s\S]*?terminalHasKeys\(e,\s*prefsKeysFirst\.current\)/)
assert.match(convoSrc, /changesPanelKey\(e\)[\s\S]*?terminalHasKeys\(e,\s*prefsKeysFirst\.current\)/)
assert.match(convoSrc, /findInConvoKey\(e\)[\s\S]*?terminalHasKeys\(e,\s*prefsKeysFirst\.current\)/)
assert.match(convoSrc, /modelPickKey\(e\)[\s\S]*?terminalHasKeys\(e,\s*prefsKeysFirst\.current\)/)
assert.match(convoSrc, /onStopCommand\?:\s*\(\)\s*=>\s*void/)
assert.match(convoSrc, /a\.type === 'interrupt-agent'[\s\S]*?\(onStopCommand \?\? onStop\)\?\.\(\)/)
assert.doesNotMatch(convoSrc, /\bonInterrupt\b/)
const agentsChatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
assert.match(agentsChatSrc, /tabStepKey\(e\)[\s\S]*?terminalHasKeys\(e,\s*prefs\.keysFirst\)/)
assert.match(agentsChatSrc, /splitToggleKey\(e\)[\s\S]*?terminalHasKeys\(e,\s*prefs\.keysFirst\)/)
assert.match(agentsChatSrc, /onStopCommand=\{[\s\S]*?!interruptDisabled[\s\S]*?stopPlacement\.inComposer[\s\S]*?stopPlacement\.inHeader[\s\S]*?stopPlacement\.inHeaderMenu/)
assert.doesNotMatch(agentsChatSrc, /\bonInterrupt=/)
assert.match(paletteSrc, /!currentRow\.a\.exited[\s\S]*?!currentRow\.lost[\s\S]*?!currentRow\.reconnecting[\s\S]*?!isPi\(currentRow\.a\.agent\)/)
assert.match(paletteSrc, /const urlSearch = useSearch\(\)/)
const appSrc = readFileSync(fileURLToPath(new URL('../src/app.tsx', import.meta.url)), 'utf8')
assert.match(appSrc, /subsOpenKey\(e\)[\s\S]*?terminalHasKeys\(e,\s*getPrefs\(\)\.keysFirst\)/)
assert.match(appSrc, /if \(nextId !== prevId\)[\s\S]*?clearPendingPaletteAction\(\)/)
const subsSrc = readFileSync(fileURLToPath(new URL('../src/pages/Subscriptions.tsx', import.meta.url)), 'utf8')
assert.match(subsSrc, /consumePendingPaletteActionEntry/)
assert.match(subsSrc, /entry\.expiresAt/)
assert.match(subsSrc, /return \(\) => \{[\s\S]*?consumePendingPaletteAction\([\s\S]*?subs-refresh-all[\s\S]*?subs-toggle-hidden/)
const settingsSrc = readFileSync(fileURLToPath(new URL('../src/pages/Settings.tsx', import.meta.url)), 'utf8')
assert.match(settingsSrc, /settings\.general\.scPaletteCmd/)
assert.match(settingsSrc, /settings\.general\.scFilesPanel/)
assert.match(settingsSrc, /settings\.general\.scChangesPanel/)
assert.match(settingsSrc, /settings\.general\.scFindConvo/)
assert.match(settingsSrc, /settings\.general\.scModelPick/)
assert.match(settingsSrc, /settings\.general\.scTabStep/)
assert.match(settingsSrc, /settings\.general\.scSplitToggle/)
assert.match(settingsSrc, /settings\.general\.scSubs/)

console.log('palette tests: all passed')
