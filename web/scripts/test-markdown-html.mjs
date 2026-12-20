// Unit + real headless Chromium E2E tests for sanitised inline HTML in Markdown
// file previews (READMEs):
// 1) Table-driven sanitiser & renderer tests (all allowed elements/attributes,
//    relative image resolution, dark/light <picture>, and every forbidden case:
//    mixed-case tags, entity-encoded javascript:, unquoted attributes,
//    multi-line attributes, unclosed tags at EOF).
// 2) Real headless Chromium E2E previewing a README with a centered relative
//    logo, a row of badges, and a dark/light <picture> across 390 / 820 / 1440
//    in both light and dark Corral themes (with opposite OS media scheme),
//    checking centering, theme-driven <picture> switching, and zero horizontal
//    overflow.

import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript-api'
import { appDist } from './app-dist.mjs'
import { stopProcessGroup, testBrowserFlags, waitPageTarget, waitViewportReady } from './cdp-target.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')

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

const { resolvePreviewImageApiUrl, sanitizeSrcset } = await import(htmlSanitizeUrl)
const { Markdown } = await import(markdownUrl)

const resolveImg = (rel) => resolvePreviewImageApiUrl('sess-1', '/home/dev/sample-project/README.md', rel)
const renderMd = (text, opts = {}) =>
  renderToStaticMarkup(
    React.createElement(Markdown, {
      text,
      soft: true,
      allowHtml: true,
      dark: false,
      resolveImageSrc: resolveImg,
      ...opts,
    }),
  )

