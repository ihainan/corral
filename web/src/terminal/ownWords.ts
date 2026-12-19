import { ApiError } from '../api'
import type { ReplyTarget } from './ReplyDialog'

// The person's own words into a row of Claude Code's prompt that takes
// them: a question's "Type something.", a permission's amend (Tab on Yes or
// No), a plan's "Tell Claude what to change" (plans/5-claude-own-words.md).
// Each step from the screen read just before it (the gateway checks that
// on the host); the rest of the prompt as it was all along; Enter only once
// the row shows the words exactly, on one line. Never Esc: on these
// prompts it says no.

type Screen = { text: string; digest: string; cut?: boolean; instance_id?: string }

// Thrown where the words may be in the row, not sent: the person looks in
// the terminal (nothing is tried again from here).
export class Filled extends Error {}
// Thrown where Enter may have gone: it may be answered.
export class MaybeSent extends Error {}
// Thrown before anything was typed: the screen is not as the step needs.
export class NotAsShown extends Error {}

export type OwnRow = {
  n: number // its number on the screen
  ready: (rest: string) => boolean // the row, before the words: as it is to be (a placeholder)
  keys: string[] // pressed with the cursor on it, to make it take words (Tab), or none
  clearKeys?: string[] // pressed with the cursor on it when a draft is already present (Ctrl+E / Ctrl+U)
  filled: (text: string) => string // the row, the words in it, as it then shows
  submit?: boolean // whether to press Enter after filling (default true; false for multi-select Submit flow)
  multi?: boolean // true only for multi-select checkbox rows (gates leading [✔]/[ ] stripping)
  allowTabToggle?: boolean // tolerate current tab ☐/☒ flip when clearing/filling a multi-select draft
}

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms))

function activeLines(text: string): string[] {
  return extractAskRegion(text) ?? text.replace(/\r/g, '').split('\n')
}

// The row the cursor is on: its number, and the rest of its line.
// Scoped to the active AskUserQuestion region when present so echoed "❯ N."
// lines in chat history above the dialog are never mistaken for the cursor.
export function cursorRow(text: string): { n: number; rest: string; line: string } | null {
  const lines = activeLines(text)
  for (let i = lines.length - 1; i >= 0; i--) {
    if ((SUBMIT_LINE.test(lines[i]) || CHAT_LINE.test(lines[i])) && lines[i].includes('❯')) return null
    const m = /^\s*❯\s*(\d+)\. (.*)$/.exec(lines[i])
    if (m) return { n: Number(m[1]), rest: m[2].replace(/\s+$/, ''), line: lines[i] }
  }
  return null
}

function isRowContLine(l: string): boolean {
  const t = l.trim()
  if (!t || l.includes('❯')) return false
  if (/^\s*(?:❯\s*)?\d{1,2}\. /.test(l) || SUBMIT_LINE.test(l) || CHAT_LINE.test(l)) return false
  if (isRule(l) || isLineRule(l) || isBoxLine(l) || isScrollHint(l) || isFoot(l) || SPINNER.test(l) || isBgFooter(l)) return false
  return /^(?:  |\t)/.test(l)
}

function readRowParts(text: string, n: number, requireCursor: boolean): { n: number; rest: string; parts: string[]; wrapped: boolean; cursor: boolean } | null {
  const lines = activeLines(text)
  const re = requireCursor ? new RegExp(`^\\s*(❯)\\s*${n}\\. (.*)$`) : new RegExp(`^\\s*(❯)?\\s*${n}\\. (.*)$`)
  let idx = -1
  let rest = ''
  let cursor = false
  for (let i = lines.length - 1; i >= 0; i--) {
    const m = re.exec(lines[i])
    if (m) {
      idx = i
      cursor = !!m[1]
      rest = m[2].replace(/\s+$/, '')
      break
    }
  }
  if (idx < 0) return null
  const parts = [rest.trim()]
  let wrapped = false
  for (let j = idx + 1; j < lines.length; j++) {
    if (!isRowContLine(lines[j]) || isWrappedFootStart(lines, j)) break
    parts.push(lines[j].trim())
    wrapped = true
  }
  return { n, rest, parts: parts.filter(Boolean), wrapped, cursor }
}

// Wrap-equivalent comparison of visual lines in a row: preserves every
// intra-line character verbatim, allowing 0 or 1 space ONLY at visual
// line-wrap seams so cursor-width reflow never causes false NotAsShown stops
// while any real character edit or mid-line space change still stops.
// Leading "[✔]"/"[ ]" checkbox prefixes are parsed ONLY for confirmed
// multi-select rows (multi=true) so single-select drafts starting with
// "[x] done" vs "[x]done" are compared verbatim.
export function wrapEquivParts(a: string[] | undefined, b: string[] | undefined, multi = false): boolean {
  if (!a || !b) return false
  const norm = (xs: string[]) => {
    const out = xs.map((s) => s.trim()).filter(Boolean)
    if (!out.length) return null
    let box = ''
    if (multi) {
      const m = /^(\[[ ✔✓xX]\])\s*(.*)$/.exec(out[0])
      if (m) {
        box = m[1]
        if (m[2]) out[0] = m[2]
        else out.shift()
      }
    }
    return { box, lines: out }
  }
  const na = norm(a)
  const nb = norm(b)
  if (!na || !nb || na.box !== nb.box) return false
  const la = na.lines
  const lb = nb.lines
  let ai = 0
  let ak = 0
  let bi = 0
  let bk = 0
  let aSeam = false
  let bSeam = false
  while (ai < la.length && bi < lb.length) {
    if (la[ai][ak] === lb[bi][bk]) {
      ak++
      bk++
      aSeam = false
      bSeam = false
    } else if (aSeam && lb[bi][bk] === ' ') {
      bk++
      aSeam = false
    } else if (bSeam && la[ai][ak] === ' ') {
      ak++
      bSeam = false
    } else {
      return false
    }
    if (ak >= la[ai].length) {
      ai++
      ak = 0
      aSeam = ai < la.length
    }
    if (bk >= lb[bi].length) {
      bi++
      bk = 0
      bSeam = bi < lb.length
    }
  }
  return ai === la.length && bi === lb.length
}

