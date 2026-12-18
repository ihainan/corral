import { normalizeSendText } from './sendText'
import type { SessionPersistence } from './wheelPolicy'

export type KnownAgentKind = 'claude' | 'codex' | 'opencode' | 'agy' | 'devin' | 'pi'

export interface ComposerMultilineContext {
  persistence?: SessionPersistence
  // True when gateway multiplexer metadata is fresh for the active connection
  // (received on the current WebSocket and not marked lost). Missing or false
  // fails closed for tmux/herdr sessions and prompts before multiline send.
  metaFresh?: boolean
  // Foreground command reported by the gateway (e.g. tmux pane_current_command
  // or herdr foreground process name when present).
  focusedCmd?: string
  // Foreground agent reported by the gateway (herdr/tmux focused_agent).
  focusedAgent?: string
  // Optional bash version string (e.g. "4.4.20", "5.2.21"). Bash 4.x/5.0
  // leaves bracketed paste disabled by default; when version is unavailable,
  // bash is treated as bracketed-paste enabled.
  bashVersion?: string
  // True only when CORRAL_EXITED_AGENTS is enabled on the server. When false
  // (default), behavior matches baseline b2267e81 exactly (Review P1-新7).
  exitedAgentsEnabled?: boolean
}

export interface ComposerPayloadPlan {
  normalized: string
  payload: string
  lineCount: number
  needsConfirm: boolean
}

export interface MuxSummaryLike {
  t: 'herdr' | 'tmux'
  focused_agent?: string
  focused_cmd?: string
  scan_seq?: number
  fg_input_seq?: number
  lost?: boolean
}

// Returns true when terminal input contains a key that commonly starts, stops,
// or suspends a foreground program: Enter (\r or \n / Ctrl+J), Ctrl+C (0x03),
// Ctrl+D (0x04), or Ctrl+Z (0x1a).
export function containsForegroundChangeInput(data: string | Uint8Array): boolean {
  if (typeof data === 'string') {
    for (let i = 0; i < data.length; i++) {
      const c = data.charCodeAt(i)
      if (c === 0x0d || c === 0x0a || c === 0x03 || c === 0x04 || c === 0x1a) return true
    }
    return false
  }
  for (let i = 0; i < data.length; i++) {
    const b = data[i]
    if (b === 0x0d || b === 0x0a || b === 0x03 || b === 0x04 || b === 0x1a) return true
  }
  return false
}

// Tracks whether multiplexer foreground metadata (tmux/herdr) is fresh relative
// to foreground-changing inputs sent from the browser. Fails closed after Enter,
// Ctrl+C, Ctrl+D, or Ctrl+Z until a summary generated AFTER that input arrives.
export interface MuxForegroundFreshness {
  hasSummary: boolean
  maxScanSeq: number
  maxAckedInputSeq: number
  stale: boolean
  staleAfterScanSeq: number
  requiredInputSeq: number
  tracksInputSeq: boolean
}

export function createMuxForegroundFreshness(): MuxForegroundFreshness {
  return {
    hasSummary: false,
    maxScanSeq: 0,
    maxAckedInputSeq: 0,
    stale: false,
    staleAfterScanSeq: 0,
    requiredInputSeq: 0,
    tracksInputSeq: false,
  }
}

export function isMuxForegroundFresh(state: MuxForegroundFreshness): boolean {
  return state.hasSummary && !state.stale
}

export function onMuxHello(helloInputSeq?: number): MuxForegroundFreshness {
  const hasSeq = typeof helloInputSeq === 'number' && Number.isFinite(helloInputSeq) && helloInputSeq >= 0
  return {
    hasSummary: false,
    maxScanSeq: 0,
    maxAckedInputSeq: hasSeq ? helloInputSeq : 0,
    stale: false,
    staleAfterScanSeq: 0,
    requiredInputSeq: hasSeq ? helloInputSeq : 0,
    tracksInputSeq: hasSeq,
  }
}

export function onMuxTriggerInput(state: MuxForegroundFreshness): MuxForegroundFreshness {
  return {
    ...state,
    stale: true,
    staleAfterScanSeq: state.maxScanSeq,
    requiredInputSeq: Math.max(state.maxAckedInputSeq, state.requiredInputSeq) + 1,
  }
}

export function onMuxInputRejected(state: MuxForegroundFreshness, fgRejected?: boolean): MuxForegroundFreshness {
  if (!fgRejected) return state
  return {
    ...state,
    requiredInputSeq: Math.max(state.maxAckedInputSeq, state.requiredInputSeq - 1),
  }
}

