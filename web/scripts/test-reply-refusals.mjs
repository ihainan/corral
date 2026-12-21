import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const parseTsx = (rel) => ts.createSourceFile(rel, readSrc(rel), ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)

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
      (ts.isVariableStatement(s) && s.declarationList.declarations.some((d) => ts.isIdentifier(d.name) && d.name.text === name)),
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

const fmtT = (k, vars) => (vars ? `${k}:${JSON.stringify(vars)}` : k)

const { askRefusalText, refusalNeedsTerminal, isRefusalRecorded, appendRefusalRecorded } = new Function(
  'env',
  `with (env) {\n${transpileDecl(askCardFile, 'refusalNeedsTerminal')}\n${transpileDecl(askCardFile, 'isRefusalRecorded')}\n${transpileDecl(askCardFile, 'appendRefusalRecorded')}\n${transpileDecl(askCardFile, 'askRefusalText')}\nreturn { askRefusalText, refusalNeedsTerminal, isRefusalRecorded, appendRefusalRecorded }\n}`,
)({
  t: fmtT,
  ApiError,
  errorText: (e) => (e instanceof ApiError ? `error.${e.code}` : 'error.internal'),
})

// 1. Unit tests for refusal text mapping by reason.
assert.equal(askRefusalText(new ApiError(409, 'already_answered')), 'reply.answered')
assert.equal(askRefusalText(new ApiError(409, 'prompt_changed')), 'reply.promptChanged')
assert.equal(askRefusalText(new ApiError(409, 'instance_changed')), 'reply.instanceChanged')
assert.equal(askRefusalText(new ApiError(409, 'state_changed')), 'reply.stateChanged')
assert.equal(askRefusalText(new ApiError(409, 'menu_changed')), 'reply.menuChanged')
assert.equal(askRefusalText(new ApiError(409, 'menu_unreadable')), 'error.menu_unreadable')
assert.equal(askRefusalText(new ApiError(409, 'not_waiting')), 'reply.notWaiting')
assert.equal(askRefusalText(new ApiError(429, 'busy')), 'herdr.busy')
assert.equal(askRefusalText(new ApiError(409, 'typed_not_sent')), 'reply.typedNotSent')
assert.equal(askRefusalText(new ApiError(409, 'check_failed')), 'error.check_failed')
assert.equal(askRefusalText(new ApiError(409, 'typed_check_failed')), 'error.typed_check_failed')
assert.equal(
  askRefusalText(new ApiError(409, 'partial_sent', '', { keys_sent: 1, stage: 'before_enter', key_index: 2, detail: 'check_failed' })),
  'reply.partialSentCheckFailedOne:{"n":1,"stage":"reply.stage.before_enter"}',
)
assert.equal(
  askRefusalText(new ApiError(409, 'partial_sent', '', { keys_sent: 2, stage: 'before_key', key_index: 3, detail: 'check_failed' })),
  'reply.partialSentCheckFailed:{"n":2,"stage":"reply.stage.before_key:{\\"n\\":3}"}',
)
assert.equal(askRefusalText(new ApiError(409, 'corrald_unknown_result')), 'corrald.unknownResult')
assert.equal(askRefusalText(new ApiError(409, 'cannot_verify', '', { detail: 'clipped_unverifiable' })), 'reply.cannotVerifyClipped')
assert.equal(askRefusalText(new ApiError(409, 'cannot_verify', '', { detail: 'multiple_candidates' })), 'reply.cannotVerifyMultiple')
assert.equal(askRefusalText(new ApiError(409, 'cannot_verify', '', { detail: 'log_unreadable' })), 'reply.cannotVerifyLogUnreadable')
assert.equal(askRefusalText(new ApiError(409, 'cannot_verify', '', { detail: 'instance_not_found' })), 'reply.cannotVerifyNoInstance')
assert.equal(askRefusalText(new ApiError(409, 'cannot_verify')), 'error.cannot_verify')
assert.equal(
  askRefusalText(new ApiError(409, 'partial_sent', '', { keys_sent: 2, stage: 'before_enter', key_index: 3 })),
  'reply.partialSent:{"n":2,"stage":"reply.stage.before_enter"}',
)
assert.equal(
  askRefusalText(new ApiError(409, 'partial_sent', '', { keys_sent: 1, stage: 'after_key', key_index: 1 })),
  'reply.partialSentOne:{"n":1,"stage":"reply.stage.after_key:{\\"n\\":1}"}',
)

