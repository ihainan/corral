import type { AgentStatus } from './agents'
import type { I18nKey } from '../i18n'
import type { BgAgentLike, ConvoListRow, RowCmds, RowTask } from './agentOrder'

// Shared reconciliation rules between herdr's periodic summary and the live
// conversation stream so the sidebar and conversation view agree on status,
// timestamps, and background tasks.

export interface ReconcileStatusInput {
  herdrStatus: AgentStatus // row.status (after withBg: done/idle keep their status with bg='running'; stale maps to done/idle by ack)
  herdrRawStatus: AgentStatus // row.a.status (raw herdr status before withBg)
  herdrSince?: number
  herdrLost?: boolean
  herdrReconnecting?: boolean
  bg?: 'running' | 'stale'
  bgChecking?: boolean // row.a.bg === 'checking'
  bgSince?: number
  convoLive?: boolean // !convo.failing && bound to this pane
  convoAgent?: string // 'claude' | 'codex' | 'opencode' | 'agy' | 'devin'
  convoStatus?: 'busy' | 'idle' | 'waiting'
  convoWaitingFor?: string
  convoWorkingSince?: number // latest non-mid user turn ts or convo.changedAt
  convoExited?: boolean // trailing entry in live conversation is an explicit exit (/exit, /quit, Goodbye!, crash)
  convoExitedAt?: number
  convoExitAbnormal?: boolean // trailing conversation log entry indicates abnormal exit
  herdrExited?: boolean // backend (herdr / tmux remain-on-exit) reported pane/agent exited
  herdrExitAbnormal?: boolean // backend classified exit as abnormal (non-zero code / signal / crash)
  abnormalExitSeen?: boolean // user opened or marked seen an abnormal exit detected via log
  tmux?: boolean // the row is a plain tmux pane's (the scan's), not herdr's
}

export interface ReconcileStatusResult {
  sideStatus: AgentStatus
  viewStatus: AgentStatus
  bg?: 'running' | 'stale'
  since?: number
  dialog: boolean
  exited?: boolean
  exitAbnormal?: boolean
}

export interface RunningTaskLike {
  id: string
  what: string
  kind: string // 'cmd' | 'agent'
  ts?: string
  note?: string
  cmd?: string
  cmd_cut?: boolean
  fromHost?: boolean
  cwd?: string
  out?: string
  output?: string
  output_cut?: boolean
  agent?: string
  agent_hint?: string
  task?: string
}

export interface EndedCmdLike {
  id: string
  what: string
  ts?: string
  ended_at?: string
  status?: 'done' | 'failed' | 'stopped'
  code?: number
  cmd?: string
  cmd_cut?: boolean
  cwd?: string
  out?: string
}

export interface LogToolPartLike {
  kind: string
  tool?: {
    id?: string
    name: string
    detail?: string
    done?: boolean
    error?: boolean
    result?: string
    result_tail?: string
    truncated?: boolean
  }
  event?: {
    kind: string
    task?: string
    task_id?: string
    status?: string
    code?: number
    text?: string
  }
}

export interface LogEntryLike {
  gone?: boolean
  ts?: string
  parts: readonly LogToolPartLike[]
}

export interface RedirectFile {
  name: string
  path: string
  display: string
}

export interface BgCmdExitInfo {
  status: 'done' | 'failed' | 'stopped'
  code?: number
  endedAt?: string
  durationMs?: number
}

export interface EntryLike {
  role: string
  mid?: boolean
  gone?: boolean
  ts?: string
}

const answerableWaitingFor = (w?: string) =>
  w === 'permission prompt' || w === 'input needed' || w === 'sandbox request' || w === 'worker request'

// reconcileAgentStatus merges herdr's summary status with the live conversation's
// process/log status into a single source of truth for both the conversation
// header and the sidebar row:
// - When herdr is lost, keep 'unknown' (grouping falls back to lastStatus).
// - Answerable waiting prompts on screen ('permission prompt', 'input needed', ...)
//   always surface as 'blocked' even if herdr reports 'idle' or 'bg'.
// - If herdr says 'idle' or 'done' (or background-only) while the live
//   conversation process/log reports 'busy', upgrade BOTH views to 'working'
//   using the conversation's turn-start timestamp rather than herdr's stale idle time.
// - Never downgrade herdr's 'working' or 'blocked' to 'idle' based on the log
//   (a turn just started or compacting may not have flushed to the log yet).
export function reconcileAgentStatus(input: ReconcileStatusInput): ReconcileStatusResult {
  if (input.herdrLost || input.herdrReconnecting) {
    return { sideStatus: 'unknown', viewStatus: 'unknown', bg: undefined, since: input.herdrSince, dialog: false }
  }
  const ended = (input.bg === 'running' || input.bgChecking) && (input.herdrRawStatus === 'done' || input.herdrRawStatus === 'idle')
  const herdrView: AgentStatus = ended && input.bg !== 'stale' ? input.herdrRawStatus : input.herdrStatus
  const herdrSide: AgentStatus = ended && input.bg !== 'stale' ? input.herdrRawStatus : input.herdrStatus
  const defaultSince = input.bg ? (input.bgSince ?? input.herdrSince) : input.herdrSince

  if (input.herdrExited) {
    // N2: When the backend explicitly classifies the exited instance, treat its
    // normal/unknown vs abnormal verdict as authoritative; never OR-merge stale
    // conversation-log abnormal state onto a backend-confirmed non-abnormal exit.
    const abnormal = !!input.herdrExitAbnormal
    if (abnormal) {
      // Abnormal exit stays in "Needs you" ('done') with Error tag until viewed/marked read ('idle').
      const seen = input.herdrRawStatus === 'idle' || input.herdrStatus === 'idle' || !!input.abnormalExitSeen
      const st: AgentStatus = seen ? 'idle' : 'done'
      return {
        sideStatus: st,
        viewStatus: st,
        bg: undefined,
        since: input.herdrSince ?? input.convoExitedAt,
        dialog: false,
        exited: true,
        exitAbnormal: true,
      }
    }
    // Normal exits leave "Needs you" ('idle'); if explicitly marked unread on the
    // backend, herdrRawStatus is 'done' until viewed again.
    const st: AgentStatus = input.herdrRawStatus === 'done' && !input.abnormalExitSeen ? 'done' : 'idle'
    return {
      sideStatus: st,
      viewStatus: st,
      bg: undefined,
      since: input.herdrSince ?? input.convoExitedAt,
      dialog: false,
      exited: true,
      exitAbnormal: false,
    }
  }

  if (!input.convoLive) {
    return { sideStatus: herdrSide, viewStatus: herdrView, bg: input.bg, since: defaultSince, dialog: false }
  }

  if (input.convoExited) {
    if (input.convoExitAbnormal) {
      const seen = !!input.abnormalExitSeen
      const st: AgentStatus = seen ? 'idle' : 'done'
      return {
        sideStatus: st,
        viewStatus: st,
        bg: undefined,
        since: input.convoExitedAt ?? input.herdrSince,
        dialog: false,
        exited: true,
        exitAbnormal: true,
      }
    }
    return {
      sideStatus: 'idle',
      viewStatus: 'idle',
      bg: undefined,
      since: input.convoExitedAt ?? input.herdrSince,
      dialog: false,
      exited: true,
      exitAbnormal: false,
    }
  }

  const ownCC = (input.convoAgent ?? 'claude') === 'claude'
  const ownAgy = input.convoAgent === 'agy'
  const ownDevin = input.convoAgent === 'devin'
  const ownOC = input.convoAgent === 'opencode'
  const asks = (ownCC || ownAgy || ownDevin || ownOC) && input.convoStatus === 'waiting' && answerableWaitingFor(input.convoWaitingFor)

  if (asks && herdrSide !== 'unknown') {
    const since = input.herdrRawStatus === 'blocked' ? input.herdrSince : (input.convoWorkingSince ?? input.herdrSince)
    return { sideStatus: 'blocked', viewStatus: 'blocked', bg: input.bg, since, dialog: false }
  }

  // (On tmux the scan knows OpenCode's, Agy's and Devin's waiting only from the
  // conversation, and takes it up a scan later: the conversation saying it no
  // longer waits wins over the row's blocked — not an answered question's
  // "answer it first" left on the composer a second or more.)
  if (input.tmux && (ownOC || ownAgy || ownDevin) && herdrSide === 'blocked' && (input.convoStatus === 'idle' || input.convoStatus === 'busy')) {
    const now: AgentStatus = input.convoStatus === 'busy' ? 'working' : 'idle'
    return { sideStatus: now, viewStatus: now, bg: input.bg, since: now === 'working' ? (input.convoWorkingSince ?? input.herdrSince) : input.herdrSince, dialog: false }
  }

  if (input.convoStatus === 'busy' && herdrSide !== 'blocked' && herdrSide !== 'unknown') {
    const herdrWorking = input.herdrRawStatus === 'working'
    const since = herdrWorking
      ? (input.herdrSince ?? input.convoWorkingSince)
      : input.convoWorkingSince && (!input.herdrSince || input.convoWorkingSince > input.herdrSince)
        ? input.convoWorkingSince
        : (input.convoWorkingSince ?? input.herdrSince)
    return { sideStatus: 'working', viewStatus: 'working', bg: undefined, since, dialog: false }
  }

  const dialog = ownCC && herdrView !== 'blocked' && input.convoStatus === 'waiting' && !answerableWaitingFor(input.convoWaitingFor)
  return { sideStatus: herdrSide, viewStatus: herdrView, bg: input.bg, since: defaultSince, dialog }
}

const normCmd = (s?: string) => (s ?? '').replace(/\s+/g, ' ').trim()

const isSyntheticHostCmd = (id: string) => /^(?:monitor|codex|agy|env)-\d+$/.test(id)

export interface PromotedTaskLike {
  kind: string
  id?: string
  agent?: string
  task?: string
  live?: boolean
}

// Single source of truth for original background command task IDs promoted to
// live CLI subagents (Codex, Claude Code, Devin, OpenCode, Antigravity, etc.).
export function promotedTaskIdsOf(items: readonly PromotedTaskLike[] | undefined): Set<string> {
  const out = new Set<string>()
  for (const x of items ?? []) {
    if (x.live !== false && x.kind === 'agent' && !!x.agent && !!x.task) {
      out.add(x.task)
    }
  }
  return out
}

// herdr_bgcmd.go cmdTitle truncates host-scanned commands at 80 runes.
const HOST_CMD_TITLE_MAX = 80
export const isHostTitleCut = (title?: string): boolean => !!title && Array.from(title).length >= HOST_CMD_TITLE_MAX

// Maximum start-time difference (ms) for two background command records with
// different IDs and verbatim-identical untruncated commands to be treated as
// the same execution.
export const BG_CMD_SAME_START_MS = 5000

export interface BgCmdIdentity {
  id?: string
  cmd?: string
  cmdCut?: boolean
  sinceMs?: number
}

export function parseBgStartMs(ts?: string | number): number | undefined {
  if (typeof ts === 'number') return Number.isFinite(ts) && ts > 0 ? ts : undefined
  if (!ts) return undefined
  const ms = Date.parse(ts)
  return Number.isFinite(ms) && ms > 0 ? ms : undefined
}

function isTaskCmdCut(x: { id: string; cmd?: string; cmd_cut?: boolean; fromHost?: boolean }): boolean {
  return !!x.cmd_cut || ((!!x.fromHost || isSyntheticHostCmd(x.id)) && isHostTitleCut(x.cmd))
}

function taskCmdIdentity(x: RowTask): BgCmdIdentity {
  return { id: x.id, cmd: x.cmd, cmdCut: isTaskCmdCut(x), sinceMs: parseBgStartMs(x.since) }
}

function runningCmdIdentity(r: RunningTaskLike): BgCmdIdentity {
  return { id: r.id, cmd: r.cmd, cmdCut: isTaskCmdCut(r), sinceMs: parseBgStartMs(r.ts) }
}

function hostCmdIdentity(c: RowCmds['list'][number]): BgCmdIdentity {
  return { id: c.task, cmd: c.title, cmdCut: isHostTitleCut(c.title), sinceMs: parseBgStartMs(c.since) }
}

function endedCmdIdentity(ec: EndedCmdLike): BgCmdIdentity & { endedAtMs?: number } {
  return {
    id: ec.id,
    cmd: ec.cmd,
    cmdCut: !!ec.cmd_cut,
    sinceMs: parseBgStartMs(ec.ts),
    endedAtMs: parseBgStartMs(ec.ended_at),
  }
}

// Single identity entry point for background commands. Two records refer to
// the same command execution if and only if:
// - their non-empty task IDs are strictly identical; OR
// - both have non-empty, untruncated, verbatim-identical full command strings
//   (no whitespace normalization, no prefix matching) AND both have start times
//   within BG_CMD_SAME_START_MS (5s). Missing start time on either side => false.
export function sameBgCmd(a: BgCmdIdentity, b: BgCmdIdentity): boolean {
  if (a.id && b.id && a.id === b.id) return true
  if (a.cmdCut || b.cmdCut) return false
  if (!a.cmd || !b.cmd || a.cmd !== b.cmd) return false
  if (a.sinceMs === undefined || b.sinceMs === undefined) return false
  return Math.abs(a.sinceMs - b.sinceMs) <= BG_CMD_SAME_START_MS
}

// Reports whether a host-scanned live command record is superseded by a
// confirmed ended command from the conversation log. A host command whose start
// time is strictly later than the ended record's end time is guaranteed to be a
// new execution and is never superseded.
export function isHostCmdSupersededByEnded(
  host: BgCmdIdentity,
  ended: BgCmdIdentity & { endedAtMs?: number },
): boolean {
  if (host.sinceMs !== undefined && ended.endedAtMs !== undefined && host.sinceMs > ended.endedAtMs) {
    return false
  }
  return sameBgCmd(host, ended)
}

const TERMINAL_AGENT_TASK_STATUSES = new Set(['completed', 'done', 'failed', 'stopped'])

// endedNativeSubagentsOf scans non-gone conversation log entries for terminal
// native subagent completion events (kind === 'event', event.kind === 'task',
// event.task === 'agent', non-empty task_id) and records the latest timestamp
// (ms, or 0 when missing/unparseable) per lowercased task_id.
export function endedNativeSubagentsOf(entries?: readonly LogEntryLike[]): Map<string, number> {
  const ended = new Map<string, number>()
  for (const e of entries ?? []) {
    if (e.gone) continue
    const parsed = e.ts ? Date.parse(e.ts) : NaN
    const tsMs = Number.isFinite(parsed) && parsed > 0 ? parsed : 0
    for (const p of e.parts ?? []) {
      if (
        p.kind === 'event' &&
        p.event?.kind === 'task' &&
        p.event.task === 'agent' &&
        p.event.task_id &&
        p.event.status &&
        TERMINAL_AGENT_TASK_STATUSES.has(p.event.status)
      ) {
        const id = p.event.task_id.trim().toLowerCase()
        if (!id) continue
        const prev = ended.get(id)
        if (prev === undefined || tsMs > prev) {
          ended.set(id, tsMs)
        }
      }
    }
  }
  return ended
}

function buildEndedNativeMap(
  entries?: readonly LogEntryLike[],
  endedNativeAgents?: Readonly<Record<string, number>>,
): Map<string, number> {
  const ended = endedNativeSubagentsOf(entries)
  if (endedNativeAgents) {
    for (const [rawId, ts] of Object.entries(endedNativeAgents)) {
      const id = rawId.trim().toLowerCase()
      if (!id) continue
      const tsMs = typeof ts === 'number' && Number.isFinite(ts) && ts > 0 ? ts : 0
      const prev = ended.get(id)
      if (prev === undefined || tsMs > prev) {
        ended.set(id, tsMs)
      }
    }
  }
  return ended
}

