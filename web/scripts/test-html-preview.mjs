import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import ts from 'typescript'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const parseTsx = (rel) => ts.createSourceFile(rel, readSrc(rel), ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)

const previewFile = parseTsx('../src/terminal/textPreview.tsx')

function transpileDecl(srcFile, name) {
  const node = srcFile.statements.find(
    (s) =>
      (ts.isFunctionDeclaration(s) && s.name?.text === name) ||
      (ts.isVariableStatement(s) && s.declarationList.declarations.some((d) => ts.isIdentifier(d.name) && d.name.text === name)),
  )
  assert.ok(node, `expected declaration ${name} in ${srcFile.fileName}`)
  const raw = node.getText(srcFile).replace(/^export\s+/, '')
  return ts.transpileModule(raw, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      jsx: ts.JsxEmit.React,
    },
  }).outputText
}

function findAll(node, pred, out = []) {
  if (!node || typeof node !== 'object') return out
  if (Array.isArray(node)) {
    for (const item of node) findAll(item, pred, out)
    return out
  }
  if (React.isValidElement(node)) {
    if (pred(node)) out.push(node)
    if (node.props) {
      for (const key of ['children', 'tools', 'extra', 'icon']) {
        if (key in node.props) findAll(node.props[key], pred, out)
      }
    }
  }
  return out
}

function makeHooks() {
  const states = []
  const refs = []
  const memos = []
  const changeDeps = []
  let sIdx = 0
  let rIdx = 0
  let mIdx = 0
  let cIdx = 0
  return {
    reset() {
      sIdx = 0
      rIdx = 0
      mIdx = 0
      cIdx = 0
    },
    useState(init) {
      const i = sIdx++
      if (i >= states.length) states.push(typeof init === 'function' ? init() : init)
      const set = (v) => {
        states[i] = typeof v === 'function' ? v(states[i]) : v
      }
      return [states[i], set]
    },
    useRef(init) {
      const i = rIdx++
      if (i >= refs.length) refs.push({ current: init })
      return refs[i]
    },
    useMemo(fn, deps) {
      const i = mIdx++
      const prev = memos[i]
      if (!prev || !deps || deps.length !== prev.deps.length || deps.some((d, j) => !Object.is(d, prev.deps[j]))) {
        memos[i] = { val: fn(), deps }
      }
      return memos[i].val
    },
    useEffect() {},
    useEffectOnChange(fn, deps) {
      const i = cIdx++
      const prev = changeDeps[i]
      const changed = !prev || deps.length !== prev.length || deps.some((d, j) => !Object.is(d, prev[j]))
      changeDeps[i] = deps
      if (changed) fn()
    },
  }
}

function loadTextPreview(hooks, { initialRead = null } = {}) {
  const names = [
    'IMAGE_EXT',
    'HTML_EXT',
    'SVG_EXT',
    'HTML_PREVIEW_MAX',
    'NOT_TEXT',
    'baseName',
    'htmlHasExternalRefs',
    'LANG',
    'NAMED',
    'own',
    'langOf',
    'MD_DRAWN_MAX',
    'nums',
    'TextPreview',
    'DockedFrame',
  ]
  const code = names.map((n) => transpileDecl(previewFile, n)).join('\n')
  let stateCall = 0
  const origUseState = hooks.useState.bind(hooks)
  const wrappedHooks = {
    ...hooks,
    reset() {
      stateCall = 0
      hooks.reset()
    },
    useState(init) {
      const idx = stateCall++
      // State #0 in TextPreview is `read`
      if (idx === 0) return origUseState(initialRead)
      return origUseState(init)
    },
  }
  const blobURLs = []
  const env = {
    React,
    ...wrappedHooks,
    t: (k) => k,
    api: () => new Promise(() => {}),
    ApiError: class ApiError extends Error {},
    errorText: (e) => String(e),
    readError: (e) => String(e),
    isDark: () => false,
    usePrefs: () => {},
    useDownload: () => () => {},
    useObjectURL: (blob) => {
      if (!blob) return null
      const u = `blob:test/${blob.type}/${blobURLs.length + 1}`
      blobURLs.push({ url: u, blob })
      return u
    },
    Dialog: (p) => React.createElement('DialogStub', p, p.children),
    DialogHead: (p) => React.createElement('DialogHeadStub', p),
    HeadTool: (p) => React.createElement('HeadToolStub', p, p.children),
    FileTools: (p) => React.createElement('FileToolsStub', p, p.extra),
    FileTypeIcon: (p) => React.createElement('FileTypeIconStub', p),
    fileWhere: (p) => p,
    formatSize: (n) => `${n} B`,
    Code: (p) => React.createElement('CodeStub', p),
    Markdown: (p) => React.createElement('MarkdownStub', p),
    Download: () => React.createElement('DownloadIcon'),
    Eye: () => React.createElement('EyeIcon'),
    FileCode2: () => React.createElement('FileCode2Icon'),
    BookOpen: () => React.createElement('BookOpenIcon'),
    RotateCw: () => React.createElement('RotateCwIcon'),
  }
  const mod = new Function(
    'env',
    `with (env) {\n${code}\nreturn { TextPreview, htmlHasExternalRefs, HTML_EXT, SVG_EXT, HTML_PREVIEW_MAX }\n}`,
  )(env)
  return { ...mod, hooks: wrappedHooks, blobURLs }
}

