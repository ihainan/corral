import { api } from '../api'
import { diagnoseAskScreen } from './askScreen'

// Privacy-preserving structural signature for terminal fallback diagnostics.
// NEVER transmits raw screen text: every letter/ideograph folds to 'A', every
// digit folds to '9', only box-drawing/block characters and a fixed UI-symbol
// whitelist are preserved, all other punctuation folds to '#', control chars
// are stripped, and each line is truncated to at most 80 characters.

const ANSI_SGR_RE = /\x1b\[[0-9;:]*m/g
const LETTER_RE = /\p{L}/u
const NUMBER_RE = /\p{N}/u
const SAFE_UI_GLYPHS = new Set([
  '❯', '›', '▶', '→', '←', '↑', '↓',
  '●', '•', '⏺', '◯', '☐', '☒', '☑', '✔', '✓', '✂', '⚠',
  '·', '…', '⏵', '⏸', '❭',
])

const MAX_SHAPE_CHARS = 80
const MAX_SHAPE_LINES = 24
const CLIENT_DEDUP_MS = 10 * 60 * 1000
const CLIENT_DEDUP_CAP = 64

export function lineShape(raw: string): string {
  const clean = raw.replace(/\r/g, '').replace(ANSI_SGR_RE, '')
  let out = ''
  let count = 0
  for (const ch of clean) {
    if (count >= MAX_SHAPE_CHARS) break
    const cp = ch.codePointAt(0)!
    if (ch === ' ' || ch === '\t' || ch === '\u00a0') {
      out += ' '
    } else if (LETTER_RE.test(ch)) {
      out += 'A'
    } else if (NUMBER_RE.test(ch)) {
      out += '9'
    } else if ((cp >= 0x2500 && cp <= 0x259f) || SAFE_UI_GLYPHS.has(ch)) {
      out += ch
    } else if (cp < 0x20 || cp === 0x7f) {
      continue
    } else {
      out += '#'
    }
    count++
  }
  return out.trimEnd()
}

export interface ScreenFallbackPayload {
  agent: string
  lines: number
  rule: string
  fail_line: number
  fail_shape: string
  shapes: string[]
}

export function buildFallbackReport(agent: string | undefined, text: string): ScreenFallbackPayload {
  const rawLines = text.replace(/\r/g, '').split('\n')
  while (rawLines.length && !rawLines[rawLines.length - 1].trim()) rawLines.pop()
  const diag = diagnoseAskScreen(text)
  const reason = diag.reason ?? { rule: 'no_matching_dialog', lineIndex: -1, lineText: '' }
  const nonBlank = rawLines.filter((l) => l.trim().length > 0)
  const tail = nonBlank.slice(-MAX_SHAPE_LINES).map(lineShape)
  return {
    agent: (agent || 'unknown').toLowerCase().slice(0, 24),
    lines: rawLines.length,
    rule: reason.rule,
    fail_line: reason.lineIndex,
    fail_shape: lineShape(reason.lineText),
    shapes: tail,
  }
}

const recentSent = new Map<string, number>()

export function resetFallbackDedupForTest(): void {
  recentSent.clear()
}

export function reportScreenFallback(agent: string | undefined, text: string): void {
  const payload = buildFallbackReport(agent, text)
  const key = `${payload.agent}\n${payload.rule}\n${payload.fail_shape}\n${payload.shapes.join('\n')}`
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
  void api('POST', '/api/telemetry/screen-fallback', payload).catch(() => {})
}
