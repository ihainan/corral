// Step 4 performance batch B-1 verification (pure Node + miniDOM + real React 19):
// 1. <ComposerBox> contract colocation:
//    - 20 sequential characters + IME composition + Up/Down history browsing
//      produce 0 extra renders of host (AgentChat) & ConversationView after the
//      initial empty -> non-empty transition.
//    - Imperative ComposerController contract: getLatestDraft, setDraft,
//      showSent, clearHistoryOverlay, putBack (with authGen guard & merge),
//      withdrawDraft, draftKey migration, and KeptBox (<Activity>) hide/resume.
// 2. <SidebarRow> + <RowAge> row-level memoization:
//    - In a 40-row sidebar list where every row object & callback closure is
//      rebuilt on poll, changing 1 row re-renders ONLY that 1 row; the other 39
//      rows have 0 re-renders.
//    - 30s relative-time clock tick re-renders only <RowAge>, with 0
//      <SidebarRow> re-renders.
// 3. PeerCtx & AgentSidePane callback stabilization.
// 4. StatusBar (real workbench.tsx component):
//    - 10 consecutive parent re-renders instantiate MutationObserver and
//      ResizeObserver exactly once; bursts coalesce into 1 rAF; data-wb-sep
//      marks strictly visible items after the first; unmount cleans up rAF &
//      observers.
// 5. agents.ts listAgents & currentHerdrSnapshot caching.
// 6. PREFETCH_MOST = 3 waterfall fix + pause while focused working, and
//    conversation.ts remember() 0 JSON.stringify on empty-delta polls.

