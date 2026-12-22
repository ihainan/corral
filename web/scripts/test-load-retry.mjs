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

// 3. Initial load: 401/403/404 stop immediately with zero auto-retries; 500 shows immediately and auto-retries every 30s (with jitter)
for (const err of [
  { status: 401, code: 'unauthorized' },
  { status: 403, code: 'forbidden' },
  { status: 404, code: 'not_found' },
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
  assert.equal(ctl.isFatalStopped(), true, `status ${err.status} must mark controller fatalStopped`)
  ctl.trigger()
  ctl.onVisibilityChange()
  ctl.onOnline()
  await clk.advance(120000)
  assert.equal(reqs, 1, `status ${err.status} must never send another automatic request`)
}
for (const err of [{ status: 500, code: 'internal' }]) {
  const clk = makeClock()
  let reqs = 0
  let shouldFail = true
  let hasData = false
  const errors = []
  const ctl = m.createLoadRetryController({
    load: () => {
      reqs++
      if (shouldFail) return Promise.reject(err)
      return Promise.resolve(['recovered'])
    },
    hasData: () => hasData,
    isHidden: () => false,
    onSuccess: () => {
      hasData = true
    },
    onError: (info) => errors.push(info),
    now: clk.now,
    random: () => 0.5,
    setTimer: clk.setTimer,
    clearTimer: clk.clearTimer,
  })
  ctl.trigger()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(reqs, 1)
  assert.equal(errors.length, 1, `status ${err.status} must show error immediately`)
  assert.equal(errors[0].initial, true)
  assert.equal(errors[0].retrying, true, `status ${err.status} must keep slow 30s auto-retry`)
  assert.equal(ctl.isFatalStopped(), false, `status ${err.status} must NOT set fatalStopped`)
  // Must wait 30s (not high-frequency 0.5s/1.5s/4s)
  await clk.advance(29999)
  assert.equal(reqs, 1, `status ${err.status} must not retry before 30s`)
  shouldFail = false
  await clk.advance(1)
  assert.equal(reqs, 2, `status ${err.status} must auto-retry at 30s`)
  assert.equal(hasData, true, `status ${err.status} must recover automatically at 30s`)
  assert.equal(ctl.isAutoRetrying(), false)
  assert.equal(clk.timers.size, 0)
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

// 5. Existing data: selfRetry=false reports initial=false without controller retries; selfRetry=true (default) auto-retries in 30s, pauses when hidden, and stops once recovered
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
    selfRetry: false,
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
  assert.equal(reqs, 1, 'selfRetry: false must not schedule controller retries when data exists')
}
{
  const clk = makeClock()
  let reqs = 0
  let hidden = false
  let shouldFail = true
  let recovered = 0
  const errors = []
  const ctl = m.createLoadRetryController({
    load: () => {
      reqs++
      if (shouldFail) return Promise.reject({ status: 500, code: 'internal' })
      return Promise.resolve(['fresh'])
    },
    hasData: () => true,
    isHidden: () => hidden,
    onSuccess: () => recovered++,
    onError: (info) => errors.push(info),
    now: clk.now,
    setTimer: clk.setTimer,
    clearTimer: clk.clearTimer,
  })
  ctl.trigger()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(reqs, 1)
  assert.equal(errors.length, 1)
  assert.equal(errors[0].initial, false)
  assert.equal(errors[0].retrying, true, 'default selfRetry: true must auto-retry existing-data refresh failure')
  // Pauses while hidden
  hidden = true
  ctl.onVisibilityChange()
  await clk.advance(60000)
  assert.equal(reqs, 1, 'selfRetry must pause while tab is hidden')
  // Returning to visible retries immediately; if still failing, schedules 30s self-retry
  hidden = false
  ctl.onVisibilityChange()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(reqs, 2, 'returning to visible must immediately retry failed existing-data refresh')
  await clk.advance(29999)
  assert.equal(reqs, 2, 'selfRetry must wait 30s before next automatic retry')
  shouldFail = false
  await clk.advance(1)
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(reqs, 3, 'selfRetry must fire at 30s and recover')
  assert.equal(recovered, 1)
  // Stops scheduling retries once recovered
  await clk.advance(120000)
  assert.equal(reqs, 3, 'selfRetry must stop after recovery')
  assert.equal(clk.timers.size, 0)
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

// 8. Exception thrown in onSuccess (e.g. corrupt cast / malformed 200) shows immediately and slow-retries every 30s until valid
{
  const clk = makeClock()
  let reqs = 0
  let settled = 0
  let hasData = false
  let corrupt = true
  const errors = []
  const ctl = m.createLoadRetryController({
    load: () => {
      reqs++
      return Promise.resolve(corrupt ? 'not-valid-cast' : 'valid-cast')
    },
    hasData: () => hasData,
    isHidden: () => false,
    onSuccess: (payload) => {
      if (payload === 'not-valid-cast') throw new SyntaxError('corrupt cast header')
      hasData = true
    },
    onError: (info) => errors.push(info),
    onSettled: () => settled++,
    now: clk.now,
    random: () => 0.5,
    setTimer: clk.setTimer,
    clearTimer: clk.clearTimer,
  })
  ctl.trigger()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(reqs, 1)
  assert.equal(errors.length, 1, 'exception inside onSuccess must be reported to onError immediately')
  assert.equal(errors[0].retrying, true, 'format/parse error in onSuccess must schedule slow 30s retry')
  assert.equal(ctl.isFatalStopped(), false, 'format/parse error must not permanently fatal-stop')
  assert.equal(settled, 1, 'onSettled must still run when onSuccess throws')
  await clk.advance(29999)
  assert.equal(reqs, 1, 'format error must wait 30s before retrying (no rapid retries)')
  corrupt = false
  await clk.advance(1)
  assert.equal(reqs, 2, 'format error must retry at 30s and recover')
  assert.equal(hasData, true)
  ctl.cancel()
}

// 9. Only 401 marks fatalStopped and stops auto-triggers; 500/403/404 recover on visibility, online, 30s timer, or manual retryNow()
{
  const clk = makeClock()
  let reqs = 0
  let failMode = 401
  let hasData = false
  const ctl = m.createLoadRetryController({
    load: () => {
      reqs++
      if (failMode) return Promise.reject({ status: failMode, code: failMode === 401 ? 'unauthorized' : 'forbidden' })
      return Promise.resolve(['ok'])
    },
    hasData: () => hasData,
    isHidden: () => false,
    onSuccess: () => {
      hasData = true
    },
    onError: () => {},
    now: clk.now,
    random: () => 0.5,
    setTimer: clk.setTimer,
    clearTimer: clk.clearTimer,
  })
  ctl.trigger()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(reqs, 1)
  assert.equal(typeof ctl.isFatalStopped, 'function', 'controller must expose isFatalStopped()')
  assert.equal(ctl.isFatalStopped(), true, '401 must mark controller fatalStopped')
  // Periodic poll / push hint / visibility / online must NOT re-fire after 401
  ctl.trigger()
  ctl.onVisibilityChange()
  ctl.onOnline()
  await clk.advance(120000)
  assert.equal(reqs, 1, 'auto triggers must stay stopped after 401')
  // Manual user retryNow() always fires immediately
  failMode = 500
  ctl.retryNow()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(reqs, 2, 'manual retryNow() must fire immediately')
  assert.equal(ctl.isFatalStopped(), false, '500 must NOT mark controller fatalStopped')
  assert.equal(ctl.isAutoRetrying(), true, 'failed manual retry re-enters autoRetrying')
  // Starting a manual retryNow() while autoRetrying=true must clear autoRetrying immediately while in flight
  let resolveManual = null
  const ctlManual = m.createLoadRetryController({
    load: () => (resolveManual === null ? Promise.reject({ status: 500, code: 'internal' }) : new Promise((r) => (resolveManual = r))),
    hasData: () => false,
    isHidden: () => false,
    onSuccess: () => {},
    onError: () => {},
    now: clk.now,
    random: () => 0.5,
    setTimer: clk.setTimer,
    clearTimer: clk.clearTimer,
  })
  ctlManual.trigger()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(ctlManual.isAutoRetrying(), true)
  resolveManual = () => {}
  ctlManual.retryNow()
  assert.equal(ctlManual.isAutoRetrying(), false, 'retryNow() must clear autoRetrying when issuing manual request')
  ctlManual.cancel()
  // Returning to visible or online immediately retries after 500
  failMode = 0
  ctl.onOnline()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(reqs, 3, 'onOnline() must immediately retry after initial 500')
  assert.equal(hasData, true)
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
  assert.ok(!agentsSrc.includes('fatalPoll'), 'agents.ts must remove fatalPoll completely')
  assert.ok(!hostsSrc.includes('sessFatalRef') && !hostsSrc.includes('sharedFatalRef'), 'Hosts.tsx must remove sessFatalRef and sharedFatalRef completely')
}

// 15. Real agents.ts hooks (useRunningSessions & useWaitingCount): 500 & non-array recovery after 30s, push storm cap, manual retry, 401 stop
{
  const clk = makeClock()
  const origSetTimeout = globalThis.setTimeout
  const origClearTimeout = globalThis.clearTimeout
  const origDateNow = Date.now
  const origDoc = globalThis.document
  const origWin = globalThis.window
  const docListeners = new Map()
  const winListeners = new Map()
  const pushAgentListeners = new Set()
  const authListeners = new Set()
  let fakeGen = 1
  let apiHandler = async () => []
  const makeSession = (id, status = 'blocked') => ({
    id,
    host_id: 1,
    host_name: 'box',
    state: 'running',
    persistence: 'herdr',
    herdr_session: id,
    meta: {
      t: 'herdr',
      session: id,
      workspaces: [{ id: 'w1', label: 'w1', agents: [{ pane_id: 'p-' + id, agent: 'claude', status, title: id, cwd: '/w', round: 1 }] }],
    },
  })

  globalThis.setTimeout = clk.setTimer
  globalThis.clearTimeout = clk.clearTimer
  Date.now = clk.now
  globalThis.document = {
    hidden: false,
    visibilityState: 'visible',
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
  }

  try {
    const fakeReactUrl = toDataUrl(`
      const hooks = [];
      let idx = 0;
      let cleanups = [];
      let pendingEffects = [];
      export function __beginRender() { idx = 0; pendingEffects = []; }
      export function __flushEffects() {
        for (const fn of pendingEffects) {
          const c = fn();
          if (typeof c === 'function') cleanups.push(c);
        }
        pendingEffects = [];
      }
      export function __unmount() {
        for (const c of cleanups) c();
        cleanups = [];
        hooks.length = 0;
      }
      export function __getStates() { return hooks.slice(); }
      export function useState(init) {
        const i = idx++;
        if (!(i in hooks)) hooks[i] = typeof init === 'function' ? init() : init;
        const set = (next) => {
          hooks[i] = typeof next === 'function' ? next(hooks[i]) : next;
        };
        return [hooks[i], set];
      }
      export function useEffect(fn) {
        pendingEffects.push(fn);
      }
    `)
    const fakeApiUrl = toDataUrl(`
      export const api = (...args) => globalThis.__testR4Api(...args);
      export const authGen = () => globalThis.__testR4Gen();
      export const onAuthChange = (fn) => { globalThis.__testR4Auth.add(fn); return () => globalThis.__testR4Auth.delete(fn); };
      export class ApiError extends Error {
        constructor(status, code, message, extra, retryAfter) {
          super(message || code);
          this.status = status; this.code = code; this.extra = extra; this.retryAfter = retryAfter;
        }
      }
    `)
    globalThis.__testR4Api = (method, path, body, opts) => apiHandler(method, path, body, opts)
    globalThis.__testR4Gen = () => fakeGen
    globalThis.__testR4Auth = authListeners
    globalThis.__testR4PushAgents = pushAgentListeners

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
    const pushEventsStubUrl = toDataUrl(`
      export const isPushConnected = () => false;
      export const isPushHostCovered = () => false;
      export const onPushAgents = (fn) => { globalThis.__testR4PushAgents.add(fn); return () => globalThis.__testR4PushAgents.delete(fn); };
      export const onPushStateChange = () => () => {};
      export const watchPushHosts = () => () => {};
    `)
    const agentsSrc = readSrc('../src/terminal/agents.ts')
      .replace("import { useEffect, useState } from 'react'", `import { useEffect, useState } from '${fakeReactUrl}'`)
      .replace(/from\s+['"]\.\.\/api['"]/g, `from '${fakeApiUrl}'`)
      .replace(/from\s+['"]\.\.\/loadRetry['"]/g, `from '${loadRetryUrl}'`)
      .replace(/from\s+['"]\.\.\/bootRetry['"]/g, `from '${bootRetryUrl}'`)
      .replace("import { getPrefs, usePrefs } from '../prefs'", 'const getPrefs = () => ({ notifySubagents: "needs" }); const usePrefs = getPrefs')
      .replace(/from\s+['"]\.\/pushEvents['"]/, `from '${pushEventsStubUrl}'`)
      .replace(/from\s+['"]\.\/pushEventsLogic['"]/, `from '${pushEventsLogicUrl}'`)
      .replace(/from\s+['"]\.\/sessionName['"]/, `from '${sessionNameUrl}'`)
      .replace(/from\s+['"]\.\/sideState['"]/, `from '${sideStateUrl}'`)
      .replace(/from\s+['"]\.\/tmuxRow['"]/, `from '${tmuxRowUrl}'`)
    const reactMod = await import(fakeReactUrl)
    const agentsMod = await import(toDataUrl(transpile(agentsSrc)))
    const flushMicro = async () => {
      for (let i = 0; i < 6; i++) await Promise.resolve()
    }

    // 15a. useRunningSessions: existing data -> 500 -> waits 30s -> recovers & back to 3s; non-array 200 -> waits 30s -> recovers; push storm capped; manual retry immediate; 401 stops
    {
      let sessReqs = 0
      let mode = 'ok1'
      apiHandler = async (_m, path) => {
        if (path === '/api/hosts') return [{ id: 1 }]
        if (path === '/api/sessions') {
          sessReqs++
          if (mode === 'ok1') return [makeSession('s1', 'blocked')]
          if (mode === '500') throw { status: 500, code: 'internal' }
          if (mode === 'bad_body') return { not: 'an-array' }
          if (mode === '401') throw { status: 401, code: 'unauthorized' }
          return [makeSession('s1', 'blocked'), makeSession('s2', 'blocked')]
        }
        return []
      }
      agentsMod.forgetSessions()
      reactMod.__beginRender()
      agentsMod.useRunningSessions(true, 3000)
      reactMod.__flushEffects()
      await flushMicro()
      assert.equal(sessReqs, 1)
      assert.equal(reactMod.__getStates()[0].length, 1, 'initial sessions loaded')
      assert.equal(reactMod.__getStates()[1], false, 'initial failed=false')

      // Trigger 500 on next 3s periodic poll
      mode = '500'
      await clk.advance(3000)
      await flushMicro()
      assert.equal(sessReqs, 2)
      assert.equal(reactMod.__getStates()[1], true, '500 marks stale/failed=true')
      assert.equal(reactMod.__getStates()[0].length, 1, 'existing sessions preserved on 500')

      // Must NOT poll at 3s..29.999s (30s floor after 500)
      await clk.advance(29999)
      await flushMicro()
      assert.equal(sessReqs, 2, 'must wait 30s after 500 before next periodic poll')

      // At 30s -> recovers!
      mode = 'ok2'
      await clk.advance(1)
      await flushMicro()
      assert.equal(sessReqs, 3, 'must poll again at 30s after 500')
      assert.equal(reactMod.__getStates()[1], false, 'stale banner clears after recovery')
      assert.equal(reactMod.__getStates()[0].length, 2, 'updated sessions applied after recovery')

      // After recovery, back to original 3s interval
      await clk.advance(3000)
      await flushMicro()
      assert.equal(sessReqs, 4, 'interval must return to 3s after recovery')

      // Non-array 200 payload -> marks failed, waits 30s, then recovers
      mode = 'bad_body'
      await clk.advance(3000)
      await flushMicro()
      assert.equal(sessReqs, 5)
      assert.equal(reactMod.__getStates()[1], true, 'non-array payload marks failed=true')
      await clk.advance(29999)
      await flushMicro()
      assert.equal(sessReqs, 5, 'non-array payload must enforce 30s floor')
      mode = 'ok1'
      await clk.advance(1)
      await flushMicro()
      assert.equal(sessReqs, 6, 'non-array payload must recover at 30s')
      assert.equal(reactMod.__getStates()[1], false, 'failed clears after non-array recovery')

      // Push storm (10/sec for 60s) during continuous 500s -> request count bounded by 30s floor
      mode = '500'
      await clk.advance(3000)
      await flushMicro()
      const beforeStorm = sessReqs
      for (let i = 0; i < 600; i++) {
        for (const fn of pushAgentListeners) fn(1)
        await clk.advance(100)
        await flushMicro()
      }
      const stormReqs = sessReqs - beforeStorm
      assert.ok(stormReqs >= 1 && stormReqs <= 3, `60s push storm during 500s must be bounded by 30s floor, got ${stormReqs} reqs`)

      // Manual retry (readSessionsNow) fires immediately even during 30s backoff!
      const beforeManual = sessReqs
      mode = 'ok2'
      agentsMod.readSessionsNow()
      await flushMicro()
      assert.equal(sessReqs, beforeManual + 1, 'manual retry must fire immediately during 500 backoff')
      assert.equal(reactMod.__getStates()[1], false, 'manual retry clears failed state')

      // 401 stops all automatic requests (timers + push + visibility + online)
      mode = '401'
      await clk.advance(3000)
      await flushMicro()
      const at401 = sessReqs
      for (const fn of pushAgentListeners) fn(1)
      for (const fn of docListeners.get('visibilitychange') ?? []) fn()
      for (const fn of winListeners.get('online') ?? []) fn()
      await clk.advance(120000)
      await flushMicro()
      assert.equal(sessReqs, at401, '401 must stop all automatic requests in useRunningSessions')

      reactMod.__unmount()
    }

    // 15b. useWaitingCount: existing data -> 500 -> recovers at 30s (count updated, stale cleared); non-array 200 -> recovers; 401 -> stops
    {
      let sessReqs = 0
      let mode = 'one'
      apiHandler = async (_m, path) => {
        if (path === '/api/hosts') return [{ id: 1 }]
        if (path === '/api/sessions') {
          sessReqs++
          if (mode === 'one') return [makeSession('s1', 'blocked')]
          if (mode === 'two') return [makeSession('s1', 'blocked'), makeSession('s2', 'blocked')]
          if (mode === '500') throw { status: 500, code: 'internal' }
          if (mode === 'bad_body') return { invalid: true }
          if (mode === '401') throw { status: 401, code: 'unauthorized' }
        }
        return []
      }
      agentsMod.forgetSessions()
      reactMod.__beginRender()
      agentsMod.useWaitingCount(true)
      reactMod.__flushEffects()
      await flushMicro()
      assert.equal(sessReqs, 1)
      assert.deepEqual(reactMod.__getStates()[0], { n: 1, working: 0, stale: false })

      // 500 on 15s poll -> stale=true, waits 30s, then recovers with n=2, stale=false
      mode = '500'
      await clk.advance(15000)
      await flushMicro()
      assert.equal(sessReqs, 2)
      assert.deepEqual(reactMod.__getStates()[0], { n: 1, working: 0, stale: true })
      await clk.advance(29999)
      await flushMicro()
      assert.equal(sessReqs, 2, 'useWaitingCount must enforce 30s floor after 500')
      mode = 'two'
      await clk.advance(1)
      await flushMicro()
      assert.equal(sessReqs, 3)
      assert.deepEqual(reactMod.__getStates()[0], { n: 2, working: 0, stale: false }, 'useWaitingCount must recover and update count after 500')

      // Non-array 200 body -> stale=true, waits 30s, then recovers with n=1
      mode = 'bad_body'
      await clk.advance(15000)
      await flushMicro()
      assert.equal(sessReqs, 4)
      assert.deepEqual(reactMod.__getStates()[0], { n: 2, working: 0, stale: true })
      await clk.advance(29999)
      await flushMicro()
      assert.equal(sessReqs, 4)
      mode = 'one'
      await clk.advance(1)
      await flushMicro()
      assert.equal(sessReqs, 5)
      assert.deepEqual(reactMod.__getStates()[0], { n: 1, working: 0, stale: false }, 'useWaitingCount must recover after non-array payload')

      // 401 stops all automatic requests in useWaitingCount
      mode = '401'
      await clk.advance(15000)
      await flushMicro()
      const at401 = sessReqs
      for (const fn of pushAgentListeners) fn(1)
      for (const fn of docListeners.get('visibilitychange') ?? []) fn()
      for (const fn of winListeners.get('online') ?? []) fn()
      await clk.advance(120000)
      await flushMicro()
      assert.equal(sessReqs, at401, '401 must stop all automatic requests in useWaitingCount')

      reactMod.__unmount()
    }

    // 15c. useWaitingCount: the first load keeps failing, another view loads the list -> its own polling starts
    {
      let sessReqs = 0
      let mode = '503'
      apiHandler = async (_m, path) => {
        if (path === '/api/hosts') return [{ id: 1 }]
        if (path === '/api/sessions') {
          sessReqs++
          if (mode === '503') throw { status: 503, code: 'unavailable' }
          return [makeSession('s1', 'blocked'), makeSession('s2', 'blocked')]
        }
        return []
      }
      agentsMod.forgetSessions()
      reactMod.__beginRender()
      agentsMod.useWaitingCount(true)
      reactMod.__flushEffects()
      await flushMicro()
      assert.equal(sessReqs, 1)
      agentsMod.noteSessions([makeSession('s1', 'blocked')])
      mode = 'ok'
      await clk.advance(14999)
      await flushMicro()
      assert.equal(sessReqs, 1, 'the initial retry is settled once another view loaded the list')
      await clk.advance(1)
      await flushMicro()
      assert.equal(sessReqs, 2, 'polling must start after another view loaded the list')
      assert.equal(reactMod.__getStates()[0].n, 2)
      reactMod.__unmount()
    }

    // 15d. useRunningSessions: a list told by another view does not cancel the read a click asked for
    {
      let sessReqs = 0
      let answer = null
      let aborted = false
      apiHandler = (_m, path, _b, opts) => {
        if (path === '/api/hosts') return Promise.resolve([{ id: 1 }])
        if (path !== '/api/sessions') return Promise.resolve([])
        sessReqs++
        if (sessReqs === 1) return Promise.resolve([makeSession('s1', 'blocked')])
        opts.signal.addEventListener('abort', () => (aborted = true))
        return new Promise((r) => (answer = r))
      }
      agentsMod.forgetSessions()
      reactMod.__beginRender()
      agentsMod.useRunningSessions(true, 3000)
      reactMod.__flushEffects()
      await flushMicro()
      const otherReq = agentsMod.beginSessionsFetch()
      agentsMod.readSessionsNow()
      assert.equal(sessReqs, 2)
      agentsMod.noteSessions([makeSession('s1', 'blocked')], 0, { reqId: otherReq, fetchedAt: clk.now(), instance: null })
      assert.equal(aborted, false, 'the read under way must not be cancelled')
      answer([makeSession('s1', 'blocked'), makeSession('s2', 'blocked')])
      await flushMicro()
      assert.equal(reactMod.__getStates()[0].length, 2, 'the answer to the click must be shown')
      reactMod.__unmount()
    }

    // 15e. Round 5 #2: initial 500 -> manual retryNow() in flight -> another view calls noteSessions -> manual request MUST NOT be aborted
    {
      let sessReqs = 0
      let answerManual = null
      let manualAborted = false
      apiHandler = (_m, path, _b, opts) => {
        if (path === '/api/hosts') return Promise.resolve([{ id: 1 }])
        if (path !== '/api/sessions') return Promise.resolve([])
        sessReqs++
        if (sessReqs === 1) return Promise.reject({ status: 500, code: 'internal' })
        opts.signal.addEventListener('abort', () => (manualAborted = true))
        return new Promise((r) => (answerManual = r))
      }
      agentsMod.forgetSessions()
      reactMod.__beginRender()
      agentsMod.useRunningSessions(true, 3000)
      reactMod.__flushEffects()
      await flushMicro()
      assert.equal(sessReqs, 1)
      assert.equal(reactMod.__getStates()[1], true, 'initial 500 shows error')
      const otherReq = agentsMod.beginSessionsFetch()
      agentsMod.readSessionsNow()
      assert.equal(sessReqs, 2, 'manual retry fires immediately')
      agentsMod.noteSessions([makeSession('s-old', 'blocked')], 1_700_000_000_100_000, { reqId: otherReq, fetchedAt: clk.now(), instance: null })
      assert.equal(manualAborted, false, 'manual retry after initial failure must NOT be cancelled by another view')
      answerManual([makeSession('s1', 'blocked'), makeSession('s2', 'blocked')])
      await flushMicro()
      assert.equal(reactMod.__getStates()[0].length, 2, 'manual retry result must be applied')
      assert.equal(reactMod.__getStates()[1], false)
      reactMod.__unmount()
    }

    // 15f. Start-counter ordering: earlier-started response discarded after newer-started applied, clock jump accepted, stale failure does not mark newer list stale, forgetSessions resets
    {
      agentsMod.forgetSessions()
      const t300 = 1_700_000_000_300_000
      const t200 = 1_700_000_000_200_000
      const tJump = t300 - 61_000_000
      const rOld = agentsMod.beginSessionsFetch()
      const rNew = agentsMod.beginSessionsFetch()
      assert.equal(agentsMod.noteSessions([makeSession('s-new', 'blocked')], t300, { reqId: rNew, fetchedAt: clk.now(), instance: null }), true)
      assert.equal(agentsMod.noteSessions([makeSession('s-old', 'blocked')], t200, { reqId: rOld, fetchedAt: clk.now(), instance: null }), false, 'earlier-started list must be discarded')
      assert.equal(agentsMod.listAgents(agentsMod.knownSession('s-new') ? [agentsMod.knownSession('s-new')] : []).rows.length, 1)
      assert.equal(agentsMod.knownSession('s-old'), null, 'discarded older list must not overwrite newer list')

      // Gateway clock moved back > 60s -> newer-started request accepted normally
      const rJump = agentsMod.beginSessionsFetch()
      assert.equal(agentsMod.noteSessions([makeSession('s-jump', 'blocked')], tJump, { reqId: rJump, fetchedAt: clk.now(), instance: null }), true, 'newer-started request accepted regardless of clock jump')
      assert.equal(agentsMod.knownSession('s-jump')?.id, 's-jump')

      // Stale failure after another view updated the list must NOT mark list stale
      let sessReqs = 0
      let rejectPollA = null
      apiHandler = (_m, path) => {
        if (path === '/api/hosts') return Promise.resolve([{ id: 1 }])
        if (path !== '/api/sessions') return Promise.resolve([])
        sessReqs++
        if (sessReqs === 1) return Promise.resolve([makeSession('s1', 'blocked')])
        return new Promise((_r, rej) => (rejectPollA = rej))
      }
      agentsMod.forgetSessions()
      reactMod.__beginRender()
      agentsMod.useRunningSessions(true, 3000)
      reactMod.__flushEffects()
      await flushMicro()
      await clk.advance(3000)
      assert.equal(sessReqs, 2, 'poll A in flight')
      // Another view succeeds with newer list while poll A is still in flight
      const rExt = agentsMod.beginSessionsFetch()
      agentsMod.noteSessions([makeSession('s1', 'blocked'), makeSession('s2', 'blocked')], t300, { reqId: rExt, fetchedAt: clk.now(), instance: null })
      // Poll A then fails -> must NOT mark the freshly updated list as stale
      rejectPollA({ status: 500, code: 'internal' })
      await flushMicro()
      assert.equal(reactMod.__getStates()[1], false, 'stale poll failure must NOT mark newer list as failed/stale')
      reactMod.__unmount()

      // forgetSessions clears lastAppliedReqId so sign-out/switch starts clean
      agentsMod.forgetSessions()
      const rAfter = agentsMod.beginSessionsFetch()
      assert.equal(agentsMod.noteSessions([makeSession('s-after-reset', 'blocked')], t200, { reqId: rAfter, fetchedAt: clk.now(), instance: null }), true)
    }

    // 15g. Round 5 #4: /api/exited-agents backs off for 30s after failure and recovers on success
    {
      let exitedReqs = 0
      let exitedFail = true
      apiHandler = async (_m, path) => {
        if (path === '/api/exited-agents') {
          exitedReqs++
          if (exitedFail) throw { status: 500, code: 'internal' }
          return { enabled: true, agents: [] }
        }
        return []
      }
      agentsMod.forgetSessions()
      agentsMod.setExitedAgentsEnabled(true)
      // First call fails with 500 -> enters 30s backoff
      agentsMod.refreshExitedAgents()
      await flushMicro()
      assert.equal(exitedReqs, 1)
      // 10s push storm (10/sec = 100 calls) -> ZERO additional requests during 30s backoff
      for (let i = 0; i < 100; i++) {
        await clk.advance(100)
        agentsMod.refreshExitedAgents()
        await flushMicro()
      }
      assert.equal(exitedReqs, 1, '/api/exited-agents must stay backed off for 30s after failure')
      await clk.advance(19999) // total 29.999s
      agentsMod.refreshExitedAgents()
      await flushMicro()
      assert.equal(exitedReqs, 1, '/api/exited-agents must not retry before 30s')
      // At 30s -> retries and succeeds -> backoff clears
      exitedFail = false
      await clk.advance(1)
      agentsMod.refreshExitedAgents()
      await flushMicro()
      assert.equal(exitedReqs, 2, '/api/exited-agents must retry at 30s')
      // Immediate follow-up works once recovered
      agentsMod.refreshExitedAgents()
      await flushMicro()
      assert.equal(exitedReqs, 3, '/api/exited-agents must resume normally after recovery')
      agentsMod.setExitedAgentsEnabled(false)
    }
  } finally {
    globalThis.setTimeout = origSetTimeout
    globalThis.clearTimeout = origClearTimeout
    Date.now = origDateNow
    globalThis.document = origDoc
    globalThis.window = origWin
  }
}

// 16. Hosts page sessions & shared 10s periodic polling + push storm + manual retry + 401 via createLoadRetryController
{
  const clk = makeClock()
  let sessLoaded = false
  let sharedLoaded = false
  let sessFailed = false
  let sharedFailed = false
  let sessCount = 0
  let sharedCount = 0
  let sessReqs = 0
  let sharedReqs = 0
  let sessMode = 'ok1'
  let sharedMode = 'ok1'

  const sessionsCtl = m.createLoadRetryController({
    load: () => {
      sessReqs++
      if (sessMode === '500') return Promise.reject({ status: 500, code: 'internal' })
      if (sessMode === '401') return Promise.reject({ status: 401, code: 'unauthorized' })
      if (sessMode === 'bad_body') return Promise.resolve({ bad: true })
      return Promise.resolve(sessMode === 'ok1' ? ['s1'] : ['s1', 's2'])
    },
    hasData: () => sessLoaded,
    isHidden: () => false,
    selfRetry: false,
    onSuccess: (x) => {
      if (!Array.isArray(x)) throw new Error('invalid sessions payload')
      sessLoaded = true
      sessFailed = false
      sessCount = x.length
    },
    onError: () => {
      sessFailed = true
    },
    now: clk.now,
    random: () => 0.5,
    setTimer: clk.setTimer,
    clearTimer: clk.clearTimer,
  })
  const sharedCtl = m.createLoadRetryController({
    load: () => {
      sharedReqs++
      if (sharedMode === '500') return Promise.reject({ status: 500, code: 'internal' })
      if (sharedMode === '401') return Promise.reject({ status: 401, code: 'unauthorized' })
      if (sharedMode === 'bad_body') return Promise.resolve('corrupt')
      return Promise.resolve(sharedMode === 'ok1' ? ['sh1'] : ['sh1', 'sh2'])
    },
    hasData: () => sharedLoaded,
    isHidden: () => false,
    selfRetry: false,
    onSuccess: (x) => {
      if (!Array.isArray(x)) throw new Error('invalid shared payload')
      sharedLoaded = true
      sharedFailed = false
      sharedCount = x.length
    },
    onError: () => {
      sharedFailed = true
    },
    now: clk.now,
    random: () => 0.5,
    setTimer: clk.setTimer,
    clearTimer: clk.clearTimer,
  })
  const tick10s = async () => {
    await clk.advance(10000)
    sessionsCtl.trigger({ source: 'poll' })
    sharedCtl.trigger({ source: 'poll' })
    for (let i = 0; i < 4; i++) await Promise.resolve()
  }

  // Initial load succeeds
  sessionsCtl.trigger()
  sharedCtl.trigger()
  for (let i = 0; i < 4; i++) await Promise.resolve()
  assert.equal(sessCount, 1)
  assert.equal(sharedCount, 1)

  // One 500 on sessions + one non-array body on shared -> both mark failed, skip +10s/+20s ticks, recover at +30s
  sessMode = '500'
  sharedMode = 'bad_body'
  await tick10s()
  assert.equal(sessFailed, true)
  assert.equal(sharedFailed, true)
  assert.equal(sessReqs, 2)
  assert.equal(sharedReqs, 2)

  await tick10s() // +10s: skipped
  assert.equal(sessReqs, 2, 'sessions poll must respect 30s floor after 500')
  assert.equal(sharedReqs, 2, 'shared poll must respect 30s floor after non-array payload')
  await tick10s() // +20s: skipped
  assert.equal(sessReqs, 2)
  assert.equal(sharedReqs, 2)

  sessMode = 'ok2'
  sharedMode = 'ok2'
  await tick10s() // +30s: recovers!
  assert.equal(sessReqs, 3, 'sessions must recover at +30s')
  assert.equal(sharedReqs, 3, 'shared must recover at +30s')
  assert.equal(sessFailed, false)
  assert.equal(sharedFailed, false)
  assert.equal(sessCount, 2)
  assert.equal(sharedCount, 2)

  // Back to 10s interval after recovery
  await tick10s()
  assert.equal(sessReqs, 4, 'sessions returns to 10s interval after recovery')
  assert.equal(sharedReqs, 4, 'shared returns to 10s interval after recovery')

  // Push storm (10/sec for 60s) during continuous 500s -> capped by 30s floor
  sessMode = '500'
  await tick10s()
  const beforeStorm = sessReqs
  for (let i = 0; i < 600; i++) {
    await clk.advance(100)
    sessionsCtl.trigger({ source: 'push', queueIfInFlight: true })
    await Promise.resolve()
    await Promise.resolve()
  }
  const stormReqs = sessReqs - beforeStorm
  assert.ok(stormReqs >= 1 && stormReqs <= 3, `Hosts sessions push storm must be capped by 30s floor, got ${stormReqs}`)

  // Manual Retry fires immediately during 500 backoff
  const beforeRetry = sessReqs
  sessMode = 'ok1'
  sessionsCtl.retryNow()
  for (let i = 0; i < 4; i++) await Promise.resolve()
  assert.equal(sessReqs, beforeRetry + 1, 'Hosts manual retryNow must fire immediately')
  assert.equal(sessFailed, false)

  // 401 stops automatic polls/pushes/resumes
  sessMode = '401'
  await tick10s()
  const at401 = sessReqs
  sessionsCtl.trigger({ source: 'push', queueIfInFlight: true })
  sessionsCtl.trigger({ source: 'resume' })
  for (let i = 0; i < 4; i++) await tick10s()
  assert.equal(sessReqs, at401, '401 must stop automatic requests for Hosts sessions')

  sessionsCtl.cancel()
  sharedCtl.cancel()
}

// 17. Round 5 static contracts: selfRetry flags, X-Corral-Now propagation, Terminal mobile switcher & Recordings loadMore guards
{
  const hostsSrc = readSrc('../src/pages/Hosts.tsx')
  const agentsSrc = readSrc('../src/terminal/agents.ts')
  const recsSrc = readSrc('../src/pages/Recordings.tsx')
  const termSrc = readSrc('../src/pages/Terminal.tsx')
  const tabsSrc = readSrc('../src/pages/TerminalTabs.tsx')

  // Item 1: caller-polled controllers & one-shot player reload disable selfRetry
  assert.ok((hostsSrc.match(/selfRetry:\s*false/g) ?? []).length === 2, 'Hosts.tsx must set selfRetry: false on sessionsCtl and sharedCtl only')
  assert.ok((agentsSrc.match(/selfRetry:\s*false/g) ?? []).length === 1, 'agents.ts must set selfRetry: false on the shared sessions poller')
  assert.ok((recsSrc.match(/selfRetry:\s*false/g) ?? []).length === 1, 'Recordings.tsx must set selfRetry: false on RecordingPlayer only')

  // Item 3: Hosts.tsx, agents.ts (shared poller used by TerminalTabs), and Terminal.tsx pass readAt(r) to noteSessions
  assert.ok(hostsSrc.includes('readAt(') && hostsSrc.includes('noteSessions(x,'), 'Hosts.tsx must pass X-Corral-Now at to noteSessions')
  assert.ok(agentsSrc.includes('noteSessions(l, readAtGw') && agentsSrc.includes('noteSessions(null, 0, reqSeq'), 'agents.ts shared poller must pass at and reqSeq to noteSessions')
  assert.ok(tabsSrc.includes('useSessionsFeed(') && tabsSrc.includes('markRead(next, snap.readAtGw)'), 'TerminalTabs.tsx must consume shared useSessionsFeed and propagate readAtGw')
  assert.ok((termSrc.match(/noteSessions\([^,]+,\s*[a-zA-Z_$][\w$]*,\s*\{\s*reqId,\s*fetchedAt,\s*instance/g) ?? []).length >= 2, 'Terminal.tsx loadInfo & loadSessions must pass X-Corral-Now at, reqId, fetchedAt, and instance to noteSessions')

  // Item 5: Terminal.tsx mobile session switcher guards against stale responses and unmount (static + behavioral on real source)
  const loadSessStart = termSrc.indexOf('const sessionsMenuSeq = useRef(0)')
  const loadSessEnd = termSrc.indexOf('// A phone\'s way between sessions', loadSessStart)
  assert.ok(loadSessStart > 0 && loadSessEnd > loadSessStart, 'Terminal.tsx must define sessionsMenuSeq + loadSessions')
  const loadSessCode = transpile(termSrc.slice(loadSessStart, loadSessEnd))
  {
    let unmountFn = null
    let sessionsState = 'init'
    let failedState = false
    let notedCalls = 0
    const pendingReqs = []
    const run = new Function(
      'useRef',
      'useEffect',
      'setSessionsFailed',
      'setSessions',
      'authGen',
      'beginSessionsFetch',
      'api',
      'readAt',
      'noteSessions',
      'isActiveSessionState',
      `${loadSessCode}\nreturn { loadSessions }`,
    )
    let fakeReqId = 0
    const { loadSessions } = run(
      (v) => ({ current: v }),
      (fn) => {
        unmountFn = fn()
      },
      (v) => (failedState = v),
      (v) => (sessionsState = v),
      () => 1,
      () => ++fakeReqId,
      (_m, _p, _b, opts) => {
        const rec = { aborted: false, res: null, rej: null, opts }
        opts.signal.addEventListener('abort', () => (rec.aborted = true))
        pendingReqs.push(rec)
        return new Promise((res, rej) => {
          rec.res = res
          rec.rej = rej
        })
      },
      () => 1_700_000_000_500_000,
      () => {
        notedCalls++
        return true
      },
      (st) => st === 'running',
    )
    // Open menu -> Req A stalls -> reopen -> Req B succeeds -> Req A fails/resolves late -> must NOT overwrite or set failed
    loadSessions()
    assert.equal(pendingReqs.length, 1)
    loadSessions()
    assert.equal(pendingReqs.length, 2)
    assert.equal(pendingReqs[0].aborted, true, 'reopening mobile switcher must abort prior request A')
    pendingReqs[1].res([{ id: 's-new', state: 'running', created_at: 10 }])
    await Promise.resolve()
    await Promise.resolve()
    assert.deepEqual(
      sessionsState.map((x) => x.id),
      ['s-new'],
    )
    assert.equal(failedState, false)
    assert.equal(notedCalls, 1)
    // Req A fails late (even if network layer resolved/rejected after abort) -> must NOT flip sessionsFailed or overwrite
    pendingReqs[0].rej(new Error('late 500'))
    await Promise.resolve()
    await Promise.resolve()
    assert.equal(failedState, false, 'stale request A failure must not overwrite succeeded menu with error')
    assert.deepEqual(
      sessionsState.map((x) => x.id),
      ['s-new'],
    )
    // Open Req C -> leave Terminal page (unmount) -> Req C resolves/fails -> must NOT touch state or noteSessions
    loadSessions()
    assert.equal(pendingReqs.length, 3)
    unmountFn()
    assert.equal(pendingReqs[2].aborted, true, 'unmounting Terminal must abort in-flight switcher request')
    sessionsState = 'after-unmount'
    failedState = false
    notedCalls = 0
    pendingReqs[2].res([{ id: 's-late', state: 'running', created_at: 20 }])
    await Promise.resolve()
    await Promise.resolve()
    assert.equal(sessionsState, 'after-unmount', 'late switcher response after unmount must not write state')
    assert.equal(notedCalls, 0, 'late switcher response after unmount must not call noteSessions')
  }

  // Item 6: Recordings.tsx loadMore aborts and suppresses state/toast updates after unmount (static + behavioral on real source)
  const loadMoreStart = recsSrc.indexOf('const loadMore = async () =>')
  const loadMoreEnd = recsSrc.indexOf('const filtered = !sameFilter', loadMoreStart)
  assert.ok(loadMoreStart > 0 && loadMoreEnd > loadMoreStart, 'Recordings.tsx must define loadMore')
  assert.ok(recsSrc.slice(recsSrc.indexOf('return () => {'), loadMoreStart).includes('seq.current++') && recsSrc.includes('loadMoreCtl.current?.abort()'), 'Recordings.tsx must bump seq and abort loadMoreCtl on unmount')
  const loadMoreCode = transpile(recsSrc.slice(loadMoreStart, loadMoreEnd))
  {
    const seqRef = { current: 1 }
    const loadMoreCtlRef = { current: null }
    let listWrites = 0
    let moreWrites = 0
    let loadingWrites = []
    let toasts = 0
    let pending = null
    const run = new Function(
      'list',
      'loadingMore',
      'refreshing',
      'seq',
      'authGen',
      'loadMoreCtl',
      'setLoadingMore',
      'query',
      'filter',
      'api',
      'setList',
      'setMore',
      'PAGE',
      'toast',
      'errorText',
      `${loadMoreCode}\nreturn { loadMore }`,
    )
    const { loadMore } = run(
      { recordings: [{ id: 'r1', started_at: 100 }] },
      false,
      false,
      seqRef,
      () => 1,
      loadMoreCtlRef,
      (v) => loadingWrites.push(v),
      () => new URLSearchParams(),
      {},
      (_m, _p, _b, opts) => {
        pending = { aborted: false, rej: null }
        opts.signal.addEventListener('abort', () => (pending.aborted = true))
        return new Promise((_res, rej) => {
          pending.rej = rej
        })
      },
      () => listWrites++,
      () => moreWrites++,
      100,
      () => toasts++,
      (e) => String(e),
    )
    const p = loadMore()
    assert.equal(loadingWrites.length, 1)
    // Simulate leaving Recordings page (same cleanup as useEffect return)
    seqRef.current++
    loadMoreCtlRef.current?.abort()
    assert.equal(pending.aborted, true, 'leaving Recordings page must abort in-flight loadMore')
    pending.rej(new Error('500'))
    await p
    assert.equal(listWrites, 0, 'loadMore after unmount must not write list')
    assert.equal(moreWrites, 0, 'loadMore after unmount must not write more')
    assert.equal(loadingWrites.length, 1, 'loadMore after unmount must not write loadingMore')
    assert.equal(toasts, 0, 'loadMore error after unmount must not show toast')
  }
}

// 18. corraldApi.ts first-load retry: shared dedup across StatusBar + Section,
//     external publish stops retries, unavailable (404/403/null) makes 1 req,
//     tab hide/show pauses/resumes, unmount/host-switch aborts, auth change stops.
{
  const clk = makeClock()
  const origSetTimeout = globalThis.setTimeout
  const origClearTimeout = globalThis.clearTimeout
  const origDoc = globalThis.document
  const origWin = globalThis.window
  const origMathRandom = Math.random
  const origDateNow = Date.now

  const docListeners = new Map()
  const winListeners = new Map()
  const authListeners = new Set()
  let fakeHidden = false
  let fakeGen = 1
  let apiHandler = async () => null

  globalThis.setTimeout = (fn, ms) => clk.setTimer(fn, ms)
  globalThis.clearTimeout = (id) => clk.clearTimer(id)
  Math.random = () => 0.5
  Date.now = () => 1_700_000_000_000 + clk.now()
  globalThis.document = {
    get hidden() {
      return fakeHidden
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
    dispatchEvent() {},
  }

  try {
    const fakeApiUrl = toDataUrl(`
      export const api = (...args) => globalThis.__testCorraldApi(...args);
      export const authGen = () => globalThis.__testCorraldGen();
      export const onAuthChange = (fn) => { globalThis.__testCorraldAuth.add(fn); return () => globalThis.__testCorraldAuth.delete(fn); };
      export class ApiError extends Error {
        constructor(status, code, message, extra, retryAfter) {
          super(message || code);
          this.status = status; this.code = code; this.extra = extra; this.retryAfter = retryAfter;
        }
      }
    `)
    globalThis.__testCorraldApi = (method, path, body, opts) => apiHandler(method, path, body, opts)
    globalThis.__testCorraldGen = () => fakeGen
    globalThis.__testCorraldAuth = authListeners

    const fakeApiMod = await import(fakeApiUrl)
    const corraldApiSrc = readSrc('../src/corraldApi.ts')
      .replace(/from\s+['"]\.\/api['"]/g, `from '${fakeApiUrl}'`)
      .replace(/from\s+['"]\.\/loadRetry['"]/g, `from '${loadRetryUrl}'`)
    const corraldMod = await import(toDataUrl(transpile(corraldApiSrc)))
    const flushMicro = async () => {
      for (let i = 0; i < 6; i++) await Promise.resolve()
    }

    // 18a. Both components mounted for same host share one retry series (no doubled requests)
    {
      corraldMod.forgetCorraldCache()
      let reqs = 0
      const receivedA = []
      const receivedB = []
      apiHandler = async (_m, path, _b, opts) => {
        assert.equal(path, '/api/hosts/10/corrald')
        assert.equal(opts.noEarlyRetry, true)
        assert.equal(opts.timeoutMs, 15000)
        reqs++
        if (reqs <= 2) throw new fakeApiMod.ApiError(503, 'unavailable', 'restarting')
        return { state: 'updating', version: '0.2.0', installed: true }
      }
      const unsubA = corraldMod.subscribeHostCorrald(10, (s) => receivedA.push(s))
      const relA = corraldMod.acquireHostCorraldFirstLoad(10)
      const unsubB = corraldMod.subscribeHostCorrald(10, (s) => receivedB.push(s))
      const relB = corraldMod.acquireHostCorraldFirstLoad(10, { refreshIfCached: true })
      await flushMicro()
      assert.equal(reqs, 1, 'two mounted components for host 10 must share the initial request')
      await clk.advance(500)
      await flushMicro()
      assert.equal(reqs, 2, 'retry #1 must not be doubled across two components')
      await clk.advance(1500)
      await flushMicro()
      assert.equal(reqs, 3, 'retry #2 succeeds and delivers to both subscribers')
      assert.equal(receivedA.length, 1)
      assert.equal(receivedA[0]?.state, 'updating')
      assert.equal(receivedB.length, 1)
      assert.equal(receivedB[0]?.state, 'updating')
      await clk.advance(60000)
      await flushMicro()
      assert.equal(reqs, 3, 'no further retries after answer received')
      unsubA()
      unsubB()
      relA()
      relB()
    }

    // 18b. External publishHostCorrald while retrying stops retry schedule immediately
    {
      corraldMod.forgetCorraldCache()
      let reqs = 0
      const received = []
      apiHandler = async () => {
        reqs++
        throw new fakeApiMod.ApiError(503, 'unavailable', 'restarting')
      }
      const unsub = corraldMod.subscribeHostCorrald(11, (s) => received.push(s))
      const rel = corraldMod.acquireHostCorraldFirstLoad(11)
      await flushMicro()
      assert.equal(reqs, 1)
      corraldMod.publishHostCorrald(11, { state: 'running', version: '0.3.0', installed: true }, false)
      await clk.advance(60000)
      await flushMicro()
      assert.equal(reqs, 1, 'external publish must stop pending retries')
      assert.equal(received.length, 1)
      assert.equal(received[0]?.state, 'running')
      unsub()
      rel()
    }

    // 18c. Unavailable (404 / 403 / null) makes exactly 1 request and never retries
    for (const [hostId, mode] of [
      [12, '404'],
      [13, '403'],
      [14, 'null'],
    ]) {
      corraldMod.forgetCorraldCache()
      let reqs = 0
      const seen = []
      apiHandler = async () => {
        reqs++
        if (mode === '404') throw new fakeApiMod.ApiError(404, 'not_found', 'not found')
        if (mode === '403') throw new fakeApiMod.ApiError(403, 'forbidden', 'forbidden')
        return null
      }
      const unsub = corraldMod.subscribeHostCorrald(hostId, (s, unavail) => seen.push({ s, unavail }))
      const rel = corraldMod.acquireHostCorraldFirstLoad(hostId)
      await flushMicro()
      await clk.advance(60000)
      await flushMicro()
      assert.equal(reqs, 1, `mode=${mode} must make exactly 1 request`)
      assert.deepEqual(seen, [{ s: null, unavail: true }])
      // The status bar takes that answer; the host page, opened later, asks once more and never repeats it
      const rel2 = corraldMod.acquireHostCorraldFirstLoad(hostId)
      await flushMicro()
      assert.equal(reqs, 1, `mode=${mode} cached unavailable must not trigger second request`)
      rel()
      rel2()
      const rel3 = corraldMod.acquireHostCorraldFirstLoad(hostId, { refreshIfCached: true })
      await flushMicro()
      await clk.advance(60000)
      await flushMicro()
      assert.equal(reqs, 2, `mode=${mode} the host page must ask again exactly once`)
      unsub()
      rel3()
    }

    // 18d. Tab hidden pauses retries; visible resumes immediately
    {
      corraldMod.forgetCorraldCache()
      let reqs = 0
      apiHandler = async () => {
        reqs++
        if (reqs === 1) throw new fakeApiMod.ApiError(503, 'unavailable', 'restarting')
        return { state: 'running', version: '0.3.0', installed: true }
      }
      const rel = corraldMod.acquireHostCorraldFirstLoad(15)
      await flushMicro()
      assert.equal(reqs, 1)
      fakeHidden = true
      for (const fn of docListeners.get('visibilitychange') ?? []) fn()
      await clk.advance(60000)
      await flushMicro()
      assert.equal(reqs, 1, 'hidden tab must pause corrald retries')
      fakeHidden = false
      for (const fn of docListeners.get('visibilitychange') ?? []) fn()
      await flushMicro()
      assert.equal(reqs, 2, 'returning to visible tab must retry immediately')
      rel()
    }

    // 18e. Release (unmount / host change) aborts in-flight request; auth change stops retries and cleans up listeners
    {
      corraldMod.forgetCorraldCache()
      let aborted = false
      apiHandler = (_m, _p, _b, opts) =>
        new Promise(() => {
          opts.signal.addEventListener('abort', () => {
            aborted = true
          })
        })
      const rel = corraldMod.acquireHostCorraldFirstLoad(16)
      await flushMicro()
      rel()
      assert.equal(aborted, true, 'releasing first-load must abort in-flight corrald request')

      // Auth change stops pending retry and cleans up DOM/auth listeners
      let reqs = 0
      apiHandler = async () => {
        reqs++
        throw new fakeApiMod.ApiError(503, 'unavailable', 'restarting')
      }
      const rel2 = corraldMod.acquireHostCorraldFirstLoad(17)
      await flushMicro()
      assert.equal(reqs, 1)
      fakeGen++
      for (const fn of [...authListeners]) fn()
      await clk.advance(60000)
      await flushMicro()
      assert.equal(reqs, 1, 'auth change must stop corrald first-load retries')
      assert.equal(authListeners.size, 0, 'auth change must clean up auth listener without leaking')
      assert.equal(docListeners.get('visibilitychange')?.size ?? 0, 0, 'auth change must clean up visibilitychange listener')
      rel2()
    }

    // 18f. An answer older than the cache, while another component of the same host is still mounted: ask again
    {
      corraldMod.forgetCorraldCache()
      let reqs = 0
      apiHandler = async () => {
        reqs++
        return { state: 'running', version: '0.2.0', installed: true }
      }
      const rel = corraldMod.acquireHostCorraldFirstLoad(18)
      await flushMicro()
      await clk.advance(31_000)
      assert.equal(corraldMod.readCachedCorrald(18), undefined, 'the cached answer has expired')
      const got = []
      const unsub = corraldMod.subscribeHostCorrald(18, (s) => got.push(s))
      const rel2 = corraldMod.acquireHostCorraldFirstLoad(18)
      await flushMicro()
      assert.equal(reqs, 2, 'the one mounting now must ask again')
      assert.equal(got[0]?.state, 'running')
      unsub()
      rel()
      rel2()
    }
  } finally {
    globalThis.setTimeout = origSetTimeout
    globalThis.clearTimeout = origClearTimeout
    globalThis.document = origDoc
    globalThis.window = origWin
    Math.random = origMathRandom
    Date.now = origDateNow
    delete globalThis.__testCorraldApi
    delete globalThis.__testCorraldGen
    delete globalThis.__testCorraldAuth
  }
}

// 19. resumeIfNeeded() via visibilitychange / online must honor 429 Retry-After (pollUntil)
//     for both hasData()===true (refreshRetrying) and hasData()===false (autoRetrying),
//     re-arming the timer for the remaining window and firing only at the 60s mark.
for (const startWithData of [true, false]) {
  const clk = makeClock()
  let hidden = false
  let hasData = startWithData
  let reqs = 0
  let mode = '429'
  const ctl = m.createLoadRetryController({
    load: () => {
      reqs++
      if (mode === '429') return Promise.reject({ status: 429, code: 'rate_limited', retryAfter: '60' })
      return Promise.resolve(['recovered'])
    },
    hasData: () => hasData,
    isHidden: () => hidden,
    onSuccess: () => {
      hasData = true
    },
    onError: () => {},
    now: clk.now,
    random: () => 0.5,
    setTimer: clk.setTimer,
    clearTimer: clk.clearTimer,
  })

  // Trigger request that fails with 429 Retry-After: 60
  ctl.trigger()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(reqs, 1, `hasData=${startWithData}: initial attempt must run once`)

  // Advance +1s: hide tab (clears timer) then return visible, and fire online -> must NOT send early request
  await clk.advance(1000)
  hidden = true
  ctl.onVisibilityChange()
  assert.equal(clk.timers.size, 0, `hasData=${startWithData}: hiding tab must clear retry timer`)
  hidden = false
  ctl.onVisibilityChange()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(reqs, 1, `hasData=${startWithData}: visibilitychange during 429 Retry-After must not fire early`)
  assert.equal(clk.timers.size, 1, `hasData=${startWithData}: visibilitychange must re-arm remaining Retry-After timer`)

  // Trigger online at +2s -> still must NOT send early request, timer stays armed for remaining 58s
  await clk.advance(1000)
  ctl.onOnline()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(reqs, 1, `hasData=${startWithData}: onOnline during 429 Retry-After must not fire early`)
  assert.equal(clk.timers.size, 1, `hasData=${startWithData}: onOnline must keep remaining Retry-After timer armed`)

  // Advance to 59.999s total (57.999s more) -> still must NOT fire
  await clk.advance(57_999)
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(reqs, 1, `hasData=${startWithData}: must not fire before 60s Retry-After expires`)

  // At exactly 60s -> timer fires and succeeds
  mode = 'ok'
  await clk.advance(1)
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(reqs, 2, `hasData=${startWithData}: re-armed timer must fire at 60s Retry-After boundary`)
  assert.equal(hasData, true)
  ctl.cancel()
}

console.log('load-retry unit tests: all passed')
