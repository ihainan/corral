import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const transpile = (code, jsx = false) =>
  ts.transpileModule(code, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(jsx ? { jsx: ts.JsxEmit.React } : {}),
    },
  }).outputText
const toDataUrl = (code) => `data:text/javascript;base64,${Buffer.from(code).toString('base64')}`

// ============================================================================
// 1. filePreviewMeta.ts: pure classification & untitled-folder naming
// ============================================================================
{
  const mod = await import(toDataUrl(transpile(readSrc('../src/terminal/filePreviewMeta.ts'))))
  assert.equal(mod.isRasterImagePath('/home/dev/shot.png'), true)
  assert.equal(mod.isRasterImagePath('/home/dev/photo.JPEG'), true)
  assert.equal(mod.isRasterImagePath('/home/dev/diagram.svg'), false)
  assert.equal(mod.isSvgPath('/home/dev/diagram.svg'), true)
  assert.equal(mod.isSvgPath('/home/dev/diagram.SVG'), true)
  assert.equal(mod.isDockImagePath('/home/dev/shot.webp'), true)
  assert.equal(mod.isDockImagePath('/home/dev/diagram.svg'), true)
  assert.equal(mod.isDockImagePath('/home/dev/main.ts'), false)
  assert.equal(mod.isHtmlPath('/home/dev/index.html'), true)

  assert.equal(mod.suggestUntitledFolderName(['src', 'web']), 'untitled-folder')
  assert.equal(mod.suggestUntitledFolderName(['untitled-folder', 'src']), 'untitled-folder-2')
  assert.equal(mod.suggestUntitledFolderName(['Untitled-Folder', 'untitled-folder-2']), 'untitled-folder-3')
}

// ============================================================================
// 2. fileDragPayload.ts: per-page signed token, MIME & host/session validation
// ============================================================================
{
  const mod = await import(toDataUrl(transpile(readSrc('../src/terminal/fileDragPayload.ts'))))
  const raw = mod.encodeCorralFileDrag({
    sessionId: 'sess-1',
    hostId: 7,
    fullPath: '/home/dev/app/src/main.ts',
    isDir: false,
  })
  const ok = mod.decodeCorralFileDrag(raw, { sessionId: 'sess-1', hostId: 7 })
  assert.deepEqual(ok, {
    sessionId: 'sess-1',
    hostId: 7,
    fullPath: '/home/dev/app/src/main.ts',
    isDir: false,
  })

  // Cross-host drop must be rejected
  assert.equal(mod.decodeCorralFileDrag(raw, { sessionId: 'sess-2', hostId: 99 }), null)

  // Forged payload without matching per-page token must be rejected
  const forged = JSON.stringify({
    v: 1,
    token: 'forged-token-from-other-page',
    sessionId: 'sess-1',
    hostId: 7,
    fullPath: '/home/dev/secret',
    isDir: false,
  })
  assert.equal(mod.decodeCorralFileDrag(forged, { sessionId: 'sess-1', hostId: 7 }), null)

  // DataTransfer write + read + text/plain fallback
  const bag = new Map()
  const dt = {
    effectAllowed: 'none',
    get types() {
      return [...bag.keys()]
    },
    setData(k, v) {
      bag.set(k, v)
    },
    getData(k) {
      return bag.get(k) ?? ''
    },
  }
  mod.writeCorralFileDrag(dt, { sessionId: 'sess-1', hostId: 7, fullPath: '/home/dev/app/docs', isDir: true })
  assert.equal(mod.hasCorralFileDrag(dt), true)
  assert.equal(dt.getData('text/plain'), '/home/dev/app/docs')
  assert.equal(dt.effectAllowed, 'copy')
  assert.deepEqual(mod.readCorralFileDrag(dt, { sessionId: 'sess-1', hostId: 7 }), {
    sessionId: 'sess-1',
    hostId: 7,
    fullPath: '/home/dev/app/docs',
    isDir: true,
  })
}

