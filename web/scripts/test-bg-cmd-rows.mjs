import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

function loadTs(rel) {
  const srcPath = fileURLToPath(new URL(rel, import.meta.url))
  const src = readFileSync(srcPath, 'utf8')
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

const order = await loadTs('../src/terminal/agentOrder.ts')
const side = await loadTs('../src/terminal/sideState.ts')

const {
  IDLE_CHILDREN_KEEP,
  rowTasks,
  splitRowTasks,
  rowMatchesQuery,
  visibleChildTasks,
  splitIdleChildRows,
} = order
const { mergeRowTasks, findBgCmdLogOutput, resolveBgCmdPanel } = side

const matchQuery = (q, ...fields) => {
  const needle = q.trim().toLowerCase()
  if (!needle) return true
  return fields.some((f) => !!f && f.toLowerCase().includes(needle))
}

function makeRow(partial) {
  return {
    where: '',
    status: 'idle',
    current: false,
    onPick: () => {},
    ...partial,
  }
}

// 1. Plain background commands go to bgCmds (not bgTasks) with live=true and
// use description first, falling back to command text.
{
  const tasks = rowTasks([], {
    n: 2,
    list: [
      { task: 'b1', title: 'sleep 3600', desc: 'Wait for tomorrow deploy', since: 1700000000000, out: '/tmp/b1.output' },
      { task: 'b2', title: 'gh run watch 12345', since: 1700000050000 },
    ],
  })
  const { cliAgents, bgCmds, bgTasks } = splitRowTasks(tasks)
  assert.equal(cliAgents.length, 0)
  assert.equal(bgTasks.length, 0)
  assert.deepEqual(
    bgCmds.map((x) => [x.id, x.name, x.cmd, x.live]),
    [
      ['b1', 'Wait for tomorrow deploy', 'sleep 3600', true],
      ['b2', 'gh run watch 12345', 'gh run watch 12345', true],
    ],
  )
}

// 2. Search matches background command description and command text;
// visibleChildTasks hides them when parent is collapsed and filters on child match.
{
  const tasks = rowTasks(
    [{ id: '11111111-2222-4333-8444-555555555501', what: 'Run Neon audit', since: 1700000000000, agent: 'agy', task: 'b0', cmd: 'agy -p audit' }],
    {
      n: 2,
      list: [
        { task: 'b1', title: 'npm run dev', desc: 'Start dev server', since: 1700000010000 },
        { task: 'b2', title: 'pytest -q tests/auth', desc: 'Wait for CI on main', since: 1700000020000 },
      ],
    },
  )
  const parent = makeRow({ key: 'p1', title: 'App - Pages', tasks })
  assert.equal(rowMatchesQuery(parent, 'pytest', matchQuery), true)
  assert.equal(rowMatchesQuery(parent, 'Wait for CI', matchQuery), true)
  assert.equal(rowMatchesQuery(parent, 'nonexistent', matchQuery), false)

  // Uncollapsed without query: CLI subagents first, then background commands.
  assert.deepEqual(
    visibleChildTasks(parent, '', false, matchQuery).map((x) => x.id),
    ['11111111-2222-4333-8444-555555555501', 'b1', 'b2'],
  )
  // Collapsed parent hides all child tasks (reusing subagent parent collapse).
  assert.deepEqual(visibleChildTasks(parent, '', true, matchQuery), [])
  // Query matching only one background command narrows to that command.
  assert.deepEqual(
    visibleChildTasks(parent, 'pytest', false, matchQuery).map((x) => x.id),
    ['b2'],
  )
  // Query matching parent directly shows all child tasks.
  assert.deepEqual(
    visibleChildTasks(parent, 'App - Pages', false, matchQuery).map((x) => x.id),
    ['11111111-2222-4333-8444-555555555501', 'b1', 'b2'],
  )
}

// 3. Folding threshold reuses IDLE_CHILDREN_KEEP (2) across ended background
// commands and idle herdr subagents together; running commands are never folded.
{
  assert.equal(IDLE_CHILDREN_KEEP, 2)
  const tasks = [
    { kind: 'cmd', id: 'run1', name: 'Live watcher', cmd: 'watch', live: true },
    { kind: 'cmd', id: 'end1', name: 'Ended cmd 1', cmd: 'echo 1', live: false },
    { kind: 'cmd', id: 'end2', name: 'Ended cmd 2', cmd: 'echo 2', live: false },
    { kind: 'cmd', id: 'end3', name: 'Ended cmd 3', cmd: 'echo 3', live: false },
  ]
  const kids = [
    makeRow({ key: 'k-work', title: 'Working sub', status: 'working' }),
    makeRow({ key: 'k-idle', title: 'Idle sub', status: 'idle' }),
  ]
  // 3 ended cmds + 1 idle sub = 4 foldable; keep 2 (end1, end2) and fold 2 (end3, k-idle).
  const folded = splitIdleChildRows(kids, tasks, false)
  assert.equal(folded.foldableCount, 4)
  assert.equal(folded.foldedCount, 2)
  assert.deepEqual(folded.visibleTasks.map((x) => x.id), ['run1', 'end1', 'end2'])
  assert.deepEqual(folded.visibleKids.map((k) => k.key), ['k-work'])

  // Expanded reveals all without dropping any.
  const expanded = splitIdleChildRows(kids, tasks, true)
  assert.equal(expanded.foldedCount, 0)
  assert.equal(expanded.visibleTasks.length, 4)
  assert.equal(expanded.visibleKids.length, 2)

  // Running commands alone (> IDLE_CHILDREN_KEEP) are not folded as idle.
  const manyRunning = Array.from({ length: 5 }, (_, i) => ({ kind: 'cmd', id: `r${i}`, name: `Run ${i}`, live: true }))
  const runningRes = splitIdleChildRows([], manyRunning, false)
  assert.equal(runningRes.foldableCount, 0)
  assert.equal(runningRes.foldedCount, 0)
  assert.equal(runningRes.visibleTasks.length, 5)
}

// 4. resolveBgCmdPanel and findBgCmdLogOutput merge live convo.running,
// hostCmds, and BashOutput/TaskOutput entries from the conversation log.
{
  const openedFromSidebar = {
    id: 'b7',
    kind: 'cmd',
    what: 'Wait for CI on main',
    cmd: 'gh run watch --exit-status ...', // truncated 80-char host scan title
    out: '/tmp/claude-1000/tasks/b7.output',
    ts: '2026-12-02T10:00:00.000Z',
  }
  const liveRunning = [
    {
      id: 'b7',
      kind: 'cmd',
      what: 'Wait for CI on main',
      cmd: 'gh run watch 987654321 --exit-status --interval 15',
      ts: '2026-12-02T10:00:00.000Z',
      output: 'job build: in_progress\njob test: queued',
      output_cut: false,
    },
  ]
  const res = resolveBgCmdPanel({
    bgCmd: openedFromSidebar,
    running: liveRunning,
    hostCmds: { n: 1, list: [{ task: 'b7', title: 'gh run watch', desc: 'Wait for CI on main', out: '/tmp/claude-1000/tasks/b7.output', since: 1700000000000 }] },
    agentTasks: mergeRowTasks(undefined, liveRunning),
    entries: [],
  })
  assert.equal(res.gone, false)
  assert.equal(res.item.cmd, 'gh run watch 987654321 --exit-status --interval 15', 'full command from convo.running wins over truncated host title')
  assert.equal(res.item.out, '/tmp/claude-1000/tasks/b7.output', 'host output path preserved')
  assert.deepEqual(res.logOut, { text: 'job build: in_progress\njob test: queued', cut: false })

  // Fallback to BashOutput / TaskOutput in conversation entries when Running.output is absent,
  // ignoring gone entries and error results.
  const entries = [
    {
      parts: [
        { kind: 'tool', tool: { name: 'BashOutput', detail: 'b8', result: 'older line' } },
      ],
    },
    {
      parts: [
        {
          kind: 'tool',
          tool: {
            name: 'TaskOutput',
            detail: 'b8',
            result: '<retrieval_status>success</retrieval_status><output>latest task output</output>',
          },
        },
        { kind: 'tool', tool: { name: 'BashOutput', detail: 'b8', error: true, result: 'error ignored' } },
      ],
    },
    {
      gone: true,
      parts: [
        { kind: 'tool', tool: { name: 'BashOutput', detail: 'b8', result: 'rewound output ignored' } },
      ],
    },
  ]
  assert.deepEqual(findBgCmdLogOutput(entries, 'b8'), { text: 'latest task output', cut: false })

  // Command ended (absent from running, hostCmds, agentTasks) with no output anywhere.
  const endedRes = resolveBgCmdPanel({
    bgCmd: { id: 'b-gone', kind: 'cmd', what: 'Finished check', cmd: 'make test', ts: '2026-12-02T09:00:00.000Z' },
    running: [],
    hostCmds: undefined,
    agentTasks: undefined,
    entries,
  })
  assert.equal(endedRes.gone, true)
  assert.equal(endedRes.logOut, null)
}

// 5. UI & i18n wiring guards:
// - Background commands share ReadOnlyPanelHead & .convo-panel.convo-sub with SubPanel
// - BgPanel is strictly read-only (no inputs, no stop/kill controls, ForkAtOf/RewindAtOf disabled)
// - Missing output explicitly renders convo.bgOutUnreadable
// - All new i18n keys exist in both zh and en
{
  const convoTsx = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
  const i18nTs = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')

  // Both SubPanel and BgPanel render ReadOnlyPanelHead.
  const headUses = convoTsx.match(/<ReadOnlyPanelHead\b/g)?.length ?? 0
  assert.equal(headUses, 2, 'ReadOnlyPanelHead must be shared by SubPanel and BgPanel')

  // BgPanel mounts with ForkAtOf and RewindAtOf disabled.
  const bgMountIdx = convoTsx.indexOf('<BgPanel')
  assert.ok(bgMountIdx > 0)
  const bgMountWrap = convoTsx.slice(Math.max(0, bgMountIdx - 300), bgMountIdx)
  assert.ok(bgMountWrap.includes('<ForkAtOf.Provider value={undefined}>'), 'BgPanel must disable ForkAtOf')
  assert.ok(bgMountWrap.includes('<RewindAtOf.Provider value={undefined}>'), 'BgPanel must disable RewindAtOf')

  // BgPanel implementation body is read-only and includes required fields + fallback copy.
  const bgFnStart = convoTsx.indexOf('function BgPanel(')
  const bgFnEnd = convoTsx.indexOf('export function BgCmds(', bgFnStart)
  assert.ok(bgFnStart > 0 && bgFnEnd > bgFnStart)
  const bgFn = convoTsx.slice(bgFnStart, bgFnEnd)
  assert.ok(bgFn.includes('className="convo-panel convo-sub convo-bg"'), 'BgPanel must reuse .convo-panel.convo-sub')
  assert.ok(bgFn.includes("t('convo.readOnly')"), 'BgPanel subtitle must include read-only label')
  assert.ok(bgFn.includes("t('convo.bgStartedLabel')"), 'BgPanel must display start time')
  assert.ok(bgFn.includes("t('convo.bgStatusLabel')"), 'BgPanel must display status')
  assert.ok(bgFn.includes("t('convo.bgOutUnreadable')"), 'BgPanel must show unreadable output message instead of blank')
  assert.ok(!/<input\b|<textarea\b/.test(bgFn), 'BgPanel must not contain any input or textarea')
  assert.ok(!/onStop|TaskStop|KillShell|convo\.stop/.test(bgFn), 'BgPanel must not provide stop/kill actions')

  // Both zh and en i18n entries exist for all new keys.
  for (const key of [
    'convo.readOnly',
    'convo.bgStartedLabel',
    'convo.bgStatusLabel',
    'convo.bgOutUnreadable',
    'convo.bgStatusRunning',
    'convo.bgStatusEnded',
  ]) {
    const rx = new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g')
    assert.equal(i18nTs.match(rx)?.length, 2, `i18n.ts must define ${key} in both zh and en`)
  }
}

console.log('test-bg-cmd-rows: ok')
