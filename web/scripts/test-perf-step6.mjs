// Step 6 performance bundle-split regression test:
// 1. PanelWindow dynamically loads PaneTerminal without static @xterm/* import:
//    - while loading, stays on ANSI screen polling (never blank deadlock)
//    - on chunk load error (offline / 404), flips ptyFailed = true and stays
//      interactive on ANSI polling; resets failed promise for later retry
//    - on chunk load success, smoothly switches to PaneTerminal and caches it
//      for synchronous zero-flash subsequent renders
// 2. i18n secondary locale (`en`) async injection:
//    - sync English boot/auth/error essentials work immediately, missing keys
//      fall back cleanly to zh
//    - monotonic langLoadSeq guards rapid en -> zh-CN and en -> zh-CN -> en
//      switches against stale/duplicate listener notifications
//    - offline fetch failure retains sync fallback and recovers on online/retry
// 3. Isolated production Vite build (temp outDir, never touches web/dist):
//    - verifies @xterm/* & xterm.css are absent from index-*.js / index-*.css
//    - verifies i18n-en-*.js and lazy route chunks exist independently
//    - prints exact raw & Brotli size comparison against pre-Step-6 baseline
import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { mkdtempSync, readdirSync, readFileSync, rmSync, statSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import vm from 'node:vm'
import React from 'react'
import ts from 'typescript-api'

const webDir = fileURLToPath(new URL('..', import.meta.url))
const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

function transpile(src, jsx = false) {
  return ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(jsx ? { jsx: ts.JsxEmit.React } : {}),
    },
  }).outputText
}

function toDataUrl(js) {
  return `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`
}

function findAll(node, pred, acc = []) {
  if (!node || typeof node !== 'object') return acc
  if (Array.isArray(node)) {
    for (const item of node) findAll(item, pred, acc)
    return acc
  }
  if (pred(node)) acc.push(node)
  if (node.props?.children) findAll(node.props.children, pred, acc)
  return acc
}

async function flushMicrotasks(rounds = 6) {
  for (let i = 0; i < rounds; i++) {
    await Promise.resolve()
  }
}

