import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readRel = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

function toDataUrl(tsSource, jsx = false) {
  const { outputText } = ts.transpileModule(tsSource, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(jsx ? { jsx: ts.JsxEmit.React } : {}),
    },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

// Minimal browser globals for importing i18n, linkPolicy, ChangelogDialog, and ui.tsx.
const storageMap = new Map()
globalThis.localStorage = {
  getItem: (k) => (storageMap.has(k) ? storageMap.get(k) : null),
  setItem: (k, v) => storageMap.set(k, String(v)),
  removeItem: (k) => storageMap.delete(k),
}
const winListeners = new Map()
const origWindow = globalThis.window
globalThis.window = {
  addEventListener: (type, fn) => {
    let set = winListeners.get(type)
    if (!set) {
      set = new Set()
      winListeners.set(type, set)
    }
    set.add(fn)
  },
  removeEventListener: (type, fn) => {
    winListeners.get(type)?.delete(fn)
  },
  dispatchEvent: (ev) => {
    for (const fn of [...(winListeners.get(ev.type) ?? [])]) fn(ev)
    return true
  },
}
if (typeof globalThis.CustomEvent !== 'function') {
  globalThis.CustomEvent = class CustomEvent {
    constructor(type, init) {
      this.type = type
      this.detail = init?.detail
    }
  }
}
Object.defineProperty(globalThis, 'navigator', { value: { language: 'en' }, configurable: true, writable: true })
globalThis.document = {
  documentElement: { lang: 'en' },
  visibilityState: 'visible',
  addEventListener: () => {},
  removeEventListener: () => {},
}

const i18nMod = await import(toDataUrl(readRel('../src/i18n.ts')))
const linkPolicyMod = await import(toDataUrl(readRel('../src/linkPolicy.ts')))
const docLinksMod = await import(toDataUrl(readRel('../src/lib/docLinks.ts')))

// Minimal React runtime to execute ChangelogDialog & ToastProvider helpers.
function createReactHarness() {
  const slots = []
  let idx = 0
  let pendingLayoutEffects = []
  let pendingEffects = []
  const depsChanged = (prev, next) =>
    !prev || !next || prev.length !== next.length || next.some((d, j) => !Object.is(d, prev[j]))
  const flushList = (list) => {
    for (const entry of list) {
      if (typeof entry.cleanup === 'function') entry.cleanup()
      entry.cleanup = entry.fn()
    }
  }
  const React = {
    Fragment: Symbol('Fragment'),
    createElement(type, props, ...children) {
      const flat = children.flat(Infinity).filter((c) => c !== null && c !== undefined && c !== false && c !== true)
      return { type, props: { ...(props ?? {}), children: flat } }
    },
    cloneElement: (el, p) => ({ ...el, props: { ...el.props, ...p } }),
    isValidElement: (v) => Boolean(v && typeof v === 'object' && 'type' in v),
    createContext(defaultValue) {
      const ctx = {
        _value: defaultValue,
        Provider({ value, children }) {
          ctx._value = value
          return { type: 'ContextProvider', props: { value, children } }
        },
      }
      return ctx
    },
    useContext: (ctx) => ctx._value,
    useState(init) {
      const i = idx++
      if (!(i in slots)) slots[i] = typeof init === 'function' ? init() : init
      return [slots[i], (next) => { slots[i] = typeof next === 'function' ? next(slots[i]) : next }]
    },
    useRef(init) {
      const i = idx++
      if (!(i in slots)) slots[i] = { current: init }
      return slots[i]
    },
    useCallback(fn, deps) {
      const i = idx++
      const prev = slots[i]
      if (!prev || depsChanged(prev.deps, deps)) slots[i] = { fn, deps: deps ? [...deps] : null }
      return slots[i].fn
    },
    useEffect(fn, deps) {
      const i = idx++
      const prev = slots[i]
      if (!prev || depsChanged(prev.deps, deps)) {
        const entry = { fn, deps: deps ? [...deps] : null, cleanup: prev?.cleanup }
        slots[i] = entry
        pendingEffects.push(entry)
      }
    },
    useLayoutEffect(fn, deps) {
      const i = idx++
      const prev = slots[i]
      if (!prev || depsChanged(prev.deps, deps)) {
        const entry = { fn, deps: deps ? [...deps] : null, cleanup: prev?.cleanup }
        slots[i] = entry
        pendingLayoutEffects.push(entry)
      }
    },
    useId: () => 'id',
  }
  return {
    React,
    render(Component, props = {}) {
      idx = 0
      pendingLayoutEffects = []
      pendingEffects = []
      const tree = Component(props)
      flushList(pendingLayoutEffects)
      flushList(pendingEffects)
      return tree
    },
    unmount() {
      for (const s of slots) {
        if (s && typeof s.cleanup === 'function') s.cleanup()
      }
    },
  }
}

function findAll(node, pred, out = []) {
  if (!node || typeof node !== 'object') return out
  if (Array.isArray(node)) {
    for (const n of node) findAll(n, pred, out)
    return out
  }
  if (pred(node)) out.push(node)
  if (node.props?.children) findAll(node.props.children, pred, out)
  return out
}

const changelogSrc = readRel('../src/components/ChangelogDialog.tsx')
const transformedChangelog = changelogSrc
  .replace(
    /^import \{[^}]+\} from 'react'\r?\n/m,
    'const React = globalThis.__cdReact;\nconst { Fragment, useCallback, useEffect, useState } = React;\n',
  )
  .replace(
    /^import \{[^}]+\} from 'lucide-react'\r?\n/m,
    'const ChevronRight = () => null, ExternalLink = () => null, Sparkles = () => null;\n',
  )
  .replace(/^import \{[^}]+\} from '\.\.\/api'\r?\n/m, 'class ApiError extends Error { constructor(status, code, msg) { super(msg); this.status = status; this.code = code; } }\nconst api = (...args) => globalThis.__cdApi(...args);\n')
  .replace(/^import \{[^}]+\} from '\.\.\/i18n'\r?\n/m, 'const { getLang, subscribeLang, t } = globalThis.__cdI18n;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/lib\/docLinks'\r?\n/m, 'const { corralChangelogUrl } = globalThis.__cdDocLinks;\n')
  .replace(/^import \{ AppLink \} from '\.\/AppLink'\r?\n/m, "const AppLink = (props) => React.createElement('a', props, props.children);\n")
  .replace(
    /^import \{[^}]+\} from '\.\/ui'\r?\n/m,
    "const Dialog = (props) => React.createElement('div', { className: props.className, role: 'dialog' }, props.children);\nconst DialogHead = (props) => React.createElement('div', { className: 'dlg-head' }, props.title, props.sub);\nconst LoadError = (props) => React.createElement('div', { className: 'load-error' }, props.onRetry);\n",
  )

