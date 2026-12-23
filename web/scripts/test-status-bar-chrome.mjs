import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readRel = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

const rawPrefsSrc = readRel('../src/prefs.ts')
const rawChatSendSrc = readRel('../src/terminal/chatSend.ts')
const rawUiSrc = readRel('../src/components/ui.tsx')
const rawPopoverScrollSrc = readRel('../src/components/popoverScroll.ts')
const indexHtml = readRel('../index.html')
const appCss = readRel('../src/styles/app.css')
const terminalCss = readRel('../src/styles/terminal.css')
const agentsChatSrc = readRel('../src/pages/AgentsChat.tsx')
const terminalTabsSrc = readRel('../src/pages/TerminalTabs.tsx')
const recordingsSrc = readRel('../src/pages/Recordings.tsx')
const convoSrc = readRel('../src/terminal/Conversation.tsx')
const terminalSrc = readRel('../src/pages/Terminal.tsx')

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
  const src = rawChatSendSrc
    .replace(/^import type .* from '\.\.\/api'\r?\n/m, '')
    .replace(/^import \{ setChromeColor \} from '\.\.\/prefs'\r?\n/m, 'const { setChromeColor } = globalThis.__sbPrefs;\n')
  return ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
}

function transpileTerminalsHome() {
  const start = terminalTabsSrc.indexOf('function TerminalsHome(')
  assert.ok(start >= 0, 'expected TerminalsHome in TerminalTabs.tsx')
  const slice = 'export ' + terminalTabsSrc.slice(start)
  const header = [
    'const { useEffect } = globalThis.__sbReact;',
    'const { isDark, setChromeColor, usePrefs } = globalThis.__sbPrefs;',
    'const { holdTermMode } = globalThis.__sbChatSend;',
    'const useWorkbench = () => false;',
    'const corralDark = { id: "corral-dark", dark: true, theme: { background: "#0f1115" } };',
    'const corralLight = { id: "corral-light", dark: false, theme: { background: "#ffffff" } };',
    'const chromeVars = () => ({});',
    'const navigate = () => {};',
    'const t = (k) => k;',
    'const ChevronLeft = () => null, Plus = () => null, Server = () => null, Rail = () => null, StatusBar = () => null;',
  ].join('\n')
  return ts.transpileModule(`${header}\n${slice}`, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.React },
  }).outputText
}

