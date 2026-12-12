import assert from 'node:assert/strict'
import { readdirSync, readFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

// Node 20+ runnable regression tests for strict AskUserQuestion matching
// (break-only whitespace, label/description boundary & indent, active-tab
// binding, and full parity over all testdata/prompt-wrap AskUserQuestion fixtures).

const here = dirname(fileURLToPath(import.meta.url))
const readSrc = (rel) => readFileSync(resolve(here, rel), 'utf8')
const toDataUrl = (source) => {
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
    },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

const screenDecorUrl = toDataUrl(readSrc('../src/terminal/screenDecor.ts'))
const wrapWidthUrl = toDataUrl(readSrc('../src/terminal/wrapWidth.ts'))
const askScreenUrl = toDataUrl(
  readSrc('../src/terminal/askScreen.ts')
    .replace("'./screenDecor'", JSON.stringify(screenDecorUrl))
    .replace("'./wrapWidth'", JSON.stringify(wrapWidthUrl)),
)
const menuUrl = toDataUrl(readSrc('../src/terminal/menu.ts').replace("'./screenDecor'", JSON.stringify(screenDecorUrl)))
const { askOptionMatches, askQuestionMatches, askRowsMatch, readAskScreen, sameWords } = await import(askScreenUrl)
const { question: menuQuestion } = await import(menuUrl)
const { WRAP_WIDE_RANGES, WRAP_ZERO_WIDTH_RANGES, wrapRuneWidth, wrapWidth } = await import(wrapWidthUrl)

const askCardSrc = readSrc('../src/terminal/askCard.tsx')
const askCardFile = ts.createSourceFile('askCard.tsx', askCardSrc, ts.ScriptTarget.ES2022, true, ts.ScriptKind.TSX)
const transpileDecl = (name) => {
  const node = askCardFile.statements.find(
    (s) =>
      (ts.isFunctionDeclaration(s) && s.name?.text === name) ||
      (ts.isVariableStatement(s) && s.declarationList.declarations.some((d) => ts.isIdentifier(d.name) && d.name.text === name)),
  )
  assert.ok(node, `expected declaration ${name}`)
  const raw = node.getText(askCardFile).replace(/^export\s+/, '')
  return ts.transpileModule(raw, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
}

const askOn = new Function(
  'env',
  `with (env) {\n${transpileDecl('askOn')}\nreturn askOn\n}`,
)({ askOptionMatches, askQuestionMatches, sameWords })

// 1. Break-only whitespace matching (intra-line exact, cross-row flexible).
for (const [rows, want, expected] of [
  [['约 10-15', '分钟'], '约 10-15 分钟', true],
  [['约 10-15', '分钟'], '约 10-15分钟', true],
  [['Is it a', 'part?'], 'Is it apart?', true],
  [['foo', 'bar'], 'foo   bar', true],
  [['foo ', '  bar'], 'foo   bar', true],
  [['a  b', ' c'], 'a  b  c', true],
  [['Use PostgreSQL', 'or SQLite?'], 'Use PostgreSQL\nor SQLite?', true],
  [['Para 1.', 'Para 2.'], 'Para 1.\n\nPara 2.', true],
  [['Use a part?   '], 'Use a part?', true],
  [['Use a part?'], 'Use apart?', false],
  [['Use apart?'], 'Use a part?', false],
  [['Is it a part?'], 'Is it apart?', false],
  [['Is it apart?'], 'Is it a part?', false],
  [['Use  a part?'], 'Use a part?', false],
  [['Use a part?'], 'Use  a part?', false],
  [['a b\tc'], 'a b c', false],
  [['a  b', ' c'], 'a b  c', false],
  [['Use PostgreSQL or SQLite?'], 'Use PostgreSQL\nor SQLite?', false],
]) {
  assert.equal(askRowsMatch(rows, want), expected, `askRowsMatch(${JSON.stringify(rows)}, ${JSON.stringify(want)})`)
}

// 2. Option label/description boundary on 2.1.345-40x40-ask-longopt & indent-separated rows.
const wrapDir = resolve(here, '..', '..', 'internal', 'convo', 'testdata', 'prompt-wrap')
const longoptVis = readFileSync(join(wrapDir, '2.1.345-40x40-ask-longopt-visible.txt'), 'utf8')
const longoptIn = JSON.parse(readFileSync(join(wrapDir, '2.1.345-40x40-ask-longopt-input.json'), 'utf8'))
const sLong = readAskScreen(longoptVis)
assert.equal(sLong.kind, 'question')

const makeLongCall = (label0, desc0) => ({
  id: 'toolu_longopt',
  name: 'AskUserQuestion',
  asks: longoptIn.input.questions.map((q, qi) => ({
    header: q.header,
    question: q.question,
    multi: !!q.multiSelect,
    options: q.options.map((o, oi) =>
      qi === 0 && oi === 0 ? { label: label0, description: desc0 } : { label: o.label, description: o.description },
    ),
  })),
})

assert.equal(
  askOn(makeLongCall('In the existing PostgreSQL database next to the user tables', 'One backup covers everything'), sLong),
  0,
  'genuine 2.1.345-40x40-ask-longopt must match',
)
assert.equal(
  askOn(makeLongCall('In the existing PostgreSQL', 'database next to the user tables One backup covers everything'), sLong),
  -1,
  'boundary shifted to row 1 must be rejected',
)
assert.equal(
  askOn(makeLongCall('In the existing PostgreSQL database next to the user', 'tables One backup covers everything'), sLong),
  -1,
  'boundary shifted to row 2 must be rejected',
)
assert.equal(
  askOn(makeLongCall('In the existing PostgreSQL database next to the user tables One backup covers everything', ''), sLong),
  -1,
  'label swallowing description must be rejected',
)
assert.equal(
  askOn(makeLongCall('In the existing PostgreSQL database next to the user tables One', 'backup covers everything'), sLong),
  -1,
  'mid-line label/description split must be rejected',
)

const indentedOpt = {
  n: 1,
  label: 'Alpha bravo charlie delta echo',
  cursor: true,
  rows: ['Alpha bravo charlie delta echo', 'foxtrot golf hotel india juliet', 'Kilo lima mike november oscar'],
  rowIndents: [7, 7, 9],
}
assert.equal(
  askOptionMatches(
    indentedOpt,
    { label: 'Alpha bravo charlie delta echo foxtrot golf hotel india juliet', description: 'Kilo lima mike november oscar' },
    { screenCols: 40 },
  ),
  true,
  'indent-aligned split must match',
)
assert.equal(
  askOptionMatches(
    indentedOpt,
    { label: 'Alpha bravo charlie delta echo', description: 'foxtrot golf hotel india juliet Kilo lima mike november oscar' },
    { screenCols: 40 },
  ),
  false,
  'split crossing indent transition must be rejected',
)

// 3. Multi-question active tab + intra-line space binding.
const twoCall = {
  id: 'toolu_part',
  name: 'AskUserQuestion',
  asks: [
    {
      header: 'First',
      question: 'Use a part?',
      multi: false,
      options: [
        { label: 'Alpha', description: 'First choice' },
        { label: 'Beta', description: 'Second choice' },
      ],
    },
    {
      header: 'Second',
      question: 'Use apart?',
      multi: false,
      options: [
        { label: 'Gamma', description: 'Third choice' },
        { label: 'Delta', description: 'Fourth choice' },
      ],
    },
  ],
}
const makeTwoScreen = (tabBar, qText, o1, d1, o2, d2) =>
  [
    '────────────────────────────────────────────────',
    tabBar,
    '',
    '  ' + qText,
    '  ❯ 1. ' + o1,
    '       ' + d1,
    '    2. ' + o2,
    '       ' + d2,
    '    3. Type something else',
    '',
    '  enter to select · esc to cancel',
  ].join('\n')

assert.equal(askOn(twoCall, readAskScreen(makeTwoScreen('← ☐ Second →', 'Use a part?', 'Gamma', 'Third choice', 'Delta', 'Fourth choice'))), -1)
assert.equal(askOn(twoCall, readAskScreen(makeTwoScreen('  Ask  First   \x1b[7mSecond\x1b[0m   Submit', 'Use a part?', 'Gamma', 'Third choice', 'Delta', 'Fourth choice'))), -1)
assert.equal(askOn(twoCall, readAskScreen(makeTwoScreen('  Ask  First   \x1b[7mSecond\x1b[0m   Submit', 'Use a part?', 'Alpha', 'First choice', 'Beta', 'Second choice'))), -1)
assert.equal(askOn(twoCall, readAskScreen(makeTwoScreen('  Ask  First   \x1b[48;2;40;80;160mSecond\x1b[0m   Submit', 'Use apart?', 'Gamma', 'Third choice', 'Delta', 'Fourth choice'))), 1)
assert.equal(askOn(twoCall, readAskScreen(makeTwoScreen('  Ask  \x1b[7mFirst\x1b[0m   Second   Submit', 'Use a part?', 'Alpha', 'First choice', 'Beta', 'Second choice'))), 0)
assert.equal(askOn(twoCall, readAskScreen(makeTwoScreen('  Ask  First   Second   \x1b[7mSubmit\x1b[0m', 'Use apart?', 'Gamma', 'Third choice', 'Delta', 'Fourth choice'))), -1)

// 4. All AskUserQuestion fixtures in testdata/prompt-wrap must match cleanly (0 false rejections).
const wrapInputs = readdirSync(wrapDir).filter((f) => f.endsWith('-input.json')).sort()
let askFixtureCount = 0
for (const f of wrapInputs) {
  const c = JSON.parse(readFileSync(join(wrapDir, f), 'utf8'))
  if (c.tool !== 'AskUserQuestion') continue
  askFixtureCount++
  const vis = readFileSync(join(wrapDir, f.replace('-input.json', '-visible.txt')), 'utf8')
  const s = readAskScreen(vis)
  assert.equal(s.kind, 'question', `${f}: expected question screen, got ${s.kind}`)
  const call = {
    id: 'wrap-' + f,
    name: 'AskUserQuestion',
    asks: (c.input.questions ?? []).map((q) => ({
      header: q.header,
      question: q.question,
      multi: !!q.multiSelect,
      options: (q.options ?? []).map((o) => ({ label: o.label, description: o.description })),
    })),
  }
  assert.ok(askOn(call, s) >= 0, `${f}: own AskUserQuestion input rejected by askOn`)
  // Flipping multiSelect on the matched question must be rejected.
  const matchedIdx = askOn(call, s)
  const flipped = {
    ...call,
    asks: call.asks.map((a, idx) => (idx === matchedIdx ? { ...a, multi: !a.multi } : a)),
  }
  assert.equal(askOn(flipped, s), -1, `${f}: flipping multiSelect must be rejected`)
}
assert.ok(askFixtureCount >= 60, `expected >= 60 AskUserQuestion fixtures, got ${askFixtureCount}`)

// 5. Parity with Go prompt_wrap_width.go tables (exact range table match + emoji/CJK/combining cases).
const goWidthSrc = readFileSync(resolve(here, '..', '..', 'internal', 'convo', 'prompt_wrap_width.go'), 'utf8')
const parseGoRanges = (varName) => {
  const m = new RegExp(`var\\s+${varName}\\s*=\\s*\\[\\]wrapRuneRange\\s*\\{([\\s\\S]*?)\\n\\}`, 'm').exec(goWidthSrc)
  assert.ok(m, `missing ${varName} in prompt_wrap_width.go`)
  const flat = []
  for (const pm of m[1].matchAll(/\{\s*(0x[0-9A-Fa-f]+)\s*,\s*(0x[0-9A-Fa-f]+)\s*\}/g)) {
    flat.push(Number.parseInt(pm[1], 16), Number.parseInt(pm[2], 16))
  }
  return flat
}
assert.deepEqual([...WRAP_ZERO_WIDTH_RANGES], parseGoRanges('wrapZeroWidthRanges'), 'TS zero-width table must match Go prompt_wrap_width.go')
assert.deepEqual([...WRAP_WIDE_RANGES], parseGoRanges('wrapWideRanges'), 'TS wide table must match Go prompt_wrap_width.go')
assert.equal(wrapRuneWidth(0x2705), 2, '✅ must be width 2')
assert.equal(wrapRuneWidth(0x0301), 0, 'combining acute must be width 0')
assert.equal(wrapWidth('中✅e\u0301'), 5, 'mixed CJK + emoji + combining width must be 5')

// Constructed 40-col emoji / CJK / combining option wrap cases (exact parity with Go TestAskWideEmojiCJKCombiningWrapOptionMatch).
const rule40 = '─'.repeat(40)
const make40Screen = (optRow1, optRow2, descRow) =>
  [
    rule40,
    '  Ask · Check',
    '',
    '  Pick an option?',
    '  ❯ 1. ' + optRow1,
    '       ' + optRow2,
    '       ' + descRow,
    '    2. Cancel',
    '       Skip',
    '    3. Type something else',
    '',
    '  enter to select · esc to cancel',
  ].join('\n')
const make40Call = (label, description) => ({
  id: 'toolu_40',
  name: 'AskUserQuestion',
  asks: [
    {
      header: 'Check',
      question: 'Pick an option?',
      multi: false,
      options: [
        { label, description },
        { label: 'Cancel', description: 'Skip' },
      ],
    },
  ],
})

const emoji15 = '✅'.repeat(15)
const sEmoji = readAskScreen(make40Screen(emoji15, '✅', 'All checks green'))
assert.equal(askOn(make40Call(emoji15 + '✅', 'All checks green'), sEmoji), 0, '40-col 16-✅ wrapped option must match in TS (parity with Go)')
assert.equal(askOn(make40Call(emoji15, '✅ All checks green'), sEmoji), -1, 'shifted 16-✅ boundary must be rejected')

const cjk15 = '中'.repeat(15)
const sCjk = readAskScreen(make40Screen(cjk15, '文', '中文说明'))
assert.equal(askOn(make40Call(cjk15 + '文', '中文说明'), sCjk), 0, '40-col CJK wrapped option must match')

const comb31 = 'e\u0301'.repeat(31)
const sComb = readAskScreen(make40Screen(comb31, 'e\u0301', 'Combining accents'))
assert.equal(askOn(make40Call(comb31 + 'e\u0301', 'Combining accents'), sComb), 0, '40-col combining-mark wrapped option must match')

const sShortComb = readAskScreen(make40Screen('e\u0301'.repeat(10), 'e\u0301', 'Combining accents'))
assert.equal(askOn(make40Call('e\u0301'.repeat(11), 'Combining accents'), sShortComb), -1, 'prematurely wrapped combining-mark option must be rejected')

// 6. Header intra-line spaces must match verbatim (no folding).
const qaTwoSpaceScreen = readAskScreen(
  [
    '────────────────────────────────────────────────',
    '  Ask · QA  验收',
    '',
    '  Proceed with QA?',
    '  ❯ 1. Yes',
    '       Run now',
    '    2. No',
    '       Wait',
    '    3. Type something else',
    '',
    '  enter to select · esc to cancel',
  ].join('\n'),
)
const makeQACall = (header, multi = false) => ({
  id: 'toolu_qa',
  name: 'AskUserQuestion',
  asks: [
    {
      header,
      question: 'Proceed with QA?',
      multi,
      options: [
        { label: 'Yes', description: 'Run now' },
        { label: 'No', description: 'Wait' },
      ],
    },
  ],
})
assert.equal(askOn(makeQACall('QA  验收'), qaTwoSpaceScreen), 0, 'exact two-space header must match')
assert.equal(askOn(makeQACall('QA 验收'), qaTwoSpaceScreen), -1, 'Ask · QA  验收 must NOT match single-space QA 验收')

// 7. Submit / ✔ Submit leading question lines: menu.ts question() and askScreen.ts parity
//    with Go ask_tabwrap_test.go inputs.
const tabWrapBody = [
  '  ❯ 1. 立即执行',
  '       马上提交变更',
  '    2. 暂缓执行',
  '       等待下个窗口',
  '    3. Type something else',
  '',
  '  enter to select · esc to cancel',
].join('\n')
for (const [name, head, wantQ] of [
  [
    'single_line_bar_then_submit_question',
    '────────────────────────────────────────────────\n  Ask  部署区域   通知渠道   Submit\n  Submit\n  the deployment plan now?',
    'Submit the deployment plan now?',
  ],
  [
    'wrapped_bar_then_submit_question',
    '────────────────────────────────────────\n  Ask  部署区域   通知渠道\n   Submit\n  Submit the deployment plan now?',
    'Submit the deployment plan now?',
  ],
  [
    'new_lone_tab_submit',
    '────────────────────────────────────────\n  Ask · 部署区域\n  Submit\n  the deployment plan now?',
    'Submit the deployment plan now?',
  ],
  [
    'legacy_lone_tab_submit',
    '────────────────────────────────────────\n  ☐ 部署区域\n  Submit\n  the deployment plan now?',
    'Submit the deployment plan now?',
  ],
  [
    'legacy_lone_tab_tick_submit',
    '────────────────────────────────────────\n  ☐ 部署区域\n  ✔ Submit\n  the deployment plan now?',
    '✔ Submit the deployment plan now?',
  ],
  [
    'wrapped_legacy_two_tab_bar_skipped',
    '────────────────────────────────────────\n  ☐ 部署区域  ☐ 通知渠道\n  ✔ Submit\n  the deployment plan now?',
    'the deployment plan now?',
  ],
]) {
  const scr = head + '\n' + tabWrapBody
  const parsed = readAskScreen(scr)
  assert.equal(parsed.kind, 'question', `${name}: askScreen kind`)
  assert.equal(parsed.question, wantQ, `${name}: askScreen question`)
  assert.equal(menuQuestion(scr), wantQ, `${name}: menu.ts question()`)
}

console.log(`askWrapStrict: all assertions passed (${askFixtureCount} prompt-wrap AskUserQuestion fixtures ok)`)
