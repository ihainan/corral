import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const srcPath = fileURLToPath(new URL('../src/terminal/convoLocateState.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const {
  isActiveHerdrStatus,
  convoNoneCopy,
  convoNoneTitleKey,
  convoReadyEmptyCopy,
  composerUnboundCopyKey,
  convoNonePollDelay,
  shouldHideConvoNoneForAsk,
} = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)

// 1. Active herdr status helper.
for (const s of ['working', 'blocked', 'done']) {
  assert.equal(isActiveHerdrStatus(s), true, `expected ${s} to be active`)
}
for (const s of ['idle', 'unknown', '', undefined]) {
  assert.equal(isActiveHerdrStatus(s), false, `expected ${String(s)} to be inactive`)
}

// 2. Empty-state copy selection (Conversation.tsx).
assert.deepEqual(convoNoneCopy('locating', { program: 'claude', status: 'working' }), { key: 'convo.locating' })
assert.deepEqual(convoNoneCopy('locating', { program: 'claude', status: 'blocked' }), { key: 'convo.locating' })
assert.deepEqual(convoNoneCopy('locating', { program: 'claude', status: 'done' }), { key: 'convo.locating' })
assert.deepEqual(convoNoneCopy('locating', undefined), { key: 'convo.locating' })
assert.deepEqual(convoNoneCopy('not_found', { program: 'claude', status: 'working' }), { key: 'convo.notFound' })
assert.deepEqual(convoNoneCopy('not_found', { program: 'claude', status: 'idle' }), { key: 'convo.notFound' })
assert.deepEqual(convoNoneCopy('not_found', null), { key: 'convo.notFound' })

// Defense in depth: even if a stale no_agent arrives while herdr already shows active Claude,
// do not mislead the user with "starting / trust this folder".
for (const status of ['working', 'blocked', 'done']) {
  assert.deepEqual(
    convoNoneCopy('no_agent', { program: 'claude', status }),
    { key: 'convo.locating' },
    `no_agent with active Claude (${status}) must show locating`,
  )
}

// Only show "starting / trust this folder" when herdr reports no active status.
for (const status of ['idle', 'unknown', undefined]) {
  assert.deepEqual(
    convoNoneCopy('no_agent', { program: 'claude', status }),
    { key: 'convo.claudeStarting' },
    `no_agent with inactive Claude (${String(status)}) should keep claudeStarting`,
  )
}

assert.deepEqual(convoNoneCopy('no_agent', { program: 'codex', status: 'working' }), { key: 'convo.noAgent' })
assert.deepEqual(convoNoneCopy('no_agent', undefined), { key: 'convo.noAgent' })
assert.deepEqual(convoNoneCopy('no_log', { program: 'claude', status: 'idle' }), { key: 'convo.noLog' })
assert.deepEqual(convoNoneCopy('not_told', { program: 'codex', status: 'idle' }), { key: 'convo.notTold' })
assert.deepEqual(convoNoneCopy('unsupported', undefined), { key: 'convo.unsupported' })
assert.deepEqual(convoNoneCopy('no_reader', undefined), { key: 'convo.noReader' })
assert.deepEqual(convoNoneCopy('no_agent', { other: 'Gemini CLI', status: 'working' }), {
  key: 'convo.otherAgent',
  params: { agent: 'Gemini CLI' },
})
assert.equal(convoNoneTitleKey('convo.noLog'), 'convo.state.newTitle')
assert.equal(convoNoneTitleKey('convo.piNoLog'), 'convo.state.newTitle')
assert.equal(convoNoneTitleKey('convo.readOnlyNoLog'), 'convo.state.newTitle')
assert.deepEqual(convoReadyEmptyCopy({ program: 'pi' }), { titleKey: 'convo.state.newTitle', bodyKey: 'convo.piNoLog' })
assert.deepEqual(convoReadyEmptyCopy(null, 'pi'), { titleKey: 'convo.state.newTitle', bodyKey: 'convo.piNoLog' })
assert.deepEqual(convoReadyEmptyCopy({ program: 'custom' }, undefined, true), {
  titleKey: 'convo.state.newTitle',
  bodyKey: 'convo.readOnlyNoLog',
})
assert.deepEqual(convoReadyEmptyCopy({ program: 'devin' }), { titleKey: 'convo.state.newTitle', bodyKey: 'convo.noLog' })
assert.equal(convoNoneTitleKey('convo.locating'), 'convo.state.locatingTitle')
assert.equal(convoNoneTitleKey('convo.claudeStarting'), 'convo.state.claudeStartingTitle')
assert.equal(convoNoneTitleKey('convo.notFound'), 'convo.state.notFoundTitle')
assert.equal(convoNoneTitleKey('convo.notTold'), 'convo.state.ambiguousTitle')
assert.equal(convoNoneTitleKey('convo.piAmbiguous'), 'convo.state.ambiguousTitle')
assert.equal(convoNoneTitleKey('convo.unsupported'), 'convo.state.unavailableTitle')
assert.equal(convoNoneTitleKey('convo.noReader'), 'convo.state.unavailableTitle')
assert.equal(convoNoneTitleKey('convo.noSqlite3'), 'convo.state.unavailableTitle')
assert.equal(convoNoneTitleKey('convo.otherAgent'), 'convo.state.otherAgentTitle')
assert.equal(convoNoneTitleKey('convo.noAgent'), 'convo.state.noAgentTitle')

