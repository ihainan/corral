import type { ConvoEntry, ConvoPart, ConvoRunning, ConvoTool } from './conversation'
import type { SubScanAgent } from './subscan'

export interface DispatchedSubagentItem {
  tool: ConvoTool
  title: string
  agentId?: string
  isRunning: boolean
  runningDurationMs?: number
  model?: string
  tokens?: number
  resultLine: string
  scan?: SubScanAgent
  running?: ConvoRunning
}

export interface DispatchedSubagentsSummary {
  total: number
  runningCount: number
  hasRunning: boolean
  items: DispatchedSubagentItem[]
}

export interface SummarizeSubagentsOpts {
  running?: readonly ConvoRunning[]
  scanned?: readonly SubScanAgent[]
  now?: number
}

const MAX_RESULT_LINE = 160
const MAX_EXPANDED_BATCHES = 500

// Expanded state for multi-subagent summary cards, kept outside React component
// instances by conversation+work-group key (like `toolShown`) so streaming
// updates that switch Work's rendering branch (e.g. pure-subagent -> mixed
// group when thinking/tools arrive) or remount the card never collapse it.
const subBatchExpanded = new Map<string, boolean>()

export function subBatchExpandKey(workKey: string, scope?: string): string {
  return scope ? `${scope}\0${workKey}` : workKey
}

export function isSubBatchExpanded(key: string): boolean {
  return subBatchExpanded.get(key) === true
}

export function setSubBatchExpanded(key: string, open: boolean): boolean {
  if (!key) return open
  subBatchExpanded.delete(key)
  if (open) {
    subBatchExpanded.set(key, true)
    while (subBatchExpanded.size > MAX_EXPANDED_BATCHES) {
      const oldest = subBatchExpanded.keys().next().value
      if (oldest !== undefined) subBatchExpanded.delete(oldest)
      else break
    }
  }
  return open
}

export function toggleSubBatchExpanded(key: string): boolean {
  return setSubBatchExpanded(key, !isSubBatchExpanded(key))
}

export function clearSubBatchExpanded(): void {
  subBatchExpanded.clear()
}

export function parseIsoMs(ts?: string): number {
  if (!ts) return 0
  const v = Date.parse(ts)
  return Number.isFinite(v) && v > 0 ? v : 0
}

export function isSubagentDispatchTool(tool?: ConvoTool): tool is ConvoTool {
  return !!tool && (tool.name === 'Agent' || tool.name === 'Task') && !!tool.title
}

function isStepEntry(s: ConvoPart | ConvoEntry): s is ConvoEntry {
  return 'parts' in s
}

// Reports whether a Work group consists exclusively of subagent dispatch tools
// (no other tool calls, no thinking blocks, no inline notes). When true and a
// summary card is shown here, the redundant outer group header is omitted so
// the summary card stands cleanly flush left.
export function isPureSubagentWorkGroup(steps: readonly (ConvoPart | ConvoEntry)[]): boolean {
  if (!steps.length) return false
  for (const s of steps) {
    if (isStepEntry(s) || s.kind !== 'tool' || !isSubagentDispatchTool(s.tool)) return false
  }
  return true
}

function isLaunchReceipt(trimmed: string): boolean {
  if (!trimmed) return true
  if (/^Async agent launched\b/i.test(trimmed)) return true
  if (/^Created the following subagent:/i.test(trimmed)) return true
  if (trimmed.startsWith('{') && trimmed.endsWith('}') && trimmed.includes('"agent_id"')) {
    try {
      const obj = JSON.parse(trimmed) as Record<string, unknown>
      if (obj && typeof obj === 'object' && typeof obj.agent_id === 'string' && Object.keys(obj).length <= 3) {
        return true
      }
    } catch {
      /* not JSON */
    }
  }
  return false
}

// Extracts the first meaningful non-empty line from a subagent tool result.
// Skips bare async launch receipts (Claude's "Async agent launched..." and
// Codex's {"agent_id":...,"nickname":...}) so raw transport acks are not shown
// as final results.
export function extractSubagentResultLine(result?: string): string {
  if (!result) return ''
  const trimmed = result.trim()
  if (!trimmed || isLaunchReceipt(trimmed)) return ''
  const line = trimmed.split('\n').find((x) => x.trim())?.trim() ?? ''
  if (!line) return ''
  return line.length > MAX_RESULT_LINE ? line.slice(0, MAX_RESULT_LINE) + '…' : line
}