function isNativeSubagentSuperseded(
  x: { id?: string; since?: number },
  endedMap: ReadonlyMap<string, number>,
): boolean {
  if (endedMap.size === 0 || !x.id) return false
  const endedAt = endedMap.get(x.id.trim().toLowerCase())
  if (endedAt === undefined) return false
  return endedAt === 0 || x.since === undefined || endedAt >= x.since
}

// Reconciles herdr's periodic bg / bgChecking / bgN summary against terminal
// native subagent completion events already observed in the conversation log.
// When the sole scrolled-out native subagent finishes in transcript entries
// before herdr's next host scan, clears stale bg='running' / bgN=1 immediately.
export function reconcileHerdrBgWithEndedNative(opts: {
  bg?: 'running' | 'stale'
  bgChecking?: boolean
  bgN?: number
  herdrTasks?: readonly RowTask[]
  convoRunning?: readonly RunningTaskLike[]
  entries?: readonly LogEntryLike[]
  endedNativeAgents?: Readonly<Record<string, number>>
}): { bg?: 'running' | 'stale'; bgChecking?: boolean; bgN?: number } {
  const endedNative = buildEndedNativeMap(opts.entries, opts.endedNativeAgents)
  if (endedNative.size === 0 || (!opts.bg && !opts.bgChecking && !opts.bgN)) {
    return { bg: opts.bg, bgChecking: opts.bgChecking, bgN: opts.bgN }
  }
  const convoLiveAgentIds = new Set<string>()
  let convoLiveNative = 0
  const seenConvoNative = new Set<string>()
  for (const r of opts.convoRunning ?? []) {
    if (r.kind !== 'agent') continue
    const idLow = r.id?.trim().toLowerCase() || ''
    if (idLow) convoLiveAgentIds.add(idLow)
    if (!r.agent) {
      if (!idLow) {
        convoLiveNative++
      } else if (!seenConvoNative.has(idLow)) {
        seenConvoNative.add(idLow)
        convoLiveNative++
      }
    }
  }
  const seenSuppressed = new Set<string>()
  const seenHerdrLiveNative = new Set<string>()
  let herdrLiveNativeNoId = 0
  for (const x of opts.herdrTasks ?? []) {
    if (x.kind !== 'agent' || x.agent || x.live === false) continue
    const idLow = x.id?.trim().toLowerCase() || ''
    if (idLow && convoLiveAgentIds.has(idLow)) continue
    if (isNativeSubagentSuperseded(x, endedNative)) {
      if (idLow) seenSuppressed.add(idLow)
    } else if (idLow) {
      seenHerdrLiveNative.add(idLow)
    } else {
      herdrLiveNativeNoId++
    }
  }
  const suppressedCount = seenSuppressed.size
  if (suppressedCount === 0) {
    return { bg: opts.bg, bgChecking: opts.bgChecking, bgN: opts.bgN }
  }
  const nextBgN = opts.bgN !== undefined ? Math.max(0, opts.bgN - suppressedCount) : undefined
  const remainingLiveNative = convoLiveNative + seenHerdrLiveNative.size + herdrLiveNativeNoId
  if (remainingLiveNative === 0 && (nextBgN ?? 0) === 0) {
    return { bg: undefined, bgChecking: false, bgN: nextBgN !== undefined ? 0 : undefined }
  }
  return { bg: opts.bg, bgChecking: opts.bgChecking, bgN: nextBgN }
}

// mergeRowTasks combines herdr's periodic host-scan tasks with the live
// conversation log's running tasks (subagents first, then commands).
// This eliminates the up-to-60s gap where the conversation footer already
// shows a background subagent or command that cmdProber has not scanned yet,
// and also covers resumed/backgrounded subagents and non-Claude/tmux agents.
export function mergeRowTasks(
  herdrTasks: RowTask[] | undefined,
  convoRunning: RunningTaskLike[] | undefined,
  opts?: {
    blocked?: boolean
    lost?: boolean
    endedCmds?: readonly EndedCmdLike[]
    entries?: readonly LogEntryLike[]
    endedNativeAgents?: Readonly<Record<string, number>>
  },
): RowTask[] | undefined {
  if (opts?.lost || opts?.blocked) return undefined
  const agents: RowTask[] = []
  const cmds: RowTask[] = []
  for (const x of herdrTasks ?? []) {
    if (x.kind === 'agent') agents.push({ ...x })
    else cmds.push({ ...x })
  }
  // Track background command task IDs already promoted to CLI subagents so a
  // raw cmd entry from the conversation log never duplicates a promoted CLI row.
  const promotedTasks = promotedTaskIdsOf(agents)
  const convoAgentIds = new Set<string>()
  for (const r of convoRunning ?? []) {
    if (r.kind === 'agent') {
      if (r.id) {
        convoAgentIds.add(r.id)
        convoAgentIds.add(r.id.toLowerCase())
      }
      if (r.agent && r.task) promotedTasks.add(r.task)
    }
  }
  const endedNative = buildEndedNativeMap(opts?.entries, opts?.endedNativeAgents)
  if (endedNative.size > 0) {
    for (let i = agents.length - 1; i >= 0; i--) {
      const a = agents[i]
      if (
        a.kind === 'agent' &&
        !a.agent &&
        a.live !== false &&
        !convoAgentIds.has(a.id) &&
        !convoAgentIds.has(a.id.toLowerCase()) &&
        isNativeSubagentSuperseded(a, endedNative)
      ) {
        agents.splice(i, 1)
      }
    }
  }
  // If convoRunning still has an unupgraded plain cmd whose full command is
  // missing/truncated (e.g. Codex code mode running multiple commands where
  // cmd="" and cmd_cut=true), drop unmatched synthetic CLI subagents from
  // herdrTasks so we keep only the plain command instead of duplicating both.
  const hasOpaqueCmd = (convoRunning ?? []).some(
    (r) => !!r.id && r.kind === 'cmd' && !promotedTasks.has(r.id) && (r.cmd_cut || !normCmd(r.cmd)),
  )
  if (hasOpaqueCmd) {
    for (let i = agents.length - 1; i >= 0; i--) {
      const a = agents[i]
      if (a.agent && a.task && isSyntheticHostCmd(a.task) && !convoAgentIds.has(a.id)) {
        agents.splice(i, 1)
      }
    }
  }
  // Drop any plain cmd from herdrTasks whose task is now promoted by convoRunning.
  for (let i = cmds.length - 1; i >= 0; i--) {
    if (promotedTasks.has(cmds[i].id)) cmds.splice(i, 1)
  }
  const liveLogCmdIds = new Set<string>()
  for (const r of convoRunning ?? []) {
    if (!r.id) continue
    const parsed = r.ts ? Date.parse(r.ts) : NaN
    const since = Number.isFinite(parsed) && parsed > 0 ? parsed : undefined
    if (r.kind === 'agent') {
      const hit = agents.find((x) => x.id === r.id && (x.agent ?? '') === (r.agent ?? '')) ?? agents.find((x) => x.id === r.id)
      if (hit) {
        if (!hit.name && r.what) hit.name = r.what
        if (!hit.since && since) hit.since = since
        if (!hit.agent && r.agent) hit.agent = r.agent
        if (!hit.task && r.task) hit.task = r.task
        if (!hit.cmd && r.cmd) hit.cmd = r.cmd
        hit.live = true
      } else {
        agents.push({
          kind: 'agent',
          id: r.id,
          name: r.what || r.cmd || '',
          cmd: r.cmd || undefined,
          since,
          live: true,
          agent: r.agent || undefined,
          task: r.task || undefined,
        })
      }
    } else {
      if (promotedTasks.has(r.id)) continue
      liveLogCmdIds.add(r.id)
      const rIdent = runningCmdIdentity(r)
      const hit =
        cmds.find((x) => x.id === r.id) ??
        cmds.find((x) => sameBgCmd(taskCmdIdentity(x), rIdent))
      if (hit) {
        if (isSyntheticHostCmd(hit.id)) hit.id = r.id
        const logHasDesc = !!r.what && (!r.cmd || normCmd(r.what) !== normCmd(r.cmd))
        const hitIsCmdFallback = !hit.name || (!!hit.cmd && normCmd(hit.name) === normCmd(hit.cmd))
        if (logHasDesc && hitIsCmdFallback) hit.name = r.what
        else if (!hit.name && (r.what || r.cmd)) hit.name = r.what || r.cmd || ''
        if (r.cmd && (!hit.cmd || hit.cmd_cut || hit.fromHost || (!r.cmd_cut && r.cmd.length > hit.cmd.length))) {
          hit.cmd = r.cmd
          hit.cmd_cut = !!r.cmd_cut
          hit.fromHost = undefined
        }
        if (!hit.cwd && r.cwd) hit.cwd = r.cwd
        if (!hit.out && r.out) hit.out = r.out
        if (!hit.since && since) hit.since = since
        if (!hit.agentHint && r.agent_hint) hit.agentHint = r.agent_hint
        hit.live = true
      } else {
        cmds.push({
          kind: 'cmd',
          id: r.id,
          name: r.what || r.cmd || '',
          cmd: r.cmd || undefined,
          cmd_cut: r.cmd_cut,
          cwd: r.cwd || undefined,
          since,
          out: r.out || undefined,
          live: true,
          ...(r.agent_hint ? { agentHint: r.agent_hint } : {}),
        })
      }
    }
  }
  // When the conversation log has already confirmed a command ended, drop any
  // stale host-scan live item that matches via sameBgCmd (unless the host item
  // started strictly after the ended record's end time, i.e., a new run).
  const confirmedEnded = (opts?.endedCmds ?? []).filter((ec) => !!ec.id && !liveLogCmdIds.has(ec.id) && !promotedTasks.has(ec.id))
  if (confirmedEnded.length > 0) {
    const endedIdents = confirmedEnded.map(endedCmdIdentity)
    for (let i = cmds.length - 1; i >= 0; i--) {
      const x = cmds[i]
      if (liveLogCmdIds.has(x.id)) continue
      const xIdent = taskCmdIdentity(x)
      if (endedIdents.some((ec) => isHostCmdSupersededByEnded(xIdent, ec))) {
        cmds.splice(i, 1)
      }
    }
  }
  const seenCmdIds = new Set(cmds.map((x) => x.id))
  for (const ec of confirmedEnded) {
    if (seenCmdIds.has(ec.id)) continue
    seenCmdIds.add(ec.id)
    const startedMs = ec.ts ? Date.parse(ec.ts) : NaN
    const endedMs = ec.ended_at ? Date.parse(ec.ended_at) : NaN
    const since =
      Number.isFinite(startedMs) && startedMs > 0
        ? startedMs
        : Number.isFinite(endedMs) && endedMs > 0
          ? endedMs
          : undefined
    const endedAt = Number.isFinite(endedMs) && endedMs > 0 ? endedMs : undefined
    cmds.push({
      kind: 'cmd',
      id: ec.id,
      name: ec.what || ec.cmd || '',
      cmd: ec.cmd || undefined,
      cmd_cut: ec.cmd_cut,
      cwd: ec.cwd || undefined,
      since,
      endedAt,
      status: ec.status,
      code: ec.code,
      out: ec.out || undefined,
      live: false,
    })
  }
  const out = [...agents, ...cmds]
  return out.length ? out : undefined
}

export interface AgentBgTasksInput {
  herdrTasks?: RowTask[]
  convoRunning?: RunningTaskLike[]
  endedCmds?: readonly EndedCmdLike[]
  entries?: readonly LogEntryLike[]
  endedNativeAgents?: Readonly<Record<string, number>>
  rawCmds?: RowCmds
  lost?: boolean
}

export interface AgentBgTasks {
  tasks: RowTask[] | undefined
  live: RowTask[]
  ended: RowTask[]
  overflowCount: number
  count: number
}

// summarizeBgTasks partitions a merged RowTask list into live background items
// (running commands and kind==='agent' background tasks) and ended items.
// Only items actually present in `live` are counted so parent row capsules and
// the conversation header "后台 N" badge always equal the visible items that
// appear when expanded (never phantom host-scan overflow or stale rawCmds.n).
export function summarizeBgTasks(
  tasks: readonly RowTask[] | undefined,
  opts?: { rawCmds?: RowCmds; lost?: boolean; bgOverflow?: number },
): AgentBgTasks {
  if (opts?.lost) {
    return { tasks: undefined, live: [], ended: [], overflowCount: 0, count: 0 }
  }
  const live: RowTask[] = []
  const ended: RowTask[] = []
  const kept: RowTask[] = []
  const promotedTasks = promotedTaskIdsOf(tasks)
  for (const x of tasks ?? []) {
    if (x.live === false) {
      ended.push(x)
      kept.push(x)
    } else if (x.kind === 'agent') {
      live.push(x)
      kept.push(x)
    } else if (x.kind === 'cmd') {
      if (x.id && promotedTasks.has(x.id)) continue
      live.push(x)
      kept.push(x)
    } else {
      kept.push(x)
    }
  }
  return {
    tasks: kept.length ? kept : undefined,
    live,
    ended,
    overflowCount: 0,
    count: live.length,
  }
}

export interface ParentChildCounts {
  /** Number shown on the parent fold button: active (working/blocked) nested subagents + running background tasks from summarizeBgTasks. */
  count: number
  /** Total nested subagent rows under this parent (all statuses). */
  subagentCount: number
  /** Active nested subagent rows (working, live-blocked, or with running background work). */
  activeSubagentCount: number
  /** Inactive nested subagent rows (idle, done, failed, or lost). */
  inactiveSubagentCount: number
  /** Idle/done/lost nested subagent rows (excludes failed and active subagents). */
  idleSubagentCount: number
  /** Failed nested subagent rows (excluded from idle/ended wording). */
  failedSubagentCount: number
  /** Running background CLI subagents (`live !== false`). */
  runningCliCount: number
  /** Running native non-CLI background subagents (`live !== false`). */
  runningNativeAgentCount: number
  /** Running background commands (`live !== false`, including host-truncated overflow). */
  runningCmdCount: number
  /** Total running background tasks, strictly matching summarizeBgTasks().count. */
  runningBgCount: number
  /** Ended/failed background commands (`live === false`). */
  endedCmdCount: number
  /** Ended/failed background CLI subagents (`live === false`). */
  endedCliCount: number
  /** Total ended/failed child-row background tasks (`endedCmdCount + endedCliCount`). */
  endedBgCount: number
  /** Whether the parent fold button should be rendered (true even when `count === 0` if inactive subagents or ended child tasks exist). */
  hasToggle: boolean
}

export type SubagentRowLike = Pick<
  ConvoListRow,
  'status' | 'liveStatus' | 'bg' | 'cmds' | 'tasks' | 'bgOverflow' | 'lost' | 'reconnecting' | 'failed'
>

// Tracks currently visible detail-panel task IDs across all visible panes
// (single view, split panes, etc.) so the sidebar keeps every currently open
// ended task unfolded regardless of which split side is focused.
export interface OpenTaskRegistry {
  set: (sourceId: string, ids: Iterable<string> | undefined) => void
  remove: (sourceId: string) => void
  snapshot: () => ReadonlySet<string> | undefined
  subscribe: (listener: () => void) => () => void
}

// Legacy localStorage key formerly used to persist idle-fold expansion.
// Cleared once on page load so returning users start with finished items folded.
export const LEGACY_SIDE_IDLE_OPEN_KEY = 'corral.convo.idleOpen'

export function clearLegacyIdleExpanded(
  key: string = LEGACY_SIDE_IDLE_OPEN_KEY,
  storage?: Pick<Storage, 'removeItem'> | null,
): void {
  try {
    const target = storage === undefined ? (typeof window !== 'undefined' ? window.localStorage : null) : storage
    target?.removeItem(key)
  } catch {
    /* unavailable or blocked */
  }
}

export interface IdleExpandedScopeInput {
  /** Phone stack layout (`!bar`). */
  isPhone?: boolean
  /** Phone list screen (`stack && screen === 'list'`): no conversation selected. */
  isPhoneList?: boolean
  /** Focused workspace tab (`getFocusedTab(workspace)`), authoritative on desktop/tablet even when ended or unresolved. */
  frontTab?: { id?: string; key?: string; s?: string; pane?: string } | null
  /** Active selection pick (`pick`), authoritative on phone chat or before a tab exists. */
  pick?: { s?: string; pane?: string; key?: string } | null
  /** Fallback key only when neither a tab nor a pick exists (e.g. first visit before any tab is created). */
  fallbackKey?: string | null
}

