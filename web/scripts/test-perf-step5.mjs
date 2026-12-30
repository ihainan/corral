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
    'lucide-react': transpileToDataUrl(`export const ClipboardPaste = () => null; export const Copy = () => null; export const SquareTerminal = () => null`),
    '@xterm/xterm': transpileToDataUrl(`export const Terminal = globalThis.__STEP5_PANE_STUBS__.Terminal`),
    '@xterm/addon-fit': transpileToDataUrl(`export const FitAddon = globalThis.__STEP5_PANE_STUBS__.FitAddon`),
    '@xterm/addon-unicode11': transpileToDataUrl(`export const Unicode11Addon = globalThis.__STEP5_PANE_STUBS__.DummyAddon`),
    '@xterm/addon-web-links': transpileToDataUrl(`export const WebLinksAddon = globalThis.__STEP5_PANE_STUBS__.DummyAddon`),
    '@xterm/addon-webgl': transpileToDataUrl(`export const WebglAddon = globalThis.__STEP5_PANE_STUBS__.DummyAddon`),
    '../components/AppLink': transpileToDataUrl(`export const openTerminalLink = () => {}`),
    '../i18n': transpileToDataUrl(`export const t = (k) => k`),
    '@xterm/xterm/css/xterm.css': transpileToDataUrl(`export {}`),
    '../leaveGuard': transpileToDataUrl(`export const isActiveTerminalStatus = () => false; export const setLeaveGuardTerminal = () => {}`),
    '../prefs': transpileToDataUrl(`export const usePrefs = () => ({ fontSize: 13, optionIsMeta: false, webgl: false }); export const termScheme = () => ({ id: 'dark', dark: true, theme: { background: '#14161a' } })`),
    '../components/ui': transpileToDataUrl(`export const MenuLayer = () => null; export const copyText = async () => true; export const isCoarse = () => false; export const useToast = () => () => {}`),
    '../shown': transpileToDataUrl(`export const modalShown = () => false`),
    './themes': transpileToDataUrl(`export const chromeVars = () => ({}); export const darkTheme = { background: '#14161a' }`),
    './panelTouchKeys': transpileToDataUrl(`export const PanelTouchKeys = () => null`),
    './paneWsMsg': transpileToDataUrl(`export const classifyPaneWsMessage = () => ({ kind: 'other' })`),
    './paneLeasePolicy': transpileToDataUrl(`
      export const initialPaneLease = (tabActive = true) => ({ lease: 'control', lastEffectiveLease: 'control', hasActiveController: true, historyReplaying: false, tabActive });
      export const applyPaneLeaseEvent = (prev) => prev;
      export const canTransmitPaneAction = () => true;
      export const describePaneLeaseBanner = () => ({ tone: 'ok', labelKey: 'paneLease.control', action: null, actionKey: null });
      export const isTerminalAutoReplyPayload = () => false;
      export const shouldRequestReadonlyOnConnect = () => false;
    `),
    './copyShortcut': transpileToDataUrl(`export const handleTerminalCopyShortcut = () => false`),
    './fit': transpileToDataUrl(`export const fitToEdge = () => {}`),
    './sendNowKeys': transpileToDataUrl(`export const terminalCtrlEnterBytes = () => null`),
    './termFont': transpileToDataUrl(`export const remeasureTerminalOnFontLoad = () => () => {}`),
    './termViewKeep': termViewKeepUrl,
    './wheelPolicy': transpileFile('src/terminal/wheelPolicy.ts'),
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

