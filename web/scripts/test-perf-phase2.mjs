// Phase 2 browser performance optimization tests:
// 1. mergeConvoEntries: O(1) monotonic append / tail update, O(log N) binary
//    search in-place update, max sliding window eviction, out-of-order older
//    fallback sort, and fresh reset (sorted, out-of-order, duplicate seq).
// 2. sameJsonValue: zero-allocation structural equality matching
//    JSON.stringify(a) === JSON.stringify(b) on conversation polling payloads
//    and JSON edge cases.
// 3. Static contracts for Terminal.tsx (shared useSessionsFeed), conversation.ts
//    (no redundant sort / JSON.stringify equality), and terminal.css
//    (.convo-shimmer compositor-only opacity pulse).
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function readSrc(rel) {
  return readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
}

async function loadConversationHelpers() {
  const raw = readSrc('../src/terminal/conversation.ts')
  // Transpile conversation.ts and replace external module imports with no-op
  // stubs so we exercise the exact exported mergeConvoEntries & sameJsonValue
  // implementations without dragging in React or DOM globals.
  const { outputText } = ts.transpileModule(raw, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  const stubbed = outputText.replace(/^import\s+\{([^}]+)\}\s+from\s+['"][^'"]+['"];?\s*$/gm, (_m, names) => {
    const decls = names
      .split(',')
      .map((part) => part.trim())
      .filter(Boolean)
      .map((part) => {
        const asMatch = part.match(/\bas\s+(\w+)$/)
        const localName = asMatch ? asMatch[1] : part
        return `const ${localName} = () => {};`
      })
    return decls.join(' ')
  })
  return import(`data:text/javascript;base64,${Buffer.from(stubbed).toString('base64')}`)
}

const { mergeConvoEntries, sameJsonValue } = await loadConversationHelpers()

function entry(seq, text = `msg-${seq}`) {
  return { seq, role: 'assistant', parts: [{ text }] }
}

function assertConsistent(res, expectedSeqs, label) {
  assert.deepEqual(
    res.entries.map((e) => e.seq),
    expectedSeqs,
    `${label}: entries seq order mismatch`,
  )
  assert.equal(res.byseq.size, res.entries.length, `${label}: byseq size must match entries length`)
  for (const e of res.entries) {
    assert.equal(res.byseq.get(e.seq), e, `${label}: byseq[${e.seq}] must point to exact entry in entries`)
  }
}

function countSorts(fn) {
  const orig = Array.prototype.sort
  let calls = 0
  Array.prototype.sort = function (...args) {
    calls++
    return orig.apply(this, args)
  }
  try {
    return { result: fn(), sortCalls: calls }
  } finally {
    Array.prototype.sort = orig
  }
}

