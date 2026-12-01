import type { ConvoEntry, ConvoPart, ConvoRunning, ConvoTool } from './conversation'
import type { SubScanAgent } from './subscan'

export type DispatchedSubagentStatus = 'running' | 'done' | 'failed' | 'interrupted'

export interface DispatchedSubagentItem {
  tool: ConvoTool
  title: string
  agentId?: string
  status: DispatchedSubagentStatus
  startMs?: number
  endMs?: number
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
  interruptedCount: number
  hasRunning: boolean
  earliestStartMs?: number
  latestEndMs?: number
  totalDurationMs?: number
  totalTokens?: number
  items: DispatchedSubagentItem[]
}

export interface SummarizeSubagentsOpts {
  live?: boolean
  running?: readonly ConvoRunning[]
  scanned?: readonly SubScanAgent[]
  startTimes?: ReadonlyMap<ConvoTool, number>
  endTimes?: ReadonlyMap<ConvoTool, number>
  terminalStates?: ReadonlyMap<string, string>
  batchEndMs?: number
  now?: number
}

export interface TurnSubagentBatch {
  anchorWorkKey: string
  tools: ConvoTool[]
  startTimes: Map<ConvoTool, number>
  live: boolean
  turnEndMs?: number
}

export interface TurnSubagentBatches {
  byWorkKey: Map<string, TurnSubagentBatch>
  absorbedWorkKeys: Set<string>
}

export type TurnListItem =
  | { kind: 'user'; e: ConvoEntry }
  | { kind: 'note'; e: ConvoEntry }
  | { kind: 'summary'; e: ConvoEntry }
  | { kind: 'work'; key: string; steps: readonly (ConvoPart | ConvoEntry)[]; live: boolean; busy?: ConvoPart }
  | { kind: 'text'; key: string }
  | { kind: 'answer'; key: string; ts?: string }
  | { kind: 'gone'; key: string }

const MAX_RESULT_LINE = 160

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
// turn-level summary card is shown here, the redundant outer group header is
// omitted so the summary card stands cleanly on its own.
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

function normalizeTerminalState(raw?: string): 'done' | 'failed' | 'interrupted' | '' {
  switch ((raw ?? '').toLowerCase().trim()) {
    case 'errored':
    case 'not_found':
    case 'failed':
    case 'error':
      return 'failed'
    case 'shutdown':
    case 'stopped':
    case 'killed':
    case 'cancelled':
    case 'canceled':
    case 'interrupted':
      return 'interrupted'
    case 'completed':
    case 'done':
    case 'finished':
    case 'success':
    case 'succeeded':
      return 'done'
    default:
      return ''
  }
}

interface DedupedTool {
  tool: ConvoTool
  startMs: number
  endMs: number
}

function minPositive(a: number, b: number): number {
  if (a > 0 && b > 0) return Math.min(a, b)
  return a > 0 ? a : b > 0 ? b : 0
}

function maxPositive(a: number, b: number): number {
  return Math.max(a > 0 ? a : 0, b > 0 ? b : 0)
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
    error: prev.error === true || next.error === true ? true : next.error ?? prev.error,
    sub_status: next.sub_status || prev.sub_status,
    ended_at: next.ended_at || prev.ended_at,
    result: nextRes ? next.result : prevRes ? prev.result : (next.result ?? prev.result),
  }
}

// Deduplicates replayed subagent tool calls by tool call `id` (preserving
// first-seen order while keeping the freshest status/result, earliest start
// timestamp, and latest end timestamp).
export function deduplicateSubagentTools(
  tools: readonly ConvoTool[],
  startTimes?: ReadonlyMap<ConvoTool, number>,
  endTimes?: ReadonlyMap<ConvoTool, number>,
): DedupedTool[] {
  const out: DedupedTool[] = []
  const byCallId = new Map<string, number>()

  for (const tool of tools) {
    const startMs = startTimes?.get(tool) ?? 0
    const endMs = maxPositive(parseIsoMs(tool.ended_at), endTimes?.get(tool) ?? 0)
    const callId = tool.id?.trim() ?? ''
    if (callId && byCallId.has(callId)) {
      const idx = byCallId.get(callId)!
      const cur = out[idx]
      cur.tool = mergeReplayedTool(cur.tool, tool)
      cur.startMs = minPositive(cur.startMs, startMs)
      cur.endMs = maxPositive(cur.endMs, endMs)
      continue
    }
    const idx = out.length
    out.push({ tool, startMs, endMs })
    if (callId) byCallId.set(callId, idx)
  }

  return out
}

