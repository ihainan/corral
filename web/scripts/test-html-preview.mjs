import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import ts from 'typescript-api'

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
  const effects = []
  const cleanups = []
  let sIdx = 0
  let rIdx = 0
  let mIdx = 0
  let eIdx = 0
  return {
    reset() {
      sIdx = 0
      rIdx = 0
      mIdx = 0
      eIdx = 0
    },
    setStateAt(i, val) {
      states[i] = val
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
    useCallback(fn) {
      return fn
    },
    useEffect(fn, deps) {
      const i = eIdx++
      if (!fn.toString().includes('addEventListener')) return
      const prev = effects[i]
      const changed = !prev || !deps || deps.length !== prev.length || deps.some((d, j) => !Object.is(d, prev[j]))
      effects[i] = deps
      if (changed) {
        if (cleanups[i]) cleanups[i]()
        cleanups[i] = fn()
      }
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
    'HTML_ERR_MSG',
    'readError',
    'htmlPreviewError',
    'MD_DRAWN_MAX',
    'WRAP_KEY',
    'initialPreviewWrap',
    'countLines',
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
  const msgListeners = new Set()
  const mockWindow = {
    addEventListener(type, fn) {
      if (type === 'message') msgListeners.add(fn)
    },
    removeEventListener(type, fn) {
      if (type === 'message') msgListeners.delete(fn)
    },
    dispatchMessage(evt) {
      for (const fn of [...msgListeners]) fn(evt)
    },
  }
  class FakeApiError extends Error {
    constructor(status, code, message) {
      super(message)
      this.status = status
      this.code = code
      this.human = `error.${code}`
    }
  }
  const env = {
    React,
    ...wrappedHooks,
    window: mockWindow,
    AbortController,
    t: (k) => k,
    api: () => new Promise(() => {}),
    ApiError: FakeApiError,
    errorText: (e) => (e instanceof FakeApiError ? e.human : 'error.internal'),
    isDark: () => false,
    usePrefs: () => {},
    local: { get: () => null, set: () => {} },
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
    PreviewCodeBody: (p) => React.createElement('PreviewCodeBodyStub', p),
    Markdown: (p) => React.createElement('MarkdownStub', p),
    resolvePreviewImageApiUrl: () => null,
    createPreviewImageToken: () => ({ loaded: new Set() }),
    QueuedPreviewImg: (p) => React.createElement('QueuedPreviewImgStub', p),
    Download: () => React.createElement('DownloadIcon'),
    Eye: () => React.createElement('EyeIcon'),
    FileCode2: () => React.createElement('FileCode2Icon'),
    BookOpen: () => React.createElement('BookOpenIcon'),
    Quote: () => React.createElement('QuoteIcon'),
    RotateCw: () => React.createElement('RotateCwIcon'),
    WrapText: () => React.createElement('WrapTextIcon'),
    formatCodeSelectionQuote: () => '',
    resolvePreviewSelectionQuote: () => null,
  }
  const mod = new Function(
    'env',
    `with (env) {\n${code}\nreturn { TextPreview, htmlHasExternalRefs, htmlPreviewError, HTML_ERR_MSG, HTML_EXT, SVG_EXT, HTML_PREVIEW_MAX }\n}`,
  )(env)
  return { ...mod, hooks: wrappedHooks, blobURLs, mockWindow }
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
// 4. SVG file (O7): toggle button present, defaults to graphic preview via
//    <img src="/api/sessions/.../files/svg?path=..."> (never blob: or data:,
//    no iframe, never calls createObjectURL), toggles to source and back,
//    and opens as source when lines are requested.
// ============================================================================
{
  const previewSrc = readSrc('../src/terminal/textPreview.tsx')
  assert.doesNotMatch(previewSrc, /createObjectURL|useObjectURL|new\s+Blob\b/, 'textPreview.tsx must not create object URLs or Blobs for SVG preview')

  const read = { text: '<svg xmlns="http://www.w3.org/2000/svg"><circle r="10"/></svg>', size: 60, cut: false }
  const { TextPreview, hooks, blobURLs } = loadTextPreview(makeHooks(), { initialRead: read })
  const render = (extra = {}) => {
    hooks.reset()
    return TextPreview({ sid: 's1', path: '/tmp/diagram.svg', onClose: () => {}, ...extra })
  }
  const tree1 = render()
  const [toggle1] = findAll(tree1, (el) => el.type === 'button' && el.props.className?.includes('text-preview-mode'))
  assert.ok(toggle1, '.svg file must render preview toggle button')
  const imgs = findAll(tree1, (el) => el.type === 'img')
  assert.equal(imgs.length, 1, '.svg must default to graphic preview <img>')
  assert.equal(imgs[0].props.src, '/api/sessions/s1/files/svg?path=%2Ftmp%2Fdiagram.svg', 'SVG preview <img> must use sandboxed /files/svg endpoint')
  assert.doesNotMatch(imgs[0].props.src, /^(?:blob|data):/i, 'SVG preview <img> must never use blob: or data: URL')
  assert.equal(imgs[0].props.referrerPolicy, 'no-referrer')
  assert.equal(findAll(tree1, (el) => el.type === 'iframe').length, 0, 'SVG preview must not use iframe')
  assert.equal(blobURLs.length, 0, 'SVG preview must not call useObjectURL')

  // Opening SVG with specific lines defaults to source:
  const treeLines = render({ lines: { from: 1, to: 1 }, asked: 1 })
  assert.equal(findAll(treeLines, (el) => el.type === 'img').length, 0, '.svg opened with lines must show source')
  // Back to default preview:
  const treeDefault = render()
  const imgsDefault = findAll(treeDefault, (el) => el.type === 'img')
  assert.equal(imgsDefault.length, 1)

  // SVG error clears when the file is re-read with new content (e.g., returning from a hidden tab),
  // when clicking Retry, AND when toggling Source -> Preview.
  imgsDefault[0].props.onError()
  const treeErr = render()
  assert.equal(findAll(treeErr, (el) => el.type === 'img').length, 0, 'failed SVG must hide <img>')
  assert.equal(findAll(treeErr, (el) => el.type === 'p' && el.props.children === 'preview.svgInvalid').length, 1)

  // Clicking Retry clears the error and remounts <img> with a new key:
  const prevSvgKey = imgsDefault[0].key
  const [retryBtn] = findAll(treeErr, (el) => el.type === 'button' && el.props.children === 'common.retry')
  assert.ok(retryBtn, 'SVG error must provide Retry button')
  retryBtn.props.onClick()
  const treeRetried = render()
  const retriedImgs = findAll(treeRetried, (el) => el.type === 'img')
  assert.equal(retriedImgs.length, 1, 'clicking Retry must render <img> again')
  assert.notEqual(retriedImgs[0].key, prevSvgKey, 'retried SVG <img> must have a new React key')

  // Simulate re-reading a fixed SVG for the SAME path/sid/mode/again after error:
  retriedImgs[0].props.onError()
  assert.equal(findAll(render(), (el) => el.type === 'p' && el.props.children === 'preview.svgInvalid').length, 1)
  hooks.setStateAt(0, { text: '<svg xmlns="http://www.w3.org/2000/svg"><rect width="10" height="10"/></svg>', size: 75, cut: false })
  const treeFixed = render()
  assert.equal(findAll(treeFixed, (el) => el.type === 'p' && el.props.children === 'preview.svgInvalid').length, 0, 'stale SVG error must clear when new content is read')
  const fixedImgs = findAll(treeFixed, (el) => el.type === 'img')
  assert.equal(fixedImgs.length, 1, 'fixed SVG must render <img> again')

  // Trigger error again, then toggle Source -> Preview -> error must also clear for retry.
  fixedImgs[0].props.onError()
  const treeErr2 = render()
  assert.equal(findAll(treeErr2, (el) => el.type === 'p' && el.props.children === 'preview.svgInvalid').length, 1)
  const [toSourceBtn] = findAll(treeErr2, (el) => el.type === 'button' && el.props.className?.includes('text-preview-mode'))
  toSourceBtn.props.onClick()
  const treeBackSource = render()
  assert.equal(findAll(treeBackSource, (el) => el.type === 'img').length, 0, 'switching .svg to source must hide <img>')
  const [toPreviewBtn] = findAll(treeBackSource, (el) => el.type === 'button' && el.props.className?.includes('text-preview-mode'))
  toPreviewBtn.props.onClick()
  const treeRetryPreview = render()
  assert.equal(findAll(treeRetryPreview, (el) => el.type === 'p' && el.props.children === 'preview.svgInvalid').length, 0, 'toggling source -> preview must clear stale SVG error')
  assert.equal(findAll(treeRetryPreview, (el) => el.type === 'img').length, 1)
}

// ============================================================================
// 5. Fix 2: HTML preview failure via postMessage shows localized in-app error
//    UI (matching /files/text) with Retry button; ignores spoofed messages from
//    other windows and never displays untrusted message strings.
// ============================================================================
{
  const read = { text: '<!doctype html><h1>Hello</h1>', size: 29, cut: false }
  const { TextPreview, hooks, mockWindow, HTML_ERR_MSG, htmlPreviewError } = loadTextPreview(makeHooks(), { initialRead: read })

  // Direct error-code mapping assertions:
  assert.equal(htmlPreviewError(429, 'busy'), 'picture.busy')
  assert.equal(htmlPreviewError(404, 'file_not_found'), 'preview.gone')
  assert.equal(htmlPreviewError(409, 'session_ended'), 'preview.ended')
  assert.equal(htmlPreviewError(413, 'too_large'), 'preview.htmlTooLarge')
  assert.equal(htmlPreviewError(415, 'not_html'), 'preview.notHtml')

  const render = () => {
    hooks.reset()
    return TextPreview({ sid: 's1', path: '/tmp/report.html', onClose: () => {} })
  }
  const [toggle] = findAll(render(), (el) => el.type === 'button' && el.props.className?.includes('text-preview-mode'))
  toggle.props.onClick()
  const treePreview = render()
  const [frame] = findAll(treePreview, (el) => el.type === 'iframe')
  assert.ok(frame, 'iframe should be mounted')
  const fakeWin = { id: 'iframe-win' }
  // Attach mock contentWindow onto the iframe's ref object:
  frame.props.ref.current = { contentWindow: fakeWin }

  // Message from another window must be ignored:
  mockWindow.dispatchMessage({ source: { id: 'other-win' }, data: { type: HTML_ERR_MSG, status: 429, code: 'busy' } })
  assert.equal(findAll(render(), (el) => el.type === 'iframe').length, 1, 'message from non-iframe source must be ignored')

  // Message from the mounted preview iframe shows in-app error UI and unmounts iframe:
  mockWindow.dispatchMessage({ source: fakeWin, data: { type: HTML_ERR_MSG, status: 429, code: 'busy', message: 'UNTRUSTED_TEXT' } })
  const treeErr = render()
  assert.equal(findAll(treeErr, (el) => el.type === 'iframe').length, 0, 'HTML preview error must unmount iframe')
  const [alertBox] = findAll(treeErr, (el) => el.type === 'div' && el.props.role === 'alert' && el.props.className === 'picture-note')
  assert.ok(alertBox, 'HTML preview error must render .picture-note alert matching /files/text')
  assert.equal(findAll(alertBox, (el) => el.type === 'p' && el.props.children === 'picture.busy').length, 1, 'must use localized error code text, never untrusted message')
  const [retryBtn] = findAll(alertBox, (el) => el.type === 'button' && el.props.children === 'common.retry')
  assert.ok(retryBtn, 'HTML preview error must provide Retry button')

  // Clicking Retry clears the error and remounts the iframe with a new key:
  const prevKey = frame.key
  retryBtn.props.onClick()
  const treeRetried = render()
  const [retriedFrame] = findAll(treeRetried, (el) => el.type === 'iframe')
  assert.ok(retriedFrame, 'clicking Retry must remount iframe')
  assert.notEqual(retriedFrame.key, prevKey, 'retried iframe must have a new React key')
}

// ============================================================================
// 6. Non-previewable source file (.ts) has no toggle; i18n copy covers both
//    local/same-dir and external resources; Fix 3: CSS handles 320px narrow
//    docked panel and 390/820/1180/1440 layouts with >= 44px touch targets.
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
  assert.match(css, /\.text-preview-mode\s*\{[^}]*min-height:\s*44px[^}]*min-width:\s*44px/, '.text-preview-mode must guarantee >= 44px touch target on mobile/coarse')
  assert.match(css, /\.text-preview-html-frame\s*\{[^}]*width:\s*100%[^}]*max-width:\s*100%/, 'iframe must fill container without horizontal overflow')
  assert.match(css, /\.text-preview-dialog\.text-preview-docked\s*\{[^}]*container-type:\s*inline-size/, 'docked preview must declare inline-size container for narrow side panel wrapping')
  assert.match(css, /\.text-preview-docked\s+\.dlg-title\.is-one\s*\{[^}]*text-overflow:\s*ellipsis/, 'docked filename title must truncate with ellipsis')
  assert.match(css, /@container\s*\(max-width:\s*520px\)\s*\{[\s\S]*?\.text-preview-docked\s+\.dlg-head\s*\{[^}]*flex-wrap:\s*wrap[\s\S]*?\.text-preview-docked\s+\.dlg-tools\s*\{[^}]*order:\s*3[^}]*flex:\s*1\s+0\s+100%[^}]*flex-wrap:\s*wrap/, 'narrow docked panel (e.g. 320px on tablet) must wrap toolbar onto row 2 without squeezing title to 0px')
}