function stripOwnParts(parts: string[], multi = false): string[] {
  const out: string[] = []
  for (let i = 0; i < parts.length; i++) {
    let p = parts[i].replace(/\s+$/, '')
    if (i === 0 && multi) p = p.replace(/^\[[ ✔✓xX]\]\s*/, '')
    if (p) out.push(p)
  }
  return out
}

// Reports whether nextParts is a strictly shorter prefix of prevParts
// (allowing 0/1 space differences only at wrap seams between visual lines).
function isStrictShortenedParts(prevParts: string[], nextParts: string[], multi = false): boolean {
  const prev = stripOwnParts(prevParts, multi)
  const next = stripOwnParts(nextParts, multi)
  if (!prev.length || !next.length) return false
  const prevLen = prev.reduce((s, p) => s + p.length, 0)
  const nextLen = next.reduce((s, p) => s + p.length, 0)
  if (nextLen >= prevLen) return false
  let pi = 0
  let pk = 0
  let ni = 0
  let nk = 0
  while (ni < next.length) {
    if (nk >= next[ni].length) {
      ni++
      nk = 0
      continue
    }
    while (pi < prev.length && pk >= prev[pi].length) {
      pi++
      pk = 0
    }
    if (pi >= prev.length) return false
    if (next[ni][nk] === prev[pi][pk]) {
      nk++
      pk++
      continue
    }
    if (nk === 0 && ni > 0 && prev[pi][pk] === ' ') {
      pk++
      continue
    }
    if (pk === 0 && pi > 0 && next[ni][nk] === ' ') {
      nk++
      continue
    }
    return false
  }
  return true
}

// Verify wrapped screen rows against expected text: within each row every
// character must match verbatim; only at row wrap seams may 0 or 1 space
// separate adjacent parts.
export function wrappedPartsMatch(parts: string[], want: string): boolean {
  const clean = parts.map((p) => p.trim()).filter(Boolean)
  if (!clean.length) return false
  if (clean.length === 1) return clean[0] === want
  let pos = 0
  for (let i = 0; i < clean.length; i++) {
    const p = clean[i]
    if (i === 0) {
      if (!want.startsWith(p, 0)) return false
      pos = p.length
    } else if (want.startsWith(p, pos)) {
      pos += p.length
    } else if (want[pos] === ' ' && want.startsWith(p, pos + 1)) {
      pos += 1 + p.length
    } else {
      return false
    }
  }
  return pos === want.length
}

function cursorPos(text: string): { n: number; rest: string; kind: 'opt' | 'submit' | 'chat' } | null {
  const lines = activeLines(text)
  for (let i = lines.length - 1; i >= 0; i--) {
    if (CHAT_LINE.test(lines[i]) && lines[i].includes('❯')) {
      let hasSubmit = false
      for (let j = i - 1; j >= 0; j--) {
        if (!lines[j].trim() || isRule(lines[j])) continue
        if (SUBMIT_LINE.test(lines[j])) {
          hasSubmit = true
          continue
        }
        const m = OPT_LINE.exec(lines[j])
        if (m) return { n: Number(m[2]) + (hasSubmit ? 2 : 1), rest: '', kind: 'chat' }
      }
      return null
    }
    if (SUBMIT_LINE.test(lines[i]) && lines[i].includes('❯')) {
      for (let j = i - 1; j >= 0; j--) {
        const m = OPT_LINE.exec(lines[j])
        if (m) return { n: Number(m[2]) + 1, rest: '', kind: 'submit' }
        if (isRule(lines[j])) break
      }
      return null
    }
  }
  const cr = cursorRow(text)
  return cr ? { n: cr.n, rest: cr.rest, kind: 'opt' } : null
}

function stripRowAndCont(lines: string[], n: number): string[] {
  const row = new RegExp(`^\\s*❯?\\s*${n}\\. `)
  const out: string[] = []
  let skipping = false
  for (let i = 0; i < lines.length; i++) {
    const l = lines[i]
    if (row.test(l)) {
      skipping = true
      continue
    }
    if (skipping) {
      if (isRowContLine(l) && !isWrappedFootStart(lines, i)) continue
      skipping = false
    }
    out.push(l)
  }
  return out
}

// The prompt without row n, its cursor mark, nor its hints at the foot
// (they change as the row does): what must stay as it was. For an active
// AskUserQuestion dialog, only the question itself (tab bar, question, and
// options other than row n) is compared so background-task timers, spinners,
// status bars, Tips, and changing footer hints never cause false refusals.
// For other prompts (plan / permission amend), known footers, live spinners,
// blinking bullets, and bottom agent-list ages are normalized.
const HINT_SEG = /^(?:Enter to (?:select|confirm|submit)|(?:[↑↓←→/]+|Tab\/Arrow keys|Arrow keys) to (?:navigate|switch)|Tab to (?:switch questions|amend)|Space to toggle|n to add notes|Esc to cancel|shift\+tab to approve with this feedback|ctrl\+g to edit in Vim(?: (?:[~./\\]|[A-Za-z]:\\)\S.*)?)$/i
const NAV_HINT = /Enter to (?:select|confirm|submit)|to navigate|to switch|Space to toggle|Tab to switch questions/i
const SPINNER = /^[*·✢✳✶✻✽] (?:[A-Za-z0-9 -]*….*|Waiting for \d+ background (?:task|agent|shell)s?.*)$/
const AGENT_ROW = /^(?:[ \t]*❯[ \t]+|(?:  |\t)[ \t]*)(?:●|◯)[ \t]/
const AGENT_MAIN = /^(?:[ \t]*❯[ \t]+|(?:  |\t)[ \t]*)(?:●|◯)[ \t]+main[ \t]*$/
const AGENT_EXPLICIT_MARK = /^[ \t]*(?:❯[ \t]+(?:●|◯)|◯)[ \t]/
const AGENT_SWITCHER_HINT = /(?:↑\/?↓\s+to\s+select|enter\s+to\s+switch)/i

