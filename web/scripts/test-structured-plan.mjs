import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript-api'

function loadTs(relPath, extraImports = {}, jsx = false) {
  let src = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  for (const [spec, url] of Object.entries(extraImports)) {
    src = src.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(jsx ? { jsx: ts.JsxEmit.React } : {}),
    },
  })
  const preamble = jsx ? `const React = globalThis.__TEST_REACT__\n` : ''
  return `data:text/javascript;base64,${Buffer.from(preamble + outputText).toString('base64')}`
}

globalThis.__TEST_REACT__ = React
globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const i18nUrl = loadTs('../src/i18n.ts')
const i18n = await import(i18nUrl)
const planLogicUrl = loadTs('../src/terminal/structuredPlanLogic.ts')
const {
  PLAN_COLLAPSE_CHARS,
  PLAN_COLLAPSE_LINES,
  buildPlanPreview,
  resolveExitPlanOptions,
  parseStructuredPlanRequest,
  buildExitPlanDecisionPayload,
} = await import(planLogicUrl)

const permLogicUrl = loadTs('../src/terminal/structuredPermLogic.ts')
const { shouldSuppressScreenCard } = await import(permLogicUrl)

// 1. Only main-agent ExitPlanMode is parsed as a structured plan card.
assert.equal(parseStructuredPlanRequest(null), null)
assert.equal(
  parseStructuredPlanRequest({
    id: 'bash-1',
    tool_name: 'Bash',
    tool_input: { command: 'ls' },
    created_at_ms: 1,
    expires_at_ms: 2,
  }),
  null,
)
assert.equal(
  parseStructuredPlanRequest({
    id: 'sub-plan-1',
    tool_name: 'ExitPlanMode',
    tool_input: { plan: '# Subagent plan' },
    agent_id: 'sub-1',
    agent_type: 'Plan',
    created_at_ms: 1,
    expires_at_ms: 2,
  }),
  null,
  'subagent ExitPlanMode must not parse as main structured plan card',
)

// 2. Default options (no auto/bypass): acceptEdits / default / keep_planning.
const defaultReq = {
  id: 'plan-default',
  tool_name: 'ExitPlanMode',
  permission_mode: 'plan',
  tool_input: {
    plan: '# Refactor auth\n\n1. Extract middleware\n2. Add unit tests',
    planFilePath: '/home/u/.claude/plans/auth.md',
  },
  created_at_ms: 1,
  expires_at_ms: 2,
}
assert.equal(shouldSuppressScreenCard(defaultReq), true, 'pending ExitPlanMode must suppress screen card')
const parsedDefault = parseStructuredPlanRequest(defaultReq)
assert.ok(parsedDefault)
assert.equal(parsedDefault.planFilePath, '/home/u/.claude/plans/auth.md')
assert.equal(parsedDefault.collapsible, false)
assert.equal(parsedDefault.planTruncated, false)
assert.deepEqual(
  parsedDefault.options.map((o) => o.id),
  ['acceptEdits', 'default', 'keep_planning'],
)

// Verify zh-CN labels match required wording and payload mapping.
i18n.setLang('zh-CN')
assert.deepEqual(
  parsedDefault.options.map((o) => i18n.t(o.labelKey)),
  ['批准，并自动接受编辑', '批准，编辑仍逐个确认', '继续规划'],
)
assert.deepEqual(buildExitPlanDecisionPayload(parsedDefault.options[0]), {
  behavior: 'allow',
  mode: 'acceptEdits',
})
assert.deepEqual(buildExitPlanDecisionPayload(parsedDefault.options[1]), {
  behavior: 'allow',
  mode: 'default',
})
assert.deepEqual(buildExitPlanDecisionPayload(parsedDefault.options[2]), {
  behavior: 'deny',
})
assert.deepEqual(buildExitPlanDecisionPayload(parsedDefault.options[2], '  保留旧接口  '), {
  behavior: 'deny',
  message: '保留旧接口',
})

