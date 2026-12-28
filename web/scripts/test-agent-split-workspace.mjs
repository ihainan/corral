import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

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
  mergeRemoteWorkspace,
  migrateWorkspaceKey,
  moveTabInWorkspace,
  moveTabToOtherGroup,
  normalizeWorkspace,
  openAgentInSplit,
  openAgentInWorkspace,
  pinTabByKeyInWorkspace,
  pinTabInWorkspace,
  reconcileMigratedUrlPick,
  reconcileMigratedUrlTarget,
  resolvePaneHeader,
  resolvePaneSelfRow,
  resolveSplitEdgeZone,
  serializeWorkspace,
  setSplitDirectionInWorkspace,
  setSplitRatioInWorkspace,
  sharedWorkspaceSignature,
  shouldFocusGroupOnEvent,
  shouldPersistWorkspace,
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

  // Deduplication when both pre-meta key and upgraded key exist in the same group:
  // pinned pre-meta tab + duplicate preview upgraded tab -> collapses to 1 pinned tab and keeps focus.
  const oldTmuxKey = '23|tmux||name:demo|%1'
  const newTmuxKey = '23|tmux|/tmp/tmux-1000/default#99|$0|%1'
  const dupSameGroup = {
    groups: [
      {
        id: 'g1',
        tabs: [
          { id: 't0', key: '1||other', s: 's0', pane: 'p0' },
          { id: 't-old', key: oldTmuxKey, s: 's-tmux', pane: '%1' },
          { id: 't-new', key: newTmuxKey, s: 's-tmux', pane: '%1', preview: true },
        ],
        front: 't-new',
      },
    ],
    focusedGroupId: 'g1',
    direction: 'row',
    ratioRow: 50,
    ratioCol: 50,
  }
  const dedup1 = migrateWorkspaceKey(dupSameGroup, oldTmuxKey, newTmuxKey)
  assert.equal(dedup1.changed, true)
  assert.equal(dedup1.state.groups[0].tabs.length, 2)
  assert.deepEqual(
    dedup1.state.groups[0].tabs.map((t) => ({ id: t.id, key: t.key, preview: t.preview })),
    [
      { id: 't0', key: '1||other', preview: undefined },
      { id: 't-old', key: newTmuxKey, preview: undefined },
    ],
  )
  assert.equal(dedup1.state.groups[0].front, 't-old', 'front redirects from dropped preview duplicate to surviving pinned tab')

  // Deduplication when preview old tab + pinned new tab exist in same group -> keeps pinned new tab.
  const dupReverse = {
    groups: [
      {
        id: 'g1',
        tabs: [
          { id: 't-old', key: oldTmuxKey, s: 's-tmux', pane: '%1', preview: true },
          { id: 't-new', key: newTmuxKey, s: 's-tmux', pane: '%1' },
        ],
        front: 't-old',
      },
    ],
    focusedGroupId: 'g1',
    direction: 'row',
    ratioRow: 50,
    ratioCol: 50,
  }
  const dedup2 = migrateWorkspaceKey(dupReverse, oldTmuxKey, newTmuxKey)
  assert.equal(dedup2.changed, true)
  assert.equal(dedup2.state.groups[0].tabs.length, 1)
  assert.equal(dedup2.state.groups[0].tabs[0].id, 't-new')
  assert.equal(dedup2.state.groups[0].tabs[0].preview, undefined)
  assert.equal(dedup2.state.groups[0].front, 't-new')

  // Cross-group deduplication collapses an emptied split group and preserves pinned status.
  const dupAcrossGroups = {
    groups: [
      { id: 'g1', tabs: [{ id: 't-old', key: oldTmuxKey, s: 's-tmux', pane: '%1' }], front: 't-old' },
      { id: 'g2', tabs: [{ id: 't-new', key: newTmuxKey, s: 's-tmux', pane: '%1', preview: true }], front: 't-new' },
    ],
    focusedGroupId: 'g1',
    direction: 'row',
    ratioRow: 50,
    ratioCol: 50,
  }
  const dedup3 = migrateWorkspaceKey(dupAcrossGroups, oldTmuxKey, newTmuxKey)
  assert.equal(dedup3.changed, true)
  assert.equal(dedup3.state.groups.length, 1)
  assert.equal(dedup3.state.groups[0].id, 'g2')
  assert.equal(dedup3.state.groups[0].tabs.length, 1)
  assert.equal(dedup3.state.groups[0].tabs[0].key, newTmuxKey)
  assert.equal(dedup3.state.groups[0].tabs[0].preview, undefined, 'pinned status from dropped tab is preserved')
  assert.equal(dedup3.state.focusedGroupId, 'g2')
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

