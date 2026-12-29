// Regression test for Full Path A Frontend deliverables:
// 1. Claude Code manual session zero-nagging hookless default (AskHookHint removed from ReplyDialog, preserved in HostEdit/askHook)
// 2. AGY structured log_tool_input & log_asks rendering in InlineReply, ReplyDialog, structuredPermLogic, and ReadonlyApprovalCard
// 3. AGY waiting-subagent jump banner in conversation.ts, Conversation.tsx, AgentsChat.tsx, and terminal.css
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

function toDataUrl(tsCode, jsx = false) {
  const js = ts.transpileModule(tsCode, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(jsx ? { jsx: ts.JsxEmit.React } : {}),
    },
  }).outputText
  return `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`
}

function parseTsx(rel) {
  const src = readSrc(rel)
  return { src, sf: ts.createSourceFile(rel, src, ts.ScriptTarget.ES2022, true, ts.ScriptKind.TSX) }
}

function transpileDecl(file, name) {
  for (const st of file.sf.statements) {
    if ((ts.isFunctionDeclaration(st) || ts.isClassDeclaration(st)) && st.name?.text === name) {
      const raw = file.src.slice(st.getStart(file.sf), st.getEnd()).replace(/^export\s+/, '')
      return ts.transpileModule(raw, {
        compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.React },
      }).outputText
    }
    if (ts.isVariableStatement(st)) {
      const hit = st.declarationList.declarations.some((d) => ts.isIdentifier(d.name) && d.name.text === name)
      if (hit) {
        const raw = file.src.slice(st.getStart(file.sf), st.getEnd()).replace(/^export\s+/, '')
        return ts.transpileModule(raw, {
          compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.React },
        }).outputText
      }
    }
  }
  throw new Error(`declaration ${name} not found`)
}

function findAll(node, pred, acc = []) {
  if (!node || typeof node !== 'object') return acc
  if (Array.isArray(node)) {
    for (const item of node) findAll(item, pred, acc)
    return acc
  }
  if (pred(node)) acc.push(node)
  if (node.props?.children) findAll(node.props.children, pred, acc)
  return acc
}

