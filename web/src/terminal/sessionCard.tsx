// The session card: what the conversation's agent works in and on, at one
// look — its folder and git (read when the card opens, never while shut:
// GET …/git, then …/git/pr), what changed, what runs in the background, its
// tasks, its context and model. Over the thread from a button in its bar on
// a wide screen; from the bar's ⋮ menu, as a sheet from the bottom, on a
// narrow one. Groups with nothing to say are not shown; values not known are
// not shown either (no "0%" for an unknown window).
//
// Nothing here changes the repository: committing or opening a pull request
// is asked of the agent, in words put in the composer for the person to send
// (the agent knows where its work stands; a commit from here could take a
// half-made change, or meet the agent's own git).
import { useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { AppLink } from '../components/AppLink'
import { Activity, Bot, Check, ChevronDown, ChevronRight, Copy, Cpu, Eye, EyeOff, FolderOpen, Gauge, GitBranch, GitCommitHorizontal, GitCompareArrows, GitFork, GitPullRequest, KeyRound, ListTodo, Maximize2, MessageSquareText, Search, SquareTerminal, Terminal, X } from 'lucide-react'
import { api, ApiError, authGen } from '../api'
import { t } from '../i18n'
import { copyText, Dialog, DialogHead, MenuLayer, useToast, type MenuItem } from '../components/ui'
import { placePopoverLeft, type PopoverSide } from '../components/popoverScroll'
import { recordGitInfoWorktree } from './worktreeCache'
import { formatSwrKey, GIT_SWR_FRESH_MS, gitSwrCache } from './swrCache'
import { resolveCardSessionIdentity } from './sessionIdentity'
import { formatCardWorktreeMeta, formatInspectWorktreeTag } from './worktreeLogic'
import { duration } from './convoTime'
import { AgentIcon, agentMark } from './agentIcons'
import type { ConvoTask } from './conversation'
import { formatIdleFoldLabel, IDLE_CHILDREN_KEEP, mergeAndSortChildren, splitIdleChildEntries, type ChildRowEntry, type RowCmds, type RowTask } from './agentOrder'
import {
  createPaneEnvRevealState,
  envCopyValue,
  envDisplayValue,
  envReasonKey,
  failPaneEnvReveal,
  filterPaneEnvVars,
  finishPaneEnvReveal,
  hidePaneEnvVar,
  resetPaneEnvReveal,
  startPaneEnvReveal,
  type PaneEnvResponse,
  type PaneEnvRevealState,
  type PaneEnvVar,
} from './paneEnv'

type GitInfo = {
  repo: boolean
  reason?: string
  dir?: string
  root?: string
  branch?: string
  detached?: boolean
  upstream?: string
  ahead?: number
  behind?: number
  status: boolean
  changed: number
  untracked: number
  last?: { hash: string; time: number; subject: string }
  base?: string
  base_ahead?: number
  diff?: { files: number; add: number; del: number }
  worktree?: boolean
  worktree_main?: string
  worktree_count?: number
}
type GitPR = { gh: boolean; pr: { number: number; state: string; title: string; url: string; draft: boolean } | null }

type PaneInspect = {
  mode: string
  pane?: string
  shell_pid?: number
  zoomed?: boolean
  processes?: { pid: number; name: string; cmdline?: string; cwd?: string }[]
  explain?: {
    agent?: string
    authority?: string
    screen_skipped?: boolean
    skip_reason?: string
    matched_rules?: { id: string; state?: string; region?: string }[]
  }
  worktree?: {
    linked: boolean
    branch?: string
    path?: string
    repo_name?: string
    total?: number
  }
}

export interface CardFile {
  path: string
  add: number
  del: number
  key: string // (the answer whose changes panel shows it)
}

export interface CardData {
  sid: string
  pane: string
  hostId?: number
  pid?: number
  start?: number
  gen?: number
  sessionId?: string
  agent?: string
  sessionName?: string
  // What the agent's log says it changed, of what is loaded of it.
  edits: { files: CardFile[]; add: number; del: number } | null
  running: { id: string; kind: string; what: string; ts?: string; agent?: string; task?: string }[]
  // What its processes on the host say it left running in the background,
  // its turn over (11-15: the bar said "5 background commands", and which
  // was nowhere to be seen); those the log tells of already not again.
  cmds?: RowCmds
  // Unified background tasks (running first, ended after) shared with the
  // sidebar/mobile list so header counts and task entries stay identical.
  bgTasks?: { live: RowTask[]; ended: RowTask[]; overflowCount?: number; openTaskIds?: ReadonlySet<string> }
  tasks: ConvoTask[] | null
  ctx: { used: number; window?: number } | null
  model?: string
  effort?: string
  mode?: string
}

export interface CardGitSummary {
  repo: boolean
  status: boolean
  changed: number
  untracked: number
}

export interface CardActs {
  onFolder?: (dir: string) => void // (the file panel, there)
  onChanges: (key: string, path?: string) => void
  onGitChanges?: (against: 'work' | 'base', base?: string) => void // (the Changes view: from the git counts)
  onRunning: (id: string) => void
  onBgTask?: (task: RowTask) => void
  onDraft?: (text: string) => void // (words put in the composer, not sent)
}

const tokens = (n: number) => (n >= 1e6 ? (n / 1e6).toFixed(n >= 1e7 ? 0 : 1) + 'M' : n >= 1e3 ? Math.round(n / 1e3) + 'K' : String(n))
const shortDir = (p: string) => {
  const parts = p.split('/').filter(Boolean)
  return parts.length > 3 ? '…/' + parts.slice(-3).join('/') : p
}
const baseName = (p: string) => p.slice(p.lastIndexOf('/') + 1)
const FILES_SHOWN = 5

function useGit(
  sid: string,
  pane: string,
  hostId?: number,
  scope?: { pid?: number; start?: number; agentSession?: string; gen?: number },
) {
  const swrKey = sid
    ? formatSwrKey({
        accountGen: authGen(),
        sessionId: sid,
        pane,
        pid: scope?.pid,
        start: scope?.start,
        agentSession: scope?.agentSession,
        gen: scope?.gen,
      })
    : ''
  const [gitState, setGitState] = useState<{ key: string; git: GitInfo | null }>(() => {
    if (!swrKey) return { key: '', git: null }
    const cached = gitSwrCache.read(swrKey, Date.now(), { freshMs: GIT_SWR_FRESH_MS })
    return { key: swrKey, git: cached.hit && cached.value ? (cached.value as GitInfo) : null }
  })
  const [prState, setPRState] = useState<{ key: string; pr: GitPR | null }>({ key: swrKey, pr: null })
  const [error, setError] = useState('')
  const [again, setAgain] = useState(0)
  useEffect(() => {
    const ctl = new AbortController()
    const q = pane ? '?pane=' + encodeURIComponent(pane) : ''
    setError('')
    setPRState((cur) => (cur.key === swrKey ? cur : { key: swrKey, pr: null }))
    const reqAccount = authGen()
    const cached = swrKey
      ? gitSwrCache.read(swrKey, Date.now(), { freshMs: GIT_SWR_FRESH_MS })
      : { hit: false, value: undefined, fresh: false, fetchedAt: 0 }
    if (cached.hit && cached.value) {
      setGitState({ key: swrKey, git: cached.value as GitInfo })
    } else {
      setGitState({ key: swrKey, git: null })
    }
    const fetchPR = (g: GitInfo) => {
      // (Its pull request only of a branch of a repository: gh asked apart, a network call of the host's.)
      if (g.repo && g.branch)
        api<GitPR>(
          'GET',
          `/api/sessions/${sid}/git/pr?` + new URLSearchParams({ pane, root: g.root ?? '', branch: g.branch }).toString(),
          undefined,
          { signal: ctl.signal, timeoutMs: 20000 },
        ).then(
          (p) => !ctl.signal.aborted && authGen() === reqAccount && setPRState({ key: swrKey, pr: p }),
          () => {},
        )
    }
    if (again === 0 && cached.hit && cached.fresh && cached.value) {
      fetchPR(cached.value as GitInfo)
      return () => ctl.abort()
    }
    const writeToken = gitSwrCache.beginRequest(swrKey)
    api<GitInfo>('GET', `/api/sessions/${sid}/git${q}`, undefined, { signal: ctl.signal, timeoutMs: 20000 }).then(
      (g) => {
        if (ctl.signal.aborted || authGen() !== reqAccount) return
        let resolved: GitInfo = g
        if (swrKey && !gitSwrCache.commit(writeToken, g, Date.now())) {
          const latest = gitSwrCache.read(swrKey, Date.now(), { freshMs: GIT_SWR_FRESH_MS })
          if (!latest.hit || !latest.value) return
          resolved = latest.value as GitInfo
        }
        setGitState({ key: swrKey, git: resolved })
        recordGitInfoWorktree(hostId, resolved, sid)
        fetchPR(resolved)
      },
      (e) => !ctl.signal.aborted && setError(e instanceof ApiError && e.code === 'busy' ? t('card.gitBusy') : t('card.gitFailed')),
    )
    return () => ctl.abort()
  }, [sid, pane, hostId, again, swrKey])
  const git = gitState.key === swrKey ? gitState.git : null
  const pr = prState.key === swrKey ? prState.pr : null
  return { git, pr, error, retry: () => setAgain((n) => n + 1) }
}

function usePaneInspect(sid: string, pane: string, enabled: boolean) {
  const [inspect, setInspect] = useState<PaneInspect | null>(null)
  const [loading, setLoading] = useState(false)
  useEffect(() => {
    if (!enabled) return
    const ctl = new AbortController()
    const q = pane ? '?pane=' + encodeURIComponent(pane) : ''
    setLoading(true)
    api<PaneInspect>('GET', `/api/sessions/${sid}/pane-inspect${q}`, undefined, { signal: ctl.signal, timeoutMs: 12000 })
      .then((res) => !ctl.signal.aborted && setInspect(res))
      .catch(() => {})
      .finally(() => !ctl.signal.aborted && setLoading(false))
    return () => ctl.abort()
  }, [sid, pane, enabled])
  return { inspect, loading }
}

// Reads environment variables of the pane's foreground process strictly on
// demand when the user expands the Environment Variables section (never
// pre-fetched or polled). Cleared when collapsed or switched to another pane.
function usePaneEnv(sid: string, pane: string, enabled: boolean) {
  const [env, setEnv] = useState<PaneEnvResponse | null>(null)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [revealState, setRevealState] = useState<PaneEnvRevealState>(() => createPaneEnvRevealState())
  const revealStateRef = useRef<PaneEnvRevealState>(revealState)
  const revealCtlsRef = useRef<Map<string, AbortController>>(new Map())
  const [again, setAgain] = useState(0)

  const updateReveal = (fn: (cur: PaneEnvRevealState) => PaneEnvRevealState) => {
    const next = fn(revealStateRef.current)
    revealStateRef.current = next
    setRevealState(next)
  }

  const abortAllReveals = () => {
    for (const ctl of revealCtlsRef.current.values()) ctl.abort()
    revealCtlsRef.current.clear()
  }

  useEffect(() => {
    abortAllReveals()
    updateReveal(resetPaneEnvReveal)
    if (!enabled) {
      return
    }
    const ctl = new AbortController()
    const q = pane ? '?pane=' + encodeURIComponent(pane) : ''
    setLoading(true)
    setError('')
    api<PaneEnvResponse>('GET', `/api/sessions/${sid}/pane-env${q}`, undefined, { signal: ctl.signal, timeoutMs: 12000 })
      .then((res) => !ctl.signal.aborted && setEnv(res))
      .catch((e) => {
        if (ctl.signal.aborted) return
        setError(e instanceof ApiError && e.code === 'ssh_channels_busy' ? t('card.envBusy') : t('card.envReasonFailed'))
      })
      .finally(() => !ctl.signal.aborted && setLoading(false))
    return () => {
      ctl.abort()
      abortAllReveals()
      updateReveal(resetPaneEnvReveal)
    }
  }, [sid, pane, enabled, again])

  const reveal = async (name: string) => {
    const { state: next, token } = startPaneEnvReveal(revealStateRef.current, name)
    if (!token) return
    revealStateRef.current = next
    setRevealState(next)
    const ctl = new AbortController()
    revealCtlsRef.current.set(name, ctl)
    try {
      const res = await api<{ name: string; value: string }>(
        'POST',
        `/api/sessions/${sid}/pane-env/reveal`,
        { pane, name },
        { signal: ctl.signal, timeoutMs: 12000 },
      )
      if (!ctl.signal.aborted) {
        updateReveal((cur) => finishPaneEnvReveal(cur, name, token, res.value))
      }
    } catch {
      if (!ctl.signal.aborted) {
        updateReveal((cur) => failPaneEnvReveal(cur, name, token))
      }
    } finally {
      if (revealCtlsRef.current.get(name) === ctl) {
        revealCtlsRef.current.delete(name)
      }
    }
  }

  const hide = (name: string) => {
    const ctl = revealCtlsRef.current.get(name)
    if (ctl) {
      ctl.abort()
      revealCtlsRef.current.delete(name)
    }
    updateReveal((cur) => hidePaneEnvVar(cur, name))
  }

  return {
    env,
    loading,
    error,
    revealed: revealState.revealed,
    revealing: revealState.revealing,
    revealErr: revealState.error ? t('card.envRevealFailed') : '',
    reveal,
    hide,
    retry: () => setAgain((n) => n + 1),
  }
}

// (more: it opens a view of its own, the Changes view — a chevron says so.)
function Row({ icon, children, sub, onClick, title, more, className }: { icon: ReactNode; children: ReactNode; sub?: ReactNode; onClick?: () => void; title?: string; more?: boolean; className?: string }) {
  const body = (
    <>
      <span className="scard-ic" aria-hidden="true">{icon}</span>
      <span className="scard-text">
        <span className="scard-main">{children}</span>
        {sub && <span className="scard-sub">{sub}</span>}
      </span>
      {more && onClick && <ChevronRight size={16} className="scard-chev" aria-hidden="true" />}
    </>
  )
  return onClick ? (
    <button type="button" className={'scard-row is-act' + (className ? ' ' + className : '')} onClick={onClick} title={title}>
      {body}
    </button>
  ) : (
    <div className={'scard-row' + (className ? ' ' + className : '')} title={title}>
      {body}
    </div>
  )
}

function endedTaskSub(x: RowTask): string {
  const base =
    x.status === 'failed'
      ? x.code !== undefined && x.code !== 0
        ? t('convo.bgStatusFailedCode', { code: x.code })
        : t('convo.bgStatusFailed')
      : x.status === 'stopped'
        ? t('convo.bgStatusStopped')
        : x.code !== undefined && x.code !== 0
          ? t('convo.bgStatusEndedCode', { code: x.code })
          : t('convo.bgStatusEnded')
  const took = x.endedAt && x.since && x.endedAt >= x.since ? t('convo.bgTook', { for: duration(x.endedAt - x.since) }) : ''
  return [base, took].filter(Boolean).join(' · ')
}

// Read-only list of an agent's background commands and background agents:
// live items first, ended items after folded with the same IDLE_CHILDREN_KEEP
// rule as AgentList. Reused by Dock Info / SessionCard and the phone bottom sheet.
export function BgTasksSheetDialog({
  title,
  listKey,
  live,
  ended,
  overflowCount = 0,
  openTaskIds,
  parentAgent,
  onOpen,
  onClose,
}: {
  title: string
  listKey: string
  live: readonly RowTask[]
  ended: readonly RowTask[]
  overflowCount?: number
  openTaskIds?: ReadonlySet<string>
  parentAgent?: string
  onOpen: (task: RowTask) => void
  onClose: () => void
}) {
  return (
    <Dialog title={title} onClose={onClose} hideTitle className="dlg scard-dialog">
      <DialogHead title={title} onClose={onClose} />
      <div className="dlg-body scard" data-sec="running">
        <section className="scard-sec">
          <BgTasksList
            key={listKey}
            live={live}
            ended={ended}
            overflowCount={overflowCount}
            openTaskIds={openTaskIds}
            parentAgent={parentAgent}
            onOpen={onOpen}
            close={onClose}
          />
        </section>
      </div>
    </Dialog>
  )
}

export function BgTasksList({
  live,
  ended,
  overflowCount = 0,
  openTaskIds,
  parentAgent,
  onOpen,
  close,
  heading,
}: {
  live: readonly RowTask[]
  ended: readonly RowTask[]
  overflowCount?: number
  openTaskIds?: ReadonlySet<string>
  parentAgent?: string
  onOpen: (task: RowTask) => void
  close: () => void
  heading?: boolean
}) {
  const [endedOpen, setEndedOpen] = useState(false)
  const now = Date.now()
  const sortedEnded = useMemo(() => mergeAndSortChildren([], ended), [ended])
  const endedSplit = useMemo(() => splitIdleChildEntries(sortedEnded, endedOpen, { openTaskIds }), [sortedEnded, endedOpen, openTaskIds])
  const visibleEnded = useMemo(
    () => endedSplit.visible.map((e) => (e as Extract<ChildRowEntry, { kind: 'task' }>).task),
    [endedSplit.visible],
  )
  const foldedCount = endedSplit.foldedCount
  const canCollapseEnded = endedOpen && endedSplit.foldableCount > IDLE_CHILDREN_KEEP
  const foldLabel =
    foldedCount > 0 || canCollapseEnded
      ? canCollapseEnded
        ? formatIdleFoldLabel(
            endedSplit.collapsibleCmdCount,
            endedSplit.collapsibleAgentCount,
            true,
            t,
            endedSplit.collapsibleTaskAgentCount,
            endedSplit.collapsibleFailedCount,
          )
        : formatIdleFoldLabel(
            endedSplit.foldedCmdCount,
            endedSplit.foldedAgentCount,
            false,
            t,
            endedSplit.foldedTaskAgentCount,
            endedSplit.foldedFailedCount,
          )
      : null
  const renderMain = (x: RowTask) =>
    x.kind === 'cmd' && (!x.name || (x.cmd && x.name === x.cmd)) ? (
      <code className="scard-one scard-cmd">{x.cmd || x.name || t('convo.bgCmd')}</code>
    ) : (
      <span className="scard-one">{x.name || x.cmd || t(x.kind === 'agent' ? 'convo.bgAgent' : 'convo.bgCmd')}</span>
    )
  const renderIcon = (x: RowTask) => {
    if (x.kind === 'agent') {
      const prog = x.agent || parentAgent
      return prog && agentMark(prog) ? <AgentIcon program={prog} size={16} bare /> : <Bot size={16} />
    }
    return x.agentHint && agentMark(x.agentHint) ? <AgentIcon program={x.agentHint} size={16} bare /> : <SquareTerminal size={16} />
  }
  return (
    <>
      {heading && <h3 className="scard-head">{t('convo.bgListTitle')}</h3>}
      {live.map((x) => (
        <Row
          key={(x.kind === 'agent' ? 'a:' + (x.agent ?? '') + ':' : 'c:') + x.id}
          icon={renderIcon(x)}
          onClick={() => {
            close()
            onOpen(x)
          }}
          title={x.cmd && x.cmd !== x.name ? x.cmd : x.name || undefined}
          more
          sub={
            <span className="scard-bg-state is-live">
              <span className="scard-bg-dot" aria-hidden="true" />
              <span>{x.since ? t('convo.bgFor', { for: duration(Math.max(now - x.since, 0)) }) : t('convo.bgRunning')}</span>
            </span>
          }
        >
          {renderMain(x)}
        </Row>
      ))}
      {visibleEnded.map((x) => (
        <Row
          key={'e:' + x.id}
          className={'is-ended' + (x.status === 'failed' ? ' is-failed' : '')}
          icon={renderIcon(x)}
          onClick={() => {
            close()
            onOpen(x)
          }}
          title={x.cmd && x.cmd !== x.name ? x.cmd : x.name || undefined}
          more
          sub={endedTaskSub(x)}
        >
          {renderMain(x)}
        </Row>
      ))}
      {foldLabel && (
        <button
          type="button"
          className="scard-toggle scard-bg-fold"
          aria-expanded={canCollapseEnded}
          aria-label={foldLabel.ariaLabel}
          onClick={() => setEndedOpen((v) => !v)}
        >
          {canCollapseEnded ? <ChevronDown size={14} aria-hidden="true" /> : <ChevronRight size={14} aria-hidden="true" />}
          <span>
            {foldLabel.main}
            {foldLabel.failed && <span className="scard-bg-fold-failed">{foldLabel.failed}</span>}
          </span>
        </button>
      )}
      {overflowCount > 0 && <p className="scard-dim scard-more">{t('convo.bgCmdsMore', { n: overflowCount })}</p>}
    </>
  )
}

function Counts({ add, del }: { add: number; del: number }) {
  return (
    <span className="scard-counts">
      <span className="scard-add">+{add}</span> <span className="scard-del">−{del}</span>
    </span>
  )
}

export function CardBody({ data, acts, quota, close, docked = false, onGitInfo }: { data: CardData; acts: CardActs; quota?: ReactNode; close: () => void; docked?: boolean; onGitInfo?: (info: CardGitSummary) => void }) {
  const toast = useToast()
  const { git, pr, error, retry } = useGit(data.sid, data.pane, data.hostId, {
    pid: data.pid,
    start: data.start,
    agentSession: data.sessionId,
    gen: data.gen,
  })
  useEffect(() => {
    if (!git || !onGitInfo) return
    onGitInfo({
      repo: !!git.repo,
      status: !!git.status,
      changed: git.changed ?? 0,
      untracked: git.untracked ?? 0,
    })
  }, [git, onGitInfo])
  const [copiedWtPath, setCopiedWtPath] = useState(false)
  const [copiedId, setCopiedId] = useState<'session' | 'name' | ''>('')
  const [fileMenu, setFileMenu] = useState<{ file: CardFile; anchor: DOMRect; trigger: HTMLElement | null } | null>(null)
  const sessionIdentity = useMemo(
    () => resolveCardSessionIdentity({ sessionId: data.sessionId, agent: data.agent, sessionName: data.sessionName }),
    [data.sessionId, data.agent, data.sessionName],
  )
  const copyIdentity = (which: 'session' | 'name', val: string) => {
    void copyText(val).then((ok) => {
      if (ok) {
        setCopiedId(which)
        window.setTimeout(() => setCopiedId((cur) => (cur === which ? '' : cur)), 1500)
      } else {
        toast(val)
      }
    })
  }
  const [inspectOpen, setInspectOpen] = useState(false)
  const { inspect, loading: inspectLoading } = usePaneInspect(data.sid, data.pane, inspectOpen)
  const [envOpen, setEnvOpen] = useState(false)
  const [envQuery, setEnvQuery] = useState('')
  const [copiedEnv, setCopiedEnv] = useState('')
  const { env, loading: envLoading, error: envError, revealed, revealing, revealErr, reveal, hide, retry: retryEnv } = usePaneEnv(data.sid, data.pane, envOpen)
  const filteredEnv = useMemo(() => (env?.vars ? filterPaneEnvVars(env.vars, revealed, envQuery) : []), [env?.vars, revealed, envQuery])
  const copyEnvVar = (v: PaneEnvVar) => {
    const val = envCopyValue(v, revealed)
    if (val === undefined) return
    void copyText(val).then((ok) => {
      if (!ok) return
      setCopiedEnv(v.name)
      window.setTimeout(() => setCopiedEnv((cur) => (cur === v.name ? '' : cur)), 1500)
    })
  }
  const [cliMsg, setCliMsg] = useState('')
  const runCliAct = (action: 'zoom_pane_toggle' | 'focus_pane', doneKey: 'card.cliZoomDone' | 'card.cliFocusDone') => {
    if (!data.pane) return
    setCliMsg('')
    void api('POST', `/api/sessions/${data.sid}/herdr`, { action, target: data.pane })
      .then(() => setCliMsg(t(doneKey)))
      .catch(() => {})
  }
  const now = Date.now()
  const procCmds = (data.cmds?.list ?? []).filter((c) => !c.task || !data.running.some((r) => r.id === c.task || r.task === c.task))
  const procMore = data.cmds ? Math.max(data.cmds.n - data.cmds.list.length, 0) : 0
  const ago = (ms: number) => t('card.ago', { d: duration(Math.max(now - ms, 0)) })
  const act = (f: () => void) => () => {
    close()
    f()
  }
  const files = data.edits?.files ?? []
  // (What can be asked of the agent: a commit where something is not
  // committed; a pull request of a branch that is not the main one, where gh
  // says it has none.)
  const canCommit = !!git?.repo && git.status && (git.changed > 0 || git.untracked > 0)
  const canPR = !!git?.repo && !!pr?.gh && !pr.pr && !!git.branch && !!git.base && git.branch !== git.base.replace(/^origin\//, '')
  const done = data.tasks?.filter((x) => x.status === 'completed').length ?? 0
  const current = data.tasks?.find((x) => x.status === 'in_progress')
  return (
    <>
      <section className="scard-sec" aria-label={t('card.git')}>
        {!git && !error && <p className="scard-note">{t('card.loading')}</p>}
        {error && (
          <p className="scard-note">
            {error}{' '}
            <button type="button" className="link-btn" onClick={retry}>
              {t('common.retry')}
            </button>
          </p>
        )}
        {git && !git.repo && (
          <>
            {git.dir && (
              <Row icon={<FolderOpen size={16} />} onClick={acts.onFolder ? act(() => acts.onFolder!(git.dir!)) : undefined} title={git.dir}>
                {shortDir(git.dir)}
              </Row>
            )}
            <p className="scard-note">{t(git.reason === 'nogit' ? 'card.noGit' : git.reason === 'oldgit' ? 'card.oldGit' : git.reason === 'nodir' ? 'card.noDir' : 'card.noRepo')}</p>
          </>
        )}
        {git?.repo && (
          <>
            <Row icon={<FolderOpen size={16} />} onClick={acts.onFolder && git.root ? act(() => acts.onFolder!(git.root!)) : undefined} title={git.root}>
              {shortDir(git.root ?? '')}
            </Row>
            {(() => {
              const wtMeta = formatCardWorktreeMeta(git)
              if (!wtMeta.show) return null
              const wtPath = git.root || git.dir || ''
              const wtSub = [
                wtMeta.mainPath ? t('card.worktreeMain', { path: wtMeta.mainPath }) : '',
                wtMeta.count > 0 ? t('card.worktreeCount', { n: wtMeta.count }) : '',
              ]
                .filter(Boolean)
                .join(' · ')
              return (
                <div className="scard-row scard-wt-row" title={wtPath || undefined}>
                  <span className="scard-ic" aria-hidden="true">
                    <GitFork size={16} />
                  </span>
                  <span className="scard-text">
                    <span className="scard-main">
                      <span className="scard-strong">{t('card.worktreeTitle')}</span>
                    </span>
                    {wtSub && <span className="scard-sub">{wtSub}</span>}
                  </span>
                  {wtPath && (
                    <button
                      type="button"
                      className="btn scard-wt-copy"
                      onClick={() => {
                        void copyText(wtPath).then((ok) => {
                          if (ok) {
                            setCopiedWtPath(true)
                            window.setTimeout(() => setCopiedWtPath(false), 1500)
                          } else {
                            toast(wtPath)
                          }
                        })
                      }}
                    >
                      {copiedWtPath ? t('common.copied') : t('card.worktreeCopyPath')}
                    </button>
                  )}
                </div>
              )
            })()}
            <Row
              icon={<GitBranch size={16} />}
              onClick={acts.onGitChanges && git.status && (git.changed || git.untracked) ? act(() => acts.onGitChanges!('work', git.base)) : undefined}
              title={acts.onGitChanges && git.status && (git.changed || git.untracked) ? t('card.seeChanges') : undefined}
              more
              sub={
                !git.status
                  ? t('card.statusSlow')
                  : git.changed || git.untracked
                    ? [git.changed ? t('card.uncommitted', { n: git.changed }) : '', git.untracked ? t('card.untracked', { n: git.untracked }) : ''].filter(Boolean).join(t('convo.sep'))
                    : t('card.clean')
              }
            >
              <span className="scard-strong">{git.detached ? t('card.detached') : git.branch}</span>
              {!git.status ? null : git.upstream ? (
                git.ahead || git.behind ? (
                  <span className="scard-dim">
                    {' '}
                    {[git.ahead ? t('card.ahead', { n: git.ahead }) : '', git.behind ? t('card.behind', { n: git.behind }) : ''].filter(Boolean).join(' ')} {git.upstream}
                  </span>
                ) : (
                  <span className="scard-dim"> {t('card.synced', { u: git.upstream })}</span>
                )
              ) : (
                !git.detached && <span className="scard-dim"> {t('card.noUpstream')}</span>
              )}
            </Row>
            {git.last && (
              <Row icon={<GitCommitHorizontal size={16} />} sub={<span className="scard-mono">{git.last.hash} · {ago(git.last.time * 1000)}</span>} title={git.last.subject}>
                <span className="scard-one">{git.last.subject}</span>
              </Row>
            )}
            {pr?.pr && (
              <AppLink className="scard-row is-act" href={pr.pr.url} title={pr.pr.url}>
                <span className="scard-ic" aria-hidden="true">
                  <GitPullRequest size={16} />
                </span>
                <span className="scard-text">
                  <span className="scard-main">
                    <span className="scard-strong">#{pr.pr.number}</span> <span className="scard-one">{pr.pr.title}</span>
                  </span>
                  <span className="scard-sub">{t(pr.pr.draft ? 'card.prDraft' : pr.pr.state === 'MERGED' ? 'card.prMerged' : pr.pr.state === 'CLOSED' ? 'card.prClosed' : 'card.prOpen')}</span>
                </span>
              </AppLink>
            )}
          </>
        )}
      </section>

      {(git?.diff || files.length > 0) && (
        <section className="scard-sec">
          <h3 className="scard-head">{t('card.changes')}</h3>
          {git?.diff && git.base && (() => {
            const body = (
              <>
                <span>{t('card.vsBase', { base: git.base })}</span>
                <span className="scard-kv-end">
                  <span>
                    {t('card.filesN', { n: git.diff.files })} <Counts add={git.diff.add} del={git.diff.del} />
                    {git.base_ahead ? <span className="scard-dim"> · {t('card.commitsN', { n: git.base_ahead })}</span> : null}
                  </span>
                  {acts.onGitChanges && <ChevronRight size={16} className="scard-chev" aria-hidden="true" />}
                </span>
                {!docked && <span className="scard-hint">{t('card.vsBaseHint')}</span>}
              </>
            )
            // (Its counts open the Changes view, against the base.)
            return acts.onGitChanges ? (
              <button
                type="button"
                className="scard-kv is-act"
                onClick={act(() => acts.onGitChanges!('base', git.base))}
                title={docked ? `${t('card.seeChanges')} — ${t('card.vsBaseHint')}` : t('card.seeChanges')}
              >
                {body}
              </button>
            ) : (
              <div className="scard-kv" title={docked ? t('card.vsBaseHint') : undefined}>{body}</div>
            )
          })()}
          {data.edits && files.length > 0 && (
            <>
              <div className="scard-kv" title={docked ? t('card.byLogHint') : undefined}>
                <span>{t('card.byLog')}</span>
                <span>
                  {t('card.filesN', { n: files.length })} <Counts add={data.edits.add} del={data.edits.del} />
                </span>
                {!docked && <span className="scard-hint">{t('card.byLogHint')}</span>}
              </div>
              <ul className="scard-files">
                {files.slice(0, FILES_SHOWN).map((f) => (
                  <li key={f.path}>
                    <button
                      type="button"
                      className="scard-file"
                      onClick={act(() => acts.onChanges(f.key, f.path))}
                      onContextMenu={(e) => {
                        if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
                        e.preventDefault()
                        e.stopPropagation()
                        setFileMenu({
                          file: f,
                          anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
                          trigger: e.currentTarget,
                        })
                      }}
                      title={f.path}
                    >
                      <span className="scard-file-name">{baseName(f.path)}</span>
                      <Counts add={f.add} del={f.del} />
                    </button>
                  </li>
                ))}
                {files.length > FILES_SHOWN && <li className="scard-dim">{t('card.moreFiles', { n: files.length - FILES_SHOWN })}</li>}
              </ul>
            </>
          )}
        </section>
      )}

      {data.bgTasks ? (
        (data.bgTasks.live.length > 0 || data.bgTasks.ended.length > 0 || (data.bgTasks.overflowCount ?? 0) > 0) && (
          <section className="scard-sec" data-sec="running">
            <BgTasksList
              key={data.sid + ':' + data.pane}
              live={data.bgTasks.live}
              ended={data.bgTasks.ended}
              overflowCount={data.bgTasks.overflowCount}
              openTaskIds={data.bgTasks.openTaskIds}
              parentAgent={data.agent}
              onOpen={(task) => (acts.onBgTask ? acts.onBgTask(task) : acts.onRunning(task.id))}
              close={close}
              heading
            />
          </section>
        )
      ) : (
        (data.running.length > 0 || procCmds.length > 0) && (
          <section className="scard-sec" data-sec="running">
            <h3 className="scard-head">{t('card.running')}</h3>
            {data.running.map((r) => {
              const prog = r.kind === 'agent' ? (r.agent || data.agent) : undefined
              const icon =
                r.kind === 'agent'
                  ? prog && agentMark(prog)
                    ? <AgentIcon program={prog} size={16} bare />
                    : <Bot size={16} />
                  : <Terminal size={16} />
              return (
                <Row key={r.id} icon={icon} onClick={act(() => acts.onRunning(r.id))} sub={r.ts ? t('convo.bgFor', { for: duration(Math.max(now - Date.parse(r.ts), 0)) }) : undefined}>
                  <span className="scard-one">{r.what || t(r.kind === 'agent' ? 'convo.bgAgent' : 'convo.bgCmd')}</span>
                </Row>
              )
            })}
            {procCmds.map((c, i) => (
              <Row
                key={c.task || i}
                icon={<Terminal size={16} />}
                onClick={c.task ? act(() => acts.onRunning(c.task!)) : undefined}
                title={c.title || c.desc}
                sub={c.since ? t('convo.bgFor', { for: duration(Math.max(now - c.since, 0)) }) : undefined}
              >
                {c.desc ? (
                  <span className="scard-one">{c.desc}</span>
                ) : (
                  <code className="scard-one scard-cmd">{c.title || t('convo.bgCmd')}</code>
                )}
              </Row>
            ))}
            {procMore > 0 && <p className="scard-dim scard-more">{t('convo.bgCmdsMore', { n: procMore })}</p>}
          </section>
        )
      )}

      {data.tasks && data.tasks.length > 0 && (
        <section className="scard-sec">
          <h3 className="scard-head">
            {t('card.tasks')} <span className="scard-dim">{done} / {data.tasks.length}</span>
          </h3>
          {current && (
            <Row icon={<ListTodo size={16} />}>
              <span className="scard-one">{current.subject}</span>
            </Row>
          )}
        </section>
      )}

      {(sessionIdentity.sessionId || sessionIdentity.sessionName) && (
        <section className="scard-sec" data-sec="session">
          <h3 className="scard-head">{t('card.session')}</h3>
          {sessionIdentity.sessionId && (
            <div className="scard-id-row">
              <span className="scard-id-label">{t('card.sessionId')}</span>
              <code className="scard-id-val scard-mono" title={sessionIdentity.sessionId}>
                {sessionIdentity.sessionId}
              </code>
              <button
                type="button"
                className="btn scard-wt-copy scard-id-copy"
                aria-label={t('card.copySessionId')}
                title={t('card.copySessionId')}
                onClick={() => copyIdentity('session', sessionIdentity.sessionId!)}
              >
                {copiedId === 'session' ? <Check size={12} aria-hidden="true" /> : <Copy size={12} aria-hidden="true" />}
                <span>{t(copiedId === 'session' ? 'common.copied' : 'common.copy')}</span>
              </button>
            </div>
          )}
          {sessionIdentity.sessionName && (
            <div className="scard-id-row" title={t('card.sessionNameHint')}>
              <span className="scard-id-label">{t('card.sessionName')}</span>
              <span className="scard-id-val" title={sessionIdentity.sessionName}>
                {sessionIdentity.sessionName}
              </span>
              <button
                type="button"
                className="btn scard-wt-copy scard-id-copy"
                aria-label={t('card.copySessionName')}
                title={t('card.copySessionName')}
                onClick={() => copyIdentity('name', sessionIdentity.sessionName!)}
              >
                {copiedId === 'name' ? <Check size={12} aria-hidden="true" /> : <Copy size={12} aria-hidden="true" />}
                <span>{t(copiedId === 'name' ? 'common.copied' : 'common.copy')}</span>
              </button>
            </div>
          )}
        </section>
      )}

      {(data.ctx || data.model) && (
        <section className="scard-sec">
          <h3 className="scard-head">{t('card.context')}</h3>
          <Row icon={<Gauge size={16} />} sub={[data.model, data.effort && t('card.effort', { e: data.effort }), data.mode].filter(Boolean).join(t('convo.sep'))}>
            {data.ctx ? (
              data.ctx.window ? (
                <>
                  <span className="scard-strong">{Math.round((data.ctx.used / data.ctx.window) * 100)}%</span> <span className="scard-dim">{tokens(data.ctx.used)} / {tokens(data.ctx.window)}</span>
                </>
              ) : (
                <span className="scard-strong">{t('convo.live.tokens', { n: tokens(data.ctx.used) })}</span>
              )
            ) : (
              <span className="scard-dim">{t('card.ctxUnknown')}</span>
            )}
          </Row>
        </section>
      )}

      {quota && <div className="scard-sec scard-quota">{quota}</div>}

      <section className="scard-sec">
        <button type="button" className="scard-toggle" aria-expanded={inspectOpen} onClick={() => setInspectOpen((v) => !v)}>
          <Activity size={14} aria-hidden="true" />
          <span>{t('card.inspect')}</span>
          {inspectOpen ? <ChevronDown size={14} className="scard-chev" aria-hidden="true" /> : <ChevronRight size={14} className="scard-chev" aria-hidden="true" />}
        </button>
        {inspectOpen && (
          <div className="scard-inspect">
            {inspectLoading && !inspect && <p className="scard-note">{t('card.inspectLoading')}</p>}
            {(() => {
              const wtTag = inspect?.worktree ? formatInspectWorktreeTag(inspect.worktree) : null
              if (!wtTag) return null
              const label =
                wtTag.kind === 'named'
                  ? t('card.inspectWorktreeNamed', { repo: wtTag.repo, branch: wtTag.branch })
                  : t('card.inspectWorktree', { n: wtTag.total })
              return (
                <div className="scard-inspect-meta">
                  <span className="scard-chip" title={label}>
                    {label}
                  </span>
                </div>
              )
            })()}
            {inspect?.explain && (
              <div className="scard-inspect-meta">
                <span className="scard-chip">
                  {t(inspect.explain.authority === 'hook' ? 'card.inspectAuthHook' : 'card.inspectAuthScreen')}
                </span>
                {(inspect.explain.matched_rules ?? []).slice(0, 3).map((r) => (
                  <span key={r.id} className="scard-chip is-mono" title={[r.id, r.state, r.region].filter(Boolean).join(' · ')}>
                    {r.id}
                  </span>
                ))}
              </div>
            )}
            {inspect && (inspect.processes?.length ?? 0) > 0 ? (
              <ul className="scard-procs">
                {inspect.processes!.slice(0, 6).map((p) => (
                  <li key={p.pid} className="scard-proc" title={p.cmdline || p.name}>
                    <Cpu size={13} className="scard-ic" aria-hidden="true" />
                    <span className="scard-proc-pid">{p.pid}</span>
                    <code className="scard-proc-cmd">{p.cmdline || p.name}</code>
                  </li>
                ))}
              </ul>
            ) : (
              inspect && !inspectLoading && <p className="scard-note">{t('card.inspectEmpty')}</p>
            )}
            {inspect?.mode === 'herdr' && data.pane && (
              <div className="scard-inspect-acts">
                <button type="button" className="btn btn-sm" onClick={() => runCliAct('zoom_pane_toggle', 'card.cliZoomDone')}>
                  <Maximize2 size={13} /> {t('card.cliZoom')}
                </button>
                <button type="button" className="btn btn-sm" onClick={() => runCliAct('focus_pane', 'card.cliFocusDone')}>
                  <SquareTerminal size={13} /> {t('card.cliFocus')}
                </button>
                {cliMsg && <span className="scard-hint">{cliMsg}</span>}
              </div>
            )}
          </div>
        )}
      </section>

      <section className="scard-sec">
        <button type="button" className="scard-toggle" aria-expanded={envOpen} onClick={() => setEnvOpen((v) => !v)}>
          <KeyRound size={14} aria-hidden="true" />
          <span>{t('card.env')}</span>
          {envOpen ? <ChevronDown size={14} className="scard-chev" aria-hidden="true" /> : <ChevronRight size={14} className="scard-chev" aria-hidden="true" />}
        </button>
        {envOpen && (
          <div className="scard-env">
            {envLoading && !env && <p className="scard-note">{t('card.envLoading')}</p>}
            {envError && (
              <p className="scard-note">
                {envError}{' '}
                <button type="button" className="link-btn" onClick={retryEnv}>
                  {t('common.retry')}
                </button>
              </p>
            )}
            {env?.reason && !envError && <p className="scard-note">{t(envReasonKey(env.reason))}</p>}
            {env && !env.reason && !envError && (
              <>
                <div className="scard-env-meta">
                  {(env.process || env.pid) && (
                    <span className="scard-chip is-mono">
                      {[env.process, env.pid ? `PID ${env.pid}` : ''].filter(Boolean).join(' · ')}
                    </span>
                  )}
                  <span className="scard-dim">
                    {envQuery.trim()
                      ? t('card.envCountMatch', { shown: filteredEnv.length, total: env.vars.length })
                      : t('card.envCount', { n: env.vars.length })}
                  </span>
                </div>
                {env.truncated && <p className="scard-hint">{t('card.envTruncated')}</p>}
                {revealErr && <p className="scard-env-err" role="alert">{revealErr}</p>}
                {env.vars.length > 0 && (
                  <label className="scard-env-search">
                    <Search size={13} aria-hidden="true" />
                    <input
                      type="text"
                      value={envQuery}
                      onChange={(e) => setEnvQuery(e.target.value)}
                      placeholder={t('card.envSearch')}
                      aria-label={t('card.envSearch')}
                    />
                    {envQuery && (
                      <button type="button" className="icon-btn scard-env-clear" onClick={() => setEnvQuery('')} aria-label={t('convo.searchClear')}>
                        <X size={12} aria-hidden="true" />
                      </button>
                    )}
                  </label>
                )}
                {filteredEnv.length === 0 ? (
                  <p className="scard-note">{t(env.vars.length === 0 ? 'card.envEmpty' : 'card.envNoMatch')}</p>
                ) : (
                  <ul className="scard-env-list">
                    {filteredEnv.map((v) => {
                      const disp = envDisplayValue(v, revealed)
                      const busy = Object.hasOwn(revealing, v.name) && !!revealing[v.name]
                      const canCopy = !disp.masked
                      return (
                        <li key={v.name} className="scard-env-item">
                          <div className="scard-env-row">
                            <code className="scard-env-name">{v.name}</code>
                            <div className="scard-env-acts">
                              {v.sensitive && (
                                <button
                                  type="button"
                                  className="scard-env-btn"
                                  disabled={busy}
                                  onClick={() => (disp.revealed ? hide(v.name) : void reveal(v.name))}
                                >
                                  {disp.revealed ? <EyeOff size={12} aria-hidden="true" /> : <Eye size={12} aria-hidden="true" />}
                                  <span>{t(busy ? 'card.envRevealing' : disp.revealed ? 'card.envHide' : 'card.envReveal')}</span>
                                </button>
                              )}
                              <button
                                type="button"
                                className="scard-env-btn"
                                disabled={!canCopy}
                                title={canCopy ? t('card.envCopy') : t('card.envCopyNeedReveal')}
                                aria-label={canCopy ? t('card.envCopy') : t('card.envCopyNeedReveal')}
                                onClick={() => copyEnvVar(v)}
                              >
                                {copiedEnv === v.name ? <Check size={12} aria-hidden="true" /> : <Copy size={12} aria-hidden="true" />}
                              </button>
                            </div>
                          </div>
                          <code className={'scard-env-val' + (disp.masked ? ' is-masked' : '')}>
                            {disp.text !== '' ? disp.text : t('card.envEmptyVal')}
                          </code>
                        </li>
                      )
                    })}
                  </ul>
                )}
              </>
            )}
          </div>
        )}
      </section>

      {acts.onDraft && git?.repo && (canCommit || canPR) && (
        <section className="scard-sec scard-asks">
          {canCommit && (
            <button type="button" className="btn" onClick={act(() => acts.onDraft!(t('card.commitText')))} title={t('card.draftHint')}>
              <MessageSquareText size={15} /> {t('card.askCommit')}
            </button>
          )}
          {canPR && (
            <button type="button" className="btn" onClick={act(() => acts.onDraft!(t('card.prText')))} title={t('card.draftHint')}>
              <GitPullRequest size={15} /> {t('card.askPR')}
            </button>
          )}
          <p className="scard-hint">{t('card.draftHint')}</p>
        </section>
      )}
      {fileMenu && (
        <MenuLayer
          label={fileMenu.file.path}
          heading={fileMenu.file.path}
          anchor={fileMenu.anchor}
          at="point"
          sheet={false}
          trigger={() => fileMenu.trigger}
          items={([
            {
              label: t('card.seeChanges'),
              icon: <GitCompareArrows size={16} />,
              onSelect: act(() => acts.onChanges(fileMenu.file.key, fileMenu.file.path)),
            },
            {
              label: t('convo.path.copy'),
              icon: <Copy size={16} />,
              separator: true,
              onSelect: () => {
                void copyText(fileMenu.file.path).then((ok) => {
                  if (ok) toast(t('common.copied'))
                })
              },
            },
          ]) as MenuItem[]}
          onClose={() => setFileMenu(null)}
        />
      )}
    </>
  )
}

// The card itself: anchored under its button on a wide screen (anchor: the
// button), a sheet from the bottom otherwise.
export function SessionCard({ data, acts, quota, anchor, sheet, onClose }: { data: CardData; acts: CardActs; quota?: ReactNode; anchor: HTMLElement | null; sheet: boolean; onClose: () => void }) {
  const box = useRef<HTMLDivElement>(null)
  const sideRef = useRef<PopoverSide | null>(null)
  const [at, setAt] = useState<{ top: number; left: number; maxHeight: number } | null>(null)
  useLayoutEffect(() => {
    sideRef.current = null
    if (sheet || !anchor) return
    const place = () => {
      const r = anchor.getBoundingClientRect()
      const vv = window.visualViewport
      const vl = vv && Number.isFinite(vv.offsetLeft) ? vv.offsetLeft : 0
      const vt = vv && Number.isFinite(vv.offsetTop) ? vv.offsetTop : 0
      const vw = vv && Number.isFinite(vv.width) && vv.width > 0 ? vv.width : window.innerWidth
      const vh = vv && Number.isFinite(vv.height) && vv.height > 0 ? vv.height : window.innerHeight
      const w = box.current?.offsetWidth || Math.min(340, Math.max(0, vw - 16))
      const placed = placePopoverLeft(r, w, vl, vl + vw, { margin: 8, lockedSide: sideRef.current })
      if (w > 0) sideRef.current = placed.side
      setAt({ top: r.bottom + 8, left: placed.left, maxHeight: Math.max(160, vt + vh - r.bottom - 24) })
    }
    place()
    const vv = window.visualViewport
    window.addEventListener('resize', place)
    vv?.addEventListener('resize', place)
    vv?.addEventListener('scroll', place)
    return () => {
      window.removeEventListener('resize', place)
      vv?.removeEventListener('resize', place)
      vv?.removeEventListener('scroll', place)
    }
  }, [anchor, sheet])
  // Shut by Escape or a press outside (not on its own button: that toggles it); the focus back to the button.
  // (Its close kept in a ref: a new one each time its page draws must not set this up again, and take the focus back.)
  const closeRef = useRef(onClose)
  closeRef.current = onClose
  useEffect(() => {
    if (sheet) return
    const away = (e: PointerEvent) => {
      const n = e.target as Node
      // (Nor on another that toggles it — the bar's background commands: 11-15.)
      if (!box.current?.contains(n) && !anchor?.contains(n) && !(n instanceof Element && n.closest('[data-card-toggle]'))) closeRef.current()
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return
      e.preventDefault()
      e.stopPropagation()
      closeRef.current()
      anchor?.focus()
    }
    document.addEventListener('pointerdown', away, true)
    document.addEventListener('keydown', onKey, true)
    return () => {
      document.removeEventListener('pointerdown', away, true)
      document.removeEventListener('keydown', onKey, true)
    }
  }, [sheet, anchor])
  // (The focus into it once, when it is there: placed after the first draw.)
  const focused = useRef(false)
  useEffect(() => {
    if (sheet || !at || focused.current) return
    focused.current = true
    box.current?.focus({ preventScroll: true })
  }, [sheet, at])
  if (sheet)
    return (
      <Dialog title={t('card.title')} onClose={onClose} hideTitle className="dlg scard-dialog">
        <DialogHead title={t('card.title')} onClose={onClose} />
        <div className="dlg-body scard">
          <CardBody data={data} acts={acts} quota={quota} close={onClose} />
        </div>
      </Dialog>
    )
  if (!at) return null
  return createPortal(
    <div ref={box} className="scard scard-pop" role="dialog" aria-label={t('card.title')} tabIndex={-1} style={{ top: at.top, left: at.left, maxHeight: at.maxHeight }}>
      <CardBody data={data} acts={acts} quota={quota} close={onClose} />
    </div>,
    document.body,
  )
}
