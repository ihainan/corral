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
const turnBoundaryRe = /^(?:● |⏺ |• |■ |[❯›] (?!\d{1,2}[.)]\s))/
const bgFooterRe = /[0-9]+ background (?:task|agent|shell)s?|[0-9]+ local agents?|↓ to manage|ctrl\+o to expand|ctrl\+t to hide/
const bgStatusRe = /│.*(?:Ctx |\$[0-9])|(?:Ctx |\$[0-9]).*│/
const bgModeRe = /^[ \t]*(?:⏵|⏸|\? for shortcuts|Tip:[ \t])/

// Active dialog top-anchor patterns (exact parity with internal/convo/screen_decor.go).
const boxSideRe = /^[ \t]*│(.*?)│[ \t]*$/
const gutterLineRe = /^[ \t]*│ ?/
const reviewHeadRe = /^[ \t]*Review your answers[ \t]*$/
const overlinePureRe = /^ ?▔{8,}[ \t]*$/
const overlineBarRe = /^ ?▔{2,}.*▔+[ \t]*$/
const overlineTailRe = /^ ?[^ \t].*[ \t]▔+[ \t]*$/
const dialogTitleRe = /^[ \t]*[A-Z][A-Za-z0-9 ,-]{2,}\?[ \t]*$/
const subagentSuffixRe = /\s+·\s+from the (.+?) agent$/i
const permConfirmQRe = /^(?:do you want to|would you like to|allow\s+\S|run\s+(?:this\s+)?command\??$)\b.*[?？]\s*$/i
const dialogTopHeadRe =
  /^(?:bash command|edit file|update file|write file|create file|overwrite file|delete file|read file|edit notebook|webfetch|web fetch|websearch|web search|fetch|notebookedit|multiedit|mcp tool|tool call|command|file edit|shell command|run command|requesting permission for:?|(?:reason|safety check|warning):|(?:allow\s+)?(?:running\s+|run\s+|execute\s+)?this\s+command\??$|run\s+command\??$|ready\s+to\s+code\?$|exit\s+plan\s+mode\?$|implement\s+this\s+plan\?$|accessing\s+workspace:?$|folder\s+access:?$|do\s+you\s+trust\b|trust\s+this\s+folder\?(?:\s|$)|(?:[✨⚡⬆]\s*)?update\s+available\b|(?:[✨⚡⬆]\s*)?(?:codex\s+just\s+got\s+an\s+upgrade|model\s+migration|new\s+model\s+available|introducing\s+\S.*\bmodel\b)|(?:please\s+(?:sign|log)\s+in(?:\s+again)?|sign\s+in\s+(?:to\s+(?:continue|claude|codex|antigravity)|with\s+(?:chatgpt|openai|claude|anthropic|google|api\s+key|device\s+code|browser)|required|expired)|log\s+in\s+(?:to\s+(?:continue|claude|codex|antigravity)|again|required)|(?:select|choose)\s+(?:a\s+)?login\s+method)\b|let['’]s\s+get\s+started\b|choose\s+the\s+text\s+style\b|select\s+a\s+theme\b|welcome\s+to\s+claude\b|are\s+you\s+sure\s+you\s+want\s+to\s+(?:exit|quit|leave)\b|(?:exit|quit|leave)\s+claude(?:\s+code)?\??$|(?:△\s*)?permission\s+required\b)/i
const rulelessAgyHeadRe = /^(?:(?:allow\s+)?(?:running\s+|run\s+|execute\s+)?this\s+command\??$|run\s+command\??$|requesting\s+permission\s+for:?$)/i
const agyReasonRe = /^(?:reason|safety\s+check|warning):/i
const codexPlanHeaderRe = /^implement\s+this\s+plan\?$/i
const codexKnownHeaderRe =
  /^(?:would\s+you\s+like\s+to\s+(?:run\s+the\s+following\s+command|make\s+the\s+following\s+edits|proceed|allow\s+.+|grant\s+.+|apply\s+.+)\?$|questions?\s+\d+\/\d+\b|folder\s+access:?$|trust\s+this\s+folder\?(?:\s|$)|(?:[✨⚡⬆]\s*)?update\s+available\b|(?:[✨⚡⬆]\s*)?(?:codex\s+just\s+got\s+an\s+upgrade|model\s+migration|new\s+model\s+available|introducing\s+\S.*\bmodel\b)|(?:please\s+(?:sign|log)\s+in(?:\s+again)?|sign\s+in\s+(?:to\s+(?:continue|codex)|with\s+(?:chatgpt|openai|api\s+key|device\s+code|browser)|required|expired)|log\s+in\s+(?:to\s+(?:continue|codex)|again|required)|(?:select|choose)\s+(?:a\s+)?login\s+method)\b)/i
const codexProceedOnlyRe = /^would\s+you\s+like\s+to\s+proceed\?$/i
const codexBodyFieldRe = /^(?:\$ |(?:Environment|Reason|Permission rule|Description|Destination):)/
const codexCursorLineRe = /^[\s│|]*(?:[↑↓]\s*)?›(?:\s*[↑↓])?\s*[1-9][0-9]?[.)]\s+\S/
const codexFooterHintRe =
  /(?:press\s+)?(?:tab|enter|esc|space|\^c|ctrl\+[a-z]|←\/→|↑\/↓)\s+(?:to\s+)?(?:add\s+notes|submit(?:\s+(?:all|answer))?|navigate(?:\s+questions)?|interrupt|confirm|continue|cancel|skip|quit|exit|dismiss|go\s+back|back|select(?:\s+(?!or\b)(?!esc\b)[a-z]+){0,3})\b/gi
const askMultiTabRe = /^[ \t]*(?:←[ \t]+)?(?:[☐☒☑✔✓][ \t]+\S.*?[ \t]+)+[✔✓][ \t]+Submit(?:[ \t]+→)?[ \t]*$/
const askArrowTabRe = /^[ \t]*←[ \t]+[☐☒☑✔✓][ \t]+\S.*→[ \t]*$/
const askLoneTabRe = /^[ \t]*[☐☒☑][ \t]+\S.*$/
const askNewMultiTabRe = /^[ \t]*Ask[ \t]{2,}\S.*?[ \t]{2,}Submit[ \t]*$/
const askNewMultiTabStartRe = /^[ \t]*Ask[ \t]{2,}\S/
const askNewTabSubmitEndRe = /^[ \t]*(?:\S.*?[ \t]{2,})?Submit[ \t]*$/
const askLegacyMultiTabStartRe = /^[ \t]*(?:←[ \t]+)?[☐☒☑✔✓][ \t]+\S/
const askLegacyTabContRe = /^[ \t]*[☐☒☑✔✓][ \t]+\S/
const askLegacyTabSubmitEndRe = /^[ \t]*(?:[☐☒☑✔✓][ \t]+\S.*?[ \t]+)?[✔✓][ \t]+Submit(?:[ \t]+→)?[ \t]*$/
const askNewLoneTabRe = /^[ \t]*Ask[ \t]+·[ \t]+\S.*$/
const askChatLineRe = /^[ \t]*(?:(?:\d{1,2})\.\s+)?Chat about this[ \t]*$/i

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
  if (!s || s.includes('❯') || /^[·•]|[·•]$/.test(s)) return false
  // Plan dialogs may append a plan file path (which can contain spaces) after "ctrl+g to edit in Vim · ".
  if (/^ctrl\+g to edit in Vim(?: [·•] (?:[~./\\]|[A-Za-z]:\\)\S.*)?$/i.test(s)) return true
  const parts = s.split(/\s*[·•]\s*/).filter(Boolean)
  return parts.length > 0 && parts.every((p) => askHintSegments.some((h) => h.test(p)))
}

