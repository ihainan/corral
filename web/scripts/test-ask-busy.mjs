import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const parseTsx = (rel) => ts.createSourceFile(rel, readSrc(rel), ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)

function toDataUrl(tsSource) {
  const { outputText } = ts.transpileModule(tsSource, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

const screenDecorUrl = toDataUrl(readSrc('../src/terminal/screenDecor.ts'))
const wrapWidthUrl = toDataUrl(readSrc('../src/terminal/wrapWidth.ts'))
const askScreenUrl = toDataUrl(
  readSrc('../src/terminal/askScreen.ts')
    .replace("'./screenDecor'", JSON.stringify(screenDecorUrl))
    .replace("'./wrapWidth'", JSON.stringify(wrapWidthUrl)),
)
const menuUrl = toDataUrl(readSrc('../src/terminal/menu.ts').replace("'./screenDecor'", JSON.stringify(screenDecorUrl)))
const askGuardSrc = readSrc('../src/terminal/askGuard.ts')
  .replace("'./askScreen'", JSON.stringify(askScreenUrl))
  .replace("'./menu'", JSON.stringify(menuUrl))
const busyCodeUrl = toDataUrl(readSrc('../src/terminal/busyCode.ts'))

const { askOptionMatches, askQuestionMatches, readAskScreen, sameLoose, sameWords } = await import(askScreenUrl)
const { isAskCooldownActive, classifyNotWaitingScreen, resolveAskAnswerKey } = await import(toDataUrl(askGuardSrc))
const { isPaneOwnershipErrorCode } = await import(busyCodeUrl)

class ApiError extends Error {
  constructor(status, code, message, extra = {}) {
    super(message || code)
    this.status = status
    this.code = code
    this.extra = extra
  }
}

const transpileDecl = (srcFile, name) => {
  const node = srcFile.statements.find(
    (s) =>
      (ts.isFunctionDeclaration(s) && s.name?.text === name) ||
      (ts.isVariableStatement(s) && s.declarationList.declarations.some((d) => ts.isIdentifier(d.name) && d.name.text === name)) ||
      (ts.isClassDeclaration(s) && s.name?.text === name),
  )
  assert.ok(node, `expected declaration ${name} in ${srcFile.fileName}`)
  const raw = node.getText(srcFile).replace(/^export\s+/, '')
  return ts.transpileModule(raw, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      jsx: ts.JsxEmit.React,
    },
  }).outputText
}

function findAll(node, pred, out = []) {
  if (!node || typeof node !== 'object') return out
  if (Array.isArray(node)) {
    for (const item of node) findAll(item, pred, out)
    return out
  }
  if (React.isValidElement(node)) {
    if (pred(node)) out.push(node)
    if (node.props && 'children' in node.props) findAll(node.props.children, pred, out)
  }
  return out
}

function makeHooks(initialStates = new Map()) {
  const states = []
  const refs = []
  let sIdx = 0
  let rIdx = 0
  return {
    reset() {
      sIdx = 0
      rIdx = 0
    },
    useState(init) {
      const i = sIdx++
      if (i >= states.length) {
        states.push(initialStates.has(i) ? initialStates.get(i) : typeof init === 'function' ? init() : init)
      }
      const set = (v) => {
        states[i] = typeof v === 'function' ? v(states[i]) : v
      }
      return [states[i], set]
    },
    useRef(init) {
      const i = rIdx++
      if (i >= refs.length) refs.push({ current: init })
      return refs[i]
    },
    useEffect() {},
    useLayoutEffect() {},
    useContext() {
      return undefined
    },
  }
}

const askCardFile = parseTsx('../src/terminal/askCard.tsx')
const replyFile = parseTsx('../src/terminal/ReplyDialog.tsx')
const readonlyLogicFile = parseTsx('../src/terminal/readonlyApprovalLogic.ts')
const readonlyCardFile = parseTsx('../src/terminal/ReadonlyApprovalCard.tsx')
const { shouldShowReadonlyApproval, normalizeReadonlySummary } = new Function(
  `${transpileDecl(readonlyLogicFile, 'shouldShowReadonlyApproval')}\n${transpileDecl(readonlyLogicFile, 'normalizeReadonlySummary')}\nreturn { shouldShowReadonlyApproval, normalizeReadonlySummary }`,
)()
const { ReadonlyApprovalCard } = new Function(
  'env',
  `with (env) {\n${transpileDecl(readonlyCardFile, 'ReadonlyApprovalCard')}\nreturn { ReadonlyApprovalCard }\n}`,
)({ React, t: (k) => k, agentName: (a) => a || 'Agent', normalizeReadonlySummary })

