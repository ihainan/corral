import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { registerHooks } from 'node:module'
import { dirname, resolve } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript-api'

const stubModules = new Map([
  ['../i18n', 'export const t = (k) => k; export const hasKey = () => false; export const formatList = (xs) => xs.join(", ");'],
  ['./i18n', 'export const t = (k) => k; export const hasKey = () => false; export const formatList = (xs) => xs.join(", ");'],
  ['./markdown', 'export const Markdown = () => null;'],
  ['./askText', 'export const choiceText = (s) => ({ text: s }); export const lasting = () => undefined;'],
  ['../leaveGuard', 'export const registerDraftCheck = () => () => {};'],
])

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (stubModules.has(specifier) && context.parentURL?.startsWith('file://')) {
      return { url: `stub:${encodeURIComponent(specifier)}`, shortCircuit: true }
    }
    if ((specifier.startsWith('./') || specifier.startsWith('../')) && context.parentURL?.startsWith('file://')) {
      const base = resolve(dirname(fileURLToPath(context.parentURL)), specifier)
      for (const ext of ['', '.ts', '.tsx']) {
        if (existsSync(base + ext)) {
          return { url: pathToFileURL(base + ext).href, shortCircuit: true }
        }
      }
    }
    return nextResolve(specifier, context)
  },
  load(url, context, nextLoad) {
    if (url.startsWith('stub:')) {
      const key = decodeURIComponent(url.slice(5))
      return { format: 'module', source: stubModules.get(key), shortCircuit: true }
    }
    if (url.startsWith('file://') && (url.endsWith('.ts') || url.endsWith('.tsx'))) {
      const src = readFileSync(fileURLToPath(url), 'utf8')
      const { outputText } = ts.transpileModule(src, {
        fileName: fileURLToPath(url),
        compilerOptions: {
          module: ts.ModuleKind.ESNext,
          target: ts.ScriptTarget.ES2022,
          jsx: ts.JsxEmit.ReactJSX,
        },
      })
      return { format: 'module', source: outputText, shortCircuit: true }
    }
    return nextLoad(url, context)
  },
})

const { readAskScreen } = await import('../src/terminal/askScreen.ts')
const { AskPanel, askOn, cardDrafts, pickWithEnter, screenCall, submitMulti, toggleTick } = await import('../src/terminal/askCard.tsx')
const { ownWords, questionOwn } = await import('../src/terminal/ownWords.ts')

const here = dirname(fileURLToPath(import.meta.url))
const capDir = resolve(here, '..', '..', 'internal', 'convo', 'testdata', 'ask-draft')
const cap = (name) => readFileSync(resolve(capDir, name), 'utf8')

const loadCall = (jsonFile, id) => {
  const arr = JSON.parse(cap(jsonFile))
  const q = arr[0].input.questions
  return {
    id,
    name: 'AskUserQuestion',
    done: false,
    asks: q.map((item) => ({
      header: item.header,
      question: item.question,
      multi: !!item.multiSelect,
      options: item.options.map((o) => ({ label: o.label, description: o.description })),
    })),
  }
}

const singleCall = loadCall('s-single.json', 'tu-single')
const multiCall = loadCall('s-multi.json', 'tu-multi')
const tabsCall = loadCall('s-tabs.json', 'tu-tabs')

const userShotScreen = [
  '─────────────────────────────────────────────────────────────────────────',
  ' ☐ 成员权限',
  '',
  '│ 定时任务已部署到测试集群，但插件还没打开：要在密钥 zahbot-config 里加一份配',
  '│ 置，我读取密钥被权限拦下了。打开后，普通成员能做到哪一步？（确认后你执行 `!',
  '│ bash ~/tmp/ZAH-Container/infra/enable-tasks.sh',
  '│ <选项>`, 脚本不显示配置内容，执行完会重启机器人）',
  '',
  '  1. none (Recommended)',
  '     只有主人能让机器人建定时任务；成员提出时，机器人请对方联系主人。最保守。',
  '  2. propose',
  '     成员也能让机器人提出任务建议，但仍要主人发 /task ok <确认码> 才生效。',
  '❯ 3. 目前允许所有能跟 agent 对话的人，都可以创建计划任务',
  '─────────────────────────────────────────────────────────────────────────',
  '  4. Chat about this',
  '',
  'Enter to select · ↑/↓ to navigate · ctrl+g to edit in Vim · Esc to cancel',
].join('\n')

