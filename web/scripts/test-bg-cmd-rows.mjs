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
  idleFoldLabelKey,
  rowTasks,
  splitRowTasks,
  rowMatchesQuery,
  visibleChildTasks,
  splitIdleChildRows,
  mergeAndSortChildren,
  splitIdleChildEntries,
  buildAgentGroups,
} = order
const {
  sameBgCmd,
  isHostCmdSupersededByEnded,
  liveRowCmds,
  mergeRowTasks,
  buildWorkItems,
  agentStatusMark,
  findBgCmdLogOutput,
  findBgCmdExitInfo,
  extractRedirectFiles,
  resolveBgCmdPanel,
} = side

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
  // 3 ended cmds + 1 idle sub = 4 foldable; with equal/missing timestamps, keep the
  // newest (last 2 in list order: end3, k-idle) and fold the older 2 (end1, end2).
  const folded = splitIdleChildRows(kids, tasks, false)
  assert.equal(folded.foldableCount, 4)
  assert.equal(folded.foldedCount, 2)
  assert.deepEqual(folded.visibleTasks.map((x) => x.id), ['run1', 'end3'])
  assert.deepEqual(folded.visibleKids.map((k) => k.key), ['k-work', 'k-idle'])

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
  assert.ok(bgFn.includes("t(gone ? 'convo.bgOutEndedNoOutput' : 'convo.bgOutUnreadable')"), 'BgPanel must show ended-no-output / unreadable output message instead of blank')
  assert.ok(!/<input\b|<textarea\b/.test(bgFn), 'BgPanel must not contain any input or textarea')
  assert.ok(!/onStop|TaskStop|KillShell|convo\.stop/.test(bgFn), 'BgPanel must not provide stop/kill actions')

  // Both zh and en i18n entries exist for all new keys.
  for (const key of [
    'convo.readOnly',
    'convo.bgStartedLabel',
    'convo.bgCwdLabel',
    'convo.bgStatusLabel',
    'convo.bgOutUnreadable',
    'convo.bgOutEndedNoOutput',
    'convo.bgOutEmptyRunning',
    'convo.bgOutEmptyEnded',
    'convo.bgOutEmptyMaybeFile',
    'convo.bgOutRedirects',
    'convo.bgStatusRunning',
    'convo.bgStatusEnded',
    'convo.bgStatusEndedCode',
    'convo.bgStatusFailed',
    'convo.bgStatusFailedCode',
    'convo.bgStatusStopped',
    'convo.bgTook',
  ]) {
    const rx = new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g')
    assert.equal(i18nTs.match(rx)?.length, 2, `i18n.ts must define ${key} in both zh and en`)
  }

  // Old heredoc/regex scanner heuristics (NON_SHELL_HEREDOC) must be removed.
  const sideStateTs = readFileSync(fileURLToPath(new URL('../src/terminal/sideState.ts', import.meta.url)), 'utf8')
  assert.ok(!sideStateTs.includes('NON_SHELL_HEREDOC'), 'NON_SHELL_HEREDOC must be removed')

  // Open-whole button is gated on non-empty output file (never shown for 0-byte empty files).
  assert.ok(bgFn.includes('const hasNonEmptyOutFile = !!out && !!read && read.size > 0 && !!read.text && !readErr'), 'must guard bgOpenWhole on read.size > 0')
  assert.ok(bgFn.includes('hasNonEmptyOutFile && acts?.tail'), 'bgOpenWhole must only show for non-empty output files')
  assert.ok(bgFn.includes("t('convo.bgOutEmptyMaybeFile')"), 'empty output without certain redirect files must show bgOutEmptyMaybeFile')

  // Responsive CSS guards: mobile portrait + landscape full-screen file preview + mobile code block sizing.
  const appCss = readFileSync(fileURLToPath(new URL('../src/styles/app.css', import.meta.url)), 'utf8')
  const termCss = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')
  assert.match(
    appCss,
    /@media\s*\(max-width:\s*520px\),\s*\(pointer:\s*coarse\)\s+and\s+\(max-height:\s*520px\),\s*\(max-width:\s*960px\)\s+and\s+\(max-height:\s*520px\)\s*\{[\s\S]*?\.overlay\.sheet-mode:has\(>\s*\.dialog\.text-preview-dialog\)\s*\{[^}]*place-items:\s*stretch;\s*padding:\s*0;[^}]*\}[\s\S]*?\.sheet-mode\s+\.dialog\.text-preview-dialog\s*\{[^}]*height:\s*var\(--vv-h,\s*100dvh\)[^}]*border-radius:\s*0/,
    'mobile portrait AND landscape (e.g. 667x375, 844x390) text preview dialog must be full-screen with zero overlay padding',
  )
  assert.match(
    termCss,
    /@media\s*\(max-width:\s*640px\)\s*\{[\s\S]*?\.bg-cmd-text\s*\{[^}]*font-size:\s*var\(--fs-note\)/,
    'mobile command code block must adapt typography on narrow viewports',
  )
}

