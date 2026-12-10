// Unified decorative-line predicates for terminal screen parsers
// (askScreen.ts, menu.ts, noticeDialog.ts).
//
// Policy: "lenient on decoration, strict on content".
// Decorative chrome (blank lines, horizontal divider rules, titled borders
// embedding a session name or heading, box-drawing borders, scroll indicators,
// and known key-hint lines) may appear before a dialog title or after a menu
// without causing the screen to fall back to the raw terminal. Any line that
// is neither decorative nor valid dialog content still rejects the screen.
//
// Kept in exact semantic parity with internal/convo/screen_decor.go.

const pureRuleRe = /^[ \t]*[─━╌┄┈▔]{8,}[ \t]*$/
const solidPureRuleRe = /^[ \t]*[─━▔]{8,}[ \t]*$/
const unindentedSolidPureRuleRe = /^ ?[─━▔]{8,}[ \t]*$/
const dashedRuleRe = /^[ \t]*[╌┄┈]{8,}[ \t]*$/
const titledRuleRe = /^[ \t]*(?:[─━╌┄┈▔]{2,}.*[─━╌┄┈▔]|[─━╌┄┈▔].*[─━╌┄┈▔]{2,})[ \t]*$/
const solidTitledRuleRe = /^[ \t]*(?:[─━▔]{2,}.*[─━▔]|[─━▔].*[─━▔]{2,})[ \t]*$/

const pureBoxLineRe = /^[ \t]*[│┃╭╮╰╯┌┐└┘├┤┣┫─━╌┄┈▔][ \t│┃╭╮╰╯┌┐└┘├┤┣┫─━╌┄┈▔]*$/
const framedTitledBoxRe = /^[ \t]*[╭┌╰└├┣][─━╌┄┈▔]+.*[─━╌┄┈▔]+[╮┐╯┘┤┫][ \t]*$/
const boxTopRe = /^[ \t]*[╭┌][─━]{4,}[╮┐][ \t]*$/
const boxTopTitledRe = /^[ \t]*[╭┌][─━]+.*[─━]+[╮┐][ \t]*$/
const boxBotRe = /^[ \t]*[╰└][─━]{4,}[╯┘][ \t]*$/
const boxBotTitledRe = /^[ \t]*[╰└][─━]+.*[─━]+[╯┘][ \t]*$/

const scrollHintRe = /^[↑↓]\s+\d+\s+more\s+lines?$/i
const previewCutRe = /^\s*[├┣─━][─━\s]*✂\uFE0F?[─━\s]*\d+\s+lines?\s+hidden[─━\s]*[┤┫─━]\s*$/i
const numberedOptCheckRe = /^\s*(?:[↑↓]\s*)?(?:❯)?(?:\s*[↑↓])?\s*\d{1,2}\.\s+/
const cursorMenuRowRe = /^[\s│|]*(?:[↑↓]\s*)?[❯›](?:\s*[↑↓])?\s*([1-9][0-9]?)[.)]\s+\S/
const anyMenuRowRe = /^[\s│|]*(?:[↑↓]\s*)?(?:[❯›])?(?:\s*[↑↓])?\s*([1-9][0-9]?)[.)]\s+\S/
const turnBoundaryRe = /^(?:● |⏺ |[❯›] (?!\d{1,2}[.)]\s))/
const bgFooterRe = /[0-9]+ background (?:task|agent|shell)s?|[0-9]+ local agents?|↓ to manage|ctrl\+o to expand|ctrl\+t to hide/
const bgStatusRe = /│.*(?:Ctx |\$[0-9])|(?:Ctx |\$[0-9]).*│/
const bgModeRe = /^[ \t]*(?:⏵|⏸|\? for shortcuts|Tip:[ \t])/

const askHintSegments = [
  /^shift\+tab to approve with this feedback$/i,
  /^ctrl\+g to edit in Vim$/i,
  /^Enter to (?:select|confirm|submit)$/i,
  /^(?:[↑↓←→/]+|Tab\/Arrow keys|Arrow keys)\s+to (?:navigate|switch)$/i,
  /^Tab to (?:switch questions|amend)$/i,
  /^Space to toggle$/i,
  /^n to add notes$/i,
  /^Esc to cancel$/i,
]

export const stripBar = (l: string): string => l.replace(/^\s*\u2502\s?/, '').trim()

export const isBlankLine = (l: string): boolean => !l.trim()

export const isPureRule = (l: string): boolean => pureRuleRe.test(l)

export const isSolidPureRule = (l: string): boolean => solidPureRuleRe.test(l)

export const isUnindentedSolidPureRule = (l: string): boolean => unindentedSolidPureRuleRe.test(l)

export const isDashedRule = (l: string): boolean => dashedRuleRe.test(l)

// Border rule with an embedded title/session name/hint between horizontal rule
// characters (e.g. "────… Acme 团队内部博客系统 ─"). Excludes cursor (❯) and
// preview truncation dividers (✂).
export const isTitledRule = (l: string): boolean =>
  !l.includes('❯') && !l.includes('✂') && titledRuleRe.test(l)

