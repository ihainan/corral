import type { SessionInfo } from '../api'
import { t } from '../i18n'

export type MuxKind = 'herdr' | 'tmux' | 'acp'

export type SessionLabelInput = Pick<SessionInfo, 'host_name' | 'persistence' | 'mux_session' | 'display_name'> & {
  title?: string
}

export interface SessionOptionParts {
  mux?: MuxKind
  host: string
  name: string
  fullText: string
}

// Which multiplexer or native protocol runs the session, if any.
export function sessionMuxKind(s: Pick<SessionInfo, 'persistence'> | null | undefined): MuxKind | undefined {
  if (s?.persistence === 'herdr' || s?.persistence === 'tmux' || s?.persistence === 'acp') return s.persistence
  return undefined
}

// The session's own name without host or multiplexer prefix: Corral display
// alias if set, else the remote mux session name (localized for herdr's
// default/numbered sessions only; tmux always keeps its real remote name),
// else the plain-shell fallback.
export function sessionShortName(s: Pick<SessionInfo, 'persistence' | 'mux_session' | 'display_name'>): string {
  if (s.display_name) return s.display_name
  if (s.persistence === 'acp') return 'ACP'
  const raw = (s.mux_session ?? '').trim()
  if (s.persistence === 'herdr') {
    if (!raw || raw === 'default') return t('newAgent.sessionDefault')
    return /^\d+$/.test(raw) ? t('newAgent.sessionNumbered', { n: raw }) : raw
  }
  if (s.persistence === 'tmux') {
    return raw
  }
  return t('tabs.shell')
}

// Structured parts + plain-text label for session pickers, group headers, and
// tooltips. Always retains the multiplexer/protocol type ("herdr" / "tmux" /
// "ACP") even when the session has a custom display_name.
export function sessionOptionParts(
  s: SessionLabelInput,
  opts?: { hostOnly?: boolean },
): SessionOptionParts {
  const mux = sessionMuxKind(s)
  const host = s.host_name
  const isDefaultAcpName =
    s.persistence === 'acp' &&
    !s.display_name &&
    (!s.mux_session || s.mux_session.trim().toLowerCase() === 'acp')
  const name = opts?.hostOnly || isDefaultAcpName ? '' : sessionShortName(s)
  const muxLabel = mux === 'acp' ? 'ACP' : mux
  const fullText = [host, name, muxLabel].filter(Boolean).join(' · ')
  return { mux, host, name, fullText }
}

// Strips a trailing " · herdr" / " · tmux" / " · ACP" suffix matching the
// structured MuxKind (case-insensitively) so callers never duplicate the badge.
export function stripTrailingMuxSuffix(label: string, mux?: MuxKind): { stripped: string; matched: boolean } {
  if (!mux) return { stripped: label, matched: false }
  const suffix = ` · ${mux}`
  if (label.toLowerCase().endsWith(suffix.toLowerCase())) {
    return { stripped: label.slice(0, -suffix.length), matched: true }
  }
  return { stripped: label, matched: false }
}

export function sessionOptionLabel(s: SessionLabelInput, opts?: { hostOnly?: boolean }): string {
  return sessionOptionParts(s, opts).fullText
}

// Canonical grouping identity for a session (independent of display_name or
// localized label formatting, so distinct sessions that format to identical
// display text never merge into one sidebar group).
export function sessionGroupKey(
  s: Pick<SessionInfo, 'id' | 'host_id' | 'persistence' | 'mux_session' | 'tmux_session_id' | 'tmux_socket' | 'meta'>,
): string {
  if (s.persistence === 'tmux') {
    const meta = s.meta?.t === 'tmux' ? s.meta : undefined
    const sid = s.tmux_session_id || meta?.session_id || ''
    const spid = meta?.server_pid ?? ''
    const sock = meta?.socket_path || s.tmux_socket || ''
    const srv = sock && spid ? `${sock}#${spid}` : spid || sock
    if (sid) return `${s.host_id}|tmux|${srv}|${sid}`
    return `${s.host_id}|tmux|${srv}|name:${s.mux_session ?? ''}`
  }
  if (s.persistence === 'herdr') {
    const name = !s.mux_session || s.mux_session === 'default' ? '' : s.mux_session
    return `${s.host_id}|herdr|${name}`
  }
  if (s.persistence === 'acp') {
    return `${s.host_id}|acp|${s.id}`
  }
  return `${s.host_id}|shell|${s.id}`
}

