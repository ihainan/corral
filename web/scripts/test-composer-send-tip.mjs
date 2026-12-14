import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const srcPath = fileURLToPath(new URL('../src/terminal/composerSendTip.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const {
  resolveComposerSendTips,
  resolveComposerStopAttrs,
  resolveComposerStopPlacement,
  shouldShowSendNowLabel,
  SEND_NOW_LABEL_MIN_W,
  SEND_TIP_LONG_PRESS_MS,
  SEND_TIP_AUTO_DISMISS_MS,
  touchPressDown,
  touchPressMove,
  touchPressLongFire,
  touchPressCancel,
  touchPressUp,
  touchPressConsumeClick,
  touchPressExpireSuppress,
  computeComposerTipBottomPx,
} = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)

// 1. Viewport breakpoint: desktop (1440) and landscape tablet (1180) show text;
//    phone (390) and portrait tablet (820) use compact icon button.
assert.equal(SEND_NOW_LABEL_MIN_W, 900)
assert.equal(shouldShowSendNowLabel(390), false)
assert.equal(shouldShowSendNowLabel(820), false)
assert.equal(shouldShowSendNowLabel(1180), true)
assert.equal(shouldShowSendNowLabel(1440), true)
assert.ok(SEND_TIP_LONG_PRESS_MS >= 300 && SEND_TIP_LONG_PRESS_MS <= 600)

// 2. Claude Code working + draft on desktop (keyboard present)
const claudeWorking = resolveComposerSendTips({
  agent: 'claude',
  working: true,
  hasDraft: true,
  canShowAlt: true,
  showShortcut: true,
  sendKey: 'Enter',
  sendNowKey: 'Ctrl+Enter',
})
assert.equal(claudeWorking.primaryLabelKey, 'convo.sendQueue')
assert.equal(claudeWorking.primaryShowLabel, true)
assert.equal(claudeWorking.primaryTipKey, 'convo.sendTip.queue')
assert.equal(claudeWorking.primaryShortcut, 'Enter')
assert.deepEqual(claudeWorking.alt, {
  kind: 'sendNow',
  labelKey: 'convo.claudeSendNow',
  shortLabelKey: 'convo.claudeSendNowShort',
  tipKey: 'convo.sendTip.claudeNow',
  shortcut: 'Ctrl+Enter',
  showTextOnWide: true,
  showTextOnNarrow: true,
})

// 3. Antigravity working + draft on Mac
const agyWorking = resolveComposerSendTips({
  agent: 'agy',
  working: true,
  hasDraft: true,
  canShowAlt: true,
  showShortcut: true,
  sendKey: 'Return',
  sendNowKey: '⌘Return',
})
assert.equal(agyWorking.primaryLabelKey, 'convo.sendQueue')
assert.equal(agyWorking.primaryShowLabel, true)
assert.equal(agyWorking.primaryTipKey, 'convo.sendTip.agyQueue')
assert.equal(agyWorking.primaryShortcut, 'Return')
assert.deepEqual(agyWorking.alt, {
  kind: 'sendNow',
  labelKey: 'convo.agySendNow',
  shortLabelKey: 'convo.agySendNowShort',
  tipKey: 'convo.sendTip.agyNow',
  shortcut: '⌘Return',
  showTextOnWide: true,
  showTextOnNarrow: true,
})

// 4. Codex working + draft: primary steers, alt queues after turn
const codexWorking = resolveComposerSendTips({
  agent: 'codex',
  working: true,
  hasDraft: true,
  canShowAlt: true,
  showShortcut: true,
  sendKey: 'Enter',
  sendNowKey: 'Ctrl+Enter',
})
assert.equal(codexWorking.primaryLabelKey, 'convo.sendSteer')
assert.equal(codexWorking.primaryShowLabel, true)
assert.equal(codexWorking.primaryTipKey, 'convo.sendTip.codexSteer')
assert.equal(codexWorking.primaryShortcut, 'Enter')
assert.deepEqual(codexWorking.alt, {
  kind: 'queueAfter',
  labelKey: 'convo.queueAfter',
  shortLabelKey: 'convo.queueAfterShort',
  tipKey: 'convo.sendTip.codexQueueAfter',
  shortcut: undefined,
  showTextOnWide: true,
  showTextOnNarrow: true,
})

// 5. Touch devices omit keyboard shortcuts from tooltips
const touchClaude = resolveComposerSendTips({
  agent: 'claude',
  working: true,
  hasDraft: true,
  canShowAlt: true,
  showShortcut: false,
  sendKey: 'Enter',
  sendNowKey: 'Ctrl+Enter',
})
assert.equal(touchClaude.primaryShortcut, undefined)
assert.equal(touchClaude.alt?.shortcut, undefined)

