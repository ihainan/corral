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

export type TmuxServerKeyOpts = {
  tmuxSocket?: string
  tmuxSocketPath?: string
  tmuxServerPid?: string
}

// Compute the canonical tmux entry key (matching chatSend.ts tmuxKey).
// When tmux server identity is known, scopes by socket_path/tmux_socket and
// server_pid so two servers with the same session name on one host stay distinct.
export function tmuxEntryKey(hostId: number, muxSession: string, server?: TmuxServerKeyOpts): string {
  const spid = server?.tmuxServerPid ?? ''
  const sock = server?.tmuxSocketPath || server?.tmuxSocket || ''
  const srv = sock && spid ? `${sock}#${spid}` : spid || sock
  return srv ? `${hostId}|tmux|${srv}|${muxSession}` : `${hostId}|tmux|${muxSession}`
}

// Compute the target new key and all old key forms (current server-scoped key,
// partial socket/pid keys, and legacy `host|tmux|name`) to migrate tabs, picks,
// and pinned records when a tmux session is renamed.
export function tmuxRenameMigrationKeys(
  d: Pick<SessionRenamedPayload, 'host_id' | 'tmuxSocket' | 'tmuxSocketPath' | 'tmuxServerPid' | 'oldMuxSession' | 'newMuxSession'>,
): { oldKeys: string[]; newKey: string } {
  const newKey = tmuxEntryKey(d.host_id, d.newMuxSession, d)
  const seen = new Set<string>()
  const oldKeys: string[] = []
  const add = (k: string) => {
    if (k && k !== newKey && !seen.has(k)) {
      seen.add(k)
      oldKeys.push(k)
    }
  }
  add(tmuxEntryKey(d.host_id, d.oldMuxSession, d))
  if (d.tmuxSocketPath) add(tmuxEntryKey(d.host_id, d.oldMuxSession, { tmuxSocketPath: d.tmuxSocketPath }))
  if (d.tmuxSocket) add(tmuxEntryKey(d.host_id, d.oldMuxSession, { tmuxSocket: d.tmuxSocket }))
  if (d.tmuxServerPid) add(tmuxEntryKey(d.host_id, d.oldMuxSession, { tmuxServerPid: d.tmuxServerPid }))
  add(tmuxEntryKey(d.host_id, d.oldMuxSession))
  return { oldKeys, newKey }
}

// Migrate pinned agent keys across any matching oldKey -> newKey, preserving order
// and deduplicating if newKey was already present.
export function migratePinnedKeys(
  pins: readonly string[],
  oldKeys: readonly string[],
  newKey: string,
): { pins: string[]; changed: boolean } {
  if (!newKey || !oldKeys.length) return { pins: [...pins], changed: false }
  const oldSet = new Set(oldKeys)
  let changed = false
  const out: string[] = []
  const seen = new Set<string>()
  for (const k of pins) {
    const mapped = oldSet.has(k) ? newKey : k
    if (mapped !== k) changed = true
    if (!seen.has(mapped)) {
      seen.add(mapped)
      out.push(mapped)
    } else {
      changed = true
    }
  }
  return { pins: out, changed }
}

export type TmuxKeySessionLike = {
  id?: string
  host_id: number
  persistence?: 'none' | 'tmux' | 'herdr' | 'acp'
  mux_session?: string
  tmux_socket?: string
  meta?: { t?: string; socket_path?: string; server_pid?: string; session_id?: string }
}

function canonicalTmuxKeyOf(s: TmuxKeySessionLike): string {
  const meta = s.meta?.t === 'tmux' ? s.meta : undefined
  return tmuxEntryKey(s.host_id, s.mux_session ?? '', {
    tmuxSocket: s.tmux_socket,
    tmuxSocketPath: meta?.socket_path,
    tmuxServerPid: meta?.server_pid,
  })
}

function canonicalTmuxPaneKeyOf(s: TmuxKeySessionLike, pane: string): string {
  const meta = s.meta?.t === 'tmux' ? s.meta : undefined
  const sid = meta?.session_id ?? ''
  const spid = meta?.server_pid ?? ''
  const sock = meta?.socket_path ?? ''
  const srv = sock && spid ? `${sock}#${spid}` : spid || sock
  if (sid) return `${s.host_id}|tmux|${srv}|${sid}|${pane}`
  return `${s.host_id}|tmux|${srv}|name:${s.mux_session ?? ''}|${pane}`
}

