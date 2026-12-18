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

globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const i18nUrl = toDataUrl(i18nSrc)
const i18n = await import(i18nUrl)

const permLogicSrc = readFileSync(fileURLToPath(new URL('../src/terminal/structuredPermLogic.ts', import.meta.url)), 'utf8')
const permLogicUrl = toDataUrl(permLogicSrc)
const permLogic = await import(permLogicUrl)

// Rewrite relative import of ./structuredPermLogic inside codexPermLogic.ts to our data URL.
const codexLogicSrc = readFileSync(fileURLToPath(new URL('../src/terminal/codexPermLogic.ts', import.meta.url)), 'utf8').replace(
  /from '\.\/structuredPermLogic'/g,
  `from '${permLogicUrl}'`,
)
const codexLogicUrl = toDataUrl(codexLogicSrc)
const cx = await import(codexLogicUrl)

// 1. Chinese labels for Codex options & manifest scope items.
i18n.setLang('zh-CN')
assert.equal(i18n.t('permHook.allow'), '允许')
assert.equal(i18n.t('permHook.allowForSession'), '本会话都允许')
assert.equal(i18n.t('permHook.deny'), '拒绝')
assert.equal(i18n.t('permHook.cancelTurn'), '取消本轮')
assert.equal(i18n.t('permHook.handleInTerminal'), '在终端处理')
assert.ok(i18n.hasKey('corrald.scope.reads:codex-app-server'))
assert.ok(i18n.hasKey('corrald.scope.egress:codex-app-server'))

i18n.setLang('en')
assert.equal(i18n.t('permHook.allowForSession'), 'Allow for session')
assert.equal(i18n.t('permHook.cancelTurn'), 'Cancel turn')
assert.equal(i18n.t('permHook.handleInTerminal'), 'Handle in terminal')

// 2. Command approval parsing + screen-card suppression.
const cmdReq = {
  id: 'cx-1',
  agent_kind: 'codex',
  tool_name: 'codex.command',
  tool_input: {
    kind: 'command',
    command: 'cargo test',
    cwd: '/home/alice/app',
    reason: 'verify fix',
    available_decisions: ['accept', 'acceptForSession', 'decline', 'cancel'],
  },
  created_at_ms: 1,
  expires_at_ms: 0,
}
assert.equal(cx.isCodexPermissionRequest(cmdReq), true)
assert.equal(permLogic.shouldSuppressScreenCard(cmdReq), true)
assert.equal(permLogic.shouldSuppressScreenCard(cmdReq, Date.now(), new Set(['cx-1'])), false)
const cmdView = cx.parseCodexCommandRequest(cmdReq)
assert.ok(cmdView)
assert.equal(cmdView.cwd, '/home/alice/app')
assert.equal(cmdView.command, 'cargo test')
assert.equal(cmdView.reason, 'verify fix')
assert.deepEqual(
  cmdView.decisions.map((d) => d.behavior),
  ['allow', 'allow_session', 'deny', 'cancel'],
)

// 3. File change approval parsing.
const fcView = cx.parseCodexFileChangeRequest({
  id: 'cx-2',
  agent_kind: 'codex',
  tool_name: 'codex.file_change',
  tool_input: {
    files: [
      { path: 'a.ts', kind: 'update', diff: '@@ -1 +1 @@' },
      { path: 'b.ts', kind: 'add', diff: '+hello' },
    ],
    reason: 'edit files',
    grant_root: '/home/alice/app',
  },
  created_at_ms: 1,
  expires_at_ms: 0,
})
assert.ok(fcView)
assert.equal(fcView.files.length, 2)
assert.equal(fcView.files[0].path, 'a.ts')
assert.equal(fcView.files[1].kind, 'add')
assert.equal(fcView.grantRoot, '/home/alice/app')

