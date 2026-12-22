import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const srcPath = fileURLToPath(new URL('../src/terminal/quotaPlan.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const {
  AGY_WATCHED_LIVE_EVERY_MS,
  isAgyQuotaSnapshotStaleForWatchedRefresh,
  shouldFetchAgyChipCache,
  shouldTriggerWatchedAgyLiveRefresh,
  quotaPlanLabel,
  pickQuotaPlan,
  quotaTitleText,
  pickMostUsedQuotaWindow,
} = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)

// Valid official plan names are preserved and normalized.
assert.equal(quotaPlanLabel('Google AI Ultra'), 'Google AI Ultra')
assert.equal(quotaPlanLabel('  Claude  Max 20x '), 'Claude Max 20x')
assert.equal(quotaPlanLabel('ChatGPT Pro'), 'ChatGPT Pro')

// Missing, empty, placeholder, control-char, or overlong values are omitted (never shown as "Unknown" / "未知").
for (const bad of [undefined, null, '', '   ', 'unknown', 'Unknown', 'UNKNOWN', 'none', 'null', 'N/A', 'unspecified', '未知', 'Google\nAI', 'a'.repeat(81)]) {
  assert.equal(quotaPlanLabel(bad), undefined, `expected ${JSON.stringify(bad)} to be omitted`)
}

// pickQuotaPlan prefers shown.plan and falls back to secondary plan only when shown.plan is absent/invalid.
assert.equal(pickQuotaPlan({ plan: 'Google AI Ultra' }, 'Google AI Pro'), 'Google AI Ultra')
assert.equal(pickQuotaPlan({ plan: 'Unknown' }, 'Claude Max'), 'Claude Max')
assert.equal(pickQuotaPlan(undefined, 'ChatGPT Plus'), 'ChatGPT Plus')
assert.equal(pickQuotaPlan({}, undefined), undefined)

// quotaTitleText joins heading and tier with middot when present, and keeps bare title otherwise.
assert.equal(quotaTitleText('Subscription quota', 'Google AI Ultra'), 'Subscription quota · Google AI Ultra')
assert.equal(quotaTitleText('订阅额度', 'ChatGPT Pro'), '订阅额度 · ChatGPT Pro')
assert.equal(quotaTitleText('Subscription quota', undefined), 'Subscription quota')
assert.equal(quotaTitleText('订阅额度', 'unknown'), '订阅额度')

// pickMostUsedQuotaWindow prefers active windows over expired ones when both have 0% effective usage.
{
  const now = 1_700_000_000
  const expired = { five_hour: { used: 85, resets_at: now - 120, at: now - 300 } }
  const activeZero = { five_hour: { used: 0, resets_at: now + 3600, at: now - 10 } }
  const activeSoon = { five_hour: { used: 20, resets_at: now + 1800, at: now - 10 } }
  const activeLater = { five_hour: { used: 20, resets_at: now + 7200, at: now - 10 } }
  const activeHigher = { five_hour: { used: 60, resets_at: now + 9000, at: now - 10 } }

  // Active 0% beats expired (both orders), preserving the live countdown instead of showing "reset".
  assert.deepEqual(pickMostUsedQuotaWindow([expired, activeZero], (g) => g.five_hour, now), activeZero.five_hour)
  assert.deepEqual(pickMostUsedQuotaWindow([activeZero, expired], (g) => g.five_hour, now), activeZero.five_hour)

  // Equal active usage deterministically picks the sooner resets_at in both input orders.
  assert.deepEqual(pickMostUsedQuotaWindow([activeLater, activeSoon], (g) => g.five_hour, now), activeSoon.five_hour)
  assert.deepEqual(pickMostUsedQuotaWindow([activeSoon, activeLater], (g) => g.five_hour, now), activeSoon.five_hour)

  // Higher active usage still wins over lower active usage regardless of resets_at.
  assert.deepEqual(pickMostUsedQuotaWindow([activeSoon, activeHigher], (g) => g.five_hour, now), activeHigher.five_hour)
  assert.deepEqual(pickMostUsedQuotaWindow([activeHigher, activeSoon], (g) => g.five_hour, now), activeHigher.five_hour)
}

