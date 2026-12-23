// Step 6 performance bundle-split regression test:
// 1. PanelWindow dynamically loads PaneTerminal without static @xterm/* import:
//    - while loading, stays on ANSI screen polling (never blank deadlock)
//    - on chunk load error (offline / 404), flips ptyFailed = true and stays
//      interactive on ANSI polling; resets failed promise for later retry
//    - on chunk load success, smoothly switches to PaneTerminal and caches it
//      for synchronous zero-flash subsequent renders
// 2. i18n secondary locale (`en`) async injection:
//    - sync English boot/auth/error essentials work immediately, missing keys
//      fall back cleanly to zh
//    - monotonic langLoadSeq guards rapid en -> zh-CN and en -> zh-CN -> en
//      switches against stale/duplicate listener notifications
//    - offline fetch failure retains sync fallback and recovers on online/retry
// 3. Isolated production Vite build (temp outDir, never touches web/dist):
//    - verifies @xterm/* & xterm.css are absent from index-*.js / index-*.css
//    - verifies i18n-en-*.js and lazy route chunks exist independently
//    - prints exact raw & Brotli size comparison against pre-Step-6 baseline
import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { readdirSync, readFileSync, rmSync, statSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import React from 'react'
import ts from 'typescript-api'

const webDir = fileURLToPath(new URL('..', import.meta.url))
const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

function transpile(src, jsx = false) {
  return ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(jsx ? { jsx: ts.JsxEmit.React } : {}),
    },
  }).outputText
}

function toDataUrl(js) {
  return `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`
}

function findAll(node, pred, acc = []) {
  if (!node || typeof node !== 'object') return acc
  if (Array.isArray(node)) {
    for (const item of node) findAll(item, pred, acc)
    return acc
  }
  if (pred(node)) acc.push(node)
  if (node.props?.children) findAll(node.props.children, pred, acc)
  return acc
}

async function flushMicrotasks(rounds = 6) {
  for (let i = 0; i < rounds; i++) {
    await Promise.resolve()
  }
}

