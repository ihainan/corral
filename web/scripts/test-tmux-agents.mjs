import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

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
const agentsUrl = transpileToDataURL('../src/terminal/agents.ts', [
  ["import { useEffect, useState } from 'react'", 'const useEffect = () => {}; const useState = (v) => [typeof v === "function" ? v() : v, () => {}]'],
  ["import { api, type HerdrAgent, type HerdrSummary, type Host, type SessionInfo, type TmuxSummary } from '../api'", 'const api = () => Promise.resolve([])'],
  ["import { getPrefs, usePrefs } from '../prefs'", 'const getPrefs = () => ({ notifySubagents: "needs" }); const usePrefs = getPrefs'],
  [
    "import { isPushConnected, isPushHostCovered, onPushAgents, onPushStateChange, watchPushHosts } from './pushEvents'",
    'const isPushConnected = () => false; const isPushHostCovered = () => false; const onPushAgents = () => () => {}; const onPushStateChange = () => () => {}; const watchPushHosts = () => () => {}',
  ],
  [
    "import { agentsNextPollDelay, allVisibleHostsCovered, createAgentsHintCoalescer } from './pushEventsLogic'",
    'const agentsNextPollDelay = () => 3000; const allVisibleHostsCovered = () => false; const createAgentsHintCoalescer = () => ({ trigger() {}, cancel() {} })',
  ],
  ["import { agentKey } from './sessionName'", `import { agentKey } from '${sessionNameUrl}'`],
  [
    "import { createHerdrGenTracker, herdrSummaryFingerprint, resolveHerdrKeptOverlay, type KeptConvoOverlayLike } from './sideState'",
    `import { createHerdrGenTracker, herdrSummaryFingerprint, resolveHerdrKeptOverlay } from '${sideStateUrl}'`,
  ],
])

const { agentKey } = await import(sessionNameUrl)
const { buildAgentGroups } = await import(agentOrderUrl)
const {
  listAgents,
  waitingAgents,
  workingAgents,
  sessionAgents,
  answeredHerdr,
  paneWaits,
  noteSessions,
  currentHerdrSnapshot,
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

console.log('test-tmux-agents: ok')
