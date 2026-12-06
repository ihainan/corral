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
  createQuestionDrafts,
  getQuestionDraft,
  setQuestionDraft,
  isQuestionAnswered,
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
assert.equal(areAllQuestionsAnswered(qs, createQuestionDrafts()), false)

let drafts = createQuestionDrafts()
drafts = setQuestionDraft(drafts, 0, { selected: ['Lint', 'Tests'], text: '' })
drafts = setQuestionDraft(drafts, 1, { selected: [], text: 'release/v2' })
assert.equal(areAllQuestionsAnswered(qs, drafts), true)
assert.deepEqual(buildQuestionAnswersPayload(qs, drafts), [
  { index: 0, question: 'Which checks?', selected: ['Lint', 'Tests'] },
  { index: 1, question: 'Target branch?', text: 'release/v2' },
])

// 3. Duplicate question text & Object.prototype property names do NOT crash or share drafts.
const protoAndDupReq = {
  id: 'req-proto-dup',
  tool_name: 'AskUserQuestion',
  tool_input: {
    questions: [
      { question: 'constructor', multiSelect: false, options: [{ label: 'Yes' }, { label: 'No' }] },
      { question: '__proto__', multiSelect: false, options: [{ label: 'Alpha' }] },
      { question: 'toString', multiSelect: true, options: [{ label: 'X' }, { label: 'Y' }] },
      { question: 'Choose one', multiSelect: false, options: [{ label: 'First-A' }, { label: 'First-B' }] },
      { question: 'Choose one', multiSelect: false, options: [{ label: 'Second-A' }, { label: 'Second-B' }] },
    ],
  },
  created_at_ms: 1,
  expires_at_ms: 2,
}
const protoQs = parseStructuredAskQuestions(protoAndDupReq)
assert.equal(protoQs.length, 5)

let pDrafts = createQuestionDrafts()
// Empty drafts must not crash on Object.prototype property names.
for (let i = 0; i < protoQs.length; i++) {
  const d = getQuestionDraft(pDrafts, i)
  assert.deepEqual(d, { selected: [], text: '' })
  assert.equal(isQuestionAnswered(protoQs[i], pDrafts.get(i)), false)
}
assert.equal(areAllQuestionsAnswered(protoQs, pDrafts), false)

// Answering duplicate question #3 must NOT answer duplicate question #4.
pDrafts = setQuestionDraft(pDrafts, 0, { selected: ['Yes'], text: '' })
pDrafts = setQuestionDraft(pDrafts, 1, { selected: ['Alpha'], text: '' })
pDrafts = setQuestionDraft(pDrafts, 2, { selected: ['X', 'Y'], text: '' })
pDrafts = setQuestionDraft(pDrafts, 3, { selected: ['First-A'], text: '' })
assert.equal(isQuestionAnswered(protoQs[3], pDrafts.get(3)), true)
assert.equal(isQuestionAnswered(protoQs[4], pDrafts.get(4)), false)
assert.equal(areAllQuestionsAnswered(protoQs, pDrafts), false)

pDrafts = setQuestionDraft(pDrafts, 4, { selected: ['Second-B'], text: '' })
assert.equal(areAllQuestionsAnswered(protoQs, pDrafts), true)
assert.deepEqual(buildQuestionAnswersPayload(protoQs, pDrafts), [
  { index: 0, question: 'constructor', selected: ['Yes'] },
  { index: 1, question: '__proto__', selected: ['Alpha'] },
  { index: 2, question: 'toString', selected: ['X', 'Y'] },
  { index: 3, question: 'Choose one', selected: ['First-A'] },
  { index: 4, question: 'Choose one', selected: ['Second-B'] },
])

// 4. Ordinary tool approval formatting: lossless full values, collapsible previews, no silent 4000-char cut.
const longTail = ' && rm -rf /important/tail-marker'
const longCmd = 'echo ' + 'x'.repeat(5500) + longTail
const bash = formatToolApprovalView({
  id: 'r1',
  tool_name: 'Bash',
  tool_input: { command: longCmd, description: 'Check working tree', timeout: 120000, run_in_background: true },
  created_at_ms: 1,
  expires_at_ms: 2,
})
assert.equal(bash.heading, 'Bash')
assert.equal(bash.description, 'Check working tree')
const cmdField = bash.fields.find((f) => f.key === 'command')
assert.ok(cmdField, 'Bash must show command field')
assert.equal(cmdField.value, longCmd, 'Bash command must NOT be silently truncated at 4000 chars')
assert.ok(cmdField.value.endsWith(longTail))
assert.equal(cmdField.collapsible, true, 'Long Bash command must be collapsible')
assert.ok(cmdField.preview.length < cmdField.value.length, 'Collapsed preview must be shorter than full value')
assert.equal(bash.fields.find((f) => f.key === 'timeout')?.value, '120000')
assert.equal(bash.fields.find((f) => f.key === 'run_in_background')?.value, 'true')

// Edit shows file_path, replace_all, old_string, new_string in full.
const edit = formatToolApprovalView({
  id: 'r2',
  tool_name: 'Edit',
  tool_input: { file_path: 'a.go', old_string: 'foo', new_string: 'bar', replace_all: true },
  created_at_ms: 1,
  expires_at_ms: 2,
})
assert.equal(edit.fields.find((f) => f.key === 'file_path')?.value, 'a.go')
assert.equal(edit.fields.find((f) => f.key === 'replace_all')?.value, 'true')
assert.equal(edit.fields.find((f) => f.key === 'old_string')?.value, 'foo')
assert.equal(edit.fields.find((f) => f.key === 'new_string')?.value, 'bar')

