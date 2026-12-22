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
const BACKEND_TRUNCATE_MIN_BYTES = 65532 // internal/convo maxText (64 KiB) minus max 4-byte UTF-8 rune boundary
const utf8Encoder = typeof TextEncoder !== 'undefined' ? new TextEncoder() : null

function utf8ByteLength(s: string): number {
  if (utf8Encoder) return utf8Encoder.encode(s).length
  let bytes = 0
  for (let i = 0; i < s.length; i++) {
    const code = s.charCodeAt(i)
    if (code <= 0x7f) bytes += 1
    else if (code <= 0x7ff) bytes += 2
    else if (code >= 0xd800 && code <= 0xdbff) {
      bytes += 4
      i++
    } else bytes += 3
  }
  return bytes
}

export const picturesIn = (s: string) => (s.match(PICTURE) ?? []).map((p) => p.replace(/^['"]|['"]$/g, ''))
const wordsOf = (s: string) => s.replace(IMAGE_TOKEN, ' ').replace(PICTURE, ' ').replace(/\s+/g, '')

function basenameOf(p: string): string {
  const clean = p.replace(/^['"]|['"]$/g, '')
  const idx = clean.lastIndexOf('/')
  return idx >= 0 ? clean.slice(idx + 1) : clean
}

function samePictureList(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && a.every((p, i) => p === b[i])
}

function hasExplicitFilenames(queuedText: string, sentPics: readonly string[]): boolean {
  if (sentPics.length === 0) return false
  let rest = queuedText
  for (const pic of sentPics) {
    const base = basenameOf(pic)
    if (!base) return false
    const idx = rest.indexOf(base)
    if (idx < 0) return false
    rest = rest.slice(0, idx) + ' ' + rest.slice(idx + base.length)
  }
  return true
}

function mergedLoggedPictures(logged: string, loggedImagePaths?: string[]): string[] {
  const fromText = picturesIn(logged)
  if (!loggedImagePaths || loggedImagePaths.length === 0) return fromText
  // Start with concrete structured imagePaths, then include any additional
  // picture paths written directly in text that are not already represented.
  const out = [...loggedImagePaths]
  const remaining = [...loggedImagePaths]
  for (const p of fromText) {
    const idx = remaining.indexOf(p)
    if (idx >= 0) {
      remaining.splice(idx, 1)
    } else {
      out.push(p)
    }
  }
  return out
}

// The same message, however it was written down: the same words, and each
// path it was sent with still there as a path or gone for a placeholder. (A
// path the log has that was not sent is another message's: "delete a.png" is
// not "delete b.png". Image-only turns match ONLY when concrete imagePaths
// match count and order verbatim — NEVER on bare "[Image #0]" placeholders.)
export function sameMessage(logged: string, sent: string, loggedImagePaths?: string[]): boolean {
  const w = wordsOf(sent)
  const sentPics = picturesIn(sent)
  const loggedTokens = logged.match(IMAGE_TOKEN)?.length ?? 0
  if (!w) {
    if (!sentPics.length || wordsOf(logged)) return false
    if (loggedTokens > 0) return false
    const actualPics = mergedLoggedPictures(logged, loggedImagePaths)
    return actualPics.length === sentPics.length && actualPics.every((p, i) => p === sentPics[i])
  }
  if (wordsOf(logged) !== w) return false
  const rest = [...sentPics]
  for (const k of mergedLoggedPictures(logged, loggedImagePaths)) {
    const at = rest.indexOf(k)
    if (at < 0) return false
    rest.splice(at, 1)
  }
  return rest.length === loggedTokens
}

// Same as `sameMessage`, plus prefix matching when the backend truncated a
// long user message (64 KiB..100 KiB) at `maxText = 64 KiB` on a UTF-8 rune
// boundary (`part.truncated === true` or UTF-8 byte length >= 65532).
export function sameOrTruncatedMessage(
  logged: string,
  sent: string,
  loggedImagePaths?: string[],
  loggedTruncated?: boolean,
): boolean {
  if (sameMessage(logged, sent, loggedImagePaths)) return true
  const isTruncated = loggedTruncated === true || utf8ByteLength(logged) >= BACKEND_TRUNCATE_MIN_BYTES
  if (!isTruncated) return false
  const loggedWords = wordsOf(logged)
  if (!loggedWords) return false
  if (!wordsOf(sent).startsWith(loggedWords)) return false
  const rest = picturesIn(sent)
  for (const k of mergedLoggedPictures(logged, loggedImagePaths)) {
    const at = rest.indexOf(k)
    if (at < 0) return false
    rest.splice(at, 1)
  }
  return true
}

// Whether a sent message was merged into a combined user turn (for example,
// when an agent dequeues multiple queued messages into one turn separated by
// newlines). Matches either the message's words + pictures, or exact concrete
// picture paths (never bare "[Image #0]") when a message has no text.
export function containedInMessage(logged: string, sent: string, loggedImagePaths?: string[]): boolean {
  const w = wordsOf(sent)
  const sentPics = picturesIn(sent)
  const loggedPics = mergedLoggedPictures(logged, loggedImagePaths)
  const loggedTokens = logged.match(IMAGE_TOKEN)?.length ?? 0
  if (!w) {
    if (!sentPics.length || !loggedPics.length) return false
    if (loggedTokens > 0) return false
    // Require every sent image path to appear in order in loggedPics.
    let cursor = 0
    for (const k of sentPics) {
      const idx = loggedPics.indexOf(k, cursor)
      if (idx < 0) return false
      cursor = idx + 1
    }
    return true
  }
  if (!wordsOf(logged).includes(w)) return false
  const remaining = [...loggedPics]
  let unmatchedPics = 0
  for (const k of sentPics) {
    const idx = remaining.indexOf(k)
    if (idx >= 0) remaining.splice(idx, 1)
    else unmatchedPics++
  }
  return unmatchedPics <= loggedTokens
}

// A row the log has of something submitted: its place, its time, its words.
export interface Submission {
  key: number
  seq?: number // (a turn's; a message still queued has none)
  ts?: string
  text: string
  imagePaths?: string[]
  truncated?: boolean
  imageCount?: number // (untimed screen-scraped queue attachment count, e.g. agy "📎 N image(s)")
}
export type MatchStrength = 'strong' | 'weak'
export const isUntimedQueueSub = (s: Pick<Submission, 'seq' | 'ts'>): boolean => s.seq === undefined && !s.ts
export interface Waiting {
  id: number
  text: string
  at: number
  after: number // the log's last seq when it went
  beforeQueued?: number[] // what waited in its queue when it went: not this one's
  afterTs?: string // and that row's time: read anew (other seqs), only later ones count
  queued?: boolean // (a Codex's, queued after its turn: in the log later than ones sent after it)
  unqueued?: boolean // (that one, its turn stopped, put back in its input: paired as it, still by its words)
  unknownResult?: boolean // (409 corrald_unknown_result: delivery unconfirmed; never consume by seq order alone)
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
export function queueRows(
  queued:
    | readonly {
        text: string
        ts?: string
        from?: string
        note?: boolean
        image_count?: number
        imageCount?: number
      }[]
    | undefined,
): Submission[] {
  const seen = new Map<number, number>()
  const untimedSeen = new Map<string, number>()
  return (queued ?? []).flatMap((q) => {
    if (q.from || q.note) return []
    const rawImageCount =
      typeof q.imageCount === 'number'
        ? q.imageCount
        : typeof q.image_count === 'number'
          ? q.image_count
          : 0
    const imageCount = rawImageCount > 0 ? Math.floor(rawImageCount) : undefined
    const ms = q.ts ? Date.parse(q.ts) : NaN
    if (!isNaN(ms)) {
      const n = seen.get(ms) ?? 0
      seen.set(ms, n + 1)
      return [{ key: -(ms * 100 + n), ts: q.ts, text: q.text, ...(imageCount ? { imageCount } : {}) }]
    }
    const norm = squeezed(q.text)
    if (!norm) return []
    const keySeed = imageCount ? `${norm}\0img:${imageCount}` : norm
    const occ = untimedSeen.get(keySeed) ?? 0
    untimedSeen.set(keySeed, occ + 1)
    return [{ key: untimedQueueKey(keySeed, occ), text: q.text, ...(imageCount ? { imageCount } : {}) }]
  })
}

export function matchesUntimedQueueText(
  queuedText: string,
  sentText: string,
  queuedImageCount?: number,
): boolean {
  if (isCommand(sentText)) return false
  const sentPics = picturesIn(sentText)
  const imgCount = queuedImageCount && queuedImageCount > 0 ? Math.floor(queuedImageCount) : 0
  if (sameMessage(queuedText, sentText)) {
    if (imgCount > 0 && imgCount !== sentPics.length) return false
    return true
  }

  // Every concrete picture path present in the queue row must belong to sentPics.
  const queuedPics = picturesIn(queuedText)
  if (queuedPics.length > 0) {
    const remaining = [...sentPics]
    for (const qp of queuedPics) {
      const idx = remaining.indexOf(qp)
      if (idx < 0) return false
      remaining.splice(idx, 1)
    }
  }

  const w = wordsOf(sentText)
  if (!w) {
    // Pure image message with no text: NEVER match by attachment count alone.
    // Require explicit filenames in queuedText (and matching count if provided).
    if (!sentPics.length) return false
    if (imgCount > 0 && imgCount !== sentPics.length) return false
    return hasExplicitFilenames(queuedText, sentPics)
  }

  if (sentPics.length > 0) {
    const countMatches = imgCount === sentPics.length
    const namesMatch = hasExplicitFilenames(queuedText, sentPics)
    if (!countMatches && !namesMatch) return false
  } else if (imgCount > 0) {
    // Queue row explicitly carries images, but sent message has none.
    return false
  }

  const qNorm = pairWords(queuedText)
  const sNorm = pairWords(sentText)
  if (qNorm && qNorm === sNorm) return true

  let qTextForWords = queuedText
  if (sentPics.length > 0 && hasExplicitFilenames(queuedText, sentPics)) {
    for (const pic of sentPics) {
      const base = basenameOf(pic)
      if (base) qTextForWords = qTextForWords.replace(base, ' ')
    }
  }
  const qWords = wordsOf(qTextForWords)
  if (qWords && qWords === w) return true

  const qNormForPrefix = pairWords(qTextForWords)
  if (/(\.\.\.|…)$/.test(qNormForPrefix)) {
    const prefix = qNormForPrefix.replace(/\s*(?:\.\.\.|…)$/, '')
    const pWords = wordsOf(prefix)
    const pCmp = pWords || prefix.replace(/\s+/g, '')
    const sCmp = pWords ? w : sNorm.replace(/\s+/g, '')
    return pCmp.length >= 6 && sCmp.startsWith(pCmp)
  }
  return false
}

function matchesLoggedMergedGroup<P extends Waiting>(waiting: P[], idx: number, p: P, x: Submission): boolean {
  // Consecutive merged user turn (`A\nB`) starting at `p`.
  const group: P[] = [p]
  const limit = Math.min(waiting.length, idx + 17)
  for (let j = idx + 1; j < limit; j++) {
    const q = waiting[j]
    if (isCommand(q.text) || !camesAfter(x, q)) break
    group.push(q)
    if (sameOrTruncatedMessage(x.text, group.map((m) => m.text).join('\n'), x.imagePaths, x.truncated)) {
      return true
    }
  }
  // Codex unqueued batch submitted together by one Enter (even if a non-unqueued
  // item sits in between in `waiting`).
  if (p.unqueued) {
    const uGroup: P[] = [p]
    for (let j = idx + 1; j < waiting.length && uGroup.length < 17; j++) {
      const q = waiting[j]
      if (!q.unqueued) continue
      if (isCommand(q.text) || !camesAfter(x, q)) break
      uGroup.push(q)
      if (sameOrTruncatedMessage(x.text, uGroup.map((m) => m.text).join('\n'), x.imagePaths, x.truncated)) {
        return true
      }
    }
  }
  return false
}

// Oldest message first, each paired with the first compatible submission since
// it went that no other has:
// - Strong match (`strength: 'strong'`): logged user turn (`x.seq !== undefined`)
//   passing content/command/image or merged-turn verification, or a timestamped
//   structured queue row (`x.ts` present) matching text + images.
// - Weak match (`strength: 'weak'`): untimed terminal-scraped queue row
//   (`x.seq === undefined && !x.ts`), strictly forbidden for `unknownResult`
//   and for ambiguous image-bearing sends without explicit filenames. Weak
//   matches are for render-time duplicate suppression only and must NEVER
//   permanently delete `Sent`, write `arrived`, or clear a `was` draft.
export function pairSent<P extends Waiting>(
  waiting: P[],
  subs: Submission[],
  used: Set<number>,
): { p: P; s: Submission; strength: MatchStrength }[] {
  const out: { p: P; s: Submission; strength: MatchStrength }[] = []
  const taken = new Set<number>()
  for (let idx = 0; idx < waiting.length; idx++) {
    const p = waiting[idx]
    const command = isCommand(p.text) ? p.text.trimStart().split(/\s/, 1)[0] : ''
    const sentPics = picturesIn(p.text)
    const s = subs.find((x) => {
      if (used.has(x.key) || taken.has(x.key) || !camesAfter(x, p)) return false

      // 1. Weak untimed terminal-scraped queue row (`x.seq === undefined && !x.ts`).
      if (isUntimedQueueSub(x)) {
        if (p.unknownResult || command) return false
        if (!matchesUntimedQueueText(x.text, p.text, x.imageCount)) return false
        // If `p` carries images and the untimed queue row has no explicit filename
        // or path (matched by count alone), refuse to steal the row when another
        // pending message with different images also matches the same row.
        if (sentPics.length > 0 && !sameMessage(x.text, p.text) && !hasExplicitFilenames(x.text, sentPics)) {
          const ambiguous = waiting.some(
            (q, qIdx) =>
              qIdx !== idx &&
              !q.unknownResult &&
              !isCommand(q.text) &&
              camesAfter(x, q) &&
              !samePictureList(picturesIn(q.text), sentPics) &&
              matchesUntimedQueueText(x.text, q.text, x.imageCount),
          )
          if (ambiguous) return false
        }
        return true
      }

      // 2. Strong timestamped structured queue row (`x.seq === undefined && !!x.ts`).
      if (x.seq === undefined) {
        if (command) {
          return x.text.trimStart().split(/\s/, 1)[0] === command
        }
        return sameOrTruncatedMessage(x.text, p.text, x.imagePaths, x.truncated)
      }

      // 3. Strong logged user turn (`x.seq !== undefined`): always require
      //    content/command/image compatibility (never blind order-only pairing).
      if (command) {
        return x.text.trimStart().split(/\s/, 1)[0] === command
      }
      if (sameOrTruncatedMessage(x.text, p.text, x.imagePaths, x.truncated)) {
        return true
      }
      return matchesLoggedMergedGroup(waiting, idx, p, x)
    })
    if (!s) continue
    taken.add(s.key)
    out.push({ p, s, strength: isUntimedQueueSub(s) ? 'weak' : 'strong' })
  }
  return out
}

// Reconcile logged turns that merged multiple queued pending messages into one
// TranscriptTurn. A logged turn already accounted for 1-to-1 by its paired
// pending message (`sameMessage(s, p)`) is NEVER reused to consume another
// pending message (e.g. two identical image sends when the log recorded only
// one). Only when a logged turn holds multiple messages in exact order and
// multiplicity (`sameMessage(s, group.join('\n'))`) are those additional
// pending messages consumed together.
export function matchMergedSent<P extends Waiting>(
  waiting: P[],
  paired: { p: P; s: Submission }[],
  alreadyGone: Set<number>,
): { p: P; s: Submission }[] {
  const extra: { p: P; s: Submission }[] = []
  const consumed = new Set<number>(alreadyGone)
  for (const { p, s } of paired) {
    if (s.seq === undefined || isCommand(p.text)) continue
    // Exact 1-to-1 match (including 64 KiB truncated turns): this turn is completely accounted for by p alone.
    if (sameOrTruncatedMessage(s.text, p.text, s.imagePaths, s.truncated)) continue
    const pIdx = waiting.findIndex((w) => w.id === p.id)
    if (pIdx < 0) continue
    const group: P[] = [p]
    let matchedGroup: P[] | null = null
    const limit = Math.min(waiting.length, pIdx + 17)
    for (let i = pIdx + 1; i < limit; i++) {
      const q = waiting[i]
      if (consumed.has(q.id) || isCommand(q.text) || !camesAfter(s, q)) break
      group.push(q)
      if (sameOrTruncatedMessage(s.text, group.map((x) => x.text).join('\n'), s.imagePaths, s.truncated)) {
        matchedGroup = [...group]
        break
      }
    }
    if (!matchedGroup) continue
    for (const q of matchedGroup) {
      consumed.add(q.id)
      extra.push({ p: q, s })
    }
  }
  return extra
}
