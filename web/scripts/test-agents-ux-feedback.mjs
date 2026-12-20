import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function toDataUrl(tsSource) {
  const { outputText } = ts.transpileModule(tsSource, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const stubI18nUrl = toDataUrl('export const t = (k) => k;')

// --- 008: End agent confirmation avoids duplicate "Close" / "关闭" buttons ---
assert.match(i18nSrc, /'agents\.close': '结束智能体…'/)
assert.match(i18nSrc, /'agents\.closeConfirm': '结束并关闭窗格'/)
assert.match(i18nSrc, /'agents\.close': 'End agent…'/)
assert.match(i18nSrc, /'agents\.closeConfirm': 'End agent'/)
assert.equal(i18nSrc.includes("'agents.closeConfirm': '关闭'"), false)
assert.equal(i18nSrc.includes("'agents.closeConfirm': 'Close'"), false)

// --- 012: DraftCard clear button is explicit, direct (no redundant Confirm), and supports Clear & Send ---
assert.match(i18nSrc, /'draftCard\.clear': '仅清空终端残留'/)
assert.match(i18nSrc, /'draftCard\.clear': 'Clear terminal text only'/)
assert.match(i18nSrc, /'draftCard\.clearAndSend': '清空残留并发送当前消息'/)
assert.match(i18nSrc, /'draftCard\.clearAndSend': 'Clear leftover & send my message'/)
for (const key of ['draftCard.clearAndSend', 'draftCard.clearingAndSending', 'draftCard.clearedUndoHint']) {
  assert.equal(i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g'))?.length, 2, `expected zh and en for ${key}`)
}
const draftCardSrc = readFileSync(fileURLToPath(new URL('../src/terminal/DraftCard.tsx', import.meta.url)), 'utf8')
assert.equal(draftCardSrc.includes('<Confirm'), false, 'DraftCard must not wrap clear in redundant Confirm popup')
assert.match(draftCardSrc, /onClearAndSend/)
const termCss = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')
assert.match(termCss, /@media \(pointer: coarse\) \{ \.convo-draft-card-act \{ min-height: 44px;/)

// --- 050: Send error avoids duplicate top toast when conversation is active ---
const sendViewSrc = readFileSync(fileURLToPath(new URL('../src/terminal/sendView.ts', import.meta.url)), 'utf8').replace(
  "'../i18n'",
  JSON.stringify(stubI18nUrl),
)
const { shouldToastSendError, needsTerminalActionOnSendError } = await import(toDataUrl(sendViewSrc))

assert.equal(shouldToastSendError({ sameBind: true, active: true }), false)
assert.equal(shouldToastSendError({ sameBind: false, active: true }), true)
assert.equal(shouldToastSendError({ sameBind: true, active: false }), true)
assert.equal(shouldToastSendError({ sameBind: false, active: false }), true)

for (const code of ['no_input', 'no_screen', 'cannot_verify', 'subagent_view', 'other_view', 'draft', 'box_draft', 'agent_waiting', 'picker']) {
  assert.equal(needsTerminalActionOnSendError(code), true, `expected terminal action for ${code}`)
}
for (const code of ['agent_changed', 'text_too_long', 'herdr_busy', '', undefined]) {
  assert.equal(needsTerminalActionOnSendError(code), false, `did not expect terminal action for ${String(code)}`)
}
const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
assert.match(convoSrc, /convo-send-err-banner[\s\S]*sendErrorAction\.label/)

// --- 062: Close agent error preserves specific localized causes ---
const closeErrSrc = readFileSync(fileURLToPath(new URL('../src/terminal/closeAgentError.ts', import.meta.url)), 'utf8')
const { classifyCloseAgentError } = await import(toDataUrl(closeErrSrc))

const hasKnown = (code) => code === 'rate_limited' || code === 'restarting'
assert.deepEqual(classifyCloseAgentError({ status: 429, code: 'herdr_busy' }, hasKnown), { kind: 'key', key: 'herdr.busy', shouldRefresh: false })
assert.deepEqual(classifyCloseAgentError({ status: 409, code: 'herdr_unavailable' }, hasKnown), { kind: 'key', key: 'agents.closeErr.sessionLost', shouldRefresh: true })
assert.deepEqual(classifyCloseAgentError({ status: 502, code: 'herdr_unavailable' }, hasKnown), { kind: 'key', key: 'agents.closeErr.unreachable', shouldRefresh: false })
assert.deepEqual(classifyCloseAgentError({ status: 404, code: 'not_found' }, hasKnown), { kind: 'key', key: 'agents.closeErr.notFound', shouldRefresh: true })
assert.deepEqual(classifyCloseAgentError({ status: 409, code: 'pane_gone' }, hasKnown), { kind: 'key', key: 'error.pane_gone', shouldRefresh: true })
assert.deepEqual(classifyCloseAgentError({ status: 422, code: 'herdr_error', message: 'pane not found: p1' }, hasKnown), { kind: 'key', key: 'agents.closeErr.paneGone', shouldRefresh: true })
assert.deepEqual(classifyCloseAgentError({ status: 422, code: 'herdr_error', message: 'cannot close last pane' }, hasKnown), { kind: 'key', key: 'agents.closeErr.herdrError', shouldRefresh: false })
assert.deepEqual(classifyCloseAgentError({ status: 0, code: 'network' }, hasKnown), { kind: 'key', key: 'error.network', shouldRefresh: false })
assert.deepEqual(classifyCloseAgentError({ status: 401, code: 'unauthorized' }, hasKnown), { kind: 'api_error', shouldRefresh: false })
assert.deepEqual(classifyCloseAgentError({ status: 429, code: 'rate_limited' }, hasKnown), { kind: 'api_error', shouldRefresh: false })
assert.deepEqual(classifyCloseAgentError({ status: 500, code: 'unknown_server' }, hasKnown), { kind: 'key', key: 'error.internal', shouldRefresh: false })
assert.deepEqual(classifyCloseAgentError(null, hasKnown), { kind: 'key', key: 'agents.closeErr.failed', shouldRefresh: false })

for (const key of [
  'agents.closeErr.sessionLost',
  'agents.closeErr.unreachable',
  'agents.closeErr.notFound',
  'agents.closeErr.paneGone',
  'agents.closeErr.herdrError',
  'agents.closeErr.failed',
]) {
  assert.equal(i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g'))?.length, 2, `expected zh and en for ${key}`)
}

console.log('agents ux feedback tests: all passed')