// Write shows file_path and full content (collapsible when long).
const longContent = 'line\n'.repeat(200) + 'FINAL_WRITE_LINE'
const write = formatToolApprovalView({
  id: 'r3',
  tool_name: 'Write',
  tool_input: { file_path: 'out.txt', content: longContent },
  created_at_ms: 1,
  expires_at_ms: 2,
})
assert.equal(write.fields.find((f) => f.key === 'file_path')?.value, 'out.txt')
const writeContentField = write.fields.find((f) => f.key === 'content')
assert.equal(writeContentField?.value, longContent)
assert.equal(writeContentField?.collapsible, true)

// MultiEdit shows file_path and EVERY edit entry including replace_all.
const multiEdit = formatToolApprovalView({
  id: 'r4',
  tool_name: 'MultiEdit',
  tool_input: {
    file_path: 'b.go',
    edits: [
      { old_string: 'a1', new_string: 'b1', replace_all: false },
      { old_string: 'a2', new_string: 'b2', replace_all: true },
    ],
  },
  created_at_ms: 1,
  expires_at_ms: 2,
})
assert.equal(multiEdit.fields.find((f) => f.key === 'file_path')?.value, 'b.go')
assert.equal(multiEdit.fields.find((f) => f.key === 'edits[1].old_string')?.value, 'a1')
assert.equal(multiEdit.fields.find((f) => f.key === 'edits[1].new_string')?.value, 'b1')
assert.equal(multiEdit.fields.find((f) => f.key === 'edits[1].replace_all')?.value, 'false')
assert.equal(multiEdit.fields.find((f) => f.key === 'edits[2].old_string')?.value, 'a2')
assert.equal(multiEdit.fields.find((f) => f.key === 'edits[2].new_string')?.value, 'b2')
assert.equal(multiEdit.fields.find((f) => f.key === 'edits[2].replace_all')?.value, 'true')

// NotebookEdit shows notebook_path, cell_id, cell_type, edit_mode, and full new_source.
const nbEdit = formatToolApprovalView({
  id: 'r5',
  tool_name: 'NotebookEdit',
  tool_input: {
    notebook_path: 'nb.ipynb',
    cell_id: 'cell-7',
    cell_type: 'code',
    edit_mode: 'replace',
    new_source: 'print("hello")',
  },
  created_at_ms: 1,
  expires_at_ms: 2,
})
assert.equal(nbEdit.fields.find((f) => f.key === 'notebook_path')?.value, 'nb.ipynb')
assert.equal(nbEdit.fields.find((f) => f.key === 'cell_id')?.value, 'cell-7')
assert.equal(nbEdit.fields.find((f) => f.key === 'cell_type')?.value, 'code')
assert.equal(nbEdit.fields.find((f) => f.key === 'edit_mode')?.value, 'replace')
assert.equal(nbEdit.fields.find((f) => f.key === 'new_source')?.value, 'print("hello")')

// Unknown tool with huge deeply nested input shows complete collapsible raw JSON.
const deepUnknown = formatToolApprovalView({
  id: 'r6',
  tool_name: 'mcp__custom__deploy',
  tool_input: {
    env: { prod: { region: { cluster: { payload: 'Z'.repeat(5000) + '_END_DEEP' } } } },
  },
  created_at_ms: 1,
  expires_at_ms: 2,
})
assert.equal(deepUnknown.isRawJson, true)
assert.equal(deepUnknown.fields.length, 1)
assert.equal(deepUnknown.fields[0].collapsible, true)
assert.ok(deepUnknown.fields[0].value.includes('_END_DEEP'), 'Unknown tool raw JSON must not truncate')

// 5. Outcome classification and fallback detection.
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

// 6. Bilingual i18n keys exist in both zh and en sections.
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
  'permHook.showFull',
  'permHook.collapse',
]) {
  const count = i18nSrc.split(`'${key}':`).length - 1
  assert.equal(count, 2, `${key} must be defined in both zh and en (found ${count})`)
}

// 7. Card renders expand/collapse controls, keeps submit + cancel in one action row, and uses Map/index keys (never plain-object drafts[q.question]).
const cardSrc = readFileSync(fileURLToPath(new URL('../src/terminal/structuredPermCard.tsx', import.meta.url)), 'utf8')
assert.ok(cardSrc.includes('permHook.showFull') && cardSrc.includes('permHook.collapse'), 'StructuredPermissionCard must render expand/collapse toggles')
assert.ok(!cardSrc.includes('drafts[curQ.question]') && !cardSrc.includes('drafts[q.question]'), 'StructuredPermissionCard must not index drafts by question text')
const moreIdx = cardSrc.indexOf('<div className="convo-ask-more">')
const goIdx = cardSrc.indexOf('className="btn btn-primary convo-ask-go"')
const cancelIdx = cardSrc.indexOf('className="btn btn-ghost btn-sm convo-ask-act"')
assert.ok(moreIdx >= 0 && goIdx > moreIdx && cancelIdx > goIdx, 'StructuredPermissionCard must place submit and cancel buttons inside the same convo-ask-more row')

// 8. AgentsChat suppresses InlineReply when a structured permission request is pending.
const chatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
assert.ok(chatSrc.includes('suppressScreenCard && structuredPerm ?'), 'AgentsChat must suppress InlineReply while structuredPerm is pending')
assert.ok(chatSrc.includes('<StructuredPermissionCard'), 'AgentsChat must render StructuredPermissionCard')

console.log('structured perm tests: all passed')
