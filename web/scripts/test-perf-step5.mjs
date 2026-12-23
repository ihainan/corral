// Step 5 performance batch B-2 + Exited group (#72) verification (pure Node + miniDOM + real React 19):
// 1. Sidebar `convo.group.exited` (已退出 / Exited):
//    - Normal exited & seen abnormal exited move into default-collapsed `convo.group.exited` right after `idle`.
//    - Unseen abnormal exited stays in uncollapsible `todo` (Needs you) with Error reason pill.
//    - Nested tree: exited root with unseen done child stays out of `exited`.
//    - Collapsed `convo.group.exited` keeps `r.current`, `r.inSplit`, and `isLiveBlocked(r)` visible,
//      and auto-expands on `searching: true` in both `sliceFoldedGroup` and `visibleNavEntries`.
// 2. Preview-tab small <Activity> LRU warm pool + per-session ItemsCache LRU:
//    - Real React 19 <Activity> + KeptView + reconcileDrawnViewPool:
//      A -> B -> A single-click preview swap reuses A with 0 remounts & preserved state/DOM;
//      LRU cap (PREVIEW_POOL_MAX=2 / DRAWN_MAX=3) evicts oldest via letGoBox;
//      protected (uploading / dictating) views skip eviction until protection ends;
//      convoCarry unknown-pane upgrade reuses same slotId with 0 remounts & 0 duplicates;
//      split / cross-group claim moves warm-pooled view seamlessly with 0 duplicates;
//      explicit tab close disposes immediately; account switch clears entire pool.
//    - Per-session ItemsCache LRU (ITEMS_CACHE_POOL_MAX=6): isolated per session, O(1) exact-hit,
//      LRU eviction, and auth/forgetConversations clearing.
// 3. /git & useClaudeCard account/bind/gen-isolated SWR memory cache + safety redlines:
//    - 4s fresh window + revSig hit/miss, strict isolation across (accountGen, sid, pane, pid, start,
//      agentSession, gen), bounded LRU, immediate invalidation on press/approval, clear on auth change,
//      and Redline #2: `doneHere` / `canMarkConvoSeen` never fooled by old cached/prefetch timestamps.
// 4. PaneTerminal explicit `visible` decoupled from keyboard focus `active`:
//    - Real transpiled PaneTerminal mounted in React 19:
//      visible={false} skips ResizeObserver fit() and PTY resize;
//      visible false -> true compensates with fit() and PTY resize;
//      split unfocused side (active={false}, visible={true}) responds to ResizeObserver without stealing focus.

