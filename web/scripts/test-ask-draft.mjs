import assert from 'node:assert/strict'
import { existsSync, readdirSync, readFileSync } from 'node:fs'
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
const { AskPanel, OwnBox, askOn, cardDrafts, pickReview, pickWithEnter, resolveOwnRow, screenCall, submitMulti, toggleTick } = await import('../src/terminal/askCard.tsx')
const { ApiError } = await import('../src/api.ts')
const { Filled, NotAsShown, cursorRow, ownWords, permissionAmend, questionOwn } = await import('../src/terminal/ownWords.ts')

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
        { kind: 'reply', keys: ['ctrl+e', 'ctrl+u'] },
        { kind: 'fill', text: nextText },
        { kind: 'reply', keys: ['enter'] },
      ],
      `${label}: must clear with ctrl+e + ctrl+u before fill and enter`,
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
        { kind: 'reply', keys: ['ctrl+e', 'ctrl+u'] },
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
    { kind: 'reply', keys: ['ctrl+e', 'ctrl+u'] },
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
    const wantHint = s.newLayout && !s.multi ? 'own.terminalDraftNoteHint' : 'own.terminalDraftHint'
    assert.ok(html.includes(wantHint), `${file}: rendered AskPanel must include ${wantHint}`)
    if (expectTabs) {
      assert.ok(html.includes('convo-ask-tabs'), `${file}: rendered AskPanel must show question tabs`)
    }
  }
})

// ==================== Round 2 review regression tests ====================

// R2-1: New prompt replacing old prompt (instance_id changes) MUST stop immediately
// with ZERO subsequent keys/fills, and fill + reply MUST pin now.instance_id.
await run('r2-1-ownWordsPinsInstanceIdAndStopsOnSwap', async () => {
  const old3 = cap('old-3.txt')
  const cleared = cap('old-0.txt').replace('❯ 1. none', '  1. none').replace('  3. Type something.', '❯ 3. Type something.')
  const filled = old3.replace('allow everyone who can talk to the agent to create tasks', 'new answer')

  // 1a: Instance swapped before ctrl+u -> zero keys, zero fills.
  {
    const ops = []
    const target = {
      key: 'k',
      agent: 'claude',
      screen: async () => ({ text: old3, digest: 'd1', instance_id: 'toolu_NEW' }),
      reply: async (b) => { ops.push({ kind: 'reply', ...b }) },
      fill: async (b) => { ops.push({ kind: 'fill', ...b }) },
    }
    await assert.rejects(
      () => ownWords(target, { text: old3, digest: 'd0', instance_id: 'toolu_OLD' }, questionOwn(3), 'new answer'),
      (e) => e instanceof NotAsShown,
    )
    assert.deepEqual(ops, [], 'must send zero keys/fills when instance_id changed before ctrl+u')
  }

  // 1b: Instance swapped AFTER ctrl+u (before fill) -> zero fills, zero enters.
  {
    let cur = old3
    let curInst = 'toolu_OLD'
    const ops = []
    const target = {
      key: 'k',
      agent: 'claude',
      screen: async () => ({ text: cur, digest: 'd-' + ops.length, instance_id: curInst }),
      reply: async (b) => {
        ops.push({ kind: 'reply', keys: b.keys, instance_id: b.instance_id })
        if (b.keys?.includes('ctrl+u')) {
          cur = cleared
          curInst = 'toolu_NEW'
        }
      },
      fill: async (b) => { ops.push({ kind: 'fill', text: b.text, instance_id: b.instance_id }) },
    }
    await assert.rejects(() => ownWords(target, { text: old3, digest: 'd0', instance_id: 'toolu_OLD' }, questionOwn(3), 'new answer'))
    assert.deepEqual(ops, [{ kind: 'reply', keys: ['ctrl+e', 'ctrl+u'], instance_id: 'toolu_OLD' }], 'must not fill or press enter after instance swap')
  }

  // 1c: Instance swapped AFTER fill (before enter) -> zero enters.
  {
    let cur = old3
    let curInst = 'toolu_OLD'
    const ops = []
    const target = {
      key: 'k',
      agent: 'claude',
      screen: async () => ({ text: cur, digest: 'd-' + ops.length, instance_id: curInst }),
      reply: async (b) => {
        ops.push({ kind: 'reply', keys: b.keys, instance_id: b.instance_id })
        if (b.keys?.includes('ctrl+u')) cur = cleared
      },
      fill: async (b) => {
        ops.push({ kind: 'fill', text: b.text, instance_id: b.instance_id })
        cur = filled
        curInst = 'toolu_NEW'
      },
    }
    await assert.rejects(() => ownWords(target, { text: old3, digest: 'd0', instance_id: 'toolu_OLD' }, questionOwn(3), 'new answer'))
    assert.deepEqual(
      ops,
      [
        { kind: 'reply', keys: ['ctrl+e', 'ctrl+u'], instance_id: 'toolu_OLD' },
        { kind: 'fill', text: 'new answer', instance_id: 'toolu_OLD' },
      ],
      'must not press enter after instance swap post-fill, and fill must carry pinned instance_id',
    )
  }

  // 1d: permissionAmend also pins instance_id and stops with zero keys on swap.
  {
    const perm = [
      'Bash command',
      '  ls -la',
      'Do you want to proceed?',
      '❯ 1. Yes',
      '  2. No',
      'Esc to cancel · Tab to amend',
    ].join('\n')
    const ops = []
    const target = {
      key: 'k',
      agent: 'claude',
      screen: async () => ({ text: perm, digest: 'd1', instance_id: 'toolu_PERM_NEW' }),
      reply: async (b) => { ops.push({ kind: 'reply', ...b }) },
      fill: async (b) => { ops.push({ kind: 'fill', ...b }) },
    }
    await assert.rejects(
      () => ownWords(target, { text: perm, digest: 'd0', instance_id: 'toolu_PERM_OLD' }, permissionAmend(1, true), 'also check hidden files'),
      (e) => e instanceof NotAsShown,
    )
    assert.deepEqual(ops, [], 'permissionAmend must send zero keys when instance_id changed')
  }
})

// R2-2: Terminal draft edited (abc -> abc1) after user clicked card -> MUST stop,
// MUST NOT send ctrl+u to wipe abc1.
await run('r2-2-terminalDraftDriftRefusesClear', async () => {
  const clicked = cap('digit-3.txt') // draft: "abc"
  const drifted = cap('digit-4.txt') // draft: "abc1"
  const ops = []
  const target = {
    key: 'k',
    agent: 'claude',
    screen: async () => ({ text: drifted, digest: 'd1', instance_id: 'tu-1' }),
    reply: async (b) => { ops.push({ kind: 'reply', keys: b.keys }) },
    fill: async (b) => { ops.push({ kind: 'fill', text: b.text }) },
  }
  await assert.rejects(
    () => ownWords(target, { text: clicked, digest: 'd0', instance_id: 'tu-1' }, questionOwn(3), 'from card'),
    (e) => e instanceof NotAsShown,
  )
  assert.deepEqual(ops, [], 'must send ZERO keys when terminal draft changed from abc to abc1')
})

// R2-3: submitMulti MUST verify ticks + draft + instance_id before every step,
// after navigation onto Submit, and after 409 reflow; on drift, send ZERO enters.
await run('r2-3-submitMultiRefusesTickOrDraftOrInstanceDrift', async () => {
  const m4 = cap('multi-4.txt') // cursor on 2, [ ] Search, [ ] Export, [✔] audit log
  const onSubmitDriftedTick = m4
    .replace('    1. [ ] Search', '    1. [✔] Search')
    .replace('  ❯ 2. [ ] Export', '    2. [ ] Export')
    .replace('       Submit', '  ❯    Submit')
  const onSubmitDriftedDraft = m4
    .replace('  ❯ 2. [ ] Export', '    2. [ ] Export')
    .replace('    3. [✔] audit log', '    3. [✔] audit log2')
    .replace('       Submit', '  ❯    Submit')

  for (const [name, afterDown] of [
    ['tick-drift', onSubmitDriftedTick],
    ['draft-drift', onSubmitDriftedDraft],
  ]) {
    let cur = m4
    const sent = []
    const target = {
      key: 'k',
      agent: 'claude',
      screen: async () => ({ text: cur, digest: 'd-' + sent.length, instance_id: 'tu-m' }),
      reply: async (b) => {
        sent.push(b.keys)
        if (b.keys?.every((k) => k === 'down')) cur = afterDown
      },
    }
    const q0 = readAskScreen(m4)
    await assert.rejects(() => submitMulti(target, { text: m4, digest: 'd0', instance_id: 'tu-m' }, q0, { call: multiCall, index: 0 }))
    assert.deepEqual(sent, [['down', 'down']], `${name}: must NOT press Enter after ${name} on Submit`)
  }

  // Reflow 409 returning a different instance_id on submitMulti -> zero further keys.
  {
    const sent = []
    const target = {
      key: 'k',
      agent: 'claude',
      screen: async () => ({ text: m4, digest: 'd2', instance_id: 'tu-m-NEW' }),
      reply: async (b) => {
        sent.push(b.keys)
        throw new ApiError(409, 'screen_changed', 'changed')
      },
    }
    const q0 = readAskScreen(m4)
    await assert.rejects(() => submitMulti(target, { text: m4, digest: 'd0', instance_id: 'tu-m-OLD' }, q0, { call: multiCall, index: 0 }))
    assert.deepEqual(sent, [['down', 'down']], 'reflow with changed instance_id must stop without retrying')
  }

  // pickReview reflow with changed instance_id -> zero further keys.
  {
    const rev = [
      '────────────────────────────────────────',
      '←  ☒ A  ☒ B  ✔ Submit  →',
      '',
      'Review your answers',
      '  ● Q1?',
      '    → A1',
      '❯ 1. Submit answers',
      '  2. Cancel',
      'Enter to confirm · Esc to cancel',
    ].join('\n')
    const sent = []
    const target = {
      key: 'k',
      agent: 'claude',
      screen: async () => ({ text: rev, digest: 'd2', instance_id: 'tu-rev-NEW' }),
      reply: async (b) => {
        sent.push(b.keys)
        throw new ApiError(409, 'screen_changed', 'changed')
      },
    }
    await assert.rejects(() => pickReview(target, { text: rev, digest: 'd0', instance_id: 'tu-rev-OLD' }, 1))
    assert.deepEqual(sent, [['enter']], 'pickReview must not retry after instance_id changed on reflow')
  }
})

