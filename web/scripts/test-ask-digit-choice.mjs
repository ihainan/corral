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
const wrapWidthUrl = toDataUrl(readRel('../src/terminal/wrapWidth.ts'))
const askScreenUrl = toDataUrl(
  readRel('../src/terminal/askScreen.ts')
    .replace("'./screenDecor'", JSON.stringify(screenDecorUrl))
    .replace("'./wrapWidth'", JSON.stringify(wrapWidthUrl)),
)
const { readAskScreen, sameLoose, sameWords, askOptionMatches, askQuestionMatches } = await import(askScreenUrl)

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
  'askOn',
  'sameQ',
  'Unsure',
  'refused',
  'within',
  'step',
  'at',
  'isScreenChanged',
  'MAX_REFLOW_RETRIES',
  'resolveOwnRow',
  'rawRowKey',
  'wrapEquivRaw',
  'answerStateOf',
  'sameAnswerState',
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
    askOptionMatches,
    askQuestionMatches,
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
    NotAsShown: class NotAsShown extends Error {},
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

// 5. Item 8: Scrolled multi-select (visible 2, 3, 4 with ↓ marker) when Next is highlighted:
//    clicking option 3 must send 2x 'up' (Next -> 4 -> 3), then ['3'] with choice 'Webhooks'.
{
  const multiNextRaw = readRel('../../internal/convo/testdata/prompt-semantic/real-2.1.341-askmulti-q2-next.txt')
  const scrolledNext = multiNextRaw
    .replace('    1. [✔] Search\n           Full-text search\n', '')
    .replace('    3. [✔] Webhooks', '  ↓ 3. [✔] Webhooks')
    .replace('  ↑/↓ to navigate', '  ↑ 1 more line\n  ↑/↓ to navigate')
  const onOpt3 = scrolledNext
    .replace('  ❯    Next', '       Next')
    .replace('  ↓ 3. [✔] Webhooks', '  ❯ ↓ 3. [✔] Webhooks')
  const toggledOpt3 = onOpt3.replace('  ❯ ↓ 3. [✔] Webhooks', '  ❯ ↓ 3. [ ] Webhooks')

  const q0 = readAskScreen(scrolledNext)
  assert.equal(q0.kind, 'question')
  assert.equal(q0.partial, true)
  assert.equal(q0.submit?.cursor, true)
  assert.deepEqual(
    q0.options.map((o) => o.n),
    [2, 3, 4],
  )

  const { toggleTick } = buildEnv()
  const replies = []
  let curScreen = scrolledNext
  let stepNum = 0
  const target = {
    key: 'claude-multi-next',
    agent: 'claude',
    screen: async () => ({ text: curScreen, digest: `d-step-${stepNum}`, instance_id: 'toolu_multi_2' }),
    reply: async (body) => {
      replies.push(body)
      stepNum++
      if (body.keys.length === 2 && body.keys[0] === 'up' && body.keys[1] === 'up') {
        curScreen = onOpt3
      } else if (body.keys.length === 1 && body.keys[0] === '3') {
        curScreen = toggledOpt3
      }
    },
  }
  const askLog = {
    call: {
      id: 'toolu_multi_2',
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
  await toggleTick(target, { text: scrolledNext, digest: 'd-scrolled-next', instance_id: 'toolu_multi_2' }, q0, 3, askLog)
  assert.equal(replies.length, 2)
  assert.deepEqual(replies[0].keys, ['up', 'up'], 'must send 2x up from Next (row 5) to option 3')
  assert.deepEqual(replies[1].keys, ['3'])
  assert.equal(replies[1].choice, 'Webhooks')
}

// 6. Item 9: Codex Implement this plan? with wrapped option descriptions sends full joined choice.
{
  const wrappedPlanText = [
    'Implement this plan?',
    '› 1. Yes, implement this plan  Switch to Default',
    '     and start coding.',
    '  2. No, stay in Plan mode     Continue planning with',
    '                               the model.',
    '',
    'enter select · esc back',
  ].join('\n')
  const shown = readAskScreen(wrappedPlanText)
  assert.equal(shown.kind, 'plan')
  assert.equal(shown.options.length, 2)
  assert.equal(shown.options[0].desc, 'Switch to Default and start coding.')
  assert.equal(shown.options[1].desc, 'Continue planning with the model.')

  const { PlanPanel, Choices, resetHooks } = buildEnv()
  resetHooks()
  const replies = []
  const target = {
    key: 'codex-plan-wrap',
    agent: 'codex',
    screen: async () => ({ text: 'Working...\n', digest: 'd-after' }),
    reply: async (body) => {
      replies.push(body)
    },
  }
  const now = { text: wrappedPlanText, digest: 'd-wrap-1' }
  let pendingRun = null
  const drive = (fn) => {
    pendingRun = fn(now)
  }
  const tree = PlanPanel({
    call: { id: 'p-wrap', name: 'ExitPlanMode', plan: '1. Step one' },
    shown,
    digest: now.digest,
    target,
    drive,
    busy: false,
    onScreen: () => {},
    alive: () => true,
  })
  const choicesEl = findAll(tree, (el) => el.type === Choices)[0]
  assert.ok(choicesEl, 'PlanPanel must render Choices')
  const renderedChoices = Choices(choicesEl.props)
  const buttons = findAll(renderedChoices, (el) => el.type === 'button' && el.props?.className?.includes('convo-ask-opt'))
  assert.equal(buttons.length, 2)
  buttons[0].props.onClick()
  assert.ok(pendingRun, 'clicking wrapped PlanPanel option must invoke drive')
  await pendingRun
  assert.equal(replies.length, 1)
  assert.deepEqual(replies[0].keys, ['1'])
  assert.equal(replies[0].choice, 'Yes, implement this plan Switch to Default and start coding.')
}

// 7. Review3 #6: Claude Code narrow-pane plan options with wrapped label lines
//    join continuation lines and send the complete option label as choice.
{
  const narrowClaudePlan = [
    'Ready to code?',
    '',
    'Would you like to proceed?',
    '❯ 1. Yes, clear context and',
    '     auto-accept edits',
    '  2. Yes, auto-accept edits',
    '  3. Yes, manually approve edits',
    '  4. Tell Claude what to',
    '     change',
    '',
    'ctrl+g to edit in Vim · /work/demo/plan.md',
  ].join('\n')
  const shown = readAskScreen(narrowClaudePlan)
  assert.equal(shown.kind, 'plan', 'wrapped Claude plan must parse as plan')
  assert.equal(shown.options.length, 4)
  assert.equal(shown.options[0].label, 'Yes, clear context and auto-accept edits')
  assert.equal(shown.options[3].label, 'Tell Claude what to change')

  const { PlanPanel, Choices, resetHooks } = buildEnv()
  resetHooks()
  const replies = []
  const target = {
    key: 'claude-plan-wrap',
    agent: 'claude',
    screen: async () => ({ text: 'Working...\n', digest: 'd-after' }),
    reply: async (body) => {
      replies.push(body)
    },
  }
  const now = { text: narrowClaudePlan, digest: 'd-claude-wrap-1', instance_id: 'toolu_plan_wrap' }
  let pendingRun = null
  const drive = (fn) => {
    pendingRun = fn(now)
  }
  const tree = PlanPanel({
    call: { id: 'p-claude-wrap', name: 'ExitPlanMode', plan: '1. Update handler' },
    shown,
    digest: now.digest,
    target,
    drive,
    busy: false,
    onScreen: () => {},
    alive: () => true,
  })
  const choicesEl = findAll(tree, (el) => el.type === Choices)[0]
  assert.ok(choicesEl, 'PlanPanel must render Choices for wrapped Claude plan')
  const renderedChoices = Choices(choicesEl.props)
  const buttons = findAll(renderedChoices, (el) => el.type === 'button' && el.props?.className?.includes('convo-ask-opt'))
  // Option 4 ("Tell Claude what to change") is filtered out of Choices even when wrapped.
  assert.equal(buttons.length, 3, 'wrapped "Tell Claude what to change" must be filtered out of Choices')
  buttons[0].props.onClick()
  assert.ok(pendingRun, 'clicking wrapped Claude PlanPanel option 1 must invoke drive')
  await pendingRun
  assert.equal(replies.length, 1)
  assert.deepEqual(replies[0].keys, ['1'])
  assert.equal(replies[0].choice, 'Yes, clear context and auto-accept edits')
  assert.equal(replies[0].instance_id, 'toolu_plan_wrap')
}

// 11. agy narrow path soft-wrap ("long-direct\nory/bin/tool") joins without
//     inserting a space so frontend and backend produce the exact same label.
{
  const menuUrl = toDataUrl(
    readRel('../src/terminal/menu.ts').replace("'./screenDecor'", JSON.stringify(screenDecorUrl)),
  )
  const { choices } = await import(menuUrl)
  const agyNarrowPath = [
    'Allow running this command?',
    '  /work/long-directory/bin/tool --check',
    '',
    '› 1. Allow once',
    '  2. Always allow /work/long-direct',
    'ory/bin/tool',
    '  3. Deny',
    '',
    'Esc to cancel',
  ].join('\n')
  const opts = choices(agyNarrowPath, 'agy')
  assert.equal(opts.length, 3, 'agy narrow path menu must parse 3 choices')
  assert.equal(opts[1].rawLabel, 'Always allow /work/long-directory/bin/tool', 'agy mid-path soft wrap must join without space')
  assert.equal(opts[1].key, '2', 'agy numbered menu uses direct digit key')
  assert.equal(opts[1].keys, undefined, 'agy numbered menu should not fall back to arrow+enter')

  // Column-0 wrap on the LAST numbered option (option 2 of 2), including hint keyword in path.
  const agyLastWrap = [
    'Allow running this command?',
    '  /work/long-directory/bin/cancel-tool',
    '',
    '› 1. Allow once',
    '  2. Always allow /work/long-direct',
    'ory/bin/cancel-tool',
    '',
    'Esc to cancel',
  ].join('\n')
  const lastOpts = choices(agyLastWrap, 'agy')
  assert.equal(lastOpts.length, 2, 'agy last-option wrap must parse 2 choices')
  assert.equal(lastOpts[1].rawLabel, 'Always allow /work/long-directory/bin/cancel-tool', 'agy last-option wrap must join without space')
  assert.equal(lastOpts[1].key, '2')
  assert.equal(lastOpts[1].keys, undefined)

  // Stale menu followed by unrelated output must not parse.
  const staleOut = 'Do you want to proceed?\n❯ 1. Yes\n  2. No\nRunning command...\n'
  assert.equal(choices(staleOut, 'agy').length, 0, 'stale menu followed by output must not parse')
}

// 12. steadily refuses countdown retry if instance_id changed between reads.
{
  const apiStubUrl = toDataUrl(`export class ApiError extends Error {
    constructor(status, code, message, extra = {}) {
      super(message || code)
      this.status = status
      this.code = code
      this.extra = extra
    }
  }`)
  const steadyUrl = toDataUrl(
    readRel('../src/terminal/steadyReply.ts')
      .replace("'../api'", JSON.stringify(apiStubUrl))
      .replace(/import type .*\n/g, ''),
  )
  const { keepShown, steadily } = await import(steadyUrl)
  const { ApiError: SteadyApiError } = await import(apiStubUrl)
  const mkCountdown = (secs) =>
    [
      'Bash command',
      '  pwd',
      '',
      `⚠ Claude Code will automatically deny this request in 1:${secs}, to avoid blocking progress on an unattended session.`,
      '',
      'Do you want to proceed?',
      '❯ 1. Yes',
      '  2. No',
    ].join('\n')
  const s1 = keepShown({ text: mkCountdown('55'), digest: 'dig-cd-1', instance_id: 'toolu_cd_1' })
  let sendCalls = 0
  let refused = false
  try {
    await steadily(
      async () => {
        sendCalls++
        throw new SteadyApiError(409, 'screen_changed', 'changed', {})
      },
      async () => ({ text: mkCountdown('54'), digest: 'dig-cd-2', instance_id: 'toolu_cd_2' }),
      { digest: s1.digest, instance_id: s1.instance_id, keys: ['1'] },
      () => true,
      true,
    )
  } catch (e) {
    refused = e instanceof SteadyApiError && e.code === 'screen_changed'
  }
  assert.equal(refused, true, 'steadily must refuse countdown retry when instance_id changes')
  assert.equal(sendCalls, 1, 'steadily must not resend when instance_id changed')
}

console.log('ask digit choice tests: all passed')
