// Mobile & Tablet Touch Overhaul regression suite (Tracks A, B, C):
// 1. Phone agent list flex-shrink / min-height:0, edge-to-edge :has(.wb-side-top), 88px FAB clearance
// 2. Unified 760px layout breakpoint across TerminalTabs, workbench, Conversation, palette, agentTabs
// 3. iPad Portrait workbench slide-over drawer + explicit-pick-only close + showConvoSidebar() rail-aware width math
// 4. isCoarseSheet() (<= 520px only) in ui.tsx & ListboxSelect.tsx + keyboard-only search auto-focus
// 5. Phone ComposerModelSlot, html.kb-open dock/banner safety, phone top-bar compacting, phone ⋮ menu + i18n
// 6. Coarse-pointer 16px (--fs-input-touch / 16px) input cascade fixes in app.css & terminal.css
// 7. PaneTerminal single-finger touch scroll + shouldBlockAlternateWheel + lease-rechecked touch Copy/Paste (React 19 behavioral tests)

import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import React, { useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import { createRoot } from 'react-dom/client'
import ts from 'typescript-api'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')

const readSrc = (rel) => readFileSync(join(webDir, rel), 'utf8')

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

const appCss = readSrc('src/styles/app.css')
const termCss = readSrc('src/styles/terminal.css')
const agentsChatSrc = readSrc('src/pages/AgentsChat.tsx')
const convoSrc = readSrc('src/terminal/Conversation.tsx')
const termTabsSrc = readSrc('src/pages/TerminalTabs.tsx')
const workbenchSrc = readSrc('src/workbench.tsx')
const paletteSrc = readSrc('src/palette.tsx')
const agentTabsSrc = readSrc('src/pages/agentTabs.tsx')
const uiSrc = readSrc('src/components/ui.tsx')
const listboxSrc = readSrc('src/components/ListboxSelect.tsx')
const hmPickerSrc = readSrc('src/terminal/NewAgentHarnessModelPicker.tsx')
const filesDialogSrc = readSrc('src/terminal/FilesDialog.tsx')
const i18nSrc = readSrc('src/i18n.ts')
const paneTermSrc = readSrc('src/terminal/PaneTerminal.tsx')

// =============================================================================
// 1. Phone agent list flex-shrink / min-height:0, edge-to-edge header, 88px FAB clearance
// =============================================================================
{
  assert.match(
    termCss,
    /\.agents-list\.agents-phone:has\(\.wb-side-top\)\s*\{\s*padding:\s*0;\s*\}/,
    'terminal.css must zero outer padding on .agents-list.agents-phone:has(.wb-side-top) for edge-to-edge top switcher',
  )
  assert.match(
    termCss,
    /\.agents-list\.agents-phone\s*>\s*:is\(\.wb-tree,\s*\.wb-inbox\)\s*\{\s*flex:\s*1\s+1\s+0%;\s*min-height:\s*0;\s*\}/,
    'terminal.css must let .wb-tree/.wb-inbox flex-shrink with min-height: 0 inside .agents-list.agents-phone',
  )
  assert.match(
    termCss,
    /\.agents-list\.agents-phone\s+:is\(\.wb-tree-scroll,\s*\.wb-inbox-scroll\)\s*\{[^}]*padding-bottom:\s*calc\(88px\s*\+\s*env\(safe-area-inset-bottom,\s*0px\)\);/,
    'terminal.css must reserve 88px + safe-area bottom clearance above the phone FAB in .wb-tree-scroll and .wb-inbox-scroll',
  )
  console.log('1/7 phone agent list layout & FAB clearance: passed')
}

// =============================================================================
// 2. Unified 760px layout breakpoint across 5 core modules
// =============================================================================
{
  assert.match(termTabsSrc, /const\s+TABS_QUERY\s*=\s*'\(min-width:\s*760px\)'/, 'TerminalTabs.tsx TABS_QUERY must be (min-width: 760px)')
  assert.match(workbenchSrc, /const\s+WB_QUERY\s*=\s*'\(min-width:\s*760px\)'/, 'workbench.tsx WB_QUERY must be (min-width: 760px)')
  assert.match(
    convoSrc,
    /const\s+\[dockable,\s*setDockable\]\s*=\s*useState\(\(\)\s*=>\s*window\.matchMedia\('\(min-width:\s*760px\)'\)\.matches\)/,
    'Conversation.tsx dockable state must initialize from (min-width: 760px)',
  )
  assert.match(paletteSrc, /const\s+wide760\s*=\s*useMedia\('\(min-width:\s*760px\)'\)/, 'palette.tsx must use wide760 = useMedia("(min-width: 760px)")')
  assert.doesNotMatch(paletteSrc, /\bwide700\b/, 'palette.tsx must not retain stale wide700 identifier')
  assert.match(agentTabsSrc, /window\.innerWidth\s*<\s*760/, 'agentTabs.tsx sticky-pin threshold must be 760px')
  assert.doesNotMatch(agentTabsSrc, /window\.innerWidth\s*<\s*700/, 'agentTabs.tsx must not retain stale 700px threshold')
  console.log('2/7 unified 760px layout breakpoint: passed')
}

// =============================================================================
// 3. iPad Portrait workbench slide-over drawer & showConvoSidebar() rail-aware math
// =============================================================================
{
  assert.match(agentsChatSrc, /const\s+\[wbSideDrawerOpen,\s*setWbSideDrawerOpen\]\s*=\s*useState\(false\)/, 'AgentsChat.tsx must manage wbSideDrawerOpen state')
  assert.match(agentsChatSrc, /window\.addEventListener\(WB_SIDE_DRAWER_EVENT,\s*onOpenDrawer\)/, 'AgentsChat.tsx must listen for WB_SIDE_DRAWER_EVENT')
  assert.match(agentsChatSrc, /className="wb-side-drawer-scrim"/, 'AgentsChat.tsx must render .wb-side-drawer-scrim backdrop')
  assert.match(agentsChatSrc, /className=\{'convo-side is-drawer wb-side-drawer'/, 'AgentsChat.tsx must render .convo-side.is-drawer.wb-side-drawer')
  assert.match(termCss, /\.wb-side-drawer-scrim\s*\{[^}]*position:\s*absolute;/, 'terminal.css must style .wb-side-drawer-scrim')
  assert.match(termCss, /\.convo-side\.is-drawer\s*\{[^}]*position:\s*absolute;/, 'terminal.css must style .convo-side.is-drawer')

  // Explicit-pick-only close preserves Focus Inbox auto-advance:
  // handleSelectInboxCardExplicit and handleSelectTreeKey close the drawer,
  // while selectEntryByInboxCard & advanceInboxAfterUserResolve do NOT close wbSideDrawerOpen.
  const selectInboxIdx = agentsChatSrc.indexOf('const selectEntryByInboxCard = useCallback(')
  const archiveInboxIdx = agentsChatSrc.indexOf('const handleArchiveInboxOutcome = useCallback(', selectInboxIdx)
  assert.ok(selectInboxIdx > 0 && archiveInboxIdx > selectInboxIdx, 'AgentsChat must define selectEntryByInboxCard and advanceInboxAfterUserResolve')
  const autoAdvanceBlock = agentsChatSrc.slice(selectInboxIdx, archiveInboxIdx)
  assert.doesNotMatch(
    autoAdvanceBlock,
    /setWbSideDrawerOpen\(false\)/,
    'selectEntryByInboxCard and advanceInboxAfterUserResolve must NOT close wbSideDrawerOpen',
  )
  assert.match(
    agentsChatSrc,
    /const\s+handleSelectTreeKey\s*=\s*useCallback\([\s\S]*?setWbSideDrawerOpen\(false\)/,
    'handleSelectTreeKey must close wbSideDrawerOpen on explicit tree pick',
  )
  assert.match(
    agentsChatSrc,
    /const\s+handleSelectInboxCardExplicit\s*=\s*useCallback\(\s*\(card:\s*InboxCard,\s*explicitTargetKey\?:\s*string\)\s*=>\s*\{\s*selectEntryByInboxCard\(card,\s*explicitTargetKey\)\s*setWbSideDrawerOpen\(false\)\s*\}/,
    'handleSelectInboxCardExplicit must close wbSideDrawerOpen after explicit card pick',
  )
  assert.match(agentsChatSrc, /onSelectCard=\{handleSelectInboxCardExplicit\}/, 'FocusInboxView must receive handleSelectInboxCardExplicit')

  // showConvoSidebar() rail-aware width math
  const showSideIdx = convoSrc.indexOf('export function showConvoSidebar()')
  const showSideEnd = convoSrc.indexOf('const TERM_VIEWS_KEY', showSideIdx)
  assert.ok(showSideIdx > 0 && showSideEnd > showSideIdx, 'Conversation.tsx must export showConvoSidebar()')
  const showSideBlock = convoSrc.slice(showSideIdx, showSideEnd)
  assert.match(showSideBlock, /querySelector<HTMLElement>\('\.wb-agent-layout'\)/, 'showConvoSidebar must measure .wb-agent-layout width when present')
  assert.match(showSideBlock, /window\.innerWidth\s*>=\s*760\s*\?\s*window\.innerWidth\s*-\s*48\s*:\s*window\.innerWidth/, 'showConvoSidebar must subtract 48px workbench rail at >= 760px')
  assert.match(showSideBlock, /if\s*\(availW\s*<\s*SIDE_MIN\)/, 'showConvoSidebar must compare rail-aware width against SIDE_MIN')
  assert.match(showSideBlock, /if\s*\(wbLayout\)\s*window\.dispatchEvent\(new Event\(WB_SIDE_DRAWER_EVENT\)\)/, 'showConvoSidebar must dispatch WB_SIDE_DRAWER_EVENT on narrow workbench layout')
  console.log('3/7 iPad Portrait workbench slide-over drawer & showConvoSidebar math: passed')
}

// =============================================================================
// 4. isCoarseSheet() (<= 520px only) & keyboard-only search auto-focus
// =============================================================================
{
  assert.match(uiSrc, /const\s+SHEET_QUERY\s*=\s*'\(max-width:\s*520px\)'/, 'ui.tsx must preserve SHEET_QUERY = "(max-width: 520px)"')
  assert.match(uiSrc, /export\s+const\s+isCoarseSheet\s*=\s*\(\)\s*=>\s*isCoarse\(\)\s*&&\s*isNarrowSheet\(\)/, 'ui.tsx must gate isCoarseSheet() to coarse && <= 520px')
  assert.match(uiSrc, /setSheet\(isCoarseSheet\(\)\)/, 'ui.tsx MenuLayer must initialize sheet mode with isCoarseSheet()')
  assert.match(listboxSrc, /const\s+useSheetMode\s*=\s*coarse\s*&&\s*narrow/, 'ListboxSelect.tsx must use sheet mode only when coarse && narrow (<= 520px)')
  assert.match(filesDialogSrc, /sheet:\s*isCoarseSheet\(\)/, 'FilesDialog.tsx must pass sheet: isCoarseSheet()')

  // Runtime check of isCoarseSheet() truth table (phone coarse=true, iPad coarse=false, desktop narrow=false)
  const isCoarseSheetCheck = new Function(
    'matchMap',
    `
    const window = { matchMedia: (q) => ({ matches: Boolean(matchMap[q]) }) };
    const isCoarse = () => window.matchMedia('(pointer: coarse)').matches;
    const SHEET_QUERY = '(max-width: 520px)';
    const isNarrowSheet = () => window.matchMedia(SHEET_QUERY).matches;
    const isCoarseSheet = () => isCoarse() && isNarrowSheet();
    return isCoarseSheet();
    `,
  )
  assert.equal(isCoarseSheetCheck({ '(pointer: coarse)': true, '(max-width: 520px)': true }), true, 'Phone (390px coarse) uses bottom sheet')
  assert.equal(isCoarseSheetCheck({ '(pointer: coarse)': true, '(max-width: 520px)': false }), false, 'iPad (820px coarse) must NOT use bottom sheet')
  assert.equal(isCoarseSheetCheck({ '(pointer: coarse)': false, '(max-width: 520px)': true }), false, 'Desktop narrow (<=520px fine) must NOT use coarse sheet')

  // Keyboard-only search auto-focus across ListboxSelect, NewAgentHarnessModelPicker, AgentTabsOverflowPopover
  assert.match(
    listboxSrc,
    /else\s+if\s*\(searchable\s*&&\s*\(keysInUse\(\)\s*\|\|\s*!isCoarse\(\)\)\)/,
    'ListboxSelect must gate search auto-focus on keysInUse() || !isCoarse()',
  )
  assert.match(
    hmPickerSrc,
    /if\s*\(!keysInUse\(\)\s*&&\s*isCoarse\(\)\)\s*return/,
    'NewAgentHarnessModelPicker must skip search auto-focus on coarse touch taps without hardware keyboard',
  )
  assert.match(
    agentTabsSrc,
    /if\s*\(!isCoarsePointer\s*\|\|\s*lastInputWasKeyboard\(\)\)\s*\{\s*inputRef\.current\?\.focus\(\)/,
    'AgentTabsOverflowPopover must gate search auto-focus on !isCoarsePointer || lastInputWasKeyboard()',
  )
  console.log('4/7 isCoarseSheet() & keyboard-only search auto-focus: passed')
}

// =============================================================================
// 5. Phone ComposerModelSlot, html.kb-open dock/banner safety, phone top-bar & ⋮ menu + i18n
// =============================================================================
{
  assert.match(
    agentsChatSrc,
    /<ComposerModelSlot\s+shown=\{!waits\s*&&\s*!askHides\s*&&\s*!panelOpen\s*&&\s*!composerDisabled\}\s*\/>/,
    'AgentsChat.tsx must wire ComposerModelSlot in composer toolbar',
  )
  assert.match(
    termCss,
    /html\.kb-open\s+\.composer-env-footer,\s*html\.kb-open\s+\.convo-nudge,\s*html\.kb-open\s+\.convo-subbar\s*\{\s*display:\s*none;\s*\}/,
    'terminal.css must hide non-essential composer/banner chrome under html.kb-open on phones',
  )
  assert.match(termCss, /html\.kb-open\s+\.convo-dock-strips\s*\{\s*max-height:\s*min\(110px,\s*24dvh\);/, 'terminal.css must cap .convo-dock-strips under html.kb-open')
  assert.match(termCss, /html\.kb-open\s+\.convo-dock\s*\{\s*padding-bottom:\s*6px;\s*\}/, 'terminal.css must drop safe-area bottom padding on .convo-dock under html.kb-open')
  assert.match(termCss, /\.convo-acp-mode-pill\.is-pty\s*\{\s*display:\s*none;\s*\}/, 'terminal.css must compact redundant .convo-acp-mode-pill.is-pty on phone')
  assert.match(termCss, /\.convo-bar-bg-word\s*\{\s*display:\s*none;\s*\}/, 'terminal.css must compact .convo-bar-bg-word on phone')
  assert.match(
    convoSrc,
    /\.\.\.\(!dockable\s*&&\s*convo\.of\s*&&\s*convo\.status\s*===\s*'ready'\s*\?\s*\[\{\s*label:\s*t\('dock\.changes'\)/,
    'Conversation.tsx phone ⋮ menu must expose dock.changes when !dockable',
  )
  assert.match(agentsChatSrc, /label:\s*t\('convo\.openStandaloneTerminal'\)/, 'AgentsChat.tsx ⋮ menu must expose convo.openStandaloneTerminal')

  for (const key of ['dock.changes', 'convo.openStandaloneTerminal']) {
    const matches = i18nSrc.match(new RegExp(`'${key.replaceAll('.', '\\.')}':`, 'g')) ?? []
    assert.equal(matches.length, 2, `i18n.ts must define both zh and en entries for ${key} (found ${matches.length})`)
  }
  console.log('5/7 phone ComposerModelSlot, kb-open safety, top-bar compacting & ⋮ menu: passed')
}

// =============================================================================
// 6. Coarse-pointer 16px (--fs-input-touch / 16px) input cascade fixes
// =============================================================================
{
  // Cascade ordering assertions in app.css: coarse 16px rule MUST come AFTER base rule
  const smBase = appCss.indexOf('.sm-field-input {')
  const smTouch = appCss.indexOf('.sm-field-input { height: 44px; min-height: 44px; font-size: var(--fs-input-touch);')
  assert.ok(smBase > 0 && smTouch > smBase, 'app.css .sm-field-input coarse --fs-input-touch override must appear AFTER base rule')

  const filesBase = appCss.indexOf('.files-filter.is-docked .files-filter-box input { font-size: var(--fs-note);')
  const filesTouch = appCss.indexOf('.files-filter.is-docked .files-filter-box input { font-size: var(--fs-input-touch);')
  assert.ok(filesBase > 0 && filesTouch > filesBase, 'app.css .files-filter.is-docked input coarse --fs-input-touch override must appear AFTER base rule')

  const deskBase = appCss.indexOf('.desk-search.page-search input { font-size: var(--fs-sub);')
  const deskTouch = appCss.indexOf('.desk-search.page-search input { min-height: 40px; font-size: var(--fs-input-touch);')
  assert.ok(deskBase > 0 && deskTouch > deskBase, 'app.css .desk-search.page-search input coarse --fs-input-touch override must appear AFTER base rule')

  const lbBase = appCss.indexOf('.listbox-select-search input {')
  const lbTouch = appCss.indexOf('.listbox-select-search input { font-size: var(--fs-input-touch);')
  assert.ok(lbBase > 0 && lbTouch > lbBase, 'app.css .listbox-select-search input coarse --fs-input-touch override must appear AFTER base rule')

  // Cascade ordering & 16px assertions in terminal.css
  const wbTreeBase = termCss.indexOf('.wb-tree-search {')
  const hmSearchBase = termCss.indexOf('.new-agent-hm-search-input {')
  const termTouchBlockIdx = termCss.indexOf('input.wb-tree-search,\n  .new-agent-hm-search-input,')
  assert.ok(wbTreeBase > 0 && termTouchBlockIdx > wbTreeBase, 'terminal.css input.wb-tree-search 16px coarse override must appear AFTER base rule')
  assert.ok(hmSearchBase > 0 && termTouchBlockIdx > hmSearchBase, 'terminal.css .new-agent-hm-search-input 16px coarse override must appear AFTER base rule')
  assert.match(
    termCss.slice(termTouchBlockIdx, termTouchBlockIdx + 300),
    /font-size:\s*16px;/,
    'terminal.css coarse input block must set font-size: 16px',
  )
  assert.match(
    termCss,
    /\.convo-pty-term\s+\.xterm-helper-textarea\s*\{\s*font-size:\s*16px\s*!important;\s*\}/,
    'terminal.css must set .convo-pty-term .xterm-helper-textarea to 16px !important',
  )
  console.log('6/7 coarse-pointer 16px input cascade rules: passed')
}

// =============================================================================
// 7. PaneTerminal touch scroll + shouldBlockAlternateWheel + lease-rechecked Copy/Paste
// =============================================================================
{
  assert.match(termCss, /\.convo-pty-touch-tools\s*\{\s*display:\s*none;\s*\}/, 'terminal.css must hide .convo-pty-touch-tools on fine pointers')
  assert.match(termCss, /\.convo-pty-touch-btn\s*\{/, 'terminal.css must style .convo-pty-touch-btn')
  assert.match(paneTermSrc, /import\s+\{\s*shouldBlockAlternateWheel\s*\}\s+from\s+'\.\/wheelPolicy'/, 'PaneTerminal.tsx must import shouldBlockAlternateWheel')

  // Minimal DOM + React 19 mount of real transpiled PaneTerminal.tsx
  class MiniEvent {
    constructor(type, init = {}) {
      this.type = type
      this.bubbles = Boolean(init.bubbles)
      this.cancelable = init.cancelable !== undefined ? Boolean(init.cancelable) : true
      this.defaultPrevented = false
      this.propagationStopped = false
      this.touches = init.touches ?? []
      this.deltaY = init.deltaY ?? 0
      this.deltaMode = init.deltaMode ?? 0
      this.shiftKey = Boolean(init.shiftKey)
      this.clientX = init.clientX ?? 0
      this.clientY = init.clientY ?? 0
    }
    preventDefault() { if (this.cancelable) this.defaultPrevented = true }
    stopPropagation() { this.propagationStopped = true }
  }

  class MiniWheelEvent extends MiniEvent {
    static DOM_DELTA_PIXEL = 0
    static DOM_DELTA_LINE = 1
    static DOM_DELTA_PAGE = 2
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
      child.parentNode = this
      if (idx < 0) this.childNodes.push(child)
      else this.childNodes.splice(idx, 0, child)
      return child
    }
    removeChild(child) {
      const idx = this.childNodes.indexOf(child)
      if (idx >= 0) this.childNodes.splice(idx, 1)
      child.parentNode = null
      return child
    }
    get firstChild() { return this.childNodes[0] ?? null }
    get lastChild() { return this.childNodes[this.childNodes.length - 1] ?? null }
    get nextSibling() {
      if (!this.parentNode) return null
      const i = this.parentNode.childNodes.indexOf(this)
      return i >= 0 ? this.parentNode.childNodes[i + 1] ?? null : null
    }
    addEventListener(type, fn, opts) {
      const capture = typeof opts === 'boolean' ? opts : Boolean(opts?.capture)
      if (!this._listeners.has(type)) this._listeners.set(type, [])
      this._listeners.get(type).push({ fn, capture })
    }
    removeEventListener(type, fn, opts) {
      const capture = typeof opts === 'boolean' ? opts : Boolean(opts?.capture)
      const arr = this._listeners.get(type)
      if (!arr) return
      const idx = arr.findIndex((x) => x.fn === fn && x.capture === capture)
      if (idx >= 0) arr.splice(idx, 1)
    }
    dispatchEvent(ev) {
      ev.target = this
      const arr = [...(this._listeners.get(ev.type) ?? [])]
      for (const { fn } of arr) fn.call(this, ev)
      return !ev.defaultPrevented
    }
  }

  class MiniText extends MiniNode {
    constructor(text, doc) {
      super(3, '#text', doc)
      this.nodeValue = String(text)
    }
    get textContent() { return this.nodeValue }
    set textContent(v) { this.nodeValue = String(v) }
  }

  class MiniElement extends MiniNode {
    constructor(tag, doc) {
      super(1, tag.toUpperCase(), doc)
      this.tagName = tag.toUpperCase()
      this.attrs = new Map()
      this.style = {}
      this.clientWidth = 400
      this.clientHeight = 360
      this.dispatchedWheels = []
    }
    get className() { return this.attrs.get('class') ?? '' }
    set className(v) { this.attrs.set('class', String(v)) }
    setAttribute(k, v) { this.attrs.set(k, String(v)) }
    getAttribute(k) { return this.attrs.get(k) ?? null }
    removeAttribute(k) { this.attrs.delete(k) }
    hasAttribute(k) { return this.attrs.has(k) }
    focus() {}
    blur() {}
    closest() { return null }
    querySelector(sel) {
      const cls = sel.startsWith('.') ? sel.slice(1) : null
      const walk = (n) => {
        for (const c of n.childNodes) {
          if (c.nodeType === 1) {
            if (cls ? (c.className || '').split(/\s+/).includes(cls) : c.tagName === sel.toUpperCase()) return c
            const r = walk(c)
            if (r) return r
          }
        }
        return null
      }
      return walk(this)
    }
    querySelectorAll(sel) {
      const out = []
      const cls = sel.startsWith('.') ? sel.slice(1) : null
      const walk = (n) => {
        for (const c of n.childNodes) {
          if (c.nodeType === 1) {
            if (cls ? (c.className || '').split(/\s+/).includes(cls) : c.tagName === sel.toUpperCase()) out.push(c)
            walk(c)
          }
        }
      }
      walk(this)
      return out
    }
    get textContent() { return this.childNodes.map((c) => c.textContent).join('') }
    set textContent(v) { this.childNodes = v ? [new MiniText(v, this.ownerDocument)] : [] }
    dispatchEvent(ev) {
      if (ev.type === 'wheel') this.dispatchedWheels.push(ev)
      return super.dispatchEvent(ev)
    }
  }

  const doc = {
    nodeType: 9,
    activeElement: null,
    body: null,
    documentElement: null,
    defaultView: globalThis,
    addEventListener() {},
    removeEventListener() {},
    createElement(tag) { return new MiniElement(tag, doc) },
    createTextNode(text) { return new MiniText(text, doc) },
    createElementNS(_ns, tag) { return new MiniElement(tag, doc) },
  }
  doc.documentElement = new MiniElement('html', doc)
  doc.body = new MiniElement('body', doc)
  doc.documentElement.appendChild(doc.body)

  globalThis.window = globalThis
  globalThis.document = doc
  globalThis.location = { protocol: 'http:', host: 'localhost' }
  Object.defineProperty(globalThis, 'navigator', {
    configurable: true,
    value: { platform: 'iPhone', clipboard: { readText: async () => '' } },
  })
  globalThis.WheelEvent = MiniWheelEvent
  globalThis.HTMLElement = MiniElement
  globalThis.HTMLIFrameElement = class HTMLIFrameElement {}
  globalThis.SVGElement = class SVGElement {}
  globalThis.Element = MiniElement
  globalThis.Node = MiniNode
  globalThis.ResizeObserver = class { observe() {} disconnect() {} }
  globalThis.requestAnimationFrame = () => 0
  globalThis.cancelAnimationFrame = () => {}

  const wsInstances = []
  class FakeWebSocket {
    static OPEN = 1
    static CONNECTING = 0
    static CLOSED = 3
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

  const termInstances = []
  const copiedPayloads = []
  const toastMessages = []

  class FakeTerminal {
    constructor() {
      this.cols = 80
      this.rows = 20
      this.options = {}
      this.unicode = { activeVersion: '6' }
      this.textarea = doc.createElement('textarea')
      this.parser = { registerOscHandler: () => ({ dispose() {} }) }
      this.buffer = { active: { type: 'normal' } }
      this.modes = { mouseTrackingMode: 'none' }
      this._selection = ''
      this._selectionCbs = []
      this._wheelHandler = null
      this.scrolled = []
      this.pasted = []
      this.clearedSelection = 0
      this._core = { _renderService: { dimensions: { css: { cell: { height: 18 } } } } }
      termInstances.push(this)
    }
    loadAddon() {}
    open(el) {
      const screen = doc.createElement('div')
      screen.className = 'xterm-screen'
      el.appendChild(screen)
      this._screen = screen
    }
    attachCustomKeyEventHandler() {}
    attachCustomWheelEventHandler(fn) { this._wheelHandler = fn }
    onData() { return { dispose() {} } }
    onSelectionChange(cb) {
      this._selectionCbs.push(cb)
      return { dispose: () => { this._selectionCbs = this._selectionCbs.filter((x) => x !== cb) } }
    }
    setSelectionForTest(text) {
      this._selection = text
      for (const cb of [...this._selectionCbs]) cb()
    }
    hasSelection() { return this._selection.length > 0 }
    getSelection() { return this._selection }
    clearSelection() { this._selection = ''; this.clearedSelection++ }
    scrollLines(n) { this.scrolled.push(n) }
    paste(text) { this.pasted.push(text) }
    onWriteParsed() { return { dispose() {} } }
    onScroll() { return { dispose() {} } }
    onCursorMove() { return { dispose() {} } }
    onResize() { return { dispose() {} } }
    write(_data, cb) { cb?.() }
    resize(c, r) { this.cols = c; this.rows = r }
    focus() {}
    blur() {}
    dispose() {}
    reset() {}
  }

  globalThis.__MOBILE_OVERHAUL_REACT__ = React
  globalThis.__MOBILE_OVERHAUL_HOOKS__ = { useCallback, useEffect, useId, useLayoutEffect, useRef, useState }
  globalThis.__MOBILE_OVERHAUL_TERM__ = FakeTerminal
  globalThis.__MOBILE_OVERHAUL_COPY__ = async (s) => { copiedPayloads.push(s); return true }
  globalThis.__MOBILE_OVERHAUL_TOAST__ = (msg, err) => { toastMessages.push({ msg, err: Boolean(err) }) }

  const reactStubUrl = transpileToDataUrl(`
    export default globalThis.__MOBILE_OVERHAUL_REACT__;
    export const { useCallback, useEffect, useId, useLayoutEffect, useRef, useState } = globalThis.__MOBILE_OVERHAUL_HOOKS__;
  `)

  const paneStubs = {
    react: reactStubUrl,
    'lucide-react': transpileToDataUrl(`export const ClipboardPaste = () => null; export const Copy = () => null; export const SquareTerminal = () => null`),
    '@xterm/xterm': transpileToDataUrl(`export const Terminal = globalThis.__MOBILE_OVERHAUL_TERM__`),
    '@xterm/addon-fit': transpileToDataUrl(`export class FitAddon { proposeDimensions() { return { cols: 80, rows: 20 } } }`),
    '@xterm/addon-unicode11': transpileToDataUrl(`export class Unicode11Addon {}`),
    '@xterm/addon-web-links': transpileToDataUrl(`export class WebLinksAddon {}`),
    '@xterm/addon-webgl': transpileToDataUrl(`export class WebglAddon { onContextLoss() {} dispose() {} }`),
    '@xterm/xterm/css/xterm.css': transpileToDataUrl(`export {}`),
    '../components/AppLink': transpileToDataUrl(`export const openTerminalLink = () => {}`),
    '../i18n': transpileToDataUrl(`export const t = (k) => k`),
    '../leaveGuard': transpileToDataUrl(`export const isActiveTerminalStatus = () => false; export const setLeaveGuardTerminal = () => {}`),
    '../prefs': transpileToDataUrl(`export const usePrefs = () => ({ fontSize: 13, optionIsMeta: false, webgl: false }); export const termScheme = () => ({ id: 'dark', dark: true, theme: { background: '#14161a' } })`),
    '../components/ui': transpileToDataUrl(`export const MenuLayer = () => null; export const copyText = globalThis.__MOBILE_OVERHAUL_COPY__; export const isCoarse = () => true; export const useToast = () => globalThis.__MOBILE_OVERHAUL_TOAST__`),
    '../shown': transpileToDataUrl(`export const modalShown = () => false`),
    './themes': transpileToDataUrl(`export const chromeVars = () => ({}); export const darkTheme = { background: '#14161a' }`),
    './panelTouchKeys': transpileToDataUrl(`export const PanelTouchKeys = () => null`),
    './paneWsMsg': transpileFile('src/terminal/paneWsMsg.ts'),
    './paneLeasePolicy': transpileFile('src/terminal/paneLeasePolicy.ts'),
    './copyShortcut': transpileToDataUrl(`export const handleTerminalCopyShortcut = () => false`),
    './fit': transpileToDataUrl(`export const fitToEdge = () => {}`),
    './sendNowKeys': transpileToDataUrl(`export const terminalCtrlEnterBytes = () => null`),
    './termFont': transpileToDataUrl(`export const remeasureTerminalOnFontLoad = () => () => {}`),
    './termViewKeep': transpileFile('src/terminal/termViewKeep.ts'),
    './wheelPolicy': transpileFile('src/terminal/wheelPolicy.ts'),
  }

  const { PaneTerminal } = await import(transpileFile('src/terminal/PaneTerminal.tsx', paneStubs, true))

  const container = doc.createElement('div')
  doc.body.appendChild(container)
  const root = createRoot(container)
  let inputCalls = 0

  flushSync(() => {
    root.render(
      React.createElement(PaneTerminal, {
        sid: 's1',
        pane: '%1',
        active: true,
        visible: true,
        live: { main: true },
        onSettled: () => {},
        onFallback: () => {},
        onInput: () => { inputCalls++ },
      }),
    )
  })

  const ws = wsInstances.at(-1)
  const term = termInstances.at(-1)
  const host = container.querySelector('.convo-pty-term')
  assert.ok(ws && term && host, 'PaneTerminal mounted cleanly')

  // Open WS + first output + readonly lease
  flushSync(() => {
    ws.onopen?.()
    ws.onmessage?.({ data: new Uint8Array([65]).buffer })
    ws.onmessage?.({ data: JSON.stringify({ t: 'lease', state: 'readonly', has_controller: true }) })
  })

  // 7a. Normal-buffer single-finger touch scroll works in readonly mode; <= 6px tap and 2-finger pinch ignored
  host.dispatchEvent(new MiniEvent('touchstart', { touches: [{ clientX: 100, clientY: 200 }] }))
  const smallMove = new MiniEvent('touchmove', { touches: [{ clientX: 100, clientY: 196 }] })
  host.dispatchEvent(smallMove)
  assert.equal(smallMove.defaultPrevented, false, 'movement <= 6px must not preventDefault')
  assert.equal(term.scrolled.length, 0)

  const dragUp = new MiniEvent('touchmove', { touches: [{ clientX: 100, clientY: 160 }] })
  host.dispatchEvent(dragUp)
  assert.equal(dragUp.defaultPrevented, true, 'vertical drag > 6px must preventDefault')
  assert.deepEqual(term.scrolled, [2], 'normal buffer touch scroll calls term.scrollLines even in readonly mode')
  host.dispatchEvent(new MiniEvent('touchend', { touches: [] }))

  term.scrolled = []
  host.dispatchEvent(new MiniEvent('touchstart', { touches: [{ clientX: 50, clientY: 100 }, { clientX: 150, clientY: 100 }] }))
  const twoMove = new MiniEvent('touchmove', { touches: [{ clientX: 50, clientY: 40 }, { clientX: 150, clientY: 40 }] })
  host.dispatchEvent(twoMove)
  assert.equal(twoMove.defaultPrevented, false, 'multi-touch must not be hijacked')
  assert.equal(term.scrolled.length, 0)

  // 7b. Alternate screen safety: none/x10 blocked even in control; vt200 blocked in readonly; vt200 allowed in control
  term.buffer.active.type = 'alternate'
  flushSync(() => {
    ws.onmessage?.({ data: JSON.stringify({ t: 'lease', state: 'control', has_controller: true }) })
  })
  for (const mode of ['none', 'x10']) {
    term.modes.mouseTrackingMode = mode
    term._screen.dispatchedWheels = []
    host.dispatchEvent(new MiniEvent('touchstart', { touches: [{ clientX: 80, clientY: 200 }] }))
    host.dispatchEvent(new MiniEvent('touchmove', { touches: [{ clientX: 80, clientY: 140 }] }))
    host.dispatchEvent(new MiniEvent('touchend', { touches: [] }))
    assert.equal(term._screen.dispatchedWheels.length, 0, `alternate + ${mode} must never dispatch synthetic wheel / arrow keys`)
  }

  term.modes.mouseTrackingMode = 'vt200'
  flushSync(() => {
    ws.onmessage?.({ data: JSON.stringify({ t: 'lease', state: 'readonly', has_controller: true }) })
  })
  term._screen.dispatchedWheels = []
  host.dispatchEvent(new MiniEvent('touchstart', { touches: [{ clientX: 80, clientY: 200 }] }))
  host.dispatchEvent(new MiniEvent('touchmove', { touches: [{ clientX: 80, clientY: 140 }] }))
  host.dispatchEvent(new MiniEvent('touchend', { touches: [] }))
  assert.equal(term._screen.dispatchedWheels.length, 0, 'alternate + vt200 in readonly mode must not dispatch wheel events')

  flushSync(() => {
    ws.onmessage?.({ data: JSON.stringify({ t: 'lease', state: 'control', has_controller: true }) })
  })
  host.dispatchEvent(new MiniEvent('touchstart', { touches: [{ clientX: 80, clientY: 200 }] }))
  host.dispatchEvent(new MiniEvent('touchmove', { touches: [{ clientX: 80, clientY: 146 }] }))
  host.dispatchEvent(new MiniEvent('touchend', { touches: [] }))
  assert.equal(term._screen.dispatchedWheels.length, 3, 'alternate + vt200 + control dispatches 3 line WheelEvents')
  assert.equal(term._screen.dispatchedWheels[0].deltaMode, MiniWheelEvent.DOM_DELTA_LINE)

  const shiftWheel = new MiniWheelEvent('wheel', { deltaY: 1, shiftKey: true })
  assert.equal(term._wheelHandler(shiftWheel), false, 'attachCustomWheelEventHandler blocks Shift+wheel in alternate buffer')
  assert.equal(shiftWheel.defaultPrevented, true)

  // 7c. Touch Copy & Paste (.convo-pty-touch-tools) + async lease re-verification
  const getTouchBtns = () => container.querySelectorAll('.convo-pty-touch-btn')
  const getReactProps = (el) => Object.entries(el).find(([k]) => k.startsWith('__reactProps'))?.[1]

  flushSync(() => {
    ws.onmessage?.({ data: JSON.stringify({ t: 'lease', state: 'readonly', has_controller: true }) })
  })
  assert.equal(container.querySelector('.convo-pty-touch-tools'), null, 'readonly with no selection hides .convo-pty-touch-tools')

  flushSync(() => {
    term.setSelectionForTest('selected-output')
  })
  let btns = getTouchBtns()
  assert.equal(btns.length, 1, 'readonly with selection renders Copy only')
  assert.equal(btns[0].textContent, 'common.copy')
  getReactProps(btns[0]).onClick()
  await new Promise((r) => setTimeout(r, 10))
  assert.deepEqual(copiedPayloads, ['selected-output'])
  assert.equal(toastMessages.at(-1)?.msg, 'common.copied')
  assert.equal(term.clearedSelection, 1)

  flushSync(() => {
    ws.onmessage?.({ data: JSON.stringify({ t: 'lease', state: 'control', has_controller: true }) })
  })
  btns = getTouchBtns()
  assert.equal(btns.length, 1, 'control with no selection renders Paste')
  assert.equal(btns[0].textContent, 'term.paste')

  navigator.clipboard.readText = async () => 'echo ok'
  inputCalls = 0
  await getReactProps(btns[0]).onClick()
  assert.deepEqual(term.pasted, ['echo ok'])
  assert.equal(inputCalls, 1)

  // Displace control mid-await -> Paste MUST abort!
  let resolveClip
  navigator.clipboard.readText = () => new Promise((r) => { resolveClip = r })
  term.pasted = []
  inputCalls = 0
  const pending = getReactProps(btns[0]).onClick()
  flushSync(() => {
    ws.onmessage?.({ data: JSON.stringify({ t: 'lease', state: 'replaced', has_controller: true }) })
  })
  resolveClip('should-not-paste')
  await pending
  assert.deepEqual(term.pasted, [], 'touch Paste must re-verify control after await and abort if displaced')
  assert.equal(inputCalls, 0)

  flushSync(() => root.unmount())
  console.log('7/7 PaneTerminal touch scroll, wheelPolicy safety & lease-rechecked Copy/Paste: passed')
}

console.log('test-mobile-touch-overhaul: all checks passed')
