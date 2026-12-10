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
const askScreenUrl = toDataUrl(readSrc('../src/terminal/askScreen.ts').replace("'./screenDecor'", JSON.stringify(screenDecorUrl)))
const menuUrl = toDataUrl(readSrc('../src/terminal/menu.ts').replace("'./screenDecor'", JSON.stringify(screenDecorUrl)))
const askGuardSrc = readSrc('../src/terminal/askGuard.ts')
  .replace("'./askScreen'", JSON.stringify(askScreenUrl))
  .replace("'./menu'", JSON.stringify(menuUrl))
const busyCodeUrl = toDataUrl(readSrc('../src/terminal/busyCode.ts'))
const askHoldUrl = toDataUrl(readSrc('../src/terminal/askHold.ts'))

const { askLead, readAskScreen, reviewAsDrawn, sameLoose, sameWords } = await import(askScreenUrl)
const { choices, promptBlock, question } = await import(menuUrl)
const { isAskCooldownActive, classifyNotWaitingScreen, resolveAskAnswerKey } = await import(toDataUrl(askGuardSrc))
const { isPaneOwnershipErrorCode } = await import(busyCodeUrl)
const { ASK_HOLD_MS, ASK_HOLD_POLL_DELAYS, initialAskHold, resolveAskHold } = await import(askHoldUrl)

class ApiError extends Error {
  constructor(status, code, message, extra = {}) {
    super(message || code)
    this.status = status
    this.code = code
    this.extra = extra
  }
}

// ============================================================================
// Fixtures (based on real Claude Code 2.1.332 AskUserQuestion screens)
// ============================================================================

const reviewFullText = [
  '',
  '',
  '❯ plan tonight',
  '',
  '──────────────────────────────────────────────────────────────────────────────────────────────────',
  '←  ☒ 今晚范围  ☒ 可见变化  ✔ Submit  →',
  '',
  'Review your answers',
  '',
  ' │ ● 今晚的范围：窗口一前做整库备份（出问题停写、恢复整库、回滚到现版本，中断约 10-15',
  ' │   分钟，丢失备份后的写入但可补录），今晚做窗口一、二、三和窗口四到',
  ' │   pool/off（白名单只观察），不开',
  ' │   pool/on；动手前先用真实备份演练一遍，演练不过就顺延。这样可以吗？',
  '   → 可以，按这个范围（推荐）',
  ' │ ● 以下变化写死在这一版代码里，部署后普通用户会看到：金额改美元显示（7.3）；下线钱包、兑换、订阅',
  ' │   、Midjourney、Playground、数据看板页面；模型价格接口要求登录；CYY 成员不能再改管理员发的密钥',
  ' │   ；第三阶段起「改账号分组」停用；协议转换对少数异常请求的报错变化。怎么处理？',
  '   → 接受，照常上线',
  '',
  '❯ 1. Submit answers',
  '  2. Cancel',
].join('\n')

// Half-drawn review frame A: only the top half before "Review your answers" (triggers waitingPaint -> common.loading).
const reviewTopHalfText = [
  '',
  '',
  '❯ plan tonight',
  '',
  '──────────────────────────────────────────────────────────────────────────────────────────────────',
  '←  ☒ 今晚范围  ☒ 可见变化  ✔ Submit  →',
].join('\n')

// Half-drawn review frame B: menu lines and footer cut off (has "Review your answers" + answers, no 1./2. menu).
const reviewNoMenuText = reviewFullText.split('\n').slice(0, 18).join('\n')

const questionTab1Text = [
  '──────────────────────────────────────────────────────────────────────────────────────────────────',
  '←  ☐ 今晚范围  ☐ 可见变化  ✔ Submit  →',
  '',
  '今晚的范围这样可以吗？',
  '',
  '❯ 1. 可以，按这个范围（推荐）',
  '     做窗口一到四到 pool/off',
  '  2. 缩减范围',
  '     只做窗口一和二',
  '  3. Type something.',
  '',
  'Enter to select · ↑/↓ to navigate · Esc to cancel',
].join('\n')

// Half-drawn question frame A: only top half before options/footer (triggers waitingPaint -> common.loading).
const questionTopHalfText = [
  '──────────────────────────────────────────────────────────────────────────────────────────────────',
  '←  ☐ 今晚范围  ☐ 可见变化  ✔ Submit  →',
  '',
  '今晚的范围这样可以吗？',
].join('\n')

// Half-drawn question frame B: options 1-2 drawn, missing "3. Type something." and footer.
const questionTruncatedOptsText = [
  '──────────────────────────────────────────────────────────────────────────────────────────────────',
  '←  ☐ 今晚范围  ☐ 可见变化  ✔ Submit  →',
  '',
  '今晚的范围这样可以吗？',
  '',
  '❯ 1. 可以，按这个范围（推荐）',
  '  2. 缩减范围',
].join('\n')

const askCall = {
  id: 'toolu_ask_1',
  name: 'AskUserQuestion',
  done: false,
  asks: [
    {
      header: '今晚范围',
      question: '今晚的范围这样可以吗？',
      multi: false,
      options: [
        { label: '可以，按这个范围（推荐）', description: '做窗口一到四到 pool/off' },
        { label: '缩减范围', description: '只做窗口一和二' },
      ],
    },
    {
      header: '可见变化',
      question: '以下变化写死在这一版代码里，怎么处理？',
      multi: false,
      options: [
        { label: '接受，照常上线' },
        { label: '先暂缓' },
      ],
    },
  ],
}