function transpileRecordings() {
  const src = recordingsSrc
    .replace(/^import \{[^}]+\} from 'react'\r?\n/m, 'const { useEffect, useMemo, useRef, useState } = globalThis.__sbReact;\n')
    .replace(/^import '@xterm\/xterm\/css\/xterm\.css'\r?\n/m, '')
    .replace(/^import \{ Terminal \} from '@xterm\/xterm'\r?\n/m, 'const Terminal = class { options = {}; open() {} write() {} dispose() {} loadAddon() {} };\n')
    .replace(/^import \{ Unicode11Addon \} from '@xterm\/addon-unicode11'\r?\n/m, 'const Unicode11Addon = class {};\n')
    .replace(/^import \{[^}]+\} from 'lucide-react'\r?\n/m, 'const ChevronLeft = () => null, Download = () => null, Film = () => null, Maximize2 = () => null, MoreHorizontal = () => null, Pause = () => null, Play = () => null, RotateCw = () => null, Trash2 = () => null;\n')
    .replace(/^import \{[^}]+\} from '\.\.\/api'\r?\n/m, 'class ApiError extends Error { constructor(status, code, message, extra, retryAfter) { super(message); this.status = status; this.code = code; this.extra = extra ?? {}; this.retryAfter = retryAfter; } }\nconst api = () => new Promise(() => {}), authGen = () => 1, errorText = (e) => String(e), onAuthChange = () => () => {};\n')
    .replace(/^import \{[^}]+\} from '\.\.\/loadRetry'\r?\n/m, 'const bindLoadRetryBrowserEvents = (ctl) => () => ctl.cancel(), createLoadRetryController = (opts) => { let ac = null; return { trigger: () => { ac?.abort(); ac = new AbortController(); void opts.load(ac.signal).catch(() => {}); }, retryNow: () => {}, onVisibilityChange: () => {}, onOnline: () => {}, markLoaded: () => {}, reset: () => { ac?.abort(); ac = null; }, cancel: () => { ac?.abort(); ac = null; }, isAutoRetrying: () => false, isFatalStopped: () => false, isInFlight: () => false }; };\n')
    .replace(/^import \{[^}]+\} from '\.\.\/i18n'\r?\n/m, 'const formatDateTime = (n) => String(n), formatParen = (a, b) => `${a} (${b})`, formatTimeOfDay = (n) => String(n), joinLabel = (a, b) => `${a}: ${b}`, t = (k) => k;\n')
    .replace(/^import \{ navigate \} from '\.\.\/router'\r?\n/m, 'const navigate = () => {};\n')
    .replace(/^import \{[^}]+\} from '\.\.\/app'\r?\n/m, 'const PhoneBack = () => null, useSession = () => ({ user: null });\n')
    .replace(/^import \{ AppLink \} from '\.\.\/components\/AppLink'\r?\n/m, 'const AppLink = () => null;\n')
    .replace(/^import \{[^}]+\} from '\.\.\/prefs'\r?\n/m, 'const { setChromeColor, termScheme, usePrefs } = globalThis.__sbPrefs;\n')
    .replace(/^import \{ holdTermMode \} from '\.\.\/terminal\/chatSend'\r?\n/m, 'const { holdTermMode } = globalThis.__sbChatSend;\n')
    .replace(/^import \{ remeasureTerminalOnFontLoad \} from '\.\.\/terminal\/termFont'\r?\n/m, 'const remeasureTerminalOnFontLoad = () => () => {};\n')
    .replace(/^import \{ chromeVars \} from '\.\.\/terminal\/themes'\r?\n/m, 'const chromeVars = () => ({});\n')
    .replace(/^import \{ formatSize \} from '\.\.\/terminal\/FilesDialog'\r?\n/m, 'const formatSize = (n) => String(n);\n')
    .replace(/^import \{[^}]+\} from '\.\.\/components\/ui'\r?\n/m, 'const Confirm = () => null, EmptyState = () => null, LoadError = () => null, Menu = () => null, isCoarse = () => false, useMedia = () => false, useToast = () => () => {};\n')
    .replace(/^import \{ local \} from '\.\.\/storage'\r?\n/m, 'const local = { get: () => null, set: () => {} };\n')
    .replace(/^import \{[^}]+\} from '\.\.\/workbench'\r?\n/m, 'const deskRowKey = () => {}, shouldActivateDeskRowOnClick = () => false, shouldActivateDeskRowOnDoubleClick = () => false, useCoarse = () => false, useDeskPages = () => false;\n')
    .replace(/^import \{[^}]+\} from '\.\/pageText'\r?\n/m, 'const byDay = () => [], clockText = () => "", durationText = () => "", spanFrom = () => 0;\n')
    .replace(/^import \{ openSettingsModal \} from '\.\/(?:Settings|settingsModal)'\r?\n/m, 'const openSettingsModal = () => {};\n')
  return ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.React },
  }).outputText
}

