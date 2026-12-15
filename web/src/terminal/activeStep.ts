import type { ConvoEntry, ConvoPart, ConvoTool } from './conversation'

export type ActiveStepInput = ConvoPart | ConvoEntry

// Task-list maintenance calls are rendered over the composer rather than as
// active work steps.
export const TASK_TOOL_NAMES: ReadonlySet<string> = new Set(['TaskCreate', 'TaskUpdate', 'TodoWrite'])

export function isTaskToolName(name: string): boolean {
  return TASK_TOOL_NAMES.has(name)
}

// Parallelizable subagent dispatch calls keep the existing latest-step rule
// when every unfinished call in the run is a subagent dispatch.
export function isParallelSubagentTool(tool?: ConvoTool): boolean {
  return !!tool && (tool.name === 'Agent' || tool.name === 'Task')
}

export function parseIsoMs(ts?: string): number {
  if (!ts) return 0
  const v = Date.parse(ts)
  return Number.isFinite(v) && v > 0 ? v : 0
}

export interface ActiveStepResult {
  busy: ConvoPart | undefined
  queuedCount: number
}

// Single source of truth for picking the currently active step and remaining
// queued unfinished tool count from a run's steps (shared by convoItems.underWay
// and runningStatusBar.resolveActiveTurnSegment):
// 1. Ignore notes and task-list calls; collect unfinished tool parts in order.
// 2. When unfinished tools exist:
//    - Prefer tools explicitly marked `running` by the agent log (OpenCode
//      state.status === "running", Codex CommandExecution status === "in_progress").
//    - When all candidate tools are parallel subagent dispatches (Agent/Task),
//      keep the existing latest-step rule (queuedCount = 0 if all unfinished
//      tools are parallel subagent dispatches).
//    - Otherwise pick the earliest by explicit per-tool `started_at` timestamp
//      when available, breaking ties by earliest order in the turn, with
//      queuedCount = pending.length - 1.
// 3. When no unfinished tools exist, fall back to the last non-note, non-task
//    part if it is a `thinking` block (queuedCount = 0).
export function selectActiveStep(steps: readonly ActiveStepInput[]): ActiveStepResult {
  const pending: ConvoPart[] = []
  let last: ConvoPart | undefined
  for (let i = 0; i < steps.length; i++) {
    const s = steps[i]
    if ('role' in s) continue
    if (s.tool && isTaskToolName(s.tool.name)) continue
    if (s.tool && !s.tool.done) pending.push(s)
    last = s
  }
  if (pending.length === 0) {
    return { busy: last?.kind === 'thinking' ? last : undefined, queuedCount: 0 }
  }
  if (pending.length === 1) {
    return { busy: pending[0], queuedCount: 0 }
  }
  const runningOnes = pending.filter((p) => !!p.tool?.running)
  const pool = runningOnes.length > 0 ? runningOnes : pending
  if (pool.every((p) => isParallelSubagentTool(p.tool))) {
    const allPendingParallel = pending.every((p) => isParallelSubagentTool(p.tool))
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