// Sanity check that our fixtures parse as expected.
{
  const rr = readAskScreen(reviewFullText)
  assert.equal(rr.kind, 'review', 'full review fixture must parse as review')
  assert.equal(rr.answers.length, 2, 'full review fixture must have 2 answers')
  assert.equal(reviewAsDrawn(rr), true, 'full review fixture must satisfy reviewAsDrawn')
  assert.equal(readAskScreen(reviewTopHalfText).kind, 'unknown', 'top-half review must be unknown')
  assert.equal(readAskScreen(reviewNoMenuText).kind, 'unknown', 'menu-cut review must be unknown')

  const qr = readAskScreen(questionTab1Text)
  assert.equal(qr.kind, 'question', 'tab 1 question fixture must parse as question')
  assert.equal(readAskScreen(questionTopHalfText).kind, 'unknown', 'top-half question must be unknown')
  assert.equal(readAskScreen(questionTruncatedOptsText).kind, 'unknown', 'truncated-opts question must be unknown')
}

// ============================================================================
// Part 1: Pure resolveAskHold state machine tests
// ============================================================================
{
  assert.equal(ASK_HOLD_MS, 1500)
  assert.ok(ASK_HOLD_POLL_DELAYS.length >= 3, 'hold must poll several times during the hold window')
  assert.ok(
    ASK_HOLD_POLL_DELAYS.every((ms) => ms > 0 && ms < ASK_HOLD_MS),
    'all hold poll delays must fall within the hold window',
  )

  const rev1 = { text: reviewFullText, digest: 'dig-rev-1', instance_id: 'inst-rev-1' }
  const rev2 = { text: reviewFullText + '\n', digest: 'dig-rev-2', instance_id: 'inst-rev-1' }
  const half1 = { text: reviewTopHalfText, digest: 'dig-half-1', instance_id: 'inst-rev-1' }
  const half2 = { text: reviewNoMenuText, digest: 'dig-half-2', instance_id: 'inst-rev-1' }
  const perm = { text: 'Bash command\nDo you want to proceed?\n1. Yes\n2. No', digest: 'dig-perm', instance_id: 'inst-perm' }

  // 1a. First opening (no recognized frame yet): unrecognized frame is NOT held.
  let st = initialAskHold('@100')
  let r = resolveAskHold(st, {
    paintKey: '@100',
    screen: half1,
    frameKind: 'unrecognized',
    activeCallId: 'toolu_ask_1',
    doneCallKey: null,
    invalidate: false,
    now: 1000,
  })
  assert.equal(r.holding, false)
  assert.equal(r.screen, half1)
  st = r.state

  // 1b. Recognized review arrives -> stored as held.
  r = resolveAskHold(st, {
    paintKey: '@100',
    screen: rev1,
    frameKind: 'ask',
    activeCallId: 'toolu_ask_1',
    doneCallKey: null,
    invalidate: false,
    now: 1200,
  })
  assert.equal(r.holding, false)
  assert.equal(r.screen, rev1)
  st = r.state

  // 1c. Half-drawn frame arrives -> holds rev1 (preserving its digest & instance_id).
  r = resolveAskHold(st, {
    paintKey: '@100',
    screen: half1,
    frameKind: 'unrecognized',
    activeCallId: 'toolu_ask_1',
    doneCallKey: null,
    invalidate: false,
    now: 1700,
  })
  assert.equal(r.holding, true)
  assert.equal(r.screen, rev1)
  assert.equal(r.screen.digest, 'dig-rev-1')
  assert.equal(r.screen.instance_id, 'inst-rev-1')
  assert.equal(r.remainingMs, ASK_HOLD_MS)
  st = r.state

  // Another unrecognized read 600ms later still holds rev1 and does not reset unrecognizedSince.
  r = resolveAskHold(st, {
    paintKey: '@100',
    screen: half2,
    frameKind: 'unrecognized',
    activeCallId: 'toolu_ask_1',
    doneCallKey: null,
    invalidate: false,
    now: 2300,
  })
  assert.equal(r.holding, true)
  assert.equal(r.screen, rev1)
  assert.equal(r.remainingMs, ASK_HOLD_MS - 600)
  st = r.state

  // 1d. Recognized review frame arrives -> exits hold and updates to rev2.
  r = resolveAskHold(st, {
    paintKey: '@100',
    screen: rev2,
    frameKind: 'ask',
    activeCallId: 'toolu_ask_1',
    doneCallKey: null,
    invalidate: false,
    now: 2500,
  })
  assert.equal(r.holding, false)
  assert.equal(r.screen, rev2)
  assert.equal(r.state.unrecognizedSince, null)
  st = r.state

  // 1e. Unrecognized frames lasting >= ASK_HOLD_MS -> hold expires, raw screen returned.
  r = resolveAskHold(st, {
    paintKey: '@100',
    screen: half1,
    frameKind: 'unrecognized',
    activeCallId: 'toolu_ask_1',
    doneCallKey: null,
    invalidate: false,
    now: 3000,
  })
  assert.equal(r.holding, true)
  assert.equal(r.screen, rev2)
  st = r.state

  r = resolveAskHold(st, {
    paintKey: '@100',
    screen: half2,
    frameKind: 'unrecognized',
    activeCallId: 'toolu_ask_1',
    doneCallKey: null,
    invalidate: false,
    now: 3000 + ASK_HOLD_MS - 1,
  })
  assert.equal(r.holding, true)
  assert.equal(r.screen, rev2)
  st = r.state

  r = resolveAskHold(st, {
    paintKey: '@100',
    screen: half2,
    frameKind: 'unrecognized',
    activeCallId: 'toolu_ask_1',
    doneCallKey: null,
    invalidate: false,
    now: 3000 + ASK_HOLD_MS,
  })
  assert.equal(r.holding, false)
  assert.equal(r.screen, half2)
  assert.equal(r.state.expired, true)
  st = r.state

  // Subsequent unrecognized frames stay expired.
  r = resolveAskHold(st, {
    paintKey: '@100',
    screen: half1,
    frameKind: 'unrecognized',
    activeCallId: 'toolu_ask_1',
    doneCallKey: null,
    invalidate: false,
    now: 3000 + ASK_HOLD_MS + 500,
  })
  assert.equal(r.holding, false)
  assert.equal(r.screen, half1)
  st = r.state

  // A later recognized frame clears expired and can hold again.
  r = resolveAskHold(st, {
    paintKey: '@100',
    screen: rev1,
    frameKind: 'ask',
    activeCallId: 'toolu_ask_1',
    doneCallKey: null,
    invalidate: false,
    now: 6000,
  })
  assert.equal(r.holding, false)
  assert.equal(r.state.expired, false)
  st = r.state

  // 1f. Hold ends immediately when paintKey changes.
  r = resolveAskHold(st, {
    paintKey: '@200',
    screen: half1,
    frameKind: 'unrecognized',
    activeCallId: 'toolu_ask_1',
    doneCallKey: null,
    invalidate: false,
    now: 6100,
  })
  assert.equal(r.holding, false)
  assert.equal(r.screen, half1)

  // 1g. Hold ends immediately when the backing log call becomes done.
  st = resolveAskHold(initialAskHold('@100'), {
    paintKey: '@100',
    screen: rev1,
    frameKind: 'ask',
    activeCallId: 'toolu_ask_1',
    doneCallKey: null,
    invalidate: false,
    now: 7000,
  }).state
  r = resolveAskHold(st, {
    paintKey: '@100',
    screen: half1,
    frameKind: 'unrecognized',
    activeCallId: null,
    doneCallKey: 'toolu_ask_1',
    invalidate: false,
    now: 7100,
  })
  assert.equal(r.holding, false)
  assert.equal(r.screen, half1)

  // 1h. Auto-mode screen-drawn hold ends when a new AskUserQuestion call completes,
  //     but stays held while an older already-done call remains unchanged.
  st = resolveAskHold(initialAskHold('@300'), {
    paintKey: '@300',
    screen: rev1,
    frameKind: 'ask',
    activeCallId: null,
    doneCallKey: 'toolu_old',
    invalidate: false,
    now: 8000,
  }).state
  r = resolveAskHold(st, {
    paintKey: '@300',
    screen: half1,
    frameKind: 'unrecognized',
    activeCallId: null,
    doneCallKey: 'toolu_old',
    invalidate: false,
    now: 8100,
  })
  assert.equal(r.holding, true, 'unchanged older done call must not break screen-drawn hold')
  assert.equal(r.screen, rev1)
  st = r.state
  r = resolveAskHold(st, {
    paintKey: '@300',
    screen: half1,
    frameKind: 'unrecognized',
    activeCallId: null,
    doneCallKey: 'toolu_new_done',
    invalidate: false,
    now: 8200,
  })
  assert.equal(r.holding, false, 'newly completed AskUserQuestion call must end screen-drawn hold')
  assert.equal(r.screen, half1)

  // 1i. Hold ends immediately on invalidate (not_waiting, sent, changed, unsure).
  st = resolveAskHold(initialAskHold('@400'), {
    paintKey: '@400',
    screen: rev1,
    frameKind: 'ask',
    activeCallId: 'toolu_ask_1',
    doneCallKey: null,
    invalidate: false,
    now: 9000,
  }).state
  r = resolveAskHold(st, {
    paintKey: '@400',
    screen: half1,
    frameKind: 'unrecognized',
    activeCallId: 'toolu_ask_1',
    doneCallKey: null,
    invalidate: true,
    now: 9100,
  })
  assert.equal(r.holding, false)
  assert.equal(r.screen, half1)

  // 1j. Hold ends immediately when another recognized dialog (e.g. permission prompt) arrives.
  st = resolveAskHold(initialAskHold('@500'), {
    paintKey: '@500',
    screen: rev1,
    frameKind: 'ask',
    activeCallId: 'toolu_ask_1',
    doneCallKey: null,
    invalidate: false,
    now: 10000,
  }).state
  r = resolveAskHold(st, {
    paintKey: '@500',
    screen: perm,
    frameKind: 'other',
    activeCallId: 'toolu_ask_1',
    doneCallKey: null,
    invalidate: false,
    now: 10100,
  })
  assert.equal(r.holding, false)
  assert.equal(r.screen, perm)
}

