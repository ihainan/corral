import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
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
globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const i18nSrcRaw = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const i18nUrl = toDataUrl(i18nSrcRaw)
const i18n = await import(i18nUrl)

const logicSrc = readFileSync(fileURLToPath(new URL('../src/terminal/structuredPermLogic.ts', import.meta.url)), 'utf8')
const logicUrl = toDataUrl(logicSrc)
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
  questionTabLabel,
  findNextUnansweredQuestion,
  computeQuestionProgress,
  buildQuestionActionView,
  classifyPermissionOutcome,
  isFallbackOutcome,
} = await import(logicUrl)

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

// MCP tool with deeply nested input surfaces server/tool identity and keeps complete collapsible JSON args.
const deepMcp = formatToolApprovalView({
  id: 'r6',
  tool_name: 'mcp__custom__deploy',
  tool_input: {
    env: { prod: { region: { cluster: { payload: 'Z'.repeat(5000) + '_END_DEEP' } } } },
  },
  created_at_ms: 1,
  expires_at_ms: 2,
})
assert.equal(deepMcp.isRawJson, false)
assert.equal(deepMcp.fields.find((f) => f.key === 'mcp_server')?.value, 'custom')
assert.equal(deepMcp.fields.find((f) => f.key === 'mcp_tool')?.value, 'deploy')
const deepArgsField = deepMcp.fields.find((f) => f.key === 'arguments')
assert.equal(deepArgsField?.collapsible, true)
assert.ok(deepArgsField?.value.includes('_END_DEEP'), 'MCP tool nested arguments must not truncate')

// R2 P1-3: Native Claude Code mcp__<server>__<tool> MUST derive identity strictly from tool_name
// and preserve raw business keys server_name / tool_name (string or non-string) without spoofing.
const nativeMcpBusiness = formatToolApprovalView({
  id: 'r6-native-mcp',
  tool_name: 'mcp__catalog__inspect',
  tool_input: { server_name: 'local', tool_name: 'list', arguments: { depth: 2 } },
  created_at_ms: 1,
  expires_at_ms: 2,
})
assert.equal(nativeMcpBusiness.fields.find((f) => f.key === 'mcp_server')?.value, 'catalog')
assert.equal(nativeMcpBusiness.fields.find((f) => f.key === 'mcp_tool')?.value, 'inspect')
assert.equal(nativeMcpBusiness.fields.find((f) => f.key === 'server_name')?.value, 'local')
assert.equal(nativeMcpBusiness.fields.find((f) => f.key === 'tool_name')?.value, 'list')
assert.ok(nativeMcpBusiness.fields.find((f) => f.key === 'arguments')?.value.includes('"depth": 2'))

const nativeMcpNonStr = formatToolApprovalView({
  id: 'r6-native-mcp-num',
  tool_name: 'mcp__catalog__inspect',
  tool_input: { server_name: 123 },
  created_at_ms: 1,
  expires_at_ms: 2,
})
assert.equal(nativeMcpNonStr.fields.find((f) => f.key === 'mcp_server')?.value, 'catalog')
assert.equal(nativeMcpNonStr.fields.find((f) => f.key === 'mcp_tool')?.value, 'inspect')
assert.equal(nativeMcpNonStr.fields.find((f) => f.key === 'server_name')?.value, '123')

// R2 P1-3: AGY _agy_mcp wrapper unwraps server_name/tool_name/arguments and never leaks _agy_mcp.
const agyMcpWrap = formatToolApprovalView({
  id: 'r6-agy-mcp',
  tool_name: 'mcp__notion__notion-delete-pages',
  tool_input: { _agy_mcp: true, server_name: 'notion', tool_name: 'notion-delete-pages', arguments: { page_id: 'p1' } },
  created_at_ms: 1,
  expires_at_ms: 2,
})
assert.equal(agyMcpWrap.fields.find((f) => f.key === 'mcp_server')?.value, 'notion')
assert.equal(agyMcpWrap.fields.find((f) => f.key === 'mcp_tool')?.value, 'notion-delete-pages')
assert.equal(agyMcpWrap.fields.find((f) => f.key === 'page_id')?.value, 'p1')
assert.equal(agyMcpWrap.fields.some((f) => f.key === '_agy_mcp'), false)
assert.equal(agyMcpWrap.rawJson.includes('_agy_mcp'), false, 'rawJson must not leak internal _agy_mcp flag')

