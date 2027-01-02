import { useTaskAsked } from '../terminal/bgTaskOpen'
import { memo, useCallback, useContext, Activity, useEffect, useImperativeHandle, useLayoutEffect, useMemo, useReducer, useRef, useState, useSyncExternalStore, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { ArrowDown, ArrowLeftRight, ArrowUp, ArrowUpDown, ArrowUpToLine, Check, ChevronLeft, CircleDot, CircleStop, Code2, Columns2, Copy, CornerRightUp, ExternalLink, Eye, FoldVertical, Gauge, GitBranch, GitFork, Globe, History, Languages, ListPlus, Maximize2, MessageSquarePlus, Paperclip, Pencil, Pin, PinOff, Plus, Power, RotateCcw, RotateCw, Rows2, Square, SquareSlash, SquareTerminal, Link2, TextCursorInput, Trash2, Unlink } from 'lucide-react'
import { isBusyErrorCode, isPaneOwnershipErrorCode, NOTHING_PRESSED } from '../terminal/busyCode'
import { showClaudeBangHint } from '../terminal/bangHint'
import { composerEnterAction, sendNowShortcutLabel } from '../terminal/sendNowKeys'
import { formatComposerSendTip, resolveComposerSendTips, resolveComposerStopAttrs, resolveComposerStopPlacement } from '../terminal/composerSendTip'
import { ComposerActionBtn } from '../terminal/ComposerActionBtn'
import { api, ApiError, authGen, errorText, onAuthChange, uploadFile, type Host, type SessionInfo } from '../api'
import {
  clearActiveColdStartCorraldSteps,
  getActiveColdStartCorraldStep,
  setActiveColdStartCorraldStep,
  subscribeColdStartCorraldStep,
  type ActiveColdStartCorraldStep,
} from '../corraldLogic'

onAuthChange(() => clearActiveColdStartCorraldSteps())
import { randomUUID } from '../lib/uuid'
import { registerDraftCheck, registerReloadBlocker } from '../leaveGuard'
import { bindLoadRetryBrowserEvents, createLoadRetryController } from '../loadRetry'
import { estimateSize, useConnect } from '../connect'
import { isObservedSession, observedSourceLabel } from '../terminal/observerDeltaLogic'
import type { InboxLiveBinding } from '../terminal/InboxDetailPane'
import type { InboxReturnOrigin } from '../terminal/InboxReturnBar'
import type { InboxOpenWorkbenchMeta, InboxReturnExpectedItem } from '../terminal/InboxWorkspaceView'
import { HostProjectTree } from '../terminal/HostProjectTree'
import {
  DEFAULT_SNOOZE_MS,
  buildInboxV2Projection,
  canonicalInboxServerKey,
  findAutoArchiveDoneDeliveries,
  isWorkbenchConvoReadyForAutoArchive,
  lookupInboxPersistedState,
  resolveInboxDeepLink,
  type InboxAgentInput,
  type InboxFilterKind,
  type InboxQueueItem,
  type InboxTabKind,
} from '../terminal/inboxPolicy'
import type { HostTreeAgentInput } from '../terminal/hostTreePolicy'
import { refreshInboxState, snoozeInboxAgent, useInboxStore } from '../terminal/inboxStore'
import { agentsEmptyMessageKey, canCreateAgentInSessions, classifyAgentsEmptyState, pickHerdrReadyHosts, pickInstallHerdrTarget, pickPlainSessionHostIds, plainOnlyNeedsMuxInstall } from '../terminal/accessHint'
import { filterWorkbenchSessions } from './m1HostAccessLogic'
import { classifyMissingAgentView } from '../terminal/agentMissingState'
import { diagIssueKey, hostDiagnosticsHref, pickAgentsEmptyDiagHint, pickConvoUnsupportedDiagHint } from '../terminal/hostDiagnostics'
import { AppLink, openInNewTab } from '../components/AppLink'
import { useSession } from '../app'
import { getI18nRev, getLang, hasKey, relTime, t, type I18nKey } from '../i18n'
import { navigate, onNavigate } from '../router'
import { consumeAlertAnswerError, heldOpen, onAlertAnswerError, onHeldOpen, onOpenRequest, setAgentsWindowProbe, takeHeld } from '../notifyopen'
import { offerAlerts } from '../push'
import { isDark, maxPinned, refreshChromeColor, setChromeColor, setPrefs, usePrefs, getPrefs } from '../prefs'
import { isAgentsWorkbenchPath, primaryNavHref } from '../routePolicy'
import { CorralMascot } from '../components/CorralMascot'
import {
  AUTO_SEND_ACTIVE_WINDOW_MS,
  AUTO_SEND_RETRY_DELAY_MS,
  createFreshDraftState,
  FIRST_MSG_REFRESH_DELAYS_MS,
  FIRST_MSG_SESSION_REFRESH_DELAYS_MS,
  hasSubstantialDraftInput,
  hasUnsavedDraftContent,
  isDraftTabKey,
  isPendingAutoSendActive,
  isTransientAutoSendStartupError,
  makeDraftTabKey,
  matchesPinnedAutoSendBind,
  shouldRetryAutoSend,
  type DraftTabSnapshot,
  type PendingAutoSendRecord,
} from '../terminal/draftTabPolicy'
import {
  readMobileAgentsView,
  shouldRenderMobilePhoneList,
  shouldShowMobileEmptyInboxSwitcher,
  shouldShowMobileNewAgentFab,
  writeMobileAgentsView,
  type MobileAgentsView,
} from '../terminal/mobileRoundTripPolicy'
import { local } from '../storage'
import { CLOSE_MENUS, Confirm, copyText, Dialog, isModalBackdropOpen, Menu, MenuLayer, useFocusTrap, useToast, type MenuItem, type ToastAction } from '../components/ui'
import { CorraldSideBannerContext, useCorraldHintController } from '../components/CorraldHintBanner'
import { chromeVars, corralDark, corralLight } from '../terminal/themes'
import { hostHistorySupported } from '../terminal/hostHistoryPolicy'
import { CardNotice, invalidateClaudeCardScope, useClaudeCard, type ClaudeCard } from '../terminal/cardNotice'
import { attachedIn, getDraft, keepDraft, keepPaste, keepSent, keptSent, showDraft, subscribeDraftKey, unsendable } from '../terminal/drafts'
import { canUpgradePaneLessDraftKey, migrateDraftOnKeyChange, resolveComposerNonEmpty, selectPrefetchTargets, type ComposerController } from '../terminal/composerController'
import { buildAgentHistory, composerHistoryKeyDirection, stepComposerHistory } from '../terminal/composerHistory'
import { geminiPath, shellPath, type LineSpan } from '../terminal/paths'
import type { DockSink } from '../terminal/dock'
import { useCompletion } from '../terminal/Completion'
import { PanelWindow } from '../terminal/PanelWindow'
import { AgyProactiveFeedbackCard, AgyWorkspaceTrustCard, type AgySurveyChoice } from '../terminal/AgyNativeCards'
import { convoTarget, herdrTarget, InlineReply } from '../terminal/ReplyDialog'
import { classifyAgySlashCommand, type AgyRunsKind } from '../terminal/agySlash'
import { resolveOpenTerminalPane } from '../terminal/readonlyApprovalLogic'
import { applyConfirmedReceiptForLiveContext, formatReceiptText, mergeApprovalReceiptList, mergeApprovalReceipts, receiptMatchesConversation } from '../terminal/approvalReceiptLogic'
import { createDevinTransientNotice, DEVIN_TRANSIENT_NOTICE_TTL_MS, formatDevinOutcomeText, isDevinTransientNoticeActive, type DevinTransientNotice } from '../terminal/devinPermLogic'
import { onPushApprovalReceipt } from '../terminal/pushEvents'
import type { PushApprovalReceipt } from '../terminal/pushEventsLogic'
import { choiceText } from '../terminal/askText'
import { ApprovalStatusIcon, ApprovalStatusRow, outcomeTextFor, StructuredPermissionStack, useActivePermissionOutcome } from '../terminal/structuredPermCard'
import { activeHeldPermissionRequests, isFallbackOutcome, isSubagentPermissionRequest, latestConvoEntryMs, mergeSubagentPermRequests, sameStructuredSessionCtx, shouldSuppressScreenCard } from '../terminal/structuredPermLogic'
import type { SessionOp } from '../terminal/sessionOps'
import { askNewAgent, hasPendingNewAgentAsk, NEW_AGENT, takeNewAgentAsk, type NewAgentAsk, type NewSubagentParent } from '../terminal/newAgentIntent'
import type { CodexRewind, LinkPane, RenameTarget, RewindTarget } from '../terminal/agentOps'
import { isRewindIdle } from '../terminal/rewindIdle'
import { rewindEditedFiles } from '../terminal/rewindFiles'
import { agentWho, ChimeCounter, chime, countsOf } from '../terminal/chime'
import { AgentList, AgentSidePane, BROADCAST_AGENTS, GlobalQuotaOverviewChip, IdleExpandedScopeProvider, SEARCH_FROM, CODEX_EFFORTS, ComposerEnvSlotOf, ComposerEnvTrailingSlot, ComposerHiddenCtx, ComposerModelSlot, ConversationView, WB_SIDE_DRAWER_EVENT, glanceOf, holdSideScroll, isInlineTermViewShown, readConvoSideFolded, setInlineTermViewShown, showConvoSidebar, subscribeInlineTermViews, waitKindOfKept, writeConvoSideFolded, type ConvoAgent, type ConvoLineageBar, type ConvoListRow, type ConvoPending, type ConvoWent, type FileActs, type ModelOpt } from '../terminal/Conversation'
import type { BroadcastTargetOption } from '../terminal/BroadcastDialog'
import {
  broadcastIdentityFromBind,
  broadcastIdentityHasProcess,
  broadcastIdentityMatches,
  broadcastIneligibleI18nKey,
  evaluateBroadcastTarget,
  pinBroadcastBind,
  type BroadcastTargetIdentity,
} from '../terminal/broadcastLogic'
import { classifyConversationSendError, describeConversationRefusal, postConversationSend, prepareConversationSendText, type ConversationSendOutcome } from '../terminal/conversationSend'
import { formatAgentTargetKey } from '../components/inPageAlertSuppress'
import { canSwitchEffort, canSwitchModel, isOpenCodeModelPendingSession } from '../terminal/modelChipPolicy'
import { saveTranslateConfig, useTranslateConfig } from '../terminal/thoughtTranslate'
import { useCode } from '../terminal/CodeDialog'

import { LazyDialogSlot, lazyRetry } from '../components/lazyDialog'
import { LoadFailed } from './lazyPages'

const EMPTY_SESSIONS: SessionInfo[] = []
const ColdStartHostCard = lazyRetry(() => import('../components/ColdStartHostCard').then((m) => ({ default: m.ColdStartHostCard })))
const HerdrInstallDialog = lazyRetry(() => import('../components/HerdrInstallDialog').then((m) => ({ default: m.HerdrInstallDialog })))
const BroadcastDialog = lazyRetry(() => import('../terminal/BroadcastDialog').then((m) => ({ default: m.BroadcastDialog })))
const FilesDialog = lazyRetry(() => import('../terminal/FilesDialog').then((m) => ({ default: m.FilesDialog })))
const PortsDialog = lazyRetry(() => import('../terminal/PortsDialog').then((m) => ({ default: m.PortsDialog })))
const ShareDialog = lazyRetry(() => import('../terminal/ShareDialog').then((m) => ({ default: m.ShareDialog })))
const ForkDialog = lazyRetry(() => import('../terminal/agentOps').then((m) => ({ default: m.ForkDialog })))
const LinkParentDialog = lazyRetry(() => import('../terminal/agentOps').then((m) => ({ default: m.LinkParentDialog })))
const RenameDialog = lazyRetry(() => import('../terminal/agentOps').then((m) => ({ default: m.RenameDialog })))
const RewindDialog = lazyRetry(() => import('../terminal/agentOps').then((m) => ({ default: m.RewindDialog })))
const PictureDialog = lazyRetry(() => import('../terminal/picture').then((m) => ({ default: m.PictureDialog })))
const TextPreview = lazyRetry(() => import('../terminal/textPreview').then((m) => ({ default: m.TextPreview })))
import { evaluateAgyModeConversion, isAcpSessionLike, migrateWorkspaceTabInPlace, type AgyConvertEligibility } from '../terminal/agyAcpConvertLogic'
import type { AgyConvertBusyDetails } from '../terminal/AgyAcpConvertDialog'
import type { AgyCorraldSetupRequest } from '../terminal/AgyCorraldSetupDialog'
const AgyAcpConvertDialog = lazyRetry(() => import('../terminal/AgyAcpConvertDialog').then((m) => ({ default: m.AgyAcpConvertDialog })))
const AgyCorraldSetupDialog = lazyRetry(() => import('../terminal/AgyCorraldSetupDialog').then((m) => ({ default: m.AgyCorraldSetupDialog })))
const SessionOpDialog = lazyRetry(() => import('../terminal/sessionOps').then((m) => ({ default: m.SessionOpDialog })))
const NewAgentDialog = lazyRetry(() => import('../terminal/newAgent').then((m) => ({ default: m.NewAgentDialog })))
const NewAgentDraftPane = lazyRetry(() => import('../terminal/newAgent').then((m) => ({ default: m.NewAgentDraftPane })))
const HostHistoryDialog = lazyRetry(() => import('../terminal/hostHistory').then((m) => ({ default: m.HostHistoryDialog })))
const LazyInboxWorkspaceView = lazyRetry(() =>
  import('../terminal/InboxWorkspaceView').then((m) => ({ default: m.InboxWorkspaceView })),
)
const LazyInboxReturnBar = lazyRetry(() =>
  import('../terminal/InboxReturnBar').then((m) => ({ default: m.InboxReturnBar })),
)
const LazyMobileQuotaTriggerButton = lazyRetry(() =>
  import('../terminal/MobileQuotaSheet').then((m) => ({ default: m.MobileQuotaTriggerButton })),
)
const LazyMobileQuotaSheet = lazyRetry(() =>
  import('../terminal/MobileQuotaSheet').then((m) => ({ default: m.MobileQuotaSheet })),
)
const SpeechNoticeDialog = lazyRetry(() =>
  import('../speech/NoticeDialog').then((m) => ({ default: m.SpeechNoticeDialog })),
)
const DictationBar = lazyRetry(() =>
  import('../speech/DictationBar').then((m) => ({ default: m.DictationBar })),
)
const DraftCard = lazyRetry(() => import('../terminal/DraftCard').then((m) => ({ default: m.DraftCard })))
const WorkerAutoCloseBanner = lazyRetry(() =>
  import('../terminal/WorkerAutoCloseBanner').then((m) => ({ default: m.WorkerAutoCloseBanner })),
)
import { hostPicKey, isLogPic, logPic, lookAt, seedPictureBlob, useDownload } from '../terminal/pictureMeta'
import { IMAGE_EXT, isDockImagePath, isSvgPath } from '../terminal/filePreviewMeta'
import { CORRAL_FILE_DRAG_MIME, decodeCorralFileDrag, hasCorralFileDrag } from '../terminal/fileDragPayload'
import {
  classifyClosedTabAvailability,
  popReopenableTab,
  pushClosedTabs,
  syncClosedMissingSince,
  type ClosedTabEntry,
  type ClosedTabStatus,
} from '../terminal/closedTabsStack'
import { isConfirmedLineageSource } from '../terminal/waitingSubagents'
import {
  createWorkerSplitAutoCloseState,
  getWorkerSplitBannerView,
  getWorkerSplitEntry,
  isActiveWorkerStatus,
  isSettledWorkerStatus,
  keepWorkerSplitOpen,
  reconcileWorkerLifecycleStatus,
  registerWorkerSplit,
  removeWorkerSplitEntry,
  shouldCommitWorkerSplitClose,
  syncWorkerSplitStatus,
  type WorkerSplitAutoCloseState,
  type WorkerSplitWorkspaceSnapshot,
} from '../terminal/workerSplitAutoClose'
import { attach, ATTACH_LABEL, attachHostImages, AttachStrip, PICTURE_PATH, takeOut, type Going } from '../terminal/attach'
import { answerable, asking, callOut, fetchConversationBind, keptConvoState, keptEndedCmds, keptEntries, keptScreen, noteOptimisticConvoTitle, onForgetConversations, useConversation, useKeptConvoVersion, type ConvoBind, type ConvoEntry, type ConvoPermissionRequest } from '../terminal/conversation'
import { extractChildReceiptSummary } from '../terminal/childReceipts'
import { questionText, waitKindLabel } from '../terminal/askText'
import { dedupeRowSubtitle, fallbackAgentTitle, resolveTmuxRowLabels, tmuxRowTitle, tmuxRowTitleWithSource, tmuxSessionGroupKey, tmuxSingleSubtitle, tmuxWaitingNow, tmuxWaitTextFromScreen, type TitleSource, type TmuxLabelInput, type TmuxWaitFormatter } from '../terminal/tmuxRow'
import { composerUnboundCopyKey } from '../terminal/convoLocateState'
import { BEGUN_REFRESH_MAX_MS, isBegunRefreshActive, resolveComposerBlockState, type BegunRefreshState } from '../terminal/composerBlockState'
import { pickLiveMuxSessionForRevive, resolveExitedRevivePlan, resolveLiveRestartPlan, type LiveRestartPlan } from '../terminal/reviveExited'
import { ackBg, answeredHerdr, expectSession, herdrRowGen, isExitedAgentsEnabled, isExitedAgentsLoading, isExitedAgentsSettled, noteCachedHosts, paneWaits, isAgy, isCodex, isDevin, isOpenCode, isPi, listAgents, matchQuery, paneName, readCachedHosts, readPersistedAgentTitle, readSessionsNow, readsLog, refreshExitedAgents, setScopedLocationTitle, useDiscoveredShellCount, useRunningSessions, type AgentRow, type AgentStatus } from '../terminal/agents'
import { buildStatusFilterChips, isUnseenDoneRow, isWaitingForUserRow, normalizeProjectPath, reorderPinned, rowFailedOf, rowMatchesQuery, rowTasks, visibleNestedChildKeys, type PhoneStatusFilter, type RowCmds, type RowTask } from '../terminal/agentOrder'
import { applyActivePaneLiveStatus, canMarkConvoSeen, convoLastUserMs, countBgWork, formatBgRunningNote, keepTmuxBg, liveRowCmds, OPTIMISTIC_RENAME_TTL_MS, readTmuxBg, reconcileAgentStatus, reconcileHerdrBgWithEndedNative, resolveAgentBgTasks, resolveAgentDisplayStatus, resolveHerdrKeptOverlay, resolveIdleExpandedScope, shouldUseLiveTabMark, type ActivePaneLiveStatus, type AgentStatusMark, type LiveTabMark, type TmuxBgCacheEntry } from '../terminal/sideState'
import { getCachedWorktreeForDir, getWorktreeCacheVersion, recordAgentWorktreesFromSessions, subscribeWorktreeCache } from '../terminal/worktreeCache'
import { detectWorktreeFromPath, normalizeDirPath, resolveAgentWorktreeBadge } from '../terminal/worktreeLogic'
import { conversationReadable, prefetchConversation } from '../terminal/conversation'
import { holdTermMode, tmuxKey } from '../terminal/chatSend'
import { isCommand, matchMergedSent, queueRows, recentUserEntrySlice, sameMessage, sameSubmissionMessage } from '../terminal/sentSeen'
import { clearDrawnViewPool, DRAWN_MAX, orderDrawnSlotEntries, PREVIEW_POOL_MAX, reconcileDrawnViewPool, type DrawnViewSlot, type VisibleViewRequest } from '../terminal/convoPerf'
import { buildTerminalUrlFromChat } from '../terminal/viewSwitch'
import { MAX_SEND_TEXT, needsPasteNormalize, normalizeSendText } from '../terminal/sendText'
import { classifyConvoExit, isInterruptedReturnedDraft, isInterruptedTurn, shouldShowLocalInterruptNote, type RecentInterrupt } from '../terminal/interruptDraft'
import {
  CORRALD_ALERT_EXITED_POLL_MS,
  CORRALD_ALERT_WAIT_TIMEOUT_MS,
  evaluateCorraldAlertClick,
  type CorraldAlertRequest,
} from '../terminal/corraldAlertTarget'
import {
  isPostAnswerGraceActive,
  POST_ANSWER_GRACE_MS,
  shouldBuildSuggestionAskKey,
  shouldClearModelSwitchError,
  hasActiveInlineRecoveryCard,
  shouldClearSendError,
  shouldHideClaudeCard,
  shouldShowStartingCanvas,
  type PostAnswerGraceSnapshot,
} from '../terminal/uxStaleTransitions'
import {
  advancePendingTimers,
  advanceQueueHandoffState,
  appendPendingSent,
  applySentMissingResult,
  buildArrivingKeyUpgradeMap,
  buildEntriesWithArriving,
  buildUserEntrySubmissions,
  computeMatchedPendingIds,
  computePendingTimerDues,
  dismissPendingSent,
  isQueueHandoffActive,
  QUEUED_CARRY_MAX,
  reconcileStrongSent,
  resolveEffectiveDisplayKey,
  resolveEffectiveSplitKeys,
  shouldShowConvoQueue,
  syncPendingIdleAnchors,
  visibleArrivingBanners,
  type QueuedConsumedCarry,
  type QueueHandoffState,
} from '../terminal/uxQueueProvisional'

// Tracks abnormal exits detected from conversation logs that the user has
// already opened/viewed (keyed by agentKey -> exit signature), so switching
// away does not push the viewed abnormal exit back into "Needs you".
const seenAbnormalLogExits = new Map<string, string>()

function noteAbnormalLogExitSeen(key: string, sig: string) {
  if (!key || !sig) return
  seenAbnormalLogExits.set(key, sig)
  if (seenAbnormalLogExits.size > 200) {
    const first = seenAbnormalLogExits.keys().next().value
    if (first !== undefined) seenAbnormalLogExits.delete(first)
  }
}

function isAbnormalLogExitSeen(key: string, sig: string): boolean {
  return !!key && !!sig && seenAbnormalLogExits.get(key) === sig
}
import { classifyCloseAgentError } from '../terminal/closeAgentError'
import { composeRewindDraft, mergeResendDraft, shouldWarnRewindDraft, stashRewindDraft } from '../terminal/rewindFiles'
import { needsTerminalActionOnSendError, shouldToastSendError } from '../terminal/sendView'
import {
  canUseDraftCard,
  closeMenuButtonLabelKey,
  composerBlockKey,
  decideLiveTerminal,
  isLiveReason,
  liveFor,
  liveTerminalNoteKey,
  normalizeLiveReason,
  normalizeScreenBlocker,
  reduceBlockerOnScreen,
  resolveBlockedBannerActions,
  sameBlockerReason,
  shouldClearLiveTerminal,
  type BlockerObservation,
  type ScreenBlocker,
  type TerminalBlockerState,
} from '../terminal/liveTerminalPolicy'
import {
  canAutoContinueInitialSession,
  canSubmitStuckDraft,
  canWithdrawStuckDraft,
  classifyWithdrawDraftErrorCode,
  isStuckSendErrorCode,
  shouldHydrateInitialSessionBind,
  validateInitialSessionRebind,
  type WithdrawDraftResult,
} from '../terminal/uxStep2Actions'
import { agentKey, buildAgentAddress, hasPendingTmuxServerIdentity, legacySessionWhich, normalizeMuxSessionName, parseStableSessionIdentity, resolveAgentDeepLink, sessionGroupKey, sessionMatchesStableIdentity, sessionMuxKind, sessionOptionLabel, sessionOptionParts, sessionWhich, type MuxKind } from '../terminal/sessionName'
import { MuxBadge } from '../terminal/muxIcons'
import { adoptsTab, nextViewIdentity, type ViewIdentity } from '../terminal/convoCarry'
import { buildPeerTitles, peerHref, sidebarHerdrTitle, type PeerPickHow } from '../terminal/peerSender'
import { firstShown, hideBox, keptBox, KeptView, letGoBox, modalShown, useEffectOnChange, useShownAt, useWhenGone, type KeptBox } from '../shown'
import { hasActiveUnsavedDictation, useDictation } from '../speech/useDictation'
import { isDictationShortcut } from '../speech/logic'
import { MicButton } from '../speech/MicButton'
import { PhoneTabBar } from '../app'
import { Rail, StatusBar, StatusItem, useWorkbench } from '../workbench'
import { CorraldStatusBarItem } from '../components/CorraldStatusBarItem'
import { isCorraldUnknownResult } from '../corraldLogic'
import { AgentTabBar, AgentTabStateGlyph, newGroupId, newTabId, OPEN_PICKER, readWorkspace, setClosedTabsCount, takePickInTabRequest, writeFront, writeWindowView, writeWorkspace, type AgentTab, type PickHow, type TabView } from './agentTabs'
import {
  appendNewWindowParams,
  clearPendingWindowXferId,
  draftFormToSnapshot,
  emitWindowTabTransferAck,
  getCurrentAgentWindow,
  getCurrentWindowId,
  snapshotToDraftForm,
  startWindowTabTransfer,
  writeCurrentWindowDraftTabs,
  type PersistedDraftTabForm,
} from '../terminal/agentWindow'
import {
  AGENT_CLOSED_EVENT,
  activateTabInWorkspace,
  canSplitColViewport,
  canSplitViewport,
  clampSplitRatioForSpan,
  closeAgentInWorkspace,
  closeTabsInWorkspace,
  createEmptyWorkspace,
  decideSplitAutoFoldSide,
  effectiveSplitDirection,
  findAgentInWorkspace,
  findTabInWorkspace,
  flattenWorkspaceTabs,
  focusGroupInWorkspace,
  getFocusedGroup,
  getFocusedTab,
  getVisibleGroups,
  mapWorkspaceTabs,
  mergeGroupsInWorkspace,
  migrateWorkspaceKey,
  MIN_SPLIT_COL_PANE_HEIGHT,
  MIN_SPLIT_ROW_PANE_WIDTH,
  moveTabInWorkspace,
  moveTabToOtherGroup,
  normalizeAgentTabs,
  openAgentInSplit,
  openAgentInWorkspace,
  pinTabByKeyInWorkspace,
  pinTabInWorkspace,
  reconcileMigratedUrlPick,
  reconcileMigratedUrlTarget,
  renameTabInWorkspace,
  resolveDisambiguatedTabLabels,
  resolveSplitEdgeZone,
  setSplitDirectionInWorkspace,
  setSplitRatioInWorkspace,
  setTabColorInWorkspace,
  shouldFocusGroupOnEvent,
  splitAgentTab,
  swapGroupsInWorkspace,
  toggleTruePinInWorkspace,
  updateMruTabOrder,
  type AgentTabColor,
  type AgentTabGroup,
  type AgentWorkspaceState,
  type SplitDirection,
  type TabDropTarget,
} from '../terminal/agentTabPolicy'
import { agyCorraldSetupActionForReason, agyCorraldSetupCtaI18nKey, findArrivingEntry, resolveCodexForkToasts, resolveProvisionalEntry, shouldAutoFocusArriving, type ArrivingAgentState, type NewAgentStartMeta } from '../terminal/newAgentPolicy'
import { classifyWorkbenchColdStart, resolveAgentsEmptyPlan } from '../terminal/onboardingLogic'
import { openPalette } from '../palette'
import { noteRecentAgent, PALETTE_ACTION_EVENT, type PaletteAction } from '../paletteLogic'
import { SPLIT_TOGGLE_KEY, splitToggleKey, TAB_NEXT_KEY, TAB_PREV_KEY, tabStepKey, takenFromTerminal, terminalHasKeys } from '../terminal/pageKeys'
import { isEarlierTmuxKeyForSession, migratePinnedKeys, SESSION_RENAMED_EVENT, tmuxRenameMigrationKeys, upgradeLegacyTmuxKeys, type SessionRenamedPayload } from '../terminal/sessionRenamePolicy'
import { AgentIcon, agentMark } from '../terminal/agentIcons'
import { useComposerFit } from '../terminal/autosize'
import { keyboardIsUp } from '../keyboard'

function closeAgentError(e: unknown): { human: string } {
  const res = classifyCloseAgentError(
    e instanceof ApiError ? { status: e.status, code: e.code, message: e.message } : undefined,
    (code) => hasKey('error.' + code),
  )
  if (res.shouldRefresh) readSessionsNow()
  if (res.kind === 'api_error' && e instanceof ApiError) return { human: errorText(e) }
  return { human: res.kind === 'key' ? t(res.key) : t('agents.closeErr.failed') }
}

// The session a Codex not yet begun on its log is sent to (the gateway's convoNoSession).
const NO_SESSION = '00000000-0000-0000-0000-000000000000'

// The agents page: every agent of the sessions the gateway has open, and the
// conversation of the one picked, with a composer that sends to it. It
// talks to each agent's pane directly (POST …/conversation/send, interrupt,
// send-now): what herdr has in front, or a terminal tab shows, is not
// changed. With tabs it is a tab of its own (the terminals stay open behind
// it), the list beside the conversation. Without (a phone), two screens: the
// list, and an agent's conversation opened from it.
//
// On a phone, the history is a ladder (as Collie's, after iOS's edge swipe
// went back through conversations seen rather than to the list): the list,
// then one conversation over it. Opening one from the list adds an entry
// (marked FROM_LIST); going to another from inside it replaces that entry;
// back goes back to the list, never adds one. One opened straight from an
// address (a notification, a bookmark) gets the list put under it first.

const LAST = 'corral.agentsPick'
const ONLY_MINE = 'corral.agentsOnlyMine'
const FROM_LIST = { agentsFromList: true }
// (Longer than going through a picker of its own from here takes, between two reads.)
const PANEL_AFTER_MS = 1500
// (How long one with no conversation to read is in front before it counts as looked at: not one passed over.)
const NONE_SEEN_AFTER_MS = 1000

// The "done" ones gone on from before their conversation came (see
// doneVisit), read one at a time: those with none to read marked seen.
let noneChecks: Promise<void> = Promise.resolve()
const NONE_CHECK_TRIES = 3
const NONE_CHECK_AGAIN_MS = 3000
const noneChecking = new Set<string>()
function seenIfNone(v: { sid: string; pane: string; round: number; session: string; instanceId?: string }) {
  if (!v.sid || v.sid.startsWith('obs_') || !(v.round > 0)) return
  const key = JSON.stringify(v)
  if (noneChecking.has(key)) return
  noneChecking.add(key)
  noneChecks = noneChecks.then(async () => {
    try {
      for (let tries = 1; ; tries++) {
        try {
          if (!(await conversationReadable(v.sid, v.pane))) {
            const seenBody = isExitedAgentsEnabled()
              ? { round: v.round, session: v.session, instance_id: v.instanceId || '' }
              : { round: v.round, session: v.session }
            await api('POST', `/api/sessions/${v.sid}/herdr/panes/${encodeURIComponent(v.pane)}/seen`, seenBody)
          }
          return
        } catch (e) {
          // (The host busy with what was asked before: a little later, a few times.)
          if (!(e instanceof ApiError && isBusyErrorCode(e.code)) || tries >= NONE_CHECK_TRIES) throw e
          await new Promise((r) => setTimeout(r, NONE_CHECK_AGAIN_MS))
        }
      }
    } catch {
      // (Not known: it stays as it is, to be looked at again.)
    } finally {
      noneChecking.delete(key)
    }
  })
}
// Over the page, what an Escape would be meant for.
const ESC_HELD = '[aria-modal="true"], [role="menu"], [role="dialog"], .convo-search, .convo-sub-body'
// What is left without the "/" the commands button put in, or null when a word has been typed on to it.
const unslash = (s: string) => (s === '/' ? '' : s.startsWith('/ ') ? s.slice(2) : null)
// Migrate unsent composer drafts when an agent key upgrades in place (e.g.
// pre-summary tmux `host|tmux||name:foo|%1` -> `host|tmux|sock#pid|$0|%1`, or
// pane-less -> concrete pane adoption), preserving both base and pane-bound keys.
const migrateAgentDraftKeys = (oldKey: string, newKey: string, pane?: string) => {
  if (!oldKey || !newKey || oldKey === newKey) return
  const oldBase = 'agents ' + oldKey
  const newBase = 'agents ' + newKey
  const oldPane = pane ? oldBase + ' ' + pane : ''
  const newPane = pane ? newBase + ' ' + pane : ''
  if (oldPane && newPane) {
    const paneDraft = getDraft(oldPane)
    if (paneDraft && !getDraft(newPane)) {
      keepDraft(newPane, paneDraft)
      keepDraft(oldPane, '')
    }
  }
  const baseDraft = getDraft(oldBase)
  if (baseDraft && !getDraft(newBase) && (!newPane || !getDraft(newPane))) {
    keepDraft(newBase, baseDraft)
    keepDraft(oldBase, '')
  }
}
// One empty list for every chat with nothing sent yet: a fresh [] at each
// render would make the composer's history rebuild on every key.
const NO_SENT: Sent[] = []
const fromList = () => !!(history.state as { agentsFromList?: boolean } | null)?.agentsFromList
const instFromKey = (key?: string, enabled = isExitedAgentsEnabled()): string | undefined => {
  if (!enabled || !key) return undefined
  const m1 = /^exited-row\|.+\|([^|]+)$/.exec(key)
  if (m1) return m1[1]
  const m2 = /^exited-inst\|\d+\|([^|]+)$/.exec(key)
  if (m2) return m2[1]
  return undefined
}
const entryInst = (e: { row?: AgentRow; inst?: string; key?: string }, enabled = isExitedAgentsEnabled()): string | undefined =>
  enabled ? e.inst || (e.row?.a.exited && e.row.a.instance_id ? e.row.a.instance_id : undefined) || instFromKey(e.key, enabled) : undefined
const chatAddress = (
  e: {
    s: SessionInfo | string
    pane?: string
    row?: AgentRow
    inst?: string
    key?: string
    host?: number
    mux?: MuxKind
    muxSession?: string
    tmuxSock?: string
    tmuxPid?: string
    tmuxSid?: string
  },
  enabled = isExitedAgentsEnabled(),
  sessionFallback?: SessionInfo,
) => {
  const sess = typeof e.s === 'string' ? sessionFallback : e.s
  const sid = typeof e.s === 'string' ? e.s : e.s.id
  return buildAgentAddress({
    s: sid,
    pane: e.pane,
    inst: entryInst(e, enabled),
    session: sess,
    host: e.host,
    mux: e.mux,
    muxSession: e.muxSession,
    tmuxSock: e.tmuxSock,
    tmuxPid: e.tmuxPid,
    tmuxSid: e.tmuxSid,
  })
}
const PASTE_LINES = 12
// An installed app's window: the tab keys are taken there only (a browser keeps them for its own tabs).
const standalone = window.matchMedia('(display-mode: standalone)').matches || (navigator as { standalone?: boolean }).standalone === true
// A finished one not seen yet whose turn ended on an API error (a rate
// limit, the server's error): told apart from one that finished well.
const failedOf = (r: AgentRow, st: AgentStatus, trailingTrouble?: string) =>
  rowFailedOf(r, st) ||
  ((!r.lost && !r.reconnecting && r.bg !== 'stale' && (st === 'done' || st === 'idle') && trailingTrouble) || undefined)

function trailingTroubleOf(entries: ConvoEntry[] | undefined): string | undefined {
  if (!entries || entries.length === 0) return undefined
  for (let i = entries.length - 1; i >= 0; i--) {
    const e = entries[i]
    if (e.gone || e.parts.length === 0) continue
    if (e.role === 'user') return undefined
    for (let j = e.parts.length - 1; j >= 0; j--) {
      const p = e.parts[j]
      if (p.kind === 'trouble' && p.trouble) {
        switch (p.trouble.kind) {
          case 'limit':
            return 'rate_limit'
          case 'api':
            return 'server_error'
          default:
            return p.trouble.kind
        }
      }
      if (p.kind === 'text' && p.text?.trim()) return undefined
    }
    if (e.role === 'assistant') return undefined
  }
  return undefined
}
// Someone at the window: it has the focus, and was touched — a key, the
// pointer, a scroll — in the last minute. A finished agent shown on a screen
// nobody is at is not looked at (workbench 11-23: a page left open on a
// desk had every agent it showed marked seen).
const PRESENT_MS = 60000
let lastInputAt = 0 // (none yet: a page loaded or brought back by itself is not someone at it)
for (const ev of ['pointerdown', 'pointermove', 'keydown', 'wheel', 'touchstart'] as const) window.addEventListener(ev, () => (lastInputAt = Date.now()), { capture: true, passive: true })
const someoneHere = () => document.hasFocus() && Date.now() - lastInputAt < PRESENT_MS
const SEND_MS = 45000 // (the host may wait for another message to the pane to go first)
const PRESS_MS = 20000
// When Claude Code's suggestion is looked for after a turn ends (ms): it
// comes a moment after, at times a while after.
const SUGGEST_AT = [1500, 4000, 9000]
// (ms) Claude Code compacting says so only on its screen (its log, once
// done): looked at every COMPACT_LOOK while it works with nothing new in its
// log for COMPACT_QUIET, up to COMPACT_UNTIL (it compacts right after its
// log's last word, a minute or two: a silence longer than that is something
// else). Each look takes the pane's turn a moment, as a send does.
const COMPACT_LOOK = 10000
const COMPACT_QUIET = 15000
// (A Codex says so too of a request tried again — its retries come within
// seconds of going quiet: looked at sooner and more often.)
const CODEX_LOOK = 5000
// (How often a Codex's screen is looked at for "Implement this plan?" while its plan waits.)
const PLAN_LOOK = 3000
// (How often a Codex given a goal has its footer looked at for how the goal goes.)
const GOAL_LOOK = 10000
const CODEX_QUIET = 2000
const COMPACT_UNTIL = 240000
// Of each turn's end asked about (by its key): the looks left, what was
// found, the latest look (only its answer is taken), whether one is on its
// way, and the views showing it. Kept beyond a view, so that going to
// another agent and back does not look all over again.
type SuggestAsk = { left: number; text: string; seq: number; busy: boolean; views: Set<{ told: () => void; next: () => void }> }
const suggestAsks = new Map<string, SuggestAsk>()
const MODE_MS = 50000 // (to a mode picked: several presses, each read back; the gateway gives up at 45 s)
const MODEL_MS = 50000 // (the picker, step by step: see convo_model.go)
const MODEL_CACHE_MS = 10 * 60 * 1000 // (keep fetched model lists across agent switches for instant opens)
const keptModelCache = new Map<string, { list: ModelOpt[]; at: number; byLog: boolean }>()
onAuthChange(() => keptModelCache.clear())
const PASTE_CHARS = 2000
const isTouch = window.matchMedia('(pointer: coarse)').matches || navigator.maxTouchPoints > 0
const hasKeyboardPointer = () => !window.matchMedia('(pointer: coarse)').matches
const isMac = /Mac|iPhone|iPad/.test(navigator.platform)

// The agent picked: a herdr session's pane, or a tmux session. (key: its
// entry's, which outlasts the session: a gateway restarted, the same
// agent is in another one. host/mux/muxSession: stable identity from deep links;
// explicit: came from an incoming URL/notification deep link and must never
// silently fall back to a different agent if unresolved.)
type Pick = {
  s: string
  pane?: string
  key?: string
  inst?: string
  host?: number
  mux?: MuxKind
  muxSession?: string
  tmuxSock?: string
  tmuxPid?: string
  tmuxSid?: string
  explicit?: boolean
}

const sessionStablePickFields = (s: SessionInfo | undefined): Partial<Pick> => {
  const mux = sessionMuxKind(s)
  if (!s || !mux) return {}
  const muxSession = normalizeMuxSessionName(mux, s.mux_session)
  if (mux === 'tmux' && !muxSession) return {}
  if (mux === 'tmux') {
    const meta = s.meta?.t === 'tmux' ? s.meta : undefined
    const tmuxSock = meta?.socket_path || s.tmux_socket || undefined
    const tmuxPid = meta?.server_pid || undefined
    const tmuxSid = s.tmux_session_id || meta?.session_id || undefined
    return {
      host: s.host_id,
      mux,
      muxSession,
      ...(tmuxSock ? { tmuxSock } : {}),
      ...(tmuxPid ? { tmuxPid } : {}),
      ...(tmuxSid ? { tmuxSid } : {}),
    }
  }
  return { host: s.host_id, mux, muxSession }
}

const hasUrlAgentTarget = (q: URLSearchParams): boolean => !!(q.get('s')?.trim() || parseStableSessionIdentity(q))

function readPendingAlertClick(): CorraldAlertRequest | null {
  if (typeof location === 'undefined' || !isAgentsWorkbenchPath(location.pathname, getPrefs().defaultHome)) return null
  const q = new URLSearchParams(location.search)
  if (hasUrlAgentTarget(q)) return null
  const tag = q.get('alert_tag')?.trim() ?? ''
  if (!tag) return null
  return {
    tag,
    title: q.get('alert_title')?.trim() ?? '',
    host: q.get('alert_host')?.trim() ?? '',
  }
}

// What the agents page's view holds that is not in its address — the side
// list's search, the agents closed from here, where the one shown is placed —
// kept across the page's being made anew (the
// window crossing the width where tabs come and go puts it under another
// parent), of the account signed in only. Only so: the page left and come
// back to later is as new (left: when it was let go; made anew at once, in
// the same moment, it goes on).
type Carried = { gen: number; left: number; query: string; gone: string[]; placed?: { key: string; as: ConvoListRow['placeAs'] } }
const carried: Carried = { gen: -1, left: 0, query: '', gone: [] }
function carry(): Carried {
  if (carried.gen !== authGen() || (carried.left && Date.now() - carried.left > 2000)) Object.assign(carried, { gen: authGen(), left: 0, query: '', gone: [], placed: undefined })
  return carried
}

// The pick an address names; none named, the fallback: the tab in front's
// (see agentTabs.tsx), or with no tabs ever kept the one last shown ('last').
function readPick(fallback: Pick | null | 'last' = 'last', exitedEnabled = isExitedAgentsEnabled()): Pick | null {
  const q = new URLSearchParams(location.search)
  const s = q.get('s')?.trim() ?? ''
  const rawInst = exitedEnabled ? q.get('inst') : null
  const inst = rawInst && /^[A-Za-z0-9._:-]+$/.test(rawInst) ? rawInst : undefined
  const stable = parseStableSessionIdentity(q)
  if (s || stable) {
    return {
      s,
      pane: q.get('pane') ?? undefined,
      ...(inst ? { inst } : {}),
      ...(stable ?? {}),
      explicit: true,
    }
  }
  if (fallback !== 'last') return fallback
  try {
    const p = JSON.parse(local.get(LAST) ?? 'null')
    if (p && typeof p.s === 'string') {
      const savedInst = exitedEnabled && typeof p.inst === 'string' ? p.inst : undefined
      const savedMux: MuxKind | undefined = p.mux === 'herdr' || p.mux === 'tmux' ? p.mux : undefined
      const savedHost = typeof p.host === 'number' && Number.isSafeInteger(p.host) && p.host > 0 ? p.host : undefined
      const savedMuxSession = savedMux && typeof p.muxSession === 'string' ? normalizeMuxSessionName(savedMux, p.muxSession) : undefined
      const savedTmuxSock = savedMux === 'tmux' && typeof p.tmuxSock === 'string' && p.tmuxSock ? p.tmuxSock : undefined
      const savedTmuxPid = savedMux === 'tmux' && typeof p.tmuxPid === 'string' && p.tmuxPid ? p.tmuxPid : undefined
      const savedTmuxSid = savedMux === 'tmux' && typeof p.tmuxSid === 'string' && p.tmuxSid ? p.tmuxSid : undefined
      return {
        s: p.s,
        pane: typeof p.pane === 'string' ? p.pane : undefined,
        key: typeof p.key === 'string' ? p.key : undefined,
        ...(savedInst ? { inst: savedInst } : {}),
        ...(savedHost && savedMux && (savedMux === 'herdr' || savedMuxSession)
          ? {
              host: savedHost,
              mux: savedMux,
              muxSession: savedMuxSession,
              ...(savedTmuxSock ? { tmuxSock: savedTmuxSock } : {}),
              ...(savedTmuxPid ? { tmuxPid: savedTmuxPid } : {}),
              ...(savedTmuxSid ? { tmuxSid: savedTmuxSid } : {}),
            }
          : {}),
      }
    }
  } catch {
    /* none kept */
  }
  return null
}

// One entry of the list: a herdr agent, or a tmux session (whose agent is
// whatever runs in it; only the one shown has a known state).
type Entry = { key: string; s: SessionInfo; pane?: string; row?: AgentRow; provisional?: true }
interface LiveAgentHandle {
  sendDirect: (
    rawText: string,
    opts?: { queue?: boolean; queueIfBusy?: boolean; expectedIdentity?: BroadcastTargetIdentity },
  ) => Promise<ConversationSendOutcome>
  getLiveState: () => {
    blockerReason: string | null
    hasHeldPerm: boolean
    asking: boolean
    agentStatus?: 'busy' | 'idle' | 'waiting'
    waitingFor?: string
    convoAvailable?: boolean
    convoReason?: string
    hasBind: boolean
    bind?: ConvoBind
    sending: boolean
  }
  refresh?: () => void
}

// Where an entry is, as its row says it: its host only where the list has
// more than one; its workspace (herdr's "~" at home says nothing), or tmux.
// Which program runs in it, its icon says (one without an icon of its own: its name).
// Keys explicitly marked unread while currently open in the foreground so
// auto-seen does not immediately clear the dot before the user leaves and
// re-opens the conversation.
const manuallyUnreadKeys = new Set<string>()

const whereOf = (e: Entry, hosts: number, title = '') => {
  const host = hosts > 1 ? e.s.host_name : ''
  const r = e.row
  // For non-agent tmux rows, the inline "tmux" badge already marks the mux type,
  // and the fallback title ("host · session") already includes the host name.
  if (!r) return dedupeRowSubtitle(title, [host])
  return dedupeRowSubtitle(title, [host, r.ws && r.ws !== '~' ? r.ws : '', tabOf(r), agentMark(r.a.agent) ? '' : r.a.agent])
}
// Its tab's name, where its workspace has more than one (one alone says nothing).
const tabOf = (r: AgentRow) => ((r.a.tabs ?? 0) > 1 ? (r.a.tab_label ?? '') : '')
const hostCount = (entries: Entry[]) => new Set(entries.map((e) => e.s.host_name)).size
const sessionGroupOf = (e: Entry, all: SessionInfo[]) => {
  const base = sessionMuxKind(e.s) ? sessionOptionLabel(e.s) : `${e.s.host_name} · ${sessionWhich(e.s, all)}`
  if (e.s.persistence === 'acp' || !isObservedSession(e.s)) return base
  const src = observedSourceLabel(e.s)
  return src ? `${e.s.host_name} · ${src} · ${t('observer.lightweightBadge')}` : `${base} · ${t('observer.lightweightBadge')}`
}
const legacySessionGroupOf = (e: Entry, all: SessionInfo[]) => `${e.s.host_name} · ${legacySessionWhich(e.s, all)}`

// An agent not named yet (no title from its log or its pane): by the folder
// it runs in, before its program's name — several "claude" are not told
// apart. Not a home folder: its name is the account's, not the work's.
export const dirName = (cwd?: string): string => {
  const p = (cwd ?? '').replace(/\/+$/, '')
  if (!p || /^(?:\/home\/[^/]+|\/Users\/[^/]+|\/root)$/.test(p)) return ''
  return p.slice(p.lastIndexOf('/') + 1)
}

// What a row says of an entry, on either list (said: its title, as the log
// or its pane has it). The person's own name for it goes first, where there
// is one: a workspace they named says what the work is better than the name
// the agent gave the session, and it does not change under them. What the
// agent called it goes under it. (A session that is not in a workspace of
// its own has no such name: see whereOf.)
// (named: said is a name of the work's, not the folder or program it was
// told by for want of one — that says nothing under a workspace's name.)
const joinMenuGroups = (groups: readonly (readonly (MenuItem | null)[])[]): MenuItem[] => {
  const out: MenuItem[] = []
  let needSep = false
  for (const grp of groups) {
    const items = grp.filter(Boolean) as MenuItem[]
    if (!items.length) continue
    items.forEach((it, idx) => {
      if (idx === 0) out.push(needSep ? { ...it, separator: true } : { ...it, separator: false })
      else out.push(it)
    })
    needSep = true
  }
  return out
}

const labelOf = (
  e: Entry,
  said: string,
  hosts: number,
  named = true,
  sameWsParent = false,
): { title: string; where: string; titleSource: TitleSource } => {
  const r = e.row
  const ws = r && r.ws !== '~' ? r.ws : ''
  // (A name given its pane, the most of the person's own: before its workspace's.)
  const own = r?.a.label ?? ''
  const agentName = r?.a.name ?? ''
  if (!r) return { title: said, where: whereOf(e, hosts, said), titleSource: named ? 'session' : 'fallback' }
  const title = sidebarHerdrTitle({ ws: r.ws, label: own, agentName, agent: r.a.agent, said, named, sameWsParent })
  // A subagent split inside its parent's workspace should not duplicate the
  // parent's workspace name as its own title: prefer its pane label, its
  // conversation title, or its herdr agent name (e.g. "antigravity").
  if (sameWsParent && !own) {
    const host = hosts > 1 ? e.s.host_name : ''
    const where = dedupeRowSubtitle(title, [host, named && said && agentName && agentName !== title ? agentName : '', agentMark(r.a.agent) ? '' : r.a.agent])
    return { title, where, titleSource: named && said ? 'session' : 'fallback' }
  }
  if (!ws && !own) return { title, where: whereOf(e, hosts, title), titleSource: named ? 'session' : 'fallback' }
  const titleSource: TitleSource = own ? 'label' : 'workspace'
  const host = hosts > 1 ? e.s.host_name : ''
  const tmuxSess = e.s.persistence === 'tmux' && e.s.mux_session && e.s.mux_session !== title && e.s.mux_session !== ws ? e.s.mux_session : ''
  const where = dedupeRowSubtitle(title, [host, tmuxSess, own && !sameWsParent ? ws : '', sameWsParent ? '' : tabOf(r), named && said !== title ? said : '', agentMark(r.a.agent) ? '' : r.a.agent])
  // (Nothing else to say under it — a Codex not named, say, its first message
  // not used for a name — the folder it runs in, rather than an empty line.)
  if (!where && !sameWsParent && said && said !== title) return { title, where: said, titleSource }
  return { title, where, titleSource }
}

// Raw host-scanned background commands regardless of agent status (omitted only
// when herdr status is lost or bg_cmds is 0), so resolveAgentBgTasks preserves
// total count and overflow IDs (maxCmdsShown=8) across working, blocked, and idle.
function rawCmdsOf(r: AgentRow): RowCmds | undefined {
  const a = r.a
  if (r.lost || !a.bg_cmds) return undefined
  return {
    n: a.bg_cmds,
    list: (a.bg_cmd_list ?? []).map((c) => {
      const hint = (c as { agent_hint?: string }).agent_hint
      return { task: c.task, title: c.title, desc: c.desc, since: c.since, out: c.out, ...(hint ? { agent_hint: hint } : {}) }
    }),
    tasks: a.bg_cmd_tasks,
  }
}

// Commands its agent left running in the background, as its row says them:
// only while its turn is over (done or idle, as herdr says it: then nothing
// it runs in front is still going), and not when what is known is old.
function cmdsOf(r: AgentRow): RowCmds | undefined {
  const a = r.a
  if (a.status !== 'done' && a.status !== 'idle') return undefined
  return rawCmdsOf(r)
}

// What it set going in the background, shared by its row and conversation bar
// (working, blocked, or idle; omitted only when herdr status is lost).
function tasksOf(r: AgentRow): RowTask[] | undefined {
  const a = r.a
  if (r.lost) return undefined
  return rowTasks(a.bg_agent_list, rawCmdsOf(r))
}

// Pins kept to at most max: those of agents not on the list let go, the
// oldest (first pinned) first, as many as must be; those on it never.
export function makeRoom(pins: string[], here: Set<string>, max: number): string[] {
  let over = pins.length - max
  return over <= 0 ? pins : pins.filter((k) => here.has(k) || over-- <= 0)
}

// What the agents' tab says of the conversation in front (its name, program, state).
export interface AgentsHead { title: string; program?: string; status: string }
// (How long a tab's agent is missing from the list before the tab says it ended: as the one in front is waited for.)
const MISSING_MS = 15000

const openInNewAgentWindow = (address: string) => openInNewTab(location.origin + appendNewWindowParams(address))

const hasOpenModalLayer = (): boolean =>
  isModalBackdropOpen() || (typeof document !== 'undefined' && Boolean(document.querySelector('[aria-modal="true"]')))

function RecentTabSwitcherDialog({
  ids,
  index,
  tabViewById,
  onHoverIndex,
  onCommit,
  onClose,
}: {
  ids: readonly string[]
  index: number
  tabViewById: ReadonlyMap<string, TabView>
  onHoverIndex: (idx: number) => void
  onCommit: (idx: number) => void
  onClose: () => void
}) {
  const trapRef = useFocusTrap<HTMLDivElement>(onClose, undefined, undefined, undefined, '.agent-recent-row.is-selected')
  useEffect(() => {
    const raf = requestAnimationFrame(() => {
      trapRef.current?.querySelector<HTMLElement>('.agent-recent-row.is-selected')?.focus()
    })
    return () => cancelAnimationFrame(raf)
  }, [index, trapRef])
  useEffect(() => {
    const onFocusIn = (e: FocusEvent) => {
      const root = trapRef.current
      if (!root) return
      if (e.target instanceof Node && !root.contains(e.target)) {
        ;(root.querySelector<HTMLElement>('.agent-recent-row.is-selected') ?? root).focus()
      }
    }
    document.addEventListener('focusin', onFocusIn, true)
    return () => document.removeEventListener('focusin', onFocusIn, true)
  }, [trapRef])
  return createPortal(
    <div
      className="agent-recent-switcher-backdrop"
      onPointerDown={(e) => {
        if (e.target === e.currentTarget) onClose()
      }}
    >
      <div
        ref={trapRef}
        tabIndex={-1}
        className="agent-recent-switcher"
        role="dialog"
        aria-modal="true"
        aria-label={t('agentTabs.recentTitle')}
      >
        <div className="agent-recent-head">
          <span>{t('agentTabs.recentTitle')}</span>
        </div>
        <div className="agent-recent-list" role="listbox" aria-label={t('agentTabs.recentTitle')}>
          {ids.map((id, idx) => {
            const v = tabViewById.get(id)
            if (!v) return null
            const selected = idx === index
            const subText = [v.topic && v.topic !== v.title ? v.topic : '', v.hostName, v.branch].filter(Boolean).join(' · ')
            return (
              <button
                key={id}
                type="button"
                role="option"
                aria-selected={selected}
                className={'agent-recent-row' + (selected ? ' is-selected' : '')}
                onMouseEnter={() => onHoverIndex(idx)}
                onClick={() => onCommit(idx)}
              >
                <AgentIcon program={v.program} size={15} bare />
                <span className="agent-recent-row-text">
                  <span className="agent-recent-row-title">{v.title}</span>
                  {subText && <span className="agent-recent-row-sub">{subText}</span>}
                </span>
                {v.tab.color && <span className={'agent-tab-color-dot is-' + v.tab.color} aria-hidden="true" />}
                {!v.ended && v.mark && <AgentTabStateGlyph mark={v.mark} />}
              </button>
            )
          })}
        </div>
        <div className="agent-recent-foot">{t('agentTabs.recentHint')}</div>
      </div>
    </div>,
    document.body,
  )
}

export function AgentsChat({
  bar,
  active = true,
  surface = 'workbench',
  onHead,
}: {
  bar?: ReactNode
  active?: boolean
  surface?: 'workbench' | 'inbox'
  onHead?: (h: AgentsHead | null) => void
}) {
  const toast = useToast()
  const prefs = usePrefs()
  // (Its own two looks, light and dark as the app is: not the terminal's colours.)
  const scheme = isDark() ? corralDark : corralLight
  const shellActive = active
  const { sessions, failed } = useRunningSessions(shellActive, 3000)
  const wb = useWorkbench()
  const { banner: corraldHintBanner, dialog: corraldHintDialog } = useCorraldHintController(shellActive)
  useEffect(() => {
    if (!sessions) return
    recordAgentWorktreesFromSessions(sessions)
  }, [sessions])
  // A sound when one finishes or comes to need the person (terminal/chime.ts).
  const chimeCounts = useRef(new ChimeCounter())
  useEffect(() => {
    if (!sessions) return
    const now = countsOf(sessions)
    for (const c of chimeCounts.current.feed(now)) {
      const [sid, pane] = c.pane.split(' ')
      const s = sessions.find((x) => x.id === sid)
      if (s) chime(c.kind, agentWho(s, pane))
    }
    chimeCounts.current.keep(new Set(now.keys()))
  }, [sessions])
  // (Page title and app icon badge are owned globally by App's WaitingTitleSync.)
  // The tabs workspace (agentTabs.tsx + agentTabPolicy.ts): 1 or 2 editor groups,
  // each with its own tab bar and active tab. Kept per signed-in account; none ever
  // kept, the page opens as it did before tabs (last shown, else first).
  const sessionCtx = useSession()
  const user = sessionCtx.me?.id ?? 0
  const gatewayHerdrAvailable = sessionCtx.boot?.herdr_install !== false
  const exitedAgentsOn = !!sessionCtx.boot?.exited_agents
  const init = useRef<{
    workspace: AgentWorkspaceState<AgentTab>
    ever: boolean
    migrated: boolean
    initialPick: Pick | null
    pendingMigratedUrl: Pick | null
    syncMigratedUrl: boolean
    initialUrlPinned: boolean
    initialDraftForms: Record<string, PersistedDraftTabForm>
  } | null>(null)
  if (!init.current) {
    const winBoot = getCurrentAgentWindow<AgentTab>(user)
    const saved = readWorkspace(user)
    const suppressLastPick = !!winBoot?.suppressLastPickFallback
    let ws = saved ? saved.state : (winBoot?.workspace ?? createEmptyWorkspace<AgentTab>())
    const migrated = !!(winBoot?.migrated || saved?.migrated)
    const ever = !!(winBoot?.ever || saved !== null || suppressLastPick)
    const urlPick = readPick(null, exitedAgentsOn)
    const initialUrlPinned = suppressLastPick && !!urlPick
    const initialDraftForms = saved?.draftTabs ?? winBoot?.draftTabs ?? {}
    let initialPick: Pick | null = null
    let pendingMigratedUrl: Pick | null = null
    let syncMigratedUrl = false
    if (migrated && urlPick) {
      // When upgrading from v1 (where URL stayed on primary pane even when
      // focus='secondary'), keep the migrated focusedGroupId if URL's agent
      // is already open in any group; only open in focused group if unopened.
      const rec = reconcileMigratedUrlPick(ws, urlPick)
      ws = rec.state
      if (rec.matched) {
        const ft = getFocusedTab(ws)
        const ftInst = ft ? instFromKey(ft.key, exitedAgentsOn) : undefined
        initialPick = ft ? (ftInst ? { s: ft.s, pane: ft.pane, key: ft.key, inst: ftInst } : { s: ft.s, pane: ft.pane, key: ft.key }) : null
        syncMigratedUrl = !!ft && (ft.s !== urlPick.s || (ft.pane ?? '') !== (urlPick.pane ?? '') || (ftInst ?? '') !== (urlPick.inst ?? ''))
      } else {
        pendingMigratedUrl = urlPick
        initialPick = urlPick
      }
    } else {
      const initFront = getFocusedTab(ws)
      const initInst = initFront ? instFromKey(initFront.key, exitedAgentsOn) : undefined
      initialPick = readPick(
        initFront
          ? (initInst ? { s: initFront.s, pane: initFront.pane, key: initFront.key, inst: initInst } : { s: initFront.s, pane: initFront.pane, key: initFront.key })
          : ever || suppressLastPick
            ? null
            : 'last',
        exitedAgentsOn,
      )
    }
    init.current = {
      workspace: ws,
      ever,
      migrated,
      initialPick,
      pendingMigratedUrl,
      syncMigratedUrl,
      initialUrlPinned,
      initialDraftForms,
    }
  }
  const [workspace, setWorkspace] = useState<AgentWorkspaceState<AgentTab>>(init.current.workspace)
  const [, setDraftDirtyEpoch] = useState(0)
  const workspaceRef = useRef(workspace)
  workspaceRef.current = workspace
  const migratedUrlPending = useRef<Pick | null>(init.current.pendingMigratedUrl)
  const initialUrlPinnedRef = useRef(init.current.initialUrlPinned)
  const pendingXferIdRef = useRef<string | null>(getCurrentAgentWindow(user)?.pendingXferId ?? null)
  // (Set at once, for what follows in the same act: the state comes with the next drawing.)
  const putWorkspace = (w: AgentWorkspaceState<AgentTab>) => {
    workspaceRef.current = w
    setWorkspace(w)
  }
  const activeRef = useRef(active)
  activeRef.current = active
  const surfaceRef = useRef(surface)
  surfaceRef.current = surface
  const [mobileView, setMobileViewState] = useState<MobileAgentsView>(() => readMobileAgentsView(user))
  const [mobileQuotaOpen, setMobileQuotaOpen] = useState(false)
  const mobileQuotaTriggerRef = useRef<HTMLButtonElement>(null)
  const [mobileInboxDetail, setMobileInboxDetail] = useState(false)
  useEffect(() => {
    setMobileViewState(readMobileAgentsView(user))
    setMobileInboxDetail(false)
  }, [user])
  const setMobileView = useCallback(
    (next: MobileAgentsView) => {
      setMobileViewState(next)
      writeMobileAgentsView(user, next)
      if (next !== 'inbox') setMobileInboxDetail(false)
    },
    [user],
  )
  const tabs = useMemo(() => flattenWorkspaceTabs(workspace), [workspace])
  const focusedGroup = getFocusedGroup(workspace)
  const frontTab = getFocusedTab(workspace) ?? undefined
  const front = frontTab?.id ?? null
  const hadTabs = useRef(init.current.ever) // (once there were tabs, none is none: the first agent is not put in)
  if (tabs.length) hadTabs.current = true
  const tabPick = (x: AgentTab): Pick => {
    const inst = instFromKey(x.key, exitedAgentsOn)
    return inst ? { s: x.s, pane: x.pane, key: x.key, inst } : { s: x.s, pane: x.pane, key: x.key }
  }
  const frontPick = () => {
    const f = getFocusedTab(workspaceRef.current)
    return f ? tabPick(f) : hadTabs.current ? null : 'last'
  }
  const draftMapRef = useRef(
    new Map<string, { snap: DraftTabSnapshot; ask?: NewAgentAsk; originSessionId?: string; originDir?: string }>(
      Object.entries(init.current.initialDraftForms).map(([k, form]) => [k, { snap: draftFormToSnapshot(form) }]),
    ),
  )
  const collectDraftTabForms = (ws: AgentWorkspaceState<AgentTab>): Record<string, PersistedDraftTabForm> => {
    const out: Record<string, PersistedDraftTabForm> = {}
    for (const tab of flattenWorkspaceTabs(ws)) {
      if (!isDraftTabKey(tab.key)) continue
      const rec = draftMapRef.current.get(tab.key)
      if (rec) out[tab.key] = snapshotToDraftForm(rec.snap)
    }
    return out
  }
  useEffect(() => {
    if (!hadTabs.current) return
    writeWorkspace(user, workspace, collectDraftTabForms(workspace))
  }, [workspace, user])
  useEffect(() => {
    if (hadTabs.current) writeWindowView(workspace)
  }, [workspace])
  useEffect(() => writeFront(front), [front])
  // If v1 migration preserved focus='secondary' while browser URL still named
  // the primary pane, update the URL to the focused group's tab once active.
  const syncedMigratedUrl = useRef(false)
  const internalNav = useRef(false)
  const runInternalNav = (fn: () => void) => {
    internalNav.current = true
    try {
      fn()
    } finally {
      internalNav.current = false
    }
  }
  useEffect(() => {
    if (!active || !init.current?.syncMigratedUrl || syncedMigratedUrl.current) return
    syncedMigratedUrl.current = true
    const ft = getFocusedTab(workspaceRef.current)
    if (ft && ft.s) runInternalNav(() => navigate(chatAddress(tabPick(ft), exitedAgentsOn, sessions?.find((x) => x.id === ft.s)), true, history.state))
  }, [active])
  const [pick, setPick] = useState<Pick | null>(() => init.current!.initialPick)
  const pickRef = useRef(pick)
  pickRef.current = pick
  // The entry key of the one picked last (an address names only its session and pane).
  const pickKey = useRef<Pick | null>(pick?.key ? pick : null)
  const keyOf = (p: Pick) =>
    p.key ??
    (pickKey.current &&
    pickKey.current.s === p.s &&
    (pickKey.current.pane ?? '') === (p.pane ?? '') &&
    (pickKey.current.inst ?? '') === (p.inst ?? '')
      ? pickKey.current.key
      : undefined)
  // (A phone's two screens: the address says which.)
  const stack = !bar
  // Split availability: desktops & landscape tablets (width >= 900, non-phone,
  // not portrait touch tablets). Narrow/portrait screens degrade to focused group only.
  const [vp, setVp] = useState(() => ({
    width: typeof window !== 'undefined' ? window.innerWidth : 1280,
    height: typeof window !== 'undefined' ? window.innerHeight : 800,
    isCoarse: typeof window !== 'undefined' ? window.matchMedia('(pointer: coarse)').matches : false,
  }))
  useEffect(() => {
    const mq = window.matchMedia('(pointer: coarse)')
    const syncVp = () => setVp({ width: window.innerWidth, height: window.innerHeight, isCoarse: mq.matches })
    window.addEventListener('resize', syncVp)
    mq.addEventListener('change', syncVp)
    return () => {
      window.removeEventListener('resize', syncVp)
      mq.removeEventListener('change', syncVp)
    }
  }, [])
  const vpInfo = { width: vp.width, height: vp.height, isPhone: stack, isCoarse: vp.isCoarse }
  const canSplit = !stack && canSplitViewport(vpInfo)
  const canSplitRef = useRef(canSplit)
  canSplitRef.current = canSplit
  const canSplitCol = !stack && canSplitColViewport(vpInfo)
  const visibleGroups = useMemo(() => getVisibleGroups(workspace, canSplit), [workspace, canSplit])
  const hasSplitGroups = workspace.groups.length === 2
  const isSplitVisible = visibleGroups.length === 2
  const autoFoldedForSplitRef = useRef(false)
  const userExpandedSideInSplitRef = useRef(false)
  const autoFoldingSideRef = useRef(false)
  useEffect(() => {
    const onSide = () => {
      if (autoFoldingSideRef.current) return
      if (workspaceRef.current.groups.length === 2 && !readConvoSideFolded()) {
        userExpandedSideInSplitRef.current = true
      }
    }
    window.addEventListener('corral:convo-side', onSide)
    return () => window.removeEventListener('corral:convo-side', onSide)
  }, [])
  useEffect(() => {
    const d = decideSplitAutoFoldSide({
      hasSplitGroups,
      isSplitVisible,
      width: vp.width,
      autoFolded: autoFoldedForSplitRef.current,
      userExpanded: userExpandedSideInSplitRef.current,
    })
    autoFoldedForSplitRef.current = d.nextAutoFolded
    userExpandedSideInSplitRef.current = d.nextUserExpanded
    if (d.fold && !readConvoSideFolded()) {
      autoFoldingSideRef.current = true
      try {
        writeConvoSideFolded(true, { windowOnly: true })
      } finally {
        autoFoldingSideRef.current = false
      }
    }
  }, [hasSplitGroups, isSplitVisible, vp.width])
  const [screen, setScreen] = useState<'list' | 'chat'>(() => (stack && !hasUrlAgentTarget(new URLSearchParams(location.search)) ? 'list' : 'chat'))
  const screenRef = useRef(screen)
  screenRef.current = screen
  const inboxActive = shellActive && (stack ? mobileView === 'inbox' && screen !== 'chat' : surface === 'inbox')
  const workbenchActive = shellActive && (stack ? mobileView === 'tree' || screen === 'chat' : surface === 'workbench')
  const workbenchActiveRef = useRef(workbenchActive)
  workbenchActiveRef.current = workbenchActive
  // The pick named by an address (see the pick's being made the one shown).
  const named = useRef(hasUrlAgentTarget(new URLSearchParams(location.search)))
  // Opened straight at a conversation: the list goes under it, once.
  useEffect(() => {
    if (!stack || screen !== 'chat' || fromList()) return
    const at = location.pathname + location.search
    history.replaceState(null, '', primaryNavHref('agents', getPrefs().defaultHome))
    history.pushState(FROM_LIST, '', at)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  // Agents closed from here: out of the list at once, before herdr's
  // summary says so (else the one shown would be waited for, or picked
  // again). (A pane's id is not used again.)
  useEffect(() => {
    carried.left = 0
    return () => void (carried.left = Date.now())
  }, [])
  const [gone, setGone] = useState<ReadonlySet<string>>(() => new Set(carry().gone))
  const goneRef = useRef(gone)
  goneRef.current = gone
  const sessionsRef = useRef(sessions)
  sessionsRef.current = sessions
  useEffect(() => void (carry().gone = [...gone]), [gone])
  // (Once herdr no longer has it, it is let go: a pane's id may come again
  // in a herdr session made anew, another agent's then.)
  useEffect(() => {
    if (!sessions || !gone.size) return
    const live = new Set(listAgents(sessions).rows.map((r) => r.key))
    if ([...gone].some((k) => !live.has(k))) setGone((g) => new Set([...g].filter((k) => live.has(k))))
  }, [sessions, gone])
  // What the side list is searched for: the page's, as each agent's view is its own.
  const [sideQuery, setSideQuery] = useState(() => carry().query)
  useEffect(() => void (carry().query = sideQuery), [sideQuery])
  const entries = useMemo((): Entry[] => {
    const { rows, others } = listAgents(sessions ?? [])
    const out: Entry[] = rows.filter((r) => !gone.has(r.key)).map((r) => ({ key: r.key, s: r.s, pane: r.a.pane_id, row: r }))
    const seen = new Set<string>()
    for (const s of others) {
      if (s.persistence !== 'tmux' || seen.has(tmuxKey(s))) continue
      seen.add(tmuxKey(s))
      out.push({ key: tmuxKey(s), s })
    }
    return out
  }, [sessions, gone])
  const entriesRef = useRef(entries)
  entriesRef.current = entries
  // Newly started agents (before herdr's summary / sessions poll includes them),
  // keyed by per-launch request ID so concurrent launches never overwrite each other.
  const arrivingSeq = useRef(0)
  const [arriving, setArriving] = useState<Map<string, ArrivingAgentState<SessionInfo>>>(() => new Map())
  // One-shot auto-send records for new conversations launched with an initial prompt.
  const [pendingAutoSendByKey, setPendingAutoSendByKey] = useState<Map<string, PendingAutoSendRecord>>(() => new Map())
  const pendingAutoSendRef = useRef<Map<string, PendingAutoSendRecord>>(new Map())
  const setPendingAutoSend = useCallback((key: string, rec: PendingAutoSendRecord | null) => {
    const next = new Map(pendingAutoSendRef.current)
    if (rec) next.set(key, rec)
    else next.delete(key)
    pendingAutoSendRef.current = next
    setPendingAutoSendByKey(next)
  }, [])
  const updatePendingAutoSend = useCallback(
    (key: string, reqId: string, updater: (cur: PendingAutoSendRecord | undefined) => PendingAutoSendRecord | null) => {
      const curMap = pendingAutoSendRef.current
      let targetKey = key
      let existing = curMap.get(targetKey)
      if (!existing || existing.reqId !== reqId) {
        existing = undefined
        for (const [k, v] of curMap) {
          if (v.reqId === reqId) {
            targetKey = k
            existing = v
            break
          }
        }
      }
      const updated = updater(existing)
      if (updated === existing) return
      const next = new Map(curMap)
      if (updated) next.set(targetKey, updated)
      else next.delete(targetKey)
      pendingAutoSendRef.current = next
      setPendingAutoSendByKey(next)
    },
    [],
  )
  useEffect(() => {
    return onAuthChange(() => {
      if (pendingAutoSendRef.current.size > 0) {
        pendingAutoSendRef.current = new Map()
        setPendingAutoSendByKey(new Map())
      }
    })
  }, [])
  const migratePendingAutoSendKey = useCallback((oldKey: string, newKey: string) => {
    if (!oldKey || !newKey || oldKey === newKey) return
    const rec = pendingAutoSendRef.current.get(oldKey)
    if (!rec) return
    const next = new Map(pendingAutoSendRef.current)
    next.delete(oldKey)
    if (!next.has(newKey)) next.set(newKey, rec)
    pendingAutoSendRef.current = next
    setPendingAutoSendByKey(next)
  }, [])
  // The one shown: the one picked while it is there (a session without a
  // pane, from an older address: the agent herdr has in front there, else
  // its first), else the first (one waiting for an answer comes first).
  // (A tmux session, or a herdr agent, open in several connections is listed
  // once, by one of them: picked by another, it is that entry.)
  const directSession = pick?.s ? sessions?.find((x) => x.id === pick.s) : undefined
  const stableSessions =
    !directSession && pick?.host && pick?.mux && sessions
      ? sessions.filter((x) => sessionMatchesStableIdentity(x, pick))
      : []
  const stableAmbiguous =
    pick?.mux === 'tmux' &&
    !pick.tmuxSock &&
    !pick.tmuxPid &&
    new Set(stableSessions.map((x) => sessionGroupKey(x))).size > 1
  const resolvedDeepLink =
    pick && !(exitedAgentsOn && pick.inst)
      ? resolveAgentDeepLink(entries, sessions ?? [], pick, { exitedAgentsOn, tmuxKey })
      : undefined
  const picked = pick
    ? (exitedAgentsOn && pick.key ? entries.find((e) => e.key === pick.key) : undefined) ??
      (exitedAgentsOn && pick.inst
        ? entries.find((e) => e.row?.a.instance_id === pick.inst && (e.s.id === pick.s || e.s.standalone_exited)) ??
          entries.find((e) => e.row?.a.instance_id === pick.inst)
        : undefined) ??
      resolvedDeepLink ??
      (!directSession && !stableSessions.length && keyOf(pick) ? entries.find((e) => e.key === keyOf(pick)) : undefined)
    : undefined
  const pickedSession = picked?.s ?? directSession ?? (!stableAmbiguous ? stableSessions[0] : undefined)
  // One picked that is not in the list for a moment, as herdr's summary of
  // its session is not there or not current, stays shown as last seen; one
  // a current summary no longer has (its pane closed) does not.
  const lastCur = useRef<Entry | undefined>(undefined)
  // (Each group's agent view, as React knows it: see nextViewIdentity.)
  const viewIdentity = useRef(new Map<string, ViewIdentity>())
  const summaryMissing = (x: SessionInfo) =>
    (x.persistence === 'herdr' && (x.meta?.t !== 'herdr' || !!x.meta.lost)) ||
    (x.persistence === 'tmux' && x.meta?.t === 'tmux' && !!x.meta.lost)
  const pendingTmuxPid = !picked && !!pick && hasPendingTmuxServerIdentity(sessions ?? [], pick, !!pick.pane)
  // R3-8: Wait for the initial /api/exited-agents response before declaring a
  // direct link to an exited record missing or falling back to entries[0].
  const pendingExitedLoad =
    exitedAgentsOn &&
    !picked &&
    !!pick &&
    (!!pick.inst || (pick.s ?? '').startsWith('exited:') || !!instFromKey(pick.key, true)) &&
    !isExitedAgentsSettled()
  const unsure = (!!pickedSession && summaryMissing(pickedSession)) || pendingTmuxPid || pendingExitedLoad
  const kept =
    !picked &&
    pick &&
    unsure &&
    lastCur.current?.s.id === pick.s &&
    (lastCur.current.pane ?? '') === (pick.pane ?? '') &&
    (entryInst(lastCur.current, exitedAgentsOn) ?? '') === (pick.inst ?? '') &&
    !gone.has(lastCur.current.key)
      ? pickedSession
        ? { ...lastCur.current, s: pickedSession }
        : lastCur.current
      : undefined
  // (None seen yet, as opened from an address while the summary is missing:
  // waited for a while, rather than another shown in its place, and made the pick.)
  const [gaveUp, setGaveUp] = useState(false)
  if (picked && gaveUp) setGaveUp(false) // (found: the next time, waited for again)
  const reconnectingPick = !picked && !kept && !!pick && pickedSession?.state === 'reconnecting' && !gone.has(keyOf(pick) ?? '')
  if (reconnectingPick && gaveUp) setGaveUp(false)
  const waiting = !picked && !kept && !reconnectingPick && !!pick && unsure && !gaveUp && !gone.has(keyOf(pick) ?? '') // (closed from here: not waited for)
  // Its session gone, its agent maybe coming back in another (a gateway
  // restarted, its sessions opened again one by one): for a while the pick
  // stays and nothing is shown in its place (another put there would be
  // written to as if it were this one); back, it is shown again. Only one
  // that was in front of the person: one remembered from before, never
  // shown since, is given up at once, and the first is the pick.
  const shownKey = useRef<string | undefined>(getFocusedTab(init.current.workspace)?.key) // (the last one shown: kept while none is; the tab in front here was, before a reload)
  const holding = !picked && !!pick && !pick.explicit && !pickedSession && !!keyOf(pick) && !gaveUp && shownKey.current === keyOf(pick) && !gone.has(keyOf(pick)!) // (closed from here: not coming back)
  useEffect(() => {
    if (!waiting && !holding) return
    const timer = setTimeout(() => setGaveUp(true), 15000)
    return () => clearTimeout(timer)
  }, [waiting, holding, pick?.s, pick?.pane, pick?.inst]) // (another waited for: its own while)
  // (The first only where no tab ever was: once there were, none open is an empty page, and one ended stays so.)
  const provisional = resolveProvisionalEntry(pick, picked, arriving) as Entry | undefined
  const focusedNowForCur = getFocusedTab(workspaceRef.current)
  const cur =
    picked ??
    provisional ??
    kept ??
    (sessions &&
    !waiting &&
    !holding &&
    !reconnectingPick &&
    !pick?.explicit &&
    !hadTabs.current &&
    !tabs.length &&
    !hasPendingNewAgentAsk() &&
    !isDraftTabKey(focusedNowForCur?.key)
      ? entries[0]
      : undefined)
  // The pick not found, nor waited for: of the tab in front, it ended (said so,
  // the tab kept till closed); else (an address naming one gone) the tab in front again.
  const unresolved = !!sessions && !!pick && !cur && !waiting && !holding && !reconnectingPick
  const pickIsFront =
    !!frontTab &&
    !!pick &&
    (keyOf(pick) === frontTab.key ||
      (pick.s === frontTab.s &&
        (pick.pane ?? '') === (frontTab.pane ?? '') &&
        (pick.inst ?? '') === (instFromKey(frontTab.key, exitedAgentsOn) ?? '')))
  const ended = unresolved && pickIsFront
  const shownNow = useRef<string | undefined>(undefined)
  shownNow.current = cur?.key
  useEffect(() => {
    lastCur.current = cur
    if (cur && !(stack && screen === 'list')) {
      shownKey.current = cur.key // (a phone's list: none of them is in front)
      noteRecentAgent(cur.key)
    }
  })
  const resolveTabEntry = (
    tab: { key: string; s: string; pane?: string },
    list: readonly Entry[] = entriesRef.current,
  ): Entry | undefined => {
    const exact = list.find((e) => e.key === tab.key)
    if (exact) return exact
    const tabInst = instFromKey(tab.key, exitedAgentsOn)
    if (tabInst) {
      return (
        list.find((e) => entryInst(e, exitedAgentsOn) === tabInst && (e.s.id === tab.s || e.s.standalone_exited)) ??
        list.find((e) => entryInst(e, exitedAgentsOn) === tabInst)
      )
    }
    return tab.s
      ? list.find((e) => !e.row?.a.exited && !e.s.standalone_exited && e.s.id === tab.s && (e.pane ?? '') === (tab.pane ?? '')) ??
          list.find((e) => e.s.id === tab.s && (e.pane ?? '') === (tab.pane ?? ''))
      : undefined
  }
  const syncPickToTab = (tab: AgentTab | null) => {
    if (!tab || (typeof tab.key === 'string' && tab.key.startsWith('draft:'))) {
      setPick(null)
      pickKey.current = null
      if (workbenchActiveRef.current) runInternalNav(() => navigate(primaryNavHref('agents', getPrefs().defaultHome), true, history.state))
      return
    }
    const tp = tabPick(tab)
    const liveEntry = resolveTabEntry(tab, entriesRef.current)
    const liveSess = liveEntry?.s ?? sessions?.find((x) => x.id === tab.s)
    const p: Pick = {
      ...tp,
      ...sessionStablePickFields(liveSess),
    }
    setPick(p)
    pickKey.current = p
    setGaveUp(false)
    named.current = false
    try {
      local.set(LAST, JSON.stringify(p))
    } catch {
      /* not kept */
    }
    if (workbenchActiveRef.current) runInternalNav(() => navigate(chatAddress(p, exitedAgentsOn, liveSess), true, history.state))
  }
  // Promote a preview tab to a normal (pinned) tab by id or hosted agent key.
  const pinTab = (id: string | null) => {
    const res = pinTabInWorkspace(workspaceRef.current, id)
    if (res.changed) putWorkspace(res.state)
  }
  const toggleTruePinTab = (id: string) => {
    const res = toggleTruePinInWorkspace(workspaceRef.current, id)
    if (res.changed) putWorkspace(res.state)
  }
  const renameTab = (id: string, customTitle: string | null) => {
    const res = renameTabInWorkspace(workspaceRef.current, id, customTitle)
    if (res.changed) putWorkspace(res.state)
  }
  const setTabColor = (id: string, color: AgentTabColor | null) => {
    const res = setTabColorInWorkspace(workspaceRef.current, id, color)
    if (res.changed) putWorkspace(res.state)
  }
  const pinTabByKey = (key: string) => {
    const res = pinTabByKeyInWorkspace(workspaceRef.current, key)
    if (res.changed) putWorkspace(res.state)
    setWorkerSplitState((prev) => {
      let next = prev
      for (const entry of Object.values(prev.entries)) {
        if (entry.identity.childKey === key && !entry.keptOpen) {
          next = keepWorkerSplitOpen(next, entry.identity)
        }
      }
      return next
    })
  }
  // Gone to: as said by how — a new pinned tab ('tab'), pinned in place or
  // newly opened ('pin'), beside the one shown ('split'), else in the focused
  // group's preview tab. If already open in any group, focus that group & tab
  // instead of opening a duplicate.
  const choose = (e: Entry, how?: PickHow, targetGroupId?: string): void => {
    if (how === 'split') return openSplit(e)
    if (!stack) {
      const mode = how === 'tab' || how === 'pin' ? 'pinned' : 'preview'
      const res = openAgentInWorkspace(workspaceRef.current, { key: e.key, s: e.s.id, pane: e.pane }, mode, newTabId, targetGroupId)
      if (res.changed) putWorkspace(res.state)
      const targetTab = findTabInWorkspace(res.state, res.tabId)?.tab
      if (res.existing) {
        const syncedTab =
          targetTab && (targetTab.s !== e.s.id || (targetTab.pane ?? '') !== (e.pane ?? ''))
            ? { ...targetTab, s: e.s.id, pane: e.pane }
            : targetTab
        if (syncedTab && targetTab && syncedTab !== targetTab) {
          const updated = mapWorkspaceTabs(res.state, (x) => (x.id === syncedTab.id ? syncedTab : x))
          if (updated.changed) putWorkspace(updated.state)
        }
        const hasUrlQuery = typeof location !== 'undefined' ? Boolean(location.search) : true
        const sameFront =
          !res.changed &&
          hasUrlQuery &&
          !pick?.explicit &&
          (pick?.key
            ? pick.key === e.key
            : pick?.s === e.s.id && (pick.pane ?? '') === (e.pane ?? '') && (pick?.inst ?? '') === (entryInst(e, exitedAgentsOn) ?? ''))
        if (!sameFront && syncedTab) return syncPickToTab(syncedTab)
        return
      }
    }
    const inst = entryInst(e, exitedAgentsOn)
    const nextPick: Pick = {
      s: e.s.id,
      pane: e.pane,
      key: e.key,
      ...(inst ? { inst } : {}),
      ...sessionStablePickFields(e.s),
    }
    setPick(nextPick)
    pickKey.current = nextPick
    try {
      local.set(LAST, JSON.stringify(nextPick))
    } catch {
      /* not kept */
    }
    if (stack && screen === 'list') {
      screenRef.current = 'chat'
      setScreen('chat')
      runInternalNav(() => navigate(chatAddress(e, exitedAgentsOn), false, FROM_LIST)) // (down the ladder: an entry)
    } else runInternalNav(() => navigate(chatAddress(e, exitedAgentsOn), true, history.state)) // (another, in its place: its mark kept, wide or not)
  }
  // A new agent (or subagent) asked from the list or row menu: once started, it
  // is gone to (or opened in split view when spawned under the active parent on desktop),
  // its first message waiting in its composer.
  const [newAgent, setNewAgent] = useState<boolean | NewSubagentParent | NewAgentAsk>(false)
  const discoveredShellCount = useDiscoveredShellCount()
  const openDraftTab = (groupId?: string, ask?: NewAgentAsk) => {
    if (stack) {
      setNewAgent(ask ?? true)
      return
    }
    const prevFront = getFocusedTab(workspaceRef.current)
    const srcEntry =
      (prevFront && !isDraftTabKey(prevFront.key) ? resolveTabEntry(prevFront, entriesRef.current) : undefined) ??
      cur ??
      lastCur.current
    const originSessionId = srcEntry?.s.id
    const originDir = srcEntry?.row?.a.cwd || undefined
    const id = newTabId()
    const key = makeDraftTabKey(id)
    const freshSnap = createFreshDraftState({
      tabMode: ask?.initialTab,
      hostId: ask?.hostId,
      sessionId: ask?.sessionId,
      dir: ask?.dir,
      kind: ask?.kind,
      first: ask?.initialDraft,
      agyTransport: ask?.agyTransport,
    })
    draftMapRef.current.set(key, { snap: freshSnap, ask, originSessionId, originDir })
    hadTabs.current = true
    const res = openAgentInWorkspace(workspaceRef.current, { key, s: '' }, 'pinned', newTabId, groupId)
    if (res.changed) putWorkspace(res.state)
    const tab = findTabInWorkspace(res.state, res.tabId)?.tab ?? null
    if (tab) syncPickToTab(tab)
  }
  const [broadcastOpen, setBroadcastOpen] = useState(false)
  const liveAgentsRef = useRef(new Map<string, LiveAgentHandle>())
  const broadcastSentN = useRef(0)
  const [reopening, setReopening] = useState(false)
  const [installHerdrHost, setInstallHerdrHost] = useState<Host | null>(null)
  const userKey = String(user)
  const [emptyHosts, setEmptyHosts] = useState<Host[]>([])
  const [emptyHostsLoaded, setEmptyHostsLoaded] = useState(false)
  const [coldStartSavingHold, setColdStartSavingHold] = useState(false)
  const [coldStartCorraldStep, setColdStartCorraldStep] = useState<ActiveColdStartCorraldStep<Host> | null>(() =>
    getActiveColdStartCorraldStep<Host>(userKey),
  )
  useEffect(() => {
    setColdStartCorraldStep(getActiveColdStartCorraldStep<Host>(userKey))
    return subscribeColdStartCorraldStep(() => {
      setColdStartCorraldStep(getActiveColdStartCorraldStep<Host>(userKey))
    })
  }, [userKey])
  useEffect(() => {
    if (!active) {
      setActiveColdStartCorraldStep(userKey, null)
      setColdStartCorraldStep(null)
    }
  }, [active, userKey])
  useEffect(() => {
    return onNavigate(() => {
      if (typeof window !== 'undefined' && !isAgentsWorkbenchPath(window.location.pathname, getPrefs().defaultHome)) {
        setActiveColdStartCorraldStep(userKey, null)
        setColdStartCorraldStep(null)
      }
    })
  }, [userKey])
  useEffect(() => {
    return () => {
      if (typeof window !== 'undefined' && !isAgentsWorkbenchPath(window.location.pathname, getPrefs().defaultHome)) {
        setActiveColdStartCorraldStep(userKey, null)
      }
    }
  }, [userKey])
  const handleColdStartCorraldStepChange = useCallback(
    (next: ActiveColdStartCorraldStep<Host> | null) => {
      setActiveColdStartCorraldStep(userKey, next)
      setColdStartCorraldStep(next)
    },
    [userKey],
  )
  const coldStartOnboardingHold = coldStartSavingHold || coldStartCorraldStep !== null
  const [hostPickerMode, setHostPickerMode] = useState<'reopen' | 'herdr' | null>(null)
  const reopenConnect = useConnect((s) => {
    if (s.persistence === 'tmux' || s.persistence === 'herdr') {
      readSessionsNow()
      if (s.persistence === 'tmux') choose({ s, key: tmuxKey(s) }, 'tab')
    } else {
      navigate('/t/' + s.id)
    }
  })
  const connectHostById = async (hostId: number, mode: 'reopen' | 'herdr' | 'tmux') => {
    if (reopening || reopenConnect.busyHost !== null) return
    setReopening(true)
    try {
      const h = await api<Host>('GET', '/api/hosts/' + hostId)
      setHostPickerMode(null)
      reopenConnect.connect(h, mode === 'herdr' ? { kind: 'herdr_new' } : mode === 'tmux' ? { kind: 'tmux_new' } : undefined)
    } catch (e) {
      toast(t('agents.reopenFailed', { why: errorText(e) }), true)
    } finally {
      setReopening(false)
    }
  }
  const reopenPlainHost = async () => {
    if (reopening || reopenConnect.busyHost !== null || !sessions) return
    const hostIds = pickPlainSessionHostIds(sessions)
    if (hostIds.length === 0) return navigate('/hosts')
    if (hostIds.length > 1) {
      setHostPickerMode('reopen')
      return
    }
    await connectHostById(hostIds[0], 'reopen')
  }
  const hasMuxSession = !!sessions && canCreateAgentInSessions(sessions)
  const needsEmptyHosts = entries.length === 0 || !hasMuxSession
  useEffect(() => {
    if (!active || sessions === null || !needsEmptyHosts) return
    let loaded = false
    const ctl = createLoadRetryController<Host[]>({
      load: (signal) => api<Host[]>('GET', '/api/hosts', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => loaded,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (list) => {
        if (!Array.isArray(list)) throw new Error('invalid hosts payload')
        loaded = true
        noteCachedHosts(list)
        setEmptyHosts(list)
        setEmptyHostsLoaded(true)
      },
      onError: () => {},
    })
    const unbind = bindLoadRetryBrowserEvents(ctl, onAuthChange)
    ctl.trigger()
    return unbind
  }, [active, sessions === null, needsEmptyHosts])
  const herdrReadyHosts = useMemo(() => pickHerdrReadyHosts(emptyHosts), [emptyHosts])
  const installHerdrTarget = useMemo(() => pickInstallHerdrTarget(emptyHosts, sessions), [emptyHosts, sessions])
  const openHerdrOnReadyHost = () => {
    if (reopening || reopenConnect.busyHost !== null || !herdrReadyHosts.length) return
    if (herdrReadyHosts.length === 1) {
      reopenConnect.connect(herdrReadyHosts[0], { kind: 'herdr_new' })
      return
    }
    setHostPickerMode('herdr')
  }
  const openDraftTabRef = useRef(openDraftTab)
  openDraftTabRef.current = openDraftTab
  useEffect(() => {
    const handleNewAsk = (ask: ReturnType<typeof takeNewAgentAsk>) => {
      if (!stack) {
        openDraftTabRef.current(undefined, ask ?? undefined)
        return
      }
      if (ask && Object.keys(ask).length > 0) {
        setNewAgent(ask)
      } else {
        setNewAgent(true)
      }
    }
    const on = () => {
      if (!active) return
      handleNewAsk(takeNewAgentAsk())
    }
    if (active) {
      const pending = takeNewAgentAsk()
      if (pending) handleNewAsk(pending)
    }
    window.addEventListener(NEW_AGENT, on)
    return () => {
      window.removeEventListener(NEW_AGENT, on)
    }
  }, [active, stack])
  useEffect(() => {
    const on = () => {
      if (!active) return
      setBroadcastOpen(true)
    }
    window.addEventListener(BROADCAST_AGENTS, on)
    return () => window.removeEventListener(BROADCAST_AGENTS, on)
  }, [active])
  useEffect(() => onAuthChange(() => setBroadcastOpen(false)), [])
  // Keep tabs' session & pane metadata in sync with live entries across all
  // groups (also heals migrated legacy split tabs whose session id wasn't saved).
  const entryMetaSig = useMemo(() => {
    if (!entries.length) return ''
    return tabs
      .map((x) => {
        const e = entries.find((en) => en.key === x.key)
        return e && (e.s.id !== x.s || (e.pane ?? '') !== (x.pane ?? '')) ? `${x.id}:${e.s.id}:${e.pane ?? ''}` : ''
      })
      .filter(Boolean)
      .join('\n')
  }, [entries, tabs])
  useEffect(() => {
    if (!entryMetaSig) return
    const res = mapWorkspaceTabs(workspaceRef.current, (tab) => {
      const e = entries.find((en) => en.key === tab.key)
      if (!e || (e.s.id === tab.s && (e.pane ?? '') === (tab.pane ?? ''))) return tab
      return { ...tab, s: e.s.id, pane: e.pane }
    })
    if (res.changed) putWorkspace(res.state)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [entryMetaSig])
  // Keep the workspace aligned with what is shown (URL navigation, ⌘K palette,
  // notifications, back/forward, initial load): if already open in any group,
  // switch focus to that group; otherwise open in the focused group's preview tab.
  // After a v1 migration with an unresolved URL pick, existing tabs are activated
  // in their own group without overriding the migrated focusedGroupId.
  useEffect(() => {
    if (!workbenchActive || !cur || (stack && screen === 'list')) return
    const ws = workspaceRef.current
    if (migratedUrlPending.current) {
      migratedUrlPending.current = null
      const rec = reconcileMigratedUrlTarget(ws, { key: cur.key, s: cur.s.id, pane: cur.pane }, newTabId)
      if (rec.changed) putWorkspace(rec.state)
      if (rec.matchedExisting) {
        const ft = getFocusedTab(rec.state)
        if (ft && ft.key !== cur.key) syncPickToTab(ft)
        else if (ft && workbenchActiveRef.current) runInternalNav(() => navigate(chatAddress(tabPick(ft), exitedAgentsOn, cur.s), true, history.state))
      }
      return
    }
    const f = getFocusedTab(ws)
    // Never hijack an actively focused inline Draft Tab ("新对话") when
    // sessions load or background `cur` resolves with no explicit URL target.
    if (f && isDraftTabKey(f.key) && !pick?.explicit && !named.current) return
    if (f && f.key === cur.key) {
      if (f.s !== cur.s.id || (f.pane ?? '') !== (cur.pane ?? '')) {
        const synced = mapWorkspaceTabs(ws, (x) => (x.id === f.id ? { ...x, s: cur.s.id, pane: cur.pane } : x))
        if (synced.changed) putWorkspace(synced.state)
      }
      return
    }
    if (
      f &&
      (instFromKey(f.key, exitedAgentsOn) ?? '') === (entryInst(cur, exitedAgentsOn) ?? '') &&
      adoptsTab({ s: f.s, pane: f.pane, key: f.key }, { s: cur.s.id, pane: cur.pane, key: cur.key }, !!findAgentInWorkspace(ws, cur.key))
    ) {
      migrateAgentDraftKeys(f.key, cur.key, cur.pane ?? f.pane)
      migratePendingAutoSendKey(f.key, cur.key)
      const adopted = mapWorkspaceTabs(ws, (x) => (x.id === f.id ? { ...x, key: cur.key, s: cur.s.id, pane: cur.pane } : x))
      if (adopted.changed) putWorkspace(adopted.state)
      if (shownKey.current === f.key) shownKey.current = cur.key
      if (pickKey.current?.key === f.key) pickKey.current = { ...pickKey.current, key: cur.key, pane: cur.pane ?? pickKey.current.pane }
      return
    }
    const openMode = initialUrlPinnedRef.current ? 'pinned' : 'preview'
    initialUrlPinnedRef.current = false
    const res = openAgentInWorkspace(ws, { key: cur.key, s: cur.s.id, pane: cur.pane }, openMode, newTabId)
    if (res.changed) putWorkspace(res.state)
    const activeTab = findTabInWorkspace(res.state, res.tabId)?.tab
    if (activeTab && res.existing) {
      const syncedTab =
        activeTab.s !== cur.s.id || (activeTab.pane ?? '') !== (cur.pane ?? '')
          ? { ...activeTab, s: cur.s.id, pane: cur.pane }
          : activeTab
      if (syncedTab !== activeTab) {
        const updated = mapWorkspaceTabs(res.state, (x) => (x.id === syncedTab.id ? syncedTab : x))
        if (updated.changed) putWorkspace(updated.state)
      }
      syncPickToTab(syncedTab)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [workbenchActive, cur?.key, cur?.s.id, cur?.pane, screen])
  // Emit Move-to-New-Window ACK once destination window owns its distinct winId
  // and commits the transferred target tab into this window's workspace.
  useEffect(() => {
    const xferId = pendingXferIdRef.current
    if (!xferId) return
    const targetWinId = getCurrentWindowId(user)
    if (!targetWinId) return
    const committed = getFocusedTab(workspace)
    if (!committed || isDraftTabKey(committed.key)) return
    if (cur && committed.key !== cur.key) return
    pendingXferIdRef.current = null
    clearPendingWindowXferId(user)
    emitWindowTabTransferAck({ xferId, uid: user, tabKey: committed.key, targetWinId })
  }, [workspace, user, cur?.key])
  // Smart SW notification click probe: rank how well this /agents window matches
  // the incoming notification target (3 = visible pane, 2 = background tab,
  // 1 = ready /agents window, 0 = inactive or blocked by modal).
  useEffect(() => {
    setAgentsWindowProbe((u: URL) => {
      if (!activeRef.current || modalShown()) return { rank: 0 }
      const q = u.searchParams
      const s = q.get('s')?.trim() ?? ''
      const pane = q.get('pane') ?? undefined
      const inst = exitedAgentsOn ? (q.get('inst')?.trim() ?? '') : ''
      const stable = parseStableSessionIdentity(q)
      if (!s && !stable && !inst) return { rank: 1 }
      const resolved = !inst
        ? resolveAgentDeepLink(entriesRef.current, sessionsRef.current ?? [], { s, pane, ...stable }, { exitedAgentsOn, tmuxKey })
        : entriesRef.current.find((e) => e.row?.a.instance_id === inst)
      const matchesTab = (tab: AgentTab | undefined): boolean => {
        if (!tab || isDraftTabKey(tab.key)) return false
        if (resolved && tab.key === resolved.key) return true
        if (inst && instFromKey(tab.key, exitedAgentsOn) === inst) return true
        if (s && tab.s === s && (pane === undefined || (tab.pane ?? '') === pane)) return true
        return false
      }
      const ws = workspaceRef.current
      if (!stack || screenRef.current === 'chat') {
        const vis = getVisibleGroups(ws, canSplitRef.current)
        if (vis.some((g) => matchesTab(g.tabs.find((x) => x.id === g.front)))) return { rank: 3 }
      }
      if (flattenWorkspaceTabs(ws).some((tab) => matchesTab(tab))) return { rank: 2 }
      return { rank: 1 }
    })
    return () => setAgentsWindowProbe(null)
  }, [exitedAgentsOn, stack])
  // Activate a tab (focusing its group and syncing the browser address).
  const goTab = (x: AgentTab, groupId?: string) => {
    const ws = workspaceRef.current
    const gid = groupId ?? findTabInWorkspace(ws, x.id)?.group.id ?? ws.focusedGroupId
    const res = activateTabInWorkspace(ws, gid, x.id)
    if (res.changed) putWorkspace(res.state)
    syncPickToTab(x)
  }
  const focusGroup = (groupId: string) => {
    const res = focusGroupInWorkspace(workspaceRef.current, groupId)
    if (!res.changed) return
    putWorkspace(res.state)
    syncPickToTab(getFocusedTab(res.state))
  }
  // Close one or more tabs (their agents go on): closing the last tab of a
  // split group collapses back to single-pane mode automatically.
  const [closedTabs, setClosedTabs] = useState<ClosedTabEntry<AgentTab>[]>([])
  const closedTabsRef = useRef<ClosedTabEntry<AgentTab>[]>([])
  closedTabsRef.current = closedTabs
  const closedMissingSinceRef = useRef(new Map<string, number>())
  useEffect(() => {
    setClosedTabsCount(closedTabs.length)
  }, [closedTabs.length])
  useEffect(
    () =>
      onAuthChange(() => {
        draftMapRef.current.clear()
        setPendingCloseDraftIds(null)
        setClosedTabs([])
        setClosedTabsCount(0)
        closedMissingSinceRef.current.clear()
        setWorkerSplitState(createWorkerSplitAutoCloseState())
        setWorkerBlockedTabs({})
      }),
    [],
  )
  useEffect(
    () =>
      registerDraftCheck(() => {
        for (const tab of flattenWorkspaceTabs(workspaceRef.current)) {
          if (isDraftTabKey(tab.key) && hasSubstantialDraftInput(draftMapRef.current.get(tab.key)?.snap)) {
            return true
          }
        }
        return false
      }),
    [],
  )
  const [workerSplitState, setWorkerSplitState] = useState<WorkerSplitAutoCloseState>(() => createWorkerSplitAutoCloseState())
  const workerSplitStateRef = useRef(workerSplitState)
  workerSplitStateRef.current = workerSplitState
  const [workerBlockedTabs, setWorkerBlockedTabs] = useState<Record<string, boolean>>({})
  const workerBlockedTabsRef = useRef(workerBlockedTabs)
  workerBlockedTabsRef.current = workerBlockedTabs
  const handleWorkerInputBlockChange = useCallback((tabId: string, blocked: boolean) => {
    setWorkerBlockedTabs((prev) => {
      if (Boolean(prev[tabId]) === blocked) return prev
      const next = { ...prev }
      if (blocked) next[tabId] = true
      else delete next[tabId]
      return next
    })
  }, [])
  const [workerNowMs, setWorkerNowMs] = useState(() => Date.now())
  const [dictationLeaveAction, setDictationLeaveAction] = useState<(() => void) | null>(null)
  const [pendingCloseDraftIds, setPendingCloseDraftIds] = useState<ReadonlySet<string> | null>(null)
  const guardDictationUnmount = (proceed: () => void) => {
    if (hasActiveUnsavedDictation()) {
      setDictationLeaveAction(() => proceed)
      return
    }
    proceed()
  }
  const isLiveUnsavedDraftTab = (tab: AgentTab): boolean =>
    isDraftTabKey(tab.key) && hasUnsavedDraftContent(draftMapRef.current.get(tab.key)?.snap)
  const isSubstantialDraftTab = (tab: AgentTab): boolean =>
    isDraftTabKey(tab.key) && hasSubstantialDraftInput(draftMapRef.current.get(tab.key)?.snap)

  const closeTabsNow = (ids: ReadonlySet<string>) => {
    const ws = workspaceRef.current
    const closedKeys = new Set(flattenWorkspaceTabs(ws).filter((x) => ids.has(x.id)).map((x) => x.key))
    const closedList: ClosedTabEntry<AgentTab>[] = []
    const nowMs = Date.now()
    for (const g of ws.groups) {
      g.tabs.forEach((tab, index) => {
        if (ids.has(tab.id) && !isDraftTabKey(tab.key)) {
          closedList.push({
            tab,
            groupId: g.id,
            index,
            wasPinned: Boolean(tab.pinned),
            wasPreview: Boolean(tab.preview),
            closedAt: nowMs,
          })
        }
      })
    }
    if (closedList.length > 0) {
      setClosedTabs((prev) => pushClosedTabs(prev, closedList))
    }
    setWorkerSplitState((prev) => {
      let next = prev
      for (const g of ws.groups) {
        for (const tab of g.tabs) {
          if (ids.has(tab.id)) next = removeWorkerSplitEntry(next, tab.id, tab.key)
        }
      }
      return next
    })
    for (const k of closedKeys) {
      if (isDraftTabKey(k)) draftMapRef.current.delete(k)
    }
    setArriving((prev) => {
      if (prev.size === 0) return prev
      let changed = false
      const next = new Map(prev)
      for (const [reqId, item] of prev) {
        if (closedKeys.has(item.key) && !item.tabClosed) {
          next.set(reqId, { ...item, tabClosed: true })
          changed = true
        }
      }
      return changed ? next : prev
    })
    const prevFront = getFocusedTab(ws)
    const res = closeTabsInWorkspace(ws, ids)
    if (!res.changed) return
    const nextFront = getFocusedTab(res.state)
    if (nextFront && (prevFront?.key ?? null) !== nextFront.key) holdSideScroll(nextFront.key)
    putWorkspace(res.state)
    if ((prevFront?.id ?? null) !== (nextFront?.id ?? null)) {
      syncPickToTab(nextFront)
    }
  }
  const reopenClosedTab = () => {
    if (stack) return
    const ws = workspaceRef.current
    const openKeys = new Set(flattenWorkspaceTabs(ws).map((x) => x.key))
    const liveKeys = new Set(entriesRef.current.map((e) => e.key))
    const sList = sessionsRef.current
    const sMissing = !sList || sList.some(summaryMissing)
    const sById = new Map((sList ?? []).map((x) => [x.id, x]))
    const nowMs = Date.now()
    const reconnectingClosed = new Set(
      closedTabsRef.current
        .filter((e) => {
          const s = sById.get(e.tab.s)
          return Boolean(s && (s.state === 'reconnecting' || summaryMissing(s)))
        })
        .map((e) => e.tab.key),
    )
    syncClosedMissingSince(
      closedTabsRef.current.map((e) => e.tab.key),
      liveKeys,
      !sMissing,
      closedMissingSinceRef.current,
      nowMs,
      reconnectingClosed,
    )
    // Distinguish confirmed-gone sessions from hosts that are currently reconnecting,
    // loading summaries, empty during gateway restart, or within the 15s grace window
    // from first observed absence (never closedAt). Uncertain entries are skipped for
    // this pop and PRESERVED in nextStack (P1-7).
    const classifyClosedEntry = (entry: ClosedTabEntry<AgentTab>): ClosedTabStatus => {
      const sess = sById.get(entry.tab.s)
      return classifyClosedTabAvailability({
        key: entry.tab.key,
        goneKeys: goneRef.current,
        liveKeys,
        summariesMissing: sMissing,
        entriesEmpty: entriesRef.current.length === 0,
        sessionReconnecting: sess?.state === 'reconnecting',
        sessionSummaryMissing: Boolean(sess && summaryMissing(sess)),
        firstObservedMissingAt: closedMissingSinceRef.current.get(entry.tab.key),
        nowMs,
        graceMs: MISSING_MS,
      })
    }
    const pop = popReopenableTab(closedTabsRef.current, openKeys, {
      classifyEntry: classifyClosedEntry,
      groups: ws.groups.map((g) => ({
        id: g.id,
        tabs: g.tabs.map((x) => ({ key: x.key, pinned: Boolean(x.pinned), preview: x.preview })),
      })),
      activeGroupId: ws.focusedGroupId,
      isPinnedTab: (x) => Boolean(x.pinned),
    })
    setClosedTabs(pop.nextStack)
    if (!pop.entry) {
      toast(t('tabs.reopenClosedEmpty'))
      return
    }
    const liveEntry = entriesRef.current.find((e) => e.key === pop.entry!.tab.key)
    const restoredTab: AgentTab = {
      ...pop.entry.tab,
      id: newTabId(),
      s: liveEntry?.s.id ?? pop.entry.tab.s,
      pane: liveEntry?.pane ?? pop.entry.tab.pane,
    }
    if (pop.entry.wasPinned) {
      restoredTab.pinned = true
      delete restoredTab.preview
    } else {
      delete restoredTab.pinned
      if (pop.entry.wasPreview) restoredTab.preview = true
      else delete restoredTab.preview
    }
    const targetGroupId = pop.targetGroupId ?? ws.focusedGroupId
    const nextGroups = ws.groups.map((g) => {
      if (g.id !== targetGroupId) return g
      const nextTabs = [...g.tabs]
      if (restoredTab.preview) {
        const existingPreviewIdx = nextTabs.findIndex((x) => x.preview)
        if (existingPreviewIdx >= 0) nextTabs[existingPreviewIdx] = { ...nextTabs[existingPreviewIdx], preview: undefined }
      }
      const idx = Math.max(0, Math.min(pop.insertIndex, nextTabs.length))
      nextTabs.splice(idx, 0, restoredTab)
      return { ...g, tabs: normalizeAgentTabs(nextTabs), front: restoredTab.id }
    })
    const nextWs = { ...ws, groups: nextGroups, focusedGroupId: targetGroupId }
    putWorkspace(nextWs)
    syncPickToTab(restoredTab)
  }
  const closeTabs = (ids: ReadonlySet<string>) => {
    const ws = workspaceRef.current
    const unmountsVisibleChat = ws.groups.some((g) => {
      if (!g.front || !ids.has(g.front)) return false
      return true
    })
    if (unmountsVisibleChat && hasActiveUnsavedDictation()) {
      guardDictationUnmount(() => closeTabsNow(ids))
      return
    }
    closeTabsNow(ids)
  }
  const requestCloseTabs = (ids: ReadonlySet<string>) => {
    const ws = workspaceRef.current
    const hasProtectedDraft = flattenWorkspaceTabs(ws).some((tab) => ids.has(tab.id) && isSubstantialDraftTab(tab))
    if (hasProtectedDraft) {
      setPendingCloseDraftIds(new Set(ids))
      return
    }
    closeTabs(ids)
  }
  // P1-R2-06: Defer closing draft tabs when an async launch finishes while the
  // user is on /inbox, and flush them once workbenchActive turns back to true.
  const deferredCloseTabsRef = useRef<Set<string>>(new Set())
  useEffect(() => {
    if (!workbenchActive || deferredCloseTabsRef.current.size === 0) return
    const toClose = new Set(deferredCloseTabsRef.current)
    deferredCloseTabsRef.current.clear()
    closeTabs(toClose)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [workbenchActive])
  // An agent actively closed by the user in Corral (sidebar menu, header menu,
  // or terminal shortcut): close its tab directly (same as clicking × on the
  // tab) and keep the sidebar scroll position intact.
  const handleAgentClosedRef = useRef<(key: string) => void>(() => {})
  const handleAgentClosed = (key: string) => {
    setArriving((prev) => {
      if (prev.size === 0) return prev
      let changed = false
      const next = new Map(prev)
      for (const [reqId, item] of prev) {
        if (item.key === key) {
          next.delete(reqId)
          changed = true
        }
      }
      return changed ? next : prev
    })
    setPendingAutoSend(key, null)
    setGone((g) => new Set(g).add(key))
    readSessionsNow()
    if (stack) {
      if (lastCur.current?.key === key) toList()
      return
    }
    const ws = workspaceRef.current
    const prevFront = getFocusedTab(ws)
    const res = closeAgentInWorkspace(ws, key)
    if (!res.changed) return
    const nextFront = getFocusedTab(res.state)
    if (nextFront && (prevFront?.key ?? null) !== nextFront.key) holdSideScroll(nextFront.key)
    putWorkspace(res.state)
    if ((prevFront?.id ?? null) !== (nextFront?.id ?? null)) {
      syncPickToTab(nextFront)
    }
  }
  handleAgentClosedRef.current = handleAgentClosed
  useEffect(() => {
    const onClosedEv = (e: Event) => {
      const key = (e as CustomEvent<{ key?: string }>).detail?.key
      if (key) handleAgentClosedRef.current(key)
    }
    window.addEventListener(AGENT_CLOSED_EVENT, onClosedEv)
    return () => window.removeEventListener(AGENT_CLOSED_EVENT, onClosedEv)
  }, [])
  const paletteActRef = useRef<(a: PaletteAction) => void>(() => {})
  paletteActRef.current = (a) => {
    if (!workbenchActiveRef.current) return
    if (a.type === 'open-draft-tab') {
      if (stack) {
        askNewAgent()
      } else {
        openDraftTab()
      }
      return
    }
    if (a.type === 'restart-agent') {
      const target =
        (a.targetKey ? entries.find((e) => e.key === a.targetKey) : undefined) ??
        focusedEntry ??
        cur
      if (target) requestRestartEntryRef.current(target)
      return
    }
    if (stack) return
    const ws = workspaceRef.current
    if (a.type === 'step-tab') {
      const g = getFocusedGroup(ws)
      const l = g.tabs
      const at = l.findIndex((x) => x.id === g.front)
      if (l.length > 1 && at >= 0) {
        goTab(l[(at + a.dir + l.length) % l.length], g.id)
      }
      return
    }
    if (a.type === 'focus-other-split') {
      if (ws.groups.length > 1) {
        const other = ws.groups.find((g) => g.id !== ws.focusedGroupId)
        if (other) focusGroup(other.id)
      }
      return
    }
    if (a.type === 'toggle-split') {
      if (ws.groups.length > 1) {
        const focusId = a.tabId && findTabInWorkspace(ws, a.tabId) ? a.tabId : (getFocusedTab(ws)?.id ?? undefined)
        expandSplit(focusId)
        return
      }
      const targetTab =
        (a.tabId ? findTabInWorkspace(ws, a.tabId)?.tab : null) ?? getFocusedTab(ws)
      if (targetTab && canSplit) splitTab(targetTab, 'row')
      return
    }
    if (a.type === 'reopen-closed-tab') {
      reopenClosedTab()
      return
    }
    if (a.type === 'recent-tabs') {
      openRecentSwitcherRef.current('palette')
      return
    }
    if (a.type === 'move-tab-to-new-window') {
      const targetTab = (a.tabId ? findTabInWorkspace(ws, a.tabId)?.tab : null) ?? getFocusedTab(ws)
      if (targetTab && !isDraftTabKey(targetTab.key)) moveTabToNewWindow(targetTab)
      return
    }
    if (
      a.type !== 'close-tab' &&
      a.type !== 'close-other-tabs' &&
      a.type !== 'keep-tab-open' &&
      a.type !== 'pin-tab' &&
      a.type !== 'unpin-tab'
    ) {
      return
    }
    const targetId =
      a.tabId && findTabInWorkspace(ws, a.tabId) ? a.tabId : (getFocusedTab(ws)?.id ?? null)
    if (!targetId) return
    if (a.type === 'close-tab') requestCloseTabs(new Set([targetId]))
    else if (a.type === 'close-other-tabs') {
      const others = new Set(
        flattenWorkspaceTabs(ws)
          .filter((x) => x.id !== targetId && !x.pinned && !isLiveUnsavedDraftTab(x))
          .map((x) => x.id),
      )
      if (others.size) closeTabs(others)
    } else if (a.type === 'keep-tab-open') pinTab(targetId)
    else if (a.type === 'pin-tab') {
      const targetTab = findTabInWorkspace(ws, targetId)?.tab
      if (targetTab && !targetTab.pinned) toggleTruePinTab(targetId)
    } else if (a.type === 'unpin-tab') {
      const targetTab = findTabInWorkspace(ws, targetId)?.tab
      if (targetTab?.pinned) toggleTruePinTab(targetId)
    }
  }
  useEffect(() => {
    if (!active) return
    if (typeof window === 'undefined' || typeof window.addEventListener !== 'function') return
    const onAct = (e: Event) => {
      const detail = (e as CustomEvent<PaletteAction>).detail
      if (detail) paletteActRef.current(detail)
    }
    window.addEventListener(PALETTE_ACTION_EVENT, onAct)
    return () => {
      if (typeof window !== 'undefined' && typeof window.removeEventListener === 'function') {
        window.removeEventListener(PALETTE_ACTION_EVENT, onAct)
      }
    }
  }, [active])
  // When a tmux session is renamed, migrate open agent tabs across all groups,
  // current pick, and pinned agent keys so associations stay intact (handling
  // both current server-scoped tmuxKey and legacy host|tmux|name keys).
  const onSessionRenamedRef = useRef<(d: SessionRenamedPayload) => void>(() => {})
  onSessionRenamedRef.current = (d) => {
    if (d.persistence === 'tmux' && d.oldMuxSession && d.newMuxSession && d.oldMuxSession !== d.newMuxSession) {
      const live = sessions?.find((x) => x.id === d.id)
      const liveMeta = live?.meta?.t === 'tmux' ? live.meta : undefined
      const { oldKeys, newKey } = tmuxRenameMigrationKeys({
        host_id: d.host_id,
        tmuxSocket: d.tmuxSocket ?? live?.tmux_socket,
        tmuxSocketPath: d.tmuxSocketPath || liveMeta?.socket_path,
        tmuxServerPid: d.tmuxServerPid || liveMeta?.server_pid,
        oldMuxSession: d.oldMuxSession,
        newMuxSession: d.newMuxSession,
      })
      const oldSet = new Set(oldKeys)
      let nextWs = workspaceRef.current
      let wsChanged = false
      for (const oldKey of oldKeys) {
        const migrated = migrateWorkspaceKey(nextWs, oldKey, newKey)
        if (migrated.changed) {
          nextWs = migrated.state
          wsChanged = true
        }
      }
      if (wsChanged) putWorkspace(nextWs)
      if (pickKey.current?.key && oldSet.has(pickKey.current.key)) {
        pickKey.current = { ...pickKey.current, key: newKey, muxSession: d.newMuxSession }
      }
      setPick((p) => (p && p.key && oldSet.has(p.key) ? { ...p, key: newKey, muxSession: d.newMuxSession } : p))
      if (shownKey.current && oldSet.has(shownKey.current)) shownKey.current = newKey
      try {
        const last = JSON.parse(local.get(LAST) ?? 'null')
        if (last && typeof last.key === 'string' && oldSet.has(last.key)) {
          local.set(LAST, JSON.stringify({ ...last, key: newKey, muxSession: d.newMuxSession }))
        }
      } catch {
        /* ignore */
      }
      const pinMig = migratePinnedKeys(prefs.pinnedAgents, oldKeys, newKey)
      if (pinMig.changed) {
        setPrefs({ pinnedAgents: pinMig.pins })
      }
    }
    readSessionsNow()
  }
  useEffect(() => {
    const onRenamed = (e: Event) => {
      const detail = (e as CustomEvent<SessionRenamedPayload>).detail
      if (detail) onSessionRenamedRef.current(detail)
    }
    window.addEventListener(SESSION_RENAMED_EVENT, onRenamed)
    return () => window.removeEventListener(SESSION_RENAMED_EVENT, onRenamed)
  }, [])
  // Upgrade persisted legacy `host|tmux|name` pins and pre-summary tmux tab keys
  // once tmux server identity arrives so pins and pinned tabs stay matched.
  useEffect(() => {
    if (!sessions?.length) return
    const upPins = upgradeLegacyTmuxKeys(prefs.pinnedAgents, sessions)
    if (upPins.changed) setPrefs({ pinnedAgents: upPins.keys })
    const byId = new Map(sessions.map((s) => [s.id, s]))
    let nextWs = workspaceRef.current
    let wsChanged = false
    for (const tab of flattenWorkspaceTabs(nextWs)) {
      const s = byId.get(tab.s)
      if (!s || !isEarlierTmuxKeyForSession(tab.key, s, tab.pane)) continue
      const nextKey = tab.pane ? agentKey(s, tab.pane) : tmuxKey(s)
      if (nextKey === tab.key) continue
      migrateAgentDraftKeys(tab.key, nextKey, tab.pane)
      migratePendingAutoSendKey(tab.key, nextKey)
      const mig = migrateWorkspaceKey(nextWs, tab.key, nextKey)
      if (mig.changed) {
        nextWs = mig.state
        wsChanged = true
      }
      if (shownKey.current === tab.key) shownKey.current = nextKey
      if (pickKey.current?.key === tab.key) pickKey.current = { ...pickKey.current, key: nextKey }
    }
    if (wsChanged) putWorkspace(nextWs)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sessions, prefs.pinnedAgents])
  const moveTab = (groupId: string, id: string, to: number) => {
    const res = moveTabInWorkspace(workspaceRef.current, id, groupId, to)
    if (res.changed) putWorkspace(res.state)
  }
  const moveTabAcross = (id: string, targetGroupId: string, targetIndex?: number) => {
    const res = moveTabInWorkspace(workspaceRef.current, id, targetGroupId, targetIndex)
    if (!res.changed) return
    putWorkspace(res.state)
    syncPickToTab(getFocusedTab(res.state))
  }
  const splitTab = (tab: AgentTab, direction: SplitDirection) => {
    if (!canSplit) return
    const dir: SplitDirection = direction === 'col' && !canSplitCol ? 'row' : direction
    const res = splitAgentTab(workspaceRef.current, tab.id, dir, newGroupId)
    if (!res.changed) return
    putWorkspace(res.state)
    syncPickToTab(getFocusedTab(res.state))
  }
  const moveTabToOther = (tab: AgentTab) => {
    if (!canSplit) return
    const res = moveTabToOtherGroup(workspaceRef.current, tab.id)
    if (!res.changed) return
    putWorkspace(res.state)
    syncPickToTab(getFocusedTab(res.state))
  }
  const moveTabToNewWindow = (tab: AgentTab) => {
    if (isDraftTabKey(tab.key)) return
    const sourceWinId = getCurrentWindowId(user) ?? ''
    const liveEntry = resolveTabEntry(tab, entriesRef.current)
    const address = chatAddress(liveEntry ?? tab, exitedAgentsOn, liveEntry ? undefined : sessionsRef.current?.find((x) => x.id === tab.s))
    const { xferId } = startWindowTabTransfer({
      uid: user,
      tabId: tab.id,
      tabKey: tab.key,
      sourceWinId,
      onValidAck: () => {
        const curTab = findTabInWorkspace(workspaceRef.current, tab.id)?.tab
        if (curTab && curTab.key === tab.key) closeTabs(new Set([tab.id]))
      },
    })
    openInNewTab(location.origin + appendNewWindowParams(address, xferId))
  }
  const toggleSplitDir = () => {
    const curDir = effectiveSplitDirection(workspaceRef.current.direction, vpInfo)
    const next: SplitDirection = curDir === 'col' ? 'row' : 'col'
    if (next === 'col' && !canSplitCol) return
    const res = setSplitDirectionInWorkspace(workspaceRef.current, next)
    if (res.changed) putWorkspace(res.state)
  }
  const setSplitRatio = (ratio: number, dir?: SplitDirection, spanPx?: number) => {
    const targetDir = dir ?? effectiveSplitDirection(workspaceRef.current.direction, vpInfo)
    const span = spanPx ?? (targetDir === 'col' ? (groupsEl.current?.clientHeight ?? 0) : (groupsEl.current?.clientWidth ?? 0))
    const minPx = targetDir === 'col' ? MIN_SPLIT_COL_PANE_HEIGHT : MIN_SPLIT_ROW_PANE_WIDTH
    const clamped = clampSplitRatioForSpan(ratio, span, minPx)
    const res = setSplitRatioInWorkspace(workspaceRef.current, clamped, targetDir)
    if (res.changed) putWorkspace(res.state)
  }
  // An address naming an agent not there (non-explicit fallback, e.g. stale saved
  // state): restore the tab in front. Explicit deep links (?s=...) stay on the
  // explicit missing-session state instead of silently opening another agent.
  useEffect(() => {
    if (!active || !unresolved || pickIsFront || pick?.explicit) return
    if (named.current) toast(t('agents.namedGone'))
    named.current = false
    const f = getFocusedTab(workspaceRef.current)
    if (f) syncPickToTab(f)
    else {
      setPick(null)
      pickKey.current = null
      runInternalNav(() => navigate('/agents', true, history.state))
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [active, unresolved, pickIsFront, pick?.explicit])
  type Drawn = DrawnViewSlot<ReactNode, KeptBox>
  // (The kept views as last put on the page, keyed by stable `slotId` across
  // visible tabs, hidden pinned tabs, and the small-capacity preview warm pool
  // so preview A <-> B toggling, splits, cross-group moves, and convoCarry
  // pane upgrades preserve live React state, in-flight uploads, and dictation.)
  const drawn = useRef(new Map<string, Drawn>())
  const drawnSlotSeq = useRef(0)
  const drawnAuthSig = useRef(`${user}\0${authGen()}`)
  const committedDrawnOrderRef = useRef<string[]>([])
  const drawing = useRef<{ next: Map<string, Drawn>; gone: KeptBox[]; visibleIds: Set<string>; removedSlotIds: string[]; orderedIds: string[] } | null>(null)
  useLayoutEffect(() => {
    const w = drawing.current
    if (!w) return
    drawn.current = w.next
    committedDrawnOrderRef.current = w.orderedIds
    for (const slotId of w.removedSlotIds) {
      protectedSlotIdsRef.current.delete(slotId)
      viewIdentity.current.delete(slotId)
    }
    for (const [k, v] of w.next) hideBox(v.box, !w.visibleIds.has(k))
    for (const b of w.gone) letGoBox(b)
  })
  // Immediately dispose every kept view & warm-pool slot on auth change / logout / forgetConversations.
  useEffect(() => {
    const clearPool = () => {
      const gone = clearDrawnViewPool(drawn.current)
      committedDrawnOrderRef.current = []
      protectedSlotIdsRef.current.clear()
      viewIdentity.current.clear()
      for (const b of gone) letGoBox(b)
    }
    const offAuth = onAuthChange(clearPool)
    const offForget = onForgetConversations(clearPool)
    return () => {
      offAuth()
      offForget()
    }
  }, [])
  // (The page itself going — wider or narrower than 700, a sign-out —: each kept view let go with it.)
  useLayoutEffect(
    () => () => {
      const gone = clearDrawnViewPool(drawn.current)
      committedDrawnOrderRef.current = []
      protectedSlotIdsRef.current.clear()
      for (const b of gone) letGoBox(b)
    },
    [],
  )
  const newTab = (groupId?: string, _anchor?: HTMLElement | null) => {
    openDraftTab(groupId)
  }
  const armWorkerSplit = (
    childEntry: Entry,
    tabId: string,
    nextState: AgentWorkspaceState<AgentTab>,
    opts?: { armedOnOpenWhileRunning?: boolean; parentKey?: string },
  ) => {
    if (nextState.groups.length !== 2) return
    const primaryGroup = nextState.groups[0]
    const secondaryGroup = nextState.groups[1]
    if (!secondaryGroup.tabs.some((x) => x.id === tabId)) return
    const primaryFront = primaryGroup.tabs.find((x) => x.id === primaryGroup.front)
    const parentKey = opts?.parentKey ?? primaryFront?.key ?? ''
    if (!parentKey || parentKey === childEntry.key) return
    const reconciledChildStatus = reconcileWorkerLifecycleStatus(
      liveStatusesRef.current[childEntry.key]?.agentStatus,
      childEntry.row?.status,
      true,
    )
    const isRunningNow = isActiveWorkerStatus(reconciledChildStatus)
    const shouldArmOnOpen = Boolean(opts?.armedOnOpenWhileRunning) || isRunningNow
    const childStatus =
      reconciledChildStatus !== 'unknown'
        ? reconciledChildStatus
        : opts?.armedOnOpenWhileRunning
          ? 'active'
          : ''
    const childParentKey =
      childEntry.row && !childEntry.row.lost && childEntry.row.a.parent_pane
        ? agentKey(childEntry.s, childEntry.row.a.parent_pane)
        : undefined
    const isConfirmedChild =
      Boolean(opts?.armedOnOpenWhileRunning) ||
      (childParentKey === parentKey && isConfirmedLineageSource(childEntry.row?.a.lineage_source))
    const autoCloseEligible = isConfirmedChild && shouldArmOnOpen
    const lost = Boolean(
      childEntry.row?.lost || childEntry.row?.reconnecting || childEntry.s.state === 'reconnecting',
    )
    setWorkerSplitState((prev) =>
      registerWorkerSplit(prev, {
        identity: { tabId, groupId: secondaryGroup.id, childKey: childEntry.key, parentKey },
        autoCloseEligible,
        status: childStatus,
        armedOnOpenWhileRunning: Boolean(opts?.armedOnOpenWhileRunning),
        isBlockedOnInput: Boolean(workerBlockedTabsRef.current[tabId]) || lost,
        nowMs: Date.now(),
      }),
    )
  }
  const openSplit = (e: Entry, dir?: SplitDirection, opts?: { armedOnOpenWhileRunning?: boolean; parentKey?: string }): void => {
    if (!canSplit) return choose(e, 'tab')
    const ws = workspaceRef.current
    const res = openAgentInSplit(ws, { key: e.key, s: e.s.id, pane: e.pane }, dir ?? ws.direction, newTabId, newGroupId)
    if (res.changed) putWorkspace(res.state)
    const tab = findTabInWorkspace(res.state, res.tabId)?.tab ?? null
    if (tab) {
      syncPickToTab(tab)
      armWorkerSplit(e, tab.id, res.state, opts)
    }
  }
  const openParentChildSplit = (parent: Entry, child: Entry) => {
    if (!canSplit) return choose(child, 'tab')
    choose(parent, 'pin')
    openSplit(child, undefined, { parentKey: parent.key })
  }
  const swapSplit = () => {
    const res = swapGroupsInWorkspace(workspaceRef.current)
    if (res.changed) putWorkspace(res.state)
  }
  const expandSplit = (focusTabId?: string) => {
    const ws = workspaceRef.current
    const res = mergeGroupsInWorkspace(ws, focusTabId ?? getFocusedTab(ws)?.id)
    if (!res.changed) return
    putWorkspace(res.state)
    syncPickToTab(getFocusedTab(res.state))
  }
  const chooseFromList = (e: Entry, how?: PickHow) => {
    const pickReq = !how ? takePickInTabRequest() : { inTab: false, groupId: undefined }
    const alreadyOpen = pickReq.inTab && flattenWorkspaceTabs(workspaceRef.current).some((x) => x.key === e.key)
    if (!how && pickReq.inTab) how = 'tab' // (picked in the switcher ⌘T or group "+" opened)
    if (how) choose(e, how, pickReq.groupId)
    else choose(e, undefined, pickReq.groupId)
    if (alreadyOpen) {
      const name = sidebarRows.find((r) => r.key === e.key)?.title || e.row?.a.agent || e.s.host_name
      toast(t('agentTabs.alreadyOpen', { name }))
    }
  }
  // An alert tapped while a dialog was up here: held, said over the page, gone to when asked.
  const [held, setHeld] = useState(() => !!heldOpen())
  useEffect(() => onHeldOpen(() => setHeld(!!heldOpen())), [])
  // Capture focus snapshot when NewAgentDialog opens so started() can detect
  // if the user navigated to another conversation or back to the phone list
  // while the launch/resume/fork request was in flight.
  const newAgentOriginRef = useRef<{ focusedKey: string | null; onPhoneList: boolean }>({ focusedKey: null, onPhoneList: false })
  const captureNewAgentOriginRef = useRef<() => void>(() => {})
  captureNewAgentOriginRef.current = () => {
    newAgentOriginRef.current = {
      focusedKey: stack ? (pickKey.current?.key ?? pick?.key ?? cur?.key ?? null) : (getFocusedTab(workspaceRef.current)?.key ?? cur?.key ?? null),
      onPhoneList: stack && screenRef.current === 'list',
    }
  }
  const prevNewAgentOpenRef = useRef(false)
  const isNewAgentOpenNow = !!newAgent
  if (isNewAgentOpenNow && !prevNewAgentOpenRef.current) {
    captureNewAgentOriginRef.current()
  }
  prevNewAgentOpenRef.current = isNewAgentOpenNow
  // Switch to a newly started agent only if the user has not navigated away
  // during the request; otherwise show a non-intrusive toast with "Switch to it".
  // Always keep arriving state (keyed per request) until the real pane appears so
  // first-message drafts migrate reliably even across concurrent starts or closed tabs.
  const startedRef = useRef<(s: SessionInfo, pane: string, first: string, parent?: NewSubagentParent, meta?: NewAgentStartMeta) => void>(() => {})
  startedRef.current = (s: SessionInfo, pane: string, first: string, parent?: NewSubagentParent, meta?: NewAgentStartMeta) => {
    setNewAgent(false)
    const key = s.persistence === 'tmux' && !pane ? tmuxKey(s) : agentKey(s, pane) // (a tmux session of its own: its row; in_session carries pane)
    if (first) keepDraft('agents ' + key, first)
    const focusedKeyNow = stack ? (pickKey.current?.key ?? pick?.key ?? cur?.key ?? null) : (getFocusedTab(workspaceRef.current)?.key ?? cur?.key ?? null)
    const onPhoneListNow = stack && screenRef.current === 'list'
    const originFocusedKey = meta?.originFocusedKey !== undefined ? meta.originFocusedKey : newAgentOriginRef.current.focusedKey
    const originOnPhoneList = meta?.originOnPhoneList !== undefined ? meta.originOnPhoneList : newAgentOriginRef.current.onPhoneList
    const openInSplit = workbenchActiveRef.current && canSplit && !!parent && !!cur && cur.s.id === parent.sessionId && cur.pane === parent.pane
    const parentKey = openInSplit ? cur?.key : undefined
    const autoFocusAtStart =
      workbenchActiveRef.current &&
      shouldAutoFocusArriving({
        arrivingKey: key,
        openInSplit,
        parentKey,
        focusedKey: focusedKeyNow,
        onPhoneList: onPhoneListNow,
        originFocusedKey,
        originOnPhoneList,
        forStarted: true,
      })
    const reqId = `${key}#${++arrivingSeq.current}`
    const startedAt = Date.now()
    if (meta?.autoSendFirst && first.trim()) {
      setPendingAutoSend(key, {
        reqId,
        text: first,
        createdAt: startedAt,
        attempts: 0,
        inFlight: false,
      })
    }
    const nextArriving: ArrivingAgentState<SessionInfo> = {
      reqId,
      s,
      pane,
      key,
      startedAt,
      until: startedAt + 30000,
      openInSplit: autoFocusAtStart ? openInSplit : false,
      hasInitialPrompt: Boolean(meta?.initialPromptSent),
      parentKey: autoFocusAtStart ? parentKey : undefined,
      kind: meta?.kind,
      label: meta?.label,
      dir: meta?.dir,
      notified: !autoFocusAtStart,
    }
    setArriving((prev) => {
      const next = new Map(prev)
      next.set(reqId, nextArriving)
      return next
    })
    const existing = entries.find((x) => x.key === key)
    if (!autoFocusAtStart) {
      const startedName =
        meta?.label ||
        existing?.row?.ws ||
        (existing?.row ? paneName(existing.row.a, existing.s.meta?.t === 'tmux' ? existing.s.meta.host_short : undefined) : '') ||
        existing?.row?.a.agent ||
        meta?.kind ||
        s.host_name
      toast(t('newAgent.arrivedToast', { name: startedName }), false, {
        label: t('newAgent.arrivedGo'),
        run: () => {
          const live = findArrivingEntry(entriesRef.current, nextArriving) ?? entriesRef.current.find((x) => x.key === key)
          choose(live ?? { key, s, pane: pane || undefined }, 'tab')
          if (!stack && surfaceRef.current === 'inbox') {
            navigate(primaryNavHref('agents', getPrefs().defaultHome))
          }
        },
      })
    } else if (!openInSplit) {
      choose(existing ?? { key, s, pane: pane || undefined }, 'tab')
    }
    // Poll immediately and continue polling every 1s in the arriving effect until found.
    readSessionsNow()
  }
  const started = (s: SessionInfo, pane: string, first: string, parent?: NewSubagentParent, meta?: NewAgentStartMeta) =>
    startedRef.current(s, pane, first, parent, meta)
  const [revivingKeys, setRevivingKeys] = useState<Set<string>>(() => new Set())
  const revivingKeysRef = useRef<Set<string>>(new Set())
  const [restartingKeys, setRestartingKeys] = useState<Set<string>>(() => new Set())
  const restartingKeysRef = useRef<Set<string>>(new Set())
  const [restartingTarget, setRestartingTarget] = useState<{
    entry: Entry
    plan: Extract<LiveRestartPlan, { enabled: true }>
  } | null>(null)
  const [convertingKeys, setConvertingKeys] = useState<Set<string>>(() => new Set())
  const convertingKeysRef = useRef<Set<string>>(new Set())
  const [acpConvertPrompt, setAcpConvertPrompt] = useState<{
    entry: Entry
    targetMode: 'acp' | 'terminal'
    openTerminalAfter: boolean
    details: AgyConvertBusyDetails
    error: string
  } | null>(null)
  const [acpStatusMenu, setAcpStatusMenu] = useState<DOMRect | null>(null)
  const [acpCorraldSetup, setAcpCorraldSetup] = useState<AgyCorraldSetupRequest | null>(null)
  const openAcpCorraldSetup = (hostId: number, hostName: string, reason: string) => {
    if (!hostId || !agyCorraldSetupActionForReason(reason)) return
    setAcpCorraldSetup({ hostId, hostName: hostName || `#${hostId}`, reason })
  }
  const handleAcpCorraldSetupReady = async () => {
    setAcpCorraldSetup(null)
    try {
      const list = await api<Host[]>('GET', '/api/hosts')
      setEmptyHosts(list)
      noteCachedHosts(list)
    } catch {
      /* ignore host refresh error */
    }
    readSessionsNow()
  }
  const statusSessionBtnRef = useRef<HTMLDivElement>(null)
  const resolveAgyConvertFor = (
    e: Entry,
    opts?: { boundAgent?: string; boundSession?: string; bindTransport?: 'terminal' | 'acp' },
  ): AgyConvertEligibility => {
    const r = e.row
    const liveBind = liveAgentsRef.current.get(e.key)?.getLiveState()?.bind
    const keptBind = r?.a.exited || e.s.standalone_exited ? undefined : keptConvoState(e.s.id, e.pane)?.bind
    const hostList = emptyHosts.length > 0 ? emptyHosts : readCachedHosts()
    const hostObj = hostList.find((h) => h.id === e.s.host_id)
    return evaluateAgyModeConversion({
      persistence: e.s.persistence,
      bindTransport: opts?.bindTransport ?? liveBind?.transport ?? keptBind?.transport,
      agent: opts?.boundAgent ?? liveBind?.agent ?? keptBind?.agent ?? r?.a.agent,
      sessionId: opts?.boundSession ?? liveBind?.session ?? keptBind?.session ?? r?.a.session,
      hostAcpAvailable: hostObj?.agy_acp_available,
      hostAcpReason: hostObj?.agy_acp_reason,
      lost: r?.lost,
      reconnecting: r?.reconnecting || e.s.state === 'reconnecting',
      exited: r?.a.exited,
      standaloneExited: !!e.s.standalone_exited,
    })
  }
  const convertAgyMode = async (
    entry: Entry,
    opts: { targetMode: 'acp' | 'terminal'; openTerminalAfter?: boolean; confirmBusyToken?: string },
  ) => {
    if (convertingKeysRef.current.has(entry.key)) return
    convertingKeysRef.current.add(entry.key)
    setConvertingKeys((prev) => new Set(prev).add(entry.key))
    const liveBind = liveAgentsRef.current.get(entry.key)?.getLiveState()?.bind
    const keptBind = keptConvoState(entry.s.id, entry.pane)?.bind
    const expectedSid = liveBind?.session ?? keptBind?.session ?? entry.row?.a.session ?? ''
    const expectedInstance = liveBind?.worker_instance_id ?? keptBind?.worker_instance_id ?? entry.row?.a.instance_id ?? ''
    try {
      const res = await api<{
        ok: boolean
        session_id: string
        pane: string
        acp_sid: string
        transport: 'acp' | 'terminal'
      }>(
        'POST',
        `/api/sessions/${encodeURIComponent(entry.s.id)}/agents/convert-mode`,
        {
          pane: entry.pane ?? (entry.s.persistence === 'acp' ? 'acp' : ''),
          expected_sid: expectedSid,
          ...(expectedInstance ? { expected_instance: expectedInstance } : {}),
          target_mode: opts.targetMode,
          ...(opts.confirmBusyToken ? { confirm_busy_token: opts.confirmBusyToken } : {}),
        },
        { timeoutMs: 45000 },
      )
      setAcpConvertPrompt(null)
      const targetPane = res.pane || (res.transport === 'acp' ? 'acp' : '')
      const existingSess = (sessionsRef.current ?? []).find((x) => x.id === res.session_id)
      const targetSess: SessionInfo = existingSess ?? {
        id: res.session_id,
        host_id: entry.s.host_id,
        host_name: entry.s.host_name,
        state: 'running',
        created_at: Math.floor(Date.now() / 1000),
        viewers: 0,
        cols: entry.s.cols || 160,
        rows: entry.s.rows || 50,
        title: entry.s.title,
        persistence: res.transport === 'acp' ? 'acp' : 'herdr',
        mux_session: res.transport === 'acp' ? 'acp' : '',
        observed: res.transport === 'acp',
        ...(res.transport === 'acp' && res.acp_sid
          ? { source_label: `acp:${res.acp_sid.slice(0, 8)}`, inbox_server_key: `acp:${res.acp_sid}` }
          : {}),
      }
      const newKey = targetSess.persistence === 'tmux' && !targetPane ? tmuxKey(targetSess) : agentKey(targetSess, targetPane)
      // Preserve composer draft text & attachments across mode switch without auto-replaying queued/uncertain sends.
      migrateAgentDraftKeys(entry.key, newKey, targetPane)
      setPendingAutoSend(entry.key, null)
      const migrated = migrateWorkspaceTabInPlace(workspaceRef.current, entry.key, {
        key: newKey,
        s: res.session_id,
        pane: targetPane,
      })
      if (migrated.changed) putWorkspace(migrated.state)
      if (shownKey.current === entry.key) shownKey.current = newKey
      if (pickKey.current?.key === entry.key) {
        pickKey.current = { key: newKey, s: res.session_id, pane: targetPane }
      }
      const nextPick = {
        key: newKey,
        s: res.session_id,
        pane: targetPane || undefined,
        explicit: true,
      }
      setPick(nextPick)
      if (workbenchActiveRef.current) {
        runInternalNav(() =>
          navigate(buildAgentAddress({ s: res.session_id, pane: targetPane || undefined, session: targetSess }), true, history.state),
        )
      }
      readSessionsNow()
      toast(t(res.transport === 'acp' ? 'convo.acp.convertedToAcp' : 'convo.acp.convertedToTerminal'))
      if (opts.openTerminalAfter && res.transport === 'terminal') {
        const returnTo = buildAgentAddress({ s: res.session_id, pane: targetPane || undefined, session: targetSess })
        if (res.session_id.startsWith('obs_') || isObservedSession(targetSess)) {
          try {
            const attached = await api<SessionInfo>('POST', `/api/sessions/${encodeURIComponent(res.session_id)}/attach`, estimateSize())
            readSessionsNow()
            navigate(
              buildTerminalUrlFromChat(attached.id, {
                pane: targetPane || undefined,
                isHerdr: attached.persistence === 'herdr',
                isTmux: attached.persistence === 'tmux',
                returnTo: buildAgentAddress({ s: attached.id, pane: targetPane || undefined, session: attached }),
              }),
            )
          } catch (attachErr) {
            toast(errorText(attachErr), true)
          }
        } else {
          navigate(
            buildTerminalUrlFromChat(res.session_id, {
              pane: targetPane || undefined,
              isHerdr: targetSess.persistence === 'herdr',
              isTmux: targetSess.persistence === 'tmux',
              returnTo,
            }),
          )
        }
      }
    } catch (e) {
      if (e instanceof ApiError && e.status === 409 && e.code === 'agent_busy_confirm') {
        const token = typeof e.extra.confirm_busy_token === 'string' ? e.extra.confirm_busy_token : ''
        if (token) {
          setAcpConvertPrompt({
            entry,
            targetMode: opts.targetMode,
            openTerminalAfter: Boolean(opts.openTerminalAfter),
            details: {
              targetMode: opts.targetMode,
              confirmBusyToken: token,
              turnActive: Boolean(e.extra.turn_active),
              pendingPermissions: typeof e.extra.pending_permissions === 'number' ? e.extra.pending_permissions : undefined,
              activeSubagents: typeof e.extra.active_subagents === 'number' ? e.extra.active_subagents : undefined,
              bgCmds: typeof e.extra.bg_cmds === 'number' ? e.extra.bg_cmds : undefined,
            },
            error: '',
          })
          return
        }
      }
      const partialResumeSid =
        e instanceof ApiError && typeof e.extra.acp_closed_resume_sid === 'string'
          ? e.extra.acp_closed_resume_sid.trim()
          : ''
      const rollbackFailed = e instanceof ApiError && Boolean(e.extra.rollback_failed)
      const msg = partialResumeSid
        ? t('convo.acp.convertPartialResume', { sid: partialResumeSid })
        : rollbackFailed
          ? t('convo.acp.convertRollbackFailed', { why: errorText(e) })
          : errorText(e)
      if (partialResumeSid || rollbackFailed) {
        readSessionsNow()
      }
      if (opts.confirmBusyToken) {
        setAcpConvertPrompt((prev) => (prev ? { ...prev, error: msg } : prev))
      } else {
        toast(msg, true)
      }
    } finally {
      convertingKeysRef.current.delete(entry.key)
      setConvertingKeys((prev) => {
        if (!prev.has(entry.key)) return prev
        const next = new Set(prev)
        next.delete(entry.key)
        return next
      })
    }
  }
  const resolveRestartPlanFor = (
    e: Entry,
    opts?: { boundAgent?: string; boundSession?: string },
  ): LiveRestartPlan => {
    const r = e.row
    const liveBind = liveAgentsRef.current.get(e.key)?.getLiveState()?.bind
    const keptBind = r?.a.exited || e.s.standalone_exited ? undefined : keptConvoState(e.s.id, e.pane)?.bind
    const boundAgent = opts?.boundAgent ?? liveBind?.agent ?? keptBind?.agent
    const boundSession = opts?.boundSession ?? liveBind?.session ?? keptBind?.session
    return resolveLiveRestartPlan({
      persistence: e.s.persistence,
      pane: e.pane ?? r?.a.pane_id,
      lost: r?.lost,
      reconnecting: r?.reconnecting || e.s.state === 'reconnecting',
      exited: r?.a.exited,
      standaloneExited: !!e.s.standalone_exited,
      rawAgent: r?.a.agent,
      boundAgent,
      rowSession: r?.a.session,
      boundSession,
      noSessionSentinel: NO_SESSION,
    })
  }
  const requestRestartEntry = (e: Entry, opts?: { boundAgent?: string; boundSession?: string }) => {
    if (restartingKeysRef.current.has(e.key)) return
    const plan = resolveRestartPlanFor(e, opts)
    if (!plan.visible || !plan.enabled) return
    setRestartingTarget({ entry: e, plan })
  }
  const requestRestartEntryRef = useRef(requestRestartEntry)
  requestRestartEntryRef.current = requestRestartEntry
  const executeRestartEntry = async (
    entry: Entry,
    plan: Extract<LiveRestartPlan, { enabled: true }>,
  ) => {
    if (restartingKeysRef.current.has(entry.key)) return
    restartingKeysRef.current.add(entry.key)
    setRestartingKeys((prev) => new Set(prev).add(entry.key))
    try {
      await api(
        'POST',
        `/api/sessions/${encodeURIComponent(entry.s.id)}/agents/restart`,
        { pane: plan.pane, kind: plan.kind, session: plan.session },
        { timeoutMs: 25000 },
      )
      toast(t('agent.restarted'))
      readSessionsNow()
      liveAgentsRef.current.get(entry.key)?.refresh?.()
    } catch (err) {
      const msg = errorText(err)
      toast(msg || t('agent.restartFailed'), true)
    } finally {
      restartingKeysRef.current.delete(entry.key)
      setRestartingKeys((prev) => {
        if (!prev.has(entry.key)) return prev
        const next = new Set(prev)
        next.delete(entry.key)
        return next
      })
    }
  }
  const buildRestartMenuItem = (
    e: Entry,
    opts?: { boundAgent?: string; boundSession?: string; separator?: boolean },
  ): MenuItem | null => {
    const plan = resolveRestartPlanFor(e, opts)
    if (!plan.visible) return null
    const isRestarting = restartingKeys.has(e.key)
    if (!plan.enabled) {
      return {
        label: t('agent.restartItem'),
        icon: <RotateCw size={16} />,
        disabled: true,
        hint: t(plan.disabledReasonKey),
        separator: opts?.separator,
      }
    }
    return {
      label: t(isRestarting ? 'agent.restarting' : 'agent.restartItem'),
      icon: <RotateCw size={16} />,
      disabled: isRestarting,
      separator: opts?.separator,
      onSelect: () => requestRestartEntry(e, opts),
    }
  }
  const reviveEntry = async (
    e: Entry,
    opts?: { boundAgent?: string; boundSession?: string; targetGroupId?: string },
  ) => {
    if (revivingKeysRef.current.has(e.key)) return
    const plan = resolveExitedRevivePlan({
      exited: !!e.row?.a.exited,
      standaloneExited: !!e.s.standalone_exited,
      rawAgent: e.row?.a.agent,
      boundAgent: opts?.boundAgent,
      rowSession: e.row?.a.session,
      boundSession: opts?.boundSession,
      cwd: e.row?.a.cwd,
      wsLabel: e.row?.ws,
      paneLabel: e.row?.a.label,
      tabLabel: e.row?.a.tab_label,
      noSessionSentinel: NO_SESSION,
    })
    if (!plan) return
    const liveSess = pickLiveMuxSessionForRevive(e.s, sessions ?? [])
    if (!plan.canDirectLaunch || !liveSess) {
      setNewAgent({
        hostId: e.s.host_id,
        hostName: e.s.host_name,
        sessionId: !e.s.standalone_exited ? e.s.id : undefined,
        dir: plan.dir || undefined,
        kind: plan.kind,
        initialTab: plan.resumeId ? 'resume' : 'new',
        initialResumeQuery: plan.resumeId || undefined,
      })
      return
    }
    const startAuthGen = authGen()
    const originFocusedKey = stack
      ? (pickKey.current?.key ?? pick?.key ?? cur?.key ?? null)
      : (getFocusedTab(workspaceRef.current)?.key ?? cur?.key ?? null)
    const originOnPhoneList = stack && screenRef.current === 'list'
    revivingKeysRef.current.add(e.key)
    setRevivingKeys((prev) => new Set(prev).add(e.key))
    try {
      const makeKey = () => randomUUID()
      const baseBody = {
        kind: plan.kind,
        dir: plan.dir,
        ...(plan.label ? { label: plan.label } : {}),
        resume: plan.resumeId,
      }
      type ReviveResp = {
        workspace?: string
        pane?: string
        tmux?: string
        tmux_session_id?: string
        tmux_socket?: string
        in_session?: boolean
        exited?: boolean
        exit_abnormal?: boolean
        exit_code?: number
      }
      const launchOnce = (confirmDuplicate: boolean) =>
        api<ReviveResp>(
          'POST',
          `/api/sessions/${encodeURIComponent(liveSess.id)}/agents`,
          { ...baseBody, ...(confirmDuplicate ? { confirm_duplicate: true } : {}), key: makeKey() },
          { timeoutMs: 90000 },
        )
      let res: ReviveResp
      try {
        res = await launchOnce(false)
      } catch (err) {
        if (err instanceof ApiError && err.code === 'recent_uncertain') {
          res = await launchOnce(true)
        } else {
          throw err
        }
      }
      if (authGen() !== startAuthGen) return
      if (res.exited) {
        if (res.exit_abnormal && typeof res.exit_code === 'number') {
          toast(t('newAgent.exitedAbnormal', { code: res.exit_code }), true)
        } else {
          toast(t('newAgent.exitedFast'), true)
        }
        readSessionsNow()
        refreshExitedAgents()
        return
      }
      let targetSess = liveSess
      let targetPane = res.pane || ''
      if (res.tmux && !res.in_session) {
        targetSess = await api<SessionInfo>('POST', '/api/sessions', {
          host_id: liveSess.host_id,
          cols: 160,
          rows: 50,
          open: {
            kind: 'tmux',
            name: res.tmux,
            ...(res.tmux_session_id ? { session_id: res.tmux_session_id } : {}),
            ...(res.tmux_socket !== undefined ? { tmux_socket: res.tmux_socket } : {}),
          },
        })
        if (authGen() !== startAuthGen) return
        targetPane = ''
      }
      const newKey = targetSess.persistence === 'tmux' && !targetPane ? tmuxKey(targetSess) : agentKey(targetSess, targetPane)
      started(targetSess, targetPane, '', undefined, {
        kind: plan.kind,
        dir: plan.dir,
        label: plan.label || undefined,
        originFocusedKey,
        originOnPhoneList,
      })
      if (e.key !== newKey) {
        const closed = closeAgentInWorkspace(workspaceRef.current, e.key)
        if (closed.changed) putWorkspace(closed.state)
        setGone((g) => new Set(g).add(e.key))
        const instId = e.row?.a.instance_id
        if (instId) {
          void api<{ dismissed?: boolean }>('POST', '/api/exited-agents/dismiss', {
            instance_id: instId,
            host_id: e.s.host_id,
            session: e.row?.a.session || '',
          })
            .catch(() => {})
            .finally(() => {
              refreshExitedAgents()
              readSessionsNow()
            })
        }
      }
      toast(t('agents.revived'))
    } catch (err) {
      if (authGen() === startAuthGen) toast(errorText(err), true)
    } finally {
      revivingKeysRef.current.delete(e.key)
      setRevivingKeys((prev) => {
        if (!prev.has(e.key)) return prev
        const next = new Set(prev)
        next.delete(e.key)
        return next
      })
    }
  }
  const dismissExitedEntry = async (e: Entry) => {
    const instId = e.row?.a.instance_id
    if (!instId) return
    try {
      const res = await api<{ dismissed?: boolean }>('POST', '/api/exited-agents/dismiss', {
        instance_id: instId,
        host_id: e.s.host_id,
        session: e.row?.a.session || '',
      })
      if (!res?.dismissed) {
        refreshExitedAgents()
        readSessionsNow()
        return
      }
      handleAgentClosed(e.key)
      refreshExitedAgents()
      toast(t('agents.exitedDismissed'))
    } catch (err) {
      toast(errorText(err), true)
    }
  }
  useEffect(() => {
    if (arriving.size === 0) return
    const matched: { reqId: string; item: ArrivingAgentState<SessionInfo>; entry: Entry }[] = []
    for (const [reqId, item] of arriving) {
      const e = findArrivingEntry(entries, item)
      if (e) matched.push({ reqId, item, entry: e })
    }
    if (matched.length > 0) {
      // P1-R2-06: Defer hidden workbench tab/draft migration & focus changes
      // while on /inbox; effect re-runs as soon as workbenchActive becomes true.
      if (!workbenchActiveRef.current) return
      const focusedKey = stack ? (pickKey.current?.key ?? pick?.key ?? cur?.key ?? null) : (getFocusedTab(workspaceRef.current)?.key ?? cur?.key ?? null)
      const onPhoneList = stack && screenRef.current === 'list'
      const matchedIds = new Set(matched.map((m) => m.reqId))
      setArriving((prev) => {
        const next = new Map(prev)
        for (const id of matchedIds) next.delete(id)
        return next
      })
      for (const { item, entry: e } of matched) {
        const intermediateKey = e.s.persistence === 'tmux' ? (item.pane ? agentKey(e.s, item.pane) : tmuxKey(e.s)) : item.key
        const upgradePane = e.pane ?? (item.pane || undefined)
        const sourceKeys: string[] = []
        if (item.key !== e.key) sourceKeys.push(item.key)
        if (intermediateKey !== item.key && intermediateKey !== e.key) sourceKeys.push(intermediateKey)
        if (sourceKeys.length > 0) {
          let nextWs = workspaceRef.current
          let wsChanged = false
          for (const srcKey of sourceKeys) {
            migrateAgentDraftKeys(srcKey, e.key, upgradePane)
            migratePendingAutoSendKey(srcKey, e.key)
            const mig = migrateWorkspaceKey(nextWs, srcKey, e.key)
            if (mig.changed) {
              nextWs = mig.state
              wsChanged = true
            }
          }
          if (wsChanged) {
            const synced = mapWorkspaceTabs(nextWs, (tab) =>
              tab.key === e.key && (tab.s !== e.s.id || (tab.pane ?? '') !== (e.pane ?? ''))
                ? { ...tab, s: e.s.id, pane: e.pane }
                : tab,
            )
            putWorkspace(synced.changed ? synced.state : nextWs)
          }
        }
        const effectiveFocusedKey =
          !item.openInSplit && (focusedKey === e.key || focusedKey === intermediateKey) ? item.key : focusedKey
        const autoFocus =
          workbenchActiveRef.current &&
          !item.tabClosed &&
          shouldAutoFocusArriving({
            arrivingKey: item.key,
            openInSplit: item.openInSplit,
            parentKey: item.parentKey,
            focusedKey: effectiveFocusedKey,
            onPhoneList,
          })
        const asSplit = workbenchActiveRef.current && item.openInSplit && canSplit && cur && cur.key !== e.key
        const arrivedName =
          item.label ||
          e.row?.ws ||
          (e.row ? paneName(e.row.a, e.s.meta?.t === 'tmux' ? e.s.meta.host_short : undefined) : '') ||
          e.row?.a.agent ||
          item.kind ||
          e.s.host_name
        if (!autoFocus) {
          if (!item.notified && !item.tabClosed) {
            toast(t('newAgent.arrivedToast', { name: arrivedName }), false, {
              label: t('newAgent.arrivedGo'),
              run: () => {
                choose(e, 'tab')
                if (!stack && surfaceRef.current === 'inbox') {
                  navigate(primaryNavHref('agents', getPrefs().defaultHome))
                }
              },
            })
          }
          continue
        }
        if (asSplit) {
          const reconciledNow = reconcileWorkerLifecycleStatus(
            liveStatusesRef.current[e.key]?.agentStatus,
            e.row?.status,
            true,
          )
          const shouldArm = Boolean(item.hasInitialPrompt) || isActiveWorkerStatus(reconciledNow)
          openSplit(e, undefined, { armedOnOpenWhileRunning: shouldArm, parentKey: item.parentKey })
        } else if (cur?.key !== e.key || (focusedKey !== e.key && e.key !== item.key)) {
          choose(e, 'tab')
        }
      }
      return
    }
    // (Not there in time: said so, with a way to look again or to its terminal — not dropped without a word.)
    const hasPending = [...arriving.values()].some((item) => !item.late)
    if (!hasPending) return
    const tm = setTimeout(() => {
      readSessionsNow()
      const now = Date.now()
      setArriving((prev) => {
        if (prev.size === 0) return prev
        const next = new Map(prev)
        for (const [reqId, item] of prev) {
          if (item.late) continue
          if (now > item.until) {
            if (item.tabClosed) next.delete(reqId)
            else next.set(reqId, { ...item, late: true })
          }
        }
        return next
      })
    }, 1000)
    return () => clearTimeout(tm)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [arriving, entries, workbenchActive])
  // Back to the list: back the ladder where it came from it, else in place.
  const toList = () => {
    guardDictationUnmount(() => {
      if (fromList()) return history.back()
      setScreen('list')
      runInternalNav(() => navigate('/agents', true))
    })
  }
  // Shown without being picked (none was, its session ended, an address
  // named one gone): it is the pick from now on, so the list's order
  // changing does not move the view. One shown is remembered, however picked.
  // (One an address named — an alert's, a link, back — not there: said so,
  // not another shown as if it were it.)
  useEffect(() => {
    if (!workbenchActive || !cur || (stack && screen === 'list') || holding) return // (behind a terminal tab or inbox surface: its address is not ours)
    const focusedNow = getFocusedTab(workspaceRef.current)
    if ((focusedNow && isDraftTabKey(focusedNow.key) && !pick?.explicit && !named.current) || hasPendingNewAgentAsk()) return
    const curInst = entryInst(cur, exitedAgentsOn)
    if (!(pick && pick.s === cur.s.id && (pick.pane ?? '') === (cur.pane ?? '') && (pick.inst ?? '') === (curInst ?? ''))) {
      if (named.current && pick && !picked) toast(t('agents.namedGone')) // (found under another connection of it: no)
      named.current = false
      return choose(cur)
    }
    named.current = false
    const kept: Pick = {
      s: cur.s.id,
      pane: cur.pane,
      key: cur.key,
      ...(curInst ? { inst: curInst } : {}),
      ...sessionStablePickFields(cur.s),
    }
    if (pick.explicit) {
      setPick(kept)
      runInternalNav(() => navigate(chatAddress(cur, exitedAgentsOn), true, history.state))
    }
    try {
      local.set(LAST, JSON.stringify(kept))
      pickKey.current = kept
    } catch {
      /* not kept */
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [cur?.key, cur?.s.id, pick?.s, pick?.pane, pick?.inst, pick?.explicit, screen, workbenchActive, holding])
  // Summary notification jump (/agents?group=needs) & /inbox deep-link matrix:
  // concrete session (s/pane/inst/host+mux) > alert_tag > group=needs > /inbox > default.
  const applyInboxDeepLink = useCallback(
    (pathname: string, search: string): boolean => {
      const dec = resolveInboxDeepLink({
        pathname,
        search,
        isPhone: stack,
        defaultHome: getPrefs().defaultHome,
      })
      if (dec.action === 'desktop_inbox') {
        runInternalNav(() => navigate('/inbox', dec.replace))
        return true
      }
      if (dec.action === 'mobile_inbox_segment') {
        setMobileView('inbox')
        setMobileInboxDetail(false)
        setScreen('list')
        if (dec.replacePath) {
          runInternalNav(() => navigate(dec.replacePath!, true))
        }
        return true
      }
      return false
    },
    [stack, setMobileView],
  )
  // Cold-start handling for /agents?group=needs or /inbox on phone.
  useEffect(() => {
    applyInboxDeepLink(location.pathname, location.search)
  }, [applyInboxDeepLink])
  const [pendingAlertClick, setPendingAlertClick] = useState<CorraldAlertRequest | null>(readPendingAlertClick)
  const [alertWaitTick, setAlertWaitTick] = useState(0)
  const alertWaitStartedRef = useRef<{ req: CorraldAlertRequest; at: number } | null>(null)

  // The address says which (and, on a phone, which screen): back and
  // forward, a link within the app, a notification tapped.
  useEffect(() => {
    const follow = () => {
      if (internalNav.current) return
      if (applyInboxDeepLink(location.pathname, location.search)) return
      if (!isAgentsWorkbenchPath(location.pathname, getPrefs().defaultHome)) return
      const q = new URLSearchParams(location.search)
      const hasTarget = hasUrlAgentTarget(q)
      if (!hasTarget && q.get('alert_tag')?.trim()) return
      const focusedNow = getFocusedTab(workspaceRef.current)
      if (!hasTarget && ((focusedNow && isDraftTabKey(focusedNow.key)) || hasPendingNewAgentAsk())) return
      named.current = hasTarget
      const p = readPick(frontPick(), exitedAgentsOn)
      setPick((was) =>
        was &&
        p &&
        was.s === p.s &&
        (was.pane ?? '') === (p.pane ?? '') &&
        (was.inst ?? '') === (p.inst ?? '') &&
        (was.key ?? '') === (p.key ?? '') &&
        (was.host ?? 0) === (p.host ?? 0) &&
        (was.mux ?? '') === (p.mux ?? '') &&
        (was.muxSession ?? '') === (p.muxSession ?? '') &&
        (was.tmuxSock ?? '') === (p.tmuxSock ?? '') &&
        (was.tmuxPid ?? '') === (p.tmuxPid ?? '') &&
        (was.tmuxSid ?? '') === (p.tmuxSid ?? '') &&
        !!was.explicit === !!p.explicit
          ? was
          : p,
      )
      setGaveUp(false)
      if (stack) setScreen(hasTarget ? 'chat' : 'list')
    }
    const a = onNavigate(follow)
    // A notification tapped on a phone's list: the address it wrote in place
    // of the list's goes down the ladder instead (back comes to the list).
    const b = onOpenRequest(() => {
      if (applyInboxDeepLink(location.pathname, location.search)) return
      const q = new URLSearchParams(location.search)
      if (stack && screenRef.current === 'list' && isAgentsWorkbenchPath(location.pathname, getPrefs().defaultHome) && hasUrlAgentTarget(q)) {
        const at = location.pathname + location.search
        history.replaceState(history.state, '', primaryNavHref('agents', getPrefs().defaultHome))
        return navigate(at, false, FROM_LIST)
      }
      follow()
    })
    return () => {
      a()
      b()
    }
  }, [stack, applyInboxDeepLink])
  // Track pending corrald notification clicks (?alert_tag=...) outside `follow`
  // so URL navigation/open requests keep pendingAlertClick in sync.
  useEffect(() => {
    const syncAlertClick = () => {
      if (internalNav.current) return
      if (!isAgentsWorkbenchPath(location.pathname, getPrefs().defaultHome)) return
      const q = new URLSearchParams(location.search)
      const hasTarget = hasUrlAgentTarget(q)
      const alertTag = q.get('alert_tag')?.trim() ?? ''
      if (!hasTarget && alertTag) {
        setPendingAlertClick({
          tag: alertTag,
          title: q.get('alert_title')?.trim() ?? '',
          host: q.get('alert_host')?.trim() ?? '',
        })
        return
      }
      if (hasTarget) setPendingAlertClick(null)
    }
    const offNav = onNavigate(syncAlertClick)
    const offOpen = onOpenRequest(syncAlertClick)
    return () => {
      offNav()
      offOpen()
    }
  }, [])
  // Offer push notifications when an agent first needs user attention on the
  // agents page (including tmux users and iOS Home Screen instructions).
  const hasNeedsAgent = entries.some((e) => e.row?.status === 'blocked')
  useEffect(() => {
    if (!active || !hasNeedsAgent) return
    void offerAlerts(
      (ask) =>
        toast(
          t('push.offer'),
          false,
          {
            label: t('push.offerAction'),
            run: () =>
              void ask()
                .then((st) => toast(st === 'on' ? t('push.offerOn') : st === 'denied' ? t('push.denied') : t('push.offerLater'), st === 'denied'))
                .catch(() => toast(t('push.failed'), true)),
          },
          { background: true },
        ),
      () => toast(t('push.needsHomeScreen'), false, undefined, { background: true }),
    )
  }, [active, hasNeedsAgent, toast])
  // Surface quick-approval failure reason passed back from the service worker (?answer_err=... or answer_err message).
  useEffect(() => {
    const check = () => {
      const errKey = consumeAlertAnswerError()
      if (errKey) toast(t(errKey), true)
    }
    check()
    const offErr = onAlertAnswerError((errKey) => toast(t(errKey), true))
    const offOpen = onOpenRequest(check)
    const offNav = onNavigate(check)
    return () => {
      offErr()
      offOpen()
      offNav()
    }
  }, [toast])
  // What was sent to each agent and is not in its log yet, and whether a
  // message to it is on its way: kept here, so going to another agent and
  // back loses neither (a second send of the same could follow).
  // So are its draft as shown, and the log's turns that confirmed one.
  const [sentBy, setSentBy] = useState<Record<string, Sent[]>>(restoreSent)
  useEffect(() => keepSent(sentBy), [sentBy])
  const [sendingBy, setSendingBy] = useState<Record<string, boolean>>({})
  const usedBy = useRef(new Map<string, Map<string, Set<number>>>())
  const queuedCarryBy = useRef(new Map<string, Map<string, QueuedConsumedCarry[]>>())
  const ambiguousImageSubsBy = useRef(new Map<string, Map<string, Map<number, number>>>())
  // (Of agents gone: forgotten. A draft stays in drafts.ts's keeping. What
  // was sent and not seen yet is not: an agent out of the list may be back
  // (a gateway restarted), and only its own process is shown what was sent
  // to it; it goes a day on.)
  useEffect(() => {
    if (!sessions) return
    // (Kept while a herdr summary is missing or lost: its agents may only be out of the list for now.)
    if (sessions.some((x) => x.persistence === 'herdr' && (x.meta?.t !== 'herdr' || x.meta.lost))) return
    const keys = new Set(entries.map((e) => e.key))
    const live = (k: string) => keys.has(k)
    const prune = <T,>(all: Record<string, T>) => (Object.keys(all).every(live) ? all : Object.fromEntries(Object.entries(all).filter(([k]) => live(k))))
    setSentBy((all) => {
      const old = (p: Sent) => Date.now() - p.at >= SENT_KEPT_MS
      return Object.values(all).some((ps) => ps.some(old)) ? Object.fromEntries(Object.entries(all).map(([k, ps]) => [k, ps.filter((p) => !old(p))]).filter(([, ps]) => ps.length)) : all
    })
    setSendingBy(prune)
    for (const k of usedBy.current.keys()) if (!live(k)) usedBy.current.delete(k)
    for (const k of queuedCarryBy.current.keys()) if (!live(k)) queuedCarryBy.current.delete(k)
    for (const k of ambiguousImageSubsBy.current.keys()) if (!live(k)) ambiguousImageSubsBy.current.delete(k)
  }, [sessions, entries])

  // The ones likely to be gone to next (waiting for an answer, done and not
  // seen: a few, in the list's order) read beforehand, one at a time, into
  // what is kept: opened, each shows at once. Once the one in front has had
  // its turn (a phone's list: none is in front). Each once a status: not
  // again while it stays so. Not a view of it: nothing is marked seen.
  const [liveStatuses, setLiveStatuses] = useState<Record<string, ActivePaneLiveStatus>>({})
  const liveStatusesRef = useRef(liveStatuses)
  liveStatusesRef.current = liveStatuses
  const prefetched = useRef(new Set<string>())
  const curKey = cur?.key
  const listing = stack && screen === 'list'
  const curKept = cur ? keptConvoState(cur.s.id, cur.pane) : undefined
  const curLive = cur ? liveStatuses[cur.key] : undefined
  const focusedWorking =
    !listing &&
    !!cur &&
    (cur.row?.status === 'working' ||
      curLive?.agentStatus === 'busy' ||
      curKept?.agentStatus === 'busy' ||
      !!sendingBy[cur.key])
  const mark = (e: Entry) => `${e.key} ${e.s.id} ${e.row?.status} ${e.row?.a.round ?? 0}`
  const want = selectPrefetchTargets({
    active,
    sessionsLoaded: sessions !== null,
    focusedWorking,
    entries,
    isEligible: (e) => {
      const r = e.row
      return !!r && !r.lost && !r.a.exited && !e.s.standalone_exited && (r.status === 'blocked' || r.status === 'done') && readsLog(r.a.agent) && (listing || e.key !== curKey)
    },
    markOf: mark,
    prefetched: prefetched.current,
    limit: PREFETCH_MOST,
  })
  const wantRef = useRef(want)
  wantRef.current = want
  // (By who they are: the list asked for again with the same ones goes on as it was.)
  const wantKey = want.map(mark).join('\n')
  useEffect(() => {
    if (!wantKey) return
    const ctl = new AbortController()
    const timer = setTimeout(async () => {
      for (const e of wantRef.current) {
        if (ctl.signal.aborted || document.hidden) return
        try {
          await prefetchConversation(e.s.id, e.pane, ctl.signal)
          prefetched.current.add(mark(e)) // (read, or not to be: once)
        } catch {
          if (ctl.signal.aborted) return // (asked again, with the next list)
          prefetched.current.add(mark(e)) // (failed: not tried again and again)
        }
      }
    }, listing ? 300 : PREFETCH_AFTER_MS)
    return () => {
      clearTimeout(timer)
      ctl.abort()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [wantKey, listing])

  // The page's colours and size: the terminal's, and the visible part of
  // the window (the soft keyboard does not shrink the layout viewport on iOS).
  const rootRef = useRef<HTMLDivElement>(null)
  useEffect(() => holdTermMode(), [])
  // (Sent behind a terminal tab: a menu of its own, put over the page, goes.)
  useEffect(() => {
    if (!active) window.dispatchEvent(new Event(CLOSE_MENUS))
  }, [active])
  useEffect(() => {
    if (!active) return
    const tabStripBar = !stack && (wb || (!isTouch && window.matchMedia('(pointer: fine)').matches))
    if (stack && screen === 'list') {
      setChromeColor(null)
      refreshChromeColor()
    } else {
      setChromeColor(tabStripBar ? (scheme.dark ? '#15181d' : '#f6f7f9') : (scheme.theme.background ?? null))
    }
    document.documentElement.classList.toggle('term-dark', scheme.dark)
  }, [active, scheme, stack, screen, wb])
  useEffect(() => {
    const vv = window.visualViewport
    const apply = () => {
      const zoomed = vv ? (vv.scale ?? 1) > 1.01 : false
      const root = rootRef.current
      if (!root) return
      const keyboardUp = keyboardIsUp()
      root.style.height = `${Math.round(vv && !zoomed ? vv.height : window.innerHeight)}px`
      root.style.transform = keyboardUp && vv ? `translateY(${Math.round(vv.offsetTop)}px)` : ''
      if (window.scrollY !== 0) window.scrollTo(0, 0)
    }
    apply()
    vv?.addEventListener('resize', apply)
    vv?.addEventListener('scroll', apply)
    window.addEventListener('resize', apply)
    return () => {
      vv?.removeEventListener('resize', apply)
      vv?.removeEventListener('scroll', apply)
      window.removeEventListener('resize', apply)
    }
  }, [])

  // What each tab says: its agent's name, program and state as the list has them; one gone, as it was last.
  const summariesMissing = !!sessions?.some(summaryMissing)
  const sessionById = new Map((sessions ?? []).map((x) => [x.id, x]))
  const isTabReconnecting = (x: AgentTab) => sessionById.get(x.s)?.state === 'reconnecting' && !gone.has(x.key)
  // A tab's agent not in the list said ended only once it has been missing a
  // while (a gateway restarting lists none for a moment: review of 11-25).
  const missingSince = useRef(new Map<string, number>())
  const [missTick, setMissTick] = useState(0)
  const missingKeys = sessions && !summariesMissing ? tabs.filter((x) => !entries.some((e) => e.key === x.key) && !isTabReconnecting(x)).map((x) => x.key) : []
  const missingSig = missingKeys.join('\n')
  useEffect(() => {
    const m = missingSince.current
    const now = Date.now()
    for (const k of [...m.keys()]) if (!missingKeys.includes(k)) m.delete(k)
    for (const k of missingKeys) if (!m.has(k)) m.set(k, now)
    const due = Math.min(...[...m.values()].map((at) => at + MISSING_MS - now).filter((d) => d > 0))
    if (!Number.isFinite(due)) return
    const timer = setTimeout(() => setMissTick((n) => n + 1), due + 50)
    return () => clearTimeout(timer)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [missingSig, missTick]) // (each due in its turn: the next one set once the first has come)
  useEffect(() => {
    const sById = new Map((sessions ?? []).map((x) => [x.id, x]))
    const reconnectingClosed = new Set(
      closedTabs
        .filter((e) => {
          const s = sById.get(e.tab.s)
          return Boolean(s && (s.state === 'reconnecting' || summaryMissing(s)))
        })
        .map((e) => e.tab.key),
    )
    syncClosedMissingSince(
      closedTabs.map((e) => e.tab.key),
      new Set(entries.map((e) => e.key)),
      Boolean(sessions) && !summariesMissing,
      closedMissingSinceRef.current,
      Date.now(),
      reconnectingClosed,
    )
  }, [entries, sessions, summariesMissing, closedTabs])
  const longMissing = (k: string) => {
    const at = missingSince.current.get(k)
    return at !== undefined && Date.now() - at >= MISSING_MS
  }
  const [liveMarks, setLiveMarks] = useState<Record<string, LiveTabMark>>({})
  const onLiveStatus = useCallback((v: ({ key: string; clear: true } | ({ key: string; clear?: false } & ActivePaneLiveStatus)) | null) => {
    if (!v) return
    setLiveStatuses((was) => {
      if (v.clear) {
        if (!(v.key in was)) return was
        const next = { ...was }
        delete next[v.key]
        return next
      }
      const prev = was[v.key]
      if (
        prev &&
        prev.paneId === v.paneId &&
        prev.session === v.session &&
        prev.pid === v.pid &&
        prev.start === v.start &&
        prev.agent === v.agent &&
        prev.agentStatus === v.agentStatus &&
        prev.waitingFor === v.waitingFor &&
        prev.workingSince === v.workingSince &&
        prev.model === v.model
      ) {
        return was
      }
      return {
        ...was,
        [v.key]: {
          paneId: v.paneId,
          session: v.session,
          pid: v.pid,
          start: v.start,
          agent: v.agent,
          agentStatus: v.agentStatus,
          waitingFor: v.waitingFor,
          workingSince: v.workingSince,
          model: v.model,
        },
      }
    })
  }, [])
  const onLiveMark = useCallback((v: ({ key: string; clear: true } | ({ key: string; clear?: false } & LiveTabMark)) | null) => {
    if (!v) return
    setLiveMarks((was) => {
      if (v.clear) {
        if (!(v.key in was)) return was
        const next = { ...was }
        delete next[v.key]
        return next
      }
      const prev = was[v.key]
      if (
        prev &&
        prev.status === v.status &&
        prev.mark === v.mark &&
        prev.bgNote === v.bgNote &&
        prev.active === v.active &&
        prev.herdrGen === v.herdrGen &&
        prev.round === v.round &&
        prev.session === v.session &&
        prev.rawStatus === v.rawStatus
      ) {
        return was
      }
      return {
        ...was,
        [v.key]: {
          status: v.status,
          mark: v.mark,
          bgNote: v.bgNote,
          active: v.active,
          herdrGen: v.herdrGen,
          round: v.round,
          session: v.session,
          rawStatus: v.rawStatus,
        },
      }
    })
  }, [])
  const wsByKey = useMemo(() => {
    const map = new Map<string, string>()
    for (const en of entries) {
      if (en.row) map.set(en.key, en.row.wsId)
    }
    return map
  }, [entries])
  const sameWsParentOf = (en: Entry): boolean => {
    const row = en.row
    if (!row || row.lost || !row.a.parent_pane) return false
    const pk = agentKey(en.s, row.a.parent_pane)
    return wsByKey.get(pk) === row.wsId
  }
  const buildTabView = (x: AgentTab): TabView => {
    if (isDraftTabKey(x.key)) {
      const draftTitle = t('newAgent.draftTabTitle')
      return {
        tab: x,
        baseTitle: draftTitle,
        title: draftTitle,
        program: undefined,
        status: '',
        mark: '',
        ended: false,
        hasUnsavedDraft: hasUnsavedDraftContent(draftMapRef.current.get(x.key)?.snap),
        hasDirtyDot: hasSubstantialDraftInput(draftMapRef.current.get(x.key)?.snap),
        address: primaryNavHref('agents', getPrefs().defaultHome),
      }
    }
    const e = entries.find((en) => en.key === x.key)
    const r = e?.row
    const arrivingForTab = !e ? [...arriving.values()].find((a) => a.key === x.key) : undefined
    const isArrivingTab = !!arrivingForTab
    let title = x.title ?? ''
    let topic: string | undefined
    if (e && r) {
      const kept = e.row?.a.exited || e.s.standalone_exited ? undefined : keptConvoState(e.s.id, e.pane)
      const overlay = resolveHerdrKeptOverlay({
        herdr: {
          paneId: r.a.pane_id,
          session: r.a.session,
          lost: r.lost,
          gen: herdrRowGen(r),
        },
        kept,
      })
      const hostShort = e.s.meta?.t === 'tmux' ? e.s.meta.host_short : undefined
      const named =
        ((isCodex(r.a.agent) || isAgy(r.a.agent)) && r.a.thread_title) ||
        overlay.cachedTitle ||
        paneName(r.a, hostShort) ||
        readPersistedAgentTitle(r.a.session) ||
        ''
      topic = named || undefined
      title =
        e.s.persistence === 'tmux'
          ? tmuxRowTitle({
              sessionTitle: named,
              windowName: r.ws,
              autoRename: r.wsAutoRename,
              currentCmd: r.a.current_cmd,
              cwd: r.a.cwd,
              agent: r.a.agent,
            })
          : labelOf(
              e,
              named || fallbackAgentTitle(r.a.cwd, r.a.agent) || r.a.agent,
              hostCount(entries),
              !!named,
              sameWsParentOf(e),
            ).title
    } else if (e) {
      const kept = e.row?.a.exited || e.s.standalone_exited ? undefined : keptConvoState(e.s.id, e.pane)
      const keptFresh = !!kept?.bind && Date.now() - kept.at < TMUX_CMDS_FRESH
      title = (keptFresh && (kept.title || kept.bind?.title)) || x.title || `${e.s.host_name} · ${sessionWhich(e.s, sessions ?? [])}` // (a tmux agent out of front: no title in the list, so as last shown)
    }
    else if (arrivingForTab) title = arrivingForTab.label || dirName(arrivingForTab.dir) || (arrivingForTab.kind ? agentMark(arrivingForTab.kind)?.name ?? arrivingForTab.kind : '') || title
    const inFront = x.id === front
    const rawLive = e && liveMarks[x.key] ? liveMarks[x.key] : null
    const rowInfo = r
      ? {
          herdrGen: herdrRowGen(r),
          round: r.a.round,
          session: r.a.session,
          rawStatus: r.a.status,
          lost: r.lost,
          reconnecting: r.reconnecting,
        }
      : null
    const live = shouldUseLiveTabMark(rawLive, rowInfo) ? rawLive : null
    const status = live ? live.status : (r?.status ?? 'unknown')
    const tabDisplay: { mark: AgentStatusMark; bgNote?: string } = live
      ? { mark: live.mark, bgNote: live.bgNote }
      : r
        ? (() => {
            const keptTab = r.a.exited || e!.s.standalone_exited ? undefined : keptConvoState(e!.s.id, e!.pane)
            const overlay = resolveHerdrKeptOverlay({
              herdr: {
                paneId: r.a.pane_id,
                session: r.a.session,
                lost: r.lost || r.reconnecting,
                gen: herdrRowGen(r),
              },
              kept: keptTab,
            })
            const liveApp = applyActivePaneLiveStatus({
              herdr: {
                paneId: r.a.pane_id,
                session: r.a.session,
                lost: r.lost,
                reconnecting: r.reconnecting,
              },
              overlay,
              keptBind: keptTab?.bind,
              live: liveStatuses[x.key],
            })
            const raw = (['blocked', 'working', 'done', 'idle', 'unknown'] as const).includes(r.a.status as AgentStatus) ? (r.a.status as AgentStatus) : 'unknown'
            const rowUnavailable = r.lost || r.reconnecting
            const bgState = rowUnavailable
              ? { bg: undefined, bgChecking: false, bgN: undefined }
              : reconcileHerdrBgWithEndedNative({
                  bg: r.bg,
                  bgChecking: r.a.bg === 'checking',
                  bgN: r.a.bg_n,
                  herdrTasks: tasksOf(r),
                  convoRunning: overlay.convoRunning,
                  endedNativeAgents: overlay.endedNativeAgents,
                })
            const rec = reconcileAgentStatus({
              herdrStatus: r.bg === 'stale' && !bgState.bg ? raw : r.status,
              herdrRawStatus: raw,
              herdrSince: r.a.since,
              herdrLost: r.lost,
              herdrReconnecting: r.reconnecting,
              bg: bgState.bg,
              bgChecking: bgState.bgChecking,
              bgSince: r.a.bg_since,
              convoLive: liveApp.convoLive,
              convoAgent: liveApp.convoAgent,
              convoStatus: liveApp.convoStatus,
              convoWaitingFor: liveApp.convoWaitingFor,
              convoWorkingSince: liveApp.convoWorkingSince,
              convoExited: exitedAgentsOn ? overlay.exited : (overlay.exited && !overlay.exitAbnormal),
              convoExitedAt: exitedAgentsOn ? overlay.exitedAt : (overlay.exited && !overlay.exitAbnormal ? overlay.exitedAt : undefined),
              convoExitAbnormal: exitedAgentsOn ? overlay.exitAbnormal : undefined,
              herdrExited: exitedAgentsOn ? r.a.exited : undefined,
              herdrExitAbnormal: exitedAgentsOn ? r.a.exit_abnormal : undefined,
              tmux: e!.s.persistence === 'tmux',
            })
            const endedForRow = overlay.endedCmds
            const bgInfo = resolveAgentBgTasks({ herdrTasks: tasksOf(r), convoRunning: overlay.convoRunning, endedCmds: endedForRow, endedNativeAgents: overlay.endedNativeAgents, rawCmds: rawCmdsOf(r), lost: rowUnavailable })
            const mergedTasks = bgInfo.tasks
            const mergedCmds = liveRowCmds(mergedTasks, { rawCmds: cmdsOf(r), endedCmds: endedForRow, turnOver: rec.sideStatus === 'done' || rec.sideStatus === 'idle', blocked: rec.sideStatus === 'blocked', lost: rowUnavailable })
            const d = resolveAgentDisplayStatus({ status: rec.sideStatus, bg: rowUnavailable ? undefined : rec.bg, cmds: mergedCmds, tasks: mergedTasks, bgOverflow: bgInfo.overflowCount, failed: failedOf(r, rec.sideStatus), lost: r.lost, reconnecting: r.reconnecting })
            const bgNote =
              (d.primary === 'done' || d.primary === 'failed') && d.hasBg
                ? formatBgRunningNote(countBgWork({ bgN: bgState.bgN, cmds: mergedCmds, tasks: mergedTasks, bgOverflow: bgInfo.overflowCount }), t, 'agentTabs.status.bg')
                : undefined
            return { mark: d.mark, bgNote }
          })()
        : e
          ? (() => {
              const tbg = tmuxBgOf(e)
              const endedForRow = keptEndedCmds(e.s.id, e.pane)
              const mergedTasks = resolveAgentBgTasks({ herdrTasks: rowTasks(tbg.agents, tbg.cmds), endedCmds: endedForRow, rawCmds: tbg.cmds }).tasks
              const mergedCmds = liveRowCmds(mergedTasks, { rawCmds: tbg.cmds, endedCmds: endedForRow })
              return { mark: resolveAgentDisplayStatus({ status: 'unknown', cmds: mergedCmds, tasks: mergedTasks, reconnecting: e.s.state === 'reconnecting' }).mark }
            })()
          : { mark: '' }
    const tabReconnecting = !e && isTabReconnecting(x)
    const tabInst = instFromKey(x.key, exitedAgentsOn)
    const exitedInstGone = !!tabInst && isExitedAgentsSettled()
    const autoTitle = title || t('nav.agents')
    const branch = r?.a.worktree?.branch || (r?.a as { git_branch?: string } | undefined)?.git_branch || undefined
    return {
      tab: x,
      baseTitle: autoTitle,
      title: x.customTitle || autoTitle,
      topic,
      hostName: e?.s.host_name,
      cwd: r?.a.cwd,
      branch,
      program: r?.a.agent ?? (arrivingForTab ? arrivingForTab.kind : undefined) ?? x.program,
      status,
      mark: tabReconnecting ? resolveAgentDisplayStatus({ status: 'unknown', reconnecting: true }).mark : tabDisplay.mark,
      bgNote: tabDisplay.bgNote,
      ended: isArrivingTab || tabReconnecting ? false : inFront ? ended : !e && !!sessions && !summariesMissing && (exitedInstGone || longMissing(x.key)),
      address: chatAddress(e ?? x, exitedAgentsOn, e ? undefined : sessionById.get(x.s)),
    }
  }
  const tabViewById = new Map<string, TabView>()
  for (const x of tabs) tabViewById.set(x.id, buildTabView(x))
  // (Its name and program kept with it: what it says once its agent is gone.)
  const viewsKey = [...tabViewById.values()]
    .map((v) => {
      const autoTitle = v.baseTitle ?? v.title
      return entries.some((e) => e.key === v.tab.key) ? `${v.tab.id}\t${autoTitle}\t${v.program ?? ''}` : ''
    })
    .join('\n')
  useEffect(() => {
    const res = mapWorkspaceTabs(workspaceRef.current, (x) => {
      const v = tabViewById.get(x.id)
      const autoTitle = v?.baseTitle ?? v?.title
      return v && autoTitle && entries.some((e) => e.key === x.key) && (autoTitle !== x.title || v.program !== x.program)
        ? { ...x, title: autoTitle, program: v.program }
        : x
    })
    if (res.changed) putWorkspace(res.state)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [viewsKey])

  // MRU recent-tabs switcher (Alt+Q everywhere, Ctrl+Tab in standalone PWA, Command Palette).
  const mruOrderRef = useRef<string[]>([])
  const allTabIdKey = tabs.map((x) => x.id).join(',')
  useEffect(() => {
    mruOrderRef.current = updateMruTabOrder(
      mruOrderRef.current,
      front,
      new Set(tabs.map((x) => x.id)),
    )
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [front, allTabIdKey])
  const [recentSwitcher, setRecentSwitcher] = useState<{
    groupId: string
    ids: string[]
    index: number
    holdKey: 'Alt' | 'Control' | null
  } | null>(null)
  const recentSwitcherRef = useRef(recentSwitcher)
  recentSwitcherRef.current = recentSwitcher
  const commitRecentSwitcherRef = useRef<(overrideIdx?: number) => void>(() => {})
  commitRecentSwitcherRef.current = (overrideIdx) => {
    const curSw = recentSwitcherRef.current
    if (!curSw) return
    const idx = overrideIdx ?? curSw.index
    const pickId = curSw.ids[idx]
    setRecentSwitcher(null)
    if (!pickId) return
    const found = findTabInWorkspace(workspaceRef.current, pickId)
    if (found) goTab(found.tab, found.group.id)
  }
  const openRecentSwitcherRef = useRef<(source: 'alt-q' | 'ctrl-tab' | 'palette', dir?: 1 | -1) => void>(() => {})
  openRecentSwitcherRef.current = (source, dir = 1) => {
    if (!workbenchActiveRef.current || !bar || stack) return
    const g = getFocusedGroup(workspaceRef.current)
    if (g.tabs.length <= 1) return
    const curSw = recentSwitcherRef.current
    if (curSw && curSw.groupId === g.id && curSw.ids.length > 1) {
      setRecentSwitcher({
        ...curSw,
        index: (curSw.index + dir + curSw.ids.length) % curSw.ids.length,
      })
      return
    }
    const orderedIds = updateMruTabOrder(
      mruOrderRef.current,
      g.front,
      new Set(g.tabs.map((x) => x.id)),
    )
    if (orderedIds.length <= 1) return
    const initialIndex = dir > 0 ? 1 : orderedIds.length - 1
    setRecentSwitcher({
      groupId: g.id,
      ids: orderedIds,
      index: initialIndex,
      holdKey: source === 'alt-q' ? 'Alt' : source === 'ctrl-tab' ? 'Control' : null,
    })
  }
  useEffect(() => {
    if (!recentSwitcher) return
    const onKeyDown = (e: KeyboardEvent) => {
      const curSw = recentSwitcherRef.current
      if (!curSw) return
      if (e.key === 'Escape') {
        e.preventDefault()
        e.stopPropagation()
        setRecentSwitcher(null)
        return
      }
      if (e.key === 'Enter') {
        e.preventDefault()
        e.stopPropagation()
        commitRecentSwitcherRef.current()
        return
      }
      if (e.key === 'ArrowDown' || (e.key === 'Tab' && !e.shiftKey)) {
        e.preventDefault()
        e.stopPropagation()
        setRecentSwitcher((prev) =>
          prev && prev.ids.length ? { ...prev, index: (prev.index + 1) % prev.ids.length } : prev,
        )
        return
      }
      if (e.key === 'ArrowUp' || (e.key === 'Tab' && e.shiftKey)) {
        e.preventDefault()
        e.stopPropagation()
        setRecentSwitcher((prev) =>
          prev && prev.ids.length ? { ...prev, index: (prev.index - 1 + prev.ids.length) % prev.ids.length } : prev,
        )
        return
      }
      if (e.altKey && !e.ctrlKey && !e.metaKey && e.code === 'KeyQ') {
        e.preventDefault()
        e.stopPropagation()
        const d = e.shiftKey ? -1 : 1
        setRecentSwitcher((prev) =>
          prev && prev.ids.length ? { ...prev, index: (prev.index + d + prev.ids.length) % prev.ids.length } : prev,
        )
      }
    }
    const onKeyUp = (e: KeyboardEvent) => {
      const curSw = recentSwitcherRef.current
      if (!curSw || !curSw.holdKey) return
      if (e.key === curSw.holdKey) {
        e.preventDefault()
        commitRecentSwitcherRef.current()
      }
    }
    const onBlur = () => setRecentSwitcher(null)
    window.addEventListener('keydown', onKeyDown, true)
    window.addEventListener('keyup', onKeyUp, true)
    window.addEventListener('blur', onBlur)
    return () => {
      window.removeEventListener('keydown', onKeyDown, true)
      window.removeEventListener('keyup', onKeyUp, true)
      window.removeEventListener('blur', onBlur)
    }
  }, [recentSwitcher !== null])

  // The tab keys, in an installed app's window (a browser keeps them for its
  // own tabs), act on the focused editor group: Ctrl+Tab / Ctrl+Shift+Tab,
  // ⌘1…⌘9, ⌘⇧[ ⌘⇧], ⌘T (Ctrl+Shift+T), Ctrl+Shift+PageUp/PageDown.
  useEffect(() => {
    if (!workbenchActive || !bar || stack || !standalone) return
    const onKey = (e: KeyboardEvent) => {
      if (recentSwitcherRef.current || e.altKey || e.isComposing || e.keyCode === 229 || modalShown()) return
      const g = getFocusedGroup(workspaceRef.current)
      const l = g.tabs
      const at = l.findIndex((x) => x.id === g.front)
      const plain = /^[\x21-\x7e]$/.test(e.key)
      const isT = e.key.toLowerCase() === 't' || (!plain && e.code === 'KeyT')
      const bracket = e.key === '{' || (!plain && e.code === 'BracketLeft') ? -1 : e.key === '}' || (!plain && e.code === 'BracketRight') ? 1 : 0
      const step = (d: number) => () => l.length > 1 && at >= 0 && goTab(l[(at + d + l.length) % l.length], g.id)
      let act: (() => void) | null = null
      if (e.key === 'Tab' && e.ctrlKey && !e.metaKey) act = () => l.length > 1 && openRecentSwitcherRef.current('ctrl-tab', e.shiftKey ? -1 : 1)
      else if (e.ctrlKey && e.shiftKey && !e.metaKey && (e.key === 'PageUp' || e.key === 'PageDown')) act = () => at >= 0 && moveTab(g.id, l[at].id, at + (e.key === 'PageUp' ? -1 : 1))
      else if (isMac && e.metaKey && !e.ctrlKey) {
        const digit = /^Digit([1-9])$/.exec(e.code)
        if (isT && e.shiftKey) act = () => reopenClosedTab()
        else if (isT && !e.shiftKey) act = () => newTab(g.id)
        else if (digit && !e.shiftKey) {
          const n = Number(digit[1])
          const to = n === 9 ? l[l.length - 1] : l[n - 1]
          act = () => to && to.id !== g.front && goTab(to, g.id)
        } else if (bracket && e.shiftKey) act = step(bracket)
      } else if (!isMac && e.ctrlKey && e.shiftKey && !e.metaKey && isT) act = () => reopenClosedTab()
      if (!act) return
      e.preventDefault()
      e.stopPropagation()
      if (!e.repeat) act()
    }
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  })
  // Browser-safe workspace shortcuts (work in both browser tabs and standalone PWA):
  // ⌥[ / ⌥] (Alt+[ / Alt+]) step tabs in the focused group; ⌥\ (Alt+\) toggles split view;
  // ⌥Q (Alt+Q) opens the MRU recent-tab switcher;
  // Cmd/Ctrl+Shift+T reopens the most recently closed tab (leaves Alt+T thinking toggle intact).
  const wsHotkeysRef = useRef<(e: KeyboardEvent) => void>(() => {})
  wsHotkeysRef.current = (e) => {
    if (!workbenchActiveRef.current || !bar || stack || recentSwitcherRef.current || modalShown()) return
    const isShiftT = !e.altKey && e.shiftKey && (e.code === 'KeyT' || e.key.toLowerCase() === 't')
    if (isShiftT && ((isMac && e.metaKey && !e.ctrlKey) || (!isMac && e.ctrlKey && !e.metaKey))) {
      e.preventDefault()
      e.stopPropagation()
      if (!e.repeat) reopenClosedTab()
      return
    }
    const el = e.target instanceof Element ? e.target : null
    const inNonComposerField =
      isMac &&
      el instanceof HTMLElement &&
      !el.classList.contains('xterm-helper-textarea') &&
      !el.closest('.composer-input') &&
      (el.isContentEditable || el.tagName === 'TEXTAREA' || (el.tagName === 'INPUT' && !['checkbox', 'radio', 'button', 'submit', 'range', 'color', 'file'].includes((el as HTMLInputElement).type)))
    if (e.altKey && !e.ctrlKey && !e.metaKey && e.code === 'KeyQ' && !e.isComposing && e.keyCode !== 229) {
      if (terminalHasKeys(e, prefs.keysFirst) || inNonComposerField) return
      const g = getFocusedGroup(workspaceRef.current)
      if (g.tabs.length <= 1) return
      e.preventDefault()
      e.stopPropagation()
      if (!e.repeat) openRecentSwitcherRef.current('alt-q', e.shiftKey ? -1 : 1)
      return
    }
    const dir = tabStepKey(e)
    if (dir !== 0) {
      if (terminalHasKeys(e, prefs.keysFirst) || inNonComposerField) return
      const g = getFocusedGroup(workspaceRef.current)
      const l = g.tabs
      const at = l.findIndex((x) => x.id === g.front)
      if (l.length <= 1 || at < 0) return
      e.preventDefault()
      e.stopPropagation()
      if (e.repeat) return
      takenFromTerminal(e, dir < 0 ? TAB_PREV_KEY : TAB_NEXT_KEY, (m) => toast(m), (key) => t('keys.taken', { key }))
      goTab(l[(at + dir + l.length) % l.length], g.id)
      return
    }
    if (splitToggleKey(e)) {
      if (terminalHasKeys(e, prefs.keysFirst) || inNonComposerField) return
      const ws = workspaceRef.current
      const ft = getFocusedTab(ws)
      if (!ft && ws.groups.length <= 1) return
      if (ws.groups.length <= 1 && !canSplit) return
      e.preventDefault()
      e.stopPropagation()
      if (e.repeat) return
      takenFromTerminal(e, SPLIT_TOGGLE_KEY, (m) => toast(m), (key) => t('keys.taken', { key }))
      if (ws.groups.length > 1) expandSplit(ft?.id)
      else if (ft) splitTab(ft, 'row')
    }
  }
  useEffect(() => {
    if (!workbenchActive || !bar || stack) return
    const onKey = (e: KeyboardEvent) => wsHotkeysRef.current(e)
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  }, [workbenchActive, bar, stack])
  // Resolve the active Entry for each visible editor group.
  const lastGroupEntries = useRef(new Map<string, Entry>())
  const resolveGroupEntry = (g: AgentTabGroup<AgentTab>): Entry | undefined => {
    if (g.id === focusedGroup.id) return cur
    const gFront = g.tabs.find((x) => x.id === g.front)
    if (!gFront) return undefined
    const exact = resolveTabEntry(gFront, entries)
    if (exact) return exact
    const tabInst = instFromKey(gFront.key, exitedAgentsOn)
    if (!tabInst) {
      const prov = resolveProvisionalEntry({ s: gFront.s, pane: gFront.pane, key: gFront.key }, undefined, arriving) as Entry | undefined
      if (prov) return prov
    }
    const prev = lastGroupEntries.current.get(g.id)
    if (prev && prev.key === gFront.key && summariesMissing && !gone.has(prev.key)) return prev
    return undefined
  }
  const groupEntries = new Map<string, Entry | undefined>()
  for (const g of visibleGroups) {
    const ge = resolveGroupEntry(g)
    groupEntries.set(g.id, ge)
    if (ge) lastGroupEntries.current.set(g.id, ge)
  }
  const sidebarOwnerGroupId = visibleGroups.find((g) => !!groupEntries.get(g.id))?.id ?? null
  const focusedEntry = groupEntries.get(focusedGroup.id)
  const currentConvoDir = (focusedEntry ?? cur)?.row?.a.cwd || undefined
  const focusedFrontTab = focusedGroup.tabs.find((x) => x.id === focusedGroup.front)
  const focusedWindowTitle = (() => {
    if (stack && screen === 'list') return null
    if (focusedFrontTab) {
      return tabViewById.get(focusedFrontTab.id)?.title || focusedFrontTab.title || null
    }
    if (focusedEntry?.row) {
      const r = focusedEntry.row
      const hostShort = focusedEntry.s.meta?.t === 'tmux' ? focusedEntry.s.meta.host_short : undefined
      const named =
        ((isCodex(r.a.agent) || isAgy(r.a.agent)) && r.a.thread_title) ||
        paneName(r.a, hostShort) ||
        readPersistedAgentTitle(r.a.session) ||
        ''
      return focusedEntry.s.persistence === 'tmux'
        ? tmuxRowTitle({
            sessionTitle: named,
            windowName: r.ws,
            autoRename: r.wsAutoRename,
            currentCmd: r.a.current_cmd,
            cwd: r.a.cwd,
            agent: r.a.agent,
          })
        : labelOf(
            focusedEntry,
            named || fallbackAgentTitle(r.a.cwd, r.a.agent) || r.a.agent,
            hostCount(entries),
            !!named,
            sameWsParentOf(focusedEntry),
          ).title
    }
    if (focusedEntry) {
      return `${focusedEntry.s.host_name} · ${sessionWhich(focusedEntry.s, sessions ?? [])}`
    }
    return null
  })()
  useEffect(() => {
    if (!workbenchActive) {
      setScopedLocationTitle('agents', null)
      return
    }
    setScopedLocationTitle('agents', focusedWindowTitle)
  }, [workbenchActive, focusedWindowTitle])
  useEffect(() => () => setScopedLocationTitle('agents', null), [])

  // Resizable splitter drag state for 2-group split layout (CSS Grid --split-pct).
  const groupsEl = useRef<HTMLDivElement>(null)
  const effectiveDir = effectiveSplitDirection(workspace.direction, vpInfo)
  const splitIsCol = effectiveDir === 'col'
  const minSplitPanePx = splitIsCol ? MIN_SPLIT_COL_PANE_HEIGHT : MIN_SPLIT_ROW_PANE_WIDTH
  const fallbackSplitSpan = splitIsCol ? Math.max(0, vp.height - (vp.isCoarse ? 44 : 26)) : Math.max(0, vp.width - (wb && bar && !stack ? 52 : 0))
  const measuredSplitSpan = (splitIsCol ? groupsEl.current?.clientHeight : groupsEl.current?.clientWidth) || fallbackSplitSpan
  const activeSplitPct = clampSplitRatioForSpan(splitIsCol ? workspace.ratioCol : workspace.ratioRow, measuredSplitSpan, minSplitPanePx)
  const splitDrag = useRef<{ id: number; pos: number; pct: number; span: number; to: number; col: boolean; frame: number } | null>(null)
  const endSplitDrag = (keep: boolean) => {
    const d = splitDrag.current
    if (!d) return
    splitDrag.current = null
    cancelAnimationFrame(d.frame)
    const minPx = d.col ? MIN_SPLIT_COL_PANE_HEIGHT : MIN_SPLIT_ROW_PANE_WIDTH
    const finalPct = clampSplitRatioForSpan(keep ? d.to : d.pct, d.span, minPx)
    setSplitRatio(finalPct, d.col ? 'col' : 'row', d.span)
    groupsEl.current?.style.setProperty('--split-pct', `${finalPct}%`)
  }
  useEffect(() => {
    if (!isSplitVisible && splitDrag.current) {
      cancelAnimationFrame(splitDrag.current.frame)
      splitDrag.current = null
    }
  }, [isSplitVisible])

  // Cross-group drag & edge-split drop-zone state.
  type CrossDragState = {
    tabId: string
    sourceGroupId: string
    title: string
    program?: string
    x: number
    y: number
    outsideBar: boolean
    target: TabDropTarget
  }
  const [crossDrag, setCrossDrag] = useState<CrossDragState | null>(null)
  const crossDragRef = useRef<CrossDragState | null>(null)
  const handleExternalDragMove = (
    sourceGroupId: string,
    info: { id: string; clientX: number; clientY: number; outsideBar: boolean },
  ): boolean => {
    if (!canSplit) return false
    const ws = workspaceRef.current
    const root = rootRef.current
    if (!root) return false
    let target: TabDropTarget = null
    const vis = getVisibleGroups(ws, canSplit)

    if (vis.length === 2) {
      const other = vis.find((g) => g.id !== sourceGroupId)
      if (other) {
        const otherBar = root.querySelector<HTMLElement>(`[data-agent-tabbar="${other.id}"]`)
        const barHost = otherBar?.closest<HTMLElement>('.agent-group-bar') ?? otherBar
        if (otherBar && barHost) {
          const br = barHost.getBoundingClientRect()
          if (info.clientX >= br.left && info.clientX <= br.right && info.clientY >= br.top - 10 && info.clientY <= br.bottom + 10) {
            const tabEls = [...otherBar.querySelectorAll<HTMLElement>('.term-tab[data-place]')]
            let insertIndex = tabEls.length
            for (let i = 0; i < tabEls.length; i++) {
              const tr = tabEls[i].getBoundingClientRect()
              if (info.clientX < tr.left + tr.width / 2) {
                insertIndex = i
                break
              }
            }
            target = { kind: 'move', targetGroupId: other.id, insertIndex }
          }
        }
        if (!target) {
          const otherBody = root.querySelector<HTMLElement>(`[data-agent-group-body="${other.id}"]`)
          if (otherBody) {
            const r = otherBody.getBoundingClientRect()
            if (info.clientX >= r.left && info.clientX <= r.right && info.clientY >= r.top && info.clientY <= r.bottom) {
              target = { kind: 'move', targetGroupId: other.id }
            }
          }
        }
      }
    } else if (vis.length === 1 && vis[0].tabs.length >= 2 && info.outsideBar) {
      const bodyEl = root.querySelector<HTMLElement>(`[data-agent-group-body="${sourceGroupId}"]`)
      if (bodyEl) {
        const r = bodyEl.getBoundingClientRect()
        const edge = resolveSplitEdgeZone({ x: info.clientX, y: info.clientY }, r, canSplitCol)
        if (edge) target = { kind: 'split', direction: edge }
      }
    }

    if (!info.outsideBar && !target) {
      if (crossDragRef.current) {
        crossDragRef.current = null
        setCrossDrag(null)
      }
      return false
    }

    const v = tabViewById.get(info.id)
    const nextState: CrossDragState = {
      tabId: info.id,
      sourceGroupId,
      title: v?.title ?? t('nav.agents'),
      program: v?.program,
      x: info.clientX,
      y: info.clientY,
      outsideBar: info.outsideBar,
      target,
    }
    crossDragRef.current = nextState
    setCrossDrag(nextState)
    return true
  }
  const handleExternalDragEnd = (
    sourceGroupId: string,
    info: { id: string; commit: boolean },
  ): boolean => {
    const curDrag = crossDragRef.current
    crossDragRef.current = null
    setCrossDrag(null)
    if (!info.commit || !curDrag || curDrag.sourceGroupId !== sourceGroupId || !curDrag.target) return false
    const found = findTabInWorkspace(workspaceRef.current, info.id)
    if (!found) return false
    if (curDrag.target.kind === 'split') {
      splitTab(found.tab, curDrag.target.direction)
      return true
    }
    if (curDrag.target.kind === 'move') {
      moveTabAcross(info.id, curDrag.target.targetGroupId, curDrag.target.insertIndex)
      return true
    }
    return false
  }

  // Single shared sidebar rows built once at AgentsChat level from herdr
  // summaries + cached conversation state (independent of which row is
  // current) so switching sessions never remounts the sidebar, changes row
  // tasks/status/counts, or shifts layout.
  const keptConvoVer = useKeptConvoVersion()
  const wtCacheVer = useSyncExternalStore(subscribeWorktreeCache, getWorktreeCacheVersion, getWorktreeCacheVersion)
  const lang = getLang()
  const i18nRev = getI18nRev()
  const sidebarRowMenuRef = useRef<((e: Entry) => (MenuItem | null)[]) | null>(null)
  const previewTabKey = focusedGroup.tabs.find((x) => x.preview)?.key ?? tabs.find((x) => x.preview)?.key ?? null
  const [fallbackSideShown, setFallbackSideShown] = useState(true)
  const [wbSideDrawerOpen, setWbSideDrawerOpen] = useState(false)
  const wbDrawerSwipeRef = useRef<{ x: number; y: number } | null>(null)
  const [fallbackClosing, setFallbackClosing] = useState<Entry | null>(null)
  const [fallbackRenaming, setFallbackRenaming] = useState<RenameTarget | null>(null)
  const [placedAs, setPlacedAs] = useState<{ key: string; as: NonNullable<ConvoListRow['placeAs']> } | null>(() => {
    const p = carry().placed
    return p && p.as ? { key: p.key, as: p.as } : null
  })
  useEffect(() => void (carry().placed = placedAs ? { key: placedAs.key, as: placedAs.as } : undefined), [placedAs])

  const wbOn = wb && !!bar && !stack
  useEffect(() => {
    if (fallbackSideShown || stack || !wbOn || !active) {
      setWbSideDrawerOpen(false)
    }
  }, [fallbackSideShown, stack, wbOn, active])

  useEffect(() => {
    if (!wbOn || stack || !active) return
    const onOpenDrawer = () => {
      if (!fallbackSideShown) setWbSideDrawerOpen(true)
    }
    const onNewAgent = () => setWbSideDrawerOpen(false)
    window.addEventListener(WB_SIDE_DRAWER_EVENT, onOpenDrawer)
    window.addEventListener(NEW_AGENT, onNewAgent)
    return () => {
      window.removeEventListener(WB_SIDE_DRAWER_EVENT, onOpenDrawer)
      window.removeEventListener(NEW_AGENT, onNewAgent)
    }
  }, [wbOn, stack, active, fallbackSideShown])

  useEffect(() => {
    if (!wbSideDrawerOpen) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented) return
      const otherModal = [...document.querySelectorAll('[aria-modal="true"], [role="menu"], [role="dialog"]')].some(
        (el) => !el.classList.contains('wb-side-drawer') && el.getClientRects().length > 0,
      )
      if (otherModal) return
      e.preventDefault()
      e.stopPropagation()
      setWbSideDrawerOpen(false)
    }
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  }, [wbSideDrawerOpen])
  const focusedKey = focusedEntry?.key ?? null
  const idleScopeKey = resolveIdleExpandedScope({
    isPhone: stack,
    isPhoneList: stack && screen === 'list',
    frontTab,
    pick,
    fallbackKey: cur?.key ?? null,
  })
  const splitKeysSig = isSplitVisible
    ? visibleGroups
        .map((g) => groupEntries.get(g.id)?.key ?? '')
        .filter((k) => !!k && k !== focusedKey)
        .join('\0')
    : ''
  const fallbackRowMenuRef = useRef<(e: Entry) => (MenuItem | null)[]>(() => [])
  fallbackRowMenuRef.current = (e: Entry): (MenuItem | null)[] => {
    if (e.provisional) {
      return [
        !stack && previewTabKey !== e.key
          ? { label: t('agentTabs.newTab'), icon: <Plus size={16} />, onSelect: () => choose(e, 'tab') }
          : null,
        !stack
          ? { label: t('tabs.menu.window'), icon: <ExternalLink size={16} />, onSelect: () => openInNewAgentWindow(chatAddress(e, exitedAgentsOn)) }
          : null,
        !e.s.standalone_exited
          ? e.s.persistence === 'acp'
            ? (() => {
                const conv = resolveAgyConvertFor(e)
                if (!conv.visible || !conv.targetMode) return null
                return {
                  label: t('convo.acp.convertToTerminal'),
                  icon: <ArrowLeftRight size={16} />,
                  disabled: !conv.enabled || convertingKeysRef.current.has(e.key),
                  title: conv.reasonKey ? t(conv.reasonKey as I18nKey) : undefined,
                  hint: !conv.enabled && conv.reasonKey ? t(conv.reasonKey as I18nKey) : undefined,
                  onSelect: () => void convertAgyMode(e, { targetMode: 'terminal' }),
                }
              })()
            : {
                label: t('convo.showTerminal'),
                icon: <SquareTerminal size={16} />,
                onSelect: () =>
                  navigate(
                    buildTerminalUrlFromChat(e.s.id, {
                      pane: e.pane,
                      isHerdr: e.s.persistence === 'herdr',
                      isTmux: e.s.persistence === 'tmux',
                      returnTo: chatAddress(e, exitedAgentsOn),
                    }),
                  ),
              }
          : null,
      ]
    }
    const pins = prefs.pinnedAgents
    const pinnedNow = pins.includes(e.key)
    const here = new Set(entries.map((x) => x.key))
    const visiblePins = pins.filter((k) => here.has(k))
    const pinPos = visiblePins.indexOf(e.key)
    const r = e.row
    const isStandaloneExited = !!e.s.standalone_exited
    const isExited = !!(r?.a.exited || isStandaloneExited)
    const isHerdrLive = e.s.persistence === 'herdr' && !!r && !r.lost && !r.a.exited && !isStandaloneExited
    const canClose = isHerdrLive && !r?.a.exited
    const sess = r?.a.session || ''
    const revivePlan = isExited
      ? resolveExitedRevivePlan({
          exited: !!r?.a.exited,
          standaloneExited: isStandaloneExited,
          rawAgent: r?.a.agent,
          rowSession: r?.a.session,
          cwd: r?.a.cwd,
          wsLabel: r?.ws,
          paneLabel: r?.a.label,
          tabLabel: r?.a.tab_label,
          noSessionSentinel: NO_SESSION,
        })
      : null
    const isReviving = revivingKeys.has(e.key)
    const movePin = (dir: 'top' | 'up' | 'down') => () => {
      const next = reorderPinned(pins, e.key, here, dir)
      if (!next) return
      const autoFixed = !prefs.pinFixedOrder
      setPrefs({ pinnedAgents: next, pinFixedOrder: true })
      if (autoFixed) toast(t('agents.pinFixedAuto'))
    }
    return joinMenuGroups([
      [
        !stack && previewTabKey !== e.key
          ? { label: t('agentTabs.newTab'), icon: <Plus size={16} />, onSelect: () => choose(e, 'tab') }
          : null,
        !stack
          ? { label: t('tabs.menu.window'), icon: <ExternalLink size={16} />, onSelect: () => openInNewAgentWindow(chatAddress(e, exitedAgentsOn)) }
          : null,
        revivePlan
          ? {
              label: t(isReviving ? 'agents.reviving' : 'agents.revive'),
              icon: <RotateCcw size={16} />,
              disabled: isReviving,
              onSelect: () => void reviveEntry(e),
            }
          : null,
        {
          label: t(pinnedNow ? 'agents.unpin' : 'agents.pin'),
          icon: pinnedNow ? <PinOff size={16} /> : <Pin size={16} />,
          onSelect: () => {
            if (pinnedNow) return setPrefs({ pinnedAgents: pins.filter((k) => k !== e.key) })
            if (visiblePins.length >= maxPinned) return toast(t('agents.pinFull', { n: maxPinned }), true)
            setPrefs({ pinnedAgents: makeRoom(pins, here, maxPinned - 1).concat(e.key) })
          },
        },
        pinPos >= 0 && visiblePins.length >= 2
          ? {
              label: t('agents.pinOrder'),
              icon: <ArrowUpDown size={16} />,
              actions: [
                { label: t('agents.pinTop'), icon: <ArrowUpToLine size={15} />, disabled: pinPos === 0, onSelect: movePin('top') },
                { label: t('agents.pinUp'), icon: <ArrowUp size={15} />, disabled: pinPos === 0, onSelect: movePin('up') },
                { label: t('agents.pinDown'), icon: <ArrowDown size={15} />, disabled: pinPos === visiblePins.length - 1, onSelect: movePin('down') },
              ],
            }
          : null,
        (e.s.persistence === 'herdr' || e.s.persistence === 'tmux') && !!r && !r.lost && r.status === 'idle' && (!!e.pane || (isStandaloneExited && !!r.a.instance_id))
          ? {
              label: t('agents.markUnread'),
              icon: <CircleDot size={16} />,
              onSelect: () => {
                if (e.key === focusedKey) manuallyUnreadKeys.add(e.key)
                const req = isStandaloneExited
                  ? api<{ unread?: boolean }>('POST', '/api/exited-agents/unread', {
                      instance_id: r.a.instance_id || '',
                      host_id: e.s.host_id,
                      round: r.a.round ?? 0,
                      session: r.a.session || '',
                    })
                  : api<{ unread?: boolean }>(
                      'POST',
                      `/api/sessions/${encodeURIComponent(e.s.id)}/herdr/panes/${encodeURIComponent(e.pane!)}/unread`,
                      exitedAgentsOn ? { session: r.a.session || '', instance_id: r.a.instance_id || '', round: r.a.round ?? 0 } : { session: r.a.session || '' },
                    )
                void req.then(
                  (res) => {
                    if (!res?.unread) {
                      manuallyUnreadKeys.delete(e.key)
                      toast(t('agents.markUnreadRejected'), true)
                      readSessionsNow()
                      return
                    }
                    toast(t('agents.markedUnread'))
                    readSessionsNow()
                  },
                  (err) => {
                    manuallyUnreadKeys.delete(e.key)
                    toast(errorText(err), true)
                  },
                )
              },
            }
          : null,
      ],
      [
        !isStandaloneExited && e.s.persistence !== 'acp'
          ? { label: t('convo.showTerminal'), icon: <SquareTerminal size={16} />, onSelect: () => navigate(buildTerminalUrlFromChat(e.s.id, { pane: e.pane, isHerdr: e.s.persistence === 'herdr', isTmux: e.s.persistence === 'tmux', returnTo: chatAddress(e, exitedAgentsOn) })) }
          : null,
        (() => {
          const conv = resolveAgyConvertFor(e)
          if (!conv.visible || !conv.targetMode) return null
          const setupAct = !conv.enabled && conv.targetMode === 'acp' ? agyCorraldSetupActionForReason(conv.rawReason) : null
          return {
            label: t(conv.targetMode === 'terminal' ? 'convo.acp.convertToTerminal' : 'convo.acp.convertToAcp'),
            icon: <ArrowLeftRight size={16} />,
            disabled: (!conv.enabled && !setupAct) || convertingKeysRef.current.has(e.key),
            title: conv.reasonKey ? t(conv.reasonKey as I18nKey) : undefined,
            hint: setupAct
              ? t(agyCorraldSetupCtaI18nKey(setupAct) as I18nKey)
              : !conv.enabled && conv.reasonKey
                ? t(conv.reasonKey as I18nKey)
                : undefined,
            onSelect: () => {
              if (setupAct && conv.rawReason) {
                openAcpCorraldSetup(e.s.host_id, e.s.host_name, conv.rawReason)
                return
              }
              void convertAgyMode(e, { targetMode: conv.targetMode! })
            },
          }
        })(),
        isHerdrLive
          ? {
              label: t('newAgent.subagentItem'),
              icon: <GitFork size={16} />,
              onSelect: () =>
                setNewAgent({
                  sessionId: e.s.id,
                  pane: r.a.pane_id,
                  title: (r.ws && r.ws !== '~' ? r.ws : '') || dirName(r.a.cwd) || r.a.agent,
                  dir: r.a.cwd || '~/',
                  ws: r.ws,
                }),
            }
          : null,
        isHerdrLive && r.wsId
          ? {
              label: t('rename.item'),
              icon: <TextCursorInput size={16} />,
              onSelect: () =>
                setFallbackRenaming({
                  sessionId: e.s.id,
                  ws: { id: r.wsId, label: r.ws },
                  tab: r.a.tab ? { id: r.a.tab, label: r.a.tab_label ?? '' } : undefined,
                  pane: { id: r.a.pane_id, label: r.a.label ?? '' },
                }),
            }
          : null,
        sess && sess !== NO_SESSION
          ? {
              label: t('convo.copySession'),
              icon: <Copy size={16} />,
              onSelect: async () => {
                const ok = await copyText(sess).catch(() => false)
                toast(ok ? t('convo.sessionCopied', { id: sess.slice(0, 8) }) : t('convo.sessionCopyFailed'), !ok)
              },
            }
          : null,
      ],
      [
        buildRestartMenuItem(e),
        canClose ? { label: t('agents.close'), icon: <Power size={16} />, danger: true, onSelect: () => setFallbackClosing(e) } : null,
        isExited && r?.a.instance_id
          ? { label: t('agents.dismissExited'), icon: <Trash2 size={16} />, onSelect: () => void dismissExitedEntry(e) }
          : null,
      ],
    ])
  }
  const chooseFromListRef = useRef(chooseFromList)
  chooseFromListRef.current = chooseFromList
  const displayEntries = useMemo((): Entry[] => buildEntriesWithArriving(entries, arriving, gone), [entries, arriving, gone])
  const arrivingKeyUpgrades = useMemo(() => buildArrivingKeyUpgradeMap(entries, arriving), [entries, arriving])
  const effectiveFocusedKey = resolveEffectiveDisplayKey(focusedKey, arrivingKeyUpgrades)
  const sidebarRows = useMemo((): ConvoListRow[] => {
    if (sessions === null) return []
    const rawSplitKeys = splitKeysSig ? new Set(splitKeysSig.split('\0')) : undefined
    const splitKeys = resolveEffectiveSplitKeys(rawSplitKeys, arrivingKeyUpgrades, effectiveFocusedKey)
    return buildAgentListRows({
      entries: displayEntries,
      all: sessions,
      pins: prefs.pinnedAgents,
      currentKey: effectiveFocusedKey,
      splitKeys,
      placedAs,
      liveStatuses,
      onPick: (e, how) => chooseFromListRef.current(e, how),
      menuOf: (e) => (sidebarRowMenuRef.current ? sidebarRowMenuRef.current(e) : fallbackRowMenuRef.current(e)),
      exitedAgentsOn,
    })
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sessions, displayEntries, prefs.pinnedAgents, effectiveFocusedKey, splitKeysSig, arrivingKeyUpgrades, placedAs, liveStatuses, keptConvoVer, wtCacheVer, lang, i18nRev, exitedAgentsOn])
  const sideEmpty = useMemo(() => <p className="agents-list-none">{t('agents.sideEmpty')}</p>, [lang, i18nRev])
  const focusedRow = effectiveFocusedKey ? sidebarRows.find((r) => r.key === effectiveFocusedKey) : undefined

  // Inbox v2 & Host Project Tree backed by shared `displayEntries` + `sidebarRows` + `inboxStore`.
  const inboxSnap = useInboxStore(shellActive)
  const inboxPersisted = inboxSnap.states
  const [inboxClockMs, setInboxClockMs] = useState(() => Date.now())
  const [openedInboxItemKey, setOpenedInboxItemKey] = useState<string | null>(null)
  const [inboxTab, setInboxTab] = useState<InboxTabKind>('pending')
  const [inboxFilter, setInboxFilter] = useState<InboxFilterKind>('all')
  const [inboxQuery, setInboxQuery] = useState('')
  const [inboxSnoozedOpen, setInboxSnoozedOpen] = useState(false)
  const inboxScrollTopRef = useRef(0)
  const inboxAutoDrillCounterRef = useRef(0)
  const [inboxAutoDrillSeq, setInboxAutoDrillSeq] = useState(0)
  const [inboxReturnOrigin, setInboxReturnOrigin] = useState<InboxReturnOrigin | null>(null)

  useEffect(() => {
    setInboxTab('pending')
    setInboxFilter('all')
    setInboxQuery('')
    setInboxSnoozedOpen(false)
    inboxScrollTopRef.current = 0
    setInboxAutoDrillSeq(0)
    setInboxReturnOrigin(null)
    setOpenedInboxItemKey(null)
  }, [user])

  useEffect(() => {
    if (inboxActive) setInboxReturnOrigin(null)
  }, [inboxActive])

  const handleInboxScrollTopChange = useCallback((top: number) => {
    inboxScrollTopRef.current = top
  }, [])
  const handleConsumeInboxAutoDrill = useCallback(() => {
    setInboxAutoDrillSeq(0)
  }, [])
  const handleRetryInboxLoad = useCallback(() => {
    void refreshInboxState()
  }, [])

  const entryByKey = useMemo(() => {
    const map = new Map<string, Entry>()
    for (const e of displayEntries) map.set(e.key, e)
    return map
  }, [displayEntries])

  const inboxServerOf = useCallback((e: Entry): string => {
    return canonicalInboxServerKey(e.s)
  }, [])

  const gitLandedOf = useCallback((e: Entry) => {
    if (e.row?.a.git_landed) return e.row.a.git_landed
    const cwd = e.row?.a.cwd
    if (cwd && (e.s.meta?.t === 'herdr' || e.s.meta?.t === 'tmux') && e.s.meta.git_landed_by_cwd) {
      return e.s.meta.git_landed_by_cwd[cwd]
    }
    return undefined
  }, [])

  const resolveRowWorktreeInfo = useCallback(
    (row: ConvoListRow, e: Entry | undefined) => {
      void wtCacheVer
      const hostId = row.hostId ?? e?.s.host_id ?? 0
      const cwd = e?.row?.a.cwd ?? row.projectKey ?? ''
      const serverWt = e?.row?.a.worktree
      const gitLanded = e ? gitLandedOf(e) : undefined
      const fallbackBranch = gitLanded?.branch?.trim() || undefined
      if (serverWt?.path?.trim()) {
        return {
          isLinked: true,
          branch: serverWt.branch?.trim() || fallbackBranch,
          mainDir: serverWt.main?.trim() || undefined,
          label: row.worktree?.label,
        }
      }
      const cached = hostId && cwd ? getCachedWorktreeForDir(hostId, cwd, e?.s.id) : null
      if (cached) {
        if (!cached.worktree) return undefined
        return {
          isLinked: true,
          branch: cached.branch?.trim() || fallbackBranch,
          mainDir: cached.mainPath?.trim() || undefined,
          label: row.worktree?.label,
        }
      }
      const detected = cwd ? detectWorktreeFromPath(cwd) : null
      if (detected) {
        return {
          isLinked: true,
          branch: fallbackBranch || detected.name,
          mainDir: detected.mainPath,
          label: row.worktree?.label,
        }
      }
      if (row.worktree) {
        return {
          isLinked: true,
          branch: fallbackBranch,
          label: row.worktree.label,
        }
      }
      return undefined
    },
    [wtCacheVer, gitLandedOf],
  )

  // Map each parent key to the set of pane/session IDs already materialized as
  // independent herdr-child panes so row.tasks background counts never double-count them.
  const childPaneIdsByParent = useMemo(() => {
    const map = new Map<string, Set<string>>()
    for (const r of sidebarRows) {
      if (!r.parentKey) continue
      const ce = entryByKey.get(r.key)
      let ids = map.get(r.parentKey)
      if (!ids) {
        ids = new Set<string>()
        map.set(r.parentKey, ids)
      }
      const addId = (v?: string) => {
        const s = v?.trim().toLowerCase()
        if (s) ids!.add(s)
      }
      addId(ce?.pane)
      addId(ce?.row?.a.pane_id)
      addId(ce?.row?.a.session)
    }
    return map
  }, [sidebarRows, entryByKey])

  const resolveRowBgSummary = useCallback(
    (row: ConvoListRow) => {
      const childIds = childPaneIdsByParent.get(row.key)
      let removedAgents = 0
      const filteredTasks = row.tasks?.filter((x) => {
        if (x.kind === 'agent' && childIds && childIds.size > 0) {
          const idLow = x.id?.trim().toLowerCase()
          const taskLow = x.task?.trim().toLowerCase()
          if ((idLow && childIds.has(idLow)) || (taskLow && childIds.has(taskLow))) {
            if (x.live !== false) removedAgents++
            return false
          }
        }
        return true
      })
      const adjBgN = row.bgN !== undefined ? Math.max(0, row.bgN - removedAgents) : undefined
      const counts = countBgWork({
        bgN: adjBgN,
        cmds: row.cmds,
        tasks: filteredTasks,
        bgOverflow: row.bgOverflow,
      })
      const liveCmd = filteredTasks?.find((x) => x.live !== false && x.kind === 'cmd')
      const liveCmdLabel = (liveCmd?.name || liveCmd?.cmd || row.cmds?.list?.[0]?.desc || row.cmds?.list?.[0]?.title || '').trim()
      let bgNote = ''
      if (counts.total > 0) {
        const base = formatBgRunningNote(counts, t)
        bgNote = liveCmdLabel ? `${base} · ${liveCmdLabel}` : base
      }
      return {
        bgCmdCount: counts.total,
        bgNote,
      }
    },
    [childPaneIdsByParent, i18nRev],
  )

  const inboxInputs = useMemo((): InboxAgentInput[] => {
    return sidebarRows.map((row) => {
      const e = entryByKey.get(row.key)
      const server = e ? inboxServerOf(e) : ''
      const pane = e?.pane ?? e?.row?.a.pane_id ?? ''
      const sourceLabel = e ? observedSourceLabel(e.s) : ''
      const bgSummary = resolveRowBgSummary(row)
      const wtInfo = resolveRowWorktreeInfo(row, e)
      const gl = e ? gitLandedOf(e) : undefined
      const liveGlance = e ? glanceOf(e.s.id, e.pane, row.liveStatus ?? row.status, row.since) : ''
      return {
        key: row.key,
        hostId: row.hostId ?? e?.s.host_id ?? 0,
        hostName: row.hostName ?? e?.s.host_name ?? '',
        server,
        pane,
        sessionId: e?.s.id ?? '',
        agentSession: e?.row?.a.session ?? '',
        instanceId: e?.row?.a.instance_id ?? '',
        sourceLabel,
        cwd: e?.row?.a.cwd ?? row.projectKey ?? '',
        branch: wtInfo?.branch || gl?.branch || '',
        title: row.title,
        where: row.where,
        program: row.program,
        mux: row.mux,
        status: row.status,
        liveStatus: row.liveStatus,
        waitKind: row.waitKind,
        now: row.now,
        waitSummary: e?.row?.a.wait_summary ?? '',
        lastSummary: e?.row?.a.last_summary ?? '',
        liveGlance,
        failed: row.failed,
        exited: row.exited,
        exitAbnormal: row.exitAbnormal,
        interrupted: row.interrupted,
        lost: row.lost,
        reconnecting: row.reconnecting,
        parentKey: row.parentKey,
        since: row.since,
        waitingSince: row.waitingSince,
        createdAt: row.createdAt,
        mark: e?.row?.a.turn_mark ?? '',
        round: e?.row?.a.round ?? 0,
        bg: row.bg ?? (!e?.row?.lost && e?.row?.a.bg === 'checking' ? 'checking' : undefined),
        bgN: row.bgN,
        bgCmds: e?.row?.lost ? undefined : e?.row?.a.bg_cmds,
        bgAgents: e?.row?.lost ? undefined : (e?.row?.a.bg_agent_list?.length || e?.row?.a.bg_n),
        cmdsCount: row.cmds?.n ?? 0,
        bgCmdCount: bgSummary.bgCmdCount,
        bgNote: bgSummary.bgNote,
        worktreeInfo: wtInfo,
        gitLanded: gl,
      }
    })
  }, [sidebarRows, entryByKey, inboxServerOf, gitLandedOf, resolveRowBgSummary, resolveRowWorktreeInfo, keptConvoVer])

  const translateInboxKey = useCallback((k: string) => t(k as I18nKey), [i18nRev])

  const inboxV2 = useMemo(
    () =>
      buildInboxV2Projection(inboxInputs, inboxSnap.deliveries, inboxClockMs, {
        persistedByKey: inboxPersisted,
        openedItemKey: inboxActive ? openedInboxItemKey : null,
        translate: translateInboxKey,
      }),
    [inboxInputs, inboxSnap.deliveries, inboxClockMs, inboxPersisted, inboxActive, openedInboxItemKey, translateInboxKey],
  )

  // Schedule wall-clock wakeup timer for snoozed delivery expirations.
  useEffect(() => {
    const nextMs = inboxV2.nextSnoozeWakeMs
    if (typeof nextMs !== 'number' || !Number.isFinite(nextMs) || nextMs <= 0) return
    const timer = window.setTimeout(() => {
      setInboxClockMs(Date.now())
      void refreshInboxState()
    }, Math.min(nextMs, 60_000))
    return () => window.clearTimeout(timer)
  }, [inboxV2.nextSnoozeWakeMs])

  // Silently auto-archive pending normal 'done' deliveries once the focused
  // conversation is loaded, non-failing, not held unread, and viewed >= 250ms.
  const [convoReadyKey, setConvoReadyKey] = useState<string | null>(null)
  const handleConvoReady = useCallback((key: string, ready: boolean) => {
    setConvoReadyKey((prev) => (ready ? key : prev === key ? null : prev))
  }, [])
  const autoArchiveTriedRef = useRef<Set<string>>(new Set())
  useEffect(() => {
    autoArchiveTriedRef.current.clear()
    setConvoReadyKey(null)
  }, [user])
  const chatViewActive = workbenchActive && (!stack || screen === 'chat')
  const curInboxInput = useMemo(
    () => (cur ? inboxInputs.find((x) => x.key === cur.key) : undefined),
    [cur, inboxInputs],
  )
  const autoArchiveSig = useMemo(() => {
    if (
      !chatViewActive ||
      !cur ||
      !curInboxInput ||
      convoReadyKey !== cur.key ||
      manuallyUnreadKeys.has(cur.key) ||
      sendingBy[cur.key] ||
      cur.row?.status === 'working' ||
      cur.row?.status === 'blocked' ||
      cur.row?.a.status === 'working' ||
      cur.row?.a.status === 'blocked'
    ) {
      return ''
    }
    return findAutoArchiveDoneDeliveries(inboxSnap.deliveries, curInboxInput)
      .map((d) => `${d.id}:${d.version}`)
      .join(',')
  }, [chatViewActive, cur, curInboxInput, convoReadyKey, sendingBy, inboxSnap.deliveries])

  useEffect(() => {
    if (!chatViewActive || !autoArchiveSig || !curKey) return
    const pairs = autoArchiveSig
      .split(',')
      .filter((k) => k && !autoArchiveTriedRef.current.has(k))
    if (pairs.length === 0) return
    let timer: number | undefined
    const canFire = () =>
      (typeof document === 'undefined' || document.visibilityState === 'visible') &&
      someoneHere() &&
      !manuallyUnreadKeys.has(curKey)
    const sync = () => {
      if (!canFire()) {
        if (timer !== undefined) {
          window.clearTimeout(timer)
          timer = undefined
        }
        return
      }
      if (timer !== undefined) return
      timer = window.setTimeout(() => {
        timer = undefined
        if (!canFire()) return
        const fresh = pairs.filter((k) => !autoArchiveTriedRef.current.has(k))
        if (fresh.length === 0) return
        for (const k of fresh) autoArchiveTriedRef.current.add(k)
        const items = fresh.map((k) => {
          const [id, v] = k.split(':')
          return { id: Number(id), expected_version: Number(v) }
        })
        void import('../terminal/inboxStoreActions')
          .then((m) => m.updateInboxDeliveries({ action: 'mark_done', only_outcome_done: true, items }))
          .then(() => readSessionsNow())
          .catch(() => {
            for (const k of fresh) autoArchiveTriedRef.current.delete(k)
          })
      }, 250)
    }
    sync()
    const winEvs = ['focus', 'pointerdown', 'keydown'] as const
    if (typeof document !== 'undefined') document.addEventListener('visibilitychange', sync)
    for (const ev of winEvs) window.addEventListener(ev, sync, { passive: true })
    return () => {
      if (timer !== undefined) window.clearTimeout(timer)
      if (typeof document !== 'undefined') document.removeEventListener('visibilitychange', sync)
      for (const ev of winEvs) window.removeEventListener(ev, sync)
    }
  }, [chatViewActive, autoArchiveSig, curKey])

  const outcomeKeySet = useMemo(() => {
    const s = new Set<string>()
    for (const d of inboxV2.pendingDeliveries) {
      if (!d.pinnedCompleted && d.liveMatch.liveKey) s.add(d.liveMatch.liveKey)
    }
    return s
  }, [inboxV2.pendingDeliveries])

  const treeInputs = useMemo((): HostTreeAgentInput[] => {
    return sidebarRows.map((row) => {
      const e = entryByKey.get(row.key)
      const server = e ? inboxServerOf(e) : ''
      const pane = e?.pane ?? e?.row?.a.pane_id ?? ''
      const persisted = lookupInboxPersistedState(inboxPersisted, row.hostId ?? e?.s.host_id ?? 0, server, pane)
      const bgSummary = resolveRowBgSummary(row)
      return {
        key: row.key,
        hostId: row.hostId ?? e?.s.host_id ?? 0,
        hostName: row.hostName ?? e?.s.host_name ?? '',
        cwd: e?.row?.a.cwd ?? row.projectKey ?? '',
        title: row.title,
        titleSource: row.titleSource,
        where: row.where,
        program: row.program,
        mux: row.mux,
        sourceLabel: e ? observedSourceLabel(e.s) : '',
        status: row.status,
        liveStatus: row.liveStatus,
        lost: row.lost,
        reconnecting: row.reconnecting,
        exited: row.exited,
        exitAbnormal: row.exitAbnormal,
        failed: row.failed,
        interrupted: row.interrupted,
        parentKey: row.parentKey,
        createdAt: row.createdAt,
        since: row.since,
        current: row.current,
        inSplit: row.inSplit,
        pinned: row.pinned,
        snoozedUntil: persisted?.snoozedUntil ?? 0,
        gitLanded: e ? gitLandedOf(e) : undefined,
        isOutcomeUnread: outcomeKeySet.has(row.key),
        bg: row.bg,
        cmdsCount: row.cmds?.n ?? 0,
        bgCmdCount: bgSummary.bgCmdCount,
        bgNote: bgSummary.bgNote,
        worktreeInfo: resolveRowWorktreeInfo(row, e),
        now: row.now,
        waitKind: row.waitKind,
      }
    })
  }, [sidebarRows, entryByKey, inboxServerOf, inboxPersisted, gitLandedOf, outcomeKeySet, resolveRowBgSummary, resolveRowWorktreeInfo])

  const handleSnoozeByKey = useCallback(
    (key: string, durationMs: number) => {
      const e = entryByKey.get(key)
      if (!e) return
      const pane = e.pane ?? e.row?.a.pane_id ?? ''
      if (!pane) return
      void snoozeInboxAgent({
        hostId: e.s.host_id,
        server: inboxServerOf(e),
        pane,
        session: e.row?.a.session ?? '',
        durationMs,
      }).then(
        () => {
          setInboxClockMs(Date.now())
          toast(t(durationMs > 0 ? 'inbox.snoozedToast' : 'inbox.unsnoozedToast'))
        },
        (err) => {
          if (err instanceof ApiError && err.code === 'cannot_snooze_blocked') {
            toast(t('inbox.cannotSnoozeBlocked'), true)
          } else {
            toast(errorText(err), true)
          }
        },
      )
    },
    [entryByKey, inboxServerOf, toast],
  )

  const handleAskResolvedInChat = useCallback((_resolvedKey: string) => {
    void refreshInboxState()
  }, [])

  const resolveInboxLiveBinding = useCallback(
    (opts: {
      key?: string
      hostId: number
      server: string
      pane: string
      sessionId?: string
      instanceId?: string
    }): InboxLiveBinding | null => {
      if (opts.key) {
        const direct = entryByKey.get(opts.key)
        if (direct) return { session: direct.s, pane: direct.pane, row: direct.row }
      }
      if (opts.instanceId) {
        const byInst = displayEntries.find((e) => e.row?.a.instance_id === opts.instanceId)
        if (byInst) return { session: byInst.s, pane: byInst.pane, row: byInst.row }
      }
      const normSrv = (opts.server ?? '').trim()
      const byPane = displayEntries.find((e) => {
        if (e.s.host_id !== opts.hostId) return false
        const p = e.pane ?? e.row?.a.pane_id ?? ''
        if (!p || p !== opts.pane) return false
        if (!normSrv) return true
        return inboxServerOf(e) === normSrv
      })
      if (byPane) return { session: byPane.s, pane: byPane.pane, row: byPane.row }
      if (opts.sessionId) {
        const bySid = displayEntries.find(
          (e) => e.s.id === opts.sessionId && (!opts.pane || (e.pane ?? e.row?.a.pane_id ?? '') === opts.pane),
        )
        if (bySid) return { session: bySid.s, pane: bySid.pane, row: bySid.row }
      }
      return null
    },
    [entryByKey, displayEntries, inboxServerOf],
  )

  const handleOpenInboxInWorkbench = useCallback(
    (item: InboxQueueItem, explicitTargetKey?: string, meta?: InboxOpenWorkbenchMeta) => {
      const targetKey =
        explicitTargetKey ??
        (item.kind === 'ask' ? item.askTargets[0]?.key ?? item.key : item.liveMatch.liveKey ?? undefined)
      const binding = resolveInboxLiveBinding({
        key: targetKey,
        hostId: item.hostId,
        server: item.server,
        pane: item.pane,
        sessionId: item.sessionId,
        instanceId: item.kind === 'delivery' ? item.instanceId : undefined,
      })
      const entry = targetKey ? entryByKey.get(targetKey) : undefined
      const resolvedEntry =
        entry ??
        (binding
          ? displayEntries.find(
              (e) => e.s.id === binding.session.id && (e.pane ?? e.row?.a.pane_id ?? '') === (binding.pane ?? ''),
            )
          : undefined)
      const originExpectedItems: InboxReturnExpectedItem[] =
        meta?.expectedItems ??
        (item.kind === 'delivery' && !item.isLocalTransient && item.id > 0 && !item.pinnedCompleted && item.state === 'pending'
          ? [
              {
                id: item.id,
                initialVersion: item.version,
                initialReadAt: item.readAt,
                outcomeKind: item.outcomeKind,
                agentSession: item.agentSession,
              },
            ]
          : [])
      const originAgentSession = item.agentSession || resolvedEntry?.row?.a.session || ''
      const nextOriginKey = meta?.nextItemKey ?? null
      if (resolvedEntry) {
        setInboxReturnOrigin({
          targetKey: resolvedEntry.key,
          agentSession: originAgentSession,
          expectedItems: originExpectedItems,
          nextItemKey: nextOriginKey,
        })
        choose(resolvedEntry, 'tab')
        if (stack) {
          setMobileInboxDetail(false)
          setScreen('chat')
        } else {
          navigate(primaryNavHref('agents', getPrefs().defaultHome))
        }
        return
      }
      if (binding) {
        setInboxReturnOrigin({
          targetKey: targetKey ?? `${binding.session.id}:${binding.pane ?? ''}`,
          agentSession: item.agentSession || binding.row?.a.session || '',
          expectedItems: originExpectedItems,
          nextItemKey: nextOriginKey,
        })
        const addr = buildAgentAddress({ s: binding.session.id, pane: binding.pane, session: binding.session })
        if (stack) {
          setMobileInboxDetail(false)
          setScreen('chat')
        }
        navigate(addr)
        return
      }
      toast(t('inbox.sessionUnavailable'), true)
    },
    [resolveInboxLiveBinding, entryByKey, displayEntries, stack, toast],
  )

  const handleReturnToInbox = useCallback(() => {
    setInboxReturnOrigin(null)
    if (stack) {
      setMobileView('inbox')
      setScreen('list')
    } else {
      navigate('/inbox')
    }
  }, [stack, setMobileView])

  const handleCompleteInboxReturn = useCallback(
    (nextItemKey: string | null) => {
      setOpenedInboxItemKey(nextItemKey)
      if (stack && nextItemKey) {
        inboxAutoDrillCounterRef.current += 1
        setInboxAutoDrillSeq(inboxAutoDrillCounterRef.current)
      }
      setInboxReturnOrigin(null)
      if (stack) {
        setMobileView('inbox')
        setScreen('list')
      } else {
        navigate('/inbox')
      }
    },
    [stack, setMobileView],
  )

  const handleCloseInboxReturn = useCallback(() => {
    setInboxReturnOrigin(null)
  }, [])

  const inboxReturnBar =
    inboxReturnOrigin && workbenchActive ? (
      <LazyDialogSlot reset={LazyInboxReturnBar.reset} fallback={null}>
        <LazyInboxReturnBar
          origin={inboxReturnOrigin}
          isPhone={stack}
          currentKey={cur?.key}
          currentAgentSession={cur?.row?.a.session || ''}
          pendingDeliveries={inboxV2.pendingDeliveries}
          recentDeliveries={inboxV2.recentDeliveries}
          pendingTotal={inboxV2.pendingTotal}
          onReturnToInbox={handleReturnToInbox}
          onCompleteAndReturn={handleCompleteInboxReturn}
          onClose={handleCloseInboxReturn}
          toast={toast}
        />
      </LazyDialogSlot>
    ) : null

  const handleSelectTreeKey = useCallback(
    (key: string, how?: 'tab' | 'split' | 'pin') => {
      const e = entryByKey.get(key)
      if (!e) return
      setInboxReturnOrigin((prev) => (prev && prev.targetKey !== key ? null : prev))
      chooseFromListRef.current(e, how)
      if (stack) setScreen('chat')
      setWbSideDrawerOpen(false)
    },
    [entryByKey, stack],
  )

  const hasMobileHomeTabs = Boolean(
    stack &&
      screen === 'list' &&
      !(mobileView === 'inbox' && mobileInboxDetail) &&
      sessions !== null &&
      displayEntries.length > 0 &&
      !coldStartOnboardingHold,
  )

  const mobileViewSwitchTabs = useMemo(
    () => (
      <div className="wb-view-switch" role="tablist" aria-label={t('wb.viewSwitchAria')}>
        <button
          type="button"
          role="tab"
          aria-selected={mobileView === 'inbox'}
          className={'wb-view-switch-btn' + (mobileView === 'inbox' ? ' is-on' : '')}
          onClick={(e) => {
            if (e.detail > 0) e.currentTarget.blur()
            setMobileView('inbox')
          }}
        >
          <span className="wb-view-switch-label">{t('wb.view.inbox')}</span>
          {inboxV2.pendingTotal > 0 && (
            <span className={'wb-view-switch-badge' + (inboxV2.hasUrgentAsks ? ' is-urgent' : '')}>
              {inboxV2.pendingTotal > 99 ? '99+' : inboxV2.pendingTotal}
            </span>
          )}
        </button>
        <button
          type="button"
          role="tab"
          aria-selected={mobileView === 'tree'}
          className={'wb-view-switch-btn' + (mobileView === 'tree' ? ' is-on' : '')}
          onClick={(e) => {
            if (e.detail > 0) e.currentTarget.blur()
            setMobileView('tree')
          }}
        >
          <span className="wb-view-switch-label">{t('wb.view.tree')}</span>
        </button>
      </div>
    ),
    [mobileView, setMobileView, inboxV2.pendingTotal, inboxV2.hasUrgentAsks, i18nRev],
  )

  const phonePaletteBtn = (
    <button
      type="button"
      className="icon-btn agents-phone-palette-btn"
      onClick={openPalette}
      aria-label={t('palette.title')}
      title={t('palette.title')}
    >
      <SquareSlash size={16} strokeWidth={1.75} aria-hidden="true" />
    </button>
  )

  // Desktop `/agents` sidebar header: pure Projects header + optional compact pending Inbox pill + `+` button.
  // Phone `< 760px` list header merges the segmented `[ 收件箱 (N) | 项目 ]` control into the single-row top bar.
  const sidebarViewSwitcher = useMemo(() => {
    if (!stack) {
      return (
        <div className="wb-side-top wb-side-top-projects">
          <span className="wb-side-heading">{t('wb.view.tree')}</span>
          <div className="wb-side-top-acts">
            {inboxV2.pendingTotal > 0 && (
              <button
                type="button"
                className={'wb-side-inbox-pill' + (inboxV2.hasUrgentAsks ? ' is-urgent' : '')}
                title={t('wb.openInboxN', { n: inboxV2.pendingTotal })}
                onClick={() => navigate('/inbox')}
              >
                <span>{t('inbox.pendingPill', { n: inboxV2.pendingTotal > 99 ? '99+' : inboxV2.pendingTotal })}</span>
              </button>
            )}
            <button
              type="button"
              className="icon-btn wb-side-new-btn wb-tree-new-btn"
              title={t('newAgent.title')}
              aria-label={t('newAgent.title')}
              onClick={() => askNewAgent()}
            >
              <Plus size={15} strokeWidth={2} aria-hidden="true" />
            </button>
          </div>
        </div>
      )
    }
    if (mobileInboxDetail || hasMobileHomeTabs) return null
    return <div className="wb-side-top">{mobileViewSwitchTabs}</div>
  }, [stack, mobileInboxDetail, hasMobileHomeTabs, mobileViewSwitchTabs, inboxV2.pendingTotal, inboxV2.hasUrgentAsks, i18nRev])

  const treeTotalHostCount = useMemo(
    () => Math.max(hostCount(entries), emptyHostsLoaded ? emptyHosts.length : 0),
    [entries, emptyHostsLoaded, emptyHosts.length],
  )

  const desktopTreeBody = useMemo(
    () => (
      <HostProjectTree
        items={treeInputs}
        totalHostCount={treeTotalHostCount}
        query={sideQuery}
        onQuery={setSideQuery}
        onSelect={handleSelectTreeKey}
        menuOf={(key) => {
          const e = entryByKey.get(key)
          if (!e) return []
          return sidebarRowMenuRef.current ? sidebarRowMenuRef.current(e) : fallbackRowMenuRef.current(e)
        }}
        onSnoozeKey={(key) => handleSnoozeByKey(key, DEFAULT_SNOOZE_MS)}
        onUnsnoozeKey={(key) => handleSnoozeByKey(key, 0)}
        showNew={false}
        searchRowTrailing={stack ? phonePaletteBtn : undefined}
      />
    ),
    [treeInputs, treeTotalHostCount, sideQuery, handleSelectTreeKey, entryByKey, handleSnoozeByKey, stack, i18nRev],
  )

  const sidebarCustomBody = useMemo(() => {
    if (stack && mobileView === 'inbox') {
      return (
        <LazyDialogSlot
          reset={LazyInboxWorkspaceView.reset}
          onError={(err) => toast(errorText(err), true)}
          errorFallback={<LoadFailed />}
          fallback={
            <div className="inbox-ws-empty" role="status">
              <p className="hint">{t('common.loading')}</p>
            </div>
          }
        >
          <LazyInboxWorkspaceView
            projection={inboxV2}
            active={inboxActive}
            isPhone={true}
            singleHostMode={treeTotalHostCount <= 1}
            loaded={inboxSnap.loaded}
            loadError={inboxSnap.loadError}
            onRetryLoad={handleRetryInboxLoad}
            tab={inboxTab}
            onTabChange={setInboxTab}
            filter={inboxFilter}
            onFilterChange={setInboxFilter}
            query={inboxQuery}
            onQueryChange={setInboxQuery}
            snoozedOpen={inboxSnoozedOpen}
            onSnoozedOpenChange={setInboxSnoozedOpen}
            initialScrollTop={inboxScrollTopRef.current}
            onScrollTopChange={handleInboxScrollTopChange}
            autoDrillSeq={inboxAutoDrillSeq}
            onConsumeAutoDrill={handleConsumeInboxAutoDrill}
            openedItemKey={openedInboxItemKey}
            onChangeOpenedItemKey={setOpenedInboxItemKey}
            onPhoneDetailChange={setMobileInboxDetail}
            resolveLiveBinding={resolveInboxLiveBinding}
            onOpenInWorkbench={handleOpenInboxInWorkbench}
            onAskResolved={handleAskResolvedInChat}
          />
        </LazyDialogSlot>
      )
    }
    return desktopTreeBody
  }, [
    stack,
    mobileView,
    inboxV2,
    inboxActive,
    inboxSnap.loaded,
    inboxSnap.loadError,
    handleRetryInboxLoad,
    inboxTab,
    inboxFilter,
    inboxQuery,
    inboxSnoozedOpen,
    handleInboxScrollTopChange,
    inboxAutoDrillSeq,
    handleConsumeInboxAutoDrill,
    treeTotalHostCount,
    openedInboxItemKey,
    resolveInboxLiveBinding,
    handleOpenInboxInWorkbench,
    handleAskResolvedInChat,
    desktopTreeBody,
    toast,
    i18nRev,
  ])
  // Resolve a corrald push notification click (/agents?group=needs&alert_tag=...)
  // once sessions are loaded: jump directly to the matching agent if present,
  // wait for /api/exited-agents or pending herdr summaries before giving up,
  // and show an explicit toast when it has already been handled or is gone.
  useEffect(() => {
    if (!active || !pendingAlertClick || sessions === null) return
    const req = pendingAlertClick
    const now = Date.now()
    if (!alertWaitStartedRef.current || alertWaitStartedRef.current.req !== req) {
      alertWaitStartedRef.current = { req, at: now }
      if (exitedAgentsOn) refreshExitedAgents()
    }
    const startedAt = alertWaitStartedRef.current.at
    const elapsed = now - startedAt
    const timedOut = elapsed >= CORRALD_ALERT_WAIT_TIMEOUT_MS
    const res = evaluateCorraldAlertClick(req, entries, {
      exitedAgentsOn,
      exitedSettled: isExitedAgentsSettled(),
      exitedLoading: isExitedAgentsLoading(),
      sessions,
      timedOut,
    })
    if (res.action === 'wait') {
      const remaining = Math.max(0, CORRALD_ALERT_WAIT_TIMEOUT_MS - elapsed)
      if (res.waitingExited) {
        const timer = setInterval(() => {
          if (!isExitedAgentsLoading() || Date.now() - startedAt >= CORRALD_ALERT_WAIT_TIMEOUT_MS) {
            setAlertWaitTick((n) => n + 1)
          }
        }, CORRALD_ALERT_EXITED_POLL_MS)
        return () => clearInterval(timer)
      }
      const timer = setTimeout(() => {
        setAlertWaitTick((n) => n + 1)
      }, remaining)
      return () => clearTimeout(timer)
    }

    alertWaitStartedRef.current = null
    setPendingAlertClick(null)
    const clearAlertParams = (fallbackEntry?: Entry) => {
      if (!isAgentsWorkbenchPath(location.pathname, getPrefs().defaultHome)) return
      const u = new URL(location.href)
      if (
        !u.searchParams.has('alert_tag') &&
        !u.searchParams.has('alert_title') &&
        !u.searchParams.has('alert_host') &&
        u.searchParams.get('group') !== 'needs'
      ) {
        return
      }
      u.searchParams.delete('alert_tag')
      u.searchParams.delete('alert_title')
      u.searchParams.delete('alert_host')
      if (u.searchParams.get('group') === 'needs') u.searchParams.delete('group')
      const rest = u.searchParams.toString()
      const nextUrl =
        !rest && fallbackEntry && !(stack && screenRef.current === 'list')
          ? chatAddress(fallbackEntry, exitedAgentsOn)
          : u.pathname + (rest ? '?' + rest : '')
      runInternalNav(() => history.replaceState(history.state, '', nextUrl))
    }
    if (res.action === 'open') {
      clearAlertParams(res.entry)
      choose(res.entry, 'tab')
      if (stack) setScreen('chat')
      if (res.alreadyHandled) {
        toast(t('push.alertAlreadyHandled'))
      }
      return
    }
    clearAlertParams(cur)
    toast(t('push.alertTargetGone'), false, {
      label: t('wb.openInbox'),
      run: () => {
        if (stack) {
          setMobileView('inbox')
          setScreen('list')
        } else {
          navigate('/inbox')
        }
      },
    })
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [active, pendingAlertClick, sessions, entries, sidebarRows, stack, exitedAgentsOn, cur, toast, alertWaitTick])
  const focusedRowKnown = !!focusedRow && focusedRow.status !== 'unknown'
  useEffect(() => {
    if (!active || !focusedKey) return setPlacedAs(null)
    if (!focusedRowKnown || !focusedRow) return
    setPlacedAs((p) => {
      if (p && p.key === focusedKey) {
        if (p.as.status === 'done' && focusedRow.status !== 'done' && focusedRow.status !== 'idle') return null
        return p
      }
      return focusedRow.status === 'done' ? { key: focusedKey, as: { status: focusedRow.status, since: focusedRow.since, cmds: focusedRow.cmds } } : null
    })
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [active, focusedKey, focusedRowKnown, focusedRow?.status])

  const broadcastTargets = useMemo((): BroadcastTargetOption[] => {
    if (!broadcastOpen) return []
    const rowByKey = new Map(sidebarRows.map((r) => [r.key, r]))
    return entries.map((e) => {
      const row = rowByKey.get(e.key)
      const kept = e.row?.a.exited || e.s.standalone_exited ? undefined : keptConvoState(e.s.id, e.pane)
      const live = liveAgentsRef.current.get(e.key)?.getLiveState()
      const eligibility = evaluateBroadcastTarget({
        sessionState: e.s.state,
        persistence: e.s.persistence,
        lost: row?.lost ?? e.row?.lost,
        reconnecting: row?.reconnecting ?? e.row?.reconnecting,
        program: row?.program ?? e.row?.a.agent ?? kept?.bind?.agent,
        status: row?.status,
        liveStatus: row?.liveStatus,
        hasRow: !!e.row,
        hasBind: live?.hasBind ?? !!kept?.bind,
        convoAvailable: live?.convoAvailable ?? kept?.available,
        convoReason: live?.convoReason,
        agentStatus: live?.agentStatus ?? kept?.agentStatus,
        waitingFor: live?.waitingFor ?? kept?.waitingFor,
        asking: live?.asking ?? kept?.asking,
        hasHeldPerm: live?.hasHeldPerm,
        blockerReason: live?.blockerReason,
        sending: live?.sending ?? !!sendingBy[e.key],
      })
      const fallbackIdentity: BroadcastTargetIdentity = {
        pane: e.pane ?? e.row?.a.pane_id,
        terminalId: e.row?.a.terminal_id,
        session: e.row?.a.session,
        agent: row?.program ?? e.row?.a.agent,
      }
      return {
        key: e.key,
        title: row?.title ?? e.row?.a.agent ?? e.s.host_name,
        where: row?.where ?? '',
        program: row?.program ?? e.row?.a.agent ?? kept?.bind?.agent,
        mux: sessionMuxKind(e.s),
        identity: broadcastIdentityFromBind(live?.bind ?? kept?.bind, fallbackIdentity),
        eligibility,
      }
    })
  }, [broadcastOpen, entries, sidebarRows, sendingBy, keptConvoVer])

  const pinBroadcastTarget = async (
    key: string,
    initial?: BroadcastTargetIdentity,
  ): Promise<BroadcastTargetIdentity | null> => {
    const entry = entries.find((e) => e.key === key)
    if (!entry || entry.row?.a.exited || entry.s.standalone_exited) return null
    const live = liveAgentsRef.current.get(key)?.getLiveState()
    const kept = keptConvoState(entry.s.id, entry.pane)
    const rowFallback: BroadcastTargetIdentity = {
      pane: entry.pane ?? entry.row?.a.pane_id,
      terminalId: entry.row?.a.terminal_id,
      session: entry.row?.a.session,
      agent: entry.row?.a.agent,
    }
    const existing = broadcastIdentityFromBind(live?.bind ?? kept?.bind, rowFallback)
    if (broadcastIdentityHasProcess(existing)) {
      return broadcastIdentityMatches(initial, existing) ? existing! : null
    }
    const account = authGen()
    try {
      const fetched = await fetchConversationBind(entry.s.id, entry.pane)
      if (authGen() !== account) return null
      if (!fetched.bind) return null
      const resolved = broadcastIdentityFromBind(fetched.bind, rowFallback)
      if (!broadcastIdentityMatches(initial, resolved)) return null
      return resolved ?? null
    } catch {
      return initial ?? null
    }
  }

  const sendBroadcastOne = async (
    key: string,
    rawText: string,
    pinnedIdentity?: BroadcastTargetIdentity,
  ): Promise<ConversationSendOutcome> => {
    const entry = entries.find((e) => e.key === key)
    if (!entry || entry.row?.a.exited || entry.s.standalone_exited) return { ok: false, status: 'rejected', error: t('broadcast.reason.offline') }
    const row = sidebarRows.find((r) => r.key === key)
    const liveHandle = liveAgentsRef.current.get(key)
    const kept = keptConvoState(entry.s.id, entry.pane)
    const live = liveHandle?.getLiveState()
    const currentRowIdentity: BroadcastTargetIdentity | undefined = entry.row
      ? {
          pane: entry.pane ?? entry.row.a.pane_id,
          terminalId: entry.row.a.terminal_id,
          session: entry.row.a.session,
          agent: row?.program ?? entry.row.a.agent,
        }
      : undefined
    if (
      pinnedIdentity &&
      currentRowIdentity &&
      !broadcastIdentityMatches(
        {
          pane: pinnedIdentity.pane,
          terminalId: pinnedIdentity.terminalId,
          agent: pinnedIdentity.agent,
          session: currentRowIdentity.session ? pinnedIdentity.session : undefined,
        },
        currentRowIdentity,
      )
    ) {
      return { ok: false, status: 'skipped', error: t('broadcast.skippedAgentChanged') }
    }
    const preCheck = evaluateBroadcastTarget({
      sessionState: entry.s.state,
      persistence: entry.s.persistence,
      lost: row?.lost ?? entry.row?.lost,
      reconnecting: row?.reconnecting ?? entry.row?.reconnecting,
      program: row?.program ?? entry.row?.a.agent ?? kept?.bind?.agent,
      status: row?.status,
      liveStatus: row?.liveStatus,
      hasRow: !!entry.row,
      hasBind: live?.hasBind ?? !!kept?.bind,
      convoAvailable: live?.convoAvailable ?? kept?.available,
      convoReason: live?.convoReason,
      agentStatus: live?.agentStatus ?? kept?.agentStatus,
      waitingFor: live?.waitingFor ?? kept?.waitingFor,
      asking: live?.asking ?? kept?.asking,
      hasHeldPerm: live?.hasHeldPerm,
      blockerReason: live?.blockerReason,
      sending: live?.sending ?? !!sendingBy[key],
    })
    if (!preCheck.eligible) {
      return { ok: false, status: 'rejected', error: t(broadcastIneligibleI18nKey(preCheck.reason) as I18nKey) }
    }
    if (liveHandle) {
      return liveHandle.sendDirect(rawText, { expectedIdentity: pinnedIdentity, queueIfBusy: true })
    }
    // Unmounted agent: resolve live bind, verify against pinned confirmation identity, and send with pinned identity.
    const account = authGen()
    setSendingBy((all) => ({ ...all, [key]: true }))
    try {
      const fetched = await fetchConversationBind(entry.s.id, entry.pane)
      if (authGen() !== account) return { ok: false, status: 'rejected', error: t('broadcast.sendFailed') }
      const b = fetched.bind
      if (pinnedIdentity && !b && fetched.reason === 'no_agent') {
        readSessionsNow()
        return { ok: false, status: 'skipped', error: t('broadcast.skippedAgentChanged') }
      }
      const pinnedBind = b
        ? pinBroadcastBind(pinnedIdentity, b, { terminalId: entry.row?.a.terminal_id })
        : null
      if (b && !pinnedBind) {
        readSessionsNow()
        return { ok: false, status: 'skipped', error: t('broadcast.skippedAgentChanged') }
      }
      const postCheck = evaluateBroadcastTarget({
        sessionState: entry.s.state,
        persistence: entry.s.persistence,
        lost: row?.lost ?? entry.row?.lost,
        reconnecting: row?.reconnecting ?? entry.row?.reconnecting,
        program: pinnedBind?.agent ?? row?.program ?? entry.row?.a.agent,
        status: row?.status,
        liveStatus: row?.liveStatus,
        hasRow: !!entry.row,
        hasBind: !!pinnedBind,
        convoAvailable: fetched.available,
        convoReason: fetched.reason,
        agentStatus: fetched.agentStatus,
        waitingFor: fetched.waitingFor,
        asking: fetched.asking,
      })
      if (!postCheck.eligible || !pinnedBind) {
        const reasonKey = !postCheck.eligible
          ? broadcastIneligibleI18nKey(postCheck.reason)
          : fetched.reason === 'no_agent'
            ? 'broadcast.reason.noAgent'
            : 'broadcast.reason.noInput'
        return { ok: false, status: 'rejected', error: t(reasonKey as I18nKey) }
      }
      const prepared = prepareConversationSendText({ rawText, hostId: entry.s.host_id, agent: pinnedBind.agent })
      if (!prepared.ok) return { ok: false, status: 'rejected', error: prepared.message }
      const isBusy = postCheck.busy
      const bKey = `${pinnedBind.pane} ${pinnedBind.pid} ${pinnedBind.start} ${pinnedBind.session}`
      const id = Date.now() * 100 + (++broadcastSentN.current % 100)
      const at = Date.now()
      const setTargetSent = (f: (ps: Sent[]) => Sent[]) =>
        setSentBy((all) => ({ ...all, [key]: f(all[key] ?? []) }))
      const mark = (extra: Partial<Sent>) =>
        setTargetSent((ps) => ps.map((p) => (p.id === id ? { ...p, ...extra } : p)))
      const drop = () => setTargetSent((ps) => ps.filter((p) => p.id !== id))
      setTargetSent((ps) =>
        appendPendingSent(ps, {
          id,
          text: prepared.text,
          shown: prepared.shown,
          beforeQueued: queueRows(fetched.queued).map((q) => q.key),
          state: 'sending' as const,
          bind: bKey,
          after: fetched.lastSeq,
          afterTs: fetched.lastTs,
          gen: fetched.gen,
          at,
          idleSinceMs: isBusy ? undefined : at,
          sinceAt: entry.row && !entry.row.lost ? entry.row.a.since : undefined,
        }),
      )
      try {
        const r = await postConversationSend({
          sessionId: entry.s.id,
          bind: pinnedBind,
          text: prepared.text,
          queueIfBusy: true,
          timeoutMs: SEND_MS,
        })
        if (authGen() !== account) {
          drop()
          return { ok: false, status: 'rejected', error: t('broadcast.sendFailed') }
        }
        const codexQueued = pinnedBind.agent === 'codex' && !!r?.queued
        const isSteering = isBusy && !codexQueued && pinnedBind.agent === 'codex'
        const isQueuedAfter = isBusy && !codexQueued && !isSteering
        mark({
          state: 'waiting',
          ...(codexQueued ? { queued: true } : {}),
          ...(isQueuedAfter ? { queuedAfterTurn: true } : {}),
          ...(isSteering ? { steeringTurn: true } : {}),
        })
        const wasQueued = pinnedBind.agent === 'codex' ? codexQueued : isBusy
        return { ok: true, status: wasQueued ? 'queued' : 'sent', inBox: r?.in_box }
      } catch (e) {
        if (authGen() !== account) {
          drop()
          return { ok: false, status: 'rejected', error: t('broadcast.sendFailed') }
        }
        if (e instanceof ApiError && e.code === 'agent_changed') {
          drop()
          readSessionsNow()
          return { ok: false, status: 'skipped', error: t('broadcast.skippedAgentChanged') }
        }
        const classified = classifyConversationSendError(e, { agent: pinnedBind.agent, session: pinnedBind.session })
        if (isCorraldUnknownResult(e)) {
          mark({ state: 'waiting', unknownResult: true })
        } else if (classified.uncertain) {
          mark({ state: 'waiting' })
        } else {
          drop()
        }
        if (e instanceof ApiError && isPaneOwnershipErrorCode(e.code)) {
          readSessionsNow()
        }
        return { ok: false, status: 'rejected', error: classified.message, uncertain: classified.uncertain }
      }
    } catch (e) {
      return { ok: false, status: 'rejected', error: errorText(e) }
    } finally {
      setSendingBy((all) => ({ ...all, [key]: false }))
    }
  }

  const protectedSlotIdsRef = useRef(new Set<string>())
  const [, bumpUploadEvict] = useReducer((x: number) => x + 1, 0)
  const handleTabUploadingChange = useCallback((protectId: string, protectedNow: boolean) => {
    const set = protectedSlotIdsRef.current
    const had = set.has(protectId)
    if (protectedNow === had) return
    if (protectedNow) {
      set.add(protectId)
    } else {
      set.delete(protectId)
      if (drawn.current.size > DRAWN_MAX) bumpUploadEvict()
    }
  }, [])
  // Sync secondary split worker auto-close state machine with live status & input blockers.
  useEffect(() => {
    if (!isSplitVisible || visibleGroups.length !== 2) return
    const primaryGroup = visibleGroups[0]
    const secondaryGroup = visibleGroups[1]
    const primaryFront = primaryGroup.tabs.find((x) => x.id === primaryGroup.front)
    const secondaryFront = secondaryGroup.tabs.find((x) => x.id === secondaryGroup.front)
    if (!primaryFront || !secondaryFront) return
    const secEntry = entries.find((e) => e.key === secondaryFront.key)
    const reconciledSync = reconcileWorkerLifecycleStatus(
      liveStatuses[secondaryFront.key]?.agentStatus,
      secEntry?.row?.status,
      Boolean(secEntry),
    )
    const lost = Boolean(!secEntry || secEntry.row?.lost || secEntry.row?.reconnecting || secEntry.s.state === 'reconnecting')
    const blockedInput = Boolean(workerBlockedTabs[secondaryFront.id]) || lost
    setWorkerSplitState((prev) =>
      syncWorkerSplitStatus(prev, {
        identity: {
          tabId: secondaryFront.id,
          groupId: secondaryGroup.id,
          childKey: secondaryFront.key,
          parentKey: primaryFront.key,
        },
        status: reconciledSync,
        isBlockedOnInput: blockedInput,
        nowMs: Date.now(),
      }),
    )
  }, [isSplitVisible, visibleGroups, entries, liveStatuses, workerBlockedTabs])

  // Lightweight 1s timer running ONLY while an active secondary split countdown
  // is armed and the page is visible. Re-validates workspace state AND live child
  // status synchronously right before commit (P1-4), calling frontend closeTabs only.
  const activeSecondaryCountdown = (() => {
    if (!active || !isSplitVisible || visibleGroups.length !== 2) return null
    const g1 = visibleGroups[1]
    const secFront = g1.tabs.find((x) => x.id === g1.front)
    if (!secFront) return null
    const entry = getWorkerSplitEntry(workerSplitState, secFront.id, secFront.key)
    if (!entry || !entry.autoCloseEligible || !entry.observedActive || entry.keptOpen || entry.deadlineMs === null) {
      return null
    }
    const secEntry = entries.find((e) => e.key === secFront.key)
    const lost = Boolean(!secEntry || secEntry.row?.lost || secEntry.row?.reconnecting || secEntry.s.state === 'reconnecting')
    if (workerBlockedTabs[secFront.id] || lost) return null
    return entry
  })()
  const activeCountdownKey = activeSecondaryCountdown
    ? `${activeSecondaryCountdown.identity.tabId}\0${activeSecondaryCountdown.identity.childKey}\0${activeSecondaryCountdown.deadlineMs}`
    : ''
  const closeTabsRef = useRef(closeTabs)
  closeTabsRef.current = closeTabs
  useEffect(() => {
    if (!activeCountdownKey) return
    const checkTick = () => {
      if (typeof document !== 'undefined' && document.hidden) return
      const now = Date.now()
      setWorkerNowMs(now)
      const ws = workspaceRef.current
      const vis = getVisibleGroups(ws, canSplit)
      if (vis.length !== 2) return
      const secFront = vis[1].tabs.find((x) => x.id === vis[1].front)
      if (!secFront) return
      const entry = getWorkerSplitEntry(workerSplitStateRef.current, secFront.id, secFront.key)
      if (!entry || entry.deadlineMs === null || now < entry.deadlineMs) return
      const secEntry = entriesRef.current.find((e) => e.key === secFront.key)
      const reconciledCommit = reconcileWorkerLifecycleStatus(
        liveStatusesRef.current[secFront.key]?.agentStatus,
        secEntry?.row?.status,
        Boolean(secEntry),
      )
      const lost = Boolean(!secEntry || secEntry.row?.lost || secEntry.row?.reconnecting || secEntry.s.state === 'reconnecting')
      const isBlockedOnInput = Boolean(workerBlockedTabsRef.current[secFront.id]) || lost
      // If child resumed working/blocked or became unknown before the status-sync effect ran,
      // immediately suspend instead of closing (P1-4).
      if (!isSettledWorkerStatus(reconciledCommit)) {
        const primaryFront = vis[0].tabs.find((x) => x.id === vis[0].front)
        setWorkerSplitState((prev) =>
          syncWorkerSplitStatus(prev, {
            identity: {
              tabId: secFront.id,
              groupId: vis[1].id,
              childKey: secFront.key,
              parentKey: primaryFront?.key ?? entry.identity.parentKey,
            },
            status: reconciledCommit,
            isBlockedOnInput,
            nowMs: now,
          }),
        )
        return
      }
      const snapshot: WorkerSplitWorkspaceSnapshot = {
        visibleGroups: vis.map((vg) => ({
          id: vg.id,
          frontTabId: vg.front,
          tabs: vg.tabs.map((t) => ({ id: t.id, key: t.key })),
        })),
        primaryGroupId: vis[0].id,
        isBlockedOnInput,
        currentChildStatus: reconciledCommit,
      }
      if (workbenchActiveRef.current && shouldCommitWorkerSplitClose(entry, snapshot, now)) {
        setWorkerSplitState((prev) => removeWorkerSplitEntry(prev, entry.identity.tabId, entry.identity.childKey))
        closeTabsRef.current(new Set([entry.identity.tabId]))
      }
    }
    checkTick()
    const timer = window.setInterval(checkTick, 1000)
    const onVis = () => {
      if (!document.hidden) checkTick()
    }
    document.addEventListener('visibilitychange', onVis)
    return () => {
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', onVis)
    }
  }, [activeCountdownKey, canSplit])
  const renderGroupContent = (g: AgentTabGroup<AgentTab>, gEntry: Entry | undefined, gFrontTab: AgentTab | undefined, viewSlotId?: string): ReactNode => {
    const isFocused = g.id === focusedGroup.id
    const ownsSidebar = g.id === sidebarOwnerGroupId
    const gView = gFrontTab ? tabViewById.get(gFrontTab.id) : undefined
    if (!stack && gFrontTab && isDraftTabKey(gFrontTab.key)) {
      let draftEntry = draftMapRef.current.get(gFrontTab.key)
      if (!draftEntry) {
        draftEntry = { snap: createFreshDraftState() }
        draftMapRef.current.set(gFrontTab.key, draftEntry)
      }
      const ask = draftEntry.ask
      const tabIdToClose = gFrontTab.id
      const tabKey = gFrontTab.key
      return (
        <LazyDialogSlot
          reset={NewAgentDraftPane.reset}
          fallback={
            <div className="new-agent-draft-loading" role="status" aria-live="polite">
              <p className="hint">{t('common.loading')}</p>
            </div>
          }
          onError={(err) => {
            toast(errorText(err), true)
            if (!workbenchActiveRef.current) {
              deferredCloseTabsRef.current.add(tabIdToClose)
            } else {
              closeTabs(new Set([tabIdToClose]))
            }
          }}
        >
          <NewAgentDraftPane
            key={tabKey}
            initialDraft={draftEntry.snap}
            onDraftChange={(nextSnap) => {
              const curRec = draftMapRef.current.get(tabKey)
              const prevDirty = hasUnsavedDraftContent(curRec?.snap)
              const nextDirty = hasUnsavedDraftContent(nextSnap)
              const prevSub = hasSubstantialDraftInput(curRec?.snap)
              const nextSub = hasSubstantialDraftInput(nextSnap)
              if (curRec) curRec.snap = nextSnap
              else draftMapRef.current.set(tabKey, { snap: nextSnap })
              if (prevDirty !== nextDirty) setDraftDirtyEpoch((n) => n + 1)
              else if (prevSub !== nextSub) setDraftDirtyEpoch((n) => n + 1)
              writeCurrentWindowDraftTabs(user, workspaceRef.current, collectDraftTabForms(workspaceRef.current))
            }}
            sessions={sessions ?? []}
            sessionsLoaded={sessions !== null}
            initialHosts={emptyHosts.length > 0 ? emptyHosts : readCachedHosts()}
            onHostsLoaded={noteCachedHosts}
            currentSessionId={draftEntry.originSessionId ?? focusedEntry?.s.id ?? cur?.s.id ?? lastCur.current?.s.id}
            currentDir={ask?.skipCurrentDir ? undefined : (draftEntry.originDir ?? currentConvoDir ?? lastCur.current?.row?.a.cwd)}
            initialHostId={ask?.hostId}
            initialHostName={ask?.hostName}
            initialSessionId={ask?.sessionId}
            terminalSessionId={ask?.terminalSessionId}
            initialDir={ask?.dir}
            initialKind={ask?.kind}
            initialTab={ask?.initialTab}
            initialResumeQuery={ask?.initialResumeQuery}
            initialAgyTransport={ask?.agyTransport}
            lockHost={ask?.lockHost}
            onDone={(s, pane, first, p, meta) => {
              started(s, pane, first, p, { ...meta, originFocusedKey: tabKey, originOnPhoneList: false })
              if (!workbenchActiveRef.current) {
                deferredCloseTabsRef.current.add(tabIdToClose)
              } else {
                closeTabs(new Set([tabIdToClose]))
              }
            }}
            onOpen={(s, pane) => {
              choose({ s, pane, key: agentKey(s, pane) }, 'tab')
              closeTabs(new Set([tabIdToClose]))
            }}
            onSessionCreated={() => {
              void readSessionsNow()
            }}
            onViewList={() => {
              closeTabs(new Set([tabIdToClose]))
              void readSessionsNow()
              showConvoSidebar()
            }}
            onInstallHerdr={(host) => {
              setInstallHerdrHost(host)
            }}
            onClose={() => closeTabs(new Set([tabIdToClose]))}
          />
        </LazyDialogSlot>
      )
    }
    if (
      shouldRenderMobilePhoneList({
        stack,
        screen,
        sessionsLoaded: sessions !== null,
        entryCount: displayEntries.length,
        coldStartOnboardingHold: isFocused && coldStartOnboardingHold,
        mobileView,
      })
    ) {
      return (
        <PhoneList
          entries={displayEntries}
          all={sessions ?? EMPTY_SESSIONS}
          query={sideQuery}
          onQuery={setSideQuery}
          onPick={choose}
          menuOf={(e) => (sidebarRowMenuRef.current ? sidebarRowMenuRef.current(e) : fallbackRowMenuRef.current(e))}
          viewSwitcher={sidebarViewSwitcher}
          customListBody={sidebarCustomBody}
          viewKey={mobileView}
        />
      )
    }
    const gSession = isFocused ? pickedSession : gFrontTab ? sessionById.get(gFrontTab.s) : undefined
    const gClosedLocally = isFocused ? !!pick && gone.has(keyOf(pick) ?? '') : !!gFrontTab && gone.has(gFrontTab.key)
    const missingKind = classifyMissingAgentView({
      sessionsLoaded: sessions !== null,
      initialFailed: failed,
      stack,
      screen,
      isFocused,
      hasEntry: !!gEntry,
      hasPick: !!pick,
      hasFrontTab: !!gFrontTab,
      hadTabs: hadTabs.current,
      hasAnyEntries: displayEntries.length > 0,
      pickedSessionState: gSession?.state,
      pickedSessionSummaryMissing: gSession ? summaryMissing(gSession) : undefined,
      waiting,
      holding,
      gaveUp,
      closedLocally: gClosedLocally,
      nonFocusedEnded: !!gView?.ended,
      explicitMissing: isFocused && !!pick?.explicit && unresolved,
    })
    const backToPhoneList = () => {
      if (gFrontTab) closeTabs(new Set([gFrontTab.id]))
      setPick(null)
      pickKey.current = null
      setScreen('list')
      runInternalNav(() => navigate('/agents', true))
    }
    const backToAgentsList = () => {
      if (stack) {
        setPick(null)
        pickKey.current = null
        setScreen('list')
        runInternalNav(() => navigate('/agents', true))
        return
      }
      const f = getFocusedTab(workspaceRef.current)
      if (f) {
        syncPickToTab(f)
      } else {
        setPick(null)
        pickKey.current = null
        runInternalNav(() => navigate('/agents', true))
      }
      const wbLayoutW = rootRef.current?.querySelector<HTMLElement>('.wb-agent-layout')?.clientWidth ?? (wbOn ? window.innerWidth - 48 : window.innerWidth)
      if (wbLayoutW >= 900) {
        writeConvoSideFolded(false)
        requestAnimationFrame(() => {
          rootRef.current?.querySelector<HTMLElement>('.convo-side .convo-list-row, .convo-side .list-search input')?.focus()
        })
      } else if (wbOn) {
        setWbSideDrawerOpen(true)
      } else {
        requestAnimationFrame(() => {
          window.dispatchEvent(new Event(OPEN_PICKER))
        })
      }
    }
    if (missingKind === 'session_gone') {
      return (
        <div className="agents-chat-empty" role="status" data-missing="session-gone">
          <p>{t('agents.sessionGone')}</p>
          <div className="agents-chat-empty-acts">
            <button type="button" className="btn btn-primary" onClick={backToAgentsList}>
              {t('agents.backToList')}
            </button>
          </div>
        </div>
      )
    }
    if (missingKind === 'initial_failed') {
      return (
        <div className="agents-chat-empty">
          <p>{t('agents.loadFailed')}</p>
          <div className="agents-chat-empty-acts">
            <button type="button" className="btn btn-primary" onClick={() => readSessionsNow()}>
              {t('common.retry')}
            </button>
          </div>
        </div>
      )
    }
    const dismissMissingBtn = (cls: string) =>
      stack ? (
        <button type="button" className={cls} onClick={backToPhoneList}>
          {t('agents.backToList')}
        </button>
      ) : gFrontTab ? (
        <button type="button" className={cls} onClick={() => closeTabs(new Set([gFrontTab.id]))}>
          {t('agentTabs.close')}
        </button>
      ) : null
    if (missingKind === 'reconnecting') {
      const reconnectSid = isFocused ? pick?.s : gFrontTab?.s
      return (
        <div className="agents-chat-empty">
          <p>{t('agents.reconnectingRestoring')}</p>
          <div className="agents-chat-empty-acts">
            {reconnectSid && (
              <button
                type="button"
                className="btn btn-primary"
                onClick={() =>
                  void api('POST', `/api/sessions/${reconnectSid}/reconnect`)
                    .then(() => readSessionsNow())
                    .catch((e) => toast(errorText(e), true))
                }
              >
                {t('term.retryNow')}
              </button>
            )}
            {dismissMissingBtn('btn btn-ghost')}
          </div>
        </div>
      )
    }
    if (missingKind === 'not_back_yet') {
      return (
        <div className="agents-chat-empty">
          <p>{t('agents.notBackYet')}</p>
          <div className="agents-chat-empty-acts">
            <button type="button" className="btn btn-primary" onClick={() => readSessionsNow()}>
              {t('agents.refreshStatus')}
            </button>
            {dismissMissingBtn('btn btn-ghost')}
          </div>
        </div>
      )
    }
    if (missingKind === 'ended') {
      return (
        <div className="agents-chat-empty">
          <p>{t(stack ? 'agents.phoneEnded' : 'agentTabs.endedShort')}</p>
          <div className="agents-chat-empty-acts">
            {dismissMissingBtn('btn btn-primary')}
          </div>
        </div>
      )
    }
    if (missingKind === 'empty_tabs') {
      if (!(isFocused && coldStartOnboardingHold)) {
        const wbSessions = sessions !== null ? filterWorkbenchSessions(sessions) : null
        const canNew = wbSessions !== null && canCreateAgentInSessions(wbSessions)
        return (
          <div className="agents-chat-empty is-empty-card">
            <div className="agents-empty-card-wrap">
              <div className="agents-empty-perch" aria-hidden="true">
                <CorralMascot variant="perch" mood="resting" height={48} />
              </div>
              <div className="agents-empty-card">
                <p>{t('agentTabs.emptyNote')}</p>
                {(canNew || !fallbackSideShown) && (
                  <div className="agents-chat-empty-acts">
                    {canNew && (
                      <button type="button" className="btn btn-primary" onClick={() => openDraftTab(g.id)}>
                        {t('workbench.coldStart.newConvo')}
                      </button>
                    )}
                    {!fallbackSideShown && (
                      <button
                        type="button"
                        className="btn btn-ghost"
                        onClick={() => {
                          const wbLayoutW = rootRef.current?.querySelector<HTMLElement>('.wb-agent-layout')?.clientWidth ?? (wbOn ? window.innerWidth - 48 : window.innerWidth)
                          if (wbLayoutW >= 900) {
                            writeConvoSideFolded(false)
                          } else if (wbOn) {
                            setWbSideDrawerOpen(true)
                          } else {
                            window.dispatchEvent(new Event(OPEN_PICKER))
                          }
                        }}
                      >
                        {t('convo.openSide')}
                      </button>
                    )}
                  </div>
                )}
              </div>
            </div>
          </div>
        )
      }
    }
    const holdColdStart = isFocused && coldStartOnboardingHold
    if (holdColdStart || !gEntry || (stack && screen === 'list')) {
      const held = missingKind === 'holding'
      const wbSessions = sessions !== null ? filterWorkbenchSessions(sessions) : null
      const emptyKind = wbSessions !== null ? classifyAgentsEmptyState(wbSessions) : 'none'
      const canNew = wbSessions !== null && canCreateAgentInSessions(wbSessions)
      const coldStart =
        sessions !== null && missingKind === 'empty_sessions' && isFocused
          ? classifyWorkbenchColdStart({
              hosts: emptyHostsLoaded ? emptyHosts : null,
              gatewayHerdrAvailable,
            })
          : null
      const coldStartMode: 'no_hosts' | 'needs_host_repair' | null = holdColdStart
        ? 'no_hosts'
        : coldStart && (coldStart.kind === 'no_hosts' || coldStart.kind === 'needs_host_repair')
          ? coldStart.kind
          : null
      if (coldStartMode) {
        const renderAuthGen = authGen()
        return (
          <div className="agents-chat-empty is-cold-start">
            <LazyDialogSlot
              fallback={<p className="loading">{t('common.loading')}</p>}
              reset={ColdStartHostCard.reset}
              onError={(err) => toast(errorText(err), true)}
            >
              <ColdStartHostCard
                mode={coldStartMode}
                unreadyHosts={!holdColdStart && coldStartMode === 'needs_host_repair' ? emptyHosts : undefined}
                corraldStep={coldStartCorraldStep}
                onCorraldStepChange={handleColdStartCorraldStepChange}
                onOnboardingHoldChange={setColdStartSavingHold}
                onConnected={(created) => {
                  if (authGen() !== renderAuthGen) return
                  setColdStartSavingHold(false)
                  setActiveColdStartCorraldStep(userKey, null)
                  setColdStartCorraldStep(null)
                  setEmptyHosts((prev) => (prev.some((h) => h.id === created.id) ? prev : [...prev, created]))
                  setEmptyHostsLoaded(true)
                  noteCachedHosts([...emptyHosts, created])
                  void readSessionsNow()
                }}
              />
            </LazyDialogSlot>
          </div>
        )
      }
      const emptyPlan =
        wbSessions !== null
          ? resolveAgentsEmptyPlan({
              hosts: emptyHostsLoaded ? emptyHosts : null,
              sessions: wbSessions,
              gatewayHerdrAvailable,
            })
          : null
      const emptyMessageText =
        missingKind === 'initial_loading' || missingKind === 'waiting'
          ? t('common.loading')
          : held
            ? t('agents.holding')
            : emptyPlan
              ? t(emptyPlan.messageKey, emptyPlan.hostName ? { host: emptyPlan.hostName } : undefined)
              : t(agentsEmptyMessageKey(emptyKind))
      const emptyDiagHint =
        sessions !== null && missingKind === 'empty_sessions' && isFocused && emptyPlan?.step !== 'add_host'
          ? pickAgentsEmptyDiagHint(sessions, emptyHosts)
          : null
      const emptyDiagIssueKey = emptyDiagHint?.issue ? diagIssueKey(emptyDiagHint.issue.code) : ''
      const emptyDiagIssueText =
        emptyDiagHint?.issue && hasKey(emptyDiagIssueKey)
          ? t(emptyDiagIssueKey as I18nKey, emptyDiagHint.issue.params)
          : ''
      const showAddFirstHost = emptyPlan?.step === 'add_host'
      const showOpenTmux = emptyPlan?.step === 'open_tmux' && !!emptyPlan.hostId
      const showOpenReadiness = emptyPlan?.step === 'open_readiness' && !!emptyPlan.hostId
      const readyForDraft = coldStart?.kind === 'ready_for_draft'
      const showInstallHerdr =
        !canNew &&
        !readyForDraft &&
        !showAddFirstHost &&
        !showOpenTmux &&
        !showOpenReadiness &&
        coldStart?.kind === 'needs_mux_install' &&
        coldStart.canInstallHerdr &&
        !!installHerdrTarget
      const hasPrimaryCta =
        canNew ||
        readyForDraft ||
        showAddFirstHost ||
        showOpenTmux ||
        showOpenReadiness ||
        (emptyKind === 'plain_only' && !plainOnlyNeedsMuxInstall(sessions, emptyHosts)) ||
        (emptyKind === 'none' && herdrReadyHosts.length > 0) ||
        showInstallHerdr
      const showMobileInboxSwitcher = shouldShowMobileEmptyInboxSwitcher({
        stack,
        screen,
        coldStartMode: false,
        pendingTotal: inboxV2.pendingTotal,
        deliveriesCount: inboxSnap.deliveries.length,
      })
      const wrapEmptyForPhone = (node: ReactNode) =>
        showMobileInboxSwitcher ? (
          <>
            {sidebarViewSwitcher}
            <div className="agents-phone-empty-body">{node}</div>
          </>
        ) : (
          node
        )
      const isQuietEmptySessions = sessions !== null && missingKind === 'empty_sessions'
      if (!isQuietEmptySessions) {
        return wrapEmptyForPhone(
          <div className="agents-chat-empty">
            <p>{emptyMessageText}</p>
            {sessions !== null && held && (
              <button type="button" className="btn btn-ghost" onClick={() => setGaveUp(true)}>
                {t('agents.holdStop')}
              </button>
            )}
          </div>,
        )
      }
      return wrapEmptyForPhone(
        <div className="agents-chat-empty is-empty-card">
          <div className="agents-empty-card-wrap">
            <div className="agents-empty-perch" aria-hidden="true">
              <CorralMascot variant="perch" mood="resting" height={48} />
            </div>
            <div className="agents-empty-card">
              <p>{emptyMessageText}</p>
              {discoveredShellCount > 0 && (
                <p className="agents-diag-hint">
                  <span>{t('workbench.coldStart.divertedShells', { n: discoveredShellCount })}</span>
                  <AppLink className="agents-diag-link" href="/t">
                    {t('workbench.coldStart.openTerminals')}
                  </AppLink>
                </p>
              )}
              {emptyDiagHint && (
                <p className="agents-diag-hint">
                  <span>
                    {emptyDiagIssueText
                      ? t('hostDiag.emptyWithIssue', { host: emptyDiagHint.hostName, issue: emptyDiagIssueText })
                      : t('hostDiag.emptyFallback')}
                  </span>
                  <AppLink className="agents-diag-link" href={hostDiagnosticsHref(emptyDiagHint.hostId)}>
                    {emptyDiagIssueText ? t('hostDiag.viewLink') : t('hostDiag.viewHostLink', { host: emptyDiagHint.hostName })}
                  </AppLink>
                </p>
              )}
              {isFocused && (
                <div className="agents-chat-empty-acts">
                  {showAddFirstHost && (
                    <button type="button" className="btn btn-primary" onClick={() => navigate('/hosts/new?from=workbench')}>
                      {t('hosts.addFirst')}
                    </button>
                  )}
                  {(canNew || readyForDraft) && (
                    <button type="button" className="btn btn-primary" onClick={() => openDraftTab(g.id)}>
                      {t('workbench.coldStart.newConvo')}
                    </button>
                  )}
                  {emptyKind === 'plain_only' && !plainOnlyNeedsMuxInstall(sessions, emptyHosts) && (
                    <button type="button" className="btn btn-primary" disabled={reopening || reopenConnect.busyHost !== null} onClick={() => void reopenPlainHost()}>
                      {t('agents.reopenMux')}
                    </button>
                  )}
                  {!canNew && !readyForDraft && emptyKind === 'none' && herdrReadyHosts.length > 0 && (
                    <button
                      type="button"
                      className="btn btn-primary"
                      disabled={reopening || reopenConnect.busyHost !== null}
                      onClick={() => openHerdrOnReadyHost()}
                    >
                      {t('agents.openHerdr')}
                    </button>
                  )}
                  {!readyForDraft && showOpenTmux && (
                    <button
                      type="button"
                      className="btn btn-primary"
                      disabled={reopening || reopenConnect.busyHost !== null}
                      onClick={() => void connectHostById(emptyPlan.hostId!, 'tmux')}
                    >
                      {t('agents.openTmux')}
                    </button>
                  )}
                  {showOpenReadiness && (
                    <button
                      type="button"
                      className="btn btn-primary"
                      onClick={() => navigate(`/hosts/${emptyPlan.hostId}/diagnostics`)}
                    >
                      {t('agents.openReadiness')}
                    </button>
                  )}
                  {showInstallHerdr && (
                    <button
                      type="button"
                      className={emptyKind === 'plain_only' && !plainOnlyNeedsMuxInstall(sessions, emptyHosts) ? 'btn' : 'btn btn-primary'}
                      onClick={() => setInstallHerdrHost(installHerdrTarget)}
                    >
                      {t('agents.installHerdr')}
                    </button>
                  )}
                  <button
                    type="button"
                    className={hasPrimaryCta ? 'btn btn-ghost' : 'btn btn-primary'}
                    onClick={() => navigate('/hosts')}
                  >
                    {t('agents.toHosts')}
                  </button>
                </div>
              )}
            </div>
          </div>
        </div>,
      )
    }
    const k = gEntry.key
    const identKey = viewSlotId ?? g.id
    const ident = nextViewIdentity(viewIdentity.current.get(identKey), gEntry.s.id, gEntry.pane, k)
    viewIdentity.current.set(identKey, ident)
    const siblingGroup = isSplitVisible ? visibleGroups.find((x) => x.id !== g.id) : undefined
    const siblingEntry = siblingGroup ? groupEntries.get(siblingGroup.id) : undefined
    const siblingFrontTab = siblingGroup?.tabs.find((x) => x.id === siblingGroup.front)
    const chatTabId = !stack && gFrontTab && gEntry ? (g.tabs.find((x) => x.key === gEntry.key)?.id ?? gFrontTab.id) : gFrontTab?.id
    const chatProtectId = viewSlotId ?? chatTabId
    const isSecondaryWorkerGroup = isSplitVisible && visibleGroups.length === 2 && visibleGroups[1]?.id === g.id
    const secondaryWorkerEntry =
      isSecondaryWorkerGroup && chatTabId ? getWorkerSplitEntry(workerSplitState, chatTabId, gEntry.key) : null
    const secondaryLost = Boolean(gEntry.row?.lost || gEntry.row?.reconnecting || gEntry.s.state === 'reconnecting')
    const secondaryBlockedInput = Boolean((chatTabId && workerBlockedTabs[chatTabId]) || secondaryLost)
    const workerBannerView = secondaryWorkerEntry
      ? getWorkerSplitBannerView(secondaryWorkerEntry, workerNowMs, secondaryBlockedInput)
      : null
    const workerAutoCloseBanner =
      workerBannerView && secondaryWorkerEntry ? (
        <LazyDialogSlot reset={WorkerAutoCloseBanner.reset} fallback={null}>
          <WorkerAutoCloseBanner
            mode={workerBannerView.mode}
            remainingMs={workerBannerView.remainingMs}
            onKeepOpen={() => setWorkerSplitState((prev) => keepWorkerSplitOpen(prev, secondaryWorkerEntry.identity))}
            onCloseNow={() => {
              setWorkerSplitState((prev) =>
                removeWorkerSplitEntry(prev, secondaryWorkerEntry.identity.tabId, secondaryWorkerEntry.identity.childKey),
              )
              closeTabs(new Set([secondaryWorkerEntry.identity.tabId]))
            }}
          />
        </LazyDialogSlot>
      ) : undefined
    const statusBarShowsCurHost = Boolean(wbOn && surface === 'workbench' && cur)
    const splitCrossHost =
      isSplitVisible &&
      new Set(visibleGroups.map((vg) => groupEntries.get(vg.id)?.s.host_id).filter((id): id is number => id !== undefined)).size > 1
    const splitCrossCwd =
      isSplitVisible &&
      new Set(
        visibleGroups
          .map((vg) => groupEntries.get(vg.id)?.row?.a.cwd)
          .filter((c): c is string => Boolean(c)),
      ).size > 1
    return (
      <AgentChat
        key={ident.view + ' ' + gEntry.s.id}
        cur={gEntry}
        statusBarHostId={statusBarShowsCurHost ? cur!.s.host_id : undefined}
        splitCrossHost={splitCrossHost}
        splitCrossCwd={splitCrossCwd}
        tabId={chatProtectId}
        workerTabId={chatTabId}
        onWorkerInputBlockChange={handleWorkerInputBlockChange}
        workerAutoCloseBanner={workerAutoCloseBanner}
        onUploadingChange={handleTabUploadingChange}
        entries={entries}
        all={sessions ?? []}
        onPick={(e, how) => {
          if (ownsSidebar) return chooseFromList(e, how)
          if (how) return choose(e, how, g.id)
          choose(e, undefined, g.id)
        }}
        onOpenTab={stack ? undefined : (e) => choose(e, 'tab')}
        previewTabKey={stack ? null : previewTabKey}
        onPinTab={stack ? undefined : pinTabByKey}
        onInteract={() => pinTabByKey(k)}
        active={workbenchActive}
        keysActive={workbenchActive && isFocused}
        isSecondary={!ownsSidebar}
        isInSplit={isSplitVisible}
        externalSide={wbOn}
        externalSideDrawerOpen={wbSideDrawerOpen}
        onOpenExternalSide={wbOn && !fallbackSideShown ? () => setWbSideDrawerOpen((v) => !v) : undefined}
        sharedRows={sidebarRows}
        sidebarRowMenuRef={ownsSidebar ? sidebarRowMenuRef : undefined}
        tabTitle={gFrontTab?.title}
        tabProgram={gFrontTab?.program}
        splitKey={siblingEntry?.key ?? null}
        splitDir={workspace.direction}
        onSplitDirToggle={isSplitVisible && canSplitCol ? toggleSplitDir : undefined}
        onSplitOpen={canSplit ? openSplit : undefined}
        onSplitParentChild={canSplit ? openParentChildSplit : undefined}
        onSplitClose={isSplitVisible && siblingFrontTab ? () => closeTabs(new Set([siblingFrontTab.id])) : undefined}
        onSplitSwap={isSplitVisible ? swapSplit : undefined}
        onSplitExpand={isSplitVisible ? () => expandSplit(gFrontTab?.id) : undefined}
        onMoveToNewWindow={!stack && gFrontTab && !isDraftTabKey(gFrontTab.key) ? () => moveTabToNewWindow(gFrontTab) : undefined}
        onNewSubagent={(p) => setNewAgent(p)}
        onHead={isFocused ? onHead : undefined}
        onConvoReady={isFocused ? handleConvoReady : undefined}
        onLiveMark={onLiveMark}
        onLiveStatus={onLiveStatus}
        toast={toast}
        composerEnter={prefs.composerEnter}
        sent={sentBy[k] ?? NO_SENT}
        setSent={(f) => setSentBy((all) => ({ ...all, [k]: f(all[k] ?? []) }))}
        sending={!!sendingBy[k]}
        setSending={(v) => setSendingBy((all) => ({ ...all, [k]: v }))}
        used={usedBy.current.get(k) ?? usedBy.current.set(k, new Map()).get(k)!}
        queuedCarry={queuedCarryBy.current.get(k) ?? queuedCarryBy.current.set(k, new Map()).get(k)!}
        ambiguousImageSubs={ambiguousImageSubsBy.current.get(k) ?? ambiguousImageSubsBy.current.set(k, new Map()).get(k)!}
        query={sideQuery}
        onQuery={setSideQuery}
        onStarted={started}
        onViewList={() => {
          void readSessionsNow()
          if (stack) setScreen('list')
          else showConvoSidebar()
        }}
        onClosed={handleAgentClosed}
        onAskResolved={handleAskResolvedInChat}
        onSendPeer={async (peerKey, text, initialIdentity) => {
          const pinned = await pinBroadcastTarget(peerKey, initialIdentity)
          if (!pinned || (!broadcastIdentityHasProcess(pinned) && !pinned.session)) {
            return { ok: false, status: 'skipped', error: t('broadcast.skippedAgentChanged') }
          }
          return sendBroadcastOne(peerKey, text, pinned)
        }}
        revivingKeys={revivingKeys}
        onReviveEntry={reviveEntry}
        restartingKeys={restartingKeys}
        onRequestRestartEntry={requestRestartEntry}
        onDismissExited={dismissExitedEntry}
        convertingKeys={convertingKeys}
        onConvertAgyMode={convertAgyMode}
        onSetupCorraldForAcp={openAcpCorraldSetup}
        resolveAgyConvertFor={resolveAgyConvertFor}
        liveAgentsRef={liveAgentsRef}
        starting={[...arriving.values()].find((a) => a.key === gEntry.key)}
        pendingAutoSend={pendingAutoSendByKey.get(gEntry.key)}
        onUpdatePendingAutoSend={updatePendingAutoSend}
        lead={
          stack ? (
            <button type="button" className="icon-btn agents-chat-back" onClick={toList} aria-label={t('agents.backToList')} title={t('agents.backToList')}>
              <ChevronLeft size={20} />
            </button>
          ) : undefined
        }
      />
    )
  }

  // Kept conversation views (<Activity>), keyed by stable `slotId` and rendered
  // in a single flat pool inside `.agent-groups` (positioned into slot 0 or slot 1
  // via CSS Grid). Includes a small-capacity LRU warm pool (PREVIEW_POOL_MAX = 2)
  // for preview-replaced views while preserving convoCarry upgrades, split/pin
  // claims, upload/dictation protection, and full auth-switch reset.
  const curAuthSig = `${user}\0${authGen()}`
  const authResetBoxes: KeptBox[] = []
  if (drawnAuthSig.current !== curAuthSig) {
    drawnAuthSig.current = curAuthSig
    authResetBoxes.push(...clearDrawnViewPool(drawn.current))
    committedDrawnOrderRef.current = []
    protectedSlotIdsRef.current.clear()
    viewIdentity.current.clear()
    if (pendingAutoSendRef.current.size > 0) {
      pendingAutoSendRef.current = new Map()
    }
  }

  const activeBodyByGroup = new Map<string, { tabId: string | null; node: ReactNode }>()
  const visibleRequests: VisibleViewRequest<ReactNode>[] = []
  const visibleGroupMetaByTabId = new Map<string, { slotIndex: number; groupId: string; isFocused: boolean }>()

  for (let idx = 0; idx < visibleGroups.length; idx++) {
    const g = visibleGroups[idx]
    const gEntry = groupEntries.get(g.id)
    const gFrontTab = g.tabs.find((x) => x.id === g.front)
    const matchedTabId = !stack && gFrontTab && gEntry ? (g.tabs.find((x) => x.key === gEntry.key)?.id ?? gFrontTab.id) : null
    if (matchedTabId && gEntry) {
      visibleGroupMetaByTabId.set(matchedTabId, { slotIndex: idx, groupId: g.id, isFocused: g.id === focusedGroup.id })
      visibleRequests.push({
        tabId: matchedTabId,
        entryKey: gEntry.key,
        sid: gEntry.s.id,
        pane: gEntry.pane,
        isPreview: !!gFrontTab?.preview,
        renderEl: (slotId) => renderGroupContent(g, gEntry, gFrontTab, slotId),
      })
    } else {
      const node = renderGroupContent(g, gEntry, gFrontTab)
      activeBodyByGroup.set(g.id, { tabId: null, node })
    }
  }

  const workspaceTabsMap = new Map<string, { key: string; preview?: boolean }>()
  for (const tTab of tabs) workspaceTabsMap.set(tTab.id, { key: tTab.key, preview: tTab.preview })
  const waitingEntryKeys = new Set<string>()
  for (const e of entries) {
    if (e.row?.status === 'blocked') waitingEntryKeys.add(e.key)
  }

  const reconciled = reconcileDrawnViewPool<ReactNode, KeptBox>({
    prev: drawn.current,
    visible: visibleRequests,
    workspaceTabs: workspaceTabsMap,
    closedEntryKeys: gone,
    waitingEntryKeys,
    protectedSlotIds: protectedSlotIdsRef.current,
    now: Date.now(),
    makeSlotId: () => `v-${++drawnSlotSeq.current}`,
    makeBox: () => keptBox(),
    maxDrawn: DRAWN_MAX,
    maxPreviewPool: PREVIEW_POOL_MAX,
  })

  const next = reconciled.next
  const goneBoxes = [...authResetBoxes, ...reconciled.goneBoxes]
  const visibleIds = reconciled.visibleSlotIds
  const visibleSlotBySlotId = new Map<string, { slotIndex: number; groupId: string; isFocused: boolean; node: ReactNode }>()
  for (const [tabId, slotId] of reconciled.visibleSlotByTabId) {
    const meta = visibleGroupMetaByTabId.get(tabId)
    const slot = next.get(slotId)
    if (meta && slot) {
      visibleSlotBySlotId.set(slotId, { ...meta, node: slot.el })
      activeBodyByGroup.set(meta.groupId, { tabId, node: slot.el })
    }
  }

  // Place visible slots FIRST in DOM order (preserving previous committed DOM
  // index among existing visible slots so React never calls insertBefore on an
  // untouched split pane and resets its scrollTop) and hidden warm-pool /
  // background tabs AFTER. Visual slot placement is controlled by CSS Grid
  // classes `.is-slot-0` / `.is-slot-1`, not DOM sibling order.
  const orderedDrawnEntries = orderDrawnSlotEntries(
    next.entries(),
    visibleSlotBySlotId,
    committedDrawnOrderRef.current,
  )

  drawing.current = {
    next,
    gone: goneBoxes,
    visibleIds,
    removedSlotIds: reconciled.removedSlotIds,
    orderedIds: !wbOn && stack ? [] : orderedDrawnEntries.map(([id]) => id),
  }

  // (The workbench's rail and status bar: with the tabs, 760 and up.)
  const banners = (
    <>
      {/* (A list read before, not refreshed since: what it says may be past.) */}
      {failed && sessions !== null && (
        <p className="agents-chat-stale" role="status">
          {t('agents.failed')}
        </p>
      )}
      {held && (
        <p className="agents-chat-stale is-warn" role="status">
          {t('agents.alertHeld')}
          <button type="button" className="link-btn agents-chat-stale-act" onClick={() => takeHeld()}>
            {t('agents.alertGo')}
          </button>
          <button type="button" className="link-btn agents-chat-stale-act" onClick={() => takeHeld(true)}>
            {t('common.close')}
          </button>
        </p>
      )}
      {/* (A new agent that exceeded its startup window: offer retry / terminal / dismiss without shifting layout during normal startup.) */}
      {visibleArrivingBanners(arriving).map(([reqId, item]) => (
        <p key={reqId} className="agents-chat-stale is-warn" role="status">
          {t('newAgent.late')}
          <button
            type="button"
            className="link-btn agents-chat-stale-act"
            onClick={() =>
              setArriving((prev) => {
                const curItem = prev.get(reqId)
                if (!curItem) return prev
                const next = new Map(prev)
                next.set(reqId, { ...curItem, late: false, until: Date.now() + 30000 })
                return next
              })
            }
          >
            {t('newAgent.again')}
          </button>
          {item.s.persistence !== 'acp' && (
            <button
              type="button"
              className="link-btn agents-chat-stale-act"
              onClick={() =>
                navigate(
                  buildTerminalUrlFromChat(item.s.id, {
                    pane: item.pane,
                    isHerdr: item.s.persistence === 'herdr',
                    returnTo: '/agents',
                  }),
                )
              }
            >
              {t('convo.showTerminal')}
            </button>
          )}
          <button
            type="button"
            className="link-btn agents-chat-stale-act"
            onClick={() =>
              setArriving((prev) => {
                const next = new Map(prev)
                next.delete(reqId)
                return next
              })
            }
          >
            {t('common.close')}
          </button>
        </p>
      ))}
    </>
  )

  const handleGroupFocusEvent = (groupId: string, e: React.SyntheticEvent<HTMLElement>) => {
    if (!isSplitVisible || groupId === focusedGroup.id) return
    if (!shouldFocusGroupOnEvent(e.currentTarget, e.target)) return
    focusGroup(groupId)
  }

  const isZeroHostColdStart =
    !stack &&
    (coldStartOnboardingHold ||
      (sessions !== null && emptyHostsLoaded && emptyHosts.length === 0 && displayEntries.length === 0)) &&
    visibleGroups.every((g) => g.tabs.length === 0)

  const renderGroupHeader = (g: AgentTabGroup<AgentTab>, idx: number) => {
    if (!bar || isZeroHostColdStart) return null
    const isFocused = g.id === focusedGroup.id
    const rawGroupViews = g.tabs.map((x) => tabViewById.get(x.id) ?? buildTabView(x))
    const resolvedLabels = resolveDisambiguatedTabLabels(
      rawGroupViews.map((v) => ({
        id: v.tab.id,
        customTitle: v.tab.customTitle,
        primary: v.baseTitle ?? v.title,
        topic: v.topic,
        branch: v.branch,
        cwdDir: v.cwd ? dirName(v.cwd) : undefined,
        hostName: v.hostName,
        isDraft: isDraftTabKey(v.tab.key),
      })),
    )
    const groupTabViews = rawGroupViews.map((v) => {
      const res = resolvedLabels.get(v.tab.id)
      if (!res) return v
      return {
        ...v,
        title: res.primary,
        subtitle: res.subtitle || undefined,
        hasCollision: res.hasCollision,
      }
    })
    const isTabBarDropTarget =
      crossDrag?.target?.kind === 'move' &&
      crossDrag.target.targetGroupId === g.id &&
      crossDrag.target.insertIndex !== undefined
    const dropInsertIndex = isTabBarDropTarget && crossDrag.target?.kind === 'move' ? crossDrag.target.insertIndex : null
    const showDirToggle = isSplitVisible && idx === 1 && canSplitCol
    return (
      <header
        key={'bar-' + g.id}
        data-agent-group={g.id}
        className={
          'term-bar agent-group-bar is-slot-' +
          idx +
          (isSplitVisible && isFocused ? ' is-focused' : '') +
          (isTabBarDropTarget ? ' is-drop-target' : '')
        }
        onPointerDownCapture={(e) => handleGroupFocusEvent(g.id, e)}
        onFocusCapture={(e) => handleGroupFocusEvent(g.id, e)}
      >
        {!wbOn && idx === 0 && (
          <button type="button" className="icon-btn" onClick={() => navigate('/hosts')} aria-label={t('term.backToHosts')} title={t('term.backToHosts')}>
            <ChevronLeft size={20} />
          </button>
        )}
        {idx === 0 && bar}
        <AgentTabBar
          groupId={g.id}
          groupIndex={idx}
          groupCount={visibleGroups.length}
          isFocused={isFocused}
          canSplit={canSplit}
          canSplitCol={canSplitCol}
          splitDirection={effectiveDir}
          views={groupTabViews}
          front={isFocused && !!pick?.explicit && unresolved ? null : g.front}
          onGo={(tab) => goTab(tab, g.id)}
          onPin={(tab) => pinTab(tab.id)}
          onToggleTruePin={(tab) => toggleTruePinTab(tab.id)}
          onRename={(tab, customTitle) => renameTab(tab.id, customTitle)}
          onSetColor={(tab, color) => setTabColor(tab.id, color)}
          onClose={(tab) => requestCloseTabs(new Set([tab.id]))}
          onCloseMany={(list) => {
            const safe = list.filter((x) => !isLiveUnsavedDraftTab(x))
            if (safe.length) closeTabs(new Set(safe.map((x) => x.id)))
          }}
          onReopenClosed={reopenClosedTab}
          canReopenClosed={closedTabs.length > 0}
          onMove={(id, to) => moveTab(g.id, id, to)}
          onSplitRight={(tab) => splitTab(tab, 'row')}
          onSplitDown={(tab) => splitTab(tab, 'col')}
          onMoveToOther={(tab) => moveTabToOther(tab)}
          onMoveToNewWindow={moveTabToNewWindow}
          onExternalDragMove={(info) => handleExternalDragMove(g.id, info)}
          onExternalDragEnd={(info) => handleExternalDragEnd(g.id, info)}
          dropInsertIndex={dropInsertIndex}
          onNew={(el) => newTab(g.id, el)}
          newKey={standalone && isFocused ? (isMac ? '⌘T' : 'Ctrl+Shift+T') : undefined}
          extraMenuItems={(tab) => {
            const entry = entries.find((e) => e.key === tab.key)
            if (!entry) return []
            const r = entry.row
            const isHerdrLive = entry.s.persistence === 'herdr' && !!r && !r.lost && !r.a.exited && !entry.s.standalone_exited
            return [
              buildRestartMenuItem(entry),
              isHerdrLive
                ? {
                    label: t('agents.close'),
                    icon: <Power size={16} />,
                    danger: true,
                    onSelect: () => setFallbackClosing(entry),
                  }
                : null,
            ]
          }}
          endExtra={
            showDirToggle ? (
              <button
                type="button"
                className="icon-btn agent-group-split-toggle"
                onClick={toggleSplitDir}
                aria-label={t(splitIsCol ? 'convo.split.toRow' : 'convo.split.toCol')}
                title={t(splitIsCol ? 'convo.split.toRow' : 'convo.split.toCol')}
              >
                {splitIsCol ? <Columns2 size={15} aria-hidden="true" /> : <Rows2 size={15} aria-hidden="true" />}
              </button>
            ) : undefined
          }
        />
      </header>
    )
  }

  const renderGroupSlot = (g: AgentTabGroup<AgentTab>, idx: number) => {
    const isFocused = g.id === focusedGroup.id
    const activeInfo = activeBodyByGroup.get(g.id)
    const bodySplitOverlay =
      !isSplitVisible && crossDrag?.target?.kind === 'split' && crossDrag.sourceGroupId === g.id
        ? crossDrag.target.direction
        : null
    const bodyMoveOverlay =
      isSplitVisible &&
      crossDrag?.target?.kind === 'move' &&
      crossDrag.target.targetGroupId === g.id &&
      crossDrag.target.insertIndex === undefined
    return (
      <div
        key={'slot-' + g.id}
        className={'term-body agent-group-slot is-slot-' + idx + (isSplitVisible && isFocused ? ' is-focused' : '') + (activeInfo?.tabId ? ' has-kept' : '')}
        data-agent-group-body={g.id}
        onPointerDownCapture={(e) => handleGroupFocusEvent(g.id, e)}
        onFocusCapture={(e) => handleGroupFocusEvent(g.id, e)}
      >
        {!activeInfo?.tabId && activeInfo?.node}
        {bodySplitOverlay && (
          <div className={'agent-drop-overlay ' + (bodySplitOverlay === 'col' ? 'is-bottom' : 'is-right')} aria-hidden="true">
            <span className="agent-drop-pill">
              {bodySplitOverlay === 'col' ? <Rows2 size={15} /> : <Columns2 size={15} />}
              <span>{t(bodySplitOverlay === 'col' ? 'agentTabs.dropSplitDown' : 'agentTabs.dropSplitRight')}</span>
            </span>
          </div>
        )}
        {bodyMoveOverlay && (
          <div className="agent-drop-overlay is-pane" aria-hidden="true">
            <span className="agent-drop-pill">
              {splitIsCol ? <ArrowUpDown size={15} /> : <ArrowLeftRight size={15} />}
              <span>{t('agentTabs.dropMoveHere')}</span>
            </span>
          </div>
        )}
      </div>
    )
  }

  const splitGrip = isSplitVisible ? (
    <div
      className={'convo-split-grip agent-split-grip' + (splitIsCol ? ' is-col' : '')}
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
        const span = splitIsCol ? (groupsEl.current?.clientHeight ?? 0) : (groupsEl.current?.clientWidth ?? 0)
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
        const minPx = d.col ? MIN_SPLIT_COL_PANE_HEIGHT : MIN_SPLIT_ROW_PANE_WIDTH
        d.to = clampSplitRatioForSpan(d.pct + ((curPos - d.pos) / d.span) * 100, d.span, minPx)
        cancelAnimationFrame(d.frame)
        d.frame = requestAnimationFrame(() => {
          groupsEl.current?.style.setProperty('--split-pct', `${d.to}%`)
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
      onDoubleClick={() => setSplitRatio(50, splitIsCol ? 'col' : 'row')}
      onKeyDown={(e) => {
        const step = e.shiftKey ? 10 : 4
        const dir = splitIsCol ? 'col' : 'row'
        if ((splitIsCol && e.key === 'ArrowUp') || (!splitIsCol && e.key === 'ArrowLeft')) setSplitRatio(activeSplitPct - step, dir)
        else if ((splitIsCol && e.key === 'ArrowDown') || (!splitIsCol && e.key === 'ArrowRight')) setSplitRatio(activeSplitPct + step, dir)
        else if (e.key === 'Home') setSplitRatio(25, dir)
        else if (e.key === 'End') setSplitRatio(75, dir)
        else return
        e.preventDefault()
      }}
    >
      <span className="convo-split-handle" aria-hidden="true" />
    </div>
  ) : null

  const groupsContent = (
    <div
      className={'agent-groups' + (isSplitVisible ? ' is-split' : '') + (isSplitVisible && splitIsCol ? ' is-split-col' : '')}
      style={isSplitVisible ? ({ '--split-pct': `${activeSplitPct}%` } as React.CSSProperties) : undefined}
      ref={groupsEl}
    >
      {renderGroupHeader(visibleGroups[0], 0)}
      {isSplitVisible && visibleGroups[1] && renderGroupHeader(visibleGroups[1], 1)}
      {splitGrip}
      {orderedDrawnEntries.map(([slotId, v]) => {
        const slot = visibleSlotBySlotId.get(slotId)
        const isVis = !!slot
        const slotCls = slot
          ? ` is-slot-${slot.slotIndex}` + (isSplitVisible && slot.isFocused ? ' is-focused' : '')
          : ''
        return (
          <Activity key={slotId} mode={isVis ? 'visible' : 'hidden'}>
            <div
              className={'term-body agent-pane-view' + slotCls}
              onPointerDownCapture={slot ? (e) => handleGroupFocusEvent(slot.groupId, e) : undefined}
              onFocusCapture={slot ? (e) => handleGroupFocusEvent(slot.groupId, e) : undefined}
            >
              <KeptView.Provider value={v.box}>{isVis ? slot.node : v.el}</KeptView.Provider>
            </div>
          </Activity>
        )
      })}
      {renderGroupSlot(visibleGroups[0], 0)}
      {isSplitVisible && visibleGroups[1] && renderGroupSlot(visibleGroups[1], 1)}
    </div>
  )

  const phoneHeaderBar =
    stack && screen === 'list' && mobileView === 'inbox' && mobileInboxDetail ? null :
    stack && screen === 'chat' && cur ? null : stack && screen === 'chat' ? (
      <header className="term-bar">
        <button type="button" className="icon-btn" onClick={toList} aria-label={t('agents.backToList')} title={t('agents.backToList')}>
          <ChevronLeft size={20} />
        </button>
        <span className="agents-chat-title">{t('nav.agents')}</span>
        {phonePaletteBtn}
      </header>
    ) : hasMobileHomeTabs ? (
      <header className="term-bar agents-phone-list-bar" data-mwb-home="1">
        <LazyDialogSlot
          reset={LazyMobileQuotaTriggerButton.reset}
          fallback={
            <button
              ref={mobileQuotaTriggerRef}
              type="button"
              className="icon-btn mwb-home-quota-btn"
              onClick={() => setMobileQuotaOpen(true)}
              aria-label={t('mobileWb.quotaBtnAria')}
              title={t('mobileWb.quotaBtnTitle')}
            >
              <Gauge size={15} strokeWidth={1.85} aria-hidden="true" />
            </button>
          }
        >
          <LazyMobileQuotaTriggerButton
            active={stack && screen === 'list' && active}
            buttonRef={mobileQuotaTriggerRef}
            onOpen={() => setMobileQuotaOpen(true)}
          />
        </LazyDialogSlot>
        {mobileViewSwitchTabs}
        <button
          type="button"
          className="icon-btn mwb-home-new-btn"
          onClick={() => askNewAgent()}
          aria-label={t('newAgent.title')}
          title={t('newAgent.title')}
        >
          <Plus size={20} strokeWidth={2} aria-hidden="true" />
        </button>
      </header>
    ) : (
      <header className="term-bar agents-phone-list-bar">
        <span className="agents-chat-title">{t('nav.agents')}</span>
        {phonePaletteBtn}
      </header>
    )
  const phoneBody = activeBodyByGroup.get(focusedGroup.id)?.node

  return (
    <IdleExpandedScopeProvider scopeKey={idleScopeKey} active={active}>
    <CorraldSideBannerContext.Provider value={corraldHintBanner}>
    <div className={'term-root agents-chat ' + (scheme.dark ? 'dark' : 'light') + (active ? '' : ' inactive') + (stack ? ' is-stack is-' + screen : '') + (wbOn ? ' wb-on' : '')} inert={!active} aria-hidden={active ? undefined : true} style={chromeVars(scheme) as React.CSSProperties} ref={rootRef}>
      {corraldHintDialog}
      {reopenConnect.dialogs}
      {recentSwitcher && (
        <RecentTabSwitcherDialog
          ids={recentSwitcher.ids}
          index={recentSwitcher.index}
          tabViewById={tabViewById}
          onHoverIndex={(idx) => setRecentSwitcher((prev) => (prev ? { ...prev, index: idx } : prev))}
          onCommit={(idx) => commitRecentSwitcherRef.current(idx)}
          onClose={() => setRecentSwitcher(null)}
        />
      )}
      {broadcastOpen && sessions !== null && (
        <LazyDialogSlot
          reset={BroadcastDialog.reset}
          onError={(err) => {
            toast(errorText(err), true)
            setBroadcastOpen(false)
          }}
        >
          <BroadcastDialog
            targets={broadcastTargets}
            onPinTarget={pinBroadcastTarget}
            onSendOne={sendBroadcastOne}
            onClose={() => setBroadcastOpen(false)}
          />
        </LazyDialogSlot>
      )}
      {newAgent && (sessions || (typeof newAgent === 'object' && 'terminalSessionId' in newAgent && !!newAgent.terminalSessionId)) && (
        <LazyDialogSlot
          reset={NewAgentDialog.reset}
          onError={(err) => {
            toast(errorText(err), true)
            setNewAgent(false)
          }}
        >
          <NewAgentDialog
            composerSheet={!(typeof newAgent === 'object' && 'pane' in newAgent)}
            sessions={sessions ?? []}
            sessionsLoaded={sessions !== null}
            initialHosts={emptyHosts.length > 0 ? emptyHosts : readCachedHosts()}
            onHostsLoaded={noteCachedHosts}
            parent={typeof newAgent === 'object' && 'pane' in newAgent ? newAgent : undefined}
            currentSessionId={focusedEntry?.s.id ?? cur?.s.id}
            currentDir={typeof newAgent === 'object' && 'skipCurrentDir' in newAgent && newAgent.skipCurrentDir ? undefined : currentConvoDir}
            initialHostId={typeof newAgent === 'object' && 'hostId' in newAgent ? newAgent.hostId : undefined}
            initialHostName={typeof newAgent === 'object' && 'hostName' in newAgent ? newAgent.hostName : undefined}
            initialSessionId={typeof newAgent === 'object' && !('pane' in newAgent) && 'sessionId' in newAgent ? newAgent.sessionId : undefined}
            terminalSessionId={typeof newAgent === 'object' && 'terminalSessionId' in newAgent ? newAgent.terminalSessionId : undefined}
            initialDir={typeof newAgent === 'object' && 'dir' in newAgent ? newAgent.dir : undefined}
            initialKind={typeof newAgent === 'object' && 'kind' in newAgent ? newAgent.kind : undefined}
            initialTab={typeof newAgent === 'object' && 'initialTab' in newAgent ? newAgent.initialTab : undefined}
            initialResumeQuery={typeof newAgent === 'object' && 'initialResumeQuery' in newAgent ? newAgent.initialResumeQuery : undefined}
            initialFirst={typeof newAgent === 'object' && 'initialDraft' in newAgent ? newAgent.initialDraft : undefined}
            initialAgyTransport={typeof newAgent === 'object' && 'agyTransport' in newAgent ? newAgent.agyTransport : undefined}
            lockHost={typeof newAgent === 'object' && 'lockHost' in newAgent ? newAgent.lockHost : undefined}
            onDone={started}
            onOpen={(s, pane) => (setNewAgent(false), choose({ s, pane, key: agentKey(s, pane) }, 'tab'))}
            onSessionCreated={() => {
              void readSessionsNow()
            }}
            onViewList={() => {
              setNewAgent(false)
              void readSessionsNow()
              if (stack) setScreen('list')
              else showConvoSidebar()
            }}
            onInstallHerdr={(host) => {
              setNewAgent(false)
              setInstallHerdrHost(host)
            }}
            onClose={() => setNewAgent(false)}
          />
        </LazyDialogSlot>
      )}
      {hostPickerMode && (() => {
        const pickerHosts =
          hostPickerMode === 'herdr'
            ? herdrReadyHosts.map((h) => ({ id: h.id, name: h.name, sub: `${h.username}@${h.address}` }))
            : pickPlainSessionHostIds(sessions).map((id) => {
                const h = emptyHosts.find((x) => x.id === id)
                const fallbackName = sessions?.find((s) => s.host_id === id)?.host_name || `#${id}`
                return { id, name: h?.name || fallbackName, sub: h ? `${h.username}@${h.address}` : '' }
              })
        return (
          <Dialog
            title={t(hostPickerMode === 'herdr' ? 'agents.pickHerdrHostTitle' : 'agents.pickReopenHostTitle')}
            onClose={() => !reopening && setHostPickerMode(null)}
            busy={reopening}
          >
            <p className="hint">{t(hostPickerMode === 'herdr' ? 'agents.pickHerdrHostHint' : 'agents.pickReopenHostHint')}</p>
            <div className="agents-host-picker-list" role="list">
              {pickerHosts.map((item) => (
                <button
                  key={item.id}
                  type="button"
                  className="agents-host-picker-row"
                  disabled={reopening || reopenConnect.busyHost !== null}
                  onClick={() => void connectHostById(item.id, hostPickerMode)}
                >
                  <span className="agents-host-picker-name">{item.name}</span>
                  {item.sub && <span className="agents-host-picker-sub">{item.sub}</span>}
                </button>
              ))}
            </div>
            <div className="dialog-actions">
              <button type="button" className="btn" disabled={reopening} onClick={() => setHostPickerMode(null)}>
                {t('common.cancel')}
              </button>
            </div>
          </Dialog>
        )
      })()}
      {installHerdrHost && (
        <LazyDialogSlot
          reset={HerdrInstallDialog.reset}
          onError={(err) => {
            toast(errorText(err), true)
            setInstallHerdrHost(null)
          }}
        >
          <HerdrInstallDialog
            hostId={installHerdrHost.id}
            hostName={installHerdrHost.name}
            auth={installHerdrHost.auth}
            hostTarget={`${installHerdrHost.username}@${installHerdrHost.address}`}
            expectedVersion={installHerdrHost.version}
            onInstalled={(st) => {
              if (st.host) {
                setEmptyHosts((list) => list.map((h) => (h.id === st.host!.id ? st.host! : h)))
              }
            }}
            onOpenHerdr={() => {
              const h = installHerdrHost
              setInstallHerdrHost(null)
              reopenConnect.connect(h, { kind: 'herdr_new' })
            }}
            onClose={() => setInstallHerdrHost(null)}
          />
        </LazyDialogSlot>
      )}
      {pendingCloseDraftIds && (
        <Confirm
          title={t('newAgent.discardTitle')}
          body={t('newAgent.discardBody')}
          confirm={t('newAgent.discardConfirm')}
          danger
          onConfirm={() => {
            const ids = pendingCloseDraftIds
            setPendingCloseDraftIds(null)
            closeTabs(ids)
          }}
          onClose={() => setPendingCloseDraftIds(null)}
        />
      )}
      {dictationLeaveAction && (
        <Confirm
          title={t('speech.leaveConfirmTitle')}
          body={t('speech.leaveConfirmBody')}
          confirm={t('speech.leaveConfirmAction')}
          danger
          onConfirm={() => {
            const run = dictationLeaveAction
            setDictationLeaveAction(null)
            run()
          }}
          onClose={() => setDictationLeaveAction(null)}
        />
      )}
      {fallbackRenaming && (
        <LazyDialogSlot
          reset={RenameDialog.reset}
          onError={(err) => {
            toast(errorText(err), true)
            setFallbackRenaming(null)
          }}
        >
          <RenameDialog target={fallbackRenaming} onClose={() => setFallbackRenaming(null)} />
        </LazyDialogSlot>
      )}
      {fallbackClosing?.row && (
        <Confirm
          title={t('agents.closeTitleNamed', { name: sidebarRows.find((r) => r.key === fallbackClosing.key)?.title ?? '' })}
          body={t((entries.find((e) => e.key === fallbackClosing.key)?.row ?? fallbackClosing.row).status === 'working' ? 'agents.closeBodyWorking' : 'agents.closeBody')}
          confirm={t('agents.closeConfirm')}
          danger
          onConfirm={async () => {
            try {
              await api('POST', `/api/sessions/${fallbackClosing.s.id}/herdr`, { action: 'close_pane', target: fallbackClosing.row!.a.pane_id })
            } catch (e) {
              throw closeAgentError(e)
            }
            handleAgentClosed(fallbackClosing.key)
          }}
          onClose={() => setFallbackClosing(null)}
        />
      )}
      {acpCorraldSetup && (
        <LazyDialogSlot
          reset={AgyCorraldSetupDialog.reset}
          onError={(err) => {
            toast(errorText(err), true)
            setAcpCorraldSetup(null)
          }}
        >
          <AgyCorraldSetupDialog
            request={acpCorraldSetup}
            onReady={() => void handleAcpCorraldSetupReady()}
            onClose={() => setAcpCorraldSetup(null)}
          />
        </LazyDialogSlot>
      )}
      {acpConvertPrompt && (
        <LazyDialogSlot
          reset={AgyAcpConvertDialog.reset}
          onError={(err) => {
            toast(errorText(err), true)
            setAcpConvertPrompt(null)
          }}
        >
          <AgyAcpConvertDialog
            details={acpConvertPrompt.details}
            busy={convertingKeys.has(acpConvertPrompt.entry.key)}
            error={acpConvertPrompt.error}
            onConfirm={() =>
              void convertAgyMode(acpConvertPrompt.entry, {
                targetMode: acpConvertPrompt.targetMode,
                openTerminalAfter: acpConvertPrompt.openTerminalAfter,
                confirmBusyToken: acpConvertPrompt.details.confirmBusyToken,
              })
            }
            onClose={() => setAcpConvertPrompt(null)}
          />
        </LazyDialogSlot>
      )}
      {restartingTarget && (
        <Confirm
          title={(() => {
            const nm = sidebarRows.find((r) => r.key === restartingTarget.entry.key)?.title?.trim() ?? ''
            return nm ? t('agent.restartTitleNamed', { name: nm }) : t('agent.restartTitle')
          })()}
          body={(() => {
            const liveRow = entries.find((e) => e.key === restartingTarget.entry.key)?.row ?? restartingTarget.entry.row
            const liveState = liveAgentsRef.current.get(restartingTarget.entry.key)?.getLiveState()
            const isWorkingNow = liveRow?.status === 'working' || liveState?.agentStatus === 'busy'
            return t(isWorkingNow ? 'agent.restartBodyWorking' : 'agent.restartBody')
          })()}
          confirm={t('agent.restartConfirm')}
          busyLabel={t('agent.restarting')}
          onConfirm={() => executeRestartEntry(restartingTarget.entry, restartingTarget.plan)}
          onClose={() => setRestartingTarget(null)}
        />
      )}
      {/* (On the workbench: one persistent sidebar runs full-height on the left beside the rail, never unmounting across session/tab switches or /inbox <-> /agents transitions.) */}
      {wbOn ? (
        <>
          <div
            className={
              'wb-agent-layout' +
              (isZeroHostColdStart ? ' is-cold-start-root' : '') +
              (surface === 'inbox' ? ' is-surface-hidden' : '')
            }
            inert={!workbenchActive}
            aria-hidden={surface === 'inbox' ? true : undefined}
          >
            {!isZeroHostColdStart && (
              <div className="wb-side-slot">
                {sessions !== null && (
                  <AgentSidePane rows={sidebarRows} query={sideQuery} onQuery={setSideQuery} active={workbenchActive} hasConversation={!!sidebarOwnerGroupId} onShownChange={setFallbackSideShown} empty={sideEmpty} sidebarHeader={sidebarViewSwitcher} customBody={desktopTreeBody} isInboxView={false} />
                )}
              </div>
            )}
            {!isZeroHostColdStart && !fallbackSideShown && wbSideDrawerOpen && sessions !== null && surface === 'workbench' && (
              <>
                <div
                  className="wb-side-drawer-scrim"
                  aria-hidden="true"
                  onClick={() => setWbSideDrawerOpen(false)}
                />
                <aside
                  className="convo-side is-drawer wb-side-drawer"
                  role="dialog"
                  aria-modal="true"
                  aria-label={t('convo.agents')}
                  onTouchStart={(e) => {
                    if (e.touches.length === 1) {
                      wbDrawerSwipeRef.current = { x: e.touches[0].clientX, y: e.touches[0].clientY }
                    } else {
                      wbDrawerSwipeRef.current = null
                    }
                  }}
                  onTouchEnd={(e) => {
                    const start = wbDrawerSwipeRef.current
                    wbDrawerSwipeRef.current = null
                    if (!start || e.changedTouches.length !== 1) return
                    const dx = e.changedTouches[0].clientX - start.x
                    const dy = e.changedTouches[0].clientY - start.y
                    if (dx < -56 && Math.abs(dx) > 2 * Math.abs(dy)) {
                      setWbSideDrawerOpen(false)
                    }
                  }}
                  onTouchCancel={() => {
                    wbDrawerSwipeRef.current = null
                  }}
                >
                  {sidebarViewSwitcher}
                  {desktopTreeBody}
                </aside>
              </>
            )}
            <div className="wb-agent-main">
              {inboxReturnBar}
              {banners}
              {!isZeroHostColdStart && !fallbackSideShown && corraldHintBanner && <div className="convo-corrald-hint-top">{corraldHintBanner}</div>}
              {groupsContent}
            </div>
          </div>
          {surface === 'inbox' && (
            <div className="wb-inbox-surface">
              <LazyDialogSlot
                reset={LazyInboxWorkspaceView.reset}
                onError={(err) => toast(errorText(err), true)}
                errorFallback={<LoadFailed />}
                fallback={
                  <div className="inbox-ws-empty" role="status">
                    <p className="hint">{t('common.loading')}</p>
                  </div>
                }
              >
                <LazyInboxWorkspaceView
                  projection={inboxV2}
                  active={inboxActive}
                  isPhone={false}
                  singleHostMode={treeTotalHostCount <= 1}
                  loaded={inboxSnap.loaded}
                  loadError={inboxSnap.loadError}
                  onRetryLoad={handleRetryInboxLoad}
                  tab={inboxTab}
                  onTabChange={setInboxTab}
                  filter={inboxFilter}
                  onFilterChange={setInboxFilter}
                  query={inboxQuery}
                  onQueryChange={setInboxQuery}
                  snoozedOpen={inboxSnoozedOpen}
                  onSnoozedOpenChange={setInboxSnoozedOpen}
                  initialScrollTop={inboxScrollTopRef.current}
                  onScrollTopChange={handleInboxScrollTopChange}
                  openedItemKey={openedInboxItemKey}
                  onChangeOpenedItemKey={setOpenedInboxItemKey}
                  resolveLiveBinding={resolveInboxLiveBinding}
                  onOpenInWorkbench={handleOpenInboxInWorkbench}
                  onAskResolved={handleAskResolvedInChat}
                />
              </LazyDialogSlot>
            </div>
          )}
        </>
      ) : stack ? (
        <>
          {phoneHeaderBar}
          {screen === 'chat' && inboxReturnBar}
          {banners}
          <div className="term-body">{phoneBody}</div>
          {!hasMobileHomeTabs && shouldShowMobileNewAgentFab({
            isPhone: stack,
            screen,
            isColdStart: coldStartOnboardingHold || (emptyHostsLoaded && emptyHosts.length === 0 && displayEntries.length === 0),
            mobileView,
          }) && (
            <button
              type="button"
              className="agents-phone-fab"
              onClick={() => askNewAgent()}
              aria-label={t('newAgent.title')}
              title={t('newAgent.title')}
            >
              <Plus size={22} strokeWidth={2} aria-hidden="true" />
            </button>
          )}
          {mobileQuotaOpen && (
            <LazyDialogSlot
              reset={LazyMobileQuotaSheet.reset}
              onError={(err) => {
                toast(errorText(err), true)
                setMobileQuotaOpen(false)
              }}
            >
              <LazyMobileQuotaSheet
                onClose={() => setMobileQuotaOpen(false)}
                onOpenSettingsSubscriptions={() => {
                  setMobileQuotaOpen(false)
                  navigate('/settings/subscriptions')
                }}
                returnFocus={() => mobileQuotaTriggerRef.current}
              />
            </LazyDialogSlot>
          )}
          {screen === 'list' && !(mobileView === 'inbox' && mobileInboxDetail) && <PhoneTabBar active="agents" />}
        </>
      ) : (
        <>
          {!sidebarOwnerGroupId && !isZeroHostColdStart && sessions !== null && (
            <AgentSidePane rows={sidebarRows} query={sideQuery} onQuery={setSideQuery} active={workbenchActive} hasConversation={false} onShownChange={setFallbackSideShown} empty={sideEmpty} sidebarHeader={sidebarViewSwitcher} customBody={desktopTreeBody} isInboxView={false} />
          )}
          {banners}
          {groupsContent}
        </>
      )}
      {crossDrag && crossDrag.outsideBar && (
        <div
          className="agent-tab-drag-ghost"
          style={{ transform: `translate3d(${Math.round(crossDrag.x + 12)}px, ${Math.round(crossDrag.y + 12)}px, 0)` }}
          aria-hidden="true"
        >
          <AgentIcon program={crossDrag.program} size={14} bare />
          <span>{crossDrag.title}</span>
        </div>
      )}
      {wbOn && <Rail active={surface === 'inbox' ? 'inbox' : 'agents'} shown={shellActive} />}
      {wbOn && (
        <StatusBar
          right={
            !stack && surface === 'workbench' && cur ? (
              <GlobalQuotaOverviewChip compact />
            ) : undefined
          }
        >
          {surface === 'inbox' ? (
            <>
              <StatusItem className="wb-status-session is-inbox-ready" mark={failed ? 'trouble' : 'on'} title={t('inbox.statusShortcutHint')}>
                <span className="wb-status-session-main">{t('inbox.statusShortcutHint')}</span>
              </StatusItem>
              <GlobalQuotaOverviewChip />
            </>
          ) : (
            <>
              {cur && (() => {
                const parts = sessionOptionParts(cur.s)
                const tip = failed ? t('agents.failed') : parts.fullText
                const curConv = resolveAgyConvertFor(cur)
                const isAgyStatusInteractive = curConv.visible
                const curKept = keptConvoState(cur.s.id, cur.pane)
                const curLiveBind = liveAgentsRef.current.get(cur.key)?.getLiveState()?.bind
                const curSandbox = curLiveBind?.sandbox ?? curKept?.bind?.sandbox
                return (
                  <div ref={statusSessionBtnRef} className="wb-status-session-wrap">
                    <StatusItem
                      className="wb-status-session"
                      mark={failed ? 'trouble' : 'on'}
                      title={tip}
                      onClick={
                        isAgyStatusInteractive
                          ? () => {
                              const rect = statusSessionBtnRef.current?.getBoundingClientRect()
                              if (rect) setAcpStatusMenu(rect)
                            }
                          : undefined
                      }
                    >
                      <span className="wb-status-session-main mux-name">
                        {parts.host}
                        {parts.name ? (
                          <>
                            <span aria-hidden="true"> · </span>
                            <span className="sr-only">, </span>
                            {parts.name}
                          </>
                        ) : null}
                      </span>
                      {parts.mux && (
                        <>
                          <span className="sr-only">, </span>
                          <MuxBadge kind={parts.mux} size={11} className="wb-status-session-kind" />
                        </>
                      )}
                    </StatusItem>
                    {acpStatusMenu && isAgyStatusInteractive && (
                      <MenuLayer
                        label={t('convo.acp.modeMenuLabel')}
                        note={
                          cur.s.persistence === 'acp'
                            ? curSandbox === 'enabled'
                              ? `${t('convo.acp.modeAcp')} · ${t('convo.acp.sandboxOn')}`
                              : curSandbox === 'disabled'
                                ? `${t('convo.acp.modeAcp')} · ${t('convo.acp.sandboxOff')}`
                                : t('convo.acp.modeAcp')
                            : t('convo.acp.modeTerminal')
                        }
                        anchor={new DOMRect(acpStatusMenu.left, acpStatusMenu.top - 4, 0, 0)}
                        at="point"
                        sheet={false}
                        trigger={() => statusSessionBtnRef.current?.querySelector('button') ?? null}
                        items={
                          curConv.targetMode
                            ? (() => {
                                const setupAct =
                                  !curConv.enabled && curConv.targetMode === 'acp'
                                    ? agyCorraldSetupActionForReason(curConv.rawReason)
                                    : null
                                return [
                                  {
                                    label: t(
                                      curConv.targetMode === 'terminal'
                                        ? 'convo.acp.convertToTerminal'
                                        : 'convo.acp.convertToAcp',
                                    ),
                                    icon: <ArrowLeftRight size={15} />,
                                    disabled: (!curConv.enabled && !setupAct) || convertingKeys.has(cur.key),
                                    title: curConv.reasonKey ? t(curConv.reasonKey as I18nKey) : undefined,
                                    hint: setupAct
                                      ? t(agyCorraldSetupCtaI18nKey(setupAct) as I18nKey)
                                      : !curConv.enabled && curConv.reasonKey
                                        ? t(curConv.reasonKey as I18nKey)
                                        : undefined,
                                    onSelect: () => {
                                      if (setupAct && curConv.rawReason) {
                                        openAcpCorraldSetup(cur.s.host_id, cur.s.host_name, curConv.rawReason)
                                        return
                                      }
                                      void convertAgyMode(cur, { targetMode: curConv.targetMode! })
                                    },
                                  },
                                ]
                              })()
                            : []
                        }
                        onClose={() => setAcpStatusMenu(null)}
                      />
                    )}
                  </div>
                )
              })()}
              {cur && <CorraldStatusBarItem hostId={cur.s.host_id} hostName={cur.s.host_name} />}
              {!cur && <GlobalQuotaOverviewChip />}
              {/* (The focused conversation fills this: its branch, the quota.) */}
              <span className="wb-status-slot" />
            </>
          )}
        </StatusBar>
      )}
    </div>
    </CorraldSideBannerContext.Provider>
    </IdleExpandedScopeProvider>
  )
}

// (was: the draft it went from, when whether it went is not known: seen in the log, that draft goes.
// afterTs: the time of the log's last entry when it went; read anew (other
// seqs), only a turn after that can be it.)
// (wentSeen: when one found gone to a subagent was first shown, its note let go of WENT_SHOWN_MS after.)
type Sent = ConvoPending & { bind: string; after: number; gen: number; at: number; idleSinceMs?: number; was?: string; fromSending?: boolean; afterTs?: string; beforeQueued?: number[]; looked?: boolean; wentSeen?: number; sinceAt?: number /* (the agent's state's time as the gateway said it when sent) */; relook?: number /* (looked at again: a queued one, its turn over) */ }

// What was sent and not seen in the log yet, as this tab kept it (the page
// reloaded meanwhile): looked for again in all of the log, by its time as
// well as its text. One on its way when the page went is not known to have
// gone: it is waited for as any other. (A day on, it is let go.)
// Read beforehand (see above): at most so many at a time, and so long
// after the one in front was opened (its own read goes first).
const PREFETCH_MOST = 3
const PREFETCH_AFTER_MS = 1500

const SENT_KEPT_MS = 24 * 3600 * 1000
// (A Codex's commands that only show something in its terminal, and their menu words.)
const CODEX_LOOKS: [string, 'ops.codexStatus' | 'ops.codexPs' | 'ops.codexDiff' | 'ops.codexMcp'][] = [
  ['/status', 'ops.codexStatus'],
  ['/ps', 'ops.codexPs'],
  ['/diff', 'ops.codexDiff'],
  ['/mcp', 'ops.codexMcp'],
]
// (See the note on these where they are used.)
const LOOK_AFTER_MS = 4000
const LOOK_WITHIN_MS = 60000 // (later, as a page opened anew: a screen of now says nothing of then)
const QUIET_AFTER_MS = 30000
const COMMAND_NOTE_MS = 8000
// One found gone to a subagent (its own log has it): said for sure, and
// that subagent has dealt with it since — its note is let go of this long
// after it was first shown (not sent again by itself: an old instruction).
const WENT_SHOWN_MS = 10 * 60 * 1000

// (Claude Code's commands in the conversation's menu: each by its icon.)
const OP_ICONS = { compact: <FoldVertical size={16} />, rename: <Pencil size={16} />, clear: <MessageSquarePlus size={16} /> }
// ('unseen': as a tab kept it before 11-06.)
const SENT_STATES: readonly string[] = ['sending', 'waiting', 'stuck', 'unseen']
const SENT_WAITING_RESTORE_MAX_MS = 10 * 60 * 1000
function restoreSent(): Record<string, Sent[]> {
  const out: Record<string, Sent[]> = {}
  const now = Date.now()
  for (const [k, v] of Object.entries(keptSent())) {
    const ps = (v as Partial<Sent>[])
      .filter((p) => {
        if (!p || typeof p.id !== 'number' || typeof p.text !== 'string' || typeof p.bind !== 'string' || typeof p.at !== 'number') return false
        if (!SENT_STATES.includes(p.state as string)) return false
        const age = now - p.at
        if (age >= SENT_KEPT_MS) return false
        const isProtectedRestore = Boolean(p.unknownResult || p.was !== undefined || p.fromSending || p.state === 'stuck' || p.state === 'sending')
        if (!isProtectedRestore && age > SENT_WAITING_RESTORE_MAX_MS) return false
        return true
      })
      // (A look at the screen under way when the page went is not asked again: the
      // screen of a later moment says nothing of that one.)
      .map((p) => ({ ...(p as Sent), ...(p.fromSending || p.state === 'sending' ? { fromSending: true } : {}), state: p.state === 'stuck' ? ('stuck' as const) : ('waiting' as const), look: p.look && typeof p.look === 'object' && p.look.went ? p.look : undefined, looked: true, gen: -1, after: -Infinity }))
    if (ps.length) out[k] = ps
  }
  return out
}

// When a message last went to each agent (by its entry key), for the while
// its one button is not stop (see stopShown).
const lastSends = new Map<string, number>()
const STOP_AFTER_SEND_MS = 1500

// Which messages the pane was already looked at for, by their id: kept for
// the page's life, not the view's, so that leaving an agent and coming
// back does not ask the host the same thing again.
const lookedAt = new Set<number>()

// A tmux session's background commands, as its conversation last said
// them (only one read is told them: the list has no word of a tmux
// session's agent otherwise): its rows show them a while after, the phone
// list once gone back to, the side list once another is shown.
// (TMUX_CMDS_FRESH: how long that holds: the gateway looks once a minute.)
const TMUX_CMDS_FRESH = 2 * 60 * 1000
const tmuxCmds = new Map<string, TmuxBgCacheEntry>()
// The host's home folder, by session (asked once: the files list of no
// path answers with it), to make "~/…" whole. (Kept once had: the same
// account's home does not move.)
const homes = new Map<string, string | Promise<string>>()
// A path relative to the agent's folder ("src/foo.ts"), made whole with that
// folder as it is now — and looked for there first: the agent may have
// named it from another (a worktree, a folder gone to since), and a file not
// there is said so, not opened as another or as nothing. Its folder listed
// to find it (one the host lists only in part, and does not show it in that
// part, is taken as there: the act itself then says).
// (No folder of its row — a tmux session's has no row: its pane's, the
// conversation's own, asked of the host; never the focused one's, which may
// be another's — review, 11-15. No pane known: not known.)
async function underCwd(sid: string, cwd: string | undefined, pane: string | undefined, rel: string): Promise<string> {
  if (!cwd && pane) cwd = await api<{ path?: string }>('GET', `/api/sessions/${sid}/files/cwd?pane=` + encodeURIComponent(pane)).then((r) => r.path, () => undefined)
  if (!cwd?.startsWith('/')) throw new Error(t('convo.path.noCwd'))
  const base = cwd.replace(/\/+$/, '') // ("/": "", the root's files "/x")
  if (rel === '.') return base || '/'
  const full = base + '/' + rel
  const dir = full.slice(0, full.lastIndexOf('/')) || '/'
  const name = full.slice(full.lastIndexOf('/') + 1)
  const gone = () => new Error(t('convo.path.notUnder', { path: rel, cwd: base || '/' }))
  return api<{ entries?: { name: string; type: string }[]; truncated?: boolean }>('GET', `/api/sessions/${sid}/files?path=` + encodeURIComponent(dir)).then(
    (r) => {
      const e = r.entries?.find((x) => x.name === name)
      if (e ? e.type === 'dir' : !r.truncated) throw gone()
      return full
    },
    (e) => {
      throw e instanceof ApiError && (e.code === 'file_not_found' || e.code === 'not_a_folder' || e.status === 404) ? gone() : new Error(errorText(e))
    },
  )
}
function atHome(sid: string, p: string): Promise<string> {
  if (p !== '~' && !p.startsWith('~/')) return Promise.resolve(p)
  const join = (home: string) => home.replace(/\/+$/, '') + p.slice(1) || '/'
  let h = homes.get(sid)
  if (typeof h === 'string') return Promise.resolve(join(h))
  if (!h) {
    h = api<{ path: string }>('GET', `/api/sessions/${sid}/files`).then((r) => {
      if (!r.path?.startsWith('/')) throw new Error('no home')
      homes.set(sid, r.path)
      return r.path
    })
    h.catch(() => homes.delete(sid))
    homes.set(sid, h)
  }
  return h.then(join)
}

const tmuxBgOf = (e: Entry) => (e.row || e.pane ? {} : readTmuxBg(tmuxCmds, e.key, Date.now(), TMUX_CMDS_FRESH))

// Tracks true client-observed waiting start time for rows whose blocked state
// is inferred from the conversation log before herdr reports status="blocked"
// (so the waiting banner never mixes turn-start convoWorkingSince with true
// wait-start timestamps).
const observedWaitingSince = new Map<string, number>()

function resolveRowWaitingSince(key: string, blocked: boolean, herdrWaitSince: number | undefined, now: number): number | undefined {
  if (!blocked) {
    observedWaitingSince.delete(key)
    return undefined
  }
  if (herdrWaitSince && herdrWaitSince > 0) {
    observedWaitingSince.set(key, herdrWaitSince)
    return herdrWaitSince
  }
  let ts = observedWaitingSince.get(key)
  if (!ts) {
    ts = now
    observedWaitingSince.set(key, ts)
  }
  return ts
}

// Shared sidebar/list row builder: derives every row uniformly from herdr's
// summary and the shared kept conversation cache (never branching on `current`
// for tasks, status, title, or icons), so switching sessions only moves the
// `current` highlight.
function buildAgentListRows(opts: {
  entries: Entry[]
  all: SessionInfo[]
  pins: string[]
  currentKey: string | null
  splitKeys?: ReadonlySet<string>
  placedAs?: { key: string; as: NonNullable<ConvoListRow['placeAs']> } | null
  liveStatuses?: Readonly<Record<string, ActivePaneLiveStatus>>
  onPick: (e: Entry, how?: PickHow) => void
  menuOf?: (e: Entry) => (MenuItem | null)[]
  exitedAgentsOn?: boolean
}): ConvoListRow[] {
  const { entries, all, pins, currentKey, splitKeys, placedAs, liveStatuses, onPick, menuOf, exitedAgentsOn = false } = opts
  const hosts = hostCount(entries)
  const wsByKey = new Map<string, string>()
  const liveKeys = new Set<string>()
  for (const e of entries) {
    liveKeys.add(e.key)
    if (e.row) wsByKey.set(e.key, e.row.wsId)
  }
  for (const k of observedWaitingSince.keys()) {
    if (!liveKeys.has(k)) observedWaitingSince.delete(k)
  }
  const pinAt = (key: string) => (pins.includes(key) ? pins.indexOf(key) : undefined)
  const now = Date.now()
  const waitFmt: TmuxWaitFormatter = {
    waitApprove: (s) => t('convo.waitApprove', { s }),
    waitAnswer: (s) => t('convo.waitAnswer', { s }),
    questionText,
    waitKindLabel,
  }
  const tmuxLabelInputs: TmuxLabelInput[] = []
  for (const e of entries) {
    if (!e.row || e.s.persistence !== 'tmux') continue
    const r = e.row
    const kept = e.row?.a.exited || e.s.standalone_exited ? undefined : keptConvoState(e.s.id, e.pane)
    const overlay = resolveHerdrKeptOverlay({
      herdr: {
        paneId: r.a.pane_id,
        session: r.a.session,
        lost: r.lost,
        gen: herdrRowGen(r),
      },
      kept,
    })
    const meta = e.s.meta?.t === 'tmux' ? e.s.meta : undefined
    const hostShort = meta?.host_short
    const pTitle = paneName(r.a, hostShort)
    const sessionTitle =
      ((isCodex(r.a.agent) || isAgy(r.a.agent)) && r.a.thread_title) ||
      overlay.cachedTitle ||
      pTitle ||
      readPersistedAgentTitle(r.a.session) ||
      ''
    tmuxLabelInputs.push({
      key: e.key,
      sessionKey: tmuxSessionGroupKey(e.s),
      hostName: e.s.host_name,
      sessionName: meta?.session || e.s.mux_session || '',
      hostShort,
      windowName: r.ws,
      windowIndex: r.wsNum,
      autoRename: r.wsAutoRename,
      paneId: r.a.pane_id,
      paneIndex: r.a.pane_index,
      currentCmd: r.a.current_cmd,
      agent: r.a.agent,
      cwd: r.a.cwd,
      paneTitle: pTitle,
      sessionTitle,
    })
  }
  const tmuxLabels = resolveTmuxRowLabels(tmuxLabelInputs, {
    hosts,
    hasAgentIcon: (a) => !!agentMark(a),
  })
  return entries.map((e): ConvoListRow => {
    const sideCurrent = currentKey !== null && e.key === currentKey
    const sideInSplit = !sideCurrent && !!splitKeys?.has(e.key)
    const placeAs = placedAs && placedAs.key === e.key ? placedAs.as : undefined
    const kept = e.row?.a.exited || e.s.standalone_exited ? undefined : keptConvoState(e.s.id, e.pane)
    if (e.row) {
      const r = e.row
      const overlay = resolveHerdrKeptOverlay({
        herdr: {
          paneId: r.a.pane_id,
          session: r.a.session,
          lost: r.lost,
          gen: herdrRowGen(r),
        },
        kept,
      })
      const liveApp = applyActivePaneLiveStatus({
        herdr: {
          paneId: r.a.pane_id,
          session: r.a.session,
          lost: r.lost,
          reconnecting: r.reconnecting,
        },
        overlay,
        keptBind: kept?.bind,
        live: liveStatuses?.[e.key],
      })
      const hostShort = e.s.meta?.t === 'tmux' ? e.s.meta.host_short : undefined
      const named =
        ((isCodex(r.a.agent) || isAgy(r.a.agent)) && r.a.thread_title) ||
        overlay.cachedTitle ||
        paneName(r.a, hostShort) ||
        readPersistedAgentTitle(r.a.session) ||
        ''
      const said = named || fallbackAgentTitle(r.a.cwd, r.a.agent) || r.a.agent
      const raw = (['blocked', 'working', 'done', 'idle', 'unknown'] as const).includes(r.a.status as AgentStatus) ? (r.a.status as AgentStatus) : 'unknown'
      const abnormalSig = exitedAgentsOn && overlay.exitAbnormal ? `${overlay.exitedAt ?? ''}:${overlay.exitReason ?? ''}` : ''
      if (abnormalSig && (sideCurrent || sideInSplit)) {
        noteAbnormalLogExitSeen(e.key, abnormalSig)
      }
      const normalConvoExited = overlay.exited && !overlay.exitAbnormal
      const endedForRow = overlay.endedCmds
      const convoRunning = overlay.convoRunning
      const rowUnavailable = r.lost || r.reconnecting
      const bgState = rowUnavailable
        ? { bg: undefined, bgChecking: false, bgN: undefined }
        : reconcileHerdrBgWithEndedNative({
            bg: r.bg,
            bgChecking: r.a.bg === 'checking',
            bgN: r.a.bg_n,
            herdrTasks: tasksOf(r),
            convoRunning,
            endedNativeAgents: overlay.endedNativeAgents,
          })
      const rec = reconcileAgentStatus({
        herdrStatus: r.bg === 'stale' && !bgState.bg ? raw : r.status,
        herdrRawStatus: raw,
        herdrSince: r.a.since,
        herdrLost: r.lost,
        herdrReconnecting: r.reconnecting,
        bg: bgState.bg,
        bgChecking: bgState.bgChecking,
        bgSince: r.a.bg_since,
        convoLive: liveApp.convoLive,
        convoAgent: liveApp.convoAgent,
        convoStatus: liveApp.convoStatus,
        convoWaitingFor: liveApp.convoWaitingFor,
        convoWorkingSince: liveApp.convoWorkingSince,
        convoExited: exitedAgentsOn ? overlay.exited : normalConvoExited,
        convoExitedAt: exitedAgentsOn ? overlay.exitedAt : (normalConvoExited ? overlay.exitedAt : undefined),
        convoExitAbnormal: exitedAgentsOn ? overlay.exitAbnormal : undefined,
        herdrExited: exitedAgentsOn ? r.a.exited : undefined,
        herdrExitAbnormal: exitedAgentsOn ? r.a.exit_abnormal : undefined,
        abnormalExitSeen: exitedAgentsOn ? (r.a.exited ? r.a.status === 'idle' : (sideCurrent || sideInSplit || (!!abnormalSig && isAbnormalLogExitSeen(e.key, abnormalSig)))) : undefined,
        tmux: e.s.persistence === 'tmux',
      })
      const rawSt = rec.sideStatus
      const bg = rec.bg
      const interrupted =
        !r.lost &&
        !r.reconnecting &&
        !bg &&
        rawSt !== 'working' &&
        rawSt !== 'blocked' &&
        (!!r.a.interrupted || overlay.interrupted)
      const st = interrupted && rawSt === 'done' ? 'idle' : rawSt
      const since = rec.since
      const bgInfo = resolveAgentBgTasks({
        herdrTasks: tasksOf(r),
        convoRunning,
        endedCmds: endedForRow,
        endedNativeAgents: overlay.endedNativeAgents,
        rawCmds: rawCmdsOf(r),
        lost: rowUnavailable,
      })
      const tasks = bgInfo.tasks
      const cmds = liveRowCmds(tasks, { rawCmds: cmdsOf(r), endedCmds: endedForRow, turnOver: st === 'done' || st === 'idle', blocked: st === 'blocked', lost: rowUnavailable })
      const parentKey = r.lost || !r.a.parent_pane ? undefined : agentKey(e.s, r.a.parent_pane)
      const sameWsParent = !!parentKey && wsByKey.get(parentKey) === r.wsId
      const waitKind = r.lost || bg || st !== 'blocked' ? undefined : r.a.wait_kind || waitKindOfKept(e.s.id, e.pane, r.a.since)
      const scr = r.lost || bg || st !== 'blocked' ? undefined : keptScreen(e.s.id, e.pane, r.a.since)
      const waitNow =
        r.lost || bg || st !== 'blocked'
          ? undefined
          : glanceOf(e.s.id, e.pane, st, r.a.since) ||
            (e.s.persistence === 'tmux'
              ? tmuxWaitingNow(
                  {
                    screenText: scr?.text,
                    agent: r.a.agent,
                    waitingFor: overlay.convoLive ? overlay.convoWaitingFor : undefined,
                    waitKind: r.a.wait_kind,
                  },
                  waitFmt,
                )
              : tmuxWaitTextFromScreen(scr?.text, r.a.agent, waitFmt)) ||
            undefined
      const rowLabel =
        e.s.persistence === 'tmux'
          ? (() => {
              const info = tmuxRowTitleWithSource({
                sessionTitle: named,
                windowName: r.ws,
                autoRename: r.wsAutoRename,
                currentCmd: r.a.current_cmd,
                cwd: r.a.cwd,
                agent: r.a.agent,
              })
              const resolved = tmuxLabels.get(e.key)
              return {
                title: resolved?.title ?? info.title,
                where: resolved?.where ?? '',
                titleSource: info.titleSource,
              }
            })()
          : labelOf(e, said, hosts, !!named, sameWsParent)
      return {
        key: e.key,
        ...rowLabel,
        now: waitNow,
        program: r.a.agent,
        mux: sessionMuxKind(e.s),
        status: st,
        liveStatus: st,
        lost: r.lost,
        reconnecting: r.reconnecting,
        lastStatus: (r.lost || r.reconnecting) && r.last && r.last !== 'unknown' ? r.last : undefined,
        lostAt: r.lost ? r.lostAt : undefined,
        bg: bg,
        bgN: r.lost ? undefined : bgState.bgN,
        failed: failedOf(r, st) || (exitedAgentsOn && rec.exitAbnormal ? (r.a.failed || (!r.a.exited ? overlay.exitReason : undefined) || 'exit_unknown') : undefined),
        exited: exitedAgentsOn ? (rec.exited || undefined) : undefined,
        exitAbnormal: exitedAgentsOn ? (rec.exitAbnormal || undefined) : undefined,
        exitCode: exitedAgentsOn ? r.a.exit_code : undefined,
        exitSignal: exitedAgentsOn ? r.a.exit_signal : undefined,
        exitUnknownReason: exitedAgentsOn ? r.a.exit_unknown_reason : undefined,
        interrupted,
        model: r.lost ? undefined : (r.a.model || liveApp.liveModel),
        glance: r.lost || bg === 'stale' || (bg === 'running' && st !== 'done') ? undefined : () => glanceOf(e.s.id, e.pane, st, r.a.since) || (st === 'blocked' ? (waitNow ?? '') : ''),
        cmds,
        tasks,
        bgOverflow: bgInfo.overflowCount || undefined,
        since,
        waitingSince: resolveRowWaitingSince(
          e.key,
          !rowUnavailable && st === 'blocked',
          raw === 'blocked' && r.a.since && r.a.since > 0 ? r.a.since : undefined,
          now,
        ),
        createdAt: r.a.created_at,
        current: sideCurrent,
        inSplit: sideInSplit,
        placeAs,
        pinned: pinAt(e.key),
        projectKey: normalizeProjectPath(r.a.cwd),
        sessionGroup: sessionGroupOf(e, all),
        hostId: e.s.host_id,
        hostName: e.s.host_name,
        sessionGroupKey: sessionGroupKey(e.s),
        sessionGroupLegacy: legacySessionGroupOf(e, all),
        parentKey,
        lineageSource: r.lost ? undefined : r.a.lineage_source,
        waitKind,
        worktree: resolveAgentWorktreeBadge(r.a.cwd, getCachedWorktreeForDir(e.s.host_id, r.a.cwd, e.s.id), r.a.worktree) ?? undefined,
        onPick: (how) => onPick(e, how),
        ...(menuOf ? { menu: () => menuOf(e) } : {}),
      }
    }
    const keptFresh = !!kept?.bind && now - kept.at < TMUX_CMDS_FRESH
    const stFlag = keptFresh ? kept.agentStatus : undefined
    const asks = stFlag === 'waiting' ? answerable(kept?.waitingFor) : !!stFlag && !!kept?.asking
    const dialog = stFlag === 'waiting' && !asks
    const tmuxStatus: AgentStatus = asks ? 'blocked' : stFlag === 'busy' ? 'working' : stFlag === 'idle' || dialog ? 'idle' : 'unknown'
    const tmuxBg = keptFresh ? { cmds: kept.bgCmds, agents: kept.bgAgents } : tmuxBgOf(e)
    const endedForRow = keptFresh ? kept.endedCmds : undefined
    const endedNativeForRow = keptFresh ? kept.endedNativeAgents : undefined
    const convoRunning = keptFresh && kept?.available ? kept.running : undefined
    const tmuxBgInfo = resolveAgentBgTasks({
      herdrTasks: rowTasks(tmuxBg.agents, tmuxBg.cmds),
      convoRunning,
      endedCmds: endedForRow,
      endedNativeAgents: endedNativeForRow,
      rawCmds: tmuxBg.cmds,
    })
    const tmuxTasks = tmuxBgInfo.tasks
    const tmuxCmds = liveRowCmds(tmuxTasks, { rawCmds: tmuxBg.cmds, endedCmds: endedForRow, turnOver: tmuxStatus !== 'working' && tmuxStatus !== 'blocked', blocked: tmuxStatus === 'blocked' })
    const title = (keptFresh && (kept.title || kept.bind?.title)) || `${e.s.host_name} · ${sessionWhich(e.s, all)}`
    const legacyScr = tmuxStatus === 'blocked' ? keptScreen(e.s.id, e.pane ?? kept?.bind?.pane) : undefined
    const legacyNow =
      tmuxStatus === 'blocked'
        ? glanceOf(e.s.id, e.pane, tmuxStatus) ||
          tmuxWaitingNow(
            {
              screenText: legacyScr?.text,
              agent: keptFresh ? kept?.bind?.agent : undefined,
              waitingFor: keptFresh ? kept?.waitingFor : undefined,
            },
            waitFmt,
          ) ||
          undefined
        : undefined
    return {
      key: e.key,
      title,
      titleSource: keptFresh && (kept.title || kept.bind?.title) ? 'session' : 'fallback',
      where: whereOf(e, hosts, title),
      now: legacyNow,
      program: keptFresh ? kept.bind?.agent : undefined,
      model: keptFresh ? (liveStatuses?.[e.key]?.model || kept.model) : liveStatuses?.[e.key]?.model,
      mux: sessionMuxKind(e.s),
      status: e.s.state === 'reconnecting' ? 'unknown' : tmuxStatus,
      liveStatus: e.s.state === 'reconnecting' ? 'unknown' : tmuxStatus,
      reconnecting: e.s.state === 'reconnecting' || undefined,
      lastStatus: e.s.state === 'reconnecting' && tmuxStatus !== 'unknown' ? tmuxStatus : undefined,
      interrupted: keptFresh && tmuxStatus === 'idle' ? kept.interrupted : undefined,
      cmds: tmuxCmds,
      tasks: tmuxTasks,
      bgOverflow: tmuxBgInfo.overflowCount || undefined,
      since: keptFresh && tmuxStatus === 'working' ? kept.workingSince : undefined,
      waitingSince: resolveRowWaitingSince(e.key, e.s.state !== 'reconnecting' && tmuxStatus === 'blocked', undefined, now),
      current: sideCurrent,
      inSplit: sideInSplit,
      placeAs,
      pinned: pinAt(e.key),
      sessionGroup: sessionGroupOf(e, all),
      hostId: e.s.host_id,
      hostName: e.s.host_name,
      sessionGroupKey: sessionGroupKey(e.s),
      sessionGroupLegacy: legacySessionGroupOf(e, all),
      onPick: (how) => onPick(e, how),
      ...(menuOf ? { menu: () => menuOf(e) } : {}),
    }
  })
}

// The conversation of one agent, and what is sent to it. Keyed by the
// agent: nothing of another's (its draft, what was sent, a stop) carries over.
function AgentChat({ cur, statusBarHostId, splitCrossHost, splitCrossCwd, tabId, workerTabId, onWorkerInputBlockChange, workerAutoCloseBanner, onUploadingChange, entries, all, onPick, onOpenTab, previewTabKey, onPinTab: _onPinTab, onInteract, active, keysActive, isSecondary, isInSplit, externalSide, externalSideDrawerOpen, onOpenExternalSide, sharedRows, sidebarRowMenuRef, tabTitle, tabProgram, splitKey, splitDir, onSplitDirToggle, onSplitOpen, onSplitParentChild, onSplitClose, onSplitSwap, onSplitExpand, onMoveToNewWindow, onNewSubagent, onHead, onConvoReady, onLiveMark, onLiveStatus, toast, composerEnter, sent, setSent, sending, setSending, used, queuedCarry, ambiguousImageSubs, lead, onClosed, onAskResolved, onSendPeer, onStarted, onViewList, revivingKeys, onReviveEntry, restartingKeys, onRequestRestartEntry, onDismissExited, convertingKeys, onConvertAgyMode, onSetupCorraldForAcp, resolveAgyConvertFor, liveAgentsRef, starting, pendingAutoSend, onUpdatePendingAutoSend, query, onQuery }: {
  onHead?: (h: AgentsHead | null) => void
  onConvoReady?: (key: string, ready: boolean) => void
  onLiveMark?: (m: ({ key: string; clear: true } | ({ key: string; clear?: false } & LiveTabMark)) | null) => void
  onLiveStatus?: (s: ({ key: string; clear: true } | ({ key: string; clear?: false } & ActivePaneLiveStatus)) | null) => void
  cur: Entry
  statusBarHostId?: number
  splitCrossHost?: boolean
  splitCrossCwd?: boolean
  tabId?: string
  workerTabId?: string
  onWorkerInputBlockChange?: (tabId: string, blocked: boolean) => void
  workerAutoCloseBanner?: ReactNode
  onUploadingChange?: (tabId: string, uploading: boolean) => void
  entries: Entry[]
  all: SessionInfo[]
  sent: Sent[]
  setSent: (f: (ps: Sent[]) => Sent[]) => void
  sending: boolean
  setSending: (v: boolean) => void
  used: Map<string, Set<number>>
  queuedCarry: Map<string, QueuedConsumedCarry[]> // per reading: the turns that confirmed one
  ambiguousImageSubs: Map<string, Map<number, number>> // sticky latch for unresolved [Image #N] conflicts
  lead?: ReactNode
  onClosed: (key: string) => void // (a pane closed from here: this one's, or another's from its row's menu)
  onAskResolved?: (key: string) => void
  onSendPeer?: (key: string, text: string, initialIdentity?: BroadcastTargetIdentity) => Promise<ConversationSendOutcome>
  onStarted: (s: SessionInfo, pane: string, first: string, parent?: NewSubagentParent, meta?: NewAgentStartMeta) => void // (a copy of one started: gone to, its first message in its composer)
  onViewList?: () => void
  revivingKeys?: ReadonlySet<string>
  onReviveEntry?: (e: Entry, opts?: { boundAgent?: string; boundSession?: string; targetGroupId?: string }) => void | Promise<void>
  restartingKeys?: ReadonlySet<string>
  onRequestRestartEntry?: (e: Entry, opts?: { boundAgent?: string; boundSession?: string }) => void
  onDismissExited?: (e: Entry) => void | Promise<void>
  convertingKeys?: Set<string>
  onConvertAgyMode?: (
    e: Entry,
    opts: { targetMode: 'acp' | 'terminal'; openTerminalAfter?: boolean; confirmBusyToken?: string },
  ) => void | Promise<void>
  onSetupCorraldForAcp?: (hostId: number, hostName: string, reason: string) => void
  resolveAgyConvertFor?: (
    e: Entry,
    opts?: { boundAgent?: string; boundSession?: string; bindTransport?: 'terminal' | 'acp' },
  ) => AgyConvertEligibility
  liveAgentsRef?: { current: Map<string, LiveAgentHandle> }
  starting?: ArrivingAgentState<SessionInfo>
  pendingAutoSend?: PendingAutoSendRecord
  onUpdatePendingAutoSend?: (key: string, reqId: string, updater: (cur: PendingAutoSendRecord | undefined) => PendingAutoSendRecord | null) => void
  query: string // the side list's search
  onQuery: (q: string) => void
  onPick: (e: Entry, how?: PickHow) => void
  onOpenTab?: (e: Entry) => void
  previewTabKey?: string | null
  onPinTab?: (key: string) => void
  onInteract?: () => void
  active: boolean
  keysActive?: boolean
  isSecondary?: boolean
  isInSplit?: boolean
  externalSide?: boolean
  externalSideDrawerOpen?: boolean
  onOpenExternalSide?: () => void
  sharedRows: ConvoListRow[]
  sidebarRowMenuRef?: { current: ((e: Entry) => (MenuItem | null)[]) | null }
  tabTitle?: string
  tabProgram?: string
  splitKey?: string | null
  splitDir?: 'row' | 'col'
  onSplitDirToggle?: () => void
  onSplitOpen?: (e: Entry) => void
  onSplitParentChild?: (parent: Entry, child: Entry) => void
  onSplitClose?: () => void
  onSplitSwap?: () => void
  onSplitExpand?: () => void
  onMoveToNewWindow?: () => void
  onNewSubagent?: (parent: NewSubagentParent) => void
  toast: (s: string, error?: boolean, action?: ToastAction) => void
  composerEnter: string
}) {
  const kActive = keysActive ?? active
  const download = useDownload() // (a host file saved, and said so: picture.tsx)
  const { boot, me } = useSession()
  const exitedAgentsOn = !!boot.exited_agents
  // (A task its side-list row hangs under it, tapped: for the conversation to open — UI item 8.)
  const taskAsked = useTaskAsked(cur.key)
  const [portsOpen, setPortsOpen] = useState(false)
  const [shareOpen, setShareOpen] = useState(false)
  const code = useCode()
  const refreshCode = code.refresh
  const codeHost = boot.code ? cur.s.host_id : undefined
  useEffect(() => {
    if (codeHost) refreshCode([codeHost])
  }, [codeHost, refreshCode])
  const sid = cur.s.id
  const latestSession = all.find((x) => x.id === sid) ?? cur.s
  const herdr = latestSession.persistence === 'herdr'
  const isStandaloneExited = !!cur.s.standalone_exited
  const isExitedRow = isStandaloneExited || (exitedAgentsOn && !!cur.row?.a.exited)
  const [curInlineTermShown, setCurInlineTermShown] = useState(
    () => cur.s.persistence === 'herdr' && isInlineTermViewShown(cur.key),
  )
  useEffect(() => {
    const sync = () => setCurInlineTermShown(cur.s.persistence === 'herdr' && isInlineTermViewShown(cur.key))
    sync()
    return subscribeInlineTermViews(sync)
  }, [cur.s.persistence, cur.key])
  const rawConvo = useConversation(isExitedRow ? '' : sid, active && !isExitedRow, isExitedRow ? undefined : cur.pane, cur.s.host_id, curInlineTermShown)
  const convo = useMemo(
    () =>
      isExitedRow
        ? { ...rawConvo, status: 'none' as const, failing: false, entries: [], bind: undefined, title: '', running: undefined, endedCmds: undefined, bgAgents: undefined, bgCmds: undefined }
        : rawConvo,
    [isExitedRow, rawConvo],
  )
  const prevSessionState = useRef(latestSession.state)
  useEffect(() => {
    const was = prevSessionState.current
    prevSessionState.current = latestSession.state
    if (was === 'reconnecting' && latestSession.state === 'running') {
      convo.refresh()
    }
  }, [latestSession.state, convo])
  const [diagHost, setDiagHost] = useState<Host | null>(null)
  const wantConvoDiag = active && convo.status === 'none' && (convo.reason === 'unsupported' || convo.reason === 'no_reader' || convo.reason === 'no_sqlite3') && cur.s.host_id > 0
  useEffect(() => {
    if (!wantConvoDiag) return
    if (diagHost && diagHost.id === cur.s.host_id) return
    let alive = true
    void api<Host>('GET', '/api/hosts/' + cur.s.host_id)
      .then((h) => {
        if (alive) setDiagHost(h)
      })
      .catch(() => {})
    return () => {
      alive = false
    }
  }, [wantConvoDiag, cur.s.host_id, diagHost])
  const convoDiagHint = useMemo(
    () =>
      wantConvoDiag && diagHost && diagHost.id === cur.s.host_id
        ? pickConvoUnsupportedDiagHint(convo.reason, cur.s.persistence, diagHost)
        : null,
    [wantConvoDiag, diagHost, cur.s.host_id, convo.reason, cur.s.persistence],
  )
  // A title given with /rename, shown at once — the log says it when Claude
  // Code writes it, a while on (11-14) — until the log says the same, or a
  // while at most.
  const [titleNow, setTitleNow] = useState<{ of: string; title: string; until: number } | null>(null)
  const convoOf = convo.bind ? `${convo.bind.pane} ${convo.bind.session}` : ''
  const convoTitle = titleNow && titleNow.of === convoOf && titleNow.title !== convo.title && Date.now() < titleNow.until ? titleNow.title : convo.title
  const row = cur.row
  const [hostHistory, setHostHistory] = useState(false)
  const [openRunsReq, setOpenRunsReq] = useState<{ seq: number; kind: AgyRunsKind } | null>(null)
  const openRuns = (kind: AgyRunsKind) => setOpenRunsReq((prev) => ({ seq: (prev?.seq ?? 0) + 1, kind }))
  // A file the conversation names, shown in the files panel (its folder, it marked).
  const [filesAt, setFilesAt] = useState<string | null>(null)
  const [filesIn, setFilesIn] = useState(false) // (filesAt a folder to open, not a file to show in its folder)
  // A picture of its host looked at.
  const [viewing, setViewing] = useState<string | null>(null)
  const [viewSet, setViewSet] = useState<string[] | null>(null) // (the pictures sent with the one looked at, gone through there)
  // A text file of its host read in the page.
  const [reading, setReading] = useState<string | null>(null)
  const [readingEnd, setReadingEnd] = useState(false) // (looked at from its end: a command's output)
  const [readingAt, setReadingAt] = useState<LineSpan | undefined>() // (the lines it was opened at, scrolled to and marked)
  // (A path under the home folder, "~/…": made whole with the host's home
  // first. Only the latest asked is acted on, and not once the agent or the
  // page is left meanwhile: a slow first answer of the home must not open
  // an older one over a newer — review.)
  const actN = useRef(0)
  const activeNow = useRef(active)
  activeNow.current = active
  useEffect(() => void actN.current++, [sid, active])
  // (The agent's folder as it is when a relative path is acted on.)
  // (The dock's Files tab, while the conversation has one: where a text file looked at, a folder, go — dock.tsx.)
  const dock = useRef<DockSink | null>(null)
  const cwdNow = useRef<{ cwd?: string; pane?: string }>({})
  cwdNow.current = { cwd: row?.a.cwd, pane: convo.bind?.pane ?? cur.pane } // (its pane: the conversation's, or the entry's shown — never the focused one)
  const fileActs = useMemo((): FileActs => {
    const whole = (p: string, then: (p: string) => void) => {
      const n = ++actN.current
      const rel = !p.startsWith('/') && p !== '~' && !p.startsWith('~/')
      ;(rel ? underCwd(sid, cwdNow.current.cwd, cwdNow.current.pane, p) : atHome(sid, p)).then(
        (q) => n === actN.current && activeNow.current && then(q),
        (e) => n === actN.current && toast(rel ? (e instanceof Error ? e.message : String(e)) : t('convo.path.noHome'), true),
      )
    }
    // (Looked at: when a right dock exists and not tailing/log-image, route all file previews —
    // including raster images & SVGs — into the non-blocking right dock; on narrow/mobile without dock,
    // route .svg to TextPreview so it never hits /files/view 415, and preserve :line jumps for SVG source.)
    const look = (q: string, end = false, group?: string[], at?: LineSpan) =>
      !isLogPic(q) && dock.current && !end
        ? dock.current.file(q, at, group && group.length > 1 ? { group } : undefined)
        : IMAGE_EXT.test(q)
          ? (setReading(null), setViewSet(group && group.length > 1 ? group : null), setViewing(q))
          : (setViewing(null), setReadingEnd(end), setReadingAt(at), setReading(q))
    // (A picture of the log alone: no file to make whole, a picture whatever its name.)
    const showPic = (q: string, group?: string[]) =>
      !isLogPic(q) && dock.current
        ? dock.current.file(q, undefined, group && group.length > 1 ? { group } : undefined)
        : isSvgPath(q)
          ? (setViewing(null), setReadingEnd(false), setReadingAt(undefined), setReading(q))
          : (setReading(null), setViewSet(group && group.length > 1 ? group : null), setViewing(q))
    return {
      logPic: (from) => logPic(cur.pane ?? '', from),
      reveal: (p) => whole(p, (q) => (dock.current ? dock.current.files(q, false) : (setFilesIn(false), setFilesAt(q)))),
      open: (p) => whole(p, (q) => (dock.current ? dock.current.files(q, true) : (setFilesIn(true), setFilesAt(q)))),
      download: (p) => (isLogPic(p) ? download(sid, p) : whole(p, (q) => download(sid, q))),
      view: (p, group, at) =>
        isLogPic(p)
          ? showPic(p, group)
          : whole(p, (q) => (isSvgPath(q) && at ? look(q, false, group, at) : isDockImagePath(q) ? showPic(q, group) : look(q, false, group, at))),
      tail: (p) => whole(p, (q) => look(q, true)),
      thumb: (p, signal) => lookAt(sid, p, { signal }),
    }
  }, [sid, cur.pane, toast, download])
  // (Another tab shown — a terminal's — or another agent: what was opened of this one's files closes.)
  useEffect(() => {
    if (active) return
    setFilesAt(null)
    setViewing(null)
    setReading(null)
  }, [active])
  useEffectOnChange(() => {
    setFilesAt(null)
    setViewing(null)
    setReading(null)
  }, [sid])
  // Single reconciled status & background-task view shared by both the
  // conversation header and the sidebar's row for this agent.
  const convoWorkingSince = useMemo(() => (isExitedRow ? undefined : convoLastUserMs(convo.entries) ?? keptConvoState(sid, cur.pane)?.workingSince), [isExitedRow, convo.entries, sid, cur.pane])
  const liveConvoRunning = useMemo(() => {
    if (convo.status !== 'ready' || convo.failing || !convo.bind) return undefined
    if (cur.pane && convo.bind.pane !== cur.pane) return undefined
    return convo.running
  }, [convo.status, convo.failing, convo.bind, convo.running, cur.pane])
  const liveConvoEndedCmds = useMemo(() => {
    if (convo.status !== 'ready' || convo.failing || !convo.bind) return undefined
    if (cur.pane && convo.bind.pane !== cur.pane) return undefined
    return convo.endedCmds
  }, [convo.status, convo.failing, convo.bind, convo.endedCmds, cur.pane])
  const convoEndedInterrupted = useMemo(() => isInterruptedTurn(convo.entries), [convo.entries])
  const convoExitInfo = useMemo(() => classifyConvoExit(convo.entries), [convo.entries])
  const convoEndedExited = exitedAgentsOn ? convoExitInfo.exited : (convoExitInfo.exited && !convoExitInfo.abnormal)
  const convoEndedExitedAt = convoEndedExited ? convoExitInfo.at : undefined
  const convoEndedExitAbnormal = exitedAgentsOn ? convoExitInfo.abnormal : false
  const rowBgState = useMemo(() => {
    if (!row || row.lost || row.reconnecting) {
      return { bg: undefined as 'running' | 'stale' | undefined, bgChecking: false, bgN: undefined as number | undefined }
    }
    const logBound = !convo.failing && (!cur.pane || convo.bind?.pane === row.a.pane_id)
    const tmuxFallbackTasks = !herdr ? rowTasks(convo.bgAgents, convo.bgCmds) : undefined
    return reconcileHerdrBgWithEndedNative({
      bg: row.bg,
      bgChecking: row.a.bg === 'checking',
      bgN: row.a.bg_n,
      herdrTasks: tasksOf(row) ?? tmuxFallbackTasks,
      convoRunning: liveConvoRunning,
      entries: logBound ? convo.entries : undefined,
    })
  }, [row, herdr, cur.pane, convo.failing, convo.bind, convo.bgAgents, convo.bgCmds, convo.entries, liveConvoRunning])
  const reconciled = useMemo(() => {
    if (!row) return null
    const raw = (['blocked', 'working', 'done', 'idle', 'unknown'] as const).includes(row.a.status as AgentStatus) ? (row.a.status as AgentStatus) : 'unknown'
    const rowUnavailable = row.lost || row.reconnecting
    return reconcileAgentStatus({
      herdrStatus: row.bg === 'stale' && !rowBgState.bg ? raw : row.status,
      herdrRawStatus: raw,
      herdrSince: row.a.since,
      herdrLost: row.lost,
      herdrReconnecting: row.reconnecting,
      bg: rowUnavailable ? undefined : rowBgState.bg,
      bgChecking: rowBgState.bgChecking,
      bgSince: row.a.bg_since,
      convoLive: !rowUnavailable && !convo.failing && (!cur.pane || convo.bind?.pane === row.a.pane_id),
      convoAgent: convo.bind?.agent,
      convoStatus: convo.agentStatus,
      convoWaitingFor: convo.waitingFor,
      convoWorkingSince,
      convoExited: convoEndedExited,
      convoExitedAt: convoEndedExitedAt,
      convoExitAbnormal: exitedAgentsOn ? convoEndedExitAbnormal : undefined,
      herdrExited: exitedAgentsOn ? row.a.exited : undefined,
      herdrExitAbnormal: exitedAgentsOn ? row.a.exit_abnormal : undefined,
      // When the backend owns the exited state (row.a.exited), keep viewStatus =
      // 'done' until POST .../seen actually transitions row.a.status to 'idle';
      // otherwise doneHere's agent?.status === 'done' guard never fires /seen and
      // Error / Unread reappears on switching away.
      abnormalExitSeen: exitedAgentsOn ? (!row.a.exited ? true : row.a.status === 'idle') : undefined,
      tmux: cur.s.persistence === 'tmux',
    })
  }, [row, rowBgState, cur.pane, convo.failing, convo.bind, convo.agentStatus, convo.waitingFor, convoWorkingSince, convoEndedExited, convoEndedExitedAt, convoEndedExitAbnormal, exitedAgentsOn])
  // What the bar says of it: reconciled from the shared summary row (both herdr
  // and watched tmux) and the live conversation; an unwatched legacy tmux pane
  // falls back to its process file / log.
  const agent = useMemo((): ConvoAgent | null => {
    const sessReconnecting = latestSession.state === 'reconnecting' || undefined
    if (!row || !reconciled) {
      if (!herdr) {
        if (!convo.bind) return null
        const st = !convo.failing && convo.agentStatus
        // (Claude Code's session file: what it waits for. A question of the
        // log's not answered yet, where that file says nothing.)
        const asks = st === 'waiting' ? answerable(convo.waitingFor) : !!st && asking(convo.entries)
        const dialog = st === 'waiting' && !asks
        const status = convoEndedExited ? 'idle' : asks ? 'blocked' : st === 'busy' ? 'working' : st === 'idle' || dialog ? 'idle' : 'unknown'
        const rawCmds = st && st !== 'waiting' ? convo.bgCmds : undefined
        const bgTasks = resolveAgentBgTasks({ herdrTasks: rowTasks(convo.bgAgents, convo.bgCmds), convoRunning: liveConvoRunning, endedCmds: liveConvoEndedCmds, entries: !convo.failing ? convo.entries : undefined, rawCmds: convo.bgCmds, lost: sessReconnecting })
        const tasks = bgTasks.tasks
        const cmds = liveRowCmds(tasks, { rawCmds, endedCmds: liveConvoEndedCmds, turnOver: !!st && st !== 'waiting' && status !== 'working', blocked: status === 'blocked', lost: sessReconnecting })
        const interrupted = status === 'idle' && !convoEndedExited && convoEndedInterrupted
        return { hostId: cur.s.host_id, title: convoTitle || convo.bind.title, status, reconnecting: sessReconnecting, interrupted, exited: convoEndedExited, since: convoEndedExitedAt ?? convoWorkingSince, dialog, cmds, tasks, bgTasks, program: convo.bind.agent }
      }
      const fallbackProg = convo.bind?.agent || starting?.kind
      if (!fallbackProg) return null
      const st = !convo.failing && convo.agentStatus
      const asks = st === 'waiting' ? answerable(convo.waitingFor) : !!st && asking(convo.entries)
      const dialog = st === 'waiting' && !asks
      const status = asks ? 'blocked' : st === 'busy' ? 'working' : st === 'idle' || dialog ? 'idle' : 'unknown'
      const fallbackTitle =
        convoTitle ||
        convo.bind?.title ||
        starting?.label ||
        dirName(starting?.dir) ||
        agentMark(fallbackProg)?.name ||
        fallbackProg
      const bgTasks = resolveAgentBgTasks({ convoRunning: liveConvoRunning, endedCmds: liveConvoEndedCmds, entries: !convo.failing ? convo.entries : undefined, lost: sessReconnecting })
      return {
        hostId: cur.s.host_id,
        title: fallbackTitle,
        status,
        reconnecting: sessReconnecting,
        dialog,
        tasks: bgTasks.tasks,
        bgTasks,
        other: readsLog(fallbackProg) ? undefined : fallbackProg,
        program: fallbackProg,
      }
    }
    // (A Codex's: its thread's name, as the gateway has it, before its log's
    // first message, which a session imported or compacted begins with what
    // is no name.)
    const hostShort = row.s.meta?.t === 'tmux' ? row.s.meta.host_short : undefined
    const namedTitle =
      ((isCodex(row.a.agent) || isAgy(row.a.agent)) && row.a.thread_title) ||
      (convo.bind?.pane === row.a.pane_id && convoTitle) ||
      paneName(row.a, hostShort) ||
      readPersistedAgentTitle(row.a.session) ||
      ''
    const parentKey = row.lost || !row.a.parent_pane ? undefined : agentKey(cur.s, row.a.parent_pane)
    const sameWsParent = !!parentKey && entries.some((en) => en.key === parentKey && en.row?.wsId === row.wsId)
    const herdrIdentity =
      row.s.persistence === 'tmux'
        ? null
        : labelOf(
            cur,
            namedTitle || fallbackAgentTitle(row.a.cwd, row.a.agent) || row.a.agent,
            hostCount(entries),
            !!namedTitle,
            sameWsParent,
          )
    const title =
      row.s.persistence === 'tmux'
        ? tmuxRowTitle({
            sessionTitle: namedTitle,
            windowName: row.ws,
            autoRename: row.wsAutoRename,
            currentCmd: row.a.current_cmd,
            cwd: row.a.cwd,
            agent: row.a.agent,
          })
        : herdrIdentity!.title
    const where =
      row.s.persistence === 'tmux'
        ? tmuxSingleSubtitle({
            hostName: row.s.host_name,
            sessionName: (row.s.meta?.t === 'tmux' ? row.s.meta.session : '') || row.s.mux_session,
            windowName: row.ws,
            autoRename: row.wsAutoRename,
            currentCmd: row.a.current_cmd,
            title,
          })
        : herdrIdentity!.where
    const rowUnavailable = row.lost || row.reconnecting
    const stConvo = !convo.failing && convo.agentStatus
    const logBound = !rowUnavailable && !convo.failing && (!cur.pane || convo.bind?.pane === row.a.pane_id)
    const tmuxFallbackTasks = !herdr ? rowTasks(convo.bgAgents, convo.bgCmds) : undefined
    const tmuxFallbackRawCmds = !herdr ? convo.bgCmds : undefined
    const tmuxFallbackCmds = !herdr && stConvo && stConvo !== 'waiting' ? convo.bgCmds : undefined
    const bgTasks = resolveAgentBgTasks({
      herdrTasks: tasksOf(row) ?? tmuxFallbackTasks,
      convoRunning: liveConvoRunning,
      endedCmds: liveConvoEndedCmds,
      entries: logBound ? convo.entries : undefined,
      rawCmds: rawCmdsOf(row) ?? tmuxFallbackRawCmds,
      lost: rowUnavailable,
    })
    const tasks = bgTasks.tasks
    const trailingTrouble = logBound ? trailingTroubleOf(convo.entries) : undefined
    const interrupted =
      !rowUnavailable &&
      !reconciled.bg &&
      reconciled.viewStatus !== 'working' &&
      reconciled.viewStatus !== 'blocked' &&
      (!!row.a.interrupted || (logBound && convoEndedInterrupted))
    const viewStatus = interrupted && reconciled.viewStatus === 'done' ? 'idle' : reconciled.viewStatus
    const cmds = liveRowCmds(tasks, { rawCmds: cmdsOf(row) ?? tmuxFallbackCmds, endedCmds: liveConvoEndedCmds, turnOver: reconciled.sideStatus === 'done' || reconciled.sideStatus === 'idle', blocked: reconciled.sideStatus === 'blocked', lost: rowUnavailable })
    const failed = failedOf(row, viewStatus, !interrupted ? trailingTrouble : undefined) || (exitedAgentsOn && reconciled.exitAbnormal ? (row.a.failed || 'exit_unknown') : undefined)
    const exitUnknown = exitedAgentsOn && !!reconciled.exited && !reconciled.exitAbnormal && row.a.exit_code === undefined && !row.a.exit_signal
    return { hostId: cur.s.host_id, where, cwd: row.a.cwd, title, status: viewStatus, lost: row.lost, reconnecting: row.reconnecting || sessReconnecting, interrupted, exited: reconciled.exited, exitAbnormal: reconciled.exitAbnormal, exitUnknown: exitUnknown || undefined, exitUnknownReason: exitUnknown ? row.a.exit_unknown_reason : undefined, exitCode: exitedAgentsOn ? row.a.exit_code : undefined, exitSignal: exitedAgentsOn ? row.a.exit_signal : undefined, since: reconciled.since, bg: reconciled.bg, bgN: rowUnavailable ? undefined : rowBgState.bgN, failed, dialog: reconciled.dialog, cmds, tasks, bgTasks, other: readsLog(row.a.agent) ? undefined : row.a.agent, program: row.a.agent }
  }, [cur.s.host_id, latestSession.state, cur.pane, herdr, row, rowBgState, reconciled, convo.bind, convo.agentStatus, convo.waitingFor, convo.bgCmds, convo.bgAgents, convo.failing, convoTitle, convo.entries, liveConvoRunning, liveConvoEndedCmds, starting, convoEndedInterrupted, convoEndedExited, convoEndedExitedAt, convoWorkingSince, exitedAgentsOn])
  // (The tab of the agents' page says which conversation is in front.)
  useEffect(() => {
    if (!agent) {
      onHead?.(null)
    } else {
      const d = resolveAgentDisplayStatus({
        status: agent.status,
        bg: agent.bg,
        cmds: agent.cmds,
        tasks: agent.tasks,
        bgOverflow: agent.bgTasks?.overflowCount,
        failed: agent.failed,
        lost: agent.lost,
        reconnecting: agent.reconnecting,
      })
      const headStatus =
        d.primary === 'bg' || d.primary === 'stale'
          ? 'bg'
          : agent.interrupted && d.primary !== 'working' && d.primary !== 'blocked' && d.primary !== 'failed'
            ? 'interrupted'
            : d.primary
      onHead?.({
        title: agent.title ?? '',
        program: agent.program,
        status: headStatus,
      })
    }
    return () => onHead?.(null) // (none in front any more — the last closed, its session gone: the tab says so)
  }, [onHead, agent?.title, agent?.program, agent?.status, agent?.bg, agent?.cmds, agent?.tasks, agent?.bgTasks?.overflowCount, agent?.failed, agent?.lost, agent?.reconnecting, agent?.interrupted]) // eslint-disable-line react-hooks/exhaustive-deps
  // (Report the reconciled front-agent status mark back to AgentsChat so the front tab always matches its sidebar row.)
  const liveRowStatus = row ? (reconciled ? reconciled.sideStatus : row.status) : (agent?.status ?? 'unknown')
  const liveRowGen = row ? herdrRowGen(row) : undefined
  const liveRowRound = row?.a.round
  const liveRowSession = row?.a.session
  const liveRowRawStatus = row?.a.status
  const liveRowDisplay = row
    ? (() => {
        const rowUnavailable = row.lost || row.reconnecting
        const liveLogBound = !rowUnavailable && !convo.failing && (!cur.pane || convo.bind?.pane === row.a.pane_id)
        const bgInfo = agent?.bgTasks ?? resolveAgentBgTasks({ herdrTasks: tasksOf(row), convoRunning: liveConvoRunning, endedCmds: liveConvoEndedCmds, entries: liveLogBound ? convo.entries : undefined, rawCmds: rawCmdsOf(row), lost: rowUnavailable })
        const mergedTasks = agent ? agent.tasks : bgInfo.tasks
        const mergedCmds = agent ? agent.cmds : liveRowCmds(mergedTasks, { rawCmds: cmdsOf(row), endedCmds: liveConvoEndedCmds, turnOver: liveRowStatus === 'done' || liveRowStatus === 'idle', blocked: liveRowStatus === 'blocked', lost: rowUnavailable })
        const liveTrailingTrouble = liveLogBound && !agent?.interrupted ? trailingTroubleOf(convo.entries) : undefined
        const d = resolveAgentDisplayStatus({
          status: liveRowStatus,
          bg: reconciled ? reconciled.bg : (rowUnavailable ? undefined : rowBgState.bg),
          cmds: mergedCmds,
          tasks: mergedTasks,
          bgOverflow: bgInfo.overflowCount,
          failed: failedOf(row, liveRowStatus as AgentStatus, liveTrailingTrouble),
          lost: row.lost,
          reconnecting: row.reconnecting,
        })
        const bgNote =
          (d.primary === 'done' || d.primary === 'failed') && d.hasBg
            ? formatBgRunningNote(countBgWork({ bgN: rowBgState.bgN, cmds: mergedCmds, tasks: mergedTasks, bgOverflow: bgInfo.overflowCount }), t, 'agentTabs.status.bg')
            : undefined
        return { mark: d.mark, bgNote }
      })()
    : { mark: resolveAgentDisplayStatus({ status: liveRowStatus, cmds: agent?.cmds ?? tmuxBgOf(cur).cmds, tasks: agent?.tasks, reconnecting: latestSession.state === 'reconnecting' }).mark, bgNote: undefined }
  useEffect(() => {
    if (!onLiveMark) return
    if (!active) {
      onLiveMark({ key: cur.key, clear: true })
      return
    }
    onLiveMark({
      key: cur.key,
      status: liveRowStatus,
      mark: liveRowDisplay.mark,
      bgNote: liveRowDisplay.bgNote,
      active: true,
      herdrGen: liveRowGen,
      round: liveRowRound,
      session: liveRowSession,
      rawStatus: liveRowRawStatus,
    })
    return () => onLiveMark({ key: cur.key, clear: true })
  }, [onLiveMark, active, cur.key, liveRowStatus, liveRowDisplay.mark, liveRowDisplay.bgNote, liveRowGen, liveRowRound, liveRowSession, liveRowRawStatus])
  useEffect(() => {
    if (!onLiveStatus) return
    if (!active || convo.failing || !convo.bind || !convo.bind.pane) {
      onLiveStatus({ key: cur.key, clear: true })
      return
    }
    onLiveStatus({
      key: cur.key,
      paneId: convo.bind.pane,
      session: convo.bind.session || undefined,
      pid: convo.bind.pid || undefined,
      start: convo.bind.start || undefined,
      agent: convo.bind.agent || undefined,
      agentStatus: convo.agentStatus,
      waitingFor: convo.waitingFor,
      workingSince: convoWorkingSince,
      model: convo.meta?.model || undefined,
    })
    return () => onLiveStatus({ key: cur.key, clear: true })
  }, [onLiveStatus, active, cur.key, convo.failing, convo.bind, convo.agentStatus, convo.waitingFor, convoWorkingSince, convo.meta?.model])
  // A finished one looked at here is seen: the gateway keeps it, so it is
  // no longer "done" in any browser (herdr's own word goes only with its
  // pane focused in herdr). Not while the page is behind another.
  // (Of the round it is done in, as told: a word that comes late, after
  // another round, marks nothing; a round after it is marked in its turn.)
  // (Not while what it left running is read for, nor while it is out.)
  // (What this tmux session's agent left running, kept for its row: see
  // tmuxCmds. Only as of a read this view made while looked at, this time —
  // a view brought back shows what it read before, till it reads again —
  // and dated by that read: as the agent's words change, and as the view
  // goes (reads that change nothing change no state). review483–486)
  const tmuxKeyNow = !herdr && !cur.pane ? cur.key : ''
  const tmuxCmdsNow = agent?.cmds
  const tmuxAgentsNow = !herdr && convo.agentStatus !== 'waiting' ? convo.bgAgents : undefined
  const lookedSince = useRef(0)
  useEffect(() => {
    if (active) lookedSince.current = Date.now()
  }, [active])
  const readAt = convo.readAt
  useEffect(() => {
    if (!tmuxKeyNow || !active || convo.status === 'loading' || convo.failing) return
    const key = tmuxKeyNow
    const keep = () => {
      const at = readAt()
      if (at < lookedSince.current) return // (none read since it was brought back)
      keepTmuxBg(tmuxCmds, key, tmuxCmdsNow, tmuxAgentsNow, at)
    }
    keep()
    return keep
  }, [tmuxKeyNow, tmuxCmdsNow, tmuxAgentsNow, convo.status, convo.okAt, convo.failing, active, readAt])
  // (Seen only once its conversation is in front and read afresh since it was
  // gone to — what was kept from before shows at once, and is no proof the
  // person sees what it did since; not while it fails to load — review B02.)
  // (A visit begins again when the page comes back to the front, the agents
  // page is gone back to, or this one finishes another round: each needs a
  // read of its own — review of 97ebccc.)
  const [visibleAt, setVisibleAt] = useState(() => Date.now())
  useEffect(() => {
    const on = () => !document.hidden && setVisibleAt(Date.now())
    document.addEventListener('visibilitychange', on)
    return () => document.removeEventListener('visibilitychange', on)
  }, [])
  useEffect(() => void (active && setVisibleAt(Date.now())), [active])
  const shownSince = useRef({ key: '', at: 0 })
  const visit = [cur.key, cur.s.id, row?.a.round ?? 0, row?.a.session ?? '', row?.a.instance_id ?? ''].join(' ')
  if (shownSince.current.key !== visit) shownSince.current = { key: visit, at: Date.now() }
  const shownAt = useShownAt() // (shown again from a tab behind: a read before then is not of this showing)
  const freshSince = Math.max(shownSince.current.at, visibleAt, shownAt)
  // (Both 'ready' and 'none' require a fresh same-generation read via readAt >= freshSince,
  // so a cross-generation `available: false` response cannot mark a newer round seen before
  // its own conversation check completes; leaving early before a slow read finishes is
  // handled by doneVisit -> seenIfNone below.)
  const seenRound = row?.a.round ?? 0
  const canSeen =
    (herdr || cur.s.persistence === 'tmux') &&
    !!row &&
    seenRound > 0 &&
    (isStandaloneExited || !cur.s.id.startsWith('obs_'))
  const doneStatus = row ? agent?.status === 'done' : !agent || agent.status === 'idle' || agent.status === 'unknown'
  const heldUnreadHere = manuallyUnreadKeys.has(cur.key)
  useEffect(() => {
    if (!active) manuallyUnreadKeys.delete(cur.key)
  }, [active, cur.key])
  useEffect(() => {
    const k = cur.key
    return () => {
      manuallyUnreadKeys.delete(k)
    }
  }, [cur.key])
  const exitedAbnormalDone = exitedAgentsOn && !!(row?.a.exited && row.a.exit_abnormal && row.a.status === 'done')
  const exitedRowDone = exitedAgentsOn && !!(row?.a.exited && row.a.status === 'done')
  const seenConvoReady =
    isExitedRow ||
    ((exitedAbnormalDone || exitedRowDone) && !convo.failing && (convo.status === 'none' || convo.status === 'ready')) ||
    canMarkConvoSeen({ status: convo.status, failing: convo.failing, readAt: convo.readAt(), freshSince })
  const inboxConvoReady = isWorkbenchConvoReadyForAutoArchive({
    isExitedRow,
    rowStatus: row?.status,
    status: convo.status,
    failing: convo.failing,
    readAt: convo.readAt(),
    freshSince,
    heldUnread: heldUnreadHere,
    someoneHere: true,
  })
  useEffect(() => {
    if (!onConvoReady) return
    onConvoReady(cur.key, active && inboxConvoReady)
    return () => onConvoReady(cur.key, false)
  }, [onConvoReady, cur.key, active, inboxConvoReady])
  const doneHere = canSeen && active && !heldUnreadHere && !document.hidden && someoneHere() && seenConvoReady && !row.lost && row.status === 'done' && row.a.status === 'done' && doneStatus && row.bg !== 'stale' && row.a.bg !== 'checking' ? { pane: row.a.pane_id, round: row.a.round ?? 0, session: row.a.session ?? '', instanceId: row.a.instance_id ?? '', hostId: cur.s.host_id, standalone: isStandaloneExited, fresh: freshSince } : undefined
  const doneKey = doneHere && JSON.stringify(doneHere)
  // (Done and in front, its fresh read not in yet: looked at again every 2s —
  // a read that brought nothing new draws nothing, so nothing else asks.)
  const [, recheck] = useReducer((n: number) => n + 1, 0)
  const awaitingRead =
    active &&
    !heldUnreadHere &&
    !!row &&
    !row.lost &&
    row.bg !== 'stale' &&
    row.status === 'done' &&
    ((canSeen && !doneHere && row.a.status === 'done') || (!inboxConvoReady && !convo.failing))
  useEffect(() => {
    if (!awaitingRead) return
    const timer = setInterval(recheck, 2000)
    return () => clearInterval(timer)
  }, [awaitingRead])
  useEffect(() => {
    if (!doneKey) return
    const { pane, round, session, instanceId, hostId, standalone } = JSON.parse(doneKey) as { pane: string; round: number; session: string; instanceId: string; hostId: number; standalone: boolean }
    seenSent.current = JSON.stringify({ sid, pane, round, session, instanceId })
    if (standalone && instanceId) {
      api('POST', '/api/exited-agents/seen', { instance_id: instanceId, host_id: hostId, round, session })
        .then(() => readSessionsNow())
        .catch(() => {})
      return
    }
    if (!sid || sid.startsWith('obs_') || !(round > 0)) return
    api(
      'POST',
      `/api/sessions/${sid}/herdr/panes/${encodeURIComponent(pane)}/seen`,
      exitedAgentsOn ? { round, session, instance_id: instanceId } : { round, session },
    )
      .then(() => readSessionsNow())
      .catch(() => {})
  }, [sid, doneKey])
  // Gone on from a "done" one before its conversation came (a read there
  // can take seconds: a Codex that keeps no log open, say), after it was in
  // front a moment: what it is is read afterwards, and where there is no
  // conversation to read — all its view would have shown — the round it was
  // in front for is marked seen. One with a conversation is not: that is to
  // be seen. (The gateway marks nothing of a round over meanwhile.)
  const doneVisit = canSeen && active && !heldUnreadHere && !document.hidden && !row.lost && !isExitedRow && row.status === 'done' && row.a.status === 'done' && doneStatus && row.bg !== 'stale' ? JSON.stringify({ sid, pane: row.a.pane_id, round: row.a.round ?? 0, session: row.a.session ?? '', instanceId: row.a.instance_id ?? '' }) : ''
  const seenSent = useRef('')
  const convoStatus = useRef(convo.status)
  convoStatus.current = convo.status
  const activeNowRef = useRef(active)
  activeNowRef.current = active
  useEffect(() => {
    if (!doneVisit) return
    const began = Date.now()
    return () => {
      // P1-07: when cleanup fires because workbench froze (switched to /inbox or /t),
      // activeNowRef.current is already false — never auto-mark hidden workbench panes seen.
      if (!activeNowRef.current) return
      // (Whatever showed instead of a conversation — reading, none, a read
      // refused while the host was busy — is read afresh: only one shown is
      // left to the view's own rule.)
      // (Nor where nobody was at the window as it went — hidden, say, with no one there.)
      if (seenSent.current === doneVisit || convoStatus.current === 'ready' || Date.now() - began < NONE_SEEN_AFTER_MS || !someoneHere()) return
      seenIfNone(JSON.parse(doneVisit))
    }
  }, [doneVisit])
  // Looked at while its subagents have been out too long: no longer among
  // those to look at, on this device (see agents.ts withBg).
  const staleAt = herdr && active && row && !row.lost && row.bg === 'stale' ? (row.a.bg_since ?? 0) : 0
  const staleOf = row?.key ?? ''
  useEffect(() => {
    if (!staleAt) return
    const mark = () => !document.hidden && ackBg(staleOf, staleAt)
    mark()
    document.addEventListener('visibilitychange', mark)
    return () => document.removeEventListener('visibilitychange', mark)
  }, [staleOf, staleAt])
  // (A new conversation, its log not written yet, takes its first message.)
  const bound = (convo.status === 'ready' || (convo.status === 'none' && convo.reason === 'no_log')) && !!convo.bind && (!herdr || convo.bind.pane === cur.pane)
  // (The answer card reads the pane's screen: it needs no log read.)
  // (An answer card: herdr's, or, where Claude Code's file says it waits for an answer, the conversation's.)
  const waitsFor = herdr ? !!row && agent?.status === 'blocked' && !agent.other : !!convo.bind && convo.agentStatus === 'waiting' && answerable(convo.waitingFor)
  // (Claude Code's and Devin's, their process known: through the conversation,
  // which checks on the host, right before the keys, that this process still
  // waits for an answer on the screen shown (and for Devin, its session lock);
  // Codex/Agy/OpenCode in tmux likewise. Another agent in herdr: herdr's.)
  const viaConvo = !!convo.bind && (convo.bind.agent === 'claude' || convo.bind.agent === 'devin' ? !herdr || convo.bind.pane === row?.a.pane_id : (convo.bind.agent === 'codex' || convo.bind.agent === 'agy' || convo.bind.agent === 'opencode') && !herdr)
  // What the log says it asks: the agent's last row, where that is a
  // question of Claude Code's or a plan not come back (anything after it,
  // a message of the person's above all: none).
  const asked = useMemo(() => {
    for (let i = convo.entries.length - 1; i >= 0; i--) {
      const e = convo.entries[i]
      if (e.gone || (e.role === 'note' && !e.parts.some((p) => p.text))) continue // (a notice: troubles, events)
      if (e.role !== 'assistant') return undefined
      const last = e.parts[e.parts.length - 1]?.tool
      if (last && !last.done && (last.name === 'AskUserQuestion' || last.name === 'ExitPlanMode')) return last
      // (Codex's plan: words of its after it in the same message — review p4-3.)
      const plan = e.parts.findLast((p) => p.tool)?.tool
      return plan && !plan.done && plan.name === 'ExitPlanMode' && convo.bind?.agent === 'codex' ? plan : undefined
    }
    return undefined
  }, [convo.entries, convo.bind?.agent])
  // (Any call of the agent's not come back yet: what a permission is of.)
  const pendingCall = useMemo(() => {
    for (let i = convo.entries.length - 1; i >= 0; i--) {
      const e = convo.entries[i]
      if (e.gone || (e.role === 'note' && !e.parts.some((p) => p.text))) continue
      if (e.role !== 'assistant') return undefined
      const last = e.parts[e.parts.length - 1]?.tool
      return last && !last.done ? last : undefined
    }
    return undefined
  }, [convo.entries])
  const waitingEntrySeq = useMemo(() => {
    for (let i = convo.entries.length - 1; i >= 0; i--) {
      const e = convo.entries[i]
      if (e.gone || (e.role === 'note' && !e.parts.some((p) => p.text))) continue
      if (e.role !== 'assistant') return 0
      const last = e.parts[e.parts.length - 1]?.tool
      if (last && !last.done) return e.seq
      const plan = e.parts.findLast((p) => p.tool)?.tool
      if (plan && !plan.done && plan.name === 'ExitPlanMode' && convo.bind?.agent === 'codex') return e.seq
      return 0
    }
    return 0
  }, [convo.entries, convo.bind?.agent])
  const replyTo = useMemo(
    () => {
      let to = viaConvo && convo.bind ? convoTarget(sid, convo.bind, cur.s.persistence === 'tmux' || cur.s.persistence === 'herdr') : herdr && row ? herdrTarget(sid, row.a) : null
      // (OpenCode's in herdr, answered by herdr: where what it asks is not
      // made out, its terminal here as it is — not its screen as words.)
      const b = convo.bind
      if (to && !to.live && b && (b.agent === 'opencode' || b.agent === 'agy' || b.agent === 'devin') && (!herdr || b.pane === row?.a.pane_id)) {
        to = { ...to, live: { sid, allowPty: herdr && b.agent !== 'agy', press: () => ({ pane: b.pane, pid: b.pid, start: b.start, session: b.session }) } }
      }
      // (The host it runs on, for the card's offer of Claude Code's question hook
      // there — terminal/askHook.tsx: only for one whose log is read, so found
      // under ~/.claude, the settings the hook goes in — review535-8.)
      return to && viaConvo && convo.bind ? { ...to, host: { id: cur.s.host_id, name: cur.s.host_name } } : to
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [viaConvo, herdr, cur.s.persistence, cur.s.host_id, cur.s.host_name, sid, row?.a.pane_id, row?.a.agent, convo.bind?.pane, convo.bind?.pid, convo.bind?.start, convo.bind?.session, convo.bind?.agent],
  )
  const working = agent?.status === 'working'
  // (Answered from the card: till the agent's state moves on — read every few
  // seconds — the page says so, not "answer the question above".)
  const [answered, setAnswered] = useState(false)
  const [answeredGrace, setAnsweredGrace] = useState<PostAnswerGraceSnapshot | null>(null)
  const bindKey = convo.bind ? `${convo.bind.pane} ${convo.bind.pid} ${convo.bind.start} ${convo.bind.session}` : ''
  const liveSendCtxRef = useRef({
    sid,
    hostId: cur.s.host_id,
    terminalId: cur.row?.a.terminal_id,
    bind: convo.bind,
    gen: convo.gen,
    entries: convo.entries,
    queued: convo.queued,
  })
  liveSendCtxRef.current = {
    sid,
    hostId: cur.s.host_id,
    terminalId: cur.row?.a.terminal_id,
    bind: convo.bind,
    gen: convo.gen,
    entries: convo.entries,
    queued: convo.queued,
  }
  const initialBindWaitersRef = useRef<Set<() => void>>(new Set())
  useEffect(() => {
    if (initialBindWaitersRef.current.size === 0) return
    for (const fn of [...initialBindWaitersRef.current]) fn()
  }, [sid, cur.s.host_id, cur.row?.a.terminal_id, convo.bind, convo.gen, convo.entries, convo.queued])
  // (A Codex's first message goes before its session is known: sent to the
  // zero one, it is of the session the same process then has.)
  const zeroKey = convo.bind ? `${convo.bind.pane} ${convo.bind.pid} ${convo.bind.start} ${NO_SESSION}` : ''
  const procBindKey = convo.bind ? `${convo.bind.pane} ${convo.bind.pid} ${convo.bind.start}` : ''
  const ofThis = (bind: string) => bind === bindKey || (!!zeroKey && bind === zeroKey)
  const ofThisNow = useRef(ofThis)
  ofThisNow.current = ofThis

  const pins = usePrefs().pinnedAgents
  const rowMenu = useRef<(e: Entry) => (MenuItem | null)[]>(() => [])
  const rows = sharedRows
  const prevPeerTitlesRef = useRef<Map<string, string> | null>(null)
  const peerTitles = useMemo(() => {
    const next = buildPeerTitles(
      entries.map((e, i) => ({
        key: e.key,
        sessionId: e.s.id,
        pane: e.pane,
        isHerdr: !!e.row,
        lost: e.row?.lost,
        title: rows[i]?.title ?? '',
      })),
      all,
      { herdr: agentKey, tmux: tmuxKey },
    )
    const prev = prevPeerTitlesRef.current
    if (prev && prev.size === next.size) {
      let same = true
      for (const [k, v] of next) {
        if (prev.get(k) !== v) {
          same = false
          break
        }
      }
      if (same) return prev
    }
    prevPeerTitlesRef.current = next
    return next
  }, [entries, rows, all])
  const openPeerCtxRef = useRef({ entries, all, onPick })
  openPeerCtxRef.current = { entries, all, onPick }
  const openPeer = useCallback(
    (sessionId: string, pane: string | undefined, how?: PeerPickHow, href?: string) => {
      let stable: ReturnType<typeof parseStableSessionIdentity>
      if (href) {
        try {
          stable = parseStableSessionIdentity(new URL(href, 'https://corral.local').searchParams)
        } catch {
          /* ignore */
        }
      }
      const { entries: curEntries, all: curAll, onPick: curOnPick } =
        typeof openPeerCtxRef !== 'undefined' ? openPeerCtxRef.current : { entries, all, onPick }
      const target = resolveAgentDeepLink(curEntries, curAll, { s: sessionId, pane, stable }, { exitedAgentsOn: true, tmuxKey })
      if (target) {
        curOnPick(target, how)
        return
      }
      const fallbackHref = href || peerHref(sessionId, pane)
      if (!fallbackHref) return
      if (how === 'tab') window.open(fallbackHref, '_blank', 'noopener')
      else window.location.assign(fallbackHref)
    },
    [],
  )
  const openSubagentPane = useCallback((sessionId: string, pane: string) => {
    const { entries: curEntries, all: curAll, onPick: curOnPick } =
      typeof openPeerCtxRef !== 'undefined' ? openPeerCtxRef.current : { entries, all, onPick }
    const target = resolveAgentDeepLink(curEntries, curAll, { s: sessionId, pane }, { exitedAgentsOn: true, tmuxKey })
    if (target) {
      curOnPick(target)
      return
    }
    const href = peerHref(sessionId, pane)
    if (href) navigate(href)
  }, [])

  // Stop and "send now": pressed by the gateway in the agent's pane, for the
  // process the conversation shows; what became of it is said for a while.
  const [said, setSaid] = useState<{ what: 'stop' | 'now'; text: string; busy: boolean; n: number; bind: string; took?: boolean } | null>(null)
  const saidN = useRef(0)
  // (A stop that took — the agent no longer at work — is said a moment more,
  // not the full while: else "stop sent" stood over its next turn, begun at
  // once, as if that one were being stopped. Once seen to take, so it stays:
  // its next turn, begun meanwhile, does not keep it up.)
  if (said?.what === 'stop' && !said.busy && !said.took && agent?.status !== 'working') setSaid({ ...said, took: true })
  useEffect(() => {
    if (!said || said.busy) return
    const timer = setTimeout(() => setSaid((s) => (s?.n === said.n ? null : s)), said.took ? 1500 : said.what === 'stop' ? 15000 : 8000)
    return () => clearTimeout(timer)
  }, [said])
  const liveUiNow = useRef({ waits: false, panelOpen: false })
  const dismissedLiveRef = useRef<Map<string, string>>(new Map())
  const endSeqNow = useRef(0)
  const agentStatusNow = useRef<string | undefined>(undefined)
  const agentKindNow = useRef<string | undefined>(undefined)
  const activeBlockerNow = useRef<TerminalBlockerState | null>(null)
  const checkBlockerNow = useRef<(() => void) | null>(null)
  const interruptEntriesNow = useRef(convo.entries)
  interruptEntriesNow.current = convo.entries
  const interruptQueuedNow = useRef(convo.queued)
  interruptQueuedNow.current = convo.queued
  const interruptSentNow = useRef(sent)
  interruptSentNow.current = sent
  const interruptRoundNow = useRef(row?.a.round)
  interruptRoundNow.current = row?.a.round
  const interruptBindKeyNow = useRef(bindKey)
  interruptBindKeyNow.current = bindKey
  const interruptOfThisNow = useRef(ofThis)
  interruptOfThisNow.current = ofThis
  const interruptPressBodyNow = useRef<() => Record<string, unknown>>(() => ({}))
  const openCurInlineTermView = (): boolean => {
    if (
      cur.s.persistence !== 'herdr' ||
      isAcpSessionLike(cur.s, convo.bind) ||
      !liveFor(convo.bind?.agent) ||
      !convo.bind ||
      !convo.of
    ) {
      return false
    }
    setSendErr((c) => (c && c.bind === bindKey ? null : c))
    setModelSwitchErr((c) => (c && c.bind === bindKey ? null : c))
    setLiveOf(null)
    setBlocker((b) => (b && b.bind === bindKey ? { ...b, mode: 'dismissed' } : b))
    setInlineTermViewShown(cur.key, true)
    return true
  }
  const clearSurveyBlockerForBind = (targetBind: string) => {
    setBlocker((cur) => (cur && cur.bind === targetBind && cur.reason === 'proactive_feedback' ? null : cur))
  }
  const applyLive = (
    code: string | undefined,
    agentKind?: string,
    extra?: Record<string, unknown> | ScreenBlocker,
    opts?: { nonBlocking?: boolean },
  ): { action?: ToastAction; decision: ReturnType<typeof decideLiveTerminal> } => {
    const extraObj = extra as Record<string, unknown> | undefined
    const draftText = typeof extraObj?.draft === 'string' ? extraObj.draft : undefined
    const digest = typeof extraObj?.digest === 'string' ? extraObj.digest : undefined
    const screenDigest = typeof extraObj?.screen_digest === 'string' ? extraObj.screen_digest : undefined
    const workspacePath = typeof extraObj?.workspace_path === 'string' ? extraObj.workspace_path : undefined
    const trustDigest = typeof extraObj?.trust_digest === 'string' ? extraObj.trust_digest : undefined
    const surveyDigest = typeof extraObj?.survey_digest === 'string' ? extraObj.survey_digest : undefined
    const complete = extraObj?.complete === true
    const truncated = extraObj?.truncated === true
    const chevron = typeof extraObj?.chevron === 'string' ? extraObj.chevron : undefined
    const curBindKey = interruptBindKeyNow.current
    if (
      (agentKind ?? agentKindNow.current) === 'agy' &&
      (code === 'draft' || code === 'box_draft') &&
      draftText &&
      digest &&
      isInterruptedReturnedDraft({
        agent: 'agy',
        bind: curBindKey,
        draft: draftText,
        complete,
        truncated,
        chevron,
        recent: recentInterruptRef.current,
        entries: interruptEntriesNow.current,
        round: interruptRoundNow.current,
        hasNewInputAfter:
          interruptSentNow.current.some((p) => interruptOfThisNow.current(p.bind)) ||
          (interruptQueuedNow.current?.length ?? 0) > 0,
      })
    ) {
      const clearKey = `${curBindKey}:${digest}`
      if (autoClearedDraftRef.current !== clearKey) {
        autoClearedDraftRef.current = clearKey
        void api('POST', `/api/sessions/${sid}/conversation/box-draft`, { ...interruptPressBodyNow.current(), action: 'clear', digest }, { timeoutMs: PRESS_MS }).catch(() => {})
      }
      return { decision: 'none' }
    }
    const dismissedReason = dismissedLiveRef.current.get(bindKey) ?? null
    const draftComplete = extraObj?.complete === false || truncated ? false : extraObj?.complete === true ? true : undefined
    const decision = decideLiveTerminal({
      code,
      agent: agentKind,
      hasBind: !!convo.bind,
      waits: liveUiNow.current.waits,
      panelOpen: liveUiNow.current.panelOpen,
      draft: draftText,
      digest,
      screenDigest,
      workspacePath,
      trustDigest,
      surveyDigest,
      complete: typeof extraObj?.complete === 'boolean' ? extraObj.complete : undefined,
      truncated,
      dismissedReason,
    })
    if (decision === 'refresh') convo.refresh()
    else if (decision === 'survey_card' && code === 'proactive_feedback') {
      setBlocker({
        bind: bindKey,
        reason: 'proactive_feedback',
        mode: 'survey_card',
        surveyDigest,
        screenDigest,
        nonBlocking: !!opts?.nonBlocking,
        openedEndSeq: endSeqNow.current,
      })
    } else if (decision === 'trust_card' && code === 'workspace_trust') {
      setBlocker({
        bind: bindKey,
        reason: 'workspace_trust',
        mode: 'trust_card',
        workspacePath,
        trustDigest,
        screenDigest,
        openedEndSeq: endSeqNow.current,
      })
    } else if (decision === 'draft_card' && isLiveReason(code)) {
      setDraftCardError('')
      setBlocker({
        bind: bindKey,
        reason: code,
        mode: 'draft_card',
        draft: draftText,
        digest,
        screenDigest,
        draftComplete,
        openedEndSeq: endSeqNow.current,
      })
    } else if (decision === 'open' && isLiveReason(code)) {
      setSendErr((cur) => (cur && cur.bind === bindKey ? null : cur))
      setModelSwitchErr((cur) => (cur && cur.bind === bindKey ? null : cur))
      setBlocker({
        bind: bindKey,
        reason: code,
        mode: 'terminal',
        draft: draftText,
        digest,
        screenDigest,
        workspacePath,
        trustDigest,
        surveyDigest,
        draftComplete,
        openedEndSeq: endSeqNow.current,
      })
    } else if (decision === 'hint') {
      if (isLiveReason(code) && sameBlockerReason(dismissedReason, code)) {
        setBlocker((cur) =>
          cur && cur.bind === bindKey && sameBlockerReason(cur.reason, code)
            ? cur
            : {
                bind: bindKey,
                reason: code,
                mode: 'dismissed',
                draft: draftText,
                digest,
                screenDigest,
                workspacePath,
                trustDigest,
                surveyDigest,
                draftComplete,
                openedEndSeq: endSeqNow.current,
              },
        )
      }
      if (code === 'proactive_feedback') {
        convo.refresh()
        checkBlockerNow.current?.()
        return { decision }
      }
      return {
        decision,
        action: {
          label: t('convo.showTerminal'),
          run: () => {
            if ((agentKind ?? convo.bind?.agent) === 'agy' && openCurInlineTermView()) return
            setSendErr((cur) => (cur && cur.bind === bindKey ? null : cur))
            setModelSwitchErr((cur) => (cur && cur.bind === bindKey ? null : cur))
            if (activeBlockerNow.current && activeBlockerNow.current.bind === bindKey) {
              setBlocker((cur) => (cur && cur.bind === bindKey ? { ...cur, mode: 'terminal' } : cur))
            } else {
              setLiveOf(bindKey)
            }
          },
        },
      }
    }
    return { decision }
  }
  const refusal = (e: unknown, apply = true, forModel = false) => {
    if (!(e instanceof ApiError)) return errorText(e)
    if (apply) applyLive(e.code, convo.bind?.agent, e.extra)
    if (isPaneOwnershipErrorCode(e.code)) {
      convo.refresh()
      readSessionsNow()
      return errorText(e)
    }
    if (e.code === 'agent_changed') {
      convo.refresh() // (read at once: the gateway looks again for what the pane runs)
      readSessionsNow()
    }
    const agentKind = codex ? 'codex' : agy ? 'agy' : opencode ? 'opencode' : devin ? 'devin' : convo.bind?.agent
    return describeConversationRefusal(e, { agent: agentKind, hasDialog: !!agent?.dialog, forModel })
  }
  const toastRefusal = (e: unknown, forModel = false) => {
    const res = e instanceof ApiError ? applyLive(e.code, convo.bind?.agent, e.extra) : undefined
    if (res?.decision === 'draft_card' || res?.decision === 'survey_card' || res?.decision === 'trust_card' || res?.decision === 'open') return res
    toast(refusal(e, false, forModel), true, res?.action)
    return res
  }
  const [recentInterrupt, setRecentInterrupt] = useState<RecentInterrupt | null>(null)
  const recentInterruptRef = useRef<RecentInterrupt | null>(null)
  recentInterruptRef.current = recentInterrupt
  const autoClearedDraftRef = useRef<string>('')
  // Clear a previous interrupt marker once the agent finishes stopping and
  // later begins a brand-new working turn (e.g. started directly in terminal).
  const interruptIdleSeenRef = useRef<{ at: number; idle: boolean }>({ at: 0, idle: false })
  useEffect(() => {
    if (!recentInterrupt) {
      interruptIdleSeenRef.current = { at: 0, idle: false }
      return
    }
    if (interruptIdleSeenRef.current.at !== recentInterrupt.at) {
      interruptIdleSeenRef.current = { at: recentInterrupt.at, idle: !working }
      return
    }
    if (!working) {
      interruptIdleSeenRef.current.idle = true
    } else if (interruptIdleSeenRef.current.idle) {
      recentInterruptRef.current = null
      setRecentInterrupt(null)
    }
  }, [recentInterrupt, working])

  const press = (what: 'stop' | 'now') => {
    const b = convo.bind
    if (!b || (said?.busy && said.bind === bindKey)) return
    onInteract?.()
    const n = ++saidN.current
    const bind = bindKey // (what becomes of it is of that process: another in the pane shows none of it)
    const confirmedUser = interruptEntriesNow.current.findLast((e) => !e.gone && e.role === 'user')
    const confirmedUserText = confirmedUser?.parts.map((p) => p.text ?? '').join('\n') ?? ''
    // Bind recentInterrupt strictly to the confirmed logged USER_INPUT verbatim
    // (no .trim() and no unconfirmed pending fallback), so missing userSeq or
    // leading/trailing whitespace differences never authorize auto-clear.
    const lastSentText = confirmedUser ? confirmedUserText : ''
    const afterSeq = interruptEntriesNow.current[interruptEntriesNow.current.length - 1]?.seq ?? 0
    const userSeq = confirmedUser?.seq
    const stopRound = interruptRoundNow.current
    const pressAccount = authGen()
    setSaid({ what, text: t(what === 'stop' ? 'convo.stopping' : 'convo.sendingNow'), busy: true, n, bind })
    const settle = (text: string) => setSaid((cur) => (cur?.n === n ? { what, text, busy: false, n, bind } : cur))
    api('POST', `/api/sessions/${sid}/conversation/${what === 'stop' ? 'interrupt' : 'send-now'}`, { pane: b.pane, pid: b.pid, start: b.start, session: b.session }, { timeoutMs: PRESS_MS })
      .then(() => {
        if (what === 'stop') {
          const rec: RecentInterrupt = { bind, text: lastSentText, at: Date.now(), afterSeq, userSeq, round: stopRound }
          recentInterruptRef.current = rec
          setRecentInterrupt(rec)
          autoClearedDraftRef.current = ''
        } else {
          recentInterruptRef.current = null
          setRecentInterrupt(null)
        }
        settle(t(what === 'stop' ? 'convo.stopped' : 'convo.sentNow'))
        convo.refresh()
        readSessionsNow()
        clearTimeout(pressRefreshTimerRef.current)
        pressRefreshTimerRef.current = setTimeout(() => {
          if (alive.current && authGen() === pressAccount && bindKeyNow.current === bind) {
            convo.refresh()
            readSessionsNow()
          }
        }, 700)
      })
      .catch((e) => settle(refusal(e)))
  }
  const canPress = bound && working
  // A dialog of Claude Code's own open (/usage, a picker): Escape closes it,
  // pressed from here only when asked (it may be in use in the terminal),
  // and by the host only while one is still open (closed there meanwhile,
  // it would stop a turn begun since).
  const [shutting, setShutting] = useState(false)
  const closeDialog = () => {
    const b = convo.bind
    if (!b || shutting) return
    const screenDigest =
      activeBlockerNow.current?.bind === bindKey ? activeBlockerNow.current.screenDigest : undefined
    onInteract?.()
    setShutting(true)
    // (Its session file says so a moment after: read then, not at the next
    // tick; pressed again only once that read had time to come.)
    const settle = () => setTimeout(() => {
      convo.refresh()
      checkBlockerNow.current?.()
      setTimeout(() => setShutting(false), 1500)
    }, 700)
    api(
      'POST',
      `/api/sessions/${sid}/conversation/close-dialog`,
      {
        pane: b.pane,
        pid: b.pid,
        start: b.start,
        session: b.session,
        ...(screenDigest ? { screen_digest: screenDigest } : {}),
      },
      { timeoutMs: PRESS_MS },
    )
      .then(() => {
        setBlockerClearedBind(bindKey)
        settle()
      })
      .catch((e) => {
        if (e instanceof ApiError && e.code === 'no_dialog') setBlockerClearedBind(bindKey)
        else toastRefusal(e) // (closed already: the read says so)
        settle()
      })
  }
  // (What Claude Code alone has: its permission modes, its model picker, its "send now".)
  // (Bound, the agent it is bound to says; the list's, of a reading before, only till then.)
  const codex = convo.bind?.agent ? convo.bind.agent === 'codex' : !!row && isCodex(row.a.agent)
  const agy = convo.bind?.agent ? convo.bind.agent === 'agy' : !!row && isAgy(row.a.agent)
  const opencode = convo.bind?.agent ? convo.bind.agent === 'opencode' : !!row && isOpenCode(row.a.agent)
  const devin = convo.bind?.agent ? convo.bind.agent === 'devin' : !!row && isDevin(row.a.agent)
  const pi = convo.bind?.agent ? convo.bind.agent === 'pi' : !!row && isPi(row.a.agent)
  const prevHerdrStatusRef = useRef<{ pane: string; status: string }>({ pane: '', status: '' })
  useEffect(() => {
    const pane = row?.a.pane_id ?? ''
    const st = row?.a.status ?? ''
    const prev = prevHerdrStatusRef.current
    prevHerdrStatusRef.current = { pane, status: st }
    if (herdr && active && pane && prev.pane === pane && prev.status === 'working' && (st === 'done' || st === 'idle') && (devin || agy)) {
      convo.refresh()
    }
  }, [herdr, active, row?.a.pane_id, row?.a.status, devin, agy, convo.refresh])
  // (Claude Code's own keys and pickers: not Codex's, OpenCode's, Antigravity's, Devin's, nor pi's.)
  const notClaude = convo.bind?.agent ? convo.bind.agent !== 'claude' : !!row && (isCodex(row.a.agent) || isOpenCode(row.a.agent) || isAgy(row.a.agent) || isDevin(row.a.agent) || isPi(row.a.agent))
  const hostHistoryAgent = agy ? 'agy' : notClaude ? (convo.bind?.agent || row?.a.agent || 'other') : 'claude'
  const canHostHistory = hostHistorySupported(hostHistoryAgent)
  useEffect(() => {
    if (!canHostHistory && hostHistory) setHostHistory(false)
  }, [canHostHistory, hostHistory])

  // The permission mode, switched from here: Shift+Tab pressed in its pane,
  // the mode it went to read off its screen (the log says it only with the
  // next message: from then on, that is what shows). Not while it waits for
  // an answer: the key would be the question's.
  // (last: the log's last message of the person's then, of that reading; one
  // after it, or another reading, the log has said the mode since.)
  const [modeNow, setModeNow] = useState<{ mode: string; bind: string; was?: string; last: number; gen: number } | null>(null)
  const [modeBusy, setModeBusy] = useState(false)
  const lastSeq = convo.entries.findLast((e: ConvoEntry) => e.role === 'user')?.seq ?? 0
  // (A Codex's: its collaboration mode, plan or default — Shift+Tab goes from one to the other; its log says it at once.)
  const modeWas = codex ? convo.meta?.collab : convo.meta?.mode
  if (modeNow && (modeNow.bind !== bindKey || modeWas !== modeNow.was || lastSeq > modeNow.last || convo.gen !== modeNow.gen)) setModeNow(null)
  const canMode = bound && (!notClaude || codex || agy || opencode) && (convo.status === 'ready' || (agy && convo.status === 'none' && convo.reason === 'no_log')) && !!convo.meta && agent?.status !== 'blocked' && !agent?.other
  // To the mode picked: Shift+Tab on the host until its screen shows it
  // (one it was not started with is not there: it is left as it was).
  // (The log as it is when a switch is answered: what it says by then is
  // of before the switch, and goes over it only once it changes again.)
  const logNow = useRef({ bind: bindKey, was: modeWas, last: lastSeq, gen: convo.gen })
  logNow.current = { bind: bindKey, was: modeWas, last: lastSeq, gen: convo.gen }
  const pickMode = (target: string) => {
    const b = convo.bind
    if (!b || modeBusy) return
    onInteract?.()
    const bind = bindKey
    setModeBusy(true)
    const name = (m: string) => t(`convo.mode.${m}` as I18nKey)
    const shown = (mode: string) => {
      const n = logNow.current
      if (n.bind === bind) setModeNow({ mode, bind, was: n.was, last: n.last, gen: n.gen })
    }
    // (Pressed, and where it went not known: not shown as the mode it was.)
    const unknown = () => shown('unknown')
    api<{ ok: boolean; mode?: string; pressed?: boolean; missing?: boolean; incomplete?: boolean }>('POST', `/api/sessions/${sid}/conversation/mode`, { pane: b.pane, pid: b.pid, start: b.start, session: b.session, mode: target }, { timeoutMs: MODE_MS })
      .then((r) => {
        if (!r.pressed && !r.mode) return toast(t('convo.modeUnread'), true)
        clearSurveyBlockerForBind(bind)
        if (r.mode) shown(r.mode)
        else unknown()
        if (r.missing) toast(t('convo.modeMissing', { mode: name(target) }), true)
        else if (r.incomplete) toast(t('convo.modeIncomplete', { mode: name(target), now: r.mode ? name(r.mode) : name('unknown') }), true)
        else if (!r.mode) toast(t('convo.modeUnknown'))
      })
      .catch((e) => {
        // (Unless it was refused before any key went, where it is is not known.)
        if (!(e instanceof ApiError && NOTHING_PRESSED.includes(e.code))) unknown()
        toastRefusal(e)
      })
      .finally(() => setModeBusy(false))
  }

  // The model, switched from a menu of what Claude Code's picker offers (read
  // when it opens, through the picker: see convo_model.go), for this session
  // only. Only while it is at rest: the picker takes over its input.
  const [models, setModels] = useState<{ list: ModelOpt[] | null; bind: string; at?: number; unread?: boolean; error?: string; byLog?: boolean } | null>(null)
  const [modelBusy, setModelBusy] = useState(false)
  const [modelSwitchErr, setModelSwitchErr] = useState<{
    bind: string
    text: string
    model: string
    effort: string
    endSeq?: number
    entryCount?: number
    blockerBacked?: boolean
  } | null>(null)
  const [sendErr, setSendErr] = useState<{ bind: string; text: string; action?: ToastAction; endSeq: number; entryCount: number } | null>(null)
  const sendErrMetaRef = useRef<{ bind: string; text: string; blockerBacked?: boolean; code?: string; stage?: string } | null>(null)
  const [blockerClearedBind, setBlockerClearedBind] = useState('')
  const prevBlockerPresentRef = useRef<{ bind: string; present: boolean }>({ bind: '', present: false })
  const isBlockerBackedCode = (code?: string) => !!code && (isLiveReason(code) || code === 'dialog_open' || code === 'opencode_picker_open')
  const metaNowRef = useRef({ model: convo.meta?.model ?? '', effort: convo.meta?.effort ?? '' })
  metaNowRef.current = { model: convo.meta?.model ?? '', effort: convo.meta?.effort ?? '' }
  if (sendErr && sendErr.bind !== bindKey) {
    sendErrMetaRef.current = null
    setSendErr(null)
  }
  const bindKeyNow = useRef(bindKey)
  bindKeyNow.current = bindKey
  const agySlashProbeRef = useRef<{ cancel: () => void } | null>(null)
  const firstMsgRefreshTimersRef = useRef<ReturnType<typeof setTimeout>[]>([])
  const firstMsgSessionTimersRef = useRef<ReturnType<typeof setTimeout>[]>([])
  const inlineAnswerRefreshTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  const pressRefreshTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  useEffect(() => () => {
    agySlashProbeRef.current?.cancel()
    agySlashProbeRef.current = null
    clearTimeout(inlineAnswerRefreshTimerRef.current)
    clearTimeout(pressRefreshTimerRef.current)
  }, [bindKey, sid])
  useEffect(() => () => {
    for (const tm of firstMsgRefreshTimersRef.current) clearTimeout(tm)
    firstMsgRefreshTimersRef.current = []
    for (const tm of firstMsgSessionTimersRef.current) clearTimeout(tm)
    firstMsgSessionTimersRef.current = []
  }, [procBindKey, sid])
  const reportSendError = (
    sentBind: string,
    msg: string,
    action?: ToastAction,
    meta?: { blockerBacked?: boolean; code?: string; stage?: string },
  ) => {
    if (shouldToastSendError({ sameBind: bindKeyNow.current === sentBind, active: activeNow.current })) {
      toast(msg, true, action)
    } else {
      setBlockerClearedBind('')
      sendErrMetaRef.current =
        meta && (meta.blockerBacked || meta.code)
          ? { bind: sentBind, text: msg, blockerBacked: meta.blockerBacked, code: meta.code, stage: meta.stage }
          : null
      setSendErr({
        bind: sentBind,
        text: msg,
        action,
        endSeq: endSeqNow.current,
        entryCount: interruptEntriesNow.current.length,
      })
    }
  }
  if (
    modelSwitchErr &&
    shouldClearModelSwitchError(modelSwitchErr, {
      bindKey,
      model: convo.meta?.model,
      effort: convo.meta?.effort,
    })
  ) {
    setModelSwitchErr(null)
  }
  // (Said once: a switch here left the default of new sessions changed, as
  // where its request was given up and it was found after.)
  const warnedDefault = useRef(false)
  useEffect(() => {
    if (!convo.defaultChanged || warnedDefault.current) return
    warnedDefault.current = true
    toast(t('convo.err.defaultChanged'), true)
  }, [convo.defaultChanged, toast])
  const [modelNow, setModelNow] = useState<{ model: string; displayName?: string; bind: string; was?: string } | null>(null)
  if (modelNow && (modelNow.bind !== bindKey || convo.meta?.model !== modelNow.was)) setModelNow(null)
  const canModel = canSwitchModel({ bound, notClaude, codex, agy, opencode, devin, pi, convoStatus: convo.status, agentStatus: agent?.status, other: !!agent?.other })
  const ocPendingModel = isOpenCodeModelPendingSession({ bound, opencode, convoStatus: convo.status, reason: convo.reason, other: !!agent?.other })
  // How hard it is asked to think, set through Claude Code's /effort (or agy's /effort, or OpenCode's model variant, or Devin's /model effort),
  // for this session only. Offered where Claude's log has said one, or on agy/opencode/devin.
  // (effortNow: what a switch took, until the log says it — an answer
  // names the level, and /effort writes no row of its own. Dropped when
  // the conversation changes under it, or the log says another.)
  const [effortNow, setEffortNow] = useState<{ effort: string; bind: string; was?: string } | null>(null)
  const [effortBusy, setEffortBusy] = useState(false)
  if (effortNow && (effortNow.bind !== bindKey || convo.meta?.effort !== effortNow.was)) setEffortNow(null)
  const canEffort = canSwitchEffort({ bound, notClaude, agy, opencode, devin, pi, convoStatus: convo.status, metaEffort: convo.meta?.effort, agentStatus: agent?.status, other: !!agent?.other })
  const pressBody = () => {
    const b = convo.bind!
    return { pane: b.pane, pid: b.pid, start: b.start, session: b.session }
  }
  interruptPressBodyNow.current = pressBody
  // Going through a picker of its own from here (a model, an effort): that it
  // has a dialog open then is this, not a panel to show.
  const [ownPicker, setOwnPicker] = useState(0)
  const own = <T,>(p: Promise<T>): Promise<T> => {
    setOwnPicker((n) => n + 1)
    return p.finally(() => setOwnPicker((n) => n - 1))
  }
  // A panel of its own open, for longer than one of those takes to go by
  // (and a moment after it): shown here, and worked from here.
  const panelWanted = !!agent?.dialog && !!convo.bind && ownPicker === 0
  const [panelOpen, setPanelOpen] = useState(false)
  const panelShutAt = useRef(0)
  // (The terminal as it is, shown here manually when asked for. Of this agent, till closed.)
  const [liveOf, setLiveOf] = useState<string | null>(null)
  // Auto-triggered terminal blocker (native DraftCard when the terminal input draft
  // is recognized, or inline PanelWindow with explanation + auto-close when not).
  const [blocker, setBlocker] = useState<TerminalBlockerState | null>(null)
  const [draftActionBusy, setDraftActionBusy] = useState<'' | 'send' | 'clear' | 'clear_and_send'>('')
  const [draftCardError, setDraftCardError] = useState('')
  // (Before what waits on it reads it, below: effects run in order.)
  const panelHad = useRef(false)
  useEffect(() => {
    if (panelHad.current && !panelOpen) panelShutAt.current = Date.now()
    panelHad.current = panelOpen
  }, [panelOpen])
  useEffect(() => {
    if (!panelWanted) return setPanelOpen(false)
    const h = setTimeout(() => setPanelOpen(true), PANEL_AFTER_MS)
    return () => clearTimeout(h)
  }, [panelWanted, bindKey])
  const pickEffort = (level: string) => {
    if (!convo.bind || effortBusy) return
    onInteract?.()
    const bind = bindKey
    const was = convo.meta?.effort
    setModelSwitchErr(null)
    setEffortBusy(true)
    own(api<{ effort?: string }>('POST', `/api/sessions/${sid}/conversation/effort`, { ...pressBody(), effort: level }, { timeoutMs: MODEL_MS }))
      .then((r) => {
        clearSurveyBlockerForBind(bind)
        const took = r.effort || level
        setEffortNow({ effort: took, bind, was })
        toast(t('convo.effortSet', { e: t(`convo.effort.${took}` as I18nKey) }))
      })
      .catch((e) => {
        const liveRes = toastRefusal(e, true)
        if (
          liveRes?.decision !== 'open' &&
          liveRes?.decision !== 'draft_card' &&
          liveRes?.decision !== 'survey_card' &&
          liveRes?.decision !== 'trust_card'
        ) {
          const why = refusal(e, false, true)
          setBlockerClearedBind('')
          setModelSwitchErr({
            bind,
            text: why,
            model: metaNowRef.current.model,
            effort: metaNowRef.current.effort,
            endSeq: endSeqNow.current,
            entryCount: interruptEntriesNow.current.length,
            blockerBacked: e instanceof ApiError && isBlockerBackedCode(e.code),
          })
        }
      })
      .finally(() => setEffortBusy(false))
  }

  // Do not share a host-level frontend cache for Codex: Codex processes on the
  // same host may use different CODEX_HOME or provider paths while sharing the
  // same via hostname and empty auth, and the gateway already serves Codex
  // lists in one fast path (server cache or models_cache.json).
  const modelCacheKey = agy ? `agy:${cur.s.host_id}` : opencode ? `oc:${cur.s.host_id}` : devin ? `devin:${cur.s.host_id}` : bindKey
  const retryOnBusy = async <T,>(fn: () => Promise<T>, tries = 2): Promise<T> => {
    let lastErr: unknown
    for (let i = 0; i <= tries; i++) {
      try {
        return await fn()
      } catch (e) {
        lastErr = e
        if (!(e instanceof ApiError && e.code === 'busy') || i === tries) throw e
        await new Promise((r) => setTimeout(r, 600 * (i + 1)))
      }
    }
    throw lastErr
  }
  const openModels = (force = false) => {
    if (!convo.bind || modelBusy) return
    const now = Date.now()
    if (!force && !codex && models && models.bind === bindKey && models.list && now - (models.at ?? 0) < MODEL_CACHE_MS) return
    if (force) keptModelCache.delete(modelCacheKey)
    const hit = !force && !codex ? keptModelCache.get(modelCacheKey) : undefined
    if (hit && now - hit.at < MODEL_CACHE_MS) {
      setModels({ list: hit.list, bind: bindKey, at: hit.at, byLog: hit.byLog || agy || opencode || devin })
      return
    }
    const bind = bindKey
    const ckey = modelCacheKey
    setModels({ list: null, bind })
    setModelBusy(true)
    // (kept: the list as the gateway kept it, its picker not opened — which
    // of them it is on is not said with it, and is marked by the
    // conversation's own log as that goes: see rowByLog.)
    own(retryOnBusy(() => api<{ models: ModelOpt[]; kept?: boolean; effort?: string }>('POST', `/api/sessions/${sid}/conversation/models`, pressBody(), { timeoutMs: MODEL_MS })))
      .then((r) => {
        const at = Date.now()
        if (!codex && r.models?.length) keptModelCache.set(ckey, { list: r.models, at, byLog: !!r.kept })
        setModels((m) => (m?.bind === bind ? { list: r.models, bind, at, byLog: !!r.kept } : m))
        const liveCur = !r.kept ? r.models?.find((o) => o.current) : undefined
        if (liveCur && !convo.meta?.model) {
          const disp = opencode && liveCur.desc && liveCur.desc !== liveCur.label.split('/')[0] ? liveCur.desc : undefined
          setModelNow((cur) => (cur && cur.bind === bind ? cur : { model: liveCur.label, displayName: disp, bind, was: convo.meta?.model }))
        }
        if ((agy || devin) && r.effort !== undefined) setEffortNow({ effort: r.effort, bind, was: convo.meta?.effort })
      })
      .catch((e) => {
        // (Said in the menu as well as in the toast: left on "reading" it
        // would look as though the picker were still being waited for.)
        const liveRes = e instanceof ApiError ? applyLive(e.code, convo.bind?.agent, e.extra) : undefined
        const why = refusal(e, false, true)
        setModels((m) => (m?.bind === bind ? { list: null, bind, unread: true, error: why } : m))
        if (
          liveRes?.decision !== 'draft_card' &&
          liveRes?.decision !== 'survey_card' &&
          liveRes?.decision !== 'trust_card' &&
          liveRes?.decision !== 'open'
        ) {
          toast(why, true, liveRes?.action)
        }
      })
      .finally(() => setModelBusy(false))
  }
  const pickModel = (label: string, effort?: string) => {
    if (!convo.bind || modelBusy) return
    onInteract?.()
    const bind = bindKey
    const ckey = modelCacheKey
    const wasModel = convo.meta?.model
    const wasEffort = convo.meta?.effort
    const knownDisplay = opencode ? models?.list?.find((o) => o.label === label)?.desc : undefined
    setModelSwitchErr(null)
    setModelBusy(true)
    own(
      retryOnBusy(() =>
        api<{ model?: string; display_name?: string; effort?: string; restored?: boolean; unconfirmed?: boolean }>(
          'POST',
          `/api/sessions/${sid}/conversation/model`,
          { ...pressBody(), model: label, ...(effort ? { effort } : {}) },
          { timeoutMs: MODEL_MS },
        ),
      ),
    )
      .then((r) => {
        clearSurveyBlockerForBind(bind)
        const effVal = r.effort || effort || ''
        const effKey = effVal ? (`convo.effort.${effVal.toLowerCase()}` as I18nKey) : null
        const effShown = effVal ? (['none', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max'].includes(effVal.toLowerCase()) ? t(effKey!) : effVal) : ''
        const displayName = r.display_name || (knownDisplay && knownDisplay !== label.split('/')[0] ? knownDisplay : undefined)
        const modelShown = displayName || r.model || label
        toast(t('convo.modelSet', { m: effShown ? `${modelShown} · ${effShown}` : modelShown }) + (r.restored ? t('convo.modelRestored') : '') + (r.unconfirmed ? t('convo.modelUnconfirmed') : ''))
        // (Not said by its log: the list's mark is left where it was, not moved by a guess.)
        // (A list marked by the log — see rowByLog — is marked by it alone: read at once, not at the next tick,
        // for what was just switched to. Nothing is kept here of what was clicked: the log says it, as it says a
        // /model typed in the terminal.)
        if (!r.unconfirmed) {
          setModels((m) => {
            if (!m) return m
            const next = m.list && m.list.map((o) => ({ ...o, current: o.label === label }))
            if (!codex && next?.length) keptModelCache.set(ckey, { list: next, at: Date.now(), byLog: !!m.byLog })
            return { ...m, list: next }
          })
          if (codex || agy || opencode || devin || !wasModel || convo.status !== 'ready') {
            setModelNow({ model: r.model || label, displayName, bind, was: wasModel })
            if (codex || agy || opencode || devin || r.effort || effort) {
              setEffortNow({ effort: r.effort ?? effort ?? '', bind, was: wasEffort })
            }
          }
        }
        convo.refresh()
      })
      .catch((e) => {
        const liveRes = toastRefusal(e, true)
        if (
          liveRes?.decision !== 'open' &&
          liveRes?.decision !== 'draft_card' &&
          liveRes?.decision !== 'survey_card' &&
          liveRes?.decision !== 'trust_card'
        ) {
          const why = refusal(e, false, true)
          setBlockerClearedBind('')
          setModelSwitchErr({
            bind,
            text: why,
            model: metaNowRef.current.model,
            effort: metaNowRef.current.effort,
            endSeq: endSeqNow.current,
            entryCount: interruptEntriesNow.current.length,
            blockerBacked: e instanceof ApiError && isBlockerBackedCode(e.code),
          })
        }
      })
      .finally(() => setModelBusy(false))
  }

  const queueHandoffRef = useRef<QueueHandoffState | null>(null)
  const [queueHandoffTick, setQueueHandoffTick] = useState(0)
  const queueHandoffNowMs = Date.now()
  const hasPendingForThisBind = sent.some((p) => ofThis(p.bind))
  const hasActiveInterrupt = !!recentInterrupt && recentInterrupt.bind === bindKey
  const nextQueueHandoff = advanceQueueHandoffState(queueHandoffRef.current, {
    bindKey,
    convoStatus: convo.status,
    agentKind: convo.bind?.agent,
    agentStatus: agent?.status,
    agentExited: agent?.exited,
    queued: convo.queued,
    hasPending: hasPendingForThisBind,
    interrupted: hasActiveInterrupt,
    nowMs: queueHandoffNowMs,
  })
  const queueHandoffActive = isQueueHandoffActive(nextQueueHandoff, {
    bindKey,
    agentKind: convo.bind?.agent,
    agentExited: agent?.exited,
    interrupted: hasActiveInterrupt,
    nowMs: queueHandoffNowMs,
  })
  useEffect(() => {
    queueHandoffRef.current = nextQueueHandoff
    if (!queueHandoffActive || (agent?.status !== 'idle' && agent?.status !== 'done') || nextQueueHandoff.until <= 0) {
      return
    }
    const waitMs = nextQueueHandoff.until - Date.now()
    if (waitMs <= 0) {
      setQueueHandoffTick((n) => n + 1)
      return
    }
    const timer = setTimeout(() => setQueueHandoffTick((n) => n + 1), waitMs + 25)
    return () => clearTimeout(timer)
  }, [
    nextQueueHandoff.bind,
    nextQueueHandoff.readySeen,
    nextQueueHandoff.wasActiveWithQueue,
    nextQueueHandoff.until,
    nextQueueHandoff.queuedSig,
    queueHandoffActive,
    agent?.status,
    queueHandoffTick,
  ])
  const queueShown = shouldShowConvoQueue({
    convoStatus: convo.status,
    agentKind: convo.bind?.agent,
    agentStatus: agent?.status,
    agentExited: agent?.exited,
    queuedCount: convo.queued?.length ?? 0,
    queueHandoffActive,
  })
  // What was sent, until the log shows a submission after it: see sentSeen.
  // Only what the page shows goes by that; a draft is let go of by the words.
  const sentN = useRef(0)
  // What was sent and has since been seen in the log, by its words: a request
  // of its own that ends badly is no reason to type it again.
  const arrived = useRef(new Set<number>())
  useEffect(() => {
    const canReconcileSent =
      convo.status === 'ready' || (agy && convo.status === 'none' && (convo.queued?.length ?? 0) > 0)
    const key = bindKey + ' ' + convo.gen
    const existingCarry = queuedCarry.get(key) ?? []
    const existingAmbiguous = ambiguousImageSubs.get(key)
    const hasMineSent = sent.some((p) => ofThis(p.bind))
    if (!canReconcileSent || (!hasMineSent && existingCarry.length === 0)) return
    let u = used.get(key)
    if (!u) {
      used.clear() // (only this reading's turns can be one)
      used.set(key, (u = new Set()))
    }
    if (!queuedCarry.has(key) && queuedCarry.size > 0) {
      queuedCarry.clear()
    }
    if (!ambiguousImageSubs.has(key) && ambiguousImageSubs.size > 0) {
      ambiguousImageSubs.clear()
    }
    let changed = false
    const mine = hasMineSent
      ? sent.map((p) => {
          if (!ofThis(p.bind)) return p
          let q = p
          if (q.bind !== bindKey) q = { ...q, bind: bindKey }
          // (The log it went to, now written, or read anew: by its time.)
          if (q.gen !== convo.gen) q = { ...q, gen: convo.gen, after: -Infinity }
          if (q !== p) changed = true
          return q
        })
      : sent
    const mineForThis = hasMineSent ? mine.filter((p) => ofThis(p.bind)) : []
    const recentEntries = recentUserEntrySlice(
      convo.entries,
      existingCarry.length > 0 ? [...mineForThis, ...existingCarry] : mineForThis,
    )
    const entrySubs = buildUserEntrySubmissions(recentEntries)
    const allQueueSubs = queueRows(convo.queued)
    // Single source of truth (`reconcileStrongSent`): enforces strong/weak
    // evidence separation, 1-to-1 priority before atomic newline-separated
    // merged turns (including cross carry+sent and Codex unqueued batches),
    // and never deletes `Sent` or clears `was` on weak untimed queue rows.
    const res = reconcileStrongSent({
      mineForThis,
      entrySubs,
      allQueueSubs,
      queueShown,
      used: u,
      existingCarry,
      ambiguousImageSubs: existingAmbiguous,
      nowMs: Date.now(),
      agentKind: convo.bind?.agent ?? (agy ? 'agy' : undefined),
      agentStatus: agent?.status,
      isSameMessage: (s, p) => (s.hasMixedImageSources ? sameSubmissionMessage(s, p.text) : sameMessage(s.text, p.text, s.imagePaths)),
      resolveMerged: (waiting, paired, gone) => matchMergedSent(waiting, paired, gone),
    })
    for (const ck of res.claimedUsedKeys) u.add(ck)
    if (res.nextCarry.length > 0) queuedCarry.set(key, res.nextCarry.slice(-QUEUED_CARRY_MAX))
    else queuedCarry.delete(key)
    if (res.nextAmbiguousImageSubs.size > 0) ambiguousImageSubs.set(key, res.nextAmbiguousImageSubs)
    else ambiguousImageSubs.delete(key)
    if (u.size > 200) for (const q of [...u].sort((x, y) => Math.abs(x) - Math.abs(y)).slice(0, 100)) u.delete(q)
    if (!hasMineSent) return
    const mineById = new Map(mineForThis.map((p) => [p.id, p]))
    for (const id of res.arrivedIds) {
      arrived.current.add(id)
      if (arrived.current.size > 200) arrived.current = new Set([...arrived.current].slice(-100))
    }
    for (const id of res.clearDraftIds) {
      const p = mineById.get(id)
      if (p && p.was !== undefined && getDraft(draftKey) === p.was) {
        keepDraft(draftKey, '')
      }
    }
    const anyArrived = res.anyArrived
    if (anyArrived) {
      setSendErr((cur) => (cur && ofThis(cur.bind) ? null : cur))
    }
    if (res.goneIds.size || changed) {
      setSent(() => mine.filter((p) => !res.goneIds.has(p.id)))
    }
  }, [convo.entries, convo.queued, convo.gen, convo.status, sent, bindKey, queueShown, agy, agent?.status])
  const currentQueuedCarry = queuedCarry.get(bindKey + ' ' + convo.gen)
  const carryHasLeftTimer = !!currentQueuedCarry?.some((c) => c.leftQueueAtMs !== undefined)
  const matchedNowMs = hasPendingForThisBind && carryHasLeftTimer ? queueHandoffNowMs : 0
  const { matchedPendingIds, weakSuppressedIds } = useMemo(() => {
    const weak = new Set<number>()
    if (!hasPendingForThisBind) return { matchedPendingIds: new Set<number>(), weakSuppressedIds: weak }
    const hidden = computeMatchedPendingIds(
      {
        convoStatus: convo.status,
        convoGen: convo.gen,
        convoEntries: convo.entries,
        convoQueued: convo.queued,
        agy,
        queueShown,
        agentStatus: agent?.status,
        bindKey,
        zeroKey,
        sent,
        used: used.get(bindKey + ' ' + convo.gen),
        queuedCarry: currentQueuedCarry,
        ambiguousImageSubs: ambiguousImageSubs.get(bindKey + ' ' + convo.gen),
        nowMs: matchedNowMs || Date.now(),
      },
      weak,
    )
    return { matchedPendingIds: hidden, weakSuppressedIds: weak }
  }, [hasPendingForThisBind, convo.status, convo.gen, convo.entries, convo.queued, agy, queueShown, agent?.status, bindKey, zeroKey, sent, used, currentQueuedCarry, matchedNowMs])
  const weakSuppressedSig = weakSuppressedIds.size ? [...weakSuppressedIds].sort((a, b) => a - b).join(',') : ''
  const isBusyForPending = Boolean(working || agent?.status === 'working')
  // Anchor `idleSinceMs` for each waiting pending item: paused while the agent
  // is actively working (or while hidden under a visible untimed queue), and
  // anchored to the exact moment the agent transitions from working to idle.
  useEffect(() => {
    setSent((ps) => {
      const next = syncPendingIdleAnchors(ps, {
        ofThis,
        isBusyNow: isBusyForPending,
        nowMs: Date.now(),
        weakHiddenIds: weakSuppressedIds,
      })
      return next ?? ps
    })
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sent, isBusyForPending, bindKey, weakSuppressedSig])
  // Nothing in the log a moment on, which is rare (it writes a row on taking
  // Enter): the screen read once, for the one thing it can show for sure, the
  // words still in its box. A command writes no row of its own, and its note
  // is let go of soon (a panel it opened holds it, as that is its answer).
  // Later still (only after QUIET_AFTER_MS of continuous non-working time),
  // one calm sync note. Nothing here says a message did not arrive.
  useEffect(() => {
    const open = sent.filter((p) => p.state === 'waiting' && !p.unknownResult && ofThis(p.bind))
    if (!open.length) return
    const dues = computePendingTimerDues(open, {
      panelOpen,
      isBusyNow: isBusyForPending,
      weakHiddenIds: weakSuppressedIds,
      commandNoteMs: COMMAND_NOTE_MS,
      lookAfterMs: LOOK_AFTER_MS,
      quietAfterMs: QUIET_AFTER_MS,
    })
    if (!dues.length) return
    const timer = setTimeout(() => {
      const now = Date.now()
      setSent((ps) => {
        const next = advancePendingTimers(ps, {
          ofThis,
          panelOpenNow: panelNow.current,
          isBusyNow: isBusyForPending,
          nowMs: now,
          weakHiddenIds: weakSuppressedIds,
          commandNoteMs: COMMAND_NOTE_MS,
          lookAfterMs: LOOK_AFTER_MS,
          lookWithinMs: LOOK_WITHIN_MS,
          quietAfterMs: QUIET_AFTER_MS,
        })
        return next ?? ps
      })
    }, Math.max(0, Math.min(...dues) - Date.now()) + 50)
    return () => clearTimeout(timer)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sent, panelOpen, working, agent?.status, bindKey, weakSuppressedSig])
  // (Which were asked after is kept outside this page: going to another
  // agent and back builds it anew, and the same read must not go twice.)
  useEffect(() => {
    for (const p of sent) {
      const lk = p.id * 10 + (p.relook ?? 0) // (each look of it once)
      if (p.look !== 'looking' || lookedAt.has(lk) || !convo.bind || !ofThis(p.bind)) continue
      lookedAt.add(lk)
      if (lookedAt.size > 200) for (const q of [...lookedAt].slice(0, 100)) lookedAt.delete(q)
      const bind = bindKey // (the answer is of that conversation, not of whichever is open when it comes)
      // (Only the look it answers: an older one answering late, after another
      // was asked or its fate known, changes nothing — review p14-3.)
      const relook = p.relook ?? 0
      const after = (f: (q: Sent) => Sent) => setSent((ps) => ps.map((q) => (q.id === p.id && q.bind === bind && (q.relook ?? 0) === relook && q.state === 'waiting' ? f(q) : q)))
      api<{ waiting: boolean; known: boolean; view?: string; went?: ConvoWent | null }>('POST', `/api/sessions/${sid}/conversation/sent-missing`, { ...pressBody(), text: p.text, ago: Date.now() - p.at }, { timeoutMs: PRESS_MS })
        .then((r) => after((q) => applySentMissingResult(q, r)))
        .catch(() => after((q) => ({ ...q, look: undefined })))
    }
  }, [sent, convo.bind, sid, bindKey])

  // (A Codex's message queued after its turn, the turn over — or stopped, which
  // puts what was queued back into its input, not sent —: its input looked at
  // again; its words there, said so, Enter a tap away.)
  // (Shown first not at work: looked at too — stopped while another agent was
  // shown, this page was not here to see it end — review p14-2.)
  const wasWorking = useRef(true)
  useEffect(() => {
    if (!codex || !convo.bind) return // (not yet known a Codex, nor its conversation: as if not yet shown — p14b-2)
    const ended = wasWorking.current && !working
    wasWorking.current = working
    if (!ended) return
    let done = false
    const tm = setTimeout(() => {
      done = true
      setSent((ps) => ps.map((p) => (p.queued && p.state === 'waiting' && ofThis(p.bind) ? { ...p, look: 'looking' as const, looked: true, relook: (p.relook ?? 0) + 1 } : p)))
    }, 1500)
    return () => {
      clearTimeout(tm)
      if (!done) wasWorking.current = true // (not looked yet, as a tab behind: looked when shown again)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [working, codex, bindKey])
  const shownSent = useMemo(
    () => sent.filter((p) => (p.bind === bindKey || (!!zeroKey && p.bind === zeroKey)) && !matchedPendingIds.has(p.id)),
    [sent, bindKey, zeroKey, matchedPendingIds],
  )
  // Gone to a subagent: when it is first shown (this agent's view in front,
  // the page not hidden), and let go of WENT_SHOWN_MS after.
  const wentOf = (p: Sent) => !!(p.look && typeof p.look === 'object' && p.look.went)
  useEffect(() => {
    if (!active || document.hidden) return
    const now = Date.now()
    const ids = new Set(shownSent.filter((p) => wentOf(p) && !p.wentSeen).map((p) => p.id))
    if (ids.size) setSent((ps) => ps.map((p) => (ids.has(p.id) && !p.wentSeen ? { ...p, wentSeen: now } : p)))
  })
  useEffect(() => {
    const seen = sent.filter((p) => wentOf(p) && p.wentSeen)
    if (!seen.length) return
    const due = Math.min(...seen.map((p) => p.wentSeen! + WENT_SHOWN_MS)) - Date.now()
    const timer = setTimeout(() => setSent((ps) => ps.filter((p) => !(wentOf(p) && p.wentSeen && Date.now() - p.wentSeen >= WENT_SHOWN_MS))), Math.max(0, due) + 50)
    return () => clearTimeout(timer)
  }, [sent])

  // The composer: its draft kept per agent (as the terminal's per session;
  // a tmux session's per pane: another pane in front is another agent).
  // High-frequency draft text, history browsing, completion, voice dictation,
  // and upload queue state live inside <ComposerBox> so typing never re-renders
  // AgentChat or ConversationView; AgentChat subscribes ONLY to the low-frequency
  // empty <-> non-empty boolean needed for askHides / stop placement.
  const baseKey = 'agents ' + cur.key
  const draftKey = baseKey + (!herdr && convo.bind ? ' ' + convo.bind.pane : '')
  // Migrate any initial launch draft stored under `baseKey` (before `convo.bind`
  // resolved or written by an arriving/key-upgrade effect) into the bound pane's
  // `draftKey` so tmux standalone and `in_session` prompts never vanish.
  useLayoutEffect(() => {
    if (draftKey === baseKey) return
    const migrate = () => {
      const carried = getDraft(baseKey)
      if (carried && !getDraft(draftKey)) {
        keepDraft(draftKey, carried)
        keepDraft(baseKey, '')
      }
    }
    migrate()
    return subscribeDraftKey(baseKey, migrate)
  }, [baseKey, draftKey])
  // (The box in front: what another agent's send puts back is not shown over this one's.)
  const draftKeyNow = useRef(draftKey)
  draftKeyNow.current = draftKey
  const panelNow = useRef(panelOpen)
  panelNow.current = panelOpen
  const subscribeHasDraft = useCallback(
    (onChange: () => void) => subscribeDraftKey(draftKey, onChange),
    [draftKey],
  )
  const getHasNonEmptyDraft = useCallback(() => resolveComposerNonEmpty(draftKey), [draftKey])
  const hasNonEmptyDraft = useSyncExternalStore(subscribeHasDraft, getHasNonEmptyDraft, getHasNonEmptyDraft)
  const composerRef = useRef<ComposerController | null>(null)
  const [hasActiveUpload, setHasActiveUpload] = useState(false)
  const [hasHistoryOnlyDraft, setHasHistoryOnlyDraft] = useState(false)
  const [dictationActive, setDictationActive] = useState(false)
  const workerBlockedNow =
    hasNonEmptyDraft ||
    hasActiveUpload ||
    dictationActive ||
    Boolean(cur.row?.lost || cur.row?.reconnecting || cur.s.state === 'reconnecting')
  useEffect(() => {
    if (!workerTabId || !onWorkerInputBlockChange) return
    onWorkerInputBlockChange(workerTabId, workerBlockedNow)
    return () => onWorkerInputBlockChange(workerTabId, false)
  }, [workerTabId, onWorkerInputBlockChange, workerBlockedNow])
  const alive = useRef(true)
  const kept = useWhenGone()
  useEffect(() => {
    alive.current = true
    kept.back()
    return () =>
      kept.gone(() => {
        alive.current = false
      })
  }, [kept])
  // Text put in where the cursor is (or at the end, the field away).
  // (A path put in the composer as the agent takes one: quoted for a shell, or Gemini's @path.)
  const insertPath = (p: string) => {
    const quoted = /gemini/i.test(row?.a.agent ?? convo.bind?.agent ?? '') ? geminiPath(p) : shellPath(p)
    if (!quoted) return
    if (composerRef.current) {
      composerRef.current.insert(quoted + ' ')
    } else {
      const k = draftKeyNow.current
      keepDraft(k, getDraft(k) + quoted + ' ')
    }
  }
  const quoteSelection = pi
    ? undefined
    : (quote: string) => {
        onInteract?.()
        const d = composerRef.current ? composerRef.current.getLatestDraft() : getDraft(draftKeyNow.current)
        const next = d.trim() ? d.replace(/\s*$/, '\n\n') + quote : quote
        if (composerRef.current) composerRef.current.setDraftAndFocusEnd(next)
        else keepDraft(draftKeyNow.current, next)
        toast(t('preview.quotedToast'))
      }
  const insertPathNow = useRef(insertPath)
  insertPathNow.current = insertPath
  const dockSink = useMemo(() => ({ set: (s: DockSink | null) => void (dock.current = s), insert: (p: string) => insertPathNow.current(p) }), [])
  const [dragOver, setDragOver] = useState(false)
  const convoKey = sid + ' ' + (cur.pane ?? '')
  const sessionHistory = useMemo(
    () =>
      buildAgentHistory({
        entries: convo.of === convoKey ? convo.entries : [],
        queued: convo.of === convoKey ? convo.queued : undefined,
        pending: shownSent,
      }),
    [convo.of, convoKey, convo.entries, convo.queued, shownSent],
  )
  // Claude Code's suggestion of the next message, greyed in its input once
  // a turn ends (the terminal's composer reads it off its screen): read off
  // the pane's screen by the gateway a moment after the turn ended (then
  // again, Claude Code taking a while to think of it), shown in the box
  // while it is empty, taken with Tab or its button. Of that turn's end only.
  const endSeq = convo.entries.length ? convo.entries[convo.entries.length - 1].seq : 0
  if (sendErr && shouldClearSendError(sendErr, { bindKey, endSeq, entryCount: convo.entries.length })) {
    setSendErr(null)
  }
  // (A rewind takes back what is there with nothing new, at times: another turn's end too.)
  const goneN = useMemo(() => convo.entries.reduce((n: number, e: ConvoEntry) => n + (e.gone ? 1 : 0), 0), [convo.entries])
  const askKey = shouldBuildSuggestionAskKey({
    bound,
    notClaude,
    active,
    agentStatus: agent?.status,
    otherAgent: agent?.other,
    sending,
    pendingCount: shownSent.length,
  })
    ? `${bindKey} ${convo.gen} ${endSeq} ${goneN}`
    : ''
  // (The page come to the front again: what was left to ask for, asked.)
  const [inFront, setInFront] = useState(0)
  useEffect(() => {
    const on = () => !document.hidden && setInFront((n) => n + 1)
    document.addEventListener('visibilitychange', on)
    return () => document.removeEventListener('visibilitychange', on)
  }, [])
  // What is shown is what the turn's end's record says (told: drawn anew
  // when it changes, whichever view asked).
  const [, told] = useReducer((n: number) => n + 1, 0)
  // Claude Code's card above its box (Heads up, You should know): looked
  // for on its own times, besides what the suggestion's looks bring.
  const claudeCardRevSig = `${endSeq}:${goneN}:${agent?.status ?? ''}`
  const claudeCard = useClaudeCard(
    sid,
    bound && !notClaude && active ? `${bindKey} ${convo.gen}` : '',
    askKey,
    () => (convo.bind ? pressBody() : null),
    { gen: convo.gen, revSig: claudeCardRevSig },
  )
  const hideClaudeCard = shouldHideClaudeCard({ sending, pendingCount: shownSent.length, agentStatus: agent?.status })
  const claudeCardClearRef = useRef(claudeCard.clear)
  claudeCardClearRef.current = claudeCard.clear
  const claudeCardRefreshRef = useRef(claudeCard.refresh)
  claudeCardRefreshRef.current = claudeCard.refresh
  useEffect(() => {
    if (hideClaudeCard) claudeCardClearRef.current()
  }, [hideClaudeCard])
  // Compacting (its log silent a minute or two meanwhile): read off its
  // screen while it works with nothing new; forgotten at the log's next word.
  const [compacting, setCompacting] = useState(false)
  const [retrying, setRetrying] = useState<{ n: number; of: number; why?: string } | null>(null)
  const [reviewing, setReviewing] = useState('')
  // (A Codex's goal, as its footer last said it: kept till another look says otherwise, of this agent.)
  const [goalNote, setGoalNote] = useState<{ g: string; bind: string } | null>(null)
  const compactNow = useRef({ changedAt: convo.changedAt, body: pressBody })
  compactNow.current = { changedAt: convo.changedAt, body: pressBody }
  // (Not while a tool it called runs, the long silences: it compacts only
  // between them.)
  const toolOut = useMemo(() => callOut(convo.entries), [convo.entries])
  // (A Codex's also while a call of its is out: its approvals reviewer looks
  // at that call's command then — its screen's word, its log's none.)
  const lookCompact = bound && (!notClaude || codex) && !!active && working && (!toolOut || codex)
  useEffect(() => {
    setCompacting(false)
    setRetrying(null)
    setReviewing('')
  }, [convo.changedAt, bindKey, lookCompact])
  useEffect(() => {
    if (!lookCompact) return
    let live = true
    let busy = false
    // (Quiet from when it went to work, as well as from its log's last word:
    // compacting while idle (Claude Code's, 54 minutes on, before the prompt
    // cache lapses) begins long after the log's last word, 11-15. Once seen
    // compacting, looked at till it is done, however long: up to 7 minutes.)
    const from = Date.now()
    let seenAt = -1
    const gone = new AbortController() // (a look under way when this ends: let go, not left holding the pane's turn)
    const timer = setInterval(() => {
      const at = compactNow.current.changedAt
      const quiet = Date.now() - Math.max(at, from)
      if (busy || document.hidden || quiet < (codex ? CODEX_QUIET : COMPACT_QUIET) || (quiet > COMPACT_UNTIL && seenAt !== at)) return
      busy = true
      // (for=busy: said apart from the suggestion's own looks, in the gateway's log; not read.)
      api<{ compacting?: boolean; retrying?: { n: number; of: number; why?: string }; reviewing?: string; goal?: string }>('POST', `/api/sessions/${sid}/conversation/suggestion?for=busy`, compactNow.current.body(), { timeoutMs: PRESS_MS, signal: gone.signal })
        .then(
          (r) => {
            if (live && codex) setGoalNote(r.goal ? { g: r.goal, bind: bindKey } : null)
            if (!live || compactNow.current.changedAt !== at) return
            seenAt = r.compacting || r.retrying || r.reviewing ? at : -1
            setCompacting(!!r.compacting)
            setRetrying(r.retrying && r.retrying.n > 0 ? r.retrying : null)
            setReviewing(r.reviewing ?? '')
          },
          () => {},
        )
        .finally(() => {
          busy = false
        })
    }, codex ? CODEX_LOOK : COMPACT_LOOK)
    return () => {
      live = false
      clearInterval(timer)
      gone.abort()
    }
  }, [lookCompact, bindKey, sid, codex])
  // (A Codex given a goal — its log says it set one —: its footer looked at
  // now and then while shown, whatever it does, for how the goal goes; its
  // log says nothing of that, 0.167. Its turns run on by themselves, the log
  // never quiet: the work's own looks do not come.)
  const goalSet = codex && convo.entries.some((e) => e.parts.some((p) => p.tool && (p.tool.name === 'create_goal' || p.tool.name === 'update_goal')))
  // (Its goal set before what was read of its log: its footer looked at once as it is opened — review b2b-2.)
  const goalSeen = !!goalNote && goalNote.bind === bindKey
  const lookGoal = bound && (goalSet || goalSeen) && !!active
  useEffect(() => {
    if (!codex || !bound || !active) return
    let live = true
    api<{ goal?: string }>('POST', `/api/sessions/${sid}/conversation/suggestion?for=goal`, compactNow.current.body(), { timeoutMs: PRESS_MS }).then(
      (r) => live && r.goal && setGoalNote({ g: r.goal, bind: bindKey }),
      () => {},
    )
    return () => {
      live = false
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [codex, bound, active, bindKey, sid])
  useEffect(() => {
    if (!lookGoal) return
    let live = true
    let busy = false
    const gone = new AbortController()
    const look = () => {
      if (busy || document.hidden) return
      busy = true
      api<{ goal?: string }>('POST', `/api/sessions/${sid}/conversation/suggestion?for=goal`, compactNow.current.body(), { timeoutMs: PRESS_MS, signal: gone.signal })
        .then(
          (r) => live && setGoalNote(r.goal ? { g: r.goal, bind: bindKey } : null),
          () => {},
        )
        .finally(() => {
          busy = false
        })
    }
    look()
    const timer = setInterval(look, GOAL_LOOK)
    return () => {
      live = false
      clearInterval(timer)
      gone.abort()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [lookGoal, bindKey, sid])
  // A Codex's plan put to the person ("Implement this plan?", plan mode):
  // neither its title nor herdr says it waits, so its menu is looked for on
  // its screen while its log has a plan not answered and it is at rest; there,
  // it is answered as any question, from its card.
  const lookPlan = bound && codex && !!active && !working && asked?.name === 'ExitPlanMode' && !asked.done
  const [planAsked, setPlanAsked] = useState(false)
  useEffect(() => {
    setPlanAsked(false)
    if (!lookPlan) return
    let live = true
    let busy = false
    const gone = new AbortController()
    const look = () => {
      if (busy || document.hidden) return
      busy = true
      api<{ plan_asked?: boolean }>('POST', `/api/sessions/${sid}/conversation/suggestion?for=plan`, compactNow.current.body(), { timeoutMs: PRESS_MS, signal: gone.signal })
        .then(
          (r) => live && setPlanAsked(!!r.plan_asked),
          () => {},
        )
        .finally(() => {
          busy = false
        })
    }
    look()
    const timer = setInterval(look, PLAN_LOOK)
    return () => {
      live = false
      clearInterval(timer)
      gone.abort()
    }
  }, [lookPlan, bindKey, sid])
  const receiptPane = cur.pane ?? ''
  const receiptAgentSession = convo.bind?.session || cur.row?.a.session || ''
  const receiptCtxRef = useRef({ sessionId: sid, pane: receiptPane, agentSession: receiptAgentSession })
  receiptCtxRef.current = { sessionId: sid, pane: receiptPane, agentSession: receiptAgentSession }
  const rawStructuredPerms = convo.permissionRequests ?? (convo.permissionRequest ? [convo.permissionRequest] : [])
  const [releasedPermIds, setReleasedPermIds] = useState<Set<string>>(() => new Set())
  const [permNowMs, setPermNowMs] = useState(() => Date.now())
  useEffect(() => {
    setReleasedPermIds(new Set())
  }, [sid, receiptPane, receiptAgentSession])
  useEffect(() => {
    setReleasedPermIds((prev) => {
      if (prev.size === 0) return prev
      const liveIds = new Set(rawStructuredPerms.map((r) => r.id))
      let changed = false
      const next = new Set<string>()
      for (const id of prev) {
        if (liveIds.has(id)) next.add(id)
        else changed = true
      }
      return changed ? next : prev
    })
  }, [convo.permissionRequests, convo.permissionRequest])
  useEffect(() => {
    const now = Date.now()
    setPermNowMs(now)
    let earliestWait = Infinity
    for (const r of rawStructuredPerms) {
      if (!r || releasedPermIds.has(r.id) || r.expires_at_ms <= 0) continue
      const wait = typeof r.remaining_ms === 'number' && Number.isFinite(r.remaining_ms) ? r.remaining_ms : r.expires_at_ms - now
      if (wait > 0 && wait < earliestWait) earliestWait = wait
    }
    if (!Number.isFinite(earliestWait)) return
    const timer = window.setTimeout(() => setPermNowMs(Date.now()), Math.min(earliestWait + 50, 60_000))
    return () => window.clearTimeout(timer)
  }, [convo.permissionRequests, convo.permissionRequest, releasedPermIds])
  const structuredPerms = activeHeldPermissionRequests(rawStructuredPerms, permNowMs, releasedPermIds)
  const mainStructuredPerms = structuredPerms.filter((r) => !isSubagentPermissionRequest(r))
  const awaitingMainPerm = mainStructuredPerms.length > 0
  const mainPermSince = awaitingMainPerm
    ? mainStructuredPerms.reduce((min, r) => (r.created_at_ms > 0 && r.created_at_ms < min ? r.created_at_ms : min), Infinity)
    : Infinity
  const suppressScreenCard = shouldSuppressScreenCard(structuredPerms, permNowMs)
  const latestEntryMs = useMemo(() => latestConvoEntryMs(convo.entries), [convo.entries])
  // Only foreground agent_status === 'busy' counts as running; independent
  // background tasks (`convo.running`) must never hide a fresh approval notice.
  const agentRunningForOutcome = convo.agentStatus !== undefined ? convo.agentStatus === 'busy' : agent?.status === 'working'
  const rawPermOutcome = !suppressScreenCard ? convo.permissionOutcome : undefined
  const permOutcome = useActivePermissionOutcome(rawPermOutcome, {
    latestEntryMs,
    agentRunning: agentRunningForOutcome,
    resetKey: `${sid} ${receiptPane}`,
  })
  const devinNoticeScope = `${sid} ${receiptPane}`
  const [devinNotice, setDevinNotice] = useState<DevinTransientNotice | null>(null)
  const [devinNoticeNow, setDevinNoticeNow] = useState(() => Date.now())
  useEffect(() => {
    setDevinNotice(null)
  }, [devinNoticeScope])
  useEffect(() => {
    if (!devinNotice) return
    const rem = DEVIN_TRANSIENT_NOTICE_TTL_MS - (Date.now() - devinNotice.atMs)
    if (rem <= 0) {
      setDevinNotice(null)
      return
    }
    const timer = window.setTimeout(() => {
      setDevinNoticeNow(Date.now())
      setDevinNotice((cur) => (cur && cur.requestId === devinNotice.requestId ? null : cur))
    }, rem + 50)
    return () => window.clearTimeout(timer)
  }, [devinNotice])
  const activeDevinNotice = isDevinTransientNoticeActive(devinNotice, devinNoticeScope, devinNoticeNow) ? devinNotice : null
  const handlePermDone = useCallback(
    (requestId: string, resolvedBy?: string, doneCtx?: { sessionId: string; pane?: string; agentSession?: string }) => {
      if (doneCtx && !sameStructuredSessionCtx(doneCtx, receiptCtxRef.current)) return
      invalidateClaudeCardScope(sid, convo.bind ? pressBody() : null, convo.gen)
      const finishedReq = structuredPerms.find((r) => r.id === requestId)
      if (finishedReq?.agent_kind === 'devin' && resolvedBy && resolvedBy !== 'corral') {
        const now = Date.now()
        const nextNotice = createDevinTransientNotice(devinNoticeScope, requestId, resolvedBy, now)
        if (nextNotice) {
          setDevinNoticeNow(now)
          setDevinNotice(nextNotice)
        }
      }
      setReleasedPermIds((prev) => {
        if (prev.has(requestId)) return prev
        const next = new Set(prev)
        next.add(requestId)
        return next
      })
      if (resolvedBy === 'corral' || resolvedBy === 'terminal') {
        setSendErr((cur) => (cur && interruptOfThisNow.current(cur.bind) ? null : cur))
        const remaining = structuredPerms.filter((r) => r.id !== requestId)
        if (remaining.length === 0) {
          setAnswered(true)
          onAskResolved?.(cur.key)
          const pane = cur.pane
          if (pane) expectSession(cur.s.id, (s) => answeredHerdr(s, pane), (s) => !paneWaits(s, pane), 4000)
        }
      }
      readSessionsNow()
      convo.refresh()
      if (resolvedBy === 'to_terminal' || resolvedBy === 'timeout') {
        // Claude Code opens its terminal dialog ~0.7 s after the subagent hook releases.
        window.setTimeout(() => {
          readSessionsNow()
          convo.refresh()
        }, 900)
      }
    },
    [structuredPerms, devinNoticeScope, cur.pane, cur.s.id, convo],
  )
  const waits = waitsFor || (lookPlan && planAsked) || suppressScreenCard
  if (answered && !waits && agent?.status !== 'blocked') setAnswered(false)
  const currentWaitSince = cur.row && !cur.row.lost && cur.row.a.since ? cur.row.a.since : undefined
  const currentWaitingCallId = asked?.id ?? pendingCall?.id ?? ''
  const [answeredGraceNow, setAnsweredGraceNow] = useState(() => Date.now())
  const postAnswerGraceActive = isPostAnswerGraceActive(answeredGrace, {
    bindKey,
    nowMs: Math.max(answeredGraceNow, Date.now()),
    waitingEntrySeq,
    waitingCallId: currentWaitingCallId,
    waitSince: currentWaitSince,
  })
  if (answeredGrace && ((!waits && agent?.status !== 'blocked') || !postAnswerGraceActive)) {
    setAnsweredGrace(null)
  }
  useEffect(() => {
    if (!answeredGrace) return
    const left = Math.max(0, answeredGrace.atMs + POST_ANSWER_GRACE_MS - Date.now())
    const timer = window.setTimeout(() => {
      setAnsweredGraceNow(Date.now())
      setAnsweredGrace((prev) => (prev === answeredGrace ? null : prev))
    }, left + 20)
    return () => window.clearTimeout(timer)
  }, [answeredGrace])
  liveUiNow.current = { waits, panelOpen }
  endSeqNow.current = endSeq
  agentStatusNow.current = agent?.status
  agentKindNow.current = convo.bind?.agent
  const activeBlocker = blocker && blocker.bind === bindKey && !panelOpen && !waits ? blocker : null
  activeBlockerNow.current = activeBlocker
  const showDraftCard = activeBlocker?.mode === 'draft_card' && !!activeBlocker.draft && !!activeBlocker.digest
  const showSurveyCard = activeBlocker?.mode === 'survey_card' && !!activeBlocker.surveyDigest
  const showTrustCard = activeBlocker?.mode === 'trust_card' && !!activeBlocker.workspacePath && !!activeBlocker.trustDigest
  const showBlockerTerminal = activeBlocker?.mode === 'terminal'
  const showManualTerminal = !panelOpen && !waits && !showDraftCard && !showSurveyCard && !showTrustCard && !showBlockerTerminal && liveOf === bindKey
  const showInlineLive = showBlockerTerminal || showManualTerminal
  const hasActiveBlocker = !!activeBlocker || showInlineLive || panelOpen
  useEffect(() => {
    const prev = prevBlockerPresentRef.current
    prevBlockerPresentRef.current = { bind: bindKey, present: hasActiveBlocker }
    if (prev.bind === bindKey && prev.present && !hasActiveBlocker) {
      setBlockerClearedBind(bindKey)
    }
  }, [bindKey, hasActiveBlocker])
  const sawBlockerClear = blockerClearedBind === bindKey
  const hasInlineRecoveryCard = hasActiveInlineRecoveryCard(shownSent)
  const sendErrMeta =
    sendErr && sendErrMetaRef.current?.bind === sendErr.bind && sendErrMetaRef.current?.text === sendErr.text
      ? sendErrMetaRef.current
      : null
  if (
    sendErr &&
    shouldClearSendError(
      {
        ...sendErr,
        blockerBacked: sendErrMeta?.blockerBacked,
        code: sendErrMeta?.code,
        stage: sendErrMeta?.stage,
      },
      { bindKey, endSeq, entryCount: convo.entries.length, hasActiveBlocker, sawBlockerClear, hasInlineRecoveryCard },
    )
  ) {
    sendErrMetaRef.current = null
    setSendErr(null)
  }
  if (
    modelSwitchErr &&
    shouldClearModelSwitchError(modelSwitchErr, {
      bindKey,
      model: convo.meta?.model,
      effort: convo.meta?.effort,
      endSeq,
      entryCount: convo.entries.length,
      hasActiveBlocker,
      sawBlockerClear,
    })
  ) {
    setModelSwitchErr(null)
  }

  const applyBlockerObs = useCallback(
    (obs: BlockerObservation) => {
      setBlocker((cur) => {
        if (!cur || cur.bind !== bindKey) return cur
        const res = reduceBlockerOnScreen(cur, agentKindNow.current, obs)
        if (res.resolved) {
          dismissedLiveRef.current.delete(bindKey)
          setDraftCardError('')
          setBlockerClearedBind(bindKey)
        }
        return res.next
      })
    },
    [bindKey],
  )
  const dismissBlocker = () => {
    if (!activeBlocker) return
    const norm = normalizeLiveReason(activeBlocker.reason)
    if (norm) dismissedLiveRef.current.set(bindKey, norm)
    setBlocker((cur) => (cur && cur.bind === bindKey ? { ...cur, mode: 'dismissed' } : cur))
  }
  const panelOpenNow = useRef(panelOpen)
  panelOpenNow.current = panelOpen
  const mountedVisible = useRef(true)
  useEffect(() => {
    mountedVisible.current = true
    return () => {
      mountedVisible.current = false
    }
  }, [])
  const sendMessageRef = useRef<
    (
      rawText: string,
      opts?: {
        queue?: boolean
        queueIfBusy?: boolean
        fromComposer?: boolean
        putBackOnFail?: boolean
        expectedIdentity?: BroadcastTargetIdentity
        ignoreClearedDraftBlocker?: boolean
        silentTransientStartup?: boolean
        requireInitialSession?: boolean
      },
    ) => Promise<ConversationSendOutcome>
  >(() => Promise.resolve({ ok: false, status: 'rejected', error: '' }))
  useEffect(() => {
    setDraftActionBusy('')
    setDraftCardError('')
  }, [bindKey])
  const handleDraftCardError = (e: unknown, b: NonNullable<typeof convo.bind>, startBind: string) => {
    if (e instanceof ApiError && e.code === 'screen_changed') {
      const nextDraft = typeof e.extra.draft === 'string' ? e.extra.draft : ''
      const nextDigest = typeof e.extra.digest === 'string' ? e.extra.digest : ''
      const nextComplete = typeof e.extra.complete === 'boolean' ? e.extra.complete : undefined
      const nextTruncated = typeof e.extra.truncated === 'boolean' ? e.extra.truncated : undefined
      if (nextDraft && nextDigest) {
        const draftComplete = nextComplete === false || nextTruncated === true ? false : nextComplete === true ? true : undefined
        setBlocker((prev) => {
          if (!prev || prev.bind !== startBind) return prev
          if (canUseDraftCard({ code: prev.reason, agent: b.agent, draft: nextDraft, digest: nextDigest, complete: nextComplete, truncated: nextTruncated })) {
            return { ...prev, draft: nextDraft, digest: nextDigest, draftComplete }
          }
          return { ...prev, mode: 'terminal', draft: undefined, digest: undefined, draftComplete: false }
        })
      } else {
        checkBlockerNow.current?.()
      }
      setDraftCardError(t('draftCard.changed'))
      return
    }
    if (e instanceof ApiError) {
      const liveRes = applyLive(e.code, b.agent, e.extra)
      const msg = refusal(e, false)
      setDraftCardError(msg)
      if (liveRes.decision !== 'draft_card' && activeNow.current) toast(msg, true, liveRes.action)
      return
    }
    const msg = errorText(e)
    setDraftCardError(msg)
    if (activeNow.current) toast(msg, true)
  }
  const actOnDraft = (action: 'send' | 'clear') => {
    const b = convo.bind
    const cur = activeBlocker
    if (!b || !cur || !cur.digest || draftActionBusy) return
    const startBind = bindKey
    const startAccount = authGen()
    const stillHere = () => mountedVisible.current && alive.current && authGen() === startAccount && bindKeyNow.current === startBind
    onInteract?.()
    setDraftActionBusy(action)
    setDraftCardError('')
    api<{ ok?: boolean }>('POST', `/api/sessions/${sid}/conversation/box-draft`, { ...pressBody(), action, digest: cur.digest }, { timeoutMs: PRESS_MS })
      .then(() => {
        if (!stillHere()) return
        dismissedLiveRef.current.delete(startBind)
        setBlocker((prev) => (prev && prev.bind === startBind ? null : prev))
        if (activeNow.current) toast(t(action === 'send' ? 'draftCard.sent' : 'draftCard.clearedUndoHint'))
        if (action === 'send') {
          setSendErr((prev) => (prev && prev.bind === startBind ? null : prev))
          convo.refresh()
          setTimeout(() => {
            if (stillHere()) convo.refresh()
          }, 1500)
          setTimeout(() => {
            if (stillHere()) convo.refresh()
          }, 4000)
        }
      })
      .catch((e) => {
        if (!stillHere()) return
        if (e instanceof ApiError && e.code === 'draft_gone') {
          dismissedLiveRef.current.delete(startBind)
          setBlocker((prev) => (prev && prev.bind === startBind ? null : prev))
          if (activeNow.current) toast(t('draftCard.alreadyGone'))
          return
        }
        handleDraftCardError(e, b, startBind)
      })
      .finally(() => {
        if (alive.current && authGen() === startAccount && bindKeyNow.current === startBind) setDraftActionBusy('')
      })
  }
  const clearDraftAndSend = () => {
    const b = convo.bind
    const curBlocker = activeBlocker
    const startCtl = composerRef.current
    if (!b || !curBlocker || !curBlocker.digest || draftActionBusy || !startCtl) return
    const startDraftKey = draftKeyNow.current
    const startMutationSeq = startCtl.getDraftMutationSeq()
    const textToSend = startCtl.getLatestDraft()
    if (!textToSend.trim() || startCtl.hasActiveUpload() || startCtl.isDictationBusy()) return
    const startBind = bindKey
    const startAccount = authGen()
    const expectedIdentity = broadcastIdentityFromBind(b, { terminalId: cur.row?.a.terminal_id })
    const stillHere = () => mountedVisible.current && alive.current && authGen() === startAccount && bindKeyNow.current === startBind
    onInteract?.()
    setDraftActionBusy('clear_and_send')
    setDraftCardError('')
    api<{ ok?: boolean }>('POST', `/api/sessions/${sid}/conversation/box-draft`, { ...pressBody(), action: 'clear', digest: curBlocker.digest }, { timeoutMs: PRESS_MS })
      .catch((e) => {
        if (e instanceof ApiError && e.code === 'draft_gone') return { ok: true }
        throw e
      })
      .then(() => {
        if (!stillHere()) return
        dismissedLiveRef.current.delete(startBind)
        setBlocker((prev) => (prev && prev.bind === startBind ? null : prev))
        setDraftActionBusy('')
        if (!activeNow.current) return
        const liveCtl = composerRef.current
        if (!liveCtl || liveCtl !== startCtl || draftKeyNow.current !== startDraftKey) return
        if (liveCtl.getDraftMutationSeq() !== startMutationSeq) return
        if (liveCtl.hasActiveUpload() || liveCtl.isDictationBusy() || panelOpenNow.current) return
        const liveText = liveCtl.getLatestDraft()
        if (!liveText.trim() || liveText !== textToSend) return
        void sendMessageRef.current(liveText, {
          fromComposer: true,
          ignoreClearedDraftBlocker: true,
          expectedIdentity,
        })
      })
      .catch((e) => {
        if (!stillHere()) return
        handleDraftCardError(e, b, startBind)
      })
      .finally(() => {
        if (alive.current && authGen() === startAccount && bindKeyNow.current === startBind) setDraftActionBusy('')
      })
  }
  const settleAgyBlocker = (startBind: string, stillHere: () => boolean, quickCheckMs?: number) => {
    if (!stillHere()) return
    dismissedLiveRef.current.delete(startBind)
    setBlocker((prev) => (prev && prev.bind === startBind ? null : prev))
    setSendErr((prev) => (prev && prev.bind === startBind ? null : prev))
    convo.refresh()
    readSessionsNow()
    checkBlockerNow.current?.()
    if (quickCheckMs) setTimeout(() => { if (stillHere()) checkBlockerNow.current?.() }, quickCheckMs)
    setTimeout(() => {
      if (!stillHere()) return
      convo.refresh()
      readSessionsNow()
      checkBlockerNow.current?.()
    }, 450)
  }
  const dismissAgySurvey = async (choice: AgySurveyChoice = '0') => {
    const curBlocker = activeBlockerNow.current
    if (!convo.bind || !curBlocker?.surveyDigest) return
    const startBind = bindKey, startAccount = authGen()
    onInteract?.()
    await api<{ ok?: boolean }>(
      'POST',
      `/api/sessions/${sid}/conversation/agy-dismiss-survey`,
      { ...pressBody(), survey_digest: curBlocker.surveyDigest, ...(choice && choice !== '0' ? { choice } : {}) },
      { timeoutMs: PRESS_MS },
    )
    settleAgyBlocker(startBind, () => mountedVisible.current && alive.current && authGen() === startAccount && bindKeyNow.current === startBind, 150)
  }
  const submitAgyTrust = async (action: 'trust' | 'exit') => {
    const curBlocker = activeBlockerNow.current
    if (!convo.bind || !curBlocker?.workspacePath || !curBlocker.trustDigest) return
    const startBind = bindKey, startAccount = authGen()
    onInteract?.()
    await api<{ ok?: boolean; action?: 'trust' | 'exit' }>(
      'POST',
      `/api/sessions/${sid}/conversation/agy-trust`,
      { ...pressBody(), workspace_path: curBlocker.workspacePath, trust_digest: curBlocker.trustDigest, action },
      { timeoutMs: PRESS_MS },
    )
    settleAgyBlocker(startBind, () => mountedVisible.current && alive.current && authGen() === startAccount && bindKeyNow.current === startBind)
  }
  // Quiet post-turn proactive survey detection for Antigravity CLI:
  // when a turn finishes in Chat view, probe panel-screen once after 700ms so
  // the 4-button rating card surfaces without waiting for a failed send.
  const applyLiveRef = useRef(applyLive)
  applyLiveRef.current = applyLive
  const curInlineTermShownRef = useRef(curInlineTermShown)
  curInlineTermShownRef.current = curInlineTermShown
  const prevWorkingForSurveyRef = useRef<{ bind: string; working: boolean }>({ bind: bindKey, working })
  const postTurnSurveyCancelRef = useRef<(() => void) | null>(null)
  useEffect(() => () => postTurnSurveyCancelRef.current?.(), [])
  useEffect(() => {
    const prev = prevWorkingForSurveyRef.current
    prevWorkingForSurveyRef.current = { bind: bindKey, working }
    const sameBind = prev.bind === bindKey
    if (!sameBind || working || !active || curInlineTermShown || panelOpen || waits || activeBlocker) {
      postTurnSurveyCancelRef.current?.()
      postTurnSurveyCancelRef.current = null
    }
    const b = convo.bind
    if (
      !sameBind ||
      !prev.working ||
      working ||
      !active ||
      document.hidden ||
      !b ||
      b.agent !== 'agy' ||
      isAcpSessionLike(cur.s, b) ||
      curInlineTermShown ||
      panelOpen ||
      waits ||
      activeBlocker
    ) {
      return
    }
    postTurnSurveyCancelRef.current?.()
    const account = authGen()
    const probeBind = bindKey
    const body = { pane: b.pane, pid: b.pid, start: b.start, session: b.session }
    let cancelled = false
    let ctl: AbortController | null = null
    const timer = setTimeout(() => {
      if (
        cancelled ||
        !alive.current ||
        document.hidden ||
        authGen() !== account ||
        bindKeyNow.current !== probeBind ||
        curInlineTermShownRef.current ||
        liveUiNow.current.panelOpen ||
        liveUiNow.current.waits ||
        activeBlockerNow.current
      ) {
        return
      }
      const nextCtl = new AbortController()
      ctl = nextCtl
      void api<{ blocker?: ScreenBlocker }>(
        'POST',
        `/api/sessions/${sid}/conversation/panel-screen`,
        body,
        { timeoutMs: 8000, signal: nextCtl.signal },
      ).then(
        (res) => {
          if (ctl === nextCtl) ctl = null
          if (
            cancelled ||
            !alive.current ||
            document.hidden ||
            authGen() !== account ||
            bindKeyNow.current !== probeBind ||
            curInlineTermShownRef.current ||
            liveUiNow.current.panelOpen ||
            liveUiNow.current.waits ||
            activeBlockerNow.current
          ) {
            return
          }
          const nb = normalizeScreenBlocker(res)
          if (nb?.code === 'proactive_feedback') {
            applyLiveRef.current('proactive_feedback', 'agy', nb, { nonBlocking: true })
          }
        },
        () => {
          if (ctl === nextCtl) ctl = null
        },
      )
    }, 700)
    const cancel = () => {
      cancelled = true
      clearTimeout(timer)
      ctl?.abort()
      ctl = null
    }
    postTurnSurveyCancelRef.current = cancel
  }, [working, bindKey, active, curInlineTermShown, panelOpen, waits, activeBlocker, sid, convo.bind, cur.s])

  useEffect(() => {
    if (shouldClearLiveTerminal({ waits, panelOpen })) {
      if (liveOf === bindKey) setLiveOf(null)
      if (blocker?.bind === bindKey) setBlocker(null)
    }
  }, [waits, panelOpen, liveOf, blocker?.bind, bindKey])
  useEffect(() => {
    if (!activeBlocker) return
    const logAdvanced = endSeq > activeBlocker.openedEndSeq
    applyBlockerObs({ waits, panelOpen, agentStatus: agent?.status, logAdvanced })
    if (logAdvanced) checkBlockerNow.current?.()
  }, [activeBlocker, waits, panelOpen, agent?.status, endSeq, applyBlockerObs])
  const prevActiveForBlockerRef = useRef(active)
  const blockerWatchMode = activeBlocker && active && bound ? activeBlocker.mode : null
  useEffect(() => {
    const returnedToActive = !prevActiveForBlockerRef.current && active
    prevActiveForBlockerRef.current = active
    if (returnedToActive && !document.hidden) {
      claudeCardRefreshRef.current()
    }
    if (!blockerWatchMode) {
      checkBlockerNow.current = null
      return
    }
    let alive = true
    let busy = false
    let fails = 0
    const gone = new AbortController()
    const check = () => {
      if (!alive || busy || document.hidden || !convo.bind) return
      busy = true
      api<Record<string, unknown>>('POST', `/api/sessions/${sid}/conversation/panel-screen`, compactNow.current.body(), { timeoutMs: 12000, signal: gone.signal })
        .then(
          (r) => {
            if (!alive) return
            fails = 0
            const cur = activeBlockerNow.current
            const rb = normalizeScreenBlocker(r)
            const curBindKey = interruptBindKeyNow.current
            if (
              agentKindNow.current === 'agy' &&
              rb &&
              (rb.code === 'draft' || rb.code === 'box_draft') &&
              rb.draft &&
              rb.digest &&
              isInterruptedReturnedDraft({
                agent: 'agy',
                bind: curBindKey,
                draft: rb.draft,
                complete: rb.complete,
                truncated: rb.truncated,
                chevron: rb.chevron,
                recent: recentInterruptRef.current,
                entries: interruptEntriesNow.current,
                round: interruptRoundNow.current,
                hasNewInputAfter:
                  interruptSentNow.current.some((p) => interruptOfThisNow.current(p.bind)) ||
                  (interruptQueuedNow.current?.length ?? 0) > 0,
              })
            ) {
              const clearKey = `${curBindKey}:${rb.digest}`
              if (autoClearedDraftRef.current !== clearKey) {
                autoClearedDraftRef.current = clearKey
                void api('POST', `/api/sessions/${sid}/conversation/box-draft`, { ...interruptPressBodyNow.current(), action: 'clear', digest: rb.digest }, { timeoutMs: PRESS_MS })
                  .then(() => {
                    if (alive) setBlocker((prev) => (prev && prev.bind === curBindKey ? null : prev))
                  })
                  .catch(() => {})
              }
              return
            }
            const logAdvanced = !!cur && endSeqNow.current > cur.openedEndSeq
            applyBlockerObs({
              waits: liveUiNow.current.waits,
              panelOpen: liveUiNow.current.panelOpen,
              agentStatus: agentStatusNow.current,
              logAdvanced,
              screenChecked: true,
              screenBlocker: rb ?? { code: '' },
            })
          },
          () => {
            if (!alive) return
            fails++
            // Never permanently lock the composer if screen reads fail repeatedly after manual dismiss.
            if (blockerWatchMode === 'dismissed' && fails >= 3) {
              setBlocker((cur) => (cur && cur.bind === bindKey && cur.mode === 'dismissed' ? null : cur))
            }
          },
        )
        .finally(() => {
          busy = false
        })
    }
    checkBlockerNow.current = check
    if (returnedToActive && !document.hidden) {
      check()
    }
    const onVisible = () => {
      if (!document.hidden) check()
    }
    document.addEventListener('visibilitychange', onVisible)
    const timer = setInterval(check, blockerWatchMode === 'dismissed' ? 2500 : 1500)
    return () => {
      alive = false
      if (checkBlockerNow.current === check) checkBlockerNow.current = null
      document.removeEventListener('visibilitychange', onVisible)
      clearInterval(timer)
      gone.abort()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [blockerWatchMode, active, bindKey, sid, applyBlockerObs])
  useEffect(() => {
    if (!askKey) return
    let a = suggestAsks.get(askKey)
    if (!a) {
      a = { left: SUGGEST_AT.length, text: '', seq: 0, busy: false, views: new Set() }
      suggestAsks.set(askKey, a)
      if (suggestAsks.size > 50) suggestAsks.delete(suggestAsks.keys().next().value!)
    } else if (a.text && !a.busy) {
      a.left = 1 // (found before: looked at once more, as it may be gone, taken or typed over in the terminal meanwhile)
    }
    const at = a
    let live = true
    let timer: ReturnType<typeof setTimeout> | undefined
    // The next look, if any is left and none is on its way (that one, back,
    // goes on from here: see view.next).
    const next = (wait?: number) => {
      clearTimeout(timer)
      if (at.left <= 0 || at.busy) return
      const i = SUGGEST_AT.length - at.left
      timer = setTimeout(
        () => {
          // (Behind: left for when it is in front again, none used up.)
          if (!live || document.hidden || at.left <= 0 || at.busy) return
          at.left--
          at.busy = true
          const mine = ++at.seq
          const had = at.text
          const done = (found: string | null) => {
            if (at.seq !== mine) return // (one asked since says, not this)
            at.busy = false
            if (found !== null) {
              at.text = found
              if (had && !found) at.left = 0 // (gone: not looked for again this turn)
            }
            for (const v of at.views) v.told()
            if (!at.text) [...at.views][0]?.next() // (any left: looked for again, by a view still there)
          }
          const card = claudeCard.shared() // (the card above its box, read off the same screen)
          api<{ suggestion: string; card?: ClaudeCard; box_draft?: { text: string; digest: string; truncated?: boolean; complete?: boolean; chevron?: string } }>('POST', `/api/sessions/${sid}/conversation/suggestion`, pressBody(), { timeoutMs: PRESS_MS }).then(
            (r) => {
              card?.took(r.card ?? null)
              done(r.suggestion)
              if (!live) return
              if (r.box_draft?.text && r.box_draft?.digest) {
                const curBindKey = interruptBindKeyNow.current
                const curAgent = agentKindNow.current
                if (
                  isInterruptedReturnedDraft({
                    agent: curAgent,
                    bind: curBindKey,
                    draft: r.box_draft.text,
                    complete: curAgent === 'agy' ? r.box_draft.complete === true && !r.box_draft.truncated : undefined,
                    truncated: r.box_draft.truncated,
                    chevron: r.box_draft.chevron,
                    recent: recentInterruptRef.current,
                    entries: interruptEntriesNow.current,
                    round: interruptRoundNow.current,
                    hasNewInputAfter:
                      interruptSentNow.current.some((p) => interruptOfThisNow.current(p.bind)) ||
                      (interruptQueuedNow.current?.length ?? 0) > 0,
                  })
                ) {
                  const clearKey = `${curBindKey}:${r.box_draft.digest}`
                  if (autoClearedDraftRef.current !== clearKey) {
                    autoClearedDraftRef.current = clearKey
                    void api('POST', `/api/sessions/${sid}/conversation/box-draft`, { ...interruptPressBodyNow.current(), action: 'clear', digest: r.box_draft.digest }, { timeoutMs: PRESS_MS }).catch(() => {})
                  }
                  return
                }
                const dismissed = dismissedLiveRef.current.get(bindKey) ?? null
                if (!sameBlockerReason(dismissed, 'box_draft') && !liveUiNow.current.waits && !liveUiNow.current.panelOpen) {
                  const canCard = canUseDraftCard({
                    code: 'box_draft',
                    agent: convo.bind?.agent,
                    draft: r.box_draft.text,
                    digest: r.box_draft.digest,
                    complete: r.box_draft.complete,
                    truncated: r.box_draft.truncated,
                  })
                  const draftComplete =
                    r.box_draft.complete === false || r.box_draft.truncated === true
                      ? false
                      : r.box_draft.complete === true
                        ? true
                        : undefined
                  setBlocker((cur) => {
                    if (cur && cur.bind === bindKey && cur.mode === 'terminal') return cur
                    if (canCard) {
                      if (
                        cur &&
                        cur.bind === bindKey &&
                        cur.mode === 'draft_card' &&
                        cur.draft === r.box_draft!.text &&
                        cur.digest === r.box_draft!.digest &&
                        cur.draftComplete === draftComplete
                      ) {
                        return cur
                      }
                      setDraftCardError('')
                      return {
                        bind: bindKey,
                        reason: 'box_draft',
                        mode: 'draft_card',
                        draft: r.box_draft!.text,
                        digest: r.box_draft!.digest,
                        draftComplete,
                        openedEndSeq: endSeqNow.current,
                      }
                    }
                    setDraftCardError('')
                    return {
                      bind: bindKey,
                      reason: 'box_draft',
                      mode: 'terminal',
                      draftComplete: false,
                      openedEndSeq: endSeqNow.current,
                    }
                  })
                }
              } else {
                setBlocker((cur) => {
                  if (cur && cur.bind === bindKey && (cur.reason === 'box_draft' || cur.reason === 'draft')) {
                    dismissedLiveRef.current.delete(bindKey)
                    setDraftCardError('')
                    return null
                  }
                  return cur
                })
              }
            },
            () => {
              card?.failed()
              done(null)
            },
          )
        },
        wait ?? (at.text ? 300 : SUGGEST_AT[i] - (i ? SUGGEST_AT[i - 1] : 0)),
      )
    }
    const view = { told, next: () => next() }
    at.views.add(view)
    told()
    next()
    return () => {
      live = false
      clearTimeout(timer)
      at.views.delete(view)
      if (!at.text) [...at.views][0]?.next() // (a look of this view's to come: another view still there takes it on)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [askKey, inFront])
  const suggestion = (askKey && suggestAsks.get(askKey)?.text) || null // (askKey: nothing in the way of sending)
  const to = agent ? [agent.title?.trim().startsWith('<') ? '' : agent.title, agent.where].filter((x) => x && x !== '~').join(' · ') : ''
  // (A Codex at work takes a message into the turn under way, as its own
  // Enter does: it says so.)
  const steers = convo.bind?.agent === 'codex' && agent?.status === 'working'
  // Track a newly-begun session refresh (when a fresh NO_SESSION bind hits
  // agent_changed because the agent just opened its rollout/session file), so
  // the composer immediately stays disabled with live status until that refresh
  // settles (or times out after BEGUN_REFRESH_MAX_MS, preventing permanent lock
  // when a transient agent_changed refreshes back to NO_SESSION + no_log).
  const [begunRefresh, setBegunRefresh] = useState<BegunRefreshState | null>(null)
  const begunRefreshN = useRef(0)
  const rowSessionId = row && !row.lost ? row.a.session : undefined
  const rowWaitKind = row && !row.lost ? row.a.wait_kind : undefined
  const begunRefreshing = isBegunRefreshActive(begunRefresh, bindKey, convo.status, convo.bind?.session, Date.now())
  useEffect(() => {
    if (!begunRefresh) return
    const now = Date.now()
    if (!isBegunRefreshActive(begunRefresh, bindKey, convo.status, convo.bind?.session, now)) {
      setBegunRefresh(null)
      return
    }
    const reqId = begunRefresh.id
    const onVisibility = () => {
      if (document.hidden) {
        setBegunRefresh((cur) => (cur && cur.id === reqId && cur.since !== null ? { ...cur, since: null } : cur))
      } else {
        setBegunRefresh((cur) => (cur && cur.id === reqId && cur.since === null ? { ...cur, since: Date.now() } : cur))
      }
    }
    document.addEventListener('visibilitychange', onVisibility)
    if (begunRefresh.since === null) {
      if (!document.hidden) {
        setBegunRefresh((cur) => (cur && cur.id === reqId && cur.since === null ? { ...cur, since: Date.now() } : cur))
      }
      return () => document.removeEventListener('visibilitychange', onVisibility)
    }
    if (document.hidden) {
      setBegunRefresh((cur) => (cur && cur.id === reqId && cur.since !== null ? { ...cur, since: null } : cur))
      return () => document.removeEventListener('visibilitychange', onVisibility)
    }
    const left = Math.max(0, begunRefresh.since + BEGUN_REFRESH_MAX_MS - now)
    const timer = window.setTimeout(() => {
      setBegunRefresh((cur) => (cur?.id === reqId ? null : cur))
    }, left)
    return () => {
      document.removeEventListener('visibilitychange', onVisibility)
      window.clearTimeout(timer)
    }
  }, [begunRefresh, convo.status, convo.bind?.session, bindKey])
  useEffect(() => {
    if (bound && convo.bind?.session === NO_SESSION && rowSessionId && rowSessionId !== NO_SESSION) {
      convo.refresh()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [bound, convo.bind?.session, rowSessionId])
  // UX-2: preemptively hydrate real session IDs via a debounced silent refresh
  // whenever the sidebar/snapshot row already reports a real session while the
  // open conversation bind is still empty or NO_SESSION for the same pane.
  const hydratedInitialRef = useRef('')
  useEffect(() => {
    if (
      !shouldHydrateInitialSessionBind({
        active,
        switching: !alive.current,
        rowSession: rowSessionId,
        rowPane: row && !row.lost ? row.a.pane_id : undefined,
        curPane: cur.pane,
        bind: convo.bind,
      })
    ) {
      return
    }
    const hydrateKey = `${cur.key}:${rowSessionId}`
    if (hydratedInitialRef.current === hydrateKey) return
    const timer = window.setTimeout(() => {
      if (!alive.current) return
      hydratedInitialRef.current = hydrateKey
      convo.refresh()
    }, 120)
    return () => window.clearTimeout(timer)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [active, cur.key, cur.pane, convo.bind?.pane, convo.bind?.pid, convo.bind?.start, convo.bind?.session, rowSessionId, row?.lost, row?.a.pane_id])
  // Why it cannot send now, if it cannot.
  // (Waiting for an answer, a message's Enter could take an option of its
  // question, or of a permission it asks: the answer first.)
  const activeBlockerKey = activeBlocker && !activeBlocker.nonBlocking ? composerBlockKey(activeBlocker.reason) : null
  const hostReconnecting = latestSession.state === 'reconnecting'
  const unboundKey = composerUnboundCopyKey(convo.status, convo.reason, agent)
  const composerBlock = resolveComposerBlockState({
    hostReconnecting,
    otherAgent: agent?.other,
    exited: agent?.exited,
    lost: agent?.lost,
    starting: !!starting,
    bound,
    convoStatus: convo.status,
    convoReason: convo.reason,
    bindSession: convo.bind?.session,
    rowSession: rowSessionId,
    begunRefreshing,
    agent,
    unboundKey,
    waitKind: rowWaitKind || convo.waitingFor,
    waits,
    answered,
    dialogOpen: !!agent?.dialog,
    activeBlockerKey,
  })
  const composerBlockIgnoreDraft = resolveComposerBlockState({
    hostReconnecting,
    otherAgent: agent?.other,
    exited: agent?.exited,
    lost: agent?.lost,
    starting: !!starting,
    bound,
    convoStatus: convo.status,
    convoReason: convo.reason,
    bindSession: convo.bind?.session,
    rowSession: rowSessionId,
    begunRefreshing,
    agent,
    unboundKey,
    waitKind: rowWaitKind || convo.waitingFor,
    waits,
    answered,
    dialogOpen: !!agent?.dialog,
    activeBlockerKey:
      activeBlocker && (activeBlocker.reason === 'box_draft' || activeBlocker.reason === 'draft')
        ? null
        : activeBlockerKey,
  })
  const blocked = composerBlock.key ? t(composerBlock.key, composerBlock.params) : null
  const blockedIgnoreDraft = composerBlockIgnoreDraft.key
    ? t(composerBlockIgnoreDraft.key, composerBlockIgnoreDraft.params)
    : null
  const blockedBannerActions = resolveBlockedBannerActions({
    reasonCode: composerBlock.reasonCode,
    activeBlocker,
    agent: convo.bind?.agent ?? agent?.program,
    waitKind: rowWaitKind || convo.waitingFor,
    canInlineLive: liveFor(convo.bind?.agent) && !!convo.bind,
  })
  const composerDisabled = composerBlock.disabled
  // Send and stop are one button while it works: send with something to
  // send, else stop. Not stop for a moment after a send, though: the box
  // empties as it goes, and a second tap meant as send would stop it.
  // (When, kept by the agent: this view goes with another shown, and comes back.)
  const [sentAt, setSentAtState] = useState(() => {
    const at = lastSends.get(cur.key) ?? 0
    return Date.now() - at < STOP_AFTER_SEND_MS ? at : 0
  })
  const setSentAt = (at: number) => {
    lastSends.set(cur.key, at)
    setSentAtState(at)
  }
  useEffect(() => {
    if (!sentAt) return
    const timer = setTimeout(() => setSentAtState(0), Math.max(0, sentAt + STOP_AFTER_SEND_MS - Date.now()))
    return () => clearTimeout(timer)
  }, [sentAt])
  // (The question's card in the box's place: the box, its stop too, out of sight.)
  const hasVisibleDraft = hasNonEmptyDraft || hasHistoryOnlyDraft
  const askHides = !!(waits && replyTo && !answered && (convo.status === 'ready' || convo.status === 'none') && !hasVisibleDraft && !hasActiveUpload)
  const stopPlacement = resolveComposerStopPlacement({
    pi,
    canPress,
    askHides,
    sending,
    sentAt,
    hasDraft: hasVisibleDraft,
    hasUpload: hasActiveUpload,
  })
  const stopNote = said?.what === 'stop' && said.bind === bindKey ? said.text : undefined
  const interruptDisabled = sending || !!(said?.busy && said.bind === bindKey)
  // (queue: a Codex's, queued after its turn — Tab, its own "tab to queue
  // message" — not into the turn it is at, as Enter is.)
  // Shared by the composer, diff review comments, and multi-agent broadcast so
  // text expansion, length limits, busy queueing, failure put-back, and error
  // classification stay strictly identical.
  const sendMessage = (
    rawText: string,
    opts?: {
      queue?: boolean
      queueIfBusy?: boolean
      fromComposer?: boolean
      putBackOnFail?: boolean
      expectedIdentity?: BroadcastTargetIdentity
      ignoreClearedDraftBlocker?: boolean
      silentTransientStartup?: boolean
      requireInitialSession?: boolean
      _autoContinued?: boolean
    },
  ): Promise<ConversationSendOutcome> => {
    const rejectSend = (error: string, errorCode?: string): Promise<ConversationSendOutcome> =>
      Promise.resolve({ ok: false, status: 'rejected', error, ...(errorCode ? { errorCode } : {}) })
    const skipSend = (error: string, errorCode?: string): Promise<ConversationSendOutcome> =>
      Promise.resolve({ ok: false, status: 'skipped', error, ...(errorCode ? { errorCode } : {}) })
    const sentOk = (): Promise<ConversationSendOutcome> => Promise.resolve({ ok: true, status: 'sent' })
    const fromComposer = !!opts?.fromComposer
    const silentTransient = !!opts?.silentTransientStartup
    const queue = opts?.queue
    const expectedIdentity = opts?.expectedIdentity
    const effBlocked = opts?.ignoreClearedDraftBlocker ? blockedIgnoreDraft : blocked
    const composerUploadActive = !!composerRef.current?.hasActiveUpload()
    if (fromComposer && composerRef.current?.isDictationBusy()) {
      const msg = t('speech.waitFinish')
      toast(msg, true)
      return rejectSend(msg)
    }
    if (pi) {
      const msg = t('convo.piReadOnly')
      if (fromComposer) toast(msg, true)
      return rejectSend(msg)
    }
    const rawBind = convo.bind
    if (sending) {
      return rejectSend(t('broadcast.reason.sending'), 'sending')
    }
    if (fromComposer ? !rawText.trim() && !composerUploadActive : !rawText.trim()) {
      return rejectSend(t('convo.err.textInvalid'), 'text_invalid')
    }
    if (expectedIdentity) {
      if (!rawBind) {
        return skipSend(t('broadcast.skippedAgentChanged'), 'agent_changed')
      }
      const checkedBind = pinBroadcastBind(expectedIdentity, rawBind, { terminalId: cur.row?.a.terminal_id })
      if (!checkedBind) {
        convo.refresh()
        return skipSend(t('broadcast.skippedAgentChanged'), 'agent_changed')
      }
    }
    const b = expectedIdentity && rawBind
      ? pinBroadcastBind(expectedIdentity, rawBind, { terminalId: cur.row?.a.terminal_id })
      : rawBind
    if (effBlocked || !b) {
      const msg = effBlocked ?? t('agents.cannotSend')
      if (fromComposer) toast(msg, true)
      return rejectSend(msg, 'blocked')
    }
    if (fromComposer && composerUploadActive) {
      const msg = t('term.waitUpload')
      toast(msg, true) // (its path is not in the draft yet; nor, while it goes up, in an empty one)
      return rejectSend(msg)
    }
    const prepared = prepareConversationSendText({ rawText, hostId: cur.s.host_id, agent: b.agent })
    if (!prepared.ok) {
      if (fromComposer) toast(prepared.message, true)
      return rejectSend(prepared.message)
    }
    const { text, shown } = prepared
    const was = rawText // (what is typed meanwhile is a new draft: it stays)
    if (fromComposer) onInteract?.()
    const sentBind = bindKey
    const isWorkingNow = working || agent?.status === 'working'
    if (fromComposer && b.agent === 'agy') {
      const agyRoute = classifyAgySlashCommand(text)
      const clearComposerDraft = () => {
        const wentDraft = getDraft(draftKey) === was
        if (wentDraft) keepDraft(draftKey, '')
        if (composerRef.current?.getHistoryPos() === was) composerRef.current.showSent(null)
        return wentDraft
      }
      if (agyRoute.tier === 'A') {
        switch (agyRoute.action) {
          case 'open_runs': {
            const targetKind: AgyRunsKind = agyRoute.kind === 'effort' ? (canEffort && !canModel ? 'effort' : 'model') : agyRoute.kind
            clearComposerDraft()
            openRuns(targetKind)
            return sentOk()
          }
          case 'pick_model': {
            clearComposerDraft()
            pickModel(agyRoute.model)
            return sentOk()
          }
          case 'pick_effort': {
            clearComposerDraft()
            pickEffort(agyRoute.effort)
            return sentOk()
          }
          case 'invalid_effort': {
            const msg = t('convo.agyInvalidEffort')
            toast(msg, true)
            return rejectSend(msg)
          }
          case 'pick_mode': {
            clearComposerDraft()
            pickMode(agyRoute.mode)
            return sentOk()
          }
          case 'invalid_mode': {
            const msg = t('convo.agyInvalidMode')
            toast(msg, true)
            return rejectSend(msg)
          }
          case 'host_history': {
            if (canHostHistory) {
              clearComposerDraft()
              setHostHistory(true)
              return sentOk()
            }
            // Fall through to Tier C when host history dialog is unavailable.
            break
          }
          case 'rewind_hint': {
            const msg = t('convo.agyUndoHint')
            toast(msg)
            return rejectSend(msg)
          }
        }
      } else if (agyRoute.tier === 'B') {
        if (isWorkingNow) {
          const msg = t('ops.onlyIdle')
          toast(msg, true)
          return rejectSend(msg)
        }
        const key = draftKey
        const wentDraft = clearComposerDraft()
        const accountAtOp = authGen()
        return runOp(b, agyRoute.command).then(
          () => {
            if (authGen() !== accountAtOp) return { ok: true, status: 'sent' as const }
            if (agyRoute.rebindAfter) {
              convo.refresh()
              window.setTimeout(() => {
                if (alive.current && authGen() === accountAtOp && bindKeyNow.current === sentBind) {
                  convo.refresh()
                }
              }, 600)
            }
            return { ok: true, status: 'sent' as const }
          },
          (e) => {
            if (authGen() !== accountAtOp) {
              return { ok: false, status: 'rejected' as const, error: errorText(e) }
            }
            if (wentDraft && !getDraft(key).trim()) {
              keepDraft(key, was)
              if (draftKeyNow.current === key) {
                composerRef.current?.clearEmptyHistoryOverlay(key)
              }
            }
            const msg = errorText(e)
            toast(msg, true)
            return { ok: false, status: 'rejected' as const, error: msg }
          },
        )
      }
    }
    sendErrMetaRef.current = null
    setSendErr(null)
    setModelSwitchErr((cur) => (cur && cur.bind === sentBind && cur.blockerBacked ? null : cur))
    setSending(true)
    setSentAt(Date.now())
    const last = convo.entries.length ? convo.entries[convo.entries.length - 1] : undefined
    const isFirstMessage = convo.status !== 'ready' || convo.entries.length === 0
    const after = last ? last.seq : 0
    const afterTs = last?.ts
    const at = Date.now()
    const account = authGen() // (signed out meanwhile: nothing of it is kept for the next account)
    const focused = fromComposer && !!composerRef.current?.isFocused()
    // It shows at once, as sending, so the box emptying is not all there is
    // to see while the gateway types it on the host; what became of it is
    // said when the answer comes.
    const id = Date.now() * 100 + (++sentN.current % 100)
    const mark = (extra: Partial<Sent>) => setSent((ps) => ps.map((p) => (p.id === id ? { ...p, ...extra } : p)))
    const drop = () => setSent((ps) => ps.filter((p) => p.id !== id))
    setSent((ps) =>
      appendPendingSent(ps, {
        id,
        text,
        shown,
        beforeQueued: queueRows(convo.queued).map((q) => q.key),
        state: 'sending' as const,
        bind: bindKey,
        after,
        afterTs,
        gen: convo.gen,
        at,
        idleSinceMs: isWorkingNow ? undefined : at,
        sinceAt: cur.row && !cur.row.lost ? cur.row.a.since : undefined,
      }),
    )
    // The box is emptied with it (the draft kept too, even if put aside
    // meanwhile, or shown by another of this page since); what it held comes
    // back if the message is refused.
    const went = fromComposer && getDraft(draftKey) === was
    if (went) keepDraft(draftKey, '')
    if (fromComposer && composerRef.current?.getHistoryPos() === was) composerRef.current.showSent(null) // (an entry sent again: the draft put aside is back)
    // What was typed comes back to the box it was typed in, if nothing was
    // typed there since; shown again only while that box is the one in
    // front (another agent's is its own).
    const key = draftKey
    const putBack = (uncertain = false) => {
      // P1-2: never write an old account's draft into a newly signed-in account.
      if (authGen() !== account) return
      // (Seen in the log since, whatever the request then said: it went.)
      if ((!went && !opts?.putBackOnFail) || arrived.current.has(id)) return
      const curDraft = getDraft(key)
      if (uncertain) {
        // For uncertain outcomes (unknown/network), the pending bubble stays
        // in the thread with `was`; if the user already started typing a new
        // draft B, do NOT merge A into B so A arriving later never leaves A+B
        // stuck in the box.
        if (curDraft.trim()) return
        keepDraft(key, was)
      } else {
        // P1-5: for explicit refusals where the bubble is dropped, safely merge
        // A with any concurrent draft B so neither is lost.
        const next = curDraft.trim() ? mergeResendDraft(curDraft, was) : was
        keepDraft(key, next)
      }
      if (draftKeyNow.current === key) {
        composerRef.current?.clearHistoryOverlay()
      }
    }

    const origSessionId = sid
    const origHostId = cur.s.host_id
    const origTerminalId = cur.row?.a.terminal_id
    const waitForInitialSessionRebind = (
      origBind: ConvoBind,
      expectedVerifiedSession: string,
    ): Promise<{ bind: ConvoBind; gen: number; entries: ConvoEntry[]; queued: typeof convo.queued } | null> =>
      new Promise((resolve) => {
        let settled = false
        let timer: ReturnType<typeof setTimeout> | undefined
        const finish = (val: { bind: ConvoBind; gen: number; entries: ConvoEntry[]; queued: typeof convo.queued } | null) => {
          if (settled) return
          settled = true
          initialBindWaitersRef.current.delete(check)
          if (timer !== undefined) clearTimeout(timer)
          resolve(val)
        }
        const check = () => {
          const snap = liveSendCtxRef.current
          if (!alive.current || authGen() !== account) {
            finish(null)
            return
          }
          if (snap.sid !== origSessionId || snap.hostId !== origHostId || (origTerminalId && snap.terminalId !== origTerminalId)) {
            finish(null)
            return
          }
          if (
            snap.bind &&
            validateInitialSessionRebind({
              alive: alive.current,
              accountMatched: authGen() === account,
              origSessionId,
              curSessionId: snap.sid,
              origHostId,
              curHostId: snap.hostId,
              origTerminalId,
              curTerminalId: snap.terminalId,
              expectedVerifiedSession,
              origBind,
              nextBind: snap.bind,
              entries: snap.entries,
              queued: snap.queued,
            })
          ) {
            finish({ bind: snap.bind, gen: snap.gen, entries: snap.entries, queued: snap.queued })
          }
        }
        initialBindWaitersRef.current.add(check)
        timer = setTimeout(() => finish(null), 1500)
        convo.refresh(() => {
          if (!settled) setTimeout(check, 0)
        })
        check()
      })

    let didInitialRebind = false
    let reboundSession = ''
    const attemptSend = (b: ConvoBind, sentBind: string, autoContinued: boolean): Promise<ConversationSendOutcome> =>
      postConversationSend({
        sessionId: sid,
        bind: b,
        text,
        queue,
        queueIfBusy: opts?.queueIfBusy,
        requireInitialSession: autoContinued,
        timeoutMs: SEND_MS,
      })
        .then((r): Promise<ConversationSendOutcome> | ConversationSendOutcome => {
          if (authGen() !== account) {
            drop()
            return { ok: false, status: 'rejected', error: t('broadcast.sendFailed') }
          }
          // (The same words were in its box already — put back there by a stop: Enter only.)
          if (r?.in_box) toast(t('convo.inBoxSent'))
          clearSurveyBlockerForBind(sentBind)
          recentInterruptRef.current = null
          setRecentInterrupt(null)
          // (Queued: said so once it is — Tab pressed — not before: review q-2.)
          const codexQueued = b.agent === 'codex' && (!!queue || !!r?.queued)
          const isSteering = isWorkingNow && !codexQueued && (b.agent === 'codex' ? true : !!queue)
          const isQueuedAfter = isWorkingNow && !codexQueued && !isSteering
          mark({
            state: 'waiting',
            ...(codexQueued ? { queued: true } : {}),
            ...(isQueuedAfter ? { queuedAfterTurn: true } : {}),
            ...(isSteering ? { steeringTurn: true } : {}),
          })
          convo.refresh() // (it is in its log already: read now, not at the next tick)
          if (isFirstMessage) {
            for (const tm of firstMsgRefreshTimersRef.current) clearTimeout(tm)
            firstMsgRefreshTimersRef.current = FIRST_MSG_REFRESH_DELAYS_MS.map((delayMs) =>
              setTimeout(() => {
                if (!alive.current || authGen() !== account || !ofThisNow.current(sentBind)) return
                if (liveSendCtxRef.current.entries.length > 0) return
                convo.refresh()
              }, delayMs),
            )
            for (const tm of firstMsgSessionTimersRef.current) clearTimeout(tm)
            firstMsgSessionTimersRef.current = FIRST_MSG_SESSION_REFRESH_DELAYS_MS.map((delayMs) =>
              setTimeout(() => {
                if (!alive.current || authGen() !== account || !ofThisNow.current(sentBind)) return
                readSessionsNow()
              }, delayMs),
            )
          }
          agySlashProbeRef.current?.cancel()
          agySlashProbeRef.current = null
          if (b.agent === 'agy' && isCommand(text)) {
            // Antigravity interactive slash commands (/usage, /tasks, /rewind, /resume, /model)
            // open a terminal picker without writing a new JSONL line; probe panel-screen
            // shortly after send succeeds so the inline PanelWindow pops open right away.
            dismissedLiveRef.current.delete(sentBind)
            const probeDelays = [300, 950]
            const probeStart = Date.now()
            let cancelled = false
            let timer: ReturnType<typeof setTimeout> | undefined
            let ctl: AbortController | null = null
            const cancel = () => {
              cancelled = true
              if (timer !== undefined) clearTimeout(timer)
              timer = undefined
              ctl?.abort()
              ctl = null
            }
            const probe = { cancel }
            agySlashProbeRef.current = probe
            const runProbe = (attempt: number) => {
              if (cancelled || !alive.current) return
              const wait = Math.max(0, probeDelays[attempt] - (Date.now() - probeStart))
              timer = setTimeout(() => {
                timer = undefined
                if (cancelled || !alive.current || authGen() !== account || bindKeyNow.current !== sentBind) return
                if (liveUiNow.current.panelOpen || liveUiNow.current.waits || activeBlockerNow.current) return
                const nextCtl = new AbortController()
                ctl = nextCtl
                void api<{ blocker?: ScreenBlocker }>(
                  'POST',
                  `/api/sessions/${sid}/conversation/panel-screen`,
                  { pane: b.pane, pid: b.pid, start: b.start, session: b.session },
                  { timeoutMs: 8000, signal: nextCtl.signal },
                ).then(
                  (res) => {
                    if (ctl === nextCtl) ctl = null
                    if (cancelled || !alive.current || authGen() !== account || bindKeyNow.current !== sentBind) return
                    if (res?.blocker?.code) {
                      if (!liveUiNow.current.panelOpen && !liveUiNow.current.waits && !activeBlockerNow.current) {
                        applyLive(res.blocker.code, b.agent, res.blocker)
                      }
                      if (agySlashProbeRef.current === probe) agySlashProbeRef.current = null
                      return
                    }
                    if (attempt + 1 < probeDelays.length) runProbe(attempt + 1)
                    else if (agySlashProbeRef.current === probe) agySlashProbeRef.current = null
                  },
                  () => {
                    if (ctl === nextCtl) ctl = null
                    if (cancelled || !alive.current || authGen() !== account || bindKeyNow.current !== sentBind) return
                    if (attempt + 1 < probeDelays.length) runProbe(attempt + 1)
                    else if (agySlashProbeRef.current === probe) agySlashProbeRef.current = null
                  },
                )
              }, wait)
            }
            runProbe(0)
          }
          const outcome: ConversationSendOutcome = {
            ok: true,
            status: b.agent === 'codex' ? (codexQueued ? 'queued' : 'sent') : isWorkingNow ? 'queued' : 'sent',
            inBox: r?.in_box,
          }
          // Claude Code "send now" with text: only after the message is confirmed
          // queued in Claude Code do we trigger Ctrl+X Ctrl+S to interrupt the step
          // and deliver it immediately. Errors here never put back the sent draft.
          if (queue && (b.agent ?? 'claude') === 'claude') {
            const n = ++saidN.current
            const bind = sentBind
            setSaid({ what: 'now', text: t('convo.sendingNow'), busy: true, n, bind })
            const settle = (msg: string) => setSaid((cur) => (cur?.n === n ? { what: 'now', text: msg, busy: false, n, bind } : cur))
            return api('POST', `/api/sessions/${sid}/conversation/send-now`, { pane: b.pane, pid: b.pid, start: b.start, session: b.session }, { timeoutMs: PRESS_MS })
              .then(() => {
                if (authGen() !== account) return outcome
                settle(t('convo.sentNow'))
                convo.refresh()
                return outcome
              })
              .catch((e) => {
                if (authGen() !== account) return outcome
                const msg = refusal(e)
                settle(msg)
                toast(msg, true)
                return outcome
              })
          }
          return outcome
        })
        .catch(async (e): Promise<ConversationSendOutcome> => {
          if (authGen() !== account) {
            drop()
            return { ok: false, status: 'rejected', error: t('broadcast.sendFailed') }
          }
          // UX-2: controlled single auto-continue when the exact same process
          // bound on NO_SESSION just initialized its first 0-turn session.
          const verifiedSession = e instanceof ApiError && typeof e.extra?.verified_session === 'string' ? e.extra.verified_session : ''
          if (
            e instanceof ApiError &&
            canAutoContinueInitialSession({
              code: e.code,
              extraReason: e.extra?.reason,
              extraVerifiedSession: verifiedSession,
              isBroadcast: !!expectedIdentity,
              isSlashCommand: isCommand(text),
              isImmediate: !!(queue && b.agent === 'agy'),
              alreadyAutoContinued: autoContinued,
              origBind: b,
            })
          ) {
            const rebound = await waitForInitialSessionRebind(b, verifiedSession)
            // P1-2: if the user signed out or switched account while waiting,
            // exit immediately without touching the new account's draft or UI.
            if (authGen() !== account) {
              drop()
              return { ok: false, status: 'rejected', error: t('broadcast.sendFailed') }
            }
            if (
              rebound &&
              validateInitialSessionRebind({
                alive: alive.current,
                accountMatched: authGen() === account,
                origSessionId,
                curSessionId: liveSendCtxRef.current.sid,
                origHostId,
                curHostId: liveSendCtxRef.current.hostId,
                origTerminalId,
                curTerminalId: liveSendCtxRef.current.terminalId,
                expectedVerifiedSession: verifiedSession,
                origBind: b,
                nextBind: rebound.bind,
                entries: rebound.entries,
                queued: rebound.queued,
              })
            ) {
              const nextBindKey = `${rebound.bind.pane} ${rebound.bind.pid} ${rebound.bind.start} ${rebound.bind.session}`
              const nextLast = rebound.entries.length ? rebound.entries[rebound.entries.length - 1] : undefined
              mark({
                bind: nextBindKey,
                gen: rebound.gen,
                after: nextLast ? nextLast.seq : 0,
                afterTs: nextLast?.ts,
              })
              didInitialRebind = true
              reboundSession = rebound.bind.session
              return attemptSend(rebound.bind, nextBindKey, true)
            }
            drop()
            const msg = t('agents.initialSessionRetry')
            if (!silentTransient) {
              putBack()
              reportSendError(sentBind, msg)
            }
            return {
              ok: false,
              status: 'rejected',
              error: msg,
              errorCode: 'initial_session_rebind',
              ...(verifiedSession ? { reboundSession: verifiedSession } : {}),
            }
          }
          const errCode = e instanceof ApiError ? e.code : undefined
          const suppressTransient = silentTransient && isTransientAutoSendStartupError(errCode)
          const liveRes = !suppressTransient && e instanceof ApiError ? applyLive(e.code, b.agent, e.extra) : undefined
          const liveHint =
            liveRes?.action ??
            (e instanceof ApiError && needsTerminalActionOnSendError(e.code)
              ? {
                  label: t(isAcpSessionLike(cur.s, convo.bind) ? 'convo.convertToTerminalAndOpen' : 'convo.showTerminal'),
                  run: () => {
                    if ((b.agent ?? convo.bind?.agent) === 'agy' && openCurInlineTermView()) return
                    openTerminal()
                  },
                }
              : undefined)
          // Whether it went is not known (the gateway lost the host on the way,
          // or the answer was lost on its way here): it is looked for as one
          // sent, the draft staying until it is seen.
          if (e instanceof ApiError && (e.code === 'typed_not_sent' || e.code === 'typed_other_view' || e.code === 'typed_check_failed' || e.code === 'enter_not_taken')) {
            // UX-5: typed_not_sent / enter_not_taken transition immediately to
            // 'stuck' with in-page Submit now / Withdraw to input box actions
            // (preserving `was` without duplicating draft back into composer).
            const msg =
              e.code === 'typed_not_sent'
                ? t('agents.typedNotSent')
                : e.code === 'enter_not_taken'
                  ? t('agents.enterNotTaken')
                  : e.code === 'typed_check_failed'
                    ? t(e.extra.stage === 'after_enter' ? 'error.typed_check_failed_after_enter' : 'error.typed_check_failed')
                    : t('convo.err.typedOtherView')
            const stage = typeof e.extra?.stage === 'string' ? e.extra.stage : undefined
            reportSendError(sentBind, msg, liveHint, { code: e.code, stage })
            mark({ state: isStuckSendErrorCode(e.code) ? 'stuck' : 'waiting', was })
            return { ok: false, status: 'rejected', error: msg, errorCode: errCode, uncertain: true }
          }
          if (isCorraldUnknownResult(e)) {
            // Helper daemon write result unconfirmed (409 corrald_unknown_result):
            // do not auto-resend; show warning right below the message in the thread.
            mark({ state: 'waiting', unknownResult: true })
            return { ok: false, status: 'rejected', error: t('convo.pending.unknownResult'), errorCode: errCode, uncertain: true }
          }
          if (e instanceof ApiError && (e.code === 'unknown' || e.code === 'network')) {
            // (It is looked for as one sent; the draft comes back until it is seen.)
            const msg = t('agents.sendUnknown')
            reportSendError(sentBind, msg, liveHint)
            putBack(true)
            mark({ state: 'waiting', was })
            return { ok: false, status: 'rejected', error: msg, errorCode: errCode, uncertain: true }
          }
          drop()
          if (suppressTransient) {
            return { ok: false, status: 'rejected', error: refusal(e, false), errorCode: errCode }
          }
          putBack() // (it never went: what was typed comes back, to be sent again)
          if (
            liveRes?.decision === 'draft_card' ||
            liveRes?.decision === 'survey_card' ||
            liveRes?.decision === 'trust_card' ||
            liveRes?.decision === 'open'
          ) {
            return { ok: false, status: 'rejected', error: refusal(e, false), errorCode: errCode }
          }
          // (A Codex read with no log, which has begun one since — its first
          // message: not typed to the one it began, which the page has not
          // read yet; read now, to be sent again there.)
          if (e instanceof ApiError && e.code === 'agent_changed' && (b.agent === 'codex' || b.agent === 'agy') && b.session === NO_SESSION) {
            const reqId = ++begunRefreshN.current
            const req: BegunRefreshState = { bind: sentBind, since: document.hidden ? null : Date.now(), id: reqId }
            setBegunRefresh(req)
            convo.refresh(() => setBegunRefresh((cur) => (cur?.id === reqId ? null : cur)))
            const msg = t('agents.codexBegun')
            reportSendError(sentBind, msg)
            return { ok: false, status: 'rejected', error: msg, errorCode: errCode }
          }
          // (Words typed in its terminal input: not sent onto them — what to do, said.)
          if (e instanceof ApiError && e.code === 'draft' && (b.agent === 'codex' || b.agent === 'agy' || b.agent === 'devin')) {
            const msg = t('agents.codexDraft')
            reportSendError(sentBind, msg, liveHint)
            return { ok: false, status: 'rejected', error: msg, errorCode: errCode }
          }
          // (Another agent in the pane now: the page reads it at once — the
          // gateway looks again for it — to be seen before sending there.)
          if (e instanceof ApiError && e.code === 'agent_changed') {
            convo.refresh()
            if (expectedIdentity) {
              return { ok: false, status: 'skipped', error: t('broadcast.skippedAgentChanged'), errorCode: errCode }
            }
            const msg = t('agents.changedRefresh')
            reportSendError(sentBind, msg)
            return { ok: false, status: 'rejected', error: msg, errorCode: errCode }
          }
          if (e instanceof ApiError && e.code === 'agent_waiting') {
            convo.refresh()
          }
          const msg = refusal(e, false)
          reportSendError(sentBind, msg, liveHint, { blockerBacked: isBlockerBackedCode(errCode), code: errCode })
          return { ok: false, status: 'rejected', error: msg, errorCode: errCode }
        })

    return attemptSend(b, sentBind, !!opts?._autoContinued || (!!opts?.requireInitialSession && b.session !== NO_SESSION))
      .then((res) => (!res.ok && didInitialRebind ? { ...res, initialRebound: true, reboundSession } : res))
      .finally(() => {
      setSending(false)
      // (Back to the box only from it, and only if the focus went nowhere meanwhile.)
      if (focused) composerRef.current?.focusIfUnfocused()
    })
  }
  sendMessageRef.current = sendMessage
  const [autoSendRetryTick, setAutoSendRetryTick] = useState(0)
  const autoSendRetryTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  const autoSendClaimedReqRef = useRef<string | null>(null)
  const pendingAutoSendActive = isPendingAutoSendActive(pendingAutoSend)
  const autoSendEntriesContain = (entries: readonly ConvoEntry[], text: string) =>
    entries.some(
      (e) =>
        e.role === 'user' &&
        !e.gone &&
        sameMessage(
          e.parts.map((p) => p.text ?? '').join(''),
          text,
        ),
    )
  const persistAutoSendRetryDraft = (text: string) => {
    const k = draftKeyNow.current
    const curDraft = getDraft(k)
    if (curDraft === text) return
    if (!curDraft.trim()) {
      if (composerRef.current) composerRef.current.setDraft(text)
      else keepDraft(k, text)
    }
  }
  const restoreCanceledAutoSendDraft = (text: string) => {
    const k = draftKeyNow.current
    const curDraft = getDraft(k)
    if (curDraft === text) return
    const next = curDraft.trim() ? mergeResendDraft(curDraft, text) : text
    if (next === curDraft) return
    if (composerRef.current) composerRef.current.setDraft(next)
    else keepDraft(k, next)
  }
  const clearAutoSendDraftIfMatched = (text: string) => {
    if (getDraft(draftKeyNow.current) === text) {
      if (composerRef.current) composerRef.current.setDraft('')
      else keepDraft(draftKeyNow.current, '')
    }
    if (draftKeyNow.current !== baseKey && getDraft(baseKey) === text) {
      keepDraft(baseKey, '')
    }
  }
  useEffect(() => () => {
    clearTimeout(autoSendRetryTimerRef.current)
  }, [])
  useEffect(() => {
    if (!active || !pendingAutoSend || pendingAutoSend.inFlight || !onUpdatePendingAutoSend) return
    const rec = pendingAutoSend
    const accountAtEffect = authGen()
    const handleExpire = () => {
      if (authGen() !== accountAtEffect || !activeNowRef.current) return
      let expired = false
      onUpdatePendingAutoSend(cur.key, rec.reqId, (c) => {
        if (c?.reqId === rec.reqId && !c.inFlight) {
          expired = true
          return null
        }
        return c ?? null
      })
      if (expired && !autoSendEntriesContain(liveSendCtxRef.current.entries, rec.text)) {
        restoreCanceledAutoSendDraft(rec.text)
      }
    }
    const rem = AUTO_SEND_ACTIVE_WINDOW_MS - (Date.now() - rec.createdAt)
    if (rem <= 0) {
      handleExpire()
      return
    }
    const tm = setTimeout(handleExpire, rem)
    return () => clearTimeout(tm)
  }, [active, pendingAutoSend, cur.key, onUpdatePendingAutoSend])
  useEffect(() => {
    if (!active) {
      clearTimeout(autoSendRetryTimerRef.current)
      return
    }
    if (!pendingAutoSend || pendingAutoSend.inFlight || !onUpdatePendingAutoSend) return
    if (autoSendClaimedReqRef.current === `${pendingAutoSend.reqId}:${pendingAutoSend.attempts}`) return
    const rec = pendingAutoSend
    const clearRec = (k: string) => onUpdatePendingAutoSend(k, rec.reqId, (c) => (c?.reqId === rec.reqId ? null : (c ?? null)))
    if (!isPendingAutoSendActive(rec)) {
      clearRec(cur.key)
      if (!autoSendEntriesContain(convo.entries, rec.text)) {
        restoreCanceledAutoSendDraft(rec.text)
      }
      return
    }
    if (rec.nextAttemptAt && Date.now() < rec.nextAttemptAt) {
      const waitMs = Math.max(0, rec.nextAttemptAt - Date.now())
      clearTimeout(autoSendRetryTimerRef.current)
      autoSendRetryTimerRef.current = setTimeout(() => {
        if (alive.current) setAutoSendRetryTick((n) => n + 1)
      }, waitMs)
      return
    }
    const curBind = convo.bind
    const realSid = curBind?.session && curBind.session !== NO_SESSION ? curBind.session : undefined
    if (curBind && curBind.pid > 0) {
      if (rec.pinnedPid !== undefined && !matchesPinnedAutoSendBind(rec, curBind)) {
        onUpdatePendingAutoSend(cur.key, rec.reqId, (c) => (c?.reqId === rec.reqId ? null : (c ?? null)))
        restoreCanceledAutoSendDraft(rec.text)
        return
      }
      if ((rec.pinnedPid === undefined || (realSid && !rec.pinnedSession)) && (!bound || blocked || waits || activeBlocker || panelOpen || sending)) {
        onUpdatePendingAutoSend(cur.key, rec.reqId, (c) =>
          c?.reqId === rec.reqId && (c.pinnedPid === undefined || (realSid && !c.pinnedSession))
            ? {
                ...c,
                pinnedPid: c.pinnedPid ?? curBind.pid,
                pinnedStart: c.pinnedStart ?? curBind.start,
                pinnedAgent: c.pinnedAgent ?? curBind.agent,
                ...(realSid && !c.pinnedSession ? { pinnedSession: realSid } : {}),
              }
            : (c ?? null),
        )
        return
      }
    }
    if (!bound || !curBind || blocked || waits || activeBlocker || panelOpen || sending) return
    if (convo.entries.length > 0) {
      clearRec(cur.key)
      if (autoSendEntriesContain(convo.entries, rec.text)) {
        clearAutoSendDraftIfMatched(rec.text)
      } else {
        restoreCanceledAutoSendDraft(rec.text)
      }
      return
    }
    const claimedRec: PendingAutoSendRecord = {
      ...rec,
      attempts: rec.attempts + 1,
      inFlight: true,
      pinnedPid: rec.pinnedPid ?? curBind.pid,
      pinnedStart: rec.pinnedStart ?? curBind.start,
      pinnedAgent: rec.pinnedAgent ?? curBind.agent,
      pinnedSession: rec.pinnedSession ?? realSid,
    }
    autoSendClaimedReqRef.current = `${rec.reqId}:${rec.attempts}`
    onUpdatePendingAutoSend(cur.key, rec.reqId, (c) => (c?.reqId === rec.reqId ? claimedRec : (c ?? null)))
    clearAutoSendDraftIfMatched(rec.text)
    const accountAtDispatch = authGen()
    const targetKey = cur.key
    void sendMessageRef.current(rec.text, {
      fromComposer: false,
      putBackOnFail: true,
      queueIfBusy: false,
      silentTransientStartup: true,
      requireInitialSession: !!claimedRec.requireInitialSession && curBind.session !== NO_SESSION,
    }).then((outcome) => {
      if (authGen() !== accountAtDispatch || outcome.ok) {
        clearRec(targetKey)
        return
      }
      if (
        alive.current &&
        shouldRetryAutoSend({
          rec: claimedRec,
          errorCode: outcome.errorCode,
          uncertain: outcome.uncertain,
        })
      ) {
        const nextRec: PendingAutoSendRecord = {
          ...claimedRec,
          inFlight: false,
          nextAttemptAt: Date.now() + AUTO_SEND_RETRY_DELAY_MS,
          ...(outcome.reboundSession && !claimedRec.pinnedSession ? { pinnedSession: outcome.reboundSession } : {}),
          ...(claimedRec.requireInitialSession || outcome.initialRebound || outcome.errorCode === 'initial_session_rebind'
            ? { requireInitialSession: true }
            : {}),
        }
        onUpdatePendingAutoSend(targetKey, rec.reqId, (c) => (c?.reqId === rec.reqId ? nextRec : (c ?? null)))
        persistAutoSendRetryDraft(rec.text)
        return
      }
      clearRec(targetKey)
      if (!outcome.uncertain) {
        restoreCanceledAutoSendDraft(rec.text)
        if (alive.current && isTransientAutoSendStartupError(outcome.errorCode) && outcome.error) {
          reportSendError(bindKeyNow.current, outcome.error)
        }
      }
    })
  }, [
    active,
    pendingAutoSend,
    bound,
    convo.bind,
    blocked,
    waits,
    activeBlocker,
    panelOpen,
    sending,
    convo.entries,
    autoSendRetryTick,
    cur.key,
    baseKey,
    onUpdatePendingAutoSend,
  ])
  const sendFromComposer = useCallback((rawText: string, queue?: true) => {
    void sendMessageRef.current(rawText, { queue, fromComposer: true })
  }, [])
  const liveHandle: LiveAgentHandle = {
    sendDirect: (rawText, opts) => sendMessage(rawText, { queue: opts?.queue, queueIfBusy: opts?.queueIfBusy, expectedIdentity: opts?.expectedIdentity, fromComposer: false }),
    getLiveState: () => ({
      blockerReason: activeBlocker?.reason ?? (agent?.dialog ? 'dialog_open' : null),
      hasHeldPerm: structuredPerms.length > 0,
      asking: Boolean(waits || agent?.status === 'blocked'),
      agentStatus: convo.agentStatus,
      waitingFor: convo.waitingFor,
      convoAvailable: convo.status === 'ready' ? true : convo.status === 'none' ? false : undefined,
      convoReason: convo.reason,
      hasBind: !!convo.bind,
      bind: convo.bind,
      sending,
    }),
    refresh: () => convo.refresh(),
  }
  const liveHandleRef = useRef<LiveAgentHandle>(liveHandle)
  liveHandleRef.current = liveHandle
  useEffect(() => {
    if (!liveAgentsRef) return
    const key = cur.key
    const proxy: LiveAgentHandle = {
      sendDirect: (rawText, opts) => liveHandleRef.current.sendDirect(rawText, opts),
      getLiveState: () => liveHandleRef.current.getLiveState(),
      refresh: () => liveHandleRef.current.refresh?.(),
    }
    liveAgentsRef.current.set(key, proxy)
    return () => {
      if (liveAgentsRef.current.get(key) === proxy) liveAgentsRef.current.delete(key)
    }
  }, [liveAgentsRef, cur.key])
  const enterKey = isMac ? 'Return' : 'Enter'
  const modEnter = isMac ? '⌘Return' : 'Ctrl+Enter'
  const sendKey = composerEnter === 'send' ? enterKey : modEnter
  const sendNowKey = sendNowShortcutLabel(isMac, composerEnter)
  const isCurAcp = isAcpSessionLike(cur.s, convo.bind)
  const curAgyConvert = resolveAgyConvertFor
    ? resolveAgyConvertFor(cur, {
        boundAgent: convo.bind?.agent,
        boundSession: convo.bind?.session,
        bindTransport: convo.bind?.transport,
      })
    : { visible: false, enabled: false }
  const terminalOf = (e: Entry) => () => {
    if (e.s.persistence === 'acp' || (e.key === cur.key && isCurAcp)) {
      void onConvertAgyMode?.(e, { targetMode: 'terminal', openTerminalAfter: true })
      return
    }
    const targetPane = resolveOpenTerminalPane(e.pane, e.key === cur.key ? convo.bind?.pane : undefined)
    const returnTo = chatAddress(e, exitedAgentsOn)
    if (isObservedSession(e.s)) {
      void api<SessionInfo>('POST', `/api/sessions/${encodeURIComponent(e.s.id)}/attach`, estimateSize())
        .then((attached) => {
          readSessionsNow()
          navigate(
            buildTerminalUrlFromChat(attached.id, {
              pane: targetPane,
              isHerdr: attached.persistence === 'herdr',
              isTmux: attached.persistence === 'tmux',
              returnTo,
            }),
          )
        })
        .catch((err) => {
          toast(t('observer.attachFailed', { why: errorText(err) }), true)
        })
      return
    }
    navigate(
      buildTerminalUrlFromChat(e.s.id, {
        pane: targetPane,
        isHerdr: e.s.persistence === 'herdr',
        isTmux: e.s.persistence === 'tmux',
        returnTo,
      }),
    )
  }
  const openTerminal = terminalOf(cur)
  const curRevivePlan = useMemo(
    () =>
      resolveExitedRevivePlan({
        exited: isExitedRow || !!cur.row?.a.exited,
        standaloneExited: isStandaloneExited,
        rawAgent: cur.row?.a.agent ?? agent?.program,
        boundAgent: convo.bind?.agent,
        rowSession: cur.row?.a.session,
        boundSession: convo.bind?.session,
        cwd: cur.row?.a.cwd,
        wsLabel: cur.row?.ws,
        paneLabel: cur.row?.a.label,
        tabLabel: cur.row?.a.tab_label,
        noSessionSentinel: NO_SESSION,
      }),
    [
      isExitedRow,
      cur.row?.a.exited,
      isStandaloneExited,
      cur.row?.a.agent,
      agent?.program,
      convo.bind?.agent,
      cur.row?.a.session,
      convo.bind?.session,
      cur.row?.a.cwd,
      cur.row?.ws,
      cur.row?.a.label,
      cur.row?.a.tab_label,
    ],
  )
  const curReviving = !!revivingKeys?.has(cur.key)
  const handleReviveCur = useCallback(() => {
    if (!onReviveEntry) return
    void onReviveEntry(cur, { boundAgent: convo.bind?.agent, boundSession: convo.bind?.session })
  }, [onReviveEntry, cur, convo.bind?.agent, convo.bind?.session])

  // Closing one: its herdr pane, asked first (what runs there ends; its
  // conversation stays on the host, to be taken up again in a terminal).
  // Not a tmux one's: its entry is the whole tmux session, other windows too.
  // This one, from the bar's menu; any, from its row's.
  const [closing, setClosing] = useState<Entry | null>(null)
  const [linking, setLinking] = useState<Entry | null>(null)
  const [stoppingFleet, setStoppingFleet] = useState<Entry[] | null>(null)
  const closable = (e: Entry) => e.s.persistence === 'herdr' && !!e.row && !e.row.lost && !e.row.a.exited && !e.s.standalone_exited
  const canClose = closable(cur)
  // Claude Code's own commands on its session: only while it is idle.
  // (Of the process it was opened on: another one there meanwhile, it goes.)
  const [op, setOp] = useState<{ op: SessionOp; bind: NonNullable<typeof convo.bind>; key: string } | null>(null)
  useEffect(() => {
    if (op && op.key !== bindKey) setOp(null)
  }, [op, bindKey])
  // (A Codex's: compact and start anew, as Claude Code's.)
  const opsOf = codex || agy ? (['compact', 'rename', 'clear'] as const) : notClaude ? ([] as const) : (['compact', 'rename', 'clear'] as const)
  const canOps = canModel || canEffort || (bound && opsOf.length > 0 && convo.status === 'ready' && (agent?.status === 'idle' || agent?.status === 'done') && !agent?.other)
  const runOp = (b: NonNullable<typeof convo.bind>, text: string) => {
    onInteract?.()
    return api('POST', `/api/sessions/${sid}/conversation/command`, { pane: b.pane, pid: b.pid, start: b.start, session: b.session, text }, { timeoutMs: PRESS_MS }).then(
      () => {
        toast(t('ops.sent'))
        const m = /^\/rename\s+(.+)$/s.exec(text.trim())
        if (m && b.agent !== 'codex') {
          const nextName = m[1].trim()
          setTitleNow({ of: `${b.pane} ${b.session}`, title: nextName, until: Date.now() + OPTIMISTIC_RENAME_TTL_MS })
          noteOptimisticConvoTitle(sid, cur.pane, nextName, b.session)
        }
        convo.refresh()
      },
      (e) => {
        // (Another agent in the pane: read at once, as for a send — the dialog says why.)
        if (e instanceof ApiError && e.code === 'agent_changed') convo.refresh()
        // (Refused for a confirmed terminal blocker: open DraftCard or inline terminal.)
        if (e instanceof ApiError) applyLive(e.code, b.agent, e.extra)
        throw e
      },
    )
  }
  // A copy of its conversation, in a workspace of its own (a herdr one's:
  // where a new agent can be started; Claude Code's or Codex's, its session
  // known). Of the one shown, its session as bound; of another, as herdr
  // tells it. While it is at rest (as the list says it): not a turn in
  // the middle (a check when asked, not a hold on it).
  const [forking, setForking] = useState<{ s: SessionInfo; kind: 'claude' | 'codex'; source: string; at?: string; rewind?: CodexRewind; dir: string; name: string; key: string } | null>(null)
  const [rewinding, setRewinding] = useState<(RewindTarget & { account: number }) | null>(null)
  // (All of it: asked again as it is sent, of the list now — another
  // window may have set it to work meanwhile — review585-11.)
  const entriesNow = useRef(entries)
  entriesNow.current = entries
  // (A tmux session's agent: its state as its conversation says it, for the one shown.)
  const agentNow = useRef(agent)
  agentNow.current = agent
  const stillAtRest = (key: string) => () => {
    const e = entriesNow.current.find((x) => x.key === key)
    if (e && !e.row && e.s.persistence === 'tmux') {
      const st = key === cur.key ? agentNow.current?.status : undefined
      if (!st) return t('fork.gone')
      return st !== 'idle' && st !== 'done' ? t('fork.onlyIdle') : ''
    }
    const r = e?.row
    // (Not in the list any more, or its state not known: not sent on a guess — review588-7.)
    if (!r || r.lost) return t('fork.gone')
    return r.status !== 'idle' && r.status !== 'done' ? t('fork.onlyIdle') : ''
  }
  // (A Codex's copy up to before the person's message at: how many of the
  // person's messages, from that one on, its transcript is gone back over —
  // as its "←" steps them, one a message sent at rest — and that one's words.)
  const codexRewindOf = (at: string) => {
    const all = convoEntriesNow.current
    const i = all.findIndex((x) => x.id === at && x.role === 'user' && !x.gone)
    if (i < 0) return undefined
    // (Not one taken back, which its transcript no longer has — review fork2-9.)
    const typed = (x: ConvoEntry) => x.role === 'user' && !x.mid && !x.gone
    const users = all.filter(typed)
    const back = all.slice(i).filter(typed).length
    const words = (x: ConvoEntry) => x.parts.map((p) => (p.kind === 'text' ? p.text : '')).join('\n').trim()
    const text = words(all[i])
    // (Another of the person's messages beginning as it does — "continue" twice — is not told
    // from it by what comes back in the copy's input: its rewind not said to be sure.)
    const head = (x: string) => x.split('\n', 1)[0].replace(/\s+/g, '').slice(0, 40)
    // (Or one beginning with it, or it with that one — "continue", "continue please" — review fork4b-3.)
    const mine = head(text)
    // (One of pictures alone begins with nothing: not alike any.)
    const alike = users.filter((x) => x !== all[i] && head(words(x)) !== '' && (head(words(x)).startsWith(mine) || mine.startsWith(head(words(x))))).length > 0
    // (Taken to the page's input only whole: one with a picture, or too long for it, left in the copy's — review fork2-10.)
    const images = all[i].parts.filter((p) => p.kind === 'image').length
    const clear = images === 0 && text.length <= 4000
    return back > 0 && text ? { back, text: text.slice(0, 4000), alike, clear, images, at } : undefined
  }
  const convoEntriesNow = useRef(convo.entries)
  convoEntriesNow.current = convo.entries
  const forkOf = (e: Entry, at?: string) => {
    if (e.s.standalone_exited || e.row?.a.exited) return null
    const r = e.row
    const shown = e.key === cur.key && e.s.id === cur.s.id
    if (e.s.persistence === 'tmux') {
      if (!r) {
        // (A tmux session's: the one shown, by its conversation's own id; its
        // folder the log's, as the gateway finds it.)
        const b = shown ? convo.bind : null
        const kind = b?.agent === 'claude' || b?.agent === 'codex' ? b.agent : null
        if (!b || !kind || !b.session) return null
        const rewind = at && kind === 'codex' ? codexRewindOf(at) : undefined
        if (at && kind === 'codex' && !rewind) return null
        return { s: e.s, kind, source: b.session, at: rewind ? undefined : at, rewind, dir: '~', name: e.s.mux_session || 'tmux', key: e.key } as const
      }
      if (r.lost) return null
      const prog = (shown && convo.bind?.agent) || (isCodex(r.a.agent) ? 'codex' : /claude/i.test(r.a.agent) ? 'claude' : '')
      const source = (shown && convo.bind?.session) || r.a.session || ''
      if ((prog !== 'claude' && prog !== 'codex') || !source) return null
      const rewind = at && prog === 'codex' && shown ? codexRewindOf(at) : undefined
      if (at && prog === 'codex' && !rewind) return null
      return { s: e.s, kind: prog, source, at: rewind ? undefined : at, rewind, dir: r.a.cwd || '~', name: e.s.mux_session || 'tmux', key: e.key } as const
    }
    if (e.s.persistence !== 'herdr' || !r || r.lost) return null
    const prog = (shown && convo.bind?.agent) || (isCodex(r.a.agent) ? 'codex' : isOpenCode(r.a.agent) ? 'opencode' : isAgy(r.a.agent) ? 'agy' : /claude/i.test(r.a.agent) ? 'claude' : '')
    const source = (shown && convo.bind?.session) || r.a.session || ''
    if ((prog !== 'claude' && prog !== 'codex') || !source) return null
    // (A Codex's, up to a turn: its whole copy rewound in its own terminal — only the one shown, by its conversation.)
    const rewind = at && prog === 'codex' && shown ? codexRewindOf(at) : undefined
    if (at && prog === 'codex' && !rewind) return null
    const name = (r.ws && r.ws !== '~' ? r.ws : '') || dirName(r.a.cwd) || r.a.agent
    return { s: e.s, kind: prog, source, at: rewind ? undefined : at, rewind, dir: r.a.cwd, name, key: e.key } as const
  }
  const forkItem = (e: Entry): MenuItem | null => {
    const f = forkOf(e)
    if (!f) return null
    const st = e.row ? e.row.status : agent?.status
    const still = st === 'idle' || st === 'done'
    return { label: t('fork.item'), icon: <GitBranch size={16} />, separator: true, disabled: !still, hint: still ? undefined : t('fork.onlyIdle'), onSelect: () => setForking(f) }
  }
  // Of it up to a turn's end (Claude Code's, from the thread): any turn;
  // the last, as all of it, while it is at rest.
  const forkHere = (at: string | undefined) => {
    const f = forkOf(cur, at)
    // (A Codex's, before a message of pictures alone: no words of it to see come back — review fork4b-6.)
    if (!f) return void (at && convo.bind?.agent === 'codex' && toast(t('fork.atNoText'), true))
    const st = cur.row ? cur.row.status : agent?.status
    if (!at && st !== 'idle' && st !== 'done') return toast(t('fork.onlyIdle'), true)
    setForking(f)
  }
  // Its names in herdr: the workspace's, its tab's, its pane's own.
  const [renaming, setRenaming] = useState<RenameTarget | null>(null)
  const renameItem = (e: Entry): MenuItem | null => {
    const r = e.row
    if (e.s.persistence !== 'herdr' || !r || r.lost || r.a.exited || e.s.standalone_exited || !r.wsId) return null
    return {
      label: t('rename.item'),
      icon: <TextCursorInput size={16} />,
      onSelect: () => setRenaming({ sessionId: e.s.id, ws: { id: r.wsId, label: r.ws }, tab: r.a.tab ? { id: r.a.tab, label: r.a.tab_label ?? '' } : undefined, pane: { id: r.a.pane_id, label: r.a.label ?? '' } }),
    }
  }
  const copySessionItem = (e: Entry): MenuItem | null => {
    const shown = e.key === cur.key && e.s.id === cur.s.id
    const bound = shown && convo.bind && (!e.pane || convo.bind.pane === e.pane) ? convo.bind.session : ''
    const sess = bound && bound !== NO_SESSION ? bound : (e.row?.a.session || '')
    if (!sess || sess === NO_SESSION) return null
    return {
      label: t('convo.copySession'),
      icon: <Copy size={16} />,
      onSelect: async () => {
        const ok = await copyText(sess).catch(() => false)
        toast(ok ? t('convo.sessionCopied', { id: sess.slice(0, 8) }) : t('convo.sessionCopyFailed'), !ok)
      },
    }
  }
  // Pinning one, or letting it go.
  const pinItem = (key: string): MenuItem => {
    const pinnedNow = pins.includes(key)
    return {
      label: t(pinnedNow ? 'agents.unpin' : 'agents.pin'),
      icon: pinnedNow ? <PinOff size={16} /> : <Pin size={16} />,
      onSelect: () => {
        if (pinnedNow) return setPrefs({ pinnedAgents: pins.filter((k) => k !== key) })
        // Full only of those on the list: pins of agents no longer here (a
        // pane closed, a host away — alike from here) kept while there is
        // room, and let go, the oldest first, to make room for one pinned
        // now. 11-14: they were counted too, and 14 gone ones refused a pin.
        const here = new Set(entries.map((e) => e.key))
        const shown = pins.filter((k) => here.has(k))
        if (shown.length >= maxPinned) return toast(t('agents.pinFull', { n: maxPinned }), true)
        setPrefs({ pinnedAgents: makeRoom(pins, here, maxPinned - 1).concat(key) })
      },
    }
  }
  const prefsNow = usePrefs()
  const pinReorderItems = (key: string): (MenuItem | null)[] => {
    const here = new Set(entries.map((e) => e.key))
    const visible = pins.filter((k) => here.has(k))
    const pos = visible.indexOf(key)
    if (pos < 0 || visible.length < 2) return []
    const move = (dir: 'top' | 'up' | 'down') => () => {
      const next = reorderPinned(pins, key, here, dir)
      if (!next) return
      const autoFixed = !prefsNow.pinFixedOrder
      setPrefs({ pinnedAgents: next, pinFixedOrder: true })
      if (autoFixed) toast(t('agents.pinFixedAuto'))
    }
    return [
      {
        label: t('agents.pinOrder'),
        icon: <ArrowUpDown size={16} />,
        actions: [
          { label: t('agents.pinTop'), icon: <ArrowUpToLine size={15} />, disabled: pos === 0, onSelect: move('top') },
          { label: t('agents.pinUp'), icon: <ArrowUp size={15} />, disabled: pos === 0, onSelect: move('up') },
          { label: t('agents.pinDown'), icon: <ArrowDown size={15} />, disabled: pos === visible.length - 1, onSelect: move('down') },
        ],
      },
    ]
  }
  const nestedChildKeys = useMemo(() => {
    const found = query.trim() ? rows.filter((r) => rowMatchesQuery(r, query, matchQuery)) : rows
    return visibleNestedChildKeys(found, {
      group: prefsNow.sidebarGroup,
      sort: prefsNow.sidebarSort,
      pinFixed: prefsNow.pinFixedOrder,
      nestChildren: prefsNow.sidebarNestChildren,
    })
  }, [rows, query, prefsNow.sidebarGroup, prefsNow.sidebarSort, prefsNow.pinFixedOrder, prefsNow.sidebarNestChildren])
  const unlinkItem = (e: Entry): MenuItem | null => {
    const r = e.row
    if (e.s.persistence !== 'herdr' || !r || r.lost || r.a.exited || e.s.standalone_exited || !r.a.parent_pane || !nestedChildKeys.has(e.key)) return null
    return {
      label: t('convo.lineage.unlink'),
      icon: <Unlink size={16} />,
      onSelect: () => {
        void api('POST', `/api/sessions/${encodeURIComponent(e.s.id)}/herdr/lineage`, {
          action: 'unlink',
          child_pane: r.a.pane_id,
          child_term_id: r.a.terminal_id ?? '',
          child_session: r.a.session ?? '',
        }).then(
          () => {
            toast(t('convo.lineage.unlinked'))
            readSessionsNow()
          },
          (err) => toast(errorText(err), true),
        )
      },
    }
  }
  // Linking it under another by hand (one Corral did not see started by another: doc item 47). Those it may go
  // under: the live agents of the same herdr session, but itself and those under it (a cycle; the gateway refuses
  // one too), those of its workspace first.
  const linkPaneOf = (e: Entry): LinkPane | null => {
    const r = e.row
    if (!r) return null
    return {
      key: e.key,
      title: rows.find((x) => x.key === e.key)?.title || r.a.agent,
      where: whereOf(e, 1),
      pane: r.a.pane_id,
      term: r.a.terminal_id ?? '',
      session: r.a.session ?? '',
    }
  }
  const linkParentsOf = (e: Entry): LinkPane[] => {
    const r = e.row
    if (!r) return []
    // (Of the same herdr: one host's, one herdr session's — the list's own grouping, agentKey; one agent may be
    // listed under another of the gateway's connections to it than this one. A host record edited to another
    // machine while a connection to the old one is open is two servers alike here, as in the list itself; one
    // picked from the other is refused as gone — the gateway looks for it on this connection's server.)
    const herdrOf = (s: SessionInfo) => `${s.host_id}|${!s.mux_session || s.mux_session === 'default' ? '' : s.mux_session}`
    const same = entries.filter((x) => herdrOf(x.s) === herdrOf(e.s) && x.row && !x.row.lost && !x.row.a.exited && !x.s.standalone_exited)
    const byPane = new Map(same.map((x) => [x.row!.a.pane_id, x]))
    const under = (x: Entry) => {
      const seen = new Set<string>()
      for (let p = x.row?.a.parent_pane; p && !seen.has(p); p = byPane.get(p)?.row?.a.parent_pane) {
        if (p === r.a.pane_id) return true
        seen.add(p)
      }
      return false
    }
    return same
      .filter((x) => x.key !== e.key && !under(x))
      .sort((a, b) => Number(b.row!.ws === r.ws) - Number(a.row!.ws === r.ws))
      .map(linkPaneOf)
      .filter((x): x is LinkPane => !!x)
  }
  const linkItem = (e: Entry): MenuItem | null => {
    const r = e.row
    if (e.s.persistence !== 'herdr' || !r || r.lost || r.a.exited || e.s.standalone_exited || r.a.parent_pane || linkParentsOf(e).length === 0) return null
    return { label: t('convo.lineage.link'), icon: <Link2 size={16} />, onSelect: () => setLinking(e) }
  }
  const subagentParentOf = (e: Entry): NewSubagentParent | null => {
    const r = e.row
    if (e.s.persistence !== 'herdr' || !r || r.lost || r.a.exited || e.s.standalone_exited) return null
    const match = rows.find((x) => x.key === e.key)
    return {
      sessionId: e.s.id,
      pane: r.a.pane_id,
      title: match?.title || (r.ws && r.ws !== '~' ? r.ws : '') || dirName(r.a.cwd) || r.a.agent,
      dir: r.a.cwd || '~/',
      ws: r.ws,
    }
  }
  const newSubagentItem = (e: Entry): MenuItem | null => {
    if (!onNewSubagent) return null
    const p = subagentParentOf(e)
    if (!p) return null
    return { label: t('newAgent.subagentItem'), icon: <GitFork size={16} />, onSelect: () => onNewSubagent(p) }
  }
  const splitRowItem = (e: Entry): MenuItem | null => {
    if (!onSplitOpen || e.key === cur.key) return null
    if (splitKey === e.key && onSplitClose) {
      return { label: t('convo.split.close'), icon: <Columns2 size={16} />, onSelect: onSplitClose }
    }
    return { label: t('convo.split.open'), icon: <Columns2 size={16} />, onSelect: () => onSplitOpen(e) }
  }
  const markUnreadItem = (e: Entry): MenuItem | null => {
    const r = e.row
    const isStandaloneExited = !!e.s.standalone_exited
    if ((e.s.persistence !== 'herdr' && e.s.persistence !== 'tmux') || !r || r.lost || r.status !== 'idle' || (!e.pane && !(isStandaloneExited && r.a.instance_id))) return null
    return {
      label: t('agents.markUnread'),
      icon: <CircleDot size={16} />,
      onSelect: () => {
        if (e.key === cur.key) manuallyUnreadKeys.add(e.key)
        const req = isStandaloneExited
          ? api<{ unread?: boolean }>('POST', '/api/exited-agents/unread', {
              instance_id: r.a.instance_id || '',
              host_id: e.s.host_id,
              round: r.a.round ?? 0,
              session: r.a.session || '',
            })
          : api<{ unread?: boolean }>(
              'POST',
              `/api/sessions/${encodeURIComponent(e.s.id)}/herdr/panes/${encodeURIComponent(e.pane!)}/unread`,
              exitedAgentsOn ? { session: r.a.session || '', instance_id: r.a.instance_id || '', round: r.a.round ?? 0 } : { session: r.a.session || '' },
            )
        void req.then(
          (res) => {
            if (!res?.unread) {
              manuallyUnreadKeys.delete(e.key)
              toast(t('agents.markUnreadRejected'), true)
              readSessionsNow()
              return
            }
            toast(t('agents.markedUnread'))
            readSessionsNow()
          },
          (err) => {
            manuallyUnreadKeys.delete(e.key)
            toast(errorText(err), true)
          },
        )
      },
    }
  }
  const reviveItem = (e: Entry): MenuItem | null => {
    if (!onReviveEntry) return null
    const r = e.row
    if (!r?.a.exited && !e.s.standalone_exited) return null
    const shown = e.key === cur.key && e.s.id === cur.s.id
    const plan = resolveExitedRevivePlan({
      exited: !!r?.a.exited,
      standaloneExited: !!e.s.standalone_exited,
      rawAgent: r?.a.agent ?? (shown ? agent?.program : undefined),
      boundAgent: shown ? convo.bind?.agent : undefined,
      rowSession: r?.a.session,
      boundSession: shown ? convo.bind?.session : undefined,
      cwd: r?.a.cwd,
      wsLabel: r?.ws,
      paneLabel: r?.a.label,
      tabLabel: r?.a.tab_label,
      noSessionSentinel: NO_SESSION,
    })
    if (!plan) return null
    const isReviving = !!revivingKeys?.has(e.key)
    return {
      label: t(isReviving ? 'agents.reviving' : 'agents.revive'),
      icon: <RotateCcw size={16} />,
      disabled: isReviving,
      onSelect: () => void onReviveEntry(e, shown ? { boundAgent: convo.bind?.agent, boundSession: convo.bind?.session } : undefined),
    }
  }
  const restartItem = (e: Entry, opts?: { separator?: boolean }): MenuItem | null => {
    if (!onRequestRestartEntry) return null
    const r = e.row
    const shown = e.key === cur.key && e.s.id === cur.s.id
    const kept = r?.a.exited || e.s.standalone_exited ? undefined : keptConvoState(e.s.id, e.pane)
    const boundAgent = (shown ? convo.bind?.agent : undefined) ?? kept?.bind?.agent
    const boundSession = (shown ? convo.bind?.session : undefined) ?? kept?.bind?.session
    const plan = resolveLiveRestartPlan({
      persistence: e.s.persistence,
      pane: e.pane ?? r?.a.pane_id,
      lost: r?.lost,
      reconnecting: r?.reconnecting || e.s.state === 'reconnecting',
      exited: r?.a.exited,
      standaloneExited: !!e.s.standalone_exited,
      rawAgent: r?.a.agent ?? (shown ? agent?.program : undefined),
      boundAgent,
      rowSession: r?.a.session,
      boundSession,
      noSessionSentinel: NO_SESSION,
    })
    if (!plan.visible) return null
    const isRestarting = !!restartingKeys?.has(e.key)
    if (!plan.enabled) {
      return {
        label: t('agent.restartItem'),
        icon: <RotateCw size={16} />,
        disabled: true,
        hint: t(plan.disabledReasonKey),
        separator: opts?.separator,
      }
    }
    return {
      label: t(isRestarting ? 'agent.restarting' : 'agent.restartItem'),
      icon: <RotateCw size={16} />,
      disabled: isRestarting,
      separator: opts?.separator,
      onSelect: () => onRequestRestartEntry(e, { boundAgent, boundSession }),
    }
  }
  const dismissExitedItem = (e: Entry): MenuItem | null => {
    if (!onDismissExited) return null
    const r = e.row
    if (!(r?.a.exited || e.s.standalone_exited) || !r?.a.instance_id) return null
    return {
      label: t('agents.dismissExited'),
      icon: <Trash2 size={16} />,
      separator: true,
      onSelect: () => void onDismissExited(e),
    }
  }
  // (Claude Code's own commands on it are not there: they are of the one
  // shown, its process known.)
  rowMenu.current = (e) => {
    if (e.provisional) {
      return [
        onOpenTab && e.key !== cur.key && previewTabKey !== e.key
          ? { label: t('agentTabs.newTab'), icon: <Plus size={16} />, onSelect: () => onOpenTab(e) }
          : null,
        onOpenTab
          ? { label: t('tabs.menu.window'), icon: <ExternalLink size={16} />, onSelect: () => openInNewAgentWindow(chatAddress(e, exitedAgentsOn)) }
          : null,
        !e.s.standalone_exited
          ? e.s.persistence === 'acp'
            ? (() => {
                const provConv = resolveAgyConvertFor
                  ? resolveAgyConvertFor(e, e.key === cur.key ? { boundAgent: convo.bind?.agent, boundSession: convo.bind?.session, bindTransport: convo.bind?.transport } : undefined)
                  : { visible: false, enabled: false }
                if (!provConv.visible || !provConv.targetMode) return null
                return {
                  label: t('convo.acp.convertToTerminal'),
                  icon: <ArrowLeftRight size={16} />,
                  disabled: !provConv.enabled || !!convertingKeys?.has(e.key),
                  title: provConv.reasonKey ? t(provConv.reasonKey as I18nKey) : undefined,
                  hint: !provConv.enabled && provConv.reasonKey ? t(provConv.reasonKey as I18nKey) : undefined,
                  onSelect: () => void onConvertAgyMode?.(e, { targetMode: 'terminal' }),
                }
              })()
            : {
                label: t('convo.showTerminal'),
                icon: <SquareTerminal size={16} />,
                onSelect: terminalOf(e),
              }
          : null,
        splitRowItem(e),
      ]
    }
    const rowConv = resolveAgyConvertFor
      ? resolveAgyConvertFor(e, e.key === cur.key ? { boundAgent: convo.bind?.agent, boundSession: convo.bind?.session, bindTransport: convo.bind?.transport } : undefined)
      : { visible: false, enabled: false }
    return joinMenuGroups([
      [
        onOpenTab && e.key !== cur.key && previewTabKey !== e.key
          ? { label: t('agentTabs.newTab'), icon: <Plus size={16} />, onSelect: () => onOpenTab(e) }
          : null,
        onOpenTab
          ? { label: t('tabs.menu.window'), icon: <ExternalLink size={16} />, onSelect: () => openInNewAgentWindow(chatAddress(e, exitedAgentsOn)) }
          : null,
        reviveItem(e),
        pinItem(e.key),
        ...pinReorderItems(e.key),
        markUnreadItem(e),
      ],
      [
        splitRowItem(e),
        !e.s.standalone_exited && e.s.persistence !== 'acp'
          ? {
              label: t('convo.showTerminal'),
              icon: <SquareTerminal size={16} />,
              onSelect: terminalOf(e),
            }
          : null,
        rowConv.visible && rowConv.targetMode
          ? (() => {
              const setupAct =
                !rowConv.enabled && rowConv.targetMode === 'acp'
                  ? agyCorraldSetupActionForReason(rowConv.rawReason)
                  : null
              return {
                label: t(rowConv.targetMode === 'terminal' ? 'convo.acp.convertToTerminal' : 'convo.acp.convertToAcp'),
                icon: <ArrowLeftRight size={16} />,
                disabled: (!rowConv.enabled && !setupAct) || !!convertingKeys?.has(e.key),
                title: rowConv.reasonKey ? t(rowConv.reasonKey as I18nKey) : undefined,
                hint: setupAct
                  ? t(agyCorraldSetupCtaI18nKey(setupAct) as I18nKey)
                  : !rowConv.enabled && rowConv.reasonKey
                    ? t(rowConv.reasonKey as I18nKey)
                    : undefined,
                onSelect: () => {
                  if (setupAct && rowConv.rawReason) {
                    onSetupCorraldForAcp?.(e.s.host_id, e.s.host_name, rowConv.rawReason)
                    return
                  }
                  void onConvertAgyMode?.(e, { targetMode: rowConv.targetMode! })
                },
              }
            })()
          : null,
        ((f) => f && { ...f, separator: false })(forkItem(e)),
        newSubagentItem(e),
        renameItem(e),
        copySessionItem(e),
        linkItem(e),
        unlinkItem(e),
      ],
      [
        restartItem(e),
        closable(e) ? { label: t('agents.close'), icon: <Power size={16} />, danger: true, onSelect: () => setClosing(e) } : null,
        dismissExitedItem(e),
      ],
    ])
  }
  const rowMenuBridge = useCallback((e: Entry) => rowMenu.current(e), [])
  useLayoutEffect(() => {
    if (!sidebarRowMenuRef || !active) return
    sidebarRowMenuRef.current = rowMenuBridge
    return () => {
      if (sidebarRowMenuRef.current === rowMenuBridge) sidebarRowMenuRef.current = null
    }
  }, [sidebarRowMenuRef, active, rowMenuBridge])
  const { config: translateCfg } = useTranslateConfig()
  // (Thinking translation off, or on as a literal translation or as the original with a plain summary: one row of
  // the menu, the three as a segmented control — it was two items. Doc item 38, 11-24.)
  const setTranslate = (want: 'off' | 'translate' | 'summarize') => {
    void saveTranslateConfig(want === 'off' ? { enabled: false } : { enabled: true, mode: want }).then(
      (saved) => {
        if (!saved.enabled) toast(t('convo.translate.disabled'))
        else if (saved.active_source === 'user' && !saved.has_key && !/^https?:\/\/(localhost|127\.0\.0\.1|\[::1\])(?::\d+)?\b/i.test(saved.base_url)) toast(t('convo.translate.needKey'))
        else toast(t(saved.mode === 'summarize' ? 'convo.translate.modeSummarizeOn' : 'convo.translate.modeTranslateOn'))
      },
      (e) => toast(errorText(e), true),
    )
  }
  const splitEffectiveDir = (): 'row' | 'col' => (splitDir === 'col' ? 'col' : 'row')
  const curLineageRow = rows.find((r) => r.key === cur.key)
  const parentLineageRow = curLineageRow?.parentKey ? rows.find((r) => r.key === curLineageRow.parentKey) : undefined
  const parentLineageEntry = parentLineageRow ? entries.find((e) => e.key === parentLineageRow.key) : undefined
  const childLineageRows = curLineageRow ? rows.filter((r) => r.parentKey === curLineageRow.key) : []
  const workingChildEntries = childLineageRows
    .filter((c) => (c.liveStatus ?? c.status) === 'working')
    .map((c) => entries.find((e) => e.key === c.key))
    .filter((e): e is Entry => !!e && e.s.persistence === 'herdr' && !!e.row && !e.row.lost)
  const otherSplitEntry = splitKey ? entries.find((e) => e.key === splitKey) : undefined
  const canCliZoom = cur.s.persistence === 'herdr' && !!cur.row && !cur.row.lost
  const canCliSwap =
    canCliZoom &&
    otherSplitEntry?.s.persistence === 'herdr' &&
    !!otherSplitEntry.row &&
    !otherSplitEntry.row.lost &&
    otherSplitEntry.s.id === cur.s.id &&
    !!cur.row!.a.tab &&
    otherSplitEntry.row.a.tab === cur.row!.a.tab &&
    otherSplitEntry.row.a.pane_id !== cur.row!.a.pane_id
  const more = (): (MenuItem | null)[] => [
    ...(isInSplit
      ? [
          onSplitDirToggle
            ? {
                label: t(splitEffectiveDir() === 'col' ? 'convo.split.toRow' : 'convo.split.toCol'),
                icon: splitEffectiveDir() === 'col' ? <Columns2 size={16} /> : <Rows2 size={16} />,
                onSelect: onSplitDirToggle,
              }
            : null,
          onSplitSwap
            ? {
                label: t('convo.split.swap'),
                icon: splitEffectiveDir() === 'col' ? <ArrowUpDown size={16} /> : <ArrowLeftRight size={16} />,
                onSelect: onSplitSwap,
              }
            : null,
          onSplitExpand ? { label: t('agentTabs.mergeGroups'), icon: <Maximize2 size={16} />, onSelect: onSplitExpand } : null,
        ]
      : []),
    reviveItem(cur),
    !isStandaloneExited && !isCurAcp
      ? {
          label: t('convo.openStandaloneTerminal'),
          icon: <SquareTerminal size={16} />,
          group: t('menu.group.agent'),
          separator: !!isInSplit && (!!onSplitSwap || !!onSplitExpand),
          onSelect: openTerminal,
        }
      : null,
    curAgyConvert.visible && curAgyConvert.targetMode
      ? (() => {
          const setupAct =
            !curAgyConvert.enabled && curAgyConvert.targetMode === 'acp'
              ? agyCorraldSetupActionForReason(curAgyConvert.rawReason)
              : null
          return {
            label: t(curAgyConvert.targetMode === 'terminal' ? 'convo.acp.convertToTerminal' : 'convo.acp.convertToAcp'),
            icon: <ArrowLeftRight size={16} />,
            group: isCurAcp ? t('menu.group.agent') : undefined,
            separator: isCurAcp ? !!isInSplit && (!!onSplitSwap || !!onSplitExpand) : undefined,
            disabled: (!curAgyConvert.enabled && !setupAct) || !!convertingKeys?.has(cur.key),
            title: curAgyConvert.reasonKey ? t(curAgyConvert.reasonKey as I18nKey) : undefined,
            hint: setupAct
              ? t(agyCorraldSetupCtaI18nKey(setupAct) as I18nKey)
              : !curAgyConvert.enabled && curAgyConvert.reasonKey
                ? t(curAgyConvert.reasonKey as I18nKey)
                : undefined,
            onSelect: () => {
              if (setupAct && curAgyConvert.rawReason) {
                onSetupCorraldForAcp?.(cur.s.host_id, cur.s.host_name, curAgyConvert.rawReason)
                return
              }
              void onConvertAgyMode?.(cur, { targetMode: curAgyConvert.targetMode! })
            },
          }
        })()
      : null,
    onOpenTab
      ? { label: t('tabs.menu.window'), icon: <ExternalLink size={16} />, onSelect: () => openInNewAgentWindow(chatAddress(cur, exitedAgentsOn)) }
      : null,
    onMoveToNewWindow
      ? { label: t('agentTabs.moveToNewWindow'), icon: <ArrowLeftRight size={16} />, onSelect: onMoveToNewWindow }
      : null,
    stopPlacement.inHeaderMenu
      ? {
          label: t('convo.stop'),
          icon: <CircleStop size={16} />,
          disabled: interruptDisabled,
          title: stopNote,
          hint: stopNote,
          keys: !isTouch && stopPlacement.escStops ? ['Esc'] : undefined,
          onSelect: () => press('stop'),
        }
      : null,
    // (Toggle zoom in the CLI: in the session card's, not here as well — doc item 38.)
    canCliSwap
      ? {
          label: t('convo.cliSwap'),
          icon: <ArrowLeftRight size={16} />,
          onSelect: () => {
            void api('POST', `/api/sessions/${encodeURIComponent(cur.s.id)}/herdr`, {
              action: 'swap_panes',
              target: cur.row!.a.pane_id,
              other: otherSplitEntry!.row!.a.pane_id,
            }).then(
              () => {
                onSplitSwap?.()
                toast(t('convo.cliSwapped'))
              },
              (e) => toast(errorText(e), true),
            )
          },
        }
      : null,
    pinItem(cur.key),
    // (Within its group here: no rule of its own, as it has in a row's menu.)
    ((f) => f && { ...f, separator: false })(forkItem(cur)),
    newSubagentItem(cur),
    renameItem(cur),
    ((on, sum) => ({
      label: t('convo.translate.menu'),
      icon: <Languages size={16} />,
      actions: [
        { label: t('convo.translate.offLong'), text: t('convo.translate.offShort'), on: !on, onSelect: () => on && setTranslate('off') },
        { label: t('convo.translate.literalLong'), text: t('convo.translate.literalShort'), on: on && !sum, onSelect: () => (!on || sum) && setTranslate('translate') },
        { label: t('convo.translate.summaryLong'), text: t('convo.translate.summaryShort'), on: on && sum, onSelect: () => (!on || !sum) && setTranslate('summarize') },
      ],
    }))(!!translateCfg?.enabled, translateCfg?.mode === 'summarize'),
    ...opsOf.map((o, i): MenuItem | null =>
      bound
        ? {
            label: t(codex && o === 'clear' ? 'ops.clear.itemCodex' : `ops.${o}.item`),
            icon: OP_ICONS[o],
            separator: i === 0,
            group: i === 0 ? t('menu.group.convo') : undefined,
            disabled: !canOps,
            title: canOps ? undefined : t('ops.onlyIdle'),
            hint: !canOps
              ? i < opsOf.length - 1
                ? undefined
                : t(opsOf.length > 1 ? 'ops.onlyIdleGroup' : 'ops.onlyIdle')
              : undefined,
            onSelect: () => convo.bind && setOp({ op: o, bind: convo.bind, key: bindKey }),
          }
        : null,
    ),
    // (A Codex's commands that only show something in its terminal: run, then its terminal shown here.)
    // (Codex's commands that only show something in its terminal: one row, each its command — they were four.)
    codex && bound
      ? {
          label: t('ops.codexLooks'),
          icon: <SquareTerminal size={16} />,
          separator: true,
          actions: CODEX_LOOKS.map(([cmd, key]) => ({
            label: t(key) + (canOps ? '' : ' · ' + t('ops.onlyIdle')),
            text: cmd,
            disabled: !canOps,
            onSelect: () => {
              const b = convo.bind
              if (!b) return
              runOp(b, cmd).then(
                () => setLiveOf(bindKey),
                (e) => toastRefusal(e),
              )
            },
          })),
        }
      : null,
    workingChildEntries.length >= 2
      ? {
          label: t('convo.fleet.stopAll', { n: workingChildEntries.length }),
          icon: <CircleStop size={16} />,
          danger: true,
          separator: true,
          onSelect: () => setStoppingFleet(workingChildEntries),
        }
      : null,
    (() => {
      const rItem = restartItem(cur, { separator: workingChildEntries.length < 2 })
      return rItem
    })(),
    canClose
      ? {
          label: t('agents.close'),
          icon: <Power size={16} />,
          danger: true,
          separator: workingChildEntries.length < 2 && !restartItem(cur),
          onSelect: () => setClosing(cur),
        }
      : null,
    dismissExitedItem(cur),
  ]
  // Infrequent conversation / host actions grouped into the "More" submenu so the root ⋮ menu stays compact.
  const moreSub = (): (MenuItem | null)[] => [
    copySessionItem(cur),
    linkItem(cur),
    unlinkItem(cur),
    boot.forwarding ? { label: t('ports.title'), icon: <Globe size={16} />, separator: true, onSelect: () => setPortsOpen(true) } : null,
    boot.code ? { label: t('code.open'), icon: <Code2 size={16} />, separator: !boot.forwarding, onSelect: () => code.open(cur.s.host_id, cur.s.host_name) } : null,
    boot.code && code.running[cur.s.host_id] ? { label: t('code.stop'), icon: <CircleStop size={16} />, onSelect: () => code.stop(cur.s.host_id) } : null,
    { label: t('share.title'), icon: <Eye size={16} />, separator: !boot.forwarding && !boot.code, onSelect: () => setShareOpen(true) },
  ]
  const curSubagentParent = subagentParentOf(cur)
  const lineageBar: ConvoLineageBar | undefined =
    parentLineageRow || childLineageRows.length
      ? {
          parent: parentLineageRow
            ? {
                key: parentLineageRow.key,
                title: parentLineageRow.title,
                status: parentLineageRow.liveStatus ?? parentLineageRow.status,
                onPick: parentLineageRow.onPick,
              }
            : undefined,
          children: childLineageRows.map((c) => {
            const entry = entries.find((e) => e.key === c.key)
            const alertTargets: string[] = []
            if (entry?.pane) {
              const mux = !entry.s.mux_session || entry.s.mux_session === 'default' ? '' : entry.s.mux_session
              alertTargets.push(formatAgentTargetKey(entry.s.id, entry.pane))
              for (const s of all) {
                if (s.persistence !== 'herdr' || s.host_id !== entry.s.host_id) continue
                const sMux = !s.mux_session || s.mux_session === 'default' ? '' : s.mux_session
                if (sMux === mux && s.id !== entry.s.id) {
                  alertTargets.push(formatAgentTargetKey(s.id, entry.pane))
                }
              }
            }
            const cachedEntries = entry ? keptEntries(entry.s.id, entry.pane)?.entries : undefined
            const cachedSummary = extractChildReceiptSummary(cachedEntries)
            return {
              key: c.key,
              title: c.title,
              where: c.where,
              hostName: entry?.s.host_name ?? cur.s.host_name,
              cwd: entry?.row?.a.cwd,
              program: entry?.row?.a.agent,
              status: c.liveStatus ?? c.status,
              lost: c.lost,
              waitKind: c.waitKind,
              waitSummary: c.now,
              lineageSource: c.lineageSource,
              cachedSummary,
              alertTargets,
              onPick: c.onPick,
            }
          }),
          splitKey: splitKey ?? undefined,
          canSplit: !!onSplitOpen,
          onSplitChild:
            onSplitOpen
              ? (key) => {
                  const target = entries.find((e) => e.key === key)
                  if (target) onSplitOpen(target)
                }
              : undefined,
          onSplitWithParent:
            parentLineageEntry && onSplitParentChild
              ? () => onSplitParentChild(parentLineageEntry, cur)
              : undefined,
          onCloseSplit: onSplitClose,
          onNewSubagent: curSubagentParent && onNewSubagent ? () => onNewSubagent(curSubagentParent) : undefined,
        }
      : undefined
  const showLocalInterrupt = useMemo(
    () =>
      shouldShowLocalInterruptNote({
        bind: bindKey,
        recent: recentInterrupt,
        entries: convo.entries,
        working,
        turnCompleted: !!herdr && !!row && !row.lost && row.a.status === 'done',
      }),
    [bindKey, recentInterrupt, convo.entries, working, herdr, row],
  )
  const shownConvo = useMemo(
    () =>
      showLocalInterrupt && convo.status === 'ready'
        ? {
            ...convo,
            entries: [
              ...convo.entries,
              {
                seq: (convo.entries[convo.entries.length - 1]?.seq ?? 0) + 0.5,
                rev: 0,
                id: `local-interrupt-${recentInterrupt?.at ?? 0}`,
                role: 'note' as const,
                parts: [{ kind: 'text' as const, text: '[Request interrupted by user]' }],
              },
            ],
          }
        : convo,
    [convo, showLocalInterrupt, recentInterrupt?.at],
  )
  const [receipts, setReceipts] = useState<PushApprovalReceipt[]>([])
  const [liveReceipt, setLiveReceipt] = useState<PushApprovalReceipt | null>(null)
  const [receiptNow, setReceiptNow] = useState(() => Date.now())
  useEffect(() => {
    setLiveReceipt(null)
    setReceipts([])
    // Never fetch or display historical receipts until the current agent_session
    // is known, preventing old receipts from leaking across pane session switches.
    if (!receiptAgentSession) return
    let cancelled = false
    const qs = new URLSearchParams()
    if (receiptPane) qs.set('pane', receiptPane)
    qs.set('agent_session', receiptAgentSession)
    void api<{ receipts?: PushApprovalReceipt[] }>('GET', `/api/sessions/${encodeURIComponent(sid)}/approval-receipts?${qs.toString()}`)
      .then((res) => {
        if (!cancelled && Array.isArray(res?.receipts)) {
          setReceipts((prev) => mergeApprovalReceiptList(prev, res.receipts ?? []))
        }
      })
      .catch(() => {})
    return () => {
      cancelled = true
    }
  }, [sid, receiptPane, receiptAgentSession])
  useEffect(() => {
    return onPushApprovalReceipt((rec) => {
      if (!receiptMatchesConversation(rec, { sessionId: sid, pane: receiptPane, agentSession: receiptAgentSession })) return
      setReceipts((prev) => mergeApprovalReceipts(prev, rec))
      setLiveReceipt(rec)
    })
  }, [sid, receiptPane, receiptAgentSession])
  useEffect(() => {
    if (!receipts.length) return
    const timer = window.setInterval(() => setReceiptNow(Date.now()), 30_000)
    return () => window.clearInterval(timer)
  }, [receipts.length])
  const waitSinceKey = cur.row && !cur.row.lost && cur.row.a.since ? cur.row.a.since : 0
  useEffect(() => {
    setLiveReceipt(null)
  }, [waitSinceKey])
  const handleReceiptConfirmed = useCallback((rec: PushApprovalReceipt) => {
    if (!applyConfirmedReceiptForLiveContext([], rec, receiptCtxRef.current).accepted) return
    invalidateClaudeCardScope(sid, convo.bind ? pressBody() : null, convo.gen)
    setReceipts((prev) => applyConfirmedReceiptForLiveContext(prev, rec, receiptCtxRef.current).next)
    setLiveReceipt(rec)
  }, [sid, convo.bind, convo.gen])
  const recentReceiptsNode =
    receiptAgentSession && receipts.length > 0 ? (
      <div className="convo-ask-receipts" role="log" aria-label={t('reply.receiptsTitle')}>
        {receipts.slice(-3).map((rec, idx) => (
          <div key={rec.id || `${rec.agent_session ?? ''}-${rec.instance_id}-${rec.created_at}-${idx}`} className="convo-ask-receipt">
            <ApprovalStatusIcon />
            <span>{formatReceiptText(rec, receiptNow, t, choiceText, relTime)}</span>
          </div>
        ))}
      </div>
    ) : null
  // Stabilize callbacks passed to <ConversationView> so typing in composer does
  // not allocate new closures that break ForkAtOf/RewindAtOf/ShowTerminal context
  // memoization and pierce ListItem's React.memo boundary.
  const waitingSubagentKeys = useMemo(() => {
    const subs = shownConvo.waitingSubagents
    if (!subs || subs.length === 0) return undefined
    const keys = new Set<string>()
    for (const sub of subs) {
      if (!sub.session_id || !sub.pane) continue
      const target = resolveAgentDeepLink(entries, all, { s: sub.session_id, pane: sub.pane }, { exitedAgentsOn: true, tmuxKey })
      if (target?.key) keys.add(target.key)
    }
    return keys.size > 0 ? keys : undefined
  }, [shownConvo.waitingSubagents, entries, all, tmuxKey])
  const openTerminalRef = useRef(openTerminal)
  openTerminalRef.current = openTerminal
  const stableShowTerminal = useCallback(() => openTerminalRef.current(), [])

  const forkHereRef = useRef(forkHere)
  forkHereRef.current = forkHere
  const stableForkHere = useCallback((at: string | undefined) => forkHereRef.current(at), [])
  const canForkHere = !!forkOf(cur)

  const rewindKind: 'claude' | 'agy' | null =
    !isExitedRow && convo.bind?.agent === 'claude' && convo.bind.session
      ? 'claude'
      : !isExitedRow && convo.bind?.agent === 'agy' && convo.bind.session && convo.bind.session !== NO_SESSION
        ? 'agy'
        : null
  const rewindActionRef = useRef<(entry: ConvoEntry, text: string) => void>(() => {})
  rewindActionRef.current = (entry: ConvoEntry, text: string) => {
    const b = convo.bind
    if (b?.agent === 'claude' && b.session) {
      setRewinding({
        sessionId: sid,
        hostId: cur.s.host_id,
        draftKey,
        pane: b.pane,
        terminalId: b.terminal_id || cur.row?.a.terminal_id || '',
        pid: b.pid,
        start: b.start,
        session: b.session,
        messageId: entry.id,
        text,
        files: rewindEditedFiles(convo.entries, entry.id),
        account: authGen(),
      })
    } else if (b?.agent === 'agy' && b.session && b.session !== NO_SESSION) {
      void sendMessage('/rewind', { fromComposer: false, putBackOnFail: false, queueIfBusy: false })
    }
  }
  const stableRewindAt = useCallback((entry: ConvoEntry, text: string) => rewindActionRef.current(entry, text), [])

  const setSentRef = useRef(setSent)
  setSentRef.current = setSent
  const stableDismiss = useCallback((id: number) => setSentRef.current((ps) => dismissPendingSent(ps, id)), [])

  const resendRef = useRef<(id: number) => void>(() => {})
  resendRef.current = (id: number) => {
    const p = sent.find((q) => q.id === id)
    if (!p) return
    setSent((ps) => ps.filter((q) => q.id !== id))
    // Preserve image/file attachment chips when p.shown's labels are still valid on this host.
    const raw =
      p.shown && !unsendable(p.shown, cur.s.host_id, ATTACH_LABEL, MAX_SEND_TEXT, true)
        ? p.shown
        : p.text
    // (After what is in the box already, if anything — without duplicating content auto-putBack already restored.)
    const liveDraft = getDraft(draftKeyNow.current) || (composerRef.current?.getLatestDraft() ?? '')
    const next = mergeResendDraft(liveDraft, raw, p.was)
    if (composerRef.current) composerRef.current.setDraftAndFocusEnd(next)
    else keepDraft(draftKeyNow.current, next)
  }
  const stableResend = useCallback((id: number) => resendRef.current(id), [])

  const enterRef = useRef<(id: number) => Promise<boolean>>(async () => false)
  enterRef.current = async (id: number) => {
    const p = sent.find((q) => q.id === id)
    if (!p) return false
    onInteract?.()
    const enter = (text: string) => api<{ pressed: boolean }>('POST', `/api/sessions/${sid}/conversation/sent-enter`, { ...pressBody(), text }, { timeoutMs: PRESS_MS })
    // (Several queued, their turn stopped: Codex puts them all back in its
    // input, one after another, one message now — Enter sends them as one.
    // Asked for as that, the box holding all of them and nothing else; else
    // this one alone, as the box may hold it, the others taken out there.)
    const group = p.unqueued ? sent.filter((q) => q.unqueued && q.state === 'stuck' && q.bind === p.bind).sort((a, b) => a.id - b.id) : []
    const all = group.length > 1 ? group.map((q) => q.text).join('\n') : ''
    let r = all ? await enter(all) : await enter(p.text)
    const joined = !!all && r.pressed
    if (all && !r.pressed) r = await enter(p.text)
    if (r.pressed) {
      // (Waited for in the log again, as when it was sent: all of them, as the one they now are.)
      lookedAt.delete(id * 10 + (p.relook ?? 0))
      const others = new Set(joined ? group.filter((q) => q.id !== id).map((q) => q.id) : [])
      const shown = joined ? group.map((q) => q.shown ?? q.text).join('\n') : undefined
      const now = Date.now()
      const busyNow = agentNow.current ? agentNow.current.status === 'working' : working
      setSent((ps) =>
        ps.flatMap((q) =>
          others.has(q.id)
            ? []
            : q.id === id
              ? [
                  {
                    ...q,
                    ...(joined ? { text: all, shown } : {}),
                    state: 'waiting' as const,
                    look: undefined,
                    looked: false,
                    quiet: false,
                    at: now,
                    idleSinceMs: busyNow ? undefined : now,
                  },
                ]
              : [q],
        ),
      )
      // (Read now and a little later, as a send is: an answer quick enough
      // may come and go between two of herdr's words, none to wake a read.)
      sendErrMetaRef.current = null
      setSendErr((cur) => (cur && ofThis(cur.bind) ? null : cur))
      setBlocker((cur) =>
        cur &&
        cur.bind === bindKey &&
        (cur.reason === 'typed_not_sent' || cur.reason === 'enter_not_taken' || cur.reason === 'box_draft' || cur.reason === 'draft')
          ? null
          : cur,
      )
      convo.refresh()
      setTimeout(() => convo.refresh(), 1500)
      setTimeout(() => convo.refresh(), 4000)
    }
    return r.pressed
  }
  const stableEnter = useCallback((id: number) => enterRef.current(id), [])

  const withdrawDraftRef = useRef<(id: number) => Promise<WithdrawDraftResult>>(async () => 'failed')
  withdrawDraftRef.current = async (id: number): Promise<WithdrawDraftResult> => {
    const p = sent.find((q) => q.id === id)
    if (!p) return 'gone'
    const b = convo.bind
    if (!b || !canWithdrawStuckDraft(b.agent, p)) return 'failed'
    onInteract?.()
    const account = authGen()
    const targetBind = bindKey
    const targetDraftKey = draftKey
    const targetHostId = cur.s.host_id
    try {
      await api<{ ok?: boolean }>(
        'POST',
        `/api/sessions/${sid}/conversation/box-draft`,
        { ...pressBody(), action: 'clear', expected_text: p.text },
        { timeoutMs: PRESS_MS },
      )
    } catch (e) {
      if (authGen() !== account) return 'failed'
      return classifyWithdrawDraftErrorCode(e instanceof ApiError ? e.code : undefined)
    }
    if (authGen() !== account) return 'failed'
    setSent((ps) => ps.filter((q) => q.id !== id))
    sendErrMetaRef.current = null
    setSendErr((cur) => (cur && ofThis(cur.bind) ? null : cur))
    setBlocker((cur) =>
      cur &&
      cur.bind === targetBind &&
      (cur.reason === 'typed_not_sent' || cur.reason === 'enter_not_taken' || cur.reason === 'box_draft' || cur.reason === 'draft')
        ? null
        : cur,
    )
    const raw =
      p.shown && !unsendable(p.shown, targetHostId, ATTACH_LABEL, MAX_SEND_TEXT, true)
        ? p.shown
        : p.text
    const liveDraft = getDraft(targetDraftKey)
    const next = mergeResendDraft(liveDraft, raw, p.was)
    keepDraft(targetDraftKey, next)
    if (draftKeyNow.current === targetDraftKey) {
      // P2-1: exit any active ↑ history-browsing overlay so the composer
      // immediately shows the withdrawn draft instead of a stale history item.
      composerRef.current?.showSent(null)
      composerRef.current?.focusAt(next.length, targetDraftKey)
    }
    convo.refresh()
    return 'ok'
  }
  const stableWithdrawDraft = useCallback((id: number) => withdrawDraftRef.current(id), [])

  const pressRef = useRef(press)
  pressRef.current = press
  const stableStop = useCallback(() => pressRef.current('stop'), [])

  const handleApprovalAct = useCallback(() => {
    const b = convo.bind ? { pane: convo.bind.pane, pid: convo.bind.pid, start: convo.bind.start, session: convo.bind.session } : null
    invalidateClaudeCardScope(sid, b, convo.gen)
    onInteract?.()
  }, [sid, convo.bind, convo.gen, onInteract])
  const renderSubAskRef = useRef<(subAgentId: string, subExtra?: readonly ConvoPermissionRequest[]) => ReactNode>(() => null)
  renderSubAskRef.current = (subAgentId: string, subExtra?: readonly ConvoPermissionRequest[]) => {
    const merged = mergeSubagentPermRequests(structuredPerms, subExtra, subAgentId, releasedPermIds)
    if (merged.length === 0) return null
    return (
      <StructuredPermissionStack
        sessionId={sid}
        pane={cur.pane}
        agentSession={receiptAgentSession}
        requests={merged}
        receipts={receipts}
        latestEntryMs={latestEntryMs}
        agentRunning={agentRunningForOutcome}
        onReceiptConfirmed={handleReceiptConfirmed}
        onAct={handleApprovalAct}
        onDone={handlePermDone}
      />
    )
  }
  const stableRenderSubAsk = useCallback(
    (subAgentId: string, subExtra?: readonly ConvoPermissionRequest[]) => renderSubAskRef.current(subAgentId, subExtra),
    [],
  )

  const returnFromTerminalRef = useRef<() => void>(() => {})
  returnFromTerminalRef.current = () => {
    convo.refresh()
    readSessionsNow()
    claudeCardRefreshRef.current()
    checkBlockerNow.current?.()
  }
  const stableReturnFromTerminal = useCallback(() => returnFromTerminalRef.current(), [])

  const toastRef = useRef(toast)
  toastRef.current = toast
  const stableCopied = useCallback(() => toastRef.current(t('common.copied')), [])

  // (Files dropped on the conversation go up as picked ones do; disabled for read-only agents.)
  const dropping = (e: React.DragEvent) => !pi && !hasCorralFileDrag(e.dataTransfer) && e.dataTransfer.types.includes('Files')
  const showStarting = shouldShowStartingCanvas({
    starting: !!starting,
    hasRow: !!row,
    hasBind: !!convo.bind,
    composerBlock,
    entryCount: convo.entries.length,
    pendingCount: shownSent.length,
    pendingAutoSendActive: pendingAutoSendActive && !waits && !activeBlocker && !panelOpen,
  })
  const askNode =
    suppressScreenCard && structuredPerms.length > 0 ? (
      <StructuredPermissionStack
        sessionId={sid}
        pane={cur.pane}
        agentSession={receiptAgentSession}
        requests={structuredPerms}
        receipts={receipts}
        latestEntryMs={latestEntryMs}
        agentRunning={agentRunningForOutcome}
        onReceiptConfirmed={handleReceiptConfirmed}
        onAct={handleApprovalAct}
        onDone={handlePermDone}
      />
    ) : waits && replyTo ? (
      <>
        {permOutcome && isFallbackOutcome(permOutcome) ? (
          <ApprovalStatusRow text={outcomeTextFor(permOutcome)} warn />
        ) : activeDevinNotice ? (
          <ApprovalStatusRow text={formatDevinOutcomeText({ reason: activeDevinNotice.reason, behavior: activeDevinNotice.behavior }, t)} warn />
        ) : null}
        {/* (One a pane, and a process in it: nothing of another's carries over. Not tied to a terminal: no size to wait for.) */}
        <InlineReply
          key={replyTo.key}
          target={replyTo}
          externalReceipt={liveReceipt}
          agentSession={receiptAgentSession}
          latestEntryMs={latestEntryMs}
          agentRunning={agentRunningForOutcome}
          resizedAt={0}
          active={kActive}
          visible={active}
          held={() => false}
          call={asked}
          pending={pendingCall}
          agentVersion={convo.meta?.version}
          onTyped={handleApprovalAct}
          onAct={handleApprovalAct}
          onRefreshStatus={() => {
            readSessionsNow()
            convo.refresh()
          }}
          onRefreshConvo={() => convo.refresh()}
          postAnswerGraceActive={postAnswerGraceActive}
          onNotWaiting={() => {
            setSendErr((cur) => (cur && ofThis(cur.bind) ? null : cur))
            setAnswered(true)
            const pane = cur.pane
            if (pane) expectSession(cur.s.id, (s) => answeredHerdr(s, pane), (s) => !paneWaits(s, pane), 4000)
            readSessionsNow()
            convo.refresh()
          }}
          onAnswered={(yes) => {
            invalidateClaudeCardScope(sid, convo.bind ? pressBody() : null, convo.gen)
            setAnswered(yes)
            // (Answered: not waiting in the list and the title either, at once — not at its next read. 11-14.)
            const pane = cur.pane
            if (yes) {
              setSendErr((cur) => (cur && ofThis(cur.bind) ? null : cur))
              onAskResolved?.(cur.key)
              setAnsweredGrace({
                bind: bindKey,
                atMs: Date.now(),
                endSeq: endSeqNow.current,
                waitSince: currentWaitSince,
                waitingCallId: currentWaitingCallId,
              })
              if (pane) expectSession(cur.s.id, (s) => answeredHerdr(s, pane), (s) => !paneWaits(s, pane), 4000)
              convo.refresh()
              readSessionsNow()
              clearTimeout(inlineAnswerRefreshTimerRef.current)
              const refreshBind = bindKey
              const refreshAccount = authGen()
              inlineAnswerRefreshTimerRef.current = setTimeout(() => {
                if (alive.current && authGen() === refreshAccount && bindKeyNow.current === refreshBind) {
                  convo.refresh()
                }
              }, 750)
            } else {
              setAnsweredGrace((prev) => (prev && prev.bind === bindKey ? null : prev))
            }
          }}
          onFocusComposer={() => {
            if (activeNow.current) requestAnimationFrame(() => composerRef.current?.focus())
          }}
          waitSince={cur.row && !cur.row.lost && cur.row.a.since ? cur.row.a.since : undefined}
        />
      </>
    ) : permOutcome && !isFallbackOutcome(permOutcome) ? (
      <>
        {recentReceiptsNode ?? (
          <ApprovalStatusRow text={outcomeTextFor(permOutcome)} />
        )}
      </>
    ) : (permOutcome && permOutcome.agent_kind === 'devin' && isFallbackOutcome(permOutcome)) || activeDevinNotice ? (
      <>
        <ApprovalStatusRow
          text={
            permOutcome && permOutcome.agent_kind === 'devin' && isFallbackOutcome(permOutcome)
              ? outcomeTextFor(permOutcome)
              : formatDevinOutcomeText({ reason: activeDevinNotice!.reason, behavior: activeDevinNotice!.behavior }, t)
          }
          warn
        />
        {recentReceiptsNode}
      </>
    ) : recentReceiptsNode ?? undefined
  const hideDuplicateExitedComposer =
    !showStarting &&
    shownConvo.status === 'none' &&
    !!agent?.exited &&
    composerBlock.reasonCode === 'exited' &&
    shownSent.length === 0 &&
    !hasVisibleDraft &&
    !hasActiveUpload &&
    !askNode
  const paneGitBranch =
    convo.meta?.branch ||
    row?.a.worktree?.branch ||
    (row?.a.cwd ? getCachedWorktreeForDir(cur.s.host_id, row.a.cwd, cur.s.id)?.branch : undefined) ||
    undefined
  const desktopStatusBar = statusBarHostId !== undefined
  const envHostName = desktopStatusBar
    ? isInSplit && splitCrossHost
      ? cur.s.host_name
      : undefined
    : cur.s.host_name
  const envCwd = desktopStatusBar
    ? isInSplit && (!kActive || splitCrossCwd)
      ? row?.a.cwd
      : undefined
    : row?.a.cwd
  const envGitBranch = desktopStatusBar
    ? isInSplit && (!kActive || splitCrossCwd)
      ? paneGitBranch
      : undefined
    : paneGitBranch
  const composer = pi ? (
    <div className="composer is-readonly">
      <div className="composer-readonly" role="note">
        <span className="composer-readonly-text">{t('convo.piReadOnly')}</span>
        <button type="button" className="btn btn-ghost composer-readonly-btn" onClick={openTerminal}>
          {t('convo.openTerminal')}
        </button>
      </div>
    </div>
  ) : (
    <ComposerBox
      controllerRef={composerRef}
      sid={sid}
      hostId={cur.s.host_id}
      hostName={envHostName}
      envCwd={envCwd}
      gitBranch={envGitBranch}
      curKey={cur.key}
      curPane={cur.pane}
      boundPane={convo.bind?.pane}
      tabId={tabId}
      baseKey={baseKey}
      draftKey={draftKey}
      suppressBackupDraft={pendingAutoSendActive ? pendingAutoSend?.text : undefined}
      bindKey={bindKey}
      userId={me?.id}
      completionAgent={row?.a.agent ?? convo.bind?.agent ?? (agy ? 'agy' : codex ? 'codex' : 'claude')}
      completionPane={herdr ? cur.pane : convo.bind?.pane}
      cwd={row?.a.cwd}
      active={active}
      kActive={kActive}
      herdr={herdr}
      isAcp={isCurAcp}
      pi={pi}
      codex={codex}
      agy={agy}
      notClaude={notClaude}
      working={working}
      agentStatus={agent?.status}
      waits={waits}
      answered={answered}
      askHides={askHides}
      exitedEmptyHides={hideDuplicateExitedComposer}
      panelOpen={panelOpen}
      composerDisabled={composerDisabled}
      composerBlock={composerBlock}
      blocked={blocked}
      blockedBannerActions={blockedBannerActions}
      shutting={shutting}
      standaloneExited={!!cur.s.standalone_exited}
      onReviveExited={curRevivePlan && onReviveEntry ? handleReviveCur : undefined}
      revivingExited={curReviving}
      canPress={canPress}
      sending={sending}
      sentAt={sentAt}
      interruptDisabled={interruptDisabled}
      stopNote={stopNote}
      steers={steers}
      to={to}
      suggestion={suggestion}
      hasQueuedMine={!!convo.queued?.some((q) => !q.note)}
      canHostHistory={canHostHistory}
      hostHistoryOpen={hostHistory}
      isTouch={isTouch}
      composerEnter={composerEnter}
      enterKey={enterKey}
      modEnter={modEnter}
      sendKey={sendKey}
      sendNowKey={sendNowKey}
      sessionHistory={sessionHistory}
      claudeCard={claudeCard}
      hideClaudeCard={hideClaudeCard}
      convoBindAgent={convo.bind?.agent}
      pressBody={pressBody}
      showDraftCard={showDraftCard}
      showSurveyCard={showSurveyCard}
      showTrustCard={showTrustCard}
      activeBlocker={activeBlocker}
      draftActionBusy={draftActionBusy}
      draftCardError={draftCardError}
      showInlineLive={showInlineLive}
      showBlockerTerminal={showBlockerTerminal}
      onInteract={onInteract}
      onToast={toast}
      onSend={sendFromComposer}
      onPress={press}
      onOpenTerminal={openTerminal}
      onOpenInlineTermView={openCurInlineTermView}
      onCloseDialog={closeDialog}
      onSetBlockerMode={(targetMode) => setBlocker((cur) => (cur && cur.bind === bindKey ? { ...cur, mode: targetMode } : cur))}
      onOpenLive={() => setLiveOf(bindKey)}
      onCloseInlineLive={() => setLiveOf(null)}
      onDismissBlocker={dismissBlocker}
      onPanelSettled={() => {
        convo.refresh()
        readSessionsNow()
      }}
      onLiveSettled={() => {
        convo.refresh()
        readSessionsNow()
        checkBlockerNow.current?.()
      }}
      onBlockerScreenObs={(b) =>
        applyBlockerObs({
          waits: liveUiNow.current.waits,
          panelOpen: liveUiNow.current.panelOpen,
          agentStatus: agentStatusNow.current,
          logAdvanced: !!activeBlockerNow.current && endSeqNow.current > activeBlockerNow.current.openedEndSeq,
          screenChecked: true,
          screenBlocker: b ?? { code: '' },
        })
      }
      onActOnDraft={actOnDraft}
      onClearDraftAndSend={clearDraftAndSend}
      onDismissAgySurvey={dismissAgySurvey}
      onSubmitAgyTrust={submitAgyTrust}
      onHostHistoryOpenChange={setHostHistory}
      onOpenAttachment={(a) => (a.image ? (setViewSet(null), setViewing(a.path)) : setFilesAt(a.path))}
      onInsertFilePath={(p) => insertPathNow.current(p)}
      onDictationActiveChange={setDictationActive}
      onUploadingChange={onUploadingChange}
      onHasActiveUploadChange={setHasActiveUpload}
      onHasHistoryOnlyDraftChange={setHasHistoryOnlyDraft}
    />
  )
  return (
    <div
      className="agents-chat-drop"
      onDragOver={(e) => {
        if (!dropping(e)) return
        e.preventDefault()
        setDragOver(true)
      }}
      onDragLeave={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget as Node | null)) setDragOver(false)
      }}
      onDrop={(e) => {
        if (!dropping(e)) return
        e.preventDefault()
        setDragOver(false)
        const files = [...e.dataTransfer.files]
        if (files.length) composerRef.current?.uploadFiles(files)
      }}
    >
    {dragOver && <div className="term-drop">{t('term.dropHint')}</div>}
    <ConversationView
      statusSlotActive={statusBarHostId !== undefined}
      fallbackBranch={paneGitBranch}
      onHostHistory={canHostHistory ? () => setHostHistory(true) : undefined}
      openRunsRequest={openRunsReq}
      convo={shownConvo}
      diagHint={convoDiagHint}
      hostReconnect={
        latestSession.state === 'reconnecting'
          ? {
              attempt: latestSession.reconnect_attempt ?? 1,
              nextRetryAt: latestSession.next_retry_at ?? 0,
              onRetryNow: async () => {
                try {
                  await api('POST', `/api/sessions/${sid}/reconnect`)
                } catch (e) {
                  toast(errorText(e), true)
                }
              },
              onEndSession: async () => {
                try {
                  await api('DELETE', `/api/sessions/${sid}`)
                  readSessionsNow()
                } catch (e) {
                  toast(errorText(e), true)
                }
              },
            }
          : null
      }
      agent={agent}
      awaitingApproval={awaitingMainPerm}
      awaitingApprovalSince={Number.isFinite(mainPermSince) ? mainPermSince : undefined}
      taskAsked={taskAsked}
      compacting={compacting}
      goal={goalNote?.bind === bindKey ? goalNote.g : undefined}
      retrying={retrying}
      reviewing={reviewing}
      pending={panelOpen ? shownSent.map((p) => (p.state === 'waiting' && isCommand(p.text) ? { ...p, opened: true } : p)) : shownSent}
      ask={askNode}
      renderSubAsk={stableRenderSubAsk}
      // (The top bar's stop is only shown when the composer itself is hidden
      // behind an approval card; otherwise Stop stays anchored in the composer.)
      onStop={stopPlacement.inHeader ? stableStop : undefined}
      onStopCommand={
        !interruptDisabled && (stopPlacement.inComposer || stopPlacement.inHeader || stopPlacement.inHeaderMenu)
          ? stableStop
          : undefined
      }
      stop={stopNote}
      side={isSecondary ? undefined : { rows }}
      externalSide={externalSide}
      externalSideDrawerOpen={externalSideDrawerOpen}
      onOpenExternalSide={onOpenExternalSide}
      selfRow={curLineageRow}
      selfKey={cur.key}
      tabTitle={tabTitle}
      tabProgram={tabProgram}
      peerTitles={peerTitles}
      onOpenPeer={openPeer}
      onOpenSubagentPane={openSubagentPane}
      waitingSubagentKeys={waitingSubagentKeys}
      active={active}
      keysActive={kActive}
      lineageBar={lineageBar}
      onDismiss={stableDismiss}
      onResend={stableResend}
      onEnter={stableEnter}
      canEnter={(p) => {
        const item = sent.find((q) => q.id === p.id)
        const group = item?.unqueued ? sent.filter((q) => q.unqueued && q.state === 'stuck' && q.bind === item.bind).sort((a, b) => a.id - b.id) : []
        const candidateText = group.length > 1 ? group.map((q) => q.text).join('\n') : p.text
        return canSubmitStuckDraft(convo.bind?.agent, candidateText)
      }}
      onWithdrawDraft={convo.bind && canWithdrawStuckDraft(convo.bind.agent) ? stableWithdrawDraft : undefined}
      onShowTerminal={stableShowTerminal}
      onReturnFromTerminal={stableReturnFromTerminal}
      dockSink={dockSink}
      dockTerminal={{
        can: !isCurAcp && liveFor(convo.bind?.agent) && !!convo.bind,
        press: pressBody,
        onFull: stableShowTerminal,
        onSettled: () => {
          convo.refresh()
          readSessionsNow()
          checkBlockerNow.current?.()
        },
        letters: convo.bind?.agent === 'codex',
        onInput: onInteract,
      }}
      inlinePanel={panelOpen || showInlineLive}
      // (herdr's only: its pane's terminal is had live, tmux's not — review of c2ae00c.)
      viewOf={cur.s.persistence === 'herdr' ? cur.key : undefined}
      onLook={
        !isCurAcp && liveFor(convo.bind?.agent) && convo.bind
          ? () => {
              if (convo.bind?.agent === 'agy' && openCurInlineTermView()) return
              setLiveOf(bindKey)
            }
          : undefined
      }
      acpMode={
        curAgyConvert.visible
          ? (() => {
              const setupAct =
                !curAgyConvert.enabled && curAgyConvert.targetMode === 'acp'
                  ? agyCorraldSetupActionForReason(curAgyConvert.rawReason)
                  : null
              return {
                isAcp: isCurAcp,
                hostName: cur.s.host_name,
                sandbox: convo.acpSandbox ?? convo.bind?.sandbox,
                converting: !!convertingKeys?.has(cur.key),
                canConvert: curAgyConvert.enabled,
                convertTarget: curAgyConvert.targetMode,
                convertDisabledReason: curAgyConvert.reasonKey ? t(curAgyConvert.reasonKey as I18nKey) : undefined,
                corraldSetupCta: setupAct ? t(agyCorraldSetupCtaI18nKey(setupAct) as I18nKey) : undefined,
                onSetupCorrald:
                  setupAct && curAgyConvert.rawReason
                    ? () => onSetupCorraldForAcp?.(cur.s.host_id, cur.s.host_name, curAgyConvert.rawReason!)
                    : undefined,
                onConvert: (openTerminalAfter?: boolean) => {
                  if (!curAgyConvert.targetMode) return
                  void onConvertAgyMode?.(cur, { targetMode: curAgyConvert.targetMode, openTerminalAfter })
                },
                onRetryAuth: async () => {
                  try {
                    const res = await api<{ ok: boolean; auth_required: boolean }>(
                      'POST',
                      `/api/sessions/${encodeURIComponent(sid)}/conversation/acp-retry-auth`,
                      { pane: cur.pane || 'acp' },
                    )
                    convo.refresh()
                    readSessionsNow()
                    if (!res.auth_required) {
                      toast(t('convo.acp.authRetryOk'))
                    } else {
                      toast(t('convo.acp.authRetryStillNeeded'), true)
                    }
                  } catch (err) {
                    toast(errorText(err), true)
                  }
                },
              }
            })()
          : undefined
      }
      onCopied={stableCopied}
      composer={composer}
      dictationActive={dictationActive}
      workerAutoCloseBanner={workerAutoCloseBanner}
      readOnly={pi}
      onRevive={curRevivePlan && onReviveEntry ? handleReviveCur : undefined}
      reviving={curReviving}
      sendError={sendErr?.bind === bindKey ? sendErr.text : undefined}
      sendErrorAction={sendErr?.bind === bindKey ? sendErr.action : undefined}
      onClearSendError={() => {
        sendErrMetaRef.current = null
        setSendErr(null)
      }}
      onSendNow={!pi && canPress && (!notClaude || agy) ? () => press('now') : undefined}
      sendNow={said?.what === 'now' && said.bind === bindKey ? said.text : undefined}
      sendNowKey={!isTouch ? (!notClaude ? sendNowKey : agy && working ? 'Alt+M' : undefined) : undefined}
      queueHandoffActive={queueHandoffActive}
      mode={{ now: modeNow?.bind === bindKey ? modeNow.mode : undefined, busy: modeBusy, onPick: canMode ? pickMode : undefined, codex, agy, opencode, devin }}
      model={
        canModel || modelBusy
          ? {
              list: models?.bind === bindKey ? models.list : null,
              now: modelNow?.bind === bindKey ? modelNow.model : undefined,
              displayName: modelNow?.bind === bindKey ? modelNow.displayName : undefined,
              unread: models?.bind === bindKey && !!models.unread,
              error: models?.bind === bindKey ? models.error : undefined,
              switchError: modelSwitchErr?.bind === bindKey ? modelSwitchErr.text : undefined,
              onClearSwitchError: () => setModelSwitchErr(null),
              byLog: models?.bind === bindKey && !!models.byLog,
              fresh: !!models?.at && Date.now() - models.at < 60000,
              busy: modelBusy,
              can: canModel,
              onOpen: () => {
                setModelSwitchErr(null)
                openModels(false)
              },
              onRetry: () => openModels(true),
              onPick: pickModel,
              of: bindKey,
              ...(codex ? { efforts: CODEX_EFFORTS } : {}),
            }
          : ocPendingModel
            ? { list: null, fresh: false, busy: false, can: false, lockedNote: t('convo.opencodeModelAfterFirst'), onOpen: () => {}, onPick: () => {}, of: bindKey }
            : undefined
      }
      starting={showStarting}
      effort={{ now: effortNow?.bind === bindKey ? effortNow.effort : undefined, busy: effortBusy, can: canEffort, onPick: pickEffort }}
      lead={lead}
      more={more}
      moreSub={moreSub}
      query={query}
      onQuery={onQuery}
      answered={answered}
      files={fileActs}
      // (The session card's request of the agent: in the composer to be read and sent — after a draft there, never over it.)
      onDraft={pi ? undefined : (text) => {
        onInteract?.()
        const d = composerRef.current ? composerRef.current.getLatestDraft() : getDraft(draftKeyNow.current)
        const next = d.trim() ? d.replace(/\s*$/, '\n\n') + text : text
        if (composerRef.current) composerRef.current.setDraftAndFocusEnd(next)
        else keepDraft(draftKeyNow.current, next)
      }}
      onForkAt={canForkHere ? stableForkHere : undefined}
      forkWhole={cur.row ? cur.row.status === 'idle' || cur.row.status === 'done' : cur.s.persistence === 'tmux' && (agent?.status === 'idle' || agent?.status === 'done')}
      rewindPanel={!isExitedRow && convo.bind?.agent === 'agy' && !!convo.bind.session && convo.bind.session !== NO_SESSION}
      onRewindAt={rewindKind ? stableRewindAt : undefined}
      rewindIdle={isRewindIdle(agent, cur.row?.status, cur.s.persistence) && !sending && !panelOpen && !activeBlocker}
      review={{
        onSend: async (text) => {
          const outcome = await sendMessage(text, { fromComposer: false, putBackOnFail: true, queueIfBusy: true })
          if (outcome.ok) {
            toast(t(outcome.status === 'queued' ? 'gch.review.queuedToast' : 'gch.review.sentToast'))
          }
          return outcome
        },
        onInsertDraft: pi
          ? undefined
          : (text) => {
              onInteract?.()
              const d = composerRef.current ? composerRef.current.getLatestDraft() : getDraft(draftKeyNow.current)
              const next = d.trim() ? d.replace(/\s*$/, '\n\n') + text : text
              if (composerRef.current) composerRef.current.setDraftAndFocusEnd(next)
              else keepDraft(draftKeyNow.current, next)
              toast(t('gch.review.insertedDraftToast'))
            },
        sameDirPeers: (() => {
          if (!onSendPeer) return undefined
          const curDirRaw = cur.row?.a.cwd || agent?.cwd || ''
          const curNormDir = normalizeDirPath(curDirRaw)
          if (!curNormDir) return undefined
          const peers = entries
            .filter((e) => {
              if (e.key === cur.key) return false
              if (e.s.host_id !== cur.s.host_id) return false
              if (e.row?.lost || e.row?.a.exited || e.s.standalone_exited) return false
              if (isPi(e.row?.a.agent)) return false
              return normalizeDirPath(e.row?.a.cwd ?? '') === curNormDir
            })
            .map((e) => {
              const peerRow = sharedRows?.find((r) => r.key === e.key)
              const peerTitle = peerRow?.title || e.row?.a.title || e.s.host_name
              const initialIdentity = broadcastIdentityFromBind(
                liveAgentsRef?.current.get(e.key)?.getLiveState()?.bind ?? keptConvoState(e.s.id, e.pane)?.bind,
                {
                  pane: e.pane ?? e.row?.a.pane_id,
                  terminalId: e.row?.a.terminal_id,
                  session: e.row?.a.session,
                  agent: peerRow?.program ?? e.row?.a.agent,
                },
              )
              return {
                key: e.key,
                title: peerTitle,
                program: e.row?.a.agent,
                onDeliver: async (text: string) => {
                  const outcome = await onSendPeer(e.key, text, initialIdentity)
                  if (outcome.ok) {
                    toast(t(outcome.status === 'queued' ? 'gch.review.peerQueuedToast' : 'gch.review.peerSentToast', { title: peerTitle }))
                  }
                  return outcome
                },
              }
            })
          return peers.length > 0 ? peers : undefined
        })(),
        onNewReviewAgent: (() => {
          const curDirRaw = cur.row?.a.cwd || agent?.cwd || ''
          if (!curDirRaw) return undefined
          return (text: string) => {
            askNewAgent({
              hostId: cur.s.host_id,
              hostName: cur.s.host_name,
              dir: curDirRaw,
              initialDraft: text,
              skipCurrentDir: true,
            })
          }
        })(),
        disabledReason: pi ? t('convo.piReadOnly') : blocked,
        sending,
      }}
    />
    {viewing && active && (
      <LazyDialogSlot
        reset={PictureDialog.reset}
        onError={(err) => {
          toast(errorText(err), true)
          setViewing(null)
        }}
      >
        <PictureDialog
          sid={sid}
          path={viewing}
          group={viewSet && viewSet.includes(viewing) ? viewSet : undefined}
          onGo={setViewing}
          onClose={() => setViewing(null)}
          onReveal={() => {
            setViewing(null)
            setFilesAt(viewing)
          }}
        />
      </LazyDialogSlot>
    )}
    {reading && active && (
      <LazyDialogSlot
        reset={TextPreview.reset}
        onError={(err) => {
          toast(errorText(err), true)
          setReading(null)
        }}
      >
        <TextPreview
          sid={sid}
          path={reading}
          tail={readingEnd}
          lines={readingAt}
          onClose={() => setReading(null)}
          onReveal={() => {
            setReading(null)
            setFilesAt(reading)
          }}
          onQuoteSelection={quoteSelection}
        />
      </LazyDialogSlot>
    )}
    {filesAt && active && (
      <LazyDialogSlot
        reset={FilesDialog.reset}
        onError={(err) => {
          toast(errorText(err), true)
          setFilesAt(null)
        }}
      >
        <FilesDialog
          sessionId={sid}
          start={filesIn ? filesAt : null}
          reveal={filesIn ? undefined : filesAt}
          insertTarget="composer"
          onPath={() => {}}
          onInsert={(p) => {
            setFilesAt(null)
            insertPath(p)
          }}
          onQuoteSelection={quoteSelection}
          onClose={() => setFilesAt(null)}
        />
      </LazyDialogSlot>
    )}
    {forking && (
      <LazyDialogSlot
        reset={ForkDialog.reset}
        onError={(err) => {
          toast(errorText(err), true)
          setForking(null)
        }}
      >
        <ForkDialog
          sessionId={forking.s.id}
          hostId={forking.s.host_id}
          kind={forking.kind}
          source={forking.source}
          at={forking.at}
          rewind={forking.rewind}
          rewindNow={forking.rewind ? () => (convo.bind?.session === forking.source ? codexRewindOf(forking.rewind!.at) : undefined) : undefined}
          dir={forking.dir}
          name={forking.name}
          check={forking.at ? undefined : stillAtRest(forking.key)}
          onDone={(pane, first, opened, rewound, named, rw, rewoundCleared) => {
            const f = forking
            setForking(null)
            onStarted(opened ?? f.s, pane, first, undefined, {
              kind: f.kind,
              dir: f.dir,
              originFocusedKey: f.key,
              originOnPhoneList: false,
            })
            // (As counted when it was sent, not when the dialog opened — review fork5-3.)
            const sent = rw ?? f.rewind
            for (const notice of resolveCodexForkToasts({
              kind: f.kind,
              rewindRequested: !!sent,
              rewindAlike: sent?.alike,
              rewindClear: sent?.clear,
              rewound,
              rewoundCleared,
              named,
            })) {
              toast(t(notice.key), notice.error)
            }
          }}
          onViewList={() => {
            setForking(null)
            onViewList?.()
          }}
          onClose={() => setForking(null)}
        />
      </LazyDialogSlot>
    )}
    {rewinding && (
      <LazyDialogSlot
        reset={RewindDialog.reset}
        onError={(err) => {
          toast(errorText(err), true)
          setRewinding(null)
        }}
      >
        <RewindDialog
          target={rewinding}
          hasDraft={shouldWarnRewindDraft(rewinding.draftKey === draftKey ? (composerRef.current ? composerRef.current.getLatestDraft() : getDraft(rewinding.draftKey)) : getDraft(rewinding.draftKey), rewinding.text)}
          onRefresh={() => convo.refresh()}
          onDone={(text, warning, restoredFiles, images, missingImages, origin) => {
            const accountAtRewind = rewinding.account
            if (authGen() !== accountAtRewind) return
            onInteract?.()
            const key = origin.draftKey
            const imgBatch = (images ?? [])
              .map((p) => {
                const quoted = shellPath(p)
                return quoted ? { path: p, quoted } : null
              })
              .filter((x): x is { path: string; quoted: string } => x !== null)
            const labels = attachHostImages(imgBatch, origin.hostId)
            const restoredDraft = composeRewindDraft(text, labels)
            const liveDraft = getDraft(key)
            const prevDraft = stashRewindDraft(liveDraft, restoredDraft)
            setRewinding(null)
            keepDraft(key, restoredDraft)
            if (draftKeyNow.current === key) {
              composerRef.current?.clearHistoryOverlay()
              composerRef.current?.focusAtEnd()
            }
            convo.refresh()
            const restore =
              prevDraft !== null
                ? {
                    label: t('rewind.restoreDraft'),
                    run: () => {
                      if (authGen() !== accountAtRewind) return
                      keepDraft(key, prevDraft)
                      if (draftKeyNow.current === key) {
                        composerRef.current?.clearHistoryOverlay()
                        composerRef.current?.focusAtEnd()
                      }
                    },
                  }
                : undefined
            const missing = missingImages ?? 0
            if (warning === 'input_not_cleared') {
              toast(t('rewind.err.input_not_cleared'), true)
              if (missing > 0) toast(t(missing === 1 ? 'rewind.missingImages1' : 'rewind.missingImages', { n: missing }), true)
              if (restore) toast(t('rewind.draftReplaced'), false, restore)
            } else if (missing > 0) {
              if (restoredFiles && restoredFiles > 0) {
                toast(t(restoredFiles === 1 ? 'rewind.doneCode1' : 'rewind.doneCode', { n: restoredFiles }), false, restore)
                toast(t(missing === 1 ? 'rewind.missingImages1' : 'rewind.missingImages', { n: missing }), true)
              } else {
                toast(t(missing === 1 ? 'rewind.missingImages1' : 'rewind.missingImages', { n: missing }), true, restore)
              }
            } else if (restoredFiles && restoredFiles > 0) {
              toast(t(restoredFiles === 1 ? 'rewind.doneCode1' : 'rewind.doneCode', { n: restoredFiles }), false, restore)
            } else if (restore) {
              toast(t('rewind.draftReplaced'), false, restore)
            }
          }}
          onClose={() => setRewinding(null)}
        />
      </LazyDialogSlot>
    )}
    {renaming && (
      <LazyDialogSlot
        reset={RenameDialog.reset}
        onError={(err) => {
          toast(errorText(err), true)
          setRenaming(null)
        }}
      >
        <RenameDialog target={renaming} onClose={() => setRenaming(null)} />
      </LazyDialogSlot>
    )}
    {linking &&
      ((child) =>
        child && (
          <LazyDialogSlot
            reset={LinkParentDialog.reset}
            onError={(err) => {
              toast(errorText(err), true)
              setLinking(null)
            }}
          >
            <LinkParentDialog
              sessionId={linking.s.id}
              child={child}
              parents={linkParentsOf(linking)}
              onClose={() => setLinking(null)}
              onLinked={(p) => {
                toast(t('convo.lineage.linked', { name: p.title }))
                readSessionsNow()
              }}
            />
          </LazyDialogSlot>
        ))(linkPaneOf(linking))}
    {portsOpen && active && (
      <LazyDialogSlot
        reset={PortsDialog.reset}
        onError={(err) => {
          toast(errorText(err), true)
          setPortsOpen(false)
        }}
      >
        <PortsDialog hostId={cur.s.host_id} onClose={() => setPortsOpen(false)} />
      </LazyDialogSlot>
    )}
    {shareOpen && active && (
      <LazyDialogSlot
        reset={ShareDialog.reset}
        onError={(err) => {
          toast(errorText(err), true)
          setShareOpen(false)
        }}
      >
        <ShareDialog sessionId={sid} onClose={() => setShareOpen(false)} />
      </LazyDialogSlot>
    )}
    {code.dialog}
    {op && (
      <LazyDialogSlot
        reset={SessionOpDialog.reset}
        onError={(err) => {
          toast(errorText(err), true)
          setOp(null)
        }}
      >
        <SessionOpDialog op={op.op} name={convoTitle} codex={op.bind.agent === 'codex'} onSend={(text) => runOp(op.bind, text)} onClose={() => setOp(null)} onShowTerminal={openTerminal} />
      </LazyDialogSlot>
    )}
    {closing?.row && (
      <Confirm
        title={closing.key === cur.key ? t('agents.closeTitle') : t('agents.closeTitleNamed', { name: rows.find((r) => r.key === closing.key)?.title ?? '' })}
        body={t((closing.key === cur.key ? working : (entries.find((e) => e.key === closing.key)?.row ?? closing.row).status === 'working') ? 'agents.closeBodyWorking' : 'agents.closeBody')}
        confirm={t('agents.closeConfirm')}
        danger
        onConfirm={async () => {
          try {
            await api('POST', `/api/sessions/${closing.s.id}/herdr`, { action: 'close_pane', target: closing.row!.a.pane_id })
          } catch (e) {
            throw closeAgentError(e)
          }
          onClosed(closing.key)
        }}
        onClose={() => setClosing(null)}
      />
    )}
    {stoppingFleet && stoppingFleet.length > 0 && (
      <Confirm
        title={t('convo.fleet.stopAllTitle')}
        body={t('convo.fleet.stopAllConfirm', { n: stoppingFleet.length })}
        confirm={t('convo.stop')}
        danger
        onConfirm={async () => {
          const targets = stoppingFleet
          const results = await Promise.allSettled(
            targets.map((e) =>
              api('POST', `/api/sessions/${encodeURIComponent(e.s.id)}/herdr`, {
                action: 'interrupt_pane',
                target: e.row!.a.pane_id,
              }),
            ),
          )
          const ok = results.filter((r) => r.status === 'fulfilled').length
          toast(t('convo.fleet.stopped', { ok, total: targets.length }), ok === 0)
          readSessionsNow()
        }}
        onClose={() => setStoppingFleet(null)}
      />
    )}
    </div>
  )
}

interface ComposerBoxProps {
  controllerRef: React.RefObject<ComposerController | null>
  sid: string
  hostId: number
  hostName?: string
  envCwd?: string
  gitBranch?: string
  curKey: string
  curPane?: string
  boundPane?: string
  tabId?: string
  baseKey: string
  draftKey: string
  suppressBackupDraft?: string
  bindKey: string
  userId: number | null | undefined
  completionAgent: string
  completionPane?: string
  cwd?: string
  active: boolean
  kActive: boolean
  herdr: boolean
  isAcp?: boolean
  pi: boolean
  codex: boolean
  agy: boolean
  notClaude: boolean
  working: boolean
  agentStatus?: AgentStatus
  waits: boolean
  answered: boolean
  askHides: boolean
  exitedEmptyHides?: boolean
  panelOpen: boolean
  composerDisabled: boolean
  composerBlock: ReturnType<typeof resolveComposerBlockState>
  blocked: string | null
  blockedBannerActions: ReturnType<typeof resolveBlockedBannerActions>
  shutting: boolean
  standaloneExited: boolean
  onReviveExited?: () => void
  revivingExited?: boolean
  canPress: boolean
  sending: boolean
  sentAt: number
  interruptDisabled: boolean
  stopNote?: string
  steers: boolean
  to: string
  suggestion: string | null
  hasQueuedMine: boolean
  canHostHistory: boolean
  hostHistoryOpen: boolean
  isTouch: boolean
  composerEnter: string
  enterKey: string
  modEnter: string
  sendKey: string
  sendNowKey: string
  sessionHistory: readonly string[]
  claudeCard: ReturnType<typeof useClaudeCard>
  hideClaudeCard: boolean
  convoBindAgent?: string
  pressBody: () => { pane: string; pid: number; start: number; session: string }
  showDraftCard: boolean
  showSurveyCard: boolean
  showTrustCard: boolean
  activeBlocker: TerminalBlockerState | null
  draftActionBusy: '' | 'send' | 'clear' | 'clear_and_send'
  draftCardError: string
  showInlineLive: boolean
  showBlockerTerminal: boolean
  onInteract?: () => void
  onToast: (msg: string, err?: boolean, action?: ToastAction) => void
  onSend: (rawText: string, queue?: true) => void
  onPress: (what: 'stop' | 'now') => void
  onOpenTerminal: () => void
  onOpenInlineTermView?: () => boolean
  onCloseDialog: () => void
  onSetBlockerMode: (mode: 'draft_card' | 'survey_card' | 'trust_card' | 'terminal') => void
  onOpenLive: () => void
  onCloseInlineLive: () => void
  onDismissBlocker: () => void
  onPanelSettled: () => void
  onLiveSettled: () => void
  onBlockerScreenObs: (b?: ScreenBlocker | null) => void
  onActOnDraft: (action: 'send' | 'clear') => void
  onClearDraftAndSend: () => void
  onDismissAgySurvey: (choice?: AgySurveyChoice) => Promise<void>
  onSubmitAgyTrust: (action: 'trust' | 'exit') => Promise<void>
  onHostHistoryOpenChange: (open: boolean) => void
  onOpenAttachment: (a: { path: string; image: boolean }) => void
  onInsertFilePath?: (path: string) => void
  onDictationActiveChange?: (active: boolean) => void
  onUploadingChange?: (tabId: string, active: boolean) => void
  onHasActiveUploadChange: (hasActive: boolean) => void
  onHasHistoryOnlyDraftChange: (hasHistoryOnly: boolean) => void
}

// Isolated composer subtree: owns high-frequency draft text subscription,
// history browsing, completion, voice dictation, textarea autosizing, and
// attachment upload queue so typing, IME composition, and cursor movement
// re-render ONLY ComposerBox without touching AgentChat or ConversationView.
const ComposerBox = memo(function ComposerBox(props: ComposerBoxProps) {
  const {
    controllerRef,
    sid,
    hostId,
    hostName,
    envCwd,
    gitBranch,
    curKey,
    curPane,
    boundPane,
    tabId,
    baseKey,
    draftKey,
    suppressBackupDraft,
    bindKey,
    userId,
    completionAgent,
    completionPane,
    cwd,
    active,
    kActive,
    herdr,
    isAcp,
    pi,
    codex,
    agy,
    notClaude,
    working,
    agentStatus,
    waits,
    answered,
    askHides,
    exitedEmptyHides,
    panelOpen,
    composerDisabled,
    composerBlock,
    blocked,
    blockedBannerActions,
    shutting,
    standaloneExited,
    onReviveExited,
    revivingExited,
    canPress,
    sending,
    sentAt,
    interruptDisabled,
    stopNote,
    steers,
    to,
    suggestion,
    hasQueuedMine,
    canHostHistory,
    hostHistoryOpen,
    isTouch,
    composerEnter,
    enterKey,
    modEnter,
    sendKey,
    sendNowKey,
    sessionHistory,
    claudeCard,
    hideClaudeCard,
    convoBindAgent,
    pressBody,
    showDraftCard,
    showSurveyCard,
    showTrustCard,
    activeBlocker,
    draftActionBusy,
    draftCardError,
    showInlineLive,
    showBlockerTerminal,
    onInteract,
    onToast,
    onSend,
    onPress,
    onOpenTerminal,
    onOpenInlineTermView,
    onCloseDialog,
    onSetBlockerMode,
    onOpenLive,
    onCloseInlineLive,
    onDismissBlocker,
    onPanelSettled,
    onLiveSettled,
    onBlockerScreenObs,
    onActOnDraft,
    onClearDraftAndSend,
    onDismissAgySurvey,
    onSubmitAgyTrust,
    onHostHistoryOpenChange,
    onOpenAttachment,
    onInsertFilePath,
    onDictationActiveChange,
    onUploadingChange,
    onHasActiveUploadChange,
    onHasHistoryOnlyDraftChange,
  } = props

  const composerHidden = useContext(ComposerHiddenCtx)
  const hasEnvSlot = useContext(ComposerEnvSlotOf) !== null
  const composerHiddenNow = useRef(composerHidden)
  composerHiddenNow.current = composerHidden
  const activeNow = useRef(active)
  activeNow.current = active
  const sidRef = useRef(sid)
  sidRef.current = sid
  const hostIdRef = useRef(hostId)
  hostIdRef.current = hostId
  const onHasActiveUploadChangeRef = useRef(onHasActiveUploadChange)
  onHasActiveUploadChangeRef.current = onHasActiveUploadChange

  const draftKeyNow = useRef(draftKey)
  draftKeyNow.current = draftKey
  const mutationSeqRef = useRef(0)
  const subscribeStoredDraft = useCallback(
    (onChange: () => void) =>
      subscribeDraftKey(draftKey, () => {
        mutationSeqRef.current++
        onChange()
      }),
    [draftKey],
  )
  const getStoredDraft = useCallback(() => getDraft(draftKey), [draftKey])
  const storedDraft = useSyncExternalStore(subscribeStoredDraft, getStoredDraft, getStoredDraft)
  // Local state holds ONLY the temporary history-browsing override; normal drafts
  // live solely in drafts.ts via useSyncExternalStore so hidden <Activity> resume
  // and tmux pane-binding key switches always reflect the live snapshot.
  const [historyDraft, setHistoryDraft] = useState<{ key: string; text: string } | null>(null)
  const visibleStoredDraft = suppressBackupDraft && storedDraft === suppressBackupDraft ? '' : storedDraft
  const draft = historyDraft && historyDraft.key === draftKey ? historyDraft.text : visibleStoredDraft
  const draftNow = useRef(draft)
  draftNow.current = draft
  const hasHistoryOnlyDraft = Boolean(!storedDraft.trim() && historyDraft && historyDraft.key === draftKey && historyDraft.text.trim())
  useEffect(() => {
    onHasHistoryOnlyDraftChange(hasHistoryOnlyDraft)
  }, [hasHistoryOnlyDraft, onHasHistoryOnlyDraftChange])
  useEffect(() => {
    showDraft(draftKey, draft)
    return () => showDraft(draftKey, '')
  }, [draftKey, draft])

  const histPos = useRef<string | null>(null)
  const setDraft = useCallback((s: string) => {
    const k = draftKeyNow.current
    mutationSeqRef.current++
    histPos.current = null
    draftNow.current = s
    setHistoryDraft(null)
    keepDraft(k, s)
  }, [])
  const showSent = useCallback((h: string | null) => {
    const k = draftKeyNow.current
    mutationSeqRef.current++
    if (h === null) {
      histPos.current = null
      draftNow.current = getDraft(k)
      setHistoryDraft(null)
      return
    }
    if (histPos.current === null) keepDraft(k, getDraft(k))
    histPos.current = h
    draftNow.current = h
    setHistoryDraft({ key: k, text: h })
  }, [])

  const field = useRef<HTMLTextAreaElement>(null)
  const [fieldEl, setFieldEl] = useState<HTMLTextAreaElement | null>(null)
  const fieldRef = useCallback((el: HTMLTextAreaElement | null) => {
    field.current = el
    setFieldEl(el)
  }, [])
  const onInteractRef = useRef(onInteract)
  onInteractRef.current = onInteract
  const onToastRef = useRef(onToast)
  onToastRef.current = onToast
  const dictationProtectedRef = useRef(false)
  const syncTabProtectionRef = useRef<() => void>(() => {})
  const readLiveDraft = useCallback(() => histPos.current ?? getDraft(draftKeyNow.current), [])
  const handleDictationProtectedChange = useCallback((held: boolean) => {
    const wasHeld = dictationProtectedRef.current
    dictationProtectedRef.current = held
    if (!wasHeld && held) onInteractRef.current?.()
    syncTabProtectionRef.current()
  }, [])
  const dictation = useDictation({
    target: 'chat',
    enabled: !pi,
    shortcutsEnabled: kActive && !composerHidden,
    userId,
    draftKey,
    draft,
    readLiveDraft,
    setDraft,
    fieldRef: field,
    onBeforeInsert: () => onInteractRef.current?.(),
    onToast,
    onProtectedChange: handleDictationProtectedChange,
  })
  const dictationBusyRef = useRef(dictation.busy)
  dictationBusyRef.current = dictation.busy
  const dictationShown =
    dictation.state.phase !== 'idle' || !!dictation.state.inserted || !!dictation.state.hintKey
  useEffect(() => {
    onDictationActiveChange?.(dictationShown)
    return () => onDictationActiveChange?.(false)
  }, [dictationShown, onDictationActiveChange])
  const [fileDragOver, setFileDragOver] = useState(false)
  const [copiedCwd, setCopiedCwd] = useState(false)
  const copiedCwdTimer = useRef<number | null>(null)
  useEffect(() => {
    return () => {
      if (copiedCwdTimer.current !== null) window.clearTimeout(copiedCwdTimer.current)
    }
  }, [])
  const shortCwd = useMemo(() => {
    if (!envCwd) return ''
    const cleaned = envCwd.replace(/\/+$/, '') || '/'
    const homeMatch = /^\/(?:home|Users)\/[^/]+(\/.*)?$/.exec(cleaned)
    const display = homeMatch ? '~' + (homeMatch[1] ?? '') : cleaned
    const parts = display.split('/').filter(Boolean)
    if (parts.length <= 3) return display
    return (display.startsWith('~') ? '~/…/' : '…/') + parts.slice(-2).join('/')
  }, [envCwd])
  const copyCwdNow = () => {
    if (!envCwd) return
    void copyText(envCwd).then((ok) => {
      if (!ok) return
      setCopiedCwd(true)
      if (copiedCwdTimer.current !== null) window.clearTimeout(copiedCwdTimer.current)
      copiedCwdTimer.current = window.setTimeout(() => {
        copiedCwdTimer.current = null
        setCopiedCwd(false)
      }, 2000)
    })
  }
  const putBack = (h: string) => {
    if (dictation.busy) return onToast(t('speech.waitFinish'), true)
    showSent(h)
    requestAnimationFrame(() => {
      const el = field.current
      if (!el) return
      el.focus()
      el.selectionStart = el.selectionEnd = h.length
    })
  }
  const completion = useCompletion({ sessionId: sid, field, draft, setDraft, agent: completionAgent, pane: completionPane })

  // The commands button: a "/" put where a command goes, for the list that opens on one (the
  // same as typed: typing on narrows it). With words in the box it goes in front of them, the
  // command they are then for; given up (pressed again, Escape, the box left) that "/" goes.
  const slashPut = useRef(false)
  const takeSlash = () => {
    const left = slashPut.current ? unslash(draft) : null
    slashPut.current = false
    if (left === null) return false
    setDraft(left)
    requestAnimationFrame(() => field.current?.setSelectionRange(left.length, left.length))
    return true
  }
  const pressCommands = () => {
    const el = field.current
    if (!el) return
    const inIt = document.activeElement === el
    el.focus() // (now, in the press: a phone opens its keyboard only from one)
    if (inIt && draft === '/') {
      slashPut.current = false
      return setDraft('')
    }
    if (inIt && takeSlash()) return
    // (A command already there: its word, to change it. A path is not one.)
    const word = /^\s*\/[^\s/]*(?=\s|$)/.exec(draft)
    if (!word) {
      setDraft(draft ? '/ ' + draft : '/')
      slashPut.current = true
    }
    const caret = word ? word[0].length : 1
    requestAnimationFrame(() => {
      el.setSelectionRange(caret, caret)
      completion.update()
    })
  }

  // (A panel shut, its screen having had the keys: the box has them again; not
  // where the focus has gone somewhere since.)
  const panelWas = useRef(false)
  useEffect(() => {
    if (panelWas.current && !panelOpen && !composerHidden && hasKeyboardPointer() && (document.activeElement === document.body || !document.activeElement)) field.current?.focus({ preventScroll: true })
    panelWas.current = panelOpen
  }, [panelOpen, composerHidden])
  // (Another agent picked with the keyboard, or the page back in front: its
  // box takes the keys, as the terminal's does. Not from a dialog over it.)
  useEffect(() => {
    if (!kActive || composerHidden || !hasKeyboardPointer()) return
    const frame = requestAnimationFrame(() => {
      const at = document.activeElement
      if ((!at || at === document.body) && !modalShown()) field.current?.focus()
    })
    return () => cancelAnimationFrame(frame)
  }, [kActive, composerHidden])

  // (From what finishes later — a file gone up, behind or not —: the box as it is now, not as it was when it began — review 8.)
  const insertNow = useRef<{ key: string; insert: (text: string) => void } | null>(null)
  const insert = (text: string) => {
    const el = field.current
    const canUseField = !!el && !composerHiddenNow.current && activeNow.current
    // (No box — its tab behind or inline terminal in front —: the draft as kept, not as last drawn — one gone through history then shown — review 10.)
    const d = canUseField ? el.value : getDraft(draftKeyNow.current)
    // (Where the person is typing; else — a file come up after a tap elsewhere, a retry — at its end.)
    const typing = canUseField && document.activeElement === el
    const a = typing ? el.selectionStart : d.length
    const b = typing ? el.selectionEnd : a
    setDraft(d.slice(0, a) + text + d.slice(b))
    requestAnimationFrame(() => {
      const f = field.current
      if (!f || composerHiddenNow.current || !activeNow.current) return
      // (Not taken from where the person went meanwhile, an answer's box say: only from the composer, or nowhere.)
      const at = document.activeElement
      if (at && at !== document.body && !f.closest('.composer')?.contains(at)) return
      f.focus()
      f.setSelectionRange(a + text.length, a + text.length)
    })
  }
  useLayoutEffect(() => void (insertNow.current = { key: draftKey, insert }))

  // Files (picked, pasted, dropped) go up to the host one at a time, each
  // path then put in the draft for the agent to read.
  type UploadItem = Going & { file: File; forKey: string; abort?: AbortController }
  const [ups, setUpsRaw] = useState<UploadItem[]>([])
  const upsRef = useRef<UploadItem[]>(ups)
  const tabIdRef = useRef(tabId)
  const onUploadingChangeRef = useRef(onUploadingChange)
  onUploadingChangeRef.current = onUploadingChange
  const composerAlive = useRef(true)
  const upAbort = useRef<AbortController | null>(null)
  const isTabProtected = useCallback(
    () =>
      composerAlive.current &&
      (upsRef.current.some((u) => u.state === 'wait' || u.state === 'going') || dictationProtectedRef.current),
    [],
  )
  syncTabProtectionRef.current = () => {
    const tid = tabIdRef.current
    if (!tid) return
    const held = isTabProtected()
    if (held) onUploadingChangeRef.current?.(tid, true)
    queueMicrotask(() => {
      onUploadingChangeRef.current?.(tid, isTabProtected())
    })
  }
  const setUps = useCallback((nextOrFn: UploadItem[] | ((prev: UploadItem[]) => UploadItem[])) => {
    // Compute against upsRef synchronously so multi-file queue progression
    // keeps advancing even while React defers state updaters under <Activity mode="hidden">.
    const next = typeof nextOrFn === 'function' ? nextOrFn(upsRef.current) : nextOrFn
    upsRef.current = next
    setUpsRaw(next)
    const hasActive = next.some((u) => u.state === 'wait' || u.state === 'going')
    onHasActiveUploadChangeRef.current(hasActive)
    syncTabProtectionRef.current()
  }, [])
  useEffect(() => {
    const prevTid = tabIdRef.current
    tabIdRef.current = tabId
    if (prevTid && prevTid !== tabId) {
      onUploadingChangeRef.current?.(prevTid, false)
    }
    if (tabId) {
      onUploadingChangeRef.current?.(tabId, isTabProtected())
    }
  }, [tabId, isTabProtected])
  const up = ups.find((u) => u.state !== 'failed') ?? null // (still to go up: sending waits)
  const upN = useRef(0)
  const fileRef = useRef<HTMLInputElement>(null)
  const kept = useWhenGone()
  const offTransferRef = useRef<(() => void) | null>(null)
  useEffect(() => {
    composerAlive.current = true
    kept.back()
    if (!offTransferRef.current) {
      offTransferRef.current = registerReloadBlocker('transfer', () => upsRef.current.some((u) => u.state === 'wait' || u.state === 'going'))
    }
    // (Sent to a tab behind: what is going goes on up, the next after it — review 7; let go from there, stopped.)
    return () =>
      kept.gone(() => {
        composerAlive.current = false
        upAbort.current?.abort()
        upsRef.current = []
        if (tabIdRef.current) onUploadingChangeRef.current?.(tabIdRef.current, false)
        offTransferRef.current?.()
        offTransferRef.current = null
      })
  }, [kept])
  const lastKey = useRef(draftKey)
  const lastBaseKey = useRef(baseKey)
  const lastSid = useRef(sid)
  const lastPane = useRef(curPane)
  const lastBoundPane = useRef(boundPane)
  // Run in useLayoutEffect (same commit phase as `insertNow.current`) so `lastKey`,
  // `upsRef` `forKey` migration, `insertNow`, and `migrateDraftOnKeyChange` stay
  // strictly atomic and an upload resolving in a microtask right after commit can
  // never drop its attachment path.
  useLayoutEffect(() => {
    const was = lastKey.current
    const wasBase = lastBaseKey.current
    const wasSid = lastSid.current
    const wasPane = lastPane.current
    const wasBoundPane = lastBoundPane.current
    lastBaseKey.current = baseKey
    lastSid.current = sid
    lastPane.current = curPane
    lastBoundPane.current = boundPane
    if (was === draftKey) return
    lastKey.current = draftKey
    mutationSeqRef.current++
    histPos.current = null
    setHistoryDraft(null)
    const hadSlash = slashPut.current
    slashPut.current = false
    const allowBaseKeyUpgrade = canUpgradePaneLessDraftKey({
      prevSid: wasSid,
      nextSid: sid,
      prevPane: wasPane,
      nextPane: curPane,
      prevBoundPane: wasBoundPane,
    })
    const migrateUploads =
      allowBaseKeyUpgrade ||
      (wasSid === sid && wasBase === baseKey && was === wasBase && draftKey !== baseKey)
    if (migrateUploads) {
      // Same mounted agent upgraded from pane-less -> concrete pane (convoCarry) or
      // resolved its initial bind pane: preserve in-flight uploads and re-home `forKey`.
      setUps((l) => (l.length ? l.map((x) => (x.forKey === was || x.forKey === wasBase ? { ...x, forKey: draftKey } : x)) : l))
    } else {
      upAbort.current?.abort() // (what goes up has its path for the agent before)
      setUps([])
    }
    // (Its pane first known: what was typed before was for it.)
    migrateDraftOnKeyChange({
      prevKey: was,
      nextKey: draftKey,
      baseKey,
      prevBaseKey: wasBase,
      allowBaseKeyUpgrade,
      read: getDraft,
      write: keepDraft,
      clearSlash: unslash,
      hadSlashPut: hadSlash,
    })
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [draftKey, baseKey, sid, curPane, boundPane])
  useEffect(
    () => () => {
      // (Another agent shown: drop only the history browsing overlay; stored
      // drafts live in drafts.ts and resume automatically via useSyncExternalStore.)
      if (histPos.current !== null) setHistoryDraft(null)
      histPos.current = null
    },
    [],
  )
  // Imperative upload queue pump so queued files #2..N keep advancing even while
  // React defers useEffect under <Activity mode="hidden"> or inline terminal view.
  const pumpUploadsRef = useRef<() => void>(() => {})
  pumpUploadsRef.current = () => {
    if (!composerAlive.current) return
    const curUps = upsRef.current
    if (curUps.some((u) => u.state === 'going')) return
    const u = curUps.find((x) => x.state === 'wait')
    if (!u) return
    if (lastKey.current !== u.forKey) {
      setUps((l) => l.filter((x) => x.forKey === lastKey.current))
      queueMicrotask(() => pumpUploadsRef.current())
      return
    }
    const abort = new AbortController()
    upAbort.current = abort
    const mine = (f: (x: UploadItem) => UploadItem | null) => setUps((l) => l.flatMap((x) => (x.id === u.id ? (f(x) ?? []) : [x])))
    mine((x) => ({ ...x, state: 'going', p: 0, error: undefined, abort }))
    const uploadSid = sidRef.current
    const uploadHostId = hostIdRef.current
    uploadFile(uploadSid, u.file, (p) => mine((x) => ({ ...x, p })), abort.signal).then(
      (r) => {
        if (!composerAlive.current) return
        const effectiveForKey = upsRef.current.find((x) => x.id === u.id)?.forKey ?? u.forKey
        mine(() => null)
        seedPictureBlob(uploadSid, r.path, u.file)
        if (uploadHostId > 0) seedPictureBlob(hostPicKey(uploadHostId), r.path, u.file)
        const quoted = r.prefix === '@' ? geminiPath(r.path) : shellPath(r.path)
        if (lastKey.current === effectiveForKey) {
          // (In the draft as a label, a chip over the box; sent as the path.)
          const into = insertNow.current
          if (into && into.key === effectiveForKey) {
            if (quoted) into.insert(attach(u.file, r.path, quoted, uploadHostId) + ' ')
            else onToastRef.current(r.path)
          }
        }
        queueMicrotask(() => pumpUploadsRef.current())
      },
      (e) => {
        if (!composerAlive.current) return
        if (e instanceof ApiError && e.code === 'aborted') mine(() => null) // (taken out, or another agent shown)
        else mine((x) => ({ ...x, state: 'failed', error: errorText(e), abort: undefined }))
        queueMicrotask(() => pumpUploadsRef.current())
      },
    )
  }
  const upload = useCallback((files: File[]) => {
    if (files.length) onInteractRef.current?.()
    const forKey = draftKeyNow.current // (its path is for this agent's draft only)
    setUps((l) => [
      ...l,
      ...files.map((f) => {
        const name = f.name || 'image'
        return { id: ++upN.current, name, image: /^image\//.test(f.type) || PICTURE_PATH.test(name), size: f.size, p: 0, state: 'wait' as const, file: f, forKey }
      }),
    ])
    queueMicrotask(() => pumpUploadsRef.current())
  }, [setUps])
  useEffect(() => {
    pumpUploadsRef.current()
  }, [ups, sid, hostId])
  const retryUp = (id: number) => {
    setUps((l) => l.map((x) => (x.id === id ? { ...x, state: 'wait', p: 0, error: undefined } : x)))
    queueMicrotask(() => pumpUploadsRef.current())
  }
  const cancelUp = (id: number) => {
    setUps((l) => {
      l.find((x) => x.id === id)?.abort?.abort()
      return l.filter((x) => x.id !== id)
    })
    queueMicrotask(() => pumpUploadsRef.current())
  }

  // Expose imperative controller so AgentChat can read/update/focus drafts
  // without subscribing to high-frequency draft text.
  useImperativeHandle(
    controllerRef,
    () => ({
      getLatestDraft: () => (field.current && !composerHiddenNow.current ? field.current.value : draftNow.current),
      setDraft,
      setDraftAndFocusEnd: (text: string) => {
        setDraft(text)
        requestAnimationFrame(() => {
          const el = field.current
          if (!el || composerHiddenNow.current) return
          el.focus()
          el.selectionStart = el.selectionEnd = text.length
        })
      },
      showSent,
      clearHistoryOverlay: () => {
        mutationSeqRef.current++
        histPos.current = null
        setHistoryDraft(null)
      },
      clearEmptyHistoryOverlay: (forKey: string) => {
        setHistoryDraft((prev) => {
          if (prev && prev.key === forKey && !prev.text.trim()) {
            mutationSeqRef.current++
            return null
          }
          return prev
        })
      },
      getHistoryPos: () => histPos.current,
      focus: (opts?: FocusOptions) => {
        if (composerHiddenNow.current || hasOpenModalLayer()) return
        field.current?.focus(opts)
      },
      focusAt: (pos: number, expectedKey?: string) => {
        requestAnimationFrame(() => {
          const el = field.current
          if (!el || composerHiddenNow.current || hasOpenModalLayer() || (expectedKey !== undefined && draftKeyNow.current !== expectedKey)) return
          el.focus()
          el.selectionStart = el.selectionEnd = pos
        })
      },
      focusAtEnd: () => {
        requestAnimationFrame(() => {
          const f = field.current
          if (!f || composerHiddenNow.current || hasOpenModalLayer()) return
          f.focus()
          f.setSelectionRange(f.value.length, f.value.length)
        })
      },
      focusIfUnfocused: () => {
        if (composerHiddenNow.current || hasOpenModalLayer()) return
        const at = document.activeElement
        if (!at || at === document.body || at === field.current) field.current?.focus()
      },
      isFocused: () => !composerHiddenNow.current && document.activeElement === field.current,
      insert: (text: string) => {
        const into = insertNow.current
        if (into) into.insert(text)
        else {
          const k = draftKeyNow.current
          keepDraft(k, getDraft(k) + text)
        }
      },
      uploadFiles: upload,
      hasActiveUpload: () => upsRef.current.some((u) => u.state !== 'failed'),
      isDictationBusy: () => dictationBusyRef.current,
      getDraftMutationSeq: () => mutationSeqRef.current,
    }),
    [setDraft, showSent, upload],
  )

  // Going through what was sent in this session (Up at the box's start, Down at its end).
  const historyStep = (dir: -1 | 1): boolean => {
    if (dictation.busy) return false
    const res = stepComposerHistory({
      history: sessionHistory,
      currentPos: histPos.current,
      stashedDraft: getDraft(draftKey),
      dir,
    })
    if (!res.handled) return false
    if (!res.changed) return true
    showSent(res.nextPos)
    requestAnimationFrame(() => {
      const el = field.current
      if (el) el.selectionStart = el.selectionEnd = res.caret
    })
    return true
  }
  const takeSuggestion = () => {
    if (!suggestion) return
    onInteract?.()
    const s = suggestion
    setDraft(s)
    requestAnimationFrame(() => {
      const el = field.current
      if (!el) return
      el.focus()
      el.selectionStart = el.selectionEnd = s.length
    })
  }
  // (Not its name: said by the bar above and its tab — the person's ask of 11-25, doc UI item 16.)
  const fieldW = useWidth(fieldEl)
  // (With a keyboard and room for it, the keys of what its two buttons did — gone there: T3 Code's way, the person's ask of 11-23.)
  const keysSaid = !steers && fieldW >= 480 && matchMedia(KEYED_COMPOSER).matches // (as the buttons go: the same query — a touch laptop used with its trackpad too)
  const placeholder = suggestion ?? (to ? t(steers ? 'convo.toPlaceholderSteer' : keysSaid ? 'convo.toPlaceholderKeys' : 'convo.toPlaceholder') : t('term.composerPlaceholder'))
  useComposerFit(field, draft, placeholder, !!fieldEl && !composerHidden)

  const hasComposerText = Boolean(draft.trim() && !up)
  const stopPlacement = resolveComposerStopPlacement({
    pi,
    canPress,
    askHides,
    sending,
    sentAt,
    hasDraft: !!draft.trim(),
    hasUpload: !!up,
  })
  const send = (queue?: true) => {
    onSend(draft, queue)
  }

  // (A question over it: the box kept to a line, its tools back when it is typed in.)
  // (The card asking is up: the box gives its room to the card — one line says why — rather than stand empty under it, as on a small phone it pushed the card's own buttons out of sight.)
  return (
    <div
      className={
        'composer' +
        (waits ? ' is-held' : '') +
        (askHides ? ' is-asked' : '') +
        (panelOpen ? ' is-paneled' : '') +
        (composerDisabled && !askHides ? ' is-disabled' : '') +
        (composerDisabled && !askHides && !draft.trim() && !up ? ' is-empty-draft' : '') +
        (exitedEmptyHides && !panelOpen && !showInlineLive ? ' is-exited-empty' : '')
      }
    >
      {hostHistoryOpen && canHostHistory && (
        <LazyDialogSlot
          reset={HostHistoryDialog.reset}
          onError={(err) => {
            onToast(errorText(err), true)
            onHostHistoryOpenChange(false)
          }}
        >
          <HostHistoryDialog
            sid={sid}
            cwd={cwd}
            agent={agy ? 'agy' : 'claude'}
            onPick={(h) => {
              onHostHistoryOpenChange(false)
              putBack(h)
            }}
            onClose={() => onHostHistoryOpenChange(false)}
          />
        </LazyDialogSlot>
      )}
      {claudeCard.card && !hideClaudeCard && (
        <CardNotice
          card={claudeCard.card}
          stale={claudeCard.stale}
          busyKey={claudeCard.busyKey}
          error={claudeCard.error}
          errorSeq={claudeCard.errorSeq}
          onPress={(key) => {
            onInteract?.()
            return claudeCard.press(key)
          }}
        />
      )}
      {completion.list}
      {/* (When the answer card replaces the composer box on empty draft, keep the compact status line above.) */}
      {blocked && askHides && !(answered && (waits || agentStatus === 'blocked')) && (
        <p className="agents-chat-why" role="status" aria-live="polite">
          {blocked}
        </p>
      )}
      {/* (Something written while it works: what will become of it, said while it is typed — the placeholder that said so is gone by then.) */}
      {!blocked && draft.trim() && agentStatus === 'working' && <p className="agents-chat-why is-note is-queue-hint">{t(steers ? 'convo.steerNote' : 'convo.queueNote')}</p>}
      {!composerHidden && panelOpen && (
        <PanelWindow
          key={bindKey}
          sid={sid}
          agent={convoBindAgent}
          active={active}
          keys={kActive}
          visible={active && !composerHidden}
          allowPty={herdr && convoBindAgent !== 'agy'}
          press={pressBody}
          onSettled={onPanelSettled}
          onInput={onInteract}
          onFull={onOpenTerminal}
          toast={onToast}
        />
      )}
      {showDraftCard && activeBlocker?.draft && (
        <LazyDialogSlot reset={DraftCard.reset} fallback={null}>
          <DraftCard
            draft={activeBlocker.draft}
            busy={draftActionBusy}
            error={draftCardError}
            hasComposerText={hasComposerText}
            onClearAndSend={onClearDraftAndSend}
            onSend={() => onActOnDraft('send')}
            onClear={() => onActOnDraft('clear')}
            onTerminal={() => {
              if (convoBindAgent === 'agy' && herdr && onOpenInlineTermView?.()) return
              onSetBlockerMode('terminal')
            }}
            onClose={onDismissBlocker}
          />
        </LazyDialogSlot>
      )}
      {showSurveyCard && activeBlocker?.surveyDigest && (
        <AgyProactiveFeedbackCard
          surveyDigest={activeBlocker.surveyDigest}
          onSubmitChoice={onDismissAgySurvey}
          onOpenTerminal={() => {
            if (convoBindAgent === 'agy' && herdr && onOpenInlineTermView?.()) return
            onOpenTerminal()
          }}
          onRefresh={onLiveSettled}
          aboveComposer
        />
      )}
      {showTrustCard && activeBlocker?.workspacePath && activeBlocker?.trustDigest && (
        <AgyWorkspaceTrustCard
          agent={convoBindAgent}
          workspacePath={activeBlocker.workspacePath}
          trustDigest={activeBlocker.trustDigest}
          onSubmit={onSubmitAgyTrust}
          onOpenTerminal={() => {
            if (convoBindAgent === 'agy' && herdr && onOpenInlineTermView?.()) return
            onOpenTerminal()
          }}
          onRefresh={onLiveSettled}
          aboveComposer
        />
      )}
      {!composerHidden && showInlineLive && (
        <PanelWindow
          key={'live ' + bindKey}
          sid={sid}
          agent={convoBindAgent}
          active={active}
          keys={kActive}
          visible={active && !composerHidden}
          allowPty={herdr && convoBindAgent !== 'agy'}
          press={pressBody}
          onSettled={onLiveSettled}
          onInput={onInteract}
          toast={onToast}
          live={{
            note: showBlockerTerminal && activeBlocker ? t(liveTerminalNoteKey(activeBlocker.reason)) : undefined,
            onClose: showBlockerTerminal ? onDismissBlocker : onCloseInlineLive,
            onFull: onOpenTerminal,
            onBlocker: showBlockerTerminal ? onBlockerScreenObs : undefined,
            canNotice: true,
            letters: convoBindAgent === 'codex',
          }}
        />
      )}
      <div className="composer-speech-anchor">
        {dictationShown ? (
          <LazyDialogSlot reset={DictationBar.reset} fallback={<span className="sr-only" aria-live="polite" />}>
            <DictationBar dictation={dictation} isTouch={isTouch} floatingDesktop={!isTouch} />
          </LazyDialogSlot>
        ) : (
          <span className="sr-only" aria-live="polite" />
        )}
      </div>
      {dictation.state.phase === 'notice' && (
        <LazyDialogSlot reset={SpeechNoticeDialog.reset} fallback={null}>
          <SpeechNoticeDialog dictation={dictation} />
        </LazyDialogSlot>
      )}
      <div
        className={
          'composer-box' +
          (composerDisabled && !askHides ? ' is-disabled' : '') +
          (fileDragOver ? ' is-file-drop-target' : '')
        }
        onDragOver={(e) => {
          if (composerDisabled || !hasCorralFileDrag(e.dataTransfer)) return
          e.preventDefault()
          e.stopPropagation()
          e.dataTransfer.dropEffect = 'copy'
          if (!fileDragOver) setFileDragOver(true)
        }}
        onDragLeave={(e) => {
          if (!e.currentTarget.contains(e.relatedTarget as Node | null)) setFileDragOver(false)
        }}
        onDrop={(e) => {
          if (!hasCorralFileDrag(e.dataTransfer)) return
          e.preventDefault()
          e.stopPropagation()
          setFileDragOver(false)
          if (composerDisabled) return
          const payload = decodeCorralFileDrag(e.dataTransfer.getData(CORRAL_FILE_DRAG_MIME))
          if (!payload) return
          if (
            (payload.hostId !== undefined && hostId > 0 && payload.hostId !== hostId) ||
            (payload.hostId === undefined && payload.sessionId !== sid)
          ) {
            onToast(t('files.dragCrossHostErr'), true)
            return
          }
          const cleanCwd = (cwd ?? '').replace(/\/+$/, '')
          const pathToInsert =
            cleanCwd && payload.fullPath.startsWith(cleanCwd + '/')
              ? payload.fullPath.slice(cleanCwd.length + 1)
              : payload.fullPath
          onInteract?.()
          onInsertFilePath?.(pathToInsert)
        }}
      >
        {blocked && !askHides && !(showInlineLive && showBlockerTerminal) && (
          <div className={'composer-blocked-bar is-' + (composerBlock.tone ?? 'waiting')} role="status" aria-live="polite">
            <span className={'composer-blocked-dot' + (composerBlock.tone === 'progress' ? ' is-pulse' : '')} aria-hidden="true" />
            <span className="composer-blocked-text">{blocked}</span>
            {blockedBannerActions.showCloseMenu && (
              <button type="button" className="btn btn-ghost btn-sm composer-blocked-act" disabled={shutting} onClick={onCloseDialog}>
                {t(closeMenuButtonLabelKey(activeBlocker?.reason))}
              </button>
            )}
            {blockedBannerActions.dismissedAction && (
              <button
                type="button"
                className="btn btn-ghost btn-sm composer-blocked-act"
                onClick={() => onSetBlockerMode(blockedBannerActions.dismissedAction!.targetMode)}
              >
                {t(blockedBannerActions.dismissedAction.labelKey)}
              </button>
            )}
            {blockedBannerActions.reloginInlineAction && (
              <button type="button" className="btn btn-ghost btn-sm composer-blocked-act" onClick={onOpenLive}>
                {t('agents.blockedAction.auth')}
              </button>
            )}
            {composerBlock.reasonCode === 'exited' && onReviveExited && (
              <button
                type="button"
                className="btn btn-primary btn-sm composer-blocked-act"
                disabled={revivingExited}
                onClick={onReviveExited}
              >
                {t(revivingExited ? 'agents.reviving' : 'agents.revive')}
              </button>
            )}
            {composerBlock.showTerminalAction && !standaloneExited && (
              <button type="button" className="btn btn-ghost btn-sm composer-blocked-act" onClick={onOpenTerminal}>
                {t(isAcp ? 'convo.convertToTerminalAndOpen' : 'convo.openTerminal')}
              </button>
            )}
          </div>
        )}
        <AttachStrip
          draft={draft}
          sid={sid}
          host={hostId}
          onRemove={(l) => setDraft(takeOut(draft, l))}
          onOpen={onOpenAttachment}
          going={ups}
          onRetry={retryUp}
          onCancel={cancelUp}
        />
        <textarea
          ref={fieldRef}
          className="composer-input"
          value={draft}
          disabled={composerDisabled}
          aria-label={t('term.composer')}
          autoCapitalize="off"
          autoCorrect="off"
          spellCheck={false}
          placeholder={composerDisabled ? '' : placeholder}
          rows={1}
          onChange={(e) => {
            setDraft(e.target.value)
            if (e.target.value.trim()) onInteract?.()
          }} // (an entry edited is a draft of its own)
          onSelect={() => completion.update()}
          {...completion.field}
          onBlur={() => {
            takeSlash()
            setTimeout(completion.update)
          }}
          onPaste={(e) => {
            const files = [...(e.clipboardData?.files ?? [])]
            if (files.length > 0) {
              e.preventDefault()
              void upload(files)
              return
            }
            // A long paste goes in as a label, as in the terminal's composer; it is sent as the text.
            // Any rich-text separators or disallowed control characters are silently normalized here.
            const raw = e.clipboardData?.getData('text/plain') ?? ''
            const text = normalizeSendText(raw)
            // (One holding a file's label is not folded: the label stays one, its chip shown.)
            const fold = (text.split('\n').length > PASTE_LINES || text.length > PASTE_CHARS) && !attachedIn(text).length
            if (!fold && !needsPasteNormalize(raw)) return
            e.preventDefault()
            const el = e.currentTarget
            const inserted = fold ? keepPaste(text, (n) => t('term.pasteLabel', { n, lines: text.split('\n').length })) : text
            const s = el.selectionStart
            const next = draft.slice(0, s) + inserted + draft.slice(el.selectionEnd)
            setDraft(next)
            if (next.trim()) onInteract?.()
            requestAnimationFrame(() => field.current?.setSelectionRange(s + inserted.length, s + inserted.length))
          }}
          onKeyDown={(e) => {
            if (e.nativeEvent.isComposing || e.keyCode === 229) return
            if (dictation.visible && isDictationShortcut(e)) {
              e.preventDefault()
              dictation.toggle()
              return
            }
            if (e.key === 'Escape' && dictation.handleEscape()) {
              e.preventDefault()
              return
            }
            if (e.key === 'Tab' && !e.shiftKey && !e.altKey && !e.metaKey && !e.ctrlKey && !draft && suggestion) {
              e.preventDefault()
              takeSuggestion()
              return
            }
            if (e.key === 'Escape' && completion.open && takeSlash()) {
              e.preventDefault()
              return
            }
            if (completion.onKey(e)) return
            // (Escape stops it, as in its terminal: from an empty box only, where it has no words to
            // take back, and no panel over the page is what it would be meant for.)
            // (A key held: for what it first closed, not on to stopping it.)
            if (e.key === 'Escape' && !e.repeat && !e.shiftKey && !e.altKey && !e.metaKey && !e.ctrlKey && stopPlacement.escStops && !firstShown(ESC_HELD)) {
              e.preventDefault()
              onPress('stop')
              return
            }
            const el = e.currentTarget
            const dir = composerHistoryKeyDirection(
              {
                key: e.key,
                shiftKey: e.shiftKey,
                altKey: e.altKey,
                metaKey: e.metaKey,
                ctrlKey: e.ctrlKey,
                isComposing: e.nativeEvent.isComposing,
                keyCode: e.keyCode,
                selectionStart: el.selectionStart,
                selectionEnd: el.selectionEnd,
                valueLength: el.value.length,
              },
              dictation.busy,
            )
            if (dir !== 0 && historyStep(dir)) {
              e.preventDefault()
            } else {
              const act = composerEnterAction({
                key: e.key,
                code: e.code,
                ctrlKey: e.ctrlKey,
                metaKey: e.metaKey,
                shiftKey: e.shiftKey,
                altKey: e.altKey,
                isMac,
                hasKeyboard: hasKeyboardPointer(),
                composerEnter,
                agent: !notClaude ? 'claude' : agy ? 'agy' : 'other',
                working,
                hasDraft: !!draft.trim(),
                hasUpload: !!up,
                hasQueuedMine,
              })
              if (act === 'send') {
                e.preventDefault()
                send()
              } else if (act === 'sendNow') {
                e.preventDefault()
                send(true)
              } else if (act === 'sendNowQueued') {
                e.preventDefault()
                if (canPress) onPress('now')
              }
            }
          }}
        />
        <div className="composer-tools">
          {/* (A phone / narrow pane: upload and commands under one "+", its menu a sheet of large rows.) */}
          <span className="composer-plus">
            <Menu
              label={t('composer.more')}
              items={() => [
                { label: t('term.upload'), icon: <Paperclip size={16} />, onSelect: () => fileRef.current?.click() },
                { label: t('term.commands'), icon: <SquareSlash size={16} />, onSelect: pressCommands },
              ]}
              button={(open, toggle) => (
                <button type="button" className="icon-btn" disabled={composerDisabled} aria-expanded={open} aria-haspopup="menu" onClick={toggle} aria-label={t('composer.more')} title={t('composer.more')}>
                  <Plus size={20} />
                </button>
              )}
            />
          </span>
          <span className="composer-tools-full">
          <button type="button" className="icon-btn" disabled={composerDisabled} onClick={() => fileRef.current?.click()} aria-label={t('term.upload')} title={t('term.upload')}>
            <Paperclip size={18} />
          </button>
          <Menu
            label={t('term.history')}
            note={sessionHistory.length === 0 ? t('convo.historyEmpty') : undefined}
            items={() => [
              ...[...sessionHistory].reverse().map((h) => ({
                label: h.trim().replace(/\s*\n\s*/g, ' ⏎ ').slice(0, 80),
                onSelect: () => putBack(h),
              })),
              // (What was sent anywhere on the host, from any device: Claude Code and Antigravity keep it.)
              ...(canHostHistory ? [{ label: t('hostHistory.open'), separator: sessionHistory.length > 0, onSelect: () => onHostHistoryOpenChange(true) }] : []),
            ]}
            button={(open, toggle) => (
              <button type="button" className="icon-btn composer-history-btn" disabled={composerDisabled} aria-expanded={open} onClick={toggle} aria-label={t('term.history')} title={t('term.history') + (isTouch ? '' : ' (↑)')}>
                <History size={18} />
              </button>
            )}
          />
          <button
            type="button"
            className="icon-btn composer-slash-btn"
            disabled={composerDisabled}
            aria-haspopup="listbox"
            aria-expanded={completion.open && draft.trimStart().startsWith('/')}
            onMouseDown={(e) => e.preventDefault()} // (the box keeps the focus, and the list open)
            onClick={pressCommands}
            aria-label={t('term.commands')}
            title={t('term.commands') + (isTouch ? '' : ' (/)')}
          >
            <SquareSlash size={18} />
          </button>
          </span>
          <input
            ref={fileRef}
            type="file"
            multiple
            hidden
            onChange={(e) => {
              const files = [...(e.target.files ?? [])]
              e.target.value = ''
              if (files.length) void upload(files)
            }}
          />
          <ComposerModelSlot shown={!waits && !askHides && !panelOpen && !composerDisabled} />
          <MicButton dictation={dictation} isTouch={isTouch} disabled={composerDisabled} />
          <div className="spacer" />
          {suggestion && !draft && !hasKeyboardPointer() && (
            <button type="button" className="btn btn-ghost composer-insert" onClick={takeSuggestion} title={suggestion}>
              {t('term.useSuggestion')}
            </button>
          )}
          {!blocked && hasKeyboardPointer() && (
            <span className="composer-keys" aria-hidden="true">
              {suggestion && !draft ? t('term.suggestionKey') + ' · ' : ''}
              {composerEnter === 'send' ? t('term.composerKeysSend', { send: enterKey, newline: isMac ? 'Shift+Return' : 'Shift+Enter' }) : t('term.composerKeysNewline', { send: modEnter })}
            </span>
          )}
          {(() => {
            const tipAgent = codex ? 'codex' : agy ? 'agy' : !notClaude ? 'claude' : 'other'
            const tipPlan = resolveComposerSendTips({
              agent: tipAgent,
              working,
              hasDraft: !!draft.trim(),
              hasUpload: !!up,
              canShowAlt: !sending && !blocked && !up,
              showShortcut: !isTouch,
              sendKey,
              sendNowKey,
            })
            const stopAttrs = resolveComposerStopAttrs({
              interruptDisabled,
              stopNote,
              stopLabel: t('convo.stop'),
              showEscHint: !isTouch && stopPlacement.escStops,
            })
            const showStop = stopPlacement.inComposer
            const showPrimary = !showStop && tipPlan.showPrimary
            const secondaryMenuItems: (MenuItem | null)[] = showPrimary
              ? [
                  tipPlan.alt
                    ? {
                        label: t(tipPlan.alt.labelKey),
                        icon:
                          tipPlan.alt.kind === 'queueAfter' ? (
                            <ListPlus size={16} aria-hidden="true" />
                          ) : (
                            <CornerRightUp size={16} aria-hidden="true" />
                          ),
                        keys: tipPlan.alt.shortcut ? [tipPlan.alt.shortcut] : undefined,
                        onSelect: () => send(true),
                      }
                    : null,
                  stopPlacement.inHeaderMenu
                    ? {
                        label: t('convo.stop'),
                        icon: <CircleStop size={16} aria-hidden="true" />,
                        disabled: stopAttrs.disabled,
                        title: stopNote,
                        hint: stopNote,
                        onSelect: () => onPress('stop'),
                      }
                    : null,
                ]
              : []
            return (
              <ComposerActionBtn
                className={showStop ? 'composer-send is-stop' : 'composer-send' + (showPrimary && tipPlan.primaryShowLabel ? ' is-labeled' : '')}
                ariaLabel={showStop ? stopAttrs.ariaLabel : showPrimary ? t(tipPlan.primaryLabelKey) : t('term.send')}
                tip={showStop ? stopAttrs.title : showPrimary ? formatComposerSendTip(tipPlan, t) : ''}
                disabled={showStop ? stopAttrs.disabled : !showPrimary || sending || !!blocked || (!draft.trim() && !up)}
                guardMode={showStop ? 'stop' : 'send'}
                guardScope={curKey}
                menuLabel={t('convo.sendMenu')}
                menuItems={secondaryMenuItems}
                onClick={showStop ? () => onPress('stop') : () => send()}
              >
                {showStop ? (
                  <Square size={14} fill="currentColor" strokeWidth={0} aria-hidden="true" />
                ) : (
                  <>
                    <ArrowUp size={showPrimary && tipPlan.primaryShowLabel ? 15 : 18} strokeWidth={2} aria-hidden="true" />
                    {showPrimary && tipPlan.primaryShowLabel && (
                      <span className="composer-send-label">{t(tipPlan.primaryLabelKey)}</span>
                    )}
                  </>
                )}
              </ComposerActionBtn>
            )
          })()}
        </div>
      </div>
      {(hostName || envCwd || gitBranch || hasEnvSlot) && (
        <div className="composer-env-footer" data-composer-env="">
          {(hostName || envCwd || gitBranch) && (
            <div className="composer-env-left">
              {hostName && (
                <span className="composer-env-host" title={hostName}>
                  {hostName}
                </span>
              )}
              {envCwd && (
                <>
                  {hostName && <span className="composer-env-sep" aria-hidden="true">·</span>}
                  <button
                    type="button"
                    className={'composer-env-cwd' + (copiedCwd ? ' is-copied' : '')}
                    title={envCwd}
                    aria-label={copiedCwd ? t('convo.copiedPath') : t('convo.copyCwdTitle')}
                    onClick={copyCwdNow}
                  >
                    {copiedCwd ? (
                      <>
                        <Check size={11} aria-hidden="true" />
                        <span>{t('convo.copiedPath')}</span>
                      </>
                    ) : (
                      <span className="composer-env-cwd-text">{shortCwd}</span>
                    )}
                  </button>
                </>
              )}
              {gitBranch && (
                <>
                  {(hostName || envCwd) && <span className="composer-env-sep composer-env-sep-branch" aria-hidden="true">·</span>}
                  <span className="composer-env-branch" title={t('convo.branchLabel', { branch: gitBranch })}>
                    <GitBranch size={11} aria-hidden="true" />
                    <span className="composer-env-branch-text">{gitBranch}</span>
                  </span>
                </>
              )}
            </div>
          )}
          <ComposerEnvTrailingSlot />
        </div>
      )}
      {showClaudeBangHint({ draft, isClaude: !notClaude }) && (
        <p className="agents-chat-why is-note is-below">{t('convo.bangHint')}</p>
      )}
    </div>
  )
})

// An element's inner width, as it changes (0 till it is laid out).
function useWidth(el: HTMLElement | null): number {
  const [w, setW] = useState(0)
  useLayoutEffect(() => {
    if (!el) return
    const look = () => setW(el.clientWidth)
    look()
    const ro = new ResizeObserver(look)
    ro.observe(el)
    return () => ro.disconnect()
  }, [el])
  return w
}

// (Wide, a mouse and keyboard: the composer's history and commands are their keys, ↑ and /, said in its placeholder.)
const KEYED_COMPOSER = '(min-width: 760px) and (hover: hover) and (pointer: fine)'

// A phone's list of the agents: those for you first (waiting, then done and
// not looked at, as the side list's first group), then working, then the
// rest, the latest to change first in each, as it was when the list showed
// (statuses change in place; rows do not move under the finger; one new comes
// last). Its summary line puts them in order again and goes to the first
// waiting; "only mine" keeps those waiting, and those done since. In the
// order the side list has them (listOrder, of these rows: see asRow), with
// no group headings — each row says its state — and the old ones folded
// past a few of each of their groups, as there: a line where the rest of
// the group would be, opened and shut by the group, as there.
const phoneListScroll: Record<'inbox' | 'tree' | 'legacy', number> = {
  inbox: 0,
  tree: 0,
  legacy: 0,
}
const getPhoneListScroller = (root: HTMLElement | null): HTMLElement | null =>
  root?.querySelector<HTMLElement>('.wb-tree-scroll, .wb-inbox-scroll, .convo-list-groups') ?? root
// query, onQuery: what it is searched for, kept by the page (as the side
// list's is): still searched, back from a conversation.
function PhoneList({
  entries,
  all,
  query,
  onQuery,
  onPick,
  menuOf,
  viewSwitcher,
  customListBody,
  viewKey,
}: {
  entries: Entry[]
  all: SessionInfo[]
  query: string
  onQuery: (q: string) => void
  onPick: (e: Entry) => void
  menuOf?: (e: Entry) => (MenuItem | null)[]
  viewSwitcher?: ReactNode
  customListBody?: ReactNode
  viewKey?: 'inbox' | 'tree'
}) {
  // A phone's list of the agents: the side list's own (AgentList), the
  // whole screen — its groups, its rows, its search — as the switcher in a
  // conversation shows it. 11-13: before, a list of its own (a line under
  // every row, the state said twice beside each, a coloured count over
  // them, no groups) that the person found ugly beside the side list.
  // Over it, the way to a new agent and "waiting on me" / "unseen done" filters.
  const [phoneFilter, setPhoneFilterState] = useState<PhoneStatusFilter>(() => {
    const raw = local.get(ONLY_MINE)
    if (raw === '1' || raw === 'waiting') return 'waiting'
    if (raw === 'unseen') return 'unseen'
    return 'all'
  })
  const setPhoneFilter = (v: PhoneStatusFilter) => {
    setPhoneFilterState(v)
    try {
      local.set(ONLY_MINE, v === 'waiting' ? '1' : v === 'unseen' ? 'unseen' : '0')
    } catch {
      /* not kept */
    }
  }
  const pins = usePrefs().pinnedAgents
  const exitedAgentsOn = !!useSession().boot?.exited_agents
  const keptConvoVer = useKeptConvoVersion()
  const wtCacheVer = useSyncExternalStore(subscribeWorktreeCache, getWorktreeCacheVersion, getWorktreeCacheVersion)
  const lang = getLang()
  const i18nRev = getI18nRev()
  const onPickRef = useRef(onPick)
  onPickRef.current = onPick
  const menuOfRef = useRef(menuOf)
  menuOfRef.current = menuOf
  // (Its rows share the exact same herdr + kept-conversation derivation as the desktop sidebar.)
  const rows = useMemo(
    (): ConvoListRow[] =>
      buildAgentListRows({
        entries,
        all,
        pins,
        currentKey: null,
        onPick: (e) => onPickRef.current(e),
        menuOf: menuOfRef.current ? (e) => menuOfRef.current!(e) : undefined,
        exitedAgentsOn,
      }),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [entries, all, pins, keptConvoVer, wtCacheVer, lang, i18nRev, exitedAgentsOn],
  )
  const liveKeys = useMemo(() => new Set(rows.map((r) => r.key)), [rows])
  const waitingRows = useMemo(() => rows.filter((r) => isWaitingForUserRow(r)), [rows])
  const unseenRows = useMemo(() => rows.filter((r) => isUnseenDoneRow(r, liveKeys)), [rows, liveKeys])
  const shown = phoneFilter === 'waiting' ? waitingRows : phoneFilter === 'unseen' ? unseenRows : rows
  const waitingCount = waitingRows.length
  const unseenCount = unseenRows.length
  const hasAnyAgent = useMemo(() => entries.some((e) => !!e.row), [entries])
  // (Back from a conversation or switching Inbox <-> Projects: restore per-view inner scrollTop.)
  const box = useRef<HTMLDivElement>(null)
  const scrollBucket: 'inbox' | 'tree' | 'legacy' = customListBody ? (viewKey ?? 'tree') : 'legacy'
  const scrollBucketRef = useRef(scrollBucket)
  scrollBucketRef.current = scrollBucket
  useLayoutEffect(() => {
    const scroller = getPhoneListScroller(box.current)
    const expectedSel =
      scrollBucket === 'tree'
        ? '.wb-tree-scroll'
        : scrollBucket === 'inbox'
          ? '.wb-inbox-scroll'
          : '.convo-list-groups'
    if (scroller) {
      const saved = phoneListScroll[scrollBucket]
      scroller.scrollTop = saved
      if (saved > 0 && scroller.classList.contains('wb-tree-scroll')) {
        scroller.dispatchEvent(new Event('scroll'))
      }
    }
    return () => {
      const cur = box.current?.querySelector<HTMLElement>(expectedSel) ?? (scrollBucket === 'legacy' ? box.current : null)
      if (cur) phoneListScroll[scrollBucket] = cur.scrollTop
    }
  }, [scrollBucket])
  const restoreFocusRef = useRef(false)
  const statusSpecs = buildStatusFilterChips(waitingCount, unseenCount, phoneFilter)
  useLayoutEffect(() => {
    if (!restoreFocusRef.current) return
    restoreFocusRef.current = false
    const active = document.activeElement
    if (active && active !== document.body && active !== document.documentElement) return
    const root = box.current
    if (!root) return
    const next =
      root.querySelector<HTMLButtonElement>('.convo-host-filters .convo-host-chip') ??
      root.querySelector<HTMLButtonElement>('.list-toolbar button:not(:disabled)')
    next?.focus({ preventScroll: true })
  }, [phoneFilter, statusSpecs.length])
  const toggleStatus = (id: 'waiting' | 'unseen', count: number, e: React.MouseEvent<HTMLButtonElement>) => {
    const turningOff = phoneFilter === id
    if (turningOff && count === 0 && document.activeElement === e.currentTarget) {
      restoreFocusRef.current = true
    }
    setPhoneFilter(turningOff ? 'all' : id)
  }
  const statusFilters = statusSpecs.length > 0 ? (
    <>
      {statusSpecs.map((spec) => (
        <button
          key={spec.id}
          type="button"
          className={'convo-host-chip' + (spec.active ? ' is-on' : '')}
          aria-pressed={spec.active}
          aria-label={t(spec.id === 'waiting' ? 'agents.onlyMineAria' : 'agents.unseenAria', { n: spec.count })}
          onClick={(e) => toggleStatus(spec.id, spec.count, e)}
        >
          {spec.id === 'waiting'
            ? spec.count > 0
              ? t('agents.onlyMineCount', { n: spec.count })
              : t('agents.onlyMine')
            : spec.count > 0
              ? t('agents.unseenCount', { n: spec.count })
              : t('agents.unseen')}
        </button>
      ))}
    </>
  ) : undefined
  return (
    <div
      className="agents-list agents-phone"
      data-flush={customListBody ? '1' : undefined}
      ref={box}
      onScrollCapture={(e) => {
        const target = e.target as HTMLElement | null
        if (!target) return
        if (target === box.current || target.matches('.wb-tree-scroll, .wb-inbox-scroll, .inbox-ws-scroll, .convo-list-groups')) {
          phoneListScroll[scrollBucketRef.current] = target.scrollTop
        }
      }}
    >
      {!hasAnyAgent && viewKey !== 'inbox' && (
        <div className="agents-phone-no-agents">
          <p>{t('agents.noneInMux')}</p>
          <button type="button" className="btn btn-primary" onClick={() => askNewAgent()}>
            {t('newAgent.title')}
          </button>
        </div>
      )}
      {viewSwitcher}
      {customListBody ? (
        customListBody
      ) : (
        /* (Its toolbar as the side list's: search, order, broadcast, new; status & host filter pills share one scrollable strip below.) */
        <AgentList
          rows={shown}
          menus
          totalCount={rows.length}
          query={query}
          onQuery={onQuery}
          compact
          showNew
          showSearch={rows.length > SEARCH_FROM}
          statusFilters={statusFilters}
          empty={<p className="agents-list-none">{t(phoneFilter === 'unseen' ? 'agents.noneUnseen' : 'agents.noneWaiting')}</p>}
        />
      )}
    </div>
  )
}
