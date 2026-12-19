export interface ReadonlyApprovalSummary {
  complete: boolean
  tool_name?: string
  command?: string
  cwd?: string
  source?: 'agy_log' | 'devin_db' | 'none' | string
}

export interface ReadonlyApprovalScreenFields {
  approval_readonly?: boolean
  approval_readonly_reason?: string
  approval_summary?: ReadonlyApprovalSummary | null
}

export interface NormalizedReadonlyApprovalSummary {
  complete: boolean
  toolName: string
  command: string
  cwd: string
  source: string
}

// Determines whether an approval prompt must be rendered as an A+ read-only
// card (no approve/deny/choice controls, only "Open terminal").
//
// Antigravity and Devin switch unconditionally in Phase A; OpenCode 2.0-2.4
// standalone, unverified versions, evidence-conflict cases, and Phase 4 v2
// Claude Code / Codex dialogs without a unique pending call_id (e.g.
// missing_call_id / ambiguous_call_id) are flagged by the server via
// approval_readonly=true.
export function shouldShowReadonlyApproval(
  agent: string | undefined,
  screen: ReadonlyApprovalScreenFields | null | undefined,
): boolean {
  if (screen?.approval_readonly === true) {
    return true
  }
  const kind = (agent ?? '').trim().toLowerCase()
  if (kind === 'agy' || kind === 'antigravity' || kind === 'devin') {
    return true
  }
  return false
}

// Normalizes server-supplied trustworthy approval summary fields. Returns
// complete=false whenever trustworthy full tool/command text is missing, and
// never backfills from other calls or clipped screen text.
export function normalizeReadonlySummary(
  summary: ReadonlyApprovalSummary | null | undefined,
): NormalizedReadonlyApprovalSummary {
  if (!summary || summary.complete !== true) {
    return {
      complete: false,
      toolName: '',
      command: '',
      cwd: '',
      source: summary?.source ?? 'none',
    }
  }
  const toolName = typeof summary.tool_name === 'string' ? summary.tool_name.trim() : ''
  const command = typeof summary.command === 'string' ? summary.command.replace(/\r\n/g, '\n') : ''
  const cwd = typeof summary.cwd === 'string' ? summary.cwd.trim() : ''
  if (!toolName || !command.trim()) {
    return {
      complete: false,
      toolName: '',
      command: '',
      cwd: '',
      source: 'none',
    }
  }
  return {
    complete: true,
    toolName,
    command,
    cwd,
    source: summary.source ?? 'none',
  }
}

// Resolves the pane target when jumping from chat to the terminal view:
// prefers the entry's own pane, and falls back to the conversation's live
// bound pane (e.g. tmux sessions opened without ?pane= that later bound to %3).
export function resolveOpenTerminalPane(
  entryPane: string | undefined,
  boundPane: string | undefined,
): string | undefined {
  const ep = typeof entryPane === 'string' ? entryPane.trim() : ''
  if (ep) return ep
  const bp = typeof boundPane === 'string' ? boundPane.trim() : ''
  return bp || undefined
}