// ============================================================================
// 1. PanelWindow dynamic PaneTerminal loading & lossless fallback
// ============================================================================
{
  const panelSrc = readSrc('../src/terminal/PanelWindow.tsx')
  assert.doesNotMatch(
    panelSrc,
    /^import\s+\{[^}]*\bPaneTerminal\b[^}]*\}\s+from\s+['"]\.\/PaneTerminal['"]/m,
    'PanelWindow.tsx must not statically value-import PaneTerminal',
  )
  assert.match(
    panelSrc,
    /import\s+type\s+\{[^}]*\bPaneTerminal\b[^}]*\}\s+from\s+['"]\.\/PaneTerminal['"]/,
    'PanelWindow.tsx should use import type for PaneTerminal',
  )

  const paneTermSrc = readSrc('../src/terminal/PaneTerminal.tsx')
  const termPageSrc = readSrc('../src/pages/Terminal.tsx')
  const mainSrc = readSrc('../src/main.tsx')
  assert.ok(!mainSrc.includes("@xterm/xterm/css/xterm.css"), 'main.tsx must not statically import xterm.css')
  assert.ok(paneTermSrc.includes("@xterm/xterm/css/xterm.css"), 'PaneTerminal.tsx must import xterm.css')
  assert.ok(termPageSrc.includes("@xterm/xterm/css/xterm.css"), 'Terminal.tsx must import xterm.css')

  // Transpile PanelWindow.tsx into a runnable ESM module with controlled stubs.
  const stubbedPanelSrc = panelSrc
    .replace(
      /^import \{[^}]+\} from 'react'\r?\n/m,
      'const React = { createElement: (...a) => globalThis.__pwReact.createElement(...a), Fragment: globalThis.__pwReact.Fragment };\n' +
        'const Fragment = React.Fragment;\n' +
        'const useCallback = (...a) => globalThis.__pwReact.useCallback(...a);\n' +
        'const useEffect = (...a) => globalThis.__pwReact.useEffect(...a);\n' +
        'const useId = (...a) => globalThis.__pwReact.useId(...a);\n' +
        'const useLayoutEffect = (...a) => globalThis.__pwReact.useLayoutEffect(...a);\n' +
        'const useMemo = (...a) => globalThis.__pwReact.useMemo(...a);\n' +
        'const useRef = (...a) => globalThis.__pwReact.useRef(...a);\n' +
        'const useState = (...a) => globalThis.__pwReact.useState(...a);\n',
    )
    .replace(/^import \{ useWhenGone \} from '\.\.\/shown'\r?\n/m, 'const useWhenGone = () => ({ back() {}, gone() {} });\n')
    .replace(/^import \{ shouldIgnorePanelPollError \} from '\.\/busyCode'\r?\n/m, 'const shouldIgnorePanelPollError = () => false;\n')
    .replace(/^import \{[^}]+\} from '\.\.\/api'\r?\n/m, 'class ApiError extends Error { constructor(s, c, m) { super(m); this.status = s; this.code = c; } }\nconst errorText = (e) => String(e);\nconst api = (...args) => globalThis.__pwApi(...args);\n')
    .replace(/^import \{[^}]+\} from '\.\.\/i18n'\r?\n/m, 'const t = (k) => k;\n')
    .replace(/^import \{ isCoarse \} from '\.\.\/components\/ui'\r?\n/m, 'const isCoarse = () => false;\n')
    .replace(/^import \{ AppLink \} from '\.\.\/components\/AppLink'\r?\n/m, 'const AppLink = (p) => React.createElement("a", p);\n')
    .replace(/^import \{[^}]+\} from '\.\/ansi'\r?\n/m, 'const ansiLines = (txt) => (txt || "").split("\\n").map((line) => [{ text: line }]);\nconst trimAnsiLines = (ls) => ls;\nconst uniformAnsiBg = () => undefined;\n')
    .replace(/^import \{[^}]+\} from '\.\/agyQuotaDialog'\r?\n/m, 'const readAgyQuotaLimitDialog = () => null;\n')
    .replace(/^import \{[^}]+\} from '\.\/noticeDialog'\r?\n/m, 'const readNoticeDialog = () => null;\n')
    .replace(/^import type \{[^}]+\} from '\.\/PaneTerminal'\r?\n/m, '')
    .replace(/^import \{[^}]+\} from '\.\/panelSteady'\r?\n/m, 'const rememberPanelScreen = () => {};\nconst sendPanelKeySteadily = async ({ send, digest }) => send({ digest });\n')
    .replace(/^import \{[^}]+\} from '\.\/panelTouchKeys'\r?\n/m, 'const TOUCH_KEYS = [{ id: "enter", label: "Enter" }];\nconst PanelTouchKeys = (p) => React.createElement("PanelTouchKeysStub", p);\n')
    .replace(/^import \{ claimPaneTerminal \} from '\.\/termViewKeep'\r?\n/m, 'const claimPaneTerminal = () => {};\n')
    .replace(/^import type \{ ScreenBlocker \} from '\.\/liveTerminalPolicy'\r?\n/m, '')

  // Minimal synchronous React hooks harness supporting state, refs, and effects.
  function createHarness() {
    let cursor = 0
    const states = []
    const refs = []
    const callbacks = []
    const effects = []
    const pendingEffects = []
    const hooks = {
      createElement: React.createElement,
      Fragment: React.Fragment,
      useState(init) {
        const idx = cursor++
        if (!(idx in states)) states[idx] = typeof init === 'function' ? init() : init
        const set = (next) => {
          states[idx] = typeof next === 'function' ? next(states[idx]) : next
        }
        return [states[idx], set]
      },
      useRef(init) {
        const idx = cursor++
        if (!(idx in refs)) refs[idx] = { current: init }
        return refs[idx]
      },
      useCallback(fn, deps) {
        const idx = cursor++
        const prev = callbacks[idx]
        if (prev && deps && prev.deps && deps.length === prev.deps.length && deps.every((d, i) => Object.is(d, prev.deps[i]))) {
          return prev.fn
        }
        callbacks[idx] = { fn, deps }
        return fn
      },
      useMemo: (fn) => fn(),
      useId: () => 'pw-id',
      useLayoutEffect: () => {},
      useEffect(fn, deps) {
        const idx = cursor++
        const prev = effects[idx]
        const changed = !prev || !deps || !prev.deps || deps.length !== prev.deps.length || deps.some((d, i) => !Object.is(d, prev.deps[i]))
        if (changed) {
          pendingEffects.push({ idx, fn, deps })
        }
      },
    }
    return {
      hooks,
      render(fn, props) {
        cursor = 0
        pendingEffects.length = 0
        const tree = fn(props)
        const toRun = pendingEffects.splice(0)
        for (const eff of toRun) {
          effects[eff.idx]?.cleanup?.()
          const cleanup = eff.fn()
          effects[eff.idx] = { deps: eff.deps, cleanup: typeof cleanup === 'function' ? cleanup : undefined }
        }
        return tree
      },
      cleanup() {
        for (const e of effects) e?.cleanup?.()
      },
    }
  }

  let pollCalls = 0
  globalThis.__pwApi = async (_method, path) => {
    if (path.endsWith('/panel-screen')) {
      pollCalls++
      return { text: 'ANSI fallback screen output', digest: 'dig-1', look: 'dig-1' }
    }
    return { text: 'ANSI fallback screen output', digest: 'dig-1', look: 'dig-1' }
  }
  const origDoc = globalThis.document
  globalThis.document = { hidden: false, addEventListener() {}, removeEventListener() {} }

  const harness = createHarness()
  globalThis.__pwReact = harness.hooks
  const panelMod = await import(toDataUrl(transpile(stubbedPanelSrc, true)))
  const { PanelWindow, preloadPaneTerminal, getLoadedPaneTerminal, __setPaneTerminalLoaderForTest } = panelMod

  const baseProps = {
    sid: 's-1',
    agent: 'claude',
    active: true,
    press: () => ({ pane: '%1' }),
    onSettled: () => {},
    toast: () => {},
    live: { canNotice: false },
    allowPty: true,
  }

  // 1a. Chunk still pending -> must render ANSI fallback view & poll screen, NEVER blank.
  let resolveSlow
  __setPaneTerminalLoaderForTest(
    () => new Promise((r) => { resolveSlow = r }),
    true,
  )
  const pendingTree = harness.render(PanelWindow, baseProps)
  const panelWinPending = findAll(pendingTree, (el) => el.props?.className?.includes('convo-panelwin'))
  assert.ok(panelWinPending.length > 0, 'while PaneTerminal chunk is loading, PanelWindow must render ANSI fallback view instead of blank')
  assert.ok(pollCalls >= 1, 'while PaneTerminal chunk is loading, PanelWindow must keep ANSI screen polling active')

  // 1b. Chunk load fails (offline / 404) -> automatically falls back (ptyFailed = true) & stays interactive.
  harness.cleanup()
  const hFail = createHarness()
  globalThis.__pwReact = hFail.hooks
  pollCalls = 0
  let failAttempts = 0
  __setPaneTerminalLoaderForTest(
    async () => {
      failAttempts++
      throw new Error('Failed to fetch dynamically imported module: PaneTerminal.js')
    },
    true,
  )
  hFail.render(PanelWindow, baseProps)
  await flushMicrotasks()
  assert.equal(failAttempts, 1, 'PanelWindow triggers dynamic import of PaneTerminal')
  assert.equal(getLoadedPaneTerminal(), null, 'failed import leaves cache empty')
  // Re-render after rejection sets ptyFailed = true: still renders ANSI fallback, does not retry infinitely on same pane.
  const failedTree = hFail.render(PanelWindow, baseProps)
  await flushMicrotasks()
  assert.equal(failAttempts, 1, 'failed chunk sets ptyFailed=true and stops retrying in a tight loop')
  assert.ok(
    findAll(failedTree, (el) => el.props?.className?.includes('convo-panelwin')).length > 0,
    'after PaneTerminal chunk fails, PanelWindow renders full ANSI fallback screen',
  )
  assert.ok(pollCalls >= 1, 'after PaneTerminal chunk fails, ANSI polling remains active')

  // Verify failed loader promise was cleared so a later retry (e.g., network restored) succeeds!
  const StubPaneTerminal = (props) => React.createElement('StubPaneTerminal', props)
  let okAttempts = 0
  __setPaneTerminalLoaderForTest(
    async () => {
      okAttempts++
      return { PaneTerminal: StubPaneTerminal }
    },
    false, // keep cache/loading state from previous failure to prove failed promise was cleared
  )
  const retried = await preloadPaneTerminal()
  assert.equal(retried, StubPaneTerminal, 'preloadPaneTerminal retries cleanly after an earlier offline rejection')
  assert.equal(okAttempts, 1)
  hFail.cleanup()

  // 1c. Chunk loads asynchronously -> smoothly transitions to PaneTerminal & caches for sync subsequent render.
  const hOk = createHarness()
  globalThis.__pwReact = hOk.hooks
  __setPaneTerminalLoaderForTest(
    () => Promise.resolve({ PaneTerminal: StubPaneTerminal }),
    true,
  )
  const beforeLoadTree = hOk.render(PanelWindow, baseProps)
  assert.ok(
    findAll(beforeLoadTree, (el) => el.props?.className?.includes('convo-panelwin')).length > 0,
    'initial render before chunk resolves displays ANSI view',
  )
  await flushMicrotasks()
  const afterLoadTree = hOk.render(PanelWindow, baseProps)
  const ptyEls = findAll(afterLoadTree, (el) => el.type === StubPaneTerminal)
  assert.equal(ptyEls.length, 1, 'once PaneTerminal chunk resolves, PanelWindow renders PaneTerminal')
  assert.equal(ptyEls[0].props.pane, '%1')
  assert.equal(getLoadedPaneTerminal(), StubPaneTerminal)

  // Subsequent fresh mount renders PaneTerminal synchronously on render #1 (0 flash)!
  const hCached = createHarness()
  globalThis.__pwReact = hCached.hooks
  const cachedTree = hCached.render(PanelWindow, baseProps)
  assert.equal(
    findAll(cachedTree, (el) => el.type === StubPaneTerminal).length,
    1,
    'cached PaneTerminal renders synchronously with zero flash on subsequent opens',
  )
  // 1d. P1-1 race regression: two queued keys pressed while PaneTerminal chunk is pending.
  // Chunk resolves mid-flight -> must wait for BOTH keys to finish before mounting PaneTerminal,
  // and if PaneTerminal later exhausts retries (onFallback x3), ANSI polling must resume cleanly!
  {
    const stubbedRaceSrc = panelSrc
      .replace(
        /^import \{[^}]+\} from 'react'\r?\n/m,
        'const React = { createElement: (...a) => globalThis.__pwReact.createElement(...a), Fragment: globalThis.__pwReact.Fragment };\n' +
          'const Fragment = React.Fragment;\n' +
          'const useCallback = (...a) => globalThis.__pwReact.useCallback(...a);\n' +
          'const useEffect = (...a) => globalThis.__pwReact.useEffect(...a);\n' +
          'const useId = (...a) => globalThis.__pwReact.useId(...a);\n' +
          'const useLayoutEffect = (...a) => globalThis.__pwReact.useLayoutEffect(...a);\n' +
          'const useMemo = (...a) => globalThis.__pwReact.useMemo(...a);\n' +
          'const useRef = (...a) => globalThis.__pwReact.useRef(...a);\n' +
          'const useState = (...a) => globalThis.__pwReact.useState(...a);\n',
      )
      // Realistic useWhenGone: immediately invokes gone(cb) on effect cleanup (mimicking shown.ts).
      .replace(/^import \{ useWhenGone \} from '\.\.\/shown'\r?\n/m, 'const useWhenGone = () => ({ back() {}, gone(fn) { fn(); } });\n')
      .replace(/^import \{ shouldIgnorePanelPollError \} from '\.\/busyCode'\r?\n/m, 'const shouldIgnorePanelPollError = () => false;\n')
      .replace(/^import \{[^}]+\} from '\.\.\/api'\r?\n/m, 'class ApiError extends Error { constructor(s, c, m) { super(m); this.status = s; this.code = c; } }\nglobalThis.__pwApiError = ApiError;\nconst errorText = (e) => String(e);\nconst api = (...args) => globalThis.__pwApi(...args);\n')
      .replace(/^import \{[^}]+\} from '\.\.\/i18n'\r?\n/m, 'const t = (k) => k;\n')
      .replace(/^import \{ isCoarse \} from '\.\.\/components\/ui'\r?\n/m, 'const isCoarse = () => false;\n')
      .replace(/^import \{ AppLink \} from '\.\.\/components\/AppLink'\r?\n/m, 'const AppLink = (p) => React.createElement("a", p);\n')
      .replace(/^import \{[^}]+\} from '\.\/ansi'\r?\n/m, 'const ansiLines = (txt) => (txt || "").split("\\n").map((line) => [{ text: line }]);\nconst trimAnsiLines = (ls) => ls;\nconst uniformAnsiBg = () => undefined;\n')
      .replace(/^import \{[^}]+\} from '\.\/agyQuotaDialog'\r?\n/m, 'const readAgyQuotaLimitDialog = () => null;\n')
      .replace(/^import \{[^}]+\} from '\.\/noticeDialog'\r?\n/m, 'const readNoticeDialog = () => null;\n')
      .replace(/^import type \{[^}]+\} from '\.\/PaneTerminal'\r?\n/m, '')
      .replace(/^import \{[^}]+\} from '\.\/panelSteady'\r?\n/m, 'const rememberPanelScreen = () => {};\nconst sendPanelKeySteadily = async ({ send, digest }) => send({ digest });\n')
      .replace(/^import \{[^}]+\} from '\.\/panelTouchKeys'\r?\n/m, 'const TOUCH_KEYS = [{ id: "enter", label: "Enter" }];\nconst PanelTouchKeys = (p) => React.createElement("PanelTouchKeysStub", p);\n')
      .replace(/^import \{ claimPaneTerminal \} from '\.\/termViewKeep'\r?\n/m, 'const claimPaneTerminal = () => {};\n')
      .replace(/^import type \{ ScreenBlocker \} from '\.\/liveTerminalPolicy'\r?\n/m, '')

    const hRace = createHarness()
    // Execute layout effects synchronously so at.current.shown tracks screen.digest.
    hRace.hooks.useLayoutEffect = hRace.hooks.useEffect
    globalThis.__pwReact = hRace.hooks

    const sentKeys = []
    const keyResolvers = []
    let racePollCalls = 0
    globalThis.__pwApi = async (_method, path, body) => {
      if (path.endsWith('/panel-screen')) {
        racePollCalls++
        return { text: 'ANSI screen', digest: 'dig-race', look: 'dig-race' }
      }
      if (path.endsWith('/panel')) {
        sentKeys.push(body.keys[0])
        return new Promise((r) => keyResolvers.push(r))
      }
      return {}
    }

    const raceMod = await import(toDataUrl(transpile(stubbedRaceSrc, true)))
    let resolveRaceChunk
    raceMod.__setPaneTerminalLoaderForTest(
      () => new Promise((r) => { resolveRaceChunk = r }),
      true,
    )

    const t0 = hRace.render(raceMod.PanelWindow, baseProps)
    await flushMicrotasks()
    const t1 = hRace.render(raceMod.PanelWindow, baseProps)
    const preEl = findAll(t1, (el) => el.type === 'pre' && el.props?.className === 'convo-panelwin-screen')[0]
    assert.ok(preEl, 'ANSI screen <pre> must be rendered before chunk arrives')

    // Press two keys rapidly while key #1 POST is still in flight.
    const mkEvt = (key) => ({
      key,
      altKey: false,
      metaKey: false,
      ctrlKey: false,
      shiftKey: false,
      keyCode: 0,
      nativeEvent: { isComposing: false },
      preventDefault() {},
      stopPropagation() {},
    })
    preEl.props.onKeyDown(mkEvt('ArrowDown'))
    preEl.props.onKeyDown(mkEvt('ArrowUp'))
    assert.deepEqual(sentKeys, ['down'], 'first key should be in flight, second queued')

    // Chunk arrives while key #1 is still in flight!
    resolveRaceChunk({ PaneTerminal: StubPaneTerminal })
    await flushMicrotasks()
    const midTree = hRace.render(raceMod.PanelWindow, baseProps)
    assert.equal(
      findAll(midTree, (el) => el.type === StubPaneTerminal).length,
      0,
      'P1-1: PanelWindow must wait for in-flight key queue to drain before switching to PaneTerminal',
    )

    // Complete key #1 -> key #2 must be dispatched (not dropped!).
    keyResolvers.shift()({ text: 'after down', digest: 'dig-2', look: 'dig-2' })
    await flushMicrotasks()
    assert.deepEqual(sentKeys, ['down', 'up'], 'P1-1: second queued key must NOT be dropped during async chunk arrival')

    // Complete key #2 -> queue drained -> re-render now hands over cleanly to PaneTerminal!
    keyResolvers.shift()({ text: 'after up', digest: 'dig-3', look: 'dig-3' })
    await flushMicrotasks()
    const ptyHandoverTree = hRace.render(raceMod.PanelWindow, baseProps)
    const ptyNode = findAll(ptyHandoverTree, (el) => el.type === StubPaneTerminal)[0]
    assert.ok(ptyNode, 'P1-1: once key queue drains, PanelWindow smoothly mounts PaneTerminal')

    // Simulate PTY exhausting retries (PTY_TRIES = 2 -> 3rd onFallback sets ptyFailed = true).
    const pollsBeforeFallback = racePollCalls
    ptyNode.props.onFallback()
    ptyNode.props.onFallback()
    ptyNode.props.onFallback()
    const fallbackTree = hRace.render(raceMod.PanelWindow, baseProps)
    await flushMicrotasks()
    assert.ok(
      findAll(fallbackTree, (el) => el.props?.className?.includes('convo-panelwin')).length > 0,
      'P1-1: after PTY retries exhaust, PanelWindow returns to ANSI view',
    )
    assert.ok(
      racePollCalls > pollsBeforeFallback,
      `P1-1: ANSI polling must resume after PTY fallback (before=${pollsBeforeFallback}, after=${racePollCalls})`,
    )
    hRace.cleanup()
  }

  // 1e. P2-2: continuous `busy` / `ssh_channels_busy` (using REAL shouldIgnorePanelPollError
  // from busyCode.ts) surfaces visible `panel.lost` after INITIAL_LOAD_TIMEOUT_MS on BOTH
  // normal and live panels while keeping polling alive, then clears once a read succeeds!
  {
    const busyCodeMod = await import(toDataUrl(transpile(readSrc('../src/terminal/busyCode.ts'))))
    globalThis.__pwShouldIgnore = busyCodeMod.shouldIgnorePanelPollError
    const busyPanelSrc = panelSrc
      .replace(
        /^import \{[^}]+\} from 'react'\r?\n/m,
        'const React = { createElement: (...a) => globalThis.__pwReact.createElement(...a), Fragment: globalThis.__pwReact.Fragment };\n' +
          'const Fragment = React.Fragment;\n' +
          'const useCallback = (...a) => globalThis.__pwReact.useCallback(...a);\n' +
          'const useEffect = (...a) => globalThis.__pwReact.useEffect(...a);\n' +
          'const useId = (...a) => globalThis.__pwReact.useId(...a);\n' +
          'const useLayoutEffect = (...a) => globalThis.__pwReact.useLayoutEffect(...a);\n' +
          'const useMemo = (...a) => globalThis.__pwReact.useMemo(...a);\n' +
          'const useRef = (...a) => globalThis.__pwReact.useRef(...a);\n' +
          'const useState = (...a) => globalThis.__pwReact.useState(...a);\n',
      )
      .replace(/^import \{ useWhenGone \} from '\.\.\/shown'\r?\n/m, 'const useWhenGone = () => ({ back() {}, gone(fn) { fn(); } });\n')
      .replace(/^import \{ shouldIgnorePanelPollError \} from '\.\/busyCode'\r?\n/m, 'const shouldIgnorePanelPollError = (...a) => globalThis.__pwShouldIgnore(...a);\n')
      .replace(/^import \{[^}]+\} from '\.\.\/api'\r?\n/m, 'class ApiError extends Error { constructor(s, c, m) { super(m); this.status = s; this.code = c; } }\nglobalThis.__pwApiError = ApiError;\nconst errorText = (e) => String(e);\nconst api = (...args) => globalThis.__pwApi(...args);\n')
      .replace(/^import \{[^}]+\} from '\.\.\/i18n'\r?\n/m, 'const t = (k) => k;\n')
      .replace(/^import \{ isCoarse \} from '\.\.\/components\/ui'\r?\n/m, 'const isCoarse = () => false;\n')
      .replace(/^import \{ AppLink \} from '\.\.\/components\/AppLink'\r?\n/m, 'const AppLink = (p) => React.createElement("a", p);\n')
      .replace(/^import \{[^}]+\} from '\.\/ansi'\r?\n/m, 'const ansiLines = (txt) => (txt || "").split("\\n").map((line) => [{ text: line }]);\nconst trimAnsiLines = (ls) => ls;\nconst uniformAnsiBg = () => undefined;\n')
      .replace(/^import \{[^}]+\} from '\.\/agyQuotaDialog'\r?\n/m, 'const readAgyQuotaLimitDialog = () => null;\n')
      .replace(/^import \{[^}]+\} from '\.\/noticeDialog'\r?\n/m, 'const readNoticeDialog = () => null;\n')
      .replace(/^import type \{[^}]+\} from '\.\/PaneTerminal'\r?\n/m, '')
      .replace(/^import \{[^}]+\} from '\.\/panelSteady'\r?\n/m, 'const rememberPanelScreen = () => {};\nconst sendPanelKeySteadily = async ({ send, digest }) => send({ digest });\n')
      .replace(/^import \{[^}]+\} from '\.\/panelTouchKeys'\r?\n/m, 'const TOUCH_KEYS = [{ id: "enter", label: "Enter" }];\nconst PanelTouchKeys = (p) => React.createElement("PanelTouchKeysStub", p);\n')
      .replace(/^import \{ claimPaneTerminal \} from '\.\/termViewKeep'\r?\n/m, 'const claimPaneTerminal = () => {};\n')
      .replace(/^import type \{ ScreenBlocker \} from '\.\/liveTerminalPolicy'\r?\n/m, '')

    const origSetTimeout = globalThis.setTimeout
    const origClearTimeout = globalThis.clearTimeout
    const timers = []
    let nextTimerId = 1
    globalThis.setTimeout = (fn, ms) => {
      const id = nextTimerId++
      timers.push({ id, fn, ms, cleared: false })
      return id
    }
    globalThis.clearTimeout = (id) => {
      const hit = timers.find((x) => x.id === id)
      if (hit) hit.cleared = true
    }

    try {
      const busyMod = await import(toDataUrl(transpile(busyPanelSrc, true)))
      busyMod.__setPaneTerminalLoaderForTest(async () => { throw new Error('chunk 404') }, true)

      for (const [label, props, errCode] of [
        ['normal panel + busy', { ...baseProps, live: undefined }, 'busy'],
        ['live panel + ssh_channels_busy', { ...baseProps, live: { canNotice: false } }, 'ssh_channels_busy'],
      ]) {
        timers.length = 0
        const hBusy = createHarness()
        globalThis.__pwReact = hBusy.hooks
        let recover = false
        globalThis.__pwApi = async () => {
          if (!recover) {
            throw new globalThis.__pwApiError(503, errCode, errCode)
          }
          return { text: 'RECOVERED_SCREEN', digest: 'dig-ok', look: 'dig-ok' }
        }
        assert.equal(busyCodeMod.shouldIgnorePanelPollError(false, errCode), true)
        hBusy.render(busyMod.PanelWindow, props)
        await flushMicrotasks()
        // Run 5 consecutive busy polls before 8000ms timeout: must stay ignored (not lost via fails >= 4).
        for (let i = 0; i < 5; i++) {
          const pt = [...timers].reverse().find((x) => !x.cleared && (x.ms === 800 || x.ms === 350))
          assert.ok(pt, `P2-2 (${label}): poll timer present before timeout`)
          pt.cleared = true
          await pt.fn()
          await flushMicrotasks()
        }
        const preTimeoutTree = hBusy.render(busyMod.PanelWindow, props)
        assert.equal(
          findAll(preTimeoutTree, (el) => el.type === 'span' && el.props?.role === 'status' && el.props?.children === 'panel.lost').length,
          0,
          `P2-2 (${label}): busy errors alone must not trip fails>=4 before 8000ms`,
        )
        const initTimeout = timers.find((x) => !x.cleared && x.ms === 8000)
        assert.ok(initTimeout, `P2-2 (${label}): must schedule 8000ms initial first-screen timeout`)
        initTimeout.fn()
        const timedOutTree = hBusy.render(busyMod.PanelWindow, props)
        const hasLostStatus = findAll(timedOutTree, (el) => el.type === 'span' && el.props?.role === 'status' && el.props?.children === 'panel.lost').length > 0
        assert.equal(hasLostStatus, true, `P2-2 (${label}): must visibly render panel.lost after 8000ms of busy polls`)

        // Background polling still running: trigger next poll timer with recovery enabled!
        recover = true
        const pollTimer = [...timers].reverse().find((x) => !x.cleared && (x.ms === 800 || x.ms === 350))
        assert.ok(pollTimer, `P2-2 (${label}): background polling timer must stay alive after timeout`)
        await pollTimer.fn()
        await flushMicrotasks()
        const recoveredTree = hBusy.render(busyMod.PanelWindow, props)
        const stillLost = findAll(recoveredTree, (el) => el.type === 'span' && el.props?.role === 'status' && el.props?.children === 'panel.lost').length > 0
        assert.equal(stillLost, false, `P2-2 (${label}): panel.lost clears immediately once first screen read succeeds`)
        hBusy.cleanup()
      }
    } finally {
      globalThis.setTimeout = origSetTimeout
      globalThis.clearTimeout = origClearTimeout
      delete globalThis.__pwShouldIgnore
      delete globalThis.__pwApiError
    }
  }

  hOk.cleanup()
  hCached.cleanup()
  resolveSlow?.({ PaneTerminal: StubPaneTerminal })
  globalThis.document = origDoc
  delete globalThis.__pwReact
  delete globalThis.__pwApi
  console.log('PASS 1: PanelWindow dynamic PaneTerminal loading, offline fallback, queue drain, busy timeout & cache')
}

