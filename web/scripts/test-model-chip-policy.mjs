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

// 5. modelChipView:
// - Fresh session with no config default model -> visible, clickable, shows "Default model" label.
assert.deepEqual(modelChipView({ metaModel: undefined, modelNow: undefined, hasModelSwitch: true }), {
  visible: true,
  clickable: true,
  locked: false,
  model: undefined,
  useDefaultLabel: true,
})
// - Fresh OpenCode session before first message (locked note, with or without config default) ->
//   visible and clickable to display the explanation note, NOT an active picker.
assert.deepEqual(modelChipView({ metaModel: 'opencode-go/deepseek-v4-pro', modelNow: undefined, hasModelSwitch: false, hasLockedNote: true }), {
  visible: true,
  clickable: true,
  locked: true,
  model: 'opencode-go/deepseek-v4-pro',
  useDefaultLabel: false,
})
assert.deepEqual(modelChipView({ metaModel: undefined, modelNow: undefined, hasModelSwitch: false, hasLockedNote: true }), {
  visible: true,
  clickable: true,
  locked: true,
  model: undefined,
  useDefaultLabel: true,
})
// - After user picks a model before sending first message (Claude/Codex/Agy) -> modelNow overrides default immediately.
assert.deepEqual(modelChipView({ metaModel: 'gpt-6-sol', modelNow: 'gpt-6-mini', hasModelSwitch: true }), {
  visible: true,
  clickable: true,
  locked: false,
  model: 'gpt-6-mini',
  useDefaultLabel: false,
})
// - Read-only view (e.g. Devin) with no model -> hidden.
assert.deepEqual(modelChipView({ metaModel: undefined, modelNow: undefined, hasModelSwitch: false }), {
  visible: false,
  clickable: false,
  locked: false,
  model: undefined,
  useDefaultLabel: false,
})

// 6. Fresh sessions without a confirmed model never mark a guessed default row as current.
assert.equal(canMarkModelAsCurrent(undefined), false)
assert.equal(canMarkModelAsCurrent(''), false)
assert.equal(canMarkModelAsCurrent('claude-opus-5-5'), true)

console.log('model chip policy tests: ok')
