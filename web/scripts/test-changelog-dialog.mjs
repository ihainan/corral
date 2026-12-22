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
const updateNoticeMod = await import(toDataUrl(readRel('../src/updateNotice.ts')))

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

  // 5. Focus-trap selectors include <details><summary> and skip summary[tabindex="-1"].
  assert.ok(
    uiMod.FOCUSABLE_SELECTOR.includes('details > summary:first-of-type:not([tabindex="-1"])'),
    'FOCUSABLE_SELECTOR must include details > summary:first-of-type:not([tabindex="-1"])',
  )
  // Verify the selector parts cover <details><summary> accurately:
  {
    const parts = uiMod.FOCUSABLE_SELECTOR.split(',').map((s) => s.trim())
    assert.ok(parts.includes('details > summary:first-of-type:not([tabindex="-1"])'))
    const summaryPart = 'details > summary:first-of-type:not([tabindex="-1"])'
    const matchesSummary = (el) => {
      if (el.tag !== 'summary') return false
      if (el.parent?.tag !== 'details') return false
      if (!el.isFirstSummaryOfType) return false
      if (el.tabindex === '-1') return false
      return parts.includes(summaryPart)
    }
    assert.equal(matchesSummary({ tag: 'summary', parent: { tag: 'details' }, isFirstSummaryOfType: true, tabindex: null }), true)
    assert.equal(matchesSummary({ tag: 'summary', parent: { tag: 'details' }, isFirstSummaryOfType: true, tabindex: '-1' }), false)
    assert.equal(matchesSummary({ tag: 'summary', parent: { tag: 'details' }, isFirstSummaryOfType: false, tabindex: null }), false)
    assert.equal(matchesSummary({ tag: 'summary', parent: { tag: 'div' }, isFirstSummaryOfType: true, tabindex: null }), false)
  }
  assert.ok(
    (uiSrc.match(/querySelectorAll<HTMLElement>\(FOCUSABLE_SELECTOR\)/g) ?? []).length >= 2,
    'useFocusTrap and Alert/Confirm in ui.tsx must both use FOCUSABLE_SELECTOR',
  )
  assert.ok(
    uiSrc.includes(
      `'a[href], button:not(:disabled), input:not(:disabled), select:not(:disabled), textarea:not(:disabled), details > summary:first-of-type:not([tabindex="-1"]), [tabindex]:not([tabindex="-1"])'`,
    ),
    'ToastProvider restoreOutside selector must include details > summary:first-of-type:not([tabindex="-1"])',
  )
  const overlaySrc = readRel('../src/terminal/convoOverlayPanel.tsx')
  assert.ok(
    overlaySrc.includes('details > summary:first-of-type:not([tabindex="-1"])'),
    'ConvoOverlayPanel FOCUSABLE selector must include details > summary:first-of-type:not([tabindex="-1"])',
  )
  assert.ok(
    overlaySrc.includes('isHiddenInClosedDetails'),
    'ConvoOverlayPanel must filter out descendants hidden inside closed <details>',
  )
  assert.ok(
    (uiSrc.match(/!isHiddenInClosedDetails\(el\)/g) ?? []).length >= 3,
    'useFocusTrap, Alert, and ToastProvider restoreOutside in ui.tsx must guard with !isHiddenInClosedDetails(el)',
  )

  // 5b. isHiddenInClosedDetails accurately filters collapsed <details> descendants including nested <details>.
  {
    const mkEl = (tag, attrs = {}, children = []) => {
      const el = {
        tagName: tag.toUpperCase(),
        parentElement: null,
        children: [],
        hasAttribute: (name) => Object.prototype.hasOwnProperty.call(attrs, name) && attrs[name] !== false && attrs[name] !== null,
      }
      for (const child of children) {
        child.parentElement = el
        el.children.push(child)
      }
      return el
    }

    // (a) Top-level closed <details>: first direct <summary> is focusable; second <summary> and body controls are hidden.
    {
      const summaryBtn = mkEl('button')
      const summary1 = mkEl('summary', {}, [summaryBtn])
      const summary2 = mkEl('summary')
      const bodyBtn = mkEl('button')
      const bodyLink = mkEl('a', { href: '#x' })
      const bodyWrap = mkEl('div', {}, [bodyBtn, bodyLink])
      mkEl('details', {}, [mkEl('p'), summary1, summary2, bodyWrap])

      assert.equal(uiMod.isHiddenInClosedDetails(summary1), false, 'first direct summary of closed details is focusable')
      assert.equal(uiMod.isHiddenInClosedDetails(summaryBtn), false, 'control inside first direct summary of closed details is focusable')
      assert.equal(uiMod.isHiddenInClosedDetails(summary2), true, 'second summary of closed details is hidden')
      assert.equal(uiMod.isHiddenInClosedDetails(bodyBtn), true, 'body button of closed details is hidden')
      assert.equal(uiMod.isHiddenInClosedDetails(bodyLink), true, 'body link of closed details is hidden')
    }

    // (b) Closed outer <details> containing nested <details> (both closed and open): all nested summaries & controls are hidden.
    {
      const outerSummary = mkEl('summary')
      const innerClosedSummary = mkEl('summary')
      const innerClosedBtn = mkEl('button')
      const innerClosedDetails = mkEl('details', {}, [innerClosedSummary, innerClosedBtn])

      const innerOpenSummary = mkEl('summary')
      const innerOpenBtn = mkEl('button')
      const innerOpenDetails = mkEl('details', { open: '' }, [innerOpenSummary, innerOpenBtn])

      mkEl('details', {}, [outerSummary, innerClosedDetails, innerOpenDetails])

      assert.equal(uiMod.isHiddenInClosedDetails(outerSummary), false, 'outer closed details summary stays focusable')
      assert.equal(uiMod.isHiddenInClosedDetails(innerClosedSummary), true, 'nested closed details summary inside closed outer details is hidden')
      assert.equal(uiMod.isHiddenInClosedDetails(innerClosedBtn), true, 'nested closed details body control inside closed outer details is hidden')
      assert.equal(uiMod.isHiddenInClosedDetails(innerOpenSummary), true, 'nested open details summary inside closed outer details is hidden')
      assert.equal(uiMod.isHiddenInClosedDetails(innerOpenBtn), true, 'nested open details body control inside closed outer details is hidden')
    }

    // (c) Open outer <details open> containing a closed nested <details>: outer & nested first summary are focusable; nested body is hidden.
    {
      const outerSummary = mkEl('summary')
      const innerSummary1 = mkEl('summary')
      const innerSummary2 = mkEl('summary')
      const innerBodyBtn = mkEl('button')
      const innerBodyLink = mkEl('a', { href: '#nested' })
      const innerDetails = mkEl('details', {}, [innerSummary1, innerSummary2, innerBodyBtn, innerBodyLink])

      mkEl('details', { open: '' }, [outerSummary, innerDetails])

      assert.equal(uiMod.isHiddenInClosedDetails(outerSummary), false, 'open outer summary is focusable')
      assert.equal(uiMod.isHiddenInClosedDetails(innerSummary1), false, 'closed nested first summary inside open outer details is focusable')
      assert.equal(uiMod.isHiddenInClosedDetails(innerSummary2), true, 'closed nested second summary inside open outer details is hidden')
      assert.equal(uiMod.isHiddenInClosedDetails(innerBodyBtn), true, 'closed nested body button is hidden')
      assert.equal(uiMod.isHiddenInClosedDetails(innerBodyLink), true, 'closed nested body link is hidden')
    }

    // (d) Open outer <details open> containing an open nested <details open>: all summaries & body controls are focusable.
    {
      const outerSummary = mkEl('summary')
      const innerSummary = mkEl('summary')
      const innerBodyBtn = mkEl('button')
      const innerBodyLink = mkEl('a', { href: '#open-nested' })
      const innerDetails = mkEl('details', { open: '' }, [innerSummary, innerBodyBtn, innerBodyLink])

      mkEl('details', { open: '' }, [outerSummary, innerDetails])

      assert.equal(uiMod.isHiddenInClosedDetails(outerSummary), false, 'open outer summary is focusable')
      assert.equal(uiMod.isHiddenInClosedDetails(innerSummary), false, 'open nested summary is focusable')
      assert.equal(uiMod.isHiddenInClosedDetails(innerBodyBtn), false, 'open nested body button is focusable')
      assert.equal(uiMod.isHiddenInClosedDetails(innerBodyLink), false, 'open nested body link is focusable')
    }
  }

  // 6. UpdateNotice hides sticky update toast while ChangelogDialog is open and restores it on close.
  {
    const appSrcForTest = readRel('../src/app.tsx')
    const fnStart = appSrcForTest.indexOf('function UpdateNotice(')
    assert.ok(fnStart > 0, 'UpdateNotice function must exist in app.tsx')
    const updateNoticeFnSrc = appSrcForTest.slice(fnStart)

    let reloadCount = 0
    let hasDraftsFlag = false
    let toastDismissCount = 0
    const trackedCreateController = (deps) => {
      const ctl = updateNoticeMod.createUpdateNoticeController(deps)
      return {
        ...ctl,
        onToastDismiss: () => {
          toastDismissCount++
          ctl.onToastDismiss()
        },
      }
    }

    // Render ToastProvider + UpdateNotice together in the same harness.
    const toastHarness = createReactHarness()
    globalThis.__cdReact = toastHarness.React
    const uiMod2 = await import(toDataUrl(transformedUi + '\nexport const __uiInstanceId = 2;\n', true))
    let currentToast = () => () => {}

    const updateHarness = createReactHarness()
    globalThis.__unReact = updateHarness.React
    globalThis.__unDeps = {
      useToast: () => currentToast,
      onClearToasts: uiMod2.onClearToasts,
      t: i18nMod.t,
      getLang: i18nMod.getLang,
      corralChangelogUrl: docLinksMod.corralChangelogUrl,
      openInNewTab: () => {},
      openAppChangelog: changelogMod.openAppChangelog,
      APP_CHANGELOG_OPEN_EVENT: changelogMod.APP_CHANGELOG_OPEN_EVENT,
      AUTO_RELOAD_RETURN_WINDOW_MS: updateNoticeMod.AUTO_RELOAD_RETURN_WINDOW_MS,
      createUpdateNoticeController: trackedCreateController,
      saveAutoReloadRecord: () => {},
      consumeAutoReloadRecord: () => null,
      VERSION_EVENT: 'corral:version',
      syncGatewayVersion: () => {},
      api: () => Promise.resolve({}),
      hasTrackedDrafts: () => hasDraftsFlag,
      activeReloadBlocker: () => null,
      hasActiveUploads: () => false,
      hasActiveDownloads: () => false,
      modalShown: () => false,
      reloadPage: () => {
        reloadCount++
      },
      ChangelogDialog: (props) => updateHarness.React.createElement('ChangelogDialogStub', props),
      Confirm: (props) => updateHarness.React.createElement('ConfirmStub', props),
    }

    const wrappedUpdateNotice = `
      const React = globalThis.__unReact;
      const { Fragment, useEffect, useLayoutEffect, useRef, useState } = React;
      const {
        useToast, onClearToasts, t, getLang, corralChangelogUrl, openInNewTab,
        openAppChangelog, APP_CHANGELOG_OPEN_EVENT, AUTO_RELOAD_RETURN_WINDOW_MS,
        createUpdateNoticeController, saveAutoReloadRecord, consumeAutoReloadRecord,
        VERSION_EVENT, syncGatewayVersion, api, hasTrackedDrafts, activeReloadBlocker,
        hasActiveUploads, hasActiveDownloads, modalShown, reloadPage,
        ChangelogDialog, Confirm,
      } = globalThis.__unDeps;
      export ${updateNoticeFnSrc}
    `
    const { UpdateNotice } = await import(toDataUrl(wrappedUpdateNotice, true))

    const renderBoth = (props = { loaded: '0.4.1', signedIn: true }) => {
      const providerTree = toastHarness.render(uiMod2.ToastProvider, { children: null })
      currentToast = providerTree.props.value
      const noticeTree = updateHarness.render(UpdateNotice, props)
      const providerTreeAfter = toastHarness.render(uiMod2.ToastProvider, { children: null })
      currentToast = providerTreeAfter.props.value
      const toasts = findAll(
        providerTreeAfter.props.children,
        (n) => n.type === 'div' && typeof n.props?.className === 'string' && n.props.className.split(' ').includes('toast'),
      )
      const dialog = findAll(noticeTree, (n) => n.type === globalThis.__unDeps.ChangelogDialog)[0] ?? null
      const confirm = findAll(noticeTree, (n) => n.type === globalThis.__unDeps.Confirm)[0] ?? null
      return { toasts, dialog, confirm, toast: currentToast }
    }

    try {
      // Initial render: no toast, no dialog.
      let state = renderBoth()
      assert.equal(state.toasts.length, 0)
      assert.equal(state.dialog, null)

      // 6a. VERSION_EVENT triggers sticky update toast.
      window.dispatchEvent(new CustomEvent('corral:version', { detail: '0.4.2' }))
      state = renderBoth()
      assert.equal(state.toasts.length, 1, 'sticky update toast appears on newer version')
      assert.equal(toastDismissCount, 0)

      // 6b. Clicking .toast-link opens ChangelogDialog and hides the sticky toast WITHOUT dismissing controller.
      const link = findAll(state.toasts[0], (n) => n.props?.className === 'toast-link')[0]
      assert.ok(link, 'update toast renders .toast-link')
      link.props.onClick({
        button: 0,
        metaKey: false,
        ctrlKey: false,
        shiftKey: false,
        altKey: false,
        defaultPrevented: false,
        preventDefault() { this.defaultPrevented = true },
      })
      state = renderBoth()
      assert.ok(state.dialog, 'ChangelogDialog opens when .toast-link is clicked')
      assert.equal(state.dialog.props.fromUpdateNotice, true)
      assert.equal(typeof state.dialog.props.onReload, 'function')
      assert.equal(state.toasts.length, 0, 'sticky update toast must be hidden while ChangelogDialog is open')
      assert.equal(toastDismissCount, 0, 'programmatic hiding must NOT invoke ctl.onToastDismiss()')

      // 6c. Closing ChangelogDialog without reloading restores the sticky update toast.
      state.dialog.props.onClose()
      state = renderBoth()
      assert.equal(state.dialog, null)
      assert.equal(state.toasts.length, 1, 'sticky update toast must be restored after closing ChangelogDialog')
      assert.equal(toastDismissCount, 0)

      // 6d. Opening ChangelogDialog from Settings -> About while update is pending hides toast & shows Reload button.
      changelogMod.openAppChangelog()
      state = renderBoth()
      assert.ok(state.dialog)
      assert.equal(state.dialog.props.fromUpdateNotice, true, 'Settings -> About changelog shows Reload while update is pending')
      assert.equal(typeof state.dialog.props.onReload, 'function')
      assert.equal(state.toasts.length, 0, 'sticky toast hidden even when opened from Settings -> About')
      assert.equal(toastDismissCount, 0)

      // Closing restores toast again.
      state.dialog.props.onClose()
      state = renderBoth()
      assert.equal(state.toasts.length, 1)

      // 6e. Explicitly closing toast via .toast-close DOES call onToastDismiss and does NOT resurrect after modal close.
      const closeBtn = findAll(state.toasts[0], (n) => n.type === 'button' && n.props?.className?.includes('toast-close'))[0]
      assert.ok(closeBtn)
      closeBtn.props.onClick()
      state = renderBoth()
      assert.equal(state.toasts.length, 0)
      assert.equal(toastDismissCount, 1, 'user clicking .toast-close must notify ctl.onToastDismiss()')

      changelogMod.openAppChangelog()
      state = renderBoth()
      assert.ok(state.dialog)
      assert.equal(state.dialog.props.fromUpdateNotice, true, 'pending update still offers Reload inside ChangelogDialog')
      state.dialog.props.onClose()
      state = renderBoth()
      assert.equal(state.toasts.length, 0, 'closing ChangelogDialog must NOT resurrect a toast the user already dismissed')

      // 6f. New update arriving WHILE ChangelogDialog is open stays hidden until dialog closes.
      // Reset by rolling back version to loaded, then opening ChangelogDialog cleanly.
      window.dispatchEvent(new CustomEvent('corral:version', { detail: '0.4.1' }))
      state = renderBoth()
      changelogMod.openAppChangelog()
      state = renderBoth()
      assert.ok(state.dialog)
      assert.equal(state.dialog.props.fromUpdateNotice, false)
      assert.equal(state.toasts.length, 0)

      window.dispatchEvent(new CustomEvent('corral:version', { detail: '0.4.3' }))
      state = renderBoth()
      assert.equal(state.toasts.length, 0, 'new update arriving while ChangelogDialog is open must NOT overlap dialog')
      assert.equal(state.dialog.props.fromUpdateNotice, true, 'open ChangelogDialog reactively reveals Reload button')

      state.dialog.props.onClose()
      state = renderBoth()
      assert.equal(state.toasts.length, 1, 'deferred update toast appears once ChangelogDialog closes without reloading')

      // 6g. Clicking Reload inside ChangelogDialog with no drafts reloads without flashing toast back.
      changelogMod.openAppChangelog({ fromUpdateNotice: true })
      state = renderBoth()
      assert.equal(state.toasts.length, 0)
      state.dialog.props.onReload()
      state = renderBoth()
      assert.equal(reloadCount, 1)
      assert.equal(state.toasts.length, 0, 'confirmed reload must not restore update toast')
    } finally {
      updateHarness.unmount()
      toastHarness.unmount()
      globalThis.__cdReact = harness.React
    }
  }

  // 7. Static contracts & i18n completeness.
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
