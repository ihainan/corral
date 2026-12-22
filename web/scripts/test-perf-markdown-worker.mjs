// Unit & React 19 integration tests for Step 3A:
// 1. Byte-for-byte HTML parity of chunked Markdown rendering (including duplicate
//    heading slugs, GFM tables, nested/loose lists, streaming partial list markers,
//    blockquotes, closed/unclosed fences, truncated code copy suppression, allowHtml).
// 2. Real React 19 React.memo verification: 30 committed paragraphs stay at 1 render
//    each (0 re-parses) while paragraph 31 streams 20 incremental updates.
// 3. Chat code block cache protection: 350 unclosed streaming updates cause 0 evictions
//    in the 300-slot `done` LRU, obey 180ms throttling & >4KB plain-text cutoff, and
//    immediately highlight + cache on close.
// 4. Independent chat Worker queue: concurrent queuing, cancel-without-terminate,
//    5s timeout rebuild, stale version discard, and graceful no-Worker fallback.
// 5. CodePre single shared ResizeObserver (0 teardowns across streaming updates).
// 6. terminal.css compositor-only loading bar, inactive animation pause, containment.

import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import React from 'react'
import { flushSync } from 'react-dom'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript-api'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')

globalThis.__TEST_REACT__ = React

function transpileToDataUrl(src, replacements = {}, isJsx = false) {
  let code = src
  for (const [from, to] of Object.entries(replacements)) {
    code = code.replaceAll(`'${from}'`, `'${to}'`).replaceAll(`"${from}"`, `"${to}"`)
  }
  const js = ts.transpileModule(code, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(isJsx ? { jsx: ts.JsxEmit.React, jsxFactory: 'React.createElement', jsxFragmentFactory: 'React.Fragment' } : {}),
    },
  }).outputText
  const withReact = isJsx ? `import React from '${replacements.react}';\n${js}` : js
  return `data:text/javascript;base64,${Buffer.from(withReact).toString('base64')}`
}

function loadFile(absPath, replacements = {}, isJsx = false) {
  return transpileToDataUrl(readFileSync(absPath, 'utf8'), replacements, isJsx)
}

const reactStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export const Component = React.Component
export const createContext = React.createContext
export const Fragment = React.Fragment
export const memo = React.memo
export const useCallback = React.useCallback
export const useContext = React.useContext
export const useEffect = React.useEffect
export const useLayoutEffect = React.useLayoutEffect
export const useMemo = React.useMemo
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

const i18nStubUrl = `data:text/javascript;base64,${Buffer.from('export function t(k) { return k }\n').toString('base64')}`
const routerStubUrl = `data:text/javascript;base64,${Buffer.from('export function navigate() {}\n').toString('base64')}`
const linkPolicyUrl = loadFile(join(webDir, 'src/linkPolicy.ts'))
const appLinkUrl = loadFile(
  join(webDir, 'src/components/AppLink.tsx'),
  {
    react: reactStubUrl,
    '../linkPolicy': linkPolicyUrl,
    '../router': routerStubUrl,
  },
  true,
)
const htmlSanitizeUrl = loadFile(join(webDir, 'src/terminal/htmlSanitize.ts'))

// Load real highlight.ts (with lowlight) by resolving node_modules packages naturally via file import
// Wait: data: URLs cannot resolve bare package specifiers like 'lowlight', so import real highlight.ts via mock or direct lowlight!
const { createLowlight } = await import('lowlight')
const { default: tsLang } = await import('highlight.js/lib/languages/typescript')
const { default: jsLang } = await import('highlight.js/lib/languages/javascript')
const { default: pyLang } = await import('highlight.js/lib/languages/python')
const testLowlight = createLowlight({ typescript: tsLang, javascript: jsLang, python: pyLang })
testLowlight.registerAlias({ typescript: ['ts'], javascript: ['js'], python: ['py'] })

// Extract pure packLines from highlight.ts so PackedHighlights matches production exactly.
const hlSrc = readFileSync(join(webDir, 'src/terminal/highlight.ts'), 'utf8')
const packLinesMatch = hlSrc.match(/export function packLines[\s\S]*?\n\}/)
assert.ok(packLinesMatch, 'packLines must exist in highlight.ts')
const { packLines } = await import(transpileToDataUrl(packLinesMatch[0]))

let tokenizeCalls = 0
globalThis.__TEST_HL_MOD__ = {
  tokens(code, lang, maxChars = 20_000) {
    tokenizeCalls++
    const l = lang.toLowerCase()
    if (!l || code.length > maxChars || !testLowlight.registered(l)) return null
    return testLowlight.highlight(l, code)
  },
  packTokens(code, lang, maxChars = 20_000) {
    const tree = globalThis.__TEST_HL_MOD__.tokens(code, lang, maxChars)
    return tree ? packLines(tree) : null
  },
}

const highlightStubUrl = `data:text/javascript;base64,${Buffer.from(
  `export const tokens = (...a) => globalThis.__TEST_HL_MOD__.tokens(...a)
export const packTokens = (...a) => globalThis.__TEST_HL_MOD__.packTokens(...a)
`,
).toString('base64')}`

const codeUrl = loadFile(
  join(webDir, 'src/terminal/Code.tsx'),
  {
    react: reactStubUrl,
    './highlight': highlightStubUrl,
  },
  true,
)
const codeMod = await import(codeUrl)

const markdownUrl = loadFile(
  join(webDir, 'src/terminal/markdown.tsx'),
  {
    react: reactStubUrl,
    './Code': codeUrl,
    '../i18n': i18nStubUrl,
    'lucide-react': lucideStubUrl,
    '../components/AppLink': appLinkUrl,
    '../linkPolicy': linkPolicyUrl,
    './htmlSanitize': htmlSanitizeUrl,
  },
  true,
)
const mdMod = await import(markdownUrl)
const {
  Markdown,
  SafeMarkdown,
  CodeSpanOf,
  ConvoLinkOpenContext,
  splitStableMarkdownChunks,
  __setMarkdownChunkRenderListener,
  __renderMarkdownUnchunkedForTest,
} = mdMod
assert.equal(typeof SafeMarkdown, 'function')
assert.equal(typeof ConvoLinkOpenContext, 'object')

function clickButton(btn) {
  const key = Object.keys(btn).find((k) => k.startsWith('__reactProps$'))
  assert.ok(key && typeof btn[key]?.onClick === 'function', 'button must have React onClick handler')
  flushSync(() => {
    btn[key].onClick({ preventDefault() {}, stopPropagation() {} })
  })
}

