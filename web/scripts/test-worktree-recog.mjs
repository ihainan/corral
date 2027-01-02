import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

// Load worktreeLogic.ts directly via TypeScript transpilation.
const logicSrc = readFileSync(fileURLToPath(new URL('../src/terminal/worktreeLogic.ts', import.meta.url)), 'utf8')
const logicOut = ts.transpileModule(logicSrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
}).outputText
const logic = await import(`data:text/javascript;base64,${Buffer.from(logicOut).toString('base64')}`)

// 1. Path convention detection (.claude/worktrees): positives & tricky negatives.
assert.deepEqual(logic.detectWorktreeFromPath('/home/alice/acme-api/.claude/worktrees/login-limit'), {
  name: 'login-limit',
  repoName: 'acme-api',
  mainPath: '/home/alice/acme-api',
  source: 'claude_path',
})
assert.deepEqual(logic.detectWorktreeFromPath('/home/alice/acme-api/.claude/worktrees/login-limit/'), {
  name: 'login-limit',
  repoName: 'acme-api',
  mainPath: '/home/alice/acme-api',
  source: 'claude_path',
})
assert.deepEqual(logic.detectWorktreeFromPath('/home/alice/acme-api/.claude/worktrees/login-limit/internal/web'), {
  name: 'login-limit',
  repoName: 'acme-api',
  mainPath: '/home/alice/acme-api',
  source: 'claude_path',
})
assert.deepEqual(logic.detectWorktreeFromPath('~/acme-api/.claude/worktrees/fix-42'), {
  name: 'fix-42',
  repoName: 'acme-api',
  mainPath: '~/acme-api',
  source: 'claude_path',
})
// Repo names containing ".claude" must still be parsed accurately.
assert.deepEqual(logic.detectWorktreeFromPath('/home/alice/my.claude-repo/.claude/worktrees/wt-1'), {
  name: 'wt-1',
  repoName: 'my.claude-repo',
  mainPath: '/home/alice/my.claude-repo',
  source: 'claude_path',
})
assert.deepEqual(logic.detectWorktreeFromPath('/home/alice/foo.claude/.claude/worktrees/bar'), {
  name: 'bar',
  repoName: 'foo.claude',
  mainPath: '/home/alice/foo.claude',
  source: 'claude_path',
})

// False-positive traps & unconfirmed paths must return null.
for (const neg of [
  '',
  '/home/alice/acme-api',
  '/home/alice/my.claude/worktrees/foo',
  '/home/alice/.claude-backup/worktrees/foo',
  '/home/alice/acme-api/.claude/worktrees',
  '/home/alice/acme-api/.claude/worktrees/',
  '/home/alice/acme-api/.claude/worktrees-old/foo',
  '/home/alice/acme-api/.claude/projects/foo',
  '~/.claude/worktrees/foo',
  '/.claude/worktrees/foo',
  '/home/alice/acme-api/.claude/worktrees/.',
  '/home/alice/acme-api/.claude/worktrees/..',
  '/home/alice/.claude/.claude/worktrees/foo',
  '/home/alice/.codex/worktrees/abc123',
  '/home/alice/src/acme-api-rate-config',
]) {
  assert.equal(logic.detectWorktreeFromPath(neg), null, `expected null for ${JSON.stringify(neg)}`)
}

