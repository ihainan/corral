// Round 8 regression tests for Approval Receipts v2 (review-p2-6.md):
//   Item 1 (P2): Dual-card (main dock + subagent panel) shared submitting state
//                across real production React 19, StructuredPermissionStack,
//                StructuredPermissionCard, CodexPermissionCard, OpenCodePermissionCard.
//   Item 2 (P3): Claude subagent countdown stays accurate during busy, auto-expires
//                at exact deadline (3000ms) after transient failure, and blocks any
//                post-deadline POST.
//   Item 3 (P3): Repeated carryDismissedPermissionOutcomes(fromScope, toScope) must
//                never evict newer dismissed outcomes already recorded in toScope.
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import React, { act } from 'react'
import { createRoot } from 'react-dom/client'
import ts from 'typescript-api'

globalThis.IS_REACT_ACT_ENVIRONMENT = true

const here = dirname(fileURLToPath(import.meta.url))
const srcDir = join(here, '..', 'src')

// ============================================================================
// Controllable fake clock & timer queue (shared by window & globalThis)
// ============================================================================
const realDateNow = Date.now.bind(Date)
const realSetTimeout = globalThis.setTimeout.bind(globalThis)
const realClearTimeout = globalThis.clearTimeout.bind(globalThis)
const realSetInterval = globalThis.setInterval.bind(globalThis)
const realClearInterval = globalThis.clearInterval.bind(globalThis)

let clockMode = 'real'
let fakeNowMs = 1_700_000_000_000
let nextTimerId = 1
const fakeTimers = new Map()

function nowClock() {
  return clockMode === 'fake' ? fakeNowMs : realDateNow()
}
Date.now = () => nowClock()

function fakeSetTimeout(fn, delay = 0) {
  if (clockMode !== 'fake') {
    const id = realSetTimeout(fn, delay)
    id.unref?.()
    return id
  }
  const id = nextTimerId++
  const ms = Math.max(0, Number(delay) || 0)
  fakeTimers.set(id, { id, fn, at: fakeNowMs + ms, delay: ms, interval: 0 })
  return id
}
function fakeClearTimeout(id) {
  if (clockMode !== 'fake') return realClearTimeout(id)
  fakeTimers.delete(id)
}
function fakeSetInterval(fn, delay = 0) {
  if (clockMode !== 'fake') {
    const id = realSetInterval(fn, delay)
    id.unref?.()
    return id
  }
  const id = nextTimerId++
  const ms = Math.max(1, Number(delay) || 1)
  fakeTimers.set(id, { id, fn, at: fakeNowMs + ms, delay: ms, interval: ms })
  return id
}
function fakeClearInterval(id) {
  if (clockMode !== 'fake') return realClearInterval(id)
  fakeTimers.delete(id)
}

async function advanceFakeClock(ms) {
  const target = fakeNowMs + ms
  let fired = 0
  while (true) {
    let earliest = null
    for (const entry of fakeTimers.values()) {
      if (entry.at <= target && (!earliest || entry.at < earliest.at)) {
        earliest = entry
      }
    }
    if (!earliest) break
    fakeNowMs = earliest.at
    if (earliest.interval > 0) {
      earliest.at += earliest.interval
    } else {
      fakeTimers.delete(earliest.id)
    }
    fired++
    await act(async () => {
      earliest.fn()
    })
  }
  fakeNowMs = target
  return fired
}

async function withFakeClock(startMs, fn) {
  clockMode = 'fake'
  fakeNowMs = startMs
  fakeTimers.clear()
  try {
    return await fn()
  } finally {
    fakeTimers.clear()
    clockMode = 'real'
  }
}