// ============================================================================
// 1. Table-driven sanitiser & renderer unit tests
// ============================================================================
{
  console.log('[markdown-html] stage 1: table-driven sanitiser tests')

  // Relative image path resolution checks
  assert.equal(
    resolvePreviewImageApiUrl('sess-1', '/home/dev/sample-project/README.md', 'docs/logo.png'),
    '/api/sessions/sess-1/files/view?path=%2Fhome%2Fdev%2Fsample-project%2Fdocs%2Flogo.png',
  )
  assert.equal(
    resolvePreviewImageApiUrl('sess-1', '/home/dev/sample-project/docs/guide.md', '../assets/icon.svg?raw=1#gh-dark-mode-only'),
    '/api/sessions/sess-1/files/svg?path=%2Fhome%2Fdev%2Fsample-project%2Fassets%2Ficon.svg',
  )
  assert.equal(resolvePreviewImageApiUrl('sess-1', '/home/dev/sample-project/README.md', '/etc/passwd'), null)
  assert.equal(
    sanitizeSrcset('docs/a.png 1x, http://insecure.example/x.png 1.5x, javascript:alert(1) 2x, https://cdn.example/b.png 2x', resolveImg),
    '/api/sessions/sess-1/files/view?path=%2Fhome%2Fdev%2Fsample-project%2Fdocs%2Fa.png 1x, https://cdn.example/b.png 2x',
  )

  const cases = [
    {
      name: 'centered relative logo with numeric width',
      input: '<p align="center"><img src="docs/logo.png" width="120" alt="Project Logo"></p>',
      mustInclude: [
        'style="text-align:center"',
        'src="/api/sessions/sess-1/files/view?path=%2Fhome%2Fdev%2Fsample-project%2Fdocs%2Flogo.png"',
        'width="120"',
        'alt="Project Logo"',
        'referrerPolicy="no-referrer"',
      ],
      mustExclude: ['<p align='],
    },
    {
      name: 'multiple badges on one line ignore source target and rel',
      input:
        '<p align="center"><a href="https://example.com/ci" target="_self" rel="opener"><img src="https://img.shields.io/badge/ci-pass-green" height="20" alt="CI"></a> <a href="https://example.com/docs" target="_top"><img src="https://img.shields.io/badge/docs-latest-blue" height="20px" alt="Docs"></a></p>',
      mustInclude: [
        'href="https://example.com/ci"',
        'href="https://example.com/docs"',
        'target="_blank"',
        'rel="noopener noreferrer"',
        'src="https://img.shields.io/badge/ci-pass-green"',
        'src="https://img.shields.io/badge/docs-latest-blue"',
      ],
      mustExclude: ['target="_self"', 'target="_top"', 'rel="opener"'],
    },
    {
      name: 'div align center with h1-h6, b, strong, i, em, br, sub, sup, code, kbd, span',
      input:
        '<div align="center" title="Header"><h1>Title</h1><h2>Sub</h2><h3>H3</h3><h4>H4</h4><h5>H5</h5><h6>H6</h6><span><b>B</b> <strong>S</strong> <i>I</i> <em>E</em><br>H<sub>2</sub>O x<sup>2</sup> <code>fn()</code> <kbd>Ctrl</kbd></span></div>',
      mustInclude: [
        '<div title="Header" style="text-align:center">',
        'data-md-slug="title">Title</h1>',
        'data-md-slug="sub">Sub</h2>',
        'data-md-slug="h3">H3</h3>',
        'data-md-slug="h4">H4</h4>',
        'data-md-slug="h5">H5</h5>',
        'data-md-slug="h6">H6</h6>',
        '<span><b>B</b> <strong>S</strong> <i>I</i> <em>E</em><br/>H<sub>2</sub>O x<sup>2</sup> <code>fn()</code> <kbd>Ctrl</kbd></span>',
      ],
      mustExclude: [],
    },
    {
      name: 'details and summary',
      input: '<details><summary>More options</summary><p>Detail body</p></details>',
      mustInclude: ['<details><summary>More options</summary><p>Detail body</p></details>'],
      mustExclude: [],
    },
    {
      name: 'picture follows Corral light theme (drops dark source)',
      input:
        '<picture><source media="(prefers-color-scheme: dark)" srcset="docs/dark.png"><img src="docs/light.png" alt="Banner" width="50%"></picture>',
      opts: { dark: false },
      mustInclude: [
        '<picture>',
        'src="/api/sessions/sess-1/files/view?path=%2Fhome%2Fdev%2Fsample-project%2Fdocs%2Flight.png"',
        'style="width:50%"',
      ],
      mustExclude: ['docs%2Fdark.png', '<source'],
    },
    {
      name: 'picture follows Corral dark theme (picks dark source without OS media query)',
      input:
        '<picture><source media="(prefers-color-scheme: dark)" srcset="docs/dark.png"><img src="docs/light.png" alt="Banner" width="120px"></picture>',
      opts: { dark: true },
      mustInclude: [
        '<picture><source srcSet="/api/sessions/sess-1/files/view?path=%2Fhome%2Fdev%2Fsample-project%2Fdocs%2Fdark.png"/>',
        'src="/api/sessions/sess-1/files/view?path=%2Fhome%2Fdev%2Fsample-project%2Fdocs%2Flight.png"',
      ],
      mustExclude: ['prefers-color-scheme'],
    },
    {
      name: 'non-color-scheme media on source is dropped',
      input: '<picture><source media="(min-width: 600px)" srcset="docs/wide.png"><img src="docs/fallback.png" alt="F"></picture>',
      mustInclude: ['fallback.png'],
      mustExclude: ['wide.png', '<source'],
    },
    {
      name: 'data:image/* allowed for img src, rejected for data:text/html (keeping alt text) and for a href',
      input:
        '<p><img src="data:image/png;base64,iVBORw0KGgo=" alt="Tiny"><img src="data:text/html,<script>alert(1)</script>" alt="Bad"><a href="data:image/png;base64,iVBORw0KGgo=">NoDataLink</a></p>',
      mustInclude: ['src="data:image/png;base64,iVBORw0KGgo="', 'Bad', 'NoDataLink'],
      mustExclude: ['data:text/html', 'href="data:', 'alt="Bad"'],
    },
    {
      name: 'http:// images are dropped keeping alt text while http:// link hrefs remain',
      input:
        '<p><a href="http://example.com/legacy"><img src="http://img.example.test/badge.svg" alt="HTTP Badge"></a> <img src="http://img.example.test/logo.png" alt="Plain HTTP Logo"></p>',
      mustInclude: ['href="http://example.com/legacy"', '>HTTP Badge</a>', 'Plain HTTP Logo'],
      mustExclude: ['<img', 'http://img.example.test'],
    },
    {
      name: 'http:// picture source and img drop picture wrapper and keep alt text',
      input:
        '<picture><source media="(prefers-color-scheme: dark)" srcset="http://img.example.test/dark.png"><img src="http://img.example.test/light.png" alt="Legacy Banner"></picture>',
      mustInclude: ['Legacy Banner'],
      mustExclude: ['<picture', '<source', '<img', 'http://img.example.test'],
    },
    {
      name: 'forbidden script/style/iframe/object/embed dropped with content; form drops tag keeping text',
      input:
        '<div><script>alert("xss")</script><style>body{display:none}</style><iframe src="https://evil.example">frame-fallback</iframe><object data="https://evil.example">obj-fallback</object><embed src="https://evil.example"><form action="https://evil.example"><input value="x">KeepFormText</form><section>KeepSection</section></div>',
      mustInclude: ['KeepFormText', 'KeepSection'],
      mustExclude: [
        '<script',
        'alert(',
        '<style',
        'display:none',
        '<iframe',
        'frame-fallback',
        '<object',
        'obj-fallback',
        '<embed',
        '<form',
        '<input',
        '<section',
      ],
    },
    {
      name: 'mixed-case tags and attributes',
      input:
        '<DiV AlIgN="CeNtEr"><ScRiPt>boom()</sCrIpT><ImG SRC="docs/logo.png" WIDTH="100PX" ONERROR="alert(1)" STYLE="color:red"><A HrEf="JaVaScRiPt:alert(1)">BadLink</A></DiV>',
      mustInclude: ['style="text-align:center"', 'docs%2Flogo.png', 'width="100"', 'BadLink'],
      mustExclude: ['<script', 'boom', 'onerror', 'color:red', 'javascript:', '<a '],
    },
    {
      name: 'entity-encoded and whitespace-obfuscated javascript:/vbscript:/data: links stripped',
      input: [
        '<p>',
        '<a href="&#106;avascript:alert(1)">dec-js</a>',
        '<a href="&#x6a;&#x61;vascript:alert(1)">hex-js</a>',
        '<a href="&#106avascript:alert(1)">nosemi-js</a>',
        '<a href="java&#x09;script:alert(1)">tab-js</a>',
        '<a href="vbscript:msgbox(1)">vbs</a>',
        '<a href="data:text/html;base64,PHNjcmlwdD4=">data-html</a>',
        '<img src="&#106;avascript:alert(1)" alt="bad-img">',
        '</p>',
      ].join(' '),
      mustInclude: ['dec-js', 'hex-js', 'nosemi-js', 'tab-js', 'vbs', 'data-html', 'bad-img'],
      mustExclude: ['<a ', 'href=', 'javascript:', 'vbscript:', 'data:text/html', '<img'],
    },
    {
      name: 'event attributes and style attributes stripped',
      input: '<p align="right" onclick="evil()" onmouseover="evil2()" style="position:fixed;inset:0">Clean text</p>',
      mustInclude: ['style="text-align:right"', 'Clean text'],
      mustExclude: ['onclick', 'onmouseover', 'position:fixed'],
    },
    {
      name: 'invalid align and width/height rejected',
      input: '<p align="justify"><img src="https://example.com/a.png" width="120px;color:red" height="calc(10px)" alt="Ok"></p>',
      mustInclude: ['src="https://example.com/a.png"', 'alt="Ok"'],
      mustExclude: ['justify', 'color:red', 'calc('],
    },
    {
      name: 'unquoted attributes parsed safely',
      input: '<p align=center><img src=docs/logo.png width=120 onerror=alert(1)><a href=javascript:alert(1)>unquoted-bad</a><a href=https://example.com/ok>unquoted-ok</a></p>',
      mustInclude: [
        'style="text-align:center"',
        'docs%2Flogo.png',
        'width="120"',
        'unquoted-bad',
        'href="https://example.com/ok"',
        'unquoted-ok',
      ],
      mustExclude: ['onerror', 'javascript:'],
    },
    {
      name: 'attributes split across lines',
      input: '<p\n  align="center"\n>\n  <img\n    src="docs/logo.png"\n    width="140"\n    alt="Multiline Logo"\n  />\n</p>',
      mustInclude: ['style="text-align:center"', 'docs%2Flogo.png', 'width="140"', 'alt="Multiline Logo"'],
      mustExclude: ['&lt;img', '&lt;p'],
    },
    {
      name: 'unclosed tags at end of file close cleanly without crashing or leaking',
      input: '<div align="center"><b>Still bold at EOF',
      mustInclude: ['<div style="text-align:center"><b>Still bold at EOF</b></div>'],
      mustExclude: [],
    },
    {
      name: 'item 3: non-tags and incomplete tags stay literal text without losing trailing text',
      input: [
        'If x<y then run the command.',
        '',
        'Check a <b and c, use <file> here, heart <3, and a < b.',
        '',
        'Inline code `<b>not bold</b>` and `<script>nope</script>` stay literal.',
        '',
        '```html',
        '<div align="center"><img src="docs/logo.png"></div>',
        '```',
      ].join('\n'),
      mustInclude: [
        'If x&lt;y then run the command.',
        'Check a &lt;b and c, use &lt;file&gt; here, heart &lt;3, and a &lt; b.',
        '<code>&lt;b&gt;not bold&lt;/b&gt;</code>',
        '<code>&lt;script&gt;nope&lt;/script&gt;</code>',
        '&lt;div align=&quot;center&quot;&gt;&lt;img src=&quot;docs/logo.png&quot;&gt;&lt;/div&gt;',
      ],
      mustExclude: ['<img', '<script', '<b>not bold'],
    },
    {
      name: 'item 5: comment followed immediately by Markdown resumes Markdown on next line',
      input: ['<!-- generated -->', 'Run `cmd <file>` now.', '## Next', '- Step'].join('\n'),
      mustInclude: ['<code>cmd &lt;file&gt;</code>', '<h4', 'Next</h4>', '<ul><li>Step</li></ul>'],
      mustExclude: ['generated'],
    },
    {
      name: 'item 5: logo block followed immediately by Markdown table renders the table',
      input: [
        '<p align="center"><img src="docs/logo.png" width="120" alt="Logo"></p>',
        '| Col A | Col B |',
        '| ----- | ----- |',
        '| 1     | 2     |',
      ].join('\n'),
      mustInclude: ['docs%2Flogo.png', '<table>', '<th>Col A</th>', '<td>1</td>'],
      mustExclude: ['| Col A |'],
    },
    {
      name: 'item 6: multi-line comment with blank lines stays hidden',
      input: ['<!--', 'hidden one', '', 'hidden two', '-->', 'Visible after comment'].join('\n'),
      mustInclude: ['<p>Visible after comment</p>'],
      mustExclude: ['hidden one', 'hidden two', '-->'],
    },
    {
      name: 'item 6: details container wraps Markdown list across blank lines',
      input: ['<details><summary>Install steps</summary>', '', '- Step 1', '- Step 2', '', '</details>'].join('\n'),
      mustInclude: ['<details><summary>Install steps</summary><ul><li>Step 1</li><li>Step 2</li></ul></details>'],
      mustExclude: [],
    },
    {
      name: 'item 6: div align=center wraps Markdown across blank lines (README lines 9-13)',
      input: ['<div align="center">', '', '**English** | [简体中文](README.zh-CN.md)', '', '</div>'].join('\n'),
      mustInclude: ['<div style="text-align:center"><p><strong>English</strong> | 简体中文</p></div>'],
      mustExclude: [],
    },
    {
      name: 'item 6: unclosed container wraps remaining Markdown and closes at EOF',
      input: ['<div align="center">', '', 'Centered until **EOF**'].join('\n'),
      mustInclude: ['<div style="text-align:center"><p>Centered until <strong>EOF</strong></p></div>'],
      mustExclude: [],
    },
    {
      name: 'item 7: HTML inside Markdown links and emphasis renders',
      input: [
        '[<img src="docs/badge.svg" alt="Build">](https://example.org)',
        '',
        '**Press <kbd>Esc</kbd>** and *use <code>--flag</code>* and ~~old <b>v1</b>~~.',
      ].join('\n'),
      mustInclude: [
        'href="https://example.org/"',
        'src="/api/sessions/sess-1/files/svg?path=%2Fhome%2Fdev%2Fsample-project%2Fdocs%2Fbadge.svg"',
        '<strong>Press <kbd>Esc</kbd></strong>',
        '<em>use <code>--flag</code></em>',
        '<del>old <b>v1</b></del>',
      ],
      mustExclude: ['&lt;img', '&lt;kbd&gt;'],
    },
    {
      name: 'item B: inline closing </details> and indented list </details> close cross-block container; mismatched close does not',
      input: [
        '<details><summary>Steps</summary>',
        '',
        'Done.</details>',
        '',
        '## FAQ',
        '',
        'Always visible.',
        '',
        '<details><summary>ListSteps</summary>',
        '',
        '- Step 1',
        '- Step 2',
        '  </details>',
        '',
        '## AfterList',
        '',
        '<details><summary>KeepOpen</summary>',
        '',
        'Mismatch</div>',
        '',
        'Still inside.',
        '',
        '</details>',
      ].join('\n'),
      mustInclude: [
        '<details><summary>Steps</summary><p>Done.</p></details><h4',
        'data-md-slug="faq">FAQ</h4><p>Always visible.</p>',
        '<details><summary>ListSteps</summary><ul><li>Step 1</li><li>Step 2</li></ul></details><h4',
        'data-md-slug="afterlist">AfterList</h4>',
        '<details><summary>KeepOpen</summary><p>Mismatch</p><p>Still inside.</p></details>',
      ],
      mustExclude: [],
    },
    {
      name: 'item E: inline code is opaque to HTML balance so trailing two-space and backslash hard breaks stay',
      input: [
        'Call `<Widget />` here.  ',
        'Now run it.',
        '',
        'Call `<Widget />` again.\\',
        'Next line.',
      ].join('\n'),
      mustInclude: [
        '<code>&lt;Widget /&gt;</code> here.<br/>Now run it.',
        '<code>&lt;Widget /&gt;</code> again.<br/>Next line.',
      ],
      mustExclude: ['again.\\'],
    },
    {
      name: 'item F: unclosed HTML comment hides everything to EOF',
      input: ['Visible before', '', '<!-- Draft', 'This paragraph is unfinished.', '', 'Still hidden.'].join('\n'),
      mustInclude: ['<p>Visible before</p>'],
      mustExclude: ['Draft', 'unfinished', 'Still hidden', '&lt;!--'],
    },
    {
      name: 'item G: heading slugs keep inline code verbatim (List<T> -> listt, List -> list)',
      input: ['## `List<T>`', '', '## List'].join('\n'),
      mustInclude: ['data-md-slug="listt"', 'data-md-slug="list"'],
      mustExclude: ['data-md-slug="list-1"'],
    },
    {
      name: 'heading slugs drop link targets, self-closing tags and comments (as GitHub)',
      input: ['## [`foo`](guide.md)', '', '## [`Guide`](https://example.org)', '', '## A<br/>B', '', '## C<!--note-->D'].join('\n'),
      mustInclude: ['data-md-slug="foo"', 'data-md-slug="guide"', 'data-md-slug="ab"', 'data-md-slug="cd"'],
      mustExclude: ['data-md-slug="fooguidemd"', 'data-md-slug="guidehttpsexampleorg"', 'data-md-slug="abrb"', 'note'],
    },
    {
      name: 'item J: HTML inside absolute-path link renders in file preview',
      input: 'Press [<kbd>Esc</kbd>](/guide.md) now.',
      mustInclude: ['<kbd>Esc</kbd>'],
      mustExclude: ['&lt;kbd&gt;'],
    },
    {
      name: 'item 8: GitHub-style slug ids on Markdown and HTML headings with duplicate suffixes',
      input: [
        '<h1 align="center">My Project!</h1>',
        '',
        '## Getting Started',
        '',
        '### What\'s New_1?',
        '',
        '## Repeat',
        '',
        '## Repeat',
        '',
        '## Repeat',
      ].join('\n'),
      mustInclude: [
        'data-md-slug="my-project"',
        'data-md-slug="getting-started"',
        'data-md-slug="whats-new_1"',
        'data-md-slug="repeat"',
        'data-md-slug="repeat-1"',
        'data-md-slug="repeat-2"',
      ],
      mustExclude: [],
    },
    {
      name: 'inline HTML in Markdown paragraph preserves backtick code literal',
      input: 'Press <kbd>Ctrl</kbd>+<kbd>K</kbd> or write `<b>literal</b>` and <b>bold</b>.',
      mustInclude: ['<kbd>Ctrl</kbd>+<kbd>K</kbd>', '<code>&lt;b&gt;literal&lt;/b&gt;</code>', '<b>bold</b>'],
      mustExclude: [],
    },
    {
      name: 'default Markdown (allowHtml=false) never renders raw HTML images or scripts',
      input: '<p align="center"><img src="https://evil.example/x.png"><script>alert(1)</script></p>',
      opts: { allowHtml: false },
      mustInclude: ['&lt;p align=&quot;center&quot;&gt;'],
      mustExclude: ['<img', '<script'],
    },
  ]

  for (const tc of cases) {
    const html = renderMd(tc.input, tc.opts)
    for (const s of tc.mustInclude) {
      assert.ok(html.includes(s), `[${tc.name}] expected output to include ${JSON.stringify(s)}, got:\n${html}`)
    }
    for (const s of tc.mustExclude) {
      assert.ok(!html.includes(s), `[${tc.name}] expected output NOT to include ${JSON.stringify(s)}, got:\n${html}`)
    }
  }
  // Item 8: two separate preview renders must scope heading ids differently so they never clash.
  const hA = renderMd('## Overview')
  const hB = renderMd('## Overview')
  const idA = /id="([^"]+)"/.exec(hA)?.[1]
  const idB = /id="([^"]+)"/.exec(hB)?.[1]
  assert.ok(idA && idA.endsWith('-overview'), `expected scoped overview id in preview A, got: ${hA}`)
  assert.ok(idB && idB.endsWith('-overview'), `expected scoped overview id in preview B, got: ${hB}`)
  assert.notEqual(idA, idB, `two Markdown previews must not emit colliding heading ids (${idA} === ${idB})`)

  // Item C: linear-time multi-line inline HTML (900 and 3,600 lines under 300ms).
  const mkInlineIndex = (n) =>
    '<span>\n' +
    Array.from({ length: n }, (_, i) => `<b>item-${String(i).padStart(4, '0')}</b>: summary entry text here<br>`).join('\n') +
    '\n</span>'
  const t900Start = performance.now()
  const out900 = renderMd(mkInlineIndex(900))
  const ms900 = performance.now() - t900Start
  assert.ok(out900.includes('<b>item-0000</b>'), 'item C: 900-line index must render')
  const t3600Start = performance.now()
  const out3600 = renderMd(mkInlineIndex(3600))
  const ms3600 = performance.now() - t3600Start
  assert.ok(out3600.includes('<b>item-0000</b>'), 'item C: 3600-line index must render')
  assert.ok(ms3600 < 300, `item C: 3,600-line multi-line inline HTML must render in < 300ms (got ${ms3600.toFixed(1)}ms; 900 lines=${ms900.toFixed(1)}ms)`)

  // Item D: 10,000 nested cross-block <div>s must cap depth (<= 64) without stack overflow.
  const deepDivsMd = '<div>\n\n'.repeat(10_000) + 'deep leaf\n\n' + '</div>\n\n'.repeat(10_000)
  const deepHtml = renderMd(deepDivsMd)
  assert.ok(deepHtml.includes('deep leaf'), 'item D: deep nested divs must preserve leaf text')
  let curDepth = 0
  let maxDepth = 0
  for (const m of deepHtml.matchAll(/<\/?div\b/g)) {
    if (m[0] === '<div') {
      curDepth++
      if (curDepth > maxDepth) maxDepth = curDepth
    } else {
      curDepth--
    }
  }
  assert.ok(maxDepth <= 66, `item D: cross-block container depth must be capped (got maxDepth=${maxDepth})`)

  console.log(`[markdown-html] stage 1: all ${cases.length} table-driven cases + perf (${ms900.toFixed(1)}ms/900L, ${ms3600.toFixed(1)}ms/3600L) + depth-cap (${maxDepth}) passed`)
}

