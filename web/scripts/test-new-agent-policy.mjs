import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

const srcPath = fileURLToPath(new URL('../src/terminal/newAgentPolicy.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const {
  STARTABLE_AGENT_KINDS,
  resolveHostAgentKinds,
  pickDefaultAgentKind,
  readLastKindForHost,
  writeLastKindForHost,
  agentSupportsStartupModel,
  isValidStartupModel,
  resolveProvisionalEntry,
} = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)

const tabPolicySrc = readFileSync(fileURLToPath(new URL('../src/terminal/agentTabPolicy.ts', import.meta.url)), 'utf8')
const tabPolicyOut = ts.transpileModule(tabPolicySrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
}).outputText
const { openAgentTab } = await import(
  `data:text/javascript;base64,${Buffer.from(tabPolicyOut).toString('base64')}`
)

// 1. Host agent kind filtering:
// - Unknown / old cached data / empty map / all-unknown -> show all 5 kinds.
for (const agents of [
  undefined,
  null,
  {},
  { claude: 'unknown', codex: 'unknown', opencode: 'unknown', agy: 'unknown', devin: 'unknown' },
]) {
  assert.deepEqual(resolveHostAgentKinds(agents), {
    kinds: [...STARTABLE_AGENT_KINDS],
    known: false,
  })
}

// - Known detection filters strictly to installed kinds in canonical order (pi excluded).
assert.deepEqual(
  resolveHostAgentKinds({
    devin: 'installed',
    codex: 'installed',
    claude: 'missing',
    opencode: 'missing',
    agy: 'missing',
    pi: 'installed',
  }),
  { kinds: ['codex', 'devin'], known: true },
)

// - None installed -> empty kinds with known: true (UI renders explanation instead of empty list).
assert.deepEqual(
  resolveHostAgentKinds({
    claude: 'missing',
    codex: 'missing',
    opencode: 'missing',
    agy: 'missing',
    devin: 'missing',
    pi: 'missing',
  }),
  { kinds: [], known: true },
)

// 2. Default kind selection rules:
// - Uses last kind for host when installed.
assert.equal(pickDefaultAgentKind(['claude', 'codex', 'devin'], 'devin'), 'devin')
assert.equal(pickDefaultAgentKind(['codex', 'opencode'], 'opencode'), 'opencode')

// - Falls back to canonical order (claude -> codex -> opencode -> agy -> devin) when last kind is missing or unset.
assert.equal(pickDefaultAgentKind(['claude', 'codex'], 'devin'), 'claude')
assert.equal(pickDefaultAgentKind(['codex', 'agy', 'devin'], null), 'codex')
assert.equal(pickDefaultAgentKind(['opencode', 'devin'], 'claude'), 'opencode')
assert.equal(pickDefaultAgentKind(['agy', 'devin'], undefined), 'agy')
assert.equal(pickDefaultAgentKind(['devin'], undefined), 'devin')
assert.equal(pickDefaultAgentKind([], 'claude'), null)

// 3. Per-host last-used kind storage (different hosts keep separate defaults).
const mem = new Map()
const store = {
  get: (k) => mem.get(k) ?? null,
  set: (k, v) => mem.set(k, v),
}
assert.equal(readLastKindForHost(store, 1), null)
writeLastKindForHost(store, 1, 'codex')
writeLastKindForHost(store, 2, 'devin')
assert.equal(readLastKindForHost(store, 1), 'codex')
assert.equal(readLastKindForHost(store, 2), 'devin')
assert.equal(readLastKindForHost(store, 3), null)
// Host 1 picks codex; host 2 (if devin uninstalled, only claude+agy) falls back to claude; host 3 defaults to claude.
assert.equal(pickDefaultAgentKind(['claude', 'codex', 'devin'], readLastKindForHost(store, 1)), 'codex')
assert.equal(pickDefaultAgentKind(['claude', 'agy'], readLastKindForHost(store, 2)), 'claude')
assert.equal(pickDefaultAgentKind(['claude', 'codex', 'devin'], readLastKindForHost(store, 3)), 'claude')