// Own name (without trailing mux type) for a running session entry in
// HostChoices (OpenPicker). Reuses sessionShortName so herdr default/numbered
// sessions match Hosts and dropdowns while tmux keeps its real remote name.
export function runningChoiceName(r: {
  kind: 'shell' | 'tmux' | 'herdr'
  name: string
  display_name?: string
}): string {
  if (r.kind === 'shell') return r.display_name || t('picker.shell')
  return sessionShortName({ persistence: r.kind, mux_session: r.name, display_name: r.display_name })
}

// Plain-text label for a running session entry in HostChoices (OpenPicker),
// always keeping the multiplexer type visible even when display_name is set.
export function runningChoiceLabel(r: {
  kind: 'shell' | 'tmux' | 'herdr'
  name: string
  display_name?: string
}): string {
  const name = runningChoiceName(r)
  if (r.kind === 'shell') return name
  return name ? `${name} · ${r.kind}` : r.kind
}

// Which session of its host a session is, as tabs and lists name it:
// reuses sessionShortName for herdr/tmux (so display_name, default/numbered
// herdr labels, and verbatim tmux names are consistent everywhere); a plain
// shell is numbered among the host's plain shells (of `all`) only when there
// are several.
export function sessionWhich(s: SessionInfo, all: SessionInfo[]): string {
  if (s.persistence === 'herdr') return sessionShortName(s)
  if (s.persistence === 'tmux') return sessionShortName(s) || 'tmux'
  if (s.persistence === 'acp') return sessionShortName(s) || 'ACP'
  if (s.display_name) return s.display_name
  // (Numbered as they were opened, not by where their tabs are: a tab moved
  // keeps its name. Opened in one second, by their ids: in some order that stays.)
  const shells = all.filter((x) => x.host_id === s.host_id && x.persistence !== 'tmux' && x.persistence !== 'herdr' && x.persistence !== 'acp').sort((a, b) => a.created_at - b.created_at || a.id.localeCompare(b.id))
  return shells.length > 1 ? t('tabs.shellN', { n: shells.indexOf(s) + 1 }) : t('tabs.shell')
}

// Title and deduplicated subtitle for a MobileTerminalsPage active session row:
// omits the redundant host_name prefix when the title already shows host_name.
export function mobileTerminalActiveRowLabels(s: SessionInfo, all: SessionInfo[]): { title: string; subtitle: string } {
  const title = s.display_name || s.host_name || s.id
  const bare = s.display_name ? { ...s, display_name: '' } : s
  const bareAll = s.display_name ? all.map((x) => (x.id === s.id ? bare : x)) : all
  const which = sessionWhich(bare, bareAll)
  const subtitle = s.host_name && s.host_name !== title ? `${s.host_name} · ${which}` : which
  return { title, subtitle }
}

// Excludes discovered persistent shells that are already open in the active
// terminals list so MobileTerminalsPage does not duplicate the same session.
export function filterUnattachedDiscoveredShells<T extends { attached_session_id?: string | null }>(
  shells: T[],
  activeSessions: Array<Pick<SessionInfo, 'id'>>,
): T[] {
  const activeIds = new Set(activeSessions.map((s) => s.id))
  return shells.filter((sh) => !sh.attached_session_id || !activeIds.has(sh.attached_session_id))
}

// Pre-muxicon legacy session label ("herdr" / "herdr <name>") kept solely for
// migrating previously persisted sidebar group fold IDs.
export function legacySessionWhich(s: SessionInfo, all: SessionInfo[]): string {
  if (s.display_name) return s.display_name
  if (s.persistence === 'tmux') return s.mux_session || 'tmux'
  if (s.persistence === 'herdr') return s.mux_session && s.mux_session !== 'default' ? 'herdr ' + s.mux_session : 'herdr'
  return sessionWhich(s, all)
}

// One agent of one herdr or tmux session on a host, whichever of the gateway's
// sessions (tabs) shows it. For tmux, keyed by server identity (socket_path +
// server_pid) + immutable session_id + pane_id so external session/window
// renames keep tabs, pins and drafts stable while tmux server restarts that
// reuse $N/%N never collide with stale UI state.
export function agentKey(s: SessionInfo, pane: string): string {
  if (s.persistence === 'acp') {
    return `${s.host_id}|acp|${s.id}|${pane}`
  }
  if (s.persistence === 'tmux') {
    const meta = s.meta?.t === 'tmux' ? s.meta : undefined
    const sid = meta?.session_id ?? ''
    const spid = meta?.server_pid ?? ''
    const sock = meta?.socket_path ?? ''
    const srv = sock && spid ? `${sock}#${spid}` : spid || sock
    if (sid) return `${s.host_id}|tmux|${srv}|${sid}|${pane}`
    return `${s.host_id}|tmux|${srv}|name:${s.mux_session ?? ''}|${pane}`
  }
  const name = !s.mux_session || s.mux_session === 'default' ? '' : s.mux_session
  return `${s.host_id}|${name}|${pane}`
}

