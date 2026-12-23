import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function loadTsModule(relPath, mockModules = {}) {
  const src = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  const js = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText
  const mod = { exports: {} }
  const req = (spec) => {
    if (spec in mockModules) return mockModules[spec]
    throw new Error(`Unexpected import ${spec} from ${relPath}`)
  }
  new Function('exports', 'require', 'module', js)(mod.exports, req, mod)
  return mod.exports
}

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const agentsChatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')

const CONVO_NO_SESSION = '00000000-0000-0000-0000-000000000000'
const REAL_SID_1 = '11111111-2222-4333-8444-555555555555'
const DIGEST_64 = 'a'.repeat(64)

const uxStep2 = loadTsModule('../src/terminal/uxStep2Actions.ts', {
  './conversationSend': { CONVO_NO_SESSION },
})
const livePolicy = loadTsModule('../src/terminal/liveTerminalPolicy.ts', {})
const rewindFiles = loadTsModule('../src/terminal/rewindFiles.ts', {})

// Stub minimal browser globals so i18n.ts loads cleanly in Node.
if (!globalThis.navigator) Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true })
if (!globalThis.document) Object.defineProperty(globalThis, 'document', { value: { documentElement: { lang: 'zh-CN' } }, configurable: true })
if (!globalThis.localStorage) {
  const store = new Map()
  Object.defineProperty(globalThis, 'localStorage', {
    value: {
      getItem: (k) => store.get(k) ?? null,
      setItem: (k, v) => store.set(k, String(v)),
    },
    configurable: true,
  })
}

const i18nMod = loadTsModule('../src/i18n.ts', {
  './storage': { local: { get: () => null, set: () => {} } },
})

