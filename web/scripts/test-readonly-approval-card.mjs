import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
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

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const i18nUrl = toDataUrl(i18nSrc)
const i18n = await import(i18nUrl)

const logicSrc = readFileSync(fileURLToPath(new URL('../src/terminal/readonlyApprovalLogic.ts', import.meta.url)), 'utf8')
const logicUrl = toDataUrl(logicSrc)
const logic = await import(logicUrl)

globalThis.__TEST_REACT__ = React
const reactStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export default React
`,
).toString('base64')}`

const askTextDataJson = readFileSync(fileURLToPath(new URL('../src/terminal/askTextData.json', import.meta.url)), 'utf8')
const askTextSrc = readFileSync(fileURLToPath(new URL('../src/terminal/askText.ts', import.meta.url)), 'utf8')
  .replace(/from '\.\.\/i18n'/g, `from '${i18nUrl}'`)
  .replace("import askTextData from './askTextData.json'", `const askTextData = ${askTextDataJson};`)
const askTextUrl = toDataUrl(askTextSrc)

const cardSrc =
  `import React from '${reactStubUrl}'\n` +
  readFileSync(fileURLToPath(new URL('../src/terminal/ReadonlyApprovalCard.tsx', import.meta.url)), 'utf8')
    .replace(/from '\.\.\/i18n'/g, `from '${i18nUrl}'`)
    .replace(/from '\.\/askText'/g, `from '${askTextUrl}'`)
    .replace(/from '\.\/readonlyApprovalLogic'/g, `from '${logicUrl}'`)
const cardUrl = toDataUrl(cardSrc, true)
const { ReadonlyApprovalCard } = await import(cardUrl)

// 1. Policy decisions for A+ read-only cards.
assert.equal(logic.shouldShowReadonlyApproval('agy', null), true, 'Antigravity always uses A+ read-only card')
assert.equal(logic.shouldShowReadonlyApproval('devin', null), true, 'Devin always uses A+ read-only card in phase A')
assert.equal(
  logic.shouldShowReadonlyApproval('opencode', { approval_readonly: true, approval_readonly_reason: 'opencode_standalone_v20_24' }),
  true,
  'OpenCode 2.0-2.4 standalone uses A+ read-only card',
)
assert.equal(
  logic.shouldShowReadonlyApproval('opencode', { approval_readonly: false }),
  false,
  'OpenCode 2.5+/1.x not marked readonly stays on existing path',
)
assert.equal(
  logic.shouldShowReadonlyApproval('claude', { approval_readonly: true, approval_readonly_reason: 'evidence_conflict' }),
  true,
  'Any evidence conflict flagged by server renders A+ read-only card',
)
assert.equal(logic.shouldShowReadonlyApproval('claude', { text: 'Bash command', digest: 'a'.repeat(64) }), false)
assert.equal(logic.shouldShowReadonlyApproval('codex', { text: 'Run command?', digest: 'a'.repeat(64) }), false)

// 2. Render A+ card with complete trustworthy data (zh-CN + en).
i18n.setLang('zh-CN')
const htmlTrustedZh = renderToStaticMarkup(
  React.createElement(ReadonlyApprovalCard, {
    agent: 'agy',
    summary: {
      complete: true,
      tool_name: 'Bash',
      command: 'go test ./internal/web -run TestNoID',
      cwd: '/home/dev/corral',
      source: 'agy_log',
    },
    onOpenTerminal: () => {},
  }),
)
assert.match(htmlTrustedZh, /Antigravity/, 'title names agent')
assert.match(htmlTrustedZh, /终端/, 'title/note explains approval must happen in terminal')
assert.match(htmlTrustedZh, /Bash/, 'shows trusted tool name')
assert.match(htmlTrustedZh, /go test \.\/internal\/web -run TestNoID/, 'shows full trusted command')
assert.match(htmlTrustedZh, /\/home\/dev\/corral/, 'shows trusted cwd')
assert.match(htmlTrustedZh, /打开终端/, 'shows single Open terminal button')
assert.equal((htmlTrustedZh.match(/<button\b/g) ?? []).length, 1, 'card must render exactly one button (Open terminal)')
assert.doesNotMatch(htmlTrustedZh, /允许|拒绝|在此回答|在终端作答|发送回车|发送 Esc/, 'must not show allow/deny/options/answer-here copy')
assert.doesNotMatch(htmlTrustedZh, /内容不完整/, 'complete data must not show incomplete notice')