// Lightweight in-memory DOM for real React 19 createRoot + flushSync
function createMiniDOM() {
  class MiniNode {
    constructor(nodeType, nodeName, ownerDocument) {
      this.nodeType = nodeType
      this.nodeName = nodeName
      this.ownerDocument = ownerDocument
      this.parentNode = null
      this.childNodes = []
      this._listeners = new Map()
    }
    get firstChild() { return this.childNodes[0] ?? null }
    get lastChild() { return this.childNodes[this.childNodes.length - 1] ?? null }
    get nextSibling() {
      if (!this.parentNode) return null
      const i = this.parentNode.childNodes.indexOf(this)
      return i >= 0 ? this.parentNode.childNodes[i + 1] ?? null : null
    }
    get previousSibling() {
      if (!this.parentNode) return null
      const i = this.parentNode.childNodes.indexOf(this)
      return i > 0 ? this.parentNode.childNodes[i - 1] ?? null : null
    }
    get parentElement() { return this.parentNode && this.parentNode.nodeType === 1 ? this.parentNode : null }
    appendChild(child) {
      if (child.parentNode) child.parentNode.removeChild(child)
      child.parentNode = this
      this.childNodes.push(child)
      return child
    }
    insertBefore(child, ref) {
      if (!ref) return this.appendChild(child)
      if (child.parentNode) child.parentNode.removeChild(child)
      const i = this.childNodes.indexOf(ref)
      if (i < 0) return this.appendChild(child)
      child.parentNode = this
      this.childNodes.splice(i, 0, child)
      return child
    }
    removeChild(child) {
      const i = this.childNodes.indexOf(child)
      if (i >= 0) {
        this.childNodes.splice(i, 1)
        child.parentNode = null
      }
      return child
    }
    addEventListener(type, fn) {
      let set = this._listeners.get(type)
      if (!set) { set = new Set(); this._listeners.set(type, set) }
      set.add(fn)
    }
    removeEventListener(type, fn) {
      this._listeners.get(type)?.delete(fn)
    }
    get textContent() {
      if (this.nodeType === 3) return this.nodeValue
      return this.childNodes.map((c) => c.textContent).join('')
    }
    set textContent(v) {
      for (const c of this.childNodes) c.parentNode = null
      this.childNodes = []
      if (v) this.appendChild(new MiniText(String(v), this.ownerDocument))
    }
  }

  class MiniText extends MiniNode {
    constructor(value, doc) {
      super(3, '#text', doc)
      this.nodeValue = String(value)
    }
    get data() { return this.nodeValue }
    set data(v) { this.nodeValue = String(v) }
  }

  class MiniComment extends MiniNode {
    constructor(value, doc) {
      super(8, '#comment', doc)
      this.nodeValue = String(value)
    }
  }

  class MiniElement extends MiniNode {
    constructor(tagName, doc) {
      super(1, tagName.toUpperCase(), doc)
      this.tagName = tagName.toUpperCase()
      this.namespaceURI = 'http://www.w3.org/1999/xhtml'
      this._attrs = new Map()
      this.style = {}
      this.scrollWidth = 100
      this.scrollLeft = 0
      this.clientWidth = 100
    }
    get className() { return this._attrs.get('class') ?? '' }
    set className(v) { this._attrs.set('class', String(v)) }
    setAttribute(k, v) { this._attrs.set(k, String(v)) }
    getAttribute(k) { return this._attrs.get(k) ?? null }
    removeAttribute(k) { this._attrs.delete(k) }
    hasAttribute(k) { return this._attrs.has(k) }
    querySelectorAll(sel) {
      const out = []
      const walk = (n) => {
        for (const c of n.childNodes) {
          if (c.nodeType === 1) {
            if (c.tagName.toLowerCase() === sel.toLowerCase()) out.push(c)
            walk(c)
          }
        }
      }
      walk(this)
      return out
    }
  }

  const doc = new MiniNode(9, '#document', null)
  doc.nodeType = 9
  doc.activeElement = null
  doc.documentElement = new MiniElement('html', doc)
  doc.body = new MiniElement('body', doc)
  doc.documentElement.appendChild(doc.body)
  doc.createElement = (tag) => new MiniElement(tag, doc)
  doc.createElementNS = (_ns, tag) => new MiniElement(tag, doc)
  doc.createTextNode = (txt) => new MiniText(txt, doc)
  doc.createComment = (txt) => new MiniComment(txt, doc)
  class HTMLIFrameElement extends MiniElement {}
  const win = {
    document: doc,
    location: { href: 'http://localhost/' },
    HTMLIFrameElement,
    Element: MiniElement,
    Node: MiniNode,
    addEventListener() {},
    removeEventListener() {},
  }
  doc.defaultView = win
  return { doc, win }
}

const { doc, win } = createMiniDOM()
globalThis.window = win
globalThis.document = doc
Object.defineProperty(globalThis, 'navigator', { value: { userAgent: 'node-test' }, configurable: true })

