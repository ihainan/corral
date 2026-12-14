import type { ConvoPart, ConvoTool } from './conversation'
import type { Item } from './convoItems'

export interface RunningBarInfo {
  toolLabel: string
  desc: string
  fullText: string
  startedAt: number
  isTool: boolean
  isThinking: boolean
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

const WAKE_EVENT_KINDS = new Set(['peer', 'task', 'scheduled'])
const WAKE_SAID_ICONS = new Set(['monitor', 'bg', 'agent', 'goal'])

export function isWakeEntryParts(parts: readonly ConvoPart[]): boolean {
  for (const p of parts) {
    if (p.kind !== 'event' || !p.event) continue
    const ev = p.event
    if (WAKE_EVENT_KINDS.has(ev.kind)) return true
    if (ev.kind === 'goal' && !ev.set) return true
    if (ev.kind === 'said' && !!ev.ic && WAKE_SAID_ICONS.has(ev.ic)) return true
  }
  return false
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
  const { list, fallbackStartedAt = 0, agentSince = 0, thinkingLabel, workingLabel, toolDisplayName, thoughtTitleOf, partTimeOf } = input
  const parseTs = (ts?: string): number => {
    if (!ts) return 0
    const v = Date.parse(ts)
    return Number.isFinite(v) && v > 0 ? v : 0
  }

  // Walk backwards to locate the start of the active turn/wake segment so a
  // scheduled/background wake-up turn (e.g. Claude Code /loop firing at 11:00
  // after a 10:00 user prompt) is timed from the wake boundary rather than the
  // stale user message an hour earlier.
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
    if (it.kind === 'note' && isWakeEntryParts(it.e.parts)) {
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
  let earliestSegTs = 0
  const noteTs = (ts: number) => {
    if (ts > 0 && (earliestSegTs === 0 || ts < earliestSegTs)) earliestSegTs = ts
  }
  for (let i = list.length - 1; i >= segStart; i--) {
    const it = list[i]
    if (it.kind === 'work') {
      for (const st of it.steps) {
        if ('role' in st) noteTs(parseTs(st.ts))
        else noteTs(parseTs(partTimeOf(st)))
      }
      if (it.live && !busy) {
        if (it.busy) {
          busy = it.busy
        } else {
          for (let j = it.steps.length - 1; j >= 0; j--) {
            const st = it.steps[j]
            if ('kind' in st && st.tool && !st.tool.done) {
              busy = st
              break
            }
          }
        }
      }
    }
  }

  const busyTs = busy ? parseTs(partTimeOf(busy)) : 0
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

  if (busy?.tool) {
    const { label, desc, fullText } = describeToolForBar(busy.tool, toolDisplayName)
    return {
      toolLabel: label,
      desc,
      fullText,
      startedAt,
      isTool: true,
      isThinking: false,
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
    }
  }

  return {
    toolLabel: workingLabel,
    desc: '',
    fullText: '',
    startedAt,
    isTool: false,
    isThinking: false,
  }
}
