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

  // 1b. Controlled single auto-continue gate.
  assert.equal(
    uxStep2.canAutoContinueInitialSession({
      code: 'agent_changed',
      extraReason: 'initial_session_created',
      isBroadcast: false,
      isSlashCommand: false,
      isImmediate: false,
      alreadyAutoContinued: false,
      origBind: baseBindNoSess,
    }),
    true,
  )
  // Never auto-continue on plain agent_changed (/new, /resume non-0-turn, process restart).
  assert.equal(
    uxStep2.canAutoContinueInitialSession({
      code: 'agent_changed',
      extraReason: undefined,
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

  // 1c. Strict rebind validation before resending (cross-account, cross-process, cross-session, still NO_SESSION).
  const validRebindBase = {
    alive: true,
    accountMatched: true,
    origSessionId: 's-1',
    curSessionId: 's-1',
    origHostId: 7,
    curHostId: 7,
    origTerminalId: 'term-1',
    curTerminalId: 'term-1',
    origBind: baseBindNoSess,
    nextBind: baseBindReal,
  }
  assert.equal(uxStep2.validateInitialSessionRebind(validRebindBase), true)
  for (const overrides of [
    { alive: false },
    { accountMatched: false },
    { curSessionId: 's-2' },
    { curHostId: 8 },
    { curTerminalId: 'term-2' },
    { nextBind: null },
    { nextBind: { ...baseBindReal, pane: 'p2' } },
    { nextBind: { ...baseBindReal, pid: 101 } },
    { nextBind: { ...baseBindReal, start: 201 } },
    { nextBind: { ...baseBindReal, session: CONVO_NO_SESSION } },
    { nextBind: { ...baseBindReal, session: 'NO_SESSION' } },
    { nextBind: { ...baseBindReal, session: '' } },
  ]) {
    assert.equal(
      uxStep2.validateInitialSessionRebind({ ...validRebindBase, ...overrides }),
      false,
      `must reject unsafe rebind for ${JSON.stringify(overrides)}`,
    )
  }

  // 1d. Simulated single-retry flow: keeps same bubble id, updates bind/gen/after, never retries twice.
  const runAutoContinueSim = async ({ nextBind, accountMatched = true, secondAttemptErr = null }) => {
    let calls = 0
    let dropped = false
    let putBackCalled = false
    let bubble = { id: 42, bind: `p1 100 200 ${CONVO_NO_SESSION}`, gen: 1, after: 0, state: 'sending' }
    const attempt = async (b, autoContinued) => {
      calls++
      if (calls === 1) {
        if (
          uxStep2.canAutoContinueInitialSession({
            code: 'agent_changed',
            extraReason: 'initial_session_created',
            isBroadcast: false,
            isSlashCommand: false,
            isImmediate: false,
            alreadyAutoContinued: autoContinued,
            origBind: b,
          })
        ) {
          if (
            uxStep2.validateInitialSessionRebind({
              ...validRebindBase,
              accountMatched,
              origBind: b,
              nextBind,
            })
          ) {
            bubble = { ...bubble, bind: `${nextBind.pane} ${nextBind.pid} ${nextBind.start} ${nextBind.session}`, gen: 2, after: 0 }
            return attempt(nextBind, true)
          }
          dropped = true
          putBackCalled = true
          return { ok: false, key: 'agents.initialSessionRetry' }
        }
      }
      if (secondAttemptErr) {
        // Must NEVER retry a second time even if backend returned initial_session_created again.
        assert.equal(
          uxStep2.canAutoContinueInitialSession({
            code: secondAttemptErr.code,
            extraReason: secondAttemptErr.reason,
            isBroadcast: false,
            isSlashCommand: false,
            isImmediate: false,
            alreadyAutoContinued: autoContinued,
            origBind: b,
          }),
          false,
        )
        dropped = true
        putBackCalled = true
        return { ok: false, key: 'agents.changedRefresh' }
      }
      bubble = { ...bubble, state: 'waiting' }
      return { ok: true }
    }
    const res = await attempt(baseBindNoSess, false)
    return { res, calls, dropped, putBackCalled, bubble }
  }

  const okSim = await runAutoContinueSim({ nextBind: baseBindReal })
  assert.equal(okSim.res.ok, true)
  assert.equal(okSim.calls, 2)
  assert.equal(okSim.dropped, false)
  assert.equal(okSim.putBackCalled, false)
  assert.equal(okSim.bubble.id, 42)
  assert.equal(okSim.bubble.bind, `p1 100 200 ${REAL_SID_1}`)
  assert.equal(okSim.bubble.gen, 2)

  // Cross-account switch during wait -> aborts resend, drops bubble, restores draft, shows friendly copy.
  const acctSim = await runAutoContinueSim({ nextBind: baseBindReal, accountMatched: false })
  assert.equal(acctSim.res.ok, false)
  assert.equal(acctSim.res.key, 'agents.initialSessionRetry')
  assert.equal(acctSim.calls, 1)
  assert.equal(acctSim.dropped, true)
  assert.equal(acctSim.putBackCalled, true)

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

  // Verify wiring in AgentsChat.tsx & Conversation.tsx.
  assert.match(agentsChatSrc, /expected_text:\s*p\.text/, 'AgentsChat withdraw must pass expected_text: p.text')
  assert.match(agentsChatSrc, /state:\s*isStuckSendErrorCode\(e\.code\)\s*\?\s*'stuck'\s*:\s*'waiting'/, 'AgentsChat must mark typed_not_sent/enter_not_taken as stuck')
  assert.match(agentsChatSrc, /onWithdrawDraft=\{convo\.bind && canWithdrawStuckDraft\(convo\.bind\.agent\)/, 'AgentsChat must pass onWithdrawDraft only for supported agents')
  assert.match(convoSrc, /convo-missing-withdraw/, 'SentNote must render withdraw button')
  assert.match(convoSrc, /disabled=\{busy !== ''\}/, 'SentNote must mutually lock Submit and Withdraw buttons while busy')
  assert.match(convoSrc, /withdraw_modified/, 'SentNote must render alert on draft_modified')
  assert.ok(i18nSrc.includes("'convo.missing.withdrawModified'"), 'i18n must define convo.missing.withdrawModified')
}

console.log('test-ux-step2-actions.mjs: all assertions passed')
