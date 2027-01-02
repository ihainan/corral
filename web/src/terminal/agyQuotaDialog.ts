// Pure parser for Antigravity CLI's interactive quota / AI credits limit menu
// (LimitOptionsModel), e.g.:
//
//   Antigravity CLI  quota limit reached
//   Quota limit reached  (Google AI Ultra)
//   You are subscribed to the best Google AI plan.
//
//   > Add AI credits
//     Purchase top-up credits in your browser
//     Switch model
//     Continue with another available model (/model)
//     Not now
//
//   Keyboard: ↑/↓ Navigate  enter Select  esc Close
//
// Zero React/DOM imports so Node unit tests can import directly.

export interface AgyQuotaLimitOption {
  label: string
  description?: string
  selected: boolean
}

export interface AgyQuotaLimitDialog {
  title: string
  subtitle?: string
  options: AgyQuotaLimitOption[]
  selectedIdx: number
}

const BOX_SIDE_RE = /^[ \t]*[│┃](.*)[│┃][ \t]*$/
const RULE_OR_BOX_RE = /^[ \t]*[─━╌┄┈▔═│┃╭╮╰╯┌┐└┘├┤┣┫\-=]{4,}[ \t]*$/
const FULL_RULE_RE = /^[ \t]*[─━]{12,}[ \t]*$/
const PURE_BOX_LINE_RE = /^[ \t]*[│┃╭╮╰╯┌┐└┘├┤┣┫─━╌┄┈▔][ \t│┃╭╮╰╯┌┐└┘├┤┣┫─━╌┄┈▔]*$/
const PROMPT_PREFIX_RE = /^[>!:](?:[ \t]|$)/
const STATUS_BAR_RE =
  /^[ \t]*(?:\? for shortcuts\b|(?:auto|plan|accept edits|ask|default)\s*[·•]\s*\S|shift\+tab\b|ctrl\+[a-z]\b|⏵|⏸|[·•][ \t]+\S)/i
const PROMPT_FOOTER_EXTRA_RE =
  /^[ \t]*(?:[●◉◦○◌⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏][ \t]+\S|\d+\s+background\s+(?:task|agent|shell)s?\b|[↑↓]\s+\d+\s+more\b)/i
const FOOTER_KEYBOARD_RE = /^keyboard\s*:/i
const FOOTER_NAV_RE = /(?:↑\/↓|↑\s*\/\s*↓|up\/down|arrow\s+keys?).*navigate/i
const FOOTER_SELECT_RE = /\b(?:enter|return)\b.*\bselect\b/i
const FOOTER_CLOSE_RE = /\besc(?:ape)?\b.*\b(?:close|cancel|dismiss)\b/i

const QUOTA_HEADER_RE =
  /\b(?:quota\s+limit\s+reached|out\s+of\s+(?:ai\s+)?credits?|upgrade\s+to\s+keep\s+going|(?:usage|credit)\s+limit\s+reached)\b/i
const EYEBROW_RE = /^antigravity(?:\s+cli)?\b/i

const CURSOR_OPT_RE = /^([ \t]*)([>❯›])([ \t]+)(\S.*)$/
const NUMBERED_OPT_RE = /^[ \t]*(?:[>❯›][ \t]*)?\d{1,2}[.)][ \t]+\S/

const KNOWN_OPTION_LABEL_RE =
  /^(?:add\s+(?:ai\s+)?credits?|buy\s+(?:ai\s+)?credits?|purchase\s+(?:ai\s+)?credits?|top\s*up\s+(?:ai\s+)?credits?|manage\s+(?:ai\s+)?credits?|switch\s+model|change\s+model|choose\s+(?:another\s+)?model|upgrade(?:\s+(?:plan|to\s+google\s+ai\s+(?:pro|ultra)))?|manage\s+(?:plan|subscription)|use\s+(?:own\s+)?api\s+key|switch\s+account|sign\s+in\s+with\s+another\s+account|try\s+again|retry|not\s+now|dismiss|close|cancel|continue)$/i

const DESCRIPTION_START_RE =
  /^(?:purchase|continue\s+with|upgrade\s+your|unlock|open|visit|select|use\s+your|get\s+|learn\s+|view\s+|manage\s+your|switch\s+to|your\s+|you\s+|buy\s+more|add\s+more|keep\s+going|check\s+)/i

const DESCRIPTION_HINT_RE =
  /\(\/model\)|\bin\s+your\s+browser\b|\btop-?up\s+credits?\b|\bhigher\s+limits?\b|\bavailable\s+model\b|\bgoogle\s+ai\s+plan\b/i

const TRAILING_WRAP_WORD_RE = /\b(?:in|to|for|with|of|on|at|by|from|the|a|an|your|our|another|other|and|or|as)$/i

function normalizeSpaces(s: string): string {
  return s.replace(/\s+/g, ' ').trim()
}

