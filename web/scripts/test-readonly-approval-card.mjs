import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript-api'

function toDataUrl(tsSource, isTsx = false) {
  const { outputText } = ts.transpileModule(tsSource, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(isTsx ? { jsx: ts.JsxEmit.React } : {}),
    },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

// Stub browser globals so i18n.ts can be imported directly in Node.
let currentLang = 'zh-CN'
globalThis.localStorage = {
  getItem: (k) => (k === 'corral.lang' ? currentLang : null),
  setItem: () => {},
  removeItem: () => {},
}
Object.defineProperty(globalThis, 'navigator', {
  get: () => ({ language: currentLang }),
  configurable: true,
})
globalThis.document = { documentElement: { lang: currentLang } }

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const i18nUrl = toDataUrl(i18nSrc)
const i18n = await import(i18nUrl)

const logicSrc = readFileSync(fileURLToPath(new URL('../src/terminal/readonlyApprovalLogic.ts', import.meta.url)), 'utf8')
const logicUrl = toDataUrl(logicSrc)
const logic = await import(logicUrl)

globalThis.__TEST_REACT__ = React
const reactStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export default React
`,
).toString('base64')}`

const askTextDataJson = readFileSync(fileURLToPath(new URL('../src/terminal/askTextData.json', import.meta.url)), 'utf8')
const askTextSrc = readFileSync(fileURLToPath(new URL('../src/terminal/askText.ts', import.meta.url)), 'utf8')
  .replace(/from '\.\.\/i18n'/g, `from '${i18nUrl}'`)
  .replace("import askTextData from './askTextData.json'", `const askTextData = ${askTextDataJson};`)
const askTextUrl = toDataUrl(askTextSrc)

const structuredLogicSrc = readFileSync(fileURLToPath(new URL('../src/terminal/structuredPermLogic.ts', import.meta.url)), 'utf8')
const structuredLogicUrl = toDataUrl(structuredLogicSrc)

const cardSrc =
  `import React from '${reactStubUrl}'\n` +
  readFileSync(fileURLToPath(new URL('../src/terminal/ReadonlyApprovalCard.tsx', import.meta.url)), 'utf8')
    .replace(/from '\.\.\/i18n'/g, `from '${i18nUrl}'`)
    .replace(/from '\.\/askText'/g, `from '${askTextUrl}'`)
    .replace(/from '\.\/readonlyApprovalLogic'/g, `from '${logicUrl}'`)
    .replace(/from '\.\/structuredPermLogic'/g, `from '${structuredLogicUrl}'`)
const cardUrl = toDataUrl(cardSrc, true)
const { ReadonlyApprovalCard } = await import(cardUrl)

// 1. Policy decisions for A+ read-only cards.
assert.equal(logic.shouldShowReadonlyApproval('devin', null), true, 'Devin always uses A+ read-only card in phase A')
assert.equal(
  logic.shouldShowReadonlyApproval('agy', { approval_readonly: true, approval_readonly_reason: 'ambiguous_call_id' }),
  true,
  'Antigravity flagged approval_readonly=true renders A+ read-only card',
)
assert.equal(
  logic.shouldShowReadonlyApproval('agy', { approval_readonly: false }),
  false,
  'Antigravity with bound V2 call_id (approval_readonly=false) stays interactive',
)
assert.equal(
  logic.shouldShowReadonlyApproval('opencode', { approval_readonly: true, approval_readonly_reason: 'opencode_standalone_v20_24' }),
  true,
  'OpenCode 2.0-2.4 standalone uses A+ read-only card',
)
assert.equal(
  logic.shouldShowReadonlyApproval('opencode', { approval_readonly: false }),
  false,
  'OpenCode 2.5+/1.x not marked readonly stays on existing path',
)
assert.equal(
  logic.shouldShowReadonlyApproval('claude', { approval_readonly: true, approval_readonly_reason: 'evidence_conflict' }),
  true,
  'Any evidence conflict flagged by server renders A+ read-only card',
)
assert.equal(logic.shouldShowReadonlyApproval('claude', { text: 'Bash command', digest: 'a'.repeat(64) }), false)
assert.equal(logic.shouldShowReadonlyApproval('codex', { text: 'Run command?', digest: 'a'.repeat(64) }), false)

// 2. Render A+ card with complete trustworthy data (zh-CN + en).
i18n.setLang('zh-CN')
const htmlTrustedZh = renderToStaticMarkup(
  React.createElement(ReadonlyApprovalCard, {
    agent: 'agy',
    summary: {
      complete: true,
      tool_name: 'Bash',
      command: 'go test ./internal/web -run TestNoID',
      cwd: '/home/dev/corral',
      source: 'agy_log',
    },
    onOpenTerminal: () => {},
  }),
)
assert.match(htmlTrustedZh, /Antigravity/, 'title names agent')
assert.match(htmlTrustedZh, /终端/, 'title/note explains approval must happen in terminal')
assert.match(htmlTrustedZh, /Bash/, 'shows trusted tool name')
assert.match(htmlTrustedZh, /go test \.\/internal\/web -run TestNoID/, 'shows full trusted command')
assert.match(htmlTrustedZh, /\/home\/dev\/corral/, 'shows trusted cwd')
assert.match(htmlTrustedZh, /打开终端/, 'shows single Open terminal button')
assert.equal((htmlTrustedZh.match(/<button\b/g) ?? []).length, 1, 'card must render exactly one button (Open terminal)')
assert.doesNotMatch(htmlTrustedZh, /允许|拒绝|在此回答|在终端作答|发送回车|发送 Esc/, 'must not show allow/deny/options/answer-here copy')
assert.doesNotMatch(htmlTrustedZh, /内容不完整/, 'complete data must not show incomplete notice')

i18n.setLang('en')
const htmlTrustedEn = renderToStaticMarkup(
  React.createElement(ReadonlyApprovalCard, {
    agent: 'devin',
    summary: {
      complete: true,
      tool_name: 'Bash',
      command: 'git status --short',
      cwd: '/srv/app',
      source: 'devin_db',
    },
    onOpenTerminal: () => {},
  }),
)
assert.match(htmlTrustedEn, /Devin/)
assert.match(htmlTrustedEn, /terminal/i)
assert.match(htmlTrustedEn, /Bash/)
assert.match(htmlTrustedEn, /git status --short/)
assert.match(htmlTrustedEn, /\/srv\/app/)
assert.match(htmlTrustedEn, /Open terminal/)
assert.equal((htmlTrustedEn.match(/<button\b/g) ?? []).length, 1, 'English card must render exactly one button')
assert.doesNotMatch(htmlTrustedEn, /Allow|Deny|Answer here|Answer in terminal|Send Enter|Send Esc/i)

// 3. Render A+ card when trustworthy full text is unavailable (incomplete / conflict / OpenCode 2.0-2.4 standalone).
i18n.setLang('zh-CN')
const htmlIncompleteZh = renderToStaticMarkup(
  React.createElement(ReadonlyApprovalCard, {
    agent: 'opencode',
    summary: {
      complete: false,
      tool_name: 'Bash',
      command: '',
      cwd: '',
      source: 'none',
    },
    onOpenTerminal: () => {},
  }),
)
assert.match(htmlIncompleteZh, /内容不完整，请在终端核对/, 'incomplete card must display exact Chinese warning')
assert.match(htmlIncompleteZh, /打开终端/, 'incomplete card still renders Open terminal button')
assert.equal((htmlIncompleteZh.match(/<button\b/g) ?? []).length, 1, 'incomplete card renders exactly one button')
assert.doesNotMatch(htmlIncompleteZh, /允许|拒绝|在此回答/, 'incomplete card must not show approval buttons or answer-here copy')

i18n.setLang('en')
const htmlIncompleteEn = renderToStaticMarkup(
  React.createElement(ReadonlyApprovalCard, {
    agent: 'devin',
    summary: null,
    onOpenTerminal: () => {},
  }),
)
assert.match(htmlIncompleteEn, /incomplete/i)
assert.match(htmlIncompleteEn, /Open terminal/)
assert.equal((htmlIncompleteEn.match(/<button\b/g) ?? []).length, 1)

// 4. Open terminal button invokes handler for both tmux and herdr targets (verified via props & element tree).
let openedTmux = 0
let openedHerdr = 0
const elTmux = ReadonlyApprovalCard({
  agent: 'agy',
  summary: { complete: true, tool_name: 'Bash', command: 'echo ok', cwd: '/repo', source: 'agy_log' },
  onOpenTerminal: () => {
    openedTmux++
  },
})
const elHerdr = ReadonlyApprovalCard({
  agent: 'devin',
  summary: { complete: false, source: 'none' },
  onOpenTerminal: () => {
    openedHerdr++
  },
})
function findButtons(node, acc = []) {
  if (!node || typeof node !== 'object') return acc
  if (Array.isArray(node)) {
    for (const item of node) findButtons(item, acc)
    return acc
  }
  if (node.type === 'button') acc.push(node)
  if (node.props?.children) findButtons(node.props.children, acc)
  return acc
}
const tmuxBtns = findButtons(elTmux)
const herdrBtns = findButtons(elHerdr)
assert.equal(tmuxBtns.length, 1, 'tmux A+ card must have exactly 1 button')
assert.equal(herdrBtns.length, 1, 'herdr A+ card must have exactly 1 button')
tmuxBtns[0].props.onClick()
herdrBtns[0].props.onClick()
assert.equal(openedTmux, 1, 'clicking Open terminal invokes tmux target handler')
assert.equal(openedHerdr, 1, 'clicking Open terminal invokes herdr target handler')

// 5. Legacy error code approval_terminal_only maps to "请在终端处理" in zh and triggers terminal guidance.
i18n.setLang('zh-CN')
assert.equal(i18n.t('error.approval_terminal_only'), '请在终端处理')
i18n.setLang('en')
assert.match(i18n.t('error.approval_terminal_only'), /terminal/i)

// 6. Verify askCard refusal mapping and ReplyDialog wiring keep A+ card active for both Dialog & Inline views.
const askCardSrc = readFileSync(fileURLToPath(new URL('../src/terminal/askCard.tsx', import.meta.url)), 'utf8')
assert.match(askCardSrc, /case 'approval_terminal_only':/, 'askCard refusal helper must handle approval_terminal_only')
const replyDialogSrc = readFileSync(fileURLToPath(new URL('../src/terminal/ReplyDialog.tsx', import.meta.url)), 'utf8')
assert.match(replyDialogSrc, /ReadonlyApprovalCard/, 'ReplyDialog must wire ReadonlyApprovalCard')
assert.match(replyDialogSrc, /shouldShowReadonlyApproval/, 'ReplyDialog must gate on shouldShowReadonlyApproval')
assert.match(replyDialogSrc, /'approval_terminal_only'/, 'ReplyDialog must handle legacy approval_terminal_only errors')

// 7. Round 2: Real mounted InlineReply & ReplyDialog behavioral verification:
//    (a) continuous approval A -> B reloads and never leaves stale command A;
//    (b) 409 approval_terminal_only immediately switches to ReadonlyApprovalCard & removes option buttons;
//    (c) read-only mode does NOT schedule settlingAsk 250/600/1100/1800/2600ms timers;
//    (d) tmux empty entry pane bound to %3 opens terminal at pane=%3.
const viewSwitchSrc = readFileSync(fileURLToPath(new URL('../src/terminal/viewSwitch.ts', import.meta.url)), 'utf8').replace(
  /import\s*\{[^}]*\}\s*from\s*'\.\/agents'/,
  'const readsLog = () => true',
)
const viewSwitchUrl = toDataUrl(viewSwitchSrc)
const viewSwitch = await import(viewSwitchUrl)

