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
  state?: string // ('sending' | 'waiting' | 'stuck', optional for full-arg slash command protection)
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

interface PrecomputedSubLines {
  rawLines: string[]
  lineWords: string[]
  linePics: string[][]
  lineTokens: number[]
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
  const n = rawLines.length
  const lineWords = new Array<string>(n)
  const linePics = new Array<string[]>(n)
  const lineTokens = new Array<number>(n)
  for (let i = 0; i < n; i++) {
    const line = rawLines[i]
    lineWords[i] = wordsOf(line)
    linePics[i] = picturesIn(line)
    lineTokens[i] = line.match(IMAGE_TOKEN)?.length ?? 0
  }
  const imagePaths = s.imagePaths ?? []
  const textHasAllStructured = imagePaths.length === 0 || imagePaths.every((p) => s.text.includes(p))
  const res: PrecomputedSubLines = {
    rawLines,
    lineWords,
    linePics,
    lineTokens,
    isTruncated: s.truncated === true || utf8ByteLength(s.text) >= BACKEND_TRUNCATE_MIN_BYTES,
    imagePaths,
    textHasAllStructured,
  }
  subLinesCache.set(s as object, res)
  return res
}

/**
 * Verifies in O(L) linear time that a logged user turn `s` is an exact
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
  const nLines = pre.rawLines.length
  if (nLines < k) return false

  const combined = group.map((m) => m.text).join('\n')
  if (!sameOrTruncatedMessage(s.text, combined, s.imagePaths, s.truncated)) {
    return false
  }

  const mWords = new Array<string>(k)
  const mPics = new Array<string[]>(k)
  for (let i = 0; i < k; i++) {
    mWords[i] = wordsOf(group[i].text)
    mPics[i] = picturesIn(group[i].text)
  }

  const failed = new Set<number>()

  function matchFrom(msgIdx: number, lineIdx: number): boolean {
    if (msgIdx === k) {
      for (let j = lineIdx; j < nLines; j++) {
        if (pre.lineWords[j] || pre.linePics[j].length > 0 || pre.lineTokens[j] > 0) {
          return false
        }
      }
      return true
    }
    const remainingMsgs = k - msgIdx
    if (nLines - lineIdx < remainingMsgs) return false
    const memoKey = msgIdx * (nLines + 1) + lineIdx
    if (failed.has(memoKey)) return false

    const target = mWords[msgIdx]
    const pics = mPics[msgIdx]
    const isLast = msgIdx === k - 1
    const maxEnd = nLines - remainingMsgs

    let offset = 0
    let picCursor = 0
    let matchedPics = 0
    let tokenCount = 0

    for (let j = lineIdx; j <= maxEnd; j++) {
      const lw = pre.lineWords[j]
      const lp = pre.linePics[j]
      const lt = pre.lineTokens[j]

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
          if (isLast && pre.isTruncated && j === nLines - 1) {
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

      if (segComplete && matchFrom(msgIdx + 1, j + 1)) {
        return true
      }
    }

    failed.add(memoKey)
    return false
  }

  return matchFrom(0, 0)
}

const MERGED_GROUP_MAX = 64

function hasUnresolvedPlaceholderConflict<P extends Waiting>(
  x: Submission,
  p: P,
  pIdx: number,
  waiting: readonly P[],
  claimedWaitingIdx: ReadonlySet<number>,
  ignoreIdxs?: ReadonlySet<number>,
): boolean {
  if (unresolvedImageTokenCount(x, p.text) === 0) return false
  if (p.unknownResult) return true
  const pWords = wordsOf(p.text)
  const pPics = picturesIn(p.text)
  for (let i = 0; i < waiting.length; i++) {
    if (i === pIdx || claimedWaitingIdx.has(i) || ignoreIdxs?.has(i)) continue
    const q = waiting[i]
    if (!camesAfter(x, q)) continue
    if (wordsOf(q.text) !== pWords) continue
    const qPics = picturesIn(q.text)
    if (qPics.length === pPics.length && !samePictureList(qPics, pPics)) {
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
//   `[Image #N]` placeholder conflict guard. Single-line `"继续检查"` ONLY
//   matches single-line `"继续检查"`, and two-line `"继续\n检查"` ONLY matches
//   two-line `"继续\n检查"`.
// - Phase 1B (for logged turns with no 1A match): atomic O(L) newline-separated
//   merged-group matching (`matchesLineSeparatedMergedGroup`) claiming all
//   members atomically. Refuses instance-level ambiguous merges when multiple
//   candidate slices match and any touches `unknownResult` or `was`.
// - Phase 1C (after all 1A+1B passes): whitespace-collapsed 1-to-1 fallback
//   (`sameOrTruncatedMessage`) strictly for non-protected remaining items
//   (NEVER clears `was` or eliminates `unknownResult` across line-structure
//   mismatches).
// - Phase 2: weak untimed terminal-scraped queue matching (`strength: 'weak'`).
export function pairSent<P extends Waiting>(
  waiting: P[],
  subs: Submission[],
  used: Set<number>,
): PairMatch<P>[] {
  const outWithIdx: { idx: number; match: PairMatch<P> }[] = []
  const takenSubs = new Set<number>()
  const claimedWaitingIdx = new Set<number>()

  const isProtectedItem = (p: P): boolean => Boolean(p.unknownResult || p.was !== undefined)

  const matchesOneToOneLineExact = (x: Submission, p: P, pIdx: number): boolean => {
    if (used.has(x.key) || takenSubs.has(x.key) || isUntimedQueueSub(x) || !camesAfter(x, p)) {
      return false
    }
    const command = isCommand(p.text) ? p.text.trimStart().split(/\s/, 1)[0] : ''
    if (command) {
      return matchesCommandSubmission(x, p, command)
    }
    if (!sameLineStructureMessage(x.text, p.text, x.imagePaths, x.truncated)) {
      return false
    }
    if (hasUnresolvedPlaceholderConflict(x, p, pIdx, waiting, claimedWaitingIdx)) {
      return false
    }
    return true
  }

  const matchesOneToOneFallback = (x: Submission, p: P, pIdx: number): boolean => {
    if (used.has(x.key) || takenSubs.has(x.key) || isUntimedQueueSub(x) || !camesAfter(x, p)) {
      return false
    }
    // Never reconcile `unknownResult` or `was` draft items across mismatched
    // line structures via whitespace-collapsed fallback.
    if (isProtectedItem(p)) return false
    const command = isCommand(p.text) ? p.text.trimStart().split(/\s/, 1)[0] : ''
    if (command) return false
    if (!sameOrTruncatedMessage(x.text, p.text, x.imagePaths, x.truncated)) {
      return false
    }
    if (hasUnresolvedPlaceholderConflict(x, p, pIdx, waiting, claimedWaitingIdx)) {
      return false
    }
    return true
  }

  const allMembersHaveDedicatedOneToOne = (memberIdxs: readonly number[], excludeSubKey: number): boolean => {
    const usedOtherSubs = new Set<number>([excludeSubKey])
    for (const mIdx of memberIdxs) {
      const m = waiting[mIdx]
      const hit = subs.find(
        (other) =>
          !usedOtherSubs.has(other.key) &&
          !used.has(other.key) &&
          !takenSubs.has(other.key) &&
          !isUntimedQueueSub(other) &&
          matchesOneToOneLineExact(other, m, mIdx),
      )
      if (!hit) return false
      usedOtherSubs.add(hit.key)
    }
    return true
  }

  const findAtomicMergedGroup = (x: Submission): { idxs: number[]; group: P[] } | null => {
    if (x.seq === undefined) return null
    const unmatchedIdxs: number[] = []
    for (let i = 0; i < waiting.length; i++) {
      if (!claimedWaitingIdx.has(i)) unmatchedIdxs.push(i)
    }
    if (unmatchedIdxs.length < 2) return null

    const candidates: { idxs: number[]; group: P[] }[] = []
    const seenIndexKeys = new Set<string>()
    const tryAddCandidate = (idxs: number[], group: P[]) => {
      const idxKey = idxs.join(',')
      if (seenIndexKeys.has(idxKey)) return
      if (!matchesLineSeparatedMergedGroup(x, group)) return
      const memberSet = new Set(idxs)
      for (let k = 0; k < group.length; k++) {
        if (hasUnresolvedPlaceholderConflict(x, group[k], idxs[k], waiting, claimedWaitingIdx, memberSet)) {
          return
        }
      }
      seenIndexKeys.add(idxKey)
      candidates.push({
        idxs: [...idxs],
        group: [...group],
      })
    }

    // A. Contiguous unmatched waiting runs.
    for (let a = 0; a < unmatchedIdxs.length - 1; a++) {
      const idxs: number[] = []
      const group: P[] = []
      const limit = Math.min(unmatchedIdxs.length, a + MERGED_GROUP_MAX)
      for (let b = a; b < limit; b++) {
        const wIdx = unmatchedIdxs[b]
        const q = waiting[wIdx]
        if (isCommand(q.text) || !camesAfter(x, q)) break
        idxs.push(wIdx)
        group.push(q)
        if (group.length >= 2) {
          tryAddCandidate(idxs, group)
        }
      }
    }

    // B. Contiguous Codex `unqueued` runs (even if non-unqueued items sit between them).
    const unqueuedIdxs = unmatchedIdxs.filter((i) => waiting[i].unqueued)
    if (unqueuedIdxs.length >= 2) {
      for (let a = 0; a < unqueuedIdxs.length - 1; a++) {
        const idxs: number[] = []
        const group: P[] = []
        const limit = Math.min(unqueuedIdxs.length, a + MERGED_GROUP_MAX)
        for (let b = a; b < limit; b++) {
          const wIdx = unqueuedIdxs[b]
          const q = waiting[wIdx]
          if (isCommand(q.text) || !camesAfter(x, q)) break
          idxs.push(wIdx)
          group.push(q)
          if (group.length >= 2) {
            tryAddCandidate(idxs, group)
          }
        }
      }
    }

    if (candidates.length === 0) return null

    // Instance-level ambiguity guard: if multiple distinct candidate slices
    // (including duplicate-text slices `[A1(unknownResult), B1]` vs `[A2, B2]`
    // or distinct decompositions `["A", "B\nC"]` vs `["A\nB", "C"]`) match the
    // same single turn and any touches `unknownResult` or a `was` draft, refuse
    // to clear or eliminate the protected items.
    if (candidates.length > 1) {
      const touchesProtected = candidates.some((c) => c.group.some(isProtectedItem))
      if (touchesProtected) return null
    }

    for (const cand of candidates) {
      if (allMembersHaveDedicatedOneToOne(cand.idxs, x.key)) continue
      return cand
    }
    return null
  }

  // Pass 1A & 1B: Strong submissions in chronological order — line-exact 1-to-1
  // first, then atomic newline-separated merged groups.
  for (const x of subs) {
    if (used.has(x.key) || takenSubs.has(x.key) || isUntimedQueueSub(x)) continue

    let oneIdx = -1
    for (let i = 0; i < waiting.length; i++) {
      if (claimedWaitingIdx.has(i)) continue
      if (matchesOneToOneLineExact(x, waiting[i], i)) {
        oneIdx = i
        break
      }
    }
    if (oneIdx >= 0) {
      claimedWaitingIdx.add(oneIdx)
      takenSubs.add(x.key)
      outWithIdx.push({ idx: oneIdx, match: { p: waiting[oneIdx], s: x, strength: 'strong' } })
      continue
    }

    const merged = findAtomicMergedGroup(x)
    if (merged) {
      for (const mIdx of merged.idxs) claimedWaitingIdx.add(mIdx)
      takenSubs.add(x.key)
      outWithIdx.push({
        idx: merged.idxs[0],
        match: { p: merged.group[0], s: x, strength: 'strong', mergedGroup: merged.group },
      })
    }
  }

  // Pass 1C: Whitespace-collapsed 1-to-1 fallback for non-protected remaining items.
  for (const x of subs) {
    if (used.has(x.key) || takenSubs.has(x.key) || isUntimedQueueSub(x)) continue
    let fallbackIdx = -1
    for (let i = 0; i < waiting.length; i++) {
      if (claimedWaitingIdx.has(i)) continue
      if (matchesOneToOneFallback(x, waiting[i], i)) {
        fallbackIdx = i
        break
      }
    }
    if (fallbackIdx >= 0) {
      claimedWaitingIdx.add(fallbackIdx)
      takenSubs.add(x.key)
      outWithIdx.push({ idx: fallbackIdx, match: { p: waiting[fallbackIdx], s: x, strength: 'strong' } })
    }
  }

  // Pass 2: Weak untimed terminal-scraped queue rows (`x.seq === undefined && !x.ts`).
  for (let idx = 0; idx < waiting.length; idx++) {
    if (claimedWaitingIdx.has(idx)) continue
    const p = waiting[idx]
    if (p.unknownResult || isCommand(p.text)) continue
    const sentPics = picturesIn(p.text)
    const s = subs.find((x) => {
      if (used.has(x.key) || takenSubs.has(x.key) || !isUntimedQueueSub(x) || !camesAfter(x, p)) return false
      if (!matchesUntimedQueueText(x.text, p.text, x.imageCount)) return false
      if (sentPics.length > 0 && !sameMessage(x.text, p.text) && !hasExplicitFilenames(x.text, sentPics)) {
        const ambiguous = waiting.some(
          (q, qIdx) =>
            qIdx !== idx &&
            !claimedWaitingIdx.has(qIdx) &&
            !q.unknownResult &&
            !isCommand(q.text) &&
            camesAfter(x, q) &&
            !samePictureList(picturesIn(q.text), sentPics) &&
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