// Non-MCP unknown tool with huge deeply nested input shows complete collapsible raw JSON.
const deepUnknown = formatToolApprovalView({
  id: 'r6b',
  tool_name: 'custom_unknown_deploy',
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

    // MCP tool surfaces server & tool identity while keeping raw argument keys.
    const mcpV = formatToolApprovalView(
      {
        id: `tr-mcp-${lang}`,
        tool_name: 'mcp__foo__bar',
        tool_input: { command: 'not-bash', enabled: true },
        created_at_ms: 1,
        expires_at_ms: 2,
      },
      i18n.t,
    )
    assert.equal(mcpV.isRawJson, false)
    assert.equal(mcpV.fields.find((f) => f.key === 'mcp_server')?.value, 'foo')
    assert.equal(mcpV.fields.find((f) => f.key === 'mcp_tool')?.value, 'bar')
    assert.equal(mcpV.fields.find((f) => f.key === 'command')?.isRawLabel, true)
    assert.equal(mcpV.fields.find((f) => f.key === 'command')?.value, 'not-bash')
    assert.equal(mcpV.fields.find((f) => f.key === 'enabled')?.value, expected.yes)

    // Truly unknown non-MCP tool keeps raw JSON and raw keys.
    const unknownV = formatToolApprovalView(
      {
        id: `tr-unknown-${lang}`,
        tool_name: 'custom_unknown_tool',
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

// 12. Multi-question & single-question multi-select guidance (logic + interactive StructuredPermissionCard).
{
  // 12a. Bilingual i18n keys for guidance & OwnBox button label.
  for (const key of [
    'ask.unanswered',
    'ask.nextQuestion',
    'ask.progressRemaining',
    'ask.progressDone',
    'ask.listSep',
    'ask.pickAtLeastOne',
    'own.useThis',
    'permHook.codex.completeRequired',
    'permHook.oc.checkFields',
  ]) {
    const count = i18nSrc.split(`'${key}':`).length - 1
    assert.equal(count, 2, `${key} must be defined in both zh and en (found ${count})`)
  }

  const threeQsReq = {
    id: 'req-guide-3',
    tool_name: 'AskUserQuestion',
    tool_input: {
      questions: [
        {
          header: '优先事项',
          question: '今天下午优先处理哪一项工作？',
          multiSelect: false,
          options: [{ label: '修复引导' }, { label: '写文档' }],
        },
        {
          header: '验收范围',
          question: '本次验收需要覆盖哪些设备形态？（可多选）',
          multiSelect: true,
          options: [{ label: '手机' }, { label: '平板' }, { label: '桌面' }],
        },
        {
          header: '变更窗口',
          question: '希望什么时候合入？',
          multiSelect: false,
          options: [{ label: '今天下午' }, { label: '明天上午' }],
        },
      ],
    },
    created_at_ms: 1,
    expires_at_ms: 2,
  }
  const threeQs = parseStructuredAskQuestions(threeQsReq)
  assert.equal(threeQs.length, 3)

  // 12b. Pure helper assertions in zh-CN and en.
  i18n.setLang('zh-CN')
  let d = createQuestionDrafts()
  d = setQuestionDraft(d, 0, { selected: ['修复引导'], text: '' })
  d = setQuestionDraft(d, 1, { selected: ['手机', '平板'], text: '' })
  const act2of3Zh = buildQuestionActionView(threeQs, 1, (i) => isQuestionAnswered(threeQs[i], d.get(i)), i18n.t)
  assert.equal(act2of3Zh.kind, 'next')
  assert.equal(act2of3Zh.targetIndex, 2)
  assert.equal(act2of3Zh.disabledWhenIdle, false)
  assert.equal(act2of3Zh.label, '下一题：变更窗口')
  assert.equal(act2of3Zh.hint, '已答 2/3，还差：变更窗口')

  // Wrap-around: on last question (idx 2) when idx 0 is unanswered.
  let dWrap = createQuestionDrafts()
  dWrap = setQuestionDraft(dWrap, 1, { selected: ['手机'], text: '' })
  dWrap = setQuestionDraft(dWrap, 2, { selected: ['今天下午'], text: '' })
  assert.equal(findNextUnansweredQuestion(3, 2, (i) => isQuestionAnswered(threeQs[i], dWrap.get(i))), 0)
  const actWrapZh = buildQuestionActionView(threeQs, 2, (i) => isQuestionAnswered(threeQs[i], dWrap.get(i)), i18n.t)
  assert.equal(actWrapZh.kind, 'next')
  assert.equal(actWrapZh.targetIndex, 0)
  assert.equal(actWrapZh.disabledWhenIdle, false)
  assert.equal(actWrapZh.label, '下一题：优先事项')
  assert.equal(actWrapZh.hint, '已答 2/3，还差：优先事项')

  // Progress text with multiple remaining questions and fallback headers.
  const noHeaderQs = [
    { question: 'Q1?', multiSelect: false, options: [{ label: 'A' }] },
    { question: 'Q2?', multiSelect: false, options: [{ label: 'B' }] },
    { question: 'Q3?', multiSelect: false, options: [{ label: 'C' }] },
  ]
  const act0of3Zh = buildQuestionActionView(noHeaderQs, 0, () => false, i18n.t)
  assert.equal(act0of3Zh.kind, 'next')
  assert.equal(act0of3Zh.targetIndex, 1)
  assert.equal(act0of3Zh.label, '下一题：第 2 题')
  assert.equal(act0of3Zh.hint, '已答 0/3，还差：第 1 题、第 2 题、第 3 题')

  // Only current question unanswered -> submit disabled with clear progress hint naming current question.
  const actOnlyCurrentZh = buildQuestionActionView(threeQs, 2, (i) => isQuestionAnswered(threeQs[i], d.get(i)), i18n.t)
  assert.equal(actOnlyCurrentZh.kind, 'submit')
  assert.equal(actOnlyCurrentZh.disabledWhenIdle, true)
  assert.equal(actOnlyCurrentZh.label, '提交回答')
  assert.equal(actOnlyCurrentZh.hint, '已答 2/3，还差：变更窗口')

  // All answered -> submit enabled + done text.
  const dAll = setQuestionDraft(d, 2, { selected: ['今天下午'], text: '' })
  const actAllZh = buildQuestionActionView(threeQs, 2, (i) => isQuestionAnswered(threeQs[i], dAll.get(i)), i18n.t)
  assert.equal(actAllZh.kind, 'submit')
  assert.equal(actAllZh.disabledWhenIdle, false)
  assert.equal(actAllZh.label, '提交回答')
  assert.equal(actAllZh.hint, '3 道题都答好了')
  assert.equal(actAllZh.complete, true)

  // Single-question multi-select: disabled with hint when empty, enabled without hint when ticked.
  const loneMulti = [threeQs[1]]
  const actLoneEmptyZh = buildQuestionActionView(loneMulti, 0, () => false, i18n.t)
  assert.equal(actLoneEmptyZh.kind, 'submit')
  assert.equal(actLoneEmptyZh.disabledWhenIdle, true)
  assert.equal(actLoneEmptyZh.label, '选好了')
  assert.equal(actLoneEmptyZh.hint, '至少选一项')
  const actLoneTickedZh = buildQuestionActionView(loneMulti, 0, () => true, i18n.t)
  assert.equal(actLoneTickedZh.disabledWhenIdle, false)
  assert.equal(actLoneTickedZh.hint, '')

  // English copy checks.
  i18n.setLang('en')
  const act2of3En = buildQuestionActionView(threeQs, 1, (i) => isQuestionAnswered(threeQs[i], d.get(i)), i18n.t)
  assert.equal(act2of3En.label, 'Next: 变更窗口')
  assert.equal(act2of3En.hint, '2/3 answered, remaining: 变更窗口')
  const act0of3En = buildQuestionActionView(noHeaderQs, 0, () => false, i18n.t)
  assert.equal(act0of3En.label, 'Next: Question 2')
  assert.equal(act0of3En.hint, '0/3 answered, remaining: Question 1, Question 2, Question 3')
  const actAllEn = buildQuestionActionView(threeQs, 2, (i) => isQuestionAnswered(threeQs[i], dAll.get(i)), i18n.t)
  assert.equal(actAllEn.label, 'Submit answers')
  assert.equal(actAllEn.hint, 'All 3 answered')
  const actLoneEmptyEn = buildQuestionActionView(loneMulti, 0, () => false, i18n.t)
  assert.equal(actLoneEmptyEn.label, 'Done')
  assert.equal(actLoneEmptyEn.hint, 'Select at least one')
  assert.equal(i18n.t('own.useThis'), 'Use this')
  assert.equal(questionTabLabel({ header: '  Scope  ' }, 0, i18n.t), 'Scope')
  assert.equal(questionTabLabel({}, 0, i18n.t), 'Question 1')

  // 12c. Interactive StructuredPermissionCard tests with lightweight hook harness.
  let activeHooks = null
  const FakeReact = {
    Fragment: Symbol.for('react.fragment'),
    createElement(type, props, ...children) {
      const flat = children.flat(Infinity).filter((c) => c !== null && c !== undefined && c !== false && c !== true)
      return { type, props: { ...(props || {}), children: flat.length === 1 ? flat[0] : flat } }
    },
  }
  globalThis.__TEST_STRUCTURED_REACT__ = {
    React: FakeReact,
    useState: (init) => activeHooks.useState(init),
    useRef: (init) => activeHooks.useRef(init),
    useEffect: (fn, deps) => activeHooks.useEffect(fn, deps),
  }
  const apiCalls = []
  globalThis.__TEST_STRUCTURED_API__ = async (method, path, body) => {
    apiCalls.push({ method, path, body })
    return { ok: true, id: body.request_id, resolved_by: 'corral' }
  }
  const reactStubUrl = `data:text/javascript;base64,${Buffer.from(
    `const R = globalThis.__TEST_STRUCTURED_REACT__
export const Fragment = R.React.Fragment
export const useState = R.useState
export const useRef = R.useRef
export const useEffect = R.useEffect
export default R.React
`,
  ).toString('base64')}`
  const apiStubUrl = `data:text/javascript;base64,${Buffer.from(
    `export class ApiError extends Error { constructor(code, message) { super(message); this.code = code } }
export const api = (...args) => globalThis.__TEST_STRUCTURED_API__(...args)
export function errorText(e) { return String(e) }
`,
  ).toString('base64')}`
  const ownBoxStubUrl = `data:text/javascript;base64,${Buffer.from(
    `export function OwnBox(props) { return { type: 'OwnBoxStub', props } }
`,
  ).toString('base64')}`
  const noopCompUrl = `data:text/javascript;base64,${Buffer.from(
    `export function AgyAcpPermissionCard() { return null }
export function isAgyAcpPermissionRequest() { return false }
export function CodexPermissionCard() { return null }
export function DevinPermissionCard() { return null }
export function OpenCodePermissionCard() { return null }
export function StructuredPlanCard() { return null }
export function isCodexPermissionRequest() { return false }
export function isDevinPermissionRequest() { return false }
export function formatDevinOutcomeText() { return '' }
export function isOpenCodePermissionRequest() { return false }
export function parseStructuredPlanRequest() { return null }
export function normalizeInlineText(s) { return s }
`,
  ).toString('base64')}`

  const receiptLogicSrc = readFileSync(
    fileURLToPath(new URL('../src/terminal/approvalReceiptLogic.ts', import.meta.url)),
    'utf8',
  )
  const receiptLogicUrl = toDataUrl(receiptLogicSrc)
  const askTextDataRaw = readFileSync(
    fileURLToPath(new URL('../src/terminal/askTextData.json', import.meta.url)),
    'utf8',
  )
  const askTextDataUrl = `data:text/javascript;base64,${Buffer.from(`export default ${askTextDataRaw}`).toString('base64')}`
  const askTextSrc = readFileSync(
    fileURLToPath(new URL('../src/terminal/askText.ts', import.meta.url)),
    'utf8',
  )
    .replace(/from '\.\.\/i18n'/g, `from '${i18nUrl}'`)
    .replace(/from '\.\/askTextData\.json'/g, `from '${askTextDataUrl}'`)
  const askTextUrl = toDataUrl(askTextSrc)
  const cardRewritten =
    `import React from '${reactStubUrl}'\n` +
    cardSrc
      .replace(/from 'react'/g, `from '${reactStubUrl}'`)
      .replace(/from '\.\.\/api'/g, `from '${apiStubUrl}'`)
      .replace(/from '\.\.\/i18n'/g, `from '${i18nUrl}'`)
      .replace(/from '\.\/askCard'/g, `from '${ownBoxStubUrl}'`)
      .replace(/from '\.\/askText'/g, `from '${askTextUrl}'`)
      .replace(/from '\.\/structuredPermLogic'/g, `from '${logicUrl}'`)
      .replace(/from '\.\/approvalReceiptLogic'/g, `from '${receiptLogicUrl}'`)
      .replace(/from '\.\/(?:agyAcpPermCard|agyAcpPermLogic|codexPermCard|codexPermLogic|devinPermCard|devinPermLogic|opencodePermCard|opencodePermLogic|sendText|structuredPlanCard|structuredPlanLogic)'/g, `from '${noopCompUrl}'`)
  const { StructuredPermissionCard } = await import(toDataUrl(cardRewritten, true))

  function createHarness() {
    const states = []
    const refs = []
    const effectDeps = []
    let sIdx = 0
    let rIdx = 0
    let eIdx = 0
    const hooks = {
      useState(init) {
        const idx = sIdx++
        if (!(idx in states)) states[idx] = typeof init === 'function' ? init() : init
        const setState = (next) => {
          states[idx] = typeof next === 'function' ? next(states[idx]) : next
        }
        return [states[idx], setState]
      },
      useRef(init) {
        const idx = rIdx++
        if (!(idx in refs)) refs[idx] = { current: init }
        return refs[idx]
      },
      useEffect(fn, deps) {
        const idx = eIdx++
        const prev = effectDeps[idx]
        const changed = !prev || !deps || deps.length !== prev.length || deps.some((x, i) => !Object.is(x, prev[i]))
        if (changed) {
          effectDeps[idx] = deps
          fn()
        }
      },
    }
    return {
      render(props) {
        activeHooks = hooks
        sIdx = 0
        rIdx = 0
        eIdx = 0
        return StructuredPermissionCard(props)
      },
    }
  }

  function textOf(node) {
    if (node == null || typeof node === 'boolean') return ''
    if (typeof node === 'string' || typeof node === 'number') return String(node)
    if (Array.isArray(node)) return node.map(textOf).join('')
    if (typeof node === 'object' && node.props) return textOf(node.props.children)
    return ''
  }

  function findAll(node, pred, out = []) {
    if (!node || typeof node !== 'object') return out
    if (Array.isArray(node)) {
      for (const item of node) findAll(item, pred, out)
      return out
    }
    if (pred(node)) out.push(node)
    if (node.props && node.props.children !== undefined) findAll(node.props.children, pred, out)
    return out
  }

  // Interactive scenario 1: 3 questions, answer first 2 -> Next points to 3rd -> click Next jumps -> answer 3rd -> Submit submits all 3.
  i18n.setLang('zh-CN')
  const h1 = createHarness()
  const baseProps = { sessionId: 's-1', request: threeQsReq }
  let tree = h1.render(baseProps)

  // Answer Q0 (single-select) -> auto-advances to Q1.
  const q0Opts = findAll(tree, (n) => n.type === 'button' && n.props.className?.includes('convo-ask-opt'))
  q0Opts[0].props.onClick()
  tree = h1.render(baseProps)
  assert.equal(textOf(findAll(tree, (n) => n.props?.className === 'convo-ask-q')[0]), '本次验收需要覆盖哪些设备形态？（可多选）')

  // Tick two options on Q1 (multi-select) -> stays on Q1, primary button says "下一题：变更窗口" and is enabled.
  let q1Opts = findAll(tree, (n) => n.type === 'button' && n.props.className?.includes('convo-ask-opt'))
  q1Opts[0].props.onClick()
  tree = h1.render(baseProps)
  q1Opts = findAll(tree, (n) => n.type === 'button' && n.props.className?.includes('convo-ask-opt'))
  q1Opts[1].props.onClick()
  tree = h1.render(baseProps)

  const goBtn2of3 = findAll(tree, (n) => n.type === 'button' && n.props.className?.includes('convo-ask-go'))[0]
  assert.equal(textOf(goBtn2of3), '下一题：变更窗口')
  assert.equal(goBtn2of3.props.disabled, false)
  const prog2of3 = findAll(tree, (n) => n.props?.className?.includes('convo-ask-progress'))[0]
  assert.equal(textOf(prog2of3), '已答 2/3，还差：变更窗口')

  // Tabs mark answered (is-done + sr-only 已答) vs unanswered (is-todo + sr-only 未答).
  const tabItems = findAll(tree, (n) => n.type === 'li')
  assert.equal(tabItems.length, 3)
  assert.ok(tabItems[0].props.className.includes('is-done') && textOf(tabItems[0]).includes('已答'))
  assert.ok(tabItems[1].props.className.includes('is-done') && tabItems[1].props.className.includes('is-now'))
  assert.ok(tabItems[2].props.className.includes('is-todo') && textOf(tabItems[2]).includes('未答'))

  // OwnBox uses "用这个答案" instead of "提交".
  const ownBoxEl = findAll(tree, (n) => n.type === 'OwnBoxStub' || n.type?.name === 'OwnBox')[0]
  assert.equal(ownBoxEl.props.goLabel, '用这个答案')

  // Click primary button ("下一题：变更窗口") -> jumps to Q2.
  goBtn2of3.props.onClick()
  tree = h1.render(baseProps)
  assert.equal(textOf(findAll(tree, (n) => n.props?.className === 'convo-ask-q')[0]), '希望什么时候合入？')

  // Answer Q2 -> all 3 answered -> primary button becomes "提交回答" (enabled) + progress "3 道题都答好了".
  const q2Opts = findAll(tree, (n) => n.type === 'button' && n.props.className?.includes('convo-ask-opt'))
  q2Opts[0].props.onClick()
  tree = h1.render(baseProps)
  const goBtnAll = findAll(tree, (n) => n.type === 'button' && n.props.className?.includes('convo-ask-go'))[0]
  assert.equal(textOf(goBtnAll), '提交回答')
  assert.equal(goBtnAll.props.disabled, false)
  const progAll = findAll(tree, (n) => n.props?.className?.includes('convo-ask-progress'))[0]
  assert.equal(textOf(progAll), '3 道题都答好了')

  // Click Submit -> sends all 3 answers via API.
  apiCalls.length = 0
  goBtnAll.props.onClick()
  await Promise.resolve()
  assert.equal(apiCalls.length, 1)
  assert.equal(apiCalls[0].method, 'POST')
  assert.equal(apiCalls[0].body.behavior, 'allow')
  assert.deepEqual(apiCalls[0].body.answers, [
    { index: 0, question: '今天下午优先处理哪一项工作？', selected: ['修复引导'] },
    { index: 1, question: '本次验收需要覆盖哪些设备形态？（可多选）', selected: ['手机', '平板'] },
    { index: 2, question: '希望什么时候合入？', selected: ['今天下午'] },
  ])

  // Interactive scenario 2: wrap-around from last tab (idx 2) back to first tab (idx 0) when Q0 is unanswered.
  const h2 = createHarness()
  tree = h2.render(baseProps)
  const tabBtns = findAll(tree, (n) => n.type === 'li').map((li) => findAll(li, (n) => n.type === 'button')[0])
  // Jump to tab 1 (multi-select) and tick an option.
  tabBtns[1].props.onClick()
  tree = h2.render(baseProps)
  findAll(tree, (n) => n.type === 'button' && n.props.className?.includes('convo-ask-opt'))[0].props.onClick()
  tree = h2.render(baseProps)
  // Jump to tab 2 (last) and stay on tab 2 while Q0 is still unanswered.
  findAll(tree, (n) => n.type === 'li').map((li) => findAll(li, (n) => n.type === 'button')[0])[2].props.onClick()
  tree = h2.render(baseProps)
  assert.equal(textOf(findAll(tree, (n) => n.props?.className === 'convo-ask-q')[0]), '希望什么时候合入？')
  const goBtnWrap = findAll(tree, (n) => n.type === 'button' && n.props.className?.includes('convo-ask-go'))[0]
  assert.equal(textOf(goBtnWrap), '下一题：优先事项')
  assert.equal(goBtnWrap.props.disabled, false)
  // Clicking Next wraps back to Q0!
  goBtnWrap.props.onClick()
  tree = h2.render(baseProps)
  assert.equal(textOf(findAll(tree, (n) => n.props?.className === 'convo-ask-q')[0]), '今天下午优先处理哪一项工作？')

  // Interactive scenario 3: single-question multi-select shows "至少选一项" while nothing ticked, clears once ticked.
  const loneMultiReq = {
    id: 'req-lone-multi',
    tool_name: 'AskUserQuestion',
    tool_input: { questions: [threeQsReq.tool_input.questions[1]] },
    created_at_ms: 1,
    expires_at_ms: 2,
  }
  const h3 = createHarness()
  tree = h3.render({ sessionId: 's-1', request: loneMultiReq })
  const goBtnLone0 = findAll(tree, (n) => n.type === 'button' && n.props.className?.includes('convo-ask-go'))[0]
  assert.equal(textOf(goBtnLone0), '选好了')
  assert.equal(goBtnLone0.props.disabled, true)
  const hintLone0 = findAll(tree, (n) => n.props?.className?.includes('convo-ask-progress'))[0]
  assert.equal(textOf(hintLone0), '至少选一项')

  // Tick one option -> enabled and hint disappears.
  findAll(tree, (n) => n.type === 'button' && n.props.className?.includes('convo-ask-opt'))[0].props.onClick()
  tree = h3.render({ sessionId: 's-1', request: loneMultiReq })
  const goBtnLone1 = findAll(tree, (n) => n.type === 'button' && n.props.className?.includes('convo-ask-go'))[0]
  assert.equal(goBtnLone1.props.disabled, false)
  assert.equal(findAll(tree, (n) => n.props?.className?.includes('convo-ask-progress')).length, 0)

  // Verify askCard.tsx uses own.useThis in AskPanel, keeps default own.go in PlanPanel, and marks unanswered tabs.
  const askCardSrc = readFileSync(fileURLToPath(new URL('../src/terminal/askCard.tsx', import.meta.url)), 'utf8')
  assert.ok(askCardSrc.includes("goLabel={t('own.useThis')}"), 'AskPanel OwnBox must use own.useThis')
  assert.ok(askCardSrc.includes("t(done ? 'ask.answered' : 'ask.unanswered')"), 'AskPanel tabs must announce unanswered state for screen readers')
  assert.ok(askCardSrc.includes("done ? 'is-done' : 'is-todo'"), 'AskPanel tabs must mark unanswered tabs with is-todo')
  const planSection = askCardSrc.slice(askCardSrc.indexOf('export function PlanPanel'))
  assert.ok(!planSection.includes("own.useThis"), 'PlanPanel OwnBox must keep default Submit wording for plan-change feedback')
}

// 13. Sticky card footer action row (.convo-ask-more) inside .convo-dock-ask.
{
  const termCss = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')
  const baseMore = termCss.match(/^\.convo-ask-more\s*\{([^}]*)\}/m)
  assert.ok(baseMore, 'base .convo-ask-more rule must exist')
  assert.doesNotMatch(baseMore[1], /position:\s*sticky/, 'base .convo-ask-more must not be sticky outside .convo-dock-ask')

  assert.match(
    termCss,
    /\.convo-dock-ask\s+\.convo-ask:has\(>\s*\.convo-ask-more,\s*:not\(\.ask-hook-hint\)\s*>\s*\.convo-ask-more\)\s*\{\s*padding-bottom:\s*0;\s*\}/,
    'dock ask card hosting a sticky .convo-ask-more footer must hand its bottom padding over to the footer instead of using a negative bottom margin',
  )
  assert.match(
    termCss,
    /\.convo-dock-ask\s+:not\(\.ask-hook-hint\)\s*>\s*\.convo-ask-more\s*\{[^}]*position:\s*sticky;[^}]*bottom:\s*0;[^}]*margin-inline:\s*-16px;[^}]*margin-bottom:\s*0;[^}]*padding:\s*10px\s+16px\s+14px;[^}]*background:\s*var\(--term-bg\);[^}]*border-top:\s*1px\s+solid\s+var\(--term-line\);/,
    'dock ask cards must pin .convo-ask-more to bottom with full-bleed card background and top divider while excluding .ask-hook-hint',
  )
  assert.match(
    termCss,
    /\.convo-dock-ask\.has-more:not\(:focus-within\):not\(:has\([^)]*:not\(\.ask-hook-hint\)\s*>\s*\.convo-ask-more[^)]*\)\)\s*\{[^}]*mask-image:/,
    'has-more fade mask must skip cards with a sticky .convo-ask-more footer so buttons and progress stay crisp',
  )
  assert.match(
    termCss,
    /\.convo-dock-ask\.has-more\s+:not\(\.ask-hook-hint\)\s*>\s*\.convo-ask-more\s*\{[^}]*box-shadow:/,
    'has-more must emphasize the top shadow on sticky .convo-ask-more in light theme',
  )
  assert.match(
    termCss,
    /\.term-root\.dark\s+\.convo-dock-ask\.has-more\s+:not\(\.ask-hook-hint\)\s*>\s*\.convo-ask-more\s*\{[^}]*box-shadow:/,
    'has-more must emphasize the top shadow on sticky .convo-ask-more in dark theme',
  )
  assert.match(
    termCss,
    /@media\s*\(forced-colors:\s*active\)\s*\{[^}]*\.convo-dock-ask\s+:not\(\.ask-hook-hint\)\s*>\s*\.convo-ask-more\s*\{[^}]*background:\s*Canvas;[^}]*border-top-color:\s*CanvasText;/,
    'forced-colors mode must keep sticky .convo-ask-more opaque on Canvas with a CanvasText top divider',
  )

  // Ensure every dock card keeps .convo-ask-more at the card bottom so sticky never covers trailing elements.
  const codexSrc = readFileSync(fileURLToPath(new URL('../src/terminal/codexPermCard.tsx', import.meta.url)), 'utf8')
  const fcStart = codexSrc.indexOf('if (fileChangeView)')
  const fcEnd = codexSrc.indexOf('if (userInputView)', fcStart)
  const fcBlock = codexSrc.slice(fcStart, fcEnd)
  assert.ok(
    fcBlock.indexOf('className="convo-ask-opts"') < fcBlock.indexOf('className="convo-ask-more"'),
    'codexPermCard fileChangeView must place .convo-ask-more after .convo-ask-opts',
  )

  const replySrc = readFileSync(fileURLToPath(new URL('../src/terminal/ReplyDialog.tsx', import.meta.url)), 'utf8')
  const structStart = replySrc.indexOf('if (structured && screen && (asking || state.kind === \'review\'))')
  const structEnd = replySrc.indexOf('const q = cx ?', structStart)
  const structBlock = replySrc.slice(structStart, structEnd)
  assert.ok(
    structBlock.indexOf('{shown && screenBox}') < structBlock.indexOf('<div className="convo-ask-more">'),
    'ReplyDialog structured card must render screenBox before .convo-ask-more',
  )
  assert.ok(
    !replySrc.includes('AskHookHint'),
    'ReplyDialog must not nag with AskHookHint on manual Claude sessions',
  )
  const genericBlock = replySrc.slice(structEnd)
  assert.ok(
    genericBlock.indexOf('{shown && !needScreen && screenBox}') < genericBlock.indexOf('<div className="convo-ask-more">'),
    'ReplyDialog screen card must render screenBox before .convo-ask-more',
  )
}

console.log('structured perm tests: all passed')
