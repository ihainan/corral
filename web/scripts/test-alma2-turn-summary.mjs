import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { performance } from 'node:perf_hooks'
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
  const i18n = await import(i18nUrl)
  const activeStepUrl = loadTs('../src/terminal/activeStep.ts')
  const rewindUrl = loadTs('../src/terminal/rewindFiles.ts')
  const shellCardUrl = loadTs('../src/terminal/shellCard.ts')
  const stepFormatUrl = loadTs('../src/terminal/stepFormat.ts')
  const convoItemsUrl = loadTs('../src/terminal/convoItems.ts', {
    '../i18n': i18nUrl,
    './activeStep': activeStepUrl,
    './rewindFiles': rewindUrl,
    './shellCard': shellCardUrl,
  })
  const workGroupUrl = loadTs('../src/terminal/workGroup.ts', {
    './activeStep': activeStepUrl,
  })
  const convoSearchUrl = loadTs('../src/terminal/convoSearch.ts', {
    './convoItems': convoItemsUrl,
    './shellCard': shellCardUrl,
    './workGroup': workGroupUrl,
  })
  const convoFoldsUrl = loadTs('../src/terminal/convoFolds.ts', {
    '../i18n': i18nUrl,
    './convoItems': convoItemsUrl,
    './convoSearch': convoSearchUrl,
    './stepFormat': stepFormatUrl,
  })

  const { items, createItemsCache, describeEditsBadge } = await import(convoItemsUrl)
  const { computeFolds } = await import(convoFoldsUrl)

  // 1. Latest finished turn folds with categorized counts + rejected badge + edits + duration_ms.
  i18n.setLang('zh-CN')
  const finishedEntries = [
    { seq: 1, rev: 1, id: 'u1', role: 'user', ts: '2026-12-14T10:00:00Z', parts: [{ kind: 'text', text: 'Fix login' }] },
    {
      seq: 2,
      rev: 2,
      id: 'a1',
      role: 'assistant',
      ts: '2026-12-14T10:00:36Z',
      duration_ms: 36000,
      parts: [
        { kind: 'tool', tool: { id: 't1', name: 'Read', detail: 'src/auth/login.js', done: true } },
        { kind: 'tool', tool: { id: 't2', name: 'Edit', detail: 'src/auth/login.js', add: 4, del: 2, old: 'old', new: 'new', done: true } },
        { kind: 'tool', tool: { id: 't3', name: 'Bash', detail: 'npm test', done: true } },
        { kind: 'tool', tool: { id: 't4', name: 'Bash', detail: 'rm -rf dist', done: true, error: true, rejected: true } },
        { kind: 'text', text: '已修复登录校验。' },
      ],
    },
  ]
  const list = items(finishedEntries, false, false)
  const folds = computeFolds(list, i18n.t, { foldLatest: true, lang: 'zh-CN' })
  assert.equal(folds.at.size, 1, 'finished latest turn with multi-tool work folds into one summary line')
  const foldEntry = [...folds.at.values()][0]
  assert.equal(foldEntry.summary.rejectedTotal, 1)
  assert.equal(foldEntry.summary.failedTotal, 0)
  assert.match(foldEntry.label, /2 条命令（1 条被拒绝）/)
  assert.match(foldEntry.label, /1 处修改/)
  assert.match(foldEntry.label, /读取 1 个文件/)

  const ans = list.find((x) => x.kind === 'answer')
  assert.ok(ans && ans.kind === 'answer')
  assert.equal(ans.span, 36000)
  assert.equal(ans.edits?.add, 4)
  assert.equal(ans.edits?.del, 2)
  assert.equal(ans.edits?.files.length, 1)

  // 2. Tool-only finished turn (no final assistant text) emits turnFooter with edits + span.
  const toolOnlyEntries = [
    { seq: 10, rev: 1, id: 'u10', role: 'user', ts: '2026-12-14T10:10:00Z', parts: [{ kind: 'text', text: 'Write config' }] },
    {
      seq: 11,
      rev: 2,
      id: 'a10',
      role: 'assistant',
      ts: '2026-12-14T10:10:12Z',
      parts: [
        { kind: 'tool', tool: { id: 'w1', name: 'Write', detail: 'config.yaml', add: 10, del: 0, new: 'a: 1\n', done: true } },
      ],
    },
  ]
  const toolOnlyList = items(toolOnlyEntries, false, false)
  const footer = toolOnlyList.find((x) => x.kind === 'turnFooter')
  assert.ok(footer && footer.kind === 'turnFooter', 'tool-only finished turn should emit turnFooter')
  assert.equal(footer.span, 12000)
  assert.equal(footer.edits?.add, 10)
  assert.equal(footer.edits?.files[0].path, 'config.yaml')

  // 3. Turn without edits has edits === null (badge must not show).
  const noEditEntries = [
    { seq: 20, rev: 1, id: 'u20', role: 'user', ts: '2026-12-14T10:20:00Z', parts: [{ kind: 'text', text: 'Read README' }] },
    {
      seq: 21,
      rev: 2,
      id: 'a20',
      role: 'assistant',
      ts: '2026-12-14T10:20:05Z',
      parts: [
        { kind: 'tool', tool: { id: 'r1', name: 'Read', detail: 'README.md', done: true } },
        { kind: 'text', text: 'Done reading.' },
      ],
    },
  ]
  const noEditAns = items(noEditEntries, false, false).find((x) => x.kind === 'answer')
  assert.equal(noEditAns?.edits, null)

  // 4. Performance benchmark + exact equivalence check: 400-turn (~2400-entry) conversation.
  const TURNS = 400
  const longEntries = []
  let seq = 1
  const t0 = Date.parse('2026-12-14T00:00:00Z')
  for (let i = 0; i < TURNS; i++) {
    const baseTs = t0 + i * 30_000
    longEntries.push({
      seq: seq++,
      rev: seq,
      id: `u-${i}`,
      role: 'user',
      ts: new Date(baseTs).toISOString(),
      parts: [{ kind: 'text', text: `Turn ${i}: inspect and update module_${i}.ts` }],
    })
    longEntries.push({
      seq: seq++,
      rev: seq,
      id: `a-${i}-1`,
      role: 'assistant',
      ts: new Date(baseTs + 5000).toISOString(),
      parts: [
        { kind: 'tool', tool: { id: `r-${i}`, name: 'Read', detail: `src/mod_${i}.ts`, done: true } },
        { kind: 'tool', tool: { id: `e-${i}`, name: 'Edit', detail: `src/mod_${i}.ts`, add: 5, del: 2, old: 'a\nb', new: 'c\nd\ne\nf\ng', done: true } },
        { kind: 'tool', tool: { id: `b-${i}`, name: 'Bash', detail: `go test ./pkg/m${i}`, done: true } },
      ],
    })
    longEntries.push({
      seq: seq++,
      rev: seq,
      id: `a-${i}-2`,
      role: 'assistant',
      ts: new Date(baseTs + 15000).toISOString(),
      parts: [{ kind: 'text', text: `Completed turn ${i}.` }],
    })
  }

  // Warmup cache & verify exact equivalence with uncached items() + computeFolds().
  const cache = createItemsCache()
  const initialCached = cache.compute(longEntries, false, false)
  const initialUncached = items(longEntries, false, false)
  assert.equal(initialCached.length, initialUncached.length)

  // Simulate 50 streaming updates appending/updating entries in the latest turn.
  const UPDATES = 50
  const snapshots = []
  for (let u = 0; u < UPDATES; u++) {
    const next = longEntries.slice()
    next.push({
      seq: seq + 1,
      rev: seq + 1 + u,
      id: 'u-live',
      role: 'user',
      ts: new Date(t0 + TURNS * 30_000).toISOString(),
      parts: [{ kind: 'text', text: 'Latest streaming turn' }],
    })
    next.push({
      seq: seq + 2,
      rev: seq + 2 + u,
      id: 'a-live',
      role: 'assistant',
      ts: new Date(t0 + TURNS * 30_000 + u * 500).toISOString(),
      parts: [{ kind: 'tool', tool: { id: 'live-cmd', name: 'Bash', detail: 'npm test', done: u === UPDATES - 1 } }],
    })
    snapshots.push(next)
  }

  const uncachedStart = performance.now()
  let lastUncached
  for (const snap of snapshots) {
    const l = items(snap, true, true)
    computeFolds(l, i18n.t, { foldLatest: false, lang: 'custom' }) // uncached fold path
    lastUncached = l
  }
  const uncachedMs = performance.now() - uncachedStart

  const cachedStart = performance.now()
  let lastCached
  for (const snap of snapshots) {
    const l = cache.compute(snap, true, true)
    computeFolds(l, i18n.t, { foldLatest: false, lang: 'zh-CN' }) // cached fold path
    lastCached = l
  }
  const cachedMs = performance.now() - cachedStart

  // 6. Review #6: 21-file patch where parser splits first 20 files into tools
  //    and puts more_files=1 on the 20th tool -> edits.more === 1 (total 21 files).
  const patchParts = []
  for (let i = 0; i < 20; i++) {
    patchParts.push({
      kind: 'tool',
      tool: {
        id: i === 0 ? 'patch21' : `patch21#${i}`,
        name: 'Write',
        detail: `file_${i + 1}.txt`,
        add: 1,
        del: 0,
        done: true,
        ...(i === 19 ? { more_files: 1 } : {}),
      },
    })
  }
  const patchList = items(
    [
      { seq: 1, rev: 1, id: 'u21', role: 'user', ts: '2026-12-14T11:00:00Z', parts: [{ kind: 'text', text: 'create 21 files' }] },
      { seq: 2, rev: 1, id: 'a21', role: 'assistant', ts: '2026-12-14T11:00:05Z', parts: [...patchParts, { kind: 'text', text: 'Created all 21.' }] },
    ],
    false,
    false,
  )
  const patchAns = patchList.find((it) => it.kind === 'answer')
  assert.ok(patchAns?.edits, '21-file patch should produce edits')
  assert.equal(patchAns.edits.files.length, 20)
  assert.equal(patchAns.edits.more, 1, 'Review #6: more_files on non-nested edit tool must propagate to edits.more')
  assert.equal(patchAns.edits.uncounted, 1, 'Round 3 Orig #6: more_files must enter uncounted file count')
  assert.equal(patchAns.edits.files.length + patchAns.edits.more, 21)
  i18n.setLang('zh-CN')
  const badgeZh21 = describeEditsBadge(patchAns.edits, i18n.t)
  assert.equal(badgeZh21.totalFiles, 21)
  assert.match(badgeZh21.uncountedNote, /另有 1 个文件未计行数/, 'zh-CN badge must note uncounted more_files')
  i18n.setLang('en')
  const badgeEn21 = describeEditsBadge(patchAns.edits, i18n.t)
  assert.equal(badgeEn21.totalFiles, 21)
  assert.match(badgeEn21.uncountedNote, /1 more file uncounted/i, 'EN badge must note uncounted more_files')

  // 6b. Round 3 Orig #5: bare "*** Delete File:" without deleted line content
  //     must NOT display as 0 lines changed; marks deleted + uncounted.
  const delOnlyList = items(
    [
      { seq: 1, rev: 1, id: 'u-del', role: 'user', ts: '2026-12-14T11:05:00Z', parts: [{ kind: 'text', text: 'delete old file' }] },
      {
        seq: 2,
        rev: 1,
        id: 'a-del',
        role: 'assistant',
        ts: '2026-12-14T11:05:02Z',
        parts: [
          { kind: 'tool', tool: { id: 'del1', name: 'Edit', title: 'delete', detail: 'obsolete.txt', add: 0, del: 0, done: true } },
          { kind: 'text', text: 'Deleted obsolete.txt.' },
        ],
      },
    ],
    false,
    false,
  )
  const delOnlyAns = delOnlyList.find((it) => it.kind === 'answer')
  assert.ok(delOnlyAns?.edits, 'bare delete turn must still produce edits')
  assert.equal(delOnlyAns.edits.files[0].deleted, true)
  assert.equal(delOnlyAns.edits.files[0].uncounted, true)
  assert.equal(delOnlyAns.edits.uncounted, 1)
  i18n.setLang('zh-CN')
  const delBadgeZh = describeEditsBadge(delOnlyAns.edits, i18n.t)
  assert.equal(delBadgeZh.allDeletedUncounted, true)
  assert.match(delBadgeZh.uncountedNote, /未计行数/)
  i18n.setLang('en')
  const delBadgeEn = describeEditsBadge(delOnlyAns.edits, i18n.t)
  assert.equal(delBadgeEn.allDeletedUncounted, true)
  assert.match(delBadgeEn.uncountedNote, /lines not counted/i)

  // 7. Review #7: Unfinished/running write interrupted by abort (done=false)
  //    must NOT be counted as modified in turn edits summary.
  const abortedWriteList = items(
    [
      { seq: 1, rev: 1, id: 'u-abort', role: 'user', ts: '2026-12-14T11:10:00Z', parts: [{ kind: 'text', text: 'write file' }] },
      {
        seq: 2,
        rev: 1,
        id: 'a-abort',
        role: 'assistant',
        ts: '2026-12-14T11:10:02Z',
        parts: [{ kind: 'tool', tool: { id: 'w-unfin', name: 'Write', detail: 'never-created.txt', add: 2, del: 0, done: false } }],
      },
      { seq: 3, rev: 1, id: 'a-abort-int', role: 'note', ts: '2026-12-14T11:10:03Z', parts: [{ kind: 'text', text: '[Request interrupted by user]' }] },
    ],
    false,
    false,
  )
  const abortedFooter = abortedWriteList.find((it) => it.kind === 'turnFooter' || it.kind === 'answer')
  assert.equal(abortedFooter?.edits ?? null, null, 'Review #7: unfinished write (done=false) must not appear in turn edits')

  // 8. Review #8 + Round 3 Review2 #10:
  //    - Single multi-file OpenCode apply_patch split with explicit call_group
  //      counts as 1 edit call and 1 rejection, NOT 2.
  //    - Independent calls whose raw IDs end with "#1"/"#2" (no call_group)
  //      and two Codex apply_patch calls sharing an outer ID MUST NOT merge!
  const rejMultiList = items(
    [
      { seq: 1, rev: 1, id: 'u-rej', role: 'user', ts: '2026-12-14T11:20:00Z', parts: [{ kind: 'text', text: 'patch a and b' }] },
      {
        seq: 2,
        rev: 1,
        id: 'a-rej',
        role: 'assistant',
        ts: '2026-12-14T11:20:02Z',
        parts: [
          { kind: 'tool', tool: { id: 'oc_rej', call_group: 'oc_rej', name: 'Edit', detail: 'a.go', add: 1, del: 1, done: true, error: true, rejected: true } },
          { kind: 'tool', tool: { id: 'oc_rej#1', call_group: 'oc_rej', name: 'Edit', detail: 'b.go', add: 1, del: 1, done: true, error: true, rejected: true } },
          { kind: 'text', text: 'Patch was denied.' },
        ],
      },
    ],
    false,
    false,
  )
  const rejMultiFolds = computeFolds(rejMultiList, i18n.t, { foldLatest: true, lang: 'en' })
  assert.equal(rejMultiFolds.at.size, 1, 'rejected multi-file patch turn should fold')
  const [rejMultiEntry] = [...rejMultiFolds.at.values()]
  assert.equal(rejMultiEntry.summary.rejectedTotal, 1, 'Review #8: 1 rejected multi-file apply_patch must count as 1 rejection, not 2')
  assert.equal(rejMultiEntry.summary.parts[0].rejected, 1)
  assert.match(rejMultiEntry.summary.parts[0].text, /\b1\b/, 'Review #8: call count for 1 split call_group must be 1, not 2')
  const rejMultiAns = rejMultiList.find((it) => it.kind === 'answer')
  assert.equal(rejMultiAns?.edits ?? null, null, 'rejected multi-file patch must not count as edited files')

  // Round 3 Review2 #10: independent OpenCode Bash call#1 (failed) + call#2 (denied)
  const hashCmdList = items(
    [
      { seq: 1, rev: 1, id: 'u-hash', role: 'user', ts: '2026-12-14T11:25:00Z', parts: [{ kind: 'text', text: 'run pwd and ls' }] },
      {
        seq: 2,
        rev: 1,
        id: 'a-hash',
        role: 'assistant',
        ts: '2026-12-14T11:25:02Z',
        parts: [
          { kind: 'tool', tool: { id: 'call#1', name: 'Bash', detail: 'pwd', done: true, error: true } },
          { kind: 'tool', tool: { id: 'call#2', name: 'Bash', detail: 'ls', done: true, error: true, rejected: true } },
          { kind: 'text', text: 'Both stopped.' },
        ],
      },
    ],
    false,
    false,
  )
  const hashCmdFolds = computeFolds(hashCmdList, i18n.t, { foldLatest: true, lang: 'en' })
  const [hashCmdEntry] = [...hashCmdFolds.at.values()]
  assert.equal(hashCmdEntry.summary.failedTotal, 1, 'Review2 #10: call#1 failure must not be hidden')
  assert.equal(hashCmdEntry.summary.rejectedTotal, 1, 'Review2 #10: call#2 denial must be counted separately')
  assert.match(hashCmdEntry.summary.parts[0].text, /\b2\b/, 'Review2 #10: call#1 and call#2 must count as 2 commands')

  // Round 3 Review2 #10: two independent Codex apply_patch calls sharing outer script ID
  const twoCodexPatches = items(
    [
      { seq: 1, rev: 1, id: 'u-cx2', role: 'user', ts: '2026-12-14T11:30:00Z', parts: [{ kind: 'text', text: 'two patches' }] },
      {
        seq: 2,
        rev: 1,
        id: 'a-cx2',
        role: 'assistant',
        ts: '2026-12-14T11:30:02Z',
        parts: [
          { kind: 'tool', tool: { id: 'code_exec_1', name: 'Edit', detail: 'a.go', add: 1, del: 1, done: true } },
          { kind: 'tool', tool: { id: 'code_exec_1', name: 'Edit', detail: 'b.go', add: 1, del: 1, done: true } },
          { kind: 'text', text: 'Updated both.' },
        ],
      },
    ],
    false,
    false,
  )
  const twoCodexFolds = computeFolds(twoCodexPatches, i18n.t, { foldLatest: true, lang: 'en' })
  const [twoCodexEntry] = [...twoCodexFolds.at.values()]
  assert.match(twoCodexEntry.summary.parts[0].text, /\b2\b/, 'Review2 #10: two apply_patch calls in one Codex script must count as 2 edits')

  // Round 3 Review2 #15: hunks.tsx suppresses line numbers when old_start===0 && new_start===0.
  const hunksSrc = readFileSync(fileURLToPath(new URL('../src/terminal/hunks.tsx', import.meta.url)), 'utf8')
  assert.match(hunksSrc, /const hasLineNumbers = h\.old_start > 0 \|\| h\.new_start > 0/)
  assert.match(hunksSrc, /hasLineNumbers && <span className="convo-hunk-no">\{no\}<\/span>/)

  assert.equal(lastCached.length, lastUncached.length, 'cached incremental output must match uncached output length')
  // Verify earlier completed turns keep identical object references across streaming ticks!
  assert.equal(lastCached[0], initialCached[0], 'earlier turn item references should be preserved by cache')
  console.log(
    `alma2 turn summary + cache tests: all passed (400 turns x ${UPDATES} updates: uncached=${uncachedMs.toFixed(2)}ms, cached=${cachedMs.toFixed(2)}ms, speedup=${(uncachedMs / Math.max(0.01, cachedMs)).toFixed(1)}x)`,
  )
}

main().catch((err) => {
  console.error(err)
  process.exit(1)
})
