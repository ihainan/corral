// Decides whether an error or state in AgentsChat should automatically show a
// native DraftCard, pop up the inline live terminal (PanelWindow in live mode),
// refresh for a native prompt card, offer a non-intrusive "Show the terminal"
// button, or stay silent.
//
// Recognized unsent drafts in the terminal's input box (box_draft / draft on
// Claude Code or Codex, with extracted text and verified digest) return
// 'draft_card' so the page handles them natively (Send / Clear / Handle in
// terminal) without throwing a raw terminal at the user.
//
// Confirmed states the chat page cannot render natively auto-open the live
// terminal with a one-sentence explanation and block chat sending until the
// trigger reason disappears:
//   - A terminal dialog/picker the chat page cannot render (agent_waiting when
//     no native AskCard/PanelWindow is open, picker).
//   - The terminal focus is on another view (subagent_view, other_view).
//   - Unrecognized/unparseable terminal drafts (draft / box_draft without
//     extractable text or digest) or a message verified stuck in the input
//     unsent (typed_not_sent, typed_other_view, enter_not_taken).
//
// Ambiguous / transient states where the agent may simply be working normally
// (unknown, no_screen, cannot_verify, no_input) never auto-open; they return
// 'hint' so the page can offer a clickable terminal button without interrupting.
// Normal working / busy states (agent_busy, working, no error / log lag) return
// 'none'.

export type LiveDecision = 'open' | 'draft_card' | 'survey_card' | 'trust_card' | 'refresh' | 'hint' | 'none'

export type LiveReason =
  | 'agent_waiting'
  | 'picker'
  | 'subagent_view'
  | 'subagent_detail'
  | 'transcript_view'
  | 'other_view'
  | 'workspace_trust'
  | 'proactive_feedback'
  | 'auth_required'
  | 'box_draft'
  | 'draft'
  | 'typed_not_sent'
  | 'typed_other_view'
  | 'enter_not_taken'

export type LiveNoteKey =
  | 'panel.why.agentWaiting'
  | 'panel.why.picker'
  | 'panel.why.subagentView'
  | 'panel.why.subagentDetail'
  | 'panel.why.transcriptView'
  | 'panel.why.otherView'
  | 'panel.why.workspaceTrust'
  | 'panel.why.proactiveFeedback'
  | 'panel.why.authRequired'
  | 'panel.why.draft'
  | 'panel.why.typedNotSent'
  | 'panel.why.typedOtherView'
  | 'panel.why.enterNotTaken'

export type ComposerBlockKey =
  | 'agents.blocked.draft'
  | 'agents.blocked.agentWaiting'
  | 'agents.blocked.picker'
  | 'agents.blocked.subagentView'
  | 'agents.blocked.subagentDetail'
  | 'agents.blocked.transcriptView'
  | 'agents.blocked.otherView'
  | 'agents.blocked.workspaceTrust'
  | 'agents.blocked.proactiveFeedback'
  | 'agents.blocked.authRequired'
  | 'agents.blocked.unsent'

export type DismissedBlockerActionKey =
  | 'agents.blockedAction.trust'
  | 'agents.blockedAction.auth'
  | 'agents.blockedAction.mainView'
  | 'agents.blockedAction.draft'
  | 'agents.blockedAction.survey'
  | 'convo.pending.viewLive'

export type CloseMenuLabelKey =
  | 'agents.closeMenu'
  | 'agents.closeSubagentDetail'
  | 'agents.closeTranscriptView'

export interface BlockedBannerActions {
  showCloseMenu: boolean
  dismissedAction: {
    labelKey: DismissedBlockerActionKey
    targetMode: 'draft_card' | 'survey_card' | 'trust_card' | 'terminal'
  } | null
  reloginInlineAction: boolean
}