// ============================================================================
// 2. Real headless Chromium E2E test across 390 / 820 / 1440 x light / dark
// ============================================================================
function findChromium() {
  const candidates = [
    process.env.CHROME_BIN,
    '/usr/bin/chromium',
    '/usr/bin/chromium-browser',
    '/usr/bin/google-chrome',
    '/usr/bin/google-chrome-stable',
  ].filter(Boolean)
  const pwCache = join(homedir(), '.cache', 'ms-playwright')
  if (existsSync(pwCache)) {
    try {
      for (const entry of readdirSync(pwCache).sort().reverse()) {
        if (entry.startsWith('chromium_headless_shell-')) {
          candidates.push(join(pwCache, entry, 'chrome-headless-shell-linux64', 'chrome-headless-shell'))
        } else if (entry.startsWith('chromium-')) {
          candidates.push(join(pwCache, entry, 'chrome-linux64', 'chrome'))
        }
      }
    } catch {
      // ignore
    }
  }
  return candidates.find((p) => p && existsSync(p)) ?? null
}

const STATIC_MIME = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.mjs': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.json': 'application/json; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.woff2': 'font/woff2',
}

// 1x1 PNG fixtures (valid PNGs with distinct byte sizes for logo / light / dark / badges).
const PNG_1X1 = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==',
  'base64',
)