assert.equal(refusalNeedsTerminal('cannot_verify'), true)
assert.equal(refusalNeedsTerminal('menu_unreadable'), true)
assert.equal(refusalNeedsTerminal('partial_sent'), true)
assert.equal(refusalNeedsTerminal('typed_check_failed'), true)
assert.equal(refusalNeedsTerminal('check_failed'), false)
assert.equal(refusalNeedsTerminal('typed_not_sent'), true)
assert.equal(refusalNeedsTerminal('corrald_unknown_result'), true)
assert.equal(refusalNeedsTerminal('busy'), false)
assert.equal(refusalNeedsTerminal('prompt_changed'), false)

// 2. Component tests for InlineReply refusal banner & "Answer in terminal" action button.
async function runInlineRefusalScenario(errToThrow) {
  const permScreen = {
    text: 'Bash command\n  npm test\nDo you want to proceed?\n❯ 1. Yes\n  2. No\nEsc to cancel',
    digest: 'd0',
    instance_id: 'toolu_1',
  }
  let screenLoads = 0
  let terminalOpened = 0
  let lastReplyBody = null
  const target = {
    key: 'sess-refusal',
    agent: 'claude',
    screen: async () => {
      screenLoads++
      return permScreen
    },
    reply: async (body) => {
      lastReplyBody = body
      throw errToThrow
    },
  }
  const hooks = makeHooks(new Map([[2, permScreen]]))
  const code = [
    transpileDecl(replyFile, 'useReply'),
    transpileDecl(replyFile, 'useConfirm'),
    transpileDecl(replyFile, 'InlineReply'),
  ].join('\n')
  const env = {
    React,
    Fragment: React.Fragment,
    ...hooks,
    useContext: () => () => {
      terminalOpened++
    },
    ShowTerminal: {},
    useFreshAsk: () => false,
    resolveAuthoritativeCommand: () => ({ lines: null, fromLog: false }),
    receiptMatchesActivePrompt: () => false,
    formatReceiptText: () => '',
    relTime: () => '',
    agentName: () => 'Claude',
    folds: () => false,
    RotateCw: () => null,
    resolveAskAnswerKey: () => ({ action: 'ignore' }),
    t: fmtT,
    useToast: () => () => {},
    LoadError: () => null,
    Asked: () => null,
    ScreenText: () => null,
    trimPlainLines: (ls) => ls,
    PanelWindow: () => null,
    AskHookHint: () => null,
    AskPanel: () => null,
    ReviewPanel: () => null,
    PlanPanel: () => null,
    AmendBox: () => null,
    useDrive: () => ({ busy: false, error: '', refusalCode: '', unsure: false, drive: () => {}, inFlight: () => false }),
    useAnswerKeys: () => {},
    readSessionsNow: () => {},
    useWhenGone: () => ({ back() {}, gone() {} }),
    getReplyDraft: () => '',
    keepReplyDraft: () => {},
    choices: () => [
      { key: '1', label: 'Yes', keys: ['enter'] },
      { key: '2', label: 'No', keys: ['down', 'enter'] },
    ],
    codexAsk: () => null,
    codexMenu: () => ({ out: [], top: -1, scrolled: false }),
    refineCodexChoices: (opts) => opts,
    isNonToolStartupMenu: () => false,
    terminalOnlyStartupReason: () => null,
    escActionOf: () => 'reject',
    escLabelKey: () => 'convo.pressEsc',
    escActionLabel: () => 'convo.pressEsc',
    codexOptions: () => [],
    codexQuestionKey: () => null,
    devinAsk: () => null,
    question: () => 'Do you want to proceed?',
    questionText: (q) => q,
    promptBlock: () => ({ head: 'Bash command', lines: ['npm test'] }),
    choiceText: (l) => ({ text: l }),
    lasting: () => '',
    readAskScreen: () => ({ kind: 'unknown' }),
    askLead: () => null,
    reviewAsDrawn: () => null,
    askOn: () => null,
    planOn: () => null,
    screenCall: () => null,
    asksFromScreen: () => null,
    isTouchOnly: false,
    shownLines: 40,
    normalizeInlineText: (s) => s,
    askRefusalText,
    isRefusalRecorded,
    appendRefusalRecorded,
    isCorraldUnknownResult: (e) => e instanceof ApiError && e.code === 'corrald_unknown_result',
    isPaneOwnershipErrorCode: () => false,
    isAskCooldownActive: () => false,
    classifyNotWaitingScreen: () => 'in_terminal',
    ApiError,
    errorText: (e) => (e instanceof ApiError ? `error.${e.code}` : 'error.internal'),
    Filled: class extends Error {},
    MaybeSent: class extends Error {},
    NotAsShown: class extends Error {},
    ownWords: () => Promise.resolve(),
    permissionAmend: () => {},
    codexAnswerWith: () => Promise.resolve(),
    CodexNotAsShown: class extends Error {},
    MaybeAnswered: class extends Error {},
    keepShown: (s) => s,
    promptRegionLines: (t) => t.split('\n'), promptRegion: (t) => ({ lines: t.split('\n'), found: false }),
    screenColsOf: () => 80,
    textCols: (t) => [...t].length,
    isSolidPureRule: (l) => /^─{3,}\s*$/.test(l),
    document: { visibilityState: 'visible', hidden: false, activeElement: null },
    window: { setTimeout, clearTimeout },
    shouldShowReadonlyApproval,
    ReadonlyApprovalCard,
  }
  const { InlineReply } = new Function('env', `with (env) {\n${code}\nreturn { InlineReply }\n}`)(env)

  hooks.reset()
  const tree0 = InlineReply({ target, onAnswered: () => {} })
  const optBtns = findAll(tree0, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-opt'))
  assert.ok(optBtns.length >= 1, 'expected option buttons')
  optBtns[0].props.onClick()
  await new Promise((r) => setTimeout(r, 20))

  hooks.reset()
  const treeAfter = InlineReply({ target, onAnswered: () => {} })
  return { treeAfter, screenLoads, terminalOpened: () => terminalOpened, lastReplyBody }
}

// 2a. cannot_verify with multiple_candidates shows specific message + "Answer in terminal" button that opens terminal.
{
  const res = await runInlineRefusalScenario(new ApiError(409, 'cannot_verify', '', { detail: 'multiple_candidates' }))
  assert.equal(res.lastReplyBody?.instance_id, 'toolu_1', 'must forward instance_id from screen')
  const alerts = findAll(res.treeAfter, (el) => el.props?.role === 'alert')
  assert.equal(alerts.length, 1)
  const textEls = findAll(alerts[0], (el) => el.type === 'p' && el.props.children === 'reply.cannotVerifyMultiple')
  assert.equal(textEls.length, 1, 'must display specific multiple_candidates refusal copy')
  const termBtns = findAll(alerts[0], (el) => el.type === 'button' && el.props.children === 'reply.answerInTerminal')
  assert.equal(termBtns.length, 1, 'must display Answer in terminal button')
  termBtns[0].props.onClick()
  assert.equal(res.terminalOpened(), 1, 'clicking Answer in terminal must invoke showTerminal')
}

// 2b. partial_sent shows step count/stage message + "Answer in terminal" button.
{
  const res = await runInlineRefusalScenario(new ApiError(409, 'partial_sent', '', { keys_sent: 1, stage: 'before_enter', key_index: 2 }))
  const alerts = findAll(res.treeAfter, (el) => el.props?.role === 'alert')
  assert.equal(alerts.length, 1)
  const textEls = findAll(
    alerts[0],
    (el) => el.type === 'p' && el.props.children === 'reply.partialSentOne:{"n":1,"stage":"reply.stage.before_enter"}',
  )
  assert.equal(textEls.length, 1, 'must display partial_sent message with key count and stage')
  const termBtns = findAll(alerts[0], (el) => el.type === 'button' && el.props.children === 'reply.answerInTerminal')
  assert.equal(termBtns.length, 1, 'partial_sent must display Answer in terminal button')
  termBtns[0].props.onClick()
  assert.equal(res.terminalOpened(), 1)
}

// 2c. prompt_changed refreshes card and displays specific prompt-changed message.
{
  const res = await runInlineRefusalScenario(new ApiError(409, 'prompt_changed'))
  assert.ok(res.screenLoads >= 1, 'prompt_changed must refresh screen')
  const alerts = findAll(res.treeAfter, (el) => el.props?.role === 'alert' && el.props.children === 'reply.promptChanged')
  assert.equal(alerts.length, 1, 'prompt_changed must render reply.promptChanged')
}

// 2d. busy shows reply.busy without sending.
{
  const res = await runInlineRefusalScenario(new ApiError(429, 'busy'))
  const alerts = findAll(res.treeAfter, (el) => el.props?.role === 'alert' && el.props.children === 'reply.busy')
  assert.equal(alerts.length, 1, 'busy must render reply.busy')
}

// 2e. useConfirm sends focused_choice with Enter for OpenCode horizontal bars
//     and requires a second confirmation tap when focused_choice is lasting ("Always allow").
{
  const hooks = makeHooks()
  const sentCalls = []
  const code = transpileDecl(replyFile, 'useConfirm')
  const env = {
    ...hooks,
    lasting: (s) => (/always/i.test(s) ? 'always' : ''),
    window: { setTimeout: () => 1, clearTimeout: () => {} },
  }
  const useConfirm = new Function(...Object.keys(env), `${code}; return useConfirm;`)(...Object.values(env))
  const ocAllowOnce = { text: '△ Permission required\nAllow once   Always allow   Reject', digest: 'd-oc-1', focused_choice: 'Allow once' }
  hooks.reset()
  const c1 = useConfirm(ocAllowOnce, [], (keys, choice) => sentCalls.push({ keys, choice }))
  c1.enter()
  assert.deepEqual(sentCalls, [{ keys: ['enter'], choice: 'Allow once' }], 'Enter must pass focused_choice target')

  // Lasting focused_choice ("Always allow") asks for a second tap first, then sends target.
  sentCalls.length = 0
  const ocAlways = { text: '△ Permission required\nAllow once   Always allow   Reject', digest: 'd-oc-1', focused_choice: 'Always allow' }
  hooks.reset()
  const c2a = useConfirm(ocAlways, [], (keys, choice) => sentCalls.push({ keys, choice }))
  c2a.enter()
  assert.equal(sentCalls.length, 0, 'first tap on lasting focused_choice must ask for confirmation')
  hooks.reset()
  const c2b = useConfirm(ocAlways, [], (keys, choice) => sentCalls.push({ keys, choice }))
  assert.equal(c2b.asked, 'enter', 'asked state must be armed for enter')
  c2b.enter()
  assert.deepEqual(sentCalls, [{ keys: ['enter'], choice: 'Always allow' }], 'second tap sends Enter with Always allow target')
}

// 3. Bilingual i18n check: all new keys present in both ZH and EN; ZH uses no emoji.
const i18nSrc = readSrc('../src/i18n.ts')
const requiredKeys = [
  'reply.promptChanged',
  'reply.instanceChanged',
  'reply.stateChanged',
  'reply.cannotVerifyLogUnreadable',
  'reply.cannotVerifyMultiple',
  'reply.cannotVerifyNoInstance',
  'reply.cannotVerifyClipped',
  'reply.busy',
  'reply.partialSent',
  'reply.partialSentCheckFailed',
  'reply.partialSentAgentChanged',
  'reply.partialSentPaneMoved',
  'reply.typedNotSent',
  'error.check_failed',
  'error.typed_check_failed',
  'error.typed_check_failed_after_enter',
  'reply.answerInTerminal',
  'admin.auditTabRefusals',
  'admin.refusals.empty',
  'admin.refusals.promptRegion',
  'admin.refusals.promptStruct',
]
for (const k of requiredKeys) {
  const re = new RegExp(`'${k.replace(/\./g, '\\.')}':\\s*'([^']+)'`, 'g')
  const matches = [...i18nSrc.matchAll(re)]
  assert.equal(matches.length, 2, `i18n key ${k} must appear in both zh and en tables (found ${matches.length})`)
  assert.ok(!/[\p{Emoji_Presentation}\p{Extended_Pictographic}]/u.test(matches[0][1]), `zh key ${k} must not contain emoji`)
}

// Below the desktop layout (900px) the refusal records render only as a list, and
// app.css hides .audit-list from 760px up (the audit log has a table there), so the
// refusal list needs its own always-visible class or tablets show an empty page.
{
  const admin = readSrc('../src/pages/Admin.tsx')
  const css = readSrc('../src/styles/app.css')
  assert.ok(admin.includes('className="audit-list refusal-list"'), 'refusal list carries refusal-list')
  assert.match(css, /\.audit-list\.refusal-list\s*\{\s*display:\s*block;?\s*\}/, 'refusal list is shown at every width')
  assert.ok(css.indexOf('.audit-list.refusal-list') > css.indexOf('.audit-list { display: block; }'), 'refusal-list rule follows the narrow-width rule')
}

console.log('replyRefusals: all tests passed')
