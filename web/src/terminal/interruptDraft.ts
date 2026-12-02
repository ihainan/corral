// Helpers for post-interrupt behavior in Chat Mode:
// 1. Suppressing the "unsent text in terminal input box" warning card (and
//    silently clearing the box) when Claude Code restores the just-interrupted
//    user message back into its own input box.
// 2. Showing a consistent "Interrupted" marker when an interrupted turn leaves
//    no explicit "[Request interrupted by user]" note in the conversation log.

export const INTERRUPT_DRAFT_WINDOW_MS = 25000

export interface RecentInterrupt {
  bind: string
  text: string
  at: number
  afterSeq: number
}

export function normalizeDraftCompare(s: string): string {
  return s.replace(/\s+/g, ' ').trim()
}

const ZERO_SESSION = '00000000-0000-0000-0000-000000000000'

function sameInterruptBind(recentBind: string, bind: string): boolean {
  if (!recentBind || !bind) return false
  if (recentBind === bind) return true
  // First-turn interrupt before session UUID was assigned: match pane/pid/start.
  if (recentBind.endsWith(' ' + ZERO_SESSION)) {
    const prefix = recentBind.slice(0, -(ZERO_SESSION.length))
    return bind.startsWith(prefix)
  }
  return false
}

// isInterruptedReturnedDraft reports whether a Claude Code terminal box_draft
// matches the exact message that was just interrupted on the same bound process.
// Never matches truncated drafts or partial prefixes so user edits are preserved.
export function isInterruptedReturnedDraft(input: {
  agent?: string
  bind: string
  draft?: string
  truncated?: boolean
  recent: RecentInterrupt | null
  now?: number
}): boolean {
  const { agent, bind, draft, truncated, recent, now = Date.now() } = input
  if ((agent ?? 'claude') !== 'claude') return false
  if (!recent || !sameInterruptBind(recent.bind, bind)) return false
  if (now - recent.at > INTERRUPT_DRAFT_WINDOW_MS || now < recent.at - 1000) return false
  if (truncated) return false
  const got = normalizeDraftCompare(draft ?? '')
  const sent = normalizeDraftCompare(recent.text)
  if (!got || !sent) return false
  return got === sent
}

const isInterruptNoteText = (s?: string) =>
  s === '[Request interrupted by user]' || s === '[Request interrupted by user for tool use]'

export interface EntryLikeForInterrupt {
  seq: number
  role: string
  gone?: boolean
  parts: { text?: string }[]
}

function entryUserText(e: EntryLikeForInterrupt): string {
  return normalizeDraftCompare(e.parts.map((p) => p.text ?? '').join('\n'))
}

// shouldShowLocalInterruptNote reports whether the UI should display a local
// "[Request interrupted by user]" note because the user just interrupted this
// bound process and the agent's log did not write an explicit interrupt note
// (e.g. Claude Code 2.1.334 interrupted before producing output, leaving only
// the lone user message with no assistant reply and no interrupted marker).
export function shouldShowLocalInterruptNote(input: {
  bind: string
  recent: RecentInterrupt | null
  entries: EntryLikeForInterrupt[]
  working: boolean
}): boolean {
  const { bind, recent, entries, working } = input
  if (!recent || !sameInterruptBind(recent.bind, bind) || working) return false
  const sentNorm = normalizeDraftCompare(recent.text)
  let usersAfter = 0
  let matchedLateUserSeq: number | null = null
  for (let i = entries.length - 1; i >= 0; i--) {
    const e = entries[i]
    if (e.gone) continue
    if (e.seq >= recent.afterSeq && e.role === 'note' && e.parts.some((p) => isInterruptNoteText(p.text))) {
      return false
    }
    if (e.seq > recent.afterSeq && e.role === 'assistant') {
      // A real assistant reply arrived after the interrupt: normal completed turn.
      return false
    }
    if (e.seq > recent.afterSeq && e.role === 'user') {
      usersAfter++
      // Allow the interrupted turn's own user message arriving in the log
      // slightly after press('stop') was clicked, provided it matches the
      // interrupted message text and has no assistant reply after it.
      if (usersAfter === 1 && sentNorm && entryUserText(e) === sentNorm) {
        matchedLateUserSeq = e.seq
      } else {
        return false
      }
    }
  }
  if (matchedLateUserSeq !== null) {
    // Double-check no assistant entry exists after that late-arriving user message.
    for (let i = entries.length - 1; i >= 0; i--) {
      const e = entries[i]
      if (e.gone || e.seq <= matchedLateUserSeq) continue
      if (e.role === 'assistant') return false
    }
  }
  return true
}