// ============================================================================
// 1. Byte-for-byte parity: chunked rendering vs single-pass blocks()
// ============================================================================
console.log('[perf-md] stage 1: byte-for-byte HTML parity (headings, tables, lists, quotes, fences, allowHtml)')
{
  const complexDoc = [
    '# Setup',
    '',
    'Intro paragraph with `inline_code`, **bold**, *italic*, ~~strike~~, and [link](https://example.com/docs).',
    '',
    '## Setup',
    '',
    '| Feature | Status | Notes |',
    '| :--- | :---: | ---: |',
    '| Chunk Memo | OK | zero<br>diff |',
    '| Worker Queue | OK | `a \\| b` |',
    '',
    '### Setup',
    '',
    '- [x] Loose list item 1',
    '',
    '  Continuation paragraph inside item 1.',
    '',
    '- [ ] Loose list item 2',
    '  - Nested child A',
    '  - Nested child B',
    '',
    '## Setup-1',
    '',
    '> Quote line 1',
    '> ### Setup',
    '> Quote line 2',
    '',
    '```ts',
    'const closedBlock = 1',
    '```',
    '',
    '~~~python',
    'def unclosed_stream():',
    '    return 42',
  ].join('\n')

  // Verify splitStableMarkdownChunks produces multiple committed chunks + 1 unclosed trailing chunk.
  const chunks = splitStableMarkdownChunks(complexDoc)
  assert.ok(chunks.length >= 6, `expected >= 6 chunks, got ${chunks.length}`)
  assert.equal(chunks.slice(0, -1).every((c) => c.committed), true, 'all prefix chunks must be committed')
  assert.equal(chunks[chunks.length - 1].committed, false, 'last chunk must be trailing')
  assert.ok(chunks[chunks.length - 1].text.includes('def unclosed_stream'), 'unclosed fence must stay in trailing chunk')

  // Full byte-for-byte HTML parity against single-pass blocks() across all combinations.
  for (const soft of [false, true]) {
    for (const truncated of [false, true]) {
      for (const headingScope of [undefined, 'doc']) {
        const want = renderToStaticMarkup(
          React.createElement(__renderMarkdownUnchunkedForTest, {
            text: complexDoc,
            onCopyCode: () => {},
            soft,
            truncated,
            headingScope,
          }),
        )
        const got = renderToStaticMarkup(
          React.createElement(Markdown, {
            text: complexDoc,
            onCopyCode: () => {},
            soft,
            truncated,
            headingScope,
          }),
        )
        assert.equal(
          got,
          want,
          `byte-for-byte parity drift (soft=${soft}, truncated=${truncated}, headingScope=${headingScope})`,
        )
      }
    }
  }

  // Verify exact heading IDs including Setup-1 collision.
  const chunkedHtmlWithIds = renderToStaticMarkup(
    React.createElement(Markdown, {
      text: complexDoc,
      onCopyCode: () => {},
      truncated: true,
      headingScope: 'doc',
    }),
  )
  assert.ok(chunkedHtmlWithIds.includes('id="doc-setup"'), 'first heading id')
  assert.ok(chunkedHtmlWithIds.includes('id="doc-setup-1"'), 'second duplicate heading id')
  assert.ok(chunkedHtmlWithIds.includes('id="doc-setup-2"'), 'third duplicate heading id')
  assert.ok(chunkedHtmlWithIds.includes('id="doc-setup-1-1"'), 'collision heading id')
  assert.ok(chunkedHtmlWithIds.includes('id="doc-setup-3"'), 'quoted duplicate heading id')

  // Verify truncated=true suppresses copy button ONLY on unclosed trailing code block,
  // NOT on earlier closed committed code block!
  const copyButtons = chunkedHtmlWithIds.match(/class="md-code-copy"/g) ?? []
  assert.equal(copyButtons.length, 1, 'closed committed code block keeps copy button while truncated unclosed trailing hides it')

  // P2-2 regression: list with unclosed nested fence followed by blank line + indented whitespace-only line.
  for (const listEdge of [
    '- a\n  ~~~js\n  code\n\n  \nend',
    '- a\n  ~~~js\n  code\n\n  \n  \nend',
    '- a\n  ~~~js\n  code\n  \nend',
    '1. a\n   ~~~js\n   code\n\n   \n- b',
  ]) {
    const want = renderToStaticMarkup(
      React.createElement(__renderMarkdownUnchunkedForTest, { text: listEdge, onCopyCode: () => {} }),
    )
    const got = renderToStaticMarkup(
      React.createElement(Markdown, { text: listEdge, onCopyCode: () => {} }),
    )
    assert.equal(got, want, `P2-2 list blank-line parity drift on ${JSON.stringify(listEdge)}`)
  }
  // Verify exact copied text on minimal P2-2 repro is "code\n" (preserving trailing newline).
  {
    const p22Doc = '- a\n  ~~~js\n  code\n\n  \nend'
    const copied = []
    const box = doc.createElement('div')
    doc.body.appendChild(box)
    const r = createRoot(box)
    try {
      flushSync(() => {
        r.render(React.createElement(Markdown, { text: p22Doc, onCopyCode: (s) => copied.push(s) }))
      })
      const btn = box.querySelectorAll('button').find((b) => b.className === 'md-code-copy')
      assert.ok(btn, 'P2-2 must render copy button on committed list fence')
      clickButton(btn)
      assert.deepEqual(copied, ['code\n'], 'P2-2 copied code must preserve trailing newline "code\\n"')
    } finally {
      flushSync(() => r.unmount())
      doc.body.removeChild(box)
    }
  }

  // P2-3 regression: explicit headingScope="doc" (including cross-chunk carousel
  // duplicate heading collisions `# A` + carousel(# A / # B) + `# A-1` + `# A`)
  // uses single-pass blocks() and matches unchunked blocks() 100% byte-for-byte.
  for (const carouselDoc of [
    '~~~~carousel\n# A\n<!-- slide -->\n# B\n~~~~\n# C',
    '~~~~carousel\n# A\n<!-- slide -->\n# B\n~~~~\n\n# C',
    '~~~~carousel\n# A\n<!-- slide -->\n# B\n~~~~\n# A',
    '# A\n\n~~~~carousel\n# A\n<!-- slide -->\n# B\n~~~~\n\n# A-1\n\n# A',
  ]) {
    const want = renderToStaticMarkup(
      React.createElement(__renderMarkdownUnchunkedForTest, { text: carouselDoc, headingScope: 'doc' }),
    )
    const got = renderToStaticMarkup(
      React.createElement(Markdown, { text: carouselDoc, headingScope: 'doc' }),
    )
    assert.equal(got, want, `P2-3 carousel headingScope parity drift on ${JSON.stringify(carouselDoc)}`)
  }
  {
    const gotAC = renderToStaticMarkup(
      React.createElement(Markdown, {
        text: '~~~~carousel\n# A\n<!-- slide -->\n# B\n~~~~\n# C',
        headingScope: 'doc',
      }),
    )
    assert.ok(gotAC.includes('id="doc-a" data-md-slug="a">A<'), `P2-3 heading A must keep id="doc-a": ${gotAC}`)
    assert.ok(gotAC.includes('id="doc-c" data-md-slug="c">C<'), `P2-3 heading C must keep id="doc-c": ${gotAC}`)
  }

  // R2 P1 regression: 4,000 repeated headings in chat mode (!headingScope) must
  // split and stream-append in linear O(N) time with zero quadratic slug blowup
  // and zero re-mount of the 4,000 committed heading nodes.
  {
    const medianOf = (samples) => [...samples].sort((a, b) => a - b)[Math.floor(samples.length / 2)]
    const hugeHeadings = '# A\n\n'.repeat(4000)

    // Warm up JIT twice, then measure 5 runs and assert median < 100ms (pre-fix quadratic ~570ms).
    splitStableMarkdownChunks('# A\n\n# A')
    splitStableMarkdownChunks(`${hugeHeadings}w`)
    const splitSamples = []
    let hugeChunks = []
    for (let i = 0; i < 5; i++) {
      const t0 = performance.now()
      hugeChunks = splitStableMarkdownChunks(`${hugeHeadings}x${i}`)
      splitSamples.push(performance.now() - t0)
    }
    const splitMedianMs = medianOf(splitSamples)
    assert.equal(hugeChunks.length, 4001, '4000 repeated headings + trailing char must split into 4001 chunks')
    assert.ok(
      splitMedianMs < 100,
      `R2 P1: splitStableMarkdownChunks median on 4000 repeated headings + 1 char took ${splitMedianMs.toFixed(2)}ms (samples=${splitSamples.map((v) => v.toFixed(1)).join(',')}, must be < 100ms)`,
    )

    // Also measure React 19 incremental streaming +1 char appends (warm up 1x, 5 samples median < 100ms;
    // pre-fix quadratic ~744ms) AND assert committed heading DOM nodes [0] and [3999] keep identity.
    const perfBox = doc.createElement('div')
    doc.body.appendChild(perfBox)
    const perfRoot = createRoot(perfBox)
    try {
      flushSync(() => {
        perfRoot.render(React.createElement(Markdown, { text: `${hugeHeadings}x` }))
      })
      const initialHeadings = perfBox.querySelectorAll('h3')
      assert.equal(initialHeadings.length, 4000, 'initial mount must render 4000 committed h3 headings (# -> h3)')
      const h0 = initialHeadings[0]
      const hLast = initialHeadings[3999]
      assert.ok(h0 && hLast && h0 !== hLast)

      // Warm up 1 incremental append before sampling.
      let tail = 'xy'
      flushSync(() => {
        perfRoot.render(React.createElement(Markdown, { text: `${hugeHeadings}${tail}` }))
      })

      const appendSamples = []
      const renderedDuringAppend = []
      __setMarkdownChunkRenderListener((idx) => renderedDuringAppend.push(idx))
      try {
        for (let i = 0; i < 5; i++) {
          tail += String(i)
          const r0 = performance.now()
          flushSync(() => {
            perfRoot.render(React.createElement(Markdown, { text: `${hugeHeadings}${tail}` }))
          })
          appendSamples.push(performance.now() - r0)
        }
      } finally {
        __setMarkdownChunkRenderListener(null)
      }
      const appendMedianMs = medianOf(appendSamples)
      const afterHeadings = perfBox.querySelectorAll('h3')
      assert.equal(afterHeadings.length, 4000)
      assert.strictEqual(afterHeadings[0], h0, 'R2 P1: committed heading[0] DOM node must not remount on streaming +1 char')
      assert.strictEqual(afterHeadings[3999], hLast, 'R2 P1: committed heading[3999] DOM node must not remount on streaming +1 char')
      assert.deepEqual(
        renderedDuringAppend,
        [4000, 4000, 4000, 4000, 4000],
        'R2 P1: only trailing chunk 4000 may re-render during streaming +1 char appends',
      )
      assert.ok(
        appendMedianMs < 100,
        `R2 P1: streaming +1 char append median on 4000 repeated headings took ${appendMedianMs.toFixed(2)}ms (samples=${appendSamples.map((v) => v.toFixed(1)).join(',')}, must be < 100ms)`,
      )
    } finally {
      flushSync(() => perfRoot.unmount())
      doc.body.removeChild(perfBox)
    }
  }

  // Verify streaming half-typed list marker ("-" / "1.") after single blank line does NOT split list prematurely.
  const halfList = '- item 1\n\n-'
  const halfChunks = splitStableMarkdownChunks(halfList)
  assert.equal(halfChunks.length, 1, 'half-streamed "-" after blank line must not commit list prematurely')
  const fullList = '- item 1\n\n- item 2'
  const fullListHtml = renderToStaticMarkup(React.createElement(Markdown, { text: fullList }))
  assert.equal((fullListHtml.match(/<ul>/g) ?? []).length, 1, 'loose list items must stay in a single <ul>')
  assert.equal((fullListHtml.match(/<li>/g) ?? []).length, 2, 'loose list must render 2 <li> items')

  // Verify allowHtml=true retains full cross-block HTML container & unclosed comment behavior.
  const crossHtmlDoc = '<details>\n<summary>Info</summary>\n\nParagraph inside details\n\n</details>\n\n<!-- unclosed comment\n\nHidden text'
  const renderedHtmlMode = renderToStaticMarkup(React.createElement(Markdown, { text: crossHtmlDoc, allowHtml: true }))
  assert.ok(renderedHtmlMode.includes('<details>') && renderedHtmlMode.includes('<p>Paragraph inside details</p>'))
  assert.ok(!renderedHtmlMode.includes('Hidden text'), 'unclosed HTML comment must hide trailing text in allowHtml mode')
}

