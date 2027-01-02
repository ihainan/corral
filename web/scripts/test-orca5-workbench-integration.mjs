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
const quotaPopSrc = readSrc('../src/terminal/quotaPopover.tsx')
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
  assert.match(termCss, /\.composer-env-footer\s*\{[^}]*font-size:\s*var\(--fs-note\);[^}]*line-height:\s*var\(--lh-note\);/s)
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
  assert.match(quotaPopSrc, /function QuotaModeToggle/)
  assert.match(quotaPopSrc, /<QuotaModeToggle mode=\{quotaMode\} onChange=\{setQuotaMode\} \/>/)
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
// 7. Round-1 & Round-2 Review P1-1..P1-7 & Table-2 P2-8..P2-14 Regression Guards
// ============================================================================
{
  const newAgentSrc = readSrc('../src/terminal/newAgent.tsx')
  const wtPickerSrc = readSrc('../src/terminal/WorktreePickerDialog.tsx')
  const nap = await loadPureTs('../src/terminal/newAgentPolicy.ts')
  const wsMod = await loadPureTs('../src/terminal/workerSplitAutoClose.ts')

  // P1-1: Runtime test of resolveNewAgentBrowseTarget + newAgent wiring + target-scoped worktreeCache.
  assert.equal(
    nap.resolveNewAgentBrowseTarget({ chosenSessionId: 's-1', chosenSessionHostId: 5, activeHostId: 5, hostAuth: 'key' }).preferHostApi,
    false,
  )
  assert.equal(
    nap.resolveNewAgentBrowseTarget({ chosenSessionId: undefined, activeHostId: 5, hostAuth: 'key', helperSessionId: 's-old' }).preferHostApi,
    true,
  )
  assert.match(newAgentSrc, /resolveNewAgentBrowseTarget\(\{/)
  assert.match(newAgentSrc, /<RemoteDirPickerDialog[\s\S]*?preferHostApi=\{preferHostBrowseApi\}/)
  assert.match(newAgentSrc, /<WorktreePickerDialog[\s\S]*?preferHostApi=\{preferHostBrowseApi\}/)
  assert.match(wtPickerSrc, /preferHostApi && hostId > 0 \? undefined : sessionId/)

  // P1-1 & Round-3 Fix 2: worktreeCache target-scoped isolation for BOTH listCache AND agentStateCache + clear on repo: false!
  const wtCacheSrc = readSrc('../src/terminal/worktreeCache.ts')
    .replace(
      /^import \{[^}]+\} from '\.\.\/api'\r?\n/m,
      'class ApiError extends Error { constructor(s, c, m) { super(m); this.status = s; this.code = c; } }\nconst api = (...a) => globalThis.__wtIntApi(...a);\n',
    )
    .replace(
      /^import \{[\s\S]*?\} from '\.\/worktreeLogic'\r?\n/m,
      'const normalizeDirPath = (p) => String(p || "").replace(/\\/+$/, "") || "/";\n',
    )
  const wtCacheOut = ts.transpileModule(wtCacheSrc, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
  const wtCache = await import(`data:text/javascript;base64,${Buffer.from(wtCacheOut).toString('base64')}`)
  const wtCalls = []
  globalThis.__wtIntApi = async (_m, url) => {
    wtCalls.push(url)
    if (url.includes('/sessions/sess-old/')) {
      return {
        repo: true,
        main_path: '/home/dev/old',
        worktrees: [
          { path: '/home/dev/old', main: true, branch: 'main' },
          { path: '/home/dev/current', main: false, branch: 'feat/old' },
        ],
      }
    }
    if (url.includes('/hosts/42/') && url.includes('current')) {
      return { repo: false, reason: 'norepo' }
    }
    return {
      repo: true,
      main_path: '/home/dev/new-host',
      worktrees: [{ path: '/home/dev/new-host', main: true, branch: 'new' }],
    }
  }
  const fromSess = await wtCache.fetchHostWorktrees('sess-old', 42, '/home/dev/current')
  assert.equal(fromSess.main_path, '/home/dev/old')
  assert.equal(wtCache.getCachedWorktreeForDir(42, '/home/dev/current', 'sess-old')?.mainPath, '/home/dev/old')
  // Before host:42 even responds, sess-old metadata MUST NOT leak into host:42!
  assert.equal(wtCache.getCachedWorktreeForDir(42, '/home/dev/current', undefined), null)
  // Seed stale host:42 metadata (e.g. from pre-edit host), then query host:42 returning { repo: false, reason: 'norepo' } -> MUST clear stale metadata!
  wtCache.recordAgentWorktree(42, '/home/dev/current', { path: '/home/dev/current', main: '/home/dev/old', branch: 'stale' })
  assert.equal(wtCache.getCachedWorktreeForDir(42, '/home/dev/current', undefined)?.mainPath, '/home/dev/old')
  const fromHostNoRepo = await wtCache.fetchHostWorktrees(undefined, 42, '/home/dev/current')
  assert.equal(fromHostNoRepo.repo, false)
  assert.equal(
    wtCache.getCachedWorktreeForDir(42, '/home/dev/current', undefined),
    null,
    'host:42 norepo response must clear stale agentStateCache metadata instead of returning /home/dev/old',
  )
  // sess-old remains intact in its own namespace.
  assert.equal(wtCache.getCachedWorktreeForDir(42, '/home/dev/current', 'sess-old')?.mainPath, '/home/dev/old')
  // Round-4 P1: When sess-old summary & sessionCard git info refresh AGAIN after host:42 returned norepo,
  // they write into sess:sess-old ONLY and MUST NEVER re-pollute host:42!
  wtCache.recordAgentWorktreesFromSessions([
    {
      id: 'sess-old',
      host_id: 42,
      meta: {
        t: 'herdr',
        workspaces: [
          {
            agents: [
              {
                cwd: '/home/dev/current',
                worktree: { path: '/home/dev/current', main: '/home/dev/old', branch: 'feat/old' },
              },
            ],
          },
        ],
      },
    },
  ])
  wtCache.recordGitInfoWorktree(
    42,
    {
      repo: true,
      dir: '/home/dev/current',
      root: '/home/dev/current',
      worktree: true,
      worktree_main: '/home/dev/old',
      branch: 'feat/old',
    },
    'sess-old',
  )
  assert.equal(
    wtCache.getCachedWorktreeForDir(42, '/home/dev/current', undefined),
    null,
    'sess-old summary & git info refresh must NEVER re-pollute host:42 after norepo',
  )
  assert.equal(wtCache.peekCachedWorktrees(42, '/home/dev/current', undefined)?.repo, false)
  assert.equal(wtCache.getCachedWorktreeForDir(42, '/home/dev/current', 'sess-old')?.mainPath, '/home/dev/old')
  assert.equal(wtCalls.length, 2)

  // Peer-session sharing on same host (10c-2) + authoritative norepo override guard:
  wtCache.recordAgentWorktreesFromSessions([
    {
      id: 'sess-a1',
      host_id: 1,
      meta: {
        t: 'herdr',
        workspaces: [
          {
            agents: [
              {
                cwd: '/home/dev/projects/repo-b-wt',
                worktree: {
                  path: '/home/dev/projects/repo-b-wt',
                  main: '/home/dev/projects/repo-b',
                  branch: 'feat/repo-b',
                },
              },
            ],
          },
        ],
      },
    },
  ])
  assert.deepEqual(
    wtCache.getCachedWorktreeForDir(1, '/home/dev/projects/repo-b-wt', 'sess-a2'),
    {
      worktree: true,
      path: '/home/dev/projects/repo-b-wt',
      mainPath: '/home/dev/projects/repo-b',
      branch: 'feat/repo-b',
    },
    'peer session sess-a2 on host 1 must share sess-a1 harvested worktree metadata',
  )
  assert.equal(
    wtCache.getCachedWorktreeForDir(1, '/home/dev/projects/repo-b-wt', undefined),
    null,
    'host:1 target (sessionId === undefined) must NEVER inherit peer session metadata',
  )
  globalThis.__wtIntApi = async (_m, url) => {
    wtCalls.push(url)
    return { repo: false, reason: 'norepo' }
  }
  const peerNoRepo = await wtCache.fetchHostWorktrees('sess-a2', 1, '/home/dev/projects/repo-b-wt')
  assert.equal(peerNoRepo.repo, false)
  assert.equal(
    wtCache.getCachedWorktreeForDir(1, '/home/dev/projects/repo-b-wt', 'sess-a2'),
    null,
    'sess-a2 authoritative norepo must clear peer-host fallback',
  )
  wtCache.recordAgentWorktreesFromSessions([
    {
      id: 'sess-a1',
      host_id: 1,
      meta: {
        t: 'herdr',
        workspaces: [
          {
            agents: [
              {
                cwd: '/home/dev/projects/repo-b-wt',
                worktree: {
                  path: '/home/dev/projects/repo-b-wt',
                  main: '/home/dev/projects/repo-b',
                  branch: 'feat/repo-b',
                },
              },
            ],
          },
        ],
      },
    },
  ])
  assert.equal(
    wtCache.getCachedWorktreeForDir(1, '/home/dev/projects/repo-b-wt', 'sess-a2'),
    null,
    'sess-a1 refresh must NOT override sess-a2 fresh authoritative norepo',
  )
  assert.match(newAgentSrc, /const wtScope =\s*preferHostBrowseApi \|\| !browseSessionId[\s\S]*?const wtTargetKey = `\$\{wtScope\}\\0/)
  assert.match(newAgentSrc, /getCachedWorktreeForDir\(activeHostId, dir, browseSessionId\)/)
  assert.match(newAgentSrc, /const wtExplicitNoRepo = Boolean\(\s*wtResolvedData && !wtResolvedData\.repo && wtResolvedData\.reason !== 'timeout' && wtResolvedData\.reason !== 'oldgit',?\s*\)/)
  assert.match(newAgentSrc, /const effectiveLinkedWtInfo = wtExplicitNoRepo \? null : linkedWtInfo/)
  assert.match(readSrc('../src/terminal/sessionCard.tsx'), /recordGitInfoWorktree\(hostId, resolved, sid\)/)

  // P1-3: Initial prompt sent flag derived from r.prompt_sent === true for Devin or autoSendFirst for other agents.
  assert.match(
    newAgentSrc,
    /const initialPromptSent =\s*useKind === 'devin'\s*\?\s*Boolean\(launchFirst\.trim\(\)\) && r\.prompt_sent === true\s*:\s*autoSendFirst/,
  )
  assert.match(agentsChatSrc, /hasInitialPrompt:\s*Boolean\(meta\?\.initialPromptSent\)/)

  // P1-4: Runtime test of reconcileWorkerLifecycleStatus + checkTick wiring.
  assert.equal(wsMod.reconcileWorkerLifecycleStatus('idle', 'working', true), 'active')
  assert.equal(wsMod.reconcileWorkerLifecycleStatus('idle', 'blocked', true), 'blocked')
  assert.equal(wsMod.reconcileWorkerLifecycleStatus('idle', 'idle', false), 'unknown')
  assert.equal(wsMod.isActiveWorkerStatus('active'), true)
  assert.match(agentsChatSrc, /reconcileWorkerLifecycleStatus\(/)
  assert.match(agentsChatSrc, /if \(!isSettledWorkerStatus\(reconciledCommit\)\) \{[\s\S]*?syncWorkerSplitStatus/)
  assert.match(agentsChatSrc, /currentChildStatus:\s*reconciledCommit/)

  // P1-5a & P1-5b: Mobile/narrow SVG falls back to TextPreview (no 415 PictureDialog), and :line jumps preserve lines.
  assert.match(agentsChatSrc, /isSvgPath\(q\)\s*\?\s*\(setViewing\(null\), setReadingEnd\(false\), setReadingAt\(undefined\), setReading\(q\)\)/)
  assert.match(agentsChatSrc, /isSvgPath\(q\) && at \? look\(q, false, group, at\)/)

  // P1-6: TurnEditsBadge falls back to inline diff when onShow is absent/noShow (subagent & rewound views).
  assert.match(convoSrc, /const canOpenDock = Boolean\(onShow && onShow !== noShow\)/)
  assert.match(convoSrc, /renderInlineDiff\(f\)/)
  assert.match(convoSrc, /case 'answer':\s*return <Answer it=\{it\} onCopy=\{copy\} onShow=\{onShow && onShow !== noShow \? onShow : undefined\} \/>/)
  assert.match(convoSrc, /case 'turnFooter':\s*return <TurnFooter it=\{it\} onShow=\{onShow && onShow !== noShow \? onShow : undefined\} \/>/)

  // P1-7 & Round-3 Fix 3: Reopen closed tab uses classifyClosedTabAvailability + closedMissingSinceRef (never closedAt).
  assert.match(agentsChatSrc, /const closedMissingSinceRef = useRef\(new Map<string, number>\(\)\)/)
  assert.match(agentsChatSrc, /syncClosedMissingSince\(/)
  assert.match(agentsChatSrc, /classifyEntry:\s*classifyClosedEntry/)
  assert.match(agentsChatSrc, /classifyClosedTabAvailability\(\{/)
  assert.doesNotMatch(agentsChatSrc, /nowMs - entry\.closedAt < MISSING_MS/)

  // P2-8 & P2-10: dockSink forwards opts.group; LazyDock receives hostId.
  assert.match(convoSrc, /file:\s*\(path, lines, opts\) => toFiles\.current\(\{ kind: 'file', path, lines, group: opts\?\.group \}\)/)
  assert.match(convoSrc, /<LazyDock[\s\S]*?hostId=\{agent\?\.hostId\}/)

  // P2-13 & P2-14: Coarse touch >= 44px hit areas & accessible deleted label contrast (light #991b1b >= 6.5:1, no opacity: 0.78).
  assert.match(termCss, /@media \(pointer: coarse\), \(any-pointer: coarse\)[\s\S]*?button\.composer-env-cwd::after,\s*\.convo-runs\.in-env button\.convo-runs-item::after\s*\{[^}]*top:\s*-6px;\s*bottom:\s*-18px;\s*left:\s*min\(-4px,\s*calc\(50% - 22px\)\);\s*right:\s*min\(-4px,\s*calc\(50% - 22px\)\);/s)
  assert.match(termCss, /@media \(pointer: coarse\), \(any-pointer: coarse\)[\s\S]*?\.convo-edits-toggle\s*\{[^}]*min-width:\s*44px;\s*min-height:\s*44px;/s)
  assert.match(appCss, /@media \(pointer: coarse\), \(any-pointer: coarse\)[\s\S]*?\.wb-quota-mode-btn\s*\{[^}]*min-width:\s*44px;\s*min-height:\s*44px;/s)
  assert.doesNotMatch(termCss, /\.convo-changes-file\.is-deleted\s*\{[^}]*opacity:\s*0\.78/s)
  assert.match(termCss, /\.convo-del-tag\s*\{[^}]*color:\s*color-mix\(in srgb, var\(--term-danger-text\) 72%, var\(--term-fg\)\);/s)
}

// ============================================================================
// 8. StatusBar CWD Consolidation, Quota Popover Redesign & Desktop Context Menus
// ============================================================================
{
  const treeSrc = readSrc('../src/terminal/HostProjectTree.tsx')
  const newAgentSrc = readSrc('../src/terminal/newAgent.tsx')

  // Task 1: StatusFacts shows clickable cwd + fallbackBranch; AgentsChat hides composer-env-footer on single-pane desktop
  assert.match(convoSrc, /<StatusFacts[\s\S]*?cwd=\{agent\?\.cwd\}[\s\S]*?fallbackBranch=\{fallbackBranch\}/)
  assert.match(convoSrc, /className="wb-status-cwd"/)
  assert.match(agentsChatSrc, /const splitCrossCwd =/)
  assert.match(agentsChatSrc, /envCwd=\{envCwd\}/)
  assert.match(agentsChatSrc, /fallbackBranch=\{paneGitBranch\}/)
  assert.match(appCss, /\.wb-status-cwd\s*\{[^}]*max-width:\s*200px;[^}]*font-family:\s*var\(--font-mono\);/s)
  assert.match(appCss, /@media \(max-width:\s*959px\)[\s\S]*?\.wb-status-cwd\s*\{\s*max-width:\s*112px;\s*\}/)

  // Task 2: 348px lazy-loaded quota popovers with separated Context vs Subscription, leading icons, all-groups & mode-consistent bars
  assert.match(convoSrc, /const QUOTA_POP_WIDTH = 348/)
  assert.match(convoSrc, /\{!statusAt && <QuotaSection quota=\{quota\} where=\{where\} \/>\}/)
  assert.match(convoSrc, /className="wb-quota-ico"[\s\S]*?<AgentIcon program=\{agentProgram\} size=\{12\} bare \/>/)
  assert.match(convoSrc, /className="wb-quota-ico"[\s\S]*?<AgentIcon program=\{providerIconProgram\(p\.provider\)\} size=\{12\} bare \/>/)
  assert.match(convoSrc, /const LazyQuotaChipPopover = lazyRetry\(\(\) => import\('\.\/quotaPopover'\)/)
  assert.match(convoSrc, /const LazyGlobalQuotaOverviewPopover = lazyRetry\(\(\) => import\('\.\/quotaPopover'\)/)
  assert.match(convoSrc, /<LazyDialogSlot reset=\{LazyQuotaChipPopover\.reset\}/)
  assert.match(convoSrc, /<LazyDialogSlot reset=\{LazyGlobalQuotaOverviewPopover\.reset\}/)
  assert.match(convoSrc, /function PendingUserBubble\(/)
  assert.match(convoSrc, /const supersededByLog = p\.after !== undefined && latestSeq > p\.after/)
  assert.match(quotaPopSrc, /export function QuotaChipPopover\(/)
  assert.match(quotaPopSrc, /export function GlobalQuotaOverviewPopover\(/)
  assert.match(quotaPopSrc, /groups!\.map\(\(g\) =>/)
  assert.match(quotaPopSrc, /const barPct = isExpired/)
  assert.match(quotaPopSrc, /shown\?\.remaining_credits/)
  assert.match(quotaPopSrc, /className="wb-quota-pop-foot"/)
  assert.match(quotaPopSrc, /className="wb-quota-pop-toolbar"/)
  assert.match(quotaPopSrc, /className="wb-quota-pop-win"/)
  assert.match(quotaPopSrc, /className="wb-quota-pop-model"/)
  assert.match(quotaPopSrc, /wb\.quotaOverviewUsed/)
  assert.match(appCss, /\.wb-quota-pop\s*\{[^}]*width:\s*min\(348px,\s*calc\(100vw - 24px\)\);/s)
  assert.match(appCss, /\.wb-quota-pop-pct\s*\{[^}]*flex:\s*none;\s*white-space:\s*nowrap;\s*text-align:\s*right;/s)

  // Task 3: Desktop right-click (onContextMenu) menus with modifier-key & selection preservation
  assert.match(treeSrc, /kind:\s*'host'[\s\S]*?kind:\s*'dir'/)
  assert.match(treeSrc, /t\('host\.editTitle'\)/)
  assert.match(treeSrc, /t\('tree\.copyBranch'\)/)
  assert.match(newAgentSrc, /const \[histCtxMenu,\s*setHistCtxMenu\]/)
  assert.match(newAgentSrc, /<MenuLayer[\s\S]*?anchor=\{histCtxMenu\.anchor\}[\s\S]*?at="point"[\s\S]*?sheet=\{false\}/)
  assert.match(convoSrc, /function shouldOpenTurnContextMenu/)
  assert.match(convoSrc, /window\.getSelection\(\)\?\.toString\(\)\.trim\(\)/)
  assert.match(convoSrc, /function PathCode[\s\S]*?onContextMenu=/)
  assert.match(convoSrc, /function TurnEditsBadge[\s\S]*?openFileCtx/)
}

console.log('test-orca5-workbench-integration: PASS')
