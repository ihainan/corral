import { Fragment, useContext, useEffect, useLayoutEffect, useRef, useState, type CSSProperties, type FormEvent } from 'react'
import { modalShown, useWhenGone } from '../shown'
import { MessageCircleReply, RotateCw, ShieldAlert } from 'lucide-react'
import { api, ApiError, errorText, type HerdrAgent } from '../api'
import { isCorraldUnknownResult } from '../corraldLogic'
import { t } from '../i18n'
import { Dialog, isCoarse, LoadError, useToast } from '../components/ui'
import { getReplyDraft, keepReplyDraft } from './drafts'
import { asksQuestion, choices, codexAsk, codexMenu, codexOptions, codexQuestionKey, dashedRule, devinAsk, escActionOf, isNonToolStartupMenu, promptBlock, promptRegion, question, splitAskedBlock, terminalOnlyStartupReason, textCols, type EscAction } from './menu'
import { isSolidPureRule } from './screenDecor'
import { agentName, choiceText, lasting, questionText } from './askText'
import { askLead, readAskScreen, reviewAsDrawn } from './askScreen'
import { readNoticeDialog } from './noticeDialog'
import { reportScreenFallback } from './screenFallback'
import { PanelWindow } from './PanelWindow'
import { ShowTerminal } from './showTerminal'
import { AmendBox, appendRefusalRecorded, askOn, AskPanel, askRefusalText, isRefusalRecorded, planOn, PlanPanel, ReviewPanel, screenCall, useDrive, type AskSubmitGuard } from './askCard'
import { classifyNotWaitingScreen, isAskCooldownActive, resolveAskAnswerKey } from './askGuard'
import { Filled, MaybeSent, NotAsShown, ownWords, permissionAmend } from './ownWords'
import { clearKeptScreen, noteKeptScreen, type ConvoAsk, type ConvoTool } from './conversation'
import { readSessionsNow } from './agents'
import { isPaneOwnershipErrorCode } from './busyCode'
import { keepShown, steadily } from './steadyReply'
import { normalizeInlineText } from './sendText'
import { codexAnswerWith, MaybeAnswered, NotAsShown as CodexNotAsShown } from './codexAnswer'
import { formatScreenSubagentHeading, formatToolApprovalView, isLocalResolvedStatusActive, PERM_OUTCOME_TTL_MS, resolveAgyActiveAsk, resolveEffectiveAgyToolInput } from './structuredPermLogic'
import { ApprovalStatusRow } from './structuredPermCard'
import { trimPlainLines } from './ansi'
import { foldCommandLines, formatReceiptText, receiptMatchesActivePrompt, resolveAuthoritativeCommand } from './approvalReceiptLogic'
import { ReadonlyApprovalCard } from './ReadonlyApprovalCard'
import { shouldShowReadonlyApproval, type ReadonlyApprovalSummary } from './readonlyApprovalLogic'
import { AgyProactiveFeedbackCard, AgyWorkspaceTrustCard, StartupUpdateSkipCard, type AgySurveyChoice } from './AgyNativeCards'
import { extractAgySecurityWarning, isAgyIntermediateReply, isAgySteerChoice, isAgyWriteInOpen } from './agySlash'
import type { PushApprovalReceipt } from './pushEventsLogic'
import { relTime } from '../i18n'

function escLabelKey(action: EscAction): 'convo.pressEscBack' | 'convo.pressEscSkip' | 'convo.pressEscCancel' | 'convo.pressEscDismiss' | 'convo.pressEsc' {
  switch (action) {
    case 'back':
      return 'convo.pressEscBack'
    case 'skip':
      return 'convo.pressEscSkip'
    case 'cancel':
      return 'convo.pressEscCancel'
    case 'dismiss':
      return 'convo.pressEscDismiss'
    default:
      return 'convo.pressEsc'
  }
}

export function escActionLabel(action: EscAction, fallbackRejectKey: 'reply.esc' | 'convo.pressEsc' = 'convo.pressEsc'): string {
  if (action === 'later') {
    const isZh = /[\u4e00-\u9fff]/.test(t('convo.pressEscSkip'))
    return isZh ? '稍后回答 (Esc)' : 'Answer later (Esc)'
  }
  if (action === 'reject') return t(fallbackRejectKey)
  return t(escLabelKey(action))
}

function AgySpecialReadonlyCard({
  reason,
  screenDigest,
  onCloseDialog,
  onOpenTerminal,
  fresh = false,
  inDialog = false,
}: {
  reason: 'subagent_view' | 'workspace_trust' | 'subagent_detail' | 'transcript_view'
  screenDigest?: string
  onCloseDialog?: (screenDigest: string) => void | Promise<void>
  onOpenTerminal?: () => void
  fresh?: boolean
  inDialog?: boolean
}) {
  const [closing, setClosing] = useState(false)
  const [closeErr, setCloseErr] = useState('')
  const isZh = /[\u4e00-\u9fff]/.test(t('approval.readonlyIncomplete'))
  const validDigest = typeof screenDigest === 'string' && /^[0-9a-fA-F]{16,}$/.test(screenDigest.trim()) ? screenDigest.trim() : ''
  const canCloseEsc = (reason === 'subagent_detail' || reason === 'transcript_view') && !!validDigest && !!onCloseDialog
  const heading =
    reason === 'subagent_detail'
      ? t('agy.view.subagentDetailTitle')
      : reason === 'transcript_view'
        ? t('agy.view.transcriptTitle')
        : reason === 'subagent_view'
          ? t('agy.view.subagentBotTitle')
          : isZh
            ? '需要确认工作区信任'
            : 'Workspace trust confirmation required'
  const desc =
    reason === 'subagent_detail'
      ? t('agy.view.subagentDetailDesc')
      : reason === 'transcript_view'
        ? t('agy.view.transcriptDesc')
        : reason === 'subagent_view'
          ? t('agy.view.subagentBotDesc')
          : isZh
            ? 'Antigravity CLI 正在询问是否信任当前项目工作区，请打开终端确认后再继续。'
            : 'Antigravity CLI is asking whether to trust this workspace. Open the terminal to confirm and continue.'
  const closeLabel =
    reason === 'subagent_detail' ? t('agents.closeSubagentDetail') : t('agents.closeTranscriptView')
  const handleClose = async () => {
    if (!canCloseEsc || closing || !onCloseDialog) return
    setClosing(true)
    setCloseErr('')
    try {
      await onCloseDialog(validDigest)
    } catch (e) {
      setCloseErr(errorText(e))
    } finally {
      setClosing(false)
    }
  }
  const inner = (
    <>
      {closeErr && (
        <p className="convo-agy-survey-err" role="alert">
          {closeErr}
        </p>
      )}
      <div className="convo-ask-ro-head">
        <div className="convo-ask-q">{heading}</div>
        <p className="convo-ask-ro-desc">{desc}</p>
      </div>
      {(canCloseEsc || onOpenTerminal) && (
        <div className="convo-ask-ro-actions">
          {canCloseEsc && (
            <button
              type="button"
              className="btn btn-primary convo-ask-ro-open"
              disabled={closing}
              data-close-dialog-reason={reason}
              onClick={() => void handleClose()}
            >
              {closeLabel}
            </button>
          )}
          {onOpenTerminal && (
            <button
              type="button"
              className={'btn ' + (canCloseEsc ? 'btn-ghost' : 'btn-primary') + ' convo-ask-ro-open'}
              disabled={closing}
              onClick={() => onOpenTerminal()}
            >
              {t('convo.openTerminal')}
            </button>
          )}
        </div>
      )}
    </>
  )
  if (inDialog) {
    return (
      <div className="convo-ask-ro is-dialog" data-readonly-reason={reason}>
        {inner}
      </div>
    )
  }
  return (
    <div className={'convo-ask convo-ask-ro' + (fresh ? ' is-new' : '')} role="group" aria-label={heading} data-readonly-reason={reason}>
      {inner}
    </div>
  )
}

interface Screen {
  text: string
  ansi_text?: string // (ANSI-preserved visible screen for OpenCode v2 horizontal focus parsing; never rendered in <ScreenText>)
  digest: string
  cut?: boolean // (its start was cut: longer than the gateway keeps)
  waiting?: boolean
  pid?: number
  start?: number
  session?: string
  instance_id?: string
  instance_status?: string
  prompt_kind?: string
  workspace_path?: string
  trust_digest?: string
  update_title?: string
  update_digest?: string
  proactive_feedback?: boolean
  survey_digest?: string
  screen_digest?: string
  log_tool_name?: string
  log_command_kind?: string
  log_command?: string
  log_description?: string
  log_cwd?: string
  log_bypass_sandbox?: boolean
  log_tool_input?: Record<string, unknown>
  log_tool_input_truncated?: boolean
  log_asks?: ConvoAsk[]
  log_question_cur?: number
  log_question_total?: number
  content_mismatch?: boolean
  own_draft_corrald_outdated?: boolean
  own_draft_corrald_sem_outdated?: boolean
  focused_choice?: string // (option highlighted in ANSI when screen was read, e.g. OpenCode horizontal bar)
  approval_readonly?: boolean
  approval_readonly_reason?: string
  approval_summary?: ReadonlyApprovalSummary | null
  security_warning?: string
  screen_not_ready?: boolean
  screen_not_ready_reason?: string
}

// folds: the screen may go behind a button, its choices all there is to
// it: a question of Claude Code's, its question read whole, the screen not
// cut. Anything else, what it asks shows (as read, else the screen itself).
function folds(screen: Screen): boolean {
  if (screen.cut || !asksQuestion(screen.text)) return false
  const q = question(screen.text)
  // (A choice, or what it is, too long to be shown whole: the screen too.)
  const parsedChoices = choices(screen.text)
  const effectiveChoices = parsedChoices.length > 0 ? parsedChoices : choices(screen.text, 'agy')
  const cutShort = effectiveChoices.some((c) => c.label.endsWith('…') || !!c.desc?.endsWith('…'))
  return !!q && !q.startsWith('…') && !cutShort
}

const isTouchOnly = isCoarse()

// The last lines of a pane's screen are what the user needs to answer.
const shownLines = 40

// A screen's lines, its dashed rules each kept to one line (cut where the
// box ends, not wrapped into a stray row of dashes on a narrow screen).
// screenColsOf: the widest line of a screen shown in a card, rules (drawn as lines) not counted;
// the text is sized to fit it (app.css .reply-screen).
function screenColsOf(lines: string[]): number {
  return Math.max(20, ...lines.map((l) => (dashedRule.test(l) || isSolidPureRule(l) ? 0 : textCols(l.replace(/\s+$/, '')))))
}

function ScreenText({ lines }: { lines: string[] }) {
  return (
    <>
      {lines.map((l, i) =>
        dashedRule.test(l) || isSolidPureRule(l) ? (
          <span key={i} className="reply-rule">
            {l}
          </span>
        ) : (
          <Fragment key={i}>{l + (i < lines.length - 1 ? '\n' : '')}</Fragment>
        ),
      )}
    </>
  )
}


// Where an answer goes: a herdr pane (herdr's own answer), or the process a
// conversation shows (tmux too: the gateway checks on the host that it
// still waits, on the screen shown). key: what it is known by (drafts,
// and what is read anew when it changes).
function screenProc(s?: { pid?: number; start?: number } | null): { pid?: number; start?: number } {
  return {
    ...(typeof s?.pid === 'number' && s.pid > 0 ? { pid: s.pid } : {}),
    ...(typeof s?.start === 'number' && s.start > 0 ? { start: s.start } : {}),
  }
}

export interface ReplyTarget {
  key: string
  agent?: string // (whose: claude, codex…)
  screen: () => Promise<Screen>
  // (alive: the one answering still there — else an answer refused as only
  // a countdown went on is not sent again: steadyReply.ts.)
  // once: not sent again so at all.)
  reply: (body: { digest: string; choice?: string; instance_id?: string; alive?: () => boolean; once?: boolean } & ({ keys: string[] } | { text: string })) => Promise<unknown>
  // (A text only pasted into a prompt's row that takes words, no Enter:
  // the conversation's only — see ownWords.ts.)
  fill?: (body: { digest: string; text: string; instance_id?: string }) => Promise<unknown>
  hasProc?: boolean
  agyTrust?: (body: { workspace_path: string; trust_digest: string; action: 'trust' | 'exit'; pid?: number; start?: number }) => Promise<{ ok?: boolean; action?: 'trust' | 'exit' }>
  agyDismissSurvey?: (body: { survey_digest: string; choice?: AgySurveyChoice; pid?: number; start?: number }) => Promise<{ ok?: boolean }>
  agyCloseDialog?: (body: { screen_digest: string; pid?: number; start?: number }) => Promise<unknown>
  skipUpdate?: (body: { update_digest: string; pid?: number; start?: number }) => Promise<{ ok?: boolean }>
  host?: { id: number; name: string } // (the host it runs on, where known)
  live?: { sid: string; allowPty?: boolean; press: () => Record<string, unknown> } // (Claude Code's / OpenCode's in the conversation: its terminal can be shown here: PanelWindow)
}

export function herdrTarget(sessionId: string, agent: HerdrAgent): ReplyTarget {
  const base = `/api/sessions/${sessionId}/herdr/panes/${encodeURIComponent(agent.pane_id)}`
  const convoBase = `/api/sessions/${sessionId}/conversation`
  const convoWho = { pane: agent.pane_id }
  const agentSession = typeof agent.session === 'string' && agent.session.trim() ? agent.session.trim() : undefined
  let lastPid: number | undefined
  let lastStart: number | undefined
  let lastSession: string | undefined
  const screen = async () => {
    const s = keepShown(await api<Screen>('GET', base + '/screen'))
    lastPid = typeof s.pid === 'number' && s.pid > 0 ? s.pid : undefined
    lastStart = typeof s.start === 'number' && s.start > 0 ? s.start : undefined
    lastSession = typeof s.session === 'string' && s.session.trim() ? s.session.trim() : undefined
    noteKeptScreen(sessionId, agent.pane_id, s.text, agent.agent)
    return s
  }
  const withProc = <T extends { pid?: number; start?: number }>(b: T) => {
    const { pid, start, ...rest } = b
    const resolvedPid = typeof pid === 'number' && pid > 0 ? pid : lastPid
    const resolvedStart = typeof start === 'number' && start > 0 ? start : lastStart
    const resolvedSession = agentSession || lastSession || '00000000-0000-0000-0000-000000000000'
    return {
      ...convoWho,
      session: resolvedSession,
      ...rest,
      ...(resolvedPid ? { pid: resolvedPid } : {}),
      ...(resolvedStart ? { start: resolvedStart } : {}),
    }
  }
  return {
    key: sessionId + ' ' + agent.pane_id,
    agent: agent.agent,
    screen,
    reply: async ({ alive, once, ...b }) => {
      const res = await steadily((x) => api('POST', base + '/reply', x), screen, b, alive, !once && agent.agent === 'claude')
      clearKeptScreen(sessionId, agent.pane_id)
      return res
    },
    agyTrust: (b) => api<{ ok?: boolean; action?: 'trust' | 'exit' }>('POST', convoBase + '/agy-trust', withProc(b)),
    agyDismissSurvey: (b) => api<{ ok?: boolean }>('POST', convoBase + '/agy-dismiss-survey', withProc(b)),
    agyCloseDialog: (b) => api('POST', convoBase + '/close-dialog', withProc(b)),
    skipUpdate: (b) => api<{ ok?: boolean }>('POST', convoBase + '/skip-update', withProc(b)),
  }
}

export function convoTarget(sessionId: string, bind: { pane: string; pid: number; start: number; session: string; agent?: string }, canFill = false): ReplyTarget {
  const base = `/api/sessions/${sessionId}/conversation`
  const who = { pane: bind.pane, pid: bind.pid, start: bind.start, session: bind.session }
  const cachePane = bind.pane || undefined
  // (Its screens kept, an answer refused as only a countdown on it went on
  // sent again: steadyReply.ts.)
  const screen = async () => {
    const s = keepShown(await api<Screen>('POST', base + '/screen', who))
    noteKeptScreen(sessionId, cachePane, s.text, bind.agent)
    return s
  }
  const withWho = <T extends { pid?: number; start?: number }>(b: T) => {
    const { pid, start, ...rest } = b
    return {
      ...who,
      ...rest,
      ...(typeof pid === 'number' && pid > 0 ? { pid } : {}),
      ...(typeof start === 'number' && start > 0 ? { start } : {}),
    }
  }
  return {
    key: [sessionId, bind.pane, bind.pid, bind.start, bind.session].join(' '),
    agent: bind.agent,
    hasProc: bind.pid > 0 && bind.start > 0,
    screen,
    // (Claude Code's alone count down: another's answers are not sent again — review587.)
    reply: async ({ alive, once, ...b }) => {
      const res = await steadily((x) => api('POST', base + '/reply', { ...who, ...x }), screen, b, alive, !once && bind.agent === 'claude')
      clearKeptScreen(sessionId, cachePane)
      return res
    },
    // (Claude Code's, in tmux and herdr: as tried — plans/5-claude-own-words.md.
    // Its tries made by ownWords.)
    fill: canFill && bind.agent === 'claude' ? (b) => api('POST', base + '/reply', { ...who, ...b, fill: true }) : undefined,
    agyTrust: (b) => api<{ ok?: boolean; action?: 'trust' | 'exit' }>('POST', base + '/agy-trust', withWho(b)),
    agyDismissSurvey: (b) => api<{ ok?: boolean }>('POST', base + '/agy-dismiss-survey', withWho(b)),
    agyCloseDialog: (b) => api('POST', base + '/close-dialog', withWho(b)),
    skipUpdate: (b) => api<{ ok?: boolean }>('POST', base + '/skip-update', withWho(b)),
    live: (bind.agent ?? 'claude') === 'claude' ? { sid: sessionId, press: () => who } : undefined,
  }
}