// --- 1. mergeConvoEntries ---
{
  // 1a. fresh=true with strictly increasing entries -> 0 sorts.
  const { result: r0, sortCalls: s0 } = countSorts(() =>
    mergeConvoEntries([], new Map(), [entry(1), entry(2), entry(3)], true, 10),
  )
  assert.equal(s0, 0, 'fresh strictly increasing batch must not call Array.prototype.sort')
  assertConsistent(r0, [1, 2, 3], 'fresh sorted')

  // 1b. fresh=false with empty incoming -> returns prevSorted directly, 0 sorts.
  const { result: rEmpty, sortCalls: sEmpty } = countSorts(() =>
    mergeConvoEntries(r0.entries, r0.byseq, [], false, 10),
  )
  assert.equal(sEmpty, 0, 'empty delta must not sort')
  assert.equal(rEmpty.entries, r0.entries, 'empty delta must return same entries reference')

  // 1c. Monotonic O(1) append -> 0 sorts and prevSorted stays immutable.
  const prevSnap = r0.entries
  const prevLen = prevSnap.length
  const { result: r1, sortCalls: s1 } = countSorts(() =>
    mergeConvoEntries(r0.entries, r0.byseq, [entry(4), entry(5)], false, 10),
  )
  assert.equal(s1, 0, 'monotonic append must not call Array.prototype.sort')
  assert.equal(prevSnap.length, prevLen, 'prevSorted must not be mutated in place')
  assertConsistent(r1, [1, 2, 3, 4, 5], 'monotonic append')

  // 1d. Tail same-seq streaming overwrite -> 0 sorts.
  const updated5 = entry(5, 'streamed-tail-v2')
  const { result: r2, sortCalls: s2 } = countSorts(() =>
    mergeConvoEntries(r1.entries, r1.byseq, [updated5], false, 10),
  )
  assert.equal(s2, 0, 'tail same-seq overwrite must not sort')
  assertConsistent(r2, [1, 2, 3, 4, 5], 'tail overwrite')
  assert.equal(r2.entries[4].parts[0].text, 'streamed-tail-v2')

  // 1e. Mid-array existing seq binary-search in-place replacement (first, middle, penultimate) -> 0 sorts.
  const upd1 = entry(1, 'first-v2')
  const upd3 = entry(3, 'mid-v2')
  const upd4 = entry(4, 'penult-v2')
  const { result: r3, sortCalls: s3 } = countSorts(() =>
    mergeConvoEntries(r2.entries, r2.byseq, [upd3, upd1, upd4], false, 10),
  )
  assert.equal(s3, 0, 'in-place replacement of existing seqs must use binary search without sort')
  assertConsistent(r3, [1, 2, 3, 4, 5], 'binary search replacement')
  assert.equal(r3.entries[0].parts[0].text, 'first-v2')
  assert.equal(r3.entries[2].parts[0].text, 'mid-v2')
  assert.equal(r3.entries[3].parts[0].text, 'penult-v2')

  // 1f. Sliding window eviction at max=5 -> drops oldest from both entries and byseq, 0 sorts.
  const { result: r4, sortCalls: s4 } = countSorts(() =>
    mergeConvoEntries(r3.entries, r3.byseq, [entry(6), entry(7), entry(8)], false, 5),
  )
  assert.equal(s4, 0, 'append + max eviction must not sort')
  assertConsistent(r4, [4, 5, 6, 7, 8], 'sliding window eviction')
  assert.equal(r4.byseq.has(1), false)
  assert.equal(r4.byseq.has(2), false)
  assert.equal(r4.byseq.has(3), false)

  // 1g. Out-of-order older history prepend + mixed update -> single fallback sort.
  const upd6 = entry(6, 'six-updated')
  const { result: r5, sortCalls: s5 } = countSorts(() =>
    mergeConvoEntries(r4.entries, r4.byseq, [entry(2), entry(1), entry(3), upd6], false, 10),
  )
  assert.equal(s5, 1, 'out-of-order prepend must fall back to a single sort')
  assertConsistent(r5, [1, 2, 3, 4, 5, 6, 7, 8], 'older prepend fallback sort')
  assert.equal(r5.entries[5].parts[0].text, 'six-updated')

  // 1h. Out-of-order prepend exceeding max trims oldest and keeps entries/byseq aligned.
  const { result: r6, sortCalls: s6 } = countSorts(() =>
    mergeConvoEntries(r5.entries, r5.byseq, [entry(0), entry(-1)], false, 6),
  )
  assert.equal(s6, 1)
  assertConsistent(r6, [3, 4, 5, 6, 7, 8], 'older prepend trimmed to max')

  // 1i. fresh=true with out-of-order and duplicate seqs -> latter wins, single sort, old byseq discarded.
  const { result: rFreshDup, sortCalls: sFreshDup } = countSorts(() =>
    mergeConvoEntries(
      r6.entries,
      r6.byseq,
      [entry(20, 'v1'), entry(10, 'ten'), entry(20, 'v2'), entry(15, 'fifteen'), entry(25, 'twfive')],
      true,
      3,
    ),
  )
  assert.equal(sFreshDup, 1, 'fresh out-of-order/duplicate batch sorts once')
  assertConsistent(rFreshDup, [15, 20, 25], 'fresh dedup + max trim')
  assert.equal(rFreshDup.entries[1].parts[0].text, 'v2', 'duplicate seq keeps later entry')
  assert.equal(rFreshDup.byseq.has(10), false, 'trimmed entry removed from fresh map')
  assert.equal(rFreshDup.byseq.has(8), false, 'old generation entries discarded on fresh reset')

  // 1j. fresh=true sorted batch exceeding max -> 0 sorts, trimmed to tail max.
  const { result: rFreshTrim, sortCalls: sFreshTrim } = countSorts(() =>
    mergeConvoEntries([], new Map(), [entry(1), entry(2), entry(3), entry(4), entry(5)], true, 3),
  )
  assert.equal(sFreshTrim, 0, 'fresh sorted batch exceeding max must not sort')
  assertConsistent(rFreshTrim, [3, 4, 5], 'fresh sorted max trim')
}