function loadAskCardRuntime(hooks) {
  const code = [
    transpileDecl(askCardFile, 'flat'),
    transpileDecl(askCardFile, 'askOn'),
    transpileDecl(askCardFile, 'sameQ'),
    transpileDecl(askCardFile, 'Unsure'),
    transpileDecl(askCardFile, 'refused'),
    transpileDecl(askCardFile, 'within'),
    transpileDecl(askCardFile, 'step'),
    transpileDecl(askCardFile, 'isRefusalRecorded'),
    transpileDecl(askCardFile, 'appendRefusalRecorded'),
    transpileDecl(askCardFile, 'askRefusalText'),
    transpileDecl(askCardFile, 'useDrive'),
    transpileDecl(askCardFile, 'at'),
    transpileDecl(askCardFile, 'isScreenChanged'),
    transpileDecl(askCardFile, 'MAX_REFLOW_RETRIES'),
    transpileDecl(askCardFile, 'resolveOwnRow'),
    transpileDecl(askCardFile, 'rawRowKey'),
    transpileDecl(askCardFile, 'wrapEquivRaw'),
    transpileDecl(askCardFile, 'answerStateOf'),
    transpileDecl(askCardFile, 'sameAnswerState'),
    transpileDecl(askCardFile, 'pickWithEnter'),
    transpileDecl(askCardFile, 'toggleTick'),
    transpileDecl(askCardFile, 'submitMulti'),
    transpileDecl(askCardFile, 'AskPanel'),
    transpileDecl(askCardFile, 'OwnBox'),
    transpileDecl(askCardFile, 'AmendBox'),
    transpileDecl(askCardFile, 'Choices'),
    transpileDecl(askCardFile, 'ReviewPanel'),
    transpileDecl(askCardFile, 'PlanPanel'),
  ].join('\n')

  const cardDrafts = new Map()
  const env = {
    React,
    ...hooks,
    t: (k) => k,
    ApiError,
    errorText: (e) => (e instanceof ApiError ? `error.${e.code}` : e?.message || 'error.internal'),
    isCorraldUnknownResult: () => false,
    isPaneOwnershipErrorCode,
    askOptionMatches,
    askQuestionMatches,
    readAskScreen,
    sameLoose,
    sameWords,
    choiceText: (l) => ({ text: l }),
    lasting: (l) => (/always/i.test(l) ? 'rule' : ''),
    Markdown: ({ text }) => React.createElement('div', null, text),
    ToTerminal: () => null,
    cardDrafts,
    keepDraft: () => {},
    ownOK: (s) => s.trim().length > 0,
    ownWords: async () => null,
    afterMoves: (e, moved) => (moved && e instanceof ApiError ? new ApiError(e.status, e.code, e.message, { ...e.extra, moved }) : e),
    questionOwn: (n) => n,
    planChange: (n) => n,
    Filled: class Filled extends Error {},
    MaybeSent: class MaybeSent extends Error {},
    NotAsShown: class NotAsShown extends Error {},
    normalizeInlineText: (s) => s.replace(/[\r\n\t]+/g, ' '),
    withAlive: (t) => t,
    sleep: (ms) => new Promise((r) => setTimeout(r, Math.min(ms, 5))),
  }
  return new Function(
    'env',
    `with (env) {\n${code}\nreturn { useDrive, AskPanel, OwnBox, AmendBox, Choices, ReviewPanel, PlanPanel, toggleTick, submitMulti, pickWithEnter, askOn, askRefusalText, isRefusalRecorded, appendRefusalRecorded }\n}`,
  )(env)
}

function loadInlineReplyRuntime(replyHooks, askHooks, { opts = [], onPaneRefresh = () => {} } = {}) {
  const ask = loadAskCardRuntime(askHooks)
  const code = [
    transpileDecl(replyFile, 'useReply'),
    transpileDecl(replyFile, 'useConfirm'),
    transpileDecl(replyFile, 'InlineReply'),
  ].join('\n')

  const env = {
    React,
    ...replyHooks,
    t: (k) => k,
    useToast: () => () => {},
    ShowTerminal: React.createContext(undefined),
    useFreshAsk: () => false,
    readSessionsNow: onPaneRefresh,
    useWhenGone: () => ({ back() {}, gone() {} }),
    getReplyDraft: () => '',
    keepReplyDraft: () => {},
    choices: () => opts,
    readAskScreen,
    askOn: ask.askOn,
    askRefusalText: ask.askRefusalText,
    isRefusalRecorded: ask.isRefusalRecorded,
    appendRefusalRecorded: ask.appendRefusalRecorded,
    planOn: () => false,
    screenCall: () => undefined,
    reviewAsDrawn: () => false,
    askLead: () => undefined,
    asksFromScreen: () => false,
    promptBlock: () => null,
    codexAsk: () => null,
    codexMenu: () => ({ out: [], top: -1, scrolled: false }),
    refineCodexChoices: (opts) => opts,
    isNonToolStartupMenu: () => false,
    terminalOnlyStartupReason: () => null,
    escActionOf: () => 'reject',
    escLabelKey: () => 'convo.pressEsc',
    escActionLabel: (_a, fb) => fb || 'convo.pressEsc',
    codexQuestionKey: () => null,
    codexOptions: (l) => l.map((label) => ({ label })),
    question: () => 'Allow bash?',
    questionText: (q) => q,
    choiceText: (l) => ({ text: l }),
    lasting: (l) => (/always/i.test(l) ? 'rule' : ''),
    folds: () => false,
    resolveAuthoritativeCommand: () => ({ lines: null, fromLog: false }),
    receiptMatchesActivePrompt: () => false,
    formatReceiptText: () => '',
    relTime: () => '',
    agentName: () => 'Claude',
    shownLines: 40,
    isTouchOnly: false,
    useDrive: ask.useDrive,
    useAnswerKeys: () => {},
    AskPanel: ask.AskPanel,
    ReviewPanel: ask.ReviewPanel,
    PlanPanel: ask.PlanPanel,
    OwnBox: ask.OwnBox,
    AmendBox: ask.AmendBox,
    PanelWindow: (p) => React.createElement('PanelWindowStub', p),
    trimPlainLines: (ls) => ls,
    AskHookHint: () => null,
    LoadError: () => null,
    Asked: () => null,
    ScreenText: () => null,
    RotateCw: () => null,
    ownWords: () => new Promise(() => {}),
    permissionAmend: (n, y) => ({ n, y }),
    codexAnswerWith: () => new Promise(() => {}),
    normalizeInlineText: (s) => s.replace(/[\r\n\t]+/g, ' '),
    isCorraldUnknownResult: () => false,
    isPaneOwnershipErrorCode,
    isAskCooldownActive,
    classifyNotWaitingScreen,
    resolveAskAnswerKey,
    ApiError,
    errorText: (e) => (e instanceof ApiError ? `error.${e.code}` : e?.message || 'error.internal'),
    NotAsShown: class NotAsShown extends Error {},
    Filled: class Filled extends Error {},
    MaybeSent: class MaybeSent extends Error {},
    CodexNotAsShown: class CodexNotAsShown extends Error {},
    shouldShowReadonlyApproval,
    ReadonlyApprovalCard,
    MaybeAnswered: class MaybeAnswered extends Error {},
    keepShown: (s) => s,
    promptRegionLines: (t) => t.split('\n'), promptRegion: (t) => ({ lines: t.split('\n'), found: false }),
    screenColsOf: () => 80,
    textCols: (t) => [...t].length,
    isSolidPureRule: (l) => /^─{3,}\s*$/.test(l),
    document: { visibilityState: 'visible', hidden: false },
    window: { setTimeout, clearTimeout },
  }
  const fns = new Function(
    'env',
    `with (env) {\n${code}\nreturn { useReply, useConfirm, InlineReply }\n}`,
  )(env)
  return { ...fns, ...ask }
}

