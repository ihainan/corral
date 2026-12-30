import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

const policySrc = readSrc('../src/terminal/agentTabPolicy.ts')
const policyJs = ts.transpileModule(policySrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
}).outputText
const policy = await import(`data:text/javascript;base64,${Buffer.from(policyJs).toString('base64')}`)

const agentTabsSrc = readSrc('../src/pages/agentTabs.tsx')
const agentsChatSrc = readSrc('../src/pages/AgentsChat.tsx')
const paletteSrc = readSrc('../src/palette.tsx')
const paletteLogicSrc = readSrc('../src/paletteLogic.ts')
const hostTreeSrc = readSrc('../src/terminal/HostProjectTree.tsx')
const terminalCss = readSrc('../src/styles/terminal.css')
const i18nSrc = readSrc('../src/i18n.ts')

// ============================================================================
// 1. End-to-end Tab Policy v2 Workspace Invariants (Pinned, Rename, Color, Batch Close, Labels, MRU)
// ============================================================================
{
  let ws = policy.createEmptyWorkspace('g1')
  let seq = 0
  const makeId = () => `t${++seq}`

  // Open 3 tabs and true-pin t2 -> partitions to left front [t2, t1, t3].
  ws = policy.openAgentInWorkspace(ws, { key: '1||p1', s: 's1', pane: 'p1' }, 'pinned', makeId).state
  ws = policy.openAgentInWorkspace(ws, { key: '1||p2', s: 's1', pane: 'p2' }, 'preview', makeId).state
  ws = policy.openAgentInWorkspace(ws, { key: '1||p3', s: 's1', pane: 'p3' }, 'pinned', makeId).state
  ws = policy.toggleTruePinInWorkspace(ws, 't2').state
  assert.deepEqual(
    ws.groups[0].tabs.map((x) => [x.id, !!x.pinned, !!x.preview]),
    [
      ['t2', true, false],
      ['t1', false, false],
      ['t3', false, false],
    ],
  )

  // Activate pinned tab t2, then open t4 -> inserts right after pinned cluster (index 1), never splitting pinned.
  ws = policy.activateTabInWorkspace(ws, 'g1', 't2').state
  ws = policy.openAgentInWorkspace(ws, { key: '1||p4', s: 's1', pane: 'p4' }, 'preview', makeId).state
  assert.deepEqual(
    ws.groups[0].tabs.map((x) => x.id),
    ['t2', 't4', 't1', 't3'],
  )

  // Rename & color preview tab t4 -> promotes from preview to normal, persists through serialize/deserialize.
  ws = policy.renameTabInWorkspace(ws, 't4', '  Deploy\tCheck  ').state
  ws = policy.setTabColorInWorkspace(ws, 't4', 'emerald').state
  assert.equal(ws.groups[0].tabs[1].customTitle, 'Deploy Check')
  assert.equal(ws.groups[0].tabs[1].color, 'emerald')
  assert.equal('preview' in ws.groups[0].tabs[1], false)

  const wire = JSON.stringify(policy.serializeWorkspace(7, ws))
  const restored = policy.deserializeWorkspace(wire, 7)
  assert.ok(restored)
  assert.equal(restored.state.groups[0].tabs[0].pinned, true)
  assert.equal(restored.state.groups[0].tabs[1].customTitle, 'Deploy Check')
  assert.equal(restored.state.groups[0].tabs[1].color, 'emerald')

  // Cross-group split + merge preserves pinned tabs contiguously on the left.
  const split = policy.splitAgentTab(ws, 't3', 'row', () => 'g2')
  assert.equal(split.changed, true)
  const pinInG2 = policy.toggleTruePinInWorkspace(split.state, 't3')
  assert.equal(pinInG2.changed, true)
  const merged = policy.mergeGroupsInWorkspace(pinInG2.state, 't1')
  assert.equal(merged.changed, true)
  assert.deepEqual(
    merged.state.groups[0].tabs.map((x) => [x.id, !!x.pinned]),
    [
      ['t2', true],
      ['t3', true],
      ['t4', false],
      ['t1', false],
    ],
  )

  // Batch close protects pinned tabs across all 5 modes.
  const desc = [
    { id: 't2', key: '1||p2', pinned: true, status: 'idle', ended: true },
    { id: 't3', key: '1||p3', pinned: true, status: 'idle' },
    { id: 't4', key: '1||p4', status: 'done', mark: 'done' },
    { id: 't1', key: '1||p1', status: 'idle' },
    { id: 't5', key: '1||p5', status: 'idle', ended: true },
  ]
  assert.deepEqual(policy.selectBatchClosableTabIds(desc, 'others', 't4'), ['t1', 't5'])
  assert.deepEqual(policy.selectBatchClosableTabIds(desc, 'left', 't1'), ['t4'])
  assert.deepEqual(policy.selectBatchClosableTabIds(desc, 'right', 't2'), ['t4', 't1', 't5'])
  assert.deepEqual(policy.selectBatchClosableTabIds(desc, 'idle'), ['t1'])
  assert.deepEqual(policy.selectBatchClosableTabIds(desc, 'ended'), ['t5'])

  // Smart disambiguation & MRU order.
  const resolved = policy.resolveDisambiguatedTabLabels([
    { id: 'a', primary: 'Corral Dev', topic: '弹窗美化与路径底栏调整' },
    { id: 'b', primary: 'Corral Dev', branch: 'feat/tabs', hostName: 'dev1' },
    { id: 'c', primary: 'Corral Dev', branch: 'main', hostName: 'dev2' },
  ])
  assert.equal(resolved.get('a')?.subtitle, '弹窗美化与路径底栏调整')
  assert.equal(resolved.get('b')?.subtitle, 'feat/tabs')
  assert.equal(resolved.get('c')?.subtitle, 'main')
  assert.equal(resolved.get('a')?.hasCollision, true)

  const mru1 = policy.updateMruTabOrder(['t1', 't2', 't3'], 't3', new Set(['t1', 't2', 't3']))
  assert.deepEqual(mru1, ['t3', 't1', 't2'])
  const mru2 = policy.updateMruTabOrder(mru1, 't2', new Set(['t1', 't2', 't3', 't4']))
  assert.deepEqual(mru2, ['t2', 't3', 't1', 't4'])
}