// 4. Model field support and validation.
for (const k of STARTABLE_AGENT_KINDS) {
  assert.equal(agentSupportsStartupModel(k), true, `expected ${k} to support startup model`)
}
assert.equal(agentSupportsStartupModel(null), false)
for (const ok of ['', 'opus', 'opus[1m]', 'claude-opus-5-5', 'gpt-5.3-codex', 'opencode-go/deepseek-v4-pro', 'gemini-4-neon-high', 'swe-2-high']) {
  assert.equal(isValidStartupModel(ok), true, `valid model rejected: ${ok}`)
}
for (const bad of ['-m', '--evil', 'opus; rm -rf /', 'gpt$(id)', 'gpt`id`', 'a | b', 'Opus 5.5', 'a\nb']) {
  assert.equal(isValidStartupModel(bad), false, `invalid model accepted: ${bad}`)
}

// 5. Starting a new agent while another agent is already open switches immediately
//    to the new pane (pinned tab + provisional entry before herdr/sessions catches up).
{
  const sess = { id: 'sess1', host_id: 1, persistence: 'herdr', mux_session: 'corraltest' }
  const existingEntry = { key: '1|corraltest|w1:p1', s: sess, pane: 'w1:p1' }
  const initialTabs = [{ id: 'tab-1', key: existingEntry.key, s: sess.id, pane: 'w1:p1' }]
  let seq = 1
  const newKey = '1|corraltest|w2:p1'
  const arriving = {
    s: sess,
    pane: 'w2:p1',
    key: newKey,
    until: Date.now() + 30000,
    openInSplit: false,
    kind: 'opencode',
    label: 'proj',
    dir: '~/proj',
  }
  const tabRes = openAgentTab(
    initialTabs,
    'tab-1',
    { key: newKey, s: sess.id, pane: 'w2:p1' },
    'pinned',
    () => `tab-${++seq}`,
    new Set([existingEntry.key]),
  )
  assert.equal(tabRes.tabs.length, 2, 'new agent opens a new pinned tab alongside the previously open agent')
  assert.equal(tabRes.front, 'tab-2', 'front tab switches immediately to the newly started agent')
  assert.equal(tabRes.tabs[1].key, newKey)

  // Before entries includes w2:p1, picked is undefined -> provisional entry resolves immediately.
  const pick = { s: sess.id, pane: 'w2:p1', key: newKey }
  const prov = resolveProvisionalEntry(pick, undefined, arriving)
  assert.deepEqual(prov, { key: newKey, s: sess, pane: 'w2:p1' })

  // If user switches back to the old agent tab while arriving, provisional does NOT hijack it.
  assert.equal(resolveProvisionalEntry({ s: sess.id, pane: 'w1:p1', key: existingEntry.key }, existingEntry, arriving), undefined)
  assert.equal(resolveProvisionalEntry({ s: sess.id, pane: 'w1:p1', key: existingEntry.key }, undefined, arriving), undefined)

  // Once entries includes w2:p1 (picked is defined), provisional steps aside cleanly.
  const realEntry = { key: newKey, s: sess, pane: 'w2:p1' }
  assert.equal(resolveProvisionalEntry(pick, realEntry, arriving), undefined)
}

// 6. Static wiring checks on NewAgentDialog, AgentsChat, i18n, and responsive/touch CSS.
const newAgentTsx = readFileSync(fileURLToPath(new URL('../src/terminal/newAgent.tsx', import.meta.url)), 'utf8')
const agentsChatTsx = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
const i18nTs = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const termCss = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')