// ============================================================================
// Part 2: InlineReply component tests (review page + question page + safety)
// ============================================================================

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

function makeFakeClock(start = 100_000) {
  let now = start
  let nextId = 1
  const timers = new Map()
  return {
    now: () => now,
    setTimeout(fn, ms = 0) {
      const id = nextId++
      timers.set(id, { id, fn, at: now + Math.max(0, ms) })
      return id
    },
    clearTimeout(id) {
      timers.delete(id)
    },
    pendingCount: () => timers.size,
    advance(ms) {
      const target = now + ms
      while (true) {
        let earliest = null
        for (const t of timers.values()) {
          if (t.at <= target && (!earliest || t.at < earliest.at || (t.at === earliest.at && t.id < earliest.id))) {
            earliest = t
          }
        }
        if (!earliest) break
        timers.delete(earliest.id)
        now = earliest.at
        earliest.fn()
      }
      now = target
    },
  }
}

function makeHooks(initialStates = new Map()) {
  const states = []
  const refs = []
  const effects = []
  let sIdx = 0
  let rIdx = 0
  let eIdx = 0
  let setCalls = 0
  return {
    reset() {
      sIdx = 0
      rIdx = 0
      eIdx = 0
    },
    setCount() {
      return setCalls
    },
    setStateAt(i, v) {
      states[i] = v
    },
    getStateAt(i) {
      return states[i]
    },
    useState(init) {
      const i = sIdx++
      if (i >= states.length) {
        states.push(initialStates.has(i) ? initialStates.get(i) : typeof init === 'function' ? init() : init)
      }
      const set = (v) => {
        setCalls++
        states[i] = typeof v === 'function' ? v(states[i]) : v
      }
      return [states[i], set]
    },
    useRef(init) {
      const i = rIdx++
      if (i >= refs.length) refs.push({ current: init })
      return refs[i]
    },
    useEffect(fn, deps) {
      const i = eIdx++
      const prev = effects[i]
      const changed =
        !prev ||
        !deps ||
        !prev.deps ||
        deps.length !== prev.deps.length ||
        deps.some((d, idx) => !Object.is(d, prev.deps[idx]))
      if (changed) {
        if (prev?.cleanup) prev.cleanup()
        const cleanup = fn()
        effects[i] = { deps, cleanup: typeof cleanup === 'function' ? cleanup : null }
      }
    },
    useLayoutEffect() {},
    useContext() {
      return undefined
    },
    cleanupAll() {
      for (const eff of effects) {
        if (eff?.cleanup) eff.cleanup()
      }
      effects.length = 0
    },
  }
}