// ============================================================================
// 10. Review #1: Multi-window storage sync must never ping-pong localStorage
// ============================================================================
{
  const user = 7
  const base = {
    groups: [
      { id: 'g1', tabs: [{ id: 't1', key: 'A', s: 's1', pane: 'p1' }], front: 't1' },
      { id: 'g2', tabs: [{ id: 't2', key: 'B', s: 's1', pane: 'p2' }], front: 't2' },
    ],
    focusedGroupId: 'g1',
    direction: 'row',
    ratioRow: 50,
    ratioCol: 50,
  }

  let sharedStorageRaw = JSON.stringify(serializeWorkspace(user, base))
  let writeCount = 0

  const makeWindow = (initialFocus) => {
    const res = deserializeWorkspace(sharedStorageRaw, user, { windowFocusedGroupId: initialFocus })
    return {
      state: res.state,
      lastSharedSig: sharedWorkspaceSignature(user, res.state),
      fromRemote: false,
    }
  }

  const winA = makeWindow('g1')
  const winB = makeWindow('g2')
  const windows = [winA, winB]

  const flushPersist = (sender) => {
    const fromRemote = sender.fromRemote
    sender.fromRemote = false
    const decision = shouldPersistWorkspace(sender.lastSharedSig, user, sender.state, fromRemote)
    sender.lastSharedSig = decision.nextSharedSig
    if (!decision.write) return
    const nextRaw = JSON.stringify(serializeWorkspace(user, sender.state))
    if (nextRaw === sharedStorageRaw) return
    sharedStorageRaw = nextRaw
    writeCount++
    // Deliver storage event to the other window(s).
    for (const peer of windows) {
      if (peer === sender) continue
      deliverStorage(peer)
    }
  }

  const deliverStorage = (receiver) => {
    const incoming = deserializeWorkspace(sharedStorageRaw, user)
    if (!incoming) return
    receiver.state = mergeRemoteWorkspace(receiver.state, incoming.state)
    receiver.fromRemote = true
    receiver.lastSharedSig = sharedWorkspaceSignature(user, incoming.state)
    flushPersist(receiver)
  }

  // 10a. Two windows with different focusedGroupId exchanging storage events produce 0 writes.
  deliverStorage(winA)
  deliverStorage(winB)
  deliverStorage(winA)
  deliverStorage(winB)
  assert.equal(writeCount, 0, 'idle cross-window storage events must cause 0 localStorage writes')
  assert.equal(winA.state.focusedGroupId, 'g1', 'winA keeps its own focus')
  assert.equal(winB.state.focusedGroupId, 'g2', 'winB keeps its own focus')

  // 10b. Switching focus in either window is window-local and causes 0 localStorage writes.
  winA.state = focusGroupInWorkspace(winA.state, 'g2').state
  flushPersist(winA)
  winB.state = focusGroupInWorkspace(winB.state, 'g1').state
  flushPersist(winB)
  assert.equal(writeCount, 0, 'focus switches must not write shared localStorage')

  // 10c. Opening a real new tab in winA writes ONCE; winB syncs without echoing back.
  winA.state = openAgentInWorkspace(winA.state, { key: 'C', s: 's1', pane: 'p3' }, 'pinned', () => 't3').state
  flushPersist(winA)
  assert.equal(writeCount, 1, 'shared tab change must write exactly once with 0 echo writes')
  assert.equal(flattenWorkspaceTabs(winB.state).some((x) => x.key === 'C'), true, 'winB received new tab C')
  assert.equal(winB.state.focusedGroupId, 'g1', 'winB kept its own focused group')
}

