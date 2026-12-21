// What became of a message sent from the conversation, as far as its log
// says. Claude Code writes a row the moment it takes Enter (a user row at
// rest, a queue row while it works), but not the words as they went: a path
// to a picture alone on its line becomes "[Image #N]" at the front, blank
// lines go, a path among words stays (plans/chat-parity.md). So a row is
// never told by its words: the next submission in the log after a message
// went is taken to be it, for what the page shows only. The words count where
// a mistake would cost something: letting go of a draft (sameMessage).

// (A path to a picture, as the composer or a person writes one.)
const PICTURE = /'[^']*\.(?:png|jpe?g|gif|webp)'|"[^"]*\.(?:png|jpe?g|gif|webp)"|(?:~|\/)[^\s'"]*\.(?:png|jpe?g|gif|webp)\b/gi
const IMAGE_TOKEN = /\[Image #\d+\]/g

const picturesIn = (s: string) => (s.match(PICTURE) ?? []).map((p) => p.replace(/^['"]|['"]$/g, ''))
const wordsOf = (s: string) => s.replace(IMAGE_TOKEN, ' ').replace(PICTURE, ' ').replace(/\s+/g, '')

// The same message, however it was written down: the same words, and each
// path it was sent with still there as a path or gone for a placeholder. (A
// path the log has that was not sent is another message's: "delete a.png" is
// not "delete b.png". Nothing but pictures: nothing to tell it by.)
export function sameMessage(logged: string, sent: string): boolean {
  const w = wordsOf(sent)
  if (!w || wordsOf(logged) !== w) return false
  const rest = picturesIn(sent)
  for (const k of picturesIn(logged)) {
    const at = rest.indexOf(k)
    if (at < 0) return false
    rest.splice(at, 1)
  }
  return rest.length === (logged.match(IMAGE_TOKEN)?.length ?? 0)
}

// Whether a sent message was merged into a combined user turn (for example,
// when an agent dequeues multiple queued messages into one turn separated by
// newlines). Matches either the message's words + pictures, or exact picture
// paths when a message has no text.
export function containedInMessage(logged: string, sent: string): boolean {
  const w = wordsOf(sent)
  const sentPics = picturesIn(sent)
  const loggedPics = picturesIn(logged)
  const loggedTokens = logged.match(IMAGE_TOKEN)?.length ?? 0
  if (!w) {
    if (!sentPics.length) return false
    return sentPics.every((k) => loggedPics.includes(k))
  }
  if (!wordsOf(logged).includes(w)) return false
  let unmatchedPics = 0
  for (const k of sentPics) {
    if (!loggedPics.includes(k)) unmatchedPics++
  }
  return unmatchedPics <= loggedTokens
}

// A row the log has of something submitted: its place, its time, its words.
export interface Submission {
  key: number
  seq?: number // (a turn's; a message still queued has none)
  ts?: string
  text: string
}
export interface Waiting {
  id: number
  text: string
  at: number
  after: number // the log's last seq when it went
  beforeQueued?: number[] // what waited in its queue when it went: not this one's
  afterTs?: string // and that row's time: read anew (other seqs), only later ones count
  queued?: boolean // (a Codex's, queued after its turn: in the log later than ones sent after it)
  unqueued?: boolean // (that one, its turn stopped, put back in its input: paired as it, still by its words)
}

// (Clocks of the host and the browser may differ this much.)
const CLOCK_LEEWAY_MS = 60000

export const SENT_SUB_TAIL_MIN = 200

// Narrow large entry arrays to the recent tail window needed to cover all
// pending sent items ONLY when every pending item has a reliable positive
// finite `after` seq lower bound and the entries array exhibits a valid
// monotonic seq boundary (`entries[cut].seq <= minAfter`). Otherwise fall
// back to scanning the full `entries` array so reloads (`after = -Infinity`),
// generation resets, or untimestamped entries never miss a delivered message.
export function recentUserEntrySlice<E extends { role: string; seq: number; ts?: string }>(
  entries: readonly E[],
  waiting: readonly Pick<Waiting, 'at' | 'after'>[],
): readonly E[] {
  const n = entries.length
  if (n <= SENT_SUB_TAIL_MIN || waiting.length === 0) return entries
  let minAfter = Infinity
  for (const p of waiting) {
    if (!Number.isFinite(p.after) || p.after <= 0) return entries
    if (p.after < minAfter) minAfter = p.after
  }
  if (!Number.isFinite(minAfter) || minAfter <= 0) return entries

  const firstSeq = entries[0].seq
  const lastSeq = entries[n - 1].seq
  if (!Number.isFinite(firstSeq) || !Number.isFinite(lastSeq) || firstSeq > lastSeq) return entries
  if (firstSeq > minAfter) return entries

  let start = n - SENT_SUB_TAIL_MIN
  while (start > 0) {
    const prevSeq = entries[start - 1].seq
    if (!Number.isFinite(prevSeq)) return entries
    if (prevSeq <= minAfter) break
    start--
  }
  if (start <= 0) return entries

  const cutSeq = entries[start - 1].seq
  const startSeq = entries[start].seq
  if (!Number.isFinite(cutSeq) || !Number.isFinite(startSeq)) return entries
  if (cutSeq > minAfter || firstSeq > cutSeq || cutSeq > startSeq || startSeq > lastSeq) return entries
  return entries.slice(start)
}

export const camesAfter = (s: Submission, p: Waiting) => {
  if (s.seq !== undefined && s.seq <= p.after) return false
  if (s.seq === undefined && p.beforeQueued?.includes(s.key)) return false
  const ts = s.ts ? Date.parse(s.ts) : NaN
  if (!isNaN(ts) && ts < p.at - CLOCK_LEEWAY_MS) return false
  return !(p.afterTs && !isNaN(ts) && ts <= Date.parse(p.afterTs))
}

// A command that opens a panel, or that Claude Code answers itself, may write
// no row at all: none is waited for, and only a row of that command is its own.
// (A command, not a path: a message may well begin with a picture's.)
export const isCommand = (text: string) => /^\/[\w:.-]+(?:\s|$)/.test(text.trimStart()) && !/\.(?:png|jpe?g|gif|webp)$/i.test(text.trimStart().split(/\s/, 1)[0])

export const squeezed = (t: string) => t.replace(/\s+/g, ' ').trim()

// Normalize leading "!" shell commands so "!echo ..." (as typed in chat) and
// "! echo ..." (as parsed from Claude Code's <bash-input>) compare equal.
const pairWords = (t: string) => squeezed(t).replace(/^!\s*/, '!')

function untimedQueueKey(norm: string, occ: number): number {
  const s = norm + '\0' + occ
  let h = 0x811c9dc5
  for (let i = 0; i < s.length; i++) {
    h ^= s.charCodeAt(i)
    h = Math.imul(h, 0x01000193)
  }
  return -(((h >>> 0) % 0x7ffffffe) + 1)
}

// A queue's rows as submissions: placed by their time, apart from the seqs by
// their sign, and of the same millisecond by their order. Untimed rows scraped
// from a terminal queue (e.g. Antigravity) get stable negative hash keys in
// [-2147483647, -1], disjoint from timestamp keys (< -1e14) and seq keys (>= 1).
// Not another session's, nor a notice.
export function queueRows(queued: { text: string; ts?: string; from?: string; note?: boolean }[] | undefined): Submission[] {
  const seen = new Map<number, number>()
  const untimedSeen = new Map<string, number>()
  return (queued ?? []).flatMap((q) => {
    if (q.from || q.note) return []
    const ms = q.ts ? Date.parse(q.ts) : NaN
    if (!isNaN(ms)) {
      const n = seen.get(ms) ?? 0
      seen.set(ms, n + 1)
      return [{ key: -(ms * 100 + n), ts: q.ts, text: q.text }]
    }
    const norm = squeezed(q.text)
    if (!norm) return []
    const occ = untimedSeen.get(norm) ?? 0
    untimedSeen.set(norm, occ + 1)
    return [{ key: untimedQueueKey(norm, occ), text: q.text }]
  })
}

export function matchesUntimedQueueText(queuedText: string, sentText: string): boolean {
  if (isCommand(sentText)) return false
  if (sameMessage(queuedText, sentText)) return true
  const qNorm = pairWords(queuedText)
  const sNorm = pairWords(sentText)
  if (qNorm && qNorm === sNorm) return true
  if (/(\.\.\.|…)$/.test(qNorm)) {
    const prefix = qNorm.replace(/\s*(?:\.\.\.|…)$/, '')
    const pWords = wordsOf(prefix)
    const pCmp = pWords || prefix.replace(/\s+/g, '')
    const sCmp = pWords ? wordsOf(sentText) : sNorm.replace(/\s+/g, '')
    return pCmp.length >= 6 && sCmp.startsWith(pCmp)
  }
  return false
}

// Oldest message first, each the first submission since it went that no other
// has: which ones the log now shows gone, and with what.
export function pairSent<P extends Waiting>(waiting: P[], subs: Submission[], used: Set<number>): { p: P; s: Submission }[] {
  const out: { p: P; s: Submission }[] = []
  const taken = new Set<number>()
  for (const p of waiting) {
    const command = isCommand(p.text) ? p.text.trimStart().split(/\s/, 1)[0] : ''
    // (Queued after a turn, it comes after what was sent into that turn later:
    // its own words only, not the next in the log — review q-1; put back
    // in its input, the same: another sent into that turn may come later — p14-1.)
    const words = p.queued || p.unqueued ? pairWords(p.text).slice(0, 40) : ''
    const s = subs.find((x) => {
      if (used.has(x.key) || taken.has(x.key) || !camesAfter(x, p)) return false
      if (x.seq === undefined && !x.ts) {
        return !command && matchesUntimedQueueText(x.text, p.text)
      }
      return (!command || x.text.trimStart().split(/\s/, 1)[0] === command) && (!words || pairWords(x.text).startsWith(words))
    })
    if (!s) continue
    taken.add(s.key)
    out.push({ p, s })
  }
  return out
}