// 6. Strict extractRedirectFiles allowlist (Round 3 Part 1 + Review #1-#5):
// Only lists files when complete and unambiguously `optional cd <plain> && cmd (>|>>|2>&1| | tee [-a]) <plain-file>`.
{
  // Positive examples that MUST list files:
  assert.deepEqual(
    extractRedirectFiles('cd proj && make > build.log 2>&1', '/work').map((f) => [f.name, f.path, f.display]),
    [['build.log', '/work/proj/build.log', 'build.log']],
  )
  assert.deepEqual(
    extractRedirectFiles('make | tee -a build.log', '/work').map((f) => f.path),
    ['/work/build.log'],
  )
  assert.deepEqual(
    extractRedirectFiles('make 2>&1 | tee build.log', '/work').map((f) => f.path),
    ['/work/build.log'],
  )
  assert.deepEqual(
    extractRedirectFiles('cd /tmp && ./run.sh >> scan.log 2>&1').map((f) => f.path),
    ['/tmp/scan.log'],
  )
  assert.deepEqual(
    extractRedirectFiles('echo hi > /tmp/out.log').map((f) => f.path),
    ['/tmp/out.log'],
  )
  assert.deepEqual(
    extractRedirectFiles('python3 run.py > out.log 2> err.log', '/srv/app').map((f) => f.path),
    ['/srv/app/out.log', '/srv/app/err.log'],
  )

  // Every counterexample from review #1-#5 + loops MUST return []:
  const counterexamples = [
    // #1: quoted/argument > and tee
    ["printf '%s' ' > /etc/passwd ' > /dev/null", '/work'],
    ['echo tee /etc/passwd', '/work'],
    // #2: ||, | cat, ;, cd --, cd "$DIR", cd -
    ['true || cd /etc; echo ok > passwd', '/work'],
    ['cd /etc | cat; echo ok > passwd', '/work'],
    ['cd -- /tmp && echo hi > out.log', '/work'],
    ['cd "$DIR" && echo hi > out.log', '/work'],
    ['cd - && echo hi > out.log', '/work'],
    // #3: here-doc script + cd inside here-doc
    ["cat <<'EOF' > /tmp/not-run.sh\ncd /etc\necho hi > passwd\nEOF\necho done > final.log", '/work'],
    // #4: quotes, tilde, spaces
    ['echo ok > "~/out.log"', '/work'],
    ["echo ok > ' spaced.log '", '/work'],
    ['echo ok > ~/out.log', '/work'],
    // Shell loops (contains ; and/or $) — must NOT list
    ['for i in 1 2 3; do echo $i; done > bgtest.log 2>&1', '/work'],
    ['for i in 1 2 3; do echo hi; done > x.log', '/work'],
    // Relative path with no cd and no sessionCwd — must NOT guess
    ['echo hi > rel.txt', undefined],
    // /dev/null only, background &, chained &&, wildcards, subshells
    ['make > /dev/null 2>&1', '/work'],
    ['make > out.log &', '/work'],
    ['cd a && cd b && make > out.log', '/work'],
    ['make > out*.log', '/work'],
    ['(make) > out.log', '/work'],
  ]
  for (const [cmd, cwd] of counterexamples) {
    assert.deepEqual(extractRedirectFiles(cmd, cwd), [], `must NOT list files for: ${cmd}`)
  }

  // #5: Truncated command (cmd_cut=true or host-scan 80-char title) MUST NOT list files.
  assert.deepEqual(extractRedirectFiles('make > /tmp/build.log', '/work', { complete: false }), [])
  const truncatedHostTitle = ('sleep 999 > /tmp/' + 'a'.repeat(90) + '.log').slice(0, 80)
  const hostOnlyRes = resolveBgCmdPanel({
    bgCmd: { id: 'b-trunc', kind: 'cmd', what: 'Long sleep', cmd: truncatedHostTitle, cmd_cut: true },
    running: [],
    hostCmds: { n: 1, list: [{ task: 'b-trunc', title: truncatedHostTitle }] },
    sessionCwd: '/work',
  })
  assert.deepEqual(hostOnlyRes.redirectFiles, [], 'truncated host-scan title must not list redirect files')
  const cutLogRes = resolveBgCmdPanel({
    bgCmd: { id: 'b-cut', kind: 'cmd', what: 'Cut cmd', cmd: 'make > /tmp/cut.log' },
    running: [{ id: 'b-cut', kind: 'cmd', what: 'Cut cmd', cmd: 'make > /tmp/cut.log', cmd_cut: true }],
    sessionCwd: '/work',
  })
  assert.deepEqual(cutLogRes.redirectFiles, [], 'cmd_cut=true from log must not list redirect files')
}

