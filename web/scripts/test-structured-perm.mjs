import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function toDataUrl(tsSource) {
  const { outputText } = ts.transpileModule(tsSource, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

// Stub browser globals so i18n.ts can be imported directly in Node.
globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const i18nSrcRaw = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const i18n = await import(toDataUrl(i18nSrcRaw))

const logicSrc = readFileSync(fileURLToPath(new URL('../src/terminal/structuredPermLogic.ts', import.meta.url)), 'utf8')
const {
  isSubagentPermissionRequest,
  isPermissionRequestHeld,
  activeHeldPermissionRequests,
  mergeSubagentPermRequests,
  shouldSuppressScreenCard,
  initialSubagentDeadlineMs,
  remainingSubagentSeconds,
  formatPermissionCardHeading,
  promptHeadToolName,
  formatScreenSubagentHeading,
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
assert.equal(bash.fields.find((f) => f.key === 'description'), undefined, 'Bash subtitle description must not be repeated as a field')
const cmdField = bash.fields.find((f) => f.key === 'command')
assert.ok(cmdField, 'Bash must show command field')
assert.equal(cmdField.value, longCmd, 'Bash command must NOT be silently truncated at 4000 chars')
assert.ok(cmdField.value.endsWith(longTail))
assert.equal(cmdField.collapsible, true, 'Long Bash command must be collapsible')
assert.ok(cmdField.preview.length < cmdField.value.length, 'Collapsed preview must be shorter than full value')
assert.equal(bash.fields.find((f) => f.key === 'timeout')?.value, '120000')
assert.equal(bash.fields.find((f) => f.key === 'run_in_background')?.value, 'Yes')
assert.equal(bash.fields.find((f) => f.key === 'run_in_background')?.code, false)

// Edit shows file_path, replace_all, old_string, new_string in full.
const edit = formatToolApprovalView({
  id: 'r2',
  tool_name: 'Edit',
  tool_input: { file_path: 'a.go', old_string: 'foo', new_string: 'bar', replace_all: true },
  created_at_ms: 1,
  expires_at_ms: 2,
})
assert.equal(edit.fields.find((f) => f.key === 'file_path')?.value, 'a.go')
assert.equal(edit.fields.find((f) => f.key === 'replace_all')?.value, 'Yes')
assert.equal(edit.fields.find((f) => f.key === 'replace_all')?.code, false)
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
assert.equal(multiEdit.fields.find((f) => f.key === 'edits[1].replace_all')?.value, 'No')
assert.equal(multiEdit.fields.find((f) => f.key === 'edits[2].old_string')?.value, 'a2')
assert.equal(multiEdit.fields.find((f) => f.key === 'edits[2].new_string')?.value, 'b2')
assert.equal(multiEdit.fields.find((f) => f.key === 'edits[2].replace_all')?.value, 'Yes')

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
const i18nSrc = i18nSrcRaw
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
  'permHook.yes',
  'permHook.no',
  'permHook.field.command',
  'permHook.field.description',
  'permHook.field.timeout',
  'permHook.field.run_in_background',
  'permHook.field.file_path',
  'permHook.field.old_string',
  'permHook.field.new_string',
  'permHook.field.replace_all',
  'permHook.field.content',
  'permHook.field.edits',
  'permHook.field.notebook_path',
  'permHook.field.new_source',
  'permHook.field.cell_id',
  'permHook.field.edit_mode',
  'permHook.field.url',
  'permHook.field.prompt',
  'permHook.field.query',
  'permHook.field.pattern',
  'permHook.field.path',
]) {
  const count = i18nSrc.split(`'${key}':`).length - 1
  assert.equal(count, 2, `${key} must be defined in both zh and en (found ${count})`)
}

// 7. Subtitle deduplication across Bash and other tools.
{
  i18n.setLang('zh-CN')
  // Bash short single-line description appears ONLY as subtitle, never repeated as a field.
  const bashSimple = formatToolApprovalView(
    {
      id: 'sub-1',
      tool_name: 'Bash',
      tool_input: { command: 'touch /home/alice/ccperm/approved-by-hook', description: 'Create the approved marker' },
      created_at_ms: 1,
      expires_at_ms: 2,
    },
    i18n.t,
  )
  assert.equal(bashSimple.description, 'Create the approved marker')
  assert.deepEqual(
    bashSimple.fields.map((f) => f.key),
    ['command'],
    'Bash must not repeat description as a field when already shown as subtitle',
  )
  assert.equal(bashSimple.fields[0].label, '命令')

  // Multiline or >600-char description stays as a translated field instead of subtitle.
  const bashMultiline = formatToolApprovalView(
    {
      id: 'sub-2',
      tool_name: 'Bash',
      tool_input: { command: 'ls', description: 'Line 1\nLine 2' },
      created_at_ms: 1,
      expires_at_ms: 2,
    },
    i18n.t,
  )
  assert.equal(bashMultiline.description, undefined)
  const descField = bashMultiline.fields.find((f) => f.key === 'description')
  assert.ok(descField, 'Multiline Bash description must be shown as a field')
  assert.equal(descField.label, '说明')
  assert.equal(descField.value, 'Line 1\nLine 2')

  // When any field's value matches the subtitle, do not repeat it (Bash and other tools).
  const bashSameAsCmd = formatToolApprovalView(
    {
      id: 'sub-3',
      tool_name: 'Bash',
      tool_input: { command: 'git status', description: 'git status' },
      created_at_ms: 1,
      expires_at_ms: 2,
    },
    i18n.t,
  )
  assert.equal(bashSameAsCmd.description, 'git status')
  assert.equal(bashSameAsCmd.fields.length, 0, 'Field matching subtitle must not be repeated')

  // Same rule for any other known tool (e.g. WebFetch, Edit, Glob, Read).
  const wfDedup = formatToolApprovalView(
    {
      id: 'sub-4',
      tool_name: 'WebFetch',
      tool_input: { url: 'https://example.com', prompt: 'Summarize docs', description: 'Summarize docs' },
      created_at_ms: 1,
      expires_at_ms: 2,
    },
    i18n.t,
  )
  assert.equal(wfDedup.description, 'Summarize docs')
  assert.deepEqual(
    wfDedup.fields.map((f) => f.key),
    ['url'],
    'WebFetch must not repeat description or a field whose value already equals the subtitle',
  )

  const editDedup = formatToolApprovalView(
    {
      id: 'sub-5',
      tool_name: 'Edit',
      tool_input: { file_path: 'a.go', old_string: 'old', new_string: 'new', description: 'Fix typo' },
      created_at_ms: 1,
      expires_at_ms: 2,
    },
    i18n.t,
  )
  assert.equal(editDedup.description, 'Fix typo')
  assert.equal(editDedup.fields.find((f) => f.key === 'description'), undefined)

  // Boolean field value ("是") must NOT be dropped just because subtitle happens to be "是".
  const boolNotDropped = formatToolApprovalView(
    {
      id: 'sub-6',
      tool_name: 'Bash',
      tool_input: { command: 'echo ok', description: '是', run_in_background: true },
      created_at_ms: 1,
      expires_at_ms: 2,
    },
    i18n.t,
  )
  assert.equal(boolNotDropped.description, '是')
  assert.equal(boolNotDropped.fields.find((f) => f.key === 'run_in_background')?.value, '是')
}

// 8. Translated field labels and boolean formatting in zh and en; unknown tools/fields keep raw keys.
{
  const checkLocale = (lang, expected) => {
    i18n.setLang(lang)

    const bashV = formatToolApprovalView(
      {
        id: `tr-bash-${lang}`,
        tool_name: 'Bash',
        tool_input: {
          command: 'ls -la',
          description: 'line1\nline2',
          timeout: 5000,
          run_in_background: false,
          custom_flag: true,
        },
        created_at_ms: 1,
        expires_at_ms: 2,
      },
      i18n.t,
    )
    assert.equal(bashV.fields.find((f) => f.key === 'command')?.label, expected.command)
    assert.equal(bashV.fields.find((f) => f.key === 'description')?.label, expected.description)
    assert.equal(bashV.fields.find((f) => f.key === 'timeout')?.label, expected.timeout)
    const bgField = bashV.fields.find((f) => f.key === 'run_in_background')
    assert.equal(bgField?.label, expected.run_in_background)
    assert.equal(bgField?.value, expected.no)
    assert.equal(bgField?.code, false)
    const customFlag = bashV.fields.find((f) => f.key === 'custom_flag')
    assert.equal(customFlag?.label, 'custom_flag', 'Unknown field must keep raw key')
    assert.equal(customFlag?.isRawLabel, true)
    assert.equal(customFlag?.value, expected.yes, 'Unknown boolean field must still format as Yes/No (是/否)')
    assert.equal(customFlag?.code, false)

    const editV = formatToolApprovalView(
      {
        id: `tr-edit-${lang}`,
        tool_name: 'Edit',
        tool_input: { file_path: 'a.ts', old_string: 'x', new_string: 'y', replace_all: true },
        created_at_ms: 1,
        expires_at_ms: 2,
      },
      i18n.t,
    )
    assert.equal(editV.fields.find((f) => f.key === 'file_path')?.label, expected.file_path)
    assert.equal(editV.fields.find((f) => f.key === 'old_string')?.label, expected.old_string)
    assert.equal(editV.fields.find((f) => f.key === 'new_string')?.label, expected.new_string)
    assert.equal(editV.fields.find((f) => f.key === 'replace_all')?.label, expected.replace_all)
    assert.equal(editV.fields.find((f) => f.key === 'replace_all')?.value, expected.yes)

    const writeV = formatToolApprovalView(
      {
        id: `tr-write-${lang}`,
        tool_name: 'Write',
        tool_input: { file_path: 'b.ts', content: 'hello' },
        created_at_ms: 1,
        expires_at_ms: 2,
      },
      i18n.t,
    )
    assert.equal(writeV.fields.find((f) => f.key === 'file_path')?.label, expected.file_path)
    assert.equal(writeV.fields.find((f) => f.key === 'content')?.label, expected.content)

    const meEmpty = formatToolApprovalView(
      {
        id: `tr-me-empty-${lang}`,
        tool_name: 'MultiEdit',
        tool_input: { file_path: 'c.ts', edits: [] },
        created_at_ms: 1,
        expires_at_ms: 2,
      },
      i18n.t,
    )
    assert.equal(meEmpty.fields.find((f) => f.key === 'file_path')?.label, expected.file_path)
    assert.equal(meEmpty.fields.find((f) => f.key === 'edits')?.label, expected.edits)

    const meItems = formatToolApprovalView(
      {
        id: `tr-me-items-${lang}`,
        tool_name: 'MultiEdit',
        tool_input: {
          file_path: 'c.ts',
          edits: [{ old_string: 'a', new_string: 'b', replace_all: false, extra_meta: 'v' }],
        },
        created_at_ms: 1,
        expires_at_ms: 2,
      },
      i18n.t,
    )
    assert.equal(meItems.fields.find((f) => f.key === 'edits[1].old_string')?.label, `${expected.edits} #1 · ${expected.old_string}`)
    assert.equal(meItems.fields.find((f) => f.key === 'edits[1].new_string')?.label, `${expected.edits} #1 · ${expected.new_string}`)
    assert.equal(meItems.fields.find((f) => f.key === 'edits[1].replace_all')?.label, `${expected.edits} #1 · ${expected.replace_all}`)
    assert.equal(meItems.fields.find((f) => f.key === 'edits[1].replace_all')?.value, expected.no)
    assert.equal(meItems.fields.find((f) => f.key === 'edits[1].extra_meta')?.label, `${expected.edits} #1 · extra_meta`)

    const nbV = formatToolApprovalView(
      {
        id: `tr-nb-${lang}`,
        tool_name: 'NotebookEdit',
        tool_input: {
          notebook_path: 'nb.ipynb',
          file_path: 'nb.ipynb',
          new_source: '1+1',
          cell_id: 'c1',
          edit_mode: 'replace',
          cell_type: 'code',
        },
        created_at_ms: 1,
        expires_at_ms: 2,
      },
      i18n.t,
    )
    assert.equal(nbV.fields.find((f) => f.key === 'notebook_path')?.label, expected.notebook_path)
    assert.equal(nbV.fields.find((f) => f.key === 'file_path')?.label, expected.file_path)
    assert.equal(nbV.fields.find((f) => f.key === 'new_source')?.label, expected.new_source)
    assert.equal(nbV.fields.find((f) => f.key === 'cell_id')?.label, expected.cell_id)
    assert.equal(nbV.fields.find((f) => f.key === 'edit_mode')?.label, expected.edit_mode)
    assert.equal(nbV.fields.find((f) => f.key === 'cell_type')?.label, 'cell_type')
    assert.equal(nbV.fields.find((f) => f.key === 'cell_type')?.isRawLabel, true)

    const wfV = formatToolApprovalView(
      {
        id: `tr-wf-${lang}`,
        tool_name: 'WebFetch',
        tool_input: { url: 'https://example.com', prompt: 'Read' },
        created_at_ms: 1,
        expires_at_ms: 2,
      },
      i18n.t,
    )
    assert.equal(wfV.fields.find((f) => f.key === 'url')?.label, expected.url)
    assert.equal(wfV.fields.find((f) => f.key === 'prompt')?.label, expected.prompt)

    const wsV = formatToolApprovalView(
      {
        id: `tr-ws-${lang}`,
        tool_name: 'WebSearch',
        tool_input: { query: 'corral', allowed_domains: ['example.com'] },
        created_at_ms: 1,
        expires_at_ms: 2,
      },
      i18n.t,
    )
    assert.equal(wsV.fields.find((f) => f.key === 'query')?.label, expected.query)
    assert.equal(wsV.fields.find((f) => f.key === 'allowed_domains')?.label, 'allowed_domains')

    const readV = formatToolApprovalView(
      {
        id: `tr-read-${lang}`,
        tool_name: 'Read',
        tool_input: { file_path: 'README.md', offset: 10 },
        created_at_ms: 1,
        expires_at_ms: 2,
      },
      i18n.t,
    )
    assert.equal(readV.fields.find((f) => f.key === 'file_path')?.label, expected.file_path)
    assert.equal(readV.fields.find((f) => f.key === 'offset')?.label, 'offset')

    const globV = formatToolApprovalView(
      {
        id: `tr-glob-${lang}`,
        tool_name: 'Glob',
        tool_input: { pattern: '**/*.ts', path: 'web/src', extra_glob: 'x' },
        created_at_ms: 1,
        expires_at_ms: 2,
      },
      i18n.t,
    )
    assert.equal(globV.isRawJson, false)
    assert.equal(globV.fields.find((f) => f.key === 'pattern')?.label, expected.pattern)
    assert.equal(globV.fields.find((f) => f.key === 'path')?.label, expected.path)
    assert.equal(globV.fields.find((f) => f.key === 'extra_glob')?.label, 'extra_glob')

    const grepV = formatToolApprovalView(
      {
        id: `tr-grep-${lang}`,
        tool_name: 'Grep',
        tool_input: { pattern: 'permHook', path: 'web/src', multiline: true },
        created_at_ms: 1,
        expires_at_ms: 2,
      },
      i18n.t,
    )
    assert.equal(grepV.isRawJson, false)
    assert.equal(grepV.fields.find((f) => f.key === 'pattern')?.label, expected.pattern)
    assert.equal(grepV.fields.find((f) => f.key === 'path')?.label, expected.path)
    assert.equal(grepV.fields.find((f) => f.key === 'multiline')?.label, 'multiline')
    assert.equal(grepV.fields.find((f) => f.key === 'multiline')?.value, expected.yes)

    // Unknown tool keeps raw JSON and raw keys.
    const unknownV = formatToolApprovalView(
      {
        id: `tr-unknown-${lang}`,
        tool_name: 'mcp__foo__bar',
        tool_input: { command: 'not-bash', enabled: true },
        created_at_ms: 1,
        expires_at_ms: 2,
      },
      i18n.t,
    )
    assert.equal(unknownV.isRawJson, true)
    assert.equal(unknownV.fields[0].label, 'JSON')
    assert.ok(unknownV.fields[0].value.includes('"command"'))
    assert.ok(unknownV.fields[0].value.includes('"enabled": true'))
  }

  checkLocale('zh-CN', {
    yes: '是',
    no: '否',
    command: '命令',
    description: '说明',
    timeout: '超时',
    run_in_background: '后台运行',
    file_path: '文件',
    old_string: '原内容',
    new_string: '新内容',
    replace_all: '全部替换',
    content: '内容',
    edits: '修改',
    notebook_path: '笔记本',
    new_source: '新内容',
    cell_id: '单元格',
    edit_mode: '方式',
    url: '网址',
    prompt: '要求',
    query: '搜索词',
    pattern: '模式',
    path: '路径',
  })

  checkLocale('en', {
    yes: 'Yes',
    no: 'No',
    command: 'Command',
    description: 'Description',
    timeout: 'Timeout',
    run_in_background: 'Run in background',
    file_path: 'File',
    old_string: 'Old content',
    new_string: 'New content',
    replace_all: 'Replace all',
    content: 'Content',
    edits: 'Edits',
    notebook_path: 'Notebook',
    new_source: 'New content',
    cell_id: 'Cell',
    edit_mode: 'Mode',
    url: 'URL',
    prompt: 'Prompt',
    query: 'Query',
    pattern: 'Pattern',
    path: 'Path',
  })
}

// 9. Card renders expand/collapse controls, passes translator t, keeps submit + cancel in one action row, and uses Map/index keys (never plain-object drafts[q.question]).
const cardSrc = readFileSync(fileURLToPath(new URL('../src/terminal/structuredPermCard.tsx', import.meta.url)), 'utf8')
assert.ok(cardSrc.includes('formatToolApprovalView(request, t)'), 'StructuredPermissionCard must pass i18n translator t to formatToolApprovalView')
assert.ok(cardSrc.includes('permHook.showFull') && cardSrc.includes('permHook.collapse'), 'StructuredPermissionCard must render expand/collapse toggles')
assert.ok(!cardSrc.includes('drafts[curQ.question]') && !cardSrc.includes('drafts[q.question]'), 'StructuredPermissionCard must not index drafts by question text')
const moreIdx = cardSrc.indexOf('<div className="convo-ask-more">')
const goIdx = cardSrc.indexOf('className="btn btn-primary convo-ask-go"')
const cancelIdx = cardSrc.indexOf('className="btn btn-ghost btn-sm convo-ask-act"')
assert.ok(moreIdx >= 0 && goIdx > moreIdx && cancelIdx > goIdx, 'StructuredPermissionCard must place submit and cancel buttons inside the same convo-ask-more row')

// 8. AgentsChat suppresses InlineReply when a structured permission request is pending.
const chatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
assert.ok(chatSrc.includes('suppressScreenCard && structuredPerms.length > 0 ?'), 'AgentsChat must suppress InlineReply while structuredPerms is pending')
assert.ok(chatSrc.includes('<StructuredPermissionStack'), 'AgentsChat must render StructuredPermissionStack')

// 10. Phase 2b: subagent attribution, countdown, release button, screen-card suppression only while held, and subagent thread merge.
{
  const nowMs = 1_700_000_000_000
  const subBash = {
    id: 'sub-req-1',
    tool_name: 'Bash',
    tool_input: { command: 'git diff' },
    agent_id: 'a50315160ce91a930',
    agent_type: 'general-purpose',
    created_at_ms: nowMs,
    expires_at_ms: nowMs + 30_000,
    remaining_ms: 25_200,
  }
  const subAsk = {
    id: 'sub-req-2',
    tool_name: 'AskUserQuestion',
    tool_input: { questions: [{ question: 'Run migrations?', options: [{ label: 'Yes' }, { label: 'No' }] }] },
    agent_id: 'b9999',
    agent_type: 'Explore',
    created_at_ms: nowMs + 1000,
    expires_at_ms: nowMs + 31_000,
  }
  const mainWithTypeOnly = {
    id: 'main-req-1',
    tool_name: 'Bash',
    tool_input: { command: 'ls' },
    agent_type: 'code-reviewer',
    created_at_ms: nowMs,
    expires_at_ms: nowMs + 600_000,
  }

  assert.equal(isSubagentPermissionRequest(subBash), true)
  assert.equal(isSubagentPermissionRequest(mainWithTypeOnly), false, 'agent_type without agent_id must be main agent')

  // Attribution headings in zh and en.
  i18n.setLang('zh-CN')
  assert.equal(formatPermissionCardHeading(subBash, 'Bash', false, i18n.t), '子智能体（general-purpose）请求运行 Bash')
  assert.equal(formatPermissionCardHeading(subAsk, '', true, i18n.t), '子智能体（Explore）提问')
  assert.equal(formatPermissionCardHeading({ ...subBash, agent_type: '' }, 'Bash', false, i18n.t), '子智能体请求运行 Bash')
  assert.equal(formatPermissionCardHeading(mainWithTypeOnly, 'Bash', false, i18n.t), '允许运行 Bash？')

  i18n.setLang('en')
  assert.equal(formatPermissionCardHeading(subBash, 'Bash', false, i18n.t), 'Subagent (general-purpose) wants to run Bash')
  assert.equal(formatPermissionCardHeading(subAsk, '', true, i18n.t), 'Subagent (Explore) asks')
  assert.equal(formatPermissionCardHeading({ ...subAsk, agent_type: '' }, '', true, i18n.t), 'Subagent asks')

  // Countdown math prefers clock-skew-safe remaining_ms when provided, else expires_at_ms.
  const dl1 = initialSubagentDeadlineMs(subBash, nowMs)
  assert.equal(dl1, nowMs + 25_200)
  assert.equal(remainingSubagentSeconds(dl1, nowMs), 26)
  assert.equal(remainingSubagentSeconds(dl1, nowMs + 25_200), 0)
  assert.equal(remainingSubagentSeconds(initialSubagentDeadlineMs(subAsk, nowMs), nowMs), 31)

  // Screen-card suppression holds ONLY while a request is actively held (not released or expired).
  assert.equal(shouldSuppressScreenCard([subBash], nowMs), true)
  assert.equal(shouldSuppressScreenCard([subBash], nowMs, new Set(['sub-req-1'])), false, 'releasing card must stop screen-card suppression')
  assert.equal(shouldSuppressScreenCard([{ ...subBash, remaining_ms: 0 }], nowMs), false, 'expired remaining_ms must stop screen-card suppression')
  assert.equal(shouldSuppressScreenCard([subAsk], nowMs + 31_000), false, 'expired expires_at_ms must stop screen-card suppression')
  assert.equal(shouldSuppressScreenCard([], nowMs), false)

  // Multiple subagents keep arrival order and filter cleanly for a subagent thread.
  const held = activeHeldPermissionRequests([subBash, subAsk], nowMs)
  assert.deepEqual(held.map((r) => r.id), ['sub-req-1', 'sub-req-2'])
  assert.deepEqual(mergeSubagentPermRequests([subBash, subAsk], [subAsk], 'b9999').map((r) => r.id), ['sub-req-2'])
  assert.deepEqual(mergeSubagentPermRequests([subBash, subAsk], [subAsk], 'b9999', new Set(['sub-req-2'])), [])

  // Outcome classification for move-to-terminal.
  assert.equal(classifyPermissionOutcome({ id: '1', tool_name: 'Bash', reason: 'to_terminal', at_ms: 1 }), 'moved_to_terminal')
  assert.equal(isFallbackOutcome({ id: '1', tool_name: 'Bash', reason: 'to_terminal', at_ms: 1 }), true)

  // Card component includes countdown, release button, release endpoint, and subagent heading.
  assert.ok(cardSrc.includes('permHook.subagentCountdown'), 'StructuredPermissionCard must render subagent countdown')
  assert.ok(cardSrc.includes('permHook.moveToTerminal'), 'StructuredPermissionCard must render Move to terminal button')
  assert.ok(cardSrc.includes('/conversation/permission/release'), 'StructuredPermissionCard must POST to /conversation/permission/release')
  assert.ok(cardSrc.includes('formatPermissionCardHeading'), 'StructuredPermissionCard must use formatPermissionCardHeading')

  // All phase 2b zh/en i18n keys exist in both locales.
  for (const key of [
    'settings.subagentPermHold',
    'settings.subagentPermHoldHint',
    'settings.subagentPermHold0',
    'settings.subagentPermHold15',
    'settings.subagentPermHold30',
    'settings.subagentPermHold60',
    'settings.subagentPermHold120',
    'settings.subagentPermHold300',
    'settings.subagentPermHold600',
    'permHook.subagentToolApproval',
    'permHook.subagentToolApprovalAnon',
    'permHook.subagentQuestion',
    'permHook.subagentQuestionAnon',
    'permHook.subagentCountdown',
    'permHook.moveToTerminal',
    'permHook.movedToTerminal',
  ]) {
    const count = i18nSrc.split(`'${key}':`).length - 1
    assert.equal(count, 2, `${key} must be defined in both zh and en (found ${count})`)
  }
}

// 11. Round 2: screen card subagent attribution heading matches structured card wording.
{
  const screenDecorUrl = toDataUrl(readFileSync(fileURLToPath(new URL('../src/terminal/screenDecor.ts', import.meta.url)), 'utf8'))
  const menuSrc = readFileSync(fileURLToPath(new URL('../src/terminal/menu.ts', import.meta.url)), 'utf8').replace(
    "'./screenDecor'",
    JSON.stringify(screenDecorUrl),
  )
  const { promptBlock } = await import(toDataUrl(menuSrc))

  const subScreen = [
    '────────────────────────────────────────────────────────────────────────',
    ' Bash command · from the general-purpose agent',
    ' Tip: auto mode handles these prompts for you — choose "switch to auto mode" below',
    ' Sub marker',
    '╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌',
    ' touch /home/alice/ccprobe/sub-approved',
    '╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌',
    ' Do you want to proceed?',
    ' ❯ 1. Yes',
    '   2. No',
    ' Esc to cancel · Tab to amend',
  ].join('\n')
  const block = promptBlock(subScreen)
  assert.ok(block && block.head === 'Bash command' && block.agent === 'general-purpose')

  i18n.setLang('zh-CN')
  assert.equal(formatScreenSubagentHeading(block, i18n.t), '子智能体（general-purpose）请求运行 Bash')
  assert.equal(
    formatScreenSubagentHeading(block, i18n.t),
    formatPermissionCardHeading({ id: 'r1', tool_name: 'Bash', agent_id: 'a1', agent_type: 'general-purpose', created_at_ms: 1, expires_at_ms: 2 }, 'Bash', false, i18n.t),
    'screen card attribution must match structured card heading in zh-CN',
  )

  i18n.setLang('en')
  assert.equal(formatScreenSubagentHeading(block, i18n.t), 'Subagent (general-purpose) wants to run Bash')
  assert.equal(
    formatScreenSubagentHeading(block, i18n.t),
    formatPermissionCardHeading({ id: 'r1', tool_name: 'Bash', agent_id: 'a1', agent_type: 'general-purpose', created_at_ms: 1, expires_at_ms: 2 }, 'Bash', false, i18n.t),
    'screen card attribution must match structured card heading in en',
  )

  // Head-to-tool mapping across Claude Code prompt heads.
  assert.equal(promptHeadToolName('Bash command'), 'Bash')
  assert.equal(promptHeadToolName('Edit file'), 'Edit')
  assert.equal(promptHeadToolName('Write file'), 'Write')
  assert.equal(promptHeadToolName('Create file'), 'Write')
  assert.equal(promptHeadToolName('Overwrite file'), 'Write')
  assert.equal(promptHeadToolName('Read file'), 'Read')
  assert.equal(promptHeadToolName('Edit notebook'), 'NotebookEdit')
  assert.equal(promptHeadToolName('Web fetch'), 'WebFetch')
  assert.equal(promptHeadToolName('Web search'), 'WebSearch')

  // Main-agent promptBlock (no agent) produces empty subagent attribution heading.
  const mainBlock = promptBlock(subScreen.replace(' Bash command · from the general-purpose agent', ' Bash command'))
  assert.ok(mainBlock && !mainBlock.agent)
  assert.equal(formatScreenSubagentHeading(mainBlock, i18n.t), '')

  // ReplyDialog.tsx uses formatScreenSubagentHeading in both ReplyDialog and ReplyCard.
  const replySrc = readFileSync(fileURLToPath(new URL('../src/terminal/ReplyDialog.tsx', import.meta.url)), 'utf8')
  const headingUses = replySrc.split('formatScreenSubagentHeading(block, t)').length - 1
  assert.equal(headingUses, 2, `ReplyDialog.tsx must use formatScreenSubagentHeading(block, t) in both ReplyDialog and ReplyCard (found ${headingUses})`)
}

console.log('structured perm tests: all passed')