export interface StableSessionIdentity {
  host: number
  mux: MuxKind
  muxSession: string
  tmuxSock?: string
  tmuxPid?: string
  tmuxSid?: string
}

export function normalizeMuxSessionName(mux: MuxKind, name?: string | null): string {
  if (mux === 'herdr') {
    const trimmed = (name ?? '').trim()
    return trimmed === '' || trimmed === 'default' ? 'default' : trimmed
  }
  // Tmux session names may validly have leading, trailing, or only spaces: preserve verbatim.
  return name ?? ''
}

type TmuxIdentitySession = Pick<SessionInfo, 'host_id' | 'persistence' | 'mux_session' | 'tmux_session_id' | 'tmux_socket' | 'meta'>

function tmuxIdentityOf(s: Partial<TmuxIdentitySession> | null | undefined) {
  const meta = s?.meta?.t === 'tmux' ? s.meta : undefined
  const sockPath = meta?.socket_path || ''
  const sockCfg = s?.tmux_socket || ''
  const sock = sockPath || sockCfg
  const pid = meta?.server_pid || ''
  const sid = s?.tmux_session_id || meta?.session_id || ''
  return { sockPath, sockCfg, sock, pid, sid }
}

export function tmuxServerMatches(
  s: Partial<TmuxIdentitySession>,
  wantSock?: string,
  wantPid?: string,
): boolean {
  if (!wantSock && !wantPid) return true
  const { sockPath, sockCfg, pid } = tmuxIdentityOf(s)
  if (wantPid) {
    if (!pid || pid !== wantPid) return false
  }
  if (wantSock) {
    if (wantSock.startsWith('/')) {
      if (sockPath) return sockPath === wantSock
      return sockCfg === wantSock
    }
    if (sockCfg) return sockCfg === wantSock
    if (sockPath) return sockPath === wantSock || sockPath.endsWith('/' + wantSock)
    return false
  }
  return true
}

export function sessionsShareTmuxServer(
  a: Partial<TmuxIdentitySession>,
  b: Partial<TmuxIdentitySession>,
): boolean {
  if (a.persistence !== 'tmux' || b.persistence !== 'tmux') return false
  if (!a.host_id || a.host_id !== b.host_id) return false
  const ia = tmuxIdentityOf(a)
  const ib = tmuxIdentityOf(b)
  if (ia.pid && ib.pid && ia.pid !== ib.pid) return false
  if (ia.sockPath && ib.sockPath && ia.sockPath !== ib.sockPath) return false
  if (ia.pid && ib.pid) return true
  if (ia.sockPath && ib.sockPath) return true
  return false
}

// True when a deep link specifies a tmux server_pid and at least one candidate
// tmux session on the same host (whose known socket does not conflict) has not
// yet reported a verifiable server_pid, so the UI waits rather than prematurely
// selecting an unverified server or flashing session_gone.
export function hasPendingTmuxServerIdentity(
  sessions: readonly Partial<TmuxIdentitySession>[],
  stable: Partial<StableSessionIdentity> | undefined,
  hasPane?: boolean,
): boolean {
  if (!stable || stable.mux !== 'tmux' || !stable.host || !stable.tmuxPid) return false
  return sessions.some((s) => {
    if (s.host_id !== stable.host || s.persistence !== 'tmux') return false
    const ti = tmuxIdentityOf(s)
    if (ti.pid) return false
    if (stable.tmuxSock) {
      if (ti.sockPath) {
        if (!tmuxServerMatches(s, stable.tmuxSock, undefined)) return false
      } else if (ti.sockCfg) {
        if (stable.tmuxSock.startsWith('/')) {
          if (ti.sockCfg.startsWith('/')) {
            if (ti.sockCfg !== stable.tmuxSock) return false
          } else if (!stable.tmuxSock.endsWith('/' + ti.sockCfg)) {
            return false
          }
        } else if (ti.sockCfg !== stable.tmuxSock) {
          return false
        }
      }
    }
    if (hasPane) return true
    if (stable.tmuxSid && ti.sid) return ti.sid === stable.tmuxSid
    const want = normalizeMuxSessionName('tmux', stable.muxSession)
    return !!want && normalizeMuxSessionName('tmux', s.mux_session) === want
  })
}