assert.equal(typeof logic.resolveOpenTerminalPane, 'function', 'readonlyApprovalLogic must export resolveOpenTerminalPane')
const resolvedPane = logic.resolveOpenTerminalPane('', '%3')
assert.equal(resolvedPane, '%3', 'empty tmux entry pane must fall back to bound pane %3')
const termUrl = viewSwitch.buildTerminalUrlFromChat('sess-tmux-1', {
  pane: resolvedPane,
  isTmux: true,
  isHerdr: false,
  returnTo: '/agents?s=sess-tmux-1',
})
assert.equal(termUrl, '/t/sess-tmux-1?pane=%253&from=%2Fagents%3Fs%3Dsess-tmux-1', 'Open terminal URL must target bound pane %3')
const agentsChatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
assert.match(agentsChatSrc, /resolveOpenTerminalPane/, 'AgentsChat.tsx must resolve bound pane for Open terminal')

class TestApiError extends Error {
  constructor(status, code, message, extra = {}) {
    super(message)
    this.status = status
    this.code = code
    this.extra = extra
  }
}

function makeStatefulRunner() {
  let states = []
  let refs = []
  let effects = []
  let si = 0
  let ri = 0
  let ei = 0
  let dirty = false
  const hooks = {
    useState(init) {
      const idx = si++
      if (states.length <= idx) states[idx] = typeof init === 'function' ? init() : init
      const set = (v) => {
        const next = typeof v === 'function' ? v(states[idx]) : v
        if (!Object.is(next, states[idx])) {
          states[idx] = next
          dirty = true
        }
      }
      return [states[idx], set]
    },
    useRef(init) {
      const idx = ri++
      if (refs.length <= idx) refs[idx] = { current: init }
      return refs[idx]
    },
    useEffect(fn, deps) {
      const idx = ei++
      const prev = effects[idx]
      const changed = !prev || !deps || !prev.deps || deps.length !== prev.deps.length || deps.some((d, j) => !Object.is(d, prev.deps[j]))
      effects[idx] = { fn, deps, changed, cleanup: prev?.cleanup }
    },
    useLayoutEffect() {},
    useContext(ctx) {
      return ctx?._currentValue
    },
  }
  function renderOnce(renderFn) {
    let tree
    for (let pass = 0; pass < 8; pass++) {
      si = 0
      ri = 0
      ei = 0
      dirty = false
      tree = renderFn()
      for (const eff of effects) {
        if (eff && eff.changed) {
          eff.changed = false
          if (typeof eff.cleanup === 'function') eff.cleanup()
          eff.cleanup = eff.fn()
        }
      }
      if (!dirty) break
    }
    return tree
  }
  function cleanup() {
    for (const eff of effects) {
      if (eff && typeof eff.cleanup === 'function') eff.cleanup()
    }
  }
  return { hooks, renderOnce, cleanup }
}