// True when `key` is an earlier/less-specific key (e.g. legacy `host|tmux|name`,
// pre-summary `host|tmux|sock|name`, or pre-summary paned `host|tmux||name:foo|%1`)
// for the same tmux session `s` (and optional `pane`).
export function isEarlierTmuxKeyForSession(key: string, s: TmuxKeySessionLike, pane?: string): boolean {
  if (s.persistence !== 'tmux') return false
  const name = s.mux_session ?? ''
  const meta = s.meta?.t === 'tmux' ? s.meta : undefined
  if (pane) {
    const canon = canonicalTmuxPaneKeyOf(s, pane)
    if (!key || key === canon) return false
    const spid = meta?.server_pid ?? ''
    const sock = meta?.socket_path ?? ''
    const srv = sock && spid ? `${sock}#${spid}` : spid || sock
    const sid = meta?.session_id ?? ''
    const namePart = `name:${name}`
    if (key === `${s.host_id}|tmux||${namePart}|${pane}`) return true
    if (s.tmux_socket && key === `${s.host_id}|tmux|${s.tmux_socket}|${namePart}|${pane}`) return true
    if (sock && key === `${s.host_id}|tmux|${sock}|${namePart}|${pane}`) return true
    if (spid && key === `${s.host_id}|tmux|${spid}|${namePart}|${pane}`) return true
    if (srv && key === `${s.host_id}|tmux|${srv}|${namePart}|${pane}`) return true
    if (sid) {
      if (key === `${s.host_id}|tmux||${sid}|${pane}`) return true
      if (s.tmux_socket && key === `${s.host_id}|tmux|${s.tmux_socket}|${sid}|${pane}`) return true
      if (sock && key === `${s.host_id}|tmux|${sock}|${sid}|${pane}`) return true
      if (spid && key === `${s.host_id}|tmux|${spid}|${sid}|${pane}`) return true
    }
    return false
  }
  const canon = canonicalTmuxKeyOf(s)
  if (!key || key === canon) return false
  if (key === tmuxEntryKey(s.host_id, name)) return true
  if (s.tmux_socket && key === tmuxEntryKey(s.host_id, name, { tmuxSocket: s.tmux_socket })) return true
  if (meta?.socket_path && key === tmuxEntryKey(s.host_id, name, { tmuxSocketPath: meta.socket_path })) return true
  if (meta?.server_pid && key === tmuxEntryKey(s.host_id, name, { tmuxServerPid: meta.server_pid })) return true
  return false
}

// Upgrade persisted legacy 3-part tmux keys (`host|tmux|name`) to the current
// server-scoped tmuxKey format when there is a single unambiguous matching
// tmux server on that host; leaves keys unchanged when multiple servers collide.
export function upgradeLegacyTmuxKeys(
  keys: readonly string[],
  sessions: readonly TmuxKeySessionLike[],
): { keys: string[]; changed: boolean } {
  let changed = false
  const out: string[] = []
  const seen = new Set<string>()
  for (const k of keys) {
    let next = k
    const parts = k.split('|')
    if (parts.length === 3 && /^\d+$/.test(parts[0]) && parts[1] === 'tmux' && parts[2]) {
      const hostId = Number(parts[0])
      const name = parts[2]
      const targets = new Set<string>()
      for (const s of sessions) {
        if (s.persistence === 'tmux' && s.host_id === hostId && (s.mux_session ?? '') === name) {
          const canon = canonicalTmuxKeyOf(s)
          if (canon !== k) targets.add(canon)
        }
      }
      if (targets.size === 1) {
        next = [...targets][0]
        changed = true
      }
    }
    if (!seen.has(next)) {
      seen.add(next)
      out.push(next)
    } else {
      changed = true
    }
  }
  return { keys: out, changed }
}

// Event dispatched after a successful session rename so open views
// (TerminalTabs, Terminal, AgentsChat) update in sync without waiting for poll.
export const SESSION_RENAMED_EVENT = 'corral:session-renamed'

export type SessionRenamedPayload = {
  id: string
  host_id: number
  persistence?: 'none' | 'tmux' | 'herdr' | 'acp'
  tmuxSocket?: string
  tmuxSocketPath?: string
  tmuxServerPid?: string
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
    persistence?: 'none' | 'tmux' | 'herdr' | 'acp'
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