function scopeFromSessionPane(s?: string, pane?: string): string | null {
  if (!s) return null
  return `session:${s}\0${pane ?? ''}`
}

// Derives the authoritative conversation scope for idle-fold reset strictly
// from the page's selected tab/pick identity (never from list rows/entries).
// Keeps identity stable when an entry is temporarily missing from polling or
// not yet present for a newly started agent, distinguishes distinct ended tabs,
// and returns null only when no conversation is selected (empty workspace or
// phone list screen).
export function resolveIdleExpandedScope(input: IdleExpandedScopeInput): string | null {
  if (input.isPhoneList) return null
  if (!input.isPhone && input.frontTab) {
    // (Session + pane first: a pick parsed from the URL has no key yet and
    // gains one on reselect; the same conversation must keep one identity.)
    const t = input.frontTab
    const sp = scopeFromSessionPane(t.s, t.pane)
    if (sp) return sp
    if (t.key) return t.key
    if (t.id) return `tab:${t.id}`
  }
  if (input.pick) {
    const p = input.pick
    const sp = scopeFromSessionPane(p.s, p.pane)
    if (sp) return sp
    if (p.key) return p.key
  }
  if (input.fallbackKey) return input.fallbackKey
  return null
}

export interface IdleExpandedStore {
  /** Current immutable list of expanded owner keys (top-level parents & nested subagents). */
  snapshot: () => readonly string[]
  /** Effective expanded keys for `conversationKey` (returns empty immediately when switching before layout sync commits). */
  effectiveFor: (conversationKey: string | null) => readonly string[]
  /** Subscribe to changes; returns unsubscribe function. */
  subscribe: (listener: () => void) => () => void
  /** Toggle a parent or nested subagent fold row in memory only (never touches localStorage). */
  toggle: (key: string) => readonly string[]
  /** Collapse all expanded fold rows immediately. */
  reset: () => void
  /**
   * Synchronize the active conversation scope. When the active conversation
   * changes, all expanded fold rows collapse automatically; staying in the
   * same conversation preserves whatever the user expanded.
   */
  syncConversation: (conversationKey: string | null) => boolean
  /** Current tracked conversation key. */
  conversationKey: () => string | null
}

const EMPTY_IDLE_EXPANDED: readonly string[] = Object.freeze([])

export function createIdleExpandedStore(opts?: {
  clearLegacy?: boolean
  legacyKey?: string
  storage?: Pick<Storage, 'removeItem'> | null
}): IdleExpandedStore {
  if (opts?.clearLegacy !== false) {
    clearLegacyIdleExpanded(opts?.legacyKey ?? LEGACY_SIDE_IDLE_OPEN_KEY, opts?.storage)
  }
  let expanded: readonly string[] = EMPTY_IDLE_EXPANDED
  let activeKey: string | null = null
  let hasSynced = false
  const listeners = new Set<() => void>()

  const notify = () => {
    for (const fn of listeners) fn()
  }

  return {
    snapshot() {
      return expanded
    },
    effectiveFor(conversationKey: string | null) {
      if (hasSynced && conversationKey !== activeKey) return EMPTY_IDLE_EXPANDED
      return expanded
    },
    subscribe(listener: () => void) {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },
    toggle(key: string) {
      const next = expanded.includes(key) ? expanded.filter((x) => x !== key) : [...expanded, key]
      expanded = next.length === 0 ? EMPTY_IDLE_EXPANDED : Object.freeze(next)
      notify()
      return expanded
    },
    reset() {
      if (expanded.length === 0) return
      expanded = EMPTY_IDLE_EXPANDED
      notify()
    },
    syncConversation(conversationKey: string | null) {
      if (!hasSynced) {
        hasSynced = true
        activeKey = conversationKey
        return false
      }
      if (conversationKey === activeKey) return false
      activeKey = conversationKey
      if (expanded.length === 0) return false
      expanded = EMPTY_IDLE_EXPANDED
      notify()
      return true
    },
    conversationKey() {
      return activeKey
    },
  }
}

function sameStringSet(a: ReadonlySet<string> | undefined, b: ReadonlySet<string> | undefined): boolean {
  if (a === b) return true
  if (!a || !b || a.size !== b.size) return false
  for (const x of a) if (!b.has(x)) return false
  return true
}

export function createOpenTaskRegistry(): OpenTaskRegistry {
  const sources = new Map<string, Set<string>>()
  const listeners = new Set<() => void>()
  let cached: ReadonlySet<string> | undefined

  const notify = () => {
    for (const fn of listeners) fn()
  }

  const recompute = () => {
    const union = new Set<string>()
    for (const ids of sources.values()) {
      for (const id of ids) union.add(id)
    }
    const next: ReadonlySet<string> | undefined = union.size > 0 ? union : undefined
    if (sameStringSet(cached, next)) return
    cached = next
    notify()
  }

  return {
    set(sourceId: string, ids: Iterable<string> | undefined) {
      const next = new Set<string>()
      if (ids) {
        for (const id of ids) {
          if (id) next.add(id)
        }
      }
      if (next.size === 0) {
        if (sources.delete(sourceId)) recompute()
        return
      }
      const prev = sources.get(sourceId)
      if (sameStringSet(prev, next)) return
      sources.set(sourceId, next)
      recompute()
    },
    remove(sourceId: string) {
      if (sources.delete(sourceId)) recompute()
    },
    snapshot() {
      return cached
    },
    subscribe(listener: () => void) {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },
  }
}

// Reports whether a nested subagent row is actively working or waiting for confirmation
// (idle, done, failed, and lost subagents are excluded from the parent chip number).
// Matches hasRunningBgWork so active-child counting stays aligned with idle folding.
export function isActiveSubagentRow(r: SubagentRowLike): boolean {
  if (r.lost || r.reconnecting) return false
  const st = r.liveStatus ?? r.status
  if (st === 'blocked' || st === 'working') return true
  if (r.bg === 'running') return true
  if (r.tasks?.some((x) => x.live !== false)) return true
  if ((r.bgOverflow ?? 0) > 0) return true
  if (!r.tasks && (r.cmds?.n ?? 0) > 0) return true
  return false
}

// Single source of truth for a parent row's fold-button count and toggle visibility
// across desktop sidebar, phone list, and tablet picker. Counts only active
// (working/blocked) nested subagents plus visible running background tasks via
// summarizeBgTasks (excluding host-truncated overflow that never becomes a child row),
// staying strictly aligned with the conversation header's "后台 N" badge and
// honoring search-filtered task subsets when `opts.tasks` is provided.
export function parentChildCounts(
  row: Pick<ConvoListRow, 'cmds' | 'tasks' | 'bgOverflow' | 'lost'>,
  nestedChildren: readonly SubagentRowLike[] = [],
  opts?: { tasks?: readonly RowTask[] },
): ParentChildCounts {
  const subagentCount = nestedChildren.length
  let activeSubagentCount = 0
  let failedSubagentCount = 0
  for (const child of nestedChildren) {
    if (isActiveSubagentRow(child)) activeSubagentCount++
    else if (!child.lost && child.failed) failedSubagentCount++
  }
  const inactiveSubagentCount = subagentCount - activeSubagentCount
  const idleSubagentCount = inactiveSubagentCount - failedSubagentCount
  const tasks = opts && 'tasks' in opts ? opts.tasks : row.tasks
  const bg = summarizeBgTasks(tasks, { lost: row.lost })
  let runningCliCount = 0
  let runningNativeAgentCount = 0
  let liveCmdCount = 0
  for (const x of bg.live) {
    if (x.kind === 'cmd') liveCmdCount++
    else if (x.kind === 'agent' && x.agent) runningCliCount++
    else if (x.kind === 'agent') runningNativeAgentCount++
  }
  let endedCmdCount = 0
  let endedCliCount = 0
  for (const x of bg.ended) {
    if (x.kind === 'cmd') endedCmdCount++
    else if (x.kind === 'agent' && x.agent) endedCliCount++
  }
  const runningCmdCount = liveCmdCount
  const runningBgCount = bg.count
  const endedBgCount = endedCmdCount + endedCliCount
  const count = activeSubagentCount + runningBgCount
  const hasToggle = subagentCount > 0 || runningCliCount > 0 || runningCmdCount > 0 || endedBgCount > 0
  return {
    count,
    subagentCount,
    activeSubagentCount,
    inactiveSubagentCount,
    idleSubagentCount,
    failedSubagentCount,
    runningCliCount,
    runningNativeAgentCount,
    runningCmdCount,
    runningBgCount,
    endedCmdCount,
    endedCliCount,
    endedBgCount,
    hasToggle,
  }
}

// Computes the parent fold pill's counts and status dot while collapsed so they
// strictly reflect ONLY the children actually hidden beneath the collapsed parent
// (excluding subagents already exposed via showWhenParentCollapsed, and excluding
// native non-CLI tasks that remain visible in their own bgTasks strip).
export function collapsedParentCounts(
  row: Pick<ConvoListRow, 'cmds' | 'tasks' | 'bgOverflow' | 'lost' | 'reconnecting'>,
  hiddenChildren: readonly SubagentRowLike[] = [],
  hiddenChildTasks: readonly RowTask[] = [],
): { counts: ParentChildCounts; dot: '' | 'blocked' | 'working' } {
  const counts = parentChildCounts(row, hiddenChildren, { tasks: hiddenChildTasks })
  const dot: '' | 'blocked' | 'working' =
    row.lost || row.reconnecting
      ? ''
      : hiddenChildren.some((k) => (k.liveStatus ?? k.status) === 'blocked')
        ? 'blocked'
        : hiddenChildren.some((k) => k.status === 'working' || !!k.cmds || isActiveSubagentRow(k)) ||
            counts.runningCliCount > 0 ||
            counts.runningCmdCount > 0
          ? 'working'
          : ''
  return { counts, dot }
}

export type ParentToggleTranslator = (key: I18nKey, params?: Record<string, string | number>) => string

// Builds accurate aria-label and title strings for a parent row's fold button,
// including arrow-only buttons when only inactive subagents or ended background
// tasks remain (count === 0).
export function parentToggleLabels(
  counts: ParentChildCounts,
  collapsed: boolean,
  tr: ParentToggleTranslator,
): { ariaLabel: string; title: string } {
  if (counts.count === 0 && (counts.endedBgCount > 0 || counts.inactiveSubagentCount > 0)) {
    const failedSubs = counts.failedSubagentCount
    const idleSubs = counts.idleSubagentCount
    const endedBg = counts.endedBgCount
    if (failedSubs > 0) {
      if (idleSubs === 0 && endedBg === 0) {
        const key: I18nKey = collapsed
          ? failedSubs === 1
            ? 'convo.lineage.expandFailedSub1'
            : 'convo.lineage.expandFailedSubs'
          : failedSubs === 1
            ? 'convo.lineage.collapseFailedSub1'
            : 'convo.lineage.collapseFailedSubs'
        const label = tr(key, { n: failedSubs })
        return { ariaLabel: label, title: label }
      }
      const parts: string[] = [
        tr(failedSubs === 1 ? 'convo.lineage.partFailedSub1' : 'convo.lineage.partFailedSubs', { n: failedSubs }),
      ]
      if (idleSubs > 0 && endedBg === 0) {
        parts.push(tr(idleSubs === 1 ? 'convo.lineage.idleFold1' : 'convo.lineage.idleFold', { n: idleSubs }))
      } else if (idleSubs > 0 && endedBg > 0) {
        const rest = idleSubs + endedBg
        parts.push(tr(rest === 1 ? 'convo.lineage.idleFoldMixed1' : 'convo.lineage.idleFoldMixed', { n: rest }))
      } else if (counts.endedCmdCount > 0 && counts.endedCliCount === 0) {
        const n = counts.endedCmdCount
        parts.push(tr(n === 1 ? 'convo.lineage.idleFoldCmds1' : 'convo.lineage.idleFoldCmds', { n }))
      } else if (endedBg > 0) {
        parts.push(tr(endedBg === 1 ? 'convo.lineage.partEndedTask1' : 'convo.lineage.partEndedTasks', { n: endedBg }))
      }
      const label = tr(collapsed ? 'convo.lineage.expandWhat' : 'convo.lineage.collapseWhat', {
        what: parts.join(tr('convo.bgTasks.and')),
      })
      return { ariaLabel: label, title: label }
    }
    if (idleSubs > 0 && endedBg === 0) {
      const n = idleSubs
      const key: I18nKey = collapsed
        ? n === 1
          ? 'convo.lineage.expandEndedSub1'
          : 'convo.lineage.expandEndedSubs'
        : n === 1
          ? 'convo.lineage.collapseEndedSub1'
          : 'convo.lineage.collapseEndedSubs'
      const label = tr(key, { n })
      return { ariaLabel: label, title: label }
    }
    if (idleSubs > 0 && endedBg > 0) {
      const n = idleSubs + endedBg
      const key: I18nKey = collapsed
        ? n === 1
          ? 'convo.lineage.expandEndedItem1'
          : 'convo.lineage.expandEndedItems'
        : n === 1
          ? 'convo.lineage.collapseEndedItem1'
          : 'convo.lineage.collapseEndedItems'
      const label = tr(key, { n })
      return { ariaLabel: label, title: label }
    }
    const onlyCmds = counts.endedCmdCount > 0 && counts.endedCliCount === 0
    const n = onlyCmds ? counts.endedCmdCount : counts.endedBgCount
    const key: I18nKey = onlyCmds
      ? collapsed
        ? n === 1
          ? 'convo.lineage.expandEndedCmd1'
          : 'convo.lineage.expandEndedCmds'
        : n === 1
          ? 'convo.lineage.collapseEndedCmd1'
          : 'convo.lineage.collapseEndedCmds'
      : collapsed
        ? n === 1
          ? 'convo.lineage.expandEndedTask1'
          : 'convo.lineage.expandEndedTasks'
        : n === 1
          ? 'convo.lineage.collapseEndedTask1'
          : 'convo.lineage.collapseEndedTasks'
    const label = tr(key, { n })
    return { ariaLabel: label, title: label }
  }
  if (
    counts.activeSubagentCount === 0 &&
    counts.runningCliCount === 0 &&
    counts.runningNativeAgentCount === 0 &&
    counts.runningCmdCount > 0
  ) {
    const n = counts.count
    const ariaKey: I18nKey = collapsed
      ? n === 1
        ? 'convo.lineage.expandRunningCmd1'
        : 'convo.lineage.expandRunningCmds'
      : n === 1
        ? 'convo.lineage.collapseRunningCmd1'
        : 'convo.lineage.collapseRunningCmds'
    return {
      ariaLabel: tr(ariaKey, { n }),
      title: n === 1 ? tr('convo.bgCmds1') : tr('convo.bgCmds', { n }),
    }
  }
  if (counts.count === 0) {
    const label = tr('convo.lineage.toggleChildren')
    return { ariaLabel: label, title: label }
  }
  return {
    ariaLabel: tr('convo.lineage.toggleChildren'),
    title: tr('convo.lineage.subCount', { n: counts.count }),
  }
}

// resolveAgentBgTasks builds the unified background task list (live + ended +
// host-scan overflow) for an agent regardless of whether it is working, blocked,
// or idle (only suppressed when herdr is lost). Shared by sidebar/phone list rows
// and the conversation header/sheet without altering liveRowCmds's turnOver gate.
export function resolveAgentBgTasks(input: AgentBgTasksInput): AgentBgTasks {
  if (input.lost) {
    return { tasks: undefined, live: [], ended: [], overflowCount: 0, count: 0 }
  }
  const merged = mergeRowTasks(input.herdrTasks, input.convoRunning, {
    lost: input.lost,
    endedCmds: input.endedCmds,
    entries: input.entries,
    endedNativeAgents: input.endedNativeAgents,
  })
  return summarizeBgTasks(merged, {
    rawCmds: input.rawCmds,
    lost: input.lost,
  })
}