// ============================================================================
// Lightweight in-memory DOM for real production React 19 (react-dom/client)
// ============================================================================
function createInMemoryDOM() {
  class MiniEvent {
    constructor(type, init = {}) {
      this.type = type
      this.bubbles = init.bubbles ?? true
      this.cancelable = init.cancelable ?? true
      this.defaultPrevented = false
      this.propagationStopped = false
      this.immediatePropagationStopped = false
      this.target = null
      this.currentTarget = null
      this.eventPhase = 0
      this.timeStamp = nowClock()
    }
    preventDefault() {
      if (this.cancelable) this.defaultPrevented = true
    }
    stopPropagation() {
      this.propagationStopped = true
    }
    stopImmediatePropagation() {
      this.propagationStopped = true
      this.immediatePropagationStopped = true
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
    get firstChild() {
      return this.childNodes[0] ?? null
    }
    get lastChild() {
      return this.childNodes[this.childNodes.length - 1] ?? null
    }
    get nextSibling() {
      if (!this.parentNode) return null
      const idx = this.parentNode.childNodes.indexOf(this)
      return idx >= 0 ? this.parentNode.childNodes[idx + 1] ?? null : null
    }
    get previousSibling() {
      if (!this.parentNode) return null
      const idx = this.parentNode.childNodes.indexOf(this)
      return idx > 0 ? this.parentNode.childNodes[idx - 1] ?? null : null
    }
    get parentElement() {
      return this.parentNode && this.parentNode.nodeType === 1 ? this.parentNode : null
    }
    appendChild(child) {
      if (child.parentNode) child.parentNode.removeChild(child)
      child.parentNode = this
      this.childNodes.push(child)
      return child
    }
    insertBefore(child, ref) {
      if (!ref) return this.appendChild(child)
      if (child.parentNode) child.parentNode.removeChild(child)
      const idx = this.childNodes.indexOf(ref)
      if (idx < 0) return this.appendChild(child)
      child.parentNode = this
      this.childNodes.splice(idx, 0, child)
      return child
    }
    removeChild(child) {
      const idx = this.childNodes.indexOf(child)
      if (idx >= 0) {
        this.childNodes.splice(idx, 1)
        child.parentNode = null
      }
      return child
    }
    contains(other) {
      let cur = other
      while (cur) {
        if (cur === this) return true
        cur = cur.parentNode
      }
      return false
    }
    addEventListener(type, fn, opts) {
      const capture = typeof opts === 'boolean' ? opts : !!opts?.capture
      const key = `${type}:${capture ? 'c' : 'b'}`
      let list = this._listeners.get(key)
      if (!list) {
        list = []
        this._listeners.set(key, list)
      }
      if (!list.includes(fn)) list.push(fn)
    }
    removeEventListener(type, fn, opts) {
      const capture = typeof opts === 'boolean' ? opts : !!opts?.capture
      const key = `${type}:${capture ? 'c' : 'b'}`
      const list = this._listeners.get(key)
      if (!list) return
      const idx = list.indexOf(fn)
      if (idx >= 0) list.splice(idx, 1)
    }
    dispatchEvent(event) {
      event.target = this
      const path = []
      let cur = this
      while (cur) {
        path.push(cur)
        cur = cur.parentNode
      }
      const win = this.ownerDocument?.defaultView ?? (this.nodeType === 9 ? this.defaultView : null)
      if (win) path.push(win)

      // Capture phase (outer -> target)
      for (let i = path.length - 1; i >= 0; i--) {
        if (event.propagationStopped) break
        const node = path[i]
        event.currentTarget = node
        event.eventPhase = i === 0 ? 2 : 1
        const list = node._listeners?.get(`${event.type}:c`)
        if (list) {
          for (const fn of [...list]) {
            if (event.immediatePropagationStopped) break
            fn.call(node, event)
          }
        }
      }
      // Target + bubble phase (target -> outer)
      for (let i = 0; i < path.length; i++) {
        if (event.propagationStopped) break
        if (i > 0 && !event.bubbles) break
        const node = path[i]
        event.currentTarget = node
        event.eventPhase = i === 0 ? 2 : 3
        const list = node._listeners?.get(`${event.type}:b`)
        if (list) {
          for (const fn of [...list]) {
            if (event.immediatePropagationStopped) break
            fn.call(node, event)
          }
        }
      }
      return !event.defaultPrevented
    }
  }

  class MiniText extends MiniNode {
    constructor(data, doc) {
      super(3, '#text', doc)
      this._data = String(data ?? '')
    }
    get nodeValue() {
      return this._data
    }
    set nodeValue(v) {
      this._data = String(v ?? '')
    }
    get data() {
      return this._data
    }
    set data(v) {
      this._data = String(v ?? '')
    }
    get textContent() {
      return this._data
    }
    set textContent(v) {
      this._data = String(v ?? '')
    }
  }

  class MiniComment extends MiniNode {
    constructor(data, doc) {
      super(8, '#comment', doc)
      this.data = String(data ?? '')
    }
  }

  class MiniElement extends MiniNode {
    constructor(tagName, doc, namespaceURI = 'http://www.w3.org/1999/xhtml') {
      super(1, tagName.toUpperCase(), doc)
      this.tagName = tagName.toUpperCase()
      this.namespaceURI = namespaceURI
      this._attrs = new Map()
      this.style = {}
      this.disabled = false
      this.checked = false
      this.value = ''
      this.type = ''
      this.tabIndex = 0
    }
    get className() {
      return this._attrs.get('class') ?? ''
    }
    set className(v) {
      this._attrs.set('class', String(v ?? ''))
    }
    get id() {
      return this._attrs.get('id') ?? ''
    }
    set id(v) {
      this._attrs.set('id', String(v ?? ''))
    }
    setAttribute(name, value) {
      const k = String(name).toLowerCase()
      const v = String(value ?? '')
      this._attrs.set(k, v)
      if (k === 'disabled') this.disabled = true
      if (k === 'type') this.type = v
      if (k === 'value') this.value = v
    }
    setAttributeNS(_ns, name, value) {
      this.setAttribute(name, value)
    }
    removeAttribute(name) {
      const k = String(name).toLowerCase()
      this._attrs.delete(k)
      if (k === 'disabled') this.disabled = false
    }
    getAttribute(name) {
      const k = String(name).toLowerCase()
      return this._attrs.has(k) ? this._attrs.get(k) : null
    }
    hasAttribute(name) {
      return this._attrs.has(String(name).toLowerCase())
    }
    get textContent() {
      return this.childNodes.map((c) => (c.nodeType === 8 ? '' : c.textContent)).join('')
    }
    set textContent(v) {
      for (const c of this.childNodes) c.parentNode = null
      this.childNodes = []
      const s = String(v ?? '')
      if (s.length > 0) this.appendChild(new MiniText(s, this.ownerDocument))
    }
    get innerHTML() {
      return this.textContent
    }
    set innerHTML(v) {
      this.textContent = v
    }
    focus() {
      if (this.ownerDocument) this.ownerDocument.activeElement = this
    }
    blur() {
      if (this.ownerDocument && this.ownerDocument.activeElement === this) {
        this.ownerDocument.activeElement = this.ownerDocument.body
      }
    }
    click() {
      if (this.disabled) return
      this.dispatchEvent(new MiniEvent('click', { bubbles: true, cancelable: true }))
    }
    querySelectorAll(pred) {
      const out = []
      const walk = (n) => {
        if (n.nodeType === 1 && pred(n)) out.push(n)
        for (const c of n.childNodes) walk(c)
      }
      walk(this)
      return out
    }
  }

  class MiniDocument extends MiniNode {
    constructor(win) {
      super(9, '#document', null)
      this.defaultView = win
      this.visibilityState = 'visible'
      this.hidden = false
      this.documentElement = new MiniElement('html', this)
      this.head = new MiniElement('head', this)
      this.body = new MiniElement('body', this)
      this.documentElement.appendChild(this.head)
      this.documentElement.appendChild(this.body)
      this.appendChild(this.documentElement)
      this.activeElement = this.body
    }
    createElement(tag) {
      return new MiniElement(tag, this)
    }
    createElementNS(ns, tag) {
      return new MiniElement(tag, this, ns)
    }
    createTextNode(text) {
      return new MiniText(text, this)
    }
    createComment(text) {
      return new MiniComment(text, this)
    }
  }

  const win = {
    Event: MiniEvent,
    MouseEvent: MiniEvent,
    KeyboardEvent: MiniEvent,
    HTMLElement: MiniElement,
    HTMLIFrameElement: class HTMLIFrameElement extends MiniElement {},
    HTMLInputElement: class HTMLInputElement extends MiniElement {},
    HTMLTextAreaElement: class HTMLTextAreaElement extends MiniElement {},
    HTMLSelectElement: class HTMLSelectElement extends MiniElement {},
    HTMLButtonElement: class HTMLButtonElement extends MiniElement {},
    Element: MiniElement,
    Node: MiniNode,
    Text: MiniText,
    Document: MiniDocument,
    setTimeout: fakeSetTimeout,
    clearTimeout: fakeClearTimeout,
    setInterval: fakeSetInterval,
    clearInterval: fakeClearInterval,
    requestAnimationFrame: (cb) => fakeSetTimeout(() => cb(nowClock()), 16),
    cancelAnimationFrame: (id) => fakeClearTimeout(id),
    _listeners: new Map(),
    addEventListener(type, fn, opts) {
      MiniNode.prototype.addEventListener.call(this, type, fn, opts)
    },
    removeEventListener(type, fn, opts) {
      MiniNode.prototype.removeEventListener.call(this, type, fn, opts)
    },
    getComputedStyle: () => ({}),
    matchMedia: () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }),
  }
  const doc = new MiniDocument(win)
  win.document = doc
  win.window = win
  win.self = win
  return { window: win, document: doc, MiniEvent }
}

const dom = createInMemoryDOM()
globalThis.window = dom.window
globalThis.document = dom.document
globalThis.HTMLElement = dom.window.HTMLElement
globalThis.Element = dom.window.Element
globalThis.Node = dom.window.Node
globalThis.Event = dom.window.Event
globalThis.MouseEvent = dom.window.MouseEvent
globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN', userAgent: 'node' }, configurable: true, writable: true })

