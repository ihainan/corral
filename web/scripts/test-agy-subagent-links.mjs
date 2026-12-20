// Unit tests for Antigravity native `conversation://<uuid>` links in markdown.tsx:
// 1. Valid `[Neon 实现子智能体](conversation://<uuid>)` renders a clickable
//    `.md-convo-link` button and invokes `openSub({ agent, title })` on click.
// 2. Uppercase/mixed-case UUIDs normalize to lowercase.
// 3. Inline formatting in the label strips to clean plain text for `title`.
// 4. Invalid `conversation://not-a-uuid` or path-traversal targets are rejected
//    (no button, no `<a href>`, never calls `openSub`).
// 5. Fallback without `ConvoLinkOpenContext` (and self-link matching `selfId`)
//    renders static inline text without raw `conversation://` leakage or broken `<a href>`.

import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript-api'

globalThis.__TEST_REACT__ = React

function loadTs(relPath, replacements = {}, isJsx = false) {
  let src = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  for (const [from, to] of Object.entries(replacements)) {
    src = src.replaceAll(`'${from}'`, `'${to}'`).replaceAll(`"${from}"`, `"${to}"`)
  }
  const js = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(isJsx ? { jsx: ts.JsxEmit.React, jsxFactory: 'React.createElement', jsxFragmentFactory: 'React.Fragment' } : {}),
    },
  }).outputText
  const withReact = isJsx ? `import React from '${replacements.react}';\n${js}` : js
  return `data:text/javascript;base64,${Buffer.from(withReact).toString('base64')}`
}

const reactStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export const Component = React.Component
export const createContext = React.createContext
export const Fragment = React.Fragment
export const useContext = (...a) => (globalThis.__TEST_HOOKS__?.useContext ? globalThis.__TEST_HOOKS__.useContext(...a) : React.useContext(...a))
export const useEffect = (...a) => (globalThis.__TEST_HOOKS__?.useEffect ? globalThis.__TEST_HOOKS__.useEffect(...a) : React.useEffect(...a))
export const useLayoutEffect = (...a) => (globalThis.__TEST_HOOKS__?.useLayoutEffect ? globalThis.__TEST_HOOKS__.useLayoutEffect(...a) : React.useLayoutEffect(...a))
export const useRef = (...a) => (globalThis.__TEST_HOOKS__?.useRef ? globalThis.__TEST_HOOKS__.useRef(...a) : React.useRef(...a))
export const useState = (...a) => (globalThis.__TEST_HOOKS__?.useState ? globalThis.__TEST_HOOKS__.useState(...a) : React.useState(...a))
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

const i18nStubUrl = `data:text/javascript;base64,${Buffer.from(
  `export function t(k) { return k }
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
const htmlSanitizeUrl = loadTs('../src/terminal/htmlSanitize.ts')
const markdownUrl = loadTs(
  '../src/terminal/markdown.tsx',
  {
    react: reactStubUrl,
    './Code': codeStubUrl,
    '../i18n': i18nStubUrl,
    'lucide-react': lucideStubUrl,
    '../components/AppLink': appLinkUrl,
    '../linkPolicy': linkPolicyUrl,
    './htmlSanitize': htmlSanitizeUrl,
  },
  true,
)

const { Markdown, ConvoLinkOpenContext } = await import(markdownUrl)
assert.equal(typeof ConvoLinkOpenContext, 'object', 'ConvoLinkOpenContext must be exported from markdown.tsx')

const apiStubUrl = `data:text/javascript;base64,${Buffer.from('export async function api() { return { agents: [] } }').toString('base64')}`
const subscanUrl = loadTs('../src/terminal/subscan.ts', {
  react: reactStubUrl,
  '../api': apiStubUrl,
})
const subagentSummaryUrl = loadTs('../src/terminal/subagentSummary.ts')
const { supportsSubScan, advanceSubagentTrail } = await import(subscanUrl)
const { summarizeDispatchedSubagents } = await import(subagentSummaryUrl)

