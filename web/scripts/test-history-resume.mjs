import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

async function loadModule(relPath) {
  const src = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  const js = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
    },
  }).outputText
  return import(`data:text/javascript;base64,${Buffer.from(js).toString('base64')}`)
}

const policy = await loadModule('../src/terminal/newAgentPolicy.ts')

// 1. historyRowKey uses stable kind:id, never display title
assert.equal(policy.historyRowKey({ kind: 'claude', id: 'abc-123' }), 'claude:abc-123')
assert.equal(policy.historyRowKey({ kind: 'codex', id: 'abc-123' }), 'codex:abc-123')
assert.notEqual(
  policy.historyRowKey({ kind: 'claude', id: '1' }),
  policy.historyRowKey({ kind: 'codex', id: '1' }),
)

// 2. canForkHistoryKind: only claude and codex support copy-and-resume
assert.equal(policy.canForkHistoryKind('claude'), true)
assert.equal(policy.canForkHistoryKind('codex'), true)
assert.equal(policy.canForkHistoryKind('devin'), false)
assert.equal(policy.canForkHistoryKind('opencode'), false)
assert.equal(policy.canForkHistoryKind('agy'), false)

// 3. localDayKey & computeHistoryTimeBounds (using relative timestamps)
const nowMs = Date.now()
const todayKey = policy.localDayKey(nowMs)
assert.match(todayKey, /^\d{4}-\d{2}-\d{2}$/)
assert.equal(policy.localDayKey(0), 'unknown')
assert.equal(policy.localDayKey(Number.NaN), 'unknown')

assert.deepEqual(policy.computeHistoryTimeBounds('all', '', '', nowMs), { since: 0, until: 0 })

const todayBounds = policy.computeHistoryTimeBounds('today', '', '', nowMs)
const startOfToday = new Date(new Date(nowMs).getFullYear(), new Date(nowMs).getMonth(), new Date(nowMs).getDate()).getTime()
assert.equal(todayBounds.since, startOfToday)
assert.equal(todayBounds.until, 0)

const sevenDays = policy.computeHistoryTimeBounds('7d', '', '', nowMs)
assert.equal(sevenDays.since, nowMs - 7 * 86400 * 1000)
assert.equal(sevenDays.until, 0)

const thirtyDays = policy.computeHistoryTimeBounds('30d', '', '', nowMs)
assert.equal(thirtyDays.since, nowMs - 30 * 86400 * 1000)
assert.equal(thirtyDays.until, 0)

// Custom date range relative to today (yesterday .. today) and inverted range swap (Finding #24)
const yestKey = policy.localDayKey(nowMs - 86400 * 1000)
const customBounds = policy.computeHistoryTimeBounds('custom', yestKey, todayKey, nowMs)
assert.ok(customBounds.since > 0 && customBounds.until > customBounds.since)
const swappedBounds = policy.computeHistoryTimeBounds('custom', todayKey, yestKey, nowMs)
assert.equal(swappedBounds.since, customBounds.since, 'Finding #24: reversed custom dates must start at earlier day 00:00:00')
assert.equal(swappedBounds.until, customBounds.until, 'Finding #24: reversed custom dates must end at later day 23:59:59.999')
assert.ok(swappedBounds.until - swappedBounds.since >= 46 * 3600 * 1000, 'Finding #24: reversed 2-day range must span full 2 days, not 2ms')

// 4. formatHistoryProjectParts preserves repo / worktree leaf formatting
assert.deepEqual(
  policy.formatHistoryProjectParts({ dir: '/srv/corral', repo: '/srv/corral' }),
  { repoName: 'corral', worktreeName: '', fullLabel: 'corral' },
)
assert.deepEqual(
  policy.formatHistoryProjectParts({ dir: '/srv/wt/feat-resume', repo: '/srv/corral', worktree: 'feat-resume' }),
  { repoName: 'corral', worktreeName: 'feat-resume', fullLabel: 'corral / feat-resume' },
)
assert.deepEqual(
  policy.formatHistoryProjectParts({ dir: '/srv/corral/', repo: '/srv/corral/', worktree: 'corral' }),
  { repoName: 'corral', worktreeName: '', fullLabel: 'corral' },
)

// 5. splitHighlightSegments handles case-insensitive multi-token + regex metacharacters
assert.deepEqual(policy.splitHighlightSegments('Fix ECONNRESET in sshx.Exec', 'econnreset sshx.exec'), [
  { text: 'Fix ', hit: false },
  { text: 'ECONNRESET', hit: true },
  { text: ' in ', hit: false },
  { text: 'sshx.Exec', hit: true },
])
assert.deepEqual(policy.splitHighlightSegments('修复中文搜索关键词匹配', '关键词'), [
  { text: '修复中文搜索', hit: false },
  { text: '关键词', hit: true },
  { text: '匹配', hit: false },
])
assert.deepEqual(policy.splitHighlightSegments('plain text', '   '), [{ text: 'plain text', hit: false }])

// 6. resolveHistorySelection preserves selection by stable key across refreshes/reorders
const items = [
  { kind: 'claude', id: 'c1', title: 'Alpha' },
  { kind: 'codex', id: 'x2', title: 'Beta' },
  { kind: 'devin', id: 'd3', title: 'Gamma' },
]
assert.equal(policy.resolveHistorySelection(items, 'codex:x2', true)?.id, 'x2')
assert.equal(policy.resolveHistorySelection(items, 'missing:99', true)?.id, 'c1')
assert.equal(policy.resolveHistorySelection(items, 'missing:99', false), null)
assert.equal(policy.resolveHistorySelection([], 'codex:x2', true), null)

// 7. decideHistoryEnterAction (Finding #9): Enter in search input ONLY searches, NEVER launches even on repeated Enter
assert.equal(
  policy.decideHistoryEnterAction({
    inSearchInput: true,
    query: 'migration',
    bodySearchDirty: true,
    hasSelected: true,
    narrowListMode: false,
  }),
  'body_search',
)
assert.equal(
  policy.decideHistoryEnterAction({
    inSearchInput: true,
    query: 'migration',
    bodySearchDirty: false,
    hasSelected: true,
    narrowListMode: false,
  }),
  'body_search',
  'Finding #9: repeated Enter in search input must NEVER launch a conversation',
)
assert.equal(
  policy.decideHistoryEnterAction({
    inSearchInput: true,
    query: '   ',
    bodySearchDirty: false,
    hasSelected: true,
    narrowListMode: false,
  }),
  'none',
  'Finding #9: Enter in empty search input must not launch a conversation',
)
assert.equal(
  policy.decideHistoryEnterAction({
    inSearchInput: false,
    query: 'migration',
    bodySearchDirty: true,
    hasSelected: true,
    narrowListMode: true,
  }),
  'open_preview',
)
assert.equal(
  policy.decideHistoryEnterAction({
    inSearchInput: false,
    query: '',
    bodySearchDirty: false,
    hasSelected: false,
    narrowListMode: false,
  }),
  'none',
)

console.log('history resume policy tests: ok')