function extractDecl(src, name) {
  const sf = ts.createSourceFile('ReplyDialog.tsx', src, ts.ScriptTarget.ES2022, true, ts.ScriptKind.TSX)
  for (const st of sf.statements) {
    if ((ts.isFunctionDeclaration(st) || ts.isClassDeclaration(st)) && st.name?.text === name) {
      const raw = src.slice(st.getStart(sf), st.getEnd()).replace(/^export\s+/, '')
      return ts.transpileModule(raw, {
        compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.React },
      }).outputText
    }
  }
  throw new Error(`decl not found: ${name}`)
}

function loadReplyComponents(hooks, extraEnv) {
  const code = [
    extractDecl(replyDialogSrc, 'useReply'),
    extractDecl(replyDialogSrc, 'useConfirm'),
    extractDecl(replyDialogSrc, 'InlineReply'),
    extractDecl(replyDialogSrc, 'ReplyDialog'),
  ].join('\n')
  return new Function(
    'env',
    `with (env) {\n${code}\nreturn { useReply, InlineReply, ReplyDialog }\n}`,
  )({
    React,
    Fragment: React.Fragment,
    ...hooks,
    t: i18n.t,
    relTime: () => '',
    ApiError: TestApiError,
    errorText: (e) => (e instanceof TestApiError ? i18n.t(`error.${e.code}`) : String(e)),
    isCorraldUnknownResult: () => false,
    isPaneOwnershipErrorCode: () => false,
    readSessionsNow: () => {},
    useToast: () => () => {},
    useWhenGone: () => ({ back() {}, gone() {} }),
    getReplyDraft: () => '',
    keepReplyDraft: () => {},
    normalizeInlineText: (s) => s,
    keepShown: (s) => s,
    choices: (text) => (text.includes('Allow once') ? [{ key: '1', label: 'Allow once', rawLabel: 'Allow once' }, { key: '2', label: 'Reject', rawLabel: 'Reject' }] : []),
    asksQuestion: () => false,
    question: () => '',
    promptBlock: () => null,
    promptRegion: (text) => ({ lines: text.split('\n'), found: true }),
    trimPlainLines: (lines) => lines,
    screenColsOf: () => 80,
    ScreenText: ({ lines }) => React.createElement('span', null, lines.join('\n')),
    shownLines: 40,
    isTouchOnly: false,
    folds: () => false,
    isNonToolStartupMenu: () => false,
    terminalOnlyStartupReason: () => null,
    escActionOf: () => 'cancel',
    escLabelKey: () => 'convo.pressEscCancel',
    escActionLabel: () => 'convo.pressEscCancel',
    codexAsk: () => null,
    codexMenu: () => null,
    codexOptions: () => [],
    codexQuestionKey: () => null,
    devinAsk: () => null,
    readAskScreen: () => ({ kind: 'unknown' }),
    askLead: () => undefined,
    reviewAsDrawn: () => false,
    readNoticeDialog: () => false,
    reportScreenFallback: () => {},
    PanelWindow: () => React.createElement('div', { 'data-panel': '1' }),
    Dialog: ({ children }) => React.createElement('div', { 'data-dialog': '1' }, children),
    LoadError: () => React.createElement('div', { 'data-load-err': '1' }),
    MessageCircleReply: () => null,
    RotateCw: () => null,
    ShieldAlert: () => null,
    extractAgySecurityWarning: () => '',
    isAgyWriteInOpen: () => false,
    isAgyIntermediateReply: () => false,
    isAgySteerChoice: () => false,
    AskHookHint: () => null,
    asksFromScreen: () => false,
    AskPanel: () => null,
    PlanPanel: () => null,
    ReviewPanel: () => null,
    AmendBox: () => null,
    ApprovalStatusRow: ({ text }) => React.createElement('div', null, text),
    askOn: () => -1,
    planOn: () => false,
    screenCall: () => undefined,
    useDrive: () => ({ busy: false, inFlight: () => false, error: '', unsure: false, refusalCode: '', drive: async () => {} }),
    askRefusalText: (e) => (e instanceof TestApiError && e.code === 'approval_terminal_only' ? i18n.t('error.approval_terminal_only') : String(e)),
    isRefusalRecorded: () => false,
    appendRefusalRecorded: (s) => s,
    useFreshAsk: () => false,
    useAnswerKeys: () => {},
    isAskCooldownActive: () => false,
    classifyNotWaitingScreen: () => 'dismissed',
    agentName: (a) => a || 'Agent',
    choiceText: (l) => ({ text: l }),
    lasting: () => '',
    questionText: (q) => q,
    formatScreenSubagentHeading: () => '',
    isLocalResolvedStatusActive: () => false,
    PERM_OUTCOME_TTL_MS: 25000,
    resolveAuthoritativeCommand: () => ({ lines: null, fromLog: false }),
    foldCommandLines: (lines) => ({ lines, clipped: false }),
    formatReceiptText: () => '',
    receiptMatchesActivePrompt: () => false,
    shouldShowReadonlyApproval: logic.shouldShowReadonlyApproval,
    ReadonlyApprovalCard,
    document: { hidden: false, visibilityState: 'visible', activeElement: null },
    window: { setTimeout: extraEnv.setTimeout, clearTimeout: extraEnv.clearTimeout },
    ...extraEnv,
  })
}