// ============================================================================
// 11. Review #2: v1 chained split migration (A->B->C) & universal key invariant
// ============================================================================
{
  // 11a. Explicit chained split: A.split=B, B.split=C (C has no standalone tab).
  const chained = JSON.stringify({
    user: 42,
    tabs: [
      { id: 'tA', key: '1||pA', s: 's1', pane: 'pA', split: '1||pB', focus: 'primary' },
      { id: 'tB', key: '1||pB', s: 's1', pane: 'pB', split: '1||pC' },
      { id: 'tD', key: '1||pD', s: 's1', pane: 'pD', split: '1||pE' },
    ],
  })
  const mig = deserializeWorkspace(chained, 42, { frontId: 'tA' }, makeSeq('m-'))
  assert.ok(mig && mig.migrated)
  assert.equal(mig.state.groups.length, 2)
  // Foreground chain B -> C lands in group 2; background split E appends to end of group 1.
  assert.deepEqual(mig.state.groups[1].tabs.map((x) => x.key), ['1||pB', '1||pC'])
  assert.equal(mig.state.groups[1].front, 'tB')
  assert.deepEqual(mig.state.groups[0].tabs.map((x) => x.key), ['1||pA', '1||pD', '1||pE'])
  assert.equal(mig.state.groups[0].front, 'tA')

  // 11b. Universal invariant over enumerated & randomized v1 topologies:
  // every key present in tabs[].key U tabs[].split MUST survive migration with zero duplicates.
  const topologies = [
    // Cycle A->B->A
    [
      { id: '1', key: 'A', s: 's1', split: 'B', focus: 'secondary' },
      { id: '2', key: 'B', s: 's1', split: 'A' },
    ],
    // 3-cycle A->B->C->A
    [
      { id: '1', key: 'A', s: 's1', split: 'B' },
      { id: '2', key: 'B', s: 's1', split: 'C' },
      { id: '3', key: 'C', s: 's1', split: 'A' },
    ],
    // Deep chain A->B->C->D->E where only A, B, C have tabs
    [
      { id: '1', key: '1||A', s: 's1', pane: 'A', split: '1||B', focus: 'secondary' },
      { id: '2', key: '1||B', s: 's1', pane: 'B', split: '1||C' },
      { id: '3', key: '1||C', s: 's1', pane: 'C', split: '1||D' },
    ],
    // Self-split + diamond
    [
      { id: '1', key: 'A', s: 's1', split: 'A' },
      { id: '2', key: 'B', s: 's1', split: 'X' },
      { id: '3', key: 'C', s: 's1', split: 'X' },
    ],
    // Duplicate key tabs with distinct split targets
    [
      { id: '1', key: 'A', s: 's1', split: 'B' },
      { id: '2', key: 'A', s: 's1', split: 'C' },
      { id: '3', key: 'B', s: 's1', split: 'D' },
    ],
  ]

  // Deterministic PRNG for 200 random v1 layouts (varying front, focus, chains, cycles, splits).
  let seed = 0x12345678
  const rand = () => {
    seed = (seed * 1664525 + 1013904223) >>> 0
    return seed / 0x100000000
  }
  const keyPool = ['1||k0', '1||k1', '1||k2', '1||k3', '1||k4', '2|tmux|t5', '2|tmux|t6', '3||k7']
  for (let trial = 0; trial < 200; trial++) {
    const count = 1 + Math.floor(rand() * 6)
    const arr = []
    for (let i = 0; i < count; i++) {
      const key = keyPool[Math.floor(rand() * keyPool.length)]
      const hasSplit = rand() < 0.65
      const split = hasSplit ? keyPool[Math.floor(rand() * keyPool.length)] : undefined
      const focus = hasSplit ? (rand() < 0.5 ? 'secondary' : 'primary') : undefined
      arr.push({ id: `id-${i}`, key, s: 's1', ...(split ? { split } : {}), ...(focus ? { focus } : {}) })
    }
    topologies.push(arr)
  }

  for (let idx = 0; idx < topologies.length; idx++) {
    const legacyTabs = topologies[idx]
    for (const frontCandidate of [null, legacyTabs[0]?.id, legacyTabs[legacyTabs.length - 1]?.id]) {
      // Deliberately return colliding IDs to also verify safeMakeId collision protection.
      const res = deserializeWorkspace(
        { user: 1, tabs: legacyTabs },
        1,
        { frontId: frontCandidate },
        () => 'id-0',
      )
      assert.ok(res && res.migrated, `topology #${idx} must migrate`)
      const expectedKeys = new Set()
      for (const tab of legacyTabs) {
        expectedKeys.add(tab.key)
        if (tab.split) expectedKeys.add(tab.split)
      }
      const flat = flattenWorkspaceTabs(res.state)
      const actualKeys = new Set(flat.map((x) => x.key))
      const actualIds = new Set(flat.map((x) => x.id))
      for (const k of expectedKeys) {
        assert.equal(actualKeys.has(k), true, `topology #${idx} lost key ${k}`)
      }
      assert.equal(actualKeys.size, flat.length, `topology #${idx} produced duplicate keys`)
      assert.equal(actualIds.size, flat.length, `topology #${idx} produced duplicate tab ids`)
      assert.equal(res.state.groups.some((g) => g.id === res.state.focusedGroupId), true)
      for (const g of res.state.groups) {
        if (g.tabs.length > 0) {
          assert.equal(g.tabs.some((t) => t.id === g.front), true)
        }
        for (const t of g.tabs) {
          assert.equal('split' in t, false)
          assert.equal('focus' in t, false)
        }
      }
    }
  }
}

