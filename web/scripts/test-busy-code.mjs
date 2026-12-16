import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const srcPath = fileURLToPath(new URL('../src/terminal/busyCode.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const { NOTHING_PRESSED, isBusyErrorCode, isNothingPressedCode, isPaneOwnershipErrorCode, shouldIgnorePanelPollError } = await import(
  `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
)

// 1. NOTHING_PRESSED includes busy, ssh_channels_busy, and pane ownership codes
// so sends/switches refused before pressing any key do not mark the mode as unknown.
assert.equal(NOTHING_PRESSED.includes('busy'), true)
assert.equal(NOTHING_PRESSED.includes('ssh_channels_busy'), true)
assert.equal(NOTHING_PRESSED.includes('pane_moved'), true)
assert.equal(NOTHING_PRESSED.includes('pane_not_in_session'), true)
assert.equal(NOTHING_PRESSED.includes('check_failed'), true)
assert.equal(NOTHING_PRESSED.includes('typed_check_failed'), false)
assert.equal(isNothingPressedCode('ssh_channels_busy'), true)
assert.equal(isNothingPressedCode('busy'), true)
assert.equal(isNothingPressedCode('pane_moved'), true)
assert.equal(isNothingPressedCode('pane_not_in_session'), true)
assert.equal(isNothingPressedCode('check_failed'), true)
assert.equal(isNothingPressedCode('typed_check_failed'), false)
assert.equal(isNothingPressedCode('unknown'), false)
assert.equal(isNothingPressedCode(undefined), false)

// 1b. Pane ownership error classification and bilingual i18n coverage.
assert.equal(isPaneOwnershipErrorCode('pane_moved'), true)
assert.equal(isPaneOwnershipErrorCode('pane_not_in_session'), true)
assert.equal(isPaneOwnershipErrorCode('agent_changed'), false)
assert.equal(isPaneOwnershipErrorCode(undefined), false)
const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
for (const key of [
  'error.pane_moved',
  'error.pane_not_in_session',
  'error.check_failed',
  'error.typed_check_failed',
  'convo.err.modelCheckFailed',
  'rewind.err.pane_moved',
  'rewind.err.pane_not_in_session',
  'rewind.err.check_failed',
  'reply.partialSentCheckFailedOne',
  'reply.partialSentCheckFailed',
  'auditVal.reason.check_failed',
  'auditVal.reason.typed_check_failed',
]) {
  const hits = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g')) ?? []
  assert.equal(hits.length, 2, `expected zh+en i18n entries for ${key}, got ${hits.length}`)
}

// 2. PanelWindow polling ignores ssh_channels_busy and busy (as well as abort)
// so transient channel capacity refusals do not accumulate into a lost state.
assert.equal(isBusyErrorCode('busy'), true)
assert.equal(isBusyErrorCode('ssh_channels_busy'), true)
assert.equal(isBusyErrorCode('no_screen'), false)

assert.equal(shouldIgnorePanelPollError(false, 'ssh_channels_busy'), true)
assert.equal(shouldIgnorePanelPollError(false, 'busy'), true)
assert.equal(shouldIgnorePanelPollError(true, 'no_screen'), true)
assert.equal(shouldIgnorePanelPollError(false, 'no_screen'), false)
assert.equal(shouldIgnorePanelPollError(false, 'host_error'), false)
assert.equal(shouldIgnorePanelPollError(false, undefined), false)

console.log('busyCode: all tests passed')