// shouldKeepBgSheetOpen determines whether the phone background-tasks bottom
// sheet may stay open. When the list becomes empty, the caller must clear its
// open state so a later background task never auto-opens the sheet and steals focus.
export function shouldKeepBgSheetOpen(opts: {
  open: boolean
  active: boolean
  dockable: boolean
  liveCount: number
  endedCount: number
  overflowCount: number
}): boolean {
  return opts.open && opts.active && !opts.dockable && (opts.liveCount > 0 || opts.endedCount > 0 || opts.overflowCount > 0)
}

// liveRowCmds derives the parent row's active RowCmds from the exact same
// merged/deduplicated task list used to render child rows, so parent bg/working
// state, tab marks, and conversation headers stay strictly consistent when an
// ended command supersedes a stale host-scan snapshot.
export function liveRowCmds(
  mergedTasks: readonly RowTask[] | undefined,
  opts?: {
    rawCmds?: RowCmds
    endedCmds?: readonly EndedCmdLike[]
    turnOver?: boolean
    blocked?: boolean
    lost?: boolean
  },
): RowCmds | undefined {
  if (opts?.lost || opts?.blocked || opts?.turnOver === false) return undefined
  const promotedIds = promotedTaskIdsOf(mergedTasks)
  const liveCmds = (mergedTasks ?? []).filter((x) => x.kind === 'cmd' && x.live !== false && (!x.id || !promotedIds.has(x.id)))
  const raw = opts?.rawCmds
  const liveIds = new Set(liveCmds.map((x) => x.id))
  const endedIds = new Set((opts?.endedCmds ?? []).map((e) => e.id).filter(Boolean))
  const rawListIds = new Set((raw?.list ?? []).map((c) => c.task).filter(Boolean))

  const overflowTasks: string[] = []
  let overflowCount = 0
  if (raw?.tasks?.length) {
    const seenOverflow = new Set<string>()
    for (const id of raw.tasks) {
      if (!id || rawListIds.has(id) || liveIds.has(id) || promotedIds.has(id) || endedIds.has(id) || seenOverflow.has(id)) {
        continue
      }
      seenOverflow.add(id)
      overflowTasks.push(id)
    }
    overflowCount = overflowTasks.length
  } else if (raw && raw.n > raw.list.length) {
    overflowCount = raw.n - raw.list.length
  }

  const total = liveCmds.length + overflowCount
  if (total === 0) return undefined
  return {
    n: total,
    list: liveCmds.map((x) => ({
      task: x.id,
      title: x.cmd || x.name || undefined,
      desc: x.cmd && x.name && x.name !== x.cmd ? x.name : undefined,
      since: x.since,
      out: x.out,
    })),
    ...(overflowTasks.length ? { tasks: [...liveCmds.map((x) => x.id), ...overflowTasks] } : {}),
  }
}

// buildWorkItems builds the deduplicated list of currently running background
// items (subagents + commands) for the panel prev/next stepper using sameBgCmd
// as the sole identity rule, and skips stale host-scanned commands superseded
// by confirmed endedCmds (while preserving newer runs started after ended_at).
export function buildWorkItems(
  runningItems: readonly RunningTaskLike[],
  hostCmds: RowCmds | undefined,
  opts?: { subsOk?: boolean; isSubId?: (id: string) => boolean; endedCmds?: readonly EndedCmdLike[] },
): RunningTaskLike[] {
  const subsOk = opts?.subsOk ?? true
  const isSubId = opts?.isSubId ?? (() => true)
  const base = runningItems.filter((r) => (r.kind === 'agent' && isSubId(r.id) && (subsOk || !!r.agent)) || r.kind === 'cmd')
  const seen = new Set(base.map((r) => r.id))
  for (const taskId of promotedTaskIdsOf(base)) seen.add(taskId)
  const baseCmds = base.filter((r) => r.kind === 'cmd')
  const baseCmdIdents = baseCmds.map(runningCmdIdentity)
  const matchedBase = new Set<number>()
  const endedIdents = (opts?.endedCmds ?? []).filter((ec) => !!ec.id && !seen.has(ec.id)).map(endedCmdIdentity)
  for (const c of hostCmds?.list ?? []) {
    if (!c.task || seen.has(c.task)) continue
    const cIdent = hostCmdIdentity(c)
    if (endedIdents.some((ec) => isHostCmdSupersededByEnded(cIdent, ec))) {
      continue
    }
    let dup = false
    for (let i = 0; i < baseCmds.length; i++) {
      if (matchedBase.has(i)) continue
      if (sameBgCmd(cIdent, baseCmdIdents[i])) {
        matchedBase.add(i)
        if (!baseCmds[i].agent_hint && c.agent_hint) baseCmds[i].agent_hint = c.agent_hint
        dup = true
        break
      }
    }
    if (dup) continue
    seen.add(c.task)
    base.push({
      id: c.task,
      kind: 'cmd',
      what: c.desc || c.title || '',
      cmd: c.title || undefined,
      cmd_cut: cIdent.cmdCut || undefined,
      fromHost: true,
      out: c.out,
      ts: c.since ? new Date(c.since).toISOString() : undefined,
      ...(c.agent_hint ? { agent_hint: c.agent_hint } : {}),
    })
  }
  return base
}

// conversationRunningItems builds the unified list of running background items
// for the conversation page's "background tasks" bar and session card:
// - Upgrades/suppresses any plain cmd in convoRunning whose task ID is owned by
//   a promoted CLI subagent in agentTasks.
// - Appends promoted CLI subagents AND live scrolled-out native subagents from
//   agentTasks that are not already in convoRunning (skipping native subagents
//   superseded by a terminal task event in opts.entries / opts.endedNativeAgents).
// - Keeps subagents (native and CLI) before plain commands.
export function conversationRunningItems(
  convoRunning: RunningTaskLike[] | undefined,
  agentTasks: RowTask[] | undefined,
  opts?: { entries?: readonly LogEntryLike[]; endedNativeAgents?: Readonly<Record<string, number>> },
): RunningTaskLike[] {
  const cliFromTasks = (agentTasks ?? []).filter((x) => x.kind === 'agent' && !!x.agent && x.live !== false)
  const nativeFromTasks = (agentTasks ?? []).filter((x) => x.kind === 'agent' && !x.agent && x.live !== false)
  const endedNative = buildEndedNativeMap(opts?.entries, opts?.endedNativeAgents)
  const hintByCmdTask = new Map<string, string>()
  for (const x of agentTasks ?? []) {
    if (x.kind === 'cmd' && x.id && x.agentHint) hintByCmdTask.set(x.id, x.agentHint)
  }
  const promotedByTask = new Map<string, RowTask[]>()
  for (const x of cliFromTasks) {
    if (!x.task) continue
    const list = promotedByTask.get(x.task) ?? []
    list.push(x)
    promotedByTask.set(x.task, list)
  }
  const seenAgent = new Set<string>()
  const markSeenAgent = (id: string) => {
    seenAgent.add(id)
    seenAgent.add(id.toLowerCase())
  }
  const hasSeenAgent = (id: string) => seenAgent.has(id) || seenAgent.has(id.toLowerCase())
  const agents: RunningTaskLike[] = []
  const cmds: RunningTaskLike[] = []
  let hasOpaqueCmd = false
  for (const r of convoRunning ?? []) {
    if (!r.id) continue
    if (r.kind === 'agent') {
      markSeenAgent(r.id)
      agents.push(r)
      continue
    }
    const promoted = promotedByTask.get(r.id)
    if (promoted && promoted.length > 0) {
      for (const x of promoted) {
        if (hasSeenAgent(x.id)) continue
        markSeenAgent(x.id)
        agents.push({
          id: x.id,
          kind: 'agent',
          what: r.what || x.name || r.cmd || '',
          ts: r.ts || (x.since ? new Date(x.since).toISOString() : undefined),
          cmd: r.cmd || x.cmd,
          out: r.out || x.out,
          agent: x.agent,
          task: r.id,
        })
      }
      continue
    }
    if (r.cmd_cut || !normCmd(r.cmd)) hasOpaqueCmd = true
    const hint = r.agent_hint || hintByCmdTask.get(r.id)
    cmds.push(hint && !r.agent_hint ? { ...r, agent_hint: hint } : r)
  }
  for (const x of cliFromTasks) {
    if (hasSeenAgent(x.id)) continue
    if (hasOpaqueCmd && x.task && isSyntheticHostCmd(x.task)) continue
    markSeenAgent(x.id)
    agents.push({
      id: x.id,
      kind: 'agent',
      what: x.name || x.cmd || '',
      ts: x.since ? new Date(x.since).toISOString() : undefined,
      cmd: x.cmd,
      out: x.out,
      agent: x.agent,
      task: x.task,
    })
  }
  for (const x of nativeFromTasks) {
    if (!x.id || hasSeenAgent(x.id)) continue
    if (isNativeSubagentSuperseded(x, endedNative)) continue
    markSeenAgent(x.id)
    agents.push({
      id: x.id,
      kind: 'agent',
      what: x.name || x.cmd || '',
      ts: x.since ? new Date(x.since).toISOString() : undefined,
    })
  }
  return [...agents, ...cmds]
}

function exactCmdText(a?: string, b?: string): boolean {
  const x = normCmd(a)
  const y = normCmd(b)
  return !!x && !!y && x === y
}

// filterHostCmds removes any host-scanned background command already promoted
// to a CLI subagent in runningItems, decrementing cmds.n accordingly so header
// status counts and SessionCard never double-count or double-list it:
// - When a host command has a task ID, match ONLY by exact task ID.
// - When a host command has no task ID, match ONLY by exact normalized command
//   text equality, and each CLI subagent consumes at most one command.
// - When cmds.tasks lists overflow task IDs beyond the first 8 in cmds.list,
//   also decrement cmds.n for each unique overflow task ID confirmed to belong
//   to a promoted CLI subagent (never guessing when uncertain).
export function filterHostCmds(cmds: RowCmds | undefined, runningItems: RunningTaskLike[]): RowCmds | undefined {
  if (!cmds) return undefined
  const cliRunning = runningItems.filter((r) => r.kind === 'agent' && !!r.agent)
  if (!cliRunning.length) return cmds
  const ownedTasks = new Set<string>()
  for (const r of cliRunning) {
    if (r.task) ownedTasks.add(r.task)
  }
  const listTasks = new Set<string>()
  for (const c of cmds.list) {
    if (c.task) listTasks.add(c.task)
  }
  const usedCli = new Set<number>()
  for (let i = 0; i < cliRunning.length; i++) {
    const t = cliRunning[i].task
    if (t && (listTasks.has(t) || (cmds.tasks?.includes(t) ?? false))) {
      usedCli.add(i)
    }
  }
  const kept: RowCmds['list'] = []
  let removed = 0
  for (const c of cmds.list) {
    if (c.task) {
      if (ownedTasks.has(c.task)) {
        removed++
        continue
      }
      kept.push(c)
      continue
    }
    // No task ID on c: fall back to exact normalized command text equality,
    // consuming at most one host command per unused CLI subagent.
    let hit = -1
    for (let i = 0; i < cliRunning.length; i++) {
      if (usedCli.has(i)) continue
      const r = cliRunning[i]
      if (exactCmdText(c.title || c.desc, r.cmd || r.what) || exactCmdText(c.desc || c.title, r.what)) {
        hit = i
        break
      }
    }
    if (hit >= 0) {
      usedCli.add(hit)
      removed++
      continue
    }
    kept.push(c)
  }
  // Account for promoted tasks that were counted in cmds.n beyond the first 8
  // items shown in cmds.list, ONLY when cmds.tasks explicitly confirms membership.
  if (cmds.tasks?.length) {
    const seenOverflow = new Set<string>()
    for (const t of cmds.tasks) {
      if (!t || listTasks.has(t) || seenOverflow.has(t)) continue
      seenOverflow.add(t)
      if (ownedTasks.has(t)) removed++
    }
  }
  if (removed === 0) return cmds
  const n = Math.max(0, cmds.n - removed)
  const keptTasks = cmds.tasks ? cmds.tasks.filter((t) => !ownedTasks.has(t)) : undefined
  return n > 0 || kept.length > 0 ? { n: Math.max(n, kept.length), list: kept, ...(keptTasks?.length ? { tasks: keptTasks } : {}) } : undefined
}

// Cached tmux background state (both plain commands and promoted CLI subagents)
// so switching away from a tmux agent preserves its sidebar CLI sub-rows and
// Working-group placement until the cache expires or a fresh read clears it.
export interface TmuxBgCacheEntry {
  cmds?: RowCmds
  agents?: BgAgentLike[]
  at: number
}

export function keepTmuxBg(
  cache: Map<string, TmuxBgCacheEntry>,
  key: string,
  cmds: RowCmds | undefined,
  agents: BgAgentLike[] | undefined,
  at: number,
): void {
  const hasAgents = !!(agents && agents.length)
  if (cmds || hasAgents) cache.set(key, { cmds, agents: hasAgents ? agents : undefined, at })
  else cache.delete(key)
}

export function readTmuxBg(
  cache: Map<string, TmuxBgCacheEntry>,
  key: string,
  now: number,
  freshMs: number,
): { cmds?: RowCmds; agents?: BgAgentLike[] } {
  const v = cache.get(key)
  if (!v || now - v.at >= freshMs) return {}
  return { cmds: v.cmds, agents: v.agents }
}

// subagentRequestUrl builds the read-only subagent conversation URL, carrying
// optional cli ('agy' | 'claude' | 'codex') for a first-level background CLI
// subagent session.
export function subagentRequestUrl(
  sessionId: string,
  pane: string,
  agent: string,
  gen: number,
  rev: number,
  older: boolean,
  cli?: string,
): string {
  const q = new URLSearchParams({ pane, agent, gen: String(gen), rev: String(rev), older: older ? '1' : '0' })
  if (cli) q.set('cli', cli)
  return `/api/sessions/${sessionId}/conversation/subagent?` + q.toString()
}

// shouldContinueSubPoll reports whether useSubConvo should schedule another poll:
// depth-1 subagents poll only while live; nested subagents poll while their log grew recently.
export function shouldContinueSubPoll(live: boolean, nested: boolean, grewAt: number, now: number, growingMs = 30000): boolean {
  return live || (nested && now - grewAt < growingMs)
}

export interface SubPollPage<E extends { seq: number }, R> {
  entries: E[]
  gen: number
  rev: number
  reset?: boolean
  older?: boolean
  older_cut?: boolean
  more?: boolean
  running?: R[]
  peers?: Record<string, unknown>
  permission_request?: unknown
  permission_requests?: unknown[]
}

export interface SubPollState<E extends { seq: number }, R> {
  entries: E[]
  running: R[]
  peers?: Record<string, unknown>
  permissionRequests?: unknown[]
  older: boolean
  olderCut: boolean
  loading: boolean
  failed: boolean
  grewAt: number
}

export interface SubPollerDeps<E extends { seq: number }, R> {
  sessionId: string
  pane: string
  agent: string
  cli?: string
  nested: boolean
  live: () => boolean
  active: () => boolean
  hidden: () => boolean
  now?: () => number
  everyMs?: number
  growingMs?: number
  batch?: number
  fetchPage: (url: string, signal: AbortSignal) => Promise<SubPollPage<E, R>>
  onState: (update: (prev: SubPollState<E, R>) => SubPollState<E, R>) => void
  setTimer?: (fn: () => void, ms: number) => unknown
  clearTimer?: (id: unknown) => void
}

