import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

const policySrc = readSrc('../src/terminal/agentTabPolicy.ts')
const { outputText } = ts.transpileModule(policySrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const {
  activateTabInWorkspace,
  canSplitViewport,
  clampSplitRatio,
  closeAgentInWorkspace,
  closeTabsInWorkspace,
  createEmptyWorkspace,
  deserializeWorkspace,
  flattenWorkspaceTabs,
  focusGroupInWorkspace,
  getActiveSplitRatio,
  getFocusedGroup,
  getFocusedTab,
  getVisibleGroups,
  mergeGroupsInWorkspace,
  migrateWorkspaceKey,
  moveTabInWorkspace,
  moveTabToOtherGroup,
  normalizeWorkspace,
  openAgentInSplit,
  openAgentInWorkspace,
  pinTabByKeyInWorkspace,
  pinTabInWorkspace,
  resolveSplitEdgeZone,
  serializeWorkspace,
  setSplitDirectionInWorkspace,
  setSplitRatioInWorkspace,
  splitAgentTab,
  swapGroupsInWorkspace,
  unpinTabInWorkspace,
} = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)

const makeSeq = (prefix) => {
  let n = 0
  return () => `${prefix}${++n}`
}

// ============================================================================
// 1. Splitting a tab right ('row') and down ('col')
// ============================================================================
{
  const ws = {
    groups: [
      {
        id: 'g1',
        tabs: [
          { id: 't1', key: '1||p1', s: 's1', pane: 'p1' },
          { id: 't2', key: '1||p2', s: 's1', pane: 'p2', preview: true },
          { id: 't3', key: '1||p3', s: 's1', pane: 'p3' },
        ],
        front: 't2',
      },
    ],
    focusedGroupId: 'g1',
    direction: 'row',
    ratioRow: 50,
    ratioCol: 50,
  }

  // Split right moves t2 into a new group, pins it, focuses the new group, and
  // advances g1's front to the adjacent tab (t3).
  const r = splitAgentTab(ws, 't2', 'row', () => 'g2')
  assert.equal(r.changed, true)
  assert.equal(r.state.direction, 'row')
  assert.equal(r.state.groups.length, 2)
  assert.equal(r.state.focusedGroupId, 'g2')
  assert.deepEqual(r.state.groups[0].tabs.map((x) => x.id), ['t1', 't3'])
  assert.equal(r.state.groups[0].front, 't3')
  assert.deepEqual(r.state.groups[1].tabs.map((x) => x.id), ['t2'])
  assert.equal(r.state.groups[1].front, 't2')
  assert.equal('preview' in r.state.groups[1].tabs[0], false, 'splitting a preview tab pins it')

  // Split down sets direction to 'col'.
  const c = splitAgentTab(ws, 't1', 'col', () => 'g2')
  assert.equal(c.changed, true)
  assert.equal(c.state.direction, 'col')
  assert.equal(c.state.groups[0].front, 't2')
  assert.equal(c.state.groups[1].front, 't1')

  // Phase 1 max 2 groups: splitting again when 2 groups exist is a no-op.
  const third = splitAgentTab(r.state, 't1', 'col', () => 'g3')
  assert.equal(third.changed, false)
  assert.equal(third.state.groups.length, 2)

  // Cannot split when only 1 tab exists in the single group (would leave group 1 empty).
  const singleTabWs = {
    ...createEmptyWorkspace('g1'),
    groups: [{ id: 'g1', tabs: [{ id: 't1', key: '1||p1', s: 's1', pane: 'p1' }], front: 't1' }],
  }
  const cantSplit = splitAgentTab(singleTabWs, 't1', 'row', () => 'g2')
  assert.equal(cantSplit.changed, false)
  assert.equal(cantSplit.state.groups.length, 1)
}

