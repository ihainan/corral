import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const srcPath = fileURLToPath(new URL('../src/terminal/composerSendTip.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const mod = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
const {
  resolveComposerSendTips,
  formatComposerSendTip,
  resolveComposerStopAttrs,
  resolveComposerStopPlacement,
  COMPOSER_MODE_SWITCH_GUARD_MS,
  shouldIgnoreComposerClick,
  SEND_TIP_LONG_PRESS_MS,
  SEND_TIP_MOVE_PX,
  touchPressDown,
  touchPressMove,
  touchPressLongFire,
  touchPressCancel,
  touchPressUp,
  touchPressConsumeClick,
  touchPressExpireSuppress,
  computeComposerTipBottomPx,
} = mod

// 0. Dead exports from the removed separate alt button and touch tooltip bubble are deleted.
assert.equal('SEND_NOW_LABEL_MIN_W' in mod, false, 'SEND_NOW_LABEL_MIN_W must be removed')
assert.equal('shouldShowSendNowLabel' in mod, false, 'shouldShowSendNowLabel must be removed')
assert.equal('SEND_TIP_AUTO_DISMISS_MS' in mod, false, 'SEND_TIP_AUTO_DISMISS_MS must be removed')
assert.ok(SEND_TIP_LONG_PRESS_MS >= 300 && SEND_TIP_LONG_PRESS_MS <= 600)
assert.equal(SEND_TIP_MOVE_PX, 10)
assert.equal(COMPOSER_MODE_SWITCH_GUARD_MS, 250)

// 1. Claude Code working + draft on desktop (keyboard present)
const claudeWorking = resolveComposerSendTips({
  agent: 'claude',
  working: true,
  hasDraft: true,
  canShowAlt: true,
  showShortcut: true,
  sendKey: 'Enter',
  sendNowKey: 'Ctrl+Enter',
})
assert.equal(claudeWorking.showPrimary, true)
assert.equal(claudeWorking.primaryLabelKey, 'convo.sendQueue')
assert.equal(claudeWorking.primaryShowLabel, false)
assert.equal(claudeWorking.primaryTipKey, 'convo.sendTip.queue')
assert.equal(claudeWorking.primaryShortcut, 'Enter')
assert.deepEqual(claudeWorking.alt, {
  kind: 'sendNow',
  labelKey: 'convo.claudeSendNow',
  shortcut: 'Ctrl+Enter',
})

// 2. Antigravity working + draft on Mac
const agyWorking = resolveComposerSendTips({
  agent: 'agy',
  working: true,
  hasDraft: true,
  canShowAlt: true,
  showShortcut: true,
  sendKey: 'Return',
  sendNowKey: '⌘Return',
})
assert.equal(agyWorking.showPrimary, true)
assert.equal(agyWorking.primaryLabelKey, 'convo.sendQueue')
assert.equal(agyWorking.primaryShowLabel, false)
assert.equal(agyWorking.primaryTipKey, 'convo.sendTip.agyQueue')
assert.equal(agyWorking.primaryShortcut, 'Return')
assert.deepEqual(agyWorking.alt, {
  kind: 'sendNow',
  labelKey: 'convo.agySendNow',
  shortcut: '⌘Return',
})

// 3. Codex working + draft: primary steers, alt queues after turn (no alt shortcut)
const codexWorking = resolveComposerSendTips({
  agent: 'codex',
  working: true,
  hasDraft: true,
  canShowAlt: true,
  showShortcut: true,
  sendKey: 'Enter',
  sendNowKey: 'Ctrl+Enter',
})
assert.equal(codexWorking.showPrimary, true)
assert.equal(codexWorking.primaryLabelKey, 'convo.sendSteer')
assert.equal(codexWorking.primaryShowLabel, true)
assert.equal(codexWorking.primaryTipKey, 'convo.sendTip.codexSteer')
assert.equal(codexWorking.primaryShortcut, 'Enter')
assert.deepEqual(codexWorking.alt, {
  kind: 'queueAfter',
  labelKey: 'convo.queueAfter',
  shortcut: undefined,
})

// 4. Touch devices omit keyboard shortcuts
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

// 5. Desktop hover tooltip formatting: primary action + shortcut, plus alt action + shortcut when available
{
  const zhMap = {
    'convo.sendTip.queue': '排队：等这一步结束后送达',
    'convo.sendTip.agyQueue': '排队：等这一轮结束后发送',
    'convo.sendTip.codexSteer': '插入本轮：直接插入正在进行的这一轮',
    'convo.sendTip.send': '发送',
    'convo.claudeSendNow': '打断并发送',
    'convo.agySendNow': '插入本轮',
    'convo.queueAfter': '这一轮之后发',
    'convo.sendTip.keyWrap': '（{key}）',
  }
  const tZh = (k, p) => {
    const raw = zhMap[k] ?? k
    return p?.key ? raw.replace('{key}', p.key) : raw
  }
  assert.equal(
    formatComposerSendTip(claudeWorking, tZh),
    '排队：等这一步结束后送达（Enter） · 打断并发送（Ctrl+Enter）',
  )
  assert.equal(
    formatComposerSendTip(agyWorking, tZh),
    '排队：等这一轮结束后发送（Return） · 插入本轮（⌘Return）',
  )
  assert.equal(
    formatComposerSendTip(codexWorking, tZh),
    '插入本轮：直接插入正在进行的这一轮（Enter）',
  )
  assert.equal(
    formatComposerSendTip(touchClaude, tZh),
    '排队：等这一步结束后送达',
  )
  const idlePlan = resolveComposerSendTips({
    agent: 'claude',
    working: false,
    hasDraft: true,
    canShowAlt: true,
    showShortcut: true,
    sendKey: 'Return',
    sendNowKey: '⌘Return',
  })
  assert.equal(formatComposerSendTip(idlePlan, tZh), '发送（Return）')
}

// 6. Single-button visibility rule across all agents:
//    - Idle: primary Send shown, Stop hidden.
//    - Working + empty (no draft, no upload): Stop shown, primary hidden.
//    - Working + draft or upload: primary shown, Stop hidden.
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
  assert.equal(workingEmpty.alt, null, `${agent}: working + empty input must hide alt action`)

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
  assert.equal(workingUpload.alt, null, `${agent}: working + upload only has no alt action`)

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
  assert.equal(idleEmpty.alt, null)
}

// 7. Stop placement: mutually exclusive with primary button in composer; always in header ⋮ menu while working!
assert.deepEqual(
  resolveComposerStopPlacement({ pi: false, canPress: true, askHides: false, sending: false, sentAt: 0, hasDraft: false, hasUpload: false }),
  { inComposer: true, inHeader: false, inHeaderMenu: true, escStops: true },
)
assert.deepEqual(
  resolveComposerStopPlacement({ pi: false, canPress: true, askHides: false, sending: false, sentAt: 0, hasDraft: true, hasUpload: false }),
  { inComposer: false, inHeader: false, inHeaderMenu: true, escStops: false },
)
assert.deepEqual(
  resolveComposerStopPlacement({ pi: false, canPress: true, askHides: false, sending: false, sentAt: 0, hasDraft: false, hasUpload: true }),
  { inComposer: false, inHeader: false, inHeaderMenu: true, escStops: false },
)
assert.deepEqual(
  resolveComposerStopPlacement({ pi: false, canPress: true, askHides: false, sending: false, sentAt: 1234, hasDraft: false, hasUpload: false }),
  { inComposer: true, inHeader: false, inHeaderMenu: true, escStops: false },
)
assert.deepEqual(
  resolveComposerStopPlacement({ pi: false, canPress: true, askHides: true, sending: false, sentAt: 0, hasDraft: false, hasUpload: false }),
  { inComposer: false, inHeader: true, inHeaderMenu: true, escStops: false },
)
assert.deepEqual(
  resolveComposerStopPlacement({ pi: false, canPress: false, askHides: false, sending: false, sentAt: 0, hasDraft: true, hasUpload: false }),
  { inComposer: false, inHeader: false, inHeaderMenu: false, escStops: false },
)
assert.deepEqual(
  resolveComposerStopPlacement({ pi: true, canPress: true, askHides: false, sending: false, sentAt: 0, hasDraft: false, hasUpload: false }),
  { inComposer: false, inHeader: false, inHeaderMenu: false, escStops: false },
)

// 8. Mode-switch 250ms accidental-click guard: ignores pointer clicks within 250ms, never blocks keyboard
{
  const t0 = 10_000
  assert.equal(shouldIgnoreComposerClick({ isPointer: true, switchedAt: 0, now: t0 }), false)
  assert.equal(shouldIgnoreComposerClick({ isPointer: true, switchedAt: t0, now: t0 }), true)
  assert.equal(shouldIgnoreComposerClick({ isPointer: true, switchedAt: t0, now: t0 + 100 }), true)
  assert.equal(shouldIgnoreComposerClick({ isPointer: true, switchedAt: t0, now: t0 + 249 }), true)
  assert.equal(shouldIgnoreComposerClick({ isPointer: true, switchedAt: t0, now: t0 + 250 }), false)
  assert.equal(shouldIgnoreComposerClick({ isPointer: true, switchedAt: t0, now: t0 + 500 }), false)
  // Keyboard activation is NEVER blocked, even at 0ms
  assert.equal(shouldIgnoreComposerClick({ isPointer: false, switchedAt: t0, now: t0 }), false)
  assert.equal(shouldIgnoreComposerClick({ isPointer: false, switchedAt: t0, now: t0 + 50 }), false)
}

// 9. Touch press guard: short tap sends; long press opens menu & swallows click;
//    drift (>10px) and pointercancel cancel pending long-press AND swallow click.
{
  // Short tap with small jitter (<=10px) -> allowed
  let st = touchPressDown(100, 100)
  const mv = touchPressMove(st, 104, 103)
  assert.equal(mv.cancelledTimer, false)
  st = mv.state
  const up = touchPressUp(st)
  assert.equal(up.scheduleSuppressReset, false)
  const clk = touchPressConsumeClick(up.state)
  assert.equal(clk.allow, true)
}
{
  // Long press held steady -> opens menu, swallows trailing click on release
  let st = touchPressDown(100, 100)
  const fired = touchPressLongFire(st)
  assert.equal(fired.opened, true)
  st = fired.state
  const up = touchPressUp(st)
  assert.equal(up.scheduleSuppressReset, true)
  const clk = touchPressConsumeClick(up.state)
  assert.equal(clk.allow, false)
  // Next intentional short tap works
  const next = touchPressUp(touchPressDown(100, 100))
  assert.equal(touchPressConsumeClick(next.state).allow, true)
}
{
  // Finger drifts 11px before long-press fires -> cancels timer AND swallows click on release
  let st = touchPressDown(100, 100)
  const mv = touchPressMove(st, 111, 100)
  assert.equal(mv.cancelledTimer, true)
  st = mv.state
  assert.equal(touchPressLongFire(st).opened, false)
  const up = touchPressUp(st)
  assert.equal(up.scheduleSuppressReset, true)
  assert.equal(touchPressConsumeClick(up.state).allow, false)
}
{
  // Finger drifts off button and no synthetic click arrives -> expireSuppress clears suppression
  let st = touchPressDown(100, 100)
  st = touchPressMove(st, 130, 100).state
  st = touchPressUp(st).state
  st = touchPressExpireSuppress(st)
  assert.equal(touchPressConsumeClick(st).allow, true)
}
{
  // pointercancel before or after long-press -> swallows trailing click
  const c1 = touchPressCancel(touchPressDown(100, 100))
  assert.equal(touchPressConsumeClick(c1.state).allow, false)
  const fired = touchPressLongFire(touchPressDown(100, 100))
  const c2 = touchPressCancel(fired.state)
  assert.equal(touchPressConsumeClick(c2.state).allow, false)
}

// 10. Desktop hover/focus tooltip placement
{
  assert.equal(computeComposerTipBottomPx({ bottom: 800, height: 32 }, { top: 700 }, 'hover'), 108)
  assert.equal(computeComposerTipBottomPx({ bottom: 800, height: 32 }, { top: 500 }, 'hover'), 40)
  assert.equal(computeComposerTipBottomPx({ bottom: 800, height: 32 }, null, 'focus'), 40)
}

// 11. Composer Stop attrs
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

// 12. UI/CSS/i18n wiring contracts: single primary button, no standalone .is-alt button,
//     secondary actions in MenuLayer, header ⋮ menu has Stop while working, dead CSS/i18n removed.
const chatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
assert.doesNotMatch(chatSrc, /\bZap\b/, 'AgentsChat.tsx must not use Zap lightning icon')
assert.doesNotMatch(chatSrc, /composer-send is-alt/, 'AgentsChat.tsx must not render a separate .is-alt composer button')
assert.doesNotMatch(chatSrc, /composer-send-label-short/, 'AgentsChat.tsx must not render dead short alt labels')
assert.match(chatSrc, /CornerRightUp/)
assert.match(chatSrc, /ComposerActionBtn/)
assert.match(chatSrc, /formatComposerSendTip/)
assert.match(chatSrc, /stopPlacement\.inHeaderMenu/, 'AgentsChat header ⋮ menu must expose Stop via stopPlacement.inHeaderMenu')
assert.match(
  chatSrc,
  /<ComposerModelSlot[^>]*\/>\s*<MicButton[^>]*\/>\s*<div className="spacer" \/>/,
  'Mode/Model slot and MicButton must sit before the spacer so label width changes never shift them',
)

const btnSrc = readFileSync(fileURLToPath(new URL('../src/terminal/ComposerActionBtn.tsx', import.meta.url)), 'utf8')
assert.match(btnSrc, /MenuLayer/, 'ComposerActionBtn must reuse existing MenuLayer component')
assert.match(btnSrc, /wrap\.contains\(document\.activeElement\)/, 'ComposerActionBtn must rescue focus when unmounting while focused')
assert.doesNotMatch(btnSrc, /\btitle=/, 'ComposerActionBtn must not use native title attribute')
assert.doesNotMatch(btnSrc, /is-touch/, 'ComposerActionBtn must not pop a touch tooltip bubble')
assert.match(btnSrc, /role="tooltip"/)
assert.match(btnSrc, /aria-describedby/)
assert.match(btnSrc, /aria-haspopup/)
assert.match(btnSrc, /ContextMenu/)
assert.match(btnSrc, /F10/)
assert.match(btnSrc, /shouldIgnoreComposerClick/)
assert.match(btnSrc, /touchPressMove/)

const termCss = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')
assert.match(termCss, /\.composer-send\.is-labeled/)
assert.doesNotMatch(termCss, /\.composer-send\.is-alt/, 'terminal.css must remove dead .composer-send.is-alt styles')
assert.doesNotMatch(termCss, /\.composer-send-label-short/, 'terminal.css must remove dead .composer-send-label-short styles')
assert.doesNotMatch(termCss, /\.composer-send-label-full/, 'terminal.css must remove dead .composer-send-label-full styles')
assert.match(termCss, /\.composer-tip\s*\{/)

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
for (const key of [
  'convo.sendTip.queue',
  'convo.sendTip.agyQueue',
  'convo.sendTip.codexSteer',
  'convo.sendTip.send',
  'convo.sendTip.keyWrap',
  'convo.sendMenu',
]) {
  const hits = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g'))
  assert.equal(hits?.length, 2, `expected zh and en entries for ${key}`)
}
for (const deadKey of [
  'convo.queueAfterShort',
  'convo.queueAfterHint',
  'convo.agySendNowShort',
  'convo.agySendNowHint',
  'convo.claudeSendNowShort',
  'convo.claudeSendNowHint',
  'convo.sendTip.claudeNow',
  'convo.sendTip.agyNow',
  'convo.sendTip.codexQueueAfter',
]) {
  assert.doesNotMatch(i18nSrc, new RegExp(`'${deadKey.replace(/\./g, '\\.')}':`), `dead i18n key ${deadKey} must be removed`)
}

// Semantic labels distinguish Claude interrupt-and-send from Antigravity/Codex steer-this-turn.
assert.match(i18nSrc, /'convo\.claudeSendNow': '打断并发送'/)
assert.match(i18nSrc, /'convo\.claudeSendNow': 'Interrupt and send'/)
assert.match(i18nSrc, /'convo\.agySendNow': '插入本轮'/)
assert.match(i18nSrc, /'convo\.agySendNow': 'Steer this turn'/)
assert.match(i18nSrc, /'convo\.sendNow': '打断并发送'/)
assert.match(i18nSrc, /'convo\.sendNow': 'Interrupt and send'/)

console.log('composer send tip tests: all passed')