// --- 2. sameJsonValue ---
{
  const pairs = [
    // Conversation polling payloads: tasks, queued, running, ended_cmds, bgCmds, bg_agent_list, meta.cost/quota/answer
    [
      [{ id: 't1', subject: 'Build', status: 'in_progress', active: 'Building' }],
      [{ id: 't1', subject: 'Build', status: 'in_progress', active: 'Building' }],
      'tasks identical',
    ],
    [
      [{ id: 't1', subject: 'Build', status: 'in_progress' }],
      [{ id: 't1', subject: 'Build', status: 'completed' }],
      'tasks status changed',
    ],
    [
      [{ text: 'next prompt', ts: '2026-12-21T00:00:00Z' }],
      [{ text: 'next prompt', ts: '2026-12-21T00:00:00Z' }],
      'queued identical',
    ],
    [
      [{ text: 'next prompt', ts: '2026-12-21T00:00:00Z' }],
      [{ text: 'other prompt', ts: '2026-12-21T00:00:00Z' }],
      'queued text changed',
    ],
    [
      [{ id: 'r1', kind: 'cmd', what: 'pnpm test', cmd: 'pnpm test', ts: '2026-12-21T00:00:00Z', out: '/tmp/a' }],
      [{ id: 'r1', kind: 'cmd', what: 'pnpm test', cmd: 'pnpm test', ts: '2026-12-21T00:00:00Z', out: '/tmp/a' }],
      'running identical',
    ],
    [
      [{ id: 'r1', kind: 'cmd', what: 'pnpm test' }],
      [{ id: 'r1', kind: 'agent', what: 'pnpm test' }],
      'running kind changed',
    ],
    [
      [{ id: 'e1', what: 'build', cmd: 'go test', status: 'done', code: 0 }],
      [{ id: 'e1', what: 'build', cmd: 'go test', status: 'done', code: 0 }],
      'ended_cmds identical',
    ],
    [
      [{ id: 'e1', what: 'build', cmd: 'go test', status: 'done', code: 0 }],
      [{ id: 'e1', what: 'build', cmd: 'go test', status: 'failed', code: 1 }],
      'ended_cmds code changed',
    ],
    [
      { n: 2, list: [{ task: 'b1', title: 'watch', desc: 'poll', since: 1700000000, out: '/tmp/1' }] },
      { n: 2, list: [{ task: 'b1', title: 'watch', desc: 'poll', since: 1700000000, out: '/tmp/1' }] },
      'bgCmds identical',
    ],
    [
      { n: 2, list: [{ task: 'b1', title: 'watch' }] },
      { n: 3, list: [{ task: 'b1', title: 'watch' }] },
      'bgCmds count changed',
    ],
    [
      [{ id: 'a1', what: 'review', since: 1234, agent: 'codex', task: 'b1', cmd: 'codex' }],
      [{ id: 'a1', what: 'review', since: 1234, agent: 'codex', task: 'b1', cmd: 'codex' }],
      'bg_agent_list identical',
    ],
    [
      [{ id: 'a1', what: 'review', since: 1234 }],
      [{ id: 'a1', what: 'review', since: 1235 }],
      'bg_agent_list since changed',
    ],
    [
      { in: 1000, out: 500, cache_read: 200, cache_write: 50, usd: 0.12 },
      { in: 1000, out: 500, cache_read: 200, cache_write: 50, usd: 0.12 },
      'meta.cost identical',
    ],
    [
      { in: 1000, out: 500, usd: 0.12 },
      { in: 1000, out: 501, usd: 0.12 },
      'meta.cost out changed',
    ],
    [
      { primary: { used: 35, window_min: 300, reset_at: 1700001000 }, secondary: { used: 12 } },
      { primary: { used: 35, window_min: 300, reset_at: 1700001000 }, secondary: { used: 12 } },
      'meta.quota identical',
    ],
    [
      { primary: { used: 35 }, secondary: { used: 12 } },
      { primary: { used: 36 }, secondary: { used: 12 } },
      'meta.quota changed',
    ],
    [
      { ready: true, mode: 'structured', via: 'socket', reason: undefined },
      { ready: true, mode: 'structured', via: 'socket' },
      'meta.answer with undefined property',
    ],
    // Edge cases
    [{ a: 1, b: undefined }, { a: 1 }, 'object undefined prop omitted'],
    [{ a: 1, b: undefined }, { a: 1, c: undefined }, 'object different undefined props omitted'],
    [{ a: 1, b: undefined }, { a: 1, b: null }, 'undefined prop vs null prop'],
    [{ a: 1 }, { a: 1, b: 2 }, 'object extra key'],
    [{ a: NaN }, { a: null }, 'NaN in object equals null'],
    [{ a: Infinity }, { a: -Infinity }, 'Infinity vs -Infinity in object'],
    [NaN, null, 'top-level NaN vs null'],
    [NaN, NaN, 'top-level NaN vs NaN'],
    [Infinity, null, 'top-level Infinity vs null'],
    [NaN, undefined, 'top-level NaN vs undefined'],
    [undefined, undefined, 'top-level undefined vs undefined'],
    [undefined, null, 'top-level undefined vs null'],
    [[1, undefined, NaN, Infinity], [1, null, null, null], 'array undefined/NaN/Infinity equals null'],
    [[1, [2, { x: 3, y: undefined }]], [1, [2, { x: 3 }]], 'nested array and object'],
    [[1, 2], [1, 2, 3], 'array different lengths'],
    [[1, 2], [1, 3], 'array different element'],
    [null, {}, 'null vs empty object'],
    [[], {}, 'empty array vs empty object'],
    [1, '1', 'number vs string'],
    [0, false, 'zero vs false'],
    [-0, 0, 'negative zero vs zero'],
  ]

  for (const [a, b, label] of pairs) {
    const expected = JSON.stringify(a) === JSON.stringify(b)
    assert.equal(sameJsonValue(a, b), expected, `sameJsonValue mismatch for "${label}"`)
    assert.equal(sameJsonValue(b, a), expected, `sameJsonValue symmetric mismatch for "${label}"`)
  }

  const shared = { nested: [1, 2, { k: 'v' }] }
  assert.equal(sameJsonValue(shared, shared), true, 'identical reference shortcut')
}