// 4. Questions (1-3 questions) parsing & payload building.
const questions = cx.parseCodexQuestions({
  id: 'cx-3',
  agent_kind: 'codex',
  tool_name: 'codex.question',
  tool_input: {
    questions: [
      { id: 'q1', header: 'Mode', question: 'Which mode?', options: [{ label: 'Fast', description: 'Quick' }] },
      { id: 'q2', header: 'Token', question: 'API token?', is_secret: true, is_other: true },
    ],
  },
  created_at_ms: 1,
  expires_at_ms: 0,
})
assert.ok(questions)
assert.equal(questions.length, 2)
assert.equal(questions[1].isSecret, true)
let drafts = permLogic.createQuestionDrafts()
assert.equal(cx.areAllCodexQuestionsAnswered(questions, drafts), false)
drafts = permLogic.setQuestionDraft(drafts, 0, { selected: ['Fast'], text: '' })
drafts = permLogic.setQuestionDraft(drafts, 1, { selected: [], text: 'tok-123' })
assert.equal(cx.areAllCodexQuestionsAnswered(questions, drafts), true)
assert.deepEqual(cx.buildCodexQuestionAnswersPayload(questions, drafts), [
  { question_id: 'q1', index: 0, question: 'Which mode?', selected: ['Fast'] },
  { question_id: 'q2', index: 1, question: 'API token?', text: 'tok-123' },
])

// 5. Permissions approval parsing.
const permView = cx.parseCodexPermissionsRequest({
  id: 'cx-4',
  agent_kind: 'codex',
  tool_name: 'codex.permissions',
  tool_input: {
    cwd: '/repo',
    reason: 'fetch deps',
    permissions: {
      network: { enabled: true },
      fileSystem: { read: ['/etc/hosts'], write: ['/tmp/cache'] },
    },
  },
  created_at_ms: 1,
  expires_at_ms: 0,
})
assert.ok(permView)
assert.equal(permView.networkEnabled, true)
assert.deepEqual(permView.readPaths, ['/etc/hosts'])
assert.deepEqual(permView.writePaths, ['/tmp/cache'])
assert.deepEqual(
  permView.decisions.map((d) => d.behavior),
  ['allow', 'allow_session', 'deny'],
)

// 6. MCP elicitation (simple form vs complex).
const simpleEl = cx.parseCodexElicitationRequest({
  id: 'cx-5',
  agent_kind: 'codex',
  tool_name: 'codex.elicitation',
  tool_input: {
    server_name: 'jira',
    mode: 'form',
    message: 'Enter ticket',
    simple: true,
    complex: false,
    fields: [
      { name: 'key', type: 'string', required: true },
      { name: 'points', type: 'integer', minimum: 1, maximum: 8, default: 3 },
      { name: 'notify', type: 'boolean', default: true },
      { name: 'env', type: 'enum', required: true, options: [{ value: 'prod', label: 'Production' }] },
    ],
  },
  created_at_ms: 1,
  expires_at_ms: 0,
})
assert.ok(simpleEl && simpleEl.simple && !simpleEl.complex)
const initVals = cx.initialElicitationFormValues(simpleEl.fields)
assert.equal(initVals.points, '3')
assert.equal(initVals.notify, true)
assert.equal(cx.buildElicitationFormPayload(simpleEl.fields, initVals).valid, false)
const built = cx.buildElicitationFormPayload(simpleEl.fields, { ...initVals, key: 'PROJ-1', env: 'prod' })
assert.equal(built.valid, true)
assert.deepEqual(built.payload, { key: 'PROJ-1', points: 3, notify: true, env: 'prod' })

const complexEl = cx.parseCodexElicitationRequest({
  id: 'cx-6',
  agent_kind: 'codex',
  tool_name: 'codex.elicitation',
  tool_input: {
    server_name: 'github',
    mode: 'url',
    message: 'Complete OAuth',
    url: 'https://github.com/login/device',
    simple: false,
    complex: true,
  },
  created_at_ms: 1,
  expires_at_ms: 0,
})
assert.ok(complexEl && complexEl.complex && !complexEl.simple)
assert.equal(complexEl.url, 'https://github.com/login/device')

