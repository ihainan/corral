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
const useDictationSrc = readFileSync(fileURLToPath(new URL('../src/speech/useDictation.ts', import.meta.url)), 'utf8')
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
    findInvalidQuestionCustomDraft,
    MAX_OWN_ANSWER_RUNES,
    MAX_SECRET_ANSWER_RUNES,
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

  // Rework #8: submit-all validates every question's custom input against single-question length cap.
  let longDrafts = createQuestionDrafts()
  longDrafts = setQuestionDraft(longDrafts, 0, { selected: [], text: 'a'.repeat(MAX_OWN_ANSWER_RUNES) })
  longDrafts = setQuestionDraft(longDrafts, 1, { selected: [], text: 'b'.repeat(MAX_OWN_ANSWER_RUNES + 1) })
  assert.deepEqual(findInvalidQuestionCustomDraft(questions, longDrafts), { index: 1, reason: 'too_long' })
  let okDrafts = createQuestionDrafts()
  okDrafts = setQuestionDraft(okDrafts, 0, { selected: [], text: 'a'.repeat(MAX_OWN_ANSWER_RUNES) })
  okDrafts = setQuestionDraft(okDrafts, 1, { selected: ['fast'], text: '' })
  assert.equal(findInvalidQuestionCustomDraft(questions, okDrafts), null)

  const secretQs = [{ isSecret: true }, { isSecret: false }]
  let secretDrafts = createQuestionDrafts()
  secretDrafts = setQuestionDraft(secretDrafts, 0, { selected: [], text: 's'.repeat(MAX_SECRET_ANSWER_RUNES) })
  secretDrafts = setQuestionDraft(secretDrafts, 1, { selected: [], text: 'ok' })
  assert.equal(findInvalidQuestionCustomDraft(secretQs, secretDrafts), null)
  secretDrafts = setQuestionDraft(secretDrafts, 0, { selected: [], text: 's'.repeat(MAX_SECRET_ANSWER_RUNES + 1) })
  assert.deepEqual(findInvalidQuestionCustomDraft(secretQs, secretDrafts), { index: 0, reason: 'too_long' })

  assert.match(structPermCardSrc, /updateQuestionCustomDraft/)
  assert.match(codexPermCardSrc, /updateQuestionCustomDraft/)
  assert.match(structPermCardSrc, /findInvalidQuestionCustomDraft/)
  assert.match(codexPermCardSrc, /findInvalidQuestionCustomDraft/)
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
  assert.equal(claude.primaryShowLabel, false)
  assert.equal(claude.primaryTipKey, 'convo.sendTip.queue')
  assert.equal(claude.alt?.kind, 'sendNow')
  assert.equal(claude.alt?.labelKey, 'convo.claudeSendNow')

  const codex = resolveComposerSendTips({ agent: 'codex', working: true, hasDraft: true, canShowAlt: true, showShortcut: false, sendKey: 'Enter', sendNowKey: 'Ctrl+Enter' })
  assert.equal(codex.primaryLabelKey, 'convo.sendSteer')
  assert.equal(codex.primaryShowLabel, true)
  assert.equal(codex.alt?.kind, 'queueAfter')
  assert.equal(codex.alt?.labelKey, 'convo.queueAfter')

  assert.ok(i18nSrc.includes("'convo.sendTip.queue': '排队：等这一步结束后送达'"))
  assert.ok(i18nSrc.includes("'convo.sendTip.queue': 'Queue: deliver once this step finishes'"))
}

