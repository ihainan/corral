// Wave 2 Orca5 workbench integration test:
// Verifies end-to-end source wiring and behavioral invariants across
// AgentsChat.tsx, Conversation.tsx, workbench.tsx, agentTabs.tsx,
// palette.tsx, paletteLogic.ts, Settings.tsx, app.css, and terminal.css.
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

function loadPureTs(rel) {
  const src = readSrc(rel)
  const out = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
  return import(`data:text/javascript;base64,${Buffer.from(out).toString('base64')}`)
}

const agentsChatSrc = readSrc('../src/pages/AgentsChat.tsx')
const convoSrc = readSrc('../src/terminal/Conversation.tsx')
const attachSrc = readSrc('../src/terminal/attach.tsx')
const workbenchSrc = readSrc('../src/workbench.tsx')
const agentTabsSrc = readSrc('../src/pages/agentTabs.tsx')
const paletteSrc = readSrc('../src/palette.tsx')
const paletteLogicSrc = readSrc('../src/paletteLogic.ts')
const settingsSrc = readSrc('../src/pages/Settings.tsx')
const appCss = readSrc('../src/styles/app.css')
const termCss = readSrc('../src/styles/terminal.css')

// ============================================================================
// 1. Main Chunk Bundle Relief: lazy PictureDialog & TextPreview + meta imports
// ============================================================================
{
  assert.doesNotMatch(
    agentsChatSrc,
    /^import\s+\{[^}]*\}\s+from\s+['"]\.\.\/terminal\/picture['"]/m,
    'AgentsChat.tsx must not statically import from ../terminal/picture',
  )
  assert.doesNotMatch(
    agentsChatSrc,
    /^import\s+\{[^}]*\}\s+from\s+['"]\.\.\/terminal\/textPreview['"]/m,
    'AgentsChat.tsx must not statically import from ../terminal/textPreview',
  )
  assert.match(agentsChatSrc, /from '\.\.\/terminal\/pictureMeta'/)
  assert.match(agentsChatSrc, /from '\.\.\/terminal\/filePreviewMeta'/)
  assert.match(agentsChatSrc, /const PictureDialog = lazyRetry\(\(\) => import\('\.\.\/terminal\/picture'\)/)
  assert.match(agentsChatSrc, /const TextPreview = lazyRetry\(\(\) => import\('\.\.\/terminal\/textPreview'\)/)
  assert.match(agentsChatSrc, /<LazyDialogSlot[\s\S]*?<PictureDialog\b/)
  assert.match(agentsChatSrc, /<LazyDialogSlot[\s\S]*?<TextPreview\b/)

  assert.doesNotMatch(
    convoSrc,
    /^import\s+\{[^}]*\}\s+from\s+['"]\.\/(?:picture|textPreview)['"]/m,
    'Conversation.tsx must not statically import from ./picture or ./textPreview',
  )
  assert.match(convoSrc, /from '\.\/filePreviewMeta'/)
  assert.match(convoSrc, /from '\.\/pictureMeta'/)

  assert.doesNotMatch(
    attachSrc,
    /^import\s+\{[^}]*\}\s+from\s+['"]\.\/picture['"]/m,
    'attach.tsx must import lightweight helpers from ./pictureMeta',
  )
}

// ============================================================================
// 2. 1A — Per-Pane Composer 11px Context Footer & TurnEditsBadge Direct-Jump
// ============================================================================
{
  assert.match(agentsChatSrc, /className="composer-env-footer"/)
  assert.match(agentsChatSrc, /className="composer-env-host"/)
  assert.match(agentsChatSrc, /className=\{'composer-env-cwd'/)
  assert.match(agentsChatSrc, /t\('convo\.copiedPath'\)/)
  assert.match(agentsChatSrc, /className="composer-env-branch"/)
  assert.match(termCss, /\.composer-env-footer\s*\{[^}]*font-size:\s*var\(--fs-micro\);[^}]*line-height:\s*var\(--lh-micro\);/s)
  assert.match(termCss, /@container convo-dock \(max-width:\s*380px\)[\s\S]*?\.composer-env-branch/)

  // TurnEditsBadge preserves .convo-edits-pill and separates direct jump vs expand toggle.
  assert.match(convoSrc, /const TURN_EDITS_INIT_LIMIT = 5/)
  assert.match(convoSrc, /className="convo-edits-pill is-single-direct"/)
  assert.match(convoSrc, /onClick=\{\(\) => onShow\(turnKey, f\.deleted \? undefined : f\.path\)\}/)
  assert.match(convoSrc, /className="convo-edits-pill is-multi"/)
  assert.match(convoSrc, /className="convo-edits-jump"[\s\S]*?onClick=\{\(\) => onShow\(turnKey\)\}/)
  assert.match(convoSrc, /className="convo-edits-open-btn"[\s\S]*?onClick=\{\(\) => onShow\(turnKey\)\}/)
  assert.match(convoSrc, /className="convo-edits-toggle"[\s\S]*?aria-expanded=\{open\}/)
  assert.match(convoSrc, /className="convo-changes-file is-direct"[\s\S]*?onClick=\{\(\) => onShow\(turnKey, f\.path\)\}/)
  assert.match(convoSrc, /className="convo-changes-file is-deleted"/)
}

// ============================================================================
// 3. 1B — Running Subagents Pill & Workspace-Owned Worker Split Auto-Close
// ============================================================================
{
  assert.match(convoSrc, /selectRunningConfirmedChildren\(lineageChildren\)/)
  assert.match(convoSrc, /<WaitingSubagentsBar[\s\S]*?runningItems=\{runningChildren\}[\s\S]*?suppressedByOverlay=\{dictationActive\}/)
  assert.match(convoSrc, /\{workerAutoCloseBanner\}/)

  const stripsIdx = convoSrc.indexOf('<DockStripsStack compact={compactStrips}>')
  const stripsEndIdx = convoSrc.indexOf('</DockStripsStack>')
  const subwaitIdx = convoSrc.indexOf('<WaitingSubagentsBar')
  const composerIdx = convoSrc.indexOf('<ComposerSlotOf.Provider')
  assert.ok(stripsIdx > 0 && stripsEndIdx > stripsIdx && subwaitIdx > stripsEndIdx && composerIdx > subwaitIdx)

  assert.match(agentsChatSrc, /createWorkerSplitAutoCloseState/)
  assert.match(agentsChatSrc, /registerWorkerSplit\(prev/)
  assert.match(agentsChatSrc, /syncWorkerSplitStatus\(prev/)
  assert.match(agentsChatSrc, /shouldCommitWorkerSplitClose\(entry, snapshot, now\)/)
  assert.match(agentsChatSrc, /closeTabsRef\.current\(new Set\(\[entry\.identity\.tabId\]\)\)/)
  assert.match(agentsChatSrc, /<WorkerAutoCloseBanner/)
  assert.match(termCss, /\.convo-subwait\.is-running-pill\b/)
  assert.match(termCss, /\.worker-autoclose-banner\b/)
}

// ============================================================================
// 4. 1C — Desktop StatusBar Multi-Provider Quota Strip & Used/Remaining Toggle
// ============================================================================
{
  assert.match(workbenchSrc, /export function StatusBar\(\{ children, right \}/)
  assert.match(workbenchSrc, /className="wb-status-right"/)
  assert.match(agentsChatSrc, /<StatusBar[\s\S]*?right=\{[\s\S]*?<GlobalQuotaOverviewChip compact \/>/)
  assert.match(convoSrc, /formatQuotaPercent/)
  assert.match(convoSrc, /selectVisibleStatusProviders/)
  assert.match(convoSrc, /function QuotaModeToggle/)
  assert.match(convoSrc, /<QuotaModeToggle mode=\{quotaMode\} onChange=\{setQuotaMode\} \/>/)
  assert.match(appCss, /\.wb-status-right\b/)
  assert.match(appCss, /\.wb-quota-mode-seg\b/)
}

// ============================================================================
// 5. 1D — Drag File from Right Tree to Composer & Non-Blocking Right-Dock Previews
// ============================================================================
{
  assert.match(agentsChatSrc, /!hasCorralFileDrag\(e\.dataTransfer\) && e\.dataTransfer\.types\.includes\('Files'\)/)
  assert.match(agentsChatSrc, /is-file-drop-target/)
  assert.match(agentsChatSrc, /decodeCorralFileDrag\(e\.dataTransfer\.getData\(CORRAL_FILE_DRAG_MIME\)\)/)
  assert.match(agentsChatSrc, /t\('files\.dragCrossHostErr'\)/)
  assert.match(agentsChatSrc, /!isLogPic\(q\) && dock\.current && !end[\s\S]*?dock\.current\.file\(q, at, group && group\.length > 1 \? \{ group \} : undefined\)/)
  assert.match(agentsChatSrc, /isDockImagePath\(q\)/)
  assert.match(termCss, /\.composer-box\.is-file-drop-target\b/)

  // Behavioral check: file drag payload round-trip + relative path under /home/dev/workspace.
  const dragMod = await loadPureTs('../src/terminal/fileDragPayload.ts')
  const raw = dragMod.encodeCorralFileDrag({
    sessionId: 'sess-1',
    hostId: 7,
    fullPath: '/home/dev/workspace/src/app.ts',
    isDir: false,
  })
  const decoded = dragMod.decodeCorralFileDrag(raw, { hostId: 7 })
  assert.equal(decoded?.fullPath, '/home/dev/workspace/src/app.ts')
  assert.equal(dragMod.decodeCorralFileDrag(raw, { hostId: 9 }), null, 'cross-host drag must fail verification')
  const cleanCwd = '/home/dev/workspace/' .replace(/\/+$/, '')
  const rel = decoded.fullPath.startsWith(cleanCwd + '/') ? decoded.fullPath.slice(cleanCwd.length + 1) : decoded.fullPath
  assert.equal(rel, 'src/app.ts')
}

// ============================================================================
// 6. 1E — Floating Dictation Capsule CSS + Theme Undo Toast + Reopen Closed Tab
// ============================================================================
{
  assert.match(agentsChatSrc, /<div className="composer-speech-anchor">[\s\S]*?<DictationBar dictation=\{dictation\} isTouch=\{isTouch\} floatingDesktop=\{!isTouch\} \/>/)
  assert.match(termCss, /\.composer-speech-anchor\s*\{[^}]*position:\s*relative;/s)
  assert.match(termCss, /\.speech-bar\.is-floating-capsule\s*\{[^}]*height:\s*40px;[^}]*border-radius:\s*999px;/s)
  assert.match(termCss, /\.speech-pending-text\.is-fade-scroll\s*\{[^}]*mask-image:\s*linear-gradient/s)

  assert.match(settingsSrc, /applyPrefsPatchWithUndo\(\{ theme: v \}, t\('theme\.switchedToast'/)
  assert.match(paletteSrc, /applyPrefsPatchWithUndo\(\{ theme: 'light' \}, t\('theme\.switchedToast'/)
  assert.match(paletteSrc, /applyPrefsPatchWithUndo\(\{ theme: 'dark' \}, t\('theme\.switchedToast'/)
  assert.match(paletteSrc, /applyPrefsPatchWithUndo\(\{ theme: 'system' \}, t\('theme\.switchedToast'/)

  assert.match(paletteLogicSrc, /\{\s*type:\s*'reopen-closed-tab'\s*\}/)
  assert.match(agentsChatSrc, /pushClosedTabs\(prev, closedList\)/)
  assert.match(agentsChatSrc, /popReopenableTab\(closedTabsRef\.current/)
  assert.match(agentsChatSrc, /else if \(!isMac && e\.ctrlKey && e\.shiftKey && !e\.metaKey && isT\) act = \(\) => reopenClosedTab\(\)/)
  assert.doesNotMatch(agentsChatSrc, /!isMac && e\.ctrlKey && e\.shiftKey && !e\.metaKey && isT\) act = \(\) => newTab/)
  assert.match(agentTabsSrc, /label:\s*t\('tabs\.reopenClosed'\)/)
  assert.match(paletteSrc, /key:\s*'c reopen-closed-tab'[\s\S]*?title:\s*t\('tabs\.reopenClosed'\)/)
}

// ============================================================================
// 7. Round-1 Review P1-1..P1-7 & Table-2 P2-8..P2-14 Regression Guards
// ============================================================================
{
  const newAgentSrc = readSrc('../src/terminal/newAgent.tsx')
  const wtPickerSrc = readSrc('../src/terminal/WorktreePickerDialog.tsx')
  // P1-1: New agent pickers prefer host-scoped API (never blindly borrow stale session on edited host).
  assert.match(newAgentSrc, /const preferHostBrowseApi = activeHostId > 0 && currentHost\?\.auth !== 'ask'/)
  assert.match(newAgentSrc, /<RemoteDirPickerDialog[\s\S]*?preferHostApi=\{preferHostBrowseApi\}/)
  assert.match(newAgentSrc, /<WorktreePickerDialog[\s\S]*?preferHostApi=\{preferHostBrowseApi\}/)
  assert.match(wtPickerSrc, /preferHostApi && hostId > 0 \? undefined : sessionId/)

  // P1-3: Blank unstarted child subagent must NOT arm auto-close unconditionally.
  assert.match(agentsChatSrc, /hasInitialPrompt:\s*Boolean\(first\.trim\(\)\)/)
  assert.match(agentsChatSrc, /const shouldArm = Boolean\(item\.hasInitialPrompt\) \|\| isActiveWorkerStatus\(liveNow\)/)

  // P1-4: checkTick synchronously reads liveChildStatus & passes currentChildStatus into shouldCommitWorkerSplitClose.
  assert.match(agentsChatSrc, /if \(!isSettledWorkerStatus\(liveChildStatus\)\) \{[\s\S]*?syncWorkerSplitStatus/)
  assert.match(agentsChatSrc, /currentChildStatus:\s*liveChildStatus/)

  // P1-5a & P1-5b: Mobile/narrow SVG falls back to TextPreview (no 415 PictureDialog), and :line jumps preserve lines.
  assert.match(agentsChatSrc, /isSvgPath\(q\)\s*\?\s*\(setViewing\(null\), setReadingEnd\(false\), setReadingAt\(undefined\), setReading\(q\)\)/)
  assert.match(agentsChatSrc, /isSvgPath\(q\) && at \? look\(q, false, group, at\)/)

  // P1-6: TurnEditsBadge falls back to inline diff when onShow is absent/noShow (subagent & rewound views).
  assert.match(convoSrc, /const canOpenDock = Boolean\(onShow && onShow !== noShow\)/)
  assert.match(convoSrc, /renderInlineDiff\(f\)/)
  assert.match(convoSrc, /case 'answer':\s*return <Answer it=\{it\} onCopy=\{copy\} onShow=\{onShow && onShow !== noShow \? onShow : undefined\} \/>/)
  assert.match(convoSrc, /case 'turnFooter':\s*return <TurnFooter it=\{it\} onShow=\{onShow && onShow !== noShow \? onShow : undefined\} \/>/)

  // P1-7: Reopen closed tab preserves tabs whose host/session is reconnecting or loading summaries.
  assert.match(agentsChatSrc, /if \(sMissing\) return true/)
  assert.match(agentsChatSrc, /if \(sess && \(sess\.state === 'reconnecting' \|\| summaryMissing\(sess\)\)\) return true/)

  // P2-8 & P2-10: dockSink forwards opts.group; LazyDock receives hostId.
  assert.match(convoSrc, /file:\s*\(path, lines, opts\) => toFiles\.current\(\{ kind: 'file', path, lines, group: opts\?\.group \}\)/)
  assert.match(convoSrc, /<LazyDock[\s\S]*?hostId=\{agent\?\.hostId\}/)

  // P2-13 & P2-14: Coarse touch >= 44px hit areas & accessible deleted file row (no opacity: 0.78).
  assert.match(termCss, /@media \(pointer: coarse\), \(any-pointer: coarse\)[\s\S]*?\.composer-env-cwd\s*\{[^}]*min-height:\s*44px;/s)
  assert.match(termCss, /@media \(pointer: coarse\), \(any-pointer: coarse\)[\s\S]*?\.convo-edits-toggle\s*\{[^}]*min-width:\s*44px;\s*min-height:\s*44px;/s)
  assert.match(appCss, /@media \(pointer: coarse\), \(any-pointer: coarse\)[\s\S]*?\.wb-quota-mode-btn\s*\{[^}]*min-width:\s*44px;\s*min-height:\s*44px;/s)
  assert.doesNotMatch(termCss, /\.convo-changes-file\.is-deleted\s*\{[^}]*opacity:\s*0\.78/s)
}

console.log('test-orca5-workbench-integration: PASS')