function isBottomAgentListRun(lines: string[], lo: number, hi: number): boolean {
  if (lo < 0 || hi >= lines.length || lo > hi) return false
  if (!AGENT_MAIN.test(lines[lo])) return false
  let hasExplicitMark = false
  for (let i = lo; i <= hi; i++) {
    if (AGENT_EXPLICIT_MARK.test(lines[i])) {
      hasExplicitMark = true
      break
    }
  }
  if (hasExplicitMark) return true
  for (let seen = 0, j = hi + 1; j < lines.length && seen < 2; j++) {
    if (!lines[j].trim()) continue
    seen++
    if (AGENT_SWITCHER_HINT.test(lines[j])) return true
  }
  return false
}

function bottomAgentListStart(lines: string[], hi: number): number {
  if (hi < 0 || hi >= lines.length || !AGENT_ROW.test(lines[hi])) return -1
  let lo = hi
  while (lo > 0 && !AGENT_MAIN.test(lines[lo]) && AGENT_ROW.test(lines[lo - 1])) lo--
  return isBottomAgentListRun(lines, lo, hi) ? lo : -1
}
const ROW_AGE = /[ \t]+\d+[hms][ \t]*$/
const PURE_RULE = /^[ \t]*[─━╌┄┈▔]{8,}[ \t]*$/
const HINT_RULE = /^[ \t]*(?:[─━╌┄┈▔]{2,}.*[─━╌┄┈▔]|[─━╌┄┈▔].*[─━╌┄┈▔]{2,})[ \t]*$/
const PURE_BOX_LINE = /^[ \t]*[│┃╭╮╰╯┌┐└┘├┤┣┫─━╌┄┈▔][ \t│┃╭╮╰╯┌┐└┘├┤┣┫─━╌┄┈▔]*$/
const FRAMED_TITLED_BOX = /^[ \t]*[╭┌╰└├┣][─━╌┄┈▔]+.*[─━╌┄┈▔]+[╮┐╯┘┤┫][ \t]*$/
const BOX_TOP_LINE = /^[ \t]*[╭┌][─━]{4,}[╮┐][ \t]*$/
const BOX_TOP_TITLED = /^[ \t]*[╭┌][─━]+.*[─━]+[╮┐][ \t]*$/
const SCROLL_HINT = /^[↑↓][ \t\u00a0]+[0-9]+[ \t\u00a0]+more[ \t\u00a0]+lines?$/i
const OVERLINE_PURE = /^ ?▔{8,}[ \t]*$/
const OVERLINE_BAR = /^ ?▔{2,}.*▔+[ \t]*$/
const OVERLINE_TAIL = /^ ?[^ \t].*[ \t]▔+[ \t]*$/
const SOLID_RULE = /^[ \t]*[─━]{8,}[ \t]*$/
const PROMPT_TOP = /^[ \t]*❯(?:[ \t]|$)/
const DIALOG_TITLE = /^[ \t]*[A-Z][A-Za-z0-9 ,-]{2,}\?[ \t]*$/
const MULTI_TAB = /^[ \t]*(?:←[ \t]+)?(?:☐|☒|☑)[ \t]+[^ \t].*[ \t]+(?:✔|✓)[ \t]+Submit(?:[ \t]+→)?[ \t]*$/
const LONE_TAB = /^[ \t]*(?:☐|☒)[ \t]+[^ \t]/
const NEW_MULTI_TAB = /^[ \t]*Ask[ \t]{2,}[^ \t].*[ \t]{2,}Submit[ \t]*$/
const NEW_LONE_TAB = /^[ \t]*Ask[ \t]+·[ \t]+[^ \t]/
const NEW_MULTI_TAB_START = /^[ \t]*Ask[ \t]{2,}[^ \t]/
const NEW_TAB_SUBMIT_END = /^[ \t]*(?:[^ \t].*[ \t]{2,})?Submit[ \t]*$/
const LEGACY_MULTI_TAB_START = /^[ \t]*(?:←[ \t]+)?(?:☐|☒|☑|✔|✓)[ \t]+[^ \t]/
const LEGACY_TAB_CONT = /^[ \t]*(?:☐|☒|☑|✔|✓)[ \t]+[^ \t]/
const LEGACY_TAB_SUBMIT_END = /^[ \t]*(?:(?:☐|☒|☑|✔|✓)[ \t]+[^ \t].*[ \t]+)?(?:✔|✓)[ \t]+Submit(?:[ \t]+→)?[ \t]*$/
const GUTTER_LINE = /^[ \t]*│/
const REVIEW_HD = /^[ \t]*Review your answers[ \t]*$/
const OPT_LINE = /^[ \t]*(?:[↑↓][ \t]*)?(❯)?(?:[ \t]*[↑↓])?[ \t]*(\d{1,2})\.[ \t]+(.*)$/
const SUBMIT_LINE = /^[ \t]*(?:❯[ \t]+)?(?:Submit|Next)[ \t]*$/
const CHAT_LINE = /^[ \t]*(?:❯[ \t]+)?(?:\d{1,2}\.[ \t]+)?Chat about this[ \t]*$/
const BG_MODE = /^[ \t]*(?:⏵|⏸|\? for shortcuts|Tip:[ \t])/
const BG_FOOTER = /\d+ background (?:task|agent|shell)s?|\d+ local agents?|↓ to manage|ctrl\+o to expand|ctrl\+t to hide/
const BG_STATUS = /│.*(?:Ctx |\$\d)|(?:Ctx |\$\d).*│/