// =============================================================================
// 5. Review R1 regressions: P1-1..P1-4 & P2-1..P2-6
// =============================================================================
{
  // 5a (P1-3): Unread abnormal-exited subagent WITH live parent must enter Needs you (flat & nested)
  //            and never be hidden in default-collapsed Exited; normal finished child stays out of Needs you.
  {
    const agentOrder = await import(transpileFile('src/terminal/agentOrder.ts'))
    const { buildAgentGroups, isUnreadAbnormalExit, todoReasonOf } = agentOrder
    const mkRow = (p) => ({ where: 'proj', status: 'idle', current: false, onPick: () => {}, ...p })
    const parent = mkRow({ key: 'live-parent', title: 'Live Parent', status: 'idle', since: 5000 })
    const crashedChild = mkRow({
      key: 'crashed-child',
      title: 'Crashed Subagent',
      parentKey: 'live-parent',
      status: 'done',
      liveStatus: 'done',
      exited: true,
      exitAbnormal: true,
      failed: 'exit_code:137',
      since: 5100,
    })
    const normalDoneChild = mkRow({
      key: 'normal-done-child',
      title: 'Normal Done Subagent',
      parentKey: 'live-parent',
      status: 'done',
      liveStatus: 'done',
      exited: false,
      since: 5050,
    })
    assert.equal(isUnreadAbnormalExit(crashedChild), true)
    assert.equal(isUnreadAbnormalExit(normalDoneChild), false)
    assert.deepEqual(todoReasonOf(crashedChild), { key: 'convo.reason.error', tone: 'failed' })

    // Flat mode: crashedChild goes to `todo`, NOT `exited`; normalDoneChild stays out of `todo`.
    const flatGroups = buildAgentGroups([parent, crashedChild, normalDoneChild], {
      group: 'status',
      sort: 'recent',
      nestChildren: false,
    })
    assert.deepEqual(
      flatGroups.find((g) => g.kind === 'todo')?.rows.map((r) => r.key),
      ['crashed-child'],
      'P1-3 flat: unread abnormal-exited subagent must enter Needs you',
    )
    assert.equal(flatGroups.find((g) => g.kind === 'exited'), undefined, 'P1-3 flat: must NOT fall into Exited')

    // Nested mode: tree containing unread abnormal-exited subagent promotes into `todo`.
    const nestedGroups = buildAgentGroups([parent, crashedChild], {
      group: 'status',
      sort: 'recent',
      nestChildren: true,
    })
    assert.deepEqual(
      nestedGroups.find((g) => g.kind === 'todo')?.rows.map((r) => r.key),
      ['live-parent', 'crashed-child'],
      'P1-3 nested: tree with unread abnormal-exited subagent must promote to Needs you',
    )
    assert.equal(nestedGroups.find((g) => g.kind === 'exited'), undefined)

    // Nested mode: normal done child still does NOT promote idle parent to `todo`.
    const nestedNormalOnly = buildAgentGroups([parent, normalDoneChild], {
      group: 'status',
      sort: 'recent',
      nestChildren: true,
    })
    assert.equal(nestedNormalOnly.find((g) => g.kind === 'todo'), undefined, 'P1-3: normal finished subagent must stay out of Needs you')
    assert.match(
      readSrc('src/terminal/Conversation.tsx'),
      /const reasonTag = groupKind === 'todo' \|\| \(todoReason\?\.key === 'convo\.reason\.error' && exited && exitAbnormal\) \? todoReason : null/,
      'P1-3: SidebarRow must show Error reason tag for unread abnormal exits',
    )
  }

  // 5b (P1-2): Protected pane-less active tab convoCarry upgrade beats historical warm-pool slot for S/%1
  {
    const convoPerf = await import(transpileFile('src/terminal/convoPerf.ts'))
    const { reconcileDrawnViewPool } = convoPerf
    let seq = 0
    const mkId = () => `slot-${++seq}`
    const mkBox = (label) => ({ label })
    let pool = new Map()

    // 1. Preview S/%1 -> slot-1, then switch to B -> slot-1 parked in warm pool
    let res = reconcileDrawnViewPool({
      prev: pool,
      visible: [{ tabId: 't1', entryKey: 'S:%1', sid: 'S', pane: '%1', isPreview: true, renderEl: (id) => `el:${id}` }],
      workspaceTabs: new Map([['t1', { key: 'S:%1', preview: true }]]),
      waitingEntryKeys: new Set(),
      protectedSlotIds: new Set(),
      now: 100,
      makeSlotId: mkId,
      makeBox: () => mkBox('S-old'),
    })
    pool = res.next
    const oldSlotS1 = res.visibleSlotByTabId.get('t1')

    res = reconcileDrawnViewPool({
      prev: pool,
      visible: [{ tabId: 't1', entryKey: 'B', sid: 'B', pane: '%2', isPreview: true, renderEl: (id) => `el:${id}` }],
      workspaceTabs: new Map([['t1', { key: 'B', preview: true }]]),
      waitingEntryKeys: new Set(),
      protectedSlotIds: new Set(),
      now: 200,
      makeSlotId: mkId,
      makeBox: () => mkBox('B'),
    })
    pool = res.next
    assert.equal(pool.get(oldSlotS1)?.warmPooled, true)

    // 2. Reopen S without concrete pane -> creates slot-3; user starts dictation (protected!) & tab pinned
    res = reconcileDrawnViewPool({
      prev: pool,
      visible: [{ tabId: 't1', entryKey: 'S', sid: 'S', pane: undefined, isPreview: false, renderEl: (id) => `el:${id}` }],
      workspaceTabs: new Map([['t1', { key: 'S', preview: false }]]),
      waitingEntryKeys: new Set(),
      protectedSlotIds: new Set(),
      now: 300,
      makeSlotId: mkId,
      makeBox: () => mkBox('S-active-dictation'),
    })
    pool = res.next
    const activeSlotS = res.visibleSlotByTabId.get('t1')
    assert.notEqual(activeSlotS, oldSlotS1)

    // 3. Next poll discovers %1 on S (convoCarry upgrade on t1) while activeSlotS is protected!
    res = reconcileDrawnViewPool({
      prev: pool,
      visible: [{ tabId: 't1', entryKey: 'S:%1', sid: 'S', pane: '%1', isPreview: false, renderEl: (id) => `el:${id}` }],
      workspaceTabs: new Map([['t1', { key: 'S:%1', preview: false }]]),
      waitingEntryKeys: new Set(),
      protectedSlotIds: new Set([activeSlotS]),
      now: 400,
      makeSlotId: mkId,
      makeBox: () => mkBox('unused'),
    })
    pool = res.next
    assert.equal(res.visibleSlotByTabId.get('t1'), activeSlotS, 'P1-2: protected active tab must win convoCarry upgrade over warm-pooled old S/%1')
    assert.equal(pool.get(activeSlotS)?.pane, '%1')
    assert.equal(pool.get(activeSlotS)?.entryKey, 'S:%1')
    assert.equal(pool.has(oldSlotS1), false, 'P1-2: duplicate historical warm-pool slot must be disposed cleanly')
    assert.ok(res.removedSlotIds.includes(oldSlotS1))
    assert.ok(res.goneBoxes.some((b) => b.label === 'S-old'))
  }

  // 5c (P1-1 + P2-3 + P2-4): Real React 19 useClaudeCard out-of-order response, stale non-actionable hydration,
  //                          hidden invalidation sync, and synchronous approval invalidation.
  {
    let authGenVal = 1
    let authListeners = []
    let pendingRequests = []
    let cardPressCalls = 0

    globalThis.__STEP5_CARD_API__ = {
      api: (method, url, body) => {
        if (url.includes('/conversation/card')) {
          cardPressCalls++
          return Promise.resolve({ ok: true })
        }
        return new Promise((resolve, reject) => {
          pendingRequests.push({ method, url, body, resolve, reject })
        })
      },
      ApiError: class FakeApiError extends Error {
        constructor(code, msg) { super(msg); this.code = code }
      },
      authGen: () => authGenVal,
      onAuthChange: (fn) => {
        authListeners.push(fn)
        return () => { authListeners = authListeners.filter((x) => x !== fn) }
      },
      bumpAuth: () => {
        authGenVal++
        for (const fn of [...authListeners]) fn()
      },
    }

    const apiCardStubUrl = transpileToDataUrl(`
      export const api = (...args) => globalThis.__STEP5_CARD_API__.api(...args)
      export const ApiError = globalThis.__STEP5_CARD_API__.ApiError
      export const authGen = () => globalThis.__STEP5_CARD_API__.authGen()
      export const errorText = (e) => e?.message || 'err'
      export const onAuthChange = (fn) => globalThis.__STEP5_CARD_API__.onAuthChange(fn)
    `)
    const shownUrl = transpileFile('src/shown.ts', { react: reactStubUrl })
    const swrUrl = transpileFile('src/terminal/swrCache.ts', { '../api': apiCardStubUrl })
    const cardStateUrl = transpileFile('src/terminal/cardState.ts')
    const cardLookerUrl = transpileFile('src/terminal/cardLooker.ts')
    const cardNoticeMod = await import(
      transpileFile(
        'src/terminal/cardNotice.tsx',
        {
          react: reactStubUrl,
          '../shown': shownUrl,
          'lucide-react': transpileToDataUrl(`export const ChevronDown = () => null; export const ChevronRight = () => null`),
          '../api': apiCardStubUrl,
          '../i18n': transpileToDataUrl(`export const t = (k) => k`),
    '@xterm/xterm/css/xterm.css': transpileToDataUrl(`export {}`),
          './cardLooker': cardLookerUrl,
          './agents': transpileToDataUrl(`export const readSessionsNow = () => {}`),
          './busyCode': transpileToDataUrl(`export const isPaneOwnershipErrorCode = () => false`),
          './swrCache': swrUrl,
          './cardState': cardStateUrl,
        },
        true,
      ),
    )
    const swrMod = await import(swrUrl)
    const { useClaudeCard, invalidateClaudeCardScope } = cardNoticeMod
    const { claudeCardSwrCache, formatSwrKey } = swrMod

    const oldCard = {
      state: 'offer',
      tag: 'Heads up',
      text: 'Stale Old Card',
      choices: [{ key: '1', label: 'Dismiss' }],
      actionable: true,
      empty: true,
    }
    const bodyObj = { pane: '%1', pid: 42, start: 1000, session: 'sess-card' }
    const scopeKey = formatSwrKey({ accountGen: 1, sessionId: 's1', pane: '%1', pid: 42, start: 1000, agentSession: 'sess-card', gen: 1 })

    let latestHook = null
    function CardHarness({ activeKey, revSig, hidden = false }) {
      return React.createElement(
        Activity,
        { mode: hidden ? 'hidden' : 'visible' },
        React.createElement(CardInner, { activeKey, revSig }),
      )
    }
    function CardInner({ activeKey, revSig }) {
      latestHook = useClaudeCard('s1', activeKey, revSig, () => bodyObj, { gen: 1, revSig })
      return React.createElement('div', { 'data-card': latestHook.card?.text ?? '', 'data-stale': String(latestHook.stale) })
    }

    const c = dom.document.createElement('div')
    dom.document.body.appendChild(c)
    const r = createRoot(c)

    // P1-1: Request A delayed -> refresh() triggers Request B -> B resolves null -> A resolves late with oldCard
    flushSync(() => r.render(React.createElement(CardHarness, { activeKey: 's1:%1 1', revSig: '10:0:idle' })))
    assert.equal(pendingRequests.length, 1, 'initial query A issued')
    const reqA = pendingRequests[0]

    flushSync(() => latestHook.refresh())
    assert.equal(pendingRequests.length, 2, 'refresh query B issued')
    const reqB = pendingRequests[1]

    reqB.resolve({ card: null })
    await new Promise((res) => setTimeout(res, 10))
    assert.equal(latestHook.card, null)
    assert.equal(claudeCardSwrCache.read(scopeKey, Date.now()).value, null)

    // Late A arrives with stale oldCard -> MUST NOT overwrite UI or cache!
    reqA.resolve({ card: oldCard })
    await new Promise((res) => setTimeout(res, 10))
    assert.equal(latestHook.card, null, 'P1-1: late query A must not restore old card to UI')
    assert.equal(claudeCardSwrCache.read(scopeKey, Date.now()).value, null, 'P1-1: late query A must not overwrite cache with old card')

    // Remount within 4s -> must still show null (0 stale revival!)
    flushSync(() => r.unmount())
    const r2 = createRoot(c)
    flushSync(() => r2.render(React.createElement(CardHarness, { activeKey: 's1:%1 1', revSig: '10:0:idle' })))
    assert.equal(latestHook.card, null, 'P1-1: remount within 4s must NOT revive late old card')

    // Pre-invalidation / approval synchronous invalidation blocks in-flight response from BOTH cache AND UI!
    pendingRequests = []
    cardPressCalls = 0
    flushSync(() => latestHook.refresh())
    assert.equal(pendingRequests.length, 1)
    const reqBeforeApprove = pendingRequests[0]
    // Simulate synchronous approval invalidation (P2-4) BEFORE reqBeforeApprove resolves
    invalidateClaudeCardScope('s1', bodyObj, 1, 1)
    reqBeforeApprove.resolve({ card: oldCard })
    await new Promise((res) => setTimeout(res, 10))
    assert.equal(claudeCardSwrCache.read(scopeKey, Date.now()).hit, false, 'P1-1/P2-4: in-flight request started before invalidation must NOT backfill cache')
    assert.equal(latestHook.card, null, 'R2 P1-1: invalidated in-flight normal query must NOT restore card into UI')
    await latestHook.press('1', 'Dismiss')
    assert.equal(cardPressCalls, 0, 'R2 P1-1: invalidated card must not be pressable')

    // R2 P1-1 (shared() path + clear() path): in-flight shared look & clear() must also block late UI revival!
    const sharedHandle = latestHook.shared()
    assert.ok(sharedHandle)
    flushSync(() => latestHook.clear())
    sharedHandle.took(oldCard)
    await new Promise((res) => setTimeout(res, 10))
    assert.equal(claudeCardSwrCache.read(scopeKey, Date.now()).hit, false, 'R2 P1-1: shared() late response after clear() must NOT backfill cache')
    assert.equal(latestHook.card, null, 'R2 P1-1: shared() late response after clear() must NOT restore card into UI')

    // R2 P2-A: in-flight card press (`pending`) survives <Activity> hide -> reveal and surfaces failure error!
    pendingRequests = []
    let failPressReject = null
    const origCardApi = globalThis.__STEP5_CARD_API__.api
    globalThis.__STEP5_CARD_API__.api = (method, url, body) => {
      if (url.includes('/conversation/card')) {
        cardPressCalls++
        return new Promise((_resolve, reject) => {
          failPressReject = reject
        })
      }
      return origCardApi(method, url, body)
    }
    flushSync(() => latestHook.refresh())
    pendingRequests[0].resolve({ card: oldCard })
    await new Promise((res) => setTimeout(res, 10))
    assert.equal(latestHook.card?.text, 'Stale Old Card')
    // Start press (invalidates cache + enters pending.phase='sending')
    const pressPromise = latestHook.press('1', 'Dismiss')
    await new Promise((res) => setTimeout(res, 5))
    assert.ok(failPressReject, 'POST /conversation/card is in flight')
    // Hide <Activity> and immediately reveal BEFORE POST finishes!
    flushSync(() => r2.render(React.createElement(CardHarness, { activeKey: 's1:%1 1', revSig: '10:0:idle', hidden: true })))
    flushSync(() => r2.render(React.createElement(CardHarness, { activeKey: 's1:%1 1', revSig: '10:0:idle', hidden: false })))
    // Now POST fails -> failCardPress MUST match preserved pending.id and surface error + errorSeq!
    failPressReject(new globalThis.__STEP5_CARD_API__.ApiError('card_unreadable', 'request failed'))
    await pressPromise
    await new Promise((res) => setTimeout(res, 10))
    assert.equal(latestHook.errorSeq, 1, 'R2 P2-A: in-flight press errorSeq must survive <Activity> hide/reveal')
    assert.ok(latestHook.error.length > 0, 'R2 P2-A: in-flight press error message must survive <Activity> hide/reveal')
    globalThis.__STEP5_CARD_API__.api = origCardApi

    // P2-3: Expired cached card (10 minutes old) renders display-only with stale=true and rejects press()!
    flushSync(() => r2.unmount())
    pendingRequests = []
    cardPressCalls = 0
    claudeCardSwrCache.write(scopeKey, oldCard, Date.now() - 10 * 60_000, '10:0:idle')
    const r3 = createRoot(c)
    flushSync(() => r3.render(React.createElement(CardHarness, { activeKey: 's1:%1 1', revSig: '10:0:idle' })))
    assert.equal(latestHook.card?.text, 'Stale Old Card', 'P2-3: expired snapshot renders for zero-flicker display')
    assert.equal(latestHook.stale, true, 'P2-3: expired snapshot MUST be marked stale=true until live poll confirms')
    await latestHook.press('1', 'Dismiss')
    assert.equal(cardPressCalls, 0, 'P2-3: pressing an expired/stale cached card MUST be rejected (0 network requests)')

    // Live poll confirms card -> flips stale=false!
    assert.equal(pendingRequests.length, 1)
    pendingRequests[0].resolve({ card: oldCard })
    await new Promise((res) => setTimeout(res, 10))
    assert.equal(latestHook.stale, false, 'P2-3: live poll confirmation clears stale flag')

    // P2-3: While <Activity> is hidden, cache becomes null -> revealing <Activity> clears residual old card!
    flushSync(() => r3.render(React.createElement(CardHarness, { activeKey: 's1:%1 1', revSig: '10:0:idle', hidden: true })))
    claudeCardSwrCache.write(scopeKey, null, Date.now(), '10:0:idle')
    flushSync(() => r3.render(React.createElement(CardHarness, { activeKey: 's1:%1 1', revSig: '10:0:idle', hidden: false })))
    assert.equal(latestHook.card, null, 'P2-3: revealing <Activity> after cache updated to null must clear residual card')

    flushSync(() => r3.unmount())
    c.parentNode?.removeChild(c)

    // P2-4 source wiring: AgentsChat passes handleApprovalAct (with synchronous invalidateClaudeCardScope) to onAct
    const agentsChatSrc = readSrc('src/pages/AgentsChat.tsx')
    assert.match(agentsChatSrc, /const handleApprovalAct = useCallback\(\(\) => \{\s*const b = convo\.bind[\s\S]*?invalidateClaudeCardScope\(sid, b, convo\.gen\)/)
    const onActMatches = agentsChatSrc.match(/onAct=\{handleApprovalAct\}/g) ?? []
    assert.ok(onActMatches.length >= 3, 'P2-4: StructuredPermissionStack (main + subagent) and InlineReply must wire handleApprovalAct to onAct')
  }

  // 5d (P1-4 + P2-1 + P2-2): Real React 19 useUpstream streaming rev stability & effectivePane unification + SessionCard isolation
  {
    const convoSrc = readSrc('src/terminal/Conversation.tsx')
    const convoAst = ts.createSourceFile('Conversation.tsx', convoSrc, ts.ScriptTarget.ES2022, true, ts.ScriptKind.TSX)
    const extractFn = (sf, src, name) => {
      for (const st of sf.statements) {
        if (ts.isFunctionDeclaration(st) && st.name?.text === name) return src.slice(st.getStart(sf), st.end)
      }
      throw new Error(`Function ${name} not found`)
    }
    const upstreamCode = [
      `const UPSTREAM_EVERY = 60_000`,
      extractFn(convoAst, convoSrc, 'upstreamFromGit'),
      extractFn(convoAst, convoSrc, 'useUpstream'),
      `export { useUpstream }`,
    ].join('\n')

    let gitReqs = []
    let gitAborts = 0
    let gitAuthGen = 1
    globalThis.__STEP5_GIT_API__ = {
      api: (method, url, _body, opts) =>
        new Promise((resolve, reject) => {
          const entry = { method, url, aborted: false, resolve, reject }
          opts?.signal?.addEventListener('abort', () => {
            entry.aborted = true
            gitAborts++
            reject(new Error('aborted'))
          })
          gitReqs.push(entry)
        }),
      authGen: () => gitAuthGen,
      onAuthChange: () => () => {},
    }
    const gitApiStub = transpileToDataUrl(`
      export const api = (...args) => globalThis.__STEP5_GIT_API__.api(...args)
      export const authGen = () => globalThis.__STEP5_GIT_API__.authGen()
      export const onAuthChange = (fn) => globalThis.__STEP5_GIT_API__.onAuthChange(fn)
    `)
    const swrGitUrl = transpileFile('src/terminal/swrCache.ts', { '../api': gitApiStub })
    const upstreamMod = await import(
      transpileToDataUrl(
        `import { useEffect, useRef, useState } from '${reactStubUrl}'
         import { api, authGen } from '${gitApiStub}'
         import { formatSwrKey, GIT_SWR_FRESH_MS, gitSwrCache } from '${swrGitUrl}'
         ${upstreamCode}`,
      ),
    )

    let latestUp = null
    function UpHarness({ of, branch, bind, gen, agentStatus, tick }) {
      void tick
      latestUp = upstreamMod.useUpstream(of, branch, bind, gen, agentStatus)
      return React.createElement('div', { 'data-up': latestUp ? `${latestUp.ahead}/${latestUp.behind}` : '' })
    }
    const c = dom.document.createElement('div')
    dom.document.body.appendChild(c)
    const r = createRoot(c)
    const bind1 = { pane: '%1', pid: 101, start: 202, session: 'ag-1' }

    // P2-2: `of` without pane + `bind.pane === '%1'` -> request URL MUST include `?pane=%251`!
    flushSync(() => r.render(React.createElement(UpHarness, { of: 's1', branch: 'main', bind: bind1, gen: 1, agentStatus: 'working', tick: 1 })))
    assert.equal(gitReqs.length, 1)
    assert.equal(gitReqs[0].url, '/api/sessions/s1/git?pane=%251', 'P2-2: useUpstream must send unified effectivePane in /git URL')

    // P1-4: 6 consecutive streaming re-renders while agent is working and first /git is in flight -> 0 aborts, 0 extra requests!
    for (let tick = 2; tick <= 7; tick++) {
      flushSync(() => r.render(React.createElement(UpHarness, { of: 's1', branch: 'main', bind: bind1, gen: 1, agentStatus: 'working', tick })))
    }
    assert.equal(gitReqs.length, 1, 'P1-4: streaming updates must NOT spawn extra /git requests')
    assert.equal(gitAborts, 0, 'P1-4: streaming updates must NOT abort in-flight /git request')

    // Status transitions working -> idle while first request is still in flight -> coalesces into 1 follow-up after completion (0 aborts!)
    flushSync(() => r.render(React.createElement(UpHarness, { of: 's1', branch: 'main', bind: bind1, gen: 1, agentStatus: 'idle', tick: 8 })))
    assert.equal(gitAborts, 0, 'P1-4: status transition must NOT abort in-flight /git request')
    assert.equal(gitReqs.length, 1, 'P1-4: follow-up waits for in-flight request to settle')

    gitReqs[0].resolve({ repo: true, branch: 'main', upstream: 'origin/main', ahead: 1, behind: 0 })
    await new Promise((res) => setTimeout(res, 10))
    assert.equal(gitReqs.length, 2, 'P1-4: coalesced follow-up runs once after in-flight finishes')
    gitReqs[1].resolve({ repo: true, branch: 'main', upstream: 'origin/main', ahead: 2, behind: 0 })
    await new Promise((res) => setTimeout(res, 10))
    assert.deepEqual(latestUp, { upstream: 'origin/main', ahead: 2, behind: 0 })

    // P2-2 + R2 P2-B: Upgrading `of` from `'s1'` to `'s1 %1'` with same effectivePane does NOT recreate effect or abort in-flight /git!
    flushSync(() => r.render(React.createElement(UpHarness, { of: 's1 %1', branch: 'main', bind: bind1, gen: 1, agentStatus: 'idle', tick: 9 })))
    assert.equal(gitReqs.length, 2, 'P2-2: unified effectivePane shares cache between paneless and paned of')
    assert.equal(gitAborts, 0, 'R2 P2-B: upgrading of with identical effectivePane must NOT abort')

    // R2 P2-B: Page hides while in-flight /git finishes after working -> idle -> pendingRefresh MUST survive and fire on visibility restore!
    flushSync(() => r.render(React.createElement(UpHarness, { of: 's1 %1', branch: 'feat', bind: bind1, gen: 1, agentStatus: 'working', tick: 10 })))
    assert.equal(gitReqs.length, 3, 'branch change triggers new /git request')
    const reqBeforeHide = gitReqs[2]
    // Trigger working -> idle while reqBeforeHide is in flight -> sets pendingRefresh = true
    flushSync(() => r.render(React.createElement(UpHarness, { of: 's1 %1', branch: 'feat', bind: bind1, gen: 1, agentStatus: 'idle', tick: 11 })))
    assert.equal(gitReqs.length, 3)
    // Hide page BEFORE reqBeforeHide settles
    dom.document.hidden = true
    reqBeforeHide.resolve({ repo: true, branch: 'feat', upstream: 'origin/feat', ahead: 3, behind: 0 })
    await new Promise((res) => setTimeout(res, 10))
    assert.equal(gitReqs.length, 3, 'R2 P2-B: must not fire refresh while document.hidden')
    // Restore visibility within 4s -> preserved pendingRefresh MUST fire forced verification refresh!
    dom.document.hidden = false
    dom.document.dispatchEvent(new dom.MiniEvent('visibilitychange'))
    await new Promise((res) => setTimeout(res, 10))
    assert.equal(gitReqs.length, 4, 'R2 P2-B: restoring visibility must execute preserved pendingRefresh even within 4s fresh window')
    gitReqs[3].resolve({ repo: true, branch: 'feat', upstream: 'origin/feat', ahead: 4, behind: 0 })
    await new Promise((res) => setTimeout(res, 10))
    assert.deepEqual(latestUp, { upstream: 'origin/feat', ahead: 4, behind: 0 })

    // R2 P2-C: Concurrent same-key out-of-order /git responses cannot let older request overwrite newer committed value
    const swrGitMod = await import(swrGitUrl)
    const testGitCache = swrGitMod.createBoundedSwrCache(8)
    const tokOld = testGitCache.beginRequest('k-same')
    const tokNew = testGitCache.beginRequest('k-same')
    assert.equal(testGitCache.commit(tokNew, { repo: true, branch: 'dev' }, 50_000), true)
    assert.equal(testGitCache.commit(tokOld, { repo: true, branch: 'main' }, 50_010), false, 'R2 P2-C: older concurrent token must be rejected after newer commit')
    assert.equal(testGitCache.read('k-same', 50_020).value?.branch, 'dev', 'R2 P2-C: newer committed branch must remain intact')

    flushSync(() => r.unmount())
    c.parentNode?.removeChild(c)

    // P2-1: sessionCard.tsx CardData & useGit isolate by (pid, start, agentSession, gen) and reset git/pr on scope change
    const sessionCardSrc = readSrc('src/terminal/sessionCard.tsx')
    assert.match(sessionCardSrc, /pid\?:\s*number[\s\S]*start\?:\s*number[\s\S]*gen\?:\s*number/)
    assert.match(sessionCardSrc, /useGit\(data\.sid, data\.pane, data\.hostId, \{\s*pid: data\.pid,\s*start: data\.start,\s*agentSession: data\.sessionId,\s*gen: data\.gen,\s*\}\)/)
    assert.match(convoSrc, /pid:\s*convo\.bind\?\.pid,\s*start:\s*convo\.bind\?\.start,\s*gen:\s*convo\.gen,/)
  }

  // 5e (P2-5): Composer embedded PanelWindow passes keys={kActive} so unfocused split panel never steals focus
  {
    const agentsChatSrc = readSrc('src/pages/AgentsChat.tsx')
    const composerPanelKeys = agentsChatSrc.match(/<PanelWindow[\s\S]{0,220}keys=\{kActive\}[\s\S]{0,120}visible=\{active && !composerHidden\}/g) ?? []
    assert.equal(composerPanelKeys.length, 2, 'P2-5: both Composer PanelWindow call sites must pass keys={kActive} alongside visible')

    const termViewKeep = await import(transpileFile('src/terminal/termViewKeep.ts'))
    assert.equal(
      termViewKeep.paneFocusAction({
        active: false, // keys={kActive} on unfocused split pane
        wasActive: false,
        coarse: false,
        isLive: false, // non-live Composer PanelWindow auto-opened on right split
        isMain: false,
        modalOpen: false,
        hasFocus: false,
      }),
      'none',
      'P2-5: auto-opened non-live panel on unfocused split must NOT steal focus',
    )
  }

  // 5f (P2-6): ItemsCache exact-hit respects waitingToolId changes on identical entries reference
  {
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
    const cache = convoItems.createItemsCache()
    const entries = [
      { seq: 1, rev: 1, role: 'user', ts: '2026-12-23T00:00:00Z', parts: [{ kind: 'text', text: 'run two commands' }] },
      {
        seq: 2,
        rev: 1,
        role: 'assistant',
        ts: '2026-12-23T00:00:01Z',
        parts: [
          { kind: 'tool', tool: { id: 'tool-a', name: 'Bash', detail: 'echo a', done: false } },
          { kind: 'tool', tool: { id: 'tool-b', name: 'Bash', detail: 'echo b', done: false } },
        ],
      },
    ]
    const resA = cache.compute(entries, true, false, { agent: 'claude', waitingToolId: 'tool-a', waitingToolName: 'Bash' })
    const resB = cache.compute(entries, true, false, { agent: 'claude', waitingToolId: 'tool-b', waitingToolName: 'Bash' })
    const directB = convoItems.items(entries, true, false, { agent: 'claude', waitingToolId: 'tool-b', waitingToolName: 'Bash' })
    const workA = resA.find((it) => it.kind === 'work')
    const workB = resB.find((it) => it.kind === 'work')
    const workDirectB = directB.find((it) => it.kind === 'work')
    assert.equal(workA?.busy?.tool?.id, 'tool-a')
    assert.equal(workB?.busy?.tool?.id, 'tool-b', 'P2-6: ItemsCache must recompute when waitingToolId changes on same entries ref')
    assert.deepEqual(workB, workDirectB)
  }

  console.log('5/5 Review R1 regressions (P1-1..P1-4, P2-1..P2-6): passed')
}

// =============================================================================
// 6. Review R2 regressions: cross-split protected slot preservation,
//    convoCarry upload migration, and visible-first <Activity> DOM order
// =============================================================================
{
  // 6a (R2 P1-2 part 1): Cross-split pane upgrade must NEVER dispose a background protected formal tab slot!
  {
    const convoPerf = await import(transpileFile('src/terminal/convoPerf.ts'))
    const { reconcileDrawnViewPool } = convoPerf
    let seq = 0
    const mkId = () => `s-${++seq}`
    const mkBox = (label) => ({ label })
    let pool = new Map()

    // 1. Left split formal tab t1 opens S/%1 (slot-1) and starts an upload (protected!)
    let res = reconcileDrawnViewPool({
      prev: pool,
      visible: [{ tabId: 't1', entryKey: 'S:%1', sid: 'S', pane: '%1', isPreview: false, renderEl: (id) => id }],
      workspaceTabs: new Map([['t1', { key: 'S:%1', preview: false }]]),
      waitingEntryKeys: new Set(),
      protectedSlotIds: new Set(),
      now: 100,
      makeSlotId: mkId,
      makeBox: () => mkBox('left-upload-slot1'),
    })
    pool = res.next
    const slot1 = res.visibleSlotByTabId.get('t1')

    // 2. Left split switches to B (tB); t1 stays in workspaceTabs (hidden) with active upload protection!
    res = reconcileDrawnViewPool({
      prev: pool,
      visible: [{ tabId: 'tB', entryKey: 'B', sid: 'B', pane: '%2', isPreview: false, renderEl: (id) => id }],
      workspaceTabs: new Map([
        ['t1', { key: 'S:%1', preview: false }],
        ['tB', { key: 'B', preview: false }],
      ]),
      waitingEntryKeys: new Set(),
      protectedSlotIds: new Set([slot1]),
      now: 200,
      makeSlotId: mkId,
      makeBox: () => mkBox('left-B'),
    })
    pool = res.next
    assert.equal(pool.has(slot1), true)
    assert.equal(pool.get(slot1)?.tabId, 't1')

    // 3. Right split opens pane-less S (t2 -> slot-3)
    res = reconcileDrawnViewPool({
      prev: pool,
      visible: [
        { tabId: 'tB', entryKey: 'B', sid: 'B', pane: '%2', isPreview: false, renderEl: (id) => id },
        { tabId: 't2', entryKey: 'S', sid: 'S', pane: undefined, isPreview: false, renderEl: (id) => id },
      ],
      workspaceTabs: new Map([
        ['t1', { key: 'S:%1', preview: false }],
        ['tB', { key: 'B', preview: false }],
        ['t2', { key: 'S', preview: false }],
      ]),
      waitingEntryKeys: new Set(),
      protectedSlotIds: new Set([slot1]),
      now: 300,
      makeSlotId: mkId,
      makeBox: () => mkBox('right-paneless'),
    })
    pool = res.next

    // 4. Next poll recovers %1 on right split t2 -> slot-3 upgrades to S:%1; slot-1 (protected formal tab t1) MUST NOT be disposed!
    res = reconcileDrawnViewPool({
      prev: pool,
      visible: [
        { tabId: 'tB', entryKey: 'B', sid: 'B', pane: '%2', isPreview: false, renderEl: (id) => id },
        { tabId: 't2', entryKey: 'S:%1', sid: 'S', pane: '%1', isPreview: false, renderEl: (id) => id },
      ],
      workspaceTabs: new Map([
        ['t1', { key: 'S:%1', preview: false }],
        ['tB', { key: 'B', preview: false }],
        ['t2', { key: 'S:%1', preview: false }],
      ]),
      waitingEntryKeys: new Set(),
      protectedSlotIds: new Set([slot1]),
      now: 400,
      makeSlotId: mkId,
      makeBox: () => mkBox('unused'),
    })
    pool = res.next
    assert.equal(pool.has(slot1), true, 'R2 P1-2: background protected formal tab slot must NOT be deleted when another split upgrades to same key')
    assert.equal(res.removedSlotIds.includes(slot1), false, 'R2 P1-2: protected slot must not appear in removedSlotIds')
    assert.equal(res.goneBoxes.some((b) => b.label === 'left-upload-slot1'), false, 'R2 P1-2: protected slot KeptBox must NOT trigger letGoBox')
  }

  // 6b (R2 P1-2 part 2): Single-pane convoCarry upgrade preserves in-flight upload queue & migrates forKey
  {
    const agentsChatSrc = readSrc('src/pages/AgentsChat.tsx')
    assert.match(
      agentsChatSrc,
      /const migrateUploads =\s*allowBaseKeyUpgrade \|\|\s*\(wasSid === sid && wasBase === baseKey && was === wasBase && draftKey !== baseKey\)[\s\S]*?if \(migrateUploads\) \{\s*\/\/ Same mounted agent upgraded[\s\S]*?setUps\(\(l\) => \(l\.length \? l\.map\(\(x\) => \(x\.forKey === was \|\| x\.forKey === wasBase \? \{ \.\.\.x, forKey: draftKey \} : x\)\) : l\)\)\s*\} else \{\s*upAbort\.current\?\.abort\(\)/,
      'R2 P1-2: ComposerBox draftKey effect must migrate uploads instead of aborting on convoCarry upgrade',
    )
    assert.match(
      agentsChatSrc,
      /const effectiveForKey = upsRef\.current\.find\(\(x\) => x\.id === u\.id\)\?\.forKey \?\? u\.forKey/,
      'R2 P1-2: in-flight upload completion must read migrated effectiveForKey from upsRef',
    )

    // Behavioral check with real canUpgradePaneLessDraftKey: pane-less -> %1 migrates queue without aborting; %1 -> %2 aborts!
    const ccMod = await import(
      transpileFile('src/terminal/composerController.ts', {
        './drafts': transpileToDataUrl(`export const getDraft = () => ''`),
      }),
    )
    const { canUpgradePaneLessDraftKey } = ccMod
    let aborted = false
    let ups = [
      { id: 1, state: 'going', forKey: 'agents 1|tmux|sock|$0 %1' },
      { id: 2, state: 'wait', forKey: 'agents 1|tmux|sock|$0 %1' },
    ]
    const applyDraftKeyChange = ({ was, draftKey, wasBase, baseKey, wasSid, sid, wasPane, curPane, wasBoundPane }) => {
      const allowBaseKeyUpgrade = canUpgradePaneLessDraftKey({
        prevSid: wasSid,
        nextSid: sid,
        prevPane: wasPane,
        nextPane: curPane,
        prevBoundPane: wasBoundPane,
      })
      const migrateUploads =
        allowBaseKeyUpgrade || (wasSid === sid && wasBase === baseKey && was === wasBase && draftKey !== baseKey)
      if (migrateUploads) {
        ups = ups.map((x) => (x.forKey === was || x.forKey === wasBase ? { ...x, forKey: draftKey } : x))
      } else {
        aborted = true
        ups = []
      }
    }
    applyDraftKeyChange({
      was: 'agents 1|tmux|sock|$0 %1',
      draftKey: 'agents 1|tmux|sock|$0|%1 %1',
      wasBase: 'agents 1|tmux|sock|$0',
      baseKey: 'agents 1|tmux|sock|$0|%1',
      wasSid: 's1',
      sid: 's1',
      wasPane: undefined,
      curPane: '%1',
      wasBoundPane: '%1',
    })
    assert.equal(aborted, false, 'R2 P1-2: convoCarry pane-less -> %1 must NOT abort in-flight upload')
    assert.equal(ups.length, 2, 'R2 P1-2: upload queue must remain intact across convoCarry')
    assert.deepEqual(
      ups.map((u) => u.forKey),
      ['agents 1|tmux|sock|$0|%1 %1', 'agents 1|tmux|sock|$0|%1 %1'],
      'R2 P1-2: all queued/in-flight uploads must re-home to upgraded draftKey',
    )
    // Switching to a different pane (%1 -> %2) MUST still abort and clear!
    applyDraftKeyChange({
      was: 'agents 1|tmux|sock|$0|%1 %1',
      draftKey: 'agents 1|tmux|sock|$0|%2 %2',
      wasBase: 'agents 1|tmux|sock|$0|%1',
      baseKey: 'agents 1|tmux|sock|$0|%2',
      wasSid: 's1',
      sid: 's1',
      wasPane: '%1',
      curPane: '%2',
      wasBoundPane: '%1',
    })
    assert.equal(aborted, true, 'switching to a different pane must abort previous pane uploads')
    assert.equal(ups.length, 0)
  }

  // 6c (DOM ordering): AgentsChat renders visible <Activity> slots ahead of hidden warm-pool slots
  // while preserving committed DOM order among existing visible slots to avoid insertBefore scroll resets.
  {
    const agentsChatSrc = readSrc('src/pages/AgentsChat.tsx')
    assert.match(
      agentsChatSrc,
      /const orderedDrawnEntries = orderDrawnSlotEntries\(\s*next\.entries\(\),\s*visibleSlotBySlotId,\s*committedDrawnOrderRef\.current,?\s*\)[\s\S]*?\{orderedDrawnEntries\.map\(\(\[slotId, v\]\)/,
      'AgentsChat must order <Activity> slots via orderDrawnSlotEntries(next.entries(), visibleSlotBySlotId, committedDrawnOrderRef.current)',
    )
    const convoPerf = await import(transpileFile('src/terminal/convoPerf.ts'))
    const { orderDrawnSlotEntries } = convoPerf

    const reactPlacedMoves = (prevOrder, nextOrder) => {
      const prevIdx = new Map(prevOrder.map((id, i) => [id, i]))
      let lastPlacedIndex = 0
      const moved = []
      for (const id of nextOrder) {
        const oldIdx = prevIdx.get(id)
        if (oldIdx === undefined) continue
        if (oldIdx < lastPlacedIndex) moved.push(id)
        else lastPlacedIndex = oldIdx
      }
      return moved
    }

    // Left switches from A to warm hidden C while Right B stays visible:
    // B must NOT be moved by React's reconcileChildrenArray, and all visible slots precede hidden slots.
    const prev1 = ['A', 'B', 'C']
    const entries1 = new Map([['A', 'a'], ['B', 'b'], ['C', 'c']])
    const vis1 = new Map([['C', { slotIndex: 0 }], ['B', { slotIndex: 1 }]])
    const out1 = orderDrawnSlotEntries(entries1.entries(), vis1, prev1).map(([id]) => id)
    assert.deepEqual(out1, ['B', 'C', 'A'], 'visible existing slots must preserve ascending prevIdx ahead of hidden slots')
    assert.equal(reactPlacedMoves(prev1, out1).includes('B'), false, 'still-visible right pane B must suffer 0 DOM moves')
    assert.equal(reactPlacedMoves(prev1, out1).includes('C'), false, 'promoted warm-pool pane C must suffer 0 DOM moves')

    // Left switches from C to brand-new D while Right B stays visible (A evicted):
    const entries2 = new Map([['B', 'b'], ['C', 'c'], ['D', 'd']])
    const vis2 = new Map([['D', { slotIndex: 0 }], ['B', { slotIndex: 1 }]])
    const out2 = orderDrawnSlotEntries(entries2.entries(), vis2, out1).map(([id]) => id)
    assert.deepEqual(out2, ['B', 'D', 'C'], 'brand-new visible slot D must come after existing visible B and ahead of hidden C')
    assert.deepEqual(reactPlacedMoves(out1, out2), [], 'switching left to brand-new tab must move 0 existing DOM nodes')
  }

  console.log('6/6 Review R2 regressions (P1-1, P1-2, P2-A..C, DOM order): passed')
}

// =============================================================================
// 7. Review R3 regressions (P1-1, P1-2, P2-A, P2-B, P2-C)
// =============================================================================
{
  // 7a (R3 P1-1): Explicitly closing a duplicate cross-split tab MUST dispose its slot
  // (even when protected and even when another split holds the same entryKey!)
  {
    const convoPerf = await import(transpileFile('src/terminal/convoPerf.ts'))
    const { reconcileDrawnViewPool } = convoPerf
    let seq = 0
    const mkId = () => `r3-${++seq}`
    const mkBox = (label) => ({ label })
    let pool = new Map()

    // 1. Left split formal tab t1 opens S:%1 (slot-1)
    let res = reconcileDrawnViewPool({
      prev: pool,
      visible: [{ tabId: 't1', entryKey: 'S:%1', sid: 'S', pane: '%1', isPreview: false, renderEl: (id) => id }],
      workspaceTabs: new Map([['t1', { key: 'S:%1', preview: false }]]),
      waitingEntryKeys: new Set(),
      protectedSlotIds: new Set(),
      now: 100,
      makeSlotId: mkId,
      makeBox: () => mkBox('left-t1'),
    })
    pool = res.next
    const slot1 = res.visibleSlotByTabId.get('t1')

    // 2. Left switches to B (tB); right opens pane-less S (t2 -> slot-3) and starts uploading (protected!)
    res = reconcileDrawnViewPool({
      prev: pool,
      visible: [
        { tabId: 'tB', entryKey: 'B', sid: 'B', pane: '%2', isPreview: false, renderEl: (id) => id },
        { tabId: 't2', entryKey: 'S', sid: 'S', pane: undefined, isPreview: false, renderEl: (id) => id },
      ],
      workspaceTabs: new Map([
        ['t1', { key: 'S:%1', preview: false }],
        ['tB', { key: 'B', preview: false }],
        ['t2', { key: 'S', preview: false }],
      ]),
      waitingEntryKeys: new Set(),
      protectedSlotIds: new Set(),
      now: 200,
      makeSlotId: mkId,
      makeBox: () => mkBox('right-t2-upload'),
    })
    pool = res.next
    const slot2 = res.visibleSlotByTabId.get('t2')

    // 3. Right pane recovers %1 -> slot2 upgrades to S:%1 while uploading (protectedSlotIds = [slot2])
    res = reconcileDrawnViewPool({
      prev: pool,
      visible: [
        { tabId: 'tB', entryKey: 'B', sid: 'B', pane: '%2', isPreview: false, renderEl: (id) => id },
        { tabId: 't2', entryKey: 'S:%1', sid: 'S', pane: '%1', isPreview: false, renderEl: (id) => id },
      ],
      workspaceTabs: new Map([
        ['t1', { key: 'S:%1', preview: false }],
        ['tB', { key: 'B', preview: false }],
        ['t2', { key: 'S:%1', preview: false }],
      ]),
      waitingEntryKeys: new Set(),
      protectedSlotIds: new Set([slot2]),
      now: 300,
      makeSlotId: mkId,
      makeBox: () => mkBox('unused'),
    })
    pool = res.next
    assert.equal(pool.has(slot1), true)
    assert.equal(pool.has(slot2), true)

    // 4. Left refocuses t1 (S:%1 visible); user EXPLICITLY CLOSES right tab t2 (removed from workspaceTabs)
    res = reconcileDrawnViewPool({
      prev: pool,
      visible: [{ tabId: 't1', entryKey: 'S:%1', sid: 'S', pane: '%1', isPreview: false, renderEl: (id) => id }],
      workspaceTabs: new Map([
        ['t1', { key: 'S:%1', preview: false }],
        ['tB', { key: 'B', preview: false }],
      ]),
      waitingEntryKeys: new Set(),
      protectedSlotIds: new Set([slot2]),
      now: 400,
      makeSlotId: mkId,
      makeBox: () => mkBox('unused'),
    })
    pool = res.next
    assert.equal(pool.has(slot1), true, 'R3 P1-1: remaining live left tab slot1 must stay mounted')
    assert.equal(pool.has(slot2), false, 'R3 P1-1: explicitly closed duplicate tab slot2 MUST be disposed even if protected')
    assert.equal(res.removedSlotIds.includes(slot2), true, 'R3 P1-1: closed slot2 must appear in removedSlotIds')
    assert.equal(res.goneBoxes.some((b) => b.label === 'right-t2-upload'), true, 'R3 P1-1: closed slot2 KeptBox must trigger letGoBox to abort uploads')

    // Variant: even when closed slot2 precedes hidden open slot1 in Map order (neither visible),
    // closed slot2 must NOT steal t1's ownership and MUST be disposed while slot1 stays intact.
    const reversePool = new Map([
      ['s-closed', { slotId: 's-closed', tabId: 't2', entryKey: 'S:%1', sid: 'S', pane: '%1', el: 'c', box: mkBox('closed-box'), seen: 10, warmPooled: false }],
      ['s-open', { slotId: 's-open', tabId: 't1', entryKey: 'S:%1', sid: 'S', pane: '%1', el: 'o', box: mkBox('open-box'), seen: 20, warmPooled: false }],
      ['s-other', { slotId: 's-other', tabId: 'tB', entryKey: 'B', sid: 'B', pane: '%2', el: 'b', box: mkBox('b-box'), seen: 30, warmPooled: false }],
    ])
    const revRes = reconcileDrawnViewPool({
      prev: reversePool,
      visible: [{ tabId: 'tB', entryKey: 'B', sid: 'B', pane: '%2', isPreview: false, renderEl: (id) => id }],
      workspaceTabs: new Map([
        ['t1', { key: 'S:%1', preview: false }],
        ['tB', { key: 'B', preview: false }],
      ]),
      waitingEntryKeys: new Set(),
      protectedSlotIds: new Set(['s-closed']),
      now: 500,
      makeSlotId: mkId,
      makeBox: () => mkBox('unused'),
    })
    assert.equal(revRes.next.has('s-open'), true, 'R3 P1-1: hidden open formal tab slot must stay owned by t1')
    assert.equal(revRes.next.get('s-open')?.tabId, 't1')
    assert.equal(revRes.next.has('s-closed'), false, 'R3 P1-1: closed slot before hidden open slot must be disposed, not steal t1')
    assert.equal(revRes.goneBoxes.some((b) => b.label === 'closed-box'), true)
  }

  // 7b (R3 P1-2): ComposerBox draftKey migration runs in useLayoutEffect (same commit phase as insertNow),
  // so an upload resolving in a microtask between layout commit and passive useEffect NEVER drops its attachment path!
  {
    const agentsChatSrc = readSrc('src/pages/AgentsChat.tsx')
    assert.match(
      agentsChatSrc,
      /const lastBoundPane = useRef\(boundPane\)[\s\S]{0,400}useLayoutEffect\(\(\) => \{\s*const was = lastKey\.current[\s\S]*?const migrateUploads =[\s\S]*?migrateDraftOnKeyChange\(/,
      'R3 P1-2: ComposerBox draftKey/upload migration must run inside useLayoutEffect, not passive useEffect',
    )

    const ccMod = await import(
      transpileFile('src/terminal/composerController.ts', {
        './drafts': transpileToDataUrl(`export const getDraft = () => ''`),
      }),
    )
    const { canUpgradePaneLessDraftKey, migrateDraftOnKeyChange } = ccMod

    const drafts = new Map()
    const getDraft = (k) => drafts.get(k) ?? ''
    const keepDraft = (k, v) => drafts.set(k, v)

    const deferredUploads = []
    let abortCount = 0
    let triggerMicrotaskResolveOnUpgrade = false
    let passiveEffectRan = false

    function UploadUpgradeHarness({ draftKey, baseKey, sid, curPane, boundPane }) {
      const draftKeyNow = React.useRef(draftKey)
      draftKeyNow.current = draftKey
      const insertNow = React.useRef(null)
      const insert = (text) => {
        const k = draftKeyNow.current
        keepDraft(k, getDraft(k) + text)
      }
      React.useLayoutEffect(() => {
        insertNow.current = { key: draftKey, insert }
      })

      const [ups, setUpsRaw] = React.useState([])
      const upsRef = React.useRef(ups)
      const upAbort = React.useRef(null)
      const setUps = React.useCallback((nextOrFn) => {
        const next = typeof nextOrFn === 'function' ? nextOrFn(upsRef.current) : nextOrFn
        upsRef.current = next
        setUpsRaw(next)
      }, [])

      const lastKey = React.useRef(draftKey)
      const lastBaseKey = React.useRef(baseKey)
      const lastSid = React.useRef(sid)
      const lastPane = React.useRef(curPane)
      const lastBoundPane = React.useRef(boundPane)

      React.useLayoutEffect(() => {
        const was = lastKey.current
        const wasBase = lastBaseKey.current
        const wasSid = lastSid.current
        const wasPane = lastPane.current
        const wasBoundPane = lastBoundPane.current
        lastBaseKey.current = baseKey
        lastSid.current = sid
        lastPane.current = curPane
        lastBoundPane.current = boundPane
        if (was === draftKey) return
        lastKey.current = draftKey
        const allowBaseKeyUpgrade = canUpgradePaneLessDraftKey({
          prevSid: wasSid,
          nextSid: sid,
          prevPane: wasPane,
          nextPane: curPane,
          prevBoundPane: wasBoundPane,
        })
        const migrateUploads =
          allowBaseKeyUpgrade || (wasSid === sid && wasBase === baseKey && was === wasBase && draftKey !== baseKey)
        if (migrateUploads) {
          setUps((l) => (l.length ? l.map((x) => (x.forKey === was || x.forKey === wasBase ? { ...x, forKey: draftKey } : x)) : l))
        } else {
          upAbort.current?.abort()
          setUps([])
        }
        migrateDraftOnKeyChange({
          prevKey: was,
          nextKey: draftKey,
          baseKey,
          prevBaseKey: wasBase,
          allowBaseKeyUpgrade,
          read: getDraft,
          write: keepDraft,
          clearSlash: () => {},
          hadSlashPut: false,
        })
        if (triggerMicrotaskResolveOnUpgrade && deferredUploads[0]) {
          triggerMicrotaskResolveOnUpgrade = false
          // Still inside layout commit phase (BEFORE passive useEffect runs):
          // insertNow, lastKey, and upsRef MUST all already agree on the upgraded draftKey!
          assert.equal(passiveEffectRan, false, 'migration must complete during layout phase before passive useEffect')
          assert.equal(insertNow.current?.key, draftKey)
          assert.equal(lastKey.current, draftKey)
          assert.equal(upsRef.current[0]?.forKey, draftKey)
          // Resolve upload #1 right at layout commit boundary so its `.then()` runs in the microtask right after commit.
          deferredUploads[0].resolve({ path: '/a' })
        }
      }, [draftKey, baseKey, sid, curPane, boundPane])

      React.useEffect(() => {
        if (draftKey.includes('|%1')) passiveEffectRan = true
      }, [draftKey])

      const pumpRef = React.useRef(() => {})
      pumpRef.current = () => {
        const curUps = upsRef.current
        if (curUps.some((x) => x.state === 'going')) return
        const u = curUps.find((x) => x.state === 'wait')
        if (!u) return
        if (lastKey.current !== u.forKey) {
          setUps((l) => l.filter((x) => x.forKey === lastKey.current))
          return
        }
        const abort = new AbortController()
        abort.signal.addEventListener('abort', () => { abortCount++ })
        upAbort.current = abort
        const mine = (f) => setUps((l) => l.flatMap((x) => (x.id === u.id ? (f(x) ?? []) : [x])))
        mine((x) => ({ ...x, state: 'going', abort }))
        new Promise((resolve) => {
          deferredUploads.push({ id: u.id, resolve })
        }).then((r) => {
          if (abort.signal.aborted) return
          const effectiveForKey = upsRef.current.find((x) => x.id === u.id)?.forKey ?? u.forKey
          mine(() => null)
          if (lastKey.current === effectiveForKey) {
            const into = insertNow.current
            if (into && into.key === effectiveForKey) into.insert(r.path + ' ')
          }
          queueMicrotask(() => pumpRef.current())
        })
      }

      React.useEffect(() => {
        UploadUpgradeHarness.enqueue = (files) => {
          setUps((l) => [
            ...l,
            ...files.map((name, i) => ({ id: i + 1, name, state: 'wait', forKey: draftKeyNow.current })),
          ])
          queueMicrotask(() => pumpRef.current())
        }
      }, [setUps])

      return React.createElement('div', null, draftKey)
    }

    const c = dom.document.createElement('div')
    dom.document.body.appendChild(c)
    const r = createRoot(c)
    flushSync(() =>
      r.render(
        React.createElement(UploadUpgradeHarness, {
          draftKey: 'agents 1|tmux|sock|$0 %1',
          baseKey: 'agents 1|tmux|sock|$0',
          sid: 's1',
          curPane: undefined,
          boundPane: '%1',
        }),
      ),
    )
    UploadUpgradeHarness.enqueue(['a.png', 'b.png'])
    await new Promise((res) => setTimeout(res, 10))
    assert.equal(deferredUploads.length, 1, 'upload #1 started')

    // Trigger pane-less -> %1 upgrade while upload #1 resolves between layout commit & passive useEffect!
    triggerMicrotaskResolveOnUpgrade = true
    r.render(
      React.createElement(UploadUpgradeHarness, {
        draftKey: 'agents 1|tmux|sock|$0|%1 %1',
        baseKey: 'agents 1|tmux|sock|$0|%1',
        sid: 's1',
        curPane: '%1',
        boundPane: '%1',
      }),
    )
    await new Promise((res) => setTimeout(res, 20))
    assert.equal(deferredUploads.length, 2, 'upload #2 must start after upload #1 finishes')
    deferredUploads[1].resolve({ path: '/b' })
    await new Promise((res) => setTimeout(res, 20))

    assert.equal(abortCount, 0, 'R3 P1-2: pane upgrade must NOT abort uploads')
    assert.equal(
      getDraft('agents 1|tmux|sock|$0|%1 %1'),
      '/a /b ',
      'R3 P1-2: BOTH /a (resolved between layout & passive effects) and /b must be written to upgraded draft',
    )
    flushSync(() => r.unmount())
    c.parentNode?.removeChild(c)
  }

  // 7c (R3 P2-A): Card press failing while <Activity mode="hidden"> preserves error & errorSeq across reveal + live poll!
  {
    let authGenVal = 1
    let pendingLook = []
    let pendingPress = null

    globalThis.__STEP5_R3_CARD_API__ = {
      api: (method, url) => {
        if (url.includes('/conversation/card')) {
          return new Promise((resolve, reject) => {
            pendingPress = { resolve, reject }
          })
        }
        return new Promise((resolve, reject) => {
          pendingLook.push({ method, url, resolve, reject })
        })
      },
      ApiError: class FakeApiError extends Error {
        constructor(code, msg) { super(msg); this.code = code }
      },
      authGen: () => authGenVal,
      onAuthChange: () => () => {},
    }

    const apiStubUrl = transpileToDataUrl(`
      export const api = (...args) => globalThis.__STEP5_R3_CARD_API__.api(...args)
      export const ApiError = globalThis.__STEP5_R3_CARD_API__.ApiError
      export const authGen = () => globalThis.__STEP5_R3_CARD_API__.authGen()
      export const errorText = (e) => e?.message || 'err'
      export const onAuthChange = (fn) => globalThis.__STEP5_R3_CARD_API__.onAuthChange(fn)
    `)
    const shownUrl = transpileFile('src/shown.ts', { react: reactStubUrl })
    const swrUrl = transpileFile('src/terminal/swrCache.ts', { '../api': apiStubUrl })
    const cardStateUrl = transpileFile('src/terminal/cardState.ts')
    const cardLookerUrl = transpileFile('src/terminal/cardLooker.ts')
    const cardNoticeMod = await import(
      transpileFile(
        'src/terminal/cardNotice.tsx',
        {
          react: reactStubUrl,
          '../shown': shownUrl,
          'lucide-react': transpileToDataUrl(`export const ChevronDown = () => null; export const ChevronRight = () => null`),
          '../api': apiStubUrl,
          '../i18n': transpileToDataUrl(`export const t = (k) => k`),
    '@xterm/xterm/css/xterm.css': transpileToDataUrl(`export {}`),
          './cardLooker': cardLookerUrl,
          './agents': transpileToDataUrl(`export const readSessionsNow = () => {}`),
          './busyCode': transpileToDataUrl(`export const isPaneOwnershipErrorCode = () => false`),
          './swrCache': swrUrl,
          './cardState': cardStateUrl,
        },
        true,
      ),
    )
    const { useClaudeCard } = cardNoticeMod
    const bodyObj = { pane: '%1', pid: 55, start: 2000, session: 'sess-r3-err' }
    const theCard = {
      state: 'offer',
      tag: 'Permission',
      text: 'Allow command?',
      choices: [{ key: '1', label: 'Allow' }],
      actionable: true,
      empty: true,
    }
    let hook = null
    function Harness({ hidden }) {
      return React.createElement(
        Activity,
        { mode: hidden ? 'hidden' : 'visible' },
        React.createElement(Inner),
      )
    }
    function Inner() {
      hook = useClaudeCard('s-r3', 's-r3:%1 1', '1:0:wait', () => bodyObj, { gen: 1, revSig: '1:0:wait' })
      return React.createElement('div', null, hook.error)
    }

    const c = dom.document.createElement('div')
    dom.document.body.appendChild(c)
    const r = createRoot(c)
    flushSync(() => r.render(React.createElement(Harness, { hidden: false })))
    pendingLook[0].resolve({ card: theCard })
    await new Promise((res) => setTimeout(res, 15))
    assert.equal(hook.card?.text, 'Allow command?')
    assert.equal(hook.stale, false)

    // User presses card (sync invalidates SWR cache), then switches away (<Activity mode="hidden">)
    flushSync(() => { hook.press('1', 'Allow') })
    assert.ok(pendingPress, 'card press POST started')
    flushSync(() => r.render(React.createElement(Harness, { hidden: true })))

    // POST fails while hidden!
    pendingPress.reject(new globalThis.__STEP5_R3_CARD_API__.ApiError('failed', 'request failed'))
    await new Promise((res) => setTimeout(res, 15))

    // User returns (<Activity mode="visible">): cache is empty (invalidated by press),
    // yet error & errorSeq MUST be preserved and card marked stale: true until live poll confirms!
    flushSync(() => r.render(React.createElement(Harness, { hidden: false })))
    assert.equal(hook.error, 'request failed', 'R3 P2-A: press error from hidden period must survive reveal')
    assert.equal(hook.errorSeq, 1, 'R3 P2-A: errorSeq must remain 1 across reveal')
    assert.equal(hook.stale, true, 'R3 P2-A: unverified card must stay stale: true until live poll confirms')

    // Live poll restores the same card -> stale clears to false AND error/errorSeq stay visible!
    assert.ok(pendingLook.length >= 2)
    pendingLook[pendingLook.length - 1].resolve({ card: theCard })
    await new Promise((res) => setTimeout(res, 15))
    assert.equal(hook.stale, false)
    assert.equal(hook.error, 'request failed', 'R3 P2-A: live poll restoring same card must keep failure error visible')
    assert.equal(hook.errorSeq, 1)

    flushSync(() => r.unmount())
    c.parentNode?.removeChild(c)
  }

  // 7d (R3 P2-B): SessionCard useGit superseded by concurrent same-key /git commit MUST read winning cache
  // (never stay stuck in loading with git === null and 0 PR queries!), while clear() still discards stale data.
  {
    const sessionCardSrc = readSrc('src/terminal/sessionCard.tsx')
    const startIdx = sessionCardSrc.indexOf('function useGit(')
    const endIdx = sessionCardSrc.indexOf('function usePaneInspect(')
    assert.ok(startIdx > 0 && endIdx > startIdx, 'must locate useGit in sessionCard.tsx')
    const useGitSrc = sessionCardSrc.slice(startIdx, endIdx)

    let gitDeferred = []
    let prCalls = []
    let worktreeRecords = []
    globalThis.__STEP5_R3_GIT__ = {
      api: (method, url) => {
        if (url.includes('/git/pr')) {
          prCalls.push(url)
          return Promise.resolve({ number: 42, title: 'PR 42', url: 'https://example/42', state: 'OPEN' })
        }
        return new Promise((resolve, reject) => {
          gitDeferred.push({ url, resolve, reject })
        })
      },
      ApiError: class FakeApiError extends Error {
        constructor(code, msg) { super(msg); this.code = code }
      },
      authGen: () => 1,
      recordGitInfoWorktree: (h, g) => worktreeRecords.push({ h, g }),
    }
    const apiStubUrl = transpileToDataUrl(`
      export const api = (...args) => globalThis.__STEP5_R3_GIT__.api(...args)
      export const ApiError = globalThis.__STEP5_R3_GIT__.ApiError
      export const authGen = () => globalThis.__STEP5_R3_GIT__.authGen()
      export const onAuthChange = () => () => {}
    `)
    const swrGitUrl = transpileFile('src/terminal/swrCache.ts', { '../api': apiStubUrl })
    const useGitModUrl = transpileToDataUrl(`
      import { useEffect, useState } from '${reactStubUrl}'
      import { api, ApiError, authGen } from '${apiStubUrl}'
      import { formatSwrKey, GIT_SWR_FRESH_MS, gitSwrCache } from '${swrGitUrl}'
      const t = (k) => k
      const recordGitInfoWorktree = (h, g) => globalThis.__STEP5_R3_GIT__.recordGitInfoWorktree(h, g)
      ${useGitSrc}
      export { useGit }
    `)
    const { useGit } = await import(useGitModUrl)
    const { gitSwrCache, formatSwrKey } = await import(swrGitUrl)

    let latest = null
    function GitHarness({ sid, pane, gen }) {
      latest = useGit(sid, pane, 1, { pid: 10, start: 100, agentSession: 'sess-g', gen })
      return React.createElement('div', null, latest.git?.branch ?? 'loading')
    }
    const c = dom.document.createElement('div')
    dom.document.body.appendChild(c)
    const r = createRoot(c)

    // 1. SessionCard starts request A on cache miss
    flushSync(() => r.render(React.createElement(GitHarness, { sid: 's-git', pane: '%1', gen: 1 })))
    assert.equal(gitDeferred.length, 1)
    assert.equal(latest.git, null)

    // 2. Concurrent StatusBar starts request B for exact same swrKey and commits FIRST!
    const key = formatSwrKey({ accountGen: 1, sessionId: 's-git', pane: '%1', pid: 10, start: 100, agentSession: 'sess-g', gen: 1 })
    const statusBarTok = gitSwrCache.beginRequest(key)
    const winningGit = { repo: true, root: '/repo', branch: 'dev', upstream: 'origin/dev', ahead: 1, behind: 0 }
    assert.equal(gitSwrCache.commit(statusBarTok, winningGit, Date.now(), 'dev'), true)

    // 3. SessionCard's earlier request A resolves AFTER B -> commit() returns false -> MUST adopt winning cache + fetchPR!
    gitDeferred[0].resolve({ repo: true, root: '/repo', branch: 'old-branch', upstream: 'origin/old', ahead: 0, behind: 0 })
    await new Promise((res) => setTimeout(res, 15))
    assert.equal(latest.git?.branch, 'dev', 'R3 P2-B: SessionCard must adopt winning cached git instead of staying null')
    assert.equal(prCalls.length, 1, 'R3 P2-B: SessionCard must query PR using winning branch')
    assert.match(prCalls[0], /branch=dev/)
    assert.equal(worktreeRecords.length, 1)

    // 4. Explicit clear() invalidation while request is in flight still discards late response (no stale revival)
    gitSwrCache.clear()
    flushSync(() => r.render(React.createElement(GitHarness, { sid: 's-git', pane: '%1', gen: 2 })))
    assert.equal(gitDeferred.length, 2)
    gitSwrCache.clear()
    gitDeferred[1].resolve({ repo: true, root: '/repo', branch: 'stale-after-clear' })
    await new Promise((res) => setTimeout(res, 15))
    assert.equal(latest.git, null, 'R3 P2-B: after explicit cache clear, late response must still be discarded')

    flushSync(() => r.unmount())
    c.parentNode?.removeChild(c)
  }

  // 7e (R3 P2-C): When lastCommittedSeq exceeds cap * 4 (128+ distinct keys via commit or write),
  // globalGen bumps so earlier in-flight tokens NEVER regain commit eligibility!
  {
    const apiStubUrl = transpileToDataUrl(`export const authGen = () => 1; export const onAuthChange = () => () => {}`)
    const swrMod = await import(transpileFile('src/terminal/swrCache.ts', { '../api': apiStubUrl }))
    const cache = swrMod.createBoundedSwrCache(32)

    const oldTok = cache.beginRequest('target-k')
    const newTok = cache.beginRequest('target-k')
    assert.equal(cache.commit(newTok, 'newer', 1000), true)

    // Commit 130 other distinct keys (> cap * 4 = 128), while keeping target-k hot via reads
    for (let i = 0; i < 130; i++) {
      const tk = cache.beginRequest(`other-${i}`)
      assert.equal(cache.commit(tk, `val-${i}`, 1000 + i), true)
      cache.read('target-k', 1000 + i)
    }
    assert.equal(
      cache.commit(oldTok, 'stale-old', 2000),
      false,
      'R3 P2-C: old token must stay rejected even after > cap*4 other keys commit',
    )

    // Same guarantee when write() pushes lastCommittedSeq past cap * 4
    const oldTok2 = cache.beginRequest('target-k2')
    cache.write('target-k2', 'v-new', 3000)
    for (let i = 0; i < 130; i++) {
      cache.write(`w-other-${i}`, `wv-${i}`, 3000 + i)
    }
    assert.equal(
      cache.commit(oldTok2, 'stale-after-write', 4000),
      false,
      'R3 P2-C: old token must stay rejected even after > cap*4 write() calls trim auxiliary maps',
    )
  }

  console.log('7/7 Review R3 regressions (P1-1, P1-2, P2-A, P2-B, P2-C): passed')
}

console.log('test-perf-step5: all checks passed')