// ============================================================================
// 1. PanelWindow dynamic PaneTerminal loading & lossless fallback
// ============================================================================
{
  const panelSrc = readSrc('../src/terminal/PanelWindow.tsx')
  assert.doesNotMatch(
    panelSrc,
    /^import\s+\{[^}]*\bPaneTerminal\b[^}]*\}\s+from\s+['"]\.\/PaneTerminal['"]/m,
    'PanelWindow.tsx must not statically value-import PaneTerminal',
  )
  assert.match(
    panelSrc,
    /import\s+type\s+\{[^}]*\bPaneTerminal\b[^}]*\}\s+from\s+['"]\.\/PaneTerminal['"]/,
    'PanelWindow.tsx should use import type for PaneTerminal',
  )

  const paneTermSrc = readSrc('../src/terminal/PaneTerminal.tsx')
  const termPageSrc = readSrc('../src/pages/Terminal.tsx')
  const mainSrc = readSrc('../src/main.tsx')
  assert.ok(!mainSrc.includes("@xterm/xterm/css/xterm.css"), 'main.tsx must not statically import xterm.css')
  assert.ok(paneTermSrc.includes("@xterm/xterm/css/xterm.css"), 'PaneTerminal.tsx must import xterm.css')
  assert.ok(termPageSrc.includes("@xterm/xterm/css/xterm.css"), 'Terminal.tsx must import xterm.css')

  // Transpile PanelWindow.tsx into a runnable ESM module with controlled stubs.
  const stubbedPanelSrc = panelSrc
    .replace(
      /^import \{[^}]+\} from 'react'\r?\n/m,
      'const React = { createElement: (...a) => globalThis.__pwReact.createElement(...a), Fragment: globalThis.__pwReact.Fragment };\n' +
        'const Fragment = React.Fragment;\n' +
        'const useCallback = (...a) => globalThis.__pwReact.useCallback(...a);\n' +
        'const useEffect = (...a) => globalThis.__pwReact.useEffect(...a);\n' +
        'const useId = (...a) => globalThis.__pwReact.useId(...a);\n' +
        'const useLayoutEffect = (...a) => globalThis.__pwReact.useLayoutEffect(...a);\n' +
        'const useMemo = (...a) => globalThis.__pwReact.useMemo(...a);\n' +
        'const useRef = (...a) => globalThis.__pwReact.useRef(...a);\n' +
        'const useState = (...a) => globalThis.__pwReact.useState(...a);\n',
    )
    .replace(/^import \{ useWhenGone \} from '\.\.\/shown'\r?\n/m, 'const useWhenGone = () => ({ back() {}, gone() {} });\n')
    .replace(/^import \{ shouldIgnorePanelPollError \} from '\.\/busyCode'\r?\n/m, 'const shouldIgnorePanelPollError = () => false;\n')
    .replace(/^import \{[^}]+\} from '\.\.\/api'\r?\n/m, 'class ApiError extends Error { constructor(s, c, m) { super(m); this.status = s; this.code = c; } }\nconst errorText = (e) => String(e);\nconst api = (...args) => globalThis.__pwApi(...args);\n')
    .replace(/^import \{[^}]+\} from '\.\.\/i18n'\r?\n/m, 'const t = (k) => k;\n')
    .replace(/^import \{ isCoarse \} from '\.\.\/components\/ui'\r?\n/m, 'const isCoarse = () => false;\n')
    .replace(/^import \{ AppLink \} from '\.\.\/components\/AppLink'\r?\n/m, 'const AppLink = (p) => React.createElement("a", p);\n')
    .replace(/^import \{[^}]+\} from '\.\/ansi'\r?\n/m, 'const ansiLines = (txt) => (txt || "").split("\\n").map((line) => [{ text: line }]);\nconst trimAnsiLines = (ls) => ls;\nconst uniformAnsiBg = () => undefined;\n')
    .replace(/^import \{[^}]+\} from '\.\/noticeDialog'\r?\n/m, 'const readNoticeDialog = () => null;\n')
    .replace(/^import type \{[^}]+\} from '\.\/PaneTerminal'\r?\n/m, '')
    .replace(/^import \{[^}]+\} from '\.\/panelSteady'\r?\n/m, 'const rememberPanelScreen = () => {};\nconst sendPanelKeySteadily = async ({ send, digest }) => send({ digest });\n')
    .replace(/^import \{[^}]+\} from '\.\/panelTouchKeys'\r?\n/m, 'const TOUCH_KEYS = [{ id: "enter", label: "Enter" }];\nconst PanelTouchKeys = (p) => React.createElement("PanelTouchKeysStub", p);\n')
    .replace(/^import \{ claimPaneTerminal \} from '\.\/termViewKeep'\r?\n/m, 'const claimPaneTerminal = () => {};\n')
    .replace(/^import type \{ ScreenBlocker \} from '\.\/liveTerminalPolicy'\r?\n/m, '')

  // Minimal synchronous React hooks harness supporting state, refs, and effects.
  function createHarness() {
    let cursor = 0
    const states = []
    const refs = []
    const effects = []
    const pendingEffects = []
    const hooks = {
      createElement: React.createElement,
      Fragment: React.Fragment,
      useState(init) {
        const idx = cursor++
        if (!(idx in states)) states[idx] = typeof init === 'function' ? init() : init
        const set = (next) => {
          states[idx] = typeof next === 'function' ? next(states[idx]) : next
        }
        return [states[idx], set]
      },
      useRef(init) {
        const idx = cursor++
        if (!(idx in refs)) refs[idx] = { current: init }
        return refs[idx]
      },
      useCallback: (fn) => fn,
      useMemo: (fn) => fn(),
      useId: () => 'pw-id',
      useLayoutEffect: () => {},
      useEffect(fn, deps) {
        const idx = cursor++
        const prev = effects[idx]
        const changed = !prev || !deps || !prev.deps || deps.length !== prev.deps.length || deps.some((d, i) => !Object.is(d, prev.deps[i]))
        if (changed) {
          pendingEffects.push({ idx, fn, deps })
        }
      },
    }
    return {
      hooks,
      render(fn, props) {
        cursor = 0
        pendingEffects.length = 0
        const tree = fn(props)
        const toRun = pendingEffects.splice(0)
        for (const eff of toRun) {
          effects[eff.idx]?.cleanup?.()
          const cleanup = eff.fn()
          effects[eff.idx] = { deps: eff.deps, cleanup: typeof cleanup === 'function' ? cleanup : undefined }
        }
        return tree
      },
      cleanup() {
        for (const e of effects) e?.cleanup?.()
      },
    }
  }

  let pollCalls = 0
  globalThis.__pwApi = async (_method, path) => {
    if (path.endsWith('/panel-screen')) {
      pollCalls++
      return { text: 'ANSI fallback screen output', digest: 'dig-1', look: 'dig-1' }
    }
    return { text: 'ANSI fallback screen output', digest: 'dig-1', look: 'dig-1' }
  }
  const origDoc = globalThis.document
  globalThis.document = { hidden: false, addEventListener() {}, removeEventListener() {} }

  const harness = createHarness()
  globalThis.__pwReact = harness.hooks
  const panelMod = await import(toDataUrl(transpile(stubbedPanelSrc, true)))
  const { PanelWindow, preloadPaneTerminal, getLoadedPaneTerminal, __setPaneTerminalLoaderForTest } = panelMod

  const baseProps = {
    sid: 's-1',
    agent: 'claude',
    active: true,
    press: () => ({ pane: '%1' }),
    onSettled: () => {},
    toast: () => {},
    live: { canNotice: false },
    allowPty: true,
  }

  // 1a. Chunk still pending -> must render ANSI fallback view & poll screen, NEVER blank.
  let resolveSlow
  __setPaneTerminalLoaderForTest(
    () => new Promise((r) => { resolveSlow = r }),
    true,
  )
  const pendingTree = harness.render(PanelWindow, baseProps)
  const panelWinPending = findAll(pendingTree, (el) => el.props?.className?.includes('convo-panelwin'))
  assert.ok(panelWinPending.length > 0, 'while PaneTerminal chunk is loading, PanelWindow must render ANSI fallback view instead of blank')
  assert.ok(pollCalls >= 1, 'while PaneTerminal chunk is loading, PanelWindow must keep ANSI screen polling active')

  // 1b. Chunk load fails (offline / 404) -> automatically falls back (ptyFailed = true) & stays interactive.
  harness.cleanup()
  const hFail = createHarness()
  globalThis.__pwReact = hFail.hooks
  pollCalls = 0
  let failAttempts = 0
  __setPaneTerminalLoaderForTest(
    async () => {
      failAttempts++
      throw new Error('Failed to fetch dynamically imported module: PaneTerminal.js')
    },
    true,
  )
  hFail.render(PanelWindow, baseProps)
  await flushMicrotasks()
  assert.equal(failAttempts, 1, 'PanelWindow triggers dynamic import of PaneTerminal')
  assert.equal(getLoadedPaneTerminal(), null, 'failed import leaves cache empty')
  // Re-render after rejection sets ptyFailed = true: still renders ANSI fallback, does not retry infinitely on same pane.
  const failedTree = hFail.render(PanelWindow, baseProps)
  await flushMicrotasks()
  assert.equal(failAttempts, 1, 'failed chunk sets ptyFailed=true and stops retrying in a tight loop')
  assert.ok(
    findAll(failedTree, (el) => el.props?.className?.includes('convo-panelwin')).length > 0,
    'after PaneTerminal chunk fails, PanelWindow renders full ANSI fallback screen',
  )
  assert.ok(pollCalls >= 1, 'after PaneTerminal chunk fails, ANSI polling remains active')

  // Verify failed loader promise was cleared so a later retry (e.g., network restored) succeeds!
  const StubPaneTerminal = (props) => React.createElement('StubPaneTerminal', props)
  let okAttempts = 0
  __setPaneTerminalLoaderForTest(
    async () => {
      okAttempts++
      return { PaneTerminal: StubPaneTerminal }
    },
    false, // keep cache/loading state from previous failure to prove failed promise was cleared
  )
  const retried = await preloadPaneTerminal()
  assert.equal(retried, StubPaneTerminal, 'preloadPaneTerminal retries cleanly after an earlier offline rejection')
  assert.equal(okAttempts, 1)
  hFail.cleanup()

  // 1c. Chunk loads asynchronously -> smoothly transitions to PaneTerminal & caches for sync subsequent render.
  const hOk = createHarness()
  globalThis.__pwReact = hOk.hooks
  __setPaneTerminalLoaderForTest(
    () => Promise.resolve({ PaneTerminal: StubPaneTerminal }),
    true,
  )
  const beforeLoadTree = hOk.render(PanelWindow, baseProps)
  assert.ok(
    findAll(beforeLoadTree, (el) => el.props?.className?.includes('convo-panelwin')).length > 0,
    'initial render before chunk resolves displays ANSI view',
  )
  await flushMicrotasks()
  const afterLoadTree = hOk.render(PanelWindow, baseProps)
  const ptyEls = findAll(afterLoadTree, (el) => el.type === StubPaneTerminal)
  assert.equal(ptyEls.length, 1, 'once PaneTerminal chunk resolves, PanelWindow renders PaneTerminal')
  assert.equal(ptyEls[0].props.pane, '%1')
  assert.equal(getLoadedPaneTerminal(), StubPaneTerminal)

  // Subsequent fresh mount renders PaneTerminal synchronously on render #1 (0 flash)!
  const hCached = createHarness()
  globalThis.__pwReact = hCached.hooks
  const cachedTree = hCached.render(PanelWindow, baseProps)
  assert.equal(
    findAll(cachedTree, (el) => el.type === StubPaneTerminal).length,
    1,
    'cached PaneTerminal renders synchronously with zero flash on subsequent opens',
  )
  hOk.cleanup()
  hCached.cleanup()
  resolveSlow?.({ PaneTerminal: StubPaneTerminal })
  globalThis.document = origDoc
  delete globalThis.__pwReact
  delete globalThis.__pwApi
  console.log('PASS 1: PanelWindow dynamic PaneTerminal loading, offline fallback, and cache')
}

