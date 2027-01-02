import assert from 'node:assert/strict'
import { readdirSync, readFileSync, statSync } from 'node:fs'
import path from 'node:path'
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

// ============================================================================
// 1. Static source & CSS z-index hierarchy contracts
// ============================================================================
{
  const srcRoot = fileURLToPath(new URL('../src', import.meta.url))
  const writers = []
  const walk = (dir) => {
    for (const name of readdirSync(dir)) {
      const full = path.join(dir, name)
      if (statSync(full).isDirectory()) walk(full)
      else if (/\.(ts|tsx)$/.test(name)) {
        const text = readFileSync(full, 'utf8')
        if (/document\.title\s*=/.test(text)) {
          writers.push(path.relative(srcRoot, full).replace(/\\/g, '/'))
        }
      }
    }
  }
  walk(srcRoot)
  assert.deepEqual(writers, ['terminal/agents.ts'], 'only terminal/agents.ts may assign document.title')

  const appCss = readRel('../src/styles/app.css')
  const readZ = (rx, label) => {
    const m = appCss.match(rx)
    assert.ok(m, `missing CSS z-index rule for ${label}`)
    return Number(m[1])
  }
  const zBanners = readZ(/\.corrald-global-banners\s*\{[^}]*?z-index:\s*(\d+)/s, '.corrald-global-banners')
  const zScard = readZ(/\.scard-pop\s*\{[^}]*?z-index:\s*(\d+)/s, '.scard-pop')
  const zInpage = readZ(/\.inpage-alerts\s*\{[^}]*?z-index:\s*(\d+)/s, '.inpage-alerts')
  const zOverlay = readZ(/\.overlay\s*\{[^}]*?z-index:\s*(\d+)/s, '.overlay')
  const zMenu = readZ(/\.menu\s*\{[^}]*?z-index:\s*(\d+)/s, '.menu')
  const zListbox = readZ(/\.listbox-select-pop\s*\{[^}]*?z-index:\s*(\d+)/s, '.listbox-select-pop')
  const zToasts = readZ(/\.toasts\s*\{[^}]*?z-index:\s*(\d+)/s, '.toasts')
  const zAlert = readZ(/\.alert-overlay\s*\{[^}]*?z-index:\s*(\d+)/s, '.alert-overlay')
  const zModalToasts = readZ(/html\.modal-open\s+\.toasts\s*\{[^}]*?z-index:\s*(\d+)/s, 'html.modal-open .toasts')
  const zStatusBand = readZ(/\.status-bar-band\s*\{[^}]*?z-index:\s*(\d+)/s, '.status-bar-band')

  assert.ok(zBanners < zScard, `corrald-global-banners (${zBanners}) < scard-pop (${zScard})`)
  assert.ok(zScard < zInpage, `scard-pop (${zScard}) < inpage-alerts (${zInpage})`)
  assert.ok(zInpage < zOverlay, `inpage-alerts (${zInpage}) must sit below .overlay (${zOverlay})`)
  assert.ok(zOverlay < zMenu, `.overlay (${zOverlay}) < .menu (${zMenu})`)
  assert.ok(zMenu < zListbox, `.menu (${zMenu}) < .listbox-select-pop (${zListbox})`)
  assert.ok(zListbox < zToasts, `.listbox-select-pop (${zListbox}) < .toasts (${zToasts})`)
  assert.ok(zToasts < zAlert, `.toasts (${zToasts}) < .alert-overlay (${zAlert})`)
  assert.ok(zAlert < zModalToasts, `.alert-overlay (${zAlert}) < html.modal-open .toasts (${zModalToasts})`)
  assert.ok(zModalToasts < zStatusBand, `html.modal-open .toasts (${zModalToasts}) < .status-bar-band (${zStatusBand})`)
  assert.match(appCss, /html\.modal-open\s+\.inpage-alerts\s*\{[^}]*pointer-events:\s*none/s)

  const noticesSrc = readRel('../src/components/CorraldUpdateNotices.tsx')
  assert.match(
    noticesSrc,
    /const dismissSuccessToastsForChangelog =/,
    'CorraldUpdateNotices centralizes clearing matching success update toasts when changelog opens',
  )
  assert.match(
    noticesSrc,
    /CORRALD_CHANGELOG_OPENED_EVENT/,
    'CorraldUpdateNotices listens for external changelog-open notifications',
  )
  const corraldSectionSrc = readRel('../src/components/CorraldSection.tsx')
  assert.match(
    corraldSectionSrc,
    /notifyCorraldChangelogOpened\(\{ hostId, version:/,
    'CorraldSection notifies CorraldUpdateNotices when opening release notes from host edit page',
  )

  // P2-1: InPageAlerts subscribes to modal backdrop state and pauses auto-dismiss while a modal is open.
  const inPageSrc = readRel('../src/components/InPageAlerts.tsx')
  assert.match(inPageSrc, /subscribeModalBackdrop/, 'InPageAlerts must subscribe to modal backdrop state')
  assert.match(inPageSrc, /modalOpen,/, 'InPageAlerts must pass modalOpen to shouldPauseAutoDismiss')

  // P2-2: Async push-subscription offer & background push sync toasts are marked background: true.
  const agentsChatSrc = readRel('../src/pages/AgentsChat.tsx')
  const terminalSrc = readRel('../src/pages/Terminal.tsx')
  const appSrcCheck = readRel('../src/app.tsx')
  assert.match(agentsChatSrc, /t\('push\.offer'\)[\s\S]*?\{\s*background:\s*true\s*\}/, 'AgentsChat push offer toast marks background: true')
  assert.match(terminalSrc, /t\('push\.offer'\)[\s\S]*?\{\s*background:\s*true\s*\}/, 'Terminal push offer toast marks background: true')
  assert.match(appSrcCheck, /t\('push\.syncFailed'\),\s*true,\s*undefined,\s*\{\s*background:\s*true\s*\}/, 'App PushSync failure toast marks background: true')

  // P2-4: Internal sub-tabs in Admin, Settings, and HostEdit update scoped window titles & clean up on unmount.
  const adminSrc = readRel('../src/pages/Admin.tsx')
  const settingsSrc = readRel('../src/pages/Settings.tsx')
  const hostEditSrc = readRel('../src/pages/HostEdit.tsx')
  assert.match(adminSrc, /setScopedLocationTitle\('admin', usersTabTitle\)/, 'AdminUsersPage syncs sub-tab window title')
  assert.match(adminSrc, /setScopedLocationTitle\('admin', auditTabTitle\)/, 'AdminAuditPage syncs sub-tab window title')
  assert.match(settingsSrc, /setScopedLocationTitle\('settings', workbenchWindowTitle\)/, 'SettingsWorkbench syncs category/subpage window title')
  assert.match(settingsSrc, /setScopedLocationTitle\('settings', mobileWindowTitle\)/, 'MobileSettingsPage syncs category/subpage window title')
  assert.match(hostEditSrc, /setScopedLocationTitle\('hosts', hostEditTitle\)/, 'HostEditPage syncs connection/tools tab window title')

  // P2-5: Standalone narrow-viewport TerminalPage passes full sessions list to sessionWhich for same-host numbering.
  assert.match(
    terminalSrc,
    /const titleSessions = sessions \?\? sharedFeed\.sessions \?\? \(info \? \[info\] : \[\]\)/,
    'TerminalPage uses full sessions list when computing narrow-screen standalone window title',
  )
}

// ============================================================================
// 2. Split-pane toast anchor geometry & modal-open background toast suppression
// ============================================================================
const storageMap = new Map()
globalThis.localStorage = {
  getItem: (k) => (storageMap.has(k) ? storageMap.get(k) : null),
  setItem: (k, v) => storageMap.set(k, String(v)),
  removeItem: (k) => storageMap.delete(k),
}
const winListeners = new Map()
const docListeners = new Map()
const htmlClasses = new Set()
const moCallbacks = []
globalThis.MutationObserver = class FakeMutationObserver {
  constructor(cb) {
    this.cb = cb
  }
  observe() {
    moCallbacks.push(this.cb)
  }
  disconnect() {
    const i = moCallbacks.indexOf(this.cb)
    if (i >= 0) moCallbacks.splice(i, 1)
  }
}
const triggerHtmlClassChange = () => {
  for (const cb of [...moCallbacks]) cb([], null)
}
let fakeTitle = ''
globalThis.window = {
  addEventListener: (type, fn) => {
    let set = winListeners.get(type)
    if (!set) {
      set = new Set()
      winListeners.set(type, set)
    }
    set.add(fn)
  },
  removeEventListener: (type, fn) => winListeners.get(type)?.delete(fn),
  dispatchEvent: (ev) => {
    for (const fn of [...(winListeners.get(ev.type) ?? [])]) fn(ev)
    return true
  },
}
Object.defineProperty(globalThis, 'navigator', {
  value: { language: 'en', setAppBadge: () => Promise.resolve(), clearAppBadge: () => Promise.resolve() },
  configurable: true,
  writable: true,
})
globalThis.document = {
  get title() {
    return fakeTitle
  },
  set title(v) {
    fakeTitle = v
  },
  visibilityState: 'visible',
  documentElement: {
    lang: 'en',
    classList: {
      add: (c) => {
        htmlClasses.add(c)
        triggerHtmlClassChange()
      },
      remove: (c) => {
        htmlClasses.delete(c)
        triggerHtmlClassChange()
      },
      contains: (c) => htmlClasses.has(c),
    },
  },
  addEventListener: (type, fn) => {
    let set = docListeners.get(type)
    if (!set) {
      set = new Set()
      docListeners.set(type, set)
    }
    set.add(fn)
  },
  removeEventListener: (type, fn) => docListeners.get(type)?.delete(fn),
  dispatchEvent: (ev) => {
    for (const fn of [...(docListeners.get(ev.type) ?? [])]) fn(ev)
  },
}

const i18nMod = await import(toDataUrl(readRel('../src/i18n.ts')))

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

function textOf(node) {
  if (node == null) return ''
  if (typeof node === 'string' || typeof node === 'number') return String(node)
  if (Array.isArray(node)) return node.map(textOf).join('')
  if (typeof node === 'object' && node.props?.children) return textOf(node.props.children)
  return ''
}

const rawUiSrc = readRel('../src/components/ui.tsx')
const transformedUi = rawUiSrc
  .replace(
    /^import \{[^}]+\} from 'react'\r?\n/m,
    'const React = globalThis.__noReact;\nconst { cloneElement, createContext, isValidElement, useCallback, useContext, useEffect, useId, useLayoutEffect, useRef, useState } = React;\n',
  )
  .replace(/^import \{ createPortal \} from 'react-dom'\r?\n/m, 'const createPortal = (node) => node;\n')
  .replace(
    /^import \{[^}]+\} from 'lucide-react'\r?\n/m,
    'const Check = () => null, ChevronLeft = () => null, ChevronRight = () => null, CircleAlert = () => null, CircleCheck = () => null, CircleHelp = () => null, Copy = () => null, Info = () => null, TriangleAlert = () => null, X = () => null;\n',
  )
  .replace(/^import \{ errorText \} from '\.\.\/api'\r?\n/m, 'const errorText = (e) => String(e);\n')
  .replace(/^import \{ subscribeLang, t \} from '\.\.\/i18n'\r?\n/m, 'const { subscribeLang, t } = globalThis.__noI18n;\n')
  .replace(/^import \{ isPlainPrimaryClick \} from '\.\.\/linkPolicy'\r?\n/m, 'const isPlainPrimaryClick = () => true;\n')
  .replace(/^import \{ refreshChromeColor \} from '\.\.\/prefs'\r?\n/m, 'const refreshChromeColor = () => {};\n')
  .replace(/^import \{ AppLink \} from '\.\/AppLink'\r?\n/m, "const AppLink = (props) => React.createElement('a', props, props.children);\n")
  .replace(/^import \{[^}]+\} from '\.\/popoverScroll'\r?\n/m, () => readRel('../src/components/popoverScroll.ts').replace(/^export /gm, '') + '\n')