export function matchWrappedAskKeyHint(parts: string[]): string | null {
  if (!parts.length) return null
  if (parts.length === 1) return isAskKeyHintLine(parts[0]) ? parts[0] : null
  const sp = parts.join(' ')
  if (isAskKeyHintLine(sp)) return sp
  const tight = parts.join('')
  if (isAskKeyHintLine(tight)) return tight
  const seams = parts.length - 1
  if (seams <= 5) {
    const combos = 1 << seams
    for (let mask = 1; mask < combos - 1; mask++) {
      let s = parts[0]
      for (let i = 0; i < seams; i++) {
        s += ((mask >> i) & 1 ? ' ' : '') + parts[i + 1]
      }
      if (isAskKeyHintLine(s)) return s
    }
  }
  return null
}

// Claude Code bottom status bar / mode bar / background-task footer lines
// (exact parity with internal/convo/screen_decor.go IsStatusFooterLine and
// steadyAwk isbgfoot).
export const isStatusFooterLine = (l: string): boolean => {
  if (l.includes('❯') || numberedOptCheckRe.test(l)) return false
  return bgModeRe.test(l) || bgFooterRe.test(l) || bgStatusRe.test(l)
}

function stripBoxSide(l: string): string {
  const m = boxSideRe.exec(l)
  return m ? m[1] : l
}

