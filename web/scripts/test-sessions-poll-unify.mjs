// Tests for:
// 1. Three-step /api/sessions polling: 60s when every visible host is covered,
//    10s when active/exited hosts are covered with idle uncovered hosts, default otherwise.
// 2. TerminalTabs, useRunningSessions (AgentsChat), Command Palette, and useWaitingCount
//    share a single /api/sessions poller (no duplicate requests within 30s).
// 3. Unmounting one consumer leaves the other consumer refreshing normally.
// 4. TerminalTabs alone slows to 60s (all covered) / 10s (idle uncovered) and refreshes immediately on push.
// 5. Cross-device session_state push triggers an immediate list refresh.
// 6. Hidden tab preserves HIDDEN_EVERY (30s) polling and title waiting counts.

import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import ts from 'typescript-api'

function readSrc(rel) {
  return readFileSync(new URL(rel, import.meta.url), 'utf8')
}

function transpile(code) {
  return ts.transpileModule(code, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      jsx: ts.JsxEmit.ReactJSX,
    },
  }).outputText
}

function toDataUrl(js) {
  return 'data:text/javascript;base64,' + Buffer.from(js).toString('base64')
}

function makeFakeClock(start = 1_700_000_000_000) {
  let now = start
  let wallOffset = 0
  let nextId = 1
  const timers = new Map()
  return {
    now: () => now + wallOffset,
    shiftWallClock(deltaMs) {
      wallOffset += deltaMs
    },
    resetWallClock() {
      wallOffset = 0
    },
    setTimeout(fn, ms) {
      const id = nextId++
      timers.set(id, { at: now + Math.max(0, ms | 0), fn })
      return id
    },
    clearTimeout(id) {
      timers.delete(id)
    },
    pendingCount: () => timers.size,
    async advance(ms) {
      const target = now + ms
      while (true) {
        let pick = null
        for (const [id, entry] of timers) {
          if (entry.at <= target && (!pick || entry.at < pick.entry.at || (entry.at === pick.entry.at && id < pick.id))) {
            pick = { id, entry }
          }
        }
        if (!pick) break
        timers.delete(pick.id)
        now = pick.entry.at
        pick.entry.fn()
        for (let i = 0; i < 10; i++) await Promise.resolve()
      }
      now = target
    },
  }
}

async function flushMicro() {
  for (let i = 0; i < 16; i++) await Promise.resolve()
}

// --- Part A: Pure three-step polling policy tests ---
const pushLogicSrc = readSrc('../src/terminal/pushEventsLogic.ts')
const pushLogicUrl = toDataUrl(transpile(pushLogicSrc))
const { allVisibleHostsCovered, agentsNextPollDelay, AGENTS_COVERED_POLL, AGENTS_IDLE_UNCOVERED_POLL } = await import(pushLogicUrl)

// A1: Covered host 1 has sessions + uncovered hosts 2 and 3 have NO sessions -> 10s step;
//     when all visible hosts (1, 2, 3) are covered -> 60s step.
{
  const covered = new Set([1])
  const covOpts = {
    connected: true,
    sessionsLoaded: true,
    visibleHostsLoaded: true,
    visibleHosts: [1, 2, 3],
    sessionHosts: [1],
    isHostCovered: (id) => covered.has(id),
  }
  assert.equal(allVisibleHostsCovered(covOpts), false, 'idle uncovered hosts (2, 3) prevent 60s step')
  assert.equal(
    agentsNextPollDelay({ defaultEvery: 3000, hidden: false, ...covOpts }),
    AGENTS_IDLE_UNCOVERED_POLL,
    'next poll delay must be 10s when only idle hosts are uncovered',
  )
  const allCovOpts = { ...covOpts, isHostCovered: () => true }
  assert.equal(allVisibleHostsCovered(allCovOpts), true, 'all visible and session hosts covered allows 60s step')
  assert.equal(
    agentsNextPollDelay({ defaultEvery: 3000, hidden: false, ...allCovOpts }),
    AGENTS_COVERED_POLL,
    'next poll delay must be 60s when every visible host is covered',
  )
}

// A2: Uncovered host 2 has 1 running session -> stays at 3s fast poll.
{
  const covered = new Set([1])
  const covOpts = {
    connected: true,
    sessionsLoaded: true,
    visibleHostsLoaded: true,
    visibleHosts: [1, 2, 3],
    sessionHosts: [1, 2],
    isHostCovered: (id) => covered.has(id),
  }
  assert.equal(allVisibleHostsCovered(covOpts), false, 'uncovered host with running session must keep fast polling')
  assert.equal(
    agentsNextPollDelay({ defaultEvery: 3000, hidden: false, ...covOpts }),
    3000,
    'next poll delay must stay 3s when an uncovered host has a running session',
  )
}

// A3: Push disconnected -> fast polling even when all session hosts were previously covered.
{
  const covered = new Set([1])
  const covOpts = {
    connected: false,
    sessionsLoaded: true,
    visibleHostsLoaded: true,
    visibleHosts: [1, 2, 3],
    sessionHosts: [1],
    isHostCovered: (id) => covered.has(id),
  }
  assert.equal(allVisibleHostsCovered(covOpts), false, 'disconnected push channel must keep fast polling')
  assert.equal(agentsNextPollDelay({ defaultEvery: 3000, hidden: false, ...covOpts }), 3000)
}

// A4: Zero running sessions across uncovered hosts while push WS connected -> 10s step (not 60s, not 3s).
{
  const covOpts = {
    connected: true,
    sessionsLoaded: true,
    visibleHostsLoaded: true,
    visibleHosts: [2, 3],
    sessionHosts: [],
    isHostCovered: () => false,
  }
  assert.equal(allVisibleHostsCovered(covOpts), false)
  assert.equal(
    agentsNextPollDelay({ defaultEvery: 3000, hidden: false, ...covOpts }),
    AGENTS_IDLE_UNCOVERED_POLL,
    'no active sessions with uncovered hosts and connected push WS must use 10s step',
  )
}

// A5: Sessions not yet loaded -> fast polling until first list returns.
{
  const covOpts = {
    connected: true,
    sessionsLoaded: false,
    visibleHostsLoaded: true,
    visibleHosts: [1],
    sessionHosts: [],
    isHostCovered: () => true,
  }
  assert.equal(allVisibleHostsCovered(covOpts), false, 'before sessions load, must not slow to 60s')
  assert.equal(agentsNextPollDelay({ defaultEvery: 3000, hidden: false, ...covOpts }), 3000)
}

// --- Part B: Shared poller runtime tests with fake clock + multi-component mounts ---
const origSetTimeout = globalThis.setTimeout
const origClearTimeout = globalThis.clearTimeout
const origDateNow = Date.now
const origDoc = globalThis.document
const origWin = globalThis.window

const clk = makeFakeClock()
globalThis.setTimeout = (fn, ms) => clk.setTimeout(fn, ms)
globalThis.clearTimeout = (id) => clk.clearTimeout(id)
Date.now = () => clk.now()

const docListeners = new Map()
const winListeners = new Map()
let docHidden = false
let docTitle = 'Corral'

globalThis.document = {
  get hidden() {
    return docHidden
  },
  get visibilityState() {
    return docHidden ? 'hidden' : 'visible'
  },
  get title() {
    return docTitle
  },
  set title(v) {
    docTitle = v
  },
  addEventListener(type, fn) {
    if (!docListeners.has(type)) docListeners.set(type, new Set())
    docListeners.get(type).add(fn)
  },
  removeEventListener(type, fn) {
    docListeners.get(type)?.delete(fn)
  },
}
globalThis.window = {
  addEventListener(type, fn) {
    if (!winListeners.has(type)) winListeners.set(type, new Set())
    winListeners.get(type).add(fn)
  },
  removeEventListener(type, fn) {
    winListeners.get(type)?.delete(fn)
  },
  setTimeout: (fn, ms) => clk.setTimeout(fn, ms),
  clearTimeout: (id) => clk.clearTimeout(id),
}

// Minimal multi-instance React hook harness so we can mount & unmount multiple
// components (e.g. AgentsChat + TerminalTabs + Palette) independently.
let activeInst = null
const reactStub = {
  useState(init) {
    const inst = activeInst
    const idx = inst.cursor++
    if (!(idx in inst.states)) inst.states[idx] = typeof init === 'function' ? init() : init
    const set = (v) => {
      inst.states[idx] = typeof v === 'function' ? v(inst.states[idx]) : v
    }
    return [inst.states[idx], set]
  },
  useEffect(fn, deps) {
    const inst = activeInst
    const idx = inst.effectCursor++
    const prev = inst.effects[idx]
    const changed = !prev || !deps || !prev.deps || deps.length !== prev.deps.length || deps.some((d, i) => !Object.is(d, prev.deps[i]))
    if (changed) {
      inst.pendingEffects.push({ idx, fn, deps })
    }
  },
  useRef(init) {
    const inst = activeInst
    const idx = inst.refCursor++
    if (!(idx in inst.refs)) inst.refs[idx] = { current: init }
    return inst.refs[idx]
  },
  useCallback(fn) {
    return fn
  },
}

function mountHook(renderFn) {
  const inst = {
    states: [],
    refs: [],
    effects: [],
    pendingEffects: [],
    cursor: 0,
    effectCursor: 0,
    refCursor: 0,
    result: undefined,
  }
  const render = () => {
    inst.cursor = 0
    inst.effectCursor = 0
    inst.refCursor = 0
    inst.pendingEffects = []
    activeInst = inst
    try {
      inst.result = renderFn()
    } finally {
      activeInst = null
    }
    for (const eff of inst.pendingEffects) {
      const prev = inst.effects[eff.idx]
      if (prev?.cleanup) prev.cleanup()
      const cleanup = eff.fn()
      inst.effects[eff.idx] = { deps: eff.deps, cleanup: typeof cleanup === 'function' ? cleanup : null }
    }
    return inst.result
  }
  const unmount = () => {
    for (const eff of inst.effects) {
      if (eff?.cleanup) eff.cleanup()
    }
    inst.effects = []
  }
  render()
  return { inst, render, unmount }
}

let pushConnected = true
let coveredHosts = new Set([1])
const pushAgentListeners = new Set()
const pushStateListeners = new Set()
const authListeners = new Set()
let curAuthGen = 1
let apiHandler = async () => []

globalThis.__unifyTest = {
  react: reactStub,
  api: (m, p, b, o) => apiHandler(m, p, b, o),
  authGen: () => curAuthGen,
  onAuthChange: (fn) => {
    authListeners.add(fn)
    return () => authListeners.delete(fn)
  },
  isPushConnected: () => pushConnected,
  isPushHostCovered: (id) => pushConnected && id !== undefined && coveredHosts.has(id),
  onPushAgents: (fn) => {
    pushAgentListeners.add(fn)
    return () => pushAgentListeners.delete(fn)
  },
  onPushStateChange: (fn) => {
    pushStateListeners.add(fn)
    return () => pushStateListeners.delete(fn)
  },
  watchPushHosts: () => () => {},
}