const userShotCall = {
  id: 'tu-usershot',
  name: 'AskUserQuestion',
  done: false,
  asks: [
    {
      header: '成员权限',
      question:
        '定时任务已部署到测试集群，但插件还没打开：要在密钥 zahbot-config 里加一份配置，我读取密钥被权限拦下了。打开后，普通成员能做到哪一步？（确认后你执行 `! bash ~/tmp/ZAH-Container/infra/enable-tasks.sh <选项>`, 脚本不显示配置内容，执行完会重启机器人）',
      multi: false,
      options: [
        { label: 'none (Recommended)', description: '只有主人能让机器人建定时任务；成员提出时，机器人请对方联系主人。最保守。' },
        { label: 'propose', description: '成员也能让机器人提出任务建议，但仍要主人发 /task ok <确认码> 才生效。' },
      ],
    },
  ],
}

const failures = []
const run = async (name, fn) => {
  try {
    await fn()
  } catch (e) {
    failures.push(`${name}: ${e.stack || e.message}`)
  }
}

const longDraft =
  'allow everyone who can talk to the agent to create scheduled tasks, but log every task with its creator so the owner can review and remove them later from the dashboard'

// 1. Parse every captured draft fixture (screen-only + with log).
await run('parseAllCapturedSamples', () => {
  const screenCases = [
    { file: 'old-0.txt', own: 3, ownDraft: undefined, call: singleCall },
    { file: 'old-3.txt', own: 3, ownDraft: 'allow everyone who can talk to the agent to create tasks', call: singleCall },
    { file: 'old-5.txt', own: 3, ownDraft: 'allow everyone who can talk to the agent to create tasks', call: singleCall },
    { file: 'single-0.txt', own: 3, ownDraft: undefined, call: singleCall },
    { file: 'single-3.txt', own: 3, ownDraft: 'allow everyone who can talk to the agent to create tasks', call: singleCall },
    // New style, cursor moved back to row 1: screen-only must NOT guess, log matches!
    { file: 'single-5.txt', own: undefined, ownDraft: undefined, call: singleCall, screenOnlyMustBeUnknownOwn: true },
    { file: 'wrap-3.txt', own: 3, ownDraft: longDraft, call: singleCall },
    { file: 'oldwrap-3.txt', own: 3, ownDraft: longDraft, call: singleCall },
    { file: 'multi-0.txt', own: 3, ownDraft: undefined, call: multiCall },
    { file: 'multi-3.txt', own: 3, ownDraft: 'audit log', call: multiCall },
    { file: 'multi-4.txt', own: 3, ownDraft: 'audit log', call: multiCall },
    { file: 'oldmulti-0.txt', own: 3, ownDraft: undefined, call: multiCall },
    { file: 'oldmulti-3.txt', own: 3, ownDraft: 'audit log', call: multiCall },
    { file: 'oldmulti-4.txt', own: 3, ownDraft: 'audit log', call: multiCall },
    { file: 'tabs-0.txt', own: 3, ownDraft: undefined, call: tabsCall },
    { file: 'tabs-3.txt', own: 3, ownDraft: 'allow everyone', call: tabsCall },
    { file: 'tabs-4.txt', own: undefined, ownDraft: undefined, call: tabsCall, screenOnlyMustBeUnknownOwn: true },
    { file: 'oldtabs-0.txt', own: 3, ownDraft: undefined, call: tabsCall },
    { file: 'oldtabs-3.txt', own: 3, ownDraft: 'allow everyone', call: tabsCall },
    { file: 'digit-3.txt', own: 3, ownDraft: 'abc', call: singleCall },
    { file: 'digit-4.txt', own: 3, ownDraft: 'abc1', call: singleCall },
    { file: 'digit-5.txt', own: 3, ownDraft: undefined, call: singleCall },
    { file: 'olddigit-3.txt', own: 3, ownDraft: 'abc', call: singleCall },
    { file: 'olddigit-4.txt', own: 3, ownDraft: 'abc1', call: singleCall },
    { file: 'olddigit-5.txt', own: 3, ownDraft: undefined, call: singleCall },
  ]

  for (const tc of screenCases) {
    const s = readAskScreen(cap(tc.file))
    assert.equal(s.kind, 'question', `${tc.file}: expected kind=question, got ${s.kind}`)
    assert.equal(s.own, tc.own, `${tc.file}: screen-only own mismatch`)
    assert.equal(s.ownDraft, tc.ownDraft, `${tc.file}: screen-only ownDraft mismatch`)
    assert.equal(askOn(tc.call, s), 0, `${tc.file}: askOn with log must match question 0`)
    if (tc.screenOnlyMustBeUnknownOwn) {
      assert.equal(screenCall(s), undefined, `${tc.file}: screenCall must return undefined when screen alone cannot tell own row`)
    } else {
      const sc = screenCall(s)
      assert.ok(sc, `${tc.file}: screenCall must return a structured question`)
      assert.equal(sc.asks[0].options.length, 2, `${tc.file}: screenCall must exclude the own row from options`)
    }
  }
})

