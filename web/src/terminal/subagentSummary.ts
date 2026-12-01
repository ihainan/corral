import type { ConvoRunning, ConvoTool } from './conversation'
import type { SubScanAgent } from './subscan'

export type DispatchedSubagentStatus = 'running' | 'done' | 'failed' | 'pending'

export interface DispatchedSubagentItem {
  tool: ConvoTool
  title: string
  agentId?: string
  status: DispatchedSubagentStatus
  durationMs?: number
  tokens?: number
  resultLine: string
  scan?: SubScanAgent
  running?: ConvoRunning
}

export interface DispatchedSubagentsSummary {
  total: number
  runningCount: number
  doneCount: number
  failedCount: number
  hasRunning: boolean
  totalDurationMs?: number
  totalTokens?: number
  items: DispatchedSubagentItem[]
}

export interface SummarizeSubagentsOpts {
  live?: boolean
  running?: readonly ConvoRunning[]
  scanned?: readonly SubScanAgent[]
  startTimes?: ReadonlyMap<ConvoTool, number>
  now?: number
}

const MAX_RESULT_LINE = 160

function parseIsoMs(ts?: string): number {
  if (!ts) return 0
  const v = Date.parse(ts)
  return Number.isFinite(v) && v > 0 ? v : 0
}

function isLaunchReceipt(trimmed: string): boolean {
  if (!trimmed) return true
  if (/^Async agent launched\b/i.test(trimmed)) return true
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

// Summarizes a batch of subagent tool calls dispatched within one work group.
// Returns null when fewer than 2 subagents were dispatched (single dispatch
// keeps the existing compact single-link presentation).
//
// Failure counting is strictly gated on the reliable boolean `tool.error === true`
// parsed from Claude Code (`tool_result.is_error`) / Codex (`function_call_output`
// error); when absent or false, `failedCount` stays 0 and callers omit the
// failure segment rather than guessing from result text.
export function summarizeDispatchedSubagents(
  tools: readonly ConvoTool[],
  opts: SummarizeSubagentsOpts = {},
): DispatchedSubagentsSummary | null {
  if (tools.length < 2) return null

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
  let doneCount = 0
  let failedCount = 0
  let maxDurationMs: number | undefined
  let tokenSum = 0

  const items: DispatchedSubagentItem[] = tools.map((tool) => {
    const agentId = tool.agent_id || undefined
    const runItem = agentId ? runningById.get(agentId) : undefined
    const scanItem = agentId ? scannedById.get(agentId) : undefined

    const isRunning = !!runItem || (!tool.done && !!opts.live)
    const isFailed = !isRunning && tool.error === true
    const isDone = !isRunning && !isFailed && tool.done === true
    const status: DispatchedSubagentStatus = isRunning ? 'running' : isFailed ? 'failed' : isDone ? 'done' : 'pending'

    if (status === 'running') runningCount++
    else if (status === 'failed') failedCount++
    else if (status === 'done') doneCount++

    let durationMs: number | undefined
    if (isRunning) {
      const startMs = parseIsoMs(scanItem?.ts) || parseIsoMs(runItem?.ts) || (opts.startTimes?.get(tool) ?? 0)
      if (startMs > 0 && now >= startMs) {
        durationMs = now - startMs
        if (maxDurationMs === undefined || durationMs > maxDurationMs) maxDurationMs = durationMs
      }
    }

    const itemTokens = scanItem?.tokens && scanItem.tokens > 0 ? scanItem.tokens : undefined
    if (itemTokens) tokenSum += itemTokens

    const resultLine = isRunning
      ? (runItem?.note?.trim() ?? '')
      : extractSubagentResultLine(tool.result)

    return {
      tool,
      title: tool.title ?? '',
      agentId,
      status,
      durationMs,
      tokens: itemTokens,
      resultLine,
      scan: scanItem,
      running: runItem,
    }
  })

  return {
    total: tools.length,
    runningCount,
    doneCount,
    failedCount,
    hasRunning: runningCount > 0,
    totalDurationMs: maxDurationMs,
    totalTokens: tokenSum > 0 ? tokenSum : undefined,
    items,
  }
}