// ============================================================================
// Transpile real production modules against REAL production React 19
// ============================================================================
const moduleCache = new Map()
function toDataUrl(tsSource, isTsx = false) {
  const { outputText } = ts.transpileModule(tsSource, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(isTsx ? { jsx: ts.JsxEmit.React } : {}),
    },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

const realReactUrl = fileURLToPath(new URL('../node_modules/react/index.js', import.meta.url))
const reactBridgeUrl = `data:text/javascript;base64,${Buffer.from(`
import React from ${JSON.stringify('file://' + realReactUrl)}
export const {
  Fragment,
  createElement,
  useState,
  useEffect,
  useLayoutEffect,
  useRef,
  useMemo,
  useCallback,
  useContext,
  useSyncExternalStore,
} = React
export default React
`).toString('base64')}`

class MockApiError extends Error {
  constructor(code, message, extra = {}) {
    super(message || code)
    this.code = code
    this.extra = extra
  }
}
globalThis.__ROUND8_API_ERROR__ = MockApiError
globalThis.__ROUND8_API_HANDLER__ = async () => ({ ok: true })
const apiStubUrl = `data:text/javascript;base64,${Buffer.from(`
export const ApiError = globalThis.__ROUND8_API_ERROR__
export const api = (...args) => globalThis.__ROUND8_API_HANDLER__(...args)
export function errorText(e) { return e?.message || String(e) }
`).toString('base64')}`

const ownBoxStubUrl = `data:text/javascript;base64,${Buffer.from(`
import React from '${reactBridgeUrl}'
export function OwnBox({ placeholder, value, onChange, onCommit, disabled }) {
  return React.createElement('div', { className: 'own-box-stub', placeholder, value, onChange, onCommit, disabled })
}
`).toString('base64')}`

const sendTextStubUrl = `data:text/javascript;base64,${Buffer.from(`
export function normalizeInlineText(s) { return String(s ?? '').trim() }
`).toString('base64')}`

const planCardStubUrl = `data:text/javascript;base64,${Buffer.from(`
import React from '${reactBridgeUrl}'
export function StructuredPlanCard(props) { return React.createElement('div', { className: 'plan-card-stub' }, props.request?.id) }
`).toString('base64')}`

const planLogicStubUrl = `data:text/javascript;base64,${Buffer.from(`
export function parseStructuredPlanRequest() { return null }
`).toString('base64')}`

const showTerminalStubUrl = `data:text/javascript;base64,${Buffer.from(`
import React from '${reactBridgeUrl}'
export const ShowTerminal = React.createContext(null)
`).toString('base64')}`

const i18nUrl = toDataUrl(readFileSync(join(srcDir, 'i18n.ts'), 'utf8'))
const i18n = await import(i18nUrl)
i18n.setLang('zh-CN')

const askTextDataRaw = readFileSync(join(srcDir, 'terminal', 'askTextData.json'), 'utf8')
const askTextDataUrl = `data:text/javascript;base64,${Buffer.from(`export default ${askTextDataRaw}`).toString('base64')}`
const askTextSrc = readFileSync(join(srcDir, 'terminal', 'askText.ts'), 'utf8')
  .replace(/from '\.\.\/i18n'/g, `from '${i18nUrl}'`)
  .replace(/from '\.\/askTextData\.json'/g, `from '${askTextDataUrl}'`)
const askTextUrl = toDataUrl(askTextSrc)

const approvalReceiptLogicUrl = toDataUrl(readFileSync(join(srcDir, 'terminal', 'approvalReceiptLogic.ts'), 'utf8'))
const structuredPermLogicUrl = toDataUrl(readFileSync(join(srcDir, 'terminal', 'structuredPermLogic.ts'), 'utf8'))
const structuredPermLogic = await import(structuredPermLogicUrl)

const convoCarryUrl = toDataUrl(readFileSync(join(srcDir, 'terminal', 'convoCarry.ts'), 'utf8'))
const convoCarry = await import(convoCarryUrl)

const codexPermLogicUrl = toDataUrl(
  readFileSync(join(srcDir, 'terminal', 'codexPermLogic.ts'), 'utf8').replace(
    /from '\.\/structuredPermLogic'/g,
    `from '${structuredPermLogicUrl}'`,
  ),
)
const opencodePermLogicUrl = toDataUrl(
  readFileSync(join(srcDir, 'terminal', 'opencodePermLogic.ts'), 'utf8').replace(
    /from '\.\/structuredPermLogic'/g,
    `from '${structuredPermLogicUrl}'`,
  ),
)

function rewriteCardImports(src) {
  return (
    `import React from '${reactBridgeUrl}'\n` +
    src
      .replace(/from 'react'/g, `from '${reactBridgeUrl}'`)
      .replace(/from '\.\.\/api'/g, `from '${apiStubUrl}'`)
      .replace(/from '\.\.\/i18n'/g, `from '${i18nUrl}'`)
      .replace(/from '\.\/askCard'/g, `from '${ownBoxStubUrl}'`)
      .replace(/from '\.\/askText'/g, `from '${askTextUrl}'`)
      .replace(/from '\.\/approvalReceiptLogic'/g, `from '${approvalReceiptLogicUrl}'`)
      .replace(/from '\.\/structuredPermLogic'/g, `from '${structuredPermLogicUrl}'`)
      .replace(/from '\.\/codexPermLogic'/g, `from '${codexPermLogicUrl}'`)
      .replace(/from '\.\/opencodePermLogic'/g, `from '${opencodePermLogicUrl}'`)
      .replace(/from '\.\/sendText'/g, `from '${sendTextStubUrl}'`)
      .replace(/from '\.\/structuredPlanCard'/g, `from '${planCardStubUrl}'`)
      .replace(/from '\.\/structuredPlanLogic'/g, `from '${planLogicStubUrl}'`)
      .replace(/from '\.\/showTerminal'/g, `from '${showTerminalStubUrl}'`)
  )
}

const codexCardUrl = toDataUrl(rewriteCardImports(readFileSync(join(srcDir, 'terminal', 'codexPermCard.tsx'), 'utf8')), true)
const opencodeCardUrl = toDataUrl(rewriteCardImports(readFileSync(join(srcDir, 'terminal', 'opencodePermCard.tsx'), 'utf8')), true)

const devinPermLogicUrl = toDataUrl(
  readFileSync(join(srcDir, 'terminal', 'devinPermLogic.ts'), 'utf8')
    .replace(/from '\.\.\/i18n'/g, `from '${i18nUrl}'`)
    .replace(/from '\.\/approvalReceiptLogic'/g, `from '${approvalReceiptLogicUrl}'`),
)
const devinCardUrl = toDataUrl(
  rewriteCardImports(readFileSync(join(srcDir, 'terminal', 'devinPermCard.tsx'), 'utf8')).replace(
    /from '\.\/devinPermLogic'/g,
    `from '${devinPermLogicUrl}'`,
  ),
  true,
)

const agyAcpPermStubUrl = `data:text/javascript;base64,${Buffer.from(
  'export const AgyAcpPermissionCard = () => null;\nexport const isAgyAcpPermissionRequest = () => false;\n',
).toString('base64')}`
const structuredCardSrc = rewriteCardImports(readFileSync(join(srcDir, 'terminal', 'structuredPermCard.tsx'), 'utf8'))
  .replace(/from '\.\/(?:agyAcpPermCard|agyAcpPermLogic)'/g, `from '${agyAcpPermStubUrl}'`)
  .replace(/from '\.\/codexPermCard'/g, `from '${codexCardUrl}'`)
  .replace(/from '\.\/devinPermCard'/g, `from '${devinCardUrl}'`)
  .replace(/from '\.\/devinPermLogic'/g, `from '${devinPermLogicUrl}'`)
  .replace(/from '\.\/opencodePermCard'/g, `from '${opencodeCardUrl}'`)
const structuredCardUrl = toDataUrl(structuredCardSrc, true)
const { StructuredPermissionCard, StructuredPermissionStack, useActivePermissionOutcome } = await import(structuredCardUrl)

// Helpers for mounting real React 19 components into in-memory DOM.
async function mountReact(el) {
  const container = dom.document.createElement('div')
  dom.document.body.appendChild(container)
  const root = createRoot(container)
  await act(async () => {
    root.render(el)
  })
  return {
    container,
    async rerender(nextEl) {
      await act(async () => {
        root.render(nextEl)
      })
    },
    async unmount() {
      await act(async () => {
        root.unmount()
      })
      if (container.parentNode) container.parentNode.removeChild(container)
    },
  }
}

function makeTimedClaudeSubagent(id, now, remainingMs, agentId = 'sub-agent-1') {
  return {
    id,
    tool_name: 'Bash',
    tool_input: { command: 'echo sample-check' },
    agent_id: agentId,
    agent_type: 'general-purpose',
    created_at_ms: now,
    expires_at_ms: now + remainingMs,
    remaining_ms: remainingMs,
  }
}

function makeTimedCodexQuestion(id, now, remainingMs) {
  return {
    id,
    agent_kind: 'codex',
    tool_name: 'codex.question',
    tool_input: {
      questions: [
        {
          id: 'q1',
          header: 'Choice',
          question: 'Pick one option',
          options: [{ label: 'Alpha', description: 'First choice' }],
        },
      ],
    },
    created_at_ms: now,
    expires_at_ms: now + remainingMs,
    remaining_ms: remainingMs,
  }
}

function makeTimedOpenCodePermission(id, now, remainingMs) {
  return {
    id,
    agent_kind: 'opencode',
    kind: 'permission',
    tool_name: 'shell',
    tool_input: {
      request_id: id,
      action: 'shell',
      resources: ['ls /home/dev/sample-project'],
      message: 'Allow shell command?',
    },
    created_at_ms: now,
    expires_at_ms: now + remainingMs,
    remaining_ms: remainingMs,
  }
}

function makeReceipt(instanceId, agentSession, verdict = 'allowed') {
  return {
    id: 9001,
    session_id: 'sess-sample',
    pane: '%0',
    agent_session: agentSession,
    instance_id: instanceId,
    evidence_source: 'corrald_rpc',
    agent_kind: 'claude',
    verdict,
    actor_source: 'web',
    actor_username: 'alice',
    decided_at_ms: Date.now(),
  }
}

function findAllowButton(el) {
  const btns = el.querySelectorAll((n) => n.tagName === 'BUTTON')
  return btns.find((b) => /允许|allow/i.test(b.textContent) && !/拒绝|deny/i.test(b.textContent) && !/终端|terminal/i.test(b.textContent))
}

function findFirstOptionButton(el) {
  return el.querySelectorAll((n) => n.tagName === 'BUTTON' && n.className.includes('convo-ask-opt'))[0]
}

// ============================================================================
// Item 1 (P2): Dual-card (main dock + subagent panel) shared submitting state
// Uses REAL production React 19 + REAL StructuredPermissionStack + REAL AgentsChat
// parent pattern (shared releasedPermIds + handlePermDone + activeHeldPermissionRequests
// + mergeSubagentPermRequests).
// ============================================================================
for (const clickSource of ['subagent', 'main']) {
  await withFakeClock(1_700_000_000_000, async () => {
    structuredPermLogic.clearDismissedPermissionOutcomes()
    let resolveRPC
    const apiCalls = []
    globalThis.__ROUND8_API_HANDLER__ = (method, path, body) => {
      apiCalls.push({ method, path, body })
      return new Promise((resolve) => {
        resolveRPC = resolve
      })
    }

    const req = makeTimedClaudeSubagent(`req-dual-${clickSource}`, Date.now(), 1000, 'sub-1')
    const doneCalls = []
    const receiptCalls = []

    function DualCardParent() {
      const [releasedPermIds, setReleasedPermIds] = React.useState(() => new Set())
      const [receipts, setReceipts] = React.useState([])
      // Exact production pattern from AgentsChat.tsx:5995, 6012-6038, 7873, 7935-7949
      const rawPerms = [req]
      const structuredPerms = structuredPermLogic.activeHeldPermissionRequests(rawPerms, Date.now(), releasedPermIds)
      const subMerged = structuredPermLogic.mergeSubagentPermRequests(structuredPerms, undefined, 'sub-1', releasedPermIds)

      const handleDone = (requestId, resolvedBy) => {
        doneCalls.push({ requestId, resolvedBy })
        setReleasedPermIds((prev) => {
          if (prev.has(requestId)) return prev
          const next = new Set(prev)
          next.add(requestId)
          return next
        })
      }
      const handleReceiptConfirmed = (rec) => {
        receiptCalls.push(rec)
        setReceipts((prev) => [...prev, rec])
      }

      return React.createElement(
        'div',
        { className: 'dual-host' },
        React.createElement(
          'section',
          { id: 'main-dock' },
          structuredPerms.length > 0
            ? React.createElement(StructuredPermissionStack, {
                sessionId: 'sess-sample',
                pane: '%0',
                agentSession: 'sid-alpha',
                requests: structuredPerms,
                receipts,
                onReceiptConfirmed: handleReceiptConfirmed,
                onDone: handleDone,
              })
            : null,
        ),
        React.createElement(
          'section',
          { id: 'subagent-panel' },
          subMerged.length > 0
            ? React.createElement(StructuredPermissionStack, {
                sessionId: 'sess-sample',
                pane: '%0',
                agentSession: 'sid-alpha',
                requests: subMerged,
                receipts,
                onReceiptConfirmed: handleReceiptConfirmed,
                onDone: handleDone,
              })
            : null,
        ),
      )
    }

    const view = await mountReact(React.createElement(DualCardParent))
    const mainSection = view.container.querySelectorAll((n) => n.id === 'main-dock')[0]
    const subSection = view.container.querySelectorAll((n) => n.id === 'subagent-panel')[0]
    assert.ok(findAllowButton(mainSection), `Item 1 (${clickSource}): main dock card must render Allow button`)
    assert.ok(findAllowButton(subSection), `Item 1 (${clickSource}): subagent panel card must render Allow button`)

    // t=700ms: click Allow on target card (subagent panel OR main dock).
    await advanceFakeClock(700)
    const targetBtn = clickSource === 'subagent' ? findAllowButton(subSection) : findAllowButton(mainSection)
    await act(async () => {
      targetBtn.click()
    })
    assert.equal(apiCalls.length, 1, `Item 1 (${clickSource}): clicking Allow must send 1 POST`)
    assert.ok(typeof resolveRPC === 'function')

    // t=1000ms & t=1300ms: cross original 1000ms deadline while gateway performs 550ms live pane check.
    await advanceFakeClock(600)
    assert.equal(
      doneCalls.length,
      0,
      `Item 1 (${clickSource}): sibling card MUST NOT fire timeout while request is submitting (got ${JSON.stringify(doneCalls)})`,
    )
    assert.ok(mainSection.childNodes.length > 0 && subSection.childNodes.length > 0, `Item 1 (${clickSource}): both cards must stay mounted until HTTP settles`)

    // t=1350ms: HTTP returns 200 resolved_by=corral + matching receipt.
    await advanceFakeClock(50)
    const rec = makeReceipt(req.id, 'sid-alpha', 'allowed')
    await act(async () => {
      resolveRPC({ ok: true, id: req.id, resolved_by: 'corral', receipt: rec })
      await Promise.resolve()
    })

    const timeoutCount = doneCalls.filter((c) => c.resolvedBy === 'timeout').length
    const corralCount = doneCalls.filter((c) => c.resolvedBy === 'corral').length
    assert.equal(timeoutCount, 0, `Item 1 (${clickSource}): timeout must be 0 (got ${JSON.stringify(doneCalls)})`)
    assert.equal(corralCount, 1, `Item 1 (${clickSource}): corral must be 1 (got ${JSON.stringify(doneCalls)})`)
    assert.equal(receiptCalls.length, 1, `Item 1 (${clickSource}): onReceiptConfirmed must be called once`)

    await view.unmount()
  })
}

// Item 1C: Dual-card transient network failure past deadline releases shared state
// and fires timeout EXACTLY ONCE (not 0 and not 2).
await withFakeClock(1_700_000_050_000, async () => {
  structuredPermLogic.clearDismissedPermissionOutcomes()
  let rejectRPC
  globalThis.__ROUND8_API_HANDLER__ = () =>
    new Promise((_resolve, reject) => {
      rejectRPC = reject
    })

  const req = makeTimedClaudeSubagent('req-dual-fail', Date.now(), 1000, 'sub-1')
  const doneCalls = []

  function DualFailParent() {
    const [releasedPermIds, setReleasedPermIds] = React.useState(() => new Set())
    const structuredPerms = structuredPermLogic.activeHeldPermissionRequests([req], Date.now(), releasedPermIds)
    const subMerged = structuredPermLogic.mergeSubagentPermRequests(structuredPerms, undefined, 'sub-1', releasedPermIds)
    const handleDone = (requestId, resolvedBy) => {
      doneCalls.push({ requestId, resolvedBy })
      setReleasedPermIds((prev) => {
        const next = new Set(prev)
        next.add(requestId)
        return next
      })
    }
    return React.createElement(
      'div',
      null,
      React.createElement(
        'section',
        { id: 'main-dock' },
        structuredPerms.length > 0
          ? React.createElement(StructuredPermissionStack, {
              sessionId: 'sess-sample',
              pane: '%0',
              agentSession: 'sid-alpha',
              requests: structuredPerms,
              receipts: [],
              onDone: handleDone,
            })
          : null,
      ),
      React.createElement(
        'section',
        { id: 'subagent-panel' },
        subMerged.length > 0
          ? React.createElement(StructuredPermissionStack, {
              sessionId: 'sess-sample',
              pane: '%0',
              agentSession: 'sid-alpha',
              requests: subMerged,
              receipts: [],
              onDone: handleDone,
            })
          : null,
      ),
    )
  }

  const view = await mountReact(React.createElement(DualFailParent))
  const subSection = view.container.querySelectorAll((n) => n.id === 'subagent-panel')[0]
  await advanceFakeClock(700)
  await act(async () => {
    findAllowButton(subSection).click()
  })
  await advanceFakeClock(500) // t=1200ms > 1000ms while busy
  assert.equal(doneCalls.length, 0, 'Item 1C: no timeout while submitting')

  await act(async () => {
    rejectRPC(new Error('network blip'))
    await Promise.resolve()
  })
  assert.equal(doneCalls.length, 1, `Item 1C: transient failure past deadline must trigger timeout once (got ${JSON.stringify(doneCalls)})`)
  assert.deepEqual(doneCalls[0], { requestId: 'req-dual-fail', resolvedBy: 'timeout' })
  await view.unmount()
})

// Item 1D: Unmounting the submitting card while HTTP is in-flight releases shared state
// so the remaining sibling card is NOT stuck forever.
await withFakeClock(1_700_000_070_000, async () => {
  structuredPermLogic.clearDismissedPermissionOutcomes()
  globalThis.__ROUND8_API_HANDLER__ = () => new Promise(() => {}) // never resolves
  const req = makeTimedClaudeSubagent('req-dual-unmount', Date.now(), 1000, 'sub-1')
  const doneCalls = []

  function UnmountParent({ showSub }) {
    return React.createElement(
      'div',
      null,
      React.createElement(
        'section',
        { id: 'main-dock' },
        React.createElement(StructuredPermissionStack, {
          sessionId: 'sess-sample',
          pane: '%0',
          agentSession: 'sid-alpha',
          requests: [req],
          receipts: [],
          onDone: (id, by) => doneCalls.push({ id, by }),
        }),
      ),
      showSub
        ? React.createElement(
            'section',
            { id: 'subagent-panel' },
            React.createElement(StructuredPermissionStack, {
              sessionId: 'sess-sample',
              pane: '%0',
              agentSession: 'sid-alpha',
              requests: [req],
              receipts: [],
              onDone: (id, by) => doneCalls.push({ id, by }),
            }),
          )
        : null,
    )
  }

  const view = await mountReact(React.createElement(UnmountParent, { showSub: true }))
  const subSection = view.container.querySelectorAll((n) => n.id === 'subagent-panel')[0]
  await advanceFakeClock(700)
  await act(async () => {
    findAllowButton(subSection).click()
  })
  // Close subagent panel while HTTP is hanging -> must release shared submitting ref!
  await view.rerender(React.createElement(UnmountParent, { showSub: false }))
  await advanceFakeClock(400) // t=1100ms > 1000ms
  assert.equal(doneCalls.length, 1, `Item 1D: unmounting submitting card must release shared state (got ${JSON.stringify(doneCalls)})`)
  assert.deepEqual(doneCalls[0], { id: 'req-dual-unmount', by: 'timeout' })
  await view.unmount()

  // Logout cleanup: clearDismissedPermissionOutcomes() clears shared submitting registry & notifies subscribers.
  const k = structuredPermLogic.structuredPermSubmitKey('sess-logout', 'req-logout')
  let notified = 0
  const unsub = structuredPermLogic.subscribeStructuredPermSubmitting(k, () => {
    notified++
  })
  const rel = structuredPermLogic.beginStructuredPermSubmit(k)
  assert.equal(structuredPermLogic.isStructuredPermSubmitting(k), true)
  assert.equal(notified, 1)
  structuredPermLogic.clearDismissedPermissionOutcomes()
  assert.equal(structuredPermLogic.isStructuredPermSubmitting(k), false, 'Item 1D: logout cleanup must clear shared submitting state')
  assert.equal(notified, 2, 'Item 1D: logout cleanup must notify subscribers')
  rel() // idempotent after clear
  unsub()
})

// Item 1E: Codex & OpenCode dual-card shared submitting state.
for (const [label, makeReq, verdict] of [
  ['codex.question', (now) => makeTimedCodexQuestion('req-dual-cx', now, 1000), 'answered'],
  ['opencode.perm', (now) => makeTimedOpenCodePermission('req-dual-oc', now, 1000), 'allowed'],
]) {
  await withFakeClock(1_700_000_090_000, async () => {
    structuredPermLogic.clearDismissedPermissionOutcomes()
    let resolveRPC
    globalThis.__ROUND8_API_HANDLER__ = () =>
      new Promise((resolve) => {
        resolveRPC = resolve
      })
    const req = makeReq(Date.now())
    const doneCalls = []
    const receiptCalls = []

    function DualOtherParent() {
      const [released, setReleased] = React.useState(() => new Set())
      const active = [req].filter((r) => !released.has(r.id))
      const handleDone = (id, by) => {
        doneCalls.push({ id, by })
        setReleased((prev) => new Set(prev).add(id))
      }
      return React.createElement(
        'div',
        null,
        React.createElement(
          'section',
          { id: 'card-a' },
          active.length > 0
            ? React.createElement(StructuredPermissionStack, {
                sessionId: 'sess-sample',
                pane: '%0',
                agentSession: 'sid-alpha',
                requests: active,
                receipts: [],
                onReceiptConfirmed: (rec) => receiptCalls.push(rec),
                onDone: handleDone,
              })
            : null,
        ),
        React.createElement(
          'section',
          { id: 'card-b' },
          active.length > 0
            ? React.createElement(StructuredPermissionStack, {
                sessionId: 'sess-sample',
                pane: '%0',
                agentSession: 'sid-alpha',
                requests: active,
                receipts: [],
                onReceiptConfirmed: (rec) => receiptCalls.push(rec),
                onDone: handleDone,
              })
            : null,
        ),
      )
    }

    const view = await mountReact(React.createElement(DualOtherParent))
    const cardA = view.container.querySelectorAll((n) => n.id === 'card-a')[0]
    await advanceFakeClock(700)
    await act(async () => {
      findFirstOptionButton(cardA).click()
    })
    await advanceFakeClock(600) // t=1300ms > 1000ms
    assert.equal(doneCalls.length, 0, `Item 1E (${label}): sibling card must not timeout while card-a is submitting`)
    await advanceFakeClock(50)
    await act(async () => {
      resolveRPC({ ok: true, id: req.id, resolved_by: 'corral', receipt: makeReceipt(req.id, 'sid-alpha', verdict) })
      await Promise.resolve()
    })
    assert.deepEqual(doneCalls, [{ id: req.id, by: 'corral' }], `Item 1E (${label}): expected single corral completion`)
    assert.equal(receiptCalls.length, 1, `Item 1E (${label}): expected single onReceiptConfirmed`)
    await view.unmount()
  })
}

// ============================================================================
// Item 2 (P3): Claude countdown display stays accurate during busy, auto-expires
// at exact deadline (3000ms) after transient failure at 2900ms, and blocks any
// second POST at 3050ms.
// ============================================================================
await withFakeClock(1_700_000_200_000, async () => {
  structuredPermLogic.clearDismissedPermissionOutcomes()
  let rejectRPC
  const apiCalls = []
  globalThis.__ROUND8_API_HANDLER__ = (method, path, body) => {
    apiCalls.push({ method, path, body })
    return new Promise((_resolve, reject) => {
      rejectRPC = reject
    })
  }

  const req = makeTimedClaudeSubagent('req-cd-3s', Date.now(), 3000, 'sub-cd')
  const doneCalls = []

  // Keep card mounted after timeout (worst-case parent delay) so we can verify
  // both automatic timeout at t=3000ms AND clicking Allow at t=3050ms sends NO 2nd POST.
  const view = await mountReact(
    React.createElement(StructuredPermissionCard, {
      sessionId: 'sess-sample',
      pane: '%0',
      agentSession: 'sid-alpha',
      request: req,
      onDone: (by) => doneCalls.push({ at: Date.now(), by }),
    }),
  )

  const readCountdownText = () => {
    const el = view.container.querySelectorAll((n) => n.className.includes('convo-ask-sub-countdown'))[0]
    return el ? el.textContent : ''
  }

  assert.match(readCountdownText(), /3/, `Item 2: initial countdown at t=0ms should show 3s (got "${readCountdownText()}")`)

  // t=100ms: click Allow (POST #1 in flight).
  await advanceFakeClock(100)
  const allowBtn = findAllowButton(view.container)
  assert.ok(allowBtn, 'Item 2: Allow button must exist at t=100ms')
  await act(async () => {
    allowBtn.click()
  })
  assert.equal(apiCalls.length, 1, 'Item 2: first click sends POST #1')

  // t=2100ms (remaining = 900ms -> 1s): countdown MUST NOT be frozen at 3s!
  await advanceFakeClock(2000)
  const textAt2100 = readCountdownText()
  assert.doesNotMatch(textAt2100, /\b3\b|3\s*秒/, `Item 2: countdown at t=2100ms must NOT stay frozen at 3s (got "${textAt2100}")`)
  assert.match(textAt2100, /1/, `Item 2: countdown at t=2100ms should show 1s (got "${textAt2100}")`)
  assert.equal(doneCalls.length, 0, 'Item 2: no timeout at t=2100ms')

  // t=2900ms (remaining = 100ms -> 1s): transient network error returns.
  await advanceFakeClock(800)
  await act(async () => {
    rejectRPC(new Error('network blip'))
    await Promise.resolve()
  })
  const textAt2900 = readCountdownText()
  assert.doesNotMatch(textAt2900, /\b3\b|3\s*秒/, `Item 2: countdown at t=2900ms after failure must NOT show frozen 3s (got "${textAt2900}")`)
  assert.match(textAt2900, /1/, `Item 2: countdown at t=2900ms should show 1s (got "${textAt2900}")`)
  assert.equal(doneCalls.length, 0, 'Item 2: not expired yet at t=2900ms')

  // t=3000ms (advance 100ms): MUST auto-trigger timeout immediately at deadline (NOT wait 250ms)!
  await advanceFakeClock(100)
  assert.equal(
    doneCalls.length,
    1,
    `Item 2: must auto-trigger timeout at exact deadline t=3000ms (got ${JSON.stringify(doneCalls)})`,
  )
  assert.equal(doneCalls[0].by, 'timeout')

  // t=3050ms: attempting to click Allow (even forcing click event ignoring disabled) MUST NOT send a 2nd POST!
  await advanceFakeClock(50)
  const btnAt3050 = findAllowButton(view.container)
  if (btnAt3050) {
    await act(async () => {
      btnAt3050.disabled = false
      btnAt3050.dispatchEvent(new dom.MiniEvent('click', { bubbles: true, cancelable: true }))
    })
  }
  assert.equal(apiCalls.length, 1, `Item 2: clicking Allow at t=3050ms after deadline must NOT send a 2nd POST (got ${apiCalls.length})`)
  assert.equal(doneCalls.length, 1, 'Item 2: timeout must still have fired only once')

  await view.unmount()
})

// Item 2B: Transient failure AFTER deadline has already passed triggers timeout immediately (0ms wait)
// and blocks any subsequent POST.
await withFakeClock(1_700_000_250_000, async () => {
  structuredPermLogic.clearDismissedPermissionOutcomes()
  let rejectRPC
  const apiCalls = []
  globalThis.__ROUND8_API_HANDLER__ = (method, path, body) => {
    apiCalls.push({ method, path, body })
    return new Promise((_resolve, reject) => {
      rejectRPC = reject
    })
  }
  const req = makeTimedClaudeSubagent('req-cd-late-fail', Date.now(), 3000, 'sub-cd2')
  const doneCalls = []
  const view = await mountReact(
    React.createElement(StructuredPermissionCard, {
      sessionId: 'sess-sample',
      pane: '%0',
      agentSession: 'sid-alpha',
      request: req,
      onDone: (by) => doneCalls.push({ at: Date.now(), by }),
    }),
  )
  await advanceFakeClock(100)
  await act(async () => {
    findAllowButton(view.container).click()
  })
  await advanceFakeClock(2950) // t=3050ms > 3000ms while busy
  assert.equal(doneCalls.length, 0, 'Item 2B: no timeout while busy')
  // Reject at t=3050ms -> MUST fire timeout IMMEDIATELY without advancing clock by 250ms!
  await act(async () => {
    rejectRPC(new Error('network blip'))
    await Promise.resolve()
  })
  assert.equal(doneCalls.length, 1, 'Item 2B: timeout must fire immediately upon exiting busy past deadline')
  assert.equal(doneCalls[0].by, 'timeout')
  const btn = findAllowButton(view.container)
  if (btn) {
    assert.equal(btn.disabled, true, 'Item 2B: expired Allow button should be disabled')
    await act(async () => {
      btn.disabled = false
      btn.dispatchEvent(new dom.MiniEvent('click', { bubbles: true, cancelable: true }))
    })
  }
  assert.equal(apiCalls.length, 1, 'Item 2B: post-deadline click must not issue a 2nd POST')
  await view.unmount()
})

// ============================================================================
// Item 3 (P3): carryDismissedPermissionOutcomes must NEVER evict newer records
// already stored in toScope when carried repeatedly.
// Uses real production keyOf, shouldCarryConvo, remember, convoFromKept,
// useConversation, and useActivePermissionOutcome.
// ============================================================================
{
  // 3A. Pure unit test for partial-capacity merge ordering & preservation.
  structuredPermLogic.clearDismissedPermissionOutcomes()
  const t0 = 1_700_000_300_000
  for (let i = 0; i < 30; i++) {
    structuredPermLogic.resolveActivePermissionOutcome(
      undefined,
      { id: `src-${i}`, reason: 'corral', at_ms: t0 - 1000 },
      { nowMs: t0, latestEntryMs: 0, agentRunning: true },
      'S ',
    )
  }
  for (let i = 0; i < 50; i++) {
    structuredPermLogic.resolveActivePermissionOutcome(
      undefined,
      { id: `dst-${i}`, reason: 'corral', at_ms: t0 - 500 },
      { nowMs: t0, latestEntryMs: 0, agentRunning: true },
      'S %0',
    )
  }
  structuredPermLogic.carryDismissedPermissionOutcomes('S ', 'S %0')
  // All 50 dst-* entries MUST remain dismissed!
  for (let i = 0; i < 50; i++) {
    const res = structuredPermLogic.resolveActivePermissionOutcome(
      undefined,
      { id: `dst-${i}`, reason: 'corral', at_ms: t0 - 500 },
      { nowMs: t0, latestEntryMs: 0, agentRunning: false },
      'S %0',
    )
    assert.equal(res, undefined, `Item 3A: dst-${i} must be preserved after carry`)
  }
  // The 14 newest src-* entries (src-16..src-29) fit into remaining capacity (64 - 50 = 14);
  // the 16 oldest src-* entries (src-0..src-15) are trimmed.
  for (let i = 16; i < 30; i++) {
    const res = structuredPermLogic.resolveActivePermissionOutcome(
      undefined,
      { id: `src-${i}`, reason: 'corral', at_ms: t0 - 1000 },
      { nowMs: t0, latestEntryMs: 0, agentRunning: false },
      'S %0',
    )
    assert.equal(res, undefined, `Item 3A: newer src-${i} should be carried into remaining slots`)
  }
  const oldestSrc = structuredPermLogic.resolveActivePermissionOutcome(
    undefined,
    { id: 'src-0', reason: 'corral', at_ms: t0 - 1000 },
    { nowMs: t0, latestEntryMs: 0, agentRunning: false },
    'S %0',
  )
  assert.equal(oldestSrc?.id, 'src-0', 'Item 3A: oldest src-0 trimmed to keep total <= 64')

  // 3B. Full production conversation.ts repro from review-p2-6.md:
  //     "A " accumulates 64 old dismissed outcomes -> completes %0 -> "A %0"
  //     hides new outcome y -> remount %0 (convoFromKept calls carry again) ->
  //     next idle poll -> y MUST STAY HIDDEN!
  const convoSrc = readFileSync(join(srcDir, 'terminal', 'conversation.ts'), 'utf8')
  const keyOfLine = convoSrc.split('\n').find((l) => l.startsWith('const keyOf ='))
  const rememberStart = convoSrc.indexOf('function remember(')
  const rememberEnd = convoSrc.indexOf('\n// ', convoSrc.indexOf('if (!prev || prev.sig !== built.sig || evicted) notifyKept()', rememberStart))
  const fromKeptStart = convoSrc.indexOf('function convoFromKept(')
  const hookStart = convoSrc.indexOf('export function useConversation(')
  const hookEnd = convoSrc.indexOf('\nexport ', hookStart + 1)
  assert.ok(keyOfLine && rememberStart >= 0 && rememberEnd > rememberStart && fromKeptStart > rememberEnd && hookStart > fromKeptStart && hookEnd > hookStart)

  const transpileSnippet = (src) =>
    ts.transpileModule(src, {
      compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
    }).outputText

  const keptMap = new Map()
  const pendingRenames = new Map()
  const keptScreens = new Map()
  let pendingReads = []

  const envBase = {
    window: dom.window,
    document: dom.document,
    setTimeout: fakeSetTimeout,
    clearTimeout: fakeClearTimeout,
    Date,
    useState: React.useState,
    useRef: React.useRef,
    useEffect: React.useEffect,
    useCallback: React.useCallback,
    useMemo: React.useMemo,
    kept: keptMap,
    pendingRenames,
    keptScreens,
    notifyKept: () => {},
    KEEP: 32,
    TAIL: 20,
    buildKeptSummary: () => ({ summary: {}, sig: 's1', rawTitle: '', paneTitle: '', supersededTitle: '', pendingRename: undefined }),
    knownSession: () => undefined,
    watchPushHosts: () => () => {},
    POLL: 2000,
    CONVO_POLL_COVERED: 5000,
    RETRY: 5000,
    MAX: 6000,
    initial: (of) => ({ of, entries: [], status: 'loading' }),
    isPushHostCovered: () => false,
    currentHerdrSnapshot: () => undefined,
    shouldKeepReadForSidebar: () => true,
    nextConvoReadAt: ({ now }) => now,
    convoNonePollDelay: () => 2000,
    nextPermRequests: () => undefined,
    resolveActivePermissionOutcome: structuredPermLogic.resolveActivePermissionOutcome,
    carryDismissedPermissionOutcomes: structuredPermLogic.carryDismissedPermissionOutcomes,
    latestConvoEntryMs: structuredPermLogic.latestConvoEntryMs,
    sameBind: (a, b) => a === b,
    sameMeta: () => true,
    cmdsOf: () => undefined,
    nextConvoPeers: () => undefined,
    onPushConvo: () => () => {},
    onPushStateChange: () => () => {},
    api: (_method, url) =>
      new Promise((resolve, reject) => {
        pendingReads.push({ url, resolve, reject })
      }),
    ApiError: MockApiError,
    isPaneOwnershipErrorCode: () => false,
    readSessionsNow: () => {},
    triggerCorraldHintsCheck: () => {},
    matchesConvoHint: () => false,
    convoNextPollDelay: () => 2000,
    shouldCarryConvo: convoCarry.shouldCarryConvo,
    authGen: () => 1,
    persistAgentTitle: () => {},
    resolveKeptLogTitle: () => '',
    resolveWorkingSince: () => undefined,
    classifyConvoExit: () => null,
    isInterruptedTurn: () => false,
  }

  const { keyOf, convoFromKept, useConversation } = new Function(
    'env',
    `with (env) {\n${transpileSnippet(keyOfLine)}\n${transpileSnippet(convoSrc.slice(rememberStart, rememberEnd))}\n${transpileSnippet(convoSrc.slice(fromKeptStart, hookStart))}\n${transpileSnippet(convoSrc.slice(hookStart, hookEnd).replace(/^export /, ''))}\nreturn { keyOf, convoFromKept, useConversation };\n}`,
  )(envBase)
  void convoFromKept

  let lastConvo = null
  let lastHookOutcome = undefined
  function TmuxCarryFullHarness({ sid, pane }) {
    lastConvo = useConversation(sid, true, pane)
    const receiptPane = pane ?? ''
    lastHookOutcome = useActivePermissionOutcome(lastConvo.permissionOutcome, {
      latestEntryMs: structuredPermLogic.latestConvoEntryMs(lastConvo.entries),
      agentRunning: lastConvo.agentStatus === 'busy',
      resetKey: `${sid} ${receiptPane}`,
    })
    return null
  }

  await withFakeClock(1_700_000_600_000, async () => {
    keptMap.clear()
    pendingRenames.clear()
    keptScreens.clear()
    pendingReads = []
    structuredPermLogic.clearDismissedPermissionOutcomes()

    // Step 1: Accumulate 64 old dismissed outcomes under "sess-A ".
    const fromScope = keyOf('sess-A', undefined)
    for (let i = 0; i < 64; i++) {
      structuredPermLogic.resolveActivePermissionOutcome(
        undefined,
        { id: `old-${i}`, reason: 'corral', at_ms: Date.now() - 5000 + i },
        { nowMs: Date.now(), latestEntryMs: 0, agentRunning: true },
        fromScope,
      )
    }

    const old63 = { id: 'old-63', reason: 'corral', at_ms: Date.now() - 5000 + 63 }
    const makeRes = (agentStatus, outcome) => ({
      available: true,
      gen: 1,
      rev: 1,
      entries: [],
      bind: { agent: 'claude', pane: '%0', session: 'sid-a' },
      agent_status: agentStatus,
      permission_outcome: outcome,
    })

    // Mount with pane=undefined so kept["sess-A "] has bind.pane="%0".
    const view1 = await mountReact(React.createElement(TmuxCarryFullHarness, { sid: 'sess-A', pane: undefined }))
    assert.equal(pendingReads.length, 1)
    await act(async () => {
      pendingReads.shift().resolve(makeRes('idle', old63))
      await Promise.resolve()
    })
    assert.equal(lastConvo.permissionOutcome, undefined, 'Item 3B: old-63 already dismissed under "sess-A "')

    // Step 2: Complete pane undefined -> "%0" (first carry copies 64 old entries into "sess-A %0").
    pendingReads = []
    await view1.rerender(React.createElement(TmuxCarryFullHarness, { sid: 'sess-A', pane: '%0' }))
    assert.equal(pendingReads.length, 1)

    // Step 3: On "sess-A %0", new outcome y appears on idle, then hides on busy, stays hidden on idle.
    const outcomeY = { id: 'new-y', reason: 'corral', at_ms: Date.now() - 200 }
    await act(async () => {
      pendingReads.shift().resolve(makeRes('idle', outcomeY))
      await Promise.resolve()
    })
    assert.equal(lastConvo.permissionOutcome?.id, 'new-y', 'Item 3B: new outcome y initially visible on idle')

    await advanceFakeClock(2100)
    assert.equal(pendingReads.length, 1)
    await act(async () => {
      pendingReads.shift().resolve(makeRes('busy', outcomeY))
      await Promise.resolve()
    })
    assert.equal(lastConvo.permissionOutcome, undefined, 'Item 3B: outcome y hidden on busy')

    await advanceFakeClock(2100)
    assert.equal(pendingReads.length, 1)
    await act(async () => {
      pendingReads.shift().resolve(makeRes('idle', outcomeY))
      await Promise.resolve()
    })
    assert.equal(lastConvo.permissionOutcome, undefined, 'Item 3B: outcome y stays hidden on idle')

    // Step 4: Unmount and remount directly onto pane="%0" -> convoFromKept calls
    // carryDismissedPermissionOutcomes("sess-A ", "sess-A %0") a SECOND time!
    await view1.unmount()
    pendingReads = []
    const view2 = await mountReact(React.createElement(TmuxCarryFullHarness, { sid: 'sess-A', pane: '%0' }))
    assert.equal(
      lastConvo.permissionOutcome,
      undefined,
      'Item 3B: remounting %0 MUST NOT evict newer dismissed outcome y from "sess-A %0"',
    )
    assert.equal(lastHookOutcome, undefined, 'Item 3B: hook after remount MUST keep y hidden')

    // Step 5: Next idle poll returning y -> MUST STILL STAY HIDDEN!
    assert.equal(pendingReads.length, 1)
    await act(async () => {
      pendingReads.shift().resolve(makeRes('idle', outcomeY))
      await Promise.resolve()
    })
    assert.equal(
      lastConvo.permissionOutcome,
      undefined,
      'Item 3B: next idle poll after remount MUST STILL keep outcome y hidden',
    )
    assert.equal(lastHookOutcome, undefined, 'Item 3B: hook after next idle poll MUST keep y hidden')

    await view2.unmount()
  })
}

console.log('test-round8-receipts.mjs: all assertions passed')
