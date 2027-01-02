import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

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
  decideSplitAutoFoldSide,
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

  // Auto-fold sidebar state machine:
  // a) Enter split or restore existing split at 1180px -> fold once.
  const f1 = decideSplitAutoFoldSide({ hasSplitGroups: true, isSplitVisible: true, width: 1180, autoFolded: false, userExpanded: false })
  assert.deepEqual(f1, { fold: true, nextAutoFolded: true, nextUserExpanded: false })
  // b) User manually expands sidebar, rotates to portrait (isSplitVisible=false, hasSplitGroups=true), then rotates back to 1180px -> NEVER auto-fold again.
  const fRotPortrait = decideSplitAutoFoldSide({ hasSplitGroups: true, isSplitVisible: false, width: 820, autoFolded: true, userExpanded: true })
  assert.deepEqual(fRotPortrait, { fold: false, nextAutoFolded: true, nextUserExpanded: true })
  const fRotBack = decideSplitAutoFoldSide({ hasSplitGroups: true, isSplitVisible: true, width: 1180, autoFolded: true, userExpanded: true })
  assert.deepEqual(fRotBack, { fold: false, nextAutoFolded: true, nextUserExpanded: true })
  // c) Desktop 1440px split never auto-folds; shrinking from 1440px -> 1180px auto-folds once if user didn't manually expand.
  const fDesk = decideSplitAutoFoldSide({ hasSplitGroups: true, isSplitVisible: true, width: 1440, autoFolded: false, userExpanded: false })
  assert.deepEqual(fDesk, { fold: false, nextAutoFolded: false, nextUserExpanded: false })
  const fShrink = decideSplitAutoFoldSide({ hasSplitGroups: true, isSplitVisible: true, width: 1180, autoFolded: fDesk.nextAutoFolded, userExpanded: fDesk.nextUserExpanded })
  assert.deepEqual(fShrink, { fold: true, nextAutoFolded: true, nextUserExpanded: false })
  // d) Closing split resets flags so a later split auto-folds cleanly.
  const fExit = decideSplitAutoFoldSide({ hasSplitGroups: false, isSplitVisible: false, width: 1180, autoFolded: true, userExpanded: true })
  assert.deepEqual(fExit, { fold: false, nextAutoFolded: false, nextUserExpanded: false })
}

const {
  computeCompactStripsBudget,
  hasVisibleTasks,
  shouldCompactDockStrips,
} = await loadTs('../src/terminal/dockStripsPolicy.ts')