// ===========================================================================
// 1. UX-2: Preemptive silent hydration + controlled single auto-continue
// ===========================================================================
{
  const baseBindNoSess = { pane: 'p1', pid: 100, start: 200, session: CONVO_NO_SESSION, agent: 'claude' }
  const baseBindEmpty = { pane: 'p1', pid: 100, start: 200, session: '', agent: 'claude' }
  const baseBindLiteral = { pane: 'p1', pid: 100, start: 200, session: 'NO_SESSION', agent: 'claude' }
  const baseBindReal = { pane: 'p1', pid: 100, start: 200, session: REAL_SID_1, agent: 'claude' }

  // 1a. Preemptive hydration triggers only when rowSession is real, bind.session is empty/NO_SESSION,
  //     same pane, matching optional pid/start, and active/not switching.
  assert.equal(
    uxStep2.shouldHydrateInitialSessionBind({ active: true, rowSession: REAL_SID_1, rowPane: 'p1', curPane: 'p1', bind: baseBindNoSess }),
    true,
  )
  assert.equal(
    uxStep2.shouldHydrateInitialSessionBind({ active: true, rowSession: REAL_SID_1, rowPane: 'p1', curPane: 'p1', bind: baseBindEmpty }),
    true,
  )
  assert.equal(
    uxStep2.shouldHydrateInitialSessionBind({ active: true, rowSession: REAL_SID_1, rowPane: 'p1', curPane: 'p1', bind: baseBindLiteral }),
    true,
  )
  assert.equal(
    uxStep2.shouldHydrateInitialSessionBind({ active: true, rowSession: REAL_SID_1, rowPane: 'p1', curPane: 'p1', bind: null }),
    true,
  )
  assert.equal(
    uxStep2.shouldHydrateInitialSessionBind({ active: true, rowSession: REAL_SID_1, rowPane: 'p1', curPane: 'p1', rowPid: 100, rowStart: 200, bind: baseBindNoSess }),
    true,
  )
  // Refused when bind already has real session, rowSession is NO_SESSION, different pane/pid/start, inactive, or switching.
  assert.equal(
    uxStep2.shouldHydrateInitialSessionBind({ active: true, rowSession: REAL_SID_1, rowPane: 'p1', curPane: 'p1', bind: baseBindReal }),
    false,
  )
  assert.equal(
    uxStep2.shouldHydrateInitialSessionBind({ active: true, rowSession: CONVO_NO_SESSION, rowPane: 'p1', curPane: 'p1', bind: baseBindNoSess }),
    false,
  )
  assert.equal(
    uxStep2.shouldHydrateInitialSessionBind({ active: true, rowSession: 'NO_SESSION', rowPane: 'p1', curPane: 'p1', bind: baseBindNoSess }),
    false,
  )
  assert.equal(
    uxStep2.shouldHydrateInitialSessionBind({ active: true, rowSession: REAL_SID_1, rowPane: 'p2', curPane: 'p1', bind: baseBindNoSess }),
    false,
  )
  assert.equal(
    uxStep2.shouldHydrateInitialSessionBind({ active: true, rowSession: REAL_SID_1, rowPane: 'p1', curPane: 'p1', rowPid: 999, bind: baseBindNoSess }),
    false,
  )
  assert.equal(
    uxStep2.shouldHydrateInitialSessionBind({ active: true, rowSession: REAL_SID_1, rowPane: 'p1', curPane: 'p1', rowStart: 999, bind: baseBindNoSess }),
    false,
  )
  assert.equal(
    uxStep2.shouldHydrateInitialSessionBind({ active: false, rowSession: REAL_SID_1, rowPane: 'p1', curPane: 'p1', bind: baseBindNoSess }),
    false,
  )
  assert.equal(
    uxStep2.shouldHydrateInitialSessionBind({ active: true, switching: true, rowSession: REAL_SID_1, rowPane: 'p1', curPane: 'p1', bind: baseBindNoSess }),
    false,
  )

  // 1b. Controlled single auto-continue gate (requires verified_session).
  assert.equal(
    uxStep2.canAutoContinueInitialSession({
      code: 'agent_changed',
      extraReason: 'initial_session_created',
      extraVerifiedSession: REAL_SID_1,
      isBroadcast: false,
      isSlashCommand: false,
      isImmediate: false,
      alreadyAutoContinued: false,
      origBind: baseBindNoSess,
    }),
    true,
  )
  // P0-1: Missing or NO_SESSION verified_session MUST NOT allow auto-continue.
  for (const badVS of [undefined, '', CONVO_NO_SESSION, 'NO_SESSION']) {
    assert.equal(
      uxStep2.canAutoContinueInitialSession({
        code: 'agent_changed',
        extraReason: 'initial_session_created',
        extraVerifiedSession: badVS,
        isBroadcast: false,
        isSlashCommand: false,
        isImmediate: false,
        alreadyAutoContinued: false,
        origBind: baseBindNoSess,
      }),
      false,
      `must require real verified_session, rejected ${String(badVS)}`,
    )
  }
  // Never auto-continue on plain agent_changed (/new, /resume non-0-turn, process restart).
  assert.equal(
    uxStep2.canAutoContinueInitialSession({
      code: 'agent_changed',
      extraReason: undefined,
      extraVerifiedSession: REAL_SID_1,
      isBroadcast: false,
      isSlashCommand: false,
      isImmediate: false,
      alreadyAutoContinued: false,
      origBind: baseBindNoSess,
    }),
    false,
  )
  // Never auto-continue on broadcast, slash command, immediate, or 2nd retry, or real old session.
  for (const overrides of [
    { isBroadcast: true },
    { isSlashCommand: true },
    { isImmediate: true },
    { alreadyAutoContinued: true },
    { origBind: baseBindReal },
    { origBind: { pane: 'p1', pid: 0, start: 200, session: CONVO_NO_SESSION } },
    { code: 'screen_changed' },
  ]) {
    assert.equal(
      uxStep2.canAutoContinueInitialSession({
        code: 'agent_changed',
        extraReason: 'initial_session_created',
        extraVerifiedSession: REAL_SID_1,
        isBroadcast: false,
        isSlashCommand: false,
        isImmediate: false,
        alreadyAutoContinued: false,
        origBind: baseBindNoSess,
        ...overrides,
      }),
      false,
      `must block auto-continue for ${JSON.stringify(overrides)}`,
    )
  }

  // 1c. Strict rebind validation before resending (P0-1: verifiedSession match + 0 history/queued).
  const OTHER_SID = '22222222-3333-4444-8555-666666666666'
  const validRebindBase = {
    alive: true,
    accountMatched: true,
    origSessionId: 's-1',
    curSessionId: 's-1',
    origHostId: 7,
    curHostId: 7,
    origTerminalId: 'term-1',
    curTerminalId: 'term-1',
    expectedVerifiedSession: REAL_SID_1,
    origBind: baseBindNoSess,
    nextBind: baseBindReal,
    entries: [],
    queued: [],
  }
  assert.equal(uxStep2.validateInitialSessionRebind(validRebindBase), true)
  for (const overrides of [
    { alive: false },
    { accountMatched: false },
    { curSessionId: 's-2' },
    { curHostId: 8 },
    { curTerminalId: 'term-2' },
    { expectedVerifiedSession: '' },
    { expectedVerifiedSession: CONVO_NO_SESSION },
    { nextBind: null },
    { nextBind: { ...baseBindReal, pane: 'p2' } },
    { nextBind: { ...baseBindReal, pid: 101 } },
    { nextBind: { ...baseBindReal, start: 201 } },
    { nextBind: { ...baseBindReal, session: OTHER_SID } },
    { nextBind: { ...baseBindReal, session: CONVO_NO_SESSION } },
    { nextBind: { ...baseBindReal, session: 'NO_SESSION' } },
    { nextBind: { ...baseBindReal, session: '' } },
    { entries: [{ role: 'user' }] },
    { entries: [{ role: 'assistant' }] },
    { entries: [{ role: 'summary' }] },
    { queued: [{ text: 'pending' }] },
  ]) {
    assert.equal(
      uxStep2.validateInitialSessionRebind({ ...validRebindBase, ...overrides }),
      false,
      `must reject unsafe rebind for ${JSON.stringify(overrides)}`,
    )
  }

  // 1d. Simulated single-retry flow: P0-1 verified_session, P1-2 cross-account isolation, P1-5 concurrent typing merge.
  const runAutoContinueSim = async ({
    nextBind,
    accountMatched = true,
    secondAttemptErr = null,
    concurrentTypedDraft = '',
    entries = [],
  }) => {
    let calls = 0
    let dropped = false
    let putBackCalled = false
    let storedDraft = concurrentTypedDraft
    let bubble = { id: 42, bind: `p1 100 200 ${CONVO_NO_SESSION}`, gen: 1, after: 0, state: 'sending' }
    const origText = 'original message A'
    const putBack = () => {
      if (!accountMatched) return
      putBackCalled = true
      storedDraft = storedDraft.trim() ? rewindFiles.mergeResendDraft(storedDraft, origText) : origText
    }
    const attempt = async (b, autoContinued) => {
      calls++
      if (calls === 1) {
        if (
          uxStep2.canAutoContinueInitialSession({
            code: 'agent_changed',
            extraReason: 'initial_session_created',
            extraVerifiedSession: REAL_SID_1,
            isBroadcast: false,
            isSlashCommand: false,
            isImmediate: false,
            alreadyAutoContinued: autoContinued,
            origBind: b,
          })
        ) {
          if (!accountMatched) {
            dropped = true
            return { ok: false, key: 'broadcast.sendFailed' }
          }
          if (
            uxStep2.validateInitialSessionRebind({
              ...validRebindBase,
              accountMatched,
              origBind: b,
              nextBind,
              entries,
            })
          ) {
            bubble = { ...bubble, bind: `${nextBind.pane} ${nextBind.pid} ${nextBind.start} ${nextBind.session}`, gen: 2, after: 0 }
            return attempt(nextBind, true)
          }
          dropped = true
          putBack()
          return { ok: false, key: 'agents.initialSessionRetry' }
        }
      }
      if (secondAttemptErr) {
        assert.equal(
          uxStep2.canAutoContinueInitialSession({
            code: secondAttemptErr.code,
            extraReason: secondAttemptErr.reason,
            extraVerifiedSession: REAL_SID_1,
            isBroadcast: false,
            isSlashCommand: false,
            isImmediate: false,
            alreadyAutoContinued: autoContinued,
            origBind: b,
          }),
          false,
        )
        dropped = true
        putBack()
        return { ok: false, key: 'agents.changedRefresh' }
      }
      bubble = { ...bubble, state: 'waiting' }
      return { ok: true }
    }
    const res = await attempt(baseBindNoSess, false)
    return { res, calls, dropped, putBackCalled, storedDraft, bubble }
  }

  const okSim = await runAutoContinueSim({ nextBind: baseBindReal })
  assert.equal(okSim.res.ok, true)
  assert.equal(okSim.calls, 2)
  assert.equal(okSim.dropped, false)
  assert.equal(okSim.putBackCalled, false)
  assert.equal(okSim.bubble.id, 42)
  assert.equal(okSim.bubble.bind, `p1 100 200 ${REAL_SID_1}`)
  assert.equal(okSim.bubble.gen, 2)

  // P1-2: Cross-account switch during wait -> aborts resend, drops bubble, NEVER writes old draft into new account!
  const acctSim = await runAutoContinueSim({ nextBind: baseBindReal, accountMatched: false })
  assert.equal(acctSim.res.ok, false)
  assert.equal(acctSim.res.key, 'broadcast.sendFailed')
  assert.equal(acctSim.calls, 1)
  assert.equal(acctSim.dropped, true)
  assert.equal(acctSim.putBackCalled, false, 'P1-2: cross-account must NOT call putBack')
  assert.equal(acctSim.storedDraft, '', 'P1-2: new account draft must remain untouched')

  // P0-1: Refreshed to different session B (e.g. /resume) -> refuses resend, restores draft safely!
  const resumeSim = await runAutoContinueSim({
    nextBind: { ...baseBindReal, session: OTHER_SID },
    entries: [{ role: 'user' }],
  })
  assert.equal(resumeSim.res.ok, false)
  assert.equal(resumeSim.res.key, 'agents.initialSessionRetry')
  assert.equal(resumeSim.calls, 1)
  assert.equal(resumeSim.storedDraft, 'original message A')

  // P1-5: Concurrent typing B while auto-continue fails -> merges both B and A without losing A!
  const mergeSim = await runAutoContinueSim({
    nextBind: null,
    concurrentTypedDraft: 'new message B',
  })
  assert.equal(mergeSim.res.ok, false)
  assert.equal(mergeSim.dropped, true)
  assert.equal(mergeSim.putBackCalled, true)
  assert.equal(mergeSim.storedDraft, 'new message B\noriginal message A', 'P1-5: must preserve both B and A')

  // Max 1 auto-continue cap even if 2nd send also returns initial_session_created.
  const capSim = await runAutoContinueSim({
    nextBind: baseBindReal,
    secondAttemptErr: { code: 'agent_changed', reason: 'initial_session_created' },
  })
  assert.equal(capSim.res.ok, false)
  assert.equal(capSim.calls, 2)
  assert.equal(capSim.dropped, true)
  assert.equal(capSim.putBackCalled, true)
}

