// What became of a message sent from the conversation, as far as its log
// says. Claude Code writes a row the moment it takes Enter (a user row at
// rest, a queue row while it works), but not the words as they went: a path
// to a picture alone on its line becomes "[Image #N]" at the front, blank
// lines go, a path among words stays (plans/chat-parity.md). So a row is
// never told by its words: the next submission in the log after a message
// went is taken to be it, for what the page shows only. The words count where
// a mistake would cost something: letting go of a draft (sameMessage).

// (A path to a picture, as the composer or a person writes one.)
// Strictly O(L) linear scanner (zero regex backtracking on long runs of '/' or quotes).
const HAS_PIC_EXT = /\.(?:png|jpe?g|gif|webp)/i
const PIC_EXT_END = /\.(?:png|jpe?g|gif|webp)$/i
const IMAGE_TOKEN = /\[Image #\d+\]/g
const AGY_USER_UPLOADED_MEDIA_RE = /(?:^|\/)\.user_uploaded\/uploaded_media_\d+_[^/]+$/
const BACKEND_TRUNCATE_MIN_BYTES = 65532 // internal/convo maxText (64 KiB) minus max 4-byte UTF-8 rune boundary
const utf8Encoder = typeof TextEncoder !== 'undefined' ? new TextEncoder() : null

function isAsciiWs(c: number): boolean {
  return c === 32 || c === 9 || c === 10 || c === 13 || c === 11 || c === 12
}

function isWsAt(s: string, idx: number): boolean {
  const c = s.charCodeAt(idx)
  if (c <= 32) return isAsciiWs(c)
  if (c < 0x80) return false
  return /\s/.test(s[idx])
}

function isWordCharCode(c: number): boolean {
  return (c >= 48 && c <= 57) || (c >= 65 && c <= 90) || (c >= 97 && c <= 122) || c === 95
}

// Match ".png", ".jpg", ".gif", ".jpeg", ".webp" (case-insensitive) at `dot`
// inside `[start, tokEnd)` followed by a regex word boundary (`\b`).
function matchPicExtEndAt(s: string, dot: number, tokEnd: number): number {
  if (dot + 4 > tokEnd) return -1
  const c1 = s.charCodeAt(dot + 1) | 32
  const c2 = s.charCodeAt(dot + 2) | 32
  const c3 = s.charCodeAt(dot + 3) | 32
  // 3-char extensions: png, jpg, gif
  if (
    (c1 === 112 && c2 === 110 && c3 === 103) || // png
    (c1 === 106 && c2 === 112 && c3 === 103) || // jpg
    (c1 === 103 && c2 === 105 && c3 === 102) // gif
  ) {
    const end = dot + 4
    if (end === tokEnd || !isWordCharCode(s.charCodeAt(end))) return end
  }
  // 4-char extensions: jpeg, webp
  if (dot + 5 <= tokEnd) {
    const c4 = s.charCodeAt(dot + 4) | 32
    if (
      (c1 === 106 && c2 === 112 && c3 === 101 && c4 === 103) || // jpeg
      (c1 === 119 && c2 === 101 && c3 === 98 && c4 === 112) // webp
    ) {
      const end = dot + 5
      if (end === tokEnd || !isWordCharCode(s.charCodeAt(end))) return end
    }
  }
  return -1
}

// Returns matched picture spans `[start, end, innerStart, innerEnd]` in strictly O(L) time.
function scanPictureSpans(s: string): number[] {
  if (!s || !HAS_PIC_EXT.test(s)) return []
  const n = s.length
  const out: number[] = []
  let noMoreSingle = false
  let noMoreDouble = false
  let i = 0
  while (i < n) {
    const ch = s.charCodeAt(i)
    if (isWsAt(s, i)) {
      i++
      continue
    }
    if (ch === 39 || ch === 34) {
      const isSingle = ch === 39
      if ((isSingle && !noMoreSingle) || (!isSingle && !noMoreDouble)) {
        const close = s.indexOf(isSingle ? "'" : '"', i + 1)
        if (close < 0) {
          if (isSingle) noMoreSingle = true
          else noMoreDouble = true
        } else if (close > i + 4 && PIC_EXT_END.test(s.slice(i + 1, close))) {
          out.push(i, close + 1, i + 1, close)
          i = close + 1
          continue
        }
      }
      i++
      continue
    }
    let tokEnd = i + 1
    let firstPrefix = ch === 47 || ch === 126 ? i : -1
    while (tokEnd < n) {
      const c = s.charCodeAt(tokEnd)
      if (c === 39 || c === 34 || isWsAt(s, tokEnd)) break
      if (firstPrefix < 0 && (c === 47 || c === 126)) firstPrefix = tokEnd
      tokEnd++
    }
    if (firstPrefix >= 0 && tokEnd - firstPrefix >= 5) {
      for (let dot = tokEnd - 4; dot >= firstPrefix; dot--) {
        if (s.charCodeAt(dot) !== 46) continue
        const end = matchPicExtEndAt(s, dot, tokEnd)
        if (end > 0) {
          out.push(firstPrefix, end, firstPrefix, end)
          break
        }
      }
    }
    i = tokEnd
  }
  return out
}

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

export const picturesIn = (s: string): string[] => {
  const spans = scanPictureSpans(s)
  if (spans.length === 0) return []
  const out: string[] = []
  for (let i = 0; i < spans.length; i += 4) {
    out.push(s.slice(spans[i + 2], spans[i + 3]))
  }
  return out
}

const wordsOf = (s: string): string => {
  const noTok = s.replace(IMAGE_TOKEN, ' ')
  if (!HAS_PIC_EXT.test(noTok)) return noTok.replace(/\s+/g, '')
  const spans = scanPictureSpans(noTok)
  if (spans.length === 0) return noTok.replace(/\s+/g, '')
  let stripped = ''
  let last = 0
  for (let i = 0; i < spans.length; i += 4) {
    if (spans[i] > last) stripped += noTok.slice(last, spans[i])
    stripped += ' '
    last = spans[i + 1]
  }
  if (last < noTok.length) stripped += noTok.slice(last)
  return stripped.replace(/\s+/g, '')
}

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
  // Preserve the exact appearance order in `logged` text first, and append
  // only additional structured `loggedImagePaths` not already represented
  // (respecting multiplicity) in their original order.
  const out = [...fromText]
  const remainingText = [...fromText]
  for (const p of loggedImagePaths) {
    const idx = remainingText.indexOf(p)
    if (idx >= 0) {
      remainingText.splice(idx, 1)
    } else {
      out.push(p)
    }
  }
  return out
}

export function hasAgyTrayStructuredPics(sub: Pick<Submission, 'structuredImagePaths'>): boolean {
  return (sub.structuredImagePaths ?? []).some((p) => AGY_USER_UPLOADED_MEDIA_RE.test(p))
}

function splitAgyTrayPics(pics: readonly string[]): { agyTrayPics: string[]; normalPics: string[] } {
  const agyTrayPics: string[] = []
  const normalPics: string[] = []
  for (const p of pics) {
    if (AGY_USER_UPLOADED_MEDIA_RE.test(p)) agyTrayPics.push(p)
    else normalPics.push(p)
  }
  return { agyTrayPics, normalPics }
}

