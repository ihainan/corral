import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readRel = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

// Load real i18n module to verify both zh-CN and en close labels.
globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' }, addEventListener: () => {}, removeEventListener: () => {} }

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
const { t, setLang } = i18nMod

// Minimal deterministic React runtime + fake timer scheduler for executing ToastProvider directly.
function createReactHarness() {
  const slots = []
  let idx = 0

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
      if (!prev || !deps || prev.deps.length !== deps.length || deps.some((d, j) => !Object.is(d, prev.deps[j]))) {
        slots[i] = { fn, deps: deps ? [...deps] : null }
      }
      return slots[i].fn
    },
    useEffect() {},
    useLayoutEffect() {},
    useId: () => 'id',
  }

  return {
    React,
    render(Component, props = {}) {
      idx = 0
      return Component(props)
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
  .replace(/^import \{ t \} from '\.\.\/i18n'\r?\n/m, 'const { t } = globalThis.__stI18n;\n')
  .replace(/^import \{ isPlainPrimaryClick \} from '\.\.\/linkPolicy'\r?\n/m, 'const isPlainPrimaryClick = () => true;\n')
  .replace(/^import \{ refreshChromeColor \} from '\.\.\/prefs'\r?\n/m, 'const refreshChromeColor = () => {};\n')
  .replace(/^import \{ AppLink \} from '\.\/AppLink'\r?\n/m, 'const AppLink = () => null;\n')

const harness = createReactHarness()
globalThis.__stReact = harness.React
globalThis.__stI18n = { t }

const { ToastProvider } = await import(toDataUrl(transformedUi, true))

const origSetTimeout = globalThis.setTimeout
const origClearTimeout = globalThis.clearTimeout
const clock = createFakeClock()
globalThis.setTimeout = clock.setTimeout
globalThis.clearTimeout = clock.clearTimeout

function renderProvider() {
  const tree = harness.render(ToastProvider, { children: null })
  const toasts = findAll(
    tree.props.children,
    (n) => n.type === 'div' && typeof n.props?.className === 'string' && n.props.className.split(' ').includes('toast'),
  )
  return { toast: tree.props.value, toasts }
}

function renderToasts() {
  return renderProvider().toasts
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

  // 2. Three (and more) normal toasts arriving after a sticky toast must not evict the sticky toast,
  //    and the visible stack is capped at 3 items total (sticky + latest 2 non-sticky visible).
  toast('normal-1')
  toast('normal-2')
  toast('normal-3')
  toasts = renderToasts()
  assert.equal(toasts.length, 3, 'visible stack is capped at 3 (sticky + 2 newest normal toasts)')
  assert.ok(toasts.some((el) => textOf(el).includes(t('app.updated'))), 'sticky toast survives 3 subsequent normal toasts')

  // A 4th normal toast keeps the visible cap at 3 while sticky toast survives and newest items show.
  toast('normal-4')
  toasts = renderToasts()
  assert.equal(toasts.length, 3, 'visible stack stays capped at 3 after 4th normal toast')
  const texts = toasts.map(textOf)
  assert.ok(texts.some((s) => s.includes(t('app.updated'))), 'sticky toast survives 4 subsequent normal toasts')
  assert.ok(!texts.some((s) => s.includes('normal-1')), 'older normal toast is not rendered past the 3-item cap')
  assert.ok(texts.some((s) => s.includes('normal-3')) && texts.some((s) => s.includes('normal-4')))

  // Normal toasts do NOT render a close button, and still auto-dismiss after 2.6s.
  const normalEl = toasts.find((el) => textOf(el).includes('normal-4'))
  assert.equal(
    findAll(normalEl, (n) => n.type === 'button' && n.props?.className?.includes('toast-close')).length,
    0,
    'non-sticky toast must not render a close button',
  )
  clock.advance(3000)
  toasts = renderToasts()
  assert.equal(toasts.length, 1, 'all normal toasts auto-dismissed while sticky toast remains')
  assert.ok(textOf(toasts[0]).includes(t('app.updated')))

  // 2b. toast.notice() shares the same stack and visual classes (.toast.is-notice, .toast-action, .toast-close),
  //     and a queued notice promotes back into the 3-item cap once a newer transient toast dismisses.
  let noticeRan = 0
  toast.notice({
    title: '辅助进程已更新到 0.2.0',
    body: '1 台主机',
    action: { label: '更新内容', run: () => noticeRan++ },
  })
  toast('plain-a')
  toast('plain-b')
  toasts = renderToasts()
  assert.equal(toasts.length, 3, 'sticky + 2 newest plain toasts fill the 3-item cap while notice waits')
  assert.ok(toasts.some((el) => textOf(el).includes(t('app.updated'))), 'sticky toast stays visible')
  assert.ok(toasts.some((el) => textOf(el).includes('plain-a')) && toasts.some((el) => textOf(el).includes('plain-b')))
  // Plain toasts auto-dismiss after 2.6s; notice (10s duration) promotes back into view!
  clock.advance(3000)
  toasts = renderToasts()
  assert.equal(toasts.length, 2, 'waiting notice promotes back once brief plain toasts expire')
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

  // 7. UpdateNotice wiring & CSS contracts: sticky option used, mobile tabbar clearance preserved.
  const appSrc = readRel('../src/app.tsx')
  assert.match(
    appSrc,
    /toast\(\s*t\('app\.updated'\),\s*false,\s*\{\s*label:\s*t\('app\.reload'\),\s*run:\s*\(\)\s*=>\s*[\s\S]*?reloadPage\(\)[\s\S]*?\},\s*\{\s*sticky:\s*true\b[\s\S]*?\},\s*\)/,
    'UpdateNotice must pass { sticky: true } to toast()',
  )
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

  console.log('sticky toast: all tests passed')
} finally {
  globalThis.setTimeout = origSetTimeout
  globalThis.clearTimeout = origClearTimeout
}
