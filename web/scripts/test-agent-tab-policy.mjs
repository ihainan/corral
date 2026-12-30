import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const srcPath = fileURLToPath(new URL('../src/terminal/agentTabPolicy.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const {
  AGENT_TAB_COLORS,
  closeAgentTabs,
  expandSplitAgentTab,
  isValidAgentTabColor,
  migrateAgentTabsKey,
  moveAgentTab,
  normalizeAgentTabs,
  openAgentTab,
  pinAgentTab,
  pinAgentTabByKey,
  renameTabInWorkspace,
  resolveDisambiguatedTabLabels,
  selectBatchClosableTabIds,
  setAgentTabColor,
  setAgentTabCustomTitle,
  setTabColorInWorkspace,
  toggleTruePinAgentTab,
  toggleTruePinInWorkspace,
  unpinAgentTab,
  updateMruTabOrder,
} = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)

const tabs3 = [
  { id: 't1', key: '1||p1', s: 's1', pane: 'p1' },
  { id: 't2', key: '1||p2', s: 's1', pane: 'p2' },
  { id: 't3', key: '1||p3', s: 's1', pane: 'p3' },
]

// 1. Closing the front tab in the middle switches to the next tab on the right.
{
  const r = closeAgentTabs(tabs3, 't2', '1||p2')
  assert.equal(r.changed, true)
  assert.equal(r.closedFront, true)
  assert.equal(r.front, 't3')
  assert.equal(r.nextTab?.id, 't3')
  assert.deepEqual(
    r.tabs.map((x) => x.id),
    ['t1', 't3'],
  )
}

// 2. Closing the rightmost front tab switches to the neighbor on the left.
{
  const r = closeAgentTabs(tabs3, 't3', '1||p3')
  assert.equal(r.changed, true)
  assert.equal(r.closedFront, true)
  assert.equal(r.front, 't2')
  assert.equal(r.nextTab?.id, 't2')
  assert.deepEqual(
    r.tabs.map((x) => x.id),
    ['t1', 't2'],
  )
}

// 3. Closing the only open tab leaves no front tab (normal empty middle area).
{
  const r = closeAgentTabs([tabs3[0]], 't1', '1||p1')
  assert.equal(r.changed, true)
  assert.equal(r.closedFront, true)
  assert.equal(r.front, null)
  assert.equal(r.nextTab, null)
  assert.deepEqual(r.tabs, [])
}

// 4. Closing a background tab removes it without switching the active tab.
{
  const r = closeAgentTabs(tabs3, 't1', '1||p3')
  assert.equal(r.changed, true)
  assert.equal(r.closedFront, false)
  assert.equal(r.front, 't1')
  assert.equal(r.nextTab, null)
  assert.deepEqual(
    r.tabs.map((x) => x.id),
    ['t1', 't2'],
  )
}

// 5. Closing an agent open only as a split pane keeps the tab open and clears its split.
{
  const withSplit = [
    { id: 't1', key: '1||p1', s: 's1', pane: 'p1', split: '1||p2', focus: 'secondary' },
    { id: 't3', key: '1||p3', s: 's1', pane: 'p3' },
  ]
  const r = closeAgentTabs(withSplit, 't1', '1||p2')
  assert.equal(r.changed, true)
  assert.equal(r.closedFront, false)
  assert.equal(r.front, 't1')
  assert.equal(r.tabs.length, 2)
  assert.equal(r.tabs[0].split, undefined)
  assert.equal(r.tabs[0].focus, undefined)
}

// 6. Closing an agent not present in any tab is a no-op.
{
  const r = closeAgentTabs(tabs3, 't2', '1||p99')
  assert.equal(r.changed, false)
  assert.equal(r.closedFront, false)
  assert.equal(r.front, 't2')
  assert.equal(r.tabs.length, 3)
}