// ---------------------------------------------------------------------------
// C31 & Rework #1: Codex broadcast and review comments send queue_if_busy: true
//                  so backend decides Tab-queue vs Enter at keypress time;
//                  Claude / Antigravity behavior unchanged
// ---------------------------------------------------------------------------
{
  const sendStubs = {
    '../api': toDataUrl('export const api = async () => ({}); export class ApiError extends Error { constructor(s,c,m){super(m);this.status=s;this.code=c} }; export const errorText = (e) => String(e)'),
    '../corraldLogic': toDataUrl('export const isCorraldUnknownResult = () => false'),
    '../i18n': toDataUrl('export const t = (k) => k'),
    './attach': toDataUrl('export const ATTACH_LABEL = /$^/g'),
    './busyCode': toDataUrl('export const isPaneOwnershipErrorCode = () => false'),
    './drafts': toDataUrl('export const expandForClaudeNormalized = (s) => s; export const expandPastesNormalized = (s) => s; export const unsendable = () => null'),
    './sendText': toDataUrl('export const MAX_SEND_TEXT = 100000; export const normalizeSendText = (s) => s'),
    './sendView': toDataUrl('export const viewRefusal = () => null'),
  }
  const { buildConversationSendBody } = await import(toDataUrl(transpile('../src/terminal/conversationSend.ts', sendStubs)))
  const baseBind = { pane: '%0', pid: 100, start: 200, session: 's1' }

  const codexAuto = buildConversationSendBody({ ...baseBind, agent: 'codex' }, 'hi', false, true)
  assert.equal(codexAuto.queue_if_busy, true, 'codex queueIfBusy must send queue_if_busy: true')
  assert.equal('queue' in codexAuto, false, 'codex queueIfBusy must not pre-compute queue boolean')

  const codexExplicit = buildConversationSendBody({ ...baseBind, agent: 'codex' }, 'hi', true, true)
  assert.equal(codexExplicit.queue, true, 'explicit codex queue still sends queue: true')
  assert.equal('queue_if_busy' in codexExplicit, false)

  const claudeAuto = buildConversationSendBody({ ...baseBind, agent: 'claude' }, 'hi', false, true)
  assert.equal('queue' in claudeAuto, false)
  assert.equal('queue_if_busy' in claudeAuto, false)

  const agyAuto = buildConversationSendBody({ ...baseBind, agent: 'agy' }, 'hi', false, true)
  assert.equal('queue' in agyAuto, false)
  assert.equal('queue_if_busy' in agyAuto, false)
  assert.equal('immediate' in agyAuto, false)

  assert.match(agentsChatSrc, /liveHandle\.sendDirect\(rawText, \{ expectedIdentity: pinnedIdentity, queueIfBusy: true \}\)/)
  assert.match(agentsChatSrc, /sendMessage\(text, \{ fromComposer: false, putBackOnFail: true, queueIfBusy: true \}\)/)
  assert.match(agentsChatSrc, /queueIfBusy: true,\s*\n\s*timeoutMs: SEND_MS/)
  assert.doesNotMatch(agentsChatSrc, /const queueCodex =/)
  assert.doesNotMatch(agentsChatSrc, /const effectiveQueue =/)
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
  const { decideMicToggleAction, hasUnhandledDictation, decideDictationEscapeAction, hasUnsavedDictation } = await import(toDataUrl(speechLogicJs))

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

  // Rework #4: Esc during transcribing/interrupted/pending uses two-step confirmation, never silent cancel;
  //            unsaved dictation registers with leaveGuard (registerDraftCheck) and view-unmount guards.
  assert.equal(decideDictationEscapeAction({ phase: 'starting', anchor }), 'cancel')
  assert.equal(decideDictationEscapeAction({ phase: 'recording', anchor, elapsedMs: 1000, maxSeconds: 60, rms: 0.2, nearLimit: false }), 'cancel')
  assert.equal(decideDictationEscapeAction({ phase: 'transcribing', anchor, audio: fakeAudio, retryCount: 0 }), 'confirm_discard')
  assert.equal(decideDictationEscapeAction({ phase: 'interrupted', anchor, audio: fakeAudio }), 'confirm_discard')
  assert.equal(decideDictationEscapeAction({ phase: 'pending', text: 'hello' }), 'confirm_discard')
  assert.equal(decideDictationEscapeAction({ phase: 'idle', inserted: null, hintKey: null }), 'none')

  assert.equal(hasUnsavedDictation({ phase: 'transcribing', anchor, audio: fakeAudio, retryCount: 0 }), true)
  assert.equal(hasUnsavedDictation({ phase: 'interrupted', anchor, audio: fakeAudio }), true)
  assert.equal(hasUnsavedDictation({ phase: 'pending', text: 'hello' }), true)
  assert.equal(hasUnsavedDictation({ phase: 'idle', inserted: null, hintKey: null }), false)

  assert.match(micBtnSrc, /disabled=\{disabled \|\| transcribing\}/)
  assert.match(dictationBarSrc, /confirmCancelTranscribe/)
  assert.match(dictationBarSrc, /data-speech-replace-warn/)
  assert.match(useDictationSrc, /registerDraftCheck/)
  assert.match(agentsChatSrc, /e\.key === 'Escape' && dictation\.handleEscape\(\)/)
  assert.match(terminalSrc, /e\.key === 'Escape' && dictation\.handleEscape\(\)/)
  assert.match(agentsChatSrc, /hasActiveUnsavedDictation/)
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

  // Push quick-reply removed: SW never posts /api/alerts/answer and degrades any legacy action button click to openPage;
  // notifyopen still handles any residual ?answer_err=... gracefully without replacing mobile chat URL.
  assert.doesNotMatch(swSrc, /\/api\/alerts\/answer/)
  assert.match(swSrc, /const actions = \[\]/)
  assert.match(swSrc, /same\.postMessage\(\{ t: 'answer_err', code: answerErr \}\)/)
  const notifyOpenJs = transpile('../src/notifyopen.ts', {
    './shown': toDataUrl('export const modalShown = () => false'),
    './router': toDataUrl('export const navigate = () => {}'),
  })
  const prevLoc = globalThis.location
  const prevHist = globalThis.history
  let replaceCount = 0
  Object.defineProperty(globalThis, 'location', {
    value: { origin: 'https://corral.test', pathname: '/agents', search: '?s=sess1&pane=%251', hash: '' },
    configurable: true,
  })
  Object.defineProperty(globalThis, 'history', {
    value: { state: null, replaceState: () => { replaceCount++ } },
    configurable: true,
  })
  const {
    alertAnswerErrorKey,
    handleServiceWorkerNotificationMessage,
    onAlertAnswerError,
    onOpenRequest,
  } = await import(toDataUrl(notifyOpenJs))
  assert.equal(alertAnswerErrorKey('already_answered'), 'push.answerErr.alreadyAnswered')
  assert.equal(alertAnswerErrorKey('menu_changed'), 'push.answerErr.changed')
  assert.equal(alertAnswerErrorKey('alert_gone'), 'push.answerErr.gone')
  assert.equal(alertAnswerErrorKey('session_ended'), 'push.answerErr.sessionEnded')
  assert.equal(alertAnswerErrorKey('session_reconnecting'), 'push.answerErr.reconnecting')
  assert.equal(alertAnswerErrorKey('screen_changed'), 'push.answerErr.changed')
  assert.equal(alertAnswerErrorKey('unauthenticated'), 'push.answerErr.unauthorized')
  assert.equal(alertAnswerErrorKey('network'), 'push.answerErr.failed')
  assert.equal(alertAnswerErrorKey(null), null)
  assert.ok(i18nSrc.includes('已经有人处理过了'))
  assert.ok(i18nSrc.includes('审批内容变了，请打开对话处理'))
  assert.ok(i18nSrc.includes('审批已结束或已处理'))

  const receivedErrors = []
  let openTriggered = 0
  const offErr = onAlertAnswerError((k) => receivedErrors.push(k))
  const offOpen = onOpenRequest(() => { openTriggered++ })
  assert.equal(handleServiceWorkerNotificationMessage({ t: 'answer_err', code: 'already_answered' }), 'answer_err')
  assert.equal(handleServiceWorkerNotificationMessage({ t: 'open', url: 'https://corral.test/agents?answer_err=menu_changed' }), 'answer_err')
  assert.deepEqual(receivedErrors, ['push.answerErr.alreadyAnswered', 'push.answerErr.changed'])
  assert.equal(openTriggered, 0, 'error-only quick approval failure must not navigate mobile chat back to list')
  assert.equal(replaceCount, 0, 'error-only quick approval failure must preserve current conversation URL')
  offErr()
  offOpen()
  Object.defineProperty(globalThis, 'location', { value: prevLoc, configurable: true })
  Object.defineProperty(globalThis, 'history', { value: prevHist, configurable: true })
}