const isRule = (l: string) => PURE_RULE.test(l) || (HINT_RULE.test(l) && !l.includes('❯') && !l.includes('✂'))
const isBoxLine = (l: string) => !l.includes('❯') && !l.includes('✂') && (PURE_BOX_LINE.test(l) || FRAMED_TITLED_BOX.test(l))
const isBoxTopLine = (l: string) => !l.includes('❯') && !l.includes('✂') && (BOX_TOP_LINE.test(l) || BOX_TOP_TITLED.test(l))
const isScrollHint = (l: string) => SCROLL_HINT.test(l.replace(/^[ \t\u00a0]*│[ \t\u00a0]?/, '').trim())
const isFoot = (l: string): boolean => {
  const t = l.trim()
  if (!t || t.includes('❯') || /^[·•]|[·•]$/.test(t)) return false
  if (/^ctrl\+g to edit in Vim(?: [·•] (?:[~./\\]|[A-Za-z]:\\)\S.*)?$/i.test(t)) return true
  const parts = t.split(/[·•]/).map((p) => p.trim()).filter(Boolean)
  return parts.length > 0 && parts.every((p) => HINT_SEG.test(p))
}
const isBgFooter = (l: string) => !l.includes('❯') && !OPT_LINE.test(l) && (BG_MODE.test(l) || BG_FOOTER.test(l) || BG_STATUS.test(l))

function isFootPartLine(l: string): boolean {
  const t = l.trim()
  if (!t || l.includes('❯') || OPT_LINE.test(l) || SUBMIT_LINE.test(l) || CHAT_LINE.test(l)) return false
  if (isRule(l) || isBoxLine(l) || isScrollHint(l) || SPINNER.test(l) || isBgFooter(l)) return false
  return true
}

function matchJoinedFoot(parts: string[]): string | null {
  if (!parts.length) return null
  if (parts.length === 1) return isFoot(parts[0]) ? parts[0] : null
  const sp = parts.join(' ')
  if (isFoot(sp)) return sp
  const tight = parts.join('')
  if (isFoot(tight)) return tight
  const seams = parts.length - 1
  if (seams <= 5) {
    const combos = 1 << seams
    for (let mask = 1; mask < combos - 1; mask++) {
      let s = parts[0]
      for (let i = 0; i < seams; i++) {
        s += ((mask >> i) & 1 ? ' ' : '') + parts[i + 1]
      }
      if (isFoot(s)) return s
    }
  }
  return null
}

// Match the longest wrapped key-hint block ending at index `end` (up to 6 lines).
function joinWrappedFootEnd(lines: string[], end: number): { start: number; text: string } | null {
  if (end < 0 || end >= lines.length || !isFootPartLine(lines[end])) return null
  let lo = end
  const minLo = Math.max(0, end - 5)
  while (lo > minLo && isFootPartLine(lines[lo - 1])) lo--
  for (let s = lo; s <= end; s++) {
    const parts: string[] = []
    for (let i = s; i <= end; i++) parts.push(lines[i].trim())
    const matched = matchJoinedFoot(parts)
    if (matched) return { start: s, text: matched }
  }
  return null
}

function isWrappedFootStart(lines: string[], start: number): boolean {
  if (start < 0 || start >= lines.length || !isFootPartLine(lines[start])) return false
  if (isFoot(lines[start])) return true
  const maxEnd = Math.min(lines.length - 1, start + 5)
  const parts = [lines[start].trim()]
  for (let e = start + 1; e <= maxEnd; e++) {
    if (!isFootPartLine(lines[e])) break
    parts.push(lines[e].trim())
    if (matchJoinedFoot(parts)) return true
  }
  return false
}

function stripWrappedFootLines(lines: string[]): string[] {
  const drop = new Array<boolean>(lines.length).fill(false)
  for (let k = lines.length - 1; k >= 0; ) {
    const hit = joinWrappedFootEnd(lines, k)
    if (hit) {
      for (let i = hit.start; i <= k; i++) drop[i] = true
      k = hit.start - 1
    } else {
      k--
    }
  }
  return lines.filter((_, i) => !drop[i])
}

function isWrappedTabContOK(s: string): boolean {
  if (!s.trim() || s.includes('❯') || GUTTER_LINE.test(s)) return false
  if (isRule(s) || isBoxLine(s) || isScrollHint(s) || OPT_LINE.test(s) || CHAT_LINE.test(s) || REVIEW_HD.test(s) || isFoot(s)) return false
  return true
}

function isNewMultiTabStart(s: string): boolean {
  if (!NEW_MULTI_TAB_START.test(s) || NEW_LONE_TAB.test(s) || NEW_MULTI_TAB.test(s)) return false
  const rest = s.trim().replace(/^Ask/, '').trim()
  return rest !== '' && !rest.startsWith('·')
}

function wrappedNewTabEnd(lines: string[], start: number, endLimit: number): number {
  if (start < 0 || start >= lines.length || !isNewMultiTabStart(lines[start])) return -1
  const lim = Math.min(endLimit, lines.length, start + 5)
  for (let k = start + 1; k < lim; k++) {
    if (!isWrappedTabContOK(lines[k])) return -1
    if (NEW_TAB_SUBMIT_END.test(lines[k])) return k
  }
  return -1
}

function wrappedLegacyTabEnd(lines: string[], start: number, endLimit: number): number {
  if (start < 0 || start >= lines.length || !LEGACY_MULTI_TAB_START.test(lines[start]) || MULTI_TAB.test(lines[start])) return -1
  const lim = Math.min(endLimit, lines.length, start + 5)
  for (let k = start + 1; k < lim; k++) {
    if (!isWrappedTabContOK(lines[k])) return -1
    if (LEGACY_TAB_SUBMIT_END.test(lines[k])) return k
    if (!LEGACY_TAB_CONT.test(lines[k])) return -1
  }
  return -1
}

function wrappedTabEnd(lines: string[], start: number, endLimit: number): number {
  const e = wrappedNewTabEnd(lines, start, endLimit)
  return e >= 0 ? e : wrappedLegacyTabEnd(lines, start, endLimit)
}

function isOverlineChrome(lines: string[], i: number): boolean {
  if (i < 0 || i >= lines.length) return false
  const s = lines[i]
  if (s.includes('❯') || s.startsWith('  ') || s.startsWith('\t') || OPT_LINE.test(s)) return false
  if (!OVERLINE_PURE.test(s) && !OVERLINE_BAR.test(s) && !OVERLINE_TAIL.test(s)) return false
  let blanks = 0
  for (let j = i + 1; j < lines.length; j++) {
    if (!lines[j].trim()) {
      blanks++
      if (blanks > 2) return false
      continue
    }
    const nxt = lines[j]
    return (
      SOLID_RULE.test(nxt) ||
      PROMPT_TOP.test(nxt) ||
      MULTI_TAB.test(nxt) ||
      LONE_TAB.test(nxt) ||
      NEW_MULTI_TAB.test(nxt) ||
      NEW_LONE_TAB.test(nxt) ||
      wrappedTabEnd(lines, j, lines.length) >= 0 ||
      REVIEW_HD.test(nxt) ||
      DIALOG_TITLE.test(nxt)
    )
  }
  return false
}