// ============================================================================
// 1. htmlHasExternalRefs: data:, #, blob:, relative paths, http(s): absolute URLs
// ============================================================================
{
  const { htmlHasExternalRefs } = loadTextPreview(makeHooks())

  // Allowed / non-external references must NOT trigger notice:
  assert.equal(htmlHasExternalRefs('<h1>Self-contained</h1><style>body{color:red}</style><script>console.log(1)</script>'), false)
  assert.equal(htmlHasExternalRefs('<img src="data:image/png;base64,iVBORw0KGgo=">'), false, 'data: URI should not trigger notice')
  assert.equal(htmlHasExternalRefs('<a href="#section-1">Jump</a>'), false, '# anchor should not trigger notice')
  assert.equal(htmlHasExternalRefs('<img src="blob:https://example.com/uuid">'), false, 'blob: URI should not trigger notice')
  assert.equal(htmlHasExternalRefs('<a href="mailto:a@b.com">mail</a><a href="tel:123">tel</a>'), false)
  assert.equal(htmlHasExternalRefs('<!-- <link rel="stylesheet" href="old.css"> --><div data-src="ignored.png"></div>'), false)
  assert.equal(htmlHasExternalRefs('<script>const html = \'<img src="local.png">\';</script><p>hi</p>'), false)

  // Relative paths MUST trigger notice:
  assert.equal(htmlHasExternalRefs('<link rel="stylesheet" href="style.css">'), true, 'relative stylesheet must trigger notice')
  assert.equal(htmlHasExternalRefs('<img src="./images/logo.png">'), true, 'relative image must trigger notice')
  assert.equal(htmlHasExternalRefs('<script src="../app.js"></script>'), true, 'relative script must trigger notice')
  assert.equal(htmlHasExternalRefs('<img src=/static/pic.png>'), true, 'unquoted root-relative src must trigger notice')

  // External http(s): and protocol-relative URLs MUST also trigger notice (blocked by default-src none):
  assert.equal(htmlHasExternalRefs('<img src="https://example.com/photo.png">'), true, 'https: absolute URL must trigger notice')
  assert.equal(htmlHasExternalRefs('<link rel="stylesheet" href="http://cdn.example.com/a.css">'), true, 'http: absolute URL must trigger notice')
  assert.equal(htmlHasExternalRefs('<script src="//cdn.example.com/lib.js"></script>'), true, 'protocol-relative URL must trigger notice')
}

