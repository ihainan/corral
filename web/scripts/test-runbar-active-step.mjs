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
  const workGroupUrl = loadTs('../src/terminal/workGroup.ts', {
    './activeStep': activeStepUrl,
  })
  const convoSearchUrl = loadTs('../src/terminal/convoSearch.ts', {
    './shellCard': shellCardUrl,
    './workGroup': workGroupUrl,
    './convoItems': convoItemsUrl,
  })

  const { items, underWay, partTime, getPartKey, category, verbOf, toolName, edits } = await import(convoItemsUrl)
  const {
    hasCompletedWorkContent,
    isPureLiveWorkItem,
    resolveRunningBarInfo,
    shouldSuppressInlineLiveWork,
  } = await import(runningBarUrl)
  const {
    collectVisibleWorkSteps,
    isDuplicateToolRecord,
    normalizeStepText,
    resolveWorkHeaderText,
    toolShownStorageKey,
  } = await import(workGroupUrl)
  const { selectActiveStep, waitKindOfTool } = await import(activeStepUrl)
  const { fieldsOf, search } = await import(convoSearchUrl)
  const { setLang, t } = await import(i18nUrl)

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
    // Round 4 #4: two explicitly running=true tools (Edit + Bash) and one pending Read ->
    // only the non-running Read is queued (queuedCount = 1, not 2!).
    assert.equal(info.queuedCount, 1)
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

  // ---------------------------------------------------------------------------
  // Round 3 helpers mirroring Conversation.tsx's Work / ToolRow formatting.
  // ---------------------------------------------------------------------------
  const clip = (s, n) => (s.length > n ? s.slice(0, n - 1) + '…' : s)
  const baseName = (p) => p.split('\n')[0].trim().replace(/\/+$/, '').split('/').pop() ?? ''
  const firstLine = (s) => {
    const l = s.split('\n').find((x) => x.trim()) ?? ''
    return l.length > 160 ? l.slice(0, 160) + '…' : l
  }
  const shortPath = (p) => {
    const parts = p.split('/').filter(Boolean)
    return parts.length > 3 ? '…/' + parts.slice(-3).join('/') : p
  }
  const thoughtTitle = (text) =>
    firstLine(text)
      .replace(/^\s*(?:Thinking\s*:?\s*)?/i, '')
      .replace(/^#{1,6}\s+/, '')
      .replace(/\*\*([^*]+)\*\*/g, '$1')
      .replace(/`([^`]+)`/g, '$1')
      .trim()
  const toolObject = (tl) => {
    const v = verbOf(tl.name)
    const d = firstLine(tl.detail ?? '')
    if (v === 'cmd' && tl.title) return { text: tl.title, code: false }
    if (v === 'cmd' && d) return { text: d.replace(/^cd\s+(?:"[^"]*"|'[^']*'|[^\s&;|]+)\s*&&\s*/, ''), code: true }
    if (tl.title) return { text: tl.title, code: false }
    if (v === 'read' || v === 'edit' || v === 'write') return { text: shortPath(d), code: true }
    return { text: d, code: false }
  }
  const countOf = (cat, n) => t(`convo.n.${cat}${n === 1 ? '1' : ''}`, { n })
  const saidOf = (cat, tools) => {
    const n = tools.length
    if (cat === 'edit') {
      const paths = [...new Set(tools.map((tl) => (tl.detail ?? '').split('\n')[0].trim()).filter(Boolean))]
      const names = paths.map(baseName)
      const files = paths.map((p, i) => (names.indexOf(names[i]) !== names.lastIndexOf(names[i]) ? p.split('/').slice(-2).join('/') : names[i]))
      if (!files.length) return countOf(cat, n)
      const two = files.slice(0, 2).join(t('convo.listSep'))
      return files.length > 2 ? t('convo.sum.editedMany', { files: two, n: files.length, m: files.length - 2 }) : t('convo.sum.edited', { files: two })
    }
    if (cat === 'cmd' && n === 1) {
      const o = toolObject(tools[0])
      return o.text ? (o.code ? t('convo.sum.ran', { s: clip(o.text, 40) }) : clip(o.text, 48)) : countOf(cat, n)
    }
    return countOf(cat, n)
  }
  const childTextsOf = (entry) => {
    if (entry.isTool && entry.tool) {
      const tl = entry.tool
      const v = verbOf(tl.name)
      const obj = toolObject(tl)
      const verbText = v ? t(`convo.v.${v}`) : toolName(tl.name)
      const told = v === 'cmd' && !!tl.title?.trim() && obj.text === tl.title
      const full = [verbText, obj.text].filter(Boolean).join(' ')
      return told ? [obj.text, full] : [full]
    }
    if (entry.isThinking) {
      const ttl = thoughtTitle(entry.step.text ?? '')
      return ttl ? [ttl, t('convo.thinking')] : [t('convo.thinking')]
    }
    if (entry.isNote) {
      return [entry.step.parts.map((p) => p.text ?? p.event?.text ?? '').join(' ').trim()].filter(Boolean)
    }
    return []
  }
  const evaluateWork = (work, { runbarShown, open }) => {
    const busy = work.busy
    const hideLiveInHead = runbarShown && work.live && work.moving && !!busy
    const showBusyInHead = !!busy && !hideLiveInHead
    const vis = collectVisibleWorkSteps(work.steps, {
      busy,
      showBusyInHead,
      live: work.live,
      moving: work.moving,
      partKeyOf: getPartKey,
    })
    const tools = vis.visibleSteps.flatMap((e) => (e.isTool && e.tool ? [e.tool] : []))
    const summaryTools = hideLiveInHead ? tools.filter((tl) => !!tl.done) : tools
    const thought = !summaryTools.length
      ? vis.visibleSteps.find((e) => e.isThinking && (!hideLiveInHead || !e.isBusy))?.step
      : undefined
    const childRowTexts = vis.bodySteps.flatMap(childTextsOf)
    const header = resolveWorkHeaderText({
      open,
      summaryTools,
      thoughtTitleText: thought ? thoughtTitle(thought.text ?? '') : undefined,
      thoughtCount: vis.bodySteps.filter((e) => e.isThinking).length,
      noteCount: vis.bodySteps.filter((e) => e.isNote).length,
      childRowTexts,
      fallbackHead: work.live && !hideLiveInHead ? t('convo.workingNow') : t('convo.steps'),
      categoryOf: category,
      saidOf,
      countOf,
      sep: t('convo.sep'),
      thinkingLabel: t('convo.thinking'),
      thinkingCountLabel: (n) => t(n === 1 ? 'convo.n.thinking1' : 'convo.n.thinking', { n }),
      noteCountLabel: (n) => t(n === 1 ? 'convo.n.text1' : 'convo.n.text', { n }),
      stepsLabel: t('convo.steps'),
    })
    return { vis, header, childRowTexts, showBusyInHead }
  }

  // 8. Round 3: solo determination based on visible steps (independent of turn liveness)
  //    and filtering of invisible/duplicate items.
  {
    // 8a. Live turn, 1 completed Bash step (exact user screenshot case: no next step yet) -> SOLO.
    const liveSingleDone = [
      { seq: 1, rev: 1, id: 'u1', role: 'user', ts: '2026-12-15T13:03:00Z', parts: [{ kind: 'text', text: 'rewrite' }] },
      {
        seq: 2,
        rev: 2,
        id: 'a1',
        role: 'assistant',
        ts: '2026-12-15T13:03:05Z',
        parts: [
          {
            kind: 'tool',
            tool: {
              id: 'call_rewrite',
              name: 'Bash',
              title: '重写第 2、3 章并更新章节引用（保留旧版备份）',
              detail: 'python3 scripts/rewrite.py',
              done: true,
              result: 'done',
            },
          },
        ],
      },
    ]
    const list = items(liveSingleDone, true, true)
    const work = list.find((it) => it.kind === 'work')
    assert.ok(work && work.live === true && work.busy === undefined)
    const { vis } = evaluateWork(work, { runbarShown: true, open: false })
    assert.ok(vis.solo, 'live turn with 1 completed tool must render solo without group header')
    assert.equal(vis.solo.tool?.id, 'call_rewrite')
    assert.equal(vis.solo.key, 'tool:call_rewrite', 'solo key must use stable tool ID, not array index')
    assert.equal(vis.soloStatus, null)

    // 8b. Invisible items (empty thinking, non-error TodoWrite, duplicate tool ID, empty note)
    //     never turn a single tool into a collapsible group.
    const noisySteps = [
      { kind: 'thinking', text: '   \n\t  ' },
      { kind: 'tool', tool: { id: 'todo_1', name: 'TodoWrite', detail: 'track', done: true } },
      { kind: 'tool', tool: { id: 'cmd_dup', name: 'Bash', title: 'Run checks', detail: 'npm test', done: false } },
      { kind: 'tool', tool: { id: 'cmd_dup', name: 'Bash', title: 'Run checks', detail: 'npm test', done: true, result: 'ok' } },
      { seq: 9, rev: 1, id: 'empty-note', role: 'note', parts: [{ kind: 'text', text: '   ' }] },
    ]
    const noisyVis = collectVisibleWorkSteps(noisySteps, {
      busy: undefined,
      showBusyInHead: false,
      live: true,
      moving: true,
    })
    assert.equal(noisyVis.visibleSteps.length, 1, 'empty thinking + task call + duplicate record + empty note collapse to 1 visible step')
    assert.ok(noisyVis.solo, 'noisy single tool must render solo')
    assert.equal(noisyVis.solo.tool?.done, true, 'merged duplicate tool retains done=true')
    assert.equal(noisyVis.solo.tool?.result, 'ok', 'merged duplicate tool retains result')

    // hasCompletedWorkContent ignores completed non-error task-list calls.
    const onlyTodoLive = {
      kind: 'work',
      key: 'g2.0',
      live: true,
      moving: true,
      busy: { kind: 'tool', tool: { id: 'b1', name: 'Bash', detail: 'sleep 10', done: false } },
      steps: [
        { kind: 'tool', tool: { id: 'todo_done', name: 'TodoWrite', detail: 'plan', done: true } },
        { kind: 'tool', tool: { id: 'b1', name: 'Bash', detail: 'sleep 10', done: false } },
      ],
    }
    assert.equal(hasCompletedWorkContent(onlyTodoLive), false, 'completed TodoWrite must not count as visible completed work')

    // Counter-test: Codex multi-file apply_patch split sharing tool.id across distinct file paths
    // MUST remain 2 distinct visible rows with unique stable keys.
    const splitSteps = [
      { kind: 'tool', tool: { id: 'patch_1', call_group: 'patch_1', name: 'Edit', detail: 'src/a.ts', done: true } },
      { kind: 'tool', tool: { id: 'patch_1', call_group: 'patch_1', name: 'Edit', detail: 'src/b.ts', done: true } },
    ]
    const splitVis = collectVisibleWorkSteps(splitSteps, {
      busy: undefined,
      showBusyInHead: false,
      live: false,
      moving: false,
    })
    assert.equal(splitVis.visibleSteps.length, 2, 'multi-file patch splits with distinct paths must stay 2 rows')
    assert.equal(splitVis.solo, null)
    assert.notEqual(splitVis.visibleSteps[0].key, splitVis.visibleSteps[1].key, 'split rows must have distinct stable keys')

    // 8c. Single waiting-for-approval tool -> solo with soloStatus = 'waiting';
    //     single running tool without runbar -> solo with soloStatus = 'running';
    //     single failed / rejected / edit / read -> solo with status preserved.
    const waitEntries = [
      { seq: 1, rev: 1, id: 'u1', role: 'user', ts: '2026-12-15T13:10:00Z', parts: [{ kind: 'text', text: 'deploy' }] },
      {
        seq: 2,
        rev: 2,
        id: 'a1',
        role: 'assistant',
        ts: '2026-12-15T13:10:01Z',
        parts: [{ kind: 'tool', tool: { id: 'w1', name: 'Bash', detail: 'rm -rf build && ./deploy.sh', done: false } }],
      },
    ]
    const waitWork = items(waitEntries, true, false).find((it) => it.kind === 'work')
    const waitEval = evaluateWork(waitWork, { runbarShown: false, open: false })
    assert.ok(waitEval.vis.solo, 'single waiting-for-approval tool renders solo')
    assert.equal(waitEval.vis.soloStatus, 'waiting')

    const runNoBarWork = items(waitEntries, true, true).find((it) => it.kind === 'work')
    const runNoBarEval = evaluateWork(runNoBarWork, { runbarShown: false, open: false })
    assert.ok(runNoBarEval.vis.solo, 'single running tool without runbar renders solo')
    assert.equal(runNoBarEval.vis.soloStatus, 'running')

    for (const singleTool of [
      { id: 'ed1', name: 'Edit', detail: 'README.md', done: true, add: 5, del: 2 },
      { id: 'rd1', name: 'Read', detail: 'docs/spec.md', done: true },
      { id: 'fl1', name: 'Bash', detail: 'pytest', done: true, error: true, result: 'Exit code 1\nfailed' },
      { id: 'rj1', name: 'Bash', detail: 'rm -rf /', done: true, error: true, rejected: true },
    ]) {
      const w = items(
        [
          { seq: 1, rev: 1, id: 'u1', role: 'user', parts: [{ kind: 'text', text: 'go' }] },
          { seq: 2, rev: 2, id: 'a1', role: 'assistant', parts: [{ kind: 'tool', tool: singleTool }] },
        ],
        true,
        true,
      ).find((it) => it.kind === 'work')
      const ev = evaluateWork(w, { runbarShown: true, open: false })
      assert.ok(ev.vis.solo && ev.vis.solo.tool?.id === singleTool.id, `single ${singleTool.name} must render solo`)
    }
  }

  // 9. Round 3: All 7 categories + thinking + note + live 2-step (runbar shown):
  //    collapsed wording preserved, expanded header NEVER duplicates any child row.
  for (const lang of ['zh-CN', 'en']) {
    setLang(lang)
    const cases = [
      {
        label: 'titled cmd + thinking',
        steps: [
          { kind: 'tool', tool: { id: 'c1', name: 'Bash', title: '重写第 2、3 章并更新章节引用（保留旧版备份）', detail: 'python3 rewrite.py', done: true } },
          { kind: 'thinking', text: 'Checking cross-references next' },
        ],
        expectCollapsed: '重写第 2、3 章并更新章节引用（保留旧版备份）',
        expectExpanded: lang === 'zh-CN' ? '1 条命令' : '1 command',
      },
      {
        label: 'raw cmd + running step (runbar shown)',
        live: true,
        moving: true,
        steps: [
          { kind: 'tool', tool: { id: 'c1', name: 'Bash', detail: 'git status --short', done: true } },
          { kind: 'tool', tool: { id: 'c2', name: 'Read', detail: '/repo/sheet.png', done: false } },
        ],
        expectCollapsed: lang === 'zh-CN' ? '运行 git status --short' : 'ran git status --short',
        expectExpanded: lang === 'zh-CN' ? '1 条命令' : '1 command',
      },
      {
        label: 'single edit + thinking',
        steps: [
          { kind: 'tool', tool: { id: 'e1', name: 'Edit', detail: 'app.ts', done: true, add: 3, del: 1 } },
          { kind: 'thinking', text: 'Now verifying build' },
        ],
        expectCollapsed: lang === 'zh-CN' ? '改了 app.ts' : 'edited app.ts',
        expectExpanded: lang === 'zh-CN' ? '1 处修改' : '1 edit',
      },
      {
        label: 'two edits to different files',
        steps: [
          { kind: 'tool', tool: { id: 'e1', name: 'Edit', detail: 'a.ts', done: true, add: 1, del: 0 } },
          { kind: 'tool', tool: { id: 'e2', name: 'Edit', detail: 'b.ts', done: true, add: 2, del: 0 } },
        ],
        expectCollapsed: lang === 'zh-CN' ? '改了 a.ts、b.ts' : 'edited a.ts, b.ts',
        expectExpanded: lang === 'zh-CN' ? '改了 a.ts、b.ts' : 'edited a.ts, b.ts',
      },
      {
        label: 'single read + thinking',
        steps: [
          { kind: 'tool', tool: { id: 'r1', name: 'Read', detail: 'README.md', done: true } },
          { kind: 'thinking', text: 'Summarizing README' },
        ],
        expectCollapsed: lang === 'zh-CN' ? '读取 1 个文件' : 'read 1 file',
        expectExpanded: lang === 'zh-CN' ? '读取 1 个文件' : 'read 1 file',
      },
      {
        label: 'single search + thinking',
        steps: [
          { kind: 'tool', tool: { id: 's1', name: 'Grep', detail: 'resolveWorkHeaderText', done: true } },
          { kind: 'thinking', text: 'Found callers' },
        ],
        expectCollapsed: lang === 'zh-CN' ? '1 次搜索' : '1 search',
        expectExpanded: lang === 'zh-CN' ? '1 次搜索' : '1 search',
      },
      {
        label: 'single web + thinking',
        steps: [
          { kind: 'tool', tool: { id: 'w1', name: 'WebFetch', detail: 'https://example.com', done: true } },
          { kind: 'thinking', text: 'Reading page' },
        ],
        expectCollapsed: lang === 'zh-CN' ? '打开 1 个网页' : '1 page fetched',
        expectExpanded: lang === 'zh-CN' ? '打开 1 个网页' : '1 page fetched',
      },
      {
        label: 'single agent + thinking',
        steps: [
          { kind: 'tool', tool: { id: 'ag1', name: 'Agent', title: 'Audit tests', done: true } },
          { kind: 'thinking', text: 'Reviewing subagent output' },
        ],
        expectCollapsed: lang === 'zh-CN' ? '1 个子智能体' : '1 subagent',
        expectExpanded: lang === 'zh-CN' ? '1 个子智能体' : '1 subagent',
      },
      {
        label: 'single other + thinking',
        steps: [
          { kind: 'tool', tool: { id: 'ot1', name: 'Skill', detail: 'release-check', done: true } },
          { kind: 'thinking', text: 'Applying skill' },
        ],
        expectCollapsed: lang === 'zh-CN' ? '其他 1 步' : '1 other step',
        expectExpanded: lang === 'zh-CN' ? '其他 1 步' : '1 other step',
      },
      {
        label: 'thinking-only group',
        steps: [{ kind: 'thinking', text: 'Comparing strategies\nOption A vs B' }],
        expectCollapsed: 'Comparing strategies',
        expectExpanded: lang === 'zh-CN' ? '1 段思考' : '1 thought',
      },
      {
        label: 'single cmd + inline note',
        steps: [
          { kind: 'tool', tool: { id: 'cn1', name: 'Bash', title: 'Run smoke test', detail: './smoke.sh', done: true } },
          { seq: 5, rev: 1, id: 'n1', role: 'note', parts: [{ kind: 'text', text: 'Context compacted' }] },
        ],
        expectCollapsed: 'Run smoke test',
        expectExpanded: lang === 'zh-CN' ? '1 条命令' : '1 command',
      },
    ]

    for (const tc of cases) {
      const work = {
        kind: 'work',
        key: 'g1.0',
        live: !!tc.live,
        moving: !!tc.moving,
        busy: tc.live ? underWay(tc.steps) : undefined,
        steps: tc.steps,
      }
      const collapsed = evaluateWork(work, { runbarShown: true, open: false })
      assert.equal(collapsed.vis.solo, null, `${lang}/${tc.label}: must stay a group`)
      assert.equal(collapsed.header.text, tc.expectCollapsed, `${lang}/${tc.label}: collapsed header mismatch`)

      const expanded = evaluateWork(work, { runbarShown: true, open: true })
      assert.equal(expanded.header.text, tc.expectExpanded, `${lang}/${tc.label}: expanded header mismatch`)
      const normHead = normalizeStepText(expanded.header.text)
      for (const rowText of expanded.childRowTexts) {
        assert.notEqual(
          normHead,
          normalizeStepText(rowText),
          `${lang}/${tc.label}: expanded header "${expanded.header.text}" must never equal child row "${rowText}"`,
        )
      }
    }
  }

  // 10. Universal invariant across all 5 agent fixtures (Claude, Codex, Devin, Agy, OpenCode)
  //     in both zh-CN and en: for every expanded group, header text !== any child row text.
  {
    const agentFixtures = {
      claude: [
        { seq: 1, rev: 1, id: 'u1', role: 'user', ts: '2026-12-15T13:00:00Z', parts: [{ kind: 'text', text: 'claude task' }] },
        {
          seq: 2,
          rev: 2,
          id: 'a1',
          role: 'assistant',
          ts: '2026-12-15T13:00:02Z',
          parts: [
            { kind: 'thinking', text: 'Checking docs first' },
            { kind: 'tool', tool: { id: 'toolu_1', name: 'Bash', title: '重写第 2、3 章', detail: 'python3 rewrite.py', done: true } },
          ],
        },
        { seq: 3, rev: 3, id: 'a2', role: 'assistant', ts: '2026-12-15T13:00:05Z', parts: [{ kind: 'text', text: 'Next editing README.' }] },
        {
          seq: 4,
          rev: 4,
          id: 'a3',
          role: 'assistant',
          ts: '2026-12-15T13:00:08Z',
          parts: [
            { kind: 'tool', tool: { id: 'toolu_2', name: 'Edit', detail: 'README.md', done: true, add: 4, del: 1 } },
            { kind: 'tool', tool: { id: 'toolu_3', name: 'Read', detail: 'sheet.png', done: false } },
          ],
        },
      ],
      codex: [
        { seq: 1, rev: 1, id: 'u1', role: 'user', ts: '2026-12-15T13:05:00Z', parts: [{ kind: 'text', text: 'codex task' }] },
        {
          seq: 2,
          rev: 2,
          id: 'a1',
          role: 'assistant',
          ts: '2026-12-15T13:05:01Z',
          parts: [
            { kind: 'thinking', text: 'Running cargo check' },
            { kind: 'tool', tool: { id: 'cx_1', name: 'Bash', detail: 'cargo check', done: true } },
          ],
        },
        { seq: 3, rev: 3, id: 'a2', role: 'assistant', ts: '2026-12-15T13:05:04Z', parts: [{ kind: 'text', text: 'Patching files.' }] },
        {
          seq: 4,
          rev: 4,
          id: 'a3',
          role: 'assistant',
          ts: '2026-12-15T13:05:06Z',
          parts: [
            { kind: 'tool', tool: { id: 'cx_patch', call_group: 'cx_patch', name: 'Edit', detail: 'lib.rs', done: true, add: 10, del: 2 } },
            { kind: 'tool', tool: { id: 'cx_patch', call_group: 'cx_patch', name: 'Edit', detail: 'main.rs', done: true, add: 1, del: 1 } },
          ],
        },
      ],
      devin: [
        { seq: 1, rev: 1, id: 'u1', role: 'user', ts: '2026-12-15T13:10:00Z', parts: [{ kind: 'text', text: 'devin task' }] },
        {
          seq: 2,
          rev: 2,
          id: 'a1',
          role: 'assistant',
          ts: '2026-12-15T13:10:01Z',
          parts: [
            { kind: 'tool', tool: { id: 'dv_1', name: 'Edit', detail: 'index.ts', done: true, add: 2, del: 1 } },
            { kind: 'thinking', text: 'Validating lint next' },
          ],
        },
      ],
      agy: [
        { seq: 1, rev: 1, id: 'u1', role: 'user', ts: '2026-12-15T13:15:00Z', parts: [{ kind: 'text', text: 'agy task' }] },
        {
          seq: 2,
          rev: 2,
          id: 'a1',
          role: 'assistant',
          ts: '2026-12-15T13:15:02Z',
          parts: [
            { kind: 'thinking', text: 'Planning verification steps' },
          ],
        },
        { seq: 3, rev: 3, id: 'a2', role: 'assistant', ts: '2026-12-15T13:15:03Z', parts: [{ kind: 'text', text: 'Running vet.' }] },
        {
          seq: 4,
          rev: 4,
          id: 'a3',
          role: 'assistant',
          ts: '2026-12-15T13:15:05Z',
          parts: [
            { kind: 'tool', tool: { id: 'agy_1', name: 'Bash', detail: 'go vet ./...', done: true } },
            { kind: 'tool', tool: { id: 'agy_2', name: 'Read', detail: 'spec.md', done: false } },
          ],
        },
      ],
      opencode: [
        { seq: 1, rev: 1, id: 'u1', role: 'user', ts: '2026-12-15T13:20:00Z', parts: [{ kind: 'text', text: 'opencode task' }] },
        {
          seq: 2,
          rev: 2,
          id: 'a1',
          role: 'assistant',
          ts: '2026-12-15T13:20:02Z',
          parts: [
            { kind: 'tool', tool: { id: 'oc_1', name: 'Edit', detail: 'calc.py', done: true, add: 8, del: 3 } },
            { kind: 'tool', tool: { id: 'oc_2', name: 'Bash', detail: 'pytest -q', done: false, running: true, started_at: '2026-12-15T13:20:03Z' } },
          ],
        },
      ],
    }

    for (const lang of ['zh-CN', 'en']) {
      setLang(lang)
      for (const [agent, entries] of Object.entries(agentFixtures)) {
        for (const runbarShown of [true, false]) {
          const list = items(entries, true, true)
          for (const it of list) {
            if (it.kind !== 'work') continue
            const ev = evaluateWork(it, { runbarShown, open: true })
            if (ev.vis.solo || ev.vis.bodySteps.length === 0 || ev.showBusyInHead) continue
            const normHead = normalizeStepText(ev.header.text)
            for (const rowText of ev.childRowTexts) {
              assert.notEqual(
                normHead,
                normalizeStepText(rowText),
                `[${agent}/${lang}/runbar=${runbarShown}] expanded header "${ev.header.text}" must never equal child row "${rowText}"`,
              )
            }
          }
        }
      }
    }
  }

  // ===========================================================================
  // Round 4 regression tests (all 10 review findings — written failing first!)
  // ===========================================================================

  // R4-1: Deduplication must NEVER drop distinct content (Codex same-id multiple
  // apply_patch on same file, different patches/old/new, or any call_group set).
  {
    const sameFileTwice = [
      {
        kind: 'tool',
        tool: {
          id: 'code_1',
          name: 'Edit',
          detail: 'a.go',
          done: true,
          add: 1,
          del: 0,
          patch: [{ old_start: 1, new_start: 1, lines: ['+line1'] }],
        },
      },
      {
        kind: 'tool',
        tool: {
          id: 'code_1',
          name: 'Edit',
          detail: 'a.go',
          done: true,
          add: 1,
          del: 0,
          patch: [{ old_start: 10, new_start: 11, lines: ['+line2'] }],
        },
      },
    ]
    assert.equal(isDuplicateToolRecord(sameFileTwice[0].tool, sameFileTwice[1].tool), false, 'R4-1: distinct patches on same file & id must never merge')
    const vis = collectVisibleWorkSteps(sameFileTwice, { busy: undefined, showBusyInHead: false, live: false, moving: false })
    assert.equal(vis.visibleSteps.length, 2, 'R4-1: both apply_patch calls on a.go must remain visible')
    const sumAdd = vis.visibleSteps.reduce((acc, e) => acc + (e.tool?.add ?? 0), 0)
    const turnEd = edits(sameFileTwice)
    assert.equal(sumAdd, turnEd.add, 'R4-1: visible step +add total must equal turn edits summary (+2)')

    // Two calls with non-empty call_group must never be merged even if detail matches.
    const groupedTwice = [
      { kind: 'tool', tool: { id: 'cg_id', call_group: 'patch#0', name: 'Edit', detail: 'a.go', done: true, add: 1, del: 0 } },
      { kind: 'tool', tool: { id: 'cg_id', call_group: 'patch#1', name: 'Edit', detail: 'a.go', done: true, add: 1, del: 0 } },
    ]
    assert.equal(isDuplicateToolRecord(groupedTwice[0].tool, groupedTwice[1].tool), false, 'R4-1: tools with call_group must never merge')
    const visGrouped = collectVisibleWorkSteps(groupedTwice, { busy: undefined, showBusyInHead: false, live: false, moving: false })
    assert.equal(visGrouped.visibleSteps.length, 2, 'R4-1: grouped edits must stay separate')

    // Two completed calls with same id/name/detail but different old/new must NOT merge.
    const diffOldNew = [
      { kind: 'tool', tool: { id: 'ed_1', name: 'Edit', detail: 'a.go', done: true, old: 'foo', new: 'bar', add: 1, del: 1 } },
      { kind: 'tool', tool: { id: 'ed_1', name: 'Edit', detail: 'a.go', done: true, old: 'baz', new: 'qux', add: 1, del: 1 } },
    ]
    assert.equal(isDuplicateToolRecord(diffOldNew[0].tool, diffOldNew[1].tool), false, 'R4-1: different old/new must not merge')
  }

  // R4-2: Waiting for answer/approval selects the exact same tool as backend across all 5 agents
  //       (cross-validated via internal/convo/testdata/waiting-step-cases.json).
  {
    const fxPath = fileURLToPath(new URL('../../internal/convo/testdata/waiting-step-cases.json', import.meta.url))
    const fx = JSON.parse(readFileSync(fxPath, 'utf8'))
    for (const tc of fx.cases) {
      const list = items(tc.entries, true, false, { agent: tc.agent, waitingToolName: tc.waiting_tool_name })
      const work = list.find((it) => it.kind === 'work')
      assert.ok(work, `R4-2/${tc.name}: expected live waiting work item`)
      assert.equal(work.busy?.tool?.id, tc.expect_id, `R4-2/${tc.name}: work.busy must point to ${tc.expect_id}`)
      assert.equal(work.busy?.tool?.name, tc.expect_name, `R4-2/${tc.name}: work.busy name mismatch`)
      assert.equal(waitKindOfTool(work.busy?.tool), tc.expect_wait_kind, `R4-2/${tc.name}: waitKind mismatch`)
      const picked = selectActiveStep(work.steps, {
        waiting: true,
        agent: tc.agent,
        waitingToolName: tc.waiting_tool_name,
      })
      assert.equal(picked.busy?.tool?.id, tc.expect_id, `R4-2/${tc.name}: selectActiveStep(waiting) must match`)
    }
  }

  // R4-4 & R4-5: Queued count excludes explicitly running tools, collapses multi-file call_group,
  //              excludes parallel subagents, and exposes runningParts vs queuedParts matching queuedCount.
  {
    // Two explicitly running tools (0 pending) -> queuedCount = 0, both in runningParts.
    const twoRunning = [
      { kind: 'tool', tool: { id: 'r1', name: 'Bash', detail: 'make a', done: false, running: true, started_at: '2026-12-15T12:00:01Z' } },
      { kind: 'tool', tool: { id: 'r2', name: 'Edit', detail: 'b.go', done: false, running: true, started_at: '2026-12-15T12:00:02Z' } },
    ]
    const res2Run = selectActiveStep(twoRunning)
    assert.equal(res2Run.busy?.tool?.id, 'r1')
    assert.equal(res2Run.queuedCount, 0, 'R4-4: two running=true tools must have queuedCount=0')
    assert.equal(res2Run.runningParts.has(twoRunning[0]), true, 'R4-5: r1 must be in runningParts')
    assert.equal(res2Run.runningParts.has(twoRunning[1]), true, 'R4-5: r2 must be in runningParts')
    assert.equal(res2Run.queuedParts.size, 0, 'R4-5: queuedParts must be empty')

    // Multi-file apply_patch (20 files sharing one call_group) -> queuedCount = 0.
    const twentyFilePatch = Array.from({ length: 20 }, (_, idx) => ({
      kind: 'tool',
      tool: { id: `patch#${idx}`, call_group: 'patch_grp_1', name: 'Edit', detail: `f${idx}.go`, done: false },
    }))
    const resPatch = selectActiveStep(twentyFilePatch)
    assert.equal(resPatch.queuedCount, 0, 'R4-4: 20-file patch sharing call_group must have queuedCount=0')
    assert.equal(resPatch.queuedParts.size, 0, 'R4-5: all files in active call_group are running, not queued')

    // Running Bash + queued 2-file patch (call_group='p2') + parallel subagent -> queuedCount = 1!
    const mixedRun = [
      { kind: 'tool', tool: { id: 'b1', name: 'Bash', detail: 'go test', done: false, running: true } },
      { kind: 'tool', tool: { id: 'sub1', name: 'Agent', title: 'Audit', done: false } },
      { kind: 'tool', tool: { id: 'p2#0', call_group: 'p2', name: 'Edit', detail: 'x.go', done: false } },
      { kind: 'tool', tool: { id: 'p2#1', call_group: 'p2', name: 'Edit', detail: 'y.go', done: false } },
    ]
    const resMixed = selectActiveStep(mixedRun)
    assert.equal(resMixed.busy?.tool?.id, 'b1')
    assert.equal(resMixed.queuedCount, 1, 'R4-4: queued 2-file patch counts as 1 logical queued call; parallel subagent excluded')
    assert.equal(resMixed.runningParts.has(mixedRun[0]), true)
    assert.equal(resMixed.runningParts.has(mixedRun[1]), true, 'R4-5: parallel subagent is running, not queued')
    assert.equal(resMixed.queuedParts.has(mixedRun[2]), true)
    assert.equal(resMixed.queuedParts.has(mixedRun[3]), true)
  }

  // R4-6: Same-ID multi-file search hits carry the exact unique stepKey matching collectVisibleWorkSteps.
  {
    const multiFileEntries = [
      { seq: 1, rev: 1, id: 'u1', role: 'user', parts: [{ kind: 'text', text: 'patch two files' }] },
      {
        seq: 2,
        rev: 2,
        id: 'a1',
        role: 'assistant',
        parts: [
          { kind: 'tool', tool: { id: 'cx', call_group: 'cx', name: 'Edit', detail: 'first.go', done: true } },
          { kind: 'tool', tool: { id: 'cx', call_group: 'cx', name: 'Edit', detail: 'second.go', done: true } },
        ],
      },
    ]
    const list = items(multiFileEntries, false, false)
    const work = list.find((it) => it.kind === 'work')
    const vis = collectVisibleWorkSteps(work.steps, { busy: undefined, showBusyInHead: false, live: false, moving: false, partKeyOf: getPartKey })
    assert.equal(vis.visibleSteps.length, 2)
    assert.notEqual(vis.visibleSteps[0].key, vis.visibleSteps[1].key)

    let foundHits = []
    search(list, 'second.go', (hits) => {
      foundHits = hits
    })
    assert.equal(foundHits.length, 1, 'R4-6: search for second.go must find 1 hit')
    assert.equal(
      foundHits[0].stepKey,
      vis.visibleSteps[1].key,
      `R4-6: hit.stepKey (${foundHits[0].stepKey}) must equal second file's unique key (${vis.visibleSteps[1].key})`,
    )
    assert.notEqual(foundHits[0].stepKey, vis.visibleSteps[0].key, 'R4-6: second file hit must not collide with first file key')
  }

  // R4-9: Missing tool.id storage keys are scoped by conversation so they never leak across sessions.
  {
    const keyA = toolShownStorageKey('sess-a:w1:p1', 'tool-part:2.0', false)
    const keyB = toolShownStorageKey('sess-b:w1:p1', 'tool-part:2.0', false)
    assert.ok(keyA && keyB, 'R4-9: scoped missing-id tool gets a persisted storage key')
    assert.notEqual(keyA, keyB, 'R4-9: missing-id tools at same seq.part in two sessions must get distinct storage keys')
    assert.equal(toolShownStorageKey('', 'tool-part:2.0', false), '', 'R4-9: unscoped missing-id tool must not write to shared map')
  }

  console.log('test-runbar-active-step: PASS (all scenarios + 5 agent fixtures + Round 3 & Round 4 invariants)')
}

await main()
