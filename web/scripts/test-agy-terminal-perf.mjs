// Unit + behavioral + contract tests for Antigravity terminal performance & UX fixes:
// 1. termViewKeep.ts: SGR hover classifier, mouse/focus report classifier, hover coalescer
// 2. PanelWindow.tsx: live.main skips wasted panel-screen polling while PaneTerminal chunk loads,
//    and falls back to ANSI polling if chunk load rejects
// 3. PaneTerminal.tsx, Terminal.tsx, Conversation.tsx, conversation.ts, AgentsChat.tsx wiring

import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
globalThis.__TEST_REACT__ = React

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

const hoverMod = await import(toDataUrl(transpile(readSrc('../src/terminal/termViewKeep.ts'))))
const { isNoButtonHoverMouseReport, isTerminalMouseOrFocusReport, createHoverMouseCoalescer } = hoverMod

// ============================================================================
// 1. isNoButtonHoverMouseReport
// ============================================================================
{
  // Plain no-button motion (btn=35) and with Shift(4)/Alt(8)/Ctrl(16) modifiers
  for (const btn of [35, 39, 43, 47, 51, 55, 59, 63]) {
    assert.equal(isNoButtonHoverMouseReport(`\x1b[<${btn};42;12M`), true, `btn=${btn} must classify as no-button hover`)
  }
  // Clicks (press & release), drags (32..34 + modifiers), wheel (64..67 + modifiers) -> false
  for (const seq of [
    '\x1b[<0;10;20M',
    '\x1b[<0;10;20m',
    '\x1b[<1;10;20M',
    '\x1b[<2;10;20M',
    '\x1b[<3;10;20M',
    '\x1b[<35;10;20m',
    '\x1b[<32;10;20M',
    '\x1b[<33;10;20M',
    '\x1b[<34;10;20M',
    '\x1b[<36;10;20M',
    '\x1b[<41;10;20M',
    '\x1b[<50;10;20M',
    '\x1b[<64;10;20M',
    '\x1b[<65;10;20M',
    '\x1b[<66;10;20M',
    '\x1b[<67;10;20M',
    '\x1b[<68;10;20M',
    '\x1b[<99;10;20M',
    '\x1b[<35;1;1M\x1b[<35;2;2M',
    '\x1b[A',
    '\x1b',
    '\r',
    'a',
    '',
  ]) {
    assert.equal(isNoButtonHoverMouseReport(seq), false, `${JSON.stringify(seq)} must NOT classify as no-button hover`)
  }
}

// ============================================================================
// 2. isTerminalMouseOrFocusReport
// ============================================================================
{
  for (const seq of [
    '\x1b[<35;10;20M',
    '\x1b[<0;10;20M',
    '\x1b[<0;10;20m',
    '\x1b[<64;10;20M',
    '\x1b[<35;1;1M\x1b[<35;2;2M',
    '\x1b[M !#',
    '\x1b[32;10;20M',
    '\x1b[I',
    '\x1b[O',
  ]) {
    assert.equal(isTerminalMouseOrFocusReport(seq), true, `${JSON.stringify(seq)} must classify as mouse/focus report`)
  }
  for (const seq of ['\x1b', '\x1b[A', '\x1b[1;5C', '\r', '\x03', '\x7f', 'y', 'hello', '']) {
    assert.equal(isTerminalMouseOrFocusReport(seq), false, `${JSON.stringify(seq)} must NOT classify as mouse/focus report`)
  }
}