// 7. B10: empty, missing, or unrecognized available_decisions must ONLY allow cancel (+ terminal fallback), NOT all 4.
for (const badDecisions of [[], undefined, 'invalid', ['acceptWithExecpolicyAmendment']]) {
  const v = cx.parseCodexCommandRequest({
    id: 'cx-b10',
    agent_kind: 'codex',
    tool_name: 'codex.command',
    tool_input: {
      kind: 'command',
      command: 'echo hi',
      ...(badDecisions !== undefined ? { available_decisions: badDecisions } : {}),
    },
    created_at_ms: 1,
    expires_at_ms: 0,
  })
  assert.ok(v)
  assert.deepEqual(
    v.decisions.map((d) => d.behavior),
    ['cancel'],
    `B10: expected only ['cancel'] for available_decisions=${JSON.stringify(badDecisions)}`,
  )
  assert.equal(v.fallbackOnly, true)
}

// 8. B11: enum values must NOT be trimmed, and empty-string enum option must work without colliding with placeholder.
const spacedEnumFields = [
  {
    name: 'mode',
    type: 'enum',
    required: true,
    options: [
      { value: ' x ', label: 'Spaced X' },
      { value: 'x', label: 'Plain X' },
      { value: '', label: 'Empty' },
    ],
  },
]
const initSpaced = cx.initialElicitationFormValues(spacedEnumFields)
assert.equal(initSpaced.mode, undefined, 'B11: unset enum must not default to empty string')
const builtSpaced = cx.buildElicitationFormPayload(spacedEnumFields, { mode: ' x ' })
assert.equal(builtSpaced.valid, true, 'B11: " x " must be valid without trimming')
assert.equal(builtSpaced.payload.mode, ' x ', 'B11: " x " must be preserved verbatim')
const builtEmpty = cx.buildElicitationFormPayload(spacedEnumFields, { mode: '' })
assert.equal(builtEmpty.valid, true, 'B11: explicit empty-string enum option must be valid')
assert.equal(builtEmpty.payload.mode, '', 'B11: explicit empty-string enum option preserved')

// 9. B7: expired Codex request must not be held once expires_at_ms <= nowMs, and submit error classifier must collapse on session_ended / not_found / already_resolved.
assert.equal(
  permLogic.isPermissionRequestHeld(
    { id: 'cx-exp', agent_kind: 'codex', tool_name: 'codex.question', created_at_ms: 1000, expires_at_ms: 2000 },
    2000,
  ),
  false,
  'B7: expired Codex request must not be held',
)
assert.equal(typeof cx.classifyCodexPermSubmitError, 'function', 'B7: classifyCodexPermSubmitError must exist')
assert.equal(cx.classifyCodexPermSubmitError('session_ended').collapse, true)
assert.equal(cx.classifyCodexPermSubmitError('session_ended').statusKey, 'permHook.alreadyElsewhereOrExpired')
assert.equal(cx.classifyCodexPermSubmitError('not_found').collapse, true)
assert.equal(cx.classifyCodexPermSubmitError('not_found').statusKey, 'permHook.alreadyElsewhereOrExpired')
assert.equal(cx.classifyCodexPermSubmitError('already_resolved', 'timeout').collapse, true)
assert.equal(cx.classifyCodexPermSubmitError('already_resolved', 'timeout').statusKey, 'permHook.alreadyElsewhereOrExpired')
assert.equal(cx.classifyCodexPermSubmitError('already_resolved', 'terminal').statusKey, 'permHook.alreadyTerminal')
assert.equal(cx.classifyCodexPermSubmitError('already_resolved', 'disconnected').collapse, true)
assert.equal(cx.classifyCodexPermSubmitError('already_resolved', 'disconnected').statusKey, 'permHook.codex.disconnected')
assert.equal(cx.classifyCodexPermSubmitError('already_resolved', 'disconnected').doneReason, 'disconnected')
assert.equal(cx.classifyCodexPermSubmitError('host_error').collapse, false)

