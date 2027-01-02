// Pure Node unit tests for Workbench Batch 3 (Changes 07, 08, 09):
// - Change 07: childReceipts.ts (parent/child status decoupling, cached summary extraction, fallback)
// - Change 08: newAgentPolicy.ts (cross-host same-name repo matching, host dir hints, launch stages)
// - Change 09: paletteLogic.ts (multi-chip AND filters + worktree cluster), diffViewed.ts
//              (fingerprinting, cut/omitted red line, modified detection, LRU caps), storage.ts prefix
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function readSrc(rel) {
  return readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
}

function transpileDataUrl(code) {
  const js = ts.transpileModule(code, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      esModuleInterop: true,
    },
  }).outputText
  return 'data:text/javascript;base64,' + Buffer.from(js).toString('base64')
}

// 1. Load childReceipts.ts (zero runtime imports)
const childReceipts = await import(transpileDataUrl(readSrc('../src/terminal/childReceipts.ts')))

// 2. Load newAgentPolicy.ts (zero runtime imports besides type/pure)
const newAgentPolicy = await import(transpileDataUrl(readSrc('../src/terminal/newAgentPolicy.ts')))

// 3. Load paletteLogic.ts (stubbing only ./terminal/sideState as in other standalone suites)
const sideStateUrl = transpileDataUrl(readSrc('../src/terminal/sideState.ts'))
const paletteLogicSrc = readSrc('../src/paletteLogic.ts').replace(
  /from '\.\/terminal\/sideState'/g,
  `from '${sideStateUrl}'`,
)
const paletteLogic = await import(transpileDataUrl(paletteLogicSrc))

// 4. Load storage.ts with mock localStorage/sessionStorage
function makeWebStorage() {
  const m = new Map()
  return {
    get length() {
      return m.size
    },
    key(i) {
      return [...m.keys()][i] ?? null
    },
    getItem(k) {
      return m.has(k) ? m.get(k) : null
    },
    setItem(k, v) {
      m.set(k, String(v))
    },
    removeItem(k) {
      m.delete(k)
    },
    clear() {
      m.clear()
    },
    _map: m,
  }
}
globalThis.localStorage = makeWebStorage()
globalThis.sessionStorage = makeWebStorage()
globalThis.window = {
  localStorage: globalThis.localStorage,
  sessionStorage: globalThis.sessionStorage,
}
const storageUrl = transpileDataUrl(readSrc('../src/storage.ts'))
const storageMod = await import(storageUrl)

// 5. Load diffViewed.ts wired to storage.ts
const diffViewedSrc = readSrc('../src/terminal/diffViewed.ts').replace(
  /from '\.\.\/storage'/g,
  `from '${storageUrl}'`,
)
const diffViewed = await import(transpileDataUrl(diffViewedSrc))

