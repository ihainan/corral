// Pure session naming, validation, and key-migration helpers (tested in web/scripts).

// Matches backend herdrNameRE: herdr session names stay restricted to this safe subset.
export const MUX_NAME_RE = /^[A-Za-z0-9_-]{1,64}$/

export const TMUX_NAME_MAX_BYTES = 256
export const TMUX_SOCKET_NAME_RE = /^[A-Za-z0-9_.-]{1,64}$/
export const TMUX_SOCKET_PATH_MAX_BYTES = 100

const utf8ByteLength = (s: string): number => new TextEncoder().encode(s).length

export type SessionNameError = '' | 'empty' | 'too_long' | 'invalid_chars' | 'has_hash' | 'trailing_semicolon'

// validateMuxSessionName validates herdr session names (1..64 [A-Za-z0-9_-]).
export function validateMuxSessionName(raw: string): SessionNameError {
  if (!raw) return 'empty'
  if (raw.length > 64) return 'too_long'
  if (!MUX_NAME_RE.test(raw)) return 'invalid_chars'
  return ''
}

// validateTmuxSessionName validates tmux session names when creating or renaming:
// 1..256 UTF-8 bytes, no control characters, no '#' (tmux format expansion),
// and cannot end with ';' (stripped by tmux's command parser).
export function validateTmuxSessionName(raw: string): SessionNameError {
  if (!raw) return 'empty'
  if (utf8ByteLength(raw) > TMUX_NAME_MAX_BYTES) return 'too_long'
  if (/[\x00-\x1f\x7f-\x9f]/.test(raw)) return 'invalid_chars'
  if (raw.includes('#')) return 'has_hash'
  if (raw.endsWith(';')) return 'trailing_semicolon'
  return ''
}

// validateTmuxSocket validates an optional per-host tmux socket setting:
// empty = default socket; starting with '/' = absolute path (<=100 bytes for
// Unix sockaddr_un.sun_path, no control chars, '\', or ','); otherwise socket
// name ([A-Za-z0-9_.-]{1,64}, not starting with '-', not '.' or '..').
export function validateTmuxSocket(raw: string): '' | 'invalid' {
  const s = raw.trim()
  if (!s) return ''
  if (s.startsWith('/')) {
    if (utf8ByteLength(s) > TMUX_SOCKET_PATH_MAX_BYTES) return 'invalid'
    if (/[\x00-\x1f\x7f-\x9f\\,]/.test(s)) return 'invalid'
    return ''
  }
  if (s === '.' || s === '..' || s.startsWith('-') || !TMUX_SOCKET_NAME_RE.test(s)) {
    return 'invalid'
  }
  return ''
}

// Corral display names (used for herdr sessions, which do not support remote
// session renaming, and plain shells): 1..64 visible characters, no control chars.
export function validateDisplaySessionName(raw: string): SessionNameError {
  const s = raw.trim()
  if (!s) return 'empty'
  if ([...s].length > 64) return 'too_long'
  if (/[\x00-\x1f\x7f-\x9f]/.test(s)) return 'invalid_chars'
  return ''
}

export function normalizeMuxName(kind: 'tmux' | 'herdr', name: string): string {
  return kind === 'herdr' && (!name || name === 'default') ? '' : name
}

export function normalizeTmuxName(name: string): string {
  return name.replace(/[.:]/g, '_')
}

// Returns the normalized name when '.' or ':' will be rewritten to '_', else null.
export function tmuxNormalizedPreview(name: string): string | null {
  if (!name || (!name.includes('.') && !name.includes(':'))) return null
  return normalizeTmuxName(name)
}

export interface NewSessionNameFeedback {
  ruleHintKey: 'picker.nameRule.herdrOnly' | 'picker.nameRule.tmuxOnly' | 'picker.nameRule.both' | null
  tmuxPreview: string | null
  tmuxError: SessionNameError
  herdrError: SessionNameError
  // True when both tmux and herdr are offered and the typed name is valid for tmux only.
  tmuxOnlyCompatible: boolean
}

// Evaluates real-time naming rules and compatibility feedback for OpenPicker's
// shared new-session name input (D17) so users see tmux vs herdr differences
// before clicking a session type.
export function evaluateNewSessionName(
  raw: string,
  opts: { hasTmux: boolean; hasHerdr: boolean; focusKind?: 'herdr_new' | 'tmux_new' | null },
): NewSessionNameFeedback {
  const { hasTmux, hasHerdr, focusKind = null } = opts
  let ruleHintKey: NewSessionNameFeedback['ruleHintKey'] = null
  if (hasHerdr && !hasTmux) {
    ruleHintKey = 'picker.nameRule.herdrOnly'
  } else if (hasTmux && !hasHerdr) {
    ruleHintKey = 'picker.nameRule.tmuxOnly'
  } else if (hasTmux && hasHerdr) {
    ruleHintKey =
      focusKind === 'herdr_new'
        ? 'picker.nameRule.herdrOnly'
        : focusKind === 'tmux_new'
          ? 'picker.nameRule.tmuxOnly'
          : 'picker.nameRule.both'
  }
  if (!raw) {
    return {
      ruleHintKey,
      tmuxPreview: null,
      tmuxError: '',
      herdrError: '',
      tmuxOnlyCompatible: false,
    }
  }
  const tmuxError = hasTmux ? validateTmuxSessionName(raw) : ''
  const herdrError = hasHerdr ? validateMuxSessionName(raw) : ''
  const tmuxPreview = hasTmux && !tmuxError ? tmuxNormalizedPreview(raw) : null
  const tmuxOnlyCompatible = hasTmux && hasHerdr && !tmuxError && !!herdrError
  return {
    ruleHintKey,
    tmuxPreview,
    tmuxError,
    herdrError,
    tmuxOnlyCompatible,
  }
}