function unwrapLine(raw: string): string {
  const clean = raw.replace(/\r/g, '').trimEnd()
  const m = BOX_SIDE_RE.exec(clean)
  return m ? m[1].trimEnd() : clean
}

function isDecorLine(s: string): boolean {
  const t = s.trim()
  if (!t) return true
  return RULE_OR_BOX_RE.test(s) || PURE_BOX_LINE_RE.test(s)
}

function isFooterChunk(joined: string): boolean {
  if (!joined) return false
  const hasNav = FOOTER_NAV_RE.test(joined)
  const hasSelect = FOOTER_SELECT_RE.test(joined)
  const hasClose = FOOTER_CLOSE_RE.test(joined)
  if (FOOTER_KEYBOARD_RE.test(joined) && (hasNav || hasSelect || hasClose)) return true
  return (hasNav && hasSelect) || (hasNav && hasClose) || (hasSelect && hasClose)
}

function leadingSpaces(s: string): number {
  let n = 0
  for (let i = 0; i < s.length; i++) {
    if (s[i] === ' ') n += 1
    else if (s[i] === '\t') n += 2
    else break
  }
  return n
}

function looksLikeSubtitleProse(text: string): boolean {
  if (!text) return false
  if (KNOWN_OPTION_LABEL_RE.test(text)) return false
  return /[.!]$/.test(text) || /^(?:you\s|your\s|we\s|to\s+continue|please\s+)/i.test(text)
}

function looksLikeOptionDescription(text: string): boolean {
  if (KNOWN_OPTION_LABEL_RE.test(text)) return false
  if (DESCRIPTION_START_RE.test(text) || DESCRIPTION_HINT_RE.test(text)) return true
  if (TRAILING_WRAP_WORD_RE.test(text) && /\s/.test(text)) return true
  if (text.length >= 28 && /\s/.test(text)) return true
  if (/[.!]$/.test(text)) return true
  return false
}

function joinWrappedProse(lines: string[]): string {
  let out = ''
  for (const raw of lines) {
    const s = normalizeSpaces(raw)
    if (!s) continue
    out = out ? `${out} ${s}` : s
  }
  return out
}

function displayWidth(s: string): number {
  let width = 0
  for (const ch of s) {
    const cp = ch.codePointAt(0) ?? 0
    if (
      cp === 0 ||
      (cp >= 0x0300 && cp <= 0x036f) ||
      (cp >= 0xfe00 && cp <= 0xfe0f) ||
      cp === 0x200d
    ) {
      continue
    }
    if (
      (cp >= 0x1100 && cp <= 0x115f) ||
      (cp >= 0x2e80 && cp <= 0x303e) ||
      (cp >= 0x3040 && cp <= 0xa4cf) ||
      (cp >= 0xac00 && cp <= 0xd7a3) ||
      (cp >= 0xf900 && cp <= 0xfaff) ||
      (cp >= 0xfe10 && cp <= 0xfe19) ||
      (cp >= 0xfe30 && cp <= 0xfe6f) ||
      (cp >= 0xff00 && cp <= 0xff60) ||
      (cp >= 0xffe0 && cp <= 0xffe6) ||
      (cp >= 0x1f300 && cp <= 0x1faff) ||
      (cp >= 0x20000 && cp <= 0x3fffd)
    ) {
      width += 2
    } else {
      width += 1
    }
  }
  return width
}

// Real Antigravity PromptModel horizontal dividers always start at column 0
// (no leading spaces/tabs) and span the full pane width (>= 12 cells).
function isPromptDividerRule(line: string): boolean {
  if (/^[ \t]/.test(line)) return false
  const s = line.trimEnd()
  if (displayWidth(s) < 12) return false
  if (FULL_RULE_RE.test(s)) return true
  if (/[>❯›]/.test(s)) return false
  return /^[─━]{3,}.*[─━]{3,}$/.test(s)
}

function isPromptFooterLine(line: string): boolean {
  return !line.trim() || STATUS_BAR_RE.test(line) || PROMPT_FOOTER_EXTRA_RE.test(line)
}