// ============================================================================
// 2. Real React 19 chunk memoization + P2-1 trailing-to-committed DOM/state reuse
// ============================================================================
console.log('[perf-md] stage 2: real React 19 chunk memoization & P2-1 trailing-to-committed identity reuse')
{
  const paraPrefix = Array.from({ length: 30 }, (_, i) => `Paragraph ${i + 1}: **bold-${i + 1}** and \`code_${i + 1}\`.`).join('\n\n')
  const container = doc.createElement('div')
  doc.body.appendChild(container)
  const root = createRoot(container)

  const renderCounts = new Map()
  const codeSpanCalls = new Map()
  __setMarkdownChunkRenderListener((idx) => {
    renderCounts.set(idx, (renderCounts.get(idx) ?? 0) + 1)
  })
  const countCodeSpan = (txt) => {
    codeSpanCalls.set(txt, (codeSpanCalls.get(txt) ?? 0) + 1)
    return null
  }

  try {
    let tail = 'Streaming paragraph 31: '
    flushSync(() => {
      root.render(
        React.createElement(
          CodeSpanOf.Provider,
          { value: countCodeSpan },
          React.createElement(Markdown, {
            text: `${paraPrefix}\n\n${tail}`,
            onCopyCode: () => {},
          }),
        ),
      )
    })

    for (let i = 0; i < 30; i++) {
      assert.equal(renderCounts.get(i), 1, `committed chunk ${i} must render exactly once initially`)
      assert.equal(codeSpanCalls.get(`code_${i + 1}`), 1, `child InlineCode in chunk ${i} must render once`)
    }

    // Stream 20 incremental token appends to paragraph 31, passing a brand-new
    // inline onCopyCode arrow on every render to prove ref stabilization works.
    for (let step = 1; step <= 20; step++) {
      tail += `tok${step} `
      flushSync(() => {
        root.render(
          React.createElement(
            CodeSpanOf.Provider,
            { value: countCodeSpan },
            React.createElement(Markdown, {
              text: `${paraPrefix}\n\n${tail}`,
              onCopyCode: () => { void step },
            }),
          ),
        )
      })
    }

    let totalCommittedRenders = 0
    for (let i = 0; i < 30; i++) {
      const c = renderCounts.get(i) ?? 0
      totalCommittedRenders += c
      assert.equal(c, 1, `committed chunk ${i} re-rendered during streaming! count=${c}`)
      assert.equal(codeSpanCalls.get(`code_${i + 1}`), 1, `React 19 Fiber bailout must skip child InlineCode in chunk ${i}`)
    }
    assert.equal(totalCommittedRenders, 30, 'total renders across 30 committed chunks over 21 renders must be 30 (600 skipped)')
    assert.ok(container.textContent.includes('tok20'), 'streamed trailing text must be rendered')

    // Now start paragraph 32: chunk 30 commits without re-parsing (same text),
    // chunks 0..29 STILL stay at 1!
    const chunk30BeforeCommit = renderCounts.get(30)
    flushSync(() => {
      root.render(
        React.createElement(
          CodeSpanOf.Provider,
          { value: countCodeSpan },
          React.createElement(Markdown, {
            text: `${paraPrefix}\n\n${tail}\n\nParagraph 32 starts.`,
            onCopyCode: () => {},
          }),
        ),
      )
    })
    for (let i = 0; i < 30; i++) {
      assert.equal(renderCounts.get(i), 1, `chunk ${i} must remain at render count 1 after committing chunk 30`)
    }
    assert.equal(renderCounts.get(30), chunk30BeforeCommit, 'chunk 30 must not re-parse when transitioning from trailing to committed with identical text')

    // P2-1a: Trailing code block transitioning to committed preserves exact <pre> DOM node & scrollLeft=120.
    const codeDoc = '```ts\nconst longLine = "0123456789".repeat(20)\n```'
    flushSync(() => {
      root.render(React.createElement(Markdown, { text: codeDoc }))
    })
    const preBefore = container.querySelectorAll('pre')[0]
    assert.ok(preBefore, 'P2-1a must mount <pre>')
    preBefore.scrollLeft = 120
    flushSync(() => {
      root.render(React.createElement(Markdown, { text: `${codeDoc}\n\nTrailing paragraph after code.` }))
    })
    const preAfter = container.querySelectorAll('pre')[0]
    assert.equal(preAfter, preBefore, 'P2-1a trailing code block must reuse the exact same <pre> DOM instance on commit')
    assert.equal(preAfter.scrollLeft, 120, 'P2-1a horizontal scrollLeft must not reset to 0 on commit')

    // P2-1b: Trailing carousel on slide 2 keeps page 2 after appending text AND after appending a 2nd carousel.
    const carousel1 = '````carousel\nSlide One Body\n<!-- slide -->\nSlide Two Body\n````'
    const carousel2 = '````carousel\nSecond First\n<!-- slide -->\nSecond Second\n````'
    flushSync(() => {
      root.render(React.createElement(Markdown, { text: carousel1 }))
    })
    assert.ok(container.textContent.includes('Slide One Body'))
    const nextBtn1 = container.querySelectorAll('button').find((b) => b.getAttribute('aria-label') === 'md.carousel.next')
    assert.ok(nextBtn1, 'P2-1b must render carousel Next button')
    clickButton(nextBtn1)
    assert.ok(container.textContent.includes('Slide Two Body'), 'P2-1b carousel must advance to slide 2')

    flushSync(() => {
      root.render(React.createElement(Markdown, { text: `${carousel1}\n\nStreamed prose after carousel.` }))
    })
    assert.ok(container.textContent.includes('Slide Two Body'), 'P2-1b carousel must stay on slide 2 after trailing prose arrives')
    assert.ok(!container.textContent.includes('Slide One Body'), 'P2-1b carousel must not reset to slide 1')

    flushSync(() => {
      root.render(React.createElement(Markdown, { text: `${carousel1}\n\n${carousel2}` }))
    })
    assert.ok(container.textContent.includes('Slide Two Body'), 'P2-1b first carousel must keep slide 2 when second carousel arrives')
    assert.ok(container.textContent.includes('Second First'), 'P2-1b newly appended second carousel must start on slide 1')
    assert.ok(!container.textContent.includes('Second Second'), 'P2-1b second carousel must not inherit first carousel state')

    // P2-1c: In-flight >8KB Worker highlight job on trailing code block must NOT cancel or re-enqueue on commit.
    codeMod.forgetColours()
    const workers2c = []
    const q2c = codeMod.createChatHighlightQueue({
      createWorker: () => {
        const w = {
          posted: [],
          onmessage: null,
          onerror: null,
          postMessage(msg) { this.posted.push(msg) },
          terminate() {},
        }
        workers2c.push(w)
        return w
      },
    })
    codeMod.__setChatHighlightQueueForTest(q2c)
    try {
      const bigBody = 'const streamingWorkerKeep = 1;\n'.repeat(300) // ~9,300 chars > 8,000
      const bigMd = `\`\`\`ts\n${bigBody}\n\`\`\``
      flushSync(() => {
        root.render(React.createElement(Markdown, { text: bigMd }))
      })
      assert.equal(workers2c.length, 1)
      assert.equal(workers2c[0].posted.length, 1, 'P2-1c initial closed >8KB block enqueues 1 Worker job')

      // Stream next paragraph BEFORE Worker replies -> chunk 0 commits in-place with 0 duplicate enqueue!
      flushSync(() => {
        root.render(React.createElement(Markdown, { text: `${bigMd}\n\nExplanation after large code.` }))
      })
      assert.equal(workers2c[0].posted.length, 1, 'P2-1c committing trailing >8KB block must NOT re-enqueue duplicate Worker job')

      const packedBig = globalThis.__TEST_HL_MOD__.packTokens(bigBody, 'ts')
      flushSync(() => {
        workers2c[0].onmessage({ data: { id: workers2c[0].posted[0].id, ok: true, packed: packedBig } })
      })
      assert.ok(container.querySelectorAll('span').length > 200, 'P2-1c original Worker reply must still hydrate committed code block')
    } finally {
      codeMod.__setChatHighlightQueueForTest(null)
    }
  } finally {
    __setMarkdownChunkRenderListener(null)
    flushSync(() => root.unmount())
    doc.body.removeChild(container)
  }
}