function mergeConcreteAgyPics(inlinePics: readonly string[], normalStructured: readonly string[]): string[] {
  const out = [...inlinePics]
  const pool = [...inlinePics]
  for (const p of normalStructured) {
    const idx = pool.indexOf(p)
    if (idx >= 0) pool.splice(idx, 1)
    else out.push(p)
  }
  return out
}

function effectiveInlinePics(
  sub: Pick<Submission, 'text' | 'inlineImagePaths' | 'structuredImagePaths'>,
): readonly string[] {
  if (sub.inlineImagePaths !== undefined) return sub.inlineImagePaths
  const textPics = picturesIn(sub.text)
  for (const p of sub.structuredImagePaths ?? []) {
    const idx = textPics.lastIndexOf(p)
    if (idx >= 0) textPics.splice(idx, 1)
  }
  return textPics
}

// The same message, however it was written down: the same words, and each
// path it was sent with still there as a path (in the same relative order) or
// gone for a placeholder. (A path the log has that was not sent is another
// message's: "delete a.png" is not "delete b.png"; "[a.png, b.png]" is not
// "[b.png, a.png]". Image-only turns match ONLY when concrete imagePaths match
// count and order verbatim — NEVER on bare "[Image #0]" placeholders.)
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
  let cursor = 0
  let matched = 0
  for (const k of mergedLoggedPictures(logged, loggedImagePaths)) {
    const at = sentPics.indexOf(k, cursor)
    if (at < 0) return false
    cursor = at + 1
    matched++
  }
  return sentPics.length - matched === loggedTokens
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
  const sentPics = picturesIn(sent)
  let cursor = 0
  for (const k of mergedLoggedPictures(logged, loggedImagePaths)) {
    const at = sentPics.indexOf(k, cursor)
    if (at < 0) return false
    cursor = at + 1
  }
  return true
}

function contentLineWords(s: string): string[] {
  const lines = s.replace(/\r\n?/g, '\n').split('\n')
  const out: string[] = []
  for (const line of lines) {
    const w = wordsOf(line)
    if (w) out.push(w)
  }
  return out
}

function isOrderedSubsequence(needle: readonly string[], haystack: readonly string[]): boolean {
  let cursor = 0
  for (let i = 0; i < needle.length; i++) {
    const at = haystack.indexOf(needle[i], cursor)
    if (at < 0) return false
    cursor = at + 1
  }
  return true
}

function matchesMixedImageSources(
  sub: Pick<Submission, 'text' | 'imagePaths' | 'inlineImagePaths' | 'structuredImagePaths' | 'hasMixedImageSources' | 'truncated'>,
  sentPics: readonly string[],
  loggedTokens: number,
  allowTruncated: boolean,
): boolean {
  const inlinePics = sub.inlineImagePaths ?? []
  const structuredPics = sub.structuredImagePaths ?? []
  if (!isOrderedSubsequence(inlinePics, sentPics)) return false
  if (!isOrderedSubsequence(structuredPics, sentPics)) return false
  const merged = mergedLoggedPictures(sub.text, sub.imagePaths)
  const remaining = [...sentPics]
  for (const p of merged) {
    const idx = remaining.indexOf(p)
    if (idx < 0) return false
    remaining.splice(idx, 1)
  }
  if (allowTruncated) return true
  return remaining.length === loggedTokens
}

function matchesUnprotectedAgyTraySubmission(
  sub: Pick<Submission, 'text' | 'imagePaths' | 'inlineImagePaths' | 'structuredImagePaths' | 'truncated'>,
  sent: string,
  requireLineMatch: boolean,
): boolean {
  const structuredPics = sub.structuredImagePaths
  if (!structuredPics || structuredPics.length === 0) return false
  const { agyTrayPics, normalPics: normalStructured } = splitAgyTrayPics(structuredPics)
  if (agyTrayPics.length === 0) return false
  const w = wordsOf(sent)
  const loggedWords = wordsOf(sub.text)
  const sentPics = picturesIn(sent)
  const loggedTokens = sub.text.match(IMAGE_TOKEN)?.length ?? 0
  const inlinePics = effectiveInlinePics(sub)
  let allowTruncated = false
  if (!w) {
    if (sentPics.length === 0 || loggedWords !== '') return false
    if (sub.truncated === true || utf8ByteLength(sub.text) >= BACKEND_TRUNCATE_MIN_BYTES) return false
  } else {
    if (loggedWords !== w) {
      const isTruncated = sub.truncated === true || utf8ByteLength(sub.text) >= BACKEND_TRUNCATE_MIN_BYTES
      if (!isTruncated || !loggedWords || !w.startsWith(loggedWords)) return false
      allowTruncated = true
    }
    if (requireLineMatch && !lineWordsMatch(sub.text, sent, sub.truncated)) return false
  }
  if (!isOrderedSubsequence(inlinePics, sentPics)) return false
  if (!isOrderedSubsequence(normalStructured, sentPics)) return false
  const concreteLogged = mergeConcreteAgyPics(inlinePics, normalStructured)
  const remaining = [...sentPics]
  for (const p of concreteLogged) {
    const idx = remaining.indexOf(p)
    if (idx < 0) return false
    remaining.splice(idx, 1)
  }
  if (!w) return remaining.length > 0 && remaining.length === loggedTokens + agyTrayPics.length
  if (allowTruncated) return true
  return remaining.length <= loggedTokens + agyTrayPics.length
}

export function sameSubmissionMessage(
  sub: Pick<Submission, 'text' | 'imagePaths' | 'inlineImagePaths' | 'structuredImagePaths' | 'hasMixedImageSources' | 'truncated'>,
  sent: string,
): boolean {
  if (!sub.hasMixedImageSources) {
    return sameOrTruncatedMessage(sub.text, sent, sub.imagePaths, sub.truncated)
  }
  const w = wordsOf(sent)
  const sentPics = picturesIn(sent)
  const loggedWords = wordsOf(sub.text)
  const loggedTokens = sub.text.match(IMAGE_TOKEN)?.length ?? 0
  if (!w) {
    if (!sentPics.length || loggedWords || loggedTokens > 0) return false
    return matchesMixedImageSources(sub, sentPics, loggedTokens, false)
  }
  if (loggedWords === w) {
    return matchesMixedImageSources(sub, sentPics, loggedTokens, false)
  }
  const isTruncated = sub.truncated === true || utf8ByteLength(sub.text) >= BACKEND_TRUNCATE_MIN_BYTES
  if (!isTruncated || !loggedWords || !w.startsWith(loggedWords)) return false
  return matchesMixedImageSources(sub, sentPics, loggedTokens, true)
}

function lineWordsMatch(logged: string, sent: string, loggedTruncated?: boolean): boolean {
  const sLines = contentLineWords(logged)
  const pLines = contentLineWords(sent)
  if (sLines.length === 0 && pLines.length === 0) return true
  if (sLines.length === pLines.length) {
    let exact = true
    for (let i = 0; i < sLines.length; i++) {
      if (sLines[i] !== pLines[i]) {
        exact = false
        break
      }
    }
    if (exact) return true
  }
  const isTruncated = loggedTruncated === true || utf8ByteLength(logged) >= BACKEND_TRUNCATE_MIN_BYTES
  if (!isTruncated || sLines.length === 0 || sLines.length > pLines.length) return false
  for (let i = 0; i < sLines.length - 1; i++) {
    if (sLines[i] !== pLines[i]) return false
  }
  return pLines[sLines.length - 1].startsWith(sLines[sLines.length - 1])
}