// R2-4: Chat history "❯ 3. ..." above active Ask dialog must NEVER be mistaken for cursor.
await run('r2-4-cursorScopedToActiveAskRegion', () => {
  const withHistory = [
    '❯ 3. echoed user list item in chat history',
    '● Sure, let me ask.',
    '',
    cap('old-0.txt'),
  ].join('\n')
  const cur = cursorRow(withHistory)
  assert.deepEqual(cur && { n: cur.n }, { n: 1 }, `cursorRow must ignore history ❯ 3. and find real cursor 1, got ${JSON.stringify(cur)}`)

  // Multi-select with Submit selected + history "❯ 3." above -> cursorRow must NOT return 3!
  const multiSubmit = cap('multi-4.txt')
    .replace('  ❯ 2. [ ] Export', '    2. [ ] Export')
    .replace('       Submit', '  ❯    Submit')
  const multiSubmitWithHistory = [
    '❯ 3. echoed user message',
    multiSubmit,
  ].join('\n')
  assert.equal(cursorRow(multiSubmitWithHistory), null, 'when Submit is selected, cursorRow must not pick up history ❯ 3.')
})

// R2-5: Wrapped long URL/word/emoji joining & seam-tolerant fill verification.
await run('r2-5-wrappedUrlAndEmojiJoinAndFillVerify', async () => {
  const url = 'https://example.com/deployments/2026/12/15/very-long-release-artifact-name-without-any-spaces/v2.1.347-alpha'
  // 80-col screen: indent 5 -> 75 cols available on line 1, remainder on line 2.
  const line1 = url.slice(0, 75)
  const line2 = url.slice(75)
  const urlScreen = [
    '─'.repeat(80),
    '  Ask · Endpoint',
    '',
    '  Which URL should we use?',
    '    1. Prod',
    '       Production cluster',
    '    2. Staging',
    '       Staging cluster',
    '  ❯ 3. ' + line1,
    '       ' + line2,
    '',
    '  ↑/↓ to navigate · enter to submit · ctrl+g to edit in Vim · esc to cancel',
  ].join('\n')
  const sUrl = readAskScreen(urlScreen)
  assert.equal(sUrl.kind, 'question')
  assert.equal(sUrl.own, 3)
  assert.equal(sUrl.ownDraft, url, `long URL filling line width must join without space, got ${JSON.stringify(sUrl.ownDraft)}`)

  // CJK + Latin at non-full wrap seam keeps space (ambiguous -> prefer space).
  const cjkLatinScreen = [
    '─'.repeat(80),
    '  Ask · Note',
    '',
    '  Add a note?',
    '    1. Yes',
    '    2. No',
    '  ❯ 3. 请确认以下内容',
    '       hello world',
    '',
    '  ↑/↓ to navigate · enter to submit · ctrl+g to edit in Vim · esc to cancel',
  ].join('\n')
  const sCjkLatin = readAskScreen(cjkLatinScreen)
  assert.equal(sCjkLatin.kind, 'question')
  assert.equal(sCjkLatin.own, 3)
  assert.equal(sCjkLatin.ownDraft, '请确认以下内容 hello world', `ambiguous CJK-Latin seam must keep space, got ${JSON.stringify(sCjkLatin.ownDraft)}`)

  // ownWords fill verification: long URL wrapped without space must match want verbatim,
  // while an intra-line mismatch must still fail!
  const clearedUrl = urlScreen.replace('  ❯ 3. ' + line1 + '\n       ' + line2, '  ❯ 3. Type something.')
  let cur = clearedUrl
  const ops = []
  const target = {
    key: 'k',
    agent: 'claude',
    screen: async () => ({ text: cur, digest: 'd-' + ops.length, instance_id: 'tu-url' }),
    reply: async (b) => {
      ops.push({ kind: 'reply', keys: b.keys })
      if (b.keys?.includes('enter')) cur = 'done\n'
    },
    fill: async (b) => {
      ops.push({ kind: 'fill', text: b.text })
      cur = urlScreen
    },
  }
  await ownWords(target, { text: clearedUrl, digest: 'd0', instance_id: 'tu-url' }, questionOwn(3), url)
  assert.deepEqual(ops, [{ kind: 'fill', text: url }, { kind: 'reply', keys: ['enter'] }], 'long URL wrap without space must pass fill verification')

  // Unmodified prefilled wrapped URL submitted from AskPanel -> NO ctrl+u, NO fill, direct enter!
  {
    const urlCall = {
      id: 'tu-url-card',
      name: 'AskUserQuestion',
      done: false,
      asks: [
        {
          header: 'Endpoint',
          question: 'Which URL should we use?',
          multi: false,
          options: [
            { label: 'Prod', description: 'Production cluster' },
            { label: 'Staging', description: 'Staging cluster' },
          ],
        },
      ],
    }
    let drivenRun = null
    let curScr = urlScreen
    const directOps = []
    const directTarget = {
      key: 'k-url-direct',
      agent: 'claude',
      screen: async () => ({ text: curScr, digest: 'd-' + directOps.length, instance_id: 'tu-url' }),
      reply: async (b) => {
        directOps.push({ kind: 'reply', keys: b.keys, instance_id: b.instance_id })
        if (b.keys?.includes('enter')) curScr = 'done\n'
      },
      fill: async (b) => { directOps.push({ kind: 'fill', text: b.text }) },
    }
    await pickWithEnter(directTarget, { text: urlScreen, digest: 'd0', instance_id: 'tu-url' }, sUrl, 3, { call: urlCall, index: 0 }, false, [line1, line2].join('\n'))
    assert.deepEqual(directOps, [{ kind: 'reply', keys: ['enter'], instance_id: 'tu-url' }], 'unmodified draft submits directly with Enter, zero ctrl+u/fill')

    // If terminal draft changed before Enter on reflow -> zero further keys!
    const driftedOps = []
    const driftedTarget = {
      key: 'k-url-drift',
      agent: 'claude',
      screen: async () => ({ text: urlScreen.replace(line2, line2 + '-extra'), digest: 'd2', instance_id: 'tu-url' }),
      reply: async (b) => {
        driftedOps.push(b.keys)
        throw new ApiError(409, 'screen_changed', 'changed')
      },
    }
    await assert.rejects(() =>
      pickWithEnter(driftedTarget, { text: urlScreen, digest: 'd0', instance_id: 'tu-url' }, sUrl, 3, { call: urlCall, index: 0 }, false, [line1, line2].join('\n')),
    )
    assert.deepEqual(driftedOps, [['enter']], 'drifted draft on reflow must not retry enter')
  }
})

// R2-6: OwnBox with preserveDirtyOnClear keeps user edits when external defaultValue clears,
// while preset-click callers without preserveDirtyOnClear still clear.
await run('r2-6-ownBoxPreserveDirtyOnClear', async () => {
  cardDrafts.clear()
  const { default: ReactDomServer } = await import('react-dom/server')
  void ReactDomServer
  // Direct source/hook check using a tiny stateful React hook runner on OwnBox
  const makeRunner = () => {
    const states = []
    const refs = []
    const effects = []
    let sIdx = 0
    let rIdx = 0
    let eIdx = 0
    const src = readFileSync(resolve(here, '..', 'src', 'terminal', 'askCard.tsx'), 'utf8')
    const sf = ts.createSourceFile('askCard.tsx', src, ts.ScriptTarget.ES2022, true, ts.ScriptKind.TSX)
    const node = sf.statements.find((st) => ts.isFunctionDeclaration(st) && st.name?.text === 'OwnBox')
    const js = ts.transpileModule(node.getText(sf).replace(/^export\s+/, ''), {
      compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.React },
    }).outputText
    const env = {
      React,
      t: (k) => k,
      cardDrafts,
      keepDraft: (m, k, v) => { if (!k) return; m.delete(k); if (v) m.set(k, v) },
      normalizeInlineText: (x) => x,
      ownOK: (x) => !!x.trim() && [...x].length <= 1000,
      useState(init) {
        const i = sIdx++
        if (i >= states.length) states.push(typeof init === 'function' ? init() : init)
        return [states[i], (v) => { states[i] = typeof v === 'function' ? v(states[i]) : v }]
      },
      useRef(init) {
        const i = rIdx++
        if (i >= refs.length) refs.push({ current: init })
        return refs[i]
      },
      useEffect(fn, deps) {
        const i = eIdx++
        const prev = effects[i]
        const changed = !prev || !deps || deps.some((d, k) => !Object.is(d, prev[k]))
        effects[i] = deps
        if (changed) fn()
      },
    }
    const OwnBoxFn = new Function('env', `with (env) {\n${js}\nreturn OwnBox\n}`)(env)
    return (props) => {
      sIdx = 0; rIdx = 0; eIdx = 0
      return OwnBoxFn(props)
    }
  }
  const findInput = (el) => {
    if (!el || typeof el !== 'object') return null
    if (el.type === 'input') return el
    const ch = el.props?.children
    for (const c of Array.isArray(ch) ? ch : [ch]) {
      const hit = findInput(c)
      if (hit) return hit
    }
    return null
  }
  // (a) preserveDirtyOnClear=true: user edits -> terminal refresh clears defaultValue -> user edit preserved!
  {
    const runBox = makeRunner()
    let tree = runBox({ label: 'Custom', busy: false, defaultValue: 'abc', preserveDirtyOnClear: true, keep: 'k-dirty', onGo: () => {} })
    let inp = findInput(tree)
    assert.equal(inp.props.value, 'abc')
    inp.props.onChange({ target: { value: 'my edited draft' } })
    tree = runBox({ label: 'Custom', busy: false, defaultValue: 'abc', preserveDirtyOnClear: true, keep: 'k-dirty', onGo: () => {} })
    assert.equal(findInput(tree).props.value, 'my edited draft')
    // External screen refresh clears defaultValue -> must NOT wipe dirty user edit!
    runBox({ label: 'Custom', busy: false, defaultValue: '', preserveDirtyOnClear: true, keep: 'k-dirty', onGo: () => {} })
    tree = runBox({ label: 'Custom', busy: false, defaultValue: '', preserveDirtyOnClear: true, keep: 'k-dirty', onGo: () => {} })
    assert.equal(findInput(tree).props.value, 'my edited draft', 'dirty user edit must survive external defaultValue clear')
  }
  // (b) preserveDirtyOnClear omitted (preset-option click): clearing defaultValue still clears!
  {
    const runBox = makeRunner()
    let tree = runBox({ label: 'Custom', busy: false, defaultValue: 'abc', onGo: () => {} })
    findInput(tree).props.onChange({ target: { value: 'typed' } })
    runBox({ label: 'Custom', busy: false, defaultValue: '', onGo: () => {} })
    tree = runBox({ label: 'Custom', busy: false, defaultValue: '', onGo: () => {} })
    assert.equal(findInput(tree).props.value, '', 'preset-click callers without preserveDirtyOnClear must still clear')
  }
})

