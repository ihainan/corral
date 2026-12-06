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

const logicSrc = readFileSync(fileURLToPath(new URL('../src/terminal/structuredPermLogic.ts', import.meta.url)), 'utf8')
const {
  shouldSuppressScreenCard,
  parseStructuredAskQuestions,
  formatToolApprovalView,
  areAllQuestionsAnswered,
  buildQuestionAnswersPayload,
  classifyPermissionOutcome,
  isFallbackOutcome,
} = await import(toDataUrl(logicSrc))

// 1. Screen-parsed card suppression while a structured request is pending.
assert.equal(shouldSuppressScreenCard(undefined), false)
assert.equal(shouldSuppressScreenCard(null), false)
assert.equal(
  shouldSuppressScreenCard({
    id: 'req-1',
    tool_name: 'Bash',
    tool_input: { command: 'ls' },
    created_at_ms: 1,
    expires_at_ms: 2,
  }),
  true,
)

// 2. AskUserQuestion parsing + multi-question / multi-select / typed Other payload building.
const askReq = {
  id: 'req-ask',
  tool_name: 'AskUserQuestion',
  tool_input: {
    questions: [
      {
        header: 'Checks',
        question: 'Which checks?',
        multiSelect: true,
        options: [
          { label: 'Lint', description: 'Run linter' },
          { label: 'Tests', description: 'Run tests' },
        ],
      },
      {
        header: 'Branch',
        question: 'Target branch?',
        multiSelect: false,
        options: [{ label: 'main' }, { label: 'dev' }],
      },
    ],
  },
  created_at_ms: 1,
  expires_at_ms: 2,
}
const qs = parseStructuredAskQuestions(askReq)
assert.equal(qs.length, 2)
assert.equal(qs[0].multiSelect, true)
assert.equal(qs[1].multiSelect, false)
assert.equal(areAllQuestionsAnswered(qs, {}), false)

const drafts = {
  'Which checks?': { selected: ['Lint', 'Tests'], text: '' },
  'Target branch?': { selected: [], text: 'release/v2' },
}
assert.equal(areAllQuestionsAnswered(qs, drafts), true)
assert.deepEqual(buildQuestionAnswersPayload(qs, drafts), [
  { question: 'Which checks?', selected: ['Lint', 'Tests'] },
  { question: 'Target branch?', text: 'release/v2' },
])

// 3. Ordinary tool approval formatting.
const bash = formatToolApprovalView({
  id: 'r1',
  tool_name: 'Bash',
  tool_input: { command: 'git status', description: 'Check working tree' },
  created_at_ms: 1,
  expires_at_ms: 2,
})
assert.equal(bash.heading, 'Bash')
assert.equal(bash.description, 'Check working tree')
assert.equal(bash.body, 'git status')

const edit = formatToolApprovalView({
  id: 'r2',
  tool_name: 'Edit',
  tool_input: { file_path: 'a.go', old_string: 'foo', new_string: 'bar' },
  created_at_ms: 1,
  expires_at_ms: 2,
})
assert.equal(edit.description, 'a.go')
assert.ok(edit.body.includes('- foo') && edit.body.includes('+ bar'))

// 4. Outcome classification and fallback detection.
assert.equal(classifyPermissionOutcome({ id: '1', tool_name: 'Bash', reason: 'corral', at_ms: 1 }), 'answered_here')
assert.equal(classifyPermissionOutcome({ id: '1', tool_name: 'Bash', reason: 'terminal', at_ms: 1 }), 'answered_terminal')
assert.equal(classifyPermissionOutcome({ id: '1', tool_name: 'Bash', reason: 'timeout', at_ms: 1 }), 'fallback_timeout')
assert.equal(classifyPermissionOutcome({ id: '1', tool_name: 'Bash', reason: 'closed', at_ms: 1 }), 'fallback_released')
assert.equal(classifyPermissionOutcome({ id: '1', tool_name: 'Bash', reason: 'disconnected', at_ms: 1 }), 'fallback_disconnected')
assert.equal(isFallbackOutcome({ id: '1', tool_name: 'Bash', reason: 'corral', at_ms: 1 }), false)
assert.equal(isFallbackOutcome({ id: '1', tool_name: 'Bash', reason: 'terminal', at_ms: 1 }), false)
assert.equal(isFallbackOutcome({ id: '1', tool_name: 'Bash', reason: 'timeout', at_ms: 1 }), true)
assert.equal(isFallbackOutcome({ id: '1', tool_name: 'Bash', reason: 'closed', at_ms: 1 }), true)
assert.equal(isFallbackOutcome({ id: '1', tool_name: 'Bash', reason: 'disconnected', at_ms: 1 }), true)

// 5. Bilingual i18n keys exist in both zh and en sections.
const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
for (const key of [
  'permHook.allow',
  'permHook.deny',
  'permHook.denyWithNote',
  'permHook.answeredHere',
  'permHook.answeredTerminal',
  'permHook.alreadyTerminal',
  'permHook.fallbackTimeout',
  'permHook.fallbackReleased',
  'permHook.fallbackDisconnected',
]) {
  const count = i18nSrc.split(`'${key}':`).length - 1
  assert.equal(count, 2, `${key} must be defined in both zh and en (found ${count})`)
}

// 6. AgentsChat suppresses InlineReply when a structured permission request is pending.
const chatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
assert.ok(chatSrc.includes('suppressScreenCard && structuredPerm ?'), 'AgentsChat must suppress InlineReply while structuredPerm is pending')
assert.ok(chatSrc.includes('<StructuredPermissionCard'), 'AgentsChat must render StructuredPermissionCard')

console.log('structured perm tests: all passed')