// 2. resolveAgentWorktreeBadge: cache takes precedence over path convention.
assert.deepEqual(logic.resolveAgentWorktreeBadge('/home/alice/acme-api/.claude/worktrees/login-limit'), {
  label: 'login-limit · acme-api',
  title: '~/acme-api/.claude/worktrees/login-limit',
})
assert.deepEqual(
  logic.resolveAgentWorktreeBadge('/home/alice/src/acme-rate', {
    worktree: true,
    path: '/home/alice/src/acme-rate',
    mainPath: '/home/alice/acme-api',
  }),
  {
    label: 'acme-rate · acme-api',
    title: '~/src/acme-rate · ~/acme-api',
  },
)
// Bare-backed worktree (no mainPath) shows worktree name only.
assert.deepEqual(
  logic.resolveAgentWorktreeBadge('/srv/wt-bare-child', {
    worktree: true,
    path: '/srv/wt-bare-child',
  }),
  {
    label: 'wt-bare-child',
    title: '/srv/wt-bare-child',
  },
)
// Cached negative result suppresses path-convention guess.
assert.equal(
  logic.resolveAgentWorktreeBadge('/home/alice/acme-api/.claude/worktrees/not-really', { worktree: false }),
  null,
)
// 2b. resolveAgentWorktreeBadge priority: serverWorktree > cached > path convention.
assert.deepEqual(
  logic.resolveAgentWorktreeBadge(
    '/home/alice/acme-api/.claude/worktrees/path-guess/sub',
    { worktree: true, path: '/home/alice/cached-wt', mainPath: '/home/alice/cached-repo' },
    { path: '/home/alice/wt-server', main: '/home/alice/server-repo', branch: 'feat/gw' },
  ),
  {
    label: 'wt-server · server-repo',
    title: '~/wt-server · ~/server-repo',
  },
)
// Server worktree overrides even a cached negative entry.
assert.deepEqual(
  logic.resolveAgentWorktreeBadge(
    '/home/alice/wt-herdr/internal/web',
    { worktree: false, path: '/home/alice/wt-herdr' },
    { path: '/home/alice/wt-herdr', main: '/home/alice/corral', branch: 'feat/wt' },
  ),
  {
    label: 'wt-herdr · corral',
    title: '~/wt-herdr · ~/corral',
  },
)
// Server bare-backed worktree (no main) shows worktree name only.
assert.deepEqual(
  logic.resolveAgentWorktreeBadge('/srv/wt-codex/pkg', null, {
    path: '/srv/wt-codex',
    branch: 'fix/one',
  }),
  {
    label: 'wt-codex',
    title: '/srv/wt-codex',
  },
)
// When serverWorktree is null/undefined, falls back to cache, then path convention.
assert.deepEqual(
  logic.resolveAgentWorktreeBadge(
    '/home/alice/acme-api/.claude/worktrees/path-only',
    { worktree: true, path: '/home/alice/cache-win', mainPath: '/home/alice/main-repo' },
    undefined,
  ),
  {
    label: 'cache-win · main-repo',
    title: '~/cache-win · ~/main-repo',
  },
)
assert.deepEqual(
  logic.resolveAgentWorktreeBadge('/home/alice/acme-api/.claude/worktrees/path-only', null, null),
  {
    label: 'path-only · acme-api',
    title: '~/acme-api/.claude/worktrees/path-only',
  },
)

// 3. matchRunningAgentsToWorktrees: longest-prefix matching prevents main checkout
// from matching an agent running inside <main>/.claude/worktrees/<name>.
const wtList = [
  { path: '/home/alice/acme-api', branch: 'main', head: '1111111', main: true },
  { path: '/home/alice/acme-api/.claude/worktrees/login-limit', branch: 'worktree-login-limit', head: '2222222' },
  { path: '/home/alice/acme-api/.claude/worktrees/gone', branch: 'old', head: '3333333', prunable: true },
  { path: '/srv/acme.git', bare: true },
]
const matched = logic.matchRunningAgentsToWorktrees(wtList, [
  { cwd: '/home/alice/acme-api/.claude/worktrees/login-limit/pkg/auth', name: 'Limit Agent' },
  { cwd: '/home/alice/acme-api/.claude/worktrees/login-limit', name: 'Limit Agent' }, // dup name deduped
  { cwd: '/home/alice/acme-api/internal/web', name: 'Main Agent' },
  { cwd: '/home/alice/acme-api/.claude/worktrees/gone', name: 'Ghost' }, // prunable ignored
])
assert.deepEqual(matched.get('/home/alice/acme-api/.claude/worktrees/login-limit'), ['Limit Agent'])
assert.deepEqual(matched.get('/home/alice/acme-api'), ['Main Agent'])
assert.equal(matched.get('/home/alice/acme-api/.claude/worktrees/gone'), undefined)