// ============================================================================
// 2. AgentTabBar Desktop Layout, Proportional Scrollbar, Zero-Jump Anatomy & Popovers
// ============================================================================
{
  // Wrapper, scrollbar, actions cluster, standard + icon
  assert.match(agentTabsSrc, /className=\{'agent-tabs-wrap'/)
  assert.match(agentTabsSrc, /<AgentTabsScrollbar\s+navRef=\{ref\}\s+order=\{order\}\s*\/>/)
  assert.match(agentTabsSrc, /className="agent-tabs-scrollbar"/)
  assert.match(agentTabsSrc, /className="agent-tabs-scrollthumb"/)
  assert.match(agentTabsSrc, /className="agent-tabs-actions"/)
  assert.match(agentTabsSrc, /<Plus size=\{16\} \/>/)
  assert.doesNotMatch(agentTabsSrc, /<ListPlus\b/)

  // Zero-jump anatomy: fixed lead + corner badge only on front/pinned, no inline term-tab-sdot
  assert.match(agentTabsSrc, /className="agent-tab-lead"/)
  assert.match(agentTabsSrc, /agent-tab-lead-badge is-/)
  assert.doesNotMatch(agentTabsSrc, /term-tab-sdot/)
  assert.match(agentTabsSrc, /export function AgentTabStateGlyph/)
  assert.match(agentTabsSrc, /className="agent-tab-trail"/)
  assert.match(agentTabsSrc, /className="agent-tab-primary"/)
  assert.match(agentTabsSrc, /className="agent-tab-sub"/)
  assert.match(agentTabsSrc, /className=\{'agent-tab-color-dot is-' \+ v\.tab\.color\}/)

  // Pinned tabs: no close button trail, middle-click protected
  assert.match(agentTabsSrc, /\{!isPinned && \(\s*<span className="agent-tab-trail">/)
  assert.match(agentTabsSrc, /if \(!isPinned && !isRenaming\) handleRapidClose/)

  // Rapid-close width lock preserves left tabs' widths (leftWidths + targetWidth) + spacer + release on pointerleave
  assert.match(agentTabsSrc, /is-width-locked/)
  assert.match(agentTabsSrc, /leftWidths:\s*ReadonlyMap<string,\s*number>/)
  assert.match(agentTabsSrc, /widthLock\.leftWidths\.get\(v\.tab\.id\)\s*\?\?\s*widthLock\.targetWidth/)
  assert.match(agentTabsSrc, /widthLock\.leftWidths\.has\(tab\.id\)/)
  assert.match(agentTabsSrc, /className="agent-tabs-lock-spacer"/)
  assert.match(agentTabsSrc, /onPointerLeave=\{\(\) => \{\s*clearHover\(\)\s*clearWidthLock\(\)/)

  // Inline rename input + no-op blur/Enter guard (never freezes automatic title on unchanged commit)
  assert.match(agentTabsSrc, /className="agent-tab-rename-input"/)
  assert.match(agentTabsSrc, /t\('agentTabs\.renamePlaceholder'\)/)
  assert.match(agentTabsSrc, /renameOriginRef/)
  assert.match(agentTabsSrc, /if \(nextTrimmed === renameOriginRef\.current\.initialText\.trim\(\)\)/)

  // Live visual drag partition wall + sticky-pinned-aware showFront in tabDrag.ts & agentTabs.tsx
  const tabDragSrc = readSrc('../src/terminal/tabDrag.ts')
  assert.match(tabDragSrc, /x\.classList\.contains\('is-sticky-pinned'\)/)
  assert.match(tabDragSrc, /const stickyRight =[\s\S]{0,160}\.term-tab\.is-sticky-pinned|querySelectorAll<HTMLElement>\('\.term-tab\.is-sticky-pinned'\)[\s\S]{0,160}const stickyRight =/)
  assert.match(tabDragSrc, /left - leftPad < nav\.scrollLeft \+ stickyRight/)
  assert.match(tabDragSrc, /clampRange\?:\s*\(fromIndex:\s*number,\s*count:\s*number\)\s*=>\s*\[minIndex:\s*number,\s*maxIndex:\s*number\]/)
  assert.match(tabDragSrc, /const rawRange = optsRef\.current\?\.clampRange/)
  assert.match(tabDragSrc, /for \(let j = minIdx; j <= maxIdx; j\+\+\)/)
  assert.match(agentTabsSrc, /const clampRange = \(from: number, len: number\): \[number, number\] =>/)
  assert.match(agentTabsSrc, /clampRange,\s*\.\.\.\(canSplit/)

  // Shared zero-delay hover card & searchable overflow popover & off-screen attention badges
  assert.match(agentTabsSrc, /className="agent-tab-hover-card"/)
  assert.match(agentTabsSrc, /className="agent-tabs-overflow-pop"/)
  assert.match(agentTabsSrc, /className="agent-tabs-overflow-search"/)
  assert.match(agentTabsSrc, /className="agent-tabs-all-badge is-ask"/)
  assert.match(agentTabsSrc, /className="agent-tabs-all-badge is-done"/)

  // P0 regression guard: never read e.currentTarget lazily inside a React state updater
  assert.doesNotMatch(
    agentTabsSrc,
    /set[A-Z][a-zA-Z0-9_]*\(\s*\([^)]*\)\s*=>[\s\S]{0,120}currentTarget/,
    'agentTabs.tsx must capture e.currentTarget synchronously before calling React state updater',
  )
  assert.match(agentTabsSrc, /const rect = e\.currentTarget\.getBoundingClientRect\(\)\s*setAll\(\(prev\) => \(prev \? null : rect\)\)/)

  // Desktop sticky pinned tabs + fade-l suppression + viewport-exact getBoundingClientRect off-screen check
  assert.match(agentTabsSrc, /is-sticky-pinned/)
  assert.match(agentTabsSrc, /has-sticky-pins/)
  assert.match(agentTabsSrc, /!stickyPinsActiveRef\.current && scrolledL/)
  assert.match(agentTabsSrc, /is-scrolled-x/)
  assert.match(agentTabsSrc, /has-badge/)
  assert.match(agentTabsSrc, /useTabSlide\(ref,\s*order,\s*dropped,\s*!!drag\s*\|\|\s*!!widthLock\)/)
  assert.match(agentTabsSrc, /if \(widthLockRef\.current\) return/)
  assert.match(agentTabsSrc, /if \(p\.front === prev\.front && groupCount === prev\.groupCount && ids\.length < prev\.len\) return/)
  assert.match(agentTabsSrc, /const unpinnedVisibleLeft = lastStickyEl \? lastStickyEl\.getBoundingClientRect\(\)\.right : navBox\.left/)
  assert.match(agentTabsSrc, /const offL = rBox\.left \+ 8 < visibleLeft/)
  assert.ok(terminalCss.includes('.agent-tabs .term-tab.is-pinned.is-sticky-pinned'))
  assert.ok(terminalCss.includes('.agent-tabs-wrap > .agent-tabs.has-sticky-pins.fade-l'))
  assert.ok(terminalCss.includes('.agent-tabs.is-scrolled-x .term-tab.is-pinned.is-sticky-pinned.is-last-pinned'))
  assert.ok(terminalCss.includes('.agent-tabs-all-btn.has-badge > svg'))

  // Context menu enhancements: true pin/unpin, rename, color swatches, batch close modes
  assert.match(agentTabsSrc, /agentTabs\.pinTab/)
  assert.match(agentTabsSrc, /agentTabs\.unpinTab/)
  assert.match(agentTabsSrc, /agentTabs\.rename/)
  assert.match(agentTabsSrc, /agentTabs\.colorLabel/)
  assert.match(agentTabsSrc, /agent-tab-color-swatch/)
  assert.match(agentTabsSrc, /selectBatchClosableTabIds/)
  assert.match(agentTabsSrc, /agentTabs\.closeLeft/)
  assert.match(agentTabsSrc, /agentTabs\.closeIdle/)
  assert.match(agentTabsSrc, /agentTabs\.closeEnded/)

  // Preserved invariants
  assert.match(agentTabsSrc, /export const dispatchOpenPicker\s*=/)
  assert.match(agentTabsSrc, /showFront\(ref\.current\)[\s\S]{0,80}\[p\.front,\s*order,\s*groupCount\]/)
  assert.match(agentTabsSrc, /label:\s*t\('agentTabs\.pin'\),\s*icon:\s*<BookmarkCheck size=\{16\} \/>/)
  assert.match(agentTabsSrc, /v\.tab\.preview \? t\('agentTabs\.previewTip'\) : ''/)
  assert.match(agentTabsSrc, /onClick=\{\(e\)\s*=>\s*p\.onNew\(e\.currentTarget\)\}/)
}

// ============================================================================
// 3. AgentsChat, Palette & HostProjectTree Wiring
// ============================================================================
{
  // Disambiguated labels + baseTitle persistence protection
  assert.match(agentsChatSrc, /resolveDisambiguatedTabLabels\(/)
  assert.match(agentsChatSrc, /baseTitle:\s*autoTitle/)
  assert.match(agentsChatSrc, /const autoTitle = v\?\.baseTitle \?\? v\?\.title/)
  assert.match(agentsChatSrc, /onToggleTruePin=\{\(tab\) => toggleTruePinTab\(tab\.id\)\}/)
  assert.match(agentsChatSrc, /onRename=\{\(tab, customTitle\) => renameTab\(tab\.id, customTitle\)\}/)
  assert.match(agentsChatSrc, /onSetColor=\{\(tab, color\) => setTabColor\(tab\.id, color\)\}/)

  // MRU Recent Tab Switcher (Alt+Q everywhere, Ctrl+Tab in standalone PWA, Palette command, focus trap + focusin + modal focus guards)
  assert.match(agentsChatSrc, /updateMruTabOrder\(/)
  assert.match(agentsChatSrc, /function RecentTabSwitcherDialog\(/)
  assert.match(agentsChatSrc, /useFocusTrap<HTMLDivElement>\(onClose, undefined, undefined, undefined, '\.agent-recent-row\.is-selected'\)/)
  assert.match(agentsChatSrc, /document\.addEventListener\('focusin', onFocusIn, true\)/)
  assert.match(agentsChatSrc, /const hasOpenModalLayer = \(\): boolean =>/)
  assert.match(agentsChatSrc, /if \(!el \|\| composerHiddenNow\.current \|\| hasOpenModalLayer\(\)/)
  assert.match(agentsChatSrc, /className="agent-recent-switcher-backdrop"/)
  assert.match(agentsChatSrc, /e\.code === 'KeyQ'/)
  assert.match(agentsChatSrc, /openRecentSwitcherRef\.current\('ctrl-tab'/)
  assert.match(agentsChatSrc, /openRecentSwitcherRef\.current\('alt-q'/)
  assert.match(agentsChatSrc, /if \(a\.type === 'recent-tabs'\)/)
  assert.match(agentsChatSrc, /const isLiveUnsavedDraftTab = \(tab: AgentTab\): boolean =>/)
  assert.match(agentsChatSrc, /x\.id !== targetId && !x\.pinned && !isLiveUnsavedDraftTab\(x\)/)
  assert.match(agentsChatSrc, /const safe = list\.filter\(\(x\) => !isLiveUnsavedDraftTab\(x\)\)/)
  assert.match(agentsChatSrc, /if \(prevDirty !== nextDirty\) setDraftDirtyEpoch\(\(n\) => n \+ 1\)/)

  // P1 #1/#3/#4/#5/#6 regression checks
  // P1 #1: hasUnsavedDraftContent unified with NewAgentDialog hasUnsavedInput
  const draftPolicySrc = readSrc('../src/terminal/draftTabPolicy.ts')
  const draftPolicyJs = ts.transpileModule(draftPolicySrc, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
  const draftPolicy = await import(`data:text/javascript;base64,${Buffer.from(draftPolicyJs).toString('base64')}`)
  assert.equal(draftPolicy.hasUnsavedDraftContent(null), false)
  assert.equal(draftPolicy.hasUnsavedDraftContent({ first: '   ', label: '', worktreeBranch: '' }), false)
  assert.equal(
    draftPolicy.hasUnsavedDraftContent(draftPolicy.createFreshDraftState({ dir: '/repo', defaultDir: '/repo' })),
    false,
    'fresh draft matching defaultDir must NOT be flagged unsaved',
  )
  assert.equal(
    draftPolicy.hasUnsavedDraftContent({ dir: '/repo/custom', defaultDir: '/repo' }),
    true,
    'modified dir differing from defaultDir must be flagged unsaved',
  )
  assert.equal(
    draftPolicy.hasUnsavedDraftContent({ dir: '/repo/custom' }),
    false,
    'legacy snapshot without defaultDir must not be falsely flagged on dir alone',
  )
  assert.equal(draftPolicy.hasUnsavedDraftContent({ dir: '/repo/custom' }, '/repo'), true)
  assert.equal(draftPolicy.hasUnsavedDraftContent({ worktree: true }), true)
  assert.equal(draftPolicy.hasUnsavedDraftContent({ modelChoice: '__custom__', customModel: '   ' }), false)
  assert.equal(draftPolicy.hasUnsavedDraftContent({ modelChoice: '__custom__', customModel: 'claude-sonnet' }), true)
  assert.equal(draftPolicy.hasUnsavedDraftContent({ modelChoice: 'gpt-5' }), true)
  assert.equal(draftPolicy.hasUnsavedDraftContent({ effortChoice: 'high' }), true)
  assert.equal(draftPolicy.hasUnsavedDraftContent({ kind: 'agy', permissionMode: 'default', agyTransport: 'terminal', agyAcpSandbox: true }), false)
  assert.equal(draftPolicy.hasUnsavedDraftContent({ kind: 'agy', permissionMode: 'plan' }), true)
  assert.equal(draftPolicy.hasUnsavedDraftContent({ kind: 'agy', agyTransport: 'acp' }), true)
  assert.equal(draftPolicy.hasUnsavedDraftContent({ kind: 'agy', agySandbox: true }), true)
  assert.equal(draftPolicy.hasUnsavedDraftContent({ kind: 'agy', agyAcpSandbox: false }), true)
  assert.equal(draftPolicy.hasUnsavedDraftContent({ first: 'Hello world' }), true)
  assert.equal(draftPolicy.hasUnsavedDraftContent({ label: 'Feature X' }), true)
  assert.equal(draftPolicy.hasUnsavedDraftContent({ worktreeBranch: 'feat/tabs' }), true)
  assert.equal(draftPolicy.hasUnsavedDraftContent({ activeIntentId: 'int-1' }), true)
  assert.match(agentTabsSrc, /hasUnsavedDraft:\s*x\.hasUnsavedDraft/)
  assert.match(agentTabsSrc, /active:\s*x\.tab\.id === p\.front/)
  assert.match(agentsChatSrc, /hasUnsavedDraft:\s*hasUnsavedDraftContent\(/)

  // P1 #4: closed tab reopen tracks true pinned separately from preview & normalizes partition
  const closedStackSrc = readSrc('../src/terminal/closedTabsStack.ts')
  const draftPolicyUrl = `data:text/javascript;base64,${Buffer.from(draftPolicyJs).toString('base64')}`
  const closedStackJs = ts
    .transpileModule(closedStackSrc, {
      compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
    })
    .outputText.replace(/from\s+['"]\.\/draftTabPolicy['"]/g, `from '${draftPolicyUrl}'`)
  const closedStack = await import(`data:text/javascript;base64,${Buffer.from(closedStackJs).toString('base64')}`)
  const pushed = closedStack.pushClosedTabs([], [
    { tab: { id: 'tA', key: '1||A', s: 's1' }, groupId: 'g1', index: 0, wasPinned: false, wasPreview: false, closedAt: 100 },
  ])
  assert.equal(pushed[0].wasPinned, false)
  assert.equal(pushed[0].wasPreview, false)
  const popped = closedStack.popReopenableTab(pushed, new Set(['1||B', '1||C']), {
    groups: [{ id: 'g1', tabs: [{ key: '1||B', pinned: true }, { key: '1||C' }] }],
    activeGroupId: 'g1',
    isPinnedTab: (x) => Boolean(x.pinned),
  })
  assert.equal(popped.insertIndex, 1, 'reopening an unpinned tab must land AFTER true-pinned tabs, not at index 0')
  assert.match(agentsChatSrc, /wasPinned:\s*Boolean\(tab\.pinned\),\s*wasPreview:\s*Boolean\(tab\.preview\)/)
  assert.match(agentsChatSrc, /isPinnedTab:\s*\(x\) => Boolean\(x\.pinned\)/)
  assert.match(agentsChatSrc, /tabs:\s*normalizeAgentTabs\(nextTabs\)/)

  // P1 #5: Command Palette aligns pin/unpin with true pinned + separate keep-tab-open for preview
  assert.match(paletteLogicSrc, /\{\s*type:\s*'keep-tab-open'/)
  assert.match(paletteSrc, /key:\s*'c keeptab'/)
  assert.match(paletteSrc, /const isPinnedTab = Boolean\(activeTab\.pinned\)/)
  assert.match(agentsChatSrc, /else if \(a\.type === 'keep-tab-open'\) pinTab\(targetId\)/)
  assert.match(agentsChatSrc, /if \(targetTab && !targetTab\.pinned\) toggleTruePinTab\(targetId\)/)

  // P1 #6: AgentTabsOverflowPopover clamps maxHeight against spaceBelow / spaceAbove
  assert.match(agentTabsSrc, /const spaceBelow = vh - belowTop - 8/)
  assert.match(agentTabsSrc, /const spaceAbove = Math\.round\(anchor\.top - 6\) - 8/)
  assert.match(agentTabsSrc, /maxHeight:\s*pos\.maxHeight/)

  // Palette wiring
  assert.match(paletteLogicSrc, /\{\s*type:\s*'recent-tabs'\s*\}/)
  assert.match(paletteSrc, /key:\s*'c recent-tabs'/)
  assert.match(paletteSrc, /t\('palette\.recentTabs'\)/)

  // Sidebar session de-greying classes
  assert.match(hostTreeSrc, /has-bg-running/)
  assert.match(hostTreeSrc, /is-dead/)
}

// ============================================================================
// 4. CSS & i18n Coverage Check
// ============================================================================
{
  for (const cls of [
    '.agent-tabs-wrap',
    '.agent-tabs-scrollbar',
    '.agent-tabs-scrollthumb',
    '.agent-tab-lead',
    '.agent-tab-lead-badge',
    '.agent-tab-trail',
    '.agent-tab-state-glyph',
    '.agent-state-spinner',
    '.agent-state-dot',
    '.agent-tab-rename-input',
    '.agent-tab-hover-card',
    '.agent-tabs-overflow-pop',
    '.agent-tab-color-swatch',
    '.agent-recent-switcher-backdrop',
    '.wb-tree-session.has-bg-running',
    '.wb-tree-session.is-dead',
  ]) {
    assert.ok(terminalCss.includes(cls), `terminal.css must define ${cls}`)
  }

  for (const key of [
    'agentTabs.closeLeft',
    'agentTabs.closeIdle',
    'agentTabs.closeEnded',
    'agentTabs.pinTab',
    'agentTabs.unpinTab',
    'agentTabs.pinned',
    'agentTabs.rename',
    'agentTabs.renamePlaceholder',
    'agentTabs.searchPlaceholder',
    'agentTabs.searchEmpty',
    'agentTabs.attentionCount',
    'agentTabs.unreadHidden',
    'agentTabs.colorLabel',
    'agentTabs.colorClear',
    'agentTabs.recentTitle',
    'agentTabs.recentHint',
    'palette.recentTabs',
  ]) {
    const matches = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}'`, 'g'))
    assert.ok(matches && matches.length >= 2, `i18n.ts must define both zh and en entries for ${key}`)
  }
}

console.log('tabs-v2-overhaul: all assertions passed')
