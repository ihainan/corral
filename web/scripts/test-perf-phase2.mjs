// Phase 2 browser performance optimization tests:
// 1. mergeConvoEntries: O(1) monotonic append / tail update, O(log N) binary
//    search in-place update, max sliding window eviction, out-of-order older
//    fallback sort, and fresh reset (sorted, out-of-order, duplicate seq).
// 2. sameJsonValue: zero-allocation structural equality on conversation polling
//    payloads (order-independent object keys) and JSON edge cases.
// 3. P1-1 & P1-2 async out-of-order regression tests for TerminalInfoCoordinator
//    (loadInfo vs rename / sharedFeed race, foreground input-ack pending race,
//    WS reconnecting / scan_seq precedence, real agents.ts push-after-disconnect
//    preservation, and bidirectional HTTP->WS scan_seq monotonicity) + selectTerminalChatMeta.
// 4. Static contracts for Terminal.tsx (shared useSessionsFeed + coordinator +
//    acceptWsTmux / onWsDisconnected), conversation.ts (no redundant sort /
//    JSON.stringify equality), and terminal.css (.convo-shimmer opacity 0.63).
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function readSrc(rel) {
  return readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
}

function transpileToDataUrl(code) {
  const { outputText } = ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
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
const {
  createTerminalInfoCoordinator,
  isSameTmuxIdentity,
  preferTmuxMeta,
  selectTerminalChatMeta,
} = await import(transpileToDataUrl(readSrc('../src/terminal/accessHint.ts')))
const sendTextUrl = transpileToDataUrl(readSrc('../src/terminal/sendText.ts'))
const {
  createMuxForegroundFreshness,
  isMuxForegroundFresh,
  onMuxHello,
  onMuxSummary,
  onMuxTriggerInput,
} = await import(
  transpileToDataUrl(readSrc('../src/terminal/composerMultiline.ts').replace(/from\s+['"]\.\/sendText['"]/, `from '${sendTextUrl}'`)),
)
const readsLogStub = `data:text/javascript;base64,${Buffer.from(
  `export const readsLog = (name) => !!name && /^(claude|codex|opencode|agy|antigravity|devin|pi(?:[-_]|$))/i.test(name.trim());`,
).toString('base64')}`
const { findTerminalChatTarget } = await import(
  transpileToDataUrl(readSrc('../src/terminal/viewSwitch.ts').replace(/from\s+['"]\.\/agents['"]/, `from '${readsLogStub}'`)),
)

async function loadRealAgentsModule() {
  const hookState = { value: undefined, listeners: new Set() }
  globalThis.__perfP2AgentsTest = {
    useState(init) {
      if (hookState.value === undefined) {
        hookState.value = typeof init === 'function' ? init() : init
      }
      return [
        hookState.value,
        (next) => {
          hookState.value = typeof next === 'function' ? next(hookState.value) : next
          for (const fn of hookState.listeners) fn(hookState.value)
        },
      ]
    },
    useEffect(fn) {
      const cleanup = fn()
      if (typeof cleanup === 'function') hookState.cleanup = cleanup
    },
    getSnap: () => hookState.value,
    reset() {
      if (typeof hookState.cleanup === 'function') hookState.cleanup()
      hookState.cleanup = undefined
      hookState.value = undefined
    },
  }
  const toUrl = (js) => `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`
  const reactUrl = toUrl(
    `const T = globalThis.__perfP2AgentsTest; export const useState = T.useState; export const useEffect = T.useEffect;`,
  )
  const apiUrl = toUrl(
    `export const api = async () => []; export const authGen = () => 1; export const onAuthChange = () => () => {};`,
  )
  const loadRetryUrl = toUrl(
    `export const bindLoadRetryBrowserEvents = () => () => {}; export const createLoadRetryController = () => ({ start() {}, stop() {}, onSuccess() {}, onError() {}, retryNow() {}, state: () => ({ failed: false }) });`,
  )
  const prefsUrl = toUrl(`export const getPrefs = () => ({ notifySubagents: 'all' }); export const usePrefs = getPrefs;`)
  const pushEventsUrl = toUrl(
    `export const isPushConnected = () => false; export const isPushHostCovered = () => false; export const onPushAgents = () => () => {}; export const onPushStateChange = () => () => {}; export const watchPushHosts = () => () => {};`,
  )
  const pushLogicUrl = transpileToDataUrl(readSrc('../src/terminal/pushEventsLogic.ts'))
  const i18nUrl = toUrl(`export const t = (k) => k; export const formatList = (a) => a.join(', '); export const hasKey = () => true;`)
  const sessionNameUrl = transpileToDataUrl(
    readSrc('../src/terminal/sessionName.ts').replace(/from\s+['"]\.\.\/i18n['"]/, `from '${i18nUrl}'`),
  )
  const sideStateUrl = transpileToDataUrl(readSrc('../src/terminal/sideState.ts'))
  const tmuxRowUrl = toUrl(
    `export const fallbackAgentTitle = () => ''; export const herdrRowTitle = () => ''; export const isDefaultShellTitle = () => false; export const tmuxRowTitle = () => '';`,
  )
  const agentsSrc = readSrc('../src/terminal/agents.ts')
    .replace("from 'react'", `from '${reactUrl}'`)
    .replace(/from\s+['"]\.\.\/api['"]/g, `from '${apiUrl}'`)
    .replace(/from\s+['"]\.\.\/loadRetry['"]/g, `from '${loadRetryUrl}'`)
    .replace(/from\s+['"]\.\.\/prefs['"]/g, `from '${prefsUrl}'`)
    .replace(/from\s+['"]\.\/pushEvents['"]/, `from '${pushEventsUrl}'`)
    .replace(/from\s+['"]\.\/pushEventsLogic['"]/, `from '${pushLogicUrl}'`)
    .replace(/from\s+['"]\.\/sessionName['"]/, `from '${sessionNameUrl}'`)
    .replace(/from\s+['"]\.\/sideState['"]/, `from '${sideStateUrl}'`)
    .replace(/from\s+['"]\.\/tmuxRow['"]/, `from '${tmuxRowUrl}'`)
  const mod = await import(transpileToDataUrl(agentsSrc))
  return { mod, getSnap: () => globalThis.__perfP2AgentsTest.getSnap(), resetHook: () => globalThis.__perfP2AgentsTest.reset() }
}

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
  assert.equal(
    sameJsonValue({ a: 1, b: 2, nested: { x: 10, y: 20 } }, { b: 2, a: 1, nested: { y: 20, x: 10 } }),
    true,
    'object key comparison is property-order-independent',
  )
}

// --- 3. P1-1 & P1-2 async out-of-order regression tests ---
function deferred() {
  let resolve
  const promise = new Promise((r) => {
    resolve = r
  })
  return { promise, resolve }
}

function makeSessionSeqHarness(defaultInstance = 'gw-1') {
  let reqSeq = 0
  let lastAppliedReqId = 0
  let sharedFeed = { sessions: null, reqId: 0, instance: null }
  return {
    beginSessionsFetch: () => ++reqSeq,
    currentSessionsReqSeq: () => reqSeq,
    noteSessions(list, reqId, instance = defaultInstance) {
      if (reqId < lastAppliedReqId) return false
      lastAppliedReqId = reqId
      sharedFeed = { sessions: [...list], reqId, instance }
      return true
    },
    pushOtherSessionUpdate(otherId, patch) {
      // Mirrors agents.ts applySessionStatePush: replaces array and only the
      // mutated session object, keeping unchanged session object references and reqId.
      sharedFeed = {
        reqId: sharedFeed.reqId,
        instance: sharedFeed.instance,
        sessions: sharedFeed.sessions.map((x) => (x.id === otherId ? { ...x, ...patch } : x)),
      }
      return sharedFeed
    },
    getFeed: () => sharedFeed,
  }
}

function choiceOf(s) {
  if (s.persistence === 'tmux') return { kind: 'tmux', name: s.mux_session ?? '' }
  if (s.persistence === 'herdr') return { kind: 'herdr', name: s.mux_session ?? '' }
  return { kind: 'shell' }
}

// 3a. P1-1: mount loadInfo A delayed -> rename -> shared B arrives first -> old A arrives late.
{
  const h = makeSessionSeqHarness()
  const coord = createTerminalInfoCoordinator(h.currentSessionsReqSeq())
  const local = new Map()
  let info = {
    id: 's1',
    host_id: 10,
    mux_session: 'old-work',
    persistence: 'tmux',
    viewers: 1,
  }
  local.set('corral.sessHost.s1', '10')
  local.set('corral.sessOpen.s1', JSON.stringify(choiceOf(info)))

  const reqA = deferred()
  const seqA = coord.beginFetch()
  const reqIdA = h.beginSessionsFetch() // 1
  let loadInfoNoteCalls = 0
  const loadInfoPromise = reqA.promise.then((list) => {
    if (!coord.canAcceptFetch(seqA)) return false
    loadInfoNoteCalls++
    const accepted = h.noteSessions(list, reqIdA)
    const s = list.find((x) => x.id === 's1')
    const nextS = coord.acceptLoadInfo(seqA, reqIdA, accepted, s, { live: false, meta: null, instance: 'gw-1' }, 'gw-1')
    if (!nextS) return false
    info = nextS
    local.set('corral.sessHost.s1', String(nextS.host_id))
    local.set('corral.sessOpen.s1', JSON.stringify(choiceOf(nextS)))
    return true
  })

  // User renames s1 while mount loadInfo A is still in flight.
  const renameReqSeq = h.currentSessionsReqSeq()
  const renameFetchSeq = coord.currentFetchSeq()
  coord.onRenamed(renameReqSeq, renameFetchSeq)
  info = { ...info, mux_session: 'renamed-work' }
  local.set('corral.sessOpen.s1', JSON.stringify(choiceOf(info)))

  // Shared feed poll B starts and finishes before A returns.
  const reqIdB = h.beginSessionsFetch() // 2
  const sB = { id: 's1', host_id: 10, mux_session: 'renamed-work', persistence: 'tmux', viewers: 3 }
  assert.equal(h.noteSessions([sB], reqIdB), true)
  const appliedB = coord.acceptSharedFeed(
    h.getFeed().reqId,
    h.getFeed().sessions.find((x) => x.id === 's1'),
    { live: false, meta: null, instance: 'gw-1' },
    h.getFeed().instance,
  )
  assert.ok(appliedB, 'post-rename shared feed B must apply')
  info = appliedB
  local.set('corral.sessHost.s1', String(appliedB.host_id))
  local.set('corral.sessOpen.s1', JSON.stringify(choiceOf(appliedB)))

  // Delayed mount loadInfo A resolves late with stale name, viewers, and host/open choice.
  reqA.resolve([{ id: 's1', host_id: 99, mux_session: 'old-work', persistence: 'tmux', viewers: 1 }])
  const appliedA = await loadInfoPromise
  assert.equal(appliedA, false, 'stale pre-rename loadInfo A must be rejected')
  assert.equal(loadInfoNoteCalls, 0, 'invalidated pre-rename loadInfo A must not even call noteSessions')
  assert.equal(info.mux_session, 'renamed-work', 'session name must not revert to old-work')
  assert.equal(info.viewers, 3, 'viewer count must not revert')
  assert.equal(local.get('corral.sessHost.s1'), '10', 'reconnect host cache must not revert')
  assert.equal(local.get('corral.sessOpen.s1'), JSON.stringify({ kind: 'tmux', name: 'renamed-work' }), 'reconnect open choice must not revert')
}

// 3b. P1-1 without rename: mount loadInfo A delayed -> shared B arrives first -> old A arrives late and noteSessions rejects it.
{
  const h = makeSessionSeqHarness()
  const coord = createTerminalInfoCoordinator(h.currentSessionsReqSeq())
  const local = new Map()
  let info = null

  const reqA = deferred()
  const seqA = coord.beginFetch()
  const reqIdA = h.beginSessionsFetch() // 1
  const loadInfoPromise = reqA.promise.then((list) => {
    if (!coord.canAcceptFetch(seqA)) return false
    const accepted = h.noteSessions(list, reqIdA)
    const s = list.find((x) => x.id === 's1')
    const nextS = coord.acceptLoadInfo(seqA, reqIdA, accepted, s, { live: false, meta: null, instance: 'gw-1' }, 'gw-1')
    if (!nextS) return false
    info = nextS
    local.set('corral.sessHost.s1', String(nextS.host_id))
    local.set('corral.sessOpen.s1', JSON.stringify(choiceOf(nextS)))
    return true
  })

  // Shared feed poll B starts later and resolves BEFORE A.
  const reqIdB = h.beginSessionsFetch() // 2
  const sB = { id: 's1', host_id: 10, mux_session: 'fresh-name', persistence: 'tmux', viewers: 4 }
  assert.equal(h.noteSessions([sB], reqIdB), true)
  const appliedB = coord.acceptSharedFeed(
    h.getFeed().reqId,
    h.getFeed().sessions.find((x) => x.id === 's1'),
    { live: false, meta: null, instance: 'gw-1' },
    h.getFeed().instance,
  )
  assert.ok(appliedB)
  info = appliedB
  local.set('corral.sessHost.s1', String(appliedB.host_id))
  local.set('corral.sessOpen.s1', JSON.stringify(choiceOf(appliedB)))

  // Late A returns: noteSessions returns false -> acceptLoadInfo rejects it without mutating state or local cache.
  reqA.resolve([{ id: 's1', host_id: 99, mux_session: 'stale-name', persistence: 'tmux', viewers: 1 }])
  assert.equal(await loadInfoPromise, false, 'out-of-order loadInfo A rejected by noteSessions must not apply')
  assert.equal(info.mux_session, 'fresh-name')
  assert.equal(info.viewers, 4)
  assert.equal(local.get('corral.sessHost.s1'), '10')
  assert.equal(local.get('corral.sessOpen.s1'), JSON.stringify({ kind: 'tmux', name: 'fresh-name' }))
}

// 3c. P1-2: shared list %1 -> WS tmux switches to %2 -> unrelated session push (same s ref) & pre-switch poll (old reqId) -> info.meta & chatTarget stay %2.
{
  const h = makeSessionSeqHarness()
  const coord = createTerminalInfoCoordinator(h.currentSessionsReqSeq())
  const tmuxPane1 = {
    t: 'tmux',
    focused_pane: '%1',
    focused_agent: 'claude',
    workspaces: [{ agents: [{ pane_id: '%1', agent: 'claude', status: 'working' }, { pane_id: '%2', agent: 'codex', status: 'working' }] }],
  }
  const tmuxPane2 = {
    t: 'tmux',
    focused_pane: '%2',
    focused_agent: 'codex',
    workspaces: [{ agents: [{ pane_id: '%1', agent: 'claude', status: 'working' }, { pane_id: '%2', agent: 'codex', status: 'working' }] }],
  }

  let liveTmux = { live: false, meta: null, instance: 'gw-1' }
  let connected = true
  let info = null
  const computeChatTarget = () =>
    findTerminalChatTarget({
      sessionId: 's1',
      ended: false,
      herdr: null,
      meta: selectTerminalChatMeta({
        connected,
        liveTmux,
        infoMeta: info?.meta,
        feedInstance: h.getFeed().instance,
      }),
    })

  // Step 1: shared poll reqId=1 delivers %1 for s1 alongside s2.
  const reqId1 = h.beginSessionsFetch() // 1
  const s1Initial = { id: 's1', host_id: 10, persistence: 'tmux', mux_session: 'dev', viewers: 1, meta: tmuxPane1 }
  const s2Initial = { id: 's2', host_id: 11, persistence: 'tmux', mux_session: 'other', viewers: 1 }
  assert.equal(h.noteSessions([s1Initial, s2Initial], reqId1), true)
  info = coord.acceptSharedFeed(h.getFeed().reqId, h.getFeed().sessions.find((x) => x.id === 's1'), liveTmux, h.getFeed().instance)
  assert.equal(info?.meta?.focused_pane, '%1')
  assert.deepEqual(computeChatTarget(), { s: 's1', pane: '%1' })

  // Step 2: a background shared poll reqId=2 AND a loadInfo reqId=3 start BEFORE the WS pane switch.
  const poll2 = deferred()
  const reqId2 = h.beginSessionsFetch() // 2
  const load3 = deferred()
  const seq3 = coord.beginFetch()
  const reqId3 = h.beginSessionsFetch() // 3

  // Step 3: WS onMeta switches active tmux pane to %2 while currentSessionsReqSeq() === 3.
  liveTmux = { live: true, meta: tmuxPane2, instance: 'gw-1' }
  coord.onTmuxMeta(h.currentSessionsReqSeq())
  info = { ...info, meta: tmuxPane2 }
  assert.equal(info.meta.focused_pane, '%2')
  assert.deepEqual(computeChatTarget(), { s: 's1', pane: '%2' })

  // Step 4: unrelated session s2 reconnect push replaces sharedFeed.sessions array, keeping exact s1Initial reference.
  const pushedFeed = h.pushOtherSessionUpdate('s2', { state: 'reconnecting', reconnect_attempt: 1 })
  const s1AfterOtherPush = pushedFeed.sessions.find((x) => x.id === 's1')
  assert.equal(s1AfterOtherPush, s1Initial, 'unrelated session push keeps s1 object reference unchanged')
  assert.equal(
    coord.acceptSharedFeed(pushedFeed.reqId, s1AfterOtherPush, liveTmux, pushedFeed.instance),
    null,
    'unchanged s1 reference from unrelated session push must be skipped',
  )
  assert.equal(info.meta.focused_pane, '%2')
  assert.deepEqual(computeChatTarget(), { s: 's1', pane: '%2' })

  // Step 5: pre-switch shared poll reqId=2 resolves with stale meta=%1 and updated viewers=2.
  poll2.resolve([{ id: 's1', host_id: 10, persistence: 'tmux', mux_session: 'dev', viewers: 2, meta: tmuxPane1 }, s2Initial])
  const list2 = await poll2.promise
  assert.equal(h.noteSessions(list2, reqId2), true)
  const merged2 = coord.acceptSharedFeed(
    h.getFeed().reqId,
    h.getFeed().sessions.find((x) => x.id === 's1'),
    liveTmux,
    h.getFeed().instance,
  )
  assert.ok(merged2, 'newer poll reqId=2 should still update non-meta fields like viewers')
  info = merged2
  assert.equal(info.viewers, 2, 'non-meta fields from reqId=2 must still apply')
  assert.equal(info.meta.focused_pane, '%2', 'pre-switch poll reqId=2 must preserve live WS tmux %2')
  assert.deepEqual(computeChatTarget(), { s: 's1', pane: '%2' })

  // Step 6: pre-switch loadInfo reqId=3 also resolves with stale meta=%1 and viewers=3 -> preserves %2.
  load3.resolve([{ id: 's1', host_id: 10, persistence: 'tmux', mux_session: 'dev', viewers: 3, meta: tmuxPane1 }, s2Initial])
  const list3 = await load3.promise
  const accepted3 = h.noteSessions(list3, reqId3)
  const merged3 = coord.acceptLoadInfo(seq3, reqId3, accepted3, list3.find((x) => x.id === 's1'), liveTmux, 'gw-1')
  assert.ok(merged3)
  info = merged3
  assert.equal(info.viewers, 3)
  assert.equal(info.meta.focused_pane, '%2', 'pre-switch loadInfo reqId=3 must preserve live WS tmux %2')
  assert.deepEqual(computeChatTarget(), { s: 's1', pane: '%2' })

  // Step 7: chatTarget still prefers live tmuxMeta even if info.meta held an older pane.
  info = { ...info, meta: tmuxPane1 }
  assert.deepEqual(computeChatTarget(), { s: 's1', pane: '%2' }, 'chatTarget must prefer live tmuxMeta')

  // Step 8: fallback clears tmux watermark and invalidates pre-fallback loadInfo; post-fallback loadInfo applies.
  const preFbSeq = coord.beginFetch()
  const preFbReqId = h.beginSessionsFetch() // 4
  coord.onFallback(h.currentSessionsReqSeq())
  liveTmux = { live: false, meta: null, instance: 'gw-1' }
  assert.equal(coord.state().tmuxMetaReqId, 0)
  assert.equal(coord.state().lastFeedSession, null)
  assert.equal(coord.canAcceptFetch(preFbSeq), false, 'pre-fallback loadInfo must be invalidated')
  const postFbSeq = coord.beginFetch()
  const postFbReqId = h.beginSessionsFetch() // 5
  const plainS = { id: 's1', host_id: 10, persistence: 'none', no_mux: true, viewers: 1 }
  assert.equal(h.noteSessions([plainS], postFbReqId), true)
  const appliedPostFb = coord.acceptLoadInfo(postFbSeq, postFbReqId, true, plainS, liveTmux, 'gw-1')
  assert.equal(appliedPostFb?.persistence, 'none')
  assert.equal(coord.acceptLoadInfo(preFbSeq, preFbReqId, false, s1Initial, liveTmux, 'gw-1'), null)
}

// 3d. Real-time push on THIS session at the same sharedFeed.reqId right after loadInfo() succeeds.
{
  const h = makeSessionSeqHarness()
  const coord = createTerminalInfoCoordinator(h.currentSessionsReqSeq())
  const seq1 = coord.beginFetch()
  const reqId1 = h.beginSessionsFetch() // 1
  const s1 = { id: 's1', host_id: 10, persistence: 'tmux', mux_session: 'dev', state: 'running', viewers: 1 }
  const s2 = { id: 's2', host_id: 11, persistence: 'tmux', mux_session: 'other', state: 'running', viewers: 1 }

  const accepted = h.noteSessions([s1, s2], reqId1)
  assert.equal(accepted, true)
  const fromLoad = coord.acceptLoadInfo(seq1, reqId1, accepted, s1, { live: false, meta: null, instance: 'gw-1' }, 'gw-1')
  assert.equal(fromLoad?.state, 'running')
  assert.equal(coord.state().minFeedReqId, 0, 'acceptLoadInfo must not raise minFeedReqId above initial barrier')

  const fromFeedInit = coord.acceptSharedFeed(
    h.getFeed().reqId,
    h.getFeed().sessions.find((x) => x.id === 's1'),
    { live: false, meta: null, instance: 'gw-1' },
    h.getFeed().instance,
  )
  assert.equal(fromFeedInit, s1)

  // Push on ANOTHER session s2 at reqId=1 keeps s1 object reference unchanged -> returns null.
  const afterOtherPush = h.pushOtherSessionUpdate('s2', { state: 'reconnecting', reconnect_attempt: 1 })
  assert.equal(afterOtherPush.reqId, reqId1)
  assert.equal(afterOtherPush.sessions.find((x) => x.id === 's1'), s1)
  assert.equal(
    coord.acceptSharedFeed(
      afterOtherPush.reqId,
      afterOtherPush.sessions.find((x) => x.id === 's1'),
      { live: false, meta: null, instance: 'gw-1' },
      afterOtherPush.instance,
    ),
    null,
    'push on another session at same reqId must return null when s1 reference is unchanged',
  )

  // Real-time push on THIS session s1 at the SAME reqId=1 -> must be accepted.
  const afterSelfPush = h.pushOtherSessionUpdate('s1', { state: 'reconnecting', reconnect_attempt: 1 })
  assert.equal(afterSelfPush.reqId, reqId1)
  const merged = coord.acceptSharedFeed(
    afterSelfPush.reqId,
    afterSelfPush.sessions.find((x) => x.id === 's1'),
    { live: false, meta: null, instance: 'gw-1' },
    afterSelfPush.instance,
  )
  assert.ok(merged, 'real-time push on THIS session at same reqId after loadInfo must be accepted')
  assert.equal(merged.state, 'reconnecting')
  assert.equal(merged.reconnect_attempt, 1)
}

// 3e. Round-2 P1-1: Real foreground input-ack state machine (composerMultiline) —
//     while foreground input ack is pending (isMuxForegroundFresh === false),
//     wsTmuxLive stays true and protects WS pane %2 from pre-switch poll/loadInfo/self-push %1.
{
  const h = makeSessionSeqHarness('gw-1')
  const coord = createTerminalInfoCoordinator(h.currentSessionsReqSeq())
  const makeTmuxMeta = (pane, agent, scanSeq, fgInputSeq) => ({
    t: 'tmux',
    server_pid: '4242',
    session_id: '$1',
    focused_pane: pane,
    focused_agent: agent,
    scan_seq: scanSeq,
    fg_input_seq: fgInputSeq,
    workspaces: [
      {
        agents: [
          { pane_id: '%1', agent: 'claude', status: 'working' },
          { pane_id: '%2', agent: 'codex', status: 'working' },
        ],
      },
    ],
  })

  const meta1 = makeTmuxMeta('%1', 'claude', 1, 1)
  const meta2Unacked = makeTmuxMeta('%2', 'codex', 2, 1)

  let fgState = createMuxForegroundFreshness()
  fgState = onMuxHello(1)
  let wsTmuxLive = false
  let tmuxMeta = null
  let info = { id: 's1', host_id: 10, state: 'running', persistence: 'tmux', mux_session: 'dev', viewers: 1, meta: meta1 }

  const liveSnapshot = () => ({ live: wsTmuxLive, meta: tmuxMeta, instance: 'gw-1' })
  const computeChatTarget = () =>
    findTerminalChatTarget({
      sessionId: 's1',
      ended: false,
      herdr: null,
      meta: selectTerminalChatMeta({
        connected: true,
        liveTmux: liveSnapshot(),
        infoMeta: info?.meta,
        feedInstance: h.getFeed().instance,
      }),
    })

  // Step 1: initial shared feed & WS both report %1 (scan_seq=1, fg_input_seq=1).
  const req1 = h.beginSessionsFetch() // 1
  assert.equal(h.noteSessions([info], req1, 'gw-1'), true)
  info = coord.acceptSharedFeed(h.getFeed().reqId, h.getFeed().sessions[0], liveSnapshot(), h.getFeed().instance)
  fgState = onMuxSummary(fgState, meta1)
  assert.equal(isMuxForegroundFresh(fgState), true, 'initial summary matching helloInputSeq is fg-fresh')
  tmuxMeta = meta1
  wsTmuxLive = true
  coord.onTmuxMeta(h.currentSessionsReqSeq())
  assert.deepEqual(computeChatTarget(), { s: 's1', pane: '%1' })

  // Step 2: poll (reqId=2) and loadInfo (reqId=3) start BEFORE pane switch.
  const pollReqId = h.beginSessionsFetch() // 2
  const loadSeq = coord.beginFetch()
  const loadReqId = h.beginSessionsFetch() // 3

  // Step 3: user switches to %2 and presses Enter -> fg freshness becomes false,
  //         WS delivers %2 with scan_seq=2, fg_input_seq=1 (still unacked for input seq 2).
  fgState = onMuxTriggerInput(fgState)
  fgState = onMuxSummary(fgState, meta2Unacked)
  assert.equal(
    isMuxForegroundFresh(fgState),
    false,
    'foreground input-ack must remain false until summary covers requiredInputSeq',
  )
  tmuxMeta = meta2Unacked
  wsTmuxLive = true
  coord.onTmuxMeta(h.currentSessionsReqSeq())
  info = { ...info, meta: meta2Unacked }
  assert.equal(info.meta.focused_pane, '%2')
  assert.deepEqual(computeChatTarget(), { s: 's1', pane: '%2' })

  // Step 4: pre-switch shared poll (reqId=2) resolves with stale %1 (scan_seq=1).
  assert.equal(
    h.noteSessions([{ id: 's1', host_id: 10, state: 'running', persistence: 'tmux', mux_session: 'dev', viewers: 2, meta: meta1 }], pollReqId, 'gw-1'),
    true,
  )
  const afterPoll = coord.acceptSharedFeed(h.getFeed().reqId, h.getFeed().sessions[0], liveSnapshot(), h.getFeed().instance)
  assert.ok(afterPoll)
  info = afterPoll
  assert.equal(info.viewers, 2)
  assert.equal(info.meta.focused_pane, '%2', 'pre-switch poll must NOT roll back %2 while fg input ack is pending')
  assert.deepEqual(computeChatTarget(), { s: 's1', pane: '%2' }, 'chatTarget must stay %2 while fg input ack is pending')

  // Step 5: pre-switch loadInfo (reqId=3) resolves with stale %1 (scan_seq=1).
  const loadList = [{ id: 's1', host_id: 10, state: 'running', persistence: 'tmux', mux_session: 'dev', viewers: 3, meta: meta1 }]
  const loadAccepted = h.noteSessions(loadList, loadReqId, 'gw-1')
  const afterLoad = coord.acceptLoadInfo(loadSeq, loadReqId, loadAccepted, loadList[0], liveSnapshot(), 'gw-1')
  assert.ok(afterLoad)
  info = afterLoad
  assert.equal(info.viewers, 3)
  assert.equal(info.meta.focused_pane, '%2', 'pre-switch loadInfo must NOT roll back %2 while fg input ack is pending')
  assert.deepEqual(computeChatTarget(), { s: 's1', pane: '%2' })

  // Step 6: self session state push at same reqId=3 also keeps %2.
  const pushedSelf = h.pushOtherSessionUpdate('s1', { state: 'reconnecting', reconnect_attempt: 1 })
  const afterSelf = coord.acceptSharedFeed(pushedSelf.reqId, pushedSelf.sessions[0], liveSnapshot(), pushedSelf.instance)
  assert.ok(afterSelf)
  info = afterSelf
  assert.equal(info.state, 'reconnecting')
  assert.equal(info.meta.focused_pane, '%2', 'self push with stale meta must NOT roll back %2 while fg input ack is pending')
  assert.deepEqual(computeChatTarget(), { s: 's1', pane: '%2' })
}

// 3f. Round-2 P1-2: WebSocket reconnecting while HTTP sharedFeed advances +
//     same-instance higher scan_seq while connected + cross-instance guard.
{
  const h = makeSessionSeqHarness('gw-1')
  const coord = createTerminalInfoCoordinator(h.currentSessionsReqSeq())
  const makeTmuxMeta = (pane, agent, scanSeq) => ({
    t: 'tmux',
    server_pid: '7777',
    session_id: '$2',
    focused_pane: pane,
    focused_agent: agent,
    scan_seq: scanSeq,
    workspaces: [
      {
        id: '@1',
        label: 'main',
        agents: [
          { pane_id: '%1', agent: 'claude', status: 'working', title: '', cwd: '/tmp' },
          { pane_id: '%2', agent: 'codex', status: 'working', title: '', cwd: '/tmp' },
          { pane_id: '%3', agent: 'claude', status: 'working', title: '', cwd: '/tmp' },
        ],
      },
    ],
  })

  const meta1 = makeTmuxMeta('%1', 'claude', 1)
  const meta2 = makeTmuxMeta('%2', 'codex', 2)
  const meta3 = makeTmuxMeta('%3', 'claude', 3)

  let status = 'open'
  let wsTmuxLive = true
  let tmuxMeta = meta1
  let wsInstance = 'gw-1'
  let info = { id: 's1', host_id: 10, state: 'running', persistence: 'tmux', mux_session: 'dev', viewers: 1, meta: meta1 }

  const req1 = h.beginSessionsFetch() // 1
  assert.equal(h.noteSessions([info], req1, 'gw-1'), true)
  info = coord.acceptSharedFeed(
    h.getFeed().reqId,
    h.getFeed().sessions[0],
    { live: wsTmuxLive, meta: tmuxMeta, instance: wsInstance },
    h.getFeed().instance,
  )
  const initialFeedSession = h.getFeed().sessions[0]
  tmuxMeta = coord.acceptWsTmux(meta1, wsInstance, h.currentSessionsReqSeq())

  // WS disconnects -> enters 'reconnecting': revoke live WS precedence while preserving
  // lastFeedSession and latestTmux watermark/scan_seq.
  status = 'reconnecting'
  wsTmuxLive = false
  coord.onWsDisconnected()
  assert.equal(coord.state().lastFeedSession, initialFeedSession, 'onWsDisconnected must preserve lastFeedSession')
  assert.equal(coord.state().latestTmux?.wsLive, false, 'onWsDisconnected must mark latestTmux.wsLive = false')
  assert.equal(coord.state().latestTmux?.meta, meta1, 'onWsDisconnected must retain latestTmux.meta')

  // HTTP sharedFeed (reqId=2, then reqId=3) advances to %2 (scan_seq=2) while WS is reconnecting.
  h.beginSessionsFetch() // 2
  const req3 = h.beginSessionsFetch() // 3
  const s2 = { id: 's1', host_id: 10, state: 'running', persistence: 'tmux', mux_session: 'dev', viewers: 1, meta: meta2 }
  assert.equal(h.noteSessions([s2], req3, 'gw-1'), true)
  const appliedWhileReconnecting = coord.acceptSharedFeed(
    h.getFeed().reqId,
    h.getFeed().sessions[0],
    { live: wsTmuxLive, meta: tmuxMeta, instance: wsInstance },
    h.getFeed().instance,
  )
  assert.ok(appliedWhileReconnecting)
  info = appliedWhileReconnecting
  assert.equal(info.meta.focused_pane, '%2', 'HTTP sharedFeed must advance info.meta to %2 while WS is reconnecting')

  const selectedDisconnected = selectTerminalChatMeta({
    connected: status === 'open',
    liveTmux: { live: wsTmuxLive, meta: tmuxMeta, instance: wsInstance },
    infoMeta: info.meta,
    feedInstance: h.getFeed().instance,
  })
  assert.equal(selectedDisconnected?.focused_pane, '%2', 'selectTerminalChatMeta must return HTTP %2 when disconnected')
  assert.deepEqual(
    findTerminalChatTarget({ sessionId: 's1', ended: false, herdr: null, meta: selectedDisconnected }),
    { s: 's1', pane: '%2' },
    'chatTarget must advance to %2 while WS is reconnecting',
  )

  // Even while connected: true and wsTmuxLive: true (holding scan_seq=1 %1),
  // a same-instance HTTP summary with strictly higher scan_seq=3 (%3) wins!
  status = 'open'
  wsTmuxLive = true
  tmuxMeta = meta1
  assert.equal(
    preferTmuxMeta({ live: true, meta: meta1, instance: 'gw-1' }, meta3, 'gw-1', true)?.focused_pane,
    '%3',
    'preferTmuxMeta must adopt strictly higher same-instance scan_seq',
  )
  const selectedHigherScan = selectTerminalChatMeta({
    connected: true,
    liveTmux: { live: true, meta: meta1, instance: 'gw-1' },
    infoMeta: meta3,
    feedInstance: 'gw-1',
  })
  assert.equal(selectedHigherScan?.focused_pane, '%3', 'selectTerminalChatMeta must adopt strictly higher same-instance scan_seq')
  assert.deepEqual(
    findTerminalChatTarget({ sessionId: 's1', ended: false, herdr: null, meta: selectedHigherScan }),
    { s: 's1', pane: '%3' },
  )

  // Disconnected selectTerminalChatMeta still preserves strictly higher same-instance scan_seq
  // if liveTmux.meta was ahead of infoMeta.
  const selectedDisconnectedHigherWs = selectTerminalChatMeta({
    connected: false,
    liveTmux: { live: false, meta: meta3, instance: 'gw-1' },
    infoMeta: meta1,
    feedInstance: 'gw-1',
  })
  assert.equal(
    selectedDisconnectedHigherWs?.focused_pane,
    '%3',
    'selectTerminalChatMeta must not roll back to lower same-instance scan_seq after disconnect',
  )

  // Cross-instance guard: different gateway instances do not compare scan_seq across restarts.
  assert.equal(isSameTmuxIdentity(meta3, meta1, 'gw-1', 'gw-2'), false)
  assert.equal(
    preferTmuxMeta({ live: true, meta: meta3, instance: 'gw-1' }, meta1, 'gw-2', false)?.focused_pane,
    '%1',
    'newer HTTP response from restarted gateway instance must not be blocked by old instance scan_seq',
  )
  assert.equal(
    preferTmuxMeta({ live: true, meta: meta3, instance: 'gw-1' }, meta1, 'gw-2', true)?.focused_pane,
    '%3',
    'pre-watermark response from different instance stays protected when protectByReqSeq is true',
  )
}

// 3g. Round-3 P1-1 (using REAL transpiled agents.ts):
//     WS disconnects after advancing %1 -> %2; unrelated session state push keeps s1 ref unchanged
//     -> acceptSharedFeed skips it; pre-switch late HTTP poll (%1) is rejected from rolling back %2;
//     post-disconnect newer HTTP poll (%3, scan_seq=3) advances info.meta and chatTarget to %3.
{
  const { mod: realAgents, getSnap, resetHook } = await loadRealAgentsModule()
  realAgents.forgetSessions()
  realAgents.useSessionsFeed(false)

  const coord = createTerminalInfoCoordinator(realAgents.currentSessionsReqSeq())
  const makeTmuxMeta = (pane, agent, scanSeq) => ({
    t: 'tmux',
    server_pid: '8181',
    session_id: '$8',
    focused_pane: pane,
    focused_agent: agent,
    scan_seq: scanSeq,
    workspaces: [
      {
        id: '@1',
        label: 'main',
        agents: [
          { pane_id: '%1', agent: 'claude', status: 'working', title: '', cwd: '/tmp' },
          { pane_id: '%2', agent: 'codex', status: 'working', title: '', cwd: '/tmp' },
          { pane_id: '%3', agent: 'claude', status: 'working', title: '', cwd: '/tmp' },
        ],
      },
    ],
  })

  const meta1 = makeTmuxMeta('%1', 'claude', 1)
  const meta2 = makeTmuxMeta('%2', 'codex', 2)
  const meta3 = makeTmuxMeta('%3', 'claude', 3)

  let connected = true
  let wsTmuxLive = false
  let tmuxMeta = null
  let info = null

  const computeChatTarget = () =>
    findTerminalChatTarget({
      sessionId: 's1',
      ended: false,
      herdr: null,
      meta: selectTerminalChatMeta({
        connected,
        liveTmux: { live: wsTmuxLive, meta: tmuxMeta, instance: 'gw-1' },
        infoMeta: info?.meta,
        feedInstance: getSnap()?.instance,
      }),
    })

  // Step 1: HTTP poll reqId=1 caches %1 (scan_seq=1) for s1 alongside s2.
  const reqId1 = realAgents.beginSessionsFetch()
  const s1Initial = {
    id: 's1',
    host_id: 10,
    host_name: 'h10',
    state: 'running',
    persistence: 'tmux',
    mux_session: 'dev',
    viewers: 1,
    meta: meta1,
  }
  const s2Initial = {
    id: 's2',
    host_id: 11,
    host_name: 'h11',
    state: 'running',
    persistence: 'tmux',
    mux_session: 'other',
    viewers: 1,
  }
  assert.equal(
    realAgents.noteSessions([s1Initial, s2Initial], Date.now(), {
      reqId: reqId1,
      fetchedAt: Date.now(),
      instance: 'gw-1',
    }),
    true,
  )
  const snap1 = getSnap()
  assert.equal(snap1.reqId, reqId1)
  info = coord.acceptSharedFeed(
    snap1.reqId,
    snap1.sessions.find((x) => x.id === 's1'),
    { live: wsTmuxLive, meta: tmuxMeta, instance: 'gw-1' },
    snap1.instance,
  )
  assert.equal(info?.meta?.focused_pane, '%1')
  assert.deepEqual(computeChatTarget(), { s: 's1', pane: '%1' })

  // Step 2: pre-switch HTTP poll reqId=2 starts BEFORE WS delivers %2.
  const reqId2 = realAgents.beginSessionsFetch()

  // WS acceptWsTmux delivers %2 (scan_seq=2).
  const chosen2 = coord.acceptWsTmux(meta2, 'gw-1', realAgents.currentSessionsReqSeq())
  assert.equal(chosen2, meta2)
  wsTmuxLive = true
  tmuxMeta = chosen2
  info = { ...info, meta: chosen2 }
  assert.equal(info.meta.focused_pane, '%2')
  assert.deepEqual(computeChatTarget(), { s: 's1', pane: '%2' })

  // Step 3: WS disconnects (onWsDisconnected, connected=false, wsTmuxLive=false).
  connected = false
  wsTmuxLive = false
  coord.onWsDisconnected()
  assert.equal(coord.state().lastFeedSession, s1Initial, 'lastFeedSession must stay intact on disconnect')
  assert.equal(coord.state().latestTmux?.wsLive, false)
  assert.equal(coord.state().latestTmux?.meta, meta2)

  // Step 4: unrelated session s2 receives REAL applySessionStatePush -> s1 ref unchanged at reqId1.
  realAgents.applySessionStatePush({ session: 's2', host: 11, state: 'reconnecting', attempt: 1 })
  const snapAfterOtherPush = getSnap()
  assert.equal(snapAfterOtherPush.reqId, reqId1, 'applySessionStatePush keeps existing reqId')
  const s1AfterPush = snapAfterOtherPush.sessions.find((x) => x.id === 's1')
  const s2AfterPush = snapAfterOtherPush.sessions.find((x) => x.id === 's2')
  assert.equal(s2AfterPush?.state, 'reconnecting', 'real agents.ts push must update s2')
  assert.equal(s1AfterPush, s1Initial, 'real agents.ts push must keep s1 object reference unchanged')
  assert.equal(
    coord.acceptSharedFeed(
      snapAfterOtherPush.reqId,
      s1AfterPush,
      { live: wsTmuxLive, meta: tmuxMeta, instance: 'gw-1' },
      snapAfterOtherPush.instance,
    ),
    null,
    'acceptSharedFeed must return null for unchanged s1 ref after WS disconnect',
  )
  assert.equal(info.meta.focused_pane, '%2', 'info.meta must stay %2 after unrelated session push while disconnected')
  assert.deepEqual(computeChatTarget(), { s: 's1', pane: '%2' }, 'chatTarget must stay %2 after unrelated push')

  // Step 5: pre-switch late HTTP poll reqId=2 resolves after disconnect with stale %1 (scan_seq=1).
  assert.equal(
    realAgents.noteSessions(
      [{ ...s1Initial, viewers: 2, meta: meta1 }, s2AfterPush],
      Date.now(),
      { reqId: reqId2, fetchedAt: Date.now(), instance: 'gw-1' },
    ),
    true,
  )
  const snapLatePoll = getSnap()
  const afterLatePoll = coord.acceptSharedFeed(
    snapLatePoll.reqId,
    snapLatePoll.sessions.find((x) => x.id === 's1'),
    { live: wsTmuxLive, meta: tmuxMeta, instance: 'gw-1' },
    snapLatePoll.instance,
  )
  assert.ok(afterLatePoll, 'non-meta fields (viewers) from reqId=2 still apply')
  info = afterLatePoll
  assert.equal(info.viewers, 2)
  assert.equal(info.meta.focused_pane, '%2', 'late pre-switch HTTP poll after disconnect must NOT roll %2 back to %1')
  assert.deepEqual(computeChatTarget(), { s: 's1', pane: '%2' }, 'chatTarget must stay %2 after late poll')

  // Step 6: post-disconnect genuinely newer HTTP poll reqId=3 resolves with %3 (scan_seq=3) while still disconnected.
  const reqId3 = realAgents.beginSessionsFetch()
  assert.equal(
    realAgents.noteSessions(
      [{ ...s1Initial, viewers: 2, meta: meta3 }, s2AfterPush],
      Date.now(),
      { reqId: reqId3, fetchedAt: Date.now(), instance: 'gw-1' },
    ),
    true,
  )
  const snapNewerPoll = getSnap()
  const afterNewerPoll = coord.acceptSharedFeed(
    snapNewerPoll.reqId,
    snapNewerPoll.sessions.find((x) => x.id === 's1'),
    { live: wsTmuxLive, meta: tmuxMeta, instance: 'gw-1' },
    snapNewerPoll.instance,
  )
  assert.ok(afterNewerPoll)
  info = afterNewerPoll
  assert.equal(info.meta.focused_pane, '%3', 'post-disconnect newer HTTP poll (scan_seq=3) must advance info.meta to %3')
  assert.deepEqual(computeChatTarget(), { s: 's1', pane: '%3' }, 'chatTarget must advance to %3 while disconnected')

  // Also verify no-scan_seq legacy gateway behavior across disconnect:
  // pre-switch reqId <= atReqId protects %2, post-disconnect reqId > atReqId advances to %3.
  const legacyCoord = createTerminalInfoCoordinator(0)
  const legacyM1 = { t: 'tmux', focused_pane: '%1', focused_agent: 'claude', workspaces: meta1.workspaces }
  const legacyM2 = { t: 'tmux', focused_pane: '%2', focused_agent: 'codex', workspaces: meta2.workspaces }
  const legacyM3 = { t: 'tmux', focused_pane: '%3', focused_agent: 'claude', workspaces: meta3.workspaces }
  legacyCoord.acceptWsTmux(legacyM2, 'gw-1', 2)
  legacyCoord.onWsDisconnected()
  const legacyStale = legacyCoord.acceptSharedFeed(
    2,
    { id: 's1', host_id: 10, state: 'running', persistence: 'tmux', meta: legacyM1 },
    { live: false, meta: legacyM2, instance: 'gw-1' },
    'gw-1',
  )
  assert.equal(legacyStale?.meta?.focused_pane, '%2', 'without scan_seq, reqId <= atReqId stays protected after disconnect')
  const legacyFresh = legacyCoord.acceptSharedFeed(
    3,
    { id: 's1', host_id: 10, state: 'running', persistence: 'tmux', meta: legacyM3 },
    { live: false, meta: legacyM2, instance: 'gw-1' },
    'gw-1',
  )
  assert.equal(legacyFresh?.meta?.focused_pane, '%3', 'without scan_seq, !wsLive && reqId > atReqId advances to %3')

  resetHook()
  realAgents.forgetSessions()
}

// 3h. Round-3 P1-2: HTTP sharedFeed arrives FIRST with %3 (scan_seq=3) before delayed WS %2 (scan_seq=2):
//     onMuxSummary still advances fg_input_seq, while acceptWsTmux preserves %3 in tmuxMeta, info.meta,
//     and chatTarget — and chatTarget still stays %3 if WS disconnects right afterward.
{
  const h = makeSessionSeqHarness('gw-1')
  const coord = createTerminalInfoCoordinator(h.currentSessionsReqSeq())
  const makeTmuxMeta = (pane, agent, scanSeq, fgInputSeq) => ({
    t: 'tmux',
    server_pid: '9001',
    session_id: '$9',
    focused_pane: pane,
    focused_agent: agent,
    scan_seq: scanSeq,
    fg_input_seq: fgInputSeq,
    workspaces: [
      {
        id: '@1',
        label: 'main',
        agents: [
          { pane_id: '%1', agent: 'claude', status: 'working', title: '', cwd: '/tmp' },
          { pane_id: '%2', agent: 'codex', status: 'working', title: '', cwd: '/tmp' },
          { pane_id: '%3', agent: 'claude', status: 'working', title: '', cwd: '/tmp' },
        ],
      },
    ],
  })

  const meta1 = makeTmuxMeta('%1', 'claude', 1, 1)
  const meta2DelayedWs = makeTmuxMeta('%2', 'codex', 2, 2)
  const meta3Http = makeTmuxMeta('%3', 'claude', 3, 2)

  let connected = true
  let wsTmuxLive = false
  let tmuxMeta = null
  let fgState = onMuxHello(1)
  let info = { id: 's1', host_id: 10, state: 'running', persistence: 'tmux', mux_session: 'dev', viewers: 1, meta: meta1 }

  const computeChatTarget = () =>
    findTerminalChatTarget({
      sessionId: 's1',
      ended: false,
      herdr: null,
      meta: selectTerminalChatMeta({
        connected,
        liveTmux: { live: wsTmuxLive, meta: tmuxMeta, instance: 'gw-1' },
        infoMeta: info?.meta,
        feedInstance: h.getFeed().instance,
      }),
    })

  // Step 1: WS is on %1 (scan_seq=1, fg_input_seq=1).
  const req1 = h.beginSessionsFetch()
  assert.equal(h.noteSessions([info], req1, 'gw-1'), true)
  info = coord.acceptSharedFeed(
    h.getFeed().reqId,
    h.getFeed().sessions[0],
    { live: wsTmuxLive, meta: tmuxMeta, instance: 'gw-1' },
    h.getFeed().instance,
  )
  fgState = onMuxSummary(fgState, meta1)
  assert.equal(isMuxForegroundFresh(fgState), true)
  tmuxMeta = coord.acceptWsTmux(meta1, 'gw-1', h.currentSessionsReqSeq())
  wsTmuxLive = true
  info = { ...info, meta: tmuxMeta }
  assert.deepEqual(computeChatTarget(), { s: 's1', pane: '%1' })

  // Step 2: user triggers foreground input (requiring fg_input_seq >= 2); focus moves %2 -> %3.
  fgState = onMuxTriggerInput(fgState)
  assert.equal(isMuxForegroundFresh(fgState), false, 'input ack pending before WS frame with fg_input_seq=2')

  // Step 3: HTTP sharedFeed arrives FIRST with %3 (scan_seq=3).
  const req2 = h.beginSessionsFetch()
  const sHttp3 = { ...info, viewers: 2, meta: meta3Http }
  assert.equal(h.noteSessions([sHttp3], req2, 'gw-1'), true)
  const afterHttp3 = coord.acceptSharedFeed(
    h.getFeed().reqId,
    h.getFeed().sessions[0],
    { live: wsTmuxLive, meta: tmuxMeta, instance: 'gw-1' },
    h.getFeed().instance,
  )
  assert.ok(afterHttp3)
  info = afterHttp3
  assert.equal(info.meta.focused_pane, '%3', 'HTTP sharedFeed with scan_seq=3 must advance info.meta to %3')
  assert.equal(coord.state().latestTmux?.meta, meta3Http)
  assert.deepEqual(computeChatTarget(), { s: 's1', pane: '%3' }, 'chatTarget must advance to %3 on HTTP scan_seq=3')

  // Step 4: delayed WS frame %2 (scan_seq=2, fg_input_seq=2) arrives AFTER HTTP %3.
  fgState = onMuxSummary(fgState, meta2DelayedWs)
  assert.equal(isMuxForegroundFresh(fgState), true, 'raw WS frame must still advance fg_input_seq freshness')
  const chosenAfterDelayedWs = coord.acceptWsTmux(meta2DelayedWs, 'gw-1', h.currentSessionsReqSeq())
  assert.equal(chosenAfterDelayedWs, meta3Http, 'acceptWsTmux must preserve higher scan_seq=3 over delayed WS scan_seq=2')
  tmuxMeta = chosenAfterDelayedWs
  wsTmuxLive = !meta2DelayedWs.lost
  info = { ...info, meta: chosenAfterDelayedWs }
  assert.equal(tmuxMeta.focused_pane, '%3', 'tmuxMeta must stay %3 after delayed WS %2')
  assert.equal(info.meta.focused_pane, '%3', 'info.meta must stay %3 after delayed WS %2')
  assert.deepEqual(computeChatTarget(), { s: 's1', pane: '%3' }, 'chatTarget must stay %3 after delayed WS %2')

  // Step 5: WS disconnects right afterward -> chatTarget STILL stays %3!
  connected = false
  wsTmuxLive = false
  coord.onWsDisconnected()
  assert.deepEqual(computeChatTarget(), { s: 's1', pane: '%3' }, 'chatTarget must remain %3 after immediate disconnect')
}

// --- 4. Source & style contract checks ---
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
    /createTerminalInfoCoordinator<SessionInfo,\s*SessionInfo\['meta'\]>\(currentSessionsReqSeq\(\)\)/,
    'Terminal.tsx must initialize infoSyncRef via createTerminalInfoCoordinator(currentSessionsReqSeq())',
  )
  assert.match(
    termSrc,
    /useEffect\(\(\)\s*=>\s*\{\s*wsTmuxLiveRef\.current\s*=\s*false\s*setWsTmuxLive\(false\)\s*infoSyncRef\.current\?\.resetForSession\(currentSessionsReqSeq\(\)\)\s*\},\s*\[id\]\)/,
    'Terminal.tsx must reset wsTmuxLive and infoSyncRef on id change',
  )
  assert.match(
    termSrc,
    /onStatus:\s*\(st\)\s*=>\s*\{\s*if\s*\(st\s*!==\s*'open'\)\s*\{\s*wsTmuxLiveRef\.current\s*=\s*false\s*setWsTmuxLive\(false\)\s*infoSyncRef\.current\?\.onWsDisconnected\(\)\s*\}\s*setStatus\(st\)\s*\}/,
    'Terminal.tsx onStatus must revoke wsTmuxLive via infoSyncRef.onWsDisconnected() whenever status !== open',
  )
  assert.match(
    termSrc,
    /if\s*\(isSessionFallbackMeta\(m\)\)\s*\{\s*infoSyncRef\.current\?\.onFallback\(currentSessionsReqSeq\(\)\)/,
    'Terminal.tsx must notify infoSyncRef.onFallback on plain-shell fallback',
  )
  assert.match(
    termSrc,
    /if\s*\(m\.t\s*===\s*'tmux'\)\s*\{[\s\S]*?onMuxSummary\(tmuxFgFreshRef\.current,\s*sum\)[\s\S]*?const\s+chosen\s*=\s*infoSyncRef\.current\s*\?\s*infoSyncRef\.current\.acceptWsTmux\(sum,\s*helloInstance\.current,\s*currentSessionsReqSeq\(\)\)\s*:\s*sum[\s\S]*?wsTmuxLiveRef\.current\s*=\s*live[\s\S]*?tmuxMetaRef\.current\s*=\s*chosen[\s\S]*?setTmuxMeta\(chosen\)[\s\S]*?setInfo\(\(cur\)\s*=>\s*\(cur\s*\?\s*\{\s*\.\.\.cur,\s*meta:\s*chosen\s*\}\s*:\s*cur\)\)/,
    'Terminal.tsx must feed raw sum to onMuxSummary and route WS tmux summary through infoSyncRef.acceptWsTmux',
  )
  assert.match(
    termSrc,
    /onHello:[\s\S]*?wsTmuxLiveRef\.current\s*=\s*false[\s\S]*?infoSyncRef\.current\?\.onWsDisconnected\(\)[\s\S]*?setWsTmuxLive\(false\)/,
    'Terminal.tsx onHello must revoke wsTmuxLive via infoSyncRef.onWsDisconnected()',
  )
  assert.match(
    termSrc,
    /wsTmuxLiveRef\.current\s*=\s*false\s*infoSyncRef\.current\?\.onWsDisconnected\(\)\s*conn\.dispose\(\)/,
    'Terminal.tsx connection cleanup must call infoSyncRef.onWsDisconnected()',
  )
  assert.match(
    termSrc,
    /const\s+onRenamed\s*=[\s\S]*?currentSessionsReqSeq\(\)[\s\S]*?infoSyncRef\.current\?\.onRenamed\(reqSeq,\s*fetchSeq\)/,
    'Terminal.tsx must invalidate in-flight loadInfo and advance watermark on optimistic rename match',
  )
  assert.match(
    termSrc,
    /const\s+onRenamed\s*=[\s\S]*?infoSyncRef\.current\?\.onRenamed\(reqSeq,\s*fetchSeq\)\s*readSessionsNow\(\)/,
    'Terminal.tsx onRenamed must call readSessionsNow() after infoSyncRef.current?.onRenamed(reqSeq, fetchSeq)',
  )
  assert.match(
    termSrc,
    /const\s+sharedFeed\s*=\s*useSessionsFeed\(\s*active\s*&&\s*!watch\s*,\s*30000\s*\)/,
    'Terminal.tsx must subscribe via useSessionsFeed(active && !watch, 30000)',
  )
  assert.match(
    termSrc,
    /const\s+accepted\s*=\s*noteSessions\(list,\s*at,\s*\{\s*reqId,\s*fetchedAt,\s*instance,\s*signedIn:\s*gen\s*\}\)[\s\S]*?coord\.acceptLoadInfo\(\s*seq,\s*reqId,\s*accepted,\s*s,\s*\{\s*live:\s*wsTmuxLiveRef\.current,\s*meta:\s*tmuxMetaRef\.current,\s*instance:\s*helloInstance\.current,?\s*\},\s*instance,?\s*\)/,
    'Terminal.tsx loadInfo must gate setInfo/local cache on noteSessions acceptance and coordinator with wsTmuxLive + instance',
  )
  assert.match(
    termSrc,
    /infoSyncRef\.current\?\.acceptSharedFeed\(\s*sharedFeed\.reqId,\s*s,\s*\{\s*live:\s*wsTmuxLiveRef\.current,\s*meta:\s*tmuxMetaRef\.current,\s*instance:\s*helloInstance\.current,?\s*\},\s*sharedFeed\.instance,?\s*\)[\s\S]*?\[sharedFeed\.sessions,\s*sharedFeed\.reqId,\s*sharedFeed\.instance,\s*id,\s*watch\]/,
    'Terminal.tsx sharedFeed sync must gate via infoSyncRef.acceptSharedFeed with wsTmuxLive + sharedFeed.instance',
  )
  assert.match(
    termSrc,
    /findTerminalChatTarget\(\{\s*sessionId:\s*id,\s*ended,\s*herdr,\s*meta:\s*selectTerminalChatMeta\(\{\s*connected:\s*status\s*===\s*'open',\s*liveTmux:\s*\{\s*live:\s*wsTmuxLive,\s*meta:\s*tmuxMeta,\s*instance:\s*helloInstance\.current\s*\},\s*infoMeta:\s*info\?\.meta,\s*feedInstance:\s*sharedFeed\.instance,?\s*\}\),?\s*\}\),\s*\[id,\s*ended,\s*herdr,\s*status,\s*wsTmuxLive,\s*tmuxMeta,\s*sharedFeed\.instance,\s*info\?\.meta\]/,
    'Terminal.tsx chatTarget must select meta via selectTerminalChatMeta with status === open and wsTmuxLive',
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
  assert.match(shimmerBlock, /color:\s*var\(--term-fg\);/, '.convo-shimmer must use --term-fg for WCAG AA contrast at pulse minimum')
  assert.match(shimmerBlock, /animation:\s*convo-pulse\s+1\.2s/, '.convo-shimmer must use convo-pulse opacity animation')
  assert.match(shimmerBlock, /animation-play-state:\s*paused/, '.convo-shimmer must stay paused until data-run')
  assert.match(
    cssSrc,
    /\.convo-shimmer\[data-run\]\s*\{\s*animation-play-state:\s*running;\s*will-change:\s*opacity;\s*\}/,
    '.convo-shimmer[data-run] must enable running and will-change: opacity',
  )
  assert.ok(!cssSrc.includes('@keyframes convo-shimmer'), 'legacy background-position @keyframes convo-shimmer must be removed')
  assert.match(cssSrc, /\.term-root\.inactive\s+\.convo-shimmer\s*\{\s*animation-play-state:\s*paused\s*!important;\s*\}/)
  assert.match(cssSrc, /@keyframes\s+convo-pulse\s*\{\s*from\s*\{\s*opacity:\s*1;\s*\}\s*to\s*\{\s*opacity:\s*0\.63;\s*\}\s*\}/)
  assert.match(cssSrc, /@keyframes\s+convo-breathe\s*\{/)
  assert.match(
    cssSrc,
    /@media\s*\(prefers-reduced-motion:\s*reduce\)\s*\{[\s\S]*?\.convo-shimmer\s*\{[^}]*color:\s*var\(--term-fg\);/,
    'reduced-motion .convo-shimmer must also use --term-fg',
  )
}

console.log('test-perf-phase2: all tests passed')