function isIndented2(s: string): boolean {
  return s.startsWith('  ') || s.startsWith('\t')
}

function isWrappedTabContOK(raw: string): boolean {
  const s = stripBoxSide(raw)
  if (isBlankLine(s) || s.includes('❯') || gutterLineRe.test(s)) return false
  if (isRuleLine(s) || isBoxLine(s) || isScrollHint(s)) return false
  if (anyMenuRowRe.test(s) || askChatLineRe.test(s) || reviewHeadRe.test(s) || isAskKeyHintLine(s)) return false
  return true
}

function isValidNewTabSegment(s: string): number {
  const t = s.trim()
  if (!t) return 0
  const parts = t.split(/[ \t]{2,}/)
  let n = 0
  for (const part of parts) {
    const lbl = part.trim().replace(/[ \t]+[✔✓]$/, '').trim()
    if (!lbl || lbl === '✔' || lbl === '✓' || [...lbl].length > 48) return -1
    n++
  }
  return n > 0 ? n : -1
}

function isAskTabBarAt(lines: string[], start: number, endLimit: number): boolean {
  if (start < 0 || start >= endLimit || start >= lines.length) return false
  const firstRaw = stripBoxSide(lines[start])
  const baseFirst = firstRaw.replace(subagentSuffixRe, '').trimEnd()
  if (
    askNewMultiTabRe.test(baseFirst) ||
    askNewLoneTabRe.test(baseFirst) ||
    askMultiTabRe.test(baseFirst) ||
    askArrowTabRe.test(baseFirst)
  ) {
    return true
  }
  const lim = Math.min(endLimit, lines.length, start + 5)
  if (askNewMultiTabStartRe.test(firstRaw) && !askNewLoneTabRe.test(firstRaw)) {
    const restFirst = firstRaw.trim().replace(/^Ask/, '').trim()
    if (restFirst && !restFirst.startsWith('·')) {
      let total = isValidNewTabSegment(restFirst)
      if (total > 0) {
        for (let k = start + 1; k < lim; k++) {
          if (!isWrappedTabContOK(lines[k])) break
          const cand = stripBoxSide(lines[k]).replace(subagentSuffixRe, '').trimEnd()
          if (askNewTabSubmitEndRe.test(cand)) {
            const t = cand.trim()
            const tail = t === 'Submit' ? '' : t.replace(/[ \t]{2,}Submit$/, '').trim()
            const tailCount = isValidNewTabSegment(tail)
            if (tailCount >= 0 && total + tailCount >= 2) return true
            break
          }
          const mid = isValidNewTabSegment(cand)
          if (mid <= 0) break
          total += mid
        }
      }
    }
  }
  if (askLegacyMultiTabStartRe.test(firstRaw)) {
    for (let k = start + 1; k < lim; k++) {
      if (!isWrappedTabContOK(lines[k])) break
      const cand = stripBoxSide(lines[k]).replace(subagentSuffixRe, '').trimEnd()
      if (askLegacyTabSubmitEndRe.test(cand)) return true
      if (!askLegacyTabContRe.test(cand)) break
    }
  }
  return askLoneTabRe.test(baseFirst)
}

function isOverlineChromeAt(lines: string[], i: number): boolean {
  if (i < 0 || i >= lines.length) return false
  const s = lines[i]
  if (s.includes('❯') || isIndented2(s) || anyMenuRowRe.test(s)) return false
  if (!overlinePureRe.test(s) && !overlineBarRe.test(s) && !overlineTailRe.test(s)) return false
  let blanks = 0
  for (let j = i + 1; j < lines.length; j++) {
    if (isBlankLine(lines[j])) {
      blanks++
      if (blanks > 2) return false
      continue
    }
    const nxt = lines[j]
    return (
      isSolidPureRule(nxt) ||
      /^[ \t]*❯(?:[ \t]|$)/.test(nxt) ||
      isAskTabBarAt(lines, j, lines.length) ||
      reviewHeadRe.test(nxt) ||
      dialogTitleRe.test(nxt)
    )
  }
  return false
}