// R2-7: Multi-select "Continue" button disables and refuses to send keys when draft exceeds 1000 runes.
await run('r2-7-multiSelectContinueChecksOwnOKLength', () => {
  cardDrafts.clear()
  const m3 = cap('multi-3.txt')
  const s3 = readAskScreen(m3)
  const overLimit = 'a'.repeat(1001)
  const keepKey = 'k-long tu-multi 0 own'
  cardDrafts.set(keepKey, overLimit)
  const html = renderToStaticMarkup(
    React.createElement(AskPanel, {
      call: multiCall,
      index: 0,
      shown: s3,
      target: { key: 'k-long', agent: 'claude', screen: async () => ({ text: m3, digest: 'd0' }), reply: async () => {}, fill: async () => {} },
      drive: () => {},
      busy: false,
      alive: () => true,
    }),
  )
  assert.ok(html.includes('own.tooLong'), 'must display own.tooLong warning')
  assert.match(html, /<button[^>]*class="btn btn-primary convo-ask-go"[^>]*disabled=""/, 'Continue button must be disabled when custom draft exceeds 1000 runes')
})

// R2-8: ask-multiselect-space-toggle.txt with option 3 ticked MUST NOT be treated as a draft,
// and resolveOwnRow with a 3-option log NEVER treats option 3 as own!
await run('r2-8-spaceToggleTickedLastOptionIsNotDraft', () => {
  const spaceToggle = readFileSync(resolve(here, '..', '..', 'testdata', 'screens', 'ask-multiselect-space-toggle.txt'), 'utf8')
  const ticked3 = spaceToggle.replace('  3. [ ] Telemetry', '  3. [✔] Telemetry')
  const s = readAskScreen(ticked3)
  assert.equal(s.kind, 'question')
  assert.equal(s.multi, true)
  assert.equal(s.own, undefined, `ticked real option 3 in ask-multiselect-space-toggle.txt must NOT be own, got own=${s.own}`)
  assert.equal(s.ownDraft, undefined)

  // Log-authoritative check: 3-option log + synthetic screen with own=3 -> resolveOwnRow returns {}!
  const threeOptCall = {
    id: 'tu-3opt',
    name: 'AskUserQuestion',
    done: false,
    asks: [{ header: 'Features', question: 'Which features?', multi: true, options: [{ label: 'A' }, { label: 'B' }, { label: 'C' }] }],
  }
  const fakeScreen = { ...s, own: 3, ownDraft: 'Telemetry' }
  assert.deepEqual(resolveOwnRow(fakeScreen, { call: threeOptCall, index: 0 }), {}, 'with 3-option log, row 3 must NEVER be treated as own')
})

// R2-9: Old corrald without reply_own_draft renders clear update notice instead of editable OwnBox when draft exists,
// and keeps normal OwnBox when no draft exists.
await run('r2-9-oldCorraldDraftShowsUpdateNoticeNotClearBox', () => {
  cardDrafts.clear()
  const sDraft = readAskScreen(cap('old-3.txt'))
  assert.equal(sDraft.kind, 'question')
  const htmlWithDraft = renderToStaticMarkup(
    React.createElement(AskPanel, {
      call: singleCall,
      index: 0,
      shown: sDraft,
      ownDraftCorraldOutdated: true,
      target: { key: 'k-oldc', agent: 'claude', screen: async () => ({ text: cap('old-3.txt'), digest: 'd0' }), reply: async () => {}, fill: async () => {} },
      drive: () => {},
      busy: false,
      alive: () => true,
    }),
  )
  assert.ok(htmlWithDraft.includes('allow everyone who can talk to the agent to create tasks'), 'draft text must still be shown')
  assert.ok(htmlWithDraft.includes('own.oldCorraldDraft'), 'must show old corrald update hint when draft exists')
  assert.ok(!htmlWithDraft.includes('own.useThis'), 'must not render clear/replace submit button when corrald lacks reply_own_draft')

  const sNoDraft = readAskScreen(cap('old-0.txt'))
  const htmlNoDraft = renderToStaticMarkup(
    React.createElement(AskPanel, {
      call: singleCall,
      index: 0,
      shown: sNoDraft,
      ownDraftCorraldOutdated: true,
      target: { key: 'k-oldc-0', agent: 'claude', screen: async () => ({ text: cap('old-0.txt'), digest: 'd0' }), reply: async () => {}, fill: async () => {} },
      drive: () => {},
      busy: false,
      alive: () => true,
    }),
  )
  assert.ok(htmlNoDraft.includes('own.useThis'), 'without draft, old corrald must keep normal OwnBox unchanged')
})

// R2-10: Single-select draft starting with "[ ] " must stay multi=false and keep "[ ] " in ownDraft.
await run('r2-10-singleSelectDraftStartingWithCheckboxNotMulti', () => {
  const scr = cap('single-3.txt').replace(
    'allow everyone who can talk to the agent to create tasks',
    '[ ] checklist item',
  )
  const s = readAskScreen(scr)
  assert.equal(s.kind, 'question')
  assert.equal(s.multi, false, 'single-select draft starting with "[ ] " must NOT be classified as multi-select')
  assert.equal(s.own, 3)
  assert.equal(s.ownDraft, '[ ] checklist item')
  assert.equal(askOn(singleCall, s), 0, 'singleCall must still match single-select draft starting with "[ ] "')
})

// ---------------------------------------------------------------------------
// Round 3 tests: realistic Claude Code wrapped-line Ctrl+U / Ctrl+E clearing
// and new-layout single-select draft note hint.
// ---------------------------------------------------------------------------

// Simulates real Claude Code 2.1.335 (old) & 2.1.347 (new) AskUserQuestion input:
// - Draft text wraps visually at `cols` columns (accounting for CJK 2-col width).
// - Tracks caret index inside `draft`.
// - On old layout, moving cursor away from row 3 and back puts caret in the
//   middle of visual line 1 (matching `.brief/real/clear.txt` lines 52-58).
// - `ctrl+e` moves caret to draft.length without changing text.
// - `ctrl+u` deletes ONLY from the start of the visual line containing `caret`
//   up to `caret` (not the entire wrapped draft!); no-op when already empty.
function makeRealDraftSim({ layout = 'new', multi = false, cols = 60, initialDraft, cursorRowInit = 3, instanceId = 'tu-r3', onBeforeClearBatch }) {
  const runeW = (ch) => {
    const cp = ch.codePointAt(0)
    if (cp >= 0x1100 && ((cp <= 0x115f) || cp === 0x2329 || cp === 0x232a || (cp >= 0x2e80 && cp <= 0xa4cf && cp !== 0x303f) || (cp >= 0xac00 && cp <= 0xd7a3) || (cp >= 0xf900 && cp <= 0xfaff) || (cp >= 0xfe10 && cp <= 0xfe6f) || (cp >= 0xff00 && cp <= 0xff60) || (cp >= 0xffe0 && cp <= 0xffe6) || (cp >= 0x20000 && cp <= 0x3fffd))) return 2
    return 1
  }
  const wrapText = (txt, avail) => {
    if (!txt) return [{ start: 0, end: 0, text: '' }]
    const chars = Array.from(txt)
    // Map codepoint index -> UTF-16 offset
    const offsets = [0]
    for (const c of chars) offsets.push(offsets[offsets.length - 1] + c.length)
    const lines = []
    let i = 0
    while (i < chars.length) {
      let w = 0
      let j = i
      let lastSpace = -1
      while (j < chars.length) {
        const cw = runeW(chars[j])
        if (w + cw > avail && j > i) break
        if (chars[j] === ' ') lastSpace = j
        w += cw
        j++
      }
      if (j < chars.length && lastSpace > i) {
        // Word-wrap at space
        const lineStr = chars.slice(i, lastSpace).join('')
        lines.push({ start: offsets[i], end: offsets[lastSpace + 1], text: lineStr })
        i = lastSpace + 1
      } else {
        const lineStr = chars.slice(i, j).join('')
        lines.push({ start: offsets[i], end: offsets[j], text: lineStr })
        i = j
      }
    }
    return lines
  }

  let draft = initialDraft
  let caret = initialDraft.length
  let curRow = cursorRowInit // 1, 2, 3, or 4 (Submit in multi)
  let submitted = false
  let digSeq = 1
  const avail = cols - (multi ? 9 : 5)
  const sent = []
  const rule = '─'.repeat(cols)
  const placeholder = layout === 'new' ? 'Type something else' : 'Type something.'

  const setCursorRow = (nextRow) => {
    const prevRow = curRow
    curRow = nextRow
    if (prevRow !== 3 && curRow === 3 && draft.length > 0) {
      if (layout === 'old') {
        const ls = wrapText(draft, avail)
        // Old 2.1.335 returns caret to middle of line 1
        caret = Math.max(1, Math.floor((ls[0]?.end ?? draft.length) / 2))
      } else {
        caret = draft.length
      }
    }
  }

  // If initialized on row 3 after simulated BACK on old layout, caller can pass cursorRowInit = 1
  const render = () => {
    if (submitted) return '❯ done\n● Answer recorded.'
    const header = layout === 'new' ? 'Ask · Members' : ' ☐ Members'
    const c = (n) => (curRow === n ? '❯ ' : '  ')
    const lines = [rule, header, '', '│ Once enabled, how far may ordinary members go?', '']
    if (multi) {
      lines.push(`${c(1)}1. [ ] none (Recommended)`)
      lines.push('     Only the owner can create scheduled tasks.')
      lines.push(`${c(2)}2. [ ] propose`)
      lines.push('     Members may propose; the owner confirms with a code.')
      if (!draft) {
        lines.push(`${c(3)}3. [ ] ${placeholder}`)
      } else {
        const wrapped = wrapText(draft, avail)
        lines.push(`${c(3)}3. [✔] ${wrapped[0].text}`)
        for (let k = 1; k < wrapped.length; k++) lines.push(`         ${wrapped[k].text}`)
      }
      lines.push(`${curRow === 4 ? '❯ ' : '  '}Submit`)
    } else {
      lines.push(`${c(1)}1. none (Recommended)`)
      lines.push('     Only the owner can create scheduled tasks.')
      lines.push(`${c(2)}2. propose`)
      lines.push('     Members may propose; the owner confirms with a code.')
      if (!draft) {
        lines.push(`${c(3)}3. ${placeholder}`)
      } else {
        const wrapped = wrapText(draft, avail)
        lines.push(`${c(3)}3. ${wrapped[0].text}`)
        for (let k = 1; k < wrapped.length; k++) lines.push(`     ${wrapped[k].text}`)
      }
    }
    if (layout === 'old') {
      lines.push(rule)
      lines.push('  4. Chat about this')
    }
    lines.push('')
    lines.push('Enter to select · ↑/↓ to navigate · ctrl+g to edit in Vim · Esc to cancel')
    return lines.join('\n')
  }

  let curScreen = () => ({ text: render(), digest: `d${digSeq}`, instance_id: instanceId })

  let clearBatches = 0
  const target = {
    key: `real-sim-${layout}-${multi ? 'm' : 's'}`,
    agent: 'claude',
    screen: async () => curScreen(),
    reply: async (b) => {
      sent.push({ kind: 'keys', keys: [...(b.keys ?? [])], instance_id: b.instance_id })
      const keys = b.keys ?? []
      if (keys.includes('ctrl+e') || keys.includes('ctrl+u')) {
        clearBatches++
        if (onBeforeClearBatch) {
          const override = onBeforeClearBatch(clearBatches, { getDraft: () => draft, setDraft: (d) => { draft = d; caret = d.length; digSeq++ } })
          if (override === 'skip') return
        }
      }
      for (const k of keys) {
        if (k === 'down') setCursorRow(Math.min(multi ? 4 : 3, curRow + 1))
        else if (k === 'up') setCursorRow(Math.max(1, curRow - 1))
        else if (k === 'ctrl+e') {
          if (curRow === 3) caret = draft.length
        } else if (k === 'ctrl+u') {
          if (curRow === 3 && draft.length > 0 && caret > 0) {
            const wrapped = wrapText(draft, avail)
            // Find the visual line containing `caret` (prefer line whose end === caret when at exact line end)
            let lineIdx = wrapped.length - 1
            for (let li = 0; li < wrapped.length; li++) {
              if (caret >= wrapped[li].start && caret <= wrapped[li].end) {
                lineIdx = li
                if (caret < wrapped[li].end) break
                // If caret === wrapped[li].end and not the last line, caret is at end of this line if next line doesn't start earlier
                break
              }
            }
            const ls = wrapped[lineIdx].start
            draft = draft.slice(0, ls) + draft.slice(caret)
            caret = ls
          }
        } else if (k === 'enter') {
          if ((multi && curRow === 4) || (!multi && curRow === 3)) submitted = true
        }
      }
      digSeq++
    },
    fill: async (b) => {
      sent.push({ kind: 'fill', text: b.text, instance_id: b.instance_id })
      if (curRow === 3) {
        draft = draft.slice(0, caret) + b.text + draft.slice(caret)
        caret += b.text.length
      }
      digSeq++
    },
  }

  return {
    target,
    sent,
    getDraft: () => draft,
    isSubmitted: () => submitted,
    lineCount: () => wrapText(draft, avail).length,
    screen: () => curScreen(),
  }
}