// ============================================================================
// 12. Review #3: Portal-safe focus capture (sidebar & ⌘P do not steal focus)
// ============================================================================
{
  const insideNode = { tag: 'div' }
  const sidebarRowNode = { tag: 'button' }
  const sidebarSearchInput = { tag: 'input' }
  const groupEl = {
    contains: (node) => node === insideNode,
  }

  assert.equal(shouldFocusGroupOnEvent(groupEl, insideNode), true, 'real interaction inside group DOM focuses that group')
  assert.equal(shouldFocusGroupOnEvent(groupEl, sidebarRowNode), false, 'portaled sidebar click must not switch focus to left group')
  assert.equal(shouldFocusGroupOnEvent(groupEl, sidebarSearchInput), false, '⌘P focusing portaled sidebar search must not switch focus')
  assert.equal(shouldFocusGroupOnEvent(groupEl, null), false)
  assert.equal(shouldFocusGroupOnEvent(null, insideNode), false)

  const agentsChatSrc = readSrc('../src/pages/AgentsChat.tsx')
  assert.ok(
    agentsChatSrc.includes('shouldFocusGroupOnEvent(e.currentTarget, e.target)'),
    'AgentsChat must guard capture-phase group focus with DOM containment',
  )
}

// ============================================================================
// 13. Review #4: Cross-group tab move keeps live view & does not destroy KeptBox
// ============================================================================
{
  const agentsChatSrc = readSrc('../src/pages/AgentsChat.tsx')
  assert.equal(
    agentsChatSrc.includes('`${g.id}:${matchedTabId}`'),
    false,
    'drawn map key must not include groupId (would unmount view & abort uploads on move)',
  )
  assert.ok(
    agentsChatSrc.includes('<Activity key={slotId}'),
    'kept Activity views must be keyed strictly by stable slotId in one flat container',
  )
  assert.ok(
    agentsChatSrc.includes('reconcileDrawnViewPool') && agentsChatSrc.includes('workspaceTabs: workspaceTabsMap'),
    'drawn pool reconciliation must inspect all workspace tabs across all groups so moved tabs are never destroyed',
  )

  // Simulate drawn map lifecycle across split + cross-group move + close:
  const ws0 = {
    groups: [
      {
        id: 'g1',
        tabs: [
          { id: 't1', key: 'A', s: 's1' },
          { id: 't2', key: 'B', s: 's1' },
        ],
        front: 't1',
      },
    ],
    focusedGroupId: 'g1',
    direction: 'row',
    ratioRow: 50,
    ratioCol: 50,
  }
  const kept = new Map([
    ['t1', { tabId: 't1', key: 'A s1', box: { id: 1 } }],
    ['t2', { tabId: 't2', key: 'B s1', box: { id: 2 } }],
  ])
  const letGoIds = []
  const prune = (ws) => {
    for (const [tabId, v] of [...kept.entries()]) {
      const found = flattenWorkspaceTabs(ws).find((t) => t.id === tabId)
      if (!found || !v.key.startsWith(found.key + ' ')) {
        letGoIds.push(tabId)
        kept.delete(tabId)
      }
    }
  }

  // Split t2 into g2 -> neither t1 nor t2 is destroyed!
  const ws1 = splitAgentTab(ws0, 't2', 'row', () => 'g2').state
  prune(ws1)
  assert.deepEqual(letGoIds, [], 'splitting a tab must not destroy its view/box')
  assert.equal(kept.get('t2')?.box.id, 2)

  // Move t2 back into g1 -> still not destroyed!
  const ws2 = moveTabToOtherGroup(ws1, 't2').state
  prune(ws2)
  assert.deepEqual(letGoIds, [], 'moving a tab across groups must not destroy its view/box')
  assert.equal(kept.get('t2')?.box.id, 2)

  // Actually closing t2 destroys t2's box!
  const ws3 = closeTabsInWorkspace(ws2, new Set(['t2'])).state
  prune(ws3)
  assert.deepEqual(letGoIds, ['t2'], 'closing a tab releases its kept view/box')
}

