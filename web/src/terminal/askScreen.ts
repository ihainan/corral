// What Claude Code's own dialogs show on its screen, read as they are drawn
// (2.1.312): a question of AskUserQuestion's (one of several, with tabs; with
// previews beside; ticks for a choice of many), the page that reviews the
// answers before they go, a plan put to the person. Read only to be checked
// against what its log says it asked, and where each key would go; anything
// not drawn as known is 'unknown' (the screen itself is shown then).

import {
  checkDecorativeTail,
  hasEarlierCursorMenu,
  isAskKeyHintLine,
  isBlankLine,
  isBoxBotLine,
  isBoxLine,
  isBoxTopLine,
  isPreviewCutLine,
  isRuleLine,
  isScrollHint,
  isStatusFooterLine,
  isUnindentedSolidPureRule,
  stripBar,
} from './screenDecor'
import { displayWidth, wrapWidth } from './wrapWidth'

export interface ScreenOption {
  n: number // its number, the key that moves to it (or picks it)
  label: string
  cursor: boolean // the one the cursor is on (❯)
  cut?: boolean // (previews beside) its words ran to its column's edge: more of it may be on the next line
  under?: string // (previews beside) what its column has under it, to the next choice: the rest of a long label
  ticked?: boolean // (a choice of many) [✔]
  desc?: string // (nothing beside) the lines drawn under it, indented: its description
  rows?: string[] // the option's individual screen rows, label row first, trimmed
  rowIndents?: number[] // display-column indent of each row in rows
}

export type AskScreen =
  | {
      kind: 'question'
      tabs: { label: string; answered: boolean }[] // (none for a lone question, or when scrolled off)
      header?: string // single visible tab label when tabs.length === 0 ("Ask · <Header>", "☐ <Header>", "← ☐ <Header> →")
      arrowTab?: boolean // true when header came from a single-tab arrow bar ("← ☐ <Header> →")
      activeTab?: number // 0-based active tab index when ANSI styling highlights one (tabs.length for Submit)
      tabWrapped?: boolean // true when a multi-question tab bar wrapped across multiple lines
      question: string
      questionRows?: string[] // individual non-empty screen rows of the question (gutter stripped, trimmed)
      questionScreenRows?: string[] // raw screen rows of the question (gutter and margin kept)
      screenCols?: number // terminal width measured from visible horizontal rules, 0 if unknown
      options: ScreenOption[] // its choices (visible window when partial), then "Type something" (own: its number)
      own?: number
      ownDraft?: string // non-empty draft already typed into the own-answer row (wrapped lines rejoined)
      tailDraft?: string // candidate draft text on the last row when screen alone cannot confirm own (used with log)
      multi: boolean // ticks
      beside: boolean // previews beside: a number only moves the cursor
      submit?: { cursor: boolean; label?: string } // (a choice of many) the line that goes on ("Submit" or "Next")
      chat?: { cursor: boolean; n?: number } // legacy "4. Chat about this" row when cursor sits on it (after own)
      newLayout?: boolean // true for Claude Code 2.1.340+ Ask · <Header> / Ask <tabs> layout
      partial?: boolean // header/question or some choices scrolled off (matched against the log only)
    }
  | { kind: 'review'; answers: { question: string; answer: string }[]; incomplete: boolean; compact?: boolean; options: ScreenOption[] }
  | { kind: 'plan'; options: ScreenOption[] }
  | { kind: 'unknown' }