// 6. Empty draft hides Queue/Steer primary button while working (only Stop stays),
//    while non-empty text OR an upload restores Queue/Steer; idle always shows Send.
for (const agent of ['claude', 'agy', 'codex', 'other']) {
  const workingEmpty = resolveComposerSendTips({
    agent,
    working: true,
    hasDraft: false,
    hasUpload: false,
    canShowAlt: true,
    showShortcut: true,
    sendKey: 'Enter',
    sendNowKey: 'Ctrl+Enter',
  })
  assert.equal(workingEmpty.showPrimary, false, `${agent}: working + empty input must hide primary button`)
  assert.equal(workingEmpty.alt, null, `${agent}: working + empty input must hide alt button`)

  const workingDraft = resolveComposerSendTips({
    agent,
    working: true,
    hasDraft: true,
    hasUpload: false,
    canShowAlt: true,
    showShortcut: true,
    sendKey: 'Enter',
    sendNowKey: 'Ctrl+Enter',
  })
  assert.equal(workingDraft.showPrimary, true, `${agent}: working + draft must show primary button`)

  const workingUpload = resolveComposerSendTips({
    agent,
    working: true,
    hasDraft: false,
    hasUpload: true,
    canShowAlt: false,
    showShortcut: true,
    sendKey: 'Enter',
    sendNowKey: 'Ctrl+Enter',
  })
  assert.equal(workingUpload.showPrimary, true, `${agent}: working + attachment upload must show primary button`)

  const idleEmpty = resolveComposerSendTips({
    agent,
    working: false,
    hasDraft: false,
    hasUpload: false,
    canShowAlt: true,
    showShortcut: true,
    sendKey: 'Enter',
    sendNowKey: 'Ctrl+Enter',
  })
  assert.equal(idleEmpty.showPrimary, true, `${agent}: idle + empty input must still render Send button`)
}

const claudeNoDraft = resolveComposerSendTips({
  agent: 'claude',
  working: true,
  hasDraft: false,
  canShowAlt: true,
  showShortcut: true,
  sendKey: 'Enter',
  sendNowKey: 'Ctrl+Enter',
})
assert.equal(claudeNoDraft.showPrimary, false)
assert.equal(claudeNoDraft.alt, null)
assert.equal(claudeNoDraft.primaryTipKey, 'convo.sendTip.queue')

const claudeIdle = resolveComposerSendTips({
  agent: 'claude',
  working: false,
  hasDraft: true,
  canShowAlt: true,
  showShortcut: true,
  sendKey: 'Enter',
  sendNowKey: 'Ctrl+Enter',
})
assert.equal(claudeIdle.showPrimary, true)
assert.equal(claudeIdle.alt, null)
assert.equal(claudeIdle.primaryTipKey, 'convo.sendTip.send')

// 6b. Touch press guard: short tap sends; long press, drift-cancel (>10px), and pointercancel swallow click
assert.equal(SEND_TIP_AUTO_DISMISS_MS, 2000)

// Short tap with small jitter (<=10px) -> allowed
{
  let st = touchPressDown(100, 100)
  const mv = touchPressMove(st, 104, 103)
  assert.equal(mv.cancelledTimer, false)
  st = mv.state
  const up = touchPressUp(st)
  assert.equal(up.startAutoDismiss, false)
  assert.equal(up.scheduleSuppressReset, false)
  const clk = touchPressConsumeClick(up.state)
  assert.equal(clk.allow, true)
}

// Long press held steady -> opens tip, swallows click, starts 2s auto-dismiss on release
{
  let st = touchPressDown(100, 100)
  const fired = touchPressLongFire(st)
  assert.equal(fired.opened, true)
  st = fired.state
  const up = touchPressUp(st)
  assert.equal(up.startAutoDismiss, true)
  assert.equal(up.scheduleSuppressReset, true)
  const clk = touchPressConsumeClick(up.state)
  assert.equal(clk.allow, false)
  // Next intentional short tap works
  const next = touchPressUp(touchPressDown(100, 100))
  assert.equal(touchPressConsumeClick(next.state).allow, true)
}

// Finger drifts 11px before long-press fires -> cancels timer AND swallows click on release (never sends!)
{
  let st = touchPressDown(100, 100)
  const mv = touchPressMove(st, 111, 100)
  assert.equal(mv.cancelledTimer, true)
  st = mv.state
  // Timer must not open if somehow triggered late
  assert.equal(touchPressLongFire(st).opened, false)
  const up = touchPressUp(st)
  assert.equal(up.startAutoDismiss, false)
  assert.equal(up.scheduleSuppressReset, true)
  const clk = touchPressConsumeClick(up.state)
  assert.equal(clk.allow, false)
}