// ============================================================================
// 3. Chat code block cache protection (0 evictions on 350 unclosed streams),
//    180ms throttle, >4KB plain-text cutoff, and true LRU refresh
// ============================================================================
console.log('[perf-md] stage 3: unclosed code stream cache protection, throttle, >4KB cutoff & true LRU')
{
  codeMod.forgetColours()
  codeMod.__setHighlightModForTest(globalThis.__TEST_HL_MOD__)
  tokenizeCalls = 0

  const container = doc.createElement('div')
  doc.body.appendChild(container)
  const root = createRoot(container)

  try {
    // Seed 250 closed blocks in `done` LRU (sentinel is the very first / oldest entry).
    const sentinel = 'const sentinel = 42'
    flushSync(() => {
      root.render(React.createElement(codeMod.Code, { text: sentinel, lang: 'ts', closed: true }))
    })
    for (let i = 1; i < 250; i++) {
      flushSync(() => {
        root.render(React.createElement(codeMod.Code, { text: `const item_${i} = ${i}`, lang: 'ts', closed: true }))
      })
    }
    assert.equal(codeMod.getColourCacheInfo().size, 250)
    assert.equal(codeMod.hasCachedColour(sentinel, 'ts'), true)

    // Stream 350 unclosed updates (`closed=false`, <= 4000 chars) with synchronized
    // virtual clock + setTimeout/clearTimeout so 180ms throttle timers genuinely fire!
    const origNow = Date.now
    const origSetTimeout = globalThis.setTimeout
    const origClearTimeout = globalThis.clearTimeout
    let fakeNow = 100_000
    let fakeTimers = []
    let fakeTid = 1
    let firedThrottleTimers = 0
    Date.now = () => fakeNow
    globalThis.setTimeout = (fn, ms = 0) => {
      const id = fakeTid++
      fakeTimers.push({ id, fn, at: fakeNow + ms, cleared: false })
      return id
    }
    globalThis.clearTimeout = (id) => {
      const item = fakeTimers.find((t) => t.id === id)
      if (item) item.cleared = true
    }
    const flushDueTimers = () => {
      for (const t of [...fakeTimers]) {
        if (!t.cleared && t.at <= fakeNow) {
          t.cleared = true
          firedThrottleTimers++
          flushSync(() => t.fn())
        }
      }
      fakeTimers = fakeTimers.filter((t) => !t.cleared)
    }

    const beforeStreamTok = tokenizeCalls
    try {
      let code = 'const a = 0'
      for (let i = 1; i <= 350; i++) {
        code += `\n// s${i}`
        // Advance 20ms per token (350 updates = 7,000ms -> ~39 throttle fires at 180ms cadence)
        fakeNow += 20
        flushDueTimers()
        flushSync(() => {
          root.render(React.createElement(codeMod.Code, { text: code, lang: 'ts', closed: false }))
        })
      }
      // Verify latest appended tail is immediately visible even during throttle intervals.
      assert.ok(container.textContent.includes('// s350'), 'latest unclosed tail must be visible immediately')
      // Advance past final throttle window to flush trailing edge.
      fakeNow += 200
      flushDueTimers()
    } finally {
      Date.now = origNow
      globalThis.setTimeout = origSetTimeout
      globalThis.clearTimeout = origClearTimeout
    }

    const streamTokCalls = tokenizeCalls - beforeStreamTok
    assert.ok(
      firedThrottleTimers >= 30 && firedThrottleTimers <= 45,
      `P2-4: expected ~39 throttle timer fires over 7000ms/180ms, got ${firedThrottleTimers}`,
    )
    assert.ok(
      streamTokCalls >= 30 && streamTokCalls <= 45,
      `P2-4: expected 180ms throttle to run ~39-40 tokenizations across 350 updates, got ${streamTokCalls}`,
    )
    assert.equal(codeMod.getColourCacheInfo().size, 250, 'unclosed streaming updates must NEVER write to done LRU')
    assert.equal(codeMod.hasCachedColour(sentinel, 'ts'), true, 'sentinel cached block must suffer 0 evictions')

    // Test >4KB unclosed streaming cutoff: 0 tokenize calls while !closed.
    const bigStream = 'const v = 1;\n'.repeat(400) // ~5,200 chars > 4,000
    const beforeBig = tokenizeCalls
    flushSync(() => {
      root.render(React.createElement(codeMod.Code, { text: bigStream, lang: 'ts', closed: false }))
    })
    assert.equal(tokenizeCalls, beforeBig, '>4KB unclosed code block must skip highlighting completely')
    assert.equal(container.textContent, bigStream, '>4KB unclosed code block must still render exact plain text')

    // Close the 5.2KB block (<= 8KB): immediately highlights synchronously and caches in done LRU!
    flushSync(() => {
      root.render(React.createElement(codeMod.Code, { text: bigStream, lang: 'ts', closed: true }))
    })
    assert.equal(tokenizeCalls, beforeBig + 1, 'closing <=8KB block must highlight once immediately')
    assert.equal(codeMod.hasCachedColour(bigStream, 'ts'), true, 'closed block must be written to done LRU')
    assert.ok(container.querySelectorAll('span').length > 10, 'closed block must render hljs <span> tokens')

    // Verify true LRU: access `sentinel` (oldest) so it refreshes to MRU, then insert 60 more
    // blocks to push size past KEEP=300; `sentinel` must survive while `item_1` is evicted.
    flushSync(() => {
      root.render(React.createElement(codeMod.Code, { text: sentinel, lang: 'ts', closed: true }))
    })
    for (let i = 0; i < 60; i++) {
      flushSync(() => {
        root.render(React.createElement(codeMod.Code, { text: `const extra_${i} = ${i}`, lang: 'ts', closed: true }))
      })
    }
    assert.equal(codeMod.getColourCacheInfo().size, 300)
    assert.equal(codeMod.hasCachedColour(sentinel, 'ts'), true, 'LRU-refreshed sentinel must survive eviction')
    assert.equal(codeMod.hasCachedColour('const item_1 = 1', 'ts'), false, 'unreferenced oldest entry must be evicted')
  } finally {
    flushSync(() => root.unmount())
    doc.body.removeChild(container)
  }
}

