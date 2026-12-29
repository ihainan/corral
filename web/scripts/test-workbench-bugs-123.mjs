import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function readSrc(rel) {
  return readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
}

function toDataUrl(js) {
  return `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`
}

function transpile(rel, replacements = {}) {
  let src = readSrc(rel)
  for (const [spec, target] of Object.entries(replacements)) {
    src = src.replaceAll(`'${spec}'`, `'${target}'`).replaceAll(`"${spec}"`, `"${target}"`)
  }
  return ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
}

// ============================================================================
// Bug 1: New Conversation "+" Draft Tab auto-send across ALL 5 agents +
//        Turn-1 log discovery refresh for AGY & OpenCode
// ============================================================================
{
  const draftPolicy = await import(toDataUrl(transpile('../src/terminal/draftTabPolicy.ts')))
  const uxStale = await import(toDataUrl(transpile('../src/terminal/uxStaleTransitions.ts')))

  // 1a. All 5 agents declare direct_send and show 'newAgent.startAndSend' on new tab with prompt
  for (const kind of ['claude', 'codex', 'agy', 'opencode', 'devin']) {
    assert.equal(draftPolicy.getCliDraftCapabilities(kind).firstMessageDelivery, 'direct_send')
    assert.equal(
      draftPolicy.resolveLaunchButtonCopyKey({ kind, hasFirstMessage: true, tabMode: 'new' }),
      'newAgent.startAndSend',
    )
    assert.equal(
      draftPolicy.resolveLaunchButtonCopyKey({ kind, hasFirstMessage: false, tabMode: 'new' }),
      'newAgent.start',
    )
  }

  // 1b. Auto-send startup window & transient vs blocker retry classification
  const baseRec = {
    reqId: '1|corral|p1#1',
    text: 'analyze repository',
    createdAt: 100_000,
    attempts: 1,
    inFlight: false,
  }
  assert.equal(draftPolicy.isPendingAutoSendActive(baseRec, 105_000), true)
  assert.equal(draftPolicy.isPendingAutoSendActive(baseRec, 119_999), true)
  assert.equal(draftPolicy.isPendingAutoSendActive(baseRec, 120_000), false)
  assert.equal(draftPolicy.isPendingAutoSendActive({ ...baseRec, inFlight: true }, 130_000), true)

  for (const code of ['no_input', 'busy', 'ssh_channels_busy', 'host_error', 'cannot_verify', 'no_screen', 'initial_session_rebind']) {
    assert.equal(draftPolicy.isTransientAutoSendStartupError(code), true, `${code} must be transient`)
    assert.equal(
      draftPolicy.shouldRetryAutoSend({ rec: baseRec, errorCode: code, nowMs: 105_000 }),
      true,
      `${code} within 12s & <4 attempts must retry`,
    )
  }
  // P1-1: Plain agent_changed must NOT auto-retry (only same-process initial_session_rebind may retry)
  assert.equal(draftPolicy.isTransientAutoSendStartupError('agent_changed'), false, 'plain agent_changed must NOT be transient')
  assert.equal(
    draftPolicy.shouldRetryAutoSend({ rec: baseRec, errorCode: 'agent_changed', nowMs: 105_000 }),
    false,
    'plain agent_changed must abort auto-send instead of retrying onto another process',
  )
  for (const code of ['workspace_trust', 'agent_waiting', 'picker', 'opencode_picker_open', 'proactive_feedback', 'draft', 'box_draft']) {
    assert.equal(draftPolicy.isTransientAutoSendStartupError(code), false, `${code} must NOT be transient`)
    assert.equal(
      draftPolicy.shouldRetryAutoSend({ rec: baseRec, errorCode: code, nowMs: 105_000 }),
      false,
      `${code} blocker must abort auto-send immediately`,
    )
  }
  // P1-1: matchesPinnedAutoSendBind allows unpinned or same {pid, start, agent} (including session ID upgrade)
  // and rejects PID/start/agent takeover (e.g. pid 42 -> 55).
  assert.equal(
    draftPolicy.matchesPinnedAutoSendBind(baseRec, { pid: 42, start: 1000, agent: 'codex' }),
    true,
    'unpinned record must match initial bind',
  )
  const pinnedRec = { ...baseRec, pinnedPid: 42, pinnedStart: 1000, pinnedAgent: 'codex' }
  assert.equal(
    draftPolicy.matchesPinnedAutoSendBind(pinnedRec, { pid: 42, start: 1000, agent: 'codex' }),
    true,
    'same {pid, start, agent} must match across NO_SESSION -> real session upgrade',
  )
  assert.equal(
    draftPolicy.matchesPinnedAutoSendBind(pinnedRec, { pid: 55, start: 1000, agent: 'codex' }),
    false,
    'PID change 42 -> 55 must be rejected',
  )
  assert.equal(
    draftPolicy.matchesPinnedAutoSendBind(pinnedRec, { pid: 42, start: 2000, agent: 'codex' }),
    false,
    'start time change must be rejected',
  )
  assert.equal(
    draftPolicy.matchesPinnedAutoSendBind(pinnedRec, { pid: 42, start: 1000, agent: 'claude' }),
    false,
    'agent change on same pid/start must be rejected',
  )
  assert.equal(
    draftPolicy.matchesPinnedAutoSendBind({ ...baseRec, pinnedPid: 42, pinnedStart: 1000 }, { pid: 42, start: 1000, agent: 'agy' }),
    true,
    'omitted pinnedAgent matches when pid & start match',
  )
  // P1-1 (R4): once a real session ID is pinned, an in-process session switch (/new or /clear) must be rejected
  const pinnedWithSession = { ...pinnedRec, pinnedSession: '11111111-1111-1111-1111-111111111111' }
  assert.equal(
    draftPolicy.matchesPinnedAutoSendBind(pinnedWithSession, { pid: 42, start: 1000, agent: 'codex', session: '11111111-1111-1111-1111-111111111111' }),
    true,
    'matching pinnedSession allows retry on same session',
  )
  assert.equal(
    draftPolicy.matchesPinnedAutoSendBind(pinnedWithSession, { pid: 42, start: 1000, agent: 'codex', session: '22222222-2222-2222-2222-222222222222' }),
    false,
    'in-process session switch onto a different session ID must be rejected',
  )
  assert.equal(
    draftPolicy.matchesPinnedAutoSendBind(pinnedRec, { pid: 42, start: 1000, agent: 'codex', session: '11111111-1111-1111-1111-111111111111' }),
    true,
    'unpinned pinnedSession still permits NO_SESSION -> real session upgrade on same {pid, start, agent}',
  )
  // Uncertain outcomes NEVER retry (prevent double-send)
  assert.equal(
    draftPolicy.shouldRetryAutoSend({ rec: baseRec, errorCode: 'no_input', uncertain: true, nowMs: 105_000 }),
    false,
  )
  // Retry stops at attempts >= 4 or elapsed >= 12_000ms
  assert.equal(
    draftPolicy.shouldRetryAutoSend({ rec: { ...baseRec, attempts: 4 }, errorCode: 'no_input', nowMs: 105_000 }),
    false,
  )
  assert.equal(
    draftPolicy.shouldRetryAutoSend({ rec: baseRec, errorCode: 'no_input', nowMs: 112_000 }),
    false,
  )

  // 1c. shouldShowStartingCanvas stays in starting state while pendingAutoSendActive is true on empty convo
  assert.equal(
    uxStale.shouldShowStartingCanvas({
      starting: false,
      hasRow: true,
      hasBind: true,
      composerBlock: { disabled: false, reasonCode: null },
      entryCount: 0,
      pendingCount: 0,
      pendingAutoSendActive: true,
    }),
    true,
  )
  // Once pending user bubble appears (pendingCount > 0), canvas switches to live conversation stream
  assert.equal(
    uxStale.shouldShowStartingCanvas({
      starting: false,
      hasRow: true,
      hasBind: true,
      composerBlock: { disabled: false, reasonCode: null },
      entryCount: 0,
      pendingCount: 1,
      pendingAutoSendActive: true,
    }),
    false,
  )

  // 1d. Wiring checks in newAgent.tsx & AgentsChat.tsx (including P1-1 / P1-2 / P1-3)
  const newAgentSrc = readSrc('../src/terminal/newAgent.tsx')
  const chatSrc = readSrc('../src/pages/AgentsChat.tsx')
  assert.match(newAgentSrc, /autoSendFirst/, 'newAgent.tsx must pass autoSendFirst in finishLaunch')
  assert.match(newAgentSrc, /className="new-agent-send-hint"/, 'NewAgentDraftPane must render subtle shortcut hint')
  assert.match(chatSrc, /silentTransientStartup:\s*true/, 'AgentChat auto-send must suppress transient startup error toasts')
  assert.match(chatSrc, /migratePendingAutoSendKey\(/, 'AgentsChat must migrate pending auto-send across key upgrades')
  assert.match(chatSrc, /FIRST_MSG_REFRESH_DELAYS_MS/, 'Turn-1 refresh must use multi-stage delays [650, 1500, 2800, 4500]')
  assert.match(chatSrc, /FIRST_MSG_SESSION_REFRESH_DELAYS_MS/, 'Turn-1 refresh must also schedule readSessionsNow at [1200, 3000]')
  assert.match(chatSrc, /!ofThisNow\.current\(sentBind\)/, 'Turn-1 refresh must check ofThisNow.current(sentBind) across NO_SESSION rebind')
  assert.deepEqual([...draftPolicy.FIRST_MSG_REFRESH_DELAYS_MS], [650, 1500, 2800, 4500])
  assert.deepEqual([...draftPolicy.FIRST_MSG_SESSION_REFRESH_DELAYS_MS], [1200, 3000])

  // P1-1 / R3-1 / R5 wiring: pin {pid, start, agent} on first valid bind BEFORE blocked gate without incrementing attempts,
  // and also lock pinnedSession as soon as a real session ID appears while still blocked;
  // reject mismatched bind before claiming, enforce requireInitialSession on retry after initial_session_rebind or internal rebind
  assert.match(
    chatSrc,
    /const curBind = convo\.bind\s*const realSid = curBind\?\.session && curBind\.session !== NO_SESSION \? curBind\.session : undefined\s*if \(curBind && curBind\.pid > 0\) \{\s*if \(rec\.pinnedPid !== undefined && !matchesPinnedAutoSendBind\(rec, curBind\)\) \{[\s\S]*?onUpdatePendingAutoSend\([\s\S]*?restoreCanceledAutoSendDraft\(rec\.text\)[\s\S]*?return\s*\}\s*if \(\(rec\.pinnedPid === undefined \|\| \(realSid && !rec\.pinnedSession\)\) && \(!bound \|\| blocked \|\| waits \|\| activeBlocker \|\| panelOpen \|\| sending\)\) \{[\s\S]*?c\?\.reqId === rec\.reqId && \(c\.pinnedPid === undefined \|\| \(realSid && !c\.pinnedSession\)\)[\s\S]*?pinnedPid: c\.pinnedPid \?\? curBind\.pid,\s*pinnedStart: c\.pinnedStart \?\? curBind\.start,\s*pinnedAgent: c\.pinnedAgent \?\? curBind\.agent,\s*\.\.\.\(realSid && !c\.pinnedSession \? \{ pinnedSession: realSid \} : \{\}\),[\s\S]*?return\s*\}\s*\}\s*if \(!bound \|\| !curBind \|\| blocked \|\| waits \|\| activeBlocker \|\| panelOpen \|\| sending\) return/,
    'R3-1/R4/R5: must pin {pid, start, agent, pinnedSession?} on first valid bind and upgrade pinnedSession while still blocked, and cancel on mismatch before readiness gate',
  )
  assert.match(
    chatSrc,
    /errorCode: 'initial_session_rebind',\s*\.\.\.\(verifiedSession \? \{ reboundSession: verifiedSession \} : \{\}\),/,
    'R5: initial_session_rebind fallback return must still propagate verifiedSession as reboundSession when 1.5s rebind poll times out',
  )
  assert.match(
    chatSrc,
    /const sidebarViewSwitcher = useMemo\([\s\S]*?\[sidebarView, inboxProjection\.badgeCount, inboxProjection\.hasUrgentAsks, stack, i18nRev\],\s*\)/,
    'sidebarViewSwitcher useMemo must depend on i18nRev so async i18n-en loads refresh switcher labels',
  )
  assert.match(
    chatSrc,
    /const sidebarCustomBody = useMemo\([\s\S]*?i18nRev,\s*\]\)/,
    'sidebarCustomBody useMemo must depend on i18nRev so async i18n-en loads re-render inbox/tree body',
  )
  assert.match(
    chatSrc,
    /pinnedPid:\s*rec\.pinnedPid \?\? curBind\.pid,\s*pinnedStart:\s*rec\.pinnedStart \?\? curBind\.start,\s*pinnedAgent:\s*rec\.pinnedAgent \?\? curBind\.agent,\s*pinnedSession:\s*rec\.pinnedSession \?\? realSid,/,
    'P1-1: claimedRec must pin {pid, start, agent, pinnedSession} on first dispatch',
  )
  assert.match(
    chatSrc,
    /let didInitialRebind = false\s*let reboundSession = ''[\s\S]*?didInitialRebind = true\s*reboundSession = rebound\.bind\.session\s*return attemptSend\(rebound\.bind, nextBindKey, true\)[\s\S]*?\.then\(\(res\) => \(!res\.ok && didInitialRebind \? \{ \.\.\.res, initialRebound: true, reboundSession \} : res\)\)/,
    'R3-2/R4: sendMessage must mark initialRebound and reboundSession when internal rebind succeeded before step-2 failure',
  )
  assert.match(
    chatSrc,
    /\.\.\.\(outcome\.reboundSession && !claimedRec\.pinnedSession \? \{ pinnedSession: outcome\.reboundSession \} : \{\}\),/,
    'R4: retry must persist outcome.reboundSession into pinnedSession',
  )
  assert.match(
    chatSrc,
    /claimedRec\.requireInitialSession \|\| outcome\.initialRebound \|\| outcome\.errorCode === 'initial_session_rebind'\s*\? \{ requireInitialSession: true \}\s*: \{\}/,
    'R3-2: retry must preserve requireInitialSession after initial_session_rebind or internal rebind step-2 transient failure',
  )
  assert.match(
    chatSrc,
    /requireInitialSession:\s*!!claimedRec\.requireInitialSession && curBind\.session !== NO_SESSION/,
    'P1-1: auto-send retry must pass requireInitialSession when bound to a real session ID',
  )
  assert.match(
    chatSrc,
    /attemptSend\(b, sentBind, !!opts\?\._autoContinued \|\| \(!!opts\?\.requireInitialSession && b\.session !== NO_SESSION\)\)/,
    'P1-1: sendMessage must forward requireInitialSession to attemptSend for non-NO_SESSION binds',
  )

  // P1-2 wiring: wait for blocked (starting / session_catching_up) and convo.bind before claiming
  assert.match(
    chatSrc,
    /if \(!bound \|\| !curBind \|\| blocked \|\| waits \|\| activeBlocker \|\| panelOpen \|\| sending\) return/,
    'P1-2: auto-send effect must wait until blocked clears and convo.bind is present',
  )
  assert.match(
    chatSrc,
    /\[\s*pendingAutoSend,\s*bound,\s*convo\.bind,\s*blocked,\s*waits,\s*activeBlocker,\s*panelOpen,\s*sending,\s*convo\.entries,\s*autoSendRetryTick,\s*cur\.key,\s*baseKey,\s*onUpdatePendingAutoSend,\s*\]/,
    'P1-2: auto-send effect dependency array must include convo.bind and blocked',
  )

  // P1-3 / R3-3 wiring: persistAutoSendRetryDraft keeps retry backup only when empty;
  // restoreCanceledAutoSendDraft merges concurrent user draft B with unsent original prompt A via mergeResendDraft
  assert.match(
    chatSrc,
    /const persistAutoSendRetryDraft = \(text: string\) => \{[\s\S]*?if \(!curDraft\.trim\(\)\) \{[\s\S]*?setDraft\(text\)/,
    'R3-3: persistAutoSendRetryDraft must only persist retry backup when draft is empty',
  )
  assert.match(
    chatSrc,
    /const restoreCanceledAutoSendDraft = \(text: string\) => \{[\s\S]*?if \(curDraft === text\) return\s*const next = curDraft\.trim\(\) \? mergeResendDraft\(curDraft, text\) : text/,
    'R3-3: restoreCanceledAutoSendDraft must merge concurrent user draft B with unsent prompt A via mergeResendDraft',
  )
  assert.match(
    chatSrc,
    /if \(expired && !autoSendEntriesContain\(liveSendCtxRef\.current\.entries, rec\.text\)\) \{\s*restoreCanceledAutoSendDraft\(rec\.text\)/,
    'P1-3: expiry timer must restore/merge draft when entries do not already contain rec.text',
  )
  assert.match(
    chatSrc,
    /if \(!isPendingAutoSendActive\(rec\)\) \{[\s\S]*?if \(!autoSendEntriesContain\(convo\.entries, rec\.text\)\) \{\s*restoreCanceledAutoSendDraft\(rec\.text\)/,
    'P1-3: inactive window guard must restore/merge draft when entries do not already contain rec.text',
  )
  assert.match(
    chatSrc,
    /if \(autoSendEntriesContain\(convo\.entries, rec\.text\)\) \{\s*clearAutoSendDraftIfMatched\(rec\.text\)\s*\} else \{\s*restoreCanceledAutoSendDraft\(rec\.text\)\s*\}/,
    'P1-3: non-empty entries must clear draft on alreadyMatched and restore/merge draft on otherEntry cancellation',
  )
  assert.match(
    chatSrc,
    /onUpdatePendingAutoSend\(targetKey, rec\.reqId, \(c\) => \(c\?\.reqId === rec\.reqId \? nextRec : \(c \?\? null\)\)\)\s*persistAutoSendRetryDraft\(rec\.text\)/,
    'P1-3: retry scheduling must persist backup draft into DRAFT_STORE during retry wait',
  )
  assert.match(
    chatSrc,
    /if \(!outcome\.uncertain\) \{\s*restoreCanceledAutoSendDraft\(rec\.text\)/,
    'R3-3: terminal non-uncertain failure must restore/merge draft via restoreCanceledAutoSendDraft',
  )
  assert.match(
    chatSrc,
    /clearAutoSendDraftIfMatched\(rec\.text\)\s*const accountAtDispatch = authGen\(\)/,
    'P1-3: claiming auto-send must clear backup draft so outcome.ok leaves draft clean',
  )
  // Behavioral check: mergeResendDraft preserves both concurrent draft B and unsent prompt A without duplicating A
  const rewindMod = await import(toDataUrl(transpile('../src/terminal/rewindFiles.ts')))
  assert.equal(rewindMod.mergeResendDraft('user typed B', 'initial prompt A'), 'user typed B\ninitial prompt A')
  assert.equal(rewindMod.mergeResendDraft('initial prompt A', 'initial prompt A'), 'initial prompt A')
}

// ============================================================================
// Bug 2: Cross-Window / Reload Image Token `[Picture 7-x9i2fw]` Raw Leak
// ============================================================================
{
  const rewindFiles = await import(toDataUrl(transpile('../src/terminal/rewindFiles.ts')))
  const guardRe = rewindFiles.ATTACH_GUARD_LABEL_RE

  // 2a. ATTACH_GUARD_LABEL_RE guards tagged [Picture 7-x9i2fw] & [图片 7-x9i2fw]
  //     while leaving plain human-typed [Picture 3] / [图片 3] unblocked.
  assert.deepEqual('[Picture 7-x9i2fw] check this'.match(guardRe), ['[Picture 7-x9i2fw]'])
  assert.deepEqual('[图片 7-x9i2fw] 看这个'.match(guardRe), ['[图片 7-x9i2fw]'])
  assert.deepEqual('[File 4-abc123]'.match(guardRe), ['[File 4-abc123]'])
  assert.deepEqual('[文件 4]'.match(guardRe), ['[文件 4]'])
  assert.equal('[Picture 3] manually typed'.match(guardRe), null, 'untagged [Picture 3] must not be blocked')
  assert.equal('[图片 3] 手动输入'.match(guardRe), null, 'untagged [图片 3] must not be blocked')

  const attachSrc = readSrc('../src/terminal/attach.tsx')
  assert.match(attachSrc, /export const ATTACH_LABEL = ATTACH_GUARD_LABEL_RE/, 'attach.tsx must export ATTACH_GUARD_LABEL_RE as ATTACH_LABEL')

  // 2b. drafts.ts recent-attachments ring + cross-tab storage event + lazy storage hydration
  const localMap = new Map()
  const sessionMap = new Map()
  const listeners = new Map()
  const mkStorage = (m) => ({
    get length() {
      return m.size
    },
    key: (i) => [...m.keys()][i] ?? null,
    getItem: (k) => (m.has(k) ? m.get(k) : null),
    setItem: (k, v) => void m.set(k, String(v)),
    removeItem: (k) => void m.delete(k),
  })
  const prevWin = globalThis.window
  const prevDoc = globalThis.document
  Object.defineProperty(globalThis, 'window', {
    value: {
      localStorage: mkStorage(localMap),
      sessionStorage: mkStorage(sessionMap),
      addEventListener(ev, fn) {
        if (!listeners.has(ev)) listeners.set(ev, new Set())
        listeners.get(ev).add(fn)
      },
      dispatchEvent() {},
    },
    configurable: true,
  })
  Object.defineProperty(globalThis, 'document', {
    value: { hidden: false, addEventListener() {} },
    configurable: true,
    writable: true,
  })

  const storageUrl = toDataUrl(transpile('../src/storage.ts'))
  const sendTextUrl = toDataUrl(transpile('../src/terminal/sendText.ts'))
  const leaveGuardUrl = toDataUrl('export const registerDraftCheck = () => {}')
  const draftsJs = transpile('../src/terminal/drafts.ts', {
    '../leaveGuard': leaveGuardUrl,
    '../storage': storageUrl,
    './sendText': sendTextUrl,
  })
  const storageMod = await import(storageUrl)
  const tabA = await import(toDataUrl(`${draftsJs}\n// bug2-tabA`))
  const tabB = await import(toDataUrl(`${draftsJs}\n// bug2-tabB`))

  storageMod.setStorageUser(42)
  tabA.draftsFor(42)
  tabB.draftsFor(42)

  // Upload an image in Tab A, put it in a draft, and IMMEDIATELY clear the draft (simulating send).
  const pic = tabA.keepAttached(
    { send: "'/tmp/corral/shot-7.png'", path: '/tmp/corral/shot-7.png', name: 'shot-7.png', image: true, host: 5 },
    (n) => `[Picture ${n}]`,
  )
  assert.match(pic.label, /^\[Picture \d+-[0-9a-z]+\]$/)
  tabA.keepDraft('agents 5|s1|p1', `${pic.label} explain this`)
  tabA.keepDraft('agents 5|s1|p1', '') // cleared on send
  for (const fn of listeners.get('pagehide') ?? []) fn()

  // Scenario 1: Fresh reload (Tab C) still remembers the recently uploaded image token even though draft was cleared!
  const tabC = await import(toDataUrl(`${draftsJs}\n// bug2-tabC`))
  tabC.draftsFor(42)
  assert.equal(tabC.unsendable(`${pic.label} retry`, 5, guardRe, 100_000, true), null, 'reload must retain recent image mapping')
  assert.equal(
    tabC.expandPastesNormalized(`${pic.label} retry`, 100_000),
    `'/tmp/corral/shot-7.png' retry`,
    'reload must expand image token to uploaded path',
  )
  assert.equal(
    tabC.expandForClaudeNormalized(`see ${pic.label} now`, 100_000),
    `see\n'/tmp/corral/shot-7.png'\nnow`,
    'Claude expansion must isolate hydrated image on its own line',
  )

  // Scenario 2: Sibling window (Tab B) lazily hydrates from localStorage even BEFORE storage event fires!
  assert.equal(tabB.unsendable(`${pic.label} from tab B`, 5, guardRe, 100_000, true), null)
  assert.equal(tabB.attachedIn(`${pic.label} from tab B`).length, 1)
  assert.equal(tabB.expandPastesNormalized(`${pic.label} from tab B`, 100_000), `'/tmp/corral/shot-7.png' from tab B`)

  // Scenario 3: Sibling window (Tab D) receives `storage` event for DRAFT_STORE and merges files/pastes/drafts
  const tabD = await import(toDataUrl(`${draftsJs}\n// bug2-tabD`))
  tabD.draftsFor(42)
  let notified = 0
  const unsub = tabD.subscribeDraftKey('agents 5|s1|p2', () => notified++)
  const pic2 = tabA.keepAttached(
    { send: "'/tmp/corral/shot-8.png'", path: '/tmp/corral/shot-8.png', name: 'shot-8.png', image: true, host: 5 },
    (n) => `[Picture ${n}]`,
  )
  tabA.keepDraft('agents 5|s1|p2', `${pic2.label} synced draft`)
  for (const fn of listeners.get('pagehide') ?? []) fn()
  const storageKey = storageMod.userStorageKey('corral.composerDrafts', 42)
  const rawVal = localMap.get(storageKey)
  for (const fn of listeners.get('storage') ?? []) {
    fn({ key: storageKey, newValue: rawVal })
  }
  assert.equal(tabD.getDraft('agents 5|s1|p2'), `${pic2.label} synced draft`, 'storage event must sync untouched draft')
  assert.equal(notified, 1, 'storage event must notify subscribed draft key')
  assert.equal(tabD.expandPastesNormalized(tabD.getDraft('agents 5|s1|p2'), 100_000), `'/tmp/corral/shot-8.png' synced draft`)
  unsub()

  // Scenario 4: Genuinely lost tagged image token is caught by unsendable() and NOT sent as raw literal text!
  assert.deepEqual(
    tabD.unsendable('check [Picture 7-x9i2fw] please', 5, guardRe, 100_000, true),
    { lost: '[Picture 7-x9i2fw]' },
    'genuinely missing tagged image token must be blocked as lost',
  )
  // Plain human-typed [Picture 7] is still allowed
  assert.equal(tabD.unsendable('check [Picture 7] please', 5, guardRe, 100_000, true), null)

  // Scenario 5: Recent-attachments ring is bounded to RECENT_FILES_MAX = 40
  for (let i = 0; i < 55; i++) {
    tabA.keepAttached(
      { send: `'/tmp/ring-${i}.png'`, path: `/tmp/ring-${i}.png`, name: `ring-${i}.png`, image: true, host: 5 },
      (n) => `[Picture ${n}]`,
    )
  }
  tabA.keepDraft('agents 5|s1|p2', '')
  for (const fn of listeners.get('pagehide') ?? []) fn()
  const savedAfterRing = JSON.parse(localMap.get(storageKey))
  assert.equal((savedAfterRing.recentFiles ?? []).length, 40, 'recentFiles ring must be bounded at 40')

  // Scenario 6: Sign-out (uid === null) clears everything including recentFiles!
  storageMod.setStorageUser(null)
  tabA.draftsFor(null)
  assert.equal(localMap.has(storageKey), false, 'sign-out must remove DRAFT_STORE completely')

  Object.defineProperty(globalThis, 'window', { value: prevWin, configurable: true, writable: true })
  Object.defineProperty(globalThis, 'document', { value: prevDoc, configurable: true, writable: true })
}

// ============================================================================
// Bug 3: AGY Wakeup EventNotice Intermediate LLM Output Folding
// ============================================================================
{
  globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
  Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
  Object.defineProperty(globalThis, 'document', { value: { documentElement: { lang: 'zh-CN' } }, configurable: true, writable: true })

  const i18nUrl = toDataUrl(transpile('../src/i18n.ts'))
  const activeStepUrl = toDataUrl(transpile('../src/terminal/activeStep.ts'))
  const rewindFilesUrl = toDataUrl(transpile('../src/terminal/rewindFiles.ts'))
  const shellCardUrl = toDataUrl(transpile('../src/terminal/shellCard.ts'))
  const stepFormatUrl = toDataUrl(transpile('../src/terminal/stepFormat.ts'))
  const convoItemsUrl = toDataUrl(
    transpile('../src/terminal/convoItems.ts', {
      '../i18n': i18nUrl,
      './activeStep': activeStepUrl,
      './rewindFiles': rewindFilesUrl,
      './shellCard': shellCardUrl,
    }),
  )
  const workGroupUrl = toDataUrl(transpile('../src/terminal/workGroup.ts', { './activeStep': activeStepUrl }))
  const convoSearchUrl = toDataUrl(
    transpile('../src/terminal/convoSearch.ts', {
      './convoItems': convoItemsUrl,
      './shellCard': shellCardUrl,
      './workGroup': workGroupUrl,
    }),
  )
  const convoFoldsUrl = toDataUrl(
    transpile('../src/terminal/convoFolds.ts', {
      '../i18n': i18nUrl,
      './convoItems': convoItemsUrl,
      './convoSearch': convoSearchUrl,
      './stepFormat': stepFormatUrl,
    }),
  )
  const { items } = await import(convoItemsUrl)
  const { itemKey } = await import(convoSearchUrl)
  const { computeFolds, isWakeNote } = await import(convoFoldsUrl)

  const entries = [
    { seq: 1, rev: 1, id: 'u1', role: 'user', parts: [{ kind: 'text', text: 'Run integration suite' }] },
    { seq: 2, rev: 1, id: 't1', role: 'assistant', parts: [{ kind: 'tool', tool: { id: 'c1', name: 'Read', title: 'Makefile', done: true } }] },
    { seq: 3, rev: 1, id: 't2', role: 'assistant', parts: [{ kind: 'tool', tool: { id: 'c2', name: 'Bash', title: 'make test', done: true } }] },
    { seq: 4, rev: 1, id: 'a1', role: 'assistant', parts: [{ kind: 'text', text: 'Started integration suite in background.' }] },
    { seq: 5, rev: 1, id: 'n1', role: 'note', parts: [{ kind: 'event', event: { kind: 'notice', level: 'notice', text: 'Background command is still running after 120s...' } }] },
    { seq: 6, rev: 1, id: 't3', role: 'assistant', parts: [{ kind: 'tool', tool: { id: 'c3', name: 'Read', title: 'suite.log', done: true } }] },
    { seq: 7, rev: 1, id: 't4', role: 'assistant', parts: [{ kind: 'tool', tool: { id: 'c4', name: 'Bash', title: 'grep FAIL suite.log', done: true } }] },
    { seq: 8, rev: 1, id: 'a2', role: 'assistant', parts: [{ kind: 'text', text: 'All tests passed.' }] },
    { seq: 9, rev: 1, id: 'u2', role: 'user', parts: [{ kind: 'text', text: 'Ship it.' }] },
  ]
  const list = items(entries, false, false)
  const folds = computeFolds(list, undefined, { foldLatest: true })
  const find = (k) => list.find((x) => itemKey(x) === k)

  assert.equal(folds.of.has(find('x4.0')), false, 'LLM text 1 before AGY EventNotice must remain visible')
  assert.equal(folds.of.has(find('a8.0')), false, 'LLM text 2 after AGY EventNotice must remain visible')
  assert.ok(folds.of.get(find('g2.0')), 'tool steps 1 must fold above LLM text 1')
  assert.ok(folds.of.get(find('g6.0')), 'tool steps 2 must fold above LLM text 2')
  assert.notEqual(folds.of.get(find('g2.0')), folds.of.get(find('g6.0')))

  // Warning & error notices must NOT act as wake notes
  assert.equal(isWakeNote({ kind: 'note', e: { seq: 1, rev: 1, id: 'w1', role: 'note', parts: [{ kind: 'event', event: { kind: 'notice', level: 'error', text: 'err' } }] } }), false)
  assert.equal(isWakeNote({ kind: 'note', e: { seq: 2, rev: 1, id: 'w2', role: 'note', parts: [{ kind: 'event', event: { kind: 'notice', level: 'warn', text: 'warn' } }] } }), false)
  assert.equal(isWakeNote({ kind: 'note', e: { seq: 3, rev: 1, id: 'w3', role: 'note', parts: [{ kind: 'event', event: { kind: 'notice', level: 'warning', text: 'warning' } }] } }), false)
}

// ============================================================================
// Bug 4: Thinking Translation Demand Pruning & Viewport / Active-Tab Gating
// ============================================================================
{
  const effects = []
  const postBatches = []
  let curMode = 'summarize'
  globalThis.__bug4Effects = effects
  globalThis.__bug4Api = async (method, path, body) => {
    if (method === 'GET' && path === '/api/me/translate') {
      return {
        enabled: true,
        mode: curMode,
        target_lang: 'zh-CN',
        aux_source: 'org',
        active_source: 'org',
        active_model: 'qwen-flash',
        conn_version: 'org:v1',
        org_aux: { configured: true, model: 'qwen-flash', allow_user: true },
        base_url: '',
        model: '',
        has_key: false,
      }
    }
    if (method === 'PUT' && path === '/api/me/translate') {
      curMode = body.mode ?? curMode
      return {
        enabled: body.enabled ?? true,
        mode: curMode,
        target_lang: body.target_lang ?? 'zh-CN',
        aux_source: 'org',
        active_source: 'org',
        active_model: 'qwen-flash',
        conn_version: 'org:v1',
        org_aux: { configured: true, model: 'qwen-flash', allow_user: true },
        base_url: '',
        model: '',
        has_key: false,
      }
    }
    if (method === 'POST' && path === '/api/translate/thoughts') {
      postBatches.push({ mode: body.mode, items: body.items.map((x) => x.text) })
      return {
        target_lang: body.target_lang,
        results: body.items.map((x, idx) => ({
          hash: `h-${idx}`,
          status: 'ok',
          text: `[${body.mode}] ${x.text.slice(0, 24)}`,
        })),
      }
    }
    return {}
  }
  const reactStub = toDataUrl(
    'export function useEffect(fn) { globalThis.__bug4Effects.push(fn) } export function useSyncExternalStore(_sub, snap) { return snap() }',
  )
  const apiStub = toDataUrl(
    'export class ApiError extends Error { constructor(s, c, m) { super(m); this.status = s; this.code = c } }\nexport function api(m, p, b) { return globalThis.__bug4Api(m, p, b) }\nexport function onAuthChange() { return () => {} }',
  )
  const storageUrl = toDataUrl(transpile('../src/storage.ts'))
  const tt = await import(
    toDataUrl(
      transpile('../src/terminal/thoughtTranslate.ts', {
        react: reactStub,
        '../api': apiStub,
        '../storage': storageUrl,
      }),
    ),
  )

  // (a) Enqueue 100 long Chinese/English thoughts, then deactivate 95 before BATCH_DELAY_MS drains:
  //     ONLY the 5 still-active items are sent in ONE single POST batch!
  await tt.ensureTranslateConfig(true)
  const cleanups = []
  const thoughts = Array.from(
    { length: 100 },
    (_, i) =>
      `Thought #${i}: Inspecting the full repository layout and verifying every single dependency graph edge carefully before making edits.`,
  )
  for (let i = 0; i < 100; i++) {
    effects.length = 0
    tt.useThoughtTranslation(thoughts[i], { active: true, priority: false })
    const itemCleanups = []
    for (const fn of effects) {
      const c = fn()
      if (typeof c === 'function') itemCleanups.push(c)
    }
    cleanups.push(itemCleanups)
  }
  // Deactivate the first 95 items (e.g. scrolled out of viewport or background tab) before 80ms timer fires
  for (let i = 0; i < 95; i++) {
    for (const c of cleanups[i]) c()
  }
  await new Promise((r) => setTimeout(r, 140))
  assert.equal(postBatches.length, 1, 'must send ONLY 1 single batch request for the 5 still-active items')
  assert.equal(postBatches[0].mode, 'summarize')
  assert.deepEqual(postBatches[0].items, thoughts.slice(95), 'only the 5 active items must be requested')

  // Completed 'done' cache entry remains readable even when opts.active flips to false (scrolled away & back)
  const cachedOffscreen = tt.useThoughtTranslation(thoughts[95], { active: false, priority: false })
  assert.equal(cachedOffscreen.status, 'done', 'completed cache entry must stay readable when active=false')
  assert.ok(cachedOffscreen.text?.startsWith('[summarize]'))

  // (b) Switching mode from 'translate' to 'summarize' clears queued unsent 'translate' items
  //     and only requests 'summarize' for currently active items.
  postBatches.length = 0
  await tt.saveTranslateConfig({ mode: 'translate' })
  const translateThoughts = Array.from(
    { length: 10 },
    (_, i) => `Translate-mode thought #${i}: Checking whether queued translate items are discarded on mode switch.`,
  )
  for (const txt of translateThoughts) {
    effects.length = 0
    tt.useThoughtTranslation(txt, { active: true, priority: false })
    for (const fn of effects) fn()
  }
  // Immediately switch to 'summarize' BEFORE the 80ms batch timer fires!
  await tt.saveTranslateConfig({ mode: 'summarize' })
  await new Promise((r) => setTimeout(r, 130))
  assert.equal(
    postBatches.filter((b) => b.mode === 'translate').length,
    0,
    'switching mode must clear queued unsent translate items',
  )

  // Now activate only 2 items under 'summarize'
  for (const txt of translateThoughts.slice(0, 2)) {
    effects.length = 0
    tt.useThoughtTranslation(txt, { active: true, priority: false })
    for (const fn of effects) fn()
  }
  await new Promise((r) => setTimeout(r, 130))
  assert.equal(postBatches.length, 1, 'only 1 summarize batch for the 2 active items')
  assert.equal(postBatches[0].mode, 'summarize')
  assert.deepEqual(postBatches[0].items, translateThoughts.slice(0, 2))

  // Wiring check in Conversation.tsx: ConvoActiveOf + useInViewport + no global open bypass
  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  assert.match(convoSrc, /const ConvoActiveOf = createContext<boolean>\(true\)/, 'Conversation.tsx must define ConvoActiveOf context')
  assert.match(convoSrc, /<ConvoActiveOf\.Provider value=\{active !== false\}>/, 'ConversationView must provide ConvoActiveOf')
  assert.match(convoSrc, /function useInViewport\(el: HTMLElement \| null\): boolean/, 'Conversation.tsx must define live useInViewport')
  assert.match(convoSrc, /active:\s*convoActive && !isStreaming && inView/, 'Thinking must gate translation on convoActive && !isStreaming && inView')
  assert.match(convoSrc, /priority:\s*manual === true && inView/, 'Thinking priority must only trigger on explicit manual toggle in viewport')
  assert.match(convoSrc, /active:\s*convoActive && inView && !!previewThoughtText/, 'Work preview must gate translation on convoActive && inView')
}

console.log('test-workbench-bugs-123: all passed')
