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
  matchesLineSeparatedMergedGroup,
  matchesUntimedQueueText,
  pairSent,
  queueRows,
  sameLineStructureMessage,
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
  dismissPendingSent,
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
// 6. Goal 3 & P1-4/P1-5: Protected pending cap (64/64), Close button removal,
//    and forbidding dismissal of in-flight `sending` items
// ===========================================================================
{
  assert.equal(PENDING_NORMAL_MAX, 64)
  assert.equal(PENDING_PROTECTED_MAX, 64)

  let list = [
    { id: 1, state: 'waiting', unknownResult: true },
    { id: 2, state: 'stuck' },
  ]
  for (let i = 3; i <= 70; i++) {
    list = appendPendingSent(list, { id: i, state: 'waiting' })
  }
  // Both protected items (1, 2) must survive alongside the latest 64 normal items (7..70), in order!
  assert.equal(list.length, 66)
  assert.equal(list[0].id, 1)
  assert.equal(list[1].id, 2)
  assert.equal(list[2].id, 7)
  assert.equal(list[list.length - 1].id, 70)

  // Protected items themselves are capped at 64 (no unbounded growth).
  let manyProt = []
  for (let i = 1; i <= 68; i++) {
    manyProt = appendPendingSent(manyProt, { id: i, state: 'waiting', unknownResult: true })
  }
  assert.equal(manyProt.length, 64)
  assert.equal(manyProt[0].id, 5)
  assert.equal(manyProt[manyProt.length - 1].id, 68)

  // P1-4: 25 consecutive queued normal sends survive appendPendingSent (64-row cap)
  // and reconcile cleanly when merged into a single newline-separated logged turn.
  let batchSent = []
  for (let i = 1; i <= 25; i++) {
    batchSent = appendPendingSent(batchSent, {
      id: 700 + i,
      text: `排队消息第 ${i} 条`,
      bind: bindKey,
      after: 100,
      gen: 1,
      at: t0 + i * 100,
      state: 'waiting',
    })
  }
  assert.equal(batchSent.length, 25)
  const mergedBatchEntry = buildUserEntrySubmissions([
    {
      role: 'user',
      seq: 101,
      ts: tsLater,
      parts: [{ kind: 'text', text: batchSent.map((m) => m.text).join('\n') }],
    },
  ])
  const recBatch = reconcileStrongSent({
    mineForThis: batchSent,
    entrySubs: mergedBatchEntry,
    allQueueSubs: [],
    queueShown: false,
    used: new Set(),
    existingCarry: [],
    nowMs: t0 + 5000,
    agentKind: 'agy',
    agentStatus: 'working',
  })
  assert.equal(recBatch.goneIds.size, 25, 'P1-4: all 25 queued messages must survive 64-item cap and reconcile atomically')
  assert.equal(recBatch.arrivedIds.size, 25)

  // P1-5: dismissPendingSent refuses to remove `state === 'sending'`, allowing
  // late `409 corrald_unknown_result` mark() to still attach its warning.
  const dismissList = [
    { id: 801, state: 'sending' },
    { id: 802, state: 'waiting', unknownResult: true },
    { id: 803, state: 'stuck' },
  ]
  assert.deepEqual(
    dismissPendingSent(dismissList, 801).map((x) => x.id),
    [801, 802, 803],
    'P1-5: dismissing a sending item must be a no-op',
  )
  assert.deepEqual(
    dismissPendingSent(dismissList, 802).map((x) => x.id),
    [801, 803],
    'dismissing a waiting/unknownResult item removes only that item',
  )

  // AgentsChat.tsx uses appendPendingSent, reconcileStrongSent, and dismissPendingSent.
  assert.equal([...agentsChatSrc.matchAll(/appendPendingSent\(/g)].length >= 2, true)
  assert.doesNotMatch(agentsChatSrc, /setSent\(\(ps\)\s*=>\s*\[\.\.\.ps,[\s\S]{0,300}\]\.slice\(-5\)\)/)
  assert.match(agentsChatSrc, /reconcileStrongSent\(/, 'P2-4: AgentsChat production reconciliation must call reconcileStrongSent')
  assert.match(agentsChatSrc, /dismissPendingSent\(ps, id\)/, 'P1-5: stableDismiss must guard via dismissPendingSent')
  assert.match(
    agentsChatSrc,
    /quiet:\s*false,\s*\n?\s*at:\s*now,\s*\n?\s*idleSinceMs:\s*busyNow \? undefined : now/,
    'P2-1: stuck re-submit must reset idleSinceMs alongside at/quiet',
  )

  // Conversation.tsx pendingList: no `common.close`, no `p.quiet` in canDismiss, and `p.state !== 'sending'` guard!
  const pendingListStart = convoSrc.indexOf('const pendingList = pending.map((p) => {')
  assert.ok(pendingListStart > 0)
  const pendingListBlock = convoSrc.slice(pendingListStart, pendingListStart + 2400)
  assert.doesNotMatch(pendingListBlock, /common\.close/, 'pendingList must not render a Close button that deletes pending bubbles')
  assert.doesNotMatch(pendingListBlock, /canDismiss\s*=[\s\S]{0,120}p\.quiet/, 'plain p.quiet must not be dismissible')
  assert.match(pendingListBlock, /p\.state !== 'sending'/, 'P1-5: sending items must never render dismiss button')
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
// 8. Round-1 Review Regressions (P0-1, P1-1, P1-2, P1-3, P2-2, P2-4, P2-5)
// ===========================================================================
{
  // 8a. P0-1: "继续" + "检查"(was) MUST NEVER falsely consume single-line "继续检查"
  //     and MUST yield to 1-to-1 exact match C="继续检查" or C="继续\n检查".
  {
    assert.equal(
      matchesLineSeparatedMergedGroup({ text: '继续检查' }, [{ text: '继续' }, { text: '检查' }]),
      false,
      'P0-1: single-line text without newline must NEVER match a 2-message merged group',
    )
    assert.equal(
      matchesLineSeparatedMergedGroup({ text: '继续\n检查' }, [{ text: '继续' }, { text: '检查' }]),
      true,
      'newline-separated merged turn matches cleanly',
    )

    const sentABC = [
      { id: 901, text: '继续', bind: bindKey, after: 10, gen: 1, at: t0, state: 'waiting' },
      { id: 902, text: '检查', was: '检查', bind: bindKey, after: 10, gen: 1, at: t0 + 100, state: 'waiting' },
      { id: 903, text: '继续检查', bind: bindKey, after: 10, gen: 1, at: t0 + 200, state: 'waiting' },
    ]
    const entryC = [{ key: 11, seq: 11, ts: tsLater, text: '继续检查' }]
    const recABC = reconcileStrongSent({
      mineForThis: sentABC,
      entrySubs: entryC,
      allQueueSubs: [],
      queueShown: false,
      used: new Set(),
      existingCarry: [],
      nowMs: t0 + 1000,
    })
    assert.deepEqual([...recABC.goneIds], [903], 'P0-1: only C ("继续检查") may reconcile')
    assert.deepEqual([...recABC.clearDraftIds], [], 'P0-1: B was draft must NEVER be cleared')

    // Even without C in `sent`, A="继续" + B="检查" must NOT match single-line "继续检查".
    const recABOnly = reconcileStrongSent({
      mineForThis: sentABC.slice(0, 2),
      entrySubs: entryC,
      allQueueSubs: [],
      queueShown: false,
      used: new Set(),
      existingCarry: [],
      nowMs: t0 + 1000,
    })
    assert.equal(recABOnly.goneIds.size, 0, 'P0-1: A+B must not match single-line 继续检查')
    assert.equal(recABOnly.clearDraftIds.size, 0, 'P0-1: B was draft must remain protected')

    // Even when C itself has a newline ("继续\n检查"), 1-to-1 exact match C wins over merged [A, B]!
    const sentABNewlineC = [
      { id: 904, text: '继续', bind: bindKey, after: 10, gen: 1, at: t0, state: 'waiting' },
      { id: 905, text: '检查', was: '检查', bind: bindKey, after: 10, gen: 1, at: t0 + 100, state: 'waiting' },
      { id: 906, text: '继续\n检查', bind: bindKey, after: 10, gen: 1, at: t0 + 200, state: 'waiting' },
    ]
    const entryNewlineC = [{ key: 12, seq: 12, ts: tsLater, text: '继续\n检查' }]
    const rec1to1Wins = reconcileStrongSent({
      mineForThis: sentABNewlineC,
      entrySubs: entryNewlineC,
      allQueueSubs: [],
      queueShown: false,
      used: new Set(),
      existingCarry: [],
      nowMs: t0 + 1000,
    })
    assert.deepEqual([...rec1to1Wins.goneIds], [906], 'P0-1: 1-to-1 exact match C must beat merged [A, B]')
    assert.deepEqual([...rec1to1Wins.clearDraftIds], [])

    // Ambiguous multi-decomposition merge touching a `was` draft refuses to clear draft.
    const sentAmbigMerge = [
      { id: 911, text: 'A', was: 'A', bind: bindKey, after: 10, gen: 1, at: t0, state: 'waiting' },
      { id: 912, text: 'B\nC', was: 'B\nC', bind: bindKey, after: 10, gen: 1, at: t0 + 100, state: 'waiting' },
      { id: 913, text: 'A\nB', bind: bindKey, after: 10, gen: 1, at: t0 + 200, state: 'waiting' },
      { id: 914, text: 'C', bind: bindKey, after: 10, gen: 1, at: t0 + 300, state: 'waiting' },
    ]
    const recAmbigMerge = reconcileStrongSent({
      mineForThis: sentAmbigMerge,
      entrySubs: [{ key: 13, seq: 13, ts: tsLater, text: 'A\nB\nC' }],
      allQueueSubs: [],
      queueShown: false,
      used: new Set(),
      existingCarry: [],
      nowMs: t0 + 1000,
    })
    assert.equal(recAmbigMerge.goneIds.size, 0, 'ambiguous multi-decomposition merge must not consume protected items')
    assert.equal(recAmbigMerge.clearDraftIds.size, 0)
  }

  // 8b. P1-1: `/rename alpha` (`unknownResult`) MUST NOT be consumed by `/rename beta`.
  {
    const unknownCmd = [
      { id: 920, text: '/rename alpha', bind: bindKey, after: 10, gen: 1, at: t0, state: 'waiting', unknownResult: true },
    ]
    const betaEntry = [{ key: 20, seq: 20, ts: tsLater, text: '/rename beta' }]
    const betaQueue = queueRows([{ text: '/rename beta', ts: tsLater }])
    assert.deepEqual(pairSent(unknownCmd, betaEntry, new Set()), [], 'P1-1: /rename beta turn must not consume unknownResult /rename alpha')
    assert.deepEqual(pairSent(unknownCmd, betaQueue, new Set()), [], 'P1-1: /rename beta queue must not consume unknownResult /rename alpha')

    const alphaEntry = [{ key: 21, seq: 21, ts: tsLater, text: '/rename  alpha ' }]
    const pairsAlpha = pairSent(unknownCmd, alphaEntry, new Set())
    assert.equal(pairsAlpha.length, 1)
    assert.equal(pairsAlpha[0].strength, 'strong')
    assert.equal(pairsAlpha[0].s.seq, 21)
  }

  // 8c. P1-2: Claude same-text different-image sends vs bare `[Image #1]` placeholder
  //     (no concrete `imagePaths`) MUST NOT falsely reconcile until `imagePaths` arrives!
  {
    const sentTwoClaude = [
      { id: 930, text: '/a.png\n看看', was: '/a.png\n看看', bind: bindKey, after: 10, gen: 1, at: t0, state: 'waiting' },
      { id: 931, text: '/b.png\n看看', was: '/b.png\n看看', bind: bindKey, after: 10, gen: 1, at: t0 + 200, state: 'waiting' },
    ]
    const placeholderTurn = [{ key: 30, seq: 30, ts: tsLater, text: '[Image #1]\n看看' }]
    const placeholderQueue = queueRows([{ text: '[Image #1]\n看看', ts: tsLater }])

    const recPlaceholderTurn = reconcileStrongSent({
      mineForThis: sentTwoClaude,
      entrySubs: placeholderTurn,
      allQueueSubs: [],
      queueShown: false,
      used: new Set(),
      existingCarry: [],
      nowMs: t0 + 1000,
    })
    assert.equal(recPlaceholderTurn.goneIds.size, 0, 'P1-2: bare [Image #1] must not consume ambiguous /a.png vs /b.png')
    assert.equal(recPlaceholderTurn.clearDraftIds.size, 0)
    assert.equal(recPlaceholderTurn.claimedUsedKeys.size, 0, 'P1-2: seq=30 must remain unclaimed until imagePaths arrives')

    const recPlaceholderQueue = reconcileStrongSent({
      mineForThis: sentTwoClaude,
      entrySubs: [],
      allQueueSubs: placeholderQueue,
      queueShown: true,
      used: new Set(),
      existingCarry: [],
      nowMs: t0 + 1000,
    })
    assert.equal(recPlaceholderQueue.goneIds.size, 0, 'P1-2: bare [Image #1] timestamped queue must not consume ambiguous /a.png vs /b.png')

    // Single unknownResult with bare `[Image #1]` (no imagePaths) must ALSO wait for concrete path!
    const singleUnknownImg = [
      { id: 932, text: '/a.png\n看看', was: '/a.png\n看看', bind: bindKey, after: 10, gen: 1, at: t0, state: 'waiting', unknownResult: true },
    ]
    assert.deepEqual(
      pairSent(singleUnknownImg, placeholderTurn, new Set()),
      [],
      'P1-2: unknownResult with image must not reconcile on bare [Image #1] without concrete imagePaths',
    )

    // Once backend enriches seq=30 with concrete `imagePaths: ['/b.png']`, ONLY /b.png reconciles!
    const enrichedTurn = buildUserEntrySubmissions([
      {
        role: 'user',
        seq: 30,
        ts: tsLater,
        parts: [
          { kind: 'image', path: '/b.png' },
          { kind: 'text', text: '看看' },
        ],
      },
    ])
    const recEnriched = reconcileStrongSent({
      mineForThis: sentTwoClaude,
      entrySubs: enrichedTurn,
      allQueueSubs: [],
      queueShown: false,
      used: new Set(),
      existingCarry: [],
      nowMs: t0 + 2000,
    })
    assert.deepEqual([...recEnriched.goneIds], [931], 'P1-2: concrete /b.png reconciles only 931, preserving 930')
    assert.deepEqual([...recEnriched.clearDraftIds], [931])
  }

  // 8d. P1-3 & P2-4: `[A(was), B1, B2]` vs `["A\nB", "B"]`, cross `queuedCarry + sent`
  //     merge, and Codex `unqueued` batch via unified `reconcileStrongSent`.
  {
    const sentABB = [
      { id: 940, text: 'A', was: 'A', bind: bindKey, after: 10, gen: 1, at: t0, state: 'waiting' },
      { id: 941, text: 'B', bind: bindKey, after: 10, gen: 1, at: t0 + 100, state: 'waiting' },
      { id: 942, text: 'B', bind: bindKey, after: 10, gen: 1, at: t0 + 200, state: 'waiting' },
    ]
    const entriesABB = [
      { key: 40, seq: 40, ts: tsLater, text: 'A\nB' },
      { key: 41, seq: 41, ts: '2026-12-22T12:00:08Z', text: 'B' },
    ]
    const recABB = reconcileStrongSent({
      mineForThis: sentABB,
      entrySubs: entriesABB,
      allQueueSubs: [],
      queueShown: false,
      used: new Set(),
      existingCarry: [],
      nowMs: t0 + 5000,
    })
    assert.deepEqual([...recABB.goneIds].sort((a, b) => a - b), [940, 941, 942], 'P1-3: all of [A, B, B] must reconcile cleanly')
    assert.deepEqual([...recABB.arrivedIds].sort((a, b) => a - b), [940, 941, 942], 'P1-3: A must enter arrivedIds')
    assert.deepEqual([...recABB.clearDraftIds], [940], 'P1-3: A was draft must be cleared')

    // Cross carry + sent merge: A in queuedCarry, B in sent, single logged turn "A\nB".
    const carryA = [{ id: 950, text: 'A', after: 10, at: t0, queueKey: -1000 }]
    const sentB = [{ id: 951, text: 'B', was: 'B', bind: bindKey, after: 10, gen: 1, at: t0 + 200, state: 'waiting' }]
    const recCross = reconcileStrongSent({
      mineForThis: sentB,
      entrySubs: [{ key: 50, seq: 50, ts: tsLater, text: 'A\nB' }],
      allQueueSubs: [],
      queueShown: false,
      used: new Set([-1000]),
      existingCarry: carryA,
      nowMs: t0 + 2000,
      agentKind: 'claude',
      agentStatus: 'working',
    })
    assert.equal(recCross.nextCarry.length, 0, 'P1-3: carry A consumed in cross-boundary A\\nB merge')
    assert.deepEqual([...recCross.goneIds], [951], 'P1-3: sent B reconciled in cross-boundary A\\nB merge')
    assert.deepEqual([...recCross.arrivedIds], [951])
    assert.deepEqual([...recCross.clearDraftIds], [951])
    assert.deepEqual([...recCross.claimedUsedKeys], [50])

    // Codex unqueued batch via reconcileStrongSent records arrivedIds and clears drafts (P2-4).
    const sentUnqueued = [
      { id: 960, text: 'first part', was: 'first part', unqueued: true, bind: bindKey, after: 10, gen: 1, at: t0, state: 'waiting' },
      { id: 961, text: 'unrelated', bind: bindKey, after: 10, gen: 1, at: t0 + 50, state: 'waiting' },
      { id: 962, text: 'second part', was: 'second part', unqueued: true, bind: bindKey, after: 10, gen: 1, at: t0 + 100, state: 'waiting' },
    ]
    const recUnq = reconcileStrongSent({
      mineForThis: sentUnqueued,
      entrySubs: [{ key: 60, seq: 60, ts: tsLater, text: 'first part\nsecond part' }],
      allQueueSubs: [],
      queueShown: false,
      used: new Set(),
      existingCarry: [],
      nowMs: t0 + 2000,
    })
    assert.deepEqual([...recUnq.goneIds].sort((a, b) => a - b), [960, 962])
    assert.deepEqual([...recUnq.arrivedIds].sort((a, b) => a - b), [960, 962])
    assert.deepEqual([...recUnq.clearDraftIds].sort((a, b) => a - b), [960, 962])
  }

  // 8e. P2-2: Entering `isBusyNow === true` clears `quiet: true` AND `idleSinceMs`,
  //     so returning to idle waits a fresh full 30s before re-showing sync notice.
  {
    const ofThis = (b) => b === bindKey
    let quietList = [
      { id: 970, bind: bindKey, text: '等待同步', at: t0, state: 'waiting', looked: true, quiet: true, idleSinceMs: t0 },
    ]
    quietList = syncPendingIdleAnchors(quietList, { ofThis, isBusyNow: true, nowMs: t0 + 40_000 }) ?? quietList
    assert.equal(quietList[0].quiet, false, 'P2-2: re-entering busy must clear quiet')
    assert.equal(quietList[0].idleSinceMs, undefined, 'P2-2: re-entering busy must clear idleSinceMs')

    // Return to idle at t0 + 100s -> stamps idleSinceMs = t0 + 100s, does NOT immediately show quiet!
    const tBackIdle = t0 + 100_000
    quietList = syncPendingIdleAnchors(quietList, { ofThis, isBusyNow: false, nowMs: tBackIdle }) ?? quietList
    assert.equal(quietList[0].quiet, false)
    assert.equal(quietList[0].idleSinceMs, tBackIdle)
    assert.equal(
      advancePendingTimers(quietList, {
        ofThis,
        panelOpenNow: false,
        isBusyNow: false,
        nowMs: tBackIdle + 29_999,
        commandNoteMs: 8_000,
        lookAfterMs: 4_000,
        lookWithinMs: 60_000,
        quietAfterMs: 30_000,
      }),
      null,
      'P2-2: must wait full 30s after returning to idle',
    )
    quietList =
      advancePendingTimers(quietList, {
        ofThis,
        panelOpenNow: false,
        isBusyNow: false,
        nowMs: tBackIdle + 30_000,
        commandNoteMs: 8_000,
        lookAfterMs: 4_000,
        lookWithinMs: 60_000,
        quietAfterMs: 30_000,
      }) ?? quietList
    assert.equal(quietList[0].quiet, true)
  }

  // 8f. P2-5: Non-assertive exitedNote wording in zh & en.
  assert.ok(
    i18nSrc.includes("'convo.pending.exitedNote': '智能体已退出，未能确认此消息在退出前是否已处理，重发前请先核对。'"),
    'P2-5 zh exitedNote wording',
  )
  assert.ok(
    i18nSrc.includes("'convo.pending.exitedNote': 'The agent exited before this message could be confirmed in history — check before resending.'"),
    'P2-5 en exitedNote wording',
  )
}

// ===========================================================================
// 9. Round-2 Review Convergence Regressions (Symmetrical P0-1, P1-1..P1-6)
// ===========================================================================
{
  // 9a. Symmetrical P0-1: A="继续" + B="检查" merged into two-line log "继续\n检查"
  //     while single-line C="继续检查" (with `was` or `unknownResult`) is pending ->
  //     A & B reconcile via Pass 1B, C stays intact and its `was` draft is NEVER cleared!
  {
    assert.equal(sameLineStructureMessage('继续\n检查', '继续检查'), false)
    assert.equal(sameLineStructureMessage('继续检查', '继续检查'), true)
    assert.equal(sameLineStructureMessage('继续\n检查', '继续\n检查'), true)
    assert.equal(sameLineStructureMessage('[Image #1]\n看看', '/a.png\n看看'), true)

    const sentReverse = [
      { id: 1001, text: '继续', bind: bindKey, after: 10, gen: 1, at: t0, state: 'waiting' },
      { id: 1002, text: '检查', bind: bindKey, after: 10, gen: 1, at: t0 + 100, state: 'waiting' },
      { id: 1003, text: '继续检查', was: '继续检查', bind: bindKey, after: 10, gen: 1, at: t0 + 200, state: 'waiting' },
    ]
    const mergedLog = [{ key: 110, seq: 110, ts: tsLater, text: '继续\n检查' }]
    const recRev = reconcileStrongSent({
      mineForThis: sentReverse,
      entrySubs: mergedLog,
      allQueueSubs: [],
      queueShown: false,
      used: new Set(),
      existingCarry: [],
      nowMs: t0 + 1000,
    })
    assert.deepEqual([...recRev.goneIds].sort((a, b) => a - b), [1001, 1002], 'R2 P0-1: two-line 继续\\n检查 must match [A, B], NOT single-line C')
    assert.deepEqual([...recRev.clearDraftIds], [], 'R2 P0-1: single-line C was draft must NEVER be cleared')

    // Even if A & B are absent, single-line C with `was` or `unknownResult` must NOT be cleared by two-line "继续\n检查".
    const recCOnly = reconcileStrongSent({
      mineForThis: [
        { id: 1004, text: '继续检查', was: '继续检查', unknownResult: true, bind: bindKey, after: 10, gen: 1, at: t0, state: 'waiting' },
      ],
      entrySubs: mergedLog,
      allQueueSubs: [],
      queueShown: false,
      used: new Set(),
      existingCarry: [],
      nowMs: t0 + 1000,
    })
    assert.equal(recCOnly.goneIds.size, 0, 'R2 P0-1: Pass 1C fallback must never clear protected was/unknownResult across line-structure mismatch')
    assert.equal(recCOnly.clearDraftIds.size, 0)

    // Instance-level duplicate-slice ambiguity: [A1(unknownResult), B1, A2, B2] vs single "A\nB".
    const dupSlices = [
      { id: 1011, text: 'A', unknownResult: true, bind: bindKey, after: 10, gen: 1, at: t0, state: 'waiting' },
      { id: 1012, text: 'B', bind: bindKey, after: 10, gen: 1, at: t0 + 100, state: 'waiting' },
      { id: 1013, text: 'A', bind: bindKey, after: 10, gen: 1, at: t0 + 200, state: 'waiting' },
      { id: 1014, text: 'B', bind: bindKey, after: 10, gen: 1, at: t0 + 300, state: 'waiting' },
    ]
    const recDupSlices = reconcileStrongSent({
      mineForThis: dupSlices,
      entrySubs: [{ key: 111, seq: 111, ts: tsLater, text: 'A\nB' }],
      allQueueSubs: [],
      queueShown: false,
      used: new Set(),
      existingCarry: [],
      nowMs: t0 + 1000,
    })
    assert.equal(recDupSlices.goneIds.size, 0, 'R2 P1-3: duplicate [A,B] slices touching unknownResult must refuse ambiguous single A\\nB match')
  }

  // 9b. R2 P1-1: In-flight `sending` `/rename alpha` MUST NOT be consumed by `/rename beta`.
  {
    const sendingCmd = [
      { id: 1020, text: '/rename alpha', bind: bindKey, after: 10, gen: 1, at: t0, state: 'sending' },
    ]
    const betaEntry = [{ key: 120, seq: 120, ts: tsLater, text: '/rename beta' }]
    const betaQueue = queueRows([{ text: '/rename beta', ts: tsLater }])
    assert.deepEqual(pairSent(sendingCmd, betaEntry, new Set()), [], 'R2 P1-1: sending /rename alpha must not match /rename beta turn')
    assert.deepEqual(pairSent(sendingCmd, betaQueue, new Set()), [], 'R2 P1-1: sending /rename alpha must not match /rename beta queue')

    const alphaEntry = [{ key: 121, seq: 121, ts: tsLater, text: '/rename alpha' }]
    assert.equal(pairSent(sendingCmd, alphaEntry, new Set()).length, 1)
  }

  // 9c. R2 P1-2: Cross `queuedCarry + sent` bare `[Image #1]` conflict + multi-image order check.
  {
    // Multi-image order: [a.png, b.png] MUST NOT match [b.png, a.png]!
    assert.equal(sameMessage('/b.png /a.png 看看', '/a.png /b.png 看看'), false, 'R2 P1-2: image order mismatch must fail')
    assert.equal(sameMessage('/a.png /b.png 看看', '/a.png /b.png 看看'), true, 'R2 P1-2: matching image order succeeds')
    const recOrderMismatch = reconcileStrongSent({
      mineForThis: [
        { id: 1030, text: '/a.png /b.png 看看', was: '/a.png /b.png 看看', bind: bindKey, after: 10, gen: 1, at: t0, state: 'waiting' },
      ],
      entrySubs: [{ key: 130, seq: 130, ts: tsLater, text: '/b.png /a.png 看看', imagePaths: ['/b.png', '/a.png'] }],
      allQueueSubs: [],
      queueShown: false,
      used: new Set(),
      existingCarry: [],
      nowMs: t0 + 1000,
    })
    assert.equal(recOrderMismatch.goneIds.size, 0, 'R2 P1-2: reversed image order must not reconcile or clear draft')
    assert.equal(recOrderMismatch.clearDraftIds.size, 0)

    // Cross carry + sent bare `[Image #1]` conflict: carry=/a.png\n看看, sent=/b.png\n看看.
    const carryImgA = [{ id: 1031, text: '/a.png\n看看', after: 10, at: t0, queueKey: -2001 }]
    const sentImgB = [{ id: 1032, text: '/b.png\n看看', was: '/b.png\n看看', bind: bindKey, after: 10, gen: 1, at: t0 + 200, state: 'waiting' }]
    const bareEntry = [{ key: 131, seq: 131, ts: tsLater, text: '[Image #1]\n看看' }]
    const recCrossBare = reconcileStrongSent({
      mineForThis: sentImgB,
      entrySubs: bareEntry,
      allQueueSubs: [],
      queueShown: false,
      used: new Set([-2001]),
      existingCarry: carryImgA,
      nowMs: t0 + 1000,
      agentKind: 'claude',
      agentStatus: 'working',
    })
    assert.equal(recCrossBare.claimedUsedKeys.size, 0, 'R2 P1-2: seq=131 must NOT be claimed by carry=/a.png when sent=/b.png conflicts')
    assert.equal(recCrossBare.goneIds.size, 0)
    assert.equal(recCrossBare.nextCarry.length, 1)

    // Next poll enriches seq=131 with `/b.png` -> sent=/b.png reconciles cleanly!
    const enrichedB = buildUserEntrySubmissions([
      {
        role: 'user',
        seq: 131,
        ts: tsLater,
        parts: [
          { kind: 'image', path: '/b.png' },
          { kind: 'text', text: '看看' },
        ],
      },
    ])
    const recCrossEnriched = reconcileStrongSent({
      mineForThis: sentImgB,
      entrySubs: enrichedB,
      allQueueSubs: [],
      queueShown: false,
      used: new Set([-2001]),
      existingCarry: recCrossBare.nextCarry,
      nowMs: t0 + 2000,
      agentKind: 'claude',
      agentStatus: 'working',
    })
    assert.deepEqual([...recCrossEnriched.goneIds], [1032], 'R2 P1-2: enriched /b.png reconciles sent B')
    assert.deepEqual([...recCrossEnriched.clearDraftIds], [1032])
  }

  // 9d. R2 P1-3: `[carry:A, sent:B, sent:A2]` vs simultaneous `["A\nB", "A"]` reconciles ALL THREE!
  {
    const carryA = [{ id: 1040, text: 'A', after: 10, at: t0, queueKey: -3001 }]
    const sentBA = [
      { id: 1041, text: 'B', was: 'B', bind: bindKey, after: 10, gen: 1, at: t0 + 100, state: 'waiting' },
      { id: 1042, text: 'A', was: 'A', bind: bindKey, after: 10, gen: 1, at: t0 + 200, state: 'waiting' },
    ]
    const simultaneousLogs = [
      { key: 140, seq: 140, ts: tsLater, text: 'A\nB' },
      { key: 141, seq: 141, ts: '2026-12-22T12:00:08Z', text: 'A' },
    ]
    const recSimult = reconcileStrongSent({
      mineForThis: sentBA,
      entrySubs: simultaneousLogs,
      allQueueSubs: [],
      queueShown: false,
      used: new Set([-3001]),
      existingCarry: carryA,
      nowMs: t0 + 2000,
      agentKind: 'claude',
      agentStatus: 'working',
    })
    assert.equal(recSimult.nextCarry.length, 0, 'R2 P1-3: carry A consumed in A\\nB')
    assert.deepEqual([...recSimult.goneIds].sort((a, b) => a - b), [1041, 1042], 'R2 P1-3: both sent B and sent A2 reconciled in one pass')
    assert.deepEqual([...recSimult.clearDraftIds].sort((a, b) => a - b), [1041, 1042])
    assert.deepEqual([...recSimult.claimedUsedKeys].sort((a, b) => a - b), [140, 141])
  }

  // 9e. R2 P1-6: O(L) linear performance — 6,000-line (~12 KB) message + short message
  //     merged match must complete in < 15 ms (down from ~548 ms O(L^2)).
  {
    const bigLines = Array.from({ length: 6000 }, (_, i) => `x${i % 10}`).join('\n')
    const shortTail = 'ok'
    const mergedBig = { key: 150, seq: 150, ts: tsLater, text: `${bigLines}\n${shortTail}` }
    const bigGroup = [
      { id: 1050, text: bigLines, bind: bindKey, after: 10, gen: 1, at: t0, state: 'waiting' },
      { id: 1051, text: shortTail, bind: bindKey, after: 10, gen: 1, at: t0 + 100, state: 'waiting' },
    ]
    // Warm up JIT once, then measure cold submission object (uncached WeakMap)
    assert.equal(matchesLineSeparatedMergedGroup({ text: `${bigLines}\n${shortTail}` }, bigGroup), true)
    const coldSub = { key: 151, seq: 151, ts: tsLater, text: `${bigLines}\n${shortTail}` }
    const startNs = process.hrtime.bigint()
    const okMerge = matchesLineSeparatedMergedGroup(coldSub, bigGroup)
    const elapsedMs = Number(process.hrtime.bigint() - startNs) / 1e6
    assert.equal(okMerge, true)
    assert.ok(elapsedMs < 15, `R2 P1-6: 6000-line merged match took ${elapsedMs.toFixed(2)} ms, expected < 15 ms`)

    const startRecNs = process.hrtime.bigint()
    const recBig = reconcileStrongSent({
      mineForThis: bigGroup,
      entrySubs: [mergedBig],
      allQueueSubs: [],
      queueShown: false,
      used: new Set(),
      existingCarry: [],
      nowMs: t0 + 1000,
    })
    const recMs = Number(process.hrtime.bigint() - startRecNs) / 1e6
    assert.deepEqual([...recBig.goneIds].sort((a, b) => a - b), [1050, 1051])
    assert.ok(recMs < 15, `R2 P1-6: 6000-line reconcileStrongSent took ${recMs.toFixed(2)} ms, expected < 15 ms`)
  }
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