export interface ScreenBlocker {
  code: string
  draft?: string
  digest?: string
  screen_digest?: string
  workspace_path?: string
  trust_digest?: string
  survey_digest?: string
  complete?: boolean
  truncated?: boolean
  chevron?: string
}

export interface TerminalBlockerState {
  bind: string
  reason: LiveReason
  mode: 'draft_card' | 'survey_card' | 'trust_card' | 'terminal' | 'dismissed'
  draft?: string
  digest?: string
  screenDigest?: string
  workspacePath?: string
  trustDigest?: string
  surveyDigest?: string
  draftComplete?: boolean
  nonBlocking?: boolean
  openedEndSeq: number
}

export interface LiveTerminalInput {
  code?: string
  agent?: string
  hasBind?: boolean
  waits?: boolean
  panelOpen?: boolean
  draft?: string
  digest?: string
  screenDigest?: string
  workspacePath?: string
  trustDigest?: string
  surveyDigest?: string
  complete?: boolean
  truncated?: boolean
  dismissedReason?: string | null
}

export interface BlockerObservation {
  waits?: boolean
  panelOpen?: boolean
  agentStatus?: string
  logAdvanced?: boolean
  screenChecked?: boolean
  screenBlocker?: ScreenBlocker | null
}

export const liveFor = (agent?: string): boolean =>
  (agent ?? 'claude') === 'claude' || agent === 'opencode' || agent === 'codex' || agent === 'agy'

const AGY_CLOSABLE_PANEL_BLOCKERS: ReadonlySet<string> = new Set([
  'picker',
  'subagent_detail',
  'transcript_view',
])

const HEX_SCREEN_DIGEST_RE = /^[0-9a-fA-F]{16,}$/

export function isValidScreenDigest(digest?: string | null): boolean {
  return typeof digest === 'string' && HEX_SCREEN_DIGEST_RE.test(digest.trim())
}

// Backend /conversation/close-dialog supports Claude Code panes directly, and
// Antigravity CLI (`agy`) panels only when bound to a verified hex screen_digest
// for safely Esc-closable non-approval panels (picker, subagent_detail,
// transcript_view). Never allow generic closeDialog for workspace_trust,
// proactive_feedback, or read-only `/bots` subagent_view.
export function supportsCloseDialog(agent?: string, screenDigest?: string, blockerReason?: string): boolean {
  const kind = agent ?? 'claude'
  if (kind === 'claude') return true
  if (kind === 'agy') {
    if (!isValidScreenDigest(screenDigest)) return false
    if (blockerReason !== undefined && !AGY_CLOSABLE_PANEL_BLOCKERS.has(blockerReason)) return false
    return true
  }
  return false
}

export function closeMenuButtonLabelKey(reason?: string): CloseMenuLabelKey {
  if (reason === 'subagent_detail') return 'agents.closeSubagentDetail'
  if (reason === 'transcript_view') return 'agents.closeTranscriptView'
  return 'agents.closeMenu'
}