// 7. Migrating a renamed tmux session key updates both primary key and split references.
{
  const tmuxTabs = [
    { id: 't1', key: '7|tmux|old', s: 's1' },
    { id: 't2', key: '7||p1', s: 's2', pane: 'p1', split: '7|tmux|old', focus: 'secondary' },
    { id: 't3', key: '8|tmux|old', s: 's3' },
  ]
  const m = migrateAgentTabsKey(tmuxTabs, '7|tmux|old', '7|tmux|new-name')
  assert.equal(m.changed, true)
  assert.equal(m.tabs[0].key, '7|tmux|new-name')
  assert.equal(m.tabs[1].split, '7|tmux|new-name')
  assert.equal(m.tabs[2].key, '8|tmux|old')
}

// 8. Preview mode: single-click when no tabs open creates a preview tab.
{
  let seq = 0
  const makeId = () => `new-${++seq}`
  const r = openAgentTab([], null, { key: '1||p1', s: 's1', pane: 'p1' }, 'preview', makeId)
  assert.equal(r.changed, true)
  assert.equal(r.existing, null)
  assert.equal(r.front, 'new-1')
  assert.equal(r.tabs.length, 1)
  assert.equal(r.tabs[0].preview, true)
}

// 9. Preview mode: single-click replaces the existing preview tab in place.
{
  let seq = 0
  const makeId = () => `new-${++seq}`
  const start = [
    { id: 't1', key: '1||p1', s: 's1', pane: 'p1' },
    { id: 't2', key: '1||p2', s: 's1', pane: 'p2', title: 'Old', program: 'claude', preview: true },
  ]
  const r = openAgentTab(start, 't1', { key: '1||p3', s: 's1', pane: 'p3' }, 'preview', makeId)
  assert.equal(r.changed, true)
  assert.equal(r.existing, null)
  assert.equal(r.front, 't2')
  assert.equal(r.tabs.length, 2)
  assert.equal(r.tabs[0].key, '1||p1')
  assert.equal(r.tabs[0].preview, undefined)
  assert.equal(r.tabs[1].id, 't2')
  assert.equal(r.tabs[1].key, '1||p3')
  assert.equal(r.tabs[1].title, undefined)
  assert.equal(r.tabs[1].program, undefined)
  assert.equal(r.tabs[1].preview, true)
}

// 10. Preview mode: when all open tabs are pinned, single-click opens a new preview tab right after front.
{
  let seq = 0
  const makeId = () => `new-${++seq}`
  const r = openAgentTab(tabs3, 't1', { key: '1||p4', s: 's1', pane: 'p4' }, 'preview', makeId)
  assert.equal(r.changed, true)
  assert.equal(r.existing, null)
  assert.equal(r.front, 'new-1')
  assert.deepEqual(
    r.tabs.map((x) => x.id),
    ['t1', 'new-1', 't2', 't3'],
  )
  assert.equal(r.tabs[1].preview, true)
  assert.equal(r.tabs[0].preview, undefined)
}

// 11. Preview mode: clicking an already-open normal tab focuses it without downgrading to preview.
{
  const start = [
    { id: 't1', key: '1||p1', s: 's1', pane: 'p1' },
    { id: 't2', key: '1||p2', s: 's1', pane: 'p2', preview: true },
  ]
  const r = openAgentTab(start, 't2', { key: '1||p1', s: 's1', pane: 'p1' }, 'preview', () => 'unused')
  assert.equal(r.changed, false)
  assert.equal(r.front, 't1')
  assert.equal(r.existing?.id, 't1')
  assert.equal(r.tabs[0].preview, undefined)
  assert.equal(r.tabs[1].preview, true)
}

// 12. Pinned mode (double-click / Cmd+click): promotes an already-open preview tab to normal.
{
  const start = [
    { id: 't1', key: '1||p1', s: 's1', pane: 'p1' },
    { id: 't2', key: '1||p2', s: 's1', pane: 'p2', preview: true },
  ]
  const r = openAgentTab(start, 't1', { key: '1||p2', s: 's1', pane: 'p2' }, 'pinned', () => 'unused')
  assert.equal(r.changed, true)
  assert.equal(r.front, 't2')
  assert.equal(r.existing?.id, 't2')
  assert.equal('preview' in r.tabs[1], false)
}