// 4. Picker row classification: main, worktree, locked+running, locked+orphan,
// prunable, bare, detached head, and middle-ellipsized paths.
const rowMain = logic.classifyWorktreeRow(
  { path: '/home/alice/acme-api', branch: 'main', head: '0123456', main: true },
  [],
)
assert.equal(rowMain.badgeKind, 'main')
assert.equal(rowMain.titleKind, 'branch')
assert.equal(rowMain.branch, 'main')
assert.equal(rowMain.selectable, true)

const rowWt = logic.classifyWorktreeRow(
  { path: '/home/alice/acme-api/.claude/worktrees/login-limit', branch: 'worktree-login-limit', head: 'abcdef1' },
  ['Limit Agent'],
)
assert.equal(rowWt.badgeKind, 'worktree')
assert.equal(rowWt.selectable, true)
assert.deepEqual(rowWt.runningAgents, ['Limit Agent'])

const rowLockedOrphan = logic.classifyWorktreeRow(
  {
    path: '/home/alice/acme-api/.claude/worktrees/probe',
    head: '3f2a9c1',
    detached: true,
    locked: true,
    lock_reason: 'holding uncommitted work',
  },
  [],
)
assert.equal(rowLockedOrphan.badgeKind, 'locked_orphan')
assert.equal(rowLockedOrphan.titleKind, 'detached')
assert.equal(rowLockedOrphan.head, '3f2a9c1')
assert.equal(rowLockedOrphan.lockReason, 'holding uncommitted work')
assert.equal(rowLockedOrphan.selectable, true)

const rowLockedActive = logic.classifyWorktreeRow(
  { path: '/home/alice/acme-api/.claude/worktrees/probe', branch: 'probe', head: '3f2a9c1', locked: true },
  ['Active Agent'],
)
assert.equal(rowLockedActive.badgeKind, 'locked')
assert.equal(rowLockedActive.selectable, true)

const rowPrunable = logic.classifyWorktreeRow(
  { path: '/home/alice/gone', branch: 'old', head: 'aaaaaaa', prunable: true, locked: true },
  [],
)
assert.equal(rowPrunable.badgeKind, 'prunable')
assert.equal(rowPrunable.selectable, false)

const rowBare = logic.classifyWorktreeRow({ path: '/srv/acme.git', bare: true, main: true }, [])
assert.equal(rowBare.badgeKind, 'bare')
assert.equal(rowBare.titleKind, 'bare')
assert.equal(rowBare.selectable, false)

const longPath = '/home/alice/projects/very-long-workspace-name/acme-api/.claude/worktrees/feature-login-rate-limit'
const ellipsized = logic.middleEllipsisPath(longPath, 42)
assert.ok(ellipsized.length <= 42, `expected length <= 42, got ${ellipsized.length}: ${ellipsized}`)
assert.ok(ellipsized.includes('…'), `expected middle ellipsis in ${ellipsized}`)
assert.ok(ellipsized.endsWith('feature-login-rate-limit'), `expected tail preserved in ${ellipsized}`)

