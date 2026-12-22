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

const {
  isUntimedQueueSub,
  matchesUntimedQueueText,
  pairSent,
  queueRows,
  sameMessage,
} = await import(sentSeenUrl)

const {
  PENDING_NORMAL_MAX,
  PENDING_PROTECTED_MAX,
  advancePendingTimers,
  appendPendingSent,
  applySentMissingResult,
  buildUserEntrySubmissions,
  computeMatchedPendingIds,
  computePendingMatches,
  computePendingTimerDues,
  reconcileStrongSent,
  syncPendingIdleAnchors,
} = await import(uxModUrl)

const agentsChatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')

const bindKey = 'w1:p1 1000 500 sess-step1'
const zeroKey = 'w1:p1 1000 500 00000000-0000-0000-0000-000000000000'
const t0 = Date.parse('2026-12-22T12:00:00Z')
const tsLater = '2026-12-22T12:00:05Z'

// ===========================================================================
// 1. P0-2: Two pending messages with different images against truncated
//    untimed queue MUST NEVER falsely consume Sent or clear `was` drafts.
// ===========================================================================
{
  const sentTwoPics = [
    {
      id: 1,
      text: '/sample/a.png 同时检查一下这段代码',
      was: '/sample/a.png 同时检查一下这段代码',
      bind: bindKey,
      after: 10,
      gen: 1,
      at: t0,
      state: 'waiting',
    },
    {
      id: 2,
      text: '/sample/b.png 同时检查一下这段代码',
      was: '/sample/b.png 同时检查一下这段代码',
      bind: bindKey,
      after: 10,
      gen: 1,
      at: t0 + 300,
      state: 'waiting',
    },
  ]

  // 1a. Truncated untimed queue WITHOUT image_count: neither matches at all.
  const untimedNoImg = [{ text: '同时检查一下这段…' }]
  const subsNoImg = queueRows(untimedNoImg)
  assert.equal(subsNoImg.length, 1)
  assert.equal(isUntimedQueueSub(subsNoImg[0]), true)
  assert.equal(matchesUntimedQueueText('同时检查一下这段…', sentTwoPics[0].text), false)
  assert.equal(matchesUntimedQueueText('同时检查一下这段…', sentTwoPics[1].text), false)
  assert.deepEqual(pairSent(sentTwoPics, subsNoImg, new Set()), [])
  assert.deepEqual(
    [
      ...computeMatchedPendingIds({
        convoStatus: 'ready',
        convoGen: 1,
        convoEntries: [],
        convoQueued: untimedNoImg,
        agy: true,
        queueShown: true,
        bindKey,
        zeroKey,
        sent: sentTwoPics,
      }),
    ],
    [],
  )
  const recNoImg = reconcileStrongSent({
    mineForThis: sentTwoPics,
    entrySubs: [],
    allQueueSubs: subsNoImg,
    queueShown: true,
    used: new Set(),
    existingCarry: [],
    nowMs: t0 + 1000,
    agentKind: 'agy',
    agentStatus: 'working',
  })
  assert.equal(recNoImg.goneIds.size, 0, 'P0-2: must not delete either Sent')
  assert.equal(recNoImg.clearDraftIds.size, 0, 'P0-2: must not clear either was draft')
  assert.equal(recNoImg.arrivedIds.size, 0, 'P0-2: must not mark either arrived')

  // 1b. Truncated untimed queue WITH image_count: 1 (no filename) when TWO
  //     different-image sends are pending: ambiguity guard prevents stealing!
  const untimedWithCount = [{ text: '同时检查一下这段…', image_count: 1 }]
  const subsWithCount = queueRows(untimedWithCount)
  assert.equal(subsWithCount[0].imageCount, 1)
  assert.deepEqual(
    pairSent(sentTwoPics, subsWithCount, new Set()),
    [],
    'P0-2: two pending messages with different images must not fight over count-only untimed queue',
  )
  const recCountAmbig = reconcileStrongSent({
    mineForThis: sentTwoPics,
    entrySubs: [],
    allQueueSubs: subsWithCount,
    queueShown: true,
    used: new Set(),
    existingCarry: [],
    nowMs: t0 + 1000,
    agentKind: 'agy',
    agentStatus: 'working',
  })
  assert.equal(recCountAmbig.goneIds.size, 0)
  assert.equal(recCountAmbig.clearDraftIds.size, 0)

  // 1c. Single image+text send against matching `image_count: 1` untimed queue:
  //     - Weak match suppresses duplicate bubble ONLY when queueShown && no `was`
  //     - Commit-time reconcile NEVER deletes Sent, NEVER clears `was`, NEVER claims `used`
  //     - Strong entry landing later in convo.entries reconciles Sent and clears `was`!
  const singleNormal = [
    {
      id: 10,
      text: '/sample/a.png 同时检查一下这段代码',
      bind: bindKey,
      after: 10,
      gen: 1,
      at: t0,
      state: 'waiting',
    },
  ]
  const pairsWeak = pairSent(singleNormal, subsWithCount, new Set())
  assert.equal(pairsWeak.length, 1)
  assert.equal(pairsWeak[0].strength, 'weak')

  const renderWeak = computePendingMatches({
    convoStatus: 'ready',
    convoGen: 1,
    convoEntries: [],
    convoQueued: untimedWithCount,
    agy: true,
    queueShown: true,
    bindKey,
    zeroKey,
    sent: singleNormal,
  })
  assert.deepEqual([...renderWeak.strongGone], [])
  assert.deepEqual([...renderWeak.weakSuppressed], [10], 'weak untimed match hides duplicate pending bubble while queueShown')

  const singleWithDraft = [{ ...singleNormal[0], was: '/sample/a.png 同时检查一下这段代码' }]
  const recWeak = reconcileStrongSent({
    mineForThis: singleWithDraft,
    entrySubs: [],
    allQueueSubs: subsWithCount,
    queueShown: true,
    used: new Set(),
    existingCarry: [],
    nowMs: t0 + 1000,
    agentKind: 'agy',
    agentStatus: 'working',
  })
  assert.equal(recWeak.weakFound.length, 1)
  assert.equal(recWeak.strongFound.length, 0)
  assert.equal(recWeak.goneIds.size, 0, 'weak untimed match must NEVER delete Sent')
  assert.equal(recWeak.clearDraftIds.size, 0, 'weak untimed match must NEVER clear was draft')
  assert.equal(recWeak.arrivedIds.size, 0, 'weak untimed match must NEVER record arrived')
  assert.equal(recWeak.claimedUsedKeys.size, 0, 'weak untimed match must NEVER consume used key')
  assert.equal(recWeak.nextCarry.length, 0, 'weak untimed match must NEVER push queuedCarry')

  // Later, message dequeues and lands in convo.entries with matching image path -> STRONG match!
  const entrySubsA = buildUserEntrySubmissions([
    {
      role: 'user',
      seq: 11,
      ts: tsLater,
      parts: [
        { kind: 'image', path: '/sample/a.png' },
        { kind: 'text', text: '同时检查一下这段代码' },
      ],
    },
  ])
  const recStrong = reconcileStrongSent({
    mineForThis: singleWithDraft,
    entrySubs: entrySubsA,
    allQueueSubs: [],
    queueShown: false,
    used: new Set(),
    existingCarry: [],
    nowMs: t0 + 5000,
    agentKind: 'agy',
    agentStatus: 'working',
  })
  assert.deepEqual([...recStrong.goneIds], [10])
  assert.deepEqual([...recStrong.arrivedIds], [10])
  assert.deepEqual([...recStrong.clearDraftIds], [10])
  assert.deepEqual([...recStrong.claimedUsedKeys], [11])

  // 1d. Pure image-only messages NEVER match a count-only untimed queue row.
  const pureImgQueue = queueRows([{ text: '📎 1 image(s) (277 KB)', image_count: 1 }])
  assert.equal(matchesUntimedQueueText('📎 1 image(s) (277 KB)', '/sample/a.png', 1), false)
  assert.deepEqual(
    pairSent(
      [
        { id: 21, text: '/sample/a.png', at: t0, after: 10 },
        { id: 22, text: '/sample/b.png', at: t0 + 100, after: 10 },
      ],
      pureImgQueue,
      new Set(),
    ),
    [],
    'pure image sends must never match count-only untimed queue rows',
  )

  // 1e. Wrong explicit path in untimed queue & text-only vs image-bearing queue are rejected.
  assert.equal(matchesUntimedQueueText('/sample/b.png 同时检查一下这段…', '/sample/a.png 同时检查一下这段代码'), false)
  assert.equal(matchesUntimedQueueText('同时检查一下这段…', '同时检查一下这段代码', 1), false)
}