// ============================================================================
// 2. i18n secondary locale (`en`) async injection, langLoadSeq race guard,
//    offline fallback & retry recovery
// ============================================================================
{
  const storage = new Map([['corral.lang', 'zh-CN']])
  const winListeners = new Map()
  const origLocalStorage = globalThis.localStorage
  const origNavigator = globalThis.navigator
  const origWindow = globalThis.window
  const origDocument = globalThis.document

  globalThis.localStorage = {
    getItem: (k) => storage.get(k) ?? null,
    setItem: (k, v) => storage.set(k, String(v)),
    removeItem: (k) => storage.delete(k),
  }
  Object.defineProperty(globalThis, 'navigator', {
    value: { language: 'zh-CN' },
    configurable: true,
  })
  globalThis.document = { documentElement: { lang: 'zh-CN' } }
  globalThis.window = {
    addEventListener(type, fn) {
      if (!winListeners.has(type)) winListeners.set(type, new Set())
      winListeners.get(type).add(fn)
    },
    removeEventListener(type, fn) {
      winListeners.get(type)?.delete(fn)
    },
    dispatchEvent(evt) {
      for (const fn of winListeners.get(evt.type) ?? []) fn(evt)
    },
  }

  const i18nMod = await import(toDataUrl(transpile(readSrc('../src/i18n.ts'))))
  const { t, setLang, getLang, subscribeLang, isLangLoaded, getI18nRev, __setEnLoaderForTest } = i18nMod

  // Confirm raw disk source (Node test mode) still loads complete en synchronously.
  setLang('en')
  assert.equal(isLangLoaded('en'), true)
  assert.equal(t('settings.title'), 'Settings')
  setLang('zh-CN')

  const syncEnSubset = {
    'app.name': 'Corral',
    'boot.unreachableTitle': 'Cannot reach server',
    'common.retry': 'Retry',
    'error.network': 'Cannot reach server. Check your connection and try again.',
    'nav.hosts': 'Hosts',
  }

  // 2a & 2b: Out-of-order en -> zh-CN race guard (stale en completion must NOT disrupt zh-CN).
  let resolveFirst
  let loadCalls = 0
  __setEnLoaderForTest(
    () => {
      loadCalls++
      return new Promise((r) => { resolveFirst = r })
    },
    syncEnSubset,
  )

  let notifications = 0
  const unsub = subscribeLang(() => notifications++)

  setLang('en')
  assert.equal(loadCalls, 1)
  assert.equal(notifications, 1, 'synchronous switch to en notifies once')
  assert.equal(t('error.network'), syncEnSubset['error.network'], 'sync English boot/error essential renders immediately')
  assert.equal(t('settings.title'), '设置', 'unloaded key falls back cleanly to zh before async chunk resolves')

  // Rapidly switch back to zh-CN before chunk #1 arrives.
  setLang('zh-CN')
  assert.equal(notifications, 2, 'synchronous switch back to zh-CN notifies once')
  assert.equal(getLang(), 'zh-CN')

  // Now stale chunk #1 arrives while active language is zh-CN!
  resolveFirst({ default: { 'settings.title': 'Settings', 'hosts.title': 'Hosts' } })
  await flushMicrotasks()
  assert.equal(getLang(), 'zh-CN', 'stale en load completion must not change active language')
  assert.equal(notifications, 2, 'stale en load completion must not fire spurious listener notification while on zh-CN')
  assert.equal(t('nav.hosts'), '主机')

  // 2c: Rapid en -> zh-CN -> en while single chunk is in flight -> exactly ONE async refresh notification.
  let resolveSecond
  let callsSecond = 0
  __setEnLoaderForTest(
    () => {
      callsSecond++
      return new Promise((r) => { resolveSecond = r })
    },
    syncEnSubset,
  )
  notifications = 0
  setLang('en')
  setLang('zh-CN')
  setLang('en')
  assert.equal(callsSecond, 1, 'in-flight en load is deduplicated across rapid toggles')
  assert.equal(notifications, 3, 'three synchronous toggles fire three immediate updates')

  resolveSecond({ default: { 'settings.title': 'Settings', 'hosts.title': 'Hosts' } })
  await flushMicrotasks()
  assert.equal(notifications, 4, 'only the latest seq triggers async refresh (no duplicate from superseded seq)')
  assert.equal(isLangLoaded('en'), true)
  assert.equal(t('settings.title'), 'Settings')

  // 2d: Offline fetch failure retains sync English essentials + zh fallback, and recovers on online retry.
  setLang('zh-CN')
  let offlineAttempts = 0
  __setEnLoaderForTest(
    async () => {
      offlineAttempts++
      if (offlineAttempts === 1) throw new Error('offline')
      return { default: { 'settings.title': 'Settings' } }
    },
    syncEnSubset,
  )
  notifications = 0
  setLang('en')
  await flushMicrotasks()
  assert.equal(offlineAttempts, 1)
  assert.equal(notifications, 1, 'failed chunk fetch must not fire extra refresh')
  assert.equal(isLangLoaded('en'), false, 'en remains unloaded after offline failure so retry is allowed')
  assert.equal(t('boot.unreachableTitle'), 'Cannot reach server', 'sync English essential still works offline')
  assert.equal(t('settings.title'), '设置', 'non-essential key falls back to zh offline')

  // Simulate network restored (`online` event): retries automatically and upgrades to full English!
  const revBeforeRecovery = getI18nRev()
  globalThis.window.dispatchEvent({ type: 'online' })
  await flushMicrotasks()
  assert.equal(offlineAttempts, 2, 'online event triggers automatic retry of failed en chunk')
  assert.equal(isLangLoaded('en'), true)
  assert.ok(getI18nRev() > revBeforeRecovery, 'P2-5: getI18nRev() increments when async dictionary merges')
  assert.equal(notifications, 2, 'recovery notifies subscribers to re-render with full English')
  assert.equal(t('settings.title'), 'Settings')

  // 2e (P2-4): `online` fires BEFORE the in-flight offline request rejects -> must schedule 1 compensating retry.
  setLang('zh-CN')
  let rejectInFlight
  let raceAttempts = 0
  __setEnLoaderForTest(
    () => {
      raceAttempts++
      if (raceAttempts === 1) {
        return new Promise((_res, rej) => { rejectInFlight = rej })
      }
      return Promise.resolve({ default: { 'settings.title': 'Settings' } })
    },
    syncEnSubset,
  )
  notifications = 0
  const revBeforeCompensate = getI18nRev()
  setLang('en')
  assert.equal(raceAttempts, 1)
  // Network comes back online BEFORE attempt #1 has rejected!
  globalThis.window.dispatchEvent({ type: 'online' })
  assert.equal(raceAttempts, 1, 'still awaiting in-flight attempt #1')
  // Now attempt #1 fails -> compensating attempt #2 must trigger automatically!
  rejectInFlight(new Error('offline timeout'))
  await flushMicrotasks(12)
  assert.equal(raceAttempts, 2, 'P2-4: compensating retry triggers once in-flight request rejects after early online event')
  assert.equal(isLangLoaded('en'), true)
  assert.ok(getI18nRev() > revBeforeCompensate, 'P2-5: getI18nRev() increments after compensating retry')
  assert.equal(t('settings.title'), 'Settings')
  assert.equal(notifications, 2, 'subscribers notified once compensating retry finishes')

  // 2f (P2-5): convoFolds.ts WeakMap cache invalidates when i18n-en finishes merging (getI18nRev bumps),
  // and Conversation.tsx wires getI18nRev() into both folds and RunningStatusBar useMemo dependencies.
  {
    const i18nDataUrl = toDataUrl(transpile(readSrc('../src/i18n.ts')))
    const loadWithDeps = (rel, deps = {}) => {
      let src = readSrc(rel)
      for (const [k, v] of Object.entries(deps)) {
        src = src.replaceAll(`'${k}'`, `'${v}'`).replaceAll(`"${k}"`, `"${v}"`)
      }
      return toDataUrl(transpile(src))
    }
    const activeStepUrl = loadWithDeps('../src/terminal/activeStep.ts')
    const rewindFilesUrl = loadWithDeps('../src/terminal/rewindFiles.ts')
    const shellCardUrl = loadWithDeps('../src/terminal/shellCard.ts')
    const stepFormatUrl = loadWithDeps('../src/terminal/stepFormat.ts')
    const convoItemsUrl = loadWithDeps('../src/terminal/convoItems.ts', {
      '../i18n': i18nDataUrl,
      './activeStep': activeStepUrl,
      './rewindFiles': rewindFilesUrl,
      './shellCard': shellCardUrl,
    })
    const workGroupUrl = loadWithDeps('../src/terminal/workGroup.ts', { './activeStep': activeStepUrl })
    const convoSearchUrl = loadWithDeps('../src/terminal/convoSearch.ts', {
      './convoItems': convoItemsUrl,
      './shellCard': shellCardUrl,
      './workGroup': workGroupUrl,
    })
    const convoFoldsUrl = loadWithDeps('../src/terminal/convoFolds.ts', {
      '../i18n': i18nDataUrl,
      './convoItems': convoItemsUrl,
      './convoSearch': convoSearchUrl,
      './stepFormat': stepFormatUrl,
    })
    const freshI18n = await import(i18nDataUrl)
    const { items: buildItems } = await import(convoItemsUrl)
    const { computeFolds } = await import(convoFoldsUrl)

    let resolveFoldEn
    freshI18n.__setEnLoaderForTest(() => new Promise((r) => { resolveFoldEn = r }), syncEnSubset)
    freshI18n.setLang('en')
    const sampleEntries = [
      { seq: 1, rev: 1, id: 'u1', role: 'user', ts: '2026-12-09T04:00:00Z', parts: [{ kind: 'text', text: 'first' }] },
      { seq: 2, rev: 1, id: 'a1', role: 'assistant', ts: '2026-12-09T04:00:01Z', parts: [{ kind: 'text', text: 'note 1' }] },
      { seq: 3, rev: 1, id: 't1', role: 'assistant', ts: '2026-12-09T04:00:02Z', parts: [{ kind: 'tool', tool: { id: 'tool_1', name: 'Read', title: 'app.tsx', done: true } }] },
      { seq: 4, rev: 1, id: 'a2', role: 'assistant', ts: '2026-12-09T04:00:03Z', parts: [{ kind: 'text', text: 'note 2' }] },
      { seq: 5, rev: 1, id: 't2', role: 'assistant', ts: '2026-12-09T04:00:04Z', parts: [{ kind: 'tool', tool: { id: 'tool_2', name: 'Read', title: 'i18n.ts', done: true } }] },
      { seq: 6, rev: 1, id: 'a3', role: 'assistant', ts: '2026-12-09T04:00:05Z', parts: [{ kind: 'text', text: 'final answer' }] },
      { seq: 7, rev: 1, id: 'u2', role: 'user', ts: '2026-12-09T04:01:00Z', parts: [{ kind: 'text', text: 'second' }] },
    ]
    const itemList = buildItems(sampleEntries)
    const beforeMerge = computeFolds(itemList, freshI18n.t, { foldLatest: false, lang: 'en', i18nRev: freshI18n.getI18nRev() })
    const beforeLabel = [...beforeMerge.at.values()][0]?.label
    assert.ok(beforeLabel && beforeLabel.includes('段说明'), `before async en merge, fold label falls back to zh: ${beforeLabel}`)

    resolveFoldEn({
      default: {
        'convo.n.read': 'Read {n} files',
        'convo.n.read1': 'Read 1 file',
        'convo.n.text': '{n} notes',
        'convo.n.text1': '1 note',
        'convo.listSep': ', ',
        'convo.fold.way': 'Steps',
      },
    })
    await flushMicrotasks()
    const afterMerge = computeFolds(itemList, freshI18n.t, { foldLatest: false, lang: 'en', i18nRev: freshI18n.getI18nRev() })
    const afterLabel = [...afterMerge.at.values()][0]?.label
    assert.equal(afterLabel, 'Read 2 files, 2 notes', `P2-5: after async en merge, convoFolds WeakMap must recompute English label; got ${afterLabel}`)

    const convoSrc = readSrc('../src/terminal/Conversation.tsx')
    assert.match(convoSrc, /cachedComputeFolds\(list,\s*foldLatest,\s*langKey,\s*i18nRev\),\s*\[list,\s*foldLatest,\s*langKey,\s*i18nRev\]/, 'P2-5: Conversation.tsx folds useMemo must depend on i18nRev')
    assert.match(convoSrc, /function cachedComputeFolds\([^)]*i18nRev\s*=\s*getI18nRev\(\)\)[\s\S]*?computeFolds\(list,\s*t,\s*\{\s*foldLatest,\s*lang,\s*i18nRev\s*\}\)/, 'P2-5: cachedComputeFolds must key WeakMap by i18nRev and forward i18nRev to computeFolds')
    assert.match(convoSrc, /resolveRunningBarInfo\([\s\S]*?\[list,\s*fallbackStartedAt,\s*agentSince,\s*agent,\s*waitingToolName,\s*lang,\s*i18nRev\]/, 'P2-5: Conversation.tsx RunningStatusBar useMemo must depend on i18nRev')
  }

  unsub()
  __setEnLoaderForTest(null)
  globalThis.localStorage = origLocalStorage
  if (origNavigator !== undefined) {
    Object.defineProperty(globalThis, 'navigator', { value: origNavigator, configurable: true })
  }
  globalThis.window = origWindow
  globalThis.document = origDocument
  console.log('PASS 2: i18n async en injection, langLoadSeq race guard, offline fallback, compensating retry & fold cache')
}