// What answering an agent takes: its screen as it is now, the choices on
// it, and sending keys or a line of text, which goes to the pane only if
// the screen is still the one shown.
// onLoaded: the screen has been shown (the request to answer has been seen).
// resizedAt: when the terminal's size last changed; herdr then redraws the
// pane, so the screen is read again a moment later.
// onSent: after an answer went through.
// quiet: no toast once sent (the card in the thread says so in its place).
export function useReply(
  target: ReplyTarget,
  {
    onLoaded,
    resizedAt,
    onSent,
    onStart,
    onRefreshStatus,
    onNotWaitingDismiss,
    guard,
    isBusy,
    quiet,
  }: {
    onLoaded?: () => void
    resizedAt?: number
    onSent: (meta?: { keys?: string[]; choice?: string; text?: string; sentScreen?: Screen }) => void
    onStart?: () => void
    onRefreshStatus?: () => void
    onNotWaitingDismiss?: () => void
    guard?: AskSubmitGuard
    isBusy?: () => boolean
    quiet?: boolean
  },
) {
  const toast = useToast()
  const base = target.key
  const targetRef = useRef(target)
  targetRef.current = target
  const [screen, setScreen] = useState<Screen | null>(null)
  const [failed, setFailed] = useState(false)
  const [reading, setReading] = useState(false) // the screen is being read (again)
  const [changed, setChanged] = useState<'' | 'changed' | 'answered' | 'prompt' | 'instance' | 'state' | 'menu' | 'unreadable'>('')
  const [notWaitingState, setNotWaitingState] = useState<'' | 'dismissed' | 'in_terminal'>('')
  const [busy, setBusy] = useState(false)
  const [sendingKey, setSendingKey] = useState<string | null>(null)
  const [error, setError] = useState('')
  // What is typed stays with the pane while the dialog is closed or its tab
  // is in the back (in memory, as the composer's drafts).
  const draftKey = target.key
  const [text, setTextState] = useState(() => getReplyDraft(draftKey))
  const [refusalCode, setRefusalCode] = useState('')
  const [refusalRecorded, setRefusalRecorded] = useState(false)
  const [forcedReadonly, setForcedReadonly] = useState(false)
  const prevBaseRef = useRef(base)
  const setText = (v: string) => {
    setTextState(v)
    keepReplyDraft(draftKey, v)
  }
  // (Words answered: let go of where still as they were sent — not those written meanwhile.)
  const clearIf = (words: string) => {
    if (normalizeInlineText(getReplyDraft(draftKey)).trim() === words) keepReplyDraft(draftKey, '')
    setTextState((v) => (normalizeInlineText(v).trim() === words ? '' : v))
  }
  const seq = useRef(0)
  const live = useRef(true) // an answer that comes back after closing is not shown
  const kept = useWhenGone()
  useEffect(() => {
    live.current = true
    kept.back()
    // (Sent to a tab behind: kept, its answer still shown — else busy for good; let go from there, not.)
    return () => kept.gone(() => void (live.current = false))
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])
  const loadedRef = useRef(onLoaded)
  loadedRef.current = onLoaded
  const startRef = useRef(onStart)
  startRef.current = onStart
  const refreshStatusRef = useRef(onRefreshStatus)
  refreshStatusRef.current = onRefreshStatus
  const notWaitingDismissRef = useRef(onNotWaitingDismiss)
  notWaitingDismissRef.current = onNotWaitingDismiss
  const guardRef = useRef(guard)
  guardRef.current = guard
  const isBusyRef = useRef(isBusy)
  isBusyRef.current = isBusy
  const inFlightRef = useRef(false)

  const load = async () => {
    const n = ++seq.current
    setFailed(false)
    setReading(true)
    try {
      const s = await targetRef.current.screen()
      if (n !== seq.current) return
      loadedRef.current?.()
      setScreen(s)
      setChanged('')
      setNotWaitingState('')
      setRefusalCode('')
      setRefusalRecorded(false)
      setError('')
    } catch (e) {
      if (n === seq.current) {
        if (e instanceof ApiError && isPaneOwnershipErrorCode(e.code)) {
          setError(errorText(e))
          readSessionsNow()
        }
        setFailed(true)
      }
    } finally {
      if (n === seq.current && live.current) setReading(false)
    }
  }
  useEffect(() => {
    if (prevBaseRef.current !== base) {
      prevBaseRef.current = base
      setScreen(null)
      setForcedReadonly(false)
    }
    setNotWaitingState('')
    void load()
    return () => {
      seq.current++
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [base])
  const busyRef = useRef(false)
  busyRef.current = busy || inFlightRef.current
  const firstSize = useRef(resizedAt)
  useEffect(() => {
    if (!resizedAt || resizedAt === firstSize.current) return
    const tm = window.setTimeout(() => {
      if (!busyRef.current) void load()
    }, 800)
    return () => clearTimeout(tm)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [resizedAt])

  // On a `not_waiting` refusal, immediately refresh agent status and re-read the
  // terminal screen: if the prompt is gone, collapse the card; if the terminal
  // still shows the prompt, guide the user to choose directly in the terminal.
  const handleNotWaiting = async (recorded = false) => {
    const n = ++seq.current
    refreshStatusRef.current?.()
    let fresh: Screen | null = null
    try {
      fresh = await targetRef.current.screen()
    } catch {
      fresh = null
    }
    if (!live.current || n !== seq.current) return
    if (classifyNotWaitingScreen(fresh, targetRef.current.agent) === 'in_terminal' && fresh) {
      setScreen(fresh)
      setChanged('')
      setNotWaitingState('in_terminal')
      setError(appendRefusalRecorded(t('reply.notDeliveredInTerminal'), recorded))
    } else {
      setChanged('')
      setNotWaitingState('dismissed')
      setError(appendRefusalRecorded(t('reply.notWaiting'), recorded))
      notWaitingDismissRef.current?.()
    }
  }

  const send = async (body: ({ keys: string[]; choice?: string; choiceKey?: string } | { text: string })) => {
    if (!screen || inFlightRef.current || busy || isBusyRef.current?.()) return
    if (guardRef.current && !guardRef.current.canSubmit()) return
    guardRef.current?.markSubmit()
    inFlightRef.current = true
    startRef.current?.()
    setBusy(true)
    setError('')
    setRefusalCode('')
    setRefusalRecorded(false)
    setNotWaitingState('')
    const sentScreen = screen
    const chosenKey = 'keys' in body ? (body.choiceKey ?? (body.keys.length === 1 ? body.keys[0] : null)) : null
    setSendingKey(chosenKey)
    seq.current++ // a refresh still on its way must not replace what this answer meets
    setReading(false)
    try {
      const apiBody = 'keys' in body
        ? { keys: body.keys, ...(body.choice ? { choice: body.choice } : {}) }
        : { text: body.text }
      await targetRef.current.reply({
        digest: sentScreen.digest,
        ...(sentScreen.instance_id ? { instance_id: sentScreen.instance_id } : {}),
        alive: () => live.current,
        ...apiBody,
      })
      // The text sent goes from what is kept for the pane (not a newer one
      // typed while this answer was on its way).
      if ('text' in body && normalizeInlineText(getReplyDraft(draftKey)).trim() === body.text) {
        keepReplyDraft(draftKey, '')
        // (Shown too, not only kept: the next question here starts empty.)
        if (live.current) setTextState((v) => (normalizeInlineText(v).trim() === body.text ? '' : v))
      }
      if (!quiet) toast(t('reply.sent'))
      if (live.current) {
        onSent(
          'keys' in body
            ? { keys: body.keys, choice: body.choice, sentScreen }
            : { text: body.text, sentScreen },
        )
      }
    } catch (e) {
      guardRef.current?.reset?.()
      if (!live.current) return
      const recorded = isRefusalRecorded(e)
      setRefusalRecorded(recorded)
      if (isCorraldUnknownResult(e)) {
        setRefusalCode('corrald_unknown_result')
        setError(appendRefusalRecorded(t('corrald.unknownResult'), recorded))
      } else if (e instanceof ApiError && (e.code === 'partial_sent' || e.code === 'typed_not_sent' || e.code === 'typed_check_failed')) {
        setRefusalCode(e.code)
        setError(askRefusalText(e))
      } else if (e instanceof ApiError && e.code === 'menu_changed') {
        setRefusalCode('menu_changed')
        setChanged('menu')
      } else if (e instanceof ApiError && e.code === 'menu_unreadable') {
        setRefusalCode('menu_unreadable')
        setChanged('unreadable')
      } else if (
        e instanceof ApiError &&
        (e.code === 'screen_changed' ||
          e.code === 'already_answered' ||
          e.code === 'prompt_changed' ||
          e.code === 'instance_changed' ||
          e.code === 'state_changed')
      ) {
        setRefusalCode(e.code)
        const nextChanged =
          e.code === 'already_answered'
            ? 'answered'
            : e.code === 'prompt_changed'
              ? 'prompt'
              : e.code === 'instance_changed'
                ? 'instance'
                : e.code === 'state_changed'
                  ? 'state'
                  : 'changed'
        // (herdr's answer says the screen as it is now; the conversation's is read anew.)
        const extraInst = typeof e.extra.instance_id === 'string' ? e.extra.instance_id : undefined
        const extraLogCmd = typeof e.extra.log_command === 'string' ? e.extra.log_command : undefined
        const extraFocused = typeof e.extra.focused_choice === 'string' ? e.extra.focused_choice : undefined
        const extraAnsi = typeof e.extra.ansi_text === 'string' ? e.extra.ansi_text : undefined
        const needsInst = targetRef.current.agent === 'claude' || targetRef.current.agent === 'codex' || targetRef.current.agent === 'opencode' || targetRef.current.agent === 'agy' || !targetRef.current.agent
        const needsFocused = targetRef.current.agent === 'opencode'
        if (typeof e.extra.digest === 'string' && (extraInst || !needsInst) && (extraFocused || !needsFocused)) {
          setScreen(
            keepShown({
              text: String(e.extra.text ?? ''),
              ...(extraAnsi ? { ansi_text: extraAnsi } : {}),
              digest: e.extra.digest,
              cut: e.extra.cut === true,
              ...(extraInst ? { instance_id: extraInst } : {}),
              ...(extraLogCmd ? { log_command: extraLogCmd } : {}),
              ...(extraFocused ? { focused_choice: extraFocused } : {}),
            }),
          )
        } else {
          void load().then(() => {
            if (live.current) {
              setChanged(nextChanged)
              setRefusalRecorded(recorded)
            }
          })
        }
        setChanged(nextChanged)
      } else if (e instanceof ApiError && (isPaneOwnershipErrorCode(e.code) || e.code === 'agent_changed')) {
        setRefusalCode(e.code)
        readSessionsNow()
        setError(appendRefusalRecorded(errorText(e), recorded))
      } else if (e instanceof ApiError && e.code === 'not_waiting') {
        setRefusalCode('not_waiting')
        void handleNotWaiting(recorded)
      } else if (e instanceof ApiError && e.code === 'cannot_verify') {
        setRefusalCode('cannot_verify')
        setError(askRefusalText(e))
      } else if (e instanceof ApiError && e.code === 'approval_terminal_only') {
        setForcedReadonly(true)
        setRefusalCode('approval_terminal_only')
        setError(askRefusalText(e))
        setScreen((prev) => ({
          ...(prev ?? { text: '', digest: '' }),
          approval_readonly: true,
          approval_readonly_reason: 'approval_terminal_only',
          approval_summary: null,
        }))
        void load()
      } else if (e instanceof ApiError && (e.code === 'herdr_busy' || e.code === 'busy')) {
        setRefusalCode(e.code)
        setError(appendRefusalRecorded(t('reply.busy'), recorded))
      } else {
        setRefusalCode(e instanceof ApiError ? e.code : '')
        setError(appendRefusalRecorded(errorText(e), recorded))
      }
    } finally {
      inFlightRef.current = false
      if (live.current) {
        setBusy(false)
        setSendingKey(null)
      }
    }
  }
  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (inFlightRef.current || busy || isBusyRef.current?.()) return
    const v = normalizeInlineText(text).trim()
    if (v) void send({ text: v })
  }
  const opts = screen ? choices(screen.ansi_text || screen.text, target.agent) : []
  return { screen, setScreen, failed, reading, changed, notWaitingState, refusalCode, refusalRecorded, forcedReadonly, setForcedReadonly, sendingKey, handleNotWaiting, busy, inFlight: () => inFlightRef.current, error, text, setText, clearIf, load, send, submit, opts }
}


// Answer an agent in a herdr pane: its screen as it is now, the choices on
// it, Enter, Esc, or a line of text (see useReply).
export function ReplyDialog({ sessionId, agent, onLoaded, onClose, onOpenTerminal, resizedAt }: { sessionId: string; agent: HerdrAgent; onLoaded?: () => void; onClose: () => void; onOpenTerminal?: () => void; resizedAt?: number }) {
  const openTerminal = onOpenTerminal
  const lastSubmitAt = useRef(0)
  const submitGuard: AskSubmitGuard = {
    canSubmit: () => !isAskCooldownActive(lastSubmitAt.current, Date.now()),
    markSubmit: () => {
      lastSubmitAt.current = Date.now()
    },
    reset: () => {
      lastSubmitAt.current = 0
    },
  }
  const isDialogBusyRef = useRef<() => boolean>(() => false)
  const fastReloadTimersRef = useRef<number[]>([])
  const loadDialogRef = useRef<() => Promise<void>>(async () => {})
  useEffect(() => {
    return () => {
      for (const id of fastReloadTimersRef.current) window.clearTimeout(id)
      fastReloadTimersRef.current = []
    }
  }, [])
  const targetKey = `${sessionId}\0${agent.pane_id}\0${agent.agent}\0${agent.session ?? ''}`
  const targetCacheRef = useRef<{ key: string; target: ReplyTarget } | null>(null)
  if (!targetCacheRef.current || targetCacheRef.current.key !== targetKey) {
    targetCacheRef.current = { key: targetKey, target: herdrTarget(sessionId, agent) }
  }
  const target = targetCacheRef.current.target
  const { screen, setScreen, failed, reading, changed, notWaitingState, refusalCode, refusalRecorded, forcedReadonly, setForcedReadonly, handleNotWaiting, busy: replying, inFlight: replyInFlight, error, text, clearIf, setText, load, send, submit, opts } = useReply(target, {
    onLoaded,
    resizedAt,
    onSent: (meta) => {
      if (agent.agent === 'agy' && meta && isAgyIntermediateReply(meta.sentScreen?.text, meta)) {
        for (const id of fastReloadTimersRef.current) window.clearTimeout(id)
        fastReloadTimersRef.current = [
          window.setTimeout(() => void loadDialogRef.current(), 120),
          window.setTimeout(() => void loadDialogRef.current(), 350),
        ]
        return
      }
      onClose()
    },
    guard: submitGuard,
    isBusy: () => isDialogBusyRef.current(),
  })
  loadDialogRef.current = load
  // (Open still: a Codex answer in the person's words goes no further once it is closed — review p11-6.)
  const openNow = useRef(true)
  useEffect(() => {
    openNow.current = true
    return () => {
      openNow.current = false
    }
  }, [])
  // Display the exact screen-derived options that Go verifies and submits
  // (never rewrite persistent-allow rules to differ from the backend target).
  const activeOpts = opts
  const confirm = useConfirm(screen, activeOpts, (keys, choice) => void send(choice ? { keys, choice } : { keys }), undefined, () => !isDialogBusyRef.current() && submitGuard.canSubmit())
  const pre = useRef<HTMLPreElement>(null)
  const [screenOpen, setScreenOpen] = useState(false) // (a menu read off it: the screen behind a button)
  const [agyExpandedFields, setAgyExpandedFields] = useState<Set<string>>(() => new Set())
  // The end of the screen is where the question is; where the screen is
  // all that says what is asked, its start is where that begins.
  useLayoutEffect(() => {
    if (pre.current) pre.current.scrollTop = whole ? 0 : pre.current.scrollHeight
  }, [screen, screenOpen])

  const asked = screen && agent.agent === 'codex' ? codexAsk(screen.text) : null
  const askedMenu = screen && agent.agent === 'codex' ? codexMenu(screen.text) : null
  const codexPartial = !!(asked?.scrolled || askedMenu?.scrolled)
  // (Only a question of Claude Code's is all its choices: anything else, what
  // it asks to be allowed shows first, as read, else the screen.)
  const block = screen ? promptBlock(screen.text) : null
  // (What is asked not read off it, all of it: a long patch's start is above its last lines.)
  const whole = !!screen && !block && !asked && !folds(screen)
  // (Only the prompt as the terminal draws it, without the input box and status bar under it.)
  // (The whole prompt, however long: the box scrolls. Only a screen with no
  // prompt found on it is cut to its last lines.)
  const region = screen ? promptRegion(screen.text) : { lines: [], found: false }
  const dialogLines = trimPlainLines(whole || region.found ? region.lines : region.lines.slice(-shownLines))
  const agyBound = agent.agent === 'agy' && Boolean(screen?.instance_id)
  const agyLogAsks = agyBound && Array.isArray(screen?.log_asks) && screen.log_asks.length > 0 ? screen.log_asks : null
  const agyAskInfo =
    agyLogAsks && screen && typeof resolveAgyActiveAsk === 'function'
      ? resolveAgyActiveAsk(screen, region.lines)
      : null
  const agyHasToolPayload =
    agyBound &&
    !agyLogAsks &&
    ((!!screen?.log_tool_input && typeof screen.log_tool_input === 'object' && !Array.isArray(screen.log_tool_input)) ||
      screen?.log_tool_input_truncated === true)
  const agyToolInput =
    agyHasToolPayload && screen && typeof resolveEffectiveAgyToolInput === 'function'
      ? resolveEffectiveAgyToolInput(screen)
      : null
  const agyToolView =
    agyToolInput && typeof formatToolApprovalView === 'function'
      ? formatToolApprovalView(screen?.log_tool_name || 'tool', agyToolInput, (k) => t(k))
      : null
  const agyVisibleFields = agyToolView
    ? agyToolView.fields.filter((f) => !(screen?.log_bypass_sandbox && f.key === 'bypass_sandbox'))
    : []
  const agyTruncatedTargetless =
    agyBound &&
    !agyLogAsks &&
    screen?.log_tool_input_truncated === true &&
    !(agyToolView && agyToolView.fields.length > 0) &&
    !screen?.log_command?.trim() &&
    !(block && block.lines.length > 0)
  const hasAgyStructured = Boolean(agyHasToolPayload || agyAskInfo)
  const dialogOpts = (() => {
    if (!agyAskInfo || !agyAskInfo.ask.options?.length) return activeOpts
    const stripOpt = (s: string) => s.replace(/^\[[ ✔✓xX]\]\s+/, '').trim()
    const matchOpt = (optLabel: string, askOptLabel: string) => {
      const a = stripOpt(optLabel).toLowerCase()
      const b = askOptLabel.trim().toLowerCase()
      if (!a || !b) return false
      if (a === b) return true
      const p = a.replace(/(?:\.\.\.|…)+$/, '').trim()
      return p.length >= 2 && (a.endsWith('…') || a.endsWith('...')) && b.startsWith(p)
    }
    const askOpts = agyAskInfo.ask.options
    return activeOpts.map((o, i) => {
      const atI = askOpts[i]
      const matched = (atI && matchOpt(o.label, atI.label) ? atI : null) ?? askOpts.find((c) => matchOpt(o.label, c.label))
      if (!matched?.description) return o
      if (!o.desc || o.desc.endsWith('…') || o.desc.endsWith('...') || matched.description.length > o.desc.length) {
        return { ...o, desc: matched.description }
      }
      return o
    })
  })()
  const title = agent.agent || t('reply.terminal')
  const agyProactiveSurvey =
    agent.agent === 'agy' &&
    !!screen &&
    screen.proactive_feedback === true &&
    typeof screen.survey_digest === 'string' &&
    screen.survey_digest.trim().length > 0
  const agyWorkspaceTrustReady =
    (agent.agent === 'agy' || agent.agent === 'claude' || agent.agent === 'codex') &&
    !!screen &&
    screen.prompt_kind === 'agy_workspace_trust' &&
    !screen.approval_readonly &&
    typeof screen.workspace_path === 'string' &&
    screen.workspace_path.trim().length > 0 &&
    typeof screen.trust_digest === 'string' &&
    screen.trust_digest.trim().length > 0
  const startupUpdateReady =
    !!screen &&
    screen.prompt_kind === 'startup_update' &&
    !screen.approval_readonly &&
    typeof screen.update_digest === 'string' &&
    screen.update_digest.trim().length > 0
  const readonlyReason = screen?.approval_readonly_reason
  const agySpecialReadonlyReason =
    readonlyReason === 'subagent_view' || readonlyReason === 'workspace_trust'
      ? readonlyReason
      : readonlyReason === 'subagent_detail' || readonlyReason === 'transcript_view'
        ? readonlyReason
        : null
  const readonlyApproval =
    !agyProactiveSurvey &&
    !agyWorkspaceTrustReady &&
    !startupUpdateReady &&
    (forcedReadonly ||
      refusalCode === 'approval_terminal_only' ||
      agySpecialReadonlyReason !== null ||
      agyTruncatedTargetless ||
      shouldShowReadonlyApproval(agent.agent, screen))
  const serverScreenNotReady =
    !agyProactiveSurvey &&
    !agyWorkspaceTrustReady &&
    !startupUpdateReady &&
    !readonlyApproval &&
    !!screen &&
    screen.screen_not_ready === true &&
    !failed
  const loadModalNow = useRef(load)
  loadModalNow.current = load
  useEffect(() => {
    if (!serverScreenNotReady) return
    let stopped = false
    let timer: ReturnType<typeof setTimeout> | undefined
    const delays = [350, 650, 1000, 1500, 3000]
    let stepIdx = 0
    const next = () => {
      const ms = delays[Math.min(stepIdx, delays.length - 1)]
      stepIdx++
      timer = setTimeout(() => {
        if (stopped) return
        if (document.hidden) return next()
        void Promise.resolve(loadModalNow.current()).finally(() => !stopped && next())
      }, ms)
    }
    next()
    return () => {
      stopped = true
      clearTimeout(timer)
    }
  }, [serverScreenNotReady])
  const dv = screen && agent.agent === 'devin' ? devinAsk(screen.text) : null
  const agyWriteInOpen = agent.agent === 'agy' && isAgyWriteInOpen(screen?.text)
  const agyWriteInInputRef = useRef<HTMLInputElement>(null)
  useEffect(() => {
    if (agyWriteInOpen && !isTouchOnly) {
      agyWriteInInputRef.current?.focus()
    }
  }, [agyWriteInOpen, screen?.digest])
  const securityWarning =
    (typeof screen?.security_warning === 'string' && screen.security_warning.trim()) ||
    (agent.agent === 'agy' ? extractAgySecurityWarning(screen?.text) : '')
  const q = asked ? asked.question : dv ? dv.title : (screen ? question(screen.text) : '') || block?.question || ''
  const nonToolStartup = !!screen && isNonToolStartupMenu(screen.text, agent.agent)
  const termOnlyReason = !!screen && opts.length === 0 ? terminalOnlyStartupReason(screen.text) : null
  const escAction = screen ? escActionOf(screen.text, agent.agent) : 'reject'
  const questionOnly = !!screen && folds(screen)
  // (A Codex question: the person's own words as "None of the above"'s, or as
  // a note to the choice clicked — as in the chat's card, codexAnswer.ts.)
  const [own, setOwn] = useState<{ busy: boolean; error: string; stuck: string }>({ busy: false, error: '', stuck: '' })
  const ownBusyRef = useRef(false)
  const busy = replying || own.busy // (Enter, Esc and the rest wait for it too — review p11-5)
  isDialogBusyRef.current = () => replyInFlight() || ownBusyRef.current || busy
  const askedKey = screen && agent.agent === 'codex' ? codexQuestionKey(screen.text) : null
  // (Not known what came of the last on a question: the words go nowhere from
  // here — not as a note to whichever choice the cursor is on — while no other
  // question is told apart on its screen, its notes being written there say —
  // review p11-1, p11b-1, p11b-3.)
  const cxStuck = !!own.stuck && (askedKey === null || askedKey === own.stuck)
  const cxq = asked?.kind === 'question' || cxStuck
  const cxOther = cxq ? opts.find((o) => /^None of the above\b/i.test(o.label)) : undefined
  const cleanText = normalizeInlineText(text).trim()
  const cxWords = cxq && !cxStuck ? cleanText : ''
  const codexOwn = (n: number, words: string) => {
    if (!screen || busy || isDialogBusyRef.current() || !askedKey || !submitGuard.canSubmit()) return
    submitGuard.markSubmit()
    ownBusyRef.current = true
    const q = askedKey
    setOwn({ busy: true, error: '', stuck: '' })
    codexAnswerWith(target, screen, n, words, () => openNow.current && document.visibilityState === 'visible')
      .then(() => {
        ownBusyRef.current = false
        clearIf(words)
        setOwn({ busy: false, error: '', stuck: '' })
        onClose()
      })
      .catch((e) => {
        ownBusyRef.current = false
        submitGuard.reset?.()
        if (e instanceof ApiError && e.code === 'not_waiting') {
          setOwn({ busy: false, error: '', stuck: '' })
          void handleNotWaiting()
          return
        }
        if (e instanceof ApiError && e.code === 'approval_terminal_only') {
          setForcedReadonly?.(true)
          setScreen((prev) => ({
            ...(prev ?? { text: '', digest: '' }),
            approval_readonly: true,
            approval_readonly_reason: 'approval_terminal_only',
            approval_summary: null,
          }))
          setOwn({ busy: false, error: askRefusalText(e), stuck: '' })
          void load()
          return
        }
        if (isCorraldUnknownResult(e)) {
          setOwn({ busy: false, error: t('corrald.unknownResult'), stuck: q })
        } else if (e instanceof ApiError && e.status >= 400 && e.status < 500) {
          if (isPaneOwnershipErrorCode(e.code) || e.code === 'agent_changed') readSessionsNow()
          setOwn({ busy: false, error: askRefusalText(e), stuck: '' })
        } else {
          setOwn({ busy: false, error: t(e instanceof CodexNotAsShown ? 'reply.changed' : e instanceof MaybeAnswered ? 'own.maybeSent' : 'own.codexMoved'), stuck: e instanceof CodexNotAsShown ? '' : q })
        }
        void load()
      })
  }
  const refreshDialog = () => {
    readSessionsNow()
    void load()
  }
  return (
    <Dialog title={t('reply.title', { agent: title })} onClose={onClose} className="reply-dialog" icon={<MessageCircleReply size={18} />} dialogProps={{ 'aria-busy': busy }}>
      {agent.title && <p className="hint reply-sub">{agent.title}</p>}
      {agyProactiveSurvey && screen?.survey_digest ? (
        <AgyProactiveFeedbackCard
          surveyDigest={screen.survey_digest}
          onSubmitChoice={async (choice) => {
            await target.agyDismissSurvey?.({ survey_digest: screen.survey_digest!, ...(choice && choice !== '0' ? { choice } : {}), ...screenProc(screen) })
            readSessionsNow()
            await load()
          }}
          onOpenTerminal={openTerminal}
          onRefresh={refreshDialog}
          inDialog
        />
      ) : agyWorkspaceTrustReady && screen?.workspace_path && screen?.trust_digest ? (
        <AgyWorkspaceTrustCard
          agent={agent.agent}
          workspacePath={screen.workspace_path}
          trustDigest={screen.trust_digest}
          onSubmit={async (action) => {
            await target.agyTrust?.({ workspace_path: screen.workspace_path!, trust_digest: screen.trust_digest!, action, ...screenProc(screen) })
            readSessionsNow()
            onClose()
          }}
          onOpenTerminal={openTerminal}
          onRefresh={refreshDialog}
          inDialog
        />
      ) : startupUpdateReady && screen?.update_digest ? (
        <StartupUpdateSkipCard
          agent={agent.agent}
          updateTitle={screen.update_title}
          updateDigest={screen.update_digest}
          onSkip={async () => {
            await target.skipUpdate?.({ update_digest: screen.update_digest!, ...screenProc(screen) })
            readSessionsNow()
            onClose()
          }}
          onOpenTerminal={openTerminal}
          onRefresh={refreshDialog}
          inDialog
        />
      ) : readonlyApproval ? (
        !screen && !failed ? (
          <p className="convo-ask-sent" role="status">{t('common.loading')}</p>
        ) : agySpecialReadonlyReason ? (
          <AgySpecialReadonlyCard
            reason={agySpecialReadonlyReason}
            screenDigest={screen?.screen_digest}
            onCloseDialog={
              target.agyCloseDialog &&
              screen?.screen_digest &&
              typeof screen?.pid === 'number' &&
              screen.pid > 0 &&
              typeof screen?.start === 'number' &&
              screen.start > 0
                ? async (sd) => {
                    await target.agyCloseDialog!({
                      screen_digest: sd,
                      pid: screen.pid,
                      start: screen.start,
                    })
                    readSessionsNow()
                    void load()
                  }
                : undefined
            }
            onOpenTerminal={openTerminal}
            inDialog
          />
        ) : (
          <ReadonlyApprovalCard
            agent={agent.agent}
            summary={failed ? null : screen?.approval_summary}
            asks={failed ? null : screen?.approval_summary?.asks}
            onOpenTerminal={openTerminal}
            inDialog
          />
        )
      ) : failed ? (
        <LoadError onRetry={() => void load()} />
      ) : serverScreenNotReady ? (
        <div className="convo-ask-conflict" role="status">
          <p className="convo-ask-conflict-text">{t('error.screen_not_ready')}</p>
          {openTerminal && (
            <div className="convo-ask-conflict-actions">
              <button
                type="button"
                className="btn btn-sm convo-ask-act"
                onClick={() => openTerminal()}
              >
                {t('reply.answerInTerminal')}
              </button>
            </div>
          )}
        </div>
      ) : (
        <>
          {/* (A menu read off it: its question and choices first, the screen
              behind a button; else the screen, to answer from.) */}
          {screen?.cut && <p className="reply-changed" role="alert">{t('reply.cut')}</p>}
          {opts.length > 0 && (agyAskInfo?.ask.question || q || block?.agent || (agyHasToolPayload && screen?.log_tool_name)) && (
            <p className="reply-q">
              {agyAskInfo?.ask.question
                ? agyAskInfo.ask.question
                : block?.agent
                  ? formatScreenSubagentHeading(block, t)
                  : block && /^Bash command$/i.test(block.head) && /^Do you want to proceed\?$/i.test(q)
                    ? t('convo.askRun')
                    : q
                      ? questionText(q)
                      : t('permHook.toolApproval', { tool: screen?.log_tool_name || 'tool' })}
            </p>
          )}
          {agyAskInfo && (agyAskInfo.ask.header || agyAskInfo.total > 1 || agyAskInfo.ask.multi) && (
            <div className="convo-ask-agy-meta" data-agy-structured="ask">
              {agyAskInfo.ask.header && <span className="convo-ask-agy-pill">{agyAskInfo.ask.header}</span>}
              {agyAskInfo.total > 1 && <span className="convo-ask-of">{t('convo.askQuestionOf', { i: agyAskInfo.index + 1, n: agyAskInfo.total })}</span>}
              {agyAskInfo.ask.multi && <span className="convo-ask-agy-pill">{t('convo.agyMultiSelectHint')}</span>}
            </div>
          )}
          {/* (What a permission asks to be allowed, before its choices.) */}
          {securityWarning && (
            <div className="convo-ask-security-warn" role="note">
              <ShieldAlert size={15} className="convo-ask-security-warn-ic" aria-hidden="true" />
              <p className="convo-ask-security-warn-text">{securityWarning}</p>
            </div>
          )}
          {agyHasToolPayload ? (
            <div className="convo-ask-asked convo-ask-agy-structured" data-agy-structured="tool">
              {(screen?.log_tool_name || screen?.log_bypass_sandbox) && (
                <div className="convo-ask-agy-head">
                  {screen?.log_tool_name && (
                    <code className="convo-ask-ro-code convo-ask-agy-tool" data-agy-tool-name={screen.log_tool_name}>
                      {screen.log_tool_name}
                    </code>
                  )}
                  {screen?.log_bypass_sandbox && (
                    <span className="convo-ask-bypass-badge" role="note" data-bypass-sandbox="true">
                      {t('permHook.field.bypass_sandbox')}
                    </span>
                  )}
                </div>
              )}
              {(agyToolView?.description || screen?.log_description) && (
                <p className="convo-ask-desc">{agyToolView?.description || screen?.log_description}</p>
              )}
              {agyVisibleFields.length > 0 && (
                <div className="convo-ask-fields">
                  {agyVisibleFields.map((field, idx) => {
                    const fieldKey = `${screen?.instance_id ?? screen?.digest ?? ''}:${idx}`
                    const expanded = agyExpandedFields.has(fieldKey)
                    const shownText = field.collapsible && !expanded ? field.preview : field.value
                    return (
                      <div key={idx} className="convo-ask-field">
                        <div className="convo-ask-field-head">
                          <span className={'convo-ask-field-label' + (field.isRawLabel ? ' is-raw' : '')}>{field.label}</span>
                          {field.collapsible && (
                            <button
                              type="button"
                              className="link-btn convo-ask-expand-btn"
                              aria-expanded={expanded}
                              onClick={() =>
                                setAgyExpandedFields((prev) => {
                                  const next = new Set(prev)
                                  if (next.has(fieldKey)) next.delete(fieldKey)
                                  else next.add(fieldKey)
                                  return next
                                })
                              }
                            >
                              {expanded ? t('permHook.collapse') : t('permHook.showFull', { n: field.totalChars })}
                            </button>
                          )}
                        </div>
                        {field.code ? (
                          <pre className={'convo-pre convo-ask-block' + (expanded ? ' is-expanded' : '')}>{shownText}</pre>
                        ) : (
                          <p className="convo-ask-desc">{shownText}</p>
                        )}
                      </div>
                    )
                  })}
                </div>
              )}
              {screen?.log_tool_input_truncated && block && block.lines.length > 0 && (
                <Asked lines={block.lines} reason={block.reason} desc={block.desc} notes={block.notes} promptNote={block.promptNote} commandClipped={block.commandClipped} onOpenTerminal={openTerminal} />
              )}
              {screen?.log_tool_input_truncated && (
                <p className="convo-ask-note" role="note" data-tool-input-truncated="true">
                  {t('convo.agyToolInputTruncated')}
                </p>
              )}
            </div>
          ) : (
            <>
              {opts.length > 0 && block && <Asked lines={block.lines} reason={block.reason} desc={block.desc} notes={block.notes} promptNote={block.promptNote} commandClipped={block.commandClipped} onOpenTerminal={openTerminal} />}
              {opts.length > 0 && !block && asked && asked.kind !== 'question' && (asked.lines.length > 0 || !!asked.reason) && <Asked lines={asked.lines} reason={asked.reason} commandClipped={asked.commandClipped} onOpenTerminal={openTerminal} />}
            </>
          )}
          {opts.length > 0 && codexPartial && (
            <div className="convo-ask-conflict" role="note">
              <p className="convo-ask-conflict-text">{t('convo.askMenuPartial')}</p>
              {openTerminal && (
                <div className="convo-ask-conflict-actions">
                  <button type="button" className="btn btn-sm convo-ask-act" onClick={openTerminal}>
                    {t('panel.full')}
                  </button>
                </div>
              )}
            </div>
          )}
          {opts.length > 0 && dv && dv.lines.length > 0 && <Asked lines={dv.lines} />}
          {termOnlyReason && (
            <div className="convo-ask-conflict" role="note">
              <p className="convo-ask-conflict-text">{t(termOnlyReason === 'relogin' ? 'convo.startupReloginTerminal' : 'convo.startupSetupTerminal')}</p>
              {openTerminal && (
                <div className="convo-ask-conflict-actions">
                  <button type="button" className="btn btn-sm convo-ask-act" onClick={openTerminal}>
                    {t('reply.answerInTerminal')}
                  </button>
                </div>
              )}
            </div>
          )}
          {(opts.length === 0 || screenOpen || (!hasAgyStructured && !block && !asked && !dv && !questionOnly)) && (
            <div className="reply-screen-wrap">
              <pre className="reply-screen" ref={pre} tabIndex={0} aria-label={t('reply.screen')} aria-busy={reading} style={{ '--cols': screenColsOf(dialogLines) } as CSSProperties}>
                {screen ? (dialogLines.length ? <ScreenText lines={dialogLines} /> : t('reply.blank')) : t('common.loading')}
              </pre>
              <button type="button" className={'icon-btn reply-refresh' + (reading ? ' reading' : '')} onClick={() => void load()} disabled={busy || reading} aria-label={t('reply.refresh')} title={t('reply.refresh')}>
                <RotateCw size={16} />
              </button>
            </div>
          )}
          {changed === 'menu' || changed === 'unreadable' ? (
            <div className="convo-ask-conflict" role="alert">
              <p className="convo-ask-conflict-text">{appendRefusalRecorded(t(changed === 'unreadable' ? 'reply.menuUnreadable' : 'reply.menuChanged'), refusalRecorded)}</p>
              <button type="button" className="btn btn-sm convo-ask-act" onClick={() => void load()} disabled={busy || reading}>
                {t('reply.rechoose')}
              </button>
            </div>
          ) : changed ? (
            <p className="reply-changed" role="alert">
              {appendRefusalRecorded(
                t(
                  changed === 'answered'
                    ? 'reply.answered'
                    : changed === 'prompt'
                      ? 'reply.promptChanged'
                      : changed === 'instance'
                        ? 'reply.instanceChanged'
                        : changed === 'state'
                          ? 'reply.stateChanged'
                          : 'reply.changed',
                ),
                refusalRecorded,
              )}
            </p>
          ) : null}
          {(error || own.error) &&
            (notWaitingState === 'in_terminal' && !own.error ? (
              <div className="convo-ask-conflict" role="alert">
                <p className="convo-ask-conflict-text">{error}</p>
                {openTerminal ? (
                  <div className="convo-ask-conflict-actions">
                    <button type="button" className="btn btn-sm convo-ask-act" onClick={openTerminal}>
                      {t('reply.answerInTerminal')}
                    </button>
                  </div>
                ) : !screenOpen && opts.length > 0 && (block || questionOnly) ? (
                  <button type="button" className="btn btn-sm convo-ask-act" onClick={() => setScreenOpen(true)}>
                    {t('reply.showScreen')}
                  </button>
                ) : null}
              </div>
            ) : !own.error &&
              openTerminal &&
              (refusalCode === 'approval_terminal_only' ||
                refusalCode === 'cannot_verify' ||
                refusalCode === 'menu_unreadable' ||
                refusalCode === 'partial_sent' ||
                refusalCode === 'typed_not_sent' ||
                refusalCode === 'typed_check_failed' ||
                refusalCode === 'corrald_unknown_result') ? (
              <div className="convo-ask-conflict" role="alert">
                <p className="convo-ask-conflict-text">{error}</p>
                <div className="convo-ask-conflict-actions">
                  <button type="button" className="btn btn-sm convo-ask-act" onClick={openTerminal}>
                    {t('reply.answerInTerminal')}
                  </button>
                </div>
              </div>
            ) : (
              <p className="err" role="alert">
                {own.error || error}
              </p>
            ))}
          {dialogOpts.length > 0 && (
            <div className="reply-choices" role="group" aria-label={t('reply.choices')}>
              {dialogOpts.map((o) => {
                const c = choiceText(o.label)
                const lasts = lasting(o.label)
                const danger = lasts === 'danger'
                return (
                  <button key={o.key} type="button" className={'reply-choice' + (danger ? ' is-danger' : '') + (confirm.asked === o.key ? ' is-confirm' : '')} disabled={!screen || busy || changed === 'menu' || changed === 'unreadable' || !!o.truncated} onClick={() => !busy && !o.truncated && (cxWords ? codexOwn(Number(o.key), cxWords) : confirm.choose(o.key))}>
                    <span className="reply-key" aria-hidden="true">{o.key}</span>
                    {/* (Its words as Claude Code wrote them, where shown in Chinese: on a pointer's rest.) */}
                    <span className="reply-what" title={c.original || undefined}>
                      <span className="reply-label">{c.text}</span>
                      {o.desc && <span className="reply-desc">{o.desc}</span>}
                      {lasts && (
                        <span className={'reply-desc ' + (danger ? 'is-danger' : 'is-lasting')}>
                          {t(confirm.asked === o.key ? (danger ? 'convo.askDangerConfirm' : 'convo.askConfirm') : danger ? 'convo.askDanger' : lasts === 'rule' ? 'convo.askRule' : lasts === 'install' ? 'convo.askInstall' : 'convo.askMode')}
                        </span>
                      )}
                    </span>
                  </button>
                )
              })}
            </div>
          )}
          {agent.agent === 'agy' &&
            !agyWriteInOpen &&
            activeOpts.length > 0 &&
            activeOpts.some((o) => /^\[[ ✔✓xX]\]\s/.test(o.rawLabel ?? o.label)) &&
            !activeOpts.some((o) => /^(?:Submit(?:\s+All)?|Next)$/i.test((o.rawLabel ?? o.label).trim())) && (
            <div className="reply-keys">
              <button
                type="button"
                className="btn btn-primary btn-sm"
                data-agy-submit-multi="true"
                disabled={!screen || busy || changed === 'menu' || changed === 'unreadable'}
                onClick={() => {
                  if (busy) return
                  const marks = screen ? [...screen.text.matchAll(/^[ \t│┃|]*[❯›>]\s*(\d)[.)]/gm)] : []
                  const curKey = marks.length ? marks[marks.length - 1][1] : null
                  const curIdx = curKey ? activeOpts.findIndex((o) => o.key === curKey) : -1
                  if (
                    curIdx > 0 &&
                    /^(?:\[[ ✔✓xX]\]\s+)?Write-in(?:\.\.\.|…)?$/i.test((activeOpts[curIdx].rawLabel ?? activeOpts[curIdx].label).trim())
                  ) {
                    const prevOpt = activeOpts[curIdx - 1]
                    if (!/^(?:\[[ ✔✓xX]\]\s+)?Write-in(?:\.\.\.|…)?$/i.test((prevOpt.rawLabel ?? prevOpt.label).trim())) {
                      void send({ keys: ['up', 'enter'], choice: prevOpt.rawLabel ?? prevOpt.label })
                      return
                    }
                  }
                  confirm.enter()
                }}
              >
                {t('convo.agySubmitMulti')}
              </button>
            </div>
          )}
          {!nonToolStartup && !(agent.agent === 'agy' && !agyWriteInOpen) && (
            <form
              className="reply-text"
              onSubmit={
                cxq
                  ? (e) => {
                      e.preventDefault()
                      if (!busy && cxOther && cxWords) codexOwn(Number(cxOther.key), cxWords)
                    }
                  : submit
              }
            >
              <input
                ref={agyWriteInOpen ? agyWriteInInputRef : undefined}
                className="input"
                value={text}
                maxLength={2000}
                disabled={cxStuck || busy}
                placeholder={t(agyWriteInOpen ? 'convo.agyWriteInPlaceholder' : cxq && !cxOther ? 'convo.askCodexNote' : opts.length > 0 ? 'reply.other' : 'reply.placeholder')}
                aria-label={t(agyWriteInOpen ? 'convo.agyWriteInPlaceholder' : cxq && !cxOther ? 'convo.askCodexNote' : opts.length > 0 ? 'reply.other' : 'reply.placeholder')}
                autoCapitalize="none"
                autoCorrect="off"
                onChange={(e) => setText(normalizeInlineText(e.target.value))}
                data-touch-nofocus={agyWriteInOpen ? undefined : true}
              />
              {!(cxq && !cxOther) && (
                <button className="btn btn-primary" disabled={!screen || busy || cxStuck || !cleanText}>
                  {t('reply.send')}
                </button>
              )}
            </form>
          )}
          {!nonToolStartup && cxq && cxWords && <p className="reply-desc">{t(cxOther ? 'convo.askCodexOwn' : 'convo.askCodexNoteHint')}</p>}
          <div className="reply-keys">
            {!termOnlyReason && !agyWriteInOpen && (
              <button type="button" className={'btn btn-ghost btn-sm' + (confirm.asked === 'enter' ? ' is-confirm' : '')} disabled={!screen || busy} onClick={() => !busy && confirm.enter()}>
                {t(confirm.asked === 'enter' ? 'reply.enterAgain' : 'reply.enter')}
              </button>
            )}
            {!termOnlyReason && (agyWriteInOpen || (escAction !== 'none' && !(nonToolStartup && opts.length > 0 && escAction === 'reject'))) && (
              <button type="button" className="btn btn-ghost btn-sm" disabled={!screen || busy} onClick={() => !busy && void send({ keys: ['esc'] })}>
                {agyWriteInOpen ? t('convo.pressEscBack') : escActionLabel(escAction, 'reply.esc')}
              </button>
            )}
            {opts.length > 0 && (hasAgyStructured || block || asked || questionOnly) && (
              <button type="button" className="btn btn-ghost btn-sm reply-show" aria-expanded={screenOpen} onClick={() => setScreenOpen((v) => !v)}>
                {t(screenOpen ? 'reply.hideScreen' : 'reply.showScreen')}
              </button>
            )}
          </div>
        </>
      )}
      <div className="dialog-actions">
        <button className="btn" onClick={onClose}>
          {t('common.close')}
        </button>
      </div>
    </Dialog>
  )
}

// What the agent asks to be allowed, as its screen shows it (see
// A choice that lasts beyond this one (a rule kept, the session's mode
// changed) goes on a second tap or key, within a few seconds of the first:
// one tap does not set what goes on after. asked: the choice waiting for
// its second.
// (Of this screen only: another screen's choice of the same number is
// another choice, asked anew. Enter takes the choice marked on the screen,
// so it asks as that one does.)
function useConfirm(
  screen: { text: string; digest: string; instance_id?: string; focused_choice?: string } | null,
  opts: { key: string; label: string; rawLabel?: string; keys?: string[]; truncated?: boolean }[],
  send: (keys: string[], choice?: string) => void,
  onStart?: () => void,
  canAct?: () => boolean,
) {
  const [asked, setAsked] = useState<{ key: string; digest: string } | null>(null)
  const digest = screen ? screen.digest + '\0' + (screen.instance_id ?? '') + '\0' + (screen.focused_choice ?? '') : ''
  useEffect(() => {
    if (!asked) return
    const tm = window.setTimeout(() => setAsked(null), 6000)
    return () => clearTimeout(tm)
  }, [asked])
  const choose = (key: string, given?: string[]) => {
    if (canAct && !canAct()) return
    const o = opts.find((x) => x.key === key)
    if (o?.truncated) return
    onStart?.()
    const keys = given ?? o?.keys ?? [key] // (a row chosen by the arrows: its own keys — cursorMenu)
    if (o && lasting(o.label) && !(asked?.key === key && asked.digest === digest)) return setAsked({ key, digest })
    setAsked(null)
    const isDigit = keys.length === 1 && /^[1-9]$/.test(keys[0])
    send(keys, keys.includes('enter') || isDigit ? (o?.rawLabel ?? o?.label) : undefined)
  }
  // Enter: the choice marked ("❯ 2."), the last marked on the screen (the
  // menu is at its end; one before it is of earlier output), or the
  // backend-recorded ANSI focused option (e.g. OpenCode horizontal bar). None
  // told, where a choice lasts, Enter asks for its second too.
  const enter = () => {
    if (canAct && !canAct()) return
    onStart?.()
    const marks = screen ? [...screen.text.matchAll(/^[ \t│┃|]*[❯›>]\s*(\d)[.)]/gm)] : []
    const m = marks.length ? marks[marks.length - 1][1] : null
    if (m && opts.some((o) => o.key === m)) return choose(m, ['enter'])
    const focused = screen?.focused_choice?.trim()
    if (focused) {
      if (lasting(focused) && !(asked?.key === 'enter' && asked.digest === digest)) return setAsked({ key: 'enter', digest })
      setAsked(null)
      send(['enter'], focused)
      return
    }
    if (opts.some((o) => lasting(o.label)) && !(asked?.key === 'enter' && asked.digest === digest)) return setAsked({ key: 'enter', digest })
    setAsked(null)
    send(['enter'])
  }
  return { asked: asked && asked.digest === digest ? asked.key : null, choose, enter }
}