// Validates an optional new-session name for herdr_new / tmux_new and returns
// the matching i18n error key (empty string when blank or valid). Shared by
// OpenPicker and NewAgentDialog so naming rules never diverge.
export type NewSessionNameErrorKey =
  | ''
  | 'sessionRename.tooLong'
  | 'sessionRename.invalidMux'
  | 'sessionRename.tooLongTmux'
  | 'sessionRename.tmuxNoHash'
  | 'sessionRename.tmuxNoTrailingSemicolon'
  | 'sessionRename.invalidTmux'

export function newSessionNameErrorKey(kind: 'herdr_new' | 'tmux_new', raw: string): NewSessionNameErrorKey {
  if (!raw) return ''
  if (kind === 'tmux_new') {
    const bad = validateTmuxSessionName(raw)
    if (!bad) return ''
    if (bad === 'too_long') return 'sessionRename.tooLongTmux'
    if (bad === 'has_hash') return 'sessionRename.tmuxNoHash'
    if (bad === 'trailing_semicolon') return 'sessionRename.tmuxNoTrailingSemicolon'
    return 'sessionRename.invalidTmux'
  }
  const bad = validateMuxSessionName(raw)
  if (!bad) return ''
  return bad === 'too_long' ? 'sessionRename.tooLong' : 'sessionRename.invalidMux'
}

export function isDuplicateMuxName(kind: 'tmux' | 'herdr', name: string, existing: readonly string[]): boolean {
  const target = normalizeMuxName(kind, name)
  if (kind === 'tmux') {
    const norm = normalizeTmuxName(target)
    return existing.some((x) => x === target || x === norm)
  }
  return existing.some((x) => normalizeMuxName(kind, x) === target)
}

// Rewrite tab order place keys when a tmux session is renamed so the tab stays
// in its exact position in TerminalTabs.
export function renameOrderEntries(
  order: readonly [string, number][],
  hostId: number,
  persistence: 'tmux' | 'herdr',
  oldName: string,
  newName: string,
): { order: [string, number][]; changed: boolean } {
  const oldBase = `${hostId}|${persistence}|${normalizeMuxName(persistence, oldName)}`
  const newBase = `${hostId}|${persistence}|${normalizeMuxName(persistence, newName)}`
  if (oldBase === newBase) return { order: order.map(([k, g]) => [k, g]), changed: false }
  let changed = false
  const next = order.map(([k, gone]): [string, number] => {
    if (k === oldBase) {
      changed = true
      return [newBase, gone]
    }
    if (k.startsWith(oldBase + '#')) {
      changed = true
      return [newBase + k.slice(oldBase.length), gone]
    }
    return [k, gone]
  })
  return { order: next, changed }
}

// Compute the canonical tmux entry key (matching chatSend.ts tmuxKey).
export function tmuxEntryKey(hostId: number, muxSession: string): string {
  return `${hostId}|tmux|${muxSession}`
}

// Event dispatched after a successful session rename so open views
// (TerminalTabs, Terminal, AgentsChat) update in sync without waiting for poll.
export const SESSION_RENAMED_EVENT = 'corral:session-renamed'

export type SessionRenamedPayload = {
  id: string
  host_id: number
  persistence?: 'none' | 'tmux' | 'herdr'
  tmuxSocket?: string
  tmuxSessionId?: string
  oldMuxSession: string
  newMuxSession: string
  oldDisplayName: string
  newDisplayName: string
}

// Match a live tmux terminal against a rename event by (host, socket, session_id),
// falling back to oldMuxSession only when session_id is unknown (still scoped by socket).
export function matchesRenamedTmuxSession(
  s: {
    id: string
    host_id: number
    persistence?: 'none' | 'tmux' | 'herdr'
    mux_session?: string
    tmux_socket?: string
    tmux_session_id?: string
    meta?: { t?: string; session_id?: string }
  },
  d: Pick<SessionRenamedPayload, 'id' | 'host_id' | 'persistence' | 'tmuxSocket' | 'tmuxSessionId' | 'oldMuxSession'>,
): boolean {
  if (s.id === d.id) return true
  if (d.persistence !== 'tmux' || s.persistence !== 'tmux' || s.host_id !== d.host_id) return false
  if ((s.tmux_socket ?? '') !== (d.tmuxSocket ?? '')) return false
  const sId = s.tmux_session_id || (s.meta?.t === 'tmux' ? s.meta.session_id : '') || ''
  const dId = d.tmuxSessionId || ''
  if (sId && dId) return sId === dId
  return s.mux_session === d.oldMuxSession
}

export function notifySessionRenamed(detail: SessionRenamedPayload) {
  if (typeof window === 'undefined') return
  window.dispatchEvent(new CustomEvent<SessionRenamedPayload>(SESSION_RENAMED_EVENT, { detail }))
}