// ===========================================================================
// 2. UX-3: Clear human copy for screen_changed in both zh and en
// ===========================================================================
{
  i18nMod.setLang('zh-CN')
  assert.equal(
    i18nMod.t('convo.err.screenChanged'),
    '智能体状态刚更新，本次未发送（草稿已保留），请再点一次发送。',
  )
  assert.equal(
    i18nMod.t('agents.initialSessionRetry'),
    '会话刚完成初始化，草稿已为你保留，请点击发送。',
  )
  i18nMod.setLang('en')
  assert.equal(
    i18nMod.t('convo.err.screenChanged'),
    'Agent state just updated so nothing was sent (your draft is preserved). Click Send again.',
  )
  assert.equal(
    i18nMod.t('agents.initialSessionRetry'),
    'Session just finished initializing. Your draft is preserved — click Send again.',
  )
}

// ===========================================================================
// 3. UX-4: Structured blocker banner actions (no translated string equality)
// ===========================================================================
{
  assert.doesNotMatch(agentsChatSrc, /blocked\s*===\s*t\('agents\.dialogOpen'\)/, 'UX-4: must eliminate translated string equality for dialogOpen')
  assert.doesNotMatch(agentsChatSrc, /blocked\s*===\s*blockerMsg/, 'UX-4: must eliminate translated string equality for blockerMsg')

  // Close menu (Esc) only for agents supporting close_dialog (claude), in both dialog_open and picker.
  assert.equal(livePolicy.supportsCloseDialog('claude'), true)
  assert.equal(livePolicy.supportsCloseDialog(undefined), true)
  for (const ag of ['codex', 'agy', 'opencode', 'devin', 'pi']) {
    assert.equal(livePolicy.supportsCloseDialog(ag), false, `${ag} does not support close_dialog`)
  }

  assert.deepEqual(
    livePolicy.resolveBlockedBannerActions({ reasonCode: 'dialog_open', agent: 'claude' }),
    { showCloseMenu: true, dismissedAction: null, reloginInlineAction: false },
  )
  assert.deepEqual(
    livePolicy.resolveBlockedBannerActions({ reasonCode: 'dialog_open', agent: 'codex' }),
    { showCloseMenu: false, dismissedAction: null, reloginInlineAction: false },
  )
  assert.deepEqual(
    livePolicy.resolveBlockedBannerActions({
      reasonCode: 'blocker',
      agent: 'claude',
      activeBlocker: { bind: 'b', reason: 'picker', mode: 'dismissed', openedEndSeq: 0 },
    }),
    {
      showCloseMenu: true,
      dismissedAction: { labelKey: 'convo.pending.viewLive', targetMode: 'terminal' },
      reloginInlineAction: false,
    },
  )
  assert.deepEqual(
    livePolicy.resolveBlockedBannerActions({
      reasonCode: 'blocker',
      agent: 'codex',
      activeBlocker: { bind: 'b', reason: 'picker', mode: 'dismissed', openedEndSeq: 0 },
    }),
    {
      showCloseMenu: false,
      dismissedAction: { labelKey: 'convo.pending.viewLive', targetMode: 'terminal' },
      reloginInlineAction: false,
    },
  )

  // Every dismissed blocker reason maps to its exact semantic label + targetMode.
  const cases = [
    [{ reason: 'workspace_trust' }, 'agents.blockedAction.trust', 'terminal', '打开面板确认信任', 'Open panel to trust folder'],
    [{ reason: 'auth_required' }, 'agents.blockedAction.auth', 'terminal', '打开面板完成登录', 'Open panel to sign in'],
    [{ reason: 'subagent_view' }, 'agents.blockedAction.mainView', 'terminal', '打开面板切回主对话', 'Open panel to return to main chat'],
    [{ reason: 'other_view' }, 'agents.blockedAction.mainView', 'terminal', '打开面板切回主对话', 'Open panel to return to main chat'],
    [{ reason: 'box_draft', draft: 'hello', digest: DIGEST_64 }, 'agents.blockedAction.draft', 'draft_card', '处理未发草稿', 'Review unsent draft'],
    [{ reason: 'draft', draft: 'hello', digest: DIGEST_64 }, 'agents.blockedAction.draft', 'draft_card', '处理未发草稿', 'Review unsent draft'],
    [{ reason: 'draft', draft: 'hello', digest: DIGEST_64, draftComplete: false }, 'convo.pending.viewLive', 'terminal', '查看实时画面', 'View live screen'],
    [{ reason: 'box_draft', draft: '', digest: DIGEST_64 }, 'convo.pending.viewLive', 'terminal', '查看实时画面', 'View live screen'],
    [{ reason: 'draft', draft: 'hello' }, 'convo.pending.viewLive', 'terminal', '查看实时画面', 'View live screen'],
    [{ reason: 'agent_waiting' }, 'convo.pending.viewLive', 'terminal', '查看实时画面', 'View live screen'],
    [{ reason: 'typed_not_sent' }, 'convo.pending.viewLive', 'terminal', '查看实时画面', 'View live screen'],
    [{ reason: 'enter_not_taken' }, 'convo.pending.viewLive', 'terminal', '查看实时画面', 'View live screen'],
  ]
  for (const [b, wantKey, wantMode, zhLabel, enLabel] of cases) {
    const out = livePolicy.resolveBlockedBannerActions({
      reasonCode: 'blocker',
      agent: 'agy',
      activeBlocker: { bind: 'b', mode: 'dismissed', openedEndSeq: 0, ...b },
    })
    assert.deepEqual(out.dismissedAction, { labelKey: wantKey, targetMode: wantMode }, `case ${JSON.stringify(b)}`)
    i18nMod.setLang('zh-CN')
    assert.equal(i18nMod.t(wantKey), zhLabel)
    i18nMod.setLang('en')
    assert.equal(i18nMod.t(wantKey), enLabel)
  }

  // Close menu labels.
  i18nMod.setLang('zh-CN')
  assert.equal(i18nMod.t('agents.closeMenu'), '关闭选单（Esc）')
  i18nMod.setLang('en')
  assert.equal(i18nMod.t('agents.closeMenu'), 'Close menu (Esc)')

  // P2-3: incomplete/truncated agy draft must NOT route to DraftCard, and
  // reduceBlockerOnScreen must update draftComplete while in dismissed mode so
  // re-opening routes to 'terminal' instead of 'draft_card'.
  assert.equal(
    livePolicy.canUseDraftCard({ code: 'draft', agent: 'agy', draft: 'folded preview', digest: DIGEST_64, complete: false, truncated: true }),
    false,
  )
  assert.equal(
    livePolicy.decideLiveTerminal({ code: 'draft', agent: 'agy', draft: 'folded preview', digest: DIGEST_64, complete: false, truncated: true }),
    'open',
  )
  {
    const curDismissed = {
      bind: 'b',
      reason: 'draft',
      mode: 'dismissed',
      draft: 'short draft',
      digest: DIGEST_64,
      draftComplete: true,
      openedEndSeq: 0,
    }
    const reduced = livePolicy.reduceBlockerOnScreen(curDismissed, 'agy', {
      screenChecked: true,
      screenBlocker: { code: 'draft', draft: 'folded preview', digest: 'b'.repeat(64), complete: false, truncated: true },
    })
    assert.equal(reduced.resolved, false)
    assert.equal(reduced.next?.mode, 'dismissed')
    assert.equal(reduced.next?.draftComplete, false)
    assert.equal(reduced.next?.digest, 'b'.repeat(64))
    const banner = livePolicy.resolveBlockedBannerActions({
      reasonCode: 'blocker',
      agent: 'agy',
      activeBlocker: reduced.next,
    })
    assert.deepEqual(banner.dismissedAction, { labelKey: 'convo.pending.viewLive', targetMode: 'terminal' })
  }

  // Relogin blocked_terminal offers inline panel action when live panel is supported.
  assert.equal(
    livePolicy.resolveBlockedBannerActions({
      reasonCode: 'blocked_terminal',
      waitKind: 'relogin',
      canInlineLive: true,
      agent: 'claude',
    }).reloginInlineAction,
    true,
  )
}

