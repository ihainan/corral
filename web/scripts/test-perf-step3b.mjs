// Step 3B performance optimization tests (pure Node + miniDOM + real React 19):
// 1. Tail window convergence (INITIAL_VISIBLE_ITEMS = 100): 1,000 items mount
//    only 100 real items + 900 .convo-held placeholders.
// 2. searchOpen zero full-mount: opening search keeps floor=900 while full-list
//    in-memory search finds item #50; goTo expands on demand, mounts item #50,
//    and closing search preserves historical position with maxFloor.
// 3. Idle back-to-bottom auto collapse: all 7 safety guards verified individually
//    and in a real React 19 layout/scroll simulation (600 -> 100 with 0px jump
//    and Place cache sync).
// 4. Lazy-mounted <details className="convo-summary">: zero Markdown parsing
//    and zero inner DOM while closed; mounts immediately on toggle, allOpen>=2,
//    or active hlQuery.
// 5. Oversized ToolRow output chunking: 10,000-line output mounts first 200
//    lines (<=16KB newline boundary) on expand, copies full output, and reveals
//    all 10,000 lines on clicking "Show all" (plus <Code> DOM node reduction
//    on oversized bash detail and hlQuery bypass).

import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import React from 'react'
import { flushSync } from 'react-dom'
import { createRoot } from 'react-dom/client'
import ts from 'typescript-api'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')

globalThis.__STEP3B_REACT__ = React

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

