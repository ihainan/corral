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
  userSeq?: number
  round?: number
}

// normalizeDraftCompare preserves all whitespace verbatim (only normalizing
// CRLF line endings) so edits that change whitespace (e.g. `printf "a  b"` ->
// `printf "a b"`) are never mistaken for an untouched returned draft.
export function normalizeDraftCompare(s: string): string {
  return s.replace(/\r\n?/g, '\n')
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

// isInterruptedReturnedDraft reports whether a Claude Code or Antigravity
// terminal box_draft matches the exact message that was just interrupted on the
// same bound process. Fail-closed: never matches truncated/incomplete drafts,
// non-">" prompts, folded/attached boxes, round changes, or when newer user
// input/queued messages arrived after the interrupt.
export function isInterruptedReturnedDraft(input: {
  agent?: string
  bind: string
  draft?: string
  complete?: boolean
  truncated?: boolean
  chevron?: string
  recent: RecentInterrupt | null
  entries?: EntryLikeForInterrupt[]
  round?: number
  hasNewInputAfter?: boolean
  now?: number
}): boolean {
  const { agent, bind, draft, complete, truncated, chevron, recent, entries, round, hasNewInputAfter, now = Date.now() } = input
  const kind = agent ?? 'claude'
  if (kind !== 'claude' && kind !== 'agy') return false
  if (!recent || !sameInterruptBind(recent.bind, bind)) return false
  if (now - recent.at > INTERRUPT_DRAFT_WINDOW_MS || now < recent.at - 1000) return false
  if (truncated || complete === false || hasNewInputAfter) return false
  if (kind === 'agy') {
    if (complete !== true) return false
    if (chevron !== '>') return false
    if (recent.userSeq === undefined) return false
    if (recent.round === undefined || round === undefined || round !== recent.round) return false
  } else if (recent.round !== undefined && round !== undefined && round !== recent.round) {
    return false
  }
  const got = normalizeDraftCompare(draft ?? '')
  const sent = normalizeDraftCompare(recent.text)
  if (!got || !sent) return false
  if (got !== sent) return false
  if (entries) {
    let usersAfter = 0
    for (let i = entries.length - 1; i >= 0; i--) {
      const e = entries[i]
      if (e.gone) continue
      const newerThanInterrupt =
        e.seq > recent.afterSeq || (recent.userSeq !== undefined && e.seq > recent.userSeq)
      if (newerThanInterrupt && e.role === 'user') {
        if (kind === 'agy') return false
        usersAfter++
        if (usersAfter > 1 || entryUserText(e) !== sent) return false
      }
    }
  }
  return true
}

const isInterruptNoteText = (s?: string) =>
  s === '[Request interrupted by user]' || s === '[Request interrupted by user for tool use]'

// isInterruptedTurn reports whether the latest non-gone entry of a conversation
// is an explicit user-interrupt marker (e.g. Devin's [Response interrupted by
// user] mapped to [Request interrupted by user], canceled tool approval, or
// local interrupt note). Any subsequent user/assistant entry clears it.
export function isInterruptedTurn(entries: EntryLikeForInterrupt[]): boolean {
  for (let i = entries.length - 1; i >= 0; i--) {
    const e = entries[i]
    if (e.gone) continue
    return e.role === 'note' && e.parts.some((p) => isInterruptNoteText(p.text))
  }
  return false
}

export interface EntryLikeForInterrupt {
  seq: number
  role: string
  gone?: boolean
  ts?: string
  parts: { kind?: string; text?: string; event?: { kind?: string; ic?: string } }[]
}

export interface ConvoExitInfo {
  exited: boolean
  abnormal: boolean
  reason?: string
  at?: number
}

const EXIT_BYE_RE = /^(Goodbye|Bye|See ya|Catch you later)!?$/
const EXIT_CMD_RE = /^\/(?:exit|quit)(?:\s|$)/
const ABNORMAL_EXIT_CODE_RE = /\b(?:process\s+)?exited\s+with\s+(?:exit\s+)?code\s+(-?[1-9]\d*)\b/i
const ABNORMAL_SIGNAL_RE = /\b(?:killed|terminated)\s+by\s+signal\s+([A-Z0-9]+)\b|\b(SIGKILL|SIGSEGV|SIGABRT|SIGTERM|SIGBUS|SIGFPE)\b/i
const ABNORMAL_CRASH_RE = /\b(?:fatal\s+error|panic:|segmentation\s+fault|out\s+of\s+memory|oom[\s-]*kill(?:ed)?|crashed)\b/i

function isExitEntry(e: EntryLikeForInterrupt): boolean {
  if (e.role === 'note') {
    return e.parts.some(
      (p) =>
        (p.kind === 'event' && p.event?.kind === 'said' && p.event?.ic === 'exit') ||
        (!!p.text && EXIT_BYE_RE.test(p.text.trim())),
    )
  }
  if (e.role === 'user') {
    return e.parts.length === 1 && e.parts[0]?.kind === 'text' && !!e.parts[0]?.text && EXIT_CMD_RE.test(e.parts[0].text.trim())
  }
  return false
}

function abnormalExitReasonOf(e: EntryLikeForInterrupt): string | undefined {
  if (e.role !== 'note') return undefined
  for (const p of e.parts) {
    const text = (p.text ?? '').trim()
    if (!text) continue
    const sig = ABNORMAL_SIGNAL_RE.exec(text)
    if (sig) return 'exit_signal:' + (sig[1] || sig[2]).toUpperCase()
    const code = ABNORMAL_EXIT_CODE_RE.exec(text)
    if (code) return 'exit_code:' + code[1]
    if (ABNORMAL_CRASH_RE.test(text)) return 'crash'
  }
  return undefined
}

// classifyConvoExit inspects the trailing non-gone entry of a conversation log
// to classify explicit normal exits (/exit, /quit, Goodbye!) vs abnormal exits
// (non-zero exit code / signal / crash notice). Unknown tails default to
// { exited: false, abnormal: false }.
export function classifyConvoExit(entries: EntryLikeForInterrupt[]): ConvoExitInfo {
  for (let i = entries.length - 1; i >= 0; i--) {
    const e = entries[i]
    if (e.gone || e.parts.length === 0) continue
    const tsMs = e.ts ? Date.parse(e.ts) : NaN
    const at = Number.isFinite(tsMs) && tsMs > 0 ? tsMs : undefined
    if (isExitEntry(e)) {
      return { exited: true, abnormal: false, at }
    }
    const abnormalReason = abnormalExitReasonOf(e)
    if (abnormalReason) {
      return { exited: true, abnormal: true, reason: abnormalReason, at }
    }
    return { exited: false, abnormal: false }
  }
  return { exited: false, abnormal: false }
}

// isExitedTurn reports whether the latest non-gone, non-empty entry in a
// conversation is an explicit agent exit (/exit, /quit, "Goodbye!", or crash exit).
// Any subsequent user or assistant entry clears it.
export function isExitedTurn(entries: EntryLikeForInterrupt[]): boolean {
  return classifyConvoExit(entries).exited
}

// convoExitedAt returns the unix-ms timestamp of the trailing exit entry when
// isExitedTurn(entries) is true, or undefined otherwise.
export function convoExitedAt(entries: EntryLikeForInterrupt[]): number | undefined {
  const info = classifyConvoExit(entries)
  return info.exited ? info.at : undefined
}

function entryUserText(e: EntryLikeForInterrupt): string {
  return normalizeDraftCompare(e.parts.map((p) => p.text ?? '').join('\n'))
}

// shouldShowLocalInterruptNote reports whether the UI should display a local
// "[Request interrupted by user]" note because the user just interrupted this
// bound process and the agent's log did not write an explicit interrupt note
// (e.g. Claude Code 2.1.334 interrupted before producing output, or OpenCode
// interrupted mid-stream).
//
// Only hides the local marker when:
//  - the agent's log itself wrote an explicit interrupt note,
//  - a new user turn started after the interrupt, OR
//  - an explicit normal turn completion (turnCompleted=true) occurred.
// Late-arriving assistant tool calls, thinking blocks, or partial output after
// pressing Stop do NOT count as a normal turn completion.
export function shouldShowLocalInterruptNote(input: {
  bind: string
  recent: RecentInterrupt | null
  entries: EntryLikeForInterrupt[]
  working: boolean
  turnCompleted?: boolean
}): boolean {
  const { bind, recent, entries, working, turnCompleted = false } = input
  if (!recent || !sameInterruptBind(recent.bind, bind) || working || turnCompleted) return false
  const sentExact = normalizeDraftCompare(recent.text)
  let usersAfter = 0
  for (let i = entries.length - 1; i >= 0; i--) {
    const e = entries[i]
    if (e.gone) continue
    if (e.seq >= recent.afterSeq && e.role === 'note' && e.parts.some((p) => isInterruptNoteText(p.text))) {
      return false
    }
    if (e.seq > recent.afterSeq && e.role === 'user') {
      usersAfter++
      // Allow the interrupted turn's own user message arriving in the log
      // slightly after press('stop') was clicked, provided it matches the
      // interrupted message text verbatim.
      if (!(usersAfter === 1 && sentExact && entryUserText(e) === sentExact)) {
        return false
      }
    }
  }
  return true
}