// 13. Pinned mode: opens a new normal tab after front without replacing an existing preview tab.
{
  const start = [
    { id: 't1', key: '1||p1', s: 's1', pane: 'p1' },
    { id: 't2', key: '1||p2', s: 's1', pane: 'p2', preview: true },
  ]
  const r = openAgentTab(start, 't1', { key: '1||p3', s: 's1', pane: 'p3' }, 'pinned', () => 't3')
  assert.equal(r.changed, true)
  assert.equal(r.existing, null)
  assert.equal(r.front, 't3')
  assert.deepEqual(
    r.tabs.map((x) => [x.id, !!x.preview]),
    [
      ['t1', false],
      ['t3', false],
      ['t2', true],
    ],
  )
}

// 14. Split pane target: focuses existing tab on secondary pane and pins if requested.
{
  const start = [{ id: 't1', key: '1||p1', s: 's1', pane: 'p1', split: '1||p2', preview: true }]
  const live = new Set(['1||p1', '1||p2'])
  const r1 = openAgentTab(start, 't1', { key: '1||p2', s: 's1', pane: 'p2' }, 'preview', () => 'unused', live)
  assert.equal(r1.focus, 'secondary')
  assert.equal(r1.tabs[0].preview, true)
  const r2 = openAgentTab(start, 't1', { key: '1||p2', s: 's1', pane: 'p2' }, 'pinned', () => 'unused', live)
  assert.equal(r2.changed, true)
  assert.equal(r2.focus, 'secondary')
  assert.equal('preview' in r2.tabs[0], false)
}

// 15. pinAgentTab and pinAgentTabByKey promote preview tabs (and no-op on normal tabs).
{
  const start = [
    { id: 't1', key: '1||p1', s: 's1', pane: 'p1' },
    { id: 't2', key: '1||p2', s: 's1', pane: 'p2', split: '1||p3', preview: true },
  ]
  assert.equal(pinAgentTab(start, 't1').changed, false)
  const p1 = pinAgentTab(start, 't2')
  assert.equal(p1.changed, true)
  assert.equal('preview' in p1.tabs[1], false)

  assert.equal(pinAgentTabByKey(start, '1||p1').changed, false)
  const p2 = pinAgentTabByKey(start, '1||p3')
  assert.equal(p2.changed, true)
  assert.equal('preview' in p2.tabs[1], false)
}

// 16. moveAgentTab reorders tabs and pins a dragged preview tab.
{
  const start = [
    { id: 't1', key: '1||p1', s: 's1', pane: 'p1' },
    { id: 't2', key: '1||p2', s: 's1', pane: 'p2', preview: true },
    { id: 't3', key: '1||p3', s: 's1', pane: 'p3' },
  ]
  const m = moveAgentTab(start, 't2', 0)
  assert.equal(m.changed, true)
  assert.deepEqual(
    m.tabs.map((x) => [x.id, !!x.preview]),
    [
      ['t2', false],
      ['t1', false],
      ['t3', false],
    ],
  )
  assert.equal('preview' in m.tabs[0], false)
}

// 17. normalizeAgentTabs sanitizes invalid preview flags and enforces at most one preview tab.
{
  const dirty = [
    { id: 't1', key: '1||p1', s: 's1', preview: true },
    { id: 't2', key: '1||p2', s: 's1', preview: false },
    { id: 't3', key: '1||p3', s: 's1', preview: true },
  ]
  const clean = normalizeAgentTabs(dirty)
  assert.deepEqual(
    clean.map((x) => [x.id, x.preview]),
    [
      ['t1', undefined],
      ['t2', undefined],
      ['t3', true],
    ],
  )
  assert.equal('preview' in clean[0], false)
  assert.equal('preview' in clean[1], false)
}