// ===========================================================================
// 2. `unknownResult: true` NEVER auto-reconciles on weak untimed queue rows,
//    only on strong logged turns (or exact timestamped queue rows).
// ===========================================================================
{
  const unknownPending = [
    {
      id: 30,
      text: '/sample/a.png 同时检查一下这段代码',
      was: '/sample/a.png 同时检查一下这段代码',
      bind: bindKey,
      after: 10,
      gen: 1,
      at: t0,
      state: 'waiting',
      unknownResult: true,
    },
  ]
  const untimedExact = queueRows([
    { text: '同时检查一下这段代码', image_count: 1 },
    { text: '/sample/a.png 同时检查一下这段代码', image_count: 1 },
  ])
  assert.deepEqual(
    pairSent(unknownPending, untimedExact, new Set()),
    [],
    'unknownResult must NEVER pair with untimed weak queue rows even on exact text',
  )
  const matchedHidden = computeMatchedPendingIds({
    convoStatus: 'ready',
    convoGen: 1,
    convoEntries: [],
    convoQueued: [{ text: '/sample/a.png 同时检查一下这段代码', image_count: 1 }],
    agy: true,
    queueShown: true,
    bindKey,
    zeroKey,
    sent: unknownPending,
  })
  assert.equal(matchedHidden.size, 0, 'unknownResult must stay visible during weak untimed queue')

  // Strong logged turn reconciles unknownResult cleanly.
  const strongEntry = buildUserEntrySubmissions([
    {
      role: 'user',
      seq: 12,
      ts: tsLater,
      parts: [
        { kind: 'image', path: '/sample/a.png' },
        { kind: 'text', text: '同时检查一下这段代码' },
      ],
    },
  ])
  const pairsStrong = pairSent(unknownPending, strongEntry, new Set())
  assert.equal(pairsStrong.length, 1)
  assert.equal(pairsStrong[0].strength, 'strong')
  assert.equal(pairsStrong[0].s.seq, 12)
}