// Line-structure-preserving 1-to-1 match: after ignoring blank lines and
// standalone image-path / `[Image #N]` placeholder lines, non-empty word lines
// must match 1-to-1 in line count and per-line normalized words (with 64 KiB
// truncation prefix tolerance on the final line), AND images must satisfy
// `sameOrTruncatedMessage` in relative order. This prevents single-line
// `"继续检查"` from falsely matching a two-line merged turn `"继续\n检查"`.
export function sameLineStructureMessage(
  logged: string,
  sent: string,
  loggedImagePaths?: string[],
  loggedTruncated?: boolean,
): boolean {
  if (!sameOrTruncatedMessage(logged, sent, loggedImagePaths, loggedTruncated)) return false
  return lineWordsMatch(logged, sent, loggedTruncated)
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
  inlineImagePaths?: string[]
  structuredImagePaths?: string[]
  hasMixedImageSources?: boolean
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
  state?: string // ('sending' | 'waiting' | 'stuck', optional for full-arg slash command protection)
  fromSending?: boolean // (restored from in-flight 'sending' after page reload; delivery uncertain)
  was?: string // (preserved draft snapshot when delivery is uncertain)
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

function unresolvedImageTokenCount(
  logged: Pick<Submission, 'text' | 'imagePaths'>,
  sentText: string,
): number {
  const loggedTokens = logged.text.match(IMAGE_TOKEN)?.length ?? 0
  if (loggedTokens === 0) return 0
  const sentPics = picturesIn(sentText)
  if (sentPics.length === 0) return 0
  const loggedPics = mergedLoggedPictures(logged.text, logged.imagePaths)
  let cursor = 0
  let matched = 0
  for (const k of sentPics) {
    const at = loggedPics.indexOf(k, cursor)
    if (at >= 0) {
      cursor = at + 1
      matched++
    }
  }
  return Math.min(loggedTokens, sentPics.length - matched)
}

export interface PairSentOptions {
  // Sticky latch: submission key -> `imagePaths.length` recorded when an
  // unresolved `[Image #N]` placeholder conflict was detected among competing
  // unprotected candidates. While the submission has no new concrete
  // `imagePaths` (`curLen <= recordedLen`), unresolved placeholder matching
  // remains blocked even if a competing carry later expires.
  ambiguousImageSubs?: ReadonlyMap<number, number>
  // Optional callback invoked whenever a submission triggers an unresolved
  // `[Image #N]` placeholder conflict so callers can persist the sticky latch.
  onAmbiguousImageSub?: (subKey: number, imagePathCount: number) => void
}

interface PrecomputedSubLines {
  rawLineCount: number
  contentWords: string[]
  contentPics: string[][]
  contentTokens: number[]
  totalWords: string
  mergedPics: string[]
  totalTokens: number
  isTruncated: boolean
  imagePaths: readonly string[]
  textHasAllStructured: boolean
}

const subLinesCache = new WeakMap<object, PrecomputedSubLines>()

function getPrecomputedSubLines(
  s: Pick<Submission, 'text' | 'imagePaths' | 'truncated'>,
): PrecomputedSubLines {
  const cached = subLinesCache.get(s as object)
  if (cached) return cached
  const rawLines = s.text.replace(/\r\n?/g, '\n').split('\n')
  const contentWords: string[] = []
  const contentPics: string[][] = []
  const contentTokens: number[] = []
  let totalTokens = 0
  for (let i = 0; i < rawLines.length; i++) {
    const line = rawLines[i]
    const lw = wordsOf(line)
    const lp = picturesIn(line)
    const lt = line.match(IMAGE_TOKEN)?.length ?? 0
    if (lw.length === 0 && lp.length === 0 && lt === 0) continue
    contentWords.push(lw)
    contentPics.push(lp)
    contentTokens.push(lt)
    totalTokens += lt
  }
  const imagePaths = s.imagePaths ?? []
  const mergedPics = mergedLoggedPictures(s.text, s.imagePaths)
  const textHasAllStructured = imagePaths.length === 0 || imagePaths.every((p) => s.text.includes(p))
  const res: PrecomputedSubLines = {
    rawLineCount: rawLines.length,
    contentWords,
    contentPics,
    contentTokens,
    totalWords: contentWords.join(''),
    mergedPics,
    totalTokens,
    isTruncated: s.truncated === true || utf8ByteLength(s.text) >= BACKEND_TRUNCATE_MIN_BYTES,
    imagePaths,
    textHasAllStructured,
  }
  subLinesCache.set(s as object, res)
  return res
}

function matchesCombinedSummary(
  pre: PrecomputedSubLines,
  groupWords: readonly string[],
  groupPics: readonly (readonly string[])[],
): boolean {
  const totalLoggedWords = pre.totalWords
  let sentWordsLen = 0
  let sentPicsLen = 0
  for (let i = 0; i < groupWords.length; i++) {
    sentWordsLen += groupWords[i].length
    sentPicsLen += groupPics[i].length
  }

  if (sentWordsLen === 0) {
    if (sentPicsLen === 0 || totalLoggedWords.length > 0 || pre.totalTokens > 0) return false
    if (pre.mergedPics.length !== sentPicsLen) return false
    let pIdx = 0
    for (let i = 0; i < groupPics.length; i++) {
      const gp = groupPics[i]
      for (let j = 0; j < gp.length; j++) {
        if (pre.mergedPics[pIdx++] !== gp[j]) return false
      }
    }
    return true
  }

  // Verify overall words match (exact, or prefix when backend truncated at 64 KiB).
  if (totalLoggedWords.length === sentWordsLen) {
    let off = 0
    for (let i = 0; i < groupWords.length; i++) {
      const gw = groupWords[i]
      if (gw.length > 0) {
        if (!totalLoggedWords.startsWith(gw, off)) return false
        off += gw.length
      }
    }
    // Verify mergedPics appear as an ordered subsequence of combined groupPics
    // with remaining images accounted for by `[Image #N]` tokens.
    let gIdx = 0
    let inIdx = 0
    let matched = 0
    for (let li = 0; li < pre.mergedPics.length; li++) {
      const want = pre.mergedPics[li]
      let found = false
      while (gIdx < groupPics.length) {
        const gp = groupPics[gIdx]
        if (inIdx < gp.length) {
          const cur = gp[inIdx++]
          if (cur === want) {
            matched++
            found = true
            break
          }
        } else {
          gIdx++
          inIdx = 0
        }
      }
      if (!found) return false
    }
    return sentPicsLen - matched === pre.totalTokens
  }

  if (!pre.isTruncated || totalLoggedWords.length === 0 || totalLoggedWords.length > sentWordsLen) {
    return false
  }
  let off = 0
  for (let i = 0; i < groupWords.length && off < totalLoggedWords.length; i++) {
    const gw = groupWords[i]
    if (gw.length === 0) continue
    const rem = totalLoggedWords.length - off
    if (gw.length <= rem) {
      if (!totalLoggedWords.startsWith(gw, off)) return false
      off += gw.length
    } else {
      if (!gw.startsWith(totalLoggedWords.slice(off))) return false
      off = totalLoggedWords.length
    }
  }
  if (off !== totalLoggedWords.length) return false
  // Ordered subsequence check on logged pictures for truncated turn.
  let gIdx = 0
  let inIdx = 0
  for (let li = 0; li < pre.mergedPics.length; li++) {
    const want = pre.mergedPics[li]
    let found = false
    while (gIdx < groupPics.length) {
      const gp = groupPics[gIdx]
      if (inIdx < gp.length) {
        const cur = gp[inIdx++]
        if (cur === want) {
          found = true
          break
        }
      } else {
        gIdx++
        inIdx = 0
      }
    }
    if (!found) return false
  }
  return true
}

function matchesLineSeparatedMergedGroupPre(
  pre: PrecomputedSubLines,
  groupWords: readonly string[],
  groupPics: readonly (readonly string[])[],
  groupProtected?: readonly boolean[],
): number[] | null {
  const k = groupWords.length
  if (k < 2) return null
  const nLines = pre.contentWords.length
  if (pre.rawLineCount < k || nLines < k) return null

  for (let i = 0; i < k; i++) {
    if (groupWords[i].length === 0 && groupPics[i].length === 0) return null
  }

  if (!matchesCombinedSummary(pre, groupWords, groupPics)) {
    return null
  }

  const failed = new Set<number>()
  const segUnresolved = new Array<number>(k).fill(0)

  function matchFrom(msgIdx: number, lineIdx: number): boolean {
    if (msgIdx === k) {
      return lineIdx === nLines
    }
    const remainingMsgs = k - msgIdx
    if (nLines - lineIdx < remainingMsgs) return false
    const memoKey = msgIdx * (nLines + 1) + lineIdx
    if (failed.has(memoKey)) return false

    const target = groupWords[msgIdx]
    const pics = groupPics[msgIdx]
    const isProt = Boolean(groupProtected?.[msgIdx])
    const isLast = msgIdx === k - 1
    const maxEnd = nLines - remainingMsgs

    let offset = 0
    let picCursor = 0
    let matchedPics = 0
    let tokenCount = 0

    for (let j = lineIdx; j <= maxEnd; j++) {
      const lw = pre.contentWords[j]
      const lp = pre.contentPics[j]
      const lt = pre.contentTokens[j]

      if (target.length > 0) {
        if (lw.length > 0) {
          if (offset + lw.length > target.length) break
          if (!target.startsWith(lw, offset)) break
          offset += lw.length
        }
      } else {
        if (lw.length > 0 || lt > 0) break
      }

      let picOk = true
      for (let pi = 0; pi < lp.length; pi++) {
        const idx = pics.indexOf(lp[pi], picCursor)
        if (idx < 0) {
          picOk = false
          break
        }
        picCursor = idx + 1
        matchedPics++
      }
      if (!picOk) break
      tokenCount += lt
      if (tokenCount > pics.length) break

      let segComplete = false
      if (target.length > 0) {
        const wordsDone =
          offset === target.length ||
          (isLast && pre.isTruncated && j === nLines - 1 && offset > 0)
        if (wordsDone) {
          if (isProt && pics.length > 0) {
            // Protected image-bearing members must match concrete image paths
            // within their own segment (never via `[Image #N]` placeholders or
            // borrowing another merged member's picture path).
            segComplete = matchedPics === pics.length && tokenCount === 0
          } else if (isLast && pre.isTruncated && j === nLines - 1) {
            segComplete = true
          } else if (pre.textHasAllStructured) {
            segComplete = pics.length - matchedPics === tokenCount
          } else {
            segComplete = true
          }
        }
      } else {
        segComplete = pre.textHasAllStructured
          ? matchedPics === pics.length && pics.length > 0 && tokenCount === 0
          : pics.length > 0 && tokenCount === 0
      }

      if (segComplete) {
        segUnresolved[msgIdx] = Math.min(tokenCount, Math.max(0, pics.length - matchedPics))
        if (matchFrom(msgIdx + 1, j + 1)) {
          return true
        }
      }
    }

    failed.add(memoKey)
    return false
  }

  return matchFrom(0, 0) ? segUnresolved : null
}

/**
 * Verifies in O(L) linear time (compact non-empty content lines, zero
 * empty-line backtracking) that a logged user turn `s` is an exact
 * newline-separated merge of `group` (`group.length >= 2`). Coding agents
 * (`agy`, `codex`) always join merged queued messages with `\n`, never
 * concatenating two separate messages on the same line without a newline.
 */
export function matchesLineSeparatedMergedGroup(
  s: Pick<Submission, 'text' | 'imagePaths' | 'truncated'>,
  group: readonly Pick<Waiting, 'text'>[],
): boolean {
  const k = group.length
  if (k < 2) return false
  const pre = getPrecomputedSubLines(s)
  if (pre.rawLineCount < k || pre.contentWords.length < k) return false
  const groupWords = new Array<string>(k)
  const groupPics = new Array<string[]>(k)
  for (let i = 0; i < k; i++) {
    groupWords[i] = wordsOf(group[i].text)
    groupPics[i] = picturesIn(group[i].text)
  }
  return matchesLineSeparatedMergedGroupPre(pre, groupWords, groupPics) !== null
}

const MERGED_GROUP_MAX = 64

function isUncertainOrFailedWaiting(p: Waiting): boolean {
  return Boolean(p.unknownResult || p.was !== undefined)
}

function isProtectedWaiting(p: Waiting): boolean {
  return Boolean(p.unknownResult || p.was !== undefined || p.state === 'sending')
}

function hasUnresolvedPlaceholderConflict<P extends Waiting>(
  x: Submission,
  p: P,
  pIdx: number,
  waiting: readonly P[],
  wWords: readonly string[],
  wPics: readonly (readonly string[])[],
  claimedWaitingIdx: ReadonlySet<number>,
  opts?: PairSentOptions,
  ignoreIdxs?: ReadonlySet<number>,
  overrideUnresolvedCount?: number,
): boolean {
  const unresolved = overrideUnresolvedCount ?? unresolvedImageTokenCount(x, p.text)
  if (unresolved === 0) return false
  // Core invariant: protected items (`unknownResult`, preserved `was` draft, or
  // in-flight `sending`) with images NEVER settle on unresolved `[Image #N]`
  // placeholders — regardless of page refresh, `convo.gen` reset, or carry TTL.
  if (isProtectedWaiting(p)) {
    return true
  }
  const curPathCount = x.imagePaths?.length ?? 0
  const latchedCount = opts?.ambiguousImageSubs?.get(x.key)
  if (latchedCount !== undefined && curPathCount <= latchedCount) {
    return true
  }
  const pWords = wWords[pIdx]
  const pPics = wPics[pIdx]
  for (let i = 0; i < waiting.length; i++) {
    if (i === pIdx || claimedWaitingIdx.has(i) || ignoreIdxs?.has(i)) continue
    const q = waiting[i]
    if (!camesAfter(x, q)) continue
    if (wWords[i] !== pWords) continue
    const qPics = wPics[i]
    if (qPics.length === pPics.length && !samePictureList(qPics, pPics)) {
      opts?.onAmbiguousImageSub?.(x.key, curPathCount)
      return true
    }
  }
  return false
}

function matchesCommandSubmission(x: Submission, p: Waiting, command: string): boolean {
  const sNorm = squeezed(p.text)
  const hasArgs = sNorm.length > command.length
  if (p.unknownResult || p.state === 'sending' || p.was !== undefined || hasArgs) {
    return squeezed(x.text) === sNorm
  }
  return x.text.trimStart().split(/\s/, 1)[0] === command
}

export interface PairMatch<P extends Waiting> {
  p: P
  s: Submission
  strength: MatchStrength
  mergedGroup?: P[]
}

// Symmetrical 3-phase submission-ordered matcher:
// - Phase 1A (per strong submission): line-structure-preserving 1-to-1 match
//   (`sameLineStructureMessage`) + full-arg command check + unresolved
//   `[Image #N]` placeholder conflict guard (including sticky latch and
//   expired image shadows). Unprotected 1:1 candidates win immediately; if
//   only protected 1:1 candidates (`unknownResult` or `was`) match, an
//   unprotected complete merged interpretation (e.g. queued `[carry:A, carry:B]`)
//   takes precedence so protected drafts/warnings are never falsely cleared.
// - Phase 1B (for logged turns with no 1A winner): atomic O(L) newline-separated
//   merged-group matching (`matchesLineSeparatedMergedGroupPre`) with O(1)
//   cumulative length pruning and instance-level ambiguity protection.
// - Phase 1C (after all 1A+1B passes): whitespace-collapsed 1-to-1 fallback
//   (`sameOrTruncatedMessage`) strictly for non-protected remaining items.
// - Phase 2: weak untimed terminal-scraped queue matching (`strength: 'weak'`).
export function pairSent<P extends Waiting>(
  waiting: P[],
  subs: Submission[],
  used: Set<number>,
  opts?: PairSentOptions,
): PairMatch<P>[] {
  const outWithIdx: { idx: number; match: PairMatch<P> }[] = []
  const takenSubs = new Set<number>()
  const claimedWaitingIdx = new Set<number>()

  const nWaiting = waiting.length
  const wWords = new Array<string>(nWaiting)
  const wPics = new Array<string[]>(nWaiting)
  const wIsCmd = new Array<boolean>(nWaiting)
  const wCmdHead = new Array<string>(nWaiting)
  for (let i = 0; i < nWaiting; i++) {
    const txt = waiting[i].text
    wWords[i] = wordsOf(txt)
    wPics[i] = picturesIn(txt)
    const cmd = isCommand(txt)
    wIsCmd[i] = cmd
    wCmdHead[i] = cmd ? txt.trimStart().split(/\s/, 1)[0] : ''
  }

  const isUncertainOrFailed = (p: P): boolean => isUncertainOrFailedWaiting(p)
  const isProtectedItem = (p: P): boolean => isProtectedWaiting(p)
  const isAgyTrayProtected = (p: P): boolean => isProtectedItem(p) || p.state === 'stuck' || Boolean(p.fromSending)

  const findPureImageAgyHeadIdx = (x: Submission, extraClaimed?: ReadonlySet<number>): number => {
    for (let i = 0; i < nWaiting; i++) {
      if (claimedWaitingIdx.has(i) || extraClaimed?.has(i)) continue
      if (waiting[i].state === 'stuck' || waiting[i].unqueued) continue
      if (!camesAfter(x, waiting[i])) return -1
      if (isAgyTrayProtected(waiting[i]) || wIsCmd[i] || wWords[i] !== '' || wPics[i].length === 0) return -1
      return i
    }
    return -1
  }

  const hasMixedOrderRisk = (x: Submission, p: P, pIdx: number): boolean => {
    if (!x.hasMixedImageSources || !isProtectedItem(p)) return false
    const pics = wPics[pIdx]
    return pics.length > 1 && new Set(pics).size > 1
  }

  // Memoize the static per-(sub.key, waitingIdx) line-exact predicate in an
  // Int8Array (`0 = uncached, 1 = false, 2 = true, 3 = pure-image AGY tray match`)
  // so repeated checks across `allMembersHaveDedicatedOneToOne` and Pass 1A stay
  // strictly linear while dynamic FIFO head validation runs live on code === 3.
  const staticExactCache = new Map<number, Int8Array>()
  const matchesOneToOneStaticCode = (x: Submission, p: P, pIdx: number): number => {
    let row = staticExactCache.get(x.key)
    if (!row) {
      row = new Int8Array(nWaiting)
      staticExactCache.set(x.key, row)
    }
    const cached = row[pIdx]
    if (cached !== 0) return cached

    let code = 1
    if (!isUntimedQueueSub(x) && camesAfter(x, p)) {
      if (wIsCmd[pIdx]) {
        if (matchesCommandSubmission(x, p, wCmdHead[pIdx])) code = 2
      } else if (!hasMixedOrderRisk(x, p, pIdx)) {
        // P0-C-1: Protected image-bearing items MUST have every image path
        // concretely present in the log (never settle on a 64 KiB truncated
        // log that dropped trailing image paths).
        const pre = getPrecomputedSubLines(x)
        const truncatedDroppedPics =
          isProtectedItem(p) && wPics[pIdx].length > 0 && pre.mergedPics.length < wPics[pIdx].length
        if (!truncatedDroppedPics) {
          const ok = x.hasMixedImageSources
            ? sameSubmissionMessage(x, p.text) && lineWordsMatch(x.text, p.text, x.truncated)
            : sameLineStructureMessage(x.text, p.text, x.imagePaths, x.truncated)
          if (ok) {
            code = 2
          } else if (!isAgyTrayProtected(p) && matchesUnprotectedAgyTraySubmission(x, p.text, true)) {
            code = wWords[pIdx] === '' ? 3 : 2
          }
        }
      }
    }
    row[pIdx] = code
    return code
  }

  const matchesOneToOneLineExact = (x: Submission, p: P, pIdx: number, extraClaimed?: ReadonlySet<number>): boolean => {
    if (used.has(x.key) || takenSubs.has(x.key)) return false
    const code = matchesOneToOneStaticCode(x, p, pIdx)
    if (code <= 1) return false
    if (code === 3 && pIdx !== findPureImageAgyHeadIdx(x, extraClaimed)) return false
    if (!wIsCmd[pIdx] && getPrecomputedSubLines(x).totalTokens > 0) {
      if (hasUnresolvedPlaceholderConflict(x, p, pIdx, waiting, wWords, wPics, claimedWaitingIdx, opts)) {
        return false
      }
    }
    return true
  }

  const matchesOneToOneFallback = (x: Submission, p: P, pIdx: number): boolean => {
    if (used.has(x.key) || takenSubs.has(x.key) || isUntimedQueueSub(x) || !camesAfter(x, p)) {
      return false
    }
    if (isProtectedItem(p)) return false
    if (wIsCmd[pIdx]) return false
    const matched = x.hasMixedImageSources
      ? sameSubmissionMessage(x, p.text)
      : sameOrTruncatedMessage(x.text, p.text, x.imagePaths, x.truncated)
    if (!matched) {
      if (isAgyTrayProtected(p) || !matchesUnprotectedAgyTraySubmission(x, p.text, false)) return false
      if (wWords[pIdx] === '' && pIdx !== findPureImageAgyHeadIdx(x)) return false
    }
    if (getPrecomputedSubLines(x).totalTokens > 0) {
      if (hasUnresolvedPlaceholderConflict(x, p, pIdx, waiting, wWords, wPics, claimedWaitingIdx, opts)) {
        return false
      }
    }
    return true
  }

  const allMembersHaveDedicatedOneToOne = (memberIdxs: readonly number[], excludeSubKey: number): boolean => {
    const usedOtherSubs = new Set<number>([excludeSubKey])
    const virtualClaimed = new Set<number>()
    for (const mIdx of memberIdxs) {
      const m = waiting[mIdx]
      // Collect all available future 1:1 submissions matching this member.
      const availSubs: Submission[] = []
      let distinctHit: Submission | undefined
      for (const other of subs) {
        if (other.key === excludeSubKey || used.has(other.key) || takenSubs.has(other.key) || isUntimedQueueSub(other)) {
          continue
        }
        if (!matchesOneToOneLineExact(other, m, mIdx, virtualClaimed)) continue
        availSubs.push(other)
        if (!distinctHit && !usedOtherSubs.has(other.key)) distinctHit = other
      }
      if (!distinctHit) return false
      // Ensure future 1:1 submissions are numerous enough to cover ALL
      // unclaimed non-protected waiting items competing for those same logs
      // (prevents duplicate merged groups `[A1, B1, A2, B2]` from both
      // deferring to the same single pair of future `["A", "B"]` logs).
      let needCount = 0
      for (let j = 0; j < nWaiting; j++) {
        if (claimedWaitingIdx.has(j) || virtualClaimed.has(j) || isProtectedItem(waiting[j])) continue
        for (let a = 0; a < availSubs.length; a++) {
          if (matchesOneToOneLineExact(availSubs[a], waiting[j], j, virtualClaimed)) {
            needCount++
            break
          }
        }
        if (needCount > availSubs.length) return false
      }
      if (availSubs.length < needCount) return false
      usedOtherSubs.add(distinctHit.key)
      virtualClaimed.add(mIdx)
    }
    return true
  }

  type MergedCand = {
    idxs: number[]
    group: P[]
    touchesProtected: boolean
    touchesUncertainOrFailed: boolean
  }
  type MergedInspection =
    | { status: 'none'; candidates: [] }
    | { status: 'ambiguous'; candidates: MergedCand[]; unprotected: MergedCand[]; nonFailed: MergedCand[] }
    | { status: 'unique'; cand: MergedCand; candidates: MergedCand[]; unprotected: MergedCand[]; nonFailed: MergedCand[] }

  const inspectAtomicMergedGroups = (x: Submission): MergedInspection => {
    if (x.seq === undefined) return { status: 'none', candidates: [] }
    const unmatchedIdxs: number[] = []
    for (let i = 0; i < nWaiting; i++) {
      if (!claimedWaitingIdx.has(i)) unmatchedIdxs.push(i)
    }
    if (unmatchedIdxs.length < 2) return { status: 'none', candidates: [] }

    const pre = getPrecomputedSubLines(x)
    if (pre.rawLineCount < 2 || pre.contentWords.length < 2) {
      return { status: 'none', candidates: [] }
    }
    const targetWordsLen = pre.totalWords.length
    const loggedPicsLen = pre.mergedPics.length
    const loggedTokens = pre.totalTokens

    const candidates: MergedCand[] = []
    const seenIndexKeys = new Set<string>()
    let blockedProtectedPlaceholderMerged = false
    const tryAddCandidate = (
      idxs: number[],
      group: P[],
      gWords: string[],
      gPics: string[][],
    ) => {
      const idxKey = idxs.join(',')
      if (seenIndexKeys.has(idxKey)) return
      const gProtected = group.map(isProtectedItem)
      if (x.hasMixedImageSources) {
        for (let k = 0; k < group.length; k++) {
          if (hasMixedOrderRisk(x, group[k], idxs[k])) return
        }
      }
      // P0-C-2: If the merged log still contains ANY unresolved `[Image #N]`
      // placeholder, refuse any merged candidate containing an image-bearing
      // protected member so it cannot borrow another member's concrete image.
      if (pre.totalTokens > 0 && group.some((_, k) => gProtected[k] && gPics[k].length > 0)) {
        if (matchesLineSeparatedMergedGroupPre(pre, gWords, gPics)) {
          blockedProtectedPlaceholderMerged = true
        }
        return
      }
      const segUnresolved = matchesLineSeparatedMergedGroupPre(pre, gWords, gPics, gProtected)
      if (!segUnresolved) return
      const memberSet = new Set(idxs)
      for (let k = 0; k < group.length; k++) {
        if (
          hasUnresolvedPlaceholderConflict(
            x,
            group[k],
            idxs[k],
            waiting,
            wWords,
            wPics,
            claimedWaitingIdx,
            opts,
            memberSet,
            segUnresolved[k],
          )
        ) {
          return
        }
      }
      seenIndexKeys.add(idxKey)
      candidates.push({
        idxs: [...idxs],
        group: [...group],
        touchesProtected: gProtected.some(Boolean),
        touchesUncertainOrFailed: group.some(isUncertainOrFailed),
      })
    }

    const scanRun = (runIdxs: readonly number[]) => {
      for (let a = 0; a < runIdxs.length - 1; a++) {
        const idxs: number[] = []
        const group: P[] = []
        const gWords: string[] = []
        const gPics: string[][] = []
        let cumWordsLen = 0
        let cumPicsLen = 0
        const limit = Math.min(runIdxs.length, a + MERGED_GROUP_MAX)
        for (let b = a; b < limit; b++) {
          const wIdx = runIdxs[b]
          const q = waiting[wIdx]
          if (wIsCmd[wIdx] || !camesAfter(x, q)) break
          const qw = wWords[wIdx]
          const qp = wPics[wIdx]
          if (qw.length === 0 && qp.length === 0) break

          const prevWordsLen = cumWordsLen
          cumWordsLen += qw.length
          cumPicsLen += qp.length

          if (!pre.isTruncated) {
            if (cumWordsLen > targetWordsLen) break
          } else if (prevWordsLen >= targetWordsLen && qw.length > 0) {
            break
          }

          idxs.push(wIdx)
          group.push(q)
          gWords.push(qw)
          gPics.push(qp)

          if (group.length < 2) continue
          if (pre.contentWords.length < group.length) break

          if (!pre.isTruncated) {
            if (cumWordsLen !== targetWordsLen) continue
            if (cumPicsLen < loggedPicsLen || cumPicsLen - loggedPicsLen !== loggedTokens) continue
          } else {
            if (cumWordsLen < targetWordsLen) continue
            if (cumPicsLen < loggedPicsLen) continue
          }

          tryAddCandidate(idxs, group, gWords, gPics)
        }
      }
    }

    // A. Contiguous unmatched waiting runs.
    scanRun(unmatchedIdxs)

    // B. Contiguous Codex `unqueued` runs (even if non-unqueued items sit between them).
    const unqueuedIdxs = unmatchedIdxs.filter((i) => waiting[i].unqueued)
    if (unqueuedIdxs.length >= 2) {
      scanRun(unqueuedIdxs)
    }

    // C. Contiguous non-failed runs (a failed/unknownResult item interleaved
    //    between A and an in-flight `sending` B never entered the CLI queue,
    //    so `[A, B]` were contiguous when dequeued together).
    const nonFailedIdxs = unmatchedIdxs.filter((i) => !isUncertainOrFailed(waiting[i]))
    if (nonFailedIdxs.length >= 2 && nonFailedIdxs.length < unmatchedIdxs.length) {
      scanRun(nonFailedIdxs)
    }

    // D. Contiguous settled non-protected runs (excluding both failed items and
    //    in-flight `sending` items that have not yet reached the CLI queue).
    const nonProtectedIdxs = nonFailedIdxs.filter((i) => !isProtectedItem(waiting[i]))
    if (nonProtectedIdxs.length >= 2 && nonProtectedIdxs.length < nonFailedIdxs.length) {
      scanRun(nonProtectedIdxs)
    }

    if (candidates.length === 0) {
      if (blockedProtectedPlaceholderMerged) {
        return { status: 'ambiguous', candidates: [], unprotected: [], nonFailed: [] }
      }
      return { status: 'none', candidates: [] }
    }

    const unprotected = candidates.filter((c) => !c.touchesProtected)
    const nonFailed = candidates.filter((c) => !c.touchesUncertainOrFailed)

    if (candidates.length > 1) {
      const touchesProtected = candidates.some((c) => c.touchesProtected)
      if (touchesProtected) {
        return { status: 'ambiguous', candidates, unprotected, nonFailed }
      }
    }

    for (const cand of candidates) {
      if (allMembersHaveDedicatedOneToOne(cand.idxs, x.key)) continue
      return { status: 'unique', cand, candidates, unprotected, nonFailed }
    }
    return { status: 'none', candidates: [] }
  }

  const emitOneToOneWithAgyTrayAbsorb = (x: Submission, oneIdx: number) => {
    claimedWaitingIdx.add(oneIdx)
    takenSubs.add(x.key)
    const absorbedIdxs: number[] = []
    if (!isAgyTrayProtected(waiting[oneIdx]) && x.structuredImagePaths && x.structuredImagePaths.length > 0) {
      const { agyTrayPics, normalPics: normalStructured } = splitAgyTrayPics(x.structuredImagePaths)
      if (agyTrayPics.length > 0) {
        const concreteLogged = mergeConcreteAgyPics(effectiveInlinePics(x), normalStructured)
        const remMain = [...wPics[oneIdx]]
        let matchedConcreteInMain = 0
        for (const p of concreteLogged) {
          const idx = remMain.indexOf(p)
          if (idx >= 0) {
            remMain.splice(idx, 1)
            matchedConcreteInMain++
          }
        }
        const loggedTokens = x.text.match(IMAGE_TOKEN)?.length ?? 0
        const unmatchedInMain = Math.max(0, wPics[oneIdx].length - matchedConcreteInMain)
        const trayUsedByMain = Math.max(0, unmatchedInMain - loggedTokens)
        const excessAgyTrayCount = agyTrayPics.length - trayUsedByMain
        if (excessAgyTrayCount > 0) {
          let absorbedPicCount = 0
          for (let k = oneIdx - 1; k >= 0; k--) {
            if (claimedWaitingIdx.has(k)) break
            if (isAgyTrayProtected(waiting[k]) || wIsCmd[k] || wWords[k] !== '' || wPics[k].length === 0) break
            if (!camesAfter(x, waiting[k])) break
            if (absorbedPicCount + wPics[k].length > excessAgyTrayCount) break
            absorbedIdxs.push(k)
            absorbedPicCount += wPics[k].length
          }
          absorbedIdxs.reverse()
          if (absorbedIdxs.length > 0) {
            let blockedAhead = false
            for (let j = 0; j < absorbedIdxs[0]; j++) {
              if (claimedWaitingIdx.has(j)) continue
              if (waiting[j].state === 'stuck' || waiting[j].unqueued) continue
              if (camesAfter(x, waiting[j]) && wWords[j] === '' && wPics[j].length > 0 && isAgyTrayProtected(waiting[j])) {
                blockedAhead = true
                break
              }
            }
            if (blockedAhead) {
              absorbedIdxs.length = 0
            } else {
              for (const k of absorbedIdxs) claimedWaitingIdx.add(k)
            }
          }
        }
      }
    }
    if (absorbedIdxs.length > 0) {
      const groupIdxs = [...absorbedIdxs, oneIdx]
      const group = groupIdxs.map((i) => waiting[i])
      outWithIdx.push({
        idx: groupIdxs[0],
        match: { p: group[0], s: x, strength: 'strong', mergedGroup: group },
      })
    } else {
      outWithIdx.push({ idx: oneIdx, match: { p: waiting[oneIdx], s: x, strength: 'strong' } })
    }
  }

  // Pass 1A & 1B: Strong submissions in chronological order — line-exact 1-to-1
  // first (with protected-candidate deferral when an unprotected or non-failed
  // merged interpretation exists), then atomic newline-separated merged groups.
  for (const x of subs) {
    if (used.has(x.key) || takenSubs.has(x.key) || isUntimedQueueSub(x)) continue

    const unprotectedOnes: number[] = []
    const protectedOnes: number[] = []
    for (let i = 0; i < nWaiting; i++) {
      if (claimedWaitingIdx.has(i)) continue
      if (!matchesOneToOneLineExact(x, waiting[i], i)) continue
      if (isProtectedItem(waiting[i])) protectedOnes.push(i)
      else unprotectedOnes.push(i)
    }

    if (unprotectedOnes.length > 0) {
      emitOneToOneWithAgyTrayAbsorb(x, unprotectedOnes[0])
      continue
    }

    if (protectedOnes.length > 0) {
      const mergedRes = inspectAtomicMergedGroups(x)
      // Prefer an unprotected complete merged interpretation (e.g. queued
      // `[carry:A, carry:B]`) over clearing any protected 1:1 candidate (failed,
      // unknownResult, or in-flight `sending`).
      if (mergedRes.status !== 'none') {
        const unprotWinner = mergedRes.unprotected.find((c) => !allMembersHaveDedicatedOneToOne(c.idxs, x.key))
        if (unprotWinner) {
          for (const mIdx of unprotWinner.idxs) claimedWaitingIdx.add(mIdx)
          takenSubs.add(x.key)
          outWithIdx.push({
            idx: unprotWinner.idxs[0],
            match: { p: unprotWinner.group[0], s: x, strength: 'strong', mergedGroup: unprotWinner.group },
          })
          continue
        }
        // If all 1:1 protected candidates are failed/unknownResult, a complete
        // non-failed merged group (e.g. `[carry:A, sending:B]`) still beats
        // clearing a failed draft or 409 warning.
        const allProtectedFailed = protectedOnes.every((i) => isUncertainOrFailed(waiting[i]))
        if (allProtectedFailed) {
          const nonFailedWinner = mergedRes.nonFailed.find((c) => !allMembersHaveDedicatedOneToOne(c.idxs, x.key))
          if (nonFailedWinner) {
            for (const mIdx of nonFailedWinner.idxs) claimedWaitingIdx.add(mIdx)
            takenSubs.add(x.key)
            outWithIdx.push({
              idx: nonFailedWinner.idxs[0],
              match: { p: nonFailedWinner.group[0], s: x, strength: 'strong', mergedGroup: nonFailedWinner.group },
            })
            continue
          }
        }
        // Competing merged interpretation involves protected items -> refuse.
        continue
      }
      if (protectedOnes.length > 1) {
        // Multiple protected 1:1 candidates compete for the same single turn -> refuse.
        continue
      }
      emitOneToOneWithAgyTrayAbsorb(x, protectedOnes[0])
      continue
    }

    const mergedRes = inspectAtomicMergedGroups(x)
    if (mergedRes.status === 'unique') {
      const merged = mergedRes.cand
      for (const mIdx of merged.idxs) claimedWaitingIdx.add(mIdx)
      takenSubs.add(x.key)
      outWithIdx.push({
        idx: merged.idxs[0],
        match: { p: merged.group[0], s: x, strength: 'strong', mergedGroup: merged.group },
      })
    } else if (
      mergedRes.status === 'none' &&
      x.seq !== undefined &&
      !x.truncated &&
      utf8ByteLength(x.text) < BACKEND_TRUNCATE_MIN_BYTES &&
      wordsOf(x.text) === '' &&
      x.structuredImagePaths &&
      x.structuredImagePaths.length > 0
    ) {
      const { agyTrayPics, normalPics: normalStructured } = splitAgyTrayPics(x.structuredImagePaths)
      if (agyTrayPics.length >= 2) {
        const inlinePics = effectiveInlinePics(x)
        const concreteLogged = mergeConcreteAgyPics(inlinePics, normalStructured)
        const targetUnmatched = (x.text.match(IMAGE_TOKEN)?.length ?? 0) + agyTrayPics.length
        const firstIdx = findPureImageAgyHeadIdx(x)
        if (firstIdx >= 0) {
          const groupIdxs: number[] = []
          const groupPics: string[] = []
          const limit = Math.min(nWaiting, firstIdx + MERGED_GROUP_MAX)
          let matchedGroupIdxs: number[] | null = null
          for (let i = firstIdx; i < limit; i++) {
            if (claimedWaitingIdx.has(i)) break
            if (isAgyTrayProtected(waiting[i]) || wIsCmd[i] || wWords[i] !== '' || wPics[i].length === 0) break
            if (!camesAfter(x, waiting[i])) break
            groupIdxs.push(i)
            for (const p of wPics[i]) groupPics.push(p)
            if (groupIdxs.length < 2) continue
            if (groupPics.length - concreteLogged.length > targetUnmatched) break
            if (
              groupPics.length - concreteLogged.length === targetUnmatched &&
              isOrderedSubsequence(inlinePics, groupPics) &&
              isOrderedSubsequence(normalStructured, groupPics) &&
              isOrderedSubsequence(concreteLogged, groupPics) &&
              !allMembersHaveDedicatedOneToOne(groupIdxs, x.key)
            ) {
              matchedGroupIdxs = [...groupIdxs]
              break
            }
          }
          if (matchedGroupIdxs) {
            for (const mIdx of matchedGroupIdxs) claimedWaitingIdx.add(mIdx)
            takenSubs.add(x.key)
            const group = matchedGroupIdxs.map((i) => waiting[i])
            outWithIdx.push({
              idx: matchedGroupIdxs[0],
              match: { p: group[0], s: x, strength: 'strong', mergedGroup: group },
            })
          }
        }
      }
    }
  }

  // Pass 1C: Whitespace-collapsed 1-to-1 fallback for non-protected remaining items.
  for (const x of subs) {
    if (used.has(x.key) || takenSubs.has(x.key) || isUntimedQueueSub(x)) continue
    let fallbackIdx = -1
    for (let i = 0; i < nWaiting; i++) {
      if (claimedWaitingIdx.has(i)) continue
      if (matchesOneToOneFallback(x, waiting[i], i)) {
        fallbackIdx = i
        break
      }
    }
    if (fallbackIdx >= 0) {
      emitOneToOneWithAgyTrayAbsorb(x, fallbackIdx)
    }
  }

  // Pass 2: Weak untimed terminal-scraped queue rows (`x.seq === undefined && !x.ts`).
  for (let idx = 0; idx < nWaiting; idx++) {
    if (claimedWaitingIdx.has(idx)) continue
    const p = waiting[idx]
    if (p.unknownResult || wIsCmd[idx]) continue
    const sentPics = wPics[idx]
    const s = subs.find((x) => {
      if (used.has(x.key) || takenSubs.has(x.key) || !isUntimedQueueSub(x) || !camesAfter(x, p)) return false
      if (!matchesUntimedQueueText(x.text, p.text, x.imageCount)) return false
      if (sentPics.length > 0 && !sameMessage(x.text, p.text) && !hasExplicitFilenames(x.text, sentPics)) {
        const ambiguous = waiting.some(
          (q, qIdx) =>
            qIdx !== idx &&
            !claimedWaitingIdx.has(qIdx) &&
            !q.unknownResult &&
            !wIsCmd[qIdx] &&
            camesAfter(x, q) &&
            !samePictureList(wPics[qIdx], sentPics) &&
            matchesUntimedQueueText(x.text, q.text, x.imageCount),
        )
        if (ambiguous) return false
      }
      return true
    })
    if (!s) continue
    claimedWaitingIdx.add(idx)
    takenSubs.add(s.key)
    outWithIdx.push({ idx, match: { p, s, strength: 'weak' } })
  }

  outWithIdx.sort((a, b) => a.idx - b.idx)
  return outWithIdx.map((o) => o.match)
}

// Reconcile logged turns that merged multiple queued pending messages into one
// TranscriptTurn. A logged turn already accounted for 1-to-1 by its paired
// pending message (`sameMessage(s, p)`) is NEVER reused to consume another
// pending message (e.g. two identical image sends when the log recorded only
// one). Only when a logged turn holds multiple newline-separated messages in
// exact order and multiplicity are those additional pending messages consumed
// together.
export function matchMergedSent<P extends Waiting>(
  waiting: P[],
  paired: { p: P; s: Submission; mergedGroup?: P[] }[],
  alreadyGone: Set<number>,
): { p: P; s: Submission }[] {
  const extra: { p: P; s: Submission }[] = []
  const consumed = new Set<number>(alreadyGone)
  for (const item of paired) {
    const { p, s } = item
    if (s.seq === undefined || isCommand(p.text)) continue
    if (item.mergedGroup && item.mergedGroup.length >= 2) {
      for (const q of item.mergedGroup) {
        consumed.add(q.id)
        extra.push({ p: q, s })
      }
      continue
    }
    // Exact 1-to-1 match (including 64 KiB truncated turns): this turn is completely accounted for by p alone.
    if (sameOrTruncatedMessage(s.text, p.text, s.imagePaths, s.truncated)) continue
    const pIdx = waiting.findIndex((w) => w.id === p.id)
    if (pIdx < 0) continue
    const group: P[] = [p]
    let matchedGroup: P[] | null = null
    const limit = Math.min(waiting.length, pIdx + MERGED_GROUP_MAX)
    for (let i = pIdx + 1; i < limit; i++) {
      const q = waiting[i]
      if (consumed.has(q.id) || isCommand(q.text) || !camesAfter(s, q)) break
      group.push(q)
      if (matchesLineSeparatedMergedGroup(s, group)) {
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