// 10. B12, B13, B14 & Review-C #2 source & i18n checks.
i18n.setLang('zh-CN')
assert.ok(i18n.hasKey('permHook.alreadyElsewhereOrExpired'))
assert.ok(i18n.hasKey('permHook.codex.fallbackTitle'))
assert.equal(i18n.t('permHook.codex.disconnected'), 'Codex 连接已断开，请到终端处理。')
assert.ok(!i18n.t('permHook.codex.fallbackTitle').includes('tool_name'))
i18n.setLang('en')
assert.ok(i18n.hasKey('permHook.alreadyElsewhereOrExpired'))
assert.ok(i18n.hasKey('permHook.codex.fallbackTitle'))
assert.equal(i18n.t('permHook.codex.disconnected'), 'Codex disconnected. Please answer in the terminal.')

const cardSrc = readFileSync(fileURLToPath(new URL('../src/terminal/codexPermCard.tsx', import.meta.url)), 'utf8')
assert.ok(!cardSrc.includes('{request.tool_name}'), 'B14: fallback card must not render internal request.tool_name')
assert.ok(cardSrc.includes("t('permHook.codex.fallbackTitle')"), 'B14: fallback card must use localized fallbackTitle')
assert.ok(cardSrc.includes('keep={codexQuestionDraftKey('), 'B12: OwnBox must pass per-question keep key')
assert.ok(cardSrc.includes('key={codexQuestionDraftKey('), 'B12: OwnBox must pass per-question React key')

const cssSrc = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')
assert.match(cssSrc, /\.convo-ask-tabs li\s*\{[^}]*max-width:\s*100%/, 'B13: .convo-ask-tabs li must constrain max-width: 100%')
assert.match(cssSrc, /\.convo-ask-tabs li\s*>\s*button\s*\{[^}]*text-overflow:\s*ellipsis/, 'B13: .convo-ask-tabs li > button must truncate/wrap long headers')

// 11. Step line bug: while an approval card is pending and agent.status is still 'working',
// the work item must have live=true and moving=false so the step line shows "等你批准" (not "正在运行").
const workState = await import(toDataUrl(readFileSync(fileURLToPath(new URL('../src/terminal/workState.ts', import.meta.url)), 'utf8')))
// (convoItems' own imports, each loaded once: the same mapping test-bang-shell-card.mjs uses.)
const srcOf = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const i18nTreeUrl = toDataUrl(i18nSrc)
const convoItems = await import(toDataUrl(srcOf('../src/terminal/convoItems.ts')
  .replaceAll("'../i18n'", `'${i18nTreeUrl}'`)
  .replaceAll("'./activeStep'", `'${toDataUrl(srcOf('../src/terminal/activeStep.ts'))}'`)
  .replaceAll("'./rewindFiles'", `'${toDataUrl(srcOf('../src/terminal/rewindFiles.ts'))}'`)
  .replaceAll("'./shellCard'", `'${toDataUrl(srcOf('../src/terminal/shellCard.ts'))}'`)))
const pendingPhase = workState.resolveWorkRunningState('working', true)
assert.deepEqual(pendingPhase, { working: false, waits: true })
const approvedPhase = workState.resolveWorkRunningState('working', false)
assert.deepEqual(approvedPhase, { working: true, waits: false })

const sampleEntries = [
  { role: 'user', parts: [{ kind: 'text', text: 'run touch' }] },
  {
    role: 'assistant',
    parts: [
      {
        kind: 'tool',
        tool: { id: 'call_1', name: 'exec_command', detail: 'touch /home/alice/approved.flag', done: false },
      },
    ],
  },
]
const itemsWaiting = convoItems.items(sampleEntries, pendingPhase.working || pendingPhase.waits, pendingPhase.working)
const workWaiting = itemsWaiting.find((x) => x.kind === 'work')
assert.ok(workWaiting && workWaiting.busy, 'expected busy tool item while waiting for approval')
assert.equal(workWaiting.live, true)
assert.equal(workWaiting.moving, false, 'step line must be asks (moving=false -> 等你批准) while awaiting approval')

