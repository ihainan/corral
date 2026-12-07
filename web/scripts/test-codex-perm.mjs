import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

function toDataUrl(tsSource) {
  const { outputText } = ts.transpileModule(tsSource, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const i18n = await import(toDataUrl(i18nSrc))

const permLogicSrc = readFileSync(fileURLToPath(new URL('../src/terminal/structuredPermLogic.ts', import.meta.url)), 'utf8')
const permLogicUrl = toDataUrl(permLogicSrc)
const permLogic = await import(permLogicUrl)

// Rewrite relative import of ./structuredPermLogic inside codexPermLogic.ts to our data URL.
const codexLogicSrc = readFileSync(fileURLToPath(new URL('../src/terminal/codexPermLogic.ts', import.meta.url)), 'utf8').replace(
  /from '\.\/structuredPermLogic'/g,
  `from '${permLogicUrl}'`,
)
const cx = await import(toDataUrl(codexLogicSrc))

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

console.log('test-codex-perm: ok')
