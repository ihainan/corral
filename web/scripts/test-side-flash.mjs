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

const order = await loadTs('../src/terminal/agentOrder.ts')
const { IDLE_CHILDREN_KEEP, isFoldableIdleChild, splitIdleChildren, splitIdleChildEntries, mergeAndSortChildren, rowTasks, splitRowTasks } = order
const sideState = await loadTs('../src/terminal/sideState.ts')
const {
  applyActivePaneLiveStatus,
  conversationRunningItems,
  createHerdrGenTracker,
  herdrSummaryFingerprint,
  OPTIMISTIC_RENAME_TTL_MS,
  reconcileAgentStatus,
  resolveAgentBgTasks,
  resolveHerdrKeptOverlay,
  resolveKeptLogTitle,
  resolveWorkingSince,
  sameSessionBind,
  shouldKeepReadForSidebar,
  subagentRequestUrl,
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

// 5. Monotonic herdr summary generation cache validity (zero timestamp comparison):
// - Unchanged generation -> leaving session preserves exact row fields (zero flicker).
// - Background command/subagent ends independently (even with unchanged `since`)
//   -> generation increments -> entire cache invalidated atomically.
// - A -> B -> A revert -> generation advances 1 -> 2 -> 3 (irreversible invalidation!).
// - Request in flight when summary generation changes -> old response is NOT written
//   to sidebar cache under the new generation (only triggers follow-up read).
// - T1: bg_cmd_list (since/title/desc/out) and bg_agent_list (task/agent/cmd/what/since)
//   field changes also change fingerprint and advance generation.
{
  const tracker = createHerdrGenTracker()
  const baseHerdr = {
    paneId: 'p1',
    session: 's1',
    rawStatus: 'idle',
    lost: false,
    since: 1_700_000_000_000,
    round: 1,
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
    bgCmdList: [{ task: 'bg-1', title: 'npm run build', desc: 'long build', since: 1_699_999_950_000, out: '/tmp/a.log' }],
    bgAgentList: [],
  }
  const fpA = herdrSummaryFingerprint(baseHerdr)
  const gen1 = tracker.observe('k1', fpA)
  assert.equal(gen1, 1)
  // Repeated renders/reads of the same summary never advance generation.
  for (let i = 0; i < 5; i++) {
    assert.equal(tracker.current('k1'), 1)
    assert.equal(tracker.observe('k1', fpA), 1, 'identical summary keeps same generation')
  }

  // ackBg only alters client-local derived status ('done' -> 'idle' on stale bg);
  // herdrSummaryFingerprint operates on raw server fields, and herdrRowGen is
  // strictly read-only (never calls observe during render/reads), so ackBg
  // never invalidates a valid cache snapshot.
  const staleBgRaw = {
    ...baseHerdr,
    rawStatus: 'done',
    rawBg: 'running',
    bgN: 1,
    bgSince: 1_699_990_000_000,
    bgCmds: 0,
    bgCmdTasks: [],
    bgCmdList: [],
  }
  const staleBgFp = herdrSummaryFingerprint(staleBgRaw)
  const staleGen = tracker.observe('k-ack', staleBgFp)
  assert.equal(staleGen, 1)
  const staleBgKept = {
    herdrGen: staleGen,
    available: true,
    bind: { pane: 'p1', pid: 10, start: 1, session: 's1', agent: 'claude' },
    agentStatus: 'idle',
    title: 'Long Bg Session',
    endedCmds: [{ id: 'end-bg', what: 'done cmd', status: 'done' }],
  }
  // Even after ackBg locally flips derived status, reading generation returns 1
  // and receiving the same raw herdr summary keeps generation at 1 -> cache stays valid!
  assert.equal(tracker.current('k-ack'), 1)
  assert.equal(tracker.observe('k-ack', herdrSummaryFingerprint(staleBgRaw)), 1)
  const afterAckBg = resolveHerdrKeptOverlay({
    herdr: { paneId: 'p1', session: 's1', lost: false, gen: tracker.current('k-ack') },
    kept: staleBgKept,
  })
  assert.equal(afterAckBg.usable, true, 'cache must remain valid after ackBg when raw herdr summary is unchanged')
  assert.equal(afterAckBg.cachedTitle, 'Long Bg Session')
  assert.equal(afterAckBg.endedCmds?.length, 1)

  const agentsSrcReadOnly = readSrc('../src/terminal/agents.ts')
  assert.match(
    agentsSrcReadOnly,
    /export function herdrRowGen\([^)]*\): number \{\s*return herdrGens\.current\(r\.key\)\s*\}/,
    'herdrRowGen must be a pure read-only lookup (never calling herdrGens.observe during render)',
  )

  const kept = {
    herdrGen: gen1,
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
    herdr: { paneId: 'p1', session: 's1', lost: false, gen: tracker.observe('k1', fpA) },
    kept,
  })
  assert.equal(unchanged.usable, true, 'unchanged herdr generation must keep cache valid across session switches')
  assert.equal(unchanged.convoLive, true)
  assert.equal(unchanged.convoRunning?.length, 1)
  assert.equal(unchanged.endedCmds?.length, 1)
  assert.equal(unchanged.interrupted, true)
  assert.equal(unchanged.convoWorkingSince, 1_699_999_900_000)
  assert.equal(unchanged.cachedTitle, 'Cached Session Title')

  // 5b. Background command ends independently (`since` & `bgSince` UNCHANGED)
  // -> generation advances 1 -> 2 -> cache invalidated atomically, no ghost task.
  const fpBgEnded = herdrSummaryFingerprint({
    ...baseHerdr,
    bgCmds: 0,
    bgCmdTasks: [],
    bgCmdList: [],
  })
  assert.notEqual(fpBgEnded, fpA)
  const gen2 = tracker.observe('k1', fpBgEnded)
  assert.equal(gen2, 2)
  const afterBgEnded = resolveHerdrKeptOverlay({
    herdr: { paneId: 'p1', session: 's1', lost: false, gen: gen2 },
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

  // 5c. Review P2 #2 (A -> B -> A irreversibility): even if the summary reverts
  // to exact fingerprint fpA, the monotonic generation advances 2 -> 3 and the
  // old gen=1 cache NEVER resurrects!
  const gen3 = tracker.observe('k1', fpA)
  assert.equal(gen3, 3, 'A -> B -> A revert must advance generation monotonically (1 -> 2 -> 3)')
  const afterRevert = resolveHerdrKeptOverlay({
    herdr: { paneId: 'p1', session: 's1', lost: false, gen: gen3 },
    kept,
  })
  assert.equal(afterRevert.usable, false, 'invalidated cache must NEVER resurrect after A -> B -> A revert')
  assert.equal(afterRevert.convoRunning, undefined)
  assert.equal(afterRevert.cachedTitle, undefined)

  // 5d. Review P2 #1 (in-flight request during generation change):
  // T0 request starts at gen=1 -> T1 herdr advances to gen=2 -> T2 old response
  // arrives -> shouldKeepReadForSidebar(1, 2) is FALSE, so old response is NOT
  // written into sidebar cache under gen=2 (only follow-up read is scheduled).
  assert.equal(shouldKeepReadForSidebar(1, 1), true)
  assert.equal(shouldKeepReadForSidebar(1, 2), false, 'response whose generation changed in flight must not be written to sidebar cache')
  assert.equal(shouldKeepReadForSidebar(undefined, 1), false, 'response started without herdr gen must not be stamped under new gen')
  assert.equal(shouldKeepReadForSidebar(undefined, undefined), true, 'tmux reads without herdr gen remain accepted')

  const convoData = readSrc('../src/terminal/conversation.ts')
  assert.match(convoData, /const snapBefore = currentHerdrSnapshot\(sessionId, pane\)/)
  assert.match(convoData, /const snapAfter = currentHerdrSnapshot\(sessionId, pane\)/)
  assert.match(convoData, /const keepForSidebar = shouldKeepReadForSidebar\(snapBefore\?\.gen, snapAfter\?\.gen\)/)
  assert.match(convoData, /if \(keepForSidebar\) remember\(key, gen, rev, byseq, a, snapBefore\)/)
  assert.doesNotMatch(convoData, /remember\([^)]*snapAfter/)
  assert.doesNotMatch(convoData, /serverAt|readGatewayAt|gatewayNowMs/)

  // 5e. Theory T1: changing bg_cmd_list (since/title/out) or bg_agent_list
  // (task/agent/cmd) on the same item ID must change fingerprint and advance gen.
  const fpCmdTitleChanged = herdrSummaryFingerprint({
    ...baseHerdr,
    bgCmdList: [{ task: 'bg-1', title: 'pnpm test', desc: 'long build', since: 1_699_999_950_000, out: '/tmp/a.log' }],
  })
  const fpCmdOutChanged = herdrSummaryFingerprint({
    ...baseHerdr,
    bgCmdList: [{ task: 'bg-1', title: 'npm run build', desc: 'long build', since: 1_699_999_950_000, out: '/tmp/b.log' }],
  })
  const fpCmdSinceChanged = herdrSummaryFingerprint({
    ...baseHerdr,
    bgCmdList: [{ task: 'bg-1', title: 'npm run build', desc: 'long build', since: 1_700_000_010_000, out: '/tmp/a.log' }],
  })
  assert.notEqual(fpCmdTitleChanged, fpA)
  assert.notEqual(fpCmdOutChanged, fpA)
  assert.notEqual(fpCmdSinceChanged, fpA)

  const fpAgent1 = herdrSummaryFingerprint({
    ...baseHerdr,
    bgAgentList: [{ id: 'sub-1', what: 'audit', since: 100, agent: 'codex', task: 't1', cmd: 'codex exec a' }],
  })
  const fpAgentChanged = herdrSummaryFingerprint({
    ...baseHerdr,
    bgAgentList: [{ id: 'sub-1', what: 'audit', since: 100, agent: 'claude', task: 't2', cmd: 'claude -p b' }],
  })
  assert.notEqual(fpAgentChanged, fpAgent1)
}

// 6. External pane rename, optimistic /rename retention (P2 #3), and unified
// palette / status-bar title source (P2 #4).
{
  const tracker = createHerdrGenTracker()
  const baseHerdr = {
    paneId: 'p1',
    session: 's1',
    rawStatus: 'idle',
    lost: false,
    since: 1_700_000_000_000,
    round: 1,
    paneTitle: 'Old Pane Title',
  }
  const fpOld = herdrSummaryFingerprint(baseHerdr)
  const fpRenamed = herdrSummaryFingerprint({ ...baseHerdr, paneTitle: 'Renamed Externally' })
  const g1 = tracker.observe('r1', fpOld)
  const kept = {
    herdrGen: g1,
    available: true,
    bind: { pane: 'p1', pid: 10, start: 1, session: 's1', agent: 'claude' },
    title: '修复支付超时',
  }

  // Before external rename: generation matches -> cached log title is exposed.
  const before = resolveHerdrKeptOverlay({
    herdr: { paneId: 'p1', session: 's1', lost: false, gen: g1 },
    kept,
  })
  assert.equal(before.cachedTitle, '修复支付超时')

  // Review P2 #4: Command palette / status-bar `rowTitle` uses the exact same
  // generation-validated title source (no separate `convoTitles` map) so
  // searching by log title finds the session while valid and drops it after rename.
  const agentsSrc = readSrc('../src/terminal/agents.ts')
  const paletteSrc = readSrc('../src/palette.tsx')
  const convoSrc = readSrc('../src/terminal/conversation.ts')
  assert.doesNotMatch(agentsSrc, /export const convoTitles\b/, 'separate convoTitles map must be removed')
  assert.match(agentsSrc, /export function titleRead\(r: AgentRow\)[\s\S]*?resolveHerdrKeptOverlay\([\s\S]*?gen: herdrRowGen\(r\)/)
  assert.match(convoSrc, /registerKeptConvoReader\(keptConvoState\)/)
  assert.match(paletteSrc, /useKeptConvoVersion\(\)/)
  // Behavioral matchQuery check with the resolved title (pane only says "corral", log title says "修复支付超时").
  const matchQuery = (q, ...fields) => {
    const tokens = q.trim().toLowerCase().split(/\s+/).filter(Boolean)
    const hay = fields.filter(Boolean).join(' ').toLowerCase()
    return tokens.every((tok) => hay.includes(tok))
  }
  const paletteTitleValid = before.cachedTitle || 'corral'
  assert.equal(matchQuery('支付超时', paletteTitleValid, 'devbox-01', '~', '/home/dev/corral', 'claude'), true)

  // After external rename: generation advances -> cached log title discarded.
  const g2 = tracker.observe('r1', fpRenamed)
  assert.equal(g2, 2)
  const after = resolveHerdrKeptOverlay({
    herdr: { paneId: 'p1', session: 's1', lost: false, gen: g2 },
    kept,
  })
  assert.equal(after.usable, false)
  assert.equal(after.cachedTitle, undefined)
  const paletteTitleAfterRename = after.cachedTitle || 'Renamed Externally'
  assert.equal(matchQuery('支付超时', paletteTitleAfterRename, 'devbox-01', '~', '/home/dev/corral', 'claude'), false)
  assert.equal(matchQuery('Renamed', paletteTitleAfterRename, 'devbox-01', '~', '/home/dev/corral', 'claude'), true)

  // Even if pane later renames back to 'Old Pane Title' (A -> B -> A), g3 = 3 !== g1 -> stays discarded.
  const g3 = tracker.observe('r1', fpOld)
  assert.equal(g3, 3)
  assert.equal(
    resolveHerdrKeptOverlay({ herdr: { paneId: 'p1', session: 's1', lost: false, gen: g3 }, kept }).cachedTitle,
    undefined,
  )

  // Review P2 #3 & #2(d): Optimistic `/rename` title is bound to `bind.session`,
  // survives an immediate stale log read for the same session until confirmed or
  // 60s elapse, and is immediately discarded if `/clear` starts a new session.
  assert.equal(OPTIMISTIC_RENAME_TTL_MS, 60_000)
  const t0 = 1_700_000_000_000
  const pending = { title: 'New Optimistic Title', until: t0 + OPTIMISTIC_RENAME_TTL_MS, session: 's1' }

  // Immediate refresh returns old log title 'Old Title' for SAME session 's1' -> optimistic title MUST hold!
  const staleLogAfterRename = resolveKeptLogTitle({
    rawTitle: 'Old Title',
    paneTitle: 'Old Pane Title',
    session: 's1',
    now: t0 + 1_500,
    pendingRename: pending,
    prev: { rawTitle: 'Old Title', paneTitle: 'Old Pane Title' },
  })
  assert.equal(staleLogAfterRename.title, 'New Optimistic Title', 'stale log response must not overwrite optimistic /rename title')
  assert.deepEqual(staleLogAfterRename.pendingRename, pending)

  // `/clear` starts a brand-new log session ('s2') in the same pane while pane
  // title has not changed yet -> pendingRename for 's1' MUST be dropped immediately!
  const clearedNewSession = resolveKeptLogTitle({
    rawTitle: undefined,
    paneTitle: 'Old Pane Title',
    session: 's2',
    now: t0 + 2_000,
    pendingRename: pending,
    prev: { rawTitle: 'Old Title', paneTitle: 'Old Pane Title' },
  })
  assert.equal(clearedNewSession.title, undefined, 'pending /rename from old session must not bleed into new /clear session')
  assert.equal(clearedNewSession.pendingRename, undefined)

  // Even if the new session already has its own title, old session's pendingRename is ignored.
  const clearedWithOwnTitle = resolveKeptLogTitle({
    rawTitle: 'Brand New Session Title',
    paneTitle: 'Old Pane Title',
    session: 's2',
    now: t0 + 2_000,
    pendingRename: pending,
    prev: { rawTitle: 'Old Title', paneTitle: 'Old Pane Title' },
  })
  assert.equal(clearedWithOwnTitle.title, 'Brand New Session Title')
  assert.equal(clearedWithOwnTitle.pendingRename, undefined)

  // Once the CLI flushes the new title to the log for the same session, pendingRename confirms & clears.
  const confirmedRename = resolveKeptLogTitle({
    rawTitle: 'New Optimistic Title',
    paneTitle: 'New Optimistic Title',
    session: 's1',
    now: t0 + 4_000,
    pendingRename: pending,
    prev: { rawTitle: 'Old Title', paneTitle: 'Old Pane Title' },
  })
  assert.equal(confirmedRename.title, 'New Optimistic Title')
  assert.equal(confirmedRename.pendingRename, undefined)

  // After 60s timeout without confirmation, falls back to log title and clears pendingRename.
  const expiredRename = resolveKeptLogTitle({
    rawTitle: 'Old Title',
    paneTitle: 'Old Pane Title',
    session: 's1',
    now: t0 + OPTIMISTIC_RENAME_TTL_MS + 1,
    pendingRename: pending,
    prev: { rawTitle: 'Old Title', paneTitle: 'Old Pane Title' },
  })
  assert.equal(expiredRename.title, 'Old Title')
  assert.equal(expiredRename.pendingRename, undefined)

  // External pane rename to an unrelated title overrides pendingRename too.
  const externalOverridesPending = resolveKeptLogTitle({
    rawTitle: 'Old Title',
    paneTitle: 'Externally Renamed Elsewhere',
    session: 's1',
    now: t0 + 2_000,
    pendingRename: pending,
    prev: { rawTitle: 'Old Title', paneTitle: 'Old Pane Title' },
  })
  assert.equal(externalOverridesPending.title, undefined)
  assert.equal(externalOverridesPending.pendingRename, undefined)
  assert.equal(externalOverridesPending.supersededTitle, 'Old Title')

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

// 8. Wave 2D (P1-3): Active pane live status direct feed into sidebar while
// preserving resolveHerdrKeptOverlay's strict herdrGen equality check, plus
// live model backfill and agy rename action availability.
{
  const keptOldGen = {
    herdrGen: 1,
    available: true,
    bind: { pane: 'w1:p1', pid: 100, start: 5000, session: 's1', agent: 'agy' },
    agentStatus: 'idle',
    model: 'gemini-4-neon-high',
    running: [{ id: 'bg-stale', kind: 'cmd', what: 'old build', cmd: 'npm run build' }],
  }
  const overlayInvalid = resolveHerdrKeptOverlay({
    herdr: { paneId: 'w1:p1', session: 's1', lost: false, gen: 2 },
    kept: keptOldGen,
  })
  assert.equal(overlayInvalid.usable, false, 'resolveHerdrKeptOverlay must stay strictly invalid when herdrGen advances')
  assert.equal(overlayInvalid.convoRunning, undefined, 'stale bg task must never resurrect when herdrGen advances')

  // Exact pane + pid + session match feeds live busy status & model to sidebar.
  const applied = applyActivePaneLiveStatus({
    herdr: { paneId: 'w1:p1', session: 's1', lost: false, reconnecting: false },
    overlay: overlayInvalid,
    keptBind: keptOldGen.bind,
    live: {
      paneId: 'w1:p1',
      session: 's1',
      pid: 100,
      start: 5000,
      agent: 'agy',
      agentStatus: 'busy',
      workingSince: 1_700_000_123_000,
      model: 'gemini-4-neon-high',
    },
  })
  assert.equal(applied.convoLive, true)
  assert.equal(applied.convoStatus, 'busy')
  assert.equal(applied.liveModel, 'gemini-4-neon-high')
  const recLive = reconcileAgentStatus({
    herdrStatus: 'idle',
    herdrRawStatus: 'idle',
    herdrSince: 1_700_000_000_000,
    convoLive: applied.convoLive,
    convoAgent: applied.convoAgent,
    convoStatus: applied.convoStatus,
    convoWaitingFor: applied.convoWaitingFor,
    convoWorkingSince: applied.convoWorkingSince,
  })
  assert.equal(recLive.sideStatus, 'working', 'active pane live busy status must upgrade sidebar row to working')

  // Session mismatch must NOT apply live status across different sessions.
  const wrongSess = applyActivePaneLiveStatus({
    herdr: { paneId: 'w1:p1', session: 's2', lost: false, reconnecting: false },
    overlay: overlayInvalid,
    keptBind: keptOldGen.bind,
    live: { paneId: 'w1:p1', session: 's1', pid: 100, start: 5000, agent: 'agy', agentStatus: 'busy', model: 'gemini-4-neon-high' },
  })
  assert.equal(wrongSess.convoLive, false)
  assert.equal(wrongSess.convoStatus, undefined)

  // PID mismatch when overlay is valid must NOT apply live status.
  const overlayValid = resolveHerdrKeptOverlay({
    herdr: { paneId: 'w1:p1', session: 's1', lost: false, gen: 1 },
    kept: keptOldGen,
  })
  const wrongPid = applyActivePaneLiveStatus({
    herdr: { paneId: 'w1:p1', session: 's1', lost: false, reconnecting: false },
    overlay: overlayValid,
    keptBind: keptOldGen.bind,
    live: { paneId: 'w1:p1', session: 's1', pid: 999, start: 5000, agent: 'agy', agentStatus: 'busy' },
  })
  assert.equal(wrongPid.convoStatus, 'idle', 'PID mismatch must not override valid overlay status')

  // P2-5: PID mismatch across herdr.gen advance (gen=1 -> gen=2, overlay.usable === false,
  // pid=100 vs pid=999) MUST STILL reject live status & model!
  const wrongPidCrossGen = applyActivePaneLiveStatus({
    herdr: { paneId: 'w1:p1', session: 's1', lost: false, reconnecting: false },
    overlay: overlayInvalid,
    keptBind: keptOldGen.bind, // pid=100
    live: { paneId: 'w1:p1', session: 's1', pid: 999, start: 5000, agent: 'agy', agentStatus: 'busy', model: 'wrong-model' },
  })
  assert.equal(wrongPidCrossGen.convoLive, false, 'P2-5: cross-gen PID mismatch must refuse convoLive')
  assert.equal(wrongPidCrossGen.convoStatus, undefined, 'P2-5: cross-gen PID mismatch must refuse convoStatus')
  assert.equal(wrongPidCrossGen.liveModel, undefined, 'P2-5: cross-gen PID mismatch must refuse liveModel')

  // P2-8: agent_hint ("agy") flows from RowCmds -> rowTasks -> resolveAgentBgTasks ->
  // conversationRunningItems -> Conversation.tsx AgentIcon without turning cmd into clickable subagent.
  const hintedCmds = {
    n: 1,
    list: [{ task: 'agy-777', title: 'agy -p "audit"', since: 1_700_000_000_000, agent_hint: 'agy' }],
  }
  const hintedTasks = rowTasks(undefined, hintedCmds)
  assert.equal(hintedTasks?.length, 1)
  assert.equal(hintedTasks[0].kind, 'cmd', 'agent_hint cmd must remain kind=cmd (non-clickable as subagent)')
  assert.equal(hintedTasks[0].agent, undefined, 'agent_hint cmd must not set clickable subagent program')
  assert.equal(hintedTasks[0].agentHint, 'agy', 'P2-8: rowTasks must propagate agent_hint to RowTask.agentHint')

  const resolvedHint = resolveAgentBgTasks({
    herdrTasks: hintedTasks,
    rawCmds: hintedCmds,
    convoRunning: [{ id: 'task-1', kind: 'cmd', what: 'agy -p "audit"', cmd: 'agy -p "audit"', ts: new Date(1_700_000_000_000).toISOString() }],
  })
  assert.equal(resolvedHint.tasks?.[0]?.id, 'task-1', 'P2-8: synthetic host cmd should upgrade to log task-1')
  assert.equal(resolvedHint.tasks?.[0]?.agentHint, 'agy', 'P2-8: resolveAgentBgTasks must retain agentHint after log merge')

  const runningWithHint = conversationRunningItems(
    [{ id: 'task-1', kind: 'cmd', what: 'agy -p "audit"', cmd: 'agy -p "audit"' }],
    resolvedHint.tasks,
  )
  assert.equal(runningWithHint[0]?.kind, 'cmd')
  assert.equal(runningWithHint[0]?.agent_hint, 'agy', 'P2-8: conversationRunningItems must propagate agent_hint to running cmd')

  const convoTsx = readSrc('../src/terminal/Conversation.tsx')
  assert.match(convoTsx, /<AgentIcon program=\{isCmd \? x\.agentHint : x\.agent\}/, 'P2-8: sidebar bg cmd row must pass x.agentHint to AgentIcon')
  assert.match(convoTsx, /<AgentIcon program=\{x\.agentHint\}/, 'P2-8: hover card bg cmd must pass x.agentHint to AgentIcon')

  const agentsChat = readSrc('../src/pages/AgentsChat.tsx')
  assert.match(agentsChat, /codex \|\| agy \? \(\['compact', 'rename', 'clear'\] as const\)/, 'AgentsChat must expose rename operation for agy')
}

// Native in-process subagents inherit parent runtime's AgentIcon at every UI
// surface while keeping RowTask.agent undefined (so CLI vs native routing,
// splitRowTasks, and subagentRequestUrl stay untouched).
{
  const nativeTask = { kind: 'agent', id: 'sub-native-1', name: 'Researcher', since: 1_700_000_000_000 }
  const cliTask = { kind: 'agent', id: 'sub-cli-1', name: 'codex audit', agent: 'codex', since: 1_700_000_000_000 }
  const nativeFromRow = rowTasks([
    { kind: 'agent', id: 'sub-native-1', what: 'Researcher' },
    { kind: 'agent', id: 'sub-cli-1', what: 'codex audit', agent: 'codex' },
  ])
  assert.equal(nativeFromRow?.[0]?.agent, undefined, 'native subagent must keep RowTask.agent undefined')
  assert.equal(nativeFromRow?.[1]?.agent, 'codex', 'CLI subagent must keep RowTask.agent')

  const split = splitRowTasks([nativeTask, cliTask])
  assert.deepEqual(split.bgTasks.map((x) => x.id), ['sub-native-1'], 'native subagent must stay in bgTasks')
  assert.deepEqual(split.cliAgents.map((x) => x.id), ['sub-cli-1'], 'CLI subagent must stay in cliAgents')

  const nativeUrl = subagentRequestUrl('s1', 'pane-1', 'sub-native-1', 1, 1, false)
  assert.doesNotMatch(nativeUrl, /[?&]cli=/, 'native subagent URL must not pass ?cli=')
  const cliUrl = subagentRequestUrl('s1', 'pane-1', 'sub-cli-1', 1, 1, false, 'codex')
  assert.match(cliUrl, /[?&]cli=codex/, 'CLI subagent URL must pass ?cli=codex')

  const convoTsx = readSrc('../src/terminal/Conversation.tsx')
  assert.match(convoTsx, /const subProg = x\.kind === 'cmd' \? x\.agentHint : \(x\.agent \|\| r\.program\)/, 'sidebar bgTasks row must resolve parent r.program for native subagents')
  assert.match(convoTsx, /tipRow\.program && agentMark\(tipRow\.program\)/, 'sidebar hover tooltip must render parent program AgentIcon for native subagents')
  assert.match(convoTsx, /const firstProg = first\.kind === 'agent' \? \(first\.agent \|\| agent\) : first\.agent_hint/, 'RunningStatusBar collapsed item must resolve parent agent')
  assert.match(convoTsx, /const rowProg = r\.kind === 'agent' \? \(r\.agent \|\| agent\) : r\.agent_hint/, 'RunningStatusBar expanded items must resolve parent agent')
  assert.match(convoTsx, /parentAgent=\{convoAgent\}/, 'Conversation.tsx must pass parentAgent={convoAgent} to BgTasksList and SubPanel')
  assert.match(convoTsx, /const effAgent = isCli \? sub\.cli : parentAgent/, 'SubPanel must inherit parentAgent when !isCli')

  const sessionCardTsx = readSrc('../src/terminal/sessionCard.tsx')
  assert.match(sessionCardTsx, /const prog = x\.agent \|\| parentAgent/, 'BgTasksList must inherit parentAgent for native subagents')
  assert.match(sessionCardTsx, /parentAgent=\{data\.agent\}/, 'SessionCard must pass parentAgent={data.agent} to BgTasksList')
}

console.log('sideFlash: all tests passed')