// ============================================================================
// 3. createHoverMouseCoalescer
// ============================================================================
{
  let fakeNow = 1000
  const sent = []
  const c = createHoverMouseCoalescer((d) => sent.push(d), 40, () => fakeNow)

  // First hover sends immediately; duplicate coordinate at >= interval is deduped.
  c.pushHover('\x1b[<35;1;1M')
  assert.deepEqual(sent, ['\x1b[<35;1;1M'])
  fakeNow += 50
  c.pushHover('\x1b[<35;1;1M')
  assert.deepEqual(sent, ['\x1b[<35;1;1M'], 'identical consecutive hover must be skipped')

  // Rapid burst within interval coalesces to the latest coordinate only.
  fakeNow += 50
  c.pushHover('\x1b[<35;2;2M')
  assert.deepEqual(sent, ['\x1b[<35;1;1M', '\x1b[<35;2;2M'])
  fakeNow += 5
  c.pushHover('\x1b[<35;3;3M')
  fakeNow += 5
  c.pushHover('\x1b[<35;4;4M')
  fakeNow += 5
  c.pushHover('\x1b[<35;5;5M')
  assert.equal(sent.length, 2, 'burst hovers within interval must coalesce behind timer')

  await new Promise((r) => setTimeout(r, 60))
  assert.deepEqual(sent, ['\x1b[<35;1;1M', '\x1b[<35;2;2M', '\x1b[<35;5;5M'], 'trailing timer must emit latest hover only')

  // flushBeforeNonHover cancels pending hover and clears dedup memory.
  fakeNow += 5
  c.pushHover('\x1b[<35;6;6M')
  c.flushBeforeNonHover()
  await new Promise((r) => setTimeout(r, 60))
  assert.equal(sent.length, 3, 'flushBeforeNonHover must cancel queued hover')

  // Moving back to previously emitted coordinate after a non-hover click/key must send.
  fakeNow += 100
  c.pushHover('\x1b[<35;5;5M')
  assert.deepEqual(sent, ['\x1b[<35;1;1M', '\x1b[<35;2;2M', '\x1b[<35;5;5M', '\x1b[<35;5;5M'])

  // dispose cancels pending timer cleanly.
  fakeNow += 5
  c.pushHover('\x1b[<35;9;9M')
  c.dispose()
  await new Promise((r) => setTimeout(r, 60))
  assert.equal(sent.length, 4, 'dispose must cancel queued hover')
}