// ============================================================================
// 2. Moving tabs (within group, across groups, and last-tab collapse)
// ============================================================================
{
  const ws = {
    groups: [
      {
        id: 'g1',
        tabs: [
          { id: 't1', key: '1||p1', s: 's1', pane: 'p1' },
          { id: 't2', key: '1||p2', s: 's1', pane: 'p2', preview: true },
        ],
        front: 't2',
      },
      {
        id: 'g2',
        tabs: [
          { id: 't3', key: '1||p3', s: 's1', pane: 'p3' },
          { id: 't4', key: '1||p4', s: 's1', pane: 'p4' },
        ],
        front: 't3',
      },
    ],
    focusedGroupId: 'g1',
    direction: 'row',
    ratioRow: 45,
    ratioCol: 55,
  }

  // Reorder within g1 pins preview tab t2.
  const reordered = moveTabInWorkspace(ws, 't2', 'g1', 0)
  assert.equal(reordered.changed, true)
  assert.deepEqual(reordered.state.groups[0].tabs.map((x) => x.id), ['t2', 't1'])
  assert.equal('preview' in reordered.state.groups[0].tabs[0], false)

  // Move t2 from g1 into g2 at index 1.
  const moved = moveTabInWorkspace(ws, 't2', 'g2', 1)
  assert.equal(moved.changed, true)
  assert.equal(moved.state.groups.length, 2)
  assert.equal(moved.state.focusedGroupId, 'g2')
  assert.deepEqual(moved.state.groups[0].tabs.map((x) => x.id), ['t1'])
  assert.equal(moved.state.groups[0].front, 't1')
  assert.deepEqual(moved.state.groups[1].tabs.map((x) => x.id), ['t3', 't2', 't4'])
  assert.equal(moved.state.groups[1].front, 't2')
  assert.equal('preview' in moved.state.groups[1].tabs[1], false)

  // Move the last remaining tab (t1) from g1 to the other group collapses back to 1 group!
  const collapsed = moveTabToOtherGroup(moved.state, 't1')
  assert.equal(collapsed.changed, true)
  assert.equal(collapsed.state.groups.length, 1)
  assert.equal(collapsed.state.groups[0].id, 'g2')
  assert.equal(collapsed.state.focusedGroupId, 'g2')
  assert.deepEqual(collapsed.state.groups[0].tabs.map((x) => x.id), ['t3', 't2', 't4', 't1'])
  assert.equal(collapsed.state.groups[0].front, 't1')
}

// ============================================================================
// 3. Closing tabs & collapsing when the last tab of a group closes
// ============================================================================
{
  const ws = {
    groups: [
      {
        id: 'g1',
        tabs: [
          { id: 't1', key: '1||p1', s: 's1', pane: 'p1' },
          { id: 't2', key: '1||p2', s: 's1', pane: 'p2' },
        ],
        front: 't1',
      },
      {
        id: 'g2',
        tabs: [{ id: 't3', key: '1||p3', s: 's1', pane: 'p3' }],
        front: 't3',
      },
    ],
    focusedGroupId: 'g2',
    direction: 'col',
    ratioRow: 50,
    ratioCol: 60,
  }

  // Closing g2's last tab removes g2 and returns focus to g1.
  const c1 = closeTabsInWorkspace(ws, new Set(['t3']))
  assert.equal(c1.changed, true)
  assert.equal(c1.state.groups.length, 1)
  assert.equal(c1.state.groups[0].id, 'g1')
  assert.equal(c1.state.focusedGroupId, 'g1')
  assert.equal(c1.state.groups[0].front, 't1')

  // Closing the agent by key when it lives in g2 also collapses g2.
  const c2 = closeAgentInWorkspace(ws, '1||p3')
  assert.equal(c2.changed, true)
  assert.equal(c2.state.groups.length, 1)
  assert.equal(c2.state.focusedGroupId, 'g1')

  // Closing all tabs across both groups leaves one empty group.
  const cAll = closeTabsInWorkspace(ws, new Set(['t1', 't2', 't3']))
  assert.equal(cAll.changed, true)
  assert.equal(cAll.state.groups.length, 1)
  assert.deepEqual(cAll.state.groups[0].tabs, [])
  assert.equal(cAll.state.groups[0].front, null)
}