const SVG_BADGE = (label, color) =>
  `<svg xmlns="http://www.w3.org/2000/svg" width="96" height="20"><rect width="96" height="20" rx="3" fill="${color}"/><text x="48" y="14" fill="#fff" font-size="11" text-anchor="middle" font-family="sans-serif">${label}</text></svg>`

const bin = findChromium()
if (!bin) {
  if (process.env.CI) throw new Error('Chromium not found in CI for test-markdown-html.mjs')
  console.log('[markdown-html] SKIP browser stage: Chromium not found')
  process.exit(0)
}

const distDir = await appDist(webDir)
assert.ok(existsSync(join(distDir, 'index.html')), 'web/dist/index.html must exist; run pnpm build first')

// Read the exact Content-Security-Policy from internal/web/server.go so the
// browser test enforces the real server CSP and cannot drift from Go.
function readServerCspTemplate() {
  const serverGoPath = resolve(webDir, '..', 'internal', 'web', 'server.go')
  const src = readFileSync(serverGoPath, 'utf8')
  const fnMatch = /func\s+\([^)]*\)\s+withHeaders\([^)]*\)[^{]*\{[\s\S]*?csp\s*:=\s*([\s\S]*?)\n\s*return\s+http\.HandlerFunc/.exec(src)
  assert.ok(fnMatch, `failed to extract CSP from ${serverGoPath}`)
  const expr = fnMatch[1]
  const parts = []
  const tokenRe = /"((?:\\.|[^"\\])*)"|wsOrigins\([^)]*\)/g
  let m
  while ((m = tokenRe.exec(expr)) !== null) {
    parts.push(m[1] !== undefined ? m[1] : '__WS_ORIGINS__')
  }
  const tmpl = parts.join('')
  assert.ok(
    tmpl.includes("default-src 'self'") && tmpl.includes('img-src ') && tmpl.includes('__WS_ORIGINS__'),
    `unexpected CSP template parsed from ${serverGoPath}: ${JSON.stringify(tmpl)}`,
  )
  return tmpl
}

const serverCspTemplate = readServerCspTemplate()

let prefs = { lang: 'en', termTheme: 'ui', onboardingDismissed: true }
let prefsSeq = 1
const imageHits = []
const httpsBadgeHits = []
let activeTransfers = 0
let maxConcurrentTransfers = 0
let busy429Count = 0
let imageVersion = 1

const HTTPS_BADGE_HOST = 'https://img.example.test'
const repoReadmeText = readFileSync(resolve(webDir, '..', 'README.md'), 'utf8')
const deepDivsFileText = '<div>\n\n'.repeat(10_000) + 'deep leaf\n\n' + '</div>\n\n'.repeat(10_000)
const freshMdText = () => [
  '# Fresh Image Reopen Test',
  '',
  '<p align="center">',
  '  <img src="fresh/photo.png" width="80" height="60" alt="Fresh PNG">',
  '  <img src="fresh/badge.svg" width="96" height="20" alt="Fresh SVG">',
  '</p>',
].join('\n')

const readmeText = () => [
  '<div align="center">',
  '  <img src="docs/logo.png" width="120" height="120" alt="Sample Logo">',
  '  <h1>Sample Project</h1>',
  '  <p>',
  `    <a href="https://example.com/build" target="_self" rel="opener"><img src="${HTTPS_BADGE_HOST}/badge-build.svg" width="96" height="20" alt="Build"></a>`,
  `    <a href="https://example.com/license"><img src="${HTTPS_BADGE_HOST}/badge-license.svg" width="96" height="20" alt="License"></a>`,
  `    <a href="https://example.com/release"><img src="${HTTPS_BADGE_HOST}/badge-release.svg" width="96" height="20" alt="Release"></a>`,
  `    <a href="https://example.com/docs"><img src="${HTTPS_BADGE_HOST}/badge-docs.svg" width="96" height="20" alt="Docs"></a>`,
  '    <a href="http://example.com/http-only"><img src="http://img.example.test/badge-http.svg" width="96" height="20" alt="HTTP Badge Alt"></a>',
  '  </p>',
  '  <picture>',
  '    <source media="(prefers-color-scheme: dark)" srcset="docs/banner-dark.png">',
  '    <img src="docs/banner-light.png" width="600" alt="Architecture Banner">',
  '  </picture>',
  '</div>',
  '',
  '<details><summary>Quick notes</summary>',
  '',
  '- Press <kbd>Ctrl</kbd>+<kbd>K</kbd> for palette.',
  '- Second list item inside details.',
  '',
  '</details>',
  '',
  '<script>window.__xssRan = true</script>',
  '<p onclick="window.__xssRan = true"><a href="&#106;avascript:window.__xssRan=true">SafeTextOnly</a></p>',
  '',
  '## Overview',
  '',
  'Standard Markdown paragraph below the README header.',
].join('\n')