// ============================================================================
// 14. Review #5: Each group header shows its own agent, sidebar follows focus
// ============================================================================
{
  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  assert.ok(
    convoSrc.includes('const paneHeader = resolvePaneHeader({ selfRow, selfKey, rows: side?.rows, tabTitle, tabProgram, agent })'),
    'ConversationView must resolve pane header via resolvePaneHeader',
  )
  assert.ok(convoSrc.includes('const rowShown = paneHeader.row'), 'ConversationView must use paneHeader.row for rowShown')
  assert.ok(convoSrc.includes('const currentRow = rowShown'), 'ConversationView must use rowShown for currentRow')
  assert.ok(convoSrc.includes('const curRowForLineage = rowShown'), 'ConversationView must use rowShown for lineage')

  const agentsChatSrc = readSrc('../src/pages/AgentsChat.tsx')
  assert.ok(agentsChatSrc.includes('const curLineageRow = rows.find((r) => r.key === cur.key)'), 'AgentChat must resolve own row by cur.key')
  assert.ok(agentsChatSrc.includes('selfRow={curLineageRow}'), 'AgentChat must pass its own row as selfRow to ConversationView')
  assert.ok(agentsChatSrc.includes('selfKey={cur.key}'), 'AgentChat must pass cur.key as selfKey to ConversationView')
  assert.ok(agentsChatSrc.includes('tabTitle={tabTitle}'), 'AgentChat must pass tabTitle to ConversationView')
  assert.ok(agentsChatSrc.includes('tabProgram={tabProgram}'), 'AgentChat must pass tabProgram to ConversationView')
  assert.ok(
    agentsChatSrc.includes('readWorkspace(user, { ignoreWindowView: true })'),
    'AgentsChat storage event listener must read remote workspace without overwriting remote front with stale sessionStorage',
  )

  // Simulate left pane = proj, right pane = proj4 (focused):
  const entries = [
    { key: '1||proj', title: 'proj' },
    { key: '1||proj4', title: 'proj4' },
  ]
  const focusedKey = '1||proj4'
  const leftPaneCurKey = '1||proj'
  const rightPaneCurKey = '1||proj4'
  const sidebarRows = entries.map((e) => ({
    key: e.key,
    title: e.title,
    current: e.key === focusedKey,
    inSplit: e.key !== focusedKey && (e.key === leftPaneCurKey || e.key === rightPaneCurKey),
  }))
  const leftSelfRow = sidebarRows.find((r) => r.key === leftPaneCurKey)
  const rightSelfRow = sidebarRows.find((r) => r.key === rightPaneCurKey)
  assert.equal(sidebarRows.find((r) => r.current)?.title, 'proj4', 'sidebar highlights focused pane proj4')
  assert.equal(sidebarRows.find((r) => r.inSplit)?.title, 'proj', 'sidebar marks unfocused split pane proj')
  assert.equal(leftSelfRow?.title, 'proj', 'left pane header must still show proj, not proj4')
  assert.equal(rightSelfRow?.title, 'proj4', 'right pane header shows proj4')
}

