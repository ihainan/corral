import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

function loadTs(rel) {
  const { outputText } = ts.transpileModule(readSrc(rel), {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

const lease = await loadTs('../src/terminal/paneLeasePolicy.ts')
const paneWsMsg = await loadTs('../src/terminal/paneWsMsg.ts')
const mobile = await loadTs('../src/terminal/mobileRoundTripPolicy.ts')
const diffPol = await loadTs('../src/terminal/threeScopeDiffPolicy.ts')
const shellCard = await loadTs('../src/terminal/shellCard.ts')

// ============================================================================
// 1. 5-state x 3-action PaneTerminal lease matrix + auto-reply & replaced guard
// ============================================================================
{
  const actions = ['input', 'auto_reply', 'resize']
  const states = [
    { name: 'control_active', snap: { lease: 'control', hasActiveController: true, historyReplaying: false, tabActive: true }, allow: true },
    { name: 'control_replaying', snap: { lease: 'control', hasActiveController: true, historyReplaying: true, tabActive: true }, allow: false },
    { name: 'control_bg_tab', snap: { lease: 'control', hasActiveController: true, historyReplaying: false, tabActive: false }, allow: false },
    { name: 'readonly_other', snap: { lease: 'readonly', hasActiveController: true, historyReplaying: false, tabActive: true }, allow: false },
    { name: 'readonly_none', snap: { lease: 'readonly', hasActiveController: false, historyReplaying: false, tabActive: true }, allow: false },
    { name: 'replaced', snap: { lease: 'replaced', hasActiveController: true, historyReplaying: false, tabActive: true }, allow: false },
    { name: 'connecting', snap: { lease: 'connecting', hasActiveController: false, historyReplaying: false, tabActive: true }, allow: false },
    { name: 'closed', snap: { lease: 'closed', hasActiveController: false, historyReplaying: false, tabActive: true }, allow: false },
  ]
  for (const row of states) {
    for (const act of actions) {
      assert.equal(
        lease.canTransmitPaneAction(row.snap, act),
        row.allow,
        `state=${row.name} action=${act} should be ${row.allow}`,
      )
    }
  }

  // Replaced terminal state NEVER auto-reclaims on reconnect.
  assert.equal(lease.shouldAutoReclaimOnReconnect('control'), true)
  assert.equal(lease.shouldAutoReclaimOnReconnect('replaced'), false)
  assert.equal(lease.shouldAutoReclaimOnReconnect('readonly'), false)
  assert.equal(lease.shouldRequestReadonlyOnConnect({ priorLease: 'replaced' }), true)
  assert.equal(lease.shouldRequestReadonlyOnConnect({ priorLease: 'readonly' }), true)
  assert.equal(lease.shouldRequestReadonlyOnConnect({ priorLease: 'control' }), false)
  assert.equal(lease.shouldRequestReadonlyOnConnect({ initialReadonly: true }), true)

  // Honest lease banner distinguishes readonly with active controller vs no active controller.
  assert.equal(
    lease.describePaneLeaseBanner({ lease: 'readonly', hasActiveController: true, historyReplaying: false, tabActive: true }).labelKey,
    'paneLease.readonlyOther',
  )
  assert.equal(
    lease.describePaneLeaseBanner({ lease: 'readonly', hasActiveController: false, historyReplaying: false, tabActive: true }).labelKey,
    'paneLease.readonlyNone',
  )
  assert.equal(
    lease.describePaneLeaseBanner({ lease: 'replaced', hasActiveController: true, historyReplaying: false, tabActive: true }).action,
    'reclaim',
  )
  assert.equal(
    lease.describePaneLeaseBanner({ lease: 'control', hasActiveController: true, historyReplaying: false, tabActive: true }).action,
    'release',
  )

  // Auto-reply detector matches DA1/DA2/DA3, DSR/CPR, DECRPM, XTVERSION, OSC 4/10/11/12/52.
  const autoReplies = [
    '\x1b[?62;22c', // DA1
    '\x1b[>0;276;0c', // DA2
    '\x1b[=0c', // DA3
    '\x1b[0n', // DSR
    '\x1b[12;34R', // CPR
    '\x1b[?2004;2$y', // DECRPM
    '\x1bP>|xterm.js(5.5.0)\x1b\\', // XTVERSION
    '\x1b]10;rgb:ffff/ffff/ffff\x07', // OSC 10 BEL
    '\x1b]11;rgb:1414/1616/1a1a\x1b\\', // OSC 11 ST
    '\x1b]4;1;rgb:cc/00/00\x07', // OSC 4
    '\x1b]52;c;aGVsbG8=\x07', // OSC 52
    '\x1b[?62;22c\x1b[1;1R', // concatenated DA1 + CPR
  ]
  for (const seq of autoReplies) {
    assert.equal(lease.isTerminalAutoReplyPayload(seq), true, `expected auto-reply match for ${JSON.stringify(seq)}`)
  }
  for (const normal of ['a', 'ls -la\r', '\x1b', '\x1b[A', '\x03', 'y\r', '\x1b\r']) {
    assert.equal(lease.isTerminalAutoReplyPayload(normal), false, `expected normal input for ${JSON.stringify(normal)}`)
  }

  // Reducer transitions & paneWsMsg classification
  let s = lease.initialPaneLease(true)
  assert.equal(s.lease, 'connecting')
  assert.equal(s.lastEffectiveLease, null)
  s = lease.applyPaneLeaseEvent(s, { type: 'lease', state: 'control', hasController: true })
  assert.equal(s.lastEffectiveLease, 'control')
  assert.equal(lease.canTransmitPaneAction(s, 'input'), true)
  s = lease.applyPaneLeaseEvent(s, { type: 'replay_start' })
  assert.equal(lease.canTransmitPaneAction(s, 'auto_reply'), false)
  s = lease.applyPaneLeaseEvent(s, { type: 'replay_end' })
  assert.equal(lease.canTransmitPaneAction(s, 'auto_reply'), true)
  s = lease.applyPaneLeaseEvent(s, { type: 'lease', state: 'replaced', hasController: true })
  assert.equal(s.lastEffectiveLease, 'replaced')
  assert.equal(lease.canTransmitPaneAction(s, 'input'), false)

  // P2-04: replaced -> closed -> reconnect MUST preserve passive ?readonly=1 state
  // until user explicitly triggers explicit_reclaim_arm!
  s = lease.applyPaneLeaseEvent(s, { type: 'closed' })
  assert.equal(s.lease, 'closed')
  assert.equal(s.lastEffectiveLease, 'replaced', 'closed event must preserve lastEffectiveLease=replaced')
  assert.equal(
    lease.shouldRequestReadonlyOnConnect({ initialReadonly: false, priorSnapshot: s }),
    true,
    'reconnecting after replaced->closed must pass ?readonly=1',
  )
  s = lease.applyPaneLeaseEvent(s, { type: 'connecting' })
  assert.equal(s.lease, 'connecting')
  assert.equal(s.lastEffectiveLease, 'replaced', 'connecting event must preserve lastEffectiveLease=replaced')
  assert.equal(
    lease.shouldRequestReadonlyOnConnect({ initialReadonly: false, priorSnapshot: s }),
    true,
    'during reconnect handshake after replaced->closed, shouldRequestReadonlyOnConnect stays true',
  )
  // Explicit user reclaim clears lastEffectiveLease so takeover connect is permitted.
  s = lease.applyPaneLeaseEvent(s, { type: 'explicit_reclaim_arm' })
  assert.equal(s.lastEffectiveLease, null)
  assert.equal(
    lease.shouldRequestReadonlyOnConnect({ initialReadonly: false, priorSnapshot: s }),
    false,
    'after explicit_reclaim_arm, reconnect may reclaim control',
  )

  // readonly -> closed -> reconnect also preserves passive ?readonly=1 state
  let sRo = lease.initialPaneLease(true)
  sRo = lease.applyPaneLeaseEvent(sRo, { type: 'lease', state: 'readonly', hasController: false })
  sRo = lease.applyPaneLeaseEvent(sRo, { type: 'closed' })
  assert.equal(sRo.lastEffectiveLease, 'readonly')
  assert.equal(lease.shouldRequestReadonlyOnConnect({ initialReadonly: false, priorSnapshot: sRo }), true)

  assert.deepEqual(
    paneWsMsg.classifyPaneWsMessage(JSON.stringify({ t: 'lease', state: 'readonly', has_controller: true }), 0),
    { kind: 'lease', state: 'readonly', hasController: true },
  )
  assert.deepEqual(paneWsMsg.classifyPaneWsMessage(JSON.stringify({ t: 'replay_start' }), 0), { kind: 'replay_start' })
  assert.deepEqual(paneWsMsg.classifyPaneWsMessage(JSON.stringify({ t: 'replay_end' }), 0), { kind: 'replay_end' })
}

// ============================================================================
// 2. Mobile (< 700px) single-hand round-trip & per-session isolation
// ============================================================================
{
  // Bottom nav visible on mobile top-level lists, hidden inside conversation detail or active /t/:id terminal.
  assert.equal(mobile.shouldShowMobileBottomNav({ path: '/', inMobileDetail: false, isPhone: true }), true)
  assert.equal(mobile.shouldShowMobileBottomNav({ path: '/t', inMobileDetail: false, isPhone: true }), true)
  assert.equal(mobile.shouldShowMobileBottomNav({ path: '/agents', inMobileDetail: true, isPhone: true }), false)
  assert.equal(mobile.shouldShowMobileBottomNav({ path: '/t/sess-123', inMobileDetail: false, isPhone: true }), false)
  assert.equal(mobile.shouldShowMobileBottomNav({ path: '/w/sess-123', inMobileDetail: false, isPhone: true }), false)
  assert.equal(mobile.shouldShowMobileBottomNav({ path: '/', inMobileDetail: false, isPhone: false }), false)

  // Thumb-zone + FAB visible on mobile Agents list when not cold-start.
  assert.equal(mobile.shouldShowMobileNewAgentFab({ isPhone: true, screen: 'list', isColdStart: false }), true)
  assert.equal(mobile.shouldShowMobileNewAgentFab({ isPhone: true, screen: 'list', isColdStart: false, mobileView: 'inbox' }), false)
  assert.equal(mobile.shouldShowMobileNewAgentFab({ isPhone: true, screen: 'chat', isColdStart: false }), false)
  assert.equal(mobile.shouldShowMobileNewAgentFab({ isPhone: true, screen: 'list', isColdStart: true }), false)
  assert.equal(mobile.shouldShowMobileNewAgentFab({ isPhone: false, screen: 'list', isColdStart: false }), false)

  // Mobile zero-active-sessions Inbox reachability contract:
  // 1) When mobileView === 'inbox', PhoneList MUST still render even if sessions are loading
  //    (sessionsLoaded === false) or entryCount === 0 (all overnight agents finished/exited).
  assert.equal(
    mobile.shouldRenderMobilePhoneList({
      stack: true,
      screen: 'list',
      sessionsLoaded: true,
      entryCount: 0,
      coldStartOnboardingHold: false,
      mobileView: 'inbox',
    }),
    true,
    'mobile /inbox with 0 active sessions must still render PhoneList',
  )
  assert.equal(
    mobile.shouldRenderMobilePhoneList({
      stack: true,
      screen: 'list',
      sessionsLoaded: false,
      entryCount: 0,
      coldStartOnboardingHold: false,
      mobileView: 'inbox',
    }),
    true,
    'mobile /inbox while sessions are still loading must still render PhoneList',
  )
  assert.equal(
    mobile.shouldRenderMobilePhoneList({
      stack: true,
      screen: 'list',
      sessionsLoaded: true,
      entryCount: 0,
      coldStartOnboardingHold: true,
      mobileView: 'inbox',
    }),
    false,
    'coldStartOnboardingHold suppresses PhoneList',
  )
  assert.equal(
    mobile.shouldRenderMobilePhoneList({
      stack: true,
      screen: 'chat',
      sessionsLoaded: true,
      entryCount: 0,
      coldStartOnboardingHold: false,
      mobileView: 'inbox',
    }),
    false,
    'screen=chat must not render PhoneList',
  )
  assert.equal(
    mobile.shouldRenderMobilePhoneList({
      stack: true,
      screen: 'list',
      sessionsLoaded: true,
      entryCount: 0,
      coldStartOnboardingHold: false,
      mobileView: 'tree',
    }),
    false,
    'mobile Projects tab with 0 active sessions falls through to empty-sessions card',
  )
  assert.equal(
    mobile.shouldRenderMobilePhoneList({
      stack: true,
      screen: 'list',
      sessionsLoaded: true,
      entryCount: 2,
      coldStartOnboardingHold: false,
      mobileView: 'tree',
    }),
    true,
    'mobile Projects tab with active sessions renders PhoneList',
  )
  assert.equal(
    mobile.shouldRenderMobilePhoneList({
      stack: false,
      screen: 'list',
      sessionsLoaded: true,
      entryCount: 0,
      coldStartOnboardingHold: false,
      mobileView: 'inbox',
    }),
    false,
    'non-stack desktop must not render PhoneList',
  )

  // 2) On mobile Projects empty-sessions screen, show Projects | Inbox switcher whenever
  //    pendingTotal > 0 or deliveriesCount > 0 (and not in cold-start host setup).
  assert.equal(
    mobile.shouldShowMobileEmptyInboxSwitcher({
      stack: true,
      screen: 'list',
      coldStartMode: false,
      pendingTotal: 1,
      deliveriesCount: 0,
    }),
    true,
  )
  assert.equal(
    mobile.shouldShowMobileEmptyInboxSwitcher({
      stack: true,
      screen: 'list',
      coldStartMode: false,
      pendingTotal: 0,
      deliveriesCount: 3,
    }),
    true,
  )
  assert.equal(
    mobile.shouldShowMobileEmptyInboxSwitcher({
      stack: true,
      screen: 'list',
      coldStartMode: false,
      pendingTotal: 0,
      deliveriesCount: 0,
    }),
    false,
  )
  assert.equal(
    mobile.shouldShowMobileEmptyInboxSwitcher({
      stack: true,
      screen: 'list',
      coldStartMode: true,
      pendingTotal: 2,
      deliveriesCount: 2,
    }),
    false,
  )
  assert.equal(
    mobile.shouldShowMobileEmptyInboxSwitcher({
      stack: false,
      screen: 'list',
      coldStartMode: false,
      pendingTotal: 2,
      deliveriesCount: 2,
    }),
    false,
  )
  assert.equal(
    mobile.shouldShowMobileEmptyInboxSwitcher({
      stack: true,
      screen: 'chat',
      coldStartMode: false,
      pendingTotal: 2,
      deliveriesCount: 2,
    }),
    false,
  )

  // Inline [Chat | Terminal] toggle allowed on narrow phones (no 900px gate).
  assert.equal(
    mobile.canShowInlineTerminalToggle({ canDockTerminal: true, hasViewOf: true, hasConvoOf: true, splitShown: false }),
    true,
  )
  assert.equal(
    mobile.canShowInlineTerminalToggle({ canDockTerminal: true, hasViewOf: true, hasConvoOf: true, splitShown: true }),
    false,
  )

  // Per-session isolation across Corral Dev, newly created agent, and resumed historical conversation.
  let rt = mobile.createMobileRoundTripState()
  rt = mobile.setMobileSessionDraft(rt, 'corral-dev', 'half typed approval note')
  rt = mobile.switchMobileSessionView(rt, 'corral-dev', 'terminal', { top: 420, pinned: false })
  assert.equal(mobile.getMobileConvoView(rt.views, 'corral-dev'), 'terminal')
  assert.equal(mobile.getMobileConvoView(rt.views, 'new-agent-1'), 'chat')
  assert.equal(mobile.getMobileConvoView(rt.views, 'resumed-hist-2'), 'chat')
  assert.equal(mobile.getMobileSessionDraft(rt, 'new-agent-1'), '')
  // Return to corral-dev chat: draft and scroll preserved 100%.
  rt = mobile.switchMobileSessionView(rt, 'corral-dev', 'chat')
  assert.equal(mobile.getMobileConvoView(rt.views, 'corral-dev'), 'chat')
  assert.equal(mobile.getMobileSessionDraft(rt, 'corral-dev'), 'half typed approval note')
  assert.deepEqual(rt.scrolls['corral-dev'], { top: 420, pinned: false })
}

// ============================================================================
// 3. 3-scope diff (turn | work | base) full file list & cross-session reset + quiet QuotaChip
// ============================================================================
{
  const fiveFiles = Array.from({ length: 5 }, (_, i) => ({
    path: `src/file_${i + 1}.ts`,
    add: 10 + i,
    del: i,
    tools: [{ id: `t${i}`, patch: [] }],
  }))
  const items = [
    { kind: 'answer', key: 'turn-1', edits: { files: fiveFiles.slice(0, 2), add: 21, del: 1 } },
    { kind: 'answer', key: 'turn-2', edits: { files: fiveFiles, add: 60, del: 10 } },
  ]
  // Never truncated to top-3; returns all 5 files.
  const latest = diffPol.extractAllTurnEdits(items)
  assert.equal(latest.turnKey, 'turn-2')
  assert.equal(latest.files.length, 5)
  assert.equal(latest.totalFiles, 5)
  assert.equal(latest.add, 60)
  assert.equal(latest.del, 10)

  // Preferred turn key selects that specific turn.
  const specific = diffPol.extractAllTurnEdits(items, 'turn-1')
  assert.equal(specific.turnKey, 'turn-1')
  assert.equal(specific.files.length, 2)
  assert.ok(!specific.missingRequestedTurn)

  // Batch 2 / Change 05: Explicit non-empty preferredTurnKey that is absent MUST NOT
  // silently fall back to another turn's edits — returns missingRequestedTurn: true!
  const missingTurn = diffPol.extractAllTurnEdits(items, 'turn-old-evicted')
  assert.deepEqual(missingTurn, {
    turnKey: 'turn-old-evicted',
    files: [],
    add: 0,
    del: 0,
    totalFiles: 0,
    missingRequestedTurn: true,
  })
  const missingOnEmpty = diffPol.extractAllTurnEdits([], 'turn-old-evicted')
  assert.equal(missingOnEmpty.missingRequestedTurn, true)
  assert.equal(missingOnEmpty.files.length, 0)

  // Switching to a conversation with no turn edits resets cleanly to null (no bleed).
  assert.equal(diffPol.extractAllTurnEdits([{ kind: 'answer', key: 'empty-turn' }]), null)
  assert.equal(diffPol.extractAllTurnEdits([]), null)

  // 3 scopes available when base exists; 2 scopes when no base.
  assert.deepEqual([...diffPol.resolveAvailableDiffScopes({ hasBase: true })], ['turn', 'work', 'base'])
  assert.deepEqual([...diffPol.resolveAvailableDiffScopes({ hasBase: false })], ['turn', 'work'])
  assert.equal(diffPol.normalizeDiffScope('base', { hasBase: false }), 'work')
  assert.equal(diffPol.normalizeDiffScope('turn', { hasBase: false }), 'turn')

  // Quiet QuotaChip remaining % calculation: 100 - clamp(round(used), 0, 100).
  assert.deepEqual(
    diffPol.computeQuietQuotaRemaining({ fiveHour: { used: 22, expired: false }, weekly: { used: 41, expired: false } }),
    { windowKind: 'five_hour', usedPct: 22, remainingPct: 78, expired: false },
  )
  assert.deepEqual(
    diffPol.computeQuietQuotaRemaining({ fiveHour: { used: 112, expired: false } }),
    { windowKind: 'five_hour', usedPct: 100, remainingPct: 0, expired: false },
  )
  assert.deepEqual(
    diffPol.computeQuietQuotaRemaining({ fiveHour: { used: 85, expired: true } }),
    { windowKind: 'five_hour', usedPct: 0, remainingPct: 100, expired: true },
  )
  assert.deepEqual(
    diffPol.computeQuietQuotaRemaining({ weekly: { used: 41, expired: false } }),
    { windowKind: 'weekly', usedPct: 41, remainingPct: 59, expired: false },
  )
  assert.equal(diffPol.computeQuietQuotaRemaining({}), null)
}

// ============================================================================
// 4. Static wiring verification across app.tsx, palette.tsx, dock.tsx, Conversation.tsx
// ============================================================================
{
  const appSrc = readSrc('../src/app.tsx')
  assert.match(appSrc, /path === '\/t'\) return tabs \? <TerminalTabs current=\{TERMINALS\} \/> : <Shell active="terminals"><MobileTerminalsPage \/><\/Shell>/)
  assert.match(appSrc, /key: 'terminals', href: '\/t'/)

  const paletteSrc = readSrc('../src/palette.tsx')
  for (const key of ['c inbox', 'c wb-draft-tab', 'c toggle-dock']) {
    assert.ok(paletteSrc.includes(`'${key}'`), `palette.tsx must expose command ${key}`)
  }
  assert.equal(paletteSrc.includes("'c adhoc-term'"), false, 'palette.tsx must not expose removed adhoc-term command')

  const dockSrc = readSrc('../src/terminal/dock.tsx')
  assert.match(dockSrc, /dock\.pinDir/)
  assert.match(dockSrc, /gch\.scopeTurn/)
  assert.match(dockSrc, /tab === 'terminal'/)

  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  assert.match(convoSrc, /HostPortForwardChip/)
  assert.match(convoSrc, /wb\.quotaRemainingFiveHour/)
  assert.match(convoSrc, /wb-quota-pop/)

  const paneTermSrc = readSrc('../src/terminal/PaneTerminal.tsx')
  assert.match(paneTermSrc, /priorSnapshot:\s*leaseRef\.current/, 'PaneTerminal must pass priorSnapshot to shouldRequestReadonlyOnConnect')
  assert.match(paneTermSrc, /type:\s*'explicit_reclaim_arm'/, 'PaneTerminal must arm explicit_reclaim_arm on explicit takeover while closed')

  const mobileTermSrc = readSrc('../src/pages/MobileTerminalsPage.tsx')
  assert.ok(mobileTermSrc.includes("'/api/sessions'"))
  assert.ok(mobileTermSrc.includes("'/api/discovered-shells'"))
  assert.ok(mobileTermSrc.includes('`/api/hosts/${sh.host_id}`'))
  assert.match(
    mobileTermSrc,
    /!s\.observed\s*&&\s*!s\.id\.startsWith\('obs_'\)\s*&&\s*s\.state !== 'exited'/,
    'MobileTerminalsPage must exclude 0-PTY observed sessions from active PTY terminal list',
  )

  const termTabsSrc = readSrc('../src/pages/TerminalTabs.tsx')
  assert.match(
    termTabsSrc,
    /!x\.observed\s*&&\s*!x\.id\.startsWith\('obs_'\)/,
    'TerminalTabs must exclude 0-PTY observed sessions from active /t terminal tabs',
  )
  assert.equal(
    termTabsSrc.includes('openAdHocTerminalDialog'),
    false,
    'TerminalTabs must not reference removed AdHocTerminalDialog',
  )
  assert.equal(
    mobileTermSrc.includes('openAdHocTerminalDialog'),
    false,
    'MobileTerminalsPage must not reference removed AdHocTerminalDialog',
  )
  assert.equal(
    existsSync(fileURLToPath(new URL('../src/components/AdHocTerminalDialog.tsx', import.meta.url))),
    false,
    'AdHocTerminalDialog.tsx must be removed',
  )

  // Batch 2 / Change 05 & 06 static wiring checks
  assert.match(dockSrc, /gch\.scopeTurnMissing/, 'dock.tsx must display missing turn snapshot notice')
  assert.match(dockSrc, /data-diff-path/, 'dock.tsx must bind data-diff-path on turn diff file sections')
  assert.match(dockSrc, /onQuoteSelection/, 'dock.tsx must forward onQuoteSelection to DockFiles/TextPreview')
  assert.match(convoSrc, /convo-review-card/, 'Conversation.tsx must render semantic collapsible review card')
  assert.match(convoSrc, /convo-lines-btn/, 'Conversation.tsx must render clickable +add -del diff jump button')
  assert.match(convoSrc, /buildFailureFixDraft/, 'Conversation.tsx must wire failure fix draft helper')

  // Mobile zero-active-sessions Inbox reachability wiring in AgentsChat.tsx
  const agentsChatSrc = readSrc('../src/pages/AgentsChat.tsx')
  assert.match(
    agentsChatSrc,
    /shouldRenderMobilePhoneList\(\{[\s\S]*?mobileView,[\s\S]*?\}\)\s*\)\s*\{\s*return\s*\(\s*<PhoneList[\s\S]*?all=\{sessions \?\? EMPTY_SESSIONS\}/,
    'AgentsChat.tsx must render PhoneList via shouldRenderMobilePhoneList with sessions ?? EMPTY_SESSIONS',
  )
  assert.match(
    agentsChatSrc,
    /\{!hasAnyAgent && viewKey !== 'inbox' && \(\s*<div className="agents-phone-no-agents">/,
    'PhoneList must hide .agents-phone-no-agents when viewKey === inbox',
  )
  assert.match(
    agentsChatSrc,
    /shouldShowMobileEmptyInboxSwitcher\(\{[\s\S]*?pendingTotal:\s*inboxV2\.pendingTotal,[\s\S]*?deliveriesCount:\s*inboxSnap\.deliveries\.length,[\s\S]*?\}\)/,
    'AgentsChat.tsx must gate empty-sessions mobile Inbox switcher via shouldShowMobileEmptyInboxSwitcher',
  )
  assert.match(
    agentsChatSrc,
    /\{sidebarViewSwitcher\}\s*<div className="agents-phone-empty-body">\{node\}<\/div>/,
    'AgentsChat.tsx must stack sidebarViewSwitcher above .agents-phone-empty-body on mobile empty-sessions screen',
  )
}

// ============================================================================
// 5. Batch 2 / Change 06: buildFailureFixDraft truncation & secret masking
// ============================================================================
{
  const secretCmd = 'API_KEY=supersecretvalue123 curl -H "Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.abcdef123456" https://user:myPass99@api.example.com/v1'
  const repeatedLines = [
    'init step ok',
    'sk-proj-1234567890abcdefghijklmnop failed',
    'TOKEN=ghp_12345678901234567890123456',
    'DB_PASSWORD="TopSecretPassword!"',
    ...Array.from({ length: 40 }, (_, i) => `log line ${i + 1}`),
    'same warning line',
    'same warning line',
    'same warning line',
    'same warning line',
    'FATAL: exit status 2',
  ].join('\n')

  const draft = shellCard.buildFailureFixDraft({
    cmd: secretCmd,
    exitCode: 2,
    stderr: repeatedLines,
  })
  assert.ok(draft.includes('退出码 2'), 'draft must include exit code')
  assert.ok(!draft.includes('supersecretvalue123'), 'API_KEY value must be masked')
  assert.ok(!draft.includes('eyJhbGciOiJIUzI1NiJ9'), 'Bearer token must be masked')
  assert.ok(!draft.includes('myPass99'), 'URL basic-auth password must be masked')
  assert.ok(!draft.includes('sk-proj-1234567890abcdefghijklmnop'), 'sk- token must be masked')
  assert.ok(!draft.includes('TopSecretPassword'), 'PASSWORD value must be masked')
  assert.ok(draft.includes('Bearer ***'), 'Bearer token shape preserved as Bearer ***')
  assert.ok(draft.includes('API_KEY=***'), 'API_KEY shape preserved as API_KEY=***')
  assert.ok(draft.includes('repeated 3 more times'), 'consecutive duplicate lines collapsed')
  assert.ok(draft.includes('FATAL: exit status 2'), 'final error tail preserved')
  assert.ok(draft.includes('已截断'), 'over-limit output must note truncation')

  // Direct secret masking check for sk- and AKIA shapes
  const masked = shellCard.maskFailureSecrets('key=sk-ant-1234567890abcdef1234 aws=AKIAIOSFODNN7EXAMPLE')
  assert.equal(masked, 'key=sk-*** aws=AKIA***')

  // Character-cap check (~1800 chars) on very long lines
  const hugeLine = 'E'.repeat(3000)
  const capped = shellCard.buildFailureFixDraft({ cmd: 'npm test', exitCode: 1, stderr: hugeLine })
  assert.ok(capped.includes('已截断'), 'over-1800-char output must note truncation')
  assert.ok(capped.length < 2200, `draft length must stay bounded, got ${capped.length}`)
}

console.log('m5 mobile & context panel tests: ok')
