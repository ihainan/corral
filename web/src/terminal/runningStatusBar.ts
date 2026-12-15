import type { ConvoEntry, ConvoPart, ConvoTool } from './conversation'
import type { Item } from './convoItems'

export interface RunningBarInfo {
  toolLabel: string
  desc: string
  fullText: string
  startedAt: number
  isTool: boolean
  isThinking: boolean
  queuedCount: number
}

export function computeElapsedMs(startedAt: number, now: number): number {
  if (!Number.isFinite(startedAt) || startedAt <= 0 || !Number.isFinite(now) || now < startedAt) {
    return 0
  }
  return now - startedAt
}

export function formatElapsedClock(ms: number): string {
  const totalSec = Math.max(0, Math.floor(ms / 1000))
  const h = Math.floor(totalSec / 3600)
  const m = Math.floor((totalSec % 3600) / 60)
  const s = totalSec % 60
  const ss = String(s).padStart(2, '0')
  if (h > 0) {
    return `${h}:${String(m).padStart(2, '0')}:${ss}`
  }
  return `${m}:${ss}`
}

function stripLeadingCd(cmd: string): string {
  return cmd.replace(/^cd\s+(?:"[^"]*"|'[^']*'|[^\s&;|]+)\s*&&\s*/, '')
}

function firstNonEmptyLine(s: string): string {
  const line = s.split('\n').find((x) => x.trim()) ?? ''
  return line.trim()
}

function shortFilePath(p: string): string {
  const parts = p.split('/').filter(Boolean)
  return parts.length > 3 ? '…/' + parts.slice(-3).join('/') : p
}

function describeToolForBar(tool: ConvoTool, toolDisplayName: (name: string) => string): { label: string; desc: string; fullText: string } {
  const label = toolDisplayName(tool.name)
  const detail = (tool.detail ?? '').trim()
  const title = (tool.title ?? '').trim()
  if (tool.name === 'Bash' || tool.name === 'BashOutput') {
    const cleanCmd = stripLeadingCd(detail)
    const desc = title || firstNonEmptyLine(cleanCmd)
    const fullText = title && detail && title !== detail ? `${title}\n${detail}` : detail || title
    return { label, desc, fullText }
  }
  if (tool.name === 'Read' || tool.name === 'Edit' || tool.name === 'MultiEdit' || tool.name === 'Write' || tool.name === 'NotebookEdit') {
    const line = firstNonEmptyLine(detail)
    const desc = title || (line ? shortFilePath(line) : '')
    return { label, desc, fullText: detail || title }
  }
  const desc = title || firstNonEmptyLine(detail)
  const fullText = title && detail && title !== detail ? `${title}\n${detail}` : detail || title
  return { label, desc, fullText }
}

const NON_SCHEDULED_WAKE_KINDS = new Set(['peer', 'task'])
const WAKE_SAID_ICONS = new Set(['monitor', 'bg', 'agent', 'goal'])

export function isScheduledWakeParts(parts: readonly ConvoPart[]): boolean {
  for (const p of parts) {
    if (p.kind === 'event' && p.event?.kind === 'scheduled') return true
  }
  return false
}

export function isWakeEntryParts(parts: readonly ConvoPart[]): boolean {
  for (const p of parts) {
    if (p.kind !== 'event' || !p.event) continue
    const ev = p.event
    if (ev.kind === 'scheduled' || NON_SCHEDULED_WAKE_KINDS.has(ev.kind)) return true
    if (ev.kind === 'goal' && !ev.set) return true
    if (ev.kind === 'said' && !!ev.ic && WAKE_SAID_ICONS.has(ev.ic)) return true
  }
  return false
}

// Reports whether a non-scheduled wake note at list[idx] arrived after the
// previous turn had already completed (so it actually woke an idle agent into
// a new turn), rather than arriving mid-turn while the current turn is still
// running (e.g. a background command completing after progress text or while a
// foreground Bash call is still executing).
function wakeNoteStartsNewTurnInList(list: readonly Item[], idx: number): boolean {
  for (let j = idx - 1; j >= 0; j--) {
    const prev = list[j]
    if (prev.kind === 'answer' || prev.kind === 'turnFooter') return true
    if (prev.kind === 'work' || prev.kind === 'user' || prev.kind === 'text') return false
    if (prev.kind === 'note' && isScheduledWakeParts(prev.e.parts)) return false
  }
  return false
}

// Finds the start timestamp of the current turn from raw log entries.
// Non-scheduled background task / peer notices never reset the turn timer here
// because raw entries cannot distinguish mid-turn assistant progress text from
// a finished turn; only a new user prompt (!mid) or scheduled wake starts a
// turn. Both the top header and bottom running status bar share
// resolveActiveTurnStart(list, ...) below as the single source of truth.
export function findCurrentTurnStartTs(entries: readonly ConvoEntry[]): number {
  const parseTs = (ts?: string): number => {
    if (!ts) return 0
    const v = Date.parse(ts)
    return Number.isFinite(v) && v > 0 ? v : 0
  }
  for (let i = entries.length - 1; i >= 0; i--) {
    const e = entries[i]
    if (e.gone) continue
    if (e.role === 'user' && !e.mid) return parseTs(e.ts)
    if (e.role === 'note' && isScheduledWakeParts(e.parts)) {
      const ts = parseTs(e.ts)
      if (ts > 0) return ts
    }
  }
  return 0
}

const TASK_TOOL_NAMES = new Set(['TaskCreate', 'TaskUpdate', 'TodoWrite'])

function isParallelSubagentTool(tl: ConvoTool): boolean {
  return tl.name === 'Agent' || tl.name === 'Task'
}

function parseIsoMs(ts?: string): number {
  if (!ts) return 0
  const v = Date.parse(ts)
  return Number.isFinite(v) && v > 0 ? v : 0
}

function pickActiveUnfinishedTool(pending: readonly ConvoPart[]): { busy: ConvoPart; queuedCount: number } {
  if (pending.length === 1) return { busy: pending[0], queuedCount: 0 }
  const runningOnes = pending.filter((p) => !!p.tool?.running)
  const pool = runningOnes.length > 0 ? runningOnes : pending
  const allParallel = pool.every((p) => !!p.tool && isParallelSubagentTool(p.tool))
  if (allParallel) {
    const allPendingParallel = pending.every((p) => !!p.tool && isParallelSubagentTool(p.tool))
    return {
      busy: pool[pool.length - 1],
      queuedCount: allPendingParallel ? 0 : pending.length - 1,
    }
  }
  let best = pool[0]
  let bestTs = parseIsoMs(best.tool?.started_at)
  for (let i = 1; i < pool.length; i++) {
    const cand = pool[i]
    const ts = parseIsoMs(cand.tool?.started_at)
    if (ts > 0 && (bestTs === 0 || ts < bestTs)) {
      best = cand
      bestTs = ts
    }
  }
  return { busy: best, queuedCount: pending.length - 1 }
}

interface ActiveTurnSegment {
  segStart: number
  busy: ConvoPart | undefined
  queuedCount: number
  startedAt: number
}

function resolveActiveTurnSegment(input: {
  list: readonly Item[]
  fallbackStartedAt?: number
  agentSince?: number
  partTimeOf: (p: ConvoPart) => string | undefined
}): ActiveTurnSegment {
  const { list, fallbackStartedAt = 0, agentSince = 0, partTimeOf } = input
  const parseTs = parseIsoMs

  // Walk backwards to locate the start of the active turn/wake segment so a
  // scheduled wake-up turn (e.g. Claude Code /loop firing at 11:00 after a
  // 10:00 user prompt) is timed from the wake boundary, while any mid-turn
  // background task notice (whether preceded by user, progress text, or tools)
  // never resets the current turn timer.
  let segStart = 0
  let boundaryKind: 'none' | 'user' | 'wake' | 'prevAnswer' = 'none'
  let boundaryTs = 0
  let sawActiveWork = false
  for (let i = list.length - 1; i >= 0; i--) {
    const it = list[i]
    if (it.kind === 'work') {
      if (it.live || i === list.length - 1) sawActiveWork = true
      continue
    }
    if (it.kind === 'user' && !it.e.mid) {
      segStart = i + 1
      boundaryKind = 'user'
      boundaryTs = parseTs(it.e.ts)
      break
    }
    if (it.kind === 'note' && isScheduledWakeParts(it.e.parts)) {
      segStart = i + 1
      boundaryKind = 'wake'
      boundaryTs = parseTs(it.e.ts)
      break
    }
    if (it.kind === 'note' && isWakeEntryParts(it.e.parts) && wakeNoteStartsNewTurnInList(list, i)) {
      segStart = i + 1
      boundaryKind = 'wake'
      boundaryTs = parseTs(it.e.ts)
      break
    }
    if ((it.kind === 'answer' || it.kind === 'turnFooter') && sawActiveWork) {
      segStart = i + 1
      boundaryKind = 'prevAnswer'
      boundaryTs = parseTs(it.ts)
      break
    }
  }

  let busy: ConvoPart | undefined
  let queuedCount = 0
  let earliestSegTs = 0
  const noteTs = (ts: number) => {
    if (ts > 0 && (earliestSegTs === 0 || ts < earliestSegTs)) earliestSegTs = ts
  }
  for (let i = list.length - 1; i >= segStart; i--) {
    const it = list[i]
    if (it.kind === 'work') {
      for (const st of it.steps) {
        if ('role' in st) noteTs(parseTs(st.ts))
        else {
          if (st.tool?.started_at) noteTs(parseTs(st.tool.started_at))
          noteTs(parseTs(partTimeOf(st)))
        }
      }
      if (!busy) {
        const pending: ConvoPart[] = []
        for (const st of it.steps) {
          if ('kind' in st && st.tool && !st.tool.done && !TASK_TOOL_NAMES.has(st.tool.name)) {
            pending.push(st)
          }
        }
        if (pending.length > 0) {
          const picked = pickActiveUnfinishedTool(pending)
          busy = picked.busy
          queuedCount = picked.queuedCount
        } else if (it.live && it.busy) {
          busy = it.busy
          queuedCount = 0
        }
      }
    }
  }

  const busyTs = busy ? parseTs(busy.tool?.started_at) || parseTs(partTimeOf(busy)) : 0
  let startedAt = 0
  if (boundaryKind === 'wake') {
    const newerAgentSince = agentSince > 0 && (fallbackStartedAt <= 0 || agentSince > fallbackStartedAt) ? agentSince : 0
    startedAt = boundaryTs || newerAgentSince || earliestSegTs || busyTs
  } else if (boundaryKind === 'prevAnswer') {
    const newerAgentSince = agentSince > 0 && (boundaryTs <= 0 || agentSince >= boundaryTs) ? agentSince : 0
    startedAt = newerAgentSince || earliestSegTs || busyTs
  } else if (boundaryKind === 'user') {
    startedAt = boundaryTs || fallbackStartedAt || earliestSegTs || busyTs
  } else {
    startedAt = fallbackStartedAt || agentSince || earliestSegTs || busyTs
  }

  return { segStart, busy, queuedCount, startedAt }
}

// Single source of truth for the active turn start timestamp used by BOTH the
// conversation header timer and the bottom running status bar.
export function resolveActiveTurnStart(input: {
  list: readonly Item[]
  fallbackStartedAt?: number
  agentSince?: number
  partTimeOf: (p: ConvoPart) => string | undefined
}): number {
  return resolveActiveTurnSegment(input).startedAt
}

export function resolveRunningBarInfo(input: {
  list: readonly Item[]
  fallbackStartedAt?: number
  agentSince?: number
  thinkingLabel: string
  workingLabel: string
  toolDisplayName: (name: string) => string
  thoughtTitleOf: (text: string) => string
  partTimeOf: (p: ConvoPart) => string | undefined
}): RunningBarInfo {
  const { thinkingLabel, workingLabel, toolDisplayName, thoughtTitleOf } = input
  const { busy, queuedCount, startedAt } = resolveActiveTurnSegment(input)

  if (busy?.tool) {
    const { label, desc, fullText } = describeToolForBar(busy.tool, toolDisplayName)
    return {
      toolLabel: label,
      desc,
      fullText,
      startedAt,
      isTool: true,
      isThinking: false,
      queuedCount,
    }
  }

  if (busy?.kind === 'thinking') {
    const text = (busy.text ?? '').trim()
    const desc = text ? thoughtTitleOf(text) : ''
    return {
      toolLabel: thinkingLabel,
      desc,
      fullText: text,
      startedAt,
      isTool: false,
      isThinking: true,
      queuedCount: 0,
    }
  }

  return {
    toolLabel: workingLabel,
    desc: '',
    fullText: '',
    startedAt,
    isTool: false,
    isThinking: false,
    queuedCount: 0,
  }
}

export function shouldShowRunningBar(opts: {
  working: boolean
  hasAsk: boolean
  compactIdle: boolean
  termShown?: boolean
}): boolean {
  return opts.working && !opts.hasAsk && !opts.compactIdle && !opts.termShown
}

// Reports whether a live work group has any already-completed content (completed
// tools, prior thinking blocks, inline notes, or a multi-subagent batch) to
// summarize in the conversation thread while RunningStatusBar shows the active step.
export function hasCompletedWorkContent(it: Extract<Item, { kind: 'work' }>): boolean {
  let subagentDispatches = 0
  for (const x of it.steps) {
    if ('role' in x) return true
    if (x.tool) {
      if (x.tool.done) return true
      if (isParallelSubagentTool(x.tool) && !!x.tool.title) {
        subagentDispatches++
        if (subagentDispatches >= 2) return true
      }
    } else if (x.kind === 'thinking' && x !== it.busy && !!x.text?.trim()) {
      return true
    }
  }
  return false
}

// Pure live progress items (synthetic "Working" placeholder or live moving work
// groups with only unfinished/current step(s) and no completed steps or notes to
// summarize) duplicate the bottom RunningStatusBar. Multi-step collapsible work
// groups with completed work and waiting-for-approval rows (moving === false)
// stay visible in the conversation thread.
export function isPureLiveWorkItem(it: Item): boolean {
  if (it.kind !== 'work' || !it.live || !it.moving) return false
  return !hasCompletedWorkContent(it)
}

export function shouldSuppressInlineLiveWork(it: Item, runbarShown: boolean): boolean {
  return runbarShown && isPureLiveWorkItem(it)
}

export function resolveRunningBarTokensText(
  turnTokens: number | undefined,
  formatTokens: (n: number) => string,
): string {
  return typeof turnTokens === 'number' && Number.isFinite(turnTokens) && turnTokens > 0
    ? formatTokens(turnTokens)
    : ''
}

// When RunningStatusBar is visible above the composer, omit the redundant
// header "Working · duration" status so status and elapsed time are not
// shown twice. Non-working statuses (blocked, done, failed, bg, idle),
// read-failing notices, stop feedback notes, and working states when the
// running bar is hidden (e.g. terminal view or approval card) stay visible.
export function shouldSuppressHeaderWorkingStatus(opts: {
  runbarShown: boolean
  barPrimary?: string
  failing: boolean
  hasStopNote: boolean
}): boolean {
  return opts.runbarShown && !opts.failing && !opts.hasStopNote && opts.barPrimary === 'working'
}