export const isSolidTitledRule = (l: string): boolean =>
  !l.includes('❯') && !l.includes('✂') && solidTitledRuleRe.test(l)

export const isRuleLine = (l: string): boolean => isPureRule(l) || isTitledRule(l)

export const isSolidRuleLine = (l: string): boolean => isSolidPureRule(l) || isSolidTitledRule(l)

export const isBoxLine = (l: string): boolean =>
  !l.includes('❯') && !l.includes('✂') && (pureBoxLineRe.test(l) || framedTitledBoxRe.test(l))

export const isBoxTopLine = (l: string): boolean =>
  !l.includes('❯') && !l.includes('✂') && (boxTopRe.test(l) || boxTopTitledRe.test(l))

export const isBoxBotLine = (l: string): boolean =>
  !l.includes('❯') && !l.includes('✂') && (boxBotRe.test(l) || boxBotTitledRe.test(l))

export const isScrollHint = (l: string): boolean => scrollHintRe.test(stripBar(l))

export const isPreviewCutLine = (l: string): boolean => previewCutRe.test(l)

export const isAskKeyHintLine = (l: string): boolean => {
  const s = l.trim()
  if (!s || s.includes('❯')) return false
  // Plan dialogs may append a plan file path (which can contain spaces) after "ctrl+g to edit in Vim · ".
  if (/^ctrl\+g to edit in Vim(?: [·•] \S.*)?$/i.test(s)) return true
  const parts = s.split(/\s*[·•]\s*/).filter(Boolean)
  return parts.length > 0 && parts.every((p) => askHintSegments.some((h) => h.test(p)))
}

// Claude Code bottom status bar / mode bar / background-task footer lines
// (exact parity with internal/convo/screen_decor.go IsStatusFooterLine and
// steadyAwk isbgfoot).
export const isStatusFooterLine = (l: string): boolean => {
  if (l.includes('❯') || numberedOptCheckRe.test(l)) return false
  return bgModeRe.test(l) || bgFooterRe.test(l) || bgStatusRe.test(l)
}

// Reports whether another cursor-marked numbered menu block (e.g. a quoted
// dialog in a question body: "❯ 1. ..." adjacent to "  2. ...") appears above
// beforeIdx without an intervening assistant/user turn boundary.
export function hasEarlierCursorMenu(lines: string[], beforeIdx: number): boolean {
  const lim = Math.max(0, beforeIdx - 60)
  for (let i = beforeIdx - 1; i >= lim; i--) {
    const l = lines[i]
    if (turnBoundaryRe.test(l)) break
    const cm = cursorMenuRowRe.exec(l)
    if (!cm) continue
    const num = Number(cm[1])
    // Confirm an adjacent numbered option row (num-1 or num+1) exists nearby
    // below beforeIdx so a single prose line never false-triggers.
    const lo = Math.max(lim, i - 6)
    const hi = Math.min(beforeIdx - 1, i + 6)
    for (let j = lo; j <= hi; j++) {
      if (j === i) continue
      const om = anyMenuRowRe.exec(lines[j])
      if (om) {
        const n2 = Number(om[1])
        if ((j < i && n2 === num - 1) || (j > i && n2 === num + 1)) {
          return true
        }
      }
    }
  }
  return false
}

// Unified decorative-line predicate: blank lines, pure/titled horizontal rules,
// box-drawing borders, scroll indicators, and known Ask/Review/Plan key hints.
export const isDecorativeLine = (l: string): boolean =>
  isBlankLine(l) || isRuleLine(l) || isBoxLine(l) || isScrollHint(l) || isAskKeyHintLine(l)

export interface DecorativeTailResult {
  ok: boolean
  failOffset?: number // 0-based index into rest
  failLine?: string
}

// Checks that every line in a dialog footer (after the last menu option or
// starting at a key-hint line) is decorative or a known Claude Code status
// bar row, allowing a single key-hint bar to wrap across up to 3 lines while
// strictly rejecting any other non-decorative text.
export function checkDecorativeTail(rest: string[], maxLines = 12): DecorativeTailResult {
  if (rest.length > maxLines) {
    return { ok: false, failOffset: maxLines, failLine: rest[maxLines] }
  }
  const rem: { idx: number; text: string }[] = []
  for (let i = 0; i < rest.length; i++) {
    const l = rest[i]
    if (isDecorativeLine(l) || isStatusFooterLine(l)) continue
    rem.push({ idx: i, text: l })
  }
  if (rem.length === 0) return { ok: true }
  if (rem.length <= 3 && rem.every((r) => !r.text.includes('❯') && !numberedOptCheckRe.test(r.text))) {
    const parts = rem.map((r) => r.text.trim())
    if (isAskKeyHintLine(parts.join(' ')) || isAskKeyHintLine(parts.join(''))) {
      return { ok: true }
    }
  }
  return { ok: false, failOffset: rem[0].idx, failLine: rem[0].text }
}