// ============================================================================
// 15. Review #6: v1 migration focus='secondary' takes precedence over URL
// ============================================================================
{
  const legacyV1 = JSON.stringify({
    user: 42,
    tabs: [
      { id: 'tA', key: '1||pA', s: 's1', pane: 'pA', split: '1||pB', focus: 'secondary' },
      { id: 'tC', key: '1||pC', s: 's1', pane: 'pC' },
    ],
  })
  const mig = deserializeWorkspace(legacyV1, 42, { frontId: 'tA' }, () => 'tB')
  assert.ok(mig && mig.migrated)
  assert.equal(mig.state.focusedGroupId, 'g2')
  assert.equal(getFocusedTab(mig.state)?.key, '1||pB')

  // 15a. URL still points to primary A (normal in old v1): activates A in g1,
  // does NOT steal focus from migrated g2 (B)!
  const rA = reconcileMigratedUrlPick(mig.state, { s: 's1', pane: 'pA' })
  assert.equal(rA.matched, true)
  assert.equal(rA.state.focusedGroupId, 'g2', 'URL matching primary A must preserve migrated secondary focus')
  assert.equal(rA.state.groups[0].front, 'tA')
  assert.equal(getFocusedTab(rA.state)?.key, '1||pB')

  // 15b. URL points to background tab C in g1: activates C in g1 without changing focus from g2!
  const rC = reconcileMigratedUrlPick(mig.state, { s: 's1', pane: 'pC' })
  assert.equal(rC.matched, true)
  assert.equal(rC.state.focusedGroupId, 'g2', 'URL matching background tab C must preserve migrated secondary focus')
  assert.equal(rC.state.groups[0].front, 'tC')
  assert.equal(getFocusedTab(rC.state)?.key, '1||pB')

  // 15c. URL with different session id (gateway restarted) resolves to existing key A:
  // updates A's session metadata inside g1 without stealing focus from g2!
  const rTargetExisting = reconcileMigratedUrlTarget(mig.state, { key: '1||pA', s: 's9', pane: 'pA' }, () => 'unused')
  assert.equal(rTargetExisting.matchedExisting, true)
  assert.equal(rTargetExisting.state.focusedGroupId, 'g2')
  assert.equal(rTargetExisting.state.groups[0].tabs[0].s, 's9')
  assert.equal(getFocusedTab(rTargetExisting.state)?.key, '1||pB')

  // 15d. URL points to an agent NOT open in any group (e.g. direct link to Z):
  // opens Z inside the migrated focused group (g2)!
  const rUnopened = reconcileMigratedUrlTarget(mig.state, { key: '1||pZ', s: 's1', pane: 'pZ' }, () => 'tZ')
  assert.equal(rUnopened.matchedExisting, false)
  assert.equal(rUnopened.state.focusedGroupId, 'g2')
  assert.equal(getFocusedTab(rUnopened.state)?.key, '1||pZ')
  assert.equal(rUnopened.state.groups[1].tabs.some((t) => t.key === '1||pZ'), true)
}