// Extract the [top..end] lines of an active Claude Code AskUserQuestion dialog
// at the bottom of the screen (matching Go's askDialogBounds); null otherwise.
export function extractAskRegion(text: string): string[] | null {
  const lines = text.replace(/\r/g, '').split('\n')
  let n = lines.length
  while (n > 0 && !lines[n - 1].trim()) n--
  if (n < 2) return null
  let k = n - 1
  let sawAskHint = false
  let sawChat = false
  let chatCursor = 0
  let chatLineIdx = -1
  while (k >= 0) {
    const l = lines[k]
    if (!l.trim()) {
      k--
      continue
    }
    if (AGENT_ROW.test(l)) {
      const lo = bottomAgentListStart(lines, k)
      if (lo >= 0) {
        k = lo - 1
        continue
      }
      break
    }
    const footHit = joinWrappedFootEnd(lines, k)
    if (footHit) {
      if (NAV_HINT.test(footHit.text)) sawAskHint = true
      k = footHit.start - 1
      continue
    }
    if (isRule(l) || isBoxLine(l) || isScrollHint(l)) {
      k--
      continue
    }
    if (CHAT_LINE.test(l)) {
      sawChat = true
      if (l.includes('❯')) {
        chatCursor++
        chatLineIdx = k
      }
      k--
      continue
    }
    if (SPINNER.test(l) || isBgFooter(l)) {
      k--
      continue
    }
    break
  }
  const end = k
  if (end < 1 || (!sawAskHint && !sawChat)) return null
  let submitCursor = 0
  let scanStart = end
  if (SUBMIT_LINE.test(lines[end])) {
    if (lines[end].includes('❯')) submitCursor = 1
    scanStart = end - 1
  }
  let optCount = 0
  let lastNum = 0
  let cursorCount = 0
  let firstOpt = -1
  let maxOptLine = -1
  let badOpt = false
  const limit = Math.max(0, scanStart - 80)
  let baseDigitCol = -1
  {
    let minPhys = -1
    let minLogical = -1
    let seenOpt = false
    for (let i = scanStart; i >= limit; i--) {
      const l = lines[i]
      if (!l.trim()) {
        if (seenOpt) break
        continue
      }
      if (isRule(l) || MULTI_TAB.test(l) || LONE_TAB.test(l) || NEW_MULTI_TAB.test(l) || NEW_LONE_TAB.test(l)) break
      const m = OPT_LINE.exec(l)
      if (m) {
        seenOpt = true
        const pos = l.indexOf(m[2] + '.')
        if (pos >= 0) {
          const prefix = l.slice(0, pos)
          const phys = prefix.length
          const logical = prefix.replace(/[↑↓] ?/, '').length
          if (minPhys < 0 || phys < minPhys) minPhys = phys
          if (minLogical < 0 || logical < minLogical) minLogical = logical
        }
      }
    }
    baseDigitCol = minPhys >= 0 ? Math.max(minLogical, minPhys - 1) : -1
  }
  for (let i = scanStart; i >= limit; i--) {
    const l = lines[i]
    if (isRule(l) || MULTI_TAB.test(l) || LONE_TAB.test(l) || NEW_MULTI_TAB.test(l) || NEW_LONE_TAB.test(l)) break
    const m = OPT_LINE.exec(l)
    if (m) {
      const dCol = l.indexOf(m[2] + '.')
      if (!m[1] && baseDigitCol >= 0 && dCol >= baseDigitCol + 2) continue
      const num = Number(m[2])
      if (optCount === 0) {
        lastNum = num
        maxOptLine = i
        if (baseDigitCol < 0 && dCol >= 0) baseDigitCol = dCol
      } else if (num !== lastNum - 1) {
        badOpt = true
        break
      } else {
        lastNum = num
      }
      optCount++
      if (m[1]) cursorCount++
      firstOpt = i
      if (num === 1) break
    } else if (l.includes('❯')) {
      badOpt = true
      break
    }
  }
  if (!badOpt && maxOptLine >= 0) {
    let seenBlank = false
    for (let m = maxOptLine + 1; m <= end; m++) {
      if (SUBMIT_LINE.test(lines[m])) continue
      if (!lines[m].trim()) {
        seenBlank = true
        continue
      }
      if (seenBlank && !lines[m].startsWith('  ') && !lines[m].startsWith('\t')) {
        badOpt = true
        break
      }
    }
  }
  if (badOpt || optCount < 2 || lastNum !== 1 || cursorCount + submitCursor + chatCursor !== 1 || firstOpt <= 0) return null
  const sliceEnd = chatCursor === 1 && chatLineIdx > end ? chatLineIdx : end
  const tabLimit = Math.max(0, firstOpt - 60)
  let firstNonBlank = -1
  let nonBlankCount = 0
  let hitRule = false
  for (let j = firstOpt - 1; j >= tabLimit; j--) {
    const l = lines[j]
    if (isRule(l) || isBoxTopLine(l) || isOverlineChrome(lines, j)) {
      hitRule = true
      break
    }
    if (l.includes('❯')) return null
    if (l.trim() && !isScrollHint(l) && !isBoxLine(l)) {
      firstNonBlank = j
      nonBlankCount++
    }
  }
  if ((hitRule || tabLimit === 0) && firstNonBlank >= 0 && nonBlankCount >= 2) {
    if (
      MULTI_TAB.test(lines[firstNonBlank]) ||
      LONE_TAB.test(lines[firstNonBlank]) ||
      NEW_MULTI_TAB.test(lines[firstNonBlank]) ||
      NEW_LONE_TAB.test(lines[firstNonBlank])
    ) {
      return lines.slice(firstNonBlank, sliceEnd + 1)
    }
    const endIdx = wrappedTabEnd(lines, firstNonBlank, firstOpt)
    if (endIdx >= 0) {
      for (let j = endIdx + 1; j < firstOpt; j++) {
        const l = lines[j]
        if (l.trim() && !isScrollHint(l) && !isBoxLine(l)) {
          return lines.slice(firstNonBlank, sliceEnd + 1)
        }
      }
    }
  }
  return null
}

