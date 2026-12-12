import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const loadTS = async (rel, patch = (s) => s) => {
  const src = patch(readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8'))
  const js = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
  return import(`data:text/javascript;base64,${Buffer.from(js).toString('base64')}`)
}

const askData = JSON.parse(readFileSync(fileURLToPath(new URL('../src/terminal/askTextData.json', import.meta.url)), 'utf8'))
const screenDecorJs = ts.transpileModule(
  readFileSync(fileURLToPath(new URL('../src/terminal/screenDecor.ts', import.meta.url)), 'utf8'),
  { compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 } },
).outputText
const screenDecorUrl = `data:text/javascript;base64,${Buffer.from(screenDecorJs).toString('base64')}`

const menu = await loadTS('../src/terminal/menu.ts', (s) => s.replace("'./screenDecor'", `'${screenDecorUrl}'`))
const askText = await loadTS('../src/terminal/askText.ts', (s) =>
  s
    .replace("import { getLang, t } from '../i18n'", "const getLang = () => 'zh-CN'; const t = (k) => k;")
    .replace("import askTextData from './askTextData.json'", `const askTextData = ${JSON.stringify(askData)};`),
)
const locateJs = ts.transpileModule(
  readFileSync(fileURLToPath(new URL('../src/terminal/convoLocateState.ts', import.meta.url)), 'utf8'),
  { compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 } },
).outputText
const locateUrl = `data:text/javascript;base64,${Buffer.from(locateJs).toString('base64')}`
const { BEGUN_REFRESH_MAX_MS, isBegunRefreshActive, resolveComposerBlockState } = await loadTS('../src/terminal/composerBlockState.ts', (s) =>
  s
    .replace("import { CONVO_NO_SESSION } from './conversationSend'", "const CONVO_NO_SESSION = '00000000-0000-0000-0000-000000000000'")
    .replace("'./convoLocateState'", `'${locateUrl}'`),
)

const NO_SESSION = '00000000-0000-0000-0000-000000000000'
const REAL_SESSION = '11111111-2222-4333-8444-555555555555'

// 1. All-5-agent startup & non-tool prompts check (Item 5 matrix).
const claudeLogin = [
  '──────────────────────────────────────',
  'Select login method',
  '❯ 1. Claude account with subscription',
  '  2. Anthropic Console account',
  'Esc to cancel',
].join('\n')
assert.equal(menu.choices(claudeLogin, 'claude').length, 2)
assert.equal(askText.questionText(menu.question(claudeLogin)), '选择登录方式')
assert.equal(askText.choiceText(menu.choices(claudeLogin, 'claude')[0].label).text, '使用 Claude 订阅账号登录')
assert.equal(menu.isNonToolStartupMenu(claudeLogin, 'claude'), true)

const claudeUpdate = [
  '──────────────────────────────────────',
  'Update available · 2.2.0',
  '❯ 1. Update now',
  '  2. Skip',
  'Esc to cancel',
].join('\n')
assert.equal(menu.choices(claudeUpdate, 'claude').length, 2)
assert.equal(askText.questionText(menu.question(claudeUpdate)), '有新版本可更新（2.2.0）')
assert.equal(askText.lasting(menu.choices(claudeUpdate, 'claude')[0].label), 'install')
assert.equal(menu.isNonToolStartupMenu(claudeUpdate, 'claude'), true)

const claudeExit = [
  '──────────────────────────────────────',
  'Are you sure you want to exit?',
  '❯ 1. Yes, exit',
  '  2. Cancel',
  'Esc to cancel',
].join('\n')
assert.equal(menu.choices(claudeExit, 'claude').length, 2)
assert.equal(askText.questionText(menu.question(claudeExit)), '确定要退出吗？')
assert.equal(askText.choiceText(menu.choices(claudeExit, 'claude')[0].label).text, '确定退出')
assert.equal(menu.isNonToolStartupMenu(claudeExit, 'claude'), true)

const codexMigration = [
  '  Codex just got an upgrade!',
  '  Switch to the latest coding model.',
  '',
  '› 1. Try new model',
  '  2. Use existing model',
  '',
  '  enter continue · esc skip · ^c quit',
].join('\n')
const cxMig = menu.codexAsk(codexMigration)
assert.ok(cxMig && cxMig.kind === 'migration', 'Codex model migration must be recognized')
assert.equal(askText.questionText(cxMig.question), 'Codex 有新模型可升级')
assert.equal(askText.choiceText(menu.choices(codexMigration, 'codex')[0].label).text, '试用新模型')
assert.equal(menu.escActionOf(codexMigration), 'skip')
assert.equal(menu.isNonToolStartupMenu(codexMigration, 'codex'), true)

