import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import ts from 'typescript-api'

const readRel = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const parseTsx = (rel) => ts.createSourceFile(rel, readRel(rel), ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)

function toDataUrl(tsSource) {
  const { outputText } = ts.transpileModule(tsSource, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

const screenDecorUrl = toDataUrl(readRel('../src/terminal/screenDecor.ts'))
const askScreenUrl = toDataUrl(
  readRel('../src/terminal/askScreen.ts').replace("'./screenDecor'", JSON.stringify(screenDecorUrl)),
)
const { readAskScreen, sameLoose, sameWords } = await import(askScreenUrl)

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

const askCardFile = parseTsx('../src/terminal/askCard.tsx')
const declNames = [
  'flat',
  'sameLabel',
  'askOn',
  'sameQ',
  'Unsure',
  'refused',
  'within',
  'step',
  'at',
  'isScreenChanged',
  'MAX_REFLOW_RETRIES',
  'pickWithEnter',
  'toggleTick',
  'Choices',
  'PlanPanel',
]

const buildEnv = () => {
  const states = []
  let idx = 0
  const env = {
    React,
    Fragment: React.Fragment,
    ApiError,
    isCorraldUnknownResult: () => false,
    readAskScreen,
    sameLoose,
    sameWords,
    sleep: () => Promise.resolve(),
    withAlive: (t) => t,
    t: (k) => k,
    choiceText: (label) => ({ text: label, original: '' }),
    lasting: () => null,
    Markdown: ({ text }) => React.createElement('div', null, text),
    OwnBox: () => null,
    ToTerminal: () => null,
    ownWords: async () => null,
    planChange: (n) => ({ n }),
    useState(init) {
      const i = idx++
      if (i >= states.length) states.push(typeof init === 'function' ? init() : init)
      return [states[i], (v) => { states[i] = typeof v === 'function' ? v(states[i]) : v }]
    },
  }
  const code = `${declNames.map((n) => transpileDecl(askCardFile, n)).join('\n')}\nreturn { pickWithEnter, toggleTick, PlanPanel, Choices }`
  const mod = new Function('env', `with (env) {\n${code}\n}`)(env)
  return { ...mod, resetHooks: () => { idx = 0 } }
}

// 1. Codex "Implement this plan?" PlanPanel sends full unnumbered option text as choice.
{
  const codexPlanText = readRel('../../testdata/screens/plan-codex-implement.txt')
  const shown = readAskScreen(codexPlanText)
  assert.equal(shown.kind, 'plan')
  const { PlanPanel, Choices, resetHooks } = buildEnv()

  for (const [optIdx, wantKey, wantChoice] of [
    [0, '1', 'Yes, implement this plan Switch to Default and start coding.'],
    [1, '2', 'No, stay in Plan mode Continue planning with the model.'],
  ]) {
    resetHooks()
    const replies = []
    const target = {
      key: 'codex-plan',
      agent: 'codex',
      screen: async () => ({ text: 'Done coding.\n$ ', digest: 'd-after' }),
      reply: async (body) => {
        replies.push(body)
      },
    }
    let pendingRun = null
    const tree = PlanPanel({
      call: { id: 'plan1', name: 'ExitPlanMode', plan: '1. Edit file' },
      shown,
      digest: 'd-codex-plan',
      target,
      drive: (run) => {
        pendingRun = run({ text: codexPlanText, digest: 'd-codex-plan' })
      },
      busy: false,
      onScreen: () => {},
      alive: () => true,
    })
    const choicesEl = findAll(tree, (el) => el.type === Choices)[0]
    assert.ok(choicesEl, 'PlanPanel must render Choices')
    const renderedChoices = Choices(choicesEl.props)
    const buttons = findAll(renderedChoices, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-opt'))
    assert.equal(buttons.length, 2)
    buttons[optIdx].props.onClick()
    assert.ok(pendingRun, 'clicking PlanPanel option must invoke drive')
    await pendingRun
    assert.equal(replies.length, 1)
    assert.deepEqual(replies[0].keys, [wantKey])
    assert.equal(replies[0].choice, wantChoice)
  }
}

// 2. Claude plan approval PlanPanel sends unnumbered option label as choice.
{
  const claudePlanText = readRel('../../testdata/screens/plan-claude-vim-path.txt')
  const shown = readAskScreen(claudePlanText)
  assert.equal(shown.kind, 'plan')
  const { PlanPanel, Choices, resetHooks } = buildEnv()
  resetHooks()
  const replies = []
  const target = {
    key: 'claude-plan',
    agent: 'claude',
    screen: async () => ({ text: 'Proceeding...\n', digest: 'd-after' }),
    reply: async (body) => {
      replies.push(body)
    },
  }
  let pendingRun = null
  const tree = PlanPanel({
    call: { id: 'plan2', name: 'ExitPlanMode', plan: '1. Implement' },
    shown,
    digest: 'd-claude-plan',
    target,
    drive: (run) => {
      pendingRun = run({ text: claudePlanText, digest: 'd-claude-plan', instance_id: 'toolu_plan' })
    },
    busy: false,
    onScreen: () => {},
    alive: () => true,
  })
  const choicesEl = findAll(tree, (el) => el.type === Choices)[0]
  const renderedChoices = Choices(choicesEl.props)
  const buttons = findAll(renderedChoices, (el) => el.type === 'button' && el.props.className?.includes('convo-ask-opt'))
  assert.equal(buttons.length, 3)
  buttons[2].props.onClick()
  await pendingRun
  assert.equal(replies.length, 1)
  assert.deepEqual(replies[0].keys, ['3'])
  assert.equal(replies[0].choice, 'Yes, manually approve edits')
  assert.equal(replies[0].instance_id, 'toolu_plan')
}

// 3. Claude single-question card (pickWithEnter directDigit=true) sends option label as choice.
{
  const singleQText = [
    '────────────────────────────────────────',
    '  ☐ Storage',
    '',
    '  Which database should we use?',
    '  ❯ 1. SQLite',
    '       Embedded single-file database',
    '    2. PostgreSQL',
    '       Client-server SQL database',
    '    3. Type something.',
    '',
    '  Enter to select · ↑/↓ to navigate · Esc to cancel',
  ].join('\n')
  const q0 = readAskScreen(singleQText)
  assert.equal(q0.kind, 'question')
  const { pickWithEnter } = buildEnv()
  const replies = []
  const target = {
    key: 'claude-q',
    agent: 'claude',
    screen: async () => ({ text: 'Working...\n', digest: 'd-next' }),
    reply: async (body) => {
      replies.push(body)
    },
  }
  await pickWithEnter(target, { text: singleQText, digest: 'd-q1', instance_id: 'toolu_ask_1' }, q0, 2, undefined, true)
  assert.equal(replies.length, 1)
  assert.deepEqual(replies[0].keys, ['2'])
  assert.equal(replies[0].choice, 'PostgreSQL')
  assert.equal(replies[0].instance_id, 'toolu_ask_1')
}

// 4. Claude scrolled multi-select card (toggleTick) sends option label as choice.
{
  const multiRaw = readRel('../../internal/convo/testdata/prompt-semantic/real-2.1.341-askmulti-q2-multi.txt')
  const scrolled = multiRaw
    .replace('  ❯ 1. [✔] Search\n           Full-text search\n    2. ', '  ❯ 2. ')
    .replace('  ↑/↓ to navigate', '  ↑ 1 more line\n  ↑/↓ to navigate')
  const toggled = scrolled.replace('  ❯ 2. [ ] Export', '  ❯ 2. [✔] Export')
  const q0 = readAskScreen(scrolled)
  assert.equal(q0.kind, 'question')
  assert.equal(q0.partial, true)
  assert.equal(q0.options[0].n, 2)

  const { toggleTick } = buildEnv()
  const replies = []
  const target = {
    key: 'claude-multi',
    agent: 'claude',
    screen: async () => ({ text: toggled, digest: 'd-toggled', instance_id: 'toolu_multi_1' }),
    reply: async (body) => {
      replies.push(body)
    },
  }
  const askLog = {
    call: {
      id: 'toolu_multi_1',
      name: 'AskUserQuestion',
      asks: [
        { header: 'Database', question: 'Which database?', multi: false, options: [{ label: 'SQLite' }] },
        {
          header: 'Features',
          question: 'Which features should be on at launch?',
          multi: true,
          options: [
            { label: 'Search', description: 'Full-text search' },
            { label: 'Export', description: 'CSV and JSON export' },
            { label: 'Webhooks', description: 'Call out on changes' },
          ],
        },
      ],
    },
    index: 1,
  }
  await toggleTick(target, { text: scrolled, digest: 'd-scrolled', instance_id: 'toolu_multi_1' }, q0, 2, askLog)
  assert.equal(replies.length, 1)
  assert.deepEqual(replies[0].keys, ['2'])
  assert.equal(replies[0].choice, 'Export')
  assert.equal(replies[0].instance_id, 'toolu_multi_1')
}

console.log('ask digit choice tests: all passed')
