import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

const srcPath = fileURLToPath(new URL('../src/terminal/quotaPolling.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const { attachQuotaPolling } = await import(
  `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
)

const QUOTA_EVERY = 60_000
const QUOTA_BAR_EVERY = 5 * 60_000

function makeHarness({ hidden = false, nowMs = 1_000_000 } = {}) {
  let nowVal = nowMs
  let isHidden = hidden
  let nextId = 1
  const timers = new Map()
  const visListeners = new Set()
  let cached = undefined
  let fetchCount = 0
  const cachedCallbacks = []
  const fetchedCallbacks = []

  const run = ({ active, freshMs = QUOTA_EVERY, intervalMs = QUOTA_EVERY }) =>
    attachQuotaPolling({
      active,
      freshMs,
      intervalMs,
      readCached: () => cached,
      onCached: (v) => cachedCallbacks.push(v),
      fetchQuota: async () => {
        fetchCount++
        cached = { at: nowVal, q: { known: true, n: fetchCount } }
        return cached
      },
      onFetched: (v) => fetchedCallbacks.push(v),
      isHidden: () => isHidden,
      addVisibilityListener: (fn) => {
        visListeners.add(fn)
        return () => visListeners.delete(fn)
      },
      now: () => nowVal,
      setIntervalFn: (fn, ms) => {
        const id = nextId++
        timers.set(id, { fn, ms })
        return id
      },
      clearIntervalFn: (id) => {
        timers.delete(id)
      },
    })

  return {
    run,
    timers,
    visListeners,
    cachedCallbacks,
    fetchedCallbacks,
    get fetchCount() { return fetchCount },
    setCached(v) { cached = v },
    advance(ms) { nowVal += ms },
    setHidden(v) {
      isHidden = v
      for (const fn of visListeners) fn()
    },
    fireTimers() {
      for (const t of [...timers.values()]) t.fn()
    },
  }
}

// 1. Inactive Dock / closed SessionCard: no fetch, no timer, no visibility listener.
{
  const h = makeHarness()
  const stop = h.run({ active: false, intervalMs: QUOTA_BAR_EVERY })
  assert.equal(h.fetchCount, 0)
  assert.equal(h.timers.size, 0)
  assert.equal(h.visListeners.size, 0)
  stop()
}

// 2. Active while document.hidden === true: no fetch and no timer until visible.
{
  const h = makeHarness({ hidden: true })
  const stop = h.run({ active: true, intervalMs: QUOTA_BAR_EVERY })
  assert.equal(h.fetchCount, 0)
  assert.equal(h.timers.size, 0)
  assert.equal(h.visListeners.size, 1)

  // Becoming visible triggers a single fetch and starts the 5-min timer.
  h.setHidden(false)
  await Promise.resolve()
  assert.equal(h.fetchCount, 1)
  assert.equal(h.timers.size, 1)
  assert.equal([...h.timers.values()][0].ms, QUOTA_BAR_EVERY)

  // Going hidden again stops the timer immediately.
  h.setHidden(true)
  assert.equal(h.timers.size, 0)

  // Returning to visible within QUOTA_EVERY (30s later) reuses cache without fetching.
  h.advance(30_000)
  h.setHidden(false)
  assert.equal(h.fetchCount, 1)
  assert.equal(h.cachedCallbacks.length, 1)
  assert.equal(h.timers.size, 1)

  // Returning to visible after QUOTA_EVERY (61s later) fetches again.
  h.setHidden(true)
  h.advance(61_000)
  h.setHidden(false)
  await Promise.resolve()
  assert.equal(h.fetchCount, 2)

  stop()
  assert.equal(h.timers.size, 0)
  assert.equal(h.visListeners.size, 0)
}

// 3. Returning to visible with a failed cache retries instead of treating failed as fresh.
{
  const h = makeHarness({ hidden: true })
  h.setCached({ at: 999_000, q: 'failed' })
  const stop = h.run({ active: true })
  h.setHidden(false)
  await Promise.resolve()
  assert.equal(h.fetchCount, 1)
  stop()
}

// 4. Docked Info (5-min cadence) shares cache with QuotaChip so overall request rate never increases.
{
  const h = makeHarness({ nowMs: 1_000_000 })
  // QuotaChip fetched 2 minutes ago; Dock opens -> older than 60s so Dock reads once on open.
  h.setCached({ at: 1_000_000 - 120_000, q: { known: true } })
  const stop = h.run({ active: true, intervalMs: QUOTA_BAR_EVERY })
  await Promise.resolve()
  assert.equal(h.fetchCount, 1)

  // 4 minutes later QuotaChip refreshes quotaSeen; Dock's 5-min tick fires 1 minute after that
  // and sees a 1-min-old cache (< 5 min), so it reuses cache with ZERO duplicate fetch.
  h.advance(240_000)
  h.setCached({ at: 1_000_000 + 240_000, q: { known: true, fromChip: true } })
  h.advance(60_000)
  h.fireTimers()
  await Promise.resolve()
  assert.equal(h.fetchCount, 1, 'Dock must reuse QuotaChip reading within QUOTA_BAR_EVERY')

  // Once 5 full minutes pass without a refresh, Dock's tick refreshes.
  h.advance(QUOTA_BAR_EVERY)
  h.fireTimers()
  await Promise.resolve()
  assert.equal(h.fetchCount, 2)
  stop()
}

// 5. Context popover keeps its original 1-min refresh cadence while open and visible.
{
  const h = makeHarness({ nowMs: 1_000_000 })
  const stop = h.run({ active: true, freshMs: QUOTA_EVERY, intervalMs: QUOTA_EVERY })
  await Promise.resolve()
  assert.equal(h.fetchCount, 1)
  h.advance(QUOTA_EVERY)
  h.fireTimers()
  await Promise.resolve()
  assert.equal(h.fetchCount, 2)
  stop()
}

// 6. Verify Conversation.tsx wires active/every properly for Dock, SessionCard, and ctxPop.
const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
assert.match(convoSrc, /const dockInfoVisible =\s*active && dockable && dockOpen && !\(changes && shownEdits\) && !subs\?\.length && !bgCmd && \(dockTab === 'info' \|\| \(termShown && dockTab === 'terminal'\)\)/)
assert.match(convoSrc, /<QuotaSection quota=\{quotaOf\} where=\{quotaWhere\} active=\{active && !!card\} \/>/)
assert.match(convoSrc, /<QuotaSection quota=\{quotaOf\} where=\{quotaWhere\} active=\{dockInfoVisible\} every=\{QUOTA_BAR_EVERY\} \/>/)
assert.match(convoSrc, /<QuotaSection quota=\{quota\} where=\{where\} active=\{active && open === 'ctx'\} \/>/)
assert.match(convoSrc, /useRedraw\(30000, active\)/)

console.log('quota-polling: all tests passed')
