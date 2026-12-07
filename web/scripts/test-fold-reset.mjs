import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

function loadTs(rel) {
  const src = readSrc(rel)
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

const sideState = await loadTs('../src/terminal/sideState.ts')
const order = await loadTs('../src/terminal/agentOrder.ts')
const tabPolicy = await loadTs('../src/terminal/agentTabPolicy.ts')

const {
  LEGACY_SIDE_IDLE_OPEN_KEY,
  clearLegacyIdleExpanded,
  createIdleExpandedStore,
  resolveIdleExpandedScope,
} = sideState
const { splitIdleChildEntries, mergeAndSortChildren } = order
const {
  activateTabInWorkspace,
  createEmptyWorkspace,
  focusGroupInWorkspace,
  getFocusedTab,
  openAgentInSplit,
  openAgentInWorkspace,
  pinTabInWorkspace,
  unpinTabInWorkspace,
} = tabPolicy

function makeStorage(initial = {}) {
  const map = new Map(Object.entries(initial))
  const ops = { get: [], set: [], remove: [] }
  return {
    map,
    ops,
    storage: {
      getItem: (k) => {
        ops.get.push(k)
        return map.has(k) ? map.get(k) : null
      },
      setItem: (k, v) => {
        ops.set.push([k, String(v)])
        map.set(k, String(v))
      },
      removeItem: (k) => {
        ops.remove.push(k)
        map.delete(k)
      },
    },
  }
}

let tabSeq = 0
const nextTabId = () => `t-${++tabSeq}`
let groupSeq = 0
const nextGroupId = () => `g-${++groupSeq}`

const endedTasks = [
  { kind: 'cmd', id: 'c1', name: 'Ended cmd 1', since: 100, endedAt: 150, live: false },
  { kind: 'cmd', id: 'c2', name: 'Ended cmd 2', since: 200, endedAt: 250, live: false },
]

// 1. Legacy localStorage value is cleared once on page load; unrelated keys stay intact;
//    toggling never writes to localStorage.
{
  const { map, ops, storage } = makeStorage({
    [LEGACY_SIDE_IDLE_OPEN_KEY]: JSON.stringify(['corral-dev', 'zgcai-analysis']),
    'corral.convo.parentFold': JSON.stringify(['other-parent']),
    'corral.convo.sideOpen': JSON.stringify(['idle']),
  })

  const store = createIdleExpandedStore({ storage })

  assert.equal(map.has(LEGACY_SIDE_IDLE_OPEN_KEY), false, 'legacy SIDE_IDLE_OPEN_KEY must be removed on load')
  assert.deepEqual(ops.remove, [LEGACY_SIDE_IDLE_OPEN_KEY])
  assert.deepEqual(store.snapshot(), [])
  assert.equal(map.get('corral.convo.parentFold'), JSON.stringify(['other-parent']))
  assert.equal(map.get('corral.convo.sideOpen'), JSON.stringify(['idle']))

  store.syncConversation('corral-dev')
  store.toggle('corral-dev')
  store.toggle('nested-sub-1')
  store.syncConversation('zgcai-analysis')
  assert.deepEqual(ops.set, [], 'idle-fold state must never write to localStorage')
  assert.equal(map.has(LEGACY_SIDE_IDLE_OPEN_KEY), false)
}

// 1b. clearLegacyIdleExpanded tolerates unavailable or throwing localStorage (private browsing).
{
  assert.doesNotThrow(() => clearLegacyIdleExpanded(LEGACY_SIDE_IDLE_OPEN_KEY, null))
  assert.doesNotThrow(() =>
    clearLegacyIdleExpanded(LEGACY_SIDE_IDLE_OPEN_KEY, {
      removeItem: () => {
        throw new Error('SecurityError')
      },
    }),
  )
}

// 2. Expand then refresh (fresh store / reload) -> starts collapsed.
{
  const { map, storage } = makeStorage()
  const beforeReload = createIdleExpandedStore({ storage })
  beforeReload.syncConversation('corral-dev')
  beforeReload.toggle('corral-dev')
  beforeReload.toggle('subagent-1')
  assert.deepEqual(beforeReload.snapshot(), ['corral-dev', 'subagent-1'])
  assert.equal(map.has(LEGACY_SIDE_IDLE_OPEN_KEY), false)

  const afterReload = createIdleExpandedStore({ storage })
  afterReload.syncConversation('corral-dev')
  assert.deepEqual(afterReload.snapshot(), [], 'expanded fold rows must be collapsed after page refresh')
  assert.deepEqual(afterReload.effectiveFor('corral-dev'), [])

  const entries = mergeAndSortChildren([], endedTasks)
  const split = splitIdleChildEntries(entries, afterReload.effectiveFor('corral-dev').includes('corral-dev'))
  assert.equal(split.visible.length, 0)
  assert.equal(split.foldedCount, 2)
}

// 3. Same conversation keeps expanded fold rows (both top-level and nested subagent rows).
{
  const store = createIdleExpandedStore({ clearLegacy: false })
  let notifications = 0
  const unsub = store.subscribe(() => {
    notifications++
  })

  store.syncConversation('corral-dev')
  store.toggle('corral-dev')
  store.toggle('subagent-1')
  assert.deepEqual(store.snapshot(), ['corral-dev', 'subagent-1'])
  assert.equal(notifications, 2)

  assert.equal(store.syncConversation('corral-dev'), false)
  assert.equal(store.syncConversation('corral-dev'), false)
  assert.deepEqual(store.snapshot(), ['corral-dev', 'subagent-1'])
  assert.deepEqual(store.effectiveFor('corral-dev'), ['corral-dev', 'subagent-1'])
  assert.equal(notifications, 2)

  store.toggle('corral-dev')
  assert.deepEqual(store.snapshot(), ['subagent-1'])
  assert.equal(store.effectiveFor('corral-dev').includes('corral-dev'), false)
  assert.equal(store.effectiveFor('corral-dev').includes('subagent-1'), true)

  unsub()
}

// 4. Switching conversations automatically collapses ALL expanded fold rows
//    (both top-level and nested subagents), with zero 1-frame flash via effectiveFor.
{
  const store = createIdleExpandedStore({ clearLegacy: false })
  let notifications = 0
  const unsub = store.subscribe(() => {
    notifications++
  })

  store.syncConversation('corral-dev')
  store.toggle('corral-dev')
  store.toggle('zgcai-analysis')
  store.toggle('nested-subagent-1')
  assert.deepEqual(store.snapshot(), ['corral-dev', 'zgcai-analysis', 'nested-subagent-1'])

  // Render-time effectiveFor('zgcai-analysis') already returns [] before layout commit.
  assert.deepEqual(store.effectiveFor('zgcai-analysis'), [])
  assert.deepEqual(store.effectiveFor('corral-dev'), ['corral-dev', 'zgcai-analysis', 'nested-subagent-1'])

  const prevNotifications = notifications
  assert.equal(store.syncConversation('zgcai-analysis'), true)
  assert.equal(notifications, prevNotifications + 1)
  assert.deepEqual(store.snapshot(), [])
  assert.deepEqual(store.effectiveFor('zgcai-analysis'), [])
  assert.equal(store.conversationKey(), 'zgcai-analysis')

  assert.equal(store.syncConversation('agent-platform'), false)
  assert.equal(notifications, prevNotifications + 1)
  assert.equal(store.conversationKey(), 'agent-platform')

  const entries = mergeAndSortChildren([], endedTasks)
  const topSplit = splitIdleChildEntries(entries, store.effectiveFor('agent-platform').includes('corral-dev'))
  const nestedSplit = splitIdleChildEntries(entries, store.effectiveFor('agent-platform').includes('nested-subagent-1'))
  assert.equal(topSplit.foldedCount, 2)
  assert.equal(nestedSplit.foldedCount, 2)

  unsub()
}

// 5. P2 #1a: Current row temporarily missing during polling then recovered -> MUST NOT collapse.
{
  const store = createIdleExpandedStore({ clearLegacy: false })
  const ws = openAgentInWorkspace(
    createEmptyWorkspace(),
    { key: '1|herdr|pane-A', s: 'sess-A', pane: 'pane-A' },
    'pinned',
    nextTabId,
  ).state
  const frontTab = getFocusedTab(ws)
  const pick = { s: 'sess-A', pane: 'pane-A', key: '1|herdr|pane-A' }

  // Desktop/tablet: initial render with A present in rows/entries.
  const scopeBefore = resolveIdleExpandedScope({ isPhone: false, isPhoneList: false, frontTab, pick, fallbackKey: '1|herdr|pane-A' })
  assert.equal(scopeBefore, 'session:sess-A\0pane-A')
  store.syncConversation(scopeBefore)
  store.toggle('1|herdr|pane-D')
  store.toggle('1|herdr|nested-sub-1')
  assert.deepEqual(store.effectiveFor(scopeBefore), ['1|herdr|pane-D', '1|herdr|nested-sub-1'])

  // Poll misses herdr meta for A -> A disappears from rows/entries (fallbackKey/focusedEntry become null).
  const scopeDuringDrop = resolveIdleExpandedScope({ isPhone: false, isPhoneList: false, frontTab, pick, fallbackKey: null })
  assert.equal(scopeDuringDrop, scopeBefore, 'scope must remain stable when entry/row temporarily disappears')
  assert.equal(store.syncConversation(scopeDuringDrop), false)
  assert.deepEqual(store.effectiveFor(scopeDuringDrop), ['1|herdr|pane-D', '1|herdr|nested-sub-1'])

  // Poll recovers A -> still same scope, still expanded.
  const scopeAfterRecover = resolveIdleExpandedScope({ isPhone: false, isPhoneList: false, frontTab, pick, fallbackKey: '1|herdr|pane-A' })
  assert.equal(scopeAfterRecover, scopeBefore)
  assert.equal(store.syncConversation(scopeAfterRecover), false)
  assert.deepEqual(store.effectiveFor(scopeAfterRecover), ['1|herdr|pane-D', '1|herdr|nested-sub-1'])

  // Phone chat with same dropout/recovery stays expanded too.
  const phoneStore = createIdleExpandedStore({ clearLegacy: false })
  const phoneScope1 = resolveIdleExpandedScope({ isPhone: true, isPhoneList: false, frontTab: null, pick, fallbackKey: '1|herdr|pane-A' })
  phoneStore.syncConversation(phoneScope1)
  phoneStore.toggle('1|herdr|pane-D')
  const phoneScopeDrop = resolveIdleExpandedScope({ isPhone: true, isPhoneList: false, frontTab: null, pick, fallbackKey: null })
  const phoneScopeRecover = resolveIdleExpandedScope({ isPhone: true, isPhoneList: false, frontTab: null, pick, fallbackKey: '1|herdr|pane-A' })
  assert.equal(phoneScopeDrop, phoneScope1)
  assert.equal(phoneScopeRecover, phoneScope1)
  assert.equal(phoneStore.syncConversation(phoneScopeDrop), false)
  assert.equal(phoneStore.syncConversation(phoneScopeRecover), false)
  assert.deepEqual(phoneStore.effectiveFor(phoneScopeRecover), ['1|herdr|pane-D'])
}

// 6. P2 #1b: Newly created conversation whose row is NOT yet in the list -> clicking expand
//    takes effect immediately, and stays expanded once the new row appears in rows.
{
  const store = createIdleExpandedStore({ clearLegacy: false })
  let ws = openAgentInWorkspace(
    createEmptyWorkspace(),
    { key: '1|herdr|pane-A', s: 'sess-A', pane: 'pane-A' },
    'pinned',
    nextTabId,
  ).state
  store.syncConversation(resolveIdleExpandedScope({ isPhone: false, isPhoneList: false, frontTab: getFocusedTab(ws) }))
  store.toggle('1|herdr|pane-D')

  // User starts new agent: tab is immediately focused, but polling has NOT added its row to rows yet.
  ws = openAgentInWorkspace(
    ws,
    { key: '1|herdr|pane-NEW', s: 'sess-A', pane: 'pane-NEW' },
    'pinned',
    nextTabId,
  ).state
  const newScope = resolveIdleExpandedScope({
    isPhone: false,
    isPhoneList: false,
    frontTab: getFocusedTab(ws),
    pick: { s: 'sess-A', pane: 'pane-NEW', key: '1|herdr|pane-NEW' },
    fallbackKey: null,
  })
  assert.equal(newScope, 'session:sess-A\0pane-NEW')

  // Switching to the newly created conversation collapses previous expansions.
  assert.equal(store.syncConversation(newScope), true)
  assert.deepEqual(store.effectiveFor(newScope), [])

  // Immediately click expand on another agent D while pane-NEW is still absent from rows:
  // AgentList reads the page's authoritative scope (newScope), NOT rows.find(current) -> works at once!
  store.toggle('1|herdr|pane-D')
  store.toggle('1|herdr|nested-sub-D')
  assert.deepEqual(store.effectiveFor(newScope), ['1|herdr|pane-D', '1|herdr|nested-sub-D'])

  // Polling later delivers pane-NEW in rows -> scope stays unchanged, no spurious reset!
  const afterArrivedScope = resolveIdleExpandedScope({
    isPhone: false,
    isPhoneList: false,
    frontTab: getFocusedTab(ws),
    pick: { s: 'sess-A', pane: 'pane-NEW', key: '1|herdr|pane-NEW' },
    fallbackKey: '1|herdr|pane-NEW',
  })
  assert.equal(afterArrivedScope, newScope)
  assert.equal(store.syncConversation(afterArrivedScope), false)
  assert.deepEqual(store.effectiveFor(afterArrivedScope), ['1|herdr|pane-D', '1|herdr|nested-sub-D'])
}

// 7. P2 #2: Switching between two ended/unresolved tabs B -> C -> MUST collapse all expanded rows.
{
  const store = createIdleExpandedStore({ clearLegacy: false })
  let ws = openAgentInWorkspace(
    createEmptyWorkspace(),
    { key: '1|herdr|ended-B', s: 'sess-B', pane: 'ended-B' },
    'pinned',
    nextTabId,
  ).state
  const tabBId = getFocusedTab(ws).id
  ws = openAgentInWorkspace(
    ws,
    { key: '1|herdr|ended-C', s: 'sess-C', pane: 'ended-C' },
    'pinned',
    nextTabId,
  ).state
  const tabCId = getFocusedTab(ws).id

  // Activate ended tab B (not in entries/rows -> focusedEntry/fallbackKey is null).
  ws = activateTabInWorkspace(ws, ws.focusedGroupId, tabBId).state
  const scopeB = resolveIdleExpandedScope({
    isPhone: false,
    isPhoneList: false,
    frontTab: getFocusedTab(ws),
    pick: { s: 'sess-B', pane: 'ended-B', key: '1|herdr|ended-B' },
    fallbackKey: null,
  })
  assert.equal(scopeB, 'session:sess-B\0ended-B')
  store.syncConversation(scopeB)

  // Expand live agent D's top-level and nested fold rows in persistent sidebar while on ended tab B.
  store.toggle('1|herdr|live-D')
  store.toggle('1|herdr|live-D-sub')
  assert.deepEqual(store.effectiveFor(scopeB), ['1|herdr|live-D', '1|herdr|live-D-sub'])

  // Switch to ended tab C (also not in entries/rows -> focusedEntry/fallbackKey is still null).
  ws = activateTabInWorkspace(ws, ws.focusedGroupId, tabCId).state
  const scopeC = resolveIdleExpandedScope({
    isPhone: false,
    isPhoneList: false,
    frontTab: getFocusedTab(ws),
    pick: { s: 'sess-C', pane: 'ended-C', key: '1|herdr|ended-C' },
    fallbackKey: null,
  })
  assert.equal(scopeC, 'session:sess-C\0ended-C')
  assert.notEqual(scopeC, scopeB)

  // Render-time projection and layout sync both collapse immediately.
  assert.deepEqual(store.effectiveFor(scopeC), [])
  assert.equal(store.syncConversation(scopeC), true)
  assert.deepEqual(store.snapshot(), [])

  // Fallbacks for ended tabs without s/pane: first by key, then by tab id;
  // only truly empty selection (no tab, no pick, no fallback) maps to null.
  assert.equal(resolveIdleExpandedScope({ isPhone: false, frontTab: { id: 'tab-1', key: '1|herdr|ended-B', s: '' } }), '1|herdr|ended-B')
  assert.equal(resolveIdleExpandedScope({ isPhone: false, frontTab: { id: 'tab-2', key: '1|herdr|ended-C', s: '' } }), '1|herdr|ended-C')
  assert.equal(resolveIdleExpandedScope({ isPhone: false, frontTab: { id: 'tab-1' } }), 'tab:tab-1')
  assert.equal(resolveIdleExpandedScope({ isPhone: false, frontTab: { id: 'tab-2' } }), 'tab:tab-2')
  assert.equal(resolveIdleExpandedScope({ isPhone: false, frontTab: null, pick: null, fallbackKey: null }), null)
}

// 8. Split panes with different conversations: switching focus between left and right collapses.
{
  const store = createIdleExpandedStore({ clearLegacy: false })
  let ws = openAgentInWorkspace(
    createEmptyWorkspace(),
    { key: '1|herdr|left-A', s: 'sess-1', pane: 'left-A' },
    'pinned',
    nextTabId,
  ).state
  const leftGroupId = ws.focusedGroupId
  const splitRes = openAgentInSplit(
    ws,
    { key: '1|herdr|right-B', s: 'sess-1', pane: 'right-B' },
    'row',
    nextTabId,
    nextGroupId,
  )
  ws = splitRes.state
  const rightGroupId = splitRes.groupId
  assert.notEqual(leftGroupId, rightGroupId)

  // Focus right pane (right-B), expand D + nested subagent.
  const scopeRight = resolveIdleExpandedScope({ isPhone: false, frontTab: getFocusedTab(ws) })
  assert.equal(scopeRight, 'session:sess-1\0right-B')
  store.syncConversation(scopeRight)
  store.toggle('1|herdr|pane-D')
  store.toggle('1|herdr|nested-sub')
  assert.deepEqual(store.effectiveFor(scopeRight), ['1|herdr|pane-D', '1|herdr|nested-sub'])

  // Click left pane (left-A) -> focus switches -> collapses.
  ws = focusGroupInWorkspace(ws, leftGroupId).state
  const scopeLeft = resolveIdleExpandedScope({ isPhone: false, frontTab: getFocusedTab(ws) })
  assert.equal(scopeLeft, 'session:sess-1\0left-A')
  assert.notEqual(scopeLeft, scopeRight)
  assert.deepEqual(store.effectiveFor(scopeLeft), [])
  assert.equal(store.syncConversation(scopeLeft), true)
  assert.deepEqual(store.snapshot(), [])

  // Expand while focused on left-A, then switch focus back to right-B -> collapses again.
  store.toggle('1|herdr|pane-D')
  ws = focusGroupInWorkspace(ws, rightGroupId).state
  const scopeRightAgain = resolveIdleExpandedScope({ isPhone: false, frontTab: getFocusedTab(ws) })
  assert.equal(store.syncConversation(scopeRightAgain), true)
  assert.deepEqual(store.snapshot(), [])
}

// 9. Same-conversation preview tab operations (pin, unpin, re-select same agent) -> MUST NOT collapse;
//    replacing preview tab with a DIFFERENT agent -> MUST collapse.
{
  const store = createIdleExpandedStore({ clearLegacy: false })
  let ws = openAgentInWorkspace(
    createEmptyWorkspace(),
    { key: '1|herdr|pane-A', s: 'sess-A', pane: 'pane-A' },
    'preview',
    nextTabId,
  ).state
  const previewTabId = getFocusedTab(ws).id
  assert.equal(getFocusedTab(ws).preview, true)

  const scopePreview = resolveIdleExpandedScope({ isPhone: false, frontTab: getFocusedTab(ws) })
  assert.equal(scopePreview, 'session:sess-A\0pane-A')
  store.syncConversation(scopePreview)
  store.toggle('1|herdr|pane-A')
  store.toggle('1|herdr|nested-A')

  // Pin preview tab for the same conversation A -> scope unchanged -> stays expanded.
  ws = pinTabInWorkspace(ws, previewTabId).state
  assert.equal(getFocusedTab(ws).preview, undefined)
  const scopePinned = resolveIdleExpandedScope({ isPhone: false, frontTab: getFocusedTab(ws) })
  assert.equal(scopePinned, scopePreview)
  assert.equal(store.syncConversation(scopePinned), false)
  assert.deepEqual(store.effectiveFor(scopePinned), ['1|herdr|pane-A', '1|herdr|nested-A'])

  // Unpin back to preview and re-open same conversation A -> still stays expanded.
  ws = unpinTabInWorkspace(ws, previewTabId).state
  ws = openAgentInWorkspace(
    ws,
    { key: '1|herdr|pane-A', s: 'sess-A', pane: 'pane-A' },
    'pinned',
    nextTabId,
  ).state
  const scopeReselected = resolveIdleExpandedScope({ isPhone: false, frontTab: getFocusedTab(ws) })
  assert.equal(scopeReselected, scopePreview)
  assert.equal(store.syncConversation(scopeReselected), false)
  assert.deepEqual(store.effectiveFor(scopeReselected), ['1|herdr|pane-A', '1|herdr|nested-A'])

  // Open a DIFFERENT conversation B in preview mode -> scope changes -> collapses.
  ws = unpinTabInWorkspace(ws, previewTabId).state
  ws = openAgentInWorkspace(
    ws,
    { key: '1|herdr|pane-B', s: 'sess-B', pane: 'pane-B' },
    'preview',
    nextTabId,
  ).state
  const scopeReplaced = resolveIdleExpandedScope({ isPhone: false, frontTab: getFocusedTab(ws) })
  assert.equal(scopeReplaced, 'session:sess-B\0pane-B')
  assert.notEqual(scopeReplaced, scopePreview)
  assert.equal(store.syncConversation(scopeReplaced), true)
  assert.deepEqual(store.snapshot(), [])
}

// 10. Phone list (null scope) <-> chat conversation scope transitions, and tablet picker
//     sharing the exact same page-provided scope.
{
  const store = createIdleExpandedStore({ clearLegacy: false })

  // Phone list screen -> scope is null even if workspace has a desktop frontTab.
  const desktopTab = { id: 't1', key: '1|herdr|desktop-A', s: 's1', pane: 'desktop-A' }
  const phoneListScope = resolveIdleExpandedScope({ isPhone: true, isPhoneList: true, frontTab: desktopTab, pick: { s: 's1', pane: 'desktop-A', key: '1|herdr|desktop-A' } })
  assert.equal(phoneListScope, null)
  store.syncConversation(phoneListScope)
  store.toggle('corral-dev')
  store.toggle('nested-sub-1')
  store.syncConversation(phoneListScope)
  assert.deepEqual(store.effectiveFor(phoneListScope), ['corral-dev', 'nested-sub-1'])

  // User taps a conversation on phone -> enters chat ('corral-dev') -> collapses.
  const phoneChatScope = resolveIdleExpandedScope({ isPhone: true, isPhoneList: false, frontTab: desktopTab, pick: { s: 's2', pane: 'p2', key: 'corral-dev' } })
  assert.equal(phoneChatScope, 'session:s2\0p2')
  assert.equal(store.syncConversation(phoneChatScope), true)
  assert.deepEqual(store.snapshot(), [])

  // Tablet: picker opens on 'corral-dev', expands a fold row, closes & reopens on same conversation -> stays expanded.
  store.toggle('corral-dev')
  assert.equal(store.syncConversation(phoneChatScope), false)
  assert.deepEqual(store.effectiveFor(phoneChatScope), ['corral-dev'])

  // Tablet: switch tab while picker is closed -> collapses.
  assert.equal(store.syncConversation('session:s3\0p3'), true)
  assert.deepEqual(store.effectiveFor('session:s3\0p3'), [])

  // Phone: back to list ('session:s3\0p3' -> null) collapses.
  store.toggle('model-hub')
  assert.equal(store.syncConversation(null), true)
  assert.deepEqual(store.effectiveFor(null), [])
}

// 10b. P2 (foldreset-b): URL-parsed pick { s, pane } gaining `key` on reselect keeps
//      the exact same scope identity and does NOT collapse expanded fold rows
//      (both phone chat reselect and desktop URL-pick -> frontTab handoff).
{
  const store = createIdleExpandedStore({ clearLegacy: false })

  // Phone enters chat via URL /agents?s=sess-A&pane=pane-A -> pick has no key yet.
  const urlPickScope = resolveIdleExpandedScope({
    isPhone: true,
    isPhoneList: false,
    frontTab: null,
    pick: { s: 'sess-A', pane: 'pane-A' },
    fallbackKey: '1|herdr|pane-A',
  })
  assert.equal(urlPickScope, 'session:sess-A\0pane-A')
  store.syncConversation(urlPickScope)
  store.toggle('1|herdr|other-D')
  store.toggle('1|herdr|nested-sub-1')
  assert.deepEqual(store.effectiveFor(urlPickScope), ['1|herdr|other-D', '1|herdr|nested-sub-1'])

  // User opens picker and re-clicks current A -> choose() populates `key` on pick.
  const reselectedPickScope = resolveIdleExpandedScope({
    isPhone: true,
    isPhoneList: false,
    frontTab: null,
    pick: { s: 'sess-A', pane: 'pane-A', key: '1|herdr|pane-A' },
    fallbackKey: '1|herdr|pane-A',
  })
  assert.equal(reselectedPickScope, urlPickScope, 'adding key to the same { s, pane } pick must keep one identity')
  assert.equal(store.syncConversation(reselectedPickScope), false)
  assert.deepEqual(store.effectiveFor(reselectedPickScope), ['1|herdr|other-D', '1|herdr|nested-sub-1'])

  // Same stability for tmux sessions without a pane ({ s } -> { s, key }).
  assert.equal(
    resolveIdleExpandedScope({ isPhone: true, isPhoneList: false, pick: { s: 'sess-tmux' } }),
    resolveIdleExpandedScope({ isPhone: true, isPhoneList: false, pick: { s: 'sess-tmux', key: 'tmux:1:main' } }),
  )

  // Desktop URL pick { s, pane } before frontTab creation -> frontTab with { s, pane, key } keeps same scope.
  const deskBeforeTab = resolveIdleExpandedScope({
    isPhone: false,
    isPhoneList: false,
    frontTab: null,
    pick: { s: 'sess-A', pane: 'pane-A' },
  })
  const deskWithTab = resolveIdleExpandedScope({
    isPhone: false,
    isPhoneList: false,
    frontTab: { id: 't1', key: '1|herdr|pane-A', s: 'sess-A', pane: 'pane-A' },
    pick: { s: 'sess-A', pane: 'pane-A', key: '1|herdr|pane-A' },
  })
  assert.equal(deskWithTab, deskBeforeTab)
}

// 11. Source wiring guards: single authoritative scope from AgentsChat via context,
//     lists/AgentSidePane never derive or rewrite conversation scope from rows,
//     legacy key cleaned on load, no localStorage writes, persistent AgentSidePane without key.
{
  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  const agentsChatSrc = readSrc('../src/pages/AgentsChat.tsx')

  assert.match(
    convoSrc,
    /const SIDE_IDLE_OPEN_KEY = 'corral\.convo\.idleOpen'/,
    'Conversation.tsx must retain legacy key name for one-time cleanup',
  )
  assert.match(
    convoSrc,
    /const idleExpandedStore = createIdleExpandedStore\(\{ legacyKey: SIDE_IDLE_OPEN_KEY \}\)/,
    'Conversation.tsx must initialize memory-only idleExpandedStore with legacy key cleanup on load',
  )
  assert.doesNotMatch(
    convoSrc,
    /(?:keptNames|keepNames|toggleKeptName|subscribeKeptNames)\(\s*SIDE_IDLE_OPEN_KEY\b/,
    'Conversation.tsx must never read, write, toggle, or subscribe SIDE_IDLE_OPEN_KEY in localStorage',
  )
  assert.match(
    convoSrc,
    /export function IdleExpandedScopeProvider\([\s\S]*?idleExpandedStore\.syncConversation\(scopeKey\)/,
    'IdleExpandedScopeProvider must be the sole sync point for idleExpandedStore',
  )
  // Verify syncConversation is ONLY called inside IdleExpandedScopeProvider (never from AgentList or AgentSidePane rows).
  const syncCalls = convoSrc.match(/idleExpandedStore\.syncConversation\(/g) ?? []
  assert.equal(syncCalls.length, 1, 'AgentList and AgentSidePane must never rewrite conversation scope from rows')
  assert.match(
    convoSrc,
    /const idleExpanded = useIdleExpanded\(\)/,
    'AgentList must read idleExpanded from the page-provided scope context without passing row-derived currentKey',
  )
  assert.match(
    convoSrc,
    /const toggleIdleExpanded = \(key: string\) => \{\s*idleExpandedStore\.toggle\(key\)\s*\}/,
    'AgentList must toggle idleExpanded in memory only',
  )
  assert.match(
    convoSrc,
    /const isNestedIdleOpen = nestedEntries\.length > 0 && idleExpanded\.includes\(r\.key\)/,
    'Nested subagent fold rows must share the exact same idleExpanded state',
  )
  assert.match(
    convoSrc,
    /const isIdleOpen = idleExpanded\.includes\(r\.key\)/,
    'Top-level parent fold rows must share the exact same idleExpanded state',
  )
  assert.match(
    convoSrc,
    /expandedIdleParents: q\.trim\(\) \? undefined : idleExpandedForScope\(idleScopeRef\.current\)/,
    'Alt+Up/Down navigation must read expandedIdleParents from the authoritative scope context',
  )
  assert.doesNotMatch(
    agentsChatSrc,
    /<AgentSidePane\b[^>]*\bkey=/,
    'AgentsChat must NOT pass a key prop to AgentSidePane (no remount/flicker on conversation switch)',
  )
  assert.match(
    agentsChatSrc,
    /const idleScopeKey = resolveIdleExpandedScope\(\{\s*isPhone: stack,\s*isPhoneList: stack && screen === 'list',\s*frontTab,\s*pick,\s*fallbackKey: cur\?\.key \?\? null,\s*\}\)/,
    'AgentsChat must compute idleScopeKey via resolveIdleExpandedScope from stable tab/pick identity',
  )
  assert.match(
    agentsChatSrc,
    /<IdleExpandedScopeProvider scopeKey=\{idleScopeKey\} active=\{active\}>/,
    'AgentsChat must wrap desktop sidebar, phone list, and tablet picker in IdleExpandedScopeProvider',
  )
}

console.log('test-fold-reset: all tests passed')