// Watched Antigravity on-demand refresh freshness & gating rules (Orca style).
{
  const nowSec = 1_700_000_000
  const nowMs = nowSec * 1000
  assert.equal(AGY_WATCHED_LIVE_EVERY_MS, 15 * 60_000)

  // Missing or unknown snapshot is stale.
  assert.equal(isAgyQuotaSnapshotStaleForWatchedRefresh(undefined, nowSec), true)
  assert.equal(isAgyQuotaSnapshotStaleForWatchedRefresh({ known: false }, nowSec), true)
  assert.equal(isAgyQuotaSnapshotStaleForWatchedRefresh({ known: true, updated_at: 0 }, nowSec), true)

  // Snapshot < 15 min old with future resets_at is fresh; >= 15 min old is stale.
  const freshSnap = {
    known: true,
    updated_at: nowSec - 600,
    groups: [
      {
        name: 'Gemini Models',
        five_hour: { used: 42, resets_at: nowSec + 3600, at: nowSec - 600 },
        weekly: { used: 18, resets_at: nowSec + 86400, at: nowSec - 600 },
      },
    ],
  }
  assert.equal(isAgyQuotaSnapshotStaleForWatchedRefresh(freshSnap, nowSec), false)
  assert.equal(isAgyQuotaSnapshotStaleForWatchedRefresh({ ...freshSnap, updated_at: nowSec - 900 }, nowSec), true)
  assert.equal(isAgyQuotaSnapshotStaleForWatchedRefresh({ ...freshSnap, updated_at: nowSec - 899 }, nowSec), false)

  // Window that crossed resets_at after capture forces stale even if updated_at < 15 min.
  const crossedTopLevel = {
    known: true,
    updated_at: nowSec - 120,
    five_hour: { used: 80, resets_at: nowSec - 10, at: nowSec - 120 },
  }
  assert.equal(isAgyQuotaSnapshotStaleForWatchedRefresh(crossedTopLevel, nowSec), true)

  const crossedGroup = {
    known: true,
    updated_at: nowSec - 120,
    groups: [
      { name: 'Gemini Models', five_hour: { used: 10, resets_at: nowSec + 3600, at: nowSec - 120 } },
      { name: 'Claude and GPT models', five_hour: { used: 90, resets_at: nowSec - 5 } },
    ],
  }
  assert.equal(isAgyQuotaSnapshotStaleForWatchedRefresh(crossedGroup, nowSec), true)

  // Window already captured AFTER resets_at is not treated as unrefreshed expiry.
  const capturedAfterReset = {
    known: true,
    updated_at: nowSec - 120,
    five_hour: { used: 0, resets_at: nowSec - 200, at: nowSec - 120 },
  }
  assert.equal(isAgyQuotaSnapshotStaleForWatchedRefresh(capturedAfterReset, nowSec), false)

  const staleSnap = { ...freshSnap, updated_at: nowSec - 1200 }

  // Hidden tab or unfocused window NEVER triggers live agy refresh.
  assert.equal(
    shouldTriggerWatchedAgyLiveRefresh({ visible: false, focused: true, nowMs, lastLiveAskedAtMs: 0, q: staleSnap }),
    false,
  )
  assert.equal(
    shouldTriggerWatchedAgyLiveRefresh({ visible: true, focused: false, nowMs, lastLiveAskedAtMs: 0, q: staleSnap }),
    false,
  )
  assert.equal(
    shouldTriggerWatchedAgyLiveRefresh({ visible: false, focused: false, nowMs, lastLiveAskedAtMs: 0, q: undefined }),
    false,
  )

  // Within 15 min throttle window since last live ask: suppressed even if snapshot is stale or expired.
  assert.equal(
    shouldTriggerWatchedAgyLiveRefresh({
      visible: true,
      focused: true,
      nowMs,
      lastLiveAskedAtMs: nowMs - (15 * 60_000 - 1),
      q: crossedTopLevel,
    }),
    false,
  )

  // Fresh cache: suppressed even when visible, focused, and outside throttle window.
  assert.equal(
    shouldTriggerWatchedAgyLiveRefresh({
      visible: true,
      focused: true,
      nowMs,
      lastLiveAskedAtMs: 0,
      q: freshSnap,
    }),
    false,
  )

  // Stale cache (>= 15 min) or crossed resets_at when visible, focused, and outside 15 min throttle: allowed.
  assert.equal(
    shouldTriggerWatchedAgyLiveRefresh({
      visible: true,
      focused: true,
      nowMs,
      lastLiveAskedAtMs: nowMs - 15 * 60_000,
      q: staleSnap,
    }),
    true,
  )
  assert.equal(
    shouldTriggerWatchedAgyLiveRefresh({
      visible: true,
      focused: true,
      nowMs,
      lastLiveAskedAtMs: 0,
      q: crossedGroup,
    }),
    true,
  )
}

// P1-2: shouldFetchAgyChipCache honors Math.max(was.at, lastCacheCheckedAtMs).
{
  const EVERY = 5 * 60_000
  const t0 = 1_700_000_000_000
  assert.equal(shouldFetchAgyChipCache(undefined, undefined, t0, EVERY), true)
  assert.equal(shouldFetchAgyChipCache({ at: t0 }, undefined, t0 + EVERY - 1, EVERY), false)
  assert.equal(shouldFetchAgyChipCache({ at: t0 }, undefined, t0 + EVERY, EVERY), true)
  // Even when was.at remains stuck at t0 (active probe protected from cachedOnly overwrite),
  // recording lastCacheCheckedAtMs at t0 + 5m suppresses checks at 6m..9m and allows again at 10m.
  assert.equal(shouldFetchAgyChipCache({ at: t0 }, t0 + EVERY, t0 + 6 * 60_000, EVERY), false)
  assert.equal(shouldFetchAgyChipCache({ at: t0 }, t0 + EVERY, t0 + 9 * 60_000 + 59_999, EVERY), false)
  assert.equal(shouldFetchAgyChipCache({ at: t0 }, t0 + EVERY, t0 + 10 * 60_000, EVERY), true)
}

console.log('quotaPlan: all tests passed')
