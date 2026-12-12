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
const askScreenUrl = toDataUrl(readSrc('../src/terminal/askScreen.ts').replace("'./screenDecor'", JSON.stringify(screenDecorUrl)))
const { askOptionMatches, askQuestionMatches, askRowsMatch, readAskScreen, sameWords } = await import(askScreenUrl)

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
}
assert.ok(askFixtureCount >= 60, `expected >= 60 AskUserQuestion fixtures, got ${askFixtureCount}`)

console.log(`askWrapStrict: all assertions passed (${askFixtureCount} prompt-wrap AskUserQuestion fixtures ok)`)