function transpileUi() {
  const src = rawUiSrc
    .replace(/^import \{[^}]+\} from 'react'\r?\n/m, 'const { cloneElement, createContext, isValidElement, useCallback, useContext, useEffect, useId, useLayoutEffect, useRef, useState } = globalThis.__sbReact;\n')
    .replace(/^import \{ createPortal \} from 'react-dom'\r?\n/m, 'const createPortal = (node) => node;\n')
    .replace(/^import \{[^}]+\} from 'lucide-react'\r?\n/m, 'const Check = () => null, CircleAlert = () => null, CircleCheck = () => null, CircleHelp = () => null, Copy = () => null, Info = () => null, TriangleAlert = () => null, X = () => null;\n')
    .replace(/^import \{ errorText \} from '\.\.\/api'\r?\n/m, 'const errorText = (e) => String(e);\n')
    .replace(/^import \{[^}]+\} from '\.\.\/i18n'\r?\n/m, 'const formatDateTime = (n) => String(n), formatParen = (a, b) => `${a} (${b})`, formatTimeOfDay = (n) => String(n), joinLabel = (a, b) => `${a}: ${b}`, t = (k) => k;\n')
    .replace(/^import \{ isPlainPrimaryClick \} from '\.\.\/linkPolicy'\r?\n/m, 'const isPlainPrimaryClick = () => true;\n')
    .replace(/^import \{ refreshChromeColor \} from '\.\.\/prefs'\r?\n/m, 'const { refreshChromeColor } = globalThis.__sbPrefs;\n')
    .replace(/^import \{ AppLink \} from '\.\/AppLink'\r?\n/m, 'const AppLink = () => null;\n')
    // (The real dismissal rule, inlined: a data: module cannot import a sibling file.)
    .replace(/^import \{[^}]+\} from '\.\/popoverScroll'\r?\n/m, () => rawPopoverScrollSrc.replace(/^export /gm, '') + '\n')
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
const terminalsHomeJs = transpileTerminalsHome()
const recordingsJs = transpileRecordings()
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
  const finePointer = opts.finePointer !== undefined ? !!opts.finePointer : false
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
      if (q === '(pointer: fine)') {
        return { matches: finePointer, addEventListener() {}, removeEventListener() {} }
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
  let activeInstance = null
  const depsEqual = (a, b) => !!a && !!b && a.length === b.length && a.every((v, i) => Object.is(v, b[i]))

  globalThis.__sbDeps = {
    useSyncExternalStore: (subscribe, get) => {
      const inst = activeInstance
      if (inst) {
        const i = inst.cursor++
        if (!inst.slots[i]) {
          const unsub = subscribe(() => inst.rerender())
          inst.slots[i] = { kind: 'store', unsub }
        }
      }
      return get()
    },
    api: async () => ({}),
    authGen: () => 1,
    unauthorized: () => {},
    resolveScheme: (id, dark) => ({ id, dark, theme: { background: dark ? '#0f1115' : '#ffffff' } }),
    controlChars: /[\x00-\x1f]/,
    sanitizeLayout: () => null,
    reloadPage: () => {},
  }
  globalThis.fetch = () => new Promise(() => {})

  const tag = ++seq
  const prefs = await import(`data:text/javascript;base64,${Buffer.from(`${prefsJs}\n// #${tag}`).toString('base64')}`)
  globalThis.__sbPrefs = prefs
  const chatSend = await import(`data:text/javascript;base64,${Buffer.from(`${chatSendJs}\n// #${tag}`).toString('base64')}`)
  globalThis.__sbChatSend = chatSend

  // Minimal deterministic React hook runtime with reactive useSyncExternalStore & effect deps.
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
    useEffect: (fn, deps) => {
      const inst = activeInstance
      const i = inst.cursor++
      inst.pendingEffects.push({ i, fn, deps })
    },
    useId: () => 'test-id',
    useLayoutEffect: (fn, deps) => {
      const inst = activeInstance
      const i = inst.cursor++
      inst.pendingEffects.push({ i, fn, deps })
    },
    useMemo: (fn, deps) => {
      const inst = activeInstance
      const i = inst.cursor++
      const prev = inst.slots[i]
      if (!prev || !depsEqual(prev.deps, deps)) {
        inst.slots[i] = { kind: 'memo', deps, value: fn() }
      }
      return inst.slots[i].value
    },
    useRef: (initial) => {
      const inst = activeInstance
      const i = inst.cursor++
      if (!inst.slots[i]) inst.slots[i] = { kind: 'ref', value: { current: initial } }
      return inst.slots[i].value
    },
    useState: (init) => {
      const inst = activeInstance
      const i = inst.cursor++
      if (!inst.slots[i]) inst.slots[i] = { kind: 'state', value: typeof init === 'function' ? init() : init }
      const set = (next) => {
        const val = typeof next === 'function' ? next(inst.slots[i].value) : next
        if (Object.is(val, inst.slots[i].value)) return
        inst.slots[i].value = val
        inst.rerender()
      }
      return [inst.slots[i].value, set]
    },
  }
  const ui = await import(`data:text/javascript;base64,${Buffer.from(`${uiJs}\n// #${tag}`).toString('base64')}`)
  const terminalsHome = await import(`data:text/javascript;base64,${Buffer.from(`${terminalsHomeJs}\n// #${tag}`).toString('base64')}`)
  const recordings = await import(`data:text/javascript;base64,${Buffer.from(`${recordingsJs}\n// #${tag}`).toString('base64')}`)

  function mountComponent(Component, props) {
    const inst = {
      slots: [],
      cursor: 0,
      pendingEffects: [],
      mounted: true,
      rerender() {
        if (!inst.mounted) return
        inst.cursor = 0
        inst.pendingEffects = []
        const prev = activeInstance
        activeInstance = inst
        try {
          Component(props)
        } finally {
          activeInstance = prev
        }
        for (const eff of inst.pendingEffects) {
          const prevEff = inst.slots[eff.i]
          if (!prevEff || !eff.deps || !depsEqual(prevEff.deps, eff.deps)) {
            if (typeof prevEff?.cleanup === 'function') prevEff.cleanup()
            const entry = { kind: 'effect', deps: eff.deps, cleanup: undefined }
            inst.slots[eff.i] = entry
            entry.cleanup = eff.fn()
          }
        }
      },
    }
    inst.rerender()
    return () => {
      inst.mounted = false
      for (const slot of inst.slots) {
        if (slot?.kind === 'effect' && typeof slot.cleanup === 'function') slot.cleanup()
        if (slot?.kind === 'store' && typeof slot.unsub === 'function') slot.unsub()
      }
    }
  }

  return {
    prefs,
    chatSend,
    ui,
    terminalsHome,
    recordings,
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
  // holdTermMode() itself clears term-dark, term-mode, and chromeOverride when the last holder leaves.
  env.prefs.setChromeColor('#f6f7f9')
  env.classes.add('term-dark')
  assert.equal(env.chromeBg(), '#f6f7f9')
  releaseTerm()
  assert.equal(env.classes.has('term-mode'), false)
  assert.equal(env.classes.has('term-dark'), false)
  assert.equal(env.chromeBg(), '#ffffff')
  assert.deepEqual(env.themeColors(), ['#ffffff', '#ffffff'])

  // Multi-holder lifecycle: releasing one holder (even twice) must keep term-mode, term-dark, and chrome override
  // until the last holder leaves.
  const rel1 = env.chatSend.holdTermMode()
  const rel2 = env.chatSend.holdTermMode()
  env.classes.add('term-dark')
  env.prefs.setChromeColor('#15181d')
  rel1()
  rel1() // idempotent double release must not drop the second holder
  assert.equal(env.classes.has('term-mode'), true)
  assert.equal(env.classes.has('term-dark'), true)
  assert.equal(env.chromeBg(), '#15181d')
  rel2()
  assert.equal(env.classes.has('term-mode'), false)
  assert.equal(env.classes.has('term-dark'), false)
  assert.equal(env.chromeBg(), '#ffffff')

  // After clearing override, changing theme to dark updates both --chrome-bg and theme-color (override not stuck).
  env.prefs.setPrefs({ theme: 'dark' })
  assert.equal(env.chromeBg(), '#0f1115')
  assert.deepEqual(env.themeColors(), ['#0f1115', '#0f1115'])
}

// 2b. TerminalsHome holds term-mode and removes term-dark + chrome override on unmount.
{
  const env = await createEnv({ storage: { 'corral.theme': 'dark' }, finePointer: true })
  const unmountHome = env.mountComponent(env.terminalsHome.TerminalsHome, { bar: null, none: true, onNew: () => {} })
  assert.equal(env.classes.has('term-mode'), true)
  assert.equal(env.classes.has('term-dark'), true)
  assert.equal(env.chromeBg(), '#15181d')

  unmountHome()
  assert.equal(env.classes.has('term-mode'), false, 'leaving TerminalsHome clears term-mode')
  assert.equal(env.classes.has('term-dark'), false, 'leaving TerminalsHome clears term-dark so light menus/dialogs stay light')
  assert.equal(env.chromeBg(), '#0f1115')

  env.prefs.setPrefs({ theme: 'light' })
  assert.equal(env.classes.has('term-dark'), false)
  assert.equal(env.chromeBg(), '#ffffff')
  assert.deepEqual(env.themeColors(), ['#ffffff', '#ffffff'])
}

// 2c. Paused RecordingPlayerPage subscribes to usePrefs() so system theme changes update theme-color, --chrome-bg, and term-dark.
{
  const env = await createEnv({
    storage: {
      'corral.theme': 'system',
      'corral.prefs.last': '1',
      'corral.prefs.1': JSON.stringify({ termTheme: 'ui' }),
    },
    systemDark: false,
    finePointer: true,
  })
  const unmountPlayer = env.mountComponent(env.recordings.RecordingPlayerPage, { id: 'rec-1' })
  assert.equal(env.classes.has('term-mode'), true)
  assert.equal(env.classes.has('term-dark'), false)
  assert.equal(env.chromeBg(), '#f6f7f9')
  assert.deepEqual(env.themeColors(), ['#f6f7f9', '#f6f7f9'])

  // System switches from light to dark while playback is paused.
  env.setSystemDark(true)
  assert.equal(env.classes.has('term-dark'), true, 'paused recording player must update html.term-dark on system dark switch')
  assert.equal(env.chromeBg(), '#15181d')
  assert.deepEqual(env.themeColors(), ['#15181d', '#15181d'])

  // System switches back from dark to light while still paused.
  env.setSystemDark(false)
  assert.equal(env.classes.has('term-dark'), false, 'paused recording player must update html.term-dark on system light switch')
  assert.equal(env.chromeBg(), '#f6f7f9')
  assert.deepEqual(env.themeColors(), ['#f6f7f9', '#f6f7f9'])

  // Unmounting the player releases term-mode, term-dark, and chrome override.
  unmountPlayer()
  assert.equal(env.classes.has('term-mode'), false)
  assert.equal(env.classes.has('term-dark'), false)
  assert.equal(env.chromeBg(), '#ffffff')
  assert.deepEqual(env.themeColors(), ['#ffffff', '#ffffff'])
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
    ['.toasts', /\.toasts\s*\{[^}]*z-index:\s*(\d+)/],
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

  // Unified holdTermMode lifecycle: last holder clears both term-dark/term-mode and chromeOverride.
  assert.match(rawChatSendSrc, /document\.documentElement\.classList\.remove\('term-dark',\s*'term-mode'\)\s*setChromeColor\(null\)/)
  assert.match(agentsChatSrc, /useEffect\(\(\) => holdTermMode\(\), \[\]\)/)
  assert.match(agentsChatSrc, /if\s*\(stack\s*&&\s*screen\s*===\s*'list'\)\s*\{\s*setChromeColor\(null\)\s*refreshChromeColor\(\)/)
  assert.match(terminalSrc, /useEffect\(\(\) => holdTermMode\(\), \[\]\)/)
  assert.match(terminalTabsSrc, /function TerminalsHome[\s\S]*useEffect\(\(\) => holdTermMode\(\), \[\]\)/)
  assert.match(recordingsSrc, /export function RecordingPlayerPage[\s\S]*usePrefs\(\)[\s\S]*termScheme\(\)[\s\S]*useEffect\(\(\) => holdTermMode\(\), \[\]\)/)

  // Conversation mobile scrims also call refreshChromeColor when closing.
  assert.match(convoSrc, /if\s*\(!open\s*\|\|\s*!sheet\)\s*return\s*return\s*\(\)\s*=>\s*refreshChromeColor\(\)/)
  assert.match(convoSrc, /prev\?\.focus\?\.\(\)\s*refreshChromeColor\(\)/)
}

console.log('test-status-bar-chrome: all assertions passed')
