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
  herdrSummaryFingerprint,
  reconcileAgentStatus,
  resolveAgentBgTasks,
  resolveHerdrKeptOverlay,
  resolveKeptLogTitle,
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

// 4. Under IDLE_CHILDREN_KEEP=0 (from main chipcount): normally ended tasks and
// idle/done children fold immediately; selecting an idle child keeps ONLY
// itself visible outside the fold without popping out other folded siblings,
// and decrements foldedCount by exactly 1. Also verify AgentSidePane wires
// useVisibleOpenTaskIds -> openTaskIds into AgentList and Picker.
{
  assert.equal(IDLE_CHILDREN_KEEP, 0)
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
  assert.equal(before.foldedCount, 4)
  assert.equal(before.foldedCmdCount, 2)
  assert.equal(before.foldedAgentCount, 2)
  assert.deepEqual(before.visible, [])

  // Selecting an idle child surfaces ONLY itself and decrements foldedCount by 1
  // without unfolding the other idle sibling or ended commands.
  const clickNew = splitIdleChildEntries(makeMixed('c-new'), false)
  assert.equal(isFoldableIdleChild(row({ key: 'c-new', status: 'idle', current: true })), false)
  assert.equal(clickNew.foldedCount, 3, 'selecting an idle child must decrement foldedCount by exactly 1')
  assert.equal(clickNew.foldedCmdCount, 2, 'ended commands must remain folded')
  assert.equal(clickNew.foldedAgentCount, 1, 'other idle siblings must remain folded')
  assert.deepEqual(
    clickNew.visible.map((e) => (e.kind === 'row' ? e.row.key : e.task.id)),
    ['c-new'],
  )

  const clickOld = splitIdleChildEntries(makeMixed('c-old'), false)
  assert.equal(clickOld.foldedCount, 3)
  assert.equal(clickOld.foldedCmdCount, 2)
  assert.equal(clickOld.foldedAgentCount, 1)
  assert.deepEqual(
    clickOld.visible.map((e) => (e.kind === 'row' ? e.row.key : e.task.id)),
    ['c-old'],
  )

  // Pure idle subagents (3 idle children -> all 3 fold; selecting one keeps only that one outside).
  const makePure = (curKey) => [
    row({ key: 'a', status: 'idle', since: 300, createdAt: 10, parentKey: 'p', current: curKey === 'a' }),
    row({ key: 'b', status: 'idle', since: 200, createdAt: 20, parentKey: 'p', current: curKey === 'b' }),
    row({ key: 'c', status: 'idle', since: 100, createdAt: 30, parentKey: 'p', current: curKey === 'c' }),
  ]
  const spNone = splitIdleChildren(makePure(null), false)
  assert.deepEqual(spNone.visible, [])
  assert.deepEqual(spNone.folded.map((r) => r.key), ['a', 'b', 'c'])
  for (const curKey of ['a', 'b', 'c']) {
    const sp = splitIdleChildren(makePure(curKey), false)
    assert.deepEqual(sp.visible.map((r) => r.key), [curKey])
    assert.deepEqual(sp.folded.map((r) => r.key), ['a', 'b', 'c'].filter((k) => k !== curKey))
  }

  // Persistent AgentSidePane must aggregate openTaskIds across visible ConversationViews.
  const convo = readSrc('../src/terminal/Conversation.tsx')
  assert.match(convo, /export function AgentSidePane\([\s\S]*?const openTaskIds = useVisibleOpenTaskIds\(\)/)
  assert.match(convo, /<AgentList rows=\{rows\} menus query=\{query\} onQuery=\{onQuery\}[\s\S]*?openTaskIds=\{openTaskIds\}/)
  assert.match(convo, /<Picker rows=\{rows\} searchFirst=\{picking === 'search'\}[\s\S]*?openTaskIds=\{openTaskIds\}/)
}

// 5. Generation / content-fingerprint cache validity (zero timestamp comparison):
// - Background command ends independently (bg_cmds/bg_cmd_list empty, `since` UNCHANGED)
//   -> fingerprint changes -> entire cache invalidated -> no ghost running task.
// - Summary unchanged -> leaving session preserves exact row fields (zero flicker).
// - Summary updates while `/conversation` request is in flight -> stamping live
//   response with latest fingerprint keeps fresh snapshot (no omission).
{
  const baseHerdr = {
    paneId: 'p1',
    session: 's1',
    status: 'idle',
    rawStatus: 'idle',
    lost: false,
    since: 1_700_000_000_000,
    round: 1,
    bg: '',
    rawBg: '',
    bgN: 0,
    bgSince: 1_700_000_000_000,
    failed: '',
    interrupted: false,
    waitKind: '',
    paneTitle: 'Pane A',
    label: '',
    threadTitle: '',
    bgCmds: 1,
    bgCmdTasks: ['bg-1'],
    bgCmdIds: ['bg-1'],
    bgAgentIds: [],
  }
  const fpWithBg = herdrSummaryFingerprint(baseHerdr)
  const kept = {
    herdrFp: fpWithBg,
    available: true,
    bind: { pane: 'p1', pid: 10, start: 1, session: 's1', agent: 'claude' },
    agentStatus: 'idle',
    title: 'Cached Session Title',
    running: [{ id: 'bg-1', kind: 'cmd', what: 'long build', cmd: 'npm run build', ts: '2026-12-03T01:00:00.000Z' }],
    endedCmds: [{ id: 'end-1', what: 'old test', status: 'done', ended_at: '2026-12-03T01:01:00.000Z' }],
    workingSince: 1_699_999_900_000,
    interrupted: true,
  }

  // 5a. Summary unchanged when leaving session -> cache stays valid (flicker fix).
  const unchanged = resolveHerdrKeptOverlay({
    herdr: { paneId: 'p1', session: 's1', lost: false, fingerprint: fpWithBg },
    kept,
  })
  assert.equal(unchanged.usable, true, 'unchanged herdr summary must keep cache valid across session switches')
  assert.equal(unchanged.convoLive, true)
  assert.equal(unchanged.convoRunning?.length, 1)
  assert.equal(unchanged.endedCmds?.length, 1)
  assert.equal(unchanged.interrupted, true)
  assert.equal(unchanged.convoWorkingSince, 1_699_999_900_000)
  assert.equal(unchanged.cachedTitle, 'Cached Session Title')

  // 5b. Background command ends independently while parent stays idle and
  // `since` & `bgSince` are UNCHANGED -> fingerprint changes -> cache invalidated
  // as a whole, no ghost running task!
  const fpBgEnded = herdrSummaryFingerprint({
    ...baseHerdr,
    bgCmds: 0,
    bgCmdTasks: [],
    bgCmdIds: [],
  })
  assert.notEqual(fpBgEnded, fpWithBg, 'emptying bg command list must change herdr fingerprint even with unchanged since')
  const afterBgEnded = resolveHerdrKeptOverlay({
    herdr: { paneId: 'p1', session: 's1', lost: false, fingerprint: fpBgEnded },
    kept,
  })
  assert.equal(afterBgEnded.usable, false, 'cache must invalidate atomically when bg commands finish with unchanged since')
  assert.equal(afterBgEnded.convoLive, false)
  assert.equal(afterBgEnded.convoRunning, undefined, 'finished bg command must never resurrect from cache')
  assert.equal(afterBgEnded.endedCmds, undefined)
  assert.equal(afterBgEnded.interrupted, false)
  assert.equal(afterBgEnded.convoWorkingSince, undefined)
  assert.equal(afterBgEnded.cachedTitle, undefined)
  const bg = resolveAgentBgTasks({
    herdrTasks: undefined,
    convoRunning: afterBgEnded.convoRunning,
    endedCmds: afterBgEnded.endedCmds,
    lost: false,
  })
  assert.equal(bg.tasks, undefined)

  // 5c. Background subagent finishes independently (`since` unchanged) -> invalidates cache too.
  const fpSubBefore = herdrSummaryFingerprint({ ...baseHerdr, bg: 'running', rawBg: 'running', bgN: 1, bgAgentIds: ['sub-1'] })
  const fpSubAfter = herdrSummaryFingerprint({ ...baseHerdr, bg: '', rawBg: 'none', bgN: 0, bgAgentIds: [] })
  assert.notEqual(fpSubAfter, fpSubBefore)
  assert.equal(
    resolveHerdrKeptOverlay({
      herdr: { paneId: 'p1', session: 's1', lost: false, fingerprint: fpSubAfter },
      kept: { ...kept, herdrFp: fpSubBefore },
    }).usable,
    false,
  )

  // 5d. Request in flight while herdr summary updates (T0 start fp1 -> T1 herdr
  // moves to fp2 -> T2 live conversation read completes after T1 and records
  // herdrFp = fp2) -> new snapshot is accepted with zero omission!
  const fpWorking = herdrSummaryFingerprint({
    ...baseHerdr,
    status: 'working',
    rawStatus: 'working',
    since: 1_700_000_050_000,
    bgCmds: 0,
    bgCmdTasks: [],
    bgCmdIds: [],
  })
  const keptFromInFlight = {
    herdrFp: fpWorking,
    available: true,
    bind: { pane: 'p1', pid: 10, start: 1, session: 's1', agent: 'claude' },
    agentStatus: 'busy',
    running: [{ id: 'bg-new', kind: 'cmd', what: 'fresh task', cmd: 'pytest', ts: '2026-12-03T01:02:00.000Z' }],
    workingSince: 1_700_000_050_000,
  }
  const inFlightOverlay = resolveHerdrKeptOverlay({
    herdr: { paneId: 'p1', session: 's1', lost: false, fingerprint: fpWorking },
    kept: keptFromInFlight,
  })
  assert.equal(inFlightOverlay.usable, true, 'live read completed after summary update must not be omitted')
  assert.equal(inFlightOverlay.convoRunning?.[0]?.id, 'bg-new')
  const rec = reconcileAgentStatus({
    herdrStatus: 'working',
    herdrRawStatus: 'working',
    herdrSince: 1_700_000_050_000,
    convoLive: inFlightOverlay.convoLive,
    convoAgent: inFlightOverlay.convoAgent,
    convoStatus: inFlightOverlay.convoStatus,
    convoWorkingSince: inFlightOverlay.convoWorkingSince,
  })
  assert.equal(rec.sideStatus, 'working')

  // Verify conversation.ts uses fingerprint snapshots (no X-Corral-Now / serverAt)
  // and schedules a follow-up read if herdr changed mid-request.
  const convoData = readSrc('../src/terminal/conversation.ts')
  assert.match(convoData, /const snapBefore = currentHerdrSnapshot\(sessionId, pane\)/)
  assert.match(convoData, /const snapAfter = currentHerdrSnapshot\(sessionId, pane\)/)
  assert.match(convoData, /if \(snapBefore && snapAfter && snapBefore\.fingerprint !== snapAfter\.fingerprint\) \{\s*(?:\/\/[^\n]*\n\s*)*again = true/)
  assert.doesNotMatch(convoData, /serverAt|readGatewayAt|gatewayNowMs/)
}

// 6. External pane rename: fingerprint changes immediately -> cached title is
// discarded (no write-back effect anywhere in AgentsChat), and subsequent polls
// returning the unchanged old log title keep it superseded until the log writes
// a new title.
{
  const baseHerdr = {
    paneId: 'p1',
    session: 's1',
    status: 'idle',
    rawStatus: 'idle',
    lost: false,
    since: 1_700_000_000_000,
    round: 1,
    paneTitle: 'Old Pane Title',
  }
  const fpOld = herdrSummaryFingerprint(baseHerdr)
  const fpRenamed = herdrSummaryFingerprint({ ...baseHerdr, paneTitle: 'Renamed Externally' })
  assert.notEqual(fpRenamed, fpOld)

  const kept = {
    herdrFp: fpOld,
    available: true,
    bind: { pane: 'p1', pid: 10, start: 1, session: 's1', agent: 'claude' },
    title: 'Old Cached Title',
  }

  // Before external rename: fingerprint matches -> cached title is used.
  const before = resolveHerdrKeptOverlay({
    herdr: { paneId: 'p1', session: 's1', lost: false, fingerprint: fpOld },
    kept,
  })
  assert.equal(before.cachedTitle, 'Old Cached Title')

  // After external rename: fingerprint differs -> cached title is discarded immediately.
  const after = resolveHerdrKeptOverlay({
    herdr: { paneId: 'p1', session: 's1', lost: false, fingerprint: fpRenamed },
    kept,
  })
  assert.equal(after.usable, false)
  assert.equal(after.cachedTitle, undefined, 'external pane rename must discard cached title immediately')

  // Subsequent poll while open returns unchanged old log title with new paneTitle:
  // resolveKeptLogTitle supersedes it so the old title never re-binds to the new pane title.
  const pollAfterRename = resolveKeptLogTitle({
    rawTitle: 'Old Cached Title',
    paneTitle: 'Renamed Externally',
    prev: { rawTitle: 'Old Cached Title', paneTitle: 'Old Pane Title' },
  })
  assert.equal(pollAfterRename.title, undefined)
  assert.equal(pollAfterRename.supersededTitle, 'Old Cached Title')

  // Repeated polls with same unchanged old log title stay superseded.
  const pollAgain = resolveKeptLogTitle({
    rawTitle: 'Old Cached Title',
    paneTitle: 'Renamed Externally',
    prev: { rawTitle: 'Old Cached Title', paneTitle: 'Renamed Externally', supersededTitle: 'Old Cached Title' },
  })
  assert.equal(pollAgain.title, undefined)

  // A genuinely new title written into the log (e.g. /rename) takes effect again.
  const pollNewTitle = resolveKeptLogTitle({
    rawTitle: 'Fresh Log Title',
    paneTitle: 'Fresh Log Title',
    prev: { rawTitle: 'Old Cached Title', paneTitle: 'Renamed Externally', supersededTitle: 'Old Cached Title' },
  })
  assert.equal(pollNewTitle.title, 'Fresh Log Title')
  assert.equal(pollNewTitle.supersededTitle, undefined)

  // Verify AgentsChat has NO titles.set write-back path anywhere.
  const agentsChat = readSrc('../src/pages/AgentsChat.tsx')
  assert.doesNotMatch(
    agentsChat,
    /titles\.set\(/,
    'AgentsChat must not have any titles.set write-back path that binds old title to new pane title',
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
