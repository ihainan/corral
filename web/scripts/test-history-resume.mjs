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

// 8. centerHitSnippet centers long text around the matched token for narrow rows
{
  const longText = '这是一段很长很长的前置背景说明用于验证在窄屏下命中词也不会被挤到右侧省略号外面 PRAGMA table_info(threads) 必须完整可见'
  const centered = policy.centerHitSnippet(longText, 'PRAGMA')
  assert.ok(centered.startsWith('…'), 'centered snippet should start with ellipsis when match is far in')
  const hitPos = centered.indexOf('PRAGMA')
  assert.ok(hitPos > 0 && hitPos <= 14, `PRAGMA should appear near the start of centered snippet, got index ${hitPos} in "${centered}"`)

  // Short lead keeps original text without ellipsis
  assert.equal(policy.centerHitSnippet('短前缀 PRAGMA 结尾', 'PRAGMA'), '短前缀 PRAGMA 结尾')

  // preferQuery centers on the missing token rather than an earlier already-shown token
  const multiText = 'alpha 在开头出现，后面隔了一长串非常非常非常非常长的说明文字之后才出现 beta 关键字'
  const centeredPrefer = policy.centerHitSnippet(multiText, 'alpha beta', 'beta')
  assert.ok(centeredPrefer.includes('beta'), 'preferQuery should include beta')
  assert.ok(centeredPrefer.indexOf('beta') <= 14, `beta should appear near start, got "${centeredPrefer}"`)
}

// 9. resolveHistorySearchRow decides line 2 and dir row highlighting
{
  const base = {
    id: 'claude-live-001',
    dir: '/home/dev/projects/corral-wt/wt-history-redesign',
    repo: '/home/dev/projects/corral-monorepo-workspace',
    worktree: 'wt-history-redesign',
    title: '历史对话：双栏预览与正文检索改造',
    first: '背景很长很长很长很长很长很长很长很长之后先排查为什么 1743 份对话里人工对话都被 sdk-cli 挤掉了',
    last: '把正文检索的取消机制接到 stdin EOF watchdog，确保远端进程立即退出',
  }

  // 9a. Non-search mode keeps default last message and project parts unchanged
  const idle = policy.resolveHistorySearchRow({ ...base, query: '' })
  assert.equal(idle.secondLineText, base.last)
  assert.equal(idle.secondLineIsFirst, false)
  assert.equal(idle.dirPathSnippet, '')
  assert.equal(idle.matchedIdText, '')

  // 9b. Title contains all query tokens -> keep showing last message
  const titleAll = policy.resolveHistorySearchRow({ ...base, query: '双栏 检索' })
  assert.equal(titleAll.secondLineText, base.last)
  assert.equal(titleAll.secondLineIsFirst, false)

  // 9c. Match in first message only -> show centered first message with firstPrefix flag
  const firstHit = policy.resolveHistorySearchRow({ ...base, query: 'sdk-cli' })
  assert.equal(firstHit.secondLineIsFirst, true)
  assert.ok(firstHit.secondLineText.startsWith('…'))
  assert.ok(firstHit.secondLineText.includes('sdk-cli'))
  assert.ok(firstHit.secondLineText.indexOf('sdk-cli') <= 14)

  // 9d. Match in last message only -> show centered last message without firstPrefix
  const lastHit = policy.resolveHistorySearchRow({ ...base, query: 'watchdog' })
  assert.equal(lastHit.secondLineIsFirst, false)
  assert.ok(lastHit.secondLineText.includes('watchdog'))
  assert.ok(lastHit.secondLineText.indexOf('watchdog') <= 16)

  // 9e. Multi-token split across title and first -> picks first message to show missing token
  const splitHit = policy.resolveHistorySearchRow({ ...base, query: '双栏 sdk-cli' })
  assert.equal(splitHit.secondLineIsFirst, true)
  assert.ok(splitHit.secondLineText.includes('sdk-cli'))

  // 9f. Tie in total hit count -> prefers message with more missing-from-title hits, else last
  const tieItem = {
    ...base,
    title: 'alpha 标题',
    first: '这里只有 beta 关键词',
    last: '这里重复了 alpha 但没有另一个词',
  }
  const tieSplit = policy.resolveHistorySearchRow({ ...tieItem, query: 'alpha beta' })
  assert.equal(tieSplit.secondLineIsFirst, true, 'first covers missing token beta whereas last only repeats alpha')
  assert.ok(tieSplit.secondLineText.includes('beta'))

  // 9g. More hits in first than last -> picks first
  const moreInFirst = policy.resolveHistorySearchRow({
    ...base,
    title: '普通标题',
    first: '包含 foo 和 bar 两个词',
    last: '只包含 foo 一个词',
    query: 'foo bar',
  })
  assert.equal(moreInFirst.secondLineIsFirst, true)

  // 9h. Directory parent segment match -> dirPathSnippet centers around matched path segment
  const dirParentHit = policy.resolveHistorySearchRow({ ...base, query: 'corral-wt' })
  assert.ok(dirParentHit.dirPathSnippet.includes('corral-wt'))

  // 9i. Repo name match -> highlighted in repoText, no need to replace with dirPathSnippet
  const repoHit = policy.resolveHistorySearchRow({ ...base, query: 'monorepo' })
  assert.equal(repoHit.dirPathSnippet, '')
  assert.ok(repoHit.repoText.includes('monorepo'))

  // 9j. Conversation ID match -> surfaced in matchedIdText for dir row highlighting
  const idHit = policy.resolveHistorySearchRow({ ...base, query: 'live-001' })
  assert.ok(idHit.matchedIdText.includes('live-001'))

  // 9k. Body hit snippet uses the same centerHitSnippet function
  const bodySnippet = '前面有很多字符用于模拟正文里较靠后出现的命中位置遇到中文关键词时跳过不含 PRAGMA 或目标词的数据块'
  const bodyRow = policy.resolveHistorySearchRow({ ...base, snippet: bodySnippet, query: 'PRAGMA' })
  assert.equal(bodyRow.secondLineIsFirst, false)
  assert.equal(bodyRow.secondLineText, policy.centerHitSnippet(bodySnippet, 'PRAGMA'))

  // 9l. Item 4: Line 2 prioritizes explaining tokens MISSING from title before total hit count
  const missingFirst = policy.resolveHistorySearchRow({
    ...base,
    title: '支付 API',
    first: '支付 api 方案',
    last: '排查超时',
    query: '支付 API 超时',
  })
  assert.equal(missingFirst.secondLineIsFirst, false, 'last covers missing token 超时 while first only repeats title tokens')
  assert.ok(missingFirst.secondLineText.includes('超时'), `expected 超时 in secondLineText, got "${missingFirst.secondLineText}"`)

  const missingInFirst = policy.resolveHistorySearchRow({
    ...base,
    title: '支付 API',
    first: '排查超时',
    last: '支付 api 方案',
    query: '支付 API 超时',
  })
  assert.equal(missingInFirst.secondLineIsFirst, true, 'first covers missing token 超时 while last only repeats title tokens')
  assert.ok(missingInFirst.secondLineText.includes('超时'))

  // 9m. Item 5: Long title centers around the matched token while near-start match stays unchanged
  const longTitle = '这是一段很长很长的前置标题内容用来模拟长标题末尾出现关键诊断词 WAL_CHECKPOINT 的场景'
  const longTitleHit = policy.resolveHistorySearchRow({ ...base, title: longTitle, query: 'WAL_CHECKPOINT' })
  assert.ok(longTitleHit.titleText.startsWith('…'), `long title hit should start with ellipsis, got "${longTitleHit.titleText}"`)
  assert.ok(longTitleHit.titleText.includes('WAL_CHECKPOINT'))
  assert.ok(longTitleHit.titleText.indexOf('WAL_CHECKPOINT') <= 14, `title hit should be near start, got "${longTitleHit.titleText}"`)
  const nearTitleHit = policy.resolveHistorySearchRow({ ...base, title: '支付 API 改造方案', query: 'API' })
  assert.equal(nearTitleHit.titleText, '支付 API 改造方案', 'near-start title hit stays unchanged')
  assert.equal(idle.titleText, base.title, 'non-search mode keeps original title')

  // 9n. Item 6: Simultaneous parent-dir and repo/worktree hits keep BOTH visible and highlighted
  const dualRepo = policy.resolveHistorySearchRow({
    ...base,
    dir: '/home/dev/projects/worktrees/wt-pay',
    repo: '/home/dev/repos/payments',
    worktree: 'wt-pay',
    query: 'worktrees payments',
  })
  assert.ok(dualRepo.dirPathSnippet.includes('worktrees'), `expected worktrees in dirPathSnippet, got "${dualRepo.dirPathSnippet}"`)
  assert.equal(dualRepo.dirShowProj, true, 'must keep repo/worktree visible alongside parent dir match')
  assert.ok(dualRepo.repoText.includes('payments'), `expected payments in repoText, got "${dualRepo.repoText}"`)

  const dualWt = policy.resolveHistorySearchRow({
    ...base,
    dir: '/home/dev/workspace/src/my-very-long-monorepo-name',
    repo: '/home/dev/workspace/src/my-very-long-monorepo-name',
    worktree: 'fix-auth',
    query: 'fix /src',
  })
  assert.ok(dualWt.dirPathSnippet.includes('/src'), `expected /src in dirPathSnippet, got "${dualWt.dirPathSnippet}"`)
  assert.equal(dualWt.dirShowProj, true, 'must keep worktree visible alongside parent /src match')
  assert.ok(dualWt.worktreeText.includes('fix'), `expected fix in worktreeText, got "${dualWt.worktreeText}"`)

  // Parent-only hit does not need dual projection
  assert.equal(dirParentHit.dirShowProj, false)
}