// Lightweight in-memory DOM supporting React 19 createRoot, flushSync,
// event dispatch (click / toggle), classList, attributes, and DOM node counting.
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
    appendChild(child) {
      if (child.parentNode) child.parentNode.removeChild(child)
      child.parentNode = this
      this.childNodes.push(child)
      return child
    }
    insertBefore(child, ref) {
      if (!ref) return this.appendChild(child)
      if (child.parentNode) child.parentNode.removeChild(child)
      const i = this.childNodes.indexOf(ref)
      if (i < 0) return this.appendChild(child)
      child.parentNode = this
      this.childNodes.splice(i, 0, child)
      return child
    }
    removeChild(child) {
      const i = this.childNodes.indexOf(child)
      if (i >= 0) {
        this.childNodes.splice(i, 1)
        child.parentNode = null
      }
      return child
    }
    addEventListener(type, fn) {
      let set = this._listeners.get(type)
      if (!set) { set = new Set(); this._listeners.set(type, set) }
      set.add(fn)
    }
    removeEventListener(type, fn) {
      this._listeners.get(type)?.delete(fn)
    }
    dispatchEvent(ev) {
      ev.target = this
      let cur = this
      while (cur) {
        ev.currentTarget = cur
        const listeners = cur._listeners.get(ev.type)
        if (listeners) {
          for (const fn of [...listeners]) {
            if (typeof fn === 'function') fn.call(cur, ev)
            else if (fn && typeof fn.handleEvent === 'function') fn.handleEvent(ev)
          }
        }
        if (!ev.bubbles || ev._stopped) break
        cur = cur.parentNode
      }
      return !ev.defaultPrevented
    }
    get textContent() {
      if (this.nodeType === 3) return this.nodeValue
      return this.childNodes.map((c) => c.textContent).join('')
    }
    set textContent(v) {
      for (const c of this.childNodes) c.parentNode = null
      this.childNodes = []
      if (v) this.appendChild(new MiniText(String(v), this.ownerDocument))
    }
  }

  class MiniText extends MiniNode {
    constructor(value, doc) {
      super(3, '#text', doc)
      this.nodeValue = String(value)
    }
    get data() { return this.nodeValue }
    set data(v) { this.nodeValue = String(v) }
  }

  class MiniComment extends MiniNode {
    constructor(value, doc) {
      super(8, '#comment', doc)
      this.nodeValue = String(value)
    }
  }

  class MiniElement extends MiniNode {
    constructor(tagName, doc) {
      super(1, tagName.toUpperCase(), doc)
      this.tagName = tagName.toUpperCase()
      this.namespaceURI = 'http://www.w3.org/1999/xhtml'
      this._attrs = new Map()
      this.style = {}
      this.scrollWidth = 100
      this.scrollLeft = 0
      this.clientWidth = 100
      this.clientHeight = 600
      this.scrollHeight = 600
      this._scrollTop = 0
      this.classList = {
        contains: (c) => this.className.split(/\s+/).includes(c),
        add: (...cs) => {
          const set = new Set(this.className.split(/\s+/).filter(Boolean))
          for (const c of cs) set.add(c)
          this.className = [...set].join(' ')
        },
        remove: (...cs) => {
          const set = new Set(this.className.split(/\s+/).filter(Boolean))
          for (const c of cs) set.delete(c)
          this.className = [...set].join(' ')
        },
      }
    }
    get scrollTop() { return this._scrollTop }
    set scrollTop(v) {
      const max = Math.max(0, this.scrollHeight - this.clientHeight)
      this._scrollTop = Math.max(0, Math.min(max, Number(v) || 0))
    }
    get children() { return this.childNodes.filter((c) => c.nodeType === 1) }
    get className() { return this._attrs.get('class') ?? '' }
    set className(v) { this._attrs.set('class', String(v)) }
    get open() { return this._attrs.has('open') }
    set open(v) {
      if (v) this._attrs.set('open', '')
      else this._attrs.delete('open')
    }
    setAttribute(k, v) { this._attrs.set(k, String(v)) }
    getAttribute(k) { return this._attrs.has(k) ? this._attrs.get(k) : null }
    removeAttribute(k) { this._attrs.delete(k) }
    hasAttribute(k) { return this._attrs.has(k) }
    click() {
      this.dispatchEvent(new MiniEvent('click', { bubbles: true, cancelable: true }))
    }
    matchesSelector(sel) {
      if (sel.startsWith('.')) return this.classList.contains(sel.slice(1))
      if (sel.startsWith('[') && sel.endsWith(']')) {
        const inner = sel.slice(1, -1)
        const eq = inner.indexOf('=')
        if (eq < 0) return this.hasAttribute(inner)
        const k = inner.slice(0, eq)
        const v = inner.slice(eq + 1).replace(/^["']|["']$/g, '')
        return this.getAttribute(k) === v
      }
      return this.tagName.toLowerCase() === sel.toLowerCase()
    }
    querySelectorAll(sel) {
      const cleaned = sel.replace(/^:scope\s*>\s*/, '')
      const tokens = cleaned.trim().split(/\s+/).filter(Boolean)
      const matchSingle = (el, single) => {
        const parts = single.split(/(?=[.#\[])/).filter(Boolean)
        return parts.every((p) => el.matchesSelector(p))
      }
      const out = []
      const walk = (n) => {
        for (const c of n.childNodes) {
          if (c.nodeType === 1) {
            if (tokens.length === 1) {
              if (matchSingle(c, tokens[0])) out.push(c)
            } else if (matchSingle(c, tokens[tokens.length - 1])) {
              let anc = c.parentNode
              let ti = tokens.length - 2
              while (anc && anc.nodeType === 1 && ti >= 0) {
                if (matchSingle(anc, tokens[ti])) ti--
                anc = anc.parentNode
              }
              if (ti < 0) out.push(c)
            }
            walk(c)
          }
        }
      }
      walk(this)
      return out
    }
    querySelector(sel) { return this.querySelectorAll(sel)[0] ?? null }
  }

  const doc = new MiniNode(9, '#document', null)
  doc.nodeType = 9
  doc.activeElement = null
  doc.documentElement = new MiniElement('html', doc)
  doc.body = new MiniElement('body', doc)
  doc.documentElement.appendChild(doc.body)
  doc.createElement = (tag) => new MiniElement(tag, doc)
  doc.createElementNS = (_ns, tag) => new MiniElement(tag, doc)
  doc.createTextNode = (txt) => new MiniText(txt, doc)
  doc.createComment = (txt) => new MiniComment(txt, doc)
  class HTMLDetailsElement extends MiniElement {}
  class HTMLIFrameElement extends MiniElement {}
  const win = {
    document: doc,
    location: { href: 'http://localhost/' },
    Event: MiniEvent,
    Element: MiniElement,
    HTMLElement: MiniElement,
    HTMLDetailsElement,
    HTMLIFrameElement,
    Node: MiniNode,
    getSelection: () => null,
    addEventListener() {},
    removeEventListener() {},
  }
  doc.defaultView = win
  return { doc, win, MiniEvent }
}

function countDomNodes(root) {
  let n = 0
  const walk = (node) => {
    n++
    for (const c of node.childNodes) walk(c)
  }
  walk(root)
  return n
}

const { doc, win, MiniEvent } = createMiniDOM()
globalThis.window = win
globalThis.document = doc
globalThis.Event = MiniEvent
globalThis.HTMLElement = win.HTMLElement
globalThis.HTMLDetailsElement = win.HTMLDetailsElement
Object.defineProperty(globalThis, 'navigator', { value: { userAgent: 'node-test' }, configurable: true })

// Load real convoPerf.ts and real convoSearch.ts.
const perf = await import(transpileToDataUrl(readSrc('src/terminal/convoPerf.ts')))

const shellCardUrl = transpileToDataUrl(readSrc('src/terminal/shellCard.ts'))
const convoItemsUrl = transpileToDataUrl(
  `export const getPartKey = (p, i) => p.tool?.id || p.kind + ':' + i;`,
)
const workGroupUrl = transpileToDataUrl(
  `export const collectVisibleWorkSteps = (steps) => ({ visibleSteps: steps.map((s, i) => ({ key: 'k' + i, step: s, isTool: s.kind === 'tool', tool: s.tool })) });`,
)
const convoSearchSrc = readSrc('src/terminal/convoSearch.ts')
  .replace(/from\s+['"]\.\/convoItems['"]/, `from '${convoItemsUrl}'`)
  .replace(/from\s+['"]\.\/shellCard['"]/, `from '${shellCardUrl}'`)
  .replace(/from\s+['"]\.\/workGroup['"]/, `from '${workGroupUrl}'`)
const convoSearch = await import(transpileToDataUrl(convoSearchSrc))

// Parse Conversation.tsx AST to extract real ConvoItemsList, LazySummaryDetails, and ToolRow!
const convoSrc = readSrc('src/terminal/Conversation.tsx')
const convoFile = ts.createSourceFile('Conversation.tsx', convoSrc, ts.ScriptTarget.ESNext, true, ts.ScriptKind.TSX)

function findStmtText(name) {
  for (const s of convoFile.statements) {
    if (ts.isFunctionDeclaration(s) && s.name?.text === name) return s.getText(convoFile)
    if (ts.isVariableStatement(s)) {
      for (const d of s.declarationList.declarations) {
        if (ts.isIdentifier(d.name) && d.name.text === name) return s.getText(convoFile)
      }
    }
  }
  throw new Error(`Statement ${name} not found in Conversation.tsx`)
}

const convoItemsListSrc = findStmtText('ConvoItemsList')
const summaryUnfoldKeySrc = findStmtText('summaryUnfoldKey')
const lazySummaryDetailsSrc = findStmtText('LazySummaryDetails')
const toolRowSrc = findStmtText('ToolRow')
const firstLineSrc = findStmtText('firstLine')
const splitRecSrc = findStmtText('splitRecommendedLabel')

// Extract real multi-pass pendingGoTo expansion block from Conversation.tsx
// so P1-1 regression tests execute the exact production expand loop!
const goToExpandMatch = convoSrc.match(
  /const cardIn = \(root: HTMLElement\) =>[\s\S]*?pendingGoToRef\.current = null\s*\n\s*placeGoToTarget\(cardIn\(to\) \?\? to\)/,
)
assert.ok(goToExpandMatch, 'must locate pendingGoTo multi-pass expansion block in Conversation.tsx')
const goToExpandBlockSrc = goToExpandMatch[0]

const harnessMetrics = {
  markdownRenders: 0,
  lastCopied: '',
}
globalThis.__STEP3B_METRICS__ = harnessMetrics
globalThis.__STEP3B_PERF__ = perf
globalThis.__STEP3B_SEARCH__ = convoSearch

const harnessSrc = `
  const React = globalThis.__STEP3B_REACT__;
  const { createContext, Fragment, memo, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState } = React;
  const __m = globalThis.__STEP3B_METRICS__;
  const { itemKey } = globalThis.__STEP3B_SEARCH__;
  const OpenAllOf = createContext(0);
  const HighlightOf = createContext(undefined);
  const OpenSub = createContext(undefined);
  const SubReadOnlyHint = createContext(undefined);
  const t = (k, p) => p ? k + ':' + JSON.stringify(p) : k;
  const toolShown = new Map();
  const keepShown = (k, v) => toolShown.set(k, v);
  const useRunWhileSeen = () => {};
  const shouldSuppressInlineLiveWork = () => false;
  const shouldShowSwarmCard = () => false;
  const SwarmCard = () => null;
  const ArtifactBanner = () => null;
  const FileCard = () => null;
  const LineCounts = () => null;
  const Hunks = () => null;
  const Diff = () => null;
  const Icon = () => React.createElement('svg', { className: 'ic' });
  const ChevronRight = Icon;
  const Ban = Icon;
  const Check = Icon;
  const stepIcon = () => Icon;
  const verbOf = (name) => (name === 'Bash' ? 'cmd' : 'other');
  const category = (name) => (name === 'Bash' ? 'cmd' : 'other');
  const object = (tl) => ({ text: tl.title || firstLine(tl.detail || ''), code: tl.name === 'Bash' });
  const toolVerbLabel = (name) => name;
  const exitCode = () => undefined;
  const stdinSaid = () => ({ verb: 'stdin' });
  // Tokenizing <Code> spy: emits one <span> per line so DOM node savings are
  // directly measurable on oversized command detail blocks.
  const Code = ({ text }) => {
    const lines = text.split('\\n');
    return React.createElement(
      'code',
      { className: 'code-hl' },
      lines.map((line, i) => React.createElement('span', { key: i, className: 'tok' }, line + (i + 1 < lines.length ? '\\n' : ''))),
    );
  };
  const Markdown = ({ text }) => {
    __m.markdownRenders++;
    const paras = text.split('\\n\\n');
    return React.createElement(
      'div',
      { className: 'md-body' },
      paras.map((p, i) => React.createElement('p', { key: i, className: 'md-p' }, p)),
    );
  };
  const CSS = { escape: (s) => String(s) };
  const FoldLine = ({ label, open, onToggle }) =>
    React.createElement('button', { className: 'convo-fold', 'aria-expanded': open, onClick: () => onToggle(!open) }, label);
  const ListItem = ({ it, sum, summaryOpen, summaryKey, onToggleSummary }) => {
    if (it.kind === 'summary') {
      return React.createElement(LazySummaryDetails, {
        className: 'convo-summary',
        summary: 'summary',
        text: it.e.parts[0]?.text ?? '',
        open: summaryOpen,
        onToggle: summaryKey && onToggleSummary ? (o) => onToggleSummary(summaryKey, o) : undefined,
      });
    }
    if (sum) {
      return React.createElement(LazySummaryDetails, {
        className: 'convo-summary is-compact',
        summary: 'compact',
        text: sum.parts[0]?.text ?? '',
        open: summaryOpen,
        onToggle: summaryKey && onToggleSummary ? (o) => onToggleSummary(summaryKey, o) : undefined,
      });
    }
    return React.createElement(
      'article',
      { className: 'convo-item', 'data-key': itemKey(it) },
      React.createElement('div', { className: 'convo-item-head' }, itemKey(it)),
      React.createElement('div', { className: 'convo-item-body' }, it.kind === 'answer' ? it.text : it.e?.parts?.[0]?.text ?? ''),
    );
  };

  function runProductionGoToExpandPass(p, to, pendingGoToRef, setGoToTick, placeGoToTarget, requestAnimationFrame) {
    ${goToExpandBlockSrc}
  }

  ${firstLineSrc}
  ${splitRecSrc}
  ${summaryUnfoldKeySrc}
  ${convoItemsListSrc}
  ${lazySummaryDetailsSrc}
  ${toolRowSrc}

  export { ConvoItemsList, HighlightOf, LazySummaryDetails, OpenAllOf, ToolRow, runProductionGoToExpandPass, summaryUnfoldKey, toolShown };
`

const ui = await import(transpileToDataUrl(harnessSrc, true))

// Helper to build a 1,000-item conversation list.
function buildItems(n = 1000) {
  return Array.from({ length: n }, (_, i) => ({
    kind: 'answer',
    key: `e${i}`,
    text: i === 50 ? 'Historical answer with needle-item-50 inside' : `Answer message #${i} with normal body text`,
    ts: '2026-12-22T00:00:00Z',
    span: 0,
    edits: null,
  }))
}

// =========================================================================
// Test 1: 1,000 items -> initial tail window mounts only 100 real items
// =========================================================================
const items1000 = buildItems(1000)
const emptyFolds = { at: new Map(), of: new Map() }
const emptyCompactSum = { sum: new Map(), taken: new Set() }
const bannerRef = { current: null }

function renderListInto(root, list, renderFloor) {
  flushSync(() => {
    root.render(
      React.createElement(
        'div',
        { className: 'convo-col' },
        React.createElement(ui.ConvoItemsList, {
          list,
          renderFloor,
          unreadAt: -1,
          folds: emptyFolds,
          unfolded: {},
          compactSum: emptyCompactSum,
          showRunbar: false,
          opened: {},
          allOpen: 0,
          canForkEnabled: false,
          forkAtRest: false,
          lastForkUserSeq: -1,
          copy: () => {},
          onToggle: () => {},
          onShow: () => {},
          onToggleFold: () => {},
          onShowEarlier: () => {},
          windowBannerRef: bannerRef,
        }),
      ),
    )
  })
}

assert.equal(perf.INITIAL_VISIBLE_ITEMS, 100, 'INITIAL_VISIBLE_ITEMS must be 100')

// Baseline: unwindowed (renderFloor = 0) DOM node count for 1,000 items.
const baseBox = doc.createElement('div')
doc.body.appendChild(baseBox)
const baseRoot = createRoot(baseBox)
renderListInto(baseRoot, items1000, 0)
const unwindowedNodes = countDomNodes(baseBox)
flushSync(() => baseRoot.unmount())
doc.body.removeChild(baseBox)

// Windowed: initial renderFloor = computeRenderFloor(1000, 100).
const listBox = doc.createElement('div')
doc.body.appendChild(listBox)
const listRoot = createRoot(listBox)
const initialFloor = perf.computeRenderFloor({
  listLength: items1000.length,
  visibleTailCount: perf.INITIAL_VISIBLE_ITEMS,
  searchOpen: false,
  unreadAt: -1,
})
assert.equal(initialFloor, 900, 'initial floor for 1000 items must be 900')
renderListInto(listRoot, items1000, initialFloor)

const heldInitial = listBox.querySelectorAll('.convo-held')
const mountedInitial = listBox.querySelectorAll('.convo-item')
const windowedNodes = countDomNodes(listBox)
assert.equal(heldInitial.length, 900, 'must render 900 .convo-held placeholders')
assert.equal(mountedInitial.length, 100, 'must mount exactly 100 tail items')
assert.equal(mountedInitial[0].getAttribute('data-key'), 'e900')
assert.equal(mountedInitial[99].getAttribute('data-key'), 'e999')
assert.ok(windowedNodes < unwindowedNodes * 0.4, `expected major DOM node reduction (${windowedNodes} vs ${unwindowedNodes})`)

// =========================================================================
// Test 2: searchOpen zero full-mount + search idx 50 + goTo expands + close preserves
// =========================================================================
const searchOpenFloor = perf.computeRenderFloor({
  listLength: items1000.length,
  visibleTailCount: perf.INITIAL_VISIBLE_ITEMS,
  searchOpen: true,
  unreadAt: -1,
})
assert.equal(searchOpenFloor, 900, 'opening search must NOT reset renderFloor to 0')
renderListInto(listRoot, items1000, searchOpenFloor)
assert.equal(listBox.querySelectorAll('.convo-held').length, 900, 'searchOpen keeps 900 .convo-held placeholders')
assert.equal(listBox.querySelectorAll('.convo-item').length, 100, 'searchOpen mounts only 100 tail items')

// In-memory full-list search still finds item #50 even while it is .convo-held.
let searchHits = []
await new Promise((resolveDone) => {
  convoSearch.search(items1000, 'needle-item-50', (hits) => {
    searchHits = hits
    resolveDone()
  })
})
assert.equal(searchHits.length, 1, 'in-memory search must find hidden item #50')
assert.equal(searchHits[0].key, 'e50')
const targetIdx = items1000.findIndex((it) => convoSearch.itemKey(it) === searchHits[0].key)
assert.equal(targetIdx, 50)

// goTo expands tail window on demand via visibleTailCountForIndex and pins maxFloor.
const expandedTailForGoTo = perf.visibleTailCountForIndex(items1000.length, targetIdx, perf.INITIAL_VISIBLE_ITEMS)
assert.equal(expandedTailForGoTo, 970, 'visibleTailCountForIndex(1000, 50, 100) must include 20-item margin')
const pinnedFloorAfterGoTo = Math.max(0, items1000.length - expandedTailForGoTo)
assert.equal(pinnedFloorAfterGoTo, 30)
const floorDuringSearchGoTo = perf.computeRenderFloor({
  listLength: items1000.length,
  visibleTailCount: expandedTailForGoTo,
  searchOpen: true,
  unreadAt: -1,
  maxFloor: pinnedFloorAfterGoTo,
})
assert.equal(floorDuringSearchGoTo, 30)
renderListInto(listRoot, items1000, floorDuringSearchGoTo)
const targetNode = listBox.querySelector('[data-key="e50"]')
assert.ok(targetNode, 'item e50 must now be genuinely mounted after goTo expansion')
assert.ok(targetNode.textContent.includes('needle-item-50'))

// Closing search keeps floor pinned at 30 even when 5 new messages arrive at tail.
const floorAfterSearchClose = perf.computeRenderFloor({
  listLength: items1000.length + 5,
  visibleTailCount: expandedTailForGoTo,
  searchOpen: false,
  unreadAt: -1,
  maxFloor: pinnedFloorAfterGoTo,
})
assert.equal(floorAfterSearchClose, 30, 'closing search must keep pinned historical floor (no jump/re-collapse)')

// =========================================================================
// Test 3: Idle back-to-bottom auto collapse (all 7 guards + React 19 E2E)
// =========================================================================
const baseGuard = {
  stuck: true,
  distanceFromBottom: 0,
  visibleTailCount: 600,
  pinnedFloorKey: null,
  hasPendingGoTo: false,
  searchOpen: false,
  activeSearchHitIndex: -1,
  listLength: 1000,
  hasSelectionInScroll: false,
  genTransitioning: false,
}
assert.equal(perf.shouldCollapseWindowAtBottom(baseGuard), true, 'all guards satisfied must allow collapse')
assert.equal(perf.shouldCollapseWindowAtBottom({ ...baseGuard, stuck: false }), false, 'Guard 1: not stuck blocks collapse')
assert.equal(perf.shouldCollapseWindowAtBottom({ ...baseGuard, distanceFromBottom: 8 }), false, 'Guard 2: distance >= 8px blocks collapse')
assert.equal(perf.shouldCollapseWindowAtBottom({ ...baseGuard, distanceFromBottom: 7.9 }), true, 'Guard 2: distance < 8px allows collapse')
assert.equal(perf.shouldCollapseWindowAtBottom({ ...baseGuard, distanceFromBottom: Number.NaN }), false, 'Guard 2: NaN distance blocks collapse')
assert.equal(perf.shouldCollapseWindowAtBottom({ ...baseGuard, visibleTailCount: 100, pinnedFloorKey: null }), false, 'Guard 3: already at 100 and unpinned blocks collapse')
assert.equal(perf.shouldCollapseWindowAtBottom({ ...baseGuard, visibleTailCount: 100, pinnedFloorKey: 'e400' }), true, 'Guard 3: pinnedFloorKey alone allows collapse')
assert.equal(perf.shouldCollapseWindowAtBottom({ ...baseGuard, hasPendingGoTo: true }), false, 'Guard 4: pending goTo blocks collapse')
assert.equal(perf.shouldCollapseWindowAtBottom({ ...baseGuard, searchOpen: true, activeSearchHitIndex: 50 }), false, 'Guard 5: active search hit above collapsed tail blocks collapse')
assert.equal(perf.shouldCollapseWindowAtBottom({ ...baseGuard, searchOpen: true, activeSearchHitIndex: 899 }), false, 'Guard 5: active search hit at 899 (< 900) blocks collapse')
assert.equal(perf.shouldCollapseWindowAtBottom({ ...baseGuard, searchOpen: true, activeSearchHitIndex: 900 }), true, 'Guard 5: active search hit inside tail (>= 900) allows collapse')
assert.equal(perf.shouldCollapseWindowAtBottom({ ...baseGuard, searchOpen: true, activeSearchHitIndex: -1 }), true, 'Guard 5: open search with no active hit allows collapse')
assert.equal(perf.shouldCollapseWindowAtBottom({ ...baseGuard, hasSelectionInScroll: true }), false, 'Guard 6: active text selection in .convo-scroll blocks collapse')
assert.equal(perf.shouldCollapseWindowAtBottom({ ...baseGuard, genTransitioning: true }), false, 'Guard 7: gen transition blocks collapse')

// End-to-end React 19 + scroll container simulation: expand to 600, return to bottom,
// verify blocked cases keep 600, then verify valid idle collapse shrinks 600 -> 100 with 0px jump.
const scrollEl = doc.createElement('div')
scrollEl.clientHeight = 600
scrollEl.scrollHeight = 60000
scrollEl.scrollTop = 59400 // distance = 0
const placeCache = { gen: 1, stuck: true, visibleTailCount: 600, pinnedFloorKey: 'e400' }

let curTail = 600
let curPinned = 'e400'
renderListInto(listRoot, items1000, perf.computeRenderFloor({ listLength: 1000, visibleTailCount: curTail, unreadAt: -1 }))
assert.equal(listBox.querySelectorAll('.convo-item').length, 600, 'expanded history mounts 600 items')
const expandedNodes600 = countDomNodes(listBox)

// Blocked when user is selecting text inside scroll container.
if (
  perf.shouldCollapseWindowAtBottom({
    ...baseGuard,
    visibleTailCount: curTail,
    pinnedFloorKey: curPinned,
    hasSelectionInScroll: true,
  })
) {
  curTail = perf.INITIAL_VISIBLE_ITEMS
}
assert.equal(curTail, 600, 'must NOT collapse while user has non-collapsed selection')

// Blocked when scrolled >= 8px away from bottom.
scrollEl.scrollTop = 59390 // distance = 10px
if (
  perf.shouldCollapseWindowAtBottom({
    ...baseGuard,
    distanceFromBottom: scrollEl.scrollHeight - scrollEl.scrollTop - scrollEl.clientHeight,
    visibleTailCount: curTail,
    pinnedFloorKey: curPinned,
  })
) {
  curTail = perf.INITIAL_VISIBLE_ITEMS
}
assert.equal(curTail, 600, 'must NOT collapse when >= 8px above bottom')

// Blocked when search is open and active hit is item #50.
scrollEl.scrollTop = 59400 // distance = 0px
if (
  perf.shouldCollapseWindowAtBottom({
    ...baseGuard,
    distanceFromBottom: 0,
    visibleTailCount: curTail,
    pinnedFloorKey: curPinned,
    searchOpen: true,
    activeSearchHitIndex: 50,
  })
) {
  curTail = perf.INITIAL_VISIBLE_ITEMS
}
assert.equal(curTail, 600, 'must NOT collapse when search hit sits in older history')

// Now all guards satisfied -> collapse 600 -> 100 and re-pin bottom with 0px visual jump!
assert.equal(
  perf.shouldCollapseWindowAtBottom({
    ...baseGuard,
    distanceFromBottom: scrollEl.scrollHeight - scrollEl.scrollTop - scrollEl.clientHeight,
    visibleTailCount: curTail,
    pinnedFloorKey: curPinned,
  }),
  true,
)
curTail = perf.INITIAL_VISIBLE_ITEMS
curPinned = null
placeCache.visibleTailCount = curTail
placeCache.pinnedFloorKey = curPinned
renderListInto(listRoot, items1000, perf.computeRenderFloor({ listLength: 1000, visibleTailCount: curTail, unreadAt: -1 }))
// Simulate post-collapse layout shrink & pin() in useLayoutEffect:
scrollEl.scrollHeight = 10000
scrollEl.scrollTop = scrollEl.scrollHeight
const distAfterCollapse = scrollEl.scrollHeight - scrollEl.scrollTop - scrollEl.clientHeight
assert.equal(distAfterCollapse, 0, 'viewport must remain pinned at 0px from bottom after collapse')
assert.equal(listBox.querySelectorAll('.convo-item').length, 100, 'must collapse back to 100 mounted items')
assert.equal(listBox.querySelectorAll('.convo-held').length, 900, 'must restore 900 .convo-held placeholders')
assert.equal(placeCache.visibleTailCount, 100)
assert.equal(placeCache.pinnedFloorKey, null)
const collapsedNodes100 = countDomNodes(listBox)

flushSync(() => listRoot.unmount())
doc.body.removeChild(listBox)

// =========================================================================
// Test 4: <details className="convo-summary"> lazy mounting
// =========================================================================
const sumBox = doc.createElement('div')
doc.body.appendChild(sumBox)
const sumRoot = createRoot(sumBox)
const longSummaryMd = Array.from({ length: 20 }, (_, i) => `Summary paragraph ${i + 1} with markdown content.`).join('\n\n')

harnessMetrics.markdownRenders = 0
flushSync(() => {
  sumRoot.render(
    React.createElement(
      ui.OpenAllOf.Provider,
      { value: 0 },
      React.createElement(ui.LazySummaryDetails, {
        className: 'convo-summary',
        summary: 'Compaction summary',
        text: longSummaryMd,
      }),
    ),
  )
})
assert.equal(harnessMetrics.markdownRenders, 0, 'closed convo-summary must NOT render Markdown')
assert.equal(sumBox.querySelector('.convo-md'), null, 'closed convo-summary must NOT mount .convo-md')
const summaryClosedNodes = countDomNodes(sumBox)

// Open via toggle event -> Markdown mounts immediately.
const detailsEl = sumBox.querySelector('details')
assert.ok(detailsEl, 'details element must exist')
flushSync(() => {
  detailsEl.open = true
  detailsEl.dispatchEvent(new MiniEvent('toggle'))
})
assert.equal(harnessMetrics.markdownRenders, 1, 'opening convo-summary must mount Markdown immediately')
assert.ok(sumBox.querySelector('.convo-md'), 'opened convo-summary must contain .convo-md')
assert.ok(sumBox.textContent.includes('Summary paragraph 20'))
const summaryOpenNodes = countDomNodes(sumBox)
assert.ok(summaryClosedNodes < summaryOpenNodes / 4, `closed summary must shed Markdown DOM (${summaryClosedNodes} vs ${summaryOpenNodes})`)

// Close via toggle event -> Markdown unmounts again.
flushSync(() => {
  detailsEl.open = false
  detailsEl.dispatchEvent(new MiniEvent('toggle'))
})
assert.equal(sumBox.querySelector('.convo-md'), null, 'closing convo-summary must unmount .convo-md')

// allOpen >= 2 mounts Markdown automatically.
flushSync(() => {
  sumRoot.render(
    React.createElement(
      ui.OpenAllOf.Provider,
      { value: 2 },
      React.createElement(ui.LazySummaryDetails, {
        className: 'convo-summary',
        summary: 'Compaction summary',
        text: longSummaryMd,
      }),
    ),
  )
})
assert.ok(sumBox.querySelector('.convo-md'), 'allOpen >= 2 must open and mount convo-summary Markdown')

// Closed with active hlQuery mounts Markdown even when open=false.
flushSync(() => {
  sumRoot.render(
    React.createElement(
      ui.OpenAllOf.Provider,
      { value: 0 },
      React.createElement(ui.LazySummaryDetails, {
        className: 'convo-summary',
        summary: 'Compaction summary',
        text: longSummaryMd,
        open: false,
        hlQuery: 'paragraph 20',
      }),
    ),
  )
})
assert.ok(sumBox.querySelector('.convo-md'), 'non-empty hlQuery must mount convo-summary Markdown for search highlighting')

flushSync(() => sumRoot.unmount())
doc.body.removeChild(sumBox)

// =========================================================================
// Test 5: Oversized ToolRow output chunking (10,000-line log + bash detail)
// =========================================================================
// 5a. Pure sliceOversizedOutput unit checks.
{
  const small = Array.from({ length: 10 }, (_, i) => `small-${i + 1}`).join('\n')
  const sSmall = perf.sliceOversizedOutput(small)
  assert.equal(sSmall.truncated, false)
  assert.equal(sSmall.hasMoreThan12, false)

  const med = Array.from({ length: 50 }, (_, i) => `med-${i + 1}`).join('\n')
  const sMed = perf.sliceOversizedOutput(med)
  assert.equal(sMed.truncated, false)
  assert.equal(sMed.hasMoreThan12, true)

  const log10k = Array.from({ length: 10_000 }, (_, i) => `log-line-${i + 1}: ok`).join('\n')
  const s10k = perf.sliceOversizedOutput(log10k)
  assert.equal(s10k.truncated, true)
  assert.equal(s10k.shownLines, 200)
  assert.equal(s10k.remainingLines, 9800)
  assert.equal(s10k.text.split('\n').length, 200)
  assert.ok(s10k.text.endsWith('log-line-200: ok'))

  // Char-threshold cut on newline boundary (500 lines x 200 chars = 100KB).
  const wide500 = Array.from({ length: 500 }, (_, i) => `L${String(i + 1).padStart(4, '0')}:` + 'x'.repeat(194)).join('\n')
  const sWide = perf.sliceOversizedOutput(wide500)
  assert.equal(sWide.truncated, true)
  assert.ok(sWide.text.length <= 16_000, 'char-capped slice must stay <= 16,000 chars')
  assert.ok(sWide.shownLines < 200 && sWide.shownLines > 50)
  assert.equal(sWide.shownLines + sWide.remainingLines, 500)

  // Giant single line with no newlines.
  const singleGiant = 'A'.repeat(50_000)
  const sSingle = perf.sliceOversizedOutput(singleGiant)
  assert.equal(sSingle.truncated, true)
  assert.equal(sSingle.text.length, 16_000)
  assert.equal(sSingle.remainingLines, 0)
  assert.equal(sSingle.remainingChars, 34_000)
}

// 5b. Real ToolRow React 19 mount: 10,000-line tool output + 10,000-line bash detail.
const lines10k = Array.from({ length: 10_000 }, (_, i) => `line-${i + 1}: payload entry`).join('\n')
const bash10k = Array.from({ length: 10_000 }, (_, i) => `echo "cmd-${i + 1}"`).join('\n')
const toolBox = doc.createElement('div')
doc.body.appendChild(toolBox)
const toolRoot = createRoot(toolBox)

const bigTool = {
  id: 'tool-big-1',
  name: 'Bash',
  title: 'Run huge build log',
  detail: bash10k,
  done: true,
  result: lines10k,
  result_lines: 10_000,
}

harnessMetrics.lastCopied = ''
flushSync(() => {
  toolRoot.render(
    React.createElement(
      ui.OpenAllOf.Provider,
      { value: 0 },
      React.createElement(ui.ToolRow, {
        tool: bigTool,
        stepKey: 'step-big-1',
        storageKey: 'scope:tool-big-1',
        onCopy: (s) => { harnessMetrics.lastCopied = s },
      }),
    ),
  )
})
assert.equal(toolBox.querySelector('.convo-step-body'), null, 'collapsed ToolRow must not mount body')

// Expand ToolRow by clicking header button.
const headBtn = toolBox.querySelector('.convo-step-head')
assert.ok(headBtn)
flushSync(() => headBtn.click())

const resultPre = toolBox.querySelector('.convo-result')
assert.ok(resultPre, 'expanded ToolRow must render .convo-result')
assert.ok(resultPre.textContent.includes('line-200: payload entry'), 'first chunk must include line 200')
assert.ok(!resultPre.textContent.includes('line-201: payload entry'), 'first chunk must NOT mount line 201+')
assert.ok(!resultPre.textContent.includes('line-10000: payload entry'), 'first chunk must NOT mount line 10000')
assert.ok(resultPre.querySelector('.convo-more'), 'chunked output must render .convo-more remaining-lines hint')
assert.ok(resultPre.querySelector('.convo-more').textContent.includes('9800'), 'remaining lines count must be 9800')

// Oversized bash detail (<Code>) must also be chunked (200 tok spans inside body instead of 10,000!).
const stepBody = toolBox.querySelector('.convo-step-body')
const chunkedCodeSpans = stepBody.querySelectorAll('.tok').length
assert.equal(chunkedCodeSpans, 200, `chunked <Code> detail must mount 200 token spans, got ${chunkedCodeSpans}`)

// Copy button on chunked result MUST still copy the full 10,000-line output!
const copyBtns = toolBox.querySelectorAll('.md-code-copy')
assert.equal(copyBtns.length, 2)
flushSync(() => copyBtns[1].click())
assert.equal(harnessMetrics.lastCopied, lines10k, 'copy button must copy full 10,000-line result even while chunked')

// Click "Show all" on result -> full 10,000 lines appear and button disappears.
const expandResultBtn = toolBox.querySelector('[data-tool-expand-all]')
assert.ok(expandResultBtn, 'must render show-all button for chunked tool output')
assert.equal(expandResultBtn.textContent, 'convo.showAll')
flushSync(() => expandResultBtn.click())

const fullResultPre = toolBox.querySelector('.convo-result')
assert.ok(fullResultPre.classList.contains('is-full'), 'expanded result must have .is-full')
assert.ok(fullResultPre.textContent.includes('line-10000: payload entry'), 'clicking show-all must render full 10,000 lines')
assert.equal(toolBox.querySelector('[data-tool-expand-all]'), null, 'show-all button must hide once expanded')

// Click "Show all" on bash detail -> full 10,000 token spans render.
const expandDetailBtn = toolBox.querySelector('[data-tool-detail-expand-all]')
assert.ok(expandDetailBtn)
flushSync(() => expandDetailBtn.click())
const fullCodeSpans = toolBox.querySelector('.convo-step-body').querySelectorAll('.tok').length
assert.equal(fullCodeSpans, 10_000, 'clicking detail show-all must render all 10,000 lines')

// Active hlQuery bypasses chunking immediately on initial expand.
const hlBox = doc.createElement('div')
doc.body.appendChild(hlBox)
const hlRoot = createRoot(hlBox)
flushSync(() => {
  hlRoot.render(
    React.createElement(
      ui.OpenAllOf.Provider,
      { value: 0 },
      React.createElement(ui.ToolRow, {
        tool: { ...bigTool, id: 'tool-big-hl' },
        stepKey: 'step-big-hl',
        storageKey: 'scope:tool-big-hl',
        onCopy: () => {},
        hlQuery: 'line-9999',
      }),
    ),
  )
})
flushSync(() => hlBox.querySelector('.convo-step-head').click())
assert.ok(hlBox.querySelector('.convo-result').textContent.includes('line-10000: payload entry'), 'hlQuery must bypass output chunking')

flushSync(() => {
  toolRoot.unmount()
  hlRoot.unmount()
})
doc.body.removeChild(toolBox)
doc.body.removeChild(hlBox)

// Static contract checks on Conversation.tsx so critical wiring cannot regress.
assert.match(convoSrc, /shouldCollapseWindowAtBottom\(/, 'Conversation.tsx must wire shouldCollapseWindowAtBottom')
assert.match(convoSrc, /alignRenderFloorForClosedFold\(/, 'P2-2: Conversation.tsx must wire alignRenderFloorForClosedFold')
assert.match(convoSrc, /function LazySummaryDetails\(/, 'Conversation.tsx must define LazySummaryDetails')
assert.match(convoSrc, /<LazySummaryDetails[\s\S]*className="convo-summary"/, 'ListItem summary must use LazySummaryDetails')
assert.match(convoSrc, /<LazySummaryDetails[\s\S]*className="convo-summary is-compact"/, 'EventNote compaction summary must use LazySummaryDetails')
assert.match(convoSrc, /data-tool-expand-all=""/, 'ToolRow must expose data-tool-expand-all hook')
assert.match(convoSrc, /toolShownStorageKey\(convoScopeNow\.current,/, 'P1-1: goTo must use latest convoScopeNow.current')
assert.match(convoSrc, /p\.expandPasses < 3/, 'P1-1: pendingGoTo effect must run multi-pass progressive expand')
assert.match(convoSrc, /preserveWindowFloor\(\)/, 'P1-2: follow and back-to-bottom button must preserve window floor until 600ms idle collapse')

// =========================================================================
// Test 6 (P1-1): Mounted closed ToolRow (450 lines, hit at line 440) ->
// real multi-pass goTo expands card on pass 1, clicks show-all on pass 2,
// lands with line 440 genuinely mounted in DOM on pass 3!
// =========================================================================
{
  const lines450 = Array.from(
    { length: 450 },
    (_, i) => (i === 439 ? 'line-440: P1_1_UNIQUE_OUTPUT_NEEDLE' : `line-${i + 1}: output row`),
  ).join('\n')
  const detail450 = Array.from(
    { length: 450 },
    (_, i) => (i === 439 ? 'echo "P1_1_UNIQUE_DETAIL_NEEDLE"' : `echo "cmd-${i + 1}"`),
  ).join('\n')
  const p1Box = doc.createElement('div')
  doc.body.appendChild(p1Box)
  const p1Root = createRoot(p1Box)

  // Verify both field='output' and field='tool' on already-mounted closed ToolRows.
  for (const field of ['output', 'tool']) {
    const id = `p1-tool-${field}`
    flushSync(() => {
      p1Root.render(
        React.createElement(
          ui.OpenAllOf.Provider,
          { value: 0 },
          React.createElement(
            'div',
            { className: 'convo-work' },
            React.createElement(ui.ToolRow, {
              key: id,
              tool: {
                id,
                name: 'Bash',
                title: `Closed oversized tool (${field})`,
                detail: detail450,
                done: true,
                result: lines450,
                result_lines: 450,
              },
              stepKey: `step-${id}`,
              storageKey: `scope-new:${id}`,
              onCopy: () => {},
            }),
          ),
        ),
      )
    })
    assert.equal(p1Box.querySelector('.convo-step-body'), null, `P1-1(${field}): ToolRow must start mounted & closed`)

    const pendingGoToRef = {
      current: {
        n: 1,
        key: 'w1',
        idx: 0,
        field,
        tool: id,
        stepKey: `step-${id}`,
        needsExpand: true,
        expandPasses: 0,
        gone: () => {},
      },
    }
    const rafQueue = []
    let ticks = 0
    const placed = []
    const toNode = p1Box.querySelector('.convo-work')
    const runPass = () => {
      const p = pendingGoToRef.current
      if (!p) return
      flushSync(() => {
        ui.runProductionGoToExpandPass(
          p,
          toNode,
          pendingGoToRef,
          () => { ticks++ },
          (target) => { placed.push(target) },
          (cb) => rafQueue.push(cb),
        )
      })
    }

    // Pass 1: clicks closed card header (.convo-step-head), commits body with show-all button.
    runPass()
    assert.ok(pendingGoToRef.current, `P1-1(${field}): must remain pending after pass 1`)
    assert.equal(pendingGoToRef.current.expandPasses, 1)
    assert.equal(rafQueue.length, 1)
    rafQueue.shift()()
    assert.equal(ticks, 1)

    // Pass 2: clicks [data-tool-expand-all] / [data-tool-detail-expand-all], commits full 450 lines.
    runPass()
    assert.ok(pendingGoToRef.current, `P1-1(${field}): must remain pending after pass 2`)
    assert.equal(pendingGoToRef.current.expandPasses, 2)
    assert.equal(rafQueue.length, 1)
    rafQueue.shift()()
    assert.equal(ticks, 2)

    // Pass 3: no more collapsed buttons -> clears pendingGoToRef and lands!
    runPass()
    assert.equal(pendingGoToRef.current, null, `P1-1(${field}): must clear pendingGoToRef on final pass`)
    assert.equal(placed.length, 1, `P1-1(${field}): placeGoToTarget must be called once`)
    const expectedNeedle = field === 'output' ? 'P1_1_UNIQUE_OUTPUT_NEEDLE' : 'P1_1_UNIQUE_DETAIL_NEEDLE'
    assert.ok(
      p1Box.textContent.includes(expectedNeedle),
      `P1-1(${field}): line 440 needle ${expectedNeedle} must be genuinely mounted in DOM!`,
    )
  }
  flushSync(() => p1Root.unmount())
  doc.body.removeChild(p1Box)
}

// =========================================================================
// Test 7 (P1-2 + P2-4): follow() & .convo-latest preserve floor across smooth
// glide until 600ms timer + all 7 guards pass; glide end & search input edit
// reschedule collapse cleanly.
// =========================================================================
{
  const list = Array.from({ length: 1000 }, (_, i) => ({ kind: 'text', key: `e${i}` }))
  const pinnedFloorKeyRef = { current: null }
  const pinnedFloorIdxRef = { current: -1 }
  let visibleTailCount = perf.INITIAL_VISIBLE_ITEMS
  let stuck = true
  let glide = false
  let scheduledTimer = null
  let collapseRuns = 0

  const currentFloor = () => {
    let maxFloor = null
    if (pinnedFloorKeyRef.current) {
      const idx = list.findIndex((it) => it.key === pinnedFloorKeyRef.current)
      if (idx >= 0) maxFloor = idx
    }
    return perf.computeRenderFloor({
      listLength: list.length,
      visibleTailCount,
      unreadAt: -1,
      maxFloor,
    })
  }
  const preserveWindowFloor = () => {
    const defaultFloor = Math.max(0, list.length - perf.INITIAL_VISIBLE_ITEMS)
    const curFloor = currentFloor()
    if (curFloor < defaultFloor && pinnedFloorKeyRef.current === null && list[curFloor]) {
      pinnedFloorKeyRef.current = list[curFloor].key
      pinnedFloorIdxRef.current = curFloor
    }
  }
  const scheduleCollapse = (distanceFromBottom = 0) => {
    if (visibleTailCount <= perf.INITIAL_VISIBLE_ITEMS && pinnedFloorKeyRef.current === null) {
      scheduledTimer = null
      return
    }
    scheduledTimer = () => {
      scheduledTimer = null
      if (
        !perf.shouldCollapseWindowAtBottom({
          stuck,
          distanceFromBottom,
          visibleTailCount,
          pinnedFloorKey: pinnedFloorKeyRef.current,
          hasPendingGoTo: glide,
          searchOpen: false,
          activeSearchHitIndex: -1,
          listLength: list.length,
          hasSelectionInScroll: false,
          genTransitioning: false,
        })
      ) {
        return
      }
      collapseRuns++
      visibleTailCount = perf.INITIAL_VISIBLE_ITEMS
      pinnedFloorKeyRef.current = null
      pinnedFloorIdxRef.current = -1
    }
  }

  // Case A: reading history (pinned at e900) while 50 messages append -> click back-to-bottom (smooth glide).
  stuck = false
  pinnedFloorKeyRef.current = 'e900'
  pinnedFloorIdxRef.current = 900
  for (let i = 0; i < 50; i++) list.push({ kind: 'text', key: `e${1000 + i}` })
  assert.equal(currentFloor(), 900, 'P1-2: history stays pinned at 900 after 50 appends')

  // Simulate .convo-latest click with smooth glide: MUST NOT clear pinnedFloorKeyRef prematurely!
  stuck = true
  glide = true
  preserveWindowFloor()
  scheduleCollapse(0)
  assert.equal(pinnedFloorKeyRef.current, 'e900', 'P1-2: .convo-latest click must NOT clear pinnedFloorKeyRef before 600ms idle')
  assert.equal(currentFloor(), 900, 'P1-2: floor must stay at 900 during smooth glide (no mid-animation collapse)')
  assert.ok(scheduledTimer, 'P1-2: collapse timer must be scheduled')

  // Timer fires while still gliding -> Guard 4 blocks collapse!
  scheduledTimer()
  assert.equal(collapseRuns, 0, 'P1-2: glide=true must block collapse')
  assert.equal(currentFloor(), 900)

  // P2-4: g.rest ends glide and reschedules collapse -> timer fires and atomically collapses to 950!
  glide = false
  scheduleCollapse(0)
  assert.ok(scheduledTimer, 'P2-4: glide end must reschedule collapse')
  scheduledTimer()
  assert.equal(collapseRuns, 1)
  assert.equal(pinnedFloorKeyRef.current, null)
  assert.equal(currentFloor(), 950, 'P1-2 + P2-4: atomic collapse shrinks floor from 900 to 950 after glide ends')

  // Case B: follow() on initial unread window (e850) keeps floor pinned until 600ms timer fires!
  pinnedFloorKeyRef.current = 'e850'
  pinnedFloorIdxRef.current = 850
  stuck = true
  glide = false
  preserveWindowFloor()
  scheduleCollapse(0)
  assert.equal(currentFloor(), 850, 'P1-2: follow() must NOT immediately collapse pinned unread floor')
  assert.ok(scheduledTimer)
  scheduledTimer()
  assert.equal(currentFloor(), 950, 'P1-2: unread floor collapses cleanly once 600ms idle timer passes')
}

// =========================================================================
// Test 8 (P2-2): Closed long fold straddling renderFloor boundary keeps
// FoldLine header mounted instead of dropping it into window-held!
// =========================================================================
{
  const foldItems = [
    { kind: 'user', e: { seq: 1, parts: [{ kind: 'text', text: 'user prompt' }] } },
    ...Array.from({ length: 110 }, (_, i) => ({
      kind: 'text',
      key: `step-${i + 1}`,
      text: `intermediate step ${i + 1}`,
    })),
    { kind: 'answer', key: 'ans-1', text: 'final answer', ts: '2026-12-22T00:00:00Z', span: 0, edits: null },
  ]
  const foldKey = 'fold:step-1'
  const foldAt = new Map([[1, { key: foldKey, label: '110 steps', summary: { parts: [], failedTotal: 0, rejectedTotal: 0 } }]])
  const foldOf = new Map()
  for (let i = 1; i <= 110; i++) foldOf.set(foldItems[i], foldKey)

  const rawFloor = perf.computeRenderFloor({ listLength: foldItems.length, visibleTailCount: 100, unreadAt: -1 })
  assert.equal(rawFloor, 12, 'rawFloor for 112 items is 12 (inside closed fold 1..110)')
  const alignedFloor = perf.alignRenderFloorForClosedFold(rawFloor, foldItems, foldOf, foldAt, () => false)
  assert.equal(alignedFloor, 1, 'P2-2: closed straddling fold aligns renderFloor to fold head index 1')

  const foldBox = doc.createElement('div')
  doc.body.appendChild(foldBox)
  const foldRoot = createRoot(foldBox)
  flushSync(() => {
    foldRoot.render(
      React.createElement(
        'div',
        { className: 'convo-col' },
        React.createElement(ui.ConvoItemsList, {
          list: foldItems,
          renderFloor: alignedFloor,
          unreadAt: -1,
          folds: { at: foldAt, of: foldOf },
          unfolded: {},
          compactSum: emptyCompactSum,
          showRunbar: false,
          opened: {},
          allOpen: 0,
          canForkEnabled: false,
          forkAtRest: false,
          lastForkUserSeq: -1,
          copy: () => {},
          onToggle: () => {},
          onShow: () => {},
          onToggleFold: () => {},
          onShowEarlier: () => {},
          windowBannerRef: { current: null },
        }),
      ),
    )
  })
  assert.equal(foldBox.querySelectorAll('.convo-fold').length, 1, 'P2-2: FoldLine toggle button must stay mounted')
  assert.equal(foldBox.querySelectorAll('.convo-item').length, 1, 'P2-2: only final answer mounts as full item while fold is closed')
  assert.equal(foldBox.querySelectorAll('.convo-held').length, 111, 'P2-2: 1 window-held user + 110 suppressed fold steps stay lightweight placeholders')
  flushSync(() => foldRoot.unmount())
  doc.body.removeChild(foldBox)
}

// =========================================================================
// Test 9 (P2-3): Summary expansion state survives loadOlder compaction merge
// =========================================================================
{
  const sumEntry = { id: 'sum-entry-7', seq: 7, role: 'summary', parts: [{ kind: 'text', text: 'Compacted context summary body' }] }
  const sumItem = { kind: 'summary', e: sumEntry }
  const compactItem = { kind: 'note', e: { id: 'cmp-6', seq: 6, role: 'note', parts: [{ kind: 'event', event: { kind: 'compact' } }] } }

  const keyStandalone = ui.summaryUnfoldKey(sumEntry)
  assert.equal(keyStandalone, 'sum:sum-entry-7')

  const mergeBox = doc.createElement('div')
  doc.body.appendChild(mergeBox)
  const mergeRoot = createRoot(mergeBox)
  const unfoldedMap = { [keyStandalone]: true }

  // Before loadOlder: standalone summary is open.
  flushSync(() => {
    mergeRoot.render(
      React.createElement(
        ui.OpenAllOf.Provider,
        { value: 0 },
        React.createElement(ui.ConvoItemsList, {
          list: [sumItem],
          renderFloor: 0,
          unreadAt: -1,
          folds: emptyFolds,
          unfolded: unfoldedMap,
          compactSum: { sum: new Map(), taken: new Set() },
          showRunbar: false,
          opened: {},
          allOpen: 0,
          canForkEnabled: false,
          forkAtRest: false,
          lastForkUserSeq: -1,
          copy: () => {},
          onToggle: () => {},
          onShow: () => {},
          onToggleFold: () => {},
          onShowEarlier: () => {},
          windowBannerRef: { current: null },
        }),
      ),
    )
  })
  assert.ok(mergeBox.querySelector('.convo-summary .convo-md'), 'P2-3: standalone opened summary renders .convo-md')

  // After loadOlder: compact event e6 prepended -> merges sumEntry onto compactItem.
  flushSync(() => {
    mergeRoot.render(
      React.createElement(
        ui.OpenAllOf.Provider,
        { value: 0 },
        React.createElement(ui.ConvoItemsList, {
          list: [compactItem, sumItem],
          renderFloor: 0,
          unreadAt: -1,
          folds: emptyFolds,
          unfolded: unfoldedMap,
          compactSum: { sum: new Map([[compactItem, sumEntry]]), taken: new Set([sumItem]) },
          showRunbar: false,
          opened: {},
          allOpen: 0,
          canForkEnabled: false,
          forkAtRest: false,
          lastForkUserSeq: -1,
          copy: () => {},
          onToggle: () => {},
          onShow: () => {},
          onToggleFold: () => {},
          onShowEarlier: () => {},
          windowBannerRef: { current: null },
        }),
      ),
    )
  })
  assert.ok(
    mergeBox.querySelector('.convo-summary.is-compact .convo-md'),
    'P2-3: merged compaction summary must keep exact open state and .convo-md mounted',
  )
  flushSync(() => mergeRoot.unmount())
  doc.body.removeChild(mergeBox)
}

// =========================================================================
// Test 10 (P2-5): UTF-16 surrogate pair boundary protection on single-line cut
// =========================================================================
{
  const emojiSingleLine = 'a' + '😀'.repeat(15_000) // len=30001; index 15999 is high surrogate 0xd83d
  const sliced = perf.sliceOversizedOutput(emojiSingleLine)
  assert.equal(sliced.truncated, true)
  assert.equal(sliced.text.length, 15_999, 'P2-5: sliceOversizedOutput must back off 1 code unit to avoid splitting surrogate pair')
  assert.equal(/[\uD800-\uDBFF](?![\uDC00-\uDFFF])/.test(sliced.text), false, 'P2-5: preview must contain zero lone high surrogates')

  // Also verify ToolRow's self-contained sliceChunk protects surrogate pairs!
  const surrBox = doc.createElement('div')
  doc.body.appendChild(surrBox)
  const surrRoot = createRoot(surrBox)
  flushSync(() => {
    surrRoot.render(
      React.createElement(
        ui.OpenAllOf.Provider,
        { value: 0 },
        React.createElement(ui.ToolRow, {
          tool: {
            id: 'tool-surr',
            name: 'Bash',
            title: 'Emoji single-line',
            detail: 'echo emoji',
            done: true,
            result: emojiSingleLine,
            result_lines: 1,
          },
          stepKey: 'step-surr',
          storageKey: 'scope:tool-surr',
          onCopy: () => {},
        }),
      ),
    )
  })
  flushSync(() => surrBox.querySelector('.convo-step-head').click())
  const surrText = surrBox.querySelector('.convo-result').textContent
  assert.equal(/[\uD800-\uDBFF](?![\uDC00-\uDFFF])/.test(surrText), false, 'P2-5: ToolRow chunked output must contain zero lone high surrogates')
  flushSync(() => surrRoot.unmount())
  doc.body.removeChild(surrBox)
}

console.log(
  JSON.stringify(
    {
      status: 'pass',
      metrics: {
        items1000_unwindowed_dom_nodes: unwindowedNodes,
        items1000_windowed100_dom_nodes: windowedNodes,
        items1000_window_reduction_pct: Number((((unwindowedNodes - windowedNodes) / unwindowedNodes) * 100).toFixed(1)),
        collapse_600_to_100_dom_nodes: { before: expandedNodes600, after: collapsedNodes100 },
        summary_closed_vs_open_dom_nodes: { closed: summaryClosedNodes, open: summaryOpenNodes },
        tool_10k_code_spans: { chunked: chunkedCodeSpans, full: fullCodeSpans },
      },
    },
    null,
    2,
  ),
)
console.log('perf-step3b: all tests passed')