// 2. Counter-example: real 3rd option with no description must NOT be treated as a draft!
await run('counterExampleRealThirdOptionWithoutDesc', () => {
  const real3Screen = [
    '────────────────────────────────────────────────────────────────────────────',
    '  Ask · Mode',
    '',
    '  Which mode should we enable?',
    '  ❯ 1. strict',
    '       Block all unknown callers.',
    '    2. warn',
    '       Log warnings only.',
    '    3. off',
    '',
    '  ↑/↓ to navigate · enter to select · esc to cancel',
  ].join('\n')

  const s = readAskScreen(real3Screen)
  assert.equal(s.kind, 'question')
  assert.equal(s.own, undefined, 'screen-only must NOT misidentify real 3rd option without desc as own')
  assert.equal(s.ownDraft, undefined, 'screen-only must NOT produce ownDraft for real 3rd option')
  assert.equal(screenCall(s), undefined, 'screenCall must NOT guess when own row is absent')

  const call3 = {
    id: 'tu-real3',
    name: 'AskUserQuestion',
    done: false,
    asks: [
      {
        header: 'Mode',
        question: 'Which mode should we enable?',
        multi: false,
        options: [
          { label: 'strict', description: 'Block all unknown callers.' },
          { label: 'warn', description: 'Log warnings only.' },
          { label: 'off' },
        ],
      },
    ],
  }
  assert.equal(askOn(call3, s), 0, 'log with 3 real options (3rd without desc) must match as 3 real options')

  // If the screen shows 3 options + "4. Type something else", own is 4 (not 3).
  const real3WithOwn = real3Screen.replace('    3. off\n', '    3. off\n    4. Type something else\n')
  const s4 = readAskScreen(real3WithOwn)
  assert.equal(s4.own, 4)
  assert.equal(s4.ownDraft, undefined)
  assert.equal(askOn(call3, s4), 0)
})

// 3. User screenshot scenario: shows structured card, pre-fills draft, shows terminal-draft hint.
await run('userShotRendersStructuredCardWithPrefilledDraftAndHint', () => {
  cardDrafts.clear()
  const s = readAskScreen(userShotScreen)
  assert.equal(s.kind, 'question')
  assert.equal(s.own, 3)
  assert.equal(s.ownDraft, '目前允许所有能跟 agent 对话的人，都可以创建计划任务')
  assert.equal(askOn(userShotCall, s), 0)

  const html = renderToStaticMarkup(
    React.createElement(AskPanel, {
      call: userShotCall,
      index: 0,
      shown: s,
      target: { key: 'k-shot', agent: 'claude', screen: async () => ({ text: userShotScreen, digest: 'd0' }), reply: async () => {}, fill: async () => {} },
      drive: () => {},
      busy: false,
      alive: () => true,
    }),
  )
  assert.ok(html.includes('目前允许所有能跟 agent 对话的人，都可以创建计划任务'), 'OwnBox input must be pre-filled with terminal draft')
  assert.ok(html.includes('own.terminalDraftHint'), 'card must show terminal draft hint')
})

