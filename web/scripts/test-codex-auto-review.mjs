import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const modePath = fileURLToPath(new URL('../src/terminal/codexMode.ts', import.meta.url))
const modeSrc = readFileSync(modePath, 'utf8')
const { outputText: modeJs } = ts.transpileModule(modeSrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const { isCodexAutoReview, formatCodexModeLabel } = await import(
  `data:text/javascript;base64,${Buffer.from(modeJs).toString('base64')}`
)

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const termCss = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')

const zhModes = {
  'on-request': '需要时询问',
  untrusted: '多数命令要问',
  'on-failure': '失败时再问',
  never: '从不询问',
  plan: '计划模式',
  default: '手动确认',
}
const enModes = {
  'on-request': 'Ask when needed',
  untrusted: 'Ask for most',
  'on-failure': 'Ask on failure',
  never: 'Never ask',
  plan: 'Plan',
  default: 'Ask first',
}

// 1. auto_review with on-request
assert.equal(isCodexAutoReview({ mode: 'on-request', approvals_reviewer: 'auto_review' }, true), true)
assert.equal(isCodexAutoReview({ mode: 'on-request', approvals_reviewer: 'auto_review' }, false), false)
assert.equal(
  formatCodexModeLabel({
    meta: { mode: 'on-request', approvals_reviewer: 'auto_review' },
    isCodex: true,
    collabNow: 'default',
    modeName: (m) => zhModes[m] ?? m,
    wrapAutoReview: (base) => `${base} · 自动审核`,
    autoReviewOnly: '自动审核',
  }),
  '需要时询问 · 自动审核',
)
assert.equal(
  formatCodexModeLabel({
    meta: { mode: 'on-request', approvals_reviewer: 'auto_review' },
    isCodex: true,
    collabNow: 'default',
    modeName: (m) => enModes[m] ?? m,
    wrapAutoReview: (base) => `${base} · Auto review`,
    autoReviewOnly: 'Auto review',
  }),
  'Ask when needed · Auto review',
)

// 2. auto_review when approval_policy is absent -> shows Auto review only
assert.equal(
  formatCodexModeLabel({
    meta: { approvals_reviewer: 'auto_review' },
    isCodex: true,
    collabNow: 'default',
    modeName: (m) => zhModes[m] ?? m,
    wrapAutoReview: (base) => `${base} · 自动审核`,
    autoReviewOnly: '自动审核',
  }),
  '自动审核',
)

// 3. policy === 'never' -> no approval prompts regardless of approvals_reviewer
assert.equal(isCodexAutoReview({ mode: 'never', approvals_reviewer: 'auto_review' }, true), false)
assert.equal(
  formatCodexModeLabel({
    meta: { mode: 'never', approvals_reviewer: 'auto_review' },
    isCodex: true,
    collabNow: 'default',
    modeName: (m) => zhModes[m] ?? m,
    wrapAutoReview: (base) => `${base} · 自动审核`,
    autoReviewOnly: '自动审核',
  }),
  '从不询问',
)

// 4. user reviewer and missing reviewer keep original label
for (const reviewer of ['user', '', undefined]) {
  assert.equal(isCodexAutoReview({ mode: 'on-request', approvals_reviewer: reviewer }, true), false)
  assert.equal(
    formatCodexModeLabel({
      meta: { mode: 'on-request', approvals_reviewer: reviewer },
      isCodex: true,
      collabNow: 'default',
      modeName: (m) => zhModes[m] ?? m,
      wrapAutoReview: (base) => `${base} · 自动审核`,
      autoReviewOnly: '自动审核',
    }),
    '需要时询问',
  )
}

// 5. Plan collaboration mode still displays Plan
assert.equal(
  formatCodexModeLabel({
    meta: { mode: 'on-request', approvals_reviewer: 'auto_review' },
    isCodex: true,
    collabNow: 'plan',
    modeName: (m) => zhModes[m] ?? m,
    wrapAutoReview: (base) => `${base} · 自动审核`,
    autoReviewOnly: '自动审核',
  }),
  '计划模式',
)

// 6. Both zh-CN and en i18n keys exist and explain auto-approval clearly
for (const key of [
  'convo.mode.autoReviewWrap',
  'convo.mode.autoReviewOnly',
  'convo.modeDesc.codexDefaultAutoReview',
  'convo.modeHintAutoReview',
  'convo.modeSwitchAutoReview',
  'convo.modeNoteCodexAutoReview',
]) {
  const matches = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g'))
  assert.equal(matches?.length, 2, `i18n key ${key} must be defined in both zh-CN and en`)
}

// 7. Narrow viewport truncation guard on mode chip
assert.match(termCss, /\.convo-runs-mode-name\s*\{[^}]*text-overflow:\s*ellipsis;[^}]*white-space:\s*nowrap;/, 'mode label must truncate cleanly on narrow screens')

console.log('codex auto_review mode: all tests passed')