const flushMicrotasks = async () => {
  for (let i = 0; i < 6; i++) await Promise.resolve()
}

// 7a + 7c. Continuous approval A -> B reloads without stale command A, and readonly mode schedules ZERO settlingAsk timers.
{
  i18n.setLang('zh-CN')
  const scheduledDelays = []
  let nextTimerId = 1
  const fakeSetTimeout = (_fn, ms) => {
    scheduledDelays.push(ms)
    return nextTimerId++
  }
  const fakeClearTimeout = () => {}
  const ShowTerminal = { _currentValue: () => {} }
  const runner = makeStatefulRunner()
  const { InlineReply } = loadReplyComponents(runner.hooks, {
    ShowTerminal,
    setTimeout: fakeSetTimeout,
    clearTimeout: fakeClearTimeout,
  })
  const screens = [
    {
      text: 'blank screen without footer',
      digest: 'dig-a',
      approval_readonly: true,
      approval_readonly_reason: 'agy',
      approval_summary: { complete: true, tool_name: 'Bash', command: 'echo approval-A', cwd: '/repo', source: 'agy_log' },
    },
    {
      text: 'blank screen without footer 2',
      digest: 'dig-b',
      approval_readonly: true,
      approval_readonly_reason: 'agy',
      approval_summary: { complete: true, tool_name: 'Bash', command: 'echo approval-B', cwd: '/repo', source: 'agy_log' },
    },
  ]
  let screenCalls = 0
  let resolveSecond = null
  const target = {
    key: 'sess-1 w1:p1',
    agent: 'agy',
    screen: () => {
      const idx = screenCalls++
      if (idx === 0) return Promise.resolve(screens[0])
      return new Promise((res) => {
        resolveSecond = () => res(screens[1])
      })
    },
    reply: async () => {
      throw new Error('must not reply')
    },
  }

  let waitSince = 1000
  const render = () =>
    runner.renderOnce(() =>
      InlineReply({
        target,
        active: true,
        held: () => false,
        waitSince,
      }),
    )

  render()
  await flushMicrotasks()
  const treeA = render()
  const htmlA = renderToStaticMarkup(treeA)
  assert.match(htmlA, /echo approval-A/, 'first approval shows command A')
  // 7c: settlingAsk delays (250/600/1100/1800/2600) must NOT be scheduled in read-only mode.
  for (const d of [250, 600, 1100, 1800, 2600]) {
    assert.ok(!scheduledDelays.includes(d), `readonly mode must not schedule settlingAsk timer ${d}ms (got ${scheduledDelays})`)
  }

  // Switch to approval B (same target.key, new waitSince): while B is loading, stale command A must disappear immediately!
  waitSince = 2000
  const treeTransition = render()
  const htmlTransition = renderToStaticMarkup(treeTransition)
  assert.doesNotMatch(htmlTransition, /echo approval-A/, 'switching from approval A to B must clear stale command A immediately')
  assert.equal(screenCalls, 2, 'switching from approval A to B must trigger fresh screen load')

  resolveSecond()
  await flushMicrotasks()
  const treeB = render()
  const htmlB = renderToStaticMarkup(treeB)
  assert.match(htmlB, /echo approval-B/, 'after B finishes loading, card shows command B')
  assert.doesNotMatch(htmlB, /echo approval-A/, 'command A must not reappear')
  runner.cleanup()
}