// createSubConvoPoller encapsulates the polling, batching, abort, and timer
// lifecycle of useSubConvo so it can be exercised directly with fake timers
// and stubbed fetches without React/DOM test dependencies.
export function createSubConvoPoller<E extends { seq: number }, R>(deps: SubPollerDeps<E, R>): {
  run: (older: boolean) => Promise<void>
  stop: () => void
} {
  const now = deps.now ?? Date.now
  const everyMs = deps.everyMs ?? 3000
  const growingMs = deps.growingMs ?? 30000
  const batch = deps.batch ?? 20
  const setTimer = deps.setTimer ?? ((fn, ms) => setTimeout(fn, ms))
  const clearTimer = deps.clearTimer ?? ((id) => clearTimeout(id as ReturnType<typeof setTimeout>))

  let gen = 0
  let rev = 0
  let byseq = new Map<number, E>()
  let again = false
  let grewAt = 0
  let curCtl: AbortController | null = null
  let timer: unknown = undefined
  let stopped = false

  const clearPendingTimer = () => {
    if (timer !== undefined) {
      clearTimer(timer)
      timer = undefined
    }
  }

  const run = async (older: boolean): Promise<void> => {
    if (stopped || deps.hidden() || !deps.active()) return
    if (curCtl && !curCtl.signal.aborted) {
      again = true
      return
    }
    again = false
    const ctl = new AbortController()
    curCtl = ctl
    deps.onState((s) => ({ ...s, loading: true }))
    let more = false
    try {
      for (let n = 0; n < batch; n++) {
        const url = subagentRequestUrl(deps.sessionId, deps.pane, deps.agent, gen, rev, older && n === 0, deps.cli)
        const r = await deps.fetchPage(url, ctl.signal)
        if (stopped || ctl.signal.aborted) return
        if (r.reset || r.gen !== gen) byseq = new Map()
        if (r.entries.length) grewAt = now()
        for (const e of r.entries) byseq.set(e.seq, e)
        gen = r.gen
        rev = r.rev
        more = !!r.more
        const entries = [...byseq.values()].sort((x, y) => x.seq - y.seq)
        const running = r.running ?? []
        const peers = r.peers
        const permissionRequests = r.permission_requests?.length
          ? r.permission_requests
          : r.permission_request
            ? [r.permission_request]
            : undefined
        const hasOlder = !!r.older
        const olderCut = !!r.older_cut
        const grew = grewAt
        deps.onState(() => ({ entries, running, peers, permissionRequests, older: hasOlder, olderCut, loading: false, failed: false, grewAt: grew }))
        if (!more || deps.hidden() || !deps.active()) break
      }
    } catch {
      if (!stopped && !ctl.signal.aborted) deps.onState((s) => ({ ...s, loading: false, failed: true }))
      more = false
    } finally {
      if (curCtl === ctl) curCtl = null
      if (!stopped && !ctl.signal.aborted) {
        clearPendingTimer()
        const goesOn = shouldContinueSubPoll(deps.live(), deps.nested, grewAt, now(), growingMs)
        const wait = again || more ? 0 : goesOn ? everyMs : -1
        if (wait >= 0) {
          timer = setTimer(() => {
            timer = undefined
            if (!stopped && !deps.hidden() && deps.active()) void run(false)
          }, wait)
        }
      }
    }
  }

  const stop = () => {
    stopped = true
    again = false
    curCtl?.abort()
    curCtl = null
    clearPendingTimer()
  }

  return { run, stop }
}

// resolveSubPeers chooses which peer lookup map a subagent panel may use so
// completed subagents never keep showing links from a frozen historical poll:
//   - While the subagent is still polling (`going && !subFailed`), merge its
//     live `subPeers` with the parent conversation's latest live `parentPeers`
//     (parent wins on shared keys when parent is healthy).
//   - Once the subagent stops polling (`!going` or `subFailed`), discard the
//     subagent's frozen `subPeers` snapshot and ONLY follow the parent's latest
//     live `parentPeers` (or `undefined` when the parent is offline/failing).
export function resolveSubPeers<P>(opts: {
  going: boolean
  subFailed?: boolean
  subPeers?: Record<string, P>
  parentPeers?: Record<string, P>
  parentOkAt: number
  parentFailing: boolean
}): Record<string, P> | undefined {
  const liveParent = !opts.parentFailing && opts.parentOkAt > 0 ? opts.parentPeers : undefined
  if (!opts.going || opts.subFailed) {
    return liveParent
  }
  if (!opts.subPeers) return liveParent
  if (!liveParent) return opts.subPeers
  return { ...opts.subPeers, ...liveParent }
}

// convoLastUserMs returns the unix-ms timestamp of the latest non-mid, non-gone
// user message in the conversation (matching the conversation header's timer).
export function convoLastUserMs(entries: readonly EntryLike[]): number | undefined {
  for (let i = entries.length - 1; i >= 0; i--) {
    const e = entries[i]
    if (e.role === 'user' && !e.mid && !e.gone && e.ts) {
      const t = Date.parse(e.ts)
      if (Number.isFinite(t) && t > 0) return t
    }
  }
  return undefined
}

// stampAgeMs computes a non-negative age in ms for sidebar timestamps.
// AgentList's `now` ticks every 30s and server clocks can sit a few seconds
// ahead of the browser, so a recent `since` within maxFutureSkewMs clamps to 0
// ("now") instead of rendering blank; bogus far-future timestamps still return null.
export function stampAgeMs(since: number | undefined, now: number, maxFutureSkewMs = 60_000): number | null {
  if (!since || since <= 0) return null
  const age = now - since
  if (age < -maxFutureSkewMs) return null
  return Math.max(0, age)
}

// Single source of truth for an agent's display status and visual mark across
// the sidebar, top agent tabs, conversation header bar, command palette, and
// global counters. Priority (high -> low):
//   1. blocked (waiting for user)
//   2. failed (unseen error stop)
//   3. done (unseen result, with running background work as secondary info)
//   4. working (active foreground turn)
//   5. bg (background tasks running, only once the turn result has been seen)
//   6. idle
// Stale background work (> BG_STALE) preserves its existing behavior.
export type AgentStatusMark = '' | 'blocked' | 'working' | 'done' | 'failed' | 'bg' | 'stale'
export type AgentPrimaryStatus = 'blocked' | 'failed' | 'done' | 'working' | 'bg' | 'stale' | 'idle' | 'unknown'

export interface AgentMarkInput {
  status?: string
  bg?: 'running' | 'stale' | 'checking'
  cmds?: boolean | { n?: number }
  failed?: string | boolean
  lost?: boolean
  reconnecting?: boolean
  bgOverflow?: number
  /** Its background tasks: an agent CLI or live command among them counts as background work. */
  tasks?: readonly { kind: string; agent?: string; live?: boolean }[]
}

export interface AgentDisplayStatus {
  primary: AgentPrimaryStatus
  mark: AgentStatusMark
  hasBg: boolean
  bgStale: boolean
}

const BG_LOG_OUTPUT_TAG = /<output>([\s\S]*?)<\/output>/
const BG_LOG_OUTPUT_MAX = 16 * 1024
const MAX_REDIRECT_FILES = 8