// ============================================================================
// 3. FilesDialog.tsx desktop row height virtualizer math & contracts
// ============================================================================
{
  const filesSrc = readSrc('../src/terminal/FilesDialog.tsx')
  const extractFn = (name) => {
    const m = filesSrc.match(new RegExp(`export function ${name}[\\s\\S]*?\\n\\}`))
    assert.ok(m, `expected export function ${name} in FilesDialog.tsx`)
    return m[0]
  }
  const helpers = await import(
    toDataUrl(
      transpile(
        [
          extractFn('computeFilesEntryRowHeight'),
          extractFn('computeFilesNoteRowHeight'),
          extractFn('computeFilesMkdirRowHeight'),
          extractFn('canUploadInFilesDialog'),
          extractFn('isCurrentDirReady'),
        ].join('\n'),
      ),
    ),
  )

  // Fine-pointer desktop -> 28px single-line rows!
  assert.equal(helpers.computeFilesEntryRowHeight(false, true, 420), 28)
  assert.equal(helpers.computeFilesEntryRowHeight(false, true, 1280), 28)
  assert.equal(helpers.computeFilesNoteRowHeight(false, true), 28)

  // Coarse touch -> 56px entry rows, 44px note rows (preserves >=44px touch targets!)
  assert.equal(helpers.computeFilesEntryRowHeight(true, false, 390), 56)
  assert.equal(helpers.computeFilesEntryRowHeight(true, false, 820), 56)
  assert.equal(helpers.computeFilesNoteRowHeight(true, false), 44)

  // Inline mkdir row heights (normal vs error)
  assert.equal(helpers.computeFilesMkdirRowHeight(false, false), 32)
  assert.equal(helpers.computeFilesMkdirRowHeight(false, true), 52)
  assert.equal(helpers.computeFilesMkdirRowHeight(true, false), 48)
  assert.equal(helpers.computeFilesMkdirRowHeight(true, true), 68)

  // Verify FilesPanel ignores internal drag payload in OS upload drop overlay & guards IME isComposing
  assert.match(filesSrc, /if\s*\(\s*hasCorralFileDrag\(e\.dataTransfer\)\s*\)\s*return/, 'upload drag handlers must ignore corral file drag')
  assert.match(filesSrc, /e\.nativeEvent\.isComposing/, 'inline mkdir must guard Enter/Escape against IME isComposing')
  assert.match(filesSrc, /gitStatusByPath\?:\s*ReadonlyMap<string,\s*GitFileStatus>/, 'FilesPanel must accept gitStatusByPath prop')
}