const reactUrl = toDataUrl(`const R = globalThis.__unifyTest.react; export const useState = R.useState; export const useEffect = R.useEffect; export const useRef = R.useRef; export const useCallback = R.useCallback;`)
const apiUrl = toDataUrl(`export const api = (...a) => globalThis.__unifyTest.api(...a); export const authGen = () => globalThis.__unifyTest.authGen(); export const onAuthChange = (fn) => globalThis.__unifyTest.onAuthChange(fn);`)
const pushEventsUrl = toDataUrl(`
export const isPushConnected = () => globalThis.__unifyTest.isPushConnected();
export const isPushHostCovered = (id) => globalThis.__unifyTest.isPushHostCovered(id);
export const onPushAgents = (fn) => globalThis.__unifyTest.onPushAgents(fn);
export const onPushStateChange = (fn) => globalThis.__unifyTest.onPushStateChange(fn);
export const watchPushHosts = (...a) => globalThis.__unifyTest.watchPushHosts(...a);
`)
const bootRetryUrl = toDataUrl(transpile(readSrc('../src/bootRetry.ts')))
const loadRetryUrl = toDataUrl(
  transpile(readSrc('../src/loadRetry.ts')).replace(/from\s+['"]\.\/bootRetry['"]/, `from '${bootRetryUrl}'`),
)
const i18nUrl = toDataUrl('export const t = (k) => k; export const formatList = (a) => a.join(", "); export const hasKey = () => true;')
const sessionNameUrl = toDataUrl(
  transpile(readSrc('../src/terminal/sessionName.ts')).replace(/from\s+['"]\.\.\/i18n['"]/, `from '${i18nUrl}'`),
)
const sideStateUrl = toDataUrl(transpile(readSrc('../src/terminal/sideState.ts')))
const screenDecorUrl = toDataUrl(transpile(readSrc('../src/terminal/screenDecor.ts')))
const wrapWidthUrl = toDataUrl(transpile(readSrc('../src/terminal/wrapWidth.ts')))
const askScreenUrl = toDataUrl(
  transpile(readSrc('../src/terminal/askScreen.ts'))
    .replace(/from\s+['"]\.\/screenDecor['"]/, `from '${screenDecorUrl}'`)
    .replace(/from\s+['"]\.\/wrapWidth['"]/, `from '${wrapWidthUrl}'`),
)
const menuUrl = toDataUrl(transpile(readSrc('../src/terminal/menu.ts')).replace(/from\s+['"]\.\/screenDecor['"]/, `from '${screenDecorUrl}'`))
const tmuxRowUrl = toDataUrl(
  transpile(readSrc('../src/terminal/tmuxRow.ts'))
    .replace(/from\s+['"]\.\/askScreen['"]/, `from '${askScreenUrl}'`)
    .replace(/from\s+['"]\.\/menu['"]/, `from '${menuUrl}'`),
)

const agentsSrc = readSrc('../src/terminal/agents.ts')
  .replace("from 'react'", `from '${reactUrl}'`)
  .replace(/from\s+['"]\.\.\/api['"]/g, `from '${apiUrl}'`)
  .replace(/from\s+['"]\.\.\/loadRetry['"]/g, `from '${loadRetryUrl}'`)
  .replace("import { getPrefs, usePrefs } from '../prefs'", 'const getPrefs = () => ({ notifySubagents: "all" }); const usePrefs = getPrefs')
  .replace(/from\s+['"]\.\/pushEvents['"]/, `from '${pushEventsUrl}'`)
  .replace(/from\s+['"]\.\/pushEventsLogic['"]/, `from '${pushLogicUrl}'`)
  .replace(/from\s+['"]\.\/sessionName['"]/, `from '${sessionNameUrl}'`)
  .replace(/from\s+['"]\.\/sideState['"]/, `from '${sideStateUrl}'`)
  .replace(/from\s+['"]\.\/tmuxRow['"]/, `from '${tmuxRowUrl}'`)

const agentsMod = await import(toDataUrl(transpile(agentsSrc)))

const makeSession = (id, hostId, status = 'working') => ({
  id,
  host_id: hostId,
  host_name: `host-${hostId}`,
  state: 'running',
  persistence: 'herdr',
  mux_session: 'default',
  created_at: 1700000000,
  viewers: 0,
  cols: 80,
  rows: 24,
  title: '',
  meta: {
    t: 'herdr',
    session: 'default',
    version: '0.8',
    waiting: status === 'blocked' ? 1 : 0,
    workspaces: [
      {
        id: 'w1',
        label: 'work',
        number: 1,
        status,
        focused: true,
        agents: [{ pane_id: 'w1:p1', agent: 'claude', status, title: 'Task', cwd: '/tmp', since: 1700000000000 }],
      },
    ],
  },
})

function notifyPushState() {
  for (const fn of pushStateListeners) fn()
}

try {
  // B1: Covered host 1 with 5 sessions + uncovered hosts 2 & 3 with 0 sessions;
  //     TWO components mounted simultaneously (AgentsChat 3000ms + TerminalTabs 5000ms + Palette 5000ms):
  //     Over 30 seconds, GET /api/sessions MUST be at most 1 (just the initial fetch)!
  {
    let sessReqs = 0
    let serverInst = 'gw-inst-1'
    let serverNowUs = 1_700_000_000_000_000
    pushConnected = true
    coveredHosts = new Set([1])
    let serverSessions = [
      makeSession('s1', 1, 'working'),
      makeSession('s2', 1, 'idle'),
    ]
    apiHandler = async (_m, path, _b, opts) => {
      if (path === '/api/hosts') return [{ id: 1 }, { id: 2 }, { id: 3 }]
      if (path === '/api/sessions') {
        sessReqs++
        serverNowUs += 1000
        opts?.onResponse?.({
          headers: new Headers({ 'X-Corral-Now': String(serverNowUs), 'X-Corral-Instance': serverInst }),
        })
        return serverSessions
      }
      return []
    }
    agentsMod.forgetSessions()
    const mAgents = mountHook(() => agentsMod.useRunningSessions(true, 3000))
    const mTabs = mountHook(() => agentsMod.useSessionsFeed(true, 5000))
    const mPalette = mountHook(() => agentsMod.useRunningSessions(true, 5000))
    await flushMicro()
    assert.equal(sessReqs, 1, 'three simultaneous mounts must share a single initial GET /api/sessions')
    const feedSnap1 = mTabs.render()
    assert.equal(feedSnap1.instance, 'gw-inst-1', 'useSessionsFeed must expose X-Corral-Instance')
    assert.equal(feedSnap1.raw?.length, 2, 'useSessionsFeed must expose raw session list')
    assert.ok(feedSnap1.seq > 0, 'useSessionsFeed must advance seq on accepted list')

    // Advance 30 seconds with 1 covered + 2 idle uncovered hosts -> 10s step (3 polls: 10s, 20s, 30s)!
    await clk.advance(30_000)
    await flushMicro()
    assert.equal(sessReqs, 4, 'covered host + 2 idle uncovered hosts must poll at 10s step (1 initial + 3 in 30s = 4)')

    // When all 3 visible hosts are covered -> slows to 60s (0 extra polls in 30s, 1 at 60s)!
    coveredHosts = new Set([1, 2, 3])
    notifyPushState()
    await flushMicro()
    const afterAllCov = sessReqs
    await clk.advance(30_000)
    await flushMicro()
    assert.equal(sessReqs, afterAllCov, 'all visible hosts covered must send 0 extra GET /api/sessions in 30s')
    await clk.advance(30_000)
    await flushMicro()
    assert.equal(sessReqs, afterAllCov + 1, '60s safety poll must fire at 60s when all visible hosts are covered')

    // Drop cover on idle hosts 2, 3 back to [1] before B2.
    coveredHosts = new Set([1])
    notifyPushState()
    await flushMicro()
    const beforeB2 = sessReqs

    // B2: Cross-device session opened on uncovered host 2 -> gateway pushes session_state ->
    //     triggers immediate refresh AND switches polling to 3s because uncovered host 2 now has a session!
    serverSessions = [...serverSessions, makeSession('s3', 2, 'working')]
    agentsMod.applySessionStatePush({ session: 's3', host: 2, state: 'running' })
    await clk.advance(300) // exact 300ms coalescer flush
    await flushMicro()
    assert.equal(sessReqs, beforeB2 + 1, 'session_state push for new session on uncovered host must immediately refresh list')

    // Because uncovered host 2 now has a running session, next poll MUST fire at 3s!
    await clk.advance(2999)
    await flushMicro()
    assert.equal(sessReqs, beforeB2 + 1, 'should wait full 3s interval')
    await clk.advance(1)
    await flushMicro()
    assert.equal(sessReqs, beforeB2 + 2, 'uncovered host with 1 running session must poll at 3s')

    // Over 30s with both AgentsChat (3s) and TerminalTabs (5s) mounted on uncovered host:
    // MUST be strictly <= 10 polls (single 3s timer, NOT 3s + 5s = 16 polls)!
    const before30 = sessReqs
    await clk.advance(30_000)
    await flushMicro()
    const in30 = sessReqs - before30
    assert.ok(in30 >= 9 && in30 <= 10, `30s uncovered shared poll must be 9-10 requests (single 3s timer), got ${in30}`)

    // B3: Unmount AgentsChat (3s) + Palette; TerminalTabs (5s) remains mounted and STILL refreshes!
    mAgents.unmount()
    mPalette.unmount()
    const afterUnmount = sessReqs
    await clk.advance(5_000)
    await flushMicro()
    assert.equal(sessReqs, afterUnmount + 1, 'remaining TerminalTabs subscriber must keep refreshing at 5s after AgentsChat unmounts')

    // B4: Session on host 2 closes -> only covered host 1 remains while idle hosts 2, 3 are uncovered ->
    //     TerminalTabs alone slows from 5s to 10s! And with all 3 covered -> slows to 60s!
    serverSessions = [makeSession('s1', 1, 'working')]
    agentsMod.applySessionStatePush({ session: 's3', host: 2, state: 'closed' })
    await clk.advance(300)
    await flushMicro()
    const afterClose = sessReqs
    await clk.advance(9_999)
    await flushMicro()
    assert.equal(sessReqs, afterClose, 'TerminalTabs alone must slow to 10s when idle hosts are uncovered')
    await clk.advance(1)
    await flushMicro()
    assert.equal(sessReqs, afterClose + 1, 'TerminalTabs alone must fire 10s poll with idle uncovered hosts')

    // All 3 visible hosts covered -> TerminalTabs alone slows to 60s!
    coveredHosts = new Set([1, 2, 3])
    notifyPushState()
    await flushMicro()
    const afterAllCovTabs = sessReqs
    await clk.advance(30_000)
    await flushMicro()
    assert.equal(sessReqs, afterAllCovTabs, 'TerminalTabs alone must slow to 60s when every visible host is covered')

    // Push arrives while only TerminalTabs is mounted -> refreshes immediately!
    for (const fn of pushAgentListeners) fn(1)
    await clk.advance(350)
    await flushMicro()
    assert.equal(sessReqs, afterAllCovTabs + 1, 'TerminalTabs alone must refresh immediately on agents push')

    // B5: Push disconnects -> switches back to 5s fast poll; reconnects -> catch-up read!
    pushConnected = false
    notifyPushState()
    const atDisc = sessReqs
    await clk.advance(5_000)
    await flushMicro()
    assert.equal(sessReqs, atDisc + 1, 'push disconnect must immediately restore fast polling')

    pushConnected = true
    notifyPushState()
    await flushMicro()
    assert.equal(sessReqs, atDisc + 2, 'push reconnect must trigger an immediate catch-up read')

    // B6: Hidden tab -> polls every HIDDEN_EVERY (30s), NOT 5s or 60s, and updates waiting count!
    docHidden = true
    for (const fn of docListeners.get('visibilitychange') ?? []) fn()
    const atHidden = sessReqs
    await clk.advance(29_999)
    await flushMicro()
    assert.equal(sessReqs, atHidden, 'hidden tab must wait HIDDEN_EVERY (30s)')
    await clk.advance(1)
    await flushMicro()
    assert.equal(sessReqs, atHidden + 1, 'hidden tab must poll at HIDDEN_EVERY (30s)')
    docHidden = false

    mTabs.unmount()

    // B6b: Reverse unmount direction: mount both TerminalTabs (5s) + AgentsChat (3s) with an
    //      uncovered session host, unmount TerminalTabs, verify AgentsChat keeps refreshing at 3s.
    coveredHosts = new Set([1])
    serverSessions = [makeSession('s1', 1, 'working'), makeSession('s4', 2, 'working')]
    const mTabs2 = mountHook(() => agentsMod.useSessionsFeed(true, 5000))
    const mAgents2 = mountHook(() => agentsMod.useRunningSessions(true, 3000))
    await flushMicro()
    const beforeTabsUnmount = sessReqs
    mTabs2.unmount()
    await clk.advance(3_000)
    await flushMicro()
    assert.equal(sessReqs, beforeTabsUnmount + 1, 'AgentsChat must keep refreshing at 3s after TerminalTabs unmounts')
    mAgents2.unmount()
  }

  // B7: Static check that TerminalTabs.tsx uses shared sessions source (no standalone POLL_MS setInterval)
  //     while keeping keepTabs, endedAt, and instance change handling intact.
  {
    const tabsSrc = readSrc('../src/pages/TerminalTabs.tsx')
    assert.doesNotMatch(tabsSrc, /const POLL_MS\s*=/, 'TerminalTabs.tsx must not keep its own POLL_MS timer')
    assert.doesNotMatch(tabsSrc, /setInterval\(/, 'TerminalTabs.tsx must not run a duplicate setInterval poller')
    assert.match(tabsSrc, /keepTabs/, 'TerminalTabs.tsx must preserve keepTabs')
    assert.match(tabsSrc, /endedAt/, 'TerminalTabs.tsx must preserve endedAt filtering')
    assert.match(tabsSrc, /instanceChanged/, 'TerminalTabs.tsx must preserve X-Corral-Instance change handling')
  }

  // --- Round 2 regression tests (each reproduces a review finding on dfdda611) ---
  const r2Failures = []
  let activeR2Mounts = []
  const mountR2 = (fn) => {
    const h = mountHook(fn)
    activeR2Mounts.push(h)
    return h
  }
  const r2Check = async (name, fn) => {
    activeR2Mounts = []
    try {
      await fn()
    } catch (err) {
      r2Failures.push(`${name}: ${err?.message || err}`)
    } finally {
      for (const h of activeR2Mounts) h.unmount()
      activeR2Mounts = []
      agentsMod.setExitedAgentsEnabled(false)
      docHidden = false
    }
  }

  // R2-A1 (Finding 1): First push WS connect after empty initial GET must catch up at once, not wait 60s.
  await r2Check('R2-A1 (Finding 1: first push connect)', async () => {
    let sessReqs = 0
    let serverNowUs = 1_800_000_000_000_000
    let serverSessions = []
    pushConnected = false
    coveredHosts = new Set([1])
    apiHandler = async (_m, path, _b, opts) => {
      if (path === '/api/hosts') return [{ id: 1 }, { id: 2 }]
      if (path === '/api/sessions') {
        sessReqs++
        serverNowUs += 1000
        opts?.onResponse?.({ headers: new Headers({ 'X-Corral-Now': String(serverNowUs), 'X-Corral-Instance': 'inst-a1' }) })
        return serverSessions
      }
      return []
    }
    agentsMod.forgetSessions()
    const m = mountR2(() => agentsMod.useRunningSessions(true, 3000))
    await flushMicro()
    assert.equal(sessReqs, 1)

    // Another device opens a session on uncovered host 2 before push WS connects for the first time.
    serverSessions = [makeSession('s-other-dev', 2, 'working')]
    pushConnected = true
    notifyPushState()
    await clk.advance(1000)
    await flushMicro()
    assert.ok(sessReqs >= 2, `first push connect must trigger catch-up read within 1s, got sessReqs=${sessReqs}`)
    assert.equal(m.render().sessions?.length, 1, 'session opened before first push connect must appear right away')
  })

  // R2-A2 (Finding 2): Host with sessions gaining push cover (new or restored) triggers coalesced catch-up.
  await r2Check('R2-A2 (Finding 2: host gains cover)', async () => {
    let sessReqs = 0
    let serverNowUs = 1_810_000_000_000_000
    let serverSessions = [makeSession('s-h2', 2, 'working')]
    pushConnected = true
    coveredHosts = new Set([1]) // host 2 NOT covered initially
    apiHandler = async (_m, path, _b, opts) => {
      if (path === '/api/hosts') return [{ id: 1 }, { id: 2 }]
      if (path === '/api/sessions') {
        sessReqs++
        serverNowUs += 1000
        opts?.onResponse?.({ headers: new Headers({ 'X-Corral-Now': String(serverNowUs), 'X-Corral-Instance': 'inst-a2' }) })
        return serverSessions
      }
      return []
    }
    agentsMod.forgetSessions()
    const m = mountR2(() => agentsMod.useRunningSessions(true, 3000))
    await flushMicro()
    const atInit = sessReqs

    // Watcher updates summary to blocked while host 2 is still uncovered, then corrald gains cover.
    serverSessions = [makeSession('s-h2', 2, 'blocked')]
    coveredHosts = new Set([1, 2])
    notifyPushState()
    await clk.advance(1000)
    await flushMicro()
    assert.ok(sessReqs > atInit, `host gaining cover must trigger catch-up read, got sessReqs=${sessReqs} (init=${atInit})`)
    assert.equal(m.render().sessions?.[0]?.meta?.waiting, 1, 'updated status missed before cover must appear')
  })

  // R2-A2b: Cover flapping 10 times in 10s must cause no more than a handful of requests (<= 5).
  await r2Check('R2-A2b (cover flapping 10x in 10s)', async () => {
    let sessReqs = 0
    let serverNowUs = 1_820_000_000_000_000
    const serverSessions = [makeSession('s-flap', 1, 'working')]
    pushConnected = true
    coveredHosts = new Set([1])
    apiHandler = async (_m, path, _b, opts) => {
      if (path === '/api/hosts') return [{ id: 1 }]
      if (path === '/api/sessions') {
        sessReqs++
        serverNowUs += 1000
        opts?.onResponse?.({ headers: new Headers({ 'X-Corral-Now': String(serverNowUs), 'X-Corral-Instance': 'inst-flap' }) })
        return serverSessions
      }
      return []
    }
    agentsMod.forgetSessions()
    mountR2(() => agentsMod.useRunningSessions(true, 3000))
    await flushMicro()
    const beforeFlap = sessReqs
    for (let i = 0; i < 10; i++) {
      coveredHosts = new Set()
      notifyPushState()
      await clk.advance(500)
      coveredHosts = new Set([1])
      notifyPushState()
      await clk.advance(500)
      await flushMicro()
    }
    const flapReqs = sessReqs - beforeFlap
    assert.ok(flapReqs >= 1 && flapReqs <= 5, `10 cover flaps in 10s must coalesce to <= 5 requests, got ${flapReqs}`)
    // After cover stabilizes and trailing catch-up completes, steady 30s must send 0 extra requests.
    await clk.advance(5_000)
    await flushMicro()
    const settled = sessReqs
    await clk.advance(30_000)
    await flushMicro()
    assert.equal(sessReqs, settled, 'after flapping stabilizes, 30s steady state must send 0 extra requests')
  })

  // R2-A3 (Finding 5 + 20-hint burst): Closed hint for session not yet in rawList while GET is in flight
  // must trigger catch-up so ghost session does not linger for 60s; 20 hints in a burst coalesce to 1 GET.
  await r2Check('R2-A3 (Finding 5: ghost close + 20-hint burst)', async () => {
    let sessReqs = 0
    let serverNowUs = 1_830_000_000_000_000
    let holdNext = false
    let releaseNext = null
    let serverSessions = [makeSession('s1', 1, 'working')]
    pushConnected = true
    coveredHosts = new Set([1])
    apiHandler = (_m, path, _b, opts) => {
      if (path === '/api/hosts') return Promise.resolve([{ id: 1 }])
      if (path === '/api/sessions') {
        sessReqs++
        const snap = [...serverSessions]
        serverNowUs += 1000
        const nowUs = serverNowUs
        const finish = () => {
          opts?.onResponse?.({ headers: new Headers({ 'X-Corral-Now': String(nowUs), 'X-Corral-Instance': 'inst-a3' }) })
          return snap
        }
        if (holdNext) {
          holdNext = false
          return new Promise((res) => {
            releaseNext = () => res(finish())
          })
        }
        return Promise.resolve(finish())
      }
      return Promise.resolve([])
    }
    agentsMod.forgetSessions()
    const m = mountR2(() => agentsMod.useRunningSessions(true, 3000))
    await flushMicro()
    assert.equal(sessReqs, 1)

    // Device B opens s-ghost -> hint triggers GET #2 which reads [s1, s-ghost] and is in flight.
    serverSessions = [makeSession('s1', 1, 'working'), makeSession('s-ghost', 1, 'working')]
    holdNext = true
    agentsMod.applySessionStatePush({ session: 's-ghost', host: 1, state: 'running' })
    await clk.advance(300)
    await flushMicro()
    assert.equal(sessReqs, 2, 'running hint must start GET #2')
    assert.ok(releaseNext, 'GET #2 should be in flight')

    // BEFORE GET #2 resolves, Device B closes s-ghost (s-ghost is NOT in rawList yet: idx < 0!).
    serverSessions = [makeSession('s1', 1, 'working')]
    agentsMod.applySessionStatePush({ session: 's-ghost', host: 1, state: 'closed' })

    // Now GET #2 resolves with the stale [s1, s-ghost] snapshot.
    releaseNext()
    releaseNext = null
    await flushMicro()

    // Catch-up GET #3 MUST run promptly (not wait 60s!) and remove s-ghost.
    await clk.advance(1000)
    await flushMicro()
    assert.ok(sessReqs >= 3, `closed hint while GET in flight must schedule catch-up GET #3, got sessReqs=${sessReqs}`)
    assert.equal(
      m.render().sessions?.some((s) => s.id === 's-ghost'),
      false,
      'ghost session must be cleared promptly, not kept for 60s',
    )

    // 20 hints in a tight burst -> coalesced into 1 GET!
    const beforeBurst = sessReqs
    for (let i = 0; i < 20; i++) {
      for (const fn of pushAgentListeners) fn(1)
      await clk.advance(10)
    }
    await clk.advance(500)
    await flushMicro()
    const burstReqs = sessReqs - beforeBurst
    assert.equal(burstReqs, 1, `20 hints in a burst must coalesce into 1 request, got ${burstReqs}`)
  })

  // R2-A4 (Finding 6): Hidden -> visible while a background poll is in flight must queue a catch-up read.
  await r2Check('R2-A4 (Finding 6: resume while poll in flight)', async () => {
    let sessReqs = 0
    let serverNowUs = 1_840_000_000_000_000
    let holdNext = false
    let releaseNext = null
    let serverSessions = [makeSession('s1', 1, 'working')]
    pushConnected = true
    coveredHosts = new Set([1])
    apiHandler = (_m, path, _b, opts) => {
      if (path === '/api/hosts') return Promise.resolve([{ id: 1 }])
      if (path === '/api/sessions') {
        sessReqs++
        const snap = [...serverSessions]
        serverNowUs += 1000
        const nowUs = serverNowUs
        const finish = () => {
          opts?.onResponse?.({ headers: new Headers({ 'X-Corral-Now': String(nowUs), 'X-Corral-Instance': 'inst-a4' }) })
          return snap
        }
        if (holdNext) {
          holdNext = false
          return new Promise((res) => {
            releaseNext = () => res(finish())
          })
        }
        return Promise.resolve(finish())
      }
      return Promise.resolve([])
    }
    agentsMod.forgetSessions()
    const m = mountR2(() => agentsMod.useRunningSessions(true, 3000))
    await flushMicro()

    // Hide page; after 30s background poll starts and stays in flight.
    docHidden = true
    for (const fn of docListeners.get('visibilitychange') ?? []) fn()
    holdNext = true
    await clk.advance(30_000)
    await flushMicro()
    assert.ok(releaseNext, 'background 30s poll should be in flight')

    // Another device opens s2 while hidden poll is in flight; user returns to tab.
    serverSessions = [makeSession('s1', 1, 'working'), makeSession('s2', 1, 'working')]
    docHidden = false
    for (const fn of docListeners.get('visibilitychange') ?? []) fn()

    // Old hidden poll finishes with only [s1].
    releaseNext()
    releaseNext = null
    await clk.advance(500)
    await flushMicro()
    assert.equal(m.render().sessions?.length, 2, 'resume while poll in flight must run queued catch-up read instead of waiting 60s')
  })

  // R2-A5 (Finding 7): Single 503 on hint read must retry via fast/backoff (30s), NOT 60s;
  // and close push must update TerminalTabs immediately via rawSeq without bumping keepTabs seq.
  await r2Check('R2-A5 (Finding 7: 503 backoff + TerminalTabs close push)', async () => {
    let sessReqs = 0
    let serverNowUs = 1_850_000_000_000_000
    let fail503 = false
    let serverSessions = [makeSession('s1', 1, 'working'), makeSession('s2', 1, 'working')]
    pushConnected = true
    coveredHosts = new Set([1])
    apiHandler = async (_m, path, _b, opts) => {
      if (path === '/api/hosts') return [{ id: 1 }]
      if (path === '/api/sessions') {
        sessReqs++
        if (fail503) throw { status: 503, code: 'unavailable' }
        serverNowUs += 1000
        opts?.onResponse?.({ headers: new Headers({ 'X-Corral-Now': String(serverNowUs), 'X-Corral-Instance': 'inst-a5' }) })
        return serverSessions
      }
      return []
    }
    agentsMod.forgetSessions()
    const mTabs = mountR2(() => agentsMod.useSessionsFeed(true, 5000))
    await flushMicro()
    const snapBefore = mTabs.render()
    assert.equal(snapBefore.raw?.length, 2)

    // Close push arrives for s2, and follow-up GET fails once with 503.
    fail503 = true
    serverSessions = [makeSession('s1', 1, 'working')]
    agentsMod.applySessionStatePush({ session: 's2', host: 1, state: 'closed' })
    const snapAfterPush = mTabs.render()
    assert.equal(snapAfterPush.raw?.length, 1, 'close push must remove s2 from rawList immediately')
    assert.equal(snapAfterPush.seq, snapBefore.seq, 'close push must NOT bump full-list seq used by keepTabs')
    assert.ok(
      typeof snapAfterPush.rawSeq === 'number' && snapAfterPush.rawSeq > (snapBefore.rawSeq ?? 0),
      'close push must bump rawSeq so TerminalTabs removes tab immediately without running keepTabs',
    )

    // Coalesced GET fires and fails with 503.
    await clk.advance(300)
    await flushMicro()
    const after503 = sessReqs
    fail503 = false

    // Must recover at <= 30s (fast + controller 30s floor), NOT wait 60s!
    await clk.advance(31_000)
    await flushMicro()
    assert.ok(sessReqs > after503, `503 failure must retry within 30s (not 60s), got sessReqs=${sessReqs} (after503=${after503})`)
  })

  // R2-B (Findings 3 & 4): Out-of-order request refusal by start counter + required reqId/fetchedAt/instance in callers.
  await r2Check('R2-B (Findings 3 & 4: out-of-order instance & fetchedAt)', async () => {
    agentsMod.forgetSessions()
    const s1 = makeSession('s1', 1, 'working')
    const s2 = makeSession('s2', 1, 'working')
    const t0 = clk.now()

    // Establish inst-1 first.
    const r0 = agentsMod.beginSessionsFetch()
    assert.equal(agentsMod.noteSessions([s1, s2], 1000, { reqId: r0, fetchedAt: t0, instance: 'inst-1', signedIn: 1 }), true)

    // Pre-restart request r1 starts on inst-1, gateway restarts as inst-2, later request r2 (loadInfo) arrives FIRST with inst-2.
    const r1 = agentsMod.beginSessionsFetch()
    const r2 = agentsMod.beginSessionsFetch()
    assert.equal(agentsMod.noteSessions([s1, s2], 1050, { reqId: r2, fetchedAt: t0 + 20, instance: 'inst-2', signedIn: 1 }), true)
    assert.equal(
      agentsMod.noteSessions([s1], 1060, { reqId: r1, fetchedAt: t0 + 10, instance: 'inst-1', signedIn: 1 }),
      false,
      'earlier-started pre-restart response must be refused after newer-started inst-2 response',
    )
    const mTabs = mountR2(() => agentsMod.useSessionsFeed(false, 5000))
    const snap = mTabs.render()
    assert.equal(snap.raw?.length, 2, 'newer list payload must be preserved')
    assert.equal(snap.instance, 'inst-2', 'late inst-1 response must NOT overwrite inst-2')

    // Missing instance header travels as null (does NOT stick to an older cached instance).
    const r3 = agentsMod.beginSessionsFetch()
    const r4 = agentsMod.beginSessionsFetch()
    assert.equal(agentsMod.noteSessions([s1, s2], 1080, { reqId: r4, fetchedAt: t0 + 40, instance: null, signedIn: 1 }), true)
    assert.equal(
      agentsMod.noteSessions([s1], 1070, { reqId: r3, fetchedAt: t0 + 30, instance: 'inst-2', signedIn: 1 }),
      false,
      'older-started response must be refused when newer-started response already applied',
    )
    assert.equal(mTabs.render().instance, null, 'missing header must stay null so keepTabs falls back to instanceRef')

    // Finding 4: fetchedAt passed by caller (start time before close) is preserved verbatim (not Date.now()).
    const startedBeforeClose = clk.now() - 5000
    const r5 = agentsMod.beginSessionsFetch()
    assert.equal(agentsMod.noteSessions([s1, s2], 2000, { reqId: r5, fetchedAt: startedBeforeClose, instance: 'inst-2', signedIn: 1 }), true)
    assert.equal(mTabs.render().fetchedAt, startedBeforeClose, 'noteSessions must preserve caller fetchedAt start time')

    // Static check that Terminal.tsx (both loadInfo and loadSessions) and Hosts.tsx pass reqId, fetchedAt, and instance.
    const termSrc = readSrc('../src/pages/Terminal.tsx')
    const hostsSrc = readSrc('../src/pages/Hosts.tsx')
    assert.match(termSrc, /beginSessionsFetch\(\)[\s\S]*?X-Corral-Instance[\s\S]*?noteSessions\(list,\s*at,\s*\{\s*reqId,\s*fetchedAt,\s*instance/, 'Terminal.tsx loadInfo must pass reqId, fetchedAt, and instance')
    assert.match(termSrc, /beginSessionsFetch\(\)[\s\S]*?X-Corral-Instance[\s\S]*?noteSessions\(l,\s*at,\s*\{\s*reqId,\s*fetchedAt,\s*instance/, 'Terminal.tsx loadSessions must pass reqId, fetchedAt, and instance')
    assert.match(hostsSrc, /beginSessionsFetch\(\)[\s\S]*?X-Corral-Instance[\s\S]*?noteSessions\(x,\s*sessAt,\s*\{\s*reqId:\s*sessReqId,\s*fetchedAt:\s*sessFetchedAt,\s*instance:\s*sessInst/, 'Hosts.tsx must pass reqId, fetchedAt, and instance')
  })

  // R2-C (Finding 8): With exited agents ON, uncovered host with only exited-agent records must keep fast poll.
  await r2Check('R2-C (Finding 8: exited agents host needs cover)', async () => {
    let sessReqs = 0
    let serverNowUs = 1_860_000_000_000_000
    pushConnected = true
    coveredHosts = new Set([1]) // host 2 uncovered
    apiHandler = async (_m, path, _b, opts) => {
      if (path === '/api/hosts') return [{ id: 1 }, { id: 2 }]
      if (path === '/api/exited-agents') {
        return {
          enabled: true,
          agents: [
            {
              host_id: 2,
              host_name: 'host-2',
              backend: 'herdr',
              session_id: 'old-s2',
              agent: { pane_id: 'w1:p1', agent: 'claude', status: 'done', title: 'Old task', cwd: '/tmp', exited: true, instance_id: 'inst-ex-1' },
            },
          ],
        }
      }
      if (path === '/api/sessions') {
        sessReqs++
        serverNowUs += 1000
        opts?.onResponse?.({ headers: new Headers({ 'X-Corral-Now': String(serverNowUs), 'X-Corral-Instance': 'inst-c8' }) })
        return [makeSession('s1', 1, 'working')]
      }
      return []
    }
    agentsMod.forgetSessions()
    agentsMod.setExitedAgentsEnabled(true)
    mountR2(() => agentsMod.useRunningSessions(true, 3000))
    await flushMicro()
    const atInit = sessReqs
    await clk.advance(3_000)
    await flushMicro()
    assert.equal(sessReqs, atInit + 1, 'with exited agents ON, uncovered host 2 with exited record must stay on 3s fast poll')
  })

  // R2-E (Sign-in change): Auth change with a subscriber still mounted must dispose old poller and start a fresh one.
  await r2Check('R2-E (Sign-in change restarts shared poller)', async () => {
    let sessReqs = 0
    let serverNowUs = 1_870_000_000_000_000
    const seenAuthGens = []
    pushConnected = true
    coveredHosts = new Set([1])
    apiHandler = async (_m, path, _b, opts) => {
      if (path === '/api/hosts') return [{ id: 1 }]
      if (path === '/api/sessions') {
        sessReqs++
        seenAuthGens.push(curAuthGen)
        serverNowUs += 1000
        opts?.onResponse?.({ headers: new Headers({ 'X-Corral-Now': String(serverNowUs), 'X-Corral-Instance': 'inst-e' }) })
        return [makeSession(`s-gen-${curAuthGen}`, 1, 'working')]
      }
      return []
    }
    agentsMod.forgetSessions()
    curAuthGen = 10
    const m = mountR2(() => agentsMod.useRunningSessions(true, 3000))
    await flushMicro()
    assert.equal(sessReqs, 1)
    assert.deepEqual(seenAuthGens, [10])

    // Account switches (authGen bumps, onAuthChange fires) while subscriber m remains mounted!
    curAuthGen = 11
    for (const fn of [...authListeners]) fn()
    agentsMod.forgetSessions()
    await flushMicro()
    assert.ok(sessReqs >= 2, `fresh poller must read /api/sessions for new sign-in while subscriber stays mounted, got sessReqs=${sessReqs}`)
    assert.equal(seenAuthGens[seenAuthGens.length - 1], 11, 'new read must run under new authGen')
    assert.equal(m.render().sessions?.[0]?.id, 's-gen-11', 'mounted subscriber must receive new sign-in sessions')
  })

  if (r2Failures.length > 0) {
    throw new Error(`Round 2 checks failed (${r2Failures.length}):\n  - ${r2Failures.join('\n  - ')}`)
  }

  // --- Round 3 regression tests (each reproduces a review2.md finding on 5f4d904b) ---
  const r3Failures = []
  const r3Check = async (name, fn) => {
    activeR2Mounts = []
    try {
      await fn()
    } catch (err) {
      r3Failures.push(`${name}: ${err?.message || err}`)
    } finally {
      for (const h of activeR2Mounts) h.unmount()
      activeR2Mounts = []
      agentsMod.setExitedAgentsEnabled(false)
      docHidden = false
      Date.now = () => clk.now()
    }
  }

  // Helper to extract real keepTabs + applyFeed + endTab from TerminalTabs.tsx.
  const extractTerminalTabsFns = () => {
    const tabsSrc = readSrc('../src/pages/TerminalTabs.tsx')
    const tabsAst = ts.createSourceFile('TerminalTabs.tsx', tabsSrc, ts.ScriptTarget.ES2022, true, ts.ScriptKind.TSX)
    const compFn = tabsAst.statements.find((s) => ts.isFunctionDeclaration(s) && s.name?.text === 'TerminalTabs')
    assert.ok(compFn && compFn.body)
    const findVarInit = (stmts, name) => {
      for (const st of stmts) {
        if (!ts.isVariableStatement(st)) continue
        for (const d of st.declarationList.declarations) {
          if (ts.isIdentifier(d.name) && d.name.text === name && d.initializer) return d.initializer.getText(tabsAst)
        }
      }
      return null
    }
    const applyFeedInit = findVarInit(compFn.body.statements, 'applyFeed')
    const keepTabsInit = findVarInit(compFn.body.statements, 'keepTabs')
    const endTabInit = findVarInit(compFn.body.statements, 'endTab')
    assert.ok(applyFeedInit && keepTabsInit && endTabInit)
    return transpile(`const applyFeed = ${applyFeedInit}\nconst keepTabs = ${keepTabsInit}\nconst endTab = ${endTabInit}`)
  }
  const tabsFnsJs = extractTerminalTabsFns()
  const endSessionPolicyStub = toDataUrl('export const canEndRemoteSession = () => true;')
  const tabClosePolicyUrl = toDataUrl(
    transpile(readSrc('../src/terminal/tabClosePolicy.ts')).replace(/from\s+['"]\.\/endSessionPolicy['"]/, `from '${endSessionPolicyStub}'`),
  )
  const { nextRouteAfterClosingTab } = await import(tabClosePolicyUrl)

  // R3-1a (P1-2): Gateways A -> B -> A must NOT permanently reject A.
  await r3Check('R3-1a (P1-2: gateways A -> B -> A)', async () => {
    agentsMod.forgetSessions()
    const sA1 = makeSession('s-a1', 1, 'working')
    const sB1 = makeSession('s-b1', 1, 'working')
    const sA2 = makeSession('s-a2', 1, 'working')
    const nextReq = () => (typeof agentsMod.beginSessionsFetch === 'function' ? agentsMod.beginSessionsFetch() : undefined)
    const r1 = nextReq()
    assert.equal(agentsMod.noteSessions([sA1], 1000, { reqId: r1, fetchedAt: clk.now(), instance: 'gw-A', signedIn: 1 }), true)
    const r2 = nextReq()
    assert.equal(agentsMod.noteSessions([sB1], 2000, { reqId: r2, fetchedAt: clk.now() + 10, instance: 'gw-B', signedIn: 1 }), true)
    const r3 = nextReq()
    assert.equal(
      agentsMod.noteSessions([sA2], 3000, { reqId: r3, fetchedAt: clk.now() + 20, instance: 'gw-A', signedIn: 1 }),
      true,
      'switching back to gw-A must be accepted (no seenOldInstances permanent reject)',
    )
    assert.equal(agentsMod.knownSession('s-a2')?.id, 's-a2')
  })

  // R3-1b (P1-2): Browser clock set backward must NOT permanently reject a newer gateway instance.
  await r3Check('R3-1b (P1-2: browser clock set back)', async () => {
    agentsMod.forgetSessions()
    const s1 = makeSession('s-1', 1, 'working')
    const s2 = makeSession('s-2', 1, 'working')
    const nextReq = () => (typeof agentsMod.beginSessionsFetch === 'function' ? agentsMod.beginSessionsFetch() : undefined)
    const tNow = clk.now()
    const r1 = nextReq()
    assert.equal(agentsMod.noteSessions([s1], 1000, { reqId: r1, fetchedAt: tNow, instance: 'inst-A', signedIn: 1 }), true)
    // Browser clock jumps backward by 10s, gateway restarts as inst-B.
    const r2 = nextReq()
    assert.equal(
      agentsMod.noteSessions([s2], 2000, { reqId: r2, fetchedAt: tNow - 10_000, instance: 'inst-B', signedIn: 1 }),
      true,
      'browser clock stepping backward must NOT reject inst-B',
    )
    assert.equal(agentsMod.knownSession('s-2')?.id, 's-2')
  })

  // R3-1c (P1-1): Missing X-Corral-Instance header forever must NOT cause an infinite loop over 2 simulated minutes.
  await r3Check('R3-1c (P1-1: missing header forever over 2 min)', async () => {
    let sessReqs = 0
    let bootReqs = 0
    let serverInst = 'inst-A'
    let sendInstHeader = true
    let serverNowUs = 1_900_000_000_000_000
    const S1 = makeSession('aaaa1111aaaa1111aaaa1111aaaa1111', 1, 'working')
    const S2 = makeSession('bbbb2222bbbb2222bbbb2222bbbb2222', 1, 'working')
    let serverSessions = [S1, S2]
    pushConnected = true
    coveredHosts = new Set([1])
    apiHandler = async (_m, path, _b, opts) => {
      if (path === '/api/hosts') return [{ id: 1 }]
      if (path === '/api/sessions') {
        sessReqs++
        serverNowUs += 1000
        const hdrs = { 'X-Corral-Now': String(serverNowUs) }
        if (sendInstHeader) hdrs['X-Corral-Instance'] = serverInst
        opts?.onResponse?.({ headers: new Headers(hdrs) })
        return serverSessions
      }
      return []
    }

    let keptStore = null
    const env = {
      useCallback: (fn) => fn,
      sessionsLoadedRef: { current: false },
      instanceRef: { current: null },
      userRef: { current: undefined },
      userGen: { current: -1 },
      reopening: { current: false },
      leftRef: { current: false },
      pendingKeepTabsRef: { current: null },
      mountedReqIdRef: { current: 0 },
      endedAt: { current: new Map() },
      loadRef: { current: () => agentsMod.readSessionsNow() },
      tabsRef: { current: [] },
      currentRef: { current: S1.id },
      prePushTabsRef: { current: null },
      nextRouteAfterClosingTab,
      navigate: () => {},
      authGen: () => curAuthGen,
      isActiveSessionState: (st) => st === 'running' || st === 'reconnecting',
      isExplicitlyClosedSession: (id) =>
        typeof agentsMod.isExplicitlyClosedSession === 'function' ? agentsMod.isExplicitlyClosedSession(id) : false,
      inPlace: (x) => x,
      markRead: () => {},
      setSessions: () => {},
      setInitialError: () => {},
      setListAt: () => {},
      errorText: (e) => String(e),
      readKept: () => keptStore,
      writeKept: (v) => {
        keptStore = v
      },
      keptOpen: (k, running) => running.some((s) => s.host_id === k.host_id && s.mux_session === k.open.name),
      choiceOf: (s) => ({ kind: s.persistence, name: s.mux_session }),
      estimateSize: () => ({ cols: 80, rows: 24 }),
      KEPT_FRESH: 3600_000,
      toast: () => {},
      t: (k) => k,
      probeBootstrap: async () => {
        bootReqs++
        return { instance: serverInst, user: { id: 1 } }
      },
      api: async () => ({}),
    }
    const { applyFeed } = new Function('env', `with (env) {\n${tabsFnsJs}\nreturn { applyFeed }\n}`)(env)

    curAuthGen = 1
    agentsMod.forgetSessions()
    const mTabs = mountR2(() => agentsMod.useSessionsFeed(true, 5000))
    await flushMicro()
    applyFeed(mTabs.render())
    await flushMicro()
    assert.equal(keptStore?.instance, 'inst-A')

    // Gateway restarts as inst-B and stops sending X-Corral-Instance header forever.
    // Another device closes S2.
    serverInst = 'inst-B'
    sendInstHeader = false
    serverSessions = [S1]
    const beforeReqs = sessReqs
    const beforeBoot = bootReqs
    agentsMod.applySessionStatePush({ session: S2.id, host: 1, state: 'closed', reason: 'closed by user' })

    // Simulate 2 full minutes feeding every new seq into applyFeed.
    let lastSeq = mTabs.render().seq
    for (let step = 0; step < 240; step++) {
      await clk.advance(500)
      await flushMicro()
      const snap = mTabs.render()
      if (snap.seq !== lastSeq) {
        lastSeq = snap.seq
        applyFeed(snap)
        await flushMicro()
      }
    }
    const reqsIn2Min = sessReqs - beforeReqs
    const bootsIn2Min = bootReqs - beforeBoot
    assert.ok(reqsIn2Min <= 6, `missing X-Corral-Instance must NOT loop over 2 min, got ${reqsIn2Min} GETs (boots=${bootsIn2Min})`)
    assert.ok(bootsIn2Min <= 3, `missing X-Corral-Instance must NOT loop bootstrap probes, got ${bootsIn2Min}`)
  })

  // R3-1d (Ordering rule + refused read not treated as success in freshness):
  await r3Check('R3-1d (start-order refusal + freshness)', async () => {
    assert.equal(typeof agentsMod.beginSessionsFetch, 'function', 'agents.ts must export beginSessionsFetch')
    let sessReqs = 0
    let holdFirst = true
    let releaseFirst = null
    let serverNowUs = 1_910_000_000_000_000
    pushConnected = true
    coveredHosts = new Set([1])
    apiHandler = (_m, path, _b, opts) => {
      if (path === '/api/hosts') return Promise.resolve([{ id: 1 }])
      if (path === '/api/sessions') {
        sessReqs++
        const reqNum = sessReqs
        serverNowUs += 1000
        const nowUs = serverNowUs
        const finish = () => {
          opts?.onResponse?.({ headers: new Headers({ 'X-Corral-Now': String(nowUs), 'X-Corral-Instance': 'inst-ord' }) })
          return [makeSession(`s-poll-${reqNum}`, 1, 'working')]
        }
        if (holdFirst) {
          holdFirst = false
          return new Promise((res) => {
            releaseFirst = () => res(finish())
          })
        }
        return Promise.resolve(finish())
      }
      return Promise.resolve([])
    }
    agentsMod.forgetSessions()
    mountR2(() => agentsMod.useRunningSessions(true, 3000))
    await flushMicro()
    assert.ok(releaseFirst, 'poller GET #1 should be in flight')

    // External caller (e.g. Terminal.tsx loadInfo) starts LATER (higher reqId) and arrives FIRST!
    const extReqId = agentsMod.beginSessionsFetch()
    assert.equal(
      agentsMod.noteSessions([makeSession('s-ext-newer', 1, 'working')], 500, {
        reqId: extReqId,
        fetchedAt: clk.now(),
        instance: 'inst-ord',
        signedIn: curAuthGen,
      }),
      true,
    )

    // Poller GET #1 (started earlier) now resolves -> MUST be refused (not overwrite s-ext-newer)
    // AND because it was refused, freshness must NOT treat it as a successful read -> next poll is fast (3s, not 60s)!
    releaseFirst()
    releaseFirst = null
    await flushMicro()
    assert.equal(agentsMod.knownSession('s-ext-newer')?.id, 's-ext-newer', 'older poller response must not overwrite newer external response')
    const afterRefused = sessReqs
    await clk.advance(3_000)
    await flushMicro()
    assert.equal(sessReqs, afterRefused + 1, 'refused poller read must not mark freshness current (must retry at 3s, not 60s)')

    // Also verify in-order arrival accepts both (rA then rB) and SessionsResponseMeta requires reqId: number.
    const rA = agentsMod.beginSessionsFetch()
    const rB = agentsMod.beginSessionsFetch()
    assert.equal(agentsMod.noteSessions([makeSession('s-a-in-order', 1, 'working')], 600, { reqId: rA, fetchedAt: clk.now(), instance: 'inst-ord', signedIn: curAuthGen }), true)
    assert.equal(agentsMod.noteSessions([makeSession('s-b-in-order', 1, 'working')], 700, { reqId: rB, fetchedAt: clk.now(), instance: 'inst-ord', signedIn: curAuthGen }), true)
    assert.equal(agentsMod.knownSession('s-b-in-order')?.id, 's-b-in-order')
    const agentsSrc = readSrc('../src/terminal/agents.ts')
    assert.match(agentsSrc, /export interface SessionsResponseMeta \{\s*reqId: number\s+fetchedAt: number\s+instance: string \| null/, 'SessionsResponseMeta must require reqId, fetchedAt, and instance')
  })

  // R3-1e (P2-5): Close push while GET is in flight must NEVER bring closed session back (no A,B -> A -> A,B -> A flicker).
  await r3Check('R3-1e (P2-5: close push blocks stale GET from resurrecting session)', async () => {
    agentsMod.forgetSessions()
    const sA = makeSession('sess-a', 1, 'working')
    const sB = makeSession('sess-b', 1, 'working')
    const nextReq = () => (typeof agentsMod.beginSessionsFetch === 'function' ? agentsMod.beginSessionsFetch() : undefined)
    const r0 = nextReq()
    assert.equal(agentsMod.noteSessions([sA, sB], 1000, { reqId: r0, fetchedAt: clk.now(), instance: 'inst-1', signedIn: 1 }), true)

    // GET #1 starts while both A and B are on server.
    const r1 = nextReq()
    // Before GET #1 arrives, another device closes B -> push arrives and removes B.
    agentsMod.applySessionStatePush({ session: 'sess-b', host: 1, state: 'closed', reason: 'closed by user' })
    const mTabs = mountR2(() => agentsMod.useSessionsFeed(false, 5000))
    assert.deepEqual(
      mTabs.render().raw?.map((x) => x.id),
      ['sess-a'],
    )

    // Now GET #1 (which started BEFORE the close push!) returns [sA, sB].
    // B MUST NOT come back in raw OR serverRaw!
    assert.equal(agentsMod.noteSessions([sA, sB], 1010, { reqId: r1, fetchedAt: clk.now(), instance: 'inst-1', signedIn: 1 }), true)
    assert.deepEqual(
      mTabs.render().raw?.map((x) => x.id),
      ['sess-a'],
      'stale GET started before close push must not resurrect sess-b',
    )

    // A LATER GET #2 started AFTER the push MAY bring sess-b back if server reports it.
    const r2 = nextReq()
    assert.equal(agentsMod.noteSessions([sA, sB], 1020, { reqId: r2, fetchedAt: clk.now(), instance: 'inst-1', signedIn: 1 }), true)
    assert.deepEqual(
      mTabs.render().raw?.map((x) => x.id),
      ['sess-a', 'sess-b'],
      'later GET started after close push may restore sess-b',
    )

    // And a running push forgets the ended record immediately.
    const r3 = nextReq()
    agentsMod.applySessionStatePush({ session: 'sess-b', host: 1, state: 'closed', reason: 'closed by user' })
    agentsMod.applySessionStatePush({ session: 'sess-b', host: 1, state: 'running' })
    assert.equal(agentsMod.noteSessions([sA, sB], 1030, { reqId: r3, fetchedAt: clk.now(), instance: 'inst-1', signedIn: 1 }), true)
    assert.deepEqual(
      mTabs.render().raw?.map((x) => x.id),
      ['sess-a', 'sess-b'],
      'running push must forget ended record',
    )
  })

  // R3-2 (Point 3 Scenarios A & B + Gateway Shutdown Restart):
  // Never reopen an explicitly closed session (even when bootstrap fails once or push batches with full list),
  // while STILL reopening tabs lost in a real gateway shutdown/restart.
  await r3Check('R3-2 (Point 3 Scenarios A, B, and shutdown restart)', async () => {
    const S1 = { id: '1111aaaa1111aaaa1111aaaa1111aaaa', host_id: 1, state: 'running', persistence: 'tmux', mux_session: 'work1' }
    const S2 = { id: '2222bbbb2222bbbb2222bbbb2222bbbb', host_id: 1, state: 'running', persistence: 'tmux', mux_session: 'work2' }
    const postCalls = []
    let keptStore = null
    let bootFail = false
    let serverInst = 'inst-A'

    const env = {
      useCallback: (fn) => fn,
      sessionsLoadedRef: { current: false },
      instanceRef: { current: null },
      userRef: { current: undefined },
      userGen: { current: -1 },
      reopening: { current: false },
      leftRef: { current: false },
      pendingKeepTabsRef: { current: null },
      mountedReqIdRef: { current: 0 },
      endedAt: { current: new Map() },
      loadRef: { current: () => {} },
      tabsRef: { current: [S1, S2] },
      currentRef: { current: S1.id },
      prePushTabsRef: { current: null },
      nextRouteAfterClosingTab,
      navigate: () => {},
      authGen: () => 1,
      isActiveSessionState: (st) => st === 'running' || st === 'reconnecting',
      isExplicitlyClosedSession: (id) =>
        typeof agentsMod.isExplicitlyClosedSession === 'function' ? agentsMod.isExplicitlyClosedSession(id) : false,
      inPlace: (x) => x,
      markRead: () => {},
      setSessions: () => {},
      setInitialError: () => {},
      setListAt: () => {},
      errorText: (e) => String(e),
      readKept: () => keptStore,
      writeKept: (v) => {
        keptStore = v
      },
      keptOpen: (k, running) => running.some((s) => s.host_id === k.host_id && s.mux_session === k.open.name),
      choiceOf: (s) => ({ kind: s.persistence, name: s.mux_session }),
      estimateSize: () => ({ cols: 80, rows: 24 }),
      KEPT_FRESH: 3600_000,
      toast: () => {},
      t: (k) => k,
      probeBootstrap: async () => (bootFail ? null : { instance: serverInst, user: { id: 1 } }),
      api: async (method, path, body) => {
        if (method === 'POST' && path === '/api/sessions') {
          postCalls.push(body)
          return S2
        }
        return {}
      },
    }
    const { applyFeed } = new Function('env', `with (env) {\n${tabsFnsJs}\nreturn { applyFeed }\n}`)(env)
    const nextReq = () => (typeof agentsMod.beginSessionsFetch === 'function' ? agentsMod.beginSessionsFetch() : undefined)

    // Initial state on inst-A with S1 and S2 saved.
    agentsMod.forgetSessions()
    const mTabs = mountR2(() => agentsMod.useSessionsFeed(false, 5000))
    agentsMod.noteSessions([S1, S2], 1000, { reqId: nextReq(), fetchedAt: clk.now(), instance: 'inst-A', signedIn: 1 })
    applyFeed(mTabs.render())
    await flushMicro()
    assert.equal(keptStore?.instance, 'inst-A')
    assert.equal(keptStore?.tabs?.length, 2)

    // Scenario A: gateway restarts to inst-B preserving S1,S2; first bootstrap fails; Device B explicitly closes S2;
    // then next poll + bootstrap succeeds -> MUST NOT reopen S2!
    serverInst = 'inst-B'
    bootFail = true
    agentsMod.noteSessions([S1, S2], 2000, { reqId: nextReq(), fetchedAt: clk.now(), instance: 'inst-B', signedIn: 1 })
    applyFeed(mTabs.render())
    await flushMicro()
    assert.equal(keptStore?.instance, 'inst-A', 'failed bootstrap left keptStore on inst-A')

    agentsMod.applySessionStatePush({ session: S2.id, host: 1, state: 'closed', reason: 'closed by user' })
    bootFail = false
    agentsMod.noteSessions([S1], 3000, { reqId: nextReq(), fetchedAt: clk.now(), instance: 'inst-B', signedIn: 1 })
    applyFeed(mTabs.render())
    await flushMicro()
    assert.equal(postCalls.length, 0, `Scenario A must NOT reopen explicitly closed S2, got POSTs: ${JSON.stringify(postCalls)}`)

    // Scenario B: gateway restarts to inst-C preserving S1,S2; full list [S1,S2] AND close push for S2 arrive
    // before TerminalTabs processes the render -> applyFeed MUST use serverRaw for keepTabs and NOT reopen S2!
    keptStore = {
      instance: 'inst-B',
      user: 1,
      at: clk.now(),
      tabs: [
        { id: S1.id, host_id: 1, open: { kind: 'tmux', name: 'work1' } },
        { id: S2.id, host_id: 1, open: { kind: 'tmux', name: 'work2' } },
      ],
    }
    env.instanceRef.current = 'inst-B'
    serverInst = 'inst-C'
    agentsMod.noteSessions([S1, S2], 4000, { reqId: nextReq(), fetchedAt: clk.now(), instance: 'inst-C', signedIn: 1 })
    // Push arrives BEFORE applyFeed runs (same React batch!).
    agentsMod.applySessionStatePush({ session: S2.id, host: 1, state: 'closed', reason: 'closed by user' })
    applyFeed(mTabs.render())
    await flushMicro()
    assert.equal(postCalls.length, 0, `Scenario B must NOT reopen S2 when batched with close push, got POSTs: ${JSON.stringify(postCalls)}`)

    // Scenario B2: same batching with an 'exited' push (NOT explicit closed!) proves keepTabs uses serverRaw
    // (gateway's full list [S1, S2] for inst-C2) instead of push-mutated raw ([S1]).
    keptStore = {
      instance: 'inst-C',
      user: 1,
      at: clk.now(),
      tabs: [
        { id: S1.id, host_id: 1, open: { kind: 'tmux', name: 'work1' } },
        { id: S2.id, host_id: 1, open: { kind: 'tmux', name: 'work2' } },
      ],
    }
    env.instanceRef.current = 'inst-C'
    serverInst = 'inst-C2'
    agentsMod.forgetSessions()
    agentsMod.noteSessions([S1, S2], 4500, { reqId: nextReq(), fetchedAt: clk.now(), instance: 'inst-C2', signedIn: 1 })
    agentsMod.applySessionStatePush({ session: S2.id, host: 1, state: 'exited', reason: 'process exited' })
    applyFeed(mTabs.render())
    await flushMicro()
    assert.equal(postCalls.length, 0, `Scenario B2 (exited push batched with full list) must use serverRaw and NOT reopen S2, got POSTs: ${JSON.stringify(postCalls)}`)

    // Shutdown/restart test: gateway shuts down sending reason_code:'server_shutdown', then restarts as inst-D
    // having lost S2 -> keepTabs MUST STILL reopen S2!
    agentsMod.forgetSessions()
    env.instanceRef.current = 'inst-C'
    keptStore = {
      instance: 'inst-C',
      user: 1,
      at: clk.now(),
      tabs: [
        { id: S1.id, host_id: 1, open: { kind: 'tmux', name: 'work1' } },
        { id: S2.id, host_id: 1, open: { kind: 'tmux', name: 'work2' } },
      ],
    }
    agentsMod.noteSessions([S1, S2], 5000, { reqId: nextReq(), fetchedAt: clk.now(), instance: 'inst-C', signedIn: 1 })
    agentsMod.applySessionStatePush({
      session: S2.id,
      host: 1,
      state: 'closed',
      reason: 'server shutting down',
      reason_code: 'server_shutdown',
    })
    serverInst = 'inst-D'
    agentsMod.noteSessions([S1], 6000, { reqId: nextReq(), fetchedAt: clk.now(), instance: 'inst-D', signedIn: 1 })
    applyFeed(mTabs.render())
    await flushMicro()
    assert.equal(postCalls.length, 1, 'tab lost during gateway server_shutdown restart MUST still be reopened by keepTabs')
  })

  // R3-3a (Point 2): Page already loaded [] (empty array, not null); session opens on uncovered host 2 -> GET in flight
  // reading working -> host 2 gains cover while GET in flight -> old GET returns working -> MUST catch up promptly!
  await r3Check('R3-3a (Point 2: host gains cover while GET in flight after empty list)', async () => {
    let sessReqs = 0
    let serverNowUs = 1_920_000_000_000_000
    let holdNext = false
    let releaseNext = null
    let serverSessions = []
    pushConnected = true
    coveredHosts = new Set([1]) // host 2 uncovered
    apiHandler = (_m, path, _b, opts) => {
      if (path === '/api/hosts') return Promise.resolve([{ id: 1 }, { id: 2 }])
      if (path === '/api/sessions') {
        sessReqs++
        const snap = [...serverSessions]
        serverNowUs += 1000
        const nowUs = serverNowUs
        const finish = () => {
          opts?.onResponse?.({ headers: new Headers({ 'X-Corral-Now': String(nowUs), 'X-Corral-Instance': 'inst-p2' }) })
          return snap
        }
        if (holdNext) {
          holdNext = false
          return new Promise((res) => {
            releaseNext = () => res(finish())
          })
        }
        return Promise.resolve(finish())
      }
      return Promise.resolve([])
    }
    agentsMod.forgetSessions()
    const m = mountR2(() => agentsMod.useRunningSessions(true, 3000))
    await flushMicro()
    assert.deepEqual(m.render().sessions, [], 'initial list is empty []')

    // Device B opens session on host 2 -> GET #2 starts reading 'working' and stays in flight.
    serverSessions = [makeSession('s-h2', 2, 'working')]
    holdNext = true
    agentsMod.applySessionStatePush({ session: 's-h2', host: 2, state: 'running' })
    await clk.advance(300)
    await flushMicro()
    assert.ok(releaseNext, 'GET #2 should be in flight')

    // Watcher transitions s-h2 to 'blocked' while host 2 is still uncovered, then host 2 gains cover BEFORE GET #2 returns!
    serverSessions = [makeSession('s-h2', 2, 'blocked')]
    coveredHosts = new Set([1, 2])
    notifyPushState()

    // Now stale GET #2 returns 'working'.
    releaseNext()
    releaseNext = null
    await clk.advance(1000)
    await flushMicro()
    assert.equal(m.render().sessions?.[0]?.meta?.waiting, 1, 'host gaining cover during in-flight GET after [] must catch up promptly')
  })

  // R3-3b (P2-4): Closing current tab navigates to neighbor in pre-close order in BOTH arrival orders
  // (DELETE-first AND close-push-first).
  await r3Check('R3-3b (P2-4: close current tab order — DELETE-first and push-first)', async () => {
    const A = { id: 'aaaa', host_id: 1, state: 'running', persistence: 'tmux', mux_session: 'a' }
    const B = { id: 'bbbb', host_id: 1, state: 'running', persistence: 'tmux', mux_session: 'b' }
    const C = { id: 'cccc', host_id: 1, state: 'running', persistence: 'tmux', mux_session: 'c' }

    const runOrder = (pushFirst, passSnap = true) => {
      let navigatedTo = null
      const env = {
        useCallback: (fn) => fn,
        sessionsLoadedRef: { current: true },
        instanceRef: { current: 'inst-1' },
        userRef: { current: 1 },
        userGen: { current: 1 },
        reopening: { current: false },
        leftRef: { current: false },
        endedAt: { current: new Map() },
        loadRef: { current: () => {} },
        tabsRef: { current: [A, B, C] },
        currentRef: { current: A.id },
        prePushTabsRef: { current: null },
        nextRouteAfterClosingTab,
        navigate: (r) => {
          navigatedTo = r
        },
        authGen: () => 1,
        isActiveSessionState: (st) => st === 'running' || st === 'reconnecting',
        isExplicitlyClosedSession: () => false,
        inPlace: (x) => x,
        markRead: () => {},
        setSessions: () => {},
        setInitialError: () => {},
        setListAt: () => {},
        errorText: (e) => String(e),
        readKept: () => null,
        writeKept: () => {},
        keptOpen: () => false,
        choiceOf: () => null,
        estimateSize: () => ({ cols: 80, rows: 24 }),
        KEPT_FRESH: 3600_000,
        toast: () => {},
        t: (k) => k,
        probeBootstrap: async () => ({ instance: 'inst-1', user: { id: 1 } }),
        api: async () => ({}),
      }
      const { endTab } = new Function('env', `with (env) {\n${tabsFnsJs}\nreturn { endTab }\n}`)(env)
      const snapAtConfirm = env.tabsRef.current
      if (pushFirst) {
        // Close push removes A from sessions; prePushTabsRef captures [A, B, C] before placeholder puts A at end: [B, C, A].
        env.prePushTabsRef.current = { id: A.id, tabs: env.tabsRef.current }
        env.tabsRef.current = [B, C, { id: A.id, host_id: 0, host_name: '', title: '' }]
      }
      if (passSnap) endTab(A.id, snapAtConfirm)
      else endTab(A.id)
      return navigatedTo
    }

    assert.equal(runOrder(false, true), '/t/bbbb', 'DELETE-first must navigate from A to B')
    assert.equal(runOrder(true, true), '/t/bbbb', 'push-first (with snapTabs) must ALSO navigate from A to B (not C)')
    assert.equal(runOrder(true, false), '/t/bbbb', 'push-first (1-arg endTab via prePushTabsRef) must ALSO navigate from A to B (not C)')
    // Also check TerminalTabs.tsx actually captures tabsRef.current before await api('DELETE', ...)
    const tabsSrc = readSrc('../src/pages/TerminalTabs.tsx')
    assert.match(
      tabsSrc,
      /const snapTabs = tabsRef\.current[\s\S]*?await api\('DELETE'[\s\S]*?endTab\(closing\.id,\s*snapTabs\)/,
      'TerminalTabs must capture tab order when user asks to close before awaiting DELETE',
    )
  })

  // R3-3c (P2-6): No duplicate catch-up after resume, and queued read must NOT fire while hidden.
  await r3Check('R3-3c (P2-6: no duplicate catch-up + no queued read while hidden)', async () => {
    let sessReqs = 0
    let serverNowUs = 1_930_000_000_000_000
    let holdNext = false
    let releaseNext = null
    let serverSessions = [makeSession('s1', 1, 'working')]
    pushConnected = true
    coveredHosts = new Set([1])
    apiHandler = (_m, path, _b, opts) => {
      if (path === '/api/hosts') return Promise.resolve([{ id: 1 }])
      if (path === '/api/sessions') {
        sessReqs++
        const snap = [...serverSessions]
        serverNowUs += 1000
        const nowUs = serverNowUs
        const finish = () => {
          opts?.onResponse?.({ headers: new Headers({ 'X-Corral-Now': String(nowUs), 'X-Corral-Instance': 'inst-p6' }) })
          return snap
        }
        if (holdNext) {
          holdNext = false
          return new Promise((res) => {
            releaseNext = () => res(finish())
          })
        }
        return Promise.resolve(finish())
      }
      return Promise.resolve([])
    }
    agentsMod.forgetSessions()
    mountR2(() => agentsMod.useRunningSessions(true, 3000))
    await flushMicro()
    assert.equal(sessReqs, 1)

    // Part 1: Hidden 30s -> background poll #2 in flight -> visible -> poll #2 finishes ->
    // MUST fire ONLY 1 catch-up read (#3), NOT a second duplicate (#4) 300ms later!
    docHidden = true
    for (const fn of docListeners.get('visibilitychange') ?? []) fn()
    holdNext = true
    await clk.advance(30_000)
    await flushMicro()
    assert.equal(sessReqs, 2)
    docHidden = false
    for (const fn of docListeners.get('visibilitychange') ?? []) fn()
    releaseNext()
    releaseNext = null
    await flushMicro()
    await clk.advance(1_000)
    await flushMicro()
    assert.equal(sessReqs, 3, `resume after hidden poll must send exactly 1 catch-up read (not duplicate), got sessReqs=${sessReqs}`)

    // Part 2: Hidden 30s -> poll #4 in flight -> visible (queues resume) -> hidden AGAIN before poll #4 finishes ->
    // poll #4 finishes -> MUST NOT fire queued read while hidden! Then visible later -> reads immediately!
    docHidden = true
    for (const fn of docListeners.get('visibilitychange') ?? []) fn()
    holdNext = true
    await clk.advance(30_000)
    await flushMicro()
    assert.equal(sessReqs, 4)
    docHidden = false
    for (const fn of docListeners.get('visibilitychange') ?? []) fn()
    docHidden = true
    for (const fn of docListeners.get('visibilitychange') ?? []) fn()
    releaseNext()
    releaseNext = null
    await flushMicro()
    await clk.advance(1_000)
    await flushMicro()
    assert.equal(sessReqs, 4, `queued resume must NOT run while page is hidden, got sessReqs=${sessReqs}`)

    // Now become visible -> stale list is read immediately!
    docHidden = false
    for (const fn of docListeners.get('visibilitychange') ?? []) fn()
    await flushMicro()
    assert.equal(sessReqs, 5, 'returning visible after skipped hidden catch-up must read immediately')
  })

  if (r3Failures.length > 0) {
    throw new Error(`Round 3 checks failed (${r3Failures.length}):\n  - ${r3Failures.join('\n  - ')}`)
  }

  // --- Round 4 regression checks ---
  const pushLogic = await import(pushLogicUrl)
  const loadRetryMod = await import(loadRetryUrl)
  const r4Failures = []
  async function r4Check(name, fn) {
    activeR2Mounts = []
    try {
      await fn()
    } catch (err) {
      r4Failures.push(`${name}: ${err?.message ?? err}`)
    } finally {
      for (const h of activeR2Mounts) h.unmount()
      activeR2Mounts = []
      clk.resetWallClock()
      docHidden = false
      agentsMod.setExitedAgentsEnabled(false)
      agentsMod.noteExitedAgents([], false)
      agentsMod.forgetSessions()
    }
  }

  // R4-1 (3-step polling interval):
  // - 60s ONLY when list current, push connected, visibleHostsLoaded, >=1 host, EVERY visible + session + exited host covered.
  // - 10s (AGENTS_IDLE_UNCOVERED_POLL) when list current, push connected, every active/exited host covered,
  //   but an idle visible host is uncovered (or visibleHosts not loaded, or 0 hosts).
  // - default interval otherwise; hidden stays 30s.
  await r4Check('R4-1 (3-step polling interval: 60s / 10s / default)', async () => {
    assert.equal(pushLogic.AGENTS_IDLE_UNCOVERED_POLL, 10000, 'AGENTS_IDLE_UNCOVERED_POLL must be 10000')
    const base = {
      defaultEvery: 3000,
      hidden: false,
      connected: true,
      sessionsLoaded: true,
      visibleHostsLoaded: true,
      current: true,
    }
    // 1 covered host + 2 idle uncovered hosts -> 10s (NOT 60s)
    assert.equal(
      pushLogic.agentsNextPollDelay({
        ...base,
        visibleHosts: [1, 2, 3],
        sessionHosts: [1],
        exitedHosts: [],
        isHostCovered: (id) => id === 1,
      }),
      10000,
      'idle uncovered host must use 10s step (not 60s)',
    )
    // All visible + session hosts covered (>=1 host) -> 60s
    assert.equal(
      pushLogic.agentsNextPollDelay({
        ...base,
        visibleHosts: [1, 2, 3],
        sessionHosts: [1],
        exitedHosts: [],
        isHostCovered: () => true,
      }),
      60000,
      'all visible and session hosts covered must use 60s step',
    )
    // visibleHosts not loaded yet -> 10s
    assert.equal(
      pushLogic.agentsNextPollDelay({
        ...base,
        visibleHostsLoaded: false,
        visibleHosts: [],
        sessionHosts: [1],
        exitedHosts: [],
        isHostCovered: (id) => id === 1,
      }),
      10000,
      'unknown visibleHosts with covered session host must use 10s step',
    )
    // 0 hosts -> 10s
    assert.equal(
      pushLogic.agentsNextPollDelay({
        ...base,
        visibleHosts: [],
        sessionHosts: [],
        exitedHosts: [],
        isHostCovered: () => false,
      }),
      10000,
      'zero hosts must use 10s step',
    )
    // Uncovered host with active session -> default 3s
    assert.equal(
      pushLogic.agentsNextPollDelay({
        ...base,
        visibleHosts: [1, 2],
        sessionHosts: [2],
        exitedHosts: [],
        isHostCovered: (id) => id === 1,
      }),
      3000,
      'uncovered active-session host must keep default 3s',
    )
    // Uncovered host with exited record -> default 3s
    assert.equal(
      pushLogic.agentsNextPollDelay({
        ...base,
        visibleHosts: [1, 2],
        sessionHosts: [1],
        exitedHosts: [2],
        isHostCovered: (id) => id === 1,
      }),
      3000,
      'uncovered exited-agent host must keep default 3s',
    )
    // defaultEvery > 10s (e.g. 15s waiting count) must not speed up to 10s
    assert.equal(
      pushLogic.agentsNextPollDelay({
        ...base,
        defaultEvery: 15000,
        visibleHosts: [1, 2],
        sessionHosts: [1],
        exitedHosts: [],
        isHostCovered: (id) => id === 1,
      }),
      15000,
      'defaultEvery=15s must not speed up to 10s on idle uncovered host',
    )

    // Verify shared poller actually polls every 10s (not 60s, not 3s) with 1 covered + 2 idle uncovered hosts!
    let sessReqs = 0
    let serverNowUs = 2_000_000_000_000_000
    pushConnected = true
    coveredHosts = new Set([1])
    apiHandler = async (_m, path, _b, opts) => {
      if (path === '/api/hosts') return [{ id: 1 }, { id: 2 }, { id: 3 }]
      if (path === '/api/sessions') {
        sessReqs++
        serverNowUs += 1000
        opts?.onResponse?.({ headers: new Headers({ 'X-Corral-Now': String(serverNowUs), 'X-Corral-Instance': 'inst-10s' }) })
        return [makeSession('s1', 1, 'working')]
      }
      return []
    }
    agentsMod.forgetSessions()
    mountR2(() => agentsMod.useRunningSessions(true, 3000))
    await flushMicro()
    assert.equal(sessReqs, 1)
    await clk.advance(9_999)
    await flushMicro()
    assert.equal(sessReqs, 1, 'should not poll before 10s with idle uncovered hosts')
    await clk.advance(1)
    await flushMicro()
    assert.equal(sessReqs, 2, 'should poll at 10s with idle uncovered hosts')
    await clk.advance(20_000)
    await flushMicro()
    assert.equal(sessReqs, 4, '30s window with idle uncovered hosts should fire 3 polls (at 10s, 20s, 30s)')
  })

  // R4-2a (P1-1: TerminalTabs.keepTabs stale cached list at mount + latest pending list during bootstrap):
  await r4Check('R4-2a (P1-1: keepTabs skips pre-mount cache and coalesces latest pending list)', async () => {
    const W1 = { id: '1111aaaa1111aaaa1111aaaa1111aaaa', host_id: 1, state: 'running', persistence: 'tmux', mux_session: 'work1' }
    const W2 = { id: '2222bbbb2222bbbb2222bbbb2222bbbb', host_id: 1, state: 'running', persistence: 'tmux', mux_session: 'work2' }
    const W3 = { id: '3333cccc3333cccc3333cccc3333cccc', host_id: 1, state: 'running', persistence: 'tmux', mux_session: 'work3' }
    const W4 = { id: '4444dddd4444dddd4444dddd4444dddd', host_id: 1, state: 'running', persistence: 'tmux', mux_session: 'work4' }

    // 1) Pre-mount cached list from Hosts page (reqId <= mountedReqId):
    //    applyFeed shows it in UI (setSessions) but MUST NOT invoke keepTabs (no bootstrap, no writeKept, no POST).
    agentsMod.forgetSessions()
    const preMountReq = agentsMod.beginSessionsFetch()
    agentsMod.noteSessions([W1, W2], 1000, { reqId: preMountReq, fetchedAt: clk.now(), instance: 'inst-1', signedIn: 1 })

    let keptStore = {
      instance: 'inst-0',
      user: 1,
      at: clk.now(),
      tabs: [{ id: W1.id, host_id: 1, open: { kind: 'tmux', name: 'work1' } }],
    }
    let shownSessions = null
    let bootCalls = 0
    let activeBoots = 0
    let maxConcurrentBoots = 0
    let releaseBoot1 = null
    const postCalls = []

    const mountReqSeq = typeof agentsMod.currentSessionsReqSeq === 'function' ? agentsMod.currentSessionsReqSeq() : preMountReq
    const env = {
      useCallback: (fn) => fn,
      sessionsLoadedRef: { current: false },
      instanceRef: { current: null },
      userRef: { current: undefined },
      userGen: { current: -1 },
      reopening: { current: false },
      pendingKeepTabsRef: { current: null },
      leftRef: { current: false },
      mountedReqIdRef: { current: mountReqSeq },
      endedAt: { current: new Map() },
      loadRef: { current: () => {} },
      tabsRef: { current: [] },
      currentRef: { current: 'agents' },
      prePushTabsRef: { current: null },
      nextRouteAfterClosingTab,
      navigate: () => {},
      authGen: () => 1,
      isActiveSessionState: (st) => st === 'running' || st === 'reconnecting',
      isExplicitlyClosedSession: (id) =>
        typeof agentsMod.isExplicitlyClosedSession === 'function' ? agentsMod.isExplicitlyClosedSession(id) : false,
      inPlace: (x) => x,
      markRead: () => {},
      setSessions: (next) => {
        shownSessions = next
      },
      setInitialError: () => {},
      setListAt: () => {},
      errorText: (e) => String(e),
      readKept: () => keptStore,
      writeKept: (v) => {
        keptStore = v
      },
      keptOpen: (k, running) => running.some((s) => s.host_id === k.host_id && s.mux_session === k.open.name),
      choiceOf: (s) => ({ kind: s.persistence, name: s.mux_session }),
      estimateSize: () => ({ cols: 80, rows: 24 }),
      KEPT_FRESH: 3600_000,
      toast: () => {},
      t: (k) => k,
      probeBootstrap: () => {
        bootCalls++
        activeBoots++
        maxConcurrentBoots = Math.max(maxConcurrentBoots, activeBoots)
        if (bootCalls === 1) {
          return new Promise((res) => {
            releaseBoot1 = () => {
              activeBoots--
              res({ instance: 'inst-1', user: { id: 1 } })
            }
          })
        }
        activeBoots--
        return Promise.resolve({ instance: 'inst-1', user: { id: 1 } })
      },
      api: async (method, path, body) => {
        if (method === 'POST' && path === '/api/sessions') postCalls.push(body)
        return {}
      },
    }
    const { applyFeed } = new Function('env', `with (env) {\n${tabsFnsJs}\nreturn { applyFeed }\n}`)(env)
    const mTabs = mountR2(() => agentsMod.useSessionsFeed(false, 5000))

    // Apply pre-mount cached snapshot
    applyFeed(mTabs.render())
    await flushMicro()
    assert.deepEqual(shownSessions?.map((x) => x.id), [W1.id, W2.id], 'cached snapshot must still be shown at mount')
    assert.equal(bootCalls, 0, 'pre-mount cached snapshot must NOT trigger keepTabs/bootstrap')
    assert.equal(keptStore.instance, 'inst-0', 'pre-mount cached snapshot must NOT overwrite keptStore')

    // 2) Post-mount list L1 ([W1, W2]) enters keepTabs and waits for slow bootstrap.
    //    While waiting, L2 ([W1, W3]) and L3 ([W1, W3, W4]) arrive.
    //    Never two keepTabs at once; after L1 finishes, L3 MUST run and be what is saved at the end!
    const rPost1 = agentsMod.beginSessionsFetch()
    agentsMod.noteSessions([W1, W2], 2000, { reqId: rPost1, fetchedAt: clk.now(), instance: 'inst-1', signedIn: 1 })
    applyFeed(mTabs.render())
    await flushMicro()
    assert.equal(bootCalls, 1, 'post-mount list L1 should start keepTabs/bootstrap')
    assert.ok(releaseBoot1, 'L1 bootstrap should be awaiting')

    const rPost2 = agentsMod.beginSessionsFetch()
    agentsMod.noteSessions([W1, W3], 3000, { reqId: rPost2, fetchedAt: clk.now(), instance: 'inst-1', signedIn: 1 })
    applyFeed(mTabs.render())

    const rPost3 = agentsMod.beginSessionsFetch()
    agentsMod.noteSessions([W1, W3, W4], 4000, { reqId: rPost3, fetchedAt: clk.now(), instance: 'inst-1', signedIn: 1 })
    applyFeed(mTabs.render())
    await flushMicro()
    assert.equal(maxConcurrentBoots, 1, 'must never run two keepTabs concurrently')

    releaseBoot1()
    releaseBoot1 = null
    await flushMicro()
    assert.equal(maxConcurrentBoots, 1, 'must still never overlap two keepTabs runs')
    assert.deepEqual(
      keptStore.tabs.map((x) => x.open.name),
      ['work1', 'work3', 'work4'],
      'newest list arriving while keepTabs waited for bootstrap must be saved at the end',
    )
    assert.equal(postCalls.length, 0)

    // 3) The page is left while a list still waits for bootstrap: what the page
    //    opened next has saved meanwhile must stay.
    bootCalls = 0
    env.userRef.current = undefined
    const rLeft = agentsMod.beginSessionsFetch()
    agentsMod.noteSessions([W1], 5000, { reqId: rLeft, fetchedAt: clk.now(), instance: 'inst-1', signedIn: 1 })
    applyFeed(mTabs.render())
    await flushMicro()
    assert.ok(releaseBoot1, 'the list of the page being left should be waiting for bootstrap')
    env.leftRef.current = true
    const savedByNext = { instance: 'inst-1', user: 1, at: clk.now(), tabs: [{ id: W3.id, host_id: 1, open: { kind: 'tmux', name: 'work3' } }] }
    keptStore = savedByNext
    releaseBoot1()
    await flushMicro()
    assert.equal(keptStore, savedByNext, 'a page already left must not overwrite the tabs saved by the next one')
  })

  // R4-2b (P1-2: clock step-back during Retry-After must not stop polling; 1-hour step-back must stay bounded):
  await r4Check('R4-2b (P1-2: clock step-back during Retry-After keeps polling & stays bounded)', async () => {
    let sessReqs = 0
    let failSecond = true
    let serverNowUs = 2_010_000_000_000_000
    pushConnected = false
    coveredHosts = new Set()
    apiHandler = async (_m, path, _b, opts) => {
      if (path === '/api/hosts') return [{ id: 1 }]
      if (path === '/api/sessions') {
        sessReqs++
        if (sessReqs === 2 && failSecond) {
          failSecond = false
          const err = new Error('unavailable')
          err.status = 503
          err.code = 'unavailable'
          err.retryAfter = '10'
          throw err
        }
        serverNowUs += 1000
        opts?.onResponse?.({ headers: new Headers({ 'X-Corral-Now': String(serverNowUs), 'X-Corral-Instance': 'inst-clk' }) })
        return [makeSession('s1', 1, sessReqs >= 3 ? 'blocked' : 'working')]
      }
      return []
    }
    agentsMod.forgetSessions()
    const m = mountR2(() => agentsMod.useRunningSessions(true, 3000))
    await flushMicro()
    assert.equal(sessReqs, 1)

    // 3s -> poll #2 fails with 503 Retry-After: 10
    await clk.advance(3_000)
    await flushMicro()
    assert.equal(sessReqs, 2)

    // Clock steps back 1s during the 10s Retry-After wait!
    clk.shiftWallClock(-1_000)
    await clk.advance(10_000)
    await flushMicro()
    // Advance another 30s -> polling MUST NOT have stopped forever!
    await clk.advance(30_000)
    await flushMicro()
    assert.ok(sessReqs >= 5, `polling must recover and continue after 1s clock step-back during Retry-After, got sessReqs=${sessReqs}`)
    assert.equal(m.render().sessions?.[0]?.meta?.waiting, 1, 'recovered poll must observe blocked state')

    // Part 2: 1-hour backward clock jump during Retry-After: 10 must NOT cause a 1-hour wait!
    let reqs2 = 0
    const ctl = loadRetryMod.createLoadRetryController({
      load: () => {
        reqs2++
        if (reqs2 === 1) return Promise.resolve(['ok'])
        if (reqs2 === 2) {
          const err = new Error('unavailable')
          err.status = 503
          err.code = 'unavailable'
          err.retryAfter = '10'
          return Promise.reject(err)
        }
        return Promise.resolve(['ok2'])
      },
      hasData: () => reqs2 >= 1,
      isHidden: () => false,
      selfRetry: false,
      now: clk.now,
      setTimer: clk.setTimeout,
      clearTimer: clk.clearTimeout,
      onSuccess: () => {},
      onError: () => {},
    })
    ctl.trigger()
    await flushMicro()
    ctl.trigger({ source: 'poll' })
    await flushMicro()
    assert.equal(reqs2, 2)
    clk.shiftWallClock(-3_600_000) // clock jumps back 1 hour!
    const bounded = ctl.nextPollDelay(3000)
    assert.ok(bounded <= 10_000, `nextPollDelay after 1-hour clock jump back must stay <= original 10s Retry-After, got ${bounded}`)
    await clk.advance(bounded)
    ctl.trigger({ source: 'poll' })
    await flushMicro()
    assert.equal(reqs2, 3, 'poll after bounded Retry-After must run (not wait 1 hour)')
    ctl.cancel()
  })

  // R4-2c (P1-3: expectSession expiry timer takes effect at `until` without waiting for next poll):
  await r4Check('R4-2c (P1-3: expectSession expires via timer at until)', async () => {
    let sessReqs = 0
    let serverNowUs = 2_020_000_000_000_000
    pushConnected = true
    coveredHosts = new Set([1])
    const mkBlocked = (title) => ({
      id: 'sess-exp',
      host_id: 1,
      host_name: 'box1',
      state: 'running',
      created_at: 1000,
      persistence: 'herdr',
      mux_session: 'default',
      meta: {
        t: 'herdr',
        waiting: 1,
        workspaces: [
          {
            id: 'ws1',
            label: 'main',
            agents: [{ pane_id: '%1', agent: 'claude', status: 'blocked', title, cwd: '/work', since: 1000 }],
          },
        ],
      },
    })
    let serverSessions = [mkBlocked('Question 1')]
    apiHandler = async (_m, path, _b, opts) => {
      if (path === '/api/hosts') return [{ id: 1 }]
      if (path === '/api/sessions') {
        sessReqs++
        serverNowUs += 1000
        opts?.onResponse?.({ headers: new Headers({ 'X-Corral-Now': String(serverNowUs), 'X-Corral-Instance': 'inst-exp' }) })
        return serverSessions
      }
      return []
    }
    agentsMod.forgetSessions()
    const m = mountR2(() => agentsMod.useRunningSessions(true, 3000))
    await flushMicro()
    assert.equal(agentsMod.waitingAgents(m.render().sessions), 1)

    // User answers -> 4s expectation flips status to working immediately.
    agentsMod.expectSession(
      'sess-exp',
      (s) => agentsMod.answeredHerdr(s, '%1'),
      (s) => !agentsMod.paneWaits(s, '%1'),
      4000,
    )
    await flushMicro()
    assert.equal(agentsMod.waitingAgents(m.render().sessions), 0, 'expectSession immediately shows working (0 waiting)')

    // 1s later, agent asks Question 2 (still blocked); push triggers catch-up GET.
    await clk.advance(1_000)
    serverSessions = [mkBlocked('Question 2')]
    for (const fn of pushAgentListeners) fn(1)
    await clk.advance(350)
    await flushMicro()
    assert.equal(agentsMod.waitingAgents(m.render().sessions), 0, 'at 1.35s expectation still active')
    const reqsAt1350 = sessReqs

    // Advance to 4.000s (well before the 60s poll, with zero further GETs!):
    await clk.advance(2_650)
    await flushMicro()
    assert.equal(sessReqs, reqsAt1350, 'expiry must not require an extra GET /api/sessions')
    assert.equal(agentsMod.waitingAgents(m.render().sessions), 1, 'at 4s expiry timer must restore blocked state and waiting count 1')

    // forgetSessions must clear pending expiry timer cleanly (zero dangling timers).
    m.unmount()
    agentsMod.expectSession(
      'sess-exp',
      (s) => agentsMod.answeredHerdr(s, '%1'),
      (s) => !agentsMod.paneWaits(s, '%1'),
      15000,
    )
    assert.ok(clk.pendingCount() >= 1, 'expectSession should arm expiry timer')
    agentsMod.forgetSessions()
    assert.equal(clk.pendingCount(), 0, 'forgetSessions must clear expectSession expiry timer')
    await clk.advance(20_000)
    await flushMicro()
    assert.equal(agentsMod.knownSession('sess-exp'), null)
  })

  // R4-2d (P2-3: closing current tab must pick a neighbour that still exists in the current list):
  await r4Check('R4-2d (P2-3: captured tab neighbour must still be open in current list)', async () => {
    const A = { id: 'aaaa', host_id: 1, state: 'running', persistence: 'tmux', mux_session: 'a' }
    const B = { id: 'bbbb', host_id: 1, state: 'running', persistence: 'tmux', mux_session: 'b' }
    const C = { id: 'cccc', host_id: 1, state: 'running', persistence: 'tmux', mux_session: 'c' }

    const runWithCurrent = (liveTabs, snapTabs) => {
      let navigatedTo = null
      const env = {
        useCallback: (fn) => fn,
        sessionsLoadedRef: { current: true },
        instanceRef: { current: 'inst-1' },
        userRef: { current: 1 },
        userGen: { current: 1 },
        reopening: { current: false },
        leftRef: { current: false },
        pendingKeepTabsRef: { current: null },
        mountedReqIdRef: { current: 0 },
        endedAt: { current: new Map() },
        loadRef: { current: () => {} },
        tabsRef: { current: liveTabs },
        currentRef: { current: A.id },
        prePushTabsRef: { current: null },
        nextRouteAfterClosingTab,
        navigate: (r) => {
          navigatedTo = r
        },
        authGen: () => 1,
        isActiveSessionState: (st) => st === 'running' || st === 'reconnecting',
        isExplicitlyClosedSession: () => false,
        inPlace: (x) => x,
        markRead: () => {},
        setSessions: () => {},
        setInitialError: () => {},
        setListAt: () => {},
        errorText: (e) => String(e),
        readKept: () => null,
        writeKept: () => {},
        keptOpen: () => false,
        choiceOf: () => null,
        estimateSize: () => ({ cols: 80, rows: 24 }),
        KEPT_FRESH: 3600_000,
        toast: () => {},
        t: (k) => k,
        probeBootstrap: async () => ({ instance: 'inst-1', user: { id: 1 } }),
        api: async () => ({}),
      }
      const { endTab } = new Function('env', `with (env) {\n${tabsFnsJs}\nreturn { endTab }\n}`)(env)
      endTab(A.id, snapTabs)
      return navigatedTo
    }

    // Window 1 clicked close on A with [A, B, C]; Window 2 closed B before DELETE A returned -> only C remains open!
    assert.equal(
      runWithCurrent([C, { id: A.id, host_id: 0, host_name: '', title: '' }], [A, B, C]),
      '/t/cccc',
      'closing A after another window closed B must navigate to still-open C (not dead B)',
    )
    // Both B and C closed while DELETE A was in flight -> navigates to /t
    assert.equal(
      runWithCurrent([{ id: A.id, host_id: 0, host_name: '', title: '' }], [A, B, C]),
      '/t',
      'closing A when no captured neighbours remain open must navigate to /t',
    )
  })

  if (r4Failures.length > 0) {
    throw new Error(`Round 4 checks failed (${r4Failures.length}):\n  - ${r4Failures.join('\n  - ')}`)
  }

  console.log('test-sessions-poll-unify: PASS')
} finally {
  globalThis.setTimeout = origSetTimeout
  globalThis.clearTimeout = origClearTimeout
  Date.now = origDateNow
  globalThis.document = origDoc
  globalThis.window = origWin
  delete globalThis.__unifyTest
}