const codexLogin = [
  '  Sign in to Codex',
  '› 1. Sign in with ChatGPT',
  '  2. Sign in with API key',
  '  enter continue · esc cancel · ^c quit',
].join('\n')
const cxLogin = menu.codexAsk(codexLogin)
assert.ok(cxLogin && cxLogin.kind === 'relogin', 'Codex login menu must be recognized')
assert.equal(askText.questionText(cxLogin.question), '登录 Codex')
assert.equal(menu.isNonToolStartupMenu(codexLogin, 'codex'), true)

const oauthTerminalScreen = [
  'Please sign in to continue.',
  'Open this link in your browser: https://example.com/oauth',
  'Paste the authentication code here:',
].join('\n')
assert.equal(menu.choices(oauthTerminalScreen, 'claude').length, 0)
assert.equal(menu.terminalOnlyStartupReason(oauthTerminalScreen), 'relogin')
assert.equal(menu.isNonToolStartupMenu(oauthTerminalScreen, 'claude'), true)

const openCodeSetupScreen = [
  'Connect a provider',
  'Enter your API key to start using OpenCode.',
].join('\n')
assert.equal(menu.choices(openCodeSetupScreen, 'opencode').length, 0)
assert.equal(menu.terminalOnlyStartupReason(openCodeSetupScreen), 'setup')
assert.equal(menu.isNonToolStartupMenu(openCodeSetupScreen, 'opencode'), true)

const devinReloginScreen = [
  'Authentication required.',
  'Run `devin auth login` to sign in.',
].join('\n')
assert.equal(menu.terminalOnlyStartupReason(devinReloginScreen), 'relogin')
assert.equal(menu.isNonToolStartupMenu(devinReloginScreen, 'devin'), true)

// 2. Composer disabled state matrix across all 5 agents (Item 6).
const AGENTS = ['claude', 'codex', 'agy', 'opencode', 'devin']

const baseReady = (program) => ({
  hostReconnecting: false,
  otherAgent: undefined,
  exited: false,
  lost: false,
  starting: false,
  bound: true,
  convoStatus: 'ready',
  convoReason: undefined,
  bindSession: REAL_SESSION,
  rowSession: REAL_SESSION,
  begunRefreshing: false,
  agent: { program, status: 'idle' },
  waitKind: undefined,
  waits: false,
  answered: false,
  dialogOpen: false,
  activeBlockerKey: null,
})