function hasActivePromptModelBox(lines: readonly string[]): boolean {
  let end = lines.length - 1
  while (end >= 0 && isPromptFooterLine(lines[end])) {
    end--
  }
  if (end < 2 || !isPromptDividerRule(lines[end])) return false

  // Allow up to 2 shifts upward in case an ActiveItems section sits between
  // its own bottom divider and the PromptModel bottom divider.
  let botRule = end
  for (let shift = 0; shift < 3 && botRule >= 2; shift++) {
    const botWidth = displayWidth(lines[botRule].trimEnd())
    const floor = Math.max(0, botRule - 28)
    let firstMatchingRule = -1

    for (let i = botRule - 1; i >= floor; i--) {
      if (!isPromptDividerRule(lines[i])) continue
      if (displayWidth(lines[i].trimEnd()) !== botWidth) continue
      if (firstMatchingRule < 0) firstMatchingRule = i

      const inside = lines.slice(i + 1, botRule)
      const promptIdx = inside.findIndex((l) => PROMPT_PREFIX_RE.test(l))
      if (promptIdx >= 0) {
        // In PromptModel, only blank lines or auxiliary chrome (e.g. "↑ 5 more lines",
        // "📎 1 image", "⎿ Interrupted") can appear above the column-0 prompt chevron;
        // a genuine fenced LimitOptionsModel always places its quota header above `>`.
        const abovePrompt = inside.slice(0, promptIdx)
        const hasQuotaHeaderAbove = abovePrompt.some((l) => {
          const t = normalizeSpaces(l)
          return !!t && (QUOTA_HEADER_RE.test(t) || EYEBROW_RE.test(t))
        })
        if (!hasQuotaHeaderAbove) return true
        // Stop scanning past a genuine fenced LimitOptionsModel (quota header above `>`
        // plus an interactive Keyboard footer inside the same divider pair).
        const hasFooterInside = inside.some((l) => isFooterChunk(normalizeSpaces(l)))
        if (hasFooterInside) return false
      }
      // Keep scanning upward past any pasted full-width rule inside a multi-line draft
      // if no col-0 prompt chevron was found yet between `i` and `botRule`.
    }

    if (firstMatchingRule < 0) return false
    const firstInside = lines.slice(firstMatchingRule + 1, botRule)
    if (firstInside.every(isPromptFooterLine)) {
      botRule = firstMatchingRule
      continue
    }
    return false
  }
  return false
}