// R3-1a: 3-line wrapped English draft (2.1.347 new layout, cursor at end) -> replace & submit succeeds.
await run('r3-1a-wrappedEnglish3LinesNewLayoutEnd', async () => {
  const longEn = 'all members of the platform team may create scheduled tasks themselves but the owner must be told within one day'
  const sim = makeRealDraftSim({ layout: 'new', cols: 45, initialDraft: longEn, cursorRowInit: 3 })
  assert.ok(sim.lineCount() >= 3, `expected >= 3 wrapped lines, got ${sim.lineCount()}`)
  const now = sim.screen()
  await ownWords(sim.target, now, questionOwn(3), 'only admins')
  assert.equal(sim.getDraft(), 'only admins', `draft after replace = ${JSON.stringify(sim.getDraft())}`)
  assert.equal(sim.isSubmitted(), true)
  const clearReq = sim.sent.find((x) => x.kind === 'keys' && x.keys.includes('ctrl+u'))
  assert.ok(clearReq && clearReq.keys[0] === 'ctrl+e', `clear request must start with ctrl+e, got ${JSON.stringify(clearReq)}`)
})

// R3-1b: 3-line wrapped English draft (2.1.335 old layout, cursor starts on opt 1 -> moves down to row 3
// landing caret mid-line-1 like real 2.1.335 BACK) -> ctrl+e + ctrl+u clears completely and fills!
await run('r3-1b-wrappedEnglish3LinesOldLayoutBackMidLine1', async () => {
  const longEn = 'all members of the platform team may create scheduled tasks themselves but the owner must be told within one day'
  const sim = makeRealDraftSim({ layout: 'old', cols: 45, initialDraft: longEn, cursorRowInit: 1 })
  assert.ok(sim.lineCount() >= 3)
  const now = sim.screen()
  await ownWords(sim.target, now, questionOwn(3), 'only admins')
  assert.equal(sim.getDraft(), 'only admins', `old layout mid-line-1 caret must be cleared via ctrl+e + ctrl+u, got ${JSON.stringify(sim.getDraft())}`)
  assert.equal(sim.isSubmitted(), true)
})

// R3-1c: 3-line wrapped Chinese (CJK) draft, both cursor at end and cursor away-then-back.
await run('r3-1c-wrappedChinese3LinesBothCursorModes', async () => {
  const longZh = '允许所有平台团队成员自行创建定时任务但是必须在一个工作日内通知群主并记录在团队文档中供大家查阅'
  for (const [layout, cursorRowInit] of [['new', 3], ['old', 1]]) {
    const sim = makeRealDraftSim({ layout, cols: 38, initialDraft: longZh, cursorRowInit })
    assert.ok(sim.lineCount() >= 3, `${layout}: expected >= 3 wrapped CJK lines, got ${sim.lineCount()}`)
    await ownWords(sim.target, sim.screen(), questionOwn(3), '仅管理员可操作')
    assert.equal(sim.getDraft(), '仅管理员可操作', `${layout} CJK draft must be fully replaced`)
    assert.equal(sim.isSubmitted(), true)
  }
})

// R3-1d: 3-line wrapped URL draft, both cursor at end and cursor away-then-back.
await run('r3-1d-wrappedURL3LinesBothCursorModes', async () => {
  const longUrl = 'https://internal.example.com/deployments/staging/clusters/ap-east-1/namespaces/corral-system/secrets/bot-config-v2'
  for (const [layout, cursorRowInit] of [['new', 3], ['old', 1]]) {
    const sim = makeRealDraftSim({ layout, cols: 45, initialDraft: longUrl, cursorRowInit })
    assert.ok(sim.lineCount() >= 3, `${layout}: expected >= 3 wrapped URL lines, got ${sim.lineCount()}`)
    await ownWords(sim.target, sim.screen(), questionOwn(3), 'https://short.example.com/ok')
    assert.equal(sim.getDraft(), 'https://short.example.com/ok', `${layout} URL draft must be fully replaced`)
    assert.equal(sim.isSubmitted(), true)
  }
})

// R3-1e: Multi-select 3-line wrapped draft (cursor at end & away-then-back) -> clears, fills, submits.
await run('r3-1e-multiSelectWrapped3Lines', async () => {
  const longEn = 'enable audit log exports with automatic weekly rotation and retention alerts for platform operators'
  for (const [layout, cursorRowInit] of [['new', 3], ['old', 1]]) {
    const sim = makeRealDraftSim({ layout, multi: true, cols: 46, initialDraft: longEn, cursorRowInit })
    assert.ok(sim.lineCount() >= 3, `${layout} multi: expected >= 3 wrapped lines, got ${sim.lineCount()}`)
    const now = sim.screen()
    const afterFill = await ownWords(sim.target, now, questionOwn(3, { multi: true, submit: false }), 'audit log v2')
    assert.equal(sim.getDraft(), 'audit log v2', `${layout} multi draft must be fully replaced`)
    const qAfter = readAskScreen(afterFill.text)
    assert.equal(qAfter.kind, 'question')
    await submitMulti(sim.target, afterFill, qAfter)
    assert.equal(sim.isSubmitted(), true)
  }
})

// R3-1f: Very long 10+ line wrapped draft (> 8 lines, requires multiple batches of <= 9 keys each).
await run('r3-1f-veryLong10LineDraftMultiRoundClear', async () => {
  const tenLines = Array.from({ length: 12 }, (_, i) => `segment-${String(i + 1).padStart(2, '0')}-abcdefghij-klmnop`).join(' ')
  const sim = makeRealDraftSim({ layout: 'new', cols: 42, initialDraft: tenLines, cursorRowInit: 3 })
  assert.ok(sim.lineCount() >= 10, `expected >= 10 wrapped lines, got ${sim.lineCount()}`)
  await ownWords(sim.target, sim.screen(), questionOwn(3), 'replaced clean')
  assert.equal(sim.getDraft(), 'replaced clean')
  assert.equal(sim.isSubmitted(), true)
  const clearReqs = sim.sent.filter((x) => x.kind === 'keys' && x.keys.includes('ctrl+u'))
  assert.ok(clearReqs.length >= 10, `expected >= 10 single-ctrl+u clear rounds for 10+ line draft, got ${clearReqs.length}`)
  assert.deepEqual(clearReqs[0].keys, ['ctrl+e', 'ctrl+u'], 'first clear round must be [ctrl+e, ctrl+u]')
  for (let i = 1; i < clearReqs.length; i++) {
    assert.deepEqual(clearReqs[i].keys, ['ctrl+u'], `subsequent clear round #${i} must be [ctrl+u]`)
  }
})