// 18. expandSplitAgentTab clears split on front tab and opens secondary as its own independent pinned tab.
{
  const start = [
    { id: 't1', key: '1||p1', s: 's1', pane: 'p1', split: '1||p2', focus: 'secondary' },
    { id: 't2', key: '1||p3', s: 's1', pane: 'p3', preview: true },
  ]
  const live = new Set(['1||p1', '1||p2', '1||p3'])
  const r = expandSplitAgentTab(start, 't1', { key: '1||p2', s: 's1', pane: 'p2' }, () => 't-expanded', live)
  assert.equal(r.changed, true)
  assert.equal(r.existing, null)
  assert.equal(r.front, 't-expanded')
  assert.deepEqual(
    r.tabs.map((x) => ({ id: x.id, key: x.key, split: x.split, focus: x.focus, preview: x.preview })),
    [
      { id: 't1', key: '1||p1', split: undefined, focus: undefined, preview: undefined },
      { id: 't-expanded', key: '1||p2', split: undefined, focus: undefined, preview: undefined },
      { id: 't2', key: '1||p3', split: undefined, focus: undefined, preview: true },
    ],
  )
  assert.equal('split' in r.tabs[0], false)
  assert.equal('focus' in r.tabs[0], false)
  assert.equal('preview' in r.tabs[1], false)
}

// 19. AGENT_TAB_COLORS & isValidAgentTabColor validation.
{
  assert.deepEqual(AGENT_TAB_COLORS, ['blue', 'emerald', 'amber', 'rose', 'violet', 'cyan'])
  for (const c of AGENT_TAB_COLORS) {
    assert.equal(isValidAgentTabColor(c), true)
  }
  assert.equal(isValidAgentTabColor('neon'), false)
  assert.equal(isValidAgentTabColor(''), false)
  assert.equal(isValidAgentTabColor(null), false)
  assert.equal(isValidAgentTabColor(undefined), false)
  assert.equal(isValidAgentTabColor(42), false)
}

// 20. normalizeAgentTabs: left-pinned partition, draft exclusion, preview strip, customTitle & color sanitization.
{
  const longTitle = '  hello\n\tworld  ' + 'x'.repeat(100)
  const dirty = [
    { id: 'u1', key: '1||p1', s: 's1', preview: true, customTitle: '   \n\t  ', color: 'invalid' },
    { id: 'p1', key: '1||p2', s: 's1', pinned: true, preview: true, customTitle: longTitle, color: 'emerald' },
    { id: 'd1', key: 'draft:1', s: '', pinned: true, customTitle: 'Draft Note', color: 'amber' },
    { id: 'p2', key: '1||p3', s: 's1', pinned: true, color: 'rose' },
    { id: 'u2', key: '1||p4', s: 's1', pinned: false, preview: true, customTitle: 'Keep Me' },
  ]
  const clean = normalizeAgentTabs(dirty)
  assert.deepEqual(
    clean.map((x) => x.id),
    ['p1', 'p2', 'u1', 'd1', 'u2'],
    'all non-draft pinned tabs must partition contiguously to the left preserving relative order',
  )
  // p1: pinned kept, preview stripped, customTitle sanitized & capped at 80 chars, valid color kept
  assert.equal(clean[0].pinned, true)
  assert.equal('preview' in clean[0], false)
  assert.equal(clean[0].customTitle.length, 80)
  assert.equal(clean[0].customTitle.startsWith('hello world  xxx'), true)
  assert.equal(clean[0].color, 'emerald')
  // p2: pinned kept, color kept
  assert.equal(clean[1].pinned, true)
  assert.equal(clean[1].color, 'rose')
  // u1: preview promoted because u2 is the last unpinned preview; blank customTitle & invalid color stripped
  assert.equal('preview' in clean[2], false)
  assert.equal('pinned' in clean[2], false)
  assert.equal('customTitle' in clean[2], false)
  assert.equal('color' in clean[2], false)
  // d1: draft cannot be pinned, customTitle & color kept
  assert.equal('pinned' in clean[3], false)
  assert.equal(clean[3].customTitle, 'Draft Note')
  assert.equal(clean[3].color, 'amber')
  // u2: pinned: false stripped, preview: true kept as the single preview tab
  assert.equal('pinned' in clean[4], false)
  assert.equal(clean[4].preview, true)
  assert.equal(clean[4].customTitle, 'Keep Me')
}

