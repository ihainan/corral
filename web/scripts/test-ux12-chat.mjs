import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function transpile(relPath, replacements = {}) {
  const full = fileURLToPath(new URL(relPath, import.meta.url))
  let src = readFileSync(full, 'utf8')
  for (const [spec, url] of Object.entries(replacements)) {
    src = src.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return outputText
}

function toDataUrl(js) {
  return `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`
}

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const terminalSrc = readFileSync(fileURLToPath(new URL('../src/pages/Terminal.tsx', import.meta.url)), 'utf8')
const agentsChatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
const convoHookSrc = readFileSync(fileURLToPath(new URL('../src/terminal/conversation.ts', import.meta.url)), 'utf8')
const keybarSrc = readFileSync(fileURLToPath(new URL('../src/terminal/KeyBar.tsx', import.meta.url)), 'utf8')
const structPermCardSrc = readFileSync(fileURLToPath(new URL('../src/terminal/structuredPermCard.tsx', import.meta.url)), 'utf8')
const codexPermCardSrc = readFileSync(fileURLToPath(new URL('../src/terminal/codexPermCard.tsx', import.meta.url)), 'utf8')
const settingsSrc = readFileSync(fileURLToPath(new URL('../src/pages/Settings.tsx', import.meta.url)), 'utf8')
const swSrc = readFileSync(fileURLToPath(new URL('../public/sw.js', import.meta.url)), 'utf8')
const dictationBarSrc = readFileSync(fileURLToPath(new URL('../src/speech/DictationBar.tsx', import.meta.url)), 'utf8')
const micBtnSrc = readFileSync(fileURLToPath(new URL('../src/speech/MicButton.tsx', import.meta.url)), 'utf8')

// ---------------------------------------------------------------------------
// C18 & C19: tmux pane jump carries ?pane= and focuses via tmux/focus-pane;
//            herdr/tmux pane focus failure shows toast rather than silent drop
// ---------------------------------------------------------------------------
{
  const viewSwitchJs = transpile('../src/terminal/viewSwitch.ts', {
    './agents': toDataUrl('export const readsLog = (a) => a === "claude" || a === "codex"'),
  })
  const { buildTerminalUrlFromChat } = await import(toDataUrl(viewSwitchJs))

  const tmuxUrl = buildTerminalUrlFromChat('s-tmux', { pane: '%4', isHerdr: false, isTmux: true, returnTo: '/agents?s=s-tmux&pane=%254' })
  assert.equal(new URLSearchParams(tmuxUrl.split('?')[1]).get('pane'), '%4')
  const tmuxByPattern = buildTerminalUrlFromChat('s-tmux', { pane: '%12', isHerdr: false })
  assert.equal(new URLSearchParams(tmuxByPattern.split('?')[1]).get('pane'), '%12')

  assert.match(terminalSrc, /\/api\/sessions\/\$\{id\}\/tmux\/focus-pane/)
  assert.match(terminalSrc, /toast\(t\('term\.paneFocusFailed'\), true\)/)
}

// ---------------------------------------------------------------------------
// C22: multi-question custom answer edits sync live to drafts
// ---------------------------------------------------------------------------
{
  const sendTextUrl = toDataUrl(transpile('../src/terminal/sendText.ts'))
  const structLogicJs = transpile('../src/terminal/structuredPermLogic.ts', {
    './sendText': sendTextUrl,
  })
  const {
    createQuestionDrafts,
    setQuestionDraft,
    updateQuestionCustomDraft,
    buildQuestionAnswersPayload,
    isQuestionAnswered,
  } = await import(toDataUrl(structLogicJs))

  const questions = [
    { question: 'Pick env?', header: 'Env', multiSelect: false, options: [{ label: 'staging' }, { label: 'prod' }] },
    { question: 'Notes?', header: 'Notes', multiSelect: true, options: [{ label: 'fast' }] },
  ]
  // Simulate confirming "old custom", then editing input to "new custom" without re-clicking "Use this answer".
  let drafts = createQuestionDrafts()
  drafts = setQuestionDraft(drafts, 0, { selected: [], text: 'old custom' })
  drafts = updateQuestionCustomDraft(drafts, 0, 'new custom', false)
  drafts = setQuestionDraft(drafts, 1, { selected: ['fast'], text: '' })
  const payload = buildQuestionAnswersPayload(questions, drafts)
  assert.equal(payload[0].text, 'new custom', 'edited custom text must replace stale draft on submit')
  assert.equal(payload[0].selected, undefined)

  // Clearing edited custom text marks single-select question unanswered immediately.
  drafts = updateQuestionCustomDraft(drafts, 0, '   ', false)
  assert.equal(isQuestionAnswered(questions[0], drafts.get(0)), false)

  // Multi-select keeps selected options while live-updating custom text.
  drafts = updateQuestionCustomDraft(drafts, 1, 'extra detail', true)
  const payload2 = buildQuestionAnswersPayload(questions, drafts)
  assert.deepEqual(payload2[1].selected, ['fast'])
  assert.equal(payload2[1].text, 'extra detail')

  assert.match(structPermCardSrc, /updateQuestionCustomDraft/)
  assert.match(codexPermCardSrc, /updateQuestionCustomDraft/)
}

// ---------------------------------------------------------------------------
// C24: Claude question card deny button says "Decline to answer" / "拒绝回答"
// ---------------------------------------------------------------------------
{
  assert.match(structPermCardSrc, /t\('permHook\.declineAnswer'\)/)
  assert.doesNotMatch(structPermCardSrc, /t\('permHook\.cancel'\)/)
  assert.ok(i18nSrc.includes("'permHook.declineAnswer': '拒绝回答'"))
  assert.ok(i18nSrc.includes("'permHook.declineAnswer': 'Decline to answer'"))
}

// ---------------------------------------------------------------------------
// C25: Codex allow_session requires two-click confirmation + lasting hint
// ---------------------------------------------------------------------------
{
  const sendTextUrl = toDataUrl(transpile('../src/terminal/sendText.ts'))
  const structLogicUrl = toDataUrl(transpile('../src/terminal/structuredPermLogic.ts', { './sendText': sendTextUrl }))
  const codexLogicJs = transpile('../src/terminal/codexPermLogic.ts', { './structuredPermLogic': structLogicUrl })
  const { codexDecisionNeedsConfirm, codexDecisionHintKey } = await import(toDataUrl(codexLogicJs))

  assert.equal(codexDecisionNeedsConfirm('allow'), false)
  assert.equal(codexDecisionNeedsConfirm('allow_session'), true)
  assert.equal(codexDecisionNeedsConfirm('deny'), false)
  assert.equal(codexDecisionNeedsConfirm('cancel'), false)
  assert.equal(codexDecisionHintKey('allow', false), undefined)
  assert.equal(codexDecisionHintKey('allow_session', false), 'permHook.allowForSessionHint')
  assert.equal(codexDecisionHintKey('allow_session', true), 'convo.askDangerConfirm')

  assert.match(codexPermCardSrc, /codexDecisionNeedsConfirm/)
  assert.match(codexPermCardSrc, /convo-ask-desc is-lasting/)
  assert.match(codexPermCardSrc, /is-confirm/)
}

// ---------------------------------------------------------------------------
// C29 & C30: Primary button shows Queue/Steer even on mobile; Claude queue
//            tooltip consistently says "after this step"
// ---------------------------------------------------------------------------
{
  const tipJs = transpile('../src/terminal/composerSendTip.ts')
  const { resolveComposerSendTips } = await import(toDataUrl(tipJs))

  const claude = resolveComposerSendTips({ agent: 'claude', working: true, hasDraft: true, canShowAlt: true, showShortcut: false, sendKey: 'Enter', sendNowKey: 'Ctrl+Enter' })
  assert.equal(claude.primaryLabelKey, 'convo.sendQueue')
  assert.equal(claude.primaryShowLabel, true)
  assert.equal(claude.primaryTipKey, 'convo.sendTip.queue')
  assert.equal(claude.alt?.showTextOnNarrow, true)

  const codex = resolveComposerSendTips({ agent: 'codex', working: true, hasDraft: true, canShowAlt: true, showShortcut: false, sendKey: 'Enter', sendNowKey: 'Ctrl+Enter' })
  assert.equal(codex.primaryLabelKey, 'convo.sendSteer')
  assert.equal(codex.primaryShowLabel, true)
  assert.equal(codex.alt?.kind, 'queueAfter')
  assert.equal(codex.alt?.showTextOnNarrow, true)

  assert.ok(i18nSrc.includes("'convo.sendTip.queue': '排队：等这一步结束后送达'"))
  assert.ok(i18nSrc.includes("'convo.sendTip.queue': 'Queue: deliver once this step finishes'"))
}

// ---------------------------------------------------------------------------
// C31: Codex broadcast and review comments pass queue flag when busy
// ---------------------------------------------------------------------------
{
  assert.match(agentsChatSrc, /liveHandle\.sendDirect\(rawText, \{ expectedIdentity: pinnedIdentity, queueIfBusy: true \}\)/)
  assert.match(agentsChatSrc, /const queueCodex = isBusy && pinnedBind\.agent === 'codex'/)
  assert.match(agentsChatSrc, /sendMessage\(text, \{ fromComposer: false, putBackOnFail: true, queueIfBusy: true \}\)/)
  assert.match(agentsChatSrc, /const effectiveQueue = queue \|\| \(!!opts\?\.queueIfBusy && isWorkingNow && b\.agent === 'codex'\)/)
}

// ---------------------------------------------------------------------------
// C32 & C33: Multi-unqueued Enter shows batch count; queued/stuck dismiss says Hide
// ---------------------------------------------------------------------------
{
  assert.match(convoSrc, /convo\.missing\.unqueuedMany/)
  assert.match(convoSrc, /convo\.missing\.enterMany/)
  assert.match(convoSrc, /convo\.pending\.hide/)
  assert.ok(i18nSrc.includes("'convo.pending.hide': '隐藏'"))
  assert.ok(i18nSrc.includes("'convo.pending.hide': 'Hide'"))
  assert.ok(i18nSrc.includes("'convo.missing.enterMany': '按回车一起发出（{n} 条）'"))
  assert.ok(i18nSrc.includes("'convo.missing.enterMany': 'Press Enter to send all {n}'"))
}

// ---------------------------------------------------------------------------
// C36: KeyBar keyboard toggle no longer has long-press Enter
// ---------------------------------------------------------------------------
{
  assert.doesNotMatch(keybarSrc, /onLong=\{\(\) => p\.onKey\('Enter'\)\}/)
  assert.doesNotMatch(keybarSrc, /keybar\.kbLong/)
}

// ---------------------------------------------------------------------------
// C40 & C41: Speech transcribing click doesn't cancel; unhandled recording/transcript
//            prompts instead of silent overwrite
// ---------------------------------------------------------------------------
{
  const sendTextUrl = toDataUrl(transpile('../src/terminal/sendText.ts'))
  const speechLogicJs = transpile('../src/speech/logic.ts', { '../terminal/sendText': sendTextUrl })
  const { decideMicToggleAction, hasUnhandledDictation } = await import(toDataUrl(speechLogicJs))

  const anchor = { draftKey: 'k', snapshot: '', selectionStart: 0, selectionEnd: 0 }
  const fakeAudio = { blob: new Blob(['a']), durationMs: 1200 }

  // C40: transcribing mic click is a noop
  assert.equal(decideMicToggleAction({ phase: 'transcribing', anchor, audio: fakeAudio, retryCount: 0 }), 'noop')
  // C41: interrupted, pending, and retryable error with audio prompt before replacing
  assert.equal(decideMicToggleAction({ phase: 'interrupted', anchor, audio: fakeAudio }), 'confirm_replace')
  assert.equal(decideMicToggleAction({ phase: 'pending', text: 'hello' }), 'confirm_replace')
  assert.equal(
    decideMicToggleAction({
      phase: 'error',
      anchor,
      error: { code: 'network', messageKey: 'speech.err.network', retryable: true },
      audio: fakeAudio,
      retryCount: 0,
      maxRetries: 1,
    }),
    'confirm_replace',
  )
  // Non-retryable error or idle can start immediately
  assert.equal(
    decideMicToggleAction({
      phase: 'error',
      anchor,
      error: { code: 'speech_not_configured', messageKey: 'speech.err.notConfigured', retryable: false },
      audio: null,
      retryCount: 0,
      maxRetries: 1,
    }),
    'start',
  )
  assert.equal(decideMicToggleAction({ phase: 'idle', inserted: null, hintKey: null }), 'start')
  assert.equal(hasUnhandledDictation({ phase: 'pending', text: 'hi' }), true)
  assert.equal(hasUnhandledDictation({ phase: 'idle', inserted: null, hintKey: null }), false)

  assert.match(micBtnSrc, /disabled=\{disabled \|\| transcribing\}/)
  assert.match(dictationBarSrc, /confirmCancelTranscribe/)
  assert.match(dictationBarSrc, /data-speech-replace-warn/)
}

// ---------------------------------------------------------------------------
// C43, C44, C45, C46, C47: Push onboarding, scoped settings, accurate test copy,
//                          active-view rule explanation, quick-approval error propagation
// ---------------------------------------------------------------------------
{
  const pushJs = transpile('../src/push.ts', {
    './api': toDataUrl('export const api = async () => ({})'),
    './storage': toDataUrl('export const local = { get: () => null, set() {}, remove() {} }'),
  })
  // Stub minimal browser globals required at push.ts module evaluation time.
  const prevNav = globalThis.navigator
  const prevWin = globalThis.window
  Object.defineProperty(globalThis, 'navigator', { value: { userAgent: '', platform: '', maxTouchPoints: 0 }, configurable: true })
  Object.defineProperty(globalThis, 'window', { value: { matchMedia: () => ({ matches: false }), dispatchEvent() {} }, configurable: true })
  const { decidePushOfferKind } = await import(toDataUrl(pushJs))
  Object.defineProperty(globalThis, 'navigator', { value: prevNav, configurable: true })
  Object.defineProperty(globalThis, 'window', { value: prevWin, configurable: true })

  // C43: iOS Safari not on home screen yields 'needs-home-screen' when server push is enabled
  assert.equal(
    decidePushOfferKind({ state: 'needs-home-screen', notificationPermission: null, serverEnabled: true, hasPublicKey: true }),
    'needs-home-screen',
  )
  assert.equal(
    decidePushOfferKind({ state: 'off', notificationPermission: 'default', serverEnabled: true, hasPublicKey: true }),
    'enable',
  )
  assert.equal(
    decidePushOfferKind({ state: 'needs-home-screen', notificationPermission: null, serverEnabled: false, hasPublicKey: false }),
    'none',
  )
  assert.match(agentsChatSrc, /offerAlerts\(/)
  assert.match(terminalSrc, /tmuxMeta\?\.workspaces\.some/)

  // C44 & C46: Settings splits device vs account scope and explains active-view pause
  assert.match(settingsSrc, /data-notify-scope="device"/)
  assert.match(settingsSrc, /data-notify-scope="account"/)
  assert.match(settingsSrc, /push\.scopeAllDevicesHint/)
  assert.ok(i18nSrc.includes('任意设备的前台页面正在查看该对话时，推送会暂停'))
  assert.ok(i18nSrc.includes('Push alerts pause while the conversation is open and visible on any device'))

  // C45: Test notification does not over-claim device delivery
  assert.ok(i18nSrc.includes("'push.testDeliveredDevice': '已交给推送服务，请看这台设备是否收到。'"))
  assert.ok(i18nSrc.includes("'push.testDeliveredDevice': 'Handed off to the push service. Check whether this device received it.'"))

  // C47: Service worker attaches answer_err and notifyopen maps codes
  assert.match(swSrc, /url\.searchParams\.set\('answer_err', code\)/)
  const notifyOpenJs = transpile('../src/notifyopen.ts', {
    './shown': toDataUrl('export const modalShown = () => false'),
    './router': toDataUrl('export const navigate = () => {}'),
  })
  const { alertAnswerErrorKey } = await import(toDataUrl(notifyOpenJs))
  assert.equal(alertAnswerErrorKey('alert_gone'), 'push.answerErr.gone')
  assert.equal(alertAnswerErrorKey('session_ended'), 'push.answerErr.sessionEnded')
  assert.equal(alertAnswerErrorKey('session_reconnecting'), 'push.answerErr.reconnecting')
  assert.equal(alertAnswerErrorKey('screen_changed'), 'push.answerErr.changed')
  assert.equal(alertAnswerErrorKey('unauthenticated'), 'push.answerErr.unauthorized')
  assert.equal(alertAnswerErrorKey('network'), 'push.answerErr.failed')
  assert.equal(alertAnswerErrorKey(null), null)
}

// ---------------------------------------------------------------------------
// C52, C53, C54, C55, C56, C57: Disconnect label, reconnecting send block,
//                               missing-agent classifier, cached okAt
// ---------------------------------------------------------------------------
{
  // C52
  assert.ok(i18nSrc.includes("'term.endSessionAction': '断开连接'"))
  assert.ok(i18nSrc.includes("'term.endSessionAction': 'Disconnect'"))

  // C53
  assert.match(agentsChatSrc, /const hostReconnecting = cur\.s\.state === 'reconnecting'/)
  assert.ok(i18nSrc.includes("'error.session_reconnecting': '主机正在重连，连上后再试。'"))

  // C54, C55, C56: classifyMissingAgentView
  const missingJs = transpile('../src/terminal/agentMissingState.ts')
  const { classifyMissingAgentView } = await import(toDataUrl(missingJs))

  // C56: initial load failure -> initial_failed (not stale refresh copy)
  assert.equal(
    classifyMissingAgentView({
      sessionsLoaded: false,
      initialFailed: true,
      stack: false,
      screen: 'chat',
      isFocused: true,
      hasEntry: false,
      hasPick: false,
      hasFrontTab: false,
      hadTabs: false,
      hasAnyEntries: false,
      waiting: false,
      holding: false,
      gaveUp: false,
      closedLocally: false,
      nonFocusedEnded: false,
    }),
    'initial_failed',
  )

  // C54a: picked session is reconnecting -> 'reconnecting' even if gaveUp=true
  assert.equal(
    classifyMissingAgentView({
      sessionsLoaded: true,
      initialFailed: false,
      stack: false,
      screen: 'chat',
      isFocused: true,
      hasEntry: false,
      hasPick: true,
      hasFrontTab: true,
      hadTabs: true,
      hasAnyEntries: false,
      pickedSessionState: 'reconnecting',
      pickedSessionSummaryMissing: true,
      waiting: false,
      holding: false,
      gaveUp: true,
      closedLocally: false,
      nonFocusedEnded: false,
    }),
    'reconnecting',
  )

  // C54b: gateway restart hold timed out (no pickedSession) -> 'not_back_yet' (not 'ended')
  assert.equal(
    classifyMissingAgentView({
      sessionsLoaded: true,
      initialFailed: false,
      stack: false,
      screen: 'chat',
      isFocused: true,
      hasEntry: false,
      hasPick: true,
      hasFrontTab: true,
      hadTabs: true,
      hasAnyEntries: false,
      pickedSessionState: undefined,
      waiting: false,
      holding: false,
      gaveUp: true,
      closedLocally: false,
      nonFocusedEnded: false,
    }),
    'not_back_yet',
  )

  // C55: phone viewing closed agent (live summary confirms gone) -> 'ended' (not empty_sessions!)
  assert.equal(
    classifyMissingAgentView({
      sessionsLoaded: true,
      initialFailed: false,
      stack: true,
      screen: 'chat',
      isFocused: true,
      hasEntry: false,
      hasPick: true,
      hasFrontTab: false,
      hadTabs: true,
      hasAnyEntries: true,
      pickedSessionState: 'running',
      pickedSessionSummaryMissing: false,
      waiting: false,
      holding: false,
      gaveUp: false,
      closedLocally: false,
      nonFocusedEnded: false,
    }),
    'ended',
  )

  // C57: useConversation preserves cached was.at across hydration and catch
  assert.match(convoHookSrc, /const lastOk = useRef\(initKept\?\.at \?\? 0\)/)
  assert.match(convoHookSrc, /okAt: was\.at/)
  assert.match(convoHookSrc, /lastOk\.current = was\.at/)
  assert.match(convoHookSrc, /okAt: lastOk\.current \|\| c\.okAt/)
}

// ---------------------------------------------------------------------------
// C63: Unsent composer drafts persist in user-scoped localStorage across tabs
//      while sensitive history remains in sessionStorage only
// ---------------------------------------------------------------------------
{
  const localMap = new Map()
  const sessionMap = new Map()
  const listeners = new Map()
  const prevWin = globalThis.window
  const prevDoc = globalThis.document
  const makeStore = (m) => ({
    get length() { return m.size },
    key: (i) => [...m.keys()][i] ?? null,
    getItem: (k) => (m.has(k) ? m.get(k) : null),
    setItem: (k, v) => { m.set(k, String(v)) },
    removeItem: (k) => { m.delete(k) },
    clear: () => { m.clear() },
  })
  Object.defineProperty(globalThis, 'window', {
    value: {
      localStorage: makeStore(localMap),
      sessionStorage: makeStore(sessionMap),
      addEventListener: (ev, fn) => {
        if (!listeners.has(ev)) listeners.set(ev, new Set())
        listeners.get(ev).add(fn)
      },
      dispatchEvent() {},
    },
    configurable: true,
  })
  Object.defineProperty(globalThis, 'document', {
    value: { hidden: false, addEventListener() {} },
    configurable: true,
  })

  const storageUrl = toDataUrl(transpile('../src/storage.ts'))
  const sendTextUrl = toDataUrl(transpile('../src/terminal/sendText.ts'))
  const leaveGuardUrl = toDataUrl('export const registerDraftCheck = () => {}')
  const draftsBaseJs = transpile('../src/terminal/drafts.ts', {
    '../leaveGuard': leaveGuardUrl,
    '../storage': storageUrl,
    './sendText': sendTextUrl,
  })

  const storageMod = await import(storageUrl)
  const draftsTabA = await import(toDataUrl(`${draftsBaseJs}\n// tabA`))
  storageMod.setStorageUser(101)
  draftsTabA.draftsFor(101)
  draftsTabA.keepDraft('agents 1|work|w1:p1', 'unsent message across tabs')
  draftsTabA.remember('term-1', 'secret-cmd --token=xyz')
  for (const fn of listeners.get('pagehide') ?? []) fn()

  // Draft stored in user-scoped localStorage; history stays in sessionStorage only.
  assert.ok(localMap.has('corral.u.101.composerDrafts'), 'draft must persist in user-scoped localStorage')
  assert.equal(localMap.get('corral.u.101.composerDrafts').includes('secret-cmd'), false, 'history must never leak to localStorage')

  // Simulate closing tab A (sessionStorage cleared) and opening a fresh tab B for user 101.
  sessionMap.clear()
  const draftsTabB = await import(toDataUrl(`${draftsBaseJs}\n// tabB`))
  draftsTabB.draftsFor(101)
  assert.equal(draftsTabB.getDraft('agents 1|work|w1:p1'), 'unsent message across tabs', 'draft survives tab close')
  assert.deepEqual([...draftsTabB.sentHistory('term-1')], [], 'history stays tab-scoped')

  // Switching account or signing out clears user 101 drafts from memory and storage.
  storageMod.setStorageUser(null)
  draftsTabB.draftsFor(null)
  assert.equal(draftsTabB.getDraft('agents 1|work|w1:p1'), '')

  Object.defineProperty(globalThis, 'window', { value: prevWin, configurable: true })
  Object.defineProperty(globalThis, 'document', { value: prevDoc, configurable: true })
}

console.log('ux12-chat regression tests (25 items): all passed')