// 5. "This folder only" scope directory computation.
assert.deepEqual(
  logic.computeScopeDirs('/home/alice/acme-api', {
    repo: true,
    main_path: '/home/alice/acme-api',
    current_path: '/home/alice/acme-api',
    worktrees: [
      { path: '/home/alice/acme-api', main: true },
      { path: '/home/alice/acme-api/.claude/worktrees/a' },
      { path: '/home/alice/acme-api/.claude/worktrees/b/' },
      { path: '/home/alice/acme-api/.claude/worktrees/a' }, // dup
    ],
  }),
  [
    '/home/alice/acme-api',
    '/home/alice/acme-api/.claude/worktrees/a',
    '/home/alice/acme-api/.claude/worktrees/b',
  ],
)
// Bare repo excludes bare entry; control chars in -z paths are skipped safely.
assert.deepEqual(
  logic.computeScopeDirs('/srv/wt1', {
    repo: true,
    current_path: '/srv/wt1',
    worktrees: [
      { path: '/srv/acme.git', bare: true, main: true },
      { path: '/srv/wt1' },
      { path: '/srv/wt\nbad' },
    ],
  }),
  ['/srv/wt1'],
)
// Non-repo or failed lookup falls back to exact directory.
assert.deepEqual(logic.computeScopeDirs('/home/alice/plain', { repo: false, reason: 'norepo' }), ['/home/alice/plain'])
assert.deepEqual(logic.computeScopeDirs('/home/alice/plain', null), ['/home/alice/plain'])
assert.deepEqual(logic.computeScopeDirs('   ', null), [])

// 6. SessionCard worktree metadata & herdr diagnostic tag formatting.
assert.deepEqual(logic.formatCardWorktreeMeta({ repo: true, worktree: false }), { show: false })
assert.deepEqual(
  logic.formatCardWorktreeMeta({
    repo: true,
    worktree: true,
    worktree_main: '/home/alice/acme-api',
    worktree_count: 3,
  }),
  { show: true, mainPath: '~/acme-api', count: 3 },
)
assert.deepEqual(
  logic.formatCardWorktreeMeta({ repo: true, worktree: true, worktree_main: '', worktree_count: 2 }),
  { show: true, mainPath: '', count: 2 },
)
assert.deepEqual(
  logic.formatInspectWorktreeTag({ linked: true, repo_name: 'acme-api', branch: 'feat/x', total: 3 }),
  { kind: 'named', repo: 'acme-api', branch: 'feat/x' },
)
assert.deepEqual(
  logic.formatInspectWorktreeTag({ linked: true, repo_name: 'acme-api', branch: '', total: 3 }),
  { kind: 'fallback', total: 3 },
)
assert.equal(logic.formatInspectWorktreeTag({ linked: false, repo_name: 'acme-api', branch: 'main', total: 2 }), null)

// 7. Error reason classification.
assert.equal(logic.classifyWorktreeFailure('norepo'), 'norepo')
assert.equal(logic.classifyWorktreeFailure('nogit'), 'nogit')
assert.equal(logic.classifyWorktreeFailure('oldgit'), 'oldgit')
assert.equal(logic.classifyWorktreeFailure('timeout'), 'timeout')
assert.equal(logic.classifyWorktreeFailure(undefined, 'ssh_channels_busy'), 'busy')
assert.equal(logic.classifyWorktreeFailure(undefined, 'bad_folder'), 'bad_folder')
assert.equal(logic.classifyWorktreeFailure(undefined, 'unknown'), 'failed')

// 8. Cache behavior (worktreeCache.ts): dedup, TTL reuse, timeout not cached,
// and longest-prefix lookup for agent list.
let apiCalls = 0
let apiImpl = async () => ({ repo: false, reason: 'norepo' })
globalThis.__wtTestApi = (...args) => {
  apiCalls++
  return apiImpl(...args)
}
globalThis.__wtTestLogic = logic

const cacheSrc = readFileSync(fileURLToPath(new URL('../src/terminal/worktreeCache.ts', import.meta.url)), 'utf8')
const patchedCache = cacheSrc
  .replace(
    /^import \{[^}]+\} from '\.\.\/api'\r?\n/m,
    'class ApiError extends Error { constructor(status, code, msg) { super(msg); this.status = status; this.code = code; } }\nconst api = (...a) => globalThis.__wtTestApi(...a);\n',
  )
  .replace(/^import \{[\s\S]*?\} from '\.\/worktreeLogic'\r?\n/m, 'const { normalizeDirPath } = globalThis.__wtTestLogic;\n')
const cacheOut = ts.transpileModule(patchedCache, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
}).outputText
const cache = await import(`data:text/javascript;base64,${Buffer.from(cacheOut).toString('base64')}`)