// R3-1g: User types in terminal mid-clear (after round 1 shortens, draft changes/grows instead of shortening)
// -> stops immediately with Filled and ZERO further keys sent!
await run('r3-1g-userTypesMidClearStopsWithZeroFurtherKeys', async () => {
  const tenLines = Array.from({ length: 12 }, (_, i) => `segment-${String(i + 1).padStart(2, '0')}-abcdefghij-klmnop`).join(' ')
  let sentAtUserEdit = -1
  const sim = makeRealDraftSim({
    layout: 'new',
    cols: 42,
    initialDraft: tenLines,
    cursorRowInit: 3,
    onBeforeClearBatch: (batchNum, ctx) => {
      if (batchNum === 2) {
        // Simulate user typing into the terminal between round 1 and round 2!
        ctx.setDraft(ctx.getDraft() + ' USER_TYPED_EXTRA')
        sentAtUserEdit = sim.sent.length
        return 'skip'
      }
    },
  })
  // Actually inject user typing RIGHT AFTER round 1's screen is read? Even cleaner:
  // wrap target.screen so on the read right before round 2, user has typed into the draft.
  let clearCount = 0
  let userInjected = false
  const origReply = sim.target.reply
  const origScreen = sim.target.screen
  let simDraftOverride = null
  const sim2 = makeRealDraftSim({ layout: 'new', cols: 42, initialDraft: tenLines, cursorRowInit: 3 })
  const wrappedTarget = {
    ...sim2.target,
    reply: async (b) => {
      if (b.keys?.includes('ctrl+u')) clearCount++
      await sim2.target.reply(b)
      if (clearCount === 1) {
        // After round 1 cleared 8 lines, simulate user typing new text in terminal before next poll!
        await sim2.target.fill({ text: ' USER_NEW_WORDS', instance_id: 'tu-r3' })
        // Remove the synthetic fill entry from sim2.sent so sim2.sent reflects only ownWords' actions
        sim2.sent.pop()
        userInjected = true
        sentAtUserEdit = sim2.sent.length
      }
    },
  }
  await assert.rejects(() => ownWords(wrappedTarget, sim2.screen(), questionOwn(3), 'replacement'), Filled)
  assert.equal(userInjected, true)
  assert.equal(sim2.sent.length, sentAtUserEdit, `must send ZERO further keys after user typed mid-clear, got ${JSON.stringify(sim2.sent.slice(sentAtUserEdit))}`)
  assert.equal(sim2.isSubmitted(), false)
  void sim; void origReply; void origScreen; void simDraftOverride
})

// R3-1h: Stuck clear (ctrl+e + ctrl+u does not shorten draft at all) -> stops with Filled and ZERO fill/enter keys.
await run('r3-1h-stuckClearStopsWithFilled', async () => {
  const sim = makeRealDraftSim({
    layout: 'new',
    cols: 45,
    initialDraft: 'first line of text here and second line of text here and third line of text',
    cursorRowInit: 3,
    onBeforeClearBatch: () => 'skip',
  })
  await assert.rejects(() => ownWords(sim.target, sim.screen(), questionOwn(3), 'replacement'), Filled)
  assert.equal(sim.sent.length, 1, `must stop after first non-shortening clear batch, got ${JSON.stringify(sim.sent)}`)
  assert.equal(sim.isSubmitted(), false)
})

// R3-2: New layout (2.1.347) sets newLayout=true and shows the note warning on single-select drafts
// (including old corrald read-only draft), while old layout (2.1.335/337) and multi-select keep the original hint.
await run('r3-2-newLayoutSingleDraftShowsNoteHint', () => {
  cardDrafts.clear()
  const sNew = readAskScreen(cap('single-3.txt'))
  const sNewTabs = readAskScreen(cap('tabs-3.txt'))
  const sOld = readAskScreen(cap('old-3.txt'))
  const sOldTabs = readAskScreen(cap('oldtabs-3.txt'))
  const sMultiNew = readAskScreen(cap('multi-3.txt'))

  assert.equal(sNew.kind, 'question')
  assert.equal(sNew.newLayout, true, 'single-3.txt (2.1.347) must set newLayout=true')
  assert.equal(sNewTabs.kind, 'question')
  assert.equal(sNewTabs.newLayout, true, 'tabs-3.txt (2.1.347) must set newLayout=true')
  assert.equal(sOld.kind, 'question')
  assert.ok(!sOld.newLayout, 'old-3.txt (2.1.337) must NOT set newLayout')
  assert.equal(sOldTabs.kind, 'question')
  assert.ok(!sOldTabs.newLayout, 'oldtabs-3.txt (2.1.337) must NOT set newLayout')

  const renderPanel = (shown, call, outdated = false) =>
    renderToStaticMarkup(
      React.createElement(AskPanel, {
        call,
        index: 0,
        shown,
        ownDraftCorraldOutdated: outdated,
        target: { key: 'k-r3-2', agent: 'claude', screen: async () => ({ text: '', digest: 'd0' }), reply: async () => {}, fill: async () => {} },
        drive: () => {},
        busy: false,
        alive: () => true,
      }),
    )

  const htmlNewSingle = renderPanel(sNew, singleCall, false)
  assert.ok(htmlNewSingle.includes('own.terminalDraftNoteHint'), 'new layout single-select draft must use own.terminalDraftNoteHint')
  assert.ok(!htmlNewSingle.includes('own.terminalDraftHint'), 'new layout single-select draft must replace old hint')

  const htmlNewSingleOldCorrald = renderPanel(sNew, singleCall, true)
  assert.ok(htmlNewSingleOldCorrald.includes('own.oldCorraldDraftNote'), 'new layout single-select draft on old corrald must use own.oldCorraldDraftNote')

  const htmlOldSingle = renderPanel(sOld, singleCall, false)
  assert.ok(htmlOldSingle.includes('own.terminalDraftHint'), 'old layout single-select draft must keep own.terminalDraftHint')
  assert.ok(!htmlOldSingle.includes('own.terminalDraftNoteHint'), 'old layout must NOT show note hint')

  const htmlOldSingleOldCorrald = renderPanel(sOld, singleCall, true)
  assert.ok(htmlOldSingleOldCorrald.includes('own.oldCorraldDraft'), 'old layout on old corrald must keep own.oldCorraldDraft')
  assert.ok(!htmlOldSingleOldCorrald.includes('own.oldCorraldDraftNote'), 'old layout on old corrald must NOT show note hint')

  const htmlMultiNew = renderPanel(sMultiNew, multiCall, false)
  assert.ok(htmlMultiNew.includes('own.terminalDraftHint'), 'multi-select on new layout must keep own.terminalDraftHint (not single-select note hint)')
  assert.ok(!htmlMultiNew.includes('own.terminalDraftNoteHint'), 'multi-select must NOT show single-select note hint')
})

// ---------------------------------------------------------------------------
// Round 4 tests: narrow-screen corpus (36/46/52/72/100 cols), 3-line footers,
// Chat-about-this cursor, and wrap-equivalent draft comparison across cursor move.
// ---------------------------------------------------------------------------

const narrowDir = resolve(here, '..', '..', 'internal', 'convo', 'testdata', 'ask-draft-narrow')
const narrowCap = (name) => readFileSync(resolve(narrowDir, name), 'utf8')

await run('r4-1-narrowCorpus184FixturesAllParseAsQuestion', () => {
  const files = readdirSync(narrowDir).filter((f) => f.endsWith('.txt')).sort()
  assert.ok(files.length >= 150, `expected >= 150 narrow fixtures, got ${files.length}`)
  const wantLong347 = 'abc all members of the platform team may create scheduled tasks themselves but the owner must be told by message within one working day and may stop any task at once'
  const wantLong335 = 'all members of the platform team may create scheduled tasks themselves but the owner must be told by message within one working day and may stop any task at onceabc'

  for (const f of files) {
    const raw = narrowCap(f)
    const s = readAskScreen(raw)
    assert.equal(s.kind, 'question', `${f}: expected kind=question, got ${s.kind}`)
    assert.equal(s.options.length, 3, `${f}: expected 3 options, got ${s.options.length}`)
    const is347 = f.startsWith('2.1.347-')
    const isMulti = f.includes('-multi-')
    assert.equal(s.multi, isMulti, `${f}: multi mismatch`)

    const curOpt = s.options.find((o) => o.cursor)?.n
    if (f.includes('-0-open')) {
      assert.equal(curOpt, 1, `${f}: cursor must be on opt 1`)
    } else if (f.includes('-1-opt2') || f.includes('-4-off-short') || f.includes('-6-off-long')) {
      assert.equal(curOpt, 2, `${f}: cursor must be on opt 2`)
    } else if (f.includes('-2-own-empty') || f.includes('-3-own-short') || f.includes('-5-own-long')) {
      assert.equal(curOpt, 3, `${f}: cursor must be on opt 3`)
      assert.equal(s.own, 3, `${f}: own must be 3 when cursor is on own row`)
    } else if (f.includes('-7-after-own')) {
      assert.equal(curOpt, undefined, `${f}: no regular option should have cursor on 7-after-own`)
      if (isMulti) {
        assert.equal(s.submit?.cursor, true, `${f}: multi 7-after-own must have submit.cursor=true`)
      } else {
        assert.equal(s.chat?.cursor, true, `${f}: legacy 7-after-own must have chat.cursor=true`)
      }
    }

    if (isMulti) {
      const wantTick3 =
        f.includes('-3-own-short') || f.includes('-4-off-short') || f.includes('-5-own-long') || f.includes('-6-off-long') || f.includes('-7-after-own')
      assert.equal(!!s.options[2].ticked, wantTick3, `${f}: opt 3 ticked mismatch`)
    }

    if (s.own === 3) {
      if (f.includes('-0-open') || f.includes('-1-opt2') || f.includes('-2-own-empty')) {
        assert.equal(s.ownDraft, undefined, `${f}: empty draft state must not have ownDraft`)
      } else if (f.includes('-3-own-short') || f.includes('-4-off-short')) {
        assert.equal(s.ownDraft, 'abc', `${f}: short ownDraft mismatch`)
      } else if (f.includes('-5-own-long') || f.includes('-6-off-long') || f.includes('-7-after-own')) {
        assert.equal(s.ownDraft, is347 ? wantLong347 : wantLong335, `${f}: long ownDraft mismatch`)
      }
    }
    // Never leak wrapped footer words ("esc to" / "cancel") into option labels or drafts
    for (const o of s.options) {
      assert.ok(!/\besc to\b|\bcancel\b/i.test(o.label + ' ' + (o.desc ?? '')), `${f}: footer leaked into opt ${o.n}: ${JSON.stringify(o)}`)
    }
  }
})

await run('r4-2-negativeConfirmFooterMenusNotQuestion', () => {
  const rule = '─'.repeat(52)
  const cases = [
    ['permission', [rule, 'Bash command', '  rm -rf /tmp/demo', 'Do you want to proceed?', '❯ 1. Yes', '  2. No', '', '  enter to confirm · esc to cancel'].join('\n')],
    ['trust', [rule, 'Do you trust the files in this folder?', '❯ 1. Yes, proceed', '  2. No, exit', '', '  enter to confirm · esc to cancel'].join('\n')],
    ['plan', [rule, 'Ready to code?', 'Would you like to proceed?', '❯ 1. Yes, auto-accept edits', '  2. Manually approve edits', '  3. Tell Claude what to change', '', '  enter to confirm · esc to cancel'].join('\n')],
    ['model', [rule, 'Select model', '❯ 1. Sonnet', '  2. Opus', '', '  enter to confirm · esc to cancel'].join('\n')],
  ]
  for (const [name, raw] of cases) {
    const s = readAskScreen(raw)
    assert.notEqual(s.kind, 'question', `negative ${name} with "enter to confirm · esc to cancel" must NOT parse as question`)
  }
})