// Finger drifts off button and no synthetic click arrives -> expireSuppress clears suppression
{
  let st = touchPressDown(100, 100)
  st = touchPressMove(st, 130, 100).state
  st = touchPressUp(st).state
  st = touchPressExpireSuppress(st)
  assert.equal(touchPressConsumeClick(st).allow, true)
}

// pointercancel before long-press -> swallows trailing click, no tip auto-dismiss needed
{
  let st = touchPressDown(100, 100)
  const cancelled = touchPressCancel(st)
  assert.equal(cancelled.startAutoDismiss, false)
  assert.equal(touchPressConsumeClick(cancelled.state).allow, false)
}

// pointercancel AFTER long-press opened the tip (e.g. user scrolls page while holding)
// -> must start 2s auto-dismiss timer AND swallow any trailing click
{
  let st = touchPressDown(100, 100)
  const fired = touchPressLongFire(st)
  assert.equal(fired.opened, true)
  const cancelled = touchPressCancel(fired.state)
  assert.equal(cancelled.startAutoDismiss, true)
  assert.equal(touchPressConsumeClick(cancelled.state).allow, false)
}

// 6c. Tooltip vertical placement clears .composer-box top edge on touch so draft text is never covered
{
  // Mobile 390x844 geometry from review: input y=730..790, button y=790..834, box top=730
  const bottom = computeComposerTipBottomPx({ bottom: 834, height: 44 }, { top: 730 }, 'touch')
  assert.equal(bottom, 112) // tip bottom sits at 834 - 112 = 722, 8px strictly above box top 730
  // Even with a tall multi-line draft box on touch, tip still clears the top edge of .composer-box
  const tallTouch = computeComposerTipBottomPx({ bottom: 834, height: 44 }, { top: 600 }, 'touch')
  assert.equal(tallTouch, 242) // 834 - 242 = 592 < 600
  // Compact desktop box also clears input; very tall desktop box stays near the button
  assert.equal(computeComposerTipBottomPx({ bottom: 800, height: 32 }, { top: 700 }, 'hover'), 108)
  assert.equal(computeComposerTipBottomPx({ bottom: 800, height: 32 }, { top: 500 }, 'hover'), 40)
}