// ---------------------------------------------------------------------------
// C52, C53, C54, C55, C56, C57 & Rework #5: Disconnect label, reconnecting send block,
//                               missing-agent classifier (incl. non-focused split panes), cached okAt
// ---------------------------------------------------------------------------
{
  // C52
  assert.ok(i18nSrc.includes("'term.endSessionAction': '断开连接'"))
  assert.ok(i18nSrc.includes("'term.endSessionAction': 'Disconnect'"))

  // C53 & Rework #5: latestSession used for reconnecting state even when reusing cached Entry
  assert.match(agentsChatSrc, /const latestSession = all\.find\(\(x\) => x\.id === sid\) \?\? cur\.s/)
  assert.match(agentsChatSrc, /const hostReconnecting = latestSession\.state === 'reconnecting'/)
  assert.ok(i18nSrc.includes("'error.session_reconnecting': '主机正在重连，连上后再试。'"))

  // C54, C55, C56 & Rework #5: classifyMissingAgentView
  const missingJs = transpile('../src/terminal/agentMissingState.ts')
  const { classifyMissingAgentView } = await import(toDataUrl(missingJs))

  // Rework #5: non-focused split pane whose session is reconnecting must show 'reconnecting', never 'ended'
  assert.equal(
    classifyMissingAgentView({
      sessionsLoaded: true,
      initialFailed: false,
      stack: false,
      screen: 'chat',
      isFocused: false,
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
      nonFocusedEnded: true,
    }),
    'reconnecting',
  )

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

  // Rework #2: Two open tabs alternately editing/clearing different conversations never clobber each other;
  //            paste and attachment labels use unique cross-tab IDs; logout stops pagehide save.
  storageMod.setStorageUser(101)
  localMap.clear()
  sessionMap.clear()
  listeners.clear()
  const tab1 = await import(toDataUrl(`${draftsBaseJs}\n// multi1`))
  const tab2 = await import(toDataUrl(`${draftsBaseJs}\n// multi2`))
  tab1.draftsFor(101)
  tab1.keepDraft('conv-1', 'old-1')
  tab1.keepDraft('conv-2', 'old-2')
  for (const fn of listeners.get('pagehide') ?? []) fn()

  // Tab 2 opens and loads both old-1 and old-2 into memory.
  tab2.draftsFor(101)
  assert.equal(tab2.getDraft('conv-1'), 'old-1')
  assert.equal(tab2.getDraft('conv-2'), 'old-2')

  // Tab 1 updates conv-1 and clears (sends) conv-2, then saves.
  tab1.keepDraft('conv-1', 'updated-by-tab1')
  tab1.keepDraft('conv-2', '')
  for (const fn of listeners.get('pagehide') ?? []) fn()

  // Tab 2 (still holding old-1 & old-2 in memory) ONLY edits conv-3, then saves.
  tab2.keepDraft('conv-3', 'new-by-tab2')
  for (const fn of listeners.get('pagehide') ?? []) fn()

  // Verify conv-1 stayed updated-by-tab1, conv-2 stayed deleted, and conv-3 was added.
  const tabVerify = await import(toDataUrl(`${draftsBaseJs}\n// multiVerify`))
  tabVerify.draftsFor(101)
  assert.equal(tabVerify.getDraft('conv-1'), 'updated-by-tab1', 'tab2 must not clobber tab1 update')
  assert.equal(tabVerify.getDraft('conv-2'), '', 'tab2 must not resurrect tab1 cleared draft')
  assert.equal(tabVerify.getDraft('conv-3'), 'new-by-tab2', 'tab2 own draft saved')

  // Tab 1 edits conv-4 after tab 2 saved conv-3 -> tab 2's conv-3 must survive.
  tab1.keepDraft('conv-4', 'new-by-tab1')
  for (const fn of listeners.get('pagehide') ?? []) fn()
  const tabVerify2 = await import(toDataUrl(`${draftsBaseJs}\n// multiVerify2`))
  tabVerify2.draftsFor(101)
  assert.equal(tabVerify2.getDraft('conv-3'), 'new-by-tab2', 'tab1 later edit must not clobber tab2 draft')
  assert.equal(tabVerify2.getDraft('conv-4'), 'new-by-tab1')

  // Cross-tab paste & attachment IDs never collide across tabs.
  const paste1 = tab1.keepPaste('long text from tab 1', (n) => `[粘贴 ${n} · 20 行]`)
  const paste2 = tab2.keepPaste('long text from tab 2', (n) => `[粘贴 ${n} · 20 行]`)
  assert.notEqual(paste1, paste2, 'paste labels across tabs must have unique IDs')
  const file1 = tab1.keepAttached({ send: '/tmp/a.txt', path: '/tmp/a.txt', name: 'a.txt', image: false, host: 7 }, (n) => `[文件 ${n}]`)
  const file2 = tab2.keepAttached({ send: '/tmp/b.txt', path: '/tmp/b.txt', name: 'b.txt', image: false, host: 7 }, (n) => `[文件 ${n}]`)
  assert.notEqual(file1.label, file2.label, 'attachment labels across tabs must have unique IDs')
  tab1.keepDraft('conv-p1', `check ${paste1} ${file1.label}`)
  tab2.keepDraft('conv-p2', `check ${paste2} ${file2.label}`)
  for (const fn of listeners.get('pagehide') ?? []) fn()
  const tabVerify3 = await import(toDataUrl(`${draftsBaseJs}\n// multiVerify3`))
  tabVerify3.draftsFor(101)
  assert.equal(tabVerify3.expandPastes(tabVerify3.getDraft('conv-p1'), 10000), 'check long text from tab 1 /tmp/a.txt')
  assert.equal(tabVerify3.expandPastes(tabVerify3.getDraft('conv-p2'), 10000), 'check long text from tab 2 /tmp/b.txt')

  // Rework #3: Sent terminal history referencing long paste + attachment expands after reload (sessionStorage only).
  localMap.clear()
  sessionMap.clear()
  listeners.clear()
  const tabHist = await import(toDataUrl(`${draftsBaseJs}\n// hist1`))
  storageMod.setStorageUser(101)
  tabHist.draftsFor(101)
  const histPaste = tabHist.keepPaste('multi-line secret script body', (n) => `[粘贴 ${n} · 15 行]`)
  const histFile = tabHist.keepAttached({ send: '/home/u/data.csv', path: '/home/u/data.csv', name: 'data.csv', image: false, host: 9 }, (n) => `[文件 ${n}]`)
  const rawSent = `run ${histPaste} with ${histFile.label}`
  tabHist.keepDraft('term-hist-1', rawSent)
  tabHist.remember('term-hist-1', rawSent)
  tabHist.keepDraft('term-hist-1', '') // cleared on send
  for (const fn of listeners.get('pagehide') ?? []) fn()
  const localAfterSendRaw = localMap.get('corral.u.101.composerDrafts') ?? ''
  if (localAfterSendRaw) {
    const parsedLocal = JSON.parse(localAfterSendRaw)
    assert.deepEqual(parsedLocal.drafts ?? {}, {}, 'cleared draft must not stay in localStorage')
    assert.deepEqual(parsedLocal.pastes ?? [], [], 'cleared paste body must not stay in localStorage')
    assert.equal(localAfterSendRaw.includes('secret script body'), false, 'history/paste body must never stay in localStorage')
    assert.equal(localAfterSendRaw.includes('term-hist-1'), false, 'cleared draft key must not stay in localStorage')
  }
  assert.ok(sessionMap.has('corral.drafts'), 'history and its paste/attachment stay in sessionStorage')
  const tabHistReload = await import(toDataUrl(`${draftsBaseJs}\n// hist2`))
  tabHistReload.draftsFor(101)
  const recalled = tabHistReload.sentHistory('term-hist-1')[0]
  assert.equal(recalled, rawSent)
  const attachRe = /\[(?:图片|文件|Attached (?:image|file)) #[0-9a-zA-Z_-]+[：:] ?[^\]\n]{1,60}\]|\[(?:文件|File) \d+(?:-[0-9a-z]+)?\]/g
  assert.equal(tabHistReload.unsendable(recalled, 9, attachRe, 100000), null, 'recalled attachment must not be marked lost after reload')
  assert.equal(tabHistReload.expandPastes(recalled, 100000), 'run multi-line secret script body with /home/u/data.csv')

  // Rework #2 logout guard: after sign-out event or account change, pending pagehide does NOT write drafts back.
  localMap.clear()
  sessionMap.clear()
  listeners.clear()
  const tabLogout = await import(toDataUrl(`${draftsBaseJs}\n// logout1`))
  storageMod.setStorageUser(101)
  tabLogout.draftsFor(101)
  tabLogout.keepDraft('conv-secret', 'must never survive logout')
  // Another tab signs out: clears user storage and writes corral.authEvent.
  await storageMod.clearUserStorage(101)
  localMap.set('corral.authEvent', String(Date.now()))
  for (const fn of listeners.get('storage') ?? []) fn({ key: 'corral.authEvent' })
  // Pending pagehide fires on reload — must NOT write back!
  for (const fn of listeners.get('pagehide') ?? []) fn()
  assert.equal(localMap.has('corral.u.101.composerDrafts'), false, 'pagehide after logout storage event must not resurrect drafts')

  // Even if pagehide fires BEFORE the storage event arrives (raw authEvent changed), save() refuses to write.
  localMap.clear()
  sessionMap.clear()
  listeners.clear()
  const tabLogoutRace = await import(toDataUrl(`${draftsBaseJs}\n// logout2`))
  storageMod.setStorageUser(101)
  tabLogoutRace.draftsFor(101)
  tabLogoutRace.keepDraft('conv-secret-2', 'race draft')
  await storageMod.clearUserStorage(101)
  localMap.set('corral.authEvent', String(Date.now() + 1))
  for (const fn of listeners.get('pagehide') ?? []) fn()
  assert.equal(localMap.has('corral.u.101.composerDrafts'), false, 'pagehide with changed authEvent must not resurrect drafts')

  // Same-UID AUTH_EVENT in a sibling tab/PWA window MUST NOT disarm or wipe drafts/attachments!
  localMap.clear()
  sessionMap.clear()
  listeners.clear()
  const tabSameUid = await import(toDataUrl(`${draftsBaseJs}\n// sameuid`))
  storageMod.setStorageUser(101)
  tabSameUid.draftsFor(101)
  const picLabel = tabSameUid.keepAttached(
    { host: 7, path: '/home/dev/.cache/corral/uploads/a.png', send: '/home/dev/.cache/corral/uploads/a.png', name: 'a.png', image: true },
    (n) => `[Picture ${n}]`,
  ).label
  tabSameUid.keepDraft('conv-same', `${picLabel} hello`)
  for (const fn of listeners.get('pagehide') ?? []) fn()
  localMap.set('corral.authEvent', `${Date.now() + 99}:101`)
  for (const fn of listeners.get('storage') ?? []) fn({ key: 'corral.authEvent', newValue: localMap.get('corral.authEvent') })
  assert.equal(tabSameUid.getDraft('conv-same'), `${picLabel} hello`, 'same-UID authEvent must preserve draft')
  assert.equal(
    tabSameUid.expandPastes(`${picLabel} hello`, 4096),
    '/home/dev/.cache/corral/uploads/a.png hello',
    'same-UID authEvent must preserve attached file token expansion',
  )
  // Subsequent save() with updated same-UID authEvent must still persist for same UID.
  localMap.set('corral.authEvent', `${Date.now() + 199}:101`)
  tabSameUid.keepDraft('conv-same', `${picLabel} updated`)
  for (const fn of listeners.get('pagehide') ?? []) fn()
  assert.ok(localMap.get('corral.u.101.composerDrafts')?.includes('updated'), 'save() after same-UID authEvent must persist')
  // Different-UID authEvent MUST still disarm immediately.
  localMap.set('corral.authEvent', `${Date.now() + 299}:202`)
  for (const fn of listeners.get('storage') ?? []) fn({ key: 'corral.authEvent', newValue: localMap.get('corral.authEvent') })
  assert.equal(tabSameUid.getDraft('conv-same'), '', 'different-UID authEvent must disarm and clear in-memory drafts')

  // R2 P1-3 + R3 P1-1: bumpSameUserAuthGen increments reqAuthGen without bumping authGen or firing
  // onAuthChange, so active loadRetry controllers keep polling while stale pre-bump 401s are ignored.
  const apiSrc = readFileSync(fileURLToPath(new URL('../src/api.ts', import.meta.url)), 'utf8')
  const appSrc = readFileSync(fileURLToPath(new URL('../src/app.tsx', import.meta.url)), 'utf8')
  assert.match(appSrc, /if \(Number\.isInteger\(authUid\) && authUid > 0 && curUid !== null && authUid === curUid\) \{\s*bumpSameUserAuthGen\(\)\s*return\s*\}/)
  const apiJs = ts.transpileModule(
    apiSrc
      .replace(/^import .*$/gm, '')
      .replace(/\bstorageUser\(\)/g, 'null')
      .replace(/\bgetLang\(\)/g, "'en'"),
    { compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 } },
  ).outputText
  const apiMod = await import(toDataUrl(`${apiJs}\n// same-uid-auth-gen`))
  let unauthCount = 0
  let authChangeCount = 0
  apiMod.setUnauthorizedHandler(() => unauthCount++)
  apiMod.onAuthChange(() => authChangeCount++)
  const oldAuthGen = apiMod.authGen()
  const oldReqGen = apiMod.reqAuthGen()
  const bootRetrySrc = readFileSync(fileURLToPath(new URL('../src/bootRetry.ts', import.meta.url)), 'utf8')
  const bootRetryUrl = toDataUrl(
    ts.transpileModule(bootRetrySrc, {
      compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
    }).outputText,
  )
  const loadRetrySrc = readFileSync(fileURLToPath(new URL('../src/loadRetry.ts', import.meta.url)), 'utf8')
  const loadRetryJs = ts
    .transpileModule(loadRetrySrc, {
      compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
    })
    .outputText.replace(/from\s+['"]\.\/bootRetry['"]/, `from '${bootRetryUrl}'`)
  const loadRetryMod = await import(toDataUrl(`${loadRetryJs}\n// load-retry-same-uid`))
  let pollRuns = 0
  const ctl = loadRetryMod.createLoadRetryController({
    getAuthGen: apiMod.authGen,
    hasData: () => pollRuns > 0,
    isHidden: () => false,
    onSuccess: () => {},
    onError: () => {},
    load: async () => {
      pollRuns++
      return 'ok'
    },
  })
  ctl.trigger()
  await new Promise((r) => setTimeout(r, 0))
  assert.equal(pollRuns, 1)

  apiMod.bumpSameUserAuthGen()
  assert.equal(apiMod.authGen(), oldAuthGen, 'bumpSameUserAuthGen must leave account authGen unchanged')
  assert.equal(apiMod.reqAuthGen(), oldReqGen + 1, 'bumpSameUserAuthGen must increment reqAuthGen')
  assert.equal(authChangeCount, 0, 'bumpSameUserAuthGen must NOT invoke onAuthChange listeners')
  apiMod.unauthorized(oldReqGen)
  assert.equal(unauthCount, 0, 'stale pre-bump 401 must NOT fire onUnauthorized')
  apiMod.unauthorized(apiMod.reqAuthGen())
  assert.equal(unauthCount, 1, 'post-bump 401 must still fire onUnauthorized')

  ctl.trigger()
  await new Promise((r) => setTimeout(r, 0))
  assert.equal(pollRuns, 2, 'loadRetry controller must keep polling after bumpSameUserAuthGen')
  ctl.cancel()

  // R2 P1-2 + R3: restoreSent preserves protected items (was, state='sending' -> fromSending across
  // multiple reloads, state='stuck', unknownResult) beyond 10 minutes while pruning plain waiting >10m.
  const restoreBlockMatch = agentsChatSrc.match(
    /const SENT_STATES:[\s\S]*?function restoreSent\(\):[\s\S]*?\n\}/,
  )
  assert.ok(restoreBlockMatch, 'expected restoreSent() definition in AgentsChat.tsx')
  const restoreJs = ts.transpileModule(
    `const SENT_KEPT_MS = 24 * 3600 * 1000;\nlet __kept = {};\nconst keptSent = () => __kept;\n${restoreBlockMatch[0]}\nexport { restoreSent };\nexport const setKept = (v) => { __kept = v };`,
    { compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 } },
  ).outputText
  const restoreMod = await import(toDataUrl(`${restoreJs}\n// restore-sent`))
  const nowMs = Date.now()
  const oldAt = nowMs - 20 * 60 * 1000 // 20 minutes ago (> 10m prune window, < 24h)
  const freshAt = nowMs - 2 * 60 * 1000 // 2 minutes ago
  restoreMod.setKept({
    k1: [
      { id: 1, text: 'plain old waiting', bind: 'b', at: oldAt, state: 'waiting' },
      { id: 2, text: 'fresh waiting', bind: 'b', at: freshAt, state: 'waiting' },
      { id: 3, text: 'old with was', bind: 'b', at: oldAt, state: 'waiting', was: 'unsent draft' },
      { id: 4, text: 'old sending', bind: 'b', at: oldAt, state: 'sending' },
      { id: 5, text: 'old stuck', bind: 'b', at: oldAt, state: 'stuck' },
      { id: 6, text: 'old unknown', bind: 'b', at: oldAt, state: 'waiting', unknownResult: true },
    ],
  })
  const restored = restoreMod.restoreSent()
  assert.deepEqual(
    (restored.k1 ?? []).map((p) => p.id),
    [2, 3, 4, 5, 6],
    'restoreSent must prune >10m plain waiting (id=1) while keeping fresh waiting and all protected/in-flight items (2..6)',
  )
  const restoredSending = (restored.k1 ?? []).find((p) => p.id === 4)
  assert.equal(restoredSending?.state, 'waiting')
  assert.equal(restoredSending?.fromSending, true, 'reload #1 must mark interrupted sending item with fromSending: true')
  // Reload #2 (>10m after send): id=4 (now state='waiting' with fromSending: true) MUST STILL survive!
  restoreMod.setKept({ k1: restored.k1 })
  const restored2 = restoreMod.restoreSent()
  assert.ok(
    (restored2.k1 ?? []).some((p) => p.id === 4 && p.fromSending === true),
    'reload #2 (>10m) must still preserve interrupted sending item via fromSending',
  )

  // Switching account or signing out clears user 101 drafts from memory and storage.
  storageMod.setStorageUser(null)
  draftsTabB.draftsFor(null)
  assert.equal(draftsTabB.getDraft('agents 1|work|w1:p1'), '')

  Object.defineProperty(globalThis, 'window', { value: prevWin, configurable: true })
  Object.defineProperty(globalThis, 'document', { value: prevDoc, configurable: true })
}

console.log('ux12-chat regression tests (25 items + rework): all passed')