apiImpl = async () => ({
  repo: true,
  main_path: '/home/alice/acme',
  current_path: '/home/alice/acme',
  worktrees: [
    { path: '/home/alice/acme', branch: 'main', main: true },
    { path: '/home/alice/acme/nested-wt', branch: 'feat/nested' },
  ],
})
const [r1, r2] = await Promise.all([
  cache.fetchHostWorktrees('s1', 10, '/home/alice/acme'),
  cache.fetchHostWorktrees('s1', 10, '/home/alice/acme/'),
])
assert.equal(apiCalls, 1, 'concurrent calls for same (host, dir) must coalesce')
assert.equal(r1.main_path, '/home/alice/acme')
assert.equal(r2.main_path, '/home/alice/acme')
// Sibling worktree path is also pre-warmed in cache.
await cache.fetchHostWorktrees('s1', 10, '/home/alice/acme/nested-wt')
assert.equal(apiCalls, 1, 'worktree path returned in list should hit cache')
// Longest-prefix lookup returns linked worktree state for nested subdir, not main repo false state.
assert.deepEqual(cache.getCachedWorktreeForDir(10, '/home/alice/acme/nested-wt/src', 's1'), {
  worktree: true,
  path: '/home/alice/acme/nested-wt',
  mainPath: '/home/alice/acme',
  branch: 'feat/nested',
})
assert.deepEqual(cache.getCachedWorktreeForDir(10, '/home/alice/acme/src', 's1'), {
  worktree: false,
  path: '/home/alice/acme',
})
// Timeout responses must NOT be cached.
apiImpl = async () => ({ repo: false, reason: 'timeout' })
await cache.fetchHostWorktrees('s1', 10, '/home/alice/slow-repo')
await cache.fetchHostWorktrees('s1', 10, '/home/alice/slow-repo')
assert.equal(apiCalls, 3, 'timeout response must not be cached')

// 9. Backend agent worktree fields populate worktreeCache for SessionCard / picker reuse.
let cacheNotifications = 0
const unsub = cache.subscribeWorktreeCache(() => {
  cacheNotifications++
})
const changedSingle = cache.recordAgentWorktree(20, '/home/alice/wt-herdr/internal/web', {
  path: '/home/alice/wt-herdr',
  main: '/home/alice/corral',
  branch: 'feat/side',
})
assert.equal(changedSingle, true)
assert.equal(cacheNotifications, 1)
assert.deepEqual(cache.getCachedWorktreeForDir(20, '/home/alice/wt-herdr'), {
  worktree: true,
  path: '/home/alice/wt-herdr',
  mainPath: '/home/alice/corral',
  branch: 'feat/side',
})
assert.deepEqual(cache.getCachedWorktreeForDir(20, '/home/alice/wt-herdr/internal/web'), {
  worktree: true,
  path: '/home/alice/wt-herdr',
  mainPath: '/home/alice/corral',
  branch: 'feat/side',
})
// Sibling subdir under the worktree root also resolves via longest-prefix match.
assert.deepEqual(cache.getCachedWorktreeForDir(20, '/home/alice/wt-herdr/cmd/corral'), {
  worktree: true,
  path: '/home/alice/wt-herdr',
  mainPath: '/home/alice/corral',
  branch: 'feat/side',
})
// Recording identical worktree is a no-op (no spurious re-render notification).
assert.equal(
  cache.recordAgentWorktree(20, '/home/alice/wt-herdr/internal/web', {
    path: '/home/alice/wt-herdr',
    main: '/home/alice/corral',
    branch: 'feat/side',
  }),
  false,
)
assert.equal(cacheNotifications, 1)