assert.match(newAgentTsx, /resolveHostAgentKinds/)
assert.match(newAgentTsx, /pickDefaultAgentKind/)
assert.match(newAgentTsx, /writeLastKindForHost/)
assert.match(newAgentTsx, /agent-models\?kind=/)
assert.match(newAgentTsx, /newAgent\.noneInstalled/)
assert.match(newAgentTsx, /newAgent\.modelDefault/)
assert.match(agentsChatTsx, /resolveProvisionalEntry\(pick, picked, arriving\)/)
assert.match(agentsChatTsx, /choose\(existing \?\? \{ key, s, pane: pane \|\| undefined \}, 'tab'\)/)
assert.match(i18nTs, /'newAgent\.noneInstalled':/)
assert.match(i18nTs, /'newAgent\.modelDefault': '默认（由智能体决定）'/)
assert.match(i18nTs, /'newAgent\.modelDefault': 'Default \(agent decides\)'/)
assert.match(i18nTs, /'convo\.startingAgent':/)
assert.match(termCss, /\.new-agent-kinds \{\s*display: grid;\s*grid-auto-flow: column;\s*grid-auto-columns: minmax\(0, 1fr\);/)
assert.match(termCss, /@container new-agent \(max-width: 459\.98px\) \{[\s\S]*?\.new-agent-kinds button:last-child:nth-child\(odd\) \{\s*grid-column: 1 \/ -1;/)
assert.doesNotMatch(termCss, /\.new-agent-kinds button > span \{[^}]*text-overflow:\s*ellipsis/)
assert.doesNotMatch(termCss, /\.new-agent-kind-name \{[^}]*text-overflow:\s*ellipsis/)
assert.match(termCss, /\.new-agent-kinds button, \.new-agent-more-toggle \{ min-height: 44px; \}/)
assert.match(newAgentTsx, /role="radiogroup"/)
assert.match(newAgentTsx, /role="radio"/)
assert.match(newAgentTsx, /tabIndex=\{tabbable \? 0 : -1\}/)
assert.match(newAgentTsx, /e\.key === 'ArrowRight' \|\| e\.key === 'ArrowDown'/)
assert.match(agentsChatTsx, /agents\.onlyMineAria/)
assert.match(agentsChatTsx, /agents\.onlyMineCount/)
assert.match(i18nTs, /'agents\.onlyMineCount': '待处理 \{n\}'/)
assert.match(i18nTs, /'agents\.onlyMineCount': 'Waiting \{n\}'/)
assert.match(i18nTs, /'agents\.onlyMineAria': '只看待处理的智能体（\{n\} 个）'/)

// 7. Regression guards for code-review items:
// - NewAgentDialog model reset/fetch effect depends on stable sessId/sessHostId, not the polled sess object.
assert.match(newAgentTsx, /const sessId = sess\?\.id/)
assert.match(newAgentTsx, /const sessHostId = sess\?\.host_id/)
assert.match(newAgentTsx, /\}, \[tab, sessId, sessHostId, kind, noneInstalled\]\)/)
// - Closing a newly started provisional tab cancels `arriving` so polling never re-opens it.
assert.match(agentsChatTsx, /setArriving\(\(a\) => \(a && closedKeys\.has\(a\.key\) \? null : a\)\)/)
assert.match(agentsChatTsx, /setArriving\(\(a\) => \(a && a\.key === key \? null : a\)\)/)
// - Stuck OpenCode picker reports explicit error instead of claiming exit.
assert.match(agentsChatTsx, /if \(e\.code === 'opencode_picker_open'\) return t\('convo\.err\.opencodePickerOpen'\)/)
assert.match(i18nTs, /'convo\.err\.opencodePickerOpen':/)
// - NewAgentDialog keeps dialog open on failure, displays prominent Chinese error alert,
//   and preserves idempotency key on network/timeout/unknown/in_progress while resetting on clean retries.
assert.match(newAgentTsx, /busy=\{busy\} className="new-agent-dialog"/)
assert.match(newAgentTsx, /className="err new-agent-err" role="alert"/)
assert.match(newAgentTsx, /newAgent\.shellNotReady/)
assert.match(newAgentTsx, /newAgent\.herdrNoAnswer/)
assert.match(newAgentTsx, /err\.code === 'network'\s*\|\|\s*err\.code === 'aborted'\s*\|\|\s*err\.code === 'unknown'\s*\|\|\s*err\.code === 'in_progress'/)
assert.match(newAgentTsx, /if \(!keepKey\) \{\s*keyFor\.sig = ''/)
assert.match(i18nTs, /'newAgent\.shellNotReady':/)
assert.match(i18nTs, /'newAgent\.herdrNoAnswer':/)
assert.match(i18nTs, /'newAgent\.sshBusy':/)

console.log('new agent policy tests: ok')