// 7. Review #6 (Round 3) + Review #1 (Round 4):
// - Log TaskOutput/BashOutput beats stale opened snapshot after exit when complete.
// - Structured liveRun.output beats dummy "ok" entry text.
// - Truncated result_tail strips residual </output> tags and NEVER overwrites complete
//   (or fuller tail) existing output.
{
  const entriesWithNewer = [
    {
      ts: '2026-12-02T10:01:00.000Z',
      parts: [{ kind: 'tool', tool: { name: 'TaskOutput', detail: 'b60', result: '<output>new log output</output>' } }],
    },
  ]
  const freshRes = resolveBgCmdPanel({
    bgCmd: { id: 'b60', kind: 'cmd', what: 'Job', cmd: 'make test', output: 'stale snapshot output' },
    running: [],
    entries: entriesWithNewer,
  })
  assert.deepEqual(freshRes.logOut, { text: 'new log output', cut: false }, 'newer complete TaskOutput in log must beat stale snapshot')

  const fallbackRes = resolveBgCmdPanel({
    bgCmd: { id: 'b60', kind: 'cmd', what: 'Job', cmd: 'make test', output: 'snapshot fallback' },
    running: [],
    entries: [],
  })
  assert.deepEqual(fallbackRes.logOut, { text: 'snapshot fallback', cut: false }, 'snapshot output stays fallback when log has none')

  // Round 4 #1a: BashOutput with "ok" in tool Result must NOT overwrite structured stdout/stderr on liveRun.
  const structuredRes = resolveBgCmdPanel({
    bgCmd: { id: 'b42', kind: 'cmd', what: 'Watch', cmd: 'tail -f app.log' },
    running: [{ id: 'b42', kind: 'cmd', what: 'Watch', cmd: 'tail -f app.log', output: 'line 1\nline 2\nwarn: slow', output_cut: false }],
    entries: [{ parts: [{ kind: 'tool', tool: { name: 'BashOutput', detail: 'b42', result: 'ok' } }] }],
  })
  assert.deepEqual(structuredRes.logOut, { text: 'line 1\nline 2\nwarn: slow', cut: false })

  // Round 4 #1b: Truncated >6 KiB TaskOutput result_tail strips residual </output>
  // AND must NOT overwrite a complete liveRun/snapshot output or a fuller tail.
  const tailChunk = 'x'.repeat(3900) + '\nTAIL-END'
  const truncatedEntries = [
    {
      parts: [
        {
          kind: 'tool',
          tool: {
            name: 'TaskOutput',
            detail: 'b61',
            truncated: true,
            result: '<retrieval_status>success</retrieval_status>\n<output>HEAD...',
            result_tail: tailChunk + '\n</output>',
          },
        },
      ],
    },
  ]
  const cleanedTail = findBgCmdLogOutput(truncatedEntries, 'b61')
  assert.ok(cleanedTail && cleanedTail.cut === true)
  assert.ok(!cleanedTail.text.includes('</output>'), 'residual </output> tag must be stripped from truncated result_tail')
  assert.equal(cleanedTail.text, tailChunk)

  const fullOutput = 'HEAD-FULL\n' + 'y'.repeat(5000) + '\n' + tailChunk
  const keepCompleteLive = resolveBgCmdPanel({
    bgCmd: { id: 'b61', kind: 'cmd', what: 'Long job', cmd: 'run' },
    running: [{ id: 'b61', kind: 'cmd', what: 'Long job', cmd: 'run', output: fullOutput, output_cut: false }],
    entries: truncatedEntries,
  })
  assert.deepEqual(keepCompleteLive.logOut, { text: fullOutput, cut: false }, 'truncated result_tail must not overwrite complete liveRun.output')

  const keepCompleteSnap = resolveBgCmdPanel({
    bgCmd: { id: 'b61', kind: 'cmd', what: 'Long job', cmd: 'run', output: fullOutput, output_cut: false },
    running: [],
    entries: truncatedEntries,
  })
  assert.deepEqual(keepCompleteSnap.logOut, { text: fullOutput, cut: false }, 'truncated result_tail must not overwrite complete snapshot')

  const keepFullerTail = resolveBgCmdPanel({
    bgCmd: { id: 'b61', kind: 'cmd', what: 'Long job', cmd: 'run', output: fullOutput, output_cut: true },
    running: [],
    entries: truncatedEntries,
  })
  assert.deepEqual(keepFullerTail.logOut, { text: fullOutput, cut: true }, 'shorter truncated result_tail must not overwrite fuller tail of same output')

  // Round 5 #1 repro: earlier TaskOutput has complete 5519-char output, newer
  // TaskOutput has truncated 3909-char result_tail, and ended panel opens fresh
  // with NO snapshot -> must pick the complete 5519-char output!
  const complete5519 = 'A'.repeat(5519)
  const cut3909 = 'B'.repeat(3909)
  const mixedEntries = [
    {
      ts: '2026-12-02T10:01:00.000Z',
      parts: [{ kind: 'tool', tool: { name: 'TaskOutput', detail: 'b62', truncated: false, result: `<output>${complete5519}</output>` } }],
    },
    {
      ts: '2026-12-02T10:02:00.000Z',
      parts: [{ kind: 'tool', tool: { name: 'TaskOutput', detail: 'b62', truncated: true, result: '<output>HEAD...', result_tail: `${cut3909}</output>` } }],
    },
  ]
  assert.deepEqual(
    findBgCmdLogOutput(mixedEntries, 'b62'),
    { text: complete5519, cut: false },
    'must pick newest complete (untruncated) TaskOutput instead of stopping at latest truncated result_tail',
  )
  const freshEndedPanel = resolveBgCmdPanel({
    bgCmd: { id: 'b62', kind: 'cmd', what: 'Job', cmd: 'make test' },
    running: [],
    entries: mixedEntries,
  })
  assert.deepEqual(freshEndedPanel.logOut, { text: complete5519, cut: false })

  // When ALL TaskOutput/BashOutput entries are truncated, pick the longest one.
  const cut4100 = 'C'.repeat(4100)
  const cut2200 = 'D'.repeat(2200)
  const allCutEntries = [
    {
      ts: '2026-12-02T10:01:00.000Z',
      parts: [{ kind: 'tool', tool: { name: 'TaskOutput', detail: 'b63', truncated: true, result_tail: `${cut4100}</output>` } }],
    },
    {
      ts: '2026-12-02T10:02:00.000Z',
      parts: [{ kind: 'tool', tool: { name: 'TaskOutput', detail: 'b63', truncated: true, result_tail: `${cut2200}</output>` } }],
    },
  ]
  assert.deepEqual(
    findBgCmdLogOutput(allCutEntries, 'b63'),
    { text: cut4100, cut: true },
    'when all recorded outputs are truncated, must pick the longest one',
  )
}