const galleryMdText = () => [
  '# Image Queue Test',
  '',
  '<p align="center">',
  '  <img src="assets/icon.svg" width="48" height="48" alt="Local SVG">',
  '  <img src="assets/shot-1.png" width="80" height="60" alt="Shot 1">',
  '  <img src="assets/shot-2.png" width="80" height="60" alt="Shot 2">',
  '  <img src="assets/shot-3.png" width="80" height="60" alt="Shot 3">',
  '  <img src="assets/shot-4.png" width="80" height="60" alt="Shot 4">',
  '  <img src="assets/shot-5.png" width="80" height="60" alt="Shot 5">',
  '  <img src="assets/shot-6.png" width="80" height="60" alt="Shot 6">',
  '  <img src="assets/shot-7.png" width="80" height="60" alt="Shot 7">',
  '</p>',
].join('\n')

let baseUrl = ''
let appCsp = ''
const server = http.createServer((req, res) => {
  const url = new URL(req.url, 'http://127.0.0.1')
  const p = url.pathname
  const secHeaders = {
    'Content-Security-Policy': appCsp,
    'Referrer-Policy': 'same-origin',
    'X-Content-Type-Options': 'nosniff',
  }
  const sendJson = (obj, code = 200) => {
    const body = JSON.stringify(obj)
    res.writeHead(code, { ...secHeaders, 'Content-Type': 'application/json; charset=utf-8' })
    res.end(body)
  }

  if (p === '/api/bootstrap') {
    return sendJson({
      version: 'v0.2.0',
      commit: 'deadbeef',
      setup_needed: false,
      user: { id: 1, username: 'dev', display_name: 'Dev', role: 'admin', has_password: true },
      default_language: prefs.lang,
      upload_max_bytes: 100 << 20,
    })
  }
  if (p === '/api/me') {
    return sendJson({ id: 1, username: 'dev', display_name: 'Dev', role: 'admin', has_password: true })
  }
  if (p === '/api/me/settings') {
    if (req.method === 'PUT' || req.method === 'PATCH') {
      let raw = ''
      req.on('data', (c) => (raw += c))
      req.on('end', () => {
        try {
          const body = JSON.parse(raw)
          prefs = { ...prefs, ...(body.set || body.prefs || body) }
          prefsSeq++
        } catch {
          // ignore
        }
        sendJson(prefs)
      })
      return
    }
    return sendJson(prefs)
  }
  if (p === '/api/hosts') {
    return sendJson([{ id: 1, name: 'dev-box', address: '10.0.0.10', port: 22, username: 'dev', auth: 'key', host_key_trusted: true }])
  }
  const nowSec = Math.floor(Date.now() / 1000)
  const sessObj = { id: 'sess-1', host_id: 1, host_name: 'dev-box', state: 'running', persistence: 'herdr', mux_session: 'work', created_at: nowSec - 300, viewers: 1, cols: 120, rows: 40, title: 'dev-box' }
  if (p === '/api/sessions') {
    return sendJson([sessObj])
  }
  if (p === '/api/sessions/sess-1') {
    return sendJson(sessObj)
  }
  if (p === '/api/sessions/sess-1/files/cwd') {
    return sendJson({ path: '/home/dev/sample-project' })
  }
  if (p === '/api/sessions/sess-1/files') {
    return sendJson({
      path: '/home/dev/sample-project',
      entries: [
        { name: 'README.md', type: 'file', size: 1024, mtime: nowSec - 50 },
        { name: 'GALLERY.md', type: 'file', size: 1024, mtime: nowSec - 40 },
        { name: 'REPO_README.md', type: 'file', size: repoReadmeText.length, mtime: nowSec - 30 },
        { name: 'DEEP_DIVS.md', type: 'file', size: deepDivsFileText.length, mtime: nowSec - 20 },
        { name: 'FRESH.md', type: 'file', size: 256, mtime: nowSec - 10 },
      ],
      truncated: false,
    })
  }
  if (p === '/api/sessions/sess-1/files/text') {
    const fp = url.searchParams.get('path') || '/home/dev/sample-project/README.md'
    const text = fp.endsWith('/GALLERY.md')
      ? galleryMdText()
      : fp.endsWith('/REPO_README.md')
        ? repoReadmeText
        : fp.endsWith('/DEEP_DIVS.md')
          ? deepDivsFileText
          : fp.endsWith('/FRESH.md')
            ? freshMdText()
            : readmeText()
    return sendJson({ path: fp, size: text.length, text, cut: false, tail: false })
  }
  if (p === '/api/sessions/sess-1/files/view' || p === '/api/sessions/sess-1/files/svg') {
    const fp = url.searchParams.get('path') || ''
    // Enforce the real server's 2-concurrent-transfer limit per session (429 busy).
    if (activeTransfers >= 2) {
      busy429Count++
      return sendJson({ error: 'busy', message: 'too many concurrent file transfers' }, 429)
    }
    activeTransfers++
    if (activeTransfers > maxConcurrentTransfers) maxConcurrentTransfers = activeTransfers
    imageHits.push(fp)
    const isSvg = p.endsWith('/files/svg')
    const ver = imageVersion
    setTimeout(() => {
      activeTransfers = Math.max(0, activeTransfers - 1)
      if (isSvg) {
        res.writeHead(200, {
          'Content-Type': 'image/svg+xml',
          'Cache-Control': 'no-store',
          'X-Content-Type-Options': 'nosniff',
          'Referrer-Policy': 'no-referrer',
          'Content-Security-Policy': "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:; frame-ancestors 'none'",
        })
        res.end(SVG_BADGE(`v${ver}`, ver > 1 ? '#dc2626' : '#0f766e'))
      } else {
        res.writeHead(200, {
          'Content-Type': 'image/png',
          'Cache-Control': 'no-store',
          'X-Content-Type-Options': 'nosniff',
          'Content-Security-Policy': "sandbox; default-src 'none'",
        })
        res.end(PNG_1X1)
      }
    }, 35)
    return
  }
  if (p.startsWith('/api/')) {
    return sendJson({})
  }

  // Static files from web/dist
  const rel = p === '/' ? 'index.html' : p.replace(/^\/+/, '')
  let filePath = join(distDir, rel)
  if (!existsSync(filePath) || statSync(filePath).isDirectory()) {
    filePath = join(distDir, 'index.html')
  }
  res.writeHead(200, { ...secHeaders, 'Content-Type': STATIC_MIME[extname(filePath)] || 'application/octet-stream' })
  res.end(readFileSync(filePath))
})

await new Promise((r) => server.listen(0, '127.0.0.1', r))
baseUrl = `http://127.0.0.1:${server.address().port}`
appCsp = serverCspTemplate.replace('__WS_ORIGINS__', `ws://127.0.0.1:${server.address().port}`)

const cacheBase = join(webDir, 'node_modules', '.cache', 'markdown-html')
mkdirSync(cacheBase, { recursive: true })
const userDataDir = mkdtempSync(join(cacheBase, 'chrome-'))

const proc = spawn(
  bin,
  [
    '--headless=new',
    '--disable-gpu',
    '--disable-dev-shm-usage',
    '--no-sandbox',
    `--user-data-dir=${userDataDir}`,
    ...testBrowserFlags,
    '--remote-debugging-port=0',
    'about:blank',
  ],
  { stdio: ['ignore', 'pipe', 'pipe'], detached: true },
)

let stderrBuf = ''
const wsUrl = await new Promise((resolveWs, rejectWs) => {
  const timer = setTimeout(() => rejectWs(new Error(`Chromium CDP timed out: ${stderrBuf}`)), 60000)
  proc.stderr.on('data', (chunk) => {
    stderrBuf = (stderrBuf + chunk.toString()).slice(-4096)
    const m = /DevTools listening on (ws:\/\/[^\s]+)/.exec(stderrBuf)
    if (m) {
      clearTimeout(timer)
      resolveWs(m[1])
    }
  })
  proc.on('exit', (code, sig) => {
    clearTimeout(timer)
    rejectWs(new Error(`Chromium exited early (${code}/${sig}): ${stderrBuf}`))
  })
})