// 7b. Receiving 409 approval_terminal_only in InlineReply immediately switches to ReadonlyApprovalCard & removes option buttons.
{
  i18n.setLang('zh-CN')
  const ShowTerminal = { _currentValue: () => {} }
  const runner = makeStatefulRunner()
  const { InlineReply } = loadReplyComponents(runner.hooks, {
    ShowTerminal,
    setTimeout: () => 1,
    clearTimeout: () => {},
  })
  let loadCalls = 0
  let resolveReload = null
  const target = {
    key: 'sess-oc w1:p1',
    agent: 'opencode',
    screen: () => {
      const idx = loadCalls++
      if (idx === 0) {
        return Promise.resolve({
          text: 'Allow once\nReject\nenter confirm',
          digest: 'dig-oc-1',
          approval_readonly: false,
        })
      }
      return new Promise((res) => {
        resolveReload = () =>
          res({
            text: 'Allow once\nReject\nenter confirm',
            digest: 'dig-oc-1',
            approval_readonly: true,
            approval_readonly_reason: 'opencode_standalone_v20_24',
            approval_summary: { complete: false, source: 'none' },
          })
      })
    },
    reply: async () => {
      throw new TestApiError(409, 'approval_terminal_only', 'This agent requires approving prompts in the terminal.', {
        detail: 'approval_terminal_only',
        message_zh: '请在终端处理',
      })
    },
  }
  const render = () =>
    runner.renderOnce(() =>
      InlineReply({
        target,
        active: true,
        held: () => false,
      }),
    )
  render()
  await flushMicrotasks()
  const treeBefore = render()
  const btnsBefore = findButtons(treeBefore)
  const allowBtn = btnsBefore.find((b) => renderToStaticMarkup(b).includes('Allow once'))
  assert.ok(allowBtn, 'initial non-readonly OpenCode card shows Allow once button')

  allowBtn.props.onClick()
  await flushMicrotasks()
  const treeAfter409 = render()
  const htmlAfter409 = renderToStaticMarkup(treeAfter409)
  assert.equal((htmlAfter409.match(/<button\b/g) ?? []).length, 1, 'after 409 approval_terminal_only, card must switch to single Open terminal button immediately')
  assert.match(htmlAfter409, /打开终端/, 'switched card shows Open terminal')
  assert.doesNotMatch(htmlAfter409, /Allow once|Reject/, 'option buttons must be removed immediately after 409 approval_terminal_only')
  assert.equal(loadCalls, 2, '409 approval_terminal_only must trigger reload for latest readonly summary')
  resolveReload?.()
  await flushMicrotasks()
  runner.cleanup()
}

