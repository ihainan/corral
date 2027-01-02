// Wheel & touch scroll protection for multiplexer sessions (tmux / herdr).
//
// In xterm.js, when the terminal is in the alternate screen buffer and mouse
// tracking does not capture wheel events (mouseTrackingMode is 'none' or 'x10',
// or Shift is held to bypass mouse reporting), xterm's default wheel handler
// converts wheel events into Up/Down arrow keys sent to the PTY. Inside tmux
// or herdr that recalls shell history commands onto the live prompt, where the
// next Enter executes an unintended command.
//
// We never allow wheel or touch scroll events in tmux/herdr sessions to fall
// through to xterm's alternate-buffer arrow-key translation.

export type SessionPersistence = 'none' | 'tmux' | 'herdr' | 'acp' | undefined
export type BufferType = 'normal' | 'alternate'
export type MouseTrackingMode = 'none' | 'x10' | 'vt200' | 'drag' | 'any'

export interface WheelGuardInput {
  persistence: SessionPersistence
  bufferType: BufferType
  mouseTrackingMode: MouseTrackingMode
  shiftKey: boolean
}

// Returns true when xterm's default wheel handling would convert the wheel
// event into Up/Down arrow keys inside a tmux or herdr session and must be
// blocked.
export function shouldBlockAlternateWheel(input: WheelGuardInput): boolean {
  if (input.persistence !== 'tmux' && input.persistence !== 'herdr') return false
  if (input.bufferType !== 'alternate') return false
  if (input.shiftKey) return true
  return input.mouseTrackingMode === 'none' || input.mouseTrackingMode === 'x10'
}

// Infer session persistence before /api/sessions/{id} finishes loading using the
// locally remembered open choice (corral.sessOpen.<id>).
export function inferSessionPersistence(
  infoPersistence: SessionPersistence,
  savedChoiceKind?: string,
): SessionPersistence {
  if (infoPersistence === 'tmux' || infoPersistence === 'herdr' || infoPersistence === 'none') {
    return infoPersistence
  }
  if (savedChoiceKind === 'tmux' || savedChoiceKind === 'tmux_new') return 'tmux'
  if (savedChoiceKind === 'herdr' || savedChoiceKind === 'herdr_new') return 'herdr'
  if (savedChoiceKind === 'shell') return 'none'
  return undefined
}