const optionLine = /^\s*(?:[↑↓]\s*)?(❯)?(?:\s*[↑↓])?\s*(\d{1,2})\.\s+(?:\[( |✔)\]\s+)?(.*?)\s*$/
const optionHeadRe = /^\s*(?:[↑↓]\s*)?(?:❯)?(?:\s*[↑↓])?\s*\d{1,2}\.\s+(?:\[(?: |✔)\]\s+)?/
const scrolledOptLine = /^\s*(?:[↑↓]\s*(?:[❯›]\s*)?|[❯›]\s*[↑↓]\s*)\d{1,2}\.\s+/
const chatLine = /^\s*(❯\s*)?(?:(\d{1,2})\.\s+)?Chat about this\s*$/i
const multiTabLine = /^\s*←\s+(?:[☐☒☑]\s+\S.*?\s+)+[✔✓]\s+Submit(?:\s+→)?\s*$/
const submitTabLine = /^\s*(?:←\s+)?(?:[☐☒]\s+\S.*?\s*)+[✔✓]\s+Submit(?:\s+→)?\s*$/
const arrowTabLine = /^[ \t]*←[ \t]+[☐☒☑✔✓][ \t]+\S.*→[ \t]*$/
const loneTabLine = /^\s*[☐☒]\s+\S.*$/
const newMultiTabLine = /^[ \t]*Ask[ \t]{2,}\S.*?[ \t]{2,}Submit[ \t]*$/
const newLoneTabLine = /^[ \t]*Ask[ \t]+·[ \t]+\S.*$/
const newMultiTabStartLine = /^[ \t]*Ask[ \t]{2,}\S/
const newTabSubmitEndLine = /^[ \t]*(?:\S.*?[ \t]{2,})?Submit[ \t]*$/
const legacyMultiTabStartLine = /^[ \t]*(?:←[ \t]+)?(?:☐|☒|☑|✔|✓)[ \t]+\S/
const legacyTabContLine = /^[ \t]*(?:☐|☒|☑|✔|✓)[ \t]+\S/
const legacyTabSubmitEndLine = /^[ \t]*(?:(?:☐|☒|☑|✔|✓)[ \t]+\S.*?[ \t]+)?(?:✔|✓)[ \t]+Submit(?:[ \t]+→)?[ \t]*$/
const reviewHeadLine = /^\s*Review your answers\s*$/
const maxWrappedTabLines = 5
const ansiCsiRe = /\x1b\[[0-9;?]*[ -/]*[@-~]/g

interface TabBarMatch {
  start: number
  end: number
  tabs: { label: string; answered: boolean }[]
  isNewMulti: boolean
  isMulti: boolean
  wrapped: boolean
  arrow?: boolean
}

function isWrappedTabContLine(l: string): boolean {
  if (isBlankLine(l) || l.includes('❯') || /^\s*│/.test(l)) return false
  if (isRuleLine(l) || isBoxLine(l) || isScrollHint(l)) return false
  if (optionLine.test(besideAt(l)) || chatLine.test(l) || reviewHeadLine.test(l) || isAskKeyHintLine(l)) return false
  return true
}

function parseNewTabSegment(s: string): { label: string; answered: boolean }[] | null {
  const t = s.trim()
  if (!t) return []
  const parts = t.split(/[ \t]{2,}/)
  const out: { label: string; answered: boolean }[] = []
  for (const part of parts) {
    const tab = stripTrailingTabCheck(part)
    if (!tab.label || tab.label === '✔' || tab.label === '✓' || [...tab.label].length > 48) return null
    out.push(tab)
  }
  return out.length > 0 ? out : null
}

// Parse a single-line or multi-line wrapped AskUserQuestion tab bar starting at
// lines[start] (matching internal/convo/prompt_semantic.go parseAskTabBarBlock).
function parseTabBarBlock(lines: string[], start: number, endLimit = lines.length): TabBarMatch | null {
  if (start < 0 || start >= endLimit) return null
  const first = lines[start]

  // (1) Complete single-line tab bars first so a complete bar never consumes
  // a following question line (e.g. one starting with "Submit").
  if (newMultiTabLine.test(first)) {
    const tabs = parseTabs(first)
    if (tabs.length > 0) return { start, end: start, tabs, isNewMulti: true, isMulti: true, wrapped: false }
  }
  if (newLoneTabLine.test(first)) {
    const tabs = parseTabs(first)
    if (tabs.length > 0) return { start, end: start, tabs, isNewMulti: false, isMulti: false, wrapped: false }
  }
  if (multiTabLine.test(first) || submitTabLine.test(first)) {
    const tabs = parseTabs(first)
    if (tabs.length > 0) return { start, end: start, tabs, isNewMulti: false, isMulti: true, wrapped: false }
  }
  if (arrowTabLine.test(first)) {
    const tabs = parseTabs(first)
    if (tabs.length > 0) return { start, end: start, tabs, isNewMulti: false, isMulti: tabs.length > 1, wrapped: false, arrow: true }
  }

  // (2) Wrapped 2.1.340+ multi-question tab bar ("Ask  <tabs>" + continuation
  // lines ending with "Submit" or "<tabs>  Submit").
  if (newMultiTabStartLine.test(first) && !newLoneTabLine.test(first)) {
    const restFirst = first.trim().replace(/^Ask/, '').trim()
    if (restFirst && !restFirst.startsWith('·')) {
      const headTabs = parseNewTabSegment(restFirst)
      if (headTabs && headTabs.length > 0) {
        const collected = [...headTabs]
        const lim = Math.min(endLimit, start + maxWrappedTabLines)
        for (let k = start + 1; k < lim; k++) {
          if (!isWrappedTabContLine(lines[k])) break
          const cand = lines[k]
          if (newTabSubmitEndLine.test(cand)) {
            const t = cand.trim()
            const tail = t === 'Submit' ? '' : t.replace(/[ \t]{2,}Submit$/, '').trim()
            const tailTabs = parseNewTabSegment(tail)
            if (tailTabs !== null) {
              collected.push(...tailTabs)
              if (collected.length >= 2) {
                return { start, end: k, tabs: collected, isNewMulti: true, isMulti: true, wrapped: true }
              }
            }
            break
          }
          const midTabs = parseNewTabSegment(cand)
          if (!midTabs || midTabs.length === 0) break
          collected.push(...midTabs)
        }
      }
    }
  }

  // (3) Wrapped legacy multi-question tab bar ("[← ]☐/☒/☑ <tabs>" + icon-prefixed
  // continuation lines ending with "[<icon tabs> ]✔ Submit [→]").
  if (legacyMultiTabStartLine.test(first)) {
    const parts = [first.trim()]
    const lim = Math.min(endLimit, start + maxWrappedTabLines)
    for (let k = start + 1; k < lim; k++) {
      if (!isWrappedTabContLine(lines[k])) break
      const cand = lines[k]
      if (legacyTabSubmitEndLine.test(cand)) {
        const joined = [...parts, cand.trim()].join('  ')
        const tabs = parseTabs(joined)
        if (tabs.length >= 2) {
          return { start, end: k, tabs, isNewMulti: false, isMulti: true, wrapped: true }
        }
        break
      }
      if (!legacyTabContLine.test(cand)) break
      parts.push(cand.trim())
    }
  }

  // (4) Legacy single-question lone tab bar ("☐ <Header>").
  if (loneTabLine.test(first)) {
    const tabs = parseTabs(first)
    if (tabs.length > 0) return { start, end: start, tabs, isNewMulti: false, isMulti: false, wrapped: false }
  }
  return null
}

function hasTabBar(lines: string[]): boolean {
  for (let i = 0; i < lines.length; i++) {
    if (parseTabBarBlock(lines, i, lines.length)) return true
  }
  return false
}

// The dialog's own tab bar, above the hint. Claude Code draws a rule right
// over it, a lone question's "☐ Header" too (seen on 2.1.312 and 2.1.330),
// and a question's words may have tab-like lines ("☐ Billing page", even
// "☐ Billing  ✔ Submit", a choice's description "←  ☐ A  ✔ Submit  →"): so
// the latest tab line under a rule — unless that one's dialog ended (a rule,
// a review page, a line all key hints) before a later whole bar of several,
// "←  ☐ A  ☐ B  ✔ Submit  →": then that bar, a newer dialog's. With no tab
// line under a rule (the screen cut above it), the latest such whole bar,
// unless a dialog ends between it and the latest tab line (those, or a
// choice): then that line, an earlier dialog's bar above it (review E, F, G,
// H; 11-24).
function findTabBar(lines: string[], hint: number): TabBarMatch | null {
  const ruled = (i: number) => {
    for (let j = i - 1; j >= 0; j--) if (!isBlankLine(lines[j])) return isRuleLine(lines[j]) || isBoxTopLine(lines[j])
    return false
  }
  const endsBetween = (aEnd: number, bStart: number, choices: boolean) =>
    lines
      .slice(aEnd + 1, bStart)
      .some((l) => isRuleLine(l) || isBoxTopLine(l) || reviewHeadLine.test(l) || isAskKeyHintLine(l) || (choices && optionLine.test(besideAt(l))))
  const bars: TabBarMatch[] = []
  for (let i = 0; i < hint; i++) {
    const m = parseTabBarBlock(lines, i, hint)
    if (m) {
      bars.push(m)
      i = m.end
    }
  }
  const latest = (ok: (b: TabBarMatch) => boolean): TabBarMatch | null => {
    for (let k = bars.length - 1; k >= 0; k--) if (ok(bars[k])) return bars[k]
    return null
  }
  const under = latest((b) => ruled(b.start))
  const bar = latest((b) => b.isMulti && (multiTabLine.test(lines[b.start]) || b.isNewMulti || b.wrapped))
  if (under) return bar && bar.start > under.end && endsBetween(under.end, bar.start, false) ? bar : under
  const top = bars.at(-1) ?? null
  if (!bar || !top || bar.start === top.start) return top
  return endsBetween(bar.end, top.start, true) ? top : bar
}
const ownLabel = /^Type something(?:\s+else)?\.?$/i
const cjk = /[\u3000-\u9fff\uff00-\uffef]/
const joinWrapped = (a: string, b: string) => (!a ? b : cjk.test(a.slice(-1)) || cjk.test(b[0]) ? a + b : a + ' ' + b)

function stripTrailingTabCheck(s: string): { label: string; answered: boolean } {
  const t = s.trim()
  const m = /^(.*?)[ \t]+[✔✓]$/.exec(t)
  if (m) return { label: m[1].trim(), answered: true }
  return { label: t, answered: false }
}

// Parse tab labels without splitting on "✔" inside a label such as "Color ✔ dark".
function parseTabs(line: string): { label: string; answered: boolean }[] {
  const s = line.trim()
  if (newLoneTabLine.test(s)) {
    const rest = s.replace(/^Ask[ \t]+·[ \t]+/, '')
    const tab = stripTrailingTabCheck(rest)
    return tab.label ? [tab] : []
  }
  if (newMultiTabLine.test(s)) {
    const body = s.replace(/^Ask[ \t]{2,}/, '').replace(/[ \t]{2,}Submit$/, '').trim()
    if (!body) return []
    return body
      .split(/[ \t]{2,}/)
      .map(stripTrailingTabCheck)
      .filter((t) => !!t.label)
  }
  const re = /\s{2,}[☐☒☑]/.test(line)
    ? /([☐☒☑])\s+(\S.*?)(?=\s{2,}[☐☒☑]|\s+[✔✓]\s+Submit(?:\s+→)?\s*$|\s+→\s*$|\s*$)/g
    : /([☐☒☑])\s+(\S.*?)(?=\s+[☐☒☑]|\s+[✔✓]\s+Submit(?:\s+→)?\s*$|\s+→\s*$|\s*$)/g
  return [...line.matchAll(re)].map((m) => ({ label: m[2].trim(), answered: m[1] !== '☐' }))
}

// (Words that ran to their column's edge: what is beside them, a preview's
// box, begins at most 4 spaces after.)
const previewBoxBesideRe = /\s{2,}(?:[┌╭][─━]+[┐╮]|[└╰][─━]+[┘╯]|[├┣][─━\s]*✂\uFE0F?[─━\s]*\d+\s+lines?\s+hidden[─━\s]*[┤┫]|[├┣][─━]+.*[┤┫]|[│┃].*[│┃])\s*$/i

const besideMatch = (s: string) => /\s{3,}[\u2500-\u257f]/.exec(s) ?? previewBoxBesideRe.exec(s)

const edge = (s: string) => {
  // (The first box on the line is the column's edge: not one of a preview's own lines.)
  const m = besideMatch(s)
  const sp = m ? /^\s+/.exec(m[0])![0].length : 0
  return !!m && sp <= 4 && /\S$/.test(s.slice(0, m.index))
}

// (A choice's words, without what is drawn beside it: a preview's box.)
const besideAt = (s: string) => {
  const m = besideMatch(s)
  return m ? s.slice(0, m.index) : s
}

function screenColsFromLines(lines: string[]): number {
  let cols = 0
  for (const l of lines) {
    const t = l.trimEnd()
    if (isRuleLine(t)) {
      const w = wrapWidth(t)
      if (w > cols) cols = w
    }
  }
  return cols
}

const stripAnsi = (s: string) => s.replace(ansiCsiRe, '')

function lastRawLines(text: string): { raw: string[]; plain: string[] } {
  const raw = text.replace(/[\r\x00]/g, '').split('\n')
  while (raw.length && !stripAnsi(raw[raw.length - 1]).trim()) raw.pop()
  const sliced = raw.slice(-60)
  return { raw: sliced, plain: sliced.map(stripAnsi) }
}

function lastLines(text: string): string[] {
  return lastRawLines(text).plain
}

interface TabSGRStyle {
  reverse: boolean
  hasBg: boolean
  bold: boolean
  underline: boolean
}

function applyTabSGR(st: TabSGRStyle, params: string): void {
  const parts = params.split(';')
  if (parts.length === 0 || (parts.length === 1 && parts[0] === '')) {
    st.reverse = false
    st.hasBg = false
    st.bold = false
    st.underline = false
    return
  }
  for (let i = 0; i < parts.length; i++) {
    const p = parts[i]
    if (p === '' || p === '0') {
      st.reverse = false
      st.hasBg = false
      st.bold = false
      st.underline = false
      continue
    }
    const v = Number(p)
    if (!Number.isInteger(v)) continue
    if (v === 1) st.bold = true
    else if (v === 2 || v === 22) st.bold = false
    else if (v === 4) st.underline = true
    else if (v === 24) st.underline = false
    else if (v === 7) st.reverse = true
    else if (v === 27) st.reverse = false
    else if (v === 49) st.hasBg = false
    else if ((v >= 40 && v <= 47) || (v >= 100 && v <= 107)) st.hasBg = true
    else if (v === 48) {
      st.hasBg = true
      if (parts[i + 1] === '5') i += 2
      else if (parts[i + 1] === '2') i += 4
    } else if (v === 38) {
      if (parts[i + 1] === '5') i += 2
      else if (parts[i + 1] === '2') i += 4
    }
  }
}

function findCharsTokensInOrder(haystack: string[], cursor: number, needle: string): { start: number; end: number } | null {
  const fields = needle.trim().split(/\s+/).filter(Boolean)
  if (!fields.length) return null
  const first = Array.from(fields[0])
  for (let pos = cursor; pos + first.length <= haystack.length; pos++) {
    let ok = true
    for (let j = 0; j < first.length; j++) {
      if (haystack[pos + j] !== first[j]) {
        ok = false
        break
      }
    }
    if (!ok) continue
    let cur = pos + first.length
    for (let fi = 1; fi < fields.length; fi++) {
      const wsStart = cur
      while (cur < haystack.length && /\s/.test(haystack[cur])) cur++
      if (cur === wsStart) {
        ok = false
        break
      }
      const fr = Array.from(fields[fi])
      if (cur + fr.length > haystack.length) {
        ok = false
        break
      }
      for (let j = 0; j < fr.length; j++) {
        if (haystack[cur + j] !== fr[j]) {
          ok = false
          break
        }
      }
      if (!ok) break
      cur += fr.length
    }
    if (ok) return { start: pos, end: cur }
  }
  return null
}

function detectActiveAskTab(ansiTabLines: string[], tabs: { label: string }[], hasSubmit: boolean): number | undefined {
  if (!ansiTabLines.length || (tabs.length <= 1 && !hasSubmit)) return undefined
  const joined = ansiTabLines.join('\n')
  if (!joined.includes('\x1b[')) return undefined
  const plain: string[] = []
  const styles: TabSGRStyle[] = []
  const cur: TabSGRStyle = { reverse: false, hasBg: false, bold: false, underline: false }
  const seqRe = /\x1b\[([0-9;?]*)([ -/]*)([@-~])/y
  for (let i = 0; i < joined.length; ) {
    if (joined[i] === '\x1b') {
      seqRe.lastIndex = i
      const m = seqRe.exec(joined)
      if (m) {
        if (m[3] === 'm') applyTabSGR(cur, m[1])
        i = seqRe.lastIndex
        continue
      }
    }
    const cp = joined.codePointAt(i)!
    const ch = String.fromCodePoint(cp)
    plain.push(ch)
    styles.push({ ...cur })
    i += ch.length
  }
  let cursor = 0
  while (cursor < plain.length && (plain[cursor] === ' ' || plain[cursor] === '\t')) cursor++
  if (
    cursor + 3 < plain.length &&
    plain[cursor] === 'A' &&
    plain[cursor + 1] === 's' &&
    plain[cursor + 2] === 'k' &&
    (plain[cursor + 3] === ' ' || plain[cursor + 3] === '\t')
  ) {
    cursor += 3
  }
  const items = tabs.map((t) => t.label)
  if (hasSubmit) items.push('Submit')
  const strong: boolean[] = []
  const soft: boolean[] = []
  for (const lbl of items) {
    const span = findCharsTokensInOrder(plain, cursor, lbl)
    if (!span) return undefined
    cursor = span.end
    let hasNonSpace = false
    let allStrong = true
    let allSoft = true
    for (let k = span.start; k < span.end; k++) {
      if (/\s/.test(plain[k])) continue
      hasNonSpace = true
      if (!styles[k].reverse && !styles[k].hasBg) allStrong = false
      if (!styles[k].bold && !styles[k].underline) allSoft = false
    }
    strong.push(hasNonSpace && allStrong)
    soft.push(hasNonSpace && allSoft)
  }
  const strongIdxs = strong.map((v, i) => (v ? i : -1)).filter((i) => i >= 0)
  if (strongIdxs.length === 1) return strongIdxs[0]
  if (strongIdxs.length > 1) return undefined
  const softIdxs = soft.map((v, i) => (v ? i : -1)).filter((i) => i >= 0)
  if (softIdxs.length === 1) return softIdxs[0]
  return undefined
}

// (beside: previews drawn beside the choices, so a label too long for its
// column goes on, wrapped, under it. That line is not taken in — it could
// as well be some other line — but the choice is marked cut where its words
// ran to the column's edge, and is then known by its start: see askCard.)
const optionDigitCol = (l: string, numStr: string): number => {
  const pos = l.indexOf(numStr + '.')
  return pos >= 0 ? displayWidth(l.slice(0, pos)) : -1
}

const optionLogicalDigitCol = (l: string, numStr: string): number => {
  const pos = l.indexOf(numStr + '.')
  return pos >= 0 ? displayWidth(l.slice(0, pos).replace(/[↑↓] ?/, '')) : -1
}

const askAnchorDigitColFromRange = (minLogical: number, minPhys: number): number => {
  if (minPhys < 0) return -1
  return Math.max(minLogical, minPhys - 1)
}

const isIndentedContOption = (l: string, m: RegExpExecArray, baseDigitCol: number): boolean => {
  if (baseDigitCol < 0 || m[1] || scrolledOptLine.test(l)) return false
  const col = optionDigitCol(l, m[2])
  return col >= baseDigitCol + 2
}

function options(lines: string[], beside = false): ScreenOption[] {
  const out: ScreenOption[] = []
  let optIndent = -1
  let baseDigitCol = findAskAnchorDigitCol(lines)
  for (const l of lines) {
    const left = besideAt(l)
    const rawM = optionLine.exec(left)
    const m = rawM && !isIndentedContOption(left, rawM, baseDigitCol) ? rawM : null
    if (!m) {
      const last = out[out.length - 1]
      const words = left.trim()
      const indent = left.search(/\S/)
      // (Its own hint, under the last choice, is no choice's; in a beside layout,
      // ignore right-column lines indented far past the option label column, such
      // as a wrapped "Notes: press n to add notes" line.)
      if (
        beside &&
        last &&
        words &&
        !/^[\u2500-\u257f]/.test(words) &&
        !isPreviewCutLine(words) &&
        !/^(?:❯\s*)?(?:Submit|Next)$/.test(words) &&
        !/^(?:❯\s*)?(?:\d{1,2}\.\s+)?Chat about this$/i.test(words) &&
        !/^Notes: press n/.test(words) &&
        !isScrollHint(words) &&
        (optIndent < 0 || indent <= optIndent + 8)
      ) {
        last.under = (last.under ?? '') + words
        if (last.rows) last.rows.push(words)
        if (last.rowIndents) last.rowIndents.push(displayWidth(left.slice(0, Math.max(0, indent))))
      }
      continue
    }
    const dCol = optionDigitCol(left, m[2])
    if (optIndent < 0) optIndent = dCol
    if (dCol >= 0 && (baseDigitCol < 0 || dCol < baseDigitCol)) baseDigitCol = dCol
    const head = optionHeadRe.exec(left)?.[0] ?? ''
    const lblIndent = displayWidth(head)
    out.push({
      n: Number(m[2]),
      label: m[4],
      cursor: !!m[1],
      ...(m[3] !== undefined ? { ticked: m[3] === '✔' } : {}),
      ...(beside && edge(l) ? { cut: true } : {}),
      rows: [m[4].trim()],
      rowIndents: [lblIndent],
    })
  }
  return out
}

// (Nothing beside: the choices, each with the lines under it, indented
// past its number, as its description — a label too long for a line goes
// on there too, read as of the description: its words all shown still.)
function described(lines: string[]): ScreenOption[] {
  const out: ScreenOption[] = []
  let indent = 0
  let baseDigitCol = findAskAnchorDigitCol(lines)
  for (const l of lines) {
    const rawM = optionLine.exec(l)
    const m = rawM && !isIndentedContOption(l, rawM, baseDigitCol) ? rawM : null
    if (m) {
      const head = optionHeadRe.exec(l)?.[0] ?? ''
      const lblIndent = displayWidth(head)
      out.push({
        n: Number(m[2]),
        label: m[4],
        cursor: !!m[1],
        ...(m[3] !== undefined ? { ticked: m[3] === '✔' } : {}),
        rows: [m[4].trim()],
        rowIndents: [lblIndent],
      })
      indent = optionDigitCol(l, m[2])
      if (indent >= 0 && (baseDigitCol < 0 || indent < baseDigitCol)) baseDigitCol = indent
      continue
    }
    const last = out[out.length - 1]
    const words = l.trim()
    const leadIdx = l.search(/\S/)
    if (!last || !words || /^(❯\s*)?(?:Submit|Next)$/.test(words) || /^(?:❯\s*)?(?:\d{1,2}\.\s+)?Chat about this$/i.test(words) || isScrollHint(l) || isPreviewCutLine(words) || leadIdx <= indent) continue
    last.desc = last.desc ? last.desc + ' ' + words : words
    if (last.rows) last.rows.push(words)
    if (last.rowIndents) last.rowIndents.push(displayWidth(l.slice(0, Math.max(0, leadIdx))))
  }
  return out
}

// What Claude Code said above its question on the screen, since the
// person's last message there (its lines as drawn, "●" not kept): shown
// with a question its log does not have yet (see askCard's screenCall).
// None where the screen does not show where it began.
export function askLead(text: string): string[] {
  const lines = lastLines(text)
  const hint = findQuestionHint(lines)
  const bar = hint >= 0 ? findTabBar(lines, hint) : null
  const top = bar ? bar.start : -1
  if (hint < 0 || top < 0) return []
  // (The dialog's own rule over it, then the words; the person's message, ❯ or >, before them.)
  const over = lines.slice(0, top).findLastIndex((l) => isRuleLine(l) || isBoxTopLine(l))
  const end = over >= 0 ? over : top
  const asked = lines.slice(0, end).findLastIndex((l) => /^[❯>] \S/.test(l))
  if (asked < 0) return []
  // (Its words only: a block "● …" that is not a tool's call, "● Name(…)", with
  // the lines under it; a call's lines, and what it gave back ("⎿ …"), not.
  // review528-6)
  // (Each block whole, then told: one with a tool's output under it ("⎿")
  // is a call, whatever its title says. review529-4)
  const blocks: string[][] = []
  for (const l of lines.slice(asked + 1, end)) {
    if (/^●\s/.test(l)) blocks.push([l])
    else if (blocks.length) blocks[blocks.length - 1].push(l)
  }
  const out: string[] = []
  for (const b of blocks) {
    const head = b[0].replace(/^●\s+/, '')
    const rest = b.slice(1)
    if (/^[\w.:-]+\(/.test(head) || /^User answered/.test(head) || rest.some((l) => /^\s*⎿/.test(l))) continue
    if (rest.some((l) => l.trim() && !/^ {2}/.test(l))) continue // (not drawn as its words are: not known)
    if (out.length) out.push('')
    out.push(head.trimEnd(), ...rest.map((l) => l.slice(2).trimEnd()))
  }
  while (out.length && !out[out.length - 1].trim()) out.pop()
  while (out.length && !out[0].trim()) out.shift()
  return out.slice(-12)
}

// A menu drawn whole: numbered 1, 2, 3… once each, the cursor on one of
// them (or, cursorElsewhere, on none: a question's Submit line).
const whole = (o: ScreenOption[], cursorElsewhere = false) =>
  o.length > 0 && o.every((x, i) => x.n === i + 1) && o.filter((x) => x.cursor).length === (cursorElsewhere ? 0 : 1)
// A scrolled slice of a menu: contiguous ascending numbers (starting >= 1),
// the cursor on one of them (or on Submit).
const contiguous = (o: ScreenOption[], cursorElsewhere = false) =>
  o.length > 0 && o[0].n >= 1 && o.every((x, i) => x.n === o[0].n + i) && o.filter((x) => x.cursor).length === (cursorElsewhere ? 0 : 1)

export interface AskScreenFailure {
  rule: string
  lineIndex: number // 0-based index in lastLines(text), or -1
  lineText: string
}

// Structural check for narrow 2.1.340+ screens where "↑/↓ to navigate" is
// omitted and the footer shrinks to "enter to confirm · [ctrl+g … ·] esc to cancel".
// Only accepts when the active dialog above hintIdx clearly has AskUserQuestion
// structure (an "Ask · <Header>" / "Ask <tabs> Submit" bar, OR numbered checkbox
// options with a standalone Submit/Next row) so permission, trust, plan, and
// /model menus sharing "enter to confirm · esc to cancel" are never misparsed.
function hasAskStructureAbove(lines: string[], hintIdx: number): boolean {
  const bar = findTabBar(lines, hintIdx)
  if (bar && (bar.isNewMulti || newLoneTabLine.test(lines[bar.start]))) return true
  let checkboxOpts = 0
  let hasSubmitRow = false
  const floor = Math.max(0, hintIdx - 48)
  for (let i = hintIdx - 1; i >= floor; i--) {
    const l = lines[i]
    if (isUnindentedSolidPureRule(l) || isBoxTopLine(l)) break
    if (/^\s*(?:❯\s*)?(?:Submit|Next)\s*$/.test(l)) {
      hasSubmitRow = true
      continue
    }
    const m = optionLine.exec(besideAt(l))
    if (m && m[3] !== undefined && m[4].trim().length > 0) {
      checkboxOpts++
    }
  }
  return checkboxOpts >= 2 && hasSubmitRow
}

// Collect the contiguous wrapped footer block starting at i (no hardcoded 2/3-line cap).
function wrappedHintBlockAt(lines: string[], i: number): string {
  const parts: string[] = []
  for (let k = i; k < lines.length && k - i < 8; k++) {
    const l = lines[k]
    if (!l || isBlankLine(l) || l.includes('❯') || isRuleLine(l) || isBoxLine(l) || isScrollHint(l) || isStatusFooterLine(l)) break
    if (optionLine.test(besideAt(l))) break
    parts.push(l.trim())
  }
  return parts.join(' ')
}

const isQuestionHintAt = (lines: string[], i: number) => {
  const l = lines[i]
  if (!l || l.includes('❯')) return false
  if (
    !/(?:Enter to (?:select|submit|confirm)|Space to toggle|(?:[↑↓←→/]+|Tab\/Arrow keys|Arrow keys)\s+to (?:navigate|switch)|Tab to switch questions)/i.test(
      l,
    )
  ) {
    return false
  }
  const win = wrappedHintBlockAt(lines, i)
  if (/(?:Space to toggle|Enter to (?:select|submit))/i.test(win)) return true
  if (/Enter to confirm/i.test(win)) {
    if (/(?:to navigate|to switch)/i.test(win)) return true
    if (isAskKeyHintLine(win) && hasAskStructureAbove(lines, i)) return true
  }
  return false
}

function findQuestionHint(lines: string[]): number {
  let hint = lines.findLastIndex((_, i) => isQuestionHintAt(lines, i))
  if (hint < 0) return -1
  while (hint > 0 && isQuestionHintAt(lines, hint - 1)) hint--
  // If a narrow screen broke the first segment mid-phrase (e.g. "↑/↓ to" / "navigate · space to toggle · esc to cancel"),
  // walk hint back to the first line of the wrapped key-hint bar.
  for (let back = 1; back <= 5 && hint - back >= 0; back++) {
    const start = hint - back
    if (isBlankLine(lines[start]) || lines[start].includes('❯') || optionLine.test(besideAt(lines[start])) || isRuleLine(lines[start]) || isBoxLine(lines[start]) || isScrollHint(lines[start])) {
      break
    }
    const joined = wrappedHintBlockAt(lines, start)
    if (isAskKeyHintLine(joined)) {
      hint = start
      break
    }
  }
  return hint
}

function parseCompactReviewLine(l: string): { header: string; answer: string } | null {
  const t = l.trim()
  if (!t || /^[●⏺•→↳]|^->/.test(t)) return null
  const idx = t.indexOf(':')
  if (idx <= 0 || idx + 1 >= t.length) return null
  if (t[idx + 1] !== ' ' && t[idx + 1] !== '\t') return null
  const header = t.slice(0, idx).replace(/\s+/g, ' ').trim()
  const answer = t.slice(idx + 1).replace(/\s+/g, ' ').trim()
  if (!header || !answer || [...header].length > 48) return null
  return { header, answer }
}

// Parse Claude Code's "Review your answers" page, which may appear with or
// without "Ready to submit your answers?", with a leading "│" gutter and
// multi-line wrapped questions/answers, scroll notes ("↑ 1 more line"), and
// either no footer or known "Enter to select · ... · Esc to cancel" hints
// plus decorative borders. Also parses Claude Code 2.1.340+ compact review
// pages ("Ask  <tabs>  Submit" + "<Header>:  <Answer>" rows + Submit/Cancel).
function parseReview(lines: string[]): { screen: Extract<AskScreen, { kind: 'review' }> | null; fail?: AskScreenFailure } {
  const review = lines.findLastIndex((l) => /^\s*Review your answers\s*$/.test(l))
  if (review >= 0) {
    const rest = lines.slice(review + 1)
    // (A tab bar after "Review your answers" belongs to a newer question drawn below an old review in scrollback.)
    if (hasTabBar(rest)) return parseCompactReview(lines)
    const ready = rest.findIndex((l) => /Ready to submit your answers\?/.test(l))
    const firstOpt = rest.findIndex((l, i) => i > ready && optionLine.test(besideAt(l)))
    if (firstOpt < 0) return { screen: null, fail: { rule: 'review_no_options', lineIndex: review, lineText: lines[review] } }
    const summaryEnd = ready >= 0 ? ready : firstOpt
    // Any divider rule between "Review your answers" and the menu means another
    // dialog (such as a permission prompt) started below a stale review summary.
    const ruleBetween = rest.slice(0, firstOpt).findIndex((l) => isRuleLine(l) || isBoxTopLine(l))
    if (ruleBetween >= 0) {
      return {
        screen: null,
        fail: { rule: 'review_rule_before_menu', lineIndex: review + 1 + ruleBetween, lineText: rest[ruleBetween] },
      }
    }
    if (ready >= 0) {
      const badAfterReady = rest.slice(ready + 1, firstOpt).findIndex((l) => l.trim() && !isScrollHint(l) && !isBoxLine(l))
      if (badAfterReady >= 0) {
        const idx = ready + 1 + badAfterReady
        return {
          screen: null,
          fail: { rule: 'review_unexpected_between_ready_and_menu', lineIndex: review + 1 + idx, lineText: rest[idx] },
        }
      }
    }
    const after = rest.slice(firstOpt)
    const opts = options(after)
    const last = after.findLastIndex((l) => optionLine.test(besideAt(l)))
    if (!whole(opts)) {
      return { screen: null, fail: { rule: 'review_bad_options', lineIndex: review + 1 + firstOpt, lineText: rest[firstOpt] } }
    }
    const tail = checkDecorativeTail(after.slice(last + 1))
    if (!tail.ok) {
      const failOff = tail.failOffset ?? 0
      return {
        screen: null,
        fail: {
          rule: 'review_bad_tail',
          lineIndex: review + 1 + firstOpt + last + 1 + failOff,
          lineText: tail.failLine ?? '',
        },
      }
    }
    const isSubmitMenu = opts.length === 2 && /^Submit answers$/.test(opts[0].label) && /^Cancel$/.test(opts[1].label)
    if (ready < 0 && !isSubmitMenu) {
      return { screen: null, fail: { rule: 'review_not_submit_menu', lineIndex: review + 1 + firstOpt, lineText: rest[firstOpt] } }
    }

    const summary = rest.slice(0, summaryEnd)
    const answers: { question: string; answer: string }[] = []
    let cur: { question: string; answer: string; mode: 'q' | 'a' } | null = null
    let blankSeen = false
    const flush = () => {
      if (cur && cur.question && cur.answer) answers.push({ question: cur.question, answer: cur.answer })
      cur = null
    }
    for (let sIdx = 0; sIdx < summary.length; sIdx++) {
      const raw = summary[sIdx]
      if (isBlankLine(raw)) {
        blankSeen = true
        continue
      }
      const hasBar = /^\s*\u2502/.test(raw)
      const indent = raw.search(/\S/)
      const l = stripBar(raw)
      if (!l) {
        blankSeen = true
        continue
      }
      if (isScrollHint(raw)) {
        blankSeen = false
        continue
      }
      if (/not answered all questions/i.test(l)) {
        flush()
        blankSeen = true
        continue
      }
      const q = /^[●•]\s+(.*\S)\s*$/.exec(l)
      if (q) {
        flush()
        cur = { question: q[1], answer: '', mode: 'q' }
        blankSeen = false
        continue
      }
      const a = /^→\s+(.*\S)\s*$/.exec(l)
      if (a && cur) {
        cur.answer = a[1]
        cur.mode = 'a'
        blankSeen = false
        continue
      }
      if (cur && !blankSeen && (hasBar || indent >= 2)) {
        if (cur.mode === 'q') cur.question = joinWrapped(cur.question, l)
        else cur.answer = joinWrapped(cur.answer, l)
        continue
      }
      // Unrecognized text inside the summary region (e.g. a subsequent permission
      // dialog below a stale review) disqualifies this as a review screen.
      return { screen: null, fail: { rule: 'review_non_summary_line', lineIndex: review + 1 + sIdx, lineText: raw } }
    }
    flush()
    const incomplete = summary.some((l) => /not answered all questions/i.test(l))
    return { screen: { kind: 'review', answers, incomplete, options: opts } }
  }
  return parseCompactReview(lines)
}

function parseCompactReview(lines: string[]): { screen: Extract<AskScreen, { kind: 'review' }> | null; fail?: AskScreenFailure } {
  let bar: TabBarMatch | null = null
  for (let i = 0; i < lines.length; i++) {
    const m = parseTabBarBlock(lines, i, lines.length)
    if (m) {
      if (m.isNewMulti) bar = m
      i = m.end
    }
  }
  if (!bar) return { screen: null }
  const rest = lines.slice(bar.end + 1)
  if (hasTabBar(rest)) return { screen: null }
  const firstOpt = rest.findIndex((l) => optionLine.test(besideAt(l)))
  if (firstOpt < 0) return { screen: null }
  if (rest.slice(0, firstOpt).some((l) => isRuleLine(l) || isBoxTopLine(l))) return { screen: null }
  const after = rest.slice(firstOpt)
  const opts = options(after)
  const last = after.findLastIndex((l) => optionLine.test(besideAt(l)))
  if (!whole(opts)) return { screen: null }
  const isSubmitMenu = opts.length === 2 && /^Submit answers$/.test(opts[0].label) && /^Cancel$/.test(opts[1].label)
  if (!isSubmitMenu) return { screen: null }
  const tail = checkDecorativeTail(after.slice(last + 1))
  if (!tail.ok) {
    const failOff = tail.failOffset ?? 0
    return {
      screen: null,
      fail: {
        rule: 'review_bad_tail',
        lineIndex: bar.end + 1 + firstOpt + last + 1 + failOff,
        lineText: tail.failLine ?? '',
      },
    }
  }
  const summary = rest.slice(0, firstOpt)
  const answers: { question: string; answer: string }[] = []
  let blankSeen = false
  for (let sIdx = 0; sIdx < summary.length; sIdx++) {
    const raw = summary[sIdx]
    if (isBlankLine(raw)) {
      blankSeen = true
      continue
    }
    const hasBar = /^\s*\u2502/.test(raw)
    const indent = raw.search(/\S/)
    const l = stripBar(raw)
    if (!l) {
      blankSeen = true
      continue
    }
    if (isScrollHint(raw) || isBoxLine(raw)) continue
    const parsed = parseCompactReviewLine(l)
    if (parsed) {
      answers.push({ question: parsed.header, answer: parsed.answer })
      blankSeen = false
      continue
    }
    if (answers.length > 0 && !blankSeen && (hasBar || indent >= 2)) {
      const prev = answers[answers.length - 1]
      prev.answer = joinWrapped(prev.answer, l)
      continue
    }
    return { screen: null, fail: { rule: 'review_non_summary_line', lineIndex: bar.end + 1 + sIdx, lineText: raw } }
  }
  if (!answers.length) {
    return { screen: null, fail: { rule: 'review_empty_summary', lineIndex: bar.start, lineText: lines[bar.start] } }
  }
  const incomplete = answers.some((a) => /^Not answered$/i.test(a.answer.trim()))
  return { screen: { kind: 'review', answers, incomplete, compact: true, options: opts } }
}

function findAskAnchorDigitCol(slice: string[]): number {
  let minPhys = -1
  let minLogical = -1
  let seenNumbered = false
  for (let i = slice.length - 1; i >= 0; i--) {
    const l = slice[i]
    const left = besideAt(l)
    if (!left.trim()) {
      if (seenNumbered) break
      continue
    }
    if (isUnindentedSolidPureRule(l) || isBoxTopLine(l)) {
      if (seenNumbered) break
      continue
    }
    if (/^\s*(?:❯\s*)?(?:Submit|Next)\s*$/.test(left) || isRuleLine(left)) continue
    const m = optionLine.exec(left)
    if (!m) continue
    seenNumbered = true
    const phys = optionDigitCol(left, m[2])
    const logical = optionLogicalDigitCol(left, m[2])
    if (phys < 0 || logical < 0) continue
    if (minPhys < 0 || phys < minPhys) minPhys = phys
    if (minLogical < 0 || logical < minLogical) minLogical = logical
  }
  return askAnchorDigitColFromRange(minLogical, minPhys)
}

export function diagnoseAskScreen(text: string): { screen: AskScreen; reason?: AskScreenFailure } {
  const { raw: rawLines, plain: lines } = lastRawLines(text)
  if (!lines.length) return { screen: { kind: 'unknown' }, reason: { rule: 'empty_screen', lineIndex: -1, lineText: '' } }
  // Check the review page first so a review screen carrying both the tab bar
  // and "Enter to select · ... navigate ..." is not hijacked as a question.
  const reviewed = parseReview(lines)
  if (reviewed.screen) return { screen: reviewed.screen }
  let bestFail: AskScreenFailure | undefined = reviewed.fail

  // (The key hints, last: wrapped on a narrow screen, followed only by decorative chrome.)
  const hint = findQuestionHint(lines)
  // A question: its tabs (or a lone one's header), the question, its choices
  // to the rule above "Chat about this", the key hints last. On a narrow pane
  // the dialog may scroll, clipping the header/question and/or some choices:
  // those parse as partial (matched against the unfinished log call only).
  if (hint >= 0) {
    const tail = checkDecorativeTail(lines.slice(hint))
    if (!tail.ok) {
      bestFail = {
        rule: 'ask_bad_tail',
        lineIndex: hint + (tail.failOffset ?? 0),
        lineText: tail.failLine ?? lines[hint],
      }
    } else {
      const bar = findTabBar(lines, hint)
      const top = bar ? bar.start : -1
      const tabEnd = bar ? bar.end : -1
      // Strip trailing footer chrome between the options and the key hint:
      // blank lines, scroll notes ("↑ 7 more lines"), box bottom borders,
      // non-cursor "Chat about this", and the divider rule directly above "Chat about this".
      let optEnd = hint - 1
      let sawFooterScroll = false
      let chatN: number | undefined
      let chatCursor = false
      let sawChat = false
      let sawChatRule = false
      while (optEnd >= 0) {
        const l = lines[optEnd]
        if (isBlankLine(l)) {
          optEnd--
          continue
        }
        if (isScrollHint(l)) {
          sawFooterScroll = true
          optEnd--
          continue
        }
        if (isBoxBotLine(l)) {
          optEnd--
          continue
        }
        if (chatLine.test(l)) {
          const cm = chatLine.exec(l)!
          if (cm[1]) chatCursor = true
          if (cm[2]) chatN = Number(cm[2])
          sawChat = true
          optEnd--
          continue
        }
        if (sawChat && isRuleLine(l)) {
          sawChatRule = true
          optEnd--
          break
        }
        break
      }
      if (optEnd < 0) {
        bestFail = { rule: 'ask_no_options', lineIndex: hint, lineText: lines[hint] }
      } else {
        let tabs: { label: string; answered: boolean }[] = []
        let question = ''
        let questionRows: string[] = []
        let questionScreenRows: string[] = []
        let optBlock: string[] | null = null
        let headLines: string[] = []

        if (bar) {
          if (optEnd <= tabEnd) {
            bestFail = { rule: 'ask_no_options', lineIndex: top, lineText: lines[top] }
          } else {
            tabs = bar.tabs
            const body = lines.slice(tabEnd + 1, optEnd + 1)
            // Walk bottom-up from the key hint to locate the real contiguous
            // option block instead of grabbing an earlier quoted menu in the
            // question body.
            let first = -1
            let wantNum = 0
            let nonContig = -1
            let baseDigitCol = findAskAnchorDigitCol(body)
            for (let i = body.length - 1; i >= 0; i--) {
              if (isRuleLine(body[i]) || isBoxTopLine(body[i])) {
                if (wantNum > 0) break
                continue
              }
              const left = besideAt(body[i])
              const m = optionLine.exec(left)
              if (!m || isIndentedContOption(left, m, baseDigitCol)) continue
              const num = Number(m[2])
              if (wantNum === 0) {
                wantNum = num
                first = i
                if (baseDigitCol < 0) baseDigitCol = optionDigitCol(left, m[2])
              } else if (num === wantNum - 1) {
                wantNum = num
                first = i
                if (baseDigitCol < 0) baseDigitCol = optionDigitCol(left, m[2])
              } else {
                nonContig = tabEnd + 1 + i
                break
              }
              if (wantNum === 1) break
            }
            if (nonContig >= 0) {
              bestFail = { rule: 'ask_non_contiguous_options', lineIndex: nonContig, lineText: lines[nonContig] }
            } else if (first <= 0) {
              bestFail = { rule: 'ask_no_options', lineIndex: top, lineText: lines[top] }
            } else {
              const firstAbs = tabEnd + 1 + first
              const ruleBetweenTabAndOpts = body.slice(0, first).some((l) => isUnindentedSolidPureRule(l) || isBoxTopLine(l))
              const earlierCursorInBody = body.slice(0, first).some((l) => {
                const m = optionLine.exec(besideAt(l))
                return !!m && !!m[1]
              })
              if (ruleBetweenTabAndOpts) {
                bestFail = { rule: 'ask_no_options', lineIndex: firstAbs, lineText: lines[firstAbs] }
              } else if (earlierCursorInBody || hasEarlierCursorMenu(lines, firstAbs, tabEnd + 1)) {
                bestFail = { rule: 'ask_multiple_menus', lineIndex: firstAbs, lineText: lines[firstAbs] }
              } else {
                headLines = body.slice(0, first)
                optBlock = body.slice(first)
                // (A long question is drawn with a bar at its left, "│", on each line.)
                for (const l of headLines) {
                  if (isRuleLine(l) || isBoxLine(l)) continue
                  const t = stripBar(l)
                  if (t && !isScrollHint(t)) {
                    questionRows.push(t)
                    questionScreenRows.push(l)
                  }
                }
                question = questionRows.reduce(joinWrapped, '')
              }
            }
          }
        } else {
          // Tab header (and possibly question text) scrolled off the top.
          // Scan backwards from optEnd up to any dialog boundary (rule, review, or earlier hint).
          let start = optEnd
          while (
            start >= 0 &&
            !isUnindentedSolidPureRule(lines[start]) &&
            !isBoxTopLine(lines[start]) &&
            !/^\s*Review your answers\s*$/.test(lines[start]) &&
            !isAskKeyHintLine(lines[start])
          )
            start--
          const region = lines.slice(start + 1, optEnd + 1)
          // Walk backwards to locate the contiguous numbered option run at the bottom
          // of the viewport without taking numbered prose above option 1.
          let first = -1
          let wantNum = 0
          let nonContig = -1
          let baseDigitCol = findAskAnchorDigitCol(region)
          for (let i = region.length - 1; i >= 0; i--) {
            const left = besideAt(region[i])
            const m = optionLine.exec(left)
            if (!m || isIndentedContOption(left, m, baseDigitCol)) continue
            const num = Number(m[2])
            if (wantNum === 0) {
              wantNum = num
              first = i
              if (baseDigitCol < 0) baseDigitCol = optionDigitCol(left, m[2])
            } else if (num === wantNum - 1) {
              wantNum = num
              first = i
              if (baseDigitCol < 0) baseDigitCol = optionDigitCol(left, m[2])
            } else {
              nonContig = start + 1 + i
              break
            }
            if (wantNum === 1) break
          }
          if (nonContig >= 0) {
            bestFail = { rule: 'ask_non_contiguous_options', lineIndex: nonContig, lineText: lines[nonContig] }
          } else if (first < 0) {
            bestFail = { rule: 'ask_no_options', lineIndex: optEnd, lineText: lines[optEnd] }
          } else if (hasEarlierCursorMenu(lines, start + 1 + first, start + 1)) {
            const firstAbs = start + 1 + first
            bestFail = { rule: 'ask_multiple_menus', lineIndex: firstAbs, lineText: lines[firstAbs] }
          } else {
            optBlock = region.slice(first)
          }
        }

        if (optBlock) {
          const besideNow = optBlock.some((l) => !!besideMatch(l)) || optBlock.some((l) => /Notes: press n/.test(l))
          let opts = besideNow ? options(optBlock, true) : described(optBlock)
          // (Some versions draw "Chat about this" after "Type something." without a divider rule.)
          if (opts.length >= 2 && /^Chat about this$/i.test(opts[opts.length - 1].label) && ownLabel.test(opts[opts.length - 2].label)) {
            opts = opts.slice(0, -1)
          }
          const isSubmitMenu = opts.length === 2 && /^Submit answers$/.test(opts[0].label) && /^Cancel$/.test(opts[1].label)
          if (isSubmitMenu && (!bar || bar.isNewMulti || headLines.some((l) => reviewHeadLine.test(l)))) {
            bestFail = bestFail ?? { rule: 'ask_submit_menu_without_review', lineIndex: optEnd, lineText: lines[optEnd] }
          } else {
            const sub = optBlock.find((l) => /^\s*(❯\s*)?(Submit|Next)\s*$/.test(besideAt(l)))
            const subMatch = sub ? /^\s*(❯\s*)?(Submit|Next)\s*$/.exec(besideAt(sub)) : null
            const subCursor = !!subMatch && !!subMatch[1]
            const subLabel = subMatch?.[2]
            const submitInfo = sub ? { cursor: subCursor, ...(subLabel && subLabel !== 'Submit' ? { label: subLabel } : {}) } : undefined

            let badAfterLastOpt = -1
            if (top < 0 && !besideNow) {
              let firstBaseCol = -1
              for (const l of optBlock) {
                const fm = optionLine.exec(l)
                if (fm && !scrolledOptLine.test(l)) {
                  firstBaseCol = optionDigitCol(l, fm[2])
                  break
                }
              }
              const lastOptIdx = optBlock.findLastIndex((l) => {
                const m = optionLine.exec(l)
                return !!m && !isIndentedContOption(l, m, firstBaseCol)
              })
              if (lastOptIdx < 0) {
                badAfterLastOpt = optEnd
              } else {
                const lm = optionLine.exec(optBlock[lastOptIdx])!
                const lastIndent = optBlock[lastOptIdx].indexOf(lm[2] + '.')
                for (let k = lastOptIdx + 1; k < optBlock.length; k++) {
                  const l = optBlock[k]
                  const w = l.trim()
                  if (!w || /^\s*(❯\s*)?(?:Submit|Next)\s*$/.test(l) || isScrollHint(l) || isBoxLine(l)) continue
                  if (l.search(/\S/) <= lastIndent) {
                    badAfterLastOpt = optEnd - (optBlock.length - 1 - k)
                    break
                  }
                }
              }
            }

            if (badAfterLastOpt >= 0) {
              bestFail = { rule: 'ask_unexpected_after_options', lineIndex: badAfterLastOpt, lineText: lines[badAfterLastOpt] ?? '' }
            } else {
              const hasScrollArrow = optBlock.some((l) => scrolledOptLine.test(besideAt(l)))
              const hasChatGap = chatN !== undefined && opts.length > 0 && chatN > opts[opts.length - 1].n + 1
              const hasChatRule =
                sawChatRule &&
                !besideNow &&
                !hasChatGap &&
                chatN !== undefined &&
                opts.length > 0 &&
                chatN === opts[opts.length - 1].n + 1
              const footerJoined = lines
                .slice(hint)
                .map((l) => l.trim())
                .join(' ')
              const hasVimHint = /ctrl\+g\s+to\s+edit\s+in\s+Vim/i.test(footerJoined)
              const screenCols = screenColsFromLines(lines)
              const cbCount = opts.filter((o) => o.ticked !== undefined).length
              const hasChecked = opts.some((o) => o.ticked === true)
              const hasSpaceToggle = /space to toggle/i.test(footerJoined)
              const regularNonOwnCount = opts.filter((o, idx) => !(idx === opts.length - 1 && ownLabel.test(o.label))).length
              const onlyLastHasCb = cbCount === 1 && opts.length >= 2 && opts[opts.length - 1].ticked !== undefined
              const isCheckboxMenu =
                cbCount > 0 &&
                !onlyLastHasCb &&
                (!!submitInfo || hasSpaceToggle || (cbCount >= 2 && cbCount >= regularNonOwnCount && (hasChecked || !!bar))) &&
                (cbCount >= regularNonOwnCount || (cbCount >= 2 && (!!submitInfo || hasSpaceToggle)))
              if (!isCheckboxMenu && cbCount > 0) {
                for (const o of opts) {
                  if (o.ticked !== undefined) {
                    const box = o.ticked ? '[✔] ' : '[ ] '
                    o.label = box + o.label
                    if (o.rows?.length) o.rows[0] = box + o.rows[0]
                    if (o.rowIndents?.length) o.rowIndents[0] = Math.max(0, o.rowIndents[0] - 4)
                    delete o.ticked
                  }
                }
              }
              const multi = isCheckboxMenu
              const isNewTab = !!bar && (bar.isNewMulti || newLoneTabLine.test(lines[bar.start]))
              const { own, ownDraft, tailDraft } = detectScreenOwn(opts, {
                hasChatRule,
                hasVimHint,
                multi,
                hasSubmit: !!submitInfo,
                isNewTab,
                hasChatGap,
                screenCols,
              })
              const cursorElsewhere = subCursor || chatCursor
              const isPartial = top < 0 || !whole(opts, cursorElsewhere) || hasScrollArrow || hasChatGap || (sawFooterScroll && own === undefined)
              const activeTab = bar ? detectActiveAskTab(rawLines.slice(bar.start, bar.end + 1), bar.tabs, bar.isMulti) : undefined
              const singleHeader = tabs.length === 1 ? tabs[0].label : undefined
              const arrowTab = tabs.length === 1 && !!bar?.arrow ? true : undefined
              const tabWrapped = bar?.wrapped ? true : undefined
              const chatInfo = chatCursor ? { cursor: true, ...(chatN ? { n: chatN } : {}) } : undefined

              if (isPartial) {
                if (!contiguous(opts, cursorElsewhere)) {
                  bestFail = { rule: 'ask_non_contiguous_options', lineIndex: optEnd, lineText: lines[optEnd] }
                } else if (top >= 0 && !question) {
                  bestFail = { rule: 'ask_empty_question', lineIndex: top, lineText: lines[top] }
                } else {
                  return {
                    screen: {
                      kind: 'question',
                      tabs: tabs.length > 1 ? tabs : [],
                      ...(singleHeader ? { header: singleHeader } : {}),
                      ...(arrowTab ? { arrowTab } : {}),
                      ...(activeTab !== undefined ? { activeTab } : {}),
                      ...(tabWrapped ? { tabWrapped } : {}),
                      question,
                      ...(questionRows.length ? { questionRows, questionScreenRows } : {}),
                      ...(screenCols > 0 ? { screenCols } : {}),
                      options: opts,
                      ...(own ? { own } : {}),
                      ...(ownDraft ? { ownDraft } : {}),
                      ...(tailDraft ? { tailDraft } : {}),
                      multi,
                      beside: besideNow,
                      ...(submitInfo ? { submit: submitInfo } : {}),
                      ...(chatInfo ? { chat: chatInfo } : {}),
                      ...(isNewTab ? { newLayout: true } : {}),
                      partial: true,
                    },
                  }
                }
              } else if (!question) {
                bestFail = { rule: 'ask_empty_question', lineIndex: top >= 0 ? top : optEnd, lineText: lines[top >= 0 ? top : optEnd] }
              } else if (!whole(opts, cursorElsewhere)) {
                bestFail = { rule: 'ask_non_contiguous_options', lineIndex: optEnd, lineText: lines[optEnd] }
              } else {
                // (Tabs of one question shown as one: a lone question.)
                return {
                  screen: {
                    kind: 'question',
                    tabs: tabs.length > 1 ? tabs : [],
                    ...(singleHeader ? { header: singleHeader } : {}),
                    ...(arrowTab ? { arrowTab } : {}),
                    ...(activeTab !== undefined ? { activeTab } : {}),
                    ...(tabWrapped ? { tabWrapped } : {}),
                    question,
                    ...(questionRows.length ? { questionRows, questionScreenRows } : {}),
                    ...(screenCols > 0 ? { screenCols } : {}),
                    options: opts,
                    ...(own ? { own } : {}),
                    ...(ownDraft ? { ownDraft } : {}),
                    ...(tailDraft ? { tailDraft } : {}),
                    multi,
                    beside: besideNow,
                    ...(submitInfo ? { submit: submitInfo } : {}),
                    ...(chatInfo ? { chat: chatInfo } : {}),
                    ...(isNewTab ? { newLayout: true } : {}),
                  },
                }
              }
            }
          }
        }
      }
    }
  }

  // (Codex's plan put to the person — plan mode, 0.167: "Implement this
  // plan?", its choices marked "›", what each does beside it, its keys
  // last.)
  const cx = lines.findLastIndex((l) => /^\s*Implement this plan\?\s*$/.test(l))
  if (cx >= 0) {
    const after = lines.slice(cx + 1)
    const opts: ScreenOption[] = []
    let last = -1
    let lastHead = 0
    let inCont = false
    const cxOptRe = /^(\s*(?:›)?\s*(\d{1,2})\.\s+)(.*?)\s*$/
    const cxFootRe = /^\s*enter (?:to )?select\b.*\besc\b/i
    const joinCodex = (a: string, b: string) => (/[A-Za-z0-9]-$/.test(a) ? a + b : a + ' ' + b)
    for (let i = 0; i < after.length; i++) {
      const l = after[i]
      const m = cxOptRe.exec(l)
      if (m) {
        const cursor = /›/.test(m[1])
        const [label, desc] = m[3].split(/\s{2,}/, 2)
        opts.push({ n: Number(m[2]), label, cursor, ...(desc ? { desc } : {}) })
        last = i
        lastHead = m[1].length
        inCont = true
        continue
      }
      if (!inCont || opts.length === 0) continue
      if (isBlankLine(l) || isRuleLine(l) || isBoxLine(l) || isScrollHint(l) || cxFootRe.test(l)) {
        inCont = false
        continue
      }
      const lead = /^\s*/.exec(l)?.[0].length ?? 0
      const part = l.trim()
      if (!part) {
        inCont = false
        continue
      }
      let betweenNext = false
      if (lead < Math.min(3, lastHead)) {
        const wantNext = opts[opts.length - 1].n + 1
        for (let j = i + 1; j < after.length; j++) {
          const nj = after[j]
          if (isBlankLine(nj) || isRuleLine(nj) || isBoxLine(nj) || isScrollHint(nj) || cxFootRe.test(nj)) break
          const nm = cxOptRe.exec(nj)
          if (nm) {
            betweenNext = Number(nm[2]) === wantNext
            break
          }
        }
      }
      if (lead >= Math.min(3, lastHead) || betweenNext) {
        const cur = opts[opts.length - 1]
        if (cur.desc) cur.desc = joinCodex(cur.desc, part)
        else cur.label = joinCodex(cur.label, part)
        last = i
        continue
      }
      inCont = false
    }
    const keys: { idx: number; line: string }[] = []
    for (let i = last + 1; i < after.length; i++) {
      const l = after[i]
      if (!isBlankLine(l) && !isRuleLine(l) && !isBoxLine(l) && !isScrollHint(l)) {
        keys.push({ idx: cx + 1 + i, line: l })
      }
    }
    if (whole(opts) && keys.length === 1 && cxFootRe.test(keys[0].line)) {
      return { screen: { kind: 'plan', options: opts } }
    }
    return {
      screen: { kind: 'unknown' },
      reason: {
        rule: 'codex_plan_bad_tail',
        lineIndex: keys[0] ? keys[0].idx : cx,
        lineText: keys[0] ? keys[0].line : lines[cx],
      },
    }
  }
  // (A plan's question, the last one on the screen, its menu last. Scope the
  // "Ready to code? / Exit plan mode?" check to the current dialog so earlier
  // chat history cannot hijack a later permission or menu dialog.)
  const asks = lines.findLastIndex((l) => /Would you like to proceed\?|Claude wants to exit plan mode/.test(l))
  let hasPlanHeaderInDialog = false
  if (asks >= 0) {
    for (let i = asks; i >= 0; i--) {
      if (/Ready to code\?|Exit plan mode\?/.test(lines[i])) {
        hasPlanHeaderInDialog = true
        break
      }
      if (i < asks) {
        const l = lines[i]
        if (/^(?:● |⏺ |❯ )/.test(l) || optionLine.test(besideAt(l))) break
        if (isUnindentedSolidPureRule(l) || isBoxTopLine(l)) {
          let fb = i + 1
          while (fb < asks && isBlankLine(lines[fb])) fb++
          if (
            fb < asks &&
            !/^(?:  |\t)/.test(lines[fb]) &&
            /^(?:Bash command|Edit file|Update file|Write file|Create file|Overwrite file|Delete file|Read file|Edit notebook|WebFetch|Web fetch|WebSearch|Web search|Fetch|NotebookEdit|MultiEdit|MCP tool|Tool call)\b/i.test(
              lines[fb].trim(),
            )
          ) {
            break
          }
        }
      }
    }
  }
  if (asks >= 0 && !lines.slice(asks + 1).some((l) => /\?\s*$/.test(l)) && hasPlanHeaderInDialog) {
    const after = lines.slice(asks + 1)
    const opts: ScreenOption[] = []
    let last = -1
    let lastHead = 0
    let inCont = false
    const claudePlanHeadRe = /^\s*(?:[↑↓]\s*)?(?:❯)?(?:\s*[↑↓])?\s*\d{1,2}\.\s+(?:\[[ ✔]\]\s+)?/
    for (let i = 0; i < after.length; i++) {
      const left = besideAt(after[i])
      const m = optionLine.exec(left)
      if (m) {
        opts.push({ n: Number(m[2]), label: m[4], cursor: !!m[1], ...(m[3] !== undefined ? { ticked: m[3] === '✔' } : {}) })
        last = i
        lastHead = claudePlanHeadRe.exec(left)?.[0].length ?? 3
        inCont = true
        continue
      }
      if (!inCont || opts.length === 0) continue
      if (
        isBlankLine(left) ||
        isRuleLine(left) ||
        isBoxLine(left) ||
        isScrollHint(left) ||
        isAskKeyHintLine(left) ||
        isStatusFooterLine(left) ||
        isPreviewCutLine(left) ||
        left.includes('❯')
      ) {
        inCont = false
        continue
      }
      const part = left.trim()
      if (!part) {
        inCont = false
        continue
      }
      if (i + 1 < after.length) {
        const nextTrim = besideAt(after[i + 1]).trim()
        if (nextTrim && (isAskKeyHintLine(`${part} ${nextTrim}`) || isAskKeyHintLine(`${part}${nextTrim}`))) {
          inCont = false
          continue
        }
      }
      const lead = /^\s*/.exec(left)?.[0].length ?? 0
      const minIndent = Math.min(3, lastHead)
      let betweenNext = false
      if (lead < minIndent) {
        const wantNext = opts[opts.length - 1].n + 1
        for (let j = i + 1; j < after.length; j++) {
          const nj = besideAt(after[j])
          if (
            isBlankLine(nj) ||
            isRuleLine(nj) ||
            isBoxLine(nj) ||
            isScrollHint(nj) ||
            isAskKeyHintLine(nj) ||
            isStatusFooterLine(nj) ||
            isPreviewCutLine(nj)
          ) {
            break
          }
          const nm = optionLine.exec(nj)
          if (nm) {
            betweenNext = Number(nm[2]) === wantNext
            break
          }
        }
      }
      if (lead >= minIndent || betweenNext) {
        const cur = opts[opts.length - 1]
        cur.label = `${cur.label} ${part}`.replace(/\s+/g, ' ').trim()
        last = i
        continue
      }
      inCont = false
    }
    const tail = checkDecorativeTail(after.slice(last + 1))
    if (whole(opts) && tail.ok) return { screen: { kind: 'plan', options: opts } }
    if (!whole(opts)) {
      bestFail = { rule: 'plan_bad_options', lineIndex: asks, lineText: lines[asks] }
    } else {
      const failOff = tail.failOffset ?? 0
      bestFail = { rule: 'plan_bad_tail', lineIndex: asks + 1 + last + 1 + failOff, lineText: tail.failLine ?? '' }
    }
  }
  return {
    screen: { kind: 'unknown' },
    reason: bestFail ?? { rule: 'no_matching_dialog', lineIndex: lines.length - 1, lineText: lines[lines.length - 1] },
  }
}

export function readAskScreen(text: string): AskScreen {
  return diagnoseAskScreen(text).screen
}

// A review page with nothing in a log to check it against: only as Claude
// Code draws one, its choices Submit answers and Cancel, its answers listed
// or it saying not all are (words a command shows above its own prompt are
// not one. review528-1, 529-3)
export const reviewAsDrawn = (s: AskScreen) =>
  s.kind === 'review' && (s.answers.length > 0 || s.incomplete) && s.options.length === 2 && /^Submit answers$/.test(s.options[0].label) && /^Cancel$/.test(s.options[1].label)

// The same words, however the screen wrapped or spaced them.
export const sameWords = (a: string, b: string) => a.replace(/\s+/g, ' ').trim() === b.replace(/\s+/g, ' ').trim()
// Legacy helper retained for exports; AskUserQuestion matching now uses
// askRowsMatch / askOptionMatches below (exact intra-line characters and
// whitespace flexibility restricted to screen row boundaries).
export const sameLoose = (a: string, b: string) => a.replace(/\s+/g, '') === b.replace(/\s+/g, '')

interface AskRowBreak {
  rowIdx: number
  hasNewline: boolean
  hadSpace: boolean
  nextWord: string
}

const ASK_CUT_SLACK = 3
const ASK_WRAP_SLACK = 3

function nonSpaceCodePoints(s: string): number {
  let n = 0
  for (const ch of s) {
    if (!/\s/.test(ch)) n++
  }
  return n
}

// Match screen rows against want: within each screen row every character
// (including exact space counts) must match verbatim (outer row whitespace
// excluded); only across row boundaries may 0, 1, or multiple whitespace chars
// (including line/paragraph breaks) be skipped. Mirrors Go's matchAskRows.
function matchAskRows(
  rows: string[],
  want: string,
  minCutRunes = 8,
): { ok: boolean; truncated: boolean; breaks: AskRowBreak[] } {
  const w = want.replace(/\r\n/g, '\n').replace(/\r/g, '\n').trim()
  if (!w) return { ok: false, truncated: false, breaks: [] }
  const clean: string[] = []
  for (const r of rows) {
    const t = r.trim()
    if (t) clean.push(t)
  }
  if (!clean.length) return { ok: false, truncated: false, breaks: [] }
  let pos = 0
  const breaks: AskRowBreak[] = []
  for (let i = 0; i < clean.length - 1; i++) {
    const row = clean[i]
    if (!w.startsWith(row, pos)) return { ok: false, truncated: false, breaks: [] }
    pos += row.length
    const wsStart = pos
    let hasNL = false
    while (pos < w.length && /\s/.test(w[pos])) {
      if (w[pos] === '\n') hasNL = true
      pos++
    }
    const hadSpace = pos > wsStart
    let nextWord = ''
    if (pos < w.length) {
      if (hadSpace) {
        let end = pos
        while (end < w.length && !/\s/.test(w[end])) end++
        nextWord = w.slice(pos, end)
      } else {
        const cp = w.codePointAt(pos)!
        nextWord = String.fromCodePoint(cp)
      }
    }
    breaks.push({ rowIdx: i, hasNewline: hasNL, hadSpace, nextWord })
  }
  const last = clean[clean.length - 1]
  if (w.slice(pos) === last) return { ok: true, truncated: false, breaks }
  for (const cut of ['…', '...']) {
    if (!last.endsWith(cut)) continue
    const head = last.slice(0, -cut.length).trimEnd()
    if (w.startsWith(head, pos)) {
      let count = nonSpaceCodePoints(head)
      for (let i = 0; i < clean.length - 1; i++) count += nonSpaceCodePoints(clean[i])
      if (count >= minCutRunes) return { ok: true, truncated: true, breaks }
    }
  }
  return { ok: false, truncated: false, breaks: [] }
}

export function askRowsMatch(rows: string[], want: string): boolean {
  return matchAskRows(rows, want).ok
}

export function askQuestionMatches(s: Extract<AskScreen, { kind: 'question' }>, want: string): boolean {
  const rows = s.questionRows?.length ? s.questionRows : [s.question]
  const res = matchAskRows(rows, want)
  if (!res.ok) return false
  if (!res.truncated) return true
  if (s.screenCols && s.screenCols > 0 && s.questionScreenRows?.length) {
    const drawn = s.questionScreenRows[s.questionScreenRows.length - 1].trimEnd()
    return wrapWidth(drawn) >= s.screenCols - ASK_CUT_SLACK
  }
  return true
}

function askOptionSplitIndentsOK(indents: number[], split: number): boolean {
  for (let i = 1; i < split; i++) {
    if (indents[i] !== indents[0]) return false
  }
  const descIndent = indents[split]
  for (let i = split + 1; i < indents.length; i++) {
    if (indents[i] !== descIndent) return false
  }
  return true
}

function askWrapBreaksFull(rows: string[], indents: number[], breaks: AskRowBreak[], effCols: number): boolean {
  if (effCols <= 0 || !breaks.length || indents.length !== rows.length) return true
  for (const b of breaks) {
    if (b.hasNewline || b.rowIdx < 0 || b.rowIdx >= rows.length || !b.nextWord) continue
    const rw = indents[b.rowIdx] + wrapWidth(rows[b.rowIdx])
    const gap = b.hadSpace ? 1 : 0
    const fit = rw + gap + wrapWidth(b.nextWord)
    if (fit < effCols - ASK_WRAP_SLACK) return false
  }
  return true
}

export function askOptionMatches(
  opt: ScreenOption,
  asked: { label: string; description?: string },
  cfg: { beside?: boolean; partial?: boolean; screenCols?: number; allLabels?: string[] } = {},
): boolean {
  const wantLabel = asked.label.trim()
  if (!wantLabel) return false
  if (cfg.beside) {
    const rows = opt.rows?.length ? opt.rows : [opt.label, ...(opt.under ? [opt.under] : [])]
    if (askRowsMatch(rows, asked.label)) return true
    if (opt.cut && rows.length === 1) {
      const start = opt.label.replace(/\s*…$/, '').trimEnd()
      const all = cfg.allLabels ?? [asked.label]
      return !!start && wantLabel.startsWith(start) && all.filter((l) => l.trim().startsWith(start)).length === 1
    }
    return false
  }
  const rawRows = opt.rows?.length ? opt.rows : [opt.label, ...(opt.desc ? [opt.desc] : [])]
  const hasIndents = !!opt.rowIndents && opt.rowIndents.length === rawRows.length
  const rows: string[] = []
  const indents: number[] = []
  for (let i = 0; i < rawRows.length; i++) {
    const t = rawRows[i].trim()
    if (t) {
      rows.push(t)
      if (hasIndents) indents.push(opt.rowIndents![i])
    }
  }
  if (!rows.length) return false
  let effCols = cfg.screenCols ?? 0
  if (effCols <= 0 && hasIndents) {
    for (let i = 0; i < rows.length; i++) {
      const w = indents[i] + wrapWidth(rows[i])
      if (w > effCols) effCols = w
    }
  }
  const wantDesc = (asked.description ?? '').trim()
  if (!wantDesc) {
    if (hasIndents) {
      for (let i = 1; i < indents.length; i++) {
        if (indents[i] !== indents[0]) return false
      }
    }
    const res = matchAskRows(rows, asked.label)
    if (!res.ok) return false
    if (hasIndents && !cfg.partial && !askWrapBreaksFull(rows, indents, res.breaks, effCols)) return false
    return true
  }
  // On a scrolled partial screen, the description beneath the last visible
  // option may be scrolled off below the viewport.
  if (cfg.partial && rows.length === 1) {
    return askRowsMatch(rows, asked.label)
  }
  for (let split = 1; split < rows.length; split++) {
    if (hasIndents && !askOptionSplitIndentsOK(indents, split)) continue
    const lbl = matchAskRows(rows.slice(0, split), asked.label)
    if (!lbl.ok || lbl.truncated) continue
    const desc = matchAskRows(rows.slice(split), asked.description!, cfg.partial ? 1 : 8)
    if (!desc.ok) continue
    if (hasIndents) {
      if (!askWrapBreaksFull(rows.slice(0, split), indents.slice(0, split), lbl.breaks, effCols)) continue
      if (!askWrapBreaksFull(rows.slice(split), indents.slice(split), desc.breaks, effCols)) continue
    }
    return true
  }
  return false
}

// Rejoin a possibly wrapped own-answer draft across its screen rows using the
// same width-aware rule as Go's joinOwnDraftRowsWithCols:
//   - Join without a space ONLY when both sides of the seam are CJK (filling
//     near the wrap margin), OR when the previous line filled the terminal
//     width and the combined token across the seam exceeds the available line
//     width (a hard-wrapped URL, long word, or emoji run).
//   - Otherwise keep a single space (when ambiguous, prefer space because
//     unmodified pre-filled drafts are submitted directly without retyping).
export function joinOwnDraft(opt: ScreenOption, screenCols = 0): string {
  const rawRows = opt.rows?.length ? opt.rows : [opt.label, ...(opt.desc ? [opt.desc] : opt.under ? [opt.under] : [])]
  const hasIndents = !!opt.rowIndents && opt.rowIndents.length === rawRows.length
  const rows: string[] = []
  const indents: number[] = []
  for (let i = 0; i < rawRows.length; i++) {
    const t = rawRows[i].trim()
    if (t) {
      rows.push(t)
      if (hasIndents) indents.push(opt.rowIndents![i])
    }
  }
  if (!rows.length) return ''
  let out = rows[0]
  for (let i = 0; i < rows.length - 1; i++) {
    const prev = rows[i]
    const next = rows[i + 1]
    const prevChars = [...prev]
    const prevLast = prevChars[prevChars.length - 1] ?? ''
    const nextFirst = String.fromCodePoint(next.codePointAt(0)!)
    const bothCJK = cjk.test(prevLast) && cjk.test(nextFirst)
    let noSpace = false
    if (bothCJK) {
      noSpace = screenCols <= 0 || !hasIndents || indents[i] + wrapWidth(prev) + wrapWidth(nextFirst) > screenCols - 4
    } else if (screenCols > 0 && hasIndents) {
      const rw = indents[i] + wrapWidth(prev)
      const avail = screenCols - indents[i]
      const spPrev = prev.search(/\S+$/)
      const prevToken = spPrev >= 0 ? prev.slice(spPrev) : prev
      const spNext = next.search(/\s/)
      const nextToken = spNext >= 0 ? next.slice(0, spNext) : next
      if (rw >= screenCols - 2 && avail > 0 && wrapWidth(prevToken) + wrapWidth(nextToken) > avail) {
        noSpace = true
      }
    }
    out += (noSpace ? '' : ' ') + next
  }
  return out
}

// Reports whether opt's continuation rows (if any) look like a soft-wrapped
// single-paragraph draft rather than an option label + separate description
// (keeps real options with descriptions from being misclassified when matched
// against a log question).
export function ownDraftLooksWrapped(opt: ScreenOption, screenCols = 0): boolean {
  const rawRows = opt.rows?.length ? opt.rows : [opt.label, ...(opt.desc ? [opt.desc] : opt.under ? [opt.under] : [])]
  const hasIndents = !!opt.rowIndents && opt.rowIndents.length === rawRows.length
  const rows: string[] = []
  const indents: number[] = []
  for (let i = 0; i < rawRows.length; i++) {
    const t = rawRows[i].trim()
    if (t) {
      rows.push(t)
      if (hasIndents) indents.push(opt.rowIndents![i])
    }
  }
  if (rows.length <= 1) return true
  // A placeholder ("Type something.") never wraps onto a second line; extra
  // rows underneath it belong to an agent choice's description.
  if (ownLabel.test(rows[0])) return false
  if (hasIndents) {
    for (let i = 1; i < indents.length; i++) {
      if (indents[i] !== indents[0]) return false
    }
  }
  let effCols = screenCols
  if (effCols <= 0 && hasIndents) {
    for (let i = 0; i < rows.length; i++) {
      const w = indents[i] + wrapWidth(rows[i])
      if (w > effCols) effCols = w
    }
  }
  if (effCols <= 0 || !hasIndents) return true
  for (let i = 0; i < rows.length - 1; i++) {
    const next = rows[i + 1]
    const firstCh = String.fromCodePoint(next.codePointAt(0)!)
    const isCjkJoin = cjk.test(rows[i].slice(-1)) || cjk.test(firstCh)
    let nextWord = firstCh
    if (!isCjkJoin) {
      const sp = next.search(/\s/)
      nextWord = sp >= 0 ? next.slice(0, sp) : next
    }
    const rw = indents[i] + wrapWidth(rows[i])
    const gap = isCjkJoin ? 0 : 1
    if (rw + gap + wrapWidth(nextWord) < effCols - ASK_WRAP_SLACK) return false
  }
  return true
}

export function isOwnPlaceholder(label: string): boolean {
  return ownLabel.test(label.trim())
}

function detectScreenOwn(
  opts: ScreenOption[],
  ctx: {
    hasChatRule: boolean
    hasVimHint: boolean
    multi: boolean
    hasSubmit: boolean
    isNewTab: boolean
    hasChatGap: boolean
    screenCols: number
  },
): { own?: number; ownDraft?: string; tailDraft?: string } {
  if (!opts.length || ctx.hasChatGap) return {}
  const last = opts[opts.length - 1]
  if (last.n < 2) return {}
  const isBare = last.rows ? last.rows.length <= 1 : !last.desc && !last.under
  // (1) Exact placeholder ("Type something." / "Type something else") with no description.
  if (ownLabel.test(last.label) && isBare) {
    return { own: last.n }
  }
  // (2) Legacy layout: divider rule directly before numbered "Chat about this"
  // sits right after the own-answer row (or after Submit on multi-select).
  if (ctx.hasChatRule) {
    const draft = joinOwnDraft(last, ctx.screenCols)
    return { own: last.n, ...(draft && !ownLabel.test(draft) ? { ownDraft: draft } : {}) }
  }
  // (3) Footer shows "ctrl+g to edit in Vim" while cursor sits on the last numbered row.
  if (ctx.hasVimHint && last.cursor) {
    const draft = joinOwnDraft(last, ctx.screenCols)
    return { own: last.n, ...(draft && !ownLabel.test(draft) ? { ownDraft: draft } : {}) }
  }
  // (4) New-style (2.1.340+) multi-select: ticked checkbox row immediately
  // before "Submit"/"Next" (legacy layouts without a "Chat about this" rule,
  // e.g. ask-multiselect-space-toggle.txt, may have no own-answer row at all).
  if (ctx.multi && ctx.hasSubmit && ctx.isNewTab && last.ticked === true && (isBare || ownDraftLooksWrapped(last, ctx.screenCols))) {
    const draft = joinOwnDraft(last, ctx.screenCols)
    return { own: last.n, ...(draft && !ownLabel.test(draft) ? { ownDraft: draft } : {}) }
  }
  // (5) Screen alone cannot tell, but record a candidate draft on the last row
  // when its wrapping looks like a single-paragraph input so log-assisted
  // matching (askOn) can identify it when the log has last.n - 1 options.
  if (isBare || ownDraftLooksWrapped(last, ctx.screenCols)) {
    const draft = joinOwnDraft(last, ctx.screenCols)
    if (draft && !ownLabel.test(draft)) {
      return { tailDraft: draft }
    }
  }
  return {}
}