const askCardFile = parseTsx('../src/terminal/askCard.tsx')
const replyFile = parseTsx('../src/terminal/ReplyDialog.tsx')

function createInlineHarness({ initialScreen = null, target, clock }) {
  const replyHooks = makeHooks(new Map([[2, initialScreen]]))
  const askHooks = makeHooks()
  const askCode = [
    transpileDecl(askCardFile, 'flat'),
    transpileDecl(askCardFile, 'sameLabel'),
    transpileDecl(askCardFile, 'askOn'),
    transpileDecl(askCardFile, 'screenCall'),
    transpileDecl(askCardFile, 'planOn'),
    transpileDecl(askCardFile, 'sameQ'),
    transpileDecl(askCardFile, 'Unsure'),
    transpileDecl(askCardFile, 'refused'),
    transpileDecl(askCardFile, 'within'),
    transpileDecl(askCardFile, 'step'),
    transpileDecl(askCardFile, 'askRefusalText'),
    transpileDecl(askCardFile, 'useDrive'),
    transpileDecl(askCardFile, 'at'),
    transpileDecl(askCardFile, 'isScreenChanged'),
    transpileDecl(askCardFile, 'MAX_REFLOW_RETRIES'),
    transpileDecl(askCardFile, 'sameReview'),
    transpileDecl(askCardFile, 'pickReview'),
    transpileDecl(askCardFile, 'pickWithEnter'),
    transpileDecl(askCardFile, 'Choices'),
    transpileDecl(askCardFile, 'ReviewPanel'),
    transpileDecl(askCardFile, 'AskPanel'),
  ].join('\n')

  const askEnv = {
    React,
    ...askHooks,
    t: (k) => k,
    ApiError,
    errorText: (e) => (e instanceof ApiError ? `error.${e.code}` : e?.message || 'error.internal'),
    isCorraldUnknownResult: () => false,
    isPaneOwnershipErrorCode,
    readAskScreen,
    sameLoose,
    sameWords,
    choiceText: (l) => ({ text: l }),
    lasting: () => '',
    Markdown: ({ text }) => React.createElement('div', null, text),
    ToTerminal: () => null,
    OwnBox: () => null,
    AmendBox: () => null,
    cardDrafts: new Map(),
    keepDraft: () => {},
    ownOK: (s) => s.trim().length > 0,
    ownWords: async () => null,
    questionOwn: (n) => n,
    planChange: (n) => n,
    Filled: class Filled extends Error {},
    MaybeSent: class MaybeSent extends Error {},
    NotAsShown: class NotAsShown extends Error {},
    normalizeInlineText: (s) => s.replace(/[\r\n\t]+/g, ' '),
    withAlive: (t) => t,
    sleep: (ms) => new Promise((r) => setTimeout(r, Math.min(ms, 5))),
  }

  const ask = new Function(
    'env',
    `with (env) {\n${askCode}\nreturn { askOn, screenCall, planOn, askRefusalText, useDrive, pickReview, pickWithEnter, ReviewPanel, AskPanel }\n}`,
  )(askEnv)

  const replyCode = [
    transpileDecl(replyFile, 'useReply'),
    transpileDecl(replyFile, 'useConfirm'),
    transpileDecl(replyFile, 'InlineReply'),
  ].join('\n')

  const AskPanelStub = (p) => React.createElement('AskPanelStub', p)
  const ReviewPanelStub = (p) => React.createElement('ReviewPanelStub', p)
  const PlanPanelStub = (p) => React.createElement('PlanPanelStub', p)
  const PanelWindowStub = (p) => React.createElement('PanelWindowStub', p)
  const fakeDate = Object.assign(function (...args) { return new Date(...args) }, { now: () => clock.now() })
  const env = {
    React,
    Fragment: React.Fragment,
    Date: fakeDate,
    setTimeout: clock.setTimeout,
    clearTimeout: clock.clearTimeout,
    ...replyHooks,
    t: (k) => k,
    useToast: () => () => {},
    ShowTerminal: React.createContext(undefined),
    useFreshAsk: () => false,
    readSessionsNow: () => {},
    useWhenGone: () => ({ back() {}, gone() {} }),
    getReplyDraft: () => '',
    keepReplyDraft: () => {},
    choices,
    readAskScreen,
    reviewAsDrawn,
    askLead,
    askOn: ask.askOn,
    askRefusalText: ask.askRefusalText,
    planOn: ask.planOn,
    screenCall: ask.screenCall,
    asksFromScreen: () => false,
    promptBlock,
    codexAsk: () => null,
    codexQuestionKey: () => null,
    codexOptions: (l) => l.map((label) => ({ label })),
    devinAsk: () => null,
    question,
    questionText: (q) => q,
    choiceText: (l) => ({ text: l }),
    lasting: () => '',
    folds: () => false,
    fromLog: () => null,
    agentName: () => 'Claude',
    shownLines: 40,
    isTouchOnly: false,
    useDrive: ask.useDrive,
    useAnswerKeys: () => {},
    AskPanel: AskPanelStub,
    ReviewPanel: ReviewPanelStub,
    PlanPanel: PlanPanelStub,
    AmendBox: () => null,
    PanelWindow: PanelWindowStub,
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
    ASK_HOLD_MS,
    ASK_HOLD_POLL_DELAYS,
    initialAskHold,
    resolveAskHold,
    reportScreenFallback: () => {},
    readNoticeDialog: () => null,
    ApiError,
    errorText: (e) => (e instanceof ApiError ? `error.${e.code}` : e?.message || 'error.internal'),
    NotAsShown: class NotAsShown extends Error {},
    Filled: class Filled extends Error {},
    MaybeSent: class MaybeSent extends Error {},
    CodexNotAsShown: class CodexNotAsShown extends Error {},
    MaybeAnswered: class MaybeAnswered extends Error {},
    keepShown: (s) => s,
    document: { visibilityState: 'visible', hidden: false, activeElement: null },
    window: { setTimeout: clock.setTimeout, clearTimeout: clock.clearTimeout },
  }

  const { InlineReply } = new Function('env', `with (env) {\n${replyCode}\nreturn { InlineReply }\n}`)(env)

  return {
    AskPanelStub,
    ReviewPanelStub,
    PlanPanelStub,
    PanelWindowStub,
    render(props) {
      replyHooks.reset()
      askHooks.reset()
      return InlineReply({ target, onAnswered: () => {}, ...props })
    },
    setScreen(s) {
      replyHooks.setStateAt(2, s)
    },
    setCount() {
      return replyHooks.setCount()
    },
    cleanup() {
      replyHooks.cleanupAll()
    },
  }
}

