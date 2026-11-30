// Pure policy helpers for model chip visibility and selection on new/unmessaged
// sessions across agent kinds (OpenCode, Claude Code, Codex, Antigravity, Devin).

export function canSwitchModel(opts: {
  bound: boolean
  notClaude: boolean
  codex: boolean
  agy: boolean
  opencode: boolean
  convoStatus?: string
  agentStatus?: string
  other?: boolean
}): boolean {
  if (!opts.bound || opts.other) return false
  if (opts.agentStatus !== 'idle' && opts.agentStatus !== 'done') return false
  // OpenCode only creates a session record (ses_...) when the first prompt is
  // submitted; until then POST /api/session/{id}/model has no target session,
  // so model switching is enabled once the session is ready.
  if (opts.opencode) return opts.convoStatus === 'ready'
  return !opts.notClaude || opts.codex || opts.agy
}

// True when a newly started OpenCode TUI has not created a session record yet:
// show the default model chip, and opening it explains that model switching
// becomes available after the first message instead of showing a failing picker.
export function isOpenCodeModelPendingSession(opts: {
  bound: boolean
  opencode: boolean
  convoStatus?: string
  reason?: string
  other?: boolean
}): boolean {
  return opts.bound && !opts.other && opts.opencode && opts.convoStatus === 'none' && opts.reason === 'no_log'
}

export function canSwitchEffort(opts: {
  bound: boolean
  notClaude: boolean
  agy: boolean
  opencode: boolean
  convoStatus?: string
  metaEffort?: string
  agentStatus?: string
  other?: boolean
}): boolean {
  if (!opts.bound || opts.other) return false
  if (opts.agentStatus !== 'idle' && opts.agentStatus !== 'done') return false
  if (opts.opencode) return opts.convoStatus === 'ready'
  return (!opts.notClaude && !!opts.metaEffort) || opts.agy
}

export function shouldShowRuns(opts: {
  status: string
  reason?: string
  hasMeta: boolean
  metaModel?: string
  hasModelSwitch: boolean
}): boolean {
  if (opts.status === 'ready' && opts.hasMeta) return true
  return opts.status === 'none' && opts.reason === 'no_log' && (opts.hasModelSwitch || !!opts.metaModel)
}

export type ModelSource = 'log' | 'screen' | 'cmdline' | 'config'

export interface ModelChipView {
  visible: boolean
  clickable: boolean
  locked: boolean
  model?: string
  useDefaultLabel: boolean
  isDefaultGuess: boolean
  showDefaultExplain: boolean
}

export function modelChipView(opts: {
  metaModel?: string
  metaModelSource?: ModelSource
  modelNow?: string
  hasModelSwitch: boolean
  hasLockedNote?: boolean
}): ModelChipView {
  const model = opts.modelNow || opts.metaModel || undefined
  const locked = !opts.hasModelSwitch && !!opts.hasLockedNote
  const visible = !!model || opts.hasModelSwitch || locked
  const useDefaultLabel = visible && !model
  // Source 3 ("config") is speculative (may be overridden by env/flags/account);
  // an explicit in-session pick (modelNow) supersedes it.
  const isDefaultGuess = !opts.modelNow && !!opts.metaModel && opts.metaModelSource === 'config'
  const showDefaultExplain = useDefaultLabel && !locked
  return {
    visible,
    clickable: opts.hasModelSwitch || locked,
    locked,
    model,
    useDefaultLabel,
    isDefaultGuess,
    showDefaultExplain,
  }
}

// Before the first message, only confirmed sources (log, live screen, process
// cmdline, or an explicit user switch) may mark a picker row as "current".
// Speculative config defaults ("config") and unknown models must NOT mark a row
// as current — otherwise clicking that row leaves modelMoved === false and
// disables the Apply button.
export function canMarkModelAsCurrent(shownModel?: string, source?: ModelSource): boolean {
  if (!shownModel) return false
  return source !== 'config'
}