const itemsRunning = convoItems.items(sampleEntries, approvedPhase.working || approvedPhase.waits, approvedPhase.working)
const workRunning = itemsRunning.find((x) => x.kind === 'work')
assert.ok(workRunning && workRunning.busy)
assert.equal(workRunning.live, true)
assert.equal(workRunning.moving, true, 'step line must switch to moving=true (正在运行) after approval')

// 12. B3: diff_omitted flag and original_bytes on oversized Codex file change.
const fcOmitted = cx.parseCodexFileChangeRequest({
  id: 'cx-omitted',
  agent_kind: 'codex',
  tool_name: 'codex.file_change',
  tool_input: {
    files: [{ path: 'huge.bin', kind: 'update' }],
    reason: 'large change',
    grant_root: '/home/alice/app',
    diff_omitted: true,
    original_bytes: 320000,
  },
  created_at_ms: 1,
  expires_at_ms: 0,
})
assert.ok(fcOmitted)
assert.equal(fcOmitted.diffOmitted, true)
assert.equal(fcOmitted.originalBytes, 320000)
assert.equal(cx.codexFileChangeAllowsQuickApprove(fcOmitted), false)
assert.equal(cx.codexFileChangeAllowsQuickApprove(fcView), true)
assert.deepEqual(
  fcOmitted.decisions.map((d) => d.behavior),
  ['deny', 'cancel'],
  '#4: diff_omitted view must exclude allow and allow_session decisions',
)
assert.ok(cardSrc.includes('改动太大，差异没有显示，已停用网页直接批准'), '#4: card must render Chinese diff-omitted warning')
assert.ok(cardSrc.includes('在终端查看'), 'B3: card must provide View in terminal button in Chinese')
assert.ok(cardSrc.includes('View in terminal'), 'B3: card must provide View in terminal button in English')

// 12b. #4: Render CodexPermCard directly via renderToStaticMarkup to verify the
// actual rendered HTML omits allow / allow_session when diff_omitted=true and
// keeps them when diff_omitted=false.
globalThis.__TEST_REACT__ = React
const reactStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export const createContext = React.createContext
export const Fragment = React.Fragment
export const useContext = React.useContext
export const useEffect = React.useEffect
export const useRef = React.useRef
export const useState = React.useState
export default React
`,
).toString('base64')}`
const apiStubUrl = `data:text/javascript;base64,${Buffer.from(
  `export class ApiError extends Error { constructor(code, message) { super(message); this.code = code } }
export const api = { post: async () => ({}) }
export function errorText(e) { return String(e) }
`,
).toString('base64')}`
const askCardStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export function OwnBox() { return React.createElement('div') }
`,
).toString('base64')}`
const showTerminalStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export const ShowTerminal = React.createContext(null)
`,
).toString('base64')}`
// (The card's receipt and choice-text helpers, loaded from source: askText inlines its JSON the way test-ask-text.mjs does.)
const receiptLogicUrl = toDataUrl(
  readFileSync(fileURLToPath(new URL('../src/terminal/approvalReceiptLogic.ts', import.meta.url)), 'utf8').replace(/from '\.\.\/i18n'/g, `from '${i18nUrl}'`),
)
const askTextDataJson = readFileSync(fileURLToPath(new URL('../src/terminal/askTextData.json', import.meta.url)), 'utf8')
const askTextUrl = toDataUrl(
  readFileSync(fileURLToPath(new URL('../src/terminal/askText.ts', import.meta.url)), 'utf8')
    .replace(/from '\.\.\/i18n'/g, `from '${i18nUrl}'`)
    .replace("import askTextData from './askTextData.json'", `const askTextData = ${askTextDataJson};`),
)
const codexCardRewritten =
  `import React from '${reactStubUrl}'\n` +
  cardSrc
    .replace(/from 'react'/g, `from '${reactStubUrl}'`)
    .replace(/from '\.\.\/api'/g, `from '${apiStubUrl}'`)
    .replace(/from '\.\.\/i18n'/g, `from '${i18nUrl}'`)
    .replace(/from '\.\/askCard'/g, `from '${askCardStubUrl}'`)
    .replace(/from '\.\/showTerminal'/g, `from '${showTerminalStubUrl}'`)
    .replace(/from '\.\/codexPermLogic'/g, `from '${codexLogicUrl}'`)
    .replace(/from '\.\/structuredPermLogic'/g, `from '${permLogicUrl}'`)
    .replace(/from '\.\/approvalReceiptLogic'/g, `from '${receiptLogicUrl}'`)
    .replace(/from '\.\/askText'/g, `from '${askTextUrl}'`)