// ----------------------------------------------------------------------------
// 2a. Review screen -> half-drawn top-only frame -> stays on ReviewPanel with
//     both answers -> recognized frame arrives -> normal -> sustained
//     unrecognized frames past hold -> renders common.loading as today.
// ----------------------------------------------------------------------------
{
  const clock = makeFakeClock(200_000)
  const rev1 = { text: reviewFullText, digest: 'dig-rev-1', instance_id: 'inst-1' }
  const halfTop = { text: reviewTopHalfText, digest: 'dig-half-top', instance_id: 'inst-1' }
  const rev2 = { text: reviewFullText + '\n', digest: 'dig-rev-2', instance_id: 'inst-1' }
  const halfLater = { text: reviewTopHalfText + '\n', digest: 'dig-half-later', instance_id: 'inst-1' }

  let screenLoads = 0
  let nextLoadScreen = halfTop
  const target = {
    key: 'sess-1 %1',
    agent: 'claude',
    live: { sid: 'sess-1', press: () => ({ pane: '%1' }) },
    screen: async () => {
      screenLoads++
      return nextLoadScreen
    },
    reply: async () => {},
  }

  const h = createInlineHarness({ initialScreen: rev1, target, clock })
  const baseProps = { call: askCall, waitSince: 5000 }

  // Initial recognized review frame
  const t0 = h.render(baseProps)
  const [revEl0] = findAll(t0, (el) => el.type === h.ReviewPanelStub)
  assert.ok(revEl0, 'initial frame must render ReviewPanel')
  assert.equal(revEl0.props.shown.answers.length, 2)
  assert.equal(revEl0.props.shown.answers[0].answer, '可以，按这个范围（推荐）')
  assert.equal(revEl0.props.shown.answers[1].answer, '接受，照常上线')
  assert.equal(revEl0.props.digest, 'dig-rev-1')

  // Half-drawn frame arrives 500ms later -> must NOT flash to common.loading;
  // still renders ReviewPanel with both answers and held digest.
  clock.advance(500)
  h.setScreen(halfTop)
  const t1 = h.render(baseProps)
  const [revEl1] = findAll(t1, (el) => el.type === h.ReviewPanelStub)
  assert.ok(revEl1, 'half-drawn top-only frame must keep showing ReviewPanel instead of common.loading')
  assert.equal(revEl1.props.shown.answers.length, 2)
  assert.equal(revEl1.props.shown.answers[0].answer, '可以，按这个范围（推荐）')
  assert.equal(revEl1.props.shown.answers[1].answer, '接受，照常上线')
  assert.equal(revEl1.props.digest, 'dig-rev-1')

  // Hold schedules fast re-reads during the hold window.
  const loadsBefore = screenLoads
  clock.advance(600)
  assert.ok(screenLoads > loadsBefore, 'hold must re-read the terminal while holding an unrecognized frame')

  // Recognized review frame arrives -> normal update, digest updates to rev2.
  h.setScreen(rev2)
  const t2 = h.render(baseProps)
  const [revEl2] = findAll(t2, (el) => el.type === h.ReviewPanelStub)
  assert.ok(revEl2, 'recognized frame must render ReviewPanel normally')
  assert.equal(revEl2.props.digest, 'dig-rev-2')
  assert.equal(revEl2.props.shown.answers.length, 2)

  // Unrecognized frames sustained longer than the hold -> falls back to common.loading as today.
  clock.advance(300)
  nextLoadScreen = halfLater
  h.setScreen(halfLater)
  const t3 = h.render(baseProps)
  assert.ok(findAll(t3, (el) => el.type === h.ReviewPanelStub).length === 1, 'initially held on new unrecognized run')

  clock.advance(ASK_HOLD_MS - 100)
  const t4 = h.render(baseProps)
  assert.ok(findAll(t4, (el) => el.type === h.ReviewPanelStub).length === 1, 'still held just before hold expires')

  const setsBeforeExpire = h.setCount()
  clock.advance(200) // now past ASK_HOLD_MS
  assert.ok(h.setCount() > setsBeforeExpire, 'hold expiry timer must trigger a React state update to re-render')
  const t5 = h.render(baseProps)
  assert.equal(t5.props.className, 'convo-ask-sent', 'after hold expires on top-half frame, must show loading as today')
  assert.equal(t5.props.children, 'common.loading')

  h.cleanup()
}