// ===========================================================================
// 4. UX-5: typed_not_sent / enter_not_taken -> stuck + Submit now / Withdraw
// ===========================================================================
{
  assert.equal(uxStep2.isStuckSendErrorCode('typed_not_sent'), true)
  assert.equal(uxStep2.isStuckSendErrorCode('enter_not_taken'), true)
  assert.equal(uxStep2.isStuckSendErrorCode('typed_other_view'), false)
  assert.equal(uxStep2.isStuckSendErrorCode('typed_check_failed'), false)

  // P2-2: Submit-now (sent_enter) capability matrix.
  assert.equal(uxStep2.canSubmitStuckDraft('claude', 'hello world'), true)
  assert.equal(uxStep2.canSubmitStuckDraft('claude', '继续'), false, 'Claude < 6 non-ws runes cannot pass sent_enter')
  assert.equal(uxStep2.canSubmitStuckDraft('codex', '123456'), true)
  assert.equal(uxStep2.canSubmitStuckDraft('codex', '1 2 3 4 5'), false, 'Codex < 6 non-ws runes cannot pass sent_enter')
  assert.equal(uxStep2.canSubmitStuckDraft('devin', 'hello world'), true, 'Devin >= 6 non-ws runes supports sent_enter')
  assert.equal(uxStep2.canSubmitStuckDraft('devin', 'hi'), false, 'Devin < 6 non-ws runes cannot pass sent_enter')
  assert.equal(uxStep2.canSubmitStuckDraft('agy', 'hi'), true)
  assert.equal(uxStep2.canSubmitStuckDraft('agy', 'line1\nline2'), false, 'agy multiline cannot pass exact sent_enter')
  assert.equal(uxStep2.canSubmitStuckDraft('agy', 'hi '), false, 'agy trailing space cannot pass exact sent_enter')
  assert.equal(uxStep2.canSubmitStuckDraft('opencode', 'hello world'), false, 'opencode has no sent_enter')
  assert.equal(uxStep2.canSubmitStuckDraft('pi', 'hello world'), false)

  // Agent & batch support matrix for Withdraw to input box.
  for (const ag of ['claude', 'codex', 'agy', undefined]) {
    assert.equal(uxStep2.canWithdrawStuckDraft(ag, { unqueued: false }, 0), true)
    assert.equal(uxStep2.canWithdrawStuckDraft(ag, { unqueued: true }, 1), true)
    assert.equal(uxStep2.canWithdrawStuckDraft(ag, { unqueued: true }, 2), false)
  }
  for (const ag of ['opencode', 'devin', 'pi']) {
    assert.equal(uxStep2.canWithdrawStuckDraft(ag, { unqueued: false }, 0), false)
  }

  assert.equal(uxStep2.classifyWithdrawDraftErrorCode('draft_modified'), 'modified')
  assert.equal(uxStep2.classifyWithdrawDraftErrorCode('screen_changed'), 'modified')
  assert.equal(uxStep2.classifyWithdrawDraftErrorCode('draft_gone'), 'gone')
  assert.equal(uxStep2.classifyWithdrawDraftErrorCode('busy'), 'failed')
  assert.equal(uxStep2.classifyWithdrawDraftErrorCode(undefined), 'failed')

  // Simulated withdraw success (merges into composer without overwriting user's newly typed text)
  // vs 409 draft_modified (preserves pending bubble, returns 'modified').
  const simWithdraw = async ({ existingComposerDraft, serverErrorCode }) => {
    let pending = [{ id: 9, text: 'hello terminal', shown: 'hello terminal', was: 'hello terminal', state: 'stuck' }]
    let composerDraft = existingComposerDraft
    const p = pending[0]
    if (serverErrorCode) {
      return {
        result: uxStep2.classifyWithdrawDraftErrorCode(serverErrorCode),
        pending,
        composerDraft,
      }
    }
    pending = pending.filter((q) => q.id !== p.id)
    composerDraft = rewindFiles.mergeResendDraft(composerDraft, p.shown ?? p.text, p.was)
    return { result: 'ok', pending, composerDraft }
  }

  const wOkEmpty = await simWithdraw({ existingComposerDraft: '' })
  assert.equal(wOkEmpty.result, 'ok')
  assert.equal(wOkEmpty.pending.length, 0)
  assert.equal(wOkEmpty.composerDraft, 'hello terminal')

  const wOkMerge = await simWithdraw({ existingComposerDraft: 'new note user typed' })
  assert.equal(wOkMerge.result, 'ok')
  assert.equal(wOkMerge.pending.length, 0)
  assert.equal(wOkMerge.composerDraft, 'new note user typed\nhello terminal')

  const wMod = await simWithdraw({ existingComposerDraft: 'new note', serverErrorCode: 'draft_modified' })
  assert.equal(wMod.result, 'modified')
  assert.equal(wMod.pending.length, 1, '409 draft_modified must NEVER delete the pending bubble')
  assert.equal(wMod.composerDraft, 'new note', '409 draft_modified must NOT overwrite composer draft')

  // Verify exact UX-5 i18n labels in zh & en.
  i18nMod.setLang('zh-CN')
  assert.equal(i18nMod.t('convo.missing.enter'), '立即提交')
  assert.equal(i18nMod.t('convo.missing.withdrawDraft'), '撤回至输入框')
  assert.equal(
    i18nMod.t('convo.missing.withdrawModified'),
    '输入框内容已被修改，未执行清空；请点击「查看实时画面」确认。',
  )
  i18nMod.setLang('en')
  assert.equal(i18nMod.t('convo.missing.enter'), 'Submit now')
  assert.equal(i18nMod.t('convo.missing.withdrawDraft'), 'Withdraw to input box')
  assert.match(i18nMod.t('convo.missing.withdrawModified'), /modified/i)

  // Verify wiring in AgentsChat.tsx & Conversation.tsx (P0-1, P1-2, P1-5, R2-P1, P2-1, P2-2).
  assert.match(agentsChatSrc, /expected_text:\s*p\.text/, 'AgentsChat withdraw must pass expected_text: p.text')
  assert.match(agentsChatSrc, /requireInitialSession:\s*autoContinued/, 'P0-1: auto-continue must send require_initial_session: true')
  assert.match(agentsChatSrc, /if \(authGen\(\) !== account\) return/, 'P1-2: putBack must guard authGen() !== account')
  assert.match(agentsChatSrc, /if \(authGen\(\) !== accountAtOp\) \{/, 'R2-P1: agy Tier B failure must guard authGen() !== accountAtOp before keepDraft')
  assert.match(agentsChatSrc, /const putBack = \(uncertain = false\) =>/, 'R2-P1: putBack must distinguish uncertain vs explicit failure')
  assert.match(agentsChatSrc, /putBack\(true\)/, 'R2-P1: unknown/network outcome must call putBack(true) to avoid merging A into concurrent draft B')
  assert.match(agentsChatSrc, /curDraft\.trim\(\)\s*\?\s*mergeResendDraft\(curDraft, was\)\s*:\s*was/, 'P1-5: explicit refusal putBack must merge with concurrent draft')
  assert.match(agentsChatSrc, /showSent\(null\)/, 'P2-1: withdraw must exit history browsing overlay via showSent(null)')
  assert.match(agentsChatSrc, /const candidateText = group\.length > 1 \? group\.map\(\(q\) => q\.text\)\.join\('\\n'\) : p\.text/, 'P2-2: canEnter must evaluate merged unqueued batch length')
  assert.match(agentsChatSrc, /return canSubmitStuckDraft\(convo\.bind\?\.agent, candidateText\)/, 'P2-2: AgentsChat must pass per-item/batch canEnter guard')
  assert.match(agentsChatSrc, /state:\s*isStuckSendErrorCode\(e\.code\)\s*\?\s*'stuck'\s*:\s*'waiting'/, 'AgentsChat must mark typed_not_sent/enter_not_taken as stuck')
  assert.match(agentsChatSrc, /onWithdrawDraft=\{convo\.bind && canWithdrawStuckDraft\(convo\.bind\.agent\)/, 'AgentsChat must pass onWithdrawDraft only for supported agents')
  assert.match(convoSrc, /convo-missing-withdraw/, 'SentNote must render withdraw button')
  assert.match(convoSrc, /disabled=\{busy !== ''\}/, 'SentNote must mutually lock Submit and Withdraw buttons while busy')
  assert.match(convoSrc, /withdraw_modified/, 'SentNote must render alert on draft_modified')
  assert.ok(i18nSrc.includes("'convo.missing.withdrawModified'"), 'i18n must define convo.missing.withdrawModified')
}

console.log('test-ux-step2-actions.mjs: all assertions passed')
