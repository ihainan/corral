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
  resolveFocusedAgentKey,
  resolveActiveAgentTab,
  resolveInitialAgentSession,
  PALETTE_CAPS,
} = await loadTs('../src/paletteLogic.ts', [[/from\s+['"]\.\/terminal\/sideState['"]/, `from '${sideStateUrl}'`]])

const { unpinAgentTab } = await loadTs('../src/terminal/agentTabPolicy.ts')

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
]) {
  const hits = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g'))
  assert.equal(hits?.length, 2, `expected zh and en entries for ${key}`)
}

console.log('palette tests: all passed')
