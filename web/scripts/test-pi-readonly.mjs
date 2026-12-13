import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function loadTS(relPath, replacements = []) {
  let src = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  for (const [pattern, rep] of replacements) src = src.replace(pattern, rep)
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

// 1. Model & effort chip policy: pi is read-only (display-only, never clickable).
const { canSwitchModel, canSwitchEffort, modelChipView } = await loadTS('../src/terminal/modelChipPolicy.ts')
for (const status of ['idle', 'done', 'working', 'blocked']) {
  assert.equal(
    canSwitchModel({ bound: true, notClaude: true, codex: false, agy: false, opencode: false, devin: false, pi: true, convoStatus: 'ready', agentStatus: status, other: false }),
    false,
    `pi must not allow model switching in status ${status}`,
  )
  assert.equal(
    canSwitchEffort({ bound: true, notClaude: true, agy: false, opencode: false, devin: false, pi: true, convoStatus: 'ready', metaEffort: 'high', agentStatus: status, other: false }),
    false,
    `pi must not allow effort switching in status ${status}`,
  )
}
assert.deepEqual(modelChipView({ metaModel: 'mock/mock-1', modelNow: undefined, hasModelSwitch: false }), {
  visible: true,
  clickable: false,
  locked: false,
  model: 'mock/mock-1',
  useDefaultLabel: false,
  showDefaultExplain: false,
})

// 2. Empty/ambiguous state copy for pi (both herdr agent.program and tmux bindAgent).
const { convoNoneCopy, convoReadyEmptyCopy } = await loadTS('../src/terminal/convoLocateState.ts')
assert.deepEqual(convoNoneCopy('no_log', { program: 'pi' }), { key: 'convo.piNoLog' })
assert.deepEqual(convoNoneCopy('no_log', null, 'pi'), { key: 'convo.piNoLog' })
assert.deepEqual(convoNoneCopy('not_told', { program: 'pi' }), { key: 'convo.piAmbiguous' })
assert.deepEqual(convoNoneCopy('not_told', null, 'pi'), { key: 'convo.piAmbiguous' })
assert.deepEqual(convoReadyEmptyCopy({ program: 'pi' }), { titleKey: 'convo.state.newTitle', bodyKey: 'convo.piNoLog' })
assert.deepEqual(convoReadyEmptyCopy(null, 'pi'), { titleKey: 'convo.state.newTitle', bodyKey: 'convo.piNoLog' })
assert.deepEqual(convoReadyEmptyCopy({ program: 'viewer' }, undefined, true), {
  titleKey: 'convo.state.newTitle',
  bodyKey: 'convo.readOnlyNoLog',
})
assert.deepEqual(convoReadyEmptyCopy({ program: 'devin' }), { titleKey: 'convo.state.newTitle', bodyKey: 'convo.noLog' })
// Non-pi agents keep their original copy (and programs merely containing "pi" like "copilot" are not matched).
assert.deepEqual(convoNoneCopy('no_log', { program: 'copilot' }), { key: 'convo.noLog' })
assert.deepEqual(convoNoneCopy('not_told', { program: 'codex' }), { key: 'convo.notTold' })

// 3. Agent icon matching & agent helpers: exact pi match, no false positives on "copilot"/"api".
const iconsSrc = readFileSync(fileURLToPath(new URL('../src/terminal/agentIcons.tsx', import.meta.url)), 'utf8')
assert.match(iconsSrc, /\bpi:\s*\{\s*name:\s*'pi'/, 'MARKS must define pi glyph')
assert.match(iconsSrc, /m !== 'pi' && p\.includes\(m\)/, 'substring match must exclude short "pi" key to avoid matching copilot/api')

const agentsSrc = readFileSync(fileURLToPath(new URL('../src/terminal/agents.ts', import.meta.url)), 'utf8')
assert.match(agentsSrc, /export const isPi = \(name\?: string\) => !!name && \/\^pi\(\?:\[-_\]\|\$\)\/i\.test\(name\.trim\(\)\)/)
assert.match(agentsSrc, /export const readsLog = .*isPi\(name\)/)

// 4. AgentsChat read-only composer: pi does NOT render the input box, shows read-only notice + Open terminal button.
const chatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
const composerIdx = chatSrc.indexOf('const composer = pi ? (')
assert.ok(composerIdx > 0, 'AgentsChat must branch composer on pi read-only mode')
const textareaIdx = chatSrc.indexOf('<textarea', composerIdx)
const readOnlyIdx = chatSrc.indexOf('className="composer-readonly"', composerIdx)
const openTermIdx = chatSrc.indexOf("t('convo.openTerminal')", composerIdx)
assert.ok(readOnlyIdx > composerIdx && readOnlyIdx < textareaIdx, 'pi branch must render composer-readonly instead of textarea')
assert.ok(openTermIdx > readOnlyIdx && openTermIdx < textareaIdx, 'pi read-only bar must include Open terminal button')
assert.match(chatSrc, /const dropping = \(e: React\.DragEvent\) => !pi &&/, 'file drop upload must be disabled for pi')
assert.match(chatSrc, /readOnly=\{pi\}/, 'AgentsChat must pass readOnly={pi} to ConversationView')

// 5. i18n strings (zh & en) match specification.
const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
assert.match(i18nSrc, /'convo\.piReadOnly':\s*'pi 目前只能查看，请在终端里输入'/)
assert.match(i18nSrc, /'convo\.piNoLog':\s*'这个 pi 会话还没有消息。'/)
assert.match(i18nSrc, /'convo\.readOnlyNoLog':\s*'这个只读会话还没有消息，请在终端里输入。'/)
assert.match(i18nSrc, /'convo\.piAmbiguous':\s*'同一目录有多个 pi，无法确定对应的会话，请在终端里查看。'/)
assert.match(i18nSrc, /'convo\.openTerminal':\s*'打开终端'/)
assert.match(i18nSrc, /'convo\.effort\.off':\s*'关'/)
assert.match(i18nSrc, /'convo\.piReadOnly':\s*'pi is read-only here; please type in the terminal\.'/)
assert.match(i18nSrc, /'convo\.piNoLog':\s*'This pi session has no messages yet\.'/)
assert.match(i18nSrc, /'convo\.readOnlyNoLog':\s*'This read-only session has no messages yet; please type in the terminal\.'/)
assert.match(i18nSrc, /'convo\.piAmbiguous':\s*'Multiple pi sessions are running in the same directory/)
assert.match(i18nSrc, /'convo\.openTerminal':\s*'Open terminal'/)
assert.match(i18nSrc, /'convo\.effort\.off':\s*'Off'/)

// 6. Responsive layout & touch targets (390 / 820 / 1180 / 1440px): no horizontal overflow, >= 44px touch target.
const css = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')
const roBlock = /\.composer-readonly\s*\{([^}]*)\}/.exec(css)?.[1] ?? ''
assert.ok(roBlock, 'expected .composer-readonly CSS rule')
assert.match(roBlock, /box-sizing:\s*border-box/)
assert.match(roBlock, /max-width:\s*100%/)
assert.match(roBlock, /min-width:\s*0/)
assert.match(roBlock, /flex-wrap:\s*wrap/)

const roText = /\.composer-readonly-text\s*\{([^}]*)\}/.exec(css)?.[1] ?? ''
assert.match(roText, /min-width:\s*0/)
assert.match(roText, /overflow-wrap:\s*anywhere/)

const coarseBtn = /@media\s*\(pointer:\s*coarse\)\s*\{[^}]*\.composer-readonly-btn\s*\{([^}]*)\}/.exec(css)?.[1] ?? ''
assert.ok(coarseBtn, 'expected @media (pointer: coarse) rule for .composer-readonly-btn')
assert.ok(Number(/min-height:\s*(\d+)px/.exec(coarseBtn)?.[1]) >= 44, 'touch button min-height must be >= 44px')
assert.ok(Number(/min-width:\s*(\d+)px/.exec(coarseBtn)?.[1]) >= 44, 'touch button min-width must be >= 44px')

