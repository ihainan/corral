import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function transpileToDataURL(relPath, transforms = []) {
  const full = fileURLToPath(new URL(relPath, import.meta.url))
  let src = readFileSync(full, 'utf8')
  for (const [from, to] of transforms) src = src.replace(from, to)
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

// Stub localStorage for Node.
globalThis.localStorage = {
  getItem: () => null,
  setItem: () => {},
}

const sessionNameUrl = transpileToDataURL('../src/terminal/sessionName.ts', [
  ["import { t } from '../i18n'", 'const t = (k) => k'],
])
const sideStateUrl = transpileToDataURL('../src/terminal/sideState.ts')
const agentOrderUrl = transpileToDataURL('../src/terminal/agentOrder.ts')
const screenDecorUrl = transpileToDataURL('../src/terminal/screenDecor.ts')
const wrapWidthUrl = transpileToDataURL('../src/terminal/wrapWidth.ts')
const askScreenUrl = transpileToDataURL('../src/terminal/askScreen.ts', [
  ["'./screenDecor'", `'${screenDecorUrl}'`],
  ["'./wrapWidth'", `'${wrapWidthUrl}'`],
])
const menuUrl = transpileToDataURL('../src/terminal/menu.ts', [["'./screenDecor'", `'${screenDecorUrl}'`]])
const agentTabPolicyUrl = transpileToDataURL('../src/terminal/agentTabPolicy.ts')
const tmuxRowUrl = transpileToDataURL('../src/terminal/tmuxRow.ts', [
  ["import type { HerdrAgent, SessionInfo } from '../api'", ''],
  ["import { readAskScreen } from './askScreen'", `import { readAskScreen } from '${askScreenUrl}'`],
  // (Only the module path: the imported names grow, and an exact line silently stopped matching.)
  ["from './menu'", `from '${menuUrl}'`],
])
const agentsUrl = transpileToDataURL('../src/terminal/agents.ts', [
  ["import { useEffect, useState } from 'react'", 'const useEffect = () => {}; const useState = (v) => [typeof v === "function" ? v() : v, () => {}]'],
  ["import { api, authGen, onAuthChange, type HerdrAgent, type HerdrSummary, type Host, type SessionInfo, type TmuxSummary } from '../api'", 'const api = () => Promise.resolve([]); const authGen = () => 1; const onAuthChange = () => () => {}'],
  [/import\s+\{[^}]*\}\s+from\s+['"]\.\.\/loadRetry['"]/, 'const bindLoadRetryBrowserEvents = () => () => {}; const createLoadRetryController = () => ({ trigger() {}, retryNow() {}, onVisibilityChange() {}, onOnline() {}, markLoaded() {}, reset() {}, cancel() {}, isAutoRetrying: () => false, isFatalStopped: () => false, isInFlight: () => false }); const isRetryableBootError = () => false'],
  ["import { getPrefs, usePrefs } from '../prefs'", 'const getPrefs = () => ({ notifySubagents: "needs" }); const usePrefs = getPrefs'],
  [
    "import { isPushConnected, isPushHostCovered, onPushAgents, onPushStateChange, watchPushHosts } from './pushEvents'",
    'const isPushConnected = () => false; const isPushHostCovered = () => false; const onPushAgents = () => () => {}; const onPushStateChange = () => () => {}; const watchPushHosts = () => () => {}',
  ],
  [
    /import\s+\{[^}]*\}\s+from\s+['"]\.\/pushEventsLogic['"]/,
    'const AGENTS_COVER_GAIN_THROTTLE_MS = 2500; const agentsNextPollDelay = () => 3000; const allVisibleHostsCovered = () => false; const createAgentsHintCoalescer = () => ({ trigger() {}, cancel() {} }); const createSessionsFreshness = () => ({ seq: 0, dirtySeq: 0, lastSuccessStartSeq: 0, lastFailed: false }); const markSessionsDirty = (s) => s; const beginSessionsRead = (s) => ({ state: s, startSeq: 1 }); const succeedSessionsRead = (s) => s; const failSessionsRead = (s) => s; const isSessionsListCurrent = () => false; const needsSessionsCatchUp = () => false',
  ],
  ["from './sessionName'", `from '${sessionNameUrl}'`],
  ["from './sideState'", `from '${sideStateUrl}'`],
  ["from './tmuxRow'", `from '${tmuxRowUrl}'`],
])

const askTextData = JSON.parse(readFileSync(fileURLToPath(new URL('../src/terminal/askTextData.json', import.meta.url)), 'utf8'))
const { agentKey } = await import(sessionNameUrl)
const { buildAgentGroups } = await import(agentOrderUrl)
const { resolvePaneHeader } = await import(agentTabPolicyUrl)
const {
  isExplicitTmuxWindow,
  isTmuxHostTitle,
  resolveTmuxRowLabels,
  tmuxCwdName,
  tmuxRowTitle,
  tmuxSessionGroupKey,
  tmuxSingleSubtitle,
  tmuxWaitingNow,
} = await import(tmuxRowUrl)
const {
  listAgents,
  waitingAgents,
  workingAgents,
  sessionAgents,
  answeredHerdr,
  paneName,
  paneWaits,
  noteSessions,
  currentHerdrSnapshot,
  rowTitle,
} = await import(agentsUrl)

function makeSession(overrides) {
  return {
    id: 'sess-1',
    host_id: 7,
    host_name: 'devbox',
    state: 'running',
    created_at: 1000,
    viewers: 1,
    cols: 120,
    rows: 40,
    title: 'dev',
    persistence: 'tmux',
    mux_session: 'dev',
    ...overrides,
  }
}

// 1. Multi-pane tmux session expands into separate AgentRows sorted waiting-first.
{
  const tmuxSess = makeSession({
    id: 'tmux-1',
    mux_session: 'dev',
    meta: {
      t: 'tmux',
      session: 'dev',
      session_id: '$0',
      server_pid: '4321',
      waiting: 1,
      focused_window: '@0',
      focused_pane: '%1',
      workspaces: [
        {
          id: '@0',
          label: 'backend',
          number: 0,
          status: 'blocked',
          focused: true,
          agents: [
            {
              pane_id: '%0',
              agent: 'claude',
              status: 'blocked',
              title: 'Approve migration',
              cwd: '/home/alice/api',
              session: '11111111-1111-1111-1111-111111111111',
              since: 5000,
              wait_kind: 'approve',
            },
          ],
        },
        {
          id: '@1',
          label: 'frontend',
          number: 1,
          status: 'working',
          focused: false,
          agents: [
            {
              pane_id: '%2',
              agent: 'claude',
              status: 'idle',
              title: 'UI cleanup',
              cwd: '/home/alice/web',
              session: '22222222-2222-2222-2222-222222222222',
              since: 4000,
            },
            {
              pane_id: '%3',
              agent: 'codex',
              status: 'working',
              title: 'Fix auth | cli',
              cwd: '/home/alice/cli',
              session: '33333333-3333-3333-3333-333333333333',
              since: 6000,
            },
          ],
        },
      ],
    },
  })

  // Empty tmux session (no agents at all) and tmux session without meta yet.
  const emptyTmux = makeSession({
    id: 'tmux-empty',
    mux_session: 'shells',
    meta: {
      t: 'tmux',
      session: 'shells',
      session_id: '$1',
      server_pid: '4321',
      waiting: 0,
      workspaces: [],
    },
  })
  const noMetaTmux = makeSession({
    id: 'tmux-nometa',
    mux_session: 'fresh',
    meta: undefined,
  })

  // Herdr session alongside tmux sessions to verify coexistence and zero key collision.
  const herdrSess = makeSession({
    id: 'herdr-1',
    persistence: 'herdr',
    mux_session: 'default',
    meta: {
      t: 'herdr',
      session: 'default',
      version: '0.9.5',
      waiting: 0,
      workspaces: [
        {
          id: 'ws-1',
          label: 'docs',
          number: 1,
          status: 'done',
          focused: true,
          agents: [
            {
              pane_id: '%0',
              agent: 'claude',
              status: 'done',
              title: 'Write docs',
              cwd: '/home/alice/docs',
              since: 5500,
            },
          ],
        },
      ],
    },
  })

  const list = [tmuxSess, emptyTmux, noMetaTmux, herdrSess]
  const { rows, others } = listAgents(list)

  // 3 tmux panes + 1 herdr pane, sorted blocked > working > done > idle.
  assert.deepEqual(
    rows.map((r) => [r.s.id, r.a.pane_id, r.status]),
    [
      ['tmux-1', '%0', 'blocked'],
      ['tmux-1', '%3', 'working'],
      ['herdr-1', '%0', 'done'],
      ['tmux-1', '%2', 'idle'],
    ],
  )

  // Empty tmux session and no-meta tmux session both fall back to "others".
  assert.deepEqual(
    others.map((s) => s.id),
    ['tmux-empty', 'tmux-nometa'],
  )

  // Waiting / working / per-session counts include tmux panes.
  assert.equal(waitingAgents(list), 1)
  assert.equal(workingAgents(list), 1)
  assert.deepEqual(sessionAgents(tmuxSess), { waiting: 1, working: 1, done: 0, lost: false })
  assert.deepEqual(sessionAgents(emptyTmux), { waiting: 0, working: 0, done: 0, lost: false })
  assert.equal(sessionAgents(noMetaTmux), null)

  // Optimistic answer helper works for tmux panes too.
  assert.equal(paneWaits(tmuxSess, '%0'), true)
  const answered = answeredHerdr(tmuxSess, '%0')
  assert.equal(paneWaits(answered, '%0'), false)
  assert.equal(waitingAgents([answered]), 0)
  assert.equal(workingAgents([answered]), 2)

  // currentHerdrSnapshot works for tmux sessions once noteSessions observes them.
  noteSessions(list)
  const snap = currentHerdrSnapshot('tmux-1', '%0')
  assert.ok(snap && snap.gen >= 1)
  assert.equal(snap.paneTitle, 'Approve migration')

  // Codex Action Required blink between "[ ! ] ..." and "[ . ] ..." keeps
  // herdrRowGen and currentHerdrSnapshot().paneTitle stable while preserving
  // both thread name and project so switching "Review | proj-a" -> "Review | proj-b"
  // still advances herdrRowGen (finding 4).
  const makeCodexHerdr = (id, title, { threadTitle = '运行外部 touch 命令', bareTitle = false, cwd = '/home/alice/cxtest', status = 'blocked' } = {}) =>
    makeSession({
      id,
      persistence: 'herdr',
      mux_session: 'default',
      meta: {
        t: 'herdr',
        session: 'default',
        version: '0.9.5',
        waiting: status === 'blocked' ? 1 : 0,
        workspaces: [
          {
            id: 'ws-cx',
            label: 'cxtest',
            number: 1,
            status,
            focused: true,
            agents: [
              {
                pane_id: 'w1:p1',
                agent: 'codex',
                status,
                title,
                thread_title: threadTitle,
                bare_title: bareTitle,
                cwd,
                since: 6000,
              },
            ],
          },
        ],
      },
    })
  noteSessions([makeCodexHerdr('herdr-codex-blink', '[ ! ] Action Required | 运行外部 touch 命令 | cxtest')])
  const cxSnap1 = currentHerdrSnapshot('herdr-codex-blink', 'w1:p1')
  noteSessions([makeCodexHerdr('herdr-codex-blink', '[ . ] Action Required | 运行外部 touch 命令 | cxtest')])
  const cxSnap2 = currentHerdrSnapshot('herdr-codex-blink', 'w1:p1')
  assert.ok(cxSnap1 && cxSnap2)
  assert.equal(cxSnap1.paneTitle, '运行外部 touch 命令 | cxtest')
  assert.equal(cxSnap2.paneTitle, '运行外部 touch 命令 | cxtest')
  assert.equal(cxSnap2.gen, cxSnap1.gen)

  // Spinner segment frames also normalize to "<thread> | <project>".
  noteSessions([makeCodexHerdr('herdr-codex-spin', '⠋ | Review | proj-a', { threadTitle: 'Review', cwd: '/home/alice/proj-a', status: 'working' })])
  const spinSnap1 = currentHerdrSnapshot('herdr-codex-spin', 'w1:p1')
  noteSessions([makeCodexHerdr('herdr-codex-spin', '⠙ | Review | proj-a', { threadTitle: 'Review', cwd: '/home/alice/proj-a', status: 'working' })])
  const spinSnap2 = currentHerdrSnapshot('herdr-codex-spin', 'w1:p1')
  assert.ok(spinSnap1 && spinSnap2)
  assert.equal(spinSnap1.paneTitle, 'Review | proj-a')
  assert.equal(spinSnap2.paneTitle, 'Review | proj-a')
  assert.equal(spinSnap2.gen, spinSnap1.gen)

  // Finding 4 regression: same thread name across different projects MUST bump generation.
  noteSessions([makeCodexHerdr('herdr-codex-proj', 'Review | proj-a', { threadTitle: 'Review', cwd: '/home/alice/proj-a', status: 'idle' })])
  const projSnapA = currentHerdrSnapshot('herdr-codex-proj', 'w1:p1')
  noteSessions([makeCodexHerdr('herdr-codex-proj', 'Review | proj-b', { threadTitle: 'Review', cwd: '/home/alice/proj-b', status: 'idle' })])
  const projSnapB = currentHerdrSnapshot('herdr-codex-proj', 'w1:p1')
  assert.ok(projSnapA && projSnapB)
  assert.equal(projSnapA.paneTitle, 'Review | proj-a')
  assert.equal(projSnapB.paneTitle, 'Review | proj-b')
  assert.ok(projSnapB.gen > projSnapA.gen, `expected gen to bump across projects: ${projSnapA.gen} -> ${projSnapB.gen}`)

  // Unnamed Codex panes keep the project name across blink states and bump generation across projects.
  noteSessions([makeCodexHerdr('herdr-codex-bare', '[ ! ] Action Required | proj-a', { threadTitle: '', bareTitle: true, cwd: '/home/alice/proj-a' })])
  const bareSnap1 = currentHerdrSnapshot('herdr-codex-bare', 'w1:p1')
  noteSessions([makeCodexHerdr('herdr-codex-bare', '[ . ] Action Required | proj-a', { threadTitle: '', bareTitle: true, cwd: '/home/alice/proj-a' })])
  const bareSnap2 = currentHerdrSnapshot('herdr-codex-bare', 'w1:p1')
  noteSessions([makeCodexHerdr('herdr-codex-bare', '[ . ] Action Required | proj-b', { threadTitle: '', bareTitle: true, cwd: '/home/alice/proj-b' })])
  const bareSnap3 = currentHerdrSnapshot('herdr-codex-bare', 'w1:p1')
  assert.ok(bareSnap1 && bareSnap2 && bareSnap3)
  assert.equal(bareSnap1.paneTitle, 'proj-a')
  assert.equal(bareSnap2.paneTitle, 'proj-a')
  assert.equal(bareSnap2.gen, bareSnap1.gen)
  assert.equal(bareSnap3.paneTitle, 'proj-b')
  assert.ok(bareSnap3.gen > bareSnap2.gen, `expected bare gen to bump across projects: ${bareSnap2.gen} -> ${bareSnap3.gen}`)

  // Plain words and extra status segments are not stripped (mirrors Go codexTitleParts).
  noteSessions([makeCodexHerdr('herdr-codex-plain', 'Working | Review | proj-a', { threadTitle: 'Working | Review', cwd: '/home/alice/proj-a', status: 'idle' })])
  assert.equal(currentHerdrSnapshot('herdr-codex-plain', 'w1:p1')?.paneTitle, 'Working | Review | proj-a')
  noteSessions([makeCodexHerdr('herdr-codex-two', '[ ! ] Action Required | [ . ] Action Required | proj-a', { threadTitle: '[ . ] Action Required', cwd: '/home/alice/proj-a', status: 'blocked' })])
  assert.equal(currentHerdrSnapshot('herdr-codex-two', 'w1:p1')?.paneTitle, '[ . ] Action Required | proj-a')

  // Grouping via buildAgentGroups places tmux rows in todo / working / idle correctly.
  const groups = buildAgentGroups(
    rows.map((r) => ({
      key: r.key,
      title: r.a.title,
      where: r.ws,
      status: r.status,
      liveStatus: r.status,
      since: r.a.since,
      current: false,
      projectKey: r.a.cwd,
      sessionGroup: `${r.s.host_name} · ${r.s.mux_session}`,
      onPick: () => {},
    })),
    { group: 'status', sort: 'recent', nestChildren: true },
  )
  assert.deepEqual(
    groups.map((g) => [g.kind, g.rows.length]),
    [
      ['todo', 2], // tmux blocked %0 + herdr done %0
      ['working', 1], // tmux working %3
      ['idle', 1], // tmux idle %2
    ],
  )
}

// 2. agentKey for tmux includes server identity (socket_path + server_pid) and
//    immutable session_id so external rename-session preserves key, server
//    restarts reusing $N/%N produce a new key, and herdr keys never collide.
{
  const before = makeSession({
    mux_session: 'old-name',
    meta: {
      t: 'tmux',
      session: 'old-name',
      session_id: '$4',
      server_pid: '504',
      socket_path: '/tmp/tmux-1000/default',
      waiting: 0,
      workspaces: [],
    },
  })
  const after = makeSession({
    mux_session: 'renamed-session',
    meta: {
      t: 'tmux',
      session: 'renamed-session',
      session_id: '$4',
      server_pid: '504',
      socket_path: '/tmp/tmux-1000/default',
      waiting: 0,
      workspaces: [],
    },
  })
  const restarted = makeSession({
    mux_session: 'old-name',
    meta: {
      t: 'tmux',
      session: 'old-name',
      session_id: '$4',
      server_pid: '999',
      socket_path: '/tmp/tmux-1000/default',
      waiting: 0,
      workspaces: [],
    },
  })
  const otherSock = makeSession({
    mux_session: 'old-name',
    meta: {
      t: 'tmux',
      session: 'old-name',
      session_id: '$4',
      server_pid: '504',
      socket_path: '/tmp/tmux-1000/alt',
      waiting: 0,
      workspaces: [],
    },
  })
  const herdr = makeSession({
    persistence: 'herdr',
    mux_session: 'default',
  })

  assert.equal(agentKey(before, '%3'), '7|tmux|/tmp/tmux-1000/default#504|$4|%3')
  assert.equal(agentKey(after, '%3'), '7|tmux|/tmp/tmux-1000/default#504|$4|%3')
  assert.notEqual(agentKey(before, '%3'), agentKey(restarted, '%3'))
  assert.notEqual(agentKey(before, '%3'), agentKey(otherSock, '%3'))
  assert.notEqual(agentKey(before, '%3'), agentKey(herdr, '%3'))
}

// 3. Lost tmux summary does not inflate waiting/working counts.
{
  const lostTmux = makeSession({
    id: 'tmux-lost',
    meta: {
      t: 'tmux',
      session: 'dev',
      session_id: '$9',
      waiting: 1,
      lost: true,
      lost_at: 9000,
      workspaces: [
        {
          id: '@0',
          label: 'w0',
          number: 0,
          status: 'blocked',
          focused: true,
          agents: [{ pane_id: '%0', agent: 'claude', status: 'blocked', title: 'hi', cwd: '/tmp', since: 5000 }],
        },
      ],
    },
  })
  const { rows } = listAgents([lostTmux])
  assert.equal(rows.length, 1)
  assert.equal(rows[0].lost, true)
  assert.equal(rows[0].status, 'unknown')
  assert.equal(rows[0].last, 'blocked')
  assert.equal(waitingAgents([lostTmux]), 0)
  assert.equal(workingAgents([lostTmux]), 0)
}

// 4. Tmux row title priority: agent session title > cwd basename (home -> ~) > agent.
//    Explicit window names only appear as subtitle reference; auto-named windows are hidden.
{
  assert.equal(tmuxCwdName('/home/alice/proj-web'), 'proj-web')
  assert.equal(tmuxCwdName('/home/alice/proj-cli/'), 'proj-cli')
  assert.equal(tmuxCwdName('/home/alice'), '~')
  assert.equal(tmuxCwdName('/Users/bob'), '~')
  assert.equal(tmuxCwdName('/root'), '~')
  assert.equal(tmuxCwdName('~'), '~')
  assert.equal(tmuxCwdName(''), '')

  assert.equal(tmuxRowTitle({ sessionTitle: 'Approve DB migration', cwd: '/home/alice/proj-api', agent: 'claude' }), 'Approve DB migration')
  assert.equal(tmuxRowTitle({ sessionTitle: '', cwd: '/home/alice/proj-web', agent: 'claude' }), 'proj-web · Claude Code')
  assert.equal(tmuxRowTitle({ sessionTitle: '', cwd: '/home/alice', agent: 'claude' }), 'Claude Code')
  assert.equal(tmuxRowTitle({ sessionTitle: '', cwd: '', agent: 'codex' }), 'Codex')

  // Automatic-rename vs explicit window detection.
  assert.equal(isExplicitTmuxWindow({ windowName: 'backend', autoRename: false, currentCmd: 'python3' }), true)
  assert.equal(isExplicitTmuxWindow({ windowName: 'claude', autoRename: false, currentCmd: 'claude' }), true)
  assert.equal(isExplicitTmuxWindow({ windowName: 'sleep', autoRename: true, currentCmd: 'sleep' }), false)
  assert.equal(isExplicitTmuxWindow({ windowName: 'sleep', autoRename: true, currentCmd: 'claude' }), false)
  // Legacy fallback (autoRename undefined): explicit iff windowName !== currentCmd.
  assert.equal(isExplicitTmuxWindow({ windowName: 'sleep', currentCmd: 'sleep' }), false)
  assert.equal(isExplicitTmuxWindow({ windowName: 'backend', currentCmd: 'python3' }), true)

  // E2E scene: session dev, explicit windows backend & frontend, plus auto-named sleep session.
  const devSess = makeSession({
    id: 'tmux-dev',
    host_name: 'tmux-box',
    mux_session: 'dev',
    meta: {
      t: 'tmux',
      session: 'dev',
      session_id: '$6',
      server_pid: '504',
      socket_path: '/tmp/tmux-1000/default',
      host_short: 'dc200318ea8f',
      waiting: 1,
      workspaces: [
        {
          id: '@7',
          label: 'backend',
          number: 0,
          status: 'blocked',
          focused: true,
          auto_rename: false,
          agents: [
            {
              pane_id: '%8',
              pane_index: 0,
              current_cmd: 'python3',
              agent: 'claude',
              status: 'blocked',
              title: 'Approve DB migration',
              cwd: '/home/alice/proj-api',
              wait_kind: 'approve',
            },
          ],
        },
        {
          id: '@8',
          label: 'frontend',
          number: 1,
          status: 'working',
          focused: false,
          auto_rename: false,
          agents: [
            {
              pane_id: '%9',
              pane_index: 0,
              current_cmd: 'python3',
              agent: 'claude',
              status: 'idle',
              title: '✳ Refactor nav bar',
              cwd: '/home/alice/proj-web',
            },
            {
              pane_id: '%10',
              pane_index: 1,
              current_cmd: 'codex',
              agent: 'codex',
              status: 'working',
              title: 'Fix auth | proj-cli',
              thread_title: 'Fix auth',
              cwd: '/home/alice/proj-cli',
            },
          ],
        },
      ],
    },
  })
  const autoSess = makeSession({
    id: 'tmux-auto',
    host_name: 'tmux-box',
    mux_session: 'corral-admin',
    meta: {
      t: 'tmux',
      session: 'corral-admin',
      session_id: '$7',
      server_pid: '504',
      socket_path: '/tmp/tmux-1000/default',
      host_short: 'dc200318ea8f',
      waiting: 0,
      workspaces: [
        {
          id: '@9',
          label: 'sleep',
          number: 0,
          status: 'working',
          focused: true,
          auto_rename: true,
          agents: [
            {
              pane_id: '%11',
              pane_index: 0,
              current_cmd: 'sleep',
              agent: 'claude',
              status: 'working',
              title: 'dc200318ea8f',
              cwd: '/home/alice/ops-tool',
            },
          ],
        },
      ],
    },
  })

  const { rows } = listAgents([devSess, autoSess])
  const inputs = rows.map((r) => {
    const m = r.s.meta
    const hs = m?.t === 'tmux' ? m.host_short : undefined
    const pTitle = paneName(r.a, hs)
    return {
      key: r.key,
      sessionKey: tmuxSessionGroupKey(r.s),
      hostName: r.s.host_name,
      sessionName: (m?.t === 'tmux' ? m.session : '') || r.s.mux_session || '',
      hostShort: hs,
      windowName: r.ws,
      windowIndex: r.wsNum,
      autoRename: r.wsAutoRename,
      paneId: r.a.pane_id,
      paneIndex: r.a.pane_index,
      currentCmd: r.a.current_cmd,
      agent: r.a.agent,
      cwd: r.a.cwd,
      paneTitle: pTitle,
      sessionTitle: (r.a.agent === 'codex' && r.a.thread_title) || pTitle,
    }
  })

  // Two hosts (hosts=2): host name appears in subtitle.
  const labels = resolveTmuxRowLabels(inputs, { hosts: 2, hasAgentIcon: () => true })
  const byPane = (pid) => labels.get(rows.find((r) => r.a.pane_id === pid).key)

  assert.deepEqual(byPane('%8'), { title: 'Approve DB migration', where: 'tmux-box · dev · backend' })
  assert.deepEqual(byPane('%9'), { title: 'Refactor nav bar', where: 'tmux-box · dev · frontend' })
  assert.deepEqual(byPane('%10'), { title: 'Fix auth', where: 'tmux-box · dev · frontend' })
  // Auto-named window "sleep" and default hostname title "dc200318ea8f" are both omitted.
  assert.deepEqual(byPane('%11'), { title: 'ops-tool · Claude Code', where: 'tmux-box · corral-admin' })

  // rowTitle (palette / status bar) also omits host_short and uses the unified fallback.
  assert.equal(rowTitle(rows.find((r) => r.a.pane_id === '%11')), 'ops-tool · Claude Code')
  assert.equal(
    tmuxSingleSubtitle({ hostName: 'tmux-box', sessionName: 'corral-admin', windowName: 'sleep', autoRename: true, currentCmd: 'sleep', title: 'ops-tool' }),
    'tmux-box · corral-admin',
  )

  // Conversation topbar uses the exact same title and subtitle from selfRow.
  const row8 = byPane('%8')
  const header = resolvePaneHeader({
    selfRow: { key: 'k8', title: row8.title, where: row8.where, program: 'claude' },
    selfKey: 'k8',
  })
  assert.equal(header.title, 'Approve DB migration')
  assert.equal(header.where, 'tmux-box · dev · backend')
}

// 5. Default hostname pane title omission and non-matching pane title in subtitle.
{
  assert.equal(isTmuxHostTitle('dc200318ea8f', 'dc200318ea8f'), true)
  assert.equal(isTmuxHostTitle('DC200318EA8F', 'dc200318ea8f'), true)
  assert.equal(isTmuxHostTitle('Approve DB migration', 'dc200318ea8f'), false)
  assert.equal(
    paneName({ pane_id: '%0', agent: 'claude', status: 'idle', title: 'dc200318ea8f', cwd: '/home/alice/app' }, 'dc200318ea8f'),
    '',
  )

  // When a log/thread title differs from paneTitle, non-hostname paneTitle is shown in subtitle.
  const labels = resolveTmuxRowLabels(
    [
      {
        key: 'a',
        sessionKey: 's1',
        hostName: 'tmux-box',
        sessionName: 'dev',
        hostShort: 'dc200318ea8f',
        windowName: 'sleep',
        windowIndex: 0,
        autoRename: true,
        paneId: '%1',
        paneIndex: 0,
        currentCmd: 'sleep',
        agent: 'claude',
        cwd: '/home/alice/proj-api',
        paneTitle: 'Approve DB migration',
        sessionTitle: 'Renamed task',
      },
      {
        key: 'b',
        sessionKey: 's2',
        hostName: 'tmux-box',
        sessionName: 'ops',
        hostShort: 'dc200318ea8f',
        windowName: 'bash',
        windowIndex: 0,
        autoRename: true,
        paneId: '%2',
        paneIndex: 0,
        currentCmd: 'bash',
        agent: 'claude',
        cwd: '/home/alice',
        paneTitle: 'dc200318ea8f',
        sessionTitle: '',
      },
    ],
    { hosts: 2, hasAgentIcon: () => true },
  )
  assert.deepEqual(labels.get('a'), { title: 'Renamed task', where: 'tmux-box · dev · Approve DB migration' })
  assert.deepEqual(labels.get('b'), { title: 'Claude Code', where: 'tmux-box · ops' })
}

// 6. Duplicate titles within the same tmux session put the distinguishing token FIRST.
{
  const labels = resolveTmuxRowLabels(
    [
      // Same explicit window "frontend", two panes with same cwd title "proj-web" -> frontend.0 / frontend.1 first!
      {
        key: 'same-win-0',
        sessionKey: 's-dev',
        hostName: 'tmux-box',
        sessionName: 'dev',
        windowName: 'frontend',
        windowIndex: 1,
        autoRename: false,
        paneId: '%1',
        paneIndex: 0,
        currentCmd: 'claude',
        agent: 'claude',
        cwd: '/home/alice/proj-web',
        paneTitle: '',
        sessionTitle: '',
      },
      {
        key: 'same-win-1',
        sessionKey: 's-dev',
        hostName: 'tmux-box',
        sessionName: 'dev',
        windowName: 'frontend',
        windowIndex: 1,
        autoRename: false,
        paneId: '%2',
        paneIndex: 1,
        currentCmd: 'codex',
        agent: 'codex',
        cwd: '/home/alice/proj-web',
        paneTitle: '',
        sessionTitle: '',
      },
      // Auto-named window 2, two panes at home "~" -> 2.0 / 2.1 first (never leaking "sleep")!
      {
        key: 'auto-0',
        sessionKey: 's-dev',
        hostName: 'tmux-box',
        sessionName: 'dev',
        windowName: 'sleep',
        windowIndex: 2,
        autoRename: true,
        paneId: '%3',
        paneIndex: 0,
        currentCmd: 'sleep',
        agent: 'claude',
        cwd: '/home/alice',
        paneTitle: '',
        sessionTitle: '',
      },
      {
        key: 'auto-1',
        sessionKey: 's-dev',
        hostName: 'tmux-box',
        sessionName: 'dev',
        windowName: 'sleep',
        windowIndex: 2,
        autoRename: true,
        paneId: '%4',
        paneIndex: 1,
        currentCmd: 'sleep',
        agent: 'claude',
        cwd: '/home/alice',
        paneTitle: '',
        sessionTitle: '',
      },
      // Same cached title "Fix bug", distinct pane titles "API" vs "UI" -> pane title first!
      {
        key: 'pt-0',
        sessionKey: 's-dev',
        hostName: 'tmux-box',
        sessionName: 'dev',
        windowName: 'backend',
        windowIndex: 0,
        autoRename: false,
        paneId: '%5',
        paneIndex: 0,
        currentCmd: 'claude',
        agent: 'claude',
        cwd: '/home/alice/api',
        paneTitle: 'API',
        sessionTitle: 'Fix bug',
      },
      {
        key: 'pt-1',
        sessionKey: 's-dev',
        hostName: 'tmux-box',
        sessionName: 'dev',
        windowName: 'frontend',
        windowIndex: 1,
        autoRename: false,
        paneId: '%6',
        paneIndex: 2,
        currentCmd: 'claude',
        agent: 'claude',
        cwd: '/home/alice/web',
        paneTitle: 'UI',
        sessionTitle: 'Fix bug',
      },
      // Different tmux session with same title "proj-web" -> NOT treated as duplicate!
      {
        key: 'other-sess',
        sessionKey: 's-other',
        hostName: 'tmux-box',
        sessionName: 'other',
        windowName: 'main',
        windowIndex: 0,
        autoRename: false,
        paneId: '%9',
        paneIndex: 0,
        currentCmd: 'claude',
        agent: 'claude',
        cwd: '/home/alice/proj-web',
        paneTitle: '',
        sessionTitle: '',
      },
    ],
    { hosts: 2, hasAgentIcon: () => true },
  )

  assert.deepEqual(labels.get('same-win-0'), { title: 'proj-web · Claude Code', where: 'tmux-box · dev · frontend' })
  assert.deepEqual(labels.get('same-win-1'), { title: 'proj-web · Codex', where: 'tmux-box · dev · frontend' })
  assert.deepEqual(labels.get('auto-0'), { title: 'Claude Code', where: '2.0 · tmux-box · dev' })
  assert.deepEqual(labels.get('auto-1'), { title: 'Claude Code', where: '2.1 · tmux-box · dev' })
  assert.deepEqual(labels.get('pt-0'), { title: 'Fix bug', where: 'API · tmux-box · dev · backend' })
  assert.deepEqual(labels.get('pt-1'), { title: 'Fix bug', where: 'UI · tmux-box · dev · frontend' })
  assert.deepEqual(labels.get('other-sess'), { title: 'proj-web · Claude Code', where: 'tmux-box · other · main' })
}

// 7. Waiting second line for tmux rows (screen read + waitingFor / wait_kind, zh & en).
{
  const makeFmt = (lang) => ({
    waitApprove: (s) => (lang === 'zh-CN' ? `等你批准：${s}` : `Waiting for your approval: ${s}`),
    waitAnswer: (s) => (lang === 'zh-CN' ? `等你回答：${s}` : `Waiting for your answer: ${s}`),
    questionText: (q) => q,
    waitKindLabel: (k) => (lang === 'zh-CN' ? askTextData.waitKinds[k]?.zh ?? '' : askTextData.waitKinds[k]?.en ?? ''),
  })
  const zh = makeFmt('zh-CN')
  const en = makeFmt('en')

  // Claude Bash approval screen (e2e-scene.sh shape).
  const claudeBashScreen = [
    '────────────────────────────────────────',
    'Bash command',
    '  Approve DB migration',
    'Do you want to proceed?',
    '❯ 1. Yes',
    '  2. No',
  ].join('\n')
  assert.equal(tmuxWaitingNow({ screenText: claudeBashScreen, agent: 'claude', waitingFor: 'permission prompt' }, zh), '等你批准：Approve DB migration')
  assert.equal(tmuxWaitingNow({ screenText: claudeBashScreen, agent: 'claude', waitingFor: 'permission prompt' }, en), 'Waiting for your approval: Approve DB migration')

  // Claude Bash command with cd prefix and box gutter matches herdr format.
  const claudeRuledScreen = [
    '────────────────────────────────────────',
    'Bash command',
    '╌╌╌╌╌╌╌╌╌╌╌╌╌╌',
    '│ cd /home/alice/app && go test ./... -run Integration',
    '╌╌╌╌╌╌╌╌╌╌╌╌╌╌',
    'Do you want to proceed?',
    '❯ 1. Yes',
    '  2. No',
  ].join('\n')
  assert.equal(tmuxWaitingNow({ screenText: claudeRuledScreen, agent: 'claude' }, zh), '等你批准：go test ./... -run Integration')

  // Claude AskUserQuestion screen.
  const claudeAskScreen = [
    '────────────────────',
    '☐ Database',
    'Which database should we migrate first?',
    '❯ 1. PostgreSQL',
    '  2. SQLite',
    '  3. Type something.',
    'Enter to select · ↑/↓ to navigate · Esc to cancel',
  ].join('\n')
  assert.equal(tmuxWaitingNow({ screenText: claudeAskScreen, agent: 'claude', waitingFor: 'input needed' }, zh), '等你回答：Which database should we migrate first?')
  assert.equal(tmuxWaitingNow({ screenText: claudeAskScreen, agent: 'claude', waitingFor: 'input needed' }, en), 'Waiting for your answer: Which database should we migrate first?')

  // Codex command approval screen (e2e-scene.sh fake_codex shape).
  const codexCmdScreen = [
    'Would you like to run the following command?',
    '  $ pytest -q',
    '› 1. Yes, proceed (y)',
    '  2. No, cancel (n)',
  ].join('\n')
  assert.equal(tmuxWaitingNow({ screenText: codexCmdScreen, agent: 'codex' }, zh), '等你批准：pytest -q')
  assert.equal(tmuxWaitingNow({ screenText: codexCmdScreen, agent: 'codex' }, en), 'Waiting for your approval: pytest -q')

  // Fallback to waitingFor / waitKind when screen hasn't been read yet (no extra remote call).
  assert.equal(tmuxWaitingNow({ waitingFor: 'permission prompt' }, zh), '需要批准')
  assert.equal(tmuxWaitingNow({ waitingFor: 'permission prompt' }, en), 'Approval needed')
  assert.equal(tmuxWaitingNow({ waitingFor: 'input needed' }, zh), '需要回答')
  assert.equal(tmuxWaitingNow({ waitingFor: 'input needed' }, en), 'Question')
  assert.equal(tmuxWaitingNow({ waitKind: 'plan' }, zh), '计划待批准')
  assert.equal(tmuxWaitingNow({ waitKind: 'plan' }, en), 'Plan to approve')

  // Nothing concrete known (generic "waiting" or non-answerable dialog) -> empty string (not shown).
  assert.equal(tmuxWaitingNow({ waitingFor: 'dialog open' }, zh), '')
  assert.equal(tmuxWaitingNow({ waitKind: 'waiting' }, zh), '')
  assert.equal(tmuxWaitingNow({}, zh), '')
}

console.log('test-tmux-agents: ok')