// ============================================================================
// Change 07: Parent/Child status decoupling & subagent receipts
// ============================================================================
{
  const children = [
    { key: 'c1', title: 'Frontend Worker', status: 'working', where: 'Running tests', lineageSource: 'herdr' },
    { key: 'c2', title: 'Review Bot', status: 'blocked', waitSummary: 'Confirm schema change?', lineageSource: 'herdr' },
    { key: 'c3', title: 'Docs Helper', status: 'done', cachedSummary: 'Updated README with API usage.', lineageSource: 'herdr' },
    { key: 'c4', title: 'Lost Pane', status: 'working', lost: true, lineageSource: 'herdr' },
    { key: 'c5', title: 'CLI Subtool', status: 'working', lineageSource: 'cli_native' },
  ]

  // Parent completed while herdr children are still working/blocked -> decoupled summary (never locks parent to working)
  const decoupled = childReceipts.summarizeParentChildStatus('done', children)
  assert.ok(decoupled, 'done parent with active herdr children returns decoupled summary')
  assert.equal(decoupled.parentState, 'done')
  assert.equal(decoupled.workingCount, 1, 'ignores lost and cli_native children')
  assert.equal(decoupled.blockedCount, 1)
  assert.equal(decoupled.doneCount, 1)
  assert.equal(decoupled.totalChildren, 3)

  // Parent still working -> no decoupled pill needed
  assert.equal(childReceipts.summarizeParentChildStatus('working', children), null)
  // Parent idle with only done children -> no decoupled pill needed
  assert.equal(
    childReceipts.summarizeParentChildStatus('idle', [{ key: 'c3', title: 'Docs', status: 'done', lineageSource: 'herdr' }]),
    null,
  )

  // Cached summary extraction strips Markdown, fenced code blocks, and clips to <= 140 chars
  const longText =
    '## Summary\n\n```ts\nconst secret = 123\n```\n\n- Fixed **critical** [auth bug](https://example.com) in `login.ts` and verified all unit tests pass across light and dark themes with zero regressions anywhere in the workbench layout and sidebar.'
  const summary = childReceipts.extractChildReceiptSummary([
    { role: 'user', parts: [{ kind: 'text', text: 'please fix' }] },
    { role: 'assistant', parts: [{ kind: 'text', text: longText }] },
    { role: 'assistant', gone: true, parts: [{ kind: 'text', text: 'deleted entry' }] },
  ])
  assert.ok(summary, 'extracts cleaned assistant conclusion')
  assert.ok(summary.length <= 140, `summary clipped to <= 140 chars (got ${summary.length})`)
  assert.ok(!summary.includes('```'), 'strips fenced code blocks')
  assert.ok(!summary.includes('##'), 'strips markdown headings')
  assert.ok(!summary.includes('https://example.com'), 'strips markdown link URL')
  assert.ok(summary.includes('auth bug'), 'keeps link label')
  assert.ok(summary.includes('login.ts'), 'keeps inline code content')
  assert.equal(childReceipts.extractChildReceiptSummary(null), null, 'empty cache returns null without error')

  // Receipt ordering & fallback when cache misses
  const receipts = childReceipts.buildChildReceipts([
    { key: 'done-uncached', title: 'Worker A', status: 'done', where: '', lineageSource: 'herdr' },
    { key: 'done-cached', title: 'Worker B', status: 'done', cachedSummary: 'All green.', lineageSource: 'herdr' },
    { key: 'blocked-1', title: 'Worker C', status: 'blocked', waitSummary: 'Allow deploy?', lineageSource: 'herdr' },
    { key: 'working-1', title: 'Worker D', status: 'working', where: 'Building bundle', lineageSource: 'herdr' },
    { key: 'native-ignore', title: 'Native', status: 'done', cachedSummary: 'skip', lineageSource: 'cli_native' },
  ])
  assert.deepEqual(
    receipts.map((r) => r.key),
    ['blocked-1', 'working-1', 'done-uncached', 'done-cached'],
    'orders blocked -> working -> done and excludes non-herdr entries',
  )
  assert.equal(receipts[0].summary, 'Allow deploy?')
  assert.equal(receipts[1].summary, 'Building bundle')
  assert.equal(receipts[2].summary, '')
  assert.equal(receipts[2].fallbackKind, 'done')
  assert.equal(receipts[3].summary, 'All green.')
  assert.equal(receipts[3].fromCache, true)

  // Hostname / directory / brand-name noise stripping in child.where fallback
  assert.equal(
    childReceipts.cleanChildWhereFallback('gpu-node-01', { hostName: 'gpu-node-01', cwd: '/srv/Corral', title: '视觉检查' }),
    '',
    'pure hostname in where is stripped completely',
  )
  assert.equal(
    childReceipts.cleanChildWhereFallback('gpu-node-01 · Corral · Claude Code', {
      hostName: 'gpu-node-01',
      cwd: '/srv/Corral',
      title: '视觉检查',
      program: 'claude',
    }),
    '',
    'hostname + dir basename + agent brand are all stripped',
  )
  assert.equal(
    childReceipts.cleanChildWhereFallback('gpu-node-01 · Running API schema migration · Codex', {
      hostName: 'gpu-node-01',
      cwd: '/srv/Corral',
      title: '接口单测',
      program: 'codex',
    }),
    'Running API schema migration',
    'real task detail survives noise stripping',
  )
  const denoisedReceipts = childReceipts.buildChildReceipts([
    { key: 'w-host', title: '视觉检查', status: 'working', where: 'gpu-node-01', hostName: 'gpu-node-01', cwd: '/srv/Corral', program: 'claude', lineageSource: 'herdr' },
    { key: 'd-host', title: '接口单测', status: 'done', where: 'gpu-node-01 · Corral · Codex', hostName: 'gpu-node-01', cwd: '/srv/Corral', program: 'codex', lineageSource: 'herdr' },
  ])
  assert.equal(denoisedReceipts[0].summary, '', 'working child with only hostname falls back cleanly')
  assert.equal(denoisedReceipts[0].fallbackKind, 'working')
  assert.equal(denoisedReceipts[1].summary, '', 'done child with only hostname/dir/brand falls back cleanly')
  assert.equal(denoisedReceipts[1].fallbackKind, 'done')
}