// ============================================================================
// 16. Round 3 #1: Cross-window close of active tab adopts remote adjacent tab
// ============================================================================
{
  const user = 9
  const initial = {
    groups: [
      {
        id: 'g1',
        tabs: [
          { id: 'tA', key: '1||A', s: 's1', pane: 'A', title: 'A' },
          { id: 'tB', key: '1||B', s: 's1', pane: 'B', title: 'B' },
          { id: 'tC', key: '1||C', s: 's1', pane: 'C', title: 'C' },
        ],
        front: 'tB',
      },
    ],
    focusedGroupId: 'g1',
    direction: 'row',
    ratioRow: 50,
    ratioCol: 50,
  }

  let sharedStorageRaw = JSON.stringify(serializeWorkspace(user, initial))
  let writeCount = 0

  const makeWindow = () => {
    const res = deserializeWorkspace(sharedStorageRaw, user, {
      windowFocusedGroupId: 'g1',
      windowGroupFronts: { g1: 'tB' },
    })
    return {
      state: res.state,
      sessionView: { focusedGroupId: 'g1', fronts: { g1: 'tB' } },
      lastSharedSig: sharedWorkspaceSignature(user, res.state),
      fromRemote: false,
    }
  }

  const win1 = makeWindow()
  const win2 = makeWindow()

  assert.equal(getFocusedTab(win1.state)?.key, '1||B')
  assert.equal(getFocusedTab(win2.state)?.key, '1||B')

  // Window 1 closes B -> selects adjacent tab C and persists to shared localStorage.
  const closed = closeTabsInWorkspace(win1.state, new Set(['tB']))
  win1.state = closed.state
  assert.equal(getFocusedTab(win1.state)?.key, '1||C', 'win1 moves to adjacent tab C after closing B')
  const d1 = shouldPersistWorkspace(win1.lastSharedSig, user, win1.state, false)
  win1.lastSharedSig = d1.nextSharedSig
  assert.equal(d1.write, true)
  sharedStorageRaw = JSON.stringify(serializeWorkspace(user, win1.state))
  writeCount++

  // 16a. Even if deserializeWorkspace receives win2's stale sessionStorage
  // (fronts: { g1: 'tB' }), it must discard stale 'tB' and keep remote front 'tC'
  // (NOT normalize to first tab 'tA')!
  const reloadedWithStaleSession = deserializeWorkspace(sharedStorageRaw, user, {
    windowFocusedGroupId: win2.sessionView.focusedGroupId,
    windowGroupFronts: win2.sessionView.fronts,
  })
  assert.ok(reloadedWithStaleSession)
  assert.equal(
    reloadedWithStaleSession.state.groups[0].front,
    'tC',
    'stale sessionStorage front pointing to closed tab B must fall back to remote front C, not first tab A',
  )

  // 16b. Live storage event path in win2 (ignoreWindowView + mergeRemoteWorkspace):
  const incoming = deserializeWorkspace(sharedStorageRaw, user)
  assert.ok(incoming)
  win2.state = mergeRemoteWorkspace(win2.state, incoming.state)
  win2.fromRemote = true
  win2.lastSharedSig = sharedWorkspaceSignature(user, incoming.state)
  const d2 = shouldPersistWorkspace(win2.lastSharedSig, user, win2.state, win2.fromRemote)
  win2.fromRemote = false
  win2.lastSharedSig = d2.nextSharedSig
  assert.equal(d2.write, false, 'win2 must not echo back to localStorage')
  assert.equal(writeCount, 1)
  assert.equal(getFocusedTab(win1.state)?.key, '1||C', 'win1 shows C')
  assert.equal(getFocusedTab(win2.state)?.key, '1||C', 'win2 also shows C (not A)')

  // 16c. If win3 was viewing A (still open) when win1 closed B, win3 stays on A.
  const win3 = {
    state: {
      ...initial,
      groups: [{ ...initial.groups[0], front: 'tA' }],
    },
  }
  const mergedWin3 = mergeRemoteWorkspace(win3.state, incoming.state)
  assert.equal(getFocusedTab(mergedWin3)?.key, '1||A', 'window viewing unaffected tab A stays on A')
}