// ===========================================================================
// 3. P1-2: Unrelated logged user turns MUST NOT blindly swallow pending sends
//    by seq order; Claude Code `[Image #1]` placeholder messages still pair!
// ===========================================================================
{
  const pendingNormal = [
    { id: 40, text: '请帮我重构鉴权中间件', bind: bindKey, after: 20, gen: 1, at: t0, state: 'waiting' },
  ]
  const unrelatedTurn = [
    { key: 21, seq: 21, ts: tsLater, text: 'another user typed this in terminal directly' },
  ]
  assert.deepEqual(
    pairSent(pendingNormal, unrelatedTurn, new Set()),
    [],
    'P1-2: unrelated next logged user turn must NOT blindly consume normal pending send',
  )

  // Unrelated timestamped structured queue row must NOT consume pending send either.
  const unrelatedTimedQueue = queueRows([{ text: 'something else queued', ts: tsLater }])
  assert.deepEqual(
    pairSent(pendingNormal, unrelatedTimedQueue, new Set()),
    [],
    'P1-2: unrelated timestamped queue row must NOT consume normal pending send',
  )

  // Once the real message lands at seq=22 after unrelated seq=21, it skips seq=21 and pairs with seq=22.
  const turnsWithMatch = [
    ...unrelatedTurn,
    { key: 22, seq: 22, ts: '2026-12-22T12:00:08Z', text: '请帮我重构鉴权中间件' },
  ]
  const pairsSkip = pairSent(pendingNormal, turnsWithMatch, new Set())
  assert.equal(pairsSkip.length, 1)
  assert.equal(pairsSkip[0].s.seq, 22)
  assert.equal(pairsSkip[0].strength, 'strong')

  // Claude Code `[Image #1]` placeholder for standalone image path + text pairs cleanly.
  const claudeImgPending = [
    {
      id: 41,
      text: '/workspace/shot.png\n请检查这个报错堆栈',
      was: '/workspace/shot.png\n请检查这个报错堆栈',
      bind: bindKey,
      after: 30,
      gen: 1,
      at: t0,
      state: 'waiting',
    },
  ]
  const claudeLogged = [
    { key: 31, seq: 31, ts: tsLater, text: '[Image #1]\n请检查这个报错堆栈' },
  ]
  assert.equal(sameMessage(claudeLogged[0].text, claudeImgPending[0].text), true)
  const claudePairs = pairSent(claudeImgPending, claudeLogged, new Set())
  assert.equal(claudePairs.length, 1)
  assert.equal(claudePairs[0].strength, 'strong')
  assert.equal(claudePairs[0].s.seq, 31)

  const claudeRec = reconcileStrongSent({
    mineForThis: claudeImgPending,
    entrySubs: claudeLogged,
    allQueueSubs: [],
    queueShown: false,
    used: new Set(),
    existingCarry: [],
    nowMs: t0 + 5000,
  })
  assert.deepEqual([...claudeRec.goneIds], [41])
  assert.deepEqual([...claudeRec.arrivedIds], [41])
  assert.deepEqual([...claudeRec.clearDraftIds], [41])
}