const harness = createReactHarness()
globalThis.__noReact = harness.React
globalThis.__noI18n = i18nMod
const uiMod = await import(toDataUrl(transformedUi, true))

// 2a. computeConvoToastAnchor across single, side-by-side split, split + right drawer, stacked split, and phone.
{
  const mkRect = (left, top, width, height) => ({
    left,
    top,
    width,
    height,
    right: left + width,
    bottom: top + height,
  })
  const vp1440 = { vw: 1440, vvTop: 0, vvH: 900, vvBottom: 900 }

  // Single pane: rail 52px on left -> body 52..1440 -> center = 746.
  const single = uiMod.computeConvoToastAnchor(
    [mkRect(52, 82, 1388, 690)],
    [mkRect(52, 0, 1388, 38), mkRect(52, 38, 1388, 44)],
    [mkRect(52, 772, 1388, 102)],
    vp1440,
  )
  assert.equal(single.centerX, 746)
  assert.equal(single.topBottom, 82)
  assert.equal(single.safeBottom, 764)

  // Side-by-side split: left pane 52..742 (center 397), right pane 750..1440 (center 1095).
  // Union is 52..1440 -> center MUST be 746 (centered across full workspace, NOT 397 on left pane!).
  const split = uiMod.computeConvoToastAnchor(
    [mkRect(52, 82, 690, 690), mkRect(750, 82, 690, 690)],
    [
      mkRect(52, 0, 690, 38),
      mkRect(52, 38, 690, 44),
      mkRect(750, 0, 690, 38),
      mkRect(750, 38, 690, 44),
      mkRect(750, 82, 690, 28), // right pane has lineage bar pushing top bar down to 110
    ],
    [mkRect(52, 760, 690, 114), mkRect(750, 772, 690, 102)],
    vp1440,
  )
  assert.equal(split.centerX, 746, 'split-pane toast must center across horizontal union of all visible panes')
  assert.equal(split.topBottom, 110, 'split-pane toast must clear the tallest visible top bar across both panes')
  assert.equal(split.safeBottom, 752, 'split-pane toast must clear the highest visible composer dock')

  // Side-by-side split with open right drawer (width 360 -> panes occupy 52..1080 -> center 566).
  const splitDrawer = uiMod.computeConvoToastAnchor(
    [mkRect(52, 82, 510, 690), mkRect(570, 82, 510, 690)],
    [mkRect(52, 38, 510, 44), mkRect(570, 38, 510, 44)],
    [mkRect(52, 772, 510, 102), mkRect(570, 772, 510, 102)],
    vp1440,
  )
  assert.equal(splitDrawer.centerX, 566)

  // Stacked vertical split (tablet portrait 820x1180): bottom pane's convo-bar at y=600 (> 45% of 1180=531) must NOT push topBottom down.
  const stacked = uiMod.computeConvoToastAnchor(
    [mkRect(52, 84, 768, 420), mkRect(52, 644, 768, 420)],
    [mkRect(52, 40, 768, 44), mkRect(52, 600, 768, 44)],
    [mkRect(52, 504, 768, 96), mkRect(52, 1064, 768, 90)],
    { vw: 820, vvTop: 0, vvH: 1180, vvBottom: 1180 },
  )
  assert.equal(stacked.topBottom, 84, 'lower stacked pane bar must not push top-anchored toast down')
  assert.equal(stacked.centerX, 436)

  // Phone narrow viewport (390px): union width < 360 yields undefined (CSS left: 50%).
  const narrow = uiMod.computeConvoToastAnchor(
    [mkRect(20, 48, 350, 680)],
    [mkRect(0, 0, 390, 48)],
    [mkRect(0, 728, 390, 96)],
    { vw: 390, vvTop: 0, vvH: 844, vvBottom: 844 },
  )
  assert.equal(narrow.centerX, undefined)
}