// ============================================================================
// 4. Focused-group open & duplicate agent navigation across groups
// ============================================================================
{
  const nextId = makeSeq('tab-')
  let ws = {
    groups: [
      {
        id: 'g1',
        tabs: [{ id: 't1', key: '1||p1', s: 's1', pane: 'p1' }],
        front: 't1',
      },
      {
        id: 'g2',
        tabs: [
          { id: 't2', key: '1||p2', s: 's1', pane: 'p2' },
          { id: 't3', key: '1||p3', s: 's1', pane: 'p3', preview: true },
        ],
        front: 't2',
      },
    ],
    focusedGroupId: 'g2',
    direction: 'row',
    ratioRow: 50,
    ratioCol: 50,
  }

  // Opening a new agent (e.g. from ⌘P or sidebar) opens in the FOCUSED group (g2),
  // reusing g2's preview tab (t3).
  const opened = openAgentInWorkspace(ws, { key: '1||p4', s: 's1', pane: 'p4' }, 'preview', nextId)
  assert.equal(opened.changed, true)
  assert.equal(opened.existing, null)
  assert.equal(opened.groupId, 'g2')
  assert.equal(opened.tabId, 't3')
  assert.equal(opened.state.focusedGroupId, 'g2')
  assert.equal(opened.state.groups[0].tabs.length, 1)
  assert.equal(opened.state.groups[1].tabs[1].key, '1||p4')
  assert.equal(opened.state.groups[1].tabs[1].preview, true)
  ws = opened.state

  // Opening an agent ALREADY open in the OTHER group (g1) switches focus to g1
  // instead of creating a duplicate tab in g2!
  const dup = openAgentInWorkspace(ws, { key: '1||p1', s: 's1', pane: 'p1' }, 'preview', nextId)
  assert.equal(dup.changed, true)
  assert.equal(dup.existing?.id, 't1')
  assert.equal(dup.groupId, 'g1')
  assert.equal(dup.tabId, 't1')
  assert.equal(dup.state.focusedGroupId, 'g1')
  assert.equal(flattenWorkspaceTabs(dup.state).filter((x) => x.key === '1||p1').length, 1)

  // Opening an already-open preview tab in the other group in 'pinned' mode pins and focuses it.
  const pinDup = openAgentInWorkspace(dup.state, { key: '1||p4', s: 's1', pane: 'p4' }, 'pinned', nextId)
  assert.equal(pinDup.changed, true)
  assert.equal(pinDup.groupId, 'g2')
  assert.equal(pinDup.state.focusedGroupId, 'g2')
  assert.equal('preview' in pinDup.state.groups[1].tabs[1], false)
}