// What a permission prompt asks to be allowed (its lines, as promptBlock
// gives them), read as it is drawn: what it says it is for, above the first
// dashed rule; the command or the edit itself between the rules — the bar
// Claude Code draws along a command left out, its lines as drawn but wrapped
// here, not cut at the card's edge; and what it notes under them (a danger
// it sees, the countdown before it refuses by itself), as words. An edit's
// lines marked added and removed as the screen marks them ("12 +", "12 -",
// and the lines going on from them). Rules other than two: all of it as
// the command is (11-04).
// (Its countdown, the sentence whole: "… will automatically block (deny) this
// request in 1:09 (45s, 1m 5s, about 2 minutes), to avoid …" — steadyReply's WARNING.)
const COUNTDOWN = /^⚠?\s*Claude Code will automatically (?:deny|block) this request in (\d+(?::\d\d)+|\d+\s*[hms](?:\s*\d+\s*[hms])*|about\s+\d+\s+(?:minute|second)s?), to avoid (?:blocking progress on|holding up) an unattended session\.?(.*)$/
const secsOf = (t: string) => {
  const about = /^about\s+(\d+)\s+(minute|second)/.exec(t)
  if (about) return Number(about[1]) * (about[2] === 'minute' ? 60 : 1)
  let n = 0
  if (t.includes(':')) for (const p of t.split(':')) n = n * 60 + Number(p)
  else for (const [, v, u] of t.matchAll(/(\d+)\s*([hms])/g)) n += Number(v) * (u === 'h' ? 3600 : u === 'm' ? 60 : 1)
  return n
}
function Asked({
  lines: all,
  reason = '',
  desc: givenDesc,
  notes: givenNotes,
  promptNote,
  commandClipped: givenCommandClipped = false,
  onOpenTerminal,
  rawLines = false,
}: {
  lines: string[]
  reason?: string
  desc?: string[]
  notes?: string[]
  promptNote?: string
  commandClipped?: boolean
  onOpenTerminal?: () => void
  rawLines?: boolean
}) {
  const [expanded, setExpanded] = useState(false)
  const split = rawLines
    ? { desc: givenDesc ?? [], main: all, notes: givenNotes ?? [], commandClipped: false }
    : splitAskedBlock({
        lines: all,
        reason,
        desc: givenDesc,
        notes: givenNotes,
        promptNote,
        commandClipped: givenCommandClipped,
      })
  const { desc, main, notes, commandClipped } = split
  const folded = foldCommandLines(main, expanded)
  let sign: '' | 'add' | 'del' = ''
  return (
    <>
      {desc.length > 0 && <p className="convo-ask-desc">{desc.join(' ')}</p>}
      {commandClipped && (
        <div className="convo-ask-conflict" role="note">
          <p className="convo-ask-conflict-text">{t(main.length > 0 ? 'convo.askCmdClipped' : 'convo.askCmdHidden')}</p>
          {onOpenTerminal && (
            <div className="convo-ask-conflict-actions">
              <button type="button" className="btn btn-sm convo-ask-act" onClick={onOpenTerminal}>
                {t('panel.full')}
              </button>
            </div>
          )}
        </div>
      )}
      {main.length > 0 && (
        <div className="convo-ask-code-wrap">
          <pre className="convo-pre convo-ask-block">
            {folded.visible.map((l, i) => {
              const m = /^\s*\d+\s?([-+])/.exec(l)
              if (m) sign = m[1] === '+' ? 'add' : 'del'
              else if (!(sign && /^\s+[-+]/.test(l))) sign = ''
              return (
                <span key={i} className={sign ? 'convo-' + sign : undefined}>
                  {l + '\n'}
                </span>
              )
            })}
          </pre>
          {(folded.folded || folded.canCollapse) && (
            <button
              type="button"
              className="btn btn-ghost btn-sm convo-ask-fold-btn"
              aria-expanded={expanded}
              onClick={() => setExpanded((e) => !e)}
            >
              {expanded ? t('reply.collapseLines') : t('reply.showAllLines', { n: folded.total })}
            </button>
          )}
        </div>
      )}
      {notes.map((n, i) => {
        const c = COUNTDOWN.exec(n)
        return c ? (
          <Fragment key={i + n}>
            <Countdown secs={secsOf(c[1])} />
            {c[2].trim() && <p className="convo-ask-note">{c[2].trim()}</p>}
          </Fragment>
        ) : (
          <p key={i} className="convo-ask-note">{n.replace(/^⚠\s*/, '')}</p>
        )
      })}
    </>
  )
}