export function normalizeScreenBlocker(raw: unknown): ScreenBlocker | null {
  if (!raw || typeof raw !== 'object') return null
  const obj = raw as Record<string, unknown>
  if (obj.blocker && typeof obj.blocker === 'object') {
    const nested = obj.blocker as Record<string, unknown>
    const code = typeof nested.code === 'string' ? nested.code : ''
    return {
      code,
      ...(typeof nested.draft === 'string' ? { draft: nested.draft } : {}),
      ...(typeof nested.digest === 'string' ? { digest: nested.digest } : {}),
      ...(typeof nested.screen_digest === 'string'
        ? { screen_digest: nested.screen_digest }
        : typeof obj.screen_digest === 'string'
          ? { screen_digest: obj.screen_digest }
          : {}),
      ...(typeof nested.workspace_path === 'string'
        ? { workspace_path: nested.workspace_path }
        : typeof obj.workspace_path === 'string'
          ? { workspace_path: obj.workspace_path }
          : {}),
      ...(typeof nested.trust_digest === 'string'
        ? { trust_digest: nested.trust_digest }
        : typeof obj.trust_digest === 'string'
          ? { trust_digest: obj.trust_digest }
          : {}),
      ...(typeof nested.survey_digest === 'string'
        ? { survey_digest: nested.survey_digest }
        : typeof obj.survey_digest === 'string'
          ? { survey_digest: obj.survey_digest }
          : {}),
      ...(typeof nested.complete === 'boolean' ? { complete: nested.complete } : {}),
      ...(typeof nested.truncated === 'boolean' ? { truncated: nested.truncated } : {}),
      ...(typeof nested.chevron === 'string' ? { chevron: nested.chevron } : {}),
    }
  }
  if (typeof obj.blocker === 'string') {
    return {
      code: obj.blocker,
      ...(typeof obj.draft === 'string' ? { draft: obj.draft } : {}),
      ...(typeof obj.digest === 'string' ? { digest: obj.digest } : {}),
      ...(typeof obj.screen_digest === 'string' ? { screen_digest: obj.screen_digest } : {}),
      ...(typeof obj.workspace_path === 'string' ? { workspace_path: obj.workspace_path } : {}),
      ...(typeof obj.trust_digest === 'string' ? { trust_digest: obj.trust_digest } : {}),
      ...(typeof obj.survey_digest === 'string' ? { survey_digest: obj.survey_digest } : {}),
      ...(typeof obj.complete === 'boolean' ? { complete: obj.complete } : {}),
      ...(typeof obj.truncated === 'boolean' ? { truncated: obj.truncated } : {}),
      ...(typeof obj.chevron === 'string' ? { chevron: obj.chevron } : {}),
    }
  }
  if (typeof obj.code === 'string') {
    return obj as unknown as ScreenBlocker
  }
  return null
}

export function dismissedBlockerActionKey(
  blocker: Pick<TerminalBlockerState, 'reason' | 'draft' | 'digest' | 'draftComplete'>,
): DismissedBlockerActionKey {
  switch (blocker.reason) {
    case 'workspace_trust':
      return 'agents.blockedAction.trust'
    case 'proactive_feedback':
      return 'agents.blockedAction.survey'
    case 'auth_required':
      return 'agents.blockedAction.auth'
    case 'subagent_view':
    case 'subagent_detail':
    case 'transcript_view':
    case 'other_view':
      return 'agents.blockedAction.mainView'
    case 'box_draft':
    case 'draft':
      return blocker.draft?.trim() && blocker.digest && blocker.draftComplete !== false
        ? 'agents.blockedAction.draft'
        : 'convo.pending.viewLive'
    default:
      return 'convo.pending.viewLive'
  }
}

/**
 * Resolves structured quick-action buttons for the composer blocked banner
 * without fragile comparisons against translated strings.
 */
export function resolveBlockedBannerActions(input: {
  reasonCode?: string
  activeBlocker?: TerminalBlockerState | null
  agent?: string
  waitKind?: string
  canInlineLive?: boolean
}): BlockedBannerActions {
  const { reasonCode, activeBlocker, agent, waitKind, canInlineLive } = input
  const blockerReason = activeBlocker?.reason
  const isClosableBlocker =
    reasonCode === 'blocker' &&
    (blockerReason === 'picker' || blockerReason === 'subagent_detail' || blockerReason === 'transcript_view')
  const isDialogOrPicker = reasonCode === 'dialog_open' || isClosableBlocker
  const showCloseMenu =
    isDialogOrPicker &&
    supportsCloseDialog(agent, activeBlocker?.screenDigest, reasonCode === 'blocker' ? blockerReason : 'picker')

  let dismissedAction: BlockedBannerActions['dismissedAction'] = null
  if (reasonCode === 'blocker' && activeBlocker?.mode === 'dismissed') {
    const useDraftCard =
      (activeBlocker.reason === 'box_draft' || activeBlocker.reason === 'draft') &&
      !!activeBlocker.draft?.trim() &&
      !!activeBlocker.digest &&
      activeBlocker.draftComplete !== false
    const useSurveyCard =
      activeBlocker.reason === 'proactive_feedback' && !!activeBlocker.surveyDigest?.trim()
    const useTrustCard =
      activeBlocker.reason === 'workspace_trust' &&
      !!activeBlocker.workspacePath?.trim() &&
      !!activeBlocker.trustDigest?.trim()
    dismissedAction = {
      labelKey: dismissedBlockerActionKey(activeBlocker),
      targetMode: useDraftCard
        ? 'draft_card'
        : useSurveyCard
          ? 'survey_card'
          : useTrustCard
            ? 'trust_card'
            : 'terminal',
    }
  }

  const reloginInlineAction =
    !dismissedAction &&
    reasonCode === 'blocked_terminal' &&
    waitKind === 'relogin' &&
    !!canInlineLive

  return { showCloseMenu, dismissedAction, reloginInlineAction }
}

