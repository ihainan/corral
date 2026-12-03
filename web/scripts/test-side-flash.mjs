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
const sideState = await loadTs('../src/terminal/sideState.ts')
const {
  reconcileAgentStatus,
  resolveAgentBgTasks,
  resolveHerdrKeptOverlay,
  resolveWorkingSince,
  sameSessionBind,
} = sideState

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

// 2. Root cause #2 & Review P2 #1/#2: Sidebar clicks hold scrollTop only for
// the immediate target key change (never leaking when clicking the already
// current row or double-clicking to pin), while external switches, initial
// mount, and reopening after collapse reveal off-screen rows via block:nearest.
{
  const convo = readSrc('../src/terminal/Conversation.tsx')
  const agentsChat = readSrc('../src/pages/AgentsChat.tsx')
  assert.match(
    convo,
    /const tok = !onPicked && !r\.current \? holdSideScroll\(r\.key\) : 0/,
    'AgentList clicks in the sidebar must skip holdSideScroll when r.current is already true and scope it to r.key',
  )
  assert.match(
    convo,
    /if \(tok\) queueMicrotask\(\(\) => clearSideScrollHold\(tok\)\)/,
    'AgentList clicks must clear any unconsumed sideScrollHold token after the click microtask',
  )
  assert.match(
    convo,
    /if \(wasShown && consumeSideScrollHold\(currentKey\)\) return/,
    'AgentSidePane must consume scoped sideScrollHold only when already shown',
  )
  assert.match(
    convo,
    /if \(!sideShown\) \{\s*revealedRef\.current\.shown = false\s*return\s*\}/,
    'AgentSidePane must reset revealedRef.shown when folded so reopening reveals an off-screen current row',
  )
  assert.match(
    agentsChat,
    /if \(nextFront && \(prevFront\?\.key \?\? null\) !== nextFront\.key\) holdSideScroll\(nextFront\.key\)/,
    'closeTabs/handleAgentClosed must only call holdSideScroll when the focused key actually changes',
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

// 5. Review P2 #3: Unified cache-vs-herdr freshness gate rejects ALL cached
// live fields (status, convoRunning, endedCmds, interrupted) together when
// herdr has observed a newer transition (e.g. finished & idle with no bg tasks).
{
  const now = 1_700_000_100_000
  const freshMs = 120_000
  const staleKept = {
    at: now - 10_000, // well within 2-minute TTL
    serverAt: now - 10_000,
    available: true,
    bind: { pane: 'p1', pid: 10, start: 1, session: 's1', agent: 'claude' },
    agentStatus: 'busy',
    running: [{ id: 'bg-1', kind: 'cmd', what: 'long build', cmd: 'npm run build', ts: new Date(now - 30_000).toISOString() }],
    endedCmds: [{ id: 'end-1', what: 'old test', status: 'done', ended_at: new Date(now - 20_000).toISOString() }],
    workingSince: now - 40_000,
    interrupted: true,
  }
  // Herdr observed idle + no bg tasks AFTER the cached conversation snapshot.
  const staleOverlay = resolveHerdrKeptOverlay({
    herdr: { paneId: 'p1', session: 's1', since: now - 3_000, lost: false, paneTitle: 'Pane A' },
    kept: staleKept,
    now,
    freshMs,
  })
  assert.equal(staleOverlay.usable, false, 'stale cache must be rejected when herdr.since > kept.serverAt')
  assert.equal(staleOverlay.convoLive, false)
  assert.equal(staleOverlay.convoRunning, undefined, 'stale convoRunning must not resurrect finished background tasks')
  assert.equal(staleOverlay.endedCmds, undefined, 'stale endedCmds must be rejected under the same freshness gate')
  assert.equal(staleOverlay.interrupted, false)
  assert.equal(staleOverlay.convoWorkingSince, undefined)

  const rec = reconcileAgentStatus({
    herdrStatus: 'idle',
    herdrRawStatus: 'idle',
    herdrSince: now - 3_000,
    convoLive: staleOverlay.convoLive,
    convoAgent: staleOverlay.convoAgent,
    convoStatus: staleOverlay.convoStatus,
    convoWorkingSince: staleOverlay.convoWorkingSince,
  })
  assert.equal(rec.sideStatus, 'idle')
  const bg = resolveAgentBgTasks({
    herdrTasks: undefined,
    convoRunning: staleOverlay.convoRunning,
    endedCmds: staleOverlay.endedCmds,
    lost: false,
  })
  assert.equal(bg.tasks, undefined, 'finished background tasks must not reappear from stale cache')

  // When cache IS newer than herdr (kept.serverAt >= herdr.since) and within TTL,
  // all cached fields are accepted together.
  const freshOverlay = resolveHerdrKeptOverlay({
    herdr: { paneId: 'p1', session: 's1', since: now - 20_000, lost: false, paneTitle: 'Pane A' },
    kept: staleKept,
    now,
    freshMs,
  })
  assert.equal(freshOverlay.usable, true)
  assert.equal(freshOverlay.convoLive, true)
  assert.equal(freshOverlay.convoRunning?.length, 1)
  assert.equal(freshOverlay.endedCmds?.length, 1)
  assert.equal(freshOverlay.interrupted, true)
  assert.equal(freshOverlay.convoWorkingSince, now - 40_000)

  // Item 6: Gateway clock unification (`serverAt` from X-Corral-Now). Even when
  // the browser clock (`kept.at`) lags 30s behind the gateway (`herdr.since`),
  // comparing `herdr.since` against `kept.serverAt` keeps a genuinely newer
  // conversation snapshot usable.
  const skewedOverlay = resolveHerdrKeptOverlay({
    herdr: { paneId: 'p1', session: 's1', since: now + 20_000, lost: false, paneTitle: 'Pane A' },
    kept: { ...staleKept, at: now - 5_000, serverAt: now + 25_000 },
    now,
    freshMs,
  })
  assert.equal(skewedOverlay.usable, true, 'gateway-clock serverAt must eliminate browser-vs-gateway clock skew')
  assert.equal(skewedOverlay.convoLive, true)
}

// 6. Review P2 #4: External pane rename invalidates cached title without
// falling back to `kept.title` or writing the old title back with the new pane title.
{
  const now = 1_700_000_100_000
  const kept = {
    at: now - 5_000,
    serverAt: now - 5_000,
    available: true,
    bind: { pane: 'p1', pid: 10, start: 1, session: 's1', agent: 'claude' },
    title: 'Old Cached Title',
  }
  const savedTitle = { title: 'Old Cached Title', pane: 'Old Pane Title', session: 's1' }

  // Before external rename: pane matches -> cached title is used.
  const before = resolveHerdrKeptOverlay({
    herdr: { paneId: 'p1', session: 's1', since: now - 20_000, lost: false, paneTitle: 'Old Pane Title' },
    kept,
    savedTitle,
    now,
    freshMs: 120_000,
  })
  assert.equal(before.cachedTitle, 'Old Cached Title')

  // After external rename: pane title changed -> cached title is discarded,
  // never resurrected from kept.title.
  const after = resolveHerdrKeptOverlay({
    herdr: { paneId: 'p1', session: 's1', since: now - 20_000, lost: false, paneTitle: 'Renamed Externally' },
    kept,
    savedTitle,
    now,
    freshMs: 120_000,
  })
  assert.equal(after.cachedTitle, undefined, 'pane rename must discard cached title and not fall back to kept.title')

  // Even after savedTitle is evicted/deleted, resolveHerdrKeptOverlay must not
  // resurrect kept.title for a herdr row without a matching savedTitle pane.
  const afterDeleted = resolveHerdrKeptOverlay({
    herdr: { paneId: 'p1', session: 's1', since: now - 20_000, lost: false, paneTitle: 'Renamed Externally' },
    kept,
    savedTitle: undefined,
    now,
    freshMs: 120_000,
  })
  assert.equal(afterDeleted.cachedTitle, undefined)

  // Verify AgentsChat never writes kept.title back with r.a.title inside buildAgentListRows.
  const agentsChat = readSrc('../src/pages/AgentsChat.tsx')
  assert.doesNotMatch(
    agentsChat,
    /titles\.set\(e\.key,\s*\{\s*title:\s*kept\.title/,
    'buildAgentListRows must never write kept.title back with a new pane title',
  )
}

// 7. Review P2 #5: Long conversations (> 40 entries after user turn, or user
// entry rotated out for the same bound session) preserve the true turn start
// `workingSince` and never fall back to `kept.at`.
{
  const turnStartIso = '2026-12-03T01:00:00.000Z'
  const turnStartMs = Date.parse(turnStartIso)
  const longLog = [
    { role: 'user', ts: turnStartIso },
    ...Array.from({ length: 65 }, (_, i) => ({
      role: 'assistant',
      ts: new Date(turnStartMs + (i + 1) * 1000).toISOString(),
    })),
  ]
  const bind = { pane: 'p1', pid: 42, start: 100, session: 's1', agent: 'claude' }
  assert.equal(
    resolveWorkingSince(longLog, undefined, bind),
    turnStartMs,
    'full-log workingSince must find user turn even with >40 subsequent assistant entries',
  )

  // If the user entry later rotates out of the retained log while the same
  // session continues, preserve the previously known workingSince.
  const trimmedLog = longLog.slice(1)
  assert.equal(
    resolveWorkingSince(trimmedLog, { bind, workingSince: turnStartMs }, { ...bind, session: 's1' }),
    turnStartMs,
    'must preserve previously known workingSince for the same bound session when user entry rotated out',
  )

  // If the pane switches to a different session/process, do not carry over old workingSince.
  assert.equal(
    resolveWorkingSince(trimmedLog, { bind, workingSince: turnStartMs }, { ...bind, session: 's2' }),
    undefined,
    'must not carry over workingSince across a different session',
  )
  assert.equal(sameSessionBind(bind, { ...bind, session: 's1' }), true)
  assert.equal(sameSessionBind(bind, { ...bind, pid: 99 }), false)

  // Verify AgentsChat never falls back to kept.at for workingSince / tmux since.
  const agentsChat = readSrc('../src/pages/AgentsChat.tsx')
  assert.doesNotMatch(
    agentsChat,
    /kept\?\.workingSince\s*\?\?\s*\(?kept\?\.at/,
    'herdr row must never fall back to kept.at when workingSince is unknown',
  )
  assert.doesNotMatch(
    agentsChat,
    /kept\.workingSince\s*\?\?\s*kept\.at/,
    'tmux row must never fall back to kept.at when workingSince is unknown',
  )
}

console.log('sideFlash: all tests passed')