// (The time left before Claude Code refuses it by itself, going down here
// from what the screen said when read: read again, it starts again from that.)
function Countdown({ secs }: { secs: number }) {
  const [until] = useState(() => Date.now() + secs * 1000)
  const [now, setNow] = useState(Date.now())
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(timer)
  }, [])
  const left = Math.max(0, Math.round((until - now) / 1000))
  return (
    <p className="convo-ask-note is-countdown" role="timer">
      {left > 0 ? t('convo.askAutoNo', { t: Math.floor(left / 60) + ':' + String(left % 60).padStart(2, '0') }) : t('convo.askAutoNoNow')}
    </p>
  )
}

// Keys that answer the card while it shows and no field has them: a choice's
// number. Esc only leaves card focus (consistent with Esc dismissing popups
// across the app) instead of sending a refusal. While an answer is on its way,
// or sent, or a key is held, digit keys go nowhere: not on to the pane, where
// they would answer what comes next without the screen being checked.
// Not with a modifier (the key bar's latched ones too: held), while an input
// method composes, or while a menu or dialog is open (Esc is its).
function useAnswerKeys(
  on: boolean,
  ready: boolean,
  keys: string[],
  held: (() => boolean) | undefined,
  card: { current: HTMLElement | null },
  onKey: (k: string) => void,
  onBlurCard: () => void,
) {
  const ref = useRef(onKey)
  ref.current = onKey
  const blurRef = useRef(onBlurCard)
  blurRef.current = onBlurCard
  const heldRef = useRef(held)
  heldRef.current = held
  const readyRef = useRef(ready)
  readyRef.current = ready
  const list = keys.join(' ')
  useEffect(() => {
    if (!on) return
    const ks = list ? list.split(' ') : []
    const handle = (e: KeyboardEvent) => {
      if (e.ctrlKey || e.metaKey || e.altKey || e.isComposing || e.keyCode === 229 || heldRef.current?.()) return
      // (The changes panel open over this conversation: it may cover the card, and Esc is its.)
      if (modalShown('[aria-modal="true"], [role="menu"], [role="dialog"]') || card.current?.closest('.convo')?.querySelector('.convo-panel')) return
      // (Only with the card in hand, its focus in it: not a key pressed for
      // the page, the card out of sight.)
      if (card.current && !card.current.contains(document.activeElement)) return
      const decision = resolveAskAnswerKey(e.key, ks)
      if (decision.action === 'blur') {
        e.preventDefault()
        e.stopPropagation()
        if (!e.repeat) blurRef.current()
        return
      }
      const el = e.target as HTMLElement | null
      const typing = !!el && !el.classList.contains('xterm-helper-textarea') && (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA' || el.tagName === 'SELECT' || el.isContentEditable)
      if (typing) return
      if (decision.action === 'ignore' && !/^[0-9]$/.test(e.key)) return
      e.preventDefault()
      e.stopPropagation()
      if (!e.repeat && readyRef.current && decision.action === 'choose') ref.current(decision.key)
    }
    window.addEventListener('keydown', handle, true)
    return () => window.removeEventListener('keydown', handle, true)
  }, [on, list])
}

// The same, in the conversation, over the composer: the question, what it is
// of (from the server-verified log command or screen), its choices (keys 1–9,
// Esc), a line of text, and the screen itself on demand.
// call: what the log says is asked (the last call of the agent's, not
// come back): a question of Claude Code's or a plan, drawn from it where
// the screen shows that very one (see askCard).
// onAnswered: told when it has been answered here (and when that no longer
// holds: another question came), so the page says so before the agent's
// state, read every few seconds, does.
// pending: the agent's last call not come back, used ONLY when its id matches
// the server-verified screen instance_id (never fuzzy substring matching).
// A question's card fades in once, as it comes (motion-1105): the one thing
// on the page that waits for the person. Once a question (its agent, and
// the call asking where the log says) — not again as its screen is read
// anew, its card is drawn another way, or it is gone back to.
const asksSeen = new Set<string>()
// (Told by its call, from the log or read off the screen. One not told yet —
// its card just come, the screen not read — is new: it fades in, and is not
// remembered, or every later untold one would be taken for it.)
const told = (id: string) => !id.endsWith('|')
function useFreshAsk(id: string): boolean {
  const [at, setAt] = useState(() => ({ id, fresh: !told(id) || !asksSeen.has(id) }))
  // (Another question in the same card: it fades in as it comes. Not the
  // same one told apart only now, its call found after the card came: it
  // faded in already.)
  if (at.id !== id) setAt({ id, fresh: told(at.id) ? !asksSeen.has(id) : at.fresh }) // (told mid-fade: the fade runs on)
  useEffect(() => {
    if (told(id)) asksSeen.add(id)
    if (!at.fresh) return
    const timer = setTimeout(() => setAt((a) => (a.id === id ? { id, fresh: false } : a)), 400) // (past its fade: a card drawn anew does not fade again)
    return () => clearTimeout(timer)
  }, [id, at.fresh])
  return at.id === id && at.fresh
}

export function InlineReply({
  target,
  externalReceipt,
  agentSession,
  latestEntryMs,
  agentRunning,
  onLoaded,
  resizedAt,
  active = true,
  visible,
  held,
  call,
  pending,
  onAnswered,
  onFocusComposer,
  onRefreshStatus,
  onRefreshConvo,
  postAnswerGraceActive,
  onNotWaiting,
  onTyped,
  onAct,
  waitSince,
}: {
  target: ReplyTarget
  externalReceipt?: PushApprovalReceipt | null
  agentSession?: string
  latestEntryMs?: number
  agentRunning?: boolean
  onLoaded?: () => void
  resizedAt?: number
  active?: boolean
  visible?: boolean
  held?: () => boolean
  call?: ConvoTool
  pending?: ConvoTool
  onAnswered?: (yes: boolean) => void
  onFocusComposer?: () => void
  onRefreshStatus?: () => void
  onRefreshConvo?: () => void
  postAnswerGraceActive?: boolean
  onNotWaiting?: () => void
  onTyped?: () => void
  onAct?: () => void
  waitSince?: number
  agentVersion?: string
}) {
  const act = onAct ?? onTyped
  const toast = useToast()
  const showTerminal = useContext(ShowTerminal)
  const [sent, setSent] = useState<string | null>(null) // (the screen answered)
  const answeredRef = useRef(onAnswered)
  answeredRef.current = onAnswered
  const refreshConvoRef = useRef(onRefreshConvo)
  refreshConvoRef.current = onRefreshConvo
  const postAnswerGraceRef = useRef(Boolean(postAnswerGraceActive))
  postAnswerGraceRef.current = Boolean(postAnswerGraceActive)
  const [shown, setShown] = useState(false)
  const approvalRefreshKey = [target.key, agentSession ?? '', waitSince ? `@${waitSince}` : '', call?.id ?? '', pending?.id ?? ''].join('|')
  const promptGenRef = useRef(0)
  const approvalKeyNowRef = useRef(approvalRefreshKey)
  approvalKeyNowRef.current = approvalRefreshKey
  const screenNowRef = useRef<Screen | null>(null)
  const hasPromptNowRef = useRef(false)
  const sentPromptRef = useRef<{ approvalKey: string; instanceId: string } | null>(null)
  const replySubmitRef = useRef<{ gen: number; approvalKey: string; digest: string; instanceId: string } | null>(null)
  const driveSubmitRef = useRef<{ gen: number; approvalKey: string; digest: string; instanceId: string } | null>(null)
  const otherReads = useRef(0)
  const deferredClearSentRef = useRef(false)
  const lastSubmitAt = useRef(0)
  const submitGuard: AskSubmitGuard = {
    canSubmit: () => !isAskCooldownActive(lastSubmitAt.current, Date.now()),
    markSubmit: () => {
      lastSubmitAt.current = Date.now()
    },
    reset: () => {
      lastSubmitAt.current = 0
    },
  }
  const isCardBusyRef = useRef<() => boolean>(() => false)
  const markSentRef = useRef<(digest: string, meta?: { approvalKey?: string; instanceId?: string }) => void>(() => {})
  const isSingleSubmitStaleRef = useRef<(snap: { gen: number; approvalKey: string; digest: string; instanceId: string }) => boolean>(() => false)
  const focusComposerRef = useRef(onFocusComposer)
  focusComposerRef.current = onFocusComposer
  const inlineFastReloadTimersRef = useRef<number[]>([])
  useEffect(() => {
    return () => {
      for (const id of inlineFastReloadTimersRef.current) window.clearTimeout(id)
      inlineFastReloadTimersRef.current = []
    }
  }, [])
  const { screen, setScreen, failed, reading, changed, notWaitingState, refusalCode: sendRefusalCode, refusalRecorded, forcedReadonly, setForcedReadonly, sendingKey, handleNotWaiting, busy: sending, inFlight: replyInFlight, error: sendError, text, setText, clearIf, load, send, submit, opts } = useReply(target, {
    onLoaded,
    resizedAt,
    onStart: () => {
      replySubmitRef.current = {
        gen: promptGenRef.current,
        approvalKey: approvalKeyNowRef.current,
        digest: screenNowRef.current?.digest ?? '',
        instanceId: screenNowRef.current?.instance_id ?? '',
      }
      act?.()
    },
    onSent: (meta) => {
      const pendingSnap = replySubmitRef.current
      replySubmitRef.current = null
      if (target.agent === 'agy' && meta && isAgyIntermediateReply(meta.sentScreen?.text, meta)) {
        for (const id of inlineFastReloadTimersRef.current) window.clearTimeout(id)
        inlineFastReloadTimersRef.current = [
          window.setTimeout(() => void loadRef.current(), 120),
          window.setTimeout(() => void loadRef.current(), 350),
        ]
        return
      }
      const snap = pendingSnap ?? {
        gen: promptGenRef.current,
        approvalKey: approvalKeyNowRef.current,
        digest: meta?.sentScreen?.digest ?? screenNowRef.current?.digest ?? '',
        instanceId: meta?.sentScreen?.instance_id ?? screenNowRef.current?.instance_id ?? '',
      }
      const resolvedSnap = {
        gen: snap.gen,
        approvalKey: snap.approvalKey,
        digest: meta?.sentScreen?.digest ?? snap.digest,
        instanceId: meta?.sentScreen?.instance_id ?? snap.instanceId,
      }
      if (isSingleSubmitStaleRef.current(resolvedSnap)) return
      markSentRef.current(resolvedSnap.digest, {
        approvalKey: resolvedSnap.approvalKey,
        instanceId: resolvedSnap.instanceId,
      })
      if (target.agent === 'agy' && meta?.choice && isAgySteerChoice(meta.choice)) {
        focusComposerRef.current?.()
      }
    },
    onRefreshStatus,
    onNotWaitingDismiss: onNotWaiting,
    guard: submitGuard,
    isBusy: () => isCardBusyRef.current(),
    quiet: true,
  })
  screenNowRef.current = screen
  const [sentAtMs, setSentAtMs] = useState(0)
  const [sentNowMs, setSentNowMs] = useState(() => Date.now())
  const dismissedSentAtRef = useRef(0)
  const isSingleSubmitStale = (snap: { gen: number; approvalKey: string; digest: string; instanceId: string }) => {
    if (promptGenRef.current !== snap.gen) return true
    if (approvalKeyNowRef.current !== snap.approvalKey) return true
    const curScreen = screenNowRef.current
    if (snap.instanceId && curScreen?.instance_id && curScreen.instance_id !== snap.instanceId) return true
    if (curScreen && curScreen.digest !== snap.digest && (hasPromptNowRef.current || Boolean(curScreen.instance_id))) return true
    return false
  }
  isSingleSubmitStaleRef.current = isSingleSubmitStale
  const markSent = (digest: string, meta?: { approvalKey?: string; instanceId?: string }) => {
    const now = Date.now()
    dismissedSentAtRef.current = 0
    otherReads.current = 0
    deferredClearSentRef.current = false
    sentPromptRef.current = {
      approvalKey: meta?.approvalKey ?? approvalKeyNowRef.current,
      instanceId: meta?.instanceId ?? screenNowRef.current?.instance_id ?? '',
    }
    setSent(digest)
    setSentAtMs(now)
    setSentNowMs(now)
  }
  markSentRef.current = markSent
  const clearSent = () => {
    dismissedSentAtRef.current = 0
    sentPromptRef.current = null
    otherReads.current = 0
    deferredClearSentRef.current = false
    setSent(null)
    setSentAtMs(0)
  }
  useEffect(() => {
    if (sent === null || sentAtMs <= 0) return
    const now = Date.now()
    setSentNowMs(now)
    const wait = PERM_OUTCOME_TTL_MS - (now - sentAtMs)
    if (wait <= 0) return
    const timer = window.setTimeout(() => setSentNowMs(Date.now()), wait + 50)
    return () => window.clearTimeout(timer)
  }, [sent, sentAtMs])
  const loadRef = useRef(load)
  loadRef.current = load
  const prevApprovalKeyRef = useRef(approvalRefreshKey)
  useEffect(() => {
    if (prevApprovalKeyRef.current === approvalRefreshKey) return
    prevApprovalKeyRef.current = approvalRefreshKey
    promptGenRef.current += 1
    clearSent()
    setForcedReadonly?.(false)
    setScreen(null)
    void loadRef.current()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [approvalRefreshKey])
  // Only show a server-confirmed receipt (backed by hard log result or
  // structured RPC evidence) when its non-empty instance_id strictly matches
  // the currently active prompt; never infer confirmation from screen text.
  const activeReceipt =
    externalReceipt && receiptMatchesActivePrompt(externalReceipt, screen?.instance_id, agentSession)
      ? externalReceipt
      : null
  useEffect(() => answeredRef.current?.(sent !== null || activeReceipt !== null), [sent, activeReceipt])
  useEffect(() => () => answeredRef.current?.(false), [])
  // A permission's amend: the person's words with Yes or No (Tab on it, then
  // the words, then Enter: ownWords). Typed, or Enter perhaps gone, and
  // failed: said so, not offered again on this prompt.
  // (The card still shown: one closed or gone to another agent goes no further.)
  const shownNow = useRef(true)
  useEffect(() => {
    shownNow.current = true
    return () => {
      shownNow.current = false
    }
  }, [])
  // (The person's own words go on only while this card is theirs: shown, in front, its page visible — review513/515.)
  const stillHere = () => shownNow.current && activeRef.current && document.visibilityState === 'visible'
  const [amending, setAmending] = useState(false)
  const amendingRef = useRef(false)
  const [amendError, setAmendError] = useState('')
  const [amendStuck, setAmendStuck] = useState('')
  const amend = (n: number, yes: boolean, words: string) => {
    if (!screen || amending || isCardBusyRef.current() || !submitGuard.canSubmit()) return
    submitGuard.markSubmit()
    amendingRef.current = true
    act?.()
    setAmending(true)
    setAmendError('')
    const on = screen.digest
    const snap = {
      gen: promptGenRef.current,
      approvalKey: approvalRefreshKey,
      digest: on,
      instanceId: screen.instance_id ?? '',
    }
    ownWords(target, screen, permissionAmend(n, yes), words, stillHere)
      .then(() => {
        if (!isSingleSubmitStaleRef.current(snap)) {
          markSentRef.current(snap.digest, { approvalKey: snap.approvalKey, instanceId: snap.instanceId })
        }
      })
      .catch((e) => {
        submitGuard.reset?.()
        if (e instanceof ApiError && e.code === 'not_waiting') {
          void handleNotWaiting()
          return
        }
        if (e instanceof ApiError && e.code === 'approval_terminal_only') {
          setForcedReadonly?.(true)
          setScreen((prev) => ({
            ...(prev ?? { text: '', digest: '' }),
            approval_readonly: true,
            approval_readonly_reason: 'approval_terminal_only',
            approval_summary: null,
          }))
          setAmendError(askRefusalText(e))
          void load()
          return
        }
        if (isCorraldUnknownResult(e)) {
          setAmendStuck(on)
          setAmendError(t('corrald.unknownResult'))
        } else if (e instanceof ApiError && e.status >= 400 && e.status < 500) {
          if (isPaneOwnershipErrorCode(e.code) || e.code === 'agent_changed') readSessionsNow()
          setAmendError(askRefusalText(e))
        } else if (e instanceof NotAsShown) setAmendError(t('reply.changed'))
        else {
          setAmendStuck(on)
          setAmendError(t(e instanceof Filled ? 'own.filled' : e instanceof MaybeSent ? 'own.maybeSent' : 'own.filled'))
        }
        void load()
      })
      .finally(() => {
        amendingRef.current = false
        setAmending(false)
      })
  }
  // A Codex question answered with the person's words: "None of the above"
  // with them, or the choice clicked with them as its note (codexAnswer.ts).
  // Not known what came of it: said so, not offered again on this question.
  const [codexStuck, setCodexStuck] = useState('') // (the question, as codexQuestionKey, whose answer is not known to have gone)
  const codexOwn = (n: number, words: string) => {
    if (!screen || amending || isCardBusyRef.current() || !submitGuard.canSubmit()) return
    const asked = codexQuestionKey(screen.text)
    if (!asked) return
    submitGuard.markSubmit()
    amendingRef.current = true
    act?.()
    setAmending(true)
    setAmendError('')
    const on = screen.digest
    const snap = {
      gen: promptGenRef.current,
      approvalKey: approvalRefreshKey,
      digest: on,
      instanceId: screen.instance_id ?? '',
    }
    codexAnswerWith(target, screen, n, words, stillHere)
      .then(() => {
        clearIf(words)
        if (!isSingleSubmitStaleRef.current(snap)) {
          markSentRef.current(snap.digest, { approvalKey: snap.approvalKey, instanceId: snap.instanceId })
        }
      })
      .catch((e) => {
        submitGuard.reset?.()
        if (e instanceof ApiError && e.code === 'not_waiting') {
          void handleNotWaiting()
          return
        }
        if (e instanceof ApiError && e.code === 'approval_terminal_only') {
          setForcedReadonly?.(true)
          setScreen((prev) => ({
            ...(prev ?? { text: '', digest: '' }),
            approval_readonly: true,
            approval_readonly_reason: 'approval_terminal_only',
            approval_summary: null,
          }))
          setAmendError(askRefusalText(e))
          void load()
          return
        }
        if (isCorraldUnknownResult(e)) {
          setCodexStuck(asked)
          setAmendError(t('corrald.unknownResult'))
        } else if (e instanceof ApiError && e.status >= 400 && e.status < 500) {
          if (isPaneOwnershipErrorCode(e.code) || e.code === 'agent_changed') readSessionsNow()
          setAmendError(askRefusalText(e))
        } else if (e instanceof CodexNotAsShown) setAmendError(t('reply.changed'))
        else {
          setCodexStuck(asked)
          setAmendError(t(e instanceof MaybeAnswered ? 'own.maybeSent' : 'own.codexMoved'))
        }
        void load()
      })
      .finally(() => {
        amendingRef.current = false
        setAmending(false)
      })
  }
  // (Its log without a question of Claude Code's not yet answered — in auto
  // mode it writes it only once answered — the one its screen shows, drawn
  // as such: where Claude Code waits, drawn as its question is, with the
  // line for one's own words last. A question the log has, other than the
  // screen's: neither. See askCard's screenCall.)
  const read = screen ? readAskScreen(screen.text) : ({ kind: 'unknown' } as const)
  const logAsks = !!call && !call.done && call.name === 'AskUserQuestion'
  const fromScreen = !logAsks && target.agent === 'claude' && read.kind === 'question' ? screenCall(read) : undefined
  // (A review page so drawn: its own id, never empty — an empty one never matches what a key not known to have done set. review529-2)
  const reviewId = !logAsks && target.agent === 'claude' && reviewAsDrawn(read) && read.kind === 'review' ? 'screen-review:' + JSON.stringify(read.answers) : undefined
  // (What a key not known to have done stops: this question, as the log or
  // else the screen tells it — another one, the card again. review528-5)
  // (Told first by when it began to wait — one wait, one question, known as the card comes,
  // gone back to or not; else by its call, from the log or read off the screen — review2.)
  const fresh = useFreshAsk(target.key + '|' + (waitSince ? '@' + waitSince : (call?.id ?? pending?.id ?? fromScreen?.id ?? '')))
  const driven = useDrive(
    screen,
    setScreen,
    load,
    () => {
      const pendingSnap = driveSubmitRef.current
      driveSubmitRef.current = null
      const snap = pendingSnap ?? {
        gen: promptGenRef.current,
        approvalKey: approvalKeyNowRef.current,
        digest: screenNowRef.current?.digest ?? '',
        instanceId: screenNowRef.current?.instance_id ?? '',
      }
      const curScreen = screenNowRef.current
      const stale =
        promptGenRef.current !== snap.gen ||
        approvalKeyNowRef.current !== snap.approvalKey ||
        Boolean(snap.instanceId && curScreen?.instance_id && curScreen.instance_id !== snap.instanceId)
      if (!stale) {
        markSentRef.current(curScreen?.digest || snap.digest, {
          approvalKey: snap.approvalKey,
          instanceId: curScreen?.instance_id || snap.instanceId,
        })
      }
    },
    logAsks ? (call!.id ?? '') : (fromScreen?.id ?? reviewId ?? (call && !call.done ? (call.id ?? '') : '')),
    () => {
      driveSubmitRef.current = {
        gen: promptGenRef.current,
        approvalKey: approvalKeyNowRef.current,
        digest: screenNowRef.current?.digest ?? '',
        instanceId: screenNowRef.current?.instance_id ?? '',
      }
      act?.()
    },
    { onNotWaiting: () => void handleNotWaiting(), onPaneOwnership: readSessionsNow, guard: submitGuard, isBusy: () => isCardBusyRef.current() },
  )
  const busy = sending || driven.busy || amending
  isCardBusyRef.current = () => replyInFlight() || driven.inFlight() || amendingRef.current || busy
  const error = sendError || driven.error || amendError
  const state = !driven.unsure ? read : ({ kind: 'unknown' } as const)
  const onScreen = state.kind === 'question' ? fromScreen : undefined
  const asking = onScreen ?? call
  const askAt = onScreen ? 0 : askOn(call, state)
  const lead = onScreen && screen ? askLead(screen.text) : undefined
  const ocLiveOnly = target.agent === 'opencode' && !!target.live && !screen?.instance_id
  const ocV2BoundReady = target.agent === 'opencode' && Boolean(screen?.instance_id) && opts.length > 0
  const structured =
    !ocLiveOnly &&
    !!screen &&
    (askAt >= 0 ||
      (state.kind === 'review' && target.agent === 'claude' && (logAsks || ((!call || call.done) && reviewAsDrawn(state)))) ||
      planOn(call, state, screen.text))
  // (Not known what a key did: the screen, for the person to look at.)
  useEffect(() => {
    if (driven.unsure) setShown(true)
  }, [driven.unsure])
  // Answered (or showing a receipt), read the screen again now and then while
  // the agent still waits: another question in the same pane, before the wait
  // was seen to end, clears the receipt and shows the new prompt's buttons.
  const activeRef = useRef(active)
  activeRef.current = active
  const pollActive = sent !== null || activeReceipt !== null
  useEffect(() => {
    if (!pollActive) return
    let stopped = false
    let timer: ReturnType<typeof setTimeout> | undefined
    // (Hidden, or behind a terminal tab, it is not read: once shown again, it is, at the next turn.)
    const next = () => {
      timer = setTimeout(() => (document.hidden || !activeRef.current ? next() : void loadRef.current().finally(() => !stopped && next())), 2000)
    }
    next()
    return () => {
      stopped = true
      clearTimeout(timer)
    }
  }, [pollActive])
  const agyProactiveSurvey =
    target.agent === 'agy' &&
    !!screen &&
    screen.proactive_feedback === true &&
    typeof screen.survey_digest === 'string' &&
    screen.survey_digest.trim().length > 0
  const agyWorkspaceTrustReady =
    (target.agent === 'agy' || target.agent === 'claude' || target.agent === 'codex') &&
    !!screen &&
    screen.prompt_kind === 'agy_workspace_trust' &&
    !screen.approval_readonly &&
    typeof screen.workspace_path === 'string' &&
    screen.workspace_path.trim().length > 0 &&
    typeof screen.trust_digest === 'string' &&
    screen.trust_digest.trim().length > 0
  const startupUpdateReady =
    !!screen &&
    screen.prompt_kind === 'startup_update' &&
    !screen.approval_readonly &&
    typeof screen.update_digest === 'string' &&
    screen.update_digest.trim().length > 0
  const block = screen ? promptBlock(screen.text) : null
  const screenRegion = screen ? promptRegion(screen.text) : { lines: [], found: false }
  const agyBound = target.agent === 'agy' && Boolean(screen?.instance_id)
  const agyLogAsks = agyBound && Array.isArray(screen?.log_asks) && screen.log_asks.length > 0 ? screen.log_asks : null
  const agyAskInfo =
    agyLogAsks && screen && typeof resolveAgyActiveAsk === 'function'
      ? resolveAgyActiveAsk(screen, screenRegion.lines)
      : null
  const agyHasToolPayload =
    agyBound &&
    !agyLogAsks &&
    ((!!screen?.log_tool_input && typeof screen.log_tool_input === 'object' && !Array.isArray(screen.log_tool_input)) ||
      screen?.log_tool_input_truncated === true)
  const agyToolInput =
    agyHasToolPayload && screen && typeof resolveEffectiveAgyToolInput === 'function'
      ? resolveEffectiveAgyToolInput(screen)
      : null
  const agyToolView =
    agyToolInput && typeof formatToolApprovalView === 'function'
      ? formatToolApprovalView(screen?.log_tool_name || 'tool', agyToolInput, (k) => t(k))
      : null
  const agyVisibleFields = agyToolView
    ? agyToolView.fields.filter((f) => !(screen?.log_bypass_sandbox && f.key === 'bypass_sandbox'))
    : []
  const agyTruncatedTargetless =
    agyBound &&
    !agyLogAsks &&
    screen?.log_tool_input_truncated === true &&
    !(agyToolView && agyToolView.fields.length > 0) &&
    !screen?.log_command?.trim() &&
    !(block && block.lines.length > 0)
  const hasAgyStructured = Boolean(agyHasToolPayload || agyAskInfo)
  const inlineReadonlyReason = screen?.approval_readonly_reason
  const inlineAgySpecialReadonlyReason =
    inlineReadonlyReason === 'subagent_view' || inlineReadonlyReason === 'workspace_trust'
      ? inlineReadonlyReason
      : inlineReadonlyReason === 'subagent_detail' || inlineReadonlyReason === 'transcript_view'
        ? inlineReadonlyReason
        : null
  const readonlyApproval =
    !agyProactiveSurvey &&
    !agyWorkspaceTrustReady &&
    !startupUpdateReady &&
    (Boolean(forcedReadonly) ||
      sendRefusalCode === 'approval_terminal_only' ||
      driven.refusalCode === 'approval_terminal_only' ||
      inlineAgySpecialReadonlyReason !== null ||
      agyTruncatedTargetless ||
      shouldShowReadonlyApproval(target.agent, screen))
  const serverScreenNotReady =
    !agyProactiveSurvey &&
    !agyWorkspaceTrustReady &&
    !startupUpdateReady &&
    !readonlyApproval &&
    !!screen &&
    screen.screen_not_ready === true &&
    !failed &&
    sent === null
  const agyWriteInOpen = target.agent === 'agy' && isAgyWriteInOpen(screen?.text)
  // Local-only helper (no new outer identifiers, required by AST-extraction tests):
  // detects when agy has already moved on to an active working turn or idle
  // PromptModel so InlineReply does not flash PanelWindow or fire false
  // no_matching_dialog telemetry while waiting for the next status poll.
  const isAgyMovedOnText = (rawText: string): boolean => {
    const rawLines = rawText.replace(/\r/g, '').split('\n')
    let end = rawLines.length
    while (end > 0 && !rawLines[end - 1].trim()) end--
    if (end === 0) return false

    const workingBarRe = /^[ \t]*esc to cancel[ \t]{2,}\S/i
    const needsYouRe = /⚑|\bneeds\s+you\b/i
    const modalHintRe =
      /↑\/?↓\s*Navigate|\b(?:enter\s+(?:to\s+)?(?:select|confirm|continue|submit)|esc\s+(?:to\s+)?(?:cancel|close|skip|later|dismiss|back)|esc\s+disabled\s+during\s+file\s+edits|space\s+(?:to\s+)?toggle)\b|\[1\]\s+\S.*\[2\]\s+\S/i
    const cursorMenuRowRe = /^[ \t]*(?:[›❯>])[ \t]+\S/
    const fullRuleRe = /^[ \t]*─{12,}[ \t]*$/
    const isPromptBoxRow = (idx: number): boolean => {
      if (!/^>[ \t]+\S/.test(rawLines[idx])) return false
      let topRule = -1
      for (let k = idx - 1; k >= Math.max(0, idx - 12); k--) {
        if (fullRuleRe.test(rawLines[k])) {
          topRule = k
          break
        }
      }
      let botRule = -1
      for (let k = idx + 1; k <= Math.min(end - 1, idx + 12); k++) {
        if (fullRuleRe.test(rawLines[k])) {
          botRule = k
          break
        }
      }
      return topRule >= 0 && botRule > topRule && botRule - topRule <= 13
    }
    const isPromptBoxBottom = (botIdx: number): boolean => {
      if (!fullRuleRe.test(rawLines[botIdx])) return false
      let sawP = false
      const minT = Math.max(0, botIdx - 13)
      for (let k = botIdx - 1; k >= minT; k--) {
        const kl = rawLines[k]
        if (fullRuleRe.test(kl)) {
          const cnt = botIdx - 1 - k
          return sawP && cnt >= 1 && cnt <= 12
        }
        if (modalHintRe.test(kl)) return false
        if (/^>(?:[ \t].*)?$/.test(kl)) sawP = true
      }
      return false
    }
    let nonBlankSeen = 0
    let sawOverlayBelow = false
    for (let i = end - 1; i >= 0 && nonBlankSeen < 12; i--) {
      const l = rawLines[i]
      if (!l.trim()) continue
      nonBlankSeen++
      if (workingBarRe.test(l)) {
        if (needsYouRe.test(l)) {
          sawOverlayBelow = true
          continue
        }
        if (sawOverlayBelow) return false
        let aboveSeen = 0
        for (let j = i - 1; j >= 0 && aboveSeen < 8; j--) {
          const al = rawLines[j]
          if (!al.trim()) continue
          aboveSeen++
          if (fullRuleRe.test(al) && isPromptBoxBottom(j)) break
          if (modalHintRe.test(al)) return false
        }
        return true
      }
      if (modalHintRe.test(l) || (cursorMenuRowRe.test(l) && !isPromptBoxRow(i))) {
        sawOverlayBelow = true
      }
    }

    const statusLineRe =
      /(?:^\s*\? for shortcuts\b|(?:^|\s{2,})(?:auto|plan|accept[- ]edits|default)\s+·|(?:^|\s{2,})(?:gemini|orchestrator|gpt-oss|claude)[a-z0-9 .():_-]*\s+·\s+(?:none|low|medium|high|xhigh|max|extra)(?:[\s·]|$)|^[ \t]*·[ \t]*(?:low|medium|high|xhigh|max|extra|none|\/agents|\/tasks|\? for shortcuts|AI(?:\s+Credits)?:\s*\S+)(?:[ \t]*·[ \t]*\S.*)?[ \t]*$|⚑\s+\d+\s+needs\s+you\b|\balt\+\[\s+agents\b|\bAI(?:\s+Credits)?:\s*[0-9][0-9,.\s%kKmM]*\b)/i
    const pairHeadRe =
      /(?:^|\s{2,})(?:(?:auto|plan|accept[- ]edits|default)|(?:gemini|orchestrator|gpt-oss|claude)[a-z0-9 .():_-]*)\s+·\s*$/i
    const pairTailRe = /^\s*(?:none|low|medium|high|xhigh|max|extra)(?:[\s·].*)?$/i
    const ctxDivRe =
      /^[ \t]*─{2,}[ \t]+[0-9]{1,3}%(?:[ \t]*·[ \t]*[0-9]+(?:\.[0-9]+)?[kKmM]?\/[0-9]+(?:\.[0-9]+)?[kKmM]?)?(?:[ \t]+ctx)?[ \t]+─{2,}[ \t]*$/
    const activeRowRe =
      /^(?:●[ \t]+(?:\[\d{1,2}:\d{2}(?::\d{2})?\]|(?:.*[ \t]+)?\((?:running|working|queued|in progress)\)[ \t]*$)|(?:[ \t]+●|[ \t]*[◐○◌▸►▶])[ \t]+(?:\[\d{1,2}:\d{2}(?::\d{2})?\]|.*(?:\b(?:running|working|queued|in progress)\b|\(running\)|\(working\)|\(queued\)|\(in progress\)|[0-9]+[hms][0-9hms]*)))/i
    const activeSumRe =
      /^[ \t]*(?:·[ \t]*)?(?:\d+[ \t]+(?:background[ \t]+tasks?|task\(s\)|subagents?)\b|[↑↓][ \t]+\d+[ \t]+more\b)/i
    const queueHintRe = /\b(?:press (?:up|↑) to edit queued messages|alt\+m to send immediately)\b/i
    const queueItemRe = /^[ \t]+[↳•][ \t]+\S/
    const bareCancelRe = /^[ \t]*esc to cancel[ \t]*$/i

    let bot = end
    let peeled = 0
    let sawQueueHint = false
    while (bot > 0 && peeled < 24) {
      const l = rawLines[bot - 1]
      if (!l.trim()) {
        bot--
        peeled++
        continue
      }
      if (bareCancelRe.test(l)) {
        bot--
        peeled++
        continue
      }
      if (modalHintRe.test(l)) break
      if (queueHintRe.test(l)) {
        sawQueueHint = true
        bot--
        peeled++
        continue
      }
      if (sawQueueHint && queueItemRe.test(l)) {
        bot--
        peeled++
        continue
      }
      if (statusLineRe.test(l) || ctxDivRe.test(l) || activeRowRe.test(l) || activeSumRe.test(l)) {
        bot--
        peeled++
        continue
      }
      if (bot >= 2 && pairHeadRe.test(rawLines[bot - 2]) && pairTailRe.test(l) && !modalHintRe.test(rawLines[bot - 2])) {
        bot -= 2
        peeled += 2
        continue
      }
      break
    }

    if (bot < 3) return false
    if (!fullRuleRe.test(rawLines[bot - 1])) return false

    const menuRowRe = /^[\s│|]*(?:[↑↓]\s*)?(?:[❯›>▶→●◉])?(?:\s*[↑↓])?\s*[1-9][.)]\s+\S/
    const modalHdrRe =
      /^[ \t]*(?:(?:─+[ \t]*)?Question[ \t]+\d+\s*\/\s*\d+|Run this command\?|Accept this file edit\?|Allow\s+.+\?|Do you trust\b|Grant requested permission\?|Requesting permission for:|Expanded Tool Permission Editor|Your answer:)/i
    let sawPrompt = false
    const minTop = Math.max(0, bot - 1 - 13)
    for (let i = bot - 2; i >= minTop; i--) {
      const l = rawLines[i]
      if (fullRuleRe.test(l)) {
        const interiorCount = bot - 2 - i
        return sawPrompt && interiorCount >= 1 && interiorCount <= 12
      }
      if (menuRowRe.test(l) || modalHdrRe.test(l) || modalHintRe.test(l)) return false
      if (/^>(?:[ \t].*)?$/.test(l)) sawPrompt = true
    }
    return false
  }
  const agyMovedOn =
    target.agent === 'agy' &&
    !!screen &&
    !agyProactiveSurvey &&
    !agyWorkspaceTrustReady &&
    !startupUpdateReady &&
    !readonlyApproval &&
    !serverScreenNotReady &&
    opts.length === 0 &&
    !agyWriteInOpen &&
    isAgyMovedOnText(screen.text)
  const pre = useRef<HTMLPreElement>(null)
  // (Codex's: its approval's words, or its question, as its screen draws them.)
  const cx = screen && target.agent === 'codex' ? codexAsk(screen.text) : null
  const cxMenu = screen && target.agent === 'codex' ? codexMenu(screen.text) : null
  const codexPartial = !!(cx?.scrolled || cxMenu?.scrolled)
  // Display the exact screen-derived options that Go verifies and submits
  // (never rewrite persistent-allow rules to differ from the backend target).
  const activeOpts = opts
  // (Devin's: its exec/edit approval menu and command/diff, parsed from screen.)
  const dv = screen && target.agent === 'devin' ? devinAsk(screen.text) : null
  const hasNewPromptOnScreen = opts.length > 0 || structured || !!block || !!cx || !!dv || agyWriteInOpen
  hasPromptNowRef.current = hasNewPromptOnScreen
  useEffect(() => {
    if (sent === null) {
      otherReads.current = 0
      deferredClearSentRef.current = false
      return
    }
    const sentPrompt = sentPromptRef.current
    if (
      (sentPrompt && sentPrompt.approvalKey !== approvalRefreshKey) ||
      Boolean(sentPrompt?.instanceId && screen?.instance_id && screen.instance_id !== sentPrompt.instanceId)
    ) {
      clearSent()
      return
    }
    if (!screen || agyMovedOn) return
    otherReads.current = screen.digest === sent ? 0 : otherReads.current + 1
    if (otherReads.current > 0 && hasNewPromptOnScreen) {
      clearSent()
      return
    }
    if (otherReads.current >= 2) {
      otherReads.current = 0
      refreshConvoRef.current?.()
      if (postAnswerGraceRef.current) {
        deferredClearSentRef.current = true
      } else {
        clearSent()
      }
    }
  }, [sent, screen, hasNewPromptOnScreen, agyMovedOn, approvalRefreshKey])
  useEffect(() => {
    if (!postAnswerGraceActive && deferredClearSentRef.current && sent !== null) {
      deferredClearSentRef.current = false
      clearSent()
    }
  }, [postAnswerGraceActive, sent])
  const agyV2BoundReady = target.agent === 'agy' && Boolean(screen?.instance_id) && (opts.length > 0 || agyWriteInOpen)
  const agyInlineWriteInRef = useRef<HTMLInputElement>(null)
  useEffect(() => {
    if (agyWriteInOpen && active && !isTouchOnly) {
      agyInlineWriteInRef.current?.focus()
    }
  }, [agyWriteInOpen, active, screen?.digest])
  const securityWarning =
    (typeof screen?.security_warning === 'string' && screen.security_warning.trim()) ||
    (target.agent === 'agy' ? extractAgySecurityWarning(screen?.text) : '')
  const waiting = t('convo.waiting', { agent: agentName(target.agent) })
  // C3 (hardened): Prefer server-verified log command ONLY for bound run
  // commands (no fuzzy substring match, never replace file-edit diffs with
  // bare file paths). For Edit/Write/NotebookEdit, keep the full diff intact
  // (folded at >12 lines) and surface the path as title.
  const authCmd = screen
    ? resolveAuthoritativeCommand({
        screenLogCommand: screen.log_command,
        screenLogCommandKind: screen.log_command_kind,
        screenLogToolName: screen.log_tool_name,
        screenLogDescription: screen.log_description,
        screenInstanceId: screen.instance_id,
        contentMismatch: screen.content_mismatch,
        pending,
      })
    : { lines: null, fromLog: false }
  const [agyExpandedFields, setAgyExpandedFields] = useState<Set<string>>(() => new Set())
  const needScreen = !!screen && (ocLiveOnly || (!hasAgyStructured && !authCmd.lines && !block && !cx && !dv && !folds(screen)))
  // (Not told apart, the whole screen, before the choices; else behind its button.)
  // (Only the prompt, as the terminal draws it: not the conversation above it, nor the input box and status bar.)
  const linesShown = trimPlainLines(needScreen || screenRegion.found ? screenRegion.lines : screenRegion.lines.slice(-shownLines))
  // (Its widest line, rules drawn as lines not counted: the text is sized to fit it where it can, else it scrolls sideways.)
  const screenCols = screenColsOf(linesShown)
  const screenBox = (
    // (What is asked could not be told apart on the screen: the screen itself;
    // read again from a button over it that says so, not one over its words.)
    <div className="reply-screen-wrap convo-ask-screen">
      <div className="convo-ask-screen-head">
        <button type="button" className={'btn btn-ghost btn-sm convo-ask-act reply-refresh-btn' + (reading ? ' reading' : '')} onClick={() => void load()} disabled={busy || reading}>
          <RotateCw size={14} aria-hidden="true" />
          {t('reply.refresh')}
        </button>
      </div>
      <pre className="reply-screen" ref={pre} tabIndex={0} aria-label={t('reply.screen')} aria-busy={reading} style={{ '--cols': screenCols } as CSSProperties}>
        {screen ? linesShown.join('').length ? <ScreenText lines={linesShown} /> : t('reply.blank') : t('common.loading')}
      </pre>
    </div>
  )
  useLayoutEffect(() => {
    // (Its end: what it asks is drawn last, at the bottom of the screen.)
    if (pre.current) pre.current.scrollTop = pre.current.scrollHeight
  }, [screen, shown, !block])
  // While an approval/question/trust dialog is first opening, the agent's
  // session file or herdr status may flip to waiting before the terminal screen
  // has finished painting the prompt and its choices. Hold off showing raw
  // terminal fallback (and dangerous bare "Press Enter" buttons) briefly while
  // fast-polling until choices or a settled dialog footer appear.
  //
  // When the backend explicitly marks screen_not_ready: true, interactive
  // option buttons and log-derived AskCard buttons remain suppressed until
  // screen_not_ready clears (even after the 3.5s initial paint timer expires).
  const settledTailText = (() => {
    if (!screen) return ''
    if (target.agent === 'agy' && agyMovedOn) return ''
    const raw = screen.text.replace(/\r/g, '').split('\n')
    const tail: string[] = []
    for (let i = raw.length - 1; i >= 0 && tail.length < 8; i--) {
      const line = raw[i]
      if (!line.trim()) continue
      if (target.agent === 'agy' && /^[ \t]*esc to cancel[ \t]{2,}\S/i.test(line)) continue
      tail.push(line)
    }
    return tail.join('\n')
  })()
  const waitingPaint =
    !agyProactiveSurvey &&
    !agyWorkspaceTrustReady &&
    !startupUpdateReady &&
    !readonlyApproval &&
    !!screen &&
    !failed &&
    sent === null &&
    (serverScreenNotReady ||
      (!structured &&
        !hasAgyStructured &&
        !block &&
        !cx &&
        !dv &&
        !folds(screen) &&
        opts.length === 0 &&
        !/Enter to (?:select|confirm|continue)|Esc to cancel|Esc to skip|esc back|\^c quit|Review your answers|Would you like to proceed\?|Tab to amend|↑↓ select|↑\/↓ Navigate|Permission required|Allow once|enter confirm|enter continue|enter submit|esc dismiss/i.test(settledTailText)))
  const [paintGaveUp, setPaintGaveUp] = useState(false)
  const paintKey = waitSince ? `@${waitSince}` : (call?.id ?? pending?.id ?? target.key)
  useEffect(() => {
    setPaintGaveUp(false)
  }, [paintKey])
  const settlingAsk = !agyProactiveSurvey && !agyWorkspaceTrustReady && !startupUpdateReady && !readonlyApproval && waitingPaint && !paintGaveUp
  const loadNow = useRef(load)
  loadNow.current = load
  useEffect(() => {
    if (!settlingAsk || !active) return
    let stopped = false
    const reread = () => {
      if (!stopped && !document.hidden) void loadNow.current()
    }
    const timers = [250, 600, 1100, 1800, 2600].map((ms) => setTimeout(reread, ms))
    const giveUp = setTimeout(() => {
      if (!stopped) setPaintGaveUp(true)
    }, 3500)
    return () => {
      stopped = true
      for (const tm of timers) clearTimeout(tm)
      clearTimeout(giveUp)
    }
  }, [settlingAsk, active])
  // (Shown as the terminal: read quickly at first, then every 3s, so a screen
  // half drawn when first read turns back into the card without a 3s lag.)
  const liveNow =
    !agyProactiveSurvey &&
    !agyWorkspaceTrustReady &&
    !startupUpdateReady &&
    !readonlyApproval &&
    !ocV2BoundReady &&
    !agyV2BoundReady &&
    !agyMovedOn &&
    ((needScreen && !!target.live && !structured) || serverScreenNotReady) &&
    !failed &&
    sent === null &&
    !settlingAsk
  useEffect(() => {
    if (!liveNow || !active) return
    // (One at a time: a slow host's each read would end the one before it, and none be seen.)
    let stopped = false
    let timer: ReturnType<typeof setTimeout> | undefined
    const delays = [350, 650, 1000, 1500, 3000]
    let stepIdx = 0
    const next = () => {
      const ms = delays[Math.min(stepIdx, delays.length - 1)]
      stepIdx++
      timer = setTimeout(() => {
        if (stopped) return
        if (document.hidden) return next()
        void Promise.resolve(loadNow.current()).finally(() => !stopped && next())
      }, ms)
    }
    next()
    return () => {
      stopped = true
      clearTimeout(timer)
    }
  }, [liveNow, active])
  // Keys answer only the screen the card was taken in hand on (touched,
  // or its focus come in): another screen, read meanwhile, is looked at
  // again (touched again) before a key answers it.
  const [armedFor, setArmedFor] = useState('')
  const arm = () => setArmedFor(screen?.digest ?? '')
  const armed = !!screen && armedFor === screen.digest
  const confirm = useConfirm(screen, activeOpts, (keys, choice) => {
    const keyMatch = activeOpts.find((o) => (choice && (o.rawLabel === choice || o.label === choice)) || (keys.length === 1 && o.key === keys[0]))
    void send(choice ? { keys, choice, choiceKey: keyMatch?.key } : { keys, choiceKey: keyMatch?.key })
  }, act, () => !isCardBusyRef.current() && submitGuard.canSubmit())
  // (The card drawn from the log answers by its own steps: no keys here.)
  const ready = sent === null && !!screen && !busy && !failed && changed !== 'menu' && changed !== 'unreadable' && armedFor === screen.digest && !structured
  const cardRef = useRef<HTMLDivElement>(null)
  // (Not while the terminal itself is shown for it: its keys are the terminal's
  // — taken here first, a digit or Esc pressed there went nowhere.)
  const shownLive = !agyProactiveSurvey && !agyWorkspaceTrustReady && !startupUpdateReady && !readonlyApproval && !serverScreenNotReady && !ocV2BoundReady && !agyV2BoundReady && !agyMovedOn && needScreen && !!target.live && !failed && !structured && !settlingAsk
  // Record structural shape telemetry (never raw text) when falling back to the
  // live terminal view (`panel.waiting`) for an unrecognized waiting screen.
  useEffect(() => {
    if (!shownLive || !target.live || !screen || !active) return
    if (readNoticeDialog(screen.text.split('\n'))) return
    reportScreenFallback(target.agent, screen.text, target.live.sid)
  }, [shownLive, target.live, target.agent, screen, active])
  const refreshStatusRef = useRef(onRefreshStatus)
  refreshStatusRef.current = onRefreshStatus
  useEffect(() => {
    if (!agyMovedOn || !active) return
    refreshStatusRef.current?.()
  }, [agyMovedOn, active, screen?.digest])
  useAnswerKeys(
    active && !agyProactiveSurvey && !agyWorkspaceTrustReady && !startupUpdateReady && !readonlyApproval && !serverScreenNotReady && !structured && !shownLive && !settlingAsk,
    ready,
    opts.filter((o) => !o.truncated).map((o) => o.key),
    held,
    cardRef,
    (k) => {
      if (isCardBusyRef.current() || !submitGuard.canSubmit()) return
      act?.()
      if (cxWords) codexOwn(Number(k), cxWords)
      else confirm.choose(k)
    },
    () => {
      setArmedFor('')
      const el = document.activeElement
      if (el instanceof HTMLElement && cardRef.current?.contains(el)) el.blur()
    },
  )
  if (notWaitingState === 'dismissed') return null
  if (activeReceipt) {
    return (
      <ApprovalStatusRow text={formatReceiptText(activeReceipt, Date.now(), t, choiceText, relTime)} />
    )
  }
  if (sent !== null) {
    const active =
      dismissedSentAtRef.current !== sentAtMs &&
      isLocalResolvedStatusActive(sentAtMs, { nowMs: Math.max(sentNowMs, Date.now()), latestEntryMs, agentRunning })
    if (!active) {
      if (sentAtMs > 0) dismissedSentAtRef.current = sentAtMs
      return null
    }
    return <ApprovalStatusRow text={t('convo.answeredHere')} />
  }
  const refreshInline = () => {
    onRefreshStatus?.()
    onRefreshConvo?.()
    void load()
  }
  if (agyProactiveSurvey && screen?.survey_digest) {
    return (
      <AgyProactiveFeedbackCard
        surveyDigest={screen.survey_digest}
        onSubmitChoice={async (choice) => {
          act?.()
          await target.agyDismissSurvey?.({ survey_digest: screen.survey_digest!, ...(choice && choice !== '0' ? { choice } : {}), ...screenProc(screen) })
          onRefreshStatus?.()
          onRefreshConvo?.()
          await load()
          window.setTimeout(() => {
            onRefreshStatus?.()
            void loadRef.current()
          }, 350)
        }}
        onOpenTerminal={showTerminal}
        onRefresh={refreshInline}
        fresh={fresh}
      />
    )
  }
  if (agyWorkspaceTrustReady && screen?.workspace_path && screen?.trust_digest) {
    return (
      <AgyWorkspaceTrustCard
        agent={target.agent}
        workspacePath={screen.workspace_path}
        trustDigest={screen.trust_digest}
        onSubmit={async (action) => {
          act?.()
          await target.agyTrust?.({ workspace_path: screen.workspace_path!, trust_digest: screen.trust_digest!, action, ...screenProc(screen) })
          onRefreshStatus?.()
          onRefreshConvo?.()
          onNotWaiting?.()
          void load()
        }}
        onOpenTerminal={showTerminal}
        onRefresh={refreshInline}
        fresh={fresh}
      />
    )
  }
  if (startupUpdateReady && screen?.update_digest) {
    return (
      <StartupUpdateSkipCard
        agent={target.agent}
        updateTitle={screen.update_title}
        updateDigest={screen.update_digest}
        onSkip={async () => {
          act?.()
          await target.skipUpdate?.({ update_digest: screen.update_digest!, ...screenProc(screen) })
          onRefreshStatus?.()
          onRefreshConvo?.()
          onNotWaiting?.()
          void load()
        }}
        onOpenTerminal={showTerminal}
        onRefresh={refreshInline}
        fresh={fresh}
      />
    )
  }
  if (readonlyApproval) {
    if (!screen && !failed) return <p className="convo-ask-sent" role="status">{t('common.loading')}</p>
    if (inlineAgySpecialReadonlyReason) {
      const inlineScreenHasProc =
        typeof screen?.pid === 'number' && screen.pid > 0 && typeof screen?.start === 'number' && screen.start > 0
      const inlineCanCloseDialog = Boolean(
        target.agyCloseDialog && screen?.screen_digest && (target.hasProc || inlineScreenHasProc),
      )
      return (
        <AgySpecialReadonlyCard
          reason={inlineAgySpecialReadonlyReason}
          screenDigest={screen?.screen_digest}
          onCloseDialog={
            inlineCanCloseDialog
              ? async (sd) => {
                  act?.()
                  await target.agyCloseDialog!({
                    screen_digest: sd,
                    ...(typeof screen?.pid === 'number' && screen.pid > 0 ? { pid: screen.pid } : {}),
                    ...(typeof screen?.start === 'number' && screen.start > 0 ? { start: screen.start } : {}),
                  })
                  onRefreshStatus?.()
                  onRefreshConvo?.()
                  void load()
                }
              : undefined
          }
          onOpenTerminal={showTerminal}
          fresh={fresh}
        />
      )
    }
    return (
      <ReadonlyApprovalCard
        agent={target.agent}
        summary={failed ? null : screen?.approval_summary}
        asks={failed ? null : screen?.approval_summary?.asks}
        onOpenTerminal={showTerminal}
        fresh={fresh}
      />
    )
  }
  if (settlingAsk || (!screen && !failed)) return <p className="convo-ask-sent" role="status">{t('common.loading')}</p>
  if (agyMovedOn && !failed) return null
  if (serverScreenNotReady) {
    return (
      <div className="convo-ask-conflict" role="status">
        <p className="convo-ask-conflict-text">{t('error.screen_not_ready')}</p>
        {showTerminal && (
          <div className="convo-ask-conflict-actions">
            <button
              type="button"
              className="btn btn-sm convo-ask-act"
              onClick={() => showTerminal()}
            >
              {t('reply.answerInTerminal')}
            </button>
          </div>
        )}
      </div>
    )
  }
  // Errors are rendered at the top of the bottom-anchored card so option buttons
  // never shift upward underneath the pointer on failure.
  const activeRefusalCode = sendRefusalCode || driven.refusalCode || ''
  const needsTerminal =
    notWaitingState === 'in_terminal' ||
    activeRefusalCode === 'approval_terminal_only' ||
    activeRefusalCode === 'cannot_verify' ||
    activeRefusalCode === 'menu_unreadable' ||
    activeRefusalCode === 'partial_sent' ||
    activeRefusalCode === 'typed_not_sent' ||
    activeRefusalCode === 'typed_check_failed' ||
    activeRefusalCode === 'corrald_unknown_result'
  const changedMessage = (c: typeof changed) => {
    const base =
      c === 'answered'
        ? t('reply.answered')
        : c === 'prompt'
          ? t('reply.promptChanged')
          : c === 'instance'
            ? t('reply.instanceChanged')
            : c === 'state'
              ? t('reply.stateChanged')
              : t('reply.changed')
    return appendRefusalRecorded(base, refusalRecorded)
  }
  const errorBanner = error ? (
    needsTerminal && showTerminal ? (
      <div className="convo-ask-conflict convo-ask-err-top" role="alert">
        <p className="convo-ask-conflict-text">{error}</p>
        <div className="convo-ask-conflict-actions">
          <button
            type="button"
            className="btn btn-sm convo-ask-act"
            onClick={() => showTerminal()}
          >
            {t('reply.answerInTerminal')}
          </button>
        </div>
      </div>
    ) : notWaitingState === 'in_terminal' ? (
      <div className="convo-ask-conflict convo-ask-err-top" role="alert">
        <p className="convo-ask-conflict-text">{error}</p>
        <button
          type="button"
          className="btn btn-sm convo-ask-act"
          onClick={() => setShown(true)}
        >
          {t('convo.showScreen')}
        </button>
      </div>
    ) : (
      <p className="err convo-ask-err-top" role="alert">
        {error}
      </p>
    )
  ) : null
  // (What it asks not made out: the terminal itself, with its colours and its
  // layout, keys going to it. Not the words of a screen and two buttons: that
  // was a third way of showing it, worse than either.)
  if (shownLive && target.live) {
    return (
      <div className="convo-ask-live">
        <PanelWindow
          key={target.key}
          sid={target.live.sid}
          agent={target.agent}
          allowPty={target.live.allowPty}
          press={target.live.press}
          active={active}
          visible={visible ?? active}
          onSettled={() => void load()}
          onInput={act}
          toast={toast}
          live={{
            note: t('panel.waiting'),
            onFull: showTerminal,
            canNotice: (target.agent ?? 'claude') === 'claude',
            onNoticeSent: () =>
              markSentRef.current(screenNowRef.current?.digest || 'notice', {
                approvalKey: approvalKeyNowRef.current,
                instanceId: screenNowRef.current?.instance_id ?? '',
              }),
          }}
        />
      </div>
    )
  }
  if (structured && screen && (asking || state.kind === 'review')) {
    return (
      <div className={'convo-ask' + (fresh ? ' is-new' : '')} role="group" aria-label={waiting} aria-busy={busy}>
        {errorBanner}
        {changed === 'menu' || changed === 'unreadable' ? (
          <div className="convo-ask-conflict" role="alert">
            <p className="convo-ask-conflict-text">{appendRefusalRecorded(t(changed === 'unreadable' ? 'reply.menuUnreadable' : 'reply.menuChanged'), refusalRecorded)}</p>
            <div className="convo-ask-conflict-actions">
              <button type="button" className="btn btn-sm convo-ask-act" onClick={() => void load()} disabled={busy || reading}>
                {t('reply.rechoose')}
              </button>
              {changed === 'unreadable' && showTerminal && (
                <button type="button" className="btn btn-sm convo-ask-act" onClick={() => showTerminal()}>
                  {t('reply.answerInTerminal')}
                </button>
              )}
            </div>
          </div>
        ) : changed ? (
          <p className="reply-changed" role="alert">
            {changedMessage(changed)}
          </p>
        ) : null}
        {state.kind === 'question' && asking ? (
          <AskPanel key={(asking.id ?? '') + ':' + askAt} call={asking} index={askAt} shown={state} target={target} drive={driven.drive} busy={busy} alive={stillHere} lead={lead} onTyped={onTyped} onAct={act} ownDraftCorraldOutdated={screen.own_draft_corrald_outdated} ownDraftCorraldSemOutdated={screen.own_draft_corrald_sem_outdated} />
        ) : state.kind === 'review' ? (
          <ReviewPanel shown={state} digest={screen.digest} target={target} drive={driven.drive} busy={busy} alive={stillHere} onAct={act} />
        ) : state.kind === 'plan' && call ? (
          <PlanPanel call={call} shown={state} digest={screen.digest} target={target} drive={driven.drive} busy={busy} onScreen={() => setShown(true)} alive={stillHere} onTyped={onTyped} onAct={act} />
        ) : null}
        {shown && screenBox}
        <div className="convo-ask-more">
          <button type="button" className="btn btn-ghost btn-sm convo-ask-act" aria-expanded={shown} onClick={() => setShown(!shown)}>
            {t(shown ? 'convo.hideScreen' : 'convo.showScreen')}
          </button>
          <button type="button" className="btn btn-ghost btn-sm convo-ask-act" disabled={busy} onClick={() => !busy && void send({ keys: ['esc'] })}>
            {t('convo.pressEscCancel')}
          </button>
        </div>
      </div>
    )
  }
  const q = cx ? cx.question : dv ? dv.title : (screen ? question(screen.text) : '') || block?.question || ''
  const nonToolStartup = !!screen && isNonToolStartupMenu(screen.text, target.agent)
  const termOnlyReason = !!screen && opts.length === 0 ? terminalOnlyStartupReason(screen.text) : null
  const escAction = screen ? escActionOf(screen.text, target.agent) : 'reject'
  const shownQ = agyAskInfo?.ask.question
    ? agyAskInfo.ask.question
    : block?.agent
      ? formatScreenSubagentHeading(block, t)
      : (block && /^Bash command$/i.test(block.head)) || (!block && authCmd.fromLog && !!authCmd.lines)
        ? /^Do you want to proceed\?$/i.test(q) || (!block && authCmd.fromLog)
          ? t('convo.askRun')
          : questionText(q)
        : !block && authCmd.filePathTitle
          ? t('convo.askEdit')
          : !q && agyHasToolPayload && screen?.log_tool_name
            ? t('permHook.toolApproval', { tool: screen.log_tool_name })
            : questionText(q)
  // (A question of Codex's: each choice's label and description apart.)
  // (A Codex question: its "None of the above", which takes the person's
  // own words; the words, where none, a note to the choice clicked.)
  // (Not known what came of the last on a question: the words go nowhere from
  // here — not as a note to whichever choice the cursor is on — while no other
  // question is told apart on its screen, its notes being written there say —
  // review p11-1, p11b-1, p11b-3.)
  const cxKey = screen && target.agent === 'codex' ? codexQuestionKey(screen.text) : null
  const cxStuck = !!codexStuck && (cxKey === null || cxKey === codexStuck)
  const cxq = cx?.kind === 'question' || cxStuck
  const cxOther = cxq ? activeOpts.find((o) => /^None of the above\b/i.test(o.label)) : undefined
  const cleanText = normalizeInlineText(text).trim()
  const cxWords = cxq && !cxStuck ? cleanText : ''
  const shownOpts =
    cx?.kind === 'question'
      ? codexOptions(activeOpts.map((o) => o.label)).map((c, i) => ({ ...activeOpts[i], ...c, ...(/^None of the above$/i.test(c.label) ? { desc: t('convo.askNotes') } : {}) }))
      : agyAskInfo && agyAskInfo.ask.options?.length
        ? (() => {
            const stripOpt = (s: string) => s.replace(/^\[[ ✔✓xX]\]\s+/, '').trim()
            const matchOpt = (optLabel: string, askOptLabel: string) => {
              const a = stripOpt(optLabel).toLowerCase()
              const b = askOptLabel.trim().toLowerCase()
              if (!a || !b) return false
              if (a === b) return true
              const p = a.replace(/(?:\.\.\.|…)+$/, '').trim()
              return p.length >= 2 && (a.endsWith('…') || a.endsWith('...')) && b.startsWith(p)
            }
            const askOpts = agyAskInfo.ask.options
            return activeOpts.map((o, i) => {
              const atI = askOpts[i]
              const matched = (atI && matchOpt(o.label, atI.label) ? atI : null) ?? askOpts.find((c) => matchOpt(o.label, c.label))
              if (!matched?.description) return o
              if (!o.desc || o.desc.endsWith('…') || o.desc.endsWith('...') || matched.description.length > o.desc.length) {
                return { ...o, desc: matched.description }
              }
              return o
            })
          })()
        : activeOpts
  return (
    <div className={'convo-ask' + (fresh ? ' is-new' : '')} role="group" aria-label={waiting} ref={cardRef} aria-busy={busy} onPointerDown={arm} onFocus={arm}>
      {errorBanner}
      <div className="convo-ask-q">{shownQ || waiting}</div>
      {cx?.kind === 'question' && cx.total > 1 && <p className="convo-ask-of">{t('convo.askQuestionOf', { i: cx.index, n: cx.total })}</p>}
      {agyAskInfo && (agyAskInfo.ask.header || agyAskInfo.total > 1 || agyAskInfo.ask.multi) && (
        <div className="convo-ask-agy-meta" data-agy-structured="ask">
          {agyAskInfo.ask.header && <span className="convo-ask-agy-pill">{agyAskInfo.ask.header}</span>}
          {agyAskInfo.total > 1 && <span className="convo-ask-of">{t('convo.askQuestionOf', { i: agyAskInfo.index + 1, n: agyAskInfo.total })}</span>}
          {agyAskInfo.ask.multi && <span className="convo-ask-agy-pill">{t('convo.agyMultiSelectHint')}</span>}
        </div>
      )}
      {driven.unsure && <p className="reply-changed" role="alert">{t('ask.unsure')}</p>}
      {securityWarning && (
        <div className="convo-ask-security-warn" role="note">
          <ShieldAlert size={15} className="convo-ask-security-warn-ic" aria-hidden="true" />
          <p className="convo-ask-security-warn-text">{securityWarning}</p>
        </div>
      )}
      {(() => {
        if (agyHasToolPayload) {
          return (
            <div className="convo-ask-asked convo-ask-agy-structured" data-agy-structured="tool">
              {(screen?.log_tool_name || screen?.log_bypass_sandbox) && (
                <div className="convo-ask-agy-head">
                  {screen?.log_tool_name && (
                    <code className="convo-ask-ro-code convo-ask-agy-tool" data-agy-tool-name={screen.log_tool_name}>
                      {screen.log_tool_name}
                    </code>
                  )}
                  {screen?.log_bypass_sandbox && (
                    <span className="convo-ask-bypass-badge" role="note" data-bypass-sandbox="true">
                      {t('permHook.field.bypass_sandbox')}
                    </span>
                  )}
                </div>
              )}
              {(agyToolView?.description || screen?.log_description) && (
                <p className="convo-ask-desc">{agyToolView?.description || screen?.log_description}</p>
              )}
              {agyVisibleFields.length > 0 && (
                <div className="convo-ask-fields">
                  {agyVisibleFields.map((field, idx) => {
                    const fieldKey = `${screen?.instance_id ?? screen?.digest ?? ''}:${idx}`
                    const expanded = agyExpandedFields.has(fieldKey)
                    const shownText = field.collapsible && !expanded ? field.preview : field.value
                    return (
                      <div key={idx} className="convo-ask-field">
                        <div className="convo-ask-field-head">
                          <span className={'convo-ask-field-label' + (field.isRawLabel ? ' is-raw' : '')}>{field.label}</span>
                          {field.collapsible && (
                            <button
                              type="button"
                              className="link-btn convo-ask-expand-btn"
                              aria-expanded={expanded}
                              onClick={() =>
                                setAgyExpandedFields((prev) => {
                                  const next = new Set(prev)
                                  if (next.has(fieldKey)) next.delete(fieldKey)
                                  else next.add(fieldKey)
                                  return next
                                })
                              }
                            >
                              {expanded ? t('permHook.collapse') : t('permHook.showFull', { n: field.totalChars })}
                            </button>
                          )}
                        </div>
                        {field.code ? (
                          <pre className={'convo-pre convo-ask-block' + (expanded ? ' is-expanded' : '')}>{shownText}</pre>
                        ) : (
                          <p className="convo-ask-desc">{shownText}</p>
                        )}
                      </div>
                    )
                  })}
                </div>
              )}
              {screen?.log_tool_input_truncated && block && block.lines.length > 0 && (
                <Asked lines={block.lines} reason={block.reason} desc={block.desc} notes={block.notes} promptNote={block.promptNote} commandClipped={block.commandClipped} onOpenTerminal={showTerminal} />
              )}
              {screen?.log_tool_input_truncated && (
                <p className="convo-ask-note" role="note" data-tool-input-truncated="true">
                  {t('convo.agyToolInputTruncated')}
                </p>
              )}
            </div>
          )
        }
        if (authCmd.lines && authCmd.lines.length > 0) {
          const descList = authCmd.desc ? [authCmd.desc] : block?.desc
          return <Asked lines={authCmd.lines} desc={descList} notes={block?.notes} rawLines onOpenTerminal={showTerminal} />
        }
        const fileTitle = authCmd.filePathTitle
        const blockDesc = fileTitle
          ? [fileTitle, ...(block?.desc ?? []).filter((d) => d.trim() !== fileTitle)]
          : block?.desc
        return (
          <>
            {block && <Asked lines={block.lines} reason={block.reason} desc={blockDesc} notes={block.notes} promptNote={block.promptNote} commandClipped={block.commandClipped} onOpenTerminal={showTerminal} />}
            {!block && cx && cx.kind !== 'question' && (cx.lines.length > 0 || !!cx.reason) && <Asked lines={cx.lines} reason={cx.reason} commandClipped={cx.commandClipped} onOpenTerminal={showTerminal} />}
          </>
        )
      })()}
      {codexPartial && opts.length > 0 && (
        <div className="convo-ask-conflict" role="note">
          <p className="convo-ask-conflict-text">{t('convo.askMenuPartial')}</p>
          {showTerminal && (
            <div className="convo-ask-conflict-actions">
              <button type="button" className="btn btn-sm convo-ask-act" onClick={() => showTerminal()}>
                {t('panel.full')}
              </button>
            </div>
          )}
        </div>
      )}
      {dv && dv.lines.length > 0 && <Asked lines={dv.lines} />}
      {termOnlyReason && (
        <div className="convo-ask-conflict" role="note">
          <p className="convo-ask-conflict-text">{t(termOnlyReason === 'relogin' ? 'convo.startupReloginTerminal' : 'convo.startupSetupTerminal')}</p>
          {showTerminal && (
            <div className="convo-ask-conflict-actions">
              <button type="button" className="btn btn-sm convo-ask-act" onClick={() => showTerminal()}>
                {t('reply.answerInTerminal')}
              </button>
            </div>
          )}
        </div>
      )}
      {/* (Not where its choices were read, as an arrow list's rows: the screen is there for what the question is about, not as a warning — 11-15.) */}
      {!termOnlyReason && ((!agyWriteInOpen && !agyV2BoundReady && needScreen && !(opts.length > 0 && opts.every((o) => o.keys))) || !!screen?.cut) && !failed && <p className="convo-ask-unread">{t(screen?.cut ? 'reply.cut' : 'convo.askUnread')}</p>}
      {failed ? (
        <LoadError onRetry={() => void load()} />
      ) : (
        <>
          {changed === 'menu' || changed === 'unreadable' ? (
            <div className="convo-ask-conflict" role="alert">
              <p className="convo-ask-conflict-text">{appendRefusalRecorded(t(changed === 'unreadable' ? 'reply.menuUnreadable' : 'reply.menuChanged'), refusalRecorded)}</p>
              <div className="convo-ask-conflict-actions">
                <button type="button" className="btn btn-sm convo-ask-act" onClick={() => void load()} disabled={busy || reading}>
                  {t('reply.rechoose')}
                </button>
                {changed === 'unreadable' && showTerminal && (
                  <button type="button" className="btn btn-sm convo-ask-act" onClick={() => showTerminal()}>
                    {t('reply.answerInTerminal')}
                  </button>
                )}
              </div>
            </div>
          ) : changed ? (
            <p className="reply-changed" role="alert">
              {changedMessage(changed)}
            </p>
          ) : null}
          {needScreen && screenBox}
          {opts.length > 0 && (
            <div className="convo-ask-opts" role="group" aria-label={t('reply.choices')}>
              {shownOpts.map((o) => {
                const c = choiceText(o.label)
                const lasts = lasting(o.label)
                const danger = lasts === 'danger'
                const isSendingThis = busy && sendingKey === o.key
                return (
                  <button key={o.key} type="button" className={'convo-ask-opt' + (danger ? ' is-danger' : '') + (confirm.asked === o.key ? ' is-confirm' : '') + (isSendingThis ? ' is-sending' : '')} disabled={!screen || busy || changed === 'menu' || changed === 'unreadable' || !!o.truncated} onClick={() => !busy && !o.truncated && (cxWords ? codexOwn(Number(o.key), cxWords) : confirm.choose(o.key))}>
                    <span className="convo-ask-key is-num" aria-hidden="true">{o.key}</span>
                    {/* (Its words as Claude Code wrote them, where shown in Chinese: on a pointer's rest.) */}
                    <span className="convo-ask-what" title={c.original || undefined}>
                      <span className="convo-ask-label">{c.text}</span>
                      {o.desc && <span className="convo-ask-desc">{o.desc}</span>}
                      {lasts && (
                        <span className={'convo-ask-desc ' + (danger ? 'is-danger' : 'is-lasting')}>
                          {t(confirm.asked === o.key ? (danger ? 'convo.askDangerConfirm' : 'convo.askConfirm') : danger ? 'convo.askDanger' : lasts === 'rule' ? 'convo.askRule' : lasts === 'install' ? 'convo.askInstall' : 'convo.askMode')}
                        </span>
                      )}
                    </span>
                    {isSendingThis && <span className="convo-ask-sending-tag">{t('reply.sendingChoice')}</span>}
                  </button>
                )
              })}
            </div>
          )}
          {target.agent === 'agy' &&
            !agyWriteInOpen &&
            activeOpts.length > 0 &&
            activeOpts.some((o) => /^\[[ ✔✓xX]\]\s/.test(o.rawLabel ?? o.label)) &&
            !activeOpts.some((o) => /^(?:Submit(?:\s+All)?|Next)$/i.test((o.rawLabel ?? o.label).trim())) && (
            <div className="convo-ask-submit">
              <button
                type="button"
                className="btn btn-primary btn-sm convo-ask-act"
                data-agy-submit-multi="true"
                disabled={!screen || busy || changed === 'menu' || changed === 'unreadable'}
                onClick={() => {
                  if (busy) return
                  const marks = screen ? [...screen.text.matchAll(/^[ \t│┃|]*[❯›>]\s*(\d)[.)]/gm)] : []
                  const curKey = marks.length ? marks[marks.length - 1][1] : null
                  const curIdx = curKey ? activeOpts.findIndex((o) => o.key === curKey) : -1
                  if (
                    curIdx > 0 &&
                    /^(?:\[[ ✔✓xX]\]\s+)?Write-in(?:\.\.\.|…)?$/i.test((activeOpts[curIdx].rawLabel ?? activeOpts[curIdx].label).trim())
                  ) {
                    const prevOpt = activeOpts[curIdx - 1]
                    if (!/^(?:\[[ ✔✓xX]\]\s+)?Write-in(?:\.\.\.|…)?$/i.test((prevOpt.rawLabel ?? prevOpt.label).trim())) {
                      void send({ keys: ['up', 'enter'], choice: prevOpt.rawLabel ?? prevOpt.label })
                      return
                    }
                  }
                  confirm.enter()
                }}
              >
                {t('convo.agySubmitMulti')}
              </button>
            </div>
          )}
          {(() => {
            // (Claude Code's permission, amend offered: one note input + explicit Deny/Allow buttons,
            // replacing the redundant third free-text form below.)
            const canAmend = !!target.fill && !!screen && /Tab to amend/.test(screen.text) && !amendStuck
            const amendYes = canAmend ? opts.find((o) => /^Yes$/.test(o.label)) : undefined
            const amendNo = canAmend ? opts.find((o) => /^No$/.test(o.label)) : undefined
            const showAmend = !!(amendYes || amendNo)
            if (showAmend) {
              return (
                <AmendBox
                  keep={call?.id ? `${target.key} ${call.id} amend` : undefined}
                  busy={busy}
                  onTyped={onTyped}
                  onNo={amendNo ? (w) => amend(Number(amendNo.key), false, w) : undefined}
                  onYes={amendYes ? (w) => amend(Number(amendYes.key), true, w) : undefined}
                />
              )
            }
            if (dv || nonToolStartup) return null
            if (ocV2BoundReady) return null
            if (target.agent === 'agy' && !agyWriteInOpen) return null
            return (
              <form
                className="convo-ask-text"
                onSubmit={
                  cxq
                    ? (e) => {
                        e.preventDefault()
                        if (!busy && cxOther && cxWords) codexOwn(Number(cxOther.key), cxWords)
                      }
                    : submit
                }
              >
                <input
                  ref={agyWriteInOpen ? agyInlineWriteInRef : undefined}
                  className="input"
                  value={text}
                  maxLength={2000}
                  disabled={cxStuck || busy}
                  placeholder={t(agyWriteInOpen ? 'convo.agyWriteInPlaceholder' : cxq && !cxOther ? 'convo.askCodexNote' : opts.length > 0 ? 'convo.askOwnText' : 'convo.askText')}
                  aria-label={t(agyWriteInOpen ? 'convo.agyWriteInPlaceholder' : cxq && !cxOther ? 'convo.askCodexNote' : opts.length > 0 ? 'convo.askOwnText' : 'convo.askText')}
                  autoCapitalize="none"
                  autoCorrect="off"
                  onChange={(e) => {
                    const v = normalizeInlineText(e.target.value)
                    setText(v)
                    // (Typing an answer is using the conversation: a preview tab is kept open, as the box's.)
                    if (v.trim()) onTyped?.()
                  }}
                />
                {!(cxq && !cxOther) && (
                  <button className="btn" disabled={!screen || busy || cxStuck || !cleanText}>
                    {t('reply.send')}
                  </button>
                )}
              </form>
            )
          })()}
          {cxq && cxWords && <p className="convo-ask-hint">{t(cxOther ? 'convo.askCodexOwn' : 'convo.askCodexNoteHint')}</p>}
          {/* (The keys, on a line of their own: words, not to be taken for buttons. Only
              once the card is in hand do they answer it: said so till then.) */}
          {!isTouchOnly && opts.length > 0 && (
            <p className="convo-ask-keys">
              {t(
                target.agent === 'codex' ? (armed ? 'convo.askKeysCodex' : 'convo.askKeysArmCodex') : armed ? 'convo.askKeys' : 'convo.askKeysArm',
                { n: opts.length },
              )}
            </p>
          )}
          {shown && !needScreen && screenBox}
          {(!needScreen || opts.length === 0) && (
            <div className="convo-ask-more">
              {/* (The screen shown whole already: no button to show it.) */}
              {!needScreen && (
                <button type="button" className="btn btn-ghost btn-sm convo-ask-act" aria-expanded={shown} onClick={() => setShown(!shown)}>
                  {t(shown ? 'convo.hideScreen' : 'convo.showScreen')}
                </button>
              )}
              {opts.length === 0 && !termOnlyReason && !agyWriteInOpen && (
                <button type="button" className={'btn btn-ghost btn-sm convo-ask-act' + (confirm.asked === 'enter' ? ' is-confirm' : '')} disabled={!screen || busy} onClick={() => !busy && confirm.enter()}>
                  {t(confirm.asked === 'enter' ? 'reply.enterAgain' : 'convo.pressEnter')}
                </button>
              )}
              {(agyWriteInOpen || ((opts.length === 0 || (codexPartial && !opts.some((o) => /^No\b/i.test(o.label)))) && escAction !== 'none')) && !termOnlyReason && (
                // (With choices, the last one says no, and Esc does too; without choices or when the No option fell off a short Codex pane, keep Esc available.)
                <button type="button" className="btn btn-ghost btn-sm convo-ask-act" disabled={!screen || busy} onClick={() => !busy && void send({ keys: ['esc'] })}>
                  {agyWriteInOpen ? t('convo.pressEscBack') : escActionLabel(escAction, 'convo.pressEsc')}
                </button>
              )}
            </div>
          )}
        </>
      )}
    </div>
  )
}