export const CONFIRMED_LIVE_CODES: ReadonlySet<string> = new Set<LiveReason>([
  'agent_waiting',
  'picker',
  'subagent_view',
  'subagent_detail',
  'transcript_view',
  'other_view',
  'workspace_trust',
  'auth_required',
  'box_draft',
  'draft',
  'typed_not_sent',
  'typed_other_view',
  'enter_not_taken',
])

export const HINT_LIVE_CODES: ReadonlySet<string> = new Set([
  'unknown',
  'no_screen',
  'cannot_verify',
  'no_input',
])

export function isLiveReason(code?: string): code is LiveReason {
  return !!code && (CONFIRMED_LIVE_CODES.has(code) || code === 'proactive_feedback')
}

export function normalizeLiveReason(code?: string | null): string | null {
  if (!code || !isLiveReason(code)) return null
  if (code === 'box_draft' || code === 'draft') return 'draft'
  return code
}

export function sameBlockerReason(a?: string | null, b?: string | null): boolean {
  const na = normalizeLiveReason(a)
  return !!na && na === normalizeLiveReason(b)
}

export function canUseDraftCard(input: {
  code?: string
  agent?: string
  draft?: string
  digest?: string
  complete?: boolean
  truncated?: boolean
}): boolean {
  if (input.code !== 'box_draft' && input.code !== 'draft') return false
  const kind = input.agent ?? 'claude'
  if (kind !== 'claude' && kind !== 'codex' && kind !== 'agy') return false
  if (input.complete === false || input.truncated === true) return false
  return !!input.draft?.trim() && !!input.digest
}

export function canUseSurveyCard(input: {
  code?: string
  agent?: string
  surveyDigest?: string
}): boolean {
  if (input.code !== 'proactive_feedback') return false
  if (input.agent !== 'agy') return false
  return !!input.surveyDigest?.trim()
}

export function canUseTrustCard(input: {
  code?: string
  agent?: string
  workspacePath?: string
  trustDigest?: string
}): boolean {
  if (input.code !== 'workspace_trust') return false
  if (input.agent !== 'agy' && input.agent !== 'claude' && input.agent !== 'codex') return false
  return !!input.workspacePath?.trim() && !!input.trustDigest?.trim()
}