// 7d. Receiving 409 approval_terminal_only in ReplyDialog (Terminal page) also switches immediately to ReadonlyApprovalCard.
{
  i18n.setLang('zh-CN')
  const ShowTerminal = { _currentValue: () => {} }
  const runner = makeStatefulRunner()
  let loadCalls = 0
  const { ReplyDialog } = loadReplyComponents(runner.hooks, {
    ShowTerminal,
    setTimeout: () => 1,
    clearTimeout: () => {},
    herdrTarget: (sessionId, agent) => ({
      key: sessionId + ' ' + agent.pane_id,
      agent: agent.agent,
      screen: () => {
        const idx = loadCalls++
        if (idx === 0) {
          return Promise.resolve({
            text: 'Allow once\nReject\nenter confirm',
            digest: 'dig-dlg-1',
            approval_readonly: false,
          })
        }
        return Promise.resolve({
          text: 'Allow once\nReject\nenter confirm',
          digest: 'dig-dlg-1',
          approval_readonly: true,
          approval_readonly_reason: 'opencode_standalone_v20_24',
          approval_summary: { complete: false, source: 'none' },
        })
      },
      reply: async () => {
        throw new TestApiError(409, 'approval_terminal_only', 'This agent requires approving prompts in the terminal.', {
          detail: 'approval_terminal_only',
          message_zh: '请在终端处理',
        })
      },
    }),
  })
  const render = () =>
    runner.renderOnce(() =>
      ReplyDialog({
        sessionId: 'sess-dlg',
        agent: { pane_id: 'w1:p1', agent: 'opencode', title: 'demo' },
        onClose: () => {},
        onOpenTerminal: () => {},
      }),
    )
  render()
  await flushMicrotasks()
  const treeBefore = render()
  const allowBtn = findButtons(treeBefore).find((b) => renderToStaticMarkup(b).includes('Allow once'))
  assert.ok(allowBtn, 'ReplyDialog shows Allow once before 409')
  allowBtn.props.onClick()
  await flushMicrotasks()
  const treeAfter = render()
  const htmlAfter = renderToStaticMarkup(treeAfter)
  assert.equal((htmlAfter.match(/<button\b/g) ?? []).length, 2, 'ReplyDialog after 409 must only have Open terminal card button + dialog Close button')
  assert.match(htmlAfter, /打开终端/, 'switched ReplyDialog shows Open terminal')
  assert.match(htmlAfter, /关闭/, 'switched ReplyDialog keeps dialog Close button')
  assert.doesNotMatch(htmlAfter, /Allow once|Reject|发送回车|发送 Esc/)
  assert.equal(loadCalls, 2)
  runner.cleanup()
}