// ============================================================================
// 4. Independent Chat Worker Queue: concurrency, cancel-without-terminate,
//    5s timeout rebuild, stale version discard, and graceful no-Worker fallback
// ============================================================================
console.log('[perf-md] stage 4: independent chat Worker queue, stale discard & no-Worker fallback')
{
  // 4A. Unit test createChatHighlightQueue directly with fake clock & fake Worker
  let clock = 50_000
  let timers = []
  let nextTid = 1
  const setTimer = (fn, ms) => {
    const t = { id: nextTid++, fn, at: clock + ms, cleared: false }
    timers.push(t)
    return t
  }
  const clearTimer = (t) => { if (t) t.cleared = true }
  const advance = (ms) => {
    clock += ms
    for (const t of [...timers]) {
      if (!t.cleared && t.at <= clock) {
        t.cleared = true
        t.fn()
      }
    }
    timers = timers.filter((t) => !t.cleared)
  }

  let createdWorkers = []
  let terminateCount = 0
  const makeFakeWorker = () => {
    const w = {
      posted: [],
      onmessage: null,
      onerror: null,
      postMessage(msg) { this.posted.push(msg) },
      terminate() { terminateCount++ },
    }
    createdWorkers.push(w)
    return w
  }

  const q = codeMod.createChatHighlightQueue({
    createWorker: makeFakeWorker,
    timeoutMs: 5_000,
    now: () => clock,
    setTimer,
    clearTimer,
  })

  const res1 = []
  const res2 = []
  const res3 = []
  const fakePacked = globalThis.__TEST_HL_MOD__.packTokens('const ok = 1', 'ts')

  const cancel1 = q.enqueue('const a = 1', 'ts', 20_000, (r) => res1.push(r))
  const cancel2 = q.enqueue('const b = 2', 'ts', 20_000, (r) => res2.push(r))
  q.enqueue('const c = 3', 'ts', 20_000, (r) => res3.push(r))

  assert.equal(createdWorkers.length, 1, 'must allocate one shared chat Worker')
  assert.equal(createdWorkers[0].posted.length, 1, 'only active job dispatched at a time')

  // Cancel queued job #2 and active job #1: Worker MUST NOT be terminated!
  cancel2()
  cancel1()
  assert.equal(terminateCount, 0, 'cancelling chat highlight jobs must NOT terminate the shared Worker')

  // Worker replies to cancelled job #1: callback ignored, job #3 immediately pumped on SAME Worker.
  const id1 = createdWorkers[0].posted[0].id
  createdWorkers[0].onmessage({ data: { id: id1, ok: true, packed: fakePacked } })
  assert.equal(res1.length, 0, 'cancelled active job callback must not fire')
  assert.equal(res2.length, 0, 'cancelled queued job callback must not fire')
  assert.equal(createdWorkers[0].posted.length, 2, 'job #3 must run on the same Worker without respawn')
  assert.equal(createdWorkers[0].posted[1].code, 'const c = 3')

  const id3 = createdWorkers[0].posted[1].id
  createdWorkers[0].onmessage({ data: { id: id3, ok: true, packed: fakePacked } })
  assert.equal(res3.length, 1)
  assert.equal(res3[0].ok, true)
  assert.equal(terminateCount, 0)

  // Single-task 5s timeout: terminates hung Worker and rebuilds fresh Worker for next job.
  const resHung = []
  const resAfter = []
  q.enqueue('const hung = 1', 'ts', 20_000, (r) => resHung.push(r))
  q.enqueue('const fresh = 2', 'ts', 20_000, (r) => resAfter.push(r))
  advance(5_000)
  assert.equal(terminateCount, 1, 'timeout must terminate the hung Worker')
  assert.deepEqual(resHung, [{ ok: false, reason: 'timeout' }])
  assert.equal(createdWorkers.length, 2, 'next queued job must spin up a fresh Worker')
  const idFresh = createdWorkers[1].posted[0].id
  createdWorkers[1].onmessage({ data: { id: idFresh, ok: true, packed: fakePacked } })
  assert.equal(resAfter.length, 1)
  assert.equal(resAfter[0].ok, true)

  // 4B. React 19 <Code> >8KB Worker dispatch + stale version discard
  codeMod.forgetColours()
  const workers4b = []
  const q4b = codeMod.createChatHighlightQueue({
    createWorker: () => {
      const w = {
        posted: [],
        onmessage: null,
        onerror: null,
        postMessage(msg) { this.posted.push(msg) },
        terminate() {},
      }
      workers4b.push(w)
      return w
    },
  })
  codeMod.__setChatHighlightQueueForTest(q4b)

  const bigA = 'const alpha = "A";\n'.repeat(500) // ~9,500 chars > 8,000
  const bigB = 'const beta = "B";\n'.repeat(500)  // ~9,000 chars > 8,000
  const container = doc.createElement('div')
  doc.body.appendChild(container)
  const root = createRoot(container)
  try {
    flushSync(() => {
      root.render(React.createElement(codeMod.Code, { text: bigA, lang: 'ts', closed: true }))
    })
    assert.equal(workers4b.length, 1)
    assert.equal(workers4b[0].posted.length, 1)
    assert.equal(container.querySelectorAll('span').length, 0, 'pending >8KB block renders plain text first')

    // Switch to bigB BEFORE bigA finishes!
    flushSync(() => {
      root.render(React.createElement(codeMod.Code, { text: bigB, lang: 'ts', closed: true }))
    })
    // Deliver stale bigA reply -> must be discarded, NOT rendered onto bigB, and pumps bigB.
    const packedA = globalThis.__TEST_HL_MOD__.packTokens(bigA, 'ts')
    flushSync(() => {
      workers4b[0].onmessage({ data: { id: workers4b[0].posted[0].id, ok: true, packed: packedA } })
    })
    assert.equal(container.textContent, bigB, 'stale Worker reply must never overwrite newer code text')
    assert.equal(container.querySelectorAll('span').length, 0, 'stale bigA highlight must be discarded')
    assert.equal(workers4b[0].posted.length, 2, 'bigB must now be dispatched to shared Worker')

    // Deliver bigB reply -> applied and cached in done LRU!
    const packedB = globalThis.__TEST_HL_MOD__.packTokens(bigB, 'ts')
    flushSync(() => {
      workers4b[0].onmessage({ data: { id: workers4b[0].posted[1].id, ok: true, packed: packedB } })
    })
    assert.equal(container.textContent, bigB, 'highlighted bigB must preserve exact source text')
    assert.ok(container.querySelectorAll('span').length > 500, 'bigB must render highlighted <span> tokens')
    assert.equal(codeMod.hasCachedColour(bigB, 'ts'), true, 'Worker-highlighted >8KB block must populate done LRU')
    assert.equal(codeMod.hasCachedColour(bigA, 'ts'), false, 'discarded stale bigA must not pollute done LRU')

    // 4C. Graceful fallback when Worker is undefined (Node / SSR environment)
    codeMod.__setChatHighlightQueueForTest(null)
    codeMod.forgetColours()
    assert.equal(typeof globalThis.Worker, 'undefined', 'Node test env has no Worker global')
    const bigC = 'const gamma = 123;\n'.repeat(500) // ~9,500 chars > 8,000
    flushSync(() => {
      root.render(React.createElement(codeMod.Code, { text: bigC, lang: 'ts', closed: true }))
    })
    // Wait for scheduleIdle (setTimeout 0 fallback in Node)
    await new Promise((r) => setTimeout(r, 30))
    assert.equal(container.textContent, bigC)
    assert.ok(container.querySelectorAll('span').length > 500, 'no-Worker fallback must still highlight >8KB block')
    assert.equal(codeMod.hasCachedColour(bigC, 'ts'), true, 'no-Worker fallback result must populate done LRU')
  } finally {
    codeMod.__setChatHighlightQueueForTest(null)
    flushSync(() => root.unmount())
    doc.body.removeChild(container)
  }
}