// ============================================================================
// 2. i18n secondary locale (`en`) async injection, langLoadSeq race guard,
//    offline fallback & retry recovery
// ============================================================================
{
  const storage = new Map([['corral.lang', 'zh-CN']])
  const winListeners = new Map()
  const origLocalStorage = globalThis.localStorage
  const origNavigator = globalThis.navigator
  const origWindow = globalThis.window
  const origDocument = globalThis.document

  globalThis.localStorage = {
    getItem: (k) => storage.get(k) ?? null,
    setItem: (k, v) => storage.set(k, String(v)),
    removeItem: (k) => storage.delete(k),
  }
  Object.defineProperty(globalThis, 'navigator', {
    value: { language: 'zh-CN' },
    configurable: true,
  })
  globalThis.document = { documentElement: { lang: 'zh-CN' } }
  globalThis.window = {
    addEventListener(type, fn) {
      if (!winListeners.has(type)) winListeners.set(type, new Set())
      winListeners.get(type).add(fn)
    },
    removeEventListener(type, fn) {
      winListeners.get(type)?.delete(fn)
    },
    dispatchEvent(evt) {
      for (const fn of winListeners.get(evt.type) ?? []) fn(evt)
    },
  }

  const i18nMod = await import(toDataUrl(transpile(readSrc('../src/i18n.ts'))))
  const { t, setLang, getLang, subscribeLang, isLangLoaded, __setEnLoaderForTest } = i18nMod

  // Confirm raw disk source (Node test mode) still loads complete en synchronously.
  setLang('en')
  assert.equal(isLangLoaded('en'), true)
  assert.equal(t('settings.title'), 'Settings')
  setLang('zh-CN')

  const syncEnSubset = {
    'app.name': 'Corral',
    'boot.unreachableTitle': 'Cannot reach server',
    'common.retry': 'Retry',
    'error.network': 'Cannot reach server. Check your connection and try again.',
    'nav.hosts': 'Hosts',
  }

  // 2a & 2b: Out-of-order en -> zh-CN race guard (stale en completion must NOT disrupt zh-CN).
  let resolveFirst
  let loadCalls = 0
  __setEnLoaderForTest(
    () => {
      loadCalls++
      return new Promise((r) => { resolveFirst = r })
    },
    syncEnSubset,
  )

  let notifications = 0
  const unsub = subscribeLang(() => notifications++)

  setLang('en')
  assert.equal(loadCalls, 1)
  assert.equal(notifications, 1, 'synchronous switch to en notifies once')
  assert.equal(t('error.network'), syncEnSubset['error.network'], 'sync English boot/error essential renders immediately')
  assert.equal(t('settings.title'), '设置', 'unloaded key falls back cleanly to zh before async chunk resolves')

  // Rapidly switch back to zh-CN before chunk #1 arrives.
  setLang('zh-CN')
  assert.equal(notifications, 2, 'synchronous switch back to zh-CN notifies once')
  assert.equal(getLang(), 'zh-CN')

  // Now stale chunk #1 arrives while active language is zh-CN!
  resolveFirst({ default: { 'settings.title': 'Settings', 'hosts.title': 'Hosts' } })
  await flushMicrotasks()
  assert.equal(getLang(), 'zh-CN', 'stale en load completion must not change active language')
  assert.equal(notifications, 2, 'stale en load completion must not fire spurious listener notification while on zh-CN')
  assert.equal(t('nav.hosts'), '主机')

  // 2c: Rapid en -> zh-CN -> en while single chunk is in flight -> exactly ONE async refresh notification.
  let resolveSecond
  let callsSecond = 0
  __setEnLoaderForTest(
    () => {
      callsSecond++
      return new Promise((r) => { resolveSecond = r })
    },
    syncEnSubset,
  )
  notifications = 0
  setLang('en')
  setLang('zh-CN')
  setLang('en')
  assert.equal(callsSecond, 1, 'in-flight en load is deduplicated across rapid toggles')
  assert.equal(notifications, 3, 'three synchronous toggles fire three immediate updates')

  resolveSecond({ default: { 'settings.title': 'Settings', 'hosts.title': 'Hosts' } })
  await flushMicrotasks()
  assert.equal(notifications, 4, 'only the latest seq triggers async refresh (no duplicate from superseded seq)')
  assert.equal(isLangLoaded('en'), true)
  assert.equal(t('settings.title'), 'Settings')

  // 2d: Offline fetch failure retains sync English essentials + zh fallback, and recovers on online retry.
  setLang('zh-CN')
  let offlineAttempts = 0
  __setEnLoaderForTest(
    async () => {
      offlineAttempts++
      if (offlineAttempts === 1) throw new Error('offline')
      return { default: { 'settings.title': 'Settings' } }
    },
    syncEnSubset,
  )
  notifications = 0
  setLang('en')
  await flushMicrotasks()
  assert.equal(offlineAttempts, 1)
  assert.equal(notifications, 1, 'failed chunk fetch must not fire extra refresh')
  assert.equal(isLangLoaded('en'), false, 'en remains unloaded after offline failure so retry is allowed')
  assert.equal(t('boot.unreachableTitle'), 'Cannot reach server', 'sync English essential still works offline')
  assert.equal(t('settings.title'), '设置', 'non-essential key falls back to zh offline')

  // Simulate network restored (`online` event): retries automatically and upgrades to full English!
  globalThis.window.dispatchEvent({ type: 'online' })
  await flushMicrotasks()
  assert.equal(offlineAttempts, 2, 'online event triggers automatic retry of failed en chunk')
  assert.equal(isLangLoaded('en'), true)
  assert.equal(notifications, 2, 'recovery notifies subscribers to re-render with full English')
  assert.equal(t('settings.title'), 'Settings')

  unsub()
  __setEnLoaderForTest(null)
  globalThis.localStorage = origLocalStorage
  if (origNavigator !== undefined) {
    Object.defineProperty(globalThis, 'navigator', { value: origNavigator, configurable: true })
  }
  globalThis.window = origWindow
  globalThis.document = origDocument
  console.log('PASS 2: i18n async en injection, langLoadSeq race guard, offline fallback & retry')
}