// ----------------------------------------------------------------------------
// 2b. Review screen -> half-drawn frame with menu & footer cut off -> stays on
//     ReviewPanel with both answers -> past hold -> falls back to PanelWindow.
// ----------------------------------------------------------------------------
{
  const clock = makeFakeClock(300_000)
  const rev1 = { text: reviewFullText, digest: 'dig-rev-b1', instance_id: 'inst-b1' }
  const noMenu = { text: reviewNoMenuText, digest: 'dig-nomenu', instance_id: 'inst-b1' }

  const target = {
    key: 'sess-2 %1',
    agent: 'claude',
    live: { sid: 'sess-2', press: () => ({ pane: '%1' }) },
    screen: async () => noMenu,
    reply: async () => {},
  }

  const h = createInlineHarness({ initialScreen: rev1, target, clock })
  const baseProps = { call: undefined, waitSince: 6000 } // auto-mode screen-drawn review

  const t0 = h.render(baseProps)
  assert.equal(findAll(t0, (el) => el.type === h.ReviewPanelStub).length, 1)

  // Half-drawn review with menu lines cut off arrives -> still shows ReviewPanel with both answers.
  clock.advance(400)
  h.setScreen(noMenu)
  const t1 = h.render(baseProps)
  const [revEl] = findAll(t1, (el) => el.type === h.ReviewPanelStub)
  assert.ok(revEl, 'menu-cut review frame must keep showing ReviewPanel during hold')
  assert.equal(revEl.props.shown.answers.length, 2)
  assert.equal(revEl.props.shown.answers[0].answer, '可以，按这个范围（推荐）')
  assert.equal(revEl.props.shown.answers[1].answer, '接受，照常上线')
  assert.equal(revEl.props.digest, 'dig-rev-b1')

  // Past hold -> falls back to live terminal PanelWindow (today's behavior for "Review your answers" without menu).
  clock.advance(ASK_HOLD_MS + 50)
  const t2 = h.render(baseProps)
  assert.equal(findAll(t2, (el) => el.type === h.ReviewPanelStub).length, 0)
  assert.equal(findAll(t2, (el) => el.type === h.PanelWindowStub).length, 1, 'after hold expires, menu-cut review falls back to PanelWindow as today')

  h.cleanup()
}