function stripBottomAgentAges(lines: string[]): string[] {
  const out = [...lines]
  let n = out.length
  while (n > 0 && !out[n - 1].trim()) n--
  let i = n
  let hasMain = false
  while (i > 0 && AGENT_ROW.test(out[i - 1])) {
    i--
    if (AGENT_MAIN.test(out[i])) hasMain = true
  }
  if (hasMain) {
    for (let k = i; k < n; k++) {
      while (ROW_AGE.test(out[k])) out[k] = out[k].replace(ROW_AGE, '')
    }
  }
  return out
}

export function frame(text: string, n: number): string {
  const region = extractAskRegion(text)
  if (region) {
    let end = region.length
    while (end > 0 && (!region[end - 1].trim() || CHAT_LINE.test(region[end - 1]) || isRule(region[end - 1]))) {
      end--
    }
    return stripRowAndCont(region.slice(0, end), n)
      .map((l) => l.replace('❯', ' ').replace(/\s+$/, ''))
      .join('\n')
      .trim()
  }
  const lines = stripWrappedFootLines(stripBottomAgentAges(text.replace(/\r/g, '').split('\n')))
  return stripRowAndCont(lines, n)
    .filter((l) => !isFoot(l) && !SPINNER.test(l))
    // (Its tool's bullet blinks while it waits; a rule may carry a hint that
    // changes as it waits, "◐ medium · /effort", "tmux detected · …": a rule.)
    .map((l) => (isLineRule(l) ? '—' : l.replace('❯', ' ').replace(/^([ \t]*)[●⏺]/, '$1 ').replace(/\s+$/, '')))
    .join('\n')
    .trim()
}

// The row whole on its line: what comes under it is no more of it — another
// choice, a rule, a blank line, a Submit/Next row, or a hint at the foot.
// (Claude Code wraps a long row itself, its words going on under it: then the
// row is not all there, nor sent — review513.)
export function wholeRow(text: string, n: number): boolean {
  const lines = activeLines(text)
  const re = new RegExp(`^\\s*❯\\s*${n}\\. `)
  let i = -1
  for (let k = lines.length - 1; k >= 0; k--) {
    if (re.test(lines[k])) {
      i = k
      break
    }
  }
  if (i < 0) return false
  const next = lines[i + 1] ?? ''
  return !next.trim() || /^\s*(❯\s*)?\d+\. /.test(next) || SUBMIT_LINE.test(next) || isLineRule(next) || isFoot(next) || isWrappedFootStart(lines, i + 1) || CHAT_LINE.test(next)
}

const isLineRule = (l: string) => !l.includes('❯') && !l.includes('✂') && HINT_RULE.test(l)

const retryableRefusal = (e: unknown) =>
  e instanceof ApiError && !unknownResult(e) && (e.code === 'screen_changed' || e.status === 429)

// A key's or text's answer, then the screen read again till done says it shows what it was to (3.5 s at most).
async function after(target: ReplyTarget, done: (s: Screen) => boolean, abort?: (s: Screen) => boolean): Promise<Screen | null> {
  const until = Date.now() + 3500
  for (let i = 0; Date.now() < until; i++) {
    await sleep(i === 0 ? 150 : 250)
    const s = await target.screen()
    if (!s.cut && done(s)) return s
    if (abort?.(s)) return null
  }
  return null
}

const unknownResult = (e: unknown) => e instanceof ApiError && e.status === 409 && e.code === 'corrald_unknown_result'
const refusal = (e: unknown) => e instanceof ApiError && !unknownResult(e) && [409, 429].includes(e.status)

// A refusal after arrow keys of the same answer went through: the same refusal,
// with how many moved the cursor (nothing was chosen by them, so the question
// can still be answered). Once a key opened the row for typing (Tab), the prompt
// is not as it was: to be finished in the terminal. Keys the host says it sent of
// a stopped batch are counted with them.
export function afterMoves(e: unknown, moved: number, opened = false): unknown {
  if (!moved || !(e instanceof ApiError) || unknownResult(e)) return e
  if (e.code !== 'partial_sent' && !opened) return new ApiError(e.status, e.code, e.message, { ...e.extra, moved })
  if (e.code !== 'partial_sent') {
    const detail = ['check_failed', 'agent_changed', 'pane_moved'].includes(e.code) ? { detail: e.code } : {}
    return new ApiError(409, 'partial_sent', e.message, { ...e.extra, keys_sent: moved, stage: 'before_key', ...detail })
  }
  const n = typeof e.extra?.keys_sent === 'number' ? e.extra.keys_sent : 1
  return new ApiError(e.status, e.code, e.message, { ...e.extra, keys_sent: moved + n })
}

// (Claude Code blinks its tool's bullet while it waits: a screen read is
// often not the one a moment later, and the press is refused (nothing
// pressed). Read again and tried again — a few times — where the prompt is
// still the one, as the press needs it (pre).)
async function tries(target: ReplyTarget, from: Screen, pre: (s: Screen) => boolean, act: (s: Screen) => Promise<unknown>): Promise<void> {
  // (A screen cut short is not the prompt known: not tried on.)
  let s = from
  for (let i = 0; ; i++) {
    // (Before each try, the first too: the prompt as it is to be, the card
    // still the person's — review515.)
    if (!pre(s)) throw new NotAsShown()
    try {
      await act(s)
      return
    } catch (e) {
      if (!retryableRefusal(e) || i >= 3) throw e
    }
    s = await target.screen()
    if (s.cut || !pre(s)) throw new NotAsShown()
  }
}