// 4. Cursor on draft row + pick option 1: NEVER sends digit '1'; uses arrow keys + Enter!
await run('pickOption1FromDraftRowNeverSendsDigit', async () => {
  for (const [label, initialTxt, afterUpTxt] of [
    ['old-3', cap('old-3.txt'), cap('old-5.txt')],
    ['single-3', cap('single-3.txt'), cap('single-5.txt')],
    ['digit-3', cap('digit-3.txt'), cap('digit-3.txt').replace('    1. none', '  ❯ 1. none').replace('  ❯ 3. abc', '    3. abc').replace(' · ctrl+g to edit in Vim', '')],
    ['olddigit-3', cap('olddigit-3.txt'), cap('olddigit-3.txt').replace('  1. none', '❯ 1. none').replace('❯ 3. abc', '  3. abc').replace(' · ctrl+g to edit in Vim', '')],
  ]) {
    let cur = initialTxt
    let seq = 0
    const sent = []
    const target = {
      key: 'k',
      agent: 'claude',
      screen: async () => ({ text: cur, digest: `d${++seq}` }),
      reply: async (b) => {
        sent.push(b.keys)
        if (b.keys?.every((k) => k === 'up')) {
          cur = afterUpTxt
        } else if (b.keys?.includes('enter')) {
          cur = 'done\n'
        }
      },
    }
    const q0 = readAskScreen(initialTxt)
    assert.equal(q0.kind, 'question', `${label}: must parse`)
    await pickWithEnter(target, { text: initialTxt, digest: 'd0' }, q0, 1, { call: singleCall, index: 0 }, true)
    assert.ok(!sent.some((ks) => ks.includes('1')), `${label}: MUST NOT send digit '1' while cursor is on draft row; sent=${JSON.stringify(sent)}`)
    assert.deepEqual(sent, [['up', 'up'], ['enter']], `${label}: must move cursor up twice then press Enter`)
  }
})

// 5. Submit edited draft: sends Ctrl+U first to clear existing draft, then fill, then Enter!
await run('submitEditedDraftSendsCtrlUFirstThenFillThenEnter', async () => {
  for (const [label, initialTxt, clearedTxt, filledTemplate] of [
    [
      'old-3',
      cap('old-3.txt'),
      cap('old-0.txt').replace('❯ 1. none', '  1. none').replace('  3. Type something.', '❯ 3. Type something.'),
      (txt) => cap('old-3.txt').replace('allow everyone who can talk to the agent to create tasks', txt),
    ],
    [
      'wrap-3',
      cap('wrap-3.txt'),
      cap('digit-5.txt'),
      (txt) => cap('single-3.txt').replace('allow everyone who can talk to the agent to create tasks', txt),
    ],
  ]) {
    let cur = initialTxt
    let seq = 0
    const ops = []
    const nextText = 'only admins can create tasks'
    const target = {
      key: 'k',
      agent: 'claude',
      screen: async () => ({ text: cur, digest: `d${++seq}` }),
      reply: async (b) => {
        ops.push({ kind: 'reply', keys: b.keys })
        if (b.keys?.includes('ctrl+u')) {
          cur = clearedTxt
        } else if (b.keys?.includes('enter')) {
          cur = 'done\n'
        }
      },
      fill: async (b) => {
        ops.push({ kind: 'fill', text: b.text })
        cur = filledTemplate(b.text)
      },
    }
    await ownWords(target, { text: initialTxt, digest: 'd0' }, questionOwn(3), nextText, () => true)
    assert.deepEqual(
      ops,
      [
        { kind: 'reply', keys: ['ctrl+u'] },
        { kind: 'fill', text: nextText },
        { kind: 'reply', keys: ['enter'] },
      ],
      `${label}: must clear with ctrl+u before fill and enter`,
    )
  }
})

