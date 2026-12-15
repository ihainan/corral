import type { ConvoEntry, ConvoPart, ConvoTool } from './conversation'

export type ActiveStepInput = ConvoPart | ConvoEntry

// Task-list maintenance calls are rendered over the composer rather than as
// active work steps.
export const TASK_TOOL_NAMES: ReadonlySet<string> = new Set(['TaskCreate', 'TaskUpdate', 'TodoWrite'])

export function isTaskToolName(name: string): boolean {
  return TASK_TOOL_NAMES.has(name)
}

// Interactive question / plan-confirmation tools across all five agents:
// - Claude Code: AskUserQuestion, ExitPlanMode
// - Codex: request_user_input, request_user_input_async, ExitPlanMode
// - OpenCode: question (mapped to AskUserQuestion)
// - Antigravity (Agy): ask_question (mapped to AskUserQuestion)
// - Devin: AskUserQuestion, ExitPlanMode
export const QUESTION_TOOL_NAMES: ReadonlySet<string> = new Set([
  'AskUserQuestion',
  'request_user_input',
  'request_user_input_async',
])

export const PLAN_TOOL_NAMES: ReadonlySet<string> = new Set(['ExitPlanMode'])

export function isQuestionTool(tool?: ConvoTool): boolean {
  if (!tool) return false
  return QUESTION_TOOL_NAMES.has(tool.name) || (Array.isArray(tool.asks) && tool.asks.length > 0)
}

export function isPlanTool(tool?: ConvoTool): boolean {
  if (!tool) return false
  return PLAN_TOOL_NAMES.has(tool.name) || !!tool.plan
}

export function isQuestionOrPlanTool(tool?: ConvoTool): boolean {
  return isQuestionTool(tool) || isPlanTool(tool)
}

export function waitKindOfTool(tool?: ConvoTool): 'question' | 'plan' | 'approve' | undefined {
  if (!tool) return undefined
  if (isQuestionTool(tool)) return 'question'
  if (isPlanTool(tool)) return 'plan'
  return 'approve'
}

// Parallelizable subagent dispatch calls keep the existing latest-step rule
// when every unfinished call in the run is a subagent dispatch, and are never
// counted as queued behind ordinary tool calls.
export function isParallelSubagentTool(tool?: ConvoTool): boolean {
  return !!tool && (tool.name === 'Agent' || tool.name === 'Task')
}

export function parseIsoMs(ts?: string): number {
  if (!ts) return 0
  const v = Date.parse(ts)
  return Number.isFinite(v) && v > 0 ? v : 0
}

export interface SelectActiveStepOpts {
  /** True when the turn/agent is blocked waiting for user answer or approval. */
  waiting?: boolean
  /** Backend agent kind ('claude' | 'codex' | 'opencode' | 'devin' | 'agy'). */
  agent?: string
  /** Optional backend-provided waiting tool id (e.g. permission request id). */
  waitingToolId?: string
  /** Optional backend-provided waiting tool name (e.g. permission_request.tool_name). */
  waitingToolName?: string
}

export interface ActiveStepResult {
  busy: ConvoPart | undefined
  /** Number of logical tool calls genuinely queued behind actively running/waiting work. */
  queuedCount: number
  /** Unfinished tool parts currently actively running (explicit `running: true`,
   *  parallel subagent dispatches, or the selected active call and its call_group peers). */
  runningParts: ReadonlySet<ConvoPart>
  /** Unfinished tool parts genuinely queued behind active work. */
  queuedParts: ReadonlySet<ConvoPart>
}

function logicalCallKey(p: ConvoPart, fallbackIdx: number): string {
  const tl = p.tool
  if (!tl) return `part:${fallbackIdx}`
  const cg = tl.call_group?.trim()
  if (cg) return `cg:${cg}`
  const id = tl.id?.trim()
  if (id) {
    const d = (tl.detail ?? '').trim()
    return `id:${id}\0${tl.name}\0${d}`
  }
  return `part:${fallbackIdx}`
}

function pickEarliestByStart(pool: readonly ConvoPart[]): ConvoPart {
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
  return best
}