// ============================================================================
// 3. Isolated production Vite build & bundle-split verification
// ============================================================================
{
  const outDir = `/home/ihainan/tmp/corral-devtools/step6-build-verify-${process.pid}`
  const viteBin = join(webDir, 'node_modules/.bin/vite')
  try {
    const res = spawnSync(viteBin, ['build', '--outDir', outDir], {
      cwd: webDir,
      env: { ...process.env, NODE_OPTIONS: '--max-old-space-size=2048' },
      encoding: 'utf8',
    })
    if (res.status !== 0) {
      console.error(res.stdout)
      console.error(res.stderr)
      assert.fail(`isolated vite build failed with exit code ${res.status}`)
    }

    const assetsDir = join(outDir, 'assets')
    const assetFiles = readdirSync(assetsDir)
    const indexJsName = assetFiles.find((f) => /^index-[A-Za-z0-9_-]+\.js$/.test(f))
    const indexCssName = assetFiles.find((f) => /^index-[A-Za-z0-9_-]+\.css$/.test(f))
    const i18nEnJsName = assetFiles.find((f) => /^i18n-en-[A-Za-z0-9_-]+\.js$/.test(f))
    assert.ok(indexJsName, 'expected entry assets/index-*.js')
    assert.ok(indexCssName, 'expected entry assets/index-*.css')
    assert.ok(i18nEnJsName, `expected dedicated assets/i18n-en-*.js chunk (found: ${assetFiles.filter((f) => f.includes('i18n')).join(', ')})`)

    const indexJs = readFileSync(join(assetsDir, indexJsName), 'utf8')
    const indexCss = readFileSync(join(assetsDir, indexCssName), 'utf8')
    const i18nEnJs = readFileSync(join(assetsDir, i18nEnJsName), 'utf8')

    // ① @xterm/* and xterm.css completely out of main entry bundle.
    for (const marker of ['xterm-accessibility-tree', 'xterm-char-measure-element', 'xterm-decoration-overview-ruler', 'Unicode11Addon', 'WebglAddon']) {
      assert.equal(indexJs.includes(marker), false, `entry ${indexJsName} must NOT contain @xterm marker "${marker}"`)
    }
    assert.equal(indexCss.includes('.xterm-helpers'), false, `entry ${indexCssName} must NOT contain .xterm-helpers`)
    assert.equal(indexCss.includes('.xterm-screen'), false, `entry ${indexCssName} must NOT contain .xterm-screen`)

    const asyncCssFiles = assetFiles.filter((f) => f.endsWith('.css') && f !== indexCssName)
    assert.ok(asyncCssFiles.length >= 1, 'expected xterm.css in a separate async CSS chunk')
    const asyncCssCombined = asyncCssFiles.map((f) => readFileSync(join(assetsDir, f), 'utf8')).join('\n')
    assert.ok(asyncCssCombined.includes('.xterm-helpers'), 'async terminal CSS chunk must contain .xterm-helpers')
    assert.ok(asyncCssCombined.includes('.xterm-screen'), 'async terminal CSS chunk must contain .xterm-screen')

    // ② Full English dictionary split into i18n-en-*.js, while sync essentials stay inline in index-*.js.
    assert.ok(
      i18nEnJs.includes('Helper daemon (corrald) is running for faster updates'),
      `${i18nEnJsName} must contain bulk English dictionary strings`,
    )
    assert.equal(
      indexJs.includes('Helper daemon (corrald) is running for faster updates'),
      false,
      `entry ${indexJsName} must NOT inline bulk non-essential English dictionary strings`,
    )
    assert.ok(
      indexJs.includes('Cannot reach server') || indexJs.includes('Unable to reach') || indexJs.includes('Reconnecting'),
      `entry ${indexJsName} must retain sync English boot/error essentials`,
    )

    // Lazy route chunks emitted independently.
    const requiredChunks = ['Admin', 'Settings', 'Subscriptions', 'Keys', 'Hosts', 'HostEdit', 'HostDiagnostics', 'TwoStep', 'Auth', 'Terminal', 'PaneTerminal', 'Recordings']
    for (const prefix of requiredChunks) {
      const rx = new RegExp(`^${prefix}-[A-Za-z0-9_-]+\\.js$`)
      assert.ok(assetFiles.some((f) => rx.test(f)), `expected independent lazy route chunk ${prefix}-*.js`)
    }

    // ③ Exact size comparison against pre-Step-6 baseline.
    const toKiB = (bytes) => (bytes / 1024).toFixed(2)
    const sizeOf = (p) => statSync(p).size
    const indexJsRaw = sizeOf(join(assetsDir, indexJsName))
    const indexJsBr = sizeOf(join(assetsDir, indexJsName + '.br'))
    const indexCssRaw = sizeOf(join(assetsDir, indexCssName))
    const indexCssBr = sizeOf(join(assetsDir, indexCssName + '.br'))
    const i18nEnRaw = sizeOf(join(assetsDir, i18nEnJsName))
    const i18nEnBr = sizeOf(join(assetsDir, i18nEnJsName + '.br'))

    let totalJsRaw = 0
    let totalJsBr = 0
    let totalCssRaw = 0
    let totalCssBr = 0
    for (const f of assetFiles) {
      if (f.endsWith('.js')) {
        totalJsRaw += sizeOf(join(assetsDir, f))
        totalJsBr += assetFiles.includes(f + '.br') ? sizeOf(join(assetsDir, f + '.br')) : sizeOf(join(assetsDir, f))
      } else if (f.endsWith('.css')) {
        totalCssRaw += sizeOf(join(assetsDir, f))
        totalCssBr += assetFiles.includes(f + '.br') ? sizeOf(join(assetsDir, f + '.br')) : sizeOf(join(assetsDir, f))
      }
    }

    const BASE_JS_RAW_KIB = 4123.24
    const BASE_JS_BR_KIB = 883.90
    const BASE_CSS_RAW_KIB = 679.00
    const BASE_CSS_BR_KIB = 88.51

    const savedJsRawKiB = BASE_JS_RAW_KIB - indexJsRaw / 1024
    const savedJsBrKiB = BASE_JS_BR_KIB - indexJsBr / 1024
    assert.ok(savedJsRawKiB > 1000, `expected > 1000 KiB raw reduction in index-*.js, got ${savedJsRawKiB.toFixed(2)} KiB`)
    assert.ok(savedJsBrKiB > 180, `expected > 180 KiB Brotli reduction in index-*.js, got ${savedJsBrKiB.toFixed(2)} KiB`)

    console.log('PASS 3: Isolated production Vite build & bundle-split verification')
    console.log('--- Bundle Size Report (Step 6) ---')
    console.log(
      `index.js : ${toKiB(indexJsRaw)} KiB raw (baseline ${BASE_JS_RAW_KIB} KiB, delta -${savedJsRawKiB.toFixed(2)} KiB / -${((savedJsRawKiB / BASE_JS_RAW_KIB) * 100).toFixed(1)}%) | ` +
        `${toKiB(indexJsBr)} KiB br (baseline ${BASE_JS_BR_KIB} KiB, delta -${savedJsBrKiB.toFixed(2)} KiB / -${((savedJsBrKiB / BASE_JS_BR_KIB) * 100).toFixed(1)}%)`,
    )
    console.log(
      `index.css: ${toKiB(indexCssRaw)} KiB raw (baseline ${BASE_CSS_RAW_KIB} KiB, delta ${(indexCssRaw / 1024 - BASE_CSS_RAW_KIB).toFixed(2)} KiB) | ` +
        `${toKiB(indexCssBr)} KiB br (baseline ${BASE_CSS_BR_KIB} KiB, delta ${(indexCssBr / 1024 - BASE_CSS_BR_KIB).toFixed(2)} KiB)`,
    )
    console.log(`i18n-en  : ${toKiB(i18nEnRaw)} KiB raw | ${toKiB(i18nEnBr)} KiB br (${i18nEnJsName})`)
    console.log(`async css: ${asyncCssFiles.map((f) => `${f} (${toKiB(sizeOf(join(assetsDir, f)))} KiB raw / ${toKiB(sizeOf(join(assetsDir, f + '.br')))} KiB br)`).join(', ')}`)
    console.log(`total JS : ${toKiB(totalJsRaw)} KiB raw | ${toKiB(totalJsBr)} KiB br`)
    console.log(`total CSS: ${toKiB(totalCssRaw)} KiB raw | ${toKiB(totalCssBr)} KiB br`)
  } finally {
    rmSync(outDir, { recursive: true, force: true })
  }
}

console.log('test-perf-step6: ALL PASSED')