// Collects all subagent dispatches within each assistant turn (between non-mid
// user messages). When a turn dispatches >= 2 distinct subagents (even if
// separated by intermediate assistant text or other tool steps), anchors the
// turn-wide summary batch at the first work group that dispatched a subagent
// and marks later dispatch work groups in the same turn as absorbed.
export function collectTurnSubagentBatches(
  list: readonly TurnListItem[],
  getPartTime: (part: ConvoPart) => string | undefined,
): TurnSubagentBatches {
  const byWorkKey = new Map<string, TurnSubagentBatch>()
  const absorbedWorkKeys = new Set<string>()

  const flushTurn = (
    tools: ConvoTool[],
    workKeys: string[],
    startTimes: Map<ConvoTool, number>,
    live: boolean,
    turnEndMs: number,
  ) => {
    if (!tools.length) return
    const deduped = deduplicateSubagentTools(tools, startTimes)
    if (deduped.length < 2) return
    const anchorWorkKey = workKeys[0]
    byWorkKey.set(anchorWorkKey, {
      anchorWorkKey,
      tools,
      startTimes,
      live,
      turnEndMs: turnEndMs > 0 ? turnEndMs : undefined,
    })
    for (const wk of workKeys) {
      if (wk !== anchorWorkKey) absorbedWorkKeys.add(wk)
    }
  }

  let tools: ConvoTool[] = []
  let workKeys: string[] = []
  let startTimes = new Map<ConvoTool, number>()
  let live = false
  let turnEndMs = 0

  for (const it of list) {
    if (it.kind === 'user' && !it.e.mid) {
      flushTurn(tools, workKeys, startTimes, live, turnEndMs)
      tools = []
      workKeys = []
      startTimes = new Map()
      live = false
      turnEndMs = 0
      continue
    }
    if (it.kind === 'work') {
      if (it.live) live = true
      let hadInWork = false
      for (const s of it.steps) {
        if (!isStepEntry(s) && s.tool && isSubagentDispatchTool(s.tool)) {
          tools.push(s.tool)
          const at = parseIsoMs(getPartTime(s))
          if (at > 0) startTimes.set(s.tool, at)
          hadInWork = true
        }
      }
      if (hadInWork) workKeys.push(it.key)
    } else if (it.kind === 'answer') {
      turnEndMs = maxPositive(turnEndMs, parseIsoMs(it.ts))
    } else if (it.kind === 'note') {
      turnEndMs = maxPositive(turnEndMs, parseIsoMs(it.e.ts))
    }
  }
  flushTurn(tools, workKeys, startTimes, live, turnEndMs)

  return { byWorkKey, absorbedWorkKeys }
}

// Summarizes a batch of subagent tool calls dispatched within one assistant turn.
// Returns null when fewer than 2 distinct subagents were dispatched (single
// dispatch keeps the existing compact single-link presentation).
//
// Invariant: runningCount + doneCount + failedCount + interruptedCount === total.
// - errored / not_found / tool.error === true -> failed
// - shutdown / stopped / cancelled / interrupted / sync call interrupted before returning -> interrupted
// - totalDurationMs spans earliest start across ALL batch items to `now` while
//   any item is running (strictly monotonic, never drops when an earlier task
//   finishes), and earliest start to latest end once all items have finished.
export function summarizeDispatchedSubagents(
  tools: readonly ConvoTool[],
  opts: SummarizeSubagentsOpts = {},
): DispatchedSubagentsSummary | null {
  const deduped = deduplicateSubagentTools(tools, opts.startTimes, opts.endTimes)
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
  let doneCount = 0
  let failedCount = 0
  let interruptedCount = 0
  let earliestStartMs = 0
  let latestEndMs = 0
  let tokenSum = 0

  const items: DispatchedSubagentItem[] = deduped.map(({ tool, startMs: baseStartMs, endMs: baseEndMs }) => {
    const agentId = tool.agent_id || undefined
    const runItem = agentId ? runningById.get(agentId) : undefined
    const scanItem = agentId ? scannedById.get(agentId) : undefined

    const isRunning = !!runItem || (!tool.done && !!opts.live)
    let status: DispatchedSubagentStatus
    if (isRunning) {
      status = 'running'
    } else {
      const explicit = normalizeTerminalState(
        tool.sub_status || (agentId ? opts.terminalStates?.get(agentId) : undefined),
      )
      if (explicit === 'failed') {
        status = 'failed'
      } else if (explicit === 'interrupted') {
        status = 'interrupted'
      } else if (tool.error === true) {
        status = 'failed'
      } else if (explicit === 'done') {
        status = 'done'
      } else if (!tool.done) {
        // Synchronous subagent call whose turn ended / was interrupted before tool_result returned.
        status = 'interrupted'
      } else {
        status = 'done'
      }
    }

    if (status === 'running') runningCount++
    else if (status === 'failed') failedCount++
    else if (status === 'interrupted') interruptedCount++
    else doneCount++

    const startMs = minPositive(
      baseStartMs,
      minPositive(parseIsoMs(scanItem?.ts), parseIsoMs(runItem?.ts)),
    )
    if (startMs > 0) earliestStartMs = minPositive(earliestStartMs, startMs)

    const endMs = !isRunning ? baseEndMs : 0
    if (endMs > 0) latestEndMs = maxPositive(latestEndMs, endMs)

    let durationMs: number | undefined
    if (isRunning) {
      if (startMs > 0 && now >= startMs) durationMs = now - startMs
    } else if (startMs > 0 && endMs > 0 && endMs >= startMs) {
      durationMs = endMs - startMs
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
      startMs: startMs > 0 ? startMs : undefined,
      endMs: endMs > 0 ? endMs : undefined,
      durationMs,
      tokens: itemTokens,
      resultLine,
      scan: scanItem,
      running: runItem,
    }
  })

  const hasRunning = runningCount > 0
  let totalDurationMs: number | undefined
  if (hasRunning) {
    if (earliestStartMs > 0 && now >= earliestStartMs) {
      totalDurationMs = now - earliestStartMs
    }
  } else {
    const allHaveEnd = items.every((item) => (item.endMs ?? 0) > 0)
    const finalEndMs = allHaveEnd && latestEndMs > 0 ? latestEndMs : maxPositive(latestEndMs, opts.batchEndMs ?? 0)
    if (earliestStartMs > 0 && finalEndMs > 0 && finalEndMs >= earliestStartMs) {
      totalDurationMs = finalEndMs - earliestStartMs
    }
  }

  return {
    total: deduped.length,
    runningCount,
    doneCount,
    failedCount,
    interruptedCount,
    hasRunning,
    earliestStartMs: earliestStartMs > 0 ? earliestStartMs : undefined,
    latestEndMs: latestEndMs > 0 ? latestEndMs : undefined,
    totalDurationMs,
    totalTokens: tokenSum > 0 ? tokenSum : undefined,
    items,
  }
}