// 7e. Round 3 Item 5: Custom-text answer paths (ReplyDialog codexOwn & InlineReply ownWords/codexOwn)
//     receiving 409 approval_terminal_only immediately switch to ReadonlyApprovalCard before load() settles.
{
  i18n.setLang('zh-CN')
  const ShowTerminal = { _currentValue: () => {} }
  const runner = makeStatefulRunner()
  let loadCalls = 0
  let resolveReload = null
  const { ReplyDialog } = loadReplyComponents(runner.hooks, {
    ShowTerminal,
    setTimeout: () => 1,
    clearTimeout: () => {},
    codexAsk: () => ({ kind: 'question', question: 'Pick one', lines: [], scrolled: false }),
    codexQuestionKey: () => 'q1',
    choices: () => [
      { key: '1', label: 'Option A', rawLabel: 'Option A' },
      { key: '2', label: 'None of the above', rawLabel: 'None of the above' },
    ],
    codexAnswerWith: async () => {
      throw new TestApiError(409, 'approval_terminal_only', 'This agent requires approving prompts in the terminal.', {
        detail: 'approval_terminal_only',
        message_zh: '请在终端处理',
      })
    },
    herdrTarget: (sessionId, agent) => ({
      key: sessionId + ' ' + agent.pane_id,
      agent: agent.agent,
      screen: () => {
        const idx = loadCalls++
        if (idx === 0) {
          return Promise.resolve({
            text: 'Pick one\n1. Option A\n2. None of the above',
            digest: 'dig-cx-own-1',
            approval_readonly: false,
          })
        }
        return new Promise((res) => {
          resolveReload = () =>
            res({
              text: 'Pick one\n1. Option A\n2. None of the above',
              digest: 'dig-cx-own-1',
              approval_readonly: true,
              approval_readonly_reason: 'approval_terminal_only',
              approval_summary: { complete: false, source: 'none' },
            })
        })
      },
      reply: async () => {},
    }),
  })
  const render = () =>
    runner.renderOnce(() =>
      ReplyDialog({
        sessionId: 'sess-cx-own',
        agent: { pane_id: 'w1:p1', agent: 'codex', title: 'demo' },
        onClose: () => {},
        onOpenTerminal: () => {},
      }),
    )
  render()
  await flushMicrotasks()
  const tree0 = render()
  function findNodes(node, pred, acc = []) {
    if (!node || typeof node !== 'object') return acc
    if (Array.isArray(node)) {
      for (const item of node) findNodes(item, pred, acc)
      return acc
    }
    if (pred(node)) acc.push(node)
    if (node.props?.children) findNodes(node.props.children, pred, acc)
    return acc
  }
  const [inputEl] = findNodes(tree0, (n) => n.type === 'input')
  assert.ok(inputEl, 'custom text input present before 409')
  inputEl.props.onChange({ target: { value: 'custom answer' } })
  const treeTyped = render()
  const [formEl] = findNodes(treeTyped, (n) => n.type === 'form')
  assert.ok(formEl, 'custom text form present before 409')
  formEl.props.onSubmit({ preventDefault() {} })
  await flushMicrotasks()
  const treeAfter409 = render()
  const htmlAfter409 = renderToStaticMarkup(treeAfter409)
  assert.match(htmlAfter409, /打开终端/, 'codexOwn 409 switches immediately to ReadonlyApprovalCard before reload settles')
  assert.doesNotMatch(htmlAfter409, /<input\b|Option A|None of the above/, 'custom input and options removed immediately on 409')
  assert.equal(loadCalls, 2, 'codexOwn 409 triggers reload')
  resolveReload?.()
  await flushMicrotasks()
  runner.cleanup()
}

