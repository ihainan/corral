import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readRel = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

// Load real i18n module to verify both zh-CN and en close labels and cross-tab storage sync.
const storageMap = new Map()
globalThis.localStorage = {
  getItem: (k) => (storageMap.has(k) ? storageMap.get(k) : null),
  setItem: (k, v) => {
    storageMap.set(k, String(v))
  },
  removeItem: (k) => {
    storageMap.delete(k)
  },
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
  },
}
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
const docListeners = new Map()
globalThis.document = {
  documentElement: { lang: 'zh-CN' },
  visibilityState: 'visible',
  addEventListener: (type, fn) => {
    let set = docListeners.get(type)
    if (!set) {
      set = new Set()
      docListeners.set(type, set)
    }
    set.add(fn)
  },
  removeEventListener: (type, fn) => {
    docListeners.get(type)?.delete(fn)
  },
  dispatchEvent: (ev) => {
    for (const fn of [...(docListeners.get(ev.type) ?? [])]) fn(ev)
  },
}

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

const i18nMod = await import(toDataUrl(readRel('../src/i18n.ts')))
const { getLang, setLang, subscribeLang, t } = i18nMod
const docLinksMod = await import(toDataUrl(readRel('../src/lib/docLinks.ts')))

// Minimal deterministic React runtime + fake timer scheduler for executing ToastProvider directly.
function createReactHarness() {
  const slots = []
  let idx = 0
  let pendingLayoutEffects = []
  let pendingEffects = []

  const depsChanged = (prev, next) =>
    !prev || !next || prev.length !== next.length || next.some((d, j) => !Object.is(d, prev[j]))

  const flushList = (list) => {
    for (const entry of list) {
      if (typeof entry.cleanup === 'function') {
        try {
          entry.cleanup()
        } catch {
          /* ignore */
        }
        entry.cleanup = undefined
      }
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
    useContext(ctx) {
      return ctx._value
    },
    useState(init) {
      const i = idx++
      if (!(i in slots)) slots[i] = typeof init === 'function' ? init() : init
      const setState = (next) => {
        slots[i] = typeof next === 'function' ? next(slots[i]) : next
      }
      return [slots[i], setState]
    },
    useRef(init) {
      const i = idx++
      if (!(i in slots)) slots[i] = { current: init }
      return slots[i]
    },
    useCallback(fn, deps) {
      const i = idx++
      const prev = slots[i]
      if (!prev || depsChanged(prev.deps, deps)) {
        slots[i] = { fn, deps: deps ? [...deps] : null }
      }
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
      const le = pendingLayoutEffects
      const pe = pendingEffects
      pendingLayoutEffects = []
      pendingEffects = []
      flushList(le)
      flushList(pe)
      return tree
    },
    unmount() {
      for (const s of slots) {
        if (s && typeof s.cleanup === 'function') {
          s.cleanup()
          s.cleanup = undefined
        }
      }
    },
  }
}

function createFakeClock() {
  let now = 0
  let nextTimerId = 1
  const timers = new Map()
  return {
    now: () => now,
    setTimeout(fn, ms = 0) {
      const id = nextTimerId++
      timers.set(id, { at: now + Math.max(0, ms), fn })
      return id
    },
    clearTimeout(id) {
      timers.delete(id)
    },
    advance(ms) {
      const target = now + ms
      while (true) {
        let earliest = null
        for (const [id, entry] of timers.entries()) {
          if (entry.at <= target && (!earliest || entry.at < earliest.entry.at)) {
            earliest = { id, entry }
          }
        }
        if (!earliest) break
        timers.delete(earliest.id)
        now = earliest.entry.at
        earliest.entry.fn()
      }
      now = target
    },
    pendingCount: () => timers.size,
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
    'const React = globalThis.__stReact;\nconst { cloneElement, createContext, isValidElement, useCallback, useContext, useEffect, useId, useLayoutEffect, useRef, useState } = React;\n',
  )
  .replace(/^import \{ createPortal \} from 'react-dom'\r?\n/m, 'const createPortal = (node) => node;\n')
  .replace(
    /^import \{[^}]+\} from 'lucide-react'\r?\n/m,
    'const Check = () => null, ChevronLeft = () => null, ChevronRight = () => null, CircleAlert = () => null, CircleCheck = () => null, CircleHelp = () => null, Copy = () => null, Info = () => null, TriangleAlert = () => null, X = () => null;\n',
  )
  .replace(/^import \{ errorText \} from '\.\.\/api'\r?\n/m, 'const errorText = (e) => String(e);\n')
  .replace(/^import \{ subscribeLang, t \} from '\.\.\/i18n'\r?\n/m, 'const { subscribeLang, t } = globalThis.__stI18n;\n')
  .replace(/^import \{ isPlainPrimaryClick \} from '\.\.\/linkPolicy'\r?\n/m, 'const isPlainPrimaryClick = () => true;\n')
  .replace(/^import \{ refreshChromeColor \} from '\.\.\/prefs'\r?\n/m, 'const refreshChromeColor = () => {};\n')
  .replace(/^import \{ AppLink \} from '\.\/AppLink'\r?\n/m, "const AppLink = (props) => React.createElement('a', props, props.children);\n")
  // (The real dismissal rule, inlined: a data: module cannot import a sibling file.)
  .replace(/^import \{ shouldCloseOnScroll \} from '\.\/popoverScroll'\r?\n/m, () => readRel('../src/components/popoverScroll.ts').replace(/^export /gm, '') + '\n')

const harness = createReactHarness()
globalThis.__stReact = harness.React
globalThis.__stI18n = { subscribeLang, t }

const { ToastProvider, appendToastItem, clearAllToasts, clipToastsToHeight, replaceToastItem, selectHeightFittedToasts } = await import(toDataUrl(transformedUi, true))

const origSetTimeout = globalThis.setTimeout
const origClearTimeout = globalThis.clearTimeout
const origDateNow = Date.now
const clock = createFakeClock()
globalThis.setTimeout = clock.setTimeout
globalThis.clearTimeout = clock.clearTimeout
Date.now = clock.now

function renderProvider() {
  const tree = harness.render(ToastProvider, { children: null })
  const container = findAll(
    tree.props.children,
    (n) => n.type === 'div' && typeof n.props?.className === 'string' && n.props.className.split(' ').includes('toasts'),
  )[0]
  const toasts = findAll(
    tree.props.children,
    (n) => n.type === 'div' && typeof n.props?.className === 'string' && n.props.className.split(' ').includes('toast'),
  )
  return { toast: tree.props.value, container, toasts }
}

function renderToasts() {
  return renderProvider().toasts
}

// Advance fake clock in steps while re-rendering after timer callbacks (just like React commits setState).
function advanceAndRender(ms) {
  const target = clock.now() + ms
  while (clock.now() < target) {
    const before = clock.now()
    clock.advance(Math.min(1, target - before))
    // Fast path: advance directly to next timer boundary via clock.advance
    break
  }
  return renderProvider()
}

try {
  // Initial mount to obtain the toast function from ToastCtx.Provider.
  setLang('zh-CN')
  const { toast, toasts: initialToasts } = renderProvider()
  assert.equal(initialToasts.length, 0)
  assert.equal(typeof toast, 'function')

  // 1. Sticky toast stays visible past 12s (and 60s), renders close button with localized aria-label.
  let reloaded = 0
  toast(t('app.updated'), false, { label: t('app.reload'), run: () => reloaded++ }, { sticky: true })
  renderToasts()
  assert.equal(clock.pendingCount(), 0, 'sticky toast must not schedule an auto-dismiss timer')

  clock.advance(12000)
  let toasts = renderToasts()
  assert.equal(toasts.length, 1, 'sticky toast must still be visible at 12s')
  assert.ok(toasts[0].props.className.includes('is-sticky'), 'sticky toast carries is-sticky class')
  assert.ok(toasts[0].props.className.includes('has-action'), 'sticky toast with action carries has-action class')

  clock.advance(60000)
  toasts = renderToasts()
  assert.equal(toasts.length, 1, 'sticky toast must still be visible well past 12s')

  const closeBtnsZh = findAll(toasts[0], (n) => n.type === 'button' && n.props?.className?.includes('toast-close'))
  assert.equal(closeBtnsZh.length, 1, 'sticky toast must render a close icon button')
  assert.equal(closeBtnsZh[0].props['aria-label'], '关闭')

  // English aria-label check.
  setLang('en')
  toasts = renderToasts()
  const closeBtnsEn = findAll(toasts[0], (n) => n.type === 'button' && n.props?.className?.includes('toast-close'))
  assert.equal(closeBtnsEn[0].props['aria-label'], 'Close')
  setLang('zh-CN')

  // 2. Three (and more) normal toasts arriving after a sticky toast must not evict the sticky toast
  //    or already-visible items; the 3rd & 4th wait in queue and promote once earlier items expire.
  toast('normal-1')
  toast('normal-2')
  toasts = renderToasts()
  assert.equal(toasts.length, 3, 'visible stack reaches cap of 3 (sticky + normal-1 + normal-2)')
  assert.ok(toasts.some((el) => textOf(el).includes(t('app.updated'))), 'sticky toast stays visible')
  assert.ok(toasts.some((el) => textOf(el).includes('normal-1')) && toasts.some((el) => textOf(el).includes('normal-2')))

  toast('normal-3')
  toast('normal-4')
  toasts = renderToasts()
  assert.equal(toasts.length, 3, 'visible stack stays capped at 3 when normal-3 and normal-4 queue')
  let texts = toasts.map(textOf)
  assert.ok(texts.some((s) => s.includes(t('app.updated'))), 'sticky toast survives subsequent normal toasts')
  assert.ok(texts.some((s) => s.includes('normal-1')) && texts.some((s) => s.includes('normal-2')), 'already-visible items are never unmounted by newly queued items')
  assert.ok(!texts.some((s) => s.includes('normal-3')), 'normal-3 waits in queue until a slot opens')

  // Normal toasts do NOT render a close button, and auto-dismiss after 2.6s; queued items start
  // their own full 2.6s timer only once they become visible.
  const normalEl = toasts.find((el) => textOf(el).includes('normal-1'))
  assert.equal(
    findAll(normalEl, (n) => n.type === 'button' && n.props?.className?.includes('toast-close')).length,
    0,
    'non-sticky toast must not render a close button',
  )
  clock.advance(2600)
  toasts = renderToasts()
  texts = toasts.map(textOf)
  assert.equal(toasts.length, 3, 'normal-3 and normal-4 promote once normal-1 and normal-2 expire')
  assert.ok(texts.some((s) => s.includes('normal-3')) && texts.some((s) => s.includes('normal-4')))
  clock.advance(2599)
  toasts = renderToasts()
  assert.equal(toasts.length, 3, 'promoted normal-3 and normal-4 keep their full 2.6s visible lifetime')
  clock.advance(1)
  toasts = renderToasts()
  assert.equal(toasts.length, 1, 'all normal toasts auto-dismissed while sticky toast remains')
  assert.ok(textOf(toasts[0]).includes(t('app.updated')))

  // 2b. Item 5: Actionable notice is NEVER evicted/unmounted by subsequent short plain toasts.
  let noticeRan = 0
  toast.notice({
    title: '辅助进程已更新到 0.2.0',
    body: '1 台主机',
    action: { label: '更新内容', run: () => noticeRan++ },
  })
  toasts = renderToasts()
  assert.equal(toasts.length, 2, 'sticky + actionable notice visible')
  toast('plain-a')
  toast('plain-b')
  toast('plain-c')
  toasts = renderToasts()
  assert.equal(toasts.length, 3, 'stack stays capped at 3')
  assert.ok(toasts.some((el) => textOf(el).includes(t('app.updated'))), 'sticky toast stays visible')
  assert.ok(toasts.some((el) => el.props.className.includes('is-notice')), 'actionable notice is NEVER evicted by short plain toasts')
  assert.ok(toasts.some((el) => textOf(el).includes('plain-a')), 'plain-a takes the 3rd slot while plain-b/c wait')
  assert.ok(!toasts.some((el) => textOf(el).includes('plain-b')), 'plain-b waits in queue instead of evicting actionable notice')
  // After 2.6s plain-a expires and plain-b promotes while actionable notice stays continuously mounted.
  clock.advance(2600)
  toasts = renderToasts()
  assert.equal(toasts.length, 3)
  assert.ok(toasts.some((el) => el.props.className.includes('is-notice')), 'actionable notice remains mounted continuously')
  assert.ok(toasts.some((el) => textOf(el).includes('plain-b')), 'plain-b promoted into freed slot')
  clock.advance(2600)
  toasts = renderToasts()
  assert.ok(toasts.some((el) => textOf(el).includes('plain-c')), 'plain-c promoted into freed slot')
  clock.advance(2600)
  toasts = renderToasts()
  assert.equal(toasts.length, 2, 'sticky + actionable notice remain after short toasts finish')
  const noticeEl = toasts.find((el) => el.props.className.includes('is-notice'))
  assert.ok(noticeEl, 'notice renders inside the unified .toast stack with is-notice class')
  const noticeActionBtn = findAll(noticeEl, (n) => n.type === 'button' && n.props?.className?.includes('toast-action'))[0]
  assert.ok(noticeActionBtn, 'notice action uses unified .toast-action button')
  assert.equal(
    findAll(noticeEl, (n) => n.type === 'button' && n.props?.className?.includes('toast-close')).length,
    1,
    'notice renders unified .toast-close button',
  )
  noticeActionBtn.props.onClick()
  assert.equal(noticeRan, 1, 'notice action callback runs on click')
  toasts = renderToasts()
  assert.equal(toasts.length, 1, 'clicking notice action dismisses notice while sticky remains')

  // 3. Clicking the close button dismisses the sticky toast immediately without invoking its action.
  const closeBtn = findAll(toasts[0], (n) => n.type === 'button' && n.props?.className?.includes('toast-close'))[0]
  closeBtn.props.onClick()
  assert.equal(renderToasts().length, 0, 'sticky toast disappears after clicking close')
  assert.equal(reloaded, 0, 'closing sticky toast must not invoke action')

  // 3b. Item 1: 4 failure notices arriving together — queued 4th does NOT expire before shown,
  //     and onShown fires only once each notice actually becomes visible.
  const shownFailureIds = []
  for (let i = 1; i <= 4; i++) {
    toast.notice({
      title: `Host-${i} update failed`,
      body: '0.1.9 -> 0.2.0',
      error: true,
      onShown: () => shownFailureIds.push(i),
    })
  }
  toasts = renderToasts()
  assert.equal(toasts.length, 3, 'first 3 failure notices become visible immediately')
  assert.deepEqual(shownFailureIds, [1, 2, 3], 'only the 3 actually visible notices fire onShown')
  clock.advance(5999)
  toasts = renderToasts()
  assert.equal(toasts.length, 3, 'first 3 failure notices still visible at 5999ms')
  assert.deepEqual(shownFailureIds, [1, 2, 3], 'queued 4th notice still not marked shown before becoming visible')
  clock.advance(1)
  toasts = renderToasts()
  assert.equal(toasts.length, 1, '4th failure notice promotes into view when first 3 expire at 6000ms')
  assert.ok(textOf(toasts[0]).includes('Host-4'), '4th failure notice is rendered')
  assert.deepEqual(shownFailureIds, [1, 2, 3, 4], '4th failure notice fires onShown only once visible')
  clock.advance(5999)
  toasts = renderToasts()
  assert.equal(toasts.length, 1, '4th failure notice gets its full 6000ms visible lifetime')
  clock.advance(1)
  assert.equal(renderToasts().length, 0, '4th failure notice expires at 12000ms')

  // 3c. Item 1: 8 error notices in a single burst are NEVER silently dropped by queue cap.
  const burstShown = []
  for (let i = 1; i <= 8; i++) {
    toast.notice({
      title: `BurstFail-${i}`,
      body: 'failed',
      error: true,
      onShown: () => burstShown.push(i),
    })
  }
  renderToasts()
  assert.deepEqual(burstShown, [1, 2, 3])
  clock.advance(6000)
  renderToasts()
  assert.deepEqual(burstShown, [1, 2, 3, 4, 5, 6])
  clock.advance(6000)
  renderToasts()
  assert.deepEqual(burstShown, [1, 2, 3, 4, 5, 6, 7, 8], 'all 8 error notices must be shown without silent drops')
  clock.advance(6000)
  assert.equal(renderToasts().length, 0)

  // 3d. Item 1: Hover and focus pause visible auto-dismiss timers and resume remaining time.
  toast.notice({ title: 'Hover pause test', body: 'body', durationMs: 6000 })
  let rendered = renderProvider()
  assert.equal(rendered.toasts.length, 1)
  clock.advance(2500)
  rendered = renderProvider()
  assert.equal(rendered.toasts.length, 1)
  assert.equal(typeof rendered.container.props.onMouseEnter, 'function', '.toasts must attach hover pause handler')
  rendered.container.props.onMouseEnter()
  rendered = renderProvider()
  clock.advance(20000)
  rendered = renderProvider()
  assert.equal(rendered.toasts.length, 1, 'hovered toast stack must pause auto-dismiss timers')
  rendered.container.props.onMouseLeave()
  rendered = renderProvider()
  clock.advance(3499)
  assert.equal(renderToasts().length, 1, 'remaining 3500ms resumes cleanly after mouse leave')
  clock.advance(1)
  assert.equal(renderToasts().length, 0, 'toast expires after remaining time completes')

  toast.notice({ title: 'Focus pause test', body: 'body', durationMs: 6000 })
  rendered = renderProvider()
  clock.advance(2000)
  assert.equal(typeof rendered.container.props.onFocus, 'function', '.toasts must attach focus pause handler')
  rendered.container.props.onFocus()
  rendered = renderProvider()
  clock.advance(20000)
  assert.equal(renderToasts().length, 1, 'focused toast stack must pause auto-dismiss timers')
  rendered.container.props.onBlur({ currentTarget: { contains: () => false }, relatedTarget: null })
  rendered = renderProvider()
  clock.advance(3999)
  assert.equal(renderToasts().length, 1, 'remaining 4000ms resumes cleanly after blur')
  clock.advance(1)
  assert.equal(renderToasts().length, 0)

  // 3e. Item 5: 4th sticky toast waits in queue instead of evicting the 1st sticky toast.
  for (let i = 1; i <= 4; i++) {
    toast(`sticky-${i}`, false, undefined, { sticky: true })
  }
  toasts = renderToasts()
  assert.equal(toasts.length, 3)
  assert.ok(toasts.some((el) => textOf(el).includes('sticky-1')), 'sticky-1 is never evicted by sticky-4')
  assert.ok(!toasts.some((el) => textOf(el).includes('sticky-4')), 'sticky-4 waits in queue')
  findAll(toasts[0], (n) => n.type === 'button' && n.props?.className?.includes('toast-close'))[0].props.onClick()
  toasts = renderToasts()
  assert.equal(toasts.length, 3)
  assert.ok(toasts.some((el) => textOf(el).includes('sticky-4')), 'sticky-4 promotes once a sticky slot frees')
  for (let k = 0; k < 3; k++) {
    toasts = renderToasts()
    findAll(toasts[0], (n) => n.type === 'button' && n.props?.className?.includes('toast-close'))[0].props.onClick()
  }
  assert.equal(renderToasts().length, 0)

  // 3f. Item 7: __corralToastHold deterministically pauses auto-dismiss timers for layout tests.
  globalThis.__corralToastHold = true
  toast('held-toast')
  renderToasts()
  clock.advance(30000)
  assert.equal(renderToasts().length, 1, '__corralToastHold must freeze auto-dismiss timers')
  globalThis.__corralToastHold = false
  renderToasts()
  clock.advance(2600)
  assert.equal(renderToasts().length, 0, 'clearing __corralToastHold resumes auto-dismiss timers')

  // 4. Clicking the action button on a sticky toast invokes the action and dismisses the toast.
  toast(t('app.updated'), false, { label: t('app.reload'), run: () => reloaded++ }, { sticky: true })
  toasts = renderToasts()
  assert.equal(toasts.length, 1)
  const actionBtn = findAll(toasts[0], (n) => n.type === 'button' && n.props?.className?.includes('toast-action'))[0]
  assert.ok(actionBtn, 'sticky toast with action renders action button')
  actionBtn.props.onClick()
  assert.equal(reloaded, 1, 'action callback runs on click')
  assert.equal(renderToasts().length, 0, 'sticky toast disappears after clicking action')

  // 5. Non-sticky toast with action still auto-dismisses after 12s (existing behavior preserved).
  toast('undoable', false, { label: 'Undo', run: () => {} })
  renderToasts()
  clock.advance(11999)
  assert.equal(renderToasts().length, 1, 'non-sticky action toast stays before 12s')
  clock.advance(1)
  assert.equal(renderToasts().length, 0, 'non-sticky action toast auto-dismisses at 12s')

  // 6. Sticky toast without action still renders close button and carries is-sticky.
  toast('sticky-plain', false, undefined, { sticky: true })
  toasts = renderToasts()
  assert.equal(toasts.length, 1)
  assert.ok(toasts[0].props.className.includes('is-sticky'))
  assert.equal(
    findAll(toasts[0], (n) => n.type === 'button' && n.props?.className?.includes('toast-close')).length,
    1,
    'sticky toast without action still renders a close button',
  )
  findAll(toasts[0], (n) => n.type === 'button' && n.props?.className?.includes('toast-close'))[0].props.onClick()
  assert.equal(renderToasts().length, 0)

  // 7. Round 5 (B.1 & B.3): Logout clears queue & clipping keeps fitting older items + focus.
  assert.equal(typeof toast.clear, 'function', 'toast.clear() must be exposed on ToastFn')
  assert.equal(typeof clearAllToasts, 'function', 'clearAllToasts() must be exported from ui.tsx')
  assert.equal(typeof clipToastsToHeight, 'function', 'clipToastsToHeight() must be exported from ui.tsx')

  // B.1: 4 failure notices queued -> clearAllToasts() wipes visible + queued notices and timers.
  const preLogoutShown = []
  for (let i = 1; i <= 4; i++) {
    toast.notice({
      title: `prev-acct-host-${i} update failed`,
      body: '0.1.9 -> 0.2.0',
      error: true,
      onShown: () => preLogoutShown.push(i),
    })
  }
  toasts = renderToasts()
  assert.equal(toasts.length, 3, 'first 3 pre-logout notices visible')
  assert.deepEqual(preLogoutShown, [1, 2, 3])
  clearAllToasts()
  toast('Signed out')
  toasts = renderToasts()
  assert.equal(toasts.length, 1, 'only Signed out toast remains after logout clear')
  assert.ok(textOf(toasts[0]).includes('Signed out'))
  clock.advance(15000)
  toasts = renderToasts()
  assert.equal(toasts.length, 0, 'queued 4th notice from previous account must NEVER appear after logout')
  assert.deepEqual(preLogoutShown, [1, 2, 3], 'queued 4th notice must never fire onShown after logout')

  // B.3: clipToastsToHeight keeps older fitting items when a newer taller item does not fit.
  const mkItem = (id, h) => ({ id, text: `item-${id}`, durationMs: 6000, _h: h })
  const getH = (it) => it._h
  {
    // Older 86px failure card + newer 102px success card in 94px corridor -> keep older 86px card!
    const fail = mkItem(1, 86)
    const succ = mkItem(2, 102)
    const clipped = clipToastsToHeight([fail, succ], 2, 94, getH)
    assert.deepEqual(clipped.fitted.map((x) => x.id), [1], 'older fitting card stays visible when newer taller card does not fit')
    assert.equal(clipped.collapsedAllCount, 0, 'must never collapse all into chip when at least one card fits')
    assert.equal(clipped.overflowPillCount, 0, 'overflow pill omitted when pill does not fit alongside card')

    // With room for card (86) + gap (8) + pill (30) = 124 <= 128 while newer item (136) still doesn't fit -> show card AND +1 chip.
    const clippedWithPill = clipToastsToHeight([fail, mkItem(2, 136)], 2, 128, getH)
    assert.deepEqual(clippedWithPill.fitted.map((x) => x.id), [1])
    assert.equal(clippedWithPill.overflowPillCount, 1, 'shows +1 chip when space allows alongside fitting card')

    // Show as many items as fit (2x 48px = 104px beats 1x 100px in 104px).
    const a = mkItem(10, 48)
    const b = mkItem(11, 48)
    const c = mkItem(12, 100)
    const twoFit = clipToastsToHeight([a, b, c], 3, 104, getH)
    assert.deepEqual(twoFit.fitted.map((x) => x.id), [10, 11], 'shows as many items as fit')

    // Newest-first tie-break among equal-count fitting subsets.
    const x1 = mkItem(21, 60)
    const x2 = mkItem(22, 60)
    const x3 = mkItem(23, 60)
    const newestTwo = clipToastsToHeight([x1, x2, x3], 3, 130, getH)
    assert.deepEqual(newestTwo.fitted.map((x) => x.id), [22, 23], 'newest-first among subsets of max size')

    // Keep focused item when it fits.
    const keepFocus = clipToastsToHeight([x1, x2, x3], 3, 130, getH, 21)
    assert.deepEqual(keepFocus.fitted.map((x) => x.id), [21, 23], 'keeps focused item when choosing fitting subset')

    // Nothing fits -> collapses into chip if >= 30px, or empty if < 30px.
    const noneFit = clipToastsToHeight([mkItem(31, 102), mkItem(32, 110)], 2, 94, getH)
    assert.deepEqual(noneFit.fitted, [])
    assert.equal(noneFit.collapsedAllCount, 2)
    const tooSmall = clipToastsToHeight([mkItem(31, 102)], 1, 20, getH)
    assert.deepEqual(tooSmall.fitted, [])
    assert.equal(tooSmall.collapsedAllCount, 0)
  }

  // 7b. Round 8 (Finding 1): Background tab (visibilityState === 'hidden') suppresses onShown & lifetime timers.
  {
    const hiddenShown = []
    globalThis.document.visibilityState = 'hidden'
    globalThis.document.dispatchEvent({ type: 'visibilitychange' })
    renderToasts()
    toast.notice({
      title: 'Background notice',
      body: 'Arrived while hidden',
      durationMs: 6000,
      onShown: () => hiddenShown.push('bg-1'),
    })
    toasts = renderToasts()
    assert.equal(toasts.length, 1, 'toast is queued/rendered in DOM while hidden')
    assert.deepEqual(hiddenShown, [], 'onShown MUST NOT fire while document.visibilityState === hidden')
    clock.advance(20000)
    toasts = renderToasts()
    assert.equal(toasts.length, 1, 'lifetime timer MUST NOT run while document.visibilityState === hidden')
    assert.deepEqual(hiddenShown, [], 'onShown STILL must not fire after 20s while hidden')

    // Return to foreground -> onShown fires once and full 6000ms lifetime starts now.
    globalThis.document.visibilityState = 'visible'
    globalThis.document.dispatchEvent({ type: 'visibilitychange' })
    toasts = renderToasts()
    assert.deepEqual(hiddenShown, ['bg-1'], 'onShown fires immediately when tab becomes visible')
    clock.advance(2000)
    toasts = renderToasts()
    assert.equal(toasts.length, 1, 'toast still visible after 2s in foreground')

    // Switch back to hidden mid-lifetime -> remaining 4000ms pauses cleanly.
    globalThis.document.visibilityState = 'hidden'
    globalThis.document.dispatchEvent({ type: 'visibilitychange' })
    renderToasts()
    clock.advance(30000)
    assert.equal(renderToasts().length, 1, 'foreground toast pauses remaining lifetime when tab becomes hidden')

    // Return to visible -> remaining 4000ms finishes and dismisses.
    globalThis.document.visibilityState = 'visible'
    globalThis.document.dispatchEvent({ type: 'visibilitychange' })
    renderToasts()
    clock.advance(3999)
    assert.equal(renderToasts().length, 1, 'remaining 4000ms resumes cleanly when returning to visible')
    clock.advance(1)
    assert.equal(renderToasts().length, 0, 'toast expires once remaining foreground time elapses')
    assert.deepEqual(hiddenShown, ['bg-1'], 'onShown fires only once across hide/show transitions')
  }

  // 8. UpdateNotice & CorraldUpdateNotices wiring & CSS contracts.
  const appSrc = readRel('../src/app.tsx')
  assert.match(
    appSrc,
    /toast\(\s*t\('app\.updated'\),\s*false,\s*\{\s*label:\s*t\('app\.reload'\),\s*run:\s*\(\)\s*=>\s*[\s\S]*?reloadPage\(\)[\s\S]*?\},\s*\{\s*sticky:\s*true\b[\s\S]*?\},\s*\)/,
    'UpdateNotice must pass { sticky: true } to toast()',
  )
  const noticesSrc = readRel('../src/components/CorraldUpdateNotices.tsx')
  assert.doesNotMatch(
    noticesSrc,
    /markCorraldNoticesSeen\(grouped\.allIds\)/,
    'CorraldUpdateNotices must not eagerly mark all queued notices seen before they are shown',
  )
  assert.match(
    noticesSrc,
    /onShown\s*:/,
    'CorraldUpdateNotices must mark standard notices seen only when onShown fires',
  )
  assert.match(
    noticesSrc,
    /const onRefresh = \(\) => void check\(true\)/,
    'CorraldUpdateNotices explicit refresh events must force-recheck rather than dropping while another check is in flight',
  )
  assert.match(
    rawUiSrc,
    /settledVisibleIdsRef\.current = awaitingAnchor \|\| needsReclip \? null : visibleIdsKey/,
    'ToastProvider must bind settled visibility to the committed visibleIdsKey',
  )
  assert.match(
    rawUiSrc,
    /\[items,\s*allItemIdsKey,\s*probeIdsKey,\s*baseCandidateIdsKey,\s*visibleIdsKey,\s*availableH,\s*awaitingAnchor,\s*heightTick,\s*focusedToastId,\s*layoutWKey\]/,
    'ToastProvider measurement layout effect must re-run on items, probes, heightTick, focusedToastId, and layoutWKey',
  )
  assert.match(
    rawUiSrc,
    /measured\.wKey === layoutWKey/,
    'ToastProvider must invalidate cached item heights when toast width/layoutWKey changes',
  )
  assert.match(
    noticesSrc,
    /export const SEEN_RETRY_BACKOFF_MS =/,
    'CorraldUpdateNotices must define bounded retry backoff for failed mark-seen requests',
  )
  assert.match(
    noticesSrc,
    /displayedStandardIdsRef\.current\.has\(n\.id\)/,
    'CorraldUpdateNotices must re-submit mark-seen on later polls for notices already seen by the user',
  )
  // Unit-check shouldRetryMarkSeenError, planMarkSeenFlush, and applyMarkSeenFailure directly.
  const retryHelperMatch = noticesSrc.match(/export const SEEN_RETRY_BACKOFF_MS[\s\S]*?\nexport function applyMarkSeenFailure[\s\S]*?\n\}/)
  assert.ok(retryHelperMatch, 'CorraldUpdateNotices must export mark-seen retry helpers')
  const retryHelperMod = await import(
    toDataUrl(
      `class ApiError extends Error { status: number; code: string; constructor(status: number, code: string) { super(code); this.status = status; this.code = code; } }\nexport { ApiError }\n${retryHelperMatch[0]}`,
    ),
  )
  assert.equal(retryHelperMod.shouldRetryMarkSeenError(new retryHelperMod.ApiError(503, 'unavailable')), true)
  assert.equal(retryHelperMod.shouldRetryMarkSeenError(new retryHelperMod.ApiError(500, 'internal')), true)
  assert.equal(retryHelperMod.shouldRetryMarkSeenError(new retryHelperMod.ApiError(429, 'rate_limit')), true)
  assert.equal(retryHelperMod.shouldRetryMarkSeenError(new retryHelperMod.ApiError(408, 'timeout')), true)
  assert.equal(retryHelperMod.shouldRetryMarkSeenError(new retryHelperMod.ApiError(0, 'network')), true)
  assert.equal(retryHelperMod.shouldRetryMarkSeenError(new retryHelperMod.ApiError(0, 'aborted')), false)
  assert.equal(retryHelperMod.shouldRetryMarkSeenError(new retryHelperMod.ApiError(401, 'unauthorized')), false)
  assert.equal(retryHelperMod.shouldRetryMarkSeenError(new retryHelperMod.ApiError(403, 'forbidden')), false)
  assert.equal(retryHelperMod.shouldRetryMarkSeenError(new Error('TypeError: Failed to fetch')), true)

  // Verify per-notice attempt cap, backoff preservation, and post-backoff resubmission.
  {
    const retryState = new Map()
    const confirmed = new Set()
    const inFlight = new Set()
    const pending = new Set([205])
    let now = 10_000

    // Attempt 1 is immediately ready.
    const p1 = retryHelperMod.planMarkSeenFlush(pending, confirmed, inFlight, retryState, now)
    assert.deepEqual(p1.ready, [205])
    assert.equal(p1.earliestWaitAt, null)
    retryState.set(205, { attempts: 1, nextRetryAt: 0 })

    // Simulate 503 failure -> scheduled backoff 500ms.
    const req1 = retryHelperMod.applyMarkSeenFailure(retryState, [205], now, true)
    assert.deepEqual(req1, [205])
    assert.equal(retryState.get(205).nextRetryAt, now + 500)

    // Tab switch / re-poll 100ms later MUST NOT flush early and MUST keep earliestWaitAt.
    const pEarly = retryHelperMod.planMarkSeenFlush(new Set([205]), confirmed, inFlight, retryState, now + 100)
    assert.deepEqual(pEarly.ready, [], 're-poll during backoff must not send immediately')
    assert.equal(pEarly.earliestWaitAt, now + 500, 're-poll during backoff must preserve scheduled due time')

    // A brand new notice 206 arriving during 205's backoff flushes immediately without waking 205.
    const pMixed = retryHelperMod.planMarkSeenFlush(new Set([205, 206]), confirmed, inFlight, retryState, now + 100)
    assert.deepEqual(pMixed.ready, [206])
    assert.equal(pMixed.earliestWaitAt, now + 500)

    // Once backoff elapses, later poll/timer may resubmit 205.
    const pAfter = retryHelperMod.planMarkSeenFlush(new Set([205]), confirmed, inFlight, retryState, now + 500)
    assert.deepEqual(pAfter.ready, [205])

    // Drive 205 to MAX_SEEN_ATTEMPTS_PER_NOTICE failures -> permanently capped for this page.
    retryState.set(205, { attempts: retryHelperMod.MAX_SEEN_ATTEMPTS_PER_NOTICE, nextRetryAt: 0 })
    const reqCap = retryHelperMod.applyMarkSeenFailure(retryState, [205], now + 1000, true)
    assert.deepEqual(reqCap, [], 'exhausted notice must not be requeued after hitting attempt cap')
    const pCapped = retryHelperMod.planMarkSeenFlush(new Set([205]), confirmed, inFlight, retryState, now + 999_999)
    assert.deepEqual(pCapped.ready, [], 'exhausted notice must never flush again on later polls')
    assert.deepEqual(pCapped.prune, [205])
    assert.equal(pCapped.earliestWaitAt, null)
  }

  // Source contracts for BroadcastChannel cross-tab deduplication, hidden-tab recheck,
  // off-flow height probe, hashchange routing, partial group rebuild, and IME Esc guard.
  assert.match(noticesSrc, /BroadcastChannel/, 'CorraldUpdateNotices must use BroadcastChannel for cross-tab seen sync')
  assert.match(noticesSrc, /isPageHidden/, 'CorraldUpdateNotices must not enqueue standard notices while tab is hidden')
  assert.match(noticesSrc, /rebuildGroupedSuccessNotice/, 'CorraldUpdateNotices must rebuild partially confirmed grouped success notices')
  assert.match(rawUiSrc, /toasts-measure/, 'ToastProvider must probe unmeasured clipped toasts so widened short windows reveal fitting cards')
  assert.match(rawUiSrc, /selectHeightFittedToasts/, 'ToastProvider must consider waiting fitting toasts when leading items are too tall')
  const routerSrc = readRel('../src/router.ts')
  assert.match(routerSrc, /addEventListener\('hashchange'/, 'router.ts must listen to hashchange events')
  assert.match(routerSrc, /export function useHash\(/, 'router.ts must export useHash()')
  assert.match(appSrc, /const hash = useHash\(\)/, 'AdminSettingsRedirect must follow live hash changes')
  const overlaySrc = readRel('../src/terminal/convoOverlayPanel.tsx')
  assert.match(overlaySrc, /e\.isComposing \|\| e\.keyCode === 229/, 'ConvoOverlayPanel must ignore Esc/Tab during IME composition')

  // Unit-check rebuildGroupedSuccessNotice for partial cross-tab seen confirmation (3->2, 2->1, 1->0).
  {
    const logicSrc = readRel('../src/corraldLogic.ts')
    const logicMod = await import(toDataUrl(logicSrc))
    const rebuildMatch = noticesSrc.match(/export interface RebuiltSuccessNotice[\s\S]*?\nexport function rebuildGroupedSuccessNotice[\s\S]*?\n\}/)
    assert.ok(rebuildMatch, 'CorraldUpdateNotices must export rebuildGroupedSuccessNotice')
    const rebuildMod = await import(
      toDataUrl(
        `import { groupCorraldUpdateNotices, type CorraldUpdateNotice } from '${toDataUrl(logicSrc)}'\n${rebuildMatch[0]}`,
      ),
    )
    const n1 = { id: 1, host_id: 11, host_name: 'host-a', old_version: '0.1', new_version: '0.2.0', new_release: 2, success: true, created_at: 1 }
    const n2 = { id: 2, host_id: 12, host_name: 'host-b', old_version: '0.1', new_version: '0.2.0', new_release: 2, success: true, created_at: 2 }
    const n3 = { id: 3, host_id: 13, host_name: 'host-c', old_version: '0.1', new_version: '0.2.1', new_release: 3, success: true, created_at: 3 }

    const r32 = rebuildMod.rebuildGroupedSuccessNotice([n1, n2, n3], new Set([1]))
    assert.equal(r32.hostCount, 2)
    assert.equal(r32.singleHostName, null)
    assert.deepEqual(r32.ids, [2, 3])
    assert.equal(r32.version, '0.2.1')

    const r21 = rebuildMod.rebuildGroupedSuccessNotice([n1, n2], new Set([1]))
    assert.equal(r21.hostCount, 1)
    assert.equal(r21.singleHostName, 'host-b')
    assert.deepEqual(r21.ids, [2])

    const r10 = rebuildMod.rebuildGroupedSuccessNotice([n1, n2], new Set([1, 2]))
    assert.equal(r10, null)
  }

  // Unit-check selectHeightFittedToasts when leading 3 items overflow availableH but 4th fits.
  {
    const fitRes = selectHeightFittedToasts(
      [{ id: 1 }, { id: 2 }, { id: 3 }, { id: 4 }],
      [{ id: 1 }, { id: 2 }, { id: 3 }],
      71,
      (it) => (it.id <= 3 ? 106 : 66),
      null,
      3,
    )
    assert.deepEqual(fitRes.fitted.map((x) => x.id), [4], '4th short notice must promote when first 3 cannot fit')
    assert.equal(fitRes.promotedWaiting, true)
    assert.equal(fitRes.collapsedAllCount, 0)

    // When 1 of leading 3 fits (1 & 3 exceed 150px) and 4th also fits in remaining height, show both.
    const mixedRes = selectHeightFittedToasts(
      [{ id: 1 }, { id: 2 }, { id: 3 }, { id: 4 }],
      [{ id: 1 }, { id: 2 }, { id: 3 }],
      150,
      (it) => (it.id === 1 || it.id === 3 ? 160 : 66),
      null,
      3,
    )
    assert.deepEqual(mixedRes.fitted.map((x) => x.id), [2, 4])
    assert.equal(mixedRes.promotedWaiting, true)

    // When all 3 leading fit, never promote 4th ahead of them.
    const fullRes = selectHeightFittedToasts(
      [{ id: 1 }, { id: 2 }, { id: 3 }, { id: 4 }],
      [{ id: 1 }, { id: 2 }, { id: 3 }],
      300,
      () => 66,
      null,
      3,
    )
    assert.deepEqual(fullRes.fitted.map((x) => x.id), [1, 2, 3])
    assert.equal(fullRes.promotedWaiting, false)
  }

  // Round 3 Item 4: replaceToastItem updates a queued notice in place without reordering.
  {
    const queue = [
      { id: 1, text: 'first', durationMs: 6000 },
      { id: 2, text: '2 hosts', durationMs: 6000 },
      { id: 3, text: 'third', durationMs: 6000 },
    ]
    const updated = replaceToastItem(queue, 2, { text: 'prod-beta' })
    assert.deepEqual(
      updated.map((x) => [x.id, x.text]),
      [
        [1, 'first'],
        [2, 'prod-beta'],
        [3, 'third'],
      ],
      'replaceToastItem must keep item 2 in its exact queue position',
    )
    assert.equal(replaceToastItem(queue, 999, { text: 'noop' }), queue, 'missing id returns original array')
  }

  // Round 3 Item 4 & 5 source contracts: in-place update on BroadcastChannel + fit pass reruns on items/probe change.
  assert.match(noticesSrc, /entry\.dismiss\.update\(/, 'CorraldUpdateNotices must update partially confirmed queued notices in place')
  assert.match(
    rawUiSrc,
    /\},\s*\[items,\s*allItemIdsKey,\s*probeIdsKey,/,
    'ToastProvider measurement useLayoutEffect must rerun when items/probes change while window size is stable',
  )
  assert.equal(
    rawUiSrc.includes('clipped.promotedWaiting && fittedArrival.length > 0'),
    false,
    'ToastProvider must not overwrite prevVisibleIdsRef with promoted waiting items so restoring height restores queue order',
  )

  // Leftover Item 6: A promoted waiting plain status toast currently displayed on screen must NEVER be evicted
  // by MAX_QUEUED_EPHEMERAL when 6+ new plain status toasts arrive.
  {
    let queue = [
      { id: 1, text: 'tall-notice-1', notice: true, sticky: true, durationMs: null },
      { id: 2, text: 'tall-notice-2', notice: true, sticky: true, durationMs: null },
      { id: 3, text: 'tall-notice-3', notice: true, sticky: true, durationMs: null },
      { id: 4, text: 'promoted-plain-status', durationMs: 2600 },
    ]
    // Simulate short window where leading 3 tall notices do not fit and 4th plain status toast is promoted to visible.
    const baseArrival = queue.slice(0, 3)
    const fit = selectHeightFittedToasts(queue, baseArrival, 71, (it) => (it.id <= 3 ? 106 : 48), null, 3)
    assert.deepEqual(fit.fitted.map((x) => x.id), [4], 'plain status toast #4 promoted in short window')
    const protectedVisibleIds = new Set([...baseArrival.map((x) => x.id), ...fit.fitted.map((x) => x.id)])
    // Push 8 more plain status toasts while #4 is still displayed on screen
    for (let id = 5; id <= 12; id++) {
      queue = appendToastItem(queue, { id, text: `extra-${id}`, durationMs: 2600 }, protectedVisibleIds)
    }
    assert.equal(
      queue.some((x) => x.id === 4),
      true,
      'Item 6: currently displayed promoted plain status toast (#4) must NOT be evicted by queue cap',
    )
    // Unshown plain status toasts (#5..#12) are still bounded by MAX_QUEUED_EPHEMERAL (6)
    const unshownPlain = queue.filter((x) => !x.notice && !x.sticky && !protectedVisibleIds.has(x.id))
    assert.equal(unshownPlain.length, 6, 'Item 6: unshown plain status toasts remain bounded by MAX_QUEUED_EPHEMERAL')
    assert.deepEqual(
      unshownPlain.map((x) => x.id),
      [7, 8, 9, 10, 11, 12],
      'Item 6: oldest unshown plain toasts (#5, #6) are evicted, not the displayed #4',
    )
    assert.match(
      rawUiSrc,
      /new Set\(\[\.\.\.prevVisibleIdsRef\.current,\s*\.\.\.renderedVisibleIdsRef\.current\]\)/,
      'ToastProvider passes both unclamped queue slots and actually rendered visible IDs (including promoted items) to appendToastItem',
    )
  }
  const appCss = readRel('../src/styles/app.css')
  assert.match(
    appCss,
    /@media \(max-width: 759\.98px\) \{ \.toasts \{ bottom: calc\(49px \+ 16px \+ env\(safe-area-inset-bottom, 0px\)\); \} \}/,
    '.toasts must remain positioned above mobile bottom tabbar',
  )
  assert.match(
    appCss,
    /\.toast\.has-action,\s*\.toast\.is-sticky\s*\{\s*pointer-events:\s*auto;\s*align-items:\s*center;\s*\}/,
    'sticky toasts must enable pointer events so close button is clickable even without an action',
  )

  // 9. Dynamic toast link resolves changelog URL & label from live language,
  //    including cross-tab language switches via localStorage `storage` events.
  {
    setLang('en')
    let langNotifications = 0
    const unsub = subscribeLang(() => {
      langNotifications++
    })
    toast(
      t('app.updated'),
      false,
      { label: t('app.reload'), run: () => {} },
      {
        sticky: true,
        link: {
          label: () => t('app.changelog'),
          href: () => docLinksMod.corralChangelogUrl(getLang()),
        },
      },
    )
    toasts = renderToasts()
    assert.equal(toasts.length, 1)
    let links = findAll(toasts[0], (n) => n.props?.className === 'toast-link')
    assert.equal(links.length, 1, 'update toast must render changelog link')
    assert.equal(links[0].props.href, docLinksMod.CORRAL_CHANGELOG_URL)
    assert.equal(textOf(links[0]), 'Changelog')

    // Simulate another tab changing the UI language to zh-CN.
    localStorage.setItem('corral.lang', 'zh-CN')
    window.dispatchEvent({ type: 'storage', key: 'corral.lang' })
    assert.equal(getLang(), 'zh-CN')
    assert.equal(langNotifications, 1, 'cross-tab storage event must notify language subscribers')
    toasts = renderToasts()
    links = findAll(toasts[0], (n) => n.props?.className === 'toast-link')
    assert.equal(links[0].props.href, docLinksMod.CORRAL_CHANGELOG_ZH_URL)
    assert.equal(textOf(links[0]), '更新日志')

    // Simulate switching back to English from another tab.
    localStorage.setItem('corral.lang', 'en')
    window.dispatchEvent({ type: 'storage', key: 'corral.lang' })
    assert.equal(getLang(), 'en')
    assert.equal(langNotifications, 2)
    toasts = renderToasts()
    links = findAll(toasts[0], (n) => n.props?.className === 'toast-link')
    assert.equal(links[0].props.href, docLinksMod.CORRAL_CHANGELOG_URL)
    assert.equal(textOf(links[0]), 'Changelog')

    // Same-tab setLang switch also updates the existing toast link.
    setLang('zh-CN')
    toasts = renderToasts()
    links = findAll(toasts[0], (n) => n.props?.className === 'toast-link')
    assert.equal(links[0].props.href, docLinksMod.CORRAL_CHANGELOG_ZH_URL)
    assert.equal(textOf(links[0]), '更新日志')

    unsub()
    clearAllToasts()
    assert.equal(renderToasts().length, 0)
  }

  // 10. Round-2 Finding #8: Keyboard focus recovery across ALL toast unmount paths
  //     (single close, timeout dismiss, batch clearAllToasts/clear, session switch/MFA
  //     where another element already took focus, same-ID .update() removing focused action,
  //     and clicking empty background without unmounting a toast).
  {
    const mkFakeEl = (name, classes = [], attrs = {}) => {
      const el = {
        name,
        tagName: name === 'BODY' ? 'BODY' : 'BUTTON',
        isConnected: true,
        disabled: false,
        dataset: { ...(attrs.dataset ?? {}) },
        classList: { contains: (c) => classes.includes(c) },
        closest(sel) {
          if (sel === '.toast-close' && classes.includes('toast-close')) return el
          if (sel === '.toast-action' && classes.includes('toast-action')) return el
          if (sel === '.toast-link' && classes.includes('toast-link')) return el
          if (sel === '.toast[data-toast-id]' && el._card) return el._card
          return null
        },
        getBoundingClientRect: () => ({ width: 80, height: 28 }),
        hasAttribute: () => false,
        setAttribute() {},
        focus() {
          document.activeElement = el
        },
        blur() {
          if (document.activeElement === el) document.activeElement = document.body
        },
      }
      return el
    }

    const bodyEl = mkFakeEl('BODY')
    const openerBtn = mkFakeEl('opener')
    const mainFallback = mkFakeEl('main-content')
    const mfaInput = mkFakeEl('mfa-input')
    const origBody = document.body
    const origActive = document.activeElement
    const origGetById = document.getElementById
    document.body = bodyEl
    document.activeElement = openerBtn
    document.getElementById = (id) => (id === 'main-content' ? mainFallback : null)

    // Build a live fake `.toasts` root synced to the currently rendered toast vnodes.
    let fakeCards = new Map()
    let fakeAllControls = []
    const fakeRoot = {
      contains(node) {
        if (!node) return false
        if (node === fakeRoot) return true
        return fakeAllControls.includes(node) || [...fakeCards.values()].includes(node)
      },
      querySelector(sel) {
        const m = /^:scope > \.toast\[data-toast-id="(\d+)"\]$/.exec(sel)
        if (m) return fakeCards.get(Number(m[1])) ?? null
        return null
      },
    }
    // Simulate browser DOM removal of a focused node right before React runs useLayoutEffect
    // (in real browsers, React commits DOM removals -> browser drops activeElement to body
    // and fires focusout(relatedTarget=null) -> then React runs useLayoutEffect).
    const simulateUnmountOf = (container, el) => {
      if (!el) return
      el.isConnected = false
      fakeAllControls = fakeAllControls.filter((x) => x !== el)
      if (document.activeElement === el) {
        document.activeElement = document.body
        container.props.onBlur({ currentTarget: fakeRoot, relatedTarget: null })
      }
    }
    const syncFakeDom = () => {
      const prevCards = fakeCards
      const res = renderProvider()
      if (res.container?.props?.ref) res.container.props.ref.current = fakeRoot
      const nextCards = new Map()
      const nextControls = []
      for (const tn of res.toasts) {
        const id = tn.props['data-toast-id']
        const prev = prevCards.get(id)
        const hasAction = findAll(tn, (n) => n.type === 'button' && n.props?.className?.includes('toast-action')).length > 0
        const hasLink = findAll(tn, (n) => n.props?.className === 'toast-link').length > 0
        const hasClose = findAll(tn, (n) => n.type === 'button' && n.props?.className?.includes('toast-close')).length > 0
        const card = prev ?? {
          dataset: { toastId: String(id) },
          isConnected: true,
          _ctrls: {},
          querySelector(sel) {
            if (sel === '.toast-close') return card._ctrls.close ?? null
            if (sel === '.toast-action') return card._ctrls.action ?? null
            if (sel === '.toast-link') return card._ctrls.link ?? null
            return card._ctrls.close ?? card._ctrls.action ?? card._ctrls.link ?? null
          },
        }
        const ctrls = {}
        if (hasAction) {
          ctrls.action = prev?._ctrls?.action ?? mkFakeEl(`t${id}-action`, ['toast-action'])
          ctrls.action._card = card
          ctrls.action.isConnected = true
          nextControls.push(ctrls.action)
        } else if (prev?._ctrls?.action) {
          prev._ctrls.action.isConnected = false
        }
        if (hasLink) {
          ctrls.link = prev?._ctrls?.link ?? mkFakeEl(`t${id}-link`, ['toast-link'])
          ctrls.link._card = card
          ctrls.link.isConnected = true
          nextControls.push(ctrls.link)
        } else if (prev?._ctrls?.link) {
          prev._ctrls.link.isConnected = false
        }
        if (hasClose) {
          ctrls.close = prev?._ctrls?.close ?? mkFakeEl(`t${id}-close`, ['toast-close'])
          ctrls.close._card = card
          ctrls.close.isConnected = true
          nextControls.push(ctrls.close)
        } else if (prev?._ctrls?.close) {
          prev._ctrls.close.isConnected = false
        }
        card._ctrls = ctrls
        nextCards.set(id, card)
      }
      fakeCards = nextCards
      fakeAllControls = nextControls
      return res
    }
    const focusToastCtrl = (container, ctrl, prevEl) => {
      document.activeElement = ctrl
      container.props.onFocus({ target: ctrl, relatedTarget: prevEl })
      return syncFakeDom()
    }

    try {
      // 10a. Batch clearAllToasts() while focused on a toast close button restores focus to opener (NOT body)
      const h1 = toast.notice({ title: 'Notice 1', body: 'Body 1', sticky: true })
      let r = syncFakeDom()
      const id1 = r.toasts[0].props['data-toast-id']
      r = focusToastCtrl(r.container, fakeCards.get(id1)._ctrls.close, openerBtn)
      assert.equal(document.activeElement, fakeCards.get(id1)._ctrls.close)
      clearAllToasts()
      simulateUnmountOf(r.container, fakeCards.get(id1)._ctrls.close)
      fakeCards.clear()
      r = syncFakeDom()
      assert.equal(r.toasts.length, 0)
      assert.equal(document.activeElement, openerBtn, '10a: clearAllToasts() must restore focus to opener, not document.body')
      h1()

      // 10a2. Batch clearAllToasts() when opener was unmounted falls back to #main-content (still NOT body)
      toast.notice({ title: 'Notice fallback', body: 'Body', sticky: true })
      r = syncFakeDom()
      const idFb = r.toasts[0].props['data-toast-id']
      const goneBtn = mkFakeEl('gone-opener')
      r = focusToastCtrl(r.container, fakeCards.get(idFb)._ctrls.close, goneBtn)
      goneBtn.isConnected = false
      clearAllToasts()
      simulateUnmountOf(r.container, fakeCards.get(idFb)._ctrls.close)
      fakeCards.clear()
      r = syncFakeDom()
      assert.equal(document.activeElement, mainFallback, '10a2: clearAllToasts() falls back to #main-content when opener is gone')

      // 10b. Session switch / MFA modal: if another element outside .toasts already took focus before clearAllToasts(), do NOT steal focus
      toast.notice({ title: 'Notice MFA', body: 'Body', sticky: true })
      r = syncFakeDom()
      const idMfa = r.toasts[0].props['data-toast-id']
      r = focusToastCtrl(r.container, fakeCards.get(idMfa)._ctrls.close, openerBtn)
      document.activeElement = mfaInput // MFA dialog focused its input before/during clear
      clearAllToasts()
      fakeCards.clear()
      fakeAllControls = []
      r = syncFakeDom()
      assert.equal(document.activeElement, mfaInput, '10b: clearAllToasts() must not steal focus from a new dialog/page input')

      // 10c. Single close with another visible toast moves focus to same role on next visible toast; closing last restores opener
      toast.notice({ title: 'N1', body: 'B1', sticky: true })
      toast.notice({ title: 'N2', body: 'B2', sticky: true })
      r = syncFakeDom()
      const [idA, idB] = r.toasts.map((x) => x.props['data-toast-id'])
      r = focusToastCtrl(r.container, fakeCards.get(idA)._ctrls.close, openerBtn)
      const closeA = findAll(r.toasts[0], (n) => n.type === 'button' && n.props?.className?.includes('toast-close'))[0]
      closeA.props.onClick()
      simulateUnmountOf(r.container, fakeCards.get(idA)._ctrls.close)
      fakeCards.delete(idA)
      r = syncFakeDom()
      assert.equal(r.toasts.length, 1)
      assert.equal(document.activeElement, fakeCards.get(idB)._ctrls.close, '10c: single close moves focus to next toast close button')
      const closeB = findAll(r.toasts[0], (n) => n.type === 'button' && n.props?.className?.includes('toast-close'))[0]
      closeB.props.onClick()
      simulateUnmountOf(r.container, fakeCards.get(idB)._ctrls.close)
      fakeCards.delete(idB)
      r = syncFakeDom()
      assert.equal(r.toasts.length, 0)
      assert.equal(document.activeElement, openerBtn, '10c: closing last toast restores focus to opener')

      // 10d. Same-ID .update() removing focused .toast-action moves focus to remaining .toast-close on the SAME toast
      const hUpd = toast.notice({
        title: 'Updatable',
        body: 'Has action',
        sticky: true,
        action: { label: 'Apply', run: () => {} },
      })
      r = syncFakeDom()
      const idUpd = r.toasts[0].props['data-toast-id']
      r = focusToastCtrl(r.container, fakeCards.get(idUpd)._ctrls.action, openerBtn)
      assert.equal(document.activeElement, fakeCards.get(idUpd)._ctrls.action)
      hUpd.update({ title: 'Updatable', body: 'Action removed', sticky: true })
      simulateUnmountOf(r.container, fakeCards.get(idUpd)._ctrls.action)
      delete fakeCards.get(idUpd)._ctrls.action
      r = syncFakeDom()
      assert.equal(
        document.activeElement,
        fakeCards.get(idUpd)._ctrls.close,
        '10d: .update() removing focused action button moves focus to same toast close button',
      )

      // 10e. Clicking empty background (blur with relatedTarget=null, NO toast unmounted) does NOT steal focus back to opener
      document.activeElement = document.body
      r.container.props.onBlur({ currentTarget: fakeRoot, relatedTarget: null })
      r = syncFakeDom()
      assert.equal(document.activeElement, document.body, '10e: manual blur to empty background without unmount must not steal focus')
      hUpd()
      fakeCards.clear()
      fakeAllControls = []
      r = syncFakeDom()

      // 10f. Timeout dismiss (if a timer drops a focused toast) restores focus cleanly to opener
      toast.notice({ title: 'Timed', body: 'Expires soon', durationMs: 3000 })
      r = syncFakeDom()
      const idTimed = r.toasts[0].props['data-toast-id']
      clock.advance(1000)
      r = syncFakeDom()
      r = focusToastCtrl(r.container, fakeCards.get(idTimed)._ctrls.close, openerBtn)
      const closeTimed = findAll(r.toasts[0], (n) => n.type === 'button' && n.props?.className?.includes('toast-close'))[0]
      closeTimed.props.onClick()
      simulateUnmountOf(r.container, fakeCards.get(idTimed)._ctrls.close)
      fakeCards.delete(idTimed)
      r = syncFakeDom()
      assert.equal(r.toasts.length, 0)
      assert.equal(document.activeElement, openerBtn, '10f: timeout/drop dismiss restores focus to opener')
    } finally {
      document.body = origBody
      document.activeElement = origActive
      document.getElementById = origGetById
      clearAllToasts()
      renderProvider()
    }
  }

  harness.unmount()
  console.log('sticky toast: all tests passed')
} finally {
  globalThis.window = origWindow
  delete globalThis.__corralToastHold
  Date.now = origDateNow
  globalThis.setTimeout = origSetTimeout
  globalThis.clearTimeout = origClearTimeout
}
