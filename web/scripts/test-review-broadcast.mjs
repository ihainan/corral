import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

async function transpileTs(code) {
  try {
    const mod = await import('node:module')
    if (typeof mod.stripTypeScriptTypes === 'function') {
      return mod.stripTypeScriptTypes(code, { mode: 'transform' })
    }
  } catch {
    /* fall back to typescript */
  }
  const { default: ts } = await import('typescript-api')
  return ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
}

const toDataUrl = (js) => `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`

// Minimal window/storage stubs for storage.ts in Node.
function makeMockStorage(opts = {}) {
  const map = new Map()
  return {
    _map: map,
    get(k) {
      if (opts.throwGet) throw new Error('storage blocked')
      return map.has(k) ? map.get(k) : null
    },
    set(k, v) {
      if (opts.throwSet) throw new Error('QuotaExceededError')
      if (opts.dropSet) return
      map.set(k, String(v))
    },
    remove(k) {
      if (opts.throwRemove) throw new Error('storage blocked')
      map.delete(k)
    },
  }
}

const storageJs = await transpileTs(readSrc('../src/storage.ts'))
const storageUrl = toDataUrl(storageJs)
const reviewCommentsJs = (await transpileTs(readSrc('../src/terminal/reviewComments.ts'))).replace(
  /from ['"]\.\.\/storage['"]/g,
  `from ${JSON.stringify(storageUrl)}`,
)
const broadcastLogicJs = await transpileTs(readSrc('../src/terminal/broadcastLogic.ts'))

const review = await import(toDataUrl(reviewCommentsJs))
const broadcast = await import(toDataUrl(broadcastLogicJs))

// ---------------------------------------------------------------------------
// 1. Diff line numbers: deleted lines use old file number; added & context use new.
// ---------------------------------------------------------------------------
{
  assert.equal(review.diffLineKindFromPrefix('+'), 'add')
  assert.equal(review.diffLineKindFromPrefix('-'), 'del')
  assert.equal(review.diffLineKindFromPrefix(' '), 'ctx')
  assert.equal(review.diffLineNumber('del', 42, 50), 42)
  assert.equal(review.diffLineNumber('add', 42, 50), 50)
  assert.equal(review.diffLineNumber('ctx', 42, 50), 50)

  const collected = review.collectDiffLines([
    {
      old_start: 10,
      new_start: 20,
      lines: [
        ' const a = 1', // old 10, new 20 -> ctx 20
        '-const oldVal = 2', // old 11 -> del 11
        '+const newVal = 3', // new 21 -> add 21
        ' return newVal', // old 12, new 22 -> ctx 22
      ],
    },
  ])
  assert.equal(collected.lines.get(review.reviewCommentSideKey('ctx', 20)), 'const a = 1')
  assert.equal(collected.lines.get(review.reviewCommentSideKey('del', 11)), 'const oldVal = 2')
  assert.equal(collected.lines.get(review.reviewCommentSideKey('add', 21)), 'const newVal = 3')
  assert.equal(collected.lines.get(review.reviewCommentSideKey('ctx', 22)), 'return newVal')
  assert.equal(collected.maxOld, 12)
  assert.equal(collected.maxNew, 22)

  // Replaced line at same number produces distinct IDs for deleted vs added line.
  const delId = review.reviewCommentLineId('src/app.ts', 'del', 42)
  const addId = review.reviewCommentLineId('src/app.ts', 'add', 42)
  const ctxId = review.reviewCommentLineId('src/app.ts', 'ctx', 42)
  assert.notEqual(delId, addId, 'deleted line 42 and added line 42 must have distinct IDs')
  assert.equal(addId, ctxId, 'added and context lines share the new-file line identity')
}

// ---------------------------------------------------------------------------
// 2. Comment storage scoped by (session, pane, work/base) + try/catch memory fallback.
// ---------------------------------------------------------------------------
{
  const scopeWork = { sid: 's1', pane: 'w1:p1', against: 'work' }
  const scopeBase = { sid: 's1', pane: 'w1:p1', against: 'base' }
  const scopeOtherPane = { sid: 's1', pane: 'w1:p2', against: 'work' }
  assert.notEqual(review.reviewCommentScopeKey(scopeWork), review.reviewCommentScopeKey(scopeBase))
  assert.notEqual(review.reviewCommentScopeKey(scopeWork), review.reviewCommentScopeKey(scopeOtherPane))

  const backing = makeMockStorage()
  const store = review.createReviewCommentStore(backing)

  let list = review.upsertReviewComment([], {
    path: 'internal/web/git_changes.go',
    kind: 'add',
    line: 42,
    code: 'return nil',
    text: 'Handle the error here.',
    now: 1000,
  })
  store.save(scopeWork, list)
  assert.equal(store.load(scopeWork).length, 1)
  assert.equal(store.load(scopeBase).length, 0)
  assert.equal(store.load(scopeOtherPane).length, 0)

  // Edit existing comment on the same line.
  list = review.upsertReviewComment(list, {
    path: 'internal/web/git_changes.go',
    kind: 'add',
    line: 42,
    code: 'return nil',
    text: 'Wrap and return err.',
    now: 2000,
  })
  assert.equal(list.length, 1)
  assert.equal(list[0].text, 'Wrap and return err.')
  assert.equal(list[0].createdAt, 1000)

  // Delete comment via removeReviewComment or empty upsert.
  const removed = review.removeReviewComment(list, list[0].id)
  assert.equal(removed.length, 0)
  assert.equal(
    review.upsertReviewComment(list, {
      path: 'internal/web/git_changes.go',
      kind: 'add',
      line: 42,
      code: 'return nil',
      text: '   ',
    }).length,
    0,
  )

  // Clear removes persisted entry.
  store.clear(scopeWork)
  assert.equal(store.load(scopeWork).length, 0)
  assert.equal(backing._map.size, 0)

  // Storage throws on get/set/remove -> falls back to memory without throwing.
  const broken = makeMockStorage({ throwGet: true, throwSet: true, throwRemove: true })
  const memStore = review.createReviewCommentStore(broken)
  assert.deepEqual(memStore.load(scopeWork), [])
  memStore.save(scopeWork, list)
  const loadedFromMem = memStore.load(scopeWork)
  assert.equal(loadedFromMem.length, 1)
  assert.equal(loadedFromMem[0].text, 'Wrap and return err.')
  memStore.clear(scopeWork)
  assert.equal(memStore.load(scopeWork).length, 0)

  // Silent write drop (e.g. localStorage wrapper swallowing QuotaExceededError) -> stays in memory.
  const silentDrop = makeMockStorage({ dropSet: true })
  const dropStore = review.createReviewCommentStore(silentDrop)
  dropStore.save(scopeWork, list)
  assert.equal(dropStore.load(scopeWork).length, 1)
}

// ---------------------------------------------------------------------------
// 3. Diff refresh reconciliation & stale marking (preserving original code).
// ---------------------------------------------------------------------------
{
  const cAdd = review.upsertReviewComment([], {
    path: 'a.go',
    kind: 'add',
    line: 12,
    code: 'x := 1',
    text: 'rename x',
    now: 1,
  })[0]
  const cDel = review.upsertReviewComment([], {
    path: 'a.go',
    kind: 'del',
    line: 8,
    code: 'oldCall()',
    text: 'why removed?',
    now: 2,
  })[0]
  const cOmitted = review.upsertReviewComment([], {
    path: 'big.go',
    kind: 'ctx',
    line: 50,
    code: 'keep()',
    text: 'check this',
    now: 3,
  })[0]
  const cGoneFile = review.upsertReviewComment([], {
    path: 'reverted.go',
    kind: 'add',
    line: 3,
    code: 'tmp()',
    text: 'clean up',
    now: 4,
  })[0]

  const refreshed = review.reconcileReviewComments(
    [cAdd, cDel, cOmitted, cGoneFile],
    [
      {
        path: 'a.go',
        hunks: [
          {
            old_start: 8,
            new_start: 11,
            lines: [
              '-oldCall()', // del 8 unchanged
              ' ctxLine()', // old 9, new 11
              '+x := 2', // add 12 CHANGED (was 'x := 1')
            ],
          },
        ],
      },
      {
        path: 'big.go',
        omitted: true,
      },
    ],
  )

  const byId = new Map(refreshed.map((c) => [c.id, c]))
  assert.equal(byId.get(cAdd.id).stale, true, 'changed line content must be marked stale')
  assert.equal(byId.get(cAdd.id).code, 'x := 1', 'original code must be preserved on stale comment')
  assert.equal(byId.get(cDel.id).stale, false, 'unchanged deleted line stays fresh')
  assert.equal(byId.get(cOmitted.id).stale, false, 'omitted file without loaded hunks must not be falsely marked stale')
  assert.equal(byId.get(cGoneFile.id).stale, true, 'comment on disappeared file must be marked stale')

  // Editing text on a stale comment preserves the original quoted code and stale flag.
  const editedStale = review.upsertReviewComment(refreshed, {
    path: 'a.go',
    kind: 'add',
    line: 12,
    code: 'x := 2',
    text: 'still needs better name',
    keepOriginalCode: true,
  })
  const editedItem = editedStale.find((c) => c.id === cAdd.id)
  assert.equal(editedItem.code, 'x := 1')
  assert.equal(editedItem.stale, true)
  assert.equal(editedItem.text, 'still needs better name')
}

// ---------------------------------------------------------------------------
// 4. Formatted review message text (English punctuation, removed line marker, multiline indent).
// ---------------------------------------------------------------------------
{
  let items = []
  items = review.upsertReviewComment(items, {
    path: 'b.go',
    kind: 'del',
    line: 19,
    code: 'legacyCleanup()',
    text: 'Was this intentional?\nLine two of note.',
    now: 1,
  })
  items = review.upsertReviewComment(items, {
    path: 'a.go',
    kind: 'add',
    line: 42,
    code: 'return fmt.Errorf("boom")',
    text: 'Include context id.',
    now: 2,
  })
  items = review.upsertReviewComment(items, {
    path: 'a.go',
    kind: 'del',
    line: 42,
    code: 'return nil',
    text: 'Keep fallback.',
    now: 3,
  })
  // Even if stale, formatting still quotes the original code line.
  items[1] = { ...items[1], stale: true }

  const msg = review.formatReviewCommentsMessage(items, ['a.go', 'b.go'])
  assert.equal(
    msg,
    [
      'Review comments on the current changes:',
      '',
      '1. a.go:42 (removed line)',
      '   > return nil',
      '   Keep fallback.',
      '',
      '2. a.go:42',
      '   > return fmt.Errorf("boom")',
      '   Include context id.',
      '',
      '3. b.go:19 (removed line)',
      '   > legacyCleanup()',
      '   Was this intentional?',
      '   Line two of note.',
    ].join('\n'),
  )
  assert.equal(review.formatReviewCommentsMessage([]), '')
}

// ---------------------------------------------------------------------------
// 5. Broadcast target eligibility checks.
// ---------------------------------------------------------------------------
{
  // Eligible idle / done / working agents.
  assert.deepEqual(
    broadcast.evaluateBroadcastTarget({
      sessionState: 'running',
      persistence: 'herdr',
      program: 'claude',
      status: 'idle',
      hasRow: true,
    }),
    { eligible: true, busy: false },
  )
  assert.deepEqual(
    broadcast.evaluateBroadcastTarget({
      sessionState: 'running',
      persistence: 'herdr',
      program: 'codex',
      status: 'working',
      hasRow: true,
    }),
    { eligible: true, busy: true },
  )

  // Ineligible: offline / reconnecting.
  assert.deepEqual(
    broadcast.evaluateBroadcastTarget({ sessionState: 'reconnecting', persistence: 'herdr', hasRow: true }),
    { eligible: false, reason: 'reconnecting' },
  )
  assert.deepEqual(
    broadcast.evaluateBroadcastTarget({ sessionState: 'running', persistence: 'herdr', lost: true, hasRow: true }),
    { eligible: false, reason: 'offline' },
  )

  // Ineligible: read-only Pi.
  assert.deepEqual(
    broadcast.evaluateBroadcastTarget({ sessionState: 'running', persistence: 'herdr', program: 'pi', status: 'idle', hasRow: true }),
    { eligible: false, reason: 'read_only' },
  )

  // Ineligible: waiting for answer card (status blocked, held perm, asking, waitingFor permission prompt).
  assert.deepEqual(
    broadcast.evaluateBroadcastTarget({ sessionState: 'running', persistence: 'herdr', program: 'claude', liveStatus: 'blocked', hasRow: true }),
    { eligible: false, reason: 'waiting_card' },
  )
  assert.deepEqual(
    broadcast.evaluateBroadcastTarget({ sessionState: 'running', persistence: 'herdr', program: 'claude', status: 'working', hasHeldPerm: true, hasRow: true }),
    { eligible: false, reason: 'waiting_card' },
  )
  assert.deepEqual(
    broadcast.evaluateBroadcastTarget({ sessionState: 'running', persistence: 'tmux', agentStatus: 'waiting', waitingFor: 'permission prompt', hasRow: true }),
    { eligible: false, reason: 'waiting_card' },
  )

  // Ineligible: terminal dialog / picker open.
  assert.deepEqual(
    broadcast.evaluateBroadcastTarget({ sessionState: 'running', persistence: 'tmux', agentStatus: 'waiting', waitingFor: 'dialog open', hasRow: true }),
    { eligible: false, reason: 'dialog_open' },
  )
  assert.deepEqual(
    broadcast.evaluateBroadcastTarget({ sessionState: 'running', persistence: 'herdr', blockerReason: 'picker', hasRow: true }),
    { eligible: false, reason: 'dialog_open' },
  )

  // Ineligible: input not visible / subagent view / other view / terminal draft.
  assert.deepEqual(
    broadcast.evaluateBroadcastTarget({ sessionState: 'running', persistence: 'herdr', blockerReason: 'no_input', hasRow: true }),
    { eligible: false, reason: 'no_input' },
  )
  assert.deepEqual(
    broadcast.evaluateBroadcastTarget({ sessionState: 'running', persistence: 'herdr', blockerReason: 'subagent_view', hasRow: true }),
    { eligible: false, reason: 'no_input' },
  )
  assert.deepEqual(
    broadcast.evaluateBroadcastTarget({ sessionState: 'running', persistence: 'herdr', blockerReason: 'box_draft', hasRow: true }),
    { eligible: false, reason: 'terminal_draft' },
  )

  // Ineligible: plain tmux with no detected agent and no bind, unsupported persistence, or already sending.
  assert.deepEqual(
    broadcast.evaluateBroadcastTarget({ sessionState: 'running', persistence: 'tmux', hasRow: false, hasBind: false }),
    { eligible: false, reason: 'no_agent' },
  )
  assert.deepEqual(
    broadcast.evaluateBroadcastTarget({ sessionState: 'running', persistence: 'none', hasRow: true }),
    { eligible: false, reason: 'unsupported' },
  )
  assert.deepEqual(
    broadcast.evaluateBroadcastTarget({ sessionState: 'running', persistence: 'herdr', hasRow: true, sending: true }),
    { eligible: false, reason: 'sending' },
  )
}

// ---------------------------------------------------------------------------
// 6. Broadcast result summary, selection filtering, and retry keys.
// ---------------------------------------------------------------------------
{
  const filtered = broadcast.filterEligibleSelectedKeys(new Set(['a', 'b', 'c']), [
    { key: 'a', eligible: true },
    { key: 'b', eligible: false },
    { key: 'c', eligible: true },
  ])
  assert.deepEqual([...filtered], ['a', 'c'])

  const results = [
    { key: 'a', title: 'Agent A', status: 'sent' },
    { key: 'b', title: 'Agent B', status: 'queued' },
    { key: 'c', title: 'Agent C', status: 'rejected', reason: 'Input not visible' },
    { key: 'd', title: 'Agent D', status: 'pending' },
    { key: 'e', title: 'Agent E', status: 'skipped', reason: 'Skipped: agent changed' },
  ]
  const sum = broadcast.summarizeBroadcastResults(results)
  assert.deepEqual(sum, {
    total: 5,
    sent: 1,
    queued: 1,
    skipped: 1,
    uncertain: 0,
    rejected: 1,
    pending: 1,
    done: 4,
    allSucceeded: false,
    hasRejected: true,
    hasUncertain: false,
  })
  // Skipped targets (replaced agents) must NOT be auto-selected by "Retry failed".
  assert.deepEqual(broadcast.failedBroadcastKeys(results), ['c'])

  const allOk = broadcast.summarizeBroadcastResults([
    { key: 'a', title: 'Agent A', status: 'sent' },
    { key: 'b', title: 'Agent B', status: 'queued' },
  ])
  assert.equal(allOk.allSucceeded, true)
  assert.equal(allOk.hasRejected, false)
  assert.equal(allOk.skipped, 0)

  const withOnlySkipped = broadcast.summarizeBroadcastResults([
    { key: 'a', title: 'Agent A', status: 'sent' },
    { key: 'e', title: 'Agent E', status: 'skipped', reason: 'Skipped: agent changed' },
  ])
  assert.equal(withOnlySkipped.allSucceeded, false)
  assert.equal(withOnlySkipped.hasRejected, false)
  assert.equal(withOnlySkipped.skipped, 1)
}

// ---------------------------------------------------------------------------
// 6b. F3: Broadcast target identity pinning rejects replaced agents in same pane.
// ---------------------------------------------------------------------------
{
  const originalBind = {
    pane: 'w1:p2',
    terminal_id: 'term-old',
    pid: 12345,
    start: 987654321,
    session: 'sess-aaa-111',
    agent: 'claude',
  }
  const pinned = broadcast.broadcastIdentityFromBind(originalBind)
  assert.equal(broadcast.broadcastIdentityHasProcess(pinned), true)

  // Identical live bind passes and returns bind carrying the pinned identity fields.
  const matched = broadcast.pinBroadcastBind(pinned, { ...originalBind })
  assert.ok(matched)
  assert.equal(matched.pid, 12345)
  assert.equal(matched.start, 987654321)
  assert.equal(matched.session, 'sess-aaa-111')
  assert.equal(matched.pane, 'w1:p2')

  // Replaced by another process (different pid) in the same pane -> rejected (returns null).
  assert.equal(
    broadcast.pinBroadcastBind(pinned, { ...originalBind, pid: 22222 }),
    null,
    'pid change must skip broadcast send',
  )
  // PID reused with different start time -> rejected.
  assert.equal(
    broadcast.pinBroadcastBind(pinned, { ...originalBind, start: 999999999 }),
    null,
    'process start time change must skip broadcast send',
  )
  // Same process/pane but new session ID -> rejected.
  assert.equal(
    broadcast.pinBroadcastBind(pinned, { ...originalBind, session: 'sess-bbb-222' }),
    null,
    'session ID change must skip broadcast send',
  )
  // Different agent program in same pane -> rejected.
  assert.equal(
    broadcast.pinBroadcastBind(pinned, { ...originalBind, agent: 'codex' }),
    null,
    'agent program change must skip broadcast send',
  )
  // Different terminal_id in same pane -> rejected.
  assert.equal(
    broadcast.pinBroadcastBind(pinned, { ...originalBind, terminal_id: 'term-new' }),
    null,
    'terminal_id change must skip broadcast send',
  )
  // Partial identity (unmounted target without pid/start yet) still catches agent/session/terminalId change.
  const partialPinned = broadcast.broadcastIdentityFromBind(null, {
    pane: 'w1:p2',
    terminalId: 'term-old',
    session: 'sess-aaa-111',
    agent: 'claude',
  })
  assert.equal(broadcast.broadcastIdentityHasProcess(partialPinned), false)
  assert.equal(
    broadcast.pinBroadcastBind(partialPinned, { ...originalBind, session: 'sess-bbb-222' }),
    null,
  )
  assert.ok(broadcast.pinBroadcastBind(partialPinned, originalBind))
}

// ---------------------------------------------------------------------------
// 7. i18n parity & architecture guards (shared send path + storage cleanup).
// ---------------------------------------------------------------------------
{
  const i18nSrc = readSrc('../src/i18n.ts')
  const requiredKeys = [
    'gch.review.addLineAria',
    'gch.review.editLineAria',
    'gch.review.addTitle',
    'gch.review.editTitle',
    'gch.review.placeholder',
    'gch.review.comment',
    'gch.review.editComment',
    'gch.review.lineChanged',
    'gch.review.removedLine',
    'gch.review.pendingCount',
    'gch.review.staleCount',
    'gch.review.fileCount',
    'gch.review.send',
    'gch.review.hintDesktop',
    'gch.review.hintTouch',
    'gch.review.orphanedTitle',
    'gch.review.orphanedHint',
    'gch.review.previewTitle',
    'gch.review.previewSub',
    'gch.review.confirmSend',
    'gch.review.sending',
    'gch.review.sendFailed',
    'gch.review.sentToast',
    'gch.review.queuedToast',
    'broadcast.entry',
    'broadcast.title',
    'broadcast.sub',
    'broadcast.selectedCount',
    'broadcast.selectAll',
    'broadcast.clearSelection',
    'broadcast.searchPlaceholder',
    'broadcast.targetListAria',
    'broadcast.none',
    'broadcast.willQueue',
    'broadcast.messageLabel',
    'broadcast.placeholder',
    'broadcast.sendBtn',
    'broadcast.sendingProgress',
    'broadcast.summary',
    'broadcast.summaryWithSkipped',
    'broadcast.summaryWithUncertain',
    'broadcast.summaryWithSkippedAndUncertain',
    'broadcast.status.pending',
    'broadcast.status.sending',
    'broadcast.status.sent',
    'broadcast.status.queued',
    'broadcast.status.skipped',
    'broadcast.status.uncertain',
    'broadcast.status.rejected',
    'broadcast.skippedAgentChanged',
    'broadcast.retryFailed',
    'broadcast.sendAnother',
    'broadcast.sendFailed',
    'broadcast.reason.reconnecting',
    'broadcast.reason.offline',
    'broadcast.reason.readOnly',
    'broadcast.reason.waitingCard',
    'broadcast.reason.dialogOpen',
    'broadcast.reason.noInput',
    'broadcast.reason.terminalDraft',
    'broadcast.reason.noAgent',
    'broadcast.reason.unsupported',
    'broadcast.reason.sending',
  ]
  for (const key of requiredKeys) {
    const escaped = key.replace(/\./g, '\\.')
    const matches = i18nSrc.match(new RegExp(`'${escaped}':`, 'g')) ?? []
    assert.equal(matches.length, 2, `i18n.ts must define '${key}' in both zh and en`)
  }
  assert.ok(!i18nSrc.includes('子代理'), 'i18n.ts must not use legacy term 子代理')

  // Every broadcastIneligibleI18nKey maps to a defined key.
  const allReasons = [
    'reconnecting',
    'offline',
    'read_only',
    'waiting_card',
    'dialog_open',
    'no_input',
    'terminal_draft',
    'no_agent',
    'unsupported',
    'sending',
  ]
  for (const reason of allReasons) {
    const key = broadcast.broadcastIneligibleI18nKey(reason)
    assert.ok(requiredKeys.includes(key), `missing i18n key check for reason ${reason}: ${key}`)
  }

  // Only conversationSend.ts posts directly to /conversation/send.
  const agentsChatSrc = readSrc('../src/pages/AgentsChat.tsx')
  const changesViewSrc = readSrc('../src/terminal/changesView.tsx')
  const broadcastDlgSrc = readSrc('../src/terminal/BroadcastDialog.tsx')
  const convoSendSrc = readSrc('../src/terminal/conversationSend.ts')
  assert.ok(convoSendSrc.includes('/conversation/send'), 'conversationSend.ts must own POST /conversation/send')
  assert.ok(!agentsChatSrc.includes('/conversation/send\'') && !agentsChatSrc.includes('/conversation/send`'), 'AgentsChat.tsx must route sends through conversationSend.ts')
  assert.ok(!changesViewSrc.includes('/conversation/send'), 'changesView.tsx must not issue its own send request')
  assert.ok(!broadcastDlgSrc.includes('/conversation/send'), 'BroadcastDialog.tsx must not issue its own send request')
  assert.ok(broadcastDlgSrc.includes('onPinTarget'), 'BroadcastDialog.tsx must pin target identities at confirmation time')
  assert.ok(broadcastDlgSrc.includes('broadcast.skippedAgentChanged'), 'BroadcastDialog.tsx must label replaced targets as skipped')
  assert.ok(broadcastDlgSrc.includes("outcome.uncertain ? 'uncertain'"), 'BroadcastDialog.tsx must record uncertain targets separately from rejected')

  // Item 9: uncertain broadcast outcomes must NOT be selected by failedBroadcastKeys ("Retry failed").
  const mixedRes = [
    { key: 'a', title: 'A', status: 'sent' },
    { key: 'b', title: 'B', status: 'uncertain', reason: 'The message may have been submitted' },
    { key: 'c', title: 'C', status: 'rejected', reason: 'Could not verify the agent' },
    { key: 'd', title: 'D', status: 'skipped', reason: 'Skipped: agent changed' },
  ]
  const mixedSum = broadcast.summarizeBroadcastResults(mixedRes)
  assert.equal(mixedSum.sent, 1)
  assert.equal(mixedSum.uncertain, 1)
  assert.equal(mixedSum.rejected, 1)
  assert.equal(mixedSum.skipped, 1)
  assert.equal(mixedSum.done, 4)
  assert.equal(mixedSum.allSucceeded, false)
  assert.equal(mixedSum.hasRejected, true)
  assert.equal(mixedSum.hasUncertain, true)
  assert.deepEqual(broadcast.failedBroadcastKeys(mixedRes), ['c'], 'uncertain targets must never be re-selected by Retry failed')

  const onlyUncertain = [
    { key: 'a', title: 'A', status: 'sent' },
    { key: 'b', title: 'B', status: 'uncertain' },
  ]
  const uSum = broadcast.summarizeBroadcastResults(onlyUncertain)
  assert.equal(uSum.hasRejected, false, 'Retry failed button must not trigger for uncertain-only outcomes')
  assert.equal(uSum.hasUncertain, true)
  assert.equal(uSum.allSucceeded, false)
  assert.deepEqual(broadcast.failedBroadcastKeys(onlyUncertain), [])
  assert.ok(agentsChatSrc.includes('pinBroadcastBind'), 'AgentsChat.tsx must verify and pass pinned identity before broadcast send')
  assert.ok(agentsChatSrc.includes('pinBroadcastTarget'), 'AgentsChat.tsx must wire onPinTarget for unmounted broadcast targets')

  // storage.ts registers corral.reviewComments. for per-user isolation and logout cleanup.
  const storageSrc = readSrc('../src/storage.ts')
  assert.ok(storageSrc.includes("'corral.reviewComments.'"), 'storage.ts must register corral.reviewComments. prefix')
}

// ---------------------------------------------------------------------------
// 8. Batch 2 / Change 04 & 05: Snapshot-isolated removeReviewCommentsByIds,
//    store.removeIds, and strict parseReviewCommentsMessage
// ---------------------------------------------------------------------------
{
  const scope = { sid: 's-snap', pane: 'w1:p1', against: 'work' }
  const backing = makeMockStorage()
  const store = review.createReviewCommentStore(backing)

  // User writes 2 comments and clicks Send -> snapshot captures those 2 IDs.
  let list = review.upsertReviewComment([], {
    path: 'src/a.ts',
    kind: 'add',
    line: 10,
    code: 'const a = 1',
    text: 'Check edge case.',
    now: 1000,
  })
  list = review.upsertReviewComment(list, {
    path: 'src/b.ts',
    kind: 'del',
    line: 22,
    code: 'legacy()',
    text: 'Confirm removal.',
    now: 1001,
  })
  store.save(scope, list)
  const sentSnapshotIds = new Set(list.map((c) => c.id))

  // Pure helper removeReviewCommentsByIds removes only the snapshotted IDs.
  const cNew = review.upsertReviewComment(list, {
    path: 'src/c.ts',
    kind: 'add',
    line: 5,
    code: 'return ok',
    text: 'Added while request was in flight!',
    now: 1002,
  })
  const keptPure = review.removeReviewCommentsByIds(cNew, sentSnapshotIds)
  assert.equal(keptPure.length, 1)
  assert.equal(keptPure[0].path, 'src/c.ts')
  assert.equal(keptPure[0].text, 'Added while request was in flight!')

  // Store-level removeIds reads latest storage (including in-flight new comment)
  // and deletes ONLY sentSnapshotIds, preserving the newly added comment!
  store.save(scope, cNew)
  const remaining = store.removeIds(scope, sentSnapshotIds)
  assert.equal(remaining.length, 1, 'store.removeIds must preserve comments added while send was in flight')
  assert.equal(remaining[0].path, 'src/c.ts')
  assert.equal(store.load(scope).length, 1)
  assert.equal(store.load(scope)[0].text, 'Added while request was in flight!')

  // Removing the final comment cleans storage completely.
  const afterFinal = store.removeIds(scope, new Set([remaining[0].id]))
  assert.equal(afterFinal.length, 0)
  assert.equal(backing._map.size, 0)

  // P1 #2: removeMatchingReviewComments & store.removeMatching MUST preserve
  // a same-line comment edited from A -> B while A's send request was in flight!
  const scopeWork = { sid: 's-match', pane: 'p-1', against: 'work' }
  const scopeBase = { sid: 's-match', pane: 'p-1', against: 'base' }
  let matchList = []
  matchList = review.upsertReviewComment(matchList, {
    path: 'src/a.ts',
    kind: 'add',
    line: 10,
    code: 'const a = 1',
    text: 'Comment A (sent)',
    now: 2001,
  })
  matchList = review.upsertReviewComment(matchList, {
    path: 'src/b.ts',
    kind: 'add',
    line: 20,
    code: 'const b = 2',
    text: 'Unchanged comment (sent)',
    now: 2002,
  })
  const sentSnapshotTexts = new Map(matchList.map((c) => [c.id, c.text]))
  // While the send is in flight, user edits src/a.ts:add:10 to Comment B
  const editedInFlight = review.upsertReviewComment(matchList, {
    path: 'src/a.ts',
    kind: 'add',
    line: 10,
    code: 'const a = 1',
    text: 'Comment B (edited while sending)',
    now: 2003,
  })
  store.save(scopeWork, editedInFlight)
  // Also store an unrelated comment in scopeBase to verify scope isolation
  const baseList = review.upsertReviewComment([], {
    path: 'src/base.ts',
    kind: 'add',
    line: 5,
    code: 'base()',
    text: 'Base comment',
    now: 2004,
  })
  store.save(scopeBase, baseList)

  const afterMatch = store.removeMatching(scopeWork, sentSnapshotTexts)
  assert.equal(afterMatch.length, 1, 'removeMatching must preserve same-line comment edited to B while A was in flight')
  assert.equal(afterMatch[0].text, 'Comment B (edited while sending)')
  assert.equal(store.load(scopeWork).length, 1)
  assert.equal(store.load(scopeBase).length, 1, 'removing from scopeWork must never touch scopeBase')
  store.clear(scopeWork)
  store.clear(scopeBase)

  // Strict parseReviewCommentsMessage:
  const formatted = review.formatReviewCommentsMessage(cNew, ['src/a.ts', 'src/b.ts', 'src/c.ts'])
  const parsed = review.parseReviewCommentsMessage(formatted)
  assert.deepEqual(parsed, {
    commentCount: 3,
    files: [
      { path: 'src/a.ts', baseName: 'a.ts', count: 1 },
      { path: 'src/b.ts', baseName: 'b.ts', count: 1 },
      { path: 'src/c.ts', baseName: 'c.ts', count: 1 },
    ],
  })

  // Multiple comments on the same file aggregate count per file.
  const multiSameFile = review.upsertReviewComment(list.slice(0, 1), {
    path: 'src/a.ts',
    kind: 'add',
    line: 30,
    code: 'return a',
    text: 'Also handle null.\nSecond line.',
    now: 1005,
  })
  const parsedMulti = review.parseReviewCommentsMessage(review.formatReviewCommentsMessage(multiSameFile))
  assert.deepEqual(parsedMulti, {
    commentCount: 2,
    files: [{ path: 'src/a.ts', baseName: 'a.ts', count: 2 }],
  })

  // Must NEVER fold ordinary user prose or loosely formatted numbered lists!
  assert.equal(review.parseReviewCommentsMessage('请帮我看看 src/a.ts:10 这里的逻辑'), null)
  assert.equal(
    review.parseReviewCommentsMessage('Review comments on the current changes:\n\n这里是我随手写的意见，不是格式化的批注。'),
    null,
    'header followed by ordinary prose must NOT be folded',
  )
  assert.equal(
    review.parseReviewCommentsMessage('1. src/a.ts:10\n   > const a = 1\n   Missing header'),
    null,
    'numbered list without canonical header must NOT be folded',
  )
  assert.equal(
    review.parseReviewCommentsMessage('Review comments on the current changes:\n\n1. src/a.ts:10\n   Missing quote prefix'),
    null,
    'block missing 3-space > code quote must NOT be folded',
  )
  assert.equal(
    review.parseReviewCommentsMessage('Review comments on the current changes:\n\n2. src/a.ts:10\n   > x\n   Wrong index'),
    null,
    'non-sequential numbering must NOT be folded',
  )

  // Static wiring checks for Batch 2 Change 04 routing & P1 #1/#2/#3 fixes
  const changesViewSrc = readSrc('../src/terminal/changesView.tsx')
  assert.ok(changesViewSrc.includes('reviewCommentStore.removeMatching('), 'changesView.tsx must use content-matched removeMatching')
  assert.ok(changesViewSrc.includes('reviewCommentScopeKey(scopeRef.current) !== reviewCommentScopeKey(sentScope)'), 'changesView.tsx must isolate React state across scope switches')
  assert.ok(changesViewSrc.includes('onInsertDraft'), 'changesView.tsx must support insert-to-draft routing')
  assert.ok(changesViewSrc.includes('sameDirPeers'), 'changesView.tsx must support same-directory peer routing')
  assert.ok(changesViewSrc.includes('onNewReviewAgent'), 'changesView.tsx must support new review agent routing')

  const agentsChatSrc = readSrc('../src/pages/AgentsChat.tsx')
  assert.ok(
    agentsChatSrc.includes('const pinned = await pinBroadcastTarget(peerKey, initialIdentity)'),
    'AgentsChat.tsx must pin peer target identity via pinBroadcastTarget before sending',
  )
  assert.ok(
    agentsChatSrc.includes('if (!pinned || (!broadcastIdentityHasProcess(pinned) && !pinned.session))'),
    'AgentsChat.tsx must skip peer delivery when pinned identity lacks both process PID/start and session',
  )
}

console.log('review-broadcast: all tests passed')
