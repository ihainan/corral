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
assert.match(chat, /migrateWorkspaceKey\(nextWs, srcKey, e\.key\)/, 'arriving upgrade must deduplicate via migrateWorkspaceKey across item.key and intermediateKey')
assert.match(chat, /subscribeDraftKey\(baseKey, migrate\)/, 'AgentChat must migrate baseKey launch drafts into bound tmux draftKey')
assert.match(
  chat,
  /const effectiveFocusedKey =\s*!item\.openInSplit && \(focusedKey === e\.key \|\| focusedKey === intermediateKey\) \? item\.key : focusedKey/,
  'arriving auto-focus must treat an already-upgraded focused tab key as still focused on the arriving agent',
)

// Regression replay 1: standalone `!pane` tmux launch switched to another tab before summary arrives:
// `23|tmux|demo` -> intermediate `23|tmux|sock#99|demo` (pre-summary effect) -> `23|tmux|sock#99|$0|%1` (arriving effect)
// -> bound `draftKey` `'agents 23|tmux|sock#99|$0|%1 %1'` preserves the initial `'first'` draft end-to-end.
{
  const tabPolicyPath = fileURLToPath(new URL('../src/terminal/agentTabPolicy.ts', import.meta.url))
  const { outputText: tabPolicyJs } = ts.transpileModule(readFileSync(tabPolicyPath, 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  const { migrateWorkspaceKey, mapWorkspaceTabs } = await import(
    `data:text/javascript;base64,${Buffer.from(tabPolicyJs).toString('base64')}`
  )
  const newAgentPolicyPath = fileURLToPath(new URL('../src/terminal/newAgentPolicy.ts', import.meta.url))
  const { outputText: newAgentPolicyJs } = ts.transpileModule(readFileSync(newAgentPolicyPath, 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  const { shouldAutoFocusArriving } = await import(
    `data:text/javascript;base64,${Buffer.from(newAgentPolicyJs).toString('base64')}`
  )

  const drafts = new Map()
  const getDraft = (k) => drafts.get(k) ?? ''
  const keepDraft = (k, v) => {
    if (v) drafts.set(k, v)
    else drafts.delete(k)
  }
  const migrateAgentDraftKeys = (oldKey, newKey, pane) => {
    if (!oldKey || !newKey || oldKey === newKey) return
    const oldBase = 'agents ' + oldKey
    const newBase = 'agents ' + newKey
    const oldPane = pane ? oldBase + ' ' + pane : ''
    const newPane = pane ? newBase + ' ' + pane : ''
    if (oldPane && newPane) {
      const paneDraft = getDraft(oldPane)
      if (paneDraft && !getDraft(newPane)) {
        keepDraft(newPane, paneDraft)
        keepDraft(oldPane, '')
      }
    }
    const baseDraft = getDraft(oldBase)
    if (baseDraft && !getDraft(newBase) && (!newPane || !getDraft(newPane))) {
      keepDraft(newBase, baseDraft)
      keepDraft(oldBase, '')
    }
  }

  const itemKey = '23|tmux|demo'
  const intermediateKey = '23|tmux|sock#99|demo'
  const finalKey = '23|tmux|sock#99|$0|%1'
  // 1. User starts standalone tmux agent with initial draft, then switches to background tab `1||other`.
  keepDraft('agents ' + itemKey, 'first')
  let ws = {
    groups: [
      {
        id: 'g1',
        tabs: [
          { id: 't0', key: '1||other', s: 'S0', pane: 'p0' },
          { id: 't1', key: itemKey, s: 'S2' },
        ],
        front: 't0',
      },
    ],
    focusedGroupId: 'g1',
    direction: 'row',
    ratioRow: 50,
    ratioCol: 50,
  }
  // 2. Pre-summary tmux upgrade effect upgrades `t1` and draft to intermediateKey.
  migrateAgentDraftKeys(itemKey, intermediateKey, undefined)
  ws = migrateWorkspaceKey(ws, itemKey, intermediateKey).state
  assert.equal(getDraft('agents ' + itemKey), '')
  assert.equal(getDraft('agents ' + intermediateKey), 'first')
  assert.equal(ws.groups[0].tabs[1].key, intermediateKey)

  // 3. Arriving effect migrates from both itemKey and intermediateKey -> finalKey.
  for (const srcKey of [itemKey, intermediateKey]) {
    migrateAgentDraftKeys(srcKey, finalKey, '%1')
    const mig = migrateWorkspaceKey(ws, srcKey, finalKey)
    if (mig.changed) ws = mig.state
  }
  ws = mapWorkspaceTabs(ws, (tab) => (tab.key === finalKey ? { ...tab, s: 'S2', pane: '%1' } : tab)).state
  assert.equal(getDraft('agents ' + intermediateKey), '', 'intermediate draft key must be drained')
  assert.equal(getDraft('agents ' + finalKey), 'first', 'initial draft must reach final entry baseKey')
  assert.equal(ws.groups[0].tabs.length, 2)
  assert.equal(ws.groups[0].tabs[1].key, finalKey)
  assert.equal(ws.groups[0].tabs[1].pane, '%1')

  // 4. AgentChat mounts/binds to pane `%1` -> baseKey migrates to bound draftKey.
  const baseKey = 'agents ' + finalKey
  const draftKey = baseKey + ' %1'
  if (getDraft(baseKey) && !getDraft(draftKey)) {
    keepDraft(draftKey, getDraft(baseKey))
    keepDraft(baseKey, '')
  }
  assert.equal(getDraft(baseKey), '')
  assert.equal(getDraft(draftKey), 'first', 'first prompt must survive end-to-end into bound tmux draftKey')

  // Regression replay 2: in_session tmux launch whose focused tab already upgraded to e.key
  // (or standalone tmux whose focused tab already upgraded to intermediateKey) before arriving
  // runs must stay autoFocus=true (no spurious background toast).
  const inSessItemKey = '23|tmux||name:demo|%1'
  const inSessFinalKey = '23|tmux|/tmp/tmux-1000/default#99|$0|%1'
  const normalizeFocused = (focused, arrivingKey, finalK, interK) =>
    focused === finalK || focused === interK ? arrivingKey : focused
  assert.equal(
    shouldAutoFocusArriving({
      arrivingKey: inSessItemKey,
      openInSplit: false,
      focusedKey: normalizeFocused(inSessFinalKey, inSessItemKey, inSessFinalKey, inSessFinalKey),
      onPhoneList: false,
    }),
    true,
    'already-upgraded in_session focused tab must keep autoFocus=true and not trigger a background toast',
  )
  assert.equal(
    shouldAutoFocusArriving({
      arrivingKey: itemKey,
      openInSplit: false,
      focusedKey: normalizeFocused(intermediateKey, itemKey, finalKey, intermediateKey),
      onPhoneList: false,
    }),
    true,
    'already-upgraded standalone tmux focused tab (intermediateKey) must keep autoFocus=true',
  )
  // User genuinely navigated to another tab -> still returns false (toast shown as expected).
  assert.equal(
    shouldAutoFocusArriving({
      arrivingKey: inSessItemKey,
      openInSplit: false,
      focusedKey: normalizeFocused('1||other', inSessItemKey, inSessFinalKey, inSessFinalKey),
      onPhoneList: false,
    }),
    false,
  )
}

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