// ============================================================================
// 2b. P1-2 + P2-1 + P2-7: LoadFailed leaveGuard protection, SettingsDialog Ctrl+,
//     close handling while loading/failed, and sw.js HTML cache poisoning guard
// ============================================================================
{
  // P1-2 & P2-1: transpile lazyPages.tsx with stubbed leaveGuard & UI components.
  const lazySrc = readSrc('../src/pages/lazyPages.tsx')
  const stubbedLazySrc = lazySrc
    .replace(
      /^import \{[^}]+\} from 'react'\r?\n/m,
      'const React = { createElement: (...a) => globalThis.__lpReact.createElement(...a) };\n' +
        'const useEffect = (...a) => globalThis.__lpReact.useEffect(...a);\n' +
        'const useRef = (...a) => globalThis.__lpReact.useRef(...a);\n' +
        'const useState = (...a) => globalThis.__lpReact.useState(...a);\n',
    )
    .replace(/^import \{ hasActiveUploads \} from '\.\.\/api'\r?\n/m, 'const hasActiveUploads = () => globalThis.__lpGuard.uploads;\n')
    .replace(/^import \{ t \} from '\.\.\/i18n'\r?\n/m, 'const t = (k) => k;\n')
    .replace(
      /^import \{ activeReloadBlocker, hasTrackedDrafts, reloadPage \} from '\.\.\/leaveGuard'\r?\n/m,
      'const activeReloadBlocker = () => globalThis.__lpGuard.blocker;\nconst hasTrackedDrafts = () => globalThis.__lpGuard.drafts;\nconst reloadPage = () => { globalThis.__lpGuard.reloadPageCalls++; };\n',
    )
    .replace(/^import \{ hasActiveDownloads \} from '\.\.\/saveFile'\r?\n/m, 'const hasActiveDownloads = () => globalThis.__lpGuard.downloads;\n')
    .replace(/^import \{ termScheme, usePrefs \} from '\.\.\/prefs'\r?\n/m, 'const termScheme = () => ({ dark: false });\nconst usePrefs = () => ({});\n')
    .replace(
      /^import \{ Confirm, Dialog \} from '\.\.\/components\/ui'\r?\n/m,
      'const Confirm = (p) => React.createElement("ConfirmStub", p);\nconst Dialog = (p) => React.createElement("DialogStub", p);\n',
    )
    .replace(/^import \{ chromeVars \} from '\.\.\/terminal\/themes'\r?\n/m, 'const chromeVars = () => ({});\n')
    .replace("() => import('./Settings')", '() => globalThis.__lpSettingsImport()')

  function createSimpleHarness() {
    let c = 0
    const states = []
    const refs = []
    const effects = []
    const pendingEffects = []
    return {
      hooks: {
        createElement: React.createElement,
        useState(init) {
          const i = c++
          if (!(i in states)) states[i] = typeof init === 'function' ? init() : init
          return [states[i], (n) => { states[i] = typeof n === 'function' ? n(states[i]) : n }]
        },
        useRef(init) {
          const i = c++
          if (!(i in refs)) refs[i] = { current: init }
          return refs[i]
        },
        useEffect(fn, deps) {
          const i = c++
          const prev = effects[i]
          const changed = !prev || !deps || !prev.deps || deps.some((d, k) => !Object.is(d, prev.deps[k]))
          if (changed) pendingEffects.push({ i, fn, deps })
        },
      },
      render(fn, props) {
        c = 0
        pendingEffects.length = 0
        const tree = fn(props)
        for (const e of pendingEffects.splice(0)) {
          effects[e.i]?.cleanup?.()
          const cl = e.fn()
          effects[e.i] = { deps: e.deps, cleanup: typeof cl === 'function' ? cl : undefined }
        }
        return tree
      },
    }
  }

  const origLocation = globalThis.location
  let nativeReloadCalls = 0
  globalThis.location = { reload: () => { nativeReloadCalls++ } }
  globalThis.__lpGuard = { drafts: true, blocker: null, uploads: false, downloads: false, reloadPageCalls: 0 }
  globalThis.__lpSettingsImport = () => new Promise(() => {})

  const hLF = createSimpleHarness()
  globalThis.__lpReact = hLF.hooks
  const lazyMod = await import(toDataUrl(transpile(stubbedLazySrc, true)))

  // P1-2a: With tracked drafts (e.g. HostEdit alwaysConfirm), LoadFailed reload MUST open Confirm, NOT bypass leaveGuard!
  const lf1 = hLF.render(lazyMod.LoadFailed, {})
  const reloadBtn = findAll(lf1, (el) => el.type === 'button')[0]
  reloadBtn.props.onClick()
  assert.equal(globalThis.__lpGuard.reloadPageCalls, 0, 'P1-2: must not call reloadPage() directly when drafts exist')
  assert.equal(nativeReloadCalls, 0, 'P1-2: must not call location.reload() directly when drafts exist')
  const lfConfirm = hLF.render(lazyMod.LoadFailed, {})
  const confirmEl = findAll(lfConfirm, (el) => el.type?.name === 'Confirm')[0]
  assert.ok(confirmEl, 'P1-2: clicking reload with unsaved drafts must show Confirm dialog')
  assert.equal(confirmEl.props.title, 'settings.unsavedTitle', 'draft confirm uses unsavedTitle')
  assert.equal(confirmEl.props.body, 'settings.unsavedBody', 'draft confirm uses unsavedBody')
  confirmEl.props.onConfirm()
  assert.equal(globalThis.__lpGuard.reloadPageCalls, 1, 'P1-2: confirming reload proceeds via reloadPage()')

  // P1-2a2: With active blocker (e.g. upload/download/plain-terminal/dictation) and NO drafts, uses active-work copy!
  globalThis.__lpGuard = { drafts: false, blocker: 'transfer', uploads: true, downloads: false, reloadPageCalls: 0 }
  const hLFAct = createSimpleHarness()
  globalThis.__lpReact = hLFAct.hooks
  const lfAct1 = hLFAct.render(lazyMod.LoadFailed, {})
  findAll(lfAct1, (el) => el.type === 'button')[0].props.onClick()
  const lfActConfirm = hLFAct.render(lazyMod.LoadFailed, {})
  const actConfirmEl = findAll(lfActConfirm, (el) => el.type?.name === 'Confirm')[0]
  assert.ok(actConfirmEl, 'P1-2: active transfer must show Confirm dialog')
  assert.equal(actConfirmEl.props.title, 'app.reloadActiveTitle', 'active blocker confirm uses reloadActiveTitle')
  assert.equal(actConfirmEl.props.body, 'app.reloadActiveBody', 'active blocker confirm uses reloadActiveBody')

  // P1-2b: With no drafts or active blockers, LoadFailed calls native location.reload() without allowLeave()
  // so browser beforeunload still protects open terminals when confirmLeave is enabled.
  globalThis.__lpGuard = { drafts: false, blocker: null, uploads: false, downloads: false, reloadPageCalls: 0 }
  const hLF2 = createSimpleHarness()
  globalThis.__lpReact = hLF2.hooks
  const lfClean = hLF2.render(lazyMod.LoadFailed, {})
  findAll(lfClean, (el) => el.type === 'button')[0].props.onClick()
  assert.equal(nativeReloadCalls, 1, 'P1-2: clean LoadFailed calls location.reload()')
  assert.equal(globalThis.__lpGuard.reloadPageCalls, 0, 'P1-2: clean LoadFailed does not bypass beforeunload via allowLeave()')

  // P2-1: SettingsDialog while loading AND on the exact 1-frame handoff render (module resolves
  // + closeRequestNonce increments in the same render) handles Ctrl+, without swallowing!
  let resolveSettingsMod
  globalThis.__lpSettingsImport = () => new Promise((r) => { resolveSettingsMod = r })
  const hDlg = createSimpleHarness()
  globalThis.__lpReact = hDlg.hooks
  let dlgClosed = 0
  const InnerSettingsStub = (p) => React.createElement('InnerSettingsStub', p)
  const dlgProps = { initialCat: 'general', initialSub: null, initialFocusItem: null, targetNonce: 1, closeRequestNonce: 0, onClose: () => { dlgClosed++ } }
  const dlgLoading = hDlg.render(lazyMod.SettingsDialog, dlgProps)
  assert.ok(findAll(dlgLoading, (el) => el.type?.name === 'Dialog').length === 1, 'P2-1: SettingsDialog shows dismissible Dialog while loading')
  // Resolve module AND bump closeRequestNonce in the exact same commit!
  resolveSettingsMod({ SettingsDialog: InnerSettingsStub })
  await flushMicrotasks()
  hDlg.render(lazyMod.SettingsDialog, { ...dlgProps, closeRequestNonce: 1 })
  assert.equal(dlgClosed, 1, 'P2-1: handoff-frame Ctrl+, closeRequestNonce must NOT be swallowed')
  // Once inner is committed, subsequent closeRequestNonce delegates to inner (outer does not bypass dirty check).
  hDlg.render(lazyMod.SettingsDialog, { ...dlgProps, closeRequestNonce: 2 })
  assert.equal(dlgClosed, 1, 'P2-1: after inner SettingsDialog is committed, outer delegates closeRequestNonce to inner')

  globalThis.location = origLocation
  delete globalThis.__lpReact
  delete globalThis.__lpGuard
  delete globalThis.__lpSettingsImport

  // P2-7: sw.js must never cache or serve HTML fallback responses under /assets/
  const swSrc = readSrc('../public/sw.js')
  const cacheStore = new Map()
  const fakeCache = {
    async match(req) { return cacheStore.get(typeof req === 'string' ? req : req.url) },
    async put(req, res) { cacheStore.set(typeof req === 'string' ? req : req.url, res) },
    async delete(req) { return cacheStore.delete(typeof req === 'string' ? req : req.url) },
  }
  const listeners = new Map()
  let swFetchCalls = 0
  let serveHtml = true
  const sandbox = {
    URL,
    location: { origin: 'https://corral.example' },
    caches: { async open() { return fakeCache } },
    fetch: async () => {
      swFetchCalls++
      const ct = serveHtml ? 'text/html; charset=utf-8' : 'application/javascript; charset=utf-8'
      const body = serveHtml ? '<!doctype html><html></html>' : 'export default 42'
      return {
        ok: true,
        headers: { get: (k) => (k.toLowerCase() === 'content-type' ? ct : null) },
        body,
        clone() { return { ...this } },
      }
    },
    self: {
      addEventListener(type, fn) { listeners.set(type, fn) },
      skipWaiting: async () => {},
      clients: { claim: async () => {} },
      navigator: { language: 'zh-CN' },
    },
  }
  vm.runInNewContext(swSrc, sandbox, { filename: 'sw.js' })
  const onFetch = listeners.get('fetch')
  const runSwFetch = async (url) => {
    let responsePromise = null
    onFetch({
      request: { method: 'GET', url, mode: 'cors' },
      respondWith(p) { responsePromise = p },
    })
    return await responsePromise
  }
  const r1 = await runSwFetch('https://corral.example/assets/chunk-abc.js')
  assert.equal(r1.headers.get('content-type').includes('text/html'), true)
  assert.equal(cacheStore.size, 0, 'P2-7: sw.js must NOT cache text/html fallback under /assets/')
  serveHtml = false
  const r2 = await runSwFetch('https://corral.example/assets/chunk-abc.js')
  assert.equal(swFetchCalls, 2, 'P2-7: subsequent request after HTML fallback re-fetches from network')
  assert.equal(r2.headers.get('content-type').includes('javascript'), true)
  assert.equal(cacheStore.size, 1, 'P2-7: valid JS response is cached normally')
  console.log('PASS 2b: LoadFailed leaveGuard confirm, SettingsDialog Ctrl+, close, and sw.js HTML cache guard')
}