// ============================================================================
// 5. openAgentInSplit, swap, merge, direction, ratio, pin/unpin, key migration
// ============================================================================
{
  const nextId = makeSeq('t-')
  const nextGroup = makeSeq('grp-')
  const start = {
    groups: [{ id: 'g1', tabs: [{ id: 't1', key: '1||p1', s: 's1', pane: 'p1', preview: true }], front: 't1' }],
    focusedGroupId: 'g1',
    direction: 'row',
    ratioRow: 50,
    ratioCol: 50,
  }

  // Split-opening a new agent from a 1-group workspace creates g2 and pins g1's front tab.
  const s1 = openAgentInSplit(start, { key: '1||p2', s: 's1', pane: 'p2' }, 'row', nextId, nextGroup)
  assert.equal(s1.changed, true)
  assert.equal(s1.state.groups.length, 2)
  assert.equal(s1.state.focusedGroupId, 'grp-1')
  assert.equal('preview' in s1.state.groups[0].tabs[0], false)
  assert.equal(s1.state.groups[1].tabs[0].key, '1||p2')

  // Split-opening a 3rd agent when already 2 groups opens it in the non-focused group (g1).
  const s2 = openAgentInSplit(s1.state, { key: '1||p3', s: 's1', pane: 'p3' }, 'row', nextId, nextGroup)
  assert.equal(s2.state.groups.length, 2)
  assert.equal(s2.groupId, 'g1')
  assert.equal(s2.state.focusedGroupId, 'g1')
  assert.deepEqual(s2.state.groups[0].tabs.map((x) => x.key), ['1||p1', '1||p3'])

  // Swap groups swaps order while keeping focusedGroupId on the same group id.
  const swapped = swapGroupsInWorkspace(s2.state)
  assert.equal(swapped.changed, true)
  assert.equal(swapped.state.groups[0].id, 'grp-1')
  assert.equal(swapped.state.groups[1].id, 'g1')
  assert.equal(swapped.state.focusedGroupId, 'g1')

  // Direction & per-orientation ratio memory.
  const rRow = setSplitRatioInWorkspace(swapped.state, 37.5, 'row')
  assert.equal(rRow.state.ratioRow, 37.5)
  assert.equal(rRow.state.ratioCol, 50)
  assert.equal(getActiveSplitRatio(rRow.state), 37.5)

  const toCol = setSplitDirectionInWorkspace(rRow.state, 'col')
  assert.equal(toCol.state.direction, 'col')
  assert.equal(getActiveSplitRatio(toCol.state), 50)

  const rCol = setSplitRatioInWorkspace(toCol.state, 99, 'col')
  assert.equal(rCol.state.ratioCol, 75, 'ratio must clamp to 75')
  assert.equal(clampSplitRatio(10), 25, 'ratio must clamp to 25')
  assert.equal(clampSplitRatio('bad'), 50)

  // Merge collapses back to 1 group keeping all tabs.
  const merged = mergeGroupsInWorkspace(rCol.state, 't1')
  assert.equal(merged.changed, true)
  assert.equal(merged.state.groups.length, 1)
  assert.equal(merged.state.groups[0].tabs.length, 3)
  assert.equal(merged.state.groups[0].front, 't1')

  // Focus, activate, pin/unpin, key migration.
  const focused = focusGroupInWorkspace(s2.state, 'grp-1')
  assert.equal(focused.state.focusedGroupId, 'grp-1')
  const activated = activateTabInWorkspace(focused.state, 'g1', 't1')
  assert.equal(activated.state.focusedGroupId, 'g1')
  assert.equal(getFocusedTab(activated.state)?.id, 't1')
  const unpinned = unpinTabInWorkspace(activated.state, 't1')
  assert.equal(unpinned.state.groups[0].tabs[0].preview, true)
  const pinnedByKey = pinTabByKeyInWorkspace(unpinned.state, '1||p1')
  assert.equal('preview' in pinnedByKey.state.groups[0].tabs[0], false)
  const pinnedById = pinTabInWorkspace(unpinned.state, 't1')
  assert.equal('preview' in pinnedById.state.groups[0].tabs[0], false)

  const mig = migrateWorkspaceKey(s2.state, '1||p2', '1||p2-renamed')
  assert.equal(mig.changed, true)
  assert.equal(mig.state.groups[1].tabs[0].key, '1||p2-renamed')
}