// Batch sync from herdr and tmux sessions writes all worktrees with a single notification.
const changedBatch = cache.recordAgentWorktreesFromSessions([
  {
    host_id: 21,
    meta: {
      t: 'herdr',
      workspaces: [
        {
          agents: [
            { cwd: '/home/alice/wt-a/sub', worktree: { path: '/home/alice/wt-a', main: '/home/alice/repo-a', branch: 'a' } },
            { cwd: '/home/alice/repo-a' },
          ],
        },
      ],
    },
  },
  {
    host_id: 22,
    meta: {
      t: 'tmux',
      workspaces: [
        {
          agents: [
            { cwd: '/home/alice/wt-b', worktree: { path: '/home/alice/wt-b', main: '/home/alice/repo-b', branch: 'b' } },
          ],
        },
      ],
    },
  },
])
assert.equal(changedBatch, true)
assert.equal(cacheNotifications, 2, 'batch sync should notify subscribers once')
assert.deepEqual(cache.getCachedWorktreeForDir(21, '/home/alice/wt-a/other'), {
  worktree: true,
  path: '/home/alice/wt-a',
  mainPath: '/home/alice/repo-a',
  branch: 'a',
})
assert.deepEqual(cache.getCachedWorktreeForDir(22, '/home/alice/wt-b'), {
  worktree: true,
  path: '/home/alice/wt-b',
  mainPath: '/home/alice/repo-b',
  branch: 'b',
})

// 10. P1-05: Aborting a coalesced prefetch AbortSignal must NOT poison or reject
// a concurrent non-aborted caller sharing listInFlight.
{
  let resolveFetch
  let seenSignal = null
  apiImpl = (_m, _u, _b, opts) => {
    seenSignal = opts?.signal ?? null
    return new Promise((resolve) => {
      resolveFetch = resolve
    })
  }
  const ac = new AbortController()
  const prefetchP = cache.fetchHostWorktrees('s1', 30, '/home/alice/shared-repo', { signal: ac.signal })
  const menuP = cache.fetchHostWorktrees('s1', 30, '/home/alice/shared-repo')
  assert.equal(seenSignal, null, 'shared listInFlight request must not bind caller AbortSignal')
  ac.abort()
  await assert.rejects(prefetchP, (err) => err && err.code === 'aborted')
  resolveFetch({
    repo: true,
    main_path: '/home/alice/shared-repo',
    worktrees: [{ path: '/home/alice/shared-repo', main: true, branch: 'main' }],
  })
  const menuRes = await menuP
  assert.equal(menuRes.repo, true)
  assert.equal(menuRes.main_path, '/home/alice/shared-repo')
  // Pre-aborted signal rejects immediately without firing an API call.
  const callsBefore = apiCalls
  const preAborted = new AbortController()
  preAborted.abort()
  await assert.rejects(
    cache.fetchHostWorktrees('s1', 30, '/home/alice/never-called', { signal: preAborted.signal }),
    (err) => err && err.code === 'aborted',
  )
  assert.equal(apiCalls, callsBefore)
}

// 11. P1-06: Fresh non-Git directory must notify worktreeCache subscribers once
// so draft branch chip hides, while timeout does not notify or cache.
{
  const beforeNoRepo = cacheNotifications
  apiImpl = async () => ({ repo: false, reason: 'norepo' })
  await cache.fetchHostWorktrees('s1', 31, '/tmp/plain-dir')
  assert.equal(cacheNotifications, beforeNoRepo + 1, 'fresh non-Git result must notify subscribers')
  // Repeated identical non-Git result is a no-op notification.
  await cache.fetchHostWorktrees('s1', 31, '/tmp/plain-dir', { force: true })
  assert.equal(cacheNotifications, beforeNoRepo + 1, 'identical non-Git result should not spuriously notify')
  // Timeout must neither cache nor notify.
  apiImpl = async () => ({ repo: false, reason: 'timeout' })
  await cache.fetchHostWorktrees('s1', 31, '/tmp/timeout-dir')
  assert.equal(cache.peekCachedWorktrees(31, '/tmp/timeout-dir', 's1'), null)
  assert.equal(cacheNotifications, beforeNoRepo + 1)
}
unsub()

console.log('test-worktree-recog: all assertions passed')