const multiScreen = ({ search = false, exp = false, webhooks = false, cursor = 1, submitCursor = false } = {}) =>
  [
    '←  ☒ Database  ☐ Features  ✔ Submit  →',
    '',
    'Which features should be on at launch?',
    '',
    `${cursor === 1 && !submitCursor ? '❯' : ' '} 1. [${search ? '✔' : ' '}] Search`,
    '         Full-text search',
    `${cursor === 2 && !submitCursor ? '❯' : ' '} 2. [${exp ? '✔' : ' '}] Export`,
    '         CSV and JSON export',
    `${cursor === 3 && !submitCursor ? '❯' : ' '} 3. [${webhooks ? '✔' : ' '}] Webhooks`,
    '         Call out on changes',
    `${cursor === 4 && !submitCursor ? '❯' : ' '} 4. [ ] Type something`,
    `${submitCursor ? '❯' : ' '}    Submit`,
    '──────────────────────────────────────────────────────────────────────────────────────────────────',
    '  5. Chat about this',
    '',
    'Enter to select · Tab/Arrow keys to navigate · Esc to cancel',
  ].join('\n')

const reviewScreen = [
  '←  ☒ Database  ☒ Features  ✔ Submit  →',
  '',
  'Review your answers',
  '',
  ' │ ● Which database should the service use?',
  '   → PostgreSQL',
  ' │ ● Which features should be on at launch?',
  '   → Search',
  '',
  '❯ 1. Submit answers',
  '  2. Cancel',
].join('\n')

const featuresCall = {
  id: 'toolu_features_multi',
  name: 'AskUserQuestion',
  asks: [
    {
      header: 'Database',
      question: 'Which database should the service use?',
      multi: false,
      options: [{ label: 'PostgreSQL' }, { label: 'SQLite' }],
    },
    {
      header: 'Features',
      question: 'Which features should be on at launch?',
      multi: true,
      options: [
        { label: 'Search', description: 'Full-text search' },
        { label: 'Export', description: 'CSV and JSON export' },
        { label: 'Webhooks', description: 'Call out on changes' },
      ],
    },
  ],
}

const flush = async (ms = 25) => {
  for (let i = 0; i < 4; i++) await Promise.resolve()
  await new Promise((r) => setTimeout(r, ms))
}

function renderCard(rt, replyHooks, askHooks, panelHooks, props) {
  replyHooks.reset()
  askHooks.reset()
  const tree = rt.InlineReply(props)
  const [askEl] = findAll(tree, (el) => el.type === rt.AskPanel)
  let panelTree = null
  if (askEl) {
    panelHooks.reset()
    panelTree = rt.AskPanel(askEl.props)
  }
  return { tree, askEl, panelTree }
}

const failures = []
const run = async (name, fn) => {
  try {
    await fn()
  } catch (e) {
    failures.push(`${name}: ${e.stack || e.message}`)
  }
}

