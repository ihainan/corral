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

console.log('load-retry unit tests: all passed')