// ============================================================================
// 6. Persistence (v2 round-trip) & legacy v1 migration (zero tab loss)
// ============================================================================
{
  // 6a. V2 round-trip preserves groups, fronts, focusedGroupId, direction, ratios.
  const ws = {
    groups: [
      { id: 'g1', tabs: [{ id: 't1', key: '1||p1', s: 's1', pane: 'p1', title: 'Alpha' }], front: 't1' },
      {
        id: 'g2',
        tabs: [
          { id: 't2', key: '1||p2', s: 's1', pane: 'p2', title: 'Beta' },
          { id: 't3', key: '2|tmux|work', s: 's2', preview: true },
        ],
        front: 't3',
      },
    ],
    focusedGroupId: 'g2',
    direction: 'col',
    ratioRow: 42,
    ratioCol: 63,
  }
  const serialized = JSON.stringify(serializeWorkspace(7, ws))
  const restored = deserializeWorkspace(serialized, 7)
  assert.ok(restored)
  assert.equal(restored.migrated, false)
  assert.deepEqual(restored.state, ws)

  // Different user returns null.
  assert.equal(deserializeWorkspace(serialized, 99), null)
  // Corrupt JSON returns null.
  assert.equal(deserializeWorkspace('{broken', 7), null)

  // 6b. V2 sanitization caps to 2 groups, deduplicates keys, and collapses empty group.
  const dirtyV2 = normalizeWorkspace({
    groups: [
      { id: 'g1', tabs: [{ id: 't1', key: 'A', s: 's1', split: 'B', focus: 'secondary' }], front: 't1' },
      { id: 'g2', tabs: [{ id: 't2', key: 'A', s: 's1' }], front: 't2' }, // duplicate key -> becomes empty!
      { id: 'g3', tabs: [{ id: 't3', key: 'C', s: 's1' }], front: 't3' }, // 3rd group dropped!
    ],
    focusedGroupId: 'g2',
    direction: 'row',
    ratioRow: 10,
    ratioCol: 90,
  })
  assert.equal(dirtyV2.groups.length, 1)
  assert.equal(dirtyV2.groups[0].id, 'g1')
  assert.equal(dirtyV2.focusedGroupId, 'g1')
  assert.equal('split' in dirtyV2.groups[0].tabs[0], false)
  assert.equal('focus' in dirtyV2.groups[0].tabs[0], false)
  assert.equal(dirtyV2.ratioRow, 25)
  assert.equal(dirtyV2.ratioCol, 75)

  // 6c. Legacy v1 migration: active front tab with per-tab `split` & `focus: 'secondary'`.
  const legacyV1Split = JSON.stringify({
    user: 42,
    tabs: [
      { id: 't1', key: '1||p1', s: 's1', pane: 'p1', split: '1||p2', focus: 'secondary', title: 'Parent' },
      { id: 't3', key: '1||p3', s: 's1', pane: 'p3', title: 'Other' },
    ],
  })
  const mig1 = deserializeWorkspace(
    legacyV1Split,
    42,
    { frontId: 't1', splitDir: 'col', splitPctRow: '44', splitPctCol: '62' },
    makeSeq('mig-'),
  )
  assert.ok(mig1)
  assert.equal(mig1.migrated, true)
  assert.equal(mig1.state.groups.length, 2)
  assert.equal(mig1.state.direction, 'col')
  assert.equal(mig1.state.ratioRow, 44)
  assert.equal(mig1.state.ratioCol, 62)
  assert.equal(mig1.state.focusedGroupId, 'g2', 'legacy secondary focus maps to group 2')
  assert.deepEqual(mig1.state.groups[0].tabs.map((x) => x.key), ['1||p1', '1||p3'])
  assert.equal(mig1.state.groups[0].front, 't1')
  assert.deepEqual(mig1.state.groups[1].tabs.map((x) => x.key), ['1||p2'])
  assert.equal(mig1.state.groups[1].tabs[0].s, 's1', 'same-host herdr split infers session id')
  assert.equal(mig1.state.groups[1].tabs[0].pane, 'p2', 'same-host herdr split infers pane id')
  assert.equal('split' in mig1.state.groups[0].tabs[0], false)

  // 6d. Legacy v1 migration: front tab split points to an agent already in another tab (no duplicate).
  const legacyV1Existing = JSON.stringify({
    user: 42,
    tabs: [
      { id: 't1', key: '1||p1', s: 's1', pane: 'p1', split: '2|tmux|dev', focus: 'primary' },
      { id: 't2', key: '2|tmux|dev', s: 's2', title: 'Dev tmux' },
      { id: 't3', key: '1||p3', s: 's1', pane: 'p3' },
    ],
  })
  const mig2 = deserializeWorkspace(legacyV1Existing, 42, { frontId: 't1', splitDir: 'auto' }, makeSeq('mig-'))
  assert.ok(mig2)
  assert.equal(mig2.state.groups.length, 2)
  assert.equal(mig2.state.direction, 'row', 'auto migrates to row default')
  assert.equal(mig2.state.focusedGroupId, 'g1')
  assert.deepEqual(mig2.state.groups[0].tabs.map((x) => x.id), ['t1', 't3'])
  assert.deepEqual(mig2.state.groups[1].tabs.map((x) => x.id), ['t2'])
  assert.equal(mig2.state.groups[1].tabs[0].title, 'Dev tmux')

  // 6e. Legacy v1 migration: non-front tab has a split (front tab is NOT split) ->
  // stays single group AND preserves the background split agent as a regular tab (zero loss!).
  const legacyV1BgSplit = JSON.stringify({
    user: 42,
    tabs: [
      { id: 't1', key: '1||p1', s: 's1', pane: 'p1' },
      { id: 't2', key: '1||p2', s: 's1', pane: 'p2', split: '9|tmux|bg' },
    ],
  })
  const mig3 = deserializeWorkspace(legacyV1BgSplit, 42, { frontId: 't1' }, makeSeq('mig-'))
  assert.ok(mig3)
  assert.equal(mig3.state.groups.length, 1)
  assert.deepEqual(mig3.state.groups[0].tabs.map((x) => x.key), ['1||p1', '1||p2', '9|tmux|bg'])
  assert.equal(mig3.state.groups[0].front, 't1')
  assert.equal(mig3.state.groups[0].tabs[2].s, '', 'cross-host split preserves key with empty s until sync')
}