// ============================================================================
// 5. CodePre shared single ResizeObserver + rAF coalescing
// ============================================================================
console.log('[perf-md] stage 5: CodePre single shared ResizeObserver across streaming updates')
{
  let roCreated = 0
  let roObserved = 0
  let roUnobserved = 0
  let roDisconnected = 0
  const origRO = globalThis.ResizeObserver
  const origRAF = globalThis.requestAnimationFrame
  const origCAF = globalThis.cancelAnimationFrame

  globalThis.ResizeObserver = class MockResizeObserver {
    constructor(cb) {
      this.cb = cb
      roCreated++
    }
    observe() { roObserved++ }
    unobserve() { roUnobserved++ }
    disconnect() { roDisconnected++ }
  }
  const rafQueue = []
  let rafId = 1
  globalThis.requestAnimationFrame = (fn) => {
    const id = rafId++
    rafQueue.push({ id, fn, cancelled: false })
    return id
  }
  globalThis.cancelAnimationFrame = (id) => {
    const item = rafQueue.find((x) => x.id === id)
    if (item) item.cancelled = true
  }

  const container = doc.createElement('div')
  doc.body.appendChild(container)
  const root = createRoot(container)
  try {
    const fixedBlocks = Array.from({ length: 4 }, (_, i) => `\`\`\`ts\nconst block${i} = ${i}\n\`\`\``).join('\n\n')
    let streamCode = 'const s = 0'
    flushSync(() => {
      root.render(React.createElement(Markdown, { text: `${fixedBlocks}\n\n\`\`\`ts\n${streamCode}` }))
    })
    assert.equal(roCreated, 1, '5 CodePre blocks must share exactly 1 ResizeObserver instance')
    assert.equal(roObserved, 5, 'all 5 <pre> elements observed once')

    for (let i = 1; i <= 15; i++) {
      streamCode += `\nconst s${i} = ${i}`
      flushSync(() => {
        root.render(React.createElement(Markdown, { text: `${fixedBlocks}\n\n\`\`\`ts\n${streamCode}` }))
      })
    }
    assert.equal(roCreated, 1, '15 streaming updates must NOT create any new ResizeObserver')
    assert.equal(roObserved, 5, 'streaming text updates must NOT re-observe <pre>')
    assert.equal(roUnobserved, 0, 'streaming text updates must NOT unobserve <pre>')

    // Flush rAF queue and verify overflow class toggles cleanly when scrollWidth > clientWidth + 1.
    const pres = container.querySelectorAll('pre')
    assert.equal(pres.length, 5)
    pres[4].scrollWidth = 500
    pres[4].clientWidth = 200
    flushSync(() => {
      for (const item of rafQueue.splice(0)) {
        if (!item.cancelled) item.fn()
      }
    })
    assert.equal(pres[4].className, 'is-more', 'rAF look must apply .is-more when overflowing')

    flushSync(() => root.unmount())
    assert.equal(roUnobserved, 5, 'unmount must unobserve all 5 <pre> elements')
    assert.equal(roDisconnected, 1, 'shared ResizeObserver must disconnect when observer count reaches 0')
  } finally {
    globalThis.ResizeObserver = origRO
    globalThis.requestAnimationFrame = origRAF
    globalThis.cancelAnimationFrame = origCAF
    if (container.parentNode) doc.body.removeChild(container)
  }
}