// ============================================================================
// 4. DockImagePreview.tsx: raster zoom/pan/group & SVG /files/svg isolation
// ============================================================================
{
  const src = readSrc('../src/terminal/DockImagePreview.tsx')
  assert.doesNotMatch(src, /\/files\/view.*svg/i, 'DockImagePreview must never route SVG through /files/view')

  const patched = src
    .replace(
      /^import \{[^}]+\} from 'react'\r?\n/m,
      'const useCallback = (...a) => globalThis.__dipReact.useCallback(...a), useEffect = (...a) => globalThis.__dipReact.useEffect(...a), useRef = (...a) => globalThis.__dipReact.useRef(...a), useState = (...a) => globalThis.__dipReact.useState(...a);\n',
    )
    .replace(
      /^import \{[^}]+\} from 'lucide-react'\r?\n/m,
      'const ArrowLeft = () => null, ChevronLeft = () => null, ChevronRight = () => null, Download = () => null, FileCode2 = () => null, FolderOpen = () => null, Maximize2 = () => null, Minus = () => null, Plus = () => null, Quote = () => null, RotateCw = () => null;\n',
    )
    .replace(/^import \{[^}]+\} from '\.\.\/i18n'\r?\n/m, 'const getLang = () => "zh-CN", hasKey = () => false, t = (k) => k;\n')
    .replace(/^import \{[^}]+\} from '\.\.\/prefs'\r?\n/m, 'const isDark = () => false, usePrefs = () => {};\n')
    .replace(/^import \{[^}]+\} from '\.\/fileSize'\r?\n/m, 'const formatSize = (n) => `${n} B`;\n')
    .replace(/^import \{[^}]+\} from '\.\/filePreviewMeta'\r?\n/m, 'const isSvgPath = (p) => /\\.svg$/i.test(p);\n')
    .replace(
      /^import \{[^}]+\} from '\.\/pictureMeta'\r?\n/m,
      'const forgetPicture = () => {}, isLogPic = (p) => p.startsWith("logimg:"), lookAt = (...a) => globalThis.__dipLookAt(...a), pictureError = (e) => String(e), useDownload = () => (...a) => globalThis.__dipDownload(...a), useObjectURL = (b) => (b ? "blob:test/raster-1" : null);\n',
    )

  const out = transpile(patched, true)
  globalThis.React = React
  const { DockImagePreview } = await import(toDataUrl(out))

  const findAll = (node, pred, res = []) => {
    if (!node || typeof node !== 'object') return res
    if (Array.isArray(node)) {
      for (const item of node) findAll(item, pred, res)
      return res
    }
    if (React.isValidElement(node)) {
      if (pred(node)) res.push(node)
      findAll(node.props?.children, pred, res)
    }
    return res
  }

  function makeHooks() {
    const slots = []
    const effects = []
    let cursor = 0
    const same = (a, b) => a && b && a.length === b.length && a.every((v, i) => Object.is(v, b[i]))
    globalThis.__dipReact = {
      useState(init) {
        const i = cursor++
        if (!slots[i]) slots[i] = { value: typeof init === 'function' ? init() : init }
        return [
          slots[i].value,
          (next) => {
            slots[i].value = typeof next === 'function' ? next(slots[i].value) : next
          },
        ]
      },
      useRef(init) {
        const i = cursor++
        if (!slots[i]) slots[i] = { value: { current: init } }
        return slots[i].value
      },
      useCallback(fn) {
        return fn
      },
      useEffect(fn, deps) {
        const i = cursor++
        if (!slots[i] || !same(slots[i].deps, deps)) {
          slots[i] = { deps }
          effects.push(fn)
        }
      },
    }
    return {
      render(props) {
        cursor = 0
        const tree = DockImagePreview(props)
        while (effects.length) effects.shift()()
        return tree
      },
    }
  }

  // Test A: Raster image loads via lookAt, supports zoom in/out, insert, fullscreen, group nav
  {
    const lookCalls = []
    const inserted = []
    const fullscreened = []
    const went = []
    globalThis.__dipLookAt = async (sid, path) => {
      lookCalls.push({ sid, path })
      return new Blob(['png-bytes'], { type: 'image/png' })
    }
    globalThis.__dipDownload = () => {}

    const h = makeHooks()
    const props = {
      sid: 's1',
      path: '/home/dev/shot-1.png',
      size: 2048,
      group: ['/home/dev/shot-1.png', '/home/dev/shot-2.png'],
      onGo: (p) => went.push(p),
      onClose: () => {},
      onInsert: (p) => inserted.push(p),
      onFullscreen: (o) => fullscreened.push(o),
    }
    h.render(props)
    await new Promise((r) => setTimeout(r, 0))
    let tree = h.render(props)
    assert.equal(lookCalls.length, 1)
    const imgs = findAll(tree, (el) => el.type === 'img')
    assert.equal(imgs.length, 1)
    assert.equal(imgs[0].props.src, 'blob:test/raster-1')

    // Simulate image load (800x600)
    imgs[0].props.onLoad({ currentTarget: { naturalWidth: 800, naturalHeight: 600, clientWidth: 400, clientHeight: 300 } })
    tree = h.render(props)

    // Zoom in -> switches to explicit scaled layout dimensions
    const zoomInBtn = findAll(tree, (el) => el.type === 'button' && el.props['aria-label'] === '放大')[0]
    assert.ok(zoomInBtn)
    zoomInBtn.props.onClick()
    tree = h.render(props)
    const zoomedImg = findAll(tree, (el) => el.type === 'img')[0]
    assert.equal(zoomedImg.props.style?.width, 1000, '1.25x zoom of 800px image must set layout width=1000px')
    assert.equal(zoomedImg.props.style?.height, 750, '1.25x zoom of 600px image must set layout height=750px')

    // Quote, Next, Fullscreen actions
    const quoteBtn = findAll(tree, (el) => el.type === 'button' && String(el.props.title ?? '').includes('引用路径'))[0]
    quoteBtn.props.onClick()
    assert.deepEqual(inserted, ['/home/dev/shot-1.png'])

    const nextBtn = findAll(tree, (el) => el.type === 'button' && el.props['aria-label'] === 'picture.next')[0]
    nextBtn.props.onClick()
    assert.deepEqual(went, ['/home/dev/shot-2.png'])

    const fsBtn = findAll(tree, (el) => el.type === 'button' && el.props['aria-label'] === '全屏查看')[0]
    fsBtn.props.onClick()
    assert.equal(fullscreened.length, 1)
    assert.equal(fullscreened[0].path, '/home/dev/shot-1.png')
  }

  // Test B: SVG loads via /api/sessions/{id}/files/svg (never /files/view or blob:), supports zoom & Source toggle
  {
    let rasterLookCalled = false
    let sourceRequested = false
    globalThis.__dipLookAt = async () => {
      rasterLookCalled = true
      throw new Error('must not call raster lookAt for svg')
    }
    const h = makeHooks()
    const props = {
      sid: 's1',
      path: '/home/dev/arch.svg',
      size: 512,
      onClose: () => {},
      onViewSource: () => {
        sourceRequested = true
      },
    }
    let tree = h.render(props)
    await new Promise((r) => setTimeout(r, 0))
    tree = h.render(props)
    assert.equal(rasterLookCalled, false, 'SVG must not call raster lookAt')
    const imgs = findAll(tree, (el) => el.type === 'img')
    assert.equal(imgs.length, 1)
    assert.equal(imgs[0].props.src, '/api/sessions/s1/files/svg?path=%2Fhome%2Fdev%2Farch.svg')
    assert.equal(imgs[0].props.referrerPolicy, 'no-referrer')

    // Load 400x200 SVG, zoom in 1.25x -> layout width 500px, height 250px (crisp vector scaling!)
    imgs[0].props.onLoad({ currentTarget: { naturalWidth: 400, naturalHeight: 200, clientWidth: 400, clientHeight: 200 } })
    tree = h.render(props)
    const zoomInBtn = findAll(tree, (el) => el.type === 'button' && el.props['aria-label'] === '放大')[0]
    zoomInBtn.props.onClick()
    tree = h.render(props)
    const zoomedSvg = findAll(tree, (el) => el.type === 'img')[0]
    assert.equal(zoomedSvg.props.style?.width, 500)
    assert.equal(zoomedSvg.props.style?.height, 250)

    const srcBtn = findAll(tree, (el) => el.type === 'button' && el.props.title === 'preview.source')[0]
    assert.ok(srcBtn, 'SVG dock preview must offer Source toggle')
    srcBtn.props.onClick()
    assert.equal(sourceRequested, true)
  }
}