// ============================================================================
// Change 08: Cross-host same-name repo matching & launch stage bar
// ============================================================================
{
  assert.equal(newAgentPolicy.extractRepoBasename('/home/u/work/Corral/'), 'Corral')
  assert.equal(newAgentPolicy.extractRepoBasename('~/'), '')
  assert.equal(newAgentPolicy.extractRepoBasename('/'), '')

  assert.equal(newAgentPolicy.stripWorktreeRepoSuffix('Corral-wt-feat1'), 'Corral')
  assert.equal(newAgentPolicy.stripWorktreeRepoSuffix('Corral.wt-2'), 'Corral')
  assert.equal(newAgentPolicy.stripWorktreeRepoSuffix('Corral_worktree_abc'), 'Corral')
  assert.equal(newAgentPolicy.stripWorktreeRepoSuffix('my-app'), 'my-app')

  // Cross-host switch: host B default is /srv/other, but host B has /data/Corral and /data/Corral-wt-fix
  const targetDirs = ['/srv/other', '/data/Corral-wt-fix', '/data/Corral', '/tmp/unrelated']
  const matches = newAgentPolicy.findCrossHostMatchingDirs(
    '/home/dev/projects/Corral-wt-ui',
    targetDirs,
    '/srv/other',
  )
  assert.deepEqual(matches, ['/data/Corral', '/data/Corral-wt-fix'], 'suggests matching repos when default differs')

  // When host B default ALREADY matches repo basename, return [] (no redundant banner)
  assert.deepEqual(
    newAgentPolicy.findCrossHostMatchingDirs('/home/dev/Corral', ['/data/Corral', '/opt/Corral'], '/data/Corral'),
    [],
    'skips suggestion when target host default already matches repo name',
  )
  // When prevDir is home ~/, return []
  assert.deepEqual(newAgentPolicy.findCrossHostMatchingDirs('~/', targetDirs, '/srv/other'), [])

  // Host option quiet dir hint prefers matching repo path on that host, else falls back to host default
  const hintMatch = newAgentPolicy.resolveHostOptionDirHint('/home/a/Corral', ['/srv/x', '/srv/Corral'], '/srv/x')
  assert.deepEqual(hintMatch, { path: '/srv/Corral', matched: true })
  const hintFallback = newAgentPolicy.resolveHostOptionDirHint('/home/a/Unknown', ['/srv/x'], '/srv/x')
  assert.deepEqual(hintFallback, { path: '/srv/x', matched: false })

  // Launch stages: idle -> empty
  assert.deepEqual(
    newAgentPolicy.resolveNewAgentLaunchStages({ busy: false, waitingPreflight: false, checkingUncertain: false, worktree: false, phase: 'idle' }),
    [],
  )
  // Without worktree -> strictly 2 stages (no createWorktree!)
  const noWtStages = newAgentPolicy.resolveNewAgentLaunchStages({
    busy: true,
    worktree: false,
    phase: 'launch',
  })
  assert.deepEqual(
    noWtStages.map((s) => [s.id, s.labelKey, s.state]),
    [
      ['preflight', 'newAgent.stage.checkDir', 'done'],
      ['launch', 'newAgent.stage.startProcess', 'active'],
    ],
  )
  // With worktree -> 3 stages
  const wtStages = newAgentPolicy.resolveNewAgentLaunchStages({
    busy: true,
    worktree: true,
    phase: 'worktree',
  })
  assert.deepEqual(
    wtStages.map((s) => [s.id, s.labelKey, s.state]),
    [
      ['preflight', 'newAgent.stage.checkDir', 'done'],
      ['worktree', 'newAgent.stage.createWorktree', 'active'],
      ['launch', 'newAgent.stage.startProcess', 'pending'],
    ],
  )
  // checkingUncertain -> final stage accurately reports checkingResult
  const uncertainStages = newAgentPolicy.resolveNewAgentLaunchStages({
    busy: true,
    checkingUncertain: true,
    worktree: true,
    phase: 'worktree',
  })
  assert.deepEqual(
    uncertainStages.map((s) => [s.id, s.labelKey, s.state]),
    [
      ['preflight', 'newAgent.stage.checkDir', 'done'],
      ['worktree', 'newAgent.stage.createWorktree', 'done'],
      ['launch', 'newAgent.stage.checkingResult', 'active'],
    ],
  )
}

