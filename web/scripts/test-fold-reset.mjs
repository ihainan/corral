import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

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

const {
  LEGACY_SIDE_IDLE_OPEN_KEY,
  clearLegacyIdleExpanded,
  createIdleExpandedStore,
} = sideState
const { splitIdleChildEntries, mergeAndSortChildren } = order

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

  // Old value cleared on load, store starts collapsed.
  assert.equal(map.has(LEGACY_SIDE_IDLE_OPEN_KEY), false, 'legacy SIDE_IDLE_OPEN_KEY must be removed on load')
  assert.deepEqual(ops.remove, [LEGACY_SIDE_IDLE_OPEN_KEY])
  assert.deepEqual(store.snapshot(), [])
  // Unrelated localStorage keys must be preserved.
  assert.equal(map.get('corral.convo.parentFold'), JSON.stringify(['other-parent']))
  assert.equal(map.get('corral.convo.sideOpen'), JSON.stringify(['idle']))

  // Toggling and conversation sync must NEVER write to localStorage.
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
  beforeReload.toggle('subagent-1') // nested fold row
  assert.deepEqual(beforeReload.snapshot(), ['corral-dev', 'subagent-1'])
  assert.equal(map.has(LEGACY_SIDE_IDLE_OPEN_KEY), false)

  // Simulate full page reload: a brand new in-memory store instance is created.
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

  // Repeated polling/re-renders/picker reopen in the same conversation must NOT collapse or notify.
  assert.equal(store.syncConversation('corral-dev'), false)
  assert.equal(store.syncConversation('corral-dev'), false)
  assert.deepEqual(store.snapshot(), ['corral-dev', 'subagent-1'])
  assert.deepEqual(store.effectiveFor('corral-dev'), ['corral-dev', 'subagent-1'])
  assert.equal(notifications, 2)

  // Manual collapse of one row leaves the other expanded.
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

  // Before layout effect commits syncConversation('zgcai-analysis'), render-time
  // effectiveFor('zgcai-analysis') ALREADY projects collapsed to prevent any 1-frame flash.
  assert.deepEqual(store.effectiveFor('zgcai-analysis'), [])
  assert.deepEqual(store.effectiveFor('corral-dev'), ['corral-dev', 'zgcai-analysis', 'nested-subagent-1'])

  // Layout effect commits the switch -> store clears & notifies once.
  const prevNotifications = notifications
  assert.equal(store.syncConversation('zgcai-analysis'), true)
  assert.equal(notifications, prevNotifications + 1)
  assert.deepEqual(store.snapshot(), [])
  assert.deepEqual(store.effectiveFor('zgcai-analysis'), [])
  assert.equal(store.conversationKey(), 'zgcai-analysis')

  // Switching again when already collapsed is a no-op (no unnecessary notification/re-render).
  assert.equal(store.syncConversation('agent-platform'), false)
  assert.equal(notifications, prevNotifications + 1)
  assert.equal(store.conversationKey(), 'agent-platform')

  // Verify splitIdleChildEntries folds both top-level and nested entries after switch.
  const entries = mergeAndSortChildren([], endedTasks)
  const topSplit = splitIdleChildEntries(entries, store.effectiveFor('agent-platform').includes('corral-dev'))
  const nestedSplit = splitIdleChildEntries(entries, store.effectiveFor('agent-platform').includes('nested-subagent-1'))
  assert.equal(topSplit.foldedCount, 2)
  assert.equal(nestedSplit.foldedCount, 2)

  unsub()
}

// 5. Phone list (null scope) <-> chat conversation scope transitions, and tablet picker
//    staying consistent across mount/unmount.
{
  const store = createIdleExpandedStore({ clearLegacy: false })

  // Phone list screen mounts with scope = null.
  store.syncConversation(null)
  store.toggle('corral-dev')
  store.toggle('nested-sub-1')
  // Staying on phone list (polling / toggling "waiting on me") keeps them expanded.
  store.syncConversation(null)
  assert.deepEqual(store.effectiveFor(null), ['corral-dev', 'nested-sub-1'])

  // User taps a conversation on phone -> enters chat ('corral-dev') -> collapses.
  assert.equal(store.syncConversation('corral-dev'), true)
  assert.deepEqual(store.snapshot(), [])

  // Tablet: user opens picker while on 'corral-dev', expands a fold row, closes & reopens picker
  // without switching conversation -> stays expanded.
  store.toggle('corral-dev')
  store.syncConversation('corral-dev')
  assert.deepEqual(store.effectiveFor('corral-dev'), ['corral-dev'])

  // Tablet: user switches conversation to 'model-hub' (e.g. tab bar while picker is closed) -> collapses.
  assert.equal(store.syncConversation('model-hub'), true)
  assert.deepEqual(store.effectiveFor('model-hub'), [])

  // Phone: tapping back to list ('model-hub' -> null) also collapses any expansion made in chat.
  store.toggle('model-hub')
  assert.equal(store.syncConversation(null), true)
  assert.deepEqual(store.effectiveFor(null), [])
}

// 6. Source wiring guards: memory-only store, legacy key cleanup, persistent AgentSidePane
//    without key remounting, and consistent desktop/phone/tablet syncing.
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
    /const idleExpanded = useIdleExpanded\(currentKey\)/,
    'AgentList must read idleExpanded from the memory-only store scoped to currentKey',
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
    /expandedIdleParents: q\.trim\(\) \? undefined : idleExpandedStore\.effectiveFor\(curKey\)/,
    'Alt+Up/Down navigation must read expandedIdleParents from the memory-only store',
  )
  assert.match(
    convoSrc,
    /export function AgentSidePane\([\s\S]*?idleExpandedStore\.syncConversation\(currentKey\)/,
    'Persistent AgentSidePane must sync conversation changes without remounting',
  )
  assert.doesNotMatch(
    agentsChatSrc,
    /<AgentSidePane\b[^>]*\bkey=/,
    'AgentsChat must NOT pass a key prop to AgentSidePane (no remount/flicker on conversation switch)',
  )
  assert.match(
    agentsChatSrc,
    /const idleScopeKey = stack && screen === 'list' \? null : focusedKey\s*useLayoutEffect\(\(\) => \{\s*if \(active\) syncIdleExpandedConversation\(idleScopeKey\)\s*\}, \[active, idleScopeKey\]\)/,
    'AgentsChat must sync idle-fold scope across desktop, phone list/chat, and tablet',
  )
}

console.log('test-fold-reset: all tests passed')