function hasAskOrReviewAboveInDialog(lines: string[], from: number, lim: number): boolean {
  const start = Math.min(from, lines.length - 1)
  for (let i = start; i >= lim && i >= 0; i--) {
    const l = lines[i]
    if (turnBoundaryRe.test(l)) break
    if (isUnindentedSolidPureRule(l) || isBoxTopLine(l)) break
    const clean = stripBoxSide(l).trim()
    if (isAskTabBarAt(lines, i, start + 1) || reviewHeadRe.test(clean)) return true
  }
  return false
}

function isRecognizedRuledDialogStart(lines: string[], fb: number, menuTop: number, hasPermQAboveMenu: boolean): boolean {
  if (fb < 0 || fb >= menuTop || fb >= lines.length) return false
  const raw = lines[fb]
  const clean = stripBoxSide(raw).trim()
  if (!clean) return false
  if (isAskTabBarAt(lines, fb, menuTop) || reviewHeadRe.test(clean)) return true
  if (!isIndented2(raw)) {
    const base = clean.replace(/\s+/g, ' ').replace(subagentSuffixRe, '').trim()
    if (dialogTopHeadRe.test(base)) return true
    if (
      hasPermQAboveMenu &&
      !raw.includes('❯') &&
      !anyMenuRowRe.test(raw) &&
      !isRuleLine(raw) &&
      !hasAskOrReviewAboveInDialog(lines, fb - 1, Math.max(0, fb - 30))
    ) {
      return true
    }
  }
  if (gutterLineRe.test(raw) && !hasAskOrReviewAboveInDialog(lines, fb - 1, Math.max(0, fb - 30))) return true
  return false
}

function menuUsesCodexCursor(lines: string[], menuTop: number): boolean {
  const lim = Math.min(lines.length, menuTop + 16)
  for (let i = menuTop; i < lim; i++) {
    if (codexCursorLineRe.test(lines[i])) return true
    if (lines[i].includes('❯')) return false
  }
  return false
}

export function isCodexMenuFooterLine(s: string): boolean {
  const t = s.trim()
  if (!t) return false
  codexFooterHintRe.lastIndex = 0
  if (!codexFooterHintRe.test(t)) return false
  codexFooterHintRe.lastIndex = 0
  const rest = t.replace(codexFooterHintRe, ' ').replace(/[|·\s]+|\bor\b/gi, '')
  return rest === ''
}

function matchRulelessCodexDialogHeader(lines: string[], i: number, menuTop: number, lim: number): number {
  if (i < 0 || i >= menuTop || i >= lines.length) return -1
  const clean = stripBoxSide(lines[i]).trim()
  if (!clean) return -1
  let isHeader = codexPlanHeaderRe.test(clean) || codexKnownHeaderRe.test(clean)
  if (!isHeader && i + 1 < menuTop) {
    const nextClean = stripBoxSide(lines[i + 1]).trim()
    if (
      nextClean &&
      (codexKnownHeaderRe.test(`${clean} ${nextClean}`) || (/^trust this$/i.test(clean) && /^folder\?/i.test(nextClean)))
    ) {
      isHeader = true
    }
  }
  if (!isHeader) return -1
  if (codexProceedOnlyRe.test(clean) && !menuUsesCodexCursor(lines, menuTop)) return -1
  if (hasAskOrReviewAboveInDialog(lines, i - 1, lim)) return -1
  const guardLim = Math.max(lim, i - 30)
  for (let j = i - 1; j >= guardLim; j--) {
    const lj = lines[j]
    if (!isIndented2(lj) && isSolidRuleLine(lj)) break
    if (/^(?:• |■ |● |⏺ |⎿ |❯ |› )/.test(lj)) break
    if (isCodexMenuFooterLine(lj)) break
    if (codexBodyFieldRe.test(stripBoxSide(lj).trim())) return -1
  }
  let anchor = i
  if (/^trust this/i.test(clean)) {
    for (let k = i - 1; k >= lim && i - k <= 8; k--) {
      const t = stripBoxSide(lines[k]).trim()
      if (!t) continue
      if (/^folder access:?$/i.test(t)) {
        anchor = k
        break
      }
      if (/^(?:• |■ |› )/.test(lines[k])) break
    }
  }
  return anchor
}