i18n.setLang('en')
const htmlTrustedEn = renderToStaticMarkup(
  React.createElement(ReadonlyApprovalCard, {
    agent: 'devin',
    summary: {
      complete: true,
      tool_name: 'Bash',
      command: 'git status --short',
      cwd: '/srv/app',
      source: 'devin_db',
    },
    onOpenTerminal: () => {},
  }),
)
assert.match(htmlTrustedEn, /Devin/)
assert.match(htmlTrustedEn, /terminal/i)
assert.match(htmlTrustedEn, /Bash/)
assert.match(htmlTrustedEn, /git status --short/)
assert.match(htmlTrustedEn, /\/srv\/app/)
assert.match(htmlTrustedEn, /Open terminal/)
assert.equal((htmlTrustedEn.match(/<button\b/g) ?? []).length, 1, 'English card must render exactly one button')
assert.doesNotMatch(htmlTrustedEn, /Allow|Deny|Answer here|Answer in terminal|Send Enter|Send Esc/i)

// 3. Render A+ card when trustworthy full text is unavailable (incomplete / conflict / OpenCode 2.0-2.4 standalone).
i18n.setLang('zh-CN')
const htmlIncompleteZh = renderToStaticMarkup(
  React.createElement(ReadonlyApprovalCard, {
    agent: 'opencode',
    summary: {
      complete: false,
      tool_name: 'Bash',
      command: '',
      cwd: '',
      source: 'none',
    },
    onOpenTerminal: () => {},
  }),
)
assert.match(htmlIncompleteZh, /内容不完整，请在终端核对/, 'incomplete card must display exact Chinese warning')
assert.match(htmlIncompleteZh, /打开终端/, 'incomplete card still renders Open terminal button')
assert.equal((htmlIncompleteZh.match(/<button\b/g) ?? []).length, 1, 'incomplete card renders exactly one button')
assert.doesNotMatch(htmlIncompleteZh, /允许|拒绝|在此回答/, 'incomplete card must not show approval buttons or answer-here copy')

i18n.setLang('en')
const htmlIncompleteEn = renderToStaticMarkup(
  React.createElement(ReadonlyApprovalCard, {
    agent: 'devin',
    summary: null,
    onOpenTerminal: () => {},
  }),
)
assert.match(htmlIncompleteEn, /incomplete/i)
assert.match(htmlIncompleteEn, /Open terminal/)
assert.equal((htmlIncompleteEn.match(/<button\b/g) ?? []).length, 1)

// 4. Open terminal button invokes handler for both tmux and herdr targets (verified via props & element tree).
let openedTmux = 0
let openedHerdr = 0
const elTmux = ReadonlyApprovalCard({
  agent: 'agy',
  summary: { complete: true, tool_name: 'Bash', command: 'echo ok', cwd: '/repo', source: 'agy_log' },
  onOpenTerminal: () => {
    openedTmux++
  },
})
const elHerdr = ReadonlyApprovalCard({
  agent: 'devin',
  summary: { complete: false, source: 'none' },
  onOpenTerminal: () => {
    openedHerdr++
  },
})
function findButtons(node, acc = []) {
  if (!node || typeof node !== 'object') return acc
  if (Array.isArray(node)) {
    for (const item of node) findButtons(item, acc)
    return acc
  }
  if (node.type === 'button') acc.push(node)
  if (node.props?.children) findButtons(node.props.children, acc)
  return acc
}
const tmuxBtns = findButtons(elTmux)
const herdrBtns = findButtons(elHerdr)
assert.equal(tmuxBtns.length, 1, 'tmux A+ card must have exactly 1 button')
assert.equal(herdrBtns.length, 1, 'herdr A+ card must have exactly 1 button')
tmuxBtns[0].props.onClick()
herdrBtns[0].props.onClick()
assert.equal(openedTmux, 1, 'clicking Open terminal invokes tmux target handler')
assert.equal(openedHerdr, 1, 'clicking Open terminal invokes herdr target handler')

// 5. Legacy error code approval_terminal_only maps to "请在终端处理" in zh and triggers terminal guidance.
i18n.setLang('zh-CN')
assert.equal(i18n.t('error.approval_terminal_only'), '请在终端处理')
i18n.setLang('en')
assert.match(i18n.t('error.approval_terminal_only'), /terminal/i)

// 6. Verify askCard refusal mapping and ReplyDialog wiring keep A+ card active for both Dialog & Inline views.
const askCardSrc = readFileSync(fileURLToPath(new URL('../src/terminal/askCard.tsx', import.meta.url)), 'utf8')
assert.match(askCardSrc, /case 'approval_terminal_only':/, 'askCard refusal helper must handle approval_terminal_only')
const replyDialogSrc = readFileSync(fileURLToPath(new URL('../src/terminal/ReplyDialog.tsx', import.meta.url)), 'utf8')
assert.match(replyDialogSrc, /ReadonlyApprovalCard/, 'ReplyDialog must wire ReadonlyApprovalCard')
assert.match(replyDialogSrc, /shouldShowReadonlyApproval/, 'ReplyDialog must gate on shouldShowReadonlyApproval')
assert.match(replyDialogSrc, /'approval_terminal_only'/, 'ReplyDialog must handle legacy approval_terminal_only errors')

console.log('test-readonly-approval-card.mjs: all assertions passed')