function pickWaitingTool(
  pending: readonly ConvoPart[],
  lastNonTask: ConvoPart | undefined,
  opts: SelectActiveStepOpts,
): ConvoPart {
  // 1. Interactive question / plan confirmation tools always take precedence
  //    (take the latest unanswered one when multiple exist).
  for (let i = pending.length - 1; i >= 0; i--) {
    if (isQuestionOrPlanTool(pending[i].tool)) return pending[i]
  }
  // 2. Backend-indicated waiting tool id or name (e.g. structured permission_request).
  const wantId = opts.waitingToolId?.trim()
  if (wantId) {
    for (let i = pending.length - 1; i >= 0; i--) {
      if (pending[i].tool?.id?.trim() === wantId) return pending[i]
    }
  }
  const wantName = opts.waitingToolName?.trim()
  if (wantName) {
    for (let i = pending.length - 1; i >= 0; i--) {
      if (pending[i].tool?.name === wantName) return pending[i]
    }
  }
  // 3. OpenCode backend (internal/convo/opencode.go OpenTool) identifies the
  //    waiting tool as the last unfinished tool of the latest assistant message.
  if (opts.agent === 'opencode') {
    if (lastNonTask?.tool && !lastNonTask.tool.done) return lastNonTask
    return pending[pending.length - 1]
  }
  // 4. When some tools are explicitly already running (`running: true`) and
  //    others are unstarted (`!running`), an approval wait belongs to an
  //    unstarted pending tool rather than the already-running command.
  const hasRunning = pending.some((p) => !!p.tool?.running)
  const unstarted = hasRunning ? pending.filter((p) => !p.tool?.running && !isParallelSubagentTool(p.tool)) : []
  if (unstarted.length > 0) {
    return unstarted[0]
  }
  // 5. Fallback to default active-step selection.
  if (pending.every((p) => isParallelSubagentTool(p.tool))) {
    return pending[pending.length - 1]
  }
  return pickEarliestByStart(pending)
}

// Single source of truth for picking the active step, classifying running vs
// queued unfinished steps, and computing the logical queued count (shared by
// convoItems.underWay, runningStatusBar.resolveActiveTurnSegment, Work, and
// sidebar waitKind/glance).
export function selectActiveStep(
  steps: readonly ActiveStepInput[],
  opts: SelectActiveStepOpts = {},
): ActiveStepResult {
  const pending: ConvoPart[] = []
  let last: ConvoPart | undefined
  for (let i = 0; i < steps.length; i++) {
    const s = steps[i]
    if ('role' in s) continue
    if (s.tool && isTaskToolName(s.tool.name)) continue
    if (s.tool && !s.tool.done) pending.push(s)
    last = s
  }

  const runningParts = new Set<ConvoPart>()
  const queuedParts = new Set<ConvoPart>()

  if (pending.length === 0) {
    return {
      busy: last?.kind === 'thinking' ? last : undefined,
      queuedCount: 0,
      runningParts,
      queuedParts,
    }
  }

  let busy: ConvoPart
  if (opts.waiting) {
    busy = pickWaitingTool(pending, last, opts)
  } else if (pending.length === 1) {
    busy = pending[0]
  } else {
    const runningOnes = pending.filter((p) => !!p.tool?.running)
    const pool = runningOnes.length > 0 ? runningOnes : pending
    if (pool.every((p) => isParallelSubagentTool(p.tool))) {
      busy = pool[pool.length - 1]
    } else {
      busy = pickEarliestByStart(pool)
    }
  }

  // Classify every unfinished tool into runningParts vs queuedParts:
  // - Explicitly running tools (`running: true`) are running (not queued).
  // - Parallel subagent dispatches (Agent/Task) are running (not queued).
  // - When not waiting, `busy` itself is running (not queued).
  // - Any unfinished tool sharing a non-empty `call_group` with a running or
  //   waiting tool belongs to the same invocation (not queued separately).
  const activeCallGroups = new Set<string>()
  const busyGroup = busy.tool?.call_group?.trim()
  if (busyGroup) activeCallGroups.add(busyGroup)

  for (const p of pending) {
    const tl = p.tool
    if (!tl) continue
    if (opts.waiting && p === busy) continue
    if (tl.running || isParallelSubagentTool(tl) || (!opts.waiting && p === busy)) {
      runningParts.add(p)
      const cg = tl.call_group?.trim()
      if (cg) activeCallGroups.add(cg)
    }
  }

  // Second pass: include call_group peers of running tools in runningParts, and
  // put remaining non-active unfinished tools into queuedParts.
  const queuedCallKeys = new Set<string>()
  for (let i = 0; i < pending.length; i++) {
    const p = pending[i]
    const tl = p.tool
    if (!tl) continue
    if (opts.waiting && p === busy) continue
    const cg = tl.call_group?.trim()
    if (runningParts.has(p)) continue
    if (cg && activeCallGroups.has(cg)) {
      if (!opts.waiting || (busyGroup && cg !== busyGroup)) {
        runningParts.add(p)
      }
      continue
    }
    queuedParts.add(p)
    queuedCallKeys.add(logicalCallKey(p, i))
  }

  return {
    busy,
    queuedCount: queuedCallKeys.size,
    runningParts,
    queuedParts,
  }
}