// ============================================================================
// 2. HTML file: toggle button present, defaults to source, toggles to sandboxed
//    iframe (sandbox="allow-scripts", no srcDoc, referrerpolicy="no-referrer"),
//    and unmounts iframe when returning to source or switching files / lines.
// ============================================================================
{
  const read = {
    text: '<!doctype html><link rel="stylesheet" href="style.css"><h1>Report</h1>',
    size: 70,
    cut: false,
  }
  const { TextPreview, hooks } = loadTextPreview(makeHooks(), { initialRead: read })
  const render = (props) => {
    hooks.reset()
    return TextPreview({
      sid: 'sess-1',
      path: '/tmp/candidates-1201.html',
      onClose: () => {},
      ...props,
    })
  }

  // Initial render: defaults to source, toggle button present, no iframe.
  const tree1 = render()
  const [toggle1] = findAll(tree1, (el) => el.type === 'button' && el.props.className?.includes('text-preview-mode'))
  assert.ok(toggle1, '.html file must render preview toggle button')
  assert.equal(toggle1.props['aria-pressed'], false)
  assert.equal(findAll(tree1, (el) => el.type === 'iframe').length, 0, '.html must default to source (no iframe)')
  assert.equal(findAll(tree1, (el) => el.type === 'div' && el.props.className === 'text-preview-code').length, 1)

  // Click toggle -> renders sandboxed iframe + external resource notice.
  toggle1.props.onClick()
  const tree2 = render()
  const iframes2 = findAll(tree2, (el) => el.type === 'iframe')
  assert.equal(iframes2.length, 1, 'switching .html to preview must render iframe')
  const frame = iframes2[0]
  assert.equal(frame.props.sandbox, 'allow-scripts', 'iframe sandbox must be exactly "allow-scripts"')
  assert.equal(frame.props.srcDoc, undefined, 'iframe must not use srcDoc')
  assert.equal(frame.props.referrerPolicy, 'no-referrer')
  assert.equal(frame.props.src, '/api/sessions/sess-1/files/html?path=%2Ftmp%2Fcandidates-1201.html')
  const notes2 = findAll(tree2, (el) => el.type === 'p' && el.props.className === 'text-preview-html-note')
  assert.equal(notes2.length, 1, 'external/relative resource notice must be shown above iframe')
  assert.equal(notes2[0].props.children, 'preview.htmlRefs')

  // Click toggle back to source -> iframe unmounts.
  const [toggle2] = findAll(tree2, (el) => el.type === 'button' && el.props.className?.includes('text-preview-mode'))
  assert.equal(toggle2.props['aria-pressed'], true)
  toggle2.props.onClick()
  const tree3 = render()
  assert.equal(findAll(tree3, (el) => el.type === 'iframe').length, 0, 'switching back to source must unmount iframe')

  // Switch back to preview, then switch to another file -> resets to source, iframe unmounts.
  const [toggle3] = findAll(tree3, (el) => el.type === 'button' && el.props.className?.includes('text-preview-mode'))
  toggle3.props.onClick()
  const tree4 = render()
  assert.equal(findAll(tree4, (el) => el.type === 'iframe').length, 1)
  const tree5 = render({ path: '/tmp/other.htm' })
  assert.equal(findAll(tree5, (el) => el.type === 'iframe').length, 0, 'changing file must reset to source and unmount iframe')
  assert.equal(findAll(tree5, (el) => el.type === 'button' && el.props.className?.includes('text-preview-mode')).length, 1, '.htm must also show toggle')

  // Switch back to preview, then open with lines -> resets to source, iframe unmounts.
  const [toggle5] = findAll(tree5, (el) => el.type === 'button' && el.props.className?.includes('text-preview-mode'))
  toggle5.props.onClick()
  assert.equal(findAll(render({ path: '/tmp/other.htm' }), (el) => el.type === 'iframe').length, 1)
  const tree6 = render({ path: '/tmp/other.htm', lines: { from: 1, to: 1 }, asked: 1 })
  assert.equal(findAll(tree6, (el) => el.type === 'iframe').length, 0, 'opening with lines must show source')
}

// ============================================================================
// 3. Self-contained HTML (no external/relative refs) hides notice; > 2 MB HTML
//    refuses iframe and shows too-large alert; 1.5 MB cut HTML still previews
//    without showing the 1 MB text-cut footer.
// ============================================================================
{
  const read = { text: '<!doctype html><img src="data:image/png;base64,AA=="><a href="#top">top</a>', size: 75, cut: false }
  const { TextPreview, hooks } = loadTextPreview(makeHooks(), { initialRead: read })
  const render = () => {
    hooks.reset()
    return TextPreview({ sid: 's1', path: '/tmp/self.html', onClose: () => {} })
  }
  const [toggle] = findAll(render(), (el) => el.type === 'button' && el.props.className?.includes('text-preview-mode'))
  toggle.props.onClick()
  const tree = render()
  assert.equal(findAll(tree, (el) => el.type === 'iframe').length, 1)
  assert.equal(findAll(tree, (el) => el.type === 'p' && el.props.className === 'text-preview-html-note').length, 0, 'self-contained HTML must not show external resource notice')
}