// ============================================================================
// 4. PanelWindow: live.main skips panel-screen polling while PaneTerminal chunk loads,
//    and falls back to ANSI polling if chunk load rejects
// ============================================================================
{
  const panelSrc = readSrc('../src/terminal/PanelWindow.tsx')
  const stubbedPanelSrc = panelSrc
    .replace(
      /^import \{[^}]+\} from 'react'\r?\n/m,
      'const React = { createElement: (...a) => globalThis.__tpReact.createElement(...a), Fragment: globalThis.__tpReact.Fragment };\n' +
        'const Fragment = React.Fragment;\n' +
        'const useCallback = (...a) => globalThis.__tpReact.useCallback(...a);\n' +
        'const useEffect = (...a) => globalThis.__tpReact.useEffect(...a);\n' +
        'const useId = (...a) => globalThis.__tpReact.useId(...a);\n' +
        'const useLayoutEffect = (...a) => globalThis.__tpReact.useLayoutEffect(...a);\n' +
        'const useMemo = (...a) => globalThis.__tpReact.useMemo(...a);\n' +
        'const useRef = (...a) => globalThis.__tpReact.useRef(...a);\n' +
        'const useState = (...a) => globalThis.__tpReact.useState(...a);\n',
    )
    .replace(/^import \{ useWhenGone \} from '\.\.\/shown'\r?\n/m, 'const useWhenGone = () => ({ back() {}, gone(fn) { fn(); } });\n')
    .replace(/^import \{ shouldIgnorePanelPollError \} from '\.\/busyCode'\r?\n/m, 'const shouldIgnorePanelPollError = () => false;\n')
    .replace(/^import \{[^}]+\} from '\.\.\/api'\r?\n/m, 'class ApiError extends Error { constructor(s, c, m) { super(m); this.status = s; this.code = c; } }\nconst errorText = (e) => String(e);\nconst api = (...args) => globalThis.__tpApi(...args);\n')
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

  const origDoc = globalThis.document
  globalThis.document = { hidden: false, addEventListener() {}, removeEventListener() {} }
  globalThis.__tpReact = { createElement: React.createElement, Fragment: React.Fragment }
  const panelMod = await import(toDataUrl(transpile(stubbedPanelSrc, true)))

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
        return [states[idx], (n) => { states[idx] = typeof n === 'function' ? n(states[idx]) : n }]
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
      useId: () => 'tp-id',
      useLayoutEffect: () => {},
      useEffect(fn, deps) {
        const idx = cursor++
        const prev = effects[idx]
        const changed = !prev || !deps || !prev.deps || deps.length !== prev.deps.length || deps.some((d, i) => !Object.is(d, prev.deps[i]))
        if (changed) pendingEffects.push({ idx, fn, deps })
      },
    }
    return {
      hooks,
      render(props) {
        cursor = 0
        pendingEffects.length = 0
        const tree = panelMod.PanelWindow(props)
        for (const eff of pendingEffects.splice(0)) {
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

  function findAll(node, pred, out = []) {
    if (!node || typeof node !== 'object') return out
    if (Array.isArray(node)) {
      for (const c of node) findAll(c, pred, out)
      return out
    }
    if (pred(node)) out.push(node)
    if (node.props?.children) findAll(node.props.children, pred, out)
    return out
  }

  let pollCalls = 0
  globalThis.__tpApi = async (_method, path) => {
    if (path.endsWith('/panel-screen')) pollCalls++
    return { text: 'ANSI screen', digest: 'd1', look: 'd1' }
  }

  const StubPaneTerminal = (p) => React.createElement('StubPaneTerminal', p)
  const mainProps = {
    sid: 's-1',
    agent: 'agy',
    active: true,
    allowPty: true,
    press: () => ({ pane: '%1' }),
    onSettled: () => {},
    toast: () => {},
    live: { main: true },
  }

  // 4a. While PaneTerminal chunk is pending on live.main, ZERO panel-screen SSH calls fire.
  let resolveChunk
  panelMod.__setPaneTerminalLoaderForTest(
    () => new Promise((r) => { resolveChunk = r }),
    true,
  )
  const hMain = createHarness()
  globalThis.__tpReact = hMain.hooks
  hMain.render(mainProps)
  await Promise.resolve()
  assert.equal(pollCalls, 0, 'live.main must NOT fire wasted panel-screen exec while PaneTerminal chunk is loading')

  // Once chunk resolves, PaneTerminal mounts with still 0 panel-screen calls.
  resolveChunk({ PaneTerminal: StubPaneTerminal })
  await Promise.resolve()
  await Promise.resolve()
  const mountedTree = hMain.render(mainProps)
  assert.equal(findAll(mountedTree, (el) => el.type === StubPaneTerminal).length, 1, 'live.main mounts PaneTerminal once chunk resolves')
  assert.equal(pollCalls, 0, 'live.main transitions cleanly to PaneTerminal with 0 panel-screen calls')
  hMain.cleanup()

  // 4b. If PaneTerminal chunk load fails on live.main, ANSI panel-screen polling starts as fallback.
  pollCalls = 0
  panelMod.__setPaneTerminalLoaderForTest(
    async () => {
      throw new Error('offline chunk load failure')
    },
    true,
  )
  const hMainFail = createHarness()
  globalThis.__tpReact = hMainFail.hooks
  hMainFail.render(mainProps)
  assert.equal(pollCalls, 0, 'still 0 before chunk rejection settles')
  await Promise.resolve()
  await Promise.resolve()
  hMainFail.render(mainProps)
  assert.ok(pollCalls >= 1, 'once PaneTerminal chunk fails (ptyFailed=true), live.main must fall back to ANSI panel-screen polling')
  hMainFail.cleanup()

  // 4c. If PaneTerminal chunk stalls for >3s on live.main, ptyChunkSlow flips true and ANSI polling resumes.
  {
    const origSetTimeout = globalThis.setTimeout
    const origClearTimeout = globalThis.clearTimeout
    const scheduled = []
    globalThis.setTimeout = (fn, ms, ...args) => {
      const id = scheduled.length + 1
      scheduled.push({ id, fn, ms, args, cleared: false })
      return id
    }
    globalThis.clearTimeout = (id) => {
      const entry = scheduled.find((x) => x.id === id)
      if (entry) entry.cleared = true
    }
    try {
      pollCalls = 0
      panelMod.__setPaneTerminalLoaderForTest(() => new Promise(() => {}), true)
      const hSlow = createHarness()
      globalThis.__tpReact = hSlow.hooks
      hSlow.render(mainProps)
      assert.equal(pollCalls, 0, '0 panel-screen calls while PaneTerminal chunk is still within 3s grace window')
      const chunkTimer = scheduled.find((x) => x.ms === 3000 && !x.cleared)
      assert.ok(chunkTimer, 'live.main must arm a 3000ms fallback timer while waiting for PaneTerminal chunk')
      chunkTimer.fn(...chunkTimer.args)
      hSlow.render(mainProps)
      assert.ok(pollCalls >= 1, 'after 3000ms chunk stall timeout, live.main must fall back to ANSI panel-screen polling')
      hSlow.cleanup()
    } finally {
      globalThis.setTimeout = origSetTimeout
      globalThis.clearTimeout = origClearTimeout
    }
  }

  globalThis.document = origDoc
}

// ============================================================================
// 4d. liveTerminalPolicy.ts: nonBlocking preserved on survey_card refresh, cleared on blocker switch
// ============================================================================
{
  const livePolicyMod = await import(toDataUrl(transpile(readSrc('../src/terminal/liveTerminalPolicy.ts'))))
  const curSurvey = {
    bind: 's1 p1',
    reason: 'proactive_feedback',
    mode: 'survey_card',
    surveyDigest: '0123456789abcdef',
    screenDigest: '0123456789abcdef',
    nonBlocking: true,
    openedEndSeq: 10,
  }
  const refreshed = livePolicyMod.reduceBlockerOnScreen(curSurvey, 'agy', {
    screenChecked: true,
    screenBlocker: { code: 'proactive_feedback', survey_digest: 'fedcba9876543210', screen_digest: 'fedcba9876543210' },
  })
  assert.equal(refreshed.next?.mode, 'survey_card')
  assert.equal(refreshed.next?.nonBlocking, true, 'in-place surveyDigest refresh must preserve nonBlocking: true')

  const switchedTrust = livePolicyMod.reduceBlockerOnScreen(curSurvey, 'agy', {
    screenChecked: true,
    screenBlocker: { code: 'workspace_trust', workspace_path: '/tmp/repo', trust_digest: '1111222233334444' },
  })
  assert.equal(switchedTrust.next?.mode, 'trust_card')
  assert.equal(switchedTrust.next?.nonBlocking, undefined, 'switching from survey_card to trust_card must clear nonBlocking')

  const switchedDraft = livePolicyMod.reduceBlockerOnScreen(curSurvey, 'agy', {
    screenChecked: true,
    screenBlocker: { code: 'box_draft', draft: 'hello', digest: 'a'.repeat(64), complete: true },
  })
  assert.equal(switchedDraft.next?.mode, 'draft_card')
  assert.equal(switchedDraft.next?.nonBlocking, undefined, 'switching from survey_card to draft_card must clear nonBlocking')

  const switchedTerm = livePolicyMod.reduceBlockerOnScreen(curSurvey, 'agy', {
    screenChecked: true,
    screenBlocker: { code: 'picker', screen_digest: 'aaaa1111bbbb2222' },
  })
  assert.equal(switchedTerm.next?.mode, 'terminal')
  assert.equal(switchedTerm.next?.nonBlocking, undefined, 'switching from survey_card to terminal must clear nonBlocking')
}

// ============================================================================
// 5. Source wiring contracts across PaneTerminal, Terminal, Conversation, conversation, AgentsChat
// ============================================================================
{
  const paneTermSrc = readSrc('../src/terminal/PaneTerminal.tsx')
  const termPageSrc = readSrc('../src/pages/Terminal.tsx')
  const convoViewSrc = readSrc('../src/terminal/Conversation.tsx')
  const convoHookSrc = readSrc('../src/terminal/conversation.ts')
  const chatSrc = readSrc('../src/pages/AgentsChat.tsx')

  // PaneTerminal: scheduleSettle suppressed on live.main and mouse/focus reports; agy drops hover; ackTimer coalesced
  assert.match(
    paneTermSrc,
    /!liveRef\.current\?\.main && !isTerminalMouseOrFocusReport\(s\) && \(s\.includes\('\\r'\)/,
    'PaneTerminal sendBytes must suppress scheduleSettle on live.main and terminal mouse/focus reports',
  )
  assert.match(
    paneTermSrc,
    /if \(isNoButtonHoverMouseReport\(data\)\) \{\s*if \(agentRef\.current === 'agy'\) return\s*hoverCoalescer\.pushHover\(data\)\s*return\s*\}/,
    'PaneTerminal onData must drop no-button hover for agy and throttle for other agents',
  )
  assert.match(paneTermSrc, /let ackTimer:\s*ReturnType<typeof setTimeout> \| undefined/, 'PaneTerminal must coalesce WS ack flush timer')
  assert.match(paneTermSrc, /clearAckTimer\(\)/, 'PaneTerminal must clear ackTimer on flush/close/cleanup')

  // Terminal.tsx: skips takeOver on no-button hover and throttles via hoverCoalescer
  assert.match(termPageSrc, /if \(fromUser && !isWheelReport\(data\) && !isHover\)/, 'Terminal.tsx must not claim takeover on no-button hover')
  assert.match(termPageSrc, /if \(fromUser && isHover && !latched\(\)\) \{\s*hoverCoalescer\.pushHover\(data\)\s*return\s*\}/, 'Terminal.tsx must throttle no-button hover via hoverCoalescer')
  assert.match(termPageSrc, /hoverCoalescer\.dispose\(\)/, 'Terminal.tsx must dispose hoverCoalescer on unmount')

  // Conversation.tsx: exported termView helpers + idle PaneTerminal preload
  assert.match(convoViewSrc, /export function isInlineTermViewShown\(/, 'Conversation.tsx must export isInlineTermViewShown')
  assert.match(convoViewSrc, /export function setInlineTermViewShown\(/, 'Conversation.tsx must export setInlineTermViewShown')
  assert.match(convoViewSrc, /export function subscribeInlineTermViews\(/, 'Conversation.tsx must export subscribeInlineTermViews')
  assert.match(convoViewSrc, /preloadPaneTerminal\(\)\.catch\(\(\) => \{\}\)/, 'Conversation.tsx must idle-preload PaneTerminal when canTermView && active')

  // conversation.ts: slowPoll 5th parameter clamps poll to >= 12000ms (no duplicate prevSlowPollRef pokeNow; onReturnFromTerminal refreshes)
  assert.match(convoHookSrc, /export function useConversation\([^)]*slowPoll = false\)/, 'useConversation must accept optional 5th slowPoll parameter')
  assert.match(convoHookSrc, /if \(slowPollRef\.current\) next = Math\.max\(next, 12000\)/, 'useConversation must clamp ready poll delay to >= 12000ms when slowPoll is true')
  assert.doesNotMatch(convoHookSrc, /prevSlowPollRef/, 'conversation.ts must not duplicate onReturnFromTerminal refresh via prevSlowPollRef')

  // AgentsChat.tsx: routes agy herdr explicit terminal actions to embedded PaneTerminal + non-blocking quiet post-turn survey probe
  assert.match(chatSrc, /const openCurInlineTermView = \(\): boolean =>/, 'AgentsChat must define openCurInlineTermView helper')
  assert.match(chatSrc, /useConversation\([^)]*curInlineTermShown\)/, 'AgentsChat must pass curInlineTermShown as slowPoll to useConversation')
  assert.match(chatSrc, /nb\?\.code === 'proactive_feedback'[\s\S]*?applyLiveRef\.current\('proactive_feedback', 'agy', nb, \{ nonBlocking: true \}\)/, 'AgentsChat must open quiet post-turn survey card in nonBlocking mode')
  assert.match(chatSrc, /const activeBlockerKey = activeBlocker && !activeBlocker\.nonBlocking \? composerBlockKey\(activeBlocker\.reason\) : null/, 'AgentsChat must not block composer for nonBlocking survey card')
  assert.match(chatSrc, /clearSurveyBlockerForBind\(sentBind\)/, 'AgentsChat must clear survey blocker after send succeeds')
  assert.match(chatSrc, /clearSurveyBlockerForBind\(bind\)/, 'AgentsChat must clear survey blocker after model/effort/mode switch succeeds')
}

console.log('agy-terminal-perf: all tests passed')