export function onMuxSummary(state: MuxForegroundFreshness, sum: MuxSummaryLike): MuxForegroundFreshness {
  const scanSeq = typeof sum.scan_seq === 'number' && Number.isFinite(sum.scan_seq) && sum.scan_seq > 0 ? sum.scan_seq : undefined
  const hasFieldInputSeq =
    typeof sum.fg_input_seq === 'number' && Number.isFinite(sum.fg_input_seq) && sum.fg_input_seq >= 0
  const tracksInputSeq = state.tracksInputSeq || hasFieldInputSeq
  const inputSeq = hasFieldInputSeq ? sum.fg_input_seq! : tracksInputSeq ? 0 : undefined

  const maxScanSeq = scanSeq !== undefined ? Math.max(state.maxScanSeq, scanSeq) : state.maxScanSeq
  const maxAckedInputSeq = inputSeq !== undefined ? Math.max(state.maxAckedInputSeq, inputSeq) : state.maxAckedInputSeq

  if (sum.lost) {
    return {
      ...state,
      hasSummary: false,
      maxScanSeq,
      maxAckedInputSeq,
      tracksInputSeq,
    }
  }

  let stale = state.stale
  if (tracksInputSeq) {
    const inputCovered = (inputSeq ?? 0) >= state.requiredInputSeq
    const scanNewer = !state.stale || scanSeq === undefined || scanSeq > state.staleAfterScanSeq
    stale = !(inputCovered && scanNewer)
  } else if (state.stale) {
    stale = !(scanSeq !== undefined && scanSeq > state.staleAfterScanSeq)
  }

  return {
    ...state,
    hasSummary: true,
    maxScanSeq,
    maxAckedInputSeq,
    stale,
    tracksInputSeq,
  }
}

// Builds a ComposerMultilineContext from live Terminal state so both tmux and
// herdr sessions ignore outer-terminal bracketedPasteMode and fail closed when
// gateway metadata is absent, stale, or lost.
export function composerMultilineContext(opts: {
  persistence?: SessionPersistence
  herdr?: MuxSummaryLike | null
  herdrFresh?: boolean
  tmux?: MuxSummaryLike | null
  tmuxFresh?: boolean
  exitedAgentsEnabled?: boolean
}): ComposerMultilineContext {
  const persistence = opts.persistence ?? (opts.herdr ? 'herdr' : opts.tmux ? 'tmux' : undefined)
  if (persistence === 'tmux') {
    const sum = opts.tmux
    const fresh = !!sum && !sum.lost && !!opts.tmuxFresh
    return {
      persistence: 'tmux',
      metaFresh: fresh,
      focusedCmd: fresh ? sum.focused_cmd : undefined,
      focusedAgent: fresh ? sum.focused_agent : undefined,
      exitedAgentsEnabled: !!opts.exitedAgentsEnabled,
    }
  }
  if (persistence === 'herdr') {
    const sum = opts.herdr
    const fresh = !!sum && !sum.lost && !!opts.herdrFresh
    return {
      persistence: 'herdr',
      metaFresh: fresh,
      focusedCmd: fresh ? sum.focused_cmd : undefined,
      focusedAgent: fresh ? sum.focused_agent : undefined,
      exitedAgentsEnabled: !!opts.exitedAgentsEnabled,
    }
  }
  return { persistence, exitedAgentsEnabled: !!opts.exitedAgentsEnabled }
}

const KNOWN_AGENT_ALIASES: Record<string, KnownAgentKind> = {
  claude: 'claude',
  'claude-code': 'claude',
  claude_code: 'claude',
  'claude code': 'claude',
  codex: 'codex',
  'codex-cli': 'codex',
  codex_cli: 'codex',
  opencode: 'opencode',
  'open-code': 'opencode',
  open_code: 'opencode',
  'open code': 'opencode',
  agy: 'agy',
  antigravity: 'agy',
  'antigravity-cli': 'agy',
  antigravity_cli: 'agy',
  devin: 'devin',
  'devin-cli': 'devin',
  devin_cli: 'devin',
  pi: 'pi',
  'pi-coding-agent': 'pi',
  pi_coding_agent: 'pi',
}

const AGENT_JS_RUNTIMES = new Set(['node', 'nodejs', 'bun', 'deno'])
const CLAUDE_VERSION_COMM_RE = /^\d+\.\d+(?:\.\d+)?(?:[-+][a-z0-9._-]+)?$/
const VERSIONED_BASH_RE = /^bash-?(\d+(?:\.\d+)?)$/
const MAJOR_MINOR_RE = /^(\d+)(?:\.(\d+))?/

function normalizeCommandName(raw?: string): string {
  const trimmed = (raw ?? '').trim()
  if (!trimmed) return ''
  const slash = Math.max(trimmed.lastIndexOf('/'), trimmed.lastIndexOf('\\'))
  const base = slash >= 0 ? trimmed.slice(slash + 1) : trimmed
  return base.replace(/^-+/, '').toLowerCase()
}

