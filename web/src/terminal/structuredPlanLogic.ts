import type { ConvoPermissionRequest } from './conversation'

// Pure helpers for structured Claude Code ExitPlanMode confirmation cards.

export type ExitPlanApproveMode = 'acceptEdits' | 'default' | 'auto' | 'bypassPermissions'
export type ExitPlanChoiceId = ExitPlanApproveMode | 'keep_planning'

export type ExitPlanLabelKey =
  | 'permHook.planApproveAcceptEdits'
  | 'permHook.planApproveManual'
  | 'permHook.planApproveAuto'
  | 'permHook.planApproveBypass'
  | 'permHook.planKeepPlanning'

export type ExitPlanHintKey = 'convo.askDanger'

export interface ExitPlanOption {
  id: ExitPlanChoiceId
  behavior: 'allow' | 'deny'
  mode?: ExitPlanApproveMode
  labelKey: ExitPlanLabelKey
  hintKey?: ExitPlanHintKey
  risky?: boolean
}

export interface StructuredPlanRequest {
  plan: string
  planFilePath?: string
  /** True when corrald truncated an oversized (>256 KiB) plan to its head; the rest is in the terminal. */
  planTruncated: boolean
  /** True when the plan is long enough to start collapsed with an expand toggle. */
  collapsible: boolean
  /** Markdown preview shown while collapsed (safe with fenced code blocks). */
  preview: string
  totalChars: number
  totalLines: number
  options: ExitPlanOption[]
}

export interface ExitPlanDecisionPayload {
  behavior: 'allow' | 'deny'
  mode?: ExitPlanApproveMode
  message?: string
}

export const PLAN_COLLAPSE_CHARS = 1200
export const PLAN_COLLAPSE_LINES = 24
export const PLAN_PREVIEW_CHARS = 1000
export const PLAN_PREVIEW_LINES = 18

function normalizeExitPlanMode(raw: unknown): ExitPlanApproveMode | null {
  if (typeof raw !== 'string') return null
  switch (raw.trim()) {
    case 'default':
    case 'manual':
      return 'default'
    case 'acceptEdits':
      return 'acceptEdits'
    case 'auto':
      return 'auto'
    case 'bypassPermissions':
      return 'bypassPermissions'
    default:
      return null
  }
}

function optionForApproveMode(mode: ExitPlanApproveMode): ExitPlanOption {
  switch (mode) {
    case 'bypassPermissions':
      return {
        id: 'bypassPermissions',
        behavior: 'allow',
        mode: 'bypassPermissions',
        labelKey: 'permHook.planApproveBypass',
        hintKey: 'convo.askDanger',
        risky: true,
      }
    case 'auto':
      return {
        id: 'auto',
        behavior: 'allow',
        mode: 'auto',
        labelKey: 'permHook.planApproveAuto',
      }
    case 'acceptEdits':
      return {
        id: 'acceptEdits',
        behavior: 'allow',
        mode: 'acceptEdits',
        labelKey: 'permHook.planApproveAcceptEdits',
      }
    case 'default':
      return {
        id: 'default',
        behavior: 'allow',
        mode: 'default',
        labelKey: 'permHook.planApproveManual',
      }
  }
}

const KEEP_PLANNING_OPTION: ExitPlanOption = {
  id: 'keep_planning',
  behavior: 'deny',
  labelKey: 'permHook.planKeepPlanning',
}

