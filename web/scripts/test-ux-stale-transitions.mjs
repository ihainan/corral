import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import ts from 'typescript-api'

const loadTS = async (rel, patch = (s) => s) => {
  const src = patch(readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8'))
  const js = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
  return import(`data:text/javascript;base64,${Buffer.from(js).toString('base64')}`)
}

const {
  POST_ANSWER_GRACE_MS,
  isPostAnswerGraceActive,
  removeSessionById,
  shouldBuildSuggestionAskKey,
  shouldClearModelSwitchError,
  shouldClearSendError,
  shouldHideClaudeCard,
  shouldRenderPendingStreamForConvoNone,
  shouldScheduleTerminalSettle,
  shouldShowStartingCanvas,
  shouldShowToolbarTerminalButton,
  shouldTriggerReturnFromTerminal,
} = await loadTS('../src/terminal/uxStaleTransitions.ts', (s) => s.replace(/^import type .*\n/gm, ''))

const { isAskCooldownActive } = await loadTS('../src/terminal/askGuard.ts', (s) =>
  s.replace(/^import .*\n/gm, ''),
)
const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
const agentsChatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
const replyDialogSrc = readFileSync(fileURLToPath(new URL('../src/terminal/ReplyDialog.tsx', import.meta.url)), 'utf8')
const paneTerminalSrc = readFileSync(fileURLToPath(new URL('../src/terminal/PaneTerminal.tsx', import.meta.url)), 'utf8')
const cardNoticeSrc = readFileSync(fileURLToPath(new URL('../src/terminal/cardNotice.tsx', import.meta.url)), 'utf8')
const hostsSrc = readFileSync(fileURLToPath(new URL('../src/pages/Hosts.tsx', import.meta.url)), 'utf8')

// ---------------------------------------------------------------------------
// #1.1 First message collapses empty state & terminal shortcut immediately
// ---------------------------------------------------------------------------
assert.equal(
  shouldRenderPendingStreamForConvoNone({ exited: false, reason: 'no_log', isReadOnly: false, pendingCount: 1 }),
  true,
  'fresh no_log with pending message must render normal message stream',
)
assert.equal(
  shouldRenderPendingStreamForConvoNone({ exited: false, reason: 'no_log', isReadOnly: false, pendingCount: 0 }),
  false,
)
assert.equal(
  shouldRenderPendingStreamForConvoNone({ exited: true, reason: 'no_log', isReadOnly: false, pendingCount: 1 }),
  false,
  'exited agent must stay in exited state',
)
assert.equal(
  shouldRenderPendingStreamForConvoNone({ exited: false, reason: 'no_log', isReadOnly: true, pendingCount: 1 }),
  false,
  'read-only convo must not switch to pending stream',
)
assert.equal(
  shouldRenderPendingStreamForConvoNone({ exited: false, reason: 'locating', isReadOnly: false, pendingCount: 1 }),
  false,
)

assert.match(convoSrc, /shouldRenderPendingStreamForConvoNone\(/, 'Conversation.tsx must collapse no_log empty state on pending')
assert.match(convoSrc, /else if \(list\.length === 0 && !convo\.older && pending\.length === 0\)/, 'ready empty convo must switch to stream when pending > 0')
assert.match(convoSrc, /\(convo\.entries\.length > 0 \|\| pending\.length > 0\) && \(/, 'top convo-older marker must render for pending-only stream to prevent layout jump')
assert.match(convoSrc, /:scope > \.convo-state:not\(\.has-pending\)/, 'existing pin() selector compatibility must remain intact')
assert.match(convoSrc, /convo-state-pending/, 'ConvoEmptyState pending DOM must remain intact for compatibility')
assert.match(agentsChatSrc, /const isFirstMessage = convo\.status !== 'ready' \|\| convo\.entries\.length === 0[\s\S]*?firstMsgRefreshTimersRef\.current = FIRST_MSG_REFRESH_DELAYS_MS\.map/)

// ---------------------------------------------------------------------------
// #1.2 Eliminate starting / NO_SESSION canvas vs composer copy contradiction
// ---------------------------------------------------------------------------
assert.equal(
  shouldShowStartingCanvas({
    starting: true,
    hasRow: false,
    hasBind: false,
    composerBlock: { disabled: true, reasonCode: 'starting' },
    entryCount: 0,
    pendingCount: 0,
  }),
  true,
)
assert.equal(
  shouldShowStartingCanvas({
    starting: true,
    hasRow: true,
    hasBind: true,
    composerBlock: { disabled: true, reasonCode: 'starting' },
    entryCount: 0,
    pendingCount: 0,
  }),
  true,
  'bound NO_SESSION still starting must show starting canvas instead of "type first message below"',
)
assert.equal(
  shouldShowStartingCanvas({
    starting: false,
    hasRow: true,
    hasBind: true,
    composerBlock: { disabled: true, reasonCode: 'session_catching_up' },
    entryCount: 0,
    pendingCount: 0,
  }),
  true,
  'NO_SESSION catching up must show starting canvas instead of "type first message below"',
)
assert.equal(
  shouldShowStartingCanvas({
    starting: false,
    hasRow: true,
    hasBind: true,
    composerBlock: { disabled: true, reasonCode: 'session_catching_up' },
    entryCount: 0,
    pendingCount: 1,
  }),
  false,
  'once pending message exists, do not cover it with starting canvas',
)
assert.equal(
  shouldShowStartingCanvas({
    starting: false,
    hasRow: true,
    hasBind: true,
    composerBlock: { disabled: false },
    entryCount: 0,
    pendingCount: 0,
  }),
  false,
  'settled idle composer must show normal new-conversation empty state',
)

// ---------------------------------------------------------------------------
// #1.3 Desktop split toolbar terminal shortcut
// ---------------------------------------------------------------------------
assert.equal(shouldShowToolbarTerminalButton({ canTermView: false, splitShown: false, hasOnFull: true }), true)
assert.equal(shouldShowToolbarTerminalButton({ canTermView: true, splitShown: false, hasOnFull: true }), false)
assert.equal(shouldShowToolbarTerminalButton({ canTermView: true, splitShown: true, hasOnFull: true }), true)
assert.equal(shouldShowToolbarTerminalButton({ canTermView: true, splitShown: true, hasOnFull: false }), false)
assert.match(convoSrc, /\{canTermView && \(!splitShown \|\| termShown\) && \(/)
assert.match(convoSrc, /\{!isAcpConvo && \(!canTermView \|\| \(splitShown && !termShown\)\) && dockTerminal\?\.onFull && \(/)

// ---------------------------------------------------------------------------
// #2 Auto-clear sendErr and modelSwitchErr on recovery
// ---------------------------------------------------------------------------
assert.equal(shouldClearSendError(null, { bindKey: 'b1', endSeq: 5, entryCount: 5 }), false)
assert.equal(
  shouldClearSendError({ bind: 'b1', endSeq: 5, entryCount: 5 }, { bindKey: 'b1', endSeq: 5, entryCount: 5 }),
  false,
)
assert.equal(
  shouldClearSendError({ bind: 'b1', endSeq: 5, entryCount: 5 }, { bindKey: 'b2', endSeq: 1, entryCount: 1 }),
  true,
  'bind change clears sendErr',
)
assert.equal(
  shouldClearSendError({ bind: 'b1', endSeq: 5, entryCount: 5 }, { bindKey: 'b1', endSeq: 6, entryCount: 5 }),
  true,
  'endSeq advance clears sendErr',
)
assert.equal(
  shouldClearSendError({ bind: 'b1', endSeq: 5, entryCount: 5 }, { bindKey: 'b1', endSeq: 5, entryCount: 6 }),
  true,
  'entryCount increase clears sendErr',
)

assert.equal(shouldClearModelSwitchError(null, { bindKey: 'b1', model: 'm1', effort: 'high' }), false)
assert.equal(
  shouldClearModelSwitchError({ bind: 'b1', model: 'm1', effort: 'high' }, { bindKey: 'b1', model: 'm1', effort: 'high' }),
  false,
)
assert.equal(
  shouldClearModelSwitchError({ bind: 'b1', model: 'm1', effort: 'high' }, { bindKey: 'b1', model: '', effort: '' }),
  false,
  'empty transient metadata must not clear modelSwitchErr',
)
assert.equal(
  shouldClearModelSwitchError({ bind: 'b1', model: 'm1', effort: 'high' }, { bindKey: 'b1', model: 'm2', effort: 'high' }),
  true,
  'manual /model switch to different non-empty model clears modelSwitchErr',
)
assert.equal(
  shouldClearModelSwitchError({ bind: 'b1', model: 'm1', effort: 'high' }, { bindKey: 'b1', model: 'm1', effort: 'low' }),
  true,
  'manual /effort switch to different non-empty effort clears modelSwitchErr',
)
assert.equal(
  shouldClearModelSwitchError({ bind: 'b1', model: 'm1', effort: 'high' }, { bindKey: 'b2', model: 'm1', effort: 'high' }),
  true,
  'bind change clears modelSwitchErr',
)
assert.match(agentsChatSrc, /if \(anyArrived\) \{\s*setSendErr\(/, 'pairSent arrival must clear sendErr')
assert.match(agentsChatSrc, /if \(action === 'send'\) \{\s*setSendErr\(/, 'DraftCard send must clear sendErr')

// ---------------------------------------------------------------------------
// #3 Return from built-in / full-screen terminal & single-key settle
// ---------------------------------------------------------------------------
for (const key of ['\r', '\x1b', '\x03', '\x7f', '\x18\x13', '1', '2', '9', 'y', 'Y', 'n', 'N', ' ']) {
  assert.equal(shouldScheduleTerminalSettle(key), true, `expected ${JSON.stringify(key)} to schedule settle`)
}
for (const key of ['', '0', 'a', 'z', 'yes', 'hello', '12']) {
  assert.equal(shouldScheduleTerminalSettle(key), false, `expected ${JSON.stringify(key)} NOT to schedule settle`)
}

assert.equal(
  shouldTriggerReturnFromTerminal({ prevShown: true, nextShown: false, prevOf: 's1 p1', nextOf: 's1 p1', active: true }),
  true,
)
assert.equal(
  shouldTriggerReturnFromTerminal({ prevShown: true, nextShown: false, prevOf: 's1 p1', nextOf: 's1 p2', active: true }),
  false,
  'switching to another agent must not trigger onReturnFromTerminal',
)
assert.equal(
  shouldTriggerReturnFromTerminal({ prevShown: false, nextShown: true, prevOf: 's1 p1', nextOf: 's1 p1', active: true }),
  false,
)
assert.equal(
  shouldTriggerReturnFromTerminal({ prevShown: true, nextShown: false, prevOf: 's1 p1', nextOf: 's1 p1', active: false }),
  false,
)

assert.match(paneTerminalSrc, /\(s\.length === 1 && \/\^\[1-9yYnN \]\$\/\.test\(s\)\)\)+ scheduleSettle\(\)/)
assert.match(convoSrc, /onReturnFromTerminal\?: \(\) => void/)
assert.match(agentsChatSrc, /onReturnFromTerminal=\{stableReturnFromTerminal\}/)
assert.match(agentsChatSrc, /const returnedToActive = !prevActiveForBlockerRef\.current && active[\s\S]*?if \(returnedToActive && !document\.hidden\) \{\s*check\(\)\s*\}/)

// ---------------------------------------------------------------------------
// #4 Post-answer grace window & InlineReply runtime consecutive-approval test
// ---------------------------------------------------------------------------
const grace0 = { bind: 'b1', atMs: 1000, endSeq: 10, waitSince: 500, waitingCallId: 'call-1' }
assert.equal(
  isPostAnswerGraceActive(grace0, { bindKey: 'b1', nowMs: 5000, waitingEntrySeq: 10, waitingCallId: 'call-1', waitSince: 500 }),
  true,
  'within 10s grace with same waiting prompt stays active',
)
assert.equal(
  isPostAnswerGraceActive(grace0, { bindKey: 'b1', nowMs: 5000, waitingEntrySeq: 0, waitingCallId: '', waitSince: 500 }),
  true,
  'tool finishing (no new waiting entry) keeps grace active until waits clears',
)
assert.equal(
  isPostAnswerGraceActive(grace0, { bindKey: 'b1', nowMs: 1000 + POST_ANSWER_GRACE_MS, waitingEntrySeq: 10, waitingCallId: 'call-1', waitSince: 500 }),
  false,
  'grace expires at 10s',
)
assert.equal(
  isPostAnswerGraceActive(grace0, { bindKey: 'b1', nowMs: 3000, waitingEntrySeq: 12, waitingCallId: 'call-1', waitSince: 500 }),
  false,
  'new waiting entry seq > endSeq breaks grace immediately',
)
assert.equal(
  isPostAnswerGraceActive(grace0, { bindKey: 'b1', nowMs: 3000, waitingEntrySeq: 10, waitingCallId: 'call-2', waitSince: 500 }),
  false,
  'new waitingCallId breaks grace immediately',
)
assert.equal(
  isPostAnswerGraceActive(grace0, { bindKey: 'b1', nowMs: 3000, waitingEntrySeq: 10, waitingCallId: 'call-1', waitSince: 900 }),
  false,
  'new waitSince breaks grace immediately',
)
assert.equal(
  isPostAnswerGraceActive(grace0, { bindKey: 'b2', nowMs: 3000, waitingEntrySeq: 10, waitingCallId: 'call-1', waitSince: 500 }),
  false,
  'bind change breaks grace immediately',
)

// Runtime harness for actual InlineReply extracted from ReplyDialog.tsx:
{
  function makeRunner() {
    const states = []
    const refs = []
    const effects = []
    const timers = new Map()
    let nextTimer = 1
    let now = 1000
    let idxS = 0
    let idxR = 0
    let idxE = 0
    const hooks = {
      useState(init) {
        const i = idxS++
        if (!(i in states)) states[i] = typeof init === 'function' ? init() : init
        const set = (v) => {
          states[i] = typeof v === 'function' ? v(states[i]) : v
        }
        return [states[i], set]
      },
      useRef(init) {
        const i = idxR++
        if (!(i in refs)) refs[i] = { current: init }
        return refs[i]
      },
      useEffect(fn, deps) {
        const i = idxE++
        const prev = effects[i]
        const changed = !prev || !deps || !prev.deps || deps.length !== prev.deps.length || deps.some((d, j) => !Object.is(d, prev.deps[j]))
        effects[i] = { fn, deps, cleanup: prev?.cleanup, pending: changed }
      },
      useLayoutEffect(fn, deps) {
        hooks.useEffect(fn, deps)
      },
      useContext() {
        return () => {}
      },
      useCallback: (fn) => fn,
      useMemo: (fn) => fn(),
      setTimeout: (fn, ms = 0) => {
        const id = nextTimer++
        timers.set(id, { fn, due: now + ms, ms })
        return id
      },
      clearTimeout: (id) => timers.delete(id),
      window: {
        setTimeout: (fn, ms = 0) => hooks.setTimeout(fn, ms),
        clearTimeout: (id) => hooks.clearTimeout(id),
      },
      document: { hidden: false, visibilityState: 'visible', activeElement: null },
      Date: { now: () => now },
    }
    const renderOnce = (fn) => {
      idxS = 0
      idxR = 0
      idxE = 0
      const tree = fn()
      for (const e of effects) {
        if (e && e.pending) {
          e.pending = false
          e.cleanup?.()
          e.cleanup = e.fn() || undefined
        }
      }
      return tree
    }
    const advance = (ms) => {
      now += ms
      for (const [id, t] of [...timers.entries()]) {
        if (t.due <= now) {
          timers.delete(id)
          t.fn()
        }
      }
    }
    const cleanup = () => {
      for (const e of effects) e?.cleanup?.()
      timers.clear()
    }
    return { hooks, renderOnce, advance, cleanup }
  }

  function extractDecl(src, name) {
    const sf = ts.createSourceFile('ReplyDialog.tsx', src, ts.ScriptTarget.ES2022, true, ts.ScriptKind.TSX)
    for (const st of sf.statements) {
      if ((ts.isFunctionDeclaration(st) || ts.isClassDeclaration(st)) && st.name?.text === name) {
        const raw = src.slice(st.getStart(sf), st.getEnd()).replace(/^export\s+/, '')
        return ts.transpileModule(raw, {
          compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.React },
        }).outputText
      }
    }
    throw new Error(`decl not found: ${name}`)
  }

  const findNodes = (node, pred, out = []) => {
    if (!node) return out
    if (Array.isArray(node)) {
      for (const c of node) findNodes(c, pred, out)
      return out
    }
    if (typeof node === 'object') {
      if (pred(node)) out.push(node)
      if (node.props?.children) findNodes(node.props.children, pred, out)
    }
    return out
  }

  const ApprovalStatusRowStub = ({ text }) => React.createElement('div', { 'data-status': text })
  const PanelWindowStub = () => React.createElement('div', { 'data-panel': '1' })
  const code = [
    extractDecl(replyDialogSrc, 'useReply'),
    extractDecl(replyDialogSrc, 'useConfirm'),
    extractDecl(replyDialogSrc, 'InlineReply'),
  ].join('\n')
  const createInlineRuntime = (runner) =>
    new Function('env', `with (env) {\n${code}\nreturn { InlineReply }\n}`)({
      React,
      Fragment: React.Fragment,
      ...runner.hooks,
      t: (k) => k,
      relTime: () => '',
      ApiError: class ApiError extends Error {},
      errorText: (e) => String(e),
      isCorraldUnknownResult: () => false,
      isPaneOwnershipErrorCode: () => false,
      readSessionsNow: () => {},
      useToast: () => () => {},
      useWhenGone: () => ({ back() {}, gone() {} }),
      getReplyDraft: () => '',
      keepReplyDraft: () => {},
      normalizeInlineText: (s) => s,
      keepShown: (s) => s,
      choices: (text) =>
        text.includes('Allow once')
          ? [
              { key: '1', label: 'Allow once', rawLabel: 'Allow once' },
              { key: '2', label: 'Reject', rawLabel: 'Reject' },
            ]
          : [],
      asksQuestion: () => false,
      question: (text) => (text.includes('Second tool?') ? 'Second tool?' : 'First tool?'),
      promptBlock: (text) => (text.includes('Allow once') ? { head: 'Bash command', lines: ['ls -la'], question: text.split('\n')[0] } : null),
      Asked: () => null,
      ShieldAlert: () => null,
      promptRegion: (text) => ({ lines: text.split('\n'), found: true }),
      trimPlainLines: (lines) => lines,
      screenColsOf: () => 80,
      ScreenText: ({ lines }) => React.createElement('span', null, lines.join('\n')),
      shownLines: 40,
      isTouchOnly: false,
      folds: () => false,
      isNonToolStartupMenu: () => false,
      terminalOnlyStartupReason: () => null,
      escActionOf: () => 'cancel',
      escLabelKey: () => 'convo.pressEscCancel',
      escActionLabel: () => 'convo.pressEscCancel',
      codexAsk: () => null,
      codexMenu: () => null,
      codexOptions: () => [],
      codexQuestionKey: () => null,
      devinAsk: () => null,
      readAskScreen: () => ({ kind: 'unknown' }),
      askLead: () => undefined,
      reviewAsDrawn: () => false,
      readNoticeDialog: () => false,
      reportScreenFallback: () => {},
      PanelWindow: PanelWindowStub,
      RotateCw: () => null,
      extractAgySecurityWarning: () => '',
      isAgyWriteInOpen: () => false,
      isAgyIntermediateReply: () => false,
      isAgySteerChoice: () => false,
      AskHookHint: () => null,
      asksFromScreen: () => false,
      AskPanel: () => null,
      PlanPanel: () => null,
      ReviewPanel: () => null,
      AmendBox: () => null,
      ApprovalStatusRow: ApprovalStatusRowStub,
      askOn: () => -1,
      planOn: () => false,
      screenCall: () => undefined,
      useDrive: () => ({ busy: false, inFlight: () => false, error: '', unsure: false, refusalCode: '', drive: async () => {} }),
      askRefusalText: (e) => String(e),
      isRefusalRecorded: () => false,
      appendRefusalRecorded: (s) => s,
      useFreshAsk: () => false,
      useAnswerKeys: () => {},
      isAskCooldownActive,
      classifyNotWaitingScreen: () => 'dismissed',
      agentName: (a) => a || 'Claude',
      choiceText: (l) => ({ text: l }),
      lasting: () => '',
      questionText: (q) => q,
      formatScreenSubagentHeading: () => '',
      isLocalResolvedStatusActive: () => true,
      PERM_OUTCOME_TTL_MS: 25000,
      receiptMatchesActivePrompt: () => false,
      formatReceiptText: () => '',
      shouldShowReadonlyApproval: () => false,
      resolveAuthoritativeCommand: () => ({ lines: null, fromLog: false }),
      ShowTerminal: {},
      AgySpecialReadonlyCard: () => null,
      ReadonlyApprovalCard: () => null,
      ownWords: async () => {},
      permissionAmend: () => [],
      codexAnswerWith: async () => {},
      NotAsShown: class NotAsShown extends Error {},
      Filled: class Filled extends Error {},
      MaybeSent: class MaybeSent extends Error {},
      CodexNotAsShown: class CodexNotAsShown extends Error {},
      MaybeAnswered: class MaybeAnswered extends Error {},
    })

  const runner = makeRunner()
  const { InlineReply } = createInlineRuntime(runner)

  const screens = [
    { text: 'First tool?\n❯ 1. Allow once\n  2. Reject\nEnter to select', digest: 'dig-ask-1' },
    { text: 'Running command...', digest: 'dig-run-1' },
    { text: 'Still running command...', digest: 'dig-run-2' },
    { text: 'Second tool?\n❯ 1. Allow once\n  2. Reject\nEnter to select', digest: 'dig-ask-2' },
  ]
  let readIdx = 0
  let convoRefreshCalls = 0
  let graceActive = false
  let lastAnswered = false
  const target = {
    key: 'claude-grace-test',
    agent: 'claude',
    live: { sid: 's1', press: () => ({}) },
    screen: () => Promise.resolve(screens[Math.min(readIdx++, screens.length - 1)]),
    reply: async () => {},
  }
  const render = () =>
    runner.renderOnce(() =>
      InlineReply({
        target,
        active: true,
        held: () => false,
        postAnswerGraceActive: graceActive,
        onRefreshConvo: () => {
          convoRefreshCalls++
        },
        onAnswered: (yes) => {
          lastAnswered = yes
          if (yes) graceActive = true
          else graceActive = false
        },
      }),
    )

  // Initial load shows first approval card.
  render()
  for (let i = 0; i < 6; i++) await Promise.resolve()
  let tree = render()
  const optBtns1 = findNodes(tree, (el) => el.type === 'button' && el.props?.className?.includes('convo-ask-opt'))
  assert.equal(optBtns1.length, 2, 'first approval prompt must render 2 choices')

  // Answer first prompt -> enters sent + graceActive=true.
  optBtns1[0].props.onClick()
  for (let i = 0; i < 6; i++) await Promise.resolve()
  tree = render()
  assert.equal(lastAnswered, true)
  assert.equal(graceActive, true)
  assert.equal(findNodes(tree, (el) => el.type === ApprovalStatusRowStub).length, 1)

  // Poll #1 (2s) -> dig-run-1, Poll #2 (4s) -> dig-run-2 (otherReads >= 2, opts=0).
  // Must call onRefreshConvo() and MUST NOT bounce back to PanelWindow during grace!
  runner.advance(2000)
  for (let i = 0; i < 6; i++) await Promise.resolve()
  tree = render()
  runner.advance(2000)
  for (let i = 0; i < 6; i++) await Promise.resolve()
  tree = render()
  assert.equal(convoRefreshCalls, 1, 'otherReads >= 2 must invoke onRefreshConvo before clearing')
  assert.equal(findNodes(tree, (el) => el.type === PanelWindowStub).length, 0, 'must NOT bounce back to raw PanelWindow during post-answer grace')
  assert.equal(findNodes(tree, (el) => el.type === ApprovalStatusRowStub).length, 1, 'must retain answered status during grace')

  // Poll #3 (6s) -> dig-ask-2 (consecutive 2nd approval with opts.length === 2)!
  // Must IMMEDIATELY break grace & clearSent() and display the 2nd approval card!
  runner.advance(2000)
  for (let i = 0; i < 6; i++) await Promise.resolve()
  tree = render()
  tree = render()
  assert.equal(lastAnswered, false, 'consecutive 2nd approval must clear answered state immediately')
  const optBtns2 = findNodes(tree, (el) => el.type === 'button' && el.props?.className?.includes('convo-ask-opt'))
  assert.equal(optBtns2.length, 2, 'consecutive 2nd approval must immediately render its choices')
  assert.equal(findNodes(tree, (el) => el.type === PanelWindowStub).length, 0)

  // Now answer the 2nd prompt, receive 2 non-menu polls during grace, then expire grace ->
  // deferredClearSent must flush and allow fallback PanelWindow so user is never permanently stuck.
  screens.push(
    { text: 'Running second command...', digest: 'dig-run-3' },
    { text: 'Unrecognized stuck prompt...', digest: 'dig-stuck-4' },
  )
  optBtns2[0].props.onClick()
  for (let i = 0; i < 6; i++) await Promise.resolve()
  tree = render()
  assert.equal(lastAnswered, true)
  assert.equal(graceActive, true)
  runner.advance(2000)
  for (let i = 0; i < 6; i++) await Promise.resolve()
  tree = render()
  runner.advance(2000)
  for (let i = 0; i < 6; i++) await Promise.resolve()
  tree = render()
  assert.equal(convoRefreshCalls, 2, 'second deferred otherReads >= 2 must also invoke onRefreshConvo')
  assert.equal(findNodes(tree, (el) => el.type === PanelWindowStub).length, 0, 'still suppressed during grace')

  // Grace expires (e.g. 10s elapsed or new waiting entry in log):
  graceActive = false
  tree = render()
  tree = render()
  assert.equal(lastAnswered, false, 'expiring grace must flush deferred clearSent')
  runner.cleanup()

  // Case A1 (same screen.digest, new call.id): consecutive approval with identical
  // rendered terminal text must immediately clear sent, notify onAnswered(false),
  // and display the second approval choices.
  {
    const runnerA1 = makeRunner()
    const { InlineReply: InlineA1 } = createInlineRuntime(runnerA1)
    const sameScreen = {
      text: 'First tool?\n❯ 1. Allow once\n  2. Reject\nEnter to select',
      digest: 'dig-identical-1',
    }
    let currentCall = { id: 'call-A', name: 'Bash', done: false }
    let answeredA1 = false
    const targetA1 = {
      key: 'claude-same-digest-callid',
      agent: 'claude',
      live: { sid: 's1', press: () => ({}) },
      screen: () => Promise.resolve({ ...sameScreen }),
      reply: async () => {},
    }
    const renderA1 = () =>
      runnerA1.renderOnce(() =>
        InlineA1({
          target: targetA1,
          active: true,
          held: () => false,
          call: currentCall,
          onAnswered: (yes) => {
            answeredA1 = yes
          },
        }),
      )
    renderA1()
    for (let i = 0; i < 6; i++) await Promise.resolve()
    let treeA1 = renderA1()
    const btnsA1 = findNodes(treeA1, (el) => el.type === 'button' && el.props?.className?.includes('convo-ask-opt'))
    assert.equal(btnsA1.length, 2, 'Case A1: first approval renders 2 choices')
    btnsA1[0].props.onClick()
    for (let i = 0; i < 6; i++) await Promise.resolve()
    treeA1 = renderA1()
    assert.equal(answeredA1, true, 'Case A1: answering first prompt marks answered')
    assert.equal(findNodes(treeA1, (el) => el.type === ApprovalStatusRowStub).length, 1)

    // Consecutive approval B arrives with new call.id but identical screen.digest.
    currentCall = { id: 'call-B', name: 'Bash', done: false }
    renderA1()
    for (let i = 0; i < 6; i++) await Promise.resolve()
    treeA1 = renderA1()
    treeA1 = renderA1()
    assert.equal(answeredA1, false, 'Case A1: new call.id must clear answered even when digest is identical')
    const btnsA1Next = findNodes(treeA1, (el) => el.type === 'button' && el.props?.className?.includes('convo-ask-opt'))
    assert.equal(btnsA1Next.length, 2, 'Case A1: second approval buttons must render immediately')
    runnerA1.cleanup()
  }

  // Case A2 (same call.id & same screen.digest, new screen.instance_id):
  // polling /screen returns a new instance_id with identical text/digest ->
  // must immediately clear sent, call onAnswered(false), and render buttons.
  {
    const runnerA2 = makeRunner()
    const { InlineReply: InlineA2 } = createInlineRuntime(runnerA2)
    const seqA2 = [
      { text: 'First tool?\n❯ 1. Allow once\n  2. Reject\nEnter to select', digest: 'dig-identical-2', instance_id: 'inst-A' },
      { text: 'First tool?\n❯ 1. Allow once\n  2. Reject\nEnter to select', digest: 'dig-identical-2', instance_id: 'inst-B' },
    ]
    let idxA2 = 0
    let answeredA2 = false
    const targetA2 = {
      key: 'claude-same-digest-instanceid',
      agent: 'claude',
      live: { sid: 's1', press: () => ({}) },
      screen: () => Promise.resolve(seqA2[Math.min(idxA2++, seqA2.length - 1)]),
      reply: async () => {},
    }
    const renderA2 = () =>
      runnerA2.renderOnce(() =>
        InlineA2({
          target: targetA2,
          active: true,
          held: () => false,
          call: { id: 'call-same', name: 'Bash', done: false },
          onAnswered: (yes) => {
            answeredA2 = yes
          },
        }),
      )
    renderA2()
    for (let i = 0; i < 6; i++) await Promise.resolve()
    let treeA2 = renderA2()
    const btnsA2 = findNodes(treeA2, (el) => el.type === 'button' && el.props?.className?.includes('convo-ask-opt'))
    assert.equal(btnsA2.length, 2, 'Case A2: first approval renders 2 choices')
    btnsA2[0].props.onClick()
    for (let i = 0; i < 6; i++) await Promise.resolve()
    treeA2 = renderA2()
    assert.equal(answeredA2, true, 'Case A2: answering inst-A marks answered')

    // Next poll returns inst-B with the exact same digest.
    runnerA2.advance(2000)
    for (let i = 0; i < 6; i++) await Promise.resolve()
    treeA2 = renderA2()
    treeA2 = renderA2()
    assert.equal(answeredA2, false, 'Case A2: new instance_id must clear answered even when digest and call.id are identical')
    const btnsA2Next = findNodes(treeA2, (el) => el.type === 'button' && el.props?.className?.includes('convo-ask-opt'))
    assert.equal(btnsA2Next.length, 2, 'Case A2: inst-B approval buttons must render immediately')
    runnerA2.cleanup()
  }

  // Case B1 (in-flight reply for A resolves after approval B arrives via new call.id):
  // stale A resolution must NOT mark B as answered; B's buttons stay clickable 0s..30s.
  {
    const runnerB1 = makeRunner()
    const { InlineReply: InlineB1 } = createInlineRuntime(runnerB1)
    const screensB1 = [
      { text: 'First tool?\n❯ 1. Allow once\n  2. Reject\nEnter to select', digest: 'dig-B1-A', instance_id: 'inst-B1-A' },
      { text: 'Second tool?\n❯ 1. Allow once\n  2. Reject\nEnter to select', digest: 'dig-B1-B', instance_id: 'inst-B1-B' },
    ]
    let idxB1 = 0
    let callB1 = { id: 'call-B1-A', name: 'Bash', done: false }
    let answeredB1 = false
    const replyResolvers = []
    const replyCalls = []
    const targetB1 = {
      key: 'claude-inflight-callid',
      agent: 'claude',
      live: { sid: 's1', press: () => ({}) },
      screen: () => Promise.resolve(screensB1[Math.min(idxB1++, screensB1.length - 1)]),
      reply: (body) => {
        replyCalls.push(body)
        return new Promise((resolve) => replyResolvers.push(resolve))
      },
    }
    const renderB1 = () =>
      runnerB1.renderOnce(() =>
        InlineB1({
          target: targetB1,
          active: true,
          held: () => false,
          call: callB1,
          onAnswered: (yes) => {
            answeredB1 = yes
          },
        }),
      )
    renderB1()
    for (let i = 0; i < 6; i++) await Promise.resolve()
    let treeB1 = renderB1()
    const btnsB1A = findNodes(treeB1, (el) => el.type === 'button' && el.props?.className?.includes('convo-ask-opt'))
    assert.equal(btnsB1A.length, 2)

    // Start in-flight reply for A (do not resolve yet).
    btnsB1A[0].props.onClick()
    treeB1 = renderB1()
    assert.equal(replyCalls.length, 1)
    assert.equal(replyCalls[0].digest, 'dig-B1-A')

    // Approval B arrives while A's reply is still in flight.
    callB1 = { id: 'call-B1-B', name: 'Bash', done: false }
    renderB1()
    for (let i = 0; i < 6; i++) await Promise.resolve()
    treeB1 = renderB1()

    // Now stale reply A resolves at +350ms!
    runnerB1.advance(350)
    replyResolvers[0]()
    for (let i = 0; i < 6; i++) await Promise.resolve()
    treeB1 = renderB1()
    treeB1 = renderB1()
    assert.equal(answeredB1, false, 'Case B1: stale reply A must NOT mark approval B as answered')
    assert.equal(findNodes(treeB1, (el) => el.type === ApprovalStatusRowStub).length, 0)

    // Cross-prompt anti-double-click cooldown: clicking newly shown approval B within 350ms (< 1000ms)
    // of clicking approval A must be blocked by isAskCooldownActive.
    const btnsB1Early = findNodes(treeB1, (el) => el.type === 'button' && el.props?.className?.includes('convo-ask-opt'))
    assert.equal(btnsB1Early.length, 2, 'Case B1: approval B buttons must be visible at 350ms')
    btnsB1Early[0].props.onClick()
    assert.equal(replyCalls.length, 1, 'Case B1: rapid click on approval B within 350ms must be blocked by 1s cooldown')

    // Advance past the 1s cooldown (total 1001ms after A click) and up through 30s:
    // assert B remains interactive and un-answered throughout.
    runnerB1.advance(651)
    for (let i = 0; i < 4; i++) await Promise.resolve()
    treeB1 = renderB1()
    for (let t = 0; t < 15; t++) {
      runnerB1.advance(2000)
      for (let i = 0; i < 4; i++) await Promise.resolve()
      treeB1 = renderB1()
      assert.equal(answeredB1, false, `Case B1: onAnswered must stay false at ${(t + 1) * 2}s`)
      const btnsNow = findNodes(treeB1, (el) => el.type === 'button' && el.props?.className?.includes('convo-ask-opt'))
      assert.equal(btnsNow.length, 2, `Case B1: approval B buttons must remain visible at ${(t + 1) * 2}s`)
      assert.equal(Boolean(btnsNow[0].props.disabled), false, `Case B1: approval B button must remain clickable at ${(t + 1) * 2}s`)
    }

    // Clicking approval B's button after >= 1001ms actually sends reply for B.
    const btnsB1B = findNodes(treeB1, (el) => el.type === 'button' && el.props?.className?.includes('convo-ask-opt'))
    btnsB1B[0].props.onClick()
    assert.equal(replyCalls.length, 2, 'Case B1: clicking approval B after cooldown must issue a new reply')
    assert.equal(replyCalls[1].digest, 'dig-B1-B')
    assert.equal(replyCalls[1].instance_id, 'inst-B1-B')
    runnerB1.cleanup()
  }

  // Case B2 (in-flight reply for A resolves after screen refreshes to B with new
  // instance_id/menu while call.id stays unchanged, e.g. via resizedAt reload):
  // stale A resolution must NOT hide B; B remains clickable 0s..30s.
  {
    const runnerB2 = makeRunner()
    const { InlineReply: InlineB2 } = createInlineRuntime(runnerB2)
    const screensB2 = [
      { text: 'First tool?\n❯ 1. Allow once\n  2. Reject\nEnter to select', digest: 'dig-B2-A', instance_id: 'inst-B2-A' },
      { text: 'Second tool?\n❯ 1. Allow once\n  2. Reject\nEnter to select', digest: 'dig-B2-B', instance_id: 'inst-B2-B' },
    ]
    let idxB2 = 0
    let answeredB2 = false
    let resolveReplyA = null
    const replyCallsB2 = []
    const targetB2 = {
      key: 'claude-inflight-screen-refresh',
      agent: 'claude',
      live: { sid: 's1', press: () => ({}) },
      screen: () => Promise.resolve(screensB2[Math.min(idxB2++, screensB2.length - 1)]),
      reply: (body) => {
        replyCallsB2.push(body)
        if (replyCallsB2.length === 1) {
          return new Promise((resolve) => {
            resolveReplyA = resolve
          })
        }
        return Promise.resolve()
      },
    }
    const renderB2 = () =>
      runnerB2.renderOnce(() =>
        InlineB2({
          target: targetB2,
          active: true,
          held: () => false,
          call: { id: 'call-shared', name: 'Bash', done: false },
          onAnswered: (yes) => {
            answeredB2 = yes
          },
        }),
      )
    renderB2()
    for (let i = 0; i < 6; i++) await Promise.resolve()
    let treeB2 = renderB2()
    const btnsB2A = findNodes(treeB2, (el) => el.type === 'button' && el.props?.className?.includes('convo-ask-opt'))
    assert.equal(btnsB2A.length, 2)

    // User clicks A -> reply A is in flight; meanwhile a refresh reads screen B
    // (simulate clicking the Refresh screen button or external load before A resolves).
    btnsB2A[0].props.onClick()
    // Open screen toggle is not needed: trigger load via refresh button isn't mounted when folded,
    // so simulate waitSince updating OR screen refreshing via showScreen -> refresh.
    // Specifically, click "show screen" then "refresh" while reply A is still in flight
    // (or change waitSince? Keep call.id unchanged and refresh screen directly by clicking showScreen).
    treeB2 = renderB2()
    const showScreenBtn = findNodes(treeB2, (el) => el.type === 'button' && el.props?.children === 'convo.showScreen')[0]
    assert.ok(showScreenBtn, 'Case B2: showScreen button must exist')
    showScreenBtn.props.onClick()
    treeB2 = renderB2()
    const refreshBtn = findNodes(treeB2, (el) => el.type === 'button' && el.props?.className?.includes('reply-refresh-btn'))[0]
    assert.ok(refreshBtn, 'Case B2: refresh button must exist')
    // Invoke screen refresh while A is still in flight (screen updates to inst-B2-B / dig-B2-B).
    refreshBtn.props.onClick()
    for (let i = 0; i < 6; i++) await Promise.resolve()
    treeB2 = renderB2()

    // Now stale reply A resolves at +350ms!
    runnerB2.advance(350)
    resolveReplyA()
    for (let i = 0; i < 6; i++) await Promise.resolve()
    treeB2 = renderB2()
    treeB2 = renderB2()
    assert.equal(answeredB2, false, 'Case B2: stale reply A must NOT mark screen-refreshed approval B as answered')
    assert.equal(findNodes(treeB2, (el) => el.type === ApprovalStatusRowStub).length, 0)

    // Cross-prompt anti-double-click cooldown: clicking B within 350ms of A must be blocked.
    const btnsB2Early = findNodes(treeB2, (el) => el.type === 'button' && el.props?.className?.includes('convo-ask-opt'))
    assert.equal(btnsB2Early.length, 2, 'Case B2: approval B buttons must be visible at 350ms')
    btnsB2Early[0].props.onClick()
    assert.equal(replyCallsB2.length, 1, 'Case B2: rapid click on approval B within 350ms must be blocked by 1s cooldown')

    // Advance past 1001ms and through 30s.
    runnerB2.advance(651)
    for (let i = 0; i < 4; i++) await Promise.resolve()
    treeB2 = renderB2()
    for (let t = 0; t < 15; t++) {
      runnerB2.advance(2000)
      for (let i = 0; i < 4; i++) await Promise.resolve()
      treeB2 = renderB2()
      assert.equal(answeredB2, false, `Case B2: onAnswered must stay false at ${(t + 1) * 2}s`)
      const btnsNow = findNodes(treeB2, (el) => el.type === 'button' && el.props?.className?.includes('convo-ask-opt'))
      assert.equal(btnsNow.length, 2, `Case B2: approval B buttons must stay visible at ${(t + 1) * 2}s`)
      assert.equal(Boolean(btnsNow[0].props.disabled), false, `Case B2: approval B button must stay clickable at ${(t + 1) * 2}s`)
    }

    const btnsB2B = findNodes(treeB2, (el) => el.type === 'button' && el.props?.className?.includes('convo-ask-opt'))
    btnsB2B[0].props.onClick()
    assert.equal(replyCallsB2.length, 2, 'Case B2: approval B remains clickable and sends its own reply after cooldown')
    assert.equal(replyCallsB2[1].digest, 'dig-B2-B')
    assert.equal(replyCallsB2[1].instance_id, 'inst-B2-B')
    runnerB2.cleanup()
  }
}

// ---------------------------------------------------------------------------
// #5 Suggestion suppression during send & CardNotice clearing on work start
// ---------------------------------------------------------------------------
assert.equal(
  shouldBuildSuggestionAskKey({
    bound: true,
    notClaude: false,
    active: true,
    agentStatus: 'idle',
    sending: false,
    pendingCount: 0,
  }),
  true,
)
assert.equal(
  shouldBuildSuggestionAskKey({
    bound: true,
    notClaude: false,
    active: true,
    agentStatus: 'idle',
    sending: true,
    pendingCount: 0,
  }),
  false,
  'in-flight sending must suppress old suggestion askKey',
)
assert.equal(
  shouldBuildSuggestionAskKey({
    bound: true,
    notClaude: false,
    active: true,
    agentStatus: 'done',
    sending: false,
    pendingCount: 1,
  }),
  false,
  'pending optimistic message must suppress old suggestion askKey',
)

assert.equal(shouldHideClaudeCard({ sending: false, pendingCount: 0, agentStatus: 'idle' }), false)
assert.equal(shouldHideClaudeCard({ sending: true, pendingCount: 0, agentStatus: 'idle' }), true)
assert.equal(shouldHideClaudeCard({ sending: false, pendingCount: 1, agentStatus: 'done' }), true)
assert.equal(shouldHideClaudeCard({ sending: false, pendingCount: 0, agentStatus: 'working' }), true)
assert.match(cardNoticeSrc, /const refresh = useCallback\(\(\) => \{\s*invalidateClaudeCardScope\([^\n]+\)\s*looker\.look\(\)\s*\}, \[looker\]\)/)
assert.match(cardNoticeSrc, /const clear = useCallback\(\(\) => \{\s*invalidateClaudeCardScope\([^\n]+\)\s*commit\(resetCardState\(viewRef\.current\)\)\s*\}, \[commit\]\)/)
assert.match(agentsChatSrc, /\{claudeCard\.card && !hideClaudeCard && \(/)

// ---------------------------------------------------------------------------
// #6 Stop / send-now, live seen, close agent, and Hosts closeSession immediacy
// ---------------------------------------------------------------------------
assert.deepEqual(
  removeSessionById([{ id: 's1' }, { id: 's2' }, { id: 's3' }], 's2'),
  [{ id: 's1' }, { id: 's3' }],
)
assert.equal(removeSessionById(null, 's1'), null)

assert.match(
  agentsChatSrc,
  /settle\(t\(what === 'stop' \? 'convo\.stopped' : 'convo\.sentNow'\)\)\s*convo\.refresh\(\)\s*readSessionsNow\(\)[\s\S]*?700\)/,
  'press(stop|now) must refresh convo + sessions immediately and again at 700ms',
)
assert.match(
  agentsChatSrc,
  /\/herdr\/panes\/\$\{encodeURIComponent\(pane\)\}\/seen[\s\S]*?\.then\(\(\) => readSessionsNow\(\)\)/,
  'live pane seen POST must call readSessionsNow()',
)
assert.match(
  agentsChatSrc,
  /const handleAgentClosed = \(key: string\) => \{[\s\S]*?setGone\(\(g\) => new Set\(g\)\.add\(key\)\)\s*readSessionsNow\(\)/,
  'handleAgentClosed must call readSessionsNow() before early returns',
)
assert.match(
  hostsSrc,
  /await api\('DELETE', '\/api\/sessions\/' \+ s\.id\)\s*setSessions\(\(prev\) => removeSessionById\(prev, s\.id\) \?\? \[\]\)\s*void load\(\)/,
  'Hosts closeSession must optimistically remove target session before reload',
)

console.log('test-ux-stale-transitions: all tests passed')