// Walk a React element tree, invoking function components with a minimal
// context/hook runner so we can directly click rendered `<button>` elements
// without needing a full DOM environment.
function collectButtons(node, ctxMap = new Map(), out = []) {
  if (node == null || typeof node === 'boolean' || typeof node === 'string' || typeof node === 'number') return out
  if (Array.isArray(node)) {
    for (const child of node) collectButtons(child, ctxMap, out)
    return out
  }
  if (!React.isValidElement(node)) return out
  const { type, props } = node
  if (type === React.Fragment) {
    collectButtons(props.children, ctxMap, out)
    return out
  }
  if (type && typeof type === 'object' && type.$$typeof === Symbol.for('react.provider')) {
    const nextCtx = new Map(ctxMap)
    nextCtx.set(type._context, props.value)
    collectButtons(props.children, nextCtx, out)
    return out
  }
  if (type && typeof type === 'object' && type.$$typeof === Symbol.for('react.context')) {
    const nextCtx = new Map(ctxMap)
    nextCtx.set(type, props.value)
    collectButtons(props.children, nextCtx, out)
    return out
  }
  if (typeof type === 'function') {
    const prevHooks = globalThis.__TEST_HOOKS__
    globalThis.__TEST_HOOKS__ = {
      useContext: (ctx) => (ctxMap.has(ctx) ? ctxMap.get(ctx) : ctx._currentValue),
      useRef: (init) => ({ current: init }),
      useState: (init) => [typeof init === 'function' ? init() : init, () => {}],
      useEffect: () => {},
      useLayoutEffect: () => {},
    }
    try {
      const rendered = type(props)
      collectButtons(rendered, ctxMap, out)
    } finally {
      globalThis.__TEST_HOOKS__ = prevHooks
    }
    return out
  }
  if (type === 'button') {
    out.push(props)
  }
  if (props?.children) collectButtons(props.children, ctxMap, out)
  return out
}

const subUUID = '5357029e-1fae-4207-8283-91c35bcf3e50'
const upperUUID = subUUID.toUpperCase()
const selfUUID = '99999999-8888-4777-8666-555555555555'