for (const program of AGENTS) {
  // 2a. Ready idle -> enabled.
  const ready = resolveComposerBlockState(baseReady(program))
  assert.equal(ready.disabled, false, `${program} ready idle must enable composer`)
  assert.equal(ready.key, null)

  // 2b. Starting / arriving before bound -> disabled with startingSend.
  const starting = resolveComposerBlockState({
    ...baseReady(program),
    starting: true,
    bound: false,
    convoStatus: 'loading',
    bindSession: undefined,
    rowSession: undefined,
  })
  assert.equal(starting.disabled, true, `${program} starting must disable composer`)
  assert.equal(starting.key, 'agents.startingSend')
  assert.equal(starting.tone, 'progress')

  // 2c. Locating session -> disabled with locatingSend.
  const locating = resolveComposerBlockState({
    ...baseReady(program),
    bound: false,
    convoStatus: 'none',
    convoReason: 'locating',
    bindSession: undefined,
  })
  assert.equal(locating.disabled, true, `${program} locating must disable composer`)
  assert.equal(locating.key, 'agents.locatingSend')
  assert.equal(locating.tone, 'progress')

  // 2d. NO_SESSION catching up when host already reported real session UUID (Codex new-session repro!).
  const catchingUp = resolveComposerBlockState({
    ...baseReady(program),
    convoStatus: 'none',
    convoReason: 'no_log',
    bindSession: NO_SESSION,
    rowSession: REAL_SESSION,
  })
  assert.equal(catchingUp.disabled, true, `${program} NO_SESSION behind real rowSession must disable composer`)
  assert.equal(catchingUp.key, 'agents.codexBegun')
  assert.equal(catchingUp.reasonCode, 'session_catching_up')

  // 2e. NO_SESSION post-agent_changed refresh in flight -> disabled with codexBegun;
  //     unlocks when refresh settles back to same NO_SESSION + no_log or times out.
  const begunRefreshing = resolveComposerBlockState({
    ...baseReady(program),
    convoStatus: 'none',
    convoReason: 'no_log',
    bindSession: NO_SESSION,
    rowSession: '',
    begunRefreshing: true,
  })
  assert.equal(begunRefreshing.disabled, true, `${program} begunRefreshing must disable composer`)
  assert.equal(begunRefreshing.key, 'agents.codexBegun')

  // 2e-bis (Review2 P2 #3): transient agent_changed followed by refresh returning
  // the same NO_SESSION + no_log must unlock (either on refresh settle or timeout).
  const reqState = { bind: `s1 ${program}`, since: 1000 }
  assert.equal(isBegunRefreshActive(reqState, `s1 ${program}`, 'none', NO_SESSION, 1500), true)
  assert.equal(isBegunRefreshActive(null, `s1 ${program}`, 'none', NO_SESSION, 1500), false, 'cleared on refresh settle')
  assert.equal(
    isBegunRefreshActive(reqState, `s1 ${program}`, 'none', NO_SESSION, 1000 + BEGUN_REFRESH_MAX_MS),
    false,
    'must auto-unlock once BEGUN_REFRESH_MAX_MS elapses',
  )
  assert.equal(isBegunRefreshActive(reqState, `s1 ${program}`, 'ready', REAL_SESSION, 1500), false, 'unlocks on ready')
  assert.equal(isBegunRefreshActive(reqState, `s1 ${program}`, 'none', REAL_SESSION, 1500), false, 'unlocks on real session')
  assert.equal(isBegunRefreshActive(reqState, `s1 other`, 'none', NO_SESSION, 1500), false, 'unlocks on pane switch')
  const unlockedAfterTransient = resolveComposerBlockState({
    ...baseReady(program),
    convoStatus: 'none',
    convoReason: 'no_log',
    bindSession: NO_SESSION,
    rowSession: '',
    begunRefreshing: isBegunRefreshActive(null, `s1 ${program}`, 'none', NO_SESSION, 1500),
  })
  assert.equal(unlockedAfterTransient.disabled, false, `${program} must unlock after transient agent_changed refresh settles`)

  // 2f. Fresh idle NO_SESSION with no real session yet -> enabled so user can send first message!
  const freshIdle = resolveComposerBlockState({
    ...baseReady(program),
    convoStatus: 'none',
    convoReason: 'no_log',
    bindSession: NO_SESSION,
    rowSession: '',
  })
  assert.equal(freshIdle.disabled, false, `${program} fresh idle no_log must accept first message`)

  // 2g. Blocked with answer card -> disabled with answerAbove.
  const cardWait = resolveComposerBlockState({
    ...baseReady(program),
    agent: { program, status: 'blocked' },
    waits: true,
    answered: false,
  })
  assert.equal(cardWait.disabled, true)
  assert.equal(cardWait.key, 'agents.answerAbove')

  // 2g-bis (Review2 P2 #4): Answer card detected on screen (e.g. Codex "Implement
  // this plan?") while herdr still reports idle -> MUST disable with answerAbove!
  const idleWithCard = resolveComposerBlockState({
    ...baseReady(program),
    agent: { program, status: 'idle' },
    waits: true,
    answered: false,
  })
  assert.equal(idleWithCard.disabled, true, `${program} waits=true while idle must disable composer`)
  assert.equal(idleWithCard.key, 'agents.answerAbove')
  assert.equal(idleWithCard.reasonCode, 'blocked_card')

  const idleWithCardAnswered = resolveComposerBlockState({
    ...baseReady(program),
    agent: { program, status: 'idle' },
    waits: true,
    answered: true,
  })
  assert.equal(idleWithCardAnswered.disabled, true)
  assert.equal(idleWithCardAnswered.key, 'agents.waitingAfterAnswer')
  assert.equal(idleWithCardAnswered.reasonCode, 'answered_waiting')

  // 2h. Blocked right after answering card -> disabled with waitingAfterAnswer until status clears.
  const postAnswer = resolveComposerBlockState({
    ...baseReady(program),
    agent: { program, status: 'blocked' },
    waits: true,
    answered: true,
  })
  assert.equal(postAnswer.disabled, true)
  assert.equal(postAnswer.key, 'agents.waitingAfterAnswer')
  assert.equal(postAnswer.tone, 'progress')

  // 2i. Blocked on terminal-only login / confirm prompt -> disabled with specific reason + terminal action.
  const reloginWait = resolveComposerBlockState({
    ...baseReady(program),
    agent: { program, status: 'blocked' },
    waits: false,
    waitKind: 'relogin',
  })
  assert.equal(reloginWait.disabled, true)
  assert.equal(reloginWait.key, 'agents.reloginSend')
  assert.equal(reloginWait.showTerminalAction, true)

  const confirmWait = resolveComposerBlockState({
    ...baseReady(program),
    agent: { program, status: 'blocked' },
    waits: false,
    waitKind: 'confirm',
  })
  assert.equal(confirmWait.disabled, true)
  assert.equal(confirmWait.key, 'agents.confirmSend')
  assert.equal(confirmWait.showTerminalAction, true)

  // 2j. Exited & lost -> disabled with ended tone + terminal action.
  const exited = resolveComposerBlockState({
    ...baseReady(program),
    exited: true,
  })
  assert.equal(exited.disabled, true, `${program} exited must disable composer`)
  assert.equal(exited.key, 'agents.exitedSend')
  assert.equal(exited.tone, 'ended')

  const lost = resolveComposerBlockState({
    ...baseReady(program),
    lost: true,
  })
  assert.equal(lost.disabled, true, `${program} lost must disable composer`)
  assert.equal(lost.key, 'agents.lostSend')
  assert.equal(lost.tone, 'ended')

  // 2k. Host reconnecting -> disabled.
  const reconnecting = resolveComposerBlockState({
    ...baseReady(program),
    hostReconnecting: true,
  })
  assert.equal(reconnecting.disabled, true)
  assert.equal(reconnecting.key, 'agents.reconnectingSendBlocked')
}