// ============================================================================
// 17. Round 3 #2: Missing selfRow falls back to tab title/program, never global focus
// ============================================================================
{
  // Left group A's summary is temporarily missing (not in sidebar `rows`),
  // while right group B is globally focused (`current: true` in `rows`).
  const sidebarRows = [
    { key: '1||B', title: 'B', where: 'ws-b', program: 'codex', current: true },
  ]

  // 17a. resolvePaneSelfRow must NEVER borrow B when selfKey is A.
  assert.equal(
    resolvePaneSelfRow({ selfRow: undefined, selfKey: '1||A', rows: sidebarRows }),
    undefined,
    'resolvePaneSelfRow with explicit selfKey must never fall back to global focused row B',
  )

  // 17b. resolvePaneHeader uses left group tab's persisted title/program ('A' / 'claude'),
  // even when agent is null or sidebar only contains focused row B.
  const leftHeader = resolvePaneHeader({
    selfRow: undefined,
    selfKey: '1||A',
    rows: sidebarRows,
    tabTitle: 'A',
    tabProgram: 'claude',
    agent: null,
  })
  assert.equal(leftHeader.row, undefined)
  assert.equal(leftHeader.title, 'A', 'left pane header must keep its own tab title A, never B')
  assert.equal(leftHeader.program, 'claude', 'left pane header must keep its own tab program')

  // 17c. Even if tabTitle was never saved yet, left pane still uses its own agent
  // and NEVER borrows global focus row B.
  const leftHeaderAgentFallback = resolvePaneHeader({
    selfRow: undefined,
    selfKey: '1||A',
    rows: sidebarRows,
    tabTitle: undefined,
    tabProgram: undefined,
    agent: { title: 'A-live', where: 'ws-a', program: 'claude' },
  })
  assert.equal(leftHeaderAgentFallback.title, 'A-live', 'falls back to own agent title, never B')
  assert.equal(leftHeaderAgentFallback.where, 'ws-a')
  assert.equal(leftHeaderAgentFallback.program, 'claude')

  // 17d. When A's summary recovers and appears in rows (still unfocused, B focused),
  // resolvePaneHeader picks A's own row.
  const recoveredRows = [
    { key: '1||A', title: 'A-live-row', where: 'ws-a', program: 'claude', current: false },
    { key: '1||B', title: 'B', where: 'ws-b', program: 'codex', current: true },
  ]
  const leftRecovered = resolvePaneHeader({
    selfRow: recoveredRows[0],
    selfKey: '1||A',
    rows: recoveredRows,
    tabTitle: 'A',
    tabProgram: 'claude',
    agent: { title: 'A-live', where: 'ws-a', program: 'claude' },
  })
  assert.equal(leftRecovered.row?.key, '1||A')
  assert.equal(leftRecovered.title, 'A-live-row')
  assert.equal(leftRecovered.program, 'claude')
}

console.log('agentSplitWorkspace: all tests passed')