// ============================================================================
// 7. Narrow screen / mobile / portrait tablet degradation
// ============================================================================
{
  // Desktop wide -> allowed
  assert.equal(canSplitViewport({ width: 1440, height: 900, isPhone: false, isCoarse: false }), true)
  // Desktop narrow (< 900) -> disallowed
  assert.equal(canSplitViewport({ width: 820, height: 900, isPhone: false, isCoarse: false }), false)
  // Desktop tall monitor (>= 900 wide, fine pointer) -> allowed
  assert.equal(canSplitViewport({ width: 1080, height: 1920, isPhone: false, isCoarse: false }), true)
  // Landscape tablet (iPad Air / Pro landscape, coarse) -> allowed
  assert.equal(canSplitViewport({ width: 1180, height: 820, isPhone: false, isCoarse: true }), true)
  assert.equal(canSplitViewport({ width: 1024, height: 768, isPhone: false, isCoarse: true }), true)
  // Portrait tablet (standard iPad 820x1180 AND iPad Pro 12.9" 1024x1366, coarse) -> disallowed
  assert.equal(canSplitViewport({ width: 820, height: 1180, isPhone: false, isCoarse: true }), false)
  assert.equal(canSplitViewport({ width: 1024, height: 1366, isPhone: false, isCoarse: true }), false)
  // Phone -> disallowed
  assert.equal(canSplitViewport({ width: 390, height: 844, isPhone: true, isCoarse: true }), false)
  assert.equal(canSplitViewport({ width: 920, height: 430, isPhone: true, isCoarse: true }), false)

  // Degrading a 2-group workspace shows ONLY the focused group without losing the other group.
  const splitWs = {
    groups: [
      { id: 'g1', tabs: [{ id: 't1', key: 'A', s: 's1' }], front: 't1' },
      { id: 'g2', tabs: [{ id: 't2', key: 'B', s: 's1' }], front: 't2' },
    ],
    focusedGroupId: 'g2',
    direction: 'row',
    ratioRow: 40,
    ratioCol: 50,
  }
  const narrow = getVisibleGroups(splitWs, false)
  assert.equal(narrow.length, 1)
  assert.equal(narrow[0].id, 'g2')
  assert.equal(getFocusedGroup(splitWs).id, 'g2')
  // Widening back restores both groups immediately.
  const wide = getVisibleGroups(splitWs, true)
  assert.equal(wide.length, 2)
  assert.deepEqual(wide.map((g) => g.id), ['g1', 'g2'])
}