// --- 3. Source & style contract checks ---
{
  const termSrc = readSrc('../src/pages/Terminal.tsx')
  const intervalCalls = termSrc.match(/\bsetInterval\s*\(/g) ?? []
  assert.equal(
    intervalCalls.length,
    1,
    'Terminal.tsx must keep at most one setInterval() call (strictly for watch && active /api/shared/:id refresh)',
  )
  assert.match(
    termSrc,
    /useEffect\(\(\)\s*=>\s*\{\s*if\s*\(!watch\s*\|\|\s*!active\)\s*return\s*const\s+t\s*=\s*setInterval\(\(\)\s*=>\s*document\.visibilityState\s*===\s*'visible'\s*&&\s*loadInfo\(\),\s*30000\)\s*return\s*\(\)\s*=>\s*clearInterval\(t\)\s*\},\s*\[watch,\s*active,\s*loadInfo\]\)/,
    'Terminal.tsx 30s loadInfo() timer must only run when watch && active',
  )
  assert.ok(
    !termSrc.includes('fallbackAtRef'),
    'Terminal.tsx must use monotonic currentSessionsReqSeq instead of wall-clock fallbackAtRef',
  )
  assert.match(
    termSrc,
    /const\s+minFeedReqIdRef\s*=\s*useRef\(currentSessionsReqSeq\(\)\)/,
    'Terminal.tsx must initialize minFeedReqIdRef from currentSessionsReqSeq()',
  )
  assert.match(
    termSrc,
    /useEffect\(\(\)\s*=>\s*\{\s*minFeedReqIdRef\.current\s*=\s*currentSessionsReqSeq\(\)\s*\},\s*\[id\]\)/,
    'Terminal.tsx must advance minFeedReqIdRef on id change',
  )
  assert.match(
    termSrc,
    /if\s*\(isSessionFallbackMeta\(m\)\)\s*\{\s*minFeedReqIdRef\.current\s*=\s*currentSessionsReqSeq\(\)/,
    'Terminal.tsx must advance minFeedReqIdRef on plain-shell fallback',
  )
  assert.match(
    termSrc,
    /const\s+onRenamed\s*=[\s\S]*?currentSessionsReqSeq\(\)[\s\S]*?minFeedReqIdRef\.current\s*=/,
    'Terminal.tsx must advance minFeedReqIdRef on optimistic rename match',
  )
  assert.match(
    termSrc,
    /const\s+sharedFeed\s*=\s*useSessionsFeed\(\s*active\s*&&\s*!watch\s*,\s*30000\s*\)/,
    'Terminal.tsx must subscribe via useSessionsFeed(active && !watch, 30000)',
  )
  assert.match(
    termSrc,
    /if\s*\(watch\s*\|\|\s*!sharedFeed\.sessions\s*\|\|\s*sharedFeed\.reqId\s*<=\s*minFeedReqIdRef\.current\)\s*return[\s\S]*?\[sharedFeed\.sessions,\s*sharedFeed\.reqId,\s*id,\s*watch\]/,
    'Terminal.tsx sharedFeed sync must require sharedFeed.reqId > minFeedReqIdRef.current',
  )
  assert.match(
    termSrc,
    /beginSessionsFetch\(\)[\s\S]*?X-Corral-Instance[\s\S]*?noteSessions\(list,\s*at,\s*\{\s*reqId,\s*fetchedAt,\s*instance/,
    'Terminal.tsx loadInfo must preserve noteSessions metadata contract',
  )
  assert.match(
    termSrc,
    /beginSessionsFetch\(\)[\s\S]*?X-Corral-Instance[\s\S]*?noteSessions\(l,\s*at,\s*\{\s*reqId,\s*fetchedAt,\s*instance/,
    'Terminal.tsx loadSessions must preserve noteSessions metadata contract',
  )
  assert.match(
    termSrc,
    /sharedFeed\.sessions\.find\(\(x\)\s*=>\s*x\.id\s*===\s*id\)/,
    'Terminal.tsx must sync info from sharedFeed.sessions',
  )

  const convoSrc = readSrc('../src/terminal/conversation.ts')
  const convoCode = convoSrc.replace(/^\s*\/\/.*$/gm, '')
  assert.ok(
    !/JSON\.stringify\([^)]*\)\s*===\s*JSON\.stringify\(/.test(convoCode),
    'conversation.ts must not use JSON.stringify(a) === JSON.stringify(b) on poll paths',
  )
  assert.ok(
    !/const\s+allEntries\s*=\s*\[\.\.\.byseq\.values\(\)\]\.sort/.test(convoSrc),
    'remember() must reuse pre-sorted entries instead of re-sorting byseq',
  )
  assert.ok(
    !/\[\.\.\.was\.byseq\.values\(\)\]\.sort/.test(convoSrc),
    'convoFromKept() must reuse was.entries instead of re-sorting was.byseq',
  )

  const cssSrc = readSrc('../src/styles/terminal.css')
  const shimmerBlock = cssSrc.match(/\.convo-shimmer\s*\{[^}]*\}/)?.[0] ?? ''
  assert.ok(shimmerBlock.length > 0, 'terminal.css must define .convo-shimmer')
  assert.ok(!shimmerBlock.includes('background-clip'), '.convo-shimmer must not use background-clip: text')
  assert.ok(!shimmerBlock.includes('linear-gradient'), '.convo-shimmer must not use linear-gradient')
  assert.match(shimmerBlock, /animation:\s*convo-pulse\s+1\.2s/, '.convo-shimmer must use convo-pulse opacity animation')
  assert.match(shimmerBlock, /animation-play-state:\s*paused/, '.convo-shimmer must stay paused until data-run')
  assert.match(
    cssSrc,
    /\.convo-shimmer\[data-run\]\s*\{\s*animation-play-state:\s*running;\s*will-change:\s*opacity;\s*\}/,
    '.convo-shimmer[data-run] must enable running and will-change: opacity',
  )
  assert.ok(!cssSrc.includes('@keyframes convo-shimmer'), 'legacy background-position @keyframes convo-shimmer must be removed')
  assert.match(cssSrc, /\.term-root\.inactive\s+\.convo-shimmer\s*\{\s*animation-play-state:\s*paused\s*!important;\s*\}/)
  assert.match(cssSrc, /@keyframes\s+convo-pulse\s*\{\s*from\s*\{\s*opacity:\s*1;\s*\}\s*to\s*\{\s*opacity:\s*0\.45;\s*\}\s*\}/)
  assert.match(cssSrc, /@keyframes\s+convo-breathe\s*\{/)
  assert.match(cssSrc, /@media\s*\(prefers-reduced-motion:\s*reduce\)/)
}

console.log('test-perf-phase2: all tests passed')
