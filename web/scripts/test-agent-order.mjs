import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

const srcPath = fileURLToPath(new URL('../src/terminal/agentOrder.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const mod = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
const {
  buildAgentGroups,
  childProgressOf,
  isFoldableIdleChild,
  listOrder,
  normalizeProjectPath,
  projectLabels,
  reorderPinned,
  rowFailedOf,
  splitIdleChildEntries,
  splitIdleChildren,
  visibleNavEntries,
  visibleNestedChildKeys,
} = mod

function row(partial) {
  return {
    where: '',
    status: 'idle',
    current: false,
    onPick: () => {},
    ...partial,
  }
}

// 1. Path normalization & disambiguation
assert.equal(normalizeProjectPath('/home/ihainan/'), '~')
assert.equal(normalizeProjectPath('/Users/alice'), '~')
assert.equal(normalizeProjectPath('/work/corral/'), '/work/corral')
assert.equal(normalizeProjectPath(''), '')

const labels = projectLabels(['/work/a/web', '/work/b/web', '/work/corral', '~'])
assert.equal(labels.get('/work/a/web'), 'a/web')
assert.equal(labels.get('/work/b/web'), 'b/web')
assert.equal(labels.get('/work/corral'), 'corral')
assert.equal(labels.get('~'), '~')

// 2. Pinned order: fixed vs recent/smart/name
{
  const rows = [
    row({ key: 'p1', title: 'Beta', pinned: 0, status: 'idle', since: 100 }),
    row({ key: 'p2', title: 'Alpha', pinned: 1, status: 'blocked', since: 50 }),
    row({ key: 'p3', title: 'Gamma', pinned: 2, status: 'idle', since: 300 }),
  ]
  assert.deepEqual(listOrder(rows, { group: 'status', sort: 'recent', pinFixed: false }).map((r) => r.key), ['p3', 'p1', 'p2'])
  assert.deepEqual(listOrder(rows, { group: 'status', sort: 'smart', pinFixed: false }).map((r) => r.key), ['p2', 'p3', 'p1'])
  assert.deepEqual(listOrder(rows, { group: 'status', sort: 'name', pinFixed: false }).map((r) => r.key), ['p2', 'p1', 'p3'])
  assert.deepEqual(listOrder(rows, { group: 'status', sort: 'recent', pinFixed: true }).map((r) => r.key), ['p1', 'p2', 'p3'])
  assert.deepEqual(listOrder(rows, { group: 'status', sort: 'smart', pinFixed: true }).map((r) => r.key), ['p1', 'p2', 'p3'])
}

// 3. Project grouping + group-level sorting + top blocked safety
{
  const rows = [
    row({ key: 'pin', title: 'Pinned', pinned: 0, status: 'idle', since: 10, projectKey: '/p/alpha' }),
    row({ key: 'wait', title: 'Needs Approval', status: 'blocked', since: 20, projectKey: '/p/zebra' }),
    row({ key: 'w1', title: 'Z-Work', status: 'working', since: 100, projectKey: '/p/alpha' }),
    row({ key: 'i1', title: 'A-Idle', status: 'idle', since: 500, projectKey: '/p/beta' }),
    row({ key: 'i2', title: 'B-Idle', status: 'idle', since: 200, projectKey: '/p/alpha' }),
    row({ key: 'none', title: 'No CWD', status: 'idle', since: 900 }),
  ]

  const byRecent = buildAgentGroups(rows, { group: 'project', sort: 'recent' })
  assert.deepEqual(byRecent.map((g) => g.label ?? g.labelKey), ['convo.group.pinned', 'convo.group.todo', 'beta', 'alpha', 'convo.group.other'])
  assert.equal(byRecent[0].collapsible, true)
  assert.equal(byRecent[0].tree, undefined)
  assert.equal(byRecent[1].collapsible, false)
  assert.equal(byRecent[2].collapsible, true)
  assert.equal(byRecent[2].tree, true)
  assert.equal(byRecent.find((g) => g.label === 'alpha').workingCount, 1)
  assert.deepEqual(byRecent.find((g) => g.label === 'alpha').rows.map((r) => r.key), ['i2', 'w1'])

  const bySmart = buildAgentGroups(rows, { group: 'project', sort: 'smart' })
  assert.deepEqual(bySmart.map((g) => g.label ?? g.labelKey), ['convo.group.pinned', 'convo.group.todo', 'alpha', 'beta', 'convo.group.other'])
  assert.deepEqual(bySmart.find((g) => g.label === 'alpha').rows.map((r) => r.key), ['w1', 'i2'])

  const byName = buildAgentGroups(rows, { group: 'project', sort: 'name' })
  assert.deepEqual(byName.map((g) => g.label ?? g.labelKey), ['convo.group.pinned', 'convo.group.todo', 'alpha', 'beta', 'convo.group.other'])
  assert.deepEqual(byName.find((g) => g.label === 'alpha').rows.map((r) => r.key), ['i2', 'w1'])
}

// 4. Host & session grouping
{
  const rows = [
    row({ key: 'a', title: 'A', status: 'idle', since: 100, sessionGroup: '101 · herdr · 1' }),
    row({ key: 'b', title: 'B', status: 'idle', since: 300, sessionGroup: '101 · herdr · 3' }),
    row({ key: 'c', title: 'C', status: 'idle', since: 200, sessionGroup: '101 · herdr · 1' }),
  ]
  const recent = buildAgentGroups(rows, { group: 'session', sort: 'recent' })
  assert.deepEqual(recent.map((g) => g.label), ['101 · herdr · 3', '101 · herdr · 1'])

  const byName = buildAgentGroups(rows, { group: 'session', sort: 'name' })
  assert.deepEqual(byName.map((g) => g.label), ['101 · herdr · 1', '101 · herdr · 3'])
  assert.deepEqual(listOrder(rows, { group: 'session', sort: 'name' }).map((r) => r.key), ['a', 'c', 'b'])
}

// 5. Pinned manual reorder preserving offline pins
{
  const pins = ['offline-1', 'a', 'offline-2', 'b', 'c']
  const visible = new Set(['a', 'b', 'c'])
  assert.deepEqual(reorderPinned(pins, 'c', visible, 'top'), ['offline-1', 'c', 'offline-2', 'a', 'b'])
  assert.deepEqual(reorderPinned(pins, 'b', visible, 'up'), ['offline-1', 'b', 'offline-2', 'a', 'c'])
  assert.deepEqual(reorderPinned(pins, 'a', visible, 'down'), ['offline-1', 'b', 'offline-2', 'a', 'c'])
  assert.equal(reorderPinned(pins, 'a', visible, 'up'), null)
  assert.equal(reorderPinned(pins, 'c', visible, 'down'), null)
}

// 6. Parent-child lineage nesting in Status mode + depth-1 cap + blocked safety + opt-out
{
  const rows = [
    row({ key: 'p', title: 'Orchestrator', status: 'idle', since: 100 }),
    row({ key: 'c1', title: 'Worker 1', status: 'working', since: 300, parentKey: 'p' }),
    row({ key: 'c2', title: 'Grandchild', status: 'idle', since: 250, parentKey: 'c1' }),
    row({ key: 'c3', title: 'Needs Approval Child', status: 'blocked', since: 400, parentKey: 'p' }),
    row({ key: 'solo', title: 'Solo Idle', status: 'idle', since: 200 }),
  ]

  const nested = buildAgentGroups(rows, { group: 'status', sort: 'recent', nestChildren: true })
  // Any blocked member pulls its entire parent-child tree into uncollapsible todo so
  // the subagent stays attached to its parent instead of being detached.
  assert.deepEqual(nested.map((g) => g.kind), ['todo', 'idle'])
  assert.equal(nested[0].collapsible, false)
  assert.deepEqual(nested[0].rows.map((r) => r.key), ['p', 'c3', 'c1', 'c2'])
  assert.equal(nested[0].rows[0].nestDepth, 0)
  assert.deepEqual(nested[0].rows[0].childKeys, ['c3', 'c1', 'c2'])
  assert.equal(nested[0].rows[1].nestDepth, 1)
  assert.equal(nested[0].rows[1].nestedParentKey, 'p')
  assert.equal(nested[0].rows[1].viaParentTitle, undefined)
  assert.equal(nested[0].rows[2].nestDepth, 1)
  assert.equal(nested[0].rows[2].nestedParentKey, 'p')
  assert.equal(nested[0].rows[3].nestDepth, 1)
  assert.equal(nested[0].rows[3].nestedParentKey, 'p')
  assert.equal(nested[0].rows[3].viaParentTitle, 'Worker 1')
  assert.deepEqual(nested[1].rows.map((r) => r.key), ['solo'])

  // Collapsed parent hides non-current non-blocked children in listOrder,
  // while keeping live-blocked (c3) and current (c2) children visible under p.
  const withCurrentKid = rows.map((r) => (r.key === 'c2' ? { ...r, current: true } : r))
  assert.deepEqual(
    listOrder(withCurrentKid, { group: 'status', sort: 'recent', nestChildren: true, collapsedParents: ['p'] }).map((r) => r.key),
    ['p', 'c3', 'c2', 'solo'],
  )

  // Opt-out (nestChildren: false) restores completely flat grouping.
  const flat = buildAgentGroups(rows, { group: 'status', sort: 'recent', nestChildren: false })
  assert.deepEqual(flat.map((g) => g.kind), ['todo', 'working', 'idle'])
  assert.deepEqual(flat[1].rows.map((r) => r.key), ['c1'])
  assert.deepEqual(flat[2].rows.map((r) => r.key), ['c2', 'solo', 'p'])
}

// 7. Cross-bucket edge cutting BEFORE forest flattening in Project mode
{
  // A(proj X) -> B(proj Y) -> C(proj Y): edge A->B is cut first so C nests cleanly under B in proj Y!
  const rows = [
    row({ key: 'a', title: 'Root X', status: 'idle', since: 100, projectKey: '/repo/x' }),
    row({ key: 'b', title: 'Child Y', status: 'idle', since: 200, projectKey: '/repo/y', parentKey: 'a' }),
    row({ key: 'c', title: 'Grandchild Y', status: 'idle', since: 300, projectKey: '/repo/y', parentKey: 'b' }),
  ]
  const groups = buildAgentGroups(rows, { group: 'project', sort: 'recent', nestChildren: true })
  const grpY = groups.find((g) => g.label === 'y')
  assert.ok(grpY)
  assert.deepEqual(grpY.rows.map((r) => r.key), ['b', 'c'])
  assert.equal(grpY.rows[0].nestDepth, 0)
  assert.equal(grpY.rows[0].crossParentTitle, 'Root X')
  assert.deepEqual(grpY.rows[0].childKeys, ['c'])
  assert.equal(grpY.rows[1].nestDepth, 1)
  assert.equal(grpY.rows[1].nestedParentKey, 'b')
  assert.equal(grpY.rows[1].viaParentTitle, undefined)
}

// 8. Real-time liveStatus overrides frozen placeAs for blocked approval safety
{
  const rows = [
    row({
      key: 'cur',
      title: 'Current Now Blocked',
      status: 'blocked',
      current: true,
      placeAs: { status: 'idle', since: 100 },
      since: 500,
    }),
    row({ key: 'other', title: 'Other Idle', status: 'idle', since: 200 }),
  ]
  const ordered = listOrder(rows, { group: 'project', sort: 'recent', nestChildren: true })
  assert.equal(ordered[0].key, 'cur')
  const groups = buildAgentGroups(rows.map(mod.asHeld), { group: 'project', sort: 'recent', nestChildren: true })
  assert.equal(groups[0].kind, 'todo')
  assert.equal(groups[0].collapsible, false)
  assert.equal(groups[0].rows[0].key, 'cur')
}

// 9. Missing parent promotes child cleanly; cycles break cleanly without infinite loops
{
  const rows = [
    row({ key: 'orphan', title: 'Orphan', status: 'idle', since: 100, parentKey: 'missing' }),
    row({ key: 'cyc1', title: 'Cyc 1', status: 'idle', since: 200, parentKey: 'cyc2' }),
    row({ key: 'cyc2', title: 'Cyc 2', status: 'idle', since: 150, parentKey: 'cyc1' }),
  ]
  const groups = buildAgentGroups(rows, { group: 'status', sort: 'recent', nestChildren: true })
  const keys = groups.flatMap((g) => g.rows.map((r) => r.key))
  assert.deepEqual(keys.sort(), ['cyc1', 'cyc2', 'orphan'])
}

// 10. Pinned parent nests ALL unpinned descendants (including live-blocked) directly inside Pinned
{
  const rows = [
    row({ key: 'pinA', title: 'Model Hub CYY', pinned: 0, status: 'idle', since: 200, projectKey: '/repo/ai' }),
    row({ key: 'pinB', title: 'Other Pin', pinned: 1, status: 'idle', since: 300, projectKey: '/repo/ai' }),
    row({ key: 'sub1', title: 'antigravity', status: 'idle', since: 250, projectKey: '/repo/ai', parentKey: 'pinA' }),
    row({ key: 'sub2', title: 'grandchild', status: 'working', since: 260, projectKey: '/repo/other', parentKey: 'sub1' }),
    row({ key: 'subBlocked', title: 'Blocked Sub', status: 'blocked', since: 400, projectKey: '/repo/ai', parentKey: 'pinA' }),
    row({ key: 'other', title: 'Standalone', status: 'idle', since: 100, projectKey: '/repo/ai' }),
  ]

  for (const group of ['status', 'project', 'session']) {
    const groups = buildAgentGroups(rows, { group, sort: 'recent', pinFixed: true, nestChildren: true })
    const pinnedGrp = groups.find((g) => g.kind === 'pinned')
    const todoGrp = groups.find((g) => g.kind === 'todo')
    assert.ok(pinnedGrp, `mode=${group}`)
    // Blocked child stays nested at the top of its pinned parent's subtree instead of
    // being detached into todo (collapsed UI surfaces live-blocked children in place).
    assert.equal(todoGrp, undefined, `mode=${group}`)
    assert.equal(pinnedGrp.blockedCount, 1, `mode=${group}`)
    // pinA stays first (pinFixed), with subBlocked at top of its subtree, then sub1, sub2 (stable creation order), then pinB.
    assert.deepEqual(pinnedGrp.rows.map((r) => r.key), ['pinA', 'subBlocked', 'sub1', 'sub2', 'pinB'])
    assert.deepEqual(pinnedGrp.rows[0].childKeys, ['subBlocked', 'sub1', 'sub2'])
    assert.equal(pinnedGrp.rows[1].nestDepth, 1)
    assert.equal(pinnedGrp.rows[1].nestedParentKey, 'pinA')
    assert.equal(pinnedGrp.rows[1].viaParentTitle, undefined)
    assert.equal(pinnedGrp.rows[2].nestDepth, 1)
    assert.equal(pinnedGrp.rows[2].nestedParentKey, 'pinA')
    assert.equal(pinnedGrp.rows[2].viaParentTitle, undefined)
    assert.equal(pinnedGrp.rows[3].nestDepth, 1)
    assert.equal(pinnedGrp.rows[3].nestedParentKey, 'pinA')
    assert.equal(pinnedGrp.rows[3].viaParentTitle, 'antigravity')
    // Descendants must NOT be duplicated in any other group.
    const allKeys = groups.flatMap((g) => g.rows.map((r) => r.key))
    assert.equal(allKeys.length, new Set(allKeys).size)
  }
}

// 11. visibleNestedChildKeys: "Unlink from parent" is only offered when visually nested under a parent
{
  const rows = [
    row({ key: 'p', title: 'Parent', status: 'idle', since: 200, projectKey: '/repo/a' }),
    row({ key: 'nested', title: 'Nested Child', status: 'working', since: 300, projectKey: '/repo/a', parentKey: 'p' }),
    row({ key: 'pinnedChild', title: 'Pinned Child', pinned: 0, status: 'done', since: 350, projectKey: '/repo/a', parentKey: 'p' }),
    row({ key: 'orphan', title: 'Orphan Top-Level', status: 'done', since: 400, projectKey: '/repo/a', parentKey: 'closed-parent' }),
    row({ key: 'otherProj', title: 'Other Project Child', status: 'blocked', since: 450, projectKey: '/repo/b', parentKey: 'p' }),
  ]

  // Status mode with nesting: nested and otherProj sit under p; pinnedChild (top-level in Pinned) and orphan (missing parent, top-level in For you) are NOT nested.
  const statusNested = visibleNestedChildKeys(rows, { group: 'status', sort: 'recent', nestChildren: true })
  assert.equal(statusNested.has('nested'), true)
  assert.equal(statusNested.has('otherProj'), true)
  assert.equal(statusNested.has('pinnedChild'), false)
  assert.equal(statusNested.has('orphan'), false)
  assert.equal(statusNested.has('p'), false)

  // Project mode with nesting: otherProj is promoted to top-level For you (different project bucket), so it is NOT nested; nested stays under p in /repo/a.
  const projNested = visibleNestedChildKeys(rows, { group: 'project', sort: 'recent', nestChildren: true })
  assert.equal(projNested.has('nested'), true)
  assert.equal(projNested.has('otherProj'), false)
  assert.equal(projNested.has('pinnedChild'), false)
  assert.equal(projNested.has('orphan'), false)

  // Flat mode (nestChildren: false): NO row is visually nested.
  const flatNested = visibleNestedChildKeys(rows, { group: 'status', sort: 'recent', nestChildren: false })
  assert.equal(flatNested.size, 0)

  // Search filter excluding the parent promotes matching child to top level -> NOT nested.
  const filteredOnlyChild = visibleNestedChildKeys(rows.filter((r) => r.key === 'nested'), { group: 'status', sort: 'recent', nestChildren: true })
  assert.equal(filteredOnlyChild.size, 0)
}

// 12. Subagent completion does NOT pull parent tree into "For you" or increment doneCount
// (while subagent blocked still does), consistently in both nested and flat modes.
{
  const rows = [
    row({ key: 'parent', title: 'Main Orchestrator', status: 'idle', since: 100, projectKey: '/repo/a' }),
    row({ key: 'childDone', title: 'Finished Subagent', status: 'done', since: 300, projectKey: '/repo/a', parentKey: 'parent' }),
    row({ key: 'topDone', title: 'Finished Top-Level', status: 'done', since: 200, projectKey: '/repo/b' }),
  ]

  // Nested Status mode: parent + childDone stay in idle (NOT todo); only topDone is in todo.
  const nested = buildAgentGroups(rows, { group: 'status', sort: 'recent', nestChildren: true })
  const todoNested = nested.find((g) => g.kind === 'todo')
  const idleNested = nested.find((g) => g.kind === 'idle')
  assert.ok(todoNested)
  assert.ok(idleNested)
  assert.deepEqual(todoNested.rows.map((r) => r.key), ['topDone'])
  assert.equal(todoNested.doneCount, 1)
  assert.deepEqual(idleNested.rows.map((r) => r.key), ['parent', 'childDone'])
  assert.equal(idleNested.doneCount, 0)

  // Flat Status mode: childDone is also excluded from todo and doneCount.
  const flat = buildAgentGroups(rows, { group: 'status', sort: 'recent', nestChildren: false })
  const todoFlat = flat.find((g) => g.kind === 'todo')
  const idleFlat = flat.find((g) => g.kind === 'idle')
  assert.deepEqual(todoFlat.rows.map((r) => r.key), ['topDone'])
  assert.equal(todoFlat.doneCount, 1)
  assert.deepEqual(idleFlat.rows.map((r) => r.key), ['childDone', 'parent'])
  assert.equal(idleFlat.doneCount, 0)

  // Project mode: group doneCount also ignores subagent completion.
  const proj = buildAgentGroups(rows, { group: 'project', sort: 'recent', nestChildren: true })
  assert.equal(proj.find((g) => g.label === 'a').doneCount, 0)
  assert.equal(proj.find((g) => g.label === 'b').doneCount, 1)

  // Fix #10: Search filtering out the parent MUST still recognize childDone as
  // a live subagent (via allKeys) and NOT move it to todo or increment doneCount.
  const allKeys = rows.map((r) => r.key)
  const searchedOnlyChild = [rows[1]] // only childDone matched search
  for (const nestChildren of [true, false]) {
    const filteredGroups = buildAgentGroups(searchedOnlyChild, { group: 'status', sort: 'recent', nestChildren, allKeys })
    assert.equal(filteredGroups.find((g) => g.kind === 'todo'), undefined, `search nest=${nestChildren} must not put childDone in todo`)
    const idleGrp = filteredGroups.find((g) => g.kind === 'idle')
    assert.ok(idleGrp, `search nest=${nestChildren} should place childDone in idle`)
    assert.equal(idleGrp.doneCount, 0, `search nest=${nestChildren} doneCount must stay 0`)
  }
  const projFiltered = buildAgentGroups(searchedOnlyChild, { group: 'project', sort: 'recent', nestChildren: true, allKeys })
  assert.equal(projFiltered.find((g) => g.label === 'a').doneCount, 0)
}

// 13. fix6_stable_child_tiebreak_when_createdAt_equal_or_missing
{
  // Repro from browser acceptance: 6 children recorded with identical createdAt (1000)
  // while upstream listAgents pre-sorts working rows ahead of idle rows on each poll.
  const wave1 = [
    row({ key: 'p', title: 'Parent', status: 'idle', since: 100 }),
    row({ key: 'c2', title: 'C2', status: 'working', since: 500, parentKey: 'p', createdAt: 1000 }),
    row({ key: 'c1', title: 'C1', status: 'idle', since: 400, parentKey: 'p', createdAt: 1000 }),
    row({ key: 'c4', title: 'C4', status: 'idle', since: 300, parentKey: 'p', createdAt: 1000 }),
    row({ key: 'c3', title: 'C3', status: 'idle', since: 200, parentKey: 'p', createdAt: 1000 }),
  ]
  // Next poll: c1 starts working and c2 becomes idle, so upstream puts c1 ahead of c2.
  const wave2 = [
    row({ key: 'p', title: 'Parent', status: 'idle', since: 100 }),
    row({ key: 'c1', title: 'C1', status: 'working', since: 600, parentKey: 'p', createdAt: 1000 }),
    row({ key: 'c2', title: 'C2', status: 'idle', since: 550, parentKey: 'p', createdAt: 1000 }),
    row({ key: 'c3', title: 'C3', status: 'idle', since: 200, parentKey: 'p', createdAt: 1000 }),
    row({ key: 'c4', title: 'C4', status: 'idle', since: 300, parentKey: 'p', createdAt: 1000 }),
  ]
  const g1 = buildAgentGroups(wave1, { group: 'status', sort: 'recent', nestChildren: true })
  const g2 = buildAgentGroups(wave2, { group: 'status', sort: 'recent', nestChildren: true })
  assert.deepEqual(g1[0].rows.map((r) => r.key), ['p', 'c1', 'c2', 'c3', 'c4'])
  assert.deepEqual(g2[0].rows.map((r) => r.key), ['p', 'c1', 'c2', 'c3', 'c4'])

  // Same guarantee when createdAt is missing on all children.
  const noTs1 = wave1.map((r) => ({ ...r, createdAt: undefined }))
  const noTs2 = wave2.map((r) => ({ ...r, createdAt: undefined }))
  assert.deepEqual(
    buildAgentGroups(noTs1, { group: 'status', sort: 'recent', nestChildren: true })[0].rows.map((r) => r.key),
    ['p', 'c1', 'c2', 'c3', 'c4'],
  )
  assert.deepEqual(
    buildAgentGroups(noTs2, { group: 'status', sort: 'recent', nestChildren: true })[0].rows.map((r) => r.key),
    ['p', 'c1', 'c2', 'c3', 'c4'],
  )
}

// 14. fix7_failed_child_preserved_after_read
{
  // Backend/poller failure tag stays attached when status transitions from done -> idle after read.
  assert.equal(rowFailedOf({ a: { failed: 'rate_limit' } }, 'done'), 'rate_limit')
  assert.equal(rowFailedOf({ a: { failed: 'rate_limit' } }, 'idle'), 'rate_limit')
  assert.equal(rowFailedOf({ a: { failed: 'rate_limit' } }, 'working'), undefined)

  const readFailed = row({ key: 'f1', title: 'Read Failed', status: 'idle', failed: 'rate_limit', parentKey: 'p', createdAt: 10 })
  const idleKids = [
    row({ key: 'i1', title: 'Idle 1', status: 'idle', parentKey: 'p', createdAt: 20 }),
    row({ key: 'i2', title: 'Idle 2', status: 'idle', parentKey: 'p', createdAt: 30 }),
    row({ key: 'i3', title: 'Idle 3', status: 'idle', parentKey: 'p', createdAt: 40 }),
  ]
  // Progress MUST NOT count readFailed as completed: 3 idle done out of 4 total.
  assert.deepEqual(childProgressOf([readFailed, ...idleKids], 0), { done: 3, total: 4 })
  // Read failed child MUST NOT be foldable into idle children.
  assert.equal(isFoldableIdleChild(readFailed), false)
  const sp = splitIdleChildren([readFailed, ...idleKids], false)
  assert.deepEqual(sp.visible.map((r) => r.key), ['f1', 'i2', 'i3'])
  assert.deepEqual(sp.folded.map((r) => r.key), ['i1'])
}

// 15. fix8_inSplit_child_never_folded_or_hidden
{
  // When splitKid is among the newest 2 idle children, it counts toward the
  // IDLE_CHILDREN_KEEP pool so switching current/inSplit never unfolds older siblings.
  const rowsNewest = [
    row({ key: 'p', title: 'Parent', status: 'idle', since: 100 }),
    row({ key: 'i1', title: 'Idle 1', status: 'idle', since: 200, parentKey: 'p', createdAt: 10 }),
    row({ key: 'i2', title: 'Idle 2', status: 'idle', since: 210, parentKey: 'p', createdAt: 20 }),
    row({ key: 'i3', title: 'Idle 3', status: 'idle', since: 220, parentKey: 'p', createdAt: 30 }),
    row({ key: 'splitKid', title: 'Right Split Child', status: 'idle', inSplit: true, since: 230, parentKey: 'p', createdAt: 40 }),
  ]

  assert.equal(isFoldableIdleChild(rowsNewest[4]), false)
  const spNewest = splitIdleChildren(rowsNewest.slice(1), false)
  assert.deepEqual(spNewest.visible.map((r) => r.key), ['i3', 'splitKid'])
  assert.deepEqual(spNewest.folded.map((r) => r.key), ['i1', 'i2'])

  // When splitKid is older than the newest 2 idle children, it is still never folded or hidden.
  const rowsOldest = [
    row({ key: 'p', title: 'Parent', status: 'idle', since: 100 }),
    row({ key: 'splitKid', title: 'Right Split Child', status: 'idle', inSplit: true, since: 150, parentKey: 'p', createdAt: 5 }),
    row({ key: 'i1', title: 'Idle 1', status: 'idle', since: 200, parentKey: 'p', createdAt: 10 }),
    row({ key: 'i2', title: 'Idle 2', status: 'idle', since: 210, parentKey: 'p', createdAt: 20 }),
    row({ key: 'i3', title: 'Idle 3', status: 'idle', since: 220, parentKey: 'p', createdAt: 30 }),
  ]
  const spOldest = splitIdleChildren(rowsOldest.slice(1), false)
  assert.deepEqual(spOldest.visible.map((r) => r.key), ['splitKid', 'i2', 'i3'])
  assert.deepEqual(spOldest.folded.map((r) => r.key), ['i1'])

  // Expanded parent with idle folding: splitKid remains in listOrder and visibleNavEntries.
  assert.deepEqual(
    listOrder(rowsOldest, { group: 'status', sort: 'recent', nestChildren: true }).map((r) => r.key),
    ['p', 'splitKid', 'i2', 'i3'],
  )
  const nav = visibleNavEntries(rowsOldest, { group: 'status', sort: 'recent', nestChildren: true })
  assert.deepEqual(
    nav.map((e) => (e.kind === 'row' ? e.key : `fold:${e.count}`)),
    ['p', 'splitKid', 'i2', 'i3', 'fold:1'],
  )

  // Collapsed parent: splitKid stays visible just like current.
  assert.deepEqual(
    listOrder(rowsNewest, { group: 'status', sort: 'recent', nestChildren: true, collapsedParents: ['p'] }).map((r) => r.key),
    ['p', 'splitKid'],
  )
}

// 16. Clicking a visible idle child must not unfold folded siblings or alter the fold count.
{
  const makeKids = (currentKey) => [
    row({ key: 'c1', title: 'Newest Idle', status: 'idle', since: 300, parentKey: 'p', createdAt: 10, current: currentKey === 'c1' }),
    row({ key: 'c2', title: 'Second Idle', status: 'idle', since: 200, parentKey: 'p', createdAt: 20, current: currentKey === 'c2' }),
    row({ key: 'c3', title: 'Oldest Idle', status: 'idle', since: 100, parentKey: 'p', createdAt: 30, current: currentKey === 'c3' }),
  ]
  const base = splitIdleChildren(makeKids(null), false)
  const clickC1 = splitIdleChildren(makeKids('c1'), false)
  const clickC2 = splitIdleChildren(makeKids('c2'), false)
  assert.deepEqual(base.visible.map((r) => r.key), ['c1', 'c2'])
  assert.deepEqual(base.folded.map((r) => r.key), ['c3'])
  assert.deepEqual(clickC1.visible.map((r) => r.key), ['c1', 'c2'])
  assert.deepEqual(clickC1.folded.map((r) => r.key), ['c3'])
  assert.deepEqual(clickC2.visible.map((r) => r.key), ['c1', 'c2'])
  assert.deepEqual(clickC2.folded.map((r) => r.key), ['c3'])
  // Same stability for unified splitIdleChildEntries (mixed subagents + ended commands).
  const entriesBase = makeKids(null).map((r) => ({ kind: 'row', row: r }))
  const entriesClickC1 = makeKids('c1').map((r) => ({ kind: 'row', row: r }))
  assert.equal(splitIdleChildEntries(entriesBase, false).foldedCount, 1)
  assert.equal(splitIdleChildEntries(entriesClickC1, false).foldedCount, 1)
  assert.deepEqual(
    splitIdleChildEntries(entriesClickC1, false).visible.map((e) => e.row.key),
    ['c1', 'c2'],
  )
  // Opening the folded oldest child keeps it visible without hiding c1/c2.
  const clickC3 = splitIdleChildren(makeKids('c3'), false)
  assert.deepEqual(clickC3.visible.map((r) => r.key), ['c1', 'c2', 'c3'])
  assert.deepEqual(clickC3.folded.map((r) => r.key), [])
}

console.log('agentOrder: all tests passed')
