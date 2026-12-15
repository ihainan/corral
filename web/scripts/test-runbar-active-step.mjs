import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function loadTs(relPath, stubs = {}) {
  const full = fileURLToPath(new URL(relPath, import.meta.url))
  const src = readFileSync(full, 'utf8')
  let out = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
  for (const [spec, url] of Object.entries(stubs)) {
    out = out.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  return 'data:text/javascript;base64,' + Buffer.from(out).toString('base64')
}

async function main() {
  const i18nUrl = loadTs('../src/i18n.ts', {
    './storage': 'data:text/javascript,export const local = { get: () => null, set: () => {}, del: () => {} }',
  })
  const rewindUrl = loadTs('../src/terminal/rewindFiles.ts')
  const shellCardUrl = loadTs('../src/terminal/shellCard.ts')
  const activeStepUrl = loadTs('../src/terminal/activeStep.ts')
  const convoItemsUrl = loadTs('../src/terminal/convoItems.ts', {
    '../i18n': i18nUrl,
    './rewindFiles': rewindUrl,
    './shellCard': shellCardUrl,
    './activeStep': activeStepUrl,
  })
  const runningBarUrl = loadTs('../src/terminal/runningStatusBar.ts', {
    './activeStep': activeStepUrl,
  })

  const { items, underWay, partTime, toolName } = await import(convoItemsUrl)
  const {
    hasCompletedWorkContent,
    isPureLiveWorkItem,
    resolveRunningBarInfo,
    shouldSuppressInlineLiveWork,
  } = await import(runningBarUrl)

  const resolveBar = (list, fallbackStartedAt = 0) =>
    resolveRunningBarInfo({
      list,
      fallbackStartedAt,
      thinkingLabel: 'Thinking',
      workingLabel: 'Working',
      toolDisplayName: toolName,
      thoughtTitleOf: (s) => s.split('\n')[0],
      partTimeOf: (p) => partTime.get(p),
    })

  // 1. Bash unfinished + Read unfinished -> picks Bash (earliest), queuedCount = 1.
  {
    const entries = [
      { seq: 1, rev: 1, id: 'u1', role: 'user', ts: '2026-12-15T10:00:00Z', parts: [{ kind: 'text', text: 'check sheet' }] },
      {
        seq: 2,
        rev: 2,
        id: 'a1',
        role: 'assistant',
        ts: '2026-12-15T10:00:02Z',
        parts: [
          { kind: 'tool', tool: { id: 'c1', name: 'Bash', detail: 'sleep 120 && echo ok', done: false } },
          { kind: 'tool', tool: { id: 'c2', name: 'Read', detail: '/home/dev/work/sheet.png', done: false } },
        ],
      },
    ]
    const list = items(entries, true, true)
    const work = list.find((it) => it.kind === 'work')
    assert.ok(work, 'expected live work item')
    assert.equal(work.busy?.tool?.id, 'c1', 'convoItems.underWay must pick earliest unfinished tool (Bash)')
    const info = resolveBar(list, Date.parse('2026-12-15T10:00:00Z'))
    assert.equal(info.activePart, underWay(work.steps), 'underWay and running status bar must select the exact same step')
    assert.equal(info.toolLabel, 'Bash')
    assert.equal(info.desc, 'sleep 120 && echo ok')
    assert.equal(info.queuedCount, 1)
    // No completed work yet -> suppressed in thread while runbar is shown, visible when runbar is hidden.
    assert.equal(hasCompletedWorkContent(work), false)
    assert.equal(isPureLiveWorkItem(work), true)
    assert.equal(shouldSuppressInlineLiveWork(work, true), true)
    assert.equal(shouldSuppressInlineLiveWork(work, false), false)
  }

  // 2. All tools completed -> busy is undefined, queuedCount = 0.
  {
    const entries = [
      { seq: 1, rev: 1, id: 'u1', role: 'user', ts: '2026-12-15T10:00:00Z', parts: [{ kind: 'text', text: 'check' }] },
      {
        seq: 2,
        rev: 2,
        id: 'a1',
        role: 'assistant',
        ts: '2026-12-15T10:00:02Z',
        parts: [
          { kind: 'tool', tool: { id: 'c1', name: 'Bash', detail: 'echo ok', done: true, result: 'ok' } },
          { kind: 'tool', tool: { id: 'c2', name: 'Read', detail: '/work/sheet.png', done: true, result: 'png' } },
        ],
      },
    ]
    const list = items(entries, false, false)
    const work = list.find((it) => it.kind === 'work')
    assert.ok(work)
    assert.equal(work.busy, undefined)
    assert.equal(underWay(work.steps), undefined)
    const info = resolveBar(list, Date.parse('2026-12-15T10:00:00Z'))
    assert.equal(info.isTool, false)
    assert.equal(info.toolLabel, 'Working')
    assert.equal(info.queuedCount, 0)
    assert.equal(isPureLiveWorkItem(work), false)
  }

  // 3. Earliest unfinished tool is waiting for approval / answer (moving = false):
  //    must keep pointing to the waiting tool, never falling back to a later queued tool.
  {
    const entriesApprove = [
      { seq: 1, rev: 1, id: 'u1', role: 'user', ts: '2026-12-15T10:00:00Z', parts: [{ kind: 'text', text: 'deploy' }] },
      {
        seq: 2,
        rev: 2,
        id: 'a1',
        role: 'assistant',
        ts: '2026-12-15T10:00:01Z',
        parts: [
          { kind: 'tool', tool: { id: 'c0', name: 'Read', detail: '/work/deploy.sh', done: true } },
          { kind: 'tool', tool: { id: 'c1', name: 'Bash', detail: 'rm -rf build && ./deploy.sh', done: false } },
          { kind: 'tool', tool: { id: 'c2', name: 'Read', detail: '/work/sheet.png', done: false } },
        ],
      },
    ]
    const listApprove = items(entriesApprove, true, false)
    const workApprove = listApprove.find((it) => it.kind === 'work')
    assert.ok(workApprove)
    assert.equal(workApprove.live, true)
    assert.equal(workApprove.moving, false)
    assert.equal(workApprove.busy?.tool?.id, 'c1', 'waiting-for-approval work item must stay on earliest unfinished Bash')
    assert.equal(shouldSuppressInlineLiveWork(workApprove, true), false, 'waiting-for-approval item is never suppressed')

    const entriesAsk = [
      { seq: 1, rev: 1, id: 'u1', role: 'user', ts: '2026-12-15T10:00:00Z', parts: [{ kind: 'text', text: 'ask me' }] },
      {
        seq: 2,
        rev: 2,
        id: 'a1',
        role: 'assistant',
        ts: '2026-12-15T10:00:01Z',
        parts: [
          { kind: 'tool', tool: { id: 'q1', name: 'AskUserQuestion', detail: 'Which env?', done: false } },
          { kind: 'tool', tool: { id: 'r1', name: 'Read', detail: '/work/env.yaml', done: false } },
        ],
      },
    ]
    const listAsk = items(entriesAsk, true, false)
    const workAsk = listAsk.find((it) => it.kind === 'work')
    assert.equal(workAsk?.busy?.tool?.id, 'q1', 'waiting-for-answer work item must stay on AskUserQuestion')
  }

  // 4. Parallel subagent dispatches keep existing latest-step rule and queuedCount = 0.
  {
    const entries = [
      { seq: 1, rev: 1, id: 'u1', role: 'user', ts: '2026-12-15T10:00:00Z', parts: [{ kind: 'text', text: 'parallel' }] },
      {
        seq: 2,
        rev: 2,
        id: 'a1',
        role: 'assistant',
        ts: '2026-12-15T10:00:01Z',
        parts: [
          { kind: 'tool', tool: { id: 'sub1', name: 'Agent', title: 'Audit backend', done: false } },
          { kind: 'tool', tool: { id: 'sub2', name: 'Agent', title: 'Audit frontend', done: false } },
        ],
      },
    ]
    const list = items(entries, true, true)
    const work = list.find((it) => it.kind === 'work')
    assert.ok(work)
    assert.equal(work.busy?.tool?.id, 'sub2', 'parallel subagents keep existing latest-step rule')
    const info = resolveBar(list)
    assert.equal(info.activePart, underWay(work.steps), 'parallel subagents: underWay and running bar must pick same step')
    assert.equal(info.toolLabel, 'Agent')
    assert.equal(info.desc, 'Audit frontend')
    assert.equal(info.queuedCount, 0, 'parallel subagents are not counted as queued')
    assert.equal(hasCompletedWorkContent(work), true, 'multi-subagent batch renders its batch card')
  }

  // 5. Thinking only -> resolves to Thinking, queuedCount = 0, suppressed when runbar shown.
  {
    const entries = [
      { seq: 1, rev: 1, id: 'u1', role: 'user', ts: '2026-12-15T10:00:00Z', parts: [{ kind: 'text', text: 'think' }] },
      {
        seq: 2,
        rev: 2,
        id: 'a1',
        role: 'assistant',
        ts: '2026-12-15T10:00:01Z',
        parts: [{ kind: 'thinking', text: 'Comparing strategies\nOption A vs B' }],
      },
    ]
    const list = items(entries, true, true)
    const work = list.find((it) => it.kind === 'work')
    assert.ok(work)
    assert.equal(work.busy?.kind, 'thinking')
    const info = resolveBar(list)
    assert.equal(info.activePart, underWay(work.steps), 'thinking only: underWay and running bar must pick same step')
    assert.equal(info.isThinking, true)
    assert.equal(info.toolLabel, 'Thinking')
    assert.equal(info.desc, 'Comparing strategies')
    assert.equal(info.queuedCount, 0)
    assert.equal(shouldSuppressInlineLiveWork(work, true), true)
    assert.equal(shouldSuppressInlineLiveWork(work, false), false)
  }

  // 6. Five agent log fixtures (Claude, Codex, Devin, Agy, OpenCode).
  // 6a. Claude Code: completed steps + Bash (unfinished) + Read (unfinished) in same turn.
  {
    const claudeEntries = [
      { seq: 1, rev: 1, id: 'cl-u1', role: 'user', ts: '2026-12-15T10:10:00Z', parts: [{ kind: 'text', text: 'verify report' }] },
      {
        seq: 2,
        rev: 2,
        id: 'cl-a1',
        role: 'assistant',
        ts: '2026-12-15T10:10:02Z',
        parts: [
          { kind: 'tool', tool: { id: 'toolu_01', name: 'Read', detail: '/repo/a.ts', done: true } },
          { kind: 'tool', tool: { id: 'toolu_02', name: 'Read', detail: '/repo/b.ts', done: true } },
        ],
      },
      {
        seq: 3,
        rev: 3,
        id: 'cl-a2',
        role: 'assistant',
        ts: '2026-12-15T10:10:05Z',
        parts: [
          { kind: 'tool', tool: { id: 'toolu_03', name: 'Bash', detail: 'pytest -q tests/slow.py', done: false } },
          { kind: 'tool', tool: { id: 'toolu_04', name: 'Read', detail: '/repo/out/sheet.png', done: false } },
        ],
      },
    ]
    const list = items(claudeEntries, true, true)
    const work = list.find((it) => it.kind === 'work')
    assert.equal(work?.busy?.tool?.id, 'toolu_03', 'Claude fixture: picks Bash over queued Read')
    assert.equal(hasCompletedWorkContent(work), true, 'Claude fixture: completed Read steps stay summarizable')
    assert.equal(shouldSuppressInlineLiveWork(work, true), false, 'Claude fixture: group stays visible as completed summary')
    const info = resolveBar(list)
    assert.equal(info.toolLabel, 'Bash')
    assert.equal(info.desc, 'pytest -q tests/slow.py')
    assert.equal(info.queuedCount, 1)
  }

  // 6b. Codex: pending function_call Read + explicitly in_progress CommandExecution Bash.
  {
    const codexEntries = [
      { seq: 1, rev: 1, id: 'cx-u1', role: 'user', ts: '2026-12-15T10:20:00Z', parts: [{ kind: 'text', text: 'build' }] },
      {
        seq: 2,
        rev: 2,
        id: 'cx-a1',
        role: 'assistant',
        ts: '2026-12-15T10:20:01Z',
        parts: [{ kind: 'tool', tool: { id: 'call_read', name: 'Read', detail: '/repo/README.md', done: false } }],
      },
      {
        seq: 3,
        rev: 3,
        id: 'cx-a2',
        role: 'assistant',
        ts: '2026-12-15T10:20:03Z',
        parts: [
          {
            kind: 'tool',
            tool: {
              id: 'cmd_exec_1',
              name: 'Bash',
              detail: 'cargo test --workspace',
              done: false,
              running: true,
              started_at: '2026-12-15T10:20:03Z',
            },
          },
        ],
      },
    ]
    const list = items(codexEntries, true, true)
    const work = list.find((it) => it.kind === 'work')
    assert.equal(work?.busy?.tool?.id, 'cmd_exec_1', 'Codex fixture: explicit running=true marker wins')
    const info = resolveBar(list)
    assert.equal(info.toolLabel, 'Bash')
    assert.equal(info.desc, 'cargo test --workspace')
    assert.equal(info.queuedCount, 1)
  }

  // 6c. Devin: multi-tool assistant row [Bash, Read, Edit] with Bash running first.
  {
    const devinEntries = [
      { seq: 1, rev: 1, id: 'dv-u1', role: 'user', ts: '2026-12-15T10:30:00Z', parts: [{ kind: 'text', text: 'fix' }] },
      {
        seq: 2,
        rev: 2,
        id: 'dv-a1',
        role: 'assistant',
        ts: '2026-12-15T10:30:02Z',
        parts: [
          { kind: 'tool', tool: { id: 'call_dv1', name: 'Bash', detail: 'npm run lint', done: false } },
          { kind: 'tool', tool: { id: 'call_dv2', name: 'Read', detail: '/repo/src/index.ts', done: false } },
          { kind: 'tool', tool: { id: 'call_dv3', name: 'Edit', detail: '/repo/src/index.ts', done: false } },
        ],
      },
    ]
    const list = items(devinEntries, true, true)
    const work = list.find((it) => it.kind === 'work')
    assert.equal(work?.busy?.tool?.id, 'call_dv1', 'Devin fixture: picks earliest unfinished Bash')
    const info = resolveBar(list)
    assert.equal(info.toolLabel, 'Bash')
    assert.equal(info.desc, 'npm run lint')
    assert.equal(info.queuedCount, 2)
  }

  // 6d. Agy: planner response with [Bash, Read], FIFO execution.
  {
    const agyEntries = [
      { seq: 1, rev: 1, id: 'agy-u1', role: 'user', ts: '2026-12-15T10:40:00Z', parts: [{ kind: 'text', text: 'inspect' }] },
      {
        seq: 2,
        rev: 2,
        id: 'agy-a1',
        role: 'assistant',
        ts: '2026-12-15T10:40:04Z',
        parts: [
          { kind: 'tool', tool: { id: 'step-2-0', name: 'Bash', detail: 'go vet ./...', done: false } },
          { kind: 'tool', tool: { id: 'step-2-1', name: 'Read', detail: '/repo/docs/spec.md', done: false } },
        ],
      },
    ]
    const list = items(agyEntries, true, true)
    const work = list.find((it) => it.kind === 'work')
    assert.equal(work?.busy?.tool?.id, 'step-2-0', 'Agy fixture: picks earliest unfinished Bash')
    const info = resolveBar(list)
    assert.equal(info.toolLabel, 'Bash')
    assert.equal(info.desc, 'go vet ./...')
    assert.equal(info.queuedCount, 1)
  }

  // 6e. OpenCode: explicit running status + per-tool started_at timestamps.
  {
    const ocEntries = [
      { seq: 1, rev: 1, id: 'oc-u1', role: 'user', ts: '2026-12-15T10:50:00Z', parts: [{ kind: 'text', text: 'patch' }] },
      {
        seq: 2,
        rev: 2,
        id: 'oc-a1',
        role: 'assistant',
        ts: '2026-12-15T10:50:01Z',
        parts: [
          { kind: 'tool', tool: { id: 'oc_pending', name: 'Read', detail: '/repo/sheet.png', done: false, running: false } },
          {
            kind: 'tool',
            tool: {
              id: 'oc_run_later',
              name: 'Bash',
              detail: 'python3 bench.py',
              done: false,
              running: true,
              started_at: '2026-12-15T10:50:05.000Z',
            },
          },
          {
            kind: 'tool',
            tool: {
              id: 'oc_run_earlier',
              name: 'Edit',
              detail: '/repo/calc.py',
              done: false,
              running: true,
              started_at: '2026-12-15T10:50:02.000Z',
            },
          },
        ],
      },
    ]
    const list = items(ocEntries, true, true)
    const work = list.find((it) => it.kind === 'work')
    assert.equal(work?.busy?.tool?.id, 'oc_run_earlier', 'OpenCode fixture: among running tools, earliest started_at wins')
    const info = resolveBar(list)
    assert.equal(info.activePart, underWay(work.steps), 'OpenCode fixture: underWay and running bar must pick same step')
    assert.equal(info.toolLabel, 'Edit')
    assert.equal(info.desc, '/repo/calc.py')
    assert.equal(info.queuedCount, 2)
  }

  // 7. Single-source-of-truth parity: underWay(work.steps) and resolveRunningBarInfo
  //    select the exact same step even when task-list maintenance calls are interleaved
  //    with unfinished tools or thinking blocks.
  {
    const mixedTaskEntries = [
      { seq: 1, rev: 1, id: 'p-u1', role: 'user', ts: '2026-12-15T11:00:00Z', parts: [{ kind: 'text', text: 'do work' }] },
      {
        seq: 2,
        rev: 2,
        id: 'p-a1',
        role: 'assistant',
        ts: '2026-12-15T11:00:01Z',
        parts: [
          { kind: 'tool', tool: { id: 'todo-1', name: 'TodoWrite', detail: 'update plan', done: false } },
          { kind: 'tool', tool: { id: 'bash-1', name: 'Bash', detail: 'make test', done: false } },
          { kind: 'tool', tool: { id: 'task-upd', name: 'TaskUpdate', detail: 'mark step 1', done: false } },
          { kind: 'tool', tool: { id: 'read-1', name: 'Read', detail: '/repo/out.log', done: false } },
        ],
      },
    ]
    const list = items(mixedTaskEntries, true, true)
    const work = list.find((it) => it.kind === 'work')
    assert.ok(work)
    const pickedByUnderWay = underWay(work.steps)
    const info = resolveBar(list)
    assert.equal(pickedByUnderWay?.tool?.id, 'bash-1', 'task-list calls must be ignored by underWay')
    assert.equal(info.activePart, pickedByUnderWay, 'underWay and running bar must pick the exact same step')
    assert.equal(info.queuedCount, 1, 'task-list calls must not inflate queuedCount')

    // Also verify parity when resolveRunningBarInfo falls back to selecting from work.steps
    // without pre-populated work.busy (simulating fallback path).
    const listWithoutBusy = list.map((it) => (it.kind === 'work' ? { ...it, busy: undefined } : it))
    const infoFallback = resolveBar(listWithoutBusy)
    assert.equal(infoFallback.activePart, pickedByUnderWay, 'running bar fallback must select the exact same step as underWay')
    assert.equal(infoFallback.queuedCount, 1)

    // Thinking followed by a task-list call: both must still resolve to thinking.
    const thinkAndTodo = [
      { seq: 1, rev: 1, id: 't-u1', role: 'user', ts: '2026-12-15T11:05:00Z', parts: [{ kind: 'text', text: 'plan' }] },
      {
        seq: 2,
        rev: 2,
        id: 't-a1',
        role: 'assistant',
        ts: '2026-12-15T11:05:01Z',
        parts: [
          { kind: 'thinking', text: 'Evaluating plan\nStep 1' },
          { kind: 'tool', tool: { id: 'tc-1', name: 'TaskCreate', detail: 'Add task', done: false } },
        ],
      },
    ]
    const thinkList = items(thinkAndTodo, true, true)
    const thinkWork = thinkList.find((it) => it.kind === 'work')
    assert.ok(thinkWork)
    const thinkBusy = underWay(thinkWork.steps)
    const thinkInfo = resolveBar(thinkList)
    assert.equal(thinkBusy?.kind, 'thinking')
    assert.equal(thinkInfo.activePart, thinkBusy, 'thinking + task call: underWay and running bar must agree')
    assert.equal(thinkInfo.queuedCount, 0)
  }

  console.log('test-runbar-active-step: PASS (all scenarios + 5 agent fixtures)')
}

await main()
