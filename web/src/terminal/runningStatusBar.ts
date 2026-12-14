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

export function resolveRunningBarInfo(input: {
  list: readonly Item[]
  fallbackStartedAt?: number
  thinkingLabel: string
  workingLabel: string
  toolDisplayName: (name: string) => string
  thoughtTitleOf: (text: string) => string
  partTimeOf: (p: ConvoPart) => string | undefined
}): RunningBarInfo {
  const { list, fallbackStartedAt = 0, thinkingLabel, workingLabel, toolDisplayName, thoughtTitleOf, partTimeOf } = input
  const parseTs = (ts?: string): number => {
    if (!ts) return 0
    const v = Date.parse(ts)
    return Number.isFinite(v) && v > 0 ? v : 0
  }

  let busy: ConvoPart | undefined
  for (let i = list.length - 1; i >= 0; i--) {
    const it = list[i]
    if (it.kind === 'user' && !it.e.mid) break
    if (it.kind === 'work' && it.live) {
      if (it.busy) {
        busy = it.busy
        break
      }
      for (let j = it.steps.length - 1; j >= 0; j--) {
        const st = it.steps[j]
        if ('kind' in st && st.tool && !st.tool.done) {
          busy = st
          break
        }
      }
      if (busy) break
    }
  }

  if (busy?.tool) {
    const { label, desc, fullText } = describeToolForBar(busy.tool, toolDisplayName)
    const startedAt = fallbackStartedAt || parseTs(partTimeOf(busy))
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
    const startedAt = fallbackStartedAt || parseTs(partTimeOf(busy))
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
    startedAt: fallbackStartedAt,
    isTool: false,
    isThinking: false,
  }
}