// 8. Review #7: Unified mergeAndSortChildren + splitIdleChildEntries merges
// real subagents and background commands into one sortChildren ordering.
{
  const kids = [
    makeRow({ key: 'sub-idle-1', title: 'Idle sub 1', status: 'idle', createdAt: 1000 }),
    makeRow({ key: 'sub-blocked', title: 'Blocked sub', status: 'blocked', liveStatus: 'blocked', createdAt: 5000 }),
    makeRow({ key: 'sub-work', title: 'Working sub', status: 'working', createdAt: 3000 }),
    makeRow({ key: 'sub-idle-2', title: 'Idle sub 2', status: 'idle', createdAt: 4000 }),
  ]
  const tasks = [
    { kind: 'cmd', id: 'cmd-run', name: 'Running cmd', since: 2000, live: true },
    { kind: 'cmd', id: 'cmd-end-1', name: 'Ended cmd 1', since: 1500, live: false },
    { kind: 'cmd', id: 'cmd-end-2', name: 'Ended cmd 2', since: 4500, live: false },
  ]
  const sorted = mergeAndSortChildren(kids, tasks)
  assert.deepEqual(
    sorted.map((e) => (e.kind === 'row' ? e.row.key : e.task.id)),
    ['sub-blocked', 'sub-idle-1', 'cmd-end-1', 'cmd-run', 'sub-work', 'sub-idle-2', 'cmd-end-2'],
    'blocked subagent sorts first, then all children (subagents + bg cmds) by creation time ascending',
  )
  // 4 foldable idle/ended entries (sub-idle-1, cmd-end-1, sub-idle-2, cmd-end-2):
  // keep the 2 most recent (sub-idle-2 @ 4000, cmd-end-2 @ 4500) and fold the 2 older ones.
  const folded = splitIdleChildEntries(sorted, false)
  assert.equal(folded.foldableCount, 4)
  assert.equal(folded.foldedCount, 2)
  assert.equal(folded.foldedCmdCount, 1)
  assert.equal(folded.foldedAgentCount, 1)
  assert.deepEqual(
    folded.visible.map((e) => (e.kind === 'row' ? e.row.key : e.task.id)),
    ['sub-blocked', 'cmd-run', 'sub-work', 'sub-idle-2', 'cmd-end-2'],
  )
  assert.deepEqual(
    folded.folded.map((e) => (e.kind === 'row' ? e.row.key : e.task.id)),
    ['sub-idle-1', 'cmd-end-1'],
  )
}

// 9. Acceptance A: sidebar prefers description over raw command when merging
// host scan tasks with live convoRunning (both synthetic monitor-* within 5s and exact IDs).
{
  const startMs = Date.parse('2026-12-02T10:00:00.000Z')
  const hostTasks = rowTasks([], {
    n: 1,
    list: [{ task: 'monitor-4242', title: 'for i in 1 2 3 4 5 6; do echo $i; sleep 20; done > bgtest.log 2>&1', since: startMs }],
  })
  const merged = mergeRowTasks(hostTasks, [
    {
      id: 'b900',
      kind: 'cmd',
      what: 'Print six steps 20 seconds apart into a log file',
      cmd: 'for i in 1 2 3 4 5 6; do echo $i; sleep 20; done > bgtest.log 2>&1',
      cmd_cut: false,
      cwd: '/work/proj',
      ts: new Date(startMs + 2000).toISOString(),
    },
  ])
  assert.equal(merged?.length, 1)
  assert.equal(merged[0].id, 'b900')
  assert.equal(merged[0].name, 'Print six steps 20 seconds apart into a log file', 'description must replace raw command fallback')
  assert.equal(merged[0].cmd_cut, false, 'full log command must clear host cmd_cut flag')

  // Also works when host scan had exact task ID but empty desc (no start time required for exact ID).
  const exactHostTasks = rowTasks([], {
    n: 1,
    list: [{ task: 'b901', title: 'make build > out.log 2>&1', since: startMs }],
  })
  const mergedExact = mergeRowTasks(exactHostTasks, [
    { id: 'b901', kind: 'cmd', what: 'Build release binary', cmd: 'make build > out.log 2>&1', cmd_cut: false },
  ])
  assert.equal(mergedExact?.[0].name, 'Build release binary')
}