// ============================================================================
// 6. terminal.css compositor-only loading bar, inactive pause & containment
// ============================================================================
console.log('[perf-md] stage 6: terminal.css compositor animation, inactive pause & containment')
{
  const css = readFileSync(join(webDir, 'src/styles/terminal.css'), 'utf8')
  const loadingBarBlock = css.match(/\.convo-thinking-loading-bar\s*\{[^}]*\}/)?.[0] ?? ''
  const loadingAfterBlock = css.match(/\.convo-thinking-loading-bar::after\s*\{[^}]*\}/)?.[0] ?? ''
  const shimmerKf = css.match(/@keyframes\s+convo-thinking-shimmer\s*\{[\s\S]*?\n\}/)?.[0] ?? ''

  assert.match(loadingBarBlock, /position:\s*relative;/, '.convo-thinking-loading-bar must be position: relative')
  assert.match(loadingBarBlock, /overflow:\s*hidden;/, '.convo-thinking-loading-bar must clip its ::after sweep')
  assert.doesNotMatch(loadingBarBlock, /background-position|background-size/, '.convo-thinking-loading-bar must not animate background-position')
  assert.match(loadingAfterBlock, /inset:\s*0;/, '.convo-thinking-loading-bar::after must use inset: 0')
  assert.match(loadingAfterBlock, /will-change:\s*transform;/, '.convo-thinking-loading-bar::after must hint will-change: transform')
  assert.match(shimmerKf, /translateX\(-100%\)/, 'convo-thinking-shimmer must animate transform translateX')
  assert.match(shimmerKf, /translateX\(100%\)/, 'convo-thinking-shimmer must animate transform translateX')
  assert.doesNotMatch(shimmerKf, /background-position/, 'convo-thinking-shimmer must not animate background-position')

  // Preserve original .term-root.inactive .convo-shimmer rule verbatim
  assert.match(css, /\.term-root\.inactive\s+\.convo-shimmer\s*\{\s*animation-play-state:\s*paused\s*!important;\s*\}/)

  // Verify inactive tab pause rule covers background infinite animations
  const inactiveBlock = css.match(/\.term-root\.inactive\s+\.convo-thinking-loading-bar::after[\s\S]*?animation-play-state:\s*paused\s*!important;\s*\}/)?.[0] ?? ''
  assert.ok(inactiveBlock.length > 0, 'terminal.css must define consolidated .term-root.inactive pause rule')
  for (const sel of [
    '.convo-list-sdot.is-working',
    '.agent-icon-dot.is-working',
    '.convo-subbatch-dot.is-running',
    '.convo-spin',
    '.convo-running-spin',
    '.convo-runbar-dot',
    '.convo-runbar-pulse',
    '.composer-blocked-dot.is-pulse',
    '.convo-state-spin',
    '.term-status.s-connecting .dot',
    '.speech-dot',
    '.speech-pulse',
    '.speech-spin',
  ]) {
    assert.ok(inactiveBlock.includes(sel), `inactive pause rule must include ${sel}`)
  }

  // Verify safe CSS containment (no paint containment that could clip focus rings / tooltips)
  const listRowBlock = css.match(/(?:^|\n)\.convo-list-row\s*\{[^}]*\}/)?.[0] ?? ''
  const listGroupsBlock = css.match(/(?:^|\n)\.convo-side\s*>\s*\.convo-list-groups\s*\{[^}]*\}/)?.[0] ?? ''
  const sideBlock = css.match(/(?:^|\n)\.convo-side\s*\{[^}]*\}/)?.[0] ?? ''
  assert.match(listRowBlock, /contain:\s*layout\s+style;/, '.convo-list-row must use contain: layout style')
  assert.doesNotMatch(listRowBlock, /contain:[^;]*paint/, '.convo-list-row must not use paint containment')
  assert.match(listGroupsBlock, /contain:\s*layout\s+style;/, '.convo-side > .convo-list-groups must use contain: layout style')
  assert.match(sideBlock, /contain:\s*style;/, '.convo-side must use contain: style (preserving fixed-position .convo-row-tip)')
}

console.log('test-perf-markdown-worker: all tests passed')
