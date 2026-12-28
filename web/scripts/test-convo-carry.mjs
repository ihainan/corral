// The pane in front named only after the first reading (the sessions poll
// brings a tmux session's focused pane): the conversation read is carried
// over, not reset, so the dock's question card is not redrawn from nothing.
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const srcPath = fileURLToPath(new URL('../src/terminal/convoCarry.ts', import.meta.url))
const { outputText } = ts.transpileModule(readFileSync(srcPath, 'utf8'), {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const { shouldCarryConvo, nextViewIdentity, adoptsTab, isTmuxPaneKeyUpgrade } = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)

// Unknown -> the pane the reading is bound to: the same agent, carried.
assert.equal(shouldCarryConvo(undefined, '%0', '%0'), true)
// Unknown -> another pane: another agent, read afresh.
assert.equal(shouldCarryConvo(undefined, '%3', '%0'), false)
// Nothing bound yet (no agent read): nothing to carry.
assert.equal(shouldCarryConvo(undefined, '%0', undefined), false)
// One known pane to another: never carried.
assert.equal(shouldCarryConvo('%0', '%1', '%1'), false)
// To no pane: never carried.
assert.equal(shouldCarryConvo('%0', undefined, '%0'), false)
assert.equal(shouldCarryConvo(undefined, undefined, '%0'), false)

// The agent view's identity (AgentChat's key in AgentsChat.tsx).
{
  // A tmux session listed by itself, then as the agent in its pane %0: the same view.
  const a = nextViewIdentity(undefined, 'S', undefined, '2|tmux|name:w')
  assert.equal(a.view, '2|tmux|name:w')
  const b = nextViewIdentity(a, 'S', '%0', '2|tmux|sock#1|$0|%0')
  assert.equal(b.view, a.view, 'paneless -> paned in the same session keeps the view')
  // And keeps it after, while the entry stays the same.
  const c = nextViewIdentity(b, 'S', '%0', '2|tmux|sock#1|$0|%0')
  assert.equal(c.view, a.view)
  assert.equal(nextViewIdentity(c, 'S', '%0', '2|tmux|sock#1|$0|%0'), c, 'unchanged: the same object')
  // Another pane of it: another agent, another view.
  assert.equal(nextViewIdentity(c, 'S', '%1', '2|tmux|sock#1|$0|%1').view, '2|tmux|sock#1|$0|%1')
  // Another session: another view, even paneless -> paned.
  assert.equal(nextViewIdentity(a, 'T', '%0', '3|tmux|x|%0').view, '3|tmux|x|%0')
  // Paned -> paneless is not carried either.
  assert.equal(nextViewIdentity(c, 'S', undefined, '2|tmux|name:w').view, '2|tmux|name:w')
  // Pre-meta tmux in_session paned key -> full server/session-id key on the exact same session & pane keeps the view.
  const pre = nextViewIdentity(undefined, 'S2', '%1', '23|tmux||name:demo|%1')
  assert.equal(pre.view, '23|tmux||name:demo|%1')
  const upgraded = nextViewIdentity(pre, 'S2', '%1', '23|tmux|/tmp/tmux-1000/default#99|$0|%1')
  assert.equal(upgraded.view, pre.view, 'pre-meta tmux paned -> meta-backed tmux key on same s & pane keeps the view')
  assert.equal(upgraded.key, '23|tmux|/tmp/tmux-1000/default#99|$0|%1')
  // Different tmux session ID on same pane does NOT keep the view.
  assert.equal(
    nextViewIdentity(upgraded, 'S2', '%1', '23|tmux|/tmp/tmux-1000/default#99|$1|%1').view,
    '23|tmux|/tmp/tmux-1000/default#99|$1|%1',
    'different tmux session_id gets a new view identity',
  )
  // Exited-agent key on same pane does NOT keep the view when replaced by live key.
  const exited = nextViewIdentity(undefined, 'S2', '%1', 'exited-row|23|tmux|/tmp/tmux-1000/default#99|$0|%1|inst-1')
  assert.equal(
    nextViewIdentity(exited, 'S2', '%1', '23|tmux|/tmp/tmux-1000/default#99|$0|%1').view,
    '23|tmux|/tmp/tmux-1000/default#99|$0|%1',
    'exited key never shares view identity with a live agent',
  )
}
// The tab in front: the session's, adopted by its agent in place.
{
  const tab = { s: 'S', key: '2|tmux|name:w' }
  const cur = { s: 'S', pane: '%0', key: '2|tmux|sock#1|$0|%0' }
  assert.equal(adoptsTab(tab, cur, false), true, 'the session tab becomes its agent tab')
  assert.equal(adoptsTab(tab, cur, true), false, 'the agent has a tab already: gone to, not adopted')
  assert.equal(adoptsTab({ ...tab, s: 'T' }, cur, false), false, 'another session')
  assert.equal(adoptsTab({ ...tab, pane: '%1' }, cur, false), false, 'a tab of a pane already')
  assert.equal(adoptsTab(tab, { ...cur, pane: undefined }, false), false, 'nothing to adopt')
  assert.equal(adoptsTab({ ...cur }, cur, false), false, 'the same key: nothing to do')
  assert.equal(adoptsTab(undefined, cur, false), false)

  // Pre-meta tmux in_session paned tab adopts its upgraded canonical tmux key in place on same s & pane.
  const preTab = { s: 'S2', pane: '%1', key: '23|tmux||name:demo|%1' }
  const nextCur = { s: 'S2', pane: '%1', key: '23|tmux|/tmp/tmux-1000/default#99|$0|%1' }
  assert.equal(isTmuxPaneKeyUpgrade(preTab.key, nextCur.key, '%1'), true)
  assert.equal(adoptsTab(preTab, nextCur, false), true, 'pre-meta tmux paned tab upgrades in place on same s & pane')
  assert.equal(adoptsTab(preTab, nextCur, true), false, 'does not adopt when upgraded key already has a tab')
  assert.equal(adoptsTab({ ...preTab, s: 'S3' }, nextCur, false), false, 'different session id is not adopted')
  assert.equal(adoptsTab({ ...preTab, pane: '%2' }, nextCur, false), false, 'different pane is not adopted')
  assert.equal(
    adoptsTab({ s: 'S2', pane: '%1', key: '23|tmux|/tmp/tmux-1000/default#99|$0|%1' }, { s: 'S2', pane: '%1', key: '23|tmux|/tmp/tmux-1000/default#99|$1|%1' }, false),
    false,
    'unrelated tmux session_id on same pane is not adopted',
  )
  assert.equal(
    adoptsTab({ s: 'S2', pane: '%1', key: 'exited-row|23|tmux|/tmp/tmux-1000/default#99|$0|%1|inst-1' }, nextCur, false),
    false,
    'exited agent tab is never falsely adopted by a live key',
  )
  assert.equal(adoptsTab({ s: 'S2', key: 'draft:1' }, nextCur, false), false, 'draft tab is never adopted')
  assert.equal(adoptsTab({ s: 'S2', key: '__draft__:1' }, nextCur, false), false, 'legacy draft tab is never adopted')
}
const chat = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
assert.match(chat, /<AgentChat\s+key=\{ident\.view \+ ' ' \+ gEntry\.s\.id\}/, 'AgentChat must be keyed by the view identity, not the raw entry key')

// The hook does it before it begins the new pane's reading: what was read is
// put under the new key first, so begin() finds it rather than resetting.
const convo = readFileSync(fileURLToPath(new URL('../src/terminal/conversation.ts', import.meta.url)), 'utf8')
const effect = convo.slice(convo.indexOf('const paneSeen = useRef'), convo.indexOf('const loadOlder = useCallback'))
assert.ok(effect.length > 0, 'pane effect not found in conversation.ts')
const carry = effect.indexOf('shouldCarryConvo(')
const set = effect.indexOf('kept.set(to, k)')
const poke = effect.indexOf('poke.current()')
assert.ok(carry > 0 && set > carry && poke > set, 'the pane effect must carry the reading to the new key before poke.current()')
assert.match(effect, /!kept\.has\(to\)/, 'a reading already kept for the new pane must not be overwritten')

assert.match(chat, /adoptsTab\(\{ s: f\.s, pane: f\.pane, key: f\.key \}/, 'the tab-sync effect must adopt the session tab before opening another')
assert.match(chat, /isEarlierTmuxKeyForSession\(tab\.key, s, tab\.pane\)/, 'pre-summary tmux upgrade effect must cover paned tmux tabs too')
assert.match(chat, /migrateWorkspaceKey\(workspaceRef\.current, item\.key, e\.key\)/, 'arriving upgrade must deduplicate via migrateWorkspaceKey')
assert.match(chat, /subscribeDraftKey\(baseKey, migrate\)/, 'AgentChat must migrate baseKey launch drafts into bound tmux draftKey')

// reconcileDrawnViewPool keeps the same <Activity> slot across pre-meta tmux paned key upgrade on same tab/sid/pane.
{
  const perfPath = fileURLToPath(new URL('../src/terminal/convoPerf.ts', import.meta.url))
  const { outputText: perfJs } = ts.transpileModule(readFileSync(perfPath, 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  const { reconcileDrawnViewPool } = await import(`data:text/javascript;base64,${Buffer.from(perfJs).toString('base64')}`)
  let seq = 0
  const mkId = () => `slot-${++seq}`
  const mkBox = () => ({})
  const r1 = reconcileDrawnViewPool({
    prev: new Map(),
    visible: [{ tabId: 't1', entryKey: '23|tmux||name:demo|%1', sid: 'S2', pane: '%1', isPreview: false, renderEl: (id) => id }],
    workspaceTabs: new Map([['t1', { key: '23|tmux||name:demo|%1', preview: false }]]),
    waitingEntryKeys: new Set(),
    protectedSlotIds: new Set(),
    now: 100,
    makeSlotId: mkId,
    makeBox: mkBox,
  })
  const slot1 = r1.visibleSlotByTabId.get('t1')
  const r2 = reconcileDrawnViewPool({
    prev: r1.next,
    visible: [{ tabId: 't1', entryKey: '23|tmux|/tmp/tmux-1000/default#99|$0|%1', sid: 'S2', pane: '%1', isPreview: false, renderEl: (id) => id }],
    workspaceTabs: new Map([['t1', { key: '23|tmux|/tmp/tmux-1000/default#99|$0|%1', preview: false }]]),
    waitingEntryKeys: new Set(),
    protectedSlotIds: new Set(),
    now: 200,
    makeSlotId: mkId,
    makeBox: mkBox,
  })
  assert.equal(r2.visibleSlotByTabId.get('t1'), slot1, 'pre-meta tmux paned upgrade must reuse the same <Activity> slot without remounting')
  assert.equal(r2.next.get(slot1)?.entryKey, '23|tmux|/tmp/tmux-1000/default#99|$0|%1')
}

console.log('test-convo-carry: ok')