// 6. Multi-select with draft: toggling option 2 from row 3 moves cursor off row 3 first;
// submitting preserves [✔] audit log and other ticks.
await run('multiSelectDraftSafeToggleAndSubmit', async () => {
  const m3 = cap('multi-3.txt')
  const m4 = cap('multi-4.txt')
  const m4Ticked2 = m4.replace('❯ 2. [ ] Export', '❯ 2. [✔] Export')
  let cur = m3
  let seq = 0
  const sent = []
  const target = {
    key: 'k',
    agent: 'claude',
    screen: async () => ({ text: cur, digest: `d${++seq}` }),
    reply: async (b) => {
      sent.push(b.keys)
      if (b.keys?.every((k) => k === 'up')) {
        cur = m4
      } else if (b.keys?.length === 1 && b.keys[0] === '2') {
        cur = m4Ticked2
      } else if (b.keys?.every((k) => k === 'down')) {
        cur = m4Ticked2.replace('  ❯ 2. [✔] Export', '    2. [✔] Export').replace('       Submit', '  ❯    Submit')
      } else if (b.keys?.includes('enter')) {
        cur = 'submitted\n'
      }
    },
  }
  const q0 = readAskScreen(m3)
  assert.equal(q0.kind, 'question')
  assert.equal(q0.own, 3)
  assert.equal(q0.ownDraft, 'audit log')

  const afterToggle = await toggleTick(target, { text: m3, digest: 'd0' }, q0, 2, { call: multiCall, index: 0 })
  assert.deepEqual(sent, [['up'], ['2']], 'toggleTick must move cursor off draft row 3 before sending digit 2')
  const afterQ = readAskScreen(afterToggle.text)
  assert.equal(afterQ.kind, 'question')
  assert.equal(afterQ.options.find((o) => o.n === 2)?.ticked, true, 'option 2 must be ticked')
  assert.equal(afterQ.options.find((o) => o.n === 3)?.ticked, true, 'draft row 3 must remain ticked')

  sent.length = 0
  await submitMulti(target, afterToggle, afterQ, { call: multiCall, index: 0 })
  assert.deepEqual(sent, [['down', 'down'], ['enter']], 'submitMulti must navigate to Submit and press Enter')
})

// 7. Wrapped draft direct submit (ctrl+u -> fill long wrapped text -> Enter).
await run('wrappedDraftDirectSubmitClearsRefillsAndSubmits', async () => {
  for (const [label, initialTxt, clearedTxt] of [
    ['wrap-3', cap('wrap-3.txt'), cap('digit-5.txt')],
    [
      'oldwrap-3',
      cap('oldwrap-3.txt'),
      cap('old-0.txt').replace('❯ 1. none', '  1. none').replace('  3. Type something.', '❯ 3. Type something.'),
    ],
  ]) {
    let cur = initialTxt
    let seq = 0
    const ops = []
    const target = {
      key: 'k',
      agent: 'claude',
      screen: async () => ({ text: cur, digest: `d${++seq}` }),
      reply: async (b) => {
        ops.push({ kind: 'reply', keys: b.keys })
        if (b.keys?.includes('ctrl+u')) cur = clearedTxt
        else if (b.keys?.includes('enter')) cur = 'done\n'
      },
      fill: async (b) => {
        ops.push({ kind: 'fill', text: b.text })
        // Terminal re-wraps the pasted long draft back into the exact 2-line layout.
        cur = initialTxt
      },
    }
    await ownWords(target, { text: initialTxt, digest: 'd0' }, questionOwn(3), longDraft, () => true)
    assert.deepEqual(
      ops,
      [
        { kind: 'reply', keys: ['ctrl+u'] },
        { kind: 'fill', text: longDraft },
        { kind: 'reply', keys: ['enter'] },
      ],
      `${label}: wrapped direct submit must clear, fill, verify joined wrapped text, and press Enter`,
    )
  }
})