// Returns the earliest line index belonging to the active dialog whose option
// menu starts at menuTop, stopping at reliable dialog top anchors (box top
// borders, unindented solid pure rules / overlines above a recognized dialog
// header, or rule-less Codex / Antigravity headers). Returns 0 when no reliable
// anchor is found (preserving fail-closed behavior).
export function activeDialogFloor(lines: string[], menuTop: number): number {
  if (menuTop <= 0) return 0
  const top = Math.min(menuTop, lines.length)
  const lim = Math.max(0, top - 60)
  let hasPermQAboveMenu = false
  for (let k = top - 1; k >= lim; k--) {
    const t = stripBoxSide(lines[k]).trim()
    if (!t || isDashedRule(lines[k])) continue
    hasPermQAboveMenu = permConfirmQRe.test(t)
    break
  }
  for (let i = top - 1; i >= lim; i--) {
    const l = lines[i]
    if (isBoxTopLine(l)) return i
    if (isUnindentedSolidPureRule(l) || isOverlineChromeAt(lines, i)) {
      let fb = i + 1
      while (fb < top && (isBlankLine(lines[fb]) || isScrollHint(lines[fb]) || isBoxLine(lines[fb]))) fb++
      if (fb < top && isRecognizedRuledDialogStart(lines, fb, top, hasPermQAboveMenu)) return i
      continue
    }
    const cxAnchor = matchRulelessCodexDialogHeader(lines, i, top, lim)
    if (cxAnchor >= 0) return includeTopBorderAbove(lines, cxAnchor, lim)
    if (!isIndented2(l)) {
      const clean = stripBoxSide(l).trim()
      if (rulelessAgyHeadRe.test(clean)) {
        let anchor = i
        if (!/^requesting permission for/i.test(clean)) {
          for (let r = i - 1; r >= lim && i - r <= 16; r--) {
            const rl = lines[r]
            if (
              (!isIndented2(rl) && isSolidRuleLine(rl)) ||
              isBoxTopLine(rl) ||
              turnBoundaryRe.test(rl) ||
              cursorMenuRowRe.test(rl) ||
              rl.trimStart().startsWith('> ') ||
              isAskKeyHintLine(rl.trim()) ||
              /\besc\s+to\s+cancel\b/i.test(rl)
            ) {
              break
            }
            const rt = stripBoxSide(rl).trim()
            if (!isIndented2(rl) && /^requesting permission for/i.test(rt)) {
              anchor = r
              break
            }
          }
        }
        for (let r = anchor - 1; r >= lim && anchor - r <= 12; r--) {
          const rt = stripBoxSide(lines[r]).trim()
          if (!rt) break
          if (!isIndented2(lines[r]) && agyReasonRe.test(rt)) {
            anchor = r
            break
          }
        }
        return includeTopBorderAbove(lines, anchor, lim)
      }
    }
  }
  return 0
}

function includeTopBorderAbove(lines: string[], anchor: number, lim: number): number {
  for (let r = anchor - 1; r >= lim && anchor - r <= 2; r--) {
    if (isBlankLine(lines[r])) continue
    if (isUnindentedSolidPureRule(lines[r]) || isBoxTopLine(lines[r])) return r
    break
  }
  return anchor
}