// 10. Round 5 unified identity rule sameBgCmd(a, b) + Acceptance B + Review #2 & #5:
// - Identical task ID => same.
// - Verbatim identical untruncated command (NO whitespace normalization!) AND both start times within 5s => same.
// - Missing start time on either side, start times > 5s apart, whitespace diff, or truncated => different.
{
  const t0 = Date.parse('2026-12-02T10:00:00.000Z')
  assert.equal(sameBgCmd({ id: 'b1' }, { id: 'b1' }), true)
  // Same command, same start time (within 5s) -> 1 command
  assert.equal(sameBgCmd({ id: 'b1', cmd: 'sleep 600', sinceMs: t0 }, { id: 'monitor-1', cmd: 'sleep 600', sinceMs: t0 + 3000 }), true)
  // Same command, different start times (> 5s) -> 2 commands
  assert.equal(sameBgCmd({ id: 'b1', cmd: 'sleep 600', sinceMs: t0 }, { id: 'monitor-1', cmd: 'sleep 600', sinceMs: t0 + 10000 }), false)
  // Missing start time on one side -> 2 commands
  assert.equal(sameBgCmd({ id: 'b1', cmd: 'sleep 600', sinceMs: t0 }, { id: 'monitor-1', cmd: 'sleep 600' }), false)
  // Round 5 #2 repro: whitespace inside quotes differs -> NEVER normalized, must be false!
  assert.equal(
    sameBgCmd(
      { id: 'b1', cmd: "printf 'a  b'; sleep 600", sinceMs: t0 },
      { id: 'monitor-2', cmd: "printf 'a b'; sleep 600", sinceMs: t0 },
    ),
    false,
  )

  const runningItems = [
    {
      id: 'b900',
      kind: 'cmd',
      what: 'Print six steps 20 seconds apart into a log file',
      cmd: 'for i in 1 2 3 4 5 6; do echo $i; sleep 20; done > bgtest.log 2>&1',
      out: '/tmp/claude/tasks/b900.output',
      ts: new Date(t0).toISOString(),
    },
  ]
  // Same command + start time within 5s -> deduplicates to 1
  const workSameTime = buildWorkItems(runningItems, {
    n: 1,
    list: [
      {
        task: 'monitor-4242',
        title: 'for i in 1 2 3 4 5 6; do echo $i; sleep 20; done > bgtest.log 2>&1',
        since: t0 + 2000,
      },
    ],
  })
  assert.equal(workSameTime.length, 1, 'same command with start times within 5s must deduplicate to 1')
  assert.equal(workSameTime[0].id, 'b900')

  // Same command + different start times (> 5s apart) -> stays 2
  const workDiffTime = buildWorkItems(runningItems, {
    n: 1,
    list: [
      {
        task: 'monitor-4243',
        title: 'for i in 1 2 3 4 5 6; do echo $i; sleep 20; done > bgtest.log 2>&1',
        since: t0 + 15000,
      },
    ],
  })
  assert.equal(workDiffTime.length, 2, 'same command with different start times (>5s) must stay 2 rows')

  // Round 5 #2 repro in buildWorkItems & mergeRowTasks:
  // "printf 'a  b'; sleep 600" vs "printf 'a b'; sleep 600" with same start time -> 2 distinct items!
  const wsWork = buildWorkItems(
    [{ id: 'b-ws1', kind: 'cmd', what: 'Print double space', cmd: "printf 'a  b'; sleep 600", ts: new Date(t0).toISOString() }],
    { n: 1, list: [{ task: 'monitor-50', title: "printf 'a b'; sleep 600", since: t0 }] },
  )
  assert.equal(wsWork.length, 2, 'commands differing only by whitespace inside quotes must NOT merge')

  const wsHost = rowTasks([], { n: 1, list: [{ task: 'monitor-50', title: "printf 'a b'; sleep 600", since: t0 }] })
  const wsMergedEnded = mergeRowTasks(wsHost, [], {
    endedCmds: [
      {
        id: 'b-ws1',
        what: 'Print double space',
        cmd: "printf 'a  b'; sleep 600",
        cmd_cut: false,
        ts: new Date(t0).toISOString(),
        ended_at: new Date(t0 + 10000).toISOString(),
        status: 'done',
      },
    ],
  })
  assert.deepEqual(
    wsMergedEnded?.map((x) => [x.id, x.live]),
    [['monitor-50', true], ['b-ws1', false]],
    'ended record with different quoted whitespace must NOT suppress the other live command',
  )

  // Prefix-similar commands ("sleep 9000" vs "sleep 900") at same time -> must NOT deduplicate!
  const noPrefix = buildWorkItems(
    [{ id: 'b9000', kind: 'cmd', what: 'Long wait', cmd: 'sleep 9000', ts: new Date(t0).toISOString() }],
    {
      n: 2,
      list: [
        { task: 'b9000', title: 'sleep 9000', since: t0 },
        { task: 'monitor-1234', title: 'sleep 900', since: t0 },
      ],
    },
  )
  assert.deepEqual(noPrefix.map((x) => x.id), ['b9000', 'monitor-1234'])

  // Truncated commands (>= 80 runes host title or cmd_cut=true) must NOT deduplicate by text.
  const long80 = 'python3 ' + 'a'.repeat(72)
  const noTruncDedup = buildWorkItems(
    [{ id: 'b-long', kind: 'cmd', what: 'Long', cmd: long80, cmd_cut: true, ts: new Date(t0).toISOString() }],
    { n: 1, list: [{ task: 'monitor-88', title: long80, since: t0 }] },
  )
  assert.equal(noTruncDedup.length, 2, 'truncated commands must not deduplicate by text')
}