// 21. openAgentTab: inserts after pinned cluster when pinned tab is active; preview reuse skips pinned & clears customTitle/color.
{
  const start = [
    { id: 'p1', key: '1||p1', s: 's1', pinned: true, customTitle: 'Core', color: 'blue' },
    { id: 'p2', key: '1||p2', s: 's1', pinned: true },
    { id: 'u1', key: '1||p3', s: 's1' },
  ]
  // Opening a new tab while p1 (index 0) is active must insert at index 2 (after p2), never splitting [p1, p2].
  const r1 = openAgentTab(start, 'p1', { key: '1||p4', s: 's1' }, 'pinned', () => 'u2')
  assert.deepEqual(
    r1.tabs.map((x) => x.id),
    ['p1', 'p2', 'u2', 'u1'],
  )
  assert.equal(r1.front, 'u2')

  // Clicking an already-open pinned tab preserves pinned, customTitle, color.
  const rExisting = openAgentTab(start, 'u1', { key: '1||p1', s: 's1' }, 'preview', () => 'unused')
  assert.equal(rExisting.front, 'p1')
  assert.equal(rExisting.tabs[0].pinned, true)
  assert.equal(rExisting.tabs[0].customTitle, 'Core')
  assert.equal(rExisting.tabs[0].color, 'blue')

  // Preview replacement ignores any stale pinned+preview tab and clears customTitle & color on replaced preview tab.
  const withPreview = [
    { id: 'p1', key: '1||p1', s: 's1', pinned: true, preview: true, customTitle: 'Pinned' },
    { id: 'u1', key: '1||p2', s: 's1', preview: true, customTitle: 'Old Label', color: 'violet', title: 'Old' },
  ]
  const rPrev = openAgentTab(withPreview, 'p1', { key: '1||p9', s: 's1' }, 'preview', () => 'unused')
  assert.equal(rPrev.front, 'u1', 'must reuse unpinned preview tab, never a pinned tab')
  assert.equal(rPrev.tabs[0].key, '1||p1')
  assert.equal(rPrev.tabs[1].key, '1||p9')
  assert.equal(rPrev.tabs[1].preview, true)
  assert.equal('customTitle' in rPrev.tabs[1], false)
  assert.equal('color' in rPrev.tabs[1], false)
}

// 22. moveAgentTab partition clamping & unpinAgentTab protection of true-pinned tabs.
{
  const start = [
    { id: 'p1', key: '1||p1', s: 's1', pinned: true },
    { id: 'p2', key: '1||p2', s: 's1', pinned: true },
    { id: 'u1', key: '1||p3', s: 's1' },
    { id: 'u2', key: '1||p4', s: 's1', preview: true },
  ]
  // Moving pinned tab p1 to index 3 clamps to end of pinned partition (index 1).
  const m1 = moveAgentTab(start, 'p1', 3)
  assert.equal(m1.changed, true)
  assert.deepEqual(
    m1.tabs.map((x) => x.id),
    ['p2', 'p1', 'u1', 'u2'],
  )
  // Moving pinned tab p2 to index 3 clamps to index 1 === from -> no-op.
  assert.equal(moveAgentTab(start, 'p2', 3).changed, false)
  // Moving unpinned tab u2 to index 0 clamps to start of unpinned partition (index 2) and strips preview.
  const m2 = moveAgentTab(start, 'u2', 0)
  assert.equal(m2.changed, true)
  assert.deepEqual(
    m2.tabs.map((x) => x.id),
    ['p1', 'p2', 'u2', 'u1'],
  )
  assert.equal('preview' in m2.tabs[2], false)
  // Moving unpinned u1 to index 0 clamps to index 2 === from -> no-op.
  assert.equal(moveAgentTab(start, 'u1', 0).changed, false)
  // Out-of-bounds indices remain no-op.
  assert.equal(moveAgentTab(start, 'u2', -1).changed, false)
  assert.equal(moveAgentTab(start, 'u2', 4).changed, false)
  // Legacy unpinAgentTab (make preview) must NEVER demote a true-pinned tab.
  assert.equal(unpinAgentTab(start, 'p1').changed, false)
  const demoted = unpinAgentTab(start, 'u1')
  assert.equal(demoted.changed, true)
  assert.equal(demoted.tabs[2].preview, true)
  assert.equal('preview' in demoted.tabs[3], false)
}