import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import React, { Activity, useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import { createRoot } from 'react-dom/client'
import ts from 'typescript-api'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')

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

function transpileFile(rel, stubs = {}, isJsx = false) {
  let code = readSrc(rel)
  if (isJsx && !/\bimport\s+React\b/.test(code)) {
    code = `import React from 'react'\n` + code
  }
  let { outputText } = ts.transpileModule(code, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(isJsx ? { jsx: ts.JsxEmit.React, jsxFactory: 'React.createElement', jsxFragmentFactory: 'React.Fragment' } : {}),
    },
  })
  for (const [spec, url] of Object.entries(stubs)) {
    outputText = outputText.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

// Minimal in-memory DOM supporting React 19 createRoot + flushSync + <Activity> hidden styles.
function createMiniDOM() {
  class MiniEvent {
    constructor(type, init = {}) {
      this.type = type
      this.bubbles = Boolean(init.bubbles)
      this.cancelable = Boolean(init.cancelable)
      this.defaultPrevented = false
      this.target = null
      this.currentTarget = null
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
      for (const node of path) {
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
  }

  class MiniElement extends MiniNode {
    constructor(tag, doc) {
      super(1, tag.toUpperCase(), doc)
      this.tagName = tag.toUpperCase()
      this.namespaceURI = 'http://www.w3.org/1999/xhtml'
      this._attrs = new Map()
      this._styleMap = new Map()
      const self = this
      this.style = new Proxy(
        {
          setProperty(name, value) {
            if (value === '' || value == null) self._styleMap.delete(name)
            else self._styleMap.set(name, String(value))
          },
          removeProperty(name) {
            const old = self._styleMap.get(name) ?? ''
            self._styleMap.delete(name)
            return old
          },
          getPropertyValue(name) {
            return self._styleMap.get(name) ?? ''
          },
          getPropertyPriority() {
            return ''
          },
        },
        {
          get(target, prop) {
            if (prop in target) return target[prop]
            return self._styleMap.get(String(prop)) ?? ''
          },
          set(target, prop, value) {
            if (prop in target) {
              target[prop] = value
              return true
            }
            if (value === '' || value == null) self._styleMap.delete(String(prop))
            else self._styleMap.set(String(prop), String(value))
            return true
          },
        },
      )
      this.clientWidth = 800
      this.clientHeight = 500
    }
    get className() { return this._attrs.get('class') ?? '' }
    set className(v) { this._attrs.set('class', String(v ?? '')) }
    get id() { return this._attrs.get('id') ?? '' }
    set id(v) { this._attrs.set('id', String(v ?? '')) }
    getAttribute(k) { return this._attrs.has(k) ? this._attrs.get(k) : null }
    setAttribute(k, v) { this._attrs.set(k, String(v)) }
    removeAttribute(k) { this._attrs.delete(k) }
    hasAttribute(k) { return this._attrs.has(k) }
    get textContent() {
      return this.childNodes.map((c) => c.textContent ?? '').join('')
    }
    set textContent(v) {
      this.childNodes = []
      if (v !== '' && v != null) this.appendChild(new MiniText(String(v), this.ownerDocument))
    }
    focus() {
      this.ownerDocument.activeElement = this
    }
    blur() {
      if (this.ownerDocument.activeElement === this) this.ownerDocument.activeElement = this.ownerDocument.body
    }
    querySelectorAll(sel) {
      const out = []
      const walk = (n) => {
        for (const c of n.childNodes) {
          if (c.nodeType === 1) {
            if (sel.startsWith('.') && c.className.split(/\s+/).includes(sel.slice(1))) out.push(c)
            else if (sel.startsWith('[') && sel.endsWith(']')) {
              const inner = sel.slice(1, -1)
              const eq = inner.indexOf('=')
              if (eq < 0) {
                if (c.hasAttribute(inner)) out.push(c)
              } else {
                const k = inner.slice(0, eq)
                const v = inner.slice(eq + 1).replace(/^["']|["']$/g, '')
                if (c.getAttribute(k) === v) out.push(c)
              }
            } else if (c.tagName.toLowerCase() === sel.toLowerCase()) out.push(c)
            walk(c)
          }
        }
      }
      walk(this)
      return out
    }
    querySelector(sel) {
      return this.querySelectorAll(sel)[0] ?? null
    }
  }

  class MiniDocument extends MiniNode {
    constructor() {
      super(9, '#document', null)
      this.ownerDocument = this
      this.documentElement = new MiniElement('html', this)
      this.body = new MiniElement('body', this)
      this.documentElement.appendChild(this.body)
      this.appendChild(this.documentElement)
      this.activeElement = this.body
      this.hidden = false
      this.defaultView = null
    }
    createElement(tag) { return new MiniElement(tag, this) }
    createTextNode(t) { return new MiniText(t, this) }
    createComment(t) { return new MiniComment(t, this) }
    createDocumentFragment() { return new MiniNode(11, '#document-fragment', this) }
    querySelectorAll(sel) { return this.documentElement.querySelectorAll(sel) }
    querySelector(sel) { return this.documentElement.querySelector(sel) }
  }

  const document = new MiniDocument()
  class MiniIFrameElement extends MiniElement {}
  const windowObj = {
    document,
    navigator: { platform: 'Linux', userAgent: 'node-test' },
    location: { protocol: 'http:', host: '127.0.0.1:8080', pathname: '/agents' },
    HTMLElement: MiniElement,
    HTMLIFrameElement: MiniIFrameElement,
    Element: MiniElement,
    Node: MiniNode,
    Event: MiniEvent,
    addEventListener: () => {},
    removeEventListener: () => {},
    setTimeout,
    clearTimeout,
    setInterval,
    clearInterval,
    requestAnimationFrame: (fn) => setTimeout(() => fn(Date.now()), 0),
    cancelAnimationFrame: (id) => clearTimeout(id),
    matchMedia: () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }),
  }
  document.defaultView = windowObj
  return { document, window: windowObj, MiniElement, MiniEvent }
}

const dom = createMiniDOM()
globalThis.window = dom.window
globalThis.document = dom.document
globalThis.HTMLElement = dom.MiniElement
globalThis.Element = dom.MiniElement
globalThis.Node = dom.window.Node
globalThis.Event = dom.MiniEvent
Object.defineProperty(globalThis, 'navigator', { value: dom.window.navigator, configurable: true })
globalThis.location = dom.window.location
globalThis.requestAnimationFrame = dom.window.requestAnimationFrame
globalThis.cancelAnimationFrame = dom.window.cancelAnimationFrame
globalThis.__STEP5_REACT__ = React

const reactStubUrl = transpileToDataUrl(`
const R = globalThis.__STEP5_REACT__
export default R
export const {
  Activity,
  createContext,
  createElement,
  useCallback,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} = R
`)

// =============================================================================
// 1. Sidebar `convo.group.exited` (已退出 / Exited) default-collapsed group
// =============================================================================
{
  const i18nSrc = readSrc('src/i18n.ts')
  assert.match(i18nSrc, /'convo\.group\.exited':\s*'已退出'/, 'zh i18n must define convo.group.exited = 已退出')
  assert.match(i18nSrc, /'convo\.group\.exited':\s*'Exited'/, 'en i18n must define convo.group.exited = Exited')

  const agentOrder = await import(transpileFile('src/terminal/agentOrder.ts'))
  const {
    EXITED_GROUP_ID,
    buildAgentGroups,
    isGroupCollapsed,
    isGroupCollapsedByDefault,
    listOrder,
    sliceFoldedGroup,
    todoReasonOf,
    visibleNavEntries,
  } = agentOrder

  assert.equal(EXITED_GROUP_ID, 'convo.group.exited')
  assert.equal(isGroupCollapsedByDefault('convo.group.exited'), true)
  assert.equal(isGroupCollapsedByDefault('convo.group.idle'), false)

  const mkRow = (p) => ({
    where: 'proj',
    status: 'idle',
    current: false,
    onPick: () => {},
    ...p,
  })

  // Flat + nested status mode grouping:
  // - unseen abnormal exit -> stays in uncollapsible `todo` with Error tag
  // - normal exit + seen abnormal exit -> `convo.group.exited` right after `idle`
  // - live idle -> stays in `idle`
  const rows = [
    mkRow({ key: 'live-idle', title: 'Live Idle', status: 'idle', since: 5000 }),
    mkRow({ key: 'abn-unseen', title: 'Crashed Unseen', status: 'done', liveStatus: 'done', exited: true, exitAbnormal: true, failed: 'exit_code:137', since: 4000 }),
    mkRow({ key: 'norm-exited', title: 'Normal Exit', status: 'idle', exited: true, exitAbnormal: false, since: 3000 }),
    mkRow({ key: 'abn-seen', title: 'Crashed Seen', status: 'idle', exited: true, exitAbnormal: true, since: 2000 }),
  ]

  assert.deepEqual(todoReasonOf(rows[1]), { key: 'convo.reason.error', tone: 'failed' })
  assert.equal(todoReasonOf(rows[2]), null)
  assert.equal(todoReasonOf(rows[3]), null)

  for (const nestChildren of [false, true]) {
    const groups = buildAgentGroups(rows, { group: 'status', sort: 'recent', nestChildren })
    assert.deepEqual(
      groups.map((g) => g.id),
      ['convo.group.todo', 'convo.group.idle', 'convo.group.exited'],
      `nestChildren=${nestChildren}: exited group must appear right after idle`,
    )
    const todo = groups[0]
    const idle = groups[1]
    const exited = groups[2]
    assert.equal(todo.collapsible, false)
    assert.deepEqual(todo.rows.map((r) => r.key), ['abn-unseen'])
    assert.deepEqual(idle.rows.map((r) => r.key), ['live-idle'])
    assert.equal(exited.kind, 'exited')
    assert.equal(exited.collapsible, true)
    assert.equal(exited.defaultCollapsed, true)
    assert.deepEqual(exited.rows.map((r) => r.key), ['norm-exited', 'abn-seen'])
  }

  // Nested tree: exited root with an unseen done child must NOT be hidden in `exited`.
  {
    const nestedRows = [
      mkRow({ key: 'parent-exited-with-unread', title: 'Exited Parent', status: 'idle', exited: true, since: 1000 }),
      mkRow({ key: 'child-unread', title: 'Unread Child', parentKey: 'parent-exited-with-unread', status: 'done', since: 1100 }),
      mkRow({ key: 'parent-exited-clean', title: 'Clean Exited Parent', status: 'idle', exited: true, since: 900 }),
      mkRow({ key: 'child-idle', title: 'Idle Child', parentKey: 'parent-exited-clean', status: 'idle', since: 950 }),
    ]
    const groups = buildAgentGroups(nestedRows, { group: 'status', sort: 'recent', nestChildren: true })
    assert.deepEqual(
      groups.find((g) => g.kind === 'idle')?.rows.map((r) => r.key),
      ['parent-exited-with-unread', 'child-unread'],
      'exited parent with unseen done child stays visible in idle',
    )
    assert.deepEqual(
      groups.find((g) => g.kind === 'exited')?.rows.map((r) => r.key),
      ['parent-exited-clean', 'child-idle'],
      'exited parent with no active/unread children moves to exited group',
    )
  }

  // Default collapsed vs user toggle (without clobbering other groups' saved fold state):
  {
    const exitedGroup = { id: 'convo.group.exited', collapsible: true, defaultCollapsed: true }
    const idleGroup = { id: 'convo.group.idle', collapsible: true }
    const savedOtherFolded = ['convo.group.idle']
    assert.equal(isGroupCollapsed(exitedGroup, savedOtherFolded, [], false), true, 'exited defaults to collapsed')
    assert.equal(isGroupCollapsed(idleGroup, savedOtherFolded, [], false), true, 'saved folded idle stays collapsed')
    assert.equal(isGroupCollapsed(exitedGroup, savedOtherFolded, ['convo.group.exited'], false), false, 'explicitly expanded exited opens')
    assert.equal(isGroupCollapsed(idleGroup, savedOtherFolded, ['convo.group.exited'], false), true, 'expanding exited preserves idle fold state')
    assert.equal(isGroupCollapsed(exitedGroup, savedOtherFolded, [], true), false, 'searching auto-expands exited')
  }

  // sliceFoldedGroup + visibleNavEntries smart reveal (current / inSplit / searching):
  {
    const exRows = [
      mkRow({ key: 'ex-1', title: 'Exited 1', exited: true, since: 3000, current: false }),
      mkRow({ key: 'ex-cur', title: 'Exited Current', exited: true, since: 2000, current: true }),
      mkRow({ key: 'ex-split', title: 'Exited Split', exited: true, since: 1500, inSplit: true }),
      mkRow({ key: 'ex-2', title: 'Exited 2', exited: true, since: 1000, current: false }),
    ]
    const collapsedSlice = sliceFoldedGroup(exRows, {
      labelKey: 'convo.group.exited',
      collapsed: true,
      opened: false,
      searching: false,
    })
    assert.deepEqual(
      collapsedSlice.visible.map((r) => r.key),
      ['ex-cur', 'ex-split'],
      'collapsed exited group keeps current and inSplit rows visible',
    )

    const searchSlice = sliceFoldedGroup(exRows, {
      labelKey: 'convo.group.exited',
      collapsed: true,
      opened: false,
      searching: true,
    })
    assert.deepEqual(
      searchSlice.visible.map((r) => r.key),
      ['ex-1', 'ex-cur', 'ex-split', 'ex-2'],
      'searching auto-expands collapsed exited group',
    )

    const mixed = [
      mkRow({ key: 'live-1', title: 'Live 1', status: 'idle', since: 9000 }),
      ...exRows,
    ]
    assert.deepEqual(
      visibleNavEntries(mixed, { group: 'status', sort: 'recent' }).map((e) => e.key),
      ['live-1', 'ex-cur', 'ex-split'],
      'Alt+Up/Down skips hidden rows in default-collapsed exited group while keeping current & inSplit reachable',
    )
    assert.deepEqual(
      visibleNavEntries(mixed, {
        group: 'status',
        sort: 'recent',
        expandedDefaultCollapsedGroups: ['convo.group.exited'],
      }).map((e) => e.key),
      ['live-1', 'ex-1', 'ex-cur', 'ex-split', 'ex-2'],
      'expanding exited group exposes all exited rows to keyboard nav',
    )
    assert.deepEqual(
      listOrder(mixed, { group: 'status', sort: 'recent', searching: true }).map((r) => r.key),
      ['live-1', 'ex-1', 'ex-cur', 'ex-split', 'ex-2'],
      'searching exposes all matched exited rows to keyboard nav',
    )
  }

  console.log('1/4 sidebar convo.group.exited (已退出 / Exited): passed')
}

// =============================================================================
// 2. Preview-tab <Activity> LRU warm pool + per-session ItemsCache LRU
// =============================================================================
{
  const convoPerf = await import(transpileFile('src/terminal/convoPerf.ts'))
  const shown = await import(transpileFile('src/shown.ts', { react: reactStubUrl }))
  const { DRAWN_MAX, PREVIEW_POOL_MAX, clearDrawnViewPool, reconcileDrawnViewPool } = convoPerf
  const { KeptView, hideBox, keptBox, letGoBox, useWhenGone } = shown

  assert.equal(DRAWN_MAX, 3)
  assert.equal(PREVIEW_POOL_MAX, 2)

  // Real React 19 <Activity> warm pool end-to-end verification:
  // A -> B -> A single-click preview swap reuses A with 0 remounts & preserved state/DOM.
  const mountCounts = new Map()
  const disposedKeys = []

  function FakeChatView({ entryKey, initialNote }) {
    const [note, setNote] = useState(() => {
      mountCounts.set(entryKey, (mountCounts.get(entryKey) ?? 0) + 1)
      return initialNote
    })
    const kept = useWhenGone()
    useEffect(() => {
      kept.back()
      return () =>
        kept.gone(() => {
          disposedKeys.push(entryKey)
        })
    }, [kept, entryKey])
    return React.createElement(
      'div',
      { 'data-view': entryKey, 'data-note': note },
      React.createElement('button', {
        'data-bump': entryKey,
        onClick: () => setNote((s) => s + '!'),
      }, note),
    )
  }

  const container = dom.document.createElement('div')
  dom.document.body.appendChild(container)
  const root = createRoot(container)

  let pool = new Map()
  let seq = 0
  const protectedSlots = new Set()
  let now = 1000
  let lastRes = null

  function PoolHost({ state }) {
    const res = reconcileDrawnViewPool({
      prev: pool,
      visible: state.visible.map((v) => ({
        ...v,
        renderEl: (slotId) =>
          React.createElement(FakeChatView, { key: slotId, entryKey: v.entryKey, initialNote: `draft:${v.entryKey}` }),
      })),
      workspaceTabs: state.workspaceTabs,
      closedEntryKeys: state.closedEntryKeys ?? new Set(),
      waitingEntryKeys: state.waitingEntryKeys ?? new Set(),
      protectedSlotIds: protectedSlots,
      now: state.now,
      makeSlotId: () => `v-${++seq}`,
      makeBox: () => keptBox(),
      maxDrawn: DRAWN_MAX,
      maxPreviewPool: PREVIEW_POOL_MAX,
    })
    lastRes = res
    useLayoutEffect(() => {
      pool = res.next
      for (const id of res.removedSlotIds) protectedSlots.delete(id)
      for (const [id, slot] of res.next) hideBox(slot.box, !res.visibleSlotIds.has(id))
      for (const box of res.goneBoxes) letGoBox(box)
    })
    return React.createElement(
      'div',
      null,
      ...[...res.next.entries()].map(([slotId, slot]) =>
        React.createElement(
          Activity,
          { key: slotId, mode: res.visibleSlotIds.has(slotId) ? 'visible' : 'hidden' },
          React.createElement(KeptView.Provider, { value: slot.box }, slot.el),
        ),
      ),
    )
  }

  function renderPoolState({ visible, workspaceTabs, closedEntryKeys = new Set(), waitingEntryKeys = new Set() }) {
    now += 10
    flushSync(() => {
      root.render(
        React.createElement(PoolHost, {
          state: { visible, workspaceTabs, closedEntryKeys, waitingEntryKeys, now },
        }),
      )
    })
    return lastRes
  }

  // Step 1: Single-click A in preview tab `t-prev`
  const r1 = renderPoolState({
    visible: [{ tabId: 't-prev', entryKey: 'A', sid: 'sA', pane: '%1', isPreview: true }],
    workspaceTabs: new Map([['t-prev', { key: 'A', preview: true }]]),
  })
  const slotA = r1.visibleSlotByTabId.get('t-prev')
  assert.ok(slotA)
  assert.equal(mountCounts.get('A'), 1)

  // Mutate A's internal React state (simulates scroll/UI state inside view A)
  const domNodeA = container.querySelector('[data-view="A"]')
  const btnA = container.querySelector('[data-bump="A"]')
  assert.ok(domNodeA && btnA)
  flushSync(() => {
    btnA.dispatchEvent(new dom.MiniEvent('click', { bubbles: true }))
  })
  assert.equal(domNodeA.getAttribute('data-note'), 'draft:A!')

  // Step 2: Single-click B replaces `t-prev` in place -> A parks in warm pool, B mounts
  const r2 = renderPoolState({
    visible: [{ tabId: 't-prev', entryKey: 'B', sid: 'sB', pane: '%2', isPreview: true }],
    workspaceTabs: new Map([['t-prev', { key: 'B', preview: true }]]),
  })
  const slotB = r2.visibleSlotByTabId.get('t-prev')
  assert.notEqual(slotB, slotA)
  assert.equal(pool.get(slotA)?.warmPooled, true)
  assert.equal(pool.get(slotA)?.tabId, null)
  assert.equal(disposedKeys.length, 0, 'A must stay alive in warm pool, not letGoBox')

  // Step 3: Single-click A again -> hits warm pool, 0 remounts, state preserved!
  const r3 = renderPoolState({
    visible: [{ tabId: 't-prev', entryKey: 'A', sid: 'sA', pane: '%1', isPreview: true }],
    workspaceTabs: new Map([['t-prev', { key: 'A', preview: true }]]),
  })
  assert.equal(r3.visibleSlotByTabId.get('t-prev'), slotA, 'A must reuse its warm-pooled slotId')
  assert.equal(mountCounts.get('A'), 1, 'A must have 0 remounts on A -> B -> A preview toggle')
  assert.strictEqual(container.querySelector('[data-view="A"]'), domNodeA, 'A must reuse the exact same DOM node instance')
  assert.equal(domNodeA.getAttribute('data-note'), 'draft:A!', 'A internal state must survive round-trip')
  assert.equal(pool.get(slotB)?.warmPooled, true)

  // Step 4: Upload / dictation protection prevents eviction of oldest warm slot when exceeding LRU cap
  // Pool currently has: A (visible, newest), B (warm, older). Protect B, then open C and D -> B survives, A evicted!
  protectedSlots.add(slotB)
  const r4 = renderPoolState({
    visible: [{ tabId: 't-prev', entryKey: 'C', sid: 'sC', pane: '%3', isPreview: true }],
    workspaceTabs: new Map([['t-prev', { key: 'C', preview: true }]]),
  })
  const slotC = r4.visibleSlotByTabId.get('t-prev')
  assert.equal(pool.size, 3, 'C visible + A, B warm (total 3 <= DRAWN_MAX)')

  const r5 = renderPoolState({
    visible: [{ tabId: 't-prev', entryKey: 'D', sid: 'sD', pane: '%4', isPreview: true }],
    workspaceTabs: new Map([['t-prev', { key: 'D', preview: true }]]),
  })
  const slotD = r5.visibleSlotByTabId.get('t-prev')
  assert.ok(slotD)
  assert.equal(pool.has(slotB), true, 'protected uploading/dictating view B must NOT be evicted')
  assert.equal(pool.has(slotA), false, 'unprotected oldest warm slot A must be evicted instead of protected B')
  assert.ok(disposedKeys.includes('A'), 'evicted slot A must invoke letGoBox cleanup')
  assert.equal(disposedKeys.includes('B'), false, 'protected slot B must NOT invoke letGoBox')

  // Unprotect B -> next render evicts oldest warm B when exceeding budget
  protectedSlots.delete(slotB)
  const r6 = renderPoolState({
    visible: [{ tabId: 't-prev', entryKey: 'E', sid: 'sE', pane: '%5', isPreview: true }],
    workspaceTabs: new Map([['t-prev', { key: 'E', preview: true }]]),
  })
  assert.ok(r6.visibleSlotByTabId.get('t-prev'))
  assert.equal(pool.has(slotB), false, 'once upload/dictation finishes, oldest warm slot B is evicted')
  assert.ok(disposedKeys.includes('B'), 'letGoBox runs when B is truly evicted')

  // Step 5: Split / cross-group claim of warm-pooled C (no duplicate mount!)
  assert.equal(pool.get(slotC)?.warmPooled, true)
  const rSplit = renderPoolState({
    visible: [
      { tabId: 't-prev', entryKey: 'E', sid: 'sE', pane: '%5', isPreview: true },
      { tabId: 't-split', entryKey: 'C', sid: 'sC', pane: '%3', isPreview: false },
    ],
    workspaceTabs: new Map([
      ['t-prev', { key: 'E', preview: true }],
      ['t-split', { key: 'C', preview: false }],
    ]),
  })
  assert.equal(rSplit.visibleSlotByTabId.get('t-split'), slotC, 'split group 2 claims warm-pooled C slotId directly')
  assert.equal(mountCounts.get('C'), 1, 'split claim must not remount C')
  assert.equal([...pool.values()].filter((s) => s.entryKey === 'C').length, 1, 'never duplicate C across warm pool and split')

  // Step 6: convoCarry unknown-pane upgrade (pane: undefined -> '%9') keeps same slotId, 0 remounts
  const rUnknown = renderPoolState({
    visible: [{ tabId: 't-tmux', entryKey: 'tmux-s9', sid: 's9', pane: undefined, isPreview: true }],
    workspaceTabs: new Map([['t-tmux', { key: 'tmux-s9', preview: true }]]),
  })
  const slotTmux = rUnknown.visibleSlotByTabId.get('t-tmux')
  const rUpgraded = renderPoolState({
    visible: [{ tabId: 't-tmux', entryKey: 'tmux-s9:%9', sid: 's9', pane: '%9', isPreview: true }],
    workspaceTabs: new Map([['t-tmux', { key: 'tmux-s9:%9', preview: true }]]),
  })
  assert.equal(rUpgraded.visibleSlotByTabId.get('t-tmux'), slotTmux, 'convoCarry pane upgrade must preserve slotId')
  assert.equal(pool.get(slotTmux)?.pane, '%9')
  assert.equal([...pool.values()].filter((s) => s.sid === 's9').length, 1, 'convoCarry must never create duplicate slot')

  // Step 7: Account switch / clearDrawnViewPool disposes every slot cleanly
  const beforeClearSize = pool.size
  assert.ok(beforeClearSize > 0)
  const clearedBoxes = clearDrawnViewPool(pool)
  assert.equal(clearedBoxes.length, beforeClearSize)
  assert.equal(pool.size, 0, 'account switch must empty the entire view pool')
  for (const b of clearedBoxes) letGoBox(b)

  flushSync(() => root.unmount())
  container.parentNode?.removeChild(container)

  // Per-session ItemsCache LRU (convoItems.ts)
  const i18nStubUrl = transpileToDataUrl(`export const t = (k) => k`)
  const activeStepUrl = transpileFile('src/terminal/activeStep.ts')
  const rewindFilesUrl = transpileFile('src/terminal/rewindFiles.ts')
  const shellCardUrl = transpileFile('src/terminal/shellCard.ts')
  const convoItems = await import(
    transpileFile('src/terminal/convoItems.ts', {
      '../i18n': i18nStubUrl,
      './activeStep': activeStepUrl,
      './rewindFiles': rewindFilesUrl,
      './shellCard': shellCardUrl,
    }),
  )
  const { ITEMS_CACHE_POOL_MAX, createItemsCachePool } = convoItems
  assert.equal(ITEMS_CACHE_POOL_MAX, 6)

  const itemsPool = createItemsCachePool(6)
  const entriesA = [
    { seq: 1, rev: 1, role: 'user', ts: '2026-12-23T00:00:00Z', parts: [{ kind: 'text', text: 'hello A' }] },
    { seq: 2, rev: 1, role: 'assistant', ts: '2026-12-23T00:00:01Z', parts: [{ kind: 'text', text: 'world A' }] },
  ]
  const entriesB = [
    { seq: 1, rev: 1, role: 'user', ts: '2026-12-23T00:00:00Z', parts: [{ kind: 'text', text: 'hello B' }] },
    { seq: 2, rev: 1, role: 'assistant', ts: '2026-12-23T00:00:01Z', parts: [{ kind: 'text', text: 'world B' }] },
  ]
  const listA1 = itemsPool.get('1\x00sessA\x001').compute(entriesA, false, false, { agent: 'claude' })
  const listB1 = itemsPool.get('1\x00sessB\x001').compute(entriesB, false, false, { agent: 'claude' })
  const listA2 = itemsPool.get('1\x00sessA\x001').compute(entriesA, false, false, { agent: 'claude' })
  assert.strictEqual(listA2, listA1, 're-entering session A returns exact cached Item[] ref in O(1)')
  assert.notStrictEqual(listA1, listB1)

  for (let i = 1; i <= 7; i++) itemsPool.get(`1\x00s${i}\x001`)
  assert.equal(itemsPool.size(), 6, 'ItemsCachePool must stay bounded at 6 sessions')
  assert.equal(itemsPool.has('1\x00sessB\x001'), false, 'oldest session evicted by LRU')
  itemsPool.clear()
  assert.equal(itemsPool.size(), 0)

  console.log('2/4 preview-tab <Activity> LRU warm pool + ItemsCache LRU: passed')
}

// =============================================================================
// 3. /git & useClaudeCard account/bind/gen-isolated SWR cache + redlines
// =============================================================================
{
  let authListeners = []
  let curAuthGen = 1
  globalThis.__STEP5_API_MOCK__ = {
    onAuthChange: (fn) => {
      authListeners.push(fn)
      return () => {
        authListeners = authListeners.filter((x) => x !== fn)
      }
    },
    bumpAuth: () => {
      curAuthGen++
      for (const fn of [...authListeners]) fn()
    },
    authGen: () => curAuthGen,
  }
  const apiStubUrl = transpileToDataUrl(`
    export const onAuthChange = (fn) => globalThis.__STEP5_API_MOCK__.onAuthChange(fn)
    export const authGen = () => globalThis.__STEP5_API_MOCK__.authGen()
  `)
  const swr = await import(transpileFile('src/terminal/swrCache.ts', { '../api': apiStubUrl }))
  const cardLookerMod = await import(transpileFile('src/terminal/cardLooker.ts'))
  const sideStateMod = await import(transpileFile('src/terminal/sideState.ts'))

  const {
    CARD_SWR_FRESH_MS,
    GIT_SWR_FRESH_MS,
    claudeCardSwrCache,
    clearAllSwrCaches,
    formatSwrKey,
    gitSwrCache,
  } = swr

  assert.equal(GIT_SWR_FRESH_MS, 4000)
  assert.equal(CARD_SWR_FRESH_MS, 4000)

  const baseScope = {
    accountGen: 1,
    sessionId: 's1',
    pane: '%1',
    pid: 1001,
    start: 55555,
    agentSession: 'ag-1',
    gen: 2,
  }
  const k1 = formatSwrKey(baseScope)
  gitSwrCache.write(k1, { repo: true, branch: 'main', upstream: 'origin/main', ahead: 2, behind: 0 }, 10_000, 'main\x0010:5:idle')

  // Hot switch within 4s & same revSig -> hit + fresh
  const hotGit = gitSwrCache.read(k1, 12_500, { freshMs: GIT_SWR_FRESH_MS, revSig: 'main\x0010:5:idle' })
  assert.equal(hotGit.hit, true)
  assert.equal(hotGit.fresh, true)
  assert.equal(hotGit.value.ahead, 2)

  // Stale after 4s -> hit (zero flicker) + fresh: false (triggers background revalidate)
  const staleGit = gitSwrCache.read(k1, 14_500, { freshMs: GIT_SWR_FRESH_MS, revSig: 'main\x0010:5:idle' })
  assert.equal(staleGit.hit, true)
  assert.equal(staleGit.fresh, false)

  // rev / status change inside 4s -> hit + fresh: false (revalidates immediately)
  const revChangedGit = gitSwrCache.read(k1, 11_000, { freshMs: GIT_SWR_FRESH_MS, revSig: 'main\x0011:6:working' })
  assert.equal(revChangedGit.hit, true)
  assert.equal(revChangedGit.fresh, false)

  // Strict isolation across every scope dimension: accountGen, sessionId, pane, pid, start, agentSession, gen
  for (const [field, val] of [
    ['accountGen', 2],
    ['sessionId', 's2'],
    ['pane', '%2'],
    ['pid', 1002],
    ['start', 55556],
    ['agentSession', 'ag-2'],
    ['gen', 3],
  ]) {
    const otherKey = formatSwrKey({ ...baseScope, [field]: val })
    assert.equal(
      gitSwrCache.read(otherKey, 11_000, { freshMs: GIT_SWR_FRESH_MS }).hit,
      false,
      `changing ${field} must strictly miss SWR cache`,
    )
  }

  // Card SWR cache + cardLooker skipImmediateLook + Redline #1 invalidation
  claudeCardSwrCache.write(k1, { state: 'open', text: 'Heads up', actionable: true, empty: true }, 20_000, '10:0:idle')
  let cardFetches = 0
  let clock = 21_000
  const looker = cardLookerMod.cardLooker({
    fetch: () => {
      cardFetches++
      return Promise.resolve(null)
    },
    away: () => false,
    setTimeout: () => 1,
    clearTimeout: () => {},
    setInterval: () => 2,
    clearInterval: () => {},
    now: () => clock,
    found: () => {},
    failed: () => {},
  })
  const cardHit = claudeCardSwrCache.read(k1, clock, { freshMs: CARD_SWR_FRESH_MS, revSig: '10:0:idle' })
  assert.equal(cardHit.hit, true)
  assert.equal(cardHit.fresh, true)
  looker.bind('s1:%1 2', { skipImmediateLook: cardHit.fresh })
  assert.equal(cardFetches, 0, 'fresh SWR hit skips redundant immediate card fetch')

  // Redline #1: approval / press invalidates cache immediately and forces live fetch
  claudeCardSwrCache.invalidate(k1)
  assert.equal(claudeCardSwrCache.read(k1, clock, { freshMs: CARD_SWR_FRESH_MS }).hit, false)
  looker.look()
  assert.equal(cardFetches, 1, 'live refresh/press always fetches directly from server')
  looker.stop()

  // Auth change clears ALL SWR caches synchronously
  claudeCardSwrCache.write(k1, { state: 'open', text: 'User1 secret', actionable: true, empty: true }, 20_000)
  assert.ok(gitSwrCache.size() > 0 && claudeCardSwrCache.size() > 0)
  globalThis.__STEP5_API_MOCK__.bumpAuth()
  assert.equal(gitSwrCache.size(), 0, 'onAuthChange must clear gitSwrCache')
  assert.equal(claudeCardSwrCache.size(), 0, 'onAuthChange must clear claudeCardSwrCache')

  // forgetConversations() also clears all SWR caches and shared ItemsCache pool via onForgetConversations
  const convoSrc = readSrc('src/terminal/conversation.ts')
  assert.match(convoSrc, /export function onForgetConversations\(/)
  assert.match(convoSrc, /export function forgetConversations\(\)[\s\S]*forgetListeners/)
  const convoViewSrc = readSrc('src/terminal/Conversation.tsx')
  assert.match(convoViewSrc, /onForgetConversations\(\(\) => \{\s*clearSharedItemsCachePool\(\)\s*clearAllSwrCaches\(\)\s*\}\)/)
  clearAllSwrCaches()

  // Redline #2: server `doneHere` / `canMarkConvoSeen` NEVER fooled by old cached/prefetch timestamps
  const { canMarkConvoSeen } = sideStateMod
  const cachedPrefetchReadAt = 100_000
  const switchedToForegroundAt = 105_000 // shownAt when <Activity> becomes visible again
  assert.equal(
    canMarkConvoSeen({ status: 'ready', failing: false, readAt: cachedPrefetchReadAt, freshSince: switchedToForegroundAt }),
    false,
    'Redline #2: old cached or prefetch readAt < shownAt must NEVER mark conversation seen',
  )
  const freshLiveReadAt = 105_120 // real GET .../conversation finished after shownAt
  assert.equal(
    canMarkConvoSeen({ status: 'ready', failing: false, readAt: freshLiveReadAt, freshSince: switchedToForegroundAt }),
    true,
    'Redline #2: real live conversation read completing after shownAt allows /seen',
  )
  assert.equal(
    canMarkConvoSeen({ status: 'ready', failing: true, readAt: freshLiveReadAt, freshSince: switchedToForegroundAt }),
    false,
    'Redline #2: failing conversation never triggers /seen',
  )

  console.log('3/4 /git & useClaudeCard SWR cache + redlines: passed')
}

// =============================================================================
// 4. PaneTerminal explicit `visible` decoupled from keyboard focus `active`
// =============================================================================
{
  const termViewKeep = await import(transpileFile('src/terminal/termViewKeep.ts'))
  assert.equal(termViewKeep.shouldFitOnResize(false), false)
  assert.equal(termViewKeep.shouldFitOnResize(true), true)
  assert.equal(termViewKeep.shouldCompensateFitOnVisible(false, true), true)
  assert.equal(termViewKeep.shouldCompensateFitOnVisible(true, true), false)
  assert.equal(termViewKeep.shouldCompensateFitOnVisible(true, false), false)

  // Mount real PaneTerminal component in React 19 with controlled ResizeObserver, FitAddon, Terminal, WebSocket
  let resizeObservers = []
  let wsInstances = []
  let fitProposeCount = 0
  let proposedDims = { cols: 100, rows: 30 }
  let termInstances = []

  class FakeResizeObserver {
    constructor(cb) {
      this.cb = cb
      this.observed = []
      resizeObservers.push(this)
    }
    observe(el) { this.observed.push(el) }
    disconnect() { this.observed = [] }
    trigger() { this.cb([]) }
  }
  globalThis.ResizeObserver = FakeResizeObserver

  class FakeWebSocket {
    static OPEN = 1
    constructor(url) {
      this.url = url
      this.readyState = FakeWebSocket.OPEN
      this.sent = []
      wsInstances.push(this)
    }
    send(msg) { this.sent.push(msg) }
    close() { this.readyState = 3 }
  }
  globalThis.WebSocket = FakeWebSocket

  globalThis.__STEP5_PANE_STUBS__ = {
    Terminal: class FakeTerminal {
      constructor() {
        this.cols = 80
        this.rows = 24
        this.options = {}
        this.unicode = { activeVersion: '6' }
        this.textarea = dom.document.createElement('textarea')
        this.parser = { registerOscHandler: () => ({ dispose: () => {} }) }
        this.focusCalls = 0
        this.blurCalls = 0
        this.resizeCalls = []
        termInstances.push(this)
      }
      loadAddon() {}
      open() {}
      attachCustomKeyEventHandler() {}
      onData() { return { dispose: () => {} } }
      onWriteParsed() { return { dispose: () => {} } }
      onScroll() { return { dispose: () => {} } }
      onCursorMove() { return { dispose: () => {} } }
      onResize() { return { dispose: () => {} } }
      resize(cols, rows) {
        this.cols = cols
        this.rows = rows
        this.resizeCalls.push({ cols, rows })
      }
      focus() {
        this.focusCalls++
        this.textarea.focus()
      }
      blur() {
        this.blurCalls++
        this.textarea.blur()
      }
      dispose() {}
      reset() {}
    },
    FitAddon: class FakeFitAddon {
      proposeDimensions() {
        fitProposeCount++
        return { ...proposedDims }
      }
    },
    DummyAddon: class DummyAddon {
      onContextLoss() {}
      dispose() {}
    },
  }

  const termViewKeepUrl = transpileFile('src/terminal/termViewKeep.ts')
  const paneStubs = {
    react: reactStubUrl,
    '@xterm/xterm': transpileToDataUrl(`export const Terminal = globalThis.__STEP5_PANE_STUBS__.Terminal`),
    '@xterm/addon-fit': transpileToDataUrl(`export const FitAddon = globalThis.__STEP5_PANE_STUBS__.FitAddon`),
    '@xterm/addon-unicode11': transpileToDataUrl(`export const Unicode11Addon = globalThis.__STEP5_PANE_STUBS__.DummyAddon`),
    '@xterm/addon-web-links': transpileToDataUrl(`export const WebLinksAddon = globalThis.__STEP5_PANE_STUBS__.DummyAddon`),
    '@xterm/addon-webgl': transpileToDataUrl(`export const WebglAddon = globalThis.__STEP5_PANE_STUBS__.DummyAddon`),
    '../components/AppLink': transpileToDataUrl(`export const openTerminalLink = () => {}`),
    '../i18n': transpileToDataUrl(`export const t = (k) => k`),
    '../leaveGuard': transpileToDataUrl(`export const isActiveTerminalStatus = () => false; export const setLeaveGuardTerminal = () => {}`),
    '../prefs': transpileToDataUrl(`export const usePrefs = () => ({ fontSize: 13, optionIsMeta: false, webgl: false }); export const termScheme = () => ({ id: 'dark', dark: true, theme: { background: '#14161a' } })`),
    '../components/ui': transpileToDataUrl(`export const copyText = async () => true; export const isCoarse = () => false; export const useToast = () => () => {}`),
    '../shown': transpileToDataUrl(`export const modalShown = () => false`),
    './themes': transpileToDataUrl(`export const chromeVars = () => ({}); export const darkTheme = { background: '#14161a' }`),
    './panelTouchKeys': transpileToDataUrl(`export const PanelTouchKeys = () => null`),
    './paneWsMsg': transpileToDataUrl(`export const classifyPaneWsMessage = () => ({ kind: 'other' })`),
    './copyShortcut': transpileToDataUrl(`export const handleTerminalCopyShortcut = () => false`),
    './fit': transpileToDataUrl(`export const fitToEdge = () => {}`),
    './sendNowKeys': transpileToDataUrl(`export const terminalCtrlEnterBytes = () => null`),
    './termFont': transpileToDataUrl(`export const remeasureTerminalOnFontLoad = () => () => {}`),
    './termViewKeep': termViewKeepUrl,
  }

  const paneMod = await import(transpileFile('src/terminal/PaneTerminal.tsx', paneStubs, true))
  const { PaneTerminal } = paneMod

  const container = dom.document.createElement('div')
  dom.document.body.appendChild(container)
  const root = createRoot(container)
  const noop = () => {}

  // Case A: Mounted hidden (`visible={false}`) -> ResizeObserver skips fit() & WS resize
  flushSync(() => {
    root.render(
      React.createElement(PaneTerminal, {
        sid: 's1',
        pane: '%1',
        active: false,
        visible: false,
        live: { main: true },
        onSettled: noop,
        onFallback: noop,
      }),
    )
  })
  assert.equal(fitProposeCount, 0, 'visible=false on mount must skip fit()')
  const ro = resizeObservers[resizeObservers.length - 1]
  const ws = wsInstances[wsInstances.length - 1]
  const term = termInstances[termInstances.length - 1]
  assert.ok(ro && ws && term)

  proposedDims = { cols: 110, rows: 35 }
  ro.trigger()
  await new Promise((r) => setTimeout(r, 70))
  assert.equal(fitProposeCount, 0, 'visible=false must skip ResizeObserver fit()')
  assert.equal(ws.sent.filter((m) => typeof m === 'string' && m.includes('"resize"')).length, 0, 'visible=false must not send PTY resize')

  // Case B: visible transitions false -> true (even with active=false, e.g. unfocused split side!) -> compensates fit()
  flushSync(() => {
    root.render(
      React.createElement(PaneTerminal, {
        sid: 's1',
        pane: '%1',
        active: false,
        visible: true,
        live: { main: true },
        onSettled: noop,
        onFallback: noop,
      }),
    )
  })
  assert.ok(fitProposeCount >= 1, 'visible false -> true must compensate with fit()')
  assert.equal(term.cols, 110)
  assert.equal(term.rows, 35)
  assert.equal(term.focusCalls, 0, 'unfocused split side (active=false, visible=true) must NOT steal keyboard focus')
  const resizesAfterReveal = ws.sent.filter((m) => typeof m === 'string' && m.includes('"resize"'))
  assert.equal(resizesAfterReveal.length, 1, 'visible false -> true sends compensated PTY resize')
  assert.deepEqual(JSON.parse(resizesAfterReveal[0]), { t: 'resize', cols: 110, rows: 35 })

  // Case C: Split divider drag on unfocused visible side (`active={false}` && `visible={true}`) -> ResizeObserver resizes!
  const beforeDragFit = fitProposeCount
  proposedDims = { cols: 92, rows: 35 }
  ro.trigger()
  await new Promise((r) => setTimeout(r, 70))
  assert.ok(fitProposeCount > beforeDragFit, 'unfocused visible split pane must respond to ResizeObserver on split drag')
  assert.equal(term.cols, 92)
  assert.equal(term.focusCalls, 0, 'resizing unfocused split pane must still not steal focus')
  const resizesAfterDrag = ws.sent.filter((m) => typeof m === 'string' && m.includes('"resize"'))
  assert.equal(resizesAfterDrag.length, 2)
  assert.deepEqual(JSON.parse(resizesAfterDrag[1]), { t: 'resize', cols: 92, rows: 35 })

  flushSync(() => root.unmount())
  container.parentNode?.removeChild(container)

  // Verify wiring in Conversation.tsx, PanelWindow.tsx, ReplyDialog.tsx, AgentsChat.tsx
  assert.match(readSrc('src/terminal/PanelWindow.tsx'), /visible=\{visible \?\? active\}/, 'PanelWindow must forward explicit visible prop to PaneTerminal')
  assert.match(readSrc('src/terminal/Conversation.tsx'), /visible=\{active && termKeep\.visible\}/, 'Conversation main PanelWindow must pass visible={active && termKeep.visible}')
  assert.match(readSrc('src/terminal/ReplyDialog.tsx'), /visible=\{visible \?\? active\}/, 'ReplyDialog PanelWindow must forward visible prop')
  assert.match(readSrc('src/pages/AgentsChat.tsx'), /visible=\{active && !composerHidden\}/, 'AgentsChat composer PanelWindow must pass explicit visible prop')

  console.log('4/4 PaneTerminal explicit visible decoupled from active: passed')
}

console.log('test-perf-step5: all checks passed')
