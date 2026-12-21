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

  // 2e-bis (Review2 P2 #3 & Review3 P3): transient agent_changed followed by refresh
  // returning the same NO_SESSION + no_log must unlock (either on refresh settle or
  // timeout); while hidden (since === null), lock stays active until visible.
  const reqState = { bind: `s1 ${program}`, since: 1000, id: 1 }
  assert.equal(isBegunRefreshActive(reqState, `s1 ${program}`, 'none', NO_SESSION, 1500), true)
  assert.equal(
    isBegunRefreshActive({ bind: `s1 ${program}`, since: null, id: 2 }, `s1 ${program}`, 'none', NO_SESSION, 100000),
    true,
    'hidden deferred refresh (since: null) must not expire before becoming visible',
  )
  assert.equal(
    isBegunRefreshActive({ bind: `s1 ${program}`, since: null, id: 2 }, `s1 ${program}`, 'ready', REAL_SESSION, 100000),
    false,
    'hidden deferred refresh still unlocks on ready',
  )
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
assert.match(agentsChatSrc, /setBegunRefresh\(req\)\s*\n\s*convo\.refresh\(\(\) => setBegunRefresh\(\(cur\) => \(cur\?\.id === reqId \? null : cur\)\)\)/, 'agent_changed on NO_SESSION must clear begunRefresh by reqId when refresh settles')
assert.match(agentsChatSrc, /isBegunRefreshActive\(begunRefresh, bindKey, convo\.status, convo\.bind\?\.session/, 'AgentsChat must bound begunRefresh via isBegunRefreshActive and timeout')
assert.match(agentsChatSrc, /<MicButton dictation=\{dictation\} isTouch=\{isTouch\} disabled=\{composerDisabled\} \/>/, 'dictation mic button must also disable when composer is disabled')

// 4. Hidden-tab refresh & visible 8s fallback timer integration (Review3 P3).
{
  const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/conversation.ts', import.meta.url)), 'utf8')
  const hookStart = convoSrc.indexOf('export function useConversation(')
  const hookEnd = convoSrc.indexOf('// Whether the agent is asking', hookStart)
  assert.ok(hookStart >= 0 && hookEnd > hookStart, 'must locate useConversation in conversation.ts')
  const actualHook = convoSrc.slice(hookStart, hookEnd)

  const effectStart = agentsChatSrc.indexOf('  useEffect(() => {\n    if (!begunRefresh) return')
  const effectEnd = agentsChatSrc.indexOf('  useEffect', effectStart + 4)
  assert.ok(effectStart >= 0 && effectEnd > effectStart, 'must locate begunRefresh useEffect in AgentsChat.tsx')
  const exactEffect = agentsChatSrc.slice(effectStart, effectEnd)

  const blockSrc = readFileSync(fileURLToPath(new URL('../src/terminal/composerBlockState.ts', import.meta.url)), 'utf8').replace(/^import .*\n/gm, '')
  const visListeners = new Set()
  const mockDoc = {
    hidden: false,
    addEventListener(ev, fn) {
      if (ev === 'visibilitychange') visListeners.add(fn)
    },
    removeEventListener(ev, fn) {
      if (ev === 'visibilitychange') visListeners.delete(fn)
    },
  }
  const setHidden = (h) => {
    mockDoc.hidden = h
    for (const fn of [...visListeners]) fn()
  }
  let clock = 100
  let tick = 0
  const timers = new Map()
  const mockSetTimeout = (fn, ms) => {
    const id = ++tick
    timers.set(id, { fn, ms })
    return id
  }
  const mockClearTimeout = (id) => {
    timers.delete(id)
  }
  const reads = []
  let tracked
  const effects = []
  const mode = { pane: 'w1:p1', pid: 100, start: 200, session: NO_SESSION, agent: 'codex' }
  const bindKey = 'w1:p1 100 200 ' + NO_SESSION
  const noLogResp = { available: false, reason: 'no_log', gen: 1, bind: mode, agent_status: 'idle' }
  const complete = async (r) => {
    r.resolve(noLogResp)
    await Promise.resolve()
    await Promise.resolve()
  }
  const hookInputs = {
    document: mockDoc,
    window: { setTimeout: mockSetTimeout, clearTimeout: mockClearTimeout },
    setTimeout: mockSetTimeout,
    clearTimeout: mockClearTimeout,
    Date: { now: () => clock },
    crypto: globalThis.crypto,
    NO_SESSION,
    CONVO_NO_SESSION: NO_SESSION,
    bindKey,
    useRef: (current) => ({ current }),
    useState: (f) => {
      tracked = typeof f === 'function' ? f() : f
      return [tracked, (change) => (tracked = typeof change === 'function' ? change(tracked) : change)]
    },
    useEffect: (f) => effects.push(f),
    useCallback: (f) => f,
    useMemo: (f) => f(),
    keyOf: (sid, pane) => sid + ':' + pane,
    kept: new Map(),
    knownSession: () => undefined,
    watchPushHosts: () => () => {},
    POLL: 1000,
    CONVO_POLL_COVERED: 3000,
    initial: (of) => ({ of, entries: [], status: 'loading' }),
    isPushHostCovered: () => false,
    currentHerdrSnapshot: () => undefined,
    shouldKeepReadForSidebar: () => true,
    nextConvoReadAt: ({ now }) => now,
    convoNonePollDelay: () => 1000,
    nextPermRequests: () => undefined,
    resolveActivePermissionOutcome: (_prev, next) => next,
    carryDismissedPermissionOutcomes: () => {},
    latestConvoEntryMs: () => undefined,
    sameBind: (a, b) => a === b,
    remember: () => {},
    onPushConvo: () => () => {},
    onPushStateChange: () => () => {},
    fetch: async () => {},
    api: (_method, url) => new Promise((resolve, reject) => reads.push({ url, resolve, reject })),
    ApiError: Error,
    isPaneOwnershipErrorCode: () => false,
    RETRY: 1000,
    composerUnboundCopyKey: () => 'agents.cannotSend',
    readSessionsNow: () => {},
    triggerCorraldHintsCheck: () => {},
    matchesConvoHint: () => false,
    convoNextPollDelay: () => 1000,
    convoFromKept: () => ({}),
    cmdsOf: () => undefined,
    sameMeta: () => true,
    nextConvoPeers: () => undefined,
    MAX: 100,
  }
  globalThis.__corralHiddenRefreshInputs = hookInputs
  const bundleSrc =
    'const {' +
    Object.keys(hookInputs).join(',') +
    '} = globalThis.__corralHiddenRefreshInputs;\n' +
    actualHook +
    '\n' +
    blockSrc +
    '\nexport function runBegunEffect(begunRefresh, convo, setBegunRefresh) {\n' +
    '  let cleanup;\n' +
    '  const useEffect = (fn) => { cleanup = fn(); };\n' +
    exactEffect +
    '\n  return cleanup;\n' +
    '}\n'
  const bundleJs = ts.transpileModule(bundleSrc, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
  const mod = await import(`data:text/javascript;base64,${Buffer.from(bundleJs).toString('base64')}`)

  const convo = mod.useConversation('sid', true, mode.pane, 17)
  const cleanups = effects.map((f) => f())
  assert.equal(reads.length, 1, 'initial visible read starts')
  await complete(reads[0])
  assert.equal(tracked.status, 'none')
  assert.equal(tracked.bind.session, NO_SESSION)

  let begunState = null
  let begunCleanup
  let reqSeq = 0
  const syncBegunEffect = () => {
    begunCleanup?.()
    begunCleanup = mod.runBegunEffect(begunState, tracked, (upd) => {
      const next = typeof upd === 'function' ? upd(begunState) : upd
      if (next !== begunState) {
        begunState = next
        syncBegunEffect()
      }
    })
  }
  const armBegun = () => {
    const reqId = ++reqSeq
    begunState = { bind: bindKey, since: mockDoc.hidden ? null : clock, id: reqId }
    syncBegunEffect()
    convo.refresh(() => {
      const next = begunState?.id === reqId ? null : begunState
      if (next !== begunState) {
        begunState = next
        syncBegunEffect()
      }
    })
    return reqId
  }
  const isLocked = () =>
    mod.resolveComposerBlockState({
      hostReconnecting: false,
      bound: true,
      convoStatus: tracked.status,
      convoReason: tracked.reason,
      bindSession: tracked.bind?.session,
      agent: { program: 'codex', status: 'idle' },
      waits: false,
      answered: false,
      dialogOpen: false,
      begunRefreshing: mod.isBegunRefreshActive(begunState, bindKey, tracked.status, tracked.bind?.session, clock),
    }).disabled

  // 4a. Hidden tab: agent_changed must NOT issue a request, must NOT unlock while
  //     hidden (even after >8s), must issue a real request when visible, stay locked
  //     while that request is in flight, and unlock only after it completes.
  setHidden(true)
  clock = 1000
  const timersBefore = new Set(timers.keys())
  armBegun()
  assert.equal(reads.length, 1, 'hidden refresh must not send request yet')
  assert.ok(begunState && begunState.since === null, 'hidden refresh lock must defer fallback timer (since=null)')
  assert.equal(isLocked(), true, 'composer stays locked while hidden')
  assert.equal(
    [...timers.keys()].filter((k) => !timersBefore.has(k)).length,
    0,
    'no 8s fallback timer may be scheduled while tab is hidden',
  )

  // 20 seconds elapse while still hidden: must STILL remain locked!
  clock = 21000
  assert.equal(isLocked(), true, 'composer stays locked after 20s in hidden tab')
  assert.equal(reads.length, 1, 'still no request while hidden')

  // Tab becomes visible at t=21000: real request fires AND 8s timer starts from 21000!
  setHidden(false)
  assert.equal(reads.length, 2, 'becoming visible must issue the deferred refresh request')
  assert.ok(begunState && begunState.since === 21000, '8s fallback countdown must start when visible (since=21000)')
  assert.equal(isLocked(), true, 'composer MUST remain locked while visible refresh is still in flight')
  const visTimerEntry = [...timers.entries()].find(([k, t]) => !timersBefore.has(k) && t.ms === BEGUN_REFRESH_MAX_MS)
  assert.ok(visTimerEntry, '8s fallback timer must be scheduled upon becoming visible')

  // Complete the real refresh with same NO_SESSION / no_log -> unlocks cleanly!
  clock = 21200
  await complete(reads[1])
  assert.equal(begunState, null, 'lock must clear once the real visible refresh completes')
  assert.equal(isLocked(), false, 'composer unlocks after real refresh settles')

  // 4b. Hidden tab becomes visible, and the deferred refresh hangs: 8s fallback
  //     counts from visibleAt (not from when armed while hidden).
  setHidden(true)
  clock = 30000
  armBegun()
  assert.equal(reads.length, 2, 'hidden refresh #2 deferred')
  clock = 50000
  assert.equal(isLocked(), true, 'still locked after 20s hidden')
  const timersBeforeVis2 = new Set(timers.keys())
  setHidden(false)
  assert.equal(reads.length, 3, 'visible #2 fires deferred read')
  const fallbackTimer2 = [...timers.entries()].find(([k, t]) => !timersBeforeVis2.has(k) && t.ms === BEGUN_REFRESH_MAX_MS)
  assert.ok(fallbackTimer2, '8s timer starts at t=50000')
  clock = 57999
  assert.equal(isLocked(), true, 'still locked 7999ms after becoming visible')
  clock = 58000
  fallbackTimer2[1].fn()
  assert.equal(begunState, null, '8s fallback unlocks 8000ms after becoming visible')
  assert.equal(isLocked(), false, 'composer unlocked by 8s fallback')
  await complete(reads[2])

  // 4c. Refresh queued while an in-flight read is running, then tab hides before
  //     follow-up can fire: old read must NOT unlock; becoming visible fires follow-up
  //     and unlocks only when that follow-up completes.
  clock = 60000
  convo.refresh() // starts reads[3]
  assert.equal(reads.length, 4)
  armBegun() // queues behind reads[3]
  assert.equal(isLocked(), true)
  setHidden(true)
  assert.ok(begunState && begunState.since === null, 'hiding pauses 8s timer while waiting')
  await complete(reads[3]) // triggers schedule(0) while hidden
  const zeroTimer = [...timers.entries()].find(([, t]) => t.ms === 0)
  assert.ok(zeroTimer, 'follow-up timer scheduled')
  timers.delete(zeroTimer[0])
  zeroTimer[1].fn() // runs while hidden -> must NOT fire request or flush waiter!
  assert.equal(reads.length, 4, 'queued follow-up must not send while hidden')
  assert.equal(isLocked(), true, 'older in-flight read must not unlock deferred follow-up')
  clock = 80000
  assert.equal(isLocked(), true, 'still locked after 20s hidden')
  setHidden(false)
  assert.equal(reads.length, 5, 'becoming visible fires the queued follow-up')
  assert.equal(isLocked(), true, 'still locked while queued follow-up is in flight')
  await complete(reads[4])
  assert.equal(begunState, null)
  assert.equal(isLocked(), false, 'unlocks once queued follow-up completes')

  begunCleanup?.()
  for (const c of cleanups) c?.()
  delete globalThis.__corralHiddenRefreshInputs
}

const replyDialogSrc = readFileSync(fileURLToPath(new URL('../src/terminal/ReplyDialog.tsx', import.meta.url)), 'utf8')
assert.match(replyDialogSrc, /if \(dv \|\| nonToolStartup\) return null/, 'InlineReply must omit free-text input on non-tool startup menus')
assert.match(replyDialogSrc, /\{!nonToolStartup && (?:!\((?:agent|target)\.agent === 'agy' && !agyWriteInOpen\) && )?\(\s*<form\s+className="reply-text"/, 'ReplyDialog must omit free-text input on non-tool startup menus')
assert.match(replyDialogSrc, /escActionLabel\(escAction/, 'ReplyDialog and InlineReply must label Esc according to menu footer semantics')
assert.match(replyDialogSrc, /return t\(escLabelKey\(action\)\)/, 'escActionLabel must delegate standard actions to escLabelKey(action)')
assert.match(replyDialogSrc, /convo\.startupReloginTerminal/, 'terminal-only startup login screen must explain reason and offer Answer in terminal')

const cssSrc = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')
assert.match(cssSrc, /\.composer-blocked-bar\s*\{[^}]*display:\s*flex;[^}]*flex-wrap:\s*wrap;[^}]*max-width:\s*100%;[^}]*min-width:\s*0;/, 'composer-blocked-bar must wrap cleanly on narrow 375px screens without overflow')
assert.match(cssSrc, /\.composer-blocked-text\s*\{[^}]*min-width:\s*0;[^}]*overflow-wrap:\s*anywhere;/, 'composer-blocked-text must prevent vertical column squeezing on mobile')
assert.match(cssSrc, /\.composer-input:disabled\s*\{[^}]*cursor:\s*not-allowed;/, 'disabled composer textarea must show disabled visual state')
assert.match(cssSrc, /\.term-root\.light \.convo-dock \.composer-box\.is-disabled\b/, 'disabled composer must define light theme styles')
assert.match(cssSrc, /\.term-root\.dark \.convo-dock \.composer-box\.is-disabled\b/, 'disabled composer must define dark theme styles')
assert.match(cssSrc, /@media \(pointer: coarse\)\s*\{\s*\.composer-blocked-act\s*\{[^}]*\}\s*\.composer-blocked-act::after\s*\{/, 'touch action button must expand hit area via ::after without inflating bar height')

console.log('startup prompts & disabled composer state tests: ok')