await run('r4-3-narrowWrapShiftDirectSubmitAndReplace', async () => {
  for (const w of ['36', '46', '52', '72', '100']) {
    // (a) Single-select: 6-off-long -> down -> 5-own-long (wrap shifts!) -> direct Enter AND replace
    const sOff = narrowCap(`2.1.347-${w}-single-6-off-long.txt`)
    const sOn = narrowCap(`2.1.347-${w}-single-5-own-long.txt`)
    const qOff = readAskScreen(sOff)
    assert.equal(qOff.kind, 'question', `single ${w} off must parse`)
    const logRef = { call: singleCall, index: 0 }

    // Direct unmodified submit via pickWithEnter
    {
      let cur = sOff
      let seq = 0
      const ops = []
      const target = {
        key: `r4-s-direct-${w}`,
        agent: 'claude',
        screen: async () => ({ text: cur, digest: `d${++seq}`, instance_id: 'tu-wrap' }),
        reply: async (b) => {
          ops.push(b.keys)
          if (b.keys?.every((k) => k === 'down')) cur = sOn
          else if (b.keys?.includes('enter')) cur = '❯ done\n● Recorded.\n'
        },
        fill: async () => {},
      }
      const res = await pickWithEnter(target, { text: sOff, digest: 'd0', instance_id: 'tu-wrap' }, qOff, 3, logRef)
      assert.ok(res.text.includes('Recorded.'), `single ${w} direct submit must finish`)
      assert.deepEqual(ops, [['down'], ['enter']], `single ${w} direct submit keys`)
    }

    // Replace via ownWords (down -> ctrl+e + ctrl+u's -> fill -> enter)
    {
      const emptyOn = narrowCap(`2.1.347-${w}-single-2-own-empty.txt`)
      const filledOn = emptyOn.replace('Type something else', 'new concise answer')
      let cur = sOff
      let seq = 0
      const ops = []
      const target = {
        key: `r4-s-replace-${w}`,
        agent: 'claude',
        screen: async () => ({ text: cur, digest: `d${++seq}`, instance_id: 'tu-wrap' }),
        reply: async (b) => {
          ops.push({ kind: 'keys', keys: b.keys })
          if (b.keys?.every((k) => k === 'down')) cur = sOn
          else if (b.keys?.includes('ctrl+u')) cur = emptyOn
          else if (b.keys?.includes('enter')) cur = '❯ done\n● Recorded.\n'
        },
        fill: async (b) => {
          ops.push({ kind: 'fill', text: b.text })
          cur = filledOn
        },
      }
      await ownWords(target, { text: sOff, digest: 'd0', instance_id: 'tu-wrap' }, questionOwn(3), 'new concise answer')
      assert.equal(ops[0].keys.join(','), 'down', `single ${w} replace must move down first`)
      assert.equal(ops[1].keys[0], 'ctrl+e', `single ${w} replace must clear with ctrl+e+ctrl+u`)
      assert.equal(ops[ops.length - 1].keys.join(','), 'enter', `single ${w} replace must finish with enter`)
    }

    // Genuine content drift on 5-own-long MUST still stop with NotAsShown and ZERO further keys!
    {
      const tamperedOn = sOn.replace('at once', 'at once X')
      let cur = sOff
      let seq = 0
      const ops = []
      const target = {
        key: `r4-s-drift-${w}`,
        agent: 'claude',
        screen: async () => ({ text: cur, digest: `d${++seq}`, instance_id: 'tu-wrap' }),
        reply: async (b) => {
          ops.push(b.keys)
          if (b.keys?.every((k) => k === 'down')) cur = tamperedOn
        },
        fill: async () => { ops.push(['FILL_SHOULD_NOT_RUN']) },
      }
      await assert.rejects(
        () => ownWords(target, { text: sOff, digest: 'd0', instance_id: 'tu-wrap' }, questionOwn(3), 'new concise answer'),
        NotAsShown,
      )
      assert.deepEqual(ops, [['down']], `single ${w} genuine drift must stop after down with zero clear/fill/enter`)
    }

    // (b) Multi-select: 6-off-long -> down -> 5-own-long (wrap shifts!) -> replace + submitMulti
    const mOff = narrowCap(`2.1.347-${w}-multi-6-off-long.txt`)
    const mOn = narrowCap(`2.1.347-${w}-multi-5-own-long.txt`)
    const mEmpty = narrowCap(`2.1.347-${w}-multi-2-own-empty.txt`)
    const mFilled = mEmpty.replace('[ ] Type something else', '[✔] audit v2')
    const mSub = mFilled.replace('❯ 3. [✔] audit v2', '  3. [✔] audit v2').replace('       Submit', '  ❯    Submit')
    {
      let cur = mOff
      let seq = 0
      const ops = []
      const target = {
        key: `r4-m-replace-${w}`,
        agent: 'claude',
        screen: async () => ({ text: cur, digest: `d${++seq}`, instance_id: 'tu-mwrap' }),
        reply: async (b) => {
          ops.push({ kind: 'keys', keys: b.keys })
          if (b.keys?.every((k) => k === 'down')) {
            if (cur === mOff) cur = mOn
            else if (cur === mFilled) cur = mSub
          } else if (b.keys?.includes('ctrl+u')) cur = mEmpty
          else if (b.keys?.includes('enter')) cur = '❯ done\n● Recorded.\n'
        },
        fill: async (b) => {
          ops.push({ kind: 'fill', text: b.text })
          cur = mFilled
        },
      }
      const afterFill = await ownWords(target, { text: mOff, digest: 'd0', instance_id: 'tu-mwrap' }, questionOwn(3, { multi: true, submit: false }), 'audit v2')
      const qAfter = readAskScreen(afterFill.text)
      assert.equal(qAfter.kind, 'question', `multi ${w} after fill must parse`)
      await submitMulti(target, afterFill, qAfter, { call: multiCall, index: 0 })
      assert.equal(ops[ops.length - 1].keys.join(','), 'enter', `multi ${w} must finish with enter on Submit`)
    }
  }
})

await run('r4-4-legacyChatAboutThisCursorActions', async () => {
  const sChat = narrowCap('2.1.335-52-tabs-7-after-own.txt')
  const sOwn = narrowCap('2.1.335-52-tabs-5-own-long.txt')
  const sOpt1 = sOwn
    .replace('  1. none (Recommended)', '❯ 1. none (Recommended)')
    .replace('❯ 3.  all members', '  3.  all members')
  const sEmpty = narrowCap('2.1.335-52-tabs-2-own-empty.txt')
  const sFilled = sEmpty.replace('Type something.', 'custom v2')
  const qChat = readAskScreen(sChat)
  assert.equal(qChat.kind, 'question')
  assert.equal(qChat.chat?.cursor, true)
  const logRef = { call: tabsCall, index: 0 }

  // (a) Select option 1 from Chat about this -> 3x up -> enter
  {
    let cur = sChat
    let seq = 0
    const ops = []
    const target = {
      key: 'r4-chat-opt1',
      agent: 'claude',
      screen: async () => ({ text: cur, digest: `d${++seq}`, instance_id: 'tu-chat' }),
      reply: async (b) => {
        ops.push(b.keys)
        if (b.keys?.join(',') === 'up,up,up') cur = sOpt1
        else if (b.keys?.includes('enter')) cur = '❯ done\n● Recorded.\n'
      },
    }
    await pickWithEnter(target, { text: sChat, digest: 'd0', instance_id: 'tu-chat' }, qChat, 1, logRef)
    assert.deepEqual(ops, [['up', 'up', 'up'], ['enter']], 'from Chat about this to opt 1 must send 3 ups then enter')
  }

  // (b) Unmodified direct submit of row 3 from Chat about this -> 1x up -> enter
  {
    let cur = sChat
    let seq = 0
    const ops = []
    const target = {
      key: 'r4-chat-direct',
      agent: 'claude',
      screen: async () => ({ text: cur, digest: `d${++seq}`, instance_id: 'tu-chat' }),
      reply: async (b) => {
        ops.push(b.keys)
        if (b.keys?.join(',') === 'up') cur = sOwn
        else if (b.keys?.includes('enter')) cur = '❯ done\n● Recorded.\n'
      },
    }
    await pickWithEnter(target, { text: sChat, digest: 'd0', instance_id: 'tu-chat' }, qChat, 3, logRef)
    assert.deepEqual(ops, [['up'], ['enter']], 'from Chat about this to row 3 direct submit must send 1 up then enter')
  }

  // (c) Replace row 3 from Chat about this -> 1x up -> ctrl+e+ctrl+u's -> fill -> enter
  {
    let cur = sChat
    let seq = 0
    const ops = []
    const target = {
      key: 'r4-chat-replace',
      agent: 'claude',
      screen: async () => ({ text: cur, digest: `d${++seq}`, instance_id: 'tu-chat' }),
      reply: async (b) => {
        ops.push({ kind: 'keys', keys: b.keys })
        if (b.keys?.join(',') === 'up') cur = sOwn
        else if (b.keys?.includes('ctrl+u')) cur = sEmpty
        else if (b.keys?.includes('enter')) cur = '❯ done\n● Recorded.\n'
      },
      fill: async (b) => {
        ops.push({ kind: 'fill', text: b.text })
        cur = sFilled
      },
    }
    await ownWords(target, { text: sChat, digest: 'd0', instance_id: 'tu-chat' }, questionOwn(3), 'custom v2')
    assert.deepEqual(ops[0], { kind: 'keys', keys: ['up'] }, 'from Chat about this ownWords must move up 1 first')
    assert.equal(ops[1].keys[0], 'ctrl+e')
    assert.equal(ops[ops.length - 1].keys.join(','), 'enter')
  }
})

// ---------------------------------------------------------------------------
// Round 5 (second code review) tests
// ---------------------------------------------------------------------------