// 8. P2-9: ask_question structured Asks rendering & multi-tool candidate separator anti-concatenation.
{
  i18n.setLang('zh-CN')
  const askSummary = {
    complete: true,
    tool_name: 'AskUserQuestion',
    command: 'Deploy target?',
    asks: [
      {
        header: 'Target',
        question: 'Deploy target?',
        options: [
          { label: 'Staging', description: 'Pre-prod cluster' },
          { label: 'Production', description: 'Live cluster' },
        ],
      },
    ],
    source: 'agy_log',
  }
  const htmlAsk = renderToStaticMarkup(
    React.createElement(ReadonlyApprovalCard, {
      agent: 'agy',
      summary: askSummary,
      asks: askSummary.asks,
      onOpenTerminal: () => {},
    }),
  )
  assert.match(htmlAsk, /data-readonly-kind="ask"/, 'P2-9: ask_question card must render structured ask body')
  assert.match(htmlAsk, /Deploy target\?/, 'P2-9: ask_question card must render question text')
  assert.match(htmlAsk, /Staging/, 'P2-9: ask_question card must render option 1 label')
  assert.match(htmlAsk, /Production/, 'P2-9: ask_question card must render option 2 label')
  assert.equal((htmlAsk.match(/<button\b/g) ?? []).length, 1, 'P2-9: ask_question card must keep single Open terminal button')

  // Multi-tool candidates must include explicit visual/text separators so adjacent
  // <code> elements never glue together into "Bashgo test ./.../repo".
  const htmlMulti = renderToStaticMarkup(
    React.createElement(ReadonlyApprovalCard, {
      agent: 'agy',
      summary: {
        complete: false,
        candidates: [
          { tool_name: 'Bash', command: 'go test ./...', cwd: '/repo' },
          { tool_name: 'Write', command: '/repo/a.go', cwd: '/repo' },
        ],
        source: 'agy_log',
      },
      onOpenTerminal: () => {},
    }),
  )
  const plainMulti = htmlMulti.replace(/<[^>]+>/g, '')
  assert.doesNotMatch(plainMulti, /Bashgo test/, 'P2-9: toolName and command must never concatenate')
  assert.doesNotMatch(plainMulti, /\.\.\.\/repo/, 'P2-9: command and cwd must never concatenate')
  assert.match(plainMulti, /Bash · go test \.\/\.\.\. · \/repo/, 'P2-9: multi-tool candidate must separate toolName, command, and cwd with " · "')

  // ReplyDialog must pass asks={...} to ReadonlyApprovalCard at both call sites.
  const asksPropMatches = replyDialogSrc.match(/asks=\{failed \? null : screen\?\.approval_summary\?\.asks\}/g) ?? []
  assert.equal(asksPropMatches.length, 2, 'P2-9: ReplyDialog must pass asks prop at both ReadonlyApprovalCard call sites')
}

console.log('test-readonly-approval-card.mjs: all assertions passed')