export function decideLiveTerminal(input: LiveTerminalInput): LiveDecision {
  const {
    code,
    agent,
    hasBind = true,
    waits = false,
    panelOpen = false,
    draft,
    digest,
    workspacePath,
    trustDigest,
    surveyDigest,
    complete,
    truncated,
    dismissedReason,
  } = input
  if (!hasBind || !code) return 'none'
  if (code === 'agent_waiting' && agent === 'agy') return 'refresh'
  if (!liveFor(agent)) return 'none'
  if (waits || panelOpen) return 'none'
  if (code === 'proactive_feedback') {
    if (sameBlockerReason(dismissedReason, code)) return 'hint'
    if (canUseSurveyCard({ code, agent, surveyDigest })) return 'survey_card'
    return 'hint'
  }
  if (CONFIRMED_LIVE_CODES.has(code)) {
    if (sameBlockerReason(dismissedReason, code)) return 'hint'
    if (canUseTrustCard({ code, agent, workspacePath, trustDigest })) return 'trust_card'
    if (canUseDraftCard({ code, agent, draft, digest, complete, truncated })) return 'draft_card'
    return 'open'
  }
  if (HINT_LIVE_CODES.has(code)) return 'hint'
  return 'none'
}

export function shouldOpenLiveTerminal(input: LiveTerminalInput): boolean {
  return decideLiveTerminal(input) === 'open'
}

export function shouldClearLiveTerminal(state: { waits?: boolean; panelOpen?: boolean }): boolean {
  return !!(state.waits || state.panelOpen)
}

export function liveTerminalNoteKey(reason: LiveReason): LiveNoteKey {
  switch (reason) {
    case 'agent_waiting':
      return 'panel.why.agentWaiting'
    case 'picker':
      return 'panel.why.picker'
    case 'subagent_view':
      return 'panel.why.subagentView'
    case 'subagent_detail':
      return 'panel.why.subagentDetail'
    case 'transcript_view':
      return 'panel.why.transcriptView'
    case 'other_view':
      return 'panel.why.otherView'
    case 'workspace_trust':
      return 'panel.why.workspaceTrust'
    case 'proactive_feedback':
      return 'panel.why.proactiveFeedback'
    case 'auth_required':
      return 'panel.why.authRequired'
    case 'box_draft':
    case 'draft':
      return 'panel.why.draft'
    case 'typed_not_sent':
      return 'panel.why.typedNotSent'
    case 'typed_other_view':
      return 'panel.why.typedOtherView'
    case 'enter_not_taken':
      return 'panel.why.enterNotTaken'
  }
}

export function composerBlockKey(reason: LiveReason): ComposerBlockKey {
  switch (reason) {
    case 'box_draft':
    case 'draft':
      return 'agents.blocked.draft'
    case 'agent_waiting':
      return 'agents.blocked.agentWaiting'
    case 'picker':
      return 'agents.blocked.picker'
    case 'subagent_view':
      return 'agents.blocked.subagentView'
    case 'subagent_detail':
      return 'agents.blocked.subagentDetail'
    case 'transcript_view':
      return 'agents.blocked.transcriptView'
    case 'other_view':
      return 'agents.blocked.otherView'
    case 'workspace_trust':
      return 'agents.blocked.workspaceTrust'
    case 'proactive_feedback':
      return 'agents.blocked.proactiveFeedback'
    case 'auth_required':
      return 'agents.blocked.authRequired'
    case 'typed_not_sent':
    case 'typed_other_view':
    case 'enter_not_taken':
      return 'agents.blocked.unsent'
  }
}

export function isBlockerResolved(reason: LiveReason, obs: BlockerObservation): boolean {
  if (obs.waits || obs.panelOpen) return true
  if (obs.screenChecked) {
    const code = obs.screenBlocker?.code ?? ''
    if (code === '') return true
  }
  if (obs.logAdvanced) {
    if (
      reason === 'agent_waiting' ||
      reason === 'picker' ||
      reason === 'workspace_trust' ||
      reason === 'proactive_feedback' ||
      reason === 'auth_required' ||
      reason === 'typed_not_sent' ||
      reason === 'typed_other_view' ||
      reason === 'enter_not_taken'
    ) {
      return true
    }
  }
  if (obs.agentStatus === 'working') {
    if (reason === 'agent_waiting' || reason === 'picker' || reason === 'typed_not_sent') {
      return true
    }
  }
  return false
}