// ===========================================================================
// 4. P0-1: `sent-missing` returning `known && !waiting` ONLY sets `notInInput`
//    and NEVER deletes `Sent`, clears `was`, or overwrites `unknownResult`.
// ===========================================================================
{
  const base = {
    id: 50,
    text: '部署前检查',
    was: '部署前检查',
    state: 'waiting',
    look: 'looking',
    unknownResult: false,
  }
  const notInInput = applySentMissingResult(base, { known: true, waiting: false })
  assert.equal(notInInput.id, 50)
  assert.equal(notInInput.state, 'waiting', 'P0-1: must remain waiting, never deleted')
  assert.equal(notInInput.was, '部署前检查', 'P0-1: must never clear was draft')
  assert.equal(notInInput.notInInput, true, 'P0-1: records notInInput: true')
  assert.equal(notInInput.look, undefined)

  const withUnknown = { ...base, unknownResult: true }
  const afterUnknown = applySentMissingResult(withUnknown, { known: true, waiting: false })
  assert.equal(afterUnknown.unknownResult, true, 'P0-1: must never overwrite unknownResult')
  assert.equal(afterUnknown.notInInput, true)

  const stuck = applySentMissingResult(
    { ...base, queued: true },
    { known: true, waiting: true, view: 'main' },
  )
  assert.equal(stuck.state, 'stuck')
  assert.equal(stuck.notInInput, false)
  assert.equal(stuck.unqueued, true)
  assert.equal(stuck.queued, false)

  const went = applySentMissingResult(base, {
    known: true,
    waiting: false,
    went: { agent: 'sub-a', description: 'Helper' },
  })
  assert.deepEqual(went.look, { went: { agent: 'sub-a', description: 'Helper' } })

  assert.match(agentsChatSrc, /applySentMissingResult\(q, r\)/, 'AgentsChat must apply sent-missing via applySentMissingResult')
}

