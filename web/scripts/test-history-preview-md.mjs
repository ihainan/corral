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
const policyUrl = loadTs('../src/terminal/newAgentPolicy.ts')
const policy = await import(policyUrl)

const markdownUrl = loadTs(
  '../src/terminal/markdown.tsx',
  {
    react: reactStubUrl,
    './Code': codeStubUrl,
    '../i18n': i18nStubUrl,
    'lucide-react': lucideStubUrl,
    '../components/AppLink': appLinkUrl,
    '../linkPolicy': linkPolicyUrl,
  },
  true,
)
const mdMod = await import(markdownUrl)
const { Markdown, SafeMarkdown } = mdMod
assert.equal(typeof SafeMarkdown, 'function', 'SafeMarkdown must be exported from markdown.tsx')

const makeHighlight = (query) => (text) => {
  const segs = policy.splitHighlightSegments(text, query)
  if (segs.length <= 1 && !segs[0]?.hit) return text
  return segs.map((seg, i) =>
    seg.hit
      ? React.createElement('mark', { key: i, className: 'hist-mark' }, seg.text)
      : React.createElement('span', { key: i }, seg.text),
  )
}

// 1. Assistant Markdown renders bold, lists, fenced bash block without raw syntax markers
const sample = [
  '已确认 **PRAGMA 探测** 逻辑：',
  '',
  '- 检查旧表结构与 `thread_source` 列',
  '- 运行以下诊断命令：',
  '',
  '```bash',
  'sqlite3 state_5.sqlite "PRAGMA table_info(threads);"',
  '```',
  '',
  '参考 [官方文档](https://docs.example/sqlite) 与 ![架构图](https://img.example/arch.png)',
  '危险内容：<script>alert(1)</script> [点我](javascript:alert(1)) <img src="https://evil.example/x.png">',
].join('\n')

const html = renderToStaticMarkup(React.createElement(SafeMarkdown, { text: sample }))
assert.ok(html.includes('<strong>PRAGMA 探测</strong>'), `expected <strong>, got ${html}`)
assert.ok(html.includes('<ul>') && html.includes('<li>'), `expected <ul><li>, got ${html}`)
assert.ok(html.includes('<div class="md-code">') && html.includes('<pre>'), `expected fenced code block, got ${html}`)
assert.ok(!html.includes('**PRAGMA'), 'must not leak raw ** markers')
assert.ok(!html.includes('```bash'), 'must not leak raw ```bash fence')
assert.ok(!html.includes('<img'), 'preview must never render <img> tags or auto-load remote images')
assert.ok(!html.includes('<script'), 'raw HTML script tag must be escaped as text')
assert.ok(!html.includes('href="javascript:'), 'javascript: link must be rejected')
assert.ok(html.includes('href="https://docs.example/sqlite"'), 'safe https link must render')
assert.ok(html.includes('href="https://img.example/arch.png"') && html.includes('架构图'), 'remote image renders as link with alt text, matching conversation view')

// 2. Search highlighting works across bold, inline code, list items, AND inside fenced code blocks
const htmlHl = renderToStaticMarkup(
  React.createElement(SafeMarkdown, {
    text: sample,
    highlight: makeHighlight('PRAGMA thread_source'),
  }),
)
assert.ok(
  htmlHl.includes('<strong><mark class="hist-mark">PRAGMA</mark><span> 探测</span></strong>'),
  `expected highlight inside bold text, got ${htmlHl}`,
)
assert.ok(
  htmlHl.includes('<code><mark class="hist-mark">thread_source</mark></code>'),
  `expected highlight inside inline code, got ${htmlHl}`,
)
const preMatch = /<pre[^>]*>([\s\S]*?)<\/pre>/.exec(htmlHl)
assert.ok(preMatch, 'expected <pre> code block')
assert.ok(
  preMatch[1].includes('<mark class="hist-mark">PRAGMA</mark>'),
  `expected highlight inside fenced code block, got ${preMatch[1]}`,
)

// 3. SafeMarkdown falls back to plain text (preserving highlights) when Markdown rendering throws
const fallbackHtml = renderToStaticMarkup(
  React.createElement(SafeMarkdown, {
    text: '**broken** PRAGMA fallback',
    highlight: makeHighlight('PRAGMA'),
    renderImpl: () => {
      throw new Error('simulated markdown crash')
    },
  }),
)
assert.ok(fallbackHtml.includes('md-fallback'), `expected md-fallback class, got ${fallbackHtml}`)
assert.ok(fallbackHtml.includes('**broken**'), 'fallback must preserve raw plain text')
assert.ok(fallbackHtml.includes('<mark class="hist-mark">PRAGMA</mark>'), 'fallback must preserve search highlight')

console.log('history preview markdown tests: ok')
