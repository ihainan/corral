import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

function loadTs(rel) {
  const { outputText } = ts.transpileModule(readSrc(rel), {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

const {
  MIN_SPLIT_COL_HEIGHT,
  MIN_SPLIT_COL_PANE_HEIGHT,
  MIN_SPLIT_ROW_PANE_WIDTH,
  SPLIT_AUTO_FOLD_SIDE_WIDTH,
  canSplitColViewport,
  clampSplitRatioForSpan,
  effectiveSplitDirection,
  resolveSplitEdgeZone,
} = await loadTs('../src/terminal/agentTabPolicy.ts')

// ============================================================================
// 1. Tablet landscape split policy: vertical min-height & sidebar auto-fold
// ============================================================================
{
  // 1180x820 landscape tablet can split both row and col; auto-fold threshold covers 1180px.
  assert.ok(SPLIT_AUTO_FOLD_SIDE_WIDTH > 1180, 'auto-fold threshold must cover 1180px landscape tablets')
  assert.equal(
    canSplitColViewport({ width: 1180, height: 820, isPhone: false, isCoarse: true }),
    true,
    '1180x820 tablet landscape has room for two col panes',
  )

  // Short viewport (< MIN_SPLIT_COL_HEIGHT) disallows col split and auto-degrades col -> row.
  const shortVp = { width: 1180, height: MIN_SPLIT_COL_HEIGHT - 40, isPhone: false, isCoarse: true }
  assert.equal(canSplitColViewport(shortVp), false, 'short viewport must not allow top/bottom split')
  assert.equal(effectiveSplitDirection('col', shortVp), 'row', 'persisted col split must degrade to row on short viewport')
  assert.equal(effectiveSplitDirection('row', shortVp), 'row')

  // Portrait tablet & phone never allow col split.
  assert.equal(canSplitColViewport({ width: 820, height: 1180, isPhone: false, isCoarse: true }), false)
  assert.equal(canSplitColViewport({ width: 390, height: 844, isPhone: true, isCoarse: true }), false)

  // Dragging bottom edge returns null when allowCol is false, while right edge still splits row.
  const rect = { left: 0, top: 0, width: 1000, height: 600 }
  assert.equal(resolveSplitEdgeZone({ x: 500, y: 580 }, rect, false), null, 'bottom edge disabled when allowCol=false')
  assert.equal(resolveSplitEdgeZone({ x: 960, y: 300 }, rect, false), 'row', 'right edge still allows row split')

  // Separator ratio clamping enforces minimum pane height/width on drag and restore.
  const colSpan = 776 // 820 - 44 status bar
  const minColPct = clampSplitRatioForSpan(25, colSpan, MIN_SPLIT_COL_PANE_HEIGHT)
  const maxColPct = clampSplitRatioForSpan(75, colSpan, MIN_SPLIT_COL_PANE_HEIGHT)
  assert.ok((minColPct / 100) * colSpan >= MIN_SPLIT_COL_PANE_HEIGHT - 1, `top pane must stay >= ${MIN_SPLIT_COL_PANE_HEIGHT}px`)
  assert.ok(((100 - maxColPct) / 100) * colSpan >= MIN_SPLIT_COL_PANE_HEIGHT - 1, `bottom pane must stay >= ${MIN_SPLIT_COL_PANE_HEIGHT}px`)

  const rowSpan = 1128 // 1180 - 52 rail
  const minRowPct = clampSplitRatioForSpan(25, rowSpan, MIN_SPLIT_ROW_PANE_WIDTH)
  assert.ok((minRowPct / 100) * rowSpan >= MIN_SPLIT_ROW_PANE_WIDTH - 1, `left pane must stay >= ${MIN_SPLIT_ROW_PANE_WIDTH}px`)

  // When container is too tight for 2 * minPanePx, clamp centers at 50%.
  assert.equal(clampSplitRatioForSpan(25, MIN_SPLIT_COL_PANE_HEIGHT * 1.8, MIN_SPLIT_COL_PANE_HEIGHT), 50)
}

const {
  computeSnappedStripsMaxHeight,
  shouldCompactDockStrips,
} = await loadTs('../src/terminal/dockStripsPolicy.ts')

// ============================================================================
// 2. Stacked status strips: compact folding, priority order & whole-strip snap
// ============================================================================
{
  // Compact mode activates when >= 2 strips are stacked.
  assert.equal(shouldCompactDockStrips(0), false)
  assert.equal(shouldCompactDockStrips(1), false)
  assert.equal(shouldCompactDockStrips(2), true)
  assert.equal(shouldCompactDockStrips(4), true)

  // All compact strips fit -> returns null (no scroll / no clipping).
  assert.equal(computeSnappedStripsMaxHeight([38, 38, 42], 6, 220), null)

  // When strips exceed maxPx, packs whole strips from the bottom up (highest priority)
  // so no strip is ever sliced mid-text.
  assert.equal(computeSnappedStripsMaxHeight([38, 38, 170], 6, 220), 214) // 170 + 6 + 38 = 214 (Tasks scrolled cleanly above)
  assert.equal(computeSnappedStripsMaxHeight([38, 38, 42], 6, 48), 42)   // split-col shows only Queue (42px) whole

  // Single oversized expanded card falls back to maxPx so it scrolls internally.
  assert.equal(computeSnappedStripsMaxHeight([38, 260], 6, 220), 220)

  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  const termCss = readSrc('../src/styles/terminal.css')
  const i18nSrc = readSrc('../src/i18n.ts')

  assert.match(convoSrc, /className="convo-dock-strips"/, 'Conversation must group lower-priority status strips inside .convo-dock-strips')
  const stripsIdx = convoSrc.indexOf('<DockStripsStack>')
  const subwaitIdx = convoSrc.indexOf('<WaitingSubagentsBar')
  const composerIdx = convoSrc.indexOf('<ComposerSlotOf.Provider')
  assert.ok(stripsIdx > 0 && subwaitIdx > stripsIdx && composerIdx > subwaitIdx, 'WaitingSubagentsBar must sit below DockStripsStack and directly above Composer')
  assert.match(convoSrc, /<Queue items=\{convo\.queued\} compact=\{compactStrips\}/, 'Queue must fold to compact single-line when strips are stacked')
  assert.match(termCss, /\.convo-dock-strips\s*\{[^}]*max-height:[^;]*;[^}]*overflow-y:\s*auto;[^}]*scroll-snap-type:\s*y mandatory;/, '.convo-dock-strips must cap height, scroll internally, and snap to whole strips')
  assert.match(termCss, /\.convo-dock-strips-wrap\.has-more-top::before/, 'scrollable strip stack must show edge fade hint')
  assert.match(termCss, /\.convo-dock\.has-tight-strips \.agents-chat-why\.is-queue-hint/, 'non-essential queue hint must hide when strips are stacked tightly')
  assert.match(termCss, /\.convo-dock\s*>\s*\.composer\s*\{\s*flex:\s*0 0 auto;/, 'composer must never shrink below its toolbar')
  assert.match(termCss, /\.convo-dock\s*>\s*\.composer\s*>\s*\.composer-box\s*\{\s*flex:\s*none;/, 'composer-box must never collapse onto .convo-runs')
  assert.match(termCss, /\.agent-groups\.is-split\.is-split-col\s+\.convo-scroll-wrap\s*\{\s*min-height:\s*0;/, 'top/bottom split allows conversation body to shrink and scroll so composer is never clipped')
  assert.match(termCss, /@container convo-dock \(max-width:\s*460px\)[\s\S]*\.composer-plus\s*\{\s*display:\s*contents;\s*\}/, 'narrow split panes fold auxiliary composer buttons into + menu')

  for (const key of ['convo.queuedShort', 'convo.queuedOthersShort']) {
    const hits = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g'))
    assert.equal(hits?.length, 2, `expected zh and en entries for ${key}`)
  }
}

// ============================================================================
// 3. Phone command palette reachability, bottom sheet & tablet rail 44x44
// ============================================================================
{
  const agentsSrc = readSrc('../src/pages/AgentsChat.tsx')
  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  const paletteSrc = readSrc('../src/palette.tsx')
  const appCss = readSrc('../src/styles/app.css')
  const termCss = readSrc('../src/styles/terminal.css')

  assert.match(agentsSrc, /agents-phone-palette-btn[\s\S]*onClick=\{openPalette\}[\s\S]*aria-label=\{t\('palette\.title'\)\}/, 'phone agents list top bar must expose Command Palette button')
  assert.match(termCss, /\.agents-phone-palette-btn\s*\{[^}]*min-width:\s*44px;\s*min-height:\s*44px;/, 'phone list palette button must be >= 44x44')
  assert.match(convoSrc, /!inWb\s*\?\s*\[\{\s*label:\s*t\('palette\.title'\),\s*icon:\s*<Command\b[^>]*\/>,\s*onSelect:\s*openPalette\s*\}\]/, 'phone conversation overflow menu must expose Command Palette')
  assert.match(paletteSrc, /sheet=\{phoneSheet\}/, 'Command Palette must use bottom sheet mode on phone widths')
  assert.match(appCss, /@media \(any-pointer: coarse\)\s*\{\s*\.wb-rail-item\s*\{\s*width:\s*44px;\s*height:\s*44px;\s*\}\s*\}/, 'tablet rail items including Command Palette button must be 44x44 on touch devices')
  assert.match(appCss, /@media \(max-width: 599\.98px\)[\s\S]*place-items:\s*end stretch;/, 'phone Command Palette must align as bottom sheet')
  assert.match(appCss, /\.palette-close-btn\s*\{\s*min-width:\s*44px;\s*min-height:\s*44px;/, 'touch close button in palette must be >= 44x44')
}

console.log('mobile-audit-fixes: all tests passed')