function textOf(node) {
  if (node == null || typeof node === 'boolean') return ''
  if (typeof node === 'string' || typeof node === 'number') return String(node)
  if (Array.isArray(node)) return node.map(textOf).join('')
  if (typeof node === 'object' && node.props?.children !== undefined) return textOf(node.props.children)
  return ''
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

// Load real i18n, structuredPermLogic, readonlyApprovalLogic, ReadonlyApprovalCard
const i18nSrc = readSrc('../src/i18n.ts')
const i18nUrl = toDataUrl(i18nSrc)
const i18n = await import(i18nUrl)

const structuredLogicUrl = toDataUrl(readSrc('../src/terminal/structuredPermLogic.ts'))
const structuredLogic = await import(structuredLogicUrl)

const readonlyLogicUrl = toDataUrl(readSrc('../src/terminal/readonlyApprovalLogic.ts'))
const readonlyLogic = await import(readonlyLogicUrl)

globalThis.__PATH_A_REACT__ = React
const reactStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__PATH_A_REACT__\nexport default React\n`,
).toString('base64')}`

const askTextDataJson = readSrc('../src/terminal/askTextData.json')
const askTextUrl = toDataUrl(
  readSrc('../src/terminal/askText.ts')
    .replace(/from '\.\.\/i18n'/g, `from '${i18nUrl}'`)
    .replace("import askTextData from './askTextData.json'", `const askTextData = ${askTextDataJson};`),
)

const readonlyCardUrl = toDataUrl(
  `import React from '${reactStubUrl}'\n` +
    readSrc('../src/terminal/ReadonlyApprovalCard.tsx')
      .replace(/from '\.\.\/i18n'/g, `from '${i18nUrl}'`)
      .replace(/from '\.\/askText'/g, `from '${askTextUrl}'`)
      .replace(/from '\.\/readonlyApprovalLogic'/g, `from '${readonlyLogicUrl}'`)
      .replace(/from '\.\/structuredPermLogic'/g, `from '${structuredLogicUrl}'`),
  true,
)
const { ReadonlyApprovalCard } = await import(readonlyCardUrl)

// ============================================================================
// 1. Deliverable 1: Claude Code manual session zero-nagging hookless default
// ============================================================================
{
  const replySrc = readSrc('../src/terminal/ReplyDialog.tsx')
  const askHookSrc = readSrc('../src/terminal/askHook.tsx')
  const askHookLogicSrc = readSrc('../src/terminal/askHookLogic.ts')
  const hostEditSrc = readSrc('../src/pages/HostEdit.tsx')

  assert.doesNotMatch(replySrc, /from\s+['"]\.\/askHook['"]/, 'ReplyDialog.tsx must not import ./askHook')
  assert.equal(replySrc.includes('AskHookHint'), false, 'ReplyDialog.tsx must not reference AskHookHint')
  assert.equal(replySrc.includes('asksFromScreen'), false, 'ReplyDialog.tsx must not reference asksFromScreen')
  assert.match(replySrc, /host\?:\s*\{\s*id:\s*number;\s*name:\s*string\s*\}/, 'ReplyTarget keeps optional host prop for caller compatibility')

  // Host Settings hooks remain intact
  assert.ok(askHookSrc.includes('export function AskHookRow'), 'askHook.tsx keeps AskHookRow')
  assert.ok(askHookSrc.includes('export function BellHookRow'), 'askHook.tsx keeps BellHookRow')
  assert.ok(askHookLogicSrc.includes('export function askHookRowState'), 'askHookLogic.ts remains intact')
  assert.ok(hostEditSrc.includes('AskHookRow') && hostEditSrc.includes('BellHookRow'), 'HostEdit.tsx keeps AskHookRow and BellHookRow')

  console.log('PASS 1: Claude Code zero-nagging hookless default (ReplyDialog clean, HostEdit intact)')
}

// ============================================================================
// 2. Deliverable 2A: structuredPermLogic & i18n formatting (zh & en)
// ============================================================================
{
  for (const [lang, expected] of [
    ['zh-CN', { cwd: '工作目录', bypass: '绕过沙箱', yes: '是', editMode: '方式', trunc: '参数较大已省略，可在终端查看完整内容' }],
    ['en', { cwd: 'Working directory', bypass: 'Bypass sandbox', yes: 'Yes', editMode: 'Mode', trunc: 'Large arguments omitted; inspect full payload in terminal' }],
  ]) {
    i18n.setLang(lang)
    assert.equal(i18n.t('permHook.field.cwd'), expected.cwd)
    assert.equal(i18n.t('permHook.field.bypass_sandbox'), expected.bypass)
    assert.equal(i18n.t('convo.agyToolInputTruncated'), expected.trunc)

    // 3-arg overload: Bash with cwd & bypass_sandbox
    const bashView = structuredLogic.formatToolApprovalView(
      'Bash',
      { command: 'rm -rf dist', cwd: '/srv/corral', bypass_sandbox: true, description: 'Clean build output' },
      (k) => i18n.t(k),
    )
    assert.equal(bashView.description, 'Clean build output')
    assert.equal(bashView.fields.find((f) => f.key === 'cwd')?.label, expected.cwd)
    assert.equal(bashView.fields.find((f) => f.key === 'cwd')?.value, '/srv/corral')
    assert.equal(bashView.fields.find((f) => f.key === 'bypass_sandbox')?.label, expected.bypass)
    assert.equal(bashView.fields.find((f) => f.key === 'bypass_sandbox')?.value, expected.yes)

    // Edit with edit_mode
    const editView = structuredLogic.formatToolApprovalView(
      'Edit',
      { file_path: 'web/src/a.ts', edit_mode: 'replace', old_string: 'old', new_string: 'new' },
      (k) => i18n.t(k),
    )
    assert.equal(editView.fields.find((f) => f.key === 'edit_mode')?.label, expected.editMode)
    assert.equal(editView.fields.find((f) => f.key === 'old_string')?.value, 'old')
    assert.equal(editView.fields.find((f) => f.key === 'new_string')?.value, 'new')

    // MultiEdit with edits
    const multiView = structuredLogic.formatToolApprovalView(
      'MultiEdit',
      { file_path: 'web/src/b.ts', edit_mode: 'patch', edits: [{ old_string: 'a', new_string: 'b' }] },
      (k) => i18n.t(k),
    )
    assert.equal(multiView.fields.find((f) => f.key === 'edit_mode')?.label, expected.editMode)
    assert.equal(multiView.fields.find((f) => f.key === 'edits[1].new_string')?.value, 'b')

    // Write with content
    const writeView = structuredLogic.formatToolApprovalView(
      'Write',
      { file_path: 'web/src/c.ts', content: 'x\n'.repeat(20) },
      (k) => i18n.t(k),
    )
    const contentField = writeView.fields.find((f) => f.key === 'content')
    assert.equal(contentField?.collapsible, true, '20-line content must be collapsible')

    // MCP tool keeps raw JSON
    const mcpView = structuredLogic.formatToolApprovalView(
      'mcp__notion__search',
      { query: 'design doc', limit: 10 },
      (k) => i18n.t(k),
    )
    assert.equal(mcpView.isRawJson, true)
    assert.equal(mcpView.fields[0].label, 'JSON')
    assert.ok(mcpView.fields[0].value.includes('"query": "design doc"'))
  }

  console.log('PASS 2A: structuredPermLogic & i18n (cwd, bypass_sandbox, Edit/MultiEdit/Write/MCP)')
}

// ============================================================================
// 2B. InlineReply runtime test: AGY structured log_tool_input & log_asks
// ============================================================================
{
  const replyFile = parseTsx('../src/terminal/ReplyDialog.tsx')
  const code = [
    transpileDecl(replyFile, 'useReply'),
    transpileDecl(replyFile, 'useConfirm'),
    transpileDecl(replyFile, 'InlineReply'),
  ].join('\n')

  function makeHooks(initialScreen) {
    let sIdx = 0
    let rIdx = 0
    const states = new Map([[2, initialScreen]])
    const refs = new Map()
    return {
      reset() {
        sIdx = 0
        rIdx = 0
      },
      useContext: () => undefined,
      useState(init) {
        const i = sIdx++
        if (!states.has(i)) states.set(i, typeof init === 'function' ? init() : init)
        const set = (v) => {
          states.set(i, typeof v === 'function' ? v(states.get(i)) : v)
        }
        return [states.get(i), set]
      },
      useRef(init) {
        const i = rIdx++
        if (!refs.has(i)) refs.set(i, { current: init })
        return refs.get(i)
      },
      useEffect() {},
      useLayoutEffect() {},
      useCallback: (fn) => fn,
      useMemo: (fn) => fn(),
    }
  }

  function mountInlineReply(screenObj, opts, { agent = 'agy' } = {}) {
    const sentBodies = []
    const hooks = makeHooks(screenObj)
    const env = {
      React,
      ...hooks,
      t: (k, p) => i18n.t(k, p),
      useToast: () => () => {},
      ShowTerminal: React.createContext(undefined),
      useFreshAsk: () => false,
      readSessionsNow: () => {},
      useWhenGone: () => ({ back() {}, gone() {} }),
      getReplyDraft: () => '',
      keepReplyDraft: () => {},
      choices: () => opts,
      readAskScreen: () => ({ kind: 'unknown' }),
      askOn: () => -1,
      askRefusalText: (e) => String(e),
      isRefusalRecorded: () => false,
      appendRefusalRecorded: (s) => s,
      planOn: () => false,
      screenCall: () => undefined,
      reviewAsDrawn: () => false,
      askLead: () => undefined,
      promptBlock: () => null,
      codexAsk: () => null,
      codexMenu: () => null,
      devinAsk: () => null,
      isNonToolStartupMenu: () => false,
      terminalOnlyStartupReason: () => null,
      escActionOf: () => 'reject',
      escActionLabel: (_a, fb) => i18n.t(fb || 'convo.pressEsc'),
      codexQuestionKey: () => null,
      codexOptions: (l) => l.map((label) => ({ label })),
      question: () => '',
      questionText: (q) => q,
      choiceText: (l) => ({ text: l }),
      lasting: () => '',
      folds: () => false,
      resolveAuthoritativeCommand: () => ({ lines: null, fromLog: false }),
      receiptMatchesActivePrompt: () => false,
      formatReceiptText: () => '',
      formatScreenSubagentHeading: () => '',
      formatToolApprovalView: structuredLogic.formatToolApprovalView,
      isLocalResolvedStatusActive: () => true,
      PERM_OUTCOME_TTL_MS: 8000,
      ApprovalStatusRow: () => null,
      relTime: () => '',
      agentName: (a) => (a === 'agy' ? 'Antigravity' : 'Claude Code'),
      shownLines: 40,
      isTouchOnly: false,
      useDrive: () => ({ busy: false, inFlight: () => false, error: '', unsure: false, refusalCode: '', drive: () => {} }),
      useAnswerKeys: () => {},
      AskPanel: () => null,
      ReviewPanel: () => null,
      PlanPanel: () => null,
      AmendBox: () => null,
      PanelWindow: () => null,
      trimPlainLines: (ls) => ls,
      LoadError: () => null,
      Asked: (p) => React.createElement('AskedStub', p),
      ScreenText: ({ lines }) => React.createElement('span', null, lines.join('\n')),
      RotateCw: () => null,
      ShieldAlert: () => null,
      ownWords: () => new Promise(() => {}),
      permissionAmend: (n, y) => ({ n, y }),
      codexAnswerWith: () => new Promise(() => {}),
      normalizeInlineText: (s) => s,
      isCorraldUnknownResult: () => false,
      isPaneOwnershipErrorCode: () => false,
      isAskCooldownActive: () => false,
      classifyNotWaitingScreen: () => 'dismissed',
      resolveAskAnswerKey: () => ({ action: 'ignore' }),
      ApiError: class ApiError extends Error {},
      errorText: (e) => String(e),
      NotAsShown: class extends Error {},
      Filled: class extends Error {},
      MaybeSent: class extends Error {},
      CodexNotAsShown: class extends Error {},
      MaybeAnswered: class extends Error {},
      shouldShowReadonlyApproval: readonlyLogic.shouldShowReadonlyApproval,
      ReadonlyApprovalCard,
      AgyProactiveFeedbackCard: () => null,
      AgyWorkspaceTrustCard: () => null,
      StartupUpdateSkipCard: () => null,
      AgySpecialReadonlyCard: () => null,
      extractAgySecurityWarning: () => '',
      isAgyIntermediateReply: () => false,
      isAgySteerChoice: () => false,
      isAgyWriteInOpen: () => false,
      keepShown: (s) => s,
      promptRegion: (t) => ({ lines: t.split('\n'), found: false }),
      screenColsOf: () => 80,
      textCols: (t) => [...t].length,
      isSolidPureRule: () => false,
      reportScreenFallback: () => {},
      screenProc: () => ({}),
      document: { visibilityState: 'visible', hidden: false, activeElement: null },
      window: { setTimeout, clearTimeout },
    }
    const { InlineReply } = new Function('env', `with (env) {\n${code}\nreturn { InlineReply }\n}`)(env)
    const target = {
      key: 'sess-1 %0',
      agent,
      host: { id: 1, name: 'dev-host' },
      screen: async () => screenObj,
      reply: async (body) => {
        sentBodies.push(body)
        return { ok: true }
      },
    }
    const render = () => {
      hooks.reset()
      return InlineReply({ target, onAnswered: () => {} })
    }
    return { render, sentBodies }
  }

  // Case (i): AGY tool permission with log_tool_input, log_bypass_sandbox, log_tool_input_truncated, collapsible field
  i18n.setLang('zh-CN')
  const longCmd = Array.from({ length: 20 }, (_, i) => `echo line-${i + 1}`).join('\n')
  const toolScreen = {
    text: 'Run this command?\n1. Yes\n2. No',
    digest: 'dig-tool-1',
    instance_id: 'call_agy_tool_1',
    log_tool_name: 'Bash',
    log_cwd: '/workspace/app',
    log_bypass_sandbox: true,
    log_tool_input: { command: longCmd, description: 'Run multi-line deploy check' },
    log_tool_input_truncated: true,
  }
  const toolOpts = [
    { key: '1', label: 'Yes', rawLabel: 'Yes', keys: ['1'] },
    { key: '2', label: 'No', rawLabel: 'No', keys: ['2'] },
  ]
  const toolMount = mountInlineReply(toolScreen, toolOpts)
  const tree0 = toolMount.render()

  // Structured block rendered; raw terminal screen suppressed by default; no duplicate <Asked>
  const structNodes = findAll(tree0, (el) => el.props?.['data-agy-structured'] === 'tool')
  assert.equal(structNodes.length, 1, 'AGY tool approval must render structured detail block')
  assert.equal(findAll(tree0, (el) => el.type === 'AskedStub').length, 0, 'must not duplicate raw Asked block when structured block is active')
  assert.equal(findAll(tree0, (el) => el.type === 'pre' && el.props?.className === 'reply-screen').length, 0, 'raw terminal screen must be suppressed by default')

  // Bypass sandbox badge + cwd + truncation note present
  assert.equal(findAll(tree0, (el) => el.props?.['data-bypass-sandbox'] === 'true').length, 1, 'must render bypass_sandbox badge')
  assert.equal(findAll(tree0, (el) => el.props?.['data-tool-input-truncated'] === 'true').length, 1, 'must render truncation notice')
  const fullText0 = textOf(tree0)
  assert.ok(fullText0.includes('绕过沙箱'), 'zh bypass_sandbox badge text')
  assert.ok(fullText0.includes('/workspace/app'), 'cwd rendered in structured fields')
  assert.ok(fullText0.includes('参数较大已省略，可在终端查看完整内容'), 'zh truncation notice')

  // Collapsible field expands & collapses cleanly
  const expandBtn = findAll(tree0, (el) => el.type === 'button' && el.props?.className?.includes('convo-ask-expand-btn'))[0]
  assert.ok(expandBtn, 'collapsible long command must have expand button')
  assert.equal(expandBtn.props['aria-expanded'], false)
  assert.ok(!textOf(structNodes[0]).includes('echo line-20'), 'collapsed preview hides line 20')
  expandBtn.props.onClick()
  const treeExpanded = toolMount.render()
  assert.ok(textOf(treeExpanded).includes('echo line-20'), 'expanded field shows full line 20')

  // "Show screen" toggle reveals raw terminal screen on demand
  const showScreenBtn = findAll(treeExpanded, (el) => el.type === 'button' && textOf(el) === i18n.t('convo.showScreen'))[0]
  assert.ok(showScreenBtn, 'must retain Show screen toggle button')
  showScreenBtn.props.onClick()
  const treeWithScreen = toolMount.render()
  assert.equal(findAll(treeWithScreen, (el) => el.type === 'pre' && el.props?.className === 'reply-screen').length, 1, 'clicking Show screen reveals terminal screen')

  // Verified areplyv2 choice buttons remain untouched and submit exact choice + instance_id
  const optBtns = findAll(tree0, (el) => el.type === 'button' && el.props?.className?.includes('convo-ask-opt'))
  assert.equal(optBtns.length, 2)
  optBtns[0].props.onClick()
  await Promise.resolve()
  assert.equal(toolMount.sentBodies.length, 1)
  assert.equal(toolMount.sentBodies[0].instance_id, 'call_agy_tool_1')
  assert.deepEqual(toolMount.sentBodies[0].keys, ['1'])
  assert.equal(toolMount.sentBodies[0].choice, 'Yes')

  // Case (ii): AGY interactive question with log_asks (multi-question Question 2/2)
  const askScreen = {
    text: '─── Question 2/2 ───\nWhich env…\n1. Staging  Deploy to stg…\n2. Prod     Deploy to prd…',
    digest: 'dig-ask-2',
    instance_id: 'call_agy_ask_2',
    log_asks: [
      {
        header: 'Scope',
        question: 'Which module should we update?',
        options: [{ label: 'Frontend', description: 'Web UI only' }],
      },
      {
        header: 'Environment',
        question: 'Which target environment should this deployment roll out to first?',
        multi: true,
        options: [
          { label: 'Staging', description: 'Deploy to staging cluster for full verification' },
          { label: 'Prod', description: 'Deploy directly to production cluster' },
        ],
      },
    ],
  }
  const askOpts = [
    { key: '1', label: '[ ] Staging', rawLabel: '[ ] Staging', desc: 'Deploy to stg…', keys: ['1'] },
    { key: '2', label: '[ ] Prod', rawLabel: '[ ] Prod', desc: 'Deploy to prd…', keys: ['2'] },
  ]
  const askMount = mountInlineReply(askScreen, askOpts)
  const askTree = askMount.render()
  const askHeading = findAll(askTree, (el) => el.props?.className === 'convo-ask-q')[0]
  assert.equal(textOf(askHeading), 'Which target environment should this deployment roll out to first?', 'must show full untruncated question from log_asks[1]')
  const askMeta = findAll(askTree, (el) => el.props?.['data-agy-structured'] === 'ask')[0]
  assert.ok(askMeta, 'must show ask header/counter/multi metadata row')
  assert.ok(textOf(askMeta).includes('Environment'), 'shows header pill')
  assert.ok(textOf(askMeta).includes('可多选'), 'shows multi-select hint')
  assert.equal(findAll(askTree, (el) => el.type === 'pre' && el.props?.className === 'reply-screen').length, 0, 'raw screen suppressed by default for log_asks')

  // Option descriptions enriched while key/rawLabel preserved for areplyv2 submission
  const askOptBtns = findAll(askTree, (el) => el.type === 'button' && el.props?.className?.includes('convo-ask-opt'))
  assert.equal(askOptBtns.length, 2)
  assert.ok(textOf(askOptBtns[0]).includes('Deploy to staging cluster for full verification'), 'enriched truncated option description from log_asks')
  assert.ok(textOf(askOptBtns[1]).includes('Deploy directly to production cluster'), 'enriched second option description')
  askOptBtns[0].props.onClick()
  await Promise.resolve()
  assert.equal(askMount.sentBodies.length, 1)
  assert.equal(askMount.sentBodies[0].choice, '[ ] Staging', 'must preserve exact backend rawLabel target for areplyv2')
  assert.deepEqual(askMount.sentBodies[0].keys, ['1'])

  console.log('PASS 2B: InlineReply AGY structured log_tool_input & log_asks rendering')
}

// ============================================================================
// 2C. ReadonlyApprovalLogic & ReadonlyApprovalCard structured fields & badge
// ============================================================================
{
  // Complete with tool_input even when command is empty
  const norm = readonlyLogic.normalizeReadonlySummary({
    complete: true,
    tool_name: 'Write',
    cwd: '/repo',
    description: 'Create config file',
    bypass_sandbox: true,
    tool_input: { file_path: '/repo/cfg.json', content: 'line\n'.repeat(20) },
    tool_input_truncated: true,
    source: 'agy_log',
  })
  assert.equal(norm.complete, true, 'tool_input without command must still normalize as complete')
  assert.equal(norm.bypassSandbox, true)
  assert.equal(norm.description, 'Create config file')
  assert.equal(norm.toolInputTruncated, true)
  assert.deepEqual(norm.toolInput, { file_path: '/repo/cfg.json', content: 'line\n'.repeat(20) })

  i18n.setLang('zh-CN')
  const htmlZh = renderToStaticMarkup(
    React.createElement(ReadonlyApprovalCard, {
      agent: 'agy',
      summary: {
        complete: true,
        tool_name: 'Write',
        cwd: '/repo',
        description: 'Create config file',
        bypass_sandbox: true,
        tool_input: { file_path: '/repo/cfg.json', content: 'line\n'.repeat(20) },
        tool_input_truncated: true,
        source: 'agy_log',
      },
      onOpenTerminal: () => {},
    }),
  )
  assert.match(htmlZh, /绕过沙箱/, 'ReadonlyApprovalCard shows bypass_sandbox badge')
  assert.match(htmlZh, /Create config file/, 'ReadonlyApprovalCard shows description')
  assert.match(htmlZh, /\/repo\/cfg\.json/, 'ReadonlyApprovalCard renders structured file_path')
  assert.match(htmlZh, /<details class="convo-ask-ro-details">/, 'ReadonlyApprovalCard uses expandable details for long fields')
  assert.match(htmlZh, /参数较大已省略，可在终端查看完整内容/, 'ReadonlyApprovalCard renders truncation note')
  assert.equal((htmlZh.match(/<button\b/g) ?? []).length, 1, 'ReadonlyApprovalCard must keep only the single Open terminal button')

  // Candidates normalize & render bypass_sandbox + description
  const normMulti = readonlyLogic.normalizeReadonlySummary({
    complete: false,
    candidates: [
      { tool_name: 'Bash', command: 'rm -rf /tmp/x', description: 'Clean temp', bypass_sandbox: true },
      { tool_name: 'Edit', command: '/repo/a.ts' },
    ],
    source: 'agy_log',
  })
  assert.equal(normMulti.candidates[0].bypassSandbox, true)
  assert.equal(normMulti.candidates[0].description, 'Clean temp')
  const htmlMulti = renderToStaticMarkup(
    React.createElement(ReadonlyApprovalCard, {
      agent: 'agy',
      summary: {
        complete: false,
        candidates: [
          { tool_name: 'Bash', command: 'rm -rf /tmp/x', description: 'Clean temp', bypass_sandbox: true },
          { tool_name: 'Edit', command: '/repo/a.ts' },
        ],
        source: 'agy_log',
      },
      onOpenTerminal: () => {},
    }),
  )
  assert.match(htmlMulti, /绕过沙箱/, 'candidate list shows bypass_sandbox badge')
  assert.match(htmlMulti, /Clean temp/, 'candidate list shows candidate description')

  console.log('PASS 2C: ReadonlyApprovalLogic & ReadonlyApprovalCard structured fields, bypass badge & candidates')
}

// ============================================================================
// 3. Deliverable 3: Waiting-subagent jump banner (conversation.ts, Conversation.tsx, AgentsChat.tsx, CSS)
// ============================================================================
{
  const convoSrc = readSrc('../src/terminal/conversation.ts')
  assert.match(convoSrc, /export interface ConvoWaitingSubagent/, 'conversation.ts exports ConvoWaitingSubagent')
  assert.match(convoSrc, /waiting_subagents\?:\s*ConvoWaitingSubagent\[\]/, 'Answer declares waiting_subagents')
  assert.match(convoSrc, /waitingSubagents\?:\s*ConvoWaitingSubagent\[\]/, 'Convo exposes waitingSubagents')
  assert.match(convoSrc, /sameJsonValue\(a\.waiting_subagents,\s*c\.waitingSubagents\)\s*\?\s*c\.waitingSubagents\s*:\s*a\.waiting_subagents/, 'useConversation preserves waitingSubagents reference equality across polls')
  assert.match(convoSrc, /sameJsonValue\(prev\.waiting_subagents,\s*next\.waiting_subagents\)/, 'sameKeptFacts compares waiting_subagents')

  // Verify sameJsonValue reference preservation behavior
  const convoFile = parseTsx('../src/terminal/conversation.ts')
  const sameJsonCode = transpileDecl(convoFile, 'isJsonOmitted') + '\n' + transpileDecl(convoFile, 'sameJsonValue')
  const { sameJsonValue } = new Function(`${sameJsonCode}\nreturn { sameJsonValue }`)()
  const prevArr = [{ id: 'sub-1', agent_name: 'research', title: 'Audit logs', pane: '%9', session_id: 'sess-sub' }]
  const nextSame = [{ id: 'sub-1', agent_name: 'research', title: 'Audit logs', pane: '%9', session_id: 'sess-sub' }]
  const nextDiff = [{ id: 'sub-1', agent_name: 'research', title: 'Audit logs', pane: '%10', session_id: 'sess-sub' }]
  const keptRef = sameJsonValue(nextSame, prevArr) ? prevArr : nextSame
  const updatedRef = sameJsonValue(nextDiff, prevArr) ? prevArr : nextDiff
  assert.equal(keptRef, prevArr, 'identical waiting_subagents payload preserves array reference')
  assert.equal(updatedRef, nextDiff, 'changed waiting_subagents payload swaps to new array reference')

  // Verify Conversation.tsx and AgentsChat.tsx wiring
  const conversationTsx = readSrc('../src/terminal/Conversation.tsx')
  const agentsChatTsx = readSrc('../src/pages/AgentsChat.tsx')
  assert.match(conversationTsx, /onOpenSubagentPane\?:\s*\(sessionId:\s*string,\s*pane:\s*string\)\s*=>\s*void/, 'ConversationView declares onOpenSubagentPane prop')
  assert.match(conversationTsx, /className="convo-subagent-waiting"/, 'ConversationView renders .convo-subagent-waiting banner')
  assert.match(conversationTsx, /convo\.subagentWaitingOne/, 'ConversationView uses singular waiting-subagent i18n key')
  assert.match(conversationTsx, /convo\.subagentWaiting\.openSubagent/, 'ConversationView uses Open subagent label for pane subagents')
  assert.match(conversationTsx, /convo\.subagentWaiting\.openTerminal/, 'ConversationView uses Open in terminal label for in-process subagents')
  assert.match(agentsChatTsx, /const openSubagentPane = useCallback/, 'AgentsChat defines openSubagentPane')
  assert.match(agentsChatTsx, /onOpenSubagentPane=\{openSubagentPane\}/, 'AgentsChat passes onOpenSubagentPane to ConversationView')

  // Verify i18n strings in both zh-CN and en
  i18n.setLang('zh-CN')
  assert.equal(i18n.t('convo.subagentWaitingOne'), '1 个子智能体等待处理')
  assert.equal(i18n.t('convo.subagentWaiting', { n: 3 }), '3 个子智能体等待处理')
  assert.equal(i18n.t('convo.subagentWaiting.openSubagent'), '切换到子会话')
  assert.equal(i18n.t('convo.subagentWaiting.openTerminal'), '在终端查看')
  i18n.setLang('en')
  assert.equal(i18n.t('convo.subagentWaitingOne'), '1 subagent needs you')
  assert.equal(i18n.t('convo.subagentWaiting', { n: 3 }), '3 subagents need you')
  assert.equal(i18n.t('convo.subagentWaiting.openSubagent'), 'Open subagent')
  assert.equal(i18n.t('convo.subagentWaiting.openTerminal'), 'Open in terminal')

  // Verify banner click behavior by extracting the exact banner IIFE from Conversation.tsx
  const bannerStart = conversationTsx.indexOf('const waitingSubs = convo.waitingSubagents')
  assert.ok(bannerStart > 0, 'expected waitingSubs banner block in Conversation.tsx')
  const bannerBlockStart = conversationTsx.lastIndexOf('{(() => {', bannerStart)
  const bannerBlockEnd = conversationTsx.indexOf('})()}', bannerStart)
  const bannerBody = conversationTsx.slice(bannerBlockStart + '{(() => {'.length, bannerBlockEnd)
  const bannerJs = ts.transpileModule(`function renderBanner(convo, t, Bell, onOpenSubagentPane, switchToTerminal) {\n${bannerBody}\n}`, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.React },
  }).outputText
  const renderBanner = new Function('React', `${bannerJs}\nreturn renderBanner`)(React)

  let openedSub = null
  let openedTerm = 0
  i18n.setLang('zh-CN')
  const paneTree = renderBanner(
    { waitingSubagents: [{ id: 'abcdef123456', agent_name: 'reviewer', title: 'Review PR #42', session_id: 's-9', pane: '%7' }] },
    (k, p) => i18n.t(k, p),
    () => null,
    (sid, pane) => {
      openedSub = { sid, pane }
    },
    () => {
      openedTerm++
    },
  )
  assert.equal(paneTree.props['data-subagent-waiting-mode'], 'pane')
  assert.ok(textOf(paneTree).includes('1 个子智能体等待处理'))
  assert.ok(textOf(paneTree).includes('Review PR #42'))
  const paneBtn = findAll(paneTree, (el) => el.type === 'button')[0]
  assert.equal(textOf(paneBtn), '切换到子会话')
  paneBtn.props.onClick()
  assert.deepEqual(openedSub, { sid: 's-9', pane: '%7' }, 'clicking Open subagent invokes onOpenSubagentPane(session_id, pane)')
  assert.equal(openedTerm, 0)

  // In-process subagent (no pane): shows "在终端查看" and falls back to id.slice(0, 8) when title/agent_name absent
  const termTree = renderBanner(
    {
      waitingSubagents: [
        { id: '1234567890abcdef' },
        { id: 'fedcba0987654321', agent_name: 'helper' },
      ],
    },
    (k, p) => i18n.t(k, p),
    () => null,
    () => {
      openedSub = 'should-not-fire'
    },
    () => {
      openedTerm++
    },
  )
  assert.equal(termTree.props['data-subagent-waiting-mode'], 'terminal')
  assert.ok(textOf(termTree).includes('2 个子智能体等待处理'))
  assert.ok(textOf(termTree).includes('12345678'), 'falls back to id.slice(0, 8) when title and agent_name missing')
  const termBtn = findAll(termTree, (el) => el.type === 'button')[0]
  assert.equal(textOf(termBtn), '在终端查看')
  termBtn.props.onClick()
  assert.equal(openedTerm, 1, 'clicking Open in terminal invokes switchToTerminal')

  // Verify CSS layout & anti-stripe guardrails
  const termCss = readSrc('../src/styles/terminal.css')
  const bannerCss = /\.convo-subagent-waiting\s*\{([^}]*)\}/.exec(termCss)?.[1] ?? ''
  const btnCss = /\.convo-subagent-waiting-act\s*\{([^}]*)\}/.exec(termCss)?.[1] ?? ''
  assert.ok(bannerCss.includes('min-width: 0'), '.convo-subagent-waiting must set min-width: 0')
  assert.ok(!/border-left\s*:\s*[2-9]/.test(bannerCss), '.convo-subagent-waiting must have no left stripe')
  assert.ok(btnCss.includes('flex-shrink: 0'), '.convo-subagent-waiting-act must set flex-shrink: 0')
  assert.ok(btnCss.includes('white-space: nowrap'), '.convo-subagent-waiting-act must prevent vertical wrapping')

  console.log('PASS 3: Waiting-subagent jump banner (conversation.ts, Conversation.tsx, AgentsChat.tsx, CSS)')
}

console.log('test-path-a-zero-hook: ALL PASSED')