// 3. Auto mode available (via permission_suggestions or session available_modes).
const autoSuggestedReq = {
  ...defaultReq,
  id: 'plan-auto-sugg',
  permission_suggestions: [{ type: 'setMode', mode: 'auto', destination: 'session' }],
}
const autoOpts = resolveExitPlanOptions(autoSuggestedReq)
assert.deepEqual(
  autoOpts.map((o) => o.id),
  ['auto', 'default', 'keep_planning'],
)
assert.equal(i18n.t(autoOpts[0].labelKey), '批准，并切到自动模式')
assert.deepEqual(buildExitPlanDecisionPayload(autoOpts[0]), { behavior: 'allow', mode: 'auto' })

const autoFromSessionReq = {
  ...defaultReq,
  id: 'plan-auto-sess',
  available_modes: ['auto'],
}
assert.deepEqual(
  resolveExitPlanOptions(autoFromSessionReq).map((o) => o.id),
  ['auto', 'default', 'keep_planning'],
)

// When permission_suggestions explicitly suggests acceptEdits, it overrides session history.
const acceptOverrideReq = {
  ...defaultReq,
  id: 'plan-override',
  permission_suggestions: [{ type: 'setMode', mode: 'acceptEdits', destination: 'session' }],
  available_modes: ['auto'],
}
assert.deepEqual(
  resolveExitPlanOptions(acceptOverrideReq).map((o) => o.id),
  ['acceptEdits', 'default', 'keep_planning'],
)

// When permission_suggestions explicitly offers both auto and acceptEdits, preserve both.
const bothModesReq = {
  ...defaultReq,
  id: 'plan-both',
  permission_suggestions: [
    { type: 'setMode', mode: 'auto', destination: 'session' },
    { type: 'setMode', mode: 'acceptEdits', destination: 'session' },
  ],
}
assert.deepEqual(
  resolveExitPlanOptions(bothModesReq).map((o) => o.id),
  ['auto', 'acceptEdits', 'default', 'keep_planning'],
)

// 4. Bypass permissions available: marked risky and maps to bypassPermissions.
const bypassReq = {
  ...defaultReq,
  id: 'plan-bypass',
  permission_suggestions: [{ type: 'setMode', mode: 'bypassPermissions', destination: 'session' }],
}
const bypassOpts = resolveExitPlanOptions(bypassReq)
assert.deepEqual(
  bypassOpts.map((o) => o.id),
  ['bypassPermissions', 'default', 'keep_planning'],
)
assert.equal(bypassOpts[0].risky, true)
assert.equal(i18n.t(bypassOpts[0].labelKey), '批准，并跳过所有确认')
assert.deepEqual(buildExitPlanDecisionPayload(bypassOpts[0]), {
  behavior: 'allow',
  mode: 'bypassPermissions',
})

// 5. English wording parity.
i18n.setLang('en')
assert.equal(i18n.t('permHook.planApproveAcceptEdits'), 'Yes, auto-accept edits')
assert.equal(i18n.t('permHook.planApproveManual'), 'Yes, manually approve edits')
assert.equal(i18n.t('permHook.planApproveAuto'), 'Yes, and use auto mode')
assert.equal(i18n.t('permHook.planApproveBypass'), 'Yes, bypass permissions')
assert.equal(i18n.t('permHook.planKeepPlanning'), 'Keep planning')
i18n.setLang('zh-CN')

// 6. Long plan collapsibility + Markdown code fence safety in preview.
const fencedLongPlan =
  '# Implementation Plan\n\n```ts\n' +
  Array.from({ length: PLAN_COLLAPSE_LINES + 10 }, (_, i) => `const step${i + 1} = ${i + 1}`).join('\n') +
  '\n```\n\nFinal note.'
