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
const policyUrl = loadTs('../src/terminal/newAgentPolicy.ts')
const policy = await import(policyUrl)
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

// 4. Truncated preview message hides copy button on unclosed trailing code fence,
//    while preserving copy button on earlier complete code blocks and leaving
//    non-truncated (streaming conversation) rendering unchanged.
{
  const twoBlocks = [
    '先运行完整命令：',
    '',
    '```bash',
    'echo complete',
    '```',
    '',
    '再运行被截断的命令：',
    '',
    '```bash',
    'echo partial_line_cut_off…',
  ].join('\n')

  const truncHtml = renderToStaticMarkup(
    React.createElement(SafeMarkdown, {
      text: twoBlocks,
      truncated: true,
      onCopyCode: () => {},
      copyLabel: 'Copy',
    }),
  )
  const copyBtnsTrunc = truncHtml.match(/class="md-code-copy"/g) || []
  assert.equal(
    copyBtnsTrunc.length,
    1,
    `truncated message with 1 closed + 1 unclosed fence must render exactly 1 copy button, got ${copyBtnsTrunc.length} in ${truncHtml}`,
  )
  assert.ok(truncHtml.includes('echo complete') && truncHtml.includes('echo partial_line_cut_off'), 'both code blocks still render')

  // Non-truncated message ending with ellipsis (e.g. streaming view or normal short text) keeps copy buttons on both
  const nonTruncHtml = renderToStaticMarkup(
    React.createElement(SafeMarkdown, {
      text: twoBlocks,
      onCopyCode: () => {},
      copyLabel: 'Copy',
    }),
  )
  const copyBtnsNormal = nonTruncHtml.match(/class="md-code-copy"/g) || []
  assert.equal(
    copyBtnsNormal.length,
    2,
    `non-truncated message must keep copy buttons on all code blocks (streaming view unchanged), got ${copyBtnsNormal.length}`,
  )
}

// 5. Item 7: Highlight match inside Markdown link target (http & file links) shows and highlights
//    the target address right after the link text ONLY when a query token matches target and not label.
{
  const mdLinks = [
    '文档：[官方文档](https://docs.example/sqlite/wal-mode)',
    '文件：[handler.go](/home/dev/repos/payments/handler.go)',
    '相对：[config.ts](src/billing/config.ts#L12)',
    '文件协议：[notes.md](file:///home/dev/docs/ledger.md#L5)',
    '图片：![架构图](https://img.example/assets/topology.png)',
    '无命中链接：[首页](https://other.example/home)',
    '危险：[bad](javascript:alert("wal-mode"))',
  ].join('\n')

  // 5a. Token only in http URL target -> URL shown after label and highlighted
  const httpTargetHit = renderToStaticMarkup(
    React.createElement(SafeMarkdown, {
      text: mdLinks,
      highlight: makeHighlight('wal-mode'),
      highlightQuery: 'wal-mode',
    }),
  )
  assert.ok(
    httpTargetHit.includes('class="md-link-hit"') &&
      httpTargetHit.includes('<mark class="hist-mark">wal-mode</mark>') &&
      httpTargetHit.includes('https://docs.example/sqlite/'),
    `expected matched http link target to be shown and highlighted, got ${httpTargetHit}`,
  )
  // Unmatched link target must NOT be shown
  assert.ok(!httpTargetHit.includes('(https://other.example/home)'), 'unmatched link must not display its target')
  // Unsafe javascript: link must remain non-clickable
  assert.ok(!httpTargetHit.includes('href="javascript:'), 'javascript: link must stay rejected')

  // 5b. Multi-token: one token in label, another token ONLY in URL target -> target shown and highlighted
  const multiTargetHit = renderToStaticMarkup(
    React.createElement(SafeMarkdown, {
      text: '[docs guide](https://example.com/sqlite-tuning)',
      highlight: makeHighlight('docs sqlite-tuning'),
      highlightQuery: 'docs sqlite-tuning',
    }),
  )
  assert.ok(
    multiTargetHit.includes('class="md-link-hit"') &&
      multiTargetHit.includes('<mark class="hist-mark">sqlite-tuning</mark>'),
    `multi-token target-only match must show and highlight URL target, got ${multiTargetHit}`,
  )

  // 5c. Token already in link label -> do NOT show target
  const labelHitOnly = renderToStaticMarkup(
    React.createElement(SafeMarkdown, {
      text: '[sqlite 文档](https://docs.example/sqlite)',
      highlight: makeHighlight('sqlite'),
      highlightQuery: 'sqlite',
    }),
  )
  assert.ok(
    !labelHitOnly.includes('class="md-link-hit"'),
    `when match is already in link label, target should not be appended, got ${labelHitOnly}`,
  )

  // 5d. File link targets (absolute, relative, file://) and image link target
  const fileTargetHit = renderToStaticMarkup(
    React.createElement(SafeMarkdown, {
      text: mdLinks,
      highlight: makeHighlight('payments billing ledger topology'),
      highlightQuery: 'payments billing ledger topology',
    }),
  )
  assert.ok(fileTargetHit.includes('<mark class="hist-mark">payments</mark>'), `abs file link target should show and highlight: ${fileTargetHit}`)
  assert.ok(fileTargetHit.includes('<mark class="hist-mark">billing</mark>'), `rel file link target should show and highlight: ${fileTargetHit}`)
  assert.ok(fileTargetHit.includes('<mark class="hist-mark">ledger</mark>'), `file:// link target should show and highlight: ${fileTargetHit}`)
  assert.ok(fileTargetHit.includes('<mark class="hist-mark">topology</mark>'), `image link target should show and highlight: ${fileTargetHit}`)
  assert.ok(!fileTargetHit.includes('<img'), 'image link must still never render <img>')

  // 5e. Without highlight (conversation view): NEVER displays link targets
  const noHl = renderToStaticMarkup(React.createElement(Markdown, { text: mdLinks }))
  assert.ok(!noHl.includes('class="md-link-hit"'), 'conversation view without highlight must never show md-link-hit')
}

console.log('history preview markdown tests: ok')
