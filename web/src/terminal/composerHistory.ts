import type { ConvoEntry, ConvoQueued } from './conversation'

// Pure per-session composer history helpers shared by AgentsChat and Terminal.
// Kept free of React/DOM so unit tests can exercise history building,
// deduplication, Up/Down stepping, and IME composition guards directly.

export const COMPOSER_HISTORY_MAX = 50

export interface PendingSentItem {
  shown?: string
  text: string
}

// Extract the user's own text from a conversation log entry.
export function userEntryText(entry: Pick<ConvoEntry, 'role' | 'parts'>): string {
  if (entry.role !== 'user') return ''
  return entry.parts
    .filter((p) => p.kind === 'text' && typeof p.text === 'string')
    .map((p) => p.text!)
    .join('\n')
}

// Deduplicate oldest-to-newest, keeping the latest occurrence of each non-blank
// message and capping to the most recent `max` entries.
export function dedupeHistory(items: ReadonlyArray<string>, max = COMPOSER_HISTORY_MAX): string[] {
  const seen = new Set<string>()
  const rev: string[] = []
  for (let i = items.length - 1; i >= 0; i--) {
    const item = items[i]
    if (!item.trim() || seen.has(item)) continue
    seen.add(item)
    rev.push(item)
    if (rev.length >= max) break
  }
  rev.reverse()
  return rev
}

// Build a single agent conversation's input history (oldest first, deduplicated):
// 1. User messages already in this session's conversation log (survives reload)
// 2. User messages queued in this session's log (excluding peer messages/notes)
// 3. Messages just sent from this page that have not appeared in the log yet
export function buildAgentHistory(input: {
  entries: ReadonlyArray<Pick<ConvoEntry, 'role' | 'parts'>>
  queued?: ReadonlyArray<Pick<ConvoQueued, 'text' | 'from' | 'note'>>
  pending?: ReadonlyArray<PendingSentItem>
  max?: number
}): string[] {
  const raw: string[] = []
  for (const e of input.entries) {
    const text = userEntryText(e)
    if (text.trim()) raw.push(text)
  }
  for (const q of input.queued ?? []) {
    if (!q.from && !q.note && q.text.trim()) raw.push(q.text)
  }
  for (const p of input.pending ?? []) {
    const text = p.shown ?? p.text
    if (text.trim()) raw.push(text)
  }
  return dedupeHistory(raw, input.max ?? COMPOSER_HISTORY_MAX)
}

// Per-session/pane key for Terminal page history (namespaced apart from
// AgentsChat's 'agents ...' keys).
export function terminalHistoryKey(sessionId: string, focusedPane?: string): string {
  return focusedPane ? `term ${sessionId} ${focusedPane}` : `term ${sessionId}`
}

export interface ComposerHistoryKeyEvent {
  key: string
  shiftKey?: boolean
  altKey?: boolean
  metaKey?: boolean
  ctrlKey?: boolean
  isComposing?: boolean
  keyCode?: number
  selectionStart: number | null
  selectionEnd: number | null
  valueLength: number
}

// Decide whether a composer textarea keydown should step backward (-1),
// forward (1), or leave normal cursor movement alone (0).
// Never triggers during IME composition (isComposing / keyCode 229 / Process),
// while dictation is active, with modifier keys or a non-collapsed selection,
// or when the caret is not at the start (ArrowUp) / end (ArrowDown).
export function composerHistoryKeyDirection(
  e: ComposerHistoryKeyEvent,
  dictationBusy = false,
): -1 | 1 | 0 {
  if (dictationBusy) return 0
  if (e.isComposing || e.keyCode === 229 || e.key === 'Process') return 0
  if (e.shiftKey || e.altKey || e.metaKey || e.ctrlKey) return 0
  if (e.selectionStart === null || e.selectionEnd === null || e.selectionStart !== e.selectionEnd) return 0
  if (e.key === 'ArrowUp' && e.selectionStart === 0) return -1
  if (e.key === 'ArrowDown' && e.selectionEnd === e.valueLength) return 1
  return 0
}

export interface HistoryStepResult {
  handled: boolean
  changed: boolean
  nextPos: string | null
  nextText: string
  caret: number
}

// Compute one Up (-1) or Down (+1) step through a single session's history.
// Stops at the oldest entry of this session; stepping Down past the newest
// restores `stashedDraft` and clears `nextPos` to null.
export function stepComposerHistory(input: {
  history: ReadonlyArray<string>
  currentPos: string | null
  stashedDraft: string
  dir: -1 | 1
}): HistoryStepResult {
  const { history, currentPos, stashedDraft, dir } = input
  if (currentPos === null && dir > 0) {
    return { handled: false, changed: false, nextPos: null, nextText: stashedDraft, caret: stashedDraft.length }
  }
  let pos = currentPos !== null ? history.lastIndexOf(currentPos) : history.length
  if (pos < 0) pos = history.length
  if (dir < 0) {
    if (pos === 0) {
      return {
        handled: history.length > 0,
        changed: false,
        nextPos: currentPos,
        nextText: currentPos ?? stashedDraft,
        caret: 0,
      }
    }
    pos--
  } else {
    pos++
  }
  const nextPos = pos < history.length ? history[pos] : null
  const nextText = nextPos ?? stashedDraft
  return {
    handled: true,
    changed: true,
    nextPos,
    nextText,
    caret: dir < 0 ? 0 : nextText.length,
  }
}