// ============================================================================
// Change 09: Palette multi-filter chips, diffViewed & storage prefix isolation
// ============================================================================
{
  const ctx = {
    currentHostId: 10,
    currentCwd: '/repo/Corral-wb',
    currentWorktreeMainDir: '/repo/Corral',
    openTabKeys: new Set(['a1', 'a3']),
  }
  const agents = [
    { key: 'a1', hostId: 10, cwd: '/repo/Corral-wb', worktreeMainDir: '/repo/Corral', status: 'idle', isCurrent: true },
    { key: 'a2', hostId: 10, cwd: '/repo/Corral', status: 'blocked' },
    { key: 'a3', hostId: 10, cwd: '/repo/Other', status: 'done', unreadDone: true, isOpen: true },
    { key: 'a4', hostId: 20, cwd: '/repo/Corral', status: 'idle', exitAbnormal: true },
    { key: 'a5', hostId: 10, cwd: '/repo/Corral-wt-2', worktreeMainDir: '/repo/Corral', status: 'blocked', lost: true },
  ]

  // Single chip: current host
  assert.deepEqual(
    paletteLogic.filterPaletteAgents(agents, ['host'], ctx).map((a) => a.key),
    ['a1', 'a2', 'a3', 'a5'],
  )
  // Single chip: current project (matches same worktreeMainDir cluster AND main repo!)
  assert.deepEqual(
    paletteLogic.filterPaletteAgents(agents, ['project'], ctx).map((a) => a.key),
    ['a1', 'a2', 'a4', 'a5'],
  )
  // Combined AND: host + project + needs (ignores lost a5!)
  assert.deepEqual(
    paletteLogic.filterPaletteAgents(agents, new Set(['host', 'project', 'needs']), ctx).map((a) => a.key),
    ['a2'],
  )
  // Combined AND: host + open + needs
  assert.deepEqual(
    paletteLogic.filterPaletteAgents(agents, new Set(['host', 'open', 'needs']), ctx).map((a) => a.key),
    ['a3'],
  )
  // Empty filter returns all
  assert.equal(paletteLogic.filterPaletteAgents(agents, [], ctx).length, 5)
}

