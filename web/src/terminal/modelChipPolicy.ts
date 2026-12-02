// Pure policy helpers for model chip visibility and selection on new/unmessaged
// sessions across agent kinds (OpenCode, Claude Code, Codex, Antigravity, Devin).

export function canSwitchModel(opts: {
  bound: boolean
  notClaude: boolean
  codex: boolean
  agy: boolean
  opencode: boolean
  devin?: boolean
  pi?: boolean
  convoStatus?: string
  agentStatus?: string
  other?: boolean
}): boolean {
  if (!opts.bound || opts.other || opts.pi) return false
  if (opts.agentStatus !== 'idle' && opts.agentStatus !== 'done') return false
  // OpenCode only creates a session record (ses_...) when the first prompt is
  // submitted; Claude Code, Codex, Antigravity, and Devin can all switch models
  // on fresh pre-first-message sessions directly in their terminal UI.
  if (opts.opencode) return opts.convoStatus === 'ready'
  return !opts.notClaude || opts.codex || opts.agy || !!opts.devin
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
  devin?: boolean
  pi?: boolean
  convoStatus?: string
  metaEffort?: string
  agentStatus?: string
  other?: boolean
}): boolean {
  if (!opts.bound || opts.other || opts.pi) return false
  if (opts.agentStatus !== 'idle' && opts.agentStatus !== 'done') return false
  if (opts.opencode) return opts.convoStatus === 'ready'
  return (!opts.notClaude && !!opts.metaEffort) || opts.agy || !!opts.devin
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

export type ModelSource = 'log' | 'screen' | 'cmdline'

export interface ModelChipView {
  visible: boolean
  clickable: boolean
  locked: boolean
  model?: string
  useDefaultLabel: boolean
  showDefaultExplain: boolean
}

export function modelChipView(opts: {
  metaModel?: string
  modelNow?: string
  hasModelSwitch: boolean
  hasLockedNote?: boolean
}): ModelChipView {
  const model = opts.modelNow || opts.metaModel || undefined
  const locked = !opts.hasModelSwitch && !!opts.hasLockedNote
  const visible = !!model || opts.hasModelSwitch || locked
  const useDefaultLabel = visible && !model
  const showDefaultExplain = useDefaultLabel && !locked
  return {
    visible,
    clickable: opts.hasModelSwitch || locked,
    locked,
    model,
    useDefaultLabel,
    showDefaultExplain,
  }
}

// Before the first message, only confirmed sources (log, live screen, process
// cmdline, or an explicit user switch) may mark a picker row as "current".
// Unknown models (no shownModel) must NOT mark a row as current — otherwise
// clicking that row leaves modelMoved === false and disables the Apply button.
export function canMarkModelAsCurrent(shownModel?: string, _source?: ModelSource): boolean {
  return !!shownModel
}
