// Pure presentation logic for the terminal ended overlay (item 021).
// Distinguishes cases where the remote multiplexer session is still running
// ("Reconnect") from cases where the remote session or plain shell has already
// exited ("New session with same name" / "New herdr session" / "New terminal"),
// and avoids exposing raw exit code 0 to end users.

import type { SessionPersistence } from './wheelPolicy'

export interface EndedBannerInput {
  status: string
  end: { state: 'exited' | 'lost' | 'closed'; code: number; reason: string; reasonCode?: string } | null
  watch: boolean
  gatewayStopped: boolean
  adminEnded: boolean
  goneByRestart: boolean
  persistence: SessionPersistence
  muxName?: string
  detached?: boolean
}

export type EndedTextKey =
  | 'watch.revoked'
  | 'watch.gone'
  | 'term.ended.gone'
  | 'term.ended.restart'
  | 'term.ended.admin'
  | 'term.ended.closed'
  | 'term.ended.lost'
  | 'term.ended.lostMux'
  | 'term.ended.reconnectAuthFailed'
  | 'term.ended.reconnectHostKey'
  | 'term.ended.reconnectSessionGone'
  | 'term.ended.reconnectIdentityUnbound'
  | 'term.ended.reconnectWindowExceeded'
  | 'term.ended.reconnectHostChanged'
  | 'term.ended.reconnectStopped'
  | 'term.ended.plainExited'
  | 'term.ended.tmuxExited'
  | 'term.ended.tmuxExitedNamed'
  | 'term.ended.tmuxDetached'
  | 'term.ended.tmuxDetachedNamed'
  | 'term.ended.herdrExited'
  | 'term.ended.herdrExitedNamed'
  | 'term.ended.herdrDetached'
  | 'term.ended.herdrDetachedNamed'

export type EndedActionKey =
  | 'term.reopen'
  | 'term.newSameName'
  | 'term.newTmux'
  | 'term.newHerdr'
  | 'term.newTerminal'

export interface EndedBannerModel {
  textKey: EndedTextKey
  textParams?: Record<string, string | number>
  actionKey: EndedActionKey
}

// Inspect the last non-empty lines of the terminal buffer to detect an
// intentional tmux/herdr client detach (`[detached ...]`), as opposed to the
// remote session ending (`[exited]`, `[lost server]`, shell EOF).
export function looksDetachedFromTerminalTail(lines: string[]): boolean {
  let seen = 0
  for (let i = lines.length - 1; i >= 0 && seen < 5; i--) {
    const trimmed = lines[i].trim()
    if (!trimmed) continue
    seen++
    if (/^\[detached(?:\s|\])/.test(trimmed)) return true
    if (/^\[(?:exited|server exited|lost server)\]/.test(trimmed)) return false
  }
  return false
}

function newSessionActionFor(persistence: SessionPersistence, muxName: string): EndedActionKey {
  if (persistence === 'tmux') return muxName ? 'term.newSameName' : 'term.newTmux'
  if (persistence === 'herdr') return muxName && muxName !== 'default' ? 'term.newSameName' : 'term.newHerdr'
  return 'term.newTerminal'
}

export function endedBannerModel(input: EndedBannerInput): EndedBannerModel {
  const { status, end, watch, gatewayStopped, adminEnded, goneByRestart, persistence, detached } = input
  const muxName = (input.muxName ?? '').trim()
  const isMux = persistence === 'tmux' || persistence === 'herdr'

  if (status === 'revoked') {
    return { textKey: 'watch.revoked', actionKey: 'term.reopen' }
  }
  if (status === 'gone') {
    if (watch) return { textKey: 'watch.gone', actionKey: 'term.reopen' }
    if (goneByRestart) {
      return { textKey: 'term.ended.restart', actionKey: isMux ? 'term.reopen' : 'term.newTerminal' }
    }
    return { textKey: 'term.ended.gone', actionKey: isMux ? 'term.reopen' : 'term.newTerminal' }
  }

  if (end) {
    if (end.state === 'exited') {
      if (persistence === 'tmux') {
        if (detached) {
          return muxName
            ? { textKey: 'term.ended.tmuxDetachedNamed', textParams: { name: muxName }, actionKey: 'term.reopen' }
            : { textKey: 'term.ended.tmuxDetached', actionKey: 'term.reopen' }
        }
        return muxName
          ? { textKey: 'term.ended.tmuxExitedNamed', textParams: { name: muxName }, actionKey: 'term.newSameName' }
          : { textKey: 'term.ended.tmuxExited', actionKey: 'term.newTmux' }
      }
      if (persistence === 'herdr') {
        const named = muxName !== '' && muxName !== 'default'
        if (detached) {
          return named
            ? { textKey: 'term.ended.herdrDetachedNamed', textParams: { name: muxName }, actionKey: 'term.reopen' }
            : { textKey: 'term.ended.herdrDetached', actionKey: 'term.reopen' }
        }
        return named
          ? { textKey: 'term.ended.herdrExitedNamed', textParams: { name: muxName }, actionKey: 'term.newSameName' }
          : { textKey: 'term.ended.herdrExited', actionKey: 'term.newHerdr' }
      }
      return { textKey: 'term.ended.plainExited', actionKey: 'term.newTerminal' }
    }

    if (end.state === 'lost') {
      switch (end.reasonCode) {
        case 'auth_failed':
          return { textKey: 'term.ended.reconnectAuthFailed', actionKey: 'term.reopen' }
        case 'host_key_mismatch':
          return { textKey: 'term.ended.reconnectHostKey', actionKey: 'term.reopen' }
        case 'session_not_found':
          return { textKey: 'term.ended.reconnectSessionGone', actionKey: newSessionActionFor(persistence, muxName) }
        case 'identity_unbound':
          return { textKey: 'term.ended.reconnectIdentityUnbound', actionKey: 'term.reopen' }
        case 'window_exceeded':
          return { textKey: 'term.ended.reconnectWindowExceeded', actionKey: isMux ? 'term.reopen' : 'term.newTerminal' }
        case 'host_changed':
          return { textKey: 'term.ended.reconnectHostChanged', actionKey: isMux ? 'term.reopen' : 'term.newTerminal' }
        case 'no_credential':
        case 'no_host_key':
        case 'jump_failed':
        case 'network_forbidden':
          return { textKey: 'term.ended.reconnectStopped', actionKey: isMux ? 'term.reopen' : 'term.newTerminal' }
      }
      return {
        textKey: isMux ? 'term.ended.lostMux' : 'term.ended.lost',
        actionKey: isMux ? 'term.reopen' : 'term.newTerminal',
      }
    }

    if (gatewayStopped) {
      return { textKey: 'term.ended.restart', actionKey: isMux ? 'term.reopen' : 'term.newTerminal' }
    }
    if (adminEnded) {
      return { textKey: 'term.ended.admin', actionKey: newSessionActionFor(persistence, muxName) }
    }
    return { textKey: 'term.ended.closed', actionKey: isMux ? 'term.reopen' : 'term.newTerminal' }
  }

  return { textKey: 'term.ended.closed', actionKey: isMux ? 'term.reopen' : 'term.newTerminal' }
}
