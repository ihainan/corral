import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

const readRel = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

const rawPrefsSrc = readRel('../src/prefs.ts')
const rawChatSendSrc = readRel('../src/terminal/chatSend.ts')
const rawUiSrc = readRel('../src/components/ui.tsx')
const indexHtml = readRel('../index.html')
const appCss = readRel('../src/styles/app.css')
const terminalCss = readRel('../src/styles/terminal.css')
const agentsChatSrc = readRel('../src/pages/AgentsChat.tsx')
const terminalTabsSrc = readRel('../src/pages/TerminalTabs.tsx')
const recordingsSrc = readRel('../src/pages/Recordings.tsx')
const convoSrc = readRel('../src/terminal/Conversation.tsx')

function transpilePrefs() {
  const src = rawPrefsSrc
    .replace(/^import .* from 'react'\r?\n/m, 'const { useSyncExternalStore } = globalThis.__sbDeps;\n')
    .replace(/^import .* from '\.\/api'\r?\n/m, 'const { api, authGen, unauthorized } = globalThis.__sbDeps;\n')
    .replace(/^import .* from '\.\/leaveGuard'\r?\n/m, 'const { reloadPage } = globalThis.__sbDeps;\n')
    .replace(/^import .* from '\.\/terminal\/themes'\r?\n/m, 'const { resolveScheme } = globalThis.__sbDeps;\n')
    .replace(/^import .* from '\.\/terminal\/macro'\r?\n/m, 'const { controlChars } = globalThis.__sbDeps;\n')
    .replace(/^import .* from '\.\/terminal\/layout'\r?\n/m, 'const { sanitizeLayout } = globalThis.__sbDeps;\n')
  return ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
}

function transpileChatSend() {
  const src = rawChatSendSrc.replace(/^import type .* from '\.\.\/api'\r?\n/m, '')
  return ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
}

function transpileUi() {
  const src = rawUiSrc
    .replace(/^import \{[^}]+\} from 'react'\r?\n/m, 'const { cloneElement, createContext, isValidElement, useCallback, useContext, useEffect, useId, useLayoutEffect, useRef, useState } = globalThis.__sbReact;\n')
    .replace(/^import \{ createPortal \} from 'react-dom'\r?\n/m, 'const createPortal = (node) => node;\n')
    .replace(/^import \{[^}]+\} from 'lucide-react'\r?\n/m, 'const Check = () => null, CircleAlert = () => null, CircleCheck = () => null, CircleHelp = () => null, Copy = () => null, Info = () => null, TriangleAlert = () => null, X = () => null;\n')
    .replace(/^import \{ errorText \} from '\.\.\/api'\r?\n/m, 'const errorText = (e) => String(e);\n')
    .replace(/^import \{ t \} from '\.\.\/i18n'\r?\n/m, 'const t = (k) => k;\n')
    .replace(/^import \{ isPlainPrimaryClick \} from '\.\.\/linkPolicy'\r?\n/m, 'const isPlainPrimaryClick = () => true;\n')
    .replace(/^import \{ refreshChromeColor \} from '\.\.\/prefs'\r?\n/m, 'const { refreshChromeColor } = globalThis.__sbPrefs;\n')
    .replace(/^import \{ AppLink \} from '\.\/AppLink'\r?\n/m, 'const AppLink = () => null;\n')
  return ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      jsx: ts.JsxEmit.React,
    },
  }).outputText
}

const prefsJs = transpilePrefs()
const chatSendJs = transpileChatSend()
const uiJs = transpileUi()
let seq = 0