// 8. Multi-select edit and clear draft preserves other checkboxes and submits via Submit row.
await run('multiSelectEditAndClearDraftPreservesOtherTicks', async () => {
  const baseWith2 = cap('oldmulti-4.txt').replace('❯ 2. [ ] Export', '❯ 2. [✔] Export')
  const onRow3 = baseWith2
    .replace('❯ 2. [✔] Export', '  2. [✔] Export')
    .replace('  3. [✔] audit log', '❯ 3. [✔] audit log')
    .replace('Esc to cancel', 'ctrl+g to edit in Vim · Esc to cancel')
  const clearedRow3 = onRow3
    .replace('☒ Features', '☐ Features')
    .replace('❯ 3. [✔] audit log', '❯ 3. [ ] Type something')
  const filledRow3 = clearedRow3
    .replace('☐ Features', '☒ Features')
    .replace('❯ 3. [ ] Type something', '❯ 3. [✔] audit + alerts')
  const onSubmit = filledRow3
    .replace('❯ 3. [✔] audit + alerts', '  3. [✔] audit + alerts')
    .replace('     Submit', '❯    Submit')

  let cur = baseWith2
  let seq = 0
  const ops = []
  const target = {
    key: 'k',
    agent: 'claude',
    screen: async () => ({ text: cur, digest: `d${++seq}` }),
    reply: async (b) => {
      ops.push({ kind: 'reply', keys: b.keys })
      if (b.keys?.every((k) => k === 'down') && cur === baseWith2) cur = onRow3
      else if (b.keys?.includes('ctrl+u')) cur = clearedRow3
      else if (b.keys?.every((k) => k === 'down') && cur === filledRow3) cur = onSubmit
      else if (b.keys?.includes('enter')) cur = 'submitted\n'
    },
    fill: async (b) => {
      ops.push({ kind: 'fill', text: b.text })
      cur = filledRow3
    },
  }

  const afterOwn = await ownWords(target, { text: baseWith2, digest: 'd0' }, questionOwn(3, { multi: true, submit: false }), 'audit + alerts', () => true)
  const qAfter = readAskScreen(afterOwn.text)
  assert.equal(qAfter.kind, 'question')
  assert.equal(qAfter.options.find((o) => o.n === 2)?.ticked, true, 'option 2 tick must remain intact')
  assert.equal(qAfter.options.find((o) => o.n === 3)?.ticked, true, 'edited own row must be ticked')
  assert.equal(qAfter.ownDraft, 'audit + alerts')
  await submitMulti(target, afterOwn, qAfter, { call: multiCall, index: 0 })
  assert.deepEqual(ops, [
    { kind: 'reply', keys: ['down'] },
    { kind: 'reply', keys: ['ctrl+u'] },
    { kind: 'fill', text: 'audit + alerts' },
    { kind: 'reply', keys: ['down'] },
    { kind: 'reply', keys: ['enter'] },
  ])
})

// 9. Tabbed and log-assisted single-5 render AskPanel with pre-filled draft & hint.
await run('tabsAndSingle5RenderPrefilledDraftInCard', () => {
  cardDrafts.clear()
  for (const [file, call, wantDraft, expectTabs] of [
    ['tabs-3.txt', tabsCall, 'allow everyone', true],
    ['oldtabs-3.txt', tabsCall, 'allow everyone', true],
    ['single-5.txt', singleCall, 'allow everyone who can talk to the agent to create tasks', false],
    ['multi-3.txt', multiCall, 'audit log', false],
  ]) {
    const raw = cap(file)
    const s = readAskScreen(raw)
    assert.equal(s.kind, 'question', `${file}: must parse`)
    assert.equal(askOn(call, s), 0, `${file}: askOn must match`)
    const html = renderToStaticMarkup(
      React.createElement(AskPanel, {
        call,
        index: 0,
        shown: s,
        target: { key: `k-${file}`, agent: 'claude', screen: async () => ({ text: raw, digest: 'd0' }), reply: async () => {}, fill: async () => {} },
        drive: () => {},
        busy: false,
        alive: () => true,
      }),
    )
    assert.ok(html.includes(wantDraft), `${file}: rendered AskPanel must pre-fill draft ${wantDraft}`)
    assert.ok(html.includes('own.terminalDraftHint'), `${file}: rendered AskPanel must include terminal draft hint`)
    if (expectTabs) {
      assert.ok(html.includes('convo-ask-tabs'), `${file}: rendered AskPanel must show question tabs`)
    }
  }
})

if (failures.length) {
  console.error('FAILURES:\n' + failures.join('\n\n'))
  process.exit(1)
}
console.log('PASS: all ask-draft tests passed')