const { CodexPermissionCard } = await import(toDataUrl(codexCardRewritten, true))

const omittedReqObj = {
  id: 'cx-fc-omitted-render',
  agent_kind: 'codex',
  tool_name: 'codex.file_change',
  tool_input: {
    files: [{ path: 'src/huge.ts', kind: 'update' }],
    reason: 'large change',
    grant_root: '/home/alice/app',
    diff_omitted: true,
    original_bytes: 320000,
  },
  created_at_ms: 1,
  expires_at_ms: 0,
}
const normalReqObj = {
  id: 'cx-fc-normal-render',
  agent_kind: 'codex',
  tool_name: 'codex.file_change',
  tool_input: {
    files: [{ path: 'src/small.ts', kind: 'update', diff: '+const x = 1' }],
    reason: 'small change',
    grant_root: '/home/alice/app',
  },
  created_at_ms: 1,
  expires_at_ms: 0,
}

i18n.setLang('zh-CN')
const htmlOmittedZh = renderToStaticMarkup(
  React.createElement(CodexPermissionCard, { sessionId: 's1', pane: 'w1:p1', request: omittedReqObj }),
)
assert.ok(htmlOmittedZh.includes('在终端查看'), '#4: omitted card must render View in terminal (zh)')
assert.ok(htmlOmittedZh.includes('拒绝'), '#4: omitted card must still render Deny (zh)')
assert.ok(htmlOmittedZh.includes('取消本轮'), '#4: omitted card must still render Cancel (zh)')
assert.ok(!htmlOmittedZh.includes('>允许<'), '#4: omitted card must NOT render Allow button (zh)')
assert.ok(!htmlOmittedZh.includes('本会话都允许'), '#4: omitted card must NOT render Allow for session button (zh)')

const htmlNormalZh = renderToStaticMarkup(
  React.createElement(CodexPermissionCard, { sessionId: 's1', pane: 'w1:p1', request: normalReqObj }),
)
assert.ok(htmlNormalZh.includes('>允许<'), '#4: normal file_change card must still render Allow button (zh)')
assert.ok(htmlNormalZh.includes('本会话都允许'), '#4: normal file_change card must still render Allow for session button (zh)')

i18n.setLang('en')
const htmlOmittedEn = renderToStaticMarkup(
  React.createElement(CodexPermissionCard, { sessionId: 's1', pane: 'w1:p1', request: omittedReqObj }),
)
assert.ok(htmlOmittedEn.includes('View in terminal'), '#4: omitted card must render View in terminal (en)')
assert.ok(htmlOmittedEn.includes('>Deny<'), '#4: omitted card must still render Deny (en)')
assert.ok(htmlOmittedEn.includes('>Cancel turn<'), '#4: omitted card must still render Cancel (en)')
assert.ok(!htmlOmittedEn.includes('>Allow<'), '#4: omitted card must NOT render Allow button (en)')
assert.ok(!htmlOmittedEn.includes('Allow for session'), '#4: omitted card must NOT render Allow for session button (en)')

