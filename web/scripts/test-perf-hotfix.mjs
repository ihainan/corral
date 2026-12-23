import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

async function loadTs(relPath) {
  const srcPath = fileURLToPath(new URL(relPath, import.meta.url))
  const src = readFileSync(srcPath, 'utf8')
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

const perf = await loadTs('../src/terminal/convoPerf.ts')
const sentSeen = await loadTs('../src/terminal/sentSeen.ts')

// 1. Tail windowing floor computation (Step 3B: INITIAL_VISIBLE_ITEMS = 100,
//    searchOpen no longer forces full mount).
assert.equal(perf.INITIAL_VISIBLE_ITEMS, 100, 'Step 3B: INITIAL_VISIBLE_ITEMS must be 100')
assert.equal(
  perf.computeRenderFloor({ listLength: 80, visibleTailCount: 100, searchOpen: false, unreadAt: -1 }),
  0,
  'lists within visibleTailCount must render from 0',
)
assert.equal(
  perf.computeRenderFloor({ listLength: 1000, visibleTailCount: 100, searchOpen: false, unreadAt: -1 }),
  900,
  'long list must hide items before listLength - visibleTailCount',
)
assert.equal(
  perf.computeRenderFloor({ listLength: 1000, visibleTailCount: 100, searchOpen: true, unreadAt: -1 }),
  900,
  'Step 3B: searchOpen must keep tail window floor instead of mounting all items',
)
assert.equal(
  perf.computeRenderFloor({ listLength: 1000, visibleTailCount: 100, searchOpen: false, unreadAt: 500 }),
  500,
  'unreadAt within 600 of tail must be included automatically',
)
assert.equal(
  perf.computeRenderFloor({ listLength: 1000, visibleTailCount: 100, searchOpen: false, unreadAt: 100 }),
  900,
  'unreadAt more than 600 from tail must not force full render',
)
assert.equal(
  perf.visibleTailCountForIndex(1000, 120, 100),
  900,
  'visibleTailCountForIndex must expand enough to include target + 20 margin',
)
assert.equal(
  perf.computeRenderFloor({
    listLength: 1000,
    visibleTailCount: perf.visibleTailCountForIndex(1000, 50, 100),
    searchOpen: true,
    unreadAt: -1,
    maxFloor: 30,
  }),
  30,
  'Step 3B: goTo search hit expands tail window on demand to mount target',
)
assert.equal(
  perf.computeRenderFloor({
    listLength: 1000,
    visibleTailCount: perf.visibleTailCountForIndex(1000, 50, 100),
    searchOpen: false,
    unreadAt: -1,
    maxFloor: 30,
  }),
  30,
  'Step 3B: closing search keeps pinned maxFloor at historical position',
)
// P1-5: 1000 -> 1001 append must NOT collapse mounted history when maxFloor is pinned.
assert.equal(
  perf.computeRenderFloor({ listLength: 1000, visibleTailCount: 100, searchOpen: false, unreadAt: 400 }),
  400,
  'initial open at 1000 with unreadAt=400 mounts from 400',
)
assert.equal(
  perf.computeRenderFloor({ listLength: 1001, visibleTailCount: 100, searchOpen: false, unreadAt: 400, allowUnreadWindow: false, maxFloor: 400 }),
  400,
  'P1-5: appending 1000 -> 1001 must not shrink floor back to 901 once reading from 400',
)
assert.equal(
  perf.computeRenderFloor({ listLength: 1030, visibleTailCount: 900, searchOpen: false, unreadAt: -1, maxFloor: 100 }),
  100,
  'P1-5: tail appends after jumping to e120 must keep pinned floor at 100',
)

// 2. DRAWN_MAX = 3, waiting-tab cap (at most 2 extra), and P2-4 upload protection.
assert.equal(perf.DRAWN_MAX, 3)
{
  const entries = [
    { tabId: 't1', seen: 100 }, // visible
    { tabId: 't2', seen: 90 },
    { tabId: 't3', seen: 80 },
    { tabId: 't4', seen: 70 },
    { tabId: 't5', seen: 60 },
  ]
  const evict = perf.selectDrawnTabEvictions(entries, new Set(['t1']), new Set())
  assert.deepEqual(evict, ['t5', 't4'], 'evicts oldest hidden tabs down to DRAWN_MAX=3')
}
{
  // 2 visible (split) + 4 hidden waiting tabs -> keeps 2 visible + 2 newest hidden waiting, evicts 2 oldest waiting.
  const entries = [
    { tabId: 'v1', seen: 200 },
    { tabId: 'v2', seen: 190 },
    { tabId: 'w1', seen: 180 },
    { tabId: 'w2', seen: 170 },
    { tabId: 'w3', seen: 160 },
    { tabId: 'w4', seen: 150 },
  ]
  const evict = perf.selectDrawnTabEvictions(
    entries,
    new Set(['v1', 'v2']),
    new Set(['w1', 'w2', 'w3', 'w4']),
  )
  assert.deepEqual(evict, ['w4', 'w3'], 'even with many waiting tabs, keeps at most 2 extra hidden waiting tabs')
}
{
  // Non-waiting hidden tabs are evicted before excess waiting tabs.
  const entries = [
    { tabId: 'v1', seen: 300 },
    { tabId: 'n1', seen: 290 },
    { tabId: 'w1', seen: 200 },
    { tabId: 'w2', seen: 190 },
    { tabId: 'w3', seen: 180 },
  ]
  const evict = perf.selectDrawnTabEvictions(
    entries,
    new Set(['v1']),
    new Set(['w1', 'w2', 'w3']),
  )
  assert.deepEqual(evict, ['n1', 'w3'], 'evicts non-waiting first, then excess waiting beyond cap 2')
}
{
  // P2-4: uploading hidden tabs are skipped during eviction until upload completes.
  const entries = [
    { tabId: 'v1', seen: 300 },
    { tabId: 'n1', seen: 200 },
    { tabId: 'n2', seen: 150 },
    { tabId: 'u1', seen: 50 }, // oldest, but actively uploading
  ]
  const evictWhileUploading = perf.selectDrawnTabEvictions(entries, new Set(['v1']), new Set(), 3, 2, new Set(['u1']))
  assert.deepEqual(evictWhileUploading, ['n2'], 'P2-4: skips oldest hidden tab while uploading')
  const evictAfterDone = perf.selectDrawnTabEvictions(entries, new Set(['v1']), new Set(), 3, 2, new Set())
  assert.deepEqual(evictAfterDone, ['u1'], 'P2-4: evicts tab normally once upload finishes')

  // Terminal tabs eviction also skips uploading tabs.
  const termKeptUploading = perf.selectMountedTerminalTabs(['t1', 't2'], 't3', new Set(['t1']), 2)
  assert.deepEqual(termKeptUploading, ['t1', 't3'], 'P2-4: terminal tab eviction skips uploading t1 and evicts t2')
  const termKeptAllProtected = perf.selectMountedTerminalTabs(['t1', 't2'], 't3', new Set(['t1', 't2']), 2)
  assert.deepEqual(termKeptAllProtected, ['t1', 't2', 't3'], 'P2-4: keeps all uploading terminal tabs temporarily')
  const termAfterFinish = perf.selectMountedTerminalTabs(['t1', 't2', 't3'], null, new Set(['t3']), 2)
  assert.deepEqual(termAfterFinish, ['t2', 't3'], 'P2-4: evicts oldest terminal tab once upload completes')
}

// 3. computeQuietTiming threshold scheduling (replaces 1 Hz top-level tick).
{
  const t0 = 1_700_000_000_000
  const idle = perf.computeQuietTiming({
    working: false,
    now: t0 + 100_000,
    changedAt: t0,
    since: t0,
    failing: false,
    quietAt: t0,
    hintAfterMs: 20_000,
    quietLongMs: 300_000,
  })
  assert.deepEqual(idle, { quiet: false, quietLong: 0, nextDelayMs: null })

  const beforeHint = perf.computeQuietTiming({
    working: true,
    now: t0 + 5_000,
    changedAt: t0,
    since: t0,
    failing: false,
    quietAt: t0,
    hintAfterMs: 20_000,
    quietLongMs: 300_000,
  })
  assert.equal(beforeHint.quiet, false)
  assert.equal(beforeHint.quietLong, 0)
  assert.equal(beforeHint.nextDelayMs, 15_010, 'schedules exactly at HINT_AFTER boundary')

  const afterHint = perf.computeQuietTiming({
    working: true,
    now: t0 + 25_000,
    changedAt: t0,
    since: t0,
    failing: false,
    quietAt: t0,
    hintAfterMs: 20_000,
    quietLongMs: 300_000,
  })
  assert.equal(afterHint.quiet, true)
  assert.equal(afterHint.quietLong, 0)
  assert.equal(afterHint.nextDelayMs, 275_010, 'schedules next wakeup at QUIET_LONG (5 min), not 1s')

  const afterQuietLong = perf.computeQuietTiming({
    working: true,
    now: t0 + 310_000,
    changedAt: t0,
    since: t0,
    failing: false,
    quietAt: t0,
    hintAfterMs: 20_000,
    quietLongMs: 300_000,
  })
  assert.equal(afterQuietLong.quiet, true)
  assert.equal(afterQuietLong.quietLong, 300_000)
  assert.equal(afterQuietLong.nextDelayMs, 50_010, 'after QUIET_LONG, wakes only once per minute')
}

// 4. recentUserEntrySlice clips 6,000-entry history to tail window while covering sent window.
{
  const baseMs = Date.parse('2026-12-20T00:00:00Z')
  const entries = Array.from({ length: 6000 }, (_, i) => ({
    role: i % 10 === 0 ? 'user' : 'assistant',
    seq: i + 1,
    ts: new Date(baseMs + i * 1000).toISOString(),
  }))
  const latestMs = baseMs + 5999 * 1000
  const sliced = sentSeen.recentUserEntrySlice(entries, [{ at: latestMs, after: 5999 }])
  assert.equal(sliced.length, 200, 'recent sent item only scans tail 200 entries instead of 6000')
  assert.equal(sliced[0].seq, 5801)

  // If 350 entries arrived after `after`, expands back to cover them without dropping matches.
  const burstSliced = sentSeen.recentUserEntrySlice(entries, [{ at: latestMs, after: 5650 }])
  assert.equal(burstSliced.length, 350)
  assert.equal(burstSliced[0].seq, 5651)

  // P1-2 regression: 202 entries where entry #1 is the delivered user turn, entry #2 has no
  // timestamp, and pending sent has after = -Infinity (reload / log rewrite). Must fall back
  // to full scan so pairSent matches the delivered turn instead of dropping it.
  const untimed202 = [
    { role: 'user', seq: 1, ts: new Date(baseMs).toISOString(), text: 'delivered prompt' },
    { role: 'assistant', seq: 2, text: 'untimestamped assistant reply' },
    ...Array.from({ length: 200 }, (_, i) => ({
      role: 'assistant',
      seq: i + 3,
      ts: new Date(baseMs + (i + 3) * 1000).toISOString(),
      text: `output-${i}`,
    })),
  ]
  const fallbackReload = sentSeen.recentUserEntrySlice(untimed202, [{ at: baseMs, after: -Infinity }])
  assert.equal(fallbackReload.length, 202, 'P1-2: after=-Infinity must fall back to full entries scan')
  const subs = fallbackReload
    .filter((e) => e.role === 'user')
    .map((e) => ({ key: e.seq, seq: e.seq, ts: e.ts, text: e.text }))
  const paired = sentSeen.pairSent([{ id: 1, text: 'delivered prompt', at: baseMs, after: -Infinity }], subs, new Set())
  assert.equal(paired.length, 1, 'P1-2: pairSent must match delivered turn after reload with untimestamped entry')

  // after <= 0 or non-monotonic seq must also fall back to full scan.
  const fallbackZero = sentSeen.recentUserEntrySlice(untimed202, [{ at: baseMs, after: 0 }])
  assert.equal(fallbackZero.length, 202, 'P1-2: after=0 must fall back to full entries scan')
  const nonMonotonic = entries.map((e) => ({ ...e }))
  nonMonotonic[0].seq = 99999
  const fallbackNonMono = sentSeen.recentUserEntrySlice(nonMonotonic, [{ at: latestMs, after: 5999 }])
  assert.equal(fallbackNonMono.length, 6000, 'P1-2: non-monotonic seq boundary must fall back to full scan')
}

// 4b. P1-1 regression: 5-step tmux pane-binding + history browse + Activity hide/show draft lifecycle.
{
  // Replicate AgentsChat's useSyncExternalStore + historyDraft model against drafts.ts store semantics.
  const store = new Map()
  const listeners = new Map()
  const getDraft = (k) => store.get(k) ?? ''
  const keepDraft = (k, v) => {
    const prev = store.get(k) ?? ''
    if (v) store.set(k, v)
    else store.delete(k)
    if (prev !== v) {
      for (const fn of [...(listeners.get(k) ?? [])]) fn()
    }
  }
  const subscribeDraftKey = (k, fn) => {
    let set = listeners.get(k)
    if (!set) {
      set = new Set()
      listeners.set(k, set)
    }
    set.add(fn)
    return () => set.delete(fn)
  }

  let draftKey = 'agents tmux1'
  let histPos = null
  let historyDraft = null
  let unsub = subscribeDraftKey(draftKey, () => {})
  const readVisibleDraft = () => (historyDraft && historyDraft.key === draftKey ? historyDraft.text : getDraft(draftKey))
  const setDraft = (s) => {
    histPos = null
    historyDraft = null
    keepDraft(draftKey, s)
  }
  const showSent = (h) => {
    if (h === null) {
      histPos = null
      historyDraft = null
      return
    }
    if (histPos === null) keepDraft(draftKey, readVisibleDraft())
    histPos = h
    historyDraft = { key: draftKey, text: h }
  }
  const switchDraftKey = (nextKey) => {
    unsub()
    draftKey = nextKey
    histPos = null
    historyDraft = null
    unsub = subscribeDraftKey(draftKey, () => {})
  }
  const hideActivity = () => {
    unsub()
    if (histPos !== null) historyDraft = null
    histPos = null
  }
  const showActivity = () => {
    unsub = subscribeDraftKey(draftKey, () => {})
  }

  // Step 1-2: initial baseKey -> pane binds -> draftKey changes.
  switchDraftKey('agents tmux1 %1')
  // Step 3: type 'hello', then browse history 'past'.
  setDraft('hello')
  showSent('past')
  assert.equal(readVisibleDraft(), 'past')
  assert.equal(getDraft('agents tmux1 %1'), 'hello')
  // Step 4: switch tab away (hide Activity) and switch back.
  hideActivity()
  showActivity()
  assert.equal(readVisibleDraft(), 'hello', 'P1-1: returning from hidden tab must restore stored pane draft, not empty baseKey')
  assert.equal(getDraft('agents tmux1 %1'), 'hello')
  // Step 5: type '!' -> appends to 'hello', never overwrites with '!'.
  setDraft(readVisibleDraft() + '!')
  assert.equal(readVisibleDraft(), 'hello!')
  assert.equal(getDraft('agents tmux1 %1'), 'hello!')

  // Hidden-period external draft update must be reflected immediately on resume (no stale snapshot).
  hideActivity()
  keepDraft('agents tmux1 %1', 'updated-while-hidden')
  showActivity()
  assert.equal(readVisibleDraft(), 'updated-while-hidden', 'P1-1: useSyncExternalStore reads live snapshot on Activity resume')

  // Static guard: verify ComposerBox subscribes full draft via useSyncExternalStore,
  // AgentChat subscribes only the low-frequency non-empty boolean, and no legacy setDraftShown remains.
  const agentsChatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
  const composerBoxIdx = agentsChatSrc.indexOf('const ComposerBox = memo(function ComposerBox(')
  const agentChatIdx = agentsChatSrc.indexOf('function AgentChat(')
  assert.ok(agentChatIdx > 0 && composerBoxIdx > agentChatIdx, 'ComposerBox must be colocated below AgentChat')
  const agentChatBody = agentsChatSrc.slice(agentChatIdx, composerBoxIdx)
  const composerBoxBody = agentsChatSrc.slice(composerBoxIdx)
  assert.match(composerBoxBody, /useSyncExternalStore\(subscribeStoredDraft,\s*getStoredDraft/, 'P1-1: ComposerBox must subscribe stored draft via useSyncExternalStore')
  assert.match(agentChatBody, /useSyncExternalStore\(subscribeHasDraft,\s*getHasNonEmptyDraft/, 'Step 4: AgentChat must subscribe only low-frequency non-empty boolean draft state')
  assert.doesNotMatch(agentChatBody, /useSyncExternalStore\(subscribeStoredDraft,\s*getStoredDraft/, 'Step 4: AgentChat must not subscribe full storedDraft text')
  assert.ok(!agentsChatSrc.includes('setDraftShown('), 'P1-1: legacy setDraftShown local mirror must be removed')
  assert.ok(!agentsChatSrc.includes('if (histPos.current !== null) setDraftShown(() => getDraft(draftKey))'), 'P1-1: stale cleanup closure must be removed')
}

// 5. fitComposer caches 29 style copies per (el, clientWidth) and skips getComputedStyle when width unchanged.
{
  let computedStyleCalls = 0
  const origDoc = globalThis.document
  const origGetCS = globalThis.getComputedStyle
  const appended = []
  const makeFakeTextarea = (clientWidth) => ({
    isConnected: true,
    clientWidth,
    clientHeight: 24,
    scrollHeight: 24,
    rows: 1,
    value: '',
    placeholder: '',
    tabIndex: 0,
    style: {},
    setAttribute() {},
  })
  const fakeCopy = makeFakeTextarea(300)
  fakeCopy.isConnected = false
  globalThis.document = {
    createElement: () => fakeCopy,
    body: {
      appendChild(node) {
        node.isConnected = true
        appended.push(node)
      },
    },
  }
  globalThis.getComputedStyle = () => {
    computedStyleCalls++
    return new Proxy({}, { get: (_t, prop) => `val-${String(prop)}` })
  }
  try {
    const autosizeSrc = readFileSync(fileURLToPath(new URL('../src/terminal/autosize.ts', import.meta.url)), 'utf8')
    const stripped = autosizeSrc.replace(/^import\s+.*from\s+['"]react['"];?\n/m, 'const useEffect = () => {};\n')
    const { outputText } = ts.transpileModule(stripped, {
      compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
    })
    const { fitComposer } = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
    const el = makeFakeTextarea(400)
    el.value = 'a'
    fitComposer(el, 200)
    assert.equal(computedStyleCalls, 1, 'initial fitComposer reads computed style once')
    el.value = 'ab'
    fitComposer(el, 200)
    el.value = 'abc'
    fitComposer(el, 200)
    assert.equal(computedStyleCalls, 1, 'typing at same width skips getComputedStyle completely')
    el.clientWidth = 360
    fitComposer(el, 200)
    assert.equal(computedStyleCalls, 2, 'width change invalidates style cache and refreshes computed style')
  } finally {
    globalThis.document = origDoc
    globalThis.getComputedStyle = origGetCS
  }
}

// 6. P1-N1 regression: suppressed .convo-held placeholders must never strand pendingGoToRef.
{
  const makeNode = ({ held = false, windowHeld = false, suppressedHeld = false, id = '' } = {}) => {
    const classes = new Set(held ? ['convo-held'] : ['convo-item'])
    const attrs = new Map()
    if (windowHeld) attrs.set('data-window-held', '')
    if (suppressedHeld) attrs.set('data-suppressed-held', '')
    return {
      id,
      classList: { contains: (c) => classes.has(c) },
      hasAttribute: (a) => attrs.has(a),
    }
  }

  let listLen = 1000
  let renderFloor = 800
  let visibleTailCount = 200
  let pendingGoTo = null
  let pendingLand = null
  let going = 0
  let stuck = false
  let pinnedCount = 0
  const placed = []
  const anchorRestores = []
  const suppressedIdx = new Set([999]) // Live work suppressed by running status bar.

  const buildKids = () =>
    Array.from({ length: listLen }, (_, i) => {
      const windowed = i < renderFloor
      const suppressed = !windowed && suppressedIdx.has(i)
      if (windowed || suppressed) {
        return makeNode({ held: true, windowHeld: windowed, suppressedHeld: suppressed, id: `e${i}` })
      }
      return makeNode({ held: false, id: `e${i}` })
    })

  const runAnchorEffect = () => {
    if (!stuck && !pendingGoTo && !pendingLand) {
      anchorRestores.push(renderFloor)
    }
  }

  const runPendingCommitEffect = (kids) => {
    const p = pendingGoTo
    if (!p) return
    if (p.n !== going) {
      pendingGoTo = null
      return
    }
    if (p.idx < renderFloor) {
      visibleTailCount = perf.visibleTailCountForIndex(listLen, p.idx, visibleTailCount)
      renderFloor = perf.computeRenderFloor({ listLength: listLen, visibleTailCount, searchOpen: false, unreadAt: -1 })
      return
    }
    const to = kids[p.idx]
    if (!to) {
      pendingGoTo = null
      return
    }
    if (to.classList.contains('convo-held')) {
      if (to.hasAttribute('data-window-held')) {
        visibleTailCount = perf.visibleTailCountForIndex(listLen, p.idx, visibleTailCount)
        renderFloor = perf.computeRenderFloor({ listLength: listLen, visibleTailCount, searchOpen: false, unreadAt: -1 })
        return
      }
      pendingGoTo = null
      if (suppressedIdx.has(p.idx)) {
        stuck = true
        pinnedCount++
      }
      return
    }
    pendingGoTo = null
    placed.push(to.id)
  }

  const onUserScroll = ({ ours = false, laidOut = false, drag = false, touch = false } = {}) => {
    const theirs = !ours && !laidOut
    if (!ours && (theirs || drag || touch)) {
      pendingGoTo = null
      pendingLand = null
    }
    if (theirs) stuck = false
  }
  const goTurn = () => {
    pendingGoTo = null
    pendingLand = null
  }
  const jump = () => {
    pendingGoTo = null
    pendingLand = null
  }

  // Case A: search click on suppressed live-work item (idx=999 >= renderFloor=800).
  pendingGoTo = { n: ++going, idx: 999 }
  runPendingCommitEffect(buildKids())
  assert.equal(pendingGoTo, null, 'P1-N1: suppressed live-work .convo-held must clear pendingGoToRef immediately')
  assert.equal(pinnedCount, 1, 'P1-N1: suppressed live-work jump aligns viewport to bottom runbar')

  // User scrolls up to history and triggers top-of-window expansion: anchor restore must NOT be blocked.
  onUserScroll({ ours: false, laidOut: false })
  assert.equal(stuck, false)
  renderFloor = 600
  runAnchorEffect()
  assert.deepEqual(anchorRestores, [600], 'P1-N1: scroll anchor restoration must run after suppressed goTo')

  // Later, tool finishes and item 999 mounts as a real ListItem: must NOT yank user back to bottom.
  suppressedIdx.delete(999)
  runPendingCommitEffect(buildKids())
  assert.deepEqual(placed, [], 'P1-N1: completing live tool must never fire a stale pendingGoTo jump')

  // Case B: search click on window-held item (idx=120 < renderFloor=600) waits for expansion, then lands.
  pendingGoTo = { n: ++going, idx: 120 }
  runPendingCommitEffect(buildKids())
  assert.notEqual(pendingGoTo, null, 'P1-N1: window-held target keeps pendingGoToRef while expanding')
  assert.ok(renderFloor <= 120, 'P1-N1: renderFloor expands to include idx=120')
  // Layout-driven scroll during expansion must NOT cancel pendingGoTo.
  onUserScroll({ ours: false, laidOut: true })
  assert.notEqual(pendingGoTo, null, 'P1-N1: layout scroll must not cancel in-flight window expansion goTo')
  runPendingCommitEffect(buildKids())
  assert.equal(pendingGoTo, null, 'P1-N1: pendingGoToRef clears once window-held target mounts')
  assert.deepEqual(placed, ['e120'])

  // Case C: user manual scroll, goTurn, and jump each cancel an in-flight pendingGoTo.
  pendingGoTo = { n: ++going, idx: 10 }
  onUserScroll({ ours: false, laidOut: false })
  assert.equal(pendingGoTo, null, 'P1-N1: manual scroll clears pendingGoToRef')

  pendingGoTo = { n: ++going, idx: 10 }
  goTurn()
  assert.equal(pendingGoTo, null, 'P1-N1: goTurn clears pendingGoToRef')

  pendingGoTo = { n: ++going, idx: 10 }
  jump()
  assert.equal(pendingGoTo, null, 'P1-N1: jump clears pendingGoToRef')

  // Static guard on web/src/terminal/Conversation.tsx.
  const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
  assert.match(
    convoSrc,
    /data-window-held=\{windowed \? '' : undefined\}/,
    'P1-N1: Conversation.tsx must mark window-held placeholders with data-window-held',
  )
  assert.match(
    convoSrc,
    /data-suppressed-held=\{!windowed \? '' : undefined\}/,
    'P1-N1: Conversation.tsx must mark suppressed placeholders with data-suppressed-held',
  )
  assert.ok(
    !convoSrc.includes("if (!to || to.classList.contains('convo-held')) return"),
    'P1-N1: legacy unguarded .convo-held early return must be removed',
  )
  assert.match(
    convoSrc,
    /if \(to\.classList\.contains\('convo-held'\)\) \{\s*if \(to\.hasAttribute\('data-window-held'\)\)/,
    'P1-N1: pendingGoTo commit effect must only wait on data-window-held placeholders',
  )
  assert.match(
    convoSrc,
    /const jump = useCallback\(\(dir: 1 \| -1\) => \{\s*upAfterOlder\.current = null\s*pendingGoToRef\.current = null/,
    'P1-N1: jump must clear pendingGoToRef unconditionally',
  )
  assert.match(
    convoSrc,
    /const goTurn = useCallback\(\s*\(key: string\) => \{\s*upAfterOlder\.current = null\s*pendingGoToRef\.current = null/,
    'P1-N1: goTurn must clear pendingGoToRef unconditionally',
  )
  assert.match(
    convoSrc,
    /if \(theirs \|\| g\.drag \|\| g\.touch\) \{\s*pendingGoToRef\.current = null\s*pendingLandRef\.current = null\s*\}/,
    'P1-N1: manual scroll must clear pendingGoToRef and pendingLandRef',
  )
}

console.log('perf-hotfix: all tests passed')