// 7. UI/CSS/i18n contracts: no Zap lightning icon, no native title on ComposerActionBtn
const chatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
assert.doesNotMatch(chatSrc, /\bZap\b/, 'AgentsChat.tsx must not use Zap lightning icon')
assert.match(chatSrc, /CornerRightUp/)
assert.match(chatSrc, /ComposerActionBtn/)
assert.match(chatSrc, /\{tipPlan\.showPrimary && \(\s*<ComposerActionBtn/, 'primary Send/Queue button must be gated on tipPlan.showPrimary')
assert.match(
  chatSrc,
  /<ComposerModelSlot[^>]*\/>\s*<MicButton[^>]*\/>\s*<div className="spacer" \/>/,
  'Mode/Model slot and MicButton must sit before the spacer so showing/hiding Queue never shifts them',
)
assert.match(
  chatSrc,
  /className="composer-send is-stop"\s*disabled=\{stopAttrs\.disabled\}\s*onClick=\{\(\) => press\('stop'\)\}\s*aria-label=\{stopAttrs\.ariaLabel\}\s*title=\{stopAttrs\.title\}/,
  'composer stop button must wire interruptDisabled and stopNote via stopAttrs',
)

const btnSrc = readFileSync(fileURLToPath(new URL('../src/terminal/ComposerActionBtn.tsx', import.meta.url)), 'utf8')
assert.match(btnSrc, /wrap\.contains\(document\.activeElement\)/, 'ComposerActionBtn must rescue focus when unmounting while focused')
assert.doesNotMatch(btnSrc, /\btitle=/, 'ComposerActionBtn must not use native title attribute')
assert.match(btnSrc, /role="tooltip"/)
assert.match(btnSrc, /aria-describedby/)
assert.match(btnSrc, /SEND_TIP_AUTO_DISMISS_MS/)
assert.match(btnSrc, /computeComposerTipBottomPx/)
assert.match(btnSrc, /touchPressMove/)
assert.match(btnSrc, /onPointerCancel[\s\S]*touchPressCancel[\s\S]*scheduleAutoDismiss/)
assert.match(btnSrc, /clearLongTimer\(\)[\s\S]*clearDismissTimer\(\)[\s\S]*clearSuppressTimer\(\)/)

const termCss = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')
assert.match(termCss, /\.composer-send\.is-labeled/)
assert.match(termCss, /\.composer-send\.is-alt\.is-labeled/)
assert.match(termCss, /@media \(max-width: 899\.98px\)[\s\S]*\.composer-send\.is-alt\.is-labeled \.composer-send-label-short\s*\{\s*display:\s*inline;\s*\}/)
assert.match(termCss, /\.composer-tip\s*\{/)

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
for (const key of [
  'convo.sendTip.claudeNow',
  'convo.sendTip.agyNow',
  'convo.sendTip.queue',
  'convo.sendTip.codexQueueAfter',
  'convo.sendTip.codexSteer',
  'convo.sendTip.send',
  'convo.sendTip.keyWrap',
]) {
  const hits = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g'))
  assert.equal(hits?.length, 2, `expected zh and en entries for ${key}`)
}

// Stop button stays anchored in the composer regardless of draft state (019).
assert.deepEqual(
  resolveComposerStopPlacement({ pi: false, canPress: true, askHides: false, sending: false, sentAt: 0, hasDraft: false, hasUpload: false }),
  { inComposer: true, inHeader: false, escStops: true },
)
assert.deepEqual(
  resolveComposerStopPlacement({ pi: false, canPress: true, askHides: false, sending: false, sentAt: 0, hasDraft: true, hasUpload: false }),
  { inComposer: true, inHeader: false, escStops: false },
)
assert.deepEqual(
  resolveComposerStopPlacement({ pi: false, canPress: true, askHides: false, sending: false, sentAt: 1234, hasDraft: false, hasUpload: false }),
  { inComposer: true, inHeader: false, escStops: false },
)
assert.deepEqual(
  resolveComposerStopPlacement({ pi: false, canPress: true, askHides: true, sending: false, sentAt: 0, hasDraft: false, hasUpload: false }),
  { inComposer: false, inHeader: true, escStops: false },
)
assert.deepEqual(
  resolveComposerStopPlacement({ pi: false, canPress: false, askHides: false, sending: false, sentAt: 0, hasDraft: true, hasUpload: false }),
  { inComposer: false, inHeader: false, escStops: false },
)
assert.deepEqual(
  resolveComposerStopPlacement({ pi: true, canPress: true, askHides: false, sending: false, sentAt: 0, hasDraft: false, hasUpload: false }),
  { inComposer: false, inHeader: false, escStops: false },
)

// Composer Stop inherits interruptDisabled and stopNote (aria-label + title) from the removed status-bar Stop button.
assert.deepEqual(
  resolveComposerStopAttrs({ interruptDisabled: false, stopNote: undefined, stopLabel: 'Stop', showEscHint: true }),
  { disabled: false, ariaLabel: 'Stop', title: 'Stop (Esc)' },
)
assert.deepEqual(
  resolveComposerStopAttrs({ interruptDisabled: false, stopNote: undefined, stopLabel: '停止', showEscHint: false }),
  { disabled: false, ariaLabel: '停止', title: '停止' },
)
assert.deepEqual(
  resolveComposerStopAttrs({ interruptDisabled: true, stopNote: 'Sending stop…', stopLabel: 'Stop', showEscHint: true }),
  { disabled: true, ariaLabel: 'Sending stop…', title: 'Sending stop…' },
)
assert.deepEqual(
  resolveComposerStopAttrs({
    interruptDisabled: false,
    stopNote: 'That pane is no longer running this agent, so nothing was sent.',
    stopLabel: 'Stop',
    showEscHint: true,
  }),
  {
    disabled: false,
    ariaLabel: 'That pane is no longer running this agent, so nothing was sent.',
    title: 'That pane is no longer running this agent, so nothing was sent.',
  },
)

// Semantic labels distinguish Claude interrupt-and-send from Antigravity/Codex steer-this-turn (019).
assert.match(i18nSrc, /'convo\.claudeSendNow': '打断并发送'/)
assert.match(i18nSrc, /'convo\.claudeSendNow': 'Interrupt and send'/)
assert.match(i18nSrc, /'convo\.agySendNow': '插入本轮'/)
assert.match(i18nSrc, /'convo\.agySendNow': 'Steer this turn'/)
assert.match(i18nSrc, /'convo\.sendNow': '打断并发送'/)
assert.match(i18nSrc, /'convo\.sendNow': 'Interrupt and send'/)

console.log('composer send tip tests: all passed')