const parsedLong = parseStructuredPlanRequest({
  ...defaultReq,
  id: 'plan-long',
  tool_input: { plan: fencedLongPlan },
})
assert.ok(parsedLong)
assert.equal(parsedLong.collapsible, true)
assert.ok(parsedLong.totalLines > PLAN_COLLAPSE_LINES)
assert.ok(parsedLong.preview.length < parsedLong.plan.length)
// The preview opened ```ts; verify buildPlanPreview closed the fence so Markdown renders cleanly.
const fenceLines = parsedLong.preview.split('\n').filter((l) => /^\s*```/.test(l))
assert.equal(fenceLines.length % 2, 0, 'collapsed preview must close any open fenced code block')

const charLongPlan = 'A'.repeat(PLAN_COLLAPSE_CHARS + 50)
const parsedCharLong = parseStructuredPlanRequest({
  ...defaultReq,
  id: 'plan-char-long',
  tool_input: { plan: charLongPlan },
})
assert.equal(parsedCharLong.collapsible, true)
assert.ok(buildPlanPreview(charLongPlan).endsWith('…'))

// 7. Render StructuredPlanCard with real Markdown renderer via renderToStaticMarkup.
const reactStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export const createContext = React.createContext
export const Fragment = React.Fragment
export const useContext = React.useContext
export const useEffect = React.useEffect
export const useLayoutEffect = React.useLayoutEffect
export const useRef = React.useRef
export const useState = React.useState
export default React
`,
).toString('base64')}`

const lucideStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export function Check() { return React.createElement('svg') }
export function ChevronLeft() { return React.createElement('svg') }
export function ChevronRight() { return React.createElement('svg') }
`,
).toString('base64')}`

const codeStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export function Code({ text }) { return React.createElement('code', null, text) }
`,
).toString('base64')}`

const linkPolicyUrl = loadTs('../src/linkPolicy.ts')
const routerStubUrl = `data:text/javascript;base64,${Buffer.from('export function navigate() {}').toString('base64')}`
const appLinkUrl = loadTs(
  '../src/components/AppLink.tsx',
  {
    react: reactStubUrl,
    '../linkPolicy': linkPolicyUrl,
    '../router': routerStubUrl,
  },
  true,
)

const sendTextUrl = loadTs('../src/terminal/sendText.ts')
const htmlSanitizeUrl = loadTs('../src/terminal/htmlSanitize.ts')
const markdownUrl = loadTs(
  '../src/terminal/markdown.tsx',
  {
    react: reactStubUrl,
    './Code': codeStubUrl,
    '../i18n': i18nUrl,
    'lucide-react': lucideStubUrl,
    '../components/AppLink': appLinkUrl,
    '../linkPolicy': linkPolicyUrl,
    './htmlSanitize': htmlSanitizeUrl,
  },
  true,
)
const planCardUrl = loadTs(
  '../src/terminal/structuredPlanCard.tsx',
  {
    react: reactStubUrl,
    '../i18n': i18nUrl,
    './markdown': markdownUrl,
    './sendText': sendTextUrl,
    './structuredPlanLogic': planLogicUrl,
  },
  true,
)
const { StructuredPlanCard } = await import(planCardUrl)

// Render default card with Markdown heading, list, code, and truncated notice.
const truncReq = {
  ...defaultReq,
  id: 'plan-render-1',
  plan_truncated: true,
}
const truncParsed = parseStructuredPlanRequest(truncReq)
const htmlDefault = renderToStaticMarkup(
  React.createElement(StructuredPlanCard, {
    request: truncReq,
    planReq: truncParsed,
    busy: false,
    error: '',
    onSubmit: () => {},
    onRelease: () => {},
  }),
)
assert.ok(htmlDefault.includes('<h3>Refactor auth</h3>'), 'plan Markdown heading must render via Markdown component')
assert.ok(htmlDefault.includes('<ol>'), 'plan Markdown ordered list must render')
assert.ok(htmlDefault.includes('批准，并自动接受编辑'), 'default card must render acceptEdits option')
assert.ok(htmlDefault.includes('批准，编辑仍逐个确认'), 'default card must render manual option')
assert.ok(htmlDefault.includes('继续规划'), 'default card must render keep planning option')
assert.ok(htmlDefault.includes('计划太长，这里只显示了开头，其余部分请在终端查看。'), 'truncated plan must show rest-in-terminal notice')
assert.ok(htmlDefault.includes('/home/u/.claude/plans/auth.md'), 'planFilePath must be displayed')
assert.ok(htmlDefault.includes('转到终端处理'), 'move-to-terminal button must be rendered')

// Render auto-mode + collapsible long plan card.
const autoLongReq = {
  ...autoSuggestedReq,
  id: 'plan-render-auto',
  tool_input: { plan: fencedLongPlan, planFilePath: '/home/u/.claude/plans/long.md' },
}
const autoLongParsed = parseStructuredPlanRequest(autoLongReq)
const htmlAuto = renderToStaticMarkup(
  React.createElement(StructuredPlanCard, {
    request: autoLongReq,
    planReq: autoLongParsed,
    busy: false,
    error: '',
    onSubmit: () => {},
    onRelease: () => {},
  }),
)
assert.ok(htmlAuto.includes('批准，并切到自动模式'), 'auto-mode card must render auto option')
assert.ok(htmlAuto.includes('批准，编辑仍逐个确认'), 'auto-mode card must render manual option')
assert.ok(htmlAuto.includes('继续规划'), 'auto-mode card must render keep planning option')
assert.ok(htmlAuto.includes('aria-expanded="false"'), 'long plan card must start collapsed with expand toggle')
assert.ok(htmlAuto.includes('展开全部'), 'long plan card must show expand label')

// Render bypassPermissions card: shows warning hint.
const bypassParsed = parseStructuredPlanRequest(bypassReq)
const htmlBypass = renderToStaticMarkup(
  React.createElement(StructuredPlanCard, {
    request: bypassReq,
    planReq: bypassParsed,
    busy: false,
    error: '',
    onSubmit: () => {},
    onRelease: () => {},
  }),
)
assert.ok(htmlBypass.includes('批准，并跳过所有确认'), 'bypass card must render bypass option')
assert.ok(htmlBypass.includes('高风险'), 'bypass card must show high-risk description')

// F5: Plan body links containing control characters (rejected by linkPolicy) must render as
// plain text without `<a href>`, while valid links write their normalized href.
{
  const planWithBadLinks = [
    '### Security check',
    '- Bad markdown link: [CtrlLink](https://evil.example/\x07bad)',
    '- Bad image link: ![CtrlImg](https://evil.example/\x00img.png)',
    '- Bad bare link: https://evil.example/\x1fraw',
    '- Good link: [Docs](https://EXAMPLE.COM:443/a/../b)',
  ].join('\n')
  const ctrlReq = {
    ...defaultReq,
    id: 'plan-render-ctrl-links',
    tool_input: { plan: planWithBadLinks },
  }
  const ctrlParsed = parseStructuredPlanRequest(ctrlReq)
  const htmlCtrl = renderToStaticMarkup(
    React.createElement(StructuredPlanCard, {
      request: ctrlReq,
      planReq: ctrlParsed,
      busy: false,
      error: '',
      onSubmit: () => {},
      onRelease: () => {},
    }),
  )
  assert.ok(!htmlCtrl.includes('evil.example/\x07'), 'control-char markdown link href must not be rendered')
  assert.ok(!htmlCtrl.includes('evil.example/\x00'), 'control-char image link href must not be rendered')
  assert.ok(!htmlCtrl.includes('href="https://evil.example'), 'rejected links must never render <a href>')
  assert.ok(htmlCtrl.includes('CtrlLink'), 'rejected markdown link label must remain visible as plain text')
  assert.ok(htmlCtrl.includes('CtrlImg'), 'rejected image link label must remain visible as plain text')
  assert.ok(htmlCtrl.includes('href="https://example.com/b"'), `valid link must use normalized href: ${htmlCtrl}`)
}

// Verify structuredPermCard.tsx wires ExitPlanMode through StructuredPlanCard.
const permCardSrc = readFileSync(fileURLToPath(new URL('../src/terminal/structuredPermCard.tsx', import.meta.url)), 'utf8')
assert.ok(permCardSrc.includes('parseStructuredPlanRequest'), 'structuredPermCard.tsx must detect ExitPlanMode')
assert.ok(permCardSrc.includes('StructuredPlanCard'), 'structuredPermCard.tsx must render StructuredPlanCard')

console.log('test-structured-plan: ok')
