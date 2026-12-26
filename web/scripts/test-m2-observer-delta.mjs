import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function loadTsModule(relPath) {
  const srcPath = fileURLToPath(new URL(relPath, import.meta.url))
  const src = readFileSync(srcPath, 'utf8')
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

const pushLogic = await loadTsModule('../src/terminal/pushEventsLogic.ts')
const obsLogic = await loadTsModule('../src/terminal/observerDeltaLogic.ts')

const {
  PushEventClient,
  SOCKET_OPEN,
  parsePushMessage,
} = pushLogic
const {
  applyHostAgentsDelta,
  filterAttachedTerminalSessions,
  formatGitLandedBadge,
  isObservedSession,
  observedSourceLabel,
} = obsLogic

// 1. parsePushMessage + PushEventClient dispatch for host_agents_delta.
{
  const raw = JSON.stringify({
    t: 'host_agents_delta',
    host: 7,
    upserts: [
      {
        id: 'obs_7_0123456789abcdef',
        host_id: 7,
        host_name: 'dev-a',
        state: 'running',
        persistence: 'herdr',
        mux_session: '',
        observed: true,
        source_label: 'herdr:default',
      },
    ],
    removed: ['obs_7_fedcba9876543210'],
    shell_count: 2,
  })
  const parsed = parsePushMessage(raw)
  assert.ok(parsed && parsed.t === 'host_agents_delta')
  assert.equal(parsed.host, 7)
  assert.equal(parsed.upserts.length, 1)
  assert.deepEqual(parsed.removed, ['obs_7_fedcba9876543210'])
  assert.equal(parsed.shell_count, 2)

  // Invalid host is rejected cleanly.
  assert.equal(parsePushMessage('{"t":"host_agents_delta","host":0}'), null)

  // PushEventClient forwards host_agents_delta to listeners without triggering agents refetch.
  let sock = null
  const client = new PushEventClient({
    createSocket: () => {
      sock = {
        readyState: SOCKET_OPEN,
        onopen: null,
        onmessage: null,
        onerror: null,
        onclose: null,
        send() {},
        close() {},
      }
      return sock
    },
  })
  let agentsHints = 0
  const deltas = []
  client.onAgents(() => agentsHints++)
  client.onHostAgentsDelta((m) => deltas.push(m))
  client.setActive(true)
  sock.onopen()
  sock.onmessage({ data: raw })
  assert.equal(deltas.length, 1)
  assert.equal(deltas[0].host, 7)
  assert.equal(deltas[0].shell_count, 2)
  assert.equal(agentsHints, 0, 'host_agents_delta must not trigger full agents refetch hint')
  client.setActive(false)
}

// 2. applyHostAgentsDelta incremental upsert, update, remove, and deduplication against real attached sessions.
{
  const realTmux = {
    id: 'real_tmux_1',
    host_id: 7,
    host_name: 'dev-a',
    state: 'running',
    created_at: 100,
    viewers: 1,
    cols: 120,
    rows: 40,
    title: 'main',
    persistence: 'tmux',
    mux_session: 'main',
    tmux_session_id: '$0',
    tmux_socket: '/tmp/tmux-1000/default',
  }
  const obsHerdr = {
    id: 'obs_7_aaaa0000bbbb1111',
    host_id: 7,
    host_name: 'dev-a',
    state: 'running',
    created_at: 101,
    viewers: 0,
    cols: 0,
    rows: 0,
    title: '',
    persistence: 'herdr',
    mux_session: '',
    observed: true,
    source_label: 'herdr:default',
  }
  const obsTmuxShadow = {
    id: 'obs_7_cccc2222dddd3333',
    host_id: 7,
    host_name: 'dev-a',
    state: 'running',
    created_at: 102,
    viewers: 0,
    cols: 0,
    rows: 0,
    title: '',
    persistence: 'tmux',
    mux_session: 'main',
    tmux_session_id: '$0',
    tmux_socket: '/tmp/tmux-1000/default',
    observed: true,
    source_label: 'tmux:main',
    identity_tuple: { host_id: 7, mux_kind: 'tmux', socket_path: '/tmp/tmux-1000/default', session_id: '$0' },
  }
  const obsTmuxOtherSock = {
    id: 'obs_7_eeee4444ffff5555',
    host_id: 7,
    host_name: 'dev-a',
    state: 'running',
    created_at: 103,
    viewers: 0,
    cols: 0,
    rows: 0,
    title: '',
    persistence: 'tmux',
    mux_session: 'main',
    tmux_session_id: '$0',
    tmux_socket: '/tmp/tmux-1000/custom',
    observed: true,
    source_label: 'tmux:main',
    identity_tuple: { host_id: 7, mux_kind: 'tmux', socket_path: '/tmp/tmux-1000/custom', session_id: '$0' },
  }

  // Upsert observed sessions alongside realTmux: obsTmuxShadow deduplicated, obsTmuxOtherSock & obsHerdr kept.
  const afterUpsert = applyHostAgentsDelta([realTmux], {
    t: 'host_agents_delta',
    host: 7,
    upserts: [obsHerdr, obsTmuxShadow, obsTmuxOtherSock],
    removed: [],
    shell_count: 1,
  })
  assert.deepEqual(
    afterUpsert.map((s) => s.id),
    ['real_tmux_1', 'obs_7_aaaa0000bbbb1111', 'obs_7_eeee4444ffff5555'],
  )

  // Removal only drops observed sessions, never real attached sessions even if ID were listed.
  const afterRemove = applyHostAgentsDelta(afterUpsert, {
    t: 'host_agents_delta',
    host: 7,
    upserts: [],
    removed: ['obs_7_aaaa0000bbbb1111', 'real_tmux_1'],
    shell_count: 0,
  })
  assert.deepEqual(
    afterRemove.map((s) => s.id),
    ['real_tmux_1', 'obs_7_eeee4444ffff5555'],
  )

  // filterAttachedTerminalSessions hides obs_* from /t TerminalTabs.
  assert.deepEqual(
    filterAttachedTerminalSessions(afterUpsert).map((s) => s.id),
    ['real_tmux_1'],
  )
  assert.equal(isObservedSession(obsHerdr), true)
  assert.equal(isObservedSession(realTmux), false)
  assert.equal(observedSourceLabel(obsHerdr), 'herdr:default')
  assert.equal(observedSourceLabel({ observed: true, persistence: 'tmux', mux_session: 'ops' }), 'tmux:ops')
}

// 3. formatGitLandedBadge classification.
{
  assert.equal(formatGitLandedBadge(undefined), null)
  assert.equal(formatGitLandedBadge({ state: 'unknown', checked_at: 1 }), null)
  assert.deepEqual(formatGitLandedBadge({ state: 'dirty', dirty_count: 4, base_branch: 'main', checked_at: 1 }), {
    state: 'dirty',
    baseBranch: 'main',
    ahead: 0,
    dirtyCount: 4,
  })
  assert.deepEqual(formatGitLandedBadge({ state: 'ahead', ahead: 2, base_branch: 'develop', checked_at: 1 }), {
    state: 'ahead',
    baseBranch: 'develop',
    ahead: 2,
    dirtyCount: 0,
  })
  assert.deepEqual(formatGitLandedBadge({ state: 'landed', base_branch: 'main', checked_at: 1 }), {
    state: 'landed',
    baseBranch: 'main',
    ahead: 0,
    dirtyCount: 0,
  })
}

console.log('test-m2-observer-delta: all assertions passed')