// ----------------------------------------------------------------------------
// 2c. Question page (tab 1 shown) -> half-drawn frames (both top-half and
//     truncated options without footer) -> stays on AskPanel -> recognized
//     question -> normal -> sustained unrecognized -> loading as today.
// ----------------------------------------------------------------------------
{
  const clock = makeFakeClock(400_000)
  const q1 = { text: questionTab1Text, digest: 'dig-q1', instance_id: 'inst-q1' }
  const qHalfTop = { text: questionTopHalfText, digest: 'dig-q-top', instance_id: 'inst-q1' }
  const qHalfOpts = { text: questionTruncatedOptsText, digest: 'dig-q-opts', instance_id: 'inst-q1' }
  const q1Fresh = { text: questionTab1Text + '\n', digest: 'dig-q1-fresh', instance_id: 'inst-q1' }

  const target = {
    key: 'sess-3 %1',
    agent: 'claude',
    live: { sid: 'sess-3', press: () => ({ pane: '%1' }) },
    screen: async () => qHalfTop,
    reply: async () => {},
  }

  const h = createInlineHarness({ initialScreen: q1, target, clock })
  const baseProps = { call: askCall, waitSince: 7000 }

  // Tab 1 shown
  const t0 = h.render(baseProps)
  const [askEl0] = findAll(t0, (el) => el.type === h.AskPanelStub)
  assert.ok(askEl0, 'initial tab 1 frame must render AskPanel')
  assert.equal(askEl0.props.index, 0)
  assert.equal(askEl0.props.shown.question, '今晚的范围这样可以吗？')

  // Half-drawn top-only question frame -> still shows AskPanel tab 1
  clock.advance(300)
  h.setScreen(qHalfTop)
  const t1 = h.render(baseProps)
  const [askEl1] = findAll(t1, (el) => el.type === h.AskPanelStub)
  assert.ok(askEl1, 'top-half question frame must keep showing AskPanel')
  assert.equal(askEl1.props.index, 0)
  assert.equal(askEl1.props.shown.question, '今晚的范围这样可以吗？')

  // Half-drawn truncated-options question frame (missing Type something & footer) -> still shows AskPanel tab 1
  clock.advance(300)
  h.setScreen(qHalfOpts)
  const t2 = h.render(baseProps)
  const [askEl2] = findAll(t2, (el) => el.type === h.AskPanelStub)
  assert.ok(askEl2, 'truncated-options question frame must keep showing AskPanel')
  assert.equal(askEl2.props.index, 0)

  // Recognized question frame arrives -> recovers normally
  clock.advance(200)
  h.setScreen(q1Fresh)
  const t3 = h.render(baseProps)
  assert.equal(findAll(t3, (el) => el.type === h.AskPanelStub).length, 1)

  // Sustained unrecognized frames past hold -> falls back to common.loading as today
  clock.advance(200)
  h.setScreen(qHalfTop)
  h.render(baseProps)
  clock.advance(ASK_HOLD_MS + 50)
  const t4 = h.render(baseProps)
  assert.equal(t4.props.className, 'convo-ask-sent')
  assert.equal(t4.props.children, 'common.loading')

  h.cleanup()

  // Also verify auto-mode (screen-drawn, call=undefined) question page holds across a half-drawn frame.
  const clockAuto = makeFakeClock(450_000)
  const hAuto = createInlineHarness({ initialScreen: q1, target, clock: clockAuto })
  const autoProps = { call: undefined, waitSince: 7500 }
  assert.equal(findAll(hAuto.render(autoProps), (el) => el.type === hAuto.AskPanelStub).length, 1)
  clockAuto.advance(300)
  hAuto.setScreen(qHalfTop)
  const tAutoHeld = hAuto.render(autoProps)
  assert.equal(findAll(tAutoHeld, (el) => el.type === hAuto.AskPanelStub).length, 1, 'auto-mode screen-drawn question must hold across half-drawn frame')
  hAuto.cleanup()
}