// 23. toggleTruePinAgentTab, toggleTruePinInWorkspace, renameTabInWorkspace, setTabColorInWorkspace.
{
  const start = [
    { id: 'p1', key: '1||p1', s: 's1', pinned: true },
    { id: 'u1', key: '1||p2', s: 's1', preview: true },
    { id: 'd1', key: 'draft:abc', s: '' },
    { id: 'u2', key: '1||p3', s: 's1' },
  ]
  // Draft cannot be true-pinned.
  assert.equal(toggleTruePinAgentTab(start, 'd1').changed, false)
  // Pin u2 -> moves to end of pinned section (index 1).
  const t1 = toggleTruePinAgentTab(start, 'u2')
  assert.equal(t1.changed, true)
  assert.deepEqual(
    t1.tabs.map((x) => [x.id, !!x.pinned]),
    [
      ['p1', true],
      ['u2', true],
      ['u1', false],
      ['d1', false],
    ],
  )
  // Pin preview tab u1 -> strips preview and moves to end of pinned section (index 2).
  const t2 = toggleTruePinAgentTab(t1.tabs, 'u1')
  assert.equal(t2.changed, true)
  assert.equal(t2.tabs[2].id, 'u1')
  assert.equal(t2.tabs[2].pinned, true)
  assert.equal('preview' in t2.tabs[2], false)
  // Unpin p1 -> removes pinned and places at start of unpinned section (index 2).
  const t3 = toggleTruePinAgentTab(t2.tabs, 'p1')
  assert.equal(t3.changed, true)
  assert.deepEqual(
    t3.tabs.map((x) => [x.id, !!x.pinned]),
    [
      ['u2', true],
      ['u1', true],
      ['p1', false],
      ['d1', false],
    ],
  )
  assert.equal('pinned' in t3.tabs[2], false)

  // Workspace helpers
  const ws = {
    groups: [
      {
        id: 'g1',
        tabs: [
          { id: 't1', key: '1||p1', s: 's1', preview: true },
          { id: 't2', key: '1||p2', s: 's1' },
        ],
        front: 't1',
      },
    ],
    focusedGroupId: 'g1',
    direction: 'row',
    ratioRow: 50,
    ratioCol: 50,
  }
  const rPin = toggleTruePinInWorkspace(ws, 't2')
  assert.equal(rPin.changed, true)
  assert.deepEqual(
    rPin.state.groups[0].tabs.map((x) => [x.id, !!x.pinned]),
    [
      ['t2', true],
      ['t1', false],
    ],
  )
  // Renaming preview tab t1 sets trimmed title and promotes preview to normal.
  const rRename = renameTabInWorkspace(rPin.state, 't1', '  API\nGateway  ')
  assert.equal(rRename.changed, true)
  assert.equal(rRename.state.groups[0].tabs[1].customTitle, 'API Gateway')
  assert.equal('preview' in rRename.state.groups[0].tabs[1], false)
  // Clearing customTitle removes the property.
  const rClearName = renameTabInWorkspace(rRename.state, 't1', '   ')
  assert.equal(rClearName.changed, true)
  assert.equal('customTitle' in rClearName.state.groups[0].tabs[1], false)
  assert.equal(setAgentTabCustomTitle(rClearName.state.groups[0].tabs, 't1', null).changed, false)

  // Setting color on preview tab promotes it; clearing / invalid removes color.
  const cSet = setAgentTabColor([{ id: 't1', key: '1||p1', s: 's1', preview: true }], 't1', 'cyan')
  assert.equal(cSet.changed, true)
  assert.equal(cSet.tabs[0].color, 'cyan')
  assert.equal('preview' in cSet.tabs[0], false)

  const wsColor = setTabColorInWorkspace(rClearName.state, 't2', 'amber')
  assert.equal(wsColor.changed, true)
  assert.equal(wsColor.state.groups[0].tabs[0].color, 'amber')
  const wsColorClear = setTabColorInWorkspace(wsColor.state, 't2', null)
  assert.equal(wsColorClear.changed, true)
  assert.equal('color' in wsColorClear.state.groups[0].tabs[0], false)
}