// Resolve the ExitPlanMode choices matching Claude Code 2.1.334's terminal dialog:
//   - bypassPermissions available: Bypass permissions / Manually approve edits / Keep planning
//   - auto mode available:         Auto mode / Manually approve edits / Keep planning
//   - default:                     Auto-accept edits / Manually approve edits / Keep planning
// If permission_suggestions explicitly includes both auto/bypass and acceptEdits,
// keep acceptEdits as an explicit option as well.
export function resolveExitPlanOptions(req: ConvoPermissionRequest): ExitPlanOption[] {
  const suggested: ExitPlanApproveMode[] = []
  if (Array.isArray(req.permission_suggestions)) {
    for (const item of req.permission_suggestions) {
      if (!item || typeof item !== 'object' || item.type !== 'setMode') continue
      const m = normalizeExitPlanMode(item.mode)
      if (m && !suggested.includes(m)) {
        suggested.push(m)
      }
    }
  }

  const available: ExitPlanApproveMode[] = []
  if (Array.isArray(req.available_modes)) {
    for (const item of req.available_modes) {
      const m = normalizeExitPlanMode(item)
      if (m && !available.includes(m)) {
        available.push(m)
      }
    }
  }

  const modes: ExitPlanApproveMode[] = []
  const hasSuggestedPrimary = suggested.some((m) => m !== 'default')

  if (hasSuggestedPrimary) {
    if (suggested.includes('bypassPermissions')) {
      modes.push('bypassPermissions')
      if (suggested.includes('acceptEdits')) modes.push('acceptEdits')
    } else if (suggested.includes('auto')) {
      modes.push('auto')
      if (suggested.includes('acceptEdits')) modes.push('acceptEdits')
    } else if (suggested.includes('acceptEdits')) {
      modes.push('acceptEdits')
    }
  } else if (available.includes('bypassPermissions')) {
    modes.push('bypassPermissions')
  } else if (available.includes('auto')) {
    modes.push('auto')
  } else {
    modes.push('acceptEdits')
  }

  if (!modes.includes('default')) {
    modes.push('default')
  }

  return [...modes.map(optionForApproveMode), KEEP_PLANNING_OPTION]
}

// Build a Markdown-safe head preview for long plans, closing any open fenced
// code block so the collapsed preview renders cleanly.
export function buildPlanPreview(
  plan: string,
  maxChars = PLAN_PREVIEW_CHARS,
  maxLines = PLAN_PREVIEW_LINES,
): string {
  const normalized = plan.replace(/\r\n?/g, '\n')
  const lines = normalized.split('\n')
  let out = lines.length > maxLines ? lines.slice(0, maxLines).join('\n') : normalized
  if (out.length > maxChars) {
    out = out.slice(0, maxChars).replace(/\s+$/, '')
  }

  let openFence: string | null = null
  for (const line of out.split('\n')) {
    const m = /^\s{0,3}(`{3,}|~{3,})/.exec(line)
    if (!m) continue
    const mark = m[1]
    if (!openFence) {
      openFence = mark
    } else if (mark[0] === openFence[0] && mark.length >= openFence.length) {
      openFence = null
    }
  }
  if (openFence) {
    out += '\n' + openFence
  }
  return out + '\n\n…'
}

// Parse a main-agent ExitPlanMode PermissionRequest into a structured plan card
// view; returns null for non-ExitPlanMode tools or subagent requests.
export function parseStructuredPlanRequest(
  req: ConvoPermissionRequest | undefined | null,
): StructuredPlanRequest | null {
  if (!req || req.tool_name !== 'ExitPlanMode') return null
  if (typeof req.agent_id === 'string' && req.agent_id.trim() !== '') return null

  let plan = ''
  let planFilePath: string | undefined
  if (req.tool_input && typeof req.tool_input === 'object' && !Array.isArray(req.tool_input)) {
    const inp = req.tool_input as { plan?: unknown; planFilePath?: unknown }
    if (typeof inp.plan === 'string') {
      plan = inp.plan
    }
    if (typeof inp.planFilePath === 'string' && inp.planFilePath.trim()) {
      planFilePath = inp.planFilePath.trim()
    }
  }

  const totalChars = plan.length
  const totalLines = plan === '' ? 0 : plan.replace(/\r\n?/g, '\n').split('\n').length
  const collapsible = totalChars > PLAN_COLLAPSE_CHARS || totalLines > PLAN_COLLAPSE_LINES

  return {
    plan,
    ...(planFilePath ? { planFilePath } : {}),
    planTruncated: Boolean(req.plan_truncated),
    collapsible,
    preview: collapsible ? buildPlanPreview(plan) : plan,
    totalChars,
    totalLines,
    options: resolveExitPlanOptions(req),
  }
}

export function buildExitPlanDecisionPayload(
  option: ExitPlanOption,
  feedback?: string,
): ExitPlanDecisionPayload {
  if (option.behavior === 'allow') {
    return {
      behavior: 'allow',
      mode: option.mode ?? 'default',
    }
  }
  const clean = typeof feedback === 'string' ? feedback.trim() : ''
  return {
    behavior: 'deny',
    ...(clean ? { message: clean } : {}),
  }
}