let ws = null
try {
  const cdpPort = new URL(wsUrl).port
  const target = await waitPageTarget(cdpPort)
  ws = new WebSocket(target.webSocketDebuggerUrl)
  await new Promise((res, rej) => {
    ws.addEventListener('open', res, { once: true })
    ws.addEventListener('error', rej, { once: true })
  })

  let nextId = 1
  const pending = new Map()
  const cdp = (method, params = {}) =>
    new Promise((res, rej) => {
      const id = nextId++
      pending.set(id, { res, rej })
      ws.send(JSON.stringify({ id, method, params }))
    })
  ws.addEventListener('message', (ev) => {
    const msg = JSON.parse(String(ev.data))
    if (msg.method === 'Fetch.requestPaused') {
      const { requestId, request } = msg.params
      const reqUrl = request?.url || ''
      if (
        reqUrl.startsWith(`${HTTPS_BADGE_HOST}/badge-`) ||
        reqUrl.startsWith('https://img.shields.io/') ||
        reqUrl.startsWith('https://github.com/')
      ) {
        httpsBadgeHits.push(reqUrl)
        const label = reqUrl.startsWith(`${HTTPS_BADGE_HOST}/badge-`)
          ? reqUrl.slice(`${HTTPS_BADGE_HOST}/badge-`.length).replace(/\.svg$/, '')
          : 'badge'
        const svg = SVG_BADGE(label, '#2563eb')
        cdp('Fetch.fulfillRequest', {
          requestId,
          responseCode: 200,
          responseHeaders: [
            { name: 'Content-Type', value: 'image/svg+xml' },
            { name: 'Cache-Control', value: 'no-store' },
          ],
          body: Buffer.from(svg, 'utf8').toString('base64'),
        }).catch((err) => {
          console.error('[markdown-html] Fetch.fulfillRequest failed:', err)
        })
      } else {
        cdp('Fetch.continueRequest', { requestId }).catch(() => {})
      }
      return
    }
    if (msg.id && pending.has(msg.id)) {
      const { res, rej } = pending.get(msg.id)
      pending.delete(msg.id)
      if (msg.error) rej(new Error(msg.error.message))
      else res(msg.result)
    }
  })
  const evalJson = async (expression) => {
    const r = await cdp('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true })
    if (r.exceptionDetails) throw new Error(JSON.stringify(r.exceptionDetails))
    return r.result.value
  }
  const waitFor = async (expr, label, timeoutMs = 10000) => {
    const end = Date.now() + timeoutMs
    while (Date.now() < end) {
      const v = await evalJson(expr)
      if (v) return v
      await new Promise((r) => setTimeout(r, 30))
    }
    throw new Error(`Timed out waiting for: ${label}`)
  }

  await cdp('Page.enable')
  await cdp('Page.addScriptToEvaluateOnNewDocument', {
    source: `
      window.__cspViolations = [];
      document.addEventListener('securitypolicyviolation', (e) => {
        window.__cspViolations.push({ directive: e.violatedDirective, blockedURI: e.blockedURI });
      });
    `,
  })
  await cdp('Fetch.enable', {
    patterns: [
      { urlPattern: `${HTTPS_BADGE_HOST}/*`, requestStage: 'Request' },
      { urlPattern: 'https://img.shields.io/*', requestStage: 'Request' },
      { urlPattern: 'https://github.com/*/badge.svg*', requestStage: 'Request' },
    ],
  })
  const viewports = [
    { name: 'phone-390', w: 390, h: 844, mobile: true },
    { name: 'tablet-820', w: 820, h: 1180, mobile: true },
    { name: 'desktop-1440', w: 1440, h: 900, mobile: false },
  ]

  for (const theme of ['light', 'dark']) {
    prefs = { lang: 'en', termTheme: 'ui', onboardingDismissed: true }
    prefsSeq++
    // Set OS prefers-color-scheme to the OPPOSITE of Corral's theme so we prove
    // <picture><source media="(prefers-color-scheme: dark)"> follows Corral's theme!
    const osScheme = theme === 'dark' ? 'light' : 'dark'
    await cdp('Emulation.setEmulatedMedia', {
      features: [{ name: 'prefers-color-scheme', value: osScheme }],
    })

    for (const vp of viewports) {
      imageHits.length = 0
      httpsBadgeHits.length = 0
      await cdp('Emulation.setDeviceMetricsOverride', {
        width: vp.w,
        height: vp.h,
        deviceScaleFactor: vp.mobile ? 2 : 1,
        mobile: vp.mobile,
      })
      await cdp('Page.navigate', { url: `${baseUrl}/hosts` })
      await waitViewportReady(evalJson, vp.w, vp.h, { mobile: vp.mobile })
      await evalJson(`(() => { localStorage.setItem('corral.theme', ${JSON.stringify(theme)}); localStorage.setItem('corral.lang', 'en'); })()`)
      await cdp('Page.navigate', { url: `${baseUrl}/t/sess-1?files=1` })
      await waitViewportReady(evalJson, vp.w, vp.h, { mobile: vp.mobile })
      await waitFor(`Boolean(document.querySelector('.files-dialog [data-name="README.md"] .files-entry'))`, `${theme}/${vp.name} README entry`)
      await evalJson(`document.querySelector('.files-dialog [data-name="README.md"] .files-entry').click()`)
      await waitFor(`Boolean(document.querySelector('.text-preview-md picture img'))`, `${theme}/${vp.name} README preview mounted`)
      await waitFor(
        `(() => {
          const imgs = [...document.querySelectorAll('.text-preview-md img')];
          return imgs.length >= 6 && imgs.every(img => img.complete && img.naturalWidth > 0);
        })()`,
        `${theme}/${vp.name} all README images loaded`,
      )
      await evalJson(`new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))`)

      const geom = await evalJson(`(() => {
        const preview = document.querySelector('.text-preview');
        const md = document.querySelector('.text-preview-md');
        const logo = md.querySelector('img[alt="Sample Logo"]');
        const banner = md.querySelector('picture img[alt="Architecture Banner"]');
        const badges = [...md.querySelectorAll('a > img')];
        const previewRect = preview.getBoundingClientRect();
        const mdRect = md.getBoundingClientRect();
        const mdStyle = getComputedStyle(md);
        const contentLeft = mdRect.left + parseFloat(mdStyle.paddingLeft);
        const contentRight = mdRect.right - parseFloat(mdStyle.paddingRight);
        const contentCenter = (contentLeft + contentRight) / 2;
        const logoRect = logo.getBoundingClientRect();
        const logoCenter = (logoRect.left + logoRect.right) / 2;
        const bannerRect = banner.getBoundingClientRect();
        const bannerCenter = (bannerRect.left + bannerRect.right) / 2;
        const maxRight = Math.max(logoRect.right, bannerRect.right, ...badges.map(b => b.getBoundingClientRect().right));
        const minLeft = Math.min(logoRect.left, bannerRect.left, ...badges.map(b => b.getBoundingClientRect().left));
        const badgeLinks = [...md.querySelectorAll('a')].map(a => ({ href: a.getAttribute('href'), target: a.getAttribute('target'), rel: a.getAttribute('rel') }));
        const badgeStates = badges.map(b => ({
          alt: b.getAttribute('alt'),
          src: b.getAttribute('src'),
          complete: b.complete,
          naturalWidth: b.naturalWidth,
          naturalHeight: b.naturalHeight,
        }));
        const httpLink = md.querySelector('a[href="http://example.com/http-only"]');
        const httpImgs = [...md.querySelectorAll('img')].filter(img => (img.getAttribute('src') || '').startsWith('http://'));
        const detailsListItems = md.querySelectorAll('details > ul > li').length;
        return {
          previewScrollW: preview.scrollWidth,
          previewClientW: preview.clientWidth,
          mdScrollW: md.scrollWidth,
          mdClientW: md.clientWidth,
          logoCenterDelta: Math.abs(logoCenter - contentCenter),
          bannerCenterDelta: Math.abs(bannerCenter - contentCenter),
          logoWidth: logoRect.width,
          bannerWidth: bannerRect.width,
          badgeCount: badges.length,
          badgeStates,
          httpLinkText: httpLink ? httpLink.textContent : null,
          httpLinkHasImg: httpLink ? Boolean(httpLink.querySelector('img')) : null,
          httpImgCount: httpImgs.length,
          cspViolations: window.__cspViolations || [],
          badgesFitInPreview: minLeft >= previewRect.left - 1 && maxRight <= previewRect.right + 1,
          logoSrc: logo.getAttribute('data-preview-src') || logo.currentSrc,
          bannerCurrentSrc: banner.getAttribute('data-preview-src') || banner.currentSrc,
          hasScript: Boolean(md.querySelector('script')),
          hasJsHref: Boolean(md.querySelector('a[href^="javascript"]')),
          xssRan: Boolean(window.__xssRan),
          hasDetails: Boolean(md.querySelector('details > summary')),
          detailsListItems,
          hasKbd: md.querySelectorAll('kbd').length,
          badgeLinks,
          safeText: md.textContent.includes('SafeTextOnly'),
        };
      })()`)

      assert.ok(geom.previewScrollW <= geom.previewClientW + 1, `${theme}/${vp.name}: preview overflowed horizontally (${geom.previewScrollW} > ${geom.previewClientW})`)
      assert.ok(geom.mdScrollW <= geom.mdClientW + 1, `${theme}/${vp.name}: .text-preview-md overflowed horizontally (${geom.mdScrollW} > ${geom.mdClientW})`)
      assert.ok(geom.logoCenterDelta <= 2, `${theme}/${vp.name}: logo not centered (delta=${geom.logoCenterDelta}px)`)
      assert.ok(geom.bannerCenterDelta <= 2, `${theme}/${vp.name}: banner not centered (delta=${geom.bannerCenterDelta}px)`)
      assert.equal(geom.badgeCount, 4, `${theme}/${vp.name}: expected 4 https badges (http badge must be dropped)`)
      for (const bs of geom.badgeStates) {
        assert.ok(bs.src && bs.src.startsWith(`${HTTPS_BADGE_HOST}/`), `${theme}/${vp.name}: badge must use https host, got ${JSON.stringify(bs)}`)
        assert.equal(bs.complete, true, `${theme}/${vp.name}: badge ${bs.alt} must complete loading`)
        assert.ok(bs.naturalWidth > 0, `${theme}/${vp.name}: badge ${bs.alt} must load with naturalWidth > 0 (got ${bs.naturalWidth})`)
      }
      assert.equal(httpsBadgeHits.length, 4, `${theme}/${vp.name}: expected 4 intercepted HTTPS badge requests, got ${JSON.stringify(httpsBadgeHits)}`)
      assert.equal(geom.httpLinkText, 'HTTP Badge Alt', `${theme}/${vp.name}: http:// badge must render as alt text`)
      assert.equal(geom.httpLinkHasImg, false, `${theme}/${vp.name}: http:// badge must not render as <img>`)
      assert.equal(geom.httpImgCount, 0, `${theme}/${vp.name}: no http:// <img> may render`)
      assert.deepEqual(geom.cspViolations, [], `${theme}/${vp.name}: unexpected CSP violations: ${JSON.stringify(geom.cspViolations)}`)
      assert.equal(geom.badgesFitInPreview, true, `${theme}/${vp.name}: images/badges exceeded preview bounds`)
      assert.ok(geom.logoSrc.includes('/api/sessions/sess-1/files/view?path=%2Fhome%2Fdev%2Fsample-project%2Fdocs%2Flogo.png'), `${theme}/${vp.name}: unexpected logo src ${geom.logoSrc}`)
      const wantBanner = theme === 'dark' ? 'banner-dark.png' : 'banner-light.png'
      assert.ok(geom.bannerCurrentSrc.includes(wantBanner), `${theme}/${vp.name}: expected Corral ${theme} theme (OS=${osScheme}) to pick ${wantBanner}, got ${geom.bannerCurrentSrc}`)
      assert.ok(imageHits.some((fp) => fp.endsWith(wantBanner)), `${theme}/${vp.name}: server should have served ${wantBanner}, got ${JSON.stringify(imageHits)}`)
      assert.equal(geom.hasScript, false)
      assert.equal(geom.hasJsHref, false)
      assert.equal(geom.xssRan, false)
      assert.equal(geom.hasDetails, true)
      assert.equal(geom.detailsListItems, 2, `${theme}/${vp.name}: <details> must contain the 2 Markdown list items`)
      assert.equal(geom.hasKbd, 2)
      assert.equal(geom.safeText, true)
      for (const bl of geom.badgeLinks) {
        assert.equal(bl.target, '_blank', `${theme}/${vp.name}: external badge link must open in new tab`)
        assert.equal(bl.rel, 'noopener noreferrer', `${theme}/${vp.name}: external badge link must force safe rel`)
      }

      // Close README.md preview and open the repository's own README.md (REPO_README.md):
      // checks zero horizontal overflow, centered lines 9-13, queued local images under 429 limit,
      // and working TOC fragment click scrolling inside .text-preview without mutating location.hash.
      await evalJson(`document.querySelector('.text-preview-dialog .dlg-close').click()`)
      await waitFor(`!document.querySelector('.text-preview-dialog')`, `${theme}/${vp.name} README closed`)
      imageHits.length = 0
      httpsBadgeHits.length = 0
      busy429Count = 0
      maxConcurrentTransfers = 0

      await evalJson(`document.querySelector('.files-dialog [data-name="REPO_README.md"] .files-entry').click()`)
      await waitFor(`Boolean(document.querySelector('.text-preview-md a[href="#security"]'))`, `${theme}/${vp.name} REPO_README mounted`)
      await waitFor(
        `(() => {
          const imgs = [...document.querySelectorAll('.text-preview-md img')];
          return imgs.length >= 12 && imgs.every(img => img.complete && img.naturalWidth > 0);
        })()`,
        `${theme}/${vp.name} all REPO_README images loaded`,
        15000,
      )
      await evalJson(`new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))`)
      const repoGeom = await evalJson(`(async () => {
        const preview = document.querySelector('.text-preview');
        const md = document.querySelector('.text-preview-md');
        const langStrong = [...md.querySelectorAll('strong')].find(el => el.textContent === 'English');
        const langCenterDiv = langStrong ? langStrong.closest('div') : null;
        const langAligned = langCenterDiv ? getComputedStyle(langCenterDiv).textAlign : '';
        const scrollBefore = preview.scrollTop;
        const pathBefore = location.pathname;
        const hashBefore = location.hash;
        const tocLink = md.querySelector('a[href="#security"]');
        tocLink.click();
        await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
        const secHeading = md.querySelector('[data-md-slug="security"]');
        const previewRect = preview.getBoundingClientRect();
        const secRect = secHeading ? secHeading.getBoundingClientRect() : null;
        return {
          previewScrollW: preview.scrollWidth,
          previewClientW: preview.clientWidth,
          mdScrollW: md.scrollWidth,
          mdClientW: md.clientWidth,
          imgCount: md.querySelectorAll('img').length,
          langAligned,
          scrollBefore,
          scrollAfter: preview.scrollTop,
          secTopDelta: secRect ? Math.abs(secRect.top - previewRect.top) : 9999,
          secInView: Boolean(secRect && secRect.top >= previewRect.top - 4 && secRect.top <= previewRect.bottom),
          pathAfter: location.pathname,
          hashAfter: location.hash,
          pathBefore,
          hashBefore,
          cspViolations: window.__cspViolations || [],
        };
      })()`)
      assert.ok(repoGeom.previewScrollW <= repoGeom.previewClientW + 1, `${theme}/${vp.name} REPO_README: preview overflowed horizontally (${repoGeom.previewScrollW} > ${repoGeom.previewClientW})`)
      assert.ok(repoGeom.mdScrollW <= repoGeom.mdClientW + 1, `${theme}/${vp.name} REPO_README: .text-preview-md overflowed horizontally (${repoGeom.mdScrollW} > ${repoGeom.mdClientW})`)
      assert.equal(repoGeom.langAligned, 'center', `${theme}/${vp.name} REPO_README: lines 9-13 English|中文 must be centered`)
      assert.ok(repoGeom.scrollAfter > repoGeom.scrollBefore + 50, `${theme}/${vp.name} REPO_README: clicking #security TOC link must scroll .text-preview (${repoGeom.scrollBefore} -> ${repoGeom.scrollAfter})`)
      assert.equal(repoGeom.secInView, true, `${theme}/${vp.name} REPO_README: #security heading must scroll into preview viewport (delta=${repoGeom.secTopDelta})`)
      assert.equal(repoGeom.hashAfter, repoGeom.hashBefore, `${theme}/${vp.name} REPO_README: TOC click must not change location.hash (got ${repoGeom.hashAfter})`)
      assert.equal(repoGeom.pathAfter, repoGeom.pathBefore, `${theme}/${vp.name} REPO_README: TOC click must not change app route`)
      assert.deepEqual(repoGeom.cspViolations, [], `${theme}/${vp.name} REPO_README: unexpected CSP violations`)
      assert.equal(busy429Count, 0, `${theme}/${vp.name} REPO_README: queued image loader must not hit 429 busy (maxConcurrent=${maxConcurrentTransfers}, 429s=${busy429Count})`)

      // Item 4 dedicated test: 8 relative images (7 PNG + 1 SVG) under strict 2-concurrent-transfer 429 limit.
      if (theme === 'light' && vp.name === 'desktop-1440') {
        await evalJson(`document.querySelector('.text-preview-dialog .dlg-close').click()`)
        await waitFor(`!document.querySelector('.text-preview-dialog')`, 'REPO_README closed before GALLERY')
        imageHits.length = 0
        busy429Count = 0
        maxConcurrentTransfers = 0
        await evalJson(`document.querySelector('.files-dialog [data-name="GALLERY.md"] .files-entry').click()`)
        await waitFor(`document.querySelectorAll('.text-preview-md img').length === 8`, 'GALLERY 8 images mounted')
        await waitFor(
          `[...document.querySelectorAll('.text-preview-md img')].every(img => img.complete && img.naturalWidth > 0)`,
          'GALLERY all 8 relative images loaded without 429 failures',
          15000,
        )
        assert.equal(busy429Count, 0, `GALLERY: 8 relative images must queue without triggering 429 busy (maxConcurrent=${maxConcurrentTransfers}, 429s=${busy429Count})`)
        assert.ok(maxConcurrentTransfers <= 2, `GALLERY: concurrent transfers must stay within server limit (got ${maxConcurrentTransfers})`)
        console.log(`[markdown-html] browser GALLERY 8-image 429-limit queue: PASS (hits=${imageHits.length}, maxConcurrent=${maxConcurrentTransfers}, 429s=${busy429Count})`)

        // Item D browser test: 10,000 nested <div> blocks mount, switch to Source, and unmount without stack overflow.
        await evalJson(`document.querySelector('.text-preview-dialog .dlg-close').click()`)
        await waitFor(`!document.querySelector('.text-preview-dialog')`, 'GALLERY closed before DEEP_DIVS')
        await evalJson(`window.__pageErrors = []; window.addEventListener('error', (e) => window.__pageErrors.push(String(e.message || e.error)));`)
        await evalJson(`document.querySelector('.files-dialog [data-name="DEEP_DIVS.md"] .files-entry').click()`)
        await waitFor(`Boolean(document.querySelector('.text-preview-md')?.textContent?.includes('deep leaf'))`, 'DEEP_DIVS mounted')
        await evalJson(`document.querySelector('.text-preview-mode').click()`)
        await waitFor(`Boolean(document.querySelector('.text-preview-code'))`, 'DEEP_DIVS switched to source without stack overflow')
        await evalJson(`document.querySelector('.text-preview-dialog .dlg-close').click()`)
        await waitFor(`!document.querySelector('.text-preview-dialog')`, 'DEEP_DIVS closed')
        const deepErrors = await evalJson(`window.__pageErrors || []`)
        assert.deepEqual(deepErrors, [], `DEEP_DIVS must mount, toggle to source, and unmount cleanly (got errors=${JSON.stringify(deepErrors)})`)
        console.log('[markdown-html] browser DEEP_DIVS 10000-level mount/source/unmount: PASS')

        // Item H browser test: reopening a document within 30s asks for its images afresh (shows changed image).
        imageVersion = 1
        imageHits.length = 0
        await evalJson(`document.querySelector('.files-dialog [data-name="FRESH.md"] .files-entry').click()`)
        await waitFor(
          `(() => { const imgs = [...document.querySelectorAll('.text-preview-md img')]; return imgs.length === 2 && imgs.every(i => i.complete && i.naturalWidth > 0); })()`,
          'FRESH v1 images loaded',
        )
        const v1SvgSrc = await evalJson(`document.querySelector('.text-preview-md img[alt="Fresh SVG"]')?.getAttribute('src') || ''`)
        assert.equal(imageHits.length, 2, `FRESH v1 expected 2 server fetches, got ${imageHits.length}`)
        await evalJson(`document.querySelector('.text-preview-dialog .dlg-close').click()`)
        await waitFor(`!document.querySelector('.text-preview-dialog')`, 'FRESH v1 closed')

        imageVersion = 2
        imageHits.length = 0
        await evalJson(`document.querySelector('.files-dialog [data-name="FRESH.md"] .files-entry').click()`)
        await waitFor(
          `(() => { const imgs = [...document.querySelectorAll('.text-preview-md img')]; return imgs.length === 2 && imgs.every(i => i.complete && i.naturalWidth > 0); })()`,
          'FRESH v2 images loaded',
        )
        const v2SvgSrc = await evalJson(`document.querySelector('.text-preview-md img[alt="Fresh SVG"]')?.getAttribute('src') || ''`)
        assert.equal(imageHits.length, 2, `FRESH v2 reopen within 30s must fetch both images afresh (got ${imageHits.length} hits)`)
        assert.notEqual(v2SvgSrc, v1SvgSrc, 'FRESH v2 reopen must show the updated SVG content')
        console.log('[markdown-html] browser FRESH reopen-within-30s reload: PASS')
      }

      console.log(`[markdown-html] browser ${theme}/${vp.name}: PASS (logoDelta=${geom.logoCenterDelta.toFixed(1)}px, banner=${wantBanner}, scroll=${geom.previewScrollW}/${geom.previewClientW}, repoTocScroll=${repoGeom.scrollBefore}->${Math.round(repoGeom.scrollAfter)})`)
    }
  }
} finally {
  try {
    ws?.close()
  } catch {
    // ignore
  }
  await stopProcessGroup(proc)
  server.close()
  try {
    rmSync(userDataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 })
  } catch {
    // ignore race with Chromium helper processes
  }
}
