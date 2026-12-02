import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

const srcPath = fileURLToPath(new URL('../src/terminal/composerSendTip.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const {
  resolveComposerSendTips,
  shouldShowSendNowLabel,
  SEND_NOW_LABEL_MIN_W,
  SEND_TIP_LONG_PRESS_MS,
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
assert.equal(claudeWorking.primaryTipKey, 'convo.sendTip.queue')
assert.equal(claudeWorking.primaryShortcut, 'Enter')
assert.deepEqual(claudeWorking.alt, {
  kind: 'sendNow',
  labelKey: 'convo.claudeSendNow',
  tipKey: 'convo.sendTip.claudeNow',
  shortcut: 'Ctrl+Enter',
  showTextOnWide: true,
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
assert.equal(agyWorking.primaryTipKey, 'convo.sendTip.queue')
assert.equal(agyWorking.primaryShortcut, 'Return')
assert.deepEqual(agyWorking.alt, {
  kind: 'sendNow',
  labelKey: 'convo.agySendNow',
  tipKey: 'convo.sendTip.agyNow',
  shortcut: '⌘Return',
  showTextOnWide: true,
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
assert.equal(codexWorking.primaryTipKey, 'convo.sendTip.codexSteer')
assert.equal(codexWorking.primaryShortcut, 'Enter')
assert.deepEqual(codexWorking.alt, {
  kind: 'queueAfter',
  labelKey: 'convo.queueAfter',
  tipKey: 'convo.sendTip.codexQueueAfter',
  shortcut: undefined,
  showTextOnWide: false,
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

// 6. Empty draft or idle state hides alt button; idle primary uses normal send tip
const claudeNoDraft = resolveComposerSendTips({
  agent: 'claude',
  working: true,
  hasDraft: false,
  canShowAlt: true,
  showShortcut: true,
  sendKey: 'Enter',
  sendNowKey: 'Ctrl+Enter',
})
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
assert.equal(claudeIdle.alt, null)
assert.equal(claudeIdle.primaryTipKey, 'convo.sendTip.send')

// 7. UI/CSS/i18n contracts: no Zap lightning icon, no native title on ComposerActionBtn
const chatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
assert.doesNotMatch(chatSrc, /\bZap\b/, 'AgentsChat.tsx must not use Zap lightning icon')
assert.match(chatSrc, /CornerRightUp/)
assert.match(chatSrc, /ComposerActionBtn/)

const btnSrc = readFileSync(fileURLToPath(new URL('../src/terminal/ComposerActionBtn.tsx', import.meta.url)), 'utf8')
assert.doesNotMatch(btnSrc, /\btitle=/, 'ComposerActionBtn must not use native title attribute')
assert.match(btnSrc, /role="tooltip"/)
assert.match(btnSrc, /aria-describedby/)

const termCss = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')
assert.match(termCss, /\.composer-send\.is-alt\.is-labeled/)
assert.match(termCss, /@media \(max-width: 899\.98px\)[\s\S]*\.composer-send-label\s*\{\s*display:\s*none;\s*\}/)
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

console.log('composer send tip tests: all passed')
