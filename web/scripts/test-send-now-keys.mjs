import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const srcPath = fileURLToPath(new URL('../src/terminal/sendNowKeys.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const {
  CLAUDE_SEND_NOW_BYTES,
  isHerdrClaudeFocused,
  terminalCtrlEnterBytes,
  sendNowShortcutLabel,
  composerEnterAction,
} = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)

// 1. herdr focused_agent guard
assert.equal(isHerdrClaudeFocused({ focused_agent: 'claude', lost: false }, true), true)
assert.equal(isHerdrClaudeFocused({ focused_agent: 'claude', lost: true }, true), false)
assert.equal(isHerdrClaudeFocused({ focused_agent: 'claude', lost: false }, false), false)
assert.equal(isHerdrClaudeFocused({ focused_agent: 'codex', lost: false }, true), false)
assert.equal(isHerdrClaudeFocused({ focused_agent: undefined, lost: false }, true), false)
assert.equal(isHerdrClaudeFocused(null, true), false)

// 2. Terminal Ctrl+Enter fallback
const baseTerm = {
  key: 'Enter',
  ctrlKey: true,
  altKey: false,
  metaKey: false,
  shiftKey: false,
  keysApart: null,
  claudeFocused: true,
}
// Confirmed Claude with keysApart=null sends Ctrl+X Ctrl+S
assert.equal(terminalCtrlEnterBytes(baseTerm), '\x18\x13')
assert.equal(CLAUDE_SEND_NOW_BYTES, '\x18\x13')
// Never sends Ctrl+X Ctrl+S to plain shell / unconfirmed tmux pane / non-Claude
assert.equal(terminalCtrlEnterBytes({ ...baseTerm, claudeFocused: false }), null)
// Existing keysApart !== null behavior stays untouched (handled before fallback)
assert.equal(terminalCtrlEnterBytes({ ...baseTerm, keysApart: 'kitty' }), null)
assert.equal(terminalCtrlEnterBytes({ ...baseTerm, keysApart: 'xterm' }), null)
// Never intercepts Cmd+Enter on Mac, Ctrl+Shift+Enter, Ctrl+Alt+Enter, or other keys
assert.equal(terminalCtrlEnterBytes({ ...baseTerm, ctrlKey: false, metaKey: true }), null)
assert.equal(terminalCtrlEnterBytes({ ...baseTerm, metaKey: true }), null)
assert.equal(terminalCtrlEnterBytes({ ...baseTerm, shiftKey: true }), null)
assert.equal(terminalCtrlEnterBytes({ ...baseTerm, altKey: true }), null)
assert.equal(terminalCtrlEnterBytes({ ...baseTerm, key: 's' }), null)