// 3. Composer blocked hint selection (AgentsChat.tsx).
assert.equal(composerUnboundCopyKey('none', 'locating', { program: 'claude', status: 'working' }), 'agents.locatingSend')
assert.equal(composerUnboundCopyKey('none', 'locating', undefined), 'agents.locatingSend')
assert.equal(composerUnboundCopyKey('none', 'not_found', { program: 'claude', status: 'working' }), 'agents.notFoundSend')
assert.equal(composerUnboundCopyKey('none', 'not_found', null), 'agents.notFoundSend')
for (const status of ['working', 'blocked', 'done']) {
  assert.equal(
    composerUnboundCopyKey('none', 'no_agent', { program: 'claude', status }),
    'agents.locatingSend',
    `composer for active Claude (${status}) with no_agent must show locatingSend`,
  )
}
for (const status of ['idle', 'unknown', undefined]) {
  assert.equal(
    composerUnboundCopyKey('none', 'no_agent', { program: 'claude', status }),
    'agents.claudeStartingSend',
    `composer for inactive Claude (${String(status)}) with no_agent keeps claudeStartingSend`,
  )
}
assert.equal(composerUnboundCopyKey('none', 'no_agent', { program: 'codex', status: 'working' }), 'agents.noAgentSend')
assert.equal(composerUnboundCopyKey('loading', undefined, { program: 'claude', status: 'working' }), 'agents.loadingSend')
assert.equal(composerUnboundCopyKey('none', 'not_told', { program: 'codex', status: 'idle' }), 'agents.cannotSend')

// 4. Retry poll delay for locating and not_found (conversation.ts).
assert.equal(convoNonePollDelay('locating', false, 2000, 10000), 2000)
assert.equal(convoNonePollDelay('locating', true, 2000, 10000), 2000)
assert.equal(convoNonePollDelay('not_found', false, 2000, 10000), 2000)
assert.equal(convoNonePollDelay('not_found', true, 2000, 10000), 10000)
assert.equal(convoNonePollDelay('no_agent', false, 2000, 10000), 2000)
assert.equal(convoNonePollDelay('no_agent', true, 2000, 10000), 10000)

// 4b. Hide contradictory not_found/locating/no_agent notice when trust/reply card (`ask`) is shown.
assert.equal(shouldHideConvoNoneForAsk('not_found', true), true)
assert.equal(shouldHideConvoNoneForAsk('locating', true), true)
assert.equal(shouldHideConvoNoneForAsk('no_agent', true), true)
assert.equal(shouldHideConvoNoneForAsk('no_log', true, 0), true)
assert.equal(shouldHideConvoNoneForAsk('no_log', true, 1), false)
assert.equal(shouldHideConvoNoneForAsk('unsupported', true), false)
assert.equal(shouldHideConvoNoneForAsk('not_found', false), false)

// 5. Verify both zh and en i18n strings exist and are wired in components.
const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
assert.match(i18nSrc, /'convo\.locating':\s*'正在查找这个会话…'/)
assert.match(i18nSrc, /'convo\.locating':\s*'Locating this session…'/)
assert.match(i18nSrc, /'convo\.notFound':\s*'找不到这个会话对应的 Claude Code 进程，可以先在终端里查看。'/)
assert.match(i18nSrc, /'convo\.notFound':\s*'Could not find the Claude Code process for this session\. You can check the terminal for now\.'/)
assert.match(i18nSrc, /'agents\.locatingSend':\s*'正在查找这个会话，找到后就能发送。'/)
assert.match(i18nSrc, /'agents\.locatingSend':\s*'Locating this session\. You can send once it is found\.'/)
assert.match(i18nSrc, /'agents\.notFoundSend':\s*'找不到这个会话对应的 Claude Code 进程，可以先在终端里输入。'/)
assert.match(i18nSrc, /'agents\.notFoundSend':\s*'Could not find the Claude Code process for this session\. Type in the terminal for now\.'/)

const convoViewSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
assert.match(convoViewSrc, /convoNoneCopy\(convo\.reason,\s*agent(?:,\s*convo\.bind\?\.agent)?\)/)
assert.match(convoViewSrc, /convoReadyEmptyCopy\(/)
assert.match(convoViewSrc, /:scope > \.convo-state:not\(\.has-pending\)/, 'pin() must keep standalone empty/status cards scrolled to top on short screens')

const agentsChatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
assert.match(agentsChatSrc, /composerUnboundCopyKey\(convo\.status,\s*convo\.reason,\s*agent\)/)

const convoHookSrc = readFileSync(fileURLToPath(new URL('../src/terminal/conversation.ts', import.meta.url)), 'utf8')
assert.match(convoHookSrc, /convoNonePollDelay\(a\.reason,\s*covered,\s*POLL,\s*CONVO_POLL_COVERED\)/)

// 6. Verify responsive centering, overflow protection, and >= 44x44 touch target for "Switch to terminal view".
const css = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')
assert.match(css, /\.convo-col:has\(> \.convo-state\)\s*\{[^}]*min-height:\s*100%;/)
assert.match(css, /\.convo-state\s*\{[^}]*align-items:\s*center;[^}]*text-align:\s*center;/)
assert.match(css, /\.convo-state p\s*\{[^}]*overflow-wrap:\s*anywhere;/)
assert.match(css, /\.convo-state \.btn\s*\{[^}]*min-height:\s*34px;[^}]*min-width:\s*44px;/)
assert.match(css, /\.convo-state \.btn::after\s*\{[^}]*inset:\s*-6px -4px;/)
assert.match(css, /\.term-root \.agents-chat-why\s*\{[^}]*max-width:\s*100%;[^}]*overflow-wrap:\s*anywhere;/)

console.log('convo-locating: all tests passed')
