import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const here = dirname(fileURLToPath(import.meta.url))
const readSrc = (rel) => readFileSync(resolve(here, rel), 'utf8')
const transpile = (code) =>
  ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
const toDataUrl = (js) => `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`

const bootRetryUrl = toDataUrl(transpile(readSrc('../src/bootRetry.ts')))
const loadRetryUrl = toDataUrl(
  transpile(readSrc('../src/loadRetry.ts')).replace(/from\s+['"]\.\/bootRetry['"]/, `from '${bootRetryUrl}'`),
)
const m = await import(loadRetryUrl)

function makeClock() {
  let clock = 0
  let nextTid = 1
  const timers = new Map()
  const setTimer = (fn, ms) => {
    const id = nextTid++
    timers.set(id, { at: clock + ms, ms, fn })
    return id
  }
  const clearTimer = (id) => {
    timers.delete(id)
  }
  const advance = async (ms) => {
    const target = clock + ms
    while (true) {
      let soonestId = null
      let soonestAt = Infinity
      for (const [id, entry] of timers) {
        if (entry.at <= target && entry.at < soonestAt) {
          soonestAt = entry.at
          soonestId = id
        }
      }
      if (soonestId === null) break
      const entry = timers.get(soonestId)
      timers.delete(soonestId)
      clock = entry.at
      entry.fn()
      await Promise.resolve()
      await Promise.resolve()
    }
    clock = target
  }
  return {
    now: () => clock,
    timers,
    setTimer,
    clearTimer,
    advance,
  }
}

// 1. Delay schedule: 0.5s, 1.5s, 4s silent -> 8s, 16s, 30s, 30s capped
{
  const mid = { random: () => 0.5 }
  assert.deepEqual([...m.LOAD_RETRY_SILENT_DELAYS_MS], [500, 1500, 4000])
  assert.equal(m.LOAD_RETRY_MAX_MS, 30000)
  assert.equal(m.computeLoadRetryDelayMs(0, undefined, mid), 500)
  assert.equal(m.computeLoadRetryDelayMs(1, undefined, mid), 1500)
  assert.equal(m.computeLoadRetryDelayMs(2, undefined, mid), 4000)
  assert.equal(m.computeLoadRetryDelayMs(3, undefined, mid), 8000)
  assert.equal(m.computeLoadRetryDelayMs(4, undefined, mid), 16000)
  assert.equal(m.computeLoadRetryDelayMs(5, undefined, mid), 30000)
  assert.equal(m.computeLoadRetryDelayMs(10, undefined, mid), 30000)

  for (let a = 0; a <= 7; a++) {
    const lo = m.computeLoadRetryDelayMs(a, undefined, { random: () => 0 })
    const hi = m.computeLoadRetryDelayMs(a, undefined, { random: () => 1 })
    assert.ok(lo >= 1 && lo <= hi, `attempt ${a}: lo=${lo} hi=${hi}`)
    assert.ok(hi <= m.LOAD_RETRY_MAX_MS, `attempt ${a}: hi=${hi} must not exceed 30s cap`)
  }

  // 429 respects Retry-After (delta seconds & HTTP-date & extra.retry_after), falls back when 0/missing
  const now = Date.UTC(2026, 11, 15, 12, 0, 0)
  assert.equal(
    m.computeLoadRetryDelayMs(0, { status: 429, code: 'rate_limited', retryAfter: '3' }, { nowMs: now, random: () => 0.5 }),
    3000,
  )
  assert.equal(
    m.computeLoadRetryDelayMs(0, { status: 429, code: 'rate_limited', retryAfter: new Date(now + 7000).toUTCString() }, { nowMs: now, random: () => 0.5 }),
    7000,
  )
  assert.equal(
    m.computeLoadRetryDelayMs(0, { status: 429, code: 'rate_limited', extra: { retry_after: 9 } }, { nowMs: now, random: () => 0.5 }),
    9000,
  )
  assert.equal(
    m.computeLoadRetryDelayMs(1, { status: 429, code: 'rate_limited', retryAfter: '0' }, { nowMs: now, random: () => 0.5 }),
    1500,
    'Retry-After: 0 falls back to normal backoff',
  )
}

// 2. Initial load: 3 silent retries (0.5s, 1.5s, 4s), reveal on 4th failure, continue up to 30s, then recover
{
  const clk = makeClock()
  let hasData = false
  let hidden = false
  let reqs = 0
  let pending = null
  const errors = []
  const successes = []
  const ctl = m.createLoadRetryController({
    load: (signal) => {
      reqs++
      return new Promise((res, rej) => {
        pending = { res, rej, signal }
        signal.addEventListener('abort', () => rej({ status: 0, code: 'aborted' }), { once: true })
      })
    },
    hasData: () => hasData,
    isHidden: () => hidden,
    onSuccess: (d) => {
      hasData = true
      successes.push(d)
    },
    onError: (info) => {
      errors.push({ at: clk.now(), ...info })
    },
    now: clk.now,
    random: () => 0.5,
    setTimer: clk.setTimer,
    clearTimer: clk.clearTimer,
  })

  ctl.trigger()
  assert.equal(reqs, 1)
  // Triggers while in-flight coalesce
  ctl.trigger()
  ctl.retryNow()
  ctl.onVisibilityChange()
  ctl.onOnline()
  assert.equal(reqs, 1)

  // Fail #1 (503) -> silent, scheduled at +500ms
  pending.rej({ status: 503, code: 'restarting' })
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(errors.length, 0, 'failure #1 must remain silent')
  assert.equal(ctl.isAutoRetrying(), true)

  // Periodic background trigger must not cut short backoff
  ctl.trigger()
  assert.equal(reqs, 1, 'periodic trigger must not bypass initial backoff timer')

  // +500ms -> req #2 fails (502) -> still silent, scheduled at +1500ms
  await clk.advance(500)
  assert.equal(reqs, 2)
  pending.rej({ status: 502, code: 'internal' })
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(errors.length, 0, 'failure #2 must remain silent')

  // +1500ms -> req #3 fails (network) -> still silent, scheduled at +4000ms
  await clk.advance(1500)
  assert.equal(reqs, 3)
  pending.rej({ status: 0, code: 'network' })
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(errors.length, 0, 'failure #3 must remain silent')

  // +4000ms -> req #4 fails (504) -> NOW error reveals! Scheduled at +8000ms
  await clk.advance(4000)
  assert.equal(reqs, 4)
  pending.rej({ status: 504, code: 'internal' })
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(errors.length, 1, 'failure #4 must reveal error')
  assert.equal(errors[0].initial, true)
  assert.equal(errors[0].retrying, true)

  // +8000ms -> req #5 fails (503) -> scheduled at +16000ms
  await clk.advance(8000)
  assert.equal(reqs, 5)
  pending.rej({ status: 503, code: 'restarting' })
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(errors.length, 2)

  // +16000ms -> req #6 fails (503) -> scheduled at +30000ms (cap)
  await clk.advance(16000)
  assert.equal(reqs, 6)
  pending.rej({ status: 503, code: 'restarting' })
  await Promise.resolve()
  await Promise.resolve()

  // +29999ms -> not fired yet; +1ms -> req #7 fires and succeeds!
  await clk.advance(29999)
  assert.equal(reqs, 6)
  await clk.advance(1)
  assert.equal(reqs, 7)
  pending.res(['ok'])
  await Promise.resolve()
  await Promise.resolve()
  assert.deepEqual(successes, [['ok']])
  assert.equal(ctl.isAutoRetrying(), false)
  assert.equal(clk.timers.size, 0, 'no dangling timers after recovery')
}

// 3. Non-retryable errors (401/403/404/500) show immediately with zero auto-retries
for (const err of [
  { status: 401, code: 'unauthorized' },
  { status: 403, code: 'forbidden' },
  { status: 404, code: 'not_found' },
  { status: 500, code: 'internal' },
]) {
  const clk = makeClock()
  let reqs = 0
  const errors = []
  const ctl = m.createLoadRetryController({
    load: () => {
      reqs++
      return Promise.reject(err)
    },
    hasData: () => false,
    isHidden: () => false,
    onSuccess: () => {},
    onError: (info) => errors.push(info),
    now: clk.now,
    setTimer: clk.setTimer,
    clearTimer: clk.clearTimer,
  })
  ctl.trigger()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(reqs, 1)
  assert.equal(errors.length, 1, `status ${err.status} must show immediately`)
  assert.equal(errors[0].retrying, false, `status ${err.status} must not auto-retry`)
  await clk.advance(60000)
  assert.equal(reqs, 1, `status ${err.status} must never auto-retry`)
}

// 4. Hidden tab pauses retries; returning to visible immediately retries once
{
  const clk = makeClock()
  let hidden = false
  let reqs = 0
  let pending = null
  const ctl = m.createLoadRetryController({
    load: () => {
      reqs++
      return new Promise((res, rej) => {
        pending = { res, rej }
      })
    },
    hasData: () => false,
    isHidden: () => hidden,
    onSuccess: () => {},
    onError: () => {},
    now: clk.now,
    random: () => 0.5,
    setTimer: clk.setTimer,
    clearTimer: clk.clearTimer,
  })
  ctl.trigger()
  assert.equal(reqs, 1)
  pending.rej({ status: 503, code: 'restarting' })
  await Promise.resolve()
  await Promise.resolve()
  hidden = true
  ctl.onVisibilityChange()
  await clk.advance(60000)
  assert.equal(reqs, 1, 'hidden tab must pause retries')
  hidden = false
  ctl.onVisibilityChange()
  assert.equal(reqs, 2, 'returning to visible must immediately retry once')
}

// 5. Existing data: refresh failure reports initial=false without clearing data or retrying
{
  const clk = makeClock()
  let reqs = 0
  const errors = []
  const ctl = m.createLoadRetryController({
    load: () => {
      reqs++
      return Promise.reject({ status: 503, code: 'restarting' })
    },
    hasData: () => true,
    isHidden: () => false,
    onSuccess: () => {},
    onError: (info) => errors.push(info),
    now: clk.now,
    setTimer: clk.setTimer,
    clearTimer: clk.clearTimer,
  })
  ctl.trigger()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(errors.length, 1)
  assert.equal(errors[0].initial, false)
  assert.equal(errors[0].retrying, false)
  await clk.advance(60000)
  assert.equal(reqs, 1, 'refresh failure with existing data must not run initial retry loop')
}

// 6. Cancel (leave page) & authGen change (logout / account switch) stop retries & ignore late results
{
  const clk = makeClock()
  let gen = 1
  let reqs = 0
  let aborted = false
  let resolveLate = null
  let successes = 0
  const ctl = m.createLoadRetryController({
    load: (signal) => {
      reqs++
      return new Promise((res) => {
        resolveLate = res
        signal.addEventListener('abort', () => {
          aborted = true
        })
      })
    },
    hasData: () => false,
    isHidden: () => false,
    getAuthGen: () => gen,
    onSuccess: () => successes++,
    onError: () => {},
    now: clk.now,
    setTimer: clk.setTimer,
    clearTimer: clk.clearTimer,
  })
  ctl.trigger()
  assert.equal(reqs, 1)
  ctl.cancel()
  assert.equal(aborted, true, 'cancel must abort in-flight request')
  resolveLate(['late'])
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(successes, 0, 'late response after cancel must be ignored')

  // Auth change stops active retry
  let reqs2 = 0
  let successes2 = 0
  let resolveLate2 = null
  const ctl2 = m.createLoadRetryController({
    load: () => {
      reqs2++
      return new Promise((res) => {
        resolveLate2 = res
      })
    },
    hasData: () => false,
    isHidden: () => false,
    getAuthGen: () => gen,
    onSuccess: () => successes2++,
    onError: () => {},
    now: clk.now,
    setTimer: clk.setTimer,
    clearTimer: clk.clearTimer,
  })
  ctl2.trigger()
  assert.equal(reqs2, 1)
  gen = 2 // logout or account switch
  resolveLate2(['other-account'])
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(successes2, 0, 'response after authGen change must be dropped')
  ctl2.retryNow()
  assert.equal(reqs2, 1, 'controller must stay stopped after authGen change')
}

// 7. Promise.all sibling cancellation: when load() rejects, controller aborts its AbortSignal immediately
{
  const clk = makeClock()
  let siblingAborted = false
  const ctl = m.createLoadRetryController({
    load: (signal) => {
      const sibling = new Promise(() => {
        signal.addEventListener('abort', () => {
          siblingAborted = true
        })
      })
      const meta = Promise.reject({ status: 503, code: 'restarting' })
      return Promise.all([meta, sibling])
    },
    hasData: () => false,
    isHidden: () => false,
    onSuccess: () => {},
    onError: () => {},
    now: clk.now,
    random: () => 0.5,
    setTimer: clk.setTimer,
    clearTimer: clk.clearTimer,
  })
  ctl.trigger()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(siblingAborted, true, 'rejecting Promise.all branch must abort controller signal to cancel sibling request')
  ctl.cancel()
}

// 8. Exception thrown in onSuccess (e.g. parseCast corrupt data / malformed 200) is caught as non-retryable format error
{
  const clk = makeClock()
  let reqs = 0
  let settled = 0
  const errors = []
  const ctl = m.createLoadRetryController({
    load: () => {
      reqs++
      return Promise.resolve('not-valid-cast')
    },
    hasData: () => false,
    isHidden: () => false,
    onSuccess: () => {
      throw new SyntaxError('corrupt cast header')
    },
    onError: (info) => errors.push(info),
    onSettled: () => settled++,
    now: clk.now,
    setTimer: clk.setTimer,
    clearTimer: clk.clearTimer,
  })
  ctl.trigger()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(reqs, 1)
  assert.equal(errors.length, 1, 'exception inside onSuccess must be reported to onError')
  assert.equal(errors[0].retrying, false, 'format/parse error in onSuccess must not auto-retry')
  assert.equal(settled, 1, 'onSettled must still run when onSuccess throws')
  await clk.advance(60000)
  assert.equal(reqs, 1, 'format error must never trigger infinite retries')
}

// 9. Non-retryable 403/404 stops periodic trigger() polling until manual retryNow() or force
{
  const clk = makeClock()
  let reqs = 0
  let failMode = 403
  let hasData = false
  const ctl = m.createLoadRetryController({
    load: () => {
      reqs++
      if (failMode) return Promise.reject({ status: failMode, code: 'forbidden' })
      return Promise.resolve(['ok'])
    },
    hasData: () => hasData,
    isHidden: () => false,
    onSuccess: () => {
      hasData = true
    },
    onError: () => {},
    now: clk.now,
    setTimer: clk.setTimer,
    clearTimer: clk.clearTimer,
  })
  ctl.trigger()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(reqs, 1)
  assert.equal(typeof ctl.isFatalStopped, 'function', 'controller must expose isFatalStopped()')
  assert.equal(ctl.isFatalStopped(), true, '403 must mark controller fatalStopped')
  // Periodic poll / push hint / visibility change must NOT re-fire after 403
  ctl.trigger()
  ctl.onVisibilityChange()
  ctl.onOnline()
  assert.equal(reqs, 1, 'periodic trigger() must stay stopped after 403/404')
  // Manual user retry clears fatal stop and succeeds once recovered
  failMode = 0
  ctl.retryNow()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(reqs, 2, 'manual retryNow() must resume after 403/404')
  assert.equal(hasData, true)
  assert.equal(ctl.isFatalStopped(), false)
}

// 10. Queued refresh (queueIfInFlight: true) still runs once when the preceding in-flight attempt fails
{
  const clk = makeClock()
  let reqs = 0
  let pending = null
  const results = []
  const ctl = m.createLoadRetryController({
    load: () => {
      reqs++
      if (reqs === 1) {
        return new Promise((res, rej) => {
          pending = { res, rej }
        })
      }
      return Promise.resolve(['fresh-after-queue'])
    },
    hasData: () => true,
    isHidden: () => false,
    onSuccess: (d) => results.push(d),
    onError: () => {},
    now: clk.now,
    setTimer: clk.setTimer,
    clearTimer: clk.clearTimer,
  })
  ctl.trigger({ force: true, queueIfInFlight: true })
  assert.equal(reqs, 1)
  // User mutates state while refresh #1 is in flight
  ctl.trigger({ force: true, queueIfInFlight: true })
  // Refresh #1 fails -> queued refresh #2 must NOT be dropped!
  pending.rej({ status: 503, code: 'restarting' })
  await Promise.resolve()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(reqs, 2, 'queued follow-up refresh must still run when preceding attempt fails')
  assert.deepEqual(results, [['fresh-after-queue']])
}

// 11. External data arrival settles retry controller via markLoaded()
{
  const clk = makeClock()
  let aborted = false
  let reqs = 0
  const ctl = m.createLoadRetryController({
    load: (signal) => {
      reqs++
      return new Promise((_, rej) => {
        signal.addEventListener('abort', () => {
          aborted = true
          rej({ status: 0, code: 'aborted' })
        })
      })
    },
    hasData: () => false,
    isHidden: () => false,
    onSuccess: () => {},
    onError: () => {},
    now: clk.now,
    setTimer: clk.setTimer,
    clearTimer: clk.clearTimer,
  })
  ctl.trigger()
  assert.equal(reqs, 1)
  assert.equal(typeof ctl.markLoaded, 'function', 'controller must expose markLoaded()')
  ctl.markLoaded()
  assert.equal(aborted, true, 'markLoaded() must abort in-flight initial attempt')
  assert.equal(ctl.isAutoRetrying(), false)
  assert.equal(clk.timers.size, 0)
}

// 12. agents.ts: /api/exited-agents aborts & discards on auth change; WS session_state push respects backoff/hidden
{
  let fakeGen = 1
  const authListeners = new Set()
  const exitedCalls = []
  let resolveExited = null
  const fakeApi = (method, path, _body, opts = {}) => {
    if (path === '/api/exited-agents') {
      exitedCalls.push({ method, path, opts, aborted: false })
      const rec = exitedCalls[exitedCalls.length - 1]
      opts.signal?.addEventListener('abort', () => {
        rec.aborted = true
      })
      return new Promise((res) => {
        resolveExited = res
      })
    }
    return Promise.resolve([])
  }
  const fakeApiUrl = toDataUrl(`
    export const api = (...args) => globalThis.__testAgentsApi(...args);
    export const authGen = () => globalThis.__testAgentsGen();
    export const onAuthChange = (fn) => { globalThis.__testAgentsAuthListeners.add(fn); return () => globalThis.__testAgentsAuthListeners.delete(fn); };
    export class ApiError extends Error {
      constructor(status, code, message, extra, retryAfter) {
        super(message || code);
        this.status = status; this.code = code; this.extra = extra; this.retryAfter = retryAfter;
      }
    }
  `)
  globalThis.__testAgentsApi = fakeApi
  globalThis.__testAgentsGen = () => fakeGen
  globalThis.__testAgentsAuthListeners = authListeners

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
  const pushEventsLogicUrl = toDataUrl(transpile(readSrc('../src/terminal/pushEventsLogic.ts')))
  const agentsSrc = readSrc('../src/terminal/agents.ts')
    .replace("import { useEffect, useState } from 'react'", 'const useEffect = () => {}; const useState = (v) => [typeof v === "function" ? v() : v, () => {}]')
    .replace(/from\s+['"]\.\.\/api['"]/g, `from '${fakeApiUrl}'`)
    .replace(/from\s+['"]\.\.\/loadRetry['"]/g, `from '${loadRetryUrl}'`)
    .replace(/from\s+['"]\.\.\/bootRetry['"]/g, `from '${bootRetryUrl}'`)
    .replace("import { getPrefs, usePrefs } from '../prefs'", 'const getPrefs = () => ({ notifySubagents: "needs" }); const usePrefs = getPrefs')
    .replace(
      "import { isPushConnected, isPushHostCovered, onPushAgents, onPushStateChange, watchPushHosts } from './pushEvents'",
      'const isPushConnected = () => false; const isPushHostCovered = () => false; const onPushAgents = () => () => {}; const onPushStateChange = () => () => {}; const watchPushHosts = () => () => {}',
    )
    .replace(/from\s+['"]\.\/pushEventsLogic['"]/, `from '${pushEventsLogicUrl}'`)
    .replace(/from\s+['"]\.\/sessionName['"]/, `from '${sessionNameUrl}'`)
    .replace(/from\s+['"]\.\/sideState['"]/, `from '${sideStateUrl}'`)
    .replace(/from\s+['"]\.\/tmuxRow['"]/, `from '${tmuxRowUrl}'`)
  const agentsMod = await import(toDataUrl(transpile(agentsSrc)))

  agentsMod.setExitedAgentsEnabled(true)
  agentsMod.refreshExitedAgents()
  assert.equal(exitedCalls.length, 1, 'refreshExitedAgents must issue /api/exited-agents')
  assert.ok(exitedCalls[0].opts.signal instanceof AbortSignal, '/api/exited-agents must bind an AbortSignal')
  assert.equal(exitedCalls[0].opts.noEarlyRetry, true, '/api/exited-agents must set noEarlyRetry: true')

  // Simulate account switch while /api/exited-agents is in flight
  fakeGen = 2
  for (const fn of authListeners) fn()
  agentsMod.forgetSessions()
  assert.equal(exitedCalls[0].aborted, true, 'auth change must abort in-flight /api/exited-agents request')
  // Even if the old response resolves anyway, it must be discarded and not poison the new account
  resolveExited({
    enabled: true,
    agents: [
      {
        host_id: 99,
        host_name: 'old-account-host',
        backend: 'tmux',
        session_id: 'old-sess',
        agent: { pane_id: '%9', agent: 'claude', status: 'done', title: 'secret', cwd: '/tmp', exited: true, instance_id: 'old-inst' },
      },
    ],
  })
  await Promise.resolve()
  await Promise.resolve()
  const listed = agentsMod.listAgents([])
  assert.equal(listed.rows.length, 0, 'late /api/exited-agents response after account switch must be discarded')

  // applySessionStatePush must NOT directly call readSessionsNow() (which bypasses Retry-After & hidden tab)
  const rawAgentsSrc = readSrc('../src/terminal/agents.ts')
  const pushFnStart = rawAgentsSrc.indexOf('export function applySessionStatePush')
  const pushFnEnd = rawAgentsSrc.indexOf('type Expect =', pushFnStart)
  const pushFnBody = rawAgentsSrc.slice(pushFnStart, pushFnEnd)
  assert.ok(!pushFnBody.includes('readSessionsNow('), 'applySessionStatePush must route through push coalescer, not readSessionsNow()')
}

// 13. HostEdit key merge helper preserves locally generated/imported keys and selected credentialId
{
  const hostsLogicSrc = readSrc('../src/pages/hostsLogic.ts')
  const hostsLogicUrl = toDataUrl(
    transpile(
      hostsLogicSrc
        .replace(/import\s+\{[^}]*\}\s+from\s+['"]\.\.\/api['"]/, 'const isActiveSessionState = (s) => s === "running" || s === "reconnecting";')
        .replace(/import\s+\{[^}]*\}\s+from\s+['"]\.\.\/terminal\/agents['"]/, 'const sessionAgents = () => null;')
        .replace(/import\s+\{[^}]*\}\s+from\s+['"]\.\.\/terminal\/tmuxRow['"]/, 'const usefulSessionTitle = () => "";')
        .replace(/import\s+\{[^}]*\}\s+from\s+['"]\.\.\/storage['"]/, 'const local = { get: () => null, set: () => {}, remove: () => {} };'),
    ),
  )
  const hl = await import(hostsLogicUrl)
  assert.equal(typeof hl.mergeHostKeys, 'function', 'hostsLogic.ts must export mergeHostKeys')
  const k1 = { id: 1, name: 'server-key-1', kind: 'private_key', public_key: 'ssh-ed25519 A', fingerprint: 'SHA256:1', created_at: 10 }
  const k2 = { id: 2, name: 'local-generated', kind: 'private_key', public_key: 'ssh-ed25519 B', fingerprint: 'SHA256:2', created_at: 20 }
  const k3 = { id: 3, name: 'selected-imported', kind: 'private_key', public_key: 'ssh-ed25519 C', fingerprint: 'SHA256:3', created_at: 30 }
  const merged = hl.mergeHostKeys([k1], [k2, k3], [k2], 3)
  assert.deepEqual(
    merged.map((k) => k.id),
    [1, 2, 3],
    'late server key list must preserve locally generated keys and currently selected credentialId',
  )
  // Server copy wins when same id is present (no duplicates)
  const k2Updated = { ...k2, name: 'server-renamed-2' }
  const merged2 = hl.mergeHostKeys([k1, k2Updated], [k2], [k2], 2)
  assert.deepEqual(
    merged2.map((k) => `${k.id}:${k.name}`),
    ['1:server-key-1', '2:server-renamed-2'],
    'mergeHostKeys must deduplicate by id with server entry winning',
  )
}

// 14. Static contract checks across wired pages: noEarlyRetry, /cast timeout, Recordings stale list preservation
{
  const hostsSrc = readSrc('../src/pages/Hosts.tsx')
  const keysSrc = readSrc('../src/pages/Keys.tsx')
  const hostEditSrc = readSrc('../src/pages/HostEdit.tsx')
  const recsSrc = readSrc('../src/pages/Recordings.tsx')
  const agentsChatSrc = readSrc('../src/pages/AgentsChat.tsx')
  const agentsSrc = readSrc('../src/terminal/agents.ts')

  for (const [name, src, count] of [
    ['Hosts.tsx', hostsSrc, 3],
    ['Keys.tsx', keysSrc, 2],
    ['HostEdit.tsx', hostEditSrc, 4],
    ['Recordings.tsx', recsSrc, 2],
    ['AgentsChat.tsx', agentsChatSrc, 1],
    ['agents.ts', agentsSrc, 3],
  ]) {
    const matches = src.match(/noEarlyRetry:\s*true/g) ?? []
    assert.ok(matches.length >= count, `${name} must set noEarlyRetry: true on all loadRetry GETs (found ${matches.length}, want >= ${count})`)
  }
  assert.ok(recsSrc.includes('CAST_TIMEOUT_MS'), 'Recordings.tsx must enforce a timeout on /cast fetch')
  assert.ok(recsSrc.includes("t('rec.refreshFailed')"), 'Recordings.tsx must display stale notice when refresh fails with existing list')
  assert.ok(!recsSrc.includes('{!failed && flat.length > 0'), 'Recordings.tsx desktop table must stay visible when refresh fails with existing list')
  assert.ok(hostEditSrc.includes('mergeHostKeys('), 'HostEdit.tsx must merge late /api/credentials response with locally added keys')
}

console.log('load-retry unit tests: all passed')
