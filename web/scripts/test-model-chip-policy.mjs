import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const srcPath = fileURLToPath(new URL('../src/terminal/modelChipPolicy.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const { canSwitchModel, canSwitchEffort, isOpenCodeModelPendingSession, shouldShowRuns, modelChipView, canMarkModelAsCurrent } = await import(
  `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
)

// 1. New/unmessaged sessions (bound, idle/done, no meta.model yet):
// - All five agents (Claude Code, Codex, OpenCode, Antigravity, Devin) can switch
//   models before the first message (OpenCode uses its TUI /models picker).
for (const tc of [
  { name: 'opencode-no_log', notClaude: true, codex: false, agy: false, opencode: true, devin: false, convoStatus: 'none', want: true },
  { name: 'opencode-ready', notClaude: true, codex: false, agy: false, opencode: true, devin: false, convoStatus: 'ready', want: true },
  { name: 'claude-no_log', notClaude: false, codex: false, agy: false, opencode: false, devin: false, convoStatus: 'none', want: true },
  { name: 'codex-no_log', notClaude: true, codex: true, agy: false, opencode: false, devin: false, convoStatus: 'none', want: true },
  { name: 'agy-no_log', notClaude: true, codex: false, agy: true, opencode: false, devin: false, convoStatus: 'none', want: true },
  { name: 'devin-no_log', notClaude: true, codex: false, agy: false, opencode: false, devin: true, convoStatus: 'none', want: true },
  { name: 'devin-ready', notClaude: true, codex: false, agy: false, opencode: false, devin: true, convoStatus: 'ready', want: true },
]) {
  assert.equal(
    canSwitchModel({ bound: true, notClaude: tc.notClaude, codex: tc.codex, agy: tc.agy, opencode: tc.opencode, devin: tc.devin, convoStatus: tc.convoStatus, agentStatus: 'idle', other: false }),
    tc.want,
    `${tc.name} idle`,
  )
  assert.equal(
    canSwitchModel({ bound: true, notClaude: tc.notClaude, codex: tc.codex, agy: tc.agy, opencode: tc.opencode, devin: tc.devin, convoStatus: tc.convoStatus, agentStatus: 'done', other: false }),
    tc.want,
    `${tc.name} done`,
  )
}

// 1b. OpenCode pre-session no longer locks the model chip (switches via TUI /models).
assert.equal(isOpenCodeModelPendingSession({ bound: true, opencode: true, convoStatus: 'none', reason: 'no_log', other: false }), false)
assert.equal(isOpenCodeModelPendingSession({ bound: true, opencode: true, convoStatus: 'ready', reason: undefined, other: false }), false)

// 2. Working, blocked, unbound, or other-owned panes cannot switch models.
assert.equal(canSwitchModel({ bound: true, notClaude: true, codex: false, agy: false, opencode: true, convoStatus: 'ready', agentStatus: 'working' }), false)
assert.equal(canSwitchModel({ bound: true, notClaude: true, codex: false, agy: false, opencode: true, convoStatus: 'ready', agentStatus: 'blocked' }), false)
assert.equal(canSwitchModel({ bound: false, notClaude: true, codex: false, agy: false, opencode: true, convoStatus: 'ready', agentStatus: 'idle' }), false)
assert.equal(canSwitchModel({ bound: true, notClaude: true, codex: false, agy: false, opencode: true, convoStatus: 'ready', agentStatus: 'idle', other: true }), false)

// 3. Effort switching: OpenCode, Antigravity & Devin all work on fresh sessions too.
assert.equal(canSwitchEffort({ bound: true, notClaude: true, agy: false, opencode: true, convoStatus: 'none', agentStatus: 'idle' }), true)
assert.equal(canSwitchEffort({ bound: true, notClaude: true, agy: false, opencode: true, convoStatus: 'ready', agentStatus: 'idle' }), true)
assert.equal(canSwitchEffort({ bound: true, notClaude: true, agy: false, opencode: false, devin: true, convoStatus: 'none', agentStatus: 'idle' }), true)
assert.equal(canSwitchEffort({ bound: true, notClaude: true, agy: false, opencode: false, devin: true, convoStatus: 'ready', agentStatus: 'idle' }), true)
assert.equal(canSwitchEffort({ bound: true, notClaude: true, agy: false, opencode: false, devin: true, convoStatus: 'ready', agentStatus: 'working' }), false)
assert.equal(canSwitchEffort({ bound: true, notClaude: true, agy: true, opencode: false, convoStatus: 'none', agentStatus: 'idle' }), true)
assert.equal(canSwitchEffort({ bound: true, notClaude: false, agy: false, opencode: false, metaEffort: undefined, agentStatus: 'idle' }), false)
assert.equal(canSwitchEffort({ bound: true, notClaude: false, agy: false, opencode: false, metaEffort: 'high', agentStatus: 'idle' }), true)

// 4. shouldShowRuns renders Runs on both ready sessions (even empty DB rows with no meta yet) and fresh no_log sessions.
assert.equal(shouldShowRuns({ status: 'ready', hasMeta: true, hasModelSwitch: false }), true)
assert.equal(shouldShowRuns({ status: 'ready', hasMeta: false, hasModelSwitch: true }), true)
assert.equal(shouldShowRuns({ status: 'ready', hasMeta: false, metaModel: 'SWE-2 Flash', hasModelSwitch: false }), true)
assert.equal(shouldShowRuns({ status: 'ready', hasMeta: false, hasModelSwitch: false }), false)
assert.equal(shouldShowRuns({ status: 'none', reason: 'no_log', hasMeta: false, hasModelSwitch: true }), true)
assert.equal(shouldShowRuns({ status: 'none', reason: 'no_log', hasMeta: true, metaModel: 'opencode-go/deepseek-v4-pro', hasModelSwitch: false }), true)
assert.equal(shouldShowRuns({ status: 'none', reason: 'no_log', hasMeta: false, hasModelSwitch: false }), false)
assert.equal(shouldShowRuns({ status: 'none', reason: 'no_agent', hasMeta: false, hasModelSwitch: true }), false)

// 5. modelChipView:
// - Unknown model (no screen/cmdline model found) -> "Default model" label + top explanation note in picker.
assert.deepEqual(modelChipView({ metaModel: undefined, modelNow: undefined, hasModelSwitch: true }), {
  visible: true,
  clickable: true,
  locked: false,
  model: undefined,
  useDefaultLabel: true,
  showDefaultExplain: true,
})
// - Confirmed model (screen / cmdline / log) -> shows model, NO default explanation.
assert.deepEqual(modelChipView({ metaModel: 'Opus 5.5', modelNow: undefined, hasModelSwitch: true }), {
  visible: true,
  clickable: true,
  locked: false,
  model: 'Opus 5.5',
  useDefaultLabel: false,
  showDefaultExplain: false,
})
// - Live picker current model keeps model shown and hides default explanation even if metaModel briefly cleared.
assert.deepEqual(modelChipView({ metaModel: undefined, modelNow: undefined, pickerCurrent: 'Sonnet 5.5', hasModelSwitch: true }), {
  visible: true,
  clickable: true,
  locked: false,
  model: 'Sonnet 5.5',
  useDefaultLabel: false,
  showDefaultExplain: false,
})
// - Explicit user switch overrides metaModel immediately.
assert.deepEqual(modelChipView({ metaModel: 'gpt-6-sol', modelNow: 'gpt-6-mini', hasModelSwitch: true }), {
  visible: true,
  clickable: true,
  locked: false,
  model: 'gpt-6-mini',
  useDefaultLabel: false,
  showDefaultExplain: false,
})
// - Fresh OpenCode session before first message (locked note, with or without default).
assert.deepEqual(modelChipView({ metaModel: 'opencode-go/deepseek-v4-pro', modelNow: undefined, hasModelSwitch: false, hasLockedNote: true }), {
  visible: true,
  clickable: true,
  locked: true,
  model: 'opencode-go/deepseek-v4-pro',
  useDefaultLabel: false,
  showDefaultExplain: false,
})
assert.deepEqual(modelChipView({ metaModel: undefined, modelNow: undefined, hasModelSwitch: false, hasLockedNote: true }), {
  visible: true,
  clickable: true,
  locked: true,
  model: undefined,
  useDefaultLabel: true,
  showDefaultExplain: false,
})
// - Read-only view (e.g. Devin) with no model -> hidden.
assert.deepEqual(modelChipView({ metaModel: undefined, modelNow: undefined, hasModelSwitch: false }), {
  visible: false,
  clickable: false,
  locked: false,
  model: undefined,
  useDefaultLabel: false,
  showDefaultExplain: false,
})

// 6. canMarkModelAsCurrent marks confirmed sources (log/screen/cmdline) and never unknown models.
assert.equal(canMarkModelAsCurrent(undefined), false)
assert.equal(canMarkModelAsCurrent(''), false)
assert.equal(canMarkModelAsCurrent('claude-opus-5-5'), true)
assert.equal(canMarkModelAsCurrent('claude-opus-5-5', 'log'), true)
assert.equal(canMarkModelAsCurrent('Opus 5.5', 'screen'), true)
assert.equal(canMarkModelAsCurrent('gpt-6.1-sol', 'cmdline'), true)

// 7. Verify UI wiring: default explanation sits at the top of the opened model
//    list (above search/rows), no "(default)" suffix remains, and tablet/desktop
//    widths show full model names.
const convoTsx = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
const i18nTs = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const termCss = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')

assert.match(i18nTs, /'convo\.defaultModelExplain':\s*'由账户或配置决定，发第一条消息后显示实际模型'/)
assert.doesNotMatch(i18nTs, /convo\.modelDefaultSuffix/)
assert.doesNotMatch(convoTsx, /convo\.modelDefaultSuffix/)
assert.match(convoTsx, /canMarkModelAsCurrent\(shownModel,\s*shownModelSource\)/)

const explainPos = convoTsx.indexOf("chipView.showDefaultExplain && <p className=\"convo-runs-note convo-models-default-note\">{t('convo.defaultModelExplain')}</p>")
const searchPos = convoTsx.indexOf('className="convo-models-search"')
const scrollPos = convoTsx.indexOf('className="convo-models-scroll"')
assert.ok(explainPos > 0, 'defaultModelExplain note must be rendered in model popover')
assert.ok(searchPos > explainPos && scrollPos > explainPos, 'defaultModelExplain note must sit at the top of the model list')
assert.match(termCss, /@container convo-dock \(min-width:\s*560px\)\s*\{\s*\.convo-runs-model\s*\{\s*max-width:\s*none/)
// 8. Verify session-only copy for ev.saved (never claims saved as default), empty ready-state UI, and inline model switch error banner.
assert.match(convoTsx, /ev\.session \|\| ev\.saved \? 'convo\.model\.setSession'/)
assert.match(convoTsx, /else if \(list\.length === 0 && !convo\.older && pending\.length === 0\)/)
assert.match(convoTsx, /className="convo-model-err-banner"/)

// 9. Regression guards:
// - Live explicitModel (meta.model / model.now) takes priority over stale 60s-cached picker `o.current`.
const agentsChatTsx = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
const sendTs = readFileSync(fileURLToPath(new URL('../src/terminal/conversationSend.ts', import.meta.url)), 'utf8') // refusal wording lives in the shared send path
assert.match(convoTsx, /const explicitModel = model\?\.now \|\| meta\.model/)
assert.match(convoTsx, /const pickerCurrent = !explicitModel && model\?\.fresh \? model\.list\?\.find\(\(x\) => x\.current\)\?\.label : undefined/)
assert.match(convoTsx, /:\s*explicitModel\s*\n\s*\?\s*matchesModelRow\(o, explicitModel\)/)
// - OpenCode hides effort selector for models with no variants and never sends effort when user didn't change it.
assert.match(convoTsx, /const hasPerModelEfforts = !!mode\?\.opencode \|\| !!model\?\.list\?\.some\(\(o\) => o\.efforts\?\.length\)/)
assert.match(convoTsx, /const explicitEffort = stage\.effort && \(!hasPerModelEfforts \|\| mergedEfforts\.includes\(stage\.effort\)\) \? stage\.effort : undefined/)
assert.match(convoTsx, /model\.onPick\(toModel, explicitEffort\)/)
// - Model chip & apply button show OpenCode display name ("Kimi K3") instead of lowercase slug ("kimi-k3").
assert.match(convoTsx, /if \(model\?\.now && model\.displayName\) \{/)
assert.match(convoTsx, /if \(!model\?\.now && meta\.model_name\) \{/)
// - Codex model-only switches rely on live terminal effort (no stale frontend prefer_effort sent),
//   and model list/switch auto-retry on transient 429 busy.
assert.doesNotMatch(agentsChatTsx, /prefer_effort/)
assert.match(agentsChatTsx, /const retryOnBusy = async/)
assert.match(agentsChatTsx, /const effVal = r\.effort \|\| effort \|\| ''/)
// - Localized error mappings for dialog_open, no_effort, no_model, not_taken.
assert.match(sendTs, /if \(e\.code === 'dialog_open'\) return t\('convo\.err\.dialogOpen'\)/)
assert.match(sendTs, /if \(e\.code === 'no_effort'\) return t\('convo\.err\.noEffort'\)/)
assert.match(i18nTs, /'convo\.err\.dialogOpen': '终端里有一个选单开着，请先关掉'/)
assert.match(i18nTs, /'convo\.err\.noEffort':/)
// - Round 5 #8: Persistent dismissible send error banner above composer for dialog_open and send failures,
//   and send() clears sending state (drop()) before handling errors so UI never sticks on "正在发送…".
assert.match(convoTsx, /sendError\?: string/)
assert.match(convoTsx, /onClearSendError\?: \(\) => void/)
assert.match(convoTsx, /className="convo-model-err-banner convo-send-err-banner" role="alert"/)
assert.match(agentsChatTsx, /const \[sendErr, setSendErr\] = useState<\{ bind: string; text: string; action\?: ToastAction; endSeq: number; entryCount: number \} \| null>\(null\)/)
assert.match(agentsChatTsx, /setSendErr\(\{\s*bind: sentBind,\s*text: msg,\s*action,\s*endSeq: endSeqNow\.current,\s*entryCount: interruptEntriesNow\.current\.length,\s*\}\)/)
assert.match(agentsChatTsx, /sendError=\{sendErr\?\.bind === bindKey \? sendErr\.text : undefined\}/)
// - Round 5 #9: Model switch agent_changed uses model-specific copy (never "没有发送").
assert.match(i18nTs, /'convo\.err\.modelAgentChanged': '那个窗格里的智能体状态变了，未能切换模型，正在刷新…'/)
assert.match(i18nTs, /'convo\.err\.modelAgentChanged': 'The agent in that pane changed; could not switch model\. Refreshing…'/)
assert.match(sendTs, /return t\(opts\?\.forModel \? 'convo\.err\.modelAgentChanged' : 'convo\.stopChanged'\)/)
assert.match(agentsChatTsx, /toastRefusal\(e, true\)/)

console.log('model chip policy tests: ok')
