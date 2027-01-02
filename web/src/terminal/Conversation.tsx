import { askTask, taskTaken, TASK_ASK_FOR, type TaskAsked } from './bgTaskOpen'
import { DRAFTS_EVENT, hasAgentDraft } from './drafts'
import { createContext, Fragment, memo, useCallback, useContext, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type ComponentProps, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { Activity, ArrowDown, ArrowDownAZ, ArrowLeftRight, ArrowUp, ArrowUpDown, Ban, Bell, Bot, Check, ChevronDown, ChevronLeft, ChevronRight, ChevronUp, ChevronsDownUp, ChevronsUpDown, Clock, Columns2, Copy, Cpu, Download, ExternalLink, Eye, FilePen, FileText, Folder, FolderOpen, Gauge as GaugeIcon, GitBranch, GitCompareArrows, GitFork, Hand, History, Image as ImageIcon, ImageOff, Info, Keyboard, Layers, ListChecks, ListFilter, ListOrdered, Loader, LogOut, MessageSquare, MessageSquarePlus, MessagesSquare, MoreHorizontal, MoreVertical, PanelLeft, PanelRight, PencilLine, Pin, Plus, Radar, RotateCcw, RotateCw, Search, Send, Server, Settings, Shield, ShieldOff, Sparkles, SquarePlus, SquareSlash, SquareTerminal, Target, TextCursorInput, TriangleAlert, Waypoints, WifiOff, Wrench, X } from 'lucide-react'
import { effortName, getI18nRev, getLang, hasKey, relTime, t, type I18nKey } from '../i18n'
import { api, ApiError, authGen, errorText, onAuthChange, type Forward } from '../api'
import { useSession } from '../app'
import { refreshChromeColor, setPrefs, usePrefs } from '../prefs'
import { openSettingsModal } from '../pages/settingsModal'
import { effectiveWindowTone, formatForecastSummary, isSubscriptionStale, providerIconProgram, quotaWindowCapturedAt, subscriptionWindowForecast, type ForecastWindowKind, type SubQuotaCredits, type SubQuotaScopedLimit, type SubscriptionItem, type SubscriptionsListResponse, type SubQuotaWindow } from './subscriptions'
import { dropPickInTab, OPEN_PICKER, type OpenPickerDetail } from '../pages/agentTabs'
import { openPalette, PALETTE_CMD_KEY, PALETTE_KEY } from '../palette'
import { PALETTE_ACTION_EVENT, type PaletteAction } from '../paletteLogic'
import { ReconnectBanner } from './ReconnectBanner'
import { asHeld, buildAgentGroups, buildHostFilterChips, dayStart, formatIdleFoldLabel, hostFilterAriaKey, IDLE_CHILDREN_KEEP, idleFoldKey, isGroupCollapsed, isGroupCollapsedByDefault, isLiveBlocked, listOrder, mergeAndSortChildren, migrateLegacyGroupIds, otherWaitingAgents, pinned, rowMatchesQuery, showWhenParentCollapsed, sliceFoldedGroup, splitIdleChildEntries, splitRowTasks, todoReasonOf, type AgentGroup, type ChildRowEntry, type ConvoListRow, type OrderOpts, type RowCmds, type RowTask, visibleChildTasks, waitingBannerTarget } from './agentOrder'
import { attachFilterStrip, revealFocusedFilterChip } from './filterStrip'
import { resolvePaneHeader } from './agentTabPolicy'
import { sanitizeDisplaySnippet } from './displaySanitizer'
import { buildWorkItems, collapsedParentCounts, conversationRunningItems, countBgWork, createIdleExpandedStore, createOpenTaskRegistry, filterHostCmds, formatBgRunningNote, isHostTitleCut, parentChildCounts, parentToggleLabels, reconcileBgSummaryWithRunning, resolveAgentBgTasks, resolveAgentDisplayStatus, resolveBgCmdPanel, resolveHeaderBgBadge, shouldKeepBgSheetOpen, shouldShowHeaderBgNote, shouldShowRunningStrip, shouldSuppressHeaderBgStatus, stampAgeMs, summarizeBgTasks, type AgentBgTasks, type BgCmdExitInfo, type ParentChildCounts, type RedirectFile } from './sideState'
import { bgTaskState, formatBgTaskTime, formatBgTaskTipTime, formatRunningWorkSummary, formatTasksSummary, formatWorkPanelKindLabel } from './bgTaskFormat'
import { Confirm, copyText, Dialog, DialogHead, isCoarse, Menu, MenuLayer, swallowNextClick, useToast, type MenuItem } from '../components/ui'
import { placePopoverLeft, shouldCloseOnScroll, type PopoverSide } from '../components/popoverScroll'
import { AppLink, openInNewTab } from '../components/AppLink'
import { setSuppressedAlertTargets } from '../components/inPageAlertSuppress'
import { useCorraldSideBanner } from '../components/CorraldHintBanner'
import { StatusItem, usePhoneScreen, useWorkbench } from '../workbench'
import { CHANGES_PANEL_KEY, changesPanelKey, composing, FILES_PANEL_KEY, filesPanelKey, FIND_IN_CONVO_KEY, findInConvoKey, foldAllKey, helpKey, jumpKey, MODEL_PICK_KEY, modelPickKey, onMac, pickKey, RAIL_KEYS, sideKey, SPLIT_TOGGLE_KEY, SUBS_OPEN_KEY, switchKey, TAB_NEXT_KEY, TAB_PREV_KEY, takenFromTerminal, TERM_VIEW_KEY, terminalHasKeys, termViewKey } from './pageKeys'
import { PanelWindow, preloadPaneTerminal } from './PanelWindow'
import { onPaneTerminalClaim, resolveTermViewKeep } from './termViewKeep'
import { alignRenderFloorForClosedFold, BOTTOM_COLLAPSE_DIST_PX, BOTTOM_COLLAPSE_IDLE_MS, computeQuietTiming, computeRenderFloor, INITIAL_VISIBLE_ITEMS, shouldCollapseWindowAtBottom, sliceOversizedOutput, UNREAD_TAIL_INCLUDE_MAX, VISIBLE_ITEMS_STEP, visibleTailCountForIndex } from './convoPerf'
import { firstShown, isShown, modalShown, useEffectOnChange, useOnHide } from '../shown'
import { keepNames, keptNames, local, onClearUserStorage, subscribeKeptNames, toggleKeptName } from '../storage'
import { useFlip } from '../flip'
import { CodeSpanOf, ConvoLinkOpenContext, FileLinkOf, HighlightOf, Markdown } from './markdown'
import { codeRef, type LineSpan } from './paths'
import { Hunks } from './hunks'
import type { ChangesAgainst, ChangesReviewSend } from './changesView'
import { dockKept, keepDock, shouldConfirmDockClose, type DockTab } from './dockState'
import type { DockSink, FilesAsk } from './dock'
import { extractAllTurnEdits, type ThreeScopeAgainst } from './threeScopeDiffPolicy'
import { canShowInlineTerminalToggle } from './mobileRoundTripPolicy'
import { useSubConvo } from './subagent'
import { advanceSubagentTrail, supportsSubScan, useSubScan, type SubScanAgent } from './subscan'
import { deduplicateSubagentTools, isPureSubagentWorkGroup, isSubagentDispatchTool, isSubBatchExpanded, setSubBatchExpanded, subBatchExpandKey, summarizeDispatchedSubagents } from './subagentSummary'
import { NEW_AGENT } from './newAgentIntent'
import { NEW_AGENT_KEY } from './newAgentPolicy'
import { Code } from './Code'
import { LazyDialogSlot, lazyRetry } from '../components/lazyDialog'
const ConvoSearchPanel = lazyRetry(() => import('./convoSearchPanel').then((m) => ({ default: m.ConvoSearchPanel })))
const ConvoTurnsPanel = lazyRetry(() => import('./convoTurnsPanel').then((m) => ({ default: m.ConvoTurnsPanel })))
const LazySessionCard = lazyRetry(() => import('./sessionCard').then((m) => ({ default: m.SessionCard })))
const LazyMobileWorkspaceSheet = lazyRetry(() => import('./MobileWorkspaceSheet').then((m) => ({ default: m.MobileWorkspaceSheet })))
const LazyAgyBusyRestartDialog = lazyRetry(() => import('./AgyBusyRestartDialog').then((m) => ({ default: m.AgyBusyRestartDialog })))
const LazyBgTasksSheetDialog = lazyRetry(() => import('./sessionCard').then((m) => ({ default: m.BgTasksSheetDialog })))
const LazyQuotaChipPopover = lazyRetry(() => import('./quotaPopover').then((m) => ({ default: m.QuotaChipPopover })))
const LazyGlobalQuotaOverviewPopover = lazyRetry(() => import('./quotaPopover').then((m) => ({ default: m.GlobalQuotaOverviewPopover })))
import { ConvoRail, railCell, type RailTurn } from './convoRail'
import { IMAGE_EXT, previewable } from './filePreviewMeta'
import { readError, useObjectURL } from './pictureMeta'
import { previewOf } from './convoTurns'
import { itemKey } from './convoSearch'
import { AgentIcon, AgentIconBadge, agentMark, ModelGlyph } from './agentIcons'
import { MuxBadge } from './muxIcons'
import { stripTrailingMuxSuffix } from './sessionName'
import { isPi, matchQuery } from './agents'
import { callOut, keptEntries, onForgetConversations } from './conversation'
import { convoNoneCopy, convoNoneTitleKey, convoReadyEmptyCopy, shouldHideConvoNoneForAsk } from './convoLocateState'
import { shouldRenderPendingStreamForConvoNone, shouldTriggerReturnFromTerminal } from './uxStaleTransitions'
import { shouldShowConvoQueue } from './uxQueueProvisional'
import { diagIssueKey, diagReasonKey, hostDiagnosticsHref, type ConvoDiagHint } from './hostDiagnostics'
import { collectWaitingAlertTargets, selectRunningConfirmedChildren, selectWaitingConfirmedChildren } from './waitingSubagents'
import { buildChildReceipts, summarizeParentChildStatus } from './childReceipts'
import { WaitingSubagentsBar } from './WaitingSubagentsBar'
import { computeCompactStripsBudget, hasVisibleTasks, shouldCompactDockStrips } from './dockStripsPolicy'
import { ShowTerminal } from './showTerminal'
import { isAgyQuotaLimitApiError, isAgyQuotaLimitTrouble } from './agyAccountSwitchLogic'
import { openAgyAccountSwitchModal } from './agyAccountSwitchModal'
import { FileTypeIcon } from './fileIcons'
import { categoryIcon, stepIcon, taskIcon, ThinkIcon, WorkIcon } from './stepIcons'
import { shouldShowSwarmCard, SwarmCard } from './SwarmCard'
import { deduplicateToolCalls, taskEventMeta, toolObjectIsCode, type FoldStepSummary } from './stepFormat'
import { computeFolds } from './convoFolds'
import type { CardActs, CardData, CardGitSummary } from './sessionCard'
import type { AgyOtherAccountQuota, Convo, ConvoAcpLive, ConvoAnswer, ConvoBind, ConvoCost, ConvoQuota, ConvoQuotaWindow, ConvoEntry, ConvoShell, ConvoHunk, ConvoMeta, ConvoPart, ConvoPermissionRequest, ConvoQueued, ConvoRunning, ConvoTask, ConvoTool, ConvoTrouble, ConvoEvent } from './conversation'
import { agentName } from './askText'
import { duration, hhmm, when } from './convoTime'
import { category, clearSharedItemsCachePool, createItemsCache, describeEditsBadge, getOrCreateSessionItemsCache, getPartKey, isDeleteWithoutLines, isNote, items, ms, partTime, sameEdits, toolName, toolRunningVerbLabel, toolVerbLabel, underWay, verbOf, VERB_SAID, type Category, type Edits, type Item } from './convoItems'
import { clearAllSwrCaches, formatSwrKey, GIT_SWR_FRESH_MS, gitSwrCache, type GitSwrSnapshot } from './swrCache'
import { selectActiveStep, waitKindOfTool } from './activeStep'
import { collectVisibleWorkSteps, resolveWorkHeaderText, toolShownStorageKey, type VisibleStepEntry } from './workGroup'
import { resolveWorkRunningState } from './workState'
import { approveDefaultTranslate, declineDefaultTranslate, useThoughtTranslation } from './thoughtTranslate'
import { parseApiError, type ParsedApiError } from './apiError'
import {
  formatQuotaPercent,
  readQuotaDisplayMode,
  selectVisibleStatusProviders,
  writeQuotaDisplayMode,
  type QuotaDisplayMode,
} from './quotaDisplay'
import {
  AGY_PRELOGIN_PROBE_COOLDOWN_MS,
  agyMismatchDismissKey,
  buildSyncedQuotaEntry,
  clearLatestSyncedQuota,
  emitSubscriptionQuotaInvalidate,
  formatShortAccountPrefix,
  getLatestSyncedQuota,
  mergeQuotaSeen,
  onSubscriptionQuotaInvalidate,
  onSubscriptionQuotaSync,
  parseRestartBusyConfirmExtra,
  pickMostUsedQuotaWindow,
  pickQuotaPlan,
  quotaPlanLabel,
  quotaTitleText,
  shouldApplyQuotaSync,
  shouldFetchAgyChipCache,
  shouldPreserveQuotaLast,
  shouldProbeUnknownAgyBinding,
  shouldProceedPendingAutoRestart,
  shouldRenderAgyChipWithoutWindows,
  shouldShowAgyChipAccountPrefix,
  shouldTriggerWatchedAgyLiveRefresh,
  type RestartBusyConfirmExtra,
  type SubscriptionQuotaSyncEvent,
  type SyncQuotaProvider,
} from './quotaPlan'
import { canMarkModelAsCurrent, modelChipView, shouldShowRuns } from './modelChipPolicy'
import { initialPickerHighlight, nextPickerHighlight, rankSearchMatches } from './pickerNav'
import { disambiguateCostModels, formatDevinCostParts } from './costFormat'
import { peerClickHow, resolvePeerSender, type ConvoPeerInfo, type PeerPickHow } from './peerSender'
import { buildFailureFixDraft, isClaudeAgent, parsePendingBangCommand, type BangCardData } from './shellCard'
import { parseReviewCommentsMessage } from './reviewComments'
import { ShellCommandCard } from './ShellCommandCard'
import { resolveSubPeers } from './sideState'
import { formatCodexModeLabel, isCodexAutoReview } from './codexMode'
import { computeElapsedMs, findCurrentTurnStartTs, formatElapsedClock, resolveActiveTurnStart, resolveRunningBarInfo, resolveRunningBarTokensText, shouldShowRunningBar, shouldSuppressHeaderWorkingStatus, shouldSuppressInlineLiveWork } from './runningStatusBar'

const PeerCtx = createContext<{
  peers?: Record<string, ConvoPeerInfo>
  peerTitles?: ReadonlyMap<string, string>
  okAt?: number
  failing?: boolean
  onOpenPeer?: (sessionId: string, pane: string | undefined, how?: PeerPickHow, href?: string) => void
}>({})
const WaitSince = createContext<number | undefined>(undefined)
const AgySwitchCtx = createContext<{ hostId: number; hostName?: string; agySid?: string } | undefined>(undefined)
// On-demand loaders for secondary overlays/panels (Dock, ChangesView,
// SideQuestion) so they split out of the synchronous initial entry bundle.
type DockModule = typeof import('./dock')
type ChangesViewModule = typeof import('./changesView')
type SideQuestionModule = typeof import('./sideQuestion')

function createOnDemandLoader<M>(importer: () => Promise<M>) {
  let cached: M | null = null
  let inFlight: Promise<M> | null = null
  const load = (): Promise<M> => {
    if (cached) return Promise.resolve(cached)
    inFlight ??= importer().then(
      (m) => (cached = m),
      (e) => {
        inFlight = null
        throw e
      },
    )
    return inFlight
  }
  return { get: () => cached, load }
}

const dockLoader = createOnDemandLoader<DockModule>(() => import('./dock'))
const changesViewLoader = createOnDemandLoader<ChangesViewModule>(() => import('./changesView'))
const sideQuestionLoader = createOnDemandLoader<SideQuestionModule>(() => import('./sideQuestion'))

function useOnDemandModule<M>(loader: { get: () => M | null; load: () => Promise<M> }): M | null {
  const [mod, setMod] = useState<M | null>(() => loader.get())
  useEffect(() => {
    if (mod) return
    let live = true
    void loader.load().then(
      (m) => {
        if (live) setMod(() => m)
      },
      () => {},
    )
    return () => {
      live = false
    }
  }, [loader, mod])
  return mod
}

function LazyDock(props: ComponentProps<DockModule['Dock']>) {
  const mod = useOnDemandModule(dockLoader)
  if (!mod) return null
  return <mod.Dock {...props} />
}

function LazyChangesView(props: ComponentProps<ChangesViewModule['ChangesView']>) {
  const mod = useOnDemandModule(changesViewLoader)
  if (!mod) return null
  return <mod.ChangesView {...props} />
}

function LazySideQuestion(props: ComponentProps<SideQuestionModule['SideQuestion']>) {
  const mod = useOnDemandModule(sideQuestionLoader)
  if (!mod) return null
  return <mod.SideQuestion {...props} />
}

// The conversation view: the agent's log as turns, over the terminal (which
// stays mounted under it). Each turn is what the person wrote, then one line
// for all the agent did meanwhile ("worked for 2m 14s", opened on demand:
// a grey line a step), then its answer with what it changed. While it
// works, the turn's steps show as they come, the one under way last.
// Messages are still typed in the composer or the terminal: the view only
// reads. The composer (Terminal.tsx's) sits under the thread, in its column,
// with what the session runs with under it.








function count(cat: Category, n: number): string {
  return t(`convo.n.${cat}${n === 1 ? '1' : ''}` as I18nKey, { n })
}

// What the agent says on its way that is only that — a line or two before a
// step ("Let me look at the code first") — drawn a step quieter than what it
// concludes. Not by where it stands alone: a finding of length or with a
// structure (a heading, a list, a table, code) is read as body text wherever
// it is, as one followed by some last small step is still the answer.
function brief(text: string): boolean {
  const s = text.trim()
  if (s.length > 160 || s.split('\n').filter((l) => l.trim()).length > 2) return false
  return !/^\s*(?:#{1,6}\s|[-*+]\s|\d+[.)]\s|>|\||```)/m.test(s)
}

const LONG_LINES = 8 // a message of the person's longer than this is folded
const LONG_CHARS = 700
const clip = (s: string, n: number) => (s.length > n ? s.slice(0, n - 1) + '…' : s)
const baseName = (p: string) => p.split('\n')[0].trim().replace(/\/+$/, '').split('/').pop() ?? ''
// A kind of step in a turn's line: the files changed by name (two, then how
// many more), the one command run by what it is; else how many.
function said(cat: Category, tools: ConvoTool[]): string {
  const n = tools.length
  if (cat === 'edit') {
    // (By the whole path, named by the last part — with its folder where two share it.)
    const paths = [...new Set(tools.map((tl) => (tl.detail ?? '').split('\n')[0].trim()).filter(Boolean))]
    const names = paths.map(baseName)
    const files = paths.map((p, i) => (names.indexOf(names[i]) !== names.lastIndexOf(names[i]) ? p.split('/').slice(-2).join('/') : names[i]))
    if (!files.length) return count(cat, n)
    const two = files.slice(0, 2).join(t('convo.listSep'))
    return files.length > 2 ? t('convo.sum.editedMany', { files: two, n: files.length, m: files.length - 2 }) : t('convo.sum.edited', { files: two })
  }
  if (cat === 'cmd' && n === 1) {
    const o = object(tools[0])
    return o.text ? (o.code ? t('convo.sum.ran', { s: clip(o.text, 40) }) : clip(o.text, 48)) : count(cat, n)
  }
  return count(cat, n)
}

// What the bar over the conversation says of the agent: where it is, what
// it is doing (unknown when that cannot be trusted now).
export interface ConvoAgent {
  hostId?: number // host owning the session (for worktree cache correlation)
  where?: string // herdr: the workspace
  cwd?: string // herdr: working directory
  title?: string // the session's title (Claude Code's own), else the pane's
  status: 'working' | 'blocked' | 'done' | 'idle' | 'unknown'
  lost?: boolean
  reconnecting?: boolean
  bg?: 'running' | 'stale' | 'checking' // (its turn over: subagents still out, or that being read for; see agents.ts)
  bgN?: number // pending background subagent count reported by herdr/bgProber
  failed?: string // API error kind when the turn ended in failure
  dialog?: boolean // (Claude Code has a dialog of its own open, a picker or /usage, say: not a question to answer here)
  cmds?: RowCmds // (its turn over: commands it left running in the background)
  tasks?: RowTask[] // (what it set going in the background, as the gateway found on the host: its side-list row's)
  bgTasks?: AgentBgTasks // unified background task summary (live + ended + host-scan overflow) shared with list rows
  other?: string // the program in the pane, when it is not Claude Code
  program?: string // the program in the pane, for its icon
  interrupted?: boolean // latest ended turn was interrupted by the user
  exited?: boolean // latest ended turn is an explicit exit (/exit, /quit, Goodbye!) or process exit
  exitAbnormal?: boolean // process exited abnormally (non-zero exit code / signal / crash / launch failed)
  exitUnknown?: boolean // exited-agents flag ON and exit code/signal unavailable (never set when flag OFF)
  exitUnknownReason?: string // structured unknown exit reason (fast_exit / npm_launcher / unverified_body / survivors / wrapper_invalidated)
  exitCode?: number
  exitSignal?: string
  since?: number // reconciled status-change timestamp (shared with sidebar row)
}

// A message sent from the composer while the conversation shows: "waiting"
// until the log has it (then it is dropped); "stuck" where the screen showed
// its words still in the input of this conversation.
export type WithdrawDraftResult = 'ok' | 'modified' | 'gone' | 'failed'

export interface ConvoPending {
  id: number
  text: string
  shown?: string // (as the box had it: a picture by its label, not its path)
  after?: number // last conversation entry seq seen before this message was sent
  state: 'sending' | 'waiting' | 'stuck'
  opened?: boolean // (a command that has opened a panel: taken in; the log tells of it once that is shut)
  quiet?: boolean // (long since, nothing in the log: said so, quietly)
  queued?: boolean // (a Codex's, queued after its turn: in its log once that is over)
  queuedAfterTurn?: boolean // (follow-up sent while agent worked, queued to run after current turn)
  steeringTurn?: boolean // (sent while agent worked to steer/join the current turn immediately)
  notInInput?: boolean // (sent-missing observed known && !waiting; informational only)
  unqueued?: boolean // (queued, then its turn stopped: Codex put it back in its input)
  unknownResult?: boolean // (corrald 409 corrald_unknown_result: may have been sent, not auto-resent)
  // The screen, looked at once it had not turned up: being read; or went: the
  // subagent that took it in, found in its own log (Claude Code had that
  // subagent's conversation in front as it was typed): said for sure.
  look?: { went: ConvoWent } | 'looking'
}
export type ConvoWent = { agent: string; type?: string; description?: string }
const wentOf = (p: ConvoPending) => (p.look && typeof p.look === 'object' ? p.look.went : undefined)

const HINT_AFTER = 20000 // working with nothing new this long: say why
const QUIET_LONG = 5 * 60 * 1000 // its log not grown this long: said, in minutes
const IDLE_COMPACT_GAP = 15 * 60 * 1000 // its log quiet this long when it went to work compacting: idle (Claude Code's comes at 54 minutes)
const SIDE_KEY = 'corral.convoSide'
const SIDE_MIN = 900 // (px) the view's width from which the list goes beside the thread
// The list's width beside the thread (px): dragged by its edge, kept in the
// browser; never past half the view.
const SIDE_W_KEY = 'corral.convoSideWidth'
const SIDE_CHANGE_EVENT = 'corral:convo-side'
const SIDE_SEARCH_EVENT = 'corral:convo-side-search'
// Shared across all currently visible ConversationView instances (single view
// and split panes) so every sidebar row knows which background tasks/subagents
// are currently open in any visible detail panel.
const visibleOpenTasks = createOpenTaskRegistry()

function useVisibleOpenTaskIds(localIds?: ReadonlySet<string>): ReadonlySet<string> | undefined {
  const shared = useSyncExternalStore(visibleOpenTasks.subscribe, visibleOpenTasks.snapshot, visibleOpenTasks.snapshot)
  return useMemo(() => {
    if (!localIds?.size) return shared
    if (!shared?.size) return localIds
    let missing = false
    for (const id of localIds) {
      if (!shared.has(id)) {
        missing = true
        break
      }
    }
    if (!missing) return shared
    const merged = new Set(shared)
    for (const id of localIds) merged.add(id)
    return merged
  }, [shared, localIds])
}
function readWinSessionPref(key: string): string | null {
  try {
    return typeof window !== 'undefined' ? window.sessionStorage.getItem(key) : null
  } catch {
    return null
  }
}
function writeWinSessionPref(key: string, value: string | null): void {
  try {
    if (typeof window === 'undefined') return
    if (value === null) window.sessionStorage.removeItem(key)
    else window.sessionStorage.setItem(key, value)
  } catch {
    /* unavailable or full */
  }
}
export function readConvoSideFolded(): boolean {
  return (readWinSessionPref(SIDE_KEY) ?? local.get(SIDE_KEY)) === '0'
}
export function writeConvoSideFolded(folded: boolean, opts?: { windowOnly?: boolean }): void {
  const val = folded ? '0' : '1'
  writeWinSessionPref(SIDE_KEY, val)
  if (!opts?.windowOnly) local.set(SIDE_KEY, val)
  if (typeof window !== 'undefined') window.dispatchEvent(new Event(SIDE_CHANGE_EVENT))
}
export function readConvoSideWidth(): number {
  return Number(readWinSessionPref(SIDE_W_KEY) ?? local.get(SIDE_W_KEY)) || SIDE_W
}
export function writeConvoSideWidth(v: number): void {
  writeWinSessionPref(SIDE_W_KEY, String(v))
  if (v === SIDE_W) local.remove(SIDE_W_KEY)
  else local.set(SIDE_W_KEY, String(v))
  if (typeof window !== 'undefined') window.dispatchEvent(new Event(SIDE_CHANGE_EVENT))
}
export function toggleConvoSidebar() {
  writeConvoSideFolded(!readConvoSideFolded())
}
export const WB_SIDE_DRAWER_EVENT = 'corral:wb-side-drawer'
export function showConvoSidebar() {
  writeConvoSideFolded(false)
  if (typeof window !== 'undefined') {
    const wbLayout = typeof document !== 'undefined' ? document.querySelector<HTMLElement>('.wb-agent-layout') : null
    const availW =
      wbLayout && wbLayout.clientWidth > 0
        ? wbLayout.clientWidth
        : window.innerWidth >= 760
          ? window.innerWidth - 48
          : window.innerWidth
    if (availW < SIDE_MIN) {
      if (wbLayout) window.dispatchEvent(new Event(WB_SIDE_DRAWER_EVENT))
      else window.dispatchEvent(new Event(SIDE_SEARCH_EVENT))
    }
  }
}
// (The agents left in their terminal view, this device: the last so many. UI 14.)
const TERM_VIEWS_KEY = 'corral.termViews'
const TERM_VIEWS_MAX = 100
const TERM_VIEW_MIN = 900
const TERM_VIEWS_EVENT = 'corral:term-views'
// (One list for every conversation of this page — what it shows —, and the one kept where it lasts: each switch made
// to both, the kept one read first — another window's switches kept in it, not put back by this page's copy —; where it
// cannot be written (private browsing, storage off or full) the page's own still switches. Not followed from another
// window: there it would take the same pane's one direct connection from the window in use. Reviews of 36e1069, 5bee264.)
let termViewsNow: string[] | null = null
onClearUserStorage(() => {
  termViewsNow = null
})
const termViewsList = () => (termViewsNow ??= keptNames(TERM_VIEWS_KEY))
const withView = (l: string[], k: string, on: boolean) => [...l.filter((x) => x !== k), ...(on ? [k] : [])].slice(-TERM_VIEWS_MAX)
export function isInlineTermViewShown(viewKey: string | undefined): boolean {
  if (!viewKey) return false
  return termViewsList().includes(viewKey)
}
export function setInlineTermViewShown(viewKey: string, on: boolean): void {
  if (!viewKey) return
  termViewsNow = withView(termViewsList(), viewKey, on)
  keepNames(TERM_VIEWS_KEY, withView(keptNames(TERM_VIEWS_KEY), viewKey, on))
  window.dispatchEvent(new Event(TERM_VIEWS_EVENT))
}
export function subscribeInlineTermViews(cb: () => void): () => void {
  window.addEventListener(TERM_VIEWS_EVENT, cb)
  return () => window.removeEventListener(TERM_VIEWS_EVENT, cb)
}
const SIDE_W = 272
const SIDE_W_MIN = 228
const SIDE_W_MAX = 380
const SPLIT_PCT_KEY = 'corral.convoSplitPct'
const SPLIT_PCT_V_KEY = 'corral.convoSplitPctV'
const SPLIT_MIN_W = 760
const clampSplitPct = (v: number) => Math.max(25, Math.min(75, Math.round(v * 10) / 10))
// (The thread's own width the dock leaves it, beside it; less, the dock goes over it.)
const DOCK_THREAD = 560
// (The card's taps for the dock, numbered across the page's life: one taken is
// known by its number in dock.tsx, which outlives this view — review, 11-15.)
let dockTaps = 0
const sideWidthMax = (view: number) => Math.min(SIDE_W_MAX, Math.floor(view / 2))
const sideWidthOf = (w: number, view: number) => Math.max(SIDE_W_MIN, Math.min(Math.round(w), sideWidthMax(view)))
const isTouchOnly = isCoarse()
// (Of fewer turns than this, the rail would say nothing the eye does not see.)
const RAIL_MIN = 3
// (How far up, in screens, the line of what came since is gone to on coming
// back, and how long ago read; further and older, the end shown.)
const UNREAD_FAR = 4
const UNREAD_STALE_MS = 30 * 60 * 1000
// (A message's preview for the rail, made once.)
const railText = new WeakMap<ConvoEntry, string>()
const mac = onMac()

// Now, every second while on: for what counts up. Re-syncs immediately on
// visibility/focus/pageshow so wall-clock timers stay accurate after tab or
// phone backgrounding.
function useTick(on: boolean): number {
  const [now, setNow] = useState(Date.now())
  useEffect(() => {
    if (!on) return
    const sync = () => {
      if (typeof document === 'undefined' || !document.hidden) setNow(Date.now())
    }
    sync()
    const timer = setInterval(sync, 1000)
    if (typeof document !== 'undefined') document.addEventListener('visibilitychange', sync)
    if (typeof window !== 'undefined') {
      window.addEventListener('focus', sync)
      window.addEventListener('pageshow', sync)
    }
    return () => {
      clearInterval(timer)
      if (typeof document !== 'undefined') document.removeEventListener('visibilitychange', sync)
      if (typeof window !== 'undefined') {
        window.removeEventListener('focus', sync)
        window.removeEventListener('pageshow', sync)
      }
    }
  }, [on])
  return now
}

// Schedule quiet / quietLong transitions only at exact threshold boundaries
// (HINT_AFTER, QUIET_LONG, and subsequent 60s minutes), avoiding 1 Hz top-level
// re-renders of ConversationView while an agent is working.
function useQuietState(
  working: boolean,
  changedAt: number,
  since: number,
  failing: boolean,
  quietAt: number | undefined,
): { quiet: boolean; quietLong: number } {
  const [, setTick] = useState(0)
  const res = computeQuietTiming({
    working,
    now: Date.now(),
    changedAt,
    since,
    failing,
    quietAt,
    hintAfterMs: HINT_AFTER,
    quietLongMs: QUIET_LONG,
  })
  const latestRef = useRef({ quiet: res.quiet, quietLong: res.quietLong })
  latestRef.current = { quiet: res.quiet, quietLong: res.quietLong }
  useEffect(() => {
    if (!working) return
    let timer: number | undefined
    const schedule = () => {
      if (timer !== undefined) {
        window.clearTimeout(timer)
        timer = undefined
      }
      const next = computeQuietTiming({
        working,
        now: Date.now(),
        changedAt,
        since,
        failing,
        quietAt,
        hintAfterMs: HINT_AFTER,
        quietLongMs: QUIET_LONG,
      })
      if (next.quiet !== latestRef.current.quiet || next.quietLong !== latestRef.current.quietLong) {
        setTick((n) => n + 1)
      }
      if (next.nextDelayMs !== null) {
        timer = window.setTimeout(schedule, next.nextDelayMs)
      }
    }
    schedule()
    const onWake = () => {
      if (typeof document === 'undefined' || !document.hidden) schedule()
    }
    if (typeof document !== 'undefined') document.addEventListener('visibilitychange', onWake)
    if (typeof window !== 'undefined') {
      window.addEventListener('focus', onWake)
      window.addEventListener('pageshow', onWake)
    }
    return () => {
      if (timer !== undefined) window.clearTimeout(timer)
      if (typeof document !== 'undefined') document.removeEventListener('visibilitychange', onWake)
      if (typeof window !== 'undefined') {
        window.removeEventListener('focus', onWake)
        window.removeEventListener('pageshow', onWake)
      }
    }
  }, [working, changedAt, since, failing, quietAt])
  return { quiet: res.quiet, quietLong: res.quietLong }
}

// Leaf 1 Hz elapsed clock for header status bar so ConversationView never ticks at 1 Hz.
function WorkedForSpan({ start }: { start: number }) {
  const now = useTick(true)
  if (now < start) return null
  return <span className="convo-bar-dur"> · {duration(now - start)}</span>
}

// Leaf 1 Hz elapsed clock for RunningStatusBar so neither ConversationView nor RunningStatusBar ticks at 1 Hz.
function RunBarElapsed({ startedAt }: { startedAt: number }) {
  const now = useTick(true)
  const elapsedText = formatElapsedClock(computeElapsedMs(startedAt, now))
  return (
    <span className="convo-runbar-time" role="status" aria-live="off" aria-label={t('convo.runbar.elapsed', { d: elapsedText })}>
      {elapsedText}
    </span>
  )
}

const summaryUnfoldKey = (e: ConvoEntry) => 'sum:' + (e.id || String(e.seq))

// Memoized item list inside `.convo-col` (excludes `composer` prop) so typing
// in the composer never re-maps or reconciles thousands of history items.
const ConvoItemsList = memo(function ConvoItemsList({
  list,
  renderFloor,
  unreadAt,
  folds,
  unfolded,
  compactSum,
  showRunbar,
  opened,
  allOpen,
  canForkEnabled,
  forkAtRest,
  lastForkUserSeq,
  copy,
  onToggle,
  onShow,
  onDraft,
  onToggleFold,
  onShowEarlier,
  windowBannerRef,
}: {
  list: readonly Item[]
  renderFloor: number
  unreadAt: number
  folds: ReturnType<typeof computeFolds>
  unfolded: Record<string, boolean>
  compactSum: { sum: Map<Item, ConvoEntry>; taken: Set<Item> }
  showRunbar: boolean
  opened: Record<string, boolean>
  allOpen: ExpandLevel
  canForkEnabled: boolean
  forkAtRest: boolean
  lastForkUserSeq: number
  copy: (s: string) => void
  onToggle: (key: string, open: boolean) => void
  onShow: (key: string, path?: string) => void
  onDraft?: (text: string) => void
  onToggleFold: (key: string, open: boolean) => void
  onShowEarlier: () => void
  windowBannerRef: { current: HTMLDivElement | null }
}) {
  const foldShut = (key: string | undefined) => !!key && !(unfolded[key] ?? (allOpen >= 2))
  // Associate each `work` item with the turnKey of its enclosing turn's
  // `answer` / `turnFooter` (so clicking `+add −del` on an edit step opens that
  // exact turn's diff in the right dock).
  const workTurnKeyMap = useMemo(() => {
    const map = new Map<string, string>()
    let curTurnKey: string | undefined
    for (let idx = list.length - 1; idx >= 0; idx--) {
      const item = list[idx]
      if (item.kind === 'answer' || item.kind === 'turnFooter') {
        curTurnKey = item.key
      } else if (item.kind === 'user') {
        curTurnKey = undefined
      } else if (item.kind === 'work' && curTurnKey) {
        map.set(item.key, curTurnKey)
      }
    }
    return map
  }, [list])
  return (
    <>
      {list.map((it, i) => {
        const windowed = i < renderFloor
        const foldMeta = !windowed ? folds.at.get(i) : undefined
        const canFork =
          !windowed &&
          it.kind === 'user' &&
          canForkEnabled &&
          !it.e.mid &&
          !it.e.gone &&
          !!it.e.id &&
          (forkAtRest || (lastForkUserSeq >= 0 && it.e.seq < lastForkUserSeq))
        const sumEntry = !windowed ? (it.kind === 'summary' ? it.e : compactSum.sum.get(it)) : undefined
        const summaryKey = sumEntry ? summaryUnfoldKey(sumEntry) : undefined
        const summaryOpen = summaryKey ? (unfolded[summaryKey] ?? (allOpen >= 2)) : undefined
        return (
          <Fragment key={itemKey(it)}>
            {i === unreadAt && (
              <p className="convo-unread" data-aside="" role="separator">
                <span>{t('convo.unread')}</span>
              </p>
            )}
            {renderFloor > 0 && i === renderFloor && (
              <div className="convo-window-banner" data-aside="" ref={windowBannerRef}>
                <button type="button" className="link-btn convo-window-more" onClick={onShowEarlier}>
                  {t('convo.windowHidden', { n: renderFloor })}
                </button>
              </div>
            )}
            {foldMeta && (
              <FoldLine
                label={foldMeta.label}
                summary={foldMeta.summary}
                open={!foldShut(foldMeta.key)}
                onToggle={(o) => onToggleFold(foldMeta.key, o)}
              />
            )}
            {/* (Not shown, held in its place: the column's children stay one to an item, as jumps and the scroll kept count them.) */}
            {windowed || compactSum.taken.has(it) || foldShut(folds.of.get(it)) || shouldSuppressInlineLiveWork(it, showRunbar) ? (
              <div
                className="convo-held"
                aria-hidden="true"
                data-window-held={windowed ? '' : undefined}
                data-suppressed-held={!windowed ? '' : undefined}
              />
            ) : (
              <ListItem
                it={it}
                sum={compactSum.sum.get(it)}
                copy={copy}
                open={it.kind === 'work' ? (opened[it.key] ?? (allOpen >= 1)) : false}
                canFork={canFork}
                onToggle={onToggle}
                onShow={onShow}
                onDraft={onDraft}
                turnKey={it.kind === 'work' ? workTurnKeyMap.get(it.key) : undefined}
                summaryOpen={summaryOpen}
                summaryKey={summaryKey}
                onToggleSummary={onToggleFold}
              />
            )}
          </Fragment>
        )
      })}
    </>
  )
})

// An animation run only while it can be seen: on the screen, the page in
// front (data-run on the element; terminal.css pauses it without). Measured
// 11-13: the live line's band of light, scrolled out of view, still painted
// every frame — 580 paints in 5 s.
// (el: the element itself, from a callback ref — the line may be drawn anew, a div then a button,
// and the one observed must be the one shown.)
function useRunWhileSeen(el: HTMLElement | null, on: boolean) {
  useEffect(() => {
    if (!on || !el) return
    if (typeof IntersectionObserver === 'undefined') {
      el.dataset.run = ''
      return
    }
    let seen = false
    const set = () => {
      if (seen && !document.hidden) el.dataset.run = ''
      else delete el.dataset.run
    }
    const io = new IntersectionObserver((es) => {
      seen = es[es.length - 1].isIntersecting
      set()
    })
    io.observe(el)
    document.addEventListener('visibilitychange', set)
    return () => {
      io.disconnect()
      document.removeEventListener('visibilitychange', set)
      delete el.dataset.run
    }
  }, [el, on])
}

// (Where the side list was scrolled to, across the views made for each agent: see ConversationView.)
let sideScrolled = 0
let sideScrollHold: { token: number; targetKey?: string } | null = null
let sideScrollHoldSeq = 0
let sideScrollHoldTimer: ReturnType<typeof setTimeout> | null = null

function clearSideScrollHold(token?: number) {
  if (token !== undefined && sideScrollHold?.token !== token) return
  sideScrollHold = null
  if (sideScrollHoldTimer !== null) {
    clearTimeout(sideScrollHoldTimer)
    sideScrollHoldTimer = null
  }
}

function consumeSideScrollHold(currentKey?: string | null): boolean {
  const h = sideScrollHold
  if (!h) return false
  clearSideScrollHold()
  return !h.targetKey || h.targetKey === currentKey
}

// Hold the sidebar scroll position across the immediately following tab switch /
// view mount (used when clicking a sidebar row or closing a tab/agent so the
// list does not jump under the pointer). Scoped to the target key (when given)
// and auto-cleared after the current tick so a no-op click (e.g. clicking the
// already-current row or double-clicking to pin) never leaks to a later
// external switch.
export function holdSideScroll(targetKey?: string): number {
  const token = ++sideScrollHoldSeq
  clearSideScrollHold()
  sideScrollHold = { token, targetKey }
  sideScrollHoldTimer = setTimeout(() => clearSideScrollHold(token), 0)
  return token
}

export interface ConvoLineageBar {
  parent?: { key: string; title: string; status: ConvoListRow['status']; onPick: () => void }
  children: {
    key: string
    title: string
    where?: string
    hostName?: string
    cwd?: string
    program?: string
    status: ConvoListRow['status']
    lost?: boolean
    waitKind?: string
    waitSummary?: string
    lineageSource?: string
    cachedSummary?: string | null
    alertTargets?: string[]
    onPick: () => void
  }[]
  splitKey?: string
  canSplit?: boolean
  onSplitChild?: (key: string) => void
  onSplitWithParent?: () => void
  onCloseSplit?: () => void
  onNewSubagent?: () => void
}

export const BROADCAST_AGENTS = 'corral:broadcast-agents'

export interface ConvoSplitPane {
  node: ReactNode
  focused: 'primary' | 'secondary'
  onFocus: (which: 'primary' | 'secondary') => void
  dir?: 'auto' | 'row' | 'col'
  onDirToggle?: (currentEffective?: 'row' | 'col') => void
}

export function ConversationView({
  convo,
  agent,
  taskAsked,
  pending,
  onReply,
  ask,
  awaitingApproval,
  awaitingApprovalSince,
  renderSubAsk,
  onStop,
  onStopCommand,
  stop,
  side,
  externalSide,
  externalSideDrawerOpen,
  onOpenExternalSide,
  selfRow,
  selfKey,
  tabTitle,
  tabProgram,
  peerTitles,
  onOpenPeer,
  onOpenSubagentPane,
  waitingSubagentKeys,
  active = true,
  keysActive,
  splitPane,
  barExtra,
  lineageBar,
  onDismiss,
  onEnter,
  canEnter,
  onWithdrawDraft,
  onResend,
  onLook,
  onShowTerminal,
  onReturnFromTerminal,
  dockTerminal,
  inlinePanel,
  viewOf,
  dockSink,
  onCopied,
  composer,
  onSendNow,
  sendNow,
  sendNowKey,
  queueHandoffActive,
  mode,
  model,
  effort,
  lead,
  more,
  moreSub,
  query,
  onQuery,
  answered,
  files,
  onForkAt,
  forkWhole,
  onRewindAt,
  rewindIdle,
  rewindPanel,
  onDraft,
  compacting,
  goal,
  retrying,
  reviewing,
  onHostHistory,
  starting,
  sendError,
  sendErrorAction,
  onClearSendError,
  diagHint,
  hostReconnect,
  openRunsRequest,
  review,
  readOnly,
  hideRunsFooter,
  initialAnchor = 'bottom',
  onRevive,
  reviving,
  dictationActive,
  workerAutoCloseBanner,
  statusSlotActive,
  fallbackBranch,
  acpMode,
}: {
  convo: Convo
  agent: ConvoAgent | null
  taskAsked?: TaskAsked | null // (a task its side-list row hangs under it, tapped: opened once the conversation is shown — UI item 8)
  pending: ConvoPending[]
  onReply?: () => void // (the agent waits for an answer: a bar to open the reply)
  ask?: ReactNode // (it waits, and is answered here: over the composer)
  awaitingApproval?: boolean // (a main-agent approval card is waiting for the user even if pane status still reports working)
  awaitingApprovalSince?: number // (when the waiting approval request was created, ms)
  renderSubAsk?: (agentId: string, extra?: readonly ConvoPermissionRequest[]) => ReactNode
  onStop?: () => void // (it works: press Esc in its pane)
  onStopCommand?: () => void // (interrupt running agent from command palette even when header Stop is hidden)
  stop?: string // what became of the last stop pressed, to say
  side?: { rows: ConvoListRow[] } // the agents to go to: beside the thread where there is room, else from the bar
  externalSide?: boolean // desktop workbench mounts one persistent AgentSidePane in .wb-side-slot instead of portaling per conversation
  externalSideDrawerOpen?: boolean // true while the workbench slide-over left sidebar drawer is open
  onOpenExternalSide?: () => void // opens the workbench slide-over left sidebar drawer when !sideShown
  selfRow?: ConvoListRow // this pane's own list row (keeps pane header/title independent of sidebar's focused-group highlight)
  selfKey?: string // this pane's agent key (prevents falling back to sidebar's focused `r.current` when selfRow is temporarily absent)
  tabTitle?: string // persisted title of this group's active tab (fallback when selfRow/summary is temporarily missing)
  tabProgram?: string // persisted program of this group's active tab (fallback icon when selfRow/summary is temporarily missing)
  peerTitles?: ReadonlyMap<string, string> // sidebar-computed titles keyed by peerTargetKey(sessionId, pane)
  onOpenPeer?: (sessionId: string, pane: string | undefined, how?: PeerPickHow, href?: string) => void // open a backend-verified live Corral peer session/pane
  onOpenSubagentPane?: (sessionId: string, pane: string) => void // jump to a waiting subagent's own pane/tab
  waitingSubagentKeys?: ReadonlySet<string> // entry keys already announced by .convo-subagent-waiting (deduped from .convo-other-waiting)
  active?: boolean // (its tab is the one shown: polling & live updates run)
  keysActive?: boolean // (defaults to active: per-pane keyboard shortcuts such as Ctrl+O, [, ], ?)
  splitPane?: ConvoSplitPane // (optional secondary conversation shown side by side)
  barExtra?: ReactNode // (optional action buttons in the top bar before more)
  lineageBar?: ConvoLineageBar // (parent/child quick-jump & split actions)
  onDismiss: (id: number) => void
  onEnter?: (id: number) => Promise<boolean> // (a message seen still in the input: Enter for it, where it still is)
  canEnter?: (p: ConvoPending) => boolean // (per-item sent_enter eligibility guard)
  onWithdrawDraft?: (id: number) => Promise<WithdrawDraftResult> // (safely clear verified terminal draft and return it to composer)
  onResend?: (id: number) => void // (one a subagent took in: back in the composer, to send to this one)
  onLook?: () => void // (its terminal shown here, where it can be)
  onShowTerminal: () => void
  onReturnFromTerminal?: () => void
  dockTerminal?: { can: boolean; press: () => Record<string, unknown>; onFull: () => void; onSettled?: () => void; letters?: boolean; onInput?: () => void } // (main view's Chat/Terminal switch: the pane's live terminal, where it can be shown)
  inlinePanel?: boolean // (composer shows its own PanelWindow for this pane: hidden main terminal yields the pane-ws slot)
  viewOf?: string // (the agent's, as its tab is: which of its views — conversation or terminal — it was left in, on this device)
  dockSink?: { set: (s: DockSink | null) => void; insert: (path: string) => void } // (the page's file acts given to the dock's Files tab, while there is one; a path put in the composer from it)
  onCopied: () => void
  composer?: ReactNode // (the terminal's composer, while it is open)
  sendError?: string // persistent send refusal shown above the composer until dismissed or retried
  sendErrorAction?: { label: string; run: () => void }
  onClearSendError?: () => void
  diagHint?: ConvoDiagHint | null
  onSendNow?: () => void // (messages wait to be taken in: Claude Code's "send now")
  sendNow?: string // what became of the last "send now", to say
  sendNowKey?: string // active keyboard shortcut for "send now" (omitted on touch devices)
  queueHandoffActive?: boolean // keeps non-agy <Queue> visible across brief working -> done/idle turn handoffs
  mode?: ModeSwitch // (its permission mode can be switched from here)
  more?: () => (MenuItem | null)[] // (a menu at the bar's end: what else is done with it)
  moreSub?: () => (MenuItem | null)[] // (infrequent items tucked into the "More" submenu)
  query?: string // what the side list is searched for, kept by the page (it outlives this view)
  onQuery?: (q: string) => void
  model?: ModelSwitch // (so can its model)
  effort?: EffortSwitch // (and how hard it is asked to think)
  lead?: ReactNode // (first in the bar: the agents page's way back to its list, on a phone)
  answered?: boolean // (its question answered here, its list's word of it not come yet)
  files?: FileActs // (its session live: a file it names can be shown, fetched, looked at)
  forkWhole?: boolean // (all of it can be forked now: its turn over and nothing of it running, as the list says)
  onForkAt?: (at: string | undefined) => void // (a copy of it up to the end of a turn can be started: cut before at, the next message typed; none, all of it)
  rewindIdle?: boolean // (agent is idle: rewind can be triggered now)
  rewindPanel?: boolean // (true for Antigravity: opens interactive /rewind picker panel instead of direct message rewind)
  onRewindAt?: (entry: ConvoEntry, text: string) => void // (in-place rewind to before this user message, or open /rewind picker)
  onDraft?: (text: string) => void // (words put in its composer, not sent: the session card's requests of the agent)
  compacting?: boolean // (its screen says it compacts the conversation: its log silent till done)
  goal?: string // (a Codex's goal, as its footer last said it: "Pursuing goal (141K / 200K)")
  retrying?: { n: number; of: number; why?: string } | null // (a Codex's screen says its request failed and is tried again: its log silent meanwhile)
  reviewing?: string // (a Codex's approvals reviewer looks at this command now: its screen's word)
  onHostHistory?: () => void // (what was sent anywhere on the host: in the header's menu — the composer's history button is a touch screen's only)
  starting?: boolean // (just launched from NewAgentDialog, waiting for herdr / conversation bind)
  hostReconnect?: {
    attempt: number
    nextRetryAt: number
    onRetryNow: () => void | Promise<void>
    onEndSession: () => void | Promise<void>
  } | null
  review?: ChangesReviewSend
  readOnly?: boolean
  hideRunsFooter?: boolean
  initialAnchor?: 'bottom' | 'latest-answer'
  openRunsRequest?: { seq: number; kind: 'ctx' | 'model' | 'effort' | 'mode' | 'side' } | null
  onRevive?: () => void
  reviving?: boolean
  dictationActive?: boolean
  workerAutoCloseBanner?: ReactNode
  statusSlotActive?: boolean
  fallbackBranch?: string
  acpMode?: {
    isAcp: boolean
    hostName?: string
    sandbox?: 'enabled' | 'disabled' | 'unknown'
    converting?: boolean
    canConvert: boolean
    convertTarget?: 'acp' | 'terminal'
    convertDisabledReason?: string
    corraldSetupCta?: string
    onSetupCorrald?: () => void
    onConvert?: (openTerminalAfter?: boolean) => void
    onRetryAuth?: () => Promise<void>
  }
}) {
  const kActive = keysActive ?? active
  const { working, waits } = resolveWorkRunningState(agent?.status, Boolean(awaitingApproval))
  // The list beside the thread: where the view is wide enough, unless folded away (kept on this device).
  const root = useRef<HTMLDivElement>(null)
  // On the workbench (its page's root says so: 760 and up, the tabs): the
  // model and the rest in the header, the branch and the quota on the
  // status bar (its slot, in this page's root) — not under the composer.
  const wbWide = useWorkbench()
  const isPhone = usePhoneScreen()
  const isMobileWb = !wbWide
  const [wbSlot, setWbSlot] = useState<Element | null>(null)
  const [wbSideSlot, setWbSideSlot] = useState<Element | null>(null)
  const slotDisconnected = Boolean(wbSlot && !wbSlot.isConnected)
  useLayoutEffect(() => {
    const page = root.current?.closest('.term-root')
    const on = !!page?.classList.contains('wb-on')
    const slot = on ? page!.querySelector('.wb-status-slot') : null
    const sideSlot = on && side && !externalSide ? page!.querySelector('.wb-side-slot') : null
    setWbSlot((was) => (was === slot ? was : slot))
    setWbSideSlot((was) => (was === sideSlot ? was : sideSlot))
  }, [wbWide, Boolean(side), Boolean(externalSide), active, statusSlotActive, slotDisconnected])
  const inWb = wbWide && !!wbSlot
  const wbWideNow = useRef(wbWide)
  wbWideNow.current = wbWide
  const [wide, setWide] = useState(() => (typeof window !== 'undefined' ? window.innerWidth >= SIDE_MIN : false))
  const [viewW, setViewW] = useState(0)
  const [wbW, setWbW] = useState(0)
  const [viewH, setViewH] = useState(0)
  const [paneW, setPaneW] = useState(0)
  const [paneH, setPaneH] = useState(0)
  const [openStrip, setOpenStrip] = useState<'tasks' | 'running' | 'queue' | 'subwait' | null>(null)
  // Its terminal in the conversation's place (UI 14, 11-25; Orca's chat/terminal switch): kept for each agent, on
  // this device, a new one in its conversation. Only where it is wide (TERM_VIEW_MIN) and its terminal can be had.
  // (Read from where it is kept, and again when another view of this page or another window changes it: each
  // conversation's own copy would put back what another took out — review of c2ae00c.)
  const [termViews, setTermViews] = useState<string[]>(termViewsList)
  useEffect(() => {
    const again = () => setTermViews(termViewsList())
    return subscribeInlineTermViews(again)
  }, [])
  const isAcpConvo = Boolean(acpMode?.isAcp || convo.bind?.transport === 'acp')
  const [acpModePop, setAcpModePop] = useState<DOMRect | null>(null)
  const acpModePillRef = useRef<HTMLButtonElement>(null)
  const [acpAuthRetrying, setAcpAuthRetrying] = useState(false)
  const canTermView = canShowInlineTerminalToggle({
    canDockTerminal: !!dockTerminal?.can && !isAcpConvo,
    hasViewOf: !!viewOf && !isAcpConvo,
    hasConvoOf: !!convo.of,
    splitShown: false,
  })
  useEffect(() => {
    if (!canTermView || !active) return
    let cancelled = false
    const load = () => {
      if (cancelled) return
      void preloadPaneTerminal().catch(() => {})
    }
    if (typeof window.requestIdleCallback === 'function') {
      const idleId = window.requestIdleCallback(load, { timeout: 1000 })
      return () => {
        cancelled = true
        window.cancelIdleCallback?.(idleId)
      }
    }
    const timer = window.setTimeout(load, 250)
    return () => {
      cancelled = true
      window.clearTimeout(timer)
    }
  }, [canTermView, active])
  void TERM_VIEW_MIN
  void wbW
  const termShown = canTermView && termViews.includes(viewOf!)
  const termShownNow = useRef(termShown)
  termShownNow.current = termShown
  const [keptTermKey, setKeptTermKey] = useState<string | null>(null)
  const termSavedScrollRef = useRef<{ of: string; top: number; pinned: boolean } | null>(null)
  const focusBack = useRef(false)
  const showTermView = (on: boolean) => {
    if (!viewOf || !canTermView) return
    if (on && !termShown && box.current && convo.of) {
      termSavedScrollRef.current = { of: convo.of, top: box.current.scrollTop, pinned: stuck.current }
    }
    setInlineTermViewShown(viewOf, on)
    if (!on) focusBack.current = true
  }
  // Back in the conversation — by hand, or the window made narrower under its terminal, the keys lost with it —: the
  // keys to its message box, its draft as it was; where that is not shown (a question's card, a panel of the agent's
  // in its place), to what is; else the bar's switch. (Review of c2ae00c.)
  const wasTerm = useRef(termShown)
  const comeBackNow = useRef(() => {}) // (comeBack, made further on)
  // (What came under the terminal: marked, as coming back from another tab — before the list's own layout effect
  // further on takes all of it as read, a short one at its end as it comes back: reviews of 36e1069, 5bee264.)
  const wasTermL = useRef(termShown)
  const onReturnFromTerminalRef = useRef(onReturnFromTerminal)
  onReturnFromTerminalRef.current = onReturnFromTerminal
  const prevTermViewRef = useRef({ shown: termShown, of: convo.of })
  useEffect(() => {
    const prev = prevTermViewRef.current
    prevTermViewRef.current = { shown: termShown, of: convo.of }
    if (
      shouldTriggerReturnFromTerminal({
        prevShown: prev.shown,
        nextShown: termShown,
        prevOf: prev.of,
        nextOf: convo.of,
        active: activeNow.current,
      })
    ) {
      onReturnFromTerminalRef.current?.()
    }
  }, [termShown, convo.of])
  useLayoutEffect(() => {
    const was = wasTermL.current
    wasTermL.current = termShown
    if (!was && termShown) {
      if (box.current && convo.of && termSavedScrollRef.current?.of !== convo.of) {
        termSavedScrollRef.current = { of: convo.of, top: box.current.scrollTop, pinned: stuck.current }
      }
      return
    }
    if (was && !termShown) {
      const saved = termSavedScrollRef.current
      termSavedScrollRef.current = null
      if (box.current && saved && saved.of === convo.of) {
        box.current.scrollTop = saved.pinned ? box.current.scrollHeight : saved.top
      }
      if (activeNow.current) comeBackNow.current()
    }
  }, [termShown])
  useEffect(() => {
    const was = wasTerm.current
    wasTerm.current = termShown
    if (!was || termShown) return
    const lost = !document.activeElement || document.activeElement === document.body
    if (!focusBack.current && !lost) return
    focusBack.current = false
    if (!kActive) return
    const frame = requestAnimationFrame(() => {
      if (termShownNow.current) return
      const m = mainEl.current
      if (!m) return
      // (Something there taken the keys already — a panel's terminal, as it came: left with them.)
      if (document.activeElement && document.activeElement !== document.body && m.querySelector('.convo-dock')?.contains(document.activeElement)) return
      const seen = (e: Element | null | undefined): e is HTMLElement => !!e && e.getClientRects().length > 0
      const box = m.querySelector<HTMLElement>('.convo-dock .composer-input')
      const other = [...m.querySelectorAll<HTMLElement>('.convo-dock button:not([disabled]), .convo-dock textarea, .convo-dock input')].find(seen)
      const bar = m.querySelector<HTMLElement>('.convo-viewseg-btn.is-on') ?? m.querySelector<HTMLElement>('.convo-bar-viewtoggle') ?? m.querySelector<HTMLElement>('.convo-bar-more')
      ;(seen(box) ? box : other ?? bar)?.focus()
    })
    return () => cancelAnimationFrame(frame)
  }, [termShown, kActive])
  const termToggle = useRef(() => {})
  termToggle.current = () => showTermView(!termShown)
  useEffect(() => {
    if (!kActive || !canTermView) return
    const onKey = (e: KeyboardEvent) => {
      if (!termViewKey(e) || underDialog(e)) return
      e.preventDefault()
      e.stopPropagation()
      if (e.repeat) return
      termToggle.current()
    }
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  }, [kActive, canTermView])
  const [sideW, setSideW] = useState(readConvoSideWidth)
  const sideWidth = sideWidthOf(sideW, viewW || SIDE_MIN)
  const sideEl = useRef<HTMLElement>(null)
  const [splitPct, setSplitPct] = useState(() => {
    const n = Number(local.get(SPLIT_PCT_KEY))
    return Number.isFinite(n) && n >= 25 && n <= 75 ? n : 50
  })
  const [splitPctV, setSplitPctV] = useState(() => {
    const n = Number(local.get(SPLIT_PCT_V_KEY))
    return Number.isFinite(n) && n >= 25 && n <= 75 ? n : 50
  })
  const panesEl = useRef<HTMLDivElement>(null)
  const mainEl = useRef<HTMLDivElement>(null)
  const splitDirMode = splitPane?.dir ?? 'auto'
  const splitIsCol =
    splitDirMode === 'col' ||
    (splitDirMode === 'auto' && viewW > 0 && (viewW < 820 || (viewH > 0 && viewH > viewW * 1.05)))
  const activeSplitPct = splitIsCol ? splitPctV : splitPct
  const keepSplitPct = (v: number, col = splitIsCol) => {
    const p = clampSplitPct(v)
    if (col) {
      setSplitPctV(p)
      if (p === 50) local.remove(SPLIT_PCT_V_KEY)
      else local.set(SPLIT_PCT_V_KEY, String(p))
    } else {
      setSplitPct(p)
      if (p === 50) local.remove(SPLIT_PCT_KEY)
      else local.set(SPLIT_PCT_KEY, String(p))
    }
    if (mainEl.current) mainEl.current.style.flex = `0 0 ${p}%`
    return p
  }
  const splitDrag = useRef<{ id: number; pos: number; pct: number; span: number; to: number; col: boolean; frame: number } | null>(null)
  const endSplitDrag = (keep: boolean) => {
    const d = splitDrag.current
    if (!d) return
    splitDrag.current = null
    cancelAnimationFrame(d.frame)
    keepSplitPct(keep ? d.to : d.pct, d.col)
  }
  const keepSideW = (w: number) => {
    const v = sideWidthOf(w, viewW || SIDE_MIN)
    setSideW(v)
    if (sideEl.current) sideEl.current.style.width = v + 'px' // (as it is drawn: a drag sets it by hand)
    writeConvoSideWidth(v)
    return v
  }
  // (A drag sizes the list by its style, a frame at a time, and is told
  // once, when it ends: the thread is not drawn again for each move.)
  const drag = useRef<{ id: number; x: number; w: number; to: number; frame: number } | null>(null)
  const endDrag = (keep: boolean) => {
    const d = drag.current
    if (!d) return
    drag.current = null
    cancelAnimationFrame(d.frame)
    keepSideW(keep ? d.to : d.w)
  }
  const [folded, setFoldedState] = useState(readConvoSideFolded)
  const setFolded = (v: boolean) => {
    setFoldedState(v)
    writeConvoSideFolded(v)
  }
  // Keep sidebar width and folded state in sync across kept <Activity> tabs.
  useEffect(() => {
    const sync = () => {
      const nextW = readConvoSideWidth()
      setSideW((curW) => (curW === nextW ? curW : nextW))
      const nextF = readConvoSideFolded()
      setFoldedState((curF) => (curF === nextF ? curF : nextF))
    }
    sync()
    window.addEventListener(SIDE_CHANGE_EVENT, sync)
    return () => window.removeEventListener(SIDE_CHANGE_EVENT, sync)
  }, [])
  useLayoutEffect(() => {
    const el = root.current
    if (!el) return
    // On the workbench, the sidebar sits outside .convo in .wb-agent-layout:
    // measure the whole workbench layout for the primary view so wide/sideWidthMax/
    // split thresholds stay stable and never oscillate as the sidebar opens/closes.
    const box = side ? (el.closest('.wb-agent-layout') ?? el) : el
    const wbBox = el.closest('.wb-agent-layout') ?? box
    const look = () => {
      setWide(box.clientWidth >= SIDE_MIN)
      setViewW(box.clientWidth)
      setWbW(wbBox.clientWidth)
      setViewH(box.clientHeight)
      setPaneW(el.clientWidth)
      setPaneH(el.clientHeight)
    }
    look()
    const ro = new ResizeObserver(look)
    ro.observe(box)
    if (box !== el) ro.observe(el)
    if (wbBox !== box && wbBox !== el) ro.observe(wbBox)
    return () => ro.disconnect()
  }, [!!side, wbSideSlot, inWb])
  const sideShown = !!side && wide && !folded
  const splitShown = !!splitPane && (splitIsCol || viewW === 0 || viewW >= SPLIT_MIN_W)
  const splitCompactCol = splitShown && splitIsCol && viewH > 0 && viewH < 760
  const wasSplit = useRef(false)
  useEffect(() => {
    const nowSplit = !!splitPane
    if (nowSplit && !wasSplit.current && sideShown && viewW >= SPLIT_MIN_W && viewW < 1160) {
      setFolded(true)
    }
    wasSplit.current = nowSplit
  }, [splitPane, sideShown, viewW])
  useEffect(() => {
    if (!splitShown && splitDrag.current) {
      cancelAnimationFrame(splitDrag.current.frame)
      splitDrag.current = null
    }
  }, [splitShown])
  const sideShownNow = useRef(sideShown)
  // The side list as it was scrolled: this view is made anew for each agent
  // gone to (the agents page keys it by the agent), its list with it, which
  // came back at its top — a row picked low in a long list went from under
  // the pointer. Where it was is put back before it is drawn; the one gone
  // to, where that leaves it out of sight (gone to from elsewhere), is
  // brought in, no further than needed.
  useLayoutEffect(() => {
    const sideBox = sideEl.current
    if (!sideShown || externalSide || !sideBox) return
    const scroller = sideBox.querySelector<HTMLElement>('.convo-list-groups') ?? sideBox
    scroller.scrollTop = sideScrolled
    const hold = consumeSideScrollHold(side?.rows.find((r) => r.current)?.key ?? null)
    const row = hold ? null : sideBox.querySelector<HTMLElement>('.convo-list-row[aria-current="true"]')
    if (row) {
      const r = row.getBoundingClientRect()
      const box = scroller.getBoundingClientRect()
      if (r.top < box.top || r.bottom > box.bottom) row.scrollIntoView({ block: 'nearest' })
    }
    const keep = () => {
      if (scroller.clientHeight > 0) sideScrolled = scroller.scrollTop
    }
    keep()
    scroller.addEventListener('scroll', keep, { passive: true })
    return () => scroller.removeEventListener('scroll', keep)
  }, [sideShown, wbSideSlot])
  sideShownNow.current = sideShown
  const wideNow = useRef(wide)
  wideNow.current = wide
  useEffect(() => {
    // (The view narrowed mid-drag: what is dragged to keeps within it.)
    const d = drag.current
    if (!d) return
    d.to = sideWidthOf(d.to, viewW || SIDE_MIN)
    if (sideEl.current) sideEl.current.style.width = d.to + 'px'
  }, [viewW])
  useEffect(() => {
    if (!sideShown && drag.current) {
      cancelAnimationFrame(drag.current.frame)
      drag.current = null // (its edge gone mid-drag: what was dragged is let go)
    }
  }, [sideShown])
  const [pickerState, setPickerState] = useState<PickerOpenState | null>(null) // (search: by ⌘K/⌘P/⌘T, its search box first)
  const picking: boolean | 'search' = pickerState ? (pickerState.search ? 'search' : true) : false
  const [bgCmd, setBgCmd] = useState<ConvoRunning | null>(null) // (a background command's details, open)
  // (Another agent shown: its own commands, none of the one before's open.)
  const agentOf = convo.bind ? `${convo.bind.pane}|${convo.bind.pid}|${convo.bind.start}|${convo.bind.session}` : ''
  useEffectOnChange(() => setBgCmd(null), [agentOf])
  // ⌘K (Ctrl+K): the list's search box, shown and in focus; where the list
  // is not beside the thread, the switcher, its box first. (A count: each
  // press puts the focus there again.)
  const [searchAsked, setSearchAsked] = useState(0)
  const unpick = useCallback(() => setPickerState(null), [])
  // (Its view sent to a tab behind — kept, its props as they were: the switcher closed, and ⌘T's ask with it.)
  useOnHide(() => {
    setPickerState(null)
    dropPickInTab()
    if (!termShownNow.current) {
      setKeptTermKey(null)
    }
  })
  const pickingNow = useRef(picking)
  pickingNow.current = picking
  useEffect(() => {
    if (sideShown || !active) setPickerState(null) // (a tab sent to the back keeps no dialog open)
  }, [sideShown, active])
  // What the side list is searched for (the page's, else kept here: the keys below go by it).
  const [ownQuery, setOwnQuery] = useState('')
  const sideQuery = query ?? ownQuery
  const setSideQuery = onQuery ?? setOwnQuery
  const shownQuery = useRef('')
  shownQuery.current = sideShown ? sideQuery : ''
  // Alt+Up and Alt+Down: the agent before and after on the list, of those
  // it shows when searched (not while a field with text in it has the keys,
  // but for its search box).
  const sideRef = useRef(side)
  sideRef.current = side
  const prefsForKeys = usePrefs()
  const prefsKeysFirst = useRef(prefsForKeys.keysFirst)
  prefsKeysFirst.current = prefsForKeys.keysFirst
  const orderRef = useRef<OrderOpts>({ group: prefsForKeys.sidebarGroup, sort: prefsForKeys.sidebarSort, pinFixed: prefsForKeys.pinFixedOrder, nestChildren: prefsForKeys.sidebarNestChildren })
  orderRef.current = { group: prefsForKeys.sidebarGroup, sort: prefsForKeys.sidebarSort, pinFixed: prefsForKeys.pinFixedOrder, nestChildren: prefsForKeys.sidebarNestChildren }
  const idleScope = useContext(IdleExpandedScopeContext)
  const idleScopeRef = useRef(idleScope)
  idleScopeRef.current = idleScope
  useEffect(() => {
    if (!active) return
    const onKey = (e: KeyboardEvent) => {
      const dir = switchKey(e)
      // (⌥↑↓ in a terminal shown here — a card's live screen — and it first: the program's.)
      if (!dir || underDialog(e) || terminalHasKeys(e, prefsKeysFirst.current)) return
      if (!e.repeat) takenFromTerminal(e, mac ? '⌥↑↓' : 'Alt+↑↓', (m) => toast(m), (key) => t('keys.taken', { key }))
      const el = e.target as HTMLInputElement | null
      if (el && (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA') && !el.classList.contains('xterm-helper-textarea') && el.value && !el.closest('.list-search')) return
      const q = shownQuery.current
      const sideRows = sideRef.current?.rows ?? []
      const list = listOrder(
        sideRows.filter((r) => !q.trim() || matchQuery(q, r.title, r.where, r.program, r.projectKey, r.sessionGroup)),
        {
          ...orderRef.current,
          collapsedParents: q.trim() ? undefined : keptNames(SIDE_PARENT_FOLD_KEY),
          expandedIdleParents: q.trim() ? undefined : idleExpandedForScope(idleScopeRef.current),
          collapsedGroups: q.trim() ? undefined : keptNames(SIDE_FOLD_KEY),
          expandedDefaultCollapsedGroups: q.trim() ? undefined : keptNames(SIDE_UNFOLD_KEY),
          searching: !!q.trim(),
          foldIdleChildren: !q.trim(),
        },
      )
      // (Searched, the one shown may not be among them: one found is gone to.)
      if (!list.length || (list.length === 1 && list[0].current)) return
      e.preventDefault()
      e.stopPropagation()
      const at = list.findIndex((r) => r.current)
      // (The one shown not among them: from the first down, the last up.)
      const next = at < 0 ? list[dir > 0 ? 0 : list.length - 1] : list[(at + (dir > 0 ? 1 : list.length - 1)) % list.length]
      if (!next.current) next.onPick()
    }
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  }, [active])
  const isClaude = isClaudeAgent(convo.bind?.agent, agent?.program)
  const convoAgent = convo.bind?.agent
  const waitingToolName = convo.permissionRequest?.tool_name
  const convoScope = convo.of || convo.bind?.session || viewOf || ''
  const convoScopeNow = useRef(convoScope)
  convoScopeNow.current = convoScope
  const workStepCtx = useMemo(
    () => ({ scope: convoScope, agent: convoAgent, waitingToolName }),
    [convoScope, convoAgent, waitingToolName],
  )
  const itemsCacheRef = useRef<ReturnType<typeof createItemsCache> | null>(null)
  const sessionItemsKey = convoScope ? `${convoScope}\0${convo.gen}` : ''
  const list = useMemo(() => {
    const cache = sessionItemsKey
      ? getOrCreateSessionItemsCache(authGen(), sessionItemsKey)
      : (itemsCacheRef.current ?? (itemsCacheRef.current = createItemsCache()))
    return cache.compute(convo.entries, working || waits, working, {
      claudeBang: isClaude,
      agent: convoAgent,
      waitingToolName,
    })
  }, [sessionItemsKey, convo.entries, working, waits, isClaude, convoAgent, waitingToolName])
  // A compaction and the summary it wrote, next to each other: one line, the
  // summary opened from it (not a line for each).
  const compactSum = useMemo(() => {
    const sum = new Map<Item, ConvoEntry>()
    const taken = new Set<Item>()
    list.forEach((it, i) => {
      const next = list[i + 1]
      const k = it.kind === 'note' ? it.e.parts[0]?.event?.kind : undefined
      if ((k === 'compact' || k === 'idle_compact') && next?.kind === 'summary') {
        sum.set(it, next.e)
        taken.add(next)
      }
    })
    return { sum, taken }
  }, [list])
  // A finished turn's way there — its runs of steps and what it said between
  // them — folded to one line over its answer, opened by a tap; not the
  // latest turn's (the one being read, or under way), not one of a single
  // line (nothing to gain). 11-13, the person's choice: before, every turn
  // showed its way there in full, a step quieter than the answer.
  const [unfolded, setUnfolded] = useState<Record<string, boolean>>({})
  const langKey = getLang()
  const i18nRev = getI18nRev()
  const foldLatest = !(working || waits)
  const folds = useMemo(() => cachedComputeFolds(list, foldLatest, langKey, i18nRev), [list, foldLatest, langKey, i18nRev])
  const heldNow = useRef({ compactSum, folds })
  heldNow.current = { compactSum, folds }
  // The rail's turns, and where each is in the list: of the same turns as
  // before, the same array (the rail not drawn again for an answer coming
  // in); each message's preview made once (review batch4).
  const railWas = useRef<{ turns: RailTurn[]; at: number[] }>({ turns: [], at: [] })
  const rail = useMemo(() => {
    const turns: RailTurn[] = []
    const at: number[] = []
    list.forEach((it, i) => {
      if (it.kind !== 'user' || it.e.mid) return
      let text = railText.get(it.e)
      if (text === undefined) railText.set(it.e, (text = previewOf(it.e.parts.filter((p) => p.kind === 'text').map((p) => p.text ?? '').join(' ').trimStart().slice(0, 2000))))
      turns.push({ key: itemKey(it), ts: it.e.ts, text })
      at.push(i)
    })
    const was = railWas.current
    const same = was.turns.length === turns.length && turns.every((x, i) => x.key === was.turns[i].key && x.text === was.turns[i].text && x.ts === was.turns[i].ts)
    railWas.current = { turns: same ? was.turns : turns, at }
    return railWas.current
  }, [list])
  const railTurns = rail.turns
  const box = useRef<HTMLDivElement>(null)
  const col = useRef<HTMLDivElement>(null)
  const stuck = useRef(true) // following the end
  const [away, setAway] = useState(false) // (not following, the end out of view: the button to it shows)
  // (Scrolled by the person just now: the buttons that float over the thread
  // keep out of the way of what is read till it rests — a phone's, see CSS.)
  const [scrolling, setScrolling] = useState(false)
  // What the person did to the scroll lately (see the listeners below):
  // only that leaves the end, or comes back to following it.
  const did = useRef({ pressed: false, downAt: -1e9, drag: false, touch: false, touchY: 0, fling: 0, touchEndAt: -1e9, top: 0, h: 0, ch: 0, set: -1, glide: false, moving: false, rest: 0 })
  // The end put in view (its place noted: the scroll it makes is not theirs).
  // Standalone empty/status cards (without pending messages underneath) are
  // shown from the top so short screens never scroll their heading out of view.
  const initialAnchorRef = useRef(initialAnchor)
  initialAnchorRef.current = initialAnchor
  const pendingLatestAnchorRef = useRef<{ of: string | undefined; gen: number } | null>(null)
  const applyLatestAnswerAnchor = useCallback(() => {
    const el = box.current
    const c = col.current
    if (!el || !c || el.clientHeight <= 0) return false
    if (el.scrollHeight <= el.clientHeight + 4) {
      el.scrollTop = 0
      did.current.set = 0
      stuck.current = false
      setAway(false)
      return true
    }
    const kids = [...c.children] as HTMLElement[]
    let lastUserIdx = -1
    for (let i = kids.length - 1; i >= 0; i--) {
      if (kids[i].classList.contains('convo-user')) {
        lastUserIdx = i
        break
      }
    }
    const turnKids = lastUserIdx >= 0 ? kids.slice(lastUserIdx + 1) : kids
    let anchorIdx = -1
    for (let i = turnKids.length - 1; i >= 0; i--) {
      const k = turnKids[i]
      if (k.classList.contains('convo-answer') && !k.classList.contains('convo-turn-footer')) {
        anchorIdx = i
        break
      }
    }
    if (anchorIdx < 0) {
      for (let i = turnKids.length - 1; i >= 0; i--) {
        const k = turnKids[i]
        if (k.classList.contains('convo-mid') && !k.classList.contains('is-brief')) {
          anchorIdx = i
          break
        }
      }
    }
    if (anchorIdx < 0) {
      for (let i = turnKids.length - 1; i >= 0; i--) {
        const k = turnKids[i]
        if (k.classList.contains('convo-answer') || k.classList.contains('convo-fold')) {
          anchorIdx = i
          break
        }
      }
    }
    let anchorEl: HTMLElement | undefined =
      anchorIdx >= 0 ? turnKids[anchorIdx] : lastUserIdx >= 0 ? kids[lastUserIdx] : undefined
    if (anchorIdx > 0) {
      let prevIdx = anchorIdx - 1
      while (prevIdx >= 0 && turnKids[prevIdx].classList.contains('convo-held')) {
        prevIdx--
      }
      if (prevIdx >= 0 && turnKids[prevIdx].classList.contains('convo-fold')) {
        anchorEl = turnKids[prevIdx]
      }
    }
    if (anchorEl) {
      const targetTop = Math.max(
        0,
        el.scrollTop + anchorEl.getBoundingClientRect().top - el.getBoundingClientRect().top - 16,
      )
      const maxScroll = Math.max(0, el.scrollHeight - el.clientHeight)
      el.scrollTop = Math.min(maxScroll, targetTop)
    } else {
      el.scrollTop = Math.max(0, el.scrollHeight - el.clientHeight)
    }
    did.current.set = el.scrollTop
    stuck.current = false
    setAway(el.scrollHeight - el.scrollTop - el.clientHeight >= 48)
    return true
  }, [])
  const pin = useCallback(() => {
    const el = box.current
    if (!el) return
    const isEmptyState = Boolean(col.current?.querySelector(':scope > .convo-state:not(.has-pending)'))
    el.scrollTop = isEmptyState ? 0 : el.scrollHeight
    did.current.set = el.scrollTop
  }, [])
  const copiedRef = useRef(onCopied)
  copiedRef.current = onCopied
  const copy = useCallback((s: string) => void copyText(s).then((ok) => ok && copiedRef.current()), [])
  // A turn's work opened or closed by hand (else: open while it goes on).
  // Folded, also while it goes on (its line says what it does now): one opened
  // by a tap, or all with Ctrl+O on a Mac, as in Claude Code (see pageKeys).
  const [opened, setOpened] = useState<Record<string, boolean>>({})
  const toggle = useCallback((key: string, open: boolean) => setOpened((o) => ({ ...o, [key]: open })), [])
  const [allOpen, setAllOpen] = useState<ExpandLevel>(() => keptExpandLevel(convo.of))
  const toggleAllOpen = useCallback(() => {
    setOpened({})
    setUnfolded({})
    setAllOpen((v) => {
      const next = ((v + 1) % 3) as ExpandLevel
      keepExpandLevel(ofNow.current.of, next)
      return next
    })
  }, [])
  useEffect(() => {
    if (!kActive) return
    const onKey = (e: KeyboardEvent) => {
      // Allow Ctrl+O inside the chat composer too (just like Claude Code CLI),
      // while still leaving search inputs, dialogs, and embedded xterm untouched.
      if (!foldAllKey(e, mac) || underDialog(e) || subsNow.current) return
      const target = e.target as HTMLElement | null
      if (editable(e.target) && !target?.closest('.composer-input')) return
      e.preventDefault()
      e.stopPropagation()
      if (e.repeat) return // (held: once)
      toggleAllOpen()
    }
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  }, [kActive, toggleAllOpen])
  // (Of turns no longer kept, nothing is.)
  useEffect(() => {
    const keys = new Set(list.flatMap((it) => (it.kind === 'work' ? [it.key] : [])))
    setOpened((o) => (Object.keys(o).every((k) => keys.has(k)) ? o : Object.fromEntries(Object.entries(o).filter(([k]) => keys.has(k)))))
  }, [list])
  // The changes of a turn (by its answer's key), beside the thread; or a
  // subagent's own conversation (those it sent off in turn, gone into and
  // back out of), in the same place: one at a time.
  const [changes, setChanges] = useState<{ key: string; path?: string } | null>(null)
  const [subs, setSubs] = useState<Sub[] | null>(null)
  const subsNow = useRef<Sub[] | null>(subs) // (a subagent's conversation, or a command's, in front: the thread's keys are not the thread's)
  subsNow.current = subs ?? (bgCmd ? [] : null)
  const dockOpenTurnRef = useRef<((key: string, path?: string) => boolean) | null>(null)
  const show = useCallback((key: string, path?: string) => {
    setSubs(null)
    setBgCmd(null)
    if (dockOpenTurnRef.current?.(key, path)) {
      setChanges(null)
      return
    }
    setChanges({ key, path })
  }, [])
  const unshow = useCallback(() => setChanges(null), [])
  const openSub = useCallback((s: Sub) => {
    setChanges(null)
    setBgCmd(null)
    setSubs([s])
  }, [])
  const convoLinkCtx = useMemo(
    () => ({ openSub, selfId: convo.bind?.session?.toLowerCase() }),
    [openSub, convo.bind?.session],
  )
  // A background command (or a Monitor) in the same place: beside the thread,
  // not a dialog — its output under it, no second dialog over the first (11-14).
  const openCmd = useCallback((r: ConvoRunning) => {
    setChanges(null)
    setSubs(null)
    setBgCmd(r)
  }, [])
  // A task its side-list row hangs under it, tapped (UI item 8, 11-25): opened as one
  // of its own lists would, once the conversation is shown — by the view in front only.
  useEffect(() => {
    if (!taskAsked || !active || convo.status !== 'ready' || !convo.of) return
    taskTaken(taskAsked.n)
    if (Date.now() - taskAsked.at > TASK_ASK_FOR) return
    const t = taskAsked.task
    if (t.kind === 'agent') openSub({ agent: t.id, title: t.name || undefined, cli: t.agent, since: t.since })
    else openCmd({ id: t.id, kind: 'cmd', what: t.name, cmd: t.cmd || undefined, cmd_cut: t.cmd_cut, fromHost: t.fromHost, cwd: t.cwd, out: t.out, ts: t.since ? new Date(t.since).toISOString() : undefined })
  }, [taskAsked, active, convo.status, convo.of, openSub, openCmd])
  // What it left running in the background: shared with the sidebar/phone list
  // via resolveAgentBgTasks/summarizeBgTasks so header badge counts, overflow,
  // and entries match the list across working, blocked, and idle states.
  const rawBgSummary = useMemo(
    () =>
      agent?.bgTasks ??
      (agent
        ? summarizeBgTasks(agent.tasks, { rawCmds: agent.cmds })
        : resolveAgentBgTasks({
            convoRunning: convo.status === 'ready' && !convo.failing ? convo.running : undefined,
            endedCmds: convo.status === 'ready' && !convo.failing ? convo.endedCmds : undefined,
            entries: convo.status === 'ready' && !convo.failing ? convo.entries : undefined,
            rawCmds: convo.status === 'ready' && !convo.failing ? convo.bgCmds : undefined,
          })),
    [agent, convo.status, convo.failing, convo.running, convo.endedCmds, convo.entries, convo.bgCmds],
  )
  const runningItems = useMemo(
    () => conversationRunningItems(convo.running, agent?.tasks, { entries: convo.entries }),
    [convo.running, agent?.tasks, convo.entries],
  )
  const bgSummary = useMemo(() => reconcileBgSummaryWithRunning(rawBgSummary, runningItems), [rawBgSummary, runningItems])
  const hostCmds = useMemo(
    () => (agent?.cmds && agent.status !== 'blocked' ? filterHostCmds(agent.cmds, runningItems) : undefined),
    [agent?.cmds, agent?.status, runningItems],
  )
  const bgOverflowCount = bgSummary.overflowCount
  const bgLiveCmds: RowCmds | undefined = useMemo(() => {
    const liveCmds = bgSummary.live.filter((x) => x.kind === 'cmd')
    if (!liveCmds.length && bgOverflowCount === 0) return hostCmds
    return {
      n: liveCmds.length + bgOverflowCount,
      list: liveCmds.map((x) => ({
        task: x.id,
        title: x.cmd || x.name || undefined,
        desc: x.cmd && x.name && x.name !== x.cmd ? x.name : undefined,
        since: x.since,
        out: x.out,
      })),
      ...(hostCmds?.tasks ? { tasks: hostCmds.tasks } : {}),
    }
  }, [bgSummary.live, bgOverflowCount, hostCmds])
  const openBgTask = useCallback(
    (task: RowTask) => {
      if (task.kind === 'agent') {
        openSub({ agent: task.id, title: task.name || undefined, cli: task.agent, since: task.since })
        return
      }
      const liveHit = runningItems.find((x) => x.kind === 'cmd' && x.id === task.id)
      openCmd(
        liveHit ?? {
          id: task.id,
          kind: 'cmd',
          what: task.name,
          cmd: task.cmd || undefined,
          cmd_cut: task.cmd_cut,
          fromHost: task.fromHost,
          cwd: task.cwd,
          out: task.out,
          ts: task.since ? new Date(task.since).toISOString() : undefined,
        },
      )
    },
    [openSub, openCmd, runningItems],
  )
  const hostCmd = (id: string): ConvoRunning | undefined => {
    const c = bgLiveCmds?.list.find((x) => x.task === id)
    return c && { id, kind: 'cmd', what: c.desc || c.title || '', cmd: c.title || undefined, cmd_cut: isHostTitleCut(c.title) || undefined, fromHost: true, out: c.out, ts: c.since ? new Date(c.since).toISOString() : undefined }
  }
  // On a touch screen, a subagent's panel is a screen of its own: the phone's
  // back (a swipe, its key) shuts it, as it would a page, rather than leaving
  // the agent. One entry for the panel, put on when it opens; taken off when it
  // is shut otherwise — only while it is still the one on top (a page gone to
  // since has its own, not to be undone).
  const subEntry = useRef(false)
  const activeRef = useRef(active)
  activeRef.current = active
  useEffect(() => {
    const open = !!subs?.length || !!bgCmd
    if (open && !subEntry.current && active && isCoarse()) {
      history.pushState({ ...(history.state ?? {}), corralSub: true }, '')
      subEntry.current = true
    } else if (!open && subEntry.current) {
      subEntry.current = false
      if (history.state?.corralSub) history.back()
    }
  }, [subs, bgCmd, active])
  useEffect(() => {
    // (An entry still marked for a panel no longer open — the page went to
    // another agent with it open, in place of its entry: the mark taken off.)
    if (activeRef.current && !subEntry.current && history.state?.corralSub) {
      const { corralSub: _, ...rest } = history.state
      history.replaceState(rest, '')
    }
    const onPop = () => {
      if (!subEntry.current || !activeRef.current) return
      subEntry.current = false
      setSubs(null)
      setBgCmd(null)
    }
    window.addEventListener('popstate', onPop)
    return () => window.removeEventListener('popstate', onPop)
  }, [])
  // All the work going on, as the bar over the composer lists it: subagents
  // (where they can be looked into) and commands — one after another from a
  // panel, whichever it is (11-14). By the log's ids only.
  const subsOk = !convo.bind?.agent || convo.bind.agent === 'claude' || convo.bind.agent === 'codex' || convo.bind.agent === 'agy'
  const work = useMemo(
    () => buildWorkItems(runningItems, bgLiveCmds, { subsOk, isSubId, endedCmds: convo.endedCmds }),
    [runningItems, bgLiveCmds, subsOk, convo.endedCmds],
  )
  const workHasAgents = work.some((r) => r.kind === 'agent')
  const workHasCmds = work.some((r) => r.kind === 'cmd')
  const workMixed = workHasAgents && workHasCmds
  const workNav = (id: string): WorkNav | undefined => {
    const i = work.findIndex((r) => r.id === id)
    if (i < 0 || work.length < 2) return undefined
    const go = (j: number) => {
      const r = work[(j + work.length) % work.length]
      if (r.kind === 'agent') openSub({ agent: r.id, title: r.what, cli: r.agent, since: r.ts ? Date.parse(r.ts) || undefined : undefined })
      else openCmd(r)
    }
    return { i, n: work.length, mixed: workMixed, prev: () => go(i - 1), next: () => go(i + 1) }
  }
  const shownEdits = changes
    ? (list.find((it) => (it.kind === 'answer' || it.kind === 'turnFooter') && it.key === changes.key) as
        | Extract<Item, { kind: 'answer' | 'turnFooter' }>
        | undefined)?.edits
    : null
  useEffect(() => {
    if (changes && !shownEdits) setChanges(null) // (the turn is no longer kept, or another conversation shows)
  }, [changes, shownEdits])

  // While it works, look again now and then whether nothing came for long:
  // counted from the last change, the start of this work, or coming back to
  // the page, whichever is latest.
  const [since, setSince] = useState(Date.now())
  useEffect(() => {
    if (!working) return
    setSince(Date.now())
    const onVisible = () => {
      if (!document.hidden) setSince(Date.now())
    }
    document.addEventListener('visibilitychange', onVisible)
    return () => document.removeEventListener('visibilitychange', onVisible)
  }, [working])
  const { quiet, quietLong } = useQuietState(working, convo.changedAt, since, convo.failing, convo.quietAt)
  // (Compacting long after its log's last word: Claude Code's while it sat
  // idle — its turn was over, nothing comes after it.)
  const compactIdle = !!compacting && convo.quietAt !== undefined && since - convo.quietAt > IDLE_COMPACT_GAP
  const showRunbar = shouldShowRunningBar({ working, hasAsk: !!ask, compactIdle, termShown })
  const turnLive = useMemo(
    () => ({ out: convo.meta?.turn_out, effort: convo.meta?.effort, runbarShown: showRunbar }),
    [convo.meta?.turn_out, convo.meta?.effort, showRunbar],
  )
  // (Subagents it sent off still out, as its log says: what it waits on —
  // unless a call of its own is out, a command it runs meanwhile.)
  const outCall = useMemo(() => callOut(convo.entries), [convo.entries])
  const agentsOut = working && !outCall ? runningItems.filter((r) => r.kind === 'agent').length : 0
  // (Quiet, waiting on those: the list over the composer says so in its head, not a line of the thread.)
  const waitingOn = convo.status === 'ready' && (quiet || quietLong > 0) && agentsOut > 0 ? agentsOut : 0
  // How long this turn has gone on: from the last user prompt OR the latest
  // wake-up event (scheduled task / peer / background completion), whichever
  // started the current turn most recently.
  const lastUser = useMemo(
    () =>
      resolveActiveTurnStart({
        list,
        fallbackStartedAt: findCurrentTurnStartTs(convo.entries),
        agentSince: agent?.since ?? 0,
        partTimeOf: (p) => partTime.get(p),
      }),
    [list, convo.entries, agent?.since],
  )

  // Another conversation in front (another pane, another tab's, or another
  // log of the same pane: /clear, /resume): from its end, nothing of the one
  // before opened or shown (its items' keys may come again in this one).
  // What was read of each conversation (the last entry in view at its end,
  // shown in front): coming back, what came after it is marked so (one
  // line before the first item that begins after it), for this visit.
  const [unreadAfter, setUnreadAfter] = useState<number | null>(null)
  const unreadAt = unreadAfter === null ? -1 : list.findIndex((it) => startSeq(it) > unreadAfter)
  const unreadAtNow = useRef(unreadAt)
  unreadAtNow.current = unreadAt
  const [visibleTailCount, setVisibleTailCount] = useState(INITIAL_VISIBLE_ITEMS)
  const visibleTailCountNow = useRef(visibleTailCount)
  visibleTailCountNow.current = visibleTailCount
  // Pin the starting item key of the mounted window while reading history or
  // after initial unread inclusion so tail appends never re-collapse items.
  const pinnedFloorKeyRef = useRef<string | null>(null)
  const pinnedFloorIdxRef = useRef(-1)
  const initialUnreadDecidedRef = useRef<string | null>(null)
  const expandingWindowRef = useRef(false)
  const expandPrevFloorRef = useRef(0)
  const expandUnlockFrameRef = useRef<number | null>(null)
  const bottomCollapseTimerRef = useRef<number | null>(null)
  const pendingBottomCollapseRef = useRef(false)
  const [collapseTick, setCollapseTick] = useState(0)
  const activeSearchHitKeyRef = useRef<string | null>(null)
  const pendingUnreadScrollRef = useRef<{ of?: string; gen: number; auto: boolean; readAt?: number } | null>(null)
  const [unreadJumpTick, setUnreadJumpTick] = useState(0)
  const going = useRef(0)
  const pendingLandRef = useRef<{ n: number; of?: string; gen: number; key: string } | null>(null)
  const pendingGoToRef = useRef<{
    n: number
    of?: string
    gen: number
    key: string
    idx: number
    field: string
    tool?: string
    stepKey?: string
    needsExpand: boolean
    expandPasses: number
    gone: () => void
  } | null>(null)
  const [goToTick, setGoToTick] = useState(0)
  useEffect(() => {
    return () => {
      if (expandUnlockFrameRef.current !== null) {
        cancelAnimationFrame(expandUnlockFrameRef.current)
        expandUnlockFrameRef.current = null
      }
      if (bottomCollapseTimerRef.current !== null) {
        clearTimeout(bottomCollapseTimerRef.current)
        bottomCollapseTimerRef.current = null
      }
      expandingWindowRef.current = false
    }
  }, [])
  // (Coming back to it while following: shown from that line, if there is
  // more than a screen of it; once, as soon as the line is known.)
  const toUnread = useRef<{ after: number; until: number; readAt: number } | null>(null)
  // (That line further up than UNREAD_FAR screens: shown from its end, the
  // latest — read elsewhere meanwhile, another device, or a long while — a
  // button at the top to that line. Gone once it is gone to, or in view.)
  const [farUnread, setFarUnread] = useState(false)
  const farUnreadNow = useRef(false)
  farUnreadNow.current = farUnread
  const lastSeq = convo.entries.length ? convo.entries[convo.entries.length - 1].seq : 0
  const ofNow = useRef({ of: convo.of, gen: convo.gen, last: lastSeq })
  ofNow.current = { of: convo.of, gen: convo.gen, last: lastSeq }
  const markRead = useCallback(() => {
    const el = box.current
    const o = ofNow.current
    if (!el || !o.of || !o.last || !activeNow.current || document.hidden || termShownNow.current) return
    if (el.scrollHeight - el.scrollTop - el.clientHeight < 48) readUpTo(o.of, o.gen, o.last)
  }, [])
  // Back to one read before (its entries kept, of the same reading of its
  // log): where it was left, followed or read at (its items opened as they were).
  const shownOf = useRef<{ of?: string; gen: number } | null>(null)
  const restoring = useRef<Place | null>(null) // (until its items are opened as they were: put back then)
  const openedNow = useRef(opened)
  openedNow.current = opened
  const allOpenNow = useRef(allOpen)
  allOpenNow.current = allOpen
  const unfoldedNow = useRef(unfolded)
  unfoldedNow.current = unfolded
  const keepPlace = useCallback(() => {
    markRead()
    const was = shownOf.current
    // (When its end was last read, as it is left: what coming back goes by —
    // reading it again on the way back must not make that "just now", review.)
    const r = was?.of ? reads.get(was.of) : undefined
    if (was?.of && r) {
      leftRead.delete(was.of)
      leftRead.set(was.of, r.at)
      while (leftRead.size > 50) leftRead.delete(leftRead.keys().next().value!)
    }
    if (was?.of) {
      const shownCount = Math.max(visibleTailCountNow.current, Math.max(0, listNow.current.length - renderFloorNow.current))
      keepAt(was.of, {
        gen: was.gen,
        stuck: stuck.current,
        anchors: anchors.current,
        noted: notedList.current,
        opened: openedNow.current,
        allOpen: allOpenNow.current,
        unfolded: unfoldedNow.current,
        visibleTailCount: shownCount,
        pinnedFloorKey: pinnedFloorKeyRef.current,
      })
    }
  }, [])
  useLayoutEffect(() => {
    // (The same conversation shown again — from a tab behind, its state kept —: only where it was put back, as
    // display: none lost its scroll; what is open and unfolded stays. Review of 11-25.)
    if (shownOf.current && shownOf.current.of === convo.of && shownOf.current.gen === convo.gen) {
      const p = convo.of ? places.get(convo.of) : undefined
      if (initialAnchorRef.current === 'latest-answer' && (!p || p.stuck || !p.anchors.length)) {
        pendingLatestAnchorRef.current = { of: convo.of, gen: convo.gen }
        stuck.current = false
      } else if (stuck.current || !p || p.stuck || !p.anchors.length) {
        stuck.current = true // (at its end: kept there as more comes)
        setAway(false)
        pin()
      } else {
        anchors.current = p.anchors
        restoring.current = p
        if (p.pinnedFloorKey !== undefined) {
          pinnedFloorKeyRef.current = p.pinnedFloorKey
          pinnedFloorIdxRef.current = -1
        }
        if (p.visibleTailCount && p.visibleTailCount > visibleTailCountNow.current) {
          visibleTailCountNow.current = p.visibleTailCount
          setVisibleTailCount((cur) => Math.max(cur, p.visibleTailCount!))
        }
      }
      comeBack() // (what came while it was behind: marked as on coming back to it — its active stayed true, frozen)
      return
    }
    if (shownOf.current?.of !== convo.of) {
      keepPlace()
    }
    expandingWindowRef.current = false
    expandPrevFloorRef.current = 0
    if (expandUnlockFrameRef.current !== null) {
      cancelAnimationFrame(expandUnlockFrameRef.current)
      expandUnlockFrameRef.current = null
    }
    if (bottomCollapseTimerRef.current !== null) {
      clearTimeout(bottomCollapseTimerRef.current)
      bottomCollapseTimerRef.current = null
    }
    pendingBottomCollapseRef.current = false
    activeSearchHitKeyRef.current = null
    pendingUnreadScrollRef.current = null
    pendingGoToRef.current = null
    pendingLandRef.current = null
    initialUnreadDecidedRef.current = null
    shownOf.current = { of: convo.of, gen: convo.gen }
    const seen = convo.of ? reads.get(convo.of) : undefined
    // (What is new may come with the next read, after what was kept shows.)
    const after = seen && seen.gen === convo.gen ? seen.seq : null
    setUnreadAfter(after)
    const p = convo.of ? places.get(convo.of) : undefined
    const sameGen = !!p && p.gen === convo.gen && convo.entries.length > 0
    const back = sameGen && !p.stuck && p.anchors.length > 0
    if (sameGen) {
      // (Of its runs opened, those still there: as the list keeps them, so
      // what is put back is what will be drawn.)
      const keys = new Set(list.flatMap((it) => (it.kind === 'work' ? [it.key] : [])))
      if (!Object.keys(p.opened).every((k) => keys.has(k))) p.opened = Object.fromEntries(Object.entries(p.opened).filter(([k]) => keys.has(k)))
    }
    if (back) {
      let restoredTail = Math.max(INITIAL_VISIBLE_ITEMS, p.visibleTailCount ?? INITIAL_VISIBLE_ITEMS)
      const anchorKey = p.anchors[0]?.key
      if (anchorKey) {
        const anchorIdx = list.findIndex((it) => placeKey(it) === anchorKey)
        if (anchorIdx >= 0) {
          restoredTail = visibleTailCountForIndex(list.length, anchorIdx, restoredTail)
        }
      }
      visibleTailCountNow.current = restoredTail
      setVisibleTailCount(restoredTail)
      pinnedFloorKeyRef.current = p.pinnedFloorKey ?? null
      pinnedFloorIdxRef.current = -1
    } else {
      visibleTailCountNow.current = INITIAL_VISIBLE_ITEMS
      setVisibleTailCount(INITIAL_VISIBLE_ITEMS)
      pinnedFloorKeyRef.current = null
      pinnedFloorIdxRef.current = -1
    }
    const wantLatestAnchor = initialAnchorRef.current === 'latest-answer'
    pendingLatestAnchorRef.current = wantLatestAnchor ? { of: convo.of, gen: convo.gen } : null
    stuck.current = wantLatestAnchor ? false : !back
    setAway(back)
    setOpened(sameGen ? p.opened : {})
    setAllOpen(keptExpandLevel(convo.of))
    setUnfolded(sameGen ? p.unfolded : {}) // (keys are of one conversation: never another's)
    setChanges(null)
    setSubs(null)
    anchors.current = !wantLatestAnchor && back ? p.anchors : []
    notedList.current = !wantLatestAnchor && back ? p.noted : []
    restoring.current = !wantLatestAnchor && back ? p : null
    toUnread.current = !wantLatestAnchor && !back && after !== null && seen ? { after, until: Date.now() + 8000, readAt: leftRead.get(convo.of!) ?? seen.at } : null
    setFarUnread(false)
    if (!wantLatestAnchor && !back) pin()
  }, [convo.of, convo.gen])
  useEffect(() => keepPlace, [keepPlace]) // (and as the view goes)
  // (And as it goes to the back: another tab, the page hidden; coming to
  // the front again, what came meanwhile is marked as on coming back to it.)
  const comeBack = useCallback(() => {
    const o = ofNow.current
    const seen = o.of ? reads.get(o.of) : undefined
    if (!seen || seen.gen !== o.gen) return
    setUnreadAfter(seen.seq)
    if (stuck.current) toUnread.current = { after: seen.seq, until: Date.now() + 8000, readAt: (o.of && leftRead.get(o.of)) || seen.at }
  }, [])
  comeBackNow.current = comeBack
  const wasActive = useRef(active)
  useEffect(() => {
    if (!active) keepPlace()
    else if (!wasActive.current) comeBack()
    wasActive.current = active
    const onSeen = () => (document.hidden ? keepPlace() : activeNow.current && comeBack())
    document.addEventListener('visibilitychange', onSeen)
    return () => document.removeEventListener('visibilitychange', onSeen)
  }, [active, keepPlace, comeBack])
  // Reads in that bring nothing (parts all of one long line): after three
  // in a row it goes on only when asked (the note becomes a button).
  const [olderPaused, setOlderPaused] = useState(false)
  const olderPausedNow = useRef(false)
  // (Searching, the part before is read in only when asked: a batch read in
  // for the search, its top near, does not read on by itself.)
  const [searching, setSearching] = useState(false)
  const searchingNow = useRef(searching)
  searchingNow.current = searching
  const [turnsShown, setTurnsShown] = useState(false) // (the panel of the person's turns in the whole log: convoTurnsPanel)
  let maxFloor: number | null = null
  const pinnedKey = pinnedFloorKeyRef.current
  if (pinnedKey && list.length > 0) {
    const prevIdx = pinnedFloorIdxRef.current
    if (prevIdx >= 0 && prevIdx < list.length && itemKey(list[prevIdx]) === pinnedKey) {
      maxFloor = prevIdx
    } else {
      const foundIdx = list.findIndex((it) => itemKey(it) === pinnedKey)
      if (foundIdx >= 0) {
        // When already expanded to 0 and loadOlder prepended earlier items, keep
        // the newly prepended history mounted instead of hiding it behind a floor.
        if (prevIdx === 0 && foundIdx > 0) {
          pinnedFloorKeyRef.current = itemKey(list[0])
          pinnedFloorIdxRef.current = 0
          maxFloor = 0
        } else {
          pinnedFloorIdxRef.current = foundIdx
          maxFloor = foundIdx
        }
      } else {
        pinnedFloorIdxRef.current = -1
      }
    }
  }
  const unreadDecisionKey = `${convo.of ?? ''}:${convo.gen}:${unreadAfter ?? ''}`
  const allowUnreadWindow = unreadAt >= 0 && initialUnreadDecidedRef.current !== unreadDecisionKey
  const rawRenderFloor = computeRenderFloor({
    listLength: list.length,
    visibleTailCount,
    searchOpen: searching,
    unreadAt,
    allowUnreadWindow,
    maxFloor,
  })
  const renderFloor = alignRenderFloorForClosedFold(
    rawRenderFloor,
    list,
    folds.of,
    folds.at,
    (k) => unfolded[k] ?? (allOpen >= 2),
  )
  if (list.length > 0) {
    if (allowUnreadWindow) {
      initialUnreadDecidedRef.current = unreadDecisionKey
      const baseFloor = Math.max(0, list.length - visibleTailCount)
      if (rawRenderFloor === unreadAt && rawRenderFloor < baseFloor && rawRenderFloor < list.length) {
        pinnedFloorKeyRef.current = itemKey(list[rawRenderFloor])
        pinnedFloorIdxRef.current = rawRenderFloor
      }
    }
    if (!stuck.current && rawRenderFloor < list.length) {
      if (pinnedFloorKeyRef.current === null || (maxFloor !== null && rawRenderFloor < maxFloor)) {
        pinnedFloorKeyRef.current = itemKey(list[rawRenderFloor])
        pinnedFloorIdxRef.current = rawRenderFloor
      }
    }
  }
  const rawRenderFloorNow = useRef(rawRenderFloor)
  rawRenderFloorNow.current = rawRenderFloor
  const renderFloorNow = useRef(renderFloor)
  renderFloorNow.current = renderFloor
  const onToggleFold = useCallback((key: string, open: boolean) => {
    if (open) {
      for (const [headIdx, entry] of heldNow.current.folds.at) {
        if (entry.key === key) {
          if (headIdx < rawRenderFloorNow.current) {
            const nextTail = visibleTailCountForIndex(listNow.current.length, headIdx, visibleTailCountNow.current)
            visibleTailCountNow.current = nextTail
            const nextFloor = Math.max(0, listNow.current.length - nextTail)
            if (listNow.current[nextFloor]) {
              pinnedFloorKeyRef.current = itemKey(listNow.current[nextFloor])
              pinnedFloorIdxRef.current = nextFloor
            }
            setVisibleTailCount((cur) => visibleTailCountForIndex(listNow.current.length, headIdx, cur))
          }
          break
        }
      }
    }
    setUnfolded((u) => ({ ...u, [key]: open }))
  }, [])
  olderPausedNow.current = olderPaused || searching || turnsShown // (the turns panel reads back on its own, as asked: not the top's reading too — review517)
  // (Brought something: the first entry is an earlier one. What came at the end meanwhile does not count.)
  const firstSeq = convo.entries.length ? convo.entries[0].seq : 0
  const emptyReads = useRef({ n: 0, first: 0, was: false })
  useEffect(() => {
    const r = emptyReads.current
    if (convo.loadingOlder && !r.was) r.first = firstSeq
    if (!convo.loadingOlder && r.was) {
      r.n = firstSeq < r.first ? 0 : r.n + 1
      setOlderPaused(r.n >= 3)
    }
    r.was = convo.loadingOlder
  }, [convo.loadingOlder, firstSeq])
  useEffect(() => {
    emptyReads.current = { n: 0, first: 0, was: false }
    setOlderPaused(false)
  }, [convo.of, convo.gen])
  // The part before, read in when its line comes near (as the top is
  // scrolled to): what was in view stays where it was as it goes in above.
  const olderRef = useRef<HTMLParagraphElement>(null)
  const windowBannerRef = useRef<HTMLDivElement>(null)
  const convoNow = useRef(convo)
  convoNow.current = convo
  useEffect(() => {
    const el = olderRef.current
    const root = box.current
    if (!el || !root || !convo.older || convo.olderCut) return
    const io = new IntersectionObserver(
      (es) => {
        const c = convoNow.current
        if (renderFloorNow.current > 0) return
        if (es.some((e) => e.isIntersecting) && c.older && !c.olderCut && !c.loadingOlder && !olderPausedNow.current) c.loadOlder()
      },
      { root, rootMargin: '600px 0px 0px 0px' },
    )
    io.observe(el)
    return () => io.disconnect()
  }, [convo.older, convo.olderCut, convo.loadingOlder, convo.of, olderPaused, searching, turnsShown, renderFloor])
  // What is in view stays where it is as items come in or change above it
  // (the part before read in, a turn opened higher up), unless the end is
  // kept in view: a few items in view are noted with where they are, and
  // after each change the first still there is put back. (By hand: Safari
  // has no scroll anchoring. The column's children, past its first note,
  // are the list's items in order.)
  // (Each also by its place from the end: kept when only what was before
  // changed, as a run read from its middle takes in its start, and its key.)
  const anchors = useRef<Anchor[]>([])
  const notedList = useRef<typeof list>([]) // (the list they were noted in)
  const listNow = useRef(list)
  listNow.current = list
  // (The turn read now, for the rail at the side: of the person's messages,
  // the last at the top quarter of the view or above it. Only while the
  // rail is shown.)
  const railAt = useMemo(railCell, [])
  const railNow = useRef(rail)
  railNow.current = rail
  const note = useCallback(() => {
    const el = box.current
    const c = col.current
    if (!el || !c) return
    if (el.clientHeight <= 0) return
    const view = el.getBoundingClientRect()
    const kids = [...c.children].filter((k) => !k.hasAttribute('data-aside'))
    const out: Anchor[] = []
    const last = listNow.current.length ? placeKey(listNow.current[listNow.current.length - 1]) : ''
    const floor = Math.max(0, renderFloorNow.current)
    // (The first in view by halving: start at renderFloor so zero-height
    // .convo-held placeholders before it never become scroll anchors.)
    let lo = Math.min(floor, kids.length)
    let hi = kids.length
    while (lo < hi) {
      const mid = (lo + hi) >> 1
      if (kids[mid].getBoundingClientRect().bottom <= view.top) lo = mid + 1
      else hi = mid
    }
    for (let i = lo; i < kids.length && out.length < 5; i++) {
      if (i < floor) continue
      const node = kids[i]
      if (node.classList.contains('convo-held')) continue
      const it = listNow.current[i]
      const r = node.getBoundingClientRect()
      if (!it || r.top >= view.bottom) break
      if (r.bottom <= view.top) continue
      out.push({ key: placeKey(it), top: r.top - view.top, fromEnd: listNow.current.length - i, last })
    }
    anchors.current = out
    notedList.current = listNow.current
    if (farUnreadNow.current) {
      const line = c.querySelector<HTMLElement>(':scope > .convo-unread')
      const lr = line?.getBoundingClientRect()
      if (!lr || (lr.bottom > view.top && lr.top < view.bottom)) setFarUnread(false) // (in view, or gone — review)
    }
    const r = railNow.current
    const shown = r.turns.length > 0 && (el.parentElement?.querySelector<HTMLElement>(':scope > .convo-rail')?.offsetParent ?? null) !== null
    if (!shown) return
    // (Of the list, the last item begun in the view's top quarter — the
    // first in it, at least; at the end, the last of all.)
    let upTo = lo
    while (upTo < kids.length && kids[upTo].classList.contains('convo-held')) upTo++
    if (el.scrollTop + el.clientHeight >= el.scrollHeight - 4) upTo = kids.length - 1
    else {
      let cur = upTo
      while (cur + 1 < kids.length) {
        cur++
        if (kids[cur].classList.contains('convo-held')) continue
        if (kids[cur].getBoundingClientRect().top < view.top + view.height / 4) upTo = cur
        else break
      }
    }
    // (The last turn at or before it: by halving.)
    let a = 0
    let b = r.at.length
    while (a < b) {
      const m = (a + b) >> 1
      if (r.at[m] <= upTo) a = m + 1
      else b = m
    }
    railAt.set(a > 0 ? r.turns[a - 1].key : '')
  }, [railAt])
  const requestUnreadJump = useCallback((opts: { auto: boolean; readAt?: number }) => {
    const uAt = unreadAtNow.current
    if (uAt < 0) return
    const { of, gen } = convoNow.current
    if (uAt < renderFloorNow.current) {
      if (opts.auto && listNow.current.length - uAt > UNREAD_TAIL_INCLUDE_MAX && opts.readAt !== undefined && Date.now() - opts.readAt > UNREAD_STALE_MS) {
        setFarUnread(true)
        return
      }
      const nextTail = visibleTailCountForIndex(listNow.current.length, uAt, visibleTailCountNow.current)
      visibleTailCountNow.current = nextTail
      const nextFloor = Math.max(0, listNow.current.length - nextTail)
      if (listNow.current[nextFloor]) {
        pinnedFloorKeyRef.current = itemKey(listNow.current[nextFloor])
        pinnedFloorIdxRef.current = nextFloor
      }
      pendingUnreadScrollRef.current = { of, gen, auto: opts.auto, readAt: opts.readAt }
      setVisibleTailCount((cur) => visibleTailCountForIndex(listNow.current.length, uAt, cur))
      setUnreadJumpTick((x) => x + 1)
      return
    }
    pendingUnreadScrollRef.current = { of, gen, auto: opts.auto, readAt: opts.readAt }
    setUnreadJumpTick((x) => x + 1)
  }, [])
  useLayoutEffect(() => {
    const el = box.current
    const c = col.current
    // (Being put back: not before its items are opened as they were, nor noted till then.)
    const r = restoring.current
    if (r && (opened !== r.opened || allOpen !== r.allOpen || unfolded !== r.unfolded)) return
    const kids = c ? [...c.children].filter((k) => !k.hasAttribute('data-aside')) : []
    const at = new Map(list.map((it, i) => [placeKey(it), i]))
    const mountedAt = (idx: number): HTMLElement | undefined => {
      if (idx < renderFloor || idx < 0 || idx >= kids.length) return undefined
      const node = kids[idx] as HTMLElement | undefined
      if (!node || node.classList.contains('convo-held')) return undefined
      return node
    }
    if (r && r.anchors.length) {
      const wantedIdx = r.anchors.map((a) => at.get(a.key)).find((idx): idx is number => idx !== undefined)
      if (wantedIdx !== undefined && wantedIdx < renderFloor) {
        const nextTail = visibleTailCountForIndex(list.length, wantedIdx, visibleTailCountNow.current)
        visibleTailCountNow.current = nextTail
        setVisibleTailCount((cur) => visibleTailCountForIndex(list.length, wantedIdx, cur))
        return
      }
    }
    if (el && c && !stuck.current && anchors.current.length && !pendingGoToRef.current && !pendingLandRef.current) {
      const view = el.getBoundingClientRect()
      const lastNow = list.length ? placeKey(list[list.length - 1]) : ''
      // (None there by its key, the end as it was: by its place from the end,
      // if what is there now is new: one there before is another item, moved.)
      const byPlace = () => {
        const before = new Set(notedList.current.map(placeKey))
        return anchors.current.find((a) => {
          const j = list.length - a.fromEnd
          return a.last === lastNow && j >= 0 && j < list.length && !!mountedAt(j) && !before.has(placeKey(list[j]))
        })
      }
      const hit =
        anchors.current.find((a) => {
          const idx = at.get(a.key)
          return idx !== undefined && !!mountedAt(idx)
        }) ?? byPlace()
      const i = hit ? (at.get(hit.key) ?? list.length - hit.fromEnd) : -1
      const k = hit ? mountedAt(i) : undefined
      if (hit && k) {
        const d = k.getBoundingClientRect().top - view.top - hit.top
        if (Math.abs(d) >= 1) {
          el.scrollTop += d
          did.current.set = el.scrollTop
        }
      } else if (restoring.current) {
        // (Where it was left is not among what is read: its end, followed.)
        stuck.current = true
        setAway(false)
        pin()
      }
    }
    restoring.current = null
    if (expandingWindowRef.current && (renderFloor < expandPrevFloorRef.current || renderFloor === 0)) {
      if (expandUnlockFrameRef.current !== null) cancelAnimationFrame(expandUnlockFrameRef.current)
      expandUnlockFrameRef.current = requestAnimationFrame(() => {
        expandUnlockFrameRef.current = null
        expandingWindowRef.current = false
      })
    }
    const tu = toUnread.current
    if (tu && Date.now() > tu.until) toUnread.current = null // (too late: what comes now is followed as it comes)
    else if (tu && tu.after === unreadAfter && el && c && unreadAt >= 0) {
      toUnread.current = null
      if (stuck.current) {
        if (unreadAt < renderFloor) {
          if (list.length - unreadAt > UNREAD_TAIL_INCLUDE_MAX && Date.now() - tu.readAt > UNREAD_STALE_MS) {
            setFarUnread(true)
          } else {
            const nextTail = visibleTailCountForIndex(list.length, unreadAt, visibleTailCountNow.current)
            visibleTailCountNow.current = nextTail
            const nextFloor = Math.max(0, list.length - nextTail)
            if (list[nextFloor]) {
              pinnedFloorKeyRef.current = itemKey(list[nextFloor])
              pinnedFloorIdxRef.current = nextFloor
            }
            pendingUnreadScrollRef.current = { of: convo.of, gen: convo.gen, auto: true, readAt: tu.readAt }
            setVisibleTailCount((cur) => visibleTailCountForIndex(list.length, unreadAt, cur))
          }
        } else {
          pendingUnreadScrollRef.current = { of: convo.of, gen: convo.gen, auto: true, readAt: tu.readAt }
        }
      }
    }
    const pu = pendingUnreadScrollRef.current
    if (pu && el && c) {
      if (pu.of !== convo.of || pu.gen !== convo.gen || unreadAt < 0) {
        pendingUnreadScrollRef.current = null
      } else if (unreadAt < renderFloor) {
        const nextTail = visibleTailCountForIndex(list.length, unreadAt, visibleTailCountNow.current)
        visibleTailCountNow.current = nextTail
        setVisibleTailCount((cur) => visibleTailCountForIndex(list.length, unreadAt, cur))
      } else {
        pendingUnreadScrollRef.current = null
        const line = c.querySelector<HTMLElement>(':scope > .convo-unread')
        if (line) {
          if (pu.auto) {
            const below = el.scrollHeight - (line.offsetTop - c.offsetTop)
            if (stuck.current) {
              // (More than a screen of it: shown from that line — unless it is far up
              // and was read long ago, then from the end, a button to it — 11-05:
              // back on an iPad three hours after reading on a Mac, it went sixteen
              // screens up. Back soon, read on from there however much came.)
              if (below > el.clientHeight * UNREAD_FAR && pu.readAt !== undefined && Date.now() - pu.readAt > UNREAD_STALE_MS) {
                setFarUnread(true)
              } else if (below > el.clientHeight) {
                stuck.current = false
                setAway(true)
                if (list[renderFloor]) {
                  pinnedFloorKeyRef.current = itemKey(list[renderFloor])
                  pinnedFloorIdxRef.current = renderFloor
                }
                el.scrollTop += line.getBoundingClientRect().top - el.getBoundingClientRect().top - 8
                did.current.set = el.scrollTop
              }
            }
          } else {
            stuck.current = false
            did.current.glide = false
            setAway(true)
            if (list[renderFloor]) {
              pinnedFloorKeyRef.current = itemKey(list[renderFloor])
              pinnedFloorIdxRef.current = renderFloor
            }
            el.scrollTop += line.getBoundingClientRect().top - el.getBoundingClientRect().top - 8
            did.current.set = el.scrollTop
          }
        }
      }
    }
    const didBottomCollapse = pendingBottomCollapseRef.current
    if (didBottomCollapse) {
      pendingBottomCollapseRef.current = false
      if (stuck.current) {
        pin()
      }
    }
    const pla = pendingLatestAnchorRef.current
    if (
      pla &&
      initialAnchorRef.current === 'latest-answer' &&
      pla.of === convo.of &&
      pla.gen === convo.gen &&
      list.length > 0 &&
      convo.status === 'ready'
    ) {
      if (applyLatestAnswerAnchor()) {
        pendingLatestAnchorRef.current = null
        if (list[renderFloor]) {
          pinnedFloorKeyRef.current = itemKey(list[renderFloor])
          pinnedFloorIdxRef.current = renderFloor
        }
      }
    }
    note()
    if (didBottomCollapse && convo.of) {
      const prevPlace = places.get(convo.of)
      if (prevPlace && prevPlace.gen === convo.gen) {
        keepAt(convo.of, {
          ...prevPlace,
          stuck: stuck.current,
          anchors: anchors.current,
          noted: notedList.current,
          visibleTailCount: INITIAL_VISIBLE_ITEMS,
          pinnedFloorKey: null,
        })
      }
    }
    markRead()
  }, [list, opened, allOpen, unfolded, renderFloor, collapseTick, unreadAfter, unreadAt, unreadJumpTick, searching, active, termShown, convo.of, convo.gen, convo.status, note, markRead, pin, applyLatestAnswerAnchor])
  const showEarlier = useCallback(() => {
    const floor = renderFloorNow.current
    if (expandingWindowRef.current || floor <= 0) return
    expandingWindowRef.current = true
    expandPrevFloorRef.current = floor
    if (expandUnlockFrameRef.current !== null) {
      cancelAnimationFrame(expandUnlockFrameRef.current)
      expandUnlockFrameRef.current = null
    }
    const el = box.current
    const c = col.current
    let firstAnchor: Anchor | null = null
    if (el && c) {
      const view = el.getBoundingClientRect()
      const kids = [...c.children].filter((k) => !k.hasAttribute('data-aside'))
      const last = listNow.current.length ? placeKey(listNow.current[listNow.current.length - 1]) : ''
      for (let i = floor; i < kids.length; i++) {
        const node = kids[i] as HTMLElement
        if (node.classList.contains('convo-held')) continue
        const r = node.getBoundingClientRect()
        if (r.bottom > view.top) {
          const it = listNow.current[i]
          if (it) firstAnchor = { key: placeKey(it), top: r.top - view.top, fromEnd: listNow.current.length - i, last }
          break
        }
      }
    }
    note()
    if (firstAnchor) {
      anchors.current = [firstAnchor, ...anchors.current.filter((a) => a.key !== firstAnchor!.key)]
      notedList.current = listNow.current
    }
    stuck.current = false
    const currentShown = Math.max(0, listNow.current.length - floor)
    const nextTail = Math.max(visibleTailCountNow.current, currentShown) + VISIBLE_ITEMS_STEP
    visibleTailCountNow.current = nextTail
    const nextFloor = Math.max(0, listNow.current.length - nextTail)
    if (listNow.current[nextFloor]) {
      pinnedFloorKeyRef.current = itemKey(listNow.current[nextFloor])
      pinnedFloorIdxRef.current = nextFloor
    }
    setVisibleTailCount((n) => Math.max(n, currentShown) + VISIBLE_ITEMS_STEP)
  }, [note])
  useEffect(() => {
    const el = windowBannerRef.current
    const root = box.current
    if (!el || !root || renderFloor <= 0 || !active) return
    const io = new IntersectionObserver(
      (es) => {
        if (expandingWindowRef.current) return
        if (!stuck.current && es.some((e) => e.isIntersecting) && renderFloorNow.current > 0) {
          showEarlier()
        }
      },
      { root, rootMargin: '400px 0px 0px 0px' },
    )
    io.observe(el)
    return () => io.disconnect()
  }, [renderFloor, active, convo.of, showEarlier])
  const showStartingEmpty =
    Boolean(starting) &&
    (convo.status === 'loading' ||
      (convo.status === 'none' && (!convo.bind || (convo.reason === 'no_log' && convo.entries.length === 0 && pending.length === 0 && !ask))))
  const isStandaloneEmptyState =
    (showStartingEmpty && pending.length === 0) ||
    convo.status === 'loading' ||
    convo.status === 'error' ||
    (convo.status === 'none' &&
      !shouldHideConvoNoneForAsk(convo.reason, !!ask, pending.length) &&
      !(convo.reason === 'no_log' && pending.length > 0)) ||
    (convo.status === 'ready' && list.length === 0 && !convo.older && pending.length === 0)

  // Before the new content is laid out, note whether the end was in view;
  // after, keep it there (or keep standalone empty/status cards pinned to the top).
  const wasStandaloneRef = useRef(false)
  useLayoutEffect(() => {
    const entering = isStandaloneEmptyState && !wasStandaloneRef.current
    wasStandaloneRef.current = isStandaloneEmptyState
    if (entering) {
      if (initialAnchorRef.current !== 'latest-answer') {
        stuck.current = true
      }
      setAway(false)
      pin()
    } else if (stuck.current) {
      pin()
    }
    markRead()
  }, [list, pending, working, quiet, convo.tasks, !!ask, showRunbar, isStandaloneEmptyState, convo.status, convo.reason])
  // Following the end is left by any move the page did not make itself:
  // the person's scrolling, or the browser's own jump (finding in the page,
  // a screen reader); a move made by the list laid out anew (a card opened
  // or shut, the keyboard come or gone, what is above read in) puts the end
  // back in view. It is taken up again only by the person's own scrolling
  // to the end (a wheel, a finger, a key, the scroll bar), or the button: a
  // layout that presses the view to the end does not.
  const activeNow = useRef(active)
  activeNow.current = active
  const clearBottomCollapseTimer = useCallback(() => {
    if (bottomCollapseTimerRef.current !== null) {
      clearTimeout(bottomCollapseTimerRef.current)
      bottomCollapseTimerRef.current = null
    }
  }, [])
  // Preserve the currently mounted floor across return-to-bottom / smooth-scroll
  // transitions so upper DOM never collapses prematurely before the 600ms idle
  // guards (distance, selection, search hit, glide) have all cleared.
  const preserveWindowFloor = useCallback(() => {
    const defaultFloor = Math.max(0, listNow.current.length - INITIAL_VISIBLE_ITEMS)
    const curFloor = rawRenderFloorNow.current
    if (curFloor < defaultFloor && pinnedFloorKeyRef.current === null && listNow.current[curFloor]) {
      pinnedFloorKeyRef.current = itemKey(listNow.current[curFloor])
      pinnedFloorIdxRef.current = curFloor
    }
  }, [])
  const scheduleBottomCollapse = useCallback(() => {
    clearBottomCollapseTimer()
    if (visibleTailCountNow.current <= INITIAL_VISIBLE_ITEMS && pinnedFloorKeyRef.current === null) return
    const scheduledOf = ofNow.current.of
    const scheduledGen = ofNow.current.gen
    bottomCollapseTimerRef.current = window.setTimeout(() => {
      bottomCollapseTimerRef.current = null
      const el = box.current
      if (!el || !activeNow.current || termShownNow.current || el.clientHeight <= 0) return
      if (toUnread.current && Date.now() > toUnread.current.until) toUnread.current = null
      const distanceFromBottom = Math.max(0, el.scrollHeight - el.scrollTop - el.clientHeight)
      const activeSearchHitIndex =
        searchingNow.current && activeSearchHitKeyRef.current
          ? listNow.current.findIndex((it) => itemKey(it) === activeSearchHitKeyRef.current)
          : -1
      const hasSelectionInScroll = (() => {
        const sel = typeof window !== 'undefined' && typeof window.getSelection === 'function' ? window.getSelection() : null
        if (!sel || sel.isCollapsed || sel.rangeCount === 0) return false
        if ((sel.anchorNode && el.contains(sel.anchorNode)) || (sel.focusNode && el.contains(sel.focusNode))) return true
        try {
          const r = sel.getRangeAt(0)
          if (el.contains(r.commonAncestorContainer)) return true
          if (typeof r.intersectsNode === 'function' && r.intersectsNode(el)) return true
        } catch {}
        return false
      })()
      const genTransitioning =
        !shownOf.current ||
        shownOf.current.of !== ofNow.current.of ||
        shownOf.current.gen !== ofNow.current.gen ||
        scheduledOf !== ofNow.current.of ||
        scheduledGen !== ofNow.current.gen ||
        restoring.current !== null ||
        expandingWindowRef.current
      if (
        !shouldCollapseWindowAtBottom({
          stuck: stuck.current,
          distanceFromBottom,
          visibleTailCount: visibleTailCountNow.current,
          pinnedFloorKey: pinnedFloorKeyRef.current,
          hasPendingGoTo: Boolean(
            pendingGoToRef.current ||
              pendingLandRef.current ||
              pendingUnreadScrollRef.current ||
              toUnread.current ||
              did.current.glide,
          ),
          searchOpen: searchingNow.current,
          activeSearchHitIndex,
          listLength: listNow.current.length,
          hasSelectionInScroll,
          genTransitioning,
        })
      ) {
        return
      }
      pendingBottomCollapseRef.current = true
      visibleTailCountNow.current = INITIAL_VISIBLE_ITEMS
      pinnedFloorKeyRef.current = null
      pinnedFloorIdxRef.current = -1
      setVisibleTailCount(INITIAL_VISIBLE_ITEMS)
      setCollapseTick((n) => n + 1)
      const curOf = ofNow.current.of
      if (curOf) {
        const prevPlace = places.get(curOf)
        if (prevPlace && prevPlace.gen === ofNow.current.gen) {
          keepAt(curOf, {
            ...prevPlace,
            stuck: true,
            visibleTailCount: INITIAL_VISIBLE_ITEMS,
            pinnedFloorKey: null,
          })
        }
      }
    }, BOTTOM_COLLAPSE_IDLE_MS)
  }, [clearBottomCollapseTimer])
  useEffect(() => {
    if (!searching) {
      activeSearchHitKeyRef.current = null
      if (stuck.current) scheduleBottomCollapse()
      return
    }
    const onSearchInput = (e: Event) => {
      const target = e.target
      if (target instanceof HTMLInputElement && target.classList.contains('convo-search-input')) {
        activeSearchHitKeyRef.current = null
        if (stuck.current) scheduleBottomCollapse()
      }
    }
    document.addEventListener('input', onSearchInput, true)
    return () => document.removeEventListener('input', onSearchInput, true)
  }, [searching, scheduleBottomCollapse])
  useEffect(() => {
    const windowExpanded = visibleTailCount > INITIAL_VISIBLE_ITEMS || rawRenderFloor < Math.max(0, list.length - INITIAL_VISIBLE_ITEMS)
    if (!active || !windowExpanded) return
    const onSelectionChange = () => {
      if (stuck.current) scheduleBottomCollapse()
    }
    document.addEventListener('selectionchange', onSelectionChange)
    return () => document.removeEventListener('selectionchange', onSelectionChange)
  }, [active, visibleTailCount, rawRenderFloor, list.length, scheduleBottomCollapse])
  useEffect(() => {
    const el = box.current
    if (!el) return
    const g = did.current
    const SOON = 300
    const atEnd = () => el.scrollHeight - el.scrollTop - el.clientHeight < 48
    const follow = () => {
      stuck.current = true
      g.glide = false
      preserveWindowFloor()
      setAway(false)
      scheduleBottomCollapse()
    }
    let noting = 0
    const onScroll = () => {
      clearBottomCollapseTimer()
      if (el.clientHeight <= 0) return
      const now = performance.now()
      const top = el.scrollTop
      const back = top < g.top - 0.5
      const laidOut = el.scrollHeight !== g.h || el.clientHeight !== g.ch
      // (Pressed to the end by the list shrinking: where it was is past
      // where it can be now.)
      const pressed = g.top > el.scrollHeight - el.clientHeight + 0.5
      const ours = Math.abs(top - g.set) < 1
      g.top = top
      g.h = el.scrollHeight
      g.ch = el.clientHeight
      g.pressed = pressed
      if (ours) g.set = -1
      const end = atEnd()
      // (Away from the end while following: not where the list was laid out
      // anew since the last move, that move the layout's, whatever the
      // person did just before.)
      const theirs = !ours && !laidOut
      // (To the end, by the person: a wheel, keys, a finger and the glide of
      // its fling once it is off, the bar; not pressed there.)
      const down = !ours && !pressed && (g.drag || now - g.downAt < SOON || (!g.touch && g.fling < 0 && now - g.touchEndAt < 3000))
      if (!ours) {
        jumpedTo.current = null
        upAfterOlder.current = null
        if (theirs || g.drag || g.touch) {
          pendingGoToRef.current = null
          pendingLandRef.current = null
        }
        if (!g.moving) {
          g.moving = true
          setScrolling(true)
        }
        clearTimeout(g.rest)
        g.rest = window.setTimeout(() => {
          g.moving = false
          setScrolling(false)
          if (g.glide) {
            g.glide = false
            if (stuck.current) scheduleBottomCollapse()
          }
        }, 700)
      }
      if (stuck.current) {
        if (end) g.glide = false
        else if (g.glide && !back) {
          // (on its way to the end, as the button asked)
        } else if (theirs) {
          stuck.current = false
          g.glide = false
          const f = renderFloorNow.current
          if (pinnedFloorKeyRef.current === null && f < listNow.current.length && listNow.current[f]) {
            pinnedFloorKeyRef.current = itemKey(listNow.current[f])
            pinnedFloorIdxRef.current = f
          }
        } else if (!ours) pin()
      } else if (end && down) follow()
      if (stuck.current && el.scrollHeight - el.scrollTop - el.clientHeight < BOTTOM_COLLAPSE_DIST_PX) {
        scheduleBottomCollapse()
      }
      setAway(!stuck.current && !atEnd())
      if (!noting) {
        noting = requestAnimationFrame(() => {
          noting = 0
          note()
          markRead()
        })
      }
    }
    const onWheel = (e: WheelEvent) => {
      if (e.deltaY > 0) g.downAt = performance.now()
    }
    const onTouchStart = (e: TouchEvent) => {
      g.touch = true
      g.fling = 0
      g.touchY = e.touches[0]?.clientY ?? 0
    }
    const onTouchMove = (e: TouchEvent) => {
      const y = e.touches[0]?.clientY ?? g.touchY
      const dy = y - g.touchY
      if (Math.abs(dy) < 4) return
      g.touchY = y
      g.fling = dy
      if (dy < 0) g.downAt = performance.now()
    }
    const onTouchEnd = () => {
      g.touch = false
      g.touchEndAt = performance.now()
      if (!stuck.current && g.fling < 0 && atEnd() && !g.pressed) follow()
    }
    // (The bar: a press on the box itself, past its content's width.)
    const onPointerDown = (e: PointerEvent) => {
      if (e.target === el && e.offsetX >= el.clientWidth) g.drag = true
    }
    const onPointerUp = () => {
      if (!g.drag) return
      g.drag = false
      if (!stuck.current && atEnd() && !g.pressed) follow()
    }
    const onKey = (e: KeyboardEvent) => {
      if (!activeNow.current || e.ctrlKey || e.metaKey || e.altKey || editable(e.target)) return
      const k = e.key
      if (k === 'PageDown' || k === 'ArrowDown' || k === 'End' || (k === ' ' && !e.shiftKey)) g.downAt = performance.now()
    }
    el.addEventListener('scroll', onScroll, { passive: true })
    el.addEventListener('wheel', onWheel, { passive: true })
    el.addEventListener('touchstart', onTouchStart, { passive: true })
    el.addEventListener('touchmove', onTouchMove, { passive: true })
    el.addEventListener('touchend', onTouchEnd, { passive: true })
    el.addEventListener('touchcancel', onTouchEnd, { passive: true })
    el.addEventListener('pointerdown', onPointerDown)
    window.addEventListener('pointerup', onPointerUp)
    window.addEventListener('pointercancel', onPointerUp)
    window.addEventListener('keydown', onKey)
    // (What grows after it is laid out, as the answer card once the screen is read, keeps the end in view too.)
    const grows = new ResizeObserver(() => {
      const pla = pendingLatestAnchorRef.current
      if (
        pla &&
        initialAnchorRef.current === 'latest-answer' &&
        pla.of === ofNow.current.of &&
        pla.gen === ofNow.current.gen &&
        listNow.current.length > 0 &&
        convoNow.current.status === 'ready'
      ) {
        if (applyLatestAnswerAnchor()) {
          pendingLatestAnchorRef.current = null
          note()
          return
        }
      }
      if (stuck.current) pin()
      else setAway(!atEnd())
    })
    if (col.current) grows.observe(col.current)
    grows.observe(el)
    return () => {
      el.removeEventListener('scroll', onScroll)
      el.removeEventListener('wheel', onWheel)
      el.removeEventListener('touchstart', onTouchStart)
      el.removeEventListener('touchmove', onTouchMove)
      el.removeEventListener('touchend', onTouchEnd)
      el.removeEventListener('touchcancel', onTouchEnd)
      el.removeEventListener('pointerdown', onPointerDown)
      window.removeEventListener('pointerup', onPointerUp)
      window.removeEventListener('pointercancel', onPointerUp)
      window.removeEventListener('keydown', onKey)
      grows.disconnect()
      cancelAnimationFrame(noting)
      clearTimeout(g.rest)
      clearBottomCollapseTimer()
    }
  }, [clearBottomCollapseTimer, preserveWindowFloor, scheduleBottomCollapse])

  // The person's own messages, up and down from what is in view (of those
  // read in: past the first, the part before is read in, to go on from).
  // (From the one last gone to, while the person has not scrolled since;
  // else from what is in view: going up while following the end, first to
  // the latest one on the screen; reading higher up, the one above.)
  const jumpedTo = useRef<HTMLElement | null>(null)
  // (Going up past what was read in: the first entry then, of that log; any
  // other doing of the person's meanwhile calls it off.)
  const upAfterOlder = useRef<{ seq: number; of?: string; gen: number } | null>(null)
  // (Brought to the top of the view, by the person's asking: not following the end then.)
  const land = useCallback(
    (to: HTMLElement) => {
      const el = box.current
      if (!el) return
      stuck.current = false
      did.current.glide = false
      setAway(true)
      const f = renderFloorNow.current
      if (f < listNow.current.length && listNow.current[f]) {
        pinnedFloorKeyRef.current = itemKey(listNow.current[f])
        pinnedFloorIdxRef.current = f
      }
      const topOffset = overlayPadRef.current.top > 0 ? overlayPadRef.current.top : 8
      el.scrollTop += to.getBoundingClientRect().top - el.getBoundingClientRect().top - topOffset
      did.current.set = el.scrollTop
      jumpedTo.current = to
      note()
    },
    [note],
  )
  const jump = useCallback((dir: 1 | -1) => {
    upAfterOlder.current = null
    pendingGoToRef.current = null
    pendingLandRef.current = null
    const el = box.current
    const c = col.current
    if (!el || !c) return
    const kids = [...c.children].filter((k) => !k.hasAttribute('data-aside'))
    const top = el.getBoundingClientRect().top
    const floor = renderFloorNow.current
    const mine = listNow.current.flatMap((it, i) => {
      const node = kids[i] as HTMLElement | undefined
      return i >= floor && it.kind === 'user' && !it.e.mid && node && !node.classList.contains('convo-held') ? [node] : []
    })
    const at = (k: HTMLElement) => k.getBoundingClientRect().top - top
    const from = jumpedTo.current && jumpedTo.current.isConnected ? mine.indexOf(jumpedTo.current) : -1
    let to: HTMLElement | undefined
    if (from >= 0) to = mine[from + dir]
    // (Following the end: the latest one on the screen; reading higher up: the one above.)
    else if (dir < 0) to = mine.filter((k) => (stuck.current ? at(k) < el.clientHeight - 24 && Math.abs(at(k) - 8) > 4 : at(k) < 4)).pop()
    else to = mine.find((k) => at(k) > 12)
    if (!to) {
      if (dir < 0 && floor > 0) {
        let prevUserIdx = -1
        for (let idx = floor - 1; idx >= 0; idx--) {
          const it = listNow.current[idx]
          if (it.kind === 'user' && !it.e.mid) {
            prevUserIdx = idx
            break
          }
        }
        if (prevUserIdx >= 0) {
          const targetKey = itemKey(listNow.current[prevUserIdx])
          const n = ++going.current
          pendingGoToRef.current = null
          const nextTail = visibleTailCountForIndex(listNow.current.length, prevUserIdx, visibleTailCountNow.current)
          visibleTailCountNow.current = nextTail
          const nextFloor = Math.max(0, listNow.current.length - nextTail)
          if (listNow.current[nextFloor]) {
            pinnedFloorKeyRef.current = itemKey(listNow.current[nextFloor])
            pinnedFloorIdxRef.current = nextFloor
          }
          pendingLandRef.current = { n, of: convoNow.current.of, gen: convoNow.current.gen, key: targetKey }
          setVisibleTailCount((cur) => visibleTailCountForIndex(listNow.current.length, prevUserIdx, cur))
          setGoToTick((x) => x + 1)
          return
        }
      }
      const cv = convoNow.current
      if (dir < 0 && cv.older && !cv.olderCut && !cv.loadingOlder && !olderPausedNow.current) {
        upAfterOlder.current = { seq: cv.entries[0]?.seq ?? 0, of: cv.of, gen: cv.gen }
        cv.loadOlder()
      }
      return
    }
    land(to)
  }, [land])
  // (One of the rail's turns: gone to as jump goes to one.)
  const goTurn = useCallback(
    (key: string) => {
      upAfterOlder.current = null
      pendingGoToRef.current = null
      pendingLandRef.current = null
      const idx = listNow.current.findIndex((it) => itemKey(it) === key)
      if (idx < 0) return
      const floorAfterClose = Math.max(0, listNow.current.length - visibleTailCountNow.current)
      const c = col.current
      const kids = c ? [...c.children].filter((k) => !k.hasAttribute('data-aside')) : []
      const existing = kids[idx] as HTMLElement | undefined
      if (idx < renderFloorNow.current || idx < floorAfterClose || !existing || existing.classList.contains('convo-held')) {
        const n = ++going.current
        pendingGoToRef.current = null
        const nextTail = visibleTailCountForIndex(listNow.current.length, idx, visibleTailCountNow.current)
        visibleTailCountNow.current = nextTail
        const nextFloor = Math.max(0, listNow.current.length - nextTail)
        if (listNow.current[nextFloor]) {
          pinnedFloorKeyRef.current = itemKey(listNow.current[nextFloor])
          pinnedFloorIdxRef.current = nextFloor
        }
        pendingLandRef.current = { n, of: convoNow.current.of, gen: convoNow.current.gen, key }
        setVisibleTailCount((cur) => visibleTailCountForIndex(listNow.current.length, idx, cur))
        setGoToTick((x) => x + 1)
        return
      }
      land(existing)
    },
    [land],
  )
  // While an anchored overlay panel (Search / My messages) is open, reserve matching
  // scroll padding on .convo-scroll so jumping to the very first (or last, on phone
  // bottom sheets) message can still place the target outside the overlay's coverage.
  const overlayPadRef = useRef({ top: 0, bottom: 0 })
  const measureOverlayPad = useCallback((el: HTMLElement): { top: number; bottom: number } => {
    const overlay = el.closest('.convo-body')?.querySelector<HTMLElement>('.convo-overlay-panel')
    if (!overlay) return { top: 0, bottom: 0 }
    const elRect = el.getBoundingClientRect()
    const ovRect = overlay.getBoundingClientRect()
    if (ovRect.height <= 0 || elRect.height <= 0) return { top: 0, bottom: 0 }
    // Determine placement explicitly from the panel's declared mode (phone
    // bottom sheet vs desktop/tablet top overlay) rather than comparing ovRect.top
    // against the scroll viewport midpoint — a tall bottom sheet can rise above
    // the midpoint while still anchored to the bottom.
    const placement = overlay.dataset.placement
    const isBottom = placement ? placement === 'bottom' : getComputedStyle(overlay).position === 'fixed'
    if (!isBottom) {
      const cleared = Math.round(ovRect.bottom - elRect.top) + 12
      const maxClear = Math.max(8, Math.round(elRect.height - 32))
      return { top: Math.max(0, Math.min(cleared, maxClear)), bottom: 0 }
    }
    const bottomCleared = Math.round(elRect.bottom - ovRect.top) + 12
    const maxBottom = Math.max(0, Math.round(elRect.height - 32))
    return { top: 0, bottom: Math.max(0, Math.min(bottomCleared, maxBottom)) }
  }, [])
  const syncOverlayPad = useCallback((nextTop: number, nextBottom: number) => {
    const el = box.current
    if (!el) return
    const prev = overlayPadRef.current
    if (prev.top === nextTop && prev.bottom === nextBottom) return
    // Record scroll geometry BEFORE mutating padding so shrinking paddingTop
    // near the bottom cannot be clamped by the browser before we subtract
    // deltaTop (which would otherwise double-subtract and jump upward).
    const prevScrollTop = el.scrollTop
    const prevScrollHeight = el.scrollHeight
    const wasAtBottom = stuck.current || (prevScrollHeight > el.clientHeight && prevScrollTop >= prevScrollHeight - el.clientHeight - 1 && prev.top === 0 && nextTop > 0)
    const deltaTop = nextTop - prev.top
    overlayPadRef.current = { top: nextTop, bottom: nextBottom }
    el.style.paddingTop = nextTop > 0 ? `${nextTop}px` : ''
    el.style.paddingBottom = nextBottom > 0 ? `${nextBottom}px` : ''
    const maxScroll = Math.max(0, el.scrollHeight - el.clientHeight)
    if (deltaTop !== 0) {
      if (stuck.current || wasAtBottom) {
        el.scrollTop = maxScroll
      } else {
        el.scrollTop = Math.min(maxScroll, Math.max(0, prevScrollTop + deltaTop))
      }
      did.current.set = el.scrollTop
    } else if (nextBottom !== prev.bottom && stuck.current) {
      el.scrollTop = maxScroll
      did.current.set = el.scrollTop
    }
  }, [])
  const overlayPanelOpen = Boolean(active && (searching || (turnsShown && convo.of)))
  useLayoutEffect(() => {
    const el = box.current
    if (!el) return
    if (!overlayPanelOpen) {
      syncOverlayPad(0, 0)
      return
    }
    const bodyEl = el.closest('.convo-body')
    const update = () => {
      const next = measureOverlayPad(el)
      syncOverlayPad(next.top, next.bottom)
    }
    const ro = typeof ResizeObserver !== 'undefined' ? new ResizeObserver(update) : null
    if (ro) ro.observe(el)
    let observedOverlay: HTMLElement | null = null
    const attachOverlay = () => {
      const nextOv = bodyEl?.querySelector<HTMLElement>('.convo-overlay-panel') ?? null
      if (nextOv !== observedOverlay) {
        if (observedOverlay && ro) ro.unobserve(observedOverlay)
        observedOverlay = nextOv
        if (observedOverlay && ro) ro.observe(observedOverlay)
      }
      update()
    }
    attachOverlay()
    const mo =
      typeof MutationObserver !== 'undefined' && bodyEl
        ? new MutationObserver(() => {
            if ((bodyEl.querySelector<HTMLElement>('.convo-overlay-panel') ?? null) !== observedOverlay) {
              attachOverlay()
            }
          })
        : null
    if (mo && bodyEl) mo.observe(bodyEl, { childList: true, subtree: true })
    window.addEventListener('resize', update)
    return () => {
      mo?.disconnect()
      ro?.disconnect()
      window.removeEventListener('resize', update)
      syncOverlayPad(0, 0)
    }
  }, [overlayPanelOpen, measureOverlayPad, syncOverlayPad])
  // An item gone to from a search: opened where it is a run of steps (and
  // the tool card the hit is in, a summary's text), then, once laid out,
  // brought to the top of the view as jump brings one; false (or gone
  // told, by then), it is not among those read in. A later one, another log
  // in front meanwhile: this one called off.
  const placeGoToTarget = useCallback(
    (to: HTMLElement) => {
      const el = box.current
      if (!el) return
      stuck.current = false
      did.current.glide = false
      setAway(true)
      const f = renderFloorNow.current
      if (f < listNow.current.length && listNow.current[f]) {
        pinnedFloorKeyRef.current = itemKey(listNow.current[f])
        pinnedFloorIdxRef.current = f
      }
      const pad = measureOverlayPad(el)
      syncOverlayPad(pad.top, pad.bottom)
      const elRect = el.getBoundingClientRect()
      const topOffset = pad.top > 0 ? pad.top : 8
      el.scrollTop += to.getBoundingClientRect().top - elRect.top - topOffset
      did.current.set = el.scrollTop
      jumpedTo.current = null
      note()
      col.current?.querySelectorAll('.convo-found').forEach((x) => x.classList.remove('convo-found'))
      void to.offsetWidth
      to.classList.add('convo-found')
    },
    [measureOverlayPad, syncOverlayPad, note],
  )
  const goTo = useCallback(
    (hit: { key: string; field: string; tool?: string; stepKey?: string }, gone: () => void): boolean => {
      const n = ++going.current
      clearBottomCollapseTimer()
      pendingLandRef.current = null
      const { of, gen } = convoNow.current
      let i = listNow.current.findIndex((it) => itemKey(it) === hit.key)
      if (i < 0) return false
      let key = hit.key
      let field = hit.field
      // (A summary told on its compaction's line: that line, opened; one in a folded turn: the turn opened.)
      const { compactSum: cs, folds: fs } = heldNow.current
      if (cs.taken.has(listNow.current[i]) && i > 0) {
        i -= 1
        key = itemKey(listNow.current[i])
        field = 'summary'
      }
      if (searchingNow.current) {
        activeSearchHitKeyRef.current = key
      }
      const targetItem = listNow.current[i]
      const fk = fs.of.get(targetItem)
      const sumEntry = field === 'summary' ? (targetItem.kind === 'summary' ? targetItem.e : cs.sum.get(targetItem)) : undefined
      const sumKey = sumEntry ? summaryUnfoldKey(sumEntry) : undefined
      if (fk || sumKey) {
        setUnfolded((u) => ({
          ...u,
          ...(fk ? { [fk]: true } : null),
          ...(sumKey ? { [sumKey]: true } : null),
        }))
      }
      // Unconditionally size visibleTailCount for the post-close window
      // (searchOpen: false) so closing the search panel immediately after goTo
      // never re-collapses the target into a zero-height .convo-held placeholder.
      const floorAfterClose = Math.max(0, listNow.current.length - visibleTailCountNow.current)
      const willBeWindowed = i < floorAfterClose || i < renderFloorNow.current
      if (willBeWindowed) {
        const nextTail = visibleTailCountForIndex(listNow.current.length, i, visibleTailCountNow.current)
        visibleTailCountNow.current = nextTail
        const nextFloor = Math.max(0, listNow.current.length - nextTail)
        if (listNow.current[nextFloor]) {
          pinnedFloorKeyRef.current = itemKey(listNow.current[nextFloor])
          pinnedFloorIdxRef.current = nextFloor
        }
        setVisibleTailCount((cur) => visibleTailCountForIndex(listNow.current.length, i, cur))
      }
      if (listNow.current[i].kind === 'work') toggle(key, true)
      const hitKey = hit.stepKey || (hit.tool ? `tool:${hit.tool}` : '')
      if (hitKey) {
        const sk = toolShownStorageKey(convoScopeNow.current, hitKey, !!hit.tool)
        if (sk) keepShown(sk, { open: true, full: field === 'output' ? true : (toolShown.get(sk)?.full ?? false) })
      }
      const needsExpand = Boolean(fk || listNow.current[i].kind === 'work' || hit.stepKey || hit.tool || field === 'output' || field === 'summary')
      pendingGoToRef.current = {
        n,
        of,
        gen,
        key,
        idx: i,
        field,
        tool: hit.tool,
        stepKey: hit.stepKey,
        needsExpand,
        expandPasses: 0,
        gone,
      }
      setGoToTick((x) => x + 1)
      return true
    },
    [toggle, clearBottomCollapseTimer],
  )
  useLayoutEffect(() => {
    const pl = pendingLandRef.current
    if (pl) {
      if (pl.n !== going.current || convo.of !== pl.of || convo.gen !== pl.gen) {
        pendingLandRef.current = null
      } else {
        const idx = list.findIndex((it) => itemKey(it) === pl.key)
        if (idx < 0) {
          pendingLandRef.current = null
        } else if (idx < renderFloor) {
          const nextTail = visibleTailCountForIndex(list.length, idx, visibleTailCountNow.current)
          visibleTailCountNow.current = nextTail
          setVisibleTailCount((cur) => visibleTailCountForIndex(list.length, idx, cur))
        } else {
          const c = col.current
          const kids = c ? [...c.children].filter((k) => !k.hasAttribute('data-aside')) : []
          const to = kids[idx] as HTMLElement | undefined
          if (to && !to.classList.contains('convo-held')) {
            pendingLandRef.current = null
            land(to)
          } else if (to && to.hasAttribute('data-window-held')) {
            const nextTail = visibleTailCountForIndex(list.length, idx, visibleTailCountNow.current)
            visibleTailCountNow.current = nextTail
            setVisibleTailCount((cur) => visibleTailCountForIndex(list.length, idx, cur))
          } else {
            pendingLandRef.current = null
          }
        }
      }
    }
    const p = pendingGoToRef.current
    if (!p) return
    if (p.n !== going.current || convo.of !== p.of || convo.gen !== p.gen) {
      pendingGoToRef.current = null
      return
    }
    const curIdx = list.findIndex((it) => itemKey(it) === p.key)
    if (curIdx < 0) {
      pendingGoToRef.current = null
      p.gone()
      return
    }
    if (curIdx < renderFloor) {
      const nextTail = visibleTailCountForIndex(list.length, curIdx, visibleTailCountNow.current)
      visibleTailCountNow.current = nextTail
      setVisibleTailCount((cur) => visibleTailCountForIndex(list.length, curIdx, cur))
      return
    }
    const c = col.current
    if (!c) return
    const kids = [...c.children].filter((k) => !k.hasAttribute('data-aside'))
    const to = kids[curIdx] as HTMLElement | undefined
    if (!to) {
      pendingGoToRef.current = null
      return
    }
    if (to.classList.contains('convo-held')) {
      if (to.hasAttribute('data-window-held')) {
        const nextTail = visibleTailCountForIndex(list.length, curIdx, visibleTailCountNow.current)
        visibleTailCountNow.current = nextTail
        setVisibleTailCount((cur) => visibleTailCountForIndex(list.length, curIdx, cur))
        return
      }
      pendingGoToRef.current = null
      if (shouldSuppressInlineLiveWork(list[curIdx], showRunbar)) {
        stuck.current = true
        did.current.glide = false
        pinnedFloorKeyRef.current = null
        pinnedFloorIdxRef.current = -1
        setAway(false)
        pin()
      }
      return
    }
    const cardIn = (root: HTMLElement) =>
      (p.stepKey ? root.querySelector<HTMLElement>(`[data-step-key="${CSS.escape(p.stepKey)}"]`) : null) ??
      (p.tool ? root.querySelector<HTMLElement>(`[data-tool="${CSS.escape(p.tool)}"]`) : null)
    if (p.needsExpand && p.expandPasses < 3) {
      let toggledSub = false
      const stepBtn = cardIn(to)?.querySelector<HTMLElement>(':scope > .convo-step-head[aria-expanded="false"]')
      if (stepBtn) {
        stepBtn.click()
        toggledSub = true
      }
      if (p.field === 'output') {
        const shBtn = to.querySelector<HTMLElement>('.convo-shell-card-toggle[aria-expanded="false"]')
        if (shBtn) {
          shBtn.click()
          toggledSub = true
        }
        const expandOutBtn = (cardIn(to) ?? to).querySelector<HTMLElement>('[data-tool-expand-all]')
        if (expandOutBtn) {
          expandOutBtn.click()
          toggledSub = true
        }
      }
      if (p.field === 'tool') {
        const expandDetailBtn = (cardIn(to) ?? to).querySelector<HTMLElement>('[data-tool-detail-expand-all]')
        if (expandDetailBtn) {
          expandDetailBtn.click()
          toggledSub = true
        }
      }
      if (p.field === 'summary') {
        if (to instanceof HTMLDetailsElement && !to.open) {
          to.open = true
          to.dispatchEvent(new Event('toggle'))
          toggledSub = true
        }
        to.querySelectorAll('details:not([open])').forEach((d) => {
          d.setAttribute('open', '')
          d.dispatchEvent(new Event('toggle'))
          toggledSub = true
        })
      }
      if (toggledSub) {
        p.expandPasses += 1
        const targetN = p.n
        requestAnimationFrame(() => {
          if (pendingGoToRef.current?.n === targetN) setGoToTick((x) => x + 1)
        })
        return
      }
    }
    pendingGoToRef.current = null
    placeGoToTarget(cardIn(to) ?? to)
  }, [goToTick, list, renderFloor, opened, allOpen, unfolded, searching, showRunbar, convo.of, convo.gen, land, placeGoToTarget, pin])
  // (The part before read in, with something in it: on up, once.)
  useEffect(() => {
    const was = upAfterOlder.current
    if (was === null) return
    // (Another log in front meanwhile: called off, whatever is still read in.)
    if (was.of !== convo.of || was.gen !== convo.gen) {
      upAfterOlder.current = null
      return
    }
    if (convo.loadingOlder) return
    upAfterOlder.current = null
    if (firstSeq < was.seq) jump(-1)
  }, [convo.loadingOlder, firstSeq, jump, convo.of, convo.gen])
  useEffect(() => {
    if (!kActive) return
    const onKey = (e: KeyboardEvent) => {
      const dir = jumpKey(e)
      if (!dir || editable(e.target) || underDialog(e) || subsNow.current) return
      e.preventDefault()
      jump(dir)
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [kActive, jump])
  // ⌘K on a Mac where the agents are listed: their search. Elsewhere "/",
  // not while typing (the browsers there keep Ctrl+K for their own search).
  useEffect(() => {
    if (!active || !side) return
    const onKey = (e: KeyboardEvent) => {
      if (pickKey(e, mac)) return // (its own, below)
      if (composing(e) || underDialog(e) || e.altKey) return
      // (Shift as some layouts need it for "/", as the German's.)
      // (⌘K on the workbench: the command palette's — "/" for this, as elsewhere.)
      const asked = mac && !wbWideNow.current ? e.key.toLowerCase() === 'k' && e.metaKey && !e.ctrlKey && !e.shiftKey : e.key === '/' && !e.ctrlKey && !e.metaKey && !editable(e.target)
      if (!asked) return
      e.preventDefault()
      if (sideShownNow.current) {
        if (externalSide) window.dispatchEvent(new Event(SIDE_SEARCH_EVENT))
        else setSearchAsked((n) => n + 1)
      } else setPickerState({ search: true })
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [active, side, externalSide])
  // ⌘P / Ctrl+P: from anywhere, the composer too; pressed again, the list it opened closed. Caught first, as ⌥↑↓
  // is: a terminal focused here would have sent it as its byte before the page saw it. (Off a Mac, in a terminal
  // it is the shell's previous line: the terminal's, as the setting says.) Print never opens from this page: over
  // another dialog — settings, the palette — it does nothing else. (Review of 11-23.)
  useEffect(() => {
    if (!active || !side) return
    const onKey = (e: KeyboardEvent) => {
      if (!pickKey(e, mac) || e.defaultPrevented) return
      if (!mac && terminalHasKeys(e, prefsKeysFirst.current)) return
      e.preventDefault()
      e.stopPropagation()
      if (!e.repeat && !mac) takenFromTerminal(e, 'Ctrl+P', (m) => toast(m), (key) => t('keys.taken', { key }))
      const others = [...document.querySelectorAll('[aria-modal="true"]')].some((d) => isShown(d) && !d.classList.contains('convo-picker')) || (!pickingNow.current && document.documentElement.classList.contains('modal-open'))
      if (others) return
      if (pickingNow.current) setPickerState(null)
      else if (sideShownNow.current) {
        if (externalSide) window.dispatchEvent(new Event(SIDE_SEARCH_EVENT))
        else setSearchAsked((n) => n + 1)
      } else setPickerState({ search: true })
    }
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  }, [active, side, externalSide])
  // The agents' page's ⌘T (a new tab): the quick switcher opened, its pick to open in one. Closed without a
  // pick, the ask goes with it.
  useEffect(() => {
    if (!active || !side) return
    const on = (e: Event) => {
      const detail = e instanceof CustomEvent ? (e.detail as OpenPickerDetail | undefined) : undefined
      setPickerState({ search: true, groupId: detail?.groupId, anchorEl: detail?.anchorEl ?? null })
    } // (the dialog, even with the list beside open: its pick is the new tab's)
    window.addEventListener(OPEN_PICKER, on)
    return () => window.removeEventListener(OPEN_PICKER, on)
  }, [active, side])
  useEffect(() => {
    if (!picking) dropPickInTab()
  }, [picking])
  // ⌘B (Ctrl+B elsewhere): the list beside folded or opened, as its button
  // does; where it fits beside. Typing too, not in a terminal (tmux's prefix).
  // (Folded with the focus in it: the focus to its button, not lost.)
  useEffect(() => {
    if (!active || !side) return
    const onKey = (e: KeyboardEvent) => {
      if (!sideKey(e, mac) || underDialog(e) || !wideNow.current) return
      if (e.target instanceof Element && e.target.closest('.xterm')) return
      e.preventDefault()
      const inSide = !!(sideEl.current?.contains(document.activeElement) || (externalSide && document.activeElement?.closest('.convo-side')))
      setFoldedState((f) => {
        local.set(SIDE_KEY, f ? '1' : '0')
        window.dispatchEvent(new Event(SIDE_CHANGE_EVENT))
        return !f
      })
      if (inSide) requestAnimationFrame(() => root.current?.querySelector<HTMLElement>('.convo-side-btn')?.focus())
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [active, side, externalSide])
  // "?" where nothing is typed in: what keys there are (also in ⋮). (⌘F and
  // Ctrl+F are the browser's find; this one's search is in ⋮.)
  // (Opened from ⋮: the focus goes back to ⋮ after, the menu being gone.)
  const [keysShown, setKeysShown] = useState<'' | 'key' | 'menu' | 'side'>('')
  // The session card: shut, over the thread under its button, or a sheet from the bottom (narrow, or from the menu).
  const [card, setCard] = useState<'' | 'pop' | 'sheet'>('')
  // Phone bottom sheet for the header's background tasks badge (tablet/desktop reuses Dock Info).
  const [bgSheet, setBgSheet] = useState(false)
  const [gitChanges, setGitChanges] = useState<{ against: ChangesAgainst; base?: string } | null>(null) // (the Changes view, from the card)
  // A side question (Claude Code's /btw): of a Claude Code bound at a session
  // whose log there is to copy — not of one begun anew, with none yet.
  // (Open: of which agent — its pane, process and session. Another bound
  // meanwhile, or none, closes it: a question written for one is not sent
  // to another.)
  const [btwShown, setBtwShown] = useState('')
  const sideBind = convo.of && convo.status === 'ready' && convo.bind?.agent === 'claude' && /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(convo.bind.session) && !/^0{8}-/.test(convo.bind.session) ? convo.bind : undefined
  const sideIdent = sideBind ? [convo.of, sideBind.pane, sideBind.pid, sideBind.start, sideBind.session].join(' ') : ''
  if (btwShown && btwShown !== sideIdent) setBtwShown('')
  const lastSideRunsSeqRef = useRef(0)
  useEffect(() => {
    if (!openRunsRequest || openRunsRequest.seq <= lastSideRunsSeqRef.current) return
    if (openRunsRequest.kind !== 'side') return
    lastSideRunsSeqRef.current = openRunsRequest.seq
    if (!sideBind) {
      const runningCount = convo.running?.length ?? 0
      setOpenStrip((cur) => (cur === 'running' || cur === 'tasks' ? null : runningCount > 0 ? 'running' : 'tasks'))
    }
  }, [openRunsRequest, sideBind, convo.running?.length])
  // The dock (dock.tsx): on a screen 760 wide or more; open, its tab and
  // width the person's. Beside the thread where the thread keeps DOCK_THREAD
  // of its own beside the list, else over it, from the right.
  const [dockable, setDockable] = useState(() => window.matchMedia('(min-width: 760px)').matches)
  useEffect(() => {
    const mq = window.matchMedia('(min-width: 760px)')
    const on = () => setDockable(mq.matches)
    on() // (shown again from a tab behind: the width may have changed meanwhile)
    mq.addEventListener('change', on)
    return () => mq.removeEventListener('change', on)
  }, [])
  const [dockOpen, setDockOpenState] = useState(() => dockKept().open)
  const [dockUploads, setDockUploads] = useState(0)
  const [confirmCloseDock, setConfirmCloseDock] = useState(false)
  const [dockTab, setDockTabState] = useState<DockTab>(() => dockKept().tab)
  const [dockW, setDockWState] = useState(() => dockKept().width)
  const [dockStart, setDockStart] = useState<{ against: ThreeScopeAgainst; base?: string; turnKey?: string; focusPath?: string; n: number } | undefined>()
  const dockTurnEdits = useMemo(() => extractAllTurnEdits(list, dockStart?.turnKey), [list, dockStart?.turnKey])
  // (Over the whole of the thread's column, for a screen wider than the dock: kept, as the dock's being open is — for
  // every agent, and when it is shut and opened again; only its own button, or Esc, takes it back. Doc item 39, 11-24.)
  // (Read as each agent comes in, not said live to the other conversation of a split: expanded there, the
  // one beside it — its width the split's whole — went over it, its own button under it. Review of 11-24.)
  const [dockBig, setDockBigState] = useState(() => dockKept().big)
  const setDockBig = (v: boolean) => {
    setDockBigState(v)
    keepDock({ big: v })
  }
  const dockBtn = useRef<HTMLButtonElement>(null)
  useEffect(() => {
    if (!dockOpen || dockUploads === 0) setConfirmCloseDock(false)
  }, [dockOpen, dockUploads])
  const closeDockNow = () => {
    setConfirmCloseDock(false)
    setDockOpen(false)
    requestAnimationFrame(() => dockBtn.current?.focus())
  }
  const requestCloseDock = () => {
    if (shouldConfirmDockClose(dockUploads)) setConfirmCloseDock(true)
    else closeDockNow()
  }
  // (Another agent in the pane — its process or session: the card's last tap,
  // its base the last one's repository's, is not this one's — review, 11-15.)
  const bindIdent = convo.bind ? [convo.bind.pid, convo.bind.start, convo.bind.session].join(' ') : ''
  const currentTermKey = convo.of ? convo.of + ' ' + bindIdent : null
  const termKeep = resolveTermViewKeep({
    keptKey: keptTermKey,
    currentKey: currentTermKey,
    canTermView,
    termShown,
    peerNeedsPane: !!inlinePanel,
  })
  useLayoutEffect(() => {
    if (termKeep.keptKey !== keptTermKey) setKeptTermKey(termKeep.keptKey)
  }, [termKeep.keptKey, keptTermKey])
  const termSid = convo.of ? convo.of.split(' ')[0] : ''
  const termPane = dockTerminal?.can ? String(dockTerminal.press().pane ?? '') : '' // (press() reads convo.bind: only once there is one)
  useEffect(() => {
    if (!termKeep.mounted || termKeep.visible || !termSid || !termPane) return
    return onPaneTerminalClaim(termSid, termPane, () => setKeptTermKey(null))
  }, [termKeep.mounted, termKeep.visible, termSid, termPane])
  // Unmount hidden embedded terminal after 5s in Chat Mode so it does not keep
  // consuming PTY streams or holding a WebGL context; toggling back reconnects.
  useEffect(() => {
    if (!termKeep.mounted || termKeep.visible) return
    const timer = window.setTimeout(() => setKeptTermKey(null), 5000)
    return () => window.clearTimeout(timer)
  }, [termKeep.mounted, termKeep.visible])
  // (The Files tab asked for a file or a folder: by the page's file acts, while there is a dock.)
  const [filesAsk, setFilesAsk] = useState<FilesAsk | undefined>()
  useEffectOnChange(() => {
    setDockStart(undefined)
    setFilesAsk(undefined)
    setDockBigState(dockKept().big)
  }, [convo.of, bindIdent])
  const dockHere = dockable && !!convo.of && convo.status === 'ready'
  const toFiles = useRef<(a: Omit<FilesAsk, 'n'>) => void>(() => {})
  toFiles.current = (a) => {
    // (A turn's panel in the slot: shut for it, as for the card's counts.)
    setChanges(null)
    setSubs(null)
    setBgCmd(null)
    setFilesAsk({ ...a, n: ++dockTaps })
    setDockTab('files')
    setDockOpen(true)
  }
  useEffect(() => {
    if (!dockSink || !dockHere) return
    dockSink.set({
      file: (path, lines, opts) => toFiles.current({ kind: 'file', path, lines, group: opts?.group }),
      files: (path, dir) => toFiles.current({ kind: dir ? 'open' : 'reveal', path }),
    })
    return () => dockSink.set(null)
  }, [dockSink, dockHere])
  const setDockOpen = (v: boolean) => {
    setDockOpenState(v)
    keepDock({ open: v })
  }
  const setDockTab = (v: DockTab) => {
    setDockTabState(v)
    keepDock({ tab: v })
  }
  const setDockW = (v: number) => {
    setDockWState(v)
    keepDock({ width: v })
  }
  dockOpenTurnRef.current = (key: string, path?: string) => {
    if (!dockHere) return false
    setDockStart({ against: 'turn', turnKey: key, focusPath: path, n: ++dockTaps })
    setDockTab('changes')
    setDockOpen(true)
    return true
  }
  useEffectOnChange(() => {
    setGitChanges(null)
    setBgSheet(false)
    setWbSheetOpen(false)
  }, [convo.of]) // (another agent's: not this one's changes)
  const cardBtn = useRef<HTMLButtonElement>(null)
  const wbSheetBtn = useRef<HTMLButtonElement>(null)
  const [wbSheetOpen, setWbSheetOpen] = useState(false)
  const [wbGitCount, setWbGitCount] = useState<{ of: string; count: number } | null>(null)
  if (card && !active) setCard('') // (behind a terminal tab: shut)
  if (wbSheetOpen && (!active || !isMobileWb || dockable)) setWbSheetOpen(false)
  useEffect(() => {
    if (active && selfKey) recordRecentConvoVisit(selfKey)
  }, [active, selfKey])
  const bgSheetOpen = shouldKeepBgSheetOpen({
    open: bgSheet,
    active,
    dockable,
    liveCount: bgSummary.live.length,
    endedCount: bgSummary.ended.length,
    overflowCount: bgOverflowCount,
  })
  if (bgSheet && !bgSheetOpen) setBgSheet(false)
  // (Over the thread under its button where the button is shown; else — narrow, the button hidden — a sheet.
  // Made narrow while open over the thread: a sheet then, not a card off the screen.)
  const cardMode = () => (cardBtn.current && cardBtn.current.getBoundingClientRect().width > 0 ? 'pop' : 'sheet')
  useEffect(() => {
    if (card !== 'pop') return
    const onResize = () => cardMode() === 'sheet' && setCard('sheet')
    window.addEventListener('resize', onResize)
    return () => window.removeEventListener('resize', onResize)
  }, [card])
  useEffect(() => {
    if (!kActive) return
    const onKey = (e: KeyboardEvent) => {
      // (Nor over a menu that is open: it would open under it.)
      if (!helpKey(e) || editable(e.target) || underDialog(e) || modalShown('[role="menu"]')) return
      e.preventDefault()
      setKeysShown('key')
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [kActive])
  const [effectiveRunsReq, setEffectiveRunsReq] = useState<{ seq: number; kind: 'ctx' | 'model' | 'effort' | 'mode' | 'side' } | null>(null)
  const runsSeqRef = useRef(0)
  const lastPropRunsSeqRef = useRef(0)
  useEffect(() => {
    if (!openRunsRequest || openRunsRequest.seq <= lastPropRunsSeqRef.current) return
    lastPropRunsSeqRef.current = openRunsRequest.seq
    setEffectiveRunsReq({ seq: ++runsSeqRef.current, kind: openRunsRequest.kind })
  }, [openRunsRequest])
  const triggerRuns = useCallback((kind: 'ctx' | 'model' | 'effort' | 'mode' | 'side') => {
    setEffectiveRunsReq({ seq: ++runsSeqRef.current, kind })
  }, [])

  // What was sent, not in the log yet (also before a new conversation's log is written).
  const unqueuedStuckCount = pending.filter((q) => q.unqueued && q.state === 'stuck').length
  const isReconnecting = Boolean(hostReconnect)
  const isAgentExited = Boolean(agent?.exited)
  const isAgentWorkingNow = Boolean((working || agent?.status === 'working') && !isAgentExited && !isReconnecting)
  const latestSeq = convo.entries.length > 0 ? convo.entries[convo.entries.length - 1].seq : 0
  const pendingList = pending.map((p) => {
    const went = wentOf(p)
    const supersededByLog = p.after !== undefined && latestSeq > p.after
    const isHideableRemote = Boolean(p.queued || p.state === 'stuck')
    const canDismiss =
      p.state !== 'sending' &&
      Boolean(went || supersededByLog || p.state === 'stuck' || p.unknownResult || p.queued || isReconnecting || isAgentExited)
    const statusKey: I18nKey = p.unknownResult
      ? 'corrald.unknownResultLabel'
      : p.opened
        ? 'convo.sentOnly'
        : p.state === 'sending'
          ? 'convo.sending'
          : went
            ? 'convo.wentSub'
            : p.state === 'stuck'
              ? 'convo.stuck'
              : isReconnecting
                ? 'convo.pending.reconnecting'
                : isAgentExited
                  ? 'convo.pending.exited'
                  : isAgentWorkingNow && (p.queued || p.queuedAfterTurn)
                    ? 'convo.pending.queuedBusy'
                    : isAgentWorkingNow && p.steeringTurn
                      ? 'convo.pending.steeringBusy'
                      : 'convo.sent'
    const meta = (
      <div className="convo-meta">
        <span role="status">{t(statusKey)}</span>
        {canDismiss && (
          <button
            type="button"
            className="link-btn"
            title={isHideableRemote ? t('convo.pending.hideHint') : undefined}
            onClick={() => onDismiss(p.id)}
          >
            {t(p.unknownResult ? 'convo.pending.confirmHide' : 'convo.pending.hide')}
          </button>
        )}
      </div>
    )
    const note = (
      <SentNote
        p={p}
        working={isAgentWorkingNow}
        reconnecting={isReconnecting}
        exited={isAgentExited}
        unqueuedCount={p.unqueued && p.state === 'stuck' ? unqueuedStuckCount : undefined}
        onEnter={onEnter && (!canEnter || canEnter(p)) ? () => onEnter(p.id) : undefined}
        onWithdrawDraft={onWithdrawDraft && (() => onWithdrawDraft(p.id))}
        onResend={onResend && (() => onResend(p.id))}
        onShowTerminal={onLook ?? onShowTerminal}
      />
    )
    const bangCmd = isClaude ? parsePendingBangCommand(p.shown ?? p.text) : null
    if (bangCmd !== null) {
      return (
        <ShellCommandCard
          key={p.id}
          cmd={bangCmd}
          running
          pending
          sending={p.state === 'sending'}
          onCopy={copy}
          meta={meta}
          after={note}
        />
      )
    }
    return <PendingUserBubble key={p.id} p={p} meta={meta} note={note} />
  })
  const stateProgram = convo.bind?.agent || agent?.program || tabProgram || selfRow?.program || undefined
  const isReadOnlyConvo = Boolean(readOnly || isPi(stateProgram))
  const switchToTerminal = canTermView && !splitShown ? () => showTermView(true) : onShowTerminal
  const effectiveSwitchToTerminal = isAcpConvo ? () => acpMode?.onConvert?.(true) : switchToTerminal
  const terminalAction =
    isAcpConvo && (!acpMode?.onConvert || !acpMode.canConvert)
      ? undefined
      : {
          label: t(isAcpConvo ? 'convo.acp.convertToTerminal' : 'convo.switchToTerminal'),
          onClick: effectiveSwitchToTerminal,
        }
  const acpLiveNode =
    convo.acpLive && (convo.acpLive.phase === 'streaming' || convo.acpLive.phase === 'draining') ? (
      <AcpLivePreview live={convo.acpLive} />
    ) : null
  const atRest = !!forkWhole
  const lastForkUserSeq = useMemo(() => {
    if (!onForkAt) return -1
    for (let i = convo.entries.length - 1; i >= 0; i--) {
      const x = convo.entries[i]
      if (x.role === 'user' && !x.mid && !x.gone && x.id) return x.seq
    }
    return -1
  }, [onForkAt, convo.entries])
  let body: ReactNode
  if (showStartingEmpty)
    body = (
      <ConvoEmptyState
        icon={<AgentIcon program={stateProgram} size={40} />}
        title={t('convo.state.startingTitle')}
        body={t('convo.startingAgent')}
        statusRole
        action={terminalAction}
        pending={pending.length > 0 ? pendingList : undefined}
      />
    )
  else if (convo.status === 'loading')
    body = (
      <ConvoEmptyState
        icon={
          stateProgram ? (
            <AgentIcon program={stateProgram} size={40} />
          ) : (
            <span className="convo-state-badge">
              <Loader size={20} strokeWidth={1.75} className="convo-state-spin" />
            </span>
          )
        }
        title={t('convo.loading')}
        statusRole
      />
    )
  else if (convo.status === 'error')
    body = (
      <ConvoEmptyState
        icon={
          <span className="convo-state-badge is-danger">
            <TriangleAlert size={20} strokeWidth={1.75} />
          </span>
        }
        title={t('convo.state.errorTitle')}
        body={t('convo.error')}
        action={terminalAction}
      />
    )
  else if (convo.status === 'none') {
    if (shouldHideConvoNoneForAsk(convo.reason, !!ask, pending.length)) {
      body = null
    } else if (
      shouldRenderPendingStreamForConvoNone({
        exited: agent?.exited,
        reason: convo.reason,
        isReadOnly: isReadOnlyConvo,
        pendingCount: pending.length,
      })
    ) {
      body = (
        <>
          <p className="convo-older" data-aside="">
            {t(convo.meta?.history_partial ? 'convo.afterRewind' : convo.meta?.forked ? 'convo.atFork' : 'convo.atStart')}
          </p>
          {pendingList}
        </>
      )
    } else if (agent?.exited) {
      const exitedUnknown = !!agent.exitUnknown
      const exitedBody = agent.exitAbnormal
        ? (agent.failed ? failedWhy(agent.failed) : '') || t('convo.failed.exit_unknown')
        : exitedUnknown
          ? t('agents.exitedUnknownSendWithReason', { reason: unknownExitWhy(agent.exitUnknownReason) })
          : t('agents.exitedSend')
      body = (
        <ConvoEmptyState
          icon={<AgentIcon program={stateProgram} size={40} />}
          title={t(exitedUnknown ? 'convo.status.exitedUnknown' : 'convo.status.exited')}
          body={exitedBody}
          primaryAction={
            onRevive
              ? {
                  label: t(reviving ? 'agents.reviving' : 'agents.revive'),
                  onClick: onRevive,
                  disabled: reviving,
                  icon: <RotateCcw size={15} strokeWidth={1.75} aria-hidden="true" />,
                }
              : undefined
          }
          action={selfKey?.startsWith('exited-inst|') ? undefined : terminalAction}
        />
      )
    } else {
      const noneCopy = convoNoneCopy(convo.reason, agent, convo.bind?.agent)
      const effectiveNoneKey: I18nKey =
        noneCopy.key === 'convo.noLog' && isReadOnlyConvo
          ? isPi(stateProgram)
            ? 'convo.piNoLog'
            : 'convo.readOnlyNoLog'
          : noneCopy.key
      const noneTitleKey = convoNoneTitleKey(effectiveNoneKey)
      const noneProgram =
        stateProgram ||
        (effectiveNoneKey === 'convo.claudeStarting'
          ? 'claude'
          : effectiveNoneKey === 'convo.piNoLog' || effectiveNoneKey === 'convo.piAmbiguous'
            ? 'pi'
            : undefined)
      const diagTextKey =
        diagHint?.code && diagHint.textKind
          ? diagHint.textKind === 'reason'
            ? diagReasonKey(diagHint.code)
            : diagIssueKey(diagHint.code)
          : ''
      const diagReasonText = diagTextKey && hasKey(diagTextKey) ? t(diagTextKey as I18nKey, diagHint?.params) : ''
      const diagExtra =
        (convo.reason === 'unsupported' || convo.reason === 'no_reader' || convo.reason === 'no_sqlite3') && diagHint ? (
          <p className="convo-diag-hint">
            {diagReasonText && <span>{t('hostDiag.convoReasonLine', { reason: diagReasonText })}</span>}
            <AppLink className="convo-diag-link" href={hostDiagnosticsHref(diagHint.hostId)}>
              {t('hostDiag.viewLink')}
            </AppLink>
          </p>
        ) : undefined
      body = (
        <ConvoEmptyState
          icon={<AgentIcon program={noneProgram} size={40} />}
          title={t(noneTitleKey, noneCopy.params)}
          body={t(effectiveNoneKey, noneCopy.params)}
          statusRole={convo.reason === 'locating'}
          extra={diagExtra}
          action={terminalAction}
          pending={convo.reason === 'no_log' && pending.length > 0 ? pendingList : undefined}
        />
      )
    }
  } else if (list.length === 0 && !convo.older && pending.length === 0) {
    if (acpLiveNode) {
      body = acpLiveNode
    } else {
      // An agent whose session record exists before the first message (e.g. Devin or pi)
      // reports status === 'ready' with zero entries: show the matching empty-state copy
      // (read-only wording for pi/read-only agents) and terminal shortcut instead of a blank screen.
      const readyEmpty = convoReadyEmptyCopy(
        agent ?? (stateProgram ? { program: stateProgram } : null),
        convo.bind?.agent,
        isReadOnlyConvo,
      )
      body = (
        <ConvoEmptyState
          icon={<AgentIcon program={stateProgram} size={40} />}
          title={t(readyEmpty.titleKey)}
          body={t(readyEmpty.bodyKey)}
          action={terminalAction}
          pending={pending.length > 0 ? pendingList : undefined}
        />
      )
    }
  } else
    body = (
      <>
        {convo.older ? (
          // (Near the top, the part before is read in: see the observer.)
          <p className="convo-older" data-aside="" ref={olderRef} role="status">
            {convo.olderCut ? (
              t('convo.olderCut')
            ) : convo.loadingOlder ? (
              t('convo.loadingOlder')
            ) : olderPaused ? (
              <button
                type="button"
                className="link-btn"
                onClick={() => {
                  emptyReads.current.n = 0
                  setOlderPaused(false)
                  convo.loadOlder()
                }}
              >
                {t('convo.olderMore')}
              </button>
            ) : (
              t('convo.older')
            )}
          </p>
        ) : (
          (convo.entries.length > 0 || pending.length > 0) && (
            <p className="convo-older" data-aside="">
              {t(convo.meta?.history_partial ? 'convo.afterRewind' : convo.meta?.forked ? 'convo.atFork' : 'convo.atStart')}
            </p>
          )
        )}
        <ConvoItemsList
          list={list}
          renderFloor={renderFloor}
          unreadAt={unreadAt}
          folds={folds}
          unfolded={unfolded}
          compactSum={compactSum}
          showRunbar={showRunbar}
          opened={opened}
          allOpen={allOpen}
          canForkEnabled={!!onForkAt}
          forkAtRest={atRest}
          lastForkUserSeq={lastForkUserSeq}
          copy={copy}
          onToggle={toggle}
          onShow={show}
          onDraft={onDraft}
          onToggleFold={onToggleFold}
          onShowEarlier={showEarlier}
          windowBannerRef={windowBannerRef}
        />
        {pendingList}
        {acpLiveNode}
        {working && (quiet || quietLong > 0 || compacting || !!retrying || !!reviewing) && !waitingOn && !acpLiveNode && (
          <p className="convo-working">
            {/* (Quiet with subagents it sent off still out: it waits on them, listed below, each to be opened — not "nothing new". While it goes on at work itself, it says nothing of them.) */}
            {agentsOut > 0
              ? agentsOut === 1
                ? t('convo.waitingAgentsOne')
                : t('convo.waitingAgents', { n: agentsOut })
              : reviewing
                ? t('convo.reviewing', { cmd: reviewing })
                : retrying
                ? t(retrying.why ? 'convo.retryingWhy' : 'convo.retrying', { n: retrying.n, of: retrying.of, why: retrying.why ?? '' })
                : compacting
                ? t(convo.bind?.agent === 'codex' ? 'convo.compactingPlain' : compactIdle ? 'convo.compactingIdle' : 'convo.compacting')
                : quietLong
                ? t('convo.quietLong', { d: quietLong < 3600000 ? t('convo.for.m', { n: Math.floor(quietLong / 60000) }) : t('convo.for.h', { n: Math.floor(quietLong / 3600000) }) })
                : t('convo.quiet')}
            {/* (Long without a word: where to see what it shows meanwhile.) */}
            {quietLong > 0 && agentsOut === 0 && !compacting && !retrying && !reviewing && (
              <button type="button" className="link-btn convo-working-act" onClick={effectiveSwitchToTerminal}>
                {t(isAcpConvo ? 'convo.convertToTerminalAndOpen' : 'convo.lookTerminal')}
              </button>
            )}
          </p>
        )}
      </>
    )

  const effectiveStatus = waits && agent?.status === 'working' ? 'blocked' : agent?.status
  const barDisplay = agent
    ? resolveAgentDisplayStatus({
        status: effectiveStatus,
        bg: agent.bg,
        cmds: agent.cmds,
        tasks: agent.tasks,
        bgOverflow: agent.bgTasks?.overflowCount,
        failed: agent.failed,
        lost: agent.lost,
        reconnecting: agent.reconnecting,
      })
    : null
  const showRunning = shouldShowRunningStrip({
    termShown,
    convoStatus: convo.status,
    runningCount: runningItems.length,
  })
  const headerBgBadge = resolveHeaderBgBadge({
    runningStripShown: showRunning,
    bgSummary,
    runningItems,
    hasStopNote: !!stop,
    hasConvo: !!convo.of,
    convoStatus: convo.status,
  })
  const showBgBadge = headerBgBadge.mode !== 'none'
  const showLiveBgBadge = headerBgBadge.mode === 'live'
  const bgCoveredByRunningStrip = headerBgBadge.allLiveCoveredByStrip
  let status = ''
  let statusDetail = ''
  if (agent && barDisplay) {
    const exitedLabel = agent.exitAbnormal ? t('convo.status.failed') : t('convo.status.exited')
    const exitedDetail = agent.exitAbnormal
      ? failedWhy(agent.failed || 'exit_unknown')
      : agent.exitUnknown
        ? t('convo.status.exitedUnknownWithReason', { reason: unknownExitWhy(agent.exitUnknownReason) })
        : ''
    if (answered && waits) {
      status = t('convo.answered')
    } else if (barDisplay.primary === 'blocked') {
      status = t('convo.status.blocked')
    } else if (barDisplay.primary === 'failed') {
      status = agent.exited ? exitedLabel : t('convo.status.failed')
      if (agent.exited) statusDetail = exitedDetail
    } else if (barDisplay.primary === 'stale') {
      status = t('convo.status.bgStale')
    } else if (barDisplay.primary === 'done') {
      status = agent.exited ? exitedLabel : t(agent.interrupted ? 'convo.status.interrupted' : 'convo.status.done')
      if (agent.exited) statusDetail = exitedDetail
    } else if (barDisplay.primary === 'working') {
      status = t(
        compacting && working
          ? 'convo.status.compacting'
          : working && quietLong > 0 && agentsOut === 0 && !retrying && !reviewing
            ? 'convo.status.maybeStuck'
            : 'convo.status.working',
      )
    } else if (barDisplay.primary === 'bg') {
      if (!showLiveBgBadge && !bgCoveredByRunningStrip) status = t('convo.status.bg')
    } else if (barDisplay.primary === 'idle') {
      status = agent.exited
        ? exitedLabel
        : t(agent.interrupted ? 'convo.status.interrupted' : 'convo.status.idle')
      if (agent.exited) statusDetail = exitedDetail
    } else {
      status = agent.exited
        ? exitedLabel
        : t(agent.interrupted ? 'convo.status.interrupted' : (`convo.status.${effectiveStatus}` as I18nKey))
      if (agent.exited) statusDetail = exitedDetail
    }
  }
  const barBgNote =
    agent && shouldShowHeaderBgNote({ bgBadgeShown: showLiveBgBadge, coveredByRunningStrip: bgCoveredByRunningStrip, barPrimary: barDisplay?.primary, hasBg: barDisplay?.hasBg })
      ? formatBgRunningNote(countBgWork({ bgN: agent.bgN, cmds: agent.cmds, tasks: bgSummary.tasks ?? agent.tasks, bgOverflow: bgSummary.overflowCount }), t, 'convo.status.bg')
      : ''
  // (Not while compacting idle: the time since the person's last word is not how long that takes.)
  const workedStart = working && lastUser && !compactIdle ? lastUser : 0
  // (Its name as the list names its row — the workspace's or pane's name first, the
  // session's title under it — so the bar and the list say one thing: 11-13, the
  // bar had them the other way round. Where the list has no row of it, fall back
  // to this pane's own saved tab title/program or agent — never another group's focus.)
  const paneHeader = resolvePaneHeader({ selfRow, selfKey, rows: side?.rows, tabTitle, tabProgram, agent })
  const rowShown = paneHeader.row
  const name = [paneHeader.title, paneHeader.where].filter(Boolean)
  // What is read in, as a Markdown file to keep (see convoExport).
  const toast = useToast()
  const exporting = useRef<() => void>(() => {})
  const doExport = () => {
    exporting.current()
    const title = name[0] || t('convo.title')
    let cancelled = false
    let cancelInner = () => {}
    exporting.current = () => {
      cancelled = true
      cancelInner()
    }
    void import('./convoExportAction').then(
      ({ exportConversationFile }) => {
        if (cancelled) return
        cancelInner = exportConversationFile({ title, list, convo, peerTitles, toast })
      },
      () => {
        if (!cancelled) toast(t('file.saveFailed'), true)
      },
    )
  }
  const toggleDockPanel = (tab: 'files' | 'changes', toggle: boolean) => {
    if (tab === 'files') {
      if (dockHere) {
        if (toggle && dockOpen && dockTab === 'files' && !changes && !subs?.length && !bgCmd) {
          requestCloseDock()
          return
        }
        setChanges(null)
        setSubs(null)
        setBgCmd(null)
        setDockTab('files')
        setDockOpen(true)
      } else {
        files?.open?.('.')
      }
      return
    }
    if (!dockable) {
      setGitChanges((prev) => (toggle && prev ? null : { against: 'work' }))
      return
    }
    if (toggle && dockOpen && dockTab === 'changes' && !changes && !subs?.length && !bgCmd) {
      requestCloseDock()
      return
    }
    setChanges(null)
    setSubs(null)
    setBgCmd(null)
    setDockStart({ against: 'work', n: ++dockTaps })
    setDockTab('changes')
    setDockOpen(true)
  }
  const openModelPicker = () => {
    if (model?.can || model?.lockedNote) triggerRuns('model')
    else toast(t('palette.modelUnavailable'))
  }
  const openModePicker = () => {
    if (mode?.onPick) triggerRuns('mode')
    else toast(t('palette.modeUnavailable'))
  }
  const paletteActionRef = useRef<(a: PaletteAction) => void>(() => {})
  paletteActionRef.current = (a) => {
    if (a.type === 'open-dock') toggleDockPanel(a.tab, !!a.toggle)
    else if (a.type === 'toggle-dock') {
      if (dockHere) {
        if (dockOpen) requestCloseDock()
        else setDockOpen(true)
      }
    } else if (a.type === 'toggle-term-view') {
      if (canTermView) termToggle.current()
    } else if (a.type === 'find-in-convo') {
      setTurnsShown(false)
      setSearching(true)
    } else if (a.type === 'open-model') openModelPicker()
    else if (a.type === 'open-mode') openModePicker()
    else if (a.type === 'fold-all') {
      if (list.length) toggleAllOpen()
    } else if (a.type === 'export-markdown') {
      if (list.length) doExport()
    } else if (a.type === 'interrupt-agent') {
      ;(onStopCommand ?? onStop)?.()
    } else if (a.type === 'open-keys-help') {
      setKeysShown('key')
    }
  }
  useEffect(() => {
    if (!active || !kActive) return
    if (typeof window === 'undefined' || typeof window.addEventListener !== 'function') return
    const onAct = (e: Event) => {
      const detail = (e as CustomEvent<PaletteAction>).detail
      if (detail) paletteActionRef.current(detail)
    }
    window.addEventListener(PALETTE_ACTION_EVENT, onAct)
    return () => {
      if (typeof window !== 'undefined' && typeof window.removeEventListener === 'function') {
        window.removeEventListener(PALETTE_ACTION_EVENT, onAct)
      }
    }
  }, [active, kActive])
  const convoHotkeysRef = useRef<(e: KeyboardEvent) => void>(() => {})
  convoHotkeysRef.current = (e) => {
    if (underDialog(e) || subsNow.current) return
    const el = e.target instanceof Element ? e.target : null
    const inNonComposerField =
      mac &&
      editable(e.target) &&
      !el?.classList.contains('xterm-helper-textarea') &&
      !el?.closest('.composer-input')
    if (filesPanelKey(e, mac)) {
      if (terminalHasKeys(e, prefsKeysFirst.current)) return
      e.preventDefault()
      e.stopPropagation()
      if (e.repeat) return
      takenFromTerminal(e, FILES_PANEL_KEY, (m) => toast(m), (key) => t('keys.taken', { key }))
      toggleDockPanel('files', true)
      return
    }
    if (changesPanelKey(e)) {
      if (terminalHasKeys(e, prefsKeysFirst.current) || inNonComposerField) return
      e.preventDefault()
      e.stopPropagation()
      if (e.repeat) return
      takenFromTerminal(e, CHANGES_PANEL_KEY, (m) => toast(m), (key) => t('keys.taken', { key }))
      toggleDockPanel('changes', true)
      return
    }
    if (findInConvoKey(e)) {
      if (terminalHasKeys(e, prefsKeysFirst.current)) return
      if (inNonComposerField && !el?.closest('.convo-search')) return
      e.preventDefault()
      e.stopPropagation()
      if (e.repeat) return
      takenFromTerminal(e, FIND_IN_CONVO_KEY, (m) => toast(m), (key) => t('keys.taken', { key }))
      setTurnsShown(false)
      setSearching((v) => !v)
      return
    }
    if (modelPickKey(e)) {
      if (terminalHasKeys(e, prefsKeysFirst.current) || inNonComposerField) return
      e.preventDefault()
      e.stopPropagation()
      if (e.repeat) return
      takenFromTerminal(e, MODEL_PICK_KEY, (m) => toast(m), (key) => t('keys.taken', { key }))
      openModelPicker()
    }
  }
  useEffect(() => {
    if (!active || !kActive) return
    const onKey = (e: KeyboardEvent) => convoHotkeysRef.current(e)
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  }, [active, kActive])
  const onOpenPeerRef = useRef(onOpenPeer)
  onOpenPeerRef.current = onOpenPeer
  const hasOnOpenPeer = !!onOpenPeer
  const stableOnOpenPeer = useCallback(
    (sessionId: string, pane: string | undefined, how?: PeerPickHow, href?: string) => {
      onOpenPeerRef.current?.(sessionId, pane, how, href)
    },
    [],
  )
  // Consumers only check `parentOkAt > 0`, so project `convo.okAt` to a stable
  // 0/1 flag to avoid invalidating PeerCtx (and memoized message subtrees) on
  // every poll timestamp bump.
  const peerHasOk = convo.okAt > 0 ? 1 : 0
  const peerCtx = useMemo(
    () => ({
      peers: convo.peers,
      peerTitles,
      okAt: peerHasOk,
      failing: convo.failing,
      onOpenPeer: hasOnOpenPeer ? stableOnOpenPeer : undefined,
    }),
    [convo.peers, peerTitles, peerHasOk, convo.failing, hasOnOpenPeer, stableOnOpenPeer],
  )
  const rows = side?.rows ?? []
  const currentRow = rowShown
  const barTip = [currentRow?.title ?? name[0], currentRow?.where ?? name[1], currentRow?.sessionGroup, currentRow?.projectKey]
    .filter(Boolean)
    .filter((v, i, arr) => arr.indexOf(v) === i)
    .join('\n')
  const curRowForLineage = rowShown
  const lineageParent = lineageBar
    ? lineageBar.parent
    : curRowForLineage?.parentKey
      ? (() => {
          const p = rows.find((r) => r.key === curRowForLineage.parentKey)
          return p ? { key: p.key, title: p.title, status: p.liveStatus ?? p.status, onPick: p.onPick } : undefined
        })()
      : undefined
  const lineageChildren = lineageBar
    ? lineageBar.children
    : curRowForLineage
      ? rows
          .filter((r) => r.parentKey === curRowForLineage.key)
          .map((c) => ({
            key: c.key,
            title: c.title,
            where: c.where,
            status: c.liveStatus ?? c.status,
            lost: c.lost,
            waitKind: c.waitKind,
            lineageSource: c.lineageSource,
            onPick: c.onPick,
          }))
      : []
  const waitingChildren = selectWaitingConfirmedChildren(lineageChildren)
  const excludeWaitingKeys = (() => {
    const dedupeMobileChildren = isMobileWb && !termShown && waitingChildren.length > 0
    if (!lineageBar?.splitKey && !waitingSubagentKeys?.size && !dedupeMobileChildren) return undefined
    const set = new Set<string>()
    if (lineageBar?.splitKey) set.add(lineageBar.splitKey)
    if (waitingSubagentKeys) for (const k of waitingSubagentKeys) set.add(k)
    if (dedupeMobileChildren) for (const c of waitingChildren) set.add(c.key)
    return set
  })()
  const waitingOthers = otherWaitingAgents(rows, selfKey ?? null, excludeWaitingKeys)
  const label = (
    <>
      {(agent || paneHeader.program) && <AgentIcon program={paneHeader.program} size={18} bare />}
      <span className="convo-bar-name">{name[0] || t('convo.title')}</span>
      {name[1] && <span className="convo-bar-where">{name[1]}</span>}
      {side && !sideShown && <ChevronDown size={14} className="convo-bar-chev" aria-hidden="true" />}
    </>
  )
  // (A path in an answer's code span: acted on, its session live.)
  // (With the lines it names, if any: looked at there.)
  const codeSpan = useCallback((text: string) => {
    const r = files ? codeRef(text) : null
    return r ? <PathCode path={r.path} lines={r.lines} text={text} /> : null
  }, [files])
  // (A file link of Codex's: its words shown, the path behind them acted on and copied.)
  const fileLink = useCallback((label: string, target: string) => {
    const r = files ? codeRef(target, true) : null
    return r ? <PathCode path={r.path} lines={r.lines} text={label} copy={r.path} /> : null
  }, [files])
  // A copy of it up to the end of one of the person's turns: cut before the
  // next message they typed (one taken in during that turn is of it).
  const entriesRef = useRef(convo.entries)
  entriesRef.current = convo.entries
  const forkAt = useMemo(() => {
    if (!onForkAt) return undefined
    const next = (e: ConvoEntry) => {
      const all = entriesRef.current
      const i = all.findIndex((x) => x.seq === e.seq)
      // (Not one taken back: the conversation no longer has it — review fork3-10.)
      return i < 0 ? null : all.slice(i + 1).find((x) => x.role === 'user' && !x.mid && !x.gone && x.id)?.id
    }
    return {
      go: (e: ConvoEntry) => {
        const at = next(e)
        if (at !== null) onForkAt(at)
      },
      // (The last turn is all of it: only while it is at rest — not offered
      // while it works, rather than offered and refused.)
      can: (e: ConvoEntry) => atRest || !!next(e),
    }
  }, [onForkAt, atRest])
  const rewindAt = useMemo(() => {
    if (!onRewindAt) return undefined
    return { idle: !!rewindIdle, go: onRewindAt, panel: !!rewindPanel }
  }, [onRewindAt, rewindIdle, rewindPanel])
  const quotaOf: QuotaOf | undefined =
    convo.status === 'ready' && convo.meta
      ? convo.bind?.agent === 'codex'
        ? { codex: true as const, said: convo.meta.quota }
        : convo.of && convo.bind?.agent === 'agy' && convo.bind.session
          ? { sid: convo.of.split(' ')[0], session: convo.bind.session, agent: 'agy' as const, hostId: agent?.hostId }
          : convo.of && convo.bind?.agent === 'claude' && convo.bind.session && !convo.bind.via && convo.bind.auth !== 'bedrock' && convo.bind.auth !== 'vertex'
            ? { sid: convo.of.split(' ')[0], session: convo.bind.session, hostId: agent?.hostId }
            : undefined
      : undefined
  const sessionCardActs: CardActs = {
    onFolder: files?.open ? (dir) => files.open!(dir) : undefined,
    onChanges: (key, path) => show(key, path),
    // (In the dock where there is one; else the view as a dialog.)
    onGitChanges: (against, base) => {
      if (!dockable) return setGitChanges({ against, base })
      setChanges(null)
      setSubs(null)
      setBgCmd(null)
      setDockStart({ against, base, n: ++dockTaps })
      setDockTab('changes')
      setDockOpen(true)
    },
    onRunning: (id) => {
      const taskHit = bgSummary.tasks?.find((x) => x.id === id || (x.kind === 'agent' && !!x.agent && x.task === id))
      if (taskHit) {
        openBgTask(taskHit)
        return
      }
      const r = runningItems.find((x) => x.id === id) ?? hostCmd(id)
      if (!r) return
      if (r.kind === 'agent' && isSubId(r.id)) openSub({ agent: r.id, title: r.what, cli: r.agent, since: r.ts ? Date.parse(r.ts) || undefined : undefined })
      else openCmd(r)
    },
    onBgTask: openBgTask,
    onDraft,
  }
  const localOpenTaskIds = useMemo(() => {
    if (!convo.of) return undefined
    const ids = new Set<string>()
    if (bgCmd?.id) {
      ids.add(bgCmd.id)
      const resolved = resolveBgCmdPanel({
        bgCmd,
        running: convo.running,
        endedCmds: convo.endedCmds,
        hostCmds,
        agentTasks: agent?.tasks,
        entries: convo.entries,
        sessionCwd: agent?.cwd ?? currentRow?.projectKey,
      })
      if (resolved.item.id) ids.add(resolved.item.id)
    }
    for (const s of subs ?? []) {
      if (s.agent) ids.add(s.agent)
    }
    return ids.size > 0 ? ids : undefined
  }, [convo.of, bgCmd, subs, convo.running, convo.endedCmds, hostCmds, agent?.tasks, convo.entries, agent?.cwd, currentRow?.projectKey])
  const openTaskSourceId = useId()
  useLayoutEffect(() => {
    if (!active || !localOpenTaskIds?.size) {
      visibleOpenTasks.remove(openTaskSourceId)
      return
    }
    visibleOpenTasks.set(openTaskSourceId, localOpenTaskIds)
    return () => visibleOpenTasks.remove(openTaskSourceId)
  }, [active, openTaskSourceId, localOpenTaskIds])
  const openTaskIds = useVisibleOpenTaskIds(active ? localOpenTaskIds : undefined)
  const dockInfoVisible =
    active && dockable && dockOpen && !(changes && shownEdits) && !subs?.length && !bgCmd && dockTab === 'info'
  const passiveMobileGitCount = (() => {
    if (!isMobileWb || dockable || !convo.of || convo.status !== 'ready') return 0
    if (wbGitCount && wbGitCount.of === convo.of) return wbGitCount.count
    const [sid, ofPane] = convo.of.split(' ')
    const pane = ofPane || convo.bind?.pane || ''
    const swrKey = formatSwrKey({
      accountGen: authGen(),
      sessionId: sid,
      pane,
      pid: convo.bind?.pid,
      start: convo.bind?.start,
      agentSession: convo.bind?.session,
      gen: convo.gen,
    })
    const cached = gitSwrCache.read(swrKey, Date.now(), { freshMs: GIT_SWR_FRESH_MS })
    if (!cached.hit || !cached.value) return 0
    const snap = cached.value as GitSwrSnapshot & { changed?: number; status?: boolean }
    if (!snap.repo || snap.status === false) return 0
    return (snap.changed ?? snap.dirty ?? 0) + (snap.untracked ?? 0)
  })()
  const handleMobileWbGitInfo = useCallback(
    (info: CardGitSummary) => {
      if (!convo.of) return
      const next = info.repo && info.status ? info.changed + info.untracked : 0
      setWbGitCount((cur) => (cur && cur.of === convo.of && cur.count === next ? cur : { of: convo.of!, count: next }))
    },
    [convo.of],
  )
  const sessionCardData = useMemo(
    () =>
      convo.of && convo.status === 'ready' && (card || wbSheetOpen || dockInfoVisible)
        ? cardData(convo, list, mode, effort, hostCmds, runningItems, {
            live: bgSummary.live,
            ended: bgSummary.ended,
            overflowCount: bgOverflowCount,
            openTaskIds,
          }, agent?.hostId)
        : null,
    [convo.of, convo.status, card, wbSheetOpen, dockInfoVisible, convo, list, mode, effort, hostCmds, runningItems, bgSummary.live, bgSummary.ended, bgOverflowCount, openTaskIds, agent?.hostId],
  )
  const quotaWhere = convo.bind?.via || (convo.bind?.auth === 'bedrock' ? 'Amazon Bedrock' : convo.bind?.auth === 'vertex' ? 'Google Vertex AI' : '')
  const sessionCardQuota = quotaOf || quotaWhere ? <QuotaSection quota={quotaOf} where={quotaWhere} passive active={active && !!card} /> : undefined
  const mobileWbSheetQuota = quotaOf || quotaWhere ? <QuotaSection quota={quotaOf} where={quotaWhere} passive active={active && wbSheetOpen} /> : undefined
  const dockCardQuota = quotaOf || quotaWhere ? <QuotaSection quota={quotaOf} where={quotaWhere} passive active={dockInfoVisible} /> : undefined
  const hideDesktopLineage = !!(sideShown && !isTouchOnly)
  const canSplitNow = !!lineageBar?.canSplit && (viewW === 0 || viewW >= SPLIT_MIN_W)
  const runningChildren = useMemo(() => selectRunningConfirmedChildren(lineageChildren), [lineageChildren])

  const agySwitchCtx = useMemo(() => {
    if (readOnly) return undefined
    const isAgy = convo.bind?.agent === 'agy'
    const hostId = agent?.hostId
    if (!isAgy || !hostId || hostId <= 0) return undefined
    return {
      hostId,
      hostName: acpMode?.hostName || undefined,
      agySid: convo.bind?.session || undefined,
    }
  }, [readOnly, convo.bind?.agent, convo.bind?.session, agent?.hostId, acpMode?.hostName])

  const agyQuotaOf = quotaOf && !('codex' in quotaOf) && quotaOf.agent === 'agy' ? quotaOf : undefined
  const agyQuotaKey = agyQuotaOf ? agyQuotaOf.sid + ' ' + agyQuotaOf.session + ' agy' : ''
  const [agyQuotaSeen, setAgyQuotaSeen] = useState<QuotaSeen | undefined>(() =>
    agyQuotaKey ? quotaSeen.get(agyQuotaKey) : undefined,
  )
  useEffect(() => {
    if (!agyQuotaKey || !agyQuotaOf) {
      setAgyQuotaSeen(undefined)
      return
    }
    let live = true
    const seeded = registerQuotaKeyMeta(agyQuotaKey, {
      provider: 'agy',
      hostId: agyQuotaOf.hostId,
      sid: agyQuotaOf.sid,
      session: agyQuotaOf.session,
      agent: 'agy',
    })
    setAgyQuotaSeen(seeded ?? quotaSeen.get(agyQuotaKey))
    const obs: QuotaObserver = {
      key: agyQuotaKey,
      sid: agyQuotaOf.sid,
      session: agyQuotaOf.session,
      agent: 'agy',
      cachedOnly: true,
      setSeen: (v) => live && setAgyQuotaSeen(v),
    }
    quotaObservers.add(obs)
    if (active && !(inWb && kActive) && !document.hidden) {
      const was = quotaSeen.get(agyQuotaKey)
      const nowMs = Date.now()
      if (!was || shouldFetchAgyChipCache(was, agyChipCacheCheckedAt.get(agyQuotaKey), nowMs, QUOTA_BAR_EVERY)) {
        noteAgyChipCacheCheckedAt(agyQuotaKey, nowMs)
        void askQuota(agyQuotaOf.sid, agyQuotaOf.session, agyQuotaKey, 'agy', true).then((v) => {
          noteAgyChipCacheCheckedAt(agyQuotaKey, Date.now())
          if (live) setAgyQuotaSeen(v)
        })
      }
    }
    return () => {
      live = false
      quotaObservers.delete(obs)
    }
  }, [agyQuotaKey, agyQuotaOf?.sid, agyQuotaOf?.session, agyQuotaOf?.hostId, active, inWb, kActive])

  const agyRawQuota: Quota | undefined =
    agyQuotaSeen && agyQuotaSeen.q !== 'failed'
      ? agyQuotaSeen.q
      : agyQuotaSeen?.last
  const agyMismatch = Boolean(!readOnly && agyQuotaOf && agyRawQuota?.account_mismatch)
  const agyPreLogin = Boolean(!readOnly && agyQuotaOf && agyRawQuota?.account_state === 'unknown' && agyRawQuota?.pre_login === true)
  const agyShowBanner = !readOnly && (agyMismatch || agyPreLogin)
  const agyHostSignedOut = Boolean(agyRawQuota?.host_signed_out)
  const agyHostAccount = (agyRawQuota?.host_account ?? '').trim()
  const agySessionAccount = (agyRawQuota?.account ?? '').trim()
  const agyDismissKey =
    agyShowBanner && agyQuotaOf
      ? agyMismatchDismissKey(
          agyQuotaOf.session,
          agySessionAccount,
          agyHostAccount,
          agyHostSignedOut,
          agyPreLogin && !agyMismatch,
        )
      : ''
  const [dismissedAgyMismatches, setDismissedAgyMismatches] = useState<ReadonlySet<string>>(() => new Set())
  const [agyRestarting, setAgyRestarting] = useState(false)
  const [agyBusyModal, setAgyBusyModal] = useState<{
    extra: RestartBusyConfirmExtra
    targetAccount: string
    restartSharedServer: boolean
  } | null>(null)
  const [pendingAutoRestart, setPendingAutoRestart] = useState<{
    key: string
    targetAccount: string
    expectedHostAccount: string
    restartSharedServer: boolean
  } | null>(null)
  const agyRestartingRef = useRef(false)
  const agyHostStateRef = useRef({
    hostAccount: agyHostAccount,
    signedOut: agyHostSignedOut,
    mismatch: agyShowBanner,
  })
  agyHostStateRef.current = {
    hostAccount: agyHostAccount,
    signedOut: agyHostSignedOut,
    mismatch: agyShowBanner,
  }

  useEffect(() => {
    setAgyBusyModal(null)
    setPendingAutoRestart((cur) => (cur && cur.key === agyQuotaKey ? cur : null))
  }, [agyQuotaKey])

  // Fast passive `/usage` detection re-probe while a pre-login session has unknown binding:
  // re-probes every 15s while visible (backend reads the local PTY screen buffer without hitting
  // Google's 15m CLI quota cooldown), and immediately on returning from Terminal -> Conversation.
  useEffect(() => {
    if (!agyPreLogin || !active || !agyQuotaOf || !agyQuotaKey) return
    let alive = true
    const probe = () => {
      if (!alive || document.hidden) return
      const nowMs = Date.now()
      const latestQ = quotaSeen.get(agyQuotaKey)?.q ?? agyRawQuota
      if (!shouldProbeUnknownAgyBinding(latestQ, agyUnknownLiveProbedAt.get(agyQuotaKey), nowMs)) return
      noteAgyUnknownLiveProbedAt(agyQuotaKey, nowMs)
      void askQuota(agyQuotaOf.sid, agyQuotaOf.session, agyQuotaKey, 'agy', false, true).then((v) => {
        noteAgyChipCacheCheckedAt(agyQuotaKey, Date.now())
        if (alive) setAgyQuotaSeen(v)
      })
    }
    const timer = window.setInterval(probe, AGY_PRELOGIN_PROBE_COOLDOWN_MS)
    return () => {
      alive = false
      window.clearInterval(timer)
    }
  }, [agyPreLogin, active, agyQuotaOf?.sid, agyQuotaOf?.session, agyQuotaKey, agyRawQuota])

  const prevTermForAgyPreLoginRef = useRef(termShown)
  useEffect(() => {
    const wasInTerm = prevTermForAgyPreLoginRef.current
    prevTermForAgyPreLoginRef.current = termShown
    if (!wasInTerm || termShown || !agyPreLogin || !agyQuotaOf || !agyQuotaKey || document.hidden) return
    let alive = true
    agyUnknownLiveProbedAt.delete(agyQuotaKey)
    noteAgyUnknownLiveProbedAt(agyQuotaKey, Date.now())
    void askQuota(agyQuotaOf.sid, agyQuotaOf.session, agyQuotaKey, 'agy', false, true).then((v) => {
      noteAgyChipCacheCheckedAt(agyQuotaKey, Date.now())
      if (alive) setAgyQuotaSeen(v)
    })
    return () => {
      alive = false
    }
  }, [termShown, agyPreLogin, agyQuotaOf?.sid, agyQuotaOf?.session, agyQuotaKey])

  const refreshAgyQuotaAfterAction = useCallback(
    (sid: string, session: string, key: string, hostId?: number) => {
      quotaInvalidatedFloorN.set(key, quotaN + 1)
      if (quotaInvalidatedFloorN.size > 100) {
        quotaInvalidatedFloorN.delete(quotaInvalidatedFloorN.keys().next().value!)
      }
      quotaAsked.delete(key)
      quotaAsked.delete(key + ' cached')
      agyChipCacheCheckedAt.delete(key)
      agyUnknownLiveProbedAt.delete(key)
      const cur = quotaSeen.get(key)
      if (cur) quotaSeen.set(key, { ...cur, at: 0 })
      if (hostId && hostId > 0) {
        emitSubscriptionQuotaInvalidate({
          provider: 'agy',
          host_id: hostId,
          updated_at: Math.floor(Date.now() / 1000),
          source_key: key,
        })
      }
      void askQuota(sid, session, key, 'agy', true)
    },
    [],
  )

  const triggerAgyAccountRestart = useCallback(
    async (opts: {
      requireIdle: boolean
      restartSharedServer?: boolean
      autoTriggered?: boolean
      targetAccountOverride?: string
    }) => {
      if (readOnly) return 'skipped' as const
      if (!agyQuotaOf || !convo.of || agyRestartingRef.current) return 'skipped' as const
      const sid = agyQuotaOf.sid
      const pane = convo.of.split(' ')[1] || convo.bind?.pane || ''
      const session = agyQuotaOf.session
      const key = agyQuotaKey
      const hostId = agyQuotaOf.hostId
      const targetAcct = opts.targetAccountOverride || agyHostAccount
      agyRestartingRef.current = true
      setAgyRestarting(true)
      try {
        await api(
          'POST',
          `/api/sessions/${encodeURIComponent(sid)}/agents/restart`,
          {
            ...(pane ? { pane } : {}),
            kind: 'agy',
            session,
            require_idle: opts.requireIdle,
            ...(opts.restartSharedServer !== undefined
              ? { restart_shared_server: opts.restartSharedServer }
              : {}),
          },
          { timeoutMs: 25000 },
        )
        setAgyBusyModal(null)
        setPendingAutoRestart(null)
        toast(
          opts.autoTriggered && targetAcct
            ? t('convo.agyAcct.autoRestarted', { acct: targetAcct })
            : t('agent.restarted'),
        )
        refreshAgyQuotaAfterAction(sid, session, key, hostId)
        convo.refresh()
        return 'ok' as const
      } catch (err) {
        if (err instanceof ApiError && err.status === 409 && err.code === 'agent_busy_confirm') {
          const extra = parseRestartBusyConfirmExtra(err.extra)
          if (!opts.autoTriggered) {
            const defaultRestartShared =
              Boolean(extra.shared_server) && (extra.shared_server_active_turns ?? 0) === 0
            setAgyBusyModal({
              extra,
              targetAccount: targetAcct,
              restartSharedServer: defaultRestartShared,
            })
          }
          return 'busy' as const
        }
        if (opts.autoTriggered) {
          setPendingAutoRestart(null)
        }
        toast(errorText(err) || t('agent.restartFailed'), true)
        return 'error' as const
      } finally {
        agyRestartingRef.current = false
        setAgyRestarting(false)
      }
    },
    [
      agyQuotaOf,
      agyQuotaKey,
      agyHostAccount,
      convo.of,
      convo.bind?.pane,
      convo.refresh,
      refreshAgyQuotaAfterAction,
      readOnly,
      toast,
    ],
  )

  const agyLocallyIdle =
    !working &&
    convo.agentStatus !== 'busy' &&
    runningChildren.length === 0 &&
    bgSummary.live.length === 0 &&
    runningItems.length === 0
  const triggerAgyRestartRef = useRef(triggerAgyAccountRestart)
  triggerAgyRestartRef.current = triggerAgyAccountRestart

  useEffect(() => {
    if (readOnly || !pendingAutoRestart) return
    if (
      !agyQuotaKey ||
      pendingAutoRestart.key !== agyQuotaKey ||
      !shouldProceedPendingAutoRestart({
        expectedHostAccount: pendingAutoRestart.expectedHostAccount,
        currentHostAccount: agyHostAccount,
        hostSignedOut: agyHostSignedOut,
        mismatch: agyShowBanner,
      })
    ) {
      setPendingAutoRestart(null)
      return
    }
    if (!agyLocallyIdle || agyRestarting) return
    let cancelled = false
    let timerId = 0
    const attempt = (delayMs: number) => {
      timerId = window.setTimeout(() => {
        if (cancelled) return
        const latestHost = agyHostStateRef.current
        if (
          !shouldProceedPendingAutoRestart({
            expectedHostAccount: pendingAutoRestart.expectedHostAccount,
            currentHostAccount: latestHost.hostAccount,
            hostSignedOut: latestHost.signedOut,
            mismatch: latestHost.mismatch,
          })
        ) {
          setPendingAutoRestart(null)
          return
        }
        void triggerAgyRestartRef
          .current({
            requireIdle: true,
            restartSharedServer: pendingAutoRestart.restartSharedServer ? true : undefined,
            autoTriggered: true,
            targetAccountOverride: pendingAutoRestart.targetAccount,
          })
          .then((outcome) => {
            if (cancelled) return
            if (outcome === 'busy') {
              attempt(3000)
            }
          })
      }, delayMs)
    }
    attempt(600)
    return () => {
      cancelled = true
      if (timerId) window.clearTimeout(timerId)
    }
  }, [pendingAutoRestart, agyQuotaKey, agyHostAccount, agyShowBanner, agyHostSignedOut, agyLocallyIdle, agyRestarting])

  const onRestartAgySession = useMemo(() => {
    if (readOnly || !agyQuotaOf || agyHostSignedOut) return undefined
    return () => {
      void triggerAgyRestartRef.current({ requireIdle: true })
    }
  }, [readOnly, agyQuotaOf, agyHostSignedOut])
  const parentChildSummary = summarizeParentChildStatus(effectiveStatus, lineageChildren)
  const childReceipts = useMemo(() => buildChildReceipts(lineageChildren), [lineageChildren])
  const [receiptsCollapsed, setReceiptsCollapsed] = useState(false)
  useEffect(() => {
    setReceiptsCollapsed(false)
  }, [convo.of])
  const decoupledParentChildLabel = (() => {
    if (!parentChildSummary) return ''
    const head = t(parentChildSummary.parentState === 'done' ? 'convo.lineage.parentDone' : 'convo.lineage.parentIdle')
    const tail =
      parentChildSummary.workingCount > 0 && parentChildSummary.blockedCount > 0
        ? t('convo.lineage.subWorkingAndBlocked', {
            w: parentChildSummary.workingCount,
            b: parentChildSummary.blockedCount,
          })
        : parentChildSummary.blockedCount > 0
          ? t('convo.lineage.subBlocked', { n: parentChildSummary.blockedCount })
          : t('convo.lineage.subWorking', { n: parentChildSummary.workingCount })
    return `${head} · ${tail}`
  })()
  const subSummaryCtx = useMemo(
    () => ({ running: runningItems, scanOf: active && supportsSubScan(convo.bind?.agent) ? convo.of : undefined, scope: convo.of }),
    [runningItems, active, convo.bind?.agent, convo.of],
  )
  const suppressOwner = useId()
  const waitingAlertTargetsKey = active && !termShown ? collectWaitingAlertTargets(waitingChildren).join('\n') : ''
  useEffect(() => {
    setSuppressedAlertTargets(suppressOwner, waitingAlertTargetsKey ? waitingAlertTargetsKey.split('\n') : [])
    return () => setSuppressedAlertTargets(suppressOwner, [])
  }, [suppressOwner, waitingAlertTargetsKey])
  const preferredChild =
    lineageChildren.find((c) => c.status === 'blocked') ??
    lineageChildren.find((c) => c.status === 'working') ??
    lineageChildren.find((c) => c.status === 'done') ??
    lineageChildren[0]
  // The model, how hard it thinks, the context, the mode: under the
  // composer, or on the workbench the status bar's — of the pane in front —,
  // but the model and the mode in each pane's composer, by its send button
  // (11-23: the header was too full for the name, said the person; the model
  // and the mode are what the next message is sent with).
  const [runsSlot, setRunsSlot] = useState<HTMLElement | null>(null)
  const [modelSlot, setModelSlot] = useState<HTMLElement | null>(null) // (in the composer: see ComposerModelSlot)
  const [envSlot, setEnvSlot] = useState<HTMLElement | null>(null) // (in the composer env footer: see ComposerEnvTrailingSlot)
  const barEl = useRef<HTMLDivElement>(null)
  const hasConvoBar = name.length > 0 || !!status || showBgBadge || convo.failing || !!side || !!lead
  useLayoutEffect(() => {
    const el = root.current
    if (!el) return
    const bar = barEl.current
    if (!hasConvoBar || !bar) {
      el.style.setProperty('--convo-bar-h', '0px')
      return
    }
    const sync = () => {
      el.style.setProperty('--convo-bar-h', `${Math.round(bar.getBoundingClientRect().height)}px`)
    }
    sync()
    const ro = new ResizeObserver(sync)
    ro.observe(bar)
    return () => ro.disconnect()
  }, [hasConvoBar])
  const runsAt = (head: boolean) =>
    (!head && hideRunsFooter)
      ? null
      : shouldShowRuns({ status: convo.status, reason: convo.reason, hasMeta: !!convo.meta, metaModel: convo.meta?.model, hasModelSwitch: !!model }) ? (
      <Runs
          head={head}
          statusAt={head && inWb && kActive ? runsSlot : undefined}
          modelAt={modelSlot}
          envAt={!head && !inWb ? envSlot : undefined}
          quiet={head && inWb && !kActive}
          meta={convo.meta ?? {}}
          goal={convo.bind?.agent === 'codex' ? goal : undefined}
          active={active}
          mode={mode}
          model={model}
          effort={effort}
          quota={quotaOf}
          via={convo.bind?.via}
          auth={convo.bind?.auth}
          agentKind={convo.bind?.agent ?? agent?.program}
          compactPre={convo.entries.findLast((e) => e.role === 'note' && (e.parts[0]?.event?.kind === 'compact' || e.parts[0]?.event?.kind === 'idle_compact') && (e.parts[0]?.event?.pre ?? 0) > 0)?.parts[0]?.event?.pre}
          onSide={!readOnly && sideBind && !head ? () => setBtwShown(sideIdent) : undefined} // (on the workbench: in the header's menu; never in read-only Inbox preview)
          openRunsRequest={effectiveRunsReq}
        />
    ) : null
  const handleSideSearchLeft = useCallback(() => setSearchAsked(0), [])
  const sideNode = sideShown && !externalSide ? (
    <>
      <nav className="convo-side" aria-label={t('convo.agents')} style={{ width: sideWidth }} ref={sideEl}>
        <AgentList rows={rows} menus query={sideQuery} onQuery={setSideQuery} search={searchAsked} onSearchLeft={handleSideSearchLeft} hint={!isTouchOnly} compact showNew openTaskIds={openTaskIds} />
        {!isTouchOnly && (
          <div className="convo-side-foot">
            <button type="button" className="icon-btn convo-side-foot-ic convo-side-foot-settings" onClick={() => openSettingsModal('chat')} aria-label={t('nav.settings')} title={`${t('nav.settings')} (${mac ? '⌘,' : 'Ctrl+,'})`}>
              <Settings size={14} strokeWidth={1.75} aria-hidden="true" />
            </button>
            {!isPhone && (
              <button type="button" className="icon-btn convo-side-foot-ic" onClick={() => setKeysShown('side')} aria-label={t('convo.side.shortcuts')} title={t('convo.side.shortcuts')}>
                <Keyboard size={14} strokeWidth={1.75} aria-hidden="true" />
              </button>
            )}
          </div>
        )}
      </nav>
      <div
        className="convo-side-grip"
        role="separator"
        aria-orientation="vertical"
        aria-label={t('convo.sideWidth')}
        title={t('convo.sideWidth')}
        aria-valuenow={sideWidth}
        aria-valuemin={SIDE_W_MIN}
        aria-valuemax={sideWidthMax(viewW || SIDE_MIN)}
        tabIndex={0}
        onPointerDown={(e) => {
          if (e.button !== 0 || drag.current) return // (one pointer at a time)
          e.preventDefault()
          e.currentTarget.setPointerCapture(e.pointerId)
          drag.current = { id: e.pointerId, x: e.clientX, w: sideWidth, to: sideWidth, frame: 0 }
        }}
        onPointerMove={(e) => {
          const d = drag.current
          if (!d || e.pointerId !== d.id) return
          if (e.pointerType === 'mouse' && e.buttons === 0) return endDrag(true) // (let go where no word of it came: outside the window)
          d.to = sideWidthOf(d.w + e.clientX - d.x, viewW || SIDE_MIN)
          cancelAnimationFrame(d.frame)
          d.frame = requestAnimationFrame(() => {
            if (sideEl.current) sideEl.current.style.width = d.to + 'px'
          })
        }}
        onPointerUp={(e) => {
          if (drag.current?.id === e.pointerId) endDrag(true)
        }}
        onPointerCancel={(e) => {
          if (drag.current?.id === e.pointerId) endDrag(false)
        }}
        onLostPointerCapture={(e) => {
          if (drag.current?.id === e.pointerId) endDrag(true)
        }}
        onDoubleClick={() => keepSideW(SIDE_W)}
        onKeyDown={(e) => {
          const step = e.shiftKey ? 48 : 16
          if (e.key === 'ArrowLeft') keepSideW(sideWidth - step)
          else if (e.key === 'ArrowRight') keepSideW(sideWidth + step)
          else if (e.key === 'Home') keepSideW(SIDE_W_MIN)
          else if (e.key === 'End') keepSideW(SIDE_W_MAX)
          else return
          e.preventDefault()
        }}
      />
    </>
  ) : null
  return (
    <ConvoActiveOf.Provider value={active !== false}>
    <OpenAllOf.Provider value={allOpen}>
    <ClaudeBangOf.Provider value={isClaude}>
    <ForkAtOf.Provider value={forkAt}>
    <RewindAtOf.Provider value={rewindAt}>
    <FileActsOf.Provider value={files}>
    <CopyOf.Provider value={copy}>
    <CodeSpanOf.Provider value={codeSpan}>
    <FileLinkOf.Provider value={fileLink}>
    <div className="convo" role="region" aria-label={t('convo.title')} ref={root}>
      {sideNode && wbSideSlot ? createPortal(sideNode, wbSideSlot) : null}
      <div className="convo-workspace">
      {sideNode && !wbSideSlot ? sideNode : null}
      <div className={'convo-panes' + (splitShown ? ' is-split' : '') + (splitShown && splitIsCol ? ' is-split-col' : '') + (splitCompactCol ? ' is-compact-col' : '')} ref={panesEl}>
      <div
        className={'convo-main' + (splitShown && splitPane?.focused === 'primary' ? ' is-focused' : '')}
        ref={mainEl}
        style={splitShown ? { flex: `0 0 ${activeSplitPct}%` } : undefined}
        onPointerDownCapture={splitShown ? () => splitPane?.onFocus('primary') : undefined}
        onFocusCapture={splitShown ? () => splitPane?.onFocus('primary') : undefined}
      >
      {hasConvoBar && (
        <div className="convo-bar" ref={barEl}>
          {lead}
          {side && wide && (
            <button
              type="button"
              className="icon-btn convo-side-btn"
              aria-pressed={sideShown}
              onClick={() => setFolded(!folded)}
              aria-label={t(sideShown ? 'convo.foldSide' : 'convo.openSide')}
              aria-keyshortcuts={mac ? 'Meta+B' : 'Control+B'}
              title={`${t(sideShown ? 'convo.foldSide' : 'convo.openSide')} (${KEY_SIDE})`}
            >
              <PanelLeft size={16} strokeWidth={1.75} aria-hidden="true" />
            </button>
          )}
          {/* (Too narrow for the list beside, on the workbench — a tablet upright: the same button where it was, the
              list as the workbench slide-over drawer — turned, it does not go from under the finger. 11-23) */}
          {side && !wide && inWb && (
            <button
              type="button"
              className="icon-btn convo-side-btn"
              aria-haspopup="dialog"
              aria-expanded={onOpenExternalSide ? !!externalSideDrawerOpen : !!picking}
              onClick={(e) => (onOpenExternalSide ? onOpenExternalSide() : setPickerState({ search: false, anchorEl: e.currentTarget }))}
              aria-label={t('convo.pick')}
              title={t('convo.pick')}
            >
              <PanelLeft size={16} strokeWidth={1.75} aria-hidden="true" />
            </button>
          )}
          {side && !sideShown ? (
            <button
              type="button"
              className="convo-bar-pick"
              aria-haspopup="dialog"
              aria-expanded={onOpenExternalSide ? !!externalSideDrawerOpen : !!picking}
              aria-label={t('convo.pick')}
              title={[barTip, t('convo.pickKey', { key: keySearch(wbWide) })].filter(Boolean).join('\n')}
              onClick={(e) => (onOpenExternalSide ? onOpenExternalSide() : setPickerState({ search: false, anchorEl: e.currentTarget }))}
            >
              {label}
            </button>
          ) : (
            <span className="convo-bar-pick is-static" title={barTip || undefined}>{label}</span>
          )}
          {inWb && runsAt(true)}
          {(() => {
            if (
              shouldSuppressHeaderWorkingStatus({
                runbarShown: showRunbar,
                barPrimary: barDisplay?.primary,
                failing: convo.failing,
                hasStopNote: !!stop,
              })
            ) {
              return null
            }
            if (
              shouldSuppressHeaderBgStatus({
                bgBadgeShown: showLiveBgBadge,
                coveredByRunningStrip: bgCoveredByRunningStrip,
                barPrimary: barDisplay?.primary,
                failing: convo.failing,
                hasStopNote: !!stop,
              })
            ) {
              return null
            }
            const showSpin = working && !convo.failing && !stop
            const showDur = Boolean(workedStart && !agent?.bg)
            if (!convo.failing && !stop && !showSpin && !status && !barBgNote && !showDur) {
              return null
            }
            const barTone =
              answered && waits
                ? 'answered'
                : barDisplay?.primary === 'bg'
                  ? 'working'
                  : barDisplay?.primary === 'stale'
                    ? 'idle'
                    : barDisplay?.primary === 'unknown'
                      ? effectiveStatus
                      : (barDisplay?.primary ?? effectiveStatus)
            const cls = 'convo-bar-status' + (agent && !convo.failing && !stop && barTone ? ' is-' + barTone : '')
            const says = (
              <>
                {showSpin && <span className="convo-spin" aria-hidden="true" />}
                {convo.failing ? (
                  // (A phone with the banner under the header says it there: here only the dot.)
                  <span className={convo.status === 'ready' ? 'convo-paused-words' : undefined}>{t('convo.paused', { time: clockMs(convo.okAt) })}</span>
                ) : (
                  stop || (
                    <>
                      {status && <span className="convo-bar-status-main">{status}</span>}
                      {barBgNote && <span className="convo-bar-bg-sub"> · {barBgNote}</span>}
                      {/* (How long: dropped where the bar is narrow, the name needing the room.) */}
                      {showDur && <WorkedForSpan start={workedStart} />}
                    </>
                  )
                )}
              </>
            )
            const statusTitle = barBgNote
              ? `${statusDetail || status} · ${barBgNote}`
              : statusDetail || undefined
            return <span className={cls} title={statusTitle}>{says}</span>
          })()}
          {showBgBadge && (() => {
            const isEndedBadge = headerBgBadge.mode === 'ended'
            const singleOnly = !isEndedBadge && bgSummary.live.length === 1 && bgSummary.ended.length === 0 && bgOverflowCount === 0
            const singleItem = singleOnly ? bgSummary.live[0] : null
            const expanded = singleItem
              ? singleItem.kind === 'agent'
                ? !!subs?.some((s) => s.agent === singleItem.id)
                : bgCmd?.id === singleItem.id
              : dockable && convo.status === 'ready'
                ? dockInfoVisible
                : bgSheetOpen
            const badgeCount = headerBgBadge.count
            const badgeLabel = isEndedBadge
              ? t(badgeCount === 1 ? 'convo.bgBadgeEndedShow1' : 'convo.bgBadgeEndedShow', { n: badgeCount })
              : t(badgeCount === 1 ? 'convo.bgBadgeShow1' : 'convo.bgBadgeShow', { n: badgeCount })
            return (
              <button
                type="button"
                className={'convo-bar-bg' + (isEndedBadge ? ' is-ended' : '')}
                data-bg-toggle
                data-bg-mode={headerBgBadge.mode}
                data-card-toggle
                aria-haspopup="dialog"
                aria-expanded={expanded}
                aria-label={badgeLabel}
                title={badgeLabel}
                onClick={() => {
                  if (singleItem) {
                    setBgSheet(false)
                    openBgTask(singleItem)
                    return
                  }
                  if (dockable && convo.status === 'ready') {
                    if (dockInfoVisible) {
                      setDockOpen(false)
                      return
                    }
                    setChanges(null)
                    setSubs(null)
                    setBgCmd(null)
                    setDockTab('info')
                    setDockOpen(true)
                    window.setTimeout(() => firstShown('.convo-tray-info [data-sec="running"]')?.scrollIntoView({ block: 'nearest' }), 80)
                    return
                  }
                  setCard('')
                  setWbSheetOpen(false)
                  setBgSheet((open) => !open)
                }}
              >
                {!isEndedBadge && <span className="convo-bar-bg-dot" aria-hidden="true" />}
                {(() => {
                  const full = t(isEndedBadge ? 'convo.bgBadgeEnded' : 'convo.bgBadge', { n: '\0' })
                  const [pre, post = ''] = full.split('\0')
                  return (
                    <span className="convo-bar-bg-text">
                      {pre ? <span className="convo-bar-bg-word">{pre}</span> : null}
                      <span className="convo-bar-bg-num">{badgeCount}</span>
                      {post ? <span className="convo-bar-bg-word">{post}</span> : null}
                    </span>
                  )
                })()}
              </button>
            )
          })()}
          {isAcpConvo && acpMode && (
            <button
              type="button"
              className="convo-acp-mode-pill is-acp"
              disabled={!acpMode.canConvert || !!acpMode.converting}
              title={
                acpMode.canConvert
                  ? t('convo.acp.headerPillConvertTip')
                  : acpMode.convertDisabledReason || t('convo.acp.modeAcp')
              }
              aria-label={
                acpMode.canConvert
                  ? t('convo.acp.headerPillConvertTip')
                  : acpMode.convertDisabledReason || t('convo.acp.modeAcp')
              }
              onClick={() => acpMode.onConvert?.(false)}
            >
              <span className="convo-acp-mode-badge">ACP</span>
            </button>
          )}
          {!inWb && acpMode && !isAcpConvo && (
            <button
              ref={acpModePillRef}
              type="button"
              className="convo-acp-mode-pill is-pty"
              aria-haspopup="menu"
              aria-expanded={!!acpModePop}
              title={t('convo.acp.modeTerminal')}
              onClick={(e) => setAcpModePop(e.currentTarget.getBoundingClientRect())}
            >
              <span className="convo-acp-mode-badge">{t('convo.acp.modeTerminal')}</span>
            </button>
          )}
          {acpModePop && acpMode && !isAcpConvo && (
            <MenuLayer
              label={t('convo.acp.modeMenuLabel')}
              note={t('convo.acp.modeTerminal')}
              anchor={new DOMRect(acpModePop.left, acpModePop.bottom + 4, 0, 0)}
              at="point"
              sheet={false}
              trigger={() => acpModePillRef.current}
              items={[
                ...(acpMode.convertTarget
                  ? [
                      {
                        label: t(
                          acpMode.convertTarget === 'terminal'
                            ? 'convo.acp.convertToTerminal'
                            : 'convo.acp.convertToAcp',
                        ),
                        disabled: (!acpMode.canConvert && !acpMode.onSetupCorrald) || !!acpMode.converting,
                        title: acpMode.convertDisabledReason,
                        hint: acpMode.corraldSetupCta ?? (!acpMode.canConvert ? acpMode.convertDisabledReason : undefined),
                        onSelect: () => {
                          if (!acpMode.canConvert && acpMode.onSetupCorrald) {
                            acpMode.onSetupCorrald()
                            return
                          }
                          acpMode.onConvert?.(false)
                        },
                      },
                    ]
                  : []),
              ]}
              onClose={() => setAcpModePop(null)}
            />
          )}
          {agent?.hostId && agent.hostId > 0 && <HostPortForwardChip hostId={agent.hostId} active={active} />}
          {canTermView && (!splitShown || termShown) && (
            isMobileWb ? (
              <button
                type="button"
                className="icon-btn convo-bar-viewtoggle"
                aria-pressed={termShown}
                onClick={() => showTermView(!termShown)}
                aria-label={t(termShown ? 'convo.view.toChat' : 'convo.view.toTerm')}
                aria-keyshortcuts="Control+`"
                title={`${t(termShown ? 'convo.view.toChat' : 'convo.view.toTerm')} (${TERM_VIEW_KEY})`}
              >
                {termShown ? <MessagesSquare size={16} strokeWidth={1.75} aria-hidden="true" /> : <SquareTerminal size={16} strokeWidth={1.75} aria-hidden="true" />}
              </button>
            ) : (
              <div className="convo-viewseg" role="radiogroup" aria-label={t('convo.view.label')}>
                {([false, true] as const).map((on) => (
                  <button
                    key={String(on)}
                    type="button"
                    role="radio"
                    aria-checked={termShown === on}
                    className={'convo-viewseg-btn' + (termShown === on ? ' is-on' : '')}
                    onClick={() => termShown !== on && showTermView(on)}
                    aria-label={t(on ? 'convo.view.term' : 'convo.view.chat')}
                    aria-keyshortcuts="Control+`"
                    title={`${t(on ? 'convo.view.term' : 'convo.view.chat')} (${TERM_VIEW_KEY})`}
                  >
                    {on ? <SquareTerminal size={15} strokeWidth={1.75} aria-hidden="true" /> : <MessagesSquare size={15} strokeWidth={1.75} aria-hidden="true" />}
                  </button>
                ))}
              </div>
            )
          )}
          {!isAcpConvo && (!canTermView || (splitShown && !termShown)) && dockTerminal?.onFull && (
            <button
              type="button"
              className="icon-btn convo-bar-term"
              onClick={dockTerminal.onFull}
              aria-label={t('convo.view.term')}
              title={t('convo.view.term')}
            >
              <SquareTerminal size={16} strokeWidth={1.75} aria-hidden="true" />
            </button>
          )}
          {hideDesktopLineage && decoupledParentChildLabel && (
            <span
              className={
                'convo-lineage-decoupled' +
                (parentChildSummary?.blockedCount ? ' is-blocked' : ' is-working')
              }
              title={decoupledParentChildLabel}
            >
              <span
                className={
                  'convo-lineage-dot' +
                  (parentChildSummary?.blockedCount ? ' is-blocked' : ' is-working')
                }
                aria-hidden="true"
              />
              <span className="convo-lineage-decoupled-text">{decoupledParentChildLabel}</span>
            </span>
          )}
          {hideDesktopLineage && canSplitNow && !splitShown && ((lineageChildren.length > 0 && preferredChild && lineageBar?.onSplitChild) || (!lineageChildren.length && lineageParent && lineageBar?.onSplitWithParent)) && (
            <button
              type="button"
              className="icon-btn convo-bar-split"
              title={t(lineageChildren.length > 0 ? 'convo.split.withSub' : 'convo.split.withParent')}
              aria-label={t(lineageChildren.length > 0 ? 'convo.split.withSub' : 'convo.split.withParent')}
              onClick={() => (lineageChildren.length > 0 && preferredChild ? lineageBar?.onSplitChild?.(preferredChild.key) : lineageBar?.onSplitWithParent?.())}
            >
              <Columns2 size={16} strokeWidth={1.75} aria-hidden="true" />
            </button>
          )}
          {convo.of && convo.status === 'ready' && dockable && (
            <button
              ref={dockBtn}
              type="button"
              className="icon-btn convo-tray-btn"
              aria-pressed={dockOpen}
              onClick={() => (dockOpen ? requestCloseDock() : setDockOpen(true))}
              aria-label={t(dockOpen ? 'dock.close' : 'dock.open')}
              title={t(dockOpen ? 'dock.close' : 'dock.open')}
            >
              <PanelRight size={16} strokeWidth={1.75} aria-hidden="true" />
            </button>
          )}
          {convo.of && convo.status === 'ready' && !dockable && (
            isMobileWb ? (
              <button
                ref={wbSheetBtn}
                type="button"
                className="icon-btn convo-bar-wbsheet-btn"
                aria-expanded={wbSheetOpen}
                aria-haspopup="dialog"
                onClick={() => {
                  setCard('')
                  setBgSheet(false)
                  setWbSheetOpen((v) => !v)
                }}
                aria-label={
                  passiveMobileGitCount > 0
                    ? t('mobileWb.openSheetWithCount', { n: passiveMobileGitCount })
                    : t('mobileWb.openSheet')
                }
                title={t('mobileWb.openSheet')}
              >
                <Layers size={16} strokeWidth={1.75} aria-hidden="true" />
                {passiveMobileGitCount > 0 && (
                  <span className="convo-bar-wbsheet-badge" aria-hidden="true">
                    {passiveMobileGitCount > 99 ? '99+' : passiveMobileGitCount}
                  </span>
                )}
              </button>
            ) : (
              <button
                ref={cardBtn}
                type="button"
                className="icon-btn convo-card-btn"
                aria-expanded={card === 'pop'}
                aria-haspopup="dialog"
                onClick={() => setCard(card ? '' : cardMode())}
                aria-label={t('card.open')}
                title={t('card.open')}
              >
                <Info size={16} strokeWidth={1.75} aria-hidden="true" />
              </button>
            )
          )}
          {barExtra}
          {onStop && (
            <button type="button" className="btn btn-ghost convo-stop" onClick={onStop}>
              {t('convo.stop')}
            </button>
          )}
          {more && (
            <Menu
              label={t('common.more')}
              items={() => {
                const rawMore = more().filter(Boolean) as MenuItem[]
                const mainMore: MenuItem[] = []
                const dangerMore: MenuItem[] = []
                for (const m of rawMore) {
                  if (m.danger) dangerMore.push(m)
                  else mainMore.push(m)
                }
                const subItems: (MenuItem | null)[] = [
                  ...(moreSub ? moreSub() : []),
                  ...(onHostHistory ? [{ label: t('hostHistory.open'), icon: <History size={16} />, onSelect: onHostHistory }] : []),
                  { label: t('convoExport.item'), icon: <Download size={16} />, disabled: !list.length, onSelect: () => doExport() },
                  ...(!isPhone ? [{ label: t('pageKeys.item'), icon: <Keyboard size={16} />, keys: ['?'], onSelect: () => setKeysShown('menu') }] : []),
                ].filter(Boolean) as MenuItem[]
                const hasMobileWbSheet = isMobileWb && !dockable && !!convo.of && convo.status === 'ready'
                const hidePhoneTermToggleInMore = isMobileWb && canTermView && (!splitShown || termShown)
                return [
                  // (In three groups, each headed: finding and reading here; the agent; the conversation itself.)
                  { label: t('convoSearch.item'), icon: <Search size={16} />, group: t('menu.group.find'), onSelect: () => (setTurnsShown(false), setSearching(true)) },
                  ...(!inWb ? [{ label: t('palette.title'), icon: <SquareSlash size={16} />, onSelect: openPalette }] : []),
                  ...(convo.of && (convo.bind?.agent === 'claude' || convo.bind?.agent === 'codex' || convo.bind?.agent === 'agy') ? [{ label: t('turns.item'), icon: <ListOrdered size={16} />, onSelect: () => (setSearching(false), setTurnsShown(true)) }] : []),
                  ...(sideBind ? [{ label: t('side.item'), icon: <MessageSquarePlus size={16} />, onSelect: () => setBtwShown(sideIdent) }] : []),
                  ...(canTermView && !hidePhoneTermToggleInMore ? [{ label: t(termShown ? 'convo.view.toChat' : 'convo.view.toTerm'), icon: termShown ? <MessagesSquare size={16} /> : <SquareTerminal size={16} />, keys: [TERM_VIEW_KEY], onSelect: () => showTermView(!termShown) }] : []),
                  ...(hideDesktopLineage && lineageBar?.onNewSubagent ? [{ label: t('convo.lineage.newSubagent'), icon: <Plus size={16} />, onSelect: () => lineageBar.onNewSubagent?.() }] : []),
                  // (All steps opened or folded: the menu's, as Ctrl+O is a Mac's only.)
                  { label: t(allOpen === 0 ? 'pageKeys.openAll' : allOpen === 1 ? 'pageKeys.openFull' : 'pageKeys.foldAll'), icon: allOpen === 2 ? <ChevronsDownUp size={16} /> : <ChevronsUpDown size={16} />, keys: mac ? ['Ctrl+O'] : undefined, disabled: !list.length, onSelect: toggleAllOpen },
                  // (Only where the bar shows no ⓘ for it, as the menu opens: beside the dock's button, a way to its info
                  // tab; a phone's width or a split, where terminal.css hides the ⓘ. On phone when the dedicated
                  // Mobile Workspace Sheet button is present, Files / Changes / Info live in that sheet instead.)
                  ...(!dockable && !hasMobileWbSheet && files?.open
                    ? [{ label: t('files.title'), icon: <FolderOpen size={16} />, onSelect: () => files.open!('.') }]
                    : []),
                  ...(!dockable && !hasMobileWbSheet && convo.of && convo.status === 'ready'
                    ? [{ label: t('dock.changes'), icon: <GitCompareArrows size={16} />, onSelect: () => setGitChanges({ against: 'work' }) }]
                    : []),
                  ...(convo.of && convo.status === 'ready' && !hasMobileWbSheet && (dockable || !cardBtn.current?.offsetParent)
                    ? [{
                        label: t('card.open'),
                        icon: <Info size={16} />,
                        onSelect: () => {
                          if (dockable) {
                            setChanges(null)
                            setSubs(null)
                            setBgCmd(null)
                            setDockTab('info')
                            setDockOpen(true)
                          } else {
                            setCard(cardMode())
                          }
                        },
                      }]
                    : []),
                  ...mainMore.map((m, i) => (i === 0 ? { ...m, separator: true } : m)),
                  ...(subItems.length > 0 ? [{ label: t('menu.moreSub'), icon: <MoreHorizontal size={16} />, separator: true, submenu: subItems }] : []),
                  ...dangerMore.map((m, i) => (i === 0 ? { ...m, separator: true } : m)),
                ]
              }}
              button={(open, toggle) => (
                <button type="button" className="icon-btn convo-bar-more" aria-expanded={open} onClick={toggle} aria-label={t('common.more')} title={t('common.more')}>
                  <MoreVertical size={16} strokeWidth={1.75} />
                </button>
              )}
            />
          )}
        </div>
      )}
      {workerAutoCloseBanner}
      {!hideDesktopLineage && (() => {
        const parentItem = lineageParent
        const childItems = lineageChildren
        if (!parentItem && !childItems.length) return null
        const activeSplitKey = lineageBar?.splitKey
        // In split mode, omit redundant lineage chrome when the other pane already
        // displays the sole related agent (e.g. parent on left, only child on right).
        if (splitShown && !parentItem && childItems.length === 1 && activeSplitKey === childItems[0].key) return null
        if (!side && parentItem && activeSplitKey === parentItem.key && !childItems.length) return null
        const splitIsChild = !!activeSplitKey && childItems.some((c) => c.key === activeSplitKey)
        return (
          <div className="convo-lineage-bar" aria-label={t('convo.lineage.childrenLabel')}>
            {parentItem && (
              <button
                type="button"
                className={'convo-lineage-chip is-parent' + (activeSplitKey === parentItem.key ? ' is-split-active' : '')}
                title={t('convo.lineage.parentChip', { name: parentItem.title })}
                onClick={() => parentItem.onPick()}
              >
                <ArrowUp size={12} aria-hidden="true" />
                <span className="convo-lineage-chip-text">{parentItem.title}</span>
              </button>
            )}
            {childItems.length > 0 && (
              <>
                <span className="convo-lineage-label">
                  <GitFork size={12} aria-hidden="true" />
                  <span>{t('convo.lineage.childrenLabel')}</span>
                </span>
                {childItems.map((c) => {
                  const isSplitHere = activeSplitKey === c.key
                  return (
                    <button
                      key={c.key}
                      type="button"
                      className={'convo-lineage-chip is-' + c.status + (isSplitHere ? ' is-split-active' : '')}
                      title={[c.title, c.where].filter(Boolean).join('\n')}
                      onClick={() => (splitIsChild && lineageBar?.onSplitChild ? lineageBar.onSplitChild(c.key) : c.onPick())}
                    >
                      <span className={'convo-lineage-dot is-' + c.status} aria-hidden="true" />
                      <span className="convo-lineage-chip-text">{c.title}</span>
                    </button>
                  )
                })}
              </>
            )}
            {decoupledParentChildLabel && (
              <span
                className={
                  'convo-lineage-decoupled' +
                  (parentChildSummary?.blockedCount ? ' is-blocked' : ' is-working')
                }
                title={decoupledParentChildLabel}
              >
                <span
                  className={
                    'convo-lineage-dot' +
                    (parentChildSummary?.blockedCount ? ' is-blocked' : ' is-working')
                  }
                  aria-hidden="true"
                />
                <span className="convo-lineage-decoupled-text">{decoupledParentChildLabel}</span>
              </span>
            )}
            {(canSplitNow || lineageBar?.onNewSubagent) && (
              <span className="convo-lineage-actions">
                {canSplitNow && !splitShown && childItems.length > 0 && preferredChild && lineageBar?.onSplitChild && (
                  <button
                    type="button"
                    className="convo-lineage-btn"
                    title={t('convo.split.withSub')}
                    onClick={() => lineageBar.onSplitChild?.(preferredChild.key)}
                  >
                    <Columns2 size={13} aria-hidden="true" />
                    <span>{t('convo.split.withSub')}</span>
                  </button>
                )}
                {canSplitNow && !splitShown && !childItems.length && parentItem && lineageBar?.onSplitWithParent && (
                  <button
                    type="button"
                    className="convo-lineage-btn"
                    title={t('convo.split.withParent')}
                    onClick={() => lineageBar.onSplitWithParent?.()}
                  >
                    <Columns2 size={13} aria-hidden="true" />
                    <span>{t('convo.split.withParent')}</span>
                  </button>
                )}
                {lineageBar?.onNewSubagent && (
                  <button
                    type="button"
                    className="convo-lineage-btn is-icon"
                    aria-label={t('convo.lineage.newSubagent')}
                    title={t('convo.lineage.newSubagent')}
                    onClick={() => lineageBar.onNewSubagent?.()}
                  >
                    <Plus size={13} aria-hidden="true" />
                  </button>
                )}
              </span>
            )}
          </div>
        )
      })()}
      {(() => {
        if (!side || !rows.length || !waitingOthers.length) return null
        const first = waitingOthers[0]
        const headline = waitingOthers.length === 1 ? t('herdr.waitingOne') : t('herdr.waiting', { n: waitingOthers.length })
        const target = waitingBannerTarget(first, rows)
        const ariaLabel = target.where
          ? t('convo.otherWaiting.aria', { count: headline, title: first.title, where: target.where })
          : `${headline}: ${first.title}`
        return (
          <button
            type="button"
            className="convo-other-waiting"
            aria-label={ariaLabel}
            onClick={() => first.onPick()}
          >
            <span className="convo-other-waiting-ic" aria-hidden="true">
              <Bell size={14} strokeWidth={1.9} />
            </span>
            <span className="convo-other-waiting-label">{headline}</span>
            <span className="convo-other-waiting-title" title={target.where ? `${first.title} · ${target.where}` : first.title}>
              {target.displayTitle}
            </span>
            <span className="convo-other-waiting-act" aria-hidden="true">
              {t('convo.otherWaiting.jump')}
            </span>
          </button>
        )
      })()}
      {(() => {
        const effectiveConvo =
          isMobileWb && !termShown && waitingChildren.length > 0 && convo.waitingSubagents?.length
            ? { ...convo, waitingSubagents: filterUncoveredWaitingSubagents(convo.waitingSubagents, waitingChildren) }
            : convo
        return ((convo) => (
          <>
            {(() => {
              const waitingSubs = convo.waitingSubagents
              if (!waitingSubs || waitingSubs.length === 0) return null
              const first = waitingSubs[0]
              const headline =
                waitingSubs.length === 1
                  ? t('convo.subagentWaitingOne')
                  : t('convo.subagentWaiting', { n: waitingSubs.length })
              const subTitle = (first.title || first.agent_name || first.id.slice(0, 8)).trim()
              const hasPane = Boolean(first.session_id && first.pane)
              const actionLabel = hasPane ? t('convo.subagentWaiting.openSubagent') : t('convo.subagentWaiting.openTerminal')
              const handleAction = () => {
                if (hasPane && onOpenSubagentPane) {
                  onOpenSubagentPane(first.session_id!, first.pane!)
                } else {
                  switchToTerminal()
                }
              }
              return (
                <div className="convo-subagent-waiting" role="status" data-subagent-waiting-mode={hasPane ? 'pane' : 'terminal'}>
                  <span className="convo-other-waiting-ic" aria-hidden="true">
                    <Bell size={14} strokeWidth={1.9} />
                  </span>
                  <span className="convo-other-waiting-label">{headline}</span>
                  {subTitle && (
                    <span className="convo-other-waiting-title" title={subTitle}>
                      {subTitle}
                    </span>
                  )}
                  <button type="button" className="convo-subagent-waiting-act" onClick={handleAction}>
                    {actionLabel}
                  </button>
                </div>
              )
            })()}
          </>
        ))(effectiveConvo)
      })()}
      {(() => {
        if (!agyQuotaOf) return null
        if (pendingAutoRestart && pendingAutoRestart.key === agyQuotaKey) {
          return (
            <div className="convo-agy-acct-banner is-queued" role="status">
              <span className="convo-agy-acct-ic" aria-hidden="true">
                <RotateCw size={14} className={agyRestarting ? 'spin' : undefined} />
              </span>
              <span className="convo-agy-acct-text">
                {t('convo.agyAcct.queuedBanner', { next: pendingAutoRestart.targetAccount || agyHostAccount })}
              </span>
              <span className="convo-agy-acct-acts">
                <button
                  type="button"
                  className="convo-agy-acct-btn is-subtle"
                  disabled={agyRestarting}
                  onClick={() => setPendingAutoRestart(null)}
                >
                  {t('convo.agyAcct.cancelQueue')}
                </button>
              </span>
            </div>
          )
        }
        if (!agyShowBanner || (agyDismissKey && dismissedAgyMismatches.has(agyDismissKey))) return null
        const dismissNow = () => {
          if (!agyDismissKey) return
          setDismissedAgyMismatches((prev) => {
            const next = new Set(prev)
            next.add(agyDismissKey)
            return next
          })
        }
        if (agyHostSignedOut) {
          return (
            <div className="convo-agy-acct-banner is-signed-out" role="status">
              <span className="convo-agy-acct-ic" aria-hidden="true">
                <TriangleAlert size={14} strokeWidth={1.9} />
              </span>
              <span className="convo-agy-acct-text">
                {agySessionAccount
                  ? t('convo.agyAcct.signedOut', { old: agySessionAccount })
                  : t('convo.agyAcct.signedOutBare')}
              </span>
              <span className="convo-agy-acct-acts">
                <button type="button" className="convo-agy-acct-btn is-subtle" onClick={dismissNow}>
                  {t('convo.agyAcct.gotIt')}
                </button>
              </span>
            </div>
          )
        }
        if (!agyHostAccount) return null
        return (
          <div className="convo-agy-acct-banner" role="status">
            <span className="convo-agy-acct-ic" aria-hidden="true">
              <TriangleAlert size={14} strokeWidth={1.9} />
            </span>
            <span className="convo-agy-acct-text">
              {agyPreLogin && !agyMismatch
                ? t('convo.agyAcct.preLogin', { host: agyHostAccount })
                : t('convo.agyAcct.switched', { old: agySessionAccount || '—', next: agyHostAccount })}
            </span>
            <span className="convo-agy-acct-acts">
              <button
                type="button"
                className="convo-agy-acct-btn is-primary"
                disabled={agyRestarting}
                aria-busy={agyRestarting || undefined}
                onClick={() => void triggerAgyAccountRestart({ requireIdle: true })}
              >
                {agyRestarting ? t('convo.agyAcct.restarting') : t('convo.agyAcct.restartSwitch')}
              </button>
              <button
                type="button"
                className="convo-agy-acct-btn is-dismiss"
                disabled={agyRestarting}
                onClick={dismissNow}
                aria-label={t('convo.agyAcct.dismissSwitch')}
                title={t('convo.agyAcct.dismissSwitch')}
              >
                <span>{t('convo.agyAcct.dismissSwitch')}</span>
                <X size={12} aria-hidden="true" />
              </button>
            </span>
          </div>
        )
      })()}
      {!readOnly && agyBusyModal && (
        <LazyDialogSlot
          reset={LazyAgyBusyRestartDialog.reset}
          onError={(err) => {
            toast(errorText(err), true)
            setAgyBusyModal(null)
          }}
        >
          <LazyAgyBusyRestartDialog
            extra={agyBusyModal.extra}
            targetAccount={agyBusyModal.targetAccount}
            restartSharedServer={agyBusyModal.restartSharedServer}
            restarting={agyRestarting}
            onToggleRestartShared={(checked) =>
              setAgyBusyModal((cur) => (cur ? { ...cur, restartSharedServer: checked } : null))
            }
            onWaitIdle={() => {
              if (agyQuotaKey) {
                setPendingAutoRestart({
                  key: agyQuotaKey,
                  targetAccount: agyBusyModal.targetAccount,
                  expectedHostAccount: (agyHostAccount || agyBusyModal.targetAccount).trim(),
                  restartSharedServer: Boolean(agyBusyModal.extra.shared_server && agyBusyModal.restartSharedServer),
                })
              }
              setAgyBusyModal(null)
            }}
            onForceRestart={() =>
              void triggerAgyAccountRestart({
                requireIdle: false,
                restartSharedServer: agyBusyModal.extra.shared_server ? agyBusyModal.restartSharedServer : undefined,
                targetAccountOverride: agyBusyModal.targetAccount,
              })
            }
            onClose={() => setAgyBusyModal(null)}
          />
        </LazyDialogSlot>
      )}
      {card && sessionCardData && (
        <LazyDialogSlot
          reset={LazySessionCard.reset}
          onError={(err) => {
            toast(errorText(err), true)
            setCard('')
          }}
        >
          <LazySessionCard
            data={sessionCardData}
            acts={sessionCardActs}
            quota={sessionCardQuota}
            anchor={card === 'pop' ? cardBtn.current : null}
            sheet={card === 'sheet'}
            onClose={() => setCard('')}
          />
        </LazyDialogSlot>
      )}
      {wbSheetOpen && isMobileWb && !dockable && sessionCardData && convo.of && (
        <LazyDialogSlot
          reset={LazyMobileWorkspaceSheet.reset}
          onError={(err) => {
            toast(errorText(err), true)
            setWbSheetOpen(false)
          }}
        >
          <LazyMobileWorkspaceSheet
            data={sessionCardData}
            acts={sessionCardActs}
            quota={mobileWbSheetQuota}
            changedCount={passiveMobileGitCount}
            onOpenChanges={() => setGitChanges({ against: 'work' })}
            onOpenFiles={files?.open ? () => files.open!('.') : undefined}
            onOpenSubscriptions={() => openSettingsModal('subscriptions')}
            onGitInfo={handleMobileWbGitInfo}
            onClose={() => setWbSheetOpen(false)}
            returnFocus={() => wbSheetBtn.current}
          />
        </LazyDialogSlot>
      )}
      {bgSheetOpen && (
        <LazyDialogSlot
          reset={LazyBgTasksSheetDialog.reset}
          onError={(err) => {
            toast(errorText(err), true)
            setBgSheet(false)
          }}
        >
          <LazyBgTasksSheetDialog
            title={t('convo.bgListTitle')}
            listKey={convo.of ?? ''}
            live={bgSummary.live}
            ended={bgSummary.ended}
            overflowCount={bgOverflowCount}
            openTaskIds={openTaskIds}
            parentAgent={convoAgent}
            onOpen={openBgTask}
            onClose={() => setBgSheet(false)}
          />
        </LazyDialogSlot>
      )}
      {gitChanges && convo.of && (
        <LazyChangesView
          sid={convo.of.split(' ')[0]}
          pane={convo.of.split(' ')[1] || convo.bind?.pane || ''}
          base={gitChanges.base}
          start={gitChanges.against}
          acts={files ? { view: (p) => files.view(p), open: files.open } : undefined}
          review={review}
          onClose={() => setGitChanges(null)}
        />
      )}
      {/* (Over this page only while it is the one shown: not over a terminal's tab gone to — kept, and shown again on coming back.) */}
      {btwShown && btwShown === sideIdent && sideBind && convo.of && active && (
        <LazySideQuestion
          key={sideIdent}
          sid={convo.of.split(' ')[0]}
          bind={{ pane: sideBind.pane, pid: sideBind.pid, start: sideBind.start, session: sideBind.session }}
          model={convo.meta?.model}
          onClose={() => {
            setBtwShown('')
            requestAnimationFrame(() => (root.current?.querySelector<HTMLElement>('.convo-runs-side') ?? root.current?.querySelector<HTMLElement>('.convo-bar-more'))?.focus()) // (on the workbench: the header's menu, where it was asked from)
          }}
        />
      )}
      {keysShown && (
        <PageKeysHelp
          side={!!side}
          onClose={() => {
            const from = keysShown
            setKeysShown('')
            if (from === 'menu') requestAnimationFrame(() => root.current?.querySelector<HTMLElement>('.convo-bar-more')?.focus())
          }}
        />
      )}
      {!(side && rows.length > 0) && !sideShown && waitingOthers.length > 0 && (
        // (Another agent waits: one tap to it, where the list is not in view.)
        <button type="button" className="convo-nudge" onClick={() => waitingOthers[0].onPick()}>
          <span className="convo-nudge-text">
            {waitingOthers.length > 1
              ? t('convo.othersWaitingMany', { n: waitingOthers.length, m: waitingOthers.length - 1, title: waitingOthers[0].title })
              : t('convo.othersWaitingOne', { title: waitingOthers[0].title })}
          </span>
          <ChevronRight size={15} aria-hidden="true" />
        </button>
      )}
      {hostReconnect && (
        <ReconnectBanner
          attempt={hostReconnect.attempt}
          nextRetryAt={hostReconnect.nextRetryAt}
          onRetryNow={hostReconnect.onRetryNow}
          onEndSession={hostReconnect.onEndSession}
        />
      )}
      {/* (A phone: its header has no room to say it — what is shown is of then, not now. The
          desktop's header says "not updating · last …" already: workbench 11-23.) */}
      {!hostReconnect && convo.failing && convo.status === 'ready' && (
        <p className="convo-offline" role="status">
          <TriangleAlert size={14} aria-hidden="true" />
          {t('convo.offline', { time: clockMs(convo.okAt) })}
        </p>
      )}
      {/* (Its terminal shown in its place: the thread kept under it, unseen — where it was read to stays —; the dock
          below, the composer and the live screens it may hold, not there at all while the terminal is in front: one
          connection to the pane, the terminal's. Once opened, the main terminal stays mounted in .convo-body so its
          height never changes across Ctrl+` toggles and switching back is instant without reconnecting.) */}
      <div className={'convo-body' + (termShown ? ' is-term' : '')}>
      <div className="convo-scroll-wrap">
        <div className="convo-scroll" ref={box}>
          <div className="convo-col" ref={col}>
            <PeerCtx.Provider value={peerCtx}>
              <AgySwitchCtx.Provider value={agySwitchCtx}>
                <ShowTerminal.Provider value={onShowTerminal}>
                  <OpenSub.Provider value={openSub}>
                    <ConvoLinkOpenContext.Provider value={convoLinkCtx}>
                    <SubSummaryCtx.Provider value={subSummaryCtx}>
                      <WaitSince.Provider value={agent?.status === 'blocked' ? agent.since : awaitingApproval ? awaitingApprovalSince : undefined}>
                        <RunbarShown.Provider value={showRunbar}>
                          <WorkStepCtx.Provider value={workStepCtx}>
                            <TurnLive.Provider value={turnLive}>{body}</TurnLive.Provider>
                          </WorkStepCtx.Provider>
                        </RunbarShown.Provider>
                      </WaitSince.Provider>
                    </SubSummaryCtx.Provider>
                    </ConvoLinkOpenContext.Provider>
                  </OpenSub.Provider>
                </ShowTerminal.Provider>
              </AgySwitchCtx.Provider>
            </PeerCtx.Provider>
          </div>
        </div>
        {railTurns.length >= RAIL_MIN && convo.status === 'ready' && <ConvoRail turns={railTurns} at={railAt} onGo={goTurn} />}
        {away && convo.status === 'ready' && !isStandaloneEmptyState && (
          <div className={'convo-jump' + (scrolling ? ' is-moving' : '')} role="group" aria-label={t('convo.jump')}>
            <button type="button" className="icon-btn" onClick={() => jump(-1)} aria-label={t('convo.jumpPrev')} title={t('convo.jumpPrev') + (isTouchOnly ? '' : ' ([)')}>
              <ChevronUp size={16} aria-hidden="true" />
            </button>
            <button type="button" className="icon-btn" onClick={() => jump(1)} aria-label={t('convo.jumpNext')} title={t('convo.jumpNext') + (isTouchOnly ? '' : ' (])')}>
              <ChevronDown size={16} aria-hidden="true" />
            </button>
          </div>
        )}
        {farUnread && convo.status === 'ready' && (
          <button
            type="button"
            className="convo-latest convo-to-unread"
            onClick={() => {
              setFarUnread(false)
              requestUnreadJump({ auto: false })
            }}
          >
            <ArrowUp size={15} aria-hidden="true" />
            {t('convo.toUnread')}
          </button>
        )}
      </div>
      {(() => {
        const showTasks = !termShown && convo.status === 'ready' && hasVisibleTasks(convo.tasks)
        const isAgy = convo.bind?.agent === 'agy'
        const isAgyPausedQueue = isAgy && (agent?.status === 'idle' || agent?.status === 'done')
        const hasAgyNoLogQueue = isAgy && convo.status === 'none' && (convo.queued?.length ?? 0) > 0
        const showQueue =
          !termShown &&
          (convo.status === 'ready' || hasAgyNoLogQueue) &&
          shouldShowConvoQueue({
            convoStatus: convo.status,
            agentKind: convo.bind?.agent,
            agentStatus: agent?.status,
            agentExited: agent?.exited,
            queuedCount: convo.queued?.length ?? 0,
            queueHandoffActive,
          })
        const showWaiting = !termShown && !!(waits && !ask && convo.status === 'ready')
        const showWaitingChildren = !termShown && (waitingChildren.length > 0 || (runningChildren.length > 0 && !dictationActive))
        const hasScrollStrips = !termShown && (showTasks || showRunning || showQueue)
        const stripCount = termShown
          ? 0
          : Number(showTasks) +
            Number(showRunning) +
            Number(showQueue) +
            Number(showWaiting) +
            Number(showWaitingChildren) +
            Number(!!sendError) +
            Number(!!model?.switchError)
        const availH = paneH || (typeof window !== 'undefined' ? window.innerHeight : 900)
        const availW = paneW || (typeof window !== 'undefined' ? window.innerWidth : 1024)
        const compactStrips = !termShown && shouldCompactDockStrips(stripCount, availH, availW)
        const toggleStrip = (id: 'tasks' | 'running' | 'queue' | 'subwait') => (next: boolean) =>
          setOpenStrip(next ? id : null)
        return (
      <div
        className={'convo-dock' + (compactStrips ? ' has-tight-strips' : '')}
        hidden={termShown || undefined}
        style={termShown ? { display: 'none' } : undefined}
        inert={termShown || undefined}
        aria-hidden={termShown || undefined}
      >
        {!termShown && away && convo.status === 'ready' && !isStandaloneEmptyState && (
          <div className="convo-latest-row">
            <button
              type="button"
              className="convo-latest is-docked"
              onClick={() => {
                const el = box.current
                if (!el) return
                // (Following again: the end is glided to, not jumped to, on the way.)
                upAfterOlder.current = null
                pendingGoToRef.current = null
                pendingLandRef.current = null
                stuck.current = true
                const alreadyAtBottom = el.scrollHeight - el.scrollTop - el.clientHeight < BOTTOM_COLLAPSE_DIST_PX
                const smooth = !alreadyAtBottom && !matchMedia('(prefers-reduced-motion: reduce)').matches
                did.current.glide = smooth
                preserveWindowFloor()
                setAway(false)
                el.scrollTo({ top: el.scrollHeight, behavior: smooth ? 'smooth' : 'auto' })
                scheduleBottomCollapse()
              }}
            >
              <ArrowDown size={15} aria-hidden="true" />
              {t('convo.latest')}
            </button>
          </div>
        )}
        {hasScrollStrips && (
          <DockStripsStack compact={compactStrips}>
            {showTasks && convo.tasks && (
              <Tasks
                tasks={convo.tasks}
                fold={!!ask || compactStrips}
                activeWorking={working || convo.agentStatus === 'busy'}
                open={compactStrips ? openStrip === 'tasks' : undefined}
                onOpenChange={compactStrips ? toggleStrip('tasks') : undefined}
              />
            )}
            {showRunning && (
              <RunningWork
                scanOf={active && supportsSubScan(convo.bind?.agent) ? convo.of : undefined}
                agent={convoAgent}
                items={runningItems}
                waiting={waitingOn}
                openCmd={openCmd}
                openSub={openSub}
                subsOk={subsOk}
                open={compactStrips ? openStrip === 'running' : undefined}
                onOpenChange={compactStrips ? toggleStrip('running') : undefined}
              />
            )}
            {/* (Not of one at rest, which would have taken them in: not when its state is not known.) */}
            {showQueue && convo.queued && (
              <PeerCtx.Provider value={peerCtx}>
                <Queue
                  items={convo.queued}
                  compact={compactStrips}
                  paused={isAgyPausedQueue}
                  open={compactStrips ? openStrip === 'queue' : undefined}
                  onOpenChange={compactStrips ? toggleStrip('queue') : undefined}
                  onSendNow={working && !isAgyPausedQueue ? onSendNow : undefined}
                  said={sendNow}
                  sendNowKey={working && !isAgyPausedQueue ? sendNowKey : undefined}
                />
              </PeerCtx.Provider>
            )}
          </DockStripsStack>
        )}
        {!termShown && convo.status === 'ready' && childReceipts.length > 0 && (
          <section className={'convo-child-receipts' + (receiptsCollapsed ? ' is-collapsed' : '')} aria-label={t('convo.receipts.title')}>
            <div className="convo-child-receipts-head">
              <button
                type="button"
                className="convo-child-receipts-toggle"
                aria-expanded={!receiptsCollapsed}
                onClick={() => setReceiptsCollapsed((v) => !v)}
              >
                <ChevronRight size={13} className={'convo-child-receipts-chev' + (receiptsCollapsed ? '' : ' is-open')} aria-hidden="true" />
                <GitFork size={13} aria-hidden="true" />
                <span className="convo-child-receipts-title">{t('convo.receipts.title')}</span>
                <span className="convo-child-receipts-count">{childReceipts.length}</span>
                <span className="convo-child-receipts-action">
                  {t(receiptsCollapsed ? 'convo.receipts.show' : 'convo.receipts.hide')}
                </span>
              </button>
            </div>
            {!receiptsCollapsed && (
              <div className="convo-child-receipts-list">
                {childReceipts.map((rc) => {
                  const childObj = lineageChildren.find((c) => c.key === rc.key)
                  const text =
                    rc.summary ||
                    t(
                      rc.fallbackKind === 'blocked'
                        ? 'convo.receipts.fallbackBlocked'
                        : rc.fallbackKind === 'working'
                          ? 'convo.receipts.fallbackWorking'
                          : rc.fallbackKind === 'done'
                            ? 'convo.receipts.fallbackDone'
                            : 'convo.receipts.fallbackStarted',
                    )
                  return (
                    <div key={rc.key} className={'convo-child-receipt-row is-' + rc.status}>
                      <span className={'convo-lineage-dot is-' + rc.status} aria-hidden="true" />
                      <span className="convo-child-receipt-main">
                        <span className="convo-child-receipt-name" title={rc.title}>{rc.title}</span>
                        <span className="convo-child-receipt-summary" title={text}>{text}</span>
                      </span>
                      <span className="convo-child-receipt-acts">
                        {canSplitNow && lineageBar?.onSplitChild && (
                          <button
                            type="button"
                            className="convo-child-receipt-btn is-icon"
                            title={t('convo.receipts.split')}
                            aria-label={t('convo.receipts.split')}
                            onClick={() => lineageBar.onSplitChild?.(rc.key)}
                          >
                            <Columns2 size={12} aria-hidden="true" />
                          </button>
                        )}
                        {childObj && (
                          <button
                            type="button"
                            className="convo-child-receipt-btn"
                            onClick={() => childObj.onPick()}
                          >
                            <span>{t('convo.receipts.open')}</span>
                            <ExternalLink size={11} aria-hidden="true" />
                          </button>
                        )}
                      </span>
                    </div>
                  )
                })}
              </div>
            )}
          </section>
        )}
        {!termShown && convo.acpAuthRequired && (
          <div className="convo-acp-auth-card" role="alert">
            <div className="convo-acp-auth-head">
              <TriangleAlert size={16} aria-hidden="true" />
              <strong>{t('convo.acp.authRequiredTitle')}</strong>
            </div>
            <p className="convo-acp-auth-body">
              {acpMode?.canConvert
                ? t('convo.acp.authRequiredBody')
                : t('convo.acp.authManualHint', { host: acpMode?.hostName || 'host' })}
            </p>
            <div className="convo-acp-auth-acts">
              {acpMode?.onRetryAuth && (
                <button
                  type="button"
                  className="btn btn-primary btn-sm"
                  disabled={acpAuthRetrying || !!acpMode.converting}
                  aria-busy={acpAuthRetrying || undefined}
                  onClick={() => {
                    setAcpAuthRetrying(true)
                    void acpMode.onRetryAuth?.().finally(() => setAcpAuthRetrying(false))
                  }}
                >
                  {acpAuthRetrying ? t('common.loading') : t('convo.acp.retryAuth')}
                </button>
              )}
              {acpMode?.onConvert && acpMode.canConvert && (
                <button
                  type="button"
                  className="btn btn-ghost btn-sm"
                  disabled={!!acpMode.converting || acpAuthRetrying}
                  onClick={() => acpMode.onConvert?.(true)}
                >
                  {t('convo.acp.convertForLogin')}
                </button>
              )}
            </div>
          </div>
        )}
        {/* Urgent strips needing user action stay pinned directly above the composer (highest priority). */}
        {showWaiting && (
          // (Where it cannot be answered here: in its terminal.)
          <div className="convo-waiting" role="status">
            <span>{t('convo.waiting', { agent: agentName(convo.bind?.agent ?? agent?.program) })}</span>
            {(!isAcpConvo || onReply || acpMode?.canConvert) && (
              <button type="button" className="btn btn-primary" onClick={onReply ?? effectiveSwitchToTerminal}>
                {t(onReply ? 'convo.answer' : isAcpConvo ? 'convo.acp.convertToTerminal' : 'convo.answerThere')}
              </button>
            )}
          </div>
        )}
        {showWaitingChildren && (
          <WaitingSubagentsBar
            items={waitingChildren}
            runningItems={runningChildren}
            canSplit={canSplitNow}
            onSplit={lineageBar?.onSplitChild}
            onSplitItem={lineageBar?.onSplitChild ? (item) => lineageBar.onSplitChild!(item.key) : undefined}
            suppressedByOverlay={dictationActive}
            open={compactStrips ? openStrip === 'subwait' : undefined}
            onOpenChange={compactStrips ? toggleStrip('subwait') : undefined}
          />
        )}
        {/* Persistent error banners stay outside the scrollable strip stack directly above the composer so opening WaitingSubagentsBar never hides them. */}
        {!termShown && sendError && (
          <div className="convo-model-err-banner convo-send-err-banner" role="alert">
            <span>
              <TriangleAlert size={14} aria-hidden="true" />
              {sendError}
            </span>
            {(sendErrorAction || onClearSendError) && (
              <div className="convo-err-banner-acts">
                {sendErrorAction && (
                  <button
                    type="button"
                    className="link-btn"
                    onClick={() => {
                      onClearSendError?.()
                      sendErrorAction.run()
                    }}
                  >
                    {sendErrorAction.label}
                  </button>
                )}
                {onClearSendError && (
                  <button type="button" className="link-btn" onClick={onClearSendError}>
                    {t('common.close')}
                  </button>
                )}
              </div>
            )}
          </div>
        )}
        {!termShown && model?.switchError && (
          <div className="convo-model-err-banner" role="alert">
            <span>
              <TriangleAlert size={14} aria-hidden="true" />
              {model.switchError}
            </span>
            {model.onClearSwitchError && (
              <button type="button" className="link-btn" onClick={model.onClearSwitchError}>
                {t('common.close')}
              </button>
            )}
          </div>
        )}
        {/* (Asked from the screen: also where its log is not read.) */}
        {!termShown && (convo.status === 'ready' || convo.status === 'none') && ask && (
          <ShowTerminal.Provider value={onShowTerminal}>
            <AskDock>{ask}</AskDock>
          </ShowTerminal.Provider>
        )}
        {showRunbar && (
          <RunningStatusBar
            list={list}
            fallbackStartedAt={lastUser || agent?.since || 0}
            agentSince={agent?.since}
            agent={convoAgent}
            waitingToolName={waitingToolName}
            turnTokens={convo.meta?.turn_out}
          />
        )}
        <ComposerHiddenCtx.Provider value={termShown}>
          <ComposerEnvSlotOf.Provider value={!termShown && !inWb ? setEnvSlot : null}>
            <ComposerSlotOf.Provider value={!termShown ? setModelSlot : null}>{composer}</ComposerSlotOf.Provider>
          </ComposerEnvSlotOf.Provider>
        </ComposerHiddenCtx.Provider>
        {!termShown && !inWb && runsAt(false)}
      </div>
        )
      })()}
      {termKeep.mounted && dockTerminal && convo.of && (
        <div
          className={'convo-termview' + (termKeep.visible ? '' : ' is-hidden')}
          inert={!termKeep.visible}
          aria-hidden={termKeep.visible ? undefined : true}
        >
          <PanelWindow
            key={'main ' + convo.of + ' ' + bindIdent}
            sid={convo.of.split(' ')[0]}
            agent={convo.bind?.agent}
            active={active && termKeep.visible}
            keys={kActive && termKeep.visible}
            visible={active && termKeep.visible}
            press={dockTerminal.press}
            onSettled={dockTerminal.onSettled ?? convo.refresh}
            onInput={dockTerminal.onInput}
            toast={toast}
            live={{
              main: true,
              onFull: dockTerminal.onFull,
              letters: dockTerminal.letters,
              who: convo.bind?.agent === 'claude' ? 'Claude Code' : agentName(convo.bind?.agent),
              // (F6 out of it: to the bar's switch, as the dock's terminal goes to its tabs.)
              onLeave: () => (mainEl.current?.querySelector<HTMLElement>('.convo-viewseg-btn.is-on') ?? mainEl.current?.querySelector<HTMLElement>('.convo-bar-viewtoggle') ?? mainEl.current?.querySelector<HTMLElement>('.convo-bar-more'))?.focus(),
            }}
          />
        </div>
      )}
      {active && turnsShown && convo.of && (
        <LazyDialogSlot
          reset={ConvoTurnsPanel.reset}
          onError={(err) => {
            toast(errorText(err), true)
            setTurnsShown(false)
          }}
        >
          <ConvoTurnsPanel
            of={convo.of}
            gen={convo.gen}
            list={list}
            older={convo.older && !convo.olderCut ? { can: true, busy: convo.loadingOlder } : undefined}
            onOlder={() => convo.loadOlder()}
            onGo={goTo}
            onClose={() => setTurnsShown(false)}
            returnFocus={() => mainEl.current?.querySelector<HTMLElement>('.convo-bar-more') ?? null}
          />
        </LazyDialogSlot>
      )}
      {active && searching && (
        <LazyDialogSlot
          reset={ConvoSearchPanel.reset}
          onError={(err) => {
            toast(errorText(err), true)
            setSearching(false)
          }}
        >
          <ConvoSearchPanel
            list={list}
            of={(convo.of ?? '') + ':' + convo.gen}
            onGo={goTo}
            older={convo.older && !convo.olderCut ? { can: true, busy: convo.loadingOlder } : undefined}
            onOlder={() => convo.loadOlder()}
            onClose={() => setSearching(false)}
            returnFocus={() => mainEl.current?.querySelector<HTMLElement>('.convo-bar-more') ?? null}
          />
        </LazyDialogSlot>
      )}
      </div>
      {/* (The pane the keys go to says its cwd, branch and quota on the status bar — in its terminal view too.) */}
      {inWb && kActive && wbSlot && createPortal(<StatusFacts runsRef={setRunsSlot} of={convo.status === 'ready' ? convo.of : undefined} meta={convo.status === 'ready' ? convo.meta : undefined} bind={convo.status === 'ready' ? convo.bind : undefined} gen={convo.gen} agentStatus={agent?.status} cwd={agent?.cwd} fallbackBranch={fallbackBranch} via={convo.bind?.via} auth={convo.bind?.auth} quota={convo.status === 'ready' ? quotaOf : undefined} onRestartSession={convo.status === 'ready' ? onRestartAgySession : undefined} />, wbSlot)}
      </div>
      {splitShown && splitPane && (
        <>
          <div
            className={'convo-split-grip' + (splitIsCol ? ' is-col' : '')}
            role="separator"
            aria-orientation={splitIsCol ? 'horizontal' : 'vertical'}
            aria-label={t('convo.split.resize')}
            title={t('convo.split.resizeHint')}
            aria-valuenow={Math.round(activeSplitPct)}
            aria-valuemin={25}
            aria-valuemax={75}
            tabIndex={0}
            onPointerDown={(e) => {
              if (e.button !== 0 || splitDrag.current) return
              const span = splitIsCol ? (panesEl.current?.clientHeight ?? 0) : (panesEl.current?.clientWidth ?? 0)
              if (!span) return
              e.preventDefault()
              e.currentTarget.setPointerCapture(e.pointerId)
              splitDrag.current = {
                id: e.pointerId,
                pos: splitIsCol ? e.clientY : e.clientX,
                pct: activeSplitPct,
                span,
                to: activeSplitPct,
                col: splitIsCol,
                frame: 0,
              }
            }}
            onPointerMove={(e) => {
              const d = splitDrag.current
              if (!d || e.pointerId !== d.id) return
              if (e.pointerType === 'mouse' && e.buttons === 0) return endSplitDrag(true)
              const curPos = d.col ? e.clientY : e.clientX
              d.to = clampSplitPct(d.pct + ((curPos - d.pos) / d.span) * 100)
              cancelAnimationFrame(d.frame)
              d.frame = requestAnimationFrame(() => {
                if (mainEl.current) mainEl.current.style.flex = `0 0 ${d.to}%`
              })
            }}
            onPointerUp={(e) => {
              if (splitDrag.current?.id === e.pointerId) endSplitDrag(true)
            }}
            onPointerCancel={(e) => {
              if (splitDrag.current?.id === e.pointerId) endSplitDrag(false)
            }}
            onLostPointerCapture={(e) => {
              if (splitDrag.current?.id === e.pointerId) endSplitDrag(true)
            }}
            onDoubleClick={() => keepSplitPct(50, splitIsCol)}
            onKeyDown={(e) => {
              const step = e.shiftKey ? 10 : 4
              if ((splitIsCol && e.key === 'ArrowUp') || (!splitIsCol && e.key === 'ArrowLeft')) keepSplitPct(activeSplitPct - step, splitIsCol)
              else if ((splitIsCol && e.key === 'ArrowDown') || (!splitIsCol && e.key === 'ArrowRight')) keepSplitPct(activeSplitPct + step, splitIsCol)
              else if (e.key === 'Home') keepSplitPct(25, splitIsCol)
              else if (e.key === 'End') keepSplitPct(75, splitIsCol)
              else return
              e.preventDefault()
            }}
          >
            <span className="convo-split-handle" aria-hidden="true" />
          </div>
          <div
            className={'convo-split-pane' + (splitIsCol ? ' is-col' : '') + (splitPane.focused === 'secondary' ? ' is-focused' : '')}
            onPointerDownCapture={() => splitPane.onFocus('secondary')}
            onFocusCapture={() => splitPane.onFocus('secondary')}
          >
            {splitPane.node}
          </div>
        </>
      )}
      </div>
      {changes && shownEdits && <ChangesPanel key={changes.key} edits={shownEdits} focus={changes.path} onClose={unshow} active={active} onCopy={copy} />}
      {subs && subs.length > 0 && convo.of && (
        // (A subagent's messages are not the session's turns: no fork or rewind from them.)
        <PeerCtx.Provider value={peerCtx}>
        <ForkAtOf.Provider value={undefined}>
        <RewindAtOf.Provider value={undefined}>
        <SubPanel
          key={(subs[subs.length - 1].cli ?? '') + ':' + subs[subs.length - 1].agent}
          of={convo.of}
          sub={subs[subs.length - 1]}
          parentAgent={convoAgent}
          depth={subs.length}
          ancestors={[
            ...(convo.bind?.session ? [convo.bind.session.toLowerCase()] : []),
            ...subs.map((x) => x.agent.toLowerCase()),
          ]}
          live={(a) => runningItems.some((r) => r.kind === 'agent' && r.id === a) || !!agent?.tasks?.some((x) => x.kind === 'agent' && x.id === a) /* (one whose sending is before what the view read of its log: as the side list has it — review of 11-25) */}
          nav={subs.length === 1 ? workNav(subs[0].agent) : undefined}
          onOpen={(s) => setSubs((cur) => advanceSubagentTrail(cur, s, convo.bind?.session))}
          onBack={() => setSubs((cur) => (cur && cur.length > 1 ? cur.slice(0, -1) : null))}
          onClose={() => setSubs(null)}
          active={active}
          copy={copy}
          renderAsk={renderSubAsk}
        />
        </RewindAtOf.Provider>
        </ForkAtOf.Provider>
        </PeerCtx.Provider>
      )}
      {/* (Kept when the command ends — gone from the list — saying so, its output still there: review 1ad2c3d.) */}
      {bgCmd && convo.of && (() => {
        const resolved = resolveBgCmdPanel({
          bgCmd,
          running: convo.running,
          endedCmds: convo.endedCmds,
          hostCmds,
          agentTasks: agent?.tasks,
          entries: convo.entries,
          sessionCwd: agent?.cwd ?? currentRow?.projectKey,
        })
        return (
          <ForkAtOf.Provider value={undefined}>
          <RewindAtOf.Provider value={undefined}>
          <BgPanel
            key={bgCmd.id}
            of={convo.of}
            r={resolved.item}
            gone={resolved.gone}
            logOut={resolved.logOut}
            exitInfo={resolved.exitInfo}
            cwd={resolved.cwd}
            redirectFiles={resolved.redirectFiles}
            nav={workNav(resolved.item.id) ?? workNav(bgCmd.id)}
            onClose={() => setBgCmd(null)}
            active={active}
          />
          </RewindAtOf.Provider>
          </ForkAtOf.Provider>
        )
      })()}
      {/* (The dock in the panels' slot: put aside while one of them is open.) */}
      {dockable && dockOpen && convo.of && convo.status === 'ready' && !(changes && shownEdits) && !subs?.length && !bgCmd && (() => {
        const dockOverNow =
          splitShown ||
          viewW < 1120 ||
          (paneW > 0 ? paneW - dockW < DOCK_THREAD : viewW - (sideShown ? sideWidth : 0) - dockW < DOCK_THREAD)
        const dockExpandedNow = dockBig ? (paneW > 0 ? paneW : viewW - (sideShown ? sideWidth : 0)) : 0
        return (
          <>
            {(dockOverNow || dockExpandedNow > 0) && (
              <div className="convo-tray-scrim" aria-hidden="true" onClick={requestCloseDock} />
            )}
            <LazyDock
              of={convo.of}
              ident={bindIdent}
              pane={convo.of.split(' ')[1] || convo.bind?.pane || ''}
              hostId={agent?.hostId}
              tab={dockTab}
              onTab={setDockTab}
              info={sessionCardData ? { data: sessionCardData, acts: sessionCardActs, quota: dockCardQuota } : undefined}
              turnEdits={dockTurnEdits}
              terminal={
                dockTerminal
                  ? {
                      can: dockTerminal.can,
                      agent: convo.bind?.agent,
                      who: convo.bind?.agent === 'claude' ? 'Claude Code' : agentName(convo.bind?.agent),
                      letters: dockTerminal.letters,
                      press: dockTerminal.press,
                      onSettled: dockTerminal.onSettled ?? convo.refresh,
                      onInput: dockTerminal.onInput,
                      onFull: dockTerminal.onFull,
                    }
                  : undefined
              }
              start={dockStart}
              ask={filesAsk}
              onInsert={(p) => dockSink?.insert(p)}
              onQuoteSelection={onDraft}
              acts={files ? { view: (p) => files.view(p), open: files.open } : undefined}
              review={review}
              over={dockOverNow}
              expanded={dockExpandedNow}
              canExpand={(paneW > 0 ? paneW : viewW - (sideShown ? sideWidth : 0)) > dockW + 80}
              onExpand={setDockBig}
              width={dockW}
              onWidth={setDockW}
              onClose={requestCloseDock}
              onUploadingChange={setDockUploads}
              active={active}
            />
          </>
        )
      })()}
      {confirmCloseDock && dockUploads > 0 && (
        <Confirm
          title={t('files.leaveTitle')}
          body={dockUploads === 1 ? t('files.leaveBodyOne') : t('files.leaveBody', { n: dockUploads })}
          confirm={t('files.leaveConfirm')}
          danger
          onClose={() => setConfirmCloseDock(false)}
          onConfirm={closeDockNow}
        />
      )}
      </div>
      {picking && side && <Picker rows={rows} onClose={unpick} searchFirst={picking === 'search'} trigger={pickerState} portalHost={root.current?.closest<HTMLElement>('.agents-chat') ?? null} showHintBanner={!sideShown} openTaskIds={openTaskIds} />}
    </div>
    </FileLinkOf.Provider>
    </CodeSpanOf.Provider>
    </CopyOf.Provider>
    </FileActsOf.Provider>
    </RewindAtOf.Provider>
    </ForkAtOf.Provider>
    </ClaudeBangOf.Provider>
    </OpenAllOf.Provider>
    </ConvoActiveOf.Provider>
  )
}

// What the person sent while the agent works, not taken in yet: over the
// composer, with Claude Code's "send now" (which stops the step under way).
// What the agent set going and left to itself: a command in the
// background, a subagent on its own. It stays here until the agent is told
// it has ended.
// The question over the composer, scrolled in itself where the screen is
// short (a small phone): where more of it is below, its foot fades out, so
// that it is not taken for cut off (not while it is being typed in: what
// is typed, at its foot with the keyboard up, is not faded).
function AskDock({ children }: { children: ReactNode }) {
  const ref = useRef<HTMLDivElement>(null)
  const [more, setMore] = useState(false)
  useEffect(() => {
    const el = ref.current
    if (!el) return
    const look = () => setMore(el.scrollHeight - el.scrollTop - el.clientHeight > 2)
    look()
    el.addEventListener('scroll', look, { passive: true })
    const ro = new ResizeObserver(look)
    // (What is in it is watched as it grows; a question answered gives way
    // to another, then that one is.)
    const watch = () => {
      ro.disconnect()
      ro.observe(el)
      for (const c of el.children) ro.observe(c)
      look()
    }
    watch()
    const mo = new MutationObserver(watch)
    mo.observe(el, { childList: true })
    let rafId = 0
    let settleTimer: number | undefined
    const keepFocusedVisible = (node?: EventTarget | null) => {
      if (window.innerWidth >= 760) return
      const active = node instanceof HTMLElement ? node : document.activeElement instanceof HTMLElement ? document.activeElement : null
      if (!active || !el.contains(active)) return
      if (active.tagName !== 'INPUT' && active.tagName !== 'TEXTAREA') return
      cancelAnimationFrame(rafId)
      if (settleTimer !== undefined) window.clearTimeout(settleTimer)
      const reveal = () => {
        if (!active.isConnected || !el.contains(active)) return
        active.scrollIntoView({ block: 'nearest' })
        look()
      }
      rafId = requestAnimationFrame(reveal)
      settleTimer = window.setTimeout(reveal, 120)
    }
    const onFocusIn = (e: FocusEvent) => keepFocusedVisible(e.target)
    const onViewportResize = () => keepFocusedVisible(document.activeElement)
    el.addEventListener('focusin', onFocusIn)
    window.addEventListener('resize', onViewportResize)
    const vv = window.visualViewport
    vv?.addEventListener('resize', onViewportResize)
    return () => {
      cancelAnimationFrame(rafId)
      if (settleTimer !== undefined) window.clearTimeout(settleTimer)
      el.removeEventListener('scroll', look)
      el.removeEventListener('focusin', onFocusIn)
      window.removeEventListener('resize', onViewportResize)
      vv?.removeEventListener('resize', onViewportResize)
      ro.disconnect()
      mo.disconnect()
    }
  }, [])
  return (
    <div className={'convo-dock-ask' + (more ? ' has-more' : '')} ref={ref}>
      {children}
    </div>
  )
}

// Compact single-row status bar above the composer while the agent is working:
// current tool + description (truncatable, tap to view full text), optional
// turn token count, and elapsed wall-clock time. Interrupt stays anchored in
// the composer toolbar.
function RunningStatusBar({
  list,
  fallbackStartedAt,
  agentSince,
  agent,
  waitingToolName,
  turnTokens,
}: {
  list: readonly Item[]
  fallbackStartedAt: number
  agentSince?: number
  agent?: string
  waitingToolName?: string
  turnTokens?: number
}) {
  const mountedAtRef = useRef(Date.now())
  const [expanded, setExpanded] = useState(false)
  const rootRef = useRef<HTMLDivElement>(null)
  const toggleRef = useRef<HTMLButtonElement>(null)
  const detailId = useId()

  const lang = getLang()
  const i18nRev = getI18nRev()
  const info = useMemo(
    () =>
      resolveRunningBarInfo({
        list,
        fallbackStartedAt,
        agentSince,
        agent,
        waitingToolName,
        thinkingLabel: t('convo.live.thinking'),
        workingLabel: t('convo.workingNow'),
        toolDisplayName: (name, tool) => (tool?.stdin ? stdinSaid(tool.stdin).verb : toolRunningVerbLabel(name)),
        thoughtTitleOf: thoughtTitle,
        partTimeOf: (p) => partTime.get(p),
      }),
    [list, fallbackStartedAt, agentSince, agent, waitingToolName, lang, i18nRev],
  )

  const hasDetail = Boolean(info.fullText || info.desc)
  const startedAt = info.startedAt || mountedAtRef.current
  const tokensText = resolveRunningBarTokensText(turnTokens, (n) => t('convo.live.tokens', { n: tokens(n) }))

  useEffect(() => {
    if (!hasDetail && expanded) setExpanded(false)
  }, [hasDetail, expanded])

  useEffect(() => {
    if (!expanded) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault()
        e.stopPropagation()
        setExpanded(false)
        toggleRef.current?.focus()
      }
    }
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  }, [expanded])

  // If the bar unmounts (turn finished) while focus is inside it, move focus to
  // the composer input instead of letting focus drop to document.body.
  useEffect(() => {
    const el = rootRef.current
    return () => {
      if (!el || typeof document === 'undefined') return
      if (document.activeElement && el.contains(document.activeElement)) {
        const dock = el.closest('.convo-dock')
        const input = dock?.querySelector<HTMLElement>('.composer-input')
        if (input && !input.hasAttribute('disabled')) input.focus()
      }
    }
  }, [])

  const fullBody = info.fullText || info.desc

  return (
    <div className={'convo-runbar' + (expanded ? ' is-open' : '')} ref={rootRef} role="region" aria-label={t('convo.runbar.region')}>
      {expanded && fullBody && (
        <div className="convo-runbar-detail" id={detailId}>
          <div className="convo-runbar-detail-head">
            <span className="convo-runbar-detail-title">{info.toolLabel}</span>
            <button
              type="button"
              className="convo-runbar-detail-close"
              aria-label={t('convo.runbar.collapse')}
              onClick={() => {
                setExpanded(false)
                toggleRef.current?.focus()
              }}
            >
              <X size={13} aria-hidden="true" />
            </button>
          </div>
          <pre className="convo-runbar-detail-body">{fullBody}</pre>
        </div>
      )}
      <div className="convo-runbar-row">
        <span className="convo-runbar-dot" aria-hidden="true" />
        {hasDetail ? (
          <button
            ref={toggleRef}
            type="button"
            className="convo-runbar-info"
            aria-expanded={expanded}
            aria-controls={expanded ? detailId : undefined}
            aria-label={expanded ? t('convo.runbar.collapse') : t('convo.runbar.expand')}
            onClick={() => setExpanded((v) => !v)}
          >
            <span className="convo-runbar-text">
              <span className="convo-runbar-tool">{info.toolLabel}</span>
              {info.desc && (
                <>
                  <span className="convo-runbar-sep" aria-hidden="true">{t('convo.runbar.sep')}</span>
                  <span className="convo-runbar-desc">{info.desc}</span>
                </>
              )}
            </span>
          </button>
        ) : (
          <span className="convo-runbar-info is-plain">
            <span className="convo-runbar-text">
              <span className="convo-runbar-tool">{info.toolLabel}</span>
            </span>
          </span>
        )}
        <span className="convo-runbar-meta">
          {tokensText && (
            <>
              <span className="convo-runbar-tokens">{tokensText}</span>
              <span className="convo-runbar-meta-sep" aria-hidden="true">·</span>
            </>
          )}
          <RunBarElapsed startedAt={startedAt} />
          {info.queuedCount > 0 && (
            <>
              <span className="convo-runbar-meta-sep" aria-hidden="true">·</span>
              <span
                className="convo-runbar-queued"
                title={t('convo.runbar.queued', { n: info.queuedCount })}
                aria-label={t('convo.runbar.queued', { n: info.queuedCount })}
              >
                <span className="convo-runbar-queued-full">{t('convo.runbar.queued', { n: info.queuedCount })}</span>
                <span className="convo-runbar-queued-short" aria-hidden="true">+{info.queuedCount}</span>
              </span>
            </>
          )}
        </span>
      </div>
    </div>
  )
}

// What a subagent does now, and how much it has in hand, as the list opened says.
const scanNow = (a?: SubScanAgent) => (a?.tool ? (a.tool.done ? t('convo.live.thinking') : liveText(a.tool)) : '')
const scanModel = (a?: SubScanAgent) => (a?.model ? shortModelName(a.model) : '')
const scanTokens = (a?: SubScanAgent) => (a?.tokens ? t('convo.bgTokens', { n: tokens(a.tokens) }) : '')

function RunningWork({ scanOf, agent, items, waiting, openSub, openCmd, subsOk = true, readOnlySubHint, open: openProp, onOpenChange }: { scanOf?: string; agent?: string; items: ConvoRunning[]; waiting?: number; openSub?: (s: Sub) => void; openCmd?: (r: ConvoRunning) => void; subsOk?: boolean; readOnlySubHint?: string; open?: boolean; onOpenChange?: (open: boolean) => void }) {
  const [localOpen, setLocalOpen] = useState(false)
  const controlled = openProp !== undefined
  const open = controlled ? openProp : localOpen
  const setOpen = (next: boolean) => {
    if (!controlled) setLocalOpen(next)
    onOpenChange?.(next)
  }
  // (Those its subagents sent off in turn, known only from their logs — native Claude subagents only.)
  const scan = useSubScan(scanOf, items.some((r) => r.kind === 'agent' && !r.agent), open)
  const nested = scan.filter((a) => (a.depth ?? 1) >= 2)
  const scanned = new Map(scan.map((a) => [a.id, a]))
  const many = items.length > 1 || nested.length > 0
  // (Down to one: opened again later, it starts folded as it did at first.)
  useEffect(() => {
    if (!many) setOpen(false)
  }, [many])
  const first = items[0]
  // One row: what it is (to open, where there is something to open), its
  // figures in one column at the end, what it does now under it (opened).
  const what = (label: string, onOpen: (() => void) | undefined, hint: string, staticHint?: string) =>
    onOpen ? (
      <button type="button" className="convo-running-what" title={hint} onClick={onOpen}>
        {label}
      </button>
    ) : (
      <span className="convo-running-what" title={staticHint || label}>{label}</span>
    )
  const openOf = (r: ConvoRunning) =>
    r.kind === 'agent' && openSub && isSubId(r.id) && (subsOk || !!r.agent)
      ? () => openSub({ agent: r.id, title: r.what, cli: r.agent, since: r.ts ? Date.parse(r.ts) || undefined : undefined })
      : r.kind === 'cmd' && openCmd
        ? () => openCmd(r)
        : undefined
  const hintOf = (r: ConvoRunning) => t(r.kind === 'agent' ? 'sub.open' : 'convo.bgDetails')
  const staticHintOf = (r: ConvoRunning) => (r.kind === 'agent' && !openSub ? readOnlySubHint : undefined)
  const labelOf = (r: ConvoRunning) => r.what || t(r.kind === 'agent' ? 'convo.bgAgent' : 'convo.bgCmd')
  const figures = (a: SubScanAgent | undefined, ts?: string) => [scanModel(a), scanTokens(a), since(ts)].filter(Boolean).join(' · ')
  const toggle = many && (
    <button type="button" className="convo-running-more" aria-expanded={open} onClick={() => setOpen(!open)}>
      <span>{t(open ? 'convo.bgLess' : 'convo.bgAll', { n: items.length + nested.length })}</span>
      {/* (Up: on the composer it opens upwards; turned down once open, the way it shuts.) */}
      <ChevronUp size={14} aria-hidden="true" />
    </button>
  )
  // (Waited on with nothing else going on: said so, here, in place of a line in the thread.)
  const sumText = formatRunningWorkSummary(items, waiting, nested.length, t)
  const sum = (
    <span className="convo-running-sum" role="status" title={sumText}>
      {sumText}
    </span>
  )
  return (
    <div className={'convo-running' + (open ? ' is-open' : '')} data-strip-expanded={open ? '1' : undefined}>
      <div className="convo-running-head">
        <Loader size={14} className="convo-running-spin" aria-hidden="true" />
        {sum}
        {!open && first && (() => {
          const firstProg = first.kind === 'agent' ? (first.agent || agent) : first.agent_hint
          const showFirstIcon =
            (first.kind === 'agent' && (!!first.agent || !!(firstProg && agentMark(firstProg)))) ||
            (first.kind === 'cmd' && !!first.agent_hint)
          return (
            <span className="convo-running-first">
              {showFirstIcon && (
                <span className="convo-running-first-ic" aria-hidden="true">
                  <AgentIcon program={firstProg} size={14} bare />
                </span>
              )}
              {what(labelOf(first), openOf(first), hintOf(first), staticHintOf(first))}
              {first.note && <span className="convo-running-note" title={first.note}>{first.note}</span>}
              <span className="convo-running-since">{since(first.ts)}</span>
            </span>
          )
        })()}
        {toggle}
      </div>
      {/* (Kept while shut, its height to nothing, so that it opens and shuts as a
          drawer does — upwards, from the composer — not in a jump; not to be
          tabbed into while shut.) */}
      {many && (
        <div className={'convo-running-fold' + (open ? ' is-open' : '')} inert={!open}>
        <div className="convo-running-list">
          {items.map((r) => {
            const a = r.agent ? undefined : scanned.get(r.id)
            const isCli = r.kind === 'agent' && !!r.agent
            const rowProg = r.kind === 'agent' ? (r.agent || agent) : r.agent_hint
            const showRowIcon = isCli || (r.kind === 'cmd' && !!r.agent_hint) || (r.kind === 'agent' && !!rowProg && !!agentMark(rowProg))
            return (
              <div key={r.id} className={'convo-running-row' + (isCli ? ' is-cli-agent' : '')} data-bg-cli={isCli ? r.agent : undefined}>
                {showRowIcon && (
                  <span className="convo-running-cli-ic" aria-hidden="true">
                    <AgentIcon program={rowProg} size={14} bare />
                  </span>
                )}
                {what(labelOf(r), openOf(r), hintOf(r), staticHintOf(r))}
                <span className="convo-running-meta">{figures(a, r.ts)}</span>
                {r.note && <span className="convo-running-note" title={r.note}>{r.note}</span>}
                {scanNow(a) && <span className="convo-running-now" title={scanNow(a)}>{scanNow(a)}</span>}
              </div>
            )
          })}
          {nested.length > 0 && <div className="convo-running-label">{t('convo.bgNestedHead')}</div>}
          {nested.map((a) => (
            <div key={a.id} className="convo-running-row">
              {agent && agentMark(agent) && (
                <span className="convo-running-cli-ic" aria-hidden="true">
                  <AgentIcon program={agent} size={14} bare />
                </span>
              )}
              {what(a.what || t('convo.bgAgent'), openSub ? () => openSub({ agent: a.id, title: a.what ?? '' }) : undefined, t('sub.open'))}
              <span className="convo-running-meta">{figures(a, a.ts)}</span>
              {scanNow(a) && <span className="convo-running-now" title={scanNow(a)}>{scanNow(a)}</span>}
            </div>
          ))}
        </div>
        </div>
      )}
    </div>
  )
}

// A command left running in the background: what it is for, how it goes,
// the command whole (coloured, its start shown and the rest a tap away), and
// its output — the file Claude Code writes it to, on the host, looked at from
// its end on asking (read once each time, no polling). gone: it has ended
// since the dialog opened (its output stays to be looked at).
const BG_CMD_SHUT = 6 // (lines of the command shown before "show all")
const BG_WHAT_LONG = 80 // (characters of what it is for past which the title, two lines, may not hold it)
// One way through the work going on, from whichever panel shows one of it.
type WorkNav = { i: number; n: number; mixed?: boolean; prev: () => void; next: () => void }

function WorkStep({ nav }: { nav: WorkNav }) {
  return (
    <span className="convo-sub-step">
      <button type="button" className="icon-btn" onClick={nav.prev} aria-label={t('convo.workPrev')} title={t('convo.workPrev')}>
        <ChevronLeft size={16} strokeWidth={1.75} aria-hidden="true" />
      </button>
      <button type="button" className="icon-btn" onClick={nav.next} aria-label={t('convo.workNext')} title={t('convo.workNext')}>
        <ChevronRight size={16} strokeWidth={1.75} aria-hidden="true" />
      </button>
    </span>
  )
}

function ReadOnlyPanelHead({
  icon,
  title,
  subtitle,
  nav,
  onBack,
  onRefresh,
  refreshing,
  refreshLabel,
  onClose,
}: {
  icon?: ReactNode
  title: string
  subtitle: string
  nav?: WorkNav
  onBack?: () => void
  onRefresh?: () => void
  refreshing?: boolean
  refreshLabel?: string
  onClose: () => void
}) {
  return (
    <div className="convo-panel-head convo-sub-head">
      {onBack && (
        <button type="button" className="icon-btn" onClick={onBack} aria-label={t('common.back')} title={t('common.back')}>
          <ChevronRight size={16} strokeWidth={1.75} className="is-back" />
        </button>
      )}
      {icon && (
        <span className="convo-sub-head-ic" aria-hidden="true">
          {icon}
        </span>
      )}
      <div className="convo-panel-headtext">
        <h2 className="convo-bar-name convo-sub-title" title={title}>
          {title}
        </h2>
        <span className="convo-panel-sub convo-sub-state" title={subtitle}>
          {subtitle}
        </span>
      </div>
      {nav && <WorkStep nav={nav} />}
      {onRefresh && (
        <button type="button" className="icon-btn convo-sub-refresh" onClick={onRefresh} disabled={refreshing} aria-label={refreshLabel ?? t('preview.reload')} title={refreshLabel ?? t('preview.reload')}>
          <RotateCw size={16} strokeWidth={1.75} className={refreshing ? 'convo-running-spin' : ''} />
        </button>
      )}
      <button type="button" className="icon-btn" onClick={onClose} aria-label={t('common.close')} title={t('common.close') + ' (Esc)'}>
        <X size={16} strokeWidth={1.75} />
      </button>
    </div>
  )
}

function formatStartedTime(ts?: string): { text: string; full: string } | null {
  const v = ts ? Date.parse(ts) : NaN
  if (!Number.isFinite(v)) return null
  const d = new Date(v)
  const full = d.toLocaleString(getLang(), { year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23' })
  const now = new Date()
  const sameDay = d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate()
  const text = sameDay
    ? d.toLocaleTimeString(getLang(), { hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23' })
    : full
  return { text, full }
}

type OutRead = { text: string; size: number; cut: boolean }
const BG_OUT_EVERY = 3000 // (its output's end read again so often, while it runs and is looked at)

// A command left running in the background, or a Monitor, beside the thread
// sharing the exact same read-only panel shell and header as SubPanel.
// Strictly read-only: no composer, no stop button, no state-changing actions.
function BgPanel({
  of,
  r,
  gone,
  logOut,
  exitInfo,
  cwd,
  redirectFiles,
  nav,
  onClose,
  active,
}: {
  of: string
  r: ConvoRunning
  gone: boolean
  logOut: { text: string; cut: boolean } | null
  exitInfo: BgCmdExitInfo | null
  cwd?: string
  redirectFiles: RedirectFile[]
  nav?: WorkNav
  onClose: () => void
  active: boolean
}) {
  const sid = of.split(' ')[0]
  const acts = useContext(FileActsOf)
  const toast = useToast()
  useTick(!gone && !!r.ts)
  const panel = useRef<HTMLElement>(null)
  // (Shut: the first lines; "show all" only where there is more than they hold.)
  const cmdRef = useRef<HTMLPreElement>(null)
  const [all, setAll] = useState(false)
  const [more, setMore] = useState(false)
  useLayoutEffect(() => {
    const el = cmdRef.current
    if (!el || all) return
    const measure = () => setMore(el.scrollHeight > el.clientHeight + 1)
    measure()
    if (typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(measure)
    ro.observe(el)
    return () => ro.disconnect()
  }, [r.cmd, all])
  // Its output's end (existing host output file path when available).
  const out = r.out && r.out.startsWith('/') ? r.out : ''
  const outName = r.out ? r.out.slice(r.out.lastIndexOf('/') + 1) : ''
  const [read, setRead] = useState<OutRead | null>(null)
  const [readErr, setReadErr] = useState('')
  const [reading, setReading] = useState(false)
  const [again, setAgain] = useState(0)
  useEffect(() => {
    if (!out || !active) return
    let ctl: AbortController | null = null
    let failed = false // (not read again by itself after a failure: by hand)
    let over = false
    const readNow = () => {
      if (ctl || failed || document.hidden) return
      const c = (ctl = new AbortController())
      setReading(true)
      api<OutRead>('GET', `/api/sessions/${sid}/files/text?path=` + encodeURIComponent(out) + '&tail=1', undefined, { signal: c.signal })
        .then(
          (x) => {
            if (c.signal.aborted) return
            setRead(x)
            setReadErr('')
          },
          (e) => {
            if (c.signal.aborted) return
            failed = true
            setReadErr(readError(e))
          },
        )
        .finally(() => {
          if (ctl !== c) return
          ctl = null
          if (!over) setReading(false)
        })
    }
    readNow()
    const id = gone ? 0 : window.setInterval(readNow, BG_OUT_EVERY)
    const onSeen = () => !gone && readNow()
    document.addEventListener('visibilitychange', onSeen)
    return () => {
      over = true
      window.clearInterval(id)
      document.removeEventListener('visibilitychange', onSeen)
      ctl?.abort()
    }
  }, [sid, out, gone, active, again])
  // The output, in a box of its own under the command (kept in sight), at its
  // newest as it grows — unless the person has scrolled up in it to read.
  const outBox = useRef<HTMLPreElement>(null)
  const follow = useRef(true)
  const onScroll = () => {
    const el = outBox.current
    if (el) follow.current = el.scrollHeight - el.scrollTop - el.clientHeight < 48
  }
  useLayoutEffect(() => {
    const el = outBox.current
    if (el && (read || logOut) && follow.current) el.scrollTop = el.scrollHeight
  }, [read, logOut])
  useEffect(() => {
    const prev = document.activeElement as HTMLElement | null
    panel.current?.focus({ preventScroll: true })
    return () => {
      if (prev?.isConnected) prev.focus({ preventScroll: true })
    }
  }, [])
  useEffect(() => {
    if (!active) return
    const onKey = (e: KeyboardEvent) => {
      const el = e.target as HTMLElement | null
      if (e.key !== 'Escape' || (el && (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA') && !el.classList.contains('xterm-helper-textarea'))) return
      if (modalShown('[aria-modal="true"], [role="menu"]')) return
      e.preventDefault()
      e.stopPropagation()
      onClose()
    }
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  }, [onClose, active])
  const title = r.what || r.cmd || t('convo.bgCmds1')
  const kindLabel = formatWorkPanelKindLabel(t('convo.bgCmds1'), nav, t)
  const elapsed = !gone && r.ts ? since(r.ts) : ''
  const exitFailed = !!gone && (exitInfo?.status === 'failed' || (exitInfo?.code !== undefined && exitInfo.code !== 0))
  const exitBaseLabel = !gone
    ? ''
    : exitFailed
      ? exitInfo?.code !== undefined
        ? t('convo.bgStatusFailedCode', { code: exitInfo.code })
        : t('convo.bgStatusFailed')
      : exitInfo?.status === 'stopped'
        ? t('convo.bgStatusStopped')
        : exitInfo?.code !== undefined
          ? t('convo.bgStatusEndedCode', { code: exitInfo.code })
          : t('convo.bgStatusEnded')
  const exitDurLabel = gone && exitInfo?.durationMs !== undefined ? t('convo.bgTook', { for: duration(exitInfo.durationMs) }) : ''
  const endedSummary = [exitBaseLabel, exitDurLabel].filter(Boolean).join(' · ')
  const stateLabel = gone ? endedSummary || t('sub.cliEnded') : elapsed ? t('convo.bgFor', { for: elapsed }) : t('convo.bgRunning')
  const bgMeta = [kindLabel, t('convo.readOnly'), stateLabel].filter(Boolean).join(' · ')
  const started = formatStartedTime(r.ts)
  const shortCwd = cwd ? cwd.replace(/^\/(?:home|Users)\/[^/]+(?=\/|$)|^\/root(?=\/|$)/, '~') : ''
  const statusText = gone
    ? endedSummary || t('convo.bgStatusEnded')
    : elapsed
      ? `${t('convo.bgStatusRunning')} · ${t('convo.bgFor', { for: elapsed })}`
      : t('convo.bgStatusRunning')
  const hasNonEmptyOutFile = !!out && !!read && read.size > 0 && !!read.text && !readErr
  const shownOutput = hasNonEmptyOutFile ? { text: read!.text, cut: read!.cut } : logOut && logOut.text ? logOut : null
  const isEmptyOutFile = !!out && !!read && !readErr && (!read.text || read.size === 0)
  return (
    <aside className="convo-panel convo-sub convo-bg" data-bg-cmd={r.id} aria-label={title} tabIndex={-1} ref={panel}>
      <ReadOnlyPanelHead
        icon={<SquareTerminal size={16} strokeWidth={1.75} />}
        title={title}
        subtitle={bgMeta}
        nav={nav}
        onRefresh={out ? () => setAgain((n) => n + 1) : undefined}
        refreshing={reading}
        refreshLabel={t('preview.reload')}
        onClose={onClose}
      />
      <div className="convo-panel-body convo-bg-body">
        {/* (Longer than the title's one line holds: all of it here.) */}
        {r.what && r.what.length > BG_WHAT_LONG && r.what !== r.cmd && <p className="bg-cmd-what">{r.what}</p>}
        <dl className="bg-cmd-meta">
          <div className="bg-cmd-meta-item">
            <dt className="bg-cmd-label">{t('convo.bgStatusLabel')}</dt>
            <dd className="bg-cmd-meta-val">
              <span className={'bg-cmd-live' + (exitFailed ? ' is-failed' : gone ? ' is-ended' : '')} aria-hidden="true" />
              <span>{statusText}</span>
            </dd>
          </div>
          {started && (
            <div className="bg-cmd-meta-item">
              <dt className="bg-cmd-label">{t('convo.bgStartedLabel')}</dt>
              <dd className="bg-cmd-meta-val is-time" title={started.full}>
                {started.text}
              </dd>
            </div>
          )}
          {shortCwd && (
            <div className="bg-cmd-meta-item is-wide">
              <dt className="bg-cmd-label">{t('convo.bgCwdLabel')}</dt>
              <dd className="bg-cmd-meta-val is-mono" title={cwd}>
                {shortCwd}
              </dd>
            </div>
          )}
        </dl>
        {r.cmd && (
          <section className="bg-cmd-sec">
            <div className="bg-cmd-label">{t('convo.bgCmdLabel')}</div>
            <div className="bg-cmd-box">
              <pre ref={cmdRef} className={'bg-cmd-text' + (all ? '' : ' is-shut') + (more && !all ? ' is-more' : '')} style={{ ['--shut' as string]: BG_CMD_SHUT }}>
                <Code text={r.cmd} lang="bash" />
              </pre>
              <button
                type="button"
                className="icon-btn bg-cmd-copy"
                aria-label={t('common.copy')}
                title={t('common.copy')}
                onClick={async () => {
                  if (await copyText(r.cmd!)) toast(t('common.copied'))
                }}
              >
                <Copy size={15} />
              </button>
            </div>
            {(more || all) && (
              <button type="button" className="link-btn bg-cmd-all" aria-expanded={all} onClick={() => setAll(!all)}>
                {t(all ? 'convo.bgShowLess' : 'convo.bgShowAll')}
                {all ? <ChevronUp size={14} /> : <ChevronDown size={14} />}
              </button>
            )}
          </section>
        )}
        {/* (A Monitor: no file of output, its latest event instead.) */}
        {!r.out && r.note && (
          <section className="bg-cmd-sec">
            <div className="bg-cmd-label">{t('convo.bgNoteLabel')}</div>
            <p className="bg-cmd-note">{r.note}</p>
          </section>
        )}
        <section className="bg-cmd-sec">
          <div className="bg-cmd-label bg-out-head">
            <span>{t('convo.bgOutLabel')}</span>
            {outName && <span className="bg-out-file" title={r.out}>{outName}</span>}
            {hasNonEmptyOutFile && acts?.tail && (
              <button type="button" className="link-btn bg-out-whole" onClick={() => acts.tail!(r.out!)}>
                {t('convo.bgOpenWhole')}
              </button>
            )}
          </div>
          {shownOutput ? (
            <pre className="bg-out" ref={outBox} onScroll={onScroll}>
              {shownOutput.cut && <span className="bg-out-cut">{t('convo.bgOutCut') + '\n'}</span>}
              {shownOutput.text}
            </pre>
          ) : out && !read && !readErr ? (
            <p className="bg-out-note">{t('common.loading')}</p>
          ) : (
            <div className="bg-out-empty">
              <p className="bg-out-note">
                {isEmptyOutFile
                  ? redirectFiles.length > 0
                    ? t(gone ? 'convo.bgOutEmptyEnded' : 'convo.bgOutEmptyRunning')
                    : t('convo.bgOutEmptyMaybeFile')
                  : t(gone ? 'convo.bgOutEndedNoOutput' : 'convo.bgOutUnreadable')}
              </p>
              {redirectFiles.length > 0 && (
                <div className="bg-out-redirects">
                  <p className="bg-out-redirects-hint">{t('convo.bgOutRedirects')}</p>
                  <div className="bg-out-redirects-list">
                    {redirectFiles.map((f) => (
                      <button
                        key={f.path}
                        type="button"
                        className="bg-cmd-file"
                        onClick={acts?.view ? () => acts.view(f.path) : undefined}
                        disabled={!acts?.view}
                        title={f.path}
                      >
                        <FileText size={16} className="bg-cmd-file-ic" aria-hidden="true" />
                        <span className="bg-cmd-file-text">
                          <span className="bg-cmd-file-name">{f.name}</span>
                          {f.display !== f.name && <span className="bg-cmd-file-dir">{f.display}</span>}
                        </span>
                        {acts?.view && <ChevronRight size={15} className="bg-cmd-file-ic" aria-hidden="true" />}
                      </button>
                    ))}
                  </div>
                </div>
              )}
            </div>
          )}
        </section>
      </div>
    </aside>
  )
}

// Commands an agent left running in the background, said beside where it
// is: how many, and, held over, which and for how long.
export function BgCmds({ cmds }: { cmds: RowCmds }) {
  const n = summarizeBgTasks(undefined, { rawCmds: cmds }).count
  const hint = cmds.list.map((c) => [c.desc || c.title || t('convo.bgCmd'), c.since ? t('convo.bgCmdFor', { for: duration(Math.max(Date.now() - c.since, 0)) }) : ''].filter(Boolean).join(' · '))
  if (n > cmds.list.length) hint.push(t('convo.bgCmdsMore', { n: n - cmds.list.length }))
  return (
    <span className="convo-list-cmds" title={hint.join('\n')}>
      {t(n === 1 ? 'convo.bgCmds1' : 'convo.bgCmds', { n })}
    </span>
  )
}

// How long ago, as the view says it elsewhere ("6 分 25 秒").
function since(ts?: string): string {
  const v = ts ? Date.parse(ts) : NaN
  if (!Number.isFinite(v)) return ''
  return duration(Math.max(Date.now() - v, 0))
}

// (Claude Code's placeholders for its pictures say nothing here: how many, then the words.)
function queueWords(text: string): string {
  const n = text.match(/\[Image #\d+\]/g)?.length ?? 0
  return n ? (n === 1 ? t('convo.queuedPicsOne') : t('convo.queuedPics', { n })) + text.replace(/\[Image #\d+\]\s*/g, '') : text
}

function DockStripsStack({ compact, children }: { compact: boolean; children: ReactNode }) {
  const wrapRef = useRef<HTMLDivElement>(null)
  const ref = useRef<HTMLDivElement>(null)
  const [moreTop, setMoreTop] = useState(false)
  const [moreBottom, setMoreBottom] = useState(false)
  const pinnedBottom = useRef(true)
  const lastExpandedIdx = useRef(-1)

  useLayoutEffect(() => {
    const wrap = wrapRef.current
    const el = ref.current
    if (!wrap || !el) return
    if (!compact) {
      wrap.style.removeProperty('--dock-strips-max')
      wrap.style.removeProperty('--dock-strip-body-max')
      el.scrollTop = 0
      pinnedBottom.current = true
      lastExpandedIdx.current = -1
      setMoreTop(false)
      setMoreBottom(false)
      return
    }
    let raf = 0
    const syncEdge = () => {
      const top = el.scrollTop > 1
      const bot = el.scrollTop + el.clientHeight < el.scrollHeight - 1
      setMoreTop((v) => (v === top ? v : top))
      setMoreBottom((v) => (v === bot ? v : bot))
    }
    const measure = () => {
      const kids = [...el.children] as HTMLElement[]
      const expandedIdx = kids.findIndex((c) => c.getAttribute('data-strip-expanded') === '1')
      const expandedNow = expandedIdx >= 0

      const dock = wrap.closest<HTMLElement>('.convo-dock')
      const body = wrap.closest<HTMLElement>('.convo-body')
      if (dock && body) {
        const bodyHeight = body.clientHeight
        const scrollWrap = body.querySelector<HTMLElement>(':scope > .convo-scroll-wrap')
        const mh = scrollWrap ? parseFloat(getComputedStyle(scrollWrap).minHeight) : 0
        const minThreadHeight = Number.isFinite(mh) && mh > 0 ? mh : 0
        const dockCs = getComputedStyle(dock)
        const dockGap = parseFloat(dockCs.rowGap || dockCs.gap) || 0
        const dockPad = (parseFloat(dockCs.paddingTop) || 0) + (parseFloat(dockCs.paddingBottom) || 0)
        let siblingDockHeight = dockPad
        let visibleDockChildren = 0
        for (const child of dock.children) {
          const hEl = child as HTMLElement
          if (getComputedStyle(hEl).display === 'none') continue
          visibleDockChildren++
          if (hEl === wrap) continue
          siblingDockHeight += hEl.offsetHeight
        }
        siblingDockHeight += dockGap * Math.max(0, visibleDockChildren - 1)
        const isSplitCol = wrap.closest('.agent-groups.is-split.is-split-col') !== null
        const { maxHeight, bodyMaxHeight } = computeCompactStripsBudget({
          availableHeight: bodyHeight,
          siblingDockHeight,
          minThreadHeight,
          hasExpanded: expandedNow,
          isSplitCol,
        })
        wrap.style.setProperty('--dock-strips-max', `${maxHeight}px`)
        wrap.style.setProperty('--dock-strip-body-max', `${bodyMaxHeight}px`)
      }

      if (expandedNow && expandedIdx !== lastExpandedIdx.current) {
        // Bring the newly expanded card's top (including header and action buttons) into view.
        el.scrollTop = Math.max(0, kids[expandedIdx].offsetTop)
        pinnedBottom.current = false
      } else if (!expandedNow && (lastExpandedIdx.current >= 0 || pinnedBottom.current)) {
        if (el.scrollHeight > el.clientHeight + 1) {
          el.scrollTop = Math.max(0, el.scrollHeight - el.clientHeight)
        } else {
          el.scrollTop = 0
        }
        pinnedBottom.current = true
      }
      lastExpandedIdx.current = expandedIdx
      syncEdge()
    }
    const schedule = () => {
      cancelAnimationFrame(raf)
      raf = requestAnimationFrame(measure)
    }
    const onScroll = () => {
      if (lastExpandedIdx.current < 0) {
        pinnedBottom.current = el.scrollTop + el.clientHeight >= el.scrollHeight - 2
      }
      syncEdge()
    }
    const ro = new ResizeObserver(schedule)
    const observeAll = () => {
      ro.disconnect()
      const body = wrap.closest<HTMLElement>('.convo-body')
      const dock = wrap.closest<HTMLElement>('.convo-dock')
      if (body) ro.observe(body)
      if (dock) {
        for (const c of dock.children) {
          if (c !== wrap) ro.observe(c)
        }
      }
      ro.observe(el)
      for (const c of el.children) ro.observe(c)
    }
    observeAll()
    measure()
    el.addEventListener('scroll', onScroll, { passive: true })
    const mo = new MutationObserver(() => {
      observeAll()
      schedule()
    })
    mo.observe(el, { childList: true, attributes: true, subtree: true, attributeFilter: ['data-strip-expanded'] })
    const dock = wrap.closest<HTMLElement>('.convo-dock')
    if (dock) mo.observe(dock, { childList: true })
    window.addEventListener('resize', schedule)
    return () => {
      cancelAnimationFrame(raf)
      el.removeEventListener('scroll', onScroll)
      ro.disconnect()
      mo.disconnect()
      window.removeEventListener('resize', schedule)
    }
  }, [compact])

  return (
    <div
      ref={wrapRef}
      className={
        'convo-dock-strips-wrap' +
        (compact ? ' is-compact' : '') +
        (compact && moreTop ? ' has-more-top' : '') +
        (compact && moreBottom ? ' has-more-bottom' : '')
      }
    >
      <div className="convo-dock-strips" ref={ref}>
        {children}
      </div>
    </div>
  )
}

function Queue({ items, compact = false, paused = false, open: openProp, onOpenChange, onSendNow, said, sendNowKey }: { items: ConvoQueued[]; compact?: boolean; paused?: boolean; open?: boolean; onOpenChange?: (open: boolean) => void; onSendNow?: () => void; said?: string; sendNowKey?: string }) {
  // The person's own, and what another session (or the system) sent: told
  // apart (11-14) — the others' not the person's to hurry, nor counted as
  // theirs; shown as from where they came, a few lines, the whole at a tap.
  // When stacked with other strips in tight space (compact), fold into one
  // summary line (including incoming peer count) with Send Now beside it and
  // expand into an internally scrolled body on tap.
  const [localExpanded, setLocalExpanded] = useState(false)
  const controlled = openProp !== undefined
  const expanded = controlled ? openProp : localExpanded
  const setExpanded = (next: boolean) => {
    if (!controlled) setLocalExpanded(next)
    onOpenChange?.(next)
  }
  useEffect(() => {
    if (compact && !controlled) setLocalExpanded(false)
  }, [compact, controlled])
  const mine = items.filter((q) => !q.note)
  const others = items.filter((q) => q.note)
  const folded = compact && !expanded
  const baseSumText = folded
    ? mine.length && others.length
      ? t('convo.queuedShortWithOthers', { total: mine.length + others.length, others: others.length })
      : mine.length
        ? t('convo.queuedShort', { n: mine.length })
        : t('convo.queuedOthersShort', { n: others.length })
    : mine.length
      ? t('convo.queued', { n: mine.length })
      : t('convo.queuedOthers', { n: others.length })
  const pausedSuffix = paused ? (typeof document !== 'undefined' && document.documentElement.lang?.startsWith('zh') ? '（已暂停）' : ' (Paused)') : ''
  const sumText = baseSumText + pausedSuffix
  return (
    <div
      className={'convo-queue' + (folded ? ' is-compact' : '') + (paused ? ' is-paused' : '')}
      data-strip-expanded={compact && expanded ? '1' : undefined}
      data-paused={paused ? '1' : undefined}
      role="status"
    >
      <div className="convo-queue-head">
        {compact ? (
          <button
            type="button"
            className="convo-queue-sum-btn"
            aria-expanded={expanded}
            onClick={() => setExpanded(!expanded)}
          >
            <span className="convo-queue-sum">{sumText}</span>
            <ChevronDown size={14} className={'convo-queue-chev' + (expanded ? ' is-open' : '')} aria-hidden="true" />
          </button>
        ) : (
          <span className="convo-queue-sum">{sumText}</span>
        )}
        {said ? (
          <span className="convo-queue-said">{said}</span>
        ) : (
          onSendNow &&
          mine.length > 0 && (
            <button type="button" className="btn btn-ghost convo-queue-now" onClick={onSendNow} title={t('convo.sendNowHint') + (sendNowKey ? ` (${sendNowKey})` : '')}>
              {t('convo.sendNow')}
            </button>
          )
        )}
      </div>
      {!folded && (
        <div className="convo-queue-body">
          {mine.map((q, i) => (
            <div key={'m' + i} className="convo-queue-row">
              <div className="convo-queue-text">{queueWords(q.text)}</div>
            </div>
          ))}
          {others.map((q, i) => (
            <QueuedNote key={'n' + i} q={q} />
          ))}
        </div>
      )}
    </div>
  )
}

function PeerSenderHead({ from, peerPid, peerStart }: { from?: string; peerPid?: number; peerStart?: number }) {
  const { peers, peerTitles, failing, onOpenPeer } = useContext(PeerCtx)
  const resolved = resolvePeerSender({ from, peerPid, peerStart, peers, peerTitles, failing })
  if (resolved.kind === 'live') {
    const tip = [resolved.name, resolved.where, t('convo.peerOpenHint')].filter(Boolean).join(' · ')
    return (
      <>
        <span>{t('convo.peerFromPrefix')}</span>
        <a
          className="convo-peer-link"
          href={resolved.href}
          title={tip}
          onClick={(e) => {
            if (!onOpenPeer) return
            e.preventDefault()
            e.stopPropagation()
            onOpenPeer(resolved.sessionId, resolved.pane, peerClickHow(e), resolved.href)
          }}
          onMouseDown={(e) => e.button === 1 && e.preventDefault()}
          onAuxClick={(e) => {
            if (e.button !== 1 || !onOpenPeer) return
            e.preventDefault()
            e.stopPropagation()
            onOpenPeer(resolved.sessionId, resolved.pane, 'tab', resolved.href)
          }}
        >
          {resolved.name}
        </a>
        {resolved.where && <span className="convo-peer-where">{resolved.where}</span>}
      </>
    )
  }
  return (
    <>
      <span>{t('convo.queuedFromName', { name: resolved.name })}</span>
      <span className="convo-peer-status">{t('convo.peerNotInCorral')}</span>
    </>
  )
}

function QueuedNote({ q }: { q: ConvoQueued }) {
  const [whole, setWhole] = useState(false)
  return (
    <div className={'convo-queue-row is-note' + (whole ? ' is-whole' : '')}>
      <span className="convo-queue-from">
        <MessagesSquare size={14} aria-hidden="true" />
        {q.from ? <PeerSenderHead from={q.from} peerPid={q.peer_pid} peerStart={q.peer_start} /> : t('convo.queuedNoticeName')}
      </span>
      <button type="button" className="convo-queue-toggle" aria-expanded={whole} onClick={() => setWhole(!whole)}>
        <span className="convo-queue-text">{queueWords(q.text)}</span>
      </button>
    </div>
  )
}

// A model's id as people call it: claude-opus-5-5 is Opus 5.5;
// agy's ids carry their effort suffix (gemini-4-neon-high -> Gemini 4 Neon).
export function modelName(id: string): string {
  const cleaned = id
    .replace(/\s+with\s+(?:minimal|low|medium|high|xhigh|max|ultra)\s+effort(?:\s*\(default\))?\s*$/i, '')
    .replace(/\s*\(default\)\s*$/i, '')
    .trim()
  const base = cleaned.replace(/-(?:lightning|priority|fast|1m)$/i, '').replace(/-(?:none|minimal|low|medium|high|xhigh|max)$/i, '')
  const m = /^claude-(opus|sonnet|haiku|fable)-(\d+)(?:-(\d{1,2}))?(?:-\d{8})?(?:\[.*\])?$/.exec(base)
  if (m) return m[1][0].toUpperCase() + m[1].slice(1) + ' ' + m[2] + (m[3] ? '.' + m[3] : '')
  if (cleaned === 'gemini-pro-orchestrator-neon') return 'Orchestrator (Neon)'
  if (cleaned === 'gemini-pro-orchestrator-g1-pro') return 'Orchestrator (Argon)'
  if (/^gpt-oss-(\d+b)$/i.test(base)) return 'GPT-OSS ' + base.slice(8).toUpperCase()
  const gpt = /^gpt-(\d+(?:\.\d+)?)(?:-([a-z0-9-]+))?$/i.exec(base)
  if (gpt && cleaned === cleaned.toLowerCase()) {
    const cap = (tok: string) => (/^[a-z]/.test(tok) ? tok[0].toUpperCase() + tok.slice(1) : tok)
    const rest = gpt[2] ? '-' + gpt[2].split('-').map(cap).join('-') : ''
    return 'GPT-' + gpt[1] + rest
  }
  const gm = /^gemini-(\d+(?:[.-]\d+)?)-([a-z]+)$/i.exec(base)
  if (gm) return 'Gemini ' + gm[1].replace('-', '.') + ' ' + gm[2][0].toUpperCase() + gm[2].slice(1)
  if (/^adaptive$/i.test(base)) return 'Adaptive'
  if (/^fusion(?:-|$)/i.test(cleaned)) return 'Fusion'
  const sm = /^swe-(\d+(?:-\d+)?)(?:-([a-z]+))?$/i.exec(base)
  if (sm) return 'SWE-' + sm[1].replace('-', '.') + (sm[2] ? ' ' + sm[2][0].toUpperCase() + sm[2].slice(1) : '')
  return cleaned
}

// Compact chip label: strips provider prefixes like "opencode-go/" or "magpie/devin/"
// before applying modelName so footer chips stay concise and readable.
function shortModelName(id: string): string {
  const slash = id.lastIndexOf('/')
  const tail = slash > 0 && slash < id.length - 1 ? id.slice(slash + 1) : id
  return modelName(tail)
}

// A key for a dialog open over the page (or already taken): not the page's.
const underDialog = (e: KeyboardEvent) => e.defaultPrevented || modalShown()

// The windows a conversation may fill, where which one is not known (a
// model the gateway does not know): how full it is is said of both.
const WINDOWS = [200_000, 1_000_000]

function tokens(n: number): string {
  if (n >= 1_000_000) return (Math.round(n / 100_000) / 10).toString() + 'M'
  if (n >= 1000) return (Math.round(n / 100) / 10).toString() + 'K'
  return String(n)
}

// (Claude Code's permission modes; Codex's approval policies; OpenCode's agents.)
const MODES = ['default', 'acceptEdits', 'plan', 'auto', 'bypassPermissions', 'dontAsk', 'untrusted', 'on-failure', 'on-request', 'never', 'build', 'unknown'] as const
// (One of none of these: OpenCode's agent — build, or one of the person's own — as its status line has it, capitalised.)
const modeName = (m: string) => ((MODES as readonly string[]).includes(m) ? t(`convo.mode.${m}` as I18nKey) : m.charAt(0).toUpperCase() + m.slice(1))

// A Codex's goal as its footer says it, in the page's words: how it goes,
// and what it has used of its budget ("141K / 200K").
function goalSaid(g: string): string {
  const used = /\(([^)]*)\)/.exec(g)?.[1]?.replace(/\s*tokens$/, '') ?? ''
  const how = /^Pursuing goal/i.test(g)
    ? t('convo.goalChip.pursuing')
    : /^Goal unmet/i.test(g)
      ? t('convo.goalChip.unmet')
      : /^Goal (?:complete|achieved|met)/i.test(g)
        ? t('convo.goalChip.done')
        : /^Goal paused/i.test(g)
          ? t('convo.goalChip.paused')
          : g.replace(/\s*\(.*$/, '')
  return t('convo.goalChip', { how }) + (used ? ' · ' + used : '')
}

// Switching the permission mode from the page, to one picked from a menu
// (Shift+Tab until it is there, on the host): now, what the last switch went
// to (the log says it only with the next message); busy, one on its way.
// (codex: a Codex's — its collaboration mode, plan or default, what is switched; its approval policy shown otherwise.)
export type ModeSwitch = { now?: string; busy: boolean; onPick?: (mode: string) => void; codex?: boolean; agy?: boolean; opencode?: boolean; devin?: boolean }
// (A Codex's collaboration modes, in Shift+Tab's order.)
const CODEX_MODES = ['default', 'plan'] as const
// (Antigravity CLI's execution modes, in Shift+Tab's order.)
const AGY_MODES = ['default', 'acceptEdits', 'plan', 'auto'] as const
// (OpenCode's primary agents: build and plan.)
const OPENCODE_MODES = ['build', 'plan'] as const
// (Those Shift+Tab goes through, in its order; which a session has depends on how it was started.)
const PICKED_MODES = ['default', 'acceptEdits', 'plan', 'auto', 'bypassPermissions'] as const
// Each mode's mark, and a line of what it lets the agent do (11-14: five names to tell apart by name alone).
const MODE_ICON: Record<(typeof PICKED_MODES)[number] | 'build', typeof Info> = { default: Hand, acceptEdits: FilePen, plan: ListChecks, auto: Sparkles, bypassPermissions: ShieldOff, build: FilePen }

// Switching the model, from a menu of what Claude Code's picker offers
// (list: null while it is read), for the session only.
export type ModelOpt = { label: string; slug?: string; desc?: string; current?: boolean; efforts?: string[] }
// (fresh: the list read a moment ago, its "current" to go by; can: it may be switched now.)
// (efforts: a Codex's, chosen with its model, its picker's second step.)
// A Codex's efforts as its picker names them (its second step), their
// words here and the word its log says ("Extra high" is xhigh).
const EFFORT_WORDS: Record<string, 'convo.effort.low' | 'convo.effort.medium' | 'convo.effort.high' | 'convo.effort.xhigh'> = {
  Low: 'convo.effort.low',
  Medium: 'convo.effort.medium',
  High: 'convo.effort.high',
  'Extra high': 'convo.effort.xhigh',
}
const effortWord = (e: string) => (e === 'Extra high' ? 'xhigh' : e.toLowerCase())
export const CODEX_EFFORTS = Object.keys(EFFORT_WORDS)

// unread: the last read of the picker came to nothing. Without it a list
// that never arrives leaves the menu saying it is still reading, for as
// long as it is left open.
// (byLog: the list is one the gateway kept, with no word of which it is on — marked by the log's model, see rowByLog.)
export type ModelSwitch = { list: ModelOpt[] | null; now?: string; displayName?: string; fresh: boolean; busy: boolean; can: boolean; unread?: boolean; error?: string; switchError?: string; onClearSwitchError?: () => void; byLog?: boolean; lockedNote?: string; onOpen: () => void; onRetry?: () => void; onPick: (label: string, effort?: string) => void; efforts?: string[]; of?: string }

// How hard the agent is asked to think (Claude Code's /effort), for the
// session only. The levels are its slider's, in its order.
export const EFFORTS = ['low', 'medium', 'high', 'xhigh', 'max'] as const
// (now: what a switch took, until the log says it — an answer names the
// level, and none comes of the switch itself.)
export type EffortSwitch = { now?: string; busy: boolean; can: boolean; onPick: (level: string) => void }

// named: what to show a model as, and what is left to say of it. A picker
// names the model short and says the rest beside it, beginning with the
// full name: "Opus", "Opus 5.5 · Best for everyday, complex tasks · $4/$20
// per Mtok" (Claude Code 2.1.319). The full name is shown, the rest under
// it, so the name is not read twice; where the two do not go together
// (another agent's picker, another wording), both stay as they came. The
// name the pick is made with is o.label either way, untouched.
// rowByLog: which row of a list the log's model is, where one alone is it
// by name and version both ("Sonnet 5.5": the log's "claude-sonnet-5-5", or
// what /model said it was set to, against the row's "Sonnet 5.5 · …").
// None otherwise — another version of that family, a name of the person's
// own, a variant the id marks ("[1m]") that the rows do not tell apart, two
// rows of the same model: no row is marked rather than one guessed.
export function rowByLog(list: ModelOpt[], model: string | undefined): string | undefined {
  if (!model || model.includes('[')) return undefined
  const said = modelName(model).toLowerCase()
  const hits = list.filter((o) => named(o)[0].toLowerCase() === said)
  if (hits.length === 1) return hits[0].label
  const low = model.toLowerCase()
  const base = low.replace(/-(?:lightning|priority|fast|1m)$/i, '').replace(/-(?:none|minimal|low|medium|high|xhigh|max)$/i, '')
  const bySlug = list.filter((o) => !!o.slug && (o.slug.toLowerCase() === low || o.slug.toLowerCase() === base))
  if (bySlug.length === 1) return bySlug[0].label
  const bySuffix = list.filter((o) => {
    const l = o.label.toLowerCase()
    return l === low || l.endsWith('/' + low)
  })
  if (bySuffix.length === 1) return bySuffix[0].label
  const byDescExact = list.filter((o) => {
    const d = (o.desc ?? '').toLowerCase()
    return !!d && (d === low || d === base || (d === 'fusion' && low.startsWith('fusion-')))
  })
  if (byDescExact.length === 1) return byDescExact[0].label
  const byDesc = list.filter((o) => {
    const d = (o.desc ?? '').toLowerCase()
    return !!d && (d === low || low.startsWith(d + '-'))
  })
  return byDesc.length === 1 ? byDesc[0].label : undefined
}

export function named(o: ModelOpt): [string, string] {
  const desc = o.desc ?? ''
  const separator = /\s+·\s+/.exec(desc)
  const at = separator?.index ?? -1
  const head = at > 0 ? desc.slice(0, at) : ''
  const word = o.label.split(/\s+/)[0]
  return head && !head.includes('\n') && word && head.toLowerCase().startsWith(word.toLowerCase()) ? [head, desc.slice(at + separator![0].length)] : [o.label, desc]
}

// What the session runs with, under the composer: its permission mode on
// the left (a tap: a menu of them); its branch, model and how
// full its context is on the right (the numbers on a tap).
// (via, auth: where its requests go and how it signs in, as its process on
// the host says — see convoBind. Shown only where that is not the model
// maker's own door: the quiet case, which is most of them, says nothing.)
// How hard it thinks, as the row under the box says it: "思考：高"; on a
// very narrow phone the level alone, beside the model as Claude Code's own
// line has it ("Opus 5.5 · 高") — 11-18, the model was cut for it.
function EffortSaid({ level }: { level: string }) {
  return <span>{effortName(level)}</span>
}

// How hard it thinks, in the model's menu: a slider of the levels, the one
// chosen said at its head (and what it is on now, while another is chosen)
// — as Antigravity's picker has it (doc UI item 24, 11-26), no gradient. A
// tap or a drag on it; ← → anywhere in the menu move it too (the menu's own
// keys, as Claude Code's picker).
function EffortSlider({ levels, value, now, onPick }: { levels: readonly string[]; value?: string; now?: string; onPick: (level: string) => void }) {
  const track = useRef<HTMLDivElement>(null)
  const n = levels.length
  // (-1: none known — nothing marked, rather than the lowest said to be it. Review b8-3.)
  const i = levels.indexOf(value ?? '')
  const pos = (k: number) => (n > 1 ? (k / (n - 1)) * 100 : 100)
  const at = (x: number) => {
    const r = track.current?.getBoundingClientRect()
    if (!r || r.width <= 0 || n < 2) return levels[n - 1]
    return levels[Math.round(Math.min(1, Math.max(0, (x - r.left) / r.width)) * (n - 1))]
  }
  const pick = (l: string | undefined) => {
    if (l && l !== value) onPick(l)
  }
  return (
    <div className="convo-effort">
      <div className="convo-effort-head">
        <span>{t('convo.effort')}</span>
        <span className="convo-effort-said">
          {now && value && now !== value && <span className="convo-effort-was">{t('convo.modelNowTag')} {effortName(now)}</span>}
          {value && <span className="convo-effort-value">{effortName(value)}</span>}
        </span>
      </div>
      <div
        ref={track}
        className="convo-effort-track"
        role="slider"
        tabIndex={0}
        aria-label={t('convo.effort')}
        aria-valuemin={0}
        aria-valuemax={Math.max(0, n - 1)}
        aria-valuenow={i >= 0 ? i : undefined}
        aria-valuetext={i >= 0 && value ? effortName(value) : undefined}
        onPointerDown={(e) => {
          e.preventDefault()
          e.currentTarget.focus()
          e.currentTarget.setPointerCapture?.(e.pointerId)
          pick(at(e.clientX))
        }}
        onPointerMove={(e) => {
          if (e.currentTarget.hasPointerCapture?.(e.pointerId)) pick(at(e.clientX))
        }}
        onKeyDown={(e) => {
          // (Home / End: its ends. ← → are the menu's own, ↑ ↓ move on through the menu. Review b8-2.)
          if (e.key !== 'Home' && e.key !== 'End') return
          e.preventDefault()
          pick(levels[e.key === 'Home' ? 0 : n - 1])
        }}
      >
        <span className="convo-effort-rail" />
        {i >= 0 && <span className="convo-effort-fill" style={{ width: pos(i) + '%' }} />}
        {levels.map((l, k) => (
          <span key={l} className={'convo-effort-stop' + (k <= i ? ' is-on' : '')} style={{ left: pos(k) + '%' }} />
        ))}
        {i >= 0 && <span className="convo-effort-thumb" style={{ left: pos(i) + '%' }} />}
        {levels.map((l, k) => (
          <span key={l} className={'convo-effort-name' + (k === i ? ' is-current' : '')} style={{ left: pos(k) + '%' }} aria-hidden="true">
            {effortName(l)}
          </span>
        ))}
      </div>
    </div>
  )
}

function compactThreshold(window: number, agentKind?: string, observedPre?: number, configuredAt?: number): { at: number; pct: number; source: 'setting' | 'observed' | 'estimate' } {
  if (configuredAt && configuredAt > 0 && configuredAt <= window) {
    return { at: configuredAt, pct: Math.round((configuredAt / window) * 100), source: 'setting' }
  }
  if (observedPre && observedPre >= window * 0.5 && observedPre <= window * 0.98) {
    return { at: observedPre, pct: Math.round((observedPre / window) * 100), source: 'observed' }
  }
  const kind = (agentKind ?? '').toLowerCase()
  const ratio = kind === 'codex' ? 0.9 : kind === 'claude' && window <= 200_000 ? 0.835 : 0.8
  const at = Math.round(window * ratio)
  return { at, pct: Math.round(ratio * 100), source: 'estimate' }
}

// The composer's place for its pane's model (the workbench's): the page
// builds the composer, the conversation it is put in fills this.
const ComposerSlotOf = createContext<((el: HTMLElement | null) => void) | null>(null)
export const ComposerEnvSlotOf = createContext<((el: HTMLElement | null) => void) | null>(null)
// True while the inline terminal view hides the composer dock without
// unmounting <ComposerBox> so uploads, dictation, and history overlays survive.
export const ComposerHiddenCtx = createContext<boolean>(false)
export function ComposerModelSlot({ shown }: { shown: boolean }) {
  const set = useContext(ComposerSlotOf)
  return set && shown ? <span className="composer-model" ref={set} /> : null // (hidden, as by is-held, is-asked, is-paneled: none)
}
export function ComposerEnvTrailingSlot() {
  const set = useContext(ComposerEnvSlotOf)
  return set ? <span className="composer-env-trailing" ref={set} /> : null
}

function Runs({ head, statusAt, modelAt, envAt, quiet, meta, goal, active, mode, model, effort, quota, via, auth, agentKind, compactPre, onSide, openRunsRequest }: { head?: boolean; statusAt?: HTMLElement | null; modelAt?: HTMLElement | null; envAt?: HTMLElement | null; quiet?: boolean; meta: ConvoMeta; goal?: string; active: boolean; mode?: ModeSwitch; model?: ModelSwitch; effort?: EffortSwitch; quota?: QuotaOf; via?: string; auth?: string; agentKind?: string; compactPre?: number; onSide?: () => void; openRunsRequest?: { seq: number; kind: 'ctx' | 'model' | 'effort' | 'mode' | 'side' } | null }) {
  const [open, setOpen] = useState<false | 'ctx' | 'model' | 'effort' | 'mode'>(false) // (which of its pop-ups)
  const lastOpenRunsSeqRef = useRef(0)
  const openRunsRef = useRef<{
    onSide?: () => void
    model?: ModelSwitch
    effort?: EffortSwitch
    mode?: ModeSwitch
    locked: boolean
  }>({ locked: false })
  const [modelFilter, setModelFilter] = useState('')
  // (Another agent bound meanwhile — the pane's program changed: its model and effort menus, of the one before, closed;
  // opened again, the list read is the new one's.)
  useEffect(() => {
    setOpen((o) => (o === 'model' || o === 'effort' ? false : o))
  }, [model?.of])
  useEffect(() => {
    if (open !== 'model') setModelFilter('')
  }, [open])
  const [effortsOf, setEffortsOf] = useState('') // (a Codex's model whose efforts show, chosen with it)
  // The model menu's choice, held while it is open: a model and how hard it
  // thinks are chosen there together and taken at once, by its button — one
  // switch, one wait (11-13; before, each click switched and closed it).
  // Cleared as it opens and closes. (going: what a switch asked for is
  // going to, said on the chip until it ends.)
  const [stage, setStage] = useState<{ model?: string; effort?: string }>({})
  const [going, setGoing] = useState('')
  const applyBtn = useRef<HTMLButtonElement>(null)
  useEffect(() => setStage({}), [open])
  useEffect(() => {
    if (!model?.busy) setGoing('')
  }, [model?.busy])
  const box = useRef<HTMLDivElement>(null)
  const modelBox = useRef<HTMLDivElement>(null)
  const popHost = useRef<HTMLDivElement>(null)
  // (Its composer's place, while that is shown: hidden — a question in its place, the terminal panel over it — or
  // not there, null, and the model's and the mode's are the status bar's, as before; a bypass then in its header.
  // Review of 11-23: sent into a hidden box, the mode was nowhere.)
  const toComposer = !!modelAt
  // (The permission mode too, beside the model — as Claude Code says it under its own box, and T3 Code and
  // Codex's app in theirs: what the next message may do.)
  const modeToComposer = toComposer
  const inEnv = !head && !statusAt && toComposer && !!envAt
  // (Its composer's place come or gone while one of its menus is open — a dialog of the agent's own over the
  // composer, or gone: the chip it hangs from moved between the composer and the status bar, its menu with it,
  // the focus left on the page. Closed, the focus given to the chip where it is now. Review of 11-23.)
  const slotWas = useRef(modelAt)
  useEffect(() => {
    if (slotWas.current === modelAt) return
    slotWas.current = modelAt
    if (open !== 'model' && open !== 'effort' && open !== 'mode') return
    const which = open
    setOpen(false)
    requestAnimationFrame(() => {
      if (document.activeElement && document.activeElement !== document.body) return
      ;(which === 'model' ? modelBtn : which === 'effort' ? effortBtn : modeBtn).current?.focus()
    })
  }, [modelAt])
  const inside = (n: Node | null | undefined) => !!n && (!!box.current?.contains(n) || !!modelBox.current?.contains(n) || !!popHost.current?.contains(n))
  const ctxBtn = useRef<HTMLButtonElement>(null)
  const modelBtn = useRef<HTMLButtonElement>(null)
  const effortBtn = useRef<HTMLButtonElement>(null)
  const effortModelBtn = useRef<HTMLButtonElement>(null)
  const modeBtn = useRef<HTMLButtonElement>(null)
  if (open && !active) setOpen(false) // (behind a terminal tab: its Escape is the terminal's)
  if (open && quiet && open !== 'model' && open !== 'effort' && !(open === 'mode' && modeToComposer)) setOpen(false) // (its pane no longer in front: its row gone from the status bar — review of 11-23; the model's and the mode's are its composer's)
  if (open === 'model' && !model?.can && !model?.lockedNote) setOpen(false) // (it works now: no switching)
  if (open === 'effort' && !effort?.can) setOpen(false)
  if (open === 'mode' && !mode?.onPick) setOpen(false)
  // The model menu: its current one (else its first) takes the focus once
  // read; Up and Down go through it; closed by Escape, back to its button.
  const menu = useRef<HTMLDivElement>(null)
  const mergedNow = useRef(false)
  const moveEffort = useRef<(d: 1 | -1) => void>(() => {})
  const modelFailed = open === 'model' && model?.list === null && !!model?.unread && !model?.busy
  const listed = (open === 'model' && (!!model?.list || modelFailed)) || open === 'effort' || open === 'mode'
  useEffect(() => {
    // (Only where the focus still is with it: not taken back from where it went meanwhile.)
    if (!listed || !inside(document.activeElement)) return
    ;(menu.current?.querySelector<HTMLElement>('[aria-checked="true"]') ?? menu.current?.querySelector<HTMLElement>('button'))?.focus()
  }, [open, listed])
  const backDown = useRef(false)
  useEffect(() => {
    if (!open) return
    const away = (e: PointerEvent) => {
      if (inside(e.target as Node)) return
      swallowNextClick()
      setOpen(false)
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault()
        e.stopPropagation()
        if (open === 'model' && inside(document.activeElement)) modelBtn.current?.focus()
        if (open === 'effort' && inside(document.activeElement)) effortBtn.current?.focus()
        if (open === 'mode' && inside(document.activeElement)) modeBtn.current?.focus()
        if (open === 'ctx' && (inside(document.activeElement) || document.activeElement === document.body)) ctxBtn.current?.focus() // (opened from the model's menu too, its button gone: review b8-1)
        setOpen(false)
      } else if (open === 'model' && mergedNow.current && (e.key === 'ArrowLeft' || e.key === 'ArrowRight') && menu.current?.contains(document.activeElement)) {
        // (As in Claude Code's own picker: ← → for how hard it thinks, wherever the focus is in the list.)
        e.preventDefault()
        moveEffort.current(e.key === 'ArrowRight' ? 1 : -1)
      } else if ((open === 'model' || open === 'effort' || open === 'mode') && (e.key === 'ArrowDown' || e.key === 'ArrowUp') && menu.current?.contains(document.activeElement)) {
        // (The effort's slider a stop as well, review b8-2; a button disabled none — focus() would leave it where it is, b9-5.)
        const all = [...menu.current.querySelectorAll<HTMLElement>('button:not(:disabled), [role="slider"]')]
        const at = all.indexOf(document.activeElement as HTMLElement)
        e.preventDefault()
        all[(at + (e.key === 'ArrowDown' ? 1 : all.length - 1)) % all.length]?.focus()
      }
    }
    document.addEventListener('pointerdown', away, true)
    document.addEventListener('keydown', onKey, true)
    return () => {
      document.removeEventListener('pointerdown', away, true)
      document.removeEventListener('keydown', onKey, true)
    }
  }, [open])
  // (A pop-up open: no taller than the room above the line in what can be
  // seen, the keyboard up too — a phone's view shrinks then, not its page.)
  // (A narrow screen: from the bottom, over a dimmed page, as its other menus
  // are — not a box with the thread's words cut off around it. Decided as it opens.)
  const [sheet, setSheet] = useState(false)
  const popSide = useRef<{ open: typeof open; side: PopoverSide | null }>({ open: false, side: null })
  useLayoutEffect(() => {
    if (open) setSheet(matchMedia('(max-width: 640px)').matches)
    else popSide.current = { open: false, side: null }
  }, [open])
  useLayoutEffect(() => {
    if (!open) return
    const vv = window.visualViewport
    const dockEl = box.current?.closest('.convo-dock') as HTMLElement | null
    const dockContentWidth = (el: HTMLElement) => {
      const cs = getComputedStyle(el)
      return el.clientWidth - (parseFloat(cs.paddingLeft) || 0) - (parseFloat(cs.paddingRight) || 0)
    }
    const fit = (measuredDockW?: number) => {
      const holder = (open === 'model' || open === 'effort' || (open === 'mode' && modeToComposer)) && modelBox.current ? modelBox.current : box.current
      const pop = popHost.current?.querySelector<HTMLElement>('.convo-runs-pop')
      if (!pop || !holder) return
      // Portaled popups sit outside .convo-dock, so mirror @container convo-dock's
      // 560px / 470px content-box width breakpoints onto the popup element.
      const dockW = dockEl ? (measuredDockW ?? dockContentWidth(dockEl)) : Infinity
      pop.classList.toggle('is-dock-narrow-via', dockW <= 560)
      pop.classList.toggle('is-dock-narrow-branch', dockW <= 470)
      const seen = vv ? vv.height : window.innerHeight
      if (pop.classList.contains('is-sheet')) {
        pop.style.left = ''
        pop.style.top = ''
        pop.style.bottom = ''
        pop.style.maxHeight = Math.round(seen * 0.8) + 'px'
        return
      }
      const anchor = (open === 'model' ? (modelBtn.current ?? effortModelBtn.current) : open === 'effort' ? effortBtn.current : open === 'mode' ? modeBtn.current : ctxBtn.current) ?? holder
      const by = anchor.getBoundingClientRect()
      const vl = vv && Number.isFinite(vv.offsetLeft) ? vv.offsetLeft : 0
      const vt = vv && Number.isFinite(vv.offsetTop) ? vv.offsetTop : 0
      const vw = vv && Number.isFinite(vv.width) && vv.width > 0 ? vv.width : window.innerWidth
      const vh = vv && Number.isFinite(vv.height) && vv.height > 0 ? vv.height : window.innerHeight
      const pad = 12
      const gap = 6
      const w = pop.offsetWidth || (open === 'mode' ? 300 : 320)
      const lockedSide = popSide.current.open === open ? popSide.current.side : null
      const placed = placePopoverLeft(by, w, vl, vl + vw, { margin: pad, lockedSide })
      popSide.current = { open, side: placed.side }
      pop.style.left = Math.round(placed.left) + 'px'
      const roomAbove = by.top - vt - gap - pad
      const pane = head && !statusAt && holder === box.current ? box.current?.closest('.convo-main, .convo-split-pane')?.getBoundingClientRect() : undefined
      const end = Math.min(vt + vh, pane ? pane.bottom : Infinity)
      const roomBelow = end - by.bottom - gap - pad
      const below = (head && !statusAt && holder === box.current) || (roomAbove < 120 && roomBelow > roomAbove)
      if (below) {
        pop.style.top = Math.round(by.bottom + gap) + 'px'
        pop.style.bottom = 'auto'
        pop.style.maxHeight = Math.max(0, Math.round(roomBelow)) + 'px'
      } else {
        pop.style.top = 'auto'
        pop.style.bottom = Math.round(window.innerHeight - by.top + gap) + 'px'
        pop.style.maxHeight = Math.max(0, Math.round(roomAbove)) + 'px'
      }
    }
    const onResize = () => fit()
    fit()
    const ro = dockEl && typeof ResizeObserver !== 'undefined' ? new ResizeObserver((entries) => fit(entries[0]?.contentRect.width)) : null
    if (ro && dockEl) ro.observe(dockEl)
    vv?.addEventListener('resize', onResize)
    vv?.addEventListener('scroll', onResize)
    window.addEventListener('resize', onResize)
    return () => {
      ro?.disconnect()
      vv?.removeEventListener('resize', onResize)
      vv?.removeEventListener('scroll', onResize)
      window.removeEventListener('resize', onResize)
    }
  }, [open, sheet, head, statusAt, modelAt, modeToComposer, model?.list, model?.unread, model?.busy, model?.error, modelFilter, effortsOf, meta.model, meta.model_source])
  // Where its requests go, when that is not the model maker's own door:
  // the host, or, for Amazon's and Google's, which have no address of their
  // own to show, their name. "" is the quiet case, most of them.
  const where = via || (auth === 'bedrock' ? 'Amazon Bedrock' : auth === 'vertex' ? 'Google Vertex AI' : '')
  // merged: the model and how hard it thinks are chosen in one menu, which
  // the effort chip opens as well. Both must be there to switch, and the
  // agent must not already choose the two together (a Codex's picker
  // does: its efforts hang under each model instead).
  const merged = !!model?.can && !!effort?.can && !model?.efforts
  const explicitModel = model?.now || meta.model
  const pickerCurrent = !explicitModel && model?.fresh ? model.list?.find((x) => x.current)?.label : undefined
  const shownModel = explicitModel || pickerCurrent
  const shownModelSource = model?.now || pickerCurrent ? undefined : meta.model_source
  const shownEffort = effort?.now !== undefined ? effort.now : meta.effort
  // (The one it is on, as the rows tick it; and how hard it thinks now.)
  // When no confirmed model is known yet (unknown or speculative config default
  // before the first message), never mark a picker row as current so picking
  // any model enables Apply. When explicitModel is known (from a switch or
  // live conversation meta), match against it rather than a possibly stale
  // o.current cached up to 60s earlier.
  const matchesModelRow = (o: ModelOpt, target: string) =>
    o.label === rowByLog(model!.list!, target) ||
    o.label.toLowerCase() === target.toLowerCase() ||
    modelName(target).toLowerCase() === o.label.toLowerCase() ||
    (!!o.slug && target.toLowerCase() === o.slug.toLowerCase())
  const nowOf = (o: ModelOpt) =>
    !canMarkModelAsCurrent(shownModel, shownModelSource)
      ? false
      : model!.byLog
        ? o.label === rowByLog(model!.list!, shownModel!)
        : explicitModel
          ? matchesModelRow(o, explicitModel)
          : model!.fresh && model!.list!.some((x) => x.current)
            ? !!o.current
            : matchesModelRow(o, shownModel!)
  const nowRow = model?.list ? model.list.find(nowOf) : undefined
  const nowEffort = merged ? shownEffort : meta.effort?.toLowerCase()
  const toModel = stage.model ?? nowRow?.label
  const toRow = model?.list?.find((o) => o.label === toModel)
  const hasPerModelEfforts = !!mode?.opencode || !!model?.list?.some((o) => o.efforts?.length)
  const mergedEfforts: readonly string[] = hasPerModelEfforts ? (toRow?.efforts ?? []) : EFFORTS
  const modelMoved = !!toModel && toModel !== nowRow?.label
  // When switching to another model without explicitly changing effort, do NOT
  // invent or default an effort (e.g. "max"); models with no variants hide the
  // effort selector completely and send no effort at all.
  const rawToEffort = stage.effort ?? (merged && !modelMoved ? nowEffort : undefined)
  const toEffort =
    merged && hasPerModelEfforts
      ? mergedEfforts.length === 0
        ? undefined
        : rawToEffort && mergedEfforts.includes(rawToEffort)
          ? rawToEffort
          : undefined
      : rawToEffort
  const effortMoved =
    !!toEffort &&
    (model?.efforts
      ? !!stage.effort && (effortWord(stage.effort) !== nowEffort || modelMoved)
      : !!stage.effort && stage.effort !== nowEffort)
  const toShortModel = (() => {
    if (mode?.opencode && toRow?.desc && toRow.desc !== toRow.label.split('/')[0]) {
      return toRow.desc
    }
    const raw = toRow ? named(toRow)[0] : toModel
    if (!raw) return ''
    const slash = raw.lastIndexOf('/')
    return slash > 0 && slash < raw.length - 1 ? raw.slice(slash + 1) : raw
  })()
  const toSaid = [toShortModel, toEffort ? (model?.efforts ? t(Object.hasOwn(EFFORT_WORDS, toEffort) ? EFFORT_WORDS[toEffort] : 'convo.effort') : effortName(toEffort)) : ''].filter(Boolean).join(' · ')
  // Taken: the model and the effort in one switch (Claude Code's picker takes both
  // with one "s", a Codex's with its model, agy's via /model <id> or /effort <level>);
  // the effort alone, with the model it is on; the model alone, as before.
  mergedNow.current = merged
  moveEffort.current = (d) => {
    if (!mergedEfforts.length) return
    const i = Math.max(0, mergedEfforts.indexOf(toEffort ?? mergedEfforts[0]))
    setStage((st) => ({ ...st, effort: mergedEfforts[Math.min(mergedEfforts.length - 1, Math.max(0, i + d))] }))
  }
  const apply = () => {
    if (!model || model.busy || (!modelMoved && !effortMoved)) return
    setOpen(false)
    modelBtn.current?.focus()
    setGoing(toSaid)
    const explicitEffort = stage.effort && (!hasPerModelEfforts || mergedEfforts.includes(stage.effort)) ? stage.effort : undefined
    if (model.efforts) model.onPick(toModel!, stage.effort)
    else if ((mode?.agy || mode?.opencode || mode?.devin) && !modelMoved && effortMoved && toEffort) effort?.onPick(toEffort)
    else if ((mode?.agy || mode?.opencode || mode?.devin) && toModel) model.onPick(toModel, explicitEffort)
    else if (effortMoved && toModel) model.onPick(toModel, stage.effort)
    else if (effortMoved) effort?.onPick(stage.effort!)
    else model.onPick(toModel!)
  }
  const used = meta.context ?? 0
  // (Where it is not known: past the smaller window, the session has the
  // larger one. Known and filled past, it was not that one after all.)
  // (A Codex's chip: "Plan" while in plan mode, else its approval policy — with
  // an explicit auto-review suffix when approvals_reviewer === "auto_review".)
  const isCodexRuns = !!(mode?.codex || agentKind === 'codex')
  const codexAutoReview = isCodexAutoReview(meta, isCodexRuns)
  const collabNow = mode?.codex ? mode.now || meta.collab || 'default' : undefined
  const agyModeNow = mode?.agy ? mode.now || meta.mode : undefined
  const shownMode = isCodexRuns
    ? formatCodexModeLabel({
        meta,
        isCodex: true,
        collabNow,
        modeName,
        wrapAutoReview: (base) => t('convo.mode.autoReviewWrap', { mode: base }),
        autoReviewOnly: t('convo.mode.autoReviewOnly'),
      })
    : mode?.agy
      ? agyModeNow
        ? modeName(agyModeNow)
        : t('convo.modeTitle')
      : modeName((mode?.now || meta.mode) || 'default')
  const known = meta.window && used <= meta.window ? meta.window : 0
  const windows = known ? [known] : WINDOWS.filter((w) => w >= used || w === WINDOWS[WINDOWS.length - 1])
  // (The gauge: of its window, else of the smaller it may be.)
  const full = Math.min(1, used / windows[0])
  // (Where it compacts of itself, a mark on the gauge — as on the bar in its details.)
  const tick = used > 0 ? Math.min(1, compactThreshold(windows[0], agentKind, compactPre, meta.auto_compact).at / windows[0]) : 0
  // (Asking nothing before it acts: said in red where it is, not as any other mode — workbench 11-23.)
  const policyNow = isCodexRuns
    ? meta.mode || (mode?.now && mode.now !== 'default' && mode.now !== 'plan' ? mode.now : undefined)
    : mode?.now || meta.mode
  const { bypass, modeToneClass } = resolveComposerModeTone({
    isCodex: isCodexRuns,
    isAgy: !!mode?.agy,
    isOpenCode: !!mode?.opencode,
    collabNow,
    agyModeNow,
    policyNow,
    codexAutoReview,
  })
  const modeEl = (mode?.now || meta.mode || codexAutoReview || (mode?.codex && meta.collab) || (mode?.agy && mode.onPick)) &&
        (mode?.onPick || mode?.busy ? (
          <button
            ref={modeBtn}
            type="button"
            className={'convo-runs-item convo-runs-mode is-switch' + modeToneClass}
            aria-expanded={open === 'mode'}
            aria-haspopup="menu"
            aria-label={`${t('convo.modeTitle')}: ${shownMode}`}
            aria-disabled={mode.busy || undefined}
            aria-busy={mode.busy || undefined}
            title={t(codexAutoReview ? 'convo.modeSwitchAutoReview' : 'convo.modeSwitch')}
            onClick={() => !mode.busy && setOpen(open === 'mode' ? false : 'mode')} // (not disabled while busy: the focus it has stays)
          >
            {mode.busy ? <span className="convo-spin" aria-hidden="true" /> : <Shield size={14} className="convo-runs-mode-ic" aria-hidden="true" />}
            <span className="convo-runs-mode-name">{mode.busy ? t('convo.modeSwitching') : shownMode}</span>
            {!mode.busy && <ChevronsUpDown size={12} className="convo-runs-mode-caret" aria-hidden="true" />}
          </button>
        ) : (
          <span className={'convo-runs-item convo-runs-mode' + modeToneClass} title={t(codexAutoReview ? 'convo.modeHintAutoReview' : 'convo.modeHint')}>
            <Shield size={14} className="convo-runs-mode-ic" aria-hidden="true" />
            <span className="convo-runs-mode-name">{shownMode}</span>
          </span>
        ))
  const modePop = open === 'mode' && mode?.onPick && (
        <div
          className={'convo-runs-pop convo-models convo-modes is-portal' + (sheet ? ' is-sheet' : '')}
          role="menu"
          aria-label={t('convo.modeTitle')}
          ref={menu}
          onBlur={(e) => !inside(e.relatedTarget as Node | null) && setOpen(false)} // (Tab out of it: closed)
        >
          {(mode.codex ? CODEX_MODES : mode.agy ? AGY_MODES : mode.opencode ? OPENCODE_MODES : PICKED_MODES).map((m) => {
            const now = mode.codex ? collabNow === m : (mode.now || meta.mode || (mode.opencode ? 'build' : '')) === m
            return (
              <button
                key={m}
                type="button"
                role="menuitemradio"
                aria-checked={now}
                className={'convo-models-item is-mode' + (m === 'bypassPermissions' ? ' is-risky' : '')}
                onClick={() => {
                  setOpen(false)
                  modeBtn.current?.focus()
                  mode.onPick!(m) // (the one ticked too: what is ticked may be past; there already, nothing is pressed)
                }}
              >
                {(() => {
                  const Ic = MODE_ICON[m]
                  return <Ic size={16} className="convo-mode-ic" aria-hidden="true" />
                })()}
                <span className="convo-models-label">{mode.codex ? t(m === 'plan' ? 'convo.mode.plan' : 'convo.mode.codexDefault') : modeName(m)}</span>
                <span className="convo-models-desc">
                  {t(
                    mode.codex
                      ? m === 'plan'
                        ? 'convo.modeDesc.codexPlan'
                        : codexAutoReview
                          ? 'convo.modeDesc.codexDefaultAutoReview'
                          : 'convo.modeDesc.codexDefault'
                      : (`convo.modeDesc.${m}` as I18nKey),
                  )}
                </span>
                {now && <Check size={14} className="convo-mode-check" aria-hidden="true" />}
              </button>
            )
          })}
          {mode.codex && codexAutoReview && <p className="convo-runs-note">{t('convo.modeNoteCodexAutoReview')}</p>}
          {!mode.codex && !mode.opencode && <p className="convo-runs-note">{t('convo.modeNote')}</p>}
        </div>
      )
  const modelShowsEffort = !!shownEffort && !!shownModel && (merged || !model || !!(model.efforts && model.can) || !(effort?.can || effort?.busy))
  // The model and how hard it thinks: on the workbench in the composer, by its
  // send button, as T3 Code and Orca have it (the person, 11-23) — each pane's
  // in its own, in front or not; its menus open upwards from there.
  const chipView = modelChipView({
    metaModel: meta.model,
    modelNow: model?.now,
    pickerCurrent,
    hasModelSwitch: !!(model && !model.lockedNote),
    hasLockedNote: !!model?.lockedNote,
  })
  openRunsRef.current = { onSide, model, effort, mode, locked: chipView.locked }
  useEffect(() => {
    if (!openRunsRequest || openRunsRequest.seq <= lastOpenRunsSeqRef.current) return
    lastOpenRunsSeqRef.current = openRunsRequest.seq
    const cur = openRunsRef.current
    if (openRunsRequest.kind === 'side') {
      cur.onSide?.()
      return
    }
    if (openRunsRequest.kind === 'model') {
      if (cur.model && !cur.model.busy && !cur.locked) {
        cur.model.onOpen()
      }
      if (cur.model?.can || cur.model?.lockedNote) setOpen('model')
      return
    }
    if (openRunsRequest.kind === 'effort') {
      if (cur.effort?.can) setOpen('effort')
      else if (cur.model?.can || cur.model?.lockedNote) {
        if (cur.model && !cur.model.busy && !cur.locked) cur.model.onOpen()
        setOpen('model')
      }
      return
    }
    if (openRunsRequest.kind === 'mode') {
      if (cur.mode?.onPick) setOpen('mode')
      return
    }
    setOpen('ctx')
  }, [openRunsRequest])
  const chipModelLabel = (raw: string) => {
    if (model?.now && model.displayName) {
      return model.displayName
    }
    if (nowRow) {
      if (mode?.opencode && nowRow.desc && nowRow.desc !== nowRow.label.split('/')[0]) {
        return nowRow.desc
      }
      const [disp] = named(nowRow)
      if (disp) {
        const slash = disp.lastIndexOf('/')
        return slash > 0 && slash < disp.length - 1 ? modelName(disp.slice(slash + 1)) : disp
      }
    }
    if (!model?.now && meta.model_name) {
      return meta.model_name
    }
    const cleaned = modelShowsEffort && shownEffort ? raw.replace(new RegExp(`-${shownEffort}$`, 'i'), '') : raw
    return shortModelName(cleaned)
  }
  const modelChips = (
    <>
      {chipView.visible &&
        (chipView.clickable && model ? (
          <button
            ref={modelBtn}
            type="button"
            className="convo-runs-item convo-runs-model is-switch"
            aria-expanded={open === 'model'}
            aria-haspopup={chipView.locked ? 'dialog' : 'menu'}
            // (Not disabled while busy, as the mode's: a button disabled with the
            // focus on it loses it — Chrome 156 a frame later, measured on a
            // real one 2026-11-11 — and the focus leaving closes the menu this
            // very click opened. What it asks for is refused while busy.)
            aria-disabled={model.busy || undefined}
            aria-busy={model.busy || undefined}
            title={model.lockedNote ?? (chipView.useDefaultLabel ? t('convo.defaultModelExplain') : t(merged ? 'convo.modelEffortSwitch' : 'convo.modelSwitch'))}
            onClick={() => {
              // (Busy with a switch: not opened — what was picked from it would be let fall. One open may be closed.)
              if (model.busy && open !== 'model') return
              if (open !== 'model' && !chipView.locked) model.onOpen()
              setOpen(open === 'model' ? false : 'model')
            }}
          >
            {/* Merged: the model and how hard it thinks are the one choice,
                so they are the one chip — the menu behind them is one. */}
            {!(going && model.busy) && chipView.model && <ModelGlyph model={chipView.model} size={13} />}
            {going && model.busy ? (
              <span className="convo-runs-model-name">{t('convo.modelGoing', { what: going })}</span>
            ) : chipView.useDefaultLabel ? (
              <span className="convo-runs-model-name">{t('convo.defaultModel')}</span>
            ) : (
              <span className="convo-runs-model-label">
                <span className="convo-runs-model-name">{chipModelLabel(chipView.model!)}</span>
                {modelShowsEffort && <span className="convo-runs-model-effort">{effortName(shownEffort!)}</span>}
              </span>
            )}
            {going && model.busy ? <Loader size={12} className="convo-running-spin" aria-hidden="true" /> : !chipView.locked && <ChevronsUpDown size={12} aria-hidden="true" />}
          </button>
        ) : (
          <span
            className="convo-runs-item convo-runs-model"
            title={modelShowsEffort ? `${chipView.model} · ${t('convo.effort')}: ${effortName(shownEffort!)}` : chipView.model}
          >
            <ModelGlyph model={chipView.model!} size={13} />
            <span className="convo-runs-model-label">
              <span className="convo-runs-model-name">{chipModelLabel(chipView.model!)}</span>
              {modelShowsEffort && <span className="convo-runs-model-effort">{effortName(shownEffort!)}</span>}
            </span>
          </span>
        ))}
      {shownEffort && !modelShowsEffort &&
        (() => {
          const level = shownEffort // (what the switch took, else what the log says)
          return effort?.can || effort?.busy ? (
          <button
            ref={effortBtn}
            type="button"
            className="convo-runs-item convo-runs-effort is-switch"
            aria-expanded={open === (merged ? 'model' : 'effort')}
            aria-haspopup="menu"
            aria-label={t('convo.effort') + ': ' + effortName(level)}
            aria-disabled={effort.busy || undefined} // (not disabled: see the model's chip)
            aria-busy={effort.busy || undefined}
            title={t(merged ? 'convo.modelEffortSwitch' : 'convo.effortSwitch')}
            // (Merged: the one menu, the models read as the model chip reads them.)
            onClick={() => {
              const which = merged ? 'model' : 'effort'
              if (effort.busy && open !== which) return
              if (open !== which && merged) model!.onOpen()
              setOpen(open === which ? false : which)
            }}
          >
            <EffortSaid level={level} />
            <ChevronsUpDown size={12} aria-hidden="true" />
          </button>
          ) : model?.efforts && model.can ? (
            // (A Codex's: chosen with its model, in its menu — opened from here too.)
            <button
              ref={effortModelBtn}
              type="button"
              className="convo-runs-item convo-runs-effort is-switch"
              aria-expanded={open === 'model'}
              aria-haspopup="menu"
              aria-label={t('convo.effort') + ': ' + effortName(level)}
              title={t('convo.modelEffortSwitch')}
              onClick={() => {
                if (open !== 'model') model.onOpen()
                setOpen(open === 'model' ? false : 'model')
              }}
            >
              <EffortSaid level={level} />
              <ChevronsUpDown size={12} aria-hidden="true" />
            </button>
          ) : (
            <span className="convo-runs-item convo-runs-effort" title={t('convo.effort') + ': ' + effortName(level)}><EffortSaid level={level} /></span>
          )
        })()}
    </>
  )
  const modelPops = (
    <>
      {open === 'model' && model && model.lockedNote && (
        <div
          className={'convo-runs-pop convo-models is-portal' + (sheet ? ' is-sheet' : '')}
          role="dialog"
          aria-label={t('convo.model')}
          ref={menu}
          onBlur={(e) => !inside(e.relatedTarget as Node | null) && setOpen(false)}
        >
          {chipView.useDefaultLabel && <p className="convo-runs-note convo-models-default-note">{t('convo.defaultModelExplain')}</p>}
          <p className="convo-runs-note">{model.lockedNote}</p>
        </div>
      )}
      {open === 'model' && model && !model.lockedNote && (
        <div
          className={'convo-runs-pop convo-models is-portal' + (sheet ? ' is-sheet' : '')}
          role="menu"
          aria-label={t('convo.model')}
          ref={menu}
          onBlur={(e) => !inside(e.relatedTarget as Node | null) && setOpen(false)} // (Tab out of it: closed)
        >
          {chipView.showDefaultExplain && <p className="convo-runs-note convo-models-default-note">{t('convo.defaultModelExplain')}</p>}
          {model.list === null ? (
            model.unread && !model.busy ? (
              <div className="convo-models-err" role="status">
                <p className="convo-runs-note">{model.error || t('convo.modelUnread')}</p>
                {model.onRetry && (
                  <button
                    type="button"
                    className="btn btn-sm convo-models-retry"
                    onClick={() => {
                      // Keep focus inside the popup anchor while the retry button unmounts during loading.
                      ;(modelBtn.current ?? effortModelBtn.current)?.focus()
                      model.onRetry?.()
                    }}
                  >
                    {t('common.retry')}
                  </button>
                )}
              </div>
            ) : (
              <p className="convo-runs-note" role="status">{t('convo.modelReading')}</p>
            )
          ) : (
            <>
              {model.list.length > 10 && (
                <div className="convo-models-search">
                  <Search size={13} aria-hidden="true" />
                  <input
                    type="search"
                    value={modelFilter}
                    placeholder={t('convo.modelSearch')}
                    onChange={(e) => setModelFilter(e.target.value)}
                    onKeyDown={(e) => e.stopPropagation()}
                  />
                </div>
              )}
              {merged && effort && mergedEfforts.length > 0 && <p className="convo-models-group" aria-hidden="true">{t('convo.model')}</p>}
              <div className="convo-models-scroll">
                {model.list
                  .filter((o) => {
                    const q = modelFilter.trim().toLowerCase()
                    if (!q) return true
                    return (o.label + ' ' + (o.slug ?? '') + ' ' + (o.desc ?? '')).toLowerCase().includes(q)
                  })
                  .map((o) => {
              // (As its picker last said, which the log may not yet. A Codex's
              // log names it in small letters: "gpt-6-sol" is "GPT-6-Sol".)
              const now = nowOf(o)
              const chosen = (toModel ?? '') === o.label
              const [name, says] = named(o)
              // (The chosen one says how hard it will think, beside its name — as Antigravity's rows: doc UI item 24.)
              // (A Codex's, none chosen yet: the one it is on, by the word its log says. Review b8-4.)
              const rowEffort = model.efforts ? stage.effort ?? (now ? CODEX_EFFORTS.find((k) => effortWord(k) === nowEffort) : undefined) : toEffort
              const level = chosen && rowEffort && (merged || model.efforts) ? (model.efforts ? t(Object.hasOwn(EFFORT_WORDS, rowEffort) ? EFFORT_WORDS[rowEffort] : 'convo.effort') : effortName(rowEffort)) : ''
              // (Chosen, not taken: the button under the list takes it — the focus goes there.)
              const pick = (effort?: string) => {
                setStage((st) => ({ model: o.label, effort: effort ?? (model.efforts || hasPerModelEfforts ? undefined : st.effort) }))
                requestAnimationFrame(() => applyBtn.current?.focus())
              }
              return (
                <Fragment key={o.label}>
                  <button
                    type="button"
                    role="menuitemradio"
                    aria-checked={chosen}
                    aria-expanded={model.efforts ? effortsOf === o.label : undefined}
                    className={'convo-models-item is-model' + (now ? ' is-now' : '')}
                    title={o.label}
                    onClick={() => (model.efforts ? (setEffortsOf(o.label), setStage({ model: o.label })) : pick())}
                  >
                    <ModelGlyph model={o.label} desc={o.desc} size={15} />
                    <span className="convo-models-label">
                      {name}
                      {level && <span className="convo-models-level">{level}</span>}
                      {now && !chosen && <span className="convo-models-now">{t('convo.modelNowTag')}</span>}
                    </span>
                    {says && <span className="convo-models-desc">{says}</span>}
                    {chosen && <Check size={14} className="convo-model-check" aria-hidden="true" />}
                  </button>
                  {model.efforts && effortsOf === o.label && (
                    <div className="convo-models-efforts" role="group" aria-label={t('convo.effort')}>
                      {model.efforts.map((e) => (
                        <button key={e} type="button" role="menuitemradio" aria-checked={chosen && (stage.effort ? stage.effort === e : now && meta.effort?.toLowerCase() === effortWord(e))} className={'convo-models-effort' + ((chosen && (stage.effort ? stage.effort === e : now && meta.effort?.toLowerCase() === effortWord(e))) ? ' is-current' : '')} onClick={() => pick(e)}>
                          {t(Object.hasOwn(EFFORT_WORDS, e) ? EFFORT_WORDS[e] : 'convo.effort')}
                        </button>
                      ))}
                    </div>
                  )}
                </Fragment>
              )
            })}
              </div>
            </>
          )}
          {/* How hard it is asked to think, in the same menu as the model
              — as Claude Code's own picker has it (its slider sits under
              the models) and as the chat apps have come to. A Codex's
              efforts are already chosen with its model, above. */}
          {merged && effort && mergedEfforts.length > 0 && (
            <EffortSlider levels={mergedEfforts} value={toEffort} now={nowEffort} onPick={(e) => setStage((st) => ({ ...st, effort: e }))} />
          )}
          {/* (Where the usage is, from where the model is chosen — Antigravity's "View Usage": the context's pop-up.) */}
          {used > 0 && model.list !== null && (
            <button
              type="button"
              className="convo-models-usage"
              onClick={() => {
                // (The focus to the usage's own button — this one goes with the menu: review b8-1.)
                setOpen('ctx')
                ctxBtn.current?.focus()
              }}
            >
              <GaugeIcon size={14} aria-hidden="true" />
              <span>{t('convo.viewUsage')}</span>
              <ChevronRight size={14} aria-hidden="true" />
            </button>
          )}
          {model.list !== null && (() => {
            const applyLabel = modelMoved || effortMoved ? (modelMoved || model.efforts ? t('convo.applySwitch', { what: toSaid }) : t('convo.applyEffort', { e: effortName(toEffort!) })) : t('convo.applyNone')
            return (
              <div className="convo-models-foot">
                <p className="convo-runs-note">{t(merged ? 'convo.modelEffortOnly' : 'convo.modelOnly')}</p>
                <button ref={applyBtn} type="button" className="btn btn-primary convo-models-apply" disabled={model.busy || (!modelMoved && !effortMoved)} title={applyLabel} onClick={apply}>
                  <span className="convo-models-apply-text">{applyLabel}</span>
                </button>
              </div>
            )
          })()}
        </div>
      )}
      {open === 'effort' && effort && (
        <div
          className={'convo-runs-pop convo-models is-portal' + (sheet ? ' is-sheet' : '')}
          role="menu"
          aria-label={t('convo.effort')}
          ref={menu}
          onBlur={(e) => !inside(e.relatedTarget as Node | null) && setOpen(false)} // (Tab out of it: closed)
        >
          {EFFORTS.map((e) => (
            <button
              key={e}
              type="button"
              role="menuitemradio"
              aria-checked={(effort.now || meta.effort) === e}
              className="convo-models-item"
              onClick={() => {
                setOpen(false)
                effortBtn.current?.focus()
                effort.onPick(e)
              }}
            >
              <span className="convo-models-label">{effortName(e)}</span>
              {(effort.now || meta.effort) === e && <Check size={14} aria-hidden="true" />}
            </button>
          ))}
          <p className="convo-runs-note">{t('convo.effortOnly')}</p>
        </div>
      )}
    </>
  )
  const devinCost = meta.cost && (meta.cost.acu !== undefined || meta.cost.credits !== undefined) ? formatDevinCostParts(meta.cost, getLang(), { credits: (n) => t('convo.costCredits', { n }) }) : null
  const showCtxBtn = used > 0 || !!devinCost
  const ctxPop = open === 'ctx' && (
        <div className={'convo-runs-pop is-portal' + (sheet ? ' is-sheet' : '')} role="dialog" aria-label={t('convo.ctxTitle')}>
          {/* Blocks of one look each (11-14: three kinds of heading, a count
              said twice, a long note under every bar): this session — how
              full, of what window, the model, its last answer — then the
              account's quota, then the usage. */}
          {used > 0 && (
          <section className="convo-pop-sec">
            <h3 className="convo-pop-head">{t('convo.ctxHead')}</h3>
            {windows.length === 1 ? (
              (() => {
                const w = windows[0]
                const p = Math.min(100, Math.round((used / w) * 100))
                const ct = compactThreshold(w, agentKind, compactPre, meta.auto_compact)
                const left = ct.at - used
                const toCompact = ct.at > 0 ? used / ct.at : 0
                const compactHint = t(
                  ct.source === 'setting'
                    ? 'convo.ctxCompactHintSetting'
                    : ct.source === 'observed'
                      ? 'convo.ctxCompactHintObserved'
                      : 'convo.ctxCompactHint',
                  { at: tokens(ct.at), p: ct.pct },
                )
                return (
                  <div className="convo-runs-win">
                    <div className="convo-runs-row">
                      <span>{t('convo.ctxTitle')}</span>
                      <span title={t('convo.ctxTokens', { n: used.toLocaleString(getLang()) })}>{t('convo.ctxOfShort', { n: tokens(used), w: tokens(w), p })}</span>
                    </div>
                    <div className={'convo-runs-bar' + (p >= 90 || toCompact >= 0.96 ? ' is-danger' : p >= 80 || toCompact >= 0.85 ? ' is-warn' : '')}>
                      <span className="convo-runs-zone" style={{ left: Math.min(99, ct.pct) + '%' }} aria-hidden="true" />
                      <i style={{ width: p + '%' }} />
                      <em className="convo-runs-mark" style={{ left: Math.min(99, ct.pct) + '%' }} title={compactHint} />
                    </div>
                    <div className="convo-runs-compact" title={compactHint}>
                      <span className="convo-runs-compact-label">
                        <span className="convo-runs-tick" aria-hidden="true" />
                        <span>{t(ct.source === 'setting' ? 'convo.ctxCompactExactAt' : 'convo.ctxCompactAt', { at: tokens(ct.at) })}</span>
                      </span>
                      {left > 0 ? (
                        <span className={'convo-runs-compact-left' + (toCompact >= 0.85 ? ' is-warn' : '')}>
                          {t(ct.source === 'setting' ? 'convo.ctxCompactLeftExactShort' : 'convo.ctxCompactLeft', { n: tokens(left) })}
                        </span>
                      ) : (
                        <span className="convo-runs-soon">{t('convo.ctxCompactSoon')}</span>
                      )}
                    </div>
                  </div>
                )
              })()
            ) : (
              (() => {
                const [w0, w1] = windows
                const p0 = Math.min(100, Math.round((used / w0) * 100))
                const p1 = Math.min(100, Math.round((used / w1) * 100))
                const ct0 = compactThreshold(w0, agentKind, compactPre, meta.auto_compact)
                const ct1 = compactThreshold(w1, agentKind, compactPre, meta.auto_compact)
                const fmtAt = (ct: ReturnType<typeof compactThreshold>) => (ct.source === 'setting' ? '' : '~') + tokens(ct.at)
                const fmtLeft = (ct: ReturnType<typeof compactThreshold>) => {
                  const left = ct.at - used
                  return left > 0 ? t(ct.source === 'setting' ? 'convo.ctxCompactLeftExactShort' : 'convo.ctxCompactLeft', { n: tokens(left) }) : t('convo.ctxCompactSoon')
                }
                const compactTip = [
                  `${tokens(w0)}: ${fmtAt(ct0)} (${fmtLeft(ct0)})`,
                  `${tokens(w1)}: ${fmtAt(ct1)} (${fmtLeft(ct1)})`,
                ].join('\n')
                return (
                  <div className="convo-runs-win">
                    <div className="convo-runs-row">
                      <span>{t('convo.ctxTitle')}</span>
                      <span title={t('convo.ctxTokens', { n: used.toLocaleString(getLang()) })}>{tokens(used)}</span>
                    </div>
                    <p className="convo-runs-sub">{t('convo.ctxUnknownPct', { a: tokens(w0), pa: p0, b: tokens(w1), pb: p1 })}</p>
                    <div className="convo-runs-compact" title={compactTip}>
                      <span className="convo-runs-compact-label">{t('convo.ctxCompactTitle')}</span>
                      <span className={'convo-runs-compact-left' + (ct0.at > 0 && used / ct0.at >= 0.85 ? ' is-warn' : '')}>
                        {t('convo.ctxCompactMerged', { a: fmtAt(ct0), wa: tokens(w0), b: fmtAt(ct1), wb: tokens(w1) })}
                      </span>
                    </div>
                  </div>
                )
              })()
            )}
            {/* (A word on the window only where its size is not the model's own, known.) */}
            {!(known && meta.window_by === 'model') && (
              <p className="convo-runs-note">
                {known ? t(meta.window_by === 'request' ? 'convo.ctxNoteWide' : 'convo.ctxNoteSaid', { w: tokens(known) }) : t(windows.length > 1 ? 'convo.ctxNote' : 'convo.ctxNoteBig')}
              </p>
            )}
            {meta.model && (
              <div className="convo-runs-row">
                <span>{t('convo.model')}</span>
                <span title={meta.model}>{modelName(meta.model)}</span>
              </div>
            )}
            {/* (On a phone the row under the box leaves out the branch and where the
                requests go — 11-18, it was cut to "H" and "走 127.0.0": said here.) */}
            {meta.branch && (
              <div className="convo-runs-row is-narrow-only is-narrow-branch">
                <span>{t('convo.branchRow')}</span>
                <span>{meta.branch}</span>
              </div>
            )}
            {where && (
              <div className="convo-runs-row is-narrow-only is-narrow-via">
                <span>{t('convo.viaRow')}</span>
                <button
                  type="button"
                  className="convo-runs-via-link"
                  title={t('convo.viaHint', { host: where })}
                  onClick={() => {
                    setOpen(false)
                    openSettingsModal('subscriptions', { via: where })
                  }}
                >
                  {where}
                </button>
              </div>
            )}
            {meta.answer && <AnswerPart answer={meta.answer} />}
          </section>
          )}
          {!statusAt && <QuotaSection quota={quota} where={where} />}
          {/* (No cost read yet: nothing said — a line saying "no usage" under the context's count read as if that count were none.) */}
          {meta.cost && <CostPart cost={meta.cost} />}
        </div>
      )
  // Re-assert theme-color once a mobile Runs sheet scrim closes.
  useEffect(() => {
    if (!open || !sheet) return
    return () => refreshChromeColor()
  }, [open, sheet])
  // Portal open pop-ups to .term-root (outside .convo-dock / .convo whose
  // container-type: inline-size traps position: fixed, and outside split panes'
  // overflow: hidden) so viewport coordinates always anchor flush to the chip.
  const popRoot = open ? ((modelBox.current ?? box.current)?.closest('.term-root') as HTMLElement | null) ?? (typeof document !== 'undefined' ? document.body : null) : null
  const popPortal =
    open &&
    popRoot &&
    createPortal(
      <div className="convo-pop-portal" ref={popHost}>
        {sheet && (
          <div
            className="convo-runs-back"
            aria-hidden="true"
            tabIndex={-1}
            onPointerDown={(e) => {
              e.stopPropagation()
              backDown.current = true
            }}
            onClick={(e) => {
              e.preventDefault()
              e.stopPropagation()
              if (!backDown.current) return
              backDown.current = false
              setOpen(false)
            }}
          />
        )}
        {modelPops}
        {modePop}
        {ctxPop}
      </div>,
      popRoot,
    )
  const modelPart =
    modelAt &&
    createPortal(
      // (Its own box: the same rules of the focus and of Escape as the row's — see inside.)
      <div className="convo-runs in-composer" ref={modelBox} onBlur={(e) => (open === 'model' || open === 'effort' || open === 'mode') && !inside(e.relatedTarget as Node | null) && setOpen(false)}>
        {modeEl}
        {modelChips}
      </div>,
      modelAt,
    )
  // (A pane not in front, on the workbench: what it runs is said when it is in front, on the status bar — but a
  // bypass, in red, always: in its composer, else in its header. Said only there, not a button: pressed, the pane
  // comes in front first and the status bar has the button — review of 11-23.)
  if (quiet)
    return (
      <>
        {modelPart}
        {popPortal}
        {bypass && !modeToComposer && (
          <div className="convo-runs in-head is-bypass-mark">
            <span className="convo-runs-item convo-runs-mode is-bypass" title={t('convo.modeHint')}>
              {shownMode}
            </span>
          </div>
        )}
      </>
    )
  if (statusAt === null)
    return (
      <>
        {modelPart}
        {popPortal}
      </>
    ) // (the status bar's place not there yet)
  if (inEnv && modeToComposer && toComposer && !goal && !onSide && !where && !showCtxBtn) {
    return (
      <>
        {modelPart}
        {popPortal}
      </>
    )
  }
  if (!head && !statusAt && toComposer && !goal && !onSide && !meta.branch && !where && !showCtxBtn) {
    return (
      <>
        {modelPart}
        {popPortal}
      </>
    )
  }
  const row = (
    // (The focus gone elsewhere, as by Tab, while the model menu is open, the list read or not: closed.)
    <div className={'convo-runs' + (used > 0 ? ' has-ctx' : '') + (statusAt ? ' in-status' : head ? ' in-head' : inEnv ? ' in-env' : '')} ref={box} onBlur={(e) => (open === 'model' || open === 'effort' || open === 'mode') && !inside(e.relatedTarget as Node | null) && setOpen(false)}>
      {!modeToComposer && modeEl}
      {goal && (
        // (A Codex's goal: how it goes and what it has used, as its footer says.)
        <span className="convo-runs-item convo-runs-goal" title={goal}>
          <span className="convo-runs-goal-text">{goalSaid(goal)}</span>
        </span>
      )}
      {onSide && (
        // (A side question (/btw): the thread's own, beside the composer — a Claude Code's.)
        <button type="button" className="convo-runs-item convo-runs-side is-switch" onClick={onSide} aria-label={t('side.item')} title={t('side.note')}>
          <MessageSquarePlus size={13} aria-hidden="true" />
          <span className="convo-runs-side-name">{t('side.item')}</span>
        </button>
      )}
      {!head && !inEnv && <span className="spacer" />}
      {/* (In the header the branch and where requests go are the status bar's; inEnv delegates branch to composer-env-footer.) */}
      {meta.branch && !head && !inEnv && (
        <span className="convo-runs-item convo-runs-branch" title={t('convo.branch', { b: meta.branch })}>
          <GitBranch size={13} aria-hidden="true" />
          <span className="convo-runs-branch-name">{meta.branch}</span>
        </span>
      )}
      {!toComposer && modelChips}
      {/* Where its requests go, when that is somewhere of the person's own
          choosing: the host and nothing else of the address. */}
      {where && !head && (
        <button
          type="button"
          className="convo-runs-item convo-runs-via"
          aria-label={t('convo.via', { host: where })}
          title={t('convo.viaHint', { host: where })}
          onClick={() => openSettingsModal('subscriptions', { via: where })}
        >
          <Waypoints size={13} className="convo-runs-via-icon" aria-hidden="true" />
          <span className="convo-runs-via-text">{t('convo.via', { host: where })}</span>
          <span className="convo-runs-via-host" aria-hidden="true">{where}</span>
        </button>
      )}
      {showCtxBtn && (
        <button
          ref={ctxBtn}
          type="button"
          className="convo-runs-item convo-runs-ctx"
          aria-expanded={open === 'ctx'}
          aria-label={used > 0 ? t('convo.ctxLabel', { n: tokens(used) }) : devinCost!.summary}
          title={used > 0 ? t('convo.ctxLabel', { n: tokens(used) }) : devinCost!.summary}
          onClick={() => setOpen(open === 'ctx' ? false : 'ctx')}
        >
          {used > 0 ? (
            <>
              <Gauge part={full} tick={tick} />
              {tokens(used)}
            </>
          ) : (
            devinCost!.acu ?? devinCost!.credits
          )}
        </button>
      )}
    </div>
  )
  return (
    <>
      {modelPart}
      {statusAt ? createPortal(row, statusAt) : inEnv && envAt ? createPortal(row, envAt) : row}
      {popPortal}
    </>
  )
}

// The subscription's quota (5 hours, the week), as Claude Code keeps it on
// the host (plans/3c-quota.md): read when the popover opens and each minute
// while it is open (that program writes it once a minute), kept a minute
// across openings. The account's, whichever session says it.
interface QuotaGroup {
  name: string
  five_hour?: { used: number; resets_at: number; at?: number }
  weekly?: { used: number; resets_at: number; at?: number }
}
interface Quota {
  known: boolean
  updated_at?: number // (unix seconds)
  plan?: string
  account?: string
  remaining_credits?: number
  five_hour?: { used: number; resets_at: number; at?: number }
  daily?: { used: number; resets_at: number; at?: number }
  weekly?: { used: number; resets_at: number; at?: number }
  monthly?: { used: number; resets_at: number; at?: number }
  weekly_scoped?: SubQuotaScopedLimit[]
  groups?: QuotaGroup[]
  credits?: SubQuotaCredits
  read_failed?: boolean
  account_state?: 'confirmed' | 'unknown'
  pre_login?: boolean
  host_account?: string
  host_signed_out?: boolean
  account_mismatch?: boolean
  shared_server?: boolean
  account_count?: number
  other_accounts?: AgyOtherAccountQuota[]
}
// (Whence it is: a Claude Code or agy session's, read from the host; a Codex
// session's, as its log said it: meta.quota.)
type QuotaOf = { sid: string; session: string; agent?: 'agy'; hostId?: number } | { codex: true; said?: ConvoQuota }
const QUOTA_EVERY = 60000
const QUOTA_MODE_EVENT = 'corral:quota-mode'
function useQuotaDisplayMode(): [QuotaDisplayMode, (next: QuotaDisplayMode) => void] {
  const [mode, setMode] = useState<QuotaDisplayMode>(() =>
    typeof readQuotaDisplayMode === 'function' ? readQuotaDisplayMode() : 'remaining',
  )
  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.addEventListener !== 'function') return
    const sync = () => {
      if (typeof readQuotaDisplayMode === 'function') setMode(readQuotaDisplayMode())
    }
    window.addEventListener(QUOTA_MODE_EVENT, sync)
    window.addEventListener('storage', sync)
    return () => {
      window.removeEventListener(QUOTA_MODE_EVENT, sync)
      window.removeEventListener('storage', sync)
    }
  }, [])
  const update = (next: QuotaDisplayMode) => {
    setMode(next)
    if (typeof writeQuotaDisplayMode === 'function') writeQuotaDisplayMode(next)
    if (typeof window !== 'undefined' && typeof window.dispatchEvent === 'function') {
      window.dispatchEvent(new Event(QUOTA_MODE_EVENT))
    }
  }
  return [mode, update]
}
type QuotaSeen = { at: number; q: Quota | 'failed'; last?: Quota; lastAt?: number; n: number; cachedOnly?: boolean }
const quotaSeen = new Map<string, QuotaSeen>()
type QuotaKeyMeta = { provider: SyncQuotaProvider; hostId?: number; sid: string; session: string; agent?: 'agy' }
const quotaKeyMeta = new Map<string, QuotaKeyMeta>()
type QuotaObserver = {
  key: string
  sid: string
  session: string
  agent?: 'agy'
  cachedOnly: boolean
  setSeen: (v: QuotaSeen) => void
}
const quotaObservers = new Set<QuotaObserver>()
// (One read at a time for a session, whoever asks; each numbered, so that
// one answered late never stands over a later one.)
const quotaAsked = new Map<string, Promise<QuotaSeen>>()
const quotaInvalidatedFloorN = new Map<string, number>()
const agyWatchedLiveAskedAt = new Map<string, number>()
const agyChipCacheCheckedAt = new Map<string, number>()
const agyUnknownLiveProbedAt = new Map<string, number>()
let quotaN = 0

function agyHostScopeKey(sid: string, hostId?: number): string {
  return hostId && hostId > 0 ? 'host:' + hostId : 'sid:' + sid
}

function noteAgyWatchedLiveAt(scopeKey: string, atMs: number) {
  const prev = agyWatchedLiveAskedAt.get(scopeKey) ?? 0
  if (atMs > prev) agyWatchedLiveAskedAt.set(scopeKey, atMs)
  if (agyWatchedLiveAskedAt.size > 100) agyWatchedLiveAskedAt.delete(agyWatchedLiveAskedAt.keys().next().value!)
}

function noteAgyChipCacheCheckedAt(key: string, atMs: number) {
  const prev = agyChipCacheCheckedAt.get(key) ?? 0
  if (atMs > prev) agyChipCacheCheckedAt.set(key, atMs)
  if (agyChipCacheCheckedAt.size > 100) agyChipCacheCheckedAt.delete(agyChipCacheCheckedAt.keys().next().value!)
}

function noteAgyUnknownLiveProbedAt(key: string, atMs: number) {
  const prev = agyUnknownLiveProbedAt.get(key) ?? 0
  if (atMs > prev) agyUnknownLiveProbedAt.set(key, atMs)
  if (agyUnknownLiveProbedAt.size > 100) agyUnknownLiveProbedAt.delete(agyUnknownLiveProbedAt.keys().next().value!)
}

function applySyncedQuotaToKey(key: string, ev: SubscriptionQuotaSyncEvent): QuotaSeen | undefined {
  if (ev.provider !== 'agy') return quotaSeen.get(key)
  const cur = quotaSeen.get(key)
  const curQ = cur && cur.q !== 'failed' ? cur.q : cur?.last
  const curAcct = (curQ?.account ?? '').trim().toLowerCase()
  const evAcct = (ev.quota.account ?? '').trim().toLowerCase()
  if (curAcct && evAcct && curAcct !== evAcct) return cur
  if (!shouldApplyQuotaSync(cur?.q, cur?.last, ev.updated_at)) return cur
  const incoming = buildSyncedQuotaEntry<Quota>(cur, ev, Date.now())
  const { entry, changed } = mergeQuotaSeen(cur, incoming, ++quotaN)
  if (!changed) return cur
  quotaSeen.set(key, entry)
  if (quotaSeen.size > 50) quotaSeen.delete(quotaSeen.keys().next().value!)
  return entry
}

function registerQuotaKeyMeta(key: string, meta: QuotaKeyMeta): QuotaSeen | undefined {
  const prev = quotaKeyMeta.get(key)
  const hostId = meta.hostId && meta.hostId > 0 ? meta.hostId : prev?.hostId
  quotaKeyMeta.set(key, { ...meta, hostId })
  if (quotaKeyMeta.size > 100) quotaKeyMeta.delete(quotaKeyMeta.keys().next().value!)
  if (meta.provider === 'agy' && hostId && hostId > 0) {
    const synced = getLatestSyncedQuota('agy', hostId)
    if (synced) return applySyncedQuotaToKey(key, synced)
  }
  return quotaSeen.get(key)
}

onSubscriptionQuotaSync((ev) => {
  if (ev.provider !== 'agy') return
  if (ev.host_id > 0 && ev.updated_at > 0) {
    noteAgyWatchedLiveAt('host:' + ev.host_id, ev.updated_at * 1000)
  }
  const keysToCheck = new Set<string>([...quotaSeen.keys(), ...quotaKeyMeta.keys()])
  for (const obs of quotaObservers) keysToCheck.add(obs.key)
  for (const key of keysToCheck) {
    const meta = quotaKeyMeta.get(key)
    const provider: SyncQuotaProvider = meta?.provider ?? (key.endsWith(' agy') ? 'agy' : 'claude')
    if (provider !== 'agy') continue
    const hostId = meta?.hostId
    if (hostId && hostId > 0) {
      if (hostId !== ev.host_id) continue
      const prev = quotaSeen.get(key)
      const next = applySyncedQuotaToKey(key, ev)
      if (next && next !== prev) {
        for (const obs of quotaObservers) {
          if (obs.key === key) obs.setSeen(next)
        }
      }
    } else {
      const cur = quotaSeen.get(key)
      if (!shouldApplyQuotaSync(cur?.q, cur?.last, ev.updated_at)) continue
      if (cur) quotaSeen.set(key, { ...cur, at: 0 })
      agyChipCacheCheckedAt.delete(key)
      const matchingObs: QuotaObserver[] = []
      for (const obs of quotaObservers) {
        if (obs.key === key) matchingObs.push(obs)
      }
      if (!matchingObs.length) continue
      const first = matchingObs[0]
      void askQuota(first.sid, first.session, first.key, first.agent, true).then((v) => {
        for (const obs of matchingObs) {
          if (quotaObservers.has(obs)) obs.setSeen(v)
        }
      })
    }
  }
})

onSubscriptionQuotaInvalidate((ev) => {
  if (ev.provider !== 'claude' && ev.provider !== 'agy') return
  const keysToCheck = new Set<string>([...quotaSeen.keys(), ...quotaKeyMeta.keys()])
  for (const obs of quotaObservers) keysToCheck.add(obs.key)
  for (const key of keysToCheck) {
    if (ev.source_key && ev.source_key === key) continue
    const meta = quotaKeyMeta.get(key)
    const provider: SyncQuotaProvider = meta?.provider ?? (key.endsWith(' agy') ? 'agy' : 'claude')
    if (provider !== ev.provider) continue
    const hostId = meta?.hostId
    if (hostId && hostId > 0 && hostId !== ev.host_id) continue
    const cur = quotaSeen.get(key)
    if (provider === 'claude' && cur && !shouldApplyQuotaSync(cur.q, cur.last, ev.updated_at)) continue
    // Invalidate before checking document.hidden so hidden tabs also drop any
    // in-flight pre-switch request and mark cached age stale immediately.
    quotaInvalidatedFloorN.set(key, quotaN + 1)
    if (quotaInvalidatedFloorN.size > 100) quotaInvalidatedFloorN.delete(quotaInvalidatedFloorN.keys().next().value!)
    quotaAsked.delete(key)
    quotaAsked.delete(key + ' cached')
    agyChipCacheCheckedAt.delete(key)
    agyUnknownLiveProbedAt.delete(key)
    if (cur) {
      // Mark entry stale without overwriting its payload so a host switched to
      // another account re-fetches its own actual quota instead of showing another account's numbers.
      quotaSeen.set(key, { ...cur, at: 0 })
    }
    if (typeof document !== 'undefined' && document.hidden) continue
    const matchingObs: QuotaObserver[] = []
    for (const obs of quotaObservers) {
      if (obs.key === key) matchingObs.push(obs)
    }
    if (!matchingObs.length) continue
    const first = matchingObs[0]
    const cachedOnly = matchingObs.every((o) => o.cachedOnly)
    void askQuota(first.sid, first.session, first.key, first.agent, cachedOnly).then((v) => {
      for (const obs of matchingObs) {
        if (quotaObservers.has(obs)) obs.setSeen(v)
      }
    })
  }
})

onAuthChange(() => {
  quotaSeen.clear()
  quotaKeyMeta.clear()
  quotaInvalidatedFloorN.clear()
  agyWatchedLiveAskedAt.clear()
  agyChipCacheCheckedAt.clear()
  agyUnknownLiveProbedAt.clear()
  clearLatestSyncedQuota()
})
function askQuota(
  sid: string,
  session: string,
  key: string,
  agent?: 'agy',
  cachedOnly = false,
  skipHostLiveThrottle = false,
): Promise<QuotaSeen> {
  if (agent === 'agy' && !cachedOnly && !skipHostLiveThrottle) {
    noteAgyWatchedLiveAt(agyHostScopeKey(sid, quotaKeyMeta.get(key)?.hostId), Date.now())
  }
  const reqKey = cachedOnly ? key + ' cached' : key
  const going = quotaAsked.get(reqKey)
  if (going) return going
  const n = ++quotaN
  const keep = (v: Omit<QuotaSeen, 'n'>) => {
    if (n < (quotaInvalidatedFloorN.get(key) ?? 0)) {
      return quotaSeen.get(key) ?? { ...v, n }
    }
    const was = quotaSeen.get(key)
    const { entry, changed } = mergeQuotaSeen(was, v, n, { enforceTimestampMonotonicity: agent === 'agy' })
    if (changed) {
      quotaSeen.set(key, entry)
      if (quotaSeen.size > 50) quotaSeen.delete(quotaSeen.keys().next().value!)
      for (const obs of quotaObservers) {
        if (obs.key === key) obs.setSeen(entry)
      }
    }
    return quotaSeen.get(key) ?? entry
  }
  const qAgent = agent ? '&agent=' + encodeURIComponent(agent) : ''
  const qCached = cachedOnly ? '&cached=1' : ''
  const p = api<Quota>('GET', `/api/sessions/${encodeURIComponent(sid)}/conversation/quota?session=${encodeURIComponent(session)}${qAgent}${qCached}`, undefined, { timeoutMs: 36000 })
    .then(
      (q) => {
        const nowMs = Date.now()
        const capturedMs = q.updated_at && q.updated_at > 0 ? Math.min(q.updated_at * 1000, nowMs) : undefined
        const preserveCachedLast = shouldPreserveQuotaLast(quotaSeen.get(key)?.last, q, cachedOnly)
        return keep({
          at: nowMs,
          q,
          last: q.known ? q : preserveCachedLast ? quotaSeen.get(key)?.last : undefined,
          lastAt: q.known
            ? capturedMs ?? (q.read_failed ? quotaSeen.get(key)?.lastAt : nowMs)
            : preserveCachedLast
              ? quotaSeen.get(key)?.lastAt
              : undefined,
          cachedOnly,
        })
      },
      // (Failed: what was read before, as it is now, still shown, said to be of then.)
      () => keep({ at: Date.now(), q: 'failed', last: quotaSeen.get(key)?.last, lastAt: quotaSeen.get(key)?.lastAt, cachedOnly }),
    )
    .finally(() => {
      if (quotaAsked.get(reqKey) === p) quotaAsked.delete(reqKey)
    })
  quotaAsked.set(reqKey, p)
  return p
}

function QuotaSeenView({ seen, agent }: { seen?: QuotaSeen; agent?: 'agy' }) {
  const shown = !seen ? undefined : seen.q === 'failed' ? seen.last : seen.q.known ? seen.q : undefined
  const readFailed = seen?.q === 'failed' || (seen !== undefined && !!seen.q.read_failed)
  const failedAt = shown?.updated_at || (seen?.lastAt ?? 0) / 1000
  const plan = pickQuotaPlan(shown, seen && seen.q !== 'failed' ? seen.q.plan : undefined)
  const now = Date.now() / 1000
  const stale = shown?.updated_at && now - shown.updated_at > 1200 ? now - shown.updated_at : 0 // (seconds; said as a span: "3d 6h", not "4689 minutes")
  const showAge = !!shown?.updated_at && !stale && !readFailed && (agent === 'agy' || !!(shown.groups && shown.groups.length > 0))
  return (
    <QuotaView shown={shown} plan={plan}>
      {!seen && <p className="convo-runs-note">{t('quota.reading')}</p>}
      {seen && !shown && <p className="convo-runs-note">{t(readFailed ? 'quota.failed' : 'quota.none')}</p>}
      {readFailed && shown && <p className="convo-runs-note">{t('quota.failedKept', { at: quotaClock(failedAt) })}</p>}
      {!!stale && <p className="convo-runs-note">{t('quota.stale', { d: untilShort(stale) })}</p>}
      {showAge && (
        <p className="convo-runs-note" title={quotaClock(shown.updated_at!)}>
          {t('quota.updatedAt', { at: relTime(shown.updated_at!) })}
        </p>
      )}
    </QuotaView>
  )
}

// (Keyed by its session where it is drawn: another session, another one.)
// Context popover: reads when opened (reusing non-failed cache < 1 min) and every minute while open.
function QuotaPart({ sid, session, agent }: { sid: string; session: string; agent?: 'agy' }) {
  useRedraw(30000)
  const key = sid + ' ' + session + (agent ? ' ' + agent : '')
  const [seen, setSeen] = useState(() => {
    const was = quotaSeen.get(key)
    return was && !was.cachedOnly ? was : undefined
  })
  useEffect(() => {
    let live = true
    const obs: QuotaObserver = { key, sid, session, agent, cachedOnly: false, setSeen: (v) => live && setSeen(v) }
    quotaObservers.add(obs)
    // (Opened: what was read in the last minute, if any; each minute after, read.)
    const look = (opened: boolean) => {
      const was = quotaSeen.get(key)
      if (opened && was && !was.cachedOnly && was.q !== 'failed' && Date.now() - was.at < QUOTA_EVERY) return setSeen(was)
      void askQuota(sid, session, key, agent).then((v) => live && setSeen(v))
    }
    look(true)
    const timer = setInterval(() => look(false), QUOTA_EVERY)
    return () => {
      live = false
      quotaObservers.delete(obs)
      clearInterval(timer)
    }
  }, [key, sid, session, agent])
  return <QuotaSeenView seen={seen} agent={agent} />
}

// Passive quota observer for Dock Info and SessionCard: no timers; reads at most
// once upon becoming visible for the active conversation if quotaSeen has no
// entry or its timestamp (success or failure) is older than QUOTA_BAR_EVERY.
export function attachPassiveQuota<T extends { at: number }>(opts: {
  active: boolean
  maxAgeMs?: number
  readCached: () => T | undefined
  onSeen: (v: T) => void
  fetchQuota: () => Promise<T>
  isHidden?: () => boolean
  addVisibilityListener?: (fn: () => void) => () => void
  now?: () => number
}): () => void {
  if (!opts.active) return () => {}
  const maxAgeMs = opts.maxAgeMs ?? QUOTA_BAR_EVERY
  const isHidden = opts.isHidden ?? (() => typeof document !== 'undefined' && document.hidden)
  const addVis =
    opts.addVisibilityListener ??
    ((fn) => {
      if (typeof document === 'undefined') return () => {}
      document.addEventListener('visibilitychange', fn)
      return () => document.removeEventListener('visibilitychange', fn)
    })
  const now = opts.now ?? (() => Date.now())
  let live = true
  const check = () => {
    if (!live || isHidden()) return
    const was = opts.readCached()
    if (was && now() - was.at < maxAgeMs) {
      opts.onSeen(was)
      return
    }
    void opts.fetchQuota().then((v) => live && opts.onSeen(v))
  }
  check()
  const removeVis = addVis(check)
  return () => {
    live = false
    removeVis()
  }
}

function QuotaPassivePart({ sid, session, agent, active }: { sid: string; session: string; agent?: 'agy'; active: boolean }) {
  const key = sid + ' ' + session + (agent ? ' ' + agent : '')
  const [seen, setSeen] = useState(() => {
    const was = quotaSeen.get(key)
    return was && !was.cachedOnly ? was : undefined
  })
  useEffect(() => {
    let live = true
    const obs: QuotaObserver = { key, sid, session, agent, cachedOnly: false, setSeen: (v) => live && setSeen(v) }
    if (active) quotaObservers.add(obs)
    const stop = attachPassiveQuota({
      active,
      readCached: () => {
        const was = quotaSeen.get(key)
        return was && !was.cachedOnly ? was : undefined
      },
      onSeen: (v) => live && setSeen(v),
      fetchQuota: () => askQuota(sid, session, key, agent),
    })
    return () => {
      live = false
      quotaObservers.delete(obs)
      stop()
    }
  }, [key, sid, session, agent, active])
  return <QuotaSeenView seen={seen} agent={agent} />
}

// A Codex session's quota, as its log last said it (each request's
// token_count): nothing read, its time said when it is not of just now.
function QuotaSaid({ quota, redraw = true }: { quota?: ConvoQuota; redraw?: boolean }) {
  useRedraw(30000, redraw)
  const shown = quota && (quota.five_hour || quota.weekly) ? quota : undefined
  const plan = pickQuotaPlan(shown, quota?.plan)
  const now = Date.now() / 1000
  return (
    <QuotaView shown={shown} plan={plan}>
      {!shown && <p className="convo-runs-note">{t('quota.noneCodex')}</p>}
      {!!shown?.updated_at && now - shown.updated_at > 600 && <p className="convo-runs-note">{t('quota.saidAt', { at: quotaClock(shown.updated_at) })}</p>}
    </QuotaView>
  )
}

// Shared quota block used by the context popover (polling) and the Session Info card/dock (passive, no timers).
function QuotaSection({ quota, where, passive = false, active = true }: { quota?: QuotaOf; where?: string; passive?: boolean; active?: boolean }) {
  if (quota) {
    if ('codex' in quota) return <QuotaSaid quota={quota.said} redraw={!passive} />
    const syncKey = quota.sid + ' ' + quota.session + (quota.agent ? ' ' + quota.agent : '')
    registerQuotaKeyMeta(syncKey, {
      provider: quota.agent === 'agy' ? 'agy' : 'claude',
      hostId: quota.hostId,
      sid: quota.sid,
      session: quota.session,
      agent: quota.agent,
    })
    const k = quota.sid + ' ' + quota.session + ' ' + (quota.agent ?? '')
    return passive ? (
      <QuotaPassivePart key={k} sid={quota.sid} session={quota.session} agent={quota.agent} active={active} />
    ) : (
      <QuotaPart key={k} sid={quota.sid} session={quota.session} agent={quota.agent} />
    )
  }
  if (where) return <p className="convo-runs-note convo-pop-sec">{t('convo.viaNote', { host: where })}</p>
  return null
}

// How a window's use is coloured, wherever it is shown (the details' bars, the status bar).
const FORWARDS_CACHE_TTL_MS = 30_000
let forwardsCache: { at: number; items: Forward[] } | null = null
let forwardsInFlight: Promise<Forward[]> | null = null
onAuthChange(() => {
  forwardsCache = null
  forwardsInFlight = null
})

function fetchForwardsCached(): Promise<Forward[]> {
  if (forwardsCache && Date.now() - forwardsCache.at < FORWARDS_CACHE_TTL_MS) {
    return Promise.resolve(forwardsCache.items)
  }
  forwardsInFlight ??= api<Forward[]>('GET', '/api/forwards', undefined, { timeoutMs: 12000 })
    .then((list) => {
      const items = Array.isArray(list) ? list : []
      forwardsCache = { at: Date.now(), items }
      return items
    })
    .catch(() => forwardsCache?.items ?? [])
    .finally(() => {
      forwardsInFlight = null
    })
  return forwardsInFlight
}

function HostPortForwardChip({ hostId, active }: { hostId: number; active: boolean }) {
  const { boot } = useSession()
  const [list, setList] = useState<Forward[]>(() => (forwardsCache?.items ?? []).filter((f) => f.host_id === hostId))
  const [popOpen, setPopOpen] = useState(false)
  const wrapRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    if (!boot?.forwarding || !active || hostId <= 0) return
    let live = true
    const load = () => {
      if (document.hidden) return
      void fetchForwardsCached().then((all) => {
        if (!live) return
        setList(all.filter((f) => f.host_id === hostId))
      })
    }
    load()
    window.addEventListener('focus', load)
    return () => {
      live = false
      window.removeEventListener('focus', load)
    }
  }, [boot?.forwarding, hostId, active])

  useEffect(() => {
    if (!popOpen) return
    const onDown = (e: PointerEvent) => {
      if (wrapRef.current && !wrapRef.current.contains(e.target as Node)) setPopOpen(false)
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setPopOpen(false)
    }
    window.addEventListener('pointerdown', onDown, true)
    window.addEventListener('keydown', onKey)
    return () => {
      window.removeEventListener('pointerdown', onDown, true)
      window.removeEventListener('keydown', onKey)
    }
  }, [popOpen])

  if (!boot?.forwarding || list.length === 0) return null
  const first = list[0]
  if (list.length === 1) {
    return (
      <button
        type="button"
        className="convo-port-chip"
        onClick={() => openInNewTab(first.url)}
        title={t('ports.openPreview', { port: first.port })}
        aria-label={t('ports.openPreview', { port: first.port })}
      >
        <span>:{first.port}</span>
        <ExternalLink size={12} strokeWidth={1.75} aria-hidden="true" />
      </button>
    )
  }
  return (
    <div className="convo-port-chip-wrap" ref={wrapRef}>
      <button
        type="button"
        className="convo-port-chip"
        aria-haspopup="menu"
        aria-expanded={popOpen}
        onClick={() => setPopOpen((v) => !v)}
        title={t('ports.multiPreview', { n: list.length })}
      >
        <span>
          :{first.port} +{list.length - 1}
        </span>
        <ExternalLink size={12} strokeWidth={1.75} aria-hidden="true" />
      </button>
      {popOpen && (
        <div className="convo-port-pop" role="menu" aria-label={t('ports.title')}>
          {list.map((f) => (
            <button
              key={f.id}
              type="button"
              role="menuitem"
              className="convo-port-pop-item"
              onClick={() => {
                setPopOpen(false)
                openInNewTab(f.url)
              }}
            >
              <span>:{f.port}</span>
              <ExternalLink size={13} strokeWidth={1.75} aria-hidden="true" />
            </button>
          ))}
        </div>
      )}
    </div>
  )
}

const quotaTone = (used: number) => (used >= 95 ? ' is-danger' : used >= 80 ? ' is-warn' : '')

// The quota on the workbench's status bar: the two windows' use, short,
// coloured as their bars are. Read as the details read it, less often (a
// read is the host's): what the details read meanwhile is taken. Not read
// behind another tab. (A Codex's: as its log said it, nothing read; an agy's:
// reads gateway cache first, then triggers a watched live refresh at most once
// per 15 min per host only while visible and window-focused.)
// .wb-quota-pop viewport placement constants
const QUOTA_POP_WIDTH = 348
const QUOTA_POP_EDGE = 12

function computeQuotaPopPos(anchor: HTMLElement | null): { left: number; bottom: number } | null {
  if (!anchor || typeof window === 'undefined') return null
  const rect = anchor.getBoundingClientRect()
  const vw = window.innerWidth
  const vh = window.innerHeight
  const popW = Math.min(QUOTA_POP_WIDTH, Math.max(200, vw - QUOTA_POP_EDGE * 2))
  const left = Math.max(QUOTA_POP_EDGE, Math.min(vw - popW - QUOTA_POP_EDGE, rect.right - popW))
  const bottom = Math.max(QUOTA_POP_EDGE, Math.round(vh - rect.top + 8))
  return { left: Math.round(left), bottom }
}

const QUOTA_BAR_EVERY = 5 * 60000
export function QuotaChip({
  of,
  onRestartSession,
}: {
  of: QuotaOf
  onRestartSession?: () => void
}) {
  useRedraw(30000)
  const [quotaMode, setQuotaMode] = useQuotaDisplayMode()
  const codex = 'codex' in of
  const key = codex ? '' : of.sid + ' ' + of.session + (of.agent ? ' ' + of.agent : '')
  const hostId = codex ? undefined : of.hostId
  const [seen, setSeen] = useState(() => (key ? quotaSeen.get(key) : undefined))
  const [popOpen, setPopOpen] = useState(false)
  const [popPos, setPopPos] = useState<{ left: number; bottom: number } | null>(null)
  const [refreshing, setRefreshing] = useState(false)
  const wrapRef = useRef<HTMLSpanElement>(null)
  const popRef = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    if (!popOpen) {
      setPopPos(null)
      return
    }
    setPopPos(computeQuotaPopPos(wrapRef.current))
  }, [popOpen])
  useEffect(() => {
    if (!popOpen) return
    const onDown = (e: PointerEvent) => {
      const tgt = e.target instanceof Node ? e.target : null
      if (tgt && (wrapRef.current?.contains(tgt) || popRef.current?.contains(tgt))) return
      setPopOpen(false)
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setPopOpen(false)
    }
    const onResize = () => setPopOpen(false)
    document.addEventListener('pointerdown', onDown, true)
    window.addEventListener('keydown', onKey)
    window.addEventListener('resize', onResize)
    return () => {
      document.removeEventListener('pointerdown', onDown, true)
      window.removeEventListener('keydown', onKey)
      window.removeEventListener('resize', onResize)
    }
  }, [popOpen])
  useEffect(() => {
    if (codex || !key) return
    const seeded = registerQuotaKeyMeta(key, {
      provider: of.agent === 'agy' ? 'agy' : 'claude',
      hostId,
      sid: of.sid,
      session: of.session,
      agent: of.agent,
    })
    if (seeded) setSeen(seeded)
  }, [codex, key, hostId]) // eslint-disable-line react-hooks/exhaustive-deps
  useEffect(() => {
    if (codex) return
    let live = true
    const seeded = registerQuotaKeyMeta(key, {
      provider: of.agent === 'agy' ? 'agy' : 'claude',
      hostId: of.hostId,
      sid: of.sid,
      session: of.session,
      agent: of.agent,
    })
    setSeen(seeded ?? quotaSeen.get(key))
    const obs: QuotaObserver = {
      key,
      sid: of.sid,
      session: of.session,
      agent: of.agent,
      cachedOnly: of.agent === 'agy',
      setSeen: (v) => live && setSeen(v),
    }
    quotaObservers.add(obs)
    const look = () => {
      if (document.hidden) return
      const was = quotaSeen.get(key)
      if (of.agent !== 'agy') {
        if (was && Date.now() - was.at < QUOTA_BAR_EVERY) return setSeen(was) // (failed too: not asked again sooner)
        void askQuota(of.sid, of.session, key, of.agent, false).then((v) => live && setSeen(v))
        return
      }
      const curHostId = quotaKeyMeta.get(key)?.hostId ?? of.hostId
      const hostScopeKey = agyHostScopeKey(of.sid, curHostId)
      const maybeLiveRefresh = (v: QuotaSeen) => {
        const curQ = v.q === 'failed' ? v.last : v.q.known ? v.q : undefined
        const focused = typeof document.hasFocus === 'function' ? document.hasFocus() : true
        const nowMs = Date.now()
        // When ?cached=1 returns account_state === 'unknown' (no SSH /proc probe ran),
        // allow one non-cached probe per session tab (60s cooldown) independent of the
        // host-wide 15-minute agyWatchedLiveAskedAt throttle so /proc binding resolves.
        if (!document.hidden && shouldProbeUnknownAgyBinding(v.q, agyUnknownLiveProbedAt.get(key), nowMs)) {
          noteAgyUnknownLiveProbedAt(key, nowMs)
          void askQuota(of.sid, of.session, key, 'agy', false, true).then((liveV) => {
            noteAgyChipCacheCheckedAt(key, Date.now())
            if (live) setSeen(liveV)
            if (
              liveV.q !== 'failed' &&
              liveV.q.known &&
              !liveV.q.read_failed &&
              liveV.q.updated_at &&
              curHostId &&
              curHostId > 0
            ) {
              emitSubscriptionQuotaInvalidate({
                provider: 'agy',
                host_id: curHostId,
                updated_at: liveV.q.updated_at,
                source_key: key,
              })
            }
          })
          return
        }
        if (
          !shouldTriggerWatchedAgyLiveRefresh({
            visible: !document.hidden,
            focused,
            nowMs,
            lastLiveAskedAtMs: agyWatchedLiveAskedAt.get(hostScopeKey) ?? 0,
            q: curQ,
          })
        ) {
          return
        }
        noteAgyWatchedLiveAt(hostScopeKey, nowMs)
        void askQuota(of.sid, of.session, key, 'agy', false).then((liveV) => {
          noteAgyChipCacheCheckedAt(key, Date.now())
          if (live) setSeen(liveV)
          if (
            liveV.q !== 'failed' &&
            liveV.q.known &&
            !liveV.q.read_failed &&
            liveV.q.updated_at &&
            curHostId &&
            curHostId > 0
          ) {
            emitSubscriptionQuotaInvalidate({
              provider: 'agy',
              host_id: curHostId,
              updated_at: liveV.q.updated_at,
              source_key: key,
            })
          }
        })
      }
      const nowMs = Date.now()
      if (!was || shouldFetchAgyChipCache(was, agyChipCacheCheckedAt.get(key), nowMs, QUOTA_BAR_EVERY)) {
        noteAgyChipCacheCheckedAt(key, nowMs)
        void askQuota(of.sid, of.session, key, 'agy', true).then((v) => {
          noteAgyChipCacheCheckedAt(key, Date.now())
          if (!live) return
          setSeen(v)
          maybeLiveRefresh(v)
        })
      } else {
        setSeen(was)
        maybeLiveRefresh(was)
      }
    }
    look()
    const timer = setInterval(look, QUOTA_EVERY)
    document.addEventListener('visibilitychange', look)
    window.addEventListener('focus', look)
    return () => {
      live = false
      quotaObservers.delete(obs)
      clearInterval(timer)
      document.removeEventListener('visibilitychange', look)
      window.removeEventListener('focus', look)
    }
  }, [key, hostId]) // eslint-disable-line react-hooks/exhaustive-deps
  const failed = !codex && (seen?.q === 'failed' || (seen !== undefined && !!seen.q.read_failed))
  const activeProvider: ActiveQuotaProvider = codex ? 'codex' : 'agent' in of && of.agent === 'agy' ? 'agy' : 'claude'
  const rawQuota = !codex && seen
    ? seen.q === 'failed'
      ? seen.last
      : seen.q.known || seen.q.account_state === 'unknown' || seen.q.account_mismatch
        ? seen.q
        : undefined
    : undefined
  const isAgyPreLogin = activeProvider === 'agy' && rawQuota?.account_state === 'unknown' && rawQuota?.pre_login === true
  const shown = codex ? of.said : rawQuota?.known && !isAgyPreLogin ? rawQuota : undefined
  const now = Date.now() / 1000
  // (agy's by model family: of each window, the family that has used the most.)
  const groups = rawQuota?.known && !isAgyPreLogin ? rawQuota.groups : undefined
  const multiGroup = (groups?.length ?? 0) > 1
  const most = (pick: (g: QuotaGroup) => ConvoQuotaWindow | undefined) => {
    // (One past its reset counts as 0: so said, not left out — 11-23; active windows beat expired ones on 0% ties.)
    const window = pickMostUsedQuotaWindow(groups, pick, now)
    if (!window) return undefined
    const groupName = groups?.find((g) => pick(g) === window)?.name
    return { window, groupName }
  }
  const fivePicked = shown?.five_hour ? { window: shown.five_hour, groupName: undefined } : most((g) => g.five_hour)
  const weeklyPicked = shown?.weekly ? { window: shown.weekly, groupName: undefined } : most((g) => g.weekly)
  const wins = (
    [
      ['quota.fiveHour', 'five_hour' as ForecastWindowKind, fivePicked?.window, multiGroup ? fivePicked?.groupName : undefined],
      ['quota.weekly', 'weekly' as ForecastWindowKind, weeklyPicked?.window, multiGroup ? weeklyPicked?.groupName : undefined],
    ] as const
  )
    // (A window past its reset: 0% now, said so — left out, the bar jumped between panes, 11-23.)
    .filter(([, , w]) => !!w)
    .map(([name, kind, w, groupName]) => [
      name,
      kind,
      w!.resets_at > now ? w!.used : 0,
      w!.resets_at,
      quotaWindowCapturedAt(w!.at, shown?.updated_at),
      groupName,
    ] as const)
  const isAgyMismatch = activeProvider === 'agy' && rawQuota?.account_mismatch === true
  const isAgyWarnChip = isAgyMismatch || isAgyPreLogin
  const agyAccountPrefix =
    activeProvider === 'agy' && shouldShowAgyChipAccountPrefix(rawQuota)
      ? formatShortAccountPrefix(rawQuota?.account)
      : ''
  const renderWithoutWindows = activeProvider === 'agy' && shouldRenderAgyChipWithoutWindows(rawQuota)
  const hasChipContent = wins.length > 0 || renderWithoutWindows
  useEffect(() => {
    if (!hasChipContent) return
    return registerActiveQuotaChip(activeProvider)
  }, [hasChipContent, activeProvider])
  if (!hasChipContent) return failed ? <StatusItem title={t('quota.failed')}>{t('wb.quotaNone')}</StatusItem> : null
  const at = failed ? (seen?.lastAt ?? 0) / 1000 : shown?.updated_at
  const lang = getLang()
  const winViews = wins.map(([name, kind, used, end, winAt, groupName]) => {
    const isExpired = end > 0 && end <= now
    const winStale = failed || winAt <= 0 || isSubscriptionStale(winAt, now)
    const fc = subscriptionWindowForecast(kind, used, end, winAt, now, winStale)
    const baseTone = isExpired ? '' : used >= 95 ? 'danger' : used >= 80 ? 'warn' : ''
    const tone = isExpired ? '' : effectiveWindowTone(baseTone, fc)
    const fcText = isExpired ? null : formatForecastSummary(fc, now, lang)
    const pct = Math.round(used)
    const remainingPct = isExpired ? 100 : Math.max(0, Math.min(100, 100 - pct))
    const usedText = isExpired
      ? t(kind === 'five_hour' ? 'wb.quotaResetFiveHour' : 'wb.quotaResetWeekly')
      : t(kind === 'five_hour' ? 'wb.quotaUsedFiveHour' : 'wb.quotaUsedWeekly', { n: pct })
    const remainingText = t(kind === 'five_hour' ? 'wb.quotaRemainingFiveHour' : 'wb.quotaRemainingWeekly', { n: remainingPct })
    const displayText = quotaMode === 'remaining' ? remainingText : usedText
    const resetText = !isExpired && end > now ? t('wb.quotaResetsIn', { d: untilShort(end - now) }) : ''
    return { name, used, end, tone, fcText, usedText, displayText, resetText, groupName }
  })
  const fallbackChipLabel = !winViews.length
    ? isAgyMismatch
      ? rawQuota?.host_signed_out
        ? t('quota.agySignedOutChip')
        : t('quota.agyMismatchChip')
      : isAgyPreLogin
        ? t('quota.agyPreLoginChip')
        : t('quota.agyUnknownChip')
    : ''
  const agentProgram = codex ? 'codex' : 'agent' in of && of.agent === 'agy' ? 'antigravity' : 'claude'
  const agentName = agentProgram === 'codex' ? 'Codex' : agentProgram === 'antigravity' ? 'Antigravity' : 'Claude'
  const ariaSummary = [
    agentName,
    agyAccountPrefix,
    winViews.length > 0 ? winViews.map((w) => w.displayText).join(' · ') : fallbackChipLabel,
    ...winViews.map(({ usedText, resetText }) => (resetText ? `${usedText} · ${resetText}` : usedText)),
  ]
    .filter(Boolean)
    .join(' · ')
  const title = [
    quotaTitleText(t('quota.title'), shown?.plan),
    ariaSummary,
    ...winViews.map(({ name, used, end, fcText, groupName }) => {
      const label = groupName ? `${t(name)} (${groupName})` : t(name)
      const base = label + t('wb.quotaSep') + (end <= now ? t('quota.reset') : t('quota.used', { n: Math.round(used), at: resetClock(end) }))
      return fcText ? `${base} · ${fcText}` : base
    }),
    [at ? t('wb.quotaAt', { at: quotaClock(at) }) : '', failed ? t('quota.failed') : ''].filter(Boolean).join(' · '),
  ].filter(Boolean).join('\n')
  const refreshNow = () => {
    if (codex || refreshing || !key) return
    setRefreshing(true)
    void askQuota(of.sid, of.session, key, of.agent, false)
      .then((v) => {
        setSeen(v)
        if (of.agent === 'agy' && v.q !== 'failed' && v.q.known && !v.q.read_failed && v.q.updated_at && hostId && hostId > 0) {
          emitSubscriptionQuotaInvalidate({
            provider: 'agy',
            host_id: hostId,
            updated_at: v.q.updated_at,
            source_key: key,
          })
        }
      })
      .finally(() => setRefreshing(false))
  }
  return (
    <span className="wb-quota-wrap" ref={wrapRef}>
      <StatusItem title={title} ariaLabel={ariaSummary} onClick={() => setPopOpen((v) => !v)}>
        <span className={'wb-quota' + (failed ? ' is-stale' : '') + (isAgyWarnChip ? ' is-mismatch' : '')}>
          <span className="wb-quota-ico" aria-hidden="true">
            <AgentIcon program={agentProgram} size={12} bare />
          </span>
          {isAgyWarnChip && (
            <span className="wb-quota-mismatch-badge" aria-hidden="true">
              <TriangleAlert size={11} strokeWidth={2} />
            </span>
          )}
          {agyAccountPrefix && (
            <span className="wb-quota-acct" title={rawQuota?.account}>
              {agyAccountPrefix}
            </span>
          )}
          {winViews.length > 0 ? (
            winViews.map((w, idx) => (
              <Fragment key={w.name}>
                {(idx > 0 || Boolean(agyAccountPrefix)) && (
                  <span className="wb-quota-win-sep" aria-hidden="true">·</span>
                )}
                <span className={'wb-quota-win-quiet' + (w.tone ? ' is-' + w.tone : '')}>{w.displayText}</span>
              </Fragment>
            ))
          ) : (
            <>
              {Boolean(agyAccountPrefix) && (
                <span className="wb-quota-win-sep" aria-hidden="true">·</span>
              )}
              <span className={'wb-quota-win-quiet' + (isAgyWarnChip ? ' is-warn' : '')}>
                {fallbackChipLabel}
              </span>
            </>
          )}
        </span>
      </StatusItem>
      {popOpen &&
        popPos &&
        typeof document !== 'undefined' &&
        createPortal(
          <LazyDialogSlot reset={LazyQuotaChipPopover.reset} onError={() => setPopOpen(false)}>
            <LazyQuotaChipPopover
              popRef={popRef}
              popPos={popPos}
              agentProgram={agentProgram}
              agentName={agentName}
              activeProvider={activeProvider}
              hostId={hostId}
              currentAgySid={activeProvider === 'agy' && !codex && 'session' in of ? of.session : undefined}
              codex={codex}
              shown={shown}
              rawQuota={rawQuota}
              globalSubs={globalSubsCache}
              failed={failed}
              at={at}
              now={now}
              lang={lang}
              quotaMode={quotaMode}
              setQuotaMode={setQuotaMode}
              refreshing={refreshing}
              refreshNow={refreshNow}
              onRestartSession={onRestartSession}
              onClose={() => setPopOpen(false)}
            />
          </LazyDialogSlot>,
          document.body,
        )}
    </span>
  )
}

type ActiveQuotaProvider = 'agy' | 'claude' | 'codex'
const activeQuotaChipCounts = new Map<ActiveQuotaProvider, number>()
let activeQuotaChipVer = 0
const activeQuotaChipListeners = new Set<() => void>()
const subscribeActiveQuotaChips = (fn: () => void) => {
  activeQuotaChipListeners.add(fn)
  return () => { activeQuotaChipListeners.delete(fn) }
}
const getActiveQuotaChipVer = () => activeQuotaChipVer
function registerActiveQuotaChip(provider: ActiveQuotaProvider): () => void {
  const bump = (d: number) => {
    const n = (activeQuotaChipCounts.get(provider) ?? 0) + d
    if (n > 0) activeQuotaChipCounts.set(provider, n)
    else activeQuotaChipCounts.delete(provider)
    activeQuotaChipVer++
    for (const fn of activeQuotaChipListeners) fn()
  }
  bump(1)
  return () => bump(-1)
}

// Low-frequency module cache for global multi-platform subscription overview
// shown in the workbench status bar when no single conversation is focused.
// Performs at most one GET /api/subscriptions on first mount (TTL 5m) and
// listens to onSubscriptionQuotaSync — never runs background polling timers.
const GLOBAL_SUBS_CACHE_TTL_MS = 5 * 60_000
let globalSubsCache: SubscriptionItem[] | null = null
let globalSubsFetchedAt = 0
let globalSubsVersion = 0
let globalSubsInFlight: Promise<void> | null = null
const globalSubsListeners = new Set<() => void>()

function notifyGlobalSubs() {
  globalSubsVersion++
  for (const fn of globalSubsListeners) fn()
}

function subscribeGlobalSubs(fn: () => void): () => void {
  globalSubsListeners.add(fn)
  return () => {
    globalSubsListeners.delete(fn)
  }
}

function getGlobalSubsVersion(): number {
  return globalSubsVersion
}

onAuthChange(() => {
  globalSubsCache = null
  globalSubsFetchedAt = 0
  globalSubsInFlight = null
  notifyGlobalSubs()
})

onSubscriptionQuotaSync((ev) => {
  if (!globalSubsCache || globalSubsCache.length === 0) return
  let changed = false
  const evAcct = (ev.quota.account ?? '').trim().toLowerCase()
  const next = globalSubsCache.map((item) => {
    if (item.provider !== ev.provider) return item
    if (ev.host_id > 0 && item.host_id !== ev.host_id && !item.hosts?.some((h) => h.host_id === ev.host_id)) {
      return item
    }
    const itemAcct = (item.quota.account || item.account_label || '').trim().toLowerCase()
    if (evAcct && itemAcct && evAcct !== itemAcct) return item
    if (ev.updated_at > 0 && item.updated_at > ev.updated_at) return item
    changed = true
    return {
      ...item,
      updated_at: Math.max(item.updated_at || 0, ev.updated_at || 0),
      quota: {
        ...item.quota,
        known: ev.quota.known,
        plan: ev.quota.plan ?? item.quota.plan,
        account: ev.quota.account ?? item.quota.account,
        remaining_credits: ev.quota.remaining_credits ?? item.quota.remaining_credits,
        five_hour: ev.quota.five_hour ?? item.quota.five_hour,
        weekly: ev.quota.weekly ?? item.quota.weekly,
        groups: ev.quota.groups ?? item.quota.groups,
        updated_at: ev.quota.updated_at ?? ev.updated_at ?? item.quota.updated_at,
      },
    }
  })
  if (changed) {
    globalSubsCache = next
    notifyGlobalSubs()
  }
})

onSubscriptionQuotaInvalidate(() => {
  globalSubsFetchedAt = 0
})

function ensureGlobalSubsFetched() {
  if (globalSubsInFlight) return
  if (globalSubsCache !== null && Date.now() - globalSubsFetchedAt < GLOBAL_SUBS_CACHE_TTL_MS) return
  const account = authGen()
  const p = api<SubscriptionsListResponse>('GET', '/api/subscriptions', undefined, { timeoutMs: 10000 })
    .then(
      (res) => {
        if (authGen() !== account) return
        globalSubsCache = Array.isArray(res.items) ? res.items : []
        globalSubsFetchedAt = Date.now()
        notifyGlobalSubs()
      },
      () => {
        if (authGen() !== account) return
        globalSubsFetchedAt = Date.now()
      },
    )
    .finally(() => {
      if (globalSubsInFlight === p) globalSubsInFlight = null
    })
  globalSubsInFlight = p
}

export function useCachedSubscriptions(enabled: boolean): readonly SubscriptionItem[] {
  useSyncExternalStore(subscribeGlobalSubs, getGlobalSubsVersion, getGlobalSubsVersion)
  useEffect(() => {
    if (enabled) ensureGlobalSubsFetched()
  }, [enabled])
  return globalSubsCache ?? []
}

const PROVIDER_ORDER = ['claude', 'codex', 'agy', 'devin']

function globalProviderName(provider: string): string {
  switch (provider) {
    case 'claude':
      return 'Claude'
    case 'codex':
      return 'Codex'
    case 'agy':
      return 'Antigravity'
    case 'devin':
      return 'Devin'
    default:
      return provider ? provider.charAt(0).toUpperCase() + provider.slice(1) : ''
  }
}

type GlobalWinKind = 'five_hour' | 'daily' | 'weekly' | 'monthly'

interface GlobalWinSummary {
  kind: GlobalWinKind
  nameKey: I18nKey
  used: number
  pct: number
  remainingPct: number
  isExpired: boolean
  end: number
  tone: '' | 'warn' | 'danger'
  usedText: string
  remainingText: string
  resetText: string
  groupName?: string
}

interface GlobalPlatformSummary {
  provider: string
  label: string
  plan?: string
  primary: GlobalWinSummary
  windows: GlobalWinSummary[]
  tone: '' | 'warn' | 'danger'
}

function pickSubItemWindows(item: SubscriptionItem, nowSec: number): GlobalWinSummary[] {
  const q = item.quota
  if (!q?.known) return []
  const groups = q.groups
  const multiGroup = (groups?.length ?? 0) > 1
  const pickFromGroups = (pick: (g: NonNullable<typeof groups>[number]) => SubQuotaWindow | undefined) => {
    const win = pickMostUsedQuotaWindow(groups, pick, nowSec)
    if (!win) return undefined
    const gName = groups?.find((g) => pick(g) === win)?.name
    return { window: win, groupName: multiGroup ? gName : undefined }
  }
  const five = q.five_hour ? { window: q.five_hour, groupName: undefined } : pickFromGroups((g) => g.five_hour)
  const daily = q.daily ? { window: q.daily, groupName: undefined } : undefined
  const weekly = q.weekly ? { window: q.weekly, groupName: undefined } : pickFromGroups((g) => g.weekly)
  const monthly = q.monthly ? { window: q.monthly, groupName: undefined } : undefined

  const specs: readonly [GlobalWinKind, I18nKey, I18nKey, I18nKey, I18nKey, { window: SubQuotaWindow; groupName?: string } | undefined][] = [
    ['five_hour', 'quota.fiveHour', 'wb.quotaUsedFiveHour', 'wb.quotaRemainingFiveHour', 'wb.quotaResetFiveHour', five],
    ['daily', 'quota.daily', 'wb.quotaUsedDaily', 'wb.quotaRemainingDaily', 'wb.quotaResetDaily', daily],
    ['weekly', 'quota.weekly', 'wb.quotaUsedWeekly', 'wb.quotaRemainingWeekly', 'wb.quotaResetWeekly', weekly],
    ['monthly', 'quota.monthly', 'wb.quotaUsedMonthly', 'wb.quotaRemainingMonthly', 'wb.quotaResetMonthly', monthly],
  ]

  const out: GlobalWinSummary[] = []
  for (const [kind, nameKey, usedKey, remKey, resetKey, picked] of specs) {
    if (!picked) continue
    const w = picked.window
    const isExpired = w.resets_at > 0 && w.resets_at <= nowSec
    const used = isExpired ? 0 : Math.max(0, Math.min(100, w.used))
    const pct = Math.round(used)
    const remainingPct = isExpired ? 100 : Math.max(0, Math.min(100, 100 - pct))
    const tone: '' | 'warn' | 'danger' = isExpired ? '' : used >= 95 ? 'danger' : used >= 80 ? 'warn' : ''
    const usedText = isExpired ? t(resetKey) : t(usedKey, { n: pct })
    const remainingText = t(remKey, { n: remainingPct })
    const resetText = !isExpired && w.resets_at > nowSec ? t('wb.quotaResetsIn', { d: untilShort(w.resets_at - nowSec) }) : ''
    out.push({
      kind,
      nameKey,
      used,
      pct,
      remainingPct,
      isExpired,
      end: w.resets_at,
      tone,
      usedText,
      remainingText,
      resetText,
      groupName: picked.groupName,
    })
  }
  return out
}

export function GlobalQuotaOverviewChip({ compact = false }: { compact?: boolean } = {}) {
  useRedraw(60000)
  const [quotaMode, setQuotaMode] = useQuotaDisplayMode()
  const ver = useSyncExternalStore(subscribeGlobalSubs, getGlobalSubsVersion, getGlobalSubsVersion)
  const activeChipVer = useSyncExternalStore(subscribeActiveQuotaChips, getActiveQuotaChipVer, getActiveQuotaChipVer)
  const [popOpen, setPopOpen] = useState(false)
  const [popPos, setPopPos] = useState<{ left: number; bottom: number } | null>(null)
  const [winW, setWinW] = useState(() => (typeof window !== 'undefined' ? window.innerWidth : 1440))
  const wrapRef = useRef<HTMLSpanElement>(null)
  const popRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    ensureGlobalSubsFetched()
    if (typeof document === 'undefined' || typeof window === 'undefined') return
    const onVis = () => {
      if (!document.hidden) ensureGlobalSubsFetched()
    }
    const onResize = () => setWinW(window.innerWidth)
    document.addEventListener('visibilitychange', onVis)
    window.addEventListener('resize', onResize)
    return () => {
      document.removeEventListener('visibilitychange', onVis)
      window.removeEventListener('resize', onResize)
    }
  }, [])

  useEffect(() => {
    if (popOpen) ensureGlobalSubsFetched()
  }, [popOpen])

  useLayoutEffect(() => {
    if (!popOpen) {
      setPopPos(null)
      return
    }
    setPopPos(computeQuotaPopPos(wrapRef.current))
  }, [popOpen])

  useEffect(() => {
    if (!popOpen) return
    const onDown = (e: PointerEvent) => {
      const tgt = e.target instanceof Node ? e.target : null
      if (tgt && (wrapRef.current?.contains(tgt) || popRef.current?.contains(tgt))) return
      setPopOpen(false)
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setPopOpen(false)
    }
    const onResize = () => setPopOpen(false)
    document.addEventListener('pointerdown', onDown, true)
    window.addEventListener('keydown', onKey)
    window.addEventListener('resize', onResize)
    return () => {
      document.removeEventListener('pointerdown', onDown, true)
      window.removeEventListener('keydown', onKey)
      window.removeEventListener('resize', onResize)
    }
  }, [popOpen])

  const nowSec = Date.now() / 1000
  const platforms = useMemo((): GlobalPlatformSummary[] => {
    void ver
    const items = globalSubsCache
    if (!items || items.length === 0) return []
    const byProvider = new Map<string, { plan?: string; winsByKind: Map<GlobalWinKind, GlobalWinSummary> }>()
    for (const item of items) {
      if (item.hidden || !item.quota?.known) continue
      const wins = pickSubItemWindows(item, nowSec)
      if (wins.length === 0) continue
      let bucket = byProvider.get(item.provider)
      if (!bucket) {
        bucket = { plan: item.plan || item.quota.plan, winsByKind: new Map() }
        byProvider.set(item.provider, bucket)
      } else if (!bucket.plan && (item.plan || item.quota.plan)) {
        bucket.plan = item.plan || item.quota.plan
      }
      for (const w of wins) {
        const prev = bucket.winsByKind.get(w.kind)
        if (!prev || w.used > prev.used || (w.used === prev.used && !w.isExpired && prev.isExpired)) {
          bucket.winsByKind.set(w.kind, w)
        }
      }
    }

    const order: GlobalWinKind[] = ['five_hour', 'daily', 'weekly', 'monthly']
    const list: GlobalPlatformSummary[] = []
    for (const [provider, bucket] of byProvider) {
      const windows = order.map((k) => bucket.winsByKind.get(k)).filter((w): w is GlobalWinSummary => !!w)
      if (windows.length === 0) continue
      const primary = windows.reduce((worst, cur) => (cur.used > worst.used ? cur : worst), windows[0])
      const tone: '' | 'warn' | 'danger' = windows.some((w) => w.tone === 'danger')
        ? 'danger'
        : windows.some((w) => w.tone === 'warn')
          ? 'warn'
          : ''
      list.push({
        provider,
        label: globalProviderName(provider),
        plan: bucket.plan,
        primary,
        windows,
        tone,
      })
    }

    list.sort((a, b) => {
      const ia = PROVIDER_ORDER.indexOf(a.provider)
      const ib = PROVIDER_ORDER.indexOf(b.provider)
      if (ia !== -1 && ib !== -1) return ia - ib
      if (ia !== -1) return -1
      if (ib !== -1) return 1
      return a.provider.localeCompare(b.provider)
    })
    return list
  }, [ver, nowSec])

  const shownPlatforms = useMemo(() => {
    void activeChipVer
    if (!compact) return platforms
    return platforms.filter((p) => (activeQuotaChipCounts.get(p.provider as ActiveQuotaProvider) ?? 0) === 0)
  }, [compact, platforms, activeChipVer])

  if (shownPlatforms.length === 0) return null

  const maxSlots = compact ? (winW < 1120 ? 2 : 3) : winW < 1040 ? 3 : shownPlatforms.length
  const providerSelection = selectVisibleStatusProviders(
    shownPlatforms.map((p) => ({ ...p, usedPct: p.primary.used, limited: p.primary.used >= 100 })),
    maxSlots,
  )

  const overallTone: '' | 'warn' | 'danger' = shownPlatforms.some((p) => p.tone === 'danger')
    ? 'danger'
    : shownPlatforms.some((p) => p.tone === 'warn')
      ? 'warn'
      : ''

  const ariaSummary = shownPlatforms
    .map((p) => {
      const fmt = formatQuotaPercent(p.primary.used, quotaMode, { limited: p.primary.used >= 100 })
      const modeText = quotaMode === 'remaining' ? p.primary.remainingText : p.primary.usedText
      const tail = p.primary.resetText ? `${modeText} · ${p.primary.resetText}` : modeText
      return `${p.label} ${fmt.text} (${tail})`
    })
    .join(' · ')

  const title = [
    t('wb.quotaOverviewTitle'),
    ...shownPlatforms.map((p) => {
      const parts = p.windows.map((w) => {
        const primaryStr = quotaMode === 'remaining' ? w.remainingText : w.usedText
        return w.resetText ? `${t(w.nameKey)} ${primaryStr} · ${w.resetText}` : `${t(w.nameKey)} ${primaryStr}`
      })
      return `${p.label}${t('wb.quotaSep')}${parts.join(' / ')}`
    }),
  ].join('\n')

  return (
    <span className="wb-quota-wrap" ref={wrapRef}>
      <StatusItem title={title} ariaLabel={ariaSummary} onClick={() => setPopOpen((v) => !v)}>
        <span className={'wb-quota wb-quota-overview' + (compact ? ' is-compact' : '') + (overallTone ? ' is-' + overallTone : '')}>
          {providerSelection.visible.map((p, idx) => {
            const fmt = formatQuotaPercent(p.primary.used, quotaMode, { limited: p.primary.used >= 100 })
            const shortLabel = compact && p.provider === 'agy' ? 'AGY' : p.label
            return (
              <Fragment key={p.provider}>
                {idx > 0 && <span className="wb-quota-win-sep" aria-hidden="true">·</span>}
                <span className={'wb-quota-ov-item' + (p.tone ? ' is-' + p.tone : '')}>
                  <span className="wb-quota-ico" aria-hidden="true">
                    <AgentIcon program={providerIconProgram(p.provider)} size={12} bare />
                  </span>
                  <span className="wb-quota-ov-name">{shortLabel}</span>
                  <span className="wb-quota-ov-pct">{fmt.text}</span>
                </span>
              </Fragment>
            )
          })}
          {providerSelection.overflowCount > 0 && (
            <span
              className="wb-quota-ov-more"
              aria-label={t('quota.moreProvidersLabel', { n: providerSelection.overflowCount })}
            >
              {t('quota.moreProviders', { n: providerSelection.overflowCount })}
            </span>
          )}
        </span>
      </StatusItem>
      {popOpen &&
        popPos &&
        typeof document !== 'undefined' &&
        createPortal(
          <LazyDialogSlot reset={LazyGlobalQuotaOverviewPopover.reset} onError={() => setPopOpen(false)}>
            <LazyGlobalQuotaOverviewPopover
              popRef={popRef}
              popPos={popPos}
              platforms={platforms}
              nowSec={nowSec}
              quotaMode={quotaMode}
              setQuotaMode={setQuotaMode}
              onClose={() => setPopOpen(false)}
            />
          </LazyDialogSlot>,
          document.body,
        )}
    </span>
  )
}

// Why a turn failed, in words: the kinds Claude Code names its API errors by.
const FAILED_KINDS: Record<string, I18nKey> = {
  rate_limit: 'convo.failed.rate_limit',
  authentication_failed: 'convo.failed.authentication_failed',
  billing_error: 'convo.failed.billing_error',
  server_error: 'convo.failed.server_error',
  invalid_request: 'convo.failed.invalid_request',
  compact_failed: 'convo.failed.compact_failed',
}
const EXIT_CODE_SIGNAL_NAMES: Record<number, string> = {
  1: 'SIGHUP',
  2: 'SIGINT',
  3: 'SIGQUIT',
  4: 'SIGILL',
  6: 'SIGABRT',
  7: 'SIGBUS',
  8: 'SIGFPE',
  9: 'SIGKILL',
  11: 'SIGSEGV',
  13: 'SIGPIPE',
  14: 'SIGALRM',
  15: 'SIGTERM',
}
const UNKNOWN_EXIT_REASON_KEYS: Record<string, I18nKey> = {
  fast_exit: 'convo.exitUnknownReason.fast_exit',
  npm_launcher: 'convo.exitUnknownReason.npm_launcher',
  unverified_body: 'convo.exitUnknownReason.unverified_body',
  survivors: 'convo.exitUnknownReason.survivors',
  wrapper_invalidated: 'convo.exitUnknownReason.wrapper_invalidated',
}
export const unknownExitWhy = (reason?: string) => {
  const k = reason && Object.hasOwn(UNKNOWN_EXIT_REASON_KEYS, reason) ? UNKNOWN_EXIT_REASON_KEYS[reason] : 'convo.exitUnknownReason.default'
  return t(k)
}
export const failedWhy = (kind: string) => {
  if (kind.startsWith('exit_code:')) {
    const code = kind.slice('exit_code:'.length)
    const n = Number(code)
    if (Number.isInteger(n) && n > 128 && n <= 255) {
      const sig = EXIT_CODE_SIGNAL_NAMES[n - 128]
      if (sig) return t('convo.failed.exit_code_sig', { code, signal: sig })
    }
    return t('convo.failed.exit_code', { code })
  }
  if (kind === 'launch_failed') return t('convo.failed.launch_failed')
  if (kind.startsWith('launch_failed:')) {
    const detail = kind.slice('launch_failed:'.length).trim()
    return detail ? t('convo.failed.launch_failed_detail', { detail }) : t('convo.failed.launch_failed')
  }
  if (kind.startsWith('exit_signal:')) {
    const sig = kind.slice('exit_signal:'.length)
    return /^\d+$/.test(sig) ? t('convo.failed.exit_signal_num', { signal: sig }) : t('convo.failed.exit_signal', { signal: sig })
  }
  if (kind === 'exit_unknown') return t('convo.failed.exit_unknown')
  if (kind === 'crash') return t('convo.failed.crash')
  return t(Object.hasOwn(FAILED_KINDS, kind) ? FAILED_KINDS[kind] : 'convo.failed.unknown')
}

// Clear Step 5 SWR & ItemsCache pools on auth changes and forgetConversations()
// (registered outside the `quotaSeen..askQuota` slice extracted by test-quota-polling.mjs).
onAuthChange(() => {
  clearSharedItemsCachePool()
  clearAllSwrCaches()
})
onForgetConversations(() => {
  clearSharedItemsCachePool()
  clearAllSwrCaches()
})

// WeakMap cache for computeFolds keyed by the exact Item[] reference returned
// by the per-session ItemsCache LRU, so remounting a cached conversation skips
// both items() and computeFolds() work.
const foldsByList = new WeakMap<Item[], Map<string, ReturnType<typeof computeFolds>>>()
function cachedComputeFolds(list: Item[], foldLatest: boolean, lang: string, i18nRev = getI18nRev()): ReturnType<typeof computeFolds> {
  let byOpts = foldsByList.get(list)
  const optKey = (foldLatest ? '1' : '0') + '\0' + lang + '\0' + String(i18nRev)
  const hit = byOpts?.get(optKey)
  if (hit) return hit
  const computed = computeFolds(list, t, { foldLatest, lang, i18nRev })
  if (!byOpts) {
    byOpts = new Map()
    foldsByList.set(list, byOpts)
  }
  byOpts.set(optKey, computed)
  return computed
}

// The branch's commits its upstream has not, and it has not of its upstream
// (GET …/git, read on the host: kept 5 s by the gateway), for the status
// bar: backed by an account/bind/gen-isolated SWR memory cache so switching
// back to a cached conversation renders immediately without flicker and skips
// redundant requests inside the 4s fresh window when rev/status has not changed.
type Upstream = { upstream: string; ahead: number; behind: number }
const UPSTREAM_EVERY = 60_000
function upstreamFromGit(g: GitSwrSnapshot | undefined, branch: string | undefined): Upstream | null {
  if (!g || !branch) return null
  return g.repo && g.upstream && g.branch === branch ? { upstream: g.upstream, ahead: g.ahead ?? 0, behind: g.behind ?? 0 } : null
}
function useUpstream(
  of: string | undefined,
  branch: string | undefined,
  bind?: ConvoBind,
  gen = 0,
  agentStatus?: string,
): Upstream | null {
  const hasOf = Boolean(of)
  const [sid, ofPane] = of ? of.split(' ') : ['', '']
  const effectivePane = ofPane || bind?.pane || ''
  const swrKey =
    hasOf && branch
      ? formatSwrKey({
          accountGen: authGen(),
          sessionId: sid,
          pane: effectivePane,
          pid: bind?.pid,
          start: bind?.start,
          agentSession: bind?.session,
          gen,
        })
      : ''
  const readCached = (key: string, br: string | undefined): { hit: boolean; up: Upstream | null; fresh: boolean } => {
    if (!key) return { hit: false, up: null, fresh: false }
    const res = gitSwrCache.read(key, Date.now(), { freshMs: GIT_SWR_FRESH_MS, revSig: br ?? '' })
    return { hit: res.hit, up: res.hit ? upstreamFromGit(res.value, br) : null, fresh: res.fresh }
  }
  const [got, setGot] = useState<{ key: string; up: Upstream | null } | null>(() => {
    if (!swrKey) return null
    const cached = readCached(swrKey, branch)
    return cached.hit ? { key: swrKey, up: cached.up } : null
  })
  const refreshRef = useRef<((force: boolean) => void) | null>(null)
  // Identity / scope / branch effect: depends on normalized identity (never raw `of` or streaming `rev`),
  // so upgrading `of` from paneless to the same `effectivePane` or streaming messages never aborts in-flight /git.
  useEffect(() => {
    if (!swrKey || !hasOf) {
      refreshRef.current = null
      return
    }
    const cached = readCached(swrKey, branch)
    if (cached.hit) {
      setGot((cur) =>
        cur?.key === swrKey &&
        cur.up?.upstream === cached.up?.upstream &&
        cur.up?.ahead === cached.up?.ahead &&
        cur.up?.behind === cached.up?.behind
          ? cur
          : { key: swrKey, up: cached.up },
      )
    }
    let alive = true
    let inFlight = false
    let pendingRefresh = false
    let ctl: AbortController | null = null
    const read = (force = false) => {
      if (!alive) return
      if (document.hidden) {
        if (force) pendingRefresh = true
        return
      }
      if (inFlight) {
        if (force) pendingRefresh = true
        return
      }
      if (!force) {
        const snap = gitSwrCache.read(swrKey, Date.now(), { freshMs: GIT_SWR_FRESH_MS, revSig: branch ?? '' })
        if (snap.hit && snap.fresh) return
      }
      pendingRefresh = false
      inFlight = true
      const c = (ctl = new AbortController())
      const reqAccount = authGen()
      const writeToken = gitSwrCache.beginRequest(swrKey)
      api<GitSwrSnapshot>(
        'GET',
        `/api/sessions/${sid}/git` + (effectivePane ? '?pane=' + encodeURIComponent(effectivePane) : ''),
        undefined,
        { signal: c.signal, timeoutMs: 20000 },
      )
        .then(
          (g) => {
            if (!alive || c.signal.aborted || authGen() !== reqAccount) return
            let resolved: GitSwrSnapshot = g
            if (!gitSwrCache.commit(writeToken, g, Date.now(), branch ?? '')) {
              const latest = gitSwrCache.read(swrKey, Date.now(), { freshMs: GIT_SWR_FRESH_MS })
              if (!latest.hit || !latest.value) return
              resolved = latest.value
            }
            setGot({ key: swrKey, up: upstreamFromGit(resolved, branch) })
          },
          () => {},
        )
        .finally(() => {
          if (ctl === c) ctl = null
          inFlight = false
          if (alive && pendingRefresh && !document.hidden) {
            read(true)
          }
        })
    }
    refreshRef.current = read
    if (!cached.hit || !cached.fresh) read(false)
    const timer = window.setInterval(() => read(true), UPSTREAM_EVERY)
    const onVis = () => {
      if (document.hidden) return
      read(pendingRefresh)
    }
    document.addEventListener('visibilitychange', onVis)
    return () => {
      alive = false
      if (refreshRef.current === read) refreshRef.current = null
      ctl?.abort()
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', onVis)
    }
  }, [hasOf, swrKey, sid, effectivePane, branch])
  // Coalesced refresh when a working turn finishes (working -> idle/done), without aborting in-flight reads.
  const prevStatusRef = useRef<{ key: string; status?: string }>({ key: swrKey, status: agentStatus })
  useEffect(() => {
    const prev = prevStatusRef.current
    prevStatusRef.current = { key: swrKey, status: agentStatus }
    if (prev.key === swrKey && prev.status === 'working' && (agentStatus === 'idle' || agentStatus === 'done')) {
      refreshRef.current?.(true)
    }
  }, [swrKey, agentStatus])
  if (!swrKey) return null
  if (got && got.key === swrKey) return got.up
  const fallback = readCached(swrKey, branch)
  return fallback.hit ? fallback.up : null
}

// What the pane in front says on the workbench's status bar: its cwd, branch,
// where its requests go, the subscription's quota.
function StatusFacts({ runsRef, of, meta, bind, gen, agentStatus, cwd, fallbackBranch, via, auth, quota, onRestartSession }: { runsRef?: (el: HTMLElement | null) => void; of?: string; meta?: ConvoMeta; bind?: ConvoBind; gen?: number; agentStatus?: string; cwd?: string; fallbackBranch?: string; via?: string; auth?: string; quota?: QuotaOf; onRestartSession?: () => void }) {
  const where = via || (auth === 'bedrock' ? 'Amazon Bedrock' : auth === 'vertex' ? 'Google Vertex AI' : '')
  const branch = meta?.branch || fallbackBranch
  const up = useUpstream(of, branch, bind, gen, agentStatus)
  const ab = up ? [up.ahead ? '↑' + up.ahead : '', up.behind ? '↓' + up.behind : ''].filter(Boolean).join(' ') : ''
  const [copiedCwd, setCopiedCwd] = useState(false)
  const copiedCwdTimer = useRef<number | null>(null)
  useEffect(() => {
    setCopiedCwd(false)
    if (copiedCwdTimer.current !== null) {
      window.clearTimeout(copiedCwdTimer.current)
      copiedCwdTimer.current = null
    }
    return () => {
      if (copiedCwdTimer.current !== null) {
        window.clearTimeout(copiedCwdTimer.current)
        copiedCwdTimer.current = null
      }
    }
  }, [cwd])
  const shortCwd = useMemo(() => {
    if (!cwd) return ''
    const cleaned = cwd.replace(/\/+$/, '') || '/'
    const homeMatch = /^\/(?:home|Users)\/[^/]+(\/.*)?$/.exec(cleaned)
    const display = homeMatch ? '~' + (homeMatch[1] ?? '') : cleaned
    const parts = display.split('/').filter(Boolean)
    if (parts.length <= 3) return display
    return (display.startsWith('~') ? '~/…/' : '…/') + parts.slice(-2).join('/')
  }, [cwd])
  const copyCwdNow = () => {
    if (!cwd) return
    void copyText(cwd).then((ok) => {
      if (!ok) return
      setCopiedCwd(true)
      if (copiedCwdTimer.current !== null) window.clearTimeout(copiedCwdTimer.current)
      copiedCwdTimer.current = window.setTimeout(() => {
        copiedCwdTimer.current = null
        setCopiedCwd(false)
      }, 1500)
    })
  }
  return (
    <>
      {cwd && (
        <StatusItem
          title={cwd}
          ariaLabel={copiedCwd ? t('convo.copiedPath') : `${t('convo.copyCwdTitle')}: ${cwd}`}
          onClick={copyCwdNow}
        >
          {copiedCwd ? (
            <>
              <Check size={12} aria-hidden="true" />
              <span className="wb-status-cwd">{t('convo.copiedPath')}</span>
            </>
          ) : (
            <>
              <Folder size={12} aria-hidden="true" />
              <span className="wb-status-cwd">{shortCwd}</span>
            </>
          )}
        </StatusItem>
      )}
      {branch && (
        <StatusItem title={t('convo.branch', { b: branch }) + (ab && up ? ' · ' + [up.ahead ? t('card.ahead', { n: up.ahead }) : '', up.behind ? t('card.behind', { n: up.behind }) : ''].filter(Boolean).join(' ') + ' ' + up.upstream : '')}>
          <GitBranch size={12} aria-hidden="true" />
          <span className="wb-status-branch">{branch}</span>
          {ab && <span className="wb-status-ab">{ab}</span>}
        </StatusItem>
      )}
      {/* (The pane in front's mode, model, context — buttons and menus: Runs puts them here.) */}
      <span className="wb-status-runs" ref={runsRef} />
      {where && (
        <StatusItem
          title={t('convo.viaHint', { host: where })}
          onClick={() => openSettingsModal('subscriptions', { via: where })}
        >
          <span className="wb-via">{t('convo.via', { host: where })}</span>
        </StatusItem>
      )}
      {quota && <QuotaChip key={'codex' in quota ? 'codex' : quota.sid + ' ' + quota.session} of={quota} onRestartSession={onRestartSession} />}
    </>
  )
}

// useRedraw: drawn again each so often while shown (a quota's window reset,
// its figures grown old, are said so with nothing else changing).
function useRedraw(ms: number, on = true) {
  const [, tick] = useState(0)
  useEffect(() => {
    if (!on) return
    const timer = setInterval(() => tick((n) => n + 1), ms)
    return () => clearInterval(timer)
  }, [ms, on])
}

function quotaClock(sec: number) {
  const d = new Date(sec * 1000)
  const time = hhmm(d)
  // (Another day: its date and weekday apart, "11月2日 周一 16:43". The
  // month short: spelt out, an English date ran the line it is on to two
  // — "resets November 15 Sun 22:59" — while "11月15日" never did.)
  return d.toDateString() === new Date().toDateString() ? time : [d.toLocaleDateString(getLang(), { month: 'short', day: 'numeric' }), d.toLocaleDateString(getLang(), { weekday: 'short' }), time].join(' ')
}

// untilShort: how long until a window resets, in its two largest units ("6d 19h", "1h 20m", "12m").
function untilShort(sec: number) {
  const m = Math.max(1, Math.round(sec / 60))
  const d = Math.floor(m / 1440)
  const h = Math.floor((m % 1440) / 60)
  const min = m % 60
  // (A unit of nothing is left out: "3d", not "3d 0h".)
  return d ? (h ? t('wb.untilDH', { d, h }) : t('wb.untilD', { d })) : h ? (min ? t('wb.untilHM', { h, m: min }) : t('wb.untilH', { h })) : t('wb.untilM', { m: min })
}

// resetClock: when a window of the quota comes back, as a line that fits
// beside "19% used ·". A window runs five hours or a week, so within the
// week ahead the weekday says it ("Sun 22:59") and the date would only
// make the line too long to fit — which is how it read before, wrapped
// under itself. Further off than that (nothing in a quota should be), the
// date as well.
function resetClock(sec: number) {
  const d = new Date(sec * 1000)
  const time = hhmm(d)
  if (d.toDateString() === new Date().toDateString()) return time
  const week = d.toLocaleDateString(getLang(), { weekday: 'short' })
  return sec * 1000 - Date.now() < 7 * 86400000 ? [week, time].join(' ') : [d.toLocaleDateString(getLang(), { month: 'short', day: 'numeric' }), week, time].join(' ')
}

// The two windows' use, bars at 80% and 95% coloured; then what is said of it.
// For agy (groups), each model family shows its remaining quota percentage and reset time.
function QuotaView({ shown, plan, children }: { shown?: { plan?: string; five_hour?: ConvoQuotaWindow; weekly?: ConvoQuotaWindow; groups?: QuotaGroup[] }; plan?: string; children?: ReactNode }) {
  const clock = resetClock
  const now = Date.now() / 1000
  const tier = quotaPlanLabel(plan ?? shown?.plan)
  return (
    <section className="convo-pop-sec convo-quota">
      <h3 className="convo-pop-head">
        <span>{t('quota.title')}</span>
        {tier && (
          <span className="convo-quota-plan" title={t('quota.plan', { plan: tier })}>
            {tier}
          </span>
        )}
      </h3>
      {shown?.groups?.length
        ? shown.groups.map((g) => (
            <div key={g.name} className="convo-quota-group">
              <div className="convo-quota-ghead">
                <ModelGlyph model={g.name} size={12} />
                <span>{g.name}</span>
              </div>
              {(
                [
                  ['quota.fiveHour', g.five_hour],
                  ['quota.weekly', g.weekly],
                ] as const
              ).map(([name, w]) => {
                if (!w) return null
                const left = Math.max(0, Math.min(100, Math.round(100 - w.used)))
                const full = left >= 100
                const expired = !full && w.resets_at > 0 && w.resets_at <= now
                return (
                  <div key={name} className="convo-runs-win">
                    <div className="convo-runs-row">
                      <span>{t(name)}</span>
                      <span>{full ? t('quota.full') : expired ? t('quota.reset') : t('quota.left', { n: left, at: clock(w.resets_at) })}</span>
                    </div>
                    {!expired && (
                      <div className={'convo-runs-bar' + (left <= 5 ? ' is-danger' : left <= 20 ? ' is-warn' : '')}>
                        <i style={{ width: left + '%' }} />
                      </div>
                    )}
                  </div>
                )
              })}
            </div>
          ))
        : shown &&
          (
            [
              ['quota.fiveHour', shown.five_hour],
              ['quota.weekly', shown.weekly],
            ] as const
          ).map(([name, w]) =>
            !w ? null : (
              <div key={name} className="convo-runs-win">
                <div className="convo-runs-row">
                  <span>{t(name)}</span>
                  <span>{w.resets_at <= now ? t('quota.reset') : t('quota.used', { n: Math.round(w.used), at: clock(w.resets_at) })}</span>
                </div>
                {w.resets_at > now && (
                  <div className={'convo-runs-bar' + quotaTone(w.used)}>
                    <i style={{ width: Math.min(100, w.used) + '%' }} />
                  </div>
                )}
              </div>
            ),
          )}
      {children}
    </section>
  )
}

// How the session's latest answer went, of the log's own rows: the tokens
// the model wrote, how long it took, and the rate of the two — which is
// what says whether the address a session's requests go to is a quick one.
// Where the log did not say how long, the tokens alone: a rate worked out
// of a time nobody said would be made up.
function AnswerPart({ answer }: { answer: ConvoAnswer }) {
  const secs = answer.ms && answer.ms > 0 ? answer.ms / 1000 : 0
  const rate = secs > 0 ? Math.round(answer.out / secs) : 0
  // (Under ten seconds to a tenth: most answers are that short, and whole
  // seconds there would round a rate by a fifth.)
  const s = secs >= 10 ? Math.round(secs).toLocaleString(getLang()) : secs.toFixed(1)
  const said = { o: answer.out.toLocaleString(getLang()), s, r: rate.toLocaleString(getLang()) }
  return (
    <div className="convo-runs-row">
      <span>{t('convo.lastAnswer')}</span>
      <span title={t(rate > 0 ? 'convo.answerHint' : 'convo.answerHintOut', said)}>
        {rate > 0 ? t('convo.answerRate', { o: tokens(answer.out), s, r: rate }) : t('convo.answerOut', { o: tokens(answer.out) })}
      </span>
    </div>
  )
}

// What the session used, as Claude Code's log last said it (cost-state):
// compact one-line-per-model breakdown with expandable token details (and hover tooltip).
function CostPart({ cost }: { cost?: ConvoCost }) {
  const [expanded, setExpanded] = useState<string | null>(null)
  if (!cost) return <p className="convo-runs-note convo-pop-sec">{t('convo.costNone')}</p>
  if (cost.acu !== undefined || cost.credits !== undefined) {
    const dv = formatDevinCostParts(cost, getLang(), { credits: (n) => t('convo.costCredits', { n }) })
    return (
      <section className="convo-pop-sec convo-cost">
        <h3 className="convo-pop-head">
          <span>{t('convo.costDevinTitle')}</span>
          <span className="convo-cost-total">{dv.acu ?? dv.credits}</span>
        </h3>
        {dv.acu && (
          <div className="convo-runs-row">
            <span>ACU</span>
            <span>{dv.acu}</span>
          </div>
        )}
        {dv.credits && (
          <div className="convo-runs-row">
            <span>Credits</span>
            <span>{dv.credits}</span>
          </div>
        )}
      </section>
    )
  }
  const d = cost.at ? new Date(cost.at) : null
  const at = !d ? '' : (d.toDateString() === new Date().toDateString() ? '' : d.toLocaleDateString(getLang(), { month: 'numeric', day: 'numeric' }) + ' ') + hhmm(d)
  const money = (n: number) => '$' + (n < 10 ? n.toFixed(2) : n.toFixed(1))
  const models = cost.models ?? []
  const labels = disambiguateCostModels(
    models.map((m) => m.model),
    modelName,
    (name, tag) => t('convo.costModelTag', { name, tag }),
  )
  return (
    <section className="convo-pop-sec convo-cost">
      <h3 className="convo-pop-head" title={at ? t('convo.costAt', { at }) : undefined}>
        <span>{t('convo.costTitle')}</span>
        <span className="convo-cost-total">{money(cost.usd)}</span>
      </h3>
      {models.map((m, idx) => {
        const open = expanded === m.model
        const parts = [
          t('convo.costIn', { n: tokens(m.in ?? 0) }),
          t('convo.costOut', { n: tokens(m.out ?? 0) }),
          t('convo.costRead', { n: tokens(m.cache_read ?? 0) }),
          t('convo.costWrite', { n: tokens(m.cache_write ?? 0) }),
        ]
        const tip = `${m.model}\n${parts.join(' · ')}`
        return (
          <div key={m.model} className="convo-cost-model">
            <button
              type="button"
              className="convo-cost-row"
              aria-expanded={open}
              title={tip}
              onClick={() => setExpanded(open ? null : m.model)}
            >
              <span className="convo-cost-chev" aria-hidden="true">
                {open ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
              </span>
              <span className="convo-cost-name">{labels[idx]}</span>
              <span className="convo-cost-usd">{money(m.usd ?? 0)}</span>
            </button>
            {open && (
              <div className="convo-cost-tokens is-detail">
                {parts.map((x) => (
                  <span key={x}>{x}</span>
                ))}
              </div>
            )}
          </div>
        )
      })}
      {(!!cost.added || !!cost.removed) && (
        <div className="convo-runs-row">
          <span>{t('convo.costLines')}</span>
          <span>
            +{(cost.added ?? 0).toLocaleString(getLang())} −{(cost.removed ?? 0).toLocaleString(getLang())}
          </span>
        </div>
      )}
      {cost.unknown && <p className="convo-runs-note">{t('convo.costUnknown')}</p>}
      <p className="convo-runs-note">{t('convo.costNote')}</p>
    </section>
  )
}

// How full the context is, as a ring: past 80%, in the warning colour.
function Gauge({ part, tick }: { part: number; tick?: number }) {
  const r = 5.5
  const c = 2 * Math.PI * r
  // (tick: where it compacts of itself, as a part of the window — a short stroke across the ring.)
  const a = tick ? tick * 2 * Math.PI - Math.PI / 2 : 0
  const at = (k: number) => [(7 + k * Math.cos(a)).toFixed(2), (7 + k * Math.sin(a)).toFixed(2)]
  return (
    <svg className={'convo-gauge' + (part >= 0.8 ? ' is-full' : '')} viewBox="0 0 14 14" width="14" height="14" aria-hidden="true">
      <circle cx="7" cy="7" r={r} className="convo-gauge-track" />
      <circle cx="7" cy="7" r={r} className="convo-gauge-fill" strokeDasharray={`${(part * c).toFixed(2)} ${c.toFixed(2)}`} transform="rotate(-90 7 7)" />
      {!!tick && tick < 1 && <line className="convo-gauge-tick" x1={at(r - 2.2)[0]} y1={at(r - 2.2)[1]} x2={at(r + 1.4)[0]} y2={at(r + 1.4)[1]} />}
    </svg>
  )
}

// A row of the list of agents to go to (see AgentsChat.tsx).

// The time on a row of the list, short: how long it has waited or worked;
// else when it came to rest — the clock's time today, the date before.
function stamp(r: Pick<ConvoListRow, 'since' | 'status'>, now: number): string {
  const age = stampAgeMs(r.since, now)
  if (age === null) return ''
  // (Waiting or at work: how long, short — its colour and group say which; the room is the title's.)
  if (r.status === 'working' || r.status === 'blocked') {
    const m = Math.floor(age / 60000)
    return m < 1 ? t('convo.short.now') : m < 60 ? t('convo.short.m', { n: m }) : m < 48 * 60 ? t('convo.short.h', { n: Math.floor(m / 60) }) : t('convo.short.d', { n: Math.floor(m / 1440) })
  }
  const d = new Date(r.since!)
  if (r.since! >= dayStart(now)) return hhmm(d)
  // (Before today: its date, short — never a word wider than a time.)
  return d.toLocaleDateString(getLang(), { month: 'numeric', day: 'numeric' })
}

// Shared 30s clock for sidebar row ages, background-task durations, and hover
// cards so periodic relative-time ticks only re-render the leaf age spans
// instead of diffing the entire 40-row AgentList tree.
let sideClockTick = Date.now()
let sideClockTimer: ReturnType<typeof setInterval> | undefined
const sideClockListeners = new Set<() => void>()
function subscribeSideClock(fn: () => void): () => void {
  sideClockListeners.add(fn)
  if (sideClockTimer === undefined) {
    sideClockTick = Date.now()
    sideClockTimer = setInterval(() => {
      sideClockTick = Date.now()
      for (const listener of sideClockListeners) listener()
    }, 30000)
  }
  return () => {
    sideClockListeners.delete(fn)
    if (sideClockListeners.size === 0 && sideClockTimer !== undefined) {
      clearInterval(sideClockTimer)
      sideClockTimer = undefined
    }
  }
}
function getSideClockTick(): number {
  return sideClockTick
}
function useSideClockNow(): number {
  const tick = useSyncExternalStore(subscribeSideClock, getSideClockTick, getSideClockTick)
  return Math.max(tick, Date.now())
}

export const RowAge = memo(function RowAge({
  since,
  status,
  primary,
  bgWords,
  bgSecondary,
  drafted,
  lang: _lang,
}: {
  since?: number
  status: ConvoListRow['status']
  primary: ReturnType<typeof resolveAgentDisplayStatus>['primary']
  bgWords: string
  bgSecondary: boolean
  drafted: boolean
  lang: string
}) {
  const now = useSideClockNow()
  const sinceText = stamp({ since, status }, now)
  if (!bgWords && !sinceText && !drafted) return null
  const sinceTip = sinceText
    ? t(
        primary === 'blocked'
          ? 'convo.list.timeTip.blocked'
          : primary === 'done' || primary === 'failed'
            ? 'convo.list.timeTip.done'
            : primary === 'working'
              ? 'convo.list.timeTip.working'
              : primary === 'bg' || primary === 'stale'
                ? 'convo.list.timeTip.bg'
                : 'convo.list.timeTip.idle',
        { d: sinceText },
      )
    : undefined
  return (
    <span className="convo-list-when-t" title={!drafted ? sinceTip : undefined}>
      {bgWords && <span className={'convo-list-bg' + (bgWords === 'stale' ? ' is-stale' : '') + (bgSecondary ? ' is-secondary' : '')}>{t(bgWords === 'bg' ? 'convo.list.bg' : 'convo.list.bgStale')}</span>}
      {bgWords && (sinceText || drafted) && ' · '}
      {drafted ? (
        <span className="convo-list-draft" title={sinceTip || sinceText || undefined}>
          <PencilLine size={11} aria-hidden="true" />
          {t('convo.list.draft')}
        </span>
      ) : (
        sinceText
      )}
    </span>
  )
})

type SidebarPickHow = Parameters<ConvoListRow['onPick']>[0]

export function filterUncoveredWaitingSubagents<T extends { session_id?: string; pane?: string }>(
  waitingSubs: readonly T[] | undefined,
  waitingChildren: readonly { key: string; alertTargets?: string[] }[],
): T[] {
  if (!waitingSubs || waitingSubs.length === 0) return []
  if (waitingChildren.length === 0) return [...waitingSubs]
  const coveredTargets = new Set(collectWaitingAlertTargets(waitingChildren))
  const childKeys = new Set(waitingChildren.map((c) => c.key))
  return waitingSubs.filter((ws) => {
    if (!ws.session_id || !ws.pane) return true
    const target = `${ws.session_id}\0${ws.pane}`
    if (coveredTargets.has(target)) return false
    if (childKeys.has(`${ws.session_id} ${ws.pane}`) || childKeys.has(`${ws.session_id}:${ws.pane}`)) return false
    return true
  })
}

export function areAllWaitingSubagentsCovered(
  waitingSubs: readonly { session_id?: string; pane?: string }[] | undefined,
  waitingChildren: readonly { key: string; alertTargets?: string[] }[],
): boolean {
  if (!waitingSubs || waitingSubs.length === 0) return false
  return filterUncoveredWaitingSubagents(waitingSubs, waitingChildren).length === 0
}

export function resolveComposerModeTone(opts: {
  isCodex?: boolean
  isAgy?: boolean
  isOpenCode?: boolean
  collabNow?: string
  agyModeNow?: string
  policyNow?: string
  codexAutoReview?: boolean
}): {
  bypass: boolean
  isDefaultMode: boolean
  isPlanMode: boolean
  isElevatedMode: boolean
  modeToneClass: string
} {
  const policy = opts.policyNow || ''
  if (opts.isCodex) {
    const collab = opts.collabNow || 'default'
    const bypass = policy === 'never'
    const isPlanMode = !bypass && collab === 'plan'
    const isDefaultPolicy = !policy || policy === 'on-request' || policy === 'default'
    const isDefaultMode = !bypass && !isPlanMode && collab === 'default' && !opts.codexAutoReview && isDefaultPolicy
    const isElevatedMode = !bypass && !isDefaultMode && !isPlanMode
    const modeToneClass = bypass
      ? ' is-bypass'
      : isDefaultMode
        ? ' is-default-mode'
        : isPlanMode
          ? ' is-plan'
          : isElevatedMode
            ? ' is-elevated'
            : ''
    return { bypass, isDefaultMode, isPlanMode, isElevatedMode, modeToneClass }
  }
  const bypass = !opts.collabNow && !opts.isAgy && policy === 'bypassPermissions'
  const effectiveModeKey = opts.isAgy
    ? (opts.agyModeNow || 'default')
    : opts.isOpenCode
      ? (policy || 'build')
      : (policy || 'default')
  const isDefaultMode =
    !bypass &&
    (!effectiveModeKey ||
      effectiveModeKey === 'default' ||
      effectiveModeKey === 'on-request' ||
      (!!opts.isOpenCode && effectiveModeKey === 'build'))
  const isPlanMode = !bypass && effectiveModeKey === 'plan'
  const isElevatedMode = !bypass && !isDefaultMode && !isPlanMode
  const modeToneClass = bypass
    ? ' is-bypass'
    : isDefaultMode
      ? ' is-default-mode'
      : isPlanMode
        ? ' is-plan'
        : isElevatedMode
          ? ' is-elevated'
          : ''
  return { bypass, isDefaultMode, isPlanMode, isElevatedMode, modeToneClass }
}

// Module-level MRU visit timestamps for the mobile fast conversation switcher's
// "Recent" horizontal quick-switch strip.
const recentConvoVisitedAt = new Map<string, number>()

export function recordRecentConvoVisit(key: string, now = Date.now()): void {
  if (!key) return
  recentConvoVisitedAt.delete(key)
  recentConvoVisitedAt.set(key, now)
  if (recentConvoVisitedAt.size > 64) {
    const oldest = recentConvoVisitedAt.keys().next().value
    if (oldest !== undefined) recentConvoVisitedAt.delete(oldest)
  }
}

export function selectRecentPickerRows(
  rows: readonly ConvoListRow[],
  visitedAt: ReadonlyMap<string, number> = recentConvoVisitedAt,
  limit = 4,
): ConvoListRow[] {
  const candidates = rows.filter((r) => !r.current && !r.exited)
  if (!candidates.length || limit <= 0) return []
  const priority = (r: ConvoListRow) => {
    const st = r.liveStatus ?? r.status
    if (st === 'blocked') return 3
    if (st === 'working') return 2
    if (st === 'done') return 1
    return 0
  }
  return [...candidates]
    .sort((a, b) => {
      const va = visitedAt.get(a.key) ?? 0
      const vb = visitedAt.get(b.key) ?? 0
      if (va !== vb) return vb - va
      const pa = priority(a)
      const pb = priority(b)
      if (pa !== pb) return pb - pa
      const sa = a.since ?? a.createdAt ?? 0
      const sb = b.since ?? b.createdAt ?? 0
      if (sa !== sb) return sb - sa
      return a.title.localeCompare(b.title)
    })
    .slice(0, limit)
}

export interface SidebarRowSub {
  counts: ParentChildCounts
  count: number
  collapsed: boolean
  dot: string
}

export interface SidebarRowBgCmdFold {
  count: number
  expanded: boolean
  live: boolean
}

export interface SidebarRowProps {
  row: ConvoListRow
  flat: boolean
  groupId: string
  groupKind: AgentGroup['kind']
  isTree: boolean
  hasMenu: boolean
  isMenuOpen: boolean
  isHighlighted: boolean
  drafted: boolean
  lang: string
  sub?: SidebarRowSub
  bgCmdFold?: SidebarRowBgCmdFold
  onPickRow: (key: string, how?: SidebarPickHow) => void
  onRowNav: (e: React.KeyboardEvent<HTMLButtonElement>) => void
  onMenuKey: (key: string, e: React.KeyboardEvent) => void
  onContextMenu: (key: string, e: React.MouseEvent) => void
  onToggleMenu: (key: string) => void
  onMouseEnter: (key: string, el: HTMLElement) => void
  onMouseLeave: () => void
  onToggleParent: (key: string) => void
  onToggleBgCmds?: (key: string) => void
}

function sameParentChildCounts(a: ParentChildCounts, b: ParentChildCounts): boolean {
  return (
    a === b ||
    (a.count === b.count &&
      a.subagentCount === b.subagentCount &&
      a.activeSubagentCount === b.activeSubagentCount &&
      a.inactiveSubagentCount === b.inactiveSubagentCount &&
      a.idleSubagentCount === b.idleSubagentCount &&
      a.failedSubagentCount === b.failedSubagentCount &&
      a.runningCliCount === b.runningCliCount &&
      a.runningNativeAgentCount === b.runningNativeAgentCount &&
      a.runningCmdCount === b.runningCmdCount &&
      a.runningBgCount === b.runningBgCount &&
      a.endedCmdCount === b.endedCmdCount &&
      a.endedCliCount === b.endedCliCount &&
      a.endedBgCount === b.endedBgCount &&
      a.hasToggle === b.hasToggle)
  )
}

function sameSidebarSub(a?: SidebarRowSub, b?: SidebarRowSub): boolean {
  if (a === b) return true
  if (!a || !b) return false
  return a.count === b.count && a.collapsed === b.collapsed && a.dot === b.dot && sameParentChildCounts(a.counts, b.counts)
}

function sameRowTasksVisual(a?: readonly RowTask[], b?: readonly RowTask[]): boolean {
  if (a === b) return true
  if (!a || !b) return (a?.length ?? 0) === (b?.length ?? 0)
  if (a.length !== b.length) return false
  for (let i = 0; i < a.length; i++) {
    const x = a[i]
    const y = b[i]
    if (
      x.kind !== y.kind ||
      x.id !== y.id ||
      x.live !== y.live ||
      x.status !== y.status ||
      x.agent !== y.agent ||
      x.task !== y.task
    ) {
      return false
    }
  }
  return true
}

function sameSidebarRowData(a: ConvoListRow, b: ConvoListRow): boolean {
  if (a === b) return true
  return (
    a.key === b.key &&
    a.title === b.title &&
    a.where === b.where &&
    a.now === b.now &&
    a.program === b.program &&
    a.status === b.status &&
    a.liveStatus === b.liveStatus &&
    a.lastStatus === b.lastStatus &&
    a.lost === b.lost &&
    a.lostAt === b.lostAt &&
    a.reconnecting === b.reconnecting &&
    a.bg === b.bg &&
    a.bgN === b.bgN &&
    a.model === b.model &&
    a.failed === b.failed &&
    a.exited === b.exited &&
    a.exitAbnormal === b.exitAbnormal &&
    a.exitCode === b.exitCode &&
    a.exitSignal === b.exitSignal &&
    a.exitUnknownReason === b.exitUnknownReason &&
    a.interrupted === b.interrupted &&
    a.bgOverflow === b.bgOverflow &&
    a.since === b.since &&
    a.current === b.current &&
    a.inSplit === b.inSplit &&
    a.pinned === b.pinned &&
    a.waitKind === b.waitKind &&
    a.nestDepth === b.nestDepth &&
    a.nestedParentKey === b.nestedParentKey &&
    a.viaParentTitle === b.viaParentTitle &&
    a.crossParentTitle === b.crossParentTitle &&
    a.worktree?.label === b.worktree?.label &&
    a.worktree?.title === b.worktree?.title &&
    a.cmds?.n === b.cmds?.n &&
    (a.cmds?.list.length ?? 0) === (b.cmds?.list.length ?? 0) &&
    sameRowTasksVisual(a.tasks, b.tasks)
  )
}

export function areSidebarRowPropsEqual(prev: SidebarRowProps, next: SidebarRowProps): boolean {
  return (
    prev.flat === next.flat &&
    prev.groupId === next.groupId &&
    prev.groupKind === next.groupKind &&
    prev.isTree === next.isTree &&
    prev.hasMenu === next.hasMenu &&
    prev.isMenuOpen === next.isMenuOpen &&
    prev.isHighlighted === next.isHighlighted &&
    prev.drafted === next.drafted &&
    prev.lang === next.lang &&
    prev.onPickRow === next.onPickRow &&
    prev.onRowNav === next.onRowNav &&
    prev.onMenuKey === next.onMenuKey &&
    prev.onContextMenu === next.onContextMenu &&
    prev.onToggleMenu === next.onToggleMenu &&
    prev.onMouseEnter === next.onMouseEnter &&
    prev.onMouseLeave === next.onMouseLeave &&
    prev.onToggleParent === next.onToggleParent &&
    prev.onToggleBgCmds === next.onToggleBgCmds &&
    sameSidebarSub(prev.sub, next.sub) &&
    (prev.bgCmdFold === next.bgCmdFold ||
      (!!prev.bgCmdFold &&
        !!next.bgCmdFold &&
        prev.bgCmdFold.count === next.bgCmdFold.count &&
        prev.bgCmdFold.expanded === next.bgCmdFold.expanded &&
        prev.bgCmdFold.live === next.bgCmdFold.live)) &&
    sameSidebarRowData(prev.row, next.row)
  )
}

export const SidebarRow = memo(function SidebarRow({
  row: r,
  flat,
  groupId,
  groupKind,
  isTree,
  hasMenu,
  isMenuOpen,
  isHighlighted,
  drafted,
  lang,
  sub,
  bgCmdFold,
  onPickRow,
  onRowNav,
  onMenuKey,
  onContextMenu,
  onToggleMenu,
  onMouseEnter,
  onMouseLeave,
  onToggleParent,
  onToggleBgCmds,
}: SidebarRowProps) {
  const isChild = r.nestDepth === 1
  const isNestedVisual = isTree || isChild
  const display = resolveAgentDisplayStatus(r)
  const mark = display.mark
  // (Its state by one mark — shared with the top agent tabs via resolveAgentDisplayStatus.)
  const failed = display.primary === 'failed' ? r.failed : undefined
  const interrupted = !r.lost && !failed && !display.hasBg && !display.bgStale && r.status !== 'blocked' && r.status !== 'working' && !!r.interrupted
  const exitAbnormal = !r.lost && !r.reconnecting && !!r.exited && !!r.exitAbnormal
  const exitFailKind = exitAbnormal ? r.failed || 'exit_unknown' : undefined
  const exited = !r.lost && !r.reconnecting && !failed && !display.hasBg && !display.bgStale && r.status !== 'blocked' && r.status !== 'working' && !!r.exited
  // (At rest, nothing to say of it but when; interrupted/exited turns explicitly say so.)
  const said = (display.primary !== 'idle' && display.primary !== 'unknown') || interrupted || exited
  const hasSince = typeof r.since === 'number' && Number.isFinite(r.since) && r.since > 0
  // (Its turn over, work of its left going — subagents, commands —: said in
  // words by its time, as its dot alone did not say it; what goes on, in its
  // tooltip. When done/failed, shown in secondary muted styling so done keeps priority.)
  const bgSaid = display.bgStale ? 'stale' : display.hasBg && display.primary !== 'blocked' && display.primary !== 'working' ? 'bg' : ''
  const bgSecondary = bgSaid === 'bg' && (display.primary === 'done' || display.primary === 'failed')
  const rowBgNote =
    (display.primary === 'done' || display.primary === 'failed') && display.hasBg
      ? formatBgRunningNote(countBgWork({ bgN: r.bgN, cmds: r.cmds, tasks: r.tasks, bgOverflow: r.bgOverflow }), t, 'convo.status.bg')
      : ''
  const hasSub = !!sub
  const parentRef = r.viaParentTitle
    ? r.viaParentTitle
    : r.crossParentTitle
      ? t('convo.lineage.fromParent', { name: r.crossParentTitle })
      : ''
  // (A child's model first: what tells a parent's helpers apart — workbench 11-23.)
  const childSub = isChild ? [r.model ? shortModelName(r.model) : '', r.where, parentRef ? '↳ ' + parentRef : ''].filter(Boolean).join(' · ') : ''
  const isSingleChild = isChild && !childSub
  // (One line a row, with a mouse: its state the dot on its icon's corner, and
  // "Background" said in its hover card, not in the line — workbench 11-23, plan 2.)
  const bgWords = flat ? '' : bgSaid
  const iconDot = flat ? mark : ''
  const todoReason = todoReasonOf(r)
  const reasonTag = groupKind === 'todo' || (todoReason?.key === 'convo.reason.error' && exited && exitAbnormal) ? todoReason : null
  const exitedTag = !reasonTag && groupKind !== 'todo' && exited
  const subLabels = sub ? parentToggleLabels(sub.counts, sub.collapsed, t) : null
  const showAge = (bgWords || hasSince || drafted) && !reasonTag
  const whenEl =
    hasSince || bgWords || drafted || reasonTag || exitedTag || (!flat && mark) ? (
      <span className="convo-list-when">
        {!flat && mark && <span className={'convo-list-sdot is-' + mark} aria-hidden="true" />}
        {reasonTag && (
          <span className={'convo-list-reason is-' + reasonTag.tone} data-reason={reasonTag.key}>
            {t(reasonTag.key)}
          </span>
        )}
        {exitedTag && (
          <span
            className={'convo-list-exited' + (exitAbnormal ? ' is-abnormal' : '')}
            data-exited=""
            data-exit-abnormal={exitAbnormal ? '1' : undefined}
            title={
              exitFailKind
                ? failedWhy(exitFailKind)
                : !exitAbnormal && r.exitCode === undefined && !r.exitSignal
                  ? t('convo.status.exitedUnknownWithReason', { reason: unknownExitWhy(r.exitUnknownReason) })
                  : undefined
            }
          >
            {t('convo.status.exited')}
          </span>
        )}
        {/* (The words in their own span: a single-line row's menu button
            takes their place on hover or focus, and its mark stays.) */}
        {showAge && (
          <RowAge
            since={r.since}
            status={r.status}
            primary={display.primary}
            bgWords={bgWords}
            bgSecondary={bgSecondary}
            drafted={drafted}
            lang={lang}
          />
        )}
      </span>
    ) : null
  const oneLine = flat || isSingleChild
  const whereText = isChild ? childSub : r.where && r.where !== r.title ? r.where : ''
  const lostHint = r.lost ? (r.lostAt ? t('convo.list.lostSince', { time: hhmm(new Date(r.lostAt)) }) : t('convo.list.lost')) : ''
  return (
    <div
      data-flip={'r:' + r.key}
      className={
        'convo-list-item' +
        (hasMenu ? ' has-menu' : '') +
        (hasSub ? ' has-children' : '') +
        (isMenuOpen ? ' is-menu' : '') +
        (isNestedVisual ? ' is-nested' : '') +
        (isChild ? ' is-child' : '') +
        (isSingleChild ? ' is-single' : '')
      }
      onMouseEnter={(e) => {
        // (Not on a touch screen: a tap sends one too, and the card would stay over the list.)
        onMouseEnter(r.key, e.currentTarget)
      }}
      onMouseLeave={onMouseLeave}
      onContextMenu={hasMenu ? (e) => onContextMenu(r.key, e) : undefined}
    >
      <button
        type="button"
        className={'convo-list-row is-' + r.status + (r.lost ? ' is-lost' : '') + (r.reconnecting ? ' is-reconnecting' : '') + (failed ? ' is-failed' : '') + (isNestedVisual ? ' is-nested' : '') + (isChild ? ' is-child' : '') + (isHighlighted ? ' is-hi' : '')}
        data-row={r.key}
        aria-current={r.current || undefined}
        onClick={(e) => onPickRow(r.key, e.metaKey || e.ctrlKey ? 'tab' : e.altKey ? 'split' : undefined)}
        onDoubleClick={(e) => {
          if (e.metaKey || e.ctrlKey || e.altKey) return
          onPickRow(r.key, 'pin')
        }}
        // (The middle button: a new tab, as a link's. Held down, it would start the page's scrolling.)
        onMouseDown={(e) => e.button === 1 && e.preventDefault()}
        onAuxClick={(e) => {
          if (e.button !== 1) return
          e.preventDefault()
          onPickRow(r.key, 'tab')
        }}
        onKeyDown={(e) => {
          onRowNav(e)
          if (!e.defaultPrevented && hasMenu) onMenuKey(r.key, e)
        }}
      >
        <AgentIcon program={r.program} size={flat ? (isChild ? (isTouchOnly ? 16 : 14) : isTouchOnly ? 18 : 16) : isChild ? 18 : 20} bare dot={iconDot ? (iconDot as NonNullable<Parameters<typeof AgentIcon>[0]['dot']>) : undefined} />
        {/* (Two lines a row, always: its name; where it is — the session's title,
            which tells alike names apart — and when. A third only for what
            waits on the person: what it asks, or messages not seen taken in.
            Nested same-workspace children stay compact on one line when they
            have no extra subtitle. Full details live in the hover card.) */}
        <span className="convo-list-text">
          <span className="convo-list-line">
            <span className="convo-list-title mux-name">{r.title}</span>
            {r.reconnecting && (
              <span className="convo-list-reconnecting" title={t('convo.list.reconnecting')}>
                {t('agents.reconnecting')}
              </span>
            )}
            {r.lost && !r.reconnecting && (
              <span className="convo-list-lost" title={lostHint}>
                <WifiOff size={12} aria-hidden="true" />
                <span className="sr-only">{lostHint}</span>
              </span>
            )}
            {r.inSplit && (
              <span className="convo-list-split" title={t('convo.split.rowBadge')}>
                <Columns2 size={12} aria-hidden="true" />
                <span className="sr-only">{t('convo.split.rowBadge')}</span>
              </span>
            )}
            {pinned(r) && groupId !== 'convo.group.pinned' && (
              <span className="convo-list-pin">
                <Pin size={12} aria-hidden="true" />
                <span className="sr-only">{t('convo.pinnedRow')}</span>
              </span>
            )}
            {/* (Its subagents' count by its name, a tap folding them: the
                pill at the row's end stays, for the keyboard, shown when focused.) */}
            {flat && sub && (
              <span
                className={'convo-list-kids' + (sub.collapsed ? ' is-collapsed' : '') + (sub.count === 0 ? ' is-icon-only' : '')}
                aria-hidden="true"
                title={subLabels?.title}
                onClick={(e) => {
                  e.preventDefault()
                  e.stopPropagation()
                  onMouseLeave()
                  onToggleParent(r.key)
                }}
              >
                {sub.dot && <span className={'convo-list-gdot is-' + sub.dot} />}
                {sub.collapsed ? <ChevronRight size={11} /> : <ChevronDown size={11} />}
                {sub.count > 0 && sub.count}
              </span>
            )}
            {flat && bgCmdFold && bgCmdFold.count > 0 && (
              <span
                role="button"
                tabIndex={0}
                className={'convo-list-bgcmd-badge' + (bgCmdFold.expanded ? ' is-open' : '') + (bgCmdFold.live ? ' is-live' : '')}
                aria-expanded={bgCmdFold.expanded}
                aria-label={t('mobileWb.bgCmdToggle', { n: bgCmdFold.count })}
                title={t('mobileWb.bgCmdToggle', { n: bgCmdFold.count })}
                onClick={(e) => {
                  e.preventDefault()
                  e.stopPropagation()
                  onMouseLeave()
                  onToggleBgCmds?.(r.key)
                }}
                onKeyDown={(e) => {
                  if (e.key === 'Enter' || e.key === ' ') {
                    e.preventDefault()
                    e.stopPropagation()
                    onToggleBgCmds?.(r.key)
                  }
                }}
              >
                {bgCmdFold.live && <span className="convo-list-bgcmd-dot" aria-hidden="true" />}
                <span>{t('mobileWb.bgCmdBadge', { n: bgCmdFold.count })}</span>
              </span>
            )}
            {flat && whereText && <span className="convo-list-where"><span className="convo-list-where-t">{whereText}</span></span>}
            {oneLine && whenEl}
          </span>
          {!oneLine && (
            <span className="convo-list-meta">
              <span className="convo-list-where">{whereText || '\u00a0'}</span>
              {whenEl}
            </span>
          )}
          {!isChild && parentRef && <span className="convo-list-parent-ref">↳ {parentRef}</span>}
          {/* (Its status by its dot only, and its group: in words for a screen
              reader, and shown where the system's colours take the dot's away.) */}
          {said && (
            <span
              className={
                'convo-list-status is-' +
                (display.primary === 'bg'
                  ? 'working'
                  : display.primary === 'stale' || interrupted
                    ? 'idle'
                    : display.primary)
              }
            >
              {(() => {
                const base = t(
                  display.primary === 'failed'
                    ? 'convo.status.failed'
                    : exited
                      ? 'convo.status.exited'
                      : interrupted
                        ? 'convo.status.interrupted'
                        : display.primary === 'bg'
                          ? 'convo.status.bg'
                          : display.primary === 'stale'
                            ? 'convo.status.bgStale'
                            : (`convo.status.${display.primary}` as I18nKey),
                )
                return rowBgNote ? `${base} · ${rowBgNote}` : base
              })()}
            </span>
          )}
          {r.status === 'blocked' && r.now && <span className="convo-list-now is-blocked">{r.now}</span>}
          {(failed || (exited && exitFailKind)) && <span className="convo-list-now is-failed">{failedWhy((failed || exitFailKind)!)}</span>}
          {!(r.status === 'blocked' && r.now) && !failed && !(exited && exitFailKind) && r.worktree && (
            <span className="convo-list-now convo-list-wt" title={r.worktree.title}>
              <GitFork size={11} className="convo-list-wt-ic" aria-hidden="true" />
              <span className="convo-list-wt-text">{r.worktree.label}</span>
            </span>
          )}
        </span>
      </button>
      {(hasMenu || hasSub) && (
        <span className="convo-list-actions">
          {hasMenu && (
            <button
              type="button"
              className="convo-list-dots"
              data-key={r.key}
              aria-label={t('convo.rowMenu', { name: r.title })}
              aria-haspopup="menu"
              aria-expanded={isMenuOpen}
              title={t('common.more')}
              onClick={() => onToggleMenu(r.key)}
              onKeyDown={(e) => onMenuKey(r.key, e)}
            >
              <MoreHorizontal size={16} aria-hidden="true" />
            </button>
          )}
          {sub && subLabels && (
            <button
              type="button"
              className={'convo-list-subpill' + (sub.collapsed ? ' is-collapsed' : '') + (sub.count === 0 ? ' is-icon-only' : '')}
              aria-expanded={!sub.collapsed}
              aria-label={subLabels.ariaLabel}
              title={subLabels.title}
              onClick={() => onToggleParent(r.key)}
            >
              {sub.dot && <span className={'convo-list-gdot is-' + sub.dot} aria-hidden="true" />}
              {sub.collapsed ? <ChevronRight size={11} aria-hidden="true" /> : <ChevronDown size={11} aria-hidden="true" />}
              {sub.count > 0 && <span>{sub.count}</span>}
            </button>
          )}
        </span>
      )}
    </div>
  )
}, areSidebarRowPropsEqual)

const SidebarTaskChild = memo(function SidebarTaskChild({
  rowKey,
  task: x,
  flat,
  onPickTask,
  onMouseEnter,
  onMouseLeave,
}: {
  rowKey: string
  task: RowTask
  flat: boolean
  onPickTask: (rowKey: string, task: RowTask) => void
  onMouseEnter: (rowKey: string, el: HTMLElement, task: RowTask) => void
  onMouseLeave: () => void
}) {
  const now = useSideClockNow()
  const isCmd = x.kind === 'cmd'
  const tf = formatBgTaskTime(x, now, t)
  const isLive = tf.state === 'live'
  const isFailed = tf.state === 'failed'
  const label = x.name || x.cmd || t(isCmd ? 'convo.bgCmd' : 'convo.bgTasks.agent')
  const hasShort = tf.compactText !== tf.text
  const srStatus = isLive
    ? t('convo.status.working')
    : isFailed
      ? tf.exitCodeText
        ? `${t('convo.bgTasks.failed')} (${tf.exitCodeText})`
        : t('convo.bgTasks.failed')
      : t('sub.cliEnded')
  return (
    <div
      data-flip={(isCmd ? 'm:' : 'c:') + rowKey + ':' + x.id}
      className={'convo-list-item is-nested is-child is-single ' + (isCmd ? 'is-bg-cmd' : 'is-bg-cli') + (isLive ? '' : isFailed ? ' is-ended is-failed' : ' is-ended')}
      onMouseEnter={(e) => onMouseEnter(rowKey, e.currentTarget, x)}
      onMouseLeave={onMouseLeave}
    >
      <button
        type="button"
        className={'convo-list-row ' + (isLive ? 'is-working' : 'is-idle is-ended') + (isFailed ? ' is-failed' : '') + ' is-nested is-child ' + (isCmd ? 'is-bg-cmd' : 'is-bg-cli')}
        data-bg-cli={isCmd ? undefined : x.agent}
        data-bg-cli-id={isCmd ? undefined : x.id}
        data-bg-cmd-id={isCmd ? x.id : undefined}
        data-bg-state={tf.state}
        title={isTouchOnly ? label || undefined : undefined}
        onClick={() => onPickTask(rowKey, x)}
      >
        <AgentIcon program={isCmd ? x.agentHint : x.agent} size={flat ? (isTouchOnly ? 16 : 14) : 18} bare dot={flat && isLive ? 'working' : undefined} badge={tf.state === 'live' ? undefined : tf.state} muted={!isLive} />
        <span className="convo-list-text">
          <span className="convo-list-line">
            <span className="convo-list-title">{label}</span>
            {(tf.text || (!flat && isLive)) && (
              <span className="convo-list-when">
                {!flat && isLive && <span className="convo-list-sdot is-working" aria-hidden="true" />}
                {tf.text && (
                  <span className="convo-list-when-t">
                    {hasShort ? (
                      <>
                        <span className="convo-when-full">{tf.text}</span>
                        <span className="convo-when-short" aria-hidden="true">{tf.compactText}</span>
                      </>
                    ) : (
                      tf.text
                    )}
                  </span>
                )}
              </span>
            )}
          </span>
          <span className={'convo-list-status ' + (isLive ? 'is-working' : isFailed ? 'is-failed' : 'is-idle')}>{srStatus}</span>
        </span>
      </button>
    </div>
  )
})

const SidebarBgTaskItem = memo(function SidebarBgTaskItem({
  rowKey,
  rowProgram,
  task: x,
  onPickTask,
  onMouseEnter,
  onMouseLeave,
}: {
  rowKey: string
  rowProgram?: string
  task: RowTask
  onPickTask: (rowKey: string, task: RowTask) => void
  onMouseEnter: (rowKey: string, el: HTMLElement, task: RowTask) => void
  onMouseLeave: () => void
}) {
  const now = useSideClockNow()
  const tf = formatBgTaskTime(x, now, t)
  const isLive = tf.state === 'live'
  const isFailed = tf.state === 'failed'
  const hasShort = tf.compactText !== tf.text
  const r = { program: rowProgram }
  const subProg = x.kind === 'cmd' ? x.agentHint : (x.agent || r.program)
  const hasSubIcon = !!(subProg && agentMark(subProg))
  return (
    <button
      type="button"
      className={'convo-bgrow' + (isLive ? '' : isFailed ? ' is-ended is-failed' : ' is-ended')}
      data-bg-state={tf.state}
      title={isTouchOnly ? x.name || undefined : undefined}
      onMouseEnter={(e) => {
        // (Its own card, of the command: what it does, its words, how long — doc UI item 19.)
        onMouseEnter(rowKey, e.currentTarget, x)
      }}
      onMouseLeave={onMouseLeave}
      onClick={() => onPickTask(rowKey, x)}
    >
      {hasSubIcon ? (
        <AgentIcon program={subProg} size={14} bare badge={tf.state === 'live' ? undefined : tf.state} muted={!isLive} />
      ) : isLive ? (
        <span className="convo-bgdot is-live" aria-hidden="true" />
      ) : isFailed ? (
        <X size={11} strokeWidth={2.25} className="convo-bgmark is-failed" aria-hidden="true" />
      ) : (
        <Check size={11} strokeWidth={2.25} className="convo-bgmark is-ended" aria-hidden="true" />
      )}
      <span className={'convo-bgrow-n' + (x.kind === 'cmd' && (!x.cmd || x.name === x.cmd) ? ' is-cmd' : '')}>{x.name || t(x.kind === 'cmd' ? 'convo.bgCmd' : 'convo.bgTasks.agent')}</span>
      {tf.text && (
        <span className="convo-bgrow-d">
          {hasShort ? (
            <>
              <span className="convo-when-full">{tf.text}</span>
              <span className="convo-when-short" aria-hidden="true">{tf.compactText}</span>
            </>
          ) : (
            tf.text
          )}
        </span>
      )}
    </button>
  )
})

function SidebarRowTip({
  rowTip,
  rows,
}: {
  rowTip: { key: string; task?: RowTask; rect: { top: number; bottom: number; left: number; right: number } }
  rows: ConvoListRow[]
}) {
  const now = useSideClockNow()
  if (rowTip.task) {
    // (A command or subagent it set going: its own card, plainer than an agent's — what it does in
    // the agent's words, how long it has run, the command's words whole, where its output goes. 11-26.)
    const x = rowTip.task
    const tipRow = rows.find((r) => r.key === rowTip.key)
    // (Gone from its row since — ended, the row gone —: no card left over it. Review b5-4.)
    if (!tipRow?.tasks?.some((y) => y.kind === x.kind && y.id === x.id)) return null
    const cardW = 320
    const vw = typeof window !== 'undefined' ? window.innerWidth : 1280
    const vh = typeof window !== 'undefined' ? window.innerHeight : 800
    const left = rowTip.rect.right + 10 + cardW <= vw - 8 ? rowTip.rect.right + 10 : Math.max(8, rowTip.rect.left - cardW - 10)
    const top = Math.min(Math.max(8, rowTip.rect.top - 4), Math.max(8, vh - 200))
    const isCmd = x.kind === 'cmd'
    const isCli = x.kind === 'agent' && !!x.agent
    const tipState = bgTaskState(x)
    const tipTime = formatBgTaskTipTime(x, now, t, duration)
    const words = (isCmd || isCli) && x.cmd && x.cmd !== x.name ? x.cmd : ''
    const outName = x.out ? x.out.slice(x.out.lastIndexOf('/') + 1) : ''
    return (
      <div className="convo-row-tip is-task" role="tooltip" style={{ top, left }}>
        <div className="convo-row-tip-head">
          <span className={'convo-row-tip-taskic' + (tipState === 'failed' ? ' is-failed' : tipState === 'done' ? ' is-ended' : '')} aria-hidden="true">
            {isCli ? (
              <AgentIcon program={x.agent} size={14} bare badge={tipState === 'live' ? undefined : tipState} muted={tipState !== 'live'} />
            ) : isCmd ? (
              <AgentIcon program={x.agentHint} size={14} bare badge={tipState === 'live' ? undefined : tipState} muted={tipState !== 'live'} />
            ) : tipRow.program && agentMark(tipRow.program) ? (
              <AgentIcon program={tipRow.program} size={14} bare badge={tipState === 'live' ? undefined : tipState} muted={tipState !== 'live'} />
            ) : (
              <span className={'agent-icon is-bare is-plain' + (tipState !== 'live' ? ' is-muted' : '')} style={{ width: 14, height: 14 }} aria-hidden="true">
                <Bot size={14} />
                {tipState !== 'live' && <AgentIconBadge kind={tipState} />}
              </span>
            )}
          </span>
          <div className="convo-row-tip-titles">
            <div className={'convo-row-tip-title' + (isCmd && !words && x.name ? ' is-mono' : '')}>{x.name || t(isCmd ? 'convo.rowTip.bgCmd' : 'convo.bgTasks.agent')}</div>
            <div className={'convo-row-tip-state' + (tipState === 'failed' ? ' is-failed' : '')}>
              <span className="convo-row-tip-kind">
                {tipState === 'live' ? (
                  <span className="convo-bgdot is-live" aria-hidden="true" />
                ) : tipState === 'failed' ? (
                  <X size={11} strokeWidth={2.25} className="convo-bgmark is-failed" aria-hidden="true" />
                ) : (
                  <Check size={11} strokeWidth={2.25} className="convo-bgmark is-ended" aria-hidden="true" />
                )}
                <span>{isCli ? t('convo.rowTip.bgCli', { cli: agentName(x.agent) }) : isCmd ? t('convo.rowTip.bgCmd') : t('convo.bgTasks.agent')}</span>
              </span>
              {tipTime && <span className="convo-row-tip-time">{tipTime}</span>}
            </div>
          </div>
        </div>
        {words && <pre className="convo-row-tip-code">{words}</pre>}
        {outName && (
          <div className="convo-row-tip-row">
            <FileText size={12} aria-hidden="true" />
            <span className="convo-row-tip-val is-mono">{outName}</span>
          </div>
        )}
        <div className="convo-row-tip-hint">{t(isCmd ? 'convo.rowTip.openCmd' : 'convo.rowTip.openSub')}</div>
      </div>
    )
  }
  const tipRow = rows.find((r) => r.key === rowTip.key)
  if (!tipRow) return null
  const tipSince = stamp(tipRow, now)
  const tipDisplay = resolveAgentDisplayStatus(tipRow)
  const tipMark = tipDisplay.mark
  const tipStatusKey: I18nKey | null =
    tipMark === 'blocked'
      ? 'convo.status.blocked'
      : tipMark === 'working'
        ? 'convo.status.working'
        : tipMark === 'bg'
          ? 'convo.status.bg'
          : tipMark === 'stale'
            ? 'convo.status.bgStale'
            : tipMark === 'failed'
              ? 'convo.status.failed'
              : tipMark === 'done'
                ? 'convo.status.done'
                : !tipRow.lost && tipRow.exited
                  ? 'convo.status.exited'
                  : !tipRow.lost && tipRow.interrupted
                    ? 'convo.status.interrupted'
                    : null
  const tipSecondaryBg =
    (tipDisplay.primary === 'done' || tipDisplay.primary === 'failed') && tipDisplay.hasBg
      ? formatBgRunningNote(countBgWork({ bgN: tipRow.bgN, cmds: tipRow.cmds, tasks: tipRow.tasks, bgOverflow: tipRow.bgOverflow }), t, 'convo.status.bg')
      : ''
  const tipStatusTone = tipMark
  const tipParent = tipRow.parentKey ? rows.find((p) => p.key === tipRow.parentKey)?.title : ''
  const cmds = tipRow.cmds?.list ?? []
  const tipBg = summarizeBgTasks(tipRow.tasks, { lost: tipRow.lost })
  const tipLiveCmdCount = tipBg.live.filter((x) => x.kind === 'cmd').length
  // (More of it, doc UI item 9, 11-24: what it is at — the step under way, or how its answer begins —, the
  // model that answered, why its turn failed. What waits on the person is said above already.)
  const tipGlance = tipRow.status !== 'blocked' ? (tipRow.glance?.() ?? '') : ''
  const tipModel = tipRow.model ? shortModelName(tipRow.model) : ''
  // (Its folder as one reads it: the home folder "~".)
  const tipFolder = tipRow.projectKey ? tipRow.projectKey.replace(/^\/(?:home|Users)\/[^/]+(?=\/|$)|^\/root(?=\/|$)/, '~') : ''
  const cardW = 320
  const vw = typeof window !== 'undefined' ? window.innerWidth : 1280
  const vh = typeof window !== 'undefined' ? window.innerHeight : 800
  const left = rowTip.rect.right + 10 + cardW <= vw - 8 ? rowTip.rect.right + 10 : Math.max(8, rowTip.rect.left - cardW - 10)
  const top = Math.min(Math.max(8, rowTip.rect.top - 4), Math.max(8, vh - 240))
  return (
    <div className="convo-row-tip" role="tooltip" style={{ top, left }}>
      {/* (Its state a dot and words under its names, not a badge beside them: the title had the
          card's width to itself no more and broke over three lines — doc UI item 22, 11-26.) */}
      <div className="convo-row-tip-head">
        <AgentIcon program={tipRow.program} size={18} bare />
        <div className="convo-row-tip-titles">
          <div className="convo-row-tip-title">{tipRow.title}</div>
          {tipRow.where && tipRow.where !== tipRow.title && <div className="convo-row-tip-sub">{tipRow.where}</div>}
          {tipStatusKey && (
            <div className={'convo-row-tip-state is-' + tipStatusTone}>
              <span className="convo-row-tip-dot" aria-hidden="true" />
              <span>
                {t(tipStatusKey)}
                {tipSecondaryBg && <span className="convo-row-tip-bg-sub"> · {tipSecondaryBg}</span>}
              </span>
            </div>
          )}
          {tipRow.reconnecting && (
            <div className="convo-row-tip-state is-reconnecting">
              <span>{t('convo.list.reconnecting')}</span>
            </div>
          )}
          {tipRow.lost && !tipRow.reconnecting && (
            <div className="convo-row-tip-state is-lost">
              <WifiOff size={12} aria-hidden="true" />
              <span>{tipRow.lostAt ? t('convo.list.lostSince', { time: hhmm(new Date(tipRow.lostAt)) }) : t('convo.list.lost')}</span>
            </div>
          )}
        </div>
      </div>
      {tipRow.status === 'blocked' && tipRow.now && (
        <div className="convo-row-tip-wait">
          <TriangleAlert size={13} aria-hidden="true" />
          <span>{tipRow.now}</span>
        </div>
      )}
      {tipGlance && (
        <div className="convo-row-tip-glance">
          <Activity size={13} aria-hidden="true" />
          <span>{tipGlance}</span>
        </div>
      )}
      {tipRow.failed && (
        <div className="convo-row-tip-wait is-failed">
          <TriangleAlert size={13} aria-hidden="true" />
          <span>{failedWhy(tipRow.failed)}</span>
        </div>
      )}
      {(tipParent || tipRow.sessionGroup || tipRow.projectKey || tipSince || tipModel) && (
        <div className="convo-row-tip-meta">
          {tipParent && (
            <div className="convo-row-tip-row">
              <GitFork size={12} aria-hidden="true" />
              <span className="convo-row-tip-val">{tipParent}</span>
            </div>
          )}
          {(tipRow.sessionGroup || tipSince) && (() => {
            const rawGroup = tipRow.sessionGroup || tipRow.program || ''
            const tipGroupText = stripTrailingMuxSuffix(rawGroup, tipRow.mux).stripped
            return (
              <div className="convo-row-tip-row">
                <Server size={12} aria-hidden="true" />
                <span className="convo-row-tip-val mux-name">{tipGroupText}</span>
                {tipRow.mux && <MuxBadge kind={tipRow.mux} size={11} className="convo-list-mux" />}
                {tipSince && <span className="convo-row-tip-time">{tipSince}</span>}
              </div>
            )
          })()}
          {tipFolder && (
            <div className="convo-row-tip-row">
              <Folder size={12} aria-hidden="true" />
              <span className="convo-row-tip-val is-mono" title={tipRow.projectKey}>{tipFolder}</span>
            </div>
          )}
          {tipModel && (
            <div className="convo-row-tip-row">
              <Cpu size={12} aria-hidden="true" />
              <span className="convo-row-tip-val">{tipModel}</span>
            </div>
          )}
        </div>
      )}
      {(tipRow.bg === 'running' || (tipRow.bg === 'stale' && tipMark !== 'stale') || cmds.length > 0) && (
        <div className="convo-row-tip-cmds">
          {tipRow.bg === 'running' && <div className="convo-row-tip-bgnote">{t('convo.list.bgAgents')}</div>}
          {tipRow.bg === 'stale' && tipMark !== 'stale' && <div className="convo-row-tip-bgnote is-stale">{t('convo.status.bgStale')}</div>}
          {cmds.slice(0, 3).map((c, idx) => (
            <div key={idx} className={'convo-row-tip-cmd' + (c.desc ? ' is-said' : '')}>
              <SquareTerminal size={11} aria-hidden="true" />
              <span>{c.desc || c.title || '?'}</span>
            </div>
          ))}
          {cmds.length > 0 && tipLiveCmdCount > Math.min(cmds.length, 3) && (
            <div className="convo-row-tip-more">{t('convo.rowTip.moreCmds', { n: tipLiveCmdCount - Math.min(cmds.length, 3) })}</div>
          )}
        </div>
      )}
    </div>
  )
}



// placed: where rows go (their group, their order) by another status than
// their own, by key (the picker's: as when it opened).
// query, onQuery: what it is searched for, where that is kept outside it
// (else its own).
// search: its search box shown whatever the count (asked for by ⌘K) and
// the focus put in it; onSearchLeft: the box left, empty (shown by the
// count again); hint: the key that asks for it, said in the box.
// (showSearch: shown whatever the count, the focus left to who opened it.)
// The side list's groups of old ones opened out: kept on this device, so a
// reload keeps them so.
const SIDE_OPEN_KEY = 'corral.convo.sideOpen'
const SIDE_FOLD_KEY = 'corral.convo.sideFold'
const SIDE_UNFOLD_KEY = 'corral.convo.sideUnfold'
const SIDE_PARENT_FOLD_KEY = 'corral.convo.parentFold'
// Legacy localStorage key cleared once on page load; idle-fold expansion now
// lives strictly in memory and collapses automatically when the page's
// authoritative selected conversation scope changes.
const SIDE_IDLE_OPEN_KEY = 'corral.convo.idleOpen'
const idleExpandedStore = createIdleExpandedStore({ legacyKey: SIDE_IDLE_OPEN_KEY })
const IdleExpandedScopeContext = createContext<string | null | undefined>(undefined)

export function IdleExpandedScopeProvider({
  scopeKey,
  active = true,
  children,
}: {
  scopeKey: string | null
  active?: boolean
  children: ReactNode
}) {
  useLayoutEffect(() => {
    if (active) idleExpandedStore.syncConversation(scopeKey)
  }, [active, scopeKey])
  return <IdleExpandedScopeContext.Provider value={scopeKey}>{children}</IdleExpandedScopeContext.Provider>
}

function idleExpandedForScope(scopeKey: string | null | undefined): readonly string[] {
  return scopeKey === undefined ? idleExpandedStore.snapshot() : idleExpandedStore.effectiveFor(scopeKey)
}

function useIdleExpanded(): readonly string[] {
  const scopeKey = useContext(IdleExpandedScopeContext)
  useSyncExternalStore(idleExpandedStore.subscribe, idleExpandedStore.snapshot, idleExpandedStore.snapshot)
  return idleExpandedForScope(scopeKey)
}
// Which agents' background tasks are opened out under their rows (UI item 8): kept on this device.
const SIDE_TASKS_OPEN_KEY = 'corral.convo.tasksOpen'
const TASKS_SHOWN = 6 // listed opened out, before "N more"

export function ListOrderMenu({ disabled }: { disabled?: boolean } = {}) {
  const prefs = usePrefs()
  const active = prefs.sidebarGroup !== 'status' || prefs.sidebarSort !== 'recent' || prefs.pinFixedOrder || !prefs.sidebarNestChildren
  const tick = (on: boolean) => (on ? <Check size={15} /> : undefined)
  return (
    <Menu
      label={t('convo.order.menu')}
      items={() => [
        { label: t('convo.order.groupStatus'), group: t('convo.order.groupBy'), icon: <Activity size={16} />, trail: tick(prefs.sidebarGroup === 'status'), checked: prefs.sidebarGroup === 'status', onSelect: () => setPrefs({ sidebarGroup: 'status' }) },
        { label: t('convo.order.groupProject'), icon: <Folder size={16} />, trail: tick(prefs.sidebarGroup === 'project'), checked: prefs.sidebarGroup === 'project', onSelect: () => setPrefs({ sidebarGroup: 'project' }) },
        { label: t('convo.order.groupSession'), icon: <Server size={16} />, trail: tick(prefs.sidebarGroup === 'session'), checked: prefs.sidebarGroup === 'session', onSelect: () => setPrefs({ sidebarGroup: 'session' }) },
        { label: t('convo.order.sortRecent'), group: t('convo.order.sortBy'), separator: true, icon: <Clock size={16} />, trail: tick(prefs.sidebarSort === 'recent'), checked: prefs.sidebarSort === 'recent', onSelect: () => setPrefs({ sidebarSort: 'recent' }) },
        { label: t('convo.order.sortSmart'), icon: <Sparkles size={16} />, trail: tick(prefs.sidebarSort === 'smart'), checked: prefs.sidebarSort === 'smart', onSelect: () => setPrefs({ sidebarSort: 'smart' }) },
        { label: t('convo.order.sortName'), icon: <ArrowDownAZ size={16} />, trail: tick(prefs.sidebarSort === 'name'), checked: prefs.sidebarSort === 'name', onSelect: () => setPrefs({ sidebarSort: 'name' }) },
        { label: t('convo.order.pinFixed'), group: t('convo.group.pinned'), separator: true, icon: <Pin size={16} />, trail: tick(prefs.pinFixedOrder), checked: prefs.pinFixedOrder, keepOpen: true, onSelect: () => setPrefs({ pinFixedOrder: !prefs.pinFixedOrder }) },
        { label: t('convo.order.nestChildren'), group: t('convo.lineage.childrenLabel'), separator: true, icon: <GitFork size={16} />, trail: tick(prefs.sidebarNestChildren), checked: prefs.sidebarNestChildren, keepOpen: true, onSelect: () => setPrefs({ sidebarNestChildren: !prefs.sidebarNestChildren }) },
      ]}
      button={(open, toggle) => (
        <button
          type="button"
          className={'icon-btn list-order-btn' + (active ? ' is-active' : '')}
          aria-expanded={open}
          aria-label={t('convo.order.menu')}
          title={t('convo.order.menu')}
          disabled={disabled}
          onClick={toggle}
        >
          <ArrowUpDown size={15} strokeWidth={1.75} aria-hidden="true" />
        </button>
      )}
    />
  )
}

export const AgentList = memo(function AgentList({ rows, totalCount, menus, onPicked, placed, query: given, onQuery, search, showSearch, onSearchLeft, hint, compact, showNew, showHintBanner = true, highlightCurrent, tools, statusFilters, beforeGroups, empty, openTaskIds, foldBgCmds = false }: { rows: ConvoListRow[]; totalCount?: number; menus?: boolean; onPicked?: () => void; placed?: Map<string, ConvoListRow>; query?: string; onQuery?: (q: string) => void; search?: number; showSearch?: boolean; onSearchLeft?: () => void; hint?: boolean; compact?: boolean; showNew?: boolean; showHintBanner?: boolean; highlightCurrent?: boolean; tools?: ReactNode; statusFilters?: ReactNode; beforeGroups?: ReactNode; empty?: ReactNode; openTaskIds?: ReadonlySet<string>; foldBgCmds?: boolean }) {
  const wbList = useWorkbench()
  const sideBanner = useCorraldSideBanner()
  // (compact: one line a row, its name, the session's title in grey after it, its
  // time; a second only for what waits on the person. Every list since 11-24, a
  // touch screen's too, its rows then 44 high to touch — the person liked the
  // desktop's; the touch ones showed half as many.)
  const flat = !!compact
  // Its rows' menu (menus: the side list's; the switcher's rows have none):
  // one for the list, of the row it was opened on by its key, as that row
  // may go to another group meanwhile and be drawn anew; at its "more"
  // button, or where it was right-clicked. Gone with the row, or when the
  // row is no longer shown (searched past, folded away).
  const [rowMenu, setRowMenu] = useState<{ key: string; anchor: DOMRect; at: 'below' | 'point'; sheet: boolean } | null>(null)
  const menuRow = rowMenu ? rows.find((r) => r.key === rowMenu.key && r.menu) : undefined
  useEffect(() => {
    if (rowMenu && (!menuRow || !dotsOf(rowMenu.key))) setRowMenu(null)
  })
  const dotsOf = (key: string) => firstShown<HTMLElement>(`.convo-list-dots[data-key="${CSS.escape(key)}"]`) // (not its copy in a tab behind)
  const closeMenu = useCallback(() => setRowMenu(null), [])
  const menuTrigger = useCallback(() => (rowMenu ? dotsOf(rowMenu.key) : null), [rowMenu])
  const openMenu = (key: string, at?: { x: number; y: number }) => {
    const b = dotsOf(key)
    if (!at && !b) return
    // (Its button the one the focus goes back to, a sheet's too: a tap
    // focuses nothing on some systems, the focus elsewhere meanwhile.)
    if (document.activeElement !== b) b?.focus({ preventScroll: true })
    setRowMenu({ key, anchor: at ? new DOMRect(at.x, at.y, 0, 0) : b!.getBoundingClientRect(), at: at ? 'point' : 'below', sheet: isCoarse() })
  }
  // (Opened from the keyboard, its menu key or Shift+F10: at the button; the
  // contextmenu that may follow it, while that menu is open, is the same
  // asking.)
  const keyOpened = useRef<{ key: string; at: number } | null>(null)
  // Something picked from it: the focus put on its button first (a dialog
  // it opens gives it back there), and onto that button again where it was
  // drawn anew meanwhile with the focus left nowhere (pinned: its row in
  // another group); on the first row where it is gone (closed). Looked at
  // once what was picked is done: as the list is drawn, and every 150 ms
  // while a dialog it opened is open (wherever the focus is meanwhile, its
  // button greyed as it asks, its backdrop pressed; shut, it need not draw
  // the list again).
  const refocus = useRef<{ key: string; el: HTMLElement | null; timer: number; dialog?: Element } | null>(null)
  const settle = useCallback(() => {
    const f = refocus.current
    if (!f) return
    // (The dialog it opened: the first seen since, none being open as it
    // was picked; waited for while that one is, not another after it.)
    f.dialog ??= modalNow() ?? undefined
    if (f.dialog?.isConnected) return
    // (Its button where it was: nothing to do, the focus there or gone on
    // since.)
    forget()
    const a = document.activeElement
    if (!f.el?.isConnected && (!a || a === document.body) && !modalNow()) (dotsOf(f.key) ?? firstShown<HTMLElement>('.convo-side .convo-list-row'))?.focus({ preventScroll: true })
  }, [])
  const forget = () => {
    if (refocus.current) clearInterval(refocus.current.timer)
    refocus.current = null
  }
  useEffect(settle)
  useEffect(() => forget, [])
  const menuItems = (r: ConvoListRow) => {
    const wrap = (fn: () => void) => () => {
      const el = dotsOf(r.key)
      el?.focus({ preventScroll: true })
      forget()
      refocus.current = { key: r.key, el, timer: window.setInterval(settle, 150) }
      fn()
    }
    return (r.menu!().filter(Boolean) as MenuItem[]).map((it): MenuItem => ({
      ...it,
      onSelect: it.onSelect && wrap(it.onSelect),
      actions: it.actions?.map((a) => ({ ...a, onSelect: wrap(a.onSelect) })),
    }))
  }
  const lang = getLang()
  const prefs = usePrefs()
  // Which of the long groups are opened out (by their name; shut again at
  // a tap).
  // (Groups opened out stay so as another agent is gone to, and across a reload: SIDE_OPEN_KEY.)
  const [open, setOpenNow] = useState<string[]>(() => keptNames(SIDE_OPEN_KEY))
  // Which dynamic (project/session) groups the user folded shut.
  const [folded, setFoldedNow] = useState<string[]>(() => keptNames(SIDE_FOLD_KEY))
  // Which default-collapsed groups (e.g. Exited) the user explicitly expanded.
  const [unfoldedDefaults, setUnfoldedDefaultsNow] = useState<string[]>(() => keptNames(SIDE_UNFOLD_KEY))
  // Which parent rows have their nested children folded shut.
  const [parentFolded, setParentFoldedNow] = useState<string[]>(() => keptNames(SIDE_PARENT_FOLD_KEY))
  // Which parent/nested rows have their finished children expanded out (memory only;
  // scoped strictly to the page's authoritative conversation identity, never derived from rows).
  const idleExpanded = useIdleExpanded()
  // Keep fold states synced with localStorage across mounted tabs/lists
  // so switching to a previously mounted agent tab never restores stale state.
  useEffect(() => {
    const unsubs = [
      subscribeKeptNames(SIDE_FOLD_KEY, setFoldedNow),
      subscribeKeptNames(SIDE_UNFOLD_KEY, setUnfoldedDefaultsNow),
      subscribeKeptNames(SIDE_PARENT_FOLD_KEY, setParentFoldedNow),
    ]
    return () => {
      for (const unsub of unsubs) unsub()
    }
  }, [])
  // Hover preview card for desktop pointers (replaces the raw multi-line OS title tooltip).
  // (Which have words typed and not sent: told by drafts.ts as one comes or goes.)
  const [, setDraftsSeen] = useState(0)
  useEffect(() => {
    const on = () => setDraftsSeen((n) => n + 1)
    window.addEventListener(DRAFTS_EVENT, on)
    return () => window.removeEventListener(DRAFTS_EVENT, on)
  }, [])
  const [rowTip, setRowTip] = useState<{ key: string; task?: RowTask; rect: { top: number; bottom: number; left: number; right: number } } | null>(null)
  const tipTimer = useRef<number | null>(null)
  const clearRowTip = useCallback(() => {
    if (tipTimer.current !== null) {
      window.clearTimeout(tipTimer.current)
      tipTimer.current = null
    }
    setRowTip(null)
  }, [])
  const scheduleRowTip = useCallback((key: string, el: HTMLElement, task?: RowTask) => {
    if (isCoarse()) return
    if (tipTimer.current !== null) window.clearTimeout(tipTimer.current)
    const rect = el.getBoundingClientRect()
    tipTimer.current = window.setTimeout(() => {
      tipTimer.current = null
      setRowTip({ key, task, rect: { top: rect.top, bottom: rect.bottom, left: rect.left, right: rect.right } })
    }, 320)
  }, [])
  useEffect(() => {
    if (rowMenu) clearRowTip()
  }, [rowMenu, clearRowTip])
  useEffect(() => {
    return () => {
      if (tipTimer.current !== null) window.clearTimeout(tipTimer.current)
    }
  }, [])
  // (Rows regrouped by a poll slide to their place; a search's are its own — useFlip.)
  const groupsEl = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const el = groupsEl.current
    if (!el) return
    const onScroll = () => clearRowTip()
    el.addEventListener('scroll', onScroll, { passive: true })
    return () => el.removeEventListener('scroll', onScroll)
  }, [clearRowTip])
  const setOpen = (f: (o: string[]) => string[]) =>
    setOpenNow((o) => {
      const now = f(o)
      keepNames(SIDE_OPEN_KEY, now)
      return now
    })
  const toggleFolded = (id: string, legacyIds?: readonly string[]) => {
    if (isGroupCollapsedByDefault(id)) {
      const nextUnfolded = toggleKeptName(SIDE_UNFOLD_KEY, id)
      setUnfoldedDefaultsNow(nextUnfolded)
      const curFolded = keptNames(SIDE_FOLD_KEY)
      if (curFolded.includes(id)) {
        const cleanedFolded = curFolded.filter((x) => x !== id)
        keepNames(SIDE_FOLD_KEY, cleanedFolded)
        setFoldedNow(cleanedFolded)
      }
      return
    }
    const migrated = migrateLegacyGroupIds(keptNames(SIDE_FOLD_KEY), groups)
    if (migrated.changed) keepNames(SIDE_FOLD_KEY, migrated.next)
    const next = toggleKeptName(SIDE_FOLD_KEY, id)
    if (legacyIds?.length && legacyIds.some((lid) => next.includes(lid))) {
      const cleaned = next.filter((x) => !legacyIds.includes(x))
      keepNames(SIDE_FOLD_KEY, cleaned)
      setFoldedNow(cleaned)
      return
    }
    setFoldedNow(next)
  }
  // (Background tasks hung under an agent's row: shut by default, opened out by a tap — UI item 8, 11-25.)
  const [tasksOpen, setTasksOpenNow] = useState<string[]>(() => keptNames(SIDE_TASKS_OPEN_KEY))
  const [tasksAll, setTasksAll] = useState<string[]>([])
  const [pickerBgExpanded, setPickerBgExpanded] = useState<string[]>([])
  const togglePickerBgExpanded = useCallback((key: string) => {
    setPickerBgExpanded((cur) => (cur.includes(key) ? cur.filter((k) => k !== key) : [...cur, key]))
  }, [])
  const toggleTasks = (key: string) =>
    setTasksOpenNow((f) => {
      const next = f.includes(key) ? f.filter((x) => x !== key) : [...f, key].slice(-200)
      keepNames(SIDE_TASKS_OPEN_KEY, next)
      return next
    })
  const toggleParentFolded = useCallback((key: string) => setParentFoldedNow(toggleKeptName(SIDE_PARENT_FOLD_KEY, key)), [])
  const toggleIdleExpanded = (key: string) => {
    idleExpandedStore.toggle(key)
  }
  // What it is searched for (by its title, where it is, its program, project or session): the
  // rest goes, and no group is folded.
  const [own, setOwn] = useState('')
  const query = given ?? own
  const setQuery = onQuery ?? setOwn
  // (Not a group opened or shut by a tap, nor a search typed or order switched: the change is the person's own.)
  useFlip(groupsEl, query.trim() + '|' + open.join() + '|' + folded.join() + '|' + unfoldedDefaults.join() + '|' + parentFolded.join() + '|' + idleExpanded.join() + '|' + prefs.sidebarGroup + '|' + prefs.sidebarSort + '|' + (prefs.pinFixedOrder ? '1' : '0') + '|' + (prefs.sidebarNestChildren ? '1' : '0'))
  // (Held as it was when the switcher opened: its status and time; whether it
  // is pinned, as it is now; liveStatus stays real-time so approvals always surface.)
  const at = (r: ConvoListRow): ConvoListRow => {
    const p = placed?.get(r.key)
    return p ? { ...p, liveStatus: r.liveStatus ?? r.status, pinned: r.pinned, failed: r.failed, interrupted: r.interrupted, inSplit: r.inSplit, parentKey: r.parentKey, lineageSource: r.lineageSource, createdAt: r.createdAt, worktree: r.worktree } : asHeld(r)
  }
  const [searchExpanded, setSearchExpanded] = useState(false)
  const [searchFocusTick, setSearchFocusTick] = useState(0)
  const [hostFilter, setHostFilter] = useState<number | null>(null)
  const rowsByKey = useMemo(() => new Map(rows.map((r) => [r.key, r])), [rows])
  const rowsByKeyRef = useRef(rowsByKey)
  rowsByKeyRef.current = rowsByKey
  const onPickedRef = useRef(onPicked)
  onPickedRef.current = onPicked
  const rowMenuKeyRef = useRef<string | null>(rowMenu?.key ?? null)
  rowMenuKeyRef.current = rowMenu?.key ?? null
  const openMenuRef = useRef(openMenu)
  openMenuRef.current = openMenu
  const stablePickRow = useCallback((key: string, how?: SidebarPickHow) => {
    clearRowTip()
    const r = rowsByKeyRef.current.get(key)
    if (!r) return
    const onPicked = onPickedRef.current
    const tok = !onPicked && !r.current ? holdSideScroll(r.key) : 0
    onPicked?.()
    // (of the one shown: nothing, or the end of a switch to another; the list may be of before. With ⌘ or
    // Ctrl a new tab, with ⌥ or Alt beside it — 11-24, as Claude Code's desktop app and Slack.)
    r.onPick(how)
    if (tok) queueMicrotask(() => clearSideScrollHold(tok))
  }, [clearRowTip])
  const stablePickTask = useCallback((key: string, x: RowTask) => {
    clearRowTip()
    const r = rowsByKeyRef.current.get(key)
    if (!r) return
    const onPicked = onPickedRef.current
    const tok = !onPicked && !r.current ? holdSideScroll(r.key) : 0
    onPicked?.()
    askTask(r.key, x)
    r.onPick()
    if (tok) queueMicrotask(() => clearSideScrollHold(tok))
  }, [clearRowTip])
  const stableRowMouseEnter = useCallback((key: string, el: HTMLElement, task?: RowTask) => {
    if (!rowMenuKeyRef.current && !isTouchOnly) scheduleRowTip(key, el, task)
  }, [scheduleRowTip])
  const stableContextMenu = useCallback((key: string, e: React.MouseEvent) => {
    e.preventDefault()
    clearRowTip()
    const k = keyOpened.current
    if (k && k.key === key && rowMenuKeyRef.current === key && Date.now() - k.at < 1000) return
    openMenuRef.current(key, { x: e.clientX, y: e.clientY })
  }, [clearRowTip])
  const stableToggleMenu = useCallback((key: string) => {
    if (rowMenuKeyRef.current === key) closeMenu()
    else openMenuRef.current(key)
  }, [closeMenu])
  const stableMenuKey = useCallback((key: string, e: React.KeyboardEvent) => {
    if (e.key !== 'ContextMenu' && !(e.key === 'F10' && e.shiftKey)) return
    e.preventDefault()
    keyOpened.current = { key, at: Date.now() }
    openMenuRef.current(key)
  }, [])
  const hostChips = useMemo(() => buildHostFilterChips(rows, rowsByKey), [rows, rowsByKey])
  const hasStatusFilters = !!statusFilters
  const hasHostFilters = hostChips.length >= 2
  const showFilterBar = hasStatusFilters || hasHostFilters
  const hostChipsSig = hostChips.map((c) => `${c.id}:${c.name}:${c.hasPending ? 1 : 0}`).join('|')
  const filterStripRef = useRef<HTMLDivElement>(null)
  const [filterFade, setFilterFade] = useState('')
  useEffect(() => {
    if (!showFilterBar) {
      setFilterFade('')
      return
    }
    const el = filterStripRef.current
    if (!el) return
    return attachFilterStrip(el, {
      onFadeChange: (next) => setFilterFade((cur) => (cur === next ? cur : next)),
    })
  }, [showFilterBar, hasStatusFilters, hasHostFilters, hostChipsSig])
  const activeHostFilter = hostFilter !== null && hostChips.some((c) => c.id === hostFilter) ? hostFilter : null
  useEffect(() => {
    if (hostFilter !== null && activeHostFilter === null) setHostFilter(null)
  }, [hostFilter, activeHostFilter])
  const hostRows = useMemo(
    () => (activeHostFilter === null ? rows : rows.filter((r) => r.hostId === activeHostFilter)),
    [rows, activeHostFilter],
  )
  const { found, hiddenBlocked, groups } = useMemo(() => {
    const trimmed = query.trim()
    const foundList = trimmed ? rankSearchMatches(hostRows.filter((r) => rowMatchesQuery(r, query, matchQuery)), query) : hostRows
    const foundKeysSet = new Set(foundList.map((r) => r.key))
    // Global approval protection: blocked agents filtered out by search or host filter remain 1 click away.
    const nextHiddenBlocked = trimmed || activeHostFilter !== null ? rows.filter((r) => isLiveBlocked(r) && !foundKeysSet.has(r.key)) : []
    const firstKeys = placed ? [...placed.keys()] : []
    const placeOf = (r: ConvoListRow) => (firstKeys.includes(r.key) ? firstKeys.indexOf(r.key) : firstKeys.length)
    const ordered = trimmed ? foundList : placed ? [...foundList].sort((a, b) => placeOf(a) - placeOf(b)) : foundList
    const mapped = ordered.map(at)
    const nextGroups: AgentGroup[] = trimmed
      ? mapped.length
        ? [{ id: 'search', kind: 'other', collapsible: false, rows: mapped, headerCount: mapped.length }]
        : []
      : buildAgentGroups(mapped, {
          group: prefs.sidebarGroup,
          sort: prefs.sidebarSort,
          pinFixed: prefs.pinFixedOrder,
          nestChildren: prefs.sidebarNestChildren,
          allKeys: rows.map((r) => r.key),
        })
    return { found: foundList, hiddenBlocked: nextHiddenBlocked, groups: nextGroups }
  }, [query, hostRows, activeHostFilter, rows, placed, prefs.sidebarGroup, prefs.sidebarSort, prefs.pinFixedOrder, prefs.sidebarNestChildren])
  useEffect(() => {
    if (!groups.length) return
    if (folded.length) {
      const migrated = migrateLegacyGroupIds(folded, groups)
      if (migrated.changed) {
        keepNames(SIDE_FOLD_KEY, migrated.next)
        setFoldedNow(migrated.next)
      }
    }
    if (open.length) {
      const migratedOpen = migrateLegacyGroupIds(open, groups)
      if (migratedOpen.changed) {
        keepNames(SIDE_OPEN_KEY, migratedOpen.next)
        setOpenNow(migratedOpen.next)
      }
    }
  }, [folded, open, groups])
  const showBar = rows.length > SEARCH_FROM || !!query || !!search || !!showSearch || searchExpanded
  const showOrder = Math.max(rows.length, totalCount ?? 0) > 1
  const orderDisabled = rows.length <= 1
  const showSearchTrigger = !showBar && Math.max(rows.length, totalCount ?? 0) > 0
  // Up and Down from its search box go through the rows as they are shown, Return opens the one marked — the
  // focus kept in the box, to go on typing; some words typed, the first found is marked (UI notes of 11-23:
  // the list over a full-width conversation, "/" opened it, the keys then did nothing).
  const [hi, setHi] = useState<string | null>(null)
  const shownRows = (el: Element) => [...(el.closest('.convo-side, .convo-picker, .agents-chat-pick')?.querySelectorAll<HTMLButtonElement>('button.convo-list-row[data-row]') ?? [])]
  // (Where its rows are found from: its toolbar, there from the first draw — words pasted in, or given, mark too. Review of 11-23.)
  const toolbarRef = useRef<HTMLDivElement>(null)
  const currentKey = rows.find((r) => r.current)?.key ?? null
  const currentKeyRef = useRef(currentKey)
  currentKeyRef.current = currentKey
  useLayoutEffect(() => {
    const el = toolbarRef.current
    if (!el) return setHi(null)
    const buttons = shownRows(el)
    const keys = buttons.map((b) => b.dataset.row ?? '').filter(Boolean)
    const start = initialPickerHighlight(keys, highlightCurrent || !!search ? currentKeyRef.current : null, query)
    setHi(start)
    if (start && !query.trim()) {
      buttons.find((b) => b.dataset.row === start)?.scrollIntoView({ block: 'nearest' })
    }
  }, [query, search, highlightCurrent])
  // (On a row itself — the list opened by its button puts the focus on the one shown —: Up and Down go to the
  // row before or after, Return opens it as a button does; Up from the first, back to the search box. The person
  // after the first fix, 11-23: opened, the keys did nothing.)
  const rowNav = useCallback((e: React.KeyboardEvent<HTMLButtonElement>) => {
    if ((e.key !== 'ArrowDown' && e.key !== 'ArrowUp') || e.altKey || e.metaKey || e.ctrlKey || e.shiftKey) return
    const all = shownRows(e.currentTarget)
    const at = all.indexOf(e.currentTarget)
    if (at < 0) return
    e.preventDefault()
    e.stopPropagation() // (not the conversation's own keys, which scroll it)
    const field = toolbarRef.current?.querySelector<HTMLInputElement>('.list-search input')
    if (e.key === 'ArrowUp' && at === 0 && field) return field.focus()
    const to = all[e.key === 'ArrowDown' ? (at + 1) % all.length : (at - 1 + all.length) % all.length]
    to.focus()
    to.scrollIntoView({ block: 'nearest' })
  }, [])
  const navKey = (e: React.KeyboardEvent<HTMLInputElement>) => {
    if (composing(e.nativeEvent)) return
    const all = shownRows(e.currentTarget)
    if (!all.length) return
    const keys = all.map((b) => b.dataset.row ?? '')
    const at = all.findIndex((b) => b.dataset.row === hi)
    if (!e.altKey && !e.metaKey && !e.ctrlKey && (e.key === 'ArrowDown' || e.key === 'ArrowUp')) {
      e.preventDefault()
      const nextKey = nextPickerHighlight(keys, hi, e.key === 'ArrowDown' ? 1 : -1)
      setHi(nextKey)
      if (nextKey) all.find((b) => b.dataset.row === nextKey)?.scrollIntoView({ block: 'nearest' })
    } else if (e.key === 'Enter' && (at >= 0 || query.trim())) {
      e.preventDefault()
      const btn = all[at >= 0 ? at : 0]
      const row = rows.find((r) => r.key === btn.dataset.row)
      if (row) {
        clearRowTip()
        onPicked?.()
        row.onPick(e.metaKey || e.ctrlKey ? 'tab' : e.altKey ? 'split' : undefined)
      } else {
        btn.click() // (none marked, some words typed: the first found)
      }
    }
  }
  return (
    <>
      {(showBar || showOrder || showNew || showSearchTrigger || tools) && (
        <div className={'list-toolbar' + (showBar ? '' : ' is-compact')} ref={toolbarRef}>
          {showBar && (
            <ListSearch
              value={query}
              onChange={setQuery}
              focus={(search ?? 0) + searchFocusTick}
              onLeft={() => {
                setSearchExpanded(false)
                onSearchLeft?.()
              }}
              hint={hint ? keySearch(wbList) : undefined}
              onNav={navKey}
            />
          )}
          {/* (One group, to go under the search together where a narrow list wraps them: the phone's.) */}
          <div className="list-toolbar-end">
            {tools}
            {showSearchTrigger && (
              <button
                type="button"
                className="icon-btn list-search-btn"
                aria-label={t('convo.search')}
                title={hint ? `${t('convo.search')} (${keySearch(wbList)})` : t('convo.search')}
                onClick={() => {
                  setSearchExpanded(true)
                  setSearchFocusTick((n) => n + 1)
                }}
              >
                <Search size={15} strokeWidth={1.75} aria-hidden="true" />
              </button>
            )}
            {showOrder && <ListOrderMenu disabled={orderDisabled} />}
            {showNew && Math.max(rows.length, totalCount ?? 0) > 0 && (
              <button
                type="button"
                className="icon-btn list-broadcast-btn"
                aria-label={t('broadcast.entry')}
                title={t('broadcast.entry')}
                onClick={() => {
                  onPicked?.()
                  window.dispatchEvent(new Event(BROADCAST_AGENTS))
                }}
              >
                <Send size={14} strokeWidth={1.85} aria-hidden="true" />
              </button>
            )}
            {showNew && (
              <button
                type="button"
                className="icon-btn list-new-btn"
                aria-label={t('newAgent.title')}
                title={t('newAgent.title')}
                onClick={() => {
                  onPicked?.()
                  window.dispatchEvent(new Event(NEW_AGENT))
                }}
              >
                <Plus size={15} strokeWidth={2} aria-hidden="true" />
              </button>
            )}
          </div>
        </div>
      )}
      {beforeGroups}
      {showFilterBar && (
        <div
          ref={filterStripRef}
          className={'convo-host-filters' + filterFade}
          onFocus={(e) => {
            revealFocusedFilterChip(e.target)
          }}
        >
          {hasStatusFilters && (
            <div className="convo-filter-group" role="group" aria-label={t('agents.statusFilter.label')}>
              {statusFilters}
            </div>
          )}
          {hasStatusFilters && hasHostFilters && (
            <span className="convo-filter-sep" aria-hidden="true" />
          )}
          {hasHostFilters && (
            <div
              className="convo-filter-group"
              role="tablist"
              aria-label={t('convo.hostFilter.label')}
              onKeyDown={(e) => {
                if (e.altKey || e.metaKey || e.ctrlKey || e.shiftKey) return
                const isLeft = e.key === 'ArrowLeft'
                const isRight = e.key === 'ArrowRight'
                const isHome = e.key === 'Home'
                const isEnd = e.key === 'End'
                if (!isLeft && !isRight && !isHome && !isEnd) return
                const tabs = [...e.currentTarget.querySelectorAll<HTMLButtonElement>('[role="tab"]')]
                if (!tabs.length) return
                const curIdx = tabs.indexOf(document.activeElement as HTMLButtonElement)
                const selectedIdx = activeHostFilter === null ? 0 : Math.max(0, hostChips.findIndex((c) => c.id === activeHostFilter) + 1)
                const baseIdx = curIdx >= 0 ? curIdx : selectedIdx
                const nextIdx = isHome
                  ? 0
                  : isEnd
                    ? tabs.length - 1
                    : isRight
                      ? (baseIdx + 1) % tabs.length
                      : (baseIdx - 1 + tabs.length) % tabs.length
                e.preventDefault()
                e.stopPropagation()
                const nextFilter = nextIdx === 0 ? null : hostChips[nextIdx - 1]?.id ?? null
                setHostFilter(nextFilter)
                tabs[nextIdx]?.focus()
              }}
            >
              <button
                type="button"
                role="tab"
                tabIndex={activeHostFilter === null ? 0 : -1}
                aria-selected={activeHostFilter === null}
                className={'convo-host-chip' + (activeHostFilter === null ? ' is-on' : '')}
                onClick={() => setHostFilter(null)}
              >
                <span>{t('convo.hostFilter.all')}</span>
              </button>
              {hostChips.map((chip) => {
                const ariaKey = hostFilterAriaKey(chip)
                const active = activeHostFilter === chip.id
                return (
                  <button
                    key={chip.id}
                    type="button"
                    role="tab"
                    tabIndex={active ? 0 : -1}
                    aria-selected={active}
                    aria-label={ariaKey ? t(ariaKey, { host: chip.name }) : chip.name}
                    title={chip.name}
                    className={'convo-host-chip' + (active ? ' is-on' : '') + (chip.hasPending ? ' has-pending' : '')}
                    onClick={() => setHostFilter(active ? null : chip.id)}
                  >
                    {chip.hasPending && (
                      <span
                        className={'convo-host-dot ' + (chip.blockedCount > 0 ? 'is-blocked' : 'is-done')}
                        aria-hidden="true"
                      />
                    )}
                    <span className="convo-host-chip-name">{chip.name}</span>
                  </button>
                )
              })}
            </div>
          )}
        </div>
      )}
      {showHintBanner && sideBanner}
      {hiddenBlocked.length > 0 && (
        <div className="convo-outside-blocked" role="region" aria-label={t('convo.lineage.outsideBlocked', { n: hiddenBlocked.length })}>
          <div className="convo-outside-blocked-head">
            <span className="convo-list-gdot is-blocked" aria-hidden="true" />
            <span>{t('convo.lineage.outsideBlocked', { n: hiddenBlocked.length })}</span>
          </div>
          <div className="convo-outside-blocked-list">
            {hiddenBlocked.map((r) => (
              <button
                key={r.key}
                type="button"
                className="convo-outside-blocked-chip"
                title={[r.title, r.where, r.now].filter(Boolean).join('\n')}
                onClick={() => {
                  onPicked?.()
                  r.onPick()
                }}
              >
                {r.title}
              </button>
            ))}
          </div>
        </div>
      )}
      {query.trim() && !found.length && <p className="list-search-none">{t('convo.searchNone')}</p>}
      {!rows.length && !query.trim() && empty}
      <div className={'convo-list-groups' + (flat ? ' is-flat' : '')} ref={groupsEl}>
      {groups.map((g) => {
        const all: ConvoListRow[] = g.rows
          .map((p): ConvoListRow | undefined => {
            const live = rowsByKey.get(p.key)
            return live
              ? {
                  ...live,
                  nestDepth: p.nestDepth,
                  nestedParentKey: p.nestedParentKey,
                  viaParentTitle: p.viaParentTitle,
                  crossParentTitle: p.crossParentTitle,
                  childKeys: p.childKeys,
                }
              : undefined
          })
          .filter((r): r is ConvoListRow => !!r)
        if (!all.length) return null
        const label = g.labelKey ? t(g.labelKey) : (g.label ?? g.id)
        const isCollapsed = isGroupCollapsed(g, folded, unfoldedDefaults, !!query.trim())
        // The old ones are many and seldom wanted: a few of them are shown
        // and the rest wait behind a tap. The one being read stays shown
        // wherever in the group it is, so going to it never hides it, and
        // the group can still be shut around it.
        const sliced = sliceFoldedGroup(all, {
          tree: g.tree,
          labelKey: g.labelKey,
          collapsed: isCollapsed,
          opened: open.includes(g.id) || !!g.legacyIds?.some((lid) => open.includes(lid)),
          searching: !!query.trim(),
        })
        const { visible: of, long, shut, restTopCount: rest, folds } = sliced
        const collapsedDot = isCollapsed
          ? g.blockedCount
            ? 'blocked'
            : g.workingCount
              ? 'working'
              : g.doneCount
                ? 'done'
                : ''
          : ''
        const childMap = new Map<string, ConvoListRow[]>()
        for (const r of all) {
          if (r.nestDepth === 1 && r.nestedParentKey) {
            const list = childMap.get(r.nestedParentKey) ?? []
            list.push(r)
            childMap.set(r.nestedParentKey, list)
          }
        }
        const renderTaskChild = (r: ConvoListRow, x: RowTask) => (
          <SidebarTaskChild
            key={(x.kind === 'cmd' ? 'cmd:' : 'cli:') + x.id}
            rowKey={r.key}
            task={x}
            flat={flat}
            onPickTask={stablePickTask}
            onMouseEnter={stableRowMouseEnter}
            onMouseLeave={clearRowTip}
          />
        )
        const renderIdleFoldRow = (
          ownerKey: string,
          split: ReturnType<typeof splitIdleChildEntries>,
          canCollapse: boolean,
        ) => {
          const foldRowKey = idleFoldKey(ownerKey)
          const label = canCollapse
            ? formatIdleFoldLabel(
                split.collapsibleCmdCount,
                split.collapsibleAgentCount,
                true,
                t,
                split.collapsibleTaskAgentCount,
                split.collapsibleFailedCount,
              )
            : formatIdleFoldLabel(
                split.foldedCmdCount,
                split.foldedAgentCount,
                false,
                t,
                split.foldedTaskAgentCount,
                split.foldedFailedCount,
              )
          return (
            <div key={foldRowKey} data-flip={'f:' + ownerKey} className="convo-list-item is-nested is-child is-single is-idle-fold">
              <button
                type="button"
                className={'convo-list-row is-nested is-child is-idle-fold' + (canCollapse ? ' is-open' : '') + (hi === foldRowKey ? ' is-hi' : '')}
                data-row={foldRowKey}
                aria-expanded={canCollapse}
                aria-label={label.ariaLabel}
                title={label.ariaLabel}
                onClick={() => {
                  clearRowTip()
                  toggleIdleExpanded(ownerKey)
                }}
                onKeyDown={rowNav}
              >
                {canCollapse ? (
                  // The collapse row sits below the items it folds away, so it points up.
                  <ChevronUp size={14} className="convo-idle-fold-chev" aria-hidden="true" />
                ) : (
                  <ChevronRight size={14} className="convo-idle-fold-chev" aria-hidden="true" />
                )}
                <span className="convo-idle-fold-label">
                  <span className="convo-idle-fold-main">{label.main}</span>
                  {label.failed && <span className="convo-idle-fold-failed">{label.failed}</span>}
                </span>
              </button>
            </div>
          )
        }
        const renderRow = (r: ConvoListRow, sub?: SidebarRowSub, bgCmdFold?: SidebarRowBgCmdFold) => {
          const isChild = r.nestDepth === 1
          const { bgTasks: otherTasks } = splitRowTasks(r.tasks)
          const hasMenu = !!(menus && r.menu)
          // (Words typed to it and not sent, it not in front: "Draft" where its time was, a pencil
          // before — as a chat app marks one; no more weight than its time had. Doc UI item 20, 11-26.)
          const drafted = !r.current && hasAgentDraft(r.key)
          const rawNestedTaskList = isChild ? visibleChildTasks(r, query, false, matchQuery) : []
          const nestedBgCmds = isChild && foldBgCmds && !query.trim() ? rawNestedTaskList.filter((x) => x.kind === 'cmd') : []
          const nestedBgFolded = nestedBgCmds.length > 0 && !pickerBgExpanded.includes(r.key)
          const effectiveBgCmdFold =
            bgCmdFold ??
            (nestedBgCmds.length > 0
              ? {
                  count: nestedBgCmds.length,
                  expanded: !nestedBgFolded,
                  live: nestedBgCmds.some((x) => bgTaskState(x) === 'live'),
                }
              : undefined)
          const item = (
            <SidebarRow
              key={r.key}
              row={r}
              flat={flat}
              groupId={g.id}
              groupKind={g.kind}
              isTree={!!g.tree}
              hasMenu={hasMenu}
              isMenuOpen={rowMenu?.key === r.key}
              isHighlighted={hi === r.key}
              drafted={drafted}
              lang={lang}
              sub={sub}
              bgCmdFold={effectiveBgCmdFold}
              onPickRow={stablePickRow}
              onRowNav={rowNav}
              onMenuKey={stableMenuKey}
              onContextMenu={stableContextMenu}
              onToggleMenu={stableToggleMenu}
              onMouseEnter={stableRowMouseEnter}
              onMouseLeave={clearRowTip}
              onToggleParent={toggleParentFolded}
              onToggleBgCmds={foldBgCmds ? togglePickerBgExpanded : undefined}
            />
          )
          const nestedTaskList = nestedBgFolded ? rawNestedTaskList.filter((x) => x.kind !== 'cmd') : rawNestedTaskList
          const nestedEntries = nestedTaskList.length > 0 ? mergeAndSortChildren([], nestedTaskList) : []
          const isNestedIdleOpen = nestedEntries.length > 0 && idleExpanded.includes(r.key)
          const nestedIdleSplit =
            nestedEntries.length > 0 && !query.trim()
              ? splitIdleChildEntries(nestedEntries, isNestedIdleOpen, { openTaskIds })
              : null
          const visibleNestedTasks = (nestedIdleSplit ? nestedIdleSplit.visible : nestedEntries).map(
            (e) => (e as Extract<ChildRowEntry, { kind: 'task' }>).task,
          )
          const foldedNestedCount = nestedIdleSplit ? nestedIdleSplit.foldedCount : 0
          const canCollapseNested =
            !!nestedIdleSplit && isNestedIdleOpen && nestedIdleSplit.foldableCount > IDLE_CHILDREN_KEEP
          const nestedTasks =
            visibleNestedTasks.length > 0 || foldedNestedCount > 0 || canCollapseNested ? (
              <div className="convo-list-children is-nested-cli">
                {visibleNestedTasks.map((x) => renderTaskChild(r, x))}
                {(foldedNestedCount > 0 || canCollapseNested) &&
                  renderIdleFoldRow(r.key, nestedIdleSplit!, canCollapseNested)}
              </div>
            ) : null
          return otherTasks.length > 0 || nestedTasks ? (
            <Fragment key={r.key}>
              {item}
              {nestedTasks}
              {otherTasks.length > 0 && bgTasks(r, otherTasks, isChild)}
            </Fragment>
          ) : (
            item
          )
        }
        // What it set going in the background, under its row (UI item 8, 11-25, as Orca hangs
        // an agent's children): shut, a strip of their marks and how many; opened out, one
        // line each — its mark, what it is, how long it has run —, a tap opening it in the
        // agent's conversation. Gone with the last of them.
        const bgTasks = (r: ConvoListRow, tasks: RowTask[], isChild: boolean) => {
          const opened = tasksOpen.includes(r.key)
          const agents = tasks.filter((x) => x.kind === 'agent').length
          const cmds = tasks.length - agents
          const words = [
            agents ? t(agents === 1 ? 'convo.bgTasks.agents1' : 'convo.bgTasks.agents', { n: agents }) : '',
            cmds ? t(cmds === 1 ? 'convo.bgTasks.cmds1' : 'convo.bgTasks.cmds', { n: cmds }) : '',
          ].filter(Boolean).join(t('convo.bgTasks.and'))
          const all = tasksAll.includes(r.key)
          const shown = all ? tasks : tasks.slice(0, TASKS_SHOWN)
          return (
            <div className={'convo-bgtasks' + (isChild ? ' is-child' : '')} data-flip={'t:' + r.key}>
              <button
                type="button"
                className={'convo-bgsum' + (opened ? ' is-open' : '')}
                aria-expanded={opened}
                aria-label={t('convo.bgTasks.toggle', { name: r.title, what: words })}
                onClick={() => toggleTasks(r.key)}
              >
                <span className="convo-bgsum-dots" aria-hidden="true">
                  {tasks.slice(0, 3).map((x, i) => {
                    const st = bgTaskState(x)
                    return <span key={i} className={'convo-bgdot' + (st === 'live' ? ' is-live' : st === 'failed' ? ' is-failed' : '')} />
                  })}
                </span>
                <span className="convo-bgsum-t">{t('convo.bgTasks.sum', { what: words })}</span>
                <ChevronRight size={12} className="convo-bgsum-chev" aria-hidden="true" />
              </button>
              {opened && (
                <div className="convo-bgrows">
                  {shown.map((x) => (
                    <SidebarBgTaskItem
                      key={x.kind + x.id}
                      rowKey={r.key}
                      rowProgram={r.program}
                      task={x}
                      onPickTask={stablePickTask}
                      onMouseEnter={stableRowMouseEnter}
                      onMouseLeave={clearRowTip}
                    />
                  ))}
                  {!all && tasks.length > TASKS_SHOWN && (
                    <button type="button" className="convo-bgrow is-more" onClick={() => setTasksAll((a) => [...a, r.key])}>
                      <span className="convo-bgrow-n">{t('convo.bgTasks.more', { n: tasks.length - TASKS_SHOWN })}</span>
                    </button>
                  )}
                </div>
              )}
            </div>
          )
        }
        const renderEntries = (list: ConvoListRow[]) => {
          const items: ReactNode[] = []
          for (let i = 0; i < list.length; i++) {
            const r = list[i]
            if (r.nestDepth === 1) {
              // Orphaned child in a collapsed-group blocked slice: render directly.
              items.push(renderRow(r))
              continue
            }
            const kidsInList: ConvoListRow[] = []
            while (i + 1 < list.length && list[i + 1].nestDepth === 1 && list[i + 1].nestedParentKey === r.key) {
              kidsInList.push(list[i + 1])
              i++
            }
            const isParentCollapsed = !query.trim() && parentFolded.includes(r.key)
            const isIdleOpen = idleExpanded.includes(r.key)
            const allExpandedVisibleTasks = visibleChildTasks(r, query, false, matchQuery)
            const foldedCmdCandidates = foldBgCmds && !query.trim() ? allExpandedVisibleTasks.filter((x) => x.kind === 'cmd') : []
            const bgCmdsFolded = foldedCmdCandidates.length > 0 && !pickerBgExpanded.includes(r.key)
            const bgCmdsExplicitlyExpanded = foldedCmdCandidates.length > 0 && !bgCmdsFolded
            const expandedVisibleTasks = foldedCmdCandidates.length > 0
              ? allExpandedVisibleTasks.filter((x) => x.kind !== 'cmd')
              : allExpandedVisibleTasks
            const rowBgCmdFold: SidebarRowBgCmdFold | undefined =
              foldedCmdCandidates.length > 0
                ? {
                    count: foldedCmdCandidates.length,
                    expanded: !bgCmdsFolded,
                    live: foldedCmdCandidates.some((x) => bgTaskState(x) === 'live'),
                  }
                : undefined
            const subCounts = parentChildCounts(
              r,
              kidsInList,
              query.trim()
                ? {
                    tasks: matchQuery(query, r.title, r.where, r.program, r.projectKey, r.sessionGroup)
                      ? r.tasks
                      : expandedVisibleTasks,
                  }
                : foldedCmdCandidates.length > 0
                  ? { tasks: (r.tasks ?? []).filter((x) => x.kind !== 'cmd') }
                  : undefined,
            )
            const rawVisibleTasks = isParentCollapsed ? [] : expandedVisibleTasks
            const rawVisibleKids = isParentCollapsed
              ? kidsInList.filter(showWhenParentCollapsed)
              : kidsInList
            const hiddenKids = isParentCollapsed
              ? (childMap.get(r.key) ?? kidsInList).filter((k) => !showWhenParentCollapsed(k))
              : []
            const mergedChildren = mergeAndSortChildren(rawVisibleKids, rawVisibleTasks)
            const idleSplit =
              !isParentCollapsed && !query.trim()
                ? splitIdleChildEntries(mergedChildren, isIdleOpen, { openTaskIds })
                : null
            const baseVisibleChildren = idleSplit ? idleSplit.visible : mergedChildren
            const visibleChildren = bgCmdsExplicitlyExpanded
              ? [...baseVisibleChildren, ...mergeAndSortChildren([], foldedCmdCandidates)]
              : baseVisibleChildren
            const foldedIdleCount = idleSplit ? idleSplit.foldedCount : 0
            const canCollapseIdle = !!idleSplit && isIdleOpen && idleSplit.foldableCount > IDLE_CHILDREN_KEEP
            const collapsedPill = isParentCollapsed
              ? collapsedParentCounts(r, hiddenKids, expandedVisibleTasks)
              : null
            const pillCounts = collapsedPill ? collapsedPill.counts : subCounts
            const subDot = collapsedPill ? collapsedPill.dot : ''
            items.push(
              <Fragment key={r.key}>
                {renderRow(
                  r,
                  subCounts.hasToggle
                    ? { counts: pillCounts, count: pillCounts.count, collapsed: isParentCollapsed, dot: subDot }
                    : undefined,
                  rowBgCmdFold,
                )}
                {(visibleChildren.length > 0 || foldedIdleCount > 0 || canCollapseIdle) && (
                  <div className="convo-list-children">
                    {visibleChildren.map((entry) => (entry.kind === 'task' ? renderTaskChild(r, entry.task) : renderRow(entry.row)))}
                    {(foldedIdleCount > 0 || canCollapseIdle) && renderIdleFoldRow(r.key, idleSplit!, canCollapseIdle)}
                  </div>
                )}
              </Fragment>,
            )
          }
          return items
        }
        return (
          <div key={g.id} data-group={g.id} className={'convo-list-group' + (g.tree ? ' is-tree' : '')} role="group" aria-label={label}>
            {g.tree ? (
              <button
                type="button"
                className={'convo-list-head is-tree' + (isCollapsed ? ' is-collapsed' : '')}
                data-flip={'g:' + g.id}
                data-flip-fade=""
                aria-expanded={!isCollapsed}
                title={g.sub}
                onClick={() => toggleFolded(g.id, g.legacyIds)}
              >
                {g.kind === 'project' ? (
                  isCollapsed ? <Folder size={15} className="convo-list-gic" aria-hidden="true" /> : <FolderOpen size={15} className="convo-list-gic" aria-hidden="true" />
                ) : (
                  <SquareTerminal size={14} className="convo-list-gic" aria-hidden="true" />
                )}
                {(() => {
                  const stripped = g.kind === 'session' ? stripTrailingMuxSuffix(label, g.mux) : { stripped: label, matched: false }
                  return stripped.matched && g.mux ? (
                    <>
                      <span className="convo-list-gname mux-name">{stripped.stripped}</span>
                      <span className="sr-only">, </span>
                      <MuxBadge kind={g.mux} size={12} className="convo-list-gmux" />
                    </>
                  ) : (
                    <span className="convo-list-gname mux-name">{label}</span>
                  )
                })()}
                <span className="convo-list-gcount">{g.headerCount}</span>
                <span className="convo-list-gend">
                  {collapsedDot && <span className={'convo-list-gdot is-' + collapsedDot} aria-hidden="true" />}
                  {isCollapsed ? <ChevronRight size={14} className="convo-list-chev" aria-hidden="true" /> : <ChevronDown size={14} className="convo-list-chev" aria-hidden="true" />}
                </span>
              </button>
            ) : g.collapsible ? (
              <button
                type="button"
                className={'convo-list-head is-section' + (isCollapsed ? ' is-collapsed' : '')}
                data-flip={'g:' + g.id}
                data-flip-fade=""
                aria-expanded={!isCollapsed}
                onClick={() => toggleFolded(g.id, g.legacyIds)}
              >
                <span className="convo-list-slabel">{label}</span>
                <span className="convo-list-gcount">{g.headerCount}</span>
                <span className="convo-list-gend">
                  {collapsedDot && <span className={'convo-list-gdot is-' + collapsedDot} aria-hidden="true" />}
                  {isCollapsed ? <ChevronRight size={13} className="convo-list-chev" aria-hidden="true" /> : <ChevronDown size={13} className="convo-list-chev" aria-hidden="true" />}
                </span>
              </button>
            ) : (
              <div className="convo-list-head" data-flip={'g:' + g.id} data-flip-fade="">
                {label}
                <span>{g.headerCount}</span>
              </div>
            )}
            {g.tree ? (of.length > 0 && <div className="convo-list-tree">{renderEntries(of)}</div>) : renderEntries(of)}
            {(folds || (!isCollapsed && long && !shut)) && (
              <button
                type="button"
                className="convo-list-more"
                data-flip={'m:' + g.id}
                aria-expanded={!folds}
                onClick={() => setOpen((o) => (folds ? [...o, g.id] : o.filter((n) => n !== g.id)))}
              >
                {folds ? t('convo.group.more', { n: rest }) : t('convo.group.less')}
              </button>
            )}
          </div>
        )
      })}
      </div>
      {rowMenu && menuRow && (
        <MenuLayer label={t('convo.rowMenu', { name: menuRow.title })} anchor={rowMenu.anchor} at={rowMenu.at} sheet={rowMenu.sheet} trigger={menuTrigger} items={menuItems(menuRow)} onClose={closeMenu} />
      )}
      {!rowMenu && rowTip && <SidebarRowTip rowTip={rowTip} rows={rows} />}
    </>
  )
})

// (A dialog open over the page.)
const modalNow = () => firstShown('[role="dialog"][aria-modal="true"]')

// A list of agents longer than this has a search box over it.
export const SEARCH_FROM = 5

// The box an agents' list is searched with (see matchQuery). Escape in it
// empties it first.
// (⌘K on a Mac; elsewhere "/", as the browsers there keep Ctrl+K for their
// own search: as the key is said. On a Mac's workbench ⌘K is the command
// palette's: "/" there too — its box said ⌘K, which opened the palette, 11-23.)
// (What is said for it: ⌘P, Ctrl+P — "/" and, off the workbench, ⌘K still do it, as before.)
const keySearch = (_wb?: boolean) => (mac ? '⌘P' : 'Ctrl+P')
const KEY_SIDE = mac ? '⌘B' : 'Ctrl+B'

// The keys of this page, as this computer has them (plans/4a-shortcuts.md);
// side: the list of agents beside it, with its own.
function PageKeysHelp({ onClose, side }: { onClose: () => void; side: boolean }) {
  const wb = useWorkbench()
  // (Each key in a box of its own; two that do the same, or go each way, apart: not a chord.)
  // In groups by where they act, each a heading over its rows.
  type Row = [string[], I18nKey]
  const groups: [I18nKey, Row[]][] = [
    ...(side
      ? ([
          [
            'pageKeys.gAgents',
            [
              [mac ? ['⌥↑', '⌥↓'] : ['Alt+↑', 'Alt+↓'], 'pageKeys.switch'],
              [[keySearch(wb)], 'pageKeys.search'],
              [[KEY_SIDE], 'pageKeys.side'],
              [[NEW_AGENT_KEY], 'pageKeys.newAgent'],
              [[TAB_PREV_KEY, TAB_NEXT_KEY], 'pageKeys.tabStep'],
              [[SPLIT_TOGGLE_KEY], 'pageKeys.splitToggle'],
              ...(wb
                ? ([
                    [[RAIL_KEYS], 'pageKeys.rail'],
                    [[TERM_VIEW_KEY], 'pageKeys.termView'],
                    [[PALETTE_KEY], 'settings.general.scPalette'],
                    [[PALETTE_CMD_KEY], 'pageKeys.paletteCmd'],
                    [[SUBS_OPEN_KEY], 'pageKeys.subs'],
                  ] as Row[])
                : []),
            ],
          ],
        ] as [I18nKey, Row[]][])
      : []),
    [
      'pageKeys.gConvo',
      [
        [[FIND_IN_CONVO_KEY], 'pageKeys.findConvo'],
        [[FILES_PANEL_KEY], 'pageKeys.filesPanel'],
        [[CHANGES_PANEL_KEY], 'pageKeys.changesPanel'],
        [[MODEL_PICK_KEY], 'pageKeys.modelPick'],
        [['[', ']'], 'pageKeys.jump'],
        ...(mac ? ([[['Ctrl+O'], 'pageKeys.fold']] as Row[]) : []),
        [['?'], 'pageKeys.help'],
      ],
    ],
    [
      'pageKeys.gInput',
      [
        [mac ? ['Return', '⌘Return'] : ['Enter', 'Ctrl+Enter'], 'pageKeys.send'],
        [['Shift+' + (mac ? 'Return' : 'Enter')], 'pageKeys.newline'],
        [mac ? ['⌘Return', 'Shift+⌘Return'] : ['Ctrl+Enter', 'Ctrl+Shift+Enter'], 'pageKeys.sendNow'],
        [['↑', '↓'], 'pageKeys.history'],
        [['Tab'], 'pageKeys.suggestion'],
        [['Esc'], 'pageKeys.stop'],
      ],
    ],
    ['pageKeys.gCard', [[['1–9', 'Esc'], 'pageKeys.card']]],
    [
      'pageKeys.gTerminal',
      [
        [[mac ? '⌘C' : 'Ctrl+Shift+C'], 'pageKeys.termCopy'],
        [[mac ? '⌘V' : 'Ctrl+Shift+V'], 'pageKeys.termPaste'],
        [[mac ? '⇧⌘Return' : 'Ctrl+Shift+Enter'], 'pageKeys.termComposer'],
      ],
    ],
  ]
  return (
    <Dialog title={t('pageKeys.title')} onClose={onClose} hideTitle className="dlg page-keys-dialog">
      <DialogHead icon={<Keyboard size={16} />} title={t('pageKeys.title')} onClose={onClose} />
      <div className="dlg-body">
        {groups.map(([g, rows]) => (
          <section key={g} className="page-keys-group">
            <h3 className="page-keys-head">{t(g)}</h3>
            <dl className="page-keys">
              {rows.map(([k, what]) => (
                <div key={what} className="page-keys-row">
                  <dt>{t(what)}</dt>
                  <dd>
                    {k.map((x, i) => (
                      <Fragment key={x}>
                        {i > 0 && <span className="page-keys-or">/</span>}
                        <kbd>{x}</kbd>
                      </Fragment>
                    ))}
                  </dd>
                </div>
              ))}
            </dl>
          </section>
        ))}
        <p className="page-keys-note">{t(mac ? 'pageKeys.noteMac' : 'pageKeys.note')}</p>
      </div>
    </Dialog>
  )
}

// What the session card shows of the conversation as the page has it: the
// files its answers changed (by the log, of what is loaded: each with the
// latest answer that changed it, whose changes panel opens on it), what runs,
// its tasks, its context (its window only where known: past the window, not
// that one), its model, effort and mode as they are now (a switch's, before
// the log says it).
function cardData(
  convo: Convo,
  list: Item[],
  mode?: ModeSwitch,
  effort?: EffortSwitch,
  cmds?: RowCmds,
  running?: ConvoRunning[],
  bgTasks?: { live: RowTask[]; ended: RowTask[]; overflowCount?: number; openTaskIds?: ReadonlySet<string> },
  hostId?: number,
): CardData {
  const [sid, ofPane] = (convo.of ?? '').split(' ')
  const pane = ofPane || convo.bind?.pane || '' // (a tmux session's conversation: its own pane, not the focused one)
  const files = new Map<string, { path: string; add: number; del: number; key: string }>()
  let add = 0
  let del = 0
  for (const it of list) {
    if (it.kind !== 'answer' || !it.edits) continue
    for (const f of it.edits.files) {
      const was = files.get(f.path)
      files.set(f.path, { path: f.path, add: (was?.add ?? 0) + f.add, del: (was?.del ?? 0) + f.del, key: it.key })
      add += f.add
      del += f.del
    }
  }
  const meta = convo.meta ?? ({} as ConvoMeta)
  const used = meta.context ?? 0
  const eff = effort?.now || meta.effort
  const isCodexCard = !!(mode?.codex || convo.bind?.agent === 'codex')
  const cardCollab = isCodexCard ? mode?.now || meta.collab || 'default' : undefined
  const md = isCodexCard ? (cardCollab === 'plan' || meta.mode || isCodexAutoReview(meta, true) ? 'codex' : '') : mode?.now || meta.mode
  const cardMode = !md
    ? undefined
    : isCodexCard
      ? formatCodexModeLabel({
          meta,
          isCodex: true,
          collabNow: cardCollab,
          modeName,
          wrapAutoReview: (base) => t('convo.mode.autoReviewWrap', { mode: base }),
          autoReviewOnly: t('convo.mode.autoReviewOnly'),
        })
      : modeName(md)
  return {
    sid,
    pane,
    hostId,
    pid: convo.bind?.pid,
    start: convo.bind?.start,
    gen: convo.gen,
    sessionId: convo.bind?.session,
    agent: convo.bind?.agent,
    sessionName: convo.bind?.agent === 'claude' || convo.bind?.agent === 'agy' ? convo.bind?.session_name : undefined,
    edits: files.size ? { files: [...files.values()].reverse(), add, del } : null,
    running: running ?? convo.running ?? [],
    cmds,
    bgTasks,
    tasks: convo.tasks?.length ? convo.tasks : null,
    ctx: used ? { used, window: meta.window && used <= meta.window ? meta.window : undefined } : null,
    model: meta.model ? modelName(meta.model) : undefined,
    effort: eff ? effortName(eff) : undefined,
    mode: cardMode,
  }
}

export function ListSearch({ value, onChange, focus, onLeft, hint, onNav }: { value: string; onChange: (v: string) => void; focus?: number; onLeft?: () => void; hint?: string; onNav?: (e: React.KeyboardEvent<HTMLInputElement>) => void }) {
  const ref = useRef<HTMLInputElement>(null)
  const [inside, setInside] = useState(false)
  // (The pointer pressed down in the list it heads, until it is let go:
  // what took the focus from it, see onBlur.)
  const down = useRef<number | null>(null)
  const leaving = useRef(0) // (which leaving a wait is for: the latest only)
  useEffect(() => {
    const list = ref.current?.closest('.convo-side, .convo-picker, .agents-chat-pick') // (the agents' page with none shown: its list is the switcher)
    if (!list) return
    const on = (e: Event) => (down.current = (e as PointerEvent).pointerId)
    const off = (e: Event) => {
      if (down.current === (e as PointerEvent).pointerId) down.current = null
    }
    list.addEventListener('pointerdown', on, true)
    window.addEventListener('pointerup', off, true)
    window.addEventListener('pointercancel', off, true)
    return () => {
      list.removeEventListener('pointerdown', on, true)
      window.removeEventListener('pointerup', off, true)
      window.removeEventListener('pointercancel', off, true)
    }
  }, [])
  useEffect(() => {
    if (focus) {
      ref.current?.focus()
      ref.current?.select()
    }
  }, [focus])
  return (
    <div className="list-search" role="search">
      <span className="list-search-icon" aria-hidden="true">
        <ListFilter size={15} />
      </span>
      <input
        ref={ref}
        onFocus={() => {
          setInside(true)
          leaving.current++ // (a wait for an earlier leaving, called off)
        }}
        onBlur={() => {
          setInside(false)
          // (Left empty: let go once the press in the list that took the
          // focus is over — its click on a row under it landed — before
          // the list moves up: that pointer's own release or cancel, or 5 s.)
          if (!value && onLeft) {
            const n = ++leaving.current
            const leave = () => n === leaving.current && document.activeElement !== ref.current && !ref.current?.value && onLeft()
            const id = down.current
            if (id === null) return void setTimeout(leave, 0)
            let done = false
            const end = (e?: PointerEvent) => {
              if (done || (e && e.pointerId !== id)) return
              done = true
              window.removeEventListener('pointerup', end, true)
              window.removeEventListener('pointercancel', end, true)
              setTimeout(leave, 0)
            }
            window.addEventListener('pointerup', end, true)
            window.addEventListener('pointercancel', end, true)
            setTimeout(() => end(), 5000)
          }
        }}
        type="text"
        enterKeyHint="search"
        value={value}
        placeholder={t('convo.search')}
        aria-label={t('convo.search')}
        autoCapitalize="none"
        autoCorrect="off"
        spellCheck={false}
        onChange={(e) => onChange(e.target.value)}
        onKeyDown={(e) => {
          onNav?.(e)
          if (e.defaultPrevented || e.key !== 'Escape' || !value) return
          e.preventDefault()
          e.stopPropagation()
          e.nativeEvent.stopImmediatePropagation()
          onChange('')
        }}
      />
      {hint && !value && !inside && <span className="list-search-hint" aria-hidden="true">{hint}</span>}
      {value && (
        <button type="button" className="icon-btn list-search-clear" onClick={() => (onChange(''), ref.current?.focus())} aria-label={t('convo.searchClear')} title={t('convo.searchClear')}>
          <X size={14} />
        </button>
      )}
    </div>
  )
}

// The list over the conversation: under the bar on a wide screen, from the
// bottom on a phone. Its rows stay where they were when it opened: statuses
// changing meanwhile do not move them under the finger (what they say is
// current; one gone goes, one new comes in).
type PickerOpenState = OpenPickerDetail & { search: boolean }

export type PickerRect = { left: number; top: number; right: number; bottom: number; width: number; height: number }

export type PickerPlacementInput = {
  hostRect: PickerRect
  boundsRect: PickerRect
  paneRect?: PickerRect | null
  paneBodyRect?: PickerRect | null
  anchorRect?: PickerRect | null
  vAnchorRect?: PickerRect | null
  pickerWidth: number
  preferredMaxHeight: number
  pad?: number
  gap?: number
}

export type PickerPlacement = { left: number; top: number; maxHeight: number }

export function computePickerPlacement({
  hostRect,
  boundsRect,
  paneRect,
  paneBodyRect,
  anchorRect,
  vAnchorRect,
  pickerWidth,
  preferredMaxHeight,
  pad = 12,
  gap = 6,
}: PickerPlacementInput): PickerPlacement {
  const effW = Math.min(pickerWidth, Math.max(200, boundsRect.width - pad * 2))
  const minGlobalLeft = boundsRect.left + pad
  const maxGlobalLeft = Math.max(minGlobalLeft, boundsRect.right - effW - pad)

  let rawLeft: number
  if (paneRect && paneRect.width > 0) {
    const paneFits = paneRect.width >= effW + pad * 2
    const isRightPane = paneRect.left - boundsRect.left > boundsRect.right - paneRect.right + 4
    if (anchorRect && paneFits) {
      const minPaneLeft = paneRect.left + pad
      const maxPaneLeft = paneRect.right - effW - pad
      rawLeft = Math.min(Math.max(anchorRect.left, minPaneLeft), maxPaneLeft)
    } else if (!paneFits && isRightPane) {
      rawLeft = paneRect.right - effW - pad
    } else {
      rawLeft = paneRect.left + pad
    }
  } else if (anchorRect) {
    rawLeft = anchorRect.left
  } else {
    rawLeft = boundsRect.left + pad
  }

  const absLeft = Math.min(Math.max(rawLeft, minGlobalLeft), maxGlobalLeft)
  const left = Math.round(absLeft - hostRect.left)

  const vRef = vAnchorRect ?? anchorRect ?? paneRect ?? null
  const belowTop = vRef ? vRef.bottom + gap : boundsRect.top + 44
  const availBelow = boundsRect.bottom - belowTop - 8
  const availAbove = vRef ? vRef.top - boundsRect.top - gap - 8 : 0

  let absTop: number
  let maxHeight: number
  if (availBelow >= 220 || availBelow >= availAbove) {
    absTop = Math.max(boundsRect.top + 8, belowTop)
    const paneBottom = paneBodyRect?.bottom ?? (paneRect && paneRect.bottom > absTop ? paneRect.bottom : undefined)
    const paneAvailBelow =
      paneBottom !== undefined && paneBottom < boundsRect.bottom - 16 ? Math.floor(paneBottom - absTop - 8) : null
    const effectiveAvailBelow =
      paneAvailBelow !== null && paneAvailBelow >= 220 ? paneAvailBelow : Math.floor(boundsRect.bottom - absTop - 8)
    maxHeight = Math.max(160, Math.min(preferredMaxHeight, effectiveAvailBelow))
  } else {
    maxHeight = Math.max(160, Math.min(preferredMaxHeight, Math.floor(availAbove)))
    absTop = Math.max(boundsRect.top + 8, (vRef?.top ?? boundsRect.bottom) - gap - maxHeight)
  }

  const top = Math.round(absTop - hostRect.top)
  return { left, top, maxHeight }
}

function findAgentGroupAttr(root: ParentNode, attr: string, groupId: string): HTMLElement | null {
  for (const el of root.querySelectorAll<HTMLElement>(`[${attr}]`)) {
    if (el.getAttribute(attr) === groupId) return el
  }
  return null
}

function findAgentGroupBar(root: ParentNode, groupId: string): HTMLElement | null {
  return findAgentGroupAttr(root, 'data-agent-group', groupId)
}

function findAgentGroupBody(root: ParentNode, groupId: string): HTMLElement | null {
  return findAgentGroupAttr(root, 'data-agent-group-body', groupId)
}

function Picker({
  rows,
  onClose,
  searchFirst,
  trigger,
  portalHost,
  showHintBanner = true,
  openTaskIds,
}: {
  rows: ConvoListRow[]
  onClose: () => void
  searchFirst?: boolean
  trigger?: OpenPickerDetail | null
  portalHost?: HTMLElement | null
  showHintBanner?: boolean
  openTaskIds?: ReadonlySet<string>
}) {
  const isMobileWb = !useWorkbench()
  const [first] = useState(() => new Map(rows.map((r) => [r.key, asHeld(r)])))
  const [pickerQuery, setPickerQuery] = useState('')
  const recentRows = useMemo(
    () => (isMobileWb ? selectRecentPickerRows(rows, recentConvoVisitedAt, 4) : []),
    [isMobileWb, rows],
  )
  const box = useRef<HTMLDivElement>(null)
  const [placement, setPlacement] = useState<PickerPlacement | null>(null)

  useLayoutEffect(() => {
    const update = () => {
      if (typeof window === 'undefined' || window.innerWidth <= 640) {
        setPlacement(null)
        return
      }
      const el = box.current
      const host = portalHost ?? ((el?.offsetParent as HTMLElement | null) ?? null)
      if (!el || !host) {
        setPlacement(null)
        return
      }
      const hostRect = host.getBoundingClientRect()
      if (hostRect.width <= 0 || hostRect.height <= 0) return
      const boundsEl = host.querySelector<HTMLElement>('.agent-groups') ?? host.querySelector<HTMLElement>('.wb-agent-main') ?? host
      const boundsRect = boundsEl.getBoundingClientRect()
      const anchorEl = trigger?.anchorEl && trigger.anchorEl.isConnected && trigger.anchorEl.getClientRects().length > 0 ? trigger.anchorEl : null
      const anchorBar = anchorEl?.closest<HTMLElement>('.agent-group-bar') ?? null
      const paneEl =
        anchorBar ??
        anchorEl?.closest<HTMLElement>('.agent-pane-view') ??
        (trigger?.groupId ? findAgentGroupBar(host, trigger.groupId) : null) ??
        host.querySelector<HTMLElement>('.agent-group-bar.is-focused') ??
        host.querySelector<HTMLElement>('.agent-group-bar')
      const paneRect = paneEl && paneEl.getClientRects().length > 0 ? paneEl.getBoundingClientRect() : null
      const targetGroupId = paneEl?.getAttribute('data-agent-group') ?? trigger?.groupId ?? null
      const paneBodyEl =
        (targetGroupId ? findAgentGroupBody(host, targetGroupId) : null) ??
        anchorEl?.closest<HTMLElement>('.agent-pane-view') ??
        null
      const paneBodyRect = paneBodyEl && paneBodyEl.getClientRects().length > 0 ? paneBodyEl.getBoundingClientRect() : null
      const anchorRect = anchorEl ? anchorEl.getBoundingClientRect() : null
      const vAnchorRect = anchorBar ? anchorBar.getBoundingClientRect() : anchorRect ?? paneRect
      const measuredW = el.offsetWidth || el.getBoundingClientRect().width || (isTouchOnly ? 360 : 420)
      const preferredMaxH = Math.min(600, Math.max(200, Math.floor(hostRect.height * 0.72)))
      const next = computePickerPlacement({
        hostRect,
        boundsRect,
        paneRect,
        paneBodyRect,
        anchorRect,
        vAnchorRect,
        pickerWidth: measuredW,
        preferredMaxHeight: preferredMaxH,
      })
      setPlacement((prev) => (prev && prev.left === next.left && prev.top === next.top && prev.maxHeight === next.maxHeight ? prev : next))
    }
    update()
    window.addEventListener('resize', update)
    const ro = typeof ResizeObserver !== 'undefined' ? new ResizeObserver(update) : null
    const observeRoot = portalHost ?? ((box.current?.offsetParent as HTMLElement | null) ?? null)
    if (ro && observeRoot) {
      ro.observe(observeRoot)
      const groupsEl = observeRoot.querySelector<HTMLElement>('.agent-groups')
      if (groupsEl) ro.observe(groupsEl)
      const mainEl = observeRoot.querySelector<HTMLElement>('.wb-agent-main')
      if (mainEl) ro.observe(mainEl)
      for (const bar of observeRoot.querySelectorAll<HTMLElement>('[data-agent-group]')) {
        ro.observe(bar)
      }
      for (const body of observeRoot.querySelectorAll<HTMLElement>('[data-agent-group-body]')) {
        ro.observe(body)
      }
      if (trigger?.anchorEl && trigger.anchorEl.isConnected) {
        ro.observe(trigger.anchorEl)
      }
    }
    return () => {
      window.removeEventListener('resize', update)
      ro?.disconnect()
    }
  }, [portalHost, trigger?.groupId, trigger?.anchorEl])

  // (Once, when it opens: focus moved on in it stays where it was moved.)
  useEffect(() => {
    const prev = document.activeElement as HTMLElement | null
    // (Opened by its key, or with a keyboard to hand: its search box first, which heads it.)
    if (searchFirst || !isTouchOnly) box.current?.querySelector<HTMLInputElement>('.list-search input')?.focus()
    else (box.current?.querySelector<HTMLElement>('[aria-current="true"]') ?? box.current?.querySelector<HTMLElement>('button'))?.focus()
    const onKey = (e: KeyboardEvent) => {
      // (Another dialog over it — the palette, settings —: its keys are that one's, Escape and Tab too. Review of 11-23.)
      if ([...document.querySelectorAll('[aria-modal="true"]')].some((d) => d !== box.current && isShown(d))) return
      // (A menu of its own opened from it — the order's, put on the page —, the focus in it: its keys are the menu's.)
      const at = document.activeElement
      if (at && at !== document.body && box.current && !box.current.contains(at)) return
      // (Its search box with words in it: emptied first, see ListSearch.)
      const field = e.target as HTMLInputElement | null
      if (e.key === 'Escape' && field?.tagName === 'INPUT' && field.value && box.current?.contains(field)) return
      if (e.key === 'Escape') {
        e.preventDefault()
        e.stopPropagation()
        onClose()
      } else if (e.key === 'Tab' && box.current) {
        // (Tab goes round in it: what is behind is not to be reached.)
        const all = [...box.current.querySelectorAll<HTMLElement>('button, input')]
        if (!all.length) return
        const at = all.indexOf(document.activeElement as HTMLElement)
        const to = e.shiftKey ? (at <= 0 ? all.length - 1 : at - 1) : at < 0 || at === all.length - 1 ? 0 : at + 1
        e.preventDefault()
        all[to].focus()
      }
    }
    document.addEventListener('keydown', onKey, true)
    return () => {
      document.removeEventListener('keydown', onKey, true)
      prev?.focus?.()
      refreshChromeColor()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [onClose])
  const content = (
    <>
      <div
        className="convo-picker-back"
        onClick={(e) => {
          e.preventDefault()
          e.stopPropagation()
          onClose()
        }}
      />
      {/* With a keyboard to hand, a quick switcher as the palette is (the person, 11-23: it looked a sidebar put in a
          box): its search the head, "new" and the order beside it, the rows as the side list's, the keys at its foot.
          A touch screen keeps its heading, its close and its big "new". */}
      <div
        className={'convo-picker' + (isTouchOnly ? '' : ' is-keyed') + (isMobileWb ? ' is-phone-switcher' : '')}
        role="dialog"
        aria-modal="true"
        aria-label={t('convo.pick')}
        ref={box}
        style={placement ? { left: placement.left, top: placement.top, maxHeight: placement.maxHeight } : undefined}
      >
        {(isTouchOnly || isMobileWb) && (
          <div className="convo-picker-title">
            <span>{t('convo.pick')}</span>
            <button type="button" className="icon-btn convo-picker-close" onClick={onClose} aria-label={t('common.close')} title={t('common.close')}>
              <X size={16} />
            </button>
          </div>
        )}
        <AgentList
          rows={rows}
          menus
          placed={first}
          query={pickerQuery}
          onQuery={setPickerQuery}
          onPicked={onClose}
          showSearch={searchFirst || !isTouchOnly || isMobileWb}
          compact
          showNew
          showHintBanner={showHintBanner}
          highlightCurrent
          openTaskIds={openTaskIds}
          foldBgCmds={isMobileWb}
          beforeGroups={
            isMobileWb && recentRows.length > 0 && !pickerQuery.trim() ? (
              <div className="convo-picker-recent" role="region" aria-label={t('mobileWb.recentActive')}>
                <div className="convo-picker-recent-label">{t('mobileWb.recentActive')}</div>
                <div className="convo-picker-recent-strip">
                  {recentRows.map((r) => {
                    const st = r.liveStatus ?? r.status
                    return (
                      <button
                        key={r.key}
                        type="button"
                        className={'convo-picker-recent-chip is-' + st}
                        onClick={() => {
                          onClose()
                          r.onPick()
                        }}
                        title={r.where ? `${r.title} · ${r.where}` : r.title}
                      >
                        <AgentIcon
                          program={r.program}
                          size={14}
                          bare
                          dot={st === 'blocked' || st === 'working' || st === 'done' ? st : undefined}
                        />
                        <span className="convo-picker-recent-name">{r.title}</span>
                      </button>
                    )
                  })}
                </div>
              </div>
            ) : undefined
          }
        />
        {!isTouchOnly && !isMobileWb && (
          <div className="convo-picker-foot" aria-hidden="true">
            <span>
              <kbd>↑</kbd> <kbd>↓</kbd> {t('palette.move')}
            </span>
            <span>
              <kbd>↵</kbd> {t('palette.open')}
            </span>
            <span>
              <kbd>Esc</kbd> {t('convo.pickClose')}
            </span>
            <span className="convo-picker-foot-key">{keySearch()}</span>
          </div>
        )}
      </div>
    </>
  )
  return portalHost ? createPortal(content, portalHost) : content
}

// Persistent agent sidebar used when no conversation view is mounted (no tabs
// open, or the front tab's agent ended). Shares width, fold state, scroll
// position and keyboard shortcuts (⌘B, ⌘P, ⌘T) with ConversationView so the
// sidebar never disappears, shifts, collapses or loses scroll position.
export function AgentSidePane({
  rows,
  query,
  onQuery,
  active,
  hasConversation = false,
  onShownChange,
  empty,
  sidebarHeader,
  customBody,
  isInboxView = false,
}: {
  rows: ConvoListRow[]
  query: string
  onQuery: (q: string) => void
  active: boolean
  hasConversation?: boolean
  onShownChange?: (shown: boolean) => void
  empty?: ReactNode
  sidebarHeader?: ReactNode
  customBody?: ReactNode
  isInboxView?: boolean
}) {
  const anchorEl = useRef<HTMLSpanElement>(null)
  const sideEl = useRef<HTMLElement>(null)
  const [sideW, setSideW] = useState(readConvoSideWidth)
  const [folded, setFoldedState] = useState(readConvoSideFolded)
  const [wide, setWide] = useState(() => (typeof window !== 'undefined' ? window.innerWidth >= SIDE_MIN : true))
  const [viewW, setViewW] = useState(() => (typeof window !== 'undefined' ? window.innerWidth : SIDE_MIN))
  const [searchAsked, setSearchAsked] = useState(0)
  const [pickerState, setPickerState] = useState<PickerOpenState | null>(null)
  const picking: boolean | 'search' = pickerState ? (pickerState.search ? 'search' : true) : false
  const openTaskIds = useVisibleOpenTaskIds()

  const sideWidth = sideWidthOf(sideW, viewW || SIDE_MIN)
  const sideShown = wide && !folded
  const sideShownNow = useRef(sideShown)
  sideShownNow.current = sideShown
  const wideNow = useRef(wide)
  wideNow.current = wide
  const pickingNow = useRef(picking)
  pickingNow.current = picking

  useEffect(() => {
    onShownChange?.(sideShown)
  }, [sideShown, onShownChange])

  useEffect(() => {
    const sync = () => {
      const nextW = readConvoSideWidth()
      setSideW((curW) => (curW === nextW ? curW : nextW))
      const nextF = readConvoSideFolded()
      setFoldedState((curF) => (curF === nextF ? curF : nextF))
    }
    sync()
    window.addEventListener(SIDE_CHANGE_EVENT, sync)
    return () => window.removeEventListener(SIDE_CHANGE_EVENT, sync)
  }, [])

  useLayoutEffect(() => {
    const box = anchorEl.current?.closest('.wb-agent-layout') ?? anchorEl.current?.closest('.term-root')
    if (!box) return
    const look = () => {
      setWide(box.clientWidth >= SIDE_MIN)
      setViewW(box.clientWidth)
    }
    look()
    const ro = new ResizeObserver(look)
    ro.observe(box)
    return () => ro.disconnect()
  }, [])

  useLayoutEffect(() => {
    const sideBox = sideEl.current
    if (!sideShown || !sideBox) return
    const scroller = sideBox.querySelector<HTMLElement>('.convo-list-groups') ?? sideBox
    scroller.scrollTop = sideScrolled
    clearSideScrollHold()
    const keep = () => {
      if (scroller.clientHeight > 0) sideScrolled = scroller.scrollTop
    }
    keep()
    scroller.addEventListener('scroll', keep, { passive: true })
    return () => scroller.removeEventListener('scroll', keep)
  }, [sideShown])

  // When the active conversation changes from outside the sidebar (tab bar,
  // Alt+Up/Down, URL, notification), or when the sidebar mounts/reopens while
  // the active row is outside the viewport, reveal the active row with
  // block: 'nearest'. Sidebar clicks call holdSideScroll() so scrollTop stays
  // rock-solid under the pointer.
  const currentKey = rows.find((r) => r.current)?.key ?? null
  const revealedRef = useRef<{ shown: boolean; key: string | null }>({ shown: false, key: null })
  useLayoutEffect(() => {
    if (!sideShown) {
      revealedRef.current.shown = false
      return
    }
    const wasShown = revealedRef.current.shown
    const prevKey = revealedRef.current.key
    revealedRef.current.shown = true
    if (!currentKey) {
      revealedRef.current.key = null
      return
    }
    if (wasShown && currentKey === prevKey) return
    revealedRef.current.key = currentKey
    if (wasShown && consumeSideScrollHold(currentKey)) return
    const sideBox = sideEl.current
    if (!sideBox) return
    const scroller = sideBox.querySelector<HTMLElement>('.convo-list-groups') ?? sideBox
    const row = sideBox.querySelector<HTMLElement>('.convo-list-row[aria-current="true"]')
    if (!row) return
    const r = row.getBoundingClientRect()
    const box = scroller.getBoundingClientRect()
    if (r.top < box.top || r.bottom > box.bottom) {
      row.scrollIntoView({ block: 'nearest' })
      if (scroller.clientHeight > 0) sideScrolled = scroller.scrollTop
    }
  }, [sideShown, currentKey])

  useEffect(() => {
    if (!active) return
    const onSearch = () => {
      if (sideShownNow.current) setSearchAsked((n) => n + 1)
    }
    window.addEventListener(SIDE_SEARCH_EVENT, onSearch)
    return () => window.removeEventListener(SIDE_SEARCH_EVENT, onSearch)
  }, [active])

  const keepSideW = (w: number) => {
    const v = sideWidthOf(w, viewW || SIDE_MIN)
    setSideW(v)
    if (sideEl.current) sideEl.current.style.width = v + 'px'
    writeConvoSideWidth(v)
    return v
  }
  const drag = useRef<{ id: number; x: number; w: number; to: number; frame: number } | null>(null)
  const endDrag = (keep: boolean) => {
    const d = drag.current
    if (!d) return
    drag.current = null
    cancelAnimationFrame(d.frame)
    keepSideW(keep ? d.to : d.w)
  }

  useEffect(() => {
    if (!active || hasConversation) return
    const onKey = (e: KeyboardEvent) => {
      if (!pickKey(e, mac) || e.defaultPrevented) return
      e.preventDefault()
      e.stopPropagation()
      const others = [...document.querySelectorAll('[aria-modal="true"]')].some((d) => isShown(d) && !d.classList.contains('convo-picker')) || (!pickingNow.current && document.documentElement.classList.contains('modal-open'))
      if (others) return
      if (pickingNow.current) setPickerState(null)
      else if (sideShownNow.current) setSearchAsked((n) => n + 1)
      else setPickerState({ search: true })
    }
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  }, [active, hasConversation])

  useEffect(() => {
    if (!active || hasConversation) return
    const on = (e: Event) => {
      const detail = e instanceof CustomEvent ? (e.detail as OpenPickerDetail | undefined) : undefined
      setPickerState({ search: true, groupId: detail?.groupId, anchorEl: detail?.anchorEl ?? null })
    }
    window.addEventListener(OPEN_PICKER, on)
    return () => window.removeEventListener(OPEN_PICKER, on)
  }, [active, hasConversation])

  useEffect(() => {
    if (!picking) dropPickInTab()
  }, [picking])

  useEffect(() => {
    if (sideShown || !active || hasConversation) setPickerState(null)
  }, [sideShown, active, hasConversation])

  useEffect(() => {
    if (!active || hasConversation) return
    const onKey = (e: KeyboardEvent) => {
      if (!sideKey(e, mac) || underDialog(e) || !wideNow.current) return
      e.preventDefault()
      setFoldedState((f) => {
        local.set(SIDE_KEY, f ? '1' : '0')
        window.dispatchEvent(new Event(SIDE_CHANGE_EVENT))
        return !f
      })
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [active, hasConversation])

  const handleSearchLeft = useCallback(() => setSearchAsked(0), [])
  const handleClosePicker = useCallback(() => setPickerState(null), [])

  return (
    <>
      <span ref={anchorEl} hidden />
      {sideShown && (
        <>
          <nav className={'convo-side' + (isInboxView ? ' is-inbox' : '')} aria-label={t('convo.agents')} style={{ width: sideWidth }} ref={sideEl}>
            {sidebarHeader}
            {customBody ?? (
              <AgentList rows={rows} menus query={query} onQuery={onQuery} search={searchAsked} onSearchLeft={handleSearchLeft} hint={!isTouchOnly} compact showNew empty={empty} openTaskIds={openTaskIds} />
            )}
          </nav>
          <div
            className="convo-side-grip"
            role="separator"
            aria-orientation="vertical"
            aria-label={t('convo.sideWidth')}
            title={t('convo.sideWidth')}
            aria-valuenow={sideWidth}
            aria-valuemin={SIDE_W_MIN}
            aria-valuemax={sideWidthMax(viewW || SIDE_MIN)}
            tabIndex={0}
            onPointerDown={(e) => {
              if (e.button !== 0 || drag.current) return
              e.preventDefault()
              e.currentTarget.setPointerCapture(e.pointerId)
              drag.current = { id: e.pointerId, x: e.clientX, w: sideWidth, to: sideWidth, frame: 0 }
            }}
            onPointerMove={(e) => {
              const d = drag.current
              if (!d || e.pointerId !== d.id) return
              if (e.pointerType === 'mouse' && e.buttons === 0) return endDrag(true)
              d.to = sideWidthOf(d.w + e.clientX - d.x, viewW || SIDE_MIN)
              cancelAnimationFrame(d.frame)
              d.frame = requestAnimationFrame(() => {
                if (sideEl.current) sideEl.current.style.width = d.to + 'px'
              })
            }}
            onPointerUp={(e) => {
              if (drag.current?.id === e.pointerId) endDrag(true)
            }}
            onPointerCancel={(e) => {
              if (drag.current?.id === e.pointerId) endDrag(false)
            }}
            onLostPointerCapture={(e) => {
              if (drag.current?.id === e.pointerId) endDrag(true)
            }}
            onDoubleClick={() => keepSideW(SIDE_W)}
            onKeyDown={(e) => {
              const step = e.shiftKey ? 48 : 16
              if (e.key === 'ArrowLeft') keepSideW(sideWidth - step)
              else if (e.key === 'ArrowRight') keepSideW(sideWidth + step)
              else if (e.key === 'Home') keepSideW(SIDE_W_MIN)
              else if (e.key === 'End') keepSideW(SIDE_W_MAX)
              else return
              e.preventDefault()
            }}
          />
        </>
      )}
      {picking && <Picker rows={rows} searchFirst={picking === 'search'} trigger={pickerState} portalHost={anchorEl.current?.closest<HTMLElement>('.agents-chat') ?? null} onClose={handleClosePicker} showHintBanner={!sideShown} openTaskIds={openTaskIds} />}
    </>
  )
}
// icons are, its words where their titles are.

// The agent's task list, over the composer while some of it is left: one
// line (how far, what now) that opens to all of it. Folded at first on
// every screen: the line says what is under way; the thread keeps the room.
// fold: a question is being answered over it: one line, unless opened then.
function Tasks({
  tasks,
  fold,
  activeWorking = true,
  open: openProp,
  onOpenChange,
}: {
  tasks: ConvoTask[]
  fold?: boolean
  activeWorking?: boolean
  open?: boolean
  onOpenChange?: (open: boolean) => void
}) {
  const [opened, setOpened] = useState(false)
  const [asked, setAsked] = useState<boolean | null>(null) // (chosen while folded for a question)
  useEffect(() => setAsked(null), [fold])
  const controlled = openProp !== undefined
  const open = controlled ? openProp : (fold ? (asked ?? false) : opened)
  const setOpen = (v: boolean) => {
    if (!controlled) {
      if (fold) setAsked(v)
      else setOpened(v)
    }
    onOpenChange?.(v)
  }
  const done = tasks.filter((x) => x.status === 'completed').length
  if (done === tasks.length) return null
  const summary = formatTasksSummary(tasks, open, t, activeWorking)
  return (
    <div className="convo-tasks" data-strip-expanded={open ? '1' : undefined}>
      <button type="button" className="convo-tasks-head" aria-expanded={open} onClick={() => setOpen(!open)}>
        <span className="convo-tasks-sum">
          {summary.head}
          {summary.detail && <> · {summary.detail}</>}
        </span>
        <span className="convo-tasks-toggle">{t(open ? 'convo.tasksHide' : 'convo.tasksShow')}</span>
      </button>
      {open && (
        <ol className="convo-tasks-list">
          {tasks.map((x, i) => (
            <li key={i} className={'is-' + x.status}>
              {x.subject}
              {/* (Its state is in its look: said in words too; the one under way, to all.) */}
              {x.status === 'in_progress' ? (
                <span className="convo-tasks-now">{' · ' + t(activeWorking ? 'convo.taskDoing' : 'convo.taskPaused')}</span>
              ) : (
                <span className="sr-only">{' · ' + t(x.status === 'completed' ? 'convo.taskDone' : 'convo.taskTodo')}</span>
              )}
            </li>
          ))}
        </ol>
      )}
    </div>
  )
}

// A notice with a command's output in it: each of its parts in turn, what
// it printed as a terminal shows it, any words as a notice's.
function NoteParts({ e, onCopy, onDraft }: { e: ConvoEntry; onCopy: (s: string) => void; onDraft?: (text: string) => void }) {
  // (One element for the one item: the list's places are counted by them.)
  return (
    <div className="convo-note-parts">
      {e.parts.map((p, i) =>
        p.shell ? (
          <ShellOut key={i} sh={p.shell} onCopy={onCopy} onDraft={onDraft} />
        ) : p.text?.trim() ? (
          <p key={i} className="convo-note">
            {p.text}
          </p>
        ) : null,
      )}
    </div>
  )
}

// What a "!" command printed: as a tool's output is shown (the terminal's
// letters, a long one by its start and end, all of it on a tap), what it
// wrote to stderr under it.
function ShellOut({ sh, onCopy, onDraft }: { sh: ConvoShell; onCopy: (s: string) => void; onDraft?: (text: string) => void }) {
  const [full, setFull] = useState(false)
  const head = sh.out ?? ''
  const tail = sh.out_tail
  const gap = tail ? (sh.omitted ? t('convo.omittedLines', { n: sh.omitted }) : t('convo.omitted')) : ''
  const all = tail ? head + (head && !head.endsWith('\n') ? '\n' : '') + gap + '\n' + tail : head
  const outSlice = useMemo(() => (full || !all ? null : sliceOversizedOutput(all)), [all, full])
  const errSlice = useMemo(() => (full || !sh.err ? null : sliceOversizedOutput(sh.err)), [sh.err, full])
  // (Copied: what it printed, and what it wrote to stderr after.)
  const copied = [all, sh.err ? sh.err + (sh.err_cut ? '\n' + t('convo.cut') : '') : ''].filter(Boolean).join('\n')
  // (All of it on a tap where it is held short: by what is cut off, a long
  // line wrapped too, not by its count of lines.)
  const outEl = useRef<HTMLPreElement>(null)
  const errEl = useRef<HTMLPreElement>(null)
  const [over, setOver] = useState(false)
  useLayoutEffect(() => {
    const cut = (e: HTMLPreElement | null) => !!e && e.scrollHeight > e.clientHeight + 2
    const look = () => setOver(cut(outEl.current) || cut(errEl.current))
    look()
    // (Narrowed later, a long line wraps to more: looked at again.)
    const ro = new ResizeObserver(look)
    for (const e of [outEl.current, errEl.current]) if (e) ro.observe(e)
    return () => ro.disconnect()
  }, [all, sh.err, full])
  return (
    <div className="convo-shell">
      {all && (
        <>
          <div className="convo-pre-wrap">
            <pre ref={outEl} className={'convo-pre convo-result' + (full ? ' is-full' : '')}>
              {outSlice?.truncated ? (
                <>
                  {outSlice.text}
                  {'\n'}
                  <span className="convo-more">
                    {outSlice.remainingLines > 0 ? t('convo.moreLines', { n: outSlice.remainingLines }) : t('convo.cut')}
                  </span>
                </>
              ) : tail ? (
                <>
                  {head && !head.endsWith('\n') ? head + '\n' : head}
                  <span className="convo-omitted">{gap}</span>
                  {'\n' + tail}
                </>
              ) : (
                head
              )}
            </pre>
            <button type="button" className="md-code-copy" onClick={() => onCopy(copied)}>
              {t('common.copy')}
            </button>
          </div>
        </>
      )}
      {sh.err && (
        <div className="convo-pre-wrap">
          <pre ref={errEl} className={'convo-pre convo-result convo-shell-err' + (full ? ' is-full' : '')}>
            {errSlice?.truncated ? (
              <>
                {errSlice.text}
                {'\n'}
                <span className="convo-more">
                  {errSlice.remainingLines > 0 ? t('convo.moreLines', { n: errSlice.remainingLines }) : t('convo.cut')}
                </span>
              </>
            ) : (
              sh.err
            )}
            {sh.err_cut && <span className="convo-omitted">{'\n' + t('convo.cut')}</span>}
          </pre>
          {!all && (
            <button type="button" className="md-code-copy" onClick={() => onCopy(copied)}>
              {t('common.copy')}
            </button>
          )}
        </div>
      )}
      {sh.exit_code !== undefined && sh.exit_code !== 0 && (
        <p className="convo-shell-code">
          <span className="convo-failed">{t('convo.exitCode', { n: String(sh.exit_code) })}</span>
          {onDraft && (
            <button
              type="button"
              className="link-btn convo-shell-fix-btn"
              title={t('convo.shell.draftFixTitle')}
              onClick={() =>
                onDraft(
                  buildFailureFixDraft({
                    cmd: '',
                    exitCode: sh.exit_code!,
                    stdout: [sh.out, sh.out_tail].filter(Boolean).join('\n'),
                    stderr: sh.err,
                  }),
                )
              }
            >
              <Wrench size={12} aria-hidden="true" />
              <span>{t('convo.shell.draftFix')}</span>
            </button>
          )}
        </p>
      )}
      {!full && (over || outSlice?.truncated || errSlice?.truncated) && (
        <button type="button" className="link-btn" data-tool-expand-all="" onClick={() => setFull(true)}>
          {t('convo.showAll')}
        </button>
      )}
    </div>
  )
}

// Lazy-mounted <details className="convo-summary">: keeps Markdown unparsed
// and DOM-free while closed (unless opened by user/Place.unfolded/allOpen>=2
// or an active in-page highlight query is present).
function LazySummaryDetails({
  className,
  summary,
  text,
  open: controlledOpen,
  onToggle: onControlledToggle,
  hlQuery,
}: {
  className: string
  summary: ReactNode
  text: string
  open?: boolean
  onToggle?: (open: boolean) => void
  hlQuery?: string
}) {
  const openAll = useContext(OpenAllOf)
  const hl = useContext(HighlightOf)
  const [localState, setLocalState] = useState<{ openAll: ExpandLevel; open: boolean } | null>(null)
  const localOpen = localState && localState.openAll === openAll ? localState.open : null
  const isOpen = controlledOpen !== undefined ? controlledOpen : (localOpen ?? openAll >= 2)
  const shouldMount = isOpen || Boolean(hlQuery?.trim()) || Boolean(hl)
  return (
    <details
      className={className}
      open={isOpen}
      onToggle={(e) => {
        const next = e.currentTarget.open
        if (onControlledToggle) onControlledToggle(next)
        else setLocalState({ openAll, open: next })
      }}
    >
      <summary>{summary}</summary>
      {shouldMount && (
        <div className="convo-md">
          <Markdown text={text} />
        </div>
      )}
    </details>
  )
}

// One item of the list. Memoised: a poll that changed one entry renders
// that one (the others keep their objects, see conversation.ts).
const ListItem = memo(
  function ListItem({
    it,
    sum,
    copy,
    open,
    canFork,
    onToggle,
    onShow,
    onDraft,
    turnKey,
    summaryOpen,
    summaryKey,
    onToggleSummary,
  }: {
    it: Item
    sum?: ConvoEntry
    copy: (s: string) => void
    open: boolean
    canFork?: boolean
    onToggle: (key: string, open: boolean) => void
    onShow?: (key: string, path?: string) => void
    onDraft?: (text: string) => void
    turnKey?: string
    summaryOpen?: boolean
    summaryKey?: string
    onToggleSummary?: (key: string, open: boolean) => void
  }) {
    switch (it.kind) {
      case 'user':
        return it.bang ? <BangUserTurn e={it.e} bang={it.bang} canFork={canFork} onCopy={copy} onDraft={onDraft} /> : <UserTurn e={it.e} canFork={canFork} onCopy={copy} />
      case 'note': {
        const p = it.e.parts[0]
        if (p?.event) return <EventNote ev={p.event} idle={it.idle} sum={sum} summaryOpen={summaryOpen} summaryKey={summaryKey} onToggleSummary={onToggleSummary} />
        // (Retries next to each other: on the first's line, the last's.)
        if (p?.trouble) return <TroubleNote key={troubleKey(p.trouble)} t={(it.last ?? it.e).parts[0]?.trouble ?? p.trouble} />
        if (it.e.parts.some((x) => x.shell)) return <NoteParts e={it.e} onCopy={copy} onDraft={onDraft} />
        return <p className="convo-note">{noteText(it.e)}</p>
      }
      case 'summary':
        return (
          <LazySummaryDetails
            className="convo-summary"
            open={summaryOpen}
            onToggle={summaryKey && onToggleSummary ? (o) => onToggleSummary(summaryKey, o) : undefined}
            summary={
              <>
                <ChevronRight size={16} strokeWidth={1.75} className="convo-chev" aria-hidden="true" />
                {t('convo.summary')}
              </>
            }
            text={it.e.parts[0]?.text ?? ''}
          />
        )
      case 'answer':
        return <Answer it={it} onCopy={copy} onShow={onShow && onShow !== noShow ? onShow : undefined} />
      case 'turnFooter':
        return <TurnFooter it={it} onShow={onShow && onShow !== noShow ? onShow : undefined} />
      case 'text':
        return (
          <div className={'convo-md convo-mid' + (brief(it.text) ? ' is-brief' : '')}>
            <Markdown text={it.text} onCopyCode={copy} copyLabel={t('common.copy')} />
            {it.truncated && <p className="convo-cut">{t('convo.cut')}</p>}
          </div>
        )
      case 'work':
        return <Work it={it} open={open} onToggle={onToggle} onCopy={copy} onShow={onShow && onShow !== noShow ? onShow : undefined} onDraft={onDraft} turnKey={turnKey} />
      case 'gone':
        return <Gone it={it} copy={copy} />
    }
  },
  (a, b) =>
    a.copy === b.copy &&
    a.open === b.open &&
    a.canFork === b.canFork &&
    a.onToggle === b.onToggle &&
    a.onShow === b.onShow &&
    a.onDraft === b.onDraft &&
    a.turnKey === b.turnKey &&
    a.sum === b.sum &&
    a.summaryOpen === b.summaryOpen &&
    a.summaryKey === b.summaryKey &&
    a.onToggleSummary === b.onToggleSummary &&
    sameItem(a.it, b.it),
)

function sameItem(a: Item, b: Item): boolean {
  if (a.kind !== b.kind) return false
  switch (a.kind) {
    case 'answer': {
      const o = b as typeof a
      return a.text === o.text && a.truncated === o.truncated && a.ts === o.ts && a.span === o.span && sameEdits(a.edits, o.edits)
    }
    case 'turnFooter': {
      const o = b as typeof a
      return a.ts === o.ts && a.span === o.span && sameEdits(a.edits, o.edits)
    }
    case 'text': {
      const o = b as typeof a
      return a.text === o.text && a.truncated === o.truncated
    }
    case 'work': {
      const o = b as typeof a
      return a.live === o.live && a.moving === o.moving && a.busy === o.busy && a.steps.length === o.steps.length && a.steps.every((p, i) => p === o.steps[i])
    }
    case 'gone': {
      const o = b as typeof a
      return a.entries.length === o.entries.length && a.entries.every((e, i) => e === o.entries[i])
    }
    case 'note': {
      const o = b as typeof a
      return a.e === o.e && a.idle === o.idle && a.last === o.last
    }
    case 'user': {
      const o = b as typeof a
      return a.e === o.e && a.bang?.cmd === o.bang?.cmd && a.bang?.shell === o.bang?.shell && a.bang?.running === o.bang?.running
    }
    default:
      return a.e === (b as typeof a).e
  }
}

// What went wrong, where the thread would otherwise show nothing: why the
// agent fell silent, or stopped mid-sentence. Its own words, where it had
// any, are behind a tap: they can run long and are often in English.
// (A trouble is told from another by what it is of, so that a log read
// anew does not leave the one in its place opened out.)
const troubleKey = (tr: ConvoTrouble) => [tr.kind, tr.name ?? '', tr.status ?? '', (tr.text ?? '').slice(0, 40), tr.bytes ?? ''].join('|')

function TroubleNote({ t: tr }: { t: ConvoTrouble }) {
  const [open, setOpen] = useState(false)
  const agySwitch = useContext(AgySwitchCtx)
  const showAgySwitch = Boolean(agySwitch && isAgyQuotaLimitTrouble(tr))
  const said = (tr.text ?? '').trim()
  let head: string
  switch (tr.kind) {
    case 'refused':
      head = tr.again && tr.name ? t('convo.trouble.refusedAgain', { m: modelName(tr.name) }) : t('convo.trouble.refused')
      break
    case 'api':
      head = tr.status ? t('convo.trouble.apiStatus', { n: tr.status }) : t('convo.trouble.api')
      if (tr.attempt && tr.max) head += t('convo.trouble.retry', { a: tr.attempt, m: tr.max })
      break
    case 'cut':
      head = t('convo.trouble.cut')
      break
    case 'limit': {
      const w = tr.resets_at ? resetsAt(tr.resets_at) : tr.until
      head = w ? t('convo.trouble.limitUntil', { w }) : t('convo.trouble.limit')
      break
    }
    case 'big':
      head = t('convo.trouble.big', { n: ((tr.bytes ?? 0) / 1048576).toFixed(1) })
      break
    default: {
      const why = tr.secs ? t('convo.trouble.hookTimedOut', { n: tr.secs }) : tr.status ? t('convo.trouble.hookExit', { n: tr.status }) : ''
      head = tr.name ? t('convo.trouble.hook', { h: tr.name + (why ? ' · ' + why : '') }) : why ? t('convo.trouble.hook', { h: why }) : t('convo.trouble.hookPlain')
      if (tr.again && !tr.name) head = t('convo.trouble.hookStopped')
    }
  }
  return (
    <div className={'convo-trouble is-' + tr.kind}>
      <TriangleAlert size={14} aria-hidden="true" />
      <div className="convo-trouble-body">
        <p className="convo-trouble-head">{head}</p>
        {tr.kind === 'refused' && !tr.again && <p className="convo-trouble-said">{t('convo.trouble.refusedHint')}</p>}
        {said && open && (
          <p className="convo-trouble-said">
            {said}
            {tr.cut && <span className="convo-trouble-cut">{t('convo.trouble.cut.more')}</span>}
          </p>
        )}
        {(said || showAgySwitch) && (
          <div className="convo-trouble-acts">
            {showAgySwitch && agySwitch && (
              <button
                type="button"
                className="convo-trouble-switch-btn"
                onClick={() =>
                  openAgyAccountSwitchModal({
                    hostId: agySwitch.hostId,
                    hostName: agySwitch.hostName,
                    currentAgySid: agySwitch.agySid,
                  })
                }
              >
                <ArrowLeftRight size={12} aria-hidden="true" />
                <span>{t('agySwitch.switchAction')}</span>
              </button>
            )}
            {said && (
              <button type="button" className="link-btn" aria-expanded={open} onClick={() => setOpen(!open)}>
                {t(open ? 'convo.trouble.less' : 'convo.trouble.more')}
              </button>
            )}
          </div>
        )}
      </div>
    </div>
  )
}

// Something that happened to the session itself: a compaction, as a line
// across (what it came to, how long it took: the summary it wrote follows,
// folded), or a turn a scheduled task set going, its prompt behind a tap.
// A finished turn's way there, folded: what it did, in a line, to open it by.
function FoldLine({ label, summary, open, onToggle }: { label: string; summary?: FoldStepSummary; open: boolean; onToggle: (open: boolean) => void }) {
  const hasFailed = !!summary && summary.failedTotal > 0
  const hasRejected = !!summary && summary.rejectedTotal > 0
  return (
    <button type="button" className={'convo-work-head convo-fold' + (hasFailed ? ' is-failed' : '') + (hasRejected ? ' is-rejected' : '')} data-aside="" aria-expanded={open} onClick={() => onToggle(!open)}>
      <ChevronRight size={16} strokeWidth={1.75} className="convo-chev" aria-hidden="true" />
      <span className="convo-work-text">
        {summary && summary.parts.length > 0
          ? summary.parts.map((p, idx) => (
              <Fragment key={p.cat}>
                {idx > 0 && t('convo.listSep')}
                {p.text}
                {p.failedText && <span className="convo-failed is-inline">{p.failedText}</span>}
                {p.rejectedText && (
                  <span className="convo-rejected is-inline" data-rejected-summary="">
                    {p.rejectedText}
                  </span>
                )}
              </Fragment>
            ))
          : label}
      </span>
      {hasRejected && (
        <span className="convo-fold-rej-mark" aria-hidden="true">
          <Ban size={13} />
        </span>
      )}
    </button>
  )
}

// The marks of Claude Code's word on its own commands (convoItems noteEvent).
const SAID_ICONS: Record<string, typeof Info> = { effort: GaugeIcon, exit: LogOut, clear: SquarePlus, restart: RotateCw, rename: TextCursorInput, monitor: Radar, bg: SquareTerminal, agent: Bot, goal: Target, artifact: FileText }

// Another session's words, as markdown, with what a reader looks for in
// them in code: a version, a commit, an image's tag, a path (11-15: "Live:
// v0.2.0-steps-…-5b30c6d … Rollback is corral:rollback-…" read as one run of
// words). Not inside code it wrote as code already.
const PEER_TOKEN = /(~\/[\w./-]+|\/(?:home|tmp|etc|var|opt|usr|srv)\/[\w./-]+|\bv\d+\.\d+\.\d+[\w.-]*|\b[a-z][a-z0-9-]*:[a-z0-9][\w.-]*\d[\w.-]*|\b(?=[0-9a-f]*\d)(?=[0-9a-f]*[a-f])[0-9a-f]{7,12}\b)/g
export function peerMarkdown(text: string): string {
  return text
    .split(/(```[\s\S]*?```|`[^`\n]*`)/)
    .map((x, i) => (i % 2 ? x : x.replace(PEER_TOKEN, (m) => '`' + m.replace(/[.,;:]+$/, '') + '`' + m.slice(m.replace(/[.,;:]+$/, '').length))))
    .join('')
}
// Its first line, as the sender meant it to be seen first (Claude Code shows
// a message's first line as its preview); a long one, to its first sentence.
export function peerHead(text: string): { head: string; more: boolean } {
  const t = text.trim()
  const nl = t.indexOf('\n')
  let head = nl < 0 ? t : t.slice(0, nl)
  if (head.length > 200) {
    const m = /^[\s\S]{20,200}?[。！？!?](?=\s|$)|^[\s\S]{20,200}?\.(?=\s)/.exec(head)
    head = m ? m[0] : head.slice(0, 200).replace(/\s+\S*$/, '') + '…'
  }
  return { head, more: head.length < t.length }
}

// Another session's agent wrote to this one (11-15): whose, its first line,
// the rest opened by a tap; where it said it may pass on what others wrote,
// a mark (Claude Code's paragraph on that taken off its words).
function PeerNote({ ev }: { ev: ConvoEvent }) {
  const [open, setOpen] = useState(false)
  const text = ev.text ?? ''
  const { head, more } = peerHead(text)
  return (
    <div className="convo-event is-peer">
      <MessagesSquare size={14} aria-hidden="true" />
      <div className="convo-trouble-body">
        <p className="convo-trouble-head">
          <PeerSenderHead from={ev.from} peerPid={ev.peer_pid} peerStart={ev.peer_start} />
          {ev.relayed && (
            <span className="convo-peer-relayed" title={t('convo.peerRelayedLong')}>
              {t('convo.peerRelayed')}
            </span>
          )}
        </p>
        <div className="convo-peer-text">
          <Markdown text={peerMarkdown(open ? text : head)} />
        </div>
        {more && (
          <button type="button" className="link-btn" aria-expanded={open} onClick={() => setOpen(!open)}>
            {t(open ? 'convo.trouble.less' : 'convo.peerAll')}
          </button>
        )}
      </div>
    </div>
  )
}

function EventNote({
  ev,
  idle,
  sum,
  summaryOpen,
  summaryKey,
  onToggleSummary,
}: {
  ev: ConvoEvent
  idle?: boolean
  sum?: ConvoEntry
  summaryOpen?: boolean
  summaryKey?: string
  onToggleSummary?: (key: string, open: boolean) => void
}) {
  const [open, setOpen] = useState(false)
  const showTerminal = useContext(ShowTerminal)
  const agySwitch = useContext(AgySwitchCtx)
  if (ev.kind === 'peer') return <PeerNote ev={ev} />
  // What went on while the person was away; a goal set or judged; any other notice.
  if (ev.kind === 'recap' || ev.kind === 'goal' || ev.kind === 'notice') {
    const head = ev.kind === 'recap' ? t('convo.recap') : ev.kind === 'goal' ? t(ev.set ? 'convo.goal.set' : ev.met ? 'convo.goal.met' : 'convo.goal.unmet') : ev.text ?? ''
    const said = ev.kind === 'recap' ? recapText(ev.text ?? '') : ev.kind === 'goal' ? (ev.goal ?? '') : ''
    return (
      <div className={'convo-event is-' + ev.kind + (ev.level === 'warning' ? ' is-warn' : '') + (ev.kind === 'goal' && ev.met ? ' is-met' : '')}>
        <div className="convo-trouble-body">
          <p className="convo-trouble-head">{head}</p>
          {said && <p className="convo-trouble-said">{said}</p>}
          {ev.kind === 'goal' && ev.why && open && <p className="convo-trouble-said">{ev.why}</p>}
          {ev.kind === 'goal' && ev.why && (
            <button type="button" className="link-btn" aria-expanded={open} onClick={() => setOpen(!open)}>
              {t(open ? 'convo.trouble.less' : 'convo.goal.why')}
            </button>
          )}
        </div>
      </div>
    )
  }
  // A model set (or kept) with /model, here or in the terminal: one line (convoItems commandsOnce).
  if (ev.kind === 'said') {
    const Ic = ev.ic && Object.hasOwn(SAID_ICONS, ev.ic) ? SAID_ICONS[ev.ic] : Info
    return (
      <div className={'convo-event is-limit is-said' + (ev.level === 'warning' ? ' is-warn' : '')}>
        <Ic size={16} strokeWidth={1.75} className="convo-step-ic" aria-hidden="true" />
        <div className="convo-trouble-body">
          <p className="convo-trouble-head">{ev.text}</p>
        </div>
      </div>
    )
  }
  if (ev.kind === 'model') {
    const what = [ev.model ? modelName(ev.model) : '', ev.effort ? t('convo.model.effort', { e: effortName(ev.effort) }) : ''].filter(Boolean).join(' · ') // (as the chip says it)
    return (
      <div className="convo-event is-limit is-model">
        <Cpu size={16} strokeWidth={1.75} className="convo-step-ic" aria-hidden="true" />
        <div className="convo-trouble-body">
          <p className="convo-trouble-head">{t(ev.kept ? 'convo.model.kept' : ev.session || ev.saved ? 'convo.model.setSession' : 'convo.model.set', { m: what })}</p>
        </div>
      </div>
    )
  }
  // The plan's usage limit: reached (until when), to go on of itself, reset, called off.
  if (ev.kind === 'limit' || ev.kind === 'limit_wait' || ev.kind === 'limit_reset' || ev.kind === 'limit_cancelled') {
    let head: string
    if (ev.kind === 'limit') {
      const which = ev.limit_kind === 'five_hour' ? t('convo.limit.fiveHour') : ev.limit_kind?.startsWith('seven_day') ? t('convo.limit.week') : ''
      head = t('convo.limit.reached', { which: which ? t('convo.limit.which', { w: which }) : '', at: ev.resets_at ? resetsAt(ev.resets_at) : '?' })
    } else head = t(ev.kind === 'limit_wait' ? 'convo.limit.wait' : ev.kind === 'limit_reset' ? 'convo.limit.reset' : 'convo.limit.cancelled')
    return (
      <div className={'convo-event is-limit' + (ev.kind === 'limit' ? ' is-warn' : '')}>
        <Clock size={16} strokeWidth={1.75} className="convo-step-ic" aria-hidden="true" />
        <div className="convo-trouble-body">
          <p className="convo-trouble-head">{head}</p>
          {ev.kind === 'limit_cancelled' && ev.text && <p className="convo-trouble-said">{ev.text}</p>}
          {ev.kind === 'limit' && agySwitch && (
            <div className="convo-trouble-acts">
              <button
                type="button"
                className="convo-trouble-switch-btn"
                onClick={() =>
                  openAgyAccountSwitchModal({
                    hostId: agySwitch.hostId,
                    hostName: agySwitch.hostName,
                    currentAgySid: agySwitch.agySid,
                  })
                }
              >
                <ArrowLeftRight size={12} aria-hidden="true" />
                <span>{t('agySwitch.switchAction')}</span>
              </button>
            </div>
          )}
          {ev.kind === 'limit_wait' && showTerminal && (
            <button type="button" className="link-btn" onClick={showTerminal}>
              {t('convo.showTerminal')}
            </button>
          )}
        </div>
      </div>
    )
  }
  // Work set going in the background, ended (or waiting): same icon + title
  // structure as other steps; monospace only for raw shell commands.
  if (ev.kind === 'task') {
    const name = ev.text ?? ''
    const meta = taskEventMeta(ev)
    const Icon = taskIcon(meta.icon)
    const head = t(meta.headKey as I18nKey) + (ev.code ? t('convo.task.code', { n: ev.code }) : '')
    return (
      <div className={'convo-event is-task' + (ev.status === 'failed' ? ' is-warn' : '')}>
        {name ? (
          <button type="button" className="convo-work-head convo-task-line" aria-expanded={open} onClick={() => setOpen(!open)} title={name.length > 400 ? name.slice(0, 400) + '…' : name}>
            <Icon size={16} strokeWidth={1.75} className="convo-step-ic" aria-hidden="true" />
            <span className="convo-work-text convo-task-text">
              <span className="convo-task-head">{head}{t('convo.task.sep')}</span>
              <span className={'convo-task-name' + (meta.isCode ? ' is-code' : '')}>{firstLine(name)}</span>
              <span className="convo-chev-box" aria-hidden="true">
                <ChevronRight size={14} className="convo-chev" />
              </span>
            </span>
          </button>
        ) : (
          <div className="convo-work-head is-static convo-task-line">
            <Icon size={16} strokeWidth={1.75} className="convo-step-ic" aria-hidden="true" />
            <span className="convo-work-text convo-task-text">
              <span className="convo-task-head">{head}</span>
            </span>
          </div>
        )}
        {name && open && (
          <pre className="convo-pre convo-task-full">
            {name}
            {ev.cut && '\n' + t('convo.task.cut')}
          </pre>
        )}
      </div>
    )
  }
  if (ev.kind === 'scheduled') {
    const said = (ev.text ?? '').trim()
    return (
      <div className="convo-event is-scheduled">
        <Clock size={16} strokeWidth={1.75} className="convo-step-ic" aria-hidden="true" />
        <div className="convo-trouble-body">
          <p className="convo-trouble-head">{t(ev.loop ? 'convo.event.loop' : 'convo.event.scheduled')}</p>
          {said && open && (
            <p className="convo-trouble-said">
              {said}
              {ev.cut && '…'}
            </p>
          )}
          {said && (
            <button type="button" className="link-btn" aria-expanded={open} onClick={() => setOpen(!open)}>
              {t(open ? 'convo.trouble.less' : 'convo.event.prompt')}
            </button>
          )}
        </div>
      </div>
    )
  }
  const said = [t(ev.kind === 'idle_compact' || idle ? 'convo.event.compactIdle' : ev.trigger === 'manual' ? 'convo.event.compactManual' : ev.trigger === 'auto' ? 'convo.event.compactAuto' : 'convo.event.compact')]
  if (ev.pre && ev.post) said.push(t('convo.event.sizes', { a: tokens(ev.pre), b: tokens(ev.post) }))
  if (ev.ms) said.push(duration(Math.max(1000, ev.ms)))
  const line = said.map((x, i) => (
    <span key={i} className="convo-event-part">
      {i > 0 && t('convo.event.sep')}
      {x}
    </span>
  ))
  // With the summary it wrote: one line, opened to it.
  if (sum)
    return (
      <LazySummaryDetails
        className="convo-summary is-compact"
        open={summaryOpen}
        onToggle={summaryKey && onToggleSummary ? (o) => onToggleSummary(summaryKey, o) : undefined}
        summary={
          <>
            <ChevronRight size={16} strokeWidth={1.75} className="convo-chev" aria-hidden="true" />
            <span className="convo-event-said">{line}</span>
          </>
        }
        text={sum.parts[0]?.text ?? ''}
      />
    )
  // (Each part whole on a line: a narrow screen breaks between them.)
  return (
    <p className="convo-event is-compact">
      <span className="convo-event-said">{line}</span>
    </p>
  )
}

// A recap as Claude Code writes it, without its closing word on turning
// recaps off ("(disable recaps in /config)"): a setting of its terminal.
export const recapText = (s: string) => s.replace(/\s*\((?:disable|turn off)[^()]*\/config\)\.?\s*$/i, '').trim()

// (The conversation's terminal, for a line that sends one there.)

// A subagent sent off, whose own conversation can be shown: by its id.
// When cli is set ('agy' | 'claude' | 'codex'), it is a recognized agent CLI
// running inside a background command (read-only view, parsed in its own format;
// nested subagents spawned inside it are displayed as non-clickable rows).
type Sub = { agent: string; title?: string; cli?: string; since?: number }
const OpenSub = createContext<((s: Sub) => void) | undefined>(undefined)
const SubReadOnlyHint = createContext<string | undefined>(undefined)
const SubSummaryCtx = createContext<{ running: ConvoRunning[]; scanOf?: string; scope?: string }>({ running: [] })
// The turn under way, as Claude Code's spinner line says it beside its seconds — "(9s · ↓ 1.2k tokens · thinking
// with high effort)": the tokens written so far and how hard it thinks, for the line of the step under way (doc UI 30).
const TurnLive = createContext<{ out?: number; effort?: string; runbarShown?: boolean }>({})
// Separate boolean context so Work rows re-render only when RunningStatusBar
// toggles on/off, never on per-second turn token ticks.
const RunbarShown = createContext(false)
const WorkStepCtx = createContext<{ scope?: string; agent?: string; waitingToolName?: string }>({})
// (In a subagent's conversation "the person" is the agent that sent it: what it
// wrote is written in Markdown, for a model, and shown so.)
const WordsAsWritten = createContext(false)

// What can be done with a file the agent names, on its host (through the
// session the conversation is read through): shown in the files panel,
// downloaded, looked at (a picture). Not there once that session has ended.
// (tail: a file looked at from its end — a command's output, newest last.)
export type FileActs = { logPic?: (from: string) => string; reveal: (path: string) => void; download: (path: string) => void; view: (path: string, group?: string[], lines?: LineSpan) => void; tail?: (path: string) => void; open?: (dir: string) => void; thumb?: (path: string, signal: AbortSignal) => Promise<Blob> } // (open: a folder, opened in the file panel; group: the pictures shown with it, gone through in the viewer; lines: a text file's, shown scrolled to and marked; thumb: a picture to show small, asked of the host as the others are)
const FileActsOf = createContext<FileActs | undefined>(undefined)

// A path the host can be asked for: absolute. (A relative one is not made
// whole with the agent's folder as it is now: the call may have been made
// in another — a worktree, a folder gone to since. It is copied only.)
export function fullPath(p: string): string | null {
  return p.startsWith('/') && !/[\x00-\x1f\x7f]/.test(p) ? p : null
}


// Such a span, while its session is live: a menu of what can be done with it.
// (lines: those it names, the file looked at there; its heading says them.)
function PathCode({ path, lines, text, copy = text }: { path: string; lines?: LineSpan; text: string; copy?: string }) {
  const acts = useContext(FileActsOf)!
  const copyOf = useContext(CopyOf)
  const [ctx, setCtx] = useState<{ anchor: DOMRect; el: HTMLElement | null } | null>(null)
  const dir = path.endsWith('/')
  const at = lines ? ':' + lines.from + (lines.to > lines.from ? '-' + lines.to : '') : ''
  const menuItems = (): MenuItem[] =>
    [
      { label: t('convo.path.copy'), icon: <Copy size={16} />, onSelect: () => copyOf?.(copy) },
      !dir && previewable(path) ? { label: t(IMAGE_EXT.test(path) ? 'convo.path.view' : 'preview.item'), icon: IMAGE_EXT.test(path) ? <ImageIcon size={16} /> : <Eye size={16} />, onSelect: () => acts.view(path, undefined, lines) } : null,
      { label: t('convo.path.reveal'), icon: <FolderOpen size={16} />, onSelect: () => acts.reveal(dir ? path.replace(/\/+$/, '') || '/' : path) },
      dir ? null : { label: t('convo.path.download'), icon: <Download size={16} />, onSelect: () => acts.download(path) },
    ].filter(Boolean) as MenuItem[]
  return (
    <>
      <Menu
        label={path + at}
        heading={path + at}
        items={menuItems}
        button={(open, toggle) => (
          <button
            type="button"
            className="md-path"
            aria-expanded={open}
            aria-haspopup="menu"
            onClick={toggle}
            onContextMenu={(e) => {
              if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
              e.preventDefault()
              e.stopPropagation()
              setCtx({ anchor: new DOMRect(e.clientX, e.clientY, 0, 0), el: e.currentTarget })
            }}
            title={t('convo.path.menu')}
          >
            <code>{text}</code>
          </button>
        )}
      />
      {ctx && (
        <MenuLayer
          label={path + at}
          heading={path + at}
          anchor={ctx.anchor}
          at="point"
          sheet={false}
          trigger={() => ctx.el}
          items={menuItems()}
          onClose={() => setCtx(null)}
        />
      )}
    </>
  )
}
const CopyOf = createContext<((s: string) => void) | undefined>(undefined)
// (A copy of the conversation up to the end of one of the person's turns, where one can be started.)
const ForkAtOf = createContext<{ go: (e: ConvoEntry) => void; can: (e: ConvoEntry) => boolean } | undefined>(undefined)
// (Claude Code in-place rewind to before a user message.)
const RewindAtOf = createContext<{ idle: boolean; go: (e: ConvoEntry, text: string) => void; panel?: boolean } | undefined>(undefined)
type ExpandLevel = 0 | 1 | 2
const OpenAllOf = createContext<ExpandLevel>(0)
const ConvoActiveOf = createContext<boolean>(true)
const ClaudeBangOf = createContext<boolean>(false)

// A file a step acted on: its whole path, and what can be done with it.
// (acts: only what can be done, the path being said beside it already.)
// What can be done with a file a panel shows, as icons on its head row:
// copy its path, look at it, show it in the file panel, download it.
function FileHeadTools({ path, onCopy, omitPreview = false }: { path: string; onCopy: (s: string) => void; omitPreview?: boolean }) {
  const acts = useContext(FileActsOf)
  const full = fullPath(path)
  const tool = (label: string, onClick: () => void, icon: ReactNode) => (
    <button type="button" className="icon-btn" onClick={onClick} aria-label={label} title={label}>
      {icon}
    </button>
  )
  return (
    <span className="convo-file-tools">
      {tool(t('convo.path.copy'), () => onCopy(full ?? path), <Copy size={15} />)}
      {!omitPreview && acts && full && previewable(full) && tool(t(IMAGE_EXT.test(full) ? 'convo.path.view' : 'preview.item'), () => acts.view(full), <Eye size={15} />)}
      {acts && full && tool(t('convo.path.reveal'), () => acts.reveal(full), <FolderOpen size={15} />)}
      {acts && full && tool(t('convo.path.download'), () => acts.download(full), <Download size={15} />)}
    </span>
  )
}

// The file a step read or changed, opened (11-14: its whole path again
// under the line that names it, and four words to press in a row): its
// name and folder, its tools as the panels' icons; a picture, as a picture.
function FileCard({ path, onCopy }: { path: string; onCopy: (s: string) => void }) {
  const acts = useContext(FileActsOf)
  const full = fullPath(path)
  const whole = full ?? path
  const name = baseName(whole)
  const dir = whole.slice(0, whole.length - name.length).replace(/\/$/, '') || '/'
  const pic = !!full && !!acts?.thumb && IMAGE_EXT.test(full)
  return (
    <div className="convo-file-card">
      {pic && <PicGrid paths={[full!]} thumb={acts!.thumb!} onOpen={(p) => acts!.view(p)} />}
      <div className="convo-file-card-row">
        <FileTypeIcon name={name} />
        <span className="convo-file-card-text" title={whole}>
          <span className="convo-file-card-name">{name}</span>
          <span className="convo-file-card-dir">{shortPath(dir)}</span>
        </span>
        <FileHeadTools path={path} onCopy={onCopy} />
      </div>
    </div>
  )
}
// (Claude Code's subagents' ids; a Codex's, its thread's UUID.)
const isSubId = (id: string) => /^[a-z0-9]{6,40}$/.test(id) || /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/.test(id)

// A subagent's own conversation, beside the thread (over it, where narrow),
// read only: what it was asked, what it did and answered. Read when shown;
// again while it is known to go on. One sent off by it opens here in turn
// (back: to the one that sent it).
function SubPanel({ of, sub, parentAgent, depth, ancestors, live, nav, onOpen, onBack, onClose, active, copy, renderAsk }: { of: string; sub: Sub; parentAgent?: string; depth: number; ancestors?: readonly string[]; live: (agent: string) => boolean; nav?: WorkNav; onOpen: (s: Sub) => void; onBack: () => void; onClose: () => void; active: boolean; copy: (s: string) => void; renderAsk?: (agentId: string, extra?: readonly ConvoPermissionRequest[]) => ReactNode }) {
  const [sessionId, pane = ''] = of.split(' ')
  const isCli = !!sub.cli
  const effAgent = isCli ? sub.cli : parentAgent
  const cliNestedHint = isCli ? t('sub.cliNestedReadOnly') : undefined
  // (Of one sent off by the session's agent, as its running list says; of
  // one sent off by a subagent, while its log keeps growing.)
  const told = depth === 1 && live(sub.agent)
  const c = useSubConvo(sessionId, pane, sub.agent, told, active, depth > 1, sub.cli)
  const going = depth === 1 ? told : c.growing
  const parentPeer = useContext(PeerCtx)
  const subPeerCtx = useMemo(() => {
    const subLive = going && !c.failed && !!c.peers
    return {
      peers: resolveSubPeers({
        going,
        subFailed: c.failed,
        subPeers: c.peers,
        parentPeers: parentPeer.peers,
        parentOkAt: parentPeer.okAt ?? 0,
        parentFailing: !!parentPeer.failing,
      }),
      peerTitles: parentPeer.peerTitles,
      okAt: subLive ? undefined : parentPeer.okAt,
      failing: subLive ? false : parentPeer.failing,
      onOpenPeer: parentPeer.onOpenPeer,
    }
  }, [going, c.failed, c.peers, parentPeer.peers, parentPeer.peerTitles, parentPeer.okAt, parentPeer.failing, parentPeer.onOpenPeer])
  const panel = useRef<HTMLElement>(null)
  const [opened, setOpened] = useState<Record<string, boolean>>({})
  const toggle = useCallback((key: string, open: boolean) => setOpened((o) => ({ ...o, [key]: open })), [])
  // What it handed back is its answer, shown as one, not a step among the steps.
  const { steps, report } = useMemo(() => subReport(c.entries), [c.entries])
  const list = useMemo(() => items(steps, going, going, { agent: effAgent || 'claude' }), [steps, going, effAgent])
  const subPanelSummaryCtx = useMemo(() => ({ running: c.running, scanOf: undefined, scope: `${of}:${sub.agent}` }), [c.running, of, sub.agent])
  const ancestorsKey = (ancestors ?? []).join('\0')
  const subConvoLinkCtx = useMemo(
    () => (isCli || !onOpen ? undefined : { openSub: onOpen, selfId: sub.agent.toLowerCase(), ancestorIds: ancestors }),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [isCli, onOpen, sub.agent, ancestorsKey],
  )
  // (How it stands now, while it goes on: read off its log with the others': subscan.ts — native Claude subagents only.)
  const scanned = useSubScan(active && !isCli ? of : undefined, going, true).find((a) => a.id === sub.agent)
  useTick(going) // (its time said goes on)
  // While it goes on: shown at its latest, and kept there as it goes, unless
  // the person has scrolled up to read (then left where they are). 11-13:
  // before, it opened at its top — a long task's words over the whole of a
  // phone's screen — and what it did next came in out of sight.
  const body = useRef<HTMLDivElement>(null)
  const follow = useRef(going)
  const onScroll = () => {
    const el = body.current
    if (el) follow.current = el.scrollHeight - el.scrollTop - el.clientHeight < 48
  }
  useLayoutEffect(() => {
    const el = body.current
    if (el && going && follow.current) el.scrollTop = el.scrollHeight
  }, [list, going, report])
  // (What is drawn after — a line opened, a time said, a picture — grows it under the latest: kept to it.)
  useEffect(() => {
    const el = body.current
    if (!el || !going) return
    const keep = () => {
      if (follow.current) el.scrollTop = el.scrollHeight
    }
    const mo = new MutationObserver(keep)
    mo.observe(el, { childList: true, subtree: true, characterData: true })
    const ro = new ResizeObserver(keep)
    ro.observe(el)
    return () => {
      mo.disconnect()
      ro.disconnect()
    }
  }, [going])
  useEffect(() => {
    const prev = document.activeElement as HTMLElement | null
    panel.current?.focus({ preventScroll: true })
    return () => {
      if (prev?.isConnected) prev.focus({ preventScroll: true })
    }
  }, [])
  useEffect(() => {
    if (!active) return
    const onKey = (e: KeyboardEvent) => {
      const el = e.target as HTMLElement | null
      if (e.key !== 'Escape' || (el && (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA') && !el.classList.contains('xterm-helper-textarea'))) return
      if (modalShown('[aria-modal="true"], [role="menu"]')) return
      e.preventDefault()
      e.stopPropagation()
      if (depth > 1) onBack()
      else onClose()
    }
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  }, [onBack, onClose, active, depth])
  const cliEyebrow = isCli ? t('sub.cliReadOnly', { cli: agentName(sub.cli) }) : ''
  const cliSince = isCli && sub.since ? since(new Date(sub.since).toISOString()) : ''
  const kindLabel = formatWorkPanelKindLabel(isCli ? cliEyebrow : t('sub.kind'), nav, t)
  const modelLabel = !isCli && scanned?.model ? shortModelName(scanned.model) : ''
  const stateLabel =
    going || report || isCli
      ? going
        ? [t('sub.going'), isCli ? cliSince : since(scanned?.ts), isCli ? '' : scanTokens(scanned)].filter(Boolean).join(t('convo.sep'))
        : isCli
          ? t('sub.cliEnded')
          : t('sub.handedBack')
      : ''
  const subMeta = [kindLabel, modelLabel, stateLabel].filter(Boolean).join(' · ')
  return (
    <aside className={'convo-panel convo-sub' + (isCli ? ' is-cli' : '')} data-bg-cli={sub.cli || undefined} aria-label={t('sub.title')} tabIndex={-1} ref={panel}>
      <ReadOnlyPanelHead
        icon={effAgent && agentMark(effAgent) ? <AgentIcon program={effAgent} size={16} bare /> : isCli ? <AgentIcon program={sub.cli} size={16} bare /> : undefined}
        title={sub.title || t('sub.title')}
        subtitle={subMeta}
        nav={nav}
        onBack={depth > 1 ? onBack : undefined}
        onRefresh={c.read}
        refreshing={c.loading}
        refreshLabel={t('sub.refresh')}
        onClose={onClose}
      />
      {going && scanNow(scanned) && <p className="convo-sub-now" title={scanNow(scanned)}>{scanNow(scanned)}</p>}
      <div className="convo-scroll" ref={body} onScroll={onScroll}>
        <div className="convo-col convo-sub-body">
          {c.older && (
            <p className="convo-older">
              {c.olderCut ? (
                t('convo.olderCut')
              ) : (
                <button type="button" className="link-btn" onClick={c.readOlder} disabled={c.loading}>
                  {t('sub.older')}
                </button>
              )}
            </p>
          )}
          {c.failed && <LoadErrorLine onRetry={c.read} />}
          {!c.failed && !c.loading && list.length === 0 && <p className="convo-older">{t('sub.empty')}</p>}
          <PeerCtx.Provider value={subPeerCtx}>
          <OpenSub.Provider value={isCli ? undefined : onOpen}>
            <ConvoLinkOpenContext.Provider value={subConvoLinkCtx}>
            <SubSummaryCtx.Provider value={subPanelSummaryCtx}>
            <WorkStepCtx.Provider value={{ scope: `${of}:${sub.agent}`, agent: effAgent || 'claude' }}>
            <SubReadOnlyHint.Provider value={cliNestedHint}>
            <WordsAsWritten.Provider value={true}>
            {list.map((it) => (
              <ListItem key={itemKey(it)} it={it} copy={copy} open={it.kind === 'work' ? !!opened[it.key] : false} onToggle={toggle} onShow={undefined} />
            ))}
            </WordsAsWritten.Provider>
            {report && (
              <section className="convo-sub-report" aria-label={t('sub.report')}>
                <h3 className="convo-sub-report-head">{t('sub.report')}</h3>
                <div className="convo-md">
                  <Markdown text={report.text} onCopyCode={copy} copyLabel={t('common.copy')} />
                </div>
                {report.cut && <p className="convo-older">{t('sub.reportCut')}</p>}
              </section>
            )}
            </SubReadOnlyHint.Provider>
            </WorkStepCtx.Provider>
            </SubSummaryCtx.Provider>
            </ConvoLinkOpenContext.Provider>
          </OpenSub.Provider>
          </PeerCtx.Provider>
        </div>
      </div>
      {(() => {
        const subAsk = !isCli ? renderAsk?.(sub.agent, c.permissionRequests) : null
        return subAsk ? <div className="convo-sub-ask">{subAsk}</div> : null
      })()}
      {going && c.running.length > 0 && (
        <div className="convo-sub-foot">
          <RunningWork agent={effAgent} items={c.running} openSub={isCli ? undefined : onOpen} readOnlySubHint={cliNestedHint} />
        </div>
      )}
    </aside>
  )
}

// A subagent's log: its steps, without the call it ended with; and what that
// handed back. Only where it did end with it: taken up again since, it is a step
// like any, not this one's answer yet.
function subReport(entries: ConvoEntry[]): { steps: ConvoEntry[]; report?: { text: string; cut?: boolean } } {
  const said = (e: ConvoEntry) => e.role === 'user' || (e.role === 'assistant' && e.parts.some((p) => p.kind !== 'thinking' || p.text?.trim()))
  const hasReport = (e: ConvoEntry) => e.role === 'assistant' && e.parts.some((p) => p.tool?.report)
  let at = entries.length - 1
  while (at >= 0 && !said(entries[at])) at--
  const e = entries[at]
  if (!e || !hasReport(e) || e.parts[e.parts.length - 1].tool?.report === undefined) return { steps: entries }
  const last = e.parts[e.parts.length - 1].tool!
  const parts = e.parts.slice(0, -1)
  return { steps: [...entries.slice(0, at), ...(parts.length ? [{ ...e, parts }] : []), ...entries.slice(at + 1)], report: { text: last.report!, cut: last.report_cut } }
}

function LoadErrorLine({ onRetry }: { onRetry: () => void }) {
  return (
    <p className="convo-older">
      {t('sub.failed')}{' '}
      <button type="button" className="link-btn" onClick={onRetry}>
        {t('common.retry')}
      </button>
    </p>
  )
}

// When a usage limit resets, in the page's time: the day too, when not today.
function resetsAt(sec: number): string {
  const d = new Date(sec * 1000)
  const time = hhmm(d)
  return d.toDateString() === new Date().toDateString() ? time : d.toLocaleDateString(getLang(), { month: 'short', day: 'numeric' }) + ' ' + time
}

// Composed empty / status state inside the conversation canvas (agent mark,
// short heading, one-line help, optional diagnostics link, and secondary
// switch-to-terminal outline button only where it helps).
function ConvoEmptyState({
  icon,
  title,
  body,
  statusRole,
  extra,
  primaryAction,
  action,
  pending,
}: {
  icon: ReactNode
  title: string
  body?: string
  statusRole?: boolean
  extra?: ReactNode
  primaryAction?: { label: string; onClick: () => void; disabled?: boolean; icon?: ReactNode }
  action?: { label: string; onClick: () => void }
  pending?: ReactNode
}) {
  return (
    <div className={'convo-state' + (pending ? ' has-pending' : '')}>
      <div className="convo-state-body">
        <div className="convo-state-icon" aria-hidden="true">
          {icon}
        </div>
        <h2 className="convo-state-title" role={statusRole && !body ? 'status' : undefined}>
          {title}
        </h2>
        {body && (
          <p className="convo-state-desc" role={statusRole ? 'status' : undefined}>
            {body}
          </p>
        )}
        {extra}
        {(primaryAction || action) && (
          <div className="convo-state-actions">
            {primaryAction && (
              <button
                type="button"
                className="btn btn-primary convo-state-action"
                disabled={primaryAction.disabled}
                onClick={primaryAction.onClick}
              >
                {primaryAction.icon}
                <span>{primaryAction.label}</span>
              </button>
            )}
            {action && (
              <button type="button" className="btn convo-state-action" onClick={action.onClick}>
                <SquareTerminal size={15} strokeWidth={1.75} aria-hidden="true" />
                <span>{action.label}</span>
              </button>
            )}
          </div>
        )}
      </div>
      {pending && <div className="convo-state-pending">{pending}</div>}
    </div>
  )
}

// What is known of a message sent that has not turned up in the log, where
// anything is: it went to a subagent; its words are still in the box (Enter
// for it here is the person's own); or only that the conversation has not
// caught up, the terminal a tap away. Nothing else is said: not seeing it in
// the log says nothing of whether it arrived.
const SENT_NOTE_MSG = {
  enter_gone: { k: 'convo.missing.enterGone' as const, r: 'status' as const },
  enter_failed: { k: 'convo.missing.enterFailed' as const, r: 'alert' as const },
  withdraw_modified: { k: 'convo.missing.withdrawModified' as const, r: 'alert' as const },
  withdraw_gone: { k: 'convo.missing.withdrawGone' as const, r: 'status' as const },
  withdraw_failed: { k: 'convo.missing.withdrawFailed' as const, r: 'alert' as const },
}

function SentNote({ p, working, reconnecting, exited, unqueuedCount, onEnter, onWithdrawDraft, onResend, onShowTerminal }: { p: ConvoPending; working?: boolean; reconnecting?: boolean; exited?: boolean; unqueuedCount?: number; onEnter?: () => Promise<boolean>; onWithdrawDraft?: () => Promise<WithdrawDraftResult>; onResend?: () => void; onShowTerminal: () => void }) {
  const [busy, setBusy] = useState<'' | 'enter' | 'withdraw'>('')
  const [note, setNote] = useState<'' | keyof typeof SENT_NOTE_MSG>('')
  const went = wentOf(p)
  if (p.unknownResult)
    return (
      <div className="convo-missing" role="alert">
        <p>{t('convo.pending.unknownResult')}</p>
        <button type="button" className="link-btn" onClick={onShowTerminal}>{t('convo.pending.viewLive')}</button>
      </div>
    )
  if (went)
    return (
      <div className="convo-missing">
        <p>{t('convo.missing.went', { name: went.description || went.type || went.agent })}</p>
        {onResend && <button type="button" className="btn btn-ghost convo-missing-enter" onClick={onResend}>{t('convo.missing.resend')}</button>}
      </div>
    )
  if (p.state === 'stuck') {
    const batchN = p.unqueued && (unqueuedCount ?? 0) > 1 ? unqueuedCount! : 0
    const showWithdraw = !!onWithdrawDraft && batchN <= 1
    const runEnter = () => {
      setBusy('enter'); setNote('')
      onEnter!().then((ok) => { setBusy(''); setNote(ok ? '' : 'enter_gone') }, () => { setBusy(''); setNote('enter_failed') })
    }
    const runWithdraw = () => {
      setBusy('withdraw'); setNote('')
      onWithdrawDraft!().then(
        (res) => { setBusy(''); setNote(res === 'ok' ? '' : (`withdraw_${res}` as keyof typeof SENT_NOTE_MSG)) },
        () => { setBusy(''); setNote('withdraw_failed') },
      )
    }
    const noteMsg = note ? SENT_NOTE_MSG[note] : null
    return (
      <div className="convo-missing">
        <p>{batchN > 1 ? t('convo.missing.unqueuedMany', { n: batchN }) : t(p.unqueued ? 'convo.missing.unqueued' : onEnter ? 'convo.missing.waitingEnter' : 'convo.stuck')}</p>
        {(onEnter || showWithdraw) && (
          <div style={{ display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: '6px 8px', marginTop: '4px' }}>
            {onEnter && (
              <button type="button" className="btn btn-ghost convo-missing-enter" disabled={busy !== ''} onClick={runEnter}>
                {busy === 'enter' ? t('convo.missing.entering') : batchN > 1 ? t('convo.missing.enterMany', { n: batchN }) : t('convo.missing.enter')}
              </button>
            )}
            {showWithdraw && (
              <button type="button" className="btn btn-ghost convo-missing-withdraw" disabled={busy !== ''} onClick={runWithdraw}>
                {busy === 'withdraw' ? t('convo.missing.withdrawing') : t('convo.missing.withdrawDraft')}
              </button>
            )}
          </div>
        )}
        {noteMsg && <p role={noteMsg.r}>{t(noteMsg.k)}</p>}
        <button type="button" className="link-btn" onClick={onShowTerminal}>{t('convo.pending.viewLive')}</button>
      </div>
    )
  }
  if (reconnecting)
    return (
      <div className="convo-missing" role="alert">
        <p>{t('convo.pending.reconnectingNote')}</p>
        <button type="button" className="link-btn" onClick={onShowTerminal}>{t('convo.pending.viewLive')}</button>
      </div>
    )
  if (exited)
    return (
      <div className="convo-missing" role="alert">
        <p>{t('convo.pending.exitedNote')}</p>
        <button type="button" className="link-btn" onClick={onShowTerminal}>{t('convo.pending.viewLive')}</button>
      </div>
    )
  if (p.queued && !working)
    return (
      <div className="convo-missing">
        <p>{t(p.quiet ? 'convo.notCaughtUp' : 'convo.queuedAfter')}</p>
        {p.quiet && <button type="button" className="link-btn" onClick={onShowTerminal}>{t('convo.pending.viewLive')}</button>}
      </div>
    )
  if (p.quiet && !p.opened && !working)
    return (
      <div className="convo-missing">
        <p>{t('convo.notCaughtUp')}</p>
        <button type="button" className="link-btn" onClick={onShowTerminal}>{t('convo.pending.viewLive')}</button>
      </div>
    )
  return null
}

const noShow = () => {}
// (An item where it is: what the agent writes is the same text written
// and, its turn over, its answer.)
const placeKey = (it: Item) => itemKey(it).replace(/^[xa](?=\d)/, 'p')

// An item noted in view, where it was (see note).
type Anchor = { key: string; top: number; fromEnd: number; last: string }

// Where each conversation was left, for this page's life: as many as are
// kept to be shown at once (conversation.ts), the latest last.
type Place = { gen: number; stuck: boolean; anchors: Anchor[]; noted: Item[]; opened: Record<string, boolean>; allOpen: ExpandLevel; unfolded: Record<string, boolean>; visibleTailCount?: number; pinnedFloorKey?: string | null }
const CONVO_OPEN_ALL_KEY = 'corral.convo.allOpen'
const CONVO_EXPAND_LEVEL_KEY = 'corral.convo.expandLevel'
function readExpandMap(): Record<string, ExpandLevel> {
  try {
    const raw = local.get(CONVO_EXPAND_LEVEL_KEY)
    if (!raw) return {}
    const parsed = JSON.parse(raw) as Record<string, unknown>
    const out: Record<string, ExpandLevel> = {}
    for (const [k, v] of Object.entries(parsed)) {
      if (v === 1 || v === 2) out[k] = v
    }
    return out
  } catch {
    return {}
  }
}
function keptExpandLevel(of?: string): ExpandLevel {
  if (!of) return 0
  const m = readExpandMap()
  if (m[of] === 1 || m[of] === 2) return m[of]
  return keptNames(CONVO_OPEN_ALL_KEY).includes(of) ? 1 : 0
}
function keepExpandLevel(of: string | undefined, level: ExpandLevel) {
  if (!of) return
  const m = readExpandMap()
  delete m[of]
  if (level === 1 || level === 2) m[of] = level
  const entries = Object.entries(m).slice(-100)
  local.set(CONVO_EXPAND_LEVEL_KEY, JSON.stringify(Object.fromEntries(entries)))
  // Keep legacy key clear for this conversation so level 0 overrides old true.
  const prev = keptNames(CONVO_OPEN_ALL_KEY).filter((x) => x !== of)
  keepNames(CONVO_OPEN_ALL_KEY, prev.slice(-100))
}

const places = new Map<string, Place>()
function keepAt(of: string, p: Place) {
  places.delete(of)
  places.set(of, p)
  while (places.size > 40) places.delete(places.keys().next().value!) // (as many as the agents' page keeps drawn: 20 tabs, each of two)
}

// Where an item begins in the log (its first entry's seq). (A key's seq with
// its sign: a log read from its end numbers what is before that end below
// zero — "x-151.0" is of -151, not 151; read as 151 the line of what is new
// went to the top of a long log's conversation on every coming back, 11-05.)
const startSeq = (it: Item): number => (it.kind === 'gone' ? it.entries[0].seq : 'e' in it ? it.e.seq : Number(/-?\d+/.exec(it.key)?.[0] ?? 0))

// What was read of each conversation, for this page's life: the last entry
// seen at its end (of that reading of its log).
// (at: when it was last seen at its end, ms — read on since, or looked at again with nothing new.)
const reads = new Map<string, { gen: number; seq: number; at: number }>()
// (When each was last read at its end as it was left: see keepPlace.)
const leftRead = new Map<string, number>()
function readUpTo(of: string, gen: number, seq: number) {
  const was = reads.get(of)
  const at = Date.now()
  if (was && was.gen === gen && was.seq >= seq) return void (was.at = at)
  reads.delete(of)
  reads.set(of, { gen, seq, at })
  while (reads.size > 50) reads.delete(reads.keys().next().value!)
}

// How the tool calls opened by hand are shown (by call id), the latest last.
const toolShown = new Map<string, { open: boolean; full: boolean }>()
function keepShown(id: string | undefined, v: { open: boolean; full: boolean }) {
  if (!id) return
  toolShown.delete(id)
  if (v.open || v.full) toolShown.set(id, v)
  while (toolShown.size > 500) toolShown.delete(toolShown.keys().next().value!)
}

// (Keys typed there are for what is typed in: a box, the terminal.)
const editable = (t: EventTarget | null) => t instanceof HTMLElement && (t.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(t.tagName) || !!t.closest('.xterm'))

// What a rewind took back: a line saying so, what it was behind a tap (as
// it showed, faded: the agent no longer has it).
function Gone({ it, copy }: { it: Extract<Item, { kind: 'gone' }>; copy: (s: string) => void }) {
  const [open, setOpen] = useState(false)
  const [opened, setOpened] = useState<Record<string, boolean>>({})
  const toggle = useCallback((key: string, o: boolean) => setOpened((m) => ({ ...m, [key]: o })), [])
  const claudeBang = useContext(ClaudeBangOf)
  // (Shown as they showed: as entries not taken back, or they would fold into this line again.)
  const inner = useMemo(() => (open ? items(it.entries.map((e) => ({ ...e, gone: false })), false, false, { claudeBang }) : []), [open, it.entries, claudeBang])
  const said = it.entries.filter((e) => e.role === 'user').length
  return (
    <div className="convo-gone">
      <button type="button" className="convo-work-head convo-gone-head" aria-expanded={open} onClick={() => setOpen(!open)}>
        <ChevronRight size={16} strokeWidth={1.75} className="convo-chev" aria-hidden="true" />
        <span className="convo-work-text">{t(said === 1 ? 'convo.gone.saidOne' : said ? 'convo.gone.said' : 'convo.gone.plain', { n: said })}</span>
      </button>
      {open && (
        <div className="convo-gone-body">
          {inner.map((x) => (
            <ListItem key={itemKey(x)} it={x} copy={copy} open={!!opened[itemKey(x)]} onToggle={toggle} onShow={undefined} />
          ))}
        </div>
      )}
    </div>
  )
}
// (Claude Code's own words that it was stopped, in the person's language.)
const noteText = (e: ConvoEntry) => {
  const n = e.parts[0]?.noted
  if (n) {
    const list = n.paths.map(shortPath).join(t('convo.noted.sep'))
    return t(`convo.noted.${n.kind}` as I18nKey, { s: n.more ? list + t('convo.noted.more', { n: n.more }) : list })
  }
  const s = e.parts.map((p) => p.text).join(' ')
  if (s === '[Request interrupted by user]') return t('convo.interrupted')
  if (s === '[Request interrupted by user for tool use]') return t('convo.interruptedTool')
  return s
}

function clockMs(ms: number): string {
  return ms ? hhmm(new Date(ms)) : '—'
}

function clock(ts?: string): string {
  if (!ts) return ''
  const d = new Date(ts)
  if (isNaN(d.getTime())) return ''
  return hhmm(d)
}

// The pictures' paths written in a message's words: absolute or under the
// home folder, of a kind a picture is looked at as, at most a few.
// (The shortest that ends a picture's name and then a word's end: "/a.png，再看/b.png"
// is /a.png and words after it, not one path of both — review 3374eba.)
const PICTURE_PATH = /(?:^|[\s"'(（「])((?:\/(?!\/)|~\/)[^\s"'()（）「」<>]{1,1000}?\.(?:png|jpe?g|gif|webp))(?=$|[\s"'),.;:!?，。；：！？）」])/gi
// A picture put up from Corral: its name made up on upload (a time, a few
// letters) — told as "图片 1", not as its path (11-05).
const UPLOADED = /\/\.cache\/corral\/uploads\/[^/]+$/
const baseOf = (p: string) => p.slice(p.lastIndexOf('/') + 1)

// Inline/standalone picture chip with desktop hover thumbnail popover.
export function PicChip({ path, said, inline, thumb, onOpen }: { path: string; said: string; inline?: boolean; thumb?: (p: string, signal: AbortSignal) => Promise<Blob>; onOpen: (p: string) => void }) {
  const btnRef = useRef<HTMLButtonElement>(null)
  const [tipRect, setTipRect] = useState<{ top: number; bottom: number; left: number; right: number } | null>(null)
  const [blob, setBlob] = useState<Blob | null>(null)
  const [gone, setGone] = useState(false)
  const timer = useRef<number | null>(null)
  const url = useObjectURL(blob)

  const clearTip = useCallback(() => {
    if (timer.current !== null) {
      window.clearTimeout(timer.current)
      timer.current = null
    }
    setTipRect(null)
  }, [])

  useEffect(() => {
    if (!tipRect) return
    const onScroll = (e: Event) => {
      if (shouldCloseOnScroll(e.target, btnRef.current)) clearTip()
    }
    window.addEventListener('scroll', onScroll, true)
    return () => window.removeEventListener('scroll', onScroll, true)
  }, [tipRect, clearTip])

  useEffect(() => {
    return () => {
      if (timer.current !== null) window.clearTimeout(timer.current)
    }
  }, [])

  useEffect(() => {
    if (!tipRect || !thumb || blob || gone) return
    const ctl = new AbortController()
    thumb(path, ctl.signal).then(
      (b) => !ctl.signal.aborted && setBlob(b),
      () => !ctl.signal.aborted && setGone(true),
    )
    return () => ctl.abort()
  }, [tipRect, thumb, path, blob, gone])

  const pop = tipRect && (() => {
    const vw = typeof window !== 'undefined' ? window.innerWidth : 1280
    const vh = typeof window !== 'undefined' ? window.innerHeight : 800
    const cardW = 296
    const center = (tipRect.left + tipRect.right) / 2
    const left = Math.min(Math.max(8, Math.round(center - cardW / 2)), Math.max(8, vw - cardW - 8))
    const showAbove = tipRect.top >= 256 || tipRect.top >= vh - tipRect.bottom
    const posStyle = showAbove ? { left, bottom: Math.max(8, vh - tipRect.top + 8) } : { left, top: Math.min(vh - 80, tipRect.bottom + 8) }
    const name = baseOf(path)
    return createPortal(
      <div className="convo-pic-hover" role="tooltip" style={posStyle}>
        <div className="convo-pic-hover-frame">
          {url && !gone ? (
            <img src={url} alt="" decoding="async" className="convo-pic-hover-img" onError={() => setGone(true)} />
          ) : gone ? (
            <span className="convo-pic-hover-state"><ImageOff size={18} aria-hidden="true" /></span>
          ) : (
            <span className="convo-pic-hover-state"><Loader size={16} className="convo-running-spin" aria-hidden="true" /></span>
          )}
        </div>
        <div className="convo-pic-hover-cap">
          <span className="convo-pic-hover-said">{said}</span>
          {name && name !== said && <span className="convo-pic-hover-name">{name}</span>}
        </div>
      </div>,
      btnRef.current?.closest('.term-root') ?? document.body,
    )
  })()

  return (
    <>
      <button
        ref={btnRef}
        type="button"
        className={'convo-pic' + (inline ? ' is-inline' : '')}
        onClick={() => {
          clearTip()
          onOpen(path)
        }}
        onMouseEnter={(e) => {
          if (isCoarse() || !thumb) return
          const r = e.currentTarget.getBoundingClientRect()
          if (timer.current !== null) window.clearTimeout(timer.current)
          timer.current = window.setTimeout(() => {
            timer.current = null
            setTipRect({ top: r.top, bottom: r.bottom, left: r.left, right: r.right })
          }, 160)
        }}
        onMouseLeave={clearTip}
        title={thumb && !isCoarse() ? undefined : path}
      >
        <ImageIcon size={inline ? 13 : 14} aria-hidden="true" />
        <span>{said}</span>
      </button>
      {pop}
    </>
  )
}

// The person's words with the pictures they name in their places: each path
// a chip to look at it — one put up from here "图片 1", another by its file's
// name — the path whole in its title, the words copied as they were.
function withPictures(text: string, open: ((p: string) => void) | null, thumb?: (p: string, signal: AbortSignal) => Promise<Blob>): ReactNode {
  const parts: ReactNode[] = []
  const ups = [...text.matchAll(PICTURE_PATH)].map((m) => m[1]).filter((p, i, all) => UPLOADED.test(p) && all.indexOf(p) === i)
  let at = 0
  let k = 0
  for (const m of text.matchAll(PICTURE_PATH)) {
    const path = m[1]
    const start = m.index! + m[0].length - path.length
    if (start > at) parts.push(text.slice(at, start))
    const n = ups.indexOf(path)
    const said = n < 0 ? baseOf(path) : ups.length > 1 ? t('convo.picN', { n: n + 1 }) : t('convo.pic')
    parts.push(
      open ? (
        <PicChip key={k++} path={path} said={said} inline thumb={thumb} onOpen={open} />
      ) : (
        <span key={k++} className="convo-pic is-inline is-unknown" title={path}>
          <ImageIcon size={13} aria-hidden="true" />
          <span>{said}</span>
        </span>
      ),
    )
    at = start + path.length
  }
  if (at === 0) return text
  if (at < text.length) parts.push(text.slice(at))
  return parts
}

// A message's pictures, small, over its words (11-13: before, a chip each,
// "图片 1", its picture seen only once opened). One: its own shape, a fixed
// height (what comes in later moves nothing), as wide as its proportions say
// within bounds; two or more, tiles in a frame. Each asked of the host only
// once it is near the view — one at a time, as all pictures are (lookAt);
// one not there any more says so.
function PicGrid({ paths, thumb, onOpen }: { paths: (string | null)[]; thumb: (p: string, signal: AbortSignal) => Promise<Blob>; onOpen: (p: string) => void }) {
  const n = paths.length
  return (
    <div className={'convo-thumbs is-n' + Math.min(n, 4) + (n > 4 && n % 2 ? ' is-odd' : '')}>
      {paths.map((p, i) => (
        <PicTile key={i} path={p} n={i + 1} one={n === 1} thumb={thumb} onOpen={onOpen} />
      ))}
    </div>
  )
}

function PicTile({ path, n, one, thumb, onOpen }: { path: string | null; n: number; one: boolean; thumb: (p: string, signal: AbortSignal) => Promise<Blob>; onOpen: (p: string) => void }) {
  const ref = useRef<HTMLButtonElement>(null)
  const [near, setNear] = useState(false)
  const [blob, setBlob] = useState<Blob | null>(null)
  const [gone, setGone] = useState(false)
  const [ratio, setRatio] = useState(0)
  const url = useObjectURL(blob)
  useEffect(() => {
    const el = ref.current
    if (!el || !path || near) return
    const io = new IntersectionObserver((es) => es.some((x) => x.isIntersecting) && (setNear(true), io.disconnect()), { rootMargin: '300px 0px' })
    io.observe(el)
    return () => io.disconnect()
  }, [path, near])
  useEffect(() => {
    if (!near || !path || blob) return
    const ctl = new AbortController()
    thumb(path, ctl.signal).then(
      (b) => !ctl.signal.aborted && setBlob(b),
      () => !ctl.signal.aborted && setGone(true),
    )
    return () => ctl.abort()
  }, [near, path, blob, thumb])
  // (One alone: 180 high, as wide as its shape says, 96 to 320.)
  const width = one && ratio ? Math.round(Math.min(320, Math.max(96, 180 * Math.min(4, Math.max(0.25, ratio))))) : undefined
  const said = t('convo.picN', { n })
  return (
    <button
      ref={ref}
      type="button"
      className={'convo-thumb' + (gone ? ' is-gone' : '')}
      style={width ? { width } : undefined}
      disabled={!path}
      onClick={() => path && onOpen(path)}
      aria-label={gone ? t('convo.picGone', { name: said }) : said}
      title={path ? (gone ? t('convo.picGone', { name: path }) : path) : t('convo.picUnknown')}
    >
      {url && !gone ? (
        <img
          src={url}
          alt=""
          decoding="async"
          onLoad={(ev) => setRatio(ev.currentTarget.naturalWidth / Math.max(1, ev.currentTarget.naturalHeight))}
          onError={() => setGone(true)}
        />
      ) : (
        <span className="convo-thumb-mark" aria-hidden="true">
          {gone ? <ImageOff size={18} /> : <ImageIcon size={18} />}
        </span>
      )}
    </button>
  )
}

function shouldOpenTurnContextMenu(e: React.MouseEvent<HTMLElement>): boolean {
  if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return false
  if (e.defaultPrevented) return false
  if (typeof window !== 'undefined' && window.getSelection()?.toString().trim()) return false
  const tgt = e.target instanceof Element ? e.target : null
  if (tgt?.closest('a[href], input, textarea, [contenteditable="true"]')) return false
  return true
}

function buildMetaActItems({
  copy,
  fork,
  rewind,
}: {
  copy?: () => void
  fork?: () => void
  rewind?: { disabled: boolean; panel?: boolean; onSelect: () => void }
}): MenuItem[] {
  const rewindLabel = rewind?.panel ? t('rewind.openPanel') : t('rewind.at')
  const rewindHint = rewind
    ? rewind.panel
      ? rewind.disabled
        ? t('rewind.openPanelOnlyIdle')
        : t('rewind.openPanelHint')
      : rewind.disabled
        ? t('rewind.onlyIdle')
        : t('rewind.atHint')
    : ''
  return [
    copy ? { label: t('common.copy'), icon: <Copy size={16} />, onSelect: copy } : null,
    fork ? { label: t('fork.at'), icon: <GitBranch size={16} />, hint: t('fork.atHint'), onSelect: fork } : null,
    rewind ? { label: rewindLabel, icon: <RotateCcw size={16} />, hint: rewindHint, disabled: rewind.disabled, onSelect: rewind.onSelect } : null,
  ].filter(Boolean) as MenuItem[]
}

function BangUserTurn({ e, bang, canFork, onCopy, onDraft }: { e: ConvoEntry; bang: BangCardData; canFork?: boolean; onCopy: (s: string) => void; onDraft?: (text: string) => void }) {
  const text = e.parts
    .filter((p) => p.kind === 'text')
    .map((p) => p.text)
    .join('\n')
  const forkAt = useContext(ForkAtOf)
  const rewindAt = useContext(RewindAtOf)
  const [ctx, setCtx] = useState<{ anchor: DOMRect; el: HTMLElement | null } | null>(null)
  const allowFork = !!forkAt && !e.mid && !e.gone && !!e.id && (canFork !== undefined ? canFork : forkAt.can(e))
  const copyAct = text ? () => onCopy(text) : undefined
  const forkAct = allowFork ? () => forkAt.go(e) : undefined
  const rewindAct = rewindAt && !e.mid && !e.gone && e.id && text.trim() ? { disabled: !rewindAt.idle, panel: rewindAt.panel, onSelect: () => rewindAt.go(e, text) } : undefined
  const ctxItems = buildMetaActItems({ copy: copyAct, fork: forkAct, rewind: rewindAct })
  const metaActs = <MetaActs copy={copyAct} fork={forkAct} rewind={rewindAct} />
  return (
    <div
      onContextMenu={(ev) => {
        if (!ctxItems.length || !shouldOpenTurnContextMenu(ev)) return
        ev.preventDefault()
        setCtx({ anchor: new DOMRect(ev.clientX, ev.clientY, 0, 0), el: ev.currentTarget })
      }}
    >
      <ShellCommandCard
        cmd={bang.cmd}
        shell={bang.shell}
        running={bang.running}
        time={clock(e.ts)}
        mid={e.mid}
        truncated={e.parts.some((p) => p.truncated)}
        onCopy={onCopy}
        onDraftFix={onDraft}
        meta={
          <div className="convo-meta">
            {e.mid && <span>{t('convo.midSent')}</span>}
            {metaActs}
          </div>
        }
      />
      {ctx && ctxItems.length > 0 && (
        <MenuLayer
          label={t('common.more')}
          anchor={ctx.anchor}
          at="point"
          sheet={false}
          trigger={() => ctx.el}
          items={ctxItems}
          onClose={() => setCtx(null)}
        />
      )}
    </div>
  )
}

function PendingUserBubble({ p, meta, note }: { p: ConvoPending; meta: ReactNode; note: ReactNode }) {
  const acts = useContext(FileActsOf)
  const { picPaths, hasAnyPic, hasWords } = useMemo(() => {
    const out: string[] = []
    let any = false
    for (const m of p.text.matchAll(PICTURE_PATH)) {
      any = true
      if (m[1].startsWith('/') && !out.includes(m[1])) out.push(m[1])
    }
    return {
      picPaths: out,
      hasAnyPic: any,
      hasWords: any ? p.text.replace(PICTURE_PATH, '').trim() !== '' : true,
    }
  }, [p.text])
  const hasGrid = Boolean(acts?.thumb && picPaths.length > 0)
  const view = acts ? (path: string) => acts.view(path, picPaths.length ? picPaths : undefined) : null
  const body = useMemo(
    () => (hasAnyPic ? withPictures(p.text, view, acts?.thumb) : (p.shown ?? p.text)),
    [hasAnyPic, p.text, p.shown, acts, picPaths],
  )
  return (
    <div className={'convo-user convo-pending' + (p.state === 'sending' ? ' is-sending' : '')}>
      {hasGrid && <PicGrid paths={picPaths} thumb={acts!.thumb!} onOpen={(path) => acts!.view(path, picPaths)} />}
      {(hasWords || !hasGrid) && <div className="convo-user-text">{body}</div>}
      {meta}
      {note}
    </div>
  )
}

function UserTurn({ e, canFork, onCopy }: { e: ConvoEntry; canFork?: boolean; onCopy: (s: string) => void }) {
  const text = e.parts
    .filter((p) => p.kind === 'text')
    .map((p) => p.text)
    .join('\n')
  const pics = e.parts.filter((p) => p.kind === 'image')
  const images = pics.length
  // (Of the pictures, the ones whose file is told: each to be looked at, its session live.)
  const acts = useContext(FileActsOf)
  // (Each in its place, numbered by it; one whose file is not told, not to be
  // opened. And a picture's path written in its words — one sent from here
  // goes as its path, "/…/uploads/x.png look at this" — after them, each
  // once: 11-04.)
  // (No file told — sent while the agent worked, pasted in its terminal: the log's own copy, where there is one.)
  const told = acts ? pics.map((p) => (p.path && fullPath(p.path) ? p.path : p.from && acts.logPic ? acts.logPic(p.from) : null)) : []
  // (A path written in the words is a chip where it stands — withPictures —
  // not again under them: these are the pictures with no words of theirs.)
  const files = acts ? told : []
  // Shown small over the words, where the page can ask the host for them: the
  // pictures it came with, and those it names by their whole path (one put up
  // from here goes so) — each once, in order; gone through together in the viewer.
  const grid = useMemo(() => {
    if (!acts?.thumb) return null
    const out: (string | null)[] = []
    for (const f of files) if (!f || !out.includes(f)) out.push(f)
    for (const m of text.matchAll(PICTURE_PATH)) if (m[1].startsWith('/') && !out.includes(m[1])) out.push(m[1])
    return out.length ? out : null
  }, [acts, text, e.parts])
  const group = grid ? (grid.filter(Boolean) as string[]) : undefined
  const view = acts ? (p: string) => acts.view(p, group) : null
  const shown = useMemo(() => withPictures(text, view, acts?.thumb), [text, acts, grid])
  const any = files.some(Boolean)
  // (A shell command run with "!": in the terminal's letters, as typed.)
  const shell = /^! \S/.test(text)
  const forkAt = useContext(ForkAtOf)
  const rewindAt = useContext(RewindAtOf)
  // (A long one — a pasted command, a log — folded to its first lines, opened at a tap.)
  const written = useContext(WordsAsWritten) && !shell
  const parsedReview = useMemo(() => (!shell && !written ? parseReviewCommentsMessage(text) : null), [shell, written, text])
  // (A subagent's task, in its panel: what it was asked, a few lines of it —
  // what it does now is what is looked for there, most of all on a phone.)
  const long = written ? text.split('\n').length > 4 || text.length > 280 : text.split('\n').length > LONG_LINES || text.length > LONG_CHARS
  const [whole, setWhole] = useState(false)
  const [reviewOpen, setReviewOpen] = useState(false)
  const [ctx, setCtx] = useState<{ anchor: DOMRect; el: HTMLElement | null } | null>(null)
  const words = written ? <Markdown text={text} /> : shown
  const copyAct = text ? () => onCopy(text) : undefined
  const forkAct = forkAt && !e.mid && !e.gone && e.id && (canFork !== undefined ? canFork : forkAt.can(e)) ? () => forkAt.go(e) : undefined
  const rewindAct = rewindAt && !e.mid && !e.gone && !e.no_rewind && e.id && (text.trim() || images > 0) ? { disabled: !rewindAt.idle, panel: rewindAt.panel, onSelect: () => rewindAt.go(e, text) } : undefined
  const ctxItems = buildMetaActItems({ copy: copyAct, fork: forkAct, rewind: rewindAct })
  return (
    <div
      className={'convo-user' + (e.mid ? ' is-mid' : '')}
      onContextMenu={(ev) => {
        if (!ctxItems.length || !shouldOpenTurnContextMenu(ev)) return
        ev.preventDefault()
        setCtx({ anchor: new DOMRect(ev.clientX, ev.clientY, 0, 0), el: ev.currentTarget })
      }}
    >
      {grid && <PicGrid paths={grid} thumb={acts!.thumb!} onOpen={(p) => acts!.view(p, group)} />}
      {(text.trim() || !grid) && (
      <div className={'convo-user-text' + (shell ? ' is-shell' : '') + (written ? ' convo-md is-written' : '') + (parsedReview ? ' is-review-card' : '')}>
        {parsedReview ? (
          <div className="convo-review-card">
            <div className="convo-review-card-head">
              <span className="convo-review-card-title">
                <MessageSquare size={13} aria-hidden="true" />
                <span>{t('convo.reviewCardTitle', { n: parsedReview.commentCount, m: parsedReview.files.length })}</span>
              </span>
              <button
                type="button"
                className="link-btn convo-review-card-toggle"
                aria-expanded={reviewOpen}
                onClick={() => setReviewOpen((v) => !v)}
              >
                {t(reviewOpen ? 'convo.reviewCardHide' : 'convo.reviewCardShow')}
              </button>
            </div>
            <div className="convo-review-card-files">
              {parsedReview.files.map((f) => (
                <span key={f.path} className="convo-review-file-pill" title={f.path}>
                  {f.baseName} ({f.count})
                </span>
              ))}
            </div>
            {reviewOpen && <div className="convo-review-card-body">{shown}</div>}
          </div>
        ) : (
          <>
            {long && !whole ? <span className="convo-user-fold">{words}</span> : words}
            {long && (
              <button type="button" className="link-btn convo-user-more" aria-expanded={whole} onClick={() => setWhole(!whole)}>
                {t(whole ? 'convo.userLess' : 'convo.userMore')}
              </button>
            )}
          </>
        )}
        {images > 0 && !told.some(Boolean) && !/\[Image #\d+\]/.test(text) && <span className="convo-image">{t(images === 1 ? 'convo.images1' : 'convo.images', { n: images })}</span>}
        {any && !grid && (
          <span className="convo-pics">
            {files.map((f, i) => {
              const said = files.length > 1 ? t('convo.picN', { n: i + 1 }) : t('convo.pic')
              return f ? (
                <PicChip key={i} path={f} said={said} thumb={acts?.thumb} onOpen={(p) => acts!.view(p)} />
              ) : (
                <span key={i} className="convo-pic is-unknown" title={t('convo.picUnknown')}>
                  <ImageIcon size={14} aria-hidden="true" />
                  <span>{said}</span>
                </span>
              )
            })}
          </span>
        )}
        {e.parts.some((p) => p.truncated) && <p className="convo-cut">{t('convo.cut')}</p>}
      </div>
      )}
      <div className="convo-meta">
        {e.mid && <span>{t('convo.midSent')}</span>}
        <span>{clock(e.ts)}</span>
        <MetaActs copy={copyAct} fork={forkAct} rewind={rewindAct} />
      </div>
      {ctx && ctxItems.length > 0 && (
        <MenuLayer
          label={t('common.more')}
          anchor={ctx.anchor}
          at="point"
          sheet={false}
          trigger={() => ctx.el}
          items={ctxItems}
          onClose={() => setCtx(null)}
        />
      )}
    </div>
  )
}

// What can be done with a message, after its time: words where a pointer
// hovers (shown as it does, see terminal.css); behind a "···" on a touch
// screen, so they take no line of their own under every message.
function MetaActs({ copy, fork, rewind }: { copy?: () => void; fork?: () => void; rewind?: { disabled: boolean; panel?: boolean; onSelect: () => void } }) {
  if (!copy && !fork && !rewind) return null
  const rewindLabel = rewind?.panel ? t('rewind.openPanel') : t('rewind.at')
  const rewindHint = rewind
    ? rewind.panel
      ? rewind.disabled
        ? t('rewind.openPanelOnlyIdle')
        : t('rewind.openPanelHint')
      : rewind.disabled
        ? t('rewind.onlyIdle')
        : t('rewind.atHint')
    : ''
  return (
    <>
      <span className="convo-meta-acts">
        {copy && (
          <button type="button" className="link-btn" onClick={copy}>
            {t('common.copy')}
          </button>
        )}
        {fork && (
          <button type="button" className="link-btn" onClick={fork} title={t('fork.atHint')}>
            {t('fork.at')}
          </button>
        )}
        {rewind && (
          <button
            type="button"
            className="link-btn"
            aria-disabled={rewind.disabled || undefined}
            title={rewindHint}
            onClick={() => {
              if (!rewind.disabled) rewind.onSelect()
            }}
          >
            {rewindLabel}
          </button>
        )}
      </span>
      <Menu
        label={t('common.more')}
        items={() => buildMetaActItems({ copy, fork, rewind })}
        button={(open, toggle) => (
          <button type="button" className="convo-meta-more" aria-expanded={open} aria-haspopup="menu" onClick={toggle} aria-label={t('common.more')}>
            <MoreHorizontal size={16} aria-hidden="true" />
          </button>
        )}
      />
    </>
  )
}

// The agent's answer: its text, what the turn changed, copy and when.

function ApiErrorCard({ err, onCopy }: { err: ParsedApiError; onCopy: (s: string) => void }) {
  const [showRaw, setShowRaw] = useState(false)
  const agySwitch = useContext(AgySwitchCtx)
  const showAgySwitch = Boolean(agySwitch && isAgyQuotaLimitApiError(err))
  return (
    <div className="convo-api-err" role="alert">
      <div className="convo-api-err-head">
        <TriangleAlert size={16} aria-hidden="true" />
        <span>{t('convo.apiErr.title')}</span>
        {err.status && <span className="convo-api-err-code">{err.status}</span>}
        {err.operation && <span className="convo-api-err-op">{err.operation}</span>}
      </div>
      <p className="convo-api-err-msg">{err.headline}</p>
      {err.requestIds.length > 0 && (
        <div className="convo-api-err-ids">
          <span>{t('convo.apiErr.reqIds')}:</span>
          {err.requestIds.map((id) => (
            <button key={id} type="button" className="convo-api-err-id" title={t('convo.apiErr.copyId')} onClick={() => onCopy(id)}>
              {id}
            </button>
          ))}
        </div>
      )}
      <div className="convo-api-err-foot">
        {showAgySwitch && agySwitch && (
          <button
            type="button"
            className="convo-trouble-switch-btn"
            onClick={() =>
              openAgyAccountSwitchModal({
                hostId: agySwitch.hostId,
                hostName: agySwitch.hostName,
                currentAgySid: agySwitch.agySid,
              })
            }
          >
            <ArrowLeftRight size={12} aria-hidden="true" />
            <span>{t('agySwitch.switchAction')}</span>
          </button>
        )}
        <button type="button" className="link-btn" aria-expanded={showRaw} onClick={() => setShowRaw((v) => !v)}>
          {t(showRaw ? 'convo.apiErr.hideRaw' : 'convo.apiErr.raw')}
        </button>
      </div>
      {showRaw && <pre className="convo-api-err-raw">{err.raw}</pre>}
    </div>
  )
}

function splitFilePathParts(path: string): { name: string; dir: string } {
  const sp = shortPath(path)
  const slash = sp.lastIndexOf('/')
  if (slash < 0) return { name: sp, dir: '' }
  return { name: sp.slice(slash + 1), dir: sp.slice(0, slash + 1) }
}

const TURN_EDITS_INIT_LIMIT = 5

function TurnEditsBadge({ edits, turnKey, onShow }: { edits: Edits; turnKey: string; onShow?: (key: string, path?: string) => void }) {
  const [open, setOpen] = useState(false)
  const [showAllFiles, setShowAllFiles] = useState(false)
  const [openFiles, setOpenFiles] = useState<Record<string, boolean>>({})
  const [fileCtx, setFileCtx] = useState<{ file: Edits['files'][number]; anchor: DOMRect; el: HTMLElement | null } | null>(null)
  const acts = useContext(FileActsOf)
  const copyOf = useContext(CopyOf)
  const canOpenDock = Boolean(onShow && onShow !== noShow)
  const { totalFiles, allDeletedUncounted, uncountedNote } = describeEditsBadge(edits, t)
  const toggleFile = (path: string) => setOpenFiles((prev) => ({ ...prev, [path]: !prev[path] }))
  const openFileCtx = (e: React.MouseEvent<HTMLElement>, f: Edits['files'][number]) => {
    if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
    e.preventDefault()
    e.stopPropagation()
    setFileCtx({ file: f, anchor: new DOMRect(e.clientX, e.clientY, 0, 0), el: e.currentTarget })
  }
  const fileCtxLayer = (() => {
    if (!fileCtx) return null
    const f = fileCtx.file
    const full = fullPath(f.path)
    const itemsList: MenuItem[] = []
    if (canOpenDock && onShow) {
      itemsList.push({
        label: t('turnEdits.openDiff'),
        icon: <FilePen size={16} />,
        onSelect: () => onShow(turnKey, f.deleted ? undefined : f.path),
      })
    }
    if (acts && full && !f.deleted && previewable(full)) {
      itemsList.push({
        label: t(IMAGE_EXT.test(full) ? 'convo.path.view' : 'preview.item'),
        icon: IMAGE_EXT.test(full) ? <ImageIcon size={16} /> : <Eye size={16} />,
        onSelect: () => acts.view(full),
      })
    }
    if (acts && full) {
      itemsList.push({
        label: t('convo.path.reveal'),
        icon: <FolderOpen size={16} />,
        onSelect: () => acts.reveal(full),
      })
    }
    itemsList.push({
      label: t('convo.path.copy'),
      icon: <Copy size={16} />,
      separator: itemsList.length > 0,
      onSelect: () => {
        if (copyOf) copyOf(full ?? f.path)
        else void copyText(full ?? f.path)
      },
    })
    return (
      <MenuLayer
        label={f.path}
        heading={f.path}
        anchor={fileCtx.anchor}
        at="point"
        sheet={false}
        trigger={() => fileCtx.el}
        items={itemsList}
        onClose={() => setFileCtx(null)}
      />
    )
  })()

  const renderInlineDiff = (f: Edits['files'][number]) => (
    <div className="convo-inline-diff" data-inline-diff={f.path}>
      {f.tools.map((tl, idx) => {
        const h = tl.patch ?? created(tl)
        return (
          <div key={tl.id ? `${tl.id}-${idx}` : idx} className={'convo-panel-edit' + (madeFile(tl) ? ' is-new' : '')}>
            {f.tools.length > 1 && <div className="convo-hunk-gap">{t('convo.editN', { n: idx + 1 })}</div>}
            {tl.same ? (
              <div className="convo-hunk-gap">{t('convo.noChange')}</div>
            ) : h?.length ? (
              <Hunks hunks={h} cut={tl.patch_cut} />
            ) : isDeleteWithoutLines(tl) ? (
              <div className="convo-hunk-gap">{t('convo.deletedNoLines')}</div>
            ) : tl.patch_cut ? (
              <div className="convo-hunk-gap">{t('convo.patchCut')}</div>
            ) : (
              <Diff old={tl.old ?? ''} new={tl.new ?? ''} />
            )}
          </div>
        )
      })}
    </div>
  )

  // Single-file turn (with no truncated overflow): sleek 1-line direct-jump strip
  // opening Right Dock Changes focused straight on that file when dock is available;
  // falls back to inline diff expansion when dock is unavailable (subagent/gone views).
  if (edits.files.length === 1 && !(edits.more ?? 0)) {
    const f = edits.files[0]
    const { name, dir } = splitFilePathParts(f.path)
    const omitCounts = !!f.uncounted && f.add === 0 && f.del === 0
    const singleInner = (
      <>
        <FilePen size={13} className="convo-edits-ic" aria-hidden="true" />
        <span className="convo-edits-fname">{name}</span>
        {dir && <span className="convo-edits-dir">{dir}</span>}
        {f.deleted && <span className="convo-del-tag">{t('convo.deletedFile')}</span>}
        {!omitCounts && <LineCounts add={f.add} del={f.del} />}
        <ChevronRight size={14} className="convo-chev" aria-hidden="true" />
      </>
    )
    if (canOpenDock && onShow) {
      return (
        <div className="convo-edits-wrap is-single" data-turn-edits={turnKey}>
          <button
            type="button"
            className="convo-edits-pill is-single-direct"
            onClick={() => onShow(turnKey, f.deleted ? undefined : f.path)}
            onContextMenu={(e) => openFileCtx(e, f)}
            title={f.path}
          >
            {singleInner}
          </button>
          {fileCtxLayer}
        </div>
      )
    }
    return (
      <div className={'convo-edits-wrap is-single' + (open ? ' is-open' : '')} data-turn-edits={turnKey}>
        <button
          type="button"
          className="convo-edits-pill is-single-direct"
          aria-expanded={open}
          onClick={() => setOpen((v) => !v)}
          onContextMenu={(e) => openFileCtx(e, f)}
          title={f.path}
        >
          {singleInner}
        </button>
        {open && <div className="convo-changes convo-edits-drawer">{renderInlineDiff(f)}</div>}
        {fileCtxLayer}
      </div>
    )
  }

  const visibleFiles = showAllFiles ? edits.files : edits.files.slice(0, TURN_EDITS_INIT_LIMIT)
  const hiddenLocalCount = Math.max(0, edits.files.length - visibleFiles.length)
  const showLines = edits.add > 0 || edits.del > 0
  const multiSummary = (
    <>
      <FilePen size={13} className="convo-edits-ic" aria-hidden="true" />
      <span className="convo-edits-count">
        {t(totalFiles === 1 ? 'turnEdits.summaryOne' : 'turnEdits.summary', { n: totalFiles })}
      </span>
      {allDeletedUncounted ? (
        <span className="convo-del-tag">{t('convo.deletedFile')}</span>
      ) : (
        showLines && <LineCounts add={edits.add} del={edits.del} />
      )}
      {uncountedNote && <span className="convo-edits-uncounted">· {uncountedNote}</span>}
    </>
  )

  return (
    <div className={'convo-edits-wrap' + (open ? ' is-open' : '')} data-turn-edits={turnKey}>
      {canOpenDock && onShow ? (
        <div className="convo-edits-pill is-multi">
          <button
            type="button"
            className="convo-edits-jump"
            onClick={() => onShow(turnKey)}
            title={t('turnEdits.openDiff')}
          >
            {multiSummary}
          </button>
          <span className="convo-edits-sep" aria-hidden="true" />
          <button
            type="button"
            className="convo-edits-open-btn"
            onClick={() => onShow(turnKey)}
          >
            {t('turnEdits.openDiff')}
          </button>
          <button
            type="button"
            className="convo-edits-toggle"
            aria-expanded={open}
            aria-label={t(open ? 'turnEdits.collapse' : 'turnEdits.expand')}
            title={t(open ? 'turnEdits.collapse' : 'turnEdits.expand')}
            onClick={() => setOpen((v) => !v)}
          >
            <ChevronDown size={14} className="convo-chev" aria-hidden="true" />
          </button>
        </div>
      ) : (
        <button
          type="button"
          className="convo-edits-pill"
          aria-expanded={open}
          onClick={() => setOpen((v) => !v)}
        >
          {multiSummary}
          <ChevronRight size={14} className="convo-chev" aria-hidden="true" />
        </button>
      )}
      {open && (
        <div className="convo-changes convo-edits-drawer">
          {visibleFiles.map((f) => {
            const { name, dir } = splitFilePathParts(f.path)
            const omitCounts = !!f.uncounted && f.add === 0 && f.del === 0
            if (canOpenDock && onShow) {
              if (f.deleted) {
                return (
                  <div key={f.path} className="convo-changes-file is-deleted" onContextMenu={(e) => openFileCtx(e, f)} title={f.path}>
                    <span className="convo-edits-fname">{name}</span>
                    {dir && <span className="convo-edits-dir">{dir}</span>}
                    <span className="convo-edits-spacer" />
                    <span className="convo-del-tag">{t('convo.deletedFile')}</span>
                    {!omitCounts && <LineCounts add={f.add} del={f.del} />}
                  </div>
                )
              }
              return (
                <button
                  key={f.path}
                  type="button"
                  className="convo-changes-file is-direct"
                  onClick={() => onShow(turnKey, f.path)}
                  onContextMenu={(e) => openFileCtx(e, f)}
                  title={f.path}
                >
                  <span className="convo-edits-fname">{name}</span>
                  {dir && <span className="convo-edits-dir">{dir}</span>}
                  <span className="convo-edits-spacer" />
                  {!omitCounts && <LineCounts add={f.add} del={f.del} />}
                  <ChevronRight size={13} className="convo-chev" aria-hidden="true" />
                </button>
              )
            }
            const fileOpen = !!openFiles[f.path]
            return (
              <div key={f.path} className={'convo-changes-file-wrap' + (fileOpen ? ' is-open' : '')}>
                <button
                  type="button"
                  className={'convo-changes-file is-direct' + (f.deleted ? ' is-deleted' : '')}
                  aria-expanded={fileOpen}
                  onClick={() => toggleFile(f.path)}
                  onContextMenu={(e) => openFileCtx(e, f)}
                  title={f.path}
                >
                  <ChevronRight size={13} className="convo-chev" aria-hidden="true" />
                  <span className="convo-edits-fname">{name}</span>
                  {dir && <span className="convo-edits-dir">{dir}</span>}
                  <span className="convo-edits-spacer" />
                  {f.deleted && <span className="convo-del-tag">{t('convo.deletedFile')}</span>}
                  {!omitCounts && <LineCounts add={f.add} del={f.del} />}
                </button>
                {fileOpen && renderInlineDiff(f)}
              </div>
            )
          })}
          {hiddenLocalCount > 0 && (
            <button type="button" className="convo-changes-file convo-changes-more" onClick={() => setShowAllFiles(true)}>
              {t('convo.moreFiles', { n: hiddenLocalCount })}
            </button>
          )}
          {(edits.more ?? 0) > 0 && canOpenDock && onShow && (
            <button type="button" className="convo-changes-file convo-changes-more" onClick={() => onShow(turnKey)}>
              {t('convo.moreFiles', { n: edits.more ?? 0 })}
            </button>
          )}
        </div>
      )}
      {fileCtxLayer}
    </div>
  )
}

function WorkedDivider({ span }: { span: number }) {
  return (
    <div className="convo-worked-divider" data-worked-divider="">
      <span className="convo-worked-line" aria-hidden="true" />
      <span className="convo-worked-label">{t('convo.worked', { d: duration(span) })}</span>
      <span className="convo-worked-line" aria-hidden="true" />
    </div>
  )
}

function TurnFooter({ it, onShow }: { it: Extract<Item, { kind: 'turnFooter' }>; onShow?: (key: string, path?: string) => void }) {
  return (
    <div className="convo-answer convo-turn-footer">
      {it.edits && <TurnEditsBadge edits={it.edits} turnKey={it.key} onShow={onShow} />}
      {it.span !== undefined && <WorkedDivider span={it.span} />}
    </div>
  )
}

function Answer({ it, onCopy, onShow }: { it: Extract<Item, { kind: 'answer' }>; onCopy: (s: string) => void; onShow?: (key: string, path?: string) => void }) {
  const apiErr = useMemo(() => parseApiError(it.text), [it.text])
  const [ctx, setCtx] = useState<{ anchor: DOMRect; el: HTMLElement | null } | null>(null)
  const copyAct = it.text ? () => onCopy(it.text) : undefined
  const ctxItems = buildMetaActItems({ copy: copyAct })
  return (
    <div
      className="convo-answer"
      onContextMenu={(ev) => {
        if (!ctxItems.length || !shouldOpenTurnContextMenu(ev)) return
        ev.preventDefault()
        setCtx({ anchor: new DOMRect(ev.clientX, ev.clientY, 0, 0), el: ev.currentTarget })
      }}
    >
      {apiErr ? (
        <ApiErrorCard err={apiErr} onCopy={onCopy} />
      ) : (
        <div className="convo-md">
          <Markdown text={it.text} onCopyCode={onCopy} copyLabel={t('common.copy')} />
          {it.truncated && <p className="convo-cut">{t('convo.cut')}</p>}
        </div>
      )}
      {it.edits && <TurnEditsBadge edits={it.edits} turnKey={it.key} onShow={onShow} />}
      <div className="convo-meta">
        <span>{clock(it.ts)}</span>
        <MetaActs copy={copyAct} />
      </div>
      {it.span !== undefined && <WorkedDivider span={it.span} />}
      {ctx && ctxItems.length > 0 && (
        <MenuLayer
          label={t('common.more')}
          anchor={ctx.anchor}
          at="point"
          sheet={false}
          trigger={() => ctx.el}
          items={ctxItems}
          onClose={() => setCtx(null)}
        />
      )}
    </div>
  )
}

function LineCounts({ add, del }: { add: number; del: number }) {
  if (!add && !del) return null
  return (
    <span className="convo-lines">
      {add > 0 && <span className="convo-lines-add">+{add}</span>}
      {del > 0 && <span className="convo-lines-del">−{del}</span>}
    </span>
  )
}

const SENT_SHOWN = 6

// Tracks whether an element is currently in (or near) the viewport so thinking
// translation/summarization only requests visible blocks in the active tab.
function useInViewport(el: HTMLElement | null): boolean {
  const [inView, setInView] = useState(false)
  useEffect(() => {
    if (!el) {
      setInView(false)
      return
    }
    if (typeof IntersectionObserver === 'undefined') {
      setInView(true)
      return
    }
    const io = new IntersectionObserver(
      (entries) => {
        const last = entries[entries.length - 1]
        if (last) setInView(last.isIntersecting)
      },
      { rootMargin: '240px 0px' },
    )
    io.observe(el)
    return () => io.disconnect()
  }, [el])
  return inView
}

// A run of steps between what the agent wrote: one line (what it did; while
// it goes on, the step under way and for how long); opened, a line a step,
// each opened on its own (a call's command, output and changes, a thought).
// At work: its seconds, then what Claude Code's spinner says beside them — the turn's tokens so far, and while it
// thinks how hard (doc UI 30). Its own component, the only one to read TurnLive: a count that moves on redraws the
// line under way, not every group of steps above it (review b9-4).
function LiveFigures({ secs, live, thinking }: { secs: string; live: boolean; thinking: boolean }) {
  const turn = useContext(TurnLive)
  const said = [
    secs,
    live && turn.out && !turn.runbarShown ? t('convo.live.tokens', { n: tokens(turn.out) }) : '',
    live && thinking && turn.effort ? t('convo.live.effort', { e: effortName(turn.effort).toLowerCase() }) : '',
  ]
    .filter(Boolean)
    .join(' · ')
  return said ? <span className="convo-live-time">{said}</span> : null
}

function SubagentBatch({
  workKey,
  tools,
  flush,
}: {
  workKey: string
  tools: ConvoTool[]
  flush?: boolean
}) {
  const { running, scanOf, scope } = useContext(SubSummaryCtx)
  const expandKey = subBatchExpandKey(workKey, scope)
  const [expanded, setExpanded] = useState(() => isSubBatchExpanded(expandKey))
  useEffect(() => {
    setExpanded(isSubBatchExpanded(expandKey))
  }, [expandKey])
  const toggleExpanded = () => {
    const next = !expanded
    setSubBatchExpanded(expandKey, next)
    setExpanded(next)
  }
  const openSub = useContext(OpenSub)
  const subReadOnlyHint = useContext(SubReadOnlyHint)
  const hasRunning = tools.some((tl) => !!tl.agent_id && running.some((r) => r.kind === 'agent' && r.id === tl.agent_id))
  const hasRunningNative = hasRunning && tools.some((tl) => !!tl.agent_id && running.some((r) => r.kind === 'agent' && !r.agent && r.id === tl.agent_id))
  // Request detail-level subscan ONLY while expanded and at least one native subagent is running.
  const scan = useSubScan(scanOf, expanded && hasRunningNative, true)
  const now = useTick(hasRunning)
  const summary = summarizeDispatchedSubagents(tools, {
    running,
    scanned: expanded ? scan : undefined,
    now,
  })
  if (!summary) return null
  return (
    <div className={'convo-subbatch' + (expanded ? ' is-open' : '') + (flush ? ' is-flush' : '')}>
      <button
        type="button"
        className="convo-subbatch-head"
        aria-expanded={expanded}
        onClick={toggleExpanded}
      >
        <ChevronRight size={14} className="convo-subbatch-chev" aria-hidden="true" />
        <span className="convo-subbatch-sum">
          <span className="convo-subbatch-lead">{t('convo.subBatch.dispatched', { n: summary.total })}</span>
          {summary.runningCount > 0 && (
            <>
              <span className="convo-subbatch-sep" aria-hidden="true"> · </span>
              <span className="convo-subbatch-stat is-running">{t('convo.subBatch.running', { n: summary.runningCount })}</span>
            </>
          )}
        </span>
      </button>
      {expanded && (
        <ul className="convo-subbatch-list">
          {summary.items.map((item, i) => {
            const canOpen = !!(item.agentId && openSub)
            const meta = item.isRunning
              ? [
                  item.model ? shortModelName(item.model) : '',
                  item.tokens ? t('convo.bgTokens', { n: tokens(item.tokens) }) : '',
                  item.runningDurationMs !== undefined ? duration(item.runningDurationMs) : '',
                ]
                  .filter(Boolean)
                  .join(' · ')
              : ''
            const preview = item.resultLine || (item.isRunning ? scanNow(item.scan) : '')
            const dotClass = item.isRunning ? ' is-running' : item.tool.error ? ' is-failed' : ''
            const statusLabel = item.isRunning
              ? t('convo.subBatch.status.running')
              : item.tool.error
                ? t('convo.toolFailed')
                : ''
            const inner = (
              <>
                <span className={'convo-subbatch-dot' + dotClass} aria-hidden="true" />
                {statusLabel && <span className="sr-only">{statusLabel}</span>}
                <span className="convo-subbatch-body">
                  <span className="convo-subbatch-top">
                    <span className="convo-subbatch-title">{item.title}</span>
                    {meta && <span className="convo-subbatch-meta">{meta}</span>}
                  </span>
                  {preview && (
                    <span className="convo-subbatch-res" title={preview}>
                      {preview}
                    </span>
                  )}
                </span>
              </>
            )
            return (
              <li key={item.tool.id ?? i} className="convo-subbatch-item">
                {canOpen ? (
                  <button
                    type="button"
                    className="convo-subbatch-row"
                    title={t('sub.open')}
                    onClick={() => openSub!({ agent: item.agentId!, title: item.title })}
                  >
                    {inner}
                  </button>
                ) : (
                  <div className="convo-subbatch-row is-static" title={item.agentId && subReadOnlyHint ? subReadOnlyHint : undefined}>
                    {inner}
                  </div>
                )}
              </li>
            )
          })}
        </ul>
      )}
    </div>
  )
}

function childRowTextCandidates(entry: VisibleStepEntry): string[] {
  if (entry.isTool && entry.tool) {
    const tl = entry.tool
    const v = verbOf(tl.name)
    const obj = object(tl)
    const verbText = tl.stdin ? stdinSaid(tl.stdin).verb : toolVerbLabel(tl.name)
    const told = !tl.stdin && v === 'cmd' && !!tl.title?.trim() && obj.text === tl.title
    const full = [verbText, obj.text].filter(Boolean).join(' ')
    return told ? [obj.text, full] : [full]
  }
  if (entry.isThinking) {
    const raw = (entry.step as ConvoPart).text ?? ''
    const ttl = thoughtTitle(raw)
    return ttl ? [ttl, t('convo.thinking')] : [t('convo.thinking')]
  }
  if (entry.isNote) {
    const e = entry.step as ConvoEntry
    const out: string[] = []
    if (e.role === 'summary') out.push(t('convo.summary'))
    const evText = e.parts[0]?.event?.text
    if (evText) out.push(evText)
    const nt = noteText(e)
    if (nt) out.push(nt)
    return out
  }
  return []
}

function Work({
  it,
  open: openProp,
  onToggle,
  onCopy,
  onShow,
  onDraft,
  turnKey,
}: {
  it: Extract<Item, { kind: 'work' }>
  open: boolean
  onToggle: (key: string, open: boolean) => void
  onCopy: (s: string) => void
  onShow?: (key: string, path?: string) => void
  onDraft?: (text: string) => void
  turnKey?: string
}) {
  const [workEl, setWorkEl] = useState<HTMLDivElement | null>(null)
  const convoActive = useContext(ConvoActiveOf)
  const inView = useInViewport(workEl)
  const runbarShown = useContext(RunbarShown)
  const workCtx = useContext(WorkStepCtx)
  const activeStep = useMemo(
    () =>
      it.live
        ? selectActiveStep(it.steps, {
            waiting: !it.moving,
            agent: workCtx.agent,
            waitingToolName: workCtx.waitingToolName,
          })
        : null,
    [it.live, it.moving, it.steps, workCtx.agent, workCtx.waitingToolName],
  )
  const busy = activeStep ? activeStep.busy : it.busy
  // While the composer-docked RunningStatusBar is visible, do not repeat the
  // active step in the thread's collapsed group header; summarize already-
  // completed steps instead (expanding the group still reveals the live step).
  const hideLiveInHead = runbarShown && it.live && it.moving && !!busy
  const showBusyInHead = !!busy && !hideLiveInHead
  const vis = useMemo(
    () =>
      collectVisibleWorkSteps(it.steps, {
        busy,
        showBusyInHead,
        live: it.live,
        moving: it.moving,
        partKeyOf: getPartKey,
      }),
    [it.steps, busy, showBusyInHead, it.live, it.moving],
  )
  const solo = vis.solo
  const scopedKeyOf = (entry: VisibleStepEntry) =>
    toolShownStorageKey(workCtx.scope, entry.storageKey, entry.hasExplicitToolId)
  // When a solo tool transitions into a multi-step group (Step 2 arrives),
  // preserve an already-expanded step's open output, inner scroll position,
  // and keyboard focus by keeping the exact same ToolRow mounted inside the
  // unified `.convo-work-body` tree; otherwise keep the new group collapsed
  // (and recover focus to `.convo-work-head` if focus was inside the solo row).
  const prevSoloRef = useRef<{ scopedKey: string; hadFocus: boolean } | null>(null)
  const autoOpenFromSolo =
    !solo &&
    !openProp &&
    !!prevSoloRef.current &&
    !!prevSoloRef.current.scopedKey &&
    toolShown.get(prevSoloRef.current.scopedKey)?.open === true
  const open = openProp || autoOpenFromSolo
  useLayoutEffect(() => {
    if (solo) {
      prevSoloRef.current = {
        scopedKey: scopedKeyOf(solo),
        hadFocus: !!workEl && !!document.activeElement && workEl.contains(document.activeElement),
      }
      return
    }
    const prevSolo = prevSoloRef.current
    prevSoloRef.current = null
    if (autoOpenFromSolo && prevSolo) {
      onToggle(it.key, true)
      const boxEl = workEl?.closest<HTMLElement>('.convo-scroll') ?? null
      if (boxEl && workEl) {
        const atBottom = boxEl.scrollHeight - boxEl.scrollTop - boxEl.clientHeight < 48
        if (!atBottom) {
          queueMicrotask(() => {
            if (!workEl.isConnected || !boxEl.isConnected) return
            const stillNotBottom = boxEl.scrollHeight - boxEl.scrollTop - boxEl.clientHeight >= 48
            if (!stillNotBottom) return
            const firstStep = workEl.querySelector<HTMLElement>('.convo-work-body > .convo-step')
            if (!firstStep) return
            const delta = firstStep.getBoundingClientRect().top - workEl.getBoundingClientRect().top
            if (delta > 0.5) boxEl.scrollTop += delta
          })
        }
      }
    } else if (prevSolo?.hadFocus && !open && workEl) {
      // Focus was on the solo row which just collapsed into a multi-step group:
      // move focus cleanly to the group header instead of dropping to body.
      if (!document.activeElement || document.activeElement === document.body) {
        workEl.querySelector<HTMLElement>(':scope > button.convo-work-head')?.focus({ preventScroll: true })
      }
    }
  }, [solo, autoOpenFromSolo, open, it.key, onToggle, workEl, workCtx.scope])

  const lastVisibleEntry = vis.visibleSteps[vis.visibleSteps.length - 1]
  const isEntryThinkingStreaming = (entry: VisibleStepEntry): boolean =>
    entry.isThinking && it.live && (entry.isBusy || (it.moving && entry === lastVisibleEntry))

  const tools = vis.visibleSteps.flatMap((e) => (e.isTool && e.tool ? [e.tool] : []))
  const summaryTools = hideLiveInHead ? tools.filter((tl) => !!tl.done) : tools
  const counts = new Map<Category, number>()
  for (const tl of summaryTools) counts.set(category(tl.name), (counts.get(category(tl.name)) ?? 0) + 1)
  const order: Category[] = ['edit', 'cmd', 'read', 'search', 'web', 'agent', 'other']
  const failedOnes = summaryTools.filter((tl) => tl.error && !tl.rejected)
  const dedupCalls = deduplicateToolCalls(summaryTools, category)
  const failed = dedupCalls.filter((c) => c.error && !c.rejected).length
  const rejected = dedupCalls.filter((c) => c.rejected).length
  const now = useTick(showBusyInHead)
  // (Of thinking only: that it thought, and the start of it.)
  const thoughtEntry = !summaryTools.length
    ? vis.visibleSteps.find((e) => e.isThinking && (!hideLiveInHead || !e.isBusy))
    : undefined
  const thought = thoughtEntry?.step as ConvoPart | undefined
  // While a step is under way, the line says it (what it runs, for how long);
  // the counts come back once it is done.
  const waitSince = useContext(WaitSince)
  const rawSince = busy?.tool?.started_at ? ms(busy.tool.started_at) : busy && partTime.has(busy) ? ms(partTime.get(busy)) : 0
  // (Under way while the agent is not at work: it waits for the person, to
  // be let run it or to be answered — not running, not for that long.)
  const asks = showBusyInHead && !it.moving
  const since = asks && waitSince && waitSince > 0 ? waitSince : rawSince
  // (At work between its steps — "Working", no step under way: the same
  // light over its word as over a step's, not a word that looks left behind. 11-14.)
  const between = !showBusyInHead && !hideLiveInHead && !!it.live && !thought && !summaryTools.length
  const [shine, setShine] = useState<HTMLSpanElement | null>(null)
  useRunWhileSeen(shine, (showBusyInHead && !asks) || between)
  const secs = since > 0 && now >= since ? duration(now - since) : ''
  const thinking = showBusyInHead && !busy!.tool
  // Shut, what is said of it without opening: the subagents it sent off, by
  // name, each to be read; and with calls beside it the last of what it
  // thought, a line (at most one for a run, however long it thought).
  const openSub = useContext(OpenSub)
  const subReadOnlyHint = useContext(SubReadOnlyHint)
  const sent = useMemo(
    () => deduplicateSubagentTools(tools.filter((tl) => isSubagentDispatchTool(tl))),
    [vis.visibleSteps],
  )
  const hasSubBatch = sent.length >= 2
  const pureSubagent = isPureSubagentWorkGroup(vis.visibleSteps.map((e) => e.step))
  const isSolo = !!solo && !!solo.tool
  const lastThoughtEntry = summaryTools.length
    ? vis.visibleSteps.findLast((e) => e.isThinking && !isEntryThinkingStreaming(e))
    : undefined
  const lastThought = lastThoughtEntry?.step as ConvoPart | undefined
  const thoughtStreaming = !!thoughtEntry && isEntryThinkingStreaming(thoughtEntry)
  const usingHeadThought = !showBusyInHead && !!thought
  const previewThoughtText = usingHeadThought
    ? (!thoughtStreaming ? (thought.text ?? '') : '')
    : (!isSolo && !open ? (lastThought?.text ?? '') : '')
  const previewTr = useThoughtTranslation(previewThoughtText, { active: convoActive && inView && !!previewThoughtText })
  const previewLoading =
    (usingHeadThought ? !thoughtStreaming : true) &&
    !!previewThoughtText &&
    previewTr.enabled &&
    (previewTr.status === 'loading' || !!previewTr.pending)
  const previewLoadingLabel = t(previewTr.mode === 'summarize' ? 'convo.translate.summarizing' : 'convo.translate.loading')
  const shownThoughtText = thought
    ? !thoughtStreaming && previewTr.status === 'done' && previewTr.text
      ? previewTr.text
      : previewLoading
        ? previewLoadingLabel
        : thought.text ?? ''
    : ''
  const shownLastThoughtText = lastThought
    ? previewTr.status === 'done' && previewTr.text
      ? previewTr.text
      : previewLoading
        ? previewLoadingLabel
        : lastThought.text ?? ''
    : ''
  const childRowTexts = useMemo(() => {
    if (!open) return []
    const texts: string[] = []
    for (const entry of vis.bodySteps) {
      texts.push(...childRowTextCandidates(entry))
    }
    if (thought && shownThoughtText) {
      const ttl = thoughtTitle(shownThoughtText)
      if (ttl) texts.push(ttl)
    }
    return texts
  }, [open, vis.bodySteps, thought, shownThoughtText])
  const resolvedHead = resolveWorkHeaderText({
    open,
    summaryTools,
    thoughtTitleText: thought ? thoughtTitle(shownThoughtText) : undefined,
    thoughtCount: vis.bodySteps.filter((e) => e.isThinking).length,
    noteCount: vis.bodySteps.filter((e) => e.isNote).length,
    childRowTexts,
    fallbackHead: it.live && !hideLiveInHead ? t('convo.workingNow') : t('convo.steps'),
    categoryOf: category,
    saidOf: said,
    countOf: count,
    sep: t('convo.sep'),
    thinkingLabel: t('convo.thinking'),
    thinkingCountLabel: (n) => t(n === 1 ? 'convo.n.thinking1' : 'convo.n.thinking', { n }),
    noteCountLabel: (n) => t(n === 1 ? 'convo.n.text1' : 'convo.n.text', { n }),
    stepsLabel: t('convo.steps'),
  })
  // The line's mark, from what its words say: the step under way (or waited
  // on); thinking; else the kind its counts name first.
  const first = order.find((c) => counts.has(c))
  const Mark = showBusyInHead ? (busy!.tool ? stepIcon(busy!.tool) : ThinkIcon) : thought ? ThinkIcon : first ? categoryIcon(first) : WorkIcon
  // When a contiguous work group contains only subagent dispatches (>= 2),
  // omit the redundant outer group header and render the summary card flush
  // left, aligned with other tool rows.
  if (hasSubBatch && pureSubagent && !open && !asks) {
    return (
      <div ref={setWorkEl} className="convo-work is-subbatch-only" data-work={it.key}>
        <SubagentBatch workKey={it.key} tools={sent} flush />
      </div>
    )
  }
  const liveBusyHead =
    showBusyInHead && asks ? (
      <span className="convo-work-text is-live is-asking">
        <span className="convo-asking-text">{waitText(busy!.tool)}</span>
        {since > 0 && now >= since && <span className="convo-live-time">{t('convo.waitedFor', { d: duration(now - since) })}</span>}
      </span>
    ) : showBusyInHead ? (
      <span className="convo-work-text is-live">
        <span ref={setShine} className="convo-shimmer">{busy!.tool ? liveText(busy!.tool) : t('convo.live.thinking')}</span>
        <LiveFigures secs={secs} live={!!it.live} thinking={thinking} />
      </span>
    ) : null

  // (Nothing yet to open — the agent just begun, its step under way said on this line: a line, not a
  // button that opens on nothing. 11-13: "Working ›" opened on an empty run every time.)
  if (!isSolo && vis.bodySteps.length === 0)
    return (
      <div ref={setWorkEl} className="convo-work" data-work={it.key}>
        <div className={'convo-work-head is-static' + ((showBusyInHead && !asks) || between ? ' is-live' : '')}>
          <Mark size={16} strokeWidth={1.75} className="convo-step-ic" aria-hidden="true" />
          {liveBusyHead ?? (
            between ? (
              <span className="convo-work-text is-live">
                <span ref={setShine} className="convo-shimmer">{resolvedHead.text}</span>
                <LiveFigures secs="" live={!!it.live} thinking={false} />
              </span>
            ) : (
              <span className="convo-work-text">{resolvedHead.text}</span>
            )
          )}
        </div>
      </div>
    )

  const unfinishedStateOf = (entry: VisibleStepEntry): ToolUnfinishedState => {
    if (!it.live) return 'unfinished'
    if (!activeStep) return 'unfinished'
    if (activeStep.runningParts.has(entry.step as ConvoPart)) return 'running'
    if (activeStep.queuedParts.has(entry.step as ConvoPart)) return 'queued'
    if (entry.isBusy && !it.moving) return 'waiting'
    return it.moving ? 'running' : 'unfinished'
  }

  const soloMeta: ToolRowStatusMeta | undefined =
    isSolo && solo?.tool && vis.soloStatus === 'waiting'
      ? { kind: 'waiting', text: waitText(solo.tool), secs: since > 0 && now >= since ? duration(now - since) : '' }
      : isSolo && solo?.tool && vis.soloStatus === 'running'
        ? { kind: 'running', text: liveText(solo.tool), secs }
        : undefined

  // Unified DOM structure for solo & multi-step groups: `.convo-work-body`
  // stays at the exact same slot in React's children array when Step 2 arrives,
  // so an expanded solo ToolRow never unmounts (keeping inner output scrollTop,
  // scrollLeft, and keyboard focus intact).
  const showBody = isSolo || open
  return (
    <div ref={setWorkEl} className={'convo-work' + (isSolo ? ' is-solo' : '')} data-work={it.key}>
      {!isSolo && (
        <button type="button" className={'convo-work-head' + ((showBusyInHead && !asks) || between ? ' is-live' : '') + (!showBusyInHead && failed > 0 ? ' is-failed' : '')} aria-expanded={open} onClick={() => onToggle(it.key, !open)} title={isTouchOnly ? undefined : t(open ? (mac ? 'convo.foldHint' : 'convo.foldHintPlain') : mac ? 'convo.openHint' : 'convo.openHintPlain')}>
          <ChevronRight size={14} strokeWidth={1.75} className="convo-chev" aria-hidden="true" />
          <Mark size={16} strokeWidth={1.75} className="convo-step-ic" aria-hidden="true" />
          {liveBusyHead ?? (
            <span className={'convo-work-text' + (resolvedHead.isThoughtTitle ? ' is-thought' : '')}>
              {/* (Thinking: the mark says it was; the words are its first line.) */}
              {resolvedHead.isThoughtTitle && <span className="sr-only">{t('convo.thinking')} </span>}
              {between ? <span ref={setShine} className="convo-shimmer">{resolvedHead.text}</span> : resolvedHead.text}
              {failed > 0 && (
                <>
                  {t('convo.sep')}
                  <span className="convo-failed is-inline">{failed === 1 ? t('convo.failedOne', { s: clip(object(failedOnes[0]).text, 32) }) : t('convo.failed', { n: failed })}</span>
                </>
              )}
              {rejected > 0 && (
                <>
                  {t('convo.sep')}
                  <span className="convo-rejected is-inline">
                    <Ban size={12} aria-hidden="true" />
                    {t('convo.toolRejected')}
                    {rejected > 1 ? ` ×${rejected}` : ''}
                  </span>
                </>
              )}
            </span>
          )}
        </button>
      )}
      {!isSolo && !open && lastThought && (
        <p className={'convo-work-said' + (previewLoading ? ' convo-thinking-head-loading' : '')} title={previewLoading ? undefined : shownLastThoughtText}>
          {previewLoading ? previewLoadingLabel : thoughtTitle(shownLastThoughtText)}
        </p>
      )}
      {!isSolo && !open && previewTr.needsDefaultConsent && <DefaultTranslateConsent model={previewTr.consentModel} host={previewTr.disclosureHost} />}
      {!isSolo && !open && hasSubBatch && <SubagentBatch workKey={it.key} tools={sent} />}
      {!isSolo && !open && !hasSubBatch && sent.length === 1 && (
        <ul className="convo-work-sent">
          {sent.slice(0, SENT_SHOWN).map((tl, i) => (
            <li key={tl.id ?? i}>
              {tl.agent_id && openSub ? (
                <button type="button" className="link-btn" title={t('sub.open')} onClick={() => openSub({ agent: tl.agent_id!, title: tl.title })}>
                  {tl.title}
                </button>
              ) : (
                <span title={tl.agent_id && subReadOnlyHint ? subReadOnlyHint : undefined}>{tl.title}</span>
              )}
            </li>
          ))}
          {sent.length > SENT_SHOWN && <li className="convo-work-sent-more">{t('convo.sentMore', { n: sent.length - SENT_SHOWN })}</li>}
        </ul>
      )}
      {showBody && (
        <div className={'convo-work-body' + (isSolo ? ' is-solo' : '')}>
          {vis.bodySteps.map((entry) => {
            const s = entry.step
            if (isNote(s)) {
              if (s.role === 'summary') {
                return <ListItem key={entry.key} it={{ kind: 'summary', e: s }} copy={onCopy} open={false} onToggle={onToggle} onShow={onShow} />
              }
              if (s.parts[0]?.event) {
                return <EventNote key={entry.key} ev={s.parts[0].event} />
              }
              if (s.parts.some((x) => x.shell)) {
                return <NoteParts key={entry.key} e={s} onCopy={onCopy} onDraft={onDraft} />
              }
              if (s.parts[0]?.trouble) {
                return <TroubleNote key={entry.key} t={s.parts[0].trouble!} />
              }
              return <p key={entry.key} className="convo-note">{noteText(s)}</p>
            }
            if (entry.isTool && entry.tool) {
              return (
                <ToolRow
                  key={entry.key}
                  stepKey={entry.key}
                  storageKey={scopedKeyOf(entry)}
                  tool={entry.tool}
                  onCopy={onCopy}
                  live={false}
                  statusMeta={isSolo ? soloMeta : undefined}
                  unfinishedState={entry.tool.done ? undefined : unfinishedStateOf(entry)}
                  turnKey={turnKey}
                  onOpenFileDiff={onShow}
                  onDraft={onDraft}
                />
              )
            }
            if (entry.isThinking) {
              return <Thinking key={entry.key} text={s.text ?? ''} live={false} streaming={isEntryThinkingStreaming(entry)} />
            }
            return null
          })}
        </div>
      )}
    </div>
  )
}

function firstLine(s: string): string {
  const l = s.split('\n').find((x) => x.trim()) ?? ''
  return l.length > 160 ? l.slice(0, 160) + '…' : l
}

// A file's path as a step shows it: its last few parts.
function shortPath(p: string): string {
  const parts = p.split('/').filter(Boolean)
  return parts.length > 3 ? '…/' + parts.slice(-3).join('/') : p
}

// What a step's line says it acted on, and whether that is code (a
// command, a path, a pattern) to show as such.
function object(tool: ConvoTool): { text: string; code: boolean } {
  const v = verbOf(tool.name)
  const d = firstLine(tool.detail ?? '')
  // A command: what it is for, as Claude Code says it; else the command,
  // without the "cd <folder> &&" that begins many alike (all of it opened).
  if (tool.stdin) return { text: stdinSaid(tool.stdin).obj, code: false }
  // (A plan: its first line, its heading's marks left out.)
  if (v === 'plan') return { text: (tool.plan ?? '').split('\n').map((l) => l.replace(/^#+\s*/, '').replace(/[`*_]/g, '').trim()).find(Boolean) ?? '', code: false }
  if (v === 'cmd' && tool.title) return { text: tool.title, code: false }
  if (v === 'cmd' && d) return { text: d.replace(/^cd\s+(?:"[^"]*"|'[^']*'|[^\s&;|]+)\s*&&\s*/, ''), code: true }
  if (tool.title) return { text: tool.title, code: false }
  if (v === 'read' || v === 'edit' || v === 'write') return { text: shortPath(d), code: true }
  return { text: d, code: toolObjectIsCode(tool.name, v, false, false) }
}

// What a step under way says. A command says the command itself, not what
// Claude Code says it is for: while it runs, what is running is the thing
// wanted; the line goes back to saying what it was for once it is done.
// What was put to a command still running (Codex's write_stdin): keys by
// name, else how much was typed (never what); a look at what it printed
// when nothing was.
function stdinSaid(s: NonNullable<ConvoTool['stdin']>): { verb: string; obj: string } {
  const at = s.session ? t('convo.stdin.at', { s: s.session }) : ''
  if (s.keys?.length) return { verb: t('convo.stdin.press'), obj: s.keys.join(' ') + at }
  if (s.chars) return { verb: t('convo.stdin.type'), obj: t('convo.stdin.chars', { n: s.chars }) + at }
  return { verb: t('convo.stdin.look'), obj: t('convo.stdin.output') + at }
}

// What a step not come back says while the agent waits for the person:
// leave to run it, or an answer.
function waitText(tool?: ConvoTool): string {
  if (!tool) return t('convo.status.blocked')
  // (A command: the command itself, as while it runs — that is what is to be let run.)
  const cmd = firstLine((tool.detail ?? '').replace(/^cd\s+(?:"[^"]*"|'[^']*'|[^\s&;|]+)\s*&&\s*/, ''))
  const rawObj = tool.stdin ? '' : verbOf(tool.name) === 'cmd' && cmd ? cmd : object(tool).text
  const cleaned = rawObj ? sanitizeDisplaySnippet(rawObj) || rawObj.replace(/\s+/g, ' ').trim() : ''
  const o = cleaned.length > 120 ? cleaned.slice(0, 120) + '…' : cleaned
  const ask = verbOf(tool.name) === 'ask' || tool.name === 'AskUserQuestion' || tool.name === 'ExitPlanMode'
  return o ? t(ask ? 'convo.waitAnswer' : 'convo.waitApprove', { s: o }) : t('convo.status.blocked')
}

// A row's line of what it is about now, from what is kept of its
// conversation (see keptEntries): what it waits for the person to allow or
// answer; the step under way; or how its answer begins. '' where nothing is
// known (never read) or nothing says more than its state.
// since: when its state last changed (ms): what was kept before then is not
// of this state and says nothing (a new turn begun, a process replaced).
export function waitKindOfKept(sessionId: string, pane: string | undefined, since?: number): string | undefined {
  const k = keptEntries(sessionId, pane)
  if (!k || (since && k.at < since)) return undefined
  const es = k.entries.filter((e) => !e.gone)
  let i = es.length - 1
  while (i >= 0 && !(es[i].role === 'user' && !es[i].mid)) i--
  const parts = es.slice(i + 1).flatMap((e) => (e.role === 'assistant' ? e.parts : []))
  const open = underWay(parts, {
    waiting: true,
    agent: k.agent,
    waitingToolName: k.permissionRequest?.tool_name,
  })
  return waitKindOfTool(open?.tool)
}

export function glanceOf(sessionId: string, pane: string | undefined, status: string, since?: number): string {
  if (status !== 'blocked' && status !== 'working' && status !== 'done') return ''
  const k = keptEntries(sessionId, pane)
  if (!k || (since && k.at < since)) return ''
  const es = k.entries.filter((e) => !e.gone) // (taken back by a rewind or undo: not what it is about)
  let i = es.length - 1
  while (i >= 0 && !(es[i].role === 'user' && !es[i].mid)) i--
  const parts = es.slice(i + 1).flatMap((e) => (e.role === 'assistant' ? e.parts : []))
  const open = underWay(parts, {
    waiting: status === 'blocked',
    agent: k.agent,
    waitingToolName: k.permissionRequest?.tool_name,
  })
  if (status === 'blocked') return open?.tool ? waitText(open.tool) : ''
  if (status === 'working' && open?.tool) return liveText(open.tool)
  const said = [...parts].reverse().find((p) => p.kind === 'text' && p.text?.trim())
  if (!said?.text) return ''
  // (Its first line of words: skip markdown code-fence headers like ```ts, strip marks, sanitize.)
  const line =
    said.text
      .split('\n')
      .filter((l) => !/^\s*```/.test(l))
      .map((l) =>
        sanitizeDisplaySnippet(
          l.replace(/^\s*(?:#{1,6}\s+|[-*+]\s+|\d+[.)]\s+|>\s*)/, '').replace(/[`*_]/g, '').trim(),
        ),
      )
      .find(Boolean) ?? ''
  return line.length > 120 ? line.slice(0, 120) + '…' : line
}

function liveText(tool: ConvoTool): string {
  if (tool.stdin) {
    const s = stdinSaid(tool.stdin)
    return s.verb + ' ' + s.obj
  }
  const v = verbOf(tool.name)
  // (The folder it goes to first comes off before the first line is taken:
  //  a command of several lines begins "cd … &&" on a line of its own.)
  const cmd = firstLine((tool.detail ?? '').replace(/^cd\s+(?:"[^"]*"|'[^']*'|[^\s&;|]+)\s*&&\s*/, ''))
  const o = v === 'cmd' && cmd ? cmd : object(tool).text
  if (v === 'ask' && o) return t('convo.waitAnswer', { s: o })
  return v ? t(VERB_SAID[v].live, { s: o }) : t('convo.live.other', { s: toolName(tool.name) })
}

function translateErrorLabel(errorCode?: string): string {
  if (errorCode === 'translate_quota_exceeded') return t('convo.translate.quotaExceeded')
  if (errorCode === 'translate_rate_limited') return t('convo.translate.rateLimited')
  return t('convo.translate.failed')
}

function DefaultTranslateConsent({ model, host }: { model?: string; host?: string }) {
  const [remember, setRemember] = useState(false)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const msg = model && host
    ? t('convo.translate.consentModelHost', { model, host })
    : model
      ? t('convo.translate.consentModel', { model })
      : host
        ? t('convo.translate.consentHost', { host })
        : t('convo.translate.consentGeneric')

  const onStart = async () => {
    if (busy) return
    setBusy(true)
    setErr('')
    try {
      await approveDefaultTranslate({ remember })
    } catch (e) {
      setErr(errorText(e))
    } finally {
      setBusy(false)
    }
  }

  const onDecline = async () => {
    if (busy) return
    setBusy(true)
    setErr('')
    try {
      await declineDefaultTranslate()
    } catch (e) {
      setErr(errorText(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="convo-thinking-notice is-consent" role="note" data-translate-default-notice="" data-translate-consent="">
      <div className="convo-thinking-consent-main">
        <span>{msg}</span>
        {err && <span className="convo-thinking-consent-err" role="alert">{err}</span>}
      </div>
      <div className="convo-thinking-consent-acts">
        <label className="convo-thinking-consent-remember">
          <input
            type="checkbox"
            checked={remember}
            disabled={busy}
            onChange={(e) => setRemember(e.target.checked)}
          />
          <span>{t('convo.translate.consentRemember')}</span>
        </label>
        <button
          type="button"
          className="convo-thinking-toggle is-primary"
          disabled={busy}
          onClick={() => void onStart()}
        >
          {t('convo.translate.consentStart')}
        </button>
        <button
          type="button"
          className="convo-thinking-toggle"
          disabled={busy}
          onClick={() => void onDecline()}
        >
          {t('convo.translate.consentDecline')}
        </button>
      </div>
    </div>
  )
}

function Thinking({ text, live, streaming }: { text: string; live?: boolean; streaming?: boolean }) {
  const openAll = useContext(OpenAllOf)
  const wantOpen = openAll >= 2
  const [manual, setManual] = useState<boolean | null>(null)
  const prevWant = useRef(wantOpen)
  useEffect(() => {
    if (prevWant.current !== wantOpen) {
      prevWant.current = wantOpen
      setManual(null)
    }
  }, [wantOpen])
  const open = manual ?? wantOpen
  const [showOrig, setShowOrig] = useState(false)
  const [el, setEl] = useState<HTMLDivElement | null>(null)
  const convoActive = useContext(ConvoActiveOf)
  const inView = useInViewport(el)
  const isStreaming = Boolean(live || streaming)
  const tr = useThoughtTranslation(text, {
    active: convoActive && !isStreaming && inView,
    priority: manual === true && inView,
  })
  if (live) return null // (said under the steps, as the step under way)
  const translated = tr.status === 'done' && !!tr.text
  const isSummary = tr.mode === 'summarize'
  const isTranslating = !isStreaming && (tr.status === 'loading' || !!tr.pending)
  const hideRawWhileLoading = tr.enabled && isTranslating && !showOrig && !isStreaming
  const loadingLabel = t(isSummary ? 'convo.translate.summarizing' : 'convo.translate.loading')
  const shown = translated && !showOrig ? tr.text! : text
  const title = thoughtTitle(isSummary ? (translated ? tr.text! : text) : shown)
  const isQuotaOrRateErr =
    tr.status === 'error' &&
    (tr.errorCode === 'translate_quota_exceeded' || tr.errorCode === 'translate_rate_limited')
  const showInlineBar =
    (open && !isSummary && (translated || isTranslating || tr.status === 'error')) ||
    (!open && isQuotaOrRateErr)
  const shimmerPlaceholder = (
    <div className="convo-thinking-loading" role="status" aria-label={loadingLabel}>
      <span className="convo-thinking-loading-bar is-primary" aria-hidden="true" />
      <span className="convo-thinking-loading-bar is-secondary" aria-hidden="true" />
    </div>
  )
  return (
    <div ref={setEl} className="convo-step is-thought">
      {/* (The mark stands for "thinking": said to a reader by the button's name, not
          by words of its own in the line — copied, or read as its text, the line is its title.) */}
      <div className="convo-thought-head">
        <button
          type="button"
          className="convo-step-head"
          aria-expanded={open}
          aria-label={hideRawWhileLoading ? `${t('convo.thinking')}: ${loadingLabel}` : title ? `${t('convo.thinking')}: ${title}` : undefined}
          onClick={() => setManual(!open)}
        >
          <ThinkIcon size={16} strokeWidth={1.75} className="convo-step-ic" aria-hidden="true" />
          <span className={'convo-step-obj' + (!open && hideRawWhileLoading ? ' convo-thinking-head-loading' : '')}>
            {open ? t('convo.thinking') : hideRawWhileLoading ? loadingLabel : title || t('convo.thinking')}
          </span>
        </button>
        {showInlineBar && (
          <div className="convo-thinking-bar">
            {isTranslating && <span className="convo-thinking-status">{t('convo.translate.loading')}</span>}
            {tr.status === 'error' && <span className="convo-thinking-status" title={tr.error}>{translateErrorLabel(tr.errorCode)}</span>}
            {(translated || isTranslating) && (
              <button
                type="button"
                className="convo-thinking-toggle"
                aria-pressed={showOrig}
                onClick={() => setShowOrig((v) => !v)}
              >
                {t(showOrig ? 'convo.translate.translated' : 'convo.translate.original')}
              </button>
            )}
          </div>
        )}
        {open && isSummary && (translated || isTranslating) && (
          <div className="convo-thinking-bar">
            <button
              type="button"
              className="convo-thinking-toggle"
              aria-pressed={showOrig}
              onClick={() => setShowOrig((v) => !v)}
            >
              {t(showOrig ? 'convo.translate.hideOriginal' : 'convo.translate.showOriginal')}
            </button>
          </div>
        )}
      </div>
      {open && (
        <div className="convo-thinking">
          {isSummary ? (
            <>
              {(showOrig || (!translated && !hideRawWhileLoading)) && <Markdown text={text} />}
              {(translated || isTranslating || tr.status === 'error') && (
                <div className="convo-thinking-summary">
                  <div className="convo-thinking-summary-head">
                    <Sparkles size={12} aria-hidden="true" />
                    <span>{t('convo.translate.summaryLabel')}</span>
                    {/* (Its state in the head's own line, at its end: not run on after the label's words.) */}
                    {isTranslating && <span className="convo-thinking-status">{t('convo.translate.summarizing')}</span>}
                    {tr.status === 'error' && <span className="convo-thinking-status" title={tr.error}>{translateErrorLabel(tr.errorCode)}</span>}
                  </div>
                  {translated ? <Markdown text={tr.text!} /> : isTranslating ? shimmerPlaceholder : null}
                </div>
              )}
            </>
          ) : hideRawWhileLoading ? (
            shimmerPlaceholder
          ) : (
            <Markdown text={shown} />
          )}
          {tr.needsDefaultConsent && <DefaultTranslateConsent model={tr.consentModel} host={tr.disclosureHost} />}
        </div>
      )}
      {!open && tr.needsDefaultConsent && <DefaultTranslateConsent model={tr.consentModel} host={tr.disclosureHost} />}
    </div>
  )
}

export function thoughtTitle(text: string): string {
  return firstLine(text).replace(/^\s*(?:Thinking\s*:?\s*)?/i, '').replace(/^#{1,6}\s+/, '').replace(/^\s*(?:[-*•]|[1-9][.)])\s+/, '').replace(/\*\*([^*]+)\*\*/g, '$1').replace(/`([^`]+)`/g, '$1').trim()
}

// Of a command that failed, its exit code (Claude Code's result begins so).
const exitCode = (tool: ConvoTool) => (tool.error ? /^Exit code (\d{1,3})\b/.exec(tool.result ?? '')?.[1] : undefined)

type ToolWithArtifact = ConvoTool & {
  artifact_summary?: string
  artifact_feedback?: boolean
  artifact_user?: boolean
}

function splitRecommendedLabel(label: string): { text: string; recommended: boolean } {
  const leading = /^\s*(?:\(recommended\)|（推荐）|\(推荐\))\s*/i
  if (leading.test(label)) {
    return { text: label.replace(leading, '').trim() || label.trim(), recommended: true }
  }
  const trailing = /\s*(?:\(recommended\)|（推荐）|\(推荐\))\s*$/i
  if (trailing.test(label)) {
    return { text: label.replace(trailing, '').trim() || label.trim(), recommended: true }
  }
  return { text: label, recommended: false }
}

function ArtifactBanner({
  path,
  summary,
  feedback,
  onCopy,
}: {
  path?: string
  summary?: string
  feedback?: boolean
  onCopy: (s: string) => void
}) {
  const acts = useContext(FileActsOf)
  const full = path ? fullPath(path) : undefined
  const whole = full ?? path ?? ''
  const name = whole ? baseName(whole) : t('convo.artifact.badge')
  const canPreview = !!acts && !!full && previewable(full)
  return (
    <div className="convo-artifact-card">
      <div className="convo-artifact-head">
        <div className="convo-artifact-id">
          <FileText size={15} className="convo-artifact-ic" aria-hidden="true" />
          <span className="convo-artifact-name" title={whole || undefined}>
            {canPreview ? (
              <button type="button" className="convo-artifact-name-btn" onClick={() => acts!.view(full!)}>
                {name}
              </button>
            ) : (
              name
            )}
          </span>
          <span className="convo-artifact-pill">{t('convo.artifact.badge')}</span>
          {feedback && <span className="convo-artifact-pill is-review">{t('convo.artifact.reviewRequested')}</span>}
        </div>
        <div className="convo-artifact-acts">
          {canPreview && (
            <button type="button" className="convo-artifact-preview-btn" onClick={() => acts!.view(full!)}>
              <Eye size={13} aria-hidden="true" />
              <span>{t('convo.artifact.preview')}</span>
            </button>
          )}
          {path && <FileHeadTools path={path} onCopy={onCopy} omitPreview={canPreview} />}
        </div>
      </div>
      {summary && <p className="convo-artifact-summary">{summary}</p>}
    </div>
  )
}

type ToolRowStatusMeta = { kind: 'waiting' | 'running'; text: string; secs?: string }
type ToolUnfinishedState = 'running' | 'queued' | 'waiting' | 'unfinished'

function ToolRow({
  tool,
  stepKey,
  storageKey,
  onCopy,
  live,
  statusMeta,
  unfinishedState,
  hlQuery,
  turnKey,
  onOpenFileDiff,
  onDraft,
}: {
  tool: ConvoTool
  stepKey?: string
  storageKey?: string
  onCopy: (s: string) => void
  live?: boolean
  statusMeta?: ToolRowStatusMeta
  unfinishedState?: ToolUnfinishedState
  hlQuery?: string
  turnKey?: string
  onOpenFileDiff?: (turnKey: string, path?: string) => void
  onDraft?: (text: string) => void
}) {
  const openSub = useContext(OpenSub)
  const subReadOnlyHint = useContext(SubReadOnlyHint)
  const openAll = useContext(OpenAllOf)
  const wantFull = openAll >= 2
  // When storageKey is explicitly provided (including '' for unscoped missing-id
  // tools), honor it verbatim so missing-id steps never leak across sessions.
  const keyId = storageKey !== undefined ? storageKey : (tool.id ?? '')
  // (Opened or shown in full: kept by the call, so it is so when its
  // conversation is shown again, as where it was read is; Ctrl+O level 2
  // overrides to open+full and cycling resets manual overrides.)
  const [openManual, setOpenManual] = useState<boolean | null>(() => {
    const kept = toolShown.get(keyId)
    return kept ? kept.open : null
  })
  const [fullManual, setFullManual] = useState<boolean | null>(() => {
    const kept = toolShown.get(keyId)
    return kept ? kept.full : null
  })
  const [detailFullManual, setDetailFullManual] = useState<boolean | null>(null)
  const prevOpenAll = useRef(openAll)
  useEffect(() => {
    if (prevOpenAll.current !== openAll) {
      prevOpenAll.current = openAll
      setOpenManual(null)
      setFullManual(null)
      setDetailFullManual(null)
    }
  }, [openAll])
  const open = openManual ?? wantFull
  const full = fullManual ?? wantFull
  const detailFull = detailFullManual ?? wantFull
  const hasActiveHl = Boolean(hlQuery?.trim())
  const setOpen = (v: boolean) => {
    setOpenManual(v)
    keepShown(keyId, { open: v, full })
  }
  const setFull = (v: boolean) => {
    setFullManual(v)
    keepShown(keyId, { open, full: v })
  }
  // Self-contained O(N) chunk slicer so oversized expanded tool outputs
  // (>400 lines or >24,000 chars) mount only the first 200 lines / 16,000 chars
  // on initial expand without allocating a giant `.split('\n')` array.
  const sliceChunk = (raw: string) => {
    const LINE_THRESHOLD = 400
    const CHAR_THRESHOLD = 24_000
    const CHUNK_LINES = 200
    const CHUNK_CHARS = 16_000
    const len = raw.length
    let nlCount = 0
    let pos = 0
    let cutAt = -1
    let cutLines = 0
    let stopChunk = false
    while (pos < len) {
      const nl = raw.indexOf('\n', pos)
      if (nl < 0) break
      nlCount++
      if (!stopChunk) {
        if (nl <= CHUNK_CHARS && nlCount <= CHUNK_LINES) {
          cutAt = nl
          cutLines = nlCount
        } else {
          stopChunk = true
        }
      }
      pos = nl + 1
    }
    const rawSegments = nlCount + 1
    const totalLines = len > 0 && raw.charCodeAt(len - 1) === 10 ? nlCount : rawSegments
    const hasMoreThan12 = rawSegments > 12
    if (totalLines <= LINE_THRESHOLD && len <= CHAR_THRESHOLD) {
      return { truncated: false, text: raw, remainingLines: 0, hasMoreThan12 }
    }
    let fallbackCut = Math.min(len, CHUNK_CHARS)
    if (fallbackCut > 0 && fallbackCut < len) {
      const hi = raw.charCodeAt(fallbackCut - 1)
      if (hi >= 0xd800 && hi <= 0xdbff) fallbackCut--
    }
    const preview = cutAt > 0 ? raw.slice(0, cutAt) : raw.slice(0, fallbackCut)
    const shownLines = cutAt > 0 ? cutLines : 1
    return {
      truncated: true,
      text: preview,
      remainingLines: Math.max(0, totalLines - shownLines),
      hasMoreThan12: true,
    }
  }
  const objRef = useRef<HTMLSpanElement>(null)
  const [shine, setShine] = useState<HTMLSpanElement | null>(null)
  useRunWhileSeen(shine, statusMeta?.kind === 'running')
  const [clipped, setClipped] = useState(false) // (opened while the line cut its object short)
  const v = verbOf(tool.name)
  const obj = object(tool)
  const cat = category(tool.name)
  const StepMark = stepIcon(tool)
  // (A command shown by what it is for, as Claude Code said it.)
  const told = !tool.stdin && v === 'cmd' && !!tool.title?.trim() && obj.text === tool.title
  const isEdit = !!tool.patch || !!tool.same || tool.old !== undefined || tool.new !== undefined
  const code = exitCode(tool)
  // What the line does not show of what it acted on: a command of more
  // lines or longer than a line holds (it shows the first), a subagent's
  // prompt. A file's path is on the line and in its tooltip.
  const d = tool.detail ?? ''
  const hasAsks = Array.isArray(tool.asks) && tool.asks.length > 0
  const artifactTool = tool as ToolWithArtifact
  const artifactSummary = (artifactTool.artifact_summary ?? '').trim()
  const isArtifact = cat === 'edit' && (!!artifactSummary || !!artifactTool.artifact_user)
  const artifactPath = !!d && !d.includes('\n') ? d : undefined
  const more = hasAsks
    ? false
    : cat === 'cmd'
      ? !!tool.title || clipped || d.includes('\n') || d.length > 80 || obj.text !== d
      : cat !== 'edit' && cat !== 'read' && !!d && (!!tool.title || d.includes('\n') || d.length > 60)
  // An edit that went through says so to the model ("The file … has been
  // updated"): nothing for the person. What it changed shows instead (not
  // for a notebook's: its result is all there is of it).
  // (A failed command's exit code is on the line: its output goes without it.)
  const receipt = (isEdit && !tool.error && tool.name !== 'NotebookEdit') || (!!tool.answers && !tool.error)
  // (A picture read: shown on its card — not Claude Code's "1 image(s) read" under it.)
  const picRead = cat === 'read' && /^\d+ image\(s\) read\.?$/.test(tool.result?.trim() ?? '')
  const head = tool.done && !receipt && !picRead ? (code ? tool.result?.replace(/^Exit code \d+\n?/, '') : tool.result) : undefined
  // (A long result: its start and its end, what was left out between said
  // on a line of its own; all of it is what shows, is counted, is copied.)
  const tail = head !== undefined ? tool.result_tail : undefined
  const gap = tail ? (tool.omitted ? t('convo.omittedLines', { n: tool.omitted }) : t('convo.omitted')) : ''
  const result = tail ? (head ?? '') + (head && !head.endsWith('\n') ? '\n' : '') + gap + '\n' + tail : head
  const resultSlice = useMemo(
    () => (open && result ? sliceChunk(result) : null),
    [open, result],
  )
  const detailSlice = useMemo(
    () => (open && more && d ? sliceChunk(d) : null),
    [open, more, d],
  )
  if (live) return null // (said on the turn's line, as the step under way)
  const showChunkedResult = Boolean(!full && !hasActiveHl && resultSlice?.truncated)
  const showChunkedDetail = Boolean(!detailFull && !hasActiveHl && detailSlice?.truncated)
  const hasAskResult = !!(result && result.trim())
  const rowStateClass = tool.rejected
    ? ' is-rejected'
    : tool.error
      ? ' is-error'
      : statusMeta?.kind === 'waiting'
        ? ' is-asking'
        : statusMeta?.kind === 'running'
          ? ' is-running'
          : ''
  const editJumpPath = cat === 'edit' && !!d && !d.includes('\n') ? d : ''
  const canJumpEditDiff =
    !statusMeta &&
    cat === 'edit' &&
    Boolean((tool.add ?? 0) > 0 || (tool.del ?? 0) > 0) &&
    Boolean(turnKey && editJumpPath && onOpenFileDiff)
  const canDraftCmdFix =
    !statusMeta &&
    v === 'cmd' &&
    !!tool.done &&
    !!tool.error &&
    !tool.rejected &&
    !!onDraft
  const hasHeadActs = canJumpEditDiff || canDraftCmdFix
  return (
    <div className={'convo-step' + rowStateClass + (hasHeadActs ? ' has-head-acts' : '')} data-tool={tool.id} data-step-key={stepKey}>
      <button
        type="button"
        className={'convo-step-head' + (statusMeta ? ' is-live' + (statusMeta.kind === 'waiting' ? ' is-asking' : '') : '')}
        aria-expanded={open}
        onClick={() => {
          const el = objRef.current
          if (!open) setClipped(!!el && el.scrollWidth > el.clientWidth + 1)
          setOpen(!open)
        }}
        title={cat === 'cmd' ? firstLine(d) : d || tool.title}
      >
        <StepMark size={16} strokeWidth={1.75} className="convo-step-ic" aria-hidden="true" />
        {statusMeta?.kind === 'waiting' ? (
          <>
            <span ref={objRef} className="convo-step-obj convo-asking-text" data-tool-status="waiting">{statusMeta.text}</span>
            {statusMeta.secs && <span className="convo-live-time">{t('convo.waitedFor', { d: statusMeta.secs })}</span>}
          </>
        ) : statusMeta?.kind === 'running' ? (
          <>
            <span
              ref={(el) => {
                objRef.current = el
                setShine(el)
              }}
              className="convo-step-obj convo-shimmer"
              data-tool-status="running"
            >
              {statusMeta.text}
            </span>
            {statusMeta.secs && <span className="convo-live-time">{statusMeta.secs}</span>}
          </>
        ) : (
          <>
            {/* (The verb, but where the line goes on with what it is for in words — a command Claude Code said the purpose of — the mark
                says it alone: "Run local server…" is not to be read after "Run". It is kept for the screen reader.) */}
            <span className={told ? 'sr-only' : 'convo-step-verb'}>{tool.stdin ? stdinSaid(tool.stdin).verb : toolVerbLabel(tool.name)}</span>
            <span ref={objRef} className={'convo-step-obj' + (obj.code ? ' is-code' : '')}>{v === 'cmd' && obj.code ? <Code text={obj.text} lang="bash" /> : obj.text}</span>
            {cat === 'edit' && !canJumpEditDiff && <LineCounts add={tool.add ?? 0} del={tool.del ?? 0} />}
            {tool.rejected ? (
              <span className="convo-rejected" data-tool-status="rejected">
                <Ban size={13} aria-hidden="true" />
                {t('convo.toolRejected')}
              </span>
            ) : tool.error ? (
              <span className="convo-failed" data-tool-status="failed">{code ? t('convo.exitCode', { n: code }) : t('convo.toolFailed')}</span>
            ) : tool.done ? (
              <span className="convo-step-ok" data-tool-status="ok" title={t('convo.toolOk')}>
                <Check size={13} strokeWidth={2} aria-hidden="true" />
                <span className="sr-only">{t('convo.toolOk')}</span>
              </span>
            ) : unfinishedState === 'waiting' ? (
              <span className="convo-step-waiting" data-tool-status="waiting">{t('convo.status.blocked')}</span>
            ) : unfinishedState === 'queued' ? (
              <span className="convo-step-queued" data-tool-status="queued">{t('convo.toolQueued')}</span>
            ) : unfinishedState === 'unfinished' ? (
              <span className="convo-step-unfinished" data-tool-status="unfinished">{t('convo.toolNotFinished')}</span>
            ) : (
              <span className="convo-step-running" data-tool-status="running">{t('convo.running')}</span>
            )}
          </>
        )}
      </button>
      {canJumpEditDiff && (
        <button
          type="button"
          className="convo-lines-btn"
          title={t('convo.jumpFileDiff', { path: editJumpPath })}
          aria-label={t('convo.jumpFileDiff', { path: editJumpPath })}
          onClick={(e) => {
            e.stopPropagation()
            onOpenFileDiff!(turnKey!, editJumpPath)
          }}
        >
          <LineCounts add={tool.add ?? 0} del={tool.del ?? 0} />
        </button>
      )}
      {canDraftCmdFix && (
        <button
          type="button"
          className="link-btn convo-step-fix-btn"
          title={t('convo.shell.draftFixTitle')}
          onClick={(e) => {
            e.stopPropagation()
            const parsedCode = Number(code)
            onDraft!(
              buildFailureFixDraft({
                cmd: d || tool.title || '',
                exitCode: Number.isFinite(parsedCode) && parsedCode !== 0 ? parsedCode : 1,
                stderr: result || undefined,
              }),
            )
          }}
        >
          <Wrench size={12} aria-hidden="true" />
          <span>{t('convo.shell.draftFix')}</span>
        </button>
      )}
      {isArtifact && (
        <ArtifactBanner
          path={artifactPath}
          summary={artifactSummary || undefined}
          feedback={!!artifactTool.artifact_feedback}
          onCopy={onCopy}
        />
      )}
      {shouldShowSwarmCard(tool.swarm) && <SwarmCard swarm={tool.swarm} />}
      {open && (
        <div className="convo-step-body">
          {(cat === 'read' || (cat === 'edit' && !isArtifact)) && !!d && !d.includes('\n') && <FileCard path={d} onCopy={onCopy} />}
          {more && (
            <>
              <div className="convo-pre-wrap">
                <pre className="convo-pre">
                  {showChunkedDetail && detailSlice ? (
                    <>
                      {v === 'cmd' ? <Code text={detailSlice.text} lang="bash" /> : detailSlice.text}
                      {'\n'}
                      <span className="convo-more">
                        {detailSlice.remainingLines > 0 ? t('convo.moreLines', { n: detailSlice.remainingLines }) : t('convo.cut')}
                      </span>
                    </>
                  ) : v === 'cmd' ? (
                    <Code text={d} lang="bash" />
                  ) : (
                    d
                  )}
                </pre>
                <button type="button" className="md-code-copy" onClick={() => onCopy(d)}>{t('common.copy')}</button>
              </div>
              {showChunkedDetail && (
                <button type="button" className="link-btn" data-tool-detail-expand-all="" onClick={() => setDetailFullManual(true)}>
                  {t('convo.showAll')}
                </button>
              )}
            </>
          )}
          {tool.agent_id && openSub ? (
            <button type="button" className="link-btn convo-sub-open" onClick={() => openSub({ agent: tool.agent_id!, title: tool.title || firstLine(tool.detail ?? '') })}>
              {t('sub.open')}
            </button>
          ) : tool.agent_id && subReadOnlyHint ? (
            <span className="convo-older" title={subReadOnlyHint}>{subReadOnlyHint}</span>
          ) : null}
          {hasAsks && (
            <dl className="convo-ask-answers is-card">
              {tool.asks!.map((a, i) => {
                const ans = tool.answers ? tool.answers[i] : undefined
                const opts = a.options ?? []
                return (
                  <div key={i} className="convo-ask-item">
                    <dt className="convo-ask-q">
                      {tool.asks!.length > 1 && <span className="convo-ask-idx">{i + 1}</span>}
                      {a.header && <span className="convo-ask-hdr">{a.header}</span>}
                      <span className="convo-ask-q-text">{a.question}</span>
                    </dt>
                    {!tool.answers && opts.length > 0 && (
                      <ul className="convo-ask-opts">
                        {opts.map((o, j) => {
                          const parsed = splitRecommendedLabel(o.label)
                          return (
                            <li key={j} className="convo-ask-opt">
                              <span className="convo-ask-opt-num">{j + 1}</span>
                              <span className="convo-ask-opt-main">
                                <span className="convo-ask-opt-label">{parsed.text}</span>
                                {parsed.recommended && <span className="convo-ask-rec-pill">{t('convo.ask.recommended')}</span>}
                                {o.description && <span className="convo-ask-desc">{o.description}</span>}
                              </span>
                            </li>
                          )
                        })}
                      </ul>
                    )}
                    {tool.answers ? (
                      <dd className={'convo-ask-ans' + (!ans ? ' is-unanswered' : '')}>{ans || t('ask.notAnswered')}</dd>
                    ) : tool.rejected ? (
                      <dd className="convo-ask-ans is-unanswered">{t('convo.toolRejected')}</dd>
                    ) : !tool.done ? (
                      unfinishedState !== 'unfinished' && unfinishedState !== 'queued' ? (
                        <dd className="convo-ask-ans is-pending">{t('convo.ask.waiting')}</dd>
                      ) : null
                    ) : !hasAskResult ? (
                      <dd className="convo-ask-ans is-unanswered">{t('ask.notAnswered')}</dd>
                    ) : null}
                  </div>
                )
              })}
            </dl>
          )}
          {tool.plan && (
            // (The plan put to the person, whole: as its card showed it, and after.)
            <div className="convo-ask-plan convo-md">
              <Markdown text={tool.plan} />
            </div>
          )}
          {tool.same ? <div className="convo-result-head">{t('convo.noChange')}</div> : tool.patch ? <Hunks hunks={tool.patch} cut={tool.patch_cut} /> : isEdit && <Diff old={tool.old ?? ''} new={tool.new ?? ''} />}
          {!tool.done ? (
            v === 'plan' ? null : (
              <div className="convo-result-head">
                {statusMeta?.kind === 'waiting' || unfinishedState === 'waiting'
                  ? t('convo.status.blocked')
                  : unfinishedState === 'queued'
                    ? t('convo.toolQueued')
                    : unfinishedState === 'unfinished'
                      ? t('convo.toolNotFinished')
                      : t('convo.running')}
              </div>
            )
          ) : result ? (
            <>
              <div className="convo-result-head">
                {t('convo.output', { n: Math.max(0, (tool.result_lines ?? 0) - (code && head !== tool.result ? 1 : 0)) })}
                {tool.truncated && <span> · {t(tail ? 'convo.cutMiddle' : 'convo.cut')}</span>}
              </div>
              <div className="convo-pre-wrap">
                <pre className={'convo-pre convo-result' + (full ? ' is-full' : '')}>
                  {showChunkedResult && resultSlice ? (
                    <>
                      {resultSlice.text}
                      {'\n'}
                      <span className="convo-more">
                        {resultSlice.remainingLines > 0 ? t('convo.moreLines', { n: resultSlice.remainingLines }) : t('convo.cut')}
                      </span>
                    </>
                  ) : tail ? (
                    <>
                      {head && !head.endsWith('\n') ? head + '\n' : head}
                      <span className="convo-omitted">{gap}</span>
                      {'\n' + tail}
                    </>
                  ) : (
                    result
                  )}
                </pre>
                <button type="button" className="md-code-copy" onClick={() => onCopy(result)}>{t('common.copy')}</button>
              </div>
              {!full && (showChunkedResult || resultSlice?.hasMoreThan12) && (
                <button type="button" className="link-btn" data-tool-expand-all="" onClick={() => setFull(true)}>{t('convo.showAll')}</button>
              )}
            </>
          ) : (
            !receipt && !picRead && (
              <div className="convo-result-head">
                {tool.images
                  ? tool.images === 1
                    ? t('convo.gotImagesOne')
                    : t('convo.gotImages', { n: tool.images })
                  : tool.refs
                    ? tool.refs === 1
                      ? t('convo.gotToolsOne')
                      : t('convo.gotTools', { n: tool.refs })
                    : t('convo.noOutput')}
              </div>
            )
          )}
        </div>
      )}
    </div>
  )
}

// Whether an edit made the file: Claude Code's Write says so in its result
// ("File created successfully"); a patch that adds a whole file (Codex's
// "*** Add File") is one hunk from line 0 of nothing but added lines. Not
// "a Write with no patch": that may have written over a file there before.
const madeFile = (tool: ConvoTool): boolean =>
  (tool.name === 'Write' && /^File created successfully/i.test(tool.result ?? '')) ||
  (!!tool.patch && tool.patch.length === 1 && tool.patch[0].old_start === 0 && tool.patch[0].lines.every((l) => l[0] === '+'))

// A file a turn made anew: all of it, as added lines.
const created = (tool: ConvoTool): ConvoHunk[] | undefined => {
  if (tool.name !== 'Write' || tool.patch || tool.same || !tool.new) return undefined
  const lines = tool.new.replace(/\n$/, '').split('\n')
  return [{ old_start: 0, new_start: 1, lines: lines.map((l) => '+' + l) }]
}

// The changes a turn made, beside the thread (over it, where narrow): its
// files, each with its edits in order.
function ChangesPanel({ edits, focus, onClose, active, onCopy }: { edits: Edits; focus?: string; onClose: () => void; active: boolean; onCopy: (s: string) => void }) {
  const box = useRef<HTMLDivElement>(null)
  const panel = useRef<HTMLElement>(null)
  // (Opened, the keys go to it; closed, back where they were.)
  useEffect(() => {
    const prev = document.activeElement as HTMLElement | null
    panel.current?.focus({ preventScroll: true })
    return () => {
      if (prev?.isConnected) prev.focus({ preventScroll: true })
    }
  }, [])
  useEffect(() => {
    const el = focus ? box.current?.querySelector(`[data-file="${CSS.escape(focus)}"]`) : null
    el?.scrollIntoView({ block: 'start' })
  }, [focus])
  useEffect(() => {
    if (!active) return // (behind a terminal tab: its Escape is the terminal's)
    const onKey = (e: KeyboardEvent) => {
      const el = e.target as HTMLElement | null
      if (e.key !== 'Escape' || (el && (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA') && !el.classList.contains('xterm-helper-textarea'))) return
      if (modalShown('[aria-modal="true"], [role="menu"]')) return
      e.preventDefault()
      e.stopPropagation()
      onClose()
    }
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  }, [onClose, active])
  return (
    <aside className="convo-panel" aria-label={t('convo.changesTitle')} tabIndex={-1} ref={panel}>
      <div className="convo-panel-head">
        <div className="convo-panel-headtext">
          <h2 className="convo-panel-title">{t('convo.changesTitle')}</h2>
          {(() => {
            const { totalFiles, allDeletedUncounted, uncountedNote } = describeEditsBadge(edits, t)
            return (
              <span className="convo-panel-sub">
                {t(totalFiles === 1 ? 'convo.changes1' : 'convo.changes', { n: totalFiles })}
                {allDeletedUncounted ? (
                  <span className="convo-del-tag">{t('convo.deletedFile')}</span>
                ) : (
                  <LineCounts add={edits.add} del={edits.del} />
                )}
                {uncountedNote && <span className="convo-edits-uncounted"> · {uncountedNote}</span>}
              </span>
            )
          })()}
        </div>
        <button type="button" className="icon-btn" onClick={onClose} aria-label={t('common.close')} title={t('common.close') + ' (Esc)'}>
          <X size={18} />
        </button>
      </div>
      {/* (A list to go to each file by: only where there is more than one.) */}
      {edits.files.length > 1 && <div className="convo-panel-files">
        {edits.files.map((f) => (
          <button key={f.path} type="button" className="convo-changes-file" onClick={() => box.current?.querySelector(`[data-file="${CSS.escape(f.path)}"]`)?.scrollIntoView({ block: 'start', behavior: matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth' })} title={f.path}>
            <span className="convo-changes-path">{shortPath(f.path)}</span>
            {f.deleted && f.uncounted && f.add === 0 && f.del === 0 ? (
              <span className="convo-del-tag">{t('convo.deletedFile')}</span>
            ) : (
              <LineCounts add={f.add} del={f.del} />
            )}
          </button>
        ))}
      </div>}
      <div className="convo-panel-body" ref={box}>
        {edits.files.map((f) => (
          <section key={f.path} className="convo-panel-file" data-file={f.path}>
            {/* (Its name to know it by, its folder after it — whole on hover — what
                it gained and lost, and what can be done with it, as icons.) */}
            <div className="convo-panel-file-head" title={f.path}>
              <FileTypeIcon name={baseName(f.path)} />
              <span className="convo-panel-file-name">{baseName(f.path)}</span>
              <span className="convo-panel-file-dir">{shortPath(f.path.slice(0, f.path.lastIndexOf('/') + 1) || '/')}</span>
              {madeFile(f.tools[0]) && <span className="convo-new-tag">{t('convo.newFile')}</span>}
              {f.deleted && <span className="convo-del-tag">{t('convo.deletedFile')}</span>}
              {!(f.deleted && f.uncounted && f.add === 0 && f.del === 0) && <LineCounts add={f.add} del={f.del} />}
              <FileHeadTools path={f.path} onCopy={onCopy} />
            </div>
            {f.tools.map((tl, i) => {
              const h = tl.patch ?? created(tl)
              return (
                <div key={i} className={'convo-panel-edit' + (madeFile(tl) ? ' is-new' : '')}>
                  {f.tools.length > 1 && <div className="convo-hunk-gap">{t('convo.editN', { n: i + 1 })}</div>}
                  {tl.same ? (
                    <div className="convo-hunk-gap">{t('convo.noChange')}</div>
                  ) : h?.length ? (
                    <Hunks hunks={h} cut={tl.patch_cut} />
                  ) : isDeleteWithoutLines(tl) ? (
                    <div className="convo-hunk-gap">{t('convo.deletedNoLines')}</div>
                  ) : tl.patch_cut ? (
                    <div className="convo-hunk-gap">{t('convo.patchCut')}</div>
                  ) : (
                    <Diff old={tl.old ?? ''} new={tl.new ?? ''} />
                  )}
                </div>
              )
            })}
          </section>
        ))}
      </div>
    </aside>
  )
}

function Diff({ old, new: nw }: { old: string; new: string }) {
  const rows: [string, string][] = []
  if (old) for (const l of old.split('\n')) rows.push(['del', l])
  if (nw) for (const l of nw.split('\n')) rows.push(['add', l])
  const shown = rows.slice(0, 60)
  return (
    <pre className="convo-pre convo-diff">
      {shown.map(([k, l], i) => (
        <span key={i} className={'convo-' + k}>
          {(k === 'del' ? '- ' : '+ ') + l + '\n'}
        </span>
      ))}
      {rows.length > shown.length && <span className="convo-more">{t('convo.moreLines', { n: rows.length - shown.length })}</span>}
    </pre>
  )
}

function AcpLivePreview({ live }: { live: ConvoAcpLive }) {
  const [thoughtOpen, setThoughtOpen] = useState(false)
  const hasThought = Boolean(live.thought && live.thought.trim())
  const hasText = Boolean(live.text && live.text.trim())
  const tools = live.tools ?? []
  const isEmptyStreaming = !hasThought && !hasText && tools.length === 0
  if (isEmptyStreaming && live.phase !== 'streaming') return null
  return (
    <div className="convo-acp-live" data-phase={live.phase}>
      {isEmptyStreaming && (
        <div className="convo-acp-live-gen" role="status">
          <span className="convo-spin" aria-hidden="true" />
          <span>{t('convo.acp.generating')}</span>
        </div>
      )}
      {hasThought && (
        <div className="convo-acp-live-thought">
          <button
            type="button"
            className="link-btn convo-acp-live-thought-toggle"
            aria-expanded={thoughtOpen}
            onClick={() => setThoughtOpen((v) => !v)}
          >
            <ChevronRight size={13} className={'convo-acp-live-chev' + (thoughtOpen ? ' is-open' : '')} aria-hidden="true" />
            <span>{t('convo.acp.liveThinking')}</span>
          </button>
          {thoughtOpen && <pre className="convo-pre convo-acp-live-thought-body">{live.thought}</pre>}
        </div>
      )}
      {tools.length > 0 && (
        <div className="convo-acp-live-tools">
          {tools.map((tl) => {
            const done = tl.status === 'completed' || tl.status === 'done'
            const failed = tl.status === 'failed' || tl.status === 'error'
            return (
              <div
                key={tl.tool_call_id}
                className={'convo-acp-live-tool' + (done ? ' is-done' : failed ? ' is-failed' : ' is-running')}
              >
                <span className="convo-acp-live-tool-ic" aria-hidden="true">
                  {done ? <Check size={12} /> : failed ? <TriangleAlert size={12} /> : <span className="convo-spin" />}
                </span>
                <span className="convo-acp-live-tool-name">{tl.title || tl.name}</span>
                {tl.locations && tl.locations.length > 0 && (
                  <code className="convo-acp-live-tool-loc">{tl.locations[0]}</code>
                )}
              </div>
            )
          })}
        </div>
      )}
      {hasText && (
        <div className="convo-acp-live-text convo-md">
          <Markdown text={live.text!} />
        </div>
      )}
    </div>
  )
}

export { listOrder, type ConvoListRow, duration, when }
