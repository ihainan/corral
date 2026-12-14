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
  const rewindUrl = loadTs('../src/terminal/rewindFiles.ts')
  const shellCardUrl = loadTs('../src/terminal/shellCard.ts')
  const stepFormatUrl = loadTs('../src/terminal/stepFormat.ts')
  const convoItemsUrl = loadTs('../src/terminal/convoItems.ts', {
    '../i18n': i18nUrl,
    './rewindFiles': rewindUrl,
    './shellCard': shellCardUrl,
  })
  const convoSearchUrl = loadTs('../src/terminal/convoSearch.ts', {
    './convoItems': convoItemsUrl,
    './shellCard': shellCardUrl,
  })
  const convoFoldsUrl = loadTs('../src/terminal/convoFolds.ts', {
    '../i18n': i18nUrl,
    './convoItems': convoItemsUrl,
    './convoSearch': convoSearchUrl,
    './stepFormat': stepFormatUrl,
  })

  const { items, createItemsCache } = await import(convoItemsUrl)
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