const uiSrc = readRel('../src/components/ui.tsx')
const transformedUi = uiSrc
  .replace(
    /^import \{[^}]+\} from 'react'\r?\n/m,
    'const React = globalThis.__cdReact;\nconst { cloneElement, createContext, isValidElement, useCallback, useContext, useEffect, useId, useLayoutEffect, useRef, useState } = React;\n',
  )
  .replace(/^import \{ createPortal \} from 'react-dom'\r?\n/m, 'const createPortal = (node) => node;\n')
  .replace(
    /^import \{[^}]+\} from 'lucide-react'\r?\n/m,
    'const Check = () => null, ChevronLeft = () => null, ChevronRight = () => null, CircleAlert = () => null, CircleCheck = () => null, CircleHelp = () => null, Copy = () => null, Info = () => null, TriangleAlert = () => null, X = () => null;\n',
  )
  .replace(/^import \{ errorText \} from '\.\.\/api'\r?\n/m, 'const errorText = (e) => String(e);\n')
  .replace(/^import \{ subscribeLang, t \} from '\.\.\/i18n'\r?\n/m, 'const { subscribeLang, t } = globalThis.__cdI18n;\n')
  .replace(/^import \{ isPlainPrimaryClick \} from '\.\.\/linkPolicy'\r?\n/m, 'const { isPlainPrimaryClick } = globalThis.__cdLinkPolicy;\n')
  .replace(/^import \{ refreshChromeColor \} from '\.\.\/prefs'\r?\n/m, 'const refreshChromeColor = () => {};\n')
  .replace(/^import \{ AppLink \} from '\.\/AppLink'\r?\n/m, "const AppLink = (props) => React.createElement('a', props, props.children);\n")
  .replace(/^import \{[^}]+\} from '\.\/popoverScroll'\r?\n/m, () => readRel('../src/components/popoverScroll.ts').replace(/^export /gm, '') + '\n')