// 1. Valid conversation:// link with handler -> clickable button + click calls openSub({ agent, title }).
{
  const calls = []
  const text = `已完成方案审查，并已派遣 [Neon 实现子智能体](conversation://${subUUID}) 实施代码修改。`
  const tree = React.createElement(
    ConvoLinkOpenContext.Provider,
    { value: { openSub: (arg) => calls.push(arg), selfId: selfUUID } },
    React.createElement(Markdown, { text }),
  )
  const html = renderToStaticMarkup(tree)
  assert.match(html, /<button[^>]*class="md-convo-link"[^>]*data-convo-agent="5357029e-1fae-4207-8283-91c35bcf3e50"[^>]*>Neon 实现子智能体<\/button>/)
  assert.doesNotMatch(html, /conversation:\/\//, 'rendered HTML must not leak raw conversation:// scheme')
  assert.doesNotMatch(html, /<a\s+href/, 'conversation:// must never render as an external <a href>')

  const buttons = collectButtons(tree)
  assert.equal(buttons.length, 1, 'expected exactly one clickable button')
  buttons[0].onClick()
  assert.deepEqual(calls, [{ agent: subUUID, title: 'Neon 实现子智能体' }])
}

// 2. Case-insensitive UUID normalization + formatted label stripping + direct callback context shape.
{
  const calls = []
  const text = `查看 [**Neon** \`实现子智能体\`](CONVERSATION://${upperUUID}) 进展。`
  const tree = React.createElement(
    ConvoLinkOpenContext.Provider,
    { value: (arg) => calls.push(arg) },
    React.createElement(Markdown, { text }),
  )
  const html = renderToStaticMarkup(tree)
  assert.match(html, new RegExp(`data-convo-agent="${subUUID}"`))
  const buttons = collectButtons(tree)
  assert.equal(buttons.length, 1)
  buttons[0].onClick()
  assert.deepEqual(calls, [{ agent: subUUID, title: 'Neon 实现子智能体' }])
}

// 3. Invalid conversation:// targets (non-UUID, path traversal) must be rejected (no button, no <a href>).
{
  const calls = []
  const text = '无效链接 [bad](conversation://not-a-uuid) 和 [escape](conversation://../etc/passwd) 不可点击。'
  const tree = React.createElement(
    ConvoLinkOpenContext.Provider,
    { value: { openSub: (arg) => calls.push(arg) } },
    React.createElement(Markdown, { text }),
  )
  const html = renderToStaticMarkup(tree)
  assert.doesNotMatch(html, /<button/, 'invalid conversation:// must not render a button')
  assert.doesNotMatch(html, /<a\s+href/, 'invalid conversation:// must not render an anchor')
  assert.equal(collectButtons(tree).length, 0)
  assert.equal(calls.length, 0)
}

// 4. Fallback rendering without ConvoLinkOpenContext -> static span, no raw conversation:// leakage or broken <a>.
{
  const text = `已派遣 [Neon 实现子智能体](conversation://${subUUID})。`
  const tree = React.createElement(Markdown, { text })
  const html = renderToStaticMarkup(tree)
  assert.doesNotMatch(html, /<button/, 'without context must not render interactive button')
  assert.doesNotMatch(html, /<a\s+href/, 'without context must not render <a href>')
  assert.doesNotMatch(html, /conversation:\/\//, 'without context must not leak raw conversation://')
  assert.match(html, /<span[^>]*class="md-convo-link is-static"[^>]*>Neon 实现子智能体<\/span>/)
}

// 5. Self-link matching selfId renders non-clickable static span and does not invoke openSub.
{
  const calls = []
  const text = `当前会话 [Self](conversation://${selfUUID.toUpperCase()})。`
  const tree = React.createElement(
    ConvoLinkOpenContext.Provider,
    { value: { openSub: (arg) => calls.push(arg), selfId: selfUUID } },
    React.createElement(Markdown, { text }),
  )
  const html = renderToStaticMarkup(tree)
  assert.doesNotMatch(html, /<button/, 'self conversation link must not render interactive button')
  assert.match(html, /<span[^>]*class="md-convo-link is-static"[^>]*>Self<\/span>/)
  assert.equal(collectButtons(tree).length, 0)
  assert.equal(calls.length, 0)
}

// 6. P2-6: Ancestor cycle guard in ConvoLinkOpenContext AND advanceSubagentTrail.
{
  const subA = '11111111-2222-4333-8444-555555555501'
  const subB = '11111111-2222-4333-8444-555555555502'
  const subC = '11111111-2222-4333-8444-555555555503'
  const calls = []
  const text = `回到 [Main](conversation://${selfUUID}) 或 [SubA](conversation://${subA.toUpperCase()}) 不可循环，但 [SubC](conversation://${subC}) 可打开。`
  const tree = React.createElement(
    ConvoLinkOpenContext.Provider,
    { value: { openSub: (arg) => calls.push(arg), selfId: subB, ancestorIds: [selfUUID, subA, subB] } },
    React.createElement(Markdown, { text }),
  )
  const html = renderToStaticMarkup(tree)
  assert.match(html, new RegExp(`<span[^>]*class="md-convo-link is-static"[^>]*data-convo-agent="${selfUUID}"[^>]*>Main</span>`))
  assert.match(html, new RegExp(`<span[^>]*class="md-convo-link is-static"[^>]*data-convo-agent="${subA}"[^>]*>SubA</span>`))
  assert.match(html, new RegExp(`<button[^>]*class="md-convo-link"[^>]*data-convo-agent="${subC}"[^>]*>SubC</button>`))
  const buttons = collectButtons(tree)
  assert.equal(buttons.length, 1, 'only fresh child SubC should be clickable')
  buttons[0].onClick()
  assert.deepEqual(calls, [{ agent: subC, title: 'SubC' }])

  // advanceSubagentTrail rewinds on ancestor hit, closes on main hit, and pushes fresh child.
  const trailAB = [
    { agent: subA, title: 'SubA' },
    { agent: subB, title: 'SubB' },
  ]
  assert.deepEqual(advanceSubagentTrail(trailAB, { agent: subA.toUpperCase(), title: 'SubA' }, selfUUID), [
    { agent: subA, title: 'SubA' },
  ])
  assert.equal(advanceSubagentTrail(trailAB, { agent: selfUUID, title: 'Main' }, selfUUID), null)
  assert.deepEqual(advanceSubagentTrail(trailAB, { agent: subC, title: 'SubC' }, selfUUID), [
    { agent: subA, title: 'SubA' },
    { agent: subB, title: 'SubB' },
    { agent: subC, title: 'SubC' },
  ])
}

// 7. P1-2: agy enables useSubScan (supportsSubScan) and SubBatch summary surfaces scan.model.
{
  assert.equal(supportsSubScan('agy'), true)
  assert.equal(supportsSubScan('claude'), true)
  assert.equal(supportsSubScan(undefined), true)
  assert.equal(supportsSubScan('codex'), false)

  // Static check that Conversation.tsx wires supportsSubScan for both subSummaryCtx and RunningWork.
  const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
  const matches = convoSrc.match(/supportsSubScan\(convo\.bind\?\.agent\)/g) ?? []
  assert.ok(matches.length >= 2, `expected supportsSubScan(convo.bind?.agent) in at least 2 scanOf sites, found ${matches.length}`)

  const subA = '11111111-2222-4333-8444-555555555511'
  const subB = '11111111-2222-4333-8444-555555555512'
  const nowIso = new Date().toISOString()
  const sum = summarizeDispatchedSubagents(
    [
      { id: 't1', name: 'Agent', title: 'Neon Worker', agent_id: subA, done: true, result: 'Created the following subagent:\n{}' },
      { id: 't2', name: 'Agent', title: 'Carbon Worker', agent_id: subB, done: true, result: 'Done cleanly' },
    ],
    {
      running: [{ id: subA, what: 'Neon Worker', kind: 'agent', ts: nowIso }],
      scanned: [{ id: subA, what: 'Neon Worker', model: 'gemini-4-neon-high', tokens: 12000 }],
      now: Date.now() + 5000,
    },
  )
  assert.ok(sum, 'expected summary for 2 dispatched subagents')
  assert.equal(sum.items[0].model, 'gemini-4-neon-high')
  assert.equal(sum.items[0].tokens, 12000)
  assert.equal(sum.items[1].resultLine, 'Done cleanly')
}

console.log('test-agy-subagent-links: all assertions passed')