// ============================================================================
// 5. worktreeCache.ts: 0-session cold host fallback to /api/hosts/{id}/git/worktrees
// ============================================================================
{
  const wtLogicSrc = readSrc('../src/terminal/worktreeLogic.ts')
  const wtLogicUrl = toDataUrl(transpile(wtLogicSrc))
  const wtCacheSrc = readSrc('../src/terminal/worktreeCache.ts')
    .replace(
      /^import \{[^}]+\} from '\.\.\/api'\r?\n/m,
      'class ApiError extends Error { constructor(s, c, m) { super(m); this.status = s; this.code = c; } }\nconst api = (...a) => globalThis.__wtApi(...a);\n',
    )
    .replace(/'\.\/worktreeLogic'/g, `'${wtLogicUrl}'`)

  const apiCalls = []
  globalThis.__wtApi = async (method, url) => {
    apiCalls.push({ method, url })
    return { repo: true, main_path: '/home/dev/repo', worktrees: [{ path: '/home/dev/repo', main: true, branch: 'main' }] }
  }
  const wtCache = await import(toDataUrl(transpile(wtCacheSrc)))

  // Cold host (no sessionId) -> /api/hosts/{hostId}/git/worktrees
  await wtCache.fetchHostWorktrees(undefined, 42, '/home/dev/repo', { force: true })
  assert.equal(apiCalls[0].url, '/api/hosts/42/git/worktrees?dir=%2Fhome%2Fdev%2Frepo')

  // Warm session -> /api/sessions/{sessionId}/git/worktrees
  await wtCache.fetchHostWorktrees('sess-9', 42, '/home/dev/repo', { force: true })
  assert.equal(apiCalls[1].url, '/api/sessions/sess-9/git/worktrees?dir=%2Fhome%2Fdev%2Frepo')
}