async function press(
  target: ReplyTarget,
  from: Screen,
  keys: string[],
  done: (s: Screen) => boolean,
  fail: () => Error,
  pre: (s: Screen) => boolean,
  pin?: string,
): Promise<Screen> {
  try {
    await tries(target, from, pre, (s) => target.reply({ digest: s.digest, ...(pin ? { instance_id: pin } : {}), keys }))
  } catch (e) {
    if (unknownResult(e)) throw e
    if (e instanceof ApiError && e.code !== 'screen_changed' && refusal(e)) throw e
    if (e instanceof NotAsShown || refusal(e)) throw new NotAsShown()
    throw fail()
  }
  const s = await after(target, done, pin ? (x) => !!x.instance_id && x.instance_id !== pin : undefined).catch(() => null)
  if (!s) throw fail()
  return s
}

// The words into row r, then Enter (unless r.submit === false); now: the screen the person saw.
// alive: the card still shown, its page in front, the same agent's — else
// nothing more is done (review513: one gone to another agent, or left, went
// on typing and pressing Enter).
export async function ownWords(target0: ReplyTarget, now: Screen, r: OwnRow, text: string, alive: () => boolean = () => true): Promise<Screen> {
  // (Its keys not sent again past a countdown (steadyReply.ts): its frames,
  // the row taken out, cannot tell the prompt's countdown from a command's
  // words that read so — review586; a prompt that counts down refused here
  // as before, nothing typed.)
  const target: ReplyTarget = { ...target0, reply: (b) => target0.reply({ ...b, once: true }) }
  if (!target.fill || now.cut) throw new NotAsShown()
  const pin = now.instance_id
  const sameInst = (x: Screen) => !pin || x.instance_id === pin
  const normFrame = (t: string) => {
    const f = frame(t, r.n)
    return r.allowTabToggle ? f.replace(/[☐☒☑]/g, '☐').replace(/[ \t]+[✔✓](?=[ \t]{2,}|$)/gm, '') : f
  }
  const base = normFrame(now.text)
  const baseRow = readRowParts(now.text, r.n, false)
  if (!baseRow) throw new NotAsShown()
  // (A screen cut short — more of it than the gateway keeps — cannot be told
  // the same: what changed may be in the part cut off; refused at each read — review513.)
  const isMulti = !!r.multi
  const same = (x: Screen) => sameInst(x) && normFrame(x.text) === base && alive()
  const sameInitialRow = (x: Screen) => wrapEquivParts(readRowParts(x.text, r.n, false)?.parts, baseRow.parts, isMulti)
  // (From the screen as it is now — the one shown was read a while ago, as
  // the words were being written — where it is still the prompt shown.)
  let s: Screen
  try {
    s = await target.screen()
  } catch {
    throw new NotAsShown()
  }
  if (!same(s) || s.cut || !sameInitialRow(s) || !alive()) throw new NotAsShown()
  // (The cursor to it: by ↑↓, four at most a step, each read again.)
  let navSent = 0
  for (let guard = 0; guard < 4; guard++) {
    const at = cursorPos(s.text)
    if (!at || !same(s) || !sameInitialRow(s)) throw new NotAsShown()
    if (at.kind === 'opt' && at.n === r.n) break
    const d = r.n - at.n
    const keys = Array(Math.min(4, Math.abs(d))).fill(d > 0 ? 'down' : 'up')
    const want = at.n + (d > 0 ? keys.length : -keys.length)
    const from = at.n
    const fromKind = at.kind
    try {
      s = await press(
        target,
        s,
        keys,
        (x) => same(x) && sameInitialRow(x) && cursorPos(x.text)?.n === want && cursorPos(x.text)?.kind === 'opt',
        () => new NotAsShown(),
        (x) => same(x) && sameInitialRow(x) && cursorPos(x.text)?.n === from && cursorPos(x.text)?.kind === fromKind,
        pin,
      )
      navSent += keys.length
    } catch (e) {
      throw afterMoves(e, navSent)
    }
  }
  let at = cursorRow(s.text)
  if (!at || at.n !== r.n || !same(s) || !sameInitialRow(s)) throw new NotAsShown()
  if (r.keys.length) {
    const was = at.rest
    try {
      s = await press(
        target,
        s,
        r.keys,
        (x) => same(x) && cursorRow(x.text)?.n === r.n && r.ready(cursorRow(x.text)!.rest),
        () => new NotAsShown(),
        (x) => same(x) && sameInitialRow(x) && cursorRow(x.text)?.n === r.n && cursorRow(x.text)!.rest === was,
        pin,
      )
      navSent += r.keys.length
    } catch (e) {
      throw afterMoves(e, navSent)
    }
    at = cursorRow(s.text)
    if (!at || at.n !== r.n || !same(s)) throw new NotAsShown()
  }
  // If an unsent draft already sits in the row, verify it STILL matches the
  // user's clicked snapshot before clearing so newer terminal edits are never
  // overwritten. Real Claude Code clears only the visual line before the caret
  // on Ctrl+U (and legacy 2.1.33x returns the caret to the middle of line 1),
  // so send at most ONE Ctrl+U per request (['ctrl+e', 'ctrl+u'] on round 0,
  // then ['ctrl+u'] on subsequent rounds), re-reading and verifying strict
  // prefix shortening after every single Ctrl+U up to 40 rounds.
  let touched = false
  if (r.clearKeys?.length && (!r.ready(at.rest) || !wholeRow(s.text, r.n))) {
    let expectedParts = baseRow.parts
    const MAX_CLEAR_ROUNDS = 40
    for (let round = 0; round < MAX_CLEAR_ROUNDS; round++) {
      const curRow = readRowParts(s.text, r.n, true)
      at = cursorRow(s.text)
      if (!at || at.n !== r.n || !curRow || !same(s)) throw round === 0 ? new NotAsShown() : new Filled()
      if (r.ready(at.rest) && wholeRow(s.text, r.n)) break
      if (!wrapEquivParts(curRow.parts, expectedParts, isMulti)) throw round === 0 ? new NotAsShown() : new Filled()
      if (round === 0) expectedParts = curRow.parts
      const clearBatch = round === 0 ? ['ctrl+e', 'ctrl+u'] : ['ctrl+u']
      try {
        s = await press(
          target,
          s,
          clearBatch,
          (x) => {
            if (!same(x)) return false
            const cx = cursorRow(x.text)
            if (!cx || cx.n !== r.n) return false
            if (r.ready(cx.rest) && wholeRow(x.text, r.n)) return true
            const rx = readRowParts(x.text, r.n, true)
            return !!rx && isStrictShortenedParts(expectedParts, rx.parts, isMulti)
          },
          () => new Filled(),
          (x) => same(x) && cursorRow(x.text)?.n === r.n && wrapEquivParts(readRowParts(x.text, r.n, true)?.parts, expectedParts, isMulti),
          pin,
        )
      } catch (e) {
        if (touched && (e instanceof NotAsShown || refusal(e))) throw new Filled()
        throw afterMoves(e, navSent, r.keys.length > 0)
      }
      touched = true
      at = cursorRow(s.text)
      if (!at || at.n !== r.n || !same(s)) throw new Filled()
      if (r.ready(at.rest) && wholeRow(s.text, r.n)) break
      const nextRow = readRowParts(s.text, r.n, true)
      if (!nextRow || !isStrictShortenedParts(expectedParts, nextRow.parts, isMulti)) throw new Filled()
      expectedParts = nextRow.parts
    }
    at = cursorRow(s.text)
    if (!at || at.n !== r.n || !r.ready(at.rest) || !wholeRow(s.text, r.n) || !same(s)) throw new Filled()
    if (!text.trim() && r.submit === false) return s
  }
  if (!at || at.n !== r.n || !r.ready(at.rest) || !same(s)) throw touched ? new Filled() : new NotAsShown()
  if (!text.trim() && r.submit === false) return s
  // (The words: pasted, no Enter.)
  const fill = target.fill
  try {
    await tries(
      target,
      s,
      (x) => same(x) && cursorRow(x.text)?.n === r.n && r.ready(cursorRow(x.text)!.rest) && wholeRow(x.text, r.n),
      (x) => fill({ digest: x.digest, text, ...(pin ? { instance_id: pin } : {}) }),
    )
  } catch (e) {
    if (unknownResult(e)) throw e
    if (touched) throw new Filled()
    if (e instanceof ApiError && (e.code === 'text_invalid' || e.code === 'text_too_long')) throw e
    if (e instanceof ApiError && e.code !== 'screen_changed' && refusal(e)) throw afterMoves(e, navSent, r.keys.length > 0)
    if (e instanceof NotAsShown || refusal(e)) throw new NotAsShown() // (refused before anything was typed)
    throw new Filled()
  }
  const want = r.filled(text).replace(/\s+$/, '')
  // (The words in the row, all of them — single-line, or wrapped across lines
  // whose parts match want verbatim allowing only 0/1 space at wrap seams —
  // and the rest as it was: checked again before each try of Enter too.)
  const rowOK = (x: Screen) => {
    if (!sameInst(x) || normFrame(x.text) !== base) return false
    const cf = readRowParts(x.text, r.n, true)
    if (!cf || cf.n !== r.n) return false
    if (!cf.wrapped) return cf.rest === want && wholeRow(x.text, r.n)
    return wrappedPartsMatch(cf.parts, want) && cf.rest.length < want.length
  }
  const shows = (x: Screen) => rowOK(x) && alive()
  const got = await after(target, shows, pin ? (x) => !!x.instance_id && x.instance_id !== pin : undefined).catch(() => null)
  if (!got) throw new Filled()
  if (r.submit === false) return got
  try {
    await tries(target, got, shows, (x) => target.reply({ digest: x.digest, ...(pin ? { instance_id: pin } : {}), keys: ['enter'] }))
  } catch (e) {
    if (unknownResult(e)) throw e
    if (e instanceof NotAsShown || refusal(e)) throw new Filled() // (the words there; Enter not pressed)
    throw new MaybeSent()
  }
  // (Gone, the row as it was no longer: what Enter did. The card no longer
  // the person's meanwhile says nothing of that: not known — review515.)
  const done = await after(target, (x) => {
    if (!alive()) throw new MaybeSent()
    return !rowOK(x)
  }).catch(() => null)
  if (!done) throw new MaybeSent()
  return done
}