// 7. New Agent dialog must NOT offer creating a new pi session, and closed pi search
// results must NOT show a Resume button (only running pi sessions can be jumped to).
const newAgentSrc = readFileSync(fileURLToPath(new URL('../src/terminal/newAgent.tsx', import.meta.url)), 'utf8')
const kindFieldIdx = newAgentSrc.indexOf('const kindField =')
const resumeIdx = newAgentSrc.indexOf('className="new-agent-resume"')
assert.ok(kindFieldIdx > 0 && resumeIdx > kindFieldIdx, 'expected kindField before resume tab in newAgent.tsx')
assert.doesNotMatch(
  newAgentSrc.slice(kindFieldIdx, resumeIdx),
  /'claude',\s*'codex',\s*'opencode',\s*'agy',\s*'devin',\s*'pi'/,
  'newAgent create-agent tabs must not include pi',
)
assert.match(newAgentSrc, /pickedPiReadOnly\s*=\s*tab === 'resume' && !!picked && !canResumeOldSession\(picked\.kind, !!pickedRunning\)/)
assert.match(newAgentSrc, /\{!pickedPiReadOnly && \(/, 'resume/submit button must be hidden for closed pi sessions')
assert.match(newAgentSrc, /\{pickedPiReadOnly && <p className="hint">\{t\('newAgent\.piReadOnly'\)\}<\/p>\}/)
assert.match(newAgentSrc, /if \(target\.kind === 'pi'\) return/, 'startSession must refuse resuming closed pi')
assert.match(i18nSrc, /'newAgent\.piReadOnly':\s*'pi 目前只能查看/)
assert.match(i18nSrc, /'newAgent\.piReadOnly':\s*'pi is read-only here/)

// Verify canResumeOldSession logic directly.
const helperSrc = newAgentSrc.match(/export function canResumeOldSession[\s\S]*?\n\}/)?.[0]
assert.ok(helperSrc, 'expected exported canResumeOldSession in newAgent.tsx')
const { outputText: helperJS } = ts.transpileModule(helperSrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const { canResumeOldSession } = await import(`data:text/javascript;base64,${Buffer.from(helperJS).toString('base64')}`)
assert.equal(canResumeOldSession('pi', false), false, 'closed pi session must not be resumable')
assert.equal(canResumeOldSession('pi', true), true, 'running pi session can be opened for viewing')
assert.equal(canResumeOldSession('claude', false), true, 'closed claude session remains resumable')

// 8. Touch target for message "More" button (.convo-meta-more) under @media (hover: none)
// must be >= 44x44 around the 16x16 icon without shifting its visual position.
const hoverNoneMore = /@media\s*\(hover:\s*none\)\s*\{\s*\.convo-meta-acts\s*\{[^}]*\}\s*\.convo-meta-more\s*\{([^}]*)\}/.exec(css)?.[1] ?? ''
assert.ok(hoverNoneMore, 'expected @media (hover: none) .convo-meta-more rule')
const padMatch = /padding:\s*(\d+)px(?:\s+(\d+)px)?/.exec(hoverNoneMore)
const marMatch = /margin:\s*-(\d+)px(?:\s+-(\d+)px)?/.exec(hoverNoneMore)
assert.ok(padMatch && marMatch, 'expected symmetric padding and negative margin on .convo-meta-more')
const padY = Number(padMatch[1])
const padX = Number(padMatch[2] ?? padMatch[1])
const marY = Number(marMatch[1])
const marX = Number(marMatch[2] ?? marMatch[1])
assert.ok(16 + padY * 2 >= 44, `.convo-meta-more touch height ${16 + padY * 2}px must be >= 44px`)
assert.ok(16 + padX * 2 >= 44, `.convo-meta-more touch width ${16 + padX * 2}px must be >= 44px`)
assert.equal(marY, padY, 'negative vertical margin must cancel padding to keep visual position unchanged')
assert.equal(marX, padX, 'negative horizontal margin must cancel padding to keep visual position unchanged')

console.log('pi read-only tests: ok')