// 3. Component & CSS wiring guards (draft preservation, live status, no free-text on non-tool cards,
//    responsive mobile/tablet/desktop styles).
const agentsChatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
assert.match(agentsChatSrc, /resolveComposerBlockState\(/, 'AgentsChat must drive composer block state from resolveComposerBlockState')
assert.match(agentsChatSrc, /<textarea[\s\S]*?value=\{draft\}[\s\S]*?disabled=\{composerDisabled\}/, 'composer textarea must bind disabled={composerDisabled} while preserving draft value')
assert.match(agentsChatSrc, /className=\{'composer-blocked-bar is-' \+ \(composerBlock\.tone \?\? 'waiting'\)\} role="status" aria-live="polite"/, 'disabled composer must render live aria-live status bar in composer position')
assert.match(agentsChatSrc, /if \(bound && convo\.bind\?\.session === NO_SESSION && rowSessionId && rowSessionId !== NO_SESSION\) \{\s*convo\.refresh\(\)/, 'NO_SESSION with live rowSessionId must auto-refresh conversation')
assert.match(agentsChatSrc, /setBegunRefresh\(req\)\s*\n\s*convo\.refresh\(\(\) => setBegunRefresh\(\(cur\) => \(cur === req \? null : cur\)\)\)/, 'agent_changed on NO_SESSION must clear begunRefresh when refresh settles')
assert.match(agentsChatSrc, /isBegunRefreshActive\(begunRefresh, bindKey, convo\.status, convo\.bind\?\.session/, 'AgentsChat must bound begunRefresh via isBegunRefreshActive and timeout')
assert.match(agentsChatSrc, /<MicButton dictation=\{dictation\} isTouch=\{isTouch\} disabled=\{composerDisabled\} \/>/, 'dictation mic button must also disable when composer is disabled')

const replyDialogSrc = readFileSync(fileURLToPath(new URL('../src/terminal/ReplyDialog.tsx', import.meta.url)), 'utf8')
assert.match(replyDialogSrc, /if \(dv \|\| nonToolStartup\) return null/, 'InlineReply must omit free-text input on non-tool startup menus')
assert.match(replyDialogSrc, /\{!nonToolStartup && \(\s*<form\s+className="reply-text"/, 'ReplyDialog must omit free-text input on non-tool startup menus')
assert.match(replyDialogSrc, /escLabelKey\(escAction\)/, 'ReplyDialog and InlineReply must label Esc according to menu footer semantics')
assert.match(replyDialogSrc, /convo\.startupReloginTerminal/, 'terminal-only startup login screen must explain reason and offer Answer in terminal')

const cssSrc = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')
assert.match(cssSrc, /\.composer-blocked-bar\s*\{[^}]*display:\s*flex;[^}]*flex-wrap:\s*wrap;[^}]*max-width:\s*100%;[^}]*min-width:\s*0;/, 'composer-blocked-bar must wrap cleanly on narrow 375px screens without overflow')
assert.match(cssSrc, /\.composer-blocked-text\s*\{[^}]*min-width:\s*0;[^}]*overflow-wrap:\s*anywhere;/, 'composer-blocked-text must prevent vertical column squeezing on mobile')
assert.match(cssSrc, /\.composer-input:disabled\s*\{[^}]*cursor:\s*not-allowed;/, 'disabled composer textarea must show disabled visual state')
assert.match(cssSrc, /\.term-root\.light \.convo-dock \.composer-box\.is-disabled\b/, 'disabled composer must define light theme styles')
assert.match(cssSrc, /\.term-root\.dark \.convo-dock \.composer-box\.is-disabled\b/, 'disabled composer must define dark theme styles')
assert.match(cssSrc, /@media \(pointer: coarse\)\s*\{\s*\.composer-blocked-act\s*\{[^}]*\}\s*\.composer-blocked-act::after\s*\{/, 'touch action button must expand hit area via ::after without inflating bar height')

console.log('startup prompts & disabled composer state tests: ok')