await run('r5-1-pickOtherOptionChecksDraftAndStopsOnDrift', async () => {
  const sOnShort = narrowCap('2.1.347-52-single-3-own-short.txt')
  const sOffShort = narrowCap('2.1.347-52-single-4-off-short.txt')
  const sOffMutated = sOffShort.replace('3. abc', '3. abcd')
  assert.notEqual(sOffMutated, sOffShort)

  const q0 = readAskScreen(sOnShort)
  assert.equal(q0.kind, 'question')
  const logRef = {
    call: {
      id: 'toolu_r5_1',
      name: 'AskUserQuestion',
      asks: [
        {
          header: 'Members',
          question: q0.question,
          options: [
            { label: 'none (Recommended)', description: 'Only the owner can create scheduled tasks.' },
            { label: 'propose', description: 'Members may propose; the owner confirms with a code.' },
          ],
        },
      ],
    },
    index: 0,
  }

  // (a) Single-select picking option 2 while cursor starts on row 3 ("abc"):
  // draft changes to "abcd" during navigation -> MUST throw NotAsShown and NEVER send enter!
  {
    let cur = sOnShort
    let seq = 0
    const sent = []
    const target = {
      key: 'r5-1-drift',
      agent: 'claude',
      screen: async () => ({ text: cur, digest: `d${++seq}`, instance_id: 'tu-r5-1' }),
      reply: async (b) => {
        sent.push(b.keys)
        if (b.keys?.join(',') === 'up') cur = sOffMutated
      },
    }
    await assert.rejects(
      () => pickWithEnter(target, { text: sOnShort, digest: 'd0', instance_id: 'tu-r5-1' }, q0, 2, logRef),
      NotAsShown,
      'pickWithEnter must stop with NotAsShown when terminal draft drifts during navigation to another option',
    )
    assert.deepEqual(sent, [['up']], 'must NOT send enter after draft drifted')
  }

  // (b) 409 screen_changed reflow retry when draft drifted -> refuses without sending enter
  {
    let seq = 0
    const sent = []
    const target = {
      key: 'r5-1-reflow-drift',
      agent: 'claude',
      screen: async () => ({ text: sOffMutated, digest: `d${++seq}`, instance_id: 'tu-r5-1b' }),
      reply: async (b) => {
        sent.push(b.keys)
        throw new ApiError(409, 'screen_changed', 'screen changed')
      },
    }
    const qOff = readAskScreen(sOffShort)
    await assert.rejects(
      () => pickWithEnter(target, { text: sOffShort, digest: 'd0', instance_id: 'tu-r5-1b' }, qOff, 2, logRef),
      (e) => e instanceof ApiError && e.code === 'screen_changed',
    )
    assert.equal(sent.length, 1, 'must not retry enter after reflow screen shows mutated draft')
  }

  // (c) Wrap-only reflow while moving from row 3 to option 2 (52-single-5 -> 52-single-6) MUST still succeed
  {
    const sOnLong = narrowCap('2.1.347-52-single-5-own-long.txt')
    const sOffLong = narrowCap('2.1.347-52-single-6-off-long.txt')
    const qOnLong = readAskScreen(sOnLong)
    let cur = sOnLong
    let seq = 0
    const sent = []
    const target = {
      key: 'r5-1-wrap-ok',
      agent: 'claude',
      screen: async () => ({ text: cur, digest: `d${++seq}`, instance_id: 'tu-r5-1c' }),
      reply: async (b) => {
        sent.push(b.keys)
        if (b.keys?.join(',') === 'up') cur = sOffLong
        else if (b.keys?.includes('enter')) cur = '❯ done\n● Recorded.\n'
      },
    }
    await pickWithEnter(target, { text: sOnLong, digest: 'd0', instance_id: 'tu-r5-1c' }, qOnLong, 2, logRef)
    assert.deepEqual(sent, [['up'], ['enter']], 'wrap-only reflow on draft row must still allow picking option 2')
  }
})

await run('r5-2-singleCtrlUPerRequestAnd40RoundCap', async () => {
  const longText = 'alpha beta gamma delta epsilon zeta eta theta iota kappa lambda mu nu xi omicron pi rho sigma tau'
  const sim = makeRealDraftSim({ layout: 'new', cols: 40, initialDraft: longText, cursorRowInit: 3 })
  await ownWords(sim.target, sim.screen(), questionOwn(3), 'fresh answer')
  const clearOps = sim.sent.filter((s) => s.kind === 'keys' && (s.keys.includes('ctrl+u') || s.keys.includes('ctrl+e')))
  assert.ok(clearOps.length >= 2, `multi-line draft must take >=2 single-ctrl+u requests, got ${clearOps.length}`)
  assert.deepEqual(clearOps[0].keys, ['ctrl+e', 'ctrl+u'], 'first clear request must be exactly [ctrl+e, ctrl+u]')
  for (let i = 1; i < clearOps.length; i++) {
    assert.deepEqual(clearOps[i].keys, ['ctrl+u'], `subsequent clear request #${i} must be exactly [ctrl+u]`)
  }

  // Cap at 40 rounds when draft never empties (e.g. >40 visual lines) -> throws Filled, never calls fill/enter
  const hugeDraft = Array.from({ length: 45 }, (_, i) => `line${String(i).padStart(2, '0')}word`).join(' ')
  const simHuge = makeRealDraftSim({ layout: 'new', cols: 22, initialDraft: hugeDraft, cursorRowInit: 3 })
  await assert.rejects(() => ownWords(simHuge.target, simHuge.screen(), questionOwn(3), 'short'), Filled)
  const hugeClears = simHuge.sent.filter((s) => s.kind === 'keys' && s.keys.includes('ctrl+u'))
  assert.equal(hugeClears.length, 40, `must cap clear attempts at 40 rounds, got ${hugeClears.length}`)
  assert.ok(!simHuge.sent.some((s) => s.kind === 'fill'), 'must not fill after hitting 40-round cap')
})

function makeAskPanelRunner() {
  const states = []
  const refs = []
  const effects = []
  let sIdx = 0
  let rIdx = 0
  let eIdx = 0
  const src = readFileSync(resolve(here, '..', 'src', 'terminal', 'askCard.tsx'), 'utf8')
  const sf = ts.createSourceFile('askCard.tsx', src, ts.ScriptTarget.ES2022, true, ts.ScriptKind.TSX)
  const decls = ['flat', 'sameQ', 'Unsure', 'at', 'resolveOwnRow', 'rawRowKey', 'wrapEquivRaw', 'answerStateOf', 'sameAnswerState', 'AskPanel']
  const js = decls
    .map((name) => {
      const node = sf.statements.find(
        (st) =>
          ((ts.isFunctionDeclaration(st) || ts.isClassDeclaration(st)) && st.name?.text === name) ||
          (ts.isVariableStatement(st) && st.declarationList.declarations.some((d) => d.name.getText(sf) === name)),
      )
      if (!node) throw new Error(`missing decl ${name} in askCard.tsx`)
      return ts.transpileModule(node.getText(sf).replace(/^export\s+/, ''), {
        compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.React },
      }).outputText
    })
    .join('\n')
  const env = {
    React,
    ApiError,
    NotAsShown,
    askOn,
    readAskScreen,
    sameLoose: (a, b) => String(a || '').trim() === String(b || '').trim(),
    sameWords: (a, b) => String(a || '').trim() === String(b || '').trim(),
    askOptionMatches: () => true,
    askQuestionMatches: () => true,
    withAlive: (t) => t,
    t: (k) => k,
    cardDrafts,
    normalizeInlineText: (x) => String(x || ''),
    ownOK: (x) => !!String(x || '').trim() && [...String(x || '')].length <= 1000,
    ownWords,
    questionOwn,
    pickWithEnter,
    toggleTick,
    submitMulti,
    OwnBox: (props) => React.createElement('div', { 'data-ownbox': '1', ...props }),
    ToTerminal: () => React.createElement('button', { type: 'button', className: 'convo-ask-there' }, 'Terminal'),
    useState(init) {
      const i = sIdx++
      if (i >= states.length) states.push(typeof init === 'function' ? init() : init)
      return [states[i], (v) => { states[i] = typeof v === 'function' ? v(states[i]) : v }]
    },
    useRef(init) {
      const i = rIdx++
      if (i >= refs.length) refs.push({ current: init })
      return refs[i]
    },
    useEffect(fn, deps) {
      const i = eIdx++
      const prev = effects[i]
      const changed = !prev || !deps || deps.some((d, k) => !Object.is(d, prev[k]))
      effects[i] = deps
      if (changed) fn()
    },
  }
  const AskPanelFn = new Function('env', `with (env) {\n${js}\nreturn AskPanel\n}`)(env)
  return (props) => {
    sIdx = 0
    rIdx = 0
    eIdx = 0
    return AskPanelFn(props)
  }
}

await run('r5-3-multiCardRestoredCacheSubmitsEditedText', async () => {
  const multiTxt = cap('multi-3.txt')
  const q = readAskScreen(multiTxt)
  assert.equal(q.kind, 'question')
  const call = {
    id: 'toolu_r5_3_cache',
    name: 'AskUserQuestion',
    asks: [
      {
        header: 'Features',
        question: 'Which features should be on at launch?',
        multi: true,
        options: [
          { label: 'Search', description: 'Full-text search' },
          { label: 'Export', description: 'CSV export' },
        ],
      },
    ],
  }
  const keepKey = 'k-r5-3 toolu_r5_3_cache 0 own'
  cardDrafts.set(keepKey, 'edited after switch')
  try {
    let cur = multiTxt
    let seq = 0
    const ops = []
    const target = {
      key: 'k-r5-3',
      agent: 'claude',
      screen: async () => ({ text: cur, digest: `d${++seq}`, instance_id: 'tu-r5-3' }),
      reply: async (b) => {
        ops.push({ kind: 'keys', keys: b.keys })
        if (b.keys?.includes('ctrl+u')) {
          cur = multiTxt.replace('❯ 3. [✔] audit log', '❯ 3. [ ] Type something else')
        } else if (b.keys?.join(',') === 'down') {
          cur = cur
            .replace('❯ 3. [✔] edited after switch', '  3. [✔] edited after switch')
            .replace('     Submit', '❯    Submit')
        } else if (b.keys?.includes('enter')) {
          cur = '❯ done\n● Recorded.\n'
        }
      },
      fill: async (b) => {
        ops.push({ kind: 'fill', text: b.text })
        cur = cur.replace('❯ 3. [ ] Type something else', `❯ 3. [✔] ${b.text}`)
      },
    }
    let drivenRun = null
    const drive = (fn) => {
      drivenRun = fn
    }
    const runPanel = makeAskPanelRunner()
    const tree = runPanel({
      call,
      index: 0,
      shown: q,
      target,
      drive,
      busy: false,
      alive: () => true,
    })
    const findNode = (el, pred) => {
      if (!el || typeof el !== 'object') return null
      if (pred(el)) return el
      const ch = el.props?.children
      if (Array.isArray(ch)) {
        for (const c of ch) {
          const hit = findNode(c, pred)
          if (hit) return hit
        }
      } else if (ch) {
        return findNode(ch, pred)
      }
      return null
    }
    const goBtn = findNode(tree, (n) => n.type === 'button' && String(n.props?.className || '').includes('convo-ask-go'))
    assert.ok(goBtn && typeof goBtn.props.onClick === 'function', 'must find Continue button')
    goBtn.props.onClick()
    assert.ok(drivenRun, 'clicking Continue must invoke drive')
    await drivenRun({ text: multiTxt, digest: 'd0', instance_id: 'tu-r5-3' })
    assert.ok(
      ops.some((o) => o.kind === 'fill' && o.text === 'edited after switch'),
      `clicking Continue after cache restore MUST clear & fill restored draft, got ops=${JSON.stringify(ops)}`,
    )
  } finally {
    cardDrafts.delete(keepKey)
  }
})