// The rows of Claude Code 2.1.312+ (as tried: ccprobe5–8.py and .brief/caps).
export const questionOwn = (n: number, opts?: { multi?: boolean; submit?: boolean }): OwnRow =>
  opts?.multi
    ? {
        n,
        ready: (r) => /^\[ \]\s+Type something(?:\s+else)?\.?$/i.test(r),
        keys: [],
        clearKeys: ['ctrl+e', 'ctrl+u'],
        filled: (t) => '[✔] ' + t,
        submit: opts.submit ?? false,
        multi: true,
        allowTabToggle: true,
      }
    : {
        n,
        ready: (r) => /^Type something(?:\s+else)?\.?$/i.test(r),
        keys: [],
        clearKeys: ['ctrl+e', 'ctrl+u'],
        filled: (t) => t,
        submit: opts?.submit ?? true,
        multi: false,
      }
export const permissionAmend = (n: number, yes: boolean): OwnRow => ({
  n,
  ready: (r) => r === (yes ? 'Yes, and tell Claude what to do next' : 'No, and tell Claude what to do differently'),
  keys: ['tab'],
  filled: (t) => (yes ? 'Yes, ' : 'No, ') + t,
})
export const planChange = (n: number): OwnRow => ({ n, ready: (r) => r === 'Tell Claude what to change', keys: [], filled: (t) => t })

// A text the gateway takes (fillOK): one line, not blank, no control nor separator, 1000 characters at most.
export const ownOK = (t: string) => !!t.trim() && [...t].length <= 1000 && !OWN_BAD.test(t)
const OWN_BAD = new RegExp('[\\u0000-\\u001f\\u007f-\\u009f\\u2028\\u2029]')