// ============================================================================
// 2. Stacked status strips: compact gating, live budget, priority & error banners
// ============================================================================
{
  // All-completed or empty tasks do not count as a visible strip.
  assert.equal(hasVisibleTasks(undefined), false)
  assert.equal(hasVisibleTasks([]), false)
  assert.equal(hasVisibleTasks([{ status: 'completed' }, { status: 'completed' }]), false)
  assert.equal(hasVisibleTasks([{ status: 'completed' }, { status: 'in_progress' }]), true)

  // Compact mode activates ONLY when >= 2 strips AND available space is actually tight.
  assert.equal(shouldCompactDockStrips(1, 344, 1100), false, 'single strip never needs compact mode')
  assert.equal(shouldCompactDockStrips(4, 836, 1100), false, 'desktop 1440x900 must keep normal un-folded strips')
  assert.equal(shouldCompactDockStrips(4, 836, 550), false, 'desktop 1440x900 side-by-side split has ample height')
  assert.equal(shouldCompactDockStrips(4, 1092, 768), false, 'tall portrait tablet has ample height')
  assert.equal(shouldCompactDockStrips(4, 844, 390), true, 'phone 390x844 enables compact mode')
  assert.equal(shouldCompactDockStrips(4, 732, 840), true, 'tablet landscape 1180x820 enables compact mode')
  assert.equal(shouldCompactDockStrips(2, 344, 1128), true, 'vertical split pane enables compact mode')

  // Live measured compact budget adapts to pane height & growing composer draft,
  // and keeps expanded card body list max-height within the container budget.
  const splitDefault = computeCompactStripsBudget({
    availableHeight: 276,
    siblingDockHeight: 154,
    minThreadHeight: 0,
    hasExpanded: true,
    isSplitCol: true,
  })
  assert.equal(splitDefault.maxHeight, 122)
  assert.equal(splitDefault.bodyMaxHeight, 74)

  const splitTallDraft = computeCompactStripsBudget({
    availableHeight: 276,
    siblingDockHeight: 174,
    minThreadHeight: 0,
    hasExpanded: true,
    isSplitCol: true,
  })
  assert.equal(splitTallDraft.maxHeight, 102)
  assert.equal(splitTallDraft.bodyMaxHeight, 54)
  assert.ok(splitTallDraft.bodyMaxHeight < splitDefault.bodyMaxHeight, 'internal list cap must shrink when draft grows')

  const phoneBudget = computeCompactStripsBudget({
    availableHeight: 712,
    siblingDockHeight: 218,
    minThreadHeight: 160,
    hasExpanded: false,
    isSplitCol: false,
  })
  assert.ok(phoneBudget.maxHeight >= 250 && phoneBudget.maxHeight <= 310)
  assert.equal(phoneBudget.bodyMaxHeight, 180)

  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  const agentTabsSrc = readSrc('../src/pages/agentTabs.tsx')
  const termCss = readSrc('../src/styles/terminal.css')
  const i18nSrc = readSrc('../src/i18n.ts')

  assert.match(convoSrc, /className="convo-dock-strips"/, 'Conversation must group lower-priority status strips inside .convo-dock-strips')
  const stripsIdx = convoSrc.indexOf('<DockStripsStack compact={compactStrips}>')
  const stripsEndIdx = convoSrc.indexOf('</DockStripsStack>')
  const subwaitIdx = convoSrc.indexOf('<WaitingSubagentsBar')
  const sendErrIdx = convoSrc.indexOf('convo-send-err-banner')
  const switchErrIdx = convoSrc.indexOf('model?.switchError &&')
  const composerIdx = convoSrc.indexOf('<ComposerSlotOf.Provider')
  assert.ok(stripsIdx > 0 && stripsEndIdx > stripsIdx && subwaitIdx > stripsEndIdx && composerIdx > subwaitIdx, 'WaitingSubagentsBar must sit below DockStripsStack and directly above Composer')
  assert.ok(sendErrIdx > stripsEndIdx && sendErrIdx < composerIdx, 'sendError banner must stay outside DockStripsStack so expanding WaitingSubagentsBar never hides it')
  assert.ok(switchErrIdx > stripsEndIdx && switchErrIdx < composerIdx, 'model switchError banner must stay outside DockStripsStack so expanding WaitingSubagentsBar never hides it')
  assert.match(convoSrc, /hasVisibleTasks\(convo\.tasks\)/, 'showTasks must ignore all-completed task arrays')
  assert.match(convoSrc, /convo\.queuedShortWithOthers/, 'compact Queue summary must count and label incoming peer notes')
  assert.match(convoSrc, /className="convo-queue-body"/, 'expanded Queue must scroll its body internally while keeping header and Send Now fixed')
  assert.match(convoSrc, /kids\[expandedIdx\]\.offsetTop/, 'expanding a strip in compact mode must scroll its top header into view')
  assert.match(agentTabsSrc, /showFront\(ref\.current\)[\s\S]{0,80}\[p\.front,\s*order,\s*groupCount\]/, 'AgentTabBar must NOT re-trigger showFront on fade changes')
  assert.match(termCss, /\.convo-subwait\s*\{[^}]*flex:\s*0 1 auto;[^}]*overflow:\s*hidden;/, 'WaitingSubagentsBar must shrink inside tight panes so expanded list never clips composer')
  assert.match(termCss, /\.convo-subwait-fold\.is-open\s*\{[^}]*display:\s*flex;[^}]*min-height:\s*0;/, 'expanded subwait fold must allow shrinking to scroll internally')
  assert.match(termCss, /\.convo-dock-strips-wrap\.is-compact\s*>\s*\.convo-dock-strips\s*\{[^}]*max-height:\s*var\(--dock-strips-max/, 'compact .convo-dock-strips must follow the live measured budget variable')
  assert.match(termCss, /\.convo-dock-strips-wrap\.is-compact\.has-more-top::before/, 'compact scrollable strip stack must show edge fade hint')
  assert.doesNotMatch(termCss, /scroll-snap-type:\s*y mandatory/, 'dock strips must not use brittle mandatory scroll-snap')
  assert.match(termCss, /\.convo-dock\.has-tight-strips \.agents-chat-why\.is-queue-hint/, 'non-essential queue hint must hide when strips are stacked tightly')
  assert.match(termCss, /\.convo-dock\s*>\s*\.composer\s*\{\s*flex:\s*0 0 auto;/, 'composer must never shrink below its toolbar')
  assert.match(termCss, /\.convo-dock\s*>\s*\.composer\s*>\s*\.composer-box\s*\{\s*flex:\s*none;/, 'composer-box must never collapse onto .convo-runs')
  assert.match(termCss, /\.agent-groups\.is-split\.is-split-col\s+\.convo-scroll-wrap\s*\{\s*min-height:\s*0;/, 'top/bottom split allows conversation body to shrink and scroll so composer is never clipped')
  assert.match(termCss, /@container convo-dock \(max-width:\s*460px\)[\s\S]*\.composer-plus\s*\{\s*display:\s*contents;\s*\}/, 'narrow split panes fold auxiliary composer buttons into + menu')

  for (const key of ['convo.queuedShort', 'convo.queuedOthersShort', 'convo.queuedShortWithOthers']) {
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
  assert.match(convoSrc, /!inWb\s*\?\s*\[\{\s*label:\s*t\('palette\.title'\),\s*icon:\s*<[A-Z][A-Za-z]*\b[^>]*\/>,\s*onSelect:\s*openPalette\s*\}\]/, 'phone conversation overflow menu must expose Command Palette')
  assert.match(paletteSrc, /sheet=\{phoneSheet\}/, 'Command Palette must use bottom sheet mode on phone widths')
  assert.match(appCss, /@media \(any-pointer: coarse\)\s*\{\s*\.wb-rail-item\s*\{\s*width:\s*44px;\s*height:\s*44px;\s*\}\s*\}/, 'tablet rail items including Command Palette button must be 44x44 on touch devices')
  assert.match(appCss, /@media \(max-width: 599\.98px\)[\s\S]*place-items:\s*end stretch;/, 'phone Command Palette must align as bottom sheet')
  assert.match(appCss, /\.palette-close-btn\s*\{\s*min-width:\s*44px;\s*min-height:\s*44px;/, 'touch close button in palette must be >= 44x44')
}

// ============================================================================
// 4. Batch 2 medium-severity mobile/tablet audit fixes (17 items)
// ============================================================================
{
  const appCss = readSrc('../src/styles/app.css')
  const termCss = readSrc('../src/styles/terminal.css')
  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  const agentsSrc = readSrc('../src/pages/AgentsChat.tsx')
  const scardSrc = readSrc('../src/terminal/sessionCard.tsx')
  const uiSrc = readSrc('../src/components/ui.tsx')
  const i18nSrc = readSrc('../src/i18n.ts')

  // #1 Split narrow tab bar: smaller inactive min-width + fade-r right clearance.
  assert.match(termCss, /\.agent-groups\.is-split\s+\.agent-tabs\s+\.term-tab\s*\{\s*min-width:\s*96px;/, 'split inactive tabs shrink min-width')
  assert.match(termCss, /\.agent-groups\.is-split\s+\.agent-tabs\.fade-r\s*\{\s*padding-right:\s*32px;/, 'split tab bar keeps right clearance past fade mask')

  // #2 Phone permission card: shorter placeholder, sticky amend actions, taller dock ask, sticky fallback keys.
  assert.match(i18nSrc, /'own\.amendPlaceholder':\s*'附一句给 Claude（可选）'/, 'zh amend placeholder fits 390px phone')
  assert.match(termCss, /\.convo-ask-amend-acts\s*\{[^}]*position:\s*sticky;\s*bottom:\s*0;/, 'amend actions stick to bottom of ask card')
  assert.match(termCss, /\.convo-ask-live\s+\.convo-panelwin-keys\s*\{\s*position:\s*sticky;\s*bottom:\s*0;/, 'fallback live terminal keys stay pinned at bottom')

  // #3 Queue send-now keeps compact visual height and expands touch hit target to >= 44px via ::after.
  assert.match(termCss, /\.term-root\s+\.convo-queue-now::after\s*\{\s*content:\s*'';\s*position:\s*absolute;\s*inset:\s*-9px\s+-4px;/, 'Queue Send Now button must expand touch hit area to >= 44px via ::after')

  // #5 Background tasks list failed row styling.
  assert.match(scardSrc, /'is-ended'\s*\+\s*\(x\.status === 'failed'\s*\?\s*' is-failed'\s*:\s*''\)/, 'BgTasksList marks failed ended rows with is-failed')
  assert.match(appCss, /\.scard-row\.is-failed\s+\.scard-sub\s*\{\s*color:\s*var\(--term-danger-text,\s*var\(--danger\)\);/, 'failed background task subtitle uses danger color')

  // #6 Agent list row menu in PhoneList and Picker.
  assert.match(convoSrc, /<AgentList\s+rows=\{rows\}\s+menus\s+placed=\{first\}/, 'Picker passes menus to AgentList')
  assert.match(agentsSrc, /<PhoneList[\s\S]*?menuOf=/, 'AgentsChat passes menuOf to PhoneList')
  assert.match(agentsSrc, /<AgentList\s+rows=\{shown\}\s+menus/, 'PhoneList passes menus to AgentList')

  // #7-#9 Terminal touch keybar, embedded panel keys, and following banner >= 44px.
  assert.match(termCss, /@media \(pointer: coarse\), \(any-pointer: coarse\) \{\s*\.kb-key\s*\{\s*min-width:\s*44px;\s*height:\s*44px;/, 'terminal keybar keys are >=44x44 on touch')
  assert.match(termCss, /\.convo-panelwin-key\s*\{[^}]*height:\s*44px;\s*min-height:\s*44px;/, 'embedded panel keycaps are 44px tall')
  assert.match(termCss, /\.term-following\s+\.link-btn\s*\{[^}]*min-height:\s*44px;/, 'terminal following takeover button is >=44px on touch')

  // #10 Files panel narrow container query & dock tab 44px height.
  assert.match(appCss, /\.files-dialog\s*\{\s*container-type:\s*inline-size;\s*container-name:\s*files-dialog;/, 'files-dialog defines inline-size container')
  assert.match(appCss, /@container files-dialog \(max-width:\s*520px\)/, 'files toolbar/list fold via @container files-dialog')
  assert.match(termCss, /\.convo-tray-tab\s*\{\s*height:\s*44px;\s*min-height:\s*44px;/, 'dock tabs are 44px tall on touch')

  // #11 Status bar quota stays visible at 760-959px instead of display:none.
  assert.doesNotMatch(appCss, /@media \(max-width:\s*959px\)\s*\{\s*\.wb-status-item:has\(>\s*\.wb-quota\)\s*\{\s*display:\s*none;/, 'quota must not be hidden at tablet portrait 820px')

  // #12 Corrald update notices share the unified .toasts stack, dynamic anchor, and >=44px touch hit targets (without touching InPageAlerts).
  assert.match(uiSrc, /toastAnchor/, 'ToastProvider dynamically anchors the unified .toasts stack')
  assert.doesNotMatch(uiSrc, /toasts-corner/, 'ToastProvider does not render a separate colliding .toasts-corner container')
  assert.match(appCss, /\.toast-link::after,\s*\.toast-action::after\s*\{\s*content:\s*'';\s*position:\s*absolute;\s*inset:\s*-8px\s+-2px;/, 'toast action hit area expands to 44px on touch')
  assert.match(appCss, /\.toast-close::after\s*\{\s*content:\s*'';\s*position:\s*absolute;\s*inset:\s*-8px;/, 'toast close hit area expands to 44x44 on touch')

  // #13 Corrald enable hint banner visible on tablet portrait & 44px buttons.
  assert.match(agentsSrc, /!fallbackSideShown && corraldHintBanner/, 'AgentsChat renders corrald hint banner at top when fixed sidebar is collapsed')
  assert.match(termCss, /\.convo-corrald-hint-btn\s*\{\s*min-height:\s*44px;/, 'corrald hint buttons are 44px on touch')

  // #14-#17 HostEdit sticky form-actions, seg buttons, admin delete dialog & audit export/selects.
  assert.match(appCss, /@media \(any-pointer: coarse\) and \(min-width:\s*760px\)\s*\{\s*\.form-actions\s*\{\s*bottom:\s*var\(--wb-status\);/, 'sticky form-actions clears fixed wb-status bar on tablet')
  assert.match(appCss, /\.seg button\s*\{\s*min-height:\s*44px;\s*height:\s*auto;/, 'segmented buttons are >=44px on touch')
  assert.match(appCss, /\.admin-delete-dialog\s+\.input[\s\S]*min-height:\s*44px;/, 'delete user dialog controls are 44px on touch')
  assert.match(appCss, /\.desk-btn::after\s*\{\s*content:\s*'';\s*position:\s*absolute;\s*inset:\s*-5px\s+-1px;/, 'desk-bar buttons (including audit Export CSV) expand touch hit area to 44px via ::after')
}

// ============================================================================
// 5. Batch 3 low-severity mobile/tablet audit fixes (10 items)
// ============================================================================
{
  const appCss = readSrc('../src/styles/app.css')
  const termCss = readSrc('../src/styles/terminal.css')
  const agentsSrc = readSrc('../src/pages/AgentsChat.tsx')
  const dockSrc = readSrc('../src/terminal/dock.tsx')

  // #1 Touch tab height >= 44px inside 48px tab strip.
  assert.match(termCss, /\.term-bar:has\(\.term-tabs\)\s*\{\s*height:\s*calc\(48px/, 'touch tab strip accommodates 44px tabs')
  assert.match(termCss, /\.term-tab,\s*\.term-tab-new\s*\{\s*height:\s*44px;\s*min-height:\s*44px;/, 'touch tabs must be >= 44px tall')

  // #2 Effort chip min-width 44px on touch.
  assert.match(termCss, /\.convo-runs-effort\s*\{\s*min-width:\s*44px;/, 'effort chip must be >= 44px wide on touch')

  // #3 Context popover cost row >= 44px tall on touch.
  assert.match(termCss, /\.convo-cost-row\s*\{\s*min-height:\s*44px;/, 'cost breakdown rows must be >= 44px tall on touch')

  // #4 Header background tasks badge ::after hit height >= 44px.
  assert.match(termCss, /\.convo-bar-bg::after\s*\{\s*content:\s*'';\s*position:\s*absolute;\s*inset:\s*-12px -4px;/, 'convo-bar-bg touch hit height must expand to 44px')

  // #5-#6 Phone & touch sidebar order/new buttons, search input/clear, and outside-blocked chip >= 44px.
  assert.match(termCss, /\.agents-phone\s+\.list-toolbar\s+\.list-order-btn,[\s\S]*?width:\s*44px;\s*height:\s*44px;/, 'phone list order/new buttons are 44x44')
  assert.match(termCss, /\.list-search\s*\{\s*height:\s*44px;\s*\}[\s\S]*?\.list-search-clear\s*\{\s*width:\s*44px;\s*height:\s*44px;/, 'list search and clear button are 44px on touch')
  assert.match(termCss, /\.convo-outside-blocked-chip\s*\{\s*min-height:\s*44px;/, 'outside-blocked approval chip is >= 44px tall on touch')

  // #7 Notification settings push-denied recheck button >= 44px & settings bottom padding clears wb-status.
  assert.match(appCss, /\.push-denied\s+\.link-btn\s*\{[^}]*min-height:\s*44px;\s*min-width:\s*44px;/, 'push-denied recheck button is >= 44x44 on touch')
  assert.match(appCss, /\.shell\.wb-shell\s+\.page-settings\s*\{\s*padding-bottom:\s*calc\(var\(--wb-status\)\s*\+\s*48px\);/, 'settings page clears fixed wb-status bar')

  // #9 Settings segmented theme toggle >= 44px on touch.
  assert.match(appCss, /\.setting\s+\.seg\s+button\s*\{\s*min-height:\s*44px;\s*height:\s*44px;/, 'settings theme segmented buttons are 44px on touch')

  // #10 iOS theme-color sync: overlay Dock calls refreshChromeColor on close & tablet tab strip aligns to #f6f7f9.
  assert.match(dockSrc, /refreshChromeColor\(\)/, 'overlay Dock calls refreshChromeColor on close')
  assert.match(agentsSrc, /const tabStripBar\s*=\s*!stack\s*&&\s*\(wb\b/, 'tablet workbench tab strip aligns chrome color with #f6f7f9 / #15181d')
}

// ============================================================================
// 6. Mobile/narrow .composer-plus menu only keeps upload & commands (no history)
// ============================================================================
{
  const agentsSrc = readSrc('../src/pages/AgentsChat.tsx')
  const convoSrc = readSrc('../src/terminal/Conversation.tsx')

  const plusMatch = agentsSrc.match(/<span className="composer-plus">([\s\S]*?)<\/span>\s*<span className="composer-tools-full">/)
  assert.ok(plusMatch, 'AgentsChat.tsx must render .composer-plus directly before .composer-tools-full')
  const plusBlock = plusMatch[1]
  assert.match(plusBlock, /t\('term\.upload'\)/, '.composer-plus must include upload item')
  assert.match(plusBlock, /t\('term\.commands'\)/, '.composer-plus must include commands item')
  assert.doesNotMatch(plusBlock, /sessionHistory/, '.composer-plus must not render inline sessionHistory rows')
  assert.doesNotMatch(plusBlock, /hostHistory\.open/, '.composer-plus must not render hostHistory.open row')
  assert.doesNotMatch(plusBlock, /canHostHistory/, '.composer-plus must not reference canHostHistory')
  assert.doesNotMatch(plusBlock, /putBack/, '.composer-plus must not reference putBack')

  const fullMatch = agentsSrc.match(/<span className="composer-tools-full">([\s\S]*?)<\/span>/)
  assert.ok(fullMatch, 'AgentsChat.tsx must keep .composer-tools-full')
  assert.match(fullMatch[1], /composer-history-btn/, '.composer-tools-full must keep composer-history-btn')
  assert.match(fullMatch[1], /sessionHistory/, '.composer-tools-full must keep sessionHistory menu')
  assert.match(fullMatch[1], /hostHistory\.open/, '.composer-tools-full must keep hostHistory.open menu item')
  assert.match(convoSrc, /t\('hostHistory\.open'\)/, 'Conversation.tsx overflow menu must keep hostHistory.open')
}

console.log('mobile-audit-fixes: all tests passed')