// Reports whether another cursor-marked numbered menu block (e.g. a quoted
// dialog in a question body: "❯ 1. ..." adjacent to "  2. ...") appears inside
// the active dialog above beforeIdx (bounded below by floor, defaulting to
// activeDialogFloor(lines, beforeIdx)) without an intervening turn boundary.
export function hasEarlierCursorMenu(lines: string[], beforeIdx: number, floor?: number): boolean {
  if (beforeIdx <= 0) return false
  const end = Math.min(beforeIdx, lines.length)
  const effectiveFloor = floor !== undefined ? floor : activeDialogFloor(lines, end)
  const lim = Math.max(effectiveFloor, end - 60)
  if (lim >= end) return false
  for (let i = end - 1; i >= lim; i--) {
    const l = lines[i]
    if (turnBoundaryRe.test(l)) break
    const cm = cursorMenuRowRe.exec(l)
    if (!cm) continue
    const num = Number(cm[1])
    // Confirm an adjacent numbered option row (num-1 or num+1) exists nearby
    // below end so a single prose line never false-triggers.
    const lo = Math.max(lim, i - 6)
    const hi = Math.min(end - 1, i + 6)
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

const bottomAgentRowRe = /^(?:[ \t]*❯[ \t]+|(?:  |\t)[ \t]*)(?:●|◯)[ \t]/
const bottomAgentMainRe = /^(?:[ \t]*❯[ \t]+|(?:  |\t)[ \t]*)(?:●|◯)[ \t]+main[ \t]*$/
const bottomAgentExplicitMarkRe = /^[ \t]*(?:❯[ \t]+(?:●|◯)|◯)[ \t]/
const bottomAgentSwitcherHintRe = /(?:↑\/?↓\s+to\s+select|enter\s+to\s+switch)/i

// isBottomAgentListRun reports whether lines[lo..hi] (a contiguous run of
// bottomAgentRowRe lines starting at the "main" row) is genuinely Claude Code's
// bottom subagent switcher list rather than assistant replies like "● main" or
// "● main\n● Done.".
export function isBottomAgentListRun(lines: string[], lo: number, hi: number): boolean {
  if (lo < 0 || hi >= lines.length || lo > hi) return false
  if (!bottomAgentMainRe.test(lines[lo])) return false
  let hasExplicitMark = false
  for (let i = lo; i <= hi; i++) {
    if (bottomAgentExplicitMarkRe.test(lines[i])) {
      hasExplicitMark = true
      break
    }
  }
  if (hasExplicitMark) return true
  for (let seen = 0, j = hi + 1; j < lines.length && seen < 2; j++) {
    if (!lines[j].trim()) continue
    seen++
    if (bottomAgentSwitcherHintRe.test(lines[j])) return true
  }
  return false
}

export function bottomAgentListStart(lines: string[], hi: number): number {
  if (hi < 0 || hi >= lines.length || !bottomAgentRowRe.test(lines[hi])) return -1
  let lo = hi
  while (lo > 0 && !bottomAgentMainRe.test(lines[lo]) && bottomAgentRowRe.test(lines[lo - 1])) lo--
  return isBottomAgentListRun(lines, lo, hi) ? lo : -1
}

export function isInBottomAgentList(lines: string[], idx: number): boolean {
  if (idx < 0 || idx >= lines.length || !bottomAgentRowRe.test(lines[idx])) return false
  let hi = idx
  while (hi + 1 < lines.length && bottomAgentRowRe.test(lines[hi + 1]) && !bottomAgentMainRe.test(lines[hi + 1])) hi++
  const lo = bottomAgentListStart(lines, hi)
  return lo >= 0 && idx >= lo
}

// Checks that every line in a dialog footer (after the last menu option or
// starting at a key-hint line) is decorative or a known Claude Code status
// bar row, joining contiguous wrapped key-hint lines of any length while
// strictly rejecting any other non-decorative text.
export function checkDecorativeTail(rest: string[], maxLines = 12): DecorativeTailResult {
  if (rest.length > maxLines) {
    return { ok: false, failOffset: maxLines, failLine: rest[maxLines] }
  }
  const isNonHintChrome = (l: string) =>
    isBlankLine(l) || isRuleLine(l) || isBoxLine(l) || isScrollHint(l) || isStatusFooterLine(l)
  let i = 0
  while (i < rest.length) {
    if (isNonHintChrome(rest[i])) {
      i++
      continue
    }
    if (bottomAgentRowRe.test(rest[i])) {
      let hi = i
      while (hi + 1 < rest.length && bottomAgentRowRe.test(rest[hi + 1])) hi++
      if (isBottomAgentListRun(rest, i, hi)) {
        i = hi + 1
        continue
      }
      return { ok: false, failOffset: i, failLine: rest[i] }
    }
    const start = i
    const block: string[] = []
    while (i < rest.length && !isNonHintChrome(rest[i])) {
      if (bottomAgentRowRe.test(rest[i])) break
      if (rest[i].includes('❯') || numberedOptCheckRe.test(rest[i])) {
        return { ok: false, failOffset: i, failLine: rest[i] }
      }
      block.push(rest[i].trim())
      i++
    }
    const okJoined =
      matchWrappedAskKeyHint(block) !== null ||
      block.every((b) => isAskKeyHintLine(b))
    if (!okJoined) {
      return { ok: false, failOffset: start, failLine: rest[start] }
    }
  }
  return { ok: true }
}