// 11. Acceptance C + Round 5 Review #3 & #4:
// - Ended record wins over stale host item matching via sameBgCmd (exact ID or verbatim cmd + within 5s).
// - Host item started AFTER ended_at is a new run and MUST stay live (both sidebar & work stepper).
// - Parent row status (liveRowCmds -> agentStatusMark & buildAgentGroups) uses the exact same merged list!
{
  const tStart = Date.parse('2026-12-02T10:00:00.000Z')
  const tEnd = Date.parse('2026-12-02T10:15:30.000Z')
  const endedCmds = [
    {
      id: 'b42',
      what: 'Run scan',
      cmd: 'bash scan.sh >> scan.log 2>&1',
      cmd_cut: false,
      cwd: '/home/alice/repo',
      ts: new Date(tStart).toISOString(),
      ended_at: new Date(tEnd).toISOString(),
      status: 'failed',
      code: 2,
      out: '/tmp/claude/tasks/b42.output',
    },
  ]
  const tasks = mergeRowTasks(undefined, [], { endedCmds })
  assert.equal(tasks?.length, 1)
  assert.equal(tasks[0].live, false)
  assert.equal(agentStatusMark({ status: 'idle', tasks }), '', 'ended bg cmd must not mark idle parent as bg/working')

  // Stale host scan still carries live=true for exact task ID b42 -> ended wins AND parent cmds/mark clear!
  const staleRawCmds = {
    n: 1,
    list: [{ task: 'b42', title: 'bash scan.sh >> scan.log 2>&1', desc: 'Run scan', since: tStart }],
  }
  const staleExactHost = rowTasks([], staleRawCmds)
  const mergedExactStale = mergeRowTasks(staleExactHost, [], { endedCmds })
  assert.deepEqual(
    mergedExactStale?.map((x) => [x.id, x.live, x.status, x.code]),
    [['b42', false, 'failed', 2]],
    'confirmed endedCmd must override stale host-scan live item with same task ID',
  )
  // Round 5 #4 repro: parent row status derived from merged list (liveRowCmds) must NOT stay 'bg' or Working!
  const effectiveCmdsAfterEnd = liveRowCmds(mergedExactStale, { rawCmds: staleRawCmds, endedCmds, turnOver: true })
  assert.equal(effectiveCmdsAfterEnd, undefined, 'liveRowCmds must clear stale host cmds once all commands ended')
  assert.equal(
    agentStatusMark({ status: 'idle', cmds: effectiveCmdsAfterEnd, tasks: mergedExactStale }),
    '',
    'parent agentStatusMark must not show bg once its command ended',
  )
  const groupsAfterEnd = buildAgentGroups(
    [makeRow({ key: 'p-end', title: 'Parent', status: 'idle', since: tEnd, cmds: effectiveCmdsAfterEnd, tasks: mergedExactStale })],
    { group: 'status', sort: 'recent' },
  )
  assert.ok(!groupsAfterEnd.some((g) => g.kind === 'working'), 'parent row must leave Working group when its only command ended')

  // Stale synthetic host item with SAME verbatim command & start time within 5s (<= ended_at) -> superseded!
  const staleSynthHost = rowTasks([], {
    n: 1,
    list: [{ task: 'monitor-77', title: 'bash scan.sh >> scan.log 2>&1', since: tStart + 1000 }],
  })
  const mergedSynthStale = mergeRowTasks(staleSynthHost, [], { endedCmds })
  assert.deepEqual(
    mergedSynthStale?.map((x) => [x.id, x.live, x.status]),
    [['b42', false, 'failed']],
    'stale synthetic host item matching sameBgCmd must be superseded by endedCmd',
  )

  // Round 5 #3 repro: NEW run of the SAME command started AFTER ended_at -> MUST stay live in sidebar, work, and parent!
  const newRunHostCmds = {
    n: 1,
    list: [{ task: 'monitor-99', title: 'bash scan.sh >> scan.log 2>&1', since: tEnd + 5000 }],
  }
  const mergedNewRun = mergeRowTasks(rowTasks([], newRunHostCmds), [], { endedCmds })
  assert.deepEqual(
    mergedNewRun?.map((x) => [x.id, x.live]),
    [['monitor-99', true], ['b42', false]],
    'new run started after ended_at must be preserved as live alongside old ended row',
  )
  const workNewRun = buildWorkItems([], newRunHostCmds, { endedCmds })
  assert.deepEqual(workNewRun.map((x) => x.id), ['monitor-99'], 'new run started after ended_at must stay in work navigation')
  const cmdsNewRun = liveRowCmds(mergedNewRun, { rawCmds: newRunHostCmds, endedCmds, turnOver: true })
  assert.equal(cmdsNewRun?.n, 1)
  assert.equal(agentStatusMark({ status: 'idle', cmds: cmdsNewRun, tasks: mergedNewRun }), 'bg')

  // Edge case: short run (started t0, ended t0+2s), brand-new run of same command starts at t0+3s
  // (within 5s of old start, but strictly AFTER ended_at) -> MUST NOT be superseded!
  assert.equal(
    isHostCmdSupersededByEnded(
      { id: 'monitor-101', cmd: 'make test', sinceMs: tStart + 3000 },
      { id: 'b-fast', cmd: 'make test', sinceMs: tStart, endedAtMs: tStart + 2000 },
    ),
    false,
    'host run starting strictly after ended_at is always a new run even if within 5s of old start',
  )

  // Still resolves exit code & duration from endedCmds even if entries were trimmed
  // AND even if hostCmds still carries stale b42.
  const res = resolveBgCmdPanel({
    bgCmd: {
      id: 'b42',
      kind: 'cmd',
      what: 'Run scan',
      cmd: 'bash scan.sh >> scan.log 2>&1',
      ts: new Date(tStart).toISOString(),
    },
    running: [],
    endedCmds,
    hostCmds: staleRawCmds,
    entries: [],
    sessionCwd: '/home/alice/repo',
  })
  assert.equal(res.gone, true, 'confirmed endedCmd must mark BgPanel gone even when hostCmds is stale')
  assert.equal(res.cwd, '/home/alice/repo')
  assert.deepEqual(res.exitInfo, {
    status: 'failed',
    code: 2,
    endedAt: new Date(tEnd).toISOString(),
    durationMs: 15 * 60 * 1000 + 30 * 1000,
  })
  assert.deepEqual(res.redirectFiles.map((f) => f.path), ['/home/alice/repo/scan.log'])

  // Opening the new run (monitor-99, started after ended_at) must NOT be falsely marked gone by old b42!
  const newRunPanel = resolveBgCmdPanel({
    bgCmd: {
      id: 'monitor-99',
      kind: 'cmd',
      what: 'bash scan.sh >> scan.log 2>&1',
      cmd: 'bash scan.sh >> scan.log 2>&1',
      fromHost: true,
      ts: new Date(tEnd + 5000).toISOString(),
    },
    running: [],
    endedCmds,
    hostCmds: newRunHostCmds,
    entries: [],
    sessionCwd: '/home/alice/repo',
  })
  assert.equal(newRunPanel.gone, false, 'new run started after ended_at must stay live in BgPanel')

  // Also works when entries carry the EventTask directly (legacy/existing path).
  const entries = [
    {
      ts: new Date(tEnd).toISOString(),
      parts: [
        {
          kind: 'event',
          event: { kind: 'task', task: 'cmd', task_id: 'b42', status: 'failed', code: 2, text: 'Run scan' },
        },
      ],
    },
  ]
  const exit = findBgCmdExitInfo(entries, 'b42', 'Run scan', 'bash scan.sh', new Date(tStart).toISOString())
  assert.deepEqual(exit, {
    status: 'failed',
    code: 2,
    endedAt: new Date(tEnd).toISOString(),
    durationMs: 15 * 60 * 1000 + 30 * 1000,
  })
}