await run('r5-5-scrolledHeaderMultiConfirmFooterAndNegatives', () => {
  // Crop the top header ("Ask · Features" + question) off narrow 2.1.347 multi-select screens
  // where cursor is on row 3 (own draft) or Submit row and footer is "enter to confirm · ...".
  for (const w of [36, 46, 52, 72]) {
    for (const st of ['5-own-long', '7-after-own']) {
      const full = narrowCap(`2.1.347-${w}-multi-${st}.txt`)
      const lines = full.split('\n')
      const opt1Idx = lines.findIndex((l) => /^\s*(?:❯\s*)?1\.\s+\[[ ✔]\]/.test(l))
      assert.ok(opt1Idx > 0, `expected option 1 in ${w}-multi-${st}`)
      const cropped = lines.slice(opt1Idx).join('\n')
      const parsed = readAskScreen(cropped)
      assert.equal(parsed.kind, 'question', `cropped ${w}-multi-${st} must still parse as question (got ${parsed.kind})`)
      assert.equal(parsed.multi, true, `cropped ${w}-multi-${st} must be multi=true`)
      assert.ok(parsed.submit, `cropped ${w}-multi-${st} must keep submit row`)
    }
  }

  // Negative: cropped non-checkbox menu with "enter to confirm · esc to cancel" MUST stay unknown!
  const nonCheckboxConfirm = [
    '❯ 1. Yes',
    '  2. No',
    '     Submit',
    '',
    '  enter to confirm · esc to cancel',
  ].join('\n')
  assert.equal(readAskScreen(nonCheckboxConfirm).kind, 'unknown', 'non-checkbox menu with enter to confirm must remain unknown')

  const oneCheckboxConfirm = [
    '  1. Allow once',
    '❯ 2. [✔] Allow always',
    '     Submit',
    '',
    '  enter to confirm · esc to cancel',
  ].join('\n')
  assert.equal(readAskScreen(oneCheckboxConfirm).kind, 'unknown', 'single-checkbox menu with enter to confirm must remain unknown')
})

await run('r5-6-singleSelectBracketPrefixSpaceChangeStops', async () => {
  const baseSingle = cap('single-3.txt').replace('❯ 3. allow everyone who can talk to the agent to create tasks', '❯ 3. [x] done')
  const mutatedSingle = baseSingle.replace('❯ 3. [x] done', '❯ 3. [x]done')
  assert.notEqual(baseSingle, mutatedSingle)

  const ops = []
  let seq = 0
  const target = {
    key: 'r5-6-single-bracket',
    agent: 'claude',
    screen: async () => ({ text: mutatedSingle, digest: `d${++seq}`, instance_id: 'tu-r5-6' }),
    reply: async (b) => {
      ops.push(b.keys)
    },
    fill: async (b) => {
      ops.push(['fill', b.text])
    },
  }
  await assert.rejects(
    () => ownWords(target, { text: baseSingle, digest: 'd0', instance_id: 'tu-r5-6' }, questionOwn(3), 'replacement'),
    NotAsShown,
    'single-select draft changing "[x] done" -> "[x]done" MUST refuse with NotAsShown',
  )
  assert.equal(ops.length, 0, `must send ZERO keys when single-select "[x] done" changed to "[x]done", got ${JSON.stringify(ops)}`)
})

await run('r5-7-oldSemanticCorraldWithDraftDisablesCard', async () => {
  const findAll = (el, pred, out = []) => {
    if (!el || typeof el !== 'object') return out
    if (pred(el)) out.push(el)
    const ch = el.props?.children
    if (Array.isArray(ch)) for (const c of ch) findAll(c, pred, out)
    else if (ch) findAll(ch, pred, out)
    return out
  }

  // (a) Single-select WITH draft + ownDraftCorraldSemOutdated=true -> all option buttons disabled!
  const sSingle = narrowCap('2.1.347-52-single-3-own-short.txt')
  const qSingle = readAskScreen(sSingle)
  const callSingle = {
    id: 'toolu_r5_7_s',
    asks: [{ question: 'Once enabled, how far may ordinary members go?', options: [{ label: 'none (Recommended)' }, { label: 'propose' }] }],
  }
  const dummyTarget = { key: 'k-r5-7', agent: 'claude', screen: async () => ({ text: sSingle, digest: 'd0' }), reply: async () => {}, fill: async () => {} }
  const treeSingleDisabled = makeAskPanelRunner()({
    call: callSingle,
    index: 0,
    shown: qSingle,
    target: dummyTarget,
    drive: () => {},
    busy: false,
    alive: () => true,
    ownDraftCorraldOutdated: true,
    ownDraftCorraldSemOutdated: true,
  })
  const optBtnsDisabled = findAll(treeSingleDisabled, (n) => n.type === 'button' && String(n.props?.className || '').includes('convo-ask-opt'))
  assert.equal(optBtnsDisabled.length, 2)
  assert.ok(optBtnsDisabled.every((b) => b.props.disabled === true), 'all single-select option buttons must be disabled on old semantic corrald with draft')

  // (b) Multi-select WITH draft + ownDraftCorraldSemOutdated=true -> option buttons AND Continue button disabled!
  const sMulti = cap('multi-3.txt')
  const qMulti = readAskScreen(sMulti)
  const callMulti = {
    id: 'toolu_r5_7_m',
    asks: [{ question: 'Which features should be on at launch?', multi: true, options: [{ label: 'Search' }, { label: 'Export' }] }],
  }
  const treeMultiDisabled = makeAskPanelRunner()({
    call: callMulti,
    index: 0,
    shown: qMulti,
    target: dummyTarget,
    drive: () => {},
    busy: false,
    alive: () => true,
    ownDraftCorraldOutdated: true,
    ownDraftCorraldSemOutdated: true,
  })
  const multiOptBtns = findAll(treeMultiDisabled, (n) => n.type === 'button' && String(n.props?.className || '').includes('convo-ask-opt'))
  const goBtns = findAll(treeMultiDisabled, (n) => n.type === 'button' && String(n.props?.className || '').includes('convo-ask-go'))
  assert.equal(multiOptBtns.length, 2)
  assert.ok(multiOptBtns.every((b) => b.props.disabled === true), 'all multi-select option buttons must be disabled on old semantic corrald with draft')
  assert.equal(goBtns.length, 1)
  assert.equal(goBtns[0].props.disabled, true, 'multi-select Continue button must be disabled on old semantic corrald with draft')

  // (c) Without draft + ownDraftCorraldSemOutdated=true -> option buttons remain enabled!
  const sNoDraft = narrowCap('2.1.347-52-single-0-open.txt')
  const qNoDraft = readAskScreen(sNoDraft)
  const treeNoDraft = makeAskPanelRunner()({
    call: callSingle,
    index: 0,
    shown: qNoDraft,
    target: dummyTarget,
    drive: () => {},
    busy: false,
    alive: () => true,
    ownDraftCorraldOutdated: true,
    ownDraftCorraldSemOutdated: true,
  })
  const optBtnsEnabled = findAll(treeNoDraft, (n) => n.type === 'button' && String(n.props?.className || '').includes('convo-ask-opt'))
  assert.ok(optBtnsEnabled.every((b) => !b.props.disabled), 'without draft, option buttons must remain enabled')

  // (d) Older non-semantic corrald (ownDraftCorraldOutdated=true, ownDraftCorraldSemOutdated=false) WITH draft -> options remain enabled!
  const treeOldNonSem = makeAskPanelRunner()({
    call: callSingle,
    index: 0,
    shown: qSingle,
    target: dummyTarget,
    drive: () => {},
    busy: false,
    alive: () => true,
    ownDraftCorraldOutdated: true,
    ownDraftCorraldSemOutdated: false,
  })
  const optBtnsOldNonSem = findAll(treeOldNonSem, (n) => n.type === 'button' && String(n.props?.className || '').includes('convo-ask-opt'))
  assert.ok(optBtnsOldNonSem.every((b) => !b.props.disabled), 'non-semantic older corrald keeps option buttons enabled')
})

// Review2 Item 11: multi-select submitMulti already navigated cursor (e.g. two
// Downs onto Submit), then Enter returns 409 check_failed -> MUST NOT report
// check_failed ("nothing was sent"); must report partial_sent with keys_sent=2.
await run('r3-item11-submitMultiNavThenCheckFailedReportsPartialSent', async () => {
  const m4 = cap('multi-4.txt')
  const onSubmit = m4
    .replace('  ❯ 2. [ ] Export', '    2. [ ] Export')
    .replace('       Submit', '  ❯    Submit')
  let cur = m4
  const sent = []
  const target = {
    key: 'k',
    agent: 'claude',
    screen: async () => ({ text: cur, digest: 'd-' + sent.length, instance_id: 'tu-m' }),
    reply: async (b) => {
      sent.push(b.keys)
      if (b.keys?.every((k) => k === 'down')) {
        cur = onSubmit
        return
      }
      throw new ApiError(409, 'check_failed', 'could not verify the agent in this pane; nothing was sent')
    },
  }
  const q0 = readAskScreen(m4)
  await assert.rejects(
    () => submitMulti(target, { text: m4, digest: 'd0', instance_id: 'tu-m' }, q0, { call: multiCall, index: 0 }),
    (err) =>
      err instanceof ApiError &&
      err.code === 'partial_sent' &&
      err.extra?.keys_sent === 2 &&
      err.extra?.stage === 'before_enter' &&
      err.extra?.detail === 'check_failed',
  )
  assert.deepEqual(sent, [['down', 'down'], ['enter']])
})

if (failures.length) {
  console.error('FAILURES:\n' + failures.join('\n\n'))
  process.exit(1)
}
console.log('PASS: all ask-draft tests passed')