// 13. B4: file paths with leading/trailing whitespace must never be trimmed and must render visibly quoted.
const fcSpace = cx.parseCodexFileChangeRequest({
  id: 'cx-space',
  agent_kind: 'codex',
  tool_name: 'codex.file_change',
  tool_input: {
    files: [{ path: 'report.txt ', kind: 'update', move_path: ' final.txt  ' }],
    reason: 'rename',
    grant_root: '/home/alice/app',
  },
  created_at_ms: 1,
  expires_at_ms: 0,
})
assert.ok(fcSpace)
assert.equal(fcSpace.files.length, 1)
assert.equal(fcSpace.files[0].path, 'report.txt ', 'B4: trailing whitespace in path must not be trimmed')
assert.equal(fcSpace.files[0].movePath, ' final.txt  ', 'B4: leading/trailing whitespace in movePath must not be trimmed')
assert.equal(cx.formatCodexFilePath('report.txt '), '"report.txt "', 'B4: edge whitespace path must be quoted')
assert.equal(cx.formatCodexFilePath(' final.txt  '), '" final.txt  "', 'B4: movePath edge whitespace must be quoted')
assert.equal(cx.formatCodexFilePath('src/normal.ts'), 'src/normal.ts', 'B4: normal path remains unquoted')
assert.ok(cardSrc.includes('formatCodexFilePath('), 'B4: card must format file paths with formatCodexFilePath')
assert.ok(cardSrc.includes("whiteSpace: 'pre-wrap'"), 'B4: card must preserve whitespace visually')

// 14. Multi-question guidance & elicitation missing-field hints in CodexPermissionCard.
assert.deepEqual(cx.invalidElicitationFieldLabels(simpleEl.fields, initVals), ['key', 'env'])
assert.deepEqual(cx.invalidElicitationFieldLabels(simpleEl.fields, { ...initVals, key: 'PROJ-1', env: 'prod' }), [])
assert.deepEqual(cx.invalidElicitationFieldLabels(simpleEl.fields, { ...initVals, key: 'PROJ-1', env: 'prod', points: '99' }), ['points'])

i18n.setLang('zh-CN')
const codexMultiQHtmlZh = renderToStaticMarkup(
  React.createElement(CodexPermissionCard, {
    sessionId: 's1',
    pane: 'w1:p1',
    request: {
      id: 'cx-q-guide',
      agent_kind: 'codex',
      tool_name: 'codex.question',
      tool_input: {
        questions: [
          { id: 'q1', header: '模式', question: '选哪个模式？', options: [{ label: '快速' }] },
          { id: 'q2', header: '凭证', question: '输入凭证？', is_secret: true, is_other: true },
        ],
      },
      created_at_ms: 1,
      expires_at_ms: 0,
    },
  }),
)
assert.ok(codexMultiQHtmlZh.includes('下一题：凭证'), 'Codex multi-question card must show Next button pointing to next unanswered tab')
assert.ok(codexMultiQHtmlZh.includes('已答 0/2，还差：模式、凭证'), 'Codex multi-question card must show progress text')
assert.ok(codexMultiQHtmlZh.includes('is-todo'), 'Codex multi-question tabs must mark unanswered tabs with is-todo')
assert.ok(codexMultiQHtmlZh.includes('未答'), 'Codex multi-question tabs must include sr-only unanswered label')

const codexElicitHtmlZh = renderToStaticMarkup(
  React.createElement(CodexPermissionCard, {
    sessionId: 's1',
    pane: 'w1:p1',
    request: {
      id: 'cx-elicit-guide',
      agent_kind: 'codex',
      tool_name: 'codex.elicitation',
      tool_input: {
        server_name: 'jira',
        mode: 'form',
        message: 'Enter ticket',
        simple: true,
        complex: false,
        fields: [
          { name: 'key', title: '单号', type: 'string', required: true },
          { name: 'env', title: '环境', type: 'enum', required: true, options: [{ value: 'prod', label: 'Production' }] },
        ],
      },
      created_at_ms: 1,
      expires_at_ms: 0,
    },
  }),
)
assert.ok(codexElicitHtmlZh.includes('请先完成：单号、环境'), 'Codex elicitation card must explain why Allow is disabled')

console.log('test-codex-perm: ok')
