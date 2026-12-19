import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const convoPath = fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url))
const convoSrc = readFileSync(convoPath, 'utf8')

// Old quotaPolling.ts module should be removed (simplified into Conversation.tsx).
assert.equal(
  existsSync(fileURLToPath(new URL('../src/terminal/quotaPolling.ts', import.meta.url))),
  false,
  'quotaPolling.ts should be removed',
)

const convoFile = ts.createSourceFile('Conversation.tsx', convoSrc, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)
const passiveFn = convoFile.statements.find(
  (s) => ts.isFunctionDeclaration(s) && s.name?.text === 'attachPassiveQuota',
)
assert.ok(passiveFn, 'expected attachPassiveQuota in Conversation.tsx')

const QUOTA_BAR_EVERY = 5 * 60_000
const { outputText } = ts.transpileModule(
  `const QUOTA_BAR_EVERY = ${QUOTA_BAR_EVERY};\n${passiveFn.getText(convoFile)}`,
  { compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 } },
)
const { attachPassiveQuota } = await import(
  `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
)

function makeHarness({ hidden = false, nowMs = 1_000_000 } = {}) {
  let nowVal = nowMs
  let isHidden = hidden
  const visListeners = new Set()
  let cached = undefined
  let fetchCount = 0
  const seenEvents = []

  const origSetInterval = globalThis.setInterval
  const origSetTimeout = globalThis.setTimeout
  let timerStarted = 0

  const withTimerGuard = (fn) => {
    globalThis.setInterval = (...args) => {
      timerStarted++
      return origSetInterval(...args)
    }
    globalThis.setTimeout = (...args) => {
      timerStarted++
      return origSetTimeout(...args)
    }
    try {
      return fn()
    } finally {
      globalThis.setInterval = origSetInterval
      globalThis.setTimeout = origSetTimeout
    }
  }

  const run = ({ active, failFetch = false }) =>
    withTimerGuard(() =>
      attachPassiveQuota({
        active,
        readCached: () => cached,
        onSeen: (v) => seenEvents.push(v),
        fetchQuota: async () => {
          fetchCount++
          cached = failFetch
            ? { at: nowVal, q: 'failed' }
            : { at: nowVal, q: { known: true, n: fetchCount } }
          return cached
        },
        isHidden: () => isHidden,
        addVisibilityListener: (fn) => {
          visListeners.add(fn)
          return () => visListeners.delete(fn)
        },
        now: () => nowVal,
      }),
    )

  return {
    run,
    visListeners,
    seenEvents,
    get fetchCount() { return fetchCount },
    get timerStarted() { return timerStarted },
    setCached(v) { cached = v },
    advance(ms) { nowVal += ms },
    setHidden(v) {
      isHidden = v
      withTimerGuard(() => {
        for (const fn of visListeners) fn()
      })
    },
  }
}

// 1. Inactive (background conversation or closed SessionCard): does nothing, starts no timers.
{
  const h = makeHarness()
  const stop = h.run({ active: false })
  assert.equal(h.fetchCount, 0)
  assert.equal(h.visListeners.size, 0)
  assert.equal(h.timerStarted, 0)
  stop()
}

// 2. Active while document.hidden === true: does not fetch until becoming visible, no timers.
{
  const h = makeHarness({ hidden: true })
  const stop = h.run({ active: true })
  assert.equal(h.fetchCount, 0)
  assert.equal(h.visListeners.size, 1)
  assert.equal(h.timerStarted, 0)

  // Becoming visible with empty cache reads once.
  h.setHidden(false)
  await Promise.resolve()
  assert.equal(h.fetchCount, 1)
  assert.equal(h.seenEvents.length, 1)
  assert.equal(h.timerStarted, 0, 'passive quota must never start any timer')

  // Repeated hide/show at 61s intervals (< 5 min) reuses cache without fetching.
  for (let i = 0; i < 4; i++) {
    h.setHidden(true)
    h.advance(61_000)
    h.setHidden(false)
    await Promise.resolve()
  }
  assert.equal(h.fetchCount, 1, '61s repeated visibility toggles within 5 min must not re-fetch')
  assert.equal(h.timerStarted, 0)

  // Once >= 5 min have elapsed since the cached timestamp, becoming visible reads once.
  h.setHidden(true)
  h.advance(60_000) // total elapsed = 4 * 61s + 60s = 304s >= 300s
  h.setHidden(false)
  await Promise.resolve()
  assert.equal(h.fetchCount, 2)
  assert.equal(h.timerStarted, 0)

  stop()
  assert.equal(h.visListeners.size, 0)
}

// 3. Failed cache entries also count toward the 5-minute window (no retry storm on repeated toggles).
{
  const h = makeHarness({ nowMs: 2_000_000 })
  const stop = h.run({ active: true, failFetch: true })
  await Promise.resolve()
  assert.equal(h.fetchCount, 1)

  // Switching away and back 61s later sees failed cache < 5 min: does NOT retry.
  stop()
  h.advance(61_000)
  const stop2 = h.run({ active: true, failFetch: true })
  await Promise.resolve()
  assert.equal(h.fetchCount, 1, 'failed cache within QUOTA_BAR_EVERY must not retry')
  assert.equal(h.seenEvents.at(-1)?.q, 'failed')

  // Hiding and showing again at 4 min total still does not retry.
  h.setHidden(true)
  h.advance(180_000)
  h.setHidden(false)
  await Promise.resolve()
  assert.equal(h.fetchCount, 1)

  // After 5 full minutes, retries once.
  h.setHidden(true)
  h.advance(60_000) // total = 301s >= 300s
  h.setHidden(false)
  await Promise.resolve()
  assert.equal(h.fetchCount, 2)
  assert.equal(h.timerStarted, 0)
  stop2()
}

// 4. Context popover QuotaPart keeps original 680649a polling behavior, while Dock & SessionCard use passive mode
// and QuotaChip reads Antigravity cached-only so keeping an agy pane open never runs `agy -p`.
assert.match(
  convoSrc,
  /function QuotaPart\(\{ sid, session, agent \}: \{ sid: string; session: string; agent\?: 'agy' \}\) \{[\s\S]*?useRedraw\(30000\)[\s\S]*?const timer = setInterval\(\(\) => look\(false\), QUOTA_EVERY\)/,
  'context popover QuotaPart must preserve original 1-min polling while open and support agy',
)
assert.match(
  convoSrc,
  /askQuota\(of\.sid, of\.session, key, of\.agent, of\.agent === 'agy'\)/,
  'QuotaChip must pass cachedOnly=true for agy so idle open panes never trigger agy -p',
)
assert.match(
  convoSrc,
  /t\('quota\.updatedAt', \{ at: relTime\(shown\.updated_at!\) \}\)/,
  'QuotaSeenView must show data timestamp for Antigravity quota',
)
assert.match(
  convoSrc,
  /readFailed && shown && <p className="convo-runs-note">\{t\('quota\.failedKept'/,
  'QuotaSeenView must show failedKept prompt when serving cached quota after read failure',
)
assert.match(
  convoSrc,
  /<QuotaSection quota=\{quotaOf\} where=\{quotaWhere\} passive active=\{active && !!card\} \/>/,
  'SessionCard must use passive QuotaSection',
)
assert.match(
  convoSrc,
  /<QuotaSection quota=\{quotaOf\} where=\{quotaWhere\} passive active=\{dockInfoVisible\} \/>/,
  'Dock Info must use passive QuotaSection',
)
assert.match(
  convoSrc,
  /<QuotaSection quota=\{quota\} where=\{where\} \/>/,
  'context popover must use non-passive QuotaSection',
)
assert.match(
  convoSrc,
  /const going = quotaAsked\.get\(reqKey\)\s*if \(going\) return going/,
  'askQuota must keep in-flight deduplication',
)

// 5. Host-scoped monotonic subscription -> status bar quota sync & multi-group attribution.
const quotaPlanPath = fileURLToPath(new URL('../src/terminal/quotaPlan.ts', import.meta.url))
const quotaPlanSrc = readFileSync(quotaPlanPath, 'utf8')
const { outputText: qpOut } = ts.transpileModule(quotaPlanSrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const qp = await import(`data:text/javascript;base64,${Buffer.from(qpOut).toString('base64')}`)

// Monotonic guard: newer wins, older rejected, same timestamp only replaces failed/unknown.
assert.equal(qp.shouldApplyQuotaSync(undefined, undefined, 1000), true)
assert.equal(qp.shouldApplyQuotaSync({ known: true, updated_at: 1000 }, undefined, 900), false)
assert.equal(qp.shouldApplyQuotaSync({ known: true, updated_at: 1000 }, undefined, 1000), false)
assert.equal(qp.shouldApplyQuotaSync({ known: true, updated_at: 1000, read_failed: true }, undefined, 1000), true)
assert.equal(qp.shouldApplyQuotaSync('failed', { known: true, updated_at: 1000 }, 950), false)
assert.equal(qp.shouldApplyQuotaSync('failed', { known: true, updated_at: 1000 }, 1000), true)
assert.equal(qp.shouldApplyQuotaSync({ known: true, updated_at: 1000 }, undefined, 1001), true)

// Pub-sub host-scoped sync keeps newest per (provider, host_id) and rejects stale emits.
qp.clearLatestSyncedQuota()
const received = []
const off = qp.onSubscriptionQuotaSync((ev) => received.push(ev))
qp.emitSubscriptionQuotaSync({
  provider: 'agy',
  host_id: 42,
  updated_at: 2000,
  quota: { known: true, updated_at: 2000, groups: [{ name: 'Gemini Models', five_hour: { used: 30, resets_at: 9999 } }] },
})
qp.emitSubscriptionQuotaSync({
  provider: 'agy',
  host_id: 42,
  updated_at: 1900,
  quota: { known: true, updated_at: 1900, groups: [{ name: 'Gemini Models', five_hour: { used: 10, resets_at: 9999 } }] },
})
off()
assert.equal(received.length, 1, 'older emit for same (provider, host_id) must be ignored')
assert.equal(qp.getLatestSyncedQuota('agy', 42)?.updated_at, 2000)
qp.clearLatestSyncedQuota()

// Multi-group peak window attribution returns winning group name.
const picked = qp.pickMostUsedQuotaWindowWithGroup(
  [
    { name: 'Gemini Models', five_hour: { used: 82, resets_at: 5000 } },
    { name: 'Claude and GPT models', five_hour: { used: 14, resets_at: 5000 } },
  ],
  (g) => g.five_hour,
  1000,
)
assert.equal(picked?.groupName, 'Gemini Models')
assert.equal(picked?.window.used, 82)

// 6. Conversation.tsx invariants for Thinking expand level, zero-flash loading, Artifact card, ask_question dedup, and banner dedup.
assert.match(convoSrc, /onSubscriptionQuotaSync\(\(ev\) =>/, 'Conversation.tsx must subscribe to host-scoped quota sync events')
assert.match(convoSrc, /function Thinking\([\s\S]*?const wantOpen = openAll >= 2/, 'Thinking must expand at openAll >= 2')
assert.match(convoSrc, /className="convo-thinking-loading"/, 'Thinking must render shimmer placeholder while translating/summarizing')
assert.match(convoSrc, /function ArtifactBanner\(/, 'Conversation.tsx must render first-class ArtifactBanner for artifact metadata')
assert.match(convoSrc, /const hasAsks = Array\.isArray\(tool\.asks\) && tool\.asks\.length > 0[\s\S]*?const more = hasAsks\s*\?\s*false/, 'ask_question must exclude tool.detail from raw <pre> when tool.asks is present')
assert.match(convoSrc, /if \(!side \|\| !sideShown \|\| !rows\.length \|\| !waitingOthers\.length\) return null/, '.convo-other-waiting must be gated on sideShown so it never duplicates .convo-nudge')

console.log('quota-polling: all tests passed')