export function agentAddressParams(opts: {
  s: string
  pane?: string
  inst?: string
  session?: Partial<TmuxIdentitySession> | null
  host?: number
  mux?: MuxKind
  muxSession?: string
  tmuxSock?: string
  tmuxPid?: string
  tmuxSid?: string
}): URLSearchParams {
  const q = new URLSearchParams({ s: opts.s })
  if (opts.pane) q.set('pane', opts.pane)
  const host = opts.host ?? opts.session?.host_id
  const mux = opts.mux ?? (opts.session?.persistence === 'herdr' || opts.session?.persistence === 'tmux' ? opts.session.persistence : undefined)
  const rawMuxSession = opts.muxSession ?? opts.session?.mux_session
  if (typeof host === 'number' && Number.isInteger(host) && host > 0 && (mux === 'herdr' || mux === 'tmux')) {
    const norm = normalizeMuxSessionName(mux, rawMuxSession)
    if (mux === 'herdr' || norm) {
      q.set('host', String(host))
      q.set('mux', mux)
      if (norm) q.set('mux_session', norm)
      if (mux === 'tmux') {
        const ti = tmuxIdentityOf(opts.session)
        const tmuxSock = opts.tmuxSock ?? ti.sock
        const tmuxPid = opts.tmuxPid ?? ti.pid
        const tmuxSid = opts.tmuxSid ?? ti.sid
        if (tmuxSock) q.set('tmux_sock', tmuxSock)
        if (tmuxPid) q.set('tmux_pid', tmuxPid)
        if (tmuxSid) q.set('tmux_sid', tmuxSid)
      }
    }
  }
  if (opts.inst) q.set('inst', opts.inst)
  return q
}

export function buildAgentAddress(opts: Parameters<typeof agentAddressParams>[0]): string {
  return '/agents?' + agentAddressParams(opts).toString()
}

export function parseStableSessionIdentity(q: URLSearchParams): StableSessionIdentity | undefined {
  const rawHost = q.get('host')?.trim() ?? ''
  const rawMux = q.get('mux')?.trim() ?? ''
  const rawMuxSession = q.get('mux_session')
  const hostNum = /^\d+$/.test(rawHost) ? Number(rawHost) : NaN
  const host = Number.isSafeInteger(hostNum) && hostNum > 0 ? hostNum : undefined
  const mux: MuxKind | undefined = rawMux === 'herdr' || rawMux === 'tmux' ? rawMux : undefined
  if (!host || !mux) return undefined
  const muxSession = normalizeMuxSessionName(mux, rawMuxSession)
  if (mux === 'tmux' && !muxSession) return undefined
  if (mux === 'tmux') {
    const tmuxSock = q.get('tmux_sock') || undefined
    const tmuxPid = q.get('tmux_pid') || undefined
    const tmuxSid = q.get('tmux_sid') || undefined
    return {
      host,
      mux,
      muxSession,
      ...(tmuxSock ? { tmuxSock } : {}),
      ...(tmuxPid ? { tmuxPid } : {}),
      ...(tmuxSid ? { tmuxSid } : {}),
    }
  }
  return { host, mux, muxSession }
}

export function sessionMatchesStableIdentity(
  s: Pick<SessionInfo, 'host_id' | 'persistence' | 'mux_session'> & Partial<Pick<SessionInfo, 'tmux_session_id' | 'tmux_socket' | 'meta'>>,
  id: Partial<StableSessionIdentity> | undefined,
): boolean {
  if (!id || !id.host || !id.mux) return false
  if (s.host_id !== id.host) return false
  if (s.persistence !== id.mux) return false
  if (id.mux === 'tmux') {
    if ((id.tmuxSock || id.tmuxPid) && !tmuxServerMatches(s, id.tmuxSock, id.tmuxPid)) return false
    const { sid } = tmuxIdentityOf(s)
    if (id.tmuxSid && sid) return sid === id.tmuxSid
    const want = normalizeMuxSessionName('tmux', id.muxSession)
    if (!want) return false
    return normalizeMuxSessionName('tmux', s.mux_session) === want
  }
  const want = normalizeMuxSessionName(id.mux, id.muxSession)
  const got = normalizeMuxSessionName(id.mux, s.mux_session)
  return got === want
}