// 10. isInteractiveEnterTarget excludes links, buttons, summaries, form controls, and ARIA interactive elements
{
  const makeEl = (matched) => ({
    closest(sel) {
      for (const m of matched) {
        if (sel.includes(m)) return { tag: m }
      }
      return null
    },
  })
  assert.equal(policy.isInteractiveEnterTarget(makeEl(['a[href]'])), true)
  assert.equal(policy.isInteractiveEnterTarget(makeEl(['button'])), true)
  assert.equal(policy.isInteractiveEnterTarget(makeEl(['summary'])), true)
  assert.equal(policy.isInteractiveEnterTarget(makeEl(['[role="button"]'])), true)
  assert.equal(policy.isInteractiveEnterTarget(makeEl(['[role="link"]'])), true)
  assert.equal(policy.isInteractiveEnterTarget(makeEl(['[role="tab"]'])), true)
  assert.equal(policy.isInteractiveEnterTarget(makeEl(['input'])), true)
  assert.equal(policy.isInteractiveEnterTarget(makeEl(['textarea'])), true)
  assert.equal(policy.isInteractiveEnterTarget(makeEl(['select'])), true)
  // Text node inside an <a> should check parentElement
  assert.equal(policy.isInteractiveEnterTarget({ parentElement: makeEl(['a[href]']) }), true)
  // Plain non-interactive element returns false
  assert.equal(policy.isInteractiveEnterTarget(makeEl([])), false)
  assert.equal(policy.isInteractiveEnterTarget(null), false)
}

console.log('history resume policy tests: ok')