// ============================================================================
// 3. Isolated production Vite build & bundle-split verification
// ============================================================================
{
  // P1-3: portable unique temp directory (resolve relative env paths to absolute before passing to Vite).
  const tmpRoot = process.env.CORRAL_BUILD_VERIFY_TMP ? resolve(process.env.CORRAL_BUILD_VERIFY_TMP) : tmpdir()
  const viteBin = join(webDir, 'node_modules/.bin/vite')
  let outDir = ''
  try {
    outDir = mkdtempSync(join(tmpRoot, 'corral-step6-build-'))
    const res = spawnSync(viteBin, ['build', '--outDir', outDir], {
      cwd: webDir,
      env: { ...process.env, NODE_OPTIONS: '--max-old-space-size=2048' },
      encoding: 'utf8',
    })
    if (res.status !== 0) {
      console.error(res.stdout)
      console.error(res.stderr)
      assert.fail(`isolated vite build failed with exit code ${res.status}`)
    }

    const assetsDir = join(outDir, 'assets')
    const assetFiles = readdirSync(assetsDir)
    const indexJsName = assetFiles.find((f) => /^index-[A-Za-z0-9_-]+\.js$/.test(f))
    const indexCssName = assetFiles.find((f) => /^index-[A-Za-z0-9_-]+\.css$/.test(f))
    const i18nEnJsName = assetFiles.find((f) => /^i18n-en-[A-Za-z0-9_-]+\.js$/.test(f))
    assert.ok(indexJsName, 'expected entry assets/index-*.js')
    assert.ok(indexCssName, 'expected entry assets/index-*.css')
    assert.ok(i18nEnJsName, `expected dedicated assets/i18n-en-*.js chunk (found: ${assetFiles.filter((f) => f.includes('i18n')).join(', ')})`)

    const indexJs = readFileSync(join(assetsDir, indexJsName), 'utf8')
    const indexCss = readFileSync(join(assetsDir, indexCssName), 'utf8')
    const i18nEnJs = readFileSync(join(assetsDir, i18nEnJsName), 'utf8')

    // ① @xterm/* and xterm.css completely out of main entry bundle.
    for (const marker of ['xterm-accessibility-tree', 'xterm-char-measure-element', 'xterm-decoration-overview-ruler', 'Unicode11Addon', 'WebglAddon']) {
      assert.equal(indexJs.includes(marker), false, `entry ${indexJsName} must NOT contain @xterm marker "${marker}"`)
    }
    assert.equal(indexCss.includes('.xterm-helpers'), false, `entry ${indexCssName} must NOT contain .xterm-helpers`)
    assert.equal(indexCss.includes('.xterm-screen'), false, `entry ${indexCssName} must NOT contain .xterm-screen`)

    const asyncCssFiles = assetFiles.filter((f) => f.endsWith('.css') && f !== indexCssName)
    assert.ok(asyncCssFiles.length >= 1, 'expected xterm.css in a separate async CSS chunk')
    const asyncCssCombined = asyncCssFiles.map((f) => readFileSync(join(assetsDir, f), 'utf8')).join('\n')
    assert.ok(asyncCssCombined.includes('.xterm-helpers'), 'async terminal CSS chunk must contain .xterm-helpers')
    assert.ok(asyncCssCombined.includes('.xterm-screen'), 'async terminal CSS chunk must contain .xterm-screen')

    // ② Full English dictionary split into i18n-en-*.js, while sync essentials stay inline in index-*.js.
    assert.ok(
      i18nEnJs.includes('Helper daemon (corrald) is running for faster updates'),
      `${i18nEnJsName} must contain bulk English dictionary strings`,
    )
    assert.equal(
      indexJs.includes('Helper daemon (corrald) is running for faster updates'),
      false,
      `entry ${indexJsName} must NOT inline bulk non-essential English dictionary strings`,
    )
    assert.ok(
      indexJs.includes('Cannot reach server') || indexJs.includes('Unable to reach') || indexJs.includes('Reconnecting'),
      `entry ${indexJsName} must retain sync English boot/error essentials`,
    )
    // P2-3: auth / setup / invite / 2FA / LoadFailed confirm English strings remain inline for cold English pages.
    for (const needle of ['Two-step sign-in', 'New password', 'Saved as {name}.', 'Discard unsaved changes?', 'Interrupt active work and reload?']) {
      assert.ok(indexJs.includes(needle), `entry ${indexJsName} must retain sync English essential "${needle}" (P2-3)`)
    }
    // P2-6: vite.config.ts loader hook regex tolerates CRLF line endings.
    const viteCfgSrc = readSrc('../vite.config.ts')
    assert.match(viteCfgSrc, /\\r\?\\n/, 'P2-6: vite.config.ts split-i18n-en marker must tolerate CRLF')

    // Lazy route chunks emitted independently.
    const requiredChunks = ['Admin', 'Settings', 'Subscriptions', 'Keys', 'Hosts', 'HostEdit', 'HostDiagnostics', 'TwoStep', 'Auth', 'Terminal', 'PaneTerminal', 'Recordings']
    for (const prefix of requiredChunks) {
      const rx = new RegExp(`^${prefix}-[A-Za-z0-9_-]+\\.js$`)
      assert.ok(assetFiles.some((f) => rx.test(f)), `expected independent lazy route chunk ${prefix}-*.js`)
    }

    // ③ Exact size comparison against pre-Step-6 baseline.
    const toKiB = (bytes) => (bytes / 1024).toFixed(2)
    const sizeOf = (p) => statSync(p).size
    const indexJsRaw = sizeOf(join(assetsDir, indexJsName))
    const indexJsBr = sizeOf(join(assetsDir, indexJsName + '.br'))
    const indexCssRaw = sizeOf(join(assetsDir, indexCssName))
    const indexCssBr = sizeOf(join(assetsDir, indexCssName + '.br'))
    const i18nEnRaw = sizeOf(join(assetsDir, i18nEnJsName))
    const i18nEnBr = sizeOf(join(assetsDir, i18nEnJsName + '.br'))

    let totalJsRaw = 0
    let totalJsBr = 0
    let totalCssRaw = 0
    let totalCssBr = 0
    for (const f of assetFiles) {
      if (f.endsWith('.js')) {
        totalJsRaw += sizeOf(join(assetsDir, f))
        totalJsBr += assetFiles.includes(f + '.br') ? sizeOf(join(assetsDir, f + '.br')) : sizeOf(join(assetsDir, f))
      } else if (f.endsWith('.css')) {
        totalCssRaw += sizeOf(join(assetsDir, f))
        totalCssBr += assetFiles.includes(f + '.br') ? sizeOf(join(assetsDir, f + '.br')) : sizeOf(join(assetsDir, f))
      }
    }

    const BASE_JS_RAW_KIB = 4123.24
    const BASE_JS_BR_KIB = 883.90
    const BASE_CSS_RAW_KIB = 679.00
    const BASE_CSS_BR_KIB = 88.51

    const savedJsRawKiB = BASE_JS_RAW_KIB - indexJsRaw / 1024
    const savedJsBrKiB = BASE_JS_BR_KIB - indexJsBr / 1024
    assert.ok(savedJsRawKiB > 1000, `expected > 1000 KiB raw reduction in index-*.js, got ${savedJsRawKiB.toFixed(2)} KiB`)
    assert.ok(savedJsBrKiB > 180, `expected > 180 KiB Brotli reduction in index-*.js, got ${savedJsBrKiB.toFixed(2)} KiB`)

    console.log('PASS 3: Isolated production Vite build & bundle-split verification')
    console.log('--- Bundle Size Report (Step 6) ---')
    console.log(
      `index.js : ${toKiB(indexJsRaw)} KiB raw (baseline ${BASE_JS_RAW_KIB} KiB, delta -${savedJsRawKiB.toFixed(2)} KiB / -${((savedJsRawKiB / BASE_JS_RAW_KIB) * 100).toFixed(1)}%) | ` +
        `${toKiB(indexJsBr)} KiB br (baseline ${BASE_JS_BR_KIB} KiB, delta -${savedJsBrKiB.toFixed(2)} KiB / -${((savedJsBrKiB / BASE_JS_BR_KIB) * 100).toFixed(1)}%)`,
    )
    console.log(
      `index.css: ${toKiB(indexCssRaw)} KiB raw (baseline ${BASE_CSS_RAW_KIB} KiB, delta ${(indexCssRaw / 1024 - BASE_CSS_RAW_KIB).toFixed(2)} KiB) | ` +
        `${toKiB(indexCssBr)} KiB br (baseline ${BASE_CSS_BR_KIB} KiB, delta ${(indexCssBr / 1024 - BASE_CSS_BR_KIB).toFixed(2)} KiB)`,
    )
    console.log(`i18n-en  : ${toKiB(i18nEnRaw)} KiB raw | ${toKiB(i18nEnBr)} KiB br (${i18nEnJsName})`)
    console.log(`async css: ${asyncCssFiles.map((f) => `${f} (${toKiB(sizeOf(join(assetsDir, f)))} KiB raw / ${toKiB(sizeOf(join(assetsDir, f + '.br')))} KiB br)`).join(', ')}`)
    console.log(`total JS : ${toKiB(totalJsRaw)} KiB raw | ${toKiB(totalJsBr)} KiB br`)
    console.log(`total CSS: ${toKiB(totalCssRaw)} KiB raw | ${toKiB(totalCssBr)} KiB br`)
  } finally {
    if (outDir) rmSync(outDir, { recursive: true, force: true })
  }
}

console.log('test-perf-step6: ALL PASSED')