export function sameStableSessionIdentity(
  a: StableSessionIdentity | undefined,
  b: StableSessionIdentity | undefined,
): boolean {
  if (!a || !b) return false
  if (a.host !== b.host || a.mux !== b.mux) return false
  if (a.mux === 'tmux') {
    // Two tmux servers on the same host can share session names; only consider
    // two different Corral session IDs the same target when both carry
    // non-empty, matching tmux server identity (socket path and/or server PID).
    const aHasSrv = !!(a.tmuxSock || a.tmuxPid)
    const bHasSrv = !!(b.tmuxSock || b.tmuxPid)
    if (!aHasSrv || !bHasSrv) return false
    if (a.tmuxPid && b.tmuxPid && a.tmuxPid !== b.tmuxPid) return false
    if (a.tmuxSock && b.tmuxSock && a.tmuxSock !== b.tmuxSock) return false
    const sharedAxis = (!!a.tmuxPid && !!b.tmuxPid) || (!!a.tmuxSock && !!b.tmuxSock)
    if (!sharedAxis) return false
    if (a.tmuxSid && b.tmuxSid) return a.tmuxSid === b.tmuxSid
    return a.muxSession === b.muxSession
  }
  return a.muxSession === b.muxSession
}

export interface DeepLinkEntryLike<S extends SessionInfo = SessionInfo> {
  key: string
  s?: S
  session?: S
  pane?: string
  row?: { a?: { exited?: boolean } }
}

export interface DeepLinkPickLike {
  s?: string
  pane?: string
  stable?: Partial<StableSessionIdentity>
  host?: number
  mux?: MuxKind
  muxSession?: string
  tmuxSock?: string
  tmuxPid?: string
  tmuxSid?: string
}

function uniqueEntryByKey<E extends DeepLinkEntryLike>(
  list: E[],
  preferLive: boolean,
  liveOnly = false,
): E | undefined {
  const dedupe = (arr: E[]) => {
    const byKey = new Map<string, E>()
    for (const e of arr) {
      if (!byKey.has(e.key)) byKey.set(e.key, e)
    }
    return [...byKey.values()]
  }
  if (preferLive || liveOnly) {
    const live = dedupe(list.filter((e) => !e.row?.a?.exited))
    if (live.length === 1) return live[0]
    if (live.length > 1 || liveOnly) return undefined
  }
  const all = dedupe(list)
  return all.length === 1 ? all[0] : undefined
}

