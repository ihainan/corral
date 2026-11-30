import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

const srcPath = fileURLToPath(new URL('../src/terminal/modelChipPolicy.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const { canSwitchModel, canSwitchEffort, isOpenCodeModelPendingSession, shouldShowRuns, modelChipView, canMarkModelAsCurrent } = await import(
  `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
)

// 1. New/unmessaged sessions (bound, idle/done, no meta.model yet):
// - Claude Code, Codex, Antigravity can switch models before the first message.
// - OpenCode creates its session record only on the first message, so switching
//   requires convoStatus === 'ready'; before that it shows the locked default chip.
// - Devin is read-only in chat mode.
for (const tc of [
  { name: 'opencode-no_log', notClaude: true, codex: false, agy: false, opencode: true, convoStatus: 'none', want: false },
  { name: 'opencode-ready', notClaude: true, codex: false, agy: false, opencode: true, convoStatus: 'ready', want: true },
  { name: 'claude-no_log', notClaude: false, codex: false, agy: false, opencode: false, convoStatus: 'none', want: true },
  { name: 'codex-no_log', notClaude: true, codex: true, agy: false, opencode: false, convoStatus: 'none', want: true },
  { name: 'agy-no_log', notClaude: true, codex: false, agy: true, opencode: false, convoStatus: 'none', want: true },
  { name: 'devin', notClaude: true, codex: false, agy: false, opencode: false, convoStatus: 'none', want: false },
]) {
  assert.equal(
    canSwitchModel({ bound: true, notClaude: tc.notClaude, codex: tc.codex, agy: tc.agy, opencode: tc.opencode, convoStatus: tc.convoStatus, agentStatus: 'idle', other: false }),
    tc.want,
    `${tc.name} idle`,
  )
  assert.equal(
    canSwitchModel({ bound: true, notClaude: tc.notClaude, codex: tc.codex, agy: tc.agy, opencode: tc.opencode, convoStatus: tc.convoStatus, agentStatus: 'done', other: false }),
    tc.want,
    `${tc.name} done`,
  )
}

// 1b. OpenCode pre-session pending detection.
assert.equal(isOpenCodeModelPendingSession({ bound: true, opencode: true, convoStatus: 'none', reason: 'no_log', other: false }), true)
assert.equal(isOpenCodeModelPendingSession({ bound: true, opencode: true, convoStatus: 'ready', reason: undefined, other: false }), false)
assert.equal(isOpenCodeModelPendingSession({ bound: true, opencode: false, convoStatus: 'none', reason: 'no_log', other: false }), false)
assert.equal(isOpenCodeModelPendingSession({ bound: true, opencode: true, convoStatus: 'none', reason: 'no_log', other: true }), false)

// 2. Working, blocked, unbound, or other-owned panes cannot switch models.
assert.equal(canSwitchModel({ bound: true, notClaude: true, codex: false, agy: false, opencode: true, convoStatus: 'ready', agentStatus: 'working' }), false)
assert.equal(canSwitchModel({ bound: true, notClaude: true, codex: false, agy: false, opencode: true, convoStatus: 'ready', agentStatus: 'blocked' }), false)
assert.equal(canSwitchModel({ bound: false, notClaude: true, codex: false, agy: false, opencode: true, convoStatus: 'ready', agentStatus: 'idle' }), false)
assert.equal(canSwitchModel({ bound: true, notClaude: true, codex: false, agy: false, opencode: true, convoStatus: 'ready', agentStatus: 'idle', other: true }), false)

// 3. Effort switching: OpenCode requires ready session; Antigravity works on fresh sessions too.
assert.equal(canSwitchEffort({ bound: true, notClaude: true, agy: false, opencode: true, convoStatus: 'none', agentStatus: 'idle' }), false)
assert.equal(canSwitchEffort({ bound: true, notClaude: true, agy: false, opencode: true, convoStatus: 'ready', agentStatus: 'idle' }), true)
assert.equal(canSwitchEffort({ bound: true, notClaude: true, agy: true, opencode: false, convoStatus: 'none', agentStatus: 'idle' }), true)
assert.equal(canSwitchEffort({ bound: true, notClaude: false, agy: false, opencode: false, metaEffort: undefined, agentStatus: 'idle' }), false)
assert.equal(canSwitchEffort({ bound: true, notClaude: false, agy: false, opencode: false, metaEffort: 'high', agentStatus: 'idle' }), true)

// 4. shouldShowRuns renders Runs on both ready sessions and fresh no_log sessions with a model switch or default model.
assert.equal(shouldShowRuns({ status: 'ready', hasMeta: true, hasModelSwitch: false }), true)
assert.equal(shouldShowRuns({ status: 'none', reason: 'no_log', hasMeta: false, hasModelSwitch: true }), true)
assert.equal(shouldShowRuns({ status: 'none', reason: 'no_log', hasMeta: true, metaModel: 'opencode-go/deepseek-v4-pro', hasModelSwitch: false }), true)
assert.equal(shouldShowRuns({ status: 'none', reason: 'no_log', hasMeta: false, hasModelSwitch: false }), false)
assert.equal(shouldShowRuns({ status: 'none', reason: 'no_agent', hasMeta: false, hasModelSwitch: true }), false)

// 5. modelChipView across sources 1..4:
// - Source 4 (no model found) -> "Default model" label + top explanation note in picker.
assert.deepEqual(modelChipView({ metaModel: undefined, modelNow: undefined, hasModelSwitch: true }), {
  visible: true,
  clickable: true,
  locked: false,
  model: undefined,
  useDefaultLabel: true,
  isDefaultGuess: false,
  showDefaultExplain: true,
})
// - Source 1 (screen) and Source 2 (cmdline) -> confirmed model, NO "(default)" suffix, NO explanation.
assert.deepEqual(modelChipView({ metaModel: 'Opus 5.5', metaModelSource: 'screen', modelNow: undefined, hasModelSwitch: true }), {
  visible: true,
  clickable: true,
  locked: false,
  model: 'Opus 5.5',
  useDefaultLabel: false,
  isDefaultGuess: false,
  showDefaultExplain: false,
})
assert.deepEqual(modelChipView({ metaModel: 'gpt-6.1-sol', metaModelSource: 'cmdline', modelNow: undefined, hasModelSwitch: true }), {
  visible: true,
  clickable: true,
  locked: false,
  model: 'gpt-6.1-sol',
  useDefaultLabel: false,
  isDefaultGuess: false,
  showDefaultExplain: false,
})
// - Source 3 (config) -> speculative default, shows "(default)" suffix.
assert.deepEqual(modelChipView({ metaModel: 'claude-sonnet-5-5', metaModelSource: 'config', modelNow: undefined, hasModelSwitch: true }), {
  visible: true,
  clickable: true,
  locked: false,
  model: 'claude-sonnet-5-5',
  useDefaultLabel: false,
  isDefaultGuess: true,
  showDefaultExplain: false,
})
// - After user explicitly picks a model before sending first message -> modelNow supersedes config guess.
assert.deepEqual(modelChipView({ metaModel: 'gpt-6-sol', metaModelSource: 'config', modelNow: 'gpt-6-mini', hasModelSwitch: true }), {
  visible: true,
  clickable: true,
  locked: false,
  model: 'gpt-6-mini',
  useDefaultLabel: false,
  isDefaultGuess: false,
  showDefaultExplain: false,
})
// - Fresh OpenCode session before first message (locked note, with or without config default).
assert.deepEqual(modelChipView({ metaModel: 'opencode-go/deepseek-v4-pro', metaModelSource: 'config', modelNow: undefined, hasModelSwitch: false, hasLockedNote: true }), {
  visible: true,
  clickable: true,
  locked: true,
  model: 'opencode-go/deepseek-v4-pro',
  useDefaultLabel: false,
  isDefaultGuess: true,
  showDefaultExplain: false,
})
assert.deepEqual(modelChipView({ metaModel: undefined, modelNow: undefined, hasModelSwitch: false, hasLockedNote: true }), {
  visible: true,
  clickable: true,
  locked: true,
  model: undefined,
  useDefaultLabel: true,
  isDefaultGuess: false,
  showDefaultExplain: false,
})
// - Read-only view (e.g. Devin) with no model -> hidden.
assert.deepEqual(modelChipView({ metaModel: undefined, modelNow: undefined, hasModelSwitch: false }), {
  visible: false,
  clickable: false,
  locked: false,
  model: undefined,
  useDefaultLabel: false,
  isDefaultGuess: false,
  showDefaultExplain: false,
})

// 6. canMarkModelAsCurrent distinguishes confirmed sources (log/screen/cmdline)
//    from speculative config defaults ("config") and unknown models.
assert.equal(canMarkModelAsCurrent(undefined), false)
assert.equal(canMarkModelAsCurrent(''), false)
assert.equal(canMarkModelAsCurrent('claude-opus-5-5'), true)
assert.equal(canMarkModelAsCurrent('claude-opus-5-5', 'log'), true)
assert.equal(canMarkModelAsCurrent('Opus 5.5', 'screen'), true)
assert.equal(canMarkModelAsCurrent('gpt-6.1-sol', 'cmdline'), true)
assert.equal(canMarkModelAsCurrent('claude-opus-5-5', 'config'), false)

// 7. Verify UI wiring: "(default)" suffix is non-shrinking sibling, and Source 4
//    explanation sits at the top of the opened model list (above search/rows).
const convoTsx = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
const i18nTs = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const termCss = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')

assert.match(i18nTs, /'convo\.modelDefaultSuffix':\s*'（默认）'/)
assert.match(i18nTs, /'convo\.defaultModelExplain':\s*'由账号或配置决定，发第一条消息后显示实际模型'/)
assert.match(convoTsx, /canMarkModelAsCurrent\(shownModel,\s*shownModelSource\)/)
assert.match(convoTsx, /chipView\.isDefaultGuess && <span className="convo-runs-model-default">\{t\('convo\.modelDefaultSuffix'\)\}<\/span>/)

const explainPos = convoTsx.indexOf("chipView.showDefaultExplain && <p className=\"convo-runs-note convo-models-default-note\">{t('convo.defaultModelExplain')}</p>")
const searchPos = convoTsx.indexOf('className="convo-models-search"')
const scrollPos = convoTsx.indexOf('className="convo-models-scroll"')
assert.ok(explainPos > 0, 'defaultModelExplain note must be rendered in model popover')
assert.ok(searchPos > explainPos && scrollPos > explainPos, 'defaultModelExplain note must sit at the top of the model list')

assert.match(termCss, /\.convo-runs-model-default\s*\{[^}]*flex:\s*none/)
assert.match(termCss, /@container convo-dock \(min-width:\s*560px\)\s*\{\s*\.convo-runs-model\s*\{\s*max-width:\s*none/)

console.log('model chip policy tests: ok')
