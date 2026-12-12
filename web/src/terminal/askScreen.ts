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
  stripBar,
} from './screenDecor'

export interface ScreenOption {
  n: number // its number, the key that moves to it (or picks it)
  label: string
  cursor: boolean // the one the cursor is on (❯)
  cut?: boolean // (previews beside) its words ran to its column's edge: more of it may be on the next line
  under?: string // (previews beside) what its column has under it, to the next choice: the rest of a long label
  ticked?: boolean // (a choice of many) [✔]
  desc?: string // (nothing beside) the lines drawn under it, indented: its description
}

export type AskScreen =
  | {
      kind: 'question'
      tabs: { label: string; answered: boolean }[] // (none for a lone question, or when scrolled off)
      question: string
      options: ScreenOption[] // its choices (visible window when partial), then "Type something" (own: its number)
      own?: number
      multi: boolean // ticks
      beside: boolean // previews beside: a number only moves the cursor
      submit?: { cursor: boolean; label?: string } // (a choice of many) the line that goes on ("Submit" or "Next")
      partial?: boolean // header/question or some choices scrolled off (matched against the log only)
    }
  | { kind: 'review'; answers: { question: string; answer: string }[]; incomplete: boolean; compact?: boolean; options: ScreenOption[] }
  | { kind: 'plan'; options: ScreenOption[] }
  | { kind: 'unknown' }

const optionLine = /^\s*(?:[↑↓]\s*)?(❯)?(?:\s*[↑↓])?\s*(\d{1,2})\.\s+(?:\[( |✔)\]\s+)?(.*?)\s*$/
const scrolledOptLine = /^\s*[↑↓]\s*\d{1,2}\.\s+/
const chatLine = /^\s*(?:(\d{1,2})\.\s+)?Chat about this\s*$/i
const multiTabLine = /^\s*←\s+(?:[☐☒☑]\s+\S.*?\s+)+[✔✓]\s+Submit(?:\s+→)?\s*$/
const submitTabLine = /^\s*(?:←\s+)?(?:[☐☒]\s+\S.*?\s*)+[✔✓]\s+Submit(?:\s+→)?\s*$/
const loneTabLine = /^\s*[☐☒]\s+\S.*$/
const newMultiTabLine = /^[ \t]*Ask[ \t]{2,}\S.*?[ \t]{2,}Submit[ \t]*$/
const newLoneTabLine = /^[ \t]*Ask[ \t]+·[ \t]+\S.*$/
const isMultiTabLine = (l: string) => multiTabLine.test(l) || submitTabLine.test(l) || newMultiTabLine.test(l)
const isTabLine = (l: string) => isMultiTabLine(l) || loneTabLine.test(l) || newLoneTabLine.test(l)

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
function findTabTop(lines: string[], hint: number): number {
  const ruled = (i: number) => {
    for (let j = i - 1; j >= 0; j--) if (!isBlankLine(lines[j])) return isRuleLine(lines[j]) || isBoxTopLine(lines[j])
    return false
  }
  const latest = (ok: (l: string, i: number) => boolean) => lines.findLastIndex((l, i) => i < hint && ok(l, i))
  const endsBetween = (a: number, b: number, choices: boolean) =>
    lines.slice(a + 1, b).some((l) => isRuleLine(l) || isBoxTopLine(l) || /^\s*Review your answers\s*$/.test(l) || isAskKeyHintLine(l) || (choices && optionLine.test(besideAt(l))))
  const under = latest((l, i) => isTabLine(l) && ruled(i))
  const bar = latest((l) => multiTabLine.test(l) || newMultiTabLine.test(l))
  if (under >= 0) return bar > under && endsBetween(under, bar, false) ? bar : under
  const top = latest((l) => isTabLine(l))
  if (bar < 0 || bar === top) return top
  return endsBetween(bar, top, true) ? top : bar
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

function lastLines(text: string): string[] {
  const lines = text.replace(/\r/g, '').split('\n')
  while (lines.length && !lines[lines.length - 1].trim()) lines.pop()
  return lines.slice(-60)
}

// (beside: previews drawn beside the choices, so a label too long for its
// column goes on, wrapped, under it. That line is not taken in — it could
// as well be some other line — but the choice is marked cut where its words
// ran to the column's edge, and is then known by its start: see askCard.)
function options(lines: string[], beside = false): ScreenOption[] {
  const out: ScreenOption[] = []
  let optIndent = -1
  for (const l of lines) {
    const m = optionLine.exec(besideAt(l))
    if (!m) {
      const last = out[out.length - 1]
      const left = besideAt(l)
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
      }
      continue
    }
    if (optIndent < 0) optIndent = l.indexOf(m[2] + '.')
    out.push({ n: Number(m[2]), label: m[4], cursor: !!m[1], ...(m[3] !== undefined ? { ticked: m[3] === '✔' } : {}), ...(beside && edge(l) ? { cut: true } : {}) })
  }
  return out
}

