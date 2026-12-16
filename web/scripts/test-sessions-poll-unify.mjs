// Tests for:
// 1. Idle hosts (no active sessions) do not prevent slowing /api/sessions polling to 60s.
// 2. TerminalTabs, useRunningSessions (AgentsChat), Command Palette, and useWaitingCount
//    share a single /api/sessions poller (no duplicate requests within 30s).
// 3. Unmounting one consumer leaves the other consumer refreshing normally.
// 4. TerminalTabs alone slows to 60s when covered and refreshes immediately on push.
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
  let nextId = 1
  const timers = new Map()
  return {
    now: () => now,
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

// --- Part A: Pure allVisibleHostsCovered policy tests ---
const pushLogicSrc = readSrc('../src/terminal/pushEventsLogic.ts')
const pushLogicUrl = toDataUrl(transpile(pushLogicSrc))
const { allVisibleHostsCovered, agentsNextPollDelay, AGENTS_COVERED_POLL } = await import(pushLogicUrl)

// A1: Covered host 1 has sessions + uncovered hosts 2 and 3 have NO sessions -> slows to 60s.
{
  const covered = new Set([1])
  const allCov = allVisibleHostsCovered({
    connected: true,
    sessionsLoaded: true,
    visibleHostsLoaded: true,
    visibleHosts: [1, 2, 3],
    sessionHosts: [1],
    isHostCovered: (id) => covered.has(id),
  })
  assert.equal(allCov, true, 'idle uncovered hosts (2, 3) must NOT block 60s slowdown')
  assert.equal(
    agentsNextPollDelay({ defaultEvery: 3000, hidden: false, allCovered: allCov }),
    AGENTS_COVERED_POLL,
    'next poll delay must be 60s when only idle hosts are uncovered',
  )
}

// A2: Uncovered host 2 has 1 running session -> stays at 3s fast poll.
{
  const covered = new Set([1])
  const allCov = allVisibleHostsCovered({
    connected: true,
    sessionsLoaded: true,
    visibleHostsLoaded: true,
    visibleHosts: [1, 2, 3],
    sessionHosts: [1, 2],
    isHostCovered: (id) => covered.has(id),
  })
  assert.equal(allCov, false, 'uncovered host with running session must keep fast polling')
  assert.equal(
    agentsNextPollDelay({ defaultEvery: 3000, hidden: false, allCovered: allCov }),
    3000,
    'next poll delay must stay 3s when an uncovered host has a running session',
  )
}

// A3: Push disconnected -> fast polling even when all session hosts were previously covered.
{
  const covered = new Set([1])
  const allCov = allVisibleHostsCovered({
    connected: false,
    sessionsLoaded: true,
    visibleHostsLoaded: true,
    visibleHosts: [1, 2, 3],
    sessionHosts: [1],
    isHostCovered: (id) => covered.has(id),
  })
  assert.equal(allCov, false, 'disconnected push channel must keep fast polling')
  assert.equal(agentsNextPollDelay({ defaultEvery: 3000, hidden: false, allCovered: allCov }), 3000)
}

// A4: Zero running sessions across uncovered hosts while push WS connected -> slows to 60s
//     (gateway pushes session_state on open regardless of corrald).
{
  const allCov = allVisibleHostsCovered({
    connected: true,
    sessionsLoaded: true,
    visibleHostsLoaded: true,
    visibleHosts: [2, 3],
    sessionHosts: [],
    isHostCovered: () => false,
  })
  assert.equal(allCov, true, 'no active sessions with push WS connected must slow to 60s')
}

// A5: Sessions not yet loaded -> fast polling until first list returns.
{
  const allCov = allVisibleHostsCovered({
    connected: true,
    sessionsLoaded: false,
    visibleHostsLoaded: true,
    visibleHosts: [1],
    sessionHosts: [],
    isHostCovered: () => true,
  })
  assert.equal(allCov, false, 'before sessions load, must not slow to 60s')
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

    // Advance 30 seconds -> still ONLY 1 request total (next poll is at 60s)!
    await clk.advance(30_000)
    await flushMicro()
    assert.equal(sessReqs, 1, 'covered host + 2 idle uncovered hosts must send <= 1 GET /api/sessions in 30s')

    // Advance another 30 seconds (60s total) -> 2nd request fires at 60s!
    await clk.advance(30_000)
    await flushMicro()
    assert.equal(sessReqs, 2, '60s safety poll must fire at 60s')

    // B2: Cross-device session opened on uncovered host 2 -> gateway pushes session_state ->
    //     triggers immediate refresh AND switches polling to 3s because uncovered host 2 now has a session!
    serverSessions = [...serverSessions, makeSession('s3', 2, 'working')]
    agentsMod.applySessionStatePush({ session: 's3', host: 2, state: 'running' })
    await clk.advance(300) // exact 300ms coalescer flush
    await flushMicro()
    assert.equal(sessReqs, 3, 'session_state push for new session on uncovered host must immediately refresh list')

    // Because uncovered host 2 now has a running session, next poll MUST fire at 3s!
    await clk.advance(2999)
    await flushMicro()
    assert.equal(sessReqs, 3, 'should wait full 3s interval')
    await clk.advance(1)
    await flushMicro()
    assert.equal(sessReqs, 4, 'uncovered host with 1 running session must poll at 3s')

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

    // B4: Session on host 2 closes -> only covered host 1 remains -> TerminalTabs alone slows to 60s!
    serverSessions = [makeSession('s1', 1, 'working')]
    agentsMod.applySessionStatePush({ session: 's3', host: 2, state: 'closed' })
    await clk.advance(350)
    await flushMicro()
    const afterClose = sessReqs
    await clk.advance(30_000)
    await flushMicro()
    assert.equal(sessReqs, afterClose, 'TerminalTabs alone must slow to 60s when all active-session hosts are covered')

    // Push arrives while only TerminalTabs is mounted -> refreshes immediately!
    for (const fn of pushAgentListeners) fn(1)
    await clk.advance(350)
    await flushMicro()
    assert.equal(sessReqs, afterClose + 1, 'TerminalTabs alone must refresh immediately on agents push')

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

  // R2-B (Findings 3 & 4): Out-of-order instance preservation + required fetchedAt/instance in callers.
  await r2Check('R2-B (Findings 3 & 4: out-of-order instance & fetchedAt)', async () => {
    agentsMod.forgetSessions()
    const s1 = makeSession('s1', 1, 'working')
    const s2 = makeSession('s2', 1, 'working')
    const t0 = clk.now()

    // Establish inst-1 first.
    assert.equal(agentsMod.noteSessions([s1, s2], 1000, { fetchedAt: t0, instance: 'inst-1', signedIn: 1 }), true)

    // Gateway restarts as inst-2. A response with newer at=1050 arrives with instance:null first,
    // then an older at=1040 response carrying instance:'inst-2' arrives second.
    assert.equal(agentsMod.noteSessions([s1, s2], 1050, { fetchedAt: t0 + 20, instance: null, signedIn: 1 }), true)
    assert.equal(
      agentsMod.noteSessions([s1], 1040, { fetchedAt: t0 + 10, instance: 'inst-2', signedIn: 1 }),
      false,
      'older list payload must still be refused',
    )
    const mTabs = mountR2(() => agentsMod.useSessionsFeed(false, 5000))
    const snap = mTabs.render()
    assert.equal(snap.raw?.length, 2, 'newer list payload must be preserved')
    assert.equal(snap.instance, 'inst-2', 'newer instance must still be noted even when older list is refused')

    // Late pre-restart response (inst-1, earlier fetchedAt) arriving AFTER inst-2 must be rejected completely.
    assert.equal(
      agentsMod.noteSessions([s1], 1060, { fetchedAt: t0 - 10, instance: 'inst-1', signedIn: 1 }),
      false,
      'late pre-restart inst-1 response must be rejected after inst-2',
    )
    assert.equal(mTabs.render().instance, 'inst-2', 'late inst-1 response must NOT overwrite inst-2')

    // Finding 4: fetchedAt passed by caller (start time before close) is preserved verbatim (not Date.now()).
    const startedBeforeClose = clk.now() - 5000
    assert.equal(agentsMod.noteSessions([s1, s2], 2000, { fetchedAt: startedBeforeClose, instance: 'inst-2', signedIn: 1 }), true)
    assert.equal(mTabs.render().fetchedAt, startedBeforeClose, 'noteSessions must preserve caller fetchedAt start time')

    // Static check that Terminal.tsx (both loadInfo and loadSessions) and Hosts.tsx pass fetchedAt and instance.
    const termSrc = readSrc('../src/pages/Terminal.tsx')
    const hostsSrc = readSrc('../src/pages/Hosts.tsx')
    assert.match(termSrc, /X-Corral-Instance[\s\S]*?noteSessions\(list,\s*at,\s*\{\s*fetchedAt/, 'Terminal.tsx loadInfo must pass fetchedAt and instance')
    assert.match(termSrc, /X-Corral-Instance[\s\S]*?noteSessions\(l,\s*at,\s*\{\s*fetchedAt/, 'Terminal.tsx loadSessions must pass fetchedAt and instance')
    assert.match(hostsSrc, /X-Corral-Instance[\s\S]*?noteSessions\(x,\s*sessAt,\s*\{\s*fetchedAt/, 'Hosts.tsx must pass fetchedAt and instance')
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

  console.log('test-sessions-poll-unify: PASS')
} finally {
  globalThis.setTimeout = origSetTimeout
  globalThis.clearTimeout = origClearTimeout
  Date.now = origDateNow
  globalThis.document = origDoc
  globalThis.window = origWin
  delete globalThis.__unifyTest
}
