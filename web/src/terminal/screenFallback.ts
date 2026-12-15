import { api } from '../api'
import { diagnoseAskScreen } from './askScreen'

// Privacy-preserving structural signature for terminal fallback diagnostics.
// NEVER transmits raw screen text: every letter/ideograph folds to 'A', every
// digit folds to '9', only box-drawing/block characters and a fixed UI-symbol
// whitelist are preserved, all other punctuation folds to '#', control chars
// are stripped, and each line is truncated to at most 80 characters.

const ANSI_SGR_RE = /\x1b\[[0-9;:]*m/g
const ANSI_CSI_RE = /\x1b\[[0-9;?]*[ -/]*[@-~]/g
const LETTER_RE = /\p{L}/u
const NUMBER_RE = /\p{N}/u
const SAFE_UI_GLYPHS = new Set([
  '❯', '›', '▶', '→', '←', '↑', '↓',
  '●', '•', '⏺', '◯', '☐', '☒', '☑', '✔', '✓', '✂', '⚠',
  '·', '…', '⏵', '⏸', '❭',
])
const MENU_LEAD_GLYPHS = new Set(['❯', '›', '▶', '↑', '↓'])

const MAX_SHAPE_CHARS = 80
const MAX_SHAPE_LINES = 24
const COARSE_TAIL_LINES = 12
const ASK_WINDOW_LINES = 60
const CLIENT_DEDUP_MS = 10 * 60 * 1000
const CLIENT_DEDUP_CAP = 64

function isBoxDrawingCp(cp: number): boolean {
  return cp >= 0x2500 && cp <= 0x257f
}

function isBlockElementCp(cp: number): boolean {
  return cp >= 0x2580 && cp <= 0x259f
}

function isShapeSpaceCh(ch: string): boolean {
  return ch === ' ' || ch === '\t' || ch === '\u00a0'
}

export function lineShape(raw: string): string {
  const clean = raw.replace(/\r/g, '').replace(ANSI_SGR_RE, '')
  const rs = Array.from(clean)
  let out = ''
  let count = 0
  for (let i = 0; i < rs.length && count < MAX_SHAPE_CHARS; ) {
    const ch = rs[i]
    const cp = ch.codePointAt(0)!
    if (isBlockElementCp(cp)) {
      let end = i + 1
      for (;;) {
        let k = end
        while (k < rs.length) {
          const kch = rs[k]
          const kcp = kch.codePointAt(0)!
          if (isShapeSpaceCh(kch) || kcp < 0x20 || kcp === 0x7f) {
            k++
            continue
          }
          break
        }
        if (k < rs.length && isBlockElementCp(rs[k].codePointAt(0)!)) {
          end = k + 1
          continue
        }
        break
      }
      out += '#'
      count++
      i = end
    } else if (isShapeSpaceCh(ch)) {
      out += ' '
      count++
      i++
    } else if (LETTER_RE.test(ch)) {
      out += 'A'
      count++
      i++
    } else if (NUMBER_RE.test(ch)) {
      out += '9'
      count++
      i++
    } else if (isBoxDrawingCp(cp) || SAFE_UI_GLYPHS.has(ch)) {
      out += ch
      count++
      i++
    } else if (cp < 0x20 || cp === 0x7f) {
      i++
    } else {
      out += '#'
      count++
      i++
    }
  }
  return out.trimEnd()
}

// Coarsens a folded shape line into a layout-level signature matching Go's
// coarsenShapeLine byte-for-byte:
// - leading indentation collapses to presence (" ") vs absence ("")
// - leading menu number prefix (optional cursor/arrow glyphs + 1-2 digits + '#')
//   is preserved as "9#" so option rows stay recognizable
// - runs of 'A'/'9' with spaces between them merge into a single 'A'
// - runs of identical box-drawing/block characters (U+2500..U+259F) merge into one
// - runs of '#' merge into a single '#'
// - remaining internal whitespace collapses to a single space
export function coarsenShapeLine(folded: string): string {
  const trimmedEnd = folded.replace(/ +$/, '')
  if (!trimmedEnd) return ''
  const hasIndent = trimmedEnd.startsWith(' ')
  const rest = trimmedEnd.replace(/^ +/, '')
  if (!rest) return ''

  const rs = Array.from(rest)
  let out = hasIndent ? ' ' : ''
  let i = 0

  // Check for optional leading menu cursor/arrow glyphs followed by 1-2 digits + '#'.
  let probe = 0
  const leadGlyphs: string[] = []
  while (probe < rs.length && MENU_LEAD_GLYPHS.has(rs[probe])) {
    const g = rs[probe]
    let next = probe + 1
    while (next < rs.length && rs[next] === ' ') next++
    if (next === probe + 1) break
    leadGlyphs.push(g)
    probe = next
  }
  let digits = 0
  while (probe + digits < rs.length && rs[probe + digits] === '9') digits++
  if (
    digits >= 1 &&
    digits <= 2 &&
    probe + digits < rs.length &&
    rs[probe + digits] === '#' &&
    (probe + digits + 1 === rs.length || rs[probe + digits + 1] === ' ')
  ) {
    for (const g of leadGlyphs) {
      out += g + ' '
    }
    out += '9#'
    i = probe + digits + 1
    if (i < rs.length && rs[i] === ' ') {
      while (i < rs.length && rs[i] === ' ') i++
      if (i < rs.length) out += ' '
    }
  }

  while (i < rs.length) {
    const ch = rs[i]
    const cp = ch.codePointAt(0)!
    if (ch === 'A' || ch === '9') {
      let end = i + 1
      for (;;) {
        let k = end
        while (k < rs.length && rs[k] === ' ') k++
        if (k < rs.length && (rs[k] === 'A' || rs[k] === '9')) {
          end = k + 1
          continue
        }
        break
      }
      out += 'A'
      i = end
    } else if (isBoxDrawingCp(cp)) {
      out += ch
      i++
      while (i < rs.length && rs[i] === ch) i++
    } else if (ch === '#') {
      out += '#'
      i++
      while (i < rs.length && rs[i] === '#') i++
    } else if (ch === ' ') {
      while (i < rs.length && rs[i] === ' ') i++
      if (i < rs.length) out += ' '
    } else {
      out += ch
      i++
    }
  }
  return out
}

// Builds the canonical coarse grouping signature matching Go's
// coarseFallbackSignature byte-for-byte (agent + rule + coarsened fail_shape +
// first-appearance-deduplicated coarsened tail of last 12 non-blank shapes).
export function coarseFallbackSignature(agent: string, rule: string, failShape: string, shapes: string[]): string {
  const nonBlank = shapes.filter((s) => s.trim().length > 0)
  const tail = nonBlank.slice(-COARSE_TAIL_LINES)
  const seen = new Set<string>()
  const deduped: string[] = []
  for (const line of tail) {
    const c = coarsenShapeLine(line)
    if (!c || seen.has(c)) continue
    seen.add(c)
    deduped.push(c)
  }
  const parts = [agent, rule, coarsenShapeLine(failShape), ...deduped]
  return parts.join('\n')
}

export interface ScreenFallbackPayload {
  agent: string
  lines: number
  rule: string
  fail_line: number
  fail_index: number
  fail_shape: string
  shapes: string[]
  session_id?: string
}

export function buildFallbackReport(agent: string | undefined, text: string): ScreenFallbackPayload {
  const rawLines = text.replace(/[\r\x00]/g, '').split('\n')
  while (rawLines.length && !rawLines[rawLines.length - 1].replace(ANSI_CSI_RE, '').trim()) rawLines.pop()
  const diag = diagnoseAskScreen(text)
  const reason = diag.reason ?? { rule: 'no_matching_dialog', lineIndex: -1, lineText: '' }
  const windowStart = Math.max(0, rawLines.length - ASK_WINDOW_LINES)
  const absFailLine = reason.lineIndex >= 0 ? windowStart + reason.lineIndex : -1

  const nonBlank: { idx: number; line: string }[] = []
  for (let i = 0; i < rawLines.length; i++) {
    if (rawLines[i].replace(ANSI_CSI_RE, '').trim().length > 0) {
      nonBlank.push({ idx: i, line: rawLines[i] })
    }
  }
  const tailEntries = nonBlank.slice(-MAX_SHAPE_LINES)
  const shapes = tailEntries.map((e) => lineShape(e.line))
  const failIndex = absFailLine >= 0 ? tailEntries.findIndex((e) => e.idx === absFailLine) : -1

  return {
    agent: (agent || 'unknown').toLowerCase().slice(0, 24),
    lines: rawLines.length,
    rule: reason.rule,
    fail_line: reason.lineIndex,
    fail_index: failIndex,
    fail_shape: lineShape(reason.lineText),
    shapes,
  }
}

const recentSent = new Map<string, number>()

export function resetFallbackDedupForTest(): void {
  recentSent.clear()
}

export function reportScreenFallback(agent: string | undefined, text: string, sessionId?: string): void {
  const payload = buildFallbackReport(agent, text)
  const key = coarseFallbackSignature(payload.agent, payload.rule, payload.fail_shape, payload.shapes)
  const now = Date.now()
  const prev = recentSent.get(key)
  if (prev !== undefined && now - prev < CLIENT_DEDUP_MS) return
  if (recentSent.size >= CLIENT_DEDUP_CAP) {
    for (const [k, ts] of recentSent) {
      if (now - ts >= CLIENT_DEDUP_MS) recentSent.delete(k)
    }
    if (recentSent.size >= CLIENT_DEDUP_CAP) {
      const oldest = recentSent.keys().next().value
      if (oldest !== undefined) recentSent.delete(oldest)
    }
  }
  recentSent.set(key, now)
  const body: ScreenFallbackPayload = sessionId ? { ...payload, session_id: sessionId } : payload
  void api('POST', '/api/telemetry/screen-fallback', body).catch(() => {})
}