async function createEnv(opts = {}) {
  const store = new Map(Object.entries(opts.storage ?? {}))
  const attrs = new Map()
  const cssVars = new Map()
  const classes = new Set()
  const docListeners = new Map()
  const winListeners = new Map()
  const mediaListeners = new Set()
  let rafId = 0
  const rafs = new Map()
  let systemDark = !!opts.systemDark
  const metas = [
    { media: '(prefers-color-scheme: light)', content: '#ffffff', setAttribute(k, v) { this[k] = v } },
    { media: '(prefers-color-scheme: dark)', content: '#0f1115', setAttribute(k, v) { this[k] = v } },
  ]

  const documentObj = {
    visibilityState: 'visible',
    activeElement: null,
    body: { tagName: 'BODY' },
    documentElement: {
      setAttribute(k, v) { attrs.set(k, v) },
      removeAttribute(k) { attrs.delete(k) },
      getAttribute(k) { return attrs.get(k) ?? null },
      style: {
        setProperty(k, v) { cssVars.set(k, String(v)) },
        getPropertyValue(k) { return cssVars.get(k) ?? '' },
        removeProperty(k) { cssVars.delete(k) },
      },
      classList: {
        add(...cs) { cs.forEach((c) => classes.add(c)) },
        remove(...cs) { cs.forEach((c) => classes.delete(c)) },
        contains(c) { return classes.has(c) },
        toggle(c, force) {
          const on = force === undefined ? !classes.has(c) : !!force
          if (on) classes.add(c)
          else classes.delete(c)
          return on
        },
      },
    },
    querySelectorAll(sel) {
      return sel === 'meta[name="theme-color"]' ? metas : []
    },
    addEventListener(ev, fn) {
      if (!docListeners.has(ev)) docListeners.set(ev, new Set())
      docListeners.get(ev).add(fn)
    },
    removeEventListener(ev, fn) {
      docListeners.get(ev)?.delete(fn)
    },
  }

  const windowObj = {
    matchMedia(q) {
      if (q === '(prefers-color-scheme: dark)') {
        return {
          get matches() { return systemDark },
          addEventListener(_ev, fn) { mediaListeners.add(fn) },
          removeEventListener(_ev, fn) { mediaListeners.delete(fn) },
        }
      }
      return { matches: false, addEventListener() {}, removeEventListener() {} }
    },
    addEventListener(ev, fn) {
      if (!winListeners.has(ev)) winListeners.set(ev, new Set())
      winListeners.get(ev).add(fn)
    },
    removeEventListener(ev, fn) {
      winListeners.get(ev)?.delete(fn)
    },
    setTimeout(fn) { return setTimeout(fn, 0) },
    clearTimeout(id) { clearTimeout(id) },
  }

  globalThis.window = windowObj
  globalThis.document = documentObj
  globalThis.localStorage = {
    getItem(k) { return store.has(k) ? store.get(k) : null },
    setItem(k, v) { store.set(k, String(v)) },
    removeItem(k) { store.delete(k) },
  }
  globalThis.requestAnimationFrame = (cb) => {
    const id = ++rafId
    rafs.set(id, cb)
    return id
  }
  globalThis.cancelAnimationFrame = (id) => {
    rafs.delete(id)
  }
  globalThis.__sbDeps = {
    useSyncExternalStore: (_sub, get) => get(),
    api: async () => ({}),
    authGen: () => 1,
    unauthorized: () => {},
    resolveScheme: (id, dark) => ({ id, dark, theme: { background: dark ? '#0f1115' : '#ffffff' } }),
    controlChars: /[\x00-\x1f]/,
    sanitizeLayout: () => null,
    reloadPage: () => {},
  }

  const tag = ++seq
  const prefs = await import(`data:text/javascript;base64,${Buffer.from(`${prefsJs}\n// #${tag}`).toString('base64')}`)
  const chatSend = await import(`data:text/javascript;base64,${Buffer.from(`${chatSendJs}\n// #${tag}`).toString('base64')}`)

  // Minimal deterministic React hook runtime for mounting/unmounting Dialog & Alert.
  let pendingEffects = []
  globalThis.React = {
    createElement: (type, props, ...children) => ({ type, props, children }),
    Fragment: Symbol('Fragment'),
  }
  globalThis.__sbReact = {
    cloneElement: (el) => el,
    createContext: (v) => ({ _v: v, Provider: () => null }),
    isValidElement: () => false,
    useCallback: (fn) => fn,
    useContext: (ctx) => ctx._v,
    useEffect: (fn) => { pendingEffects.push(fn) },
    useId: () => 'test-id',
    useLayoutEffect: (fn) => { pendingEffects.push(fn) },
    useRef: (initial) => ({ current: initial }),
    useState: (init) => [typeof init === 'function' ? init() : init, () => {}],
  }
  globalThis.__sbPrefs = prefs
  const ui = await import(`data:text/javascript;base64,${Buffer.from(`${uiJs}\n// #${tag}`).toString('base64')}`)

  function mountComponent(Component, props) {
    pendingEffects = []
    Component(props)
    const cleanups = pendingEffects.map((fn) => fn()).filter((c) => typeof c === 'function')
    return () => {
      for (const cleanup of cleanups) cleanup()
    }
  }

  return {
    prefs,
    chatSend,
    ui,
    mountComponent,
    cssVars,
    classes,
    metas,
    documentObj,
    themeColors: () => metas.map((m) => m.content),
    chromeBg: () => cssVars.get('--chrome-bg'),
    flushRaf() {
      const batch = [...rafs.entries()]
      rafs.clear()
      for (const [, fn] of batch) fn(performance.now())
    },
    setSystemDark(v) {
      systemDark = v
      for (const fn of mediaListeners) fn()
    },
    emitVisibility(state) {
      documentObj.visibilityState = state
      for (const fn of docListeners.get('visibilitychange') ?? []) fn()
    },
  }
}

// 1. Opening and closing a Dialog restores --chrome-bg and nudges/restores theme-color to page colour (light & dark).
{
  const env = await createEnv({ storage: { 'corral.theme': 'light' } })
  assert.equal(env.chromeBg(), '#ffffff')
  assert.deepEqual(env.themeColors(), ['#ffffff', '#ffffff'])

  const unmountDialog = env.mountComponent(env.ui.Dialog, {
    title: 'New Agent',
    onClose: () => {},
    children: null,
  })
  assert.equal(env.classes.has('modal-open'), true)
  assert.equal(env.chromeBg(), '#ffffff')

  unmountDialog()
  assert.equal(env.classes.has('modal-open'), false)
  // --chrome-bg stays on the exact page colour while theme-color gets a 1-frame nudge
  assert.equal(env.chromeBg(), '#ffffff')
  assert.notEqual(env.themeColors()[0], '#ffffff', 'theme-color should temporarily differ to force iOS resample')
  assert.equal(env.themeColors()[0], env.themeColors()[1])

  env.flushRaf()
  assert.equal(env.chromeBg(), '#ffffff')
  assert.deepEqual(env.themeColors(), ['#ffffff', '#ffffff'])

  // Switch to dark theme and verify nested Dialog + Alert closing restores dark page colour.
  env.prefs.setPrefs({ theme: 'dark' })
  assert.equal(env.chromeBg(), '#0f1115')
  assert.deepEqual(env.themeColors(), ['#0f1115', '#0f1115'])

  const unmountOuter = env.mountComponent(env.ui.Dialog, { title: 'Outer', onClose: () => {}, children: null })
  const unmountInner = env.mountComponent(env.ui.Alert, { title: 'Confirm', onClose: () => {}, children: null })
  assert.equal(env.classes.has('modal-open'), true)

  unmountInner()
  assert.equal(env.classes.has('modal-open'), true, 'modal-open stays while outer dialog is open')
  assert.deepEqual(env.themeColors(), ['#0f1115', '#0f1115'])

  unmountOuter()
  assert.equal(env.classes.has('modal-open'), false)
  assert.equal(env.chromeBg(), '#0f1115')
  assert.notEqual(env.themeColors()[0], '#0f1115')

  env.flushRaf()
  assert.equal(env.chromeBg(), '#0f1115')
  assert.deepEqual(env.themeColors(), ['#0f1115', '#0f1115'])
}

// 2. Returning from a terminal/chat session back to the agents list (and leaving AgentsChat) restores page colour.
{
  const env = await createEnv({ storage: { 'corral.theme': 'light' } })

  // Enter a dark terminal session while page theme is light.
  const releaseTerm = env.chatSend.holdTermMode()
  env.prefs.setChromeColor('#1e1e2e')
  assert.equal(env.chromeBg(), '#1e1e2e')
  assert.deepEqual(env.themeColors(), ['#1e1e2e', '#1e1e2e'])

  // Transition back to the phone agents list (stack && screen === 'list'): clears override and triggers refresh.
  env.prefs.setChromeColor(null)
  env.prefs.refreshChromeColor()
  assert.equal(env.chromeBg(), '#ffffff')
  assert.notEqual(env.themeColors()[0], '#ffffff')
  env.flushRaf()
  assert.equal(env.chromeBg(), '#ffffff')
  assert.deepEqual(env.themeColors(), ['#ffffff', '#ffffff'])

  // Desktop AgentsChat sets subtle chrome bar (#f6f7f9), then unmounts back to normal page.
  env.prefs.setChromeColor('#f6f7f9')
  assert.equal(env.chromeBg(), '#f6f7f9')
  releaseTerm()
  if (!env.classes.has('term-mode')) env.prefs.setChromeColor(null)
  assert.equal(env.chromeBg(), '#ffffff')
  assert.deepEqual(env.themeColors(), ['#ffffff', '#ffffff'])

  // After clearing override, changing theme to dark updates both --chrome-bg and theme-color (override not stuck).
  env.prefs.setPrefs({ theme: 'dark' })
  assert.equal(env.chromeBg(), '#0f1115')
  assert.deepEqual(env.themeColors(), ['#0f1115', '#0f1115'])
}

// 3. visibilitychange back to foreground nudges and restores theme-color; newer setChromeColor cancels stale nudge.
{
  const env = await createEnv({ storage: { 'corral.theme': 'light' } })

  env.emitVisibility('hidden')
  assert.deepEqual(env.themeColors(), ['#ffffff', '#ffffff'])

  env.emitVisibility('visible')
  assert.equal(env.chromeBg(), '#ffffff')
  assert.notEqual(env.themeColors()[0], '#ffffff')
  env.flushRaf()
  assert.deepEqual(env.themeColors(), ['#ffffff', '#ffffff'])

  // A terminal color change arriving before the rAF fires must not be overwritten by the stale rAF.
  env.emitVisibility('visible')
  assert.notEqual(env.themeColors()[0], '#ffffff')
  env.prefs.setChromeColor('#282a36')
  assert.equal(env.chromeBg(), '#282a36')
  assert.deepEqual(env.themeColors(), ['#282a36', '#282a36'])
  env.flushRaf()
  assert.equal(env.chromeBg(), '#282a36')
  assert.deepEqual(env.themeColors(), ['#282a36', '#282a36'])
}

// 4. Static wiring & CSS invariants for status-bar top band, scrim safe-area offsets, and caller cleanup.
{
  assert.match(indexHtml, /<div class="status-bar-band" aria-hidden="true"><\/div>/)
  assert.match(
    appCss,
    /\.status-bar-band\s*\{[^}]*position:\s*fixed;[^}]*top:\s*0;[^}]*z-index:\s*400;[^}]*height:\s*env\(safe-area-inset-top,\s*0px\);[^}]*background:\s*var\(--chrome-bg,\s*var\(--bg\)\);[^}]*pointer-events:\s*none;/,
  )
  // Every overlay z-index must stay strictly below .status-bar-band (400).
  for (const [label, rx] of [
    ['.overlay', /\.overlay\s*\{[^}]*z-index:\s*(\d+)/],
    ['.alert-overlay', /\.alert-overlay\s*\{[^}]*z-index:\s*(\d+)/],
    ['.toasts-corner', /\.toasts-corner\s*\{[^}]*z-index:\s*(\d+)/],
  ]) {
    const m = rx.exec(appCss)
    assert.ok(m, `missing z-index for ${label}`)
    assert.ok(Number(m[1]) < 400, `${label} z-index (${m[1]}) must be < 400`)
  }
  // Scrims start below safe-area-inset-top.
  assert.match(appCss, /\.overlay\s*\{[^}]*top:\s*max\(var\(--vv-top,\s*0px\),\s*env\(safe-area-inset-top,\s*0px\)\)/)
  assert.match(appCss, /\.alert-overlay\s*\{[^}]*top:\s*max\(var\(--vv-top,\s*0px\),\s*env\(safe-area-inset-top,\s*0px\)\)/)
  assert.match(terminalCss, /\.convo-runs-back\s*\{[^}]*inset:\s*env\(safe-area-inset-top,\s*0px\)\s+0\s+0\s+0/)
  assert.match(terminalCss, /\.agents-chat\.is-stack\.is-chat\s+\.convo-picker-back\s*\{\s*top:\s*env\(safe-area-inset-top,\s*0px\);?\s*\}/)

  // AgentsChat restores chrome colour both when returning to the phone list and on unmount.
  assert.match(agentsChatSrc, /if\s*\(!document\.documentElement\.classList\.contains\('term-mode'\)\)\s*setChromeColor\(null\)/)
  assert.match(agentsChatSrc, /if\s*\(stack\s*&&\s*screen\s*===\s*'list'\)\s*\{\s*setChromeColor\(null\)\s*refreshChromeColor\(\)/)

  // TerminalsHome and RecordingPlayerPage also sync and clean up chrome colour.
  assert.match(terminalTabsSrc, /function TerminalsHome[\s\S]*setChromeColor\(/)
  assert.match(recordingsSrc, /setChromeColor\(null\)/)

  // Conversation mobile scrims also call refreshChromeColor when closing.
  assert.match(convoSrc, /if\s*\(!open\s*\|\|\s*!sheet\)\s*return\s*return\s*\(\)\s*=>\s*refreshChromeColor\(\)/)
  assert.match(convoSrc, /prev\?\.focus\?\.\(\)\s*refreshChromeColor\(\)/)
}

console.log('test-status-bar-chrome: all assertions passed')