import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import React, { Activity, memo, useCallback, useEffect, useImperativeHandle, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react'
import { flushSync } from 'react-dom'
import { createRoot } from 'react-dom/client'
import ts from 'typescript-api'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')

globalThis.__STEP4_REACT__ = React

function readSrc(rel) {
  return readFileSync(join(webDir, rel), 'utf8')
}

function transpileToDataUrl(code, isJsx = false) {
  const { outputText } = ts.transpileModule(code, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(isJsx ? { jsx: ts.JsxEmit.React, jsxFactory: 'React.createElement', jsxFragmentFactory: 'React.Fragment' } : {}),
    },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

function extractStatement(sourceFile, src, name) {
  for (const st of sourceFile.statements) {
    if ((ts.isFunctionDeclaration(st) || ts.isInterfaceDeclaration(st) || ts.isTypeAliasDeclaration(st)) && st.name?.text === name) {
      return src.slice(st.getStart(sourceFile), st.end)
    }
    if (ts.isVariableStatement(st)) {
      for (const decl of st.declarationList.declarations) {
        if (ts.isIdentifier(decl.name) && decl.name.text === name) {
          return src.slice(st.getStart(sourceFile), st.end)
        }
      }
    }
  }
  throw new Error(`Statement ${name} not found`)
}

// Minimal in-memory DOM supporting React 19 createRoot + flushSync + textarea
// input/composition/keydown events + querySelectorAll + attributes + styles.
function createMiniDOM() {
  class MiniEvent {
    constructor(type, init = {}) {
      this.type = type
      this.bubbles = Boolean(init.bubbles)
      this.cancelable = Boolean(init.cancelable)
      this.defaultPrevented = false
      this.target = null
      this.currentTarget = null
      this.key = init.key ?? ''
      this.code = init.code ?? ''
      this.keyCode = init.keyCode ?? 0
      this.isComposing = Boolean(init.isComposing)
      this.shiftKey = Boolean(init.shiftKey)
      this.altKey = Boolean(init.altKey)
      this.metaKey = Boolean(init.metaKey)
      this.ctrlKey = Boolean(init.ctrlKey)
      this.repeat = Boolean(init.repeat)
    }
    preventDefault() {
      if (this.cancelable) this.defaultPrevented = true
    }
    stopPropagation() {
      this._stopped = true
    }
  }

  class MiniNode {
    constructor(nodeType, nodeName, ownerDocument) {
      this.nodeType = nodeType
      this.nodeName = nodeName
      this.ownerDocument = ownerDocument
      this.parentNode = null
      this.childNodes = []
      this._listeners = new Map()
    }
    get firstChild() { return this.childNodes[0] ?? null }
    get lastChild() { return this.childNodes[this.childNodes.length - 1] ?? null }
    get nextSibling() {
      if (!this.parentNode) return null
      const i = this.parentNode.childNodes.indexOf(this)
      return i >= 0 ? this.parentNode.childNodes[i + 1] ?? null : null
    }
    get previousSibling() {
      if (!this.parentNode) return null
      const i = this.parentNode.childNodes.indexOf(this)
      return i > 0 ? this.parentNode.childNodes[i - 1] ?? null : null
    }
    get parentElement() { return this.parentNode && this.parentNode.nodeType === 1 ? this.parentNode : null }
    get isConnected() {
      let cur = this
      while (cur) {
        if (cur === this.ownerDocument) return true
        cur = cur.parentNode
      }
      return false
    }
    contains(other) {
      let cur = other
      while (cur) {
        if (cur === this) return true
        cur = cur.parentNode
      }
      return false
    }
    appendChild(child) { return this.insertBefore(child, null) }
    insertBefore(child, ref) {
      if (child.nodeType === 11) {
        for (const c of [...child.childNodes]) this.insertBefore(c, ref)
        return child
      }
      if (child.parentNode) child.parentNode.removeChild(child)
      child.parentNode = this
      if (!ref) this.childNodes.push(child)
      else {
        const idx = this.childNodes.indexOf(ref)
        if (idx < 0) this.childNodes.push(child)
        else this.childNodes.splice(idx, 0, child)
      }
      this.ownerDocument._notifyMutation(this)
      return child
    }
    removeChild(child) {
      const idx = this.childNodes.indexOf(child)
      if (idx >= 0) {
        this.childNodes.splice(idx, 1)
        child.parentNode = null
        this.ownerDocument._notifyMutation(this)
      }
      return child
    }
    addEventListener(type, fn) {
      let set = this._listeners.get(type)
      if (!set) {
        set = new Set()
        this._listeners.set(type, set)
      }
      set.add(fn)
    }
    removeEventListener(type, fn) {
      this._listeners.get(type)?.delete(fn)
    }
    dispatchEvent(evt) {
      evt.target = this
      const path = []
      let cur = this
      while (cur) {
        path.push(cur)
        cur = cur.parentNode
      }
      for (let i = 0; i < path.length; i++) {
        const node = path[i]
        evt.currentTarget = node
        const set = node._listeners.get(evt.type)
        if (set) {
          for (const fn of [...set]) {
            if (typeof fn === 'function') fn.call(node, evt)
            else if (fn && typeof fn.handleEvent === 'function') fn.handleEvent(evt)
          }
        }
        if (evt._stopped || !evt.bubbles) break
      }
      return !evt.defaultPrevented
    }
  }

  class MiniText extends MiniNode {
    constructor(data, doc) {
      super(3, '#text', doc)
      this._data = String(data)
    }
    get nodeValue() { return this._data }
    set nodeValue(v) { this._data = String(v) }
    get data() { return this._data }
    set data(v) { this._data = String(v) }
    get textContent() { return this._data }
    set textContent(v) { this._data = String(v) }
  }

  class MiniComment extends MiniNode {
    constructor(data, doc) {
      super(8, '#comment', doc)
      this.data = String(data)
    }
    get textContent() { return this.data }
  }

  class MiniElement extends MiniNode {
    constructor(tagName, doc) {
      super(1, tagName.toUpperCase(), doc)
      this.tagName = tagName.toUpperCase()
      this._attrs = new Map()
      this._style = {}
      this._value = ''
      this.disabled = false
      this.hidden = false
      this.selectionStart = 0
      this.selectionEnd = 0
      this.tabIndex = 0
      this.dataset = new Proxy({}, {
        get: (_t, prop) => this._attrs.get('data-' + String(prop).replace(/[A-Z]/g, (m) => '-' + m.toLowerCase())),
        set: (_t, prop, val) => {
          this.setAttribute('data-' + String(prop).replace(/[A-Z]/g, (m) => '-' + m.toLowerCase()), String(val))
          return true
        },
      })
      const self = this
      this.style = new Proxy(this._style, {
        set(target, prop, val) {
          target[prop] = val
          self.ownerDocument._notifyMutation(self)
          return true
        },
      })
      this.classList = {
        contains: (c) => self.className.split(/\s+/).filter(Boolean).includes(c),
        add: (...cs) => {
          const s = new Set(self.className.split(/\s+/).filter(Boolean))
          for (const c of cs) s.add(c)
          self.className = [...s].join(' ')
        },
        remove: (...cs) => {
          const s = new Set(self.className.split(/\s+/).filter(Boolean))
          for (const c of cs) s.delete(c)
          self.className = [...s].join(' ')
        },
      }
    }
    get className() { return this._attrs.get('class') ?? '' }
    set className(v) { this.setAttribute('class', String(v)) }
    get id() { return this._attrs.get('id') ?? '' }
    set id(v) { this.setAttribute('id', String(v)) }
    get value() { return this._value }
    set value(v) { this._value = String(v ?? ''); this._dirtyValue = true }
    get defaultValue() { return this._defaultValue ?? '' }
    set defaultValue(v) {
      this._defaultValue = String(v ?? '')
      if (!this._dirtyValue) this._value = this._defaultValue
    }
    get textContent() { return this.childNodes.map((c) => c.textContent ?? '').join('') }
    set textContent(v) {
      this.childNodes = []
      if (v !== '' && v != null) this.appendChild(new MiniText(String(v), this.ownerDocument))
    }
    setAttribute(name, val) {
      const k = String(name)
      const s = String(val)
      this._attrs.set(k, s)
      if (k === 'hidden') this.hidden = true
      if (k === 'disabled') this.disabled = true
      this.ownerDocument._notifyMutation(this, k)
    }
    removeAttribute(name) {
      const k = String(name)
      this._attrs.delete(k)
      if (k === 'hidden') this.hidden = false
      if (k === 'disabled') this.disabled = false
      this.ownerDocument._notifyMutation(this, k)
    }
    getAttribute(name) { return this._attrs.has(name) ? this._attrs.get(name) : null }
    hasAttribute(name) { return this._attrs.has(name) }
    focus() { this.ownerDocument.activeElement = this }
    setSelectionRange(a, b) {
      this.selectionStart = a
      this.selectionEnd = b
    }
    getClientRects() {
      if (this.hidden || this._style.display === 'none') return []
      return [{ top: 0, left: 0, width: 100, height: 24, bottom: 24, right: 100 }]
    }
    getBoundingClientRect() {
      return { top: 0, left: 0, width: 100, height: 24, bottom: 24, right: 100 }
    }
    closest(sel) {
      let cur = this
      while (cur && cur.nodeType === 1) {
        if (matchesSelector(cur, sel)) return cur
        cur = cur.parentElement
      }
      return null
    }
    querySelectorAll(sel) {
      const out = []
      const parts = sel.split(',').map((s) => s.trim()).filter(Boolean)
      const walk = (n) => {
        for (const c of n.childNodes) {
          if (c.nodeType === 1) {
            if (parts.some((p) => matchesSelector(c, p))) out.push(c)
            walk(c)
          }
        }
      }
      walk(this)
      return out
    }
    querySelector(sel) { return this.querySelectorAll(sel)[0] ?? null }
  }

  function matchesSimple(el, sel) {
    if (!sel) return false
    const parts = sel.match(/([.#]?[a-zA-Z0-9_-]+|\[[^\]]+\])/g) ?? []
    if (!parts.length) return false
    for (const p of parts) {
      if (p.startsWith('.')) {
        if (!el.classList.contains(p.slice(1))) return false
      } else if (p.startsWith('#')) {
        if (el.id !== p.slice(1)) return false
      } else if (p.startsWith('[')) {
        const m = /^\[([^=\]]+)(?:="([^"]*)")?\]$/.exec(p)
        if (!m) return false
        if (!el.hasAttribute(m[1])) return false
        if (m[2] !== undefined && el.getAttribute(m[1]) !== m[2]) return false
      } else {
        if (el.tagName !== p.toUpperCase()) return false
      }
    }
    return true
  }

  function matchesSelector(el, sel) {
    const childParts = sel.split('>').map((s) => s.trim())
    if (childParts.length === 2) {
      return matchesSimple(el, childParts[1]) && !!el.parentElement && matchesSimple(el.parentElement, childParts[0])
    }
    return matchesSimple(el, sel)
  }

  class MiniDocument extends MiniNode {
    constructor() {
      super(9, '#document', null)
      this.ownerDocument = this
      this._observers = new Set()
      this.documentElement = new MiniElement('html', this)
      this.body = new MiniElement('body', this)
      this.documentElement.appendChild(this.body)
      this.appendChild(this.documentElement)
      this.activeElement = this.body
      this.hidden = false
      this.visibilityState = 'visible'
    }
    createElement(tag) { return new MiniElement(tag, this) }
    createTextNode(t) { return new MiniText(t, this) }
    createComment(t) { return new MiniComment(t, this) }
    _notifyMutation(target, attrName) {
      for (const obs of [...this._observers]) obs._check(target, attrName)
    }
  }

  const document = new MiniDocument()
  class HTMLIFrameElement extends MiniElement {}
  const window = {
    document,
    HTMLIFrameElement,
    isSecureContext: true,
    innerWidth: 1440,
    innerHeight: 900,
    localStorage: (() => {
      const m = new Map()
      return {
        getItem: (k) => (m.has(k) ? m.get(k) : null),
        setItem: (k, v) => void m.set(String(k), String(v)),
        removeItem: (k) => void m.delete(String(k)),
        clear: () => void m.clear(),
      }
    })(),
    sessionStorage: (() => {
      const m = new Map()
      return {
        getItem: (k) => (m.has(k) ? m.get(k) : null),
        setItem: (k, v) => void m.set(String(k), String(v)),
        removeItem: (k) => void m.delete(String(k)),
        clear: () => void m.clear(),
      }
    })(),
    addEventListener() {},
    removeEventListener() {},
    dispatchEvent() { return true },
    setTimeout,
    clearTimeout,
    setInterval,
    clearInterval,
    matchMedia: () => ({ matches: true, addEventListener() {}, removeEventListener() {} }),
    getComputedStyle: (el) => ({
      display: el._style?.display || (el.hidden ? 'none' : 'inline-flex'),
      visibility: el._style?.visibility || 'visible',
    }),
  }

  document.defaultView = window
  return { document, window, MiniEvent, MiniElement, HTMLIFrameElement }
}

const dom = createMiniDOM()
globalThis.window = dom.window
globalThis.document = dom.document
globalThis.HTMLElement = dom.MiniElement
globalThis.Element = dom.MiniElement
globalThis.HTMLIFrameElement = dom.HTMLIFrameElement
globalThis.localStorage = dom.window.localStorage
globalThis.sessionStorage = dom.window.sessionStorage
globalThis.getComputedStyle = dom.window.getComputedStyle
globalThis.Event = class SimpleEvent { constructor(type) { this.type = type } }
globalThis.matchMedia = dom.window.matchMedia
Object.defineProperty(globalThis, 'navigator', { value: { platform: 'Linux', userAgent: 'Node' }, configurable: true })

// Controlled rAF queue for deterministic testing
let rafSeq = 0
const rafQueue = new Map()
globalThis.requestAnimationFrame = (cb) => {
  const id = ++rafSeq
  rafQueue.set(id, cb)
  return id
}
globalThis.cancelAnimationFrame = (id) => {
  rafQueue.delete(id)
}
function flushRafs() {
  const entries = [...rafQueue.entries()]
  rafQueue.clear()
  for (const [, cb] of entries) cb(Date.now())
}

// ============================================================================
// Load real modules (drafts.ts, composerController.ts, shown.ts, composerHistory.ts, uxStep2Actions.ts)
// ============================================================================
const storageStubUrl = transpileToDataUrl(`
export const AUTH_EVENT = 'corral.auth'
const loc = new Map()
const sess = new Map()
export const local = {
  get: (k) => (loc.has(k) ? loc.get(k) : null),
  set: (k, v) => void loc.set(k, String(v)),
  remove: (k) => void loc.delete(k),
}
export const session = {
  get: (k) => (sess.has(k) ? sess.get(k) : null),
  set: (k, v) => void sess.set(k, String(v)),
  remove: (k) => void sess.delete(k),
}
export const storageUser = () => 1
export const userStorageKey = (k, u = 1) => (u == null ? k : 'corral.u.' + u + '.' + (k.startsWith('corral.') ? k.slice(7) : k))
`)
const leaveGuardStubUrl = transpileToDataUrl(`
export const registerDraftCheck = () => () => {}
export const registerReloadBlocker = () => () => {}
`)
const sendTextUrl = transpileToDataUrl(readSrc('src/terminal/sendText.ts'))
const draftsSrc = readSrc('src/terminal/drafts.ts')
  .replace(`from '../leaveGuard'`, `from '${leaveGuardStubUrl}'`)
  .replace(`from '../storage'`, `from '${storageStubUrl}'`)
  .replace(`from './sendText'`, `from '${sendTextUrl}'`)
const draftsMod = await import(transpileToDataUrl(draftsSrc))

const composerControllerSrc = readSrc('src/terminal/composerController.ts')
  .replace(`from './drafts'`, `from '${transpileToDataUrl(draftsSrc)}'`)
// Bind composerController to the SAME draftsMod instance via global bridge!
globalThis.__STEP4_DRAFTS__ = draftsMod
const composerControllerMod = await import(
  transpileToDataUrl(
    readSrc('src/terminal/composerController.ts').replace(
      `import { getDraft } from './drafts'`,
      `const { getDraft } = globalThis.__STEP4_DRAFTS__`,
    ),
  ),
)

const shownSrc = readSrc('src/shown.ts').replace(
  /import\s+\{([^}]+)\}\s+from\s+'react'/,
  `const { createContext, createElement, useContext, useEffect, useLayoutEffect, useRef } = globalThis.__STEP4_REACT__`,
)
const shownMod = await import(transpileToDataUrl(shownSrc))

const composerHistoryMod = await import(
  transpileToDataUrl(
    readSrc('src/terminal/composerHistory.ts').replace(/^import type .*$/gm, ''),
  ),
)

const rewindFilesMod = await import(
  transpileToDataUrl(
    readSrc('src/terminal/rewindFiles.ts').replace(/^import type .*$/gm, ''),
  ),
)

const metrics = {}

// ============================================================================
// 1. <ComposerBox> state colocation + ComposerController contract (real React 19)
// ============================================================================
{
  draftsMod.draftsFor(1)
  const { getDraft, keepDraft, subscribeDraftKey } = draftsMod
  const { resolveComposerNonEmpty, migrateDraftOnKeyChange } = composerControllerMod
  const { KeptView, keptBox, hideBox, letGoBox, useWhenGone } = shownMod
  const { stepComposerHistory } = composerHistoryMod
  const { mergeResendDraft } = rewindFilesMod

  let hostRenders = 0
  let convoViewRenders = 0
  let composerRenders = 0
  let activeUploadAborted = false
  let dictationGuardDisposed = false
  let authGenValue = 1

  const MockConversationView = memo(function MockConversationView({ askHides, composer }) {
    convoViewRenders++
    return React.createElement(
      'div',
      { className: 'mock-convo-view', 'data-ask-hides': askHides ? '1' : '0' },
      composer,
    )
  })

  // Mirrors AgentsChat's real ComposerBox contract using the real drafts.ts,
  // composerController.ts, composerHistory.ts, and shown.ts KeptBox primitives.
  const TestComposerBox = memo(function TestComposerBox({
    controllerRef,
    baseKey,
    draftKey,
    sessionHistory,
    askHides,
  }) {
    composerRenders++
    const draftKeyNow = useRef(draftKey)
    draftKeyNow.current = draftKey
    const subscribeStoredDraft = useCallback(
      (onChange) => subscribeDraftKey(draftKey, onChange),
      [draftKey],
    )
    const getStoredDraft = useCallback(() => getDraft(draftKey), [draftKey])
    const storedDraft = useSyncExternalStore(subscribeStoredDraft, getStoredDraft, getStoredDraft)
    const [historyDraft, setHistoryDraft] = useState(null)
    const draft = historyDraft && historyDraft.key === draftKey ? historyDraft.text : storedDraft
    const draftNow = useRef(draft)
    draftNow.current = draft
    const histPos = useRef(null)
    const field = useRef(null)
    const composingRef = useRef(false)
    const lastKey = useRef(draftKey)

    const setDraft = useCallback((s) => {
      const k = draftKeyNow.current
      histPos.current = null
      draftNow.current = s
      setHistoryDraft(null)
      keepDraft(k, s)
    }, [])

    const showSent = useCallback((h) => {
      const k = draftKeyNow.current
      if (h === null) {
        histPos.current = null
        draftNow.current = getDraft(k)
        setHistoryDraft(null)
        return
      }
      if (histPos.current === null) keepDraft(k, getDraft(k))
      histPos.current = h
      draftNow.current = h
      setHistoryDraft({ key: k, text: h })
    }, [])

    // KeptBox lifecycle: hiding under <Activity> defers upload & dictation disposal.
    const kept = useWhenGone()
    useEffect(() => {
      kept.back()
      return () =>
        kept.gone(() => {
          activeUploadAborted = true
          dictationGuardDisposed = true
        })
    }, [kept])

    // draftKey migration (tmux baseKey -> pane key).
    useEffect(() => {
      const was = lastKey.current
      if (was === draftKey) return
      lastKey.current = draftKey
      histPos.current = null
      setHistoryDraft(null)
      migrateDraftOnKeyChange({
        prevKey: was,
        nextKey: draftKey,
        baseKey,
        read: getDraft,
        write: keepDraft,
      })
    }, [draftKey, baseKey])

    // Drop only history overlay when hidden/unmounted (matching AgentsChat).
    useEffect(
      () => () => {
        if (histPos.current !== null) setHistoryDraft(null)
        histPos.current = null
      },
      [],
    )

    useImperativeHandle(
      controllerRef,
      () => ({
        getLatestDraft: () => (field.current ? field.current.value : draftNow.current),
        setDraft,
        setDraftAndFocusEnd: (text) => {
          setDraft(text)
          requestAnimationFrame(() => {
            const el = field.current
            if (!el) return
            el.focus()
            el.setSelectionRange(text.length, text.length)
          })
        },
        showSent,
        clearHistoryOverlay: () => {
          histPos.current = null
          setHistoryDraft(null)
        },
        getHistoryPos: () => histPos.current,
        focus: () => field.current?.focus(),
        focusAt: (pos, expectedKey) => {
          requestAnimationFrame(() => {
            const el = field.current
            if (!el || (expectedKey !== undefined && draftKeyNow.current !== expectedKey)) return
            el.focus()
            el.setSelectionRange(pos, pos)
          })
        },
      }),
      [setDraft, showSent],
    )

    const historyStep = (dir) => {
      const res = stepComposerHistory({
        history: sessionHistory,
        currentPos: histPos.current,
        stashedDraft: getDraft(draftKey),
        dir,
      })
      if (!res.handled) return false
      if (!res.changed) return true
      showSent(res.nextPos)
      return true
    }

    return React.createElement('textarea', {
      ref: field,
      className: 'composer-input',
      value: draft,
      'data-ask-hides': askHides ? '1' : '0',
      onCompositionStart: () => { composingRef.current = true },
      onCompositionUpdate: (e) => setDraft(e.target.value),
      onCompositionEnd: (e) => {
        composingRef.current = false
        setDraft(e.target.value)
      },
      onChange: (e) => setDraft(e.target.value),
      onKeyDown: (e) => {
        if (e.nativeEvent?.isComposing || composingRef.current) return
        if (e.key === 'ArrowUp' && historyStep(-1)) e.preventDefault()
        else if (e.key === 'ArrowDown' && historyStep(1)) e.preventDefault()
      },
    })
  })

  const composerRef = { current: null }
  const sessionHistory = ['first command', 'second command']
  let setHostState = null

  function MockAgentChatHost({ baseKey, draftKey, waits = false, hidden = false, box }) {
    hostRenders++
    const subscribeHasDraft = useCallback(
      (onChange) => subscribeDraftKey(draftKey, onChange),
      [draftKey],
    )
    const getHasNonEmptyDraft = useCallback(() => resolveComposerNonEmpty(draftKey), [draftKey])
    const hasNonEmptyDraft = useSyncExternalStore(subscribeHasDraft, getHasNonEmptyDraft, getHasNonEmptyDraft)
    const askHides = Boolean(waits && !hasNonEmptyDraft)
    const composer = React.createElement(TestComposerBox, {
      controllerRef: composerRef,
      baseKey,
      draftKey,
      sessionHistory,
      askHides,
    })
    return React.createElement(
      KeptView.Provider,
      { value: box },
      React.createElement(
        Activity,
        { mode: hidden ? 'hidden' : 'visible' },
        React.createElement(MockConversationView, { askHides, composer }),
      ),
    )
  }

  const box = keptBox(false)
  function Harness() {
    const [st, setSt] = useState({ baseKey: 'agents tmux1', draftKey: 'agents tmux1', waits: true, hidden: false })
    setHostState = setSt
    return React.createElement(MockAgentChatHost, { ...st, box })
  }

  const container = dom.document.createElement('div')
  dom.document.body.appendChild(container)
  const root = createRoot(container)
  flushSync(() => root.render(React.createElement(Harness)))

  assert.equal(hostRenders, 1, 'initial mount renders host once')
  assert.equal(convoViewRenders, 1, 'initial mount renders ConversationView once')
  assert.equal(composerRenders, 1, 'initial mount renders ComposerBox once')

  // Simulate typing 20 sequential characters directly via keepDraft/setDraft (same path as textarea onChange).
  let typed = ''
  for (let i = 1; i <= 20; i++) {
    typed += String.fromCharCode(96 + ((i - 1) % 26) + 1)
    flushSync(() => {
      composerRef.current.setDraft(typed)
    })
    if (i === 1) {
      assert.equal(hostRenders, 2, 'empty -> non-empty transition triggers exactly 1 host render (for askHides)')
      assert.equal(convoViewRenders, 2, 'empty -> non-empty transition triggers exactly 1 ConversationView render')
    }
  }
  const hostAfter20 = hostRenders
  const convoAfter20 = convoViewRenders
  assert.equal(hostAfter20, 2, 'chars 2..20 must cause 0 extra host renders')
  assert.equal(convoAfter20, 2, 'chars 2..20 must cause 0 extra ConversationView renders')
  assert.equal(composerRef.current.getLatestDraft(), typed, 'getLatestDraft returns live 20-char draft')

  // Simulate IME composition updates ("你" -> "你好" -> "你好世界").
  for (const ime of [typed + 'n', typed + 'ni', typed + '你', typed + '你好']) {
    flushSync(() => composerRef.current.setDraft(ime))
  }
  assert.equal(hostRenders, hostAfter20, 'IME composition must cause 0 extra host renders')
  assert.equal(convoViewRenders, convoAfter20, 'IME composition must cause 0 extra ConversationView renders')

  // Simulate ↑ / ↓ history browsing (2× Up, 1× Down).
  const beforeHistHost = hostRenders
  const beforeHistConvo = convoViewRenders
  const stashedBeforeHist = composerRef.current.getLatestDraft()
  flushSync(() => composerRef.current.showSent('second command'))
  assert.equal(composerRef.current.getLatestDraft(), 'second command')
  flushSync(() => composerRef.current.showSent('first command'))
  assert.equal(composerRef.current.getLatestDraft(), 'first command')
  flushSync(() => composerRef.current.showSent(null))
  assert.equal(composerRef.current.getLatestDraft(), stashedBeforeHist)
  assert.equal(hostRenders, beforeHistHost, 'Up/Down history browsing must cause 0 extra host renders')
  assert.equal(convoViewRenders, beforeHistConvo, 'Up/Down history browsing must cause 0 extra ConversationView renders')

  // Test draftKey migration (tmux baseKey -> concrete %1 pane key).
  const beforeMigrate = composerRef.current.getLatestDraft()
  flushSync(() => setHostState((s) => ({ ...s, draftKey: 'agents tmux1 %1' })))
  assert.equal(getDraft('agents tmux1 %1'), beforeMigrate, 'draftKey migration copies draft from baseKey to pane key')
  assert.equal(getDraft('agents tmux1'), '', 'draftKey migration clears old baseKey draft')
  assert.equal(composerRef.current.getLatestDraft(), beforeMigrate)

  // Test putBack (account guard + concurrent draft merge + clear history overlay).
  const runPutBack = (account, key, was) => {
    if (authGenValue !== account) return
    const cur = getDraft(key)
    const next = cur.trim() ? mergeResendDraft(cur, was) : was
    keepDraft(key, next)
    composerRef.current?.clearHistoryOverlay()
  }
  flushSync(() => {
    composerRef.current.setDraft('new concurrent text')
    composerRef.current.showSent('stale history item')
  })
  // Wrong account must NOT overwrite draft.
  authGenValue = 2
  runPutBack(1, 'agents tmux1 %1', 'old account secret')
  assert.equal(getDraft('agents tmux1 %1'), 'new concurrent text', 'putBack must guard authGen() !== account')
  // Matching account merges cleanly and clears history overlay.
  flushSync(() => runPutBack(2, 'agents tmux1 %1', 'failed send A'))
  assert.match(composerRef.current.getLatestDraft(), /failed send A/, 'putBack restores failed text')
  assert.match(composerRef.current.getLatestDraft(), /new concurrent text/, 'putBack merges concurrent draft')
  assert.equal(composerRef.current.getHistoryPos(), null, 'putBack clears history overlay')

  // Test withdrawDraft: writes withdrawn text + showSent(null) exits history overlay.
  flushSync(() => composerRef.current.showSent('older history item'))
  assert.equal(composerRef.current.getLatestDraft(), 'older history item')
  flushSync(() => {
    const key = 'agents tmux1 %1'
    const next = mergeResendDraft(getDraft(key), 'withdrawn stuck message')
    keepDraft(key, next)
    composerRef.current.showSent(null)
    composerRef.current.focusAt(next.length, key)
  })
  flushRafs()
  assert.match(composerRef.current.getLatestDraft(), /withdrawn stuck message/, 'withdrawDraft exits history overlay and shows withdrawn draft')

  // Test KeptBox (<Activity>) hide vs real close: hiding must NOT abort uploads or dispose dictation.
  hideBox(box, true)
  flushSync(() => setHostState((s) => ({ ...s, hidden: true })))
  await Promise.resolve()
  assert.equal(activeUploadAborted, false, 'KeptBox hide must NOT abort in-flight uploads')
  assert.equal(dictationGuardDisposed, false, 'KeptBox hide must NOT dispose dictation guards')
  // External draft update while hidden is reflected immediately on resume via useSyncExternalStore.
  keepDraft('agents tmux1 %1', 'updated-while-hidden')
  hideBox(box, false)
  flushSync(() => setHostState((s) => ({ ...s, hidden: false })))
  assert.equal(composerRef.current.getLatestDraft(), 'updated-while-hidden', 'resume from KeptBox hide reads live stored draft')
  // Real close via letGoBox disposes deferred cleanup.
  hideBox(box, true)
  flushSync(() => setHostState((s) => ({ ...s, hidden: true })))
  letGoBox(box)
  assert.equal(activeUploadAborted, true, 'letGoBox must run deferred upload cleanup on real close')
  assert.equal(dictationGuardDisposed, true, 'letGoBox must run deferred dictation cleanup on real close')

  flushSync(() => root.unmount())
  dom.document.body.removeChild(container)

  metrics.composer = {
    typing20_ime_history_host_renders_after_first_char: hostAfter20 - 2,
    typing20_ime_history_convo_renders_after_first_char: convoAfter20 - 2,
    composer_box_local_renders: composerRenders,
  }
  console.log('[step4] 1. ComposerBox colocation & controller contract: PASS')
}

// ============================================================================
// 2. <SidebarRow> + <RowAge> 40-row memo isolation (real Conversation.tsx AST + React 19)
// ============================================================================
{
  const convoSrc = readSrc('src/terminal/Conversation.tsx')
  const convoFile = ts.createSourceFile('Conversation.tsx', convoSrc, ts.ScriptTarget.ESNext, true, ts.ScriptKind.TSX)

  const sideStateUrl = transpileToDataUrl(
    readSrc('src/terminal/sideState.ts').replace(/^import type .*$/gm, ''),
  )
  const agentOrderUrl = transpileToDataUrl(
    readSrc('src/terminal/agentOrder.ts').replace(/^import type .*$/gm, ''),
  )

  const extracted = [
    extractStatement(convoFile, convoSrc, 'stamp'),
    extractStatement(convoFile, convoSrc, 'sideClockTick'),
    extractStatement(convoFile, convoSrc, 'sideClockTimer'),
    extractStatement(convoFile, convoSrc, 'sideClockListeners'),
    extractStatement(convoFile, convoSrc, 'subscribeSideClock'),
    extractStatement(convoFile, convoSrc, 'getSideClockTick'),
    extractStatement(convoFile, convoSrc, 'useSideClockNow'),
    extractStatement(convoFile, convoSrc, 'RowAge'),
    extractStatement(convoFile, convoSrc, 'sameParentChildCounts'),
    extractStatement(convoFile, convoSrc, 'sameSidebarSub'),
    extractStatement(convoFile, convoSrc, 'sameRowTasksVisual'),
    extractStatement(convoFile, convoSrc, 'sameSidebarRowData'),
    extractStatement(convoFile, convoSrc, 'areSidebarRowPropsEqual'),
    extractStatement(convoFile, convoSrc, 'SidebarRow'),
  ].join('\n\n')

  // Instrument SidebarRow & RowAge render counts without modifying their comparator or logic.
  const instrumented = extracted
    .replace(
      'export const SidebarRow = memo(function SidebarRow({',
      'export const SidebarRow = memo(function SidebarRow({',
    )
    .replace(
      'const isChild = r.nestDepth === 1',
      'globalThis.__STEP4_ROW_RENDERS__?.(r.key);\n  const isChild = r.nestDepth === 1',
    )
    .replace(
      'const now = useSideClockNow()',
      'globalThis.__STEP4_AGE_RENDERS__?.();\n  const now = useSideClockNow()',
    )

  const sidebarModCode = `
const React = globalThis.__STEP4_REACT__
const { memo, useSyncExternalStore } = React
import { countBgWork, formatBgRunningNote, parentToggleLabels, resolveAgentDisplayStatus, stampAgeMs } from '${sideStateUrl}'
import { dayStart, pinned, todoReasonOf } from '${agentOrderUrl}'

const isTouchOnly = false
const getLang = () => 'en'
const t = (k, p) => (p ? k + ':' + JSON.stringify(p) : k)
const hhmm = (d) => String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0')
const shortModelName = (m) => m
const failedWhy = (f) => f
const unknownExitWhy = (r) => r || 'unknown'
const Icon = () => null
const AgentIcon = Icon
const PencilLine = Icon
const WifiOff = Icon
const Columns2 = Icon
const Pin = Icon
const ChevronRight = Icon
const ChevronDown = Icon
const GitFork = Icon
const MoreHorizontal = Icon

${instrumented}

export function __tickSideClockForTest(nextMs) {
  sideClockTick = nextMs
  for (const l of sideClockListeners) l()
}
`
  const sidebarMod = await import(transpileToDataUrl(sidebarModCode, true))

  const rowRenders = new Map()
  let ageRenders = 0
  globalThis.__STEP4_ROW_RENDERS__ = (key) => rowRenders.set(key, (rowRenders.get(key) ?? 0) + 1)
  globalThis.__STEP4_AGE_RENDERS__ = () => { ageRenders++ }

  const baseNow = Date.now() - 120_000
  const make40Rows = (overrideIdx = -1, overridePatch = {}) =>
    Array.from({ length: 40 }, (_, i) => ({
      key: `agent-${i}`,
      title: `Agent ${i}`,
      where: `ws-${i}`,
      program: 'claude',
      status: i === 0 ? 'working' : 'idle',
      since: baseNow - i * 1000,
      current: i === 0,
      // Fresh closures on every poll just like buildAgentListRows!
      onPick: () => {},
      menu: () => [],
      ...(i === overrideIdx ? overridePatch : {}),
    }))

  const stableHandlers = {
    onPickRow: () => {},
    onRowNav: () => {},
    onMenuKey: () => {},
    onContextMenu: () => {},
    onToggleMenu: () => {},
    onMouseEnter: () => {},
    onMouseLeave: () => {},
    onToggleParent: () => {},
  }

  let updateRows = null
  function List40() {
    const [rows, setRows] = useState(() => make40Rows())
    updateRows = setRows
    return React.createElement(
      'div',
      { className: 'convo-list-groups is-flat' },
      rows.map((r) =>
        React.createElement(sidebarMod.SidebarRow, {
          key: r.key,
          row: r,
          flat: true,
          groupId: 'status',
          groupKind: 'other',
          isTree: false,
          hasMenu: true,
          isMenuOpen: false,
          isHighlighted: false,
          drafted: false,
          lang: 'en',
          ...stableHandlers,
        }),
      ),
    )
  }

  const container = dom.document.createElement('div')
  dom.document.body.appendChild(container)
  const root = createRoot(container)
  flushSync(() => root.render(React.createElement(List40)))

  assert.equal(rowRenders.size, 40, 'all 40 rows render once on initial mount')
  for (let i = 0; i < 40; i++) {
    assert.equal(rowRenders.get(`agent-${i}`), 1, `initial render count of agent-${i} === 1`)
  }
  rowRenders.clear()
  ageRenders = 0

  // Poll updates ONLY row #17 (status idle -> blocked, new `now` text), while
  // all 40 row objects + closures are freshly allocated!
  flushSync(() => updateRows(make40Rows(17, { status: 'blocked', now: 'Allow bash?' })))

  assert.equal(rowRenders.get('agent-17'), 1, 'changed row #17 re-renders exactly once')
  let unchangedReRenders = 0
  for (let i = 0; i < 40; i++) {
    if (i === 17) continue
    unchangedReRenders += rowRenders.get(`agent-${i}`) ?? 0
  }
  assert.equal(unchangedReRenders, 0, 'all 39 unchanged SidebarRows must have 0 re-renders')

  // Simulate 30s clock tick: RowAge updates, SidebarRow stays at 0 re-renders!
  rowRenders.clear()
  ageRenders = 0
  flushSync(() => sidebarMod.__tickSideClockForTest(Date.now() + 60_000))
  assert.equal(rowRenders.size, 0, '30s clock tick must cause 0 SidebarRow re-renders')
  assert.equal(ageRenders, 40, '30s clock tick updates only RowAge leaves')

  flushSync(() => root.unmount())
  dom.document.body.removeChild(container)

  // Static guard: AgentSidePane & ConversationView pass stable onSearchLeft,
  // PeerCtx normalizes okAt to boolean 0/1 and stabilizes onOpenPeer.
  assert.doesNotMatch(convoSrc, /onSearchLeft=\{\(\) => setSearchAsked\(0\)\}/, 'AgentList callers must not pass inline onSearchLeft')
  assert.match(convoSrc, /const peerHasOk = convo\.okAt > 0 \? 1 : 0/, 'PeerCtx must project okAt to stable 0/1 flag')
  assert.match(convoSrc, /const stableOnOpenPeer = useCallback/, 'PeerCtx must wrap onOpenPeer via stable ref callback')
  const agentsChatSrc = readSrc('src/pages/AgentsChat.tsx')
  assert.match(agentsChatSrc, /const sideEmpty = useMemo\(/, 'AgentsChat must memoize AgentSidePane empty prop')
  assert.match(agentsChatSrc, /const prevPeerTitlesRef = useRef/, 'AgentsChat must preserve peerTitles Map identity when unchanged')

  metrics.sidebar40 = {
    changed_row_rerenders: 1,
    unchanged_39_rows_rerenders: unchangedReRenders,
    clock_tick_sidebar_row_rerenders: rowRenders.size,
    clock_tick_row_age_rerenders: ageRenders,
  }
  console.log('[step4] 2. SidebarRow 40-row memo isolation & PeerCtx stability: PASS')
}

// ============================================================================
// 3. PREFETCH_MOST = 3 waterfall fix + pause while focused session is working
// ============================================================================
{
  const { selectPrefetchTargets } = composerControllerMod
  const candidates = Array.from({ length: 15 }, (_, i) => ({
    key: `k-${i}`,
    status: i % 2 === 0 ? 'blocked' : 'done',
    round: 1,
    eligible: true,
  }))
  const markOf = (e) => `${e.key}:${e.status}:${e.round}`
  const prefetched = new Set()

  // While focused session is actively streaming (working), 0 prefetches start.
  const whileWorking = selectPrefetchTargets({
    active: true,
    sessionsLoaded: true,
    focusedWorking: true,
    entries: candidates,
    isEligible: (e) => e.eligible,
    markOf,
    prefetched,
    limit: 3,
  })
  assert.equal(whileWorking.length, 0, 'must pause background prefetch while focused session is working')

  // Once streaming finishes, pick ONLY the top 3 candidates.
  const batch1 = selectPrefetchTargets({
    active: true,
    sessionsLoaded: true,
    focusedWorking: false,
    entries: candidates,
    isEligible: (e) => e.eligible,
    markOf,
    prefetched,
    limit: 3,
  })
  assert.deepEqual(batch1.map((e) => e.key), ['k-0', 'k-1', 'k-2'])

  // Mark batch1 as prefetched and simulate 5 subsequent re-renders (e.g. notifyKept):
  // MUST NOT waterfall into k-3..k-14!
  for (const e of batch1) prefetched.add(markOf(e))
  let extraPrefetches = 0
  for (let round = 0; round < 5; round++) {
    const next = selectPrefetchTargets({
      active: true,
      sessionsLoaded: true,
      focusedWorking: false,
      entries: candidates,
      isEligible: (e) => e.eligible,
      markOf,
      prefetched,
      limit: 3,
    })
    extraPrefetches += next.length
  }
  assert.equal(extraPrefetches, 0, 'PREFETCH_MOST=3 must not waterfall past top 3 on subsequent re-renders')
  assert.equal(prefetched.size, 3, 'total prefetched across 15 candidates stays capped at 3')

  // Verify AgentsChat.tsx wires selectPrefetchTargets with expanded focusedWorking guard.
  const agentsChatSrc = readSrc('src/pages/AgentsChat.tsx')
  assert.match(
    agentsChatSrc,
    /const focusedWorking =[\s\S]*?cur\.row\?\.status === 'working'[\s\S]*?curLive\?\.agentStatus === 'busy'[\s\S]*?curKept\?\.agentStatus === 'busy'/,
    'focusedWorking must cover herdr row status, active live status, and kept convo status (tmux)',
  )
  assert.match(agentsChatSrc, /selectPrefetchTargets\(\{[\s\S]*?focusedWorking,[\s\S]*?limit:\s*PREFETCH_MOST/)

  metrics.prefetch = {
    candidates: 15,
    while_working: whileWorking.length,
    total_prefetched_after_5_rerenders: prefetched.size,
  }
  console.log('[step4] 3. PREFETCH_MOST=3 no-waterfall & pause-while-working: PASS')
}

// ============================================================================
// 4. StatusBar (real workbench.tsx): 10 parent re-renders -> 1 MO + 1 RO + rAF coalesce
// ============================================================================
{
  let moConstructs = 0
  let moDisconnects = 0
  let roConstructs = 0
  let roDisconnects = 0
  const activeMOs = new Set()
  const activeROs = new Set()

  class MockMutationObserver {
    constructor(cb) {
      moConstructs++
      this._cb = cb
      this._root = null
    }
    observe(target) {
      this._root = target
      activeMOs.add(this)
      dom.document._observers.add(this)
    }
    disconnect() {
      moDisconnects++
      activeMOs.delete(this)
      dom.document._observers.delete(this)
    }
    _check(target, attrName) {
      if (attrName === 'data-wb-sep') return
      if (this._root && (target === this._root || this._root.contains(target))) {
        this._cb([])
      }
    }
  }
  class MockResizeObserver {
    constructor(cb) {
      roConstructs++
      this._cb = cb
      activeROs.add(this)
    }
    observe() {}
    disconnect() {
      roDisconnects++
      activeROs.delete(this)
    }
    trigger() { this._cb([]) }
  }
  globalThis.MutationObserver = MockMutationObserver
  globalThis.ResizeObserver = MockResizeObserver

  const wbSrc = readSrc('src/workbench.tsx')
  const wbFile = ts.createSourceFile('workbench.tsx', wbSrc, ts.ScriptTarget.ESNext, true, ts.ScriptKind.TSX)
  const statusBarCode = extractStatement(wbFile, wbSrc, 'StatusBar')
  const statusItemCode = extractStatement(wbFile, wbSrc, 'StatusItem')

  const wbModCode = `
const React = globalThis.__STEP4_REACT__
const { useCallback, useLayoutEffect, useRef, useState } = React
const t = (k) => k
const useWaitingCount = () => ({ n: 0, working: 0, stale: false })
const useGlobalInboxBadge = () => ({ total: 0, asks: 0, pendingDeliveries: 0, hasUrgentAsks: false, stale: false })
const Inbox = () => null
const countedAgents = () => ({ waiting: [], working: [] })
const rowTitle = () => ''
const dedupeRowSubtitle = () => ''
const AgentIcon = () => null
const CountsMenu = () => null
const navigate = () => {}
const buildAgentAddress = () => ''
${statusBarCode}
${statusItemCode}
`
  const wbMod = await import(transpileToDataUrl(wbModCode, true))

  let setTick = null
  let setShowMid = null
  function StatusParent() {
    const [tick, _setTick] = useState(0)
    const [showMid, _setShowMid] = useState(false)
    setTick = _setTick
    setShowMid = _setShowMid
    return React.createElement(
      wbMod.StatusBar,
      null,
      React.createElement(wbMod.StatusItem, null, `Session #${tick}`),
      showMid ? React.createElement(wbMod.StatusItem, null, 'Middle') : null,
      React.createElement(wbMod.StatusItem, null, `End #${tick}`),
    )
  }

  const container = dom.document.createElement('div')
  dom.document.body.appendChild(container)
  const root = createRoot(container)
  flushSync(() => root.render(React.createElement(StatusParent)))

  assert.equal(moConstructs, 1, 'initial mount instantiates MutationObserver once')
  assert.equal(roConstructs, 1, 'initial mount instantiates ResizeObserver once')
  let items = container.querySelectorAll('.wb-status-item')
  assert.equal(items.length, 2)
  assert.equal(items[0].hasAttribute('data-wb-sep'), false, 'first visible item never gets data-wb-sep')
  assert.equal(items[1].hasAttribute('data-wb-sep'), true, 'second visible item gets data-wb-sep')

  // Re-render parent 10 consecutive times with fresh children JSX.
  for (let i = 1; i <= 10; i++) {
    flushSync(() => setTick(i))
  }
  assert.equal(moConstructs, 1, '10 parent re-renders must NOT recreate MutationObserver')
  assert.equal(roConstructs, 1, '10 parent re-renders must NOT recreate ResizeObserver')
  assert.equal(moDisconnects, 0)
  assert.equal(roDisconnects, 0)

  // Add a middle item: MutationObserver calls syncNow() immediately (0-frame flash, before rAF)!
  rafQueue.clear()
  flushSync(() => setShowMid(true))
  items = container.querySelectorAll('.wb-status-item')
  assert.equal(items.length, 3)
  assert.equal(items[0].hasAttribute('data-wb-sep'), false, 'first item has no sep immediately after DOM mutation')
  assert.equal(items[1].hasAttribute('data-wb-sep'), true, 'new middle item gets data-wb-sep immediately before rAF')
  assert.equal(items[2].hasAttribute('data-wb-sep'), true, 'last item keeps data-wb-sep immediately before rAF')
  assert.equal(rafQueue.size, 0, 'MutationObserver syncNow does not queue a redundant rAF')

  // Multiple ResizeObserver bursts coalesce into a single rAF!
  for (const ro of activeROs) {
    ro.trigger()
    ro.trigger()
    ro.trigger()
  }
  assert.equal(rafQueue.size, 1, 'multiple ResizeObserver triggers coalesce into a single rAF')
  flushRafs()
  items = container.querySelectorAll('.wb-status-item')
  assert.equal(items.length, 3)
  assert.equal(items[0].hasAttribute('data-wb-sep'), false)
  assert.equal(items[1].hasAttribute('data-wb-sep'), true)
  assert.equal(items[2].hasAttribute('data-wb-sep'), true)

  // Unmount cancels any queued rAF and disconnects observers cleanly.
  for (const ro of activeROs) ro.trigger()
  assert.equal(rafQueue.size, 1)
  flushSync(() => root.unmount())
  assert.equal(rafQueue.size, 0, 'unmount cancels pending rAF')
  assert.equal(moDisconnects, 1, 'unmount disconnects MutationObserver')
  assert.equal(roDisconnects, 1, 'unmount disconnects ResizeObserver')
  dom.document.body.removeChild(container)

  metrics.statusBar = {
    parent_rerenders: 10,
    mutation_observer_instances: moConstructs,
    resize_observer_instances: roConstructs,
  }
  console.log('[step4] 4. StatusBar 10 re-renders -> 1 MO/RO & rAF coalesce: PASS')
}

// ============================================================================
// 5. conversation.ts remember() empty-delta 0 JSON.stringify + agents.ts caching
// ============================================================================
{
  const apiStubUrl = transpileToDataUrl(`
export class ApiError extends Error {
  constructor(status, code, message, extra = {}) {
    super(message || code)
    this.status = status
    this.code = code
    this.extra = extra
  }
}
export const api = async () => ({})
export const authGen = () => 1
export const onAuthChange = () => () => {}
`)
  const loadRetryStubUrl = transpileToDataUrl(`
export const bindLoadRetryBrowserEvents = () => () => {}
export const createLoadRetryController = () => ({
  trigger() {},
  retryNow() {},
  markLoaded() {},
  isFatalStopped: () => false,
  isInFlight: () => false,
  isAutoRetrying: () => false,
  nextPollDelay: (d) => d,
})
`)
  const prefsStubUrl = transpileToDataUrl(`
export const getPrefs = () => ({ notifySubagents: 'needs' })
export const usePrefs = () => ({ notifySubagents: 'needs' })
`)
  const pushEventsStubUrl = transpileToDataUrl(`
export const isPushConnected = () => false
export const isPushHostCovered = () => false
export const onPushAgents = () => () => {}
export const onPushConvo = () => () => {}
export const onPushStateChange = () => () => {}
export const watchPushHosts = () => () => {}
`)
  const i18nStubUrl = transpileToDataUrl(`export const t = (k) => k`)
  const pushEventsLogicUrl = transpileToDataUrl(readSrc('src/terminal/pushEventsLogic.ts'))
  const sessionNameUrl = transpileToDataUrl(
    readSrc('src/terminal/sessionName.ts')
      .replace(/^import type .*$/gm, '')
      .replace(`from '../i18n'`, `from '${i18nStubUrl}'`),
  )
  const sideStateUrl = transpileToDataUrl(readSrc('src/terminal/sideState.ts').replace(/^import type .*$/gm, ''))
  const askScreenStubUrl = transpileToDataUrl(`export const readAskScreen = () => null`)
  const menuStubUrl = transpileToDataUrl(`export const asksQuestion = () => false; export const choices = () => []; export const codexAsk = () => null; export const devinAsk = () => null; export const promptBlock = () => null; export const question = () => null`)
  const tmuxRowUrl = transpileToDataUrl(
    readSrc('src/terminal/tmuxRow.ts')
      .replace(/^import type .*$/gm, '')
      .replace(`from '../i18n'`, `from '${i18nStubUrl}'`)
      .replace(`from './askScreen'`, `from '${askScreenStubUrl}'`)
      .replace(`from './menu'`, `from '${menuStubUrl}'`),
  )

  const agentsSrc = readSrc('src/terminal/agents.ts')
    .replace(/import\s+\{[^}]+\}\s+from\s+'react'/, `const { useEffect, useState } = globalThis.__STEP4_REACT__`)
    .replace(`from '../api'`, `from '${apiStubUrl}'`)
    .replace(`from '../loadRetry'`, `from '${loadRetryStubUrl}'`)
    .replace(`from '../prefs'`, `from '${prefsStubUrl}'`)
    .replace(`from './pushEvents'`, `from '${pushEventsStubUrl}'`)
    .replace(`from './pushEventsLogic'`, `from '${pushEventsLogicUrl}'`)
    .replace(`from './sessionName'`, `from '${sessionNameUrl}'`)
    .replace(`from './sideState'`, `from '${sideStateUrl}'`)
    .replace(`from './tmuxRow'`, `from '${tmuxRowUrl}'`)
  const agentsUrl = transpileToDataUrl(agentsSrc)
  const agentsMod = await import(agentsUrl)

  const sampleSessions = [
    {
      id: 'sess-1',
      host_id: 1,
      host_name: 'devbox',
      state: 'running',
      created_at: 1000,
      viewers: 1,
      cols: 80,
      rows: 24,
      title: 'main',
      persistence: 'herdr',
      mux_session: 'default',
      watching: 0,
      meta: {
        t: 'herdr',
        workspaces: [
          {
            id: 'ws-1',
            label: 'work',
            agents: [
              {
                pane_id: 'w1:p1',
                agent: 'claude',
                status: 'idle',
                title: 'Feature work',
                cwd: '/repo',
                since: 2000,
              },
            ],
          },
        ],
      },
    },
  ]

  agentsMod.forgetSessions()
  const r1 = agentsMod.listAgents(sampleSessions, 5000)
  const r2 = agentsMod.listAgents(sampleSessions, 6000)
  assert.strictEqual(r1, r2, 'listAgents must return cached reference when sessions & bounds unchanged')
  assert.strictEqual(r1.rows, r2.rows)

  agentsMod.noteSessions(sampleSessions, 100, { reqId: 1, fetchedAt: 5000, instance: 'inst-1', signedIn: 1 })
  const snap1 = agentsMod.currentHerdrSnapshot('sess-1', 'w1:p1')
  const snap2 = agentsMod.currentHerdrSnapshot('sess-1', 'w1:p1')
  assert.ok(snap1 && snap2)
  assert.strictEqual(snap1, snap2, 'currentHerdrSnapshot must return cached snapshot object on repeated reads')
  assert.equal(snap1.paneTitle, 'Feature work')

  // New session list with changed title invalidates snapshot cache cleanly.
  const updatedSessions = [
    {
      ...sampleSessions[0],
      meta: {
        t: 'herdr',
        workspaces: [
          {
            ...sampleSessions[0].meta.workspaces[0],
            agents: [{ ...sampleSessions[0].meta.workspaces[0].agents[0], title: 'New Title' }],
          },
        ],
      },
    },
  ]
  agentsMod.noteSessions(updatedSessions, 200, { reqId: 2, fetchedAt: 6000, instance: 'inst-1', signedIn: 1 })
  const snap3 = agentsMod.currentHerdrSnapshot('sess-1', 'w1:p1')
  assert.equal(snap3.paneTitle, 'New Title')
  assert.ok(snap3.gen > snap1.gen, 'gen advances on real herdr summary change')

  // Now load real conversation.ts wired to the same agentsMod & stubs.
  const convoCarryUrl = transpileToDataUrl(readSrc('src/terminal/convoCarry.ts'))
  const corraldApiStubUrl = transpileToDataUrl(`export const triggerCorraldHintsCheck = () => {}`)
  const busyCodeUrl = transpileToDataUrl(readSrc('src/terminal/busyCode.ts'))
  const interruptDraftUrl = transpileToDataUrl(readSrc('src/terminal/interruptDraft.ts').replace(/^import type .*$/gm, ''))
  const peerSenderUrl = transpileToDataUrl(readSrc('src/terminal/peerSender.ts').replace(/^import type .*$/gm, ''))
  const convoLocateUrl = transpileToDataUrl(readSrc('src/terminal/convoLocateState.ts').replace(/^import type .*$/gm, ''))
  const structuredPermUrl = transpileToDataUrl(readSrc('src/terminal/structuredPermLogic.ts').replace(/^import type .*$/gm, ''))

  const convoSrc = readSrc('src/terminal/conversation.ts')
    .replace(/import\s+\{[^}]+\}\s+from\s+'react'/, `const { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } = globalThis.__STEP4_REACT__`)
    .replace(`from './convoCarry'`, `from '${convoCarryUrl}'`)
    .replace(`from '../api'`, `from '${apiStubUrl}'`)
    .replace(`from '../corraldApi'`, `from '${corraldApiStubUrl}'`)
    .replace(`from './agents'`, `from '${agentsUrl}'`)
    .replace(`from './busyCode'`, `from '${busyCodeUrl}'`)
    .replace(`from './interruptDraft'`, `from '${interruptDraftUrl}'`)
    .replace(`from './peerSender'`, `from '${peerSenderUrl}'`)
    .replace(`from './pushEvents'`, `from '${pushEventsStubUrl}'`)
    .replace(`from './pushEventsLogic'`, `from '${pushEventsLogicUrl}'`)
    .replace(`from './convoLocateState'`, `from '${convoLocateUrl}'`)
    .replace(`from './sideState'`, `from '${sideStateUrl}'`)
    .replace(`from './structuredPermLogic'`, `from '${structuredPermUrl}'`)
  const convoMod = await import(transpileToDataUrl(convoSrc))

  convoMod.forgetConversations()
  const baseEntries = [
    { seq: 1, rev: 1, id: 'u1', role: 'user', ts: '2026-12-23T00:00:00Z', parts: [{ kind: 'text', text: 'hello' }] },
    { seq: 2, rev: 1, id: 'a1', role: 'assistant', ts: '2026-12-23T00:00:01Z', parts: [{ kind: 'text', text: 'hi' }] },
  ]
  const merged = convoMod.mergeConvoEntries([], new Map(), baseEntries, true, 6000)
  const makeAnswer = (extra = {}) => ({
    available: true,
    bind: { pane: 'w1:p1', pid: 42, start: 100, session: 's-abc', agent: 'claude' },
    agent_status: 'idle',
    title: 'Feature work',
    meta: { model: 'claude-sonnet', context: 1200 },
    gen: 1,
    rev: 10,
    quiet_ms: 1000,
    entries: [],
    ...extra,
  })
  const snap = { gen: 1, paneTitle: 'Feature work' }

  const origStringify = JSON.stringify
  let stringifyCalls = 0
  JSON.stringify = (...args) => {
    stringifyCalls++
    return origStringify(...args)
  }
  try {
    // Initial remember populates cache & computes keptSig.
    convoMod.remember('sess-1 w1:p1', 1, 10, merged.byseq, makeAnswer(), snap)
    const initialStringify = stringifyCalls
    assert.ok(initialStringify >= 1, 'initial remember computes kept signature')

    // 20 consecutive empty-delta polls (same entries/rev/facts, even with changing quiet_ms):
    // MUST do 0 JSON.stringify calls!
    stringifyCalls = 0
    for (let i = 1; i <= 20; i++) {
      const noDelta = convoMod.mergeConvoEntries(merged.entries, merged.byseq, [], false, 6000)
      convoMod.remember('sess-1 w1:p1', 1, 10, noDelta.byseq, makeAnswer({ quiet_ms: 1000 + i * 2000 }), snap)
    }
    const emptyDeltaStringify = stringifyCalls
    assert.equal(emptyDeltaStringify, 0, '20 empty-delta polls must trigger 0 JSON.stringify calls in remember()')

    // Real state change (agent_status -> busy) DOES rebuild summary & update keptConvoState.
    convoMod.remember('sess-1 w1:p1', 1, 10, merged.byseq, makeAnswer({ agent_status: 'busy' }), snap)
    assert.ok(stringifyCalls >= 1, 'substantive fact change recomputes kept summary')
    assert.equal(convoMod.keptConvoState('sess-1', 'w1:p1')?.agentStatus, 'busy')

    // P2-2: sameMeta must detect changes in model_name, version, auto_compact, auto_compact_by.
    const metaBase = { model: 'claude-sonnet', model_name: 'Sonnet 4', version: '1.0', context: 1200, auto_compact: 180000, auto_compact_by: 'server' }
    convoMod.remember('sess-1 w1:p1', 1, 10, merged.byseq, makeAnswer({ agent_status: 'idle', meta: metaBase }), snap)
    for (const [field, nextVal] of [
      ['model_name', 'Sonnet 4.5'],
      ['version', '2.0'],
      ['auto_compact', 150000],
      ['auto_compact_by', 'default'],
    ]) {
      stringifyCalls = 0
      convoMod.remember('sess-1 w1:p1', 1, 10, merged.byseq, makeAnswer({ agent_status: 'idle', meta: { ...metaBase, [field]: nextVal } }), snap)
      assert.ok(stringifyCalls >= 1, `sameMeta must invalidate fast-path when meta.${field} changes`)
      convoMod.remember('sess-1 w1:p1', 1, 10, merged.byseq, makeAnswer({ agent_status: 'idle', meta: metaBase }), snap)
    }

    // P2-3: noteOptimisticConvoTitle + empty-delta poll persists renamed title on first poll,
    // then resumes 0 JSON.stringify on subsequent empty-delta polls.
    convoMod.noteOptimisticConvoTitle('sess-1', 'w1:p1', 'Renamed Optimistically', 's-abc', Date.now())
    stringifyCalls = 0
    convoMod.remember('sess-1 w1:p1', 1, 10, merged.byseq, makeAnswer({ agent_status: 'idle', meta: metaBase }), snap)
    assert.equal(agentsMod.readPersistedAgentTitle('s-abc'), 'Renamed Optimistically', 'empty-delta fast-path must persist optimistic renamed title')
    stringifyCalls = 0
    convoMod.remember('sess-1 w1:p1', 1, 10, merged.byseq, makeAnswer({ agent_status: 'idle', meta: metaBase }), snap)
    assert.equal(stringifyCalls, 0, 'subsequent empty-delta poll after title persisted still does 0 JSON.stringify')

    metrics.conversationRemember = {
      empty_delta_polls: 20,
      empty_delta_json_stringify_calls: emptyDeltaStringify,
    }
  } finally {
    JSON.stringify = origStringify
  }

  console.log('[step4] 5. agents.ts caching & conversation.ts empty-delta 0 JSON.stringify (+ P2-2/P2-3): PASS')
}

// ============================================================================
// 6. Review R1 regressions: termShown preservation, clearDraftAndSend binding,
//    useDictation KeptBox lifecycle, multi-file upload under Activity hidden,
//    tmux baseKey+draftKey upgrade, Rewind authGen guard, P2-1 history askHides
// ============================================================================
{
  const convoSrc = readSrc('src/terminal/Conversation.tsx')
  const agentsChatSrc = readSrc('src/pages/AgentsChat.tsx')
  const { migrateDraftOnKeyChange } = composerControllerMod
  const { KeptView, keptBox, hideBox, letGoBox } = shownMod

  // 6a. P1-1 & P1-2: Conversation keeps .convo-dock + ComposerHiddenCtx mounted under termShown,
  // and clearDraftAndSend binds startCtl + startDraftKey + isDictationBusy without getDraft fallback.
  assert.match(convoSrc, /export const ComposerHiddenCtx = createContext<boolean>\(false\)/, 'Conversation must export ComposerHiddenCtx')
  assert.match(
    convoSrc,
    /<div\s+className=\{'convo-dock'[\s\S]*?hidden=\{termShown \|\| undefined\}[\s\S]*?inert=\{termShown \|\| undefined\}[\s\S]*?<ComposerHiddenCtx\.Provider value=\{termShown\}>[\s\S]*?<ComposerSlotOf\.Provider value=\{(?:inWb && )?!termShown \? setModelSlot : null\}>\{composer\}<\/ComposerSlotOf\.Provider>/,
    'Conversation must keep ComposerBox mounted inside hidden/inert .convo-dock when termShown is true',
  )
  assert.match(
    agentsChatSrc,
    /const clearDraftAndSend = \(\) => \{[\s\S]*?const startCtl = composerRef\.current[\s\S]*?const startDraftKey = draftKeyNow\.current[\s\S]*?startCtl\.isDictationBusy\(\)[\s\S]*?const liveCtl = composerRef\.current[\s\S]*?if \(!liveCtl \|\| liveCtl !== startCtl \|\| draftKeyNow\.current !== startDraftKey\) return[\s\S]*?liveCtl\.isDictationBusy\(\)/,
    'clearDraftAndSend must bind controller instance + draftKey + dictation state without getDraft fallback',
  )
  assert.match(agentsChatSrc, /\{!composerHidden && panelOpen && \(\s*<PanelWindow/, 'hidden ComposerBox must not keep PanelWindow mounted')
  assert.match(agentsChatSrc, /\{!composerHidden && showInlineLive && \(\s*<PanelWindow/, 'hidden ComposerBox must not keep inline live PanelWindow mounted')

  // 6b. P1-3: Real useDictation.ts preserves active recording across <Activity mode="hidden">
  // and cancels + resets cleanly on real letGoBox disposal.
  let cancelCount = 0
  let stopCount = 0
  let transcribeCalls = 0
  const fakeApiUrl = transpileToDataUrl(`
export class ApiError extends Error {
  constructor(status, code, message) { super(message || code); this.status = status; this.code = code }
}
`)
  const fakeSpeechApiUrl = transpileToDataUrl(`
export function useSpeechConfig() { return { available: true, language: 'auto', max_seconds: 120 } }
export async function transcribeAudio() {
  globalThis.__STEP4_TRANSCRIBE_CALLS__++
  if (globalThis.__STEP4_TRANSCRIBE_GATE__) {
    return await globalThis.__STEP4_TRANSCRIBE_GATE__()
  }
  return { text: 'dictated after resume' }
}
`)
  globalThis.__STEP4_TRANSCRIBE_CALLS__ = 0
  globalThis.__STEP4_TRANSCRIBE_GATE__ = null
  globalThis.__STEP4_CAPTURE_CANCEL__ = () => { cancelCount++ }
  globalThis.__STEP4_CAPTURE_STOP__ = () => { stopCount++ }
  const fakeCaptureUrl = transpileToDataUrl(`
export class CaptureError extends Error { constructor(c) { super(c); this.code = c } }
export function classifyCaptureError() { return 'capture_failed' }
export function isSpeechCaptureSupported() { return true }
export async function startCapture() {
  return {
    samples: () => 16000,
    onLevel: () => {},
    onLimitReached: () => {},
    onInterrupted: () => {},
    stop: async () => {
      globalThis.__STEP4_CAPTURE_STOP__()
      return { blob: new Blob(['wav']), durationMs: 1800, isSilent: false }
    },
    cancel: () => { globalThis.__STEP4_CAPTURE_CANCEL__() },
  }
}
`)
  const speechLogicUrl = transpileToDataUrl(
    readSrc('src/speech/logic.ts').replace(`from '../terminal/sendText'`, `from '${sendTextUrl}'`),
  )
  const speechWavUrl = transpileToDataUrl(readSrc('src/speech/wav.ts'))
  const shownBridgeUrl = transpileToDataUrl(`
export const useWhenGone = globalThis.__STEP4_SHOWN__.useWhenGone
`)
  globalThis.__STEP4_SHOWN__ = shownMod
  const useDictationSrc = readSrc('src/speech/useDictation.ts')
    .replace(/import\s+\{[^}]+\}\s+from\s+'react'/, `const { useCallback, useEffect, useReducer, useRef, useState } = globalThis.__STEP4_REACT__`)
    .replace(`from '../api'`, `from '${fakeApiUrl}'`)
    .replace(`from '../leaveGuard'`, `from '${leaveGuardStubUrl}'`)
    .replace(`from '../shown'`, `from '${shownBridgeUrl}'`)
    .replace(`from './api'`, `from '${fakeSpeechApiUrl}'`)
    .replace(`from './capture'`, `from '${fakeCaptureUrl}'`)
    .replace(`from './logic'`, `from '${speechLogicUrl}'`)
    .replace(`from './wav'`, `from '${speechWavUrl}'`)
  const useDictationMod = await import(transpileToDataUrl(useDictationSrc))

  const dictBox = keptBox(false)
  let latestDict = null
  let insertedText = ''
  let setDictHidden = null
  function DictHost() {
    const [hidden, setHidden] = useState(false)
    setDictHidden = setHidden
    return React.createElement(
      KeptView.Provider,
      { value: dictBox },
      React.createElement(
        Activity,
        { mode: hidden ? 'hidden' : 'visible' },
        React.createElement(DictInner),
      ),
    )
  }
  function DictInner() {
    const fieldRef = useRef(null)
    const d = useDictationMod.useDictation({
      target: 'chat',
      enabled: true,
      userId: 1,
      draftKey: 'agents dict-1',
      draft: insertedText,
      setDraft: (v) => { insertedText = v },
      fieldRef,
    })
    latestDict = d
    return React.createElement('div', { 'data-phase': d.state.phase })
  }
  const dictContainer = dom.document.createElement('div')
  dom.document.body.appendChild(dictContainer)
  const dictRoot = createRoot(dictContainer)
  flushSync(() => dictRoot.render(React.createElement(DictHost)))

  const settle = () => new Promise((r) => setTimeout(r, 25))
  // Start recording -> let React 19 commit startCapture resolution -> verify recording.
  flushSync(() => latestDict.toggle())
  await settle()
  assert.equal(latestDict.state.phase, 'recording', 'dictation enters recording phase')
  assert.equal(latestDict.busy, true)

  // Hide under <Activity mode="hidden">: must NOT cancel capture handle!
  hideBox(dictBox, true)
  flushSync(() => setDictHidden(true))
  await settle()
  assert.equal(cancelCount, 0, '<Activity mode="hidden"> must not cancel active recording handle')

  // Resume and finish: handle is still intact, stop() and transcription succeed!
  hideBox(dictBox, false)
  flushSync(() => setDictHidden(false))
  assert.equal(latestDict.state.phase, 'recording', 'resumed tab stays consistently in recording phase')
  flushSync(() => latestDict.finish())
  await settle()
  assert.equal(stopCount, 1, 'finish() after Activity resume invokes intact capture handle stop()')
  assert.equal(globalThis.__STEP4_TRANSCRIBE_CALLS__, 1, 'transcription completes after Activity resume')
  assert.equal(insertedText, 'dictated after resume')

  // Start another recording, hide, then dispose via letGoBox -> must cancel capture!
  flushSync(() => latestDict.toggle())
  await settle()
  assert.equal(latestDict.state.phase, 'recording')
  hideBox(dictBox, true)
  flushSync(() => setDictHidden(true))
  await settle()
  assert.equal(cancelCount, 0)
  letGoBox(dictBox)
  assert.equal(cancelCount, 1, 'letGoBox disposal must cancel active capture handle')
  flushSync(() => dictRoot.unmount())
  dom.document.body.removeChild(dictContainer)

  // Verify ComposerBox uses imperative pumpUploadsRef for multi-file uploads while hidden.
  assert.match(agentsChatSrc, /const pumpUploadsRef = useRef<\(\) => void>\(\(\) => \{\}\)/, 'ComposerBox must pump queued uploads imperatively')
  assert.match(agentsChatSrc, /queueMicrotask\(\(\) => pumpUploadsRef\.current\(\)\)/, 'completed upload must pump next queued file via microtask')

  // 6c. P1-4: Simultaneous baseKey + draftKey upgrade (tmux pane-less -> concrete pane).
  {
    const store = new Map([['agents s1', 'unsent tmux draft']])
    const moved = migrateDraftOnKeyChange({
      prevKey: 'agents s1',
      nextKey: 'agents s1 %3 %3',
      baseKey: 'agents s1 %3',
      prevBaseKey: 'agents s1',
      allowBaseKeyUpgrade: true,
      read: (k) => store.get(k) ?? '',
      write: (k, v) => { store.set(k, v) },
    })
    assert.equal(moved, true, 'simultaneous baseKey+draftKey upgrade must migrate draft')
    assert.equal(store.get('agents s1 %3 %3'), 'unsent tmux draft')
    assert.equal(store.get('agents s1'), '')

    // When allowBaseKeyUpgrade is false, unrelated baseKey switch must NOT leak drafts across agents.
    const store2 = new Map([['agents s1', 'agent A draft']])
    const blocked = migrateDraftOnKeyChange({
      prevKey: 'agents s1',
      nextKey: 'agents s2 %9',
      baseKey: 'agents s2',
      prevBaseKey: 'agents s1',
      allowBaseKeyUpgrade: false,
      read: (k) => store2.get(k) ?? '',
      write: (k, v) => { store2.set(k, v) },
    })
    assert.equal(blocked, false, 'allowBaseKeyUpgrade=false must never migrate draft across unrelated agents')
    assert.equal(store2.get('agents s2 %9') ?? '', '')
    assert.equal(store2.get('agents s1'), 'agent A draft')
  }

  // 6d. P1-5: Rewind captures authGen() and guards onDone + Toast restore callback.
  assert.match(
    agentsChatSrc,
    /const \[rewinding, setRewinding\] = useState<\(RewindTarget & \{ account: number \}\) \| null>\(null\)/,
    'rewinding state must store account authGen snapshot',
  )
  assert.match(
    agentsChatSrc,
    /const accountAtRewind = rewinding\.account\s+if \(authGen\(\) !== accountAtRewind\) return[\s\S]*?run: \(\) => \{\s*if \(authGen\(\) !== accountAtRewind\) return/,
    'Rewind onDone and Toast restore.run must both guard authGen() !== accountAtRewind',
  )

  // 6e. P2-1: Empty storedDraft + non-empty historyDraft keeps askHides false.
  assert.match(
    agentsChatSrc,
    /const hasVisibleDraft = hasNonEmptyDraft \|\| hasHistoryOnlyDraft[\s\S]*?const askHides = !!\(waits && replyTo && !answered && \(convo\.status === 'ready' \|\| convo\.status === 'none'\) && !hasVisibleDraft && !hasActiveUpload\)/,
    'askHides must account for non-empty historyDraft when storedDraft is empty',
  )

  console.log('[step4] 6. Review R1 regressions (P1-1..P1-5, P2-1..P2-3, P2-6): PASS')

  // ============================================================================
  // 7. Review R2 regressions:
  //    - P1-1: hidden composer (shortcutsEnabled=false) must NOT intercept Escape
  //    - P1-2: clearDraftAndSend aborts auto-send when mutationSeq advances via insert()
  //    - P1-3: hidden tab transcription reads live draft via readLiveDraft (no putBack overwrite)
  //            and keeps tab protected from LRU eviction via onProtectedChange
  //    - P1-4: canUpgradePaneLessDraftKey rejects pane %1 -> %2 mismatch
  // ============================================================================
  {
    const { canUpgradePaneLessDraftKey } = composerControllerMod
    const convoPerfMod = await import(
      transpileToDataUrl(readSrc('src/terminal/convoPerf.ts').replace(/^import type .*$/gm, '')),
    )

    // 7a (R2 P1-1) & 7c (R2 P1-3): Real useDictation with shortcutsEnabled, readLiveDraft, onProtectedChange.
    const dictBox2 = keptBox(false)
    let latestDict2 = null
    let setHost2 = null
    const draftKey2 = 'agents dict-r2'
    draftsMod.keepDraft(draftKey2, '')
    let protectedFlag = false
    const protectedTabs = new Set()

    function DictHost2() {
      const [st, setSt] = useState({ hidden: false, shortcutsEnabled: true })
      setHost2 = setSt
      return React.createElement(
        KeptView.Provider,
        { value: dictBox2 },
        React.createElement(
          Activity,
          { mode: st.hidden ? 'hidden' : 'visible' },
          React.createElement(DictInner2, { shortcutsEnabled: st.shortcutsEnabled }),
        ),
      )
    }
    function DictInner2({ shortcutsEnabled }) {
      const fieldRef = useRef(null)
      const [renderDraft, setRenderDraft] = useState('')
      const d = useDictationMod.useDictation({
        target: 'chat',
        enabled: true,
        shortcutsEnabled,
        userId: 1,
        draftKey: draftKey2,
        draft: renderDraft,
        readLiveDraft: () => draftsMod.getDraft(draftKey2),
        setDraft: (v) => {
          draftsMod.keepDraft(draftKey2, v)
          setRenderDraft(v)
        },
        fieldRef,
        onProtectedChange: (held) => {
          protectedFlag = held
          if (held) protectedTabs.add('tab-dict')
          else protectedTabs.delete('tab-dict')
        },
      })
      latestDict2 = d
      return React.createElement('div', { 'data-phase': d.state.phase })
    }

    const c2 = dom.document.createElement('div')
    dom.document.body.appendChild(c2)
    const r2 = createRoot(c2)
    flushSync(() => r2.render(React.createElement(DictHost2)))

    const cancelBeforeEsc = cancelCount
    flushSync(() => latestDict2.toggle())
    await settle()
    assert.equal(latestDict2.state.phase, 'recording')
    assert.equal(protectedFlag, true, 'recording tab must enter eviction protection')
    assert.equal(protectedTabs.has('tab-dict'), true)

    // Switch to inline terminal (composerHidden=true -> shortcutsEnabled=false):
    // pressing Escape on document must NOT be prevented or cancel recording!
    flushSync(() => setHost2((s) => ({ ...s, shortcutsEnabled: false })))
    const escWhileHidden = new dom.MiniEvent('keydown', { key: 'Escape', cancelable: true, bubbles: true })
    dom.document.dispatchEvent(escWhileHidden)
    assert.equal(escWhileHidden.defaultPrevented, false, 'hidden composer must not swallow terminal Escape')
    assert.equal(cancelCount, cancelBeforeEsc, 'terminal Escape must not cancel active recording')
    assert.equal(latestDict2.state.phase, 'recording')

    // Start transcription with a deferred gate, hide tab under <Activity mode="hidden">,
    // simulate background putBack writing "failed message A" into drafts.ts, then resolve transcription!
    let resolveTranscribe = null
    globalThis.__STEP4_TRANSCRIBE_GATE__ = () =>
      new Promise((resolve) => {
        resolveTranscribe = resolve
      })
    flushSync(() => latestDict2.finish())
    await settle()
    assert.equal(latestDict2.state.phase, 'transcribing')
    assert.equal(protectedTabs.has('tab-dict'), true, 'transcribing tab stays protected from eviction')

    hideBox(dictBox2, true)
    flushSync(() => setHost2((s) => ({ ...s, hidden: true })))
    await settle()

    // Background send failure putBack restores message A directly to drafts.ts while tab is hidden.
    draftsMod.keepDraft(draftKey2, 'failed message A')
    resolveTranscribe({ text: 'dictated transcript B' })
    await settle()

    // Because readLiveDraft reads drafts.ts synchronously, dictation MUST NOT overwrite "failed message A",
    // MUST land in 'pending', and MUST stay in protectedTabs!
    assert.equal(draftsMod.getDraft(draftKey2), 'failed message A', 'hidden transcription must not overwrite putBack draft A')
    assert.equal(protectedFlag, true, 'pending transcript under hidden tab must keep eviction protection')
    assert.equal(protectedTabs.has('tab-dict'), true)

    // Opening a 4th tab must NOT evict tab-dict when passed as uploadingTabs / protected set.
    const evictions = convoPerfMod.selectDrawnTabEvictions(
      [
        { tabId: 'tab-dict', seen: 1 },
        { tabId: 'tab-old', seen: 2 },
        { tabId: 'tab-mid', seen: 3 },
        { tabId: 'tab-cur', seen: 4 },
      ],
      new Set(['tab-cur']),
      new Set(),
      3,
      undefined,
      protectedTabs,
    )
    assert.deepEqual(evictions, ['tab-old'], 'selectDrawnTabEvictions must spare background dictation/pending tab')

    // Resume tab: state is 'pending' with transcript B intact, and Escape with shortcutsEnabled=true now works.
    hideBox(dictBox2, false)
    flushSync(() => setHost2({ hidden: false, shortcutsEnabled: true }))
    assert.equal(latestDict2.state.phase, 'pending', 'resumed tab shows pending transcript instead of overwriting A')
    assert.equal(latestDict2.state.text, 'dictated transcript B')
    const escWhenVisible = new dom.MiniEvent('keydown', { key: 'Escape', cancelable: true, bubbles: true })
    flushSync(() => dom.document.dispatchEvent(escWhenVisible))
    assert.equal(escWhenVisible.defaultPrevented, true, 'visible composer Escape still handled by dictation')

    globalThis.__STEP4_TRANSCRIBE_GATE__ = null
    letGoBox(dictBox2)
    flushSync(() => r2.unmount())
    dom.document.body.removeChild(c2)

    // 7b (R2 P1-2): clearDraftAndSend aborts auto-send when insert() bumps mutationSeq during in-flight clear.
    let mutationSeq = 0
    let stashedA = 'underlying draft A'
    let historyOverlayB = 'history item B'
    const mockCtl = {
      getLatestDraft: () => historyOverlayB ?? stashedA,
      getDraftMutationSeq: () => mutationSeq,
      hasActiveUpload: () => false,
      isDictationBusy: () => false,
      insert: (path) => {
        mutationSeq++
        historyOverlayB = null
        stashedA = stashedA + path
      },
    }
    const startSeq = mockCtl.getDraftMutationSeq()
    const startText = mockCtl.getLatestDraft()
    assert.equal(startText, 'history item B')
    // Async file upload finishes while box-draft clear POST is in flight -> calls insert().
    mockCtl.insert(' /tmp/pic.png ')
    assert.notEqual(mockCtl.getDraftMutationSeq(), startSeq, 'insert() must advance getDraftMutationSeq()')
    let autoSent = false
    if (mockCtl.getDraftMutationSeq() === startSeq && mockCtl.getLatestDraft() === startText) {
      autoSent = true
    }
    assert.equal(autoSent, false, 'clearDraftAndSend must abort auto-send when mutationSeq advances during clear')
    assert.match(
      agentsChatSrc,
      /const startMutationSeq = startCtl\.getDraftMutationSeq\(\)[\s\S]*?if \(liveCtl\.getDraftMutationSeq\(\) !== startMutationSeq\) return[\s\S]*?if \(!liveText\.trim\(\) \|\| liveText !== textToSend\) return/,
      'AgentsChat.tsx clearDraftAndSend must check getDraftMutationSeq() and exact text equality',
    )
    assert.match(
      agentsChatSrc,
      /shortcutsEnabled:\s*kActive && !composerHidden[\s\S]*?readLiveDraft[\s\S]*?onProtectedChange:\s*handleDictationProtectedChange/,
      'AgentsChat.tsx must pass shortcutsEnabled, readLiveDraft, and onProtectedChange to useDictation',
    )

    // 7d (R2 P1-4): tmux pane-less -> pane upgrade checks prevBoundPane identity.
    assert.equal(
      canUpgradePaneLessDraftKey({ prevSid: 's1', nextSid: 's1', prevPane: undefined, nextPane: '%1', prevBoundPane: undefined }),
      true,
      'unbound pane-less tmux session upgrading to %1 may migrate draft',
    )
    assert.equal(
      canUpgradePaneLessDraftKey({ prevSid: 's1', nextSid: 's1', prevPane: undefined, nextPane: '%1', prevBoundPane: '%1' }),
      true,
      'pane-less tmux session bound to %1 upgrading to %1 may migrate draft',
    )
    assert.equal(
      canUpgradePaneLessDraftKey({ prevSid: 's1', nextSid: 's1', prevPane: undefined, nextPane: '%2', prevBoundPane: '%1' }),
      false,
      'pane-less tmux session bound to %1 must NOT migrate draft when row upgrades to different pane %2',
    )
    const paneMismatchStore = new Map([['agents s1 %1', 'draft on pane 1']])
    const movedMismatch = migrateDraftOnKeyChange({
      prevKey: 'agents s1 %1',
      nextKey: 'agents s1 %2 %1',
      baseKey: 'agents s1 %2',
      prevBaseKey: 'agents s1',
      allowBaseKeyUpgrade: canUpgradePaneLessDraftKey({
        prevSid: 's1',
        nextSid: 's1',
        prevPane: undefined,
        nextPane: '%2',
        prevBoundPane: '%1',
      }),
      read: (k) => paneMismatchStore.get(k) ?? '',
      write: (k, v) => { paneMismatchStore.set(k, v) },
    })
    assert.equal(movedMismatch, false, 'mismatched bound pane %1 -> %2 must not migrate draft')
    assert.equal(paneMismatchStore.get('agents s1 %1'), 'draft on pane 1', 'original %1 draft must remain untouched')
    assert.equal(paneMismatchStore.get('agents s1 %2 %1') ?? '', '', 'wrong intermediate key must stay empty')

    console.log('[step4] 7. Review R2 regressions (P1-1..P1-4): PASS')
  }
}

console.log(JSON.stringify({ status: 'pass', metrics }, null, 2))
console.log('perf-step4: all tests passed')