// 15. Fix5: Idle/ended child folding keeps the newest IDLE_CHILDREN_KEEP by
// finish/activity time (never folding running/pending children) and chooses
// the fold label based on what is actually folded (commands vs subagents vs mixed).
{
  // (a) 4 ended commands + 1 newer idle subagent + 1 running cmd + 1 blocked subagent:
  // Recency keeps the idle subagent (since: 5000) and the command that finished latest
  // (cmd-early-start: since 1000, endedAt 6000) even though it started earliest!
  // The 3 folded entries are all commands -> all-commands fold label.
  const kids = [
    makeRow({ key: 'sub-blocked', title: 'Blocked', status: 'blocked', liveStatus: 'blocked', createdAt: 500, since: 500 }),
    makeRow({ key: 'sub-idle-new', title: 'Recent idle sub', status: 'idle', createdAt: 4500, since: 5000 }),
  ]
  const tasks = [
    { kind: 'cmd', id: 'cmd-early-start', name: 'Started early, ended last', since: 1000, endedAt: 6000, live: false },
    { kind: 'cmd', id: 'cmd-old-1', name: 'Old 1', since: 1500, endedAt: 2000, live: false },
    { kind: 'cmd', id: 'cmd-old-2', name: 'Old 2', since: 2000, endedAt: 3000, live: false },
    { kind: 'cmd', id: 'cmd-old-3', name: 'Old 3', since: 2500, endedAt: 4000, live: false },
    { kind: 'cmd', id: 'cmd-live', name: 'Still running', since: 1200, live: true },
  ]
  const sorted = mergeAndSortChildren(kids, tasks)
  const collapsed = splitIdleChildEntries(sorted, false)
  assert.deepEqual(
    collapsed.visible.map((e) => (e.kind === 'row' ? e.row.key : e.task.id)),
    ['sub-blocked', 'cmd-early-start', 'cmd-live', 'sub-idle-new'],
    'keeps blocked + running + newest 2 foldable (cmd-early-start by endedAt, sub-idle-new by since)',
  )
  assert.deepEqual(
    collapsed.folded.map((e) => (e.kind === 'row' ? e.row.key : e.task.id)),
    ['cmd-old-1', 'cmd-old-2', 'cmd-old-3'],
  )
  assert.equal(collapsed.foldedCmdCount, 3)
  assert.equal(collapsed.foldedAgentCount, 0)
  assert.equal(idleFoldLabelKey(collapsed.foldedCmdCount, collapsed.foldedAgentCount, false), 'convo.lineage.idleFoldCmds')

  const expanded = splitIdleChildEntries(sorted, true)
  assert.equal(expanded.foldedCount, 0)
  assert.equal(expanded.visible.length, sorted.length)
  assert.equal(expanded.collapsibleCmdCount, 3)
  assert.equal(expanded.collapsibleAgentCount, 0)
  assert.equal(
    idleFoldLabelKey(expanded.collapsibleCmdCount, expanded.collapsibleAgentCount, true),
    'convo.lineage.idleFoldCmdsLess',
  )

  // (b) 4 ended commands + 1 older idle subagent:
  // Keeps the 2 newest commands visible; folds 2 older commands + 1 idle subagent -> mixed label.
  const mixedSorted = mergeAndSortChildren(
    [makeRow({ key: 'sub-old', title: 'Old idle sub', status: 'idle', createdAt: 100, since: 500 })],
    [
      { kind: 'cmd', id: 'c1', name: 'C1', since: 1000, endedAt: 1500, live: false },
      { kind: 'cmd', id: 'c2', name: 'C2', since: 2000, endedAt: 2500, live: false },
      { kind: 'cmd', id: 'c3', name: 'C3', since: 3000, endedAt: 3500, live: false },
      { kind: 'cmd', id: 'c4', name: 'C4', since: 4000, endedAt: 4500, live: false },
    ],
  )
  const mixedFolded = splitIdleChildEntries(mixedSorted, false)
  assert.deepEqual(
    mixedFolded.visible.map((e) => (e.kind === 'row' ? e.row.key : e.task.id)),
    ['c3', 'c4'],
  )
  assert.equal(mixedFolded.foldedCmdCount, 2)
  assert.equal(mixedFolded.foldedAgentCount, 1)
  assert.equal(idleFoldLabelKey(mixedFolded.foldedCmdCount, mixedFolded.foldedAgentCount, false), 'convo.lineage.idleFoldMixed')
  assert.equal(idleFoldLabelKey(mixedFolded.collapsibleCmdCount, mixedFolded.collapsibleAgentCount, true), 'convo.lineage.idleFoldMixedLess')

  // (c) All folded items are subagents -> keep existing subagent fold labels.
  const agentOnlySorted = mergeAndSortChildren(
    [
      makeRow({ key: 'a1', title: 'A1', status: 'idle', createdAt: 100, since: 1000 }),
      makeRow({ key: 'a2', title: 'A2', status: 'idle', createdAt: 200, since: 2000 }),
      makeRow({ key: 'a3', title: 'A3', status: 'idle', createdAt: 300, since: 3000 }),
    ],
    [],
  )
  const agentFolded = splitIdleChildEntries(agentOnlySorted, false)
  assert.deepEqual(agentFolded.visible.map((e) => e.row.key), ['a2', 'a3'])
  assert.equal(agentFolded.foldedCmdCount, 0)
  assert.equal(agentFolded.foldedAgentCount, 1)
  assert.equal(idleFoldLabelKey(agentFolded.foldedCmdCount, agentFolded.foldedAgentCount, false), 'convo.lineage.idleFold1')
  assert.equal(idleFoldLabelKey(0, 2, false), 'convo.lineage.idleFold')
  assert.equal(idleFoldLabelKey(0, 2, true), 'convo.lineage.idleFoldLess')
  assert.equal(idleFoldLabelKey(1, 0, false), 'convo.lineage.idleFoldCmds1')
  assert.equal(idleFoldLabelKey(1, 0, true), 'convo.lineage.idleFoldCmdsLess')

  // (d) Confirm both zh and en translations exist in web/src/i18n.ts.
  const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
  for (const key of [
    'convo.lineage.idleFold',
    'convo.lineage.idleFold1',
    'convo.lineage.idleFoldLess',
    'convo.lineage.idleFoldCmds',
    'convo.lineage.idleFoldCmds1',
    'convo.lineage.idleFoldCmdsLess',
    'convo.lineage.idleFoldMixed',
    'convo.lineage.idleFoldMixed1',
    'convo.lineage.idleFoldMixedLess',
  ]) {
    const matches = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g')) ?? []
    assert.equal(matches.length, 2, `i18n key ${key} must be defined in both zh and en`)
  }
}

console.log('test-bg-cmd-rows: ok')