// ===========================================================================
// 5. P1-1: 6 minutes of `working` NEVER triggers 30s `quiet` warning;
//    transitioning to `idle` anchors `idleSinceMs` and triggers `quiet` at +30s.
// ===========================================================================
{
  const COMMAND_NOTE_MS = 8_000
  const LOOK_AFTER_MS = 4_000
  const LOOK_WITHIN_MS = 60_000
  const QUIET_AFTER_MS = 30_000
  const ofThis = (b) => b === bindKey

  // Sent at t0 while agent is actively working (`idleSinceMs: undefined`).
  let list = [
    {
      id: 60,
      bind: bindKey,
      text: '等这一轮结束后继续跑测试',
      at: t0,
      state: 'waiting',
      queuedAfterTurn: true,
      idleSinceMs: undefined,
    },
  ]

  // At t0: only LOOK_AFTER_MS (4s) is due; QUIET_AFTER_MS is paused!
  const dues0 = computePendingTimerDues(list, {
    panelOpen: false,
    isBusyNow: true,
    commandNoteMs: COMMAND_NOTE_MS,
    lookAfterMs: LOOK_AFTER_MS,
    quietAfterMs: QUIET_AFTER_MS,
  })
  assert.deepEqual(dues0, [t0 + LOOK_AFTER_MS], 'while working, only LOOK_AFTER_MS is scheduled, never QUIET_AFTER_MS')

  // At t0 + 4s: `looked` flips true, `quiet` stays false/undefined.
  list =
    advancePendingTimers(list, {
      ofThis,
      panelOpenNow: false,
      isBusyNow: true,
      nowMs: t0 + LOOK_AFTER_MS,
      commandNoteMs: COMMAND_NOTE_MS,
      lookAfterMs: LOOK_AFTER_MS,
      lookWithinMs: LOOK_WITHIN_MS,
      quietAfterMs: QUIET_AFTER_MS,
    }) ?? list
  assert.equal(list[0].looked, true)
  assert.equal(list[0].quiet, undefined)

  // Across 30s, 2m, 4m, 6m (360s) of continuous `working`: ZERO dues, ZERO quiet!
  for (const elapsed of [30_000, 120_000, 240_000, 360_000]) {
    const duesBusy = computePendingTimerDues(list, {
      panelOpen: false,
      isBusyNow: true,
      commandNoteMs: COMMAND_NOTE_MS,
      lookAfterMs: LOOK_AFTER_MS,
      quietAfterMs: QUIET_AFTER_MS,
    })
    assert.deepEqual(duesBusy, [], `must have no pending dues at +${elapsed}ms of working`)
    const advBusy = advancePendingTimers(list, {
      ofThis,
      panelOpenNow: false,
      isBusyNow: true,
      nowMs: t0 + elapsed,
      commandNoteMs: COMMAND_NOTE_MS,
      lookAfterMs: LOOK_AFTER_MS,
      lookWithinMs: LOOK_WITHIN_MS,
      quietAfterMs: QUIET_AFTER_MS,
    })
    assert.equal(advBusy, null, `must NOT mutate or set quiet at +${elapsed}ms of working`)
    assert.equal(list[0].quiet, undefined)
  }

  // At t = t0 + 360s: agent transitions working -> idle -> anchor idleSinceMs = t0 + 360s.
  const tIdle = t0 + 360_000
  list = syncPendingIdleAnchors(list, { ofThis, isBusyNow: false, nowMs: tIdle }) ?? list
  assert.equal(list[0].idleSinceMs, tIdle)
  assert.deepEqual(
    computePendingTimerDues(list, {
      panelOpen: false,
      isBusyNow: false,
      commandNoteMs: COMMAND_NOTE_MS,
      lookAfterMs: LOOK_AFTER_MS,
      quietAfterMs: QUIET_AFTER_MS,
    }),
    [tIdle + QUIET_AFTER_MS],
  )

  // At +29.999s idle: still NOT quiet.
  assert.equal(
    advancePendingTimers(list, {
      ofThis,
      panelOpenNow: false,
      isBusyNow: false,
      nowMs: tIdle + QUIET_AFTER_MS - 1,
      commandNoteMs: COMMAND_NOTE_MS,
      lookAfterMs: LOOK_AFTER_MS,
      lookWithinMs: LOOK_WITHIN_MS,
      quietAfterMs: QUIET_AFTER_MS,
    }),
    null,
  )

  // If agent resumes working at +20s idle, idleSinceMs resets to undefined.
  list = syncPendingIdleAnchors(list, { ofThis, isBusyNow: true, nowMs: tIdle + 20_000 }) ?? list
  assert.equal(list[0].idleSinceMs, undefined)

  // Returns to idle at tIdle2 -> needs a fresh full 30s idle before setting quiet: true!
  const tIdle2 = tIdle + 40_000
  list = syncPendingIdleAnchors(list, { ofThis, isBusyNow: false, nowMs: tIdle2 }) ?? list
  assert.equal(list[0].idleSinceMs, tIdle2)
  assert.equal(
    advancePendingTimers(list, {
      ofThis,
      panelOpenNow: false,
      isBusyNow: false,
      nowMs: tIdle2 + QUIET_AFTER_MS - 1,
      commandNoteMs: COMMAND_NOTE_MS,
      lookAfterMs: LOOK_AFTER_MS,
      lookWithinMs: LOOK_WITHIN_MS,
      quietAfterMs: QUIET_AFTER_MS,
    }),
    null,
  )
  list =
    advancePendingTimers(list, {
      ofThis,
      panelOpenNow: false,
      isBusyNow: false,
      nowMs: tIdle2 + QUIET_AFTER_MS,
      commandNoteMs: COMMAND_NOTE_MS,
      lookAfterMs: LOOK_AFTER_MS,
      lookWithinMs: LOOK_WITHIN_MS,
      quietAfterMs: QUIET_AFTER_MS,
    }) ?? list
  assert.equal(list[0].quiet, true, 'after full 30s continuous idle, quiet flips true')

  // Message sent while already idle (`idleSinceMs: t0`) triggers quiet at t0 + 30s.
  let idleSent = [{ id: 61, bind: bindKey, text: 'hello', at: t0, state: 'waiting', looked: true, idleSinceMs: t0 }]
  assert.equal(syncPendingIdleAnchors(idleSent, { ofThis, isBusyNow: false, nowMs: t0 + 5_000 }), null)
  idleSent =
    advancePendingTimers(idleSent, {
      ofThis,
      panelOpenNow: false,
      isBusyNow: false,
      nowMs: t0 + QUIET_AFTER_MS,
      commandNoteMs: COMMAND_NOTE_MS,
      lookAfterMs: LOOK_AFTER_MS,
      lookWithinMs: LOOK_WITHIN_MS,
      quietAfterMs: QUIET_AFTER_MS,
    }) ?? idleSent
  assert.equal(idleSent[0].quiet, true)

  // Weak-hidden item visible in <Queue> (e.g. agy paused queue while idle) pauses quiet timer.
  const weakSet = new Set([62])
  const pausedQueueSent = [{ id: 62, bind: bindKey, text: 'paused item', at: t0, state: 'waiting', looked: true }]
  assert.deepEqual(
    computePendingTimerDues(pausedQueueSent, {
      panelOpen: false,
      isBusyNow: false,
      weakHiddenIds: weakSet,
      commandNoteMs: COMMAND_NOTE_MS,
      lookAfterMs: LOOK_AFTER_MS,
      quietAfterMs: QUIET_AFTER_MS,
    }),
    [],
  )
}