// 2b. ToastProvider suspends sticky & notice background toasts while modal-open is active,
//     keeps transient feedback visible, pauses timers, defers onShown, and restores on close.
{
  let fakeNow = 0
  let nextTimerId = 1
  const timers = new Map()
  const origSetTimeout = globalThis.setTimeout
  const origClearTimeout = globalThis.clearTimeout
  const origDateNow = Date.now
  globalThis.setTimeout = (fn, ms = 0) => {
    const id = nextTimerId++
    timers.set(id, { at: fakeNow + Math.max(0, ms), fn })
    return id
  }
  globalThis.clearTimeout = (id) => timers.delete(id)
  Date.now = () => fakeNow
  const advance = (ms) => {
    const target = fakeNow + ms
    while (true) {
      let earliest = null
      for (const [id, entry] of timers.entries()) {
        if (entry.at <= target && (!earliest || entry.at < earliest.entry.at)) earliest = { id, entry }
      }
      if (!earliest) break
      timers.delete(earliest.id)
      fakeNow = earliest.entry.at
      earliest.entry.fn()
    }
    fakeNow = target
  }
  const renderToasts = () => {
    const tree = harness.render(uiMod.ToastProvider, { children: null })
    return {
      toast: tree.props.value,
      toasts: findAll(
        tree.props.children,
        (n) => n.type === 'div' && typeof n.props?.className === 'string' && n.props.className.split(' ').includes('toast'),
      ),
    }
  }
  try {
    let r = renderToasts()
    const { toast } = r
    let notice1Shown = 0
    let notice2Shown = 0
    toast('Corral has been updated.', false, { label: 'Reload', run: () => {} }, { sticky: true })
    toast.notice({
      title: 'Helper daemon updated',
      body: '101 · Dec 23 build',
      durationMs: 10000,
      onShown: () => notice1Shown++,
    })
    r = renderToasts()
    assert.equal(r.toasts.length, 2, 'both sticky and notice render when no modal is open')
    assert.equal(notice1Shown, 1)

    // Advance 4s (6s remaining on Helper daemon updated), then open a modal Dialog.
    advance(4000)
    document.documentElement.classList.add('modal-open')
    r = renderToasts()
    assert.equal(r.toasts.length, 0, 'background sticky and notice toasts must hide while modal is open')

    // A transient feedback toast triggered INSIDE the modal must still render!
    toast('Copied to clipboard')
    r = renderToasts()
    assert.equal(r.toasts.length, 1, 'transient action feedback toast renders while modal is open')
    assert.ok(textOf(r.toasts[0]).includes('Copied to clipboard'))

    // P2-2: An async background toast (e.g. push-subscription offer) arriving while a modal is open must stay hidden.
    toast('Turn on notifications?', false, { label: 'Enable', run: () => {} }, { background: true })
    r = renderToasts()
    assert.equal(r.toasts.length, 1, 'background: true toast must not overlap an open modal')

    // A new background notice arriving while modal is open stays hidden and does NOT fire onShown yet.
    toast.notice({
      title: 'Host-2 updated',
      body: '102 · Dec 23 build',
      durationMs: 6000,
      onShown: () => notice2Shown++,
    })
    r = renderToasts()
    assert.equal(r.toasts.length, 1, 'newly arrived background notice stays hidden behind modal')
    assert.equal(notice2Shown, 0, 'deferred background notice must not fire onShown while hidden behind modal')

    // 20s pass while modal stays open: transient toast expires at 2.6s, but suspended notices & background offer do NOT expire!
    advance(20000)
    r = renderToasts()
    assert.equal(r.toasts.length, 0, 'transient toast expires normally')
    assert.equal(notice2Shown, 0, 'background notice still deferred after 20s while modal stays open')

    // Close the modal -> suspended background toasts restore cleanly (up to max 3 visible; 4th waits in queue).
    document.documentElement.classList.remove('modal-open')
    r = renderToasts()
    assert.equal(r.toasts.length, 3, 'suspended background notices restore when modal closes (capped at 3 visible)')
    assert.equal(notice1Shown, 1, 'already-shown notice does not double-fire onShown')
    assert.ok(r.toasts.some((el) => textOf(el).includes('Turn on notifications?')), 'deferred background push offer restores after modal closes')

    advance(5999)
    r = renderToasts()
    assert.equal(r.toasts.length, 3, 'notice1 retains its remaining 6000ms after modal close')
    advance(1)
    r = renderToasts()
    assert.equal(notice2Shown, 1, '4th queued notice promotes and fires onShown once notice1 expires')
    advance(6000)
    r = renderToasts()
    assert.equal(r.toasts.length, 1, 'timed notices and background push offer expire cleanly while sticky remains')
    assert.ok(textOf(r.toasts[0]).includes('Corral has been updated'))

    // P2-1: subscribeModalBackdrop notifies on modal-open transitions and shouldPauseAutoDismiss pauses when modalOpen=true.
    let modalCbCount = 0
    const unsubModal = uiMod.subscribeModalBackdrop(() => modalCbCount++)
    document.documentElement.classList.add('modal-open')
    document.documentElement.classList.remove('modal-open')
    unsubModal()
    assert.equal(modalCbCount, 2, 'subscribeModalBackdrop notifies on modal open and close')

    const inpageLogicMod = await import(toDataUrl(readRel('../src/components/inPageAlertsLogic.ts')))
    assert.equal(
      inpageLogicMod.shouldPauseAutoDismiss({ hovered: false, focused: false, menuOpen: false, modalOpen: true }),
      true,
      'P2-1: shouldPauseAutoDismiss must pause done-alert countdown while a modal is open',
    )
    assert.equal(
      inpageLogicMod.shouldPauseAutoDismiss({ hovered: false, focused: false, menuOpen: false, modalOpen: false }),
      false,
    )

    uiMod.clearAllToasts()
    renderToasts()
  } finally {
    document.documentElement.classList.remove('modal-open')
    globalThis.setTimeout = origSetTimeout
    globalThis.clearTimeout = origClearTimeout
    Date.now = origDateNow
    harness.unmount()
  }
}