export function readAgyQuotaLimitDialog(rawLines: string[]): AgyQuotaLimitDialog | null {
  const lines = rawLines.map(unwrapLine)

  // 0. Reject active Antigravity PromptModel input boxes (horizontal rules
  //    enclosing a column-0 prompt prefix like `> ...`, `! ...`, `: ...`)
  //    BEFORE stripping trailing rules, so pasted quota-like drafts inside
  //    the composer are never mistaken for LimitOptionsModel.
  if (hasActivePromptModelBox(lines)) return null

  // 1. Strip trailing blanks, box/rule borders, and Antigravity status bars.
  while (lines.length > 0) {
    const last = lines[lines.length - 1]
    if (isDecorLine(last) || STATUS_BAR_RE.test(last)) {
      lines.pop()
      continue
    }
    break
  }
  if (lines.length < 4) return null

  // 2. Detect and peel off interactive keyboard footer (1–2 wrapped lines).
  let hasFooter = false
  for (let take = 1; take <= Math.min(2, lines.length - 1); take++) {
    const slice = lines.slice(lines.length - take)
    if (slice.some((l) => !l.trim() || CURSOR_OPT_RE.test(l))) break
    const joined = normalizeSpaces(slice.join(' '))
    if (isFooterChunk(joined)) {
      lines.splice(lines.length - take, take)
      hasFooter = true
      break
    }
  }

  // Trim blank/rule lines between menu options and footer.
  while (lines.length > 0 && isDecorLine(lines[lines.length - 1])) {
    lines.pop()
  }
  if (lines.length < 3) return null

  // 3. Locate the active cursor line near the bottom of the screen.
  const scanFloor = Math.max(0, lines.length - 20)
  let cursorIdx = -1
  for (let i = lines.length - 1; i >= scanFloor; i--) {
    if (CURSOR_OPT_RE.test(lines[i])) {
      cursorIdx = i
      break
    }
  }
  if (cursorIdx < 0) return null

  // 4. Find the quota/credits header block above the cursor line.
  const headerFloor = Math.max(0, cursorIdx - 24)
  let lastHeaderIdx = -1
  for (let i = cursorIdx - 1; i >= headerFloor; i--) {
    const t = normalizeSpaces(lines[i])
    if (!t) continue
    if (QUOTA_HEADER_RE.test(t)) {
      lastHeaderIdx = i
      break
    }
  }
  if (lastHeaderIdx < 0) return null

  // Include an immediately preceding eyebrow/quota header line (e.g.
  // "Antigravity CLI  quota limit reached" above "Quota limit reached (Google AI Ultra)").
  let firstHeaderIdx = lastHeaderIdx
  while (firstHeaderIdx > headerFloor) {
    const prev = lines[firstHeaderIdx - 1]
    if (isDecorLine(prev)) break
    const t = normalizeSpaces(prev)
    if (QUOTA_HEADER_RE.test(t) || EYEBROW_RE.test(t)) {
      firstHeaderIdx--
      continue
    }
    break
  }

  // 5. Split [firstHeaderIdx .. lines.length - 1] into header/subtitle and option block.
  // Walk backward from cursorIdx to find the start of the contiguous option block.
  let optStart = cursorIdx
  while (optStart > lastHeaderIdx + 1) {
    const prev = lines[optStart - 1]
    if (isDecorLine(prev)) break
    const t = normalizeSpaces(prev)
    if (QUOTA_HEADER_RE.test(t) || looksLikeSubtitleProse(t)) break
    optStart--
  }
  // If no blank line separated header/subtitle from the options, advance past any
  // remaining header/subtitle lines right after lastHeaderIdx.
  if (optStart <= lastHeaderIdx) {
    optStart = lastHeaderIdx + 1
  }
  while (optStart < cursorIdx) {
    const line = lines[optStart]
    if (isDecorLine(line)) {
      optStart++
      continue
    }
    const t = normalizeSpaces(line)
    if (QUOTA_HEADER_RE.test(t) || looksLikeSubtitleProse(t)) {
      optStart++
      continue
    }
    break
  }

  const headerLines = lines.slice(firstHeaderIdx, optStart).filter((l) => !isDecorLine(l))
  const optLines = lines.slice(optStart)
  if (headerLines.length === 0 || optLines.length < 2) return null

  // LimitOptionsModel headers are never prefixed at column 0 by a PromptModel
  // prompt chevron (`>`, `!`, `:`), nor nested directly under a column-0 prompt line.
  if (headerLines.some((l) => PROMPT_PREFIX_RE.test(l))) return null
  for (let i = firstHeaderIdx - 1; i >= Math.max(0, firstHeaderIdx - 4); i--) {
    if (!lines[i].trim()) continue
    if (isDecorLine(lines[i])) break
    if (PROMPT_PREFIX_RE.test(lines[i])) return null
    break
  }

  // Reject blank lines, rule lines, numbered menus, or status bars inside the option block.
  let cursorCount = 0
  let labelIndent = 0
  for (const raw of optLines) {
    if (isDecorLine(raw) || STATUS_BAR_RE.test(raw) || NUMBERED_OPT_RE.test(raw)) return null
    const cm = CURSOR_OPT_RE.exec(raw)
    if (cm) {
      cursorCount++
      labelIndent = leadingSpaces(cm[1]) + 1 + cm[3].length
    }
  }
  if (cursorCount !== 1) return null

  // 6. Group option lines into { label, description?, selected } entries.
  const options: AgyQuotaLimitOption[] = []
  for (const raw of optLines) {
    const cm = CURSOR_OPT_RE.exec(raw)
    if (cm) {
      const label = normalizeSpaces(cm[4])
      if (!label || label.length > 80) return null
      options.push({ label, selected: true })
      continue
    }
    const indent = leadingSpaces(raw)
    const text = normalizeSpaces(raw)
    if (!text) return null

    if (options.length === 0) {
      if (text.length > 80 || looksLikeSubtitleProse(text)) return null
      options.push({ label: text, selected: false })
      continue
    }

    const prev = options[options.length - 1]
    const isDeeperIndent = indent > labelIndent
    const isLowerCont = /^[a-z(\[]/.test(text)
    const isPrevDescIncomplete =
      !!prev.description && TRAILING_WRAP_WORD_RE.test(prev.description) && !KNOWN_OPTION_LABEL_RE.test(text)
    const isDescLine =
      isDeeperIndent ||
      isLowerCont ||
      isPrevDescIncomplete ||
      (!prev.description && looksLikeOptionDescription(text))

    if (isDescLine) {
      prev.description = prev.description ? `${prev.description} ${text}` : text
    } else {
      if (text.length > 80) return null
      options.push({ label: text, selected: false })
    }
  }

  if (options.length < 2 || options.length > 5) return null
  const selectedIdx = options.findIndex((o) => o.selected)
  if (selectedIdx < 0) return null

  // Without an explicit Keyboard footer, require at least one known quota option
  // label and concise option labels so prose never false-positives.
  if (!hasFooter) {
    if (!options.some((o) => KNOWN_OPTION_LABEL_RE.test(o.label))) return null
    if (options.some((o) => o.label.length > 64 || /[.!]$/.test(o.label))) return null
  }

  // 7. Extract title and optional subtitle from headerLines.
  const normHeaders = headerLines.map(normalizeSpaces).filter(Boolean)
  let title = normHeaders[0]
  let subStart = 1
  if (
    normHeaders.length >= 2 &&
    EYEBROW_RE.test(normHeaders[0]) &&
    QUOTA_HEADER_RE.test(normHeaders[1])
  ) {
    title = normHeaders[1]
    subStart = 2
  }
  const subtitle = joinWrappedProse(normHeaders.slice(subStart)) || undefined

  return {
    title,
    ...(subtitle ? { subtitle } : {}),
    options,
    selectedIdx,
  }
}
