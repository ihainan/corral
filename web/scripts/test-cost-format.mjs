import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const srcPath = fileURLToPath(new URL('../src/terminal/costFormat.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const { disambiguateCostModels, formatDevinCostParts } = await import(
  `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
)

const fmtName = (id) => {
  const base = id.replace(/-(?:low|medium|high|xhigh|max)$/i, '')
  const m = /^claude-(opus|sonnet|haiku|fable)-(\d+)(?:-(\d{1,2}))?(?:-\d{8})?(?:\[.*\])?$/.exec(base)
  if (m) return m[1][0].toUpperCase() + m[1].slice(1) + ' ' + m[2] + (m[3] ? '.' + m[3] : '')
  return id
}
const fmtTag = (name, tag) => `${name}（${tag}）`

// 1. Two Opus 5.5 models distinguished by [1m] bracket suffix.
assert.deepEqual(
  disambiguateCostModels(['claude-opus-5-5', 'claude-opus-5-5[1m]', 'claude-sonnet-5', 'claude-haiku-5-5'], fmtName, fmtTag),
  ['Opus 5.5', 'Opus 5.5（1M）', 'Sonnet 5', 'Haiku 5.5'],
)

// 2. Two models distinguished by provider prefix.
assert.deepEqual(
  disambiguateCostModels(['devin/claude-opus-5-5', 'anthropic/claude-opus-5-5'], fmtName, fmtTag),
  ['Opus 5.5（devin）', 'Opus 5.5（anthropic）'],
)

// 3. Two models distinguished by date suffix.
assert.deepEqual(
  disambiguateCostModels(['claude-opus-5-5-20260101', 'claude-opus-5-5-20260501'], fmtName, fmtTag),
  ['Opus 5.5（20260101）', 'Opus 5.5（20260501）'],
)

// 4. Unique models remain clean without extra tags.
assert.deepEqual(
  disambiguateCostModels(['devin/claude-opus-5-5', 'claude-sonnet-5'], fmtName, fmtTag),
  ['Opus 5.5', 'Sonnet 5'],
)

// 5. Devin ACU & credits formatting preserves clear units (ACU, credits).
assert.deepEqual(formatDevinCostParts({ acu: 12, credits: 350 }, 'en-US'), {
  acu: '12 ACU',
  credits: '350 credits',
  summary: '12 ACU · 350 credits',
})
assert.deepEqual(formatDevinCostParts({ acu: 0.25, credits: 0 }, 'en-US'), {
  acu: '0.25 ACU',
  credits: '0 credits',
  summary: '0.25 ACU · 0 credits',
})
assert.deepEqual(formatDevinCostParts({ credits: 1200 }, 'en-US'), {
  acu: undefined,
  credits: '1,200 credits',
  summary: '1,200 credits',
})

console.log('cost format tests: ok')