// Resolve an agent deep link strictly and deterministically:
// 1. Direct Corral session ID match (including moved tmux panes on the same
//    tmux server when the original session's live summary no longer has a live
//    entry for pane — preferring a live moved pane over historical exited rows).
// 2. Stable identity fallback (host + mux + mux_session + tmux server identity),
//    requiring a unique match (never guessing when two tmux servers collide).
// 3. Same-tmux-server moved-pane fallback when a tmux pane moved to another
//    session on the same server (socket_path / server_pid).
export function resolveAgentDeepLink<S extends SessionInfo, E extends DeepLinkEntryLike<S>>(
  entries: ReadonlyArray<E>,
  sessions: ReadonlyArray<S>,
  pick: DeepLinkPickLike,
  opts?: { exitedAgentsOn?: boolean; tmuxKey?: (s: S) => string },
): E | undefined {
  const preferLive = !!opts?.exitedAgentsOn
  const sessOf = (e: E): S => (e.s ?? e.session) as S
  const stable: Partial<StableSessionIdentity> | undefined =
    pick.stable ??
    (pick.host && pick.mux
      ? {
          host: pick.host,
          mux: pick.mux,
          muxSession: pick.muxSession,
          tmuxSock: pick.tmuxSock,
          tmuxPid: pick.tmuxPid,
          tmuxSid: pick.tmuxSid,
        }
      : undefined)

  const matchInSessions = (candSessions: S[], pane: string | undefined, liveOnly = false): E | undefined => {
    if (!candSessions.length) return undefined
    const ids = new Set(candSessions.map((x) => x.id))
    if (pane) {
      const byPane = entries.filter((e) => ids.has(sessOf(e).id) && (e.pane ?? '') === pane)
      if (byPane.length) {
        const hit = uniqueEntryByKey(byPane, preferLive, liveOnly)
        if (hit) return hit
        // When liveOnly is requested and byPane only contained exited rows, keep searching by key/caller fallback.
        if (!liveOnly) return undefined
      }
      const byKey: E[] = []
      for (const ss of candSessions) {
        if (ss.persistence === 'tmux' || ss.persistence === 'herdr' || ss.persistence === 'acp') {
          const k = agentKey(ss, pane)
          for (const e of entries) {
            if (e.key === k) byKey.push(e)
          }
        }
      }
      return uniqueEntryByKey(byKey, preferLive, liveOnly)
    }
    const focused = entries.filter((e) => {
      const es = sessOf(e)
      return ids.has(es.id) && (es.meta?.t === 'herdr' || es.meta?.t === 'tmux') && e.pane === es.meta.focused_pane
    })
    if (focused.length) return uniqueEntryByKey(focused, preferLive, liveOnly)
    const anyPane = entries.filter((e) => ids.has(sessOf(e).id))
    if (anyPane.length) return uniqueEntryByKey(anyPane, preferLive, liveOnly)
    if (opts?.tmuxKey) {
      const byTmux: E[] = []
      for (const ss of candSessions) {
        if (ss.persistence === 'tmux') {
          const k = opts.tmuxKey(ss)
          for (const e of entries) {
            if (!e.pane && e.key === k) {
              // Never match an entry from a different tmux server even if a legacy tmuxKey collides.
              const es = sessOf(e)
              if (ids.has(es.id) || sessionsShareTmuxServer(ss, es)) byTmux.push(e)
            }
          }
        }
      }
      return uniqueEntryByKey(byTmux, preferLive, liveOnly)
    }
    return undefined
  }

  const directSession = pick.s ? sessions.find((x) => x.id === pick.s) : undefined
  if (directSession) {
    const directLiveHit = matchInSessions([directSession], pick.pane, preferLive && !!pick.pane)
    if (directLiveHit) return directLiveHit
    // P2-7 + P2-8: Pane moved to another tmux session on the SAME tmux server.
    // Prefer a live moved pane on the same tmux server before falling back to a
    // historical exited row on directSession (only once directSession has a live summary).
    if (pick.pane && directSession.persistence === 'tmux' && directSession.meta?.t === 'tmux' && !directSession.meta.lost) {
      const sameServer = sessions.filter((x) => x.id !== directSession.id && sessionsShareTmuxServer(directSession, x))
      const movedLiveHit = matchInSessions(sameServer, pick.pane, preferLive)
      if (movedLiveHit) return movedLiveHit
    }
    if (preferLive && pick.pane) {
      return matchInSessions([directSession], pick.pane, false)
    }
    return undefined
  }

  if (!stable?.host || !stable.mux) return undefined
  const matchedSessions = sessions.filter((x) => sessionMatchesStableIdentity(x, stable))
  if (matchedSessions.length) {
    // Fail closed if a legacy tmux link without server identity matches
    // multiple distinct tmux sessions/servers on the same host.
    if (stable.mux === 'tmux' && !stable.tmuxSock && !stable.tmuxPid) {
      const distinctGroups = new Set(matchedSessions.map((x) => sessionGroupKey(x)))
      if (distinctGroups.size > 1) return undefined
    }
    const stableLiveHit = matchInSessions(matchedSessions, pick.pane, preferLive && !!pick.pane)
    if (stableLiveHit) return stableLiveHit
    // P2-7 + P2-8: Pane moved across sessions on the same tmux server (while s also changed).
    if (pick.pane && stable.mux === 'tmux') {
      const allLiveSummary = matchedSessions.every((x) => x.meta?.t === 'tmux' && !x.meta.lost)
      if (allLiveSummary) {
        const sameServer = sessions.filter(
          (x) =>
            x.persistence === 'tmux' &&
            x.host_id === stable.host &&
            (matchedSessions.some((m) => sessionsShareTmuxServer(m, x)) ||
              (!!(stable.tmuxSock || stable.tmuxPid) && tmuxServerMatches(x, stable.tmuxSock, stable.tmuxPid))),
        )
        const movedHit = matchInSessions(sameServer, pick.pane, preferLive)
        if (movedHit) return movedHit
      }
    }
    if (preferLive && pick.pane) {
      return matchInSessions(matchedSessions, pick.pane, false)
    }
    return undefined
  }

  // P2-7: Original tmux session was closed after moving its pane to another
  // session on the same tmux server (identified by tmuxSock / tmuxPid).
  if (pick.pane && stable.mux === 'tmux' && (stable.tmuxSock || stable.tmuxPid)) {
    const sameServer = sessions.filter(
      (x) => x.persistence === 'tmux' && x.host_id === stable.host && tmuxServerMatches(x, stable.tmuxSock, stable.tmuxPid),
    )
    return matchInSessions(sameServer, pick.pane, preferLive)
  }
  return undefined
}