// 24. selectBatchClosableTabIds across all 5 modes protecting pinned, unread, unsaved-draft, and active tabs.
{
  const descriptors = [
    { id: 'p1', key: '1||p1', pinned: true, status: 'idle', ended: true },
    { id: 'p2', key: '1||p2', pinned: true, status: 'working' },
    { id: 'u1', key: '1||p3', status: 'idle' },
    { id: 'u2', key: '1||p4', status: 'done', mark: 'done' }, // unread done -> protected in 'idle'
    { id: 'u3', key: '1||p5', status: 'done', mark: '' }, // read done -> closable in 'idle'
    { id: 'u4', key: '1||p6', status: 'working' },
    { id: 'u5', key: '1||p7', status: 'idle', ended: true },
    { id: 'u6', key: '1||p8', status: 'idle', active: true }, // active idle tab -> protected in 'idle'
    { id: 'u7', key: '1||p9', status: 'idle', ended: true, active: true }, // active ended tab -> protected in 'ended'
    { id: 'd1', key: 'draft:1', status: 'idle' }, // untouched empty draft -> closable in others/left/right
    { id: 'd2', key: 'draft:2', status: 'idle', hasUnsavedDraft: true }, // unsaved draft -> protected in ALL modes
    { id: 'u8', key: '1||p10', status: 'working' },
  ]

  // others: excludes anchor, all pinned tabs, and unsaved drafts
  assert.deepEqual(selectBatchClosableTabIds(descriptors, 'others', 'u3'), ['u1', 'u2', 'u4', 'u5', 'u6', 'u7', 'd1', 'u8'])
  assert.deepEqual(selectBatchClosableTabIds(descriptors, 'others', null), [])
  // right: tabs after anchor, excluding pinned & unsaved drafts
  assert.deepEqual(selectBatchClosableTabIds(descriptors, 'right', 'u2'), ['u3', 'u4', 'u5', 'u6', 'u7', 'd1', 'u8'])
  assert.deepEqual(selectBatchClosableTabIds(descriptors, 'right', 'p1'), ['u1', 'u2', 'u3', 'u4', 'u5', 'u6', 'u7', 'd1', 'u8'])
  assert.deepEqual(selectBatchClosableTabIds(descriptors, 'right', 'missing'), [])
  // left: tabs before anchor, excluding pinned & unsaved drafts (d2 is before u8 and MUST be excluded)
  assert.deepEqual(selectBatchClosableTabIds(descriptors, 'left', 'u4'), ['u1', 'u2', 'u3'])
  assert.deepEqual(selectBatchClosableTabIds(descriptors, 'left', 'u8'), ['u1', 'u2', 'u3', 'u4', 'u5', 'u6', 'u7', 'd1'])
  assert.deepEqual(selectBatchClosableTabIds(descriptors, 'left', 'p2'), [])
  assert.deepEqual(selectBatchClosableTabIds(descriptors, 'left', 'p1'), [])
  // ended: only non-pinned, non-draft, non-active ended tabs
  assert.deepEqual(selectBatchClosableTabIds(descriptors, 'ended'), ['u5'])
  // idle: non-pinned, non-ended, non-draft, non-active, no unread mark, status idle|done
  assert.deepEqual(selectBatchClosableTabIds(descriptors, 'idle'), ['u1', 'u3'])
}