const harness = createReactHarness()
globalThis.__cdReact = harness.React
globalThis.__cdI18n = i18nMod
globalThis.__cdLinkPolicy = linkPolicyMod
globalThis.__cdDocLinks = docLinksMod
globalThis.__cdApi = () => new Promise(() => {})

const changelogMod = await import(toDataUrl(transformedChangelog, true))
const uiMod = await import(toDataUrl(transformedUi, true))

try {
  // 1. splitInlineCode handles plain text, single/multiple spans, unmatched ticks, empty ticks, and HTML literals.
  assert.deepEqual(changelogMod.splitInlineCode(''), [])
  assert.deepEqual(changelogMod.splitInlineCode('Plain bullet text.'), [{ code: false, text: 'Plain bullet text.' }])
  assert.deepEqual(changelogMod.splitInlineCode('Call `GET /api/changelog` and `reloadPage()`.'), [
    { code: false, text: 'Call ' },
    { code: true, text: 'GET /api/changelog' },
    { code: false, text: ' and ' },
    { code: true, text: 'reloadPage()' },
    { code: false, text: '.' },
  ])
  assert.deepEqual(changelogMod.splitInlineCode('Unmatched `backtick stays plain'), [
    { code: false, text: 'Unmatched `backtick stays plain' },
  ])
  assert.deepEqual(changelogMod.splitInlineCode('Empty `` stays plain'), [
    { code: false, text: 'Empty `` stays plain' },
  ])
  assert.deepEqual(changelogMod.splitInlineCode('<img src=x onerror=alert(1)> and `<b>tag</b>`'), [
    { code: false, text: '<img src=x onerror=alert(1)> and ' },
    { code: true, text: '<b>tag</b>' },
  ])

  // 2. formatChangelogVersion formats version with optional short commit without duplicating it.
  assert.equal(changelogMod.formatChangelogVersion('', ''), undefined)
  assert.equal(changelogMod.formatChangelogVersion('v0.4.2', ''), 'v0.4.2')
  assert.equal(changelogMod.formatChangelogVersion('v0.4.2', 'abcdef1234567'), 'v0.4.2 (abcdef1)')
  assert.equal(changelogMod.formatChangelogVersion('v0.4.2-abcdef1', 'abcdef1234567'), 'v0.4.2-abcdef1')

  // 3. openAppChangelog event coordination.
  const received = []
  const onOpen = (ev) => received.push(ev.detail)
  window.addEventListener(changelogMod.APP_CHANGELOG_OPEN_EVENT, onOpen)
  changelogMod.openAppChangelog()
  changelogMod.openAppChangelog({ fromUpdateNotice: true })
  window.removeEventListener(changelogMod.APP_CHANGELOG_OPEN_EVENT, onOpen)
  assert.deepEqual(received, [{}, { fromUpdateNotice: true }])

  // 4. Plain-click vs modifier-click handling on ToastProvider's .toast-link.
  {
    const tree = harness.render(uiMod.ToastProvider, { children: null })
    const toast = tree.props.value
    let clicked = 0
    toast('Updated', false, { label: 'Reload', run: () => {} }, {
      sticky: true,
      link: {
        label: () => 'Changelog',
        href: () => docLinksMod.CORRAL_CHANGELOG_URL,
        onClick: () => {
          clicked++
        },
      },
    })
    const tree2 = harness.render(uiMod.ToastProvider, { children: null })
    const links = findAll(tree2.props.children, (n) => n.props?.className === 'toast-link')
    assert.equal(links.length, 1)
    assert.equal(typeof links[0].props.onClick, 'function')

    const makeClickEvent = (overrides = {}) => {
      let prevented = false
      return {
        button: 0,
        metaKey: false,
        ctrlKey: false,
        shiftKey: false,
        altKey: false,
        defaultPrevented: false,
        preventDefault() {
          prevented = true
          this.defaultPrevented = true
        },
        wasPrevented: () => prevented,
        ...overrides,
      }
    }

    // Plain primary click -> intercepted, calls onClick
    const plain = makeClickEvent()
    links[0].props.onClick(plain)
    assert.equal(plain.wasPrevented(), true, 'plain primary click must preventDefault and open in-app dialog')
    assert.equal(clicked, 1)

    // Cmd/Ctrl/Shift/Alt/middle-click -> NOT intercepted, falls through to GitHub href
    for (const mod of [{ metaKey: true }, { ctrlKey: true }, { shiftKey: true }, { altKey: true }, { button: 1 }]) {
      const ev = makeClickEvent(mod)
      links[0].props.onClick(ev)
      assert.equal(ev.wasPrevented(), false, `modifier click ${JSON.stringify(mod)} must keep native new-tab link behavior`)
    }
    assert.equal(clicked, 1, 'modifier clicks must not invoke in-app dialog callback')
    uiMod.clearAllToasts()
  }

  // 5. Static contracts & i18n completeness.
  assert.ok(!changelogSrc.includes('dangerouslySetInnerHTML'), 'ChangelogDialog must never use dangerouslySetInnerHTML')
  assert.ok(!changelogSrc.includes('innerHTML'), 'ChangelogDialog must never use innerHTML')
  assert.ok(changelogSrc.includes('dlg corrald-changelog-dialog'), 'ChangelogDialog reuses corrald-changelog-dialog classes')
  assert.ok(changelogSrc.includes('subscribeLang'), 'ChangelogDialog must subscribe to language changes')
  assert.ok(changelogSrc.includes("api<AppChangelogResponse>('GET', '/api/changelog'"), 'ChangelogDialog fetches /api/changelog')
  assert.ok(changelogSrc.includes('corralChangelogUrl(lang)'), 'ChangelogDialog links to GitHub full history')

  const appSrc = readRel('../src/app.tsx')
  assert.ok(appSrc.includes('href: () => corralChangelogUrl(getLang())'), 'UpdateNotice keeps GitHub fallback href')
  assert.ok(appSrc.includes("label: () => t('app.changelog')"), 'UpdateNotice keeps dynamic changelog label')
  assert.ok(appSrc.includes('openAppChangelog({ fromUpdateNotice: true })'), 'UpdateNotice opens in-app changelog dialog')
  assert.ok(appSrc.includes('<ChangelogDialog'), 'App mounts ChangelogDialog')

  const settingsSrc = readRel('../src/pages/Settings.tsx')
  assert.ok(settingsSrc.includes('data-setting-item="doc-changelog"'), 'Settings keeps doc-changelog setting item')
  assert.ok(settingsSrc.includes('openAppChangelog()'), 'Settings -> About -> Changelog opens in-app dialog on plain click')

  const requiredKeys = [
    'app.changelogTitle',
    'app.changelogSub',
    'app.changelogLatest',
    'app.changelogOlder',
    'app.changelogCount',
    'app.changelogCountOne',
    'app.changelogEmpty',
    'app.changelogFullGithub',
  ]
  for (const lang of ['zh-CN', 'en']) {
    i18nMod.setLang(lang)
    for (const k of requiredKeys) {
      const val = i18nMod.t(k, { version: '0.4.2', n: 3 })
      assert.ok(val && val !== k, `missing i18n value for ${k} in ${lang}`)
    }
  }

  console.log('test-changelog-dialog: ok')
} finally {
  harness.unmount()
  globalThis.window = origWindow
}
