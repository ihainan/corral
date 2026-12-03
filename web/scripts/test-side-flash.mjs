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

const order = await loadTs('../src/terminal/agentOrder.ts')
const { IDLE_CHILDREN_KEEP, isFoldableIdleChild, splitIdleChildren, splitIdleChildEntries, mergeAndSortChildren } = order

const row = (partial) => ({
  where: '',
  status: 'idle',
  current: false,
  onPick: () => {},
  ...partial,
})

// 1. Root cause #1: Workbench desktop sidebar stays mounted persistently in
// .wb-side-slot (never unmounted/remounted per AgentChat or duplicated across
// <Activity> tabs), while ConversationView skips its internal portal when
// externalSide is true.
{
  const agentsChat = readSrc('../src/pages/AgentsChat.tsx')
  const convo = readSrc('../src/terminal/Conversation.tsx')
  assert.match(
    agentsChat,
    /<div className="wb-side-slot">\s*\{sessions !== null && \(\s*<AgentSidePane\b/,
    'AgentsChat must keep a single persistent AgentSidePane mounted in .wb-side-slot whenever sessions !== null',
  )
  assert.match(
    agentsChat,
    /externalSide=\{wbOn\}/,
    'AgentChat must pass externalSide={wbOn} so ConversationView never mounts duplicate portaled sidebars',
  )
  assert.match(
    convo,
    /const sideSlot = on && side && !externalSide \? page!\.querySelector\('\.wb-side-slot'\) : null/,
    'ConversationView must not portal into .wb-side-slot when externalSide is true',
  )
  assert.match(
    convo,
    /const sideNode = sideShown && !externalSide \? \(/,
    'ConversationView must skip rendering sideNode when externalSide is true',
  )
}

// 2. Root cause #2: Sidebar clicks hold scrollTop (never calling scrollIntoView
// under the pointer), while external navigation (tab bar / keyboard) still
// reveals off-screen rows in AgentSidePane.
{
  const convo = readSrc('../src/terminal/Conversation.tsx')
  assert.match(
    convo,
    /if \(!onPicked\) holdSideScroll\(\)/,
    'AgentList clicks in the sidebar must call holdSideScroll() before r.onPick',
  )
  assert.match(
    convo,
    /const hold = sideScrollHold\s*sideScrollHold = false\s*if \(hold\) return/,
    'AgentSidePane must respect sideScrollHold when currentKey changes',
  )
}

// 3. Root cause #3: Conversation cache hydrates synchronously on mount and
// sidebar rows derive status/tasks/ended commands uniformly from keptConvoState
// instead of branching on `current`.
{
  const convoData = readSrc('../src/terminal/conversation.ts')
  const agentsChat = readSrc('../src/pages/AgentsChat.tsx')
  assert.match(
    convoData,
    /useState<Convo>\(\(\) => \(initKept \? convoFromKept\(initKey, initKept\) : initial\(\)\)\)/,
    'useConversation must hydrate synchronously from kept cache to avoid 1-frame loading drop',
  )
  assert.match(
    convoData,
    /export function keptConvoState\(/,
    'conversation.ts must export keptConvoState for uniform sidebar row derivation',
  )
  assert.match(
    convoData,
    /export function useKeptConvoVersion\(/,
    'conversation.ts must export useKeptConvoVersion so persistent sidebar updates when cached convo facts change',
  )
  assert.match(
    agentsChat,
    /function buildAgentListRows\(/,
    'AgentsChat must compute sidebar rows via shared buildAgentListRows',
  )
  assert.doesNotMatch(
    agentsChat,
    /convoRunning:\s*current\s*\?/,
    'Sidebar rows must never gate convoRunning on `current` (causes child rows to vanish/reappear on switch)',
  )
  assert.doesNotMatch(
    agentsChat,
    /endedForRow\s*=\s*current\s*\?/,
    'Sidebar rows must never gate endedCmds on `current` (causes ended-command fold row to flash)',
  )
}

// 4. Root cause #4: Clicking a visible idle child under a parent with folded
// idle children or ended commands must never unfold hidden siblings or change
// the fold count.
{
  assert.equal(IDLE_CHILDREN_KEEP, 2)
  const makeMixed = (currentKey) => {
    const kids = [
      row({ key: 'c-new', title: 'New idle child', status: 'idle', since: 500, createdAt: 100, parentKey: 'p', current: currentKey === 'c-new' }),
      row({ key: 'c-old', title: 'Old idle child', status: 'idle', since: 200, createdAt: 50, parentKey: 'p', current: currentKey === 'c-old' }),
    ]
    const tasks = [
      { kind: 'cmd', id: 'ec-new', name: 'Newest ended cmd', since: 400, endedAt: 450, live: false },
      { kind: 'cmd', id: 'ec-old', name: 'Oldest ended cmd', since: 100, endedAt: 150, live: false },
    ]
    return mergeAndSortChildren(kids, tasks)
  }

  const before = splitIdleChildEntries(makeMixed(null), false)
  const clickNew = splitIdleChildEntries(makeMixed('c-new'), false)
  assert.equal(before.foldedCount, 2)
  assert.equal(clickNew.foldedCount, 2, 'clicking a visible newest idle child must not change foldedCount')
  assert.equal(before.foldedCmdCount, clickNew.foldedCmdCount)
  assert.equal(before.foldedAgentCount, clickNew.foldedAgentCount)
  assert.deepEqual(
    clickNew.visible.map((e) => (e.kind === 'row' ? e.row.key : e.task.id)),
    before.visible.map((e) => (e.kind === 'row' ? e.row.key : e.task.id)),
    'clicking a visible newest idle child must keep the exact same visible child rows',
  )

  // Clicking an older folded child via URL/tab surfaces it without hiding newest siblings
  // and keeps remaining older tasks folded.
  const clickOld = splitIdleChildEntries(makeMixed('c-old'), false)
  assert.equal(isFoldableIdleChild(row({ key: 'c-old', status: 'idle', current: true })), false)
  assert.equal(clickOld.foldedCount, 1)
  assert.equal(clickOld.foldedCmdCount, 1)
  assert.equal(clickOld.foldedAgentCount, 0)
  assert.ok(clickOld.visible.some((e) => e.kind === 'row' && e.row.key === 'c-old'))

  // Pure idle subagents (3 idle children -> 2 visible + 1 folded)
  const makePure = (curKey) => [
    row({ key: 'a', status: 'idle', since: 300, createdAt: 10, parentKey: 'p', current: curKey === 'a' }),
    row({ key: 'b', status: 'idle', since: 200, createdAt: 20, parentKey: 'p', current: curKey === 'b' }),
    row({ key: 'c', status: 'idle', since: 100, createdAt: 30, parentKey: 'p', current: curKey === 'c' }),
  ]
  for (const curKey of [null, 'a', 'b']) {
    const sp = splitIdleChildren(makePure(curKey), false)
    assert.deepEqual(sp.visible.map((r) => r.key), ['a', 'b'])
    assert.deepEqual(sp.folded.map((r) => r.key), ['c'])
  }
}

console.log('sideFlash: all tests passed')