function minPositive(a: number, b: number): number {
  if (a > 0 && b > 0) return Math.min(a, b)
  return a > 0 ? a : b > 0 ? b : 0
}

function mergeReplayedTool(prev: ConvoTool, next: ConvoTool): ConvoTool {
  const prevRes = extractSubagentResultLine(prev.result)
  const nextRes = extractSubagentResultLine(next.result)
  return {
    ...prev,
    ...next,
    title: next.title || prev.title,
    agent_id: next.agent_id || prev.agent_id,
    done: Boolean(prev.done || next.done),
    error: next.error !== undefined ? next.error : prev.error,
    result: nextRes ? next.result : prevRes ? prev.result : (next.result ?? prev.result),
  }
}

// Deduplicates replayed subagent tool calls by tool call `id` (preserving
// first-seen order while keeping the freshest agent_id/result/error fields).
export function deduplicateSubagentTools(tools: readonly ConvoTool[]): ConvoTool[] {
  const out: ConvoTool[] = []
  const byCallId = new Map<string, number>()

  for (const tool of tools) {
    const callId = tool.id?.trim() ?? ''
    if (callId && byCallId.has(callId)) {
      const idx = byCallId.get(callId)!
      out[idx] = mergeReplayedTool(out[idx], tool)
      continue
    }
    const idx = out.length
    out.push(tool)
    if (callId) byCallId.set(callId, idx)
  }

  return out
}

// Summarizes a contiguous work group's subagent dispatches (>= 2 distinct
// subagents). Returns null for 0 or 1 distinct subagent (single dispatch keeps
// the existing compact single-link presentation).
//
// Design: the card does NOT infer terminal outcomes (done/failed/interrupted)
// or total elapsed time. Running count and each running row's elapsed time come
// directly from the existing `running` list (same source as RunningWork).
export function summarizeDispatchedSubagents(
  tools: readonly ConvoTool[],
  opts: SummarizeSubagentsOpts = {},
): DispatchedSubagentsSummary | null {
  const deduped = deduplicateSubagentTools(tools)
  if (deduped.length < 2) return null

  const runningById = new Map<string, ConvoRunning>()
  for (const r of opts.running ?? []) {
    if (r.kind === 'agent' && r.id) runningById.set(r.id, r)
  }

  const scannedById = new Map<string, SubScanAgent>()
  for (const s of opts.scanned ?? []) {
    if (s.id) scannedById.set(s.id, s)
  }

  const now = opts.now ?? Date.now()
  let runningCount = 0

  const items: DispatchedSubagentItem[] = deduped.map((tool) => {
    const agentId = tool.agent_id || undefined
    const runItem = agentId ? runningById.get(agentId) : undefined
    const scanItem = agentId ? scannedById.get(agentId) : undefined
    const isRunning = !!runItem
    if (isRunning) runningCount++

    let runningDurationMs: number | undefined
    if (isRunning) {
      const startMs = minPositive(parseIsoMs(runItem?.ts), parseIsoMs(scanItem?.ts))
      if (startMs > 0 && now >= startMs) runningDurationMs = now - startMs
    }

    const itemModel = isRunning && scanItem?.model?.trim() ? scanItem.model.trim() : undefined
    const itemTokens = isRunning && scanItem?.tokens && scanItem.tokens > 0 ? scanItem.tokens : undefined
    const resultLine = isRunning
      ? (runItem?.note?.trim() ?? '')
      : extractSubagentResultLine(tool.result)

    return {
      tool,
      title: tool.title ?? '',
      agentId,
      isRunning,
      runningDurationMs,
      model: itemModel,
      tokens: itemTokens,
      resultLine,
      scan: scanItem,
      running: runItem,
    }
  })

  return {
    total: deduped.length,
    runningCount,
    hasRunning: runningCount > 0,
    items,
  }
}