{
  // diffViewed fingerprinting, cut/omitted red line, modified detection & LRU capping
  const fullFile = {
    path: 'src/a.ts',
    status: 'M',
    add: 2,
    del: 1,
    hunks: [{ old_start: 10, new_start: 10, lines: [' const x = 1', '-const y = 2', '+const y = 3', '+const z = 4'] }],
  }
  const cutFile = { ...fullFile, path: 'src/cut.ts', cut: true }
  const omittedFile = { ...fullFile, path: 'src/omitted.ts', omitted: true, hunks: undefined }

  assert.equal(diffViewed.canMarkDiffFileViewed(fullFile), true)
  assert.equal(diffViewed.canMarkDiffFileViewed(cutFile), false, 'truncated (cut) file MUST NOT be markable as viewed')
  assert.equal(diffViewed.canMarkDiffFileViewed(omittedFile), false, 'omitted file MUST NOT be markable as viewed')

  const fp1 = diffViewed.computeDiffFileFingerprint(fullFile)
  const fp1Again = diffViewed.computeDiffFileFingerprint({ ...fullFile })
  assert.equal(fp1, fp1Again, 'fingerprint is deterministic')

  const modifiedFile = {
    ...fullFile,
    hunks: [{ old_start: 10, new_start: 10, lines: [' const x = 1', '-const y = 2', '+const y = 99', '+const z = 4'] }],
  }
  const fp2 = diffViewed.computeDiffFileFingerprint(modifiedFile)
  assert.notEqual(fp1, fp2, 'fingerprint changes when diff line changes')

  assert.equal(diffViewed.classifyDiffFileViewedState(fullFile, undefined), 'unviewed')
  assert.equal(diffViewed.classifyDiffFileViewedState(fullFile, fp1), 'viewed')
  assert.equal(diffViewed.classifyDiffFileViewedState(modifiedFile, fp1), 'modified')

  // Store refuses to persist cut/omitted files and enforces per-scope + total-scope caps
  let tick = 100
  const mem = new Map()
  const fakeStorage = {
    get: (k) => (mem.has(k) ? mem.get(k) : null),
    set: (k, v) => mem.set(k, v),
    remove: (k) => mem.delete(k),
    keys: (prefix) => [...mem.keys()].filter((k) => k.startsWith(prefix)),
  }
  const store = diffViewed.createDiffViewedStore(fakeStorage, { maxScopes: 2, maxFilesPerScope: 2, now: () => ++tick })
  const s1 = diffViewed.diffViewedScopeKey('sess1', 'p1', 'work')
  const s2 = diffViewed.diffViewedScopeKey('sess2', 'p1', 'work')
  const s3 = diffViewed.diffViewedScopeKey('sess3', 'p1', 'work')

  // Attempting to mark cut/omitted file does NOT store anything
  store.markViewed(s1, cutFile)
  store.markViewed(s1, omittedFile)
  assert.deepEqual(store.load(s1), {}, 'store blocks persisting cut/omitted files')

  // Marking valid files persists and caps at maxFilesPerScope=2
  store.markViewed(s1, { ...fullFile, path: 'f1.ts' })
  store.markViewed(s1, { ...fullFile, path: 'f2.ts' })
  store.markViewed(s1, { ...fullFile, path: 'f3.ts' })
  const loadedS1 = store.load(s1)
  assert.deepEqual(Object.keys(loadedS1), ['f2.ts', 'f3.ts'], 'enforces maxFilesPerScope LRU cap')

  // Unmarking removes file
  store.unmarkViewed(s1, 'f2.ts')
  assert.deepEqual(Object.keys(store.load(s1)), ['f3.ts'])

  // Scope LRU eviction when exceeding maxScopes=2
  store.markViewed(s2, fullFile)
  store.markViewed(s3, fullFile)
  const scopeKeys = fakeStorage
    .keys(diffViewed.DIFF_VIEWED_PREFIX)
    .filter((k) => !k.endsWith('__index__'))
  assert.equal(scopeKeys.length, 2, 'evicts oldest scope past maxScopes')
  assert.equal(mem.has(s1), false, 'oldest scope s1 evicted')
  assert.equal(mem.has(s2), true)
  assert.equal(mem.has(s3), true)
}

{
  // storage.ts prefix registration & logout/user-switch cleanup
  assert.ok(
    storageMod.USER_DATA_LOCAL_PREFIXES.includes('corral.diffViewed.'),
    'storage.ts registers corral.diffViewed. in USER_DATA_LOCAL_PREFIXES',
  )
  storageMod.setStorageUser(101)
  const scopeKey = diffViewed.diffViewedScopeKey('sA', 'p1', 'work')
  const fullFile = { path: 'src/x.ts', status: 'M', add: 1, del: 0, hunks: [{ old_start: 1, new_start: 1, lines: ['+hi'] }] }
  diffViewed.diffViewedStore.markViewed(scopeKey, fullFile)
  assert.ok(diffViewed.diffViewedStore.load(scopeKey)['src/x.ts'], 'saved under user 101')

  // Switching to user 202 isolates user 101 data
  storageMod.setStorageUser(202)
  assert.deepEqual(diffViewed.diffViewedStore.load(scopeKey), {}, 'isolated for user 202')

  // Clearing user storage wipes both user-scoped and legacy unscoped diffViewed records
  storageMod.setStorageUser(101)
  globalThis.localStorage.setItem('corral.diffViewed.legacy:pane:work', '{"v":1,"updatedAt":1,"files":{"a.ts":"123"}}')
  assert.ok(diffViewed.diffViewedStore.load(scopeKey)['src/x.ts'], 'still present for user 101 before logout')
  await storageMod.clearUserStorage()
  assert.deepEqual(diffViewed.diffViewedStore.load(scopeKey), {}, 'cleared user-scoped diffViewed on logout')
  assert.equal(
    globalThis.localStorage.getItem('corral.diffViewed.legacy:pane:work'),
    null,
    'cleared legacy unscoped corral.diffViewed.* key on logout',
  )
}

console.log('workbench batch 3 tests: ok')
