#!/usr/bin/env node
// Generates web/src/terminal/wrapWidth.ts from internal/convo/prompt_wrap_width.go
// so the frontend uses the exact same Bun v1.4.x codepoint width tables as Go.
//
// Usage:
//   node web/scripts/gen-wrap-width.mjs          # regenerate wrapWidth.ts
//   node web/scripts/gen-wrap-width.mjs --check  # verify wrapWidth.ts is up to date

import { readFileSync, writeFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const here = dirname(fileURLToPath(import.meta.url))
const repoRoot = resolve(here, '..', '..')
const goPath = resolve(repoRoot, 'internal', 'convo', 'prompt_wrap_width.go')
const tsPath = resolve(repoRoot, 'web', 'src', 'terminal', 'wrapWidth.ts')

function extractRanges(src, varName) {
  const re = new RegExp(`var\\s+${varName}\\s*=\\s*\\[\\]wrapRuneRange\\s*\\{([\\s\\S]*?)\\n\\}`, 'm')
  const m = re.exec(src)
  if (!m) throw new Error(`could not locate ${varName} in ${goPath}`)
  const pairs = []
  const pairRe = /\{\s*(0x[0-9A-Fa-f]+)\s*,\s*(0x[0-9A-Fa-f]+)\s*\}/g
  let pm
  while ((pm = pairRe.exec(m[1])) !== null) {
    const lo = Number.parseInt(pm[1], 16)
    const hi = Number.parseInt(pm[2], 16)
    if (Number.isNaN(lo) || Number.isNaN(hi) || lo > hi) {
      throw new Error(`invalid range in ${varName}: ${pm[0]}`)
    }
    if (pairs.length > 0 && lo <= pairs[pairs.length - 1][1]) {
      throw new Error(`unsorted/overlapping range in ${varName}: ${pm[0]}`)
    }
    pairs.push([lo, hi])
  }
  if (pairs.length === 0) throw new Error(`no ranges extracted for ${varName}`)
  return pairs
}

function formatHex(n) {
  const hex = n.toString(16).toUpperCase()
  return '0x' + (hex.length < 4 ? hex.padStart(4, '0') : hex)
}

function formatFlatArray(name, pairs) {
  const lines = [`export const ${name}: readonly number[] = [`]
  for (let i = 0; i < pairs.length; i += 4) {
    const chunk = pairs
      .slice(i, i + 4)
      .map(([lo, hi]) => `${formatHex(lo)}, ${formatHex(hi)}`)
      .join(', ')
    lines.push(`  ${chunk},`)
  }
  lines.push(']')
  return lines.join('\n')
}

const goSrc = readFileSync(goPath, 'utf8')
const zeroRanges = extractRanges(goSrc, 'wrapZeroWidthRanges')
const wideRanges = extractRanges(goSrc, 'wrapWideRanges')

const out = `// Code generated from internal/convo/prompt_wrap_width.go by web/scripts/gen-wrap-width.mjs; DO NOT EDIT.
// Bun stringWidth / wrapAnsi per-codepoint terminal column widths (ambiguous as
// narrow, matching Bun v1.4.x visibleCodepointWidth and Go wrapRuneWidth).

${formatFlatArray('WRAP_ZERO_WIDTH_RANGES', zeroRanges)}

${formatFlatArray('WRAP_WIDE_RANGES', wideRanges)}

function inRanges(cp: number, table: readonly number[]): boolean {
  let lo = 0
  let hi = table.length >>> 1
  while (lo < hi) {
    const mid = (lo + hi) >>> 1
    const base = mid << 1
    if (cp < table[base]) {
      hi = mid
    } else if (cp > table[base + 1]) {
      lo = mid + 1
    } else {
      return true
    }
  }
  return false
}

// wrapRuneWidth returns the terminal cell width (0, 1, or 2) matching Go's
// wrapRuneWidth / Bun stringWidth (ambiguousIsNarrow=true).
export function wrapRuneWidth(cp: number): number {
  if (cp >= 0x20 && cp < 0x7f) return 1
  if (cp < 0x20 || (cp >= 0x7f && cp <= 0x9f) || cp === 0xad) return 0
  if (cp < 0x0300) return 1
  if (inRanges(cp, WRAP_ZERO_WIDTH_RANGES)) return 0
  if (inRanges(cp, WRAP_WIDE_RANGES)) return 2
  return 1
}

// wrapWidth returns the sum of wrapRuneWidth over all code points in s
// (matching Go's wrapWidth).
export function wrapWidth(s: string): number {
  let w = 0
  for (const ch of s) {
    w += wrapRuneWidth(ch.codePointAt(0) ?? 0)
  }
  return w
}

// displayWidth returns the display width of s expanding tabs to 8-column stops
// (matching Go's wrapWidth(wrapExpandTabs(s))).
export function displayWidth(s: string): number {
  let col = 0
  for (const ch of s) {
    if (ch === '\\t') {
      col += 8 - (col % 8)
    } else {
      col += wrapRuneWidth(ch.codePointAt(0) ?? 0)
    }
  }
  return col
}
`

if (process.argv.includes('--check')) {
  const existing = readFileSync(tsPath, 'utf8')
  if (existing !== out) {
    console.error('web/src/terminal/wrapWidth.ts is out of sync with internal/convo/prompt_wrap_width.go; run: node web/scripts/gen-wrap-width.mjs')
    process.exit(1)
  }
  console.log(`wrapWidth.ts in sync (${zeroRanges.length} zero-width ranges, ${wideRanges.length} wide ranges)`)
} else {
  writeFileSync(tsPath, out, 'utf8')
  console.log(`generated ${tsPath} (${zeroRanges.length} zero-width ranges, ${wideRanges.length} wide ranges)`)
}