// 2b. PaneTerminal passes keysApart=null and claudeFocused=(agent === 'claude')
for (const agent of ['claude', 'codex', 'agy', 'opencode', 'devin', '', undefined]) {
  const got = terminalCtrlEnterBytes({ ...baseTerm, keysApart: null, claudeFocused: agent === 'claude' })
  assert.equal(got, agent === 'claude' ? '\x18\x13' : null, `PaneTerminal agent=${String(agent)}`)
}
const paneSrc = readFileSync(fileURLToPath(new URL('../src/terminal/PaneTerminal.tsx', import.meta.url)), 'utf8')
assert.match(paneSrc, /terminalCtrlEnterBytes\([\s\S]*keysApart:\s*null[\s\S]*claudeFocused:\s*agentRef\.current === 'claude'/)
assert.match(paneSrc, /onInputRef\.current\?\.\(\)\s*\n(?:\s*hoverCoalescer\.flushBeforeNonHover\(\)\s*\n)?\s*sendBytesRef\.current\(sendNowBytes\)/)

// 3. Active shortcut labels match composerEnter setting and platform
assert.equal(sendNowShortcutLabel(false, 'send'), 'Ctrl+Enter')
assert.equal(sendNowShortcutLabel(true, 'send'), '⌘Return')
assert.equal(sendNowShortcutLabel(false, 'newline'), 'Ctrl+Shift+Enter')
assert.equal(sendNowShortcutLabel(true, 'newline'), 'Shift+⌘Return')

// 4. Composer Enter/Send-Now decision matrix
const baseComp = {
  key: 'Enter',
  ctrlKey: false,
  metaKey: false,
  shiftKey: false,
  altKey: false,
  isMac: false,
  hasKeyboard: true,
  composerEnter: 'send',
  agent: 'claude',
  working: true,
  hasDraft: true,
  hasUpload: false,
  hasQueuedMine: false,
}

// 4a. composerEnter='send' (non-Mac): Ctrl+Enter sends now when Claude/Agy working
assert.equal(composerEnterAction({ ...baseComp, ctrlKey: true }), 'sendNow')
assert.equal(composerEnterAction({ ...baseComp, ctrlKey: true, hasDraft: false, hasQueuedMine: true }), 'sendNowQueued')
assert.equal(composerEnterAction({ ...baseComp, ctrlKey: true, hasDraft: false, hasQueuedMine: false }), 'send')
// Do not trigger sendNowQueued while a file upload is in progress
assert.equal(composerEnterAction({ ...baseComp, ctrlKey: true, hasDraft: false, hasUpload: true, hasQueuedMine: true }), 'send')
// Antigravity: with draft -> sendNow; empty with queued -> sendNowQueued (flush queued messages)
assert.equal(composerEnterAction({ ...baseComp, agent: 'agy', ctrlKey: true, hasDraft: true }), 'sendNow')
assert.equal(composerEnterAction({ ...baseComp, agent: 'agy', ctrlKey: true, hasDraft: false, hasQueuedMine: true }), 'sendNowQueued')
assert.equal(composerEnterAction({ ...baseComp, agent: 'agy', ctrlKey: true, hasDraft: false, hasQueuedMine: false }), 'send')
// Antigravity Alt+M works by key and by physical e.code === 'KeyM' (macOS Option+M produces 'µ'),
// and flushes queued messages when empty.
assert.equal(composerEnterAction({ ...baseComp, agent: 'agy', key: 'm', altKey: true, hasDraft: true }), 'sendNow')
assert.equal(composerEnterAction({ ...baseComp, agent: 'agy', key: 'µ', code: 'KeyM', altKey: true, isMac: true, hasDraft: true }), 'sendNow')
assert.equal(composerEnterAction({ ...baseComp, agent: 'agy', key: 'µ', code: 'KeyM', altKey: true, isMac: true, hasDraft: false, hasQueuedMine: true }), 'sendNowQueued')
assert.equal(composerEnterAction({ ...baseComp, agent: 'agy', key: 'µ', code: 'KeyM', altKey: true, isMac: true, hasDraft: false, hasUpload: true, hasQueuedMine: true }), null)
// Codex / other: Enter steers naturally, Ctrl+Enter keeps original 'send'
assert.equal(composerEnterAction({ ...baseComp, agent: 'other', ctrlKey: true, hasDraft: true }), 'send')
// Not working (idle): Ctrl+Enter keeps original 'send'
assert.equal(composerEnterAction({ ...baseComp, working: false, ctrlKey: true, hasDraft: true }), 'send')
assert.equal(composerEnterAction({ ...baseComp, working: false, ctrlKey: true, hasDraft: false, hasQueuedMine: true }), 'send')
// Plain Enter sends in 'send' mode; Shift+Enter inserts newline (null)
assert.equal(composerEnterAction({ ...baseComp }), 'send')
assert.equal(composerEnterAction({ ...baseComp, shiftKey: true }), null)
// Touch device without keyboard pointer: plain Enter inserts newline
assert.equal(composerEnterAction({ ...baseComp, hasKeyboard: false }), null)
// Ctrl+Shift+Enter in 'send' mode does not steal send-now; preserves existing 'send'
assert.equal(composerEnterAction({ ...baseComp, ctrlKey: true, shiftKey: true, hasDraft: true }), 'send')

// 4b. composerEnter='newline' (non-Mac): Ctrl+Enter stays normal send; Ctrl+Shift+Enter sends now
assert.equal(composerEnterAction({ ...baseComp, composerEnter: 'newline' }), null)
assert.equal(composerEnterAction({ ...baseComp, composerEnter: 'newline', ctrlKey: true }), 'send')
assert.equal(composerEnterAction({ ...baseComp, composerEnter: 'newline', ctrlKey: true, hasDraft: false, hasQueuedMine: true }), 'send')
assert.equal(composerEnterAction({ ...baseComp, composerEnter: 'newline', ctrlKey: true, shiftKey: true }), 'sendNow')
assert.equal(composerEnterAction({ ...baseComp, composerEnter: 'newline', ctrlKey: true, shiftKey: true, hasDraft: false, hasQueuedMine: true }), 'sendNowQueued')
assert.equal(composerEnterAction({ ...baseComp, composerEnter: 'newline', ctrlKey: true, shiftKey: true, agent: 'agy' }), 'sendNow')
assert.equal(composerEnterAction({ ...baseComp, composerEnter: 'newline', ctrlKey: true, shiftKey: true, agent: 'other' }), 'send')
assert.equal(composerEnterAction({ ...baseComp, composerEnter: 'newline', ctrlKey: true, shiftKey: true, working: false }), 'send')

// 4c. Mac: Cmd+Enter (send mode) / Cmd+Shift+Enter (newline mode)
assert.equal(composerEnterAction({ ...baseComp, isMac: true, metaKey: true }), 'sendNow')
assert.equal(composerEnterAction({ ...baseComp, isMac: true, metaKey: true, hasDraft: false, hasQueuedMine: true }), 'sendNowQueued')
assert.equal(composerEnterAction({ ...baseComp, isMac: true, ctrlKey: true }), 'send')
assert.equal(composerEnterAction({ ...baseComp, isMac: true, composerEnter: 'newline', metaKey: true }), 'send')
assert.equal(composerEnterAction({ ...baseComp, isMac: true, composerEnter: 'newline', metaKey: true, shiftKey: true }), 'sendNow')
assert.equal(composerEnterAction({ ...baseComp, isMac: true, composerEnter: 'newline', metaKey: true, shiftKey: true, hasDraft: false, hasQueuedMine: true }), 'sendNowQueued')
assert.equal(composerEnterAction({ ...baseComp, isMac: true, composerEnter: 'newline', metaKey: true, shiftKey: true, agent: 'agy' }), 'sendNow')

// 4d. AgentsChat passes physical e.code so macOS Option+M (key="µ", code="KeyM") triggers sendNow/sendNowQueued
const chatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
assert.match(chatSrc, /composerEnterAction\(\{\s*key:\s*e\.key,\s*code:\s*e\.code,/)

console.log('sendNowKeys: all tests passed')