const IGNORED_REDIRECT_PATHS = new Set(['/dev/null', '/dev/stdout', '/dev/stderr', '/dev/stdin', '/dev/tty'])
// Strict allowlist for redirect extraction: reject multiline commands, here-docs
// / input redirects (<), quotes, backticks, variables ($), tilde (~), globs,
// subshells/groups, semicolons, backslashes, comments, and logical OR (||).
const FORBIDDEN_REDIRECT_SYNTAX = /[\r\n'"`$~*?[\]{}();\\<#]|\|\|/
const PLAIN_REDIRECT_TOKEN = /^[A-Za-z0-9._/-]+$/

function normalizePosixPath(p: string): string {
  const isHome = p === '~' || p.startsWith('~/')
  const isAbs = p.startsWith('/')
  const body = isHome ? p.slice(2) : isAbs ? p.slice(1) : p
  const segs: string[] = []
  for (const s of body.split('/')) {
    if (!s || s === '.') continue
    if (s === '..') {
      if (segs.length && segs[segs.length - 1] !== '..') segs.pop()
      else if (!isAbs && !isHome) segs.push('..')
    } else {
      segs.push(s)
    }
  }
  if (isHome) return segs.length ? '~/' + segs.join('/') : '~'
  if (isAbs) return '/' + segs.join('/')
  return segs.join('/')
}

function resolveAgainstDir(raw: string, baseDir: string | undefined): string | null {
  if (raw.startsWith('/')) return normalizePosixPath(raw)
  if (!baseDir) return null
  const base = baseDir.trim()
  if (!base || (!base.startsWith('/') && base !== '~' && !base.startsWith('~/'))) return null
  return normalizePosixPath(base.replace(/\/+$/, '') + '/' + raw)
}

function isIgnoredRedirectPath(p: string): boolean {
  return IGNORED_REDIRECT_PATHS.has(p) || p.startsWith('/dev/fd/')
}

function isPlainPathToken(tok: string): boolean {
  if (!tok || !PLAIN_REDIRECT_TOKEN.test(tok)) return false
  if (tok.startsWith('-') || tok.endsWith('/')) return false
  if (/^\d+$/.test(tok)) return false
  return true
}

function toRedirectFile(raw: string, baseDir: string | undefined): RedirectFile | null {
  if (!isPlainPathToken(raw) || isIgnoredRedirectPath(raw)) return null
  const resolved = resolveAgainstDir(raw, baseDir)
  if (!resolved) return null
  const slash = resolved.lastIndexOf('/')
  const name = slash >= 0 ? resolved.slice(slash + 1) : resolved
  if (!name || name === '.' || name === '..') return null
  const display = !raw.startsWith('/') ? raw : resolved.replace(/^\/(?:home|Users)\/[^/]+(?=\/|$)|^\/root(?=\/|$)/, '~')
  return { name, path: resolved, display }
}

// extractRedirectFiles strictly lists redirected output files ONLY when the
// entire command is complete (not truncated) and matches the simple, certain
// form: optional single `cd <plain-path> &&` + one command ending in
// `> <file>`, `>> <file>`, `2>&1`, or `| tee [-a] <file>` where every path
// is a plain token ([A-Za-z0-9._/-]+). Any shell metacharacters, here-docs,
// quotes, variables, globs, subshells, loops, pipelines, or ambiguity returns [].
export function extractRedirectFiles(
  cmd: string | undefined,
  sessionCwd?: string,
  opts?: { complete?: boolean },
): RedirectFile[] {
  if (opts?.complete === false || !cmd) return []
  const trimmed = cmd.replace(/^[ \t]+|[ \t]+$/g, '')
  if (!trimmed || FORBIDDEN_REDIRECT_SYNTAX.test(trimmed)) return []

  let baseDir = sessionCwd?.trim() ? normalizePosixPath(sessionCwd.trim()) : undefined
  if (baseDir && !baseDir.startsWith('/') && baseDir !== '~' && !baseDir.startsWith('~/')) baseDir = undefined

  let body = trimmed
  if (/^cd[ \t]/.test(body)) {
    const cdMatch = /^cd[ \t]+([^ \t&|>]+)[ \t]+&&[ \t]+(.+)$/.exec(body)
    if (!cdMatch) return []
    const dir = cdMatch[1]
    if (!isPlainPathToken(dir)) return []
    const nextDir = resolveAgainstDir(dir, baseDir)
    if (!nextDir) return []
    baseDir = nextDir
    body = cdMatch[2].trim()
  }

  // Only one optional leading `cd <dir> &&` is allowed; reject any remaining &&.
  if (!body || body.includes('&&') || /^cd(?:[ \t]|$)/.test(body)) return []

  if (body.includes('|')) {
    const parts = body.split('|')
    if (parts.length !== 2) return []
    const left = parts[0].trim().replace(/[ \t]+2>&1$/, '').trim()
    const right = parts[1].trim()
    if (!left || /[>&|]/.test(left)) return []
    const teeMatch = /^tee(?:[ \t]+-a)?[ \t]+([A-Za-z0-9._/-]+)(?:[ \t]+2>&1)?$/.exec(right)
    if (!teeMatch) return []
    const raw = teeMatch[1]
    if (isIgnoredRedirectPath(raw)) return []
    const f = toRedirectFile(raw, baseDir)
    return f ? [f] : []
  }

  let rest = body
  const rawTargets: string[] = []
  while (rest) {
    const fdDup = /(?:^|[ \t]+)2>&1$/.exec(rest)
    if (fdDup) {
      rest = rest.slice(0, fdDup.index).trimEnd()
      continue
    }
    const redir = /(?:^|[ \t]+)(?:[12]?>>|[12]?>)[ \t]*([A-Za-z0-9._/-]+)$/.exec(rest)
    if (redir) {
      const target = redir[1]
      if (!isPlainPathToken(target)) return []
      if (!isIgnoredRedirectPath(target)) rawTargets.push(target)
      rest = rest.slice(0, redir.index).trimEnd()
      continue
    }
    break
  }

  if (!rest || /[>&|]/.test(rest) || rawTargets.length === 0) return []

  rawTargets.reverse()
  const seen = new Set<string>()
  const out: RedirectFile[] = []
  for (const raw of rawTargets) {
    if (out.length >= MAX_REDIRECT_FILES) break
    const f = toRedirectFile(raw, baseDir)
    if (!f) return []
    if (seen.has(f.path)) continue
    seen.add(f.path)
    out.push(f)
  }
  return out
}

function trimTail(text: string, max: number): { text: string; cut: boolean } {
  if (text.length <= max) return { text, cut: false }
  let from = text.length - max
  const nl = text.indexOf('\n', from)
  if (nl >= from && nl - from < max / 2 && nl + 1 < text.length) from = nl + 1
  return { text: text.slice(from), cut: true }
}

function stripBgOutputTags(raw: string): string {
  const tagged = BG_LOG_OUTPUT_TAG.exec(raw)
  if (tagged) return tagged[1].trim()
  let s = raw
  const openIdx = s.indexOf('<output>')
  if (openIdx >= 0) s = s.slice(openIdx + '<output>'.length)
  const closeIdx = s.lastIndexOf('</output>')
  if (closeIdx >= 0) s = s.slice(0, closeIdx)
  s = s.replace(/<\/?(?:output|retrieval_status|task_id|status|task_type|exit_code)>/g, '')
  return s.trim()
}

type BgOut = { text: string; cut: boolean }

function isFullerSameOutput(fuller: BgOut, shorter: BgOut): boolean {
  if (fuller.text === shorter.text) return !fuller.cut || shorter.cut
  return shorter.cut && fuller.text.length > shorter.text.length && fuller.text.endsWith(shorter.text)
}

function preferNewerComplete(newer: BgOut | null, older: BgOut | null): BgOut | null {
  if (!newer) return older
  if (!older) return newer
  if (newer.cut && !older.cut) return older
  if (isFullerSameOutput(older, newer)) return older
  return newer
}

// findBgCmdLogOutput searches ALL already-loaded BashOutput/TaskOutput results
// for taskId and picks the newest complete (untruncated) output; if every
// recorded result is truncated, returns the longest one (ties prefer newer).
export function findBgCmdLogOutput(
  entries: readonly LogEntryLike[] | undefined,
  taskId: string | undefined,
): { text: string; cut: boolean } | null {
  const id = (taskId ?? '').trim()
  if (!id || !entries?.length) return null
  let bestCut: { text: string; cut: boolean } | null = null
  for (let i = entries.length - 1; i >= 0; i--) {
    const e = entries[i]
    if (e.gone) continue
    for (let j = e.parts.length - 1; j >= 0; j--) {
      const p = e.parts[j]
      if (p.kind !== 'tool' || !p.tool || p.tool.error) continue
      const t = p.tool
      if (t.name !== 'BashOutput' && t.name !== 'TaskOutput') continue
      if ((t.detail ?? '').trim() !== id) continue
      const raw = t.result_tail || t.result || ''
      const cleaned = stripBgOutputTags(raw)
      if (!cleaned) continue
      const trimmed = trimTail(cleaned, BG_LOG_OUTPUT_MAX)
      const cut = !!t.truncated || !!t.result_tail || trimmed.cut
      const cand = { text: trimmed.text, cut }
      if (!cut) return cand
      if (!bestCut || cand.text.length > bestCut.text.length) bestCut = cand
    }
  }
  return bestCut
}

// findBgCmdExitInfo looks up the ended background command's exit status, exit
// code, and elapsed duration from already-loaded conversation entries.
export function findBgCmdExitInfo(
  entries: readonly LogEntryLike[] | undefined,
  taskId: string | undefined,
  what?: string,
  cmd?: string,
  startTs?: string,
): BgCmdExitInfo | null {
  if (!entries?.length) return null
  const id = (taskId ?? '').trim()
  const startMs = startTs ? Date.parse(startTs) : NaN
  const durationOf = (endTs?: string): number | undefined => {
    const endMs = endTs ? Date.parse(endTs) : NaN
    if (!Number.isFinite(startMs) || !Number.isFinite(endMs) || endMs < startMs) return undefined
    return endMs - startMs
  }
  for (let i = entries.length - 1; i >= 0; i--) {
    const e = entries[i]
    if (e.gone) continue
    for (let j = e.parts.length - 1; j >= 0; j--) {
      const p = e.parts[j]
      if (p.kind === 'event' && p.event?.kind === 'task' && (p.event.task === 'cmd' || p.event.task === 'monitor')) {
        const ev = p.event
        if (ev.status !== 'done' && ev.status !== 'failed' && ev.status !== 'stopped') continue
        const byId = !!id && !!ev.task_id && ev.task_id === id
        const byText = !ev.task_id && !!ev.text && ((!!what && ev.text === what) || (!!cmd && ev.text === cmd))
        if (!byId && !byText) continue
        return {
          status: ev.status,
          code: ev.code,
          endedAt: e.ts,
          durationMs: durationOf(e.ts),
        }
      }
      if (p.kind === 'tool' && p.tool && id && p.tool.id === id && p.tool.done) {
        return {
          status: p.tool.error ? 'failed' : 'done',
          endedAt: e.ts,
          durationMs: durationOf(e.ts),
        }
      }
    }
  }
  return null
}

// resolveBgCmdPanel merges the opened background command snapshot with live
// convo.running, hostCmds, agentTasks, and already-loaded conversation entries
// so the read-only command panel always shows the richest available data
// (full command, start time, working directory, running/ended state, exit info,
// recent log output, and any detected redirected output files).
export function resolveBgCmdPanel(opts: {
  bgCmd: RunningTaskLike
  running?: readonly RunningTaskLike[]
  endedCmds?: readonly EndedCmdLike[]
  hostCmds?: RowCmds
  agentTasks?: readonly RowTask[]
  entries?: readonly LogEntryLike[]
  sessionCwd?: string
}): {
  item: RunningTaskLike
  gone: boolean
  logOut: { text: string; cut: boolean } | null
  exitInfo: BgCmdExitInfo | null
  cwd?: string
  redirectFiles: RedirectFile[]
} {
  const { bgCmd, running, endedCmds, hostCmds, agentTasks, entries, sessionCwd } = opts
  const bgIdent = runningCmdIdentity(bgCmd)
  const liveRun =
    running?.find((x) => x.kind === 'cmd' && x.id === bgCmd.id) ??
    running?.find((x) => x.kind === 'cmd' && sameBgCmd(runningCmdIdentity(x), bgIdent))
  const endedHit =
    !liveRun
      ? endedCmds?.find((x) => x.id === bgCmd.id) ??
        endedCmds?.find((x) => isHostCmdSupersededByEnded(bgIdent, endedCmdIdentity(x)))
      : undefined
  const hostHit = hostCmds?.list.find((c) => c.task === (liveRun?.id ?? bgCmd.id)) ?? hostCmds?.list.find((c) => c.task === bgCmd.id)
  const taskHit = agentTasks?.find((x) => x.kind === 'cmd' && (x.id === (liveRun?.id ?? endedHit?.id ?? bgCmd.id) || x.id === bgCmd.id))

  const id = liveRun?.id ?? endedHit?.id ?? bgCmd.id
  const what = liveRun?.what || endedHit?.what || bgCmd.what || hostHit?.desc || hostHit?.title || ''

  let cmd: string | undefined
  let cmdComplete = false
  let cmdCut: boolean | undefined
  let fromHost = false
  if (liveRun?.cmd) {
    cmd = liveRun.cmd
    cmdCut = liveRun.cmd_cut
    cmdComplete = !liveRun.cmd_cut
  } else if (endedHit?.cmd) {
    cmd = endedHit.cmd
    cmdCut = endedHit.cmd_cut
    cmdComplete = !endedHit.cmd_cut
  } else if (bgCmd.cmd) {
    cmd = bgCmd.cmd
    cmdCut = bgCmd.cmd_cut
    const fromHostOnly = !!bgCmd.fromHost || (!!hostHit && normCmd(bgCmd.cmd) === normCmd(hostHit.title))
    fromHost = fromHostOnly
    cmdComplete = !bgCmd.cmd_cut && !isSyntheticHostCmd(bgCmd.id) && !fromHostOnly
  } else if (hostHit?.title) {
    cmd = hostHit.title
    cmdCut = isHostTitleCut(hostHit.title) || undefined
    fromHost = true
    cmdComplete = false
  }

  const cwd = liveRun?.cwd || endedHit?.cwd || bgCmd.cwd || taskHit?.cwd || sessionCwd || undefined
  const out = liveRun?.out || endedHit?.out || bgCmd.out || hostHit?.out || taskHit?.out || undefined
  const ts =
    liveRun?.ts ||
    endedHit?.ts ||
    bgCmd.ts ||
    (hostHit?.since ? new Date(hostHit.since).toISOString() : undefined) ||
    (taskHit?.since ? new Date(taskHit.since).toISOString() : undefined)
  const note = liveRun?.note || bgCmd.note || undefined

  // Unified "newest & most complete" output rule:
  // - While live, liveRun.output carries the parser's latest 16 KiB structured
  //   stdout/stderr from every BashOutput/TaskOutput (never "ok", never 4 KiB
  //   result_tail), so it takes precedence unless entryOut is complete while
  //   liveRun is truncated/absent.
  // - Once ended, entryOut beats a stale snapshot ONLY when it does not
  //   downgrade a complete (or fuller tail) output to a truncated result_tail.
  const entryOut = findBgCmdLogOutput(entries, id)
  const liveOut: BgOut | null = liveRun?.output ? { text: liveRun.output, cut: !!liveRun.output_cut } : null
  const snapOut: BgOut | null = bgCmd.output ? { text: bgCmd.output, cut: !!bgCmd.output_cut } : null
  const bestLogOut = liveOut ? preferNewerComplete(liveOut, entryOut) : entryOut
  const logOut = preferNewerComplete(bestLogOut, snapOut)

  const gone = !liveRun && (!!endedHit || (!hostHit && !(taskHit && taskHit.live !== false)))
  let exitInfo: BgCmdExitInfo | null = null
  if (gone) {
    const entryExit = findBgCmdExitInfo(entries, id, what, cmd, ts)
    const calcDuration = (endTs?: string): number | undefined => {
      const startMs = ts ? Date.parse(ts) : NaN
      const endMs = endTs ? Date.parse(endTs) : NaN
      if (!Number.isFinite(startMs) || !Number.isFinite(endMs) || endMs < startMs) return undefined
      return endMs - startMs
    }
    if (entryExit) {
      const endedAt = entryExit.endedAt || endedHit?.ended_at
      exitInfo = {
        status: entryExit.status,
        code: entryExit.code ?? endedHit?.code,
        endedAt,
        durationMs: entryExit.durationMs ?? calcDuration(endedAt),
      }
    } else if (endedHit) {
      const endedAt = endedHit.ended_at
      exitInfo = {
        status: endedHit.status ?? 'done',
        code: endedHit.code,
        endedAt,
        durationMs: calcDuration(endedAt),
      }
    } else if (taskHit && taskHit.live === false && taskHit.status) {
      const endedAt = taskHit.endedAt ? new Date(taskHit.endedAt).toISOString() : undefined
      exitInfo = {
        status: taskHit.status,
        code: taskHit.code,
        endedAt,
        durationMs: calcDuration(endedAt),
      }
    }
  }

  const redirectFiles = extractRedirectFiles(cmd, cwd, { complete: cmdComplete })

  return {
    item: {
      ...bgCmd,
      ...(liveRun ?? {}),
      id,
      kind: 'cmd',
      what,
      cmd,
      cmd_cut: cmdCut,
      fromHost: fromHost || undefined,
      cwd,
      out,
      ts,
      note,
      output: logOut?.text,
      output_cut: logOut?.cut,
    },
    gone,
    logOut,
    exitInfo,
    cwd,
    redirectFiles,
  }
}

export function resolveAgentDisplayStatus(input: AgentMarkInput): AgentDisplayStatus {
  if (input.lost || input.reconnecting) {
    return { primary: 'unknown', mark: '', hasBg: false, bgStale: false }
  }
  const st = input.status ?? ''
  const hasCmds = typeof input.cmds === 'boolean' ? input.cmds : !!(input.cmds && (input.cmds.n === undefined || input.cmds.n > 0))
  const hasLiveBgCli = !!input.tasks?.some((x) => x.kind === 'agent' && !!x.agent && x.live !== false)
  const hasLiveCmdTask = !!input.tasks?.some((x) => x.kind === 'cmd' && x.live !== false)
  const hasBg = input.bg === 'running' || hasCmds || hasLiveBgCli || hasLiveCmdTask || (input.bgOverflow ?? 0) > 0
  const bgStale = input.bg === 'stale'

  // 1. Blocked (waiting for user) always takes precedence.
  if (st === 'blocked') {
    return { primary: 'blocked', mark: 'blocked', hasBg, bgStale }
  }
  // 2. Failed (unseen error stop; stale bg preserves existing stale handling).
  if (st === 'done' && !bgStale && input.failed) {
    return { primary: 'failed', mark: 'failed', hasBg, bgStale: false }
  }
  // Stale background work (> BG_STALE) preserves existing unacked/acked behavior.
  if (bgStale) {
    return { primary: 'stale', mark: 'stale', hasBg: false, bgStale: true }
  }
  // 3. Done (unseen result) beats working/background; running bg work is secondary.
  if (st === 'done') {
    return { primary: 'done', mark: 'done', hasBg, bgStale: false }
  }
  // 4. Working (active foreground turn) beats background-only status.
  if (st === 'working') {
    return { primary: 'working', mark: 'working', hasBg, bgStale: false }
  }
  // 5. Background running (only when the turn result has been seen, i.e. idle/unknown).
  if (hasBg) {
    return { primary: 'bg', mark: 'bg', hasBg: true, bgStale: false }
  }
  // 6. Idle.
  if (st === 'idle') {
    return { primary: 'idle', mark: '', hasBg: false, bgStale: false }
  }
  return { primary: 'unknown', mark: '', hasBg: false, bgStale: false }
}

export type UnreadDoneBgMode =
  | 'none'
  | 'subagent_waiting'
  | 'unread_done_with_bg_cmds'
  | 'read_bg_only'

export interface UnreadDoneBgState {
  mode: UnreadDoneBgMode
  /** True when the sidebar row should display the green unread completion dot. */
  showUnreadDoneDot: boolean
  /** Count shown in the background task badge (0 when no running bg tasks). */
  bgBadgeCount: number
  /** Running subagent count (native + CLI) awaiting parent wakeup/aggregation. */
  subagentCount: number
  /** Independent running background command count. */
  bgCmdCount: number
}

// Distinguishes:
//  - `subagent_waiting`: native/CLI subagents are running while the parent
//    awaits wakeup to aggregate results;
//  - `unread_done_with_bg_cmds`: the main turn already produced an unread final
//    reply (`status === 'done'`, not failed/stale) while only independent
//    background commands keep running -> show BOTH green unread dot AND bg count
//    badge;
//  - `read_bg_only`: the user opened/read the reply (`status === 'idle'`) while
//    background tasks continue -> green dot clears, bg count badge stays.
export function resolveUnreadDoneBgState(
  input: AgentMarkInput & {
    bgN?: number
    cmds?: { n?: number; list?: readonly { task?: string }[]; tasks?: readonly string[] }
    tasks?: readonly { kind: string; id?: string; agent?: string; task?: string; live?: boolean }[]
  },
): UnreadDoneBgState {
  const d = resolveAgentDisplayStatus(input)
  if (d.primary === 'unknown' || d.bgStale) {
    return { mode: 'none', showUnreadDoneDot: false, bgBadgeCount: 0, subagentCount: 0, bgCmdCount: 0 }
  }
  const counts = countBgWork({
    bgN: input.bg === 'running' ? Math.max(1, input.bgN ?? 0) : input.bgN,
    cmds: typeof input.cmds === 'object' ? input.cmds : undefined,
    tasks: input.tasks,
    bgOverflow: input.bgOverflow,
  })
  const hasSubagents = input.bg === 'running' || counts.agents > 0
  if (d.primary === 'done') {
    if (hasSubagents) {
      return {
        mode: 'subagent_waiting',
        showUnreadDoneDot: true,
        bgBadgeCount: counts.total,
        subagentCount: counts.agents,
        bgCmdCount: counts.cmds,
      }
    }
    if (counts.cmds > 0) {
      return {
        mode: 'unread_done_with_bg_cmds',
        showUnreadDoneDot: true,
        bgBadgeCount: counts.cmds,
        subagentCount: 0,
        bgCmdCount: counts.cmds,
      }
    }
    return { mode: 'none', showUnreadDoneDot: true, bgBadgeCount: 0, subagentCount: 0, bgCmdCount: 0 }
  }
  if (d.primary === 'bg' && counts.total > 0) {
    return {
      mode: 'read_bg_only',
      showUnreadDoneDot: false,
      bgBadgeCount: counts.total,
      subagentCount: counts.agents,
      bgCmdCount: counts.cmds,
    }
  }
  return {
    mode: hasSubagents ? 'subagent_waiting' : 'none',
    showUnreadDoneDot: false,
    bgBadgeCount: counts.total,
    subagentCount: counts.agents,
    bgCmdCount: counts.cmds,
  }
}

export function agentStatusMark(input: AgentMarkInput): AgentStatusMark {
  return resolveAgentDisplayStatus(input).mark
}

export function countBgWork(input: {
  bgN?: number
  cmds?: { n?: number; list?: readonly { task?: string }[]; tasks?: readonly string[] }
  tasks?: readonly { kind: string; id?: string; agent?: string; task?: string; live?: boolean }[]
  bgOverflow?: number
}): { agents: number; cmds: number; total: number } {
  const promotedTasks = promotedTaskIdsOf(input.tasks)
  let liveAgents = 0
  let liveCmds = 0
  for (const x of input.tasks ?? []) {
    if (x.live === false) continue
    if (x.kind === 'agent') liveAgents++
    else if (x.kind === 'cmd') {
      if (x.id && promotedTasks.has(x.id)) continue
      liveCmds++
    }
  }
  const agents = Math.max(liveAgents, Math.max(0, input.bgN ?? 0))
  const cmdsFromTasks = liveCmds + Math.max(0, input.bgOverflow ?? 0)
  let rawCmdN = Math.max(0, input.cmds?.n ?? 0)
  if (rawCmdN > 0 && promotedTasks.size > 0 && (input.cmds?.list?.length || input.cmds?.tasks?.length)) {
    const seenPromoted = new Set<string>()
    for (const c of input.cmds?.list ?? []) {
      if (c.task && promotedTasks.has(c.task)) seenPromoted.add(c.task)
    }
    for (const id of input.cmds?.tasks ?? []) {
      if (id && promotedTasks.has(id)) seenPromoted.add(id)
    }
    rawCmdN = Math.max(0, rawCmdN - seenPromoted.size)
  }
  const cmds = Math.max(cmdsFromTasks, rawCmdN)
  return { agents, cmds, total: agents + cmds }
}

export function formatBgRunningNote(
  counts: { agents?: number; cmds?: number; total?: number },
  tr: (key: I18nKey, params?: Record<string, string | number>) => string,
  fallbackKey: I18nKey = 'convo.status.bg',
): string {
  const agents = Math.max(0, counts.agents ?? 0)
  const cmds = Math.max(0, counts.cmds ?? 0)
  if (agents > 0 && cmds > 0) {
    return tr('convo.bgRunningMixed', {
      agents: agents === 1 ? tr('convo.bgSubagentCountOne') : tr('convo.bgSubagentCount', { n: agents }),
      cmds: cmds === 1 ? tr('convo.bgCmdCountOne') : tr('convo.bgCmdCount', { n: cmds }),
    })
  }
  if (agents > 0) return tr(agents === 1 ? 'convo.bgRunningAgents1' : 'convo.bgRunningAgents', { n: agents })
  if (cmds > 0) return tr(cmds === 1 ? 'convo.bgRunningCmds1' : 'convo.bgRunningCmds', { n: cmds })
  const total = Math.max(0, counts.total ?? 0)
  if (total > 0) return tr(total === 1 ? 'convo.bg1' : 'convo.bg', { n: total })
  return tr(fallbackKey)
}

// Reports whether the composer-above running strip (`RunningWork`) is mounted
// and visible for the current conversation. Shared between the dock rendering
// and the header badge coverage check so both use a single source of truth.
export function shouldShowRunningStrip(opts: {
  termShown: boolean
  convoStatus: string
  runningCount: number
}): boolean {
  return !opts.termShown && opts.convoStatus === 'ready' && opts.runningCount > 0
}

// Reconciles a background-task summary with the conversation's promoted CLI
// subagents (`runningItems`) using the same promotion rule as
// `conversationRunningItems`: any live plain command whose task ID was upgraded
// to a CLI subagent is replaced by (or deduplicated against) that promoted CLI
// subagent so header badge counts, SessionCard, phone background sheet, and
// running-strip coverage all agree on a single promoted representation.
export function reconcileBgSummaryWithRunning(
  bgSummary: AgentBgTasks,
  runningItems: readonly RunningTaskLike[],
): AgentBgTasks {
  if (bgSummary.live.length === 0) return bgSummary
  const promotedByTask = new Map<string, RowTask[]>()
  const addPromoted = (taskId: string, item: RowTask) => {
    const list = promotedByTask.get(taskId) ?? []
    if (!list.some((x) => x.id === item.id)) list.push(item)
    promotedByTask.set(taskId, list)
  }
  for (const x of bgSummary.live) {
    if (x.live !== false && x.kind === 'agent' && x.agent && x.task) {
      addPromoted(x.task, x)
    }
  }
  for (const r of runningItems) {
    if (r.kind === 'agent' && r.agent && r.task && r.id) {
      addPromoted(r.task, {
        kind: 'agent',
        id: r.id,
        name: r.what || r.cmd || '',
        cmd: r.cmd || undefined,
        since: parseBgStartMs(r.ts),
        out: r.out || undefined,
        live: true,
        agent: r.agent,
        task: r.task,
      })
    }
  }
  if (promotedByTask.size === 0) return bgSummary

  const existingAgentIds = new Set<string>()
  for (const x of bgSummary.live) {
    if (x.kind === 'agent' && x.id) existingAgentIds.add(x.id)
  }

  let changed = false
  const seenAgentIds = new Set<string>()
  const nextLive: RowTask[] = []
  for (const x of bgSummary.live) {
    if (x.kind === 'agent') {
      if (x.id && seenAgentIds.has(x.id)) {
        changed = true
        continue
      }
      if (x.id) seenAgentIds.add(x.id)
      nextLive.push(x)
      continue
    }
    if (x.kind === 'cmd' && x.id) {
      const promoted = promotedByTask.get(x.id)
      if (promoted && promoted.length > 0) {
        changed = true
        for (const p of promoted) {
          if (existingAgentIds.has(p.id) || seenAgentIds.has(p.id)) continue
          seenAgentIds.add(p.id)
          nextLive.push({
            ...p,
            name: x.name || p.name || x.cmd || '',
            cmd: x.cmd || p.cmd,
            since: x.since ?? p.since,
            out: x.out || p.out,
            live: true,
            task: x.id,
          })
        }
        continue
      }
    }
    nextLive.push(x)
  }
  if (!changed) return bgSummary
  const countDelta = Math.max(0, bgSummary.count - bgSummary.live.length)
  const nextTasks = nextLive.length + bgSummary.ended.length > 0 ? [...nextLive, ...bgSummary.ended] : undefined
  return {
    tasks: nextTasks,
    live: nextLive,
    ended: bgSummary.ended,
    overflowCount: bgSummary.overflowCount,
    count: nextLive.length + countDelta,
  }
}

export type HeaderBgBadgeMode = 'none' | 'live' | 'ended'

export interface HeaderBgBadgeState {
  mode: HeaderBgBadgeMode
  /** Number shown on the badge: uncovered live count when mode==='live', ended count when mode==='ended', 0 when mode==='none'. */
  count: number
  /** Running items (plus overflow) NOT covered by the visible composer-above running strip. */
  uncoveredLiveCount: number
  /** Ended inspectable items in bgSummary.ended. */
  endedCount: number
  /** True when the running strip is visible and covers ALL live items (with 0 overflow), regardless of ended items. */
  allLiveCoveredByStrip: boolean
}

// Single source of truth for how many live background items (plus overflow) are
// NOT covered by the visible composer-above running strip (`runningItems`).
//
// - When the running strip is hidden (e.g. terminal view or session not ready),
//   every live item (and overflow) counts as uncovered.
// - When the running strip is visible, ANY live item in `bgSummary.live` — whether
//   a subagent (`kind === 'agent'`) or a plain background command (`kind === 'cmd'`)
//   — is covered if it is already listed in `runningItems`, matching by:
//   1. stable ID (`id` or promoted original command `task` ID); OR
//   2. for host-scanned commands with synthetic IDs (`isSyntheticHostCmd`, e.g.
//      `env-<pid>`, `codex-<pid>`, `monitor-<pid>`, `agy-<pid>`, or `fromHost`),
//      the shared `sameBgCmd` identity check against an unmatched running item
//      (strict 1-to-1 matching so one strip item never masks two live items).
// - Items absent from `runningItems` and overflow items remain uncovered.
export function countUncoveredLiveBgItems(opts: {
  runningStripShown: boolean
  bgSummary: Pick<AgentBgTasks, 'live' | 'overflowCount'>
  runningItems: readonly Pick<RunningTaskLike, 'id' | 'kind' | 'agent' | 'task' | 'cmd' | 'cmd_cut' | 'fromHost' | 'ts'>[]
}): number {
  const overflow = Math.max(0, opts.bgSummary.overflowCount)
  if (!opts.runningStripShown || opts.runningItems.length === 0) {
    return opts.bgSummary.live.length + overflow
  }
  const stripAgentIdxById = new Map<string, number>()
  const stripCmdIdxById = new Map<string, number>()
  const stripPromotedIdxByTask = new Map<string, number>()
  for (let i = 0; i < opts.runningItems.length; i++) {
    const r = opts.runningItems[i]
    if (!r.id) continue
    if (r.kind === 'agent') {
      if (!stripAgentIdxById.has(r.id)) stripAgentIdxById.set(r.id, i)
      if (r.agent && r.task && !stripPromotedIdxByTask.has(r.task)) stripPromotedIdxByTask.set(r.task, i)
    } else if (r.kind === 'cmd') {
      if (!stripCmdIdxById.has(r.id)) stripCmdIdxById.set(r.id, i)
    }
  }
  const usedRunning = new Set<number>()
  const pendingCmds: RowTask[] = []
  let uncovered = 0
  // Pass 1: exact stable ID matches (self id and promoted original command task ID).
  for (const x of opts.bgSummary.live) {
    let hitIdx: number | undefined
    if (x.kind === 'agent') {
      if (x.id) hitIdx = stripAgentIdxById.get(x.id) ?? stripPromotedIdxByTask.get(x.id)
      if (hitIdx === undefined && x.agent && x.task) {
        hitIdx = stripPromotedIdxByTask.get(x.task) ?? stripAgentIdxById.get(x.task)
      }
      if (hitIdx !== undefined) usedRunning.add(hitIdx)
      else uncovered++
    } else if (x.kind === 'cmd') {
      if (x.id) hitIdx = stripPromotedIdxByTask.get(x.id) ?? stripCmdIdxById.get(x.id)
      if (hitIdx !== undefined) usedRunning.add(hitIdx)
      else pendingCmds.push(x)
    } else {
      uncovered++
    }
  }
  // Pass 2: match remaining host-scanned commands with synthetic IDs (env-/codex-/
  // monitor-/agy-N or fromHost) against unmatched runningItems via sameBgCmd (1-to-1).
  if (pendingCmds.length > 0) {
    const candidates: { idx: number; synthetic: boolean; ident: BgCmdIdentity }[] = []
    for (let i = 0; i < opts.runningItems.length; i++) {
      if (usedRunning.has(i)) continue
      const r = opts.runningItems[i]
      if (!r.id) continue
      if (r.kind !== 'cmd' && !(r.kind === 'agent' && r.agent)) continue
      candidates.push({
        idx: i,
        synthetic: !!r.fromHost || isSyntheticHostCmd(r.id) || (!!r.task && isSyntheticHostCmd(r.task)),
        ident: { id: r.id, cmd: r.cmd, cmdCut: isTaskCmdCut(r), sinceMs: parseBgStartMs(r.ts) },
      })
    }
    for (const x of pendingCmds) {
      const xSynthetic = !!x.fromHost || (!!x.id && isSyntheticHostCmd(x.id))
      const xIdent = taskCmdIdentity(x)
      const hit = candidates.find(
        (c) => !usedRunning.has(c.idx) && (xSynthetic || c.synthetic) && sameBgCmd(xIdent, c.ident),
      )
      if (hit) usedRunning.add(hit.idx)
      else uncovered++
    }
  }
  return uncovered + overflow
}

// Single source of truth for the conversation header's clickable background
// badge ("后台 N" / "已结束 N") so the header never duplicates items already
// shown in the composer-above running strip:
// 1. Live items: counts ONLY items (agents or commands) NOT covered by the
//    visible running strip (when the strip is hidden, all live items count as uncovered).
// 2. Ended inspectable items only (all live covered by strip, or 0 live):
//    switches to `mode: 'ended'` with `count = ended.length` (distinct muted
//    appearance without a running dot).
// 3. Both uncovered live items and ended items: `mode: 'live'` counting ONLY
//    uncovered live items (ended items are not added to the badge number, and
//    remain accessible in the opened background list).
// 4. Nothing uncovered and no ended items (or gated off by stop/loading/no convo):
//    `mode: 'none'`.
export function resolveHeaderBgBadge(opts: {
  runningStripShown: boolean
  bgSummary: Pick<AgentBgTasks, 'live' | 'ended' | 'overflowCount'>
  runningItems: readonly Pick<RunningTaskLike, 'id' | 'kind' | 'agent' | 'task' | 'cmd' | 'cmd_cut' | 'fromHost' | 'ts'>[]
  hasStopNote: boolean
  hasConvo: boolean
  convoStatus: string
}): HeaderBgBadgeState {
  const uncoveredLiveCount = countUncoveredLiveBgItems({
    runningStripShown: opts.runningStripShown,
    bgSummary: opts.bgSummary,
    runningItems: opts.runningItems,
  })
  const endedCount = opts.bgSummary.ended.length
  const allLiveCoveredByStrip =
    opts.runningStripShown && opts.bgSummary.live.length > 0 && uncoveredLiveCount === 0
  const allowed =
    !opts.hasStopNote &&
    opts.hasConvo &&
    (opts.convoStatus === 'ready' || opts.convoStatus === 'none')
  if (!allowed) {
    return { mode: 'none', count: 0, uncoveredLiveCount, endedCount, allLiveCoveredByStrip }
  }
  if (uncoveredLiveCount > 0) {
    return { mode: 'live', count: uncoveredLiveCount, uncoveredLiveCount, endedCount, allLiveCoveredByStrip }
  }
  if (endedCount > 0) {
    return { mode: 'ended', count: endedCount, uncoveredLiveCount, endedCount, allLiveCoveredByStrip }
  }
  return { mode: 'none', count: 0, uncoveredLiveCount, endedCount, allLiveCoveredByStrip }
}

// Reports whether every item represented by the header background badge
// (`bgSummary`: live items, ended inspectable items, and overflow) is already
// shown in the visible composer-above running strip (`RunningWork`), covering
// both subagents and plain background commands via `countUncoveredLiveBgItems`.
//
// Returns false whenever the strip is hidden (e.g. terminal view or session
// not ready), any overflow or ended inspectable item exists, or any live item
// in `bgSummary` is absent from `runningItems`.
export function isBgBadgeCoveredByRunningStrip(opts: {
  runningStripShown: boolean
  bgSummary: Pick<AgentBgTasks, 'live' | 'ended' | 'overflowCount'>
  runningItems: readonly Pick<RunningTaskLike, 'id' | 'kind' | 'agent' | 'task' | 'cmd' | 'cmd_cut' | 'fromHost' | 'ts'>[]
}): boolean {
  if (!opts.runningStripShown) return false
  if (opts.bgSummary.overflowCount > 0 || opts.bgSummary.ended.length > 0) return false
  if (opts.bgSummary.live.length === 0 || opts.runningItems.length === 0) return false
  return countUncoveredLiveBgItems(opts) === 0
}

// Single source of truth for whether the conversation header's clickable
// background-tasks badge ("后台 N" / "N in background") is shown. Both the
// header status logic and the badge rendering depend on this helper so text
// and pill never diverge. When `coveredByRunningStrip` is true, the badge is
// omitted because the visible running strip above the composer already shows
// all running subagents and background commands with their names, durations,
// and expandable detail actions.
export function shouldShowHeaderBgBadge(opts: {
  bgCount: number
  hasStopNote: boolean
  hasConvo: boolean
  convoStatus: string
  coveredByRunningStrip?: boolean
}): boolean {
  return (
    opts.bgCount > 0 &&
    !opts.hasStopNote &&
    opts.hasConvo &&
    (opts.convoStatus === 'ready' || opts.convoStatus === 'none') &&
    !opts.coveredByRunningStrip
  )
}

// When background work is already expressed by the header background badge or
// by the visible composer-above running strip (subagents and/or commands), omit
// the redundant header "Working in the background" status (and its dot/container).
// Read-failing notices, stop feedback notes, stale status ('stale'), and cases
// where neither the badge nor the strip covers background work keep header text visible.
export function shouldSuppressHeaderBgStatus(opts: {
  bgBadgeShown: boolean
  coveredByRunningStrip?: boolean
  barPrimary?: string
  failing: boolean
  hasStopNote: boolean
}): boolean {
  return (opts.bgBadgeShown || Boolean(opts.coveredByRunningStrip)) && !opts.failing && !opts.hasStopNote && opts.barPrimary === 'bg'
}

// Secondary background note appended to done/failed header status ("· N running").
// Suppressed whenever the header background badge or the visible running strip
// already expresses the background work so it is not repeated in text/tooltip.
export function shouldShowHeaderBgNote(opts: {
  bgBadgeShown: boolean
  coveredByRunningStrip?: boolean
  barPrimary?: string
  hasBg?: boolean
}): boolean {
  return !opts.bgBadgeShown && !opts.coveredByRunningStrip && Boolean(opts.hasBg) && (opts.barPrimary === 'done' || opts.barPrimary === 'failed')
}

export interface LiveTabMark {
  status: string
  mark: AgentStatusMark
  bgNote?: string
  active?: boolean
  herdrGen?: number
  round?: number
  session?: string
  rawStatus?: string
}

export interface LiveTabMarkRowInfo {
  herdrGen: number
  round?: number
  session?: string
  rawStatus?: string
  lost?: boolean
  reconnecting?: boolean
}

// Whether a live mark reported by an open AgentChat pane should take precedence
// over the latest summary row when rendering its tab:
// - Hidden/inactive panes never override a summary row (prevents stale unread
//   marks after switching tabs and marking seen or viewing in another window).
// - Any summary advance (newer herdrGen, round/session/rawStatus change, or
//   entering lost/reconnecting) immediately supersedes the cached live mark.
export function shouldUseLiveTabMark(
  live: LiveTabMark | null | undefined,
  row: LiveTabMarkRowInfo | null | undefined,
): boolean {
  if (!live || !live.active) return false
  if (!row) return true
  if (row.lost || row.reconnecting) return false
  if (live.herdrGen !== undefined && row.herdrGen > live.herdrGen) return false
  if (live.round !== undefined && row.round !== live.round) return false
  if (live.session !== undefined && row.session !== live.session) return false
  if (live.rawStatus !== undefined && row.rawStatus !== live.rawStatus) return false
  return true
}

export interface WorkingSinceBindLike {
  pane?: string
  pid?: number
  start?: number
  session?: string
  agent?: string
}

// Same bound agent process/session (ignoring volatile fields such as pane title
// so a mid-turn rename or late Codex session ID binding does not lose state).
export function sameSessionBind(a?: WorkingSinceBindLike, b?: WorkingSinceBindLike): boolean {
  return (
    !!a &&
    !!b &&
    a.pane === b.pane &&
    a.pid === b.pid &&
    a.start === b.start &&
    a.agent === b.agent &&
    (!a.session || !b.session || a.session === b.session)
  )
}

// Compute the active turn's start timestamp from the full retained log (not
// just a 40-entry tail). If the latest user entry has rotated out of the
// retained window while the same bound session continues, preserve the
// previously known turn start instead of falling back to `kept.at`.
export function resolveWorkingSince(
  allEntries: readonly EntryLike[],
  prev?: { bind?: WorkingSinceBindLike; workingSince?: number },
  nextBind?: WorkingSinceBindLike,
): number | undefined {
  const fromLog = convoLastUserMs(allEntries)
  if (fromLog !== undefined) return fromLog
  if (prev?.workingSince && sameSessionBind(prev.bind, nextBind)) return prev.workingSince
  return undefined
}

export interface HerdrSummaryFingerprintInput {
  paneId: string
  session?: string
  rawStatus: string
  lost?: boolean
  since?: number
  round?: number
  rawBg?: string
  bgN?: number
  bgSince?: number
  failed?: string
  interrupted?: boolean
  exited?: boolean
  exitAbnormal?: boolean
  waitKind?: string
  paneTitle: string // spinner-stripped paneTitle(a.title)
  label?: string
  threadTitle?: string
  bgCmds?: number
  bgCmdTasks?: readonly string[]
  bgCmdList?: readonly { task?: string; title?: string; desc?: string; since?: number; out?: string; agent_hint?: string }[]
  bgAgentList?: readonly { id?: string; what?: string; since?: number; agent?: string; task?: string; cmd?: string }[]
}

// Deterministic content fingerprint of every server-reported field of a herdr
// agent summary (excluding client-local derivations like `ackBg`-adjusted
// status/bg), including all displayed bg_cmd_list / bg_agent_list item
// attributes (since/title/desc/out, task/agent/cmd/what/id).
export function herdrSummaryFingerprint(input: HerdrSummaryFingerprintInput): string {
  return JSON.stringify([
    input.paneId,
    input.session ?? '',
    input.rawStatus,
    input.lost ? 1 : 0,
    input.since ?? 0,
    input.round ?? 0,
    input.rawBg ?? '',
    input.bgN ?? 0,
    input.bgSince ?? 0,
    input.failed ?? '',
    input.interrupted ? 1 : 0,
    input.exited ? 1 : 0,
    input.exitAbnormal ? 1 : 0,
    input.waitKind ?? '',
    input.paneTitle,
    input.label ?? '',
    input.threadTitle ?? '',
    input.bgCmds ?? 0,
    input.bgCmdTasks ? [...input.bgCmdTasks] : [],
    input.bgCmdList
      ? input.bgCmdList.map((c) => [c.task ?? '', c.title ?? '', c.desc ?? '', c.since ?? 0, c.out ?? '', c.agent_hint ?? ''])
      : [],
    input.bgAgentList
      ? input.bgAgentList.map((x) => [x.id ?? '', x.what ?? '', x.since ?? 0, x.agent ?? '', x.task ?? '', x.cmd ?? ''])
      : [],
  ])
}

// Monotonic per-session herdr summary generation tracker: every fingerprint
// change increments the generation counter by 1 so an A -> B -> A revert
// advances 1 -> 2 -> 3 and NEVER resurrects an invalidated cache snapshot.
export interface HerdrGenTracker {
  observe(key: string, fingerprint: string): number
  current(key: string): number
  clear(): void
}

export function createHerdrGenTracker(): HerdrGenTracker {
  const map = new Map<string, { fp: string; gen: number }>()
  return {
    observe(key: string, fingerprint: string): number {
      const prev = map.get(key)
      if (!prev) {
        map.set(key, { fp: fingerprint, gen: 1 })
        return 1
      }
      if (prev.fp === fingerprint) return prev.gen
      const nextGen = prev.gen + 1
      map.set(key, { fp: fingerprint, gen: nextGen })
      return nextGen
    },
    current(key: string): number {
      return map.get(key)?.gen ?? 0
    },
    clear() {
      map.clear()
    },
  }
}

// Whether a completed `/conversation` read may be committed to the sidebar
// cache: for herdr sessions, the summary generation at response arrival must
// still match the generation captured when the request was issued (never stamp
// an in-flight response with a newer generation). Non-herdr/tmux reads have no
// herdr generation (both undefined) and are always accepted.
export function shouldKeepReadForSidebar(genBefore?: number, genAfter?: number): boolean {
  if (genBefore === undefined && genAfter === undefined) return true
  return genBefore !== undefined && genBefore > 0 && genAfter === genBefore
}

// Compute the next `readAt` timestamp for a completed `/conversation` response.
// Cross-generation responses (`keepForSidebar === false`) or responses for
// another pane must never advance `readAt`. Same-pane, same-generation
// responses stamp arrival time (`now`) so a first read issued slightly before
// `visibleAt` / `freshSince` (e.g. when opening an already-done session) still
// confirms the read on arrival without waiting for another poll cycle.
export function nextConvoReadAt(opts: {
  prev: number
  now: number
  samePane: boolean
  keepForSidebar: boolean
}): number {
  if (!opts.samePane || !opts.keepForSidebar) return opts.prev
  return Math.max(opts.prev, opts.now)
}

// Whether the active conversation view has completed a fresh, same-generation
// read for the current visit/round and may mark the pane seen. Both 'ready'
// and 'none' responses require `readAt >= freshSince` so a cross-generation
// `available: false` response cannot mark a newer round seen before its own
// conversation check completes.
export function canMarkConvoSeen(opts: {
  status: 'loading' | 'ready' | 'none' | 'error'
  failing: boolean
  readAt: number
  freshSince: number
}): boolean {
  return (opts.status === 'ready' || opts.status === 'none') && !opts.failing && opts.readAt >= opts.freshSince
}

// How long a local `/rename` optimistic title stays protected from stale log
// reads before timing out if the CLI never writes the new title to the log.
export const OPTIMISTIC_RENAME_TTL_MS = 60_000

export interface PendingRenameTitle {
  title: string
  until: number
  /** Bound log session id when `/rename` was sent; changing sessions (e.g. `/clear`) drops it. */
  session?: string
}

// Resolve whether a conversation log title should be exposed in the cached
// summary:
// 1. While a local `/rename` optimistic title is pending (same bound log
//    session, within 60s, not yet echoed by the log), preserve the optimistic
//    title so an immediate stale log read never overwrites sidebar/tab titles,
//    unless herdr's pane title changed externally to a different name.
// 2. Otherwise, if herdr's pane title changed externally while the log's own
//    title stayed unchanged, treat that old log title as superseded until the
//    log records a different title.
export function resolveKeptLogTitle(opts: {
  rawTitle?: string
  paneTitle?: string
  session?: string
  now?: number
  pendingRename?: PendingRenameTitle
  prev?: { rawTitle?: string; paneTitle?: string; supersededTitle?: string }
}): { title?: string; supersededTitle?: string; pendingRename?: PendingRenameTitle } {
  const raw = opts.rawTitle || undefined
  const now = opts.now ?? Date.now()
  const sessionMismatch =
    !!opts.pendingRename?.session &&
    opts.session !== undefined &&
    opts.session !== opts.pendingRename.session
  const pending =
    opts.pendingRename &&
    opts.pendingRename.title &&
    !sessionMismatch &&
    now < opts.pendingRename.until
      ? opts.pendingRename
      : undefined
  if (pending) {
    if (raw === pending.title) {
      return { title: raw, supersededTitle: undefined, pendingRename: undefined }
    }
    const externallyRenamedElsewhere =
      opts.prev?.paneTitle !== undefined &&
      opts.paneTitle !== undefined &&
      opts.paneTitle !== opts.prev.paneTitle &&
      opts.paneTitle !== pending.title
    if (!externallyRenamedElsewhere) {
      return { title: pending.title, supersededTitle: undefined, pendingRename: pending }
    }
  }
  if (!raw) return { title: undefined, supersededTitle: undefined, pendingRename: undefined }
  const prev = opts.prev
  if (prev?.supersededTitle && raw === prev.supersededTitle) {
    return { title: undefined, supersededTitle: prev.supersededTitle, pendingRename: undefined }
  }
  if (
    prev &&
    prev.rawTitle === raw &&
    prev.paneTitle !== undefined &&
    opts.paneTitle !== undefined &&
    prev.paneTitle !== opts.paneTitle
  ) {
    return { title: undefined, supersededTitle: raw, pendingRename: undefined }
  }
  return { title: raw, supersededTitle: undefined, pendingRename: undefined }
}

export interface KeptConvoOverlayLike {
  herdrGen?: number
  available: boolean
  bind?: WorkingSinceBindLike
  agentStatus?: 'busy' | 'idle' | 'waiting'
  waitingFor?: string
  title?: string
  model?: string
  running?: RunningTaskLike[]
  endedCmds?: EndedCmdLike[]
  endedNativeAgents?: Record<string, number>
  workingSince?: number
  interrupted?: boolean
  exited?: boolean
  exitedAt?: number
  exitAbnormal?: boolean
  exitReason?: string
}

export interface HerdrKeptOverlayInput {
  herdr: {
    paneId: string
    session?: string
    lost?: boolean
    gen: number
  }
  kept?: KeptConvoOverlayLike
}

export interface HerdrKeptOverlayResult {
  usable: boolean
  convoLive: boolean
  convoAgent?: string
  convoStatus?: 'busy' | 'idle' | 'waiting'
  convoWaitingFor?: string
  convoWorkingSince?: number
  interrupted: boolean
  exited: boolean
  exitedAt?: number
  exitAbnormal?: boolean
  exitReason?: string
  convoRunning?: RunningTaskLike[]
  endedCmds?: EndedCmdLike[]
  endedNativeAgents?: Record<string, number>
  cachedTitle?: string
  cachedModel?: string
}

// Single unified monotonic-generation cache overlay for herdr rows (zero
// timestamp comparisons, irreversible invalidation):
// - A cached conversation snapshot is valid if and only if it matches the
//   pane/session AND its recorded `herdrGen` strictly equals the session's
//   current monotonic herdr generation (`herdr.gen`).
// - Whenever ANY sidebar-relevant field of the herdr summary changes, the
//   generation increments irreversibly (A -> B -> A yields 1 -> 2 -> 3),
//   invalidating all cache-derived fields atomically.
export function resolveHerdrKeptOverlay(input: HerdrKeptOverlayInput): HerdrKeptOverlayResult {
  const { herdr, kept } = input
  const samePane =
    !herdr.lost &&
    !!kept?.bind &&
    kept.bind.pane === herdr.paneId &&
    (!herdr.session || !kept.bind.session || kept.bind.session === herdr.session)
  const usable = samePane && !!kept?.herdrGen && herdr.gen > 0 && kept.herdrGen === herdr.gen
  if (!usable || !kept) {
    return {
      usable: false,
      convoLive: false,
      interrupted: false,
      exited: false,
    }
  }
  return {
    usable: true,
    convoLive: true,
    convoAgent: kept.bind?.agent,
    convoStatus: kept.agentStatus,
    convoWaitingFor: kept.waitingFor,
    convoWorkingSince: kept.workingSince,
    interrupted: !!kept.interrupted,
    exited: !!kept.exited,
    exitedAt: kept.exitedAt,
    exitAbnormal: kept.exitAbnormal,
    exitReason: kept.exitReason,
    convoRunning: kept.available ? kept.running : undefined,
    endedCmds: kept.endedCmds,
    endedNativeAgents: kept.endedNativeAgents,
    cachedTitle: kept.title || undefined,
    cachedModel: kept.model || undefined,
  }
}

// Live status reported directly by a currently mounted, active AgentChat pane.
// Feeds ONLY real-time working/waiting status and model into the matching
// sidebar row without relaxing resolveHerdrKeptOverlay's strict herdrGen check
// (so finished background tasks never resurrect across herdrGen bumps).
export interface ActivePaneLiveStatus {
  paneId: string
  session?: string
  pid?: number
  start?: number
  agent?: string
  agentStatus?: 'busy' | 'idle' | 'waiting'
  waitingFor?: string
  workingSince?: number
  model?: string
}

export interface AppliedActivePaneLiveStatus {
  convoLive: boolean
  convoAgent?: string
  convoStatus?: 'busy' | 'idle' | 'waiting'
  convoWaitingFor?: string
  convoWorkingSince?: number
  liveModel?: string
}

export function applyActivePaneLiveStatus(opts: {
  herdr: {
    paneId: string
    session?: string
    pid?: number
    start?: number
    lost?: boolean
    reconnecting?: boolean
  }
  overlay: HerdrKeptOverlayResult
  keptBind?: WorkingSinceBindLike
  live?: ActivePaneLiveStatus | null
}): AppliedActivePaneLiveStatus {
  const { herdr, overlay, keptBind, live } = opts
  const base: AppliedActivePaneLiveStatus = {
    convoLive: overlay.convoLive,
    convoAgent: overlay.convoAgent,
    convoStatus: overlay.convoStatus,
    convoWaitingFor: overlay.convoWaitingFor,
    convoWorkingSince: overlay.convoWorkingSince,
    liveModel: overlay.cachedModel,
  }
  if (herdr.lost || herdr.reconnecting || !live) return base
  if (!live.paneId || live.paneId !== herdr.paneId) return base
  // Strict session identity match: when herdr reports a session, live must
  // match it exactly (empty live.session is rejected when herdr.session is set).
  if (herdr.session) {
    if (!live.session || live.session !== herdr.session) return base
  }
  // Unconditionally enforce exact PID/start identity whenever both sides carry
  // non-zero PIDs — even when overlay.usable is false across herdr.gen changes.
  if (herdr.pid && live.pid) {
    if (herdr.pid !== live.pid) return base
    if (herdr.start && live.start && herdr.start !== live.start) return base
  }
  if (keptBind?.pid && live.pid) {
    if (keptBind.pid !== live.pid) return base
    if (keptBind.start && live.start && keptBind.start !== live.start) return base
  }
  const liveModel = live.model || base.liveModel
  if (live.agentStatus === 'busy' || live.agentStatus === 'waiting') {
    return {
      convoLive: true,
      convoAgent: live.agent ?? base.convoAgent,
      convoStatus: live.agentStatus,
      convoWaitingFor: live.agentStatus === 'waiting' ? live.waitingFor : undefined,
      convoWorkingSince: live.workingSince ?? base.convoWorkingSince,
      liveModel,
    }
  }
  return {
    ...base,
    liveModel,
  }
}
