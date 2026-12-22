import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const transpileToDataUrl = (relPath, patch = (s) => s) => {
  const raw = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  const { outputText } = ts.transpileModule(patch(raw), {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

const sentSeenUrl = transpileToDataUrl('../src/terminal/sentSeen.ts')
const newAgentPolicyUrl = transpileToDataUrl('../src/terminal/newAgentPolicy.ts')
const uxModUrl = transpileToDataUrl('../src/terminal/uxQueueProvisional.ts', (src) =>
  src
    .replace(/^import type .*$/gm, '')
    .replace(/from '\.\/sentSeen'/g, `from '${sentSeenUrl}'`)
    .replace(/from '\.\/newAgentPolicy'/g, `from '${newAgentPolicyUrl}'`),
)
const agentOrderUrl = transpileToDataUrl('../src/terminal/agentOrder.ts', (src) =>
  src.replace(/^import type .*$/gm, ''),
)

const {
  QUEUE_HANDOFF_GRACE_MS,
  QUEUED_CARRY_LEFT_TTL_MS,
  advanceQueueHandoffState,
  appendQueuedCarry,
  buildArrivingKeyUpgradeMap,
  buildEntriesWithArriving,
  buildUserEntrySubmissions,
  claimQueuedCarryEntries,
  computeMatchedPendingIds,
  isAgyPausedQueueState,
  isQueueHandoffActive,
  resolveEffectiveDisplayKey,
  resolveEffectiveSplitKeys,
  shouldShowConvoQueue,
  visibleArrivingBanners,
} = await import(uxModUrl)

const { matchMergedSent, pairSent, queueRows, sameOrTruncatedMessage } = await import(sentSeenUrl)
const { buildAgentGroups, normalizeProjectPath } = await import(agentOrderUrl)

const agentsChatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')

// ===========================================================================
// 7A: Cross-turn queue handoff grace & unified queue visibility
// ===========================================================================
{
  // 1. agy paused queue & no_log queue behavior stays intact.
  assert.equal(isAgyPausedQueueState('agy', 'idle'), true)
  assert.equal(isAgyPausedQueueState('agy', 'done'), true)
  assert.equal(isAgyPausedQueueState('agy', 'working'), false)
  assert.equal(isAgyPausedQueueState('claude', 'idle'), false)

  assert.equal(
    shouldShowConvoQueue({
      convoStatus: 'ready',
      agentKind: 'agy',
      agentStatus: 'idle',
      queuedCount: 1,
      queueHandoffActive: false,
    }),
    true,
    'agy idle with queued item must show paused queue',
  )
  assert.equal(
    shouldShowConvoQueue({
      convoStatus: 'none',
      agentKind: 'agy',
      agentStatus: 'done',
      queuedCount: 1,
      queueHandoffActive: false,
    }),
    true,
    'agy no_log status=none with queued item must show queue',
  )
  assert.equal(
    shouldShowConvoQueue({
      convoStatus: 'ready',
      agentKind: 'agy',
      agentStatus: 'idle',
      queuedCount: 0,
      queueHandoffActive: true,
    }),
    false,
    'empty queue never shows',
  )

  // 2. Non-agy active -> done/idle cross-turn handoff keeps <Queue> alive for 12s.
  const t0 = 1_700_000_000_000
  const queuedOne = [{ text: 'follow up after turn 1', ts: new Date(t0 - 20_000).toISOString() }]
  let st = advanceQueueHandoffState(null, {
    bindKey: 'w1:p1 100 1 s1',
    convoStatus: 'ready',
    agentKind: 'claude',
    agentStatus: 'working',
    agentExited: false,
    queued: queuedOne,
    hasPending: false,
    interrupted: false,
    nowMs: t0,
  })
  assert.equal(st.wasActiveWithQueue, true)
  assert.equal(
    shouldShowConvoQueue({
      convoStatus: 'ready',
      agentKind: 'claude',
      agentStatus: 'working',
      queuedCount: 1,
      queueHandoffActive: false,
    }),
    true,
  )

  // Even after a 20-minute working turn, flipping working -> done starts the full 12s grace window.
  const tEnd = t0 + 20 * 60 * 1000
  st = advanceQueueHandoffState(st, {
    bindKey: 'w1:p1 100 1 s1',
    convoStatus: 'ready',
    agentKind: 'claude',
    agentStatus: 'done',
    agentExited: false,
    queued: queuedOne,
    hasPending: false,
    interrupted: false,
    nowMs: tEnd,
  })
  assert.equal(st.until, tEnd + QUEUE_HANDOFF_GRACE_MS)
  const activeAt3s = isQueueHandoffActive(st, {
    bindKey: 'w1:p1 100 1 s1',
    agentKind: 'claude',
    agentExited: false,
    interrupted: false,
    nowMs: tEnd + 3_000,
  })
  assert.equal(activeAt3s, true)
  assert.equal(
    shouldShowConvoQueue({
      convoStatus: 'ready',
      agentKind: 'claude',
      agentStatus: 'done',
      queuedCount: 1,
      queueHandoffActive: activeAt3s,
    }),
    true,
    'non-agy done within 12s handoff grace must keep <Queue> visible',
  )

  // Unrelated re-render at +5s keeps the same deadline (does not extend indefinitely).
  st = advanceQueueHandoffState(st, {
    bindKey: 'w1:p1 100 1 s1',
    convoStatus: 'ready',
    agentKind: 'claude',
    agentStatus: 'idle',
    agentExited: false,
    queued: queuedOne,
    hasPending: false,
    interrupted: false,
    nowMs: tEnd + 5_000,
  })
  assert.equal(st.until, tEnd + QUEUE_HANDOFF_GRACE_MS)

  // At +12s stationary in idle/done, grace expires automatically (no permanently stuck stale queue).
  const tExpired = tEnd + QUEUE_HANDOFF_GRACE_MS
  st = advanceQueueHandoffState(st, {
    bindKey: 'w1:p1 100 1 s1',
    convoStatus: 'ready',
    agentKind: 'claude',
    agentStatus: 'idle',
    agentExited: false,
    queued: queuedOne,
    hasPending: false,
    interrupted: false,
    nowMs: tExpired,
  })
  assert.equal(st.until, 0)
  const activeExpired = isQueueHandoffActive(st, {
    bindKey: 'w1:p1 100 1 s1',
    agentKind: 'claude',
    agentExited: false,
    interrupted: false,
    nowMs: tExpired,
  })
  assert.equal(activeExpired, false)
  assert.equal(
    shouldShowConvoQueue({
      convoStatus: 'ready',
      agentKind: 'claude',
      agentStatus: 'idle',
      queuedCount: 1,
      queueHandoffActive: activeExpired,
    }),
    false,
    'after 12s grace expires while still idle, <Queue> must hide',
  )

  // 3. Once next turn consumes convo.queued (queuedCount === 0), <Queue> hides immediately.
  assert.equal(
    shouldShowConvoQueue({
      convoStatus: 'ready',
      agentKind: 'claude',
      agentStatus: 'done',
      queuedCount: 0,
      queueHandoffActive: true,
    }),
    false,
  )

  // 4. Optimistic pending send while working -> agent flips done before convo.queued arrives -> then convo.queued arrives.
  let stPending = advanceQueueHandoffState(null, {
    bindKey: 'b-opt',
    convoStatus: 'ready',
    agentKind: 'opencode',
    agentStatus: 'working',
    agentExited: false,
    queued: [],
    hasPending: true,
    interrupted: false,
    nowMs: t0,
  })
  stPending = advanceQueueHandoffState(stPending, {
    bindKey: 'b-opt',
    convoStatus: 'ready',
    agentKind: 'opencode',
    agentStatus: 'done',
    agentExited: false,
    queued: [],
    hasPending: true,
    interrupted: false,
    nowMs: t0 + 1000,
  })
  assert.equal(stPending.until, t0 + 1000 + QUEUE_HANDOFF_GRACE_MS)
  stPending = advanceQueueHandoffState(stPending, {
    bindKey: 'b-opt',
    convoStatus: 'ready',
    agentKind: 'opencode',
    agentStatus: 'done',
    agentExited: false,
    queued: [{ text: 'queued via opencode' }],
    hasPending: false,
    interrupted: false,
    nowMs: t0 + 1500,
  })
  assert.equal(
    isQueueHandoffActive(stPending, {
      bindKey: 'b-opt',
      agentKind: 'opencode',
      agentExited: false,
      interrupted: false,
      nowMs: t0 + 2000,
    }),
    true,
  )

  // 5. User Stop (recentInterrupt) and agentExited immediately cancel handoff grace.
  const stInterrupted = advanceQueueHandoffState(stPending, {
    bindKey: 'b-opt',
    convoStatus: 'ready',
    agentKind: 'opencode',
    agentStatus: 'done',
    agentExited: false,
    queued: [{ text: 'queued via opencode' }],
    hasPending: false,
    interrupted: true,
    nowMs: t0 + 2100,
  })
  assert.equal(stInterrupted.until, 0)
  assert.equal(
    isQueueHandoffActive(stPending, {
      bindKey: 'b-opt',
      agentKind: 'opencode',
      agentExited: false,
      interrupted: true,
      nowMs: t0 + 2100,
    }),
    false,
    'active interrupt must immediately disable handoff grace',
  )
  assert.equal(
    isQueueHandoffActive(stPending, {
      bindKey: 'b-opt',
      agentKind: 'opencode',
      agentExited: true,
      interrupted: false,
      nowMs: t0 + 2100,
    }),
    false,
    'exited agent must immediately disable handoff grace',
  )
  assert.equal(
    shouldShowConvoQueue({
      convoStatus: 'ready',
      agentKind: 'opencode',
      agentStatus: 'done',
      agentExited: true,
      queuedCount: 1,
      queueHandoffActive: true,
    }),
    false,
    'exited non-agy agent must not show handoff queue',
  )

  // 6. Opening an already-idle session with a 2-hour-old abandoned .jsonl enqueue must NOT trigger grace.
  const abandoned = [{ text: 'abandoned after ctrl-c', ts: new Date(t0 - 2 * 60 * 60 * 1000).toISOString() }]
  let stOld = advanceQueueHandoffState(null, {
    bindKey: 'b-old',
    convoStatus: 'loading',
    agentKind: 'claude',
    agentStatus: 'idle',
    agentExited: false,
    queued: [],
    hasPending: false,
    interrupted: false,
    nowMs: t0,
  })
  stOld = advanceQueueHandoffState(stOld, {
    bindKey: 'b-old',
    convoStatus: 'ready',
    agentKind: 'claude',
    agentStatus: 'idle',
    agentExited: false,
    queued: abandoned,
    hasPending: false,
    interrupted: false,
    nowMs: t0 + 200,
  })
  assert.equal(stOld.until, 0, 'loading -> first ready with old abandoned queue must not activate grace')
  assert.equal(
    shouldShowConvoQueue({
      convoStatus: 'ready',
      agentKind: 'claude',
      agentStatus: 'idle',
      queuedCount: 1,
      queueHandoffActive: false,
    }),
    false,
  )

  // 7. Switching to a done session whose queued item timestamp is 3s old activates grace for remaining 9s.
  const freshQueued = [{ text: 'just queued', ts: new Date(t0 - 3_000).toISOString() }]
  const stFresh = advanceQueueHandoffState(null, {
    bindKey: 'b-fresh',
    convoStatus: 'ready',
    agentKind: 'claude',
    agentStatus: 'done',
    agentExited: false,
    queued: freshQueued,
    hasPending: false,
    interrupted: false,
    nowMs: t0,
  })
  assert.equal(stFresh.until, t0 + 9_000)
  assert.equal(
    isQueueHandoffActive(stFresh, {
      bindKey: 'b-fresh',
      agentKind: 'claude',
      agentExited: false,
      interrupted: false,
      nowMs: t0 + 8_999,
    }),
    true,
  )
  assert.equal(
    isQueueHandoffActive(stFresh, {
      bindKey: 'b-fresh',
      agentKind: 'claude',
      agentExited: false,
      interrupted: false,
      nowMs: t0 + 9_000,
    }),
    false,
  )

  // 8. Switching bindKey clears previous bind's grace immediately.
  assert.equal(
    isQueueHandoffActive(stFresh, {
      bindKey: 'b-other',
      agentKind: 'claude',
      agentExited: false,
      interrupted: false,
      nowMs: t0 + 1_000,
    }),
    false,
  )
}

// ===========================================================================
// 7B: Render-time synchronous deduplication for `shownSent`
// ===========================================================================
{
  const bindKey = 'w1:p1 200 10 sess-1'
  const zeroKey = 'w1:p1 200 10 00000000-0000-0000-0000-000000000000'
  const now = Date.parse('2026-12-22T10:00:00Z')
  const laterTs = '2026-12-22T10:00:02Z'

  // 1. Single text entry arriving in convo.entries immediately matches without mutating external `used`.
  {
    const used = new Set([5])
    const sent = [{ id: 101, text: 'fix the bug', bind: bindKey, after: 10, gen: 1, at: now }]
    const matched = computeMatchedPendingIds({
      convoStatus: 'ready',
      convoGen: 1,
      convoEntries: [{ role: 'user', seq: 11, ts: laterTs, parts: [{ kind: 'text', text: 'fix the bug' }] }],
      convoQueued: [],
      agy: false,
      queueShown: false,
      bindKey,
      zeroKey,
      sent,
      used,
    })
    assert.deepEqual([...matched], [101])
    assert.deepEqual([...used], [5], 'computeMatchedPendingIds must NEVER mutate external used Set')
  }

  // 2. Image entry (concrete path with space + text) matches immediately on frame 1.
  {
    const sent = [{ id: 102, text: '"/tmp/my pic.png" look at this', bind: bindKey, after: 10, gen: 1, at: now }]
    const matched = computeMatchedPendingIds({
      convoStatus: 'ready',
      convoGen: 1,
      convoEntries: [
        {
          role: 'user',
          seq: 12,
          ts: laterTs,
          parts: [
            { kind: 'image', path: '/tmp/my pic.png' },
            { kind: 'text', text: 'look at this' },
          ],
        },
      ],
      convoQueued: [],
      agy: false,
      queueShown: false,
      bindKey,
      zeroKey,
      sent,
    })
    assert.deepEqual([...matched], [102])
  }

  // 3. Queued message matches ONLY when queueShown is true (never hides pending if <Queue> is hidden).
  {
    const sent = [{ id: 103, text: 'queued prompt', bind: bindKey, after: 10, gen: 1, at: now }]
    const queued = [{ text: 'queued prompt', ts: laterTs }]
    const matchedHidden = computeMatchedPendingIds({
      convoStatus: 'ready',
      convoGen: 1,
      convoEntries: [],
      convoQueued: queued,
      agy: false,
      queueShown: false,
      bindKey,
      zeroKey,
      sent,
    })
    assert.deepEqual([...matchedHidden], [], 'must not drop pending send when <Queue> is hidden')

    const matchedVisible = computeMatchedPendingIds({
      convoStatus: 'ready',
      convoGen: 1,
      convoEntries: [],
      convoQueued: queued,
      agy: false,
      queueShown: true,
      bindKey,
      zeroKey,
      sent,
    })
    assert.deepEqual([...matchedVisible], [103], 'must drop pending send synchronously on frame 1 when <Queue> is visible')
  }

  // 4. agy status='none' with visible queued item reconciles synchronously.
  {
    const sent = [{ id: 104, text: 'agy early queue', bind: zeroKey, after: 0, gen: 1, at: now }]
    const matched = computeMatchedPendingIds({
      convoStatus: 'none',
      convoGen: 1,
      convoEntries: [],
      convoQueued: [{ text: 'agy early queue' }],
      agy: true,
      queueShown: true,
      bindKey,
      zeroKey,
      sent,
    })
    assert.deepEqual([...matched], [104])
  }

  // 5. Duplicate identical text sends: 1 logged entry consumes ONLY the 1st pending send, never the 2nd;
  //    and already-used seq in `used` never consumes a newly sent identical message after gen reset.
  {
    const sent = [
      { id: 201, text: 'continue', bind: bindKey, after: 10, gen: 1, at: now },
      { id: 202, text: 'continue', bind: bindKey, after: 10, gen: 1, at: now + 500 },
    ]
    const entries = [{ role: 'user', seq: 11, ts: laterTs, parts: [{ kind: 'text', text: 'continue' }] }]
    const matched = computeMatchedPendingIds({
      convoStatus: 'ready',
      convoGen: 1,
      convoEntries: entries,
      convoQueued: [],
      agy: false,
      queueShown: false,
      bindKey,
      zeroKey,
      sent,
      used: new Set(),
    })
    assert.deepEqual([...matched], [201], 'single logged turn must only consume first identical pending send')

    // After effect commits seq=11 into `used` and removes 201, even if gen changes (after -> -Infinity), 202 stays visible.
    const usedAfter = new Set([11])
    const sent2 = [{ id: 202, text: 'continue', bind: bindKey, after: 10, gen: 1, at: now + 500 }]
    const matchedAfter = computeMatchedPendingIds({
      convoStatus: 'ready',
      convoGen: 2,
      convoEntries: entries,
      convoQueued: [],
      agy: false,
      queueShown: false,
      bindKey,
      zeroKey,
      sent: sent2,
      used: usedAfter,
    })
    assert.deepEqual([...matchedAfter], [], 'already-used submission must not match second unlogged identical send')
    assert.equal(sent2[0].gen, 1, 'must not mutate caller sent items')
  }

  // 6. Codex `unqueued` consecutive-run merge reconciles all items in the run without touching unrelated ones.
  {
    const sent = [
      { id: 301, text: 'first part', bind: bindKey, after: 10, gen: 1, at: now, unqueued: true },
      { id: 302, text: 'second part', bind: bindKey, after: 10, gen: 1, at: now + 100, unqueued: true },
      { id: 303, text: 'third unrelated', bind: bindKey, after: 10, gen: 1, at: now + 200, unqueued: true },
    ]
    const matched = computeMatchedPendingIds({
      convoStatus: 'ready',
      convoGen: 1,
      convoEntries: [{ role: 'user', seq: 15, ts: laterTs, parts: [{ kind: 'text', text: 'first part\nsecond part' }] }],
      convoQueued: [],
      agy: false,
      queueShown: false,
      bindKey,
      zeroKey,
      sent,
    })
    assert.deepEqual([...matched].sort((a, b) => a - b), [301, 302])
  }

  // 7. Multi-message merged turn (`matchMergedSent`) consumes exact merged group and leaves extra duplicate pending.
  {
    const sent = [
      { id: 401, text: 'alpha', bind: bindKey, after: 10, gen: 1, at: now },
      { id: 402, text: 'beta', bind: bindKey, after: 10, gen: 1, at: now + 100 },
      { id: 403, text: 'beta', bind: bindKey, after: 10, gen: 1, at: now + 200 },
    ]
    const matched = computeMatchedPendingIds({
      convoStatus: 'ready',
      convoGen: 1,
      convoEntries: [{ role: 'user', seq: 20, ts: laterTs, parts: [{ kind: 'text', text: 'alpha\nbeta' }] }],
      convoQueued: [],
      agy: true,
      queueShown: false,
      bindKey,
      zeroKey,
      sent,
    })
    assert.deepEqual([...matched].sort((a, b) => a - b), [401, 402])
  }

  // 8. P1 regression (different-text B protection):
  //    A ("msg A") is reconciled via convo.queued during 12s done handoff grace,
  //    then B ("msg B", 409 unknownResult) stays pending in `sent`. When A
  //    dequeues to `seq = 3`, A's carry claims `seq = 3` so B is NEVER falsely
  //    deleted in render-time `computeMatchedPendingIds` or commit-time `pairSent`.
  {
    const t0 = now
    const used = new Set()
    let carry = []
    const qSubsA = queueRows([{ text: 'msg A', ts: new Date(t0 + 500).toISOString() }])
    const sentA = [{ id: 501, text: 'msg A', bind: bindKey, after: 2, gen: 1, at: t0 }]

    // Step 1: A matches convo.queued during done handoff grace (queueShown=true).
    const firstPairs = pairSent(sentA, qSubsA, used)
    assert.equal(firstPairs.length, 1)
    assert.equal(firstPairs[0].s.seq, undefined)
    used.add(firstPairs[0].s.key)
    carry = appendQueuedCarry(carry, {
      id: firstPairs[0].p.id,
      text: firstPairs[0].p.text,
      after: firstPairs[0].p.after,
      afterTs: firstPairs[0].p.afterTs,
      at: firstPairs[0].p.at,
      queueKey: firstPairs[0].s.key,
    })

    // Step 2: B ("msg B", unknownResult) stays in `sent` with old `after: 2`.
    const sentB = [{ id: 502, text: 'msg B', bind: bindKey, after: 2, gen: 1, at: t0 + 1000, unknownResult: true }]

    // Step 3: Next turn starts, A dequeues into convo.entries as seq=3.
    const entriesAfterDequeue = [{ role: 'user', seq: 3, ts: new Date(t0 + 2000).toISOString(), parts: [{ kind: 'text', text: 'msg A' }] }]

    // Render-time check: B MUST NOT be matched/hidden; external `used` and `carry` stay untouched.
    const usedSnap = [...used]
    const matchedRender = computeMatchedPendingIds({
      convoStatus: 'ready',
      convoGen: 1,
      convoEntries: entriesAfterDequeue,
      convoQueued: [],
      agy: false,
      queueShown: false,
      bindKey,
      zeroKey,
      sent: sentB,
      used,
      queuedCarry: carry,
      nowMs: t0 + 2100,
    })
    assert.deepEqual([...matchedRender], [], 'dequeued A (seq=3) must NOT falsely hide pending unknownResult B')
    assert.deepEqual([...used], usedSnap, 'render-time check must not mutate external used')

    // Commit-time reconciliation: claimQueuedCarryEntries claims seq=3 and consumes A from carry; pairSent skips seq=3.
    const entrySubs = buildUserEntrySubmissions(entriesAfterDequeue)
    const claimed = claimQueuedCarryEntries({
      carry,
      entrySubs,
      allQueueSubs: [],
      used,
      nowMs: t0 + 2100,
    })
    assert.deepEqual([...claimed.claimedKeys], [3])
    assert.equal(claimed.nextCarry.length, 0)
    for (const ck of claimed.claimedKeys) used.add(ck)
    carry = claimed.nextCarry
    assert.deepEqual(pairSent(sentB, entrySubs, used), [], 'commit-time pairSent must preserve pending B')

    // Step 4: When B genuinely lands as seq=4, B reconciles normally.
    const entriesWithB = [
      ...entriesAfterDequeue,
      { role: 'user', seq: 4, ts: new Date(t0 + 4000).toISOString(), parts: [{ kind: 'text', text: 'msg B' }] },
    ]
    const matchedB = computeMatchedPendingIds({
      convoStatus: 'ready',
      convoGen: 1,
      convoEntries: entriesWithB,
      convoQueued: [],
      agy: false,
      queueShown: false,
      bindKey,
      zeroKey,
      sent: sentB,
      used,
      queuedCarry: carry,
      nowMs: t0 + 4100,
    })
    assert.deepEqual([...matchedB], [502], 'B must reconcile once its own entry (seq=4) lands')
  }

  // 9. P1 regression (same-text duplicate send protection):
  //    A ("ping") consumed via queue -> B ("ping", unknownResult) added before A dequeues ->
  //    A lands as seq=3 (only 1 "ping") -> seq=3 claims A, B stays pending until 2nd "ping" (seq=4).
  {
    const t0 = now
    const used = new Set()
    const qSubsA = queueRows([{ text: 'ping', ts: new Date(t0 + 200).toISOString() }])
    used.add(qSubsA[0].key)
    let carry = [
      { id: 601, text: 'ping', after: 2, at: t0, queueKey: qSubsA[0].key },
    ]
    const sentB = [{ id: 602, text: 'ping', bind: bindKey, after: 2, gen: 1, at: t0 + 800, unknownResult: true }]
    const entriesOnePing = [{ role: 'user', seq: 3, ts: new Date(t0 + 1500).toISOString(), parts: [{ kind: 'text', text: 'ping' }] }]

    const matchedOne = computeMatchedPendingIds({
      convoStatus: 'ready',
      convoGen: 1,
      convoEntries: entriesOnePing,
      convoQueued: [],
      agy: false,
      queueShown: false,
      bindKey,
      zeroKey,
      sent: sentB,
      used,
      queuedCarry: carry,
      nowMs: t0 + 1600,
    })
    assert.deepEqual([...matchedOne], [], 'single dequeued "ping" (seq=3) must claim A, keeping duplicate B pending')

    // Commit seq=3 claim for A:
    const claimed = claimQueuedCarryEntries({
      carry,
      entrySubs: buildUserEntrySubmissions(entriesOnePing),
      allQueueSubs: [],
      used,
      nowMs: t0 + 1600,
    })
    assert.deepEqual([...claimed.claimedKeys], [3])
    for (const ck of claimed.claimedKeys) used.add(ck)
    carry = claimed.nextCarry
    assert.equal(carry.length, 0)

    // Second "ping" lands as seq=4 -> now B reconciles!
    const entriesTwoPings = [
      ...entriesOnePing,
      { role: 'user', seq: 4, ts: new Date(t0 + 3000).toISOString(), parts: [{ kind: 'text', text: 'ping' }] },
    ]
    const matchedTwo = computeMatchedPendingIds({
      convoStatus: 'ready',
      convoGen: 1,
      convoEntries: entriesTwoPings,
      convoQueued: [],
      agy: false,
      queueShown: false,
      bindKey,
      zeroKey,
      sent: sentB,
      used,
      queuedCarry: carry,
      nowMs: t0 + 3100,
    })
    assert.deepEqual([...matchedTwo], [602], 'second "ping" (seq=4) must reconcile B')
  }

  // 10. P1 regression (terminal queue cancel -> 15s TTL eviction):
  //     A reconciled via queue, then cancelled in terminal (queue empties, no entry written).
  //     After > 15s carry auto-evicts so a fresh resend C ("msg A") landing at seq=3 reconciles C.
  {
    const t0 = now
    const used = new Set()
    const qSubsA = queueRows([{ text: 'msg A', ts: new Date(t0 + 100).toISOString() }])
    used.add(qSubsA[0].key)
    let carry = [{ id: 701, text: 'msg A', after: 2, at: t0, queueKey: qSubsA[0].key }]

    // Queue empties at t0 + 1000 without any entry written -> stamps leftQueueAtMs.
    const leftRes = claimQueuedCarryEntries({
      carry,
      entrySubs: [],
      allQueueSubs: [],
      used,
      nowMs: t0 + 1000,
    })
    assert.equal(leftRes.claimedKeys.size, 0)
    assert.equal(leftRes.nextCarry.length, 1)
    assert.equal(leftRes.nextCarry[0].leftQueueAtMs, t0 + 1000)
    carry = leftRes.nextCarry

    // At +10s (< 15s), carry is still retained (handles slow dequeue).
    const midRes = claimQueuedCarryEntries({
      carry,
      entrySubs: [],
      allQueueSubs: [],
      used,
      nowMs: t0 + 1000 + 10_000,
    })
    assert.equal(midRes.nextCarry.length, 1)

    // At > 15s, user resends same-text C ("msg A") which lands at seq=3.
    const tExpired = t0 + 1000 + QUEUED_CARRY_LEFT_TTL_MS + 1
    const sentC = [{ id: 702, text: 'msg A', bind: bindKey, after: 2, gen: 1, at: tExpired - 500 }]
    const entriesC = [{ role: 'user', seq: 3, ts: new Date(tExpired).toISOString(), parts: [{ kind: 'text', text: 'msg A' }] }]

    // Even before an intermediate eviction poll, render-time computeMatchedPendingIds evicts expired carry and matches C!
    const matchedC = computeMatchedPendingIds({
      convoStatus: 'ready',
      convoGen: 1,
      convoEntries: entriesC,
      convoQueued: [],
      agy: false,
      queueShown: false,
      bindKey,
      zeroKey,
      sent: sentC,
      used,
      queuedCarry: carry,
      nowMs: tExpired,
    })
    assert.deepEqual([...matchedC], [702], 'expired cancelled carry (> 15s) must not steal fresh resend C (seq=3)')

    const evictedRes = claimQueuedCarryEntries({
      carry,
      entrySubs: buildUserEntrySubmissions(entriesC),
      allQueueSubs: [],
      used,
      nowMs: tExpired,
    })
    assert.equal(evictedRes.nextCarry.length, 0)
    assert.equal(evictedRes.claimedKeys.size, 0)
    assert.equal(pairSent(sentC, buildUserEntrySubmissions(entriesC), used).length, 1)
  }

  // 11. Consecutive multi-carry merge (agy merging two queued carries into one turn) claims both without touching B.
  {
    const t0 = now
    const used = new Set()
    const carry = [
      { id: 801, text: 'alpha', after: 2, at: t0, queueKey: -101 },
      { id: 802, text: 'beta', after: 2, at: t0 + 100, queueKey: -102 },
    ]
    const sentB = [{ id: 803, text: 'gamma', bind: bindKey, after: 2, gen: 1, at: t0 + 200, unknownResult: true }]
    const entriesMerged = [{ role: 'user', seq: 5, ts: new Date(t0 + 1500).toISOString(), parts: [{ kind: 'text', text: 'alpha\nbeta' }] }]

    const matched = computeMatchedPendingIds({
      convoStatus: 'ready',
      convoGen: 1,
      convoEntries: entriesMerged,
      convoQueued: [],
      agy: true,
      queueShown: false,
      bindKey,
      zeroKey,
      sent: sentB,
      used,
      queuedCarry: carry,
      nowMs: t0 + 1600,
    })
    assert.deepEqual([...matched], [], 'merged dequeue of A1+A2 must not consume unrelated B')
    const claimed = claimQueuedCarryEntries({
      carry,
      entrySubs: buildUserEntrySubmissions(entriesMerged),
      allQueueSubs: [],
      used,
      nowMs: t0 + 1600,
    })
    assert.deepEqual([...claimed.claimedKeys], [5])
    assert.equal(claimed.nextCarry.length, 0)
  }

  // 12. P1 round-2 regression (agy approval blocked > 15s):
  //     A reconciled via queue -> agy hits approval dialog (`agentStatus='blocked'`,
  //     backend temporarily returns `convo.queued = []`) for 45s (> 15s) while B
  //     (`unknownResult: true`) and a normal `waiting` message C enter `sent`.
  //     When approved at +45s and A lands as seq=3, A's carry is NOT expired and
  //     claims seq=3, so neither B nor C is falsely deleted!
  {
    const t0 = now
    const used = new Set()
    const qSubsA = queueRows([{ text: 'queued before approval' }])
    used.add(qSubsA[0].key)
    let carry = [{ id: 901, text: 'queued before approval', after: 2, at: t0, queueKey: qSubsA[0].key }]

    // During approval dialog (agentKind='agy', agentStatus='blocked'), convo.queued=[] for 45s (> 15s).
    for (const dt of [1_000, 16_000, 30_000, 45_000]) {
      const blockedStep = claimQueuedCarryEntries({
        carry,
        entrySubs: [],
        allQueueSubs: [],
        used,
        nowMs: t0 + dt,
        agentKind: 'agy',
        agentStatus: 'blocked',
      })
      assert.equal(blockedStep.nextCarry.length, 1, `carry must not expire while agy blocked at +${dt}ms`)
      assert.equal(blockedStep.nextCarry[0].leftQueueAtMs, undefined, 'leftQueueAtMs must stay unset while agy blocked')
      carry = blockedStep.nextCarry
    }

    // User approves at +45s: A lands as seq=3 while B (unknownResult) and normal C are pending.
    const sentPending = [
      { id: 902, text: 'msg B unknown', bind: bindKey, after: 2, gen: 1, at: t0 + 20_000, unknownResult: true },
      { id: 903, text: 'msg C normal', bind: bindKey, after: 2, gen: 1, at: t0 + 25_000 },
    ]
    const entriesAfterApprove = [
      { role: 'user', seq: 3, ts: new Date(t0 + 46_000).toISOString(), parts: [{ kind: 'text', text: 'queued before approval' }] },
    ]
    const matchedRender = computeMatchedPendingIds({
      convoStatus: 'ready',
      convoGen: 1,
      convoEntries: entriesAfterApprove,
      convoQueued: [],
      agy: true,
      queueShown: false,
      agentStatus: 'working',
      bindKey,
      zeroKey,
      sent: sentPending,
      used,
      queuedCarry: carry,
      nowMs: t0 + 46_000,
    })
    assert.deepEqual([...matchedRender], [], 'approved A (seq=3) after 45s block must claim carry and not delete B or C')

    const claimed = claimQueuedCarryEntries({
      carry,
      entrySubs: buildUserEntrySubmissions(entriesAfterApprove),
      allQueueSubs: [],
      used,
      nowMs: t0 + 46_000,
      agentKind: 'agy',
      agentStatus: 'working',
    })
    assert.deepEqual([...claimed.claimedKeys], [3])
    assert.equal(claimed.nextCarry.length, 0)
  }

  // 12b. P1 round-3 regression (cancel during `working` expires after 15s; expired carry NEVER resurrects):
  //      While Claude Code / OpenCode is `working`, cancelling a queued item A in
  //      the terminal starts `leftQueueAtMs`; after 16s A is evicted so resending
  //      same-text C reconciles C cleanly, and an expired carry never resurrects
  //      even on subsequent `working` or `agy` `blocked` transitions.
  {
    const t0 = now
    const used = new Set([-501])
    let carry = [{ id: 951, text: 'cancelled while working', after: 2, at: t0, queueKey: -501 }]

    // Disappears from convo.queued during `working` at t0 + 1000 -> starts TTL clock.
    const step1 = claimQueuedCarryEntries({
      carry,
      entrySubs: [],
      allQueueSubs: [],
      used,
      nowMs: t0 + 1000,
      agentKind: 'claude',
      agentStatus: 'working',
    })
    assert.equal(step1.nextCarry.length, 1)
    assert.equal(step1.nextCarry[0].leftQueueAtMs, t0 + 1000, 'working cancel must start leftQueueAtMs')
    carry = step1.nextCarry

    // At +16s while still `working`: expired carry must NOT resurrect (nor in `agy` `blocked`!).
    const tExpired = t0 + 1000 + 16_000
    const noResurrectWorking = claimQueuedCarryEntries({
      carry,
      entrySubs: [],
      allQueueSubs: [],
      used,
      nowMs: tExpired,
      agentKind: 'claude',
      agentStatus: 'working',
    })
    assert.equal(noResurrectWorking.nextCarry.length, 0, 'expired carry must evict during working')

    const noResurrectAgyBlocked = claimQueuedCarryEntries({
      carry,
      entrySubs: [],
      allQueueSubs: [],
      used,
      nowMs: tExpired,
      agentKind: 'agy',
      agentStatus: 'blocked',
    })
    assert.equal(noResurrectAgyBlocked.nextCarry.length, 0, 'already-expired carry must NEVER resurrect in agy blocked')

    // User resends same-text C at +16s and it lands at seq=3 while `working` -> C reconciles cleanly!
    const sentC = [{ id: 952, text: 'cancelled while working', bind: bindKey, after: 2, gen: 1, at: tExpired - 200 }]
    const entriesC = [
      { role: 'user', seq: 3, ts: new Date(tExpired).toISOString(), parts: [{ kind: 'text', text: 'cancelled while working' }] },
    ]
    const matchedC = computeMatchedPendingIds({
      convoStatus: 'ready',
      convoGen: 1,
      convoEntries: entriesC,
      convoQueued: [],
      agy: false,
      queueShown: false,
      agentStatus: 'working',
      bindKey,
      zeroKey,
      sent: sentC,
      used,
      queuedCarry: carry,
      nowMs: tExpired,
    })
    assert.deepEqual([...matchedC], [952], 'expired working-cancelled carry must not steal resent C')
  }

  // 13. P1 round-2 regression (80 KiB text truncated to 64 KiB by backend `part.truncated = true`):
  //     A (80 KiB) reconciled via queue -> B (`unknownResult: true`) in `sent` ->
  //     A dequeues as 64 KiB `truncated: true` seq=3 -> sameOrTruncatedMessage +
  //     claimQueuedCarryEntries claim seq=3 so B stays intact!
  {
    const t0 = now
    const body80k = 'A'.repeat(80 * 1024)
    const trunc64k = body80k.slice(0, 64 * 1024)
    assert.equal(sameOrTruncatedMessage(trunc64k, body80k, undefined, true), true)
    assert.equal(sameOrTruncatedMessage(trunc64k, body80k, undefined, false), true, '64 KiB byte-length fallback must match')
    assert.equal(sameOrTruncatedMessage('short prefix', body80k, undefined, false), false, 'short non-truncated text must not prefix-match')
    assert.equal(sameOrTruncatedMessage(trunc64k, 'B'.repeat(80 * 1024), undefined, true), false)

    const used = new Set([-999])
    const carry = [{ id: 1001, text: body80k, after: 2, at: t0, queueKey: -999 }]
    const sentB = [{ id: 1002, text: 'msg B after long A', bind: bindKey, after: 2, gen: 1, at: t0 + 500, unknownResult: true }]
    const entriesTrunc = [
      {
        role: 'user',
        seq: 3,
        ts: new Date(t0 + 1500).toISOString(),
        parts: [{ kind: 'text', text: trunc64k, truncated: true }],
      },
    ]
    const entrySubs = buildUserEntrySubmissions(entriesTrunc)
    assert.equal(entrySubs[0].truncated, true)

    const matchedRender = computeMatchedPendingIds({
      convoStatus: 'ready',
      convoGen: 1,
      convoEntries: entriesTrunc,
      convoQueued: [],
      agy: false,
      queueShown: false,
      agentStatus: 'working',
      bindKey,
      zeroKey,
      sent: sentB,
      used,
      queuedCarry: carry,
      nowMs: t0 + 1600,
    })
    assert.deepEqual([...matchedRender], [], 'truncated 64 KiB dequeue of 80 KiB A must not delete B')

    const claimed = claimQueuedCarryEntries({
      carry,
      entrySubs,
      allQueueSubs: [],
      used,
      nowMs: t0 + 1600,
      agentStatus: 'working',
    })
    assert.deepEqual([...claimed.claimedKeys], [3], 'claimQueuedCarryEntries must claim 64 KiB truncated seq=3 for 80 KiB A')
    assert.equal(claimed.nextCarry.length, 0)
  }

  // 14. P1 round-2 regression (standalone `pairSent` content-confirmation guard for `unknownResult: true`):
  //     Even with ZERO `queuedCarry`, `pairSent` must NEVER consume an `unknownResult: true`
  //     pending send against a non-matching entry by seq order alone; it reconciles only
  //     when its own message (exact or 64 KiB truncated) actually appears.
  {
    const t0 = now
    const longB = 'B'.repeat(70 * 1024)
    const truncLongB = longB.slice(0, 64 * 1024)
    const sentUnknownShort = [{ id: 1101, text: 'msg B', at: t0, after: 2, unknownResult: true }]
    const sentUnknownLong = [{ id: 1102, text: longB, at: t0, after: 2, unknownResult: true }]

    // Non-matching entry seq=3 ("msg A") must NOT consume unknownResult B.
    const wrongSubs = [{ key: 3, seq: 3, ts: new Date(t0 + 1000).toISOString(), text: 'msg A' }]
    assert.deepEqual(pairSent(sentUnknownShort, wrongSubs, new Set()), [], 'pairSent must not blind-pair unknownResult B with msg A')
    assert.deepEqual(pairSent(sentUnknownLong, wrongSubs, new Set()), [], 'pairSent must not blind-pair unknownResult long B with msg A')

    // Exact match ("msg B") reconciles B.
    const matchShortSubs = [
      ...wrongSubs,
      { key: 4, seq: 4, ts: new Date(t0 + 2000).toISOString(), text: 'msg B' },
    ]
    const pairsShort = pairSent(sentUnknownShort, matchShortSubs, new Set())
    assert.equal(pairsShort.length, 1)
    assert.equal(pairsShort[0].s.key, 4)

    // 64 KiB truncated match reconciles long B.
    const matchLongSubs = [
      ...wrongSubs,
      { key: 5, seq: 5, ts: new Date(t0 + 2500).toISOString(), text: truncLongB, truncated: true },
    ]
    const pairsLong = pairSent(sentUnknownLong, matchLongSubs, new Set())
    assert.equal(pairsLong.length, 1)
    assert.equal(pairsLong[0].s.key, 5)
  }

  // 15. P2 round-3 regression (unknownResult A + normal B merged into single turn "part 1\npart 2"):
  //     When logged turn is "part 1\npart 2", pairSent + matchMergedSent reconcile BOTH A and B.
  //     When logged turn is only "part 2", ONLY B reconciles and A keeps its unknownResult warning!
  {
    const t0 = now
    const waitingAB = [
      { id: 1201, text: 'part 1', bind: bindKey, after: 2, gen: 1, at: t0, unknownResult: true },
      { id: 1202, text: 'part 2', bind: bindKey, after: 2, gen: 1, at: t0 + 300 },
    ]

    // Case 1: merged turn "part 1\npart 2" reconciles both A and B.
    const mergedSub = [{ key: 6, seq: 6, ts: new Date(t0 + 1000).toISOString(), text: 'part 1\npart 2' }]
    const pairedMerged = pairSent(waitingAB, mergedSub, new Set())
    assert.equal(pairedMerged.length, 1)
    assert.equal(pairedMerged[0].p.id, 1201, 'pairSent must pair unknownResult head A with merged turn')
    const goneMerged = new Set(pairedMerged.map((f) => f.p.id))
    for (const { p: q } of matchMergedSent(waitingAB, pairedMerged, goneMerged)) goneMerged.add(q.id)
    assert.deepEqual([...goneMerged].sort((a, b) => a - b), [1201, 1202], 'matchMergedSent must reconcile both A and B')

    const renderMerged = computeMatchedPendingIds({
      convoStatus: 'ready',
      convoGen: 1,
      convoEntries: [{ role: 'user', seq: 6, ts: new Date(t0 + 1000).toISOString(), parts: [{ kind: 'text', text: 'part 1\npart 2' }] }],
      convoQueued: [],
      agy: true,
      queueShown: false,
      bindKey,
      zeroKey,
      sent: waitingAB,
      used: new Set(),
    })
    assert.deepEqual([...renderMerged].sort((a, b) => a - b), [1201, 1202])

    // Case 2: only "part 2" lands -> only B reconciles, A stays pending with unknownResult warning!
    const onlyBSub = [{ key: 7, seq: 7, ts: new Date(t0 + 1000).toISOString(), text: 'part 2' }]
    const pairedOnlyB = pairSent(waitingAB, onlyBSub, new Set())
    assert.equal(pairedOnlyB.length, 1)
    assert.equal(pairedOnlyB[0].p.id, 1202, 'when only part 2 lands, only B may reconcile while A stays pending')
    const goneOnlyB = new Set(pairedOnlyB.map((f) => f.p.id))
    for (const { p: q } of matchMergedSent(waitingAB, pairedOnlyB, goneOnlyB)) goneOnlyB.add(q.id)
    assert.deepEqual([...goneOnlyB], [1202])
  }
}

// ===========================================================================
// 8: Immediate provisional sidebar/PhoneList entries & banner jump removal
// ===========================================================================
{
  const tStart = 1_700_000_050_000
  const herdrSess = {
    id: 'sess-h1',
    host_id: 1,
    host_name: 'dev-box',
    state: 'running',
    created_at: tStart - 5000,
    viewers: 1,
    cols: 120,
    rows: 40,
    title: 'herdr',
    persistence: 'herdr',
    mux_session: 'default',
    watching: 0,
  }
  const parentEntry = {
    key: '1|herdr||w1:p1',
    s: herdrSess,
    pane: 'w1:p1',
    row: {
      key: '1|herdr||w1:p1',
      s: herdrSess,
      ws: 'corral',
      wsId: 'w1',
      status: 'idle',
      a: {
        pane_id: 'w1:p1',
        agent: 'claude',
        status: 'idle',
        title: 'Parent Task',
        cwd: '/home/dev/corral',
        since: tStart - 10_000,
        created_at: tStart - 10_000,
      },
    },
  }

  // 1. herdr arriving agent immediately generates a provisional working entry with lineage & metadata.
  const arrivingHerdr = {
    reqId: '1|herdr||w1:p2#1',
    s: herdrSess,
    pane: 'w1:p2',
    key: '1|herdr||w1:p2',
    startedAt: tStart,
    until: tStart + 30_000,
    parentKey: parentEntry.key,
    kind: 'codex',
    label: 'UX Polish Child',
    dir: '/home/dev/corral',
  }
  const arrivingMap = new Map([[arrivingHerdr.reqId, arrivingHerdr]])
  const displayHerdr = buildEntriesWithArriving([parentEntry], arrivingMap, new Set(), tStart)
  assert.equal(displayHerdr.length, 2)
  const provHerdr = displayHerdr[1]
  assert.equal(provHerdr.provisional, true)
  assert.equal(provHerdr.key, '1|herdr||w1:p2')
  assert.equal(provHerdr.pane, 'w1:p2')
  assert.equal(provHerdr.row.status, 'working')
  assert.equal(provHerdr.row.wsId, 'w1')
  assert.equal(provHerdr.row.a.agent, 'codex')
  assert.equal(provHerdr.row.a.title, 'UX Polish Child')
  assert.equal(provHerdr.row.a.thread_title, 'UX Polish Child')
  assert.equal(provHerdr.row.a.cwd, '/home/dev/corral')
  assert.equal(provHerdr.row.a.since, tStart)
  assert.equal(provHerdr.row.a.created_at, tStart)
  assert.equal(provHerdr.row.a.parent_pane, 'w1:p1')

  // 2. Provisional row integrates cleanly into buildAgentGroups across status / project / session modes with current highlight.
  const toListRow = (e, currentKey) => ({
    key: e.key,
    title: e.row.a.title || e.row.a.agent,
    where: e.row.ws,
    program: e.row.a.agent,
    status: e.row.status,
    liveStatus: e.row.status,
    since: e.row.a.since,
    createdAt: e.row.a.created_at,
    current: e.key === currentKey,
    projectKey: normalizeProjectPath(e.row.a.cwd),
    sessionGroup: `${e.s.host_name} · ${e.s.mux_session || e.s.persistence}`,
    sessionGroupKey: `${e.s.host_id}|${e.s.persistence}|${e.s.mux_session || ''}`,
    parentKey: e.row.a.parent_pane ? `1|herdr||${e.row.a.parent_pane}` : undefined,
    onPick: () => {},
  })
  const rowsForGroups = displayHerdr.map((e) => toListRow(e, provHerdr.key))

  const byStatus = buildAgentGroups(rowsForGroups, { group: 'status', nestChildren: false })
  const workingGroup = byStatus.find((g) => g.kind === 'working')
  assert.ok(workingGroup, 'provisional row must appear in Working group')
  assert.equal(workingGroup.rows.length, 1)
  assert.equal(workingGroup.rows[0].key, provHerdr.key)
  assert.equal(workingGroup.rows[0].current, true)

  const byProject = buildAgentGroups(rowsForGroups, { group: 'project', nestChildren: false })
  const projGroup = byProject.find((g) => g.kind === 'project')
  assert.ok(projGroup, 'provisional row must appear in Project group')
  const projProv = projGroup.rows.find((r) => r.key === provHerdr.key)
  assert.ok(projProv && projProv.current === true)

  const bySession = buildAgentGroups(rowsForGroups, { group: 'session', nestChildren: false })
  const sessGroup = bySession.find((g) => g.kind === 'session')
  assert.ok(sessGroup, 'provisional row must appear in Session group')
  const sessProv = sessGroup.rows.find((r) => r.key === provHerdr.key)
  assert.ok(sessProv && sessProv.current === true)

  // 3. On the exact frame real herdr entry enters `entries` (while `arriving` still holds item), zero duplicate rows!
  const realHerdrEntry = {
    key: '1|herdr||w1:p2',
    s: herdrSess,
    pane: 'w1:p2',
    row: { ...provHerdr.row, a: { ...provHerdr.row.a, title: 'Real Codex Pane' } },
  }
  const dedupedHerdr = buildEntriesWithArriving([parentEntry, realHerdrEntry], arrivingMap, new Set(), tStart + 1000)
  assert.equal(dedupedHerdr.length, 2, 'must not emit duplicate row on arrival frame')
  assert.equal(dedupedHerdr.some((e) => e.provisional), false)

  // 4. tmux arriving agent replaces bare tmux row in place, then deduplicates + upgrades currentKey/splitKeys on arrival frame.
  const tmuxSess = {
    id: 'sess-t1',
    host_id: 7,
    host_name: 'gpu-box',
    state: 'running',
    created_at: tStart,
    viewers: 1,
    cols: 120,
    rows: 40,
    title: 'dev',
    persistence: 'tmux',
    mux_session: 'dev',
    tmux_socket: 'default',
    watching: 0,
  }
  const bareTmuxEntry = { key: '7|tmux|dev', s: tmuxSess }
  const arrivingTmux = {
    reqId: '7|tmux|dev#2',
    s: tmuxSess,
    pane: '',
    key: '7|tmux|dev',
    startedAt: tStart,
    until: tStart + 30_000,
    kind: 'claude',
    label: 'GPU Run',
    dir: '/workspace/train',
  }
  const tmuxArrivingMap = new Map([[arrivingTmux.reqId, arrivingTmux]])
  const displayTmux = buildEntriesWithArriving([bareTmuxEntry], tmuxArrivingMap, new Set(), tStart)
  assert.equal(displayTmux.length, 1, 'bare tmux entry must be replaced in place without duplicate keys')
  assert.equal(displayTmux[0].provisional, true)
  assert.equal(displayTmux[0].row.status, 'working')
  assert.equal(displayTmux[0].row.a.agent, 'claude')
  assert.equal(displayTmux[0].row.a.title, 'GPU Run')

  // Frame where real tmux pane entry arrives with upgraded key `7|tmux|dev|%3`, before effect clears arriving / updates focusedKey:
  const realTmuxEntry = {
    key: '7|tmux|dev|%3',
    s: tmuxSess,
    pane: '%3',
    row: {
      key: '7|tmux|dev|%3',
      s: tmuxSess,
      ws: '0',
      wsId: '@0',
      status: 'working',
      a: { pane_id: '%3', agent: 'claude', status: 'working', title: 'GPU Run', cwd: '/workspace/train', since: tStart },
    },
  }
  const dedupedTmux = buildEntriesWithArriving([realTmuxEntry], tmuxArrivingMap, new Set(), tStart + 1500)
  assert.equal(dedupedTmux.length, 1, 'real tmux pane entry must immediately suppress provisional row')
  assert.equal(dedupedTmux[0].key, '7|tmux|dev|%3')
  assert.equal(dedupedTmux[0].provisional, undefined)

  const upgrades = buildArrivingKeyUpgradeMap([realTmuxEntry], tmuxArrivingMap)
  assert.equal(upgrades.get('7|tmux|dev'), '7|tmux|dev|%3')
  assert.equal(
    resolveEffectiveDisplayKey('7|tmux|dev', upgrades),
    '7|tmux|dev|%3',
    'focusedKey must seamlessly map to upgraded tmux key on the arrival frame',
  )
  const effSplits = resolveEffectiveSplitKeys(new Set(['7|tmux|dev', 'other-key']), upgrades, 'focused-other')
  assert.deepEqual([...effSplits].sort(), ['7|tmux|dev|%3', 'other-key'])
  const effSplitsSameFocused = resolveEffectiveSplitKeys(new Set(['7|tmux|dev']), upgrades, '7|tmux|dev|%3')
  assert.equal(effSplitsSameFocused, undefined, 'splitKeys must drop key once it matches effectiveCurrentKey')

  // 5. Skips tabClosed and locally-gone keys.
  const skippedMap = new Map([
    ['r1', { ...arrivingHerdr, key: 'k-closed', tabClosed: true }],
    ['r2', { ...arrivingHerdr, key: 'k-gone', tabClosed: false }],
  ])
  const skippedRes = buildEntriesWithArriving([parentEntry], skippedMap, new Set(['k-gone']), tStart)
  assert.equal(skippedRes.length, 1)

  // 6. Top banner visibility: normal startup produces 0 banners (no 36px vertical jump); 30s timeout (`late: true`) stays visible.
  const bannerMap = new Map([
    ['normal-1', { ...arrivingHerdr, late: false, tabClosed: false }],
    ['late-open', { ...arrivingTmux, late: true, tabClosed: false }],
    ['late-closed', { ...arrivingTmux, key: 'k-late-closed', late: true, tabClosed: true }],
  ])
  const banners = visibleArrivingBanners(bannerMap)
  assert.equal(banners.length, 1)
  assert.equal(banners[0][0], 'late-open')
}

// ===========================================================================
// Static wiring & contract preservation checks
// ===========================================================================
{
  // Existing test contracts preserved verbatim:
  assert.match(convoSrc, /isAgyPausedQueue/, 'Conversation.tsx must preserve isAgyPausedQueue')
  assert.match(convoSrc, /hasAgyNoLogQueue/, 'Conversation.tsx must preserve hasAgyNoLogQueue')
  assert.match(
    convoSrc,
    /onSendNow=\{working && !isAgyPausedQueue \? onSendNow : undefined\}/,
    'Conversation.tsx must preserve onSendNow expression for test-agy-phase2.mjs',
  )
  assert.match(
    agentsChatSrc,
    /resolveProvisionalEntry\(pick, picked, arriving\)/,
    'AgentsChat.tsx must preserve resolveProvisionalEntry(pick, picked, arriving) for test-new-agent-policy.mjs',
  )
  assert.match(
    agentsChatSrc,
    /agy && convo\.status === 'none' && \(convo\.queued\?\.length \?\? 0\) > 0/,
    'AgentsChat.tsx must preserve agy no_log reconciliation check',
  )
  assert.match(i18nSrc, /'newAgent\.arriving':/, 'i18n.ts must retain newAgent.arriving key')

  // New wiring checks:
  assert.match(convoSrc, /shouldShowConvoQueue\(/, 'Conversation.tsx must use unified shouldShowConvoQueue')
  assert.match(convoSrc, /queueHandoffActive\?: boolean/, 'Conversation.tsx must accept queueHandoffActive prop')
  assert.match(agentsChatSrc, /advanceQueueHandoffState\(/, 'AgentsChat.tsx must track queue handoff grace')
  assert.match(agentsChatSrc, /queueHandoffActive=\{queueHandoffActive\}/, 'AgentsChat.tsx must pass queueHandoffActive to ConversationView')
  assert.match(agentsChatSrc, /computeMatchedPendingIds\(/, 'AgentsChat.tsx must synchronously dedupe shownSent during render')
  assert.match(agentsChatSrc, /claimQueuedCarryEntries\(/, 'AgentsChat.tsx must claim dequeued carry entries before pairSent')
  assert.match(agentsChatSrc, /appendQueuedCarry\(/, 'AgentsChat.tsx must record queue-consumed sends into queuedCarry')
  assert.match(agentsChatSrc, /queuedCarryBy/, 'AgentsChat.tsx must persist queuedCarry per agent key')
  assert.match(agentsChatSrc, /buildEntriesWithArriving\(/, 'AgentsChat.tsx must build displayEntries with arriving placeholders')
  assert.match(agentsChatSrc, /buildArrivingKeyUpgradeMap\(/, 'AgentsChat.tsx must map tmux key upgrades synchronously')
  assert.match(agentsChatSrc, /visibleArrivingBanners\(arriving\)/, 'AgentsChat.tsx must render arriving banners only when late')
  assert.match(agentsChatSrc, /if \(e\.provisional\)/, 'AgentsChat.tsx must guard row menus on provisional entries')
  assert.doesNotMatch(
    agentsChatSrc,
    /t\('newAgent\.arriving'\)/,
    'AgentsChat.tsx must not render normal-startup newAgent.arriving top banner',
  )
}

// ===========================================================================
// Final boundary regressions: expired carry eviction & forward-only merged match
// ===========================================================================
{
  const bindKey = 'w1:p1 300 20 sess-final'
  const zeroKey = 'w1:p1 300 20 00000000-0000-0000-0000-000000000000'
  const t0 = Date.parse('2026-12-22T11:00:00Z')

  // Case A: An expired carry ("repeat", leftQueueAtMs >= 16s ago) must be
  // unconditionally evicted even when a brand-new same-text message (different
  // queueKey) enters `allQueueSubs`, so the old carry never resurrects or steals
  // the new message's eventual logged entry.
  {
    const oldQueueSub = queueRows([{ text: 'repeat', ts: new Date(t0 + 100).toISOString() }])[0]
    const newQueueSub = queueRows([{ text: 'repeat', ts: new Date(t0 + 17_000).toISOString() }])[0]
    assert.notEqual(newQueueSub.key, oldQueueSub.key, 'new queued message must have a distinct queueKey')

    const leftAt = t0 + 1_000
    const tExpired = leftAt + 16_000
    assert.ok(tExpired - leftAt >= QUEUED_CARRY_LEFT_TTL_MS)

    const expiredCarry = [
      { id: 1301, text: 'repeat', after: 2, at: t0, queueKey: oldQueueSub.key, leftQueueAtMs: leftAt },
    ]
    const used = new Set([oldQueueSub.key])

    const evictRes = claimQueuedCarryEntries({
      carry: expiredCarry,
      entrySubs: [],
      allQueueSubs: [newQueueSub],
      used,
      nowMs: tExpired,
      agentKind: 'claude',
      agentStatus: 'working',
    })
    assert.equal(evictRes.nextCarry.length, 0, 'expired carry must be evicted even when a new same-text item is in allQueueSubs')
    assert.equal(evictRes.claimedKeys.size, 0)

    // When the new same-text message lands at seq=8, the expired carry must not
    // resurrect or steal seq=8; the new pending send reconciles cleanly.
    const sentNew = [{ id: 1302, text: 'repeat', bind: bindKey, after: 2, gen: 1, at: tExpired - 200 }]
    const entriesNew = [
      { role: 'user', seq: 8, ts: new Date(tExpired + 500).toISOString(), parts: [{ kind: 'text', text: 'repeat' }] },
    ]
    const claimAtLog = claimQueuedCarryEntries({
      carry: expiredCarry,
      entrySubs: buildUserEntrySubmissions(entriesNew),
      allQueueSubs: [newQueueSub],
      used,
      nowMs: tExpired + 600,
      agentKind: 'claude',
      agentStatus: 'working',
    })
    assert.equal(claimAtLog.nextCarry.length, 0)
    assert.equal(claimAtLog.claimedKeys.size, 0, 'expired carry must not claim seq=8 belonging to new message')

    const matchedNew = computeMatchedPendingIds({
      convoStatus: 'ready',
      convoGen: 1,
      convoEntries: entriesNew,
      convoQueued: [{ text: 'repeat', ts: new Date(t0 + 17_000).toISOString() }],
      agy: false,
      queueShown: false,
      agentStatus: 'working',
      bindKey,
      zeroKey,
      sent: sentNew,
      used,
      queuedCarry: expiredCarry,
      nowMs: tExpired + 600,
    })
    assert.deepEqual([...matchedNew], [1302], 'new same-text send must reconcile cleanly without being stolen by expired carry')
  }

  // Case B: waiting = [B1(id=1, "B", unknownResult), A(id=2, "A", unknownResult), B2(id=3, "B")]
  // with single merged logged turn "A\nB" (seq=10) must consume ONLY A(id=2) and B2(id=3),
  // preserving the earlier skipped B1(id=1) warning intact.
  {
    const waiting = [
      { id: 1, text: 'B', bind: bindKey, after: 2, gen: 1, at: t0, unknownResult: true },
      { id: 2, text: 'A', bind: bindKey, after: 2, gen: 1, at: t0 + 200, unknownResult: true },
      { id: 3, text: 'B', bind: bindKey, after: 2, gen: 1, at: t0 + 400 },
    ]
    const mergedSub = [{ key: 10, seq: 10, ts: new Date(t0 + 1_000).toISOString(), text: 'A\nB' }]

    const paired = pairSent(waiting, mergedSub, new Set())
    assert.equal(paired.length, 1)
    assert.equal(paired[0].p.id, 2, 'pairSent must pair merged "A\\nB" with A(id=2)')
    const gone = new Set(paired.map((f) => f.p.id))
    const mergedExtra = matchMergedSent(waiting, paired, gone)
    for (const { p: q } of mergedExtra) gone.add(q.id)
    assert.deepEqual(
      [...gone].sort((a, b) => a - b),
      [2, 3],
      'pairSent + matchMergedSent must consume only A(id=2) and consecutive successor B2(id=3), preserving earlier B1(id=1)',
    )

    const matchedRender = computeMatchedPendingIds({
      convoStatus: 'ready',
      convoGen: 1,
      convoEntries: [
        { role: 'user', seq: 10, ts: new Date(t0 + 1_000).toISOString(), parts: [{ kind: 'text', text: 'A\nB' }] },
      ],
      convoQueued: [],
      agy: true,
      queueShown: false,
      bindKey,
      zeroKey,
      sent: waiting,
      used: new Set(),
    })
    assert.deepEqual(
      [...matchedRender].sort((a, b) => a - b),
      [2, 3],
      'computeMatchedPendingIds must consume only A(id=2) and B2(id=3), preserving earlier B1(id=1)',
    )
  }
}

console.log('test-ux-queue-provisional.mjs: all assertions passed')
