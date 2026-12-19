export interface ReadonlyApprovalCandidate {
  tool_name: string
  command?: string
  cwd?: string
}

export interface ReadonlyApprovalAskOption {
  label: string
  description?: string
}

export interface ReadonlyApprovalAsk {
  header?: string
  question: string
  multi?: boolean
  options?: ReadonlyApprovalAskOption[]
  cut?: boolean
}

export interface ReadonlyApprovalSummary {
  complete: boolean
  tool_name?: string
  command?: string
  cwd?: string
  candidates?: ReadonlyApprovalCandidate[]
  asks?: ReadonlyApprovalAsk[]
  source?: 'agy_log' | 'devin_db' | 'none' | string
}

export interface ReadonlyApprovalScreenFields {
  approval_readonly?: boolean
  approval_readonly_reason?: string
  approval_summary?: ReadonlyApprovalSummary | null
}

export interface NormalizedReadonlyApprovalCandidate {
  toolName: string
  command: string
  cwd: string
}

export interface NormalizedReadonlyApprovalAsk {
  header: string
  question: string
  multi: boolean
  options: { label: string; description: string }[]
  cut: boolean
}

export interface NormalizedReadonlyApprovalSummary {
  complete: boolean
  toolName: string
  command: string
  cwd: string
  candidates: NormalizedReadonlyApprovalCandidate[]
  asks: NormalizedReadonlyApprovalAsk[]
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

function normalizeCandidates(raw: ReadonlyApprovalCandidate[] | undefined): NormalizedReadonlyApprovalCandidate[] {
  if (!Array.isArray(raw) || raw.length === 0) return []
  const out: NormalizedReadonlyApprovalCandidate[] = []
  for (const item of raw) {
    if (!item || typeof item !== 'object') continue
    const toolName = typeof item.tool_name === 'string' ? item.tool_name.trim() : ''
    if (!toolName) continue
    const command = typeof item.command === 'string' ? item.command.replace(/\r\n/g, '\n').trim() : ''
    const cwd = typeof item.cwd === 'string' ? item.cwd.trim() : ''
    out.push({ toolName, command, cwd })
    if (out.length >= 8) break
  }
  return out
}

function normalizeAsks(raw: ReadonlyApprovalAsk[] | undefined): NormalizedReadonlyApprovalAsk[] {
  if (!Array.isArray(raw) || raw.length === 0) return []
  const out: NormalizedReadonlyApprovalAsk[] = []
  for (const item of raw) {
    if (!item || typeof item !== 'object') continue
    const question = typeof item.question === 'string' ? item.question.replace(/\r\n/g, '\n').trim() : ''
    if (!question) continue
    const header = typeof item.header === 'string' ? item.header.trim() : ''
    const options: { label: string; description: string }[] = []
    if (Array.isArray(item.options)) {
      for (const opt of item.options) {
        if (!opt || typeof opt !== 'object') continue
        const label = typeof opt.label === 'string' ? opt.label.trim() : ''
        if (!label) continue
        const description = typeof opt.description === 'string' ? opt.description.trim() : ''
        options.push({ label, description })
        if (options.length >= 12) break
      }
    }
    out.push({ header, question, multi: !!item.multi, options, cut: !!item.cut })
    if (out.length >= 4) break
  }
  return out
}

// Normalizes server-supplied trustworthy approval summary fields. Returns
// complete=false whenever trustworthy full tool/command text is missing, and
// never backfills from other calls or clipped screen text. When multiple tools
// are pending concurrently (`complete === false` with `candidates.length > 1`),
// preserves the candidate list without fabricating a single command.
export function normalizeReadonlySummary(
  summary: ReadonlyApprovalSummary | null | undefined,
): NormalizedReadonlyApprovalSummary {
  const candidates = normalizeCandidates(summary?.candidates)
  const asks = normalizeAsks(summary?.asks)
  if (!summary || summary.complete !== true) {
    return {
      complete: false,
      toolName: '',
      command: '',
      cwd: '',
      candidates,
      asks,
      source: summary?.source ?? 'none',
    }
  }
  const toolName = typeof summary.tool_name === 'string' ? summary.tool_name.trim() : ''
  const command = typeof summary.command === 'string' ? summary.command.replace(/\r\n/g, '\n') : ''
  const cwd = typeof summary.cwd === 'string' ? summary.cwd.trim() : ''
  if (!toolName || (!command.trim() && asks.length === 0)) {
    return {
      complete: false,
      toolName: '',
      command: '',
      cwd: '',
      candidates,
      asks,
      source: 'none',
    }
  }
  return {
    complete: true,
    toolName,
    command,
    cwd,
    candidates,
    asks,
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