// 1. Pending key request disables options & "Done" (选好了), blocks clicks & tick changes,
//    then restores controls on response so clicking "Done" sends navigation + Enter.
await run('multiSelectPendingDisablesAndResumesForSubmit', async () => {
  let current = { text: multiScreen(), digest: 'd0' }
  const sent = []
  let releaseFirstReply
  const firstPending = new Promise((r) => {
    releaseFirstReply = r
  })

  const target = {
    key: 'sess-1 pane-1',
    agent: 'claude',
    screen: async () => current,
    reply: async (body) => {
      sent.push({ digest: body.digest, keys: body.keys })
      if (sent.length === 1) {
        await firstPending
        current = { text: multiScreen({ search: true, cursor: 1 }), digest: 'd1' }
        return
      }
      if (body.keys.every((k) => k === 'down')) {
        current = { text: multiScreen({ search: true, submitCursor: true }), digest: 'd2' }
        return
      }
      if (body.keys.length === 1 && body.keys[0] === 'enter') {
        current = { text: reviewScreen, digest: 'd3' }
      }
    },
  }

  // State index 2 in InlineReply is useReply's `screen` state.
  const replyHooks = makeHooks(new Map([[2, current]]))
  const askHooks = makeHooks()
  const panelHooks = makeHooks()
  const rt = loadInlineReplyRuntime(replyHooks, askHooks)
  const props = { target, call: featuresCall, onAnswered: () => {} }

  // Initial render: all unticked and enabled.
  const r0 = renderCard(rt, replyHooks, askHooks, panelHooks, props)
  assert.equal(r0.tree.props['aria-busy'], false)
  const opts0 = findAll(r0.panelTree, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-opt'))
  const [go0] = findAll(r0.panelTree, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-go'))
  assert.equal(opts0.length, 3)
  assert.ok(opts0.every((b) => b.props.disabled === false), 'options must start enabled')
  assert.ok(opts0.every((b) => b.props['aria-pressed'] === false), 'options must start unticked')
  assert.equal(go0.props.disabled, false, 'Done button must start enabled')

  // Click option 1 (Search) -> request starts and hangs.
  opts0[0].props.onClick()
  await Promise.resolve()
  assert.deepEqual(sent, [{ digest: 'd0', keys: ['1'] }], 'clicking Search must send ["1"]')

  // While pending: card is aria-busy, all options + Done + Esc are disabled, nothing ticked yet.
  const rBusy = renderCard(rt, replyHooks, askHooks, panelHooks, props)
  assert.equal(rBusy.tree.props['aria-busy'], true, 'card must expose aria-busy=true while request is pending')
  const optsBusy = findAll(rBusy.panelTree, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-opt'))
  const [goBusy] = findAll(rBusy.panelTree, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-go'))
  const escBtnsBusy = findAll(rBusy.tree, (el) => el.type === 'button' && el.props.children === 'convo.pressEscCancel')
  assert.ok(optsBusy.every((b) => b.props.disabled === true), 'all multi-select options must be disabled while pending')
  assert.equal(goBusy.props.disabled, true, 'Done button must be disabled while pending')
  assert.equal(escBtnsBusy[0].props.disabled, true, 'Esc cancel button must be disabled while pending')
  assert.ok(optsBusy.every((b) => b.props['aria-pressed'] === false && !b.props.className.includes('is-ticked')), 'no option may display ticked before terminal screen updates')

  // Clicking Webhooks and Done during busy must NOT send requests or mutate tick display!
  // Test BOTH the disabled post-render buttons AND stale pre-render handlers (rapid double-click before re-render).
  opts0[2].props.onClick()
  go0.props.onClick()
  optsBusy[2].props.onClick()
  goBusy.props.onClick()
  await Promise.resolve()
  assert.equal(sent.length, 1, 'clicks while pending must not send any additional key requests')
  const rStillBusy = renderCard(rt, replyHooks, askHooks, panelHooks, props)
  const optsStillBusy = findAll(rStillBusy.panelTree, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-opt'))
  assert.ok(optsStillBusy.every((b) => b.props['aria-pressed'] === false && !b.props.className.includes('is-ticked')), 'clicks while pending must not alter displayed tick state')

  // Release first reply -> screen updates to [✔] Search -> card immediately recovers!
  releaseFirstReply()
  await flush(30)

  const rAfter = renderCard(rt, replyHooks, askHooks, panelHooks, props)
  assert.equal(rAfter.tree.props['aria-busy'], false, 'card must clear aria-busy once request returns')
  const optsAfter = findAll(rAfter.panelTree, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-opt'))
  const [goAfter] = findAll(rAfter.panelTree, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-go'))
  assert.ok(optsAfter.every((b) => b.props.disabled === false), 'options must re-enable after request returns')
  assert.equal(goAfter.props.disabled, false, 'Done button must re-enable after request returns')
  assert.equal(optsAfter[0].props['aria-pressed'], true, 'Search must show ticked from terminal screen')
  assert.ok(optsAfter[0].props.className.includes('is-ticked'))
  assert.equal(optsAfter[2].props['aria-pressed'], false, 'Webhooks must remain unticked (terminal truth)')

  // Immediately click Done (选好了) -> must send down navigation to Submit and then Enter!
  goAfter.props.onClick()
  await flush(50)
  assert.deepEqual(
    sent,
    [
      { digest: 'd0', keys: ['1'] },
      { digest: 'd1', keys: ['down', 'down', 'down', 'down'] },
      { digest: 'd2', keys: ['enter'] },
    ],
    `clicking Done after toggle must navigate to Submit and press Enter, got ${JSON.stringify(sent)}`,
  )
  const rDone = renderCard(rt, replyHooks, askHooks, panelHooks, props)
  assert.equal(rDone.tree.props['aria-busy'], false)
  const reviewPanels = findAll(rDone.tree, (el) => el.type === rt.ReviewPanel)
  assert.equal(reviewPanels.length, 1, 'card should advance to ReviewPanel after Submit Enter')
})

// 2. Sequential toggles (Search -> Webhooks -> uncheck Search) work immediately without cooldown drops
//    and strictly reflect terminal screen ticks at every step.
await run('multiSelectSequentialTogglesAndUncheckFromTerminalScreen', async () => {
  let state = { search: false, webhooks: false }
  let rev = 0
  let current = { text: multiScreen(state), digest: `seq-${rev}` }
  const sent = []
  const target = {
    key: 'sess-seq',
    agent: 'claude',
    screen: async () => current,
    reply: async (body) => {
      sent.push(body.keys)
      if (body.keys[0] === '1') state = { ...state, search: !state.search }
      if (body.keys[0] === '3') state = { ...state, webhooks: !state.webhooks }
      rev++
      current = { text: multiScreen({ ...state, cursor: Number(body.keys[0]) || 1 }), digest: `seq-${rev}` }
    },
  }
  const replyHooks = makeHooks(new Map([[2, current]]))
  const askHooks = makeHooks()
  const panelHooks = makeHooks()
  const rt = loadInlineReplyRuntime(replyHooks, askHooks)
  const props = { target, call: featuresCall, onAnswered: () => {} }

  // Tick Search
  let r = renderCard(rt, replyHooks, askHooks, panelHooks, props)
  findAll(r.panelTree, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-opt'))[0].props.onClick()
  await flush(30)
  r = renderCard(rt, replyHooks, askHooks, panelHooks, props)
  let opts = findAll(r.panelTree, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-opt'))
  assert.deepEqual(opts.map((b) => b.props['aria-pressed']), [true, false, false])

  // Immediately tick Webhooks (<1000ms)
  opts[2].props.onClick()
  await flush(30)
  r = renderCard(rt, replyHooks, askHooks, panelHooks, props)
  opts = findAll(r.panelTree, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-opt'))
  assert.deepEqual(opts.map((b) => b.props['aria-pressed']), [true, false, true])

  // Immediately uncheck Search (<1000ms)
  opts[0].props.onClick()
  await flush(30)
  r = renderCard(rt, replyHooks, askHooks, panelHooks, props)
  opts = findAll(r.panelTree, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-opt'))
  assert.deepEqual(opts.map((b) => b.props['aria-pressed']), [false, false, true])
  assert.deepEqual(sent, [['1'], ['3'], ['1']])
})

// 3. Refusal error shows askRefusalText, keeps terminal ticked truth, and immediately restores controls.
await run('multiSelectRefusalShowsAskRefusalTextAndRecovers', async () => {
  let current = { text: multiScreen(), digest: 'err-0' }
  let failOnce = true
  const sent = []
  const target = {
    key: 'sess-err',
    agent: 'claude',
    screen: async () => current,
    reply: async (body) => {
      sent.push(body.keys)
      if (failOnce) {
        failOnce = false
        throw new ApiError(409, 'menu_unreadable', 'unreadable')
      }
      current = { text: multiScreen({ search: true }), digest: 'err-1' }
    },
  }
  const replyHooks = makeHooks(new Map([[2, current]]))
  const askHooks = makeHooks()
  const panelHooks = makeHooks()
  const rt = loadInlineReplyRuntime(replyHooks, askHooks)
  const props = { target, call: featuresCall, onAnswered: () => {} }

  const r0 = renderCard(rt, replyHooks, askHooks, panelHooks, props)
  const opts0 = findAll(r0.panelTree, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-opt'))
  opts0[0].props.onClick()
  await flush(30)

  const rErr = renderCard(rt, replyHooks, askHooks, panelHooks, props)
  assert.equal(rErr.tree.props['aria-busy'], false, 'busy must clear after refusal')
  const errEl = findAll(rErr.tree, (el) => el.props?.role === 'alert' && el.props?.className?.includes('convo-ask-err-top'))
  assert.equal(errEl.length, 1, 'error banner must be displayed')
  assert.equal(errEl[0].props.children, 'error.menu_unreadable', 'error must use askRefusalText mapping')

  const optsErr = findAll(rErr.panelTree, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-opt'))
  const [goErr] = findAll(rErr.panelTree, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-go'))
  assert.ok(optsErr.every((b) => b.props.disabled === false), 'options must recover to enabled after refusal')
  assert.equal(goErr.props.disabled, false, 'Done must recover to enabled after refusal')
  assert.equal(optsErr[0].props['aria-pressed'], false, 'failed toggle must not appear ticked')

  // Immediately retrying succeeds.
  optsErr[0].props.onClick()
  await flush(30)
  const rOk = renderCard(rt, replyHooks, askHooks, panelHooks, props)
  const optsOk = findAll(rOk.panelTree, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-opt'))
  assert.equal(optsOk[0].props['aria-pressed'], true, 'retry after refusal must succeed')
  assert.deepEqual(sent, [['1'], ['1']])
})

// 4. Single-select AskPanel, default permission card, and Plan/Review Choices all disable
//    and freeze display state while a request is pending, then recover on failure.
await run('singleSelectAndPermissionButtonsDisabledWhilePending', async () => {
  // 4a. Single-select AskPanel with OwnBox
  const singleScreen = [
    '☐ Database',
    '',
    'Which database should the service use?',
    '❯ 1. PostgreSQL',
    '  2. SQLite',
    '  3. Type something.',
    '────────────────────────────────',
    '  4. Chat about this',
    '',
    'Enter to select · ↑/↓ to navigate · Esc to cancel',
  ].join('\n')
  const singleCall = {
    id: 'toolu_single',
    name: 'AskUserQuestion',
    asks: [
      {
        header: 'Database',
        question: 'Which database should the service use?',
        multi: false,
        options: [{ label: 'PostgreSQL' }, { label: 'SQLite' }],
      },
    ],
  }
  let releaseSingle
  const singlePending = new Promise((r) => {
    releaseSingle = r
  })
  const singleSent = []
  const singleTarget = {
    key: 'sess-single',
    agent: 'claude',
    fill: async () => {},
    screen: async () => ({ text: singleScreen, digest: 's0' }),
    reply: async (b) => {
      singleSent.push(b.keys)
      await singlePending
      throw new ApiError(409, 'herdr_busy', 'busy')
    },
  }
  const sReplyHooks = makeHooks(new Map([[2, { text: singleScreen, digest: 's0' }]]))
  const sAskHooks = makeHooks()
  const sPanelHooks = makeHooks()
  const sRt = loadInlineReplyRuntime(sReplyHooks, sAskHooks)
  const sProps = { target: singleTarget, call: singleCall, onAnswered: () => {} }

  const s0 = renderCard(sRt, sReplyHooks, sAskHooks, sPanelHooks, sProps)
  const sOpts0 = findAll(s0.panelTree, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-opt'))
  sOpts0[0].props.onClick()
  await Promise.resolve()
  assert.deepEqual(singleSent, [['1']])

  const sBusy = renderCard(sRt, sReplyHooks, sAskHooks, sPanelHooks, sProps)
  assert.equal(sBusy.tree.props['aria-busy'], true)
  const sOptsBusy = findAll(sBusy.panelTree, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-opt'))
  assert.ok(sOptsBusy.every((b) => b.props.disabled === true), 'single-select options must be disabled while pending')
  const [ownBoxEl] = findAll(sBusy.panelTree, (el) => el.type === sRt.OwnBox)
  assert.equal(ownBoxEl.props.busy, true, 'OwnBox must receive busy=true while pending')
  const obHooks = makeHooks()
  const obRt = loadAskCardRuntime(obHooks)
  const obTree = obRt.OwnBox(ownBoxEl.props)
  assert.equal(findAll(obTree, (el) => el.type === 'input')[0].props.disabled, true, 'OwnBox input must be disabled while pending')
  assert.equal(findAll(obTree, (el) => el.type === 'button')[0].props.disabled, true, 'OwnBox submit must be disabled while pending')
  sOptsBusy[1].props.onClick()
  assert.equal(singleSent.length, 1, 'second single-select click while pending must not send')

  releaseSingle()
  await flush(30)
  const sAfter = renderCard(sRt, sReplyHooks, sAskHooks, sPanelHooks, sProps)
  assert.equal(sAfter.tree.props['aria-busy'], false)
  const sErr = findAll(sAfter.tree, (el) => el.props?.role === 'alert' && el.props?.className?.includes('convo-ask-err-top'))
  assert.equal(sErr[0].props.children, 'herdr.busy', 'herdr_busy refusal must display askRefusalText')

  // 4b. Default permission card (InlineReply fallback)
  let releasePerm
  const permPending = new Promise((r) => {
    releasePerm = r
  })
  const permSent = []
  const permScreen = { text: 'Allow bash?\n❯ 1. Yes\n  2. Yes, always\n  3. No', digest: 'p0' }
  const permOpts = [
    { key: '1', label: 'Yes' },
    { key: '2', label: 'Yes, always' },
    { key: '3', label: 'No' },
  ]
  const permTarget = {
    key: 'sess-perm',
    agent: 'claude',
    screen: async () => permScreen,
    reply: async (b) => {
      permSent.push(b.keys)
      await permPending
      throw new ApiError(409, 'busy', 'busy')
    },
  }
  const pReplyHooks = makeHooks(new Map([[2, permScreen]]))
  const pAskHooks = makeHooks()
  const pRt = loadInlineReplyRuntime(pReplyHooks, pAskHooks, { opts: permOpts })

  pReplyHooks.reset()
  pAskHooks.reset()
  const p0 = pRt.InlineReply({ target: permTarget, onAnswered: () => {} })
  assert.equal(p0.props['aria-busy'], false)
  const pBtns0 = findAll(p0, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-opt'))
  pBtns0[0].props.onClick()
  await Promise.resolve()
  assert.deepEqual(permSent, [['1']])

  pReplyHooks.reset()
  pAskHooks.reset()
  const pBusy = pRt.InlineReply({ target: permTarget, onAnswered: () => {} })
  assert.equal(pBusy.props['aria-busy'], true, 'permission card must expose aria-busy=true while pending')
  const pBtnsBusy = findAll(pBusy, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-opt'))
  assert.ok(pBtnsBusy.every((b) => b.props.disabled === true), 'all permission buttons must be disabled while pending')
  // Clicking lasting option 2 while busy must not send nor enter is-confirm state!
  pBtnsBusy[1].props.onClick()
  pReplyHooks.reset()
  pAskHooks.reset()
  const pBusy2 = pRt.InlineReply({ target: permTarget, onAnswered: () => {} })
  const pBtnsBusy2 = findAll(pBusy2, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-opt'))
  assert.equal(pBtnsBusy2[1].props.className.includes('is-confirm'), false, 'clicking lasting permission button while busy must not change display state')
  assert.equal(permSent.length, 1)

  releasePerm()
  await flush(30)
  pReplyHooks.reset()
  pAskHooks.reset()
  const pAfter = pRt.InlineReply({ target: permTarget, onAnswered: () => {} })
  assert.equal(pAfter.props['aria-busy'], false, 'permission card must recover after refusal')
  const pBtnsAfter = findAll(pAfter, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-opt'))
  assert.ok(pBtnsAfter.every((b) => b.props.disabled === false), 'permission buttons must recover to enabled after refusal')

  // 4c. Choices (PlanPanel / ReviewPanel) freezes confirm state while busy
  const cHooks = makeHooks()
  const cRt = loadAskCardRuntime(cHooks)
  let picked = 0
  const cTree1 = cRt.Choices({
    digest: 'c0',
    options: [{ n: 1, label: 'Yes, always allow' }],
    busy: true,
    onPick: () => picked++,
  })
  const [cBtn1] = findAll(cTree1, (el) => el.type === 'button')
  assert.equal(cBtn1.props.disabled, true)
  cBtn1.props.onClick()
  cHooks.reset()
  const cTree2 = cRt.Choices({
    digest: 'c0',
    options: [{ n: 1, label: 'Yes, always allow' }],
    busy: true,
    onPick: () => picked++,
  })
  const [cBtn2] = findAll(cTree2, (el) => el.type === 'button')
  assert.equal(cBtn2.props.className.includes('is-confirm'), false, 'Choices must not mutate confirm outline while busy')
  assert.equal(picked, 0)
})

// 5. ReplyDialog modal disables choices, input, Enter, and Esc while pending,
//    sets aria-busy on Dialog, ignores rapid clicks, and recovers on refusal.
await run('replyDialogDisablesWhilePendingAndRecoversOnError', async () => {
  let releaseReply
  const pending = new Promise((r) => {
    releaseReply = r
  })
  const sent = []
  const dlgScreen = { text: 'Allow bash?\n❯ 1. Yes\n  2. Yes, always\n  3. No', digest: 'dlg-0' }
  const dlgOpts = [
    { key: '1', label: 'Yes' },
    { key: '2', label: 'Yes, always' },
    { key: '3', label: 'No' },
  ]
  const dlgTarget = {
    key: 'sess-dlg pane-1',
    agent: 'claude',
    screen: async () => dlgScreen,
    reply: async (b) => {
      sent.push(b.keys)
      await pending
      throw new ApiError(409, 'busy', 'busy')
    },
  }
  const dlgHooks = makeHooks(new Map([[0, dlgScreen]]))
  const dlgCode = [
    transpileDecl(replyFile, 'useReply'),
    transpileDecl(replyFile, 'useConfirm'),
    transpileDecl(replyFile, 'ReplyDialog'),
  ].join('\n')
  const DialogStub = (p) => React.createElement('DialogStub', p, p.children)
  const dlgEnv = {
    React,
    ...dlgHooks,
    t: (k) => k,
    useToast: () => () => {},
    Dialog: DialogStub,
    MessageCircleReply: () => null,
    RotateCw: () => null,
    LoadError: () => null,
    Asked: () => null,
    ScreenText: () => null,
    trimPlainLines: (ls) => ls,
    herdrTarget: () => dlgTarget,
    readSessionsNow: () => {},
    useWhenGone: () => ({ back() {}, gone() {} }),
    getReplyDraft: () => '',
    keepReplyDraft: () => {},
    choices: () => dlgOpts,
    codexAsk: () => null,
    codexMenu: () => ({ out: [], top: -1, scrolled: false }),
    refineCodexChoices: (opts) => opts,
    isNonToolStartupMenu: () => false,
    terminalOnlyStartupReason: () => null,
    escActionOf: () => 'reject',
    escLabelKey: () => 'convo.pressEsc',
    escActionLabel: (_a, fb) => fb || 'convo.pressEsc',
    codexQuestionKey: () => null,
    devinAsk: () => null,
    question: () => 'Allow bash?',
    questionText: (q) => q,
    promptBlock: () => null,
    folds: () => false,
    choiceText: (l) => ({ text: l }),
    lasting: (l) => (/always/i.test(l) ? 'rule' : ''),
    shownLines: 40,
    codexAnswerWith: () => new Promise(() => {}),
    normalizeInlineText: (s) => s.replace(/[\r\n\t]+/g, ' '),
    askRefusalText: (e) => `refused:${e.code}`,
    isRefusalRecorded: (e) => e instanceof ApiError && e.extra?.refusal_recorded === true,
    appendRefusalRecorded: (text, recorded) => (recorded ? `${text} [recorded]` : text),
    isCorraldUnknownResult: () => false,
    isPaneOwnershipErrorCode,
    isAskCooldownActive,
    classifyNotWaitingScreen,
    ApiError,
    errorText: (e) => (e instanceof ApiError ? `error.${e.code}` : e?.message || 'error.internal'),
    CodexNotAsShown: class CodexNotAsShown extends Error {},
    shouldShowReadonlyApproval,
    ReadonlyApprovalCard,
    MaybeAnswered: class MaybeAnswered extends Error {},
    keepShown: (s) => s,
    promptRegionLines: (t) => t.split('\n'), promptRegion: (t) => ({ lines: t.split('\n'), found: false }),
    screenColsOf: () => 80,
    textCols: (t) => [...t].length,
    isSolidPureRule: (l) => /^─{3,}\s*$/.test(l),
    document: { visibilityState: 'visible', hidden: false },
    window: { setTimeout, clearTimeout },
    shouldShowReadonlyApproval,
    ReadonlyApprovalCard,
  }
  const { ReplyDialog } = new Function('env', `with (env) {\n${dlgCode}\nreturn { ReplyDialog }\n}`)(dlgEnv)
  const dlgProps = { sessionId: 's1', agent: { pane_id: 'p1', agent: 'claude' }, onClose: () => {} }

  dlgHooks.reset()
  const d0 = ReplyDialog(dlgProps)
  assert.equal(d0.props.dialogProps['aria-busy'], false)
  const c0 = findAll(d0, (el) => el.type === 'button' && el.props.className?.includes('reply-choice'))
  c0[0].props.onClick()
  await Promise.resolve()
  assert.deepEqual(sent, [['1']])

  dlgHooks.reset()
  const dBusy = ReplyDialog(dlgProps)
  assert.equal(dBusy.props.dialogProps['aria-busy'], true, 'ReplyDialog must set aria-busy=true while pending')
  const cBusy = findAll(dBusy, (el) => el.type === 'button' && el.props.className?.includes('reply-choice'))
  assert.ok(cBusy.every((b) => b.props.disabled === true), 'ReplyDialog choices must be disabled while pending')
  const [inputBusy] = findAll(dBusy, (el) => el.type === 'input')
  assert.equal(inputBusy.props.disabled, true, 'ReplyDialog input must be disabled while pending')
  const keyBtnsBusy = findAll(dBusy, (el) => el.type === 'button' && (el.props.children === 'reply.enter' || el.props.children === 'reply.esc'))
  assert.equal(keyBtnsBusy.length, 2)
  assert.ok(keyBtnsBusy.every((b) => b.props.disabled === true), 'ReplyDialog Enter/Esc must be disabled while pending')
  // Rapid click while pending must not send or enter confirm outline
  c0[1].props.onClick()
  cBusy[1].props.onClick()
  assert.equal(sent.length, 1)

  releaseReply()
  await flush(30)
  dlgHooks.reset()
  const dAfter = ReplyDialog(dlgProps)
  assert.equal(dAfter.props.dialogProps['aria-busy'], false, 'ReplyDialog must recover after refusal')
  const cAfter = findAll(dAfter, (el) => el.type === 'button' && el.props.className?.includes('reply-choice'))
  assert.ok(cAfter.every((b) => b.props.disabled === false), 'ReplyDialog choices must re-enable after refusal')
})

// 6. Busy CSS rules exist for both InlineReply (.convo-ask) and ReplyDialog (.reply-dialog)
//    and reuse existing CSS theme variables.
await run('busyStylesUseExistingThemeVariables', () => {
  const termCss = readSrc('../src/styles/terminal.css')
  const appCss = readSrc('../src/styles/app.css')
  assert.match(termCss, /\.convo-ask\[aria-busy='true'\]\s*\{\s*cursor:\s*progress;\s*\}/)
  assert.match(termCss, /\.convo-ask\[aria-busy='true'\]\s*\.convo-ask-opt:disabled\s*\{\s*color:\s*var\(--term-fg-3\);\s*\}/)
  assert.match(appCss, /\.reply-dialog\[aria-busy='true'\]\s*\{\s*cursor:\s*progress;\s*\}/)
  assert.match(appCss, /\.reply-dialog\[aria-busy='true'\]\s*\.reply-choice:disabled\s*\{\s*color:\s*var\(--fg-3\);\s*\}/)
})

// 7. Review2 Item 11: multi-select Continue sends navigation Downs onto Submit,
//    then Enter fails with 409 check_failed -> card says that only the cursor moved, and can still be answered.
await run('r3Item11MultiSelectNavThenCheckFailedStaysAnswerable', async () => {
  const startScr = multiScreen({ search: true })
  const onSubmitScr = startScr
    .replace('❯ 1. [✔] Search', '  1. [✔] Search')
    .replace('     Submit', '❯    Submit')
  let cur = { text: startScr, digest: 'nav-0' }
  const sent = []
  const target = {
    key: 'sess-nav11',
    agent: 'claude',
    screen: async () => cur,
    reply: async (body) => {
      sent.push(body.keys)
      if (body.keys?.every((k) => k === 'down')) {
        cur = { text: onSubmitScr, digest: 'nav-1' }
        return
      }
      throw new ApiError(409, 'check_failed', 'could not verify the agent in this pane; nothing was sent')
    },
  }
  const replyHooks = makeHooks(new Map([[2, cur]]))
  const askHooks = makeHooks()
  const panelHooks = makeHooks()
  const rt = loadInlineReplyRuntime(replyHooks, askHooks)
  const props = { target, call: featuresCall, onAnswered: () => {} }

  const r0 = renderCard(rt, replyHooks, askHooks, panelHooks, props)
  const [goBtn] = findAll(r0.panelTree, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-go'))
  goBtn.props.onClick()
  await flush(40)

  assert.deepEqual(sent, [['down', 'down', 'down', 'down'], ['enter']])
  const rErr = renderCard(rt, replyHooks, askHooks, panelHooks, props)
  const errEl = findAll(rErr.tree, (el) => el.props?.role === 'alert' && el.props?.className?.includes('convo-ask-err-top'))
  assert.equal(errEl.length, 1, 'error banner must be displayed')
  assert.match(String(errEl[0].props.children), /reply\.movedNote/, 'says that the cursor moved')
  const [again] = findAll(rErr.panelTree, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-go'))
  assert.ok(again && !again.props.disabled, 'the question can still be answered on the card')
})

if (failures.length) {
  console.error(`askBusy: ${failures.length} test(s) failed:`)
  for (const f of failures) console.error(' -', f)
  process.exit(1)
}
console.log('askBusy: all tests passed')