// (Nothing beside: the choices, each with the lines under it, indented
// past its number, as its description — a label too long for a line goes
// on there too, read as of the description: its words all shown still.)
function described(lines: string[]): ScreenOption[] {
  const out: ScreenOption[] = []
  let indent = 0
  for (const l of lines) {
    const m = optionLine.exec(l)
    if (m) {
      out.push({ n: Number(m[2]), label: m[4], cursor: !!m[1], ...(m[3] !== undefined ? { ticked: m[3] === '✔' } : {}) })
      indent = l.indexOf(m[2] + '.')
      continue
    }
    const last = out[out.length - 1]
    const words = l.trim()
    if (!last || !words || /^(❯\s*)?(?:Submit|Next)$/.test(words) || /^(?:❯\s*)?(?:\d{1,2}\.\s+)?Chat about this$/i.test(words) || isScrollHint(l) || isPreviewCutLine(words) || l.search(/\S/) <= indent) continue
    last.desc = last.desc ? last.desc + ' ' + words : words
  }
  return out
}

// What Claude Code said above its question on the screen, since the
// person's last message there (its lines as drawn, "●" not kept): shown
// with a question its log does not have yet (see askCard's screenCall).
// None where the screen does not show where it began.
export function askLead(text: string): string[] {
  const lines = lastLines(text)
  const hint = lines.findLastIndex((_, i) => isQuestionHintAt(lines, i))
  const top = hint >= 0 ? findTabTop(lines, hint) : -1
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

const isQuestionHintAt = (lines: string[], i: number) => {
  const l = lines[i]
  if (!l || l.includes('❯')) return false
  if (!/(?:Enter to (?:select|submit|confirm)|(?:[↑↓←→/]+|Tab\/Arrow keys|Arrow keys)\s+to navigate)/i.test(l)) return false
  const win = l + ' ' + (lines[i + 1] ?? '') + ' ' + (lines[i + 2] ?? '')
  return /(?:Enter to (?:select|submit|confirm)|Space to toggle)/i.test(win) && /(?:to navigate|Space to toggle)/i.test(win)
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
    if (rest.some((l) => isTabLine(l))) return parseCompactReview(lines)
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
  const tabIdx = lines.findLastIndex((l) => newMultiTabLine.test(l))
  if (tabIdx < 0) return { screen: null }
  const rest = lines.slice(tabIdx + 1)
  if (rest.some((l) => isTabLine(l))) return { screen: null }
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
        lineIndex: tabIdx + 1 + firstOpt + last + 1 + failOff,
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
    return { screen: null, fail: { rule: 'review_non_summary_line', lineIndex: tabIdx + 1 + sIdx, lineText: raw } }
  }
  if (!answers.length) {
    return { screen: null, fail: { rule: 'review_empty_summary', lineIndex: tabIdx, lineText: lines[tabIdx] } }
  }
  const incomplete = answers.some((a) => /^Not answered$/i.test(a.answer.trim()))
  return { screen: { kind: 'review', answers, incomplete, compact: true, options: opts } }
}