// ============================================================================
// 6. Bundle code-splitting & DockSink contract checks
// ============================================================================
{
  const newAgentSrc = readSrc('../src/terminal/newAgent.tsx')
  assert.doesNotMatch(newAgentSrc, /^import \{ RemoteDirPickerDialog \}/m, 'newAgent.tsx must lazy-load RemoteDirPickerDialog')
  assert.doesNotMatch(newAgentSrc, /^import \{ WorktreePickerDialog \}/m, 'newAgent.tsx must lazy-load WorktreePickerDialog')
  assert.match(newAgentSrc, /lazyRetry\(\(\) =>\s*import\('\.\/RemoteDirPickerDialog'\)/, 'newAgent.tsx must use lazyRetry for RemoteDirPickerDialog')
  assert.match(newAgentSrc, /lazyRetry\(\(\) =>\s*import\('\.\/WorktreePickerDialog'\)/, 'newAgent.tsx must use lazyRetry for WorktreePickerDialog')

  const dockSrc = readSrc('../src/terminal/dock.tsx')
  assert.match(dockSrc, /opts\?:\s*\{\s*group\?:\s*string\[\]\s*\}/, 'DockSink.file must accept optional opts.group')
  assert.match(dockSrc, /<DockImagePreview/, 'DockFiles must render DockImagePreview for raster/SVG images')
  assert.match(dockSrc, /lazyRetry\(\(\) => import\('\.\/picture'\)/, 'dock.tsx must lazy-load PictureDialog lightbox')
  assert.match(dockSrc, /rel\.replace\(\/\^\\\/\+\/, ''\)\.replace\(\/\\\/\+\$\/, ''\)/, 'P2-12: joinGitRoot must strip trailing slashes from untracked directories')
  assert.match(dockSrc, /<FilesBrowser[\s\S]*?hostId=\{hostId\}/, 'P2-10: DockFiles must pass hostId to FilesBrowser for cross-session same-host drag')
  assert.match(dockSrc, /initialRaw=\{Boolean\(view\.file\.asSource\)\}/, 'P1-5c: DockFiles must pass initialRaw when toggling SVG to source view')

  const filesDialogSrc = readSrc('../src/terminal/FilesDialog.tsx')
  assert.match(filesDialogSrc, /flatRows\.findIndex\(\(r\) => r\.kind === 'mkdir'\)[\s\S]*?scrollRowIntoView\(idx, 'nearest'\)/, 'P2-9: virtualized inline mkdir row must scroll into view')

  const textPreviewSrc = readSrc('../src/terminal/textPreview.tsx')
  assert.match(textPreviewSrc, /initialRaw\s*=\s*false/, 'P1-5c: TextPreview must support initialRaw prop')
  assert.match(textPreviewSrc, /const defaultSource = Boolean\(initialRaw\) \|\| at !== undefined \|\| isHtml/, 'P1-5c: initialRaw must open SVG/Markdown directly in source mode')
}

console.log('files desktop tree & dock preview tests: ok')