// ============================================================================
// 3. Dynamic window title (agents.ts + app.tsx resolveRouteTitle)
// ============================================================================
{
  const sessionNameUrl = toDataUrl(
    readRel('../src/terminal/sessionName.ts').replace("import { t } from '../i18n'", 'const t = (k) => k'),
  )
  const sideStateUrl = toDataUrl(readRel('../src/terminal/sideState.ts'))
  const screenDecorUrl = toDataUrl(readRel('../src/terminal/screenDecor.ts'))
  const wrapWidthUrl = toDataUrl(readRel('../src/terminal/wrapWidth.ts'))
  const askScreenUrl = toDataUrl(
    readRel('../src/terminal/askScreen.ts')
      .replace("'./screenDecor'", `'${screenDecorUrl}'`)
      .replace("'./wrapWidth'", `'${wrapWidthUrl}'`),
  )
  const menuUrl = toDataUrl(readRel('../src/terminal/menu.ts').replace("'./screenDecor'", `'${screenDecorUrl}'`))
  const tmuxRowUrl = toDataUrl(
    readRel('../src/terminal/tmuxRow.ts')
      .replace("import type { HerdrAgent, SessionInfo } from '../api'", '')
      .replace("import { readAskScreen } from './askScreen'", `import { readAskScreen } from '${askScreenUrl}'`)
      .replace("from './menu'", `from '${menuUrl}'`),
  )
  const agentsSrc = readRel('../src/terminal/agents.ts')
    .replace("import { useEffect, useState } from 'react'", 'const useEffect = () => {}; const useState = (v) => [typeof v === "function" ? v() : v, () => {}]')
    .replace("import { api, authGen, onAuthChange, type HerdrAgent, type HerdrSummary, type Host, type SessionInfo, type TmuxSummary } from '../api'", 'const api = () => Promise.resolve([]); const authGen = () => 1; const onAuthChange = () => () => {}')
    .replace(/import\s+\{[^}]*\}\s+from\s+['"]\.\.\/loadRetry['"]/, 'const bindLoadRetryBrowserEvents = () => () => {}; const createLoadRetryController = () => ({ trigger() {}, retryNow() {}, onVisibilityChange() {}, onOnline() {}, markLoaded() {}, reset() {}, cancel() {}, isAutoRetrying: () => false, isFatalStopped: () => false, isInFlight: () => false }); const isRetryableBootError = () => false')
    .replace("import { getPrefs, usePrefs } from '../prefs'", 'const getPrefs = () => ({ notifySubagents: "needs" }); const usePrefs = getPrefs')
    .replace(
      "import { isPushConnected, isPushHostCovered, onPushAgents, onPushStateChange, watchPushHosts } from './pushEvents'",
      'const isPushConnected = () => false; const isPushHostCovered = () => false; const onPushAgents = () => () => {}; const onPushStateChange = () => () => {}; const watchPushHosts = () => () => {}',
    )
    .replace(
      /import\s+\{[^}]*\}\s+from\s+['"]\.\/pushEventsLogic['"]/,
      'const AGENTS_COVER_GAIN_THROTTLE_MS = 2500; const agentsNextPollDelay = () => 3000; const allVisibleHostsCovered = () => false; const createAgentsHintCoalescer = () => ({ trigger() {}, cancel() {} }); const createSessionsFreshness = () => ({ seq: 0, dirtySeq: 0, lastSuccessStartSeq: 0, lastFailed: false }); const markSessionsDirty = (s) => s; const beginSessionsRead = (s) => ({ state: s, startSeq: 1 }); const succeedSessionsRead = (s) => s; const failSessionsRead = (s) => s; const isSessionsListCurrent = () => false; const needsSessionsCatchUp = () => false',
    )
    .replace("from './sessionName'", `from '${sessionNameUrl}'`)
    .replace("from './sideState'", `from '${sideStateUrl}'`)
    .replace("from './tmuxRow'", `from '${tmuxRowUrl}'`)

  const agentsMod = await import(toDataUrl(agentsSrc))

  assert.equal(agentsMod.formatWindowTitle(null, null), 'Corral')
  assert.equal(agentsMod.formatWindowTitle(0, null), 'Corral')
  assert.equal(agentsMod.formatWindowTitle(2, null), '(2) Corral')
  assert.equal(agentsMod.formatWindowTitle(null, 'Corral'), 'Corral')
  assert.equal(agentsMod.formatWindowTitle(null, 'Corral Dev'), 'Corral Dev — Corral')
  assert.equal(agentsMod.formatWindowTitle(3, 'Corral Dev'), '(3) Corral Dev — Corral')
  const longTitle = 'A'.repeat(80)
  const formattedLong = agentsMod.formatWindowTitle(null, longTitle)
  assert.equal(formattedLong, `${'A'.repeat(59)}… — Corral`)

  // Default waitingTitle without location preserves backward compatibility.
  agentsMod.waitingTitle(2)
  assert.equal(fakeTitle, '(2) Corral')
  agentsMod.waitingTitle(0)
  assert.equal(fakeTitle, 'Corral')

  // Route + scoped detail coordination: split focus switch, rename, terminal switch, logout.
  agentsMod.setRouteLocationTitle('agents', 'Agents')
  assert.equal(fakeTitle, 'Agents — Corral')
  agentsMod.setScopedLocationTitle('agents', 'Corral Dev')
  assert.equal(fakeTitle, 'Corral Dev — Corral')
  // Focus switches to right split pane.
  agentsMod.setScopedLocationTitle('agents', 'Model Hub Dev')
  assert.equal(fakeTitle, 'Model Hub Dev — Corral')
  // Waiting count arrives while focused on right split pane.
  agentsMod.waitingTitle(2)
  assert.equal(fakeTitle, '(2) Model Hub Dev — Corral')
  // Navigate to terminal tab: agents scoped title stays cached without polluting terminal title.
  agentsMod.setRouteLocationTitle('terminal', 'Terminals')
  assert.equal(fakeTitle, '(2) Terminals — Corral')
  agentsMod.setScopedLocationTitle('terminal', '101 · default')
  assert.equal(fakeTitle, '(2) 101 · default — Corral')
  // Navigate back to /agents -> instantly restores focused agent title.
  agentsMod.setRouteLocationTitle('agents', 'Agents')
  assert.equal(fakeTitle, '(2) Model Hub Dev — Corral')
  // Close all open conversations -> falls back to route title.
  agentsMod.setScopedLocationTitle('agents', null)
  assert.equal(fakeTitle, '(2) Agents — Corral')
  // Direct setPageLocationTitle(null) clears everything (e.g. sign out).
  agentsMod.setPageLocationTitle(null)
  agentsMod.waitingTitle(null)
  assert.equal(fakeTitle, 'Corral')

  // P2-5: Narrow-screen standalone terminal sessionWhich preserves #1/#2 numbering when given full session list.
  const sessionNameRealMod = await import(
    toDataUrl(
      readRel('../src/terminal/sessionName.ts').replace(
        "import { t } from '../i18n'",
        'const t = (k, p) => (k === "tabs.shellN" ? `Shell ${p.n}` : k === "tabs.shell" ? "Shell" : k)',
      ),
    ),
  )
  const plain1 = { id: 'p1', host_id: 10, host_name: '101', persistence: 'none', created_at: 100 }
  const plain2 = { id: 'p2', host_id: 10, host_name: '101', persistence: 'none', created_at: 200 }
  assert.equal(sessionNameRealMod.sessionWhich(plain2, [plain1, plain2]), 'Shell 2', 'P2-5: full session list preserves plain shell numbering')
  assert.equal(sessionNameRealMod.sessionWhich(plain1, [plain1, plain2]), 'Shell 1')

  // Verify resolveRouteTitle from app.tsx in both en and zh-CN.
  const appSrc = readRel('../src/app.tsx')
  const fnMatch = appSrc.match(/export function resolveRouteTitle[\s\S]*?\n\}/)
  assert.ok(fnMatch, 'app.tsx must export resolveRouteTitle')
  const matchSrc = readRel('../src/router.ts').match(/export function match\([\s\S]*?\n\}/)?.[0]
  assert.ok(matchSrc, 'router.ts must export match')
  const routePolicySrc = readRel('../src/routePolicy.ts')
  const routeTitleMod = await import(toDataUrl(`${routePolicySrc}\n${matchSrc}\n${fnMatch[0]}`))

  for (const [lang, expected] of [
    [
      'en',
      {
        hosts: 'Hosts',
        agents: 'Agents',
        terminals: 'Terminals',
        keys: 'Keys',
        settings: 'Settings',
        audit: 'Audit log',
        refusals: 'Answer card refusals',
        fallbacks: 'Terminal fallbacks',
      },
    ],
    [
      'zh-CN',
      {
        hosts: '主机',
        agents: '智能体',
        terminals: '终端',
        keys: '密钥',
        settings: '设置',
        audit: '审计日志',
        refusals: '回答卡片拒绝记录',
        fallbacks: '退回终端记录',
      },
    ],
  ]) {
    i18nMod.setLang(lang)
    assert.deepEqual(routeTitleMod.resolveRouteTitle('/login', '', false, i18nMod.t), { scope: null, title: null })
    assert.deepEqual(routeTitleMod.resolveRouteTitle('/hosts', '', true, i18nMod.t), { scope: 'hosts', title: expected.hosts })
    assert.deepEqual(routeTitleMod.resolveRouteTitle('/', '', true, i18nMod.t), { scope: 'agents', title: expected.agents })
    assert.deepEqual(routeTitleMod.resolveRouteTitle('/', '', true, i18nMod.t, 'hosts'), { scope: 'hosts', title: expected.hosts })
    assert.deepEqual(routeTitleMod.resolveRouteTitle('/agents', '', true, i18nMod.t), { scope: 'agents', title: expected.agents })
    assert.deepEqual(routeTitleMod.resolveRouteTitle('/t', '', true, i18nMod.t), { scope: 'terminal', title: expected.terminals })
    assert.deepEqual(routeTitleMod.resolveRouteTitle('/t/sess-1', '', true, i18nMod.t), { scope: 'terminal', title: expected.terminals })
    assert.deepEqual(routeTitleMod.resolveRouteTitle('/keys', '', true, i18nMod.t), { scope: 'keys', title: expected.keys })
    assert.deepEqual(routeTitleMod.resolveRouteTitle('/settings', '', true, i18nMod.t), { scope: 'settings', title: expected.settings })
    assert.deepEqual(routeTitleMod.resolveRouteTitle('/admin/audit', '', true, i18nMod.t), { scope: 'admin', title: expected.audit })
    assert.deepEqual(routeTitleMod.resolveRouteTitle('/admin/audit', '?tab=refusals', true, i18nMod.t), { scope: 'admin', title: expected.refusals })
    assert.deepEqual(routeTitleMod.resolveRouteTitle('/admin/audit', '?tab=fallbacks', true, i18nMod.t), { scope: 'admin', title: expected.fallbacks })
  }
}

console.log('test-notion-overlays: all unit & contract tests passed')