// 25. resolveDisambiguatedTabLabels: workspace+topic, customTitle, branch/host/#1/#2 disambiguation, drafts.
{
  const labels = resolveDisambiguatedTabLabels([
    { id: 'solo', primary: 'Corral Dev', topic: '弹窗美化与路径底栏调整' },
    { id: 'renamed', primary: 'Corral Dev', customTitle: 'Release Ops', topic: 'Some Topic' },
    { id: 'dup-topic-1', primary: 'Backend', topic: 'Auth Flow', branch: 'main', hostName: 'dev1' },
    { id: 'dup-topic-2', primary: 'Backend', topic: 'Billing API', branch: 'main', hostName: 'dev1' },
    { id: 'dup-branch-1', primary: 'Infra', branch: 'main', cwdDir: 'infra', hostName: 'dev1' },
    { id: 'dup-branch-2', primary: 'Infra', branch: 'feat/tabs', cwdDir: 'infra', hostName: 'dev1' },
    { id: 'dup-host-1', primary: 'Worker', branch: 'main', cwdDir: 'worker', hostName: 'gpu-1' },
    { id: 'dup-host-2', primary: 'Worker', branch: 'main', cwdDir: 'worker', hostName: 'gpu-2' },
    { id: 'dup-num-1', primary: 'Scratch', branch: 'main', hostName: 'dev1' },
    { id: 'dup-num-2', primary: 'Scratch', branch: 'main', hostName: 'dev1' },
    { id: 'dup-num-3', primary: 'Scratch', branch: 'feat', hostName: 'dev1' },
    { id: 'bare-1', primary: 'Blank' },
    { id: 'bare-2', primary: 'Blank' },
    { id: 'draft-1', primary: 'New Agent', isDraft: true },
    { id: 'draft-2', primary: 'New Agent', isDraft: true },
  ])

  assert.deepEqual(labels.get('solo'), {
    primary: 'Corral Dev',
    subtitle: '弹窗美化与路径底栏调整',
    hasCollision: false,
  })
  assert.deepEqual(labels.get('renamed'), {
    primary: 'Release Ops',
    subtitle: '',
    hasCollision: false,
  })
  assert.deepEqual(labels.get('dup-topic-1'), {
    primary: 'Backend',
    subtitle: 'Auth Flow',
    hasCollision: true,
  })
  assert.deepEqual(labels.get('dup-topic-2'), {
    primary: 'Backend',
    subtitle: 'Billing API',
    hasCollision: true,
  })
  assert.deepEqual(labels.get('dup-branch-1'), {
    primary: 'Infra',
    subtitle: 'main',
    hasCollision: true,
  })
  assert.deepEqual(labels.get('dup-branch-2'), {
    primary: 'Infra',
    subtitle: 'feat/tabs',
    hasCollision: true,
  })
  assert.deepEqual(labels.get('dup-host-1'), {
    primary: 'Worker',
    subtitle: 'gpu-1',
    hasCollision: true,
  })
  assert.deepEqual(labels.get('dup-host-2'), {
    primary: 'Worker',
    subtitle: 'gpu-2',
    hasCollision: true,
  })
  assert.deepEqual(labels.get('dup-num-1'), {
    primary: 'Scratch',
    subtitle: 'main · #1',
    hasCollision: true,
  })
  assert.deepEqual(labels.get('dup-num-2'), {
    primary: 'Scratch',
    subtitle: 'main · #2',
    hasCollision: true,
  })
  assert.deepEqual(labels.get('dup-num-3'), {
    primary: 'Scratch',
    subtitle: 'feat',
    hasCollision: true,
  })
  assert.deepEqual(labels.get('bare-1'), {
    primary: 'Blank',
    subtitle: '#1',
    hasCollision: true,
  })
  assert.deepEqual(labels.get('bare-2'), {
    primary: 'Blank',
    subtitle: '#2',
    hasCollision: true,
  })
  assert.deepEqual(labels.get('draft-1'), {
    primary: 'New Agent',
    subtitle: '',
    hasCollision: false,
  })
  assert.deepEqual(labels.get('draft-2'), {
    primary: 'New Agent',
    subtitle: '',
    hasCollision: false,
  })
}

// 26. updateMruTabOrder: moves activeId to front, deduplicates, drops stale IDs, appends missing valid IDs.
{
  const valid = new Set(['t1', 't2', 't3', 't4'])
  assert.deepEqual(updateMruTabOrder(['t2', 'stale', 't1', 't2'], 't3', valid), ['t3', 't2', 't1', 't4'])
  assert.deepEqual(updateMruTabOrder(['t2', 't1'], null, valid), ['t2', 't1', 't3', 't4'])
  assert.deepEqual(updateMruTabOrder(['t2', 't1'], 'gone', valid), ['t2', 't1', 't3', 't4'])
  assert.deepEqual(updateMruTabOrder([], 't4', valid), ['t4', 't1', 't2', 't3'])
}

console.log('agentTabPolicy: all tests passed')