{
  const read = { text: '<html>big</html>', size: (2 << 20) + 1, cut: true }
  const { TextPreview, hooks } = loadTextPreview(makeHooks(), { initialRead: read })
  const render = () => {
    hooks.reset()
    return TextPreview({ sid: 's1', path: '/tmp/huge.html', onClose: () => {} })
  }
  const [toggle] = findAll(render(), (el) => el.type === 'button' && el.props.className?.includes('text-preview-mode'))
  toggle.props.onClick()
  const tree = render()
  assert.equal(findAll(tree, (el) => el.type === 'iframe').length, 0, '> 2 MB HTML must not render iframe')
  assert.equal(findAll(tree, (el) => el.type === 'p' && el.props.children === 'preview.htmlTooLarge').length, 1)
}

{
  const read = { text: '<html>1.5mb</html>', size: 1_500_000, cut: true }
  const { TextPreview, hooks } = loadTextPreview(makeHooks(), { initialRead: read })
  const render = () => {
    hooks.reset()
    return TextPreview({ sid: 's1', path: '/tmp/mid.html', onClose: () => {} })
  }
  const [toggle] = findAll(render(), (el) => el.type === 'button' && el.props.className?.includes('text-preview-mode'))
  toggle.props.onClick()
  const tree = render()
  assert.equal(findAll(tree, (el) => el.type === 'iframe').length, 1, '1.5 MB HTML must still render iframe')
  assert.equal(findAll(tree, (el) => el.type === 'p' && el.props.className?.includes('text-preview-cut')).length, 0, 'HTML preview must not show 1 MB text-cut banner')
}

// ============================================================================
// 4. SVG file: toggle button present, defaults to source, toggles to <img src="blob:...">
//    (no iframe, scripts cannot execute in <img>).
// ============================================================================
{
  const read = { text: '<svg xmlns="http://www.w3.org/2000/svg"><circle r="10"/></svg>', size: 60, cut: false }
  const { TextPreview, hooks, blobURLs } = loadTextPreview(makeHooks(), { initialRead: read })
  const render = () => {
    hooks.reset()
    return TextPreview({ sid: 's1', path: '/tmp/diagram.svg', onClose: () => {} })
  }
  const tree1 = render()
  const [toggle1] = findAll(tree1, (el) => el.type === 'button' && el.props.className?.includes('text-preview-mode'))
  assert.ok(toggle1, '.svg file must render preview toggle button')
  assert.equal(findAll(tree1, (el) => el.type === 'img').length, 0, '.svg must default to source')
  assert.equal(findAll(tree1, (el) => el.type === 'iframe').length, 0)

  toggle1.props.onClick()
  const tree2 = render()
  const imgs = findAll(tree2, (el) => el.type === 'img')
  assert.equal(imgs.length, 1, 'switching .svg to preview must render <img>')
  assert.match(imgs[0].props.src, /^blob:/, 'SVG preview <img> must use blob: URL')
  assert.equal(findAll(tree2, (el) => el.type === 'iframe').length, 0, 'SVG preview must not use iframe')
  assert.equal(blobURLs.length, 1)
  assert.match(blobURLs[0].blob.type, /^image\/svg\+xml/i)
}

// ============================================================================
// 5. Non-previewable source file (.ts) has no toggle; i18n copy covers both
//    local/same-dir and external resources; CSS has 44px mobile tap target.
// ============================================================================
{
  const read = { text: 'export const x = 1\n', size: 19, cut: false }
  const { TextPreview, hooks } = loadTextPreview(makeHooks(), { initialRead: read })
  hooks.reset()
  const tree = TextPreview({ sid: 's1', path: '/tmp/index.ts', onClose: () => {} })
  assert.equal(findAll(tree, (el) => el.type === 'button' && el.props.className?.includes('text-preview-mode')).length, 0, '.ts must not show preview toggle')
}

{
  const i18nSrc = readSrc('../src/i18n.ts')
  assert.match(i18nSrc, /'preview\.htmlRefs':\s*'[^']*同目录[^']*外部[^']*'/, 'zh preview.htmlRefs must mention both local/same-dir and external resources')
  assert.match(i18nSrc, /'preview\.htmlRefs':\s*'[^']*Local[^']*external[^']*'/i, 'en preview.htmlRefs must mention both local and external resources')

  const css = readSrc('../src/styles/app.css')
  assert.match(css, /\.text-preview-mode\s*\{[^}]*min-height:\s*44px/, '.text-preview-mode must guarantee >= 44px touch target height on mobile')
  assert.match(css, /\.text-preview-html-frame\s*\{[^}]*width:\s*100%[^}]*max-width:\s*100%/, 'iframe must fill container without horizontal overflow')
}

console.log('html-preview: all tests passed')
