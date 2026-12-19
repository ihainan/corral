// Keyboard shortcut policy for "send now" in both the terminal view and the
// conversation composer. Kept pure so web/scripts/test-send-now-keys.mjs can
// exhaustively verify every combination of platform, setting, agent, and state.

export const CLAUDE_SEND_NOW_BYTES = '\x18\x13'

export type KeysApartMode = 'kitty' | 'xterm' | null

export type ComposerAgentKind = 'claude' | 'agy' | 'other'

export type ComposerKeyAction = 'send' | 'sendNow' | 'sendNowQueued' | null

// In a herdr session, the gateway pushes a fresh summary with focused_agent.
// Only send Claude's Ctrl+X Ctrl+S fallback when herdr's report is live and
// confirms Claude Code is in the focused pane.
export function isHerdrClaudeFocused(herdr: { focused_agent?: string; lost?: boolean } | null | undefined, herdrFresh: boolean): boolean {
  return !!herdr && !herdr.lost && herdrFresh && herdr.focused_agent === 'claude'
}

// Fallback byte sequence for physical Ctrl+Enter in the terminal when the
// browser has not seen kitty/modifyOtherKeys keyboard protocol (keysApart === null).
// Never occupies Cmd+Enter on Mac, never fires with Shift/Alt, and never sends
// Ctrl+X Ctrl+S unless Claude Code is confirmed as the foreground program
// (Ctrl+S freezes output in plain shells with XON/XOFF flow control).
export function terminalCtrlEnterBytes(opts: {
  key: string
  ctrlKey: boolean
  altKey: boolean
  metaKey: boolean
  shiftKey: boolean
  keysApart: KeysApartMode
  claudeFocused: boolean
}): string | null {
  if (opts.keysApart !== null) return null
  if (opts.key !== 'Enter' || !opts.ctrlKey || opts.altKey || opts.metaKey || opts.shiftKey) return null
  return opts.claudeFocused ? CLAUDE_SEND_NOW_BYTES : null
}

// Active keyboard shortcut label for "send now" in the conversation composer.
// Matches the composer's existing Mac naming ("Return", "Shift", "⌘Return").
export function sendNowShortcutLabel(isMac: boolean, composerEnter: string): string {
  if (composerEnter === 'send') return isMac ? '⌘Return' : 'Ctrl+Enter'
  return isMac ? 'Shift+⌘Return' : 'Ctrl+Shift+Enter'
}

// Decides what an Enter (or Antigravity's Alt+M) keydown in the conversation
// composer should trigger.
//
// - When composerEnter === 'send':
//     Enter -> 'send' (on keyboard devices)
//     Mod+Enter -> 'sendNow' (Claude/Agy working with draft),
//                  'sendNowQueued' (Claude working, empty box, user has queued msgs),
//                  else 'send' (preserves existing behavior)
// - When composerEnter !== 'send' (Mod+Enter is already normal send):
//     Enter -> null (newline)
//     Mod+Enter -> 'send' (normal send, unchanged)
//     Mod+Shift+Enter -> 'sendNow' / 'sendNowQueued' under the same conditions,
//                        else 'send' (preserves existing behavior)
export function composerEnterAction(opts: {
  key: string
  code?: string
  ctrlKey: boolean
  metaKey: boolean
  shiftKey: boolean
  altKey: boolean
  isMac: boolean
  hasKeyboard: boolean
  composerEnter: string
  agent: ComposerAgentKind
  working: boolean
  hasDraft: boolean
  hasUpload: boolean
  hasQueuedMine: boolean
}): ComposerKeyAction {
  const mod = opts.isMac ? opts.metaKey && !opts.ctrlKey : opts.ctrlKey && !opts.metaKey
  const anyMod = opts.metaKey || opts.ctrlKey

  if (opts.key === 'Enter' && !opts.altKey && mod) {
    const isSendNowChord = opts.composerEnter === 'send' ? !opts.shiftKey : opts.shiftKey
    if (isSendNowChord && opts.working && (opts.agent === 'claude' || opts.agent === 'agy')) {
      if (opts.hasDraft) return 'sendNow'
      if (!opts.hasUpload && opts.hasQueuedMine) return 'sendNowQueued'
    }
    return 'send'
  }

  if (opts.key === 'Enter' && anyMod) {
    return 'send'
  }

  const isAltM = opts.code === 'KeyM' || opts.key.toLowerCase() === 'm'
  if (
    opts.agent === 'agy' &&
    opts.working &&
    opts.altKey &&
    !opts.ctrlKey &&
    !opts.metaKey &&
    !opts.shiftKey &&
    isAltM
  ) {
    if (opts.hasDraft) return 'sendNow'
    if (!opts.hasUpload && opts.hasQueuedMine) return 'sendNowQueued'
  }

  if (opts.key === 'Enter' && opts.hasKeyboard && opts.composerEnter === 'send' && !opts.shiftKey && !opts.altKey && !anyMod) {
    return 'send'
  }

  return null
}