export function reduceBlockerOnScreen(
  cur: TerminalBlockerState,
  agent: string | undefined,
  obs: BlockerObservation,
): { next: TerminalBlockerState | null; resolved: boolean } {
  if (isBlockerResolved(cur.reason, obs)) {
    return { next: null, resolved: true }
  }
  const sb = obs.screenChecked ? obs.screenBlocker : null
  if (!sb || !sb.code || sb.code === 'no_input') {
    return { next: cur, resolved: false }
  }
  const draftComplete = sb.complete === false || sb.truncated === true ? false : sb.complete === true ? true : undefined
  const screenDigest = sb.screen_digest ?? cur.screenDigest
  if (cur.mode === 'survey_card') {
    if (canUseSurveyCard({ code: sb.code, agent, surveyDigest: sb.survey_digest })) {
      if (sb.survey_digest !== cur.surveyDigest || screenDigest !== cur.screenDigest) {
        return {
          next: { ...cur, reason: 'proactive_feedback', surveyDigest: sb.survey_digest, screenDigest },
          resolved: false,
        }
      }
      return { next: cur, resolved: false }
    }
    if (canUseTrustCard({ code: sb.code, agent, workspacePath: sb.workspace_path, trustDigest: sb.trust_digest })) {
      return {
        next: {
          ...cur,
          reason: 'workspace_trust',
          mode: 'trust_card',
          workspacePath: sb.workspace_path,
          trustDigest: sb.trust_digest,
          surveyDigest: undefined,
          screenDigest: sb.screen_digest,
          nonBlocking: undefined,
        },
        resolved: false,
      }
    }
    if (canUseDraftCard({ code: sb.code, agent, draft: sb.draft, digest: sb.digest, complete: sb.complete, truncated: sb.truncated })) {
      return {
        next: {
          ...cur,
          reason: sb.code as LiveReason,
          mode: 'draft_card',
          draft: sb.draft,
          digest: sb.digest,
          draftComplete,
          surveyDigest: undefined,
          screenDigest: sb.screen_digest,
          nonBlocking: undefined,
        },
        resolved: false,
      }
    }
    if (isLiveReason(sb.code) && sb.code !== 'proactive_feedback') {
      return {
        next: {
          ...cur,
          reason: sb.code,
          mode: 'terminal',
          draft: undefined,
          digest: undefined,
          surveyDigest: undefined,
          screenDigest: sb.screen_digest,
          draftComplete,
          nonBlocking: undefined,
        },
        resolved: false,
      }
    }
    return { next: cur, resolved: false }
  }
  if (cur.mode === 'trust_card') {
    if (canUseTrustCard({ code: sb.code, agent, workspacePath: sb.workspace_path, trustDigest: sb.trust_digest })) {
      if (sb.workspace_path !== cur.workspacePath || sb.trust_digest !== cur.trustDigest || screenDigest !== cur.screenDigest) {
        return {
          next: {
            ...cur,
            reason: 'workspace_trust',
            workspacePath: sb.workspace_path,
            trustDigest: sb.trust_digest,
            screenDigest,
          },
          resolved: false,
        }
      }
      return { next: cur, resolved: false }
    }
    if (canUseSurveyCard({ code: sb.code, agent, surveyDigest: sb.survey_digest })) {
      return {
        next: {
          ...cur,
          reason: 'proactive_feedback',
          mode: 'survey_card',
          surveyDigest: sb.survey_digest,
          workspacePath: undefined,
          trustDigest: undefined,
          screenDigest: sb.screen_digest,
        },
        resolved: false,
      }
    }
    if (isLiveReason(sb.code)) {
      return {
        next: {
          ...cur,
          reason: sb.code,
          mode: sb.code === 'proactive_feedback' ? 'dismissed' : 'terminal',
          workspacePath: undefined,
          trustDigest: undefined,
          screenDigest: sb.screen_digest,
          draftComplete,
        },
        resolved: false,
      }
    }
    return { next: cur, resolved: false }
  }
  if (cur.mode === 'draft_card') {
    if (
      canUseDraftCard({
        code: sb.code,
        agent,
        draft: sb.draft,
        digest: sb.digest,
        complete: sb.complete,
        truncated: sb.truncated,
      })
    ) {
      if (sb.draft !== cur.draft || sb.digest !== cur.digest || draftComplete !== cur.draftComplete || sb.screen_digest !== cur.screenDigest) {
        return {
          next: { ...cur, reason: sb.code as LiveReason, draft: sb.draft, digest: sb.digest, screenDigest: sb.screen_digest, draftComplete },
          resolved: false,
        }
      }
      return { next: cur, resolved: false }
    }
    if (canUseSurveyCard({ code: sb.code, agent, surveyDigest: sb.survey_digest })) {
      return {
        next: {
          ...cur,
          reason: 'proactive_feedback',
          mode: 'survey_card',
          draft: undefined,
          digest: undefined,
          surveyDigest: sb.survey_digest,
          screenDigest: sb.screen_digest,
          draftComplete: undefined,
        },
        resolved: false,
      }
    }
    if (isLiveReason(sb.code)) {
      return {
        next: {
          ...cur,
          reason: sb.code,
          mode: sb.code === 'proactive_feedback' ? 'dismissed' : 'terminal',
          draft: undefined,
          digest: undefined,
          screenDigest: sb.screen_digest,
          draftComplete: sb.complete === false || sb.truncated === true ? false : undefined,
        },
        resolved: false,
      }
    }
  } else if (cur.mode === 'terminal') {
    if (canUseSurveyCard({ code: sb.code, agent, surveyDigest: sb.survey_digest })) {
      return {
        next: {
          ...cur,
          reason: 'proactive_feedback',
          mode: 'survey_card',
          surveyDigest: sb.survey_digest,
          screenDigest: sb.screen_digest,
          draft: undefined,
          digest: undefined,
        },
        resolved: false,
      }
    }
    if (canUseTrustCard({ code: sb.code, agent, workspacePath: sb.workspace_path, trustDigest: sb.trust_digest })) {
      return {
        next: {
          ...cur,
          reason: 'workspace_trust',
          mode: 'trust_card',
          workspacePath: sb.workspace_path,
          trustDigest: sb.trust_digest,
          screenDigest: sb.screen_digest,
          draft: undefined,
          digest: undefined,
        },
        resolved: false,
      }
    }
    if (
      isLiveReason(sb.code) &&
      (!sameBlockerReason(cur.reason, sb.code) ||
        draftComplete !== cur.draftComplete ||
        sb.screen_digest !== cur.screenDigest)
    ) {
      return {
        next: {
          ...cur,
          reason: sb.code,
          draft: sb.draft,
          digest: sb.digest,
          screenDigest: sb.screen_digest,
          draftComplete,
        },
        resolved: false,
      }
    }
  } else if (cur.mode === 'dismissed') {
    if (isLiveReason(sb.code) && sameBlockerReason(cur.reason, sb.code)) {
      if (
        sb.code !== cur.reason ||
        sb.draft !== cur.draft ||
        sb.digest !== cur.digest ||
        sb.screen_digest !== cur.screenDigest ||
        sb.survey_digest !== cur.surveyDigest ||
        sb.workspace_path !== cur.workspacePath ||
        sb.trust_digest !== cur.trustDigest ||
        draftComplete !== cur.draftComplete
      ) {
        return {
          next: {
            ...cur,
            reason: sb.code,
            draft: sb.draft,
            digest: sb.digest,
            screenDigest: sb.screen_digest,
            surveyDigest: sb.survey_digest,
            workspacePath: sb.workspace_path,
            trustDigest: sb.trust_digest,
            draftComplete,
          },
          resolved: false,
        }
      }
    }
  }
  return { next: cur, resolved: false }
}