// ===========================================================================
// 6. Goal 3: Protected pending cap (`appendPendingSent`) & Close button removal
// ===========================================================================
{
  assert.equal(PENDING_NORMAL_MAX, 5)
  assert.equal(PENDING_PROTECTED_MAX, 10)

  let list = [
    { id: 1, state: 'waiting', unknownResult: true },
    { id: 2, state: 'stuck' },
  ]
  for (let i = 3; i <= 10; i++) {
    list = appendPendingSent(list, { id: i, state: 'waiting' })
  }
  // Both protected items (1, 2) must survive alongside the latest 5 normal items (6..10), in order!
  assert.deepEqual(
    list.map((x) => x.id),
    [1, 2, 6, 7, 8, 9, 10],
    'unknownResult and stuck items must never be silently evicted by 5-item normal cap',
  )

  // Protected items themselves are capped at 10 (no unbounded growth).
  let manyProt = []
  for (let i = 1; i <= 13; i++) {
    manyProt = appendPendingSent(manyProt, { id: i, state: 'waiting', unknownResult: true })
  }
  assert.deepEqual(
    manyProt.map((x) => x.id),
    [4, 5, 6, 7, 8, 9, 10, 11, 12, 13],
  )

  // AgentsChat.tsx uses appendPendingSent at both append sites (no raw `.slice(-5)`).
  assert.equal([...agentsChatSrc.matchAll(/appendPendingSent\(/g)].length >= 2, true)
  assert.doesNotMatch(agentsChatSrc, /setSent\(\(ps\)\s*=>\s*\[\.\.\.ps,[\s\S]{0,300}\]\.slice\(-5\)\)/)

  // Conversation.tsx pendingList: no `common.close`, no `p.quiet` in canDismiss!
  const pendingListStart = convoSrc.indexOf('const pendingList = pending.map((p) => {')
  assert.ok(pendingListStart > 0)
  const pendingListBlock = convoSrc.slice(pendingListStart, pendingListStart + 2200)
  assert.doesNotMatch(pendingListBlock, /common\.close/, 'pendingList must not render a Close button that deletes pending bubbles')
  assert.doesNotMatch(pendingListBlock, /canDismiss\s*=\s*Boolean\([^)]*p\.quiet/, 'plain p.quiet must not be dismissible')
  assert.match(pendingListBlock, /convo\.pending\.confirmHide/, 'unknownResult must use explicit confirmHide label')
  assert.match(pendingListBlock, /convo\.pending\.queuedBusy/, 'working queued status label wired')
  assert.match(pendingListBlock, /convo\.pending\.steeringBusy/, 'working steering status label wired')
  assert.match(pendingListBlock, /convo\.pending\.reconnecting/, 'reconnecting status label wired')
  assert.match(pendingListBlock, /convo\.pending\.exited/, 'exited status label wired')

  // SentNote uses dedicated `convo.pending.unknownResult` and `convo.pending.viewLive`,
  // and suppresses `quiet` note while `working` is true.
  const sentNoteStart = convoSrc.indexOf('function SentNote(')
  assert.ok(sentNoteStart > 0)
  const sentNoteBlock = convoSrc.slice(sentNoteStart, sentNoteStart + 4200)
  assert.match(sentNoteBlock, /t\('convo\.pending\.unknownResult'\)/)
  assert.match(sentNoteBlock, /t\('convo\.pending\.viewLive'\)/)
  assert.match(sentNoteBlock, /if \(p\.quiet && !p\.opened && !working\)/)
}

// ===========================================================================
// 7. Goal 4: Copy hygiene & guarded i18n keys verification (zh & en)
// ===========================================================================
{
  const requiredExact = [
    // New & updated Step 1 keys
    "'convo.sent': '已发送'",
    "'convo.sent': 'Sent'",
    "'convo.notCaughtUp': '已发送 · 正在同步对话记录'",
    "'convo.notCaughtUp': 'Sent · syncing conversation history'",
    "'convo.stuck': '草稿尚未提交'",
    "'convo.stuck': 'Draft not submitted yet'",
    "'convo.pending.queuedBusy': '已加入排队 · 当前轮次结束后处理'",
    "'convo.pending.queuedBusy': 'Queued · runs after current turn'",
    "'convo.pending.steeringBusy': '已发送 · 正在加入当前轮次'",
    "'convo.pending.steeringBusy': 'Sent · joining current turn'",
    "'convo.pending.viewLive': '查看实时画面'",
    "'convo.pending.viewLive': 'View live screen'",
    "'convo.pending.confirmHide': '我已确认，隐藏此条'",
    "'convo.pending.confirmHide': 'Confirmed, hide note'",
    "'convo.pending.unknownResult':",
    "'convo.pending.reconnecting':",
    "'convo.pending.reconnectingNote':",
    "'convo.pending.exited':",
    "'convo.pending.exitedNote':",
    // Guarded keys required by existing unit tests
    "'convo.showTerminal': '终端'",
    "'convo.showTerminal': 'Terminal'",
    "'convo.pending.hide': '隐藏'",
    "'convo.pending.hide': 'Hide'",
    "'convo.missing.enterMany': '按回车一起发出（{n} 条）'",
    "'convo.missing.enterMany': 'Press Enter to send all {n}'",
    "'convo.sendTip.queue': '排队：等这一步结束后送达'",
    "'convo.sendTip.queue': 'Queue: deliver once this step finishes'",
    "'convo.status.interrupted': '已中断'",
    "'corrald.banner.opInProgress':",
  ]
  for (const snippet of requiredExact) {
    assert.ok(i18nSrc.includes(snippet), `i18n.ts missing expected snippet: ${snippet}`)
  }
  assert.ok(!i18nSrc.includes("'convo.sent': '已发到终端'"), 'old jargon 已发到终端 must be removed')
  assert.ok(!i18nSrc.includes("'convo.sent': 'Sent to the terminal'"), 'old jargon Sent to the terminal must be removed')
}

console.log('test-ux-step1-pending.mjs: all assertions passed')