// ============================================================================
// 7. Batch 2 / Change 06: TextPreview selection quote formatting & truncation
// ============================================================================
{
  const quoteSrc = readSrc('../src/terminal/textQuote.ts')
  const { outputText } = ts.transpileModule(quoteSrc, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  const quoteMod = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)

  const q1 = quoteMod.formatCodeSelectionQuote({
    path: '/home/dev/projects/corral/web/src/terminal/dock.tsx',
    fromLine: 12,
    toLine: 15,
    text: 'const a = 1\nconst b = 2',
    lang: 'typescript',
  })
  assert.equal(q1, '> [引用] web/src/terminal/dock.tsx:L12-L15\n```typescript\nconst a = 1\nconst b = 2\n```')

  const qSingle = quoteMod.formatCodeSelectionQuote({
    path: '/srv/app/main.go',
    fromLine: 42,
    toLine: 42,
    text: 'return nil',
  })
  assert.equal(qSingle, '> [引用] /srv/app/main.go:L42\n```go\nreturn nil\n```')

  // Long selection is capped cleanly with ellipsis and triple-backtick body uses 4-backtick fence
  const longLines = Array.from({ length: 150 }, (_, i) => `line-${i + 1}`).join('\n')
  const qLong = quoteMod.formatCodeSelectionQuote({
    path: '/srv/app/big.ts',
    fromLine: 1,
    toLine: 150,
    text: longLines,
    lang: 'typescript',
  })
  assert.ok(qLong.includes('line-120') && !qLong.includes('line-121') && qLong.includes('\n…\n```'))

  const qFence = quoteMod.formatCodeSelectionQuote({
    path: '/srv/app/doc.md',
    fromLine: 5,
    toLine: 7,
    text: '```ts\nconst x = 1\n```',
    lang: 'markdown',
  })
  assert.ok(qFence.includes('````markdown\n') && qFence.endsWith('\n````'))
}

console.log('html-preview: all tests passed')