// ----------------------------------------------------------------------------
// 2d. Safety: actions taken on the held card (both drive() and Esc cancel)
//     must send the HELD screen's digest & instance_id, never the half-drawn one.
// ----------------------------------------------------------------------------
{
  const clock = makeFakeClock(500_000)
  const revHeld = { text: reviewFullText, digest: 'dig-held-safe', instance_id: 'inst-held-safe' }
  const halfBad = { text: reviewTopHalfText, digest: 'dig-half-bad', instance_id: 'inst-half-bad' }
  const replies = []

  const target = {
    key: 'sess-4 %1',
    agent: 'claude',
    screen: async () => halfBad,
    reply: async (body) => {
      replies.push(body)
      // Simulate gateway refusing because live screen moved on.
      throw new ApiError(409, 'prompt_changed', 'prompt changed')
    },
  }

  const h = createInlineHarness({ initialScreen: revHeld, target, clock })
  const baseProps = { call: askCall, waitSince: 8000 }

  // Render recognized review, then switch rawScreen to half-drawn frame (now holding revHeld).
  h.render(baseProps)
  clock.advance(200)
  h.setScreen(halfBad)
  const tHeld = h.render(baseProps)
  const [revEl] = findAll(tHeld, (el) => el.type === h.ReviewPanelStub)
  assert.ok(revEl, 'must be showing held ReviewPanel')

  // 1) Action through drive(): must receive revHeld (held digest & instance_id).
  let drivenScreen = null
  revEl.props.drive(async (now) => {
    drivenScreen = now
    await target.reply({ digest: now.digest, instance_id: now.instance_id, keys: ['enter'] })
    return null
  })
  await new Promise((r) => setTimeout(r, 10))
  assert.equal(drivenScreen?.digest, 'dig-held-safe', 'drive() must run against held screen digest')
  assert.equal(drivenScreen?.instance_id, 'inst-held-safe', 'drive() must run against held screen instance_id')
  assert.equal(replies[0]?.digest, 'dig-held-safe')
  assert.equal(replies[0]?.instance_id, 'inst-held-safe')
  // After gateway refusal + reload returning halfBad, hold must be dropped rather than clinging to the refused screen.
  const tAfterRefusal = h.render(baseProps)
  assert.equal(findAll(tAfterRefusal, (el) => el.type === h.ReviewPanelStub).length, 0, 'refused action must drop hold on reload')

  h.cleanup()

  // 2) Action through Esc button on held card: must also send held digest & instance_id.
  const clock2 = makeFakeClock(510_000)
  const escReplies = []
  const target2 = {
    key: 'sess-4b %1',
    agent: 'claude',
    screen: async () => halfBad,
    reply: async (body) => {
      escReplies.push(body)
      throw new ApiError(409, 'screen_changed', 'screen changed')
    },
  }
  const h2 = createInlineHarness({ initialScreen: revHeld, target: target2, clock: clock2 })
  h2.render(baseProps)
  clock2.advance(200)
  h2.setScreen(halfBad)
  const tHeld2 = h2.render(baseProps)
  const escBtn = findAll(tHeld2, (el) => el.type === 'button' && el.props.children === 'convo.pressEscCancel')[0]
  assert.ok(escBtn, 'structured card must have Esc cancel button')
  escBtn.props.onClick()
  await new Promise((r) => setTimeout(r, 10))
  assert.equal(escReplies.length, 1)
  assert.equal(escReplies[0].digest, 'dig-held-safe', 'Esc cancel must send held screen digest')
  assert.equal(escReplies[0].instance_id, 'inst-held-safe', 'Esc cancel must send held screen instance_id')
  assert.deepEqual(escReplies[0].keys, ['esc'])

  h2.cleanup()
}

// ----------------------------------------------------------------------------
// 2e. Wait ends immediately when paintKey changes or call.done flips true;
//     first opening with no recognized frame keeps today's loading behavior.
// ----------------------------------------------------------------------------
{
  const clock = makeFakeClock(600_000)
  const rev1 = { text: reviewFullText, digest: 'dig-rev-e1', instance_id: 'inst-e1' }
  const halfTop = { text: reviewTopHalfText, digest: 'dig-half-e1', instance_id: 'inst-e1' }
  const target = {
    key: 'sess-5 %1',
    agent: 'claude',
    screen: async () => halfTop,
    reply: async () => {},
  }

  // First opening with unrecognized frame -> common.loading immediately.
  const hFirst = createInlineHarness({ initialScreen: halfTop, target, clock })
  const tFirst = hFirst.render({ call: askCall, waitSince: 9000 })
  assert.equal(tFirst.props.className, 'convo-ask-sent')
  assert.equal(tFirst.props.children, 'common.loading')
  hFirst.cleanup()

  // paintKey change ends hold immediately.
  const hWait = createInlineHarness({ initialScreen: rev1, target, clock })
  hWait.render({ call: askCall, waitSince: 9000 })
  clock.advance(200)
  hWait.setScreen(halfTop)
  assert.equal(findAll(hWait.render({ call: askCall, waitSince: 9000 }), (el) => el.type === hWait.ReviewPanelStub).length, 1)
  const tNewWait = hWait.render({ call: askCall, waitSince: 9999 })
  assert.equal(tNewWait.props.children, 'common.loading', 'changing paintKey must end hold immediately')
  hWait.cleanup()

  // call.done becoming true ends hold immediately.
  const hDone = createInlineHarness({ initialScreen: rev1, target, clock })
  hDone.render({ call: askCall, waitSince: 9000 })
  clock.advance(200)
  hDone.setScreen(halfTop)
  assert.equal(findAll(hDone.render({ call: askCall, waitSince: 9000 }), (el) => el.type === hDone.ReviewPanelStub).length, 1)
  const tDone = hDone.render({ call: { ...askCall, done: true }, waitSince: 9000 })
  assert.equal(tDone.props.children, 'common.loading', 'call.done flipping true must end hold immediately')
  hDone.cleanup()
}

console.log('askHold: all tests passed')