export function normalizeKnownAgent(raw?: string): KnownAgentKind | null {
  const s = (raw ?? '').trim().toLowerCase()
  if (!s) return null
  return Object.hasOwn(KNOWN_AGENT_ALIASES, s) ? KNOWN_AGENT_ALIASES[s] : null
}

function bashVersionSupportsBracketedPaste(version?: string): boolean {
  const s = (version ?? '').trim().replace(/^v/i, '')
  if (!s) return true
  const m = MAJOR_MINOR_RE.exec(s)
  if (!m) return true
  const major = Number(m[1])
  const minor = m[2] !== undefined ? Number(m[2]) : undefined
  // GNU Readline enabled bracketed paste by default in 8.1 (Bash 5.1).
  if (major < 5) return false
  if (major === 5 && minor !== undefined && minor < 1) return false
  return true
}

function isInteractiveSafeShell(cmd: string, bashVersion?: string): boolean {
  if (cmd === 'zsh' || cmd === 'fish') return true
  if (cmd === 'bash') return bashVersionSupportsBracketedPaste(bashVersion)
  const vm = VERSIONED_BASH_RE.exec(cmd)
  if (vm) {
    return bashVersionSupportsBracketedPaste(vm[1]) && bashVersionSupportsBracketedPaste(bashVersion)
  }
  return false
}

function isAgentRuntimeCmd(cmd: string, agent: KnownAgentKind): boolean {
  if (AGENT_JS_RUNTIMES.has(cmd)) return true
  // Claude Code's native Linux binary sets /proc/<pid>/comm to its semver
  // string (e.g. "2.1.76"), which tmux reports in pane_current_command.
  if (agent === 'claude' && CLAUDE_VERSION_COMM_RE.test(cmd)) return true
  return false
}

function isWrapperShellCmd(cmd: string): boolean {
  return cmd === 'sh' || cmd === 'dash' || cmd === 'ash'
}

// Returns true when gateway metadata for a tmux/herdr session proves the
// focused pane is running an interactive shell (bash/zsh/fish) or a known
// agent CLI that enables bracketed paste. Unknown, missing, or stale metadata
// fails closed (returns false).
export function muxForegroundSupportsBracketedPaste(ctx?: ComposerMultilineContext): boolean {
  if (!ctx || !ctx.metaFresh) return false
  const cmd = normalizeCommandName(ctx.focusedCmd)
  const agent = normalizeKnownAgent(ctx.focusedAgent)
  if (cmd) {
    if (isInteractiveSafeShell(cmd, ctx.bashVersion)) return true
    if (normalizeKnownAgent(cmd) !== null) return true
    if (agent !== null) {
      if (isAgentRuntimeCmd(cmd, agent)) return true
      // P1-新7 / P1-12: Only allow wrapper shell (sh/dash/ash) pass-through when
      // CORRAL_EXITED_AGENTS is explicitly enabled (where backend only publishes
      // focusedAgent after verifying foreground membership on this scan).
      if (ctx.exitedAgentsEnabled && ctx.persistence === 'tmux' && isWrapperShellCmd(cmd)) {
        return true
      }
    }
    return false
  }
  // P1-新7: When CORRAL_EXITED_AGENTS is OFF (default), preserve exact baseline
  // b2267e81 behavior (empty focused_cmd falls back to agent !== null). When ON,
  // fail closed for empty focused_cmd in tmux.
  if (ctx.exitedAgentsEnabled && ctx.persistence === 'tmux') return false
  return agent !== null
}

// Prepares text from the terminal composer for delivery to the PTY.
//
// Plain (non-persistent) sessions rely on xterm's bracketedPasteMode directly.
// In tmux and herdr sessions, the multiplexer always keeps bracketed paste
// enabled on the outer terminal, so term.modes.bracketedPasteMode does not
// reflect whether the focused pane's foreground program actually handles it.
// For those sessions, confirmation is decided from gateway foreground metadata
// instead, while outer-wire 200~/201~ wrapping still follows bracketedPasteMode.
export function planComposerSend(
  text: string,
  submit: boolean,
  bracketedPasteMode: boolean,
  ctx?: ComposerMultilineContext,
): ComposerPayloadPlan {
  const normalized = normalizeSendText(text)
  const hasNewline = normalized.includes('\n')
  const lineCount = normalized ? normalized.split('\n').length : 0
  let payload = normalized.replace(/\n/g, '\r')
  if (payload && bracketedPasteMode) payload = '\x1b[200~' + payload + '\x1b[201~'
  if (submit) payload += '\r'
  const isMux = ctx?.persistence === 'tmux' || ctx?.persistence === 'herdr'
  const pasteProtected = isMux ? muxForegroundSupportsBracketedPaste(ctx) : bracketedPasteMode
  return {
    normalized,
    payload,
    lineCount,
    needsConfirm: hasNewline && !pasteProtected,
  }
}