export function diagnoseAskScreen(text: string): { screen: AskScreen; reason?: AskScreenFailure } {
  const lines = lastLines(text)
  if (!lines.length) return { screen: { kind: 'unknown' }, reason: { rule: 'empty_screen', lineIndex: -1, lineText: '' } }
  // Check the review page first so a review screen carrying both the tab bar
  // and "Enter to select · ... navigate ..." is not hijacked as a question.
  const reviewed = parseReview(lines)
  if (reviewed.screen) return { screen: reviewed.screen }
  let bestFail: AskScreenFailure | undefined = reviewed.fail

  // (The key hints, last: wrapped on a narrow screen, followed only by decorative chrome.)
  let hint = lines.findLastIndex((_, i) => isQuestionHintAt(lines, i))
  while (hint > 0 && isQuestionHintAt(lines, hint - 1)) hint--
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
      const top = findTabTop(lines, hint)
      // Strip trailing footer chrome between the options and the key hint:
      // blank lines, scroll notes ("↑ 7 more lines"), box bottom borders,
      // non-cursor "Chat about this", and the divider rule directly above "Chat about this".
      let optEnd = hint - 1
      let sawFooterScroll = false
      let chatN: number | undefined
      let sawChat = false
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
        if (!l.includes('❯') && chatLine.test(l)) {
          const cm = chatLine.exec(l)!
          if (cm[1]) chatN = Number(cm[1])
          sawChat = true
          optEnd--
          continue
        }
        if (sawChat && isRuleLine(l)) {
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
        let optBlock: string[] | null = null
        let headLines: string[] = []

        if (top >= 0) {
          if (optEnd <= top) {
            bestFail = { rule: 'ask_no_options', lineIndex: top, lineText: lines[top] }
          } else {
            tabs = parseTabs(lines[top])
            const body = lines.slice(top + 1, optEnd + 1)
            // Walk bottom-up from the key hint to locate the real contiguous
            // option block instead of grabbing an earlier quoted menu in the
            // question body.
            let first = -1
            let wantNum = 0
            let nonContig = -1
            for (let i = body.length - 1; i >= 0; i--) {
              if (isRuleLine(body[i]) || isBoxTopLine(body[i])) {
                if (wantNum > 0) break
                continue
              }
              const m = optionLine.exec(besideAt(body[i]))
              if (!m) continue
              const num = Number(m[2])
              if (wantNum === 0) {
                wantNum = num
                first = i
              } else if (num === wantNum - 1) {
                wantNum = num
                first = i
              } else {
                nonContig = top + 1 + i
                break
              }
              if (wantNum === 1) break
            }
            if (nonContig >= 0) {
              bestFail = { rule: 'ask_non_contiguous_options', lineIndex: nonContig, lineText: lines[nonContig] }
            } else if (first <= 0) {
              bestFail = { rule: 'ask_no_options', lineIndex: top, lineText: lines[top] }
            } else {
              const firstAbs = top + 1 + first
              const earlierCursorInBody = body.slice(0, first).some((l) => {
                const m = optionLine.exec(besideAt(l))
                return !!m && !!m[1]
              })
              if (earlierCursorInBody || hasEarlierCursorMenu(lines, firstAbs)) {
                bestFail = { rule: 'ask_multiple_menus', lineIndex: firstAbs, lineText: lines[firstAbs] }
              } else {
                headLines = body.slice(0, first)
                optBlock = body.slice(first)
                // (A long question is drawn with a bar at its left, "│", on each line.)
                question = headLines
                  .filter((l) => !isRuleLine(l) && !isBoxLine(l))
                  .map(stripBar)
                  .filter((l) => !!l && !isScrollHint(l))
                  .reduce(joinWrapped, '')
              }
            }
          }
        } else {
          // Tab header (and possibly question text) scrolled off the top.
          // Scan backwards from optEnd up to any dialog boundary (rule, review, or earlier hint).
          let start = optEnd
          while (
            start >= 0 &&
            !isRuleLine(lines[start]) &&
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
          for (let i = region.length - 1; i >= 0; i--) {
            const m = optionLine.exec(besideAt(region[i]))
            if (!m) continue
            const num = Number(m[2])
            if (wantNum === 0) {
              wantNum = num
              first = i
            } else if (num === wantNum - 1) {
              wantNum = num
              first = i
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
          } else if (hasEarlierCursorMenu(lines, start + 1 + first)) {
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
          if (isSubmitMenu && (top < 0 || newMultiTabLine.test(lines[top]) || headLines.some((l) => /^\s*Review your answers\s*$/.test(l)))) {
            bestFail = bestFail ?? { rule: 'ask_submit_menu_without_review', lineIndex: optEnd, lineText: lines[optEnd] }
          } else {
            const sub = optBlock.find((l) => /^\s*(❯\s*)?(Submit|Next)\s*$/.test(besideAt(l)))
            const subMatch = sub ? /^\s*(❯\s*)?(Submit|Next)\s*$/.exec(besideAt(sub)) : null
            const subCursor = !!subMatch && !!subMatch[1]
            const subLabel = subMatch?.[2]
            const submitInfo = sub ? { cursor: subCursor, ...(subLabel && subLabel !== 'Submit' ? { label: subLabel } : {}) } : undefined

            let badAfterLastOpt = -1
            if (top < 0 && !besideNow) {
              const lastOptIdx = optBlock.findLastIndex((l) => optionLine.test(l))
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
              const own = opts.find((o) => ownLabel.test(o.label))?.n
              const hasScrollArrow = optBlock.some((l) => scrolledOptLine.test(besideAt(l)))
              const hasChatGap = chatN !== undefined && opts.length > 0 && chatN > opts[opts.length - 1].n + 1
              const isPartial = top < 0 || !whole(opts, subCursor) || hasScrollArrow || hasChatGap || (sawFooterScroll && own === undefined)

              if (isPartial) {
                if (!contiguous(opts, subCursor)) {
                  bestFail = { rule: 'ask_non_contiguous_options', lineIndex: optEnd, lineText: lines[optEnd] }
                } else if (top >= 0 && !question) {
                  bestFail = { rule: 'ask_empty_question', lineIndex: top, lineText: lines[top] }
                } else {
                  const multi = opts.some((o) => o.ticked !== undefined)
                  return {
                    screen: {
                      kind: 'question',
                      tabs: tabs.length > 1 ? tabs : [],
                      question,
                      options: opts,
                      ...(own ? { own } : {}),
                      multi,
                      beside: besideNow,
                      ...(submitInfo ? { submit: submitInfo } : {}),
                      partial: true,
                    },
                  }
                }
              } else if (!question) {
                bestFail = { rule: 'ask_empty_question', lineIndex: top >= 0 ? top : optEnd, lineText: lines[top >= 0 ? top : optEnd] }
              } else if (!whole(opts, subCursor)) {
                bestFail = { rule: 'ask_non_contiguous_options', lineIndex: optEnd, lineText: lines[optEnd] }
              } else {
                const multi = opts.some((o) => o.ticked !== undefined)
                // (Tabs of one question shown as one: a lone question.)
                return {
                  screen: {
                    kind: 'question',
                    tabs: tabs.length > 1 ? tabs : [],
                    question,
                    options: opts,
                    ...(own ? { own } : {}),
                    multi,
                    beside: besideNow,
                    ...(submitInfo ? { submit: submitInfo } : {}),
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
    const keys = after.slice(last + 1).filter((l) => !isBlankLine(l) && !isRuleLine(l) && !isBoxLine(l) && !isScrollHint(l))
    if (whole(opts) && keys.length === 1 && cxFootRe.test(keys[0])) {
      return { screen: { kind: 'plan', options: opts } }
    }
    return {
      screen: { kind: 'unknown' },
      reason: { rule: 'codex_plan_bad_tail', lineIndex: cx + 1 + last + 1, lineText: keys[0] ?? lines[cx] },
    }
  }
  // (A plan's question, the last one on the screen, its menu last.)
  const asks = lines.findLastIndex((l) => /Would you like to proceed\?|Claude wants to exit plan mode/.test(l))
  if (asks >= 0 && !lines.slice(asks + 1).some((l) => /\?\s*$/.test(l)) && lines.slice(0, asks + 1).some((l) => /Ready to code\?|Exit plan mode\?/.test(l))) {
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
// The same, spaces not counted at all (a line broken within a word, as a
// long path is, puts a space in it when joined): only where nothing else it
// could be is the same so (see askCard's askOn).
export const sameLoose = (a: string, b: string) => a.replace(/\s+/g, '') === b.replace(/\s+/g, '')
