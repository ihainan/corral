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

// isInterruptedReturnedDraft reports whether a Claude Code terminal box_draft
// matches the message that was just interrupted on the same bound process.
export function isInterruptedReturnedDraft(input: {
  agent?: string
  bind: string
  draft?: string
  recent: RecentInterrupt | null
  now?: number
}): boolean {
  const { agent, bind, draft, recent, now = Date.now() } = input
  if ((agent ?? 'claude') !== 'claude') return false
  if (!recent || !bind || recent.bind !== bind) return false
  if (now - recent.at > INTERRUPT_DRAFT_WINDOW_MS || now < recent.at - 1000) return false
  const got = normalizeDraftCompare(draft ?? '')
  const sent = normalizeDraftCompare(recent.text)
  if (!got || !sent) return false
  if (got === sent) return true
  // Backend clips box_draft.text at 200 chars (possibly with trailing ellipsis).
  const prefix = got.endsWith('…') ? got.slice(0, -1).trimEnd() : got
  return prefix.length >= 80 && sent.startsWith(prefix)
}

const isInterruptNoteText = (s?: string) =>
  s === '[Request interrupted by user]' || s === '[Request interrupted by user for tool use]'

export interface EntryLikeForInterrupt {
  seq: number
  role: string
  gone?: boolean
  parts: { text?: string }[]
}

// shouldShowLocalInterruptNote reports whether the UI should display a local
// "[Request interrupted by user]" note because the user just interrupted this
// bound process and the agent's log did not write an explicit interrupt note
// (e.g. Claude Code interrupted before writing one and restoring the prompt).
export function shouldShowLocalInterruptNote(input: {
  bind: string
  recent: RecentInterrupt | null
  entries: EntryLikeForInterrupt[]
  working: boolean
}): boolean {
  const { bind, recent, entries, working } = input
  if (!recent || !bind || recent.bind !== bind || working) return false
  for (let i = entries.length - 1; i >= 0; i--) {
    const e = entries[i]
    if (e.gone) continue
    if (e.seq > recent.afterSeq && e.role === 'user') return false
    if (e.seq >= recent.afterSeq && e.role === 'note' && e.parts.some((p) => isInterruptNoteText(p.text))) return false
  }
  return true
}