// ============================================================================
// 8. Drag-to-split edge hit-testing geometry
// ============================================================================
{
  const rect = { left: 200, top: 100, width: 1000, height: 600 }
  // Center -> null
  assert.equal(resolveSplitEdgeZone({ x: 700, y: 400 }, rect), null)
  // Outside -> null
  assert.equal(resolveSplitEdgeZone({ x: 100, y: 400 }, rect), null)
  assert.equal(resolveSplitEdgeZone({ x: 700, y: 50 }, rect), null)
  // Right edge -> 'row'
  assert.equal(resolveSplitEdgeZone({ x: 1150, y: 300 }, rect), 'row')
  // Bottom edge -> 'col'
  assert.equal(resolveSplitEdgeZone({ x: 600, y: 660 }, rect), 'col')
  // Bottom-right corner closer to right edge -> 'row'
  assert.equal(resolveSplitEdgeZone({ x: 1190, y: 620 }, rect), 'row')
  // Bottom-right corner closer to bottom edge -> 'col'
  assert.equal(resolveSplitEdgeZone({ x: 1020, y: 695 }, rect), 'col')
}

// ============================================================================
// 9. Static wiring, i18n parity (zh + en), and keyboard accessibility guards
// ============================================================================
{
  const i18nSrc = readSrc('../src/i18n.ts')
  for (const key of [
    'agentTabs.splitRight',
    'agentTabs.splitDown',
    'agentTabs.moveToOther',
    'agentTabs.splitNeedTwo',
    'agentTabs.dropSplitRight',
    'agentTabs.dropSplitDown',
    'agentTabs.dropMoveHere',
    'agentTabs.groupLabel',
    'agentTabs.mergeGroups',
  ]) {
    const matches = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g')) ?? []
    assert.equal(matches.length, 2, `expected zh + en i18n entries for ${key}, got ${matches.length}`)
  }

  const agentTabsSrc = readSrc('../src/pages/agentTabs.tsx')
  assert.ok(agentTabsSrc.includes("t('agentTabs.splitRight')"), 'AgentTabBar must offer Split Right')
  assert.ok(agentTabsSrc.includes("t('agentTabs.splitDown')"), 'AgentTabBar must offer Split Down')
  assert.ok(agentTabsSrc.includes("t('agentTabs.moveToOther')"), 'AgentTabBar must offer Move to other pane')
  assert.ok(agentTabsSrc.includes("e.key === 'F10'") && agentTabsSrc.includes("e.key === 'ContextMenu'"), 'AgentTabBar tab buttons must open context menu via keyboard (Shift+F10 / ContextMenu)')

  const agentsChatSrc = readSrc('../src/pages/AgentsChat.tsx')
  assert.equal(agentsChatSrc.includes('splitPane='), false, 'AgentsChat must not keep a second legacy per-tab splitPane mechanism')
  assert.ok(agentsChatSrc.includes('canSplitViewport('), 'AgentsChat must gate split via canSplitViewport')
  assert.ok(agentsChatSrc.includes('getVisibleGroups('), 'AgentsChat must degrade narrow viewports via getVisibleGroups')
  assert.ok(agentsChatSrc.includes('resolveSplitEdgeZone('), 'AgentsChat must use resolveSplitEdgeZone for edge-drop splitting')
  assert.ok(agentsChatSrc.includes('role="separator"'), 'AgentsChat split resize handle must expose separator role')
}

console.log('agentSplitWorkspace: all tests passed')
