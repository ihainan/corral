import {
  activeDialogFloor,
  bottomAgentListStart,
  hasEarlierCursorMenu,
  isAskKeyHintLine,
  isBoxLine,
  isCodexMenuFooterLine,
  isDecorativeLine,
  isPreviewCutLine,
  isRuleLine,
  isScrollHint,
  isSolidRuleLine,
  isStatusFooterLine,
  isUnindentedSolidPureRule,
  matchWrappedAskKeyHint,
} from './screenDecor'

// The menu an agent asks with, as its screen shows it.

// choices finds the menu an agent asks with at the end of the screen, as
// Claude Code, Codex and Gemini CLI draw it: numbered lines in a row, one of
// them marked as selected ("❯ 1. Yes", "  2. No"), followed by at most a few
// lines of blank space, borders or key hints ("Esc to cancel"). The number
// is the key that picks a choice. A numbered list without the mark
// (ordinary output), or one followed by anything else (a new question), is
// no menu.
const menuLine = /^[\s│|]*(?:[↑↓]\s*)?([❯›>▶→●◉])?(?:\s*[↑↓])?\s*([1-9])[.)]\s+(\S.*?)\s*[│|]?\s*$/
const hintLine = /^[\s│|╭╮╰╯─━┌┐└┘├┤]*$|\b(esc|cancel|confirm|navigate)\b|^\s*(?:auto|plan|accept-edits)\s*·/i
const maxLabel = 120
const maxCodexLabel = 400 // (Codex's: its command's prefix in it, read to the end to be said in Chinese)

// A choice too long for the pane's width goes on in lines that begin where
// its text does (a narrow pane, a phone's). A key hint ("Esc to cancel") is
// none of them; a key's name alone may be.
const moreLine = /^[\s│|]{3,}(\S.*?)\s*[│|]?\s*$/
const keyHint = /^[\s│|]*(?:(?:press\s+)?(?:esc|escape|enter|tab(?:\/arrow\s+keys)?|arrow\s+keys|ctrl\+\S+|shift\+tab|alt\+\S+|space|\^[a-z]|1-[2-9]|(?:number|digit)s?)\b|(?:[↑↓←→]+(?:\/[↑↓←→]+)?))\s+(?:to\s+(?:select|choose|pick|confirm|continue|cancel|close|skip|later|go\s+back|back|quit|exit|dismiss|navigate|switch|add|submit|interrupt|toggle|amend|approve|edit|expand|hide|move|view)\b|(?:select|choose|pick|confirm|continue|cancel|close|skip|later|go\s+back|back|quit|exit|dismiss|navigate|switch|add\s+notes|submit|interrupt|toggle|amend)\b)/i
const strictHintSplitRe = /\s*[,·•|]\s*|\s+or\s+|\s{2,}/i
const rightClippedHintSplitRe = /\s*[·•|]\s*/
const agyEscDisabledExactRe = /^Esc disabled during file edits\s*[—–-]+\s*press 1 to accept or 2 to reject\.?$/i
const agyEscDisabledMinPrefix = 'esc disabled during file edits'
const agyEscDisabledCanonical = 'esc disabled during file edits - press 1 to accept or 2 to reject.'
const strictHintSegRe = /^(?:(?:press\s+)?(?:esc|escape)\s+(?:to\s+)?(?:cancel|close|skip|later|go\s+back|back|dismiss|interrupt|exit|quit)|(?:press\s+)?enter\s+(?:to\s+)?(?:select|confirm|continue|submit(?:\s+(?:all|answer))?|write-in)|(?:press\s+)?(?:1-[2-9]|(?:number|digit)s?)\s+(?:to\s+)?(?:select|choose|pick|confirm|continue)|(?:tab(?:\/arrow\s+keys)?|arrow\s+keys|[↑↓←→]+(?:\/[↑↓←→]+)?)\s+(?:to\s+)?(?:navigate(?:\s+questions)?|switch(?:\s+questions)?|select|move|amend|add\s+notes|back|next|go\s+back)|space\s+(?:to\s+)?(?:toggle(?:\s+[\w-]+)?|select)|(?:shift\+tab|ctrl\+[a-z](?:\s+[a-z])?|alt\+[a-z]|\^[a-z])\s+(?:to\s+)?(?:approve(?:\s+with\s+this\s+feedback)?|edit(?:\/expand(?:\s+command)?|\s+in\s+vim|\s+command)?|expand(?:\s+command)?|review(?:\s+artifacts)?|cycle(?:\s+[\w-]+)?|quit|exit|cancel|interrupt|toggle(?:\s+[\w-]+)?|hide|view(?:\s+all)?|report(?:\s+unwanted\s+prompt)?|manage)|(?:notes:\s*press\s+)?n\s+to\s+add\s+notes|f\s+(?:to\s+)?(?:see\s+)?full\s+diff)$/i
const rightClippedHintCanonSegs = [
  'tab amend',
  'ctrl+g edit/expand',
  'ctrl+g edit/expand command',
  'ctrl+g edit',
  'ctrl+g expand',
  'ctrl+r review',
  'ctrl+r review artifacts',
  'enter confirm',
  'enter to confirm',
  'enter select',
  'enter to select',
  'enter submit',
  'enter submit all',
  'enter to submit',
  'enter write-in',
  'esc cancel',
  'esc to cancel',
  'esc skip',
  'esc to skip',
  'esc later',
  'esc to later',
  'esc back',
  'esc to go back',
  'esc dismiss',
  'space toggle',
  'space to toggle',
  '←/→ switch',
  '←/→ navigate',
  '← back',
  '→ next',
]

function isAgyEscDisabledFooter(s: string): boolean {
  const t = s.replace(/^[ \t]*│(.*?)│[ \t]*$/, '$1').replace(/\s+/g, ' ').trim()
  if (!t || t.includes('❯') || t.includes('›')) return false
  if (agyEscDisabledExactRe.test(t)) return true
  const norm = t
    .replace(/[—–-]+/g, '-')
    .toLowerCase()
    .replace(/(?:\.{3}|…)\s*$/, '')
    .trim()
  return norm.startsWith(agyEscDisabledMinPrefix) && agyEscDisabledCanonical.startsWith(norm)
}

function isAgyEscDisabledPartCandidate(l: string): boolean {
  if (l.includes('❯') || l.includes('›')) return false
  const t = l.replace(/^[ \t]*│(.*?)│[ \t]*$/, '$1').trim()
  if (!t || menuLine.test(l) || submitRowRe.test(l) || agyYourAnswerLineRe.test(l)) return false
  if (/^(?:>|!)(?:\s|$)/.test(t) || t.startsWith('```') || t.startsWith('~~~')) return false
  if (/^(?:● |⏺ |• |■ |⎿ )/.test(l) || isRuleLine(l) || isBoxLine(l) || isScrollHint(l) || isStatusFooterLine(l)) return false
  return true
}

// Strict bounded grammar matching the 66-column file-edit footer across 1-4
// wrapped lines (both soft space wrap " " and mid-word hard wrap ""), never
// crossing options/prompts/turn boundaries or swallowing arbitrary body prose.
function matchWrappedAgyEscDisabledFooter(lines: string[], end: number): { start: number; joined: string } | null {
  if (end < 0 || end >= lines.length || !isAgyEscDisabledPartCandidate(lines[end])) return null
  const maxSpan = Math.min(4, end + 1)
  for (let span = 1; span <= maxSpan; span++) {
    const start = end - span + 1
    const parts: string[] = []
    let valid = true
    for (let i = start; i <= end; i++) {
      if (!isAgyEscDisabledPartCandidate(lines[i])) {
        valid = false
        break
      }
      const t = lines[i].replace(/^[ \t]*│(.*?)│[ \t]*$/, '$1').replace(/^[│|]+|[│|]+$/g, '').trim()
      if (!t) {
        valid = false
        break
      }
      parts.push(t)
    }
    if (!valid) break
    if (span === 1) {
      if (isAgyEscDisabledFooter(parts[0])) {
        return { start, joined: parts[0].replace(/\s+/g, ' ').trim() }
      }
      continue
    }
    const seams = span - 1
    const combos = 1 << seams
    for (let mask = 0; mask < combos; mask++) {
      let cand = parts[0]
      for (let k = 0; k < seams; k++) {
        cand += ((mask >> k) & 1) === 0 ? ' ' + parts[k + 1] : parts[k + 1]
      }
      const norm = cand.replace(/\s+/g, ' ').trim()
      if (isAgyEscDisabledFooter(norm)) {
        return { start, joined: norm }
      }
    }
  }
  return null
}

function isRightClippedMenuKeyHintLine(t: string): boolean {
  if (!t || t.includes('❯') || t.includes('›')) return false
  const segs = t.split(rightClippedHintSplitRe)
  if (segs.length < 2) return false
  // A 2-segment line shorter than 32 code points (e.g. "Enter to select · esc to")
  // is a partial mid-frame render, not a >=36-col lipgloss.MaxWidth right clip.
  if (segs.length === 2 && [...t].length < 32) return false
  for (let i = 0; i < segs.length - 1; i++) {
    const s = segs[i].trim()
    if (!s || !strictHintSegRe.test(s)) return false
  }
  const rawLast = segs[segs.length - 1].trim()
  if (!rawLast) return true
  const last = rawLast.replace(/[.…]+$/, '').trim()
  if (!last) return false
  const lowLast = last.replace(/\s+/g, ' ').toLowerCase()
  return rightClippedHintCanonSegs.some((canon) => canon.startsWith(lowLast))
}

function isStrictMenuKeyHintLine(line: string): boolean {
  const t = line.replace(/^[ \t]*│(.*?)│[ \t]*$/, '$1').trim()
  if (!t || t.includes('❯') || t.includes('›')) return false
  if (/^[·•|,]/.test(t)) return false
  if (/[·•|]$/.test(t)) return isRightClippedMenuKeyHintLine(t)
  if (/,$|(?:^|\s)or$/i.test(t)) return false
  if (isAskKeyHintLine(t) || isCompleteFooter(t) || isAgyEscDisabledFooter(t)) return true
  const parts = t.split(strictHintSplitRe)
  if (parts.length > 0 && parts.every((p) => { const s = p.trim(); return Boolean(s) && strictHintSegRe.test(s) })) {
    return true
  }
  return isRightClippedMenuKeyHintLine(t)
}

const agyMenuRuleRe = /^[ \t]*─{12,}[ \t]*$/
const agyMenuCtxDivRe = /^[ \t]*─{2,}[ \t]+[0-9]{1,3}%(?:[ \t]*·[ \t]*[0-9]+(?:\.[0-9]+)?[kKmM]?\/[0-9]+(?:\.[0-9]+)?[kKmM]?)?(?:[ \t]+ctx)?[ \t]+─{2,}[ \t]*$/
const agyMenuActiveItemRowRe = /^(?:●[ \t]+(?:\[\d{1,2}:\d{2}(?::\d{2})?\]|(?:.*[ \t]+)?\((?:running|working|queued|in progress)\)[ \t]*$)|(?:[ \t]+●|[ \t]*[◐◑◒◓○◌▸►▶])[ \t]+(?:\[\d{1,2}:\d{2}(?::\d{2})?\]|agent\((?:[^)\n]+\)|[^)\n]*(?:\.\.\.|…)[ \t]*$)|.*(?:\b(?:running|working|queued|in progress)\b|\(running\)|\(working\)|\(queued\)|\(in progress\)|[0-9]+[hms][0-9hms]*)))/i
const agyMenuActiveSummaryRe = /^[ \t]*(?:·[ \t]*)?(?:\d+[ \t]+(?:background[ \t]+tasks?|task\(s\)|subagents?)\b|[↑↓][ \t]+\d+[ \t]+more(?:[ \t]+(?:background[ \t]+tasks?|tasks?|items?|subagents?|agents?))?[ \t]*$)/i
const agyMenuFooterStatusRe = /(?:^\s*\? for shortcuts\b|^\s*esc to cancel\s{2,}\S|\b(?:press (?:up|↑) to edit queued messages|alt\+m to send immediately)\b|(?:^|\s{2,})(?:auto|plan|accept[- ]edits|default)\s+·|(?:^|\s{2,})(?:gemini|orchestrator|gpt-oss|claude)[a-z0-9 .():_-]*\s+·\s+(?:none|low|medium|high|xhigh|max|extra)(?:[\s·]|$)|⚑\s+\d+\s+needs\s+you\b|\balt\+\[\s+agents\b|\bAI(?:\s+Credits)?:\s*[0-9][0-9,.\s%kKmM]*\b|^[ \t]*·[ \t]*(?:low|medium|high|xhigh|max|extra|none|\/agents|\/tasks|\? for shortcuts|AI(?:\s+Credits)?:\s*\S+)(?:[ \t]*·[ \t]*\S.*)?[ \t]*$)/i
const agyExclusiveFooterStatusRe = /(?:^\s*esc to cancel\s{2,}\S|\b(?:press (?:up|↑) to edit queued messages|alt\+m to send immediately)\b|(?:^|\s{2,})(?:auto|plan|accept[- ]edits|default)\s+·|(?:^|\s{2,})(?:gemini|orchestrator|gpt-oss|claude)[a-z0-9 .():_-]*\s+·\s+(?:none|low|medium|high|xhigh|max|extra)(?:[\s·]|$)|⚑\s+\d+\s+needs\s+you\b|\balt\+\[\s+agents\b|\bAI(?:\s+Credits)?:\s*[0-9][0-9,.\s%kKmM]*\b|^[ \t]*·[ \t]*(?:low|medium|high|xhigh|max|extra|none|\/agents|\/tasks|\? for shortcuts|AI(?:\s+Credits)?:\s*\S+)(?:[ \t]*·[ \t]*\S.*)?[ \t]*$)/i
const agyMenuStatusPairHeadRe = /(?:^|\s{2,})(?:(?:auto|plan|accept[- ]edits|default)|(?:gemini|orchestrator|gpt-oss|claude)[a-z0-9 .():_-]*)\s+·\s*$/i
const agyMenuStatusPairTailRe = /^\s*(?:none|low|medium|high|xhigh|max|extra)(?:[\s·].*)?$/i
const agyYourAnswerLineRe = /^[ \t]*(?:[│|][ \t]*)?Your answer:[ \t]*$/i
const agyAmendInputLineRe = /^[ \t]*(?:[│|][ \t]*)?[>❯›](?:[ \t].*)?$/
const agyExpandedTitleRe = /\bExpanded Tool Permission Editor\b/i
const agyExpandedReqPermRe = /\bRequested Permission \(Editable\):/i
const agyExpandedScrollCmdRe = /\bscroll Full Command\b/i
const agyExpandedFullCmdLineRe = /\bFull Command:\s*\(\d+[–-]\d+\s+of\s+\d+\s+lines\)/i
const agySubagentTrajectoryRe = /^Trajectory\s*[—–-]+\s*.+\(\s*\d+\s+steps?\s*\)\s*$/i
const agySubagentReadOnlyRe = /\bRead-only trajectory view\b/i
const agySubagentBotsReturnRe = /\buse\s+\/bots\s+to\s+return\b/i
const agySubagentViewingRe = /^(?:(?:🔓|⚠|●|◉|▸|►|▶)\uFE0F?\s*)?Viewing subagent\b/i
const agyParentPromptLineRe = /^>(?:[ \t].*)?$/
const agyHeaderIconPrefixRe = /^(?:(?:🔓|⚠)\uFE0F?\s*)/
const agyConfirmHeaderTable: { re: RegExp; cat: 'command' | 'file_edit' | 'file_access' | 'url_access' | 'tool_call' | 'remote_debugging' | 'workspace_trust' | 'generic' }[] = [
  { re: /^(?:Run this command\?|Allow sandbox bypass for command execution\?|Allow administrator elevation\?)$/i, cat: 'command' },
  { re: /^(?:Accept this file edit\?|Allow creation of this file\?)$/i, cat: 'file_edit' },
  { re: /^(?:Allow access to this file\?|Allow external directory access\?)$/i, cat: 'file_access' },
  { re: /^Allow access to this URL\?$/i, cat: 'url_access' },
  { re: /^Allow calling this tool\?$/i, cat: 'tool_call' },
  { re: /^Allow remote debugging\?$/i, cat: 'remote_debugging' },
  { re: /^(?:Do you trust the contents of this project\?|Do you trust the files in this folder\?)$/i, cat: 'workspace_trust' },
  { re: /^(?:Grant requested permission\?|Requesting permission for:)/i, cat: 'generic' },
]
const agyConfirmCueRe = /(?:^|\s)(?:Run this command\?|Accept this file edit\?|Allow creation of this file\?|Allow access to this file\?|Allow external directory access\?|Allow access to this URL\?|Allow calling this tool\?|Allow remote debugging\?|(?:🔓\s*)?Allow sandbox bypass for command execution\?|Allow administrator elevation\?|Grant requested permission\?|Reason:\s*outside workspace\b|Question[ \t]+\d+\s*\/\s*\d+)/i

function stripAgyBoxSides(l: string): string {
  const m = /^[ \t]*│(.*?)│[ \t]*$/.exec(l)
  return m ? m[1] : l
}

function isAgyHeaderReflowCandidate(raw: string): string | null {
  if (/^(?:● |⏺ |• |■ |⎿ )/.test(raw) || (/^(?:❯ |› )/.test(raw) && !menuLine.test(raw))) return null
  if (menuLine.test(raw) || submitRowRe.test(raw) || agyYourAnswerLineRe.test(raw)) return null
  if (isDecorativeLine(raw) || isBoxLine(raw) || isRuleLine(raw) || isScrollHint(raw) || isStatusFooterLine(raw)) return null
  const unboxed = stripAgyBoxSides(raw)
  let leadSpaces = 0
  for (const ch of unboxed) {
    if (ch === ' ') leadSpaces++
    else if (ch === '\t') leadSpaces += 2
    else break
  }
  if (leadSpaces > 1) return null
  const t = unboxed.replace(/\s+/g, ' ').trim()
  if (!t) return null
  if (t.startsWith('```') || t.startsWith('~~~')) return null
  if (/^(?:>|!|❯|›)(?:\s|$)/.test(t)) return null
  return t
}

function matchAgySingleHeaderText(s: string): { cat: (typeof agyConfirmHeaderTable)[number]['cat']; canonical: string } | null {
  const norm = s.replace(/\s+/g, ' ').trim()
  if (!norm) return null
  const bare = norm.replace(agyHeaderIconPrefixRe, '').trim()
  for (const row of agyConfirmHeaderTable) {
    if (row.re.test(bare)) return { cat: row.cat, canonical: bare }
  }
  return null
}

function matchAgyDialogHeaderAt(lines: string[], i: number): { cat: (typeof agyConfirmHeaderTable)[number]['cat']; canonical: string; span: number } | null {
  if (i < 0 || i >= lines.length) return null
  const a = isAgyHeaderReflowCandidate(lines[i])
  if (!a) return null
  const single = matchAgySingleHeaderText(a)
  if (single) return { ...single, span: 1 }
  if (i + 1 < lines.length) {
    const b = isAgyHeaderReflowCandidate(lines[i + 1])
    if (b && !matchAgySingleHeaderText(b)) {
      const soft = matchAgySingleHeaderText(`${a} ${b}`)
      if (soft) return { ...soft, span: 2 }
      const hard = matchAgySingleHeaderText(`${a}${b}`)
      if (hard) return { ...hard, span: 2 }
    }
  }
  return null
}

function hasAgyExpandedView(lines: string[]): boolean {
  const start = Math.max(0, lines.length - 50)
  let sawFullCmd = false
  for (let i = start; i < lines.length; i++) {
    const t = stripAgyBoxSides(lines[i]).trim()
    if (!t) continue
    if (agyExpandedTitleRe.test(t) || agyExpandedReqPermRe.test(t) || agyExpandedScrollCmdRe.test(t) || agyExpandedFullCmdLineRe.test(t)) {
      return true
    }
    if (t.includes('Full Command:')) sawFullCmd = true
    if (sawFullCmd && /\(\d+[–-]\d+\s+of\s+\d+\s+lines\)/i.test(t)) return true
  }
  return false
}

function matchAgySubagentCueText(s: string): { strong: boolean; traj: boolean } {
  const t = s.replace(/\s+/g, ' ').trim()
  if (!t) return { strong: false, traj: false }
  if (agySubagentReadOnlyRe.test(t) || agySubagentBotsReturnRe.test(t) || agySubagentViewingRe.test(t)) {
    return { strong: true, traj: false }
  }
  if (agySubagentTrajectoryRe.test(t)) return { strong: false, traj: true }
  return { strong: false, traj: false }
}

function hasAgyParentReturnBoundaryAfter(lines: string[], afterIdx: number): boolean {
  if (afterIdx + 1 >= lines.length) return false
  for (let j = afterIdx + 1; j < lines.length; j++) {
    const raw = lines[j]
    if (isSolidRuleLine(raw)) {
      let sawPrompt = false
      const limit = Math.min(lines.length, j + 10)
      for (let k = j + 1; k < limit; k++) {
        const lk = lines[k]
        if (menuLine.test(lk)) break
        if (isSolidRuleLine(lk)) {
          if (sawPrompt) return true
          break
        }
        if (agyParentPromptLineRe.test(lk)) sawPrompt = true
      }
    }
  }
  return false
}

function isAgySubagentOrAgentView(lines: string[]): boolean {
  if (!lines.length) return false
  const trimmed = trimAgyActiveItemsFooter(lines)
  let end = trimmed.length
  while (end > 0 && !trimmed[end - 1].trim()) end--
  if (end === 0) return false
  const start = 0

  let subEnd = -1
  for (let i = end - 1; i >= start; i--) {
    const raw = trimmed[i]
    const t = stripAgyBoxSides(raw).replace(/\s+/g, ' ').trim()
    if (!t) continue
    const cue = matchAgySubagentCueText(t)
    if (cue.strong || cue.traj) {
      subEnd = i
      break
    }
    if (
      i > start &&
      !isDecorativeLine(trimmed[i - 1]) &&
      !isDecorativeLine(raw) &&
      !menuLine.test(trimmed[i - 1]) &&
      !menuLine.test(raw) &&
      !/^(?:● |⏺ |• |■ )/.test(raw)
    ) {
      const prev = stripAgyBoxSides(trimmed[i - 1]).replace(/\s+/g, ' ').trim()
      if (prev) {
        const prevCue = matchAgySubagentCueText(prev)
        if (!prevCue.strong && !prevCue.traj) {
          const soft = matchAgySubagentCueText(`${prev} ${t}`)
          const hard = matchAgySubagentCueText(`${prev}${t}`)
          if (soft.strong || soft.traj || hard.strong || hard.traj) {
            subEnd = i
            break
          }
        }
      }
    }
  }
  if (subEnd < 0) return false
  return !hasAgyParentReturnBoundaryAfter(trimmed.slice(0, end), subEnd)
}

function hasAgyAmendInputBelowOptions(lines: string[]): boolean {
  let end = lines.length
  while (end > 0 && !lines[end - 1].trim()) end--
  // Peel trailing footer lines first.
  let skipped = 0
  while (end > 0 && skipped < 12) {
    const l = lines[end - 1]
    const t = stripAgyBoxSides(l).trim()
    if (!t) {
      end--
      skipped++
      continue
    }
    if (menuLine.test(l) || submitRowRe.test(l) || agyYourAnswerLineRe.test(l) || agyAmendInputLineRe.test(l)) break
    const escDis = matchWrappedAgyEscDisabledFooter(lines, end - 1)
    if (escDis) {
      skipped += end - escDis.start
      end = escDis.start
      continue
    }
    if (isStrictMenuKeyHintLine(l) || isDecorativeLine(l) || isStatusFooterLine(l) || isScrollHint(l)) {
      end--
      skipped++
      continue
    }
    if (end >= 2 && !menuLine.test(lines[end - 2]) && !agyAmendInputLineRe.test(lines[end - 2]) && !agyYourAnswerLineRe.test(lines[end - 2])) {
      const a = stripAgyBoxSides(lines[end - 2]).trim()
      if (a && (isStrictMenuKeyHintLine(`${a} ${t}`) || isStrictMenuKeyHintLine(`${a}${t}`))) {
        end -= 2
        skipped += 2
        continue
      }
    }
    break
  }
  if (end <= 1) return false
  const limit = Math.max(0, end - 12)
  let sawPrompt = false
  for (let i = end - 1; i >= limit; i--) {
    const l = lines[i]
    if (menuLine.test(l)) return sawPrompt
    if (submitRowRe.test(l) || agyYourAnswerLineRe.test(l)) return false
    if (isScrollHint(l)) continue
    if (agyAmendInputLineRe.test(l)) {
      sawPrompt = true
      continue
    }
    const t = stripAgyBoxSides(l).trim()
    if (!t || isDecorativeLine(l)) continue
    if (sawPrompt) break
  }
  return false
}

function hasAgyTrailingFooter(lines: string[]): boolean {
  let end = lines.length
  let skipped = 0
  while (end > 0 && skipped < 36) {
    const l = lines[end - 1]
    if (!l.trim()) {
      end--
      continue
    }
    if (
      agyMenuCtxDivRe.test(l) ||
      agyExclusiveFooterStatusRe.test(l) ||
      agyMenuActiveItemRowRe.test(l) ||
      /^[ \t]*(?:·[ \t]*)?\d+[ \t]+(?:background[ \t]+tasks?|task\(s\)|subagents?)\b/i.test(l) ||
      (end >= 2 && agyMenuStatusPairHeadRe.test(lines[end - 2]) && agyMenuStatusPairTailRe.test(l))
    ) {
      return true
    }
    if (agyMenuRuleRe.test(l) || agyMenuActiveSummaryRe.test(l)) {
      end--
      skipped++
      continue
    }
    break
  }
  return false
}

function trimAgyActiveItemsFooter(lines: string[]): string[] {
  let end = lines.length
  let skipped = 0
  while (end > 0 && skipped < 36) {
    const l = lines[end - 1]
    if (!l.trim()) {
      end--
      continue
    }
    if (
      agyMenuRuleRe.test(l) ||
      agyMenuCtxDivRe.test(l) ||
      agyMenuFooterStatusRe.test(l) ||
      agyMenuActiveSummaryRe.test(l) ||
      agyMenuActiveItemRowRe.test(l)
    ) {
      end--
      skipped++
      continue
    }
    if (end >= 2 && agyMenuStatusPairHeadRe.test(lines[end - 2]) && agyMenuStatusPairTailRe.test(l)) {
      end -= 2
      skipped += 2
      continue
    }
    break
  }
  if (end === lines.length || end <= 0) return lines
  return lines.slice(0, end)
}

function hasAgyWriteInOpen(lines: string[]): boolean {
  let end = lines.length
  while (end > 0 && !lines[end - 1].trim()) end--
  const limit = Math.max(0, end - 18)
  for (let i = end - 1; i >= limit; i--) {
    const l = lines[i]
    if (agyYourAnswerLineRe.test(l)) {
      for (let j = i + 1; j < end; j++) {
        if (menuLine.test(lines[j]) || /^(?:● |⏺ |• |■ )/.test(lines[j])) return false
      }
      return true
    }
    if (menuLine.test(l)) break
  }
  return false
}
const choiceHead = /^[\s│|]*(?:[↑↓]\s*)?(?:[❯›>▶→●◉])?(?:\s*[↑↓])?\s*[1-9][.)]\s+(?:\[[ ✔✓xX]\]\s+)?/
const choiceHeadNum = /^[\s│|]*(?:[↑↓]\s*)?(?:[❯›>▶→●◉])?(?:\s*[↑↓])?\s*[1-9][.)]\s+/
const choiceHeadBase = /^[\s│|]*(?:[↑↓]\s*)?(?:[❯›>▶→●◉])?(?:\s*[↑↓])?\s*[1-9][.)]\s(?:\[[ ✔✓xX]\]\s)?/
const choiceHeadNumBase = /^[\s│|]*(?:[↑↓]\s*)?(?:[❯›>▶→●◉])?(?:\s*[↑↓])?\s*[1-9][.)]\s/
const checkboxPrefixRe = /^\[[ ✔✓xX]\]\s+/
const lead = (l: string) => /^[\s│|]*/.exec(l)![0].length

// Claude Code AskUserQuestion side-by-side preview box and footer chrome.
// Kept in exact parity with internal/convo/menu_enter.go.
const previewTopRe = /^((?:.*?\S)?)\s{2,}[┌╭][─━]+[┐╮]\s*$/
const previewBotRe = /^((?:.*?\S)?)\s{2,}[└╰][─━]+[┘╯]\s*$/
const previewCutRe = /^((?:.*?\S)?)\s{2,}[├┣][─━\s]*✂\uFE0F?[─━\s]*\d+\s+lines?\s+hidden[─━\s]*[┤┫]\s*$/i
const previewMidRe = /^((?:.*?\S)?)\s{2,}[├┣][─━]+.*[┤┫]\s*$/
const previewBodyRe = /^((?:.*?\S)?)\s{2,}[│┃].*[│┃]\s*$/
const stackedTopRe = /^\s*[┌╭][─━]+[┐╮]\s*$/
const stackedBotRe = /^\s*[└╰][─━]+[┘╯]\s*$/
const stackedBodyRe = /^\s*[│┃].*[│┃]\s*$/
const stackedMidRe = /^\s*[├┣][─━]+.*[┤┫]\s*$/
const notesHintRe = /^\s*Notes:\s*press\s+n\b/i
const notesContRe = /^\s+(?:to\s+add\s+notes|add\s+notes|notes)\s*$/i
const chatFooterRe = /^\s*Chat about this\s*$/i
const chatRowRe = /^\s*(?:❯\s+)?Chat about this\s*$/i
const submitRowRe = /^(?:\s*([❯›>])\s+|\s+)(Submit(?:\s+All)?|Next)\s*$/
const askFooterCueRe = /\bto\s+navigate\b|\bto\s+switch\b|\bspace\s+(?:to\s+)?toggle\b|\benter\s+(?:to\s+)?(?:select|submit(?:\s+all)?)\b|\bnotes:\s*press\s+n\b|←\s*back|→\s*next|\besc\s+(?:to\s+)?(?:skip|later)\b/i

const maxContLines = 12
const menuFooterLimit = 6

// Whether line i goes on with the choice above it.
const scrolledRowRe = /^\s*(?:[❯›]\s*)?[↑↓]\s*\d{1,2}[.)]\s/

function goesOn(lines: string[], i: number, beside = false, codex = false): boolean {
  const trimmed = lines[i].trim()
  if (
    !moreLine.test(lines[i]) ||
    isAskKeyHintLine(trimmed) ||
    isCompleteFooter(trimmed) ||
    isPreviewCutLine(lines[i]) ||
    notesHintRe.test(lines[i]) ||
    isScrollHint(lines[i]) ||
    isCodexScrollArrow(lines[i]) ||
    chatRowRe.test(lines[i]) ||
    submitRowRe.test(lines[i])
  ) {
    return false
  }
  const limit = codex ? maxContLines + 6 : maxContLines
  const l = lead(lines[i])
  for (let j = i - 1; j >= 0 && i - j <= limit; j--) {
    const head = choiceHead.exec(lines[j])
    if (head && menuLine.test(lines[j])) {
      const h = head[0].length
      const hNum = choiceHeadNum.exec(lines[j])?.[0].length ?? h
      const hBase = choiceHeadBase.exec(lines[j])?.[0].length ?? h
      const hNumBase = choiceHeadNumBase.exec(lines[j])?.[0].length ?? hNum
      if (!head[0].includes('❯') && !head[0].includes('›') && !scrolledRowRe.test(lines[j]) && lead(lines[j]) >= l && hNumBase > l) {
        continue
      }
      if (codex) return l >= hNumBase
      const hasScrollArrow = head[0].includes('↑') || head[0].includes('↓')
      if (beside) {
        const minLead = hasScrollArrow ? hNumBase - 3 : hNumBase - 1
        return l >= minLead && l <= h
      }
      if (hasScrollArrow && (l === h - 2 || l === hNum - 2 || l === hBase - 2 || l === hNumBase - 2)) return true
      return l === h || l === hNum || l === hBase || l === hNumBase
    }
    if (!moreLine.test(lines[j])) return false
  }
  return false
}

function stripPreviewLine(
  line: string,
  allowTop: boolean,
  allowBot: boolean,
  allowBody: boolean,
): { left: string; kind: 'top' | 'bot' | 'cut' | 'mid' | 'body' } | null {
  if (allowTop) {
    const m = previewTopRe.exec(line)
    if (m) return { left: m[1], kind: 'top' }
  }
  if (allowBot) {
    const m = previewBotRe.exec(line)
    if (m) return { left: m[1], kind: 'bot' }
  }
  if (allowBody) {
    let m = previewCutRe.exec(line)
    if (m) return { left: m[1], kind: 'cut' }
    m = previewMidRe.exec(line)
    if (m) return { left: m[1], kind: 'mid' }
    m = previewBodyRe.exec(line)
    if (m) return { left: m[1], kind: 'body' }
  }
  return null
}

function isTrailingLineBelowPreview(lines: string[], i: number): boolean {
  const l = lines[i]
  if (!l.trim()) return true
  if (isDecorativeLine(l) || isStatusFooterLine(l) || isPreviewCutLine(l) || hintLine.test(l) || keyHint.test(l)) return true
  if (!l.includes('❯') && (chatFooterRe.test(l) || notesHintRe.test(l))) return true
  if (i > 0 && notesContRe.test(l) && notesHintRe.test(lines[i - 1])) return true
  if (
    i > 0 &&
    !l.includes('❯') &&
    !menuLine.test(l) &&
    !lines[i - 1].includes('❯') &&
    !menuLine.test(lines[i - 1]) &&
    (keyHint.test(lines[i - 1].trim() + ' ' + l.trim()) ||
      isAskKeyHintLine(lines[i - 1].trim() + ' ' + l.trim()) ||
      isAskKeyHintLine(lines[i - 1].trim() + l.trim()))
  ) {
    return true
  }
  if (
    i > 1 &&
    !l.includes('❯') &&
    !menuLine.test(l) &&
    !lines[i - 1].includes('❯') &&
    !menuLine.test(lines[i - 1]) &&
    !lines[i - 2].includes('❯') &&
    !menuLine.test(lines[i - 2])
  ) {
    const a = lines[i - 2].trim()
    const b = lines[i - 1].trim()
    const c = l.trim()
    if (
      a &&
      b &&
      c &&
      (isAskKeyHintLine(`${a} ${b} ${c}`) ||
        isAskKeyHintLine(`${a}${b}${c}`) ||
        isAskKeyHintLine(`${a} ${b}${c}`) ||
        isAskKeyHintLine(`${a}${b} ${c}`))
    ) {
      return true
    }
  }
  if (menuLine.test(l) || submitRowRe.test(l)) return true
  if (moreLine.test(l) && i > 0) {
    for (let j = i - 1; j >= 0 && i - j <= maxContLines; j--) {
      if (menuLine.test(lines[j])) return true
      if (!moreLine.test(lines[j])) break
    }
  }
  return false
}

function stripBesidePreview(lines: string[]): { lines: string[]; previewOnly: boolean[] | null; beside: boolean } {
  let n = lines.length
  while (n > 0 && !lines[n - 1].trim()) n--
  if (n < 2) return { lines, previewOnly: null, beside: false }
  const minIdx = Math.max(0, n - 60)
  for (let bot = n - 1; bot >= minIdx; bot--) {
    if (stripPreviewLine(lines[bot], false, true, false)) {
      let boxTop = -1
      let allBody = true
      const lim = Math.max(0, bot - 40)
      for (let i = bot - 1; i >= lim; i--) {
        const hit = stripPreviewLine(lines[i], true, false, true)
        if (!hit) {
          allBody = false
          break
        }
        if (hit.kind === 'top') {
          boxTop = i
          break
        }
      }
      if (boxTop < 0 && allBody && lim === 0 && bot >= 1) boxTop = 0
      if (boxTop >= 0) {
        let hasOpt = false
        const stripped: string[] = []
        for (let i = boxTop; i <= bot; i++) {
          const hit = stripPreviewLine(lines[i], i === boxTop, i === bot, i < bot)
          const left = hit ? hit.left : ''
          stripped.push(left)
          if (menuLine.test(left)) hasOpt = true
        }
        if (hasOpt) {
          const out = lines.slice()
          const previewOnly = new Array<boolean>(lines.length).fill(false)
          for (let i = boxTop; i <= bot; i++) {
            out[i] = stripped[i - boxTop]
            if (!out[i].trim()) previewOnly[i] = true
          }
          return { lines: out, previewOnly, beside: true }
        }
      }
    }
    if (!isTrailingLineBelowPreview(lines, bot)) break
  }
  return { lines, previewOnly: null, beside: false }
}

function matchStackedPreviewTop(lines: string[], bot: number): number {
  if (!stackedBotRe.test(lines[bot])) return -1
  const lim = Math.max(0, bot - 40)
  for (let j = bot - 1; j >= lim; j--) {
    if (stackedTopRe.test(lines[j])) return j
    if (!stackedBodyRe.test(lines[j]) && !stackedMidRe.test(lines[j]) && !isPreviewCutLine(lines[j])) return -1
  }
  return -1
}

// Whether line i is a column-0 (or lightly indented) wrapped continuation line
// strictly sandwiched between numbered choice (nextKey - 1) above it and
// choice nextKey below it (e.g. Antigravity CLI wrapping long "always allow
// for commands that start with '...'" options onto column 0).
function goesBetween(lines: string[], i: number, nextKey: number): boolean {
  if (nextKey <= 1) return false
  const trimmed = lines[i].trim()
  if (!trimmed || keyHint.test(lines[i]) || between.test(lines[i]) || /[?？]$/.test(trimmed)) return false
  for (let j = i - 1; j >= 0 && i - j <= maxContLines; j--) {
    const m = menuLine.exec(lines[j])
    if (m) return Number(m[2]) === nextKey - 1
    const t = lines[j].trim()
    if (!t || keyHint.test(lines[j]) || between.test(lines[j]) || /[?？]$/.test(t)) return false
  }
  return false
}

// Whether line i is a column-0 wrapped continuation of the LAST numbered option
// (when no subsequent numbered option exists below it, e.g. Antigravity CLI
// narrow pane wrapping a long path on option 2 of 2).
function goesAfterLast(lines: string[], i: number, hasFooterCue: boolean): boolean {
  if (i <= 0) return false
  const raw = lines[i]
  if (!raw || raw[0] === ' ' || raw[0] === '\t') return false
  const trimmed = raw.trim()
  if (
    !trimmed ||
    keyHint.test(raw) ||
    isAskKeyHintLine(trimmed) ||
    between.test(raw) ||
    isDecorativeLine(raw) ||
    isStatusFooterLine(raw) ||
    isScrollHint(raw) ||
    submitRowRe.test(raw) ||
    menuLine.test(raw) ||
    /^(?:●|⏺|⎿|❯|›)\s/.test(raw) ||
    /[?？]$/.test(trimmed)
  ) {
    return false
  }
  const prevRaw = lines[i - 1]
  if (!prevRaw || prevRaw.endsWith(' ') || prevRaw.endsWith('\t')) return false
  const prevTrimmed = prevRaw.trim()
  if (!prevTrimmed || /[?？]$/.test(prevTrimmed)) return false
  const pathWrap = isSoftWrappedPathJoin(prevTrimmed, trimmed)
  if (!pathWrap) {
    if (!hasFooterCue || hintLine.test(raw) || prevTrimmed.length < 16 || /[.!]$/.test(prevTrimmed)) {
      return false
    }
  }
  for (let j = i - 1; j >= 0 && i - j <= maxContLines; j--) {
    const m = menuLine.exec(lines[j])
    if (m) return Number(m[2]) >= 2
    const t = lines[j].trim()
    if (!t || keyHint.test(lines[j]) || between.test(lines[j]) || isDecorativeLine(lines[j]) || /[?？]$/.test(t)) return false
    if (j > 0 && !moreLine.test(lines[j]) && (lines[j][0] === ' ' || lines[j][0] === '\t' || lines[j - 1].endsWith(' ') || lines[j - 1].endsWith('\t'))) {
      return false
    }
  }
  return false
}

function isCJKOrFullWidth(cp: number): boolean {
  return (
    (cp >= 0x3001 && cp <= 0x303f) ||
    (cp >= 0x3040 && cp <= 0x30ff) ||
    (cp >= 0x31f0 && cp <= 0x31ff) ||
    (cp >= 0x3400 && cp <= 0x4dbf) ||
    (cp >= 0x4e00 && cp <= 0x9fff) ||
    (cp >= 0xf900 && cp <= 0xfaff) ||
    (cp >= 0xfe30 && cp <= 0xfe4f) ||
    (cp >= 0xff01 && cp <= 0xff60) ||
    (cp >= 0xffe0 && cp <= 0xffe6) ||
    (cp >= 0x20000 && cp <= 0x3ffff)
  )
}

function isFullWidthPunct(cp: number): boolean {
  return (
    (cp >= 0x3001 && cp <= 0x303f) ||
    (cp >= 0xfe30 && cp <= 0xfe4f) ||
    (cp >= 0xff01 && cp <= 0xff0f) ||
    (cp >= 0xff1a && cp <= 0xff20) ||
    (cp >= 0xff3b && cp <= 0xff40) ||
    (cp >= 0xff5b && cp <= 0xff60)
  )
}

const openingFullWidthPunct = new Set([
  0x3008, 0x300a, 0x300c, 0x300e, 0x3010, 0x3014, 0x3016, 0x3018, 0x301a,
  0xff08, 0xff3b, 0xff5b, 0x201c, 0x2018,
])

const closingFullWidthPunct = new Set([
  0x3001, 0x3002, 0x3009, 0x300b, 0x300d, 0x300f, 0x3011, 0x3015, 0x3017, 0x3019, 0x301b,
  0xff0c, 0xff0e, 0xff1a, 0xff1b, 0xff01, 0xff1f, 0xff09, 0xff3d, 0xff5d,
])

function lastCodePoint(s: string): number {
  const chars = [...s]
  return chars.length ? chars[chars.length - 1].codePointAt(0)! : -1
}

function firstCodePoint(s: string): number {
  return s.length ? s.codePointAt(0)! : -1
}

function nextCJKUnitCols(b: string): number {
  if (!b) return 0
  const chars = [...b]
  const first = chars[0].codePointAt(0)!
  if (openingFullWidthPunct.has(first)) {
    let end = 1
    if (end < chars.length) end++
    while (end < chars.length && closingFullWidthPunct.has(chars[end].codePointAt(0)!)) end++
    return textCols(chars.slice(0, end).join(''))
  }
  if (isCJKOrFullWidth(first)) {
    let end = 1
    while (end < chars.length && closingFullWidthPunct.has(chars[end].codePointAt(0)!)) end++
    return textCols(chars.slice(0, end).join(''))
  }
  let end = 0
  while (end < chars.length && !/\s/.test(chars[end]) && !isCJKOrFullWidth(chars[end].codePointAt(0)!)) end++
  if (end === 0) end = 1
  return textCols(chars.slice(0, end).join(''))
}

function isCJKWrapJoin(a: string, b: string, prevRawCols: number, maxLineCols: number): boolean {
  if (!a || !b || maxLineCols <= 0 || prevRawCols <= 0) return false
  const last = lastCodePoint(a)
  const first = firstCodePoint(b)
  if (!((isCJKOrFullWidth(last) && isCJKOrFullWidth(first)) || isFullWidthPunct(last) || closingFullWidthPunct.has(first))) {
    return false
  }
  let unit = nextCJKUnitCols(b)
  if (unit < 2 && isCJKOrFullWidth(first)) unit = 2
  return prevRawCols + unit > maxLineCols
}

function isCodexPathContStart(next: string): boolean {
  if (!next) return false
  const cp = firstCodePoint(next)
  if (cp === 0x2e) return !next.startsWith('./') && !next.startsWith('../')
  if ((cp >= 0x41 && cp <= 0x5a) || (cp >= 0x61 && cp <= 0x7a) || (cp >= 0x30 && cp <= 0x39) || cp === 0x5f) return true
  return cp >= 0x80 && !/\s/.test(String.fromCodePoint(cp))
}

function isCodexScrollArrow(l: string): boolean {
  const t = l.trim()
  return t === '↓' || t === '↑'
}

// A choice of Codex's wrapped: rejoined without spurious spaces at forced
// CJK/full-width wraps, mid-hyphen breaks, backtick-span path "/" wraps,
// closing backticks, or full-width mid-token hard wraps (kept in exact parity
// with internal/convo/menu_enter.go).
function joinWrappedCodex(acc: string, prevPart: string, b: string, prevRawCols: number, maxLineCols: number): string {
  if (isCJKWrapJoin(acc, b, prevRawCols, maxLineCols)) return acc + b
  if (/[A-Za-z0-9]-$/.test(acc)) return acc + b
  const ticks = (acc.match(/`/g) ?? []).length
  if (ticks % 2 === 1 && b) {
    if (b[0] === '`') return acc + b
    if (acc.endsWith('/')) {
      if (acc.endsWith(':/') && b[0] === '/') return acc + b
      if (isCodexPathContStart(b)) return acc + b
    }
    if (prevPart && !/[ \t]/.test(prevPart) && maxLineCols >= 20 && prevRawCols >= maxLineCols - 1) {
      const ch = b[0]
      if (ch !== '|' && ch !== '&' && ch !== '>' && ch !== '<' && ch !== ';') return acc + b
    }
  }
  return acc + ' ' + b
}

const codexShortcutEndRe = /\([a-z]+\)$/i
const codexYesProceedEndRe = /\(y\)$/i
const codexDontAskStartRe = /^yes,?\s+and\s+don['’]t\s+ask\s+again\b/i
const codexNoTellStartRe = /^no,?\s+and\s+tell\s+codex\b/i
const codexEscEndRe = /\(esc\)$/i
const codexElideRe = /^\s*\[…\s+\d+\s+lines?\]\s+\^a\s+view\s+all\s*$/i

function codexOptionTruncated(label: string, hasOpt1Shortcut: boolean): boolean {
  if (((label.match(/`/g) ?? []).length) % 2 === 1) return true
  if (hasOpt1Shortcut) {
    if (codexDontAskStartRe.test(label) && !codexShortcutEndRe.test(label)) return true
    if (codexNoTellStartRe.test(label) && !codexEscEndRe.test(label)) return true
  }
  return false
}

function matchWrapSegmentsInCmd(segs: string[], cmd: string): string {
  if (segs.length < 2 || !cmd) return ''
  for (const seg of segs) {
    if (!seg) return ''
  }
  const first = segs[0]
  if (!cmd.startsWith(first)) return ''
  let pos = first.length
  for (let k = 1; k < segs.length; k++) {
    const next = segs[k]
    if (cmd.startsWith(next, pos)) {
      pos += next.length
    } else if (pos < cmd.length && cmd[pos] === ' ' && cmd.startsWith(next, pos + 1)) {
      pos += 1 + next.length
    } else {
      return ''
    }
  }
  const cand = cmd.slice(0, pos)
  if (/[\r\n\t]/.test(cand)) return ''
  return cand
}

// Refine ONLY the display text of a Codex approval option label using the
// rollout log's cmd. The screen's in-line spacing is authoritative: wrappedLabel
// carries '\n' at terminal wrap points, and cmd may ONLY choose whether each
// wrap point inside the backtick span becomes "" or a single " ". Never extends
// a truncated label (preserves trailing "…") and never rewrites in-line text.
export function refineCodexChoiceLabel(label: string, cmd: string, wrappedLabel?: string): string {
  if (!label || !cmd || !wrappedLabel) return label
  const wOpen = wrappedLabel.indexOf('`')
  const lOpen = label.indexOf('`')
  if (wOpen < 0 || lOpen < 0) return label
  const wAfter = wrappedLabel.slice(wOpen + 1)
  const lAfter = label.slice(lOpen + 1)
  let wSpan: string
  let lSuffix: string
  const wClose = wAfter.indexOf('`')
  if (wClose >= 0) {
    const lClose = lAfter.indexOf('`')
    if (lClose < 0) return label
    wSpan = wAfter.slice(0, wClose)
    lSuffix = lAfter.slice(lClose)
  } else if (wAfter.endsWith('…') && lAfter.endsWith('…')) {
    wSpan = wAfter.slice(0, -1)
    lSuffix = '…'
  } else {
    return label
  }
  if (!wSpan.includes('\n')) return label
  const segs = wSpan.split('\n')
  if (segs.some((s) => !s)) return label
  const refined = matchWrapSegmentsInCmd(segs, cmd)
  if (!refined) return label
  return label.slice(0, lOpen + 1) + refined + lSuffix
}

// Refine display labels ONLY (never mutate rawLabel, so the choice value
// submitted to the server stays the screen-derived target).
export function refineCodexChoices(opts: Choice[], cmd?: string): Choice[] {
  if (!cmd || !opts.length) return opts
  let changed = false
  const out = opts.map((o) => {
    const base = o.rawLabel ?? o.label
    const refined = refineCodexChoiceLabel(base, cmd, o.wrappedLabel)
    if (refined === base) return o
    const nextLabel = refined.length > maxCodexLabel ? refined.slice(0, maxCodexLabel - 1) + '…' : refined
    if (nextLabel === o.label) return o
    changed = true
    return { ...o, label: nextLabel }
  })
  return changed ? out : opts
}

const pathTokenCharRe = /^[A-Za-z0-9_.\-/]$/
const commonFollowWords = new Set(['in', 'for', 'from', 'with', 'and', 'or', 'to', 'on', 'at', 'by', 'of', 'the', 'this', 'that', 'permanently'])

function isSoftWrappedPathJoin(prev: string, next: string): boolean {
  if (!prev || !next) return false
  if (/[A-Za-z0-9]-$/.test(prev)) return pathTokenCharRe.test(next[0])
  if (prev.endsWith('/')) return pathTokenCharRe.test(next[0])
  const lastSp = Math.max(prev.lastIndexOf(' '), prev.lastIndexOf('\t'))
  const lastTok = lastSp >= 0 ? prev.slice(lastSp + 1) : prev
  if (lastTok.includes('/') && pathTokenCharRe.test(prev[prev.length - 1]) && pathTokenCharRe.test(next[0])) {
    const sp = next.search(/[ \t]/)
    const firstNext = sp >= 0 ? next.slice(0, sp) : next
    if (/[/._-]/.test(firstNext) || !commonFollowWords.has(firstNext.toLowerCase())) return true
  }
  return false
}

// A line between choices: a rule (Claude Code's questions put their last
// choices under one: "4. Chat about this"). Only in such a question.
const between = /^[\s│|]*[─━]{4,}[\s─━]*$/

// Claude Code's questions (AskUserQuestion) say how to go through them and
// end with a choice to type an answer or talk it over; they put a line
// under each choice that tells of it: there, a choice's further lines are
// that, not the rest of its words wrapped. A permission prompt has neither.
const describes = /to navigate|to switch|space to toggle|enter to (?:select|submit)/i
const ownAnswer = /^(?:(?:\[[ ✔✓xX]\]\s+)?Type something(?:\s+else)?\.?|Chat about this)$/i

// AskUserQuestion tab bar patterns (single-line and wrapped, matching
// askScreen.ts and internal/convo/prompt_semantic.go parseAskTabBarBlock) so
// question() stops before the tab header without swallowing a question that
// starts with "Submit" or "✔ Submit".
const askNewMultiTabRe = /^[ \t]*Ask[ \t]{2,}\S.*?[ \t]{2,}Submit[ \t]*$/
const askNewLoneTabRe = /^[ \t]*Ask[ \t]+·[ \t]+\S.*$/
const askLegacyMultiTabRe = /^\s*(?:←\s+)?(?:[☐☒☑]\s+\S.*?\s+)+[✔✓]\s+Submit(?:\s+→)?\s*$/
const askLegacyArrowTabRe = /^[ \t]*←[ \t]+[☐☒☑✔✓][ \t]+\S.*→[ \t]*$/
const askLegacyLoneTabRe = /^\s*[☐☒]\s+\S.*$/
const askNewTabStartRe = /^[ \t]*Ask[ \t]{2,}\S/
const askNewTabSubmitEndRe = /^[ \t]*(?:\S.*?[ \t]{2,})?Submit[ \t]*$/
const askLegacyTabStartRe = /^[ \t]*(?:←[ \t]+)?[☐☒☑✔✓][ \t]+\S/
const askLegacyTabContRe = /^[ \t]*[☐☒☑✔✓][ \t]+\S/
const askLegacyTabSubmitEndRe = /^[ \t]*(?:[☐☒☑✔✓][ \t]+\S.*?[ \t]+)?[✔✓][ \t]+Submit(?:[ \t]+→)?[ \t]*$/

function isSingleLineAskTabBar(l: string): boolean {
  return (
    askNewMultiTabRe.test(l) ||
    askNewLoneTabRe.test(l) ||
    askLegacyMultiTabRe.test(l) ||
    askLegacyArrowTabRe.test(l) ||
    askLegacyLoneTabRe.test(l)
  )
}

function isWrappedAskTabCont(l: string): boolean {
  if (isDecorativeLine(l) || l.includes('❯') || /^\s*│/.test(l) || menuLine.test(l)) return false
  if (/^\s*(?:(?:\d{1,2}\.\s+)?Chat about this|Review your answers)\s*$/i.test(l)) return false
  return true
}

function countNewAskTabSegment(s: string): number {
  const t = s.trim()
  if (!t) return 0
  const parts = t.split(/[ \t]{2,}/)
  let n = 0
  for (const part of parts) {
    const trimmed = part.trim().replace(/[ \t]+[✔✓]$/, '').trim()
    if (!trimmed || trimmed === '✔' || trimmed === '✓' || [...trimmed].length > 48) return -1
    n++
  }
  return n > 0 ? n : -1
}

function countLegacyAskTabs(joined: string): number {
  let s = joined.trim()
  s = s.replace(/^←\s*/, '').replace(/\s*→$/, '').trim()
  s = s.replace(/\s*[✔✓]\s+Submit$/, '').trim()
  const re = /\s{2,}[☐☒☑]/.test(s)
    ? /([☐☒☑])\s+(\S.*?)(?=\s{2,}[☐☒☑]|\s*$)/g
    : /([☐☒☑])\s+(\S.*?)(?=\s+[☐☒☑]|\s*$)/g
  let n = 0
  for (const m of s.matchAll(re)) {
    if (m[2].trim()) n++
  }
  return n
}

function wrappedAskTabEndFrom(lines: string[], start: number, endLimit: number): number {
  if (start < 0 || start >= endLimit) return -1
  const first = lines[start]
  // Complete single-line bars never extend onto a following line.
  if (askNewMultiTabRe.test(first) || askNewLoneTabRe.test(first) || askLegacyMultiTabRe.test(first) || askLegacyArrowTabRe.test(first)) {
    return -1
  }
  const lim = Math.min(endLimit, start + 5)
  if (askNewTabStartRe.test(first) && !askNewLoneTabRe.test(first)) {
    const restFirst = first.trim().replace(/^Ask/, '').trim()
    if (restFirst && !restFirst.startsWith('·')) {
      let total = countNewAskTabSegment(restFirst)
      if (total > 0) {
        for (let k = start + 1; k < lim; k++) {
          if (!isWrappedAskTabCont(lines[k])) break
          const cand = lines[k]
          if (askNewTabSubmitEndRe.test(cand)) {
            const t = cand.trim()
            const tail = t === 'Submit' ? '' : t.replace(/[ \t]{2,}Submit$/, '').trim()
            const tailCount = countNewAskTabSegment(tail)
            if (tailCount >= 0 && total + tailCount >= 2) return k
            break
          }
          const midCount = countNewAskTabSegment(cand)
          if (midCount <= 0) break
          total += midCount
        }
      }
    }
  }
  if (askLegacyTabStartRe.test(first)) {
    const parts = [first.trim()]
    for (let k = start + 1; k < lim; k++) {
      if (!isWrappedAskTabCont(lines[k])) break
      const cand = lines[k]
      if (askLegacyTabSubmitEndRe.test(cand)) {
        const joined = [...parts, cand.trim()].join('  ')
        if (countLegacyAskTabs(joined) >= 2) return k
        break
      }
      if (!askLegacyTabContRe.test(cand)) break
      parts.push(cand.trim())
    }
  }
  return -1
}

function isAskTabBoundaryAt(lines: string[], idx: number): boolean {
  if (idx < 0 || idx >= lines.length) return false
  if (isSingleLineAskTabBar(lines[idx])) return true
  for (let st = Math.max(0, idx - 4); st < idx; st++) {
    if (wrappedAskTabEndFrom(lines, st, idx + 1) === idx) return true
  }
  return false
}

function isHintPartCandidate(l: string): boolean {
  const t = l.trim()
  if (!t || l.includes('❯') || menuLine.test(l) || submitRowRe.test(l) || chatRowRe.test(l)) return false
  if (isRuleLine(l) || isBoxLine(l) || isScrollHint(l) || isStatusFooterLine(l) || isPreviewCutLine(l)) return false
  return true
}

function joinWrappedAskHintEnd(lines: string[], end: number): { start: number; text: string } | null {
  if (end < 0 || end >= lines.length || !isHintPartCandidate(lines[end])) return null
  let lo = end
  const minLo = Math.max(0, end - 5)
  while (lo > minLo && isHintPartCandidate(lines[lo - 1])) lo--
  for (let s = lo; s <= end; s++) {
    const parts: string[] = []
    for (let i = s; i <= end; i++) parts.push(lines[i].trim())
    const matched = matchWrappedAskKeyHint(parts)
    if (matched) return { start: s, text: matched }
  }
  return null
}

function hasCueInTail(lines: string[], start: number, end: number, re: RegExp): boolean {
  for (let i = start; i < end; i++) {
    if (re.test(lines[i])) return true
    if (
      i > start &&
      !lines[i].includes('❯') &&
      !menuLine.test(lines[i]) &&
      !lines[i - 1].includes('❯') &&
      !menuLine.test(lines[i - 1])
    ) {
      const prev = lines[i - 1].trim()
      const cur = lines[i].trim()
      if (prev && cur && re.test(`${prev} ${cur}`)) return true
    }
    const wrapped = joinWrappedAskHintEnd(lines, i)
    if (wrapped && wrapped.start >= start && re.test(wrapped.text)) return true
  }
  return false
}

const narrowConfirmCueRe = /\benter\s+to\s+confirm\b/i
const checkboxChoiceLineRe = /^[\s│|]*(?:[❯›])?\s*[1-9][.)]\s+\[[ ✔✓xX]\]\s+\S/

// Narrow (<80 col) Claude Code 2.1.347 omits "↑/↓ to navigate" from multi-select
// footers ("enter to confirm · esc to cancel"). Only treat that footer as an
// AskUserQuestion cue when real Ask structure exists directly above it so
// permission, trust, plan, and /model menus are never misclassified.
function hasNarrowAskConfirmCue(lines: string[], end: number): boolean {
  const cueStart = Math.max(0, end - 12)
  if (!hasCueInTail(lines, cueStart, end, narrowConfirmCueRe)) return false
  const lim = Math.max(0, end - 40)
  let hasSubmit = false
  let checkboxOpts = 0
  for (let i = end - 1; i >= lim; i--) {
    const l = lines[i]
    if (/^(?:●|⏺|•|■|⎿)\s/.test(l)) break
    if (isSingleLineAskTabBar(l) || wrappedAskTabEndFrom(lines, i, end) >= 0) return true
    if (submitRowRe.test(l)) hasSubmit = true
    if (checkboxChoiceLineRe.test(l)) checkboxOpts++
    if (hasSubmit && checkboxOpts >= 2) return true
  }
  return false
}

export type Choice = { key: string; label: string; rawLabel?: string; wrappedLabel?: string; exactLabel?: string; desc?: string; keys?: string[]; truncated?: boolean } // (keys: what chooses it, where not its number: cursorMenu; rawLabel: full unclipped option text for backend menu verification; wrappedLabel: option lines joined with '\n' preserving wrap points; exactLabel: wrap-joined option text preserving all in-line whitespace)

// footerSupportsDigitKeys reports whether a menu's footer explicitly advertises
// digit-key selection for its options (e.g. "1-4 to select", "press number to
// pick"). Menus whose footer shows arrow/Enter hints (e.g. "enter continue · esc
// back", "↑/↓ Navigate · enter Confirm", "Press enter to confirm") or omits digit
// hints must be answered with arrow navigation + Enter so the backend verifies
// the highlighted cursor row before pressing Enter. Devin's "1-4 scope" is for
// scope cycling, not choice selection, and is explicitly excluded.
export function footerSupportsDigitKeys(footer: string): boolean {
  const f = footer.replace(/\b1-\d+\s+scope\b/gi, '')
  return /\b(?:1-[2-9]\s+(?:to\s+)?(?:select|choose|pick|confirm|continue)|(?:press\s+)?(?:number|digit)s?\s+(?:to\s+)?(?:select|choose|pick|confirm))\b/i.test(f)
}

const vimEditHintRe = /ctrl\+g\s+to\s+edit\s+in\s+Vim/i

function hasAskTabAboveMenu(lines: string[], top: number): boolean {
  if (top <= 0) return false
  const lim = Math.max(0, top - 24)
  for (let i = top - 1; i >= lim; i--) {
    const l = lines[i]
    if (/^(?:●|⏺|•|■|⎿|❯|›)\s/.test(l) || isRuleLine(l) || isBoxLine(l)) break
    if (isSingleLineAskTabBar(l) || wrappedAskTabEndFrom(lines, i, top) >= 0) return true
  }
  return false
}

// The menu at the end of the screen's lines, read as a question of Claude
// Code's when it is one (its hint there, and one of its own choices an
// answer of one's own), else as any other menu.
function menuAt(
  lines: string[],
  codex = false,
  wideLabel = false,
  rawFooter?: string,
  codexScrollBelow = false,
  requireFooter = false,
  allowCursor = true,
  forceDigits = false,
): { out: Choice[]; top: number; asks: boolean; scrolled: boolean; selected: number } {
  if (
    !codex &&
    (hasCueInTail(lines, Math.max(0, lines.length - 10), lines.length, describes) || hasNarrowAskConfirmCue(lines, lines.length))
  ) {
    const q = readMenu(lines, true, false, false, rawFooter, false, requireFooter, forceDigits)
    if (
      q.out.some((c) => ownAnswer.test(c.label) || c.label === 'Submit' || c.label === 'Submit All' || c.label === 'Next') ||
      (q.out.length >= 2 &&
        (hasCueInTail(lines, Math.max(0, lines.length - 10), lines.length, vimEditHintRe) || hasAskTabAboveMenu(lines, q.top)))
    ) {
      return { ...q, asks: true }
    }
  }
  const m = readMenu(lines, false, codex, wideLabel, rawFooter, codexScrollBelow, requireFooter, forceDigits)
  if (m.out.length || codex || !allowCursor) return { ...m, asks: false }
  return { ...cursorMenu(lines), asks: false, scrolled: false }
}

// A list chosen from by the arrows, its rows not numbered — Claude Code's
// first question in a new folder: "❯ No, exit" over "Yes, I trust this
// folder", "Enter to confirm · Esc to cancel" under them, or Antigravity's
// "> Yes, I trust this folder" / "No, exit" / "↑/↓ Navigate · enter Confirm".
// Each row is chosen by arrow keys taking the mark to it, then Enter.
function cursorMenu(lines: string[]): { out: Choice[]; top: number; selected: number } {
  const none = { out: [], top: -1, selected: -1 }
  let end = lines.length
  while (end > 0 && !lines[end - 1].trim()) end--
  let footerIdx = -1
  for (let i = end - 1; i >= 0 && end - 1 - i < 4; i--) {
    if (!lines[i].trim()) continue
    if (
      /^[\s│|]*(?:Enter to confirm\b|↑\/?↓\s+Navigate\s*·\s*enter\s+Confirm\b)/i.test(lines[i]) &&
      isStrictMenuKeyHintLine(lines[i])
    ) {
      footerIdx = i
      break
    }
    if (/^(?:●|⏺|•|■|⎿|❯|›)\s/.test(lines[i]) || lines[i].includes('❯')) break
    if (!isDecorativeLine(lines[i]) && !hintLine.test(lines[i])) break
  }
  if (footerIdx <= 0) return none
  let e = footerIdx
  while (e > 0 && /^[\s│|]*$/.test(lines[e - 1])) e--
  const rows: { text: string; marked: boolean }[] = []
  let col = -1
  let i = e - 1
  for (; i >= 0 && rows.length <= 4; i--) {
    const m = /^([\s│|]*)([❯>]\s+)?(\S.*?)\s*[│|]?\s*$/.exec(lines[i])
    if (!m) break
    const at = m[1].length + (m[2]?.length ?? 0)
    if (col < 0) col = at
    if (at !== col || (!m[2] && m[1].length < 2)) break
    rows.unshift({ text: m[3], marked: !!m[2] })
  }
  if (rows.length < 2 || rows.length > 4 || rows.filter((r) => r.marked).length !== 1 || rows.some((r) => /^\d+[.)]\s/.test(r.text))) return none
  const at = rows.findIndex((r) => r.marked)
  const out = rows.map((r, k) => ({ key: String(k + 1), label: r.text.length > maxLabel ? r.text.slice(0, maxLabel - 1) + '…' : r.text, rawLabel: r.text, keys: [...Array<string>(Math.abs(k - at)).fill(k > at ? 'down' : 'up'), 'enter'] }))
  return { out, top: i + 1, selected: at }
}

const menuDigitLeadRe = /^([\s│|]*(?:[↑↓]\s*)?(?:[❯›>▶→●◉])?(?:\s*[↑↓])?\s*)[1-9][.)]\s/

function menuRowDigitCol(line: string): number {
  const m = menuDigitLeadRe.exec(line)
  return m ? textCols(m[1]) : -1
}

function menuRowLogicalDigitCol(line: string): number {
  const m = menuDigitLeadRe.exec(line)
  return m ? textCols(m[1].replace(/[↑↓] ?/, '')) : -1
}

function anchorDigitColFromRange(minLogical: number, minPhys: number): number {
  if (minPhys < 0) return -1
  return Math.max(minLogical, minPhys - 1)
}

function findMenuAnchorOptDigitCol(lines: string[], end: number, codex: boolean): number {
  let minPhys = -1
  let minLogical = -1
  let seenNumbered = false
  const limit = Math.max(0, end - 80)
  for (let i = end - 1; i >= limit; i--) {
    const l = lines[i]
    const t = l.trim()
    if (!t) {
      if (seenNumbered) break
      continue
    }
    if (
      /^(?:● |⏺ |⎿ )/.test(l) ||
      (codex && /^(?:• |■ )/.test(l)) ||
      (/^(?:❯ |› )/.test(l) && !menuLine.test(l)) ||
      isUnindentedSolidPureRule(l) ||
      /^\s*[╭┌][─━]{4,}[╮┐]\s*$/.test(l) ||
      isAskTabBoundaryAt(lines, i)
    ) {
      break
    }
    if (submitRowRe.test(l) || chatRowRe.test(l) || between.test(l)) continue
    const m = menuLine.exec(l)
    if (!m) continue
    seenNumbered = true
    const phys = menuRowDigitCol(l)
    const logical = menuRowLogicalDigitCol(l)
    if (phys < 0 || logical < 0) continue
    if (minPhys < 0 || phys < minPhys) minPhys = phys
    if (minLogical < 0 || logical < minLogical) minLogical = logical
  }
  return anchorDigitColFromRange(minLogical, minPhys)
}

// The menu at the end of the screen's lines: its choices and the line it
// begins on (told: read as a question of Claude Code's).
function readMenu(
  lines: string[],
  told: boolean,
  codex = false,
  wideLabel = false,
  rawFooter?: string,
  codexScrollBelow = false,
  requireFooter = false,
  forceDigits = false,
): { out: Choice[]; top: number; scrolled: boolean; selected: number } {
  let previewOnly: boolean[] | null = null
  let beside = false
  if (!codex) {
    const stripped = stripBesidePreview(lines)
    lines = stripped.lines
    previewOnly = stripped.previewOnly
    beside = stripped.beside
  }
  let end = lines.length
  while (end > 0 && !lines[end - 1].trim()) end--
  let hasAskFooter = beside
  if (!codex && !hasAskFooter) {
    const cueStart = Math.max(0, end - 12)
    if (hasCueInTail(lines, cueStart, end, askFooterCueRe) || hasNarrowAskConfirmCue(lines, end)) {
      hasAskFooter = true
    } else {
      for (let i = cueStart; i < end; i++) {
        if (!lines[i].includes('❯') && chatFooterRe.test(lines[i])) {
          hasAskFooter = true
          break
        }
      }
    }
  }
  let footerLimit = 0
  let totalSkipped = 0
  let hasScrollCue = codexScrollBelow
  let hasFooterCue = beside || !!rawFooter
  let seenRealFooter = !!rawFooter
  let maxLineCols = 0
  for (const l of lines) {
    const w = textCols(l.trimEnd())
    if (w > maxLineCols) maxLineCols = w
  }
  const maxFooter = hasAskFooter ? 12 : menuFooterLimit
  const maxSkipped = hasAskFooter ? 48 : menuFooterLimit
  while (
    end > 0 &&
    footerLimit < maxFooter &&
    totalSkipped < maxSkipped &&
    !menuLine.test(lines[end - 1]) &&
    !(hasAskFooter && submitRowRe.test(lines[end - 1])) &&
    !goesOn(lines, end - 1, beside, codex) &&
    !(!told && goesAfterLast(lines, end - 1, hasFooterCue))
  ) {
    const l = lines[end - 1]
    if (previewOnly?.[end - 1]) {
      end--
      totalSkipped++
      continue
    }
    if (!l.trim()) {
      end--
      totalSkipped++
      if (!hasAskFooter) footerLimit++
      continue
    }
    if (!codex) {
      const agStart = bottomAgentListStart(lines, end - 1)
      if (agStart >= 0) {
        totalSkipped += end - agStart
        end = agStart
        continue
      }
    }
    const isTurnLineTop = /^(?:● |⏺ |✻ |• |■ |❯ |› |⎿ )/.test(l) || l.trimStart().startsWith('⎿ ') || l.includes('❯')
    if (isTurnLineTop) break
    if (hasAskFooter) {
      const sTop = matchStackedPreviewTop(lines, end - 1)
      if (sTop >= 0) {
        totalSkipped += end - sTop
        end = sTop
        footerLimit++
        continue
      }
      if (isPreviewCutLine(l)) {
        end--
        totalSkipped++
        footerLimit++
        continue
      }
      if (!l.includes('❯') && (chatFooterRe.test(l) || isScrollHint(l) || notesHintRe.test(l))) {
        end--
        totalSkipped++
        footerLimit++
        continue
      }
      if (end >= 2 && notesContRe.test(l) && notesHintRe.test(lines[end - 2])) {
        end -= 2
        totalSkipped += 2
        footerLimit++
        continue
      }
      const escDis = matchWrappedAgyEscDisabledFooter(lines, end - 1)
      if (escDis) {
        const span = end - escDis.start
        end = escDis.start
        totalSkipped += span
        footerLimit++
        hasFooterCue = true
        seenRealFooter = true
        continue
      }
      const wrappedAskHint = joinWrappedAskHintEnd(lines, end - 1)
      if (wrappedAskHint && wrappedAskHint.start < end - 1) {
        const span = end - wrappedAskHint.start
        end = wrappedAskHint.start
        totalSkipped += span
        footerLimit++
        hasFooterCue = true
        seenRealFooter = true
        continue
      }
      if (
        end >= 2 &&
        !l.includes('❯') &&
        !menuLine.test(l) &&
        !lines[end - 2].includes('❯') &&
        !menuLine.test(lines[end - 2])
      ) {
        const a = lines[end - 2].trim()
        const b = l.trim()
        if (
          a &&
          b &&
          !isAskKeyHintLine(a) &&
          !isCompleteFooter(a) &&
          (isCompleteFooter(`${a} ${b}`) || isStrictMenuKeyHintLine(`${a} ${b}`) || isStrictMenuKeyHintLine(`${a}${b}`))
        ) {
          hasFooterCue = true
          seenRealFooter = true
          end -= 2
          totalSkipped += 2
          footerLimit++
          continue
        }
      }
    }
    if (!hasAskFooter) {
      const escDis = matchWrappedAgyEscDisabledFooter(lines, end - 1)
      if (escDis) {
        const span = end - escDis.start
        end = escDis.start
        totalSkipped += span
        footerLimit++
        hasFooterCue = true
        seenRealFooter = true
        continue
      }
      const wrappedHint = joinWrappedAskHintEnd(lines, end - 1)
      if (wrappedHint && wrappedHint.start < end - 1) {
        const span = end - wrappedHint.start
        end = wrappedHint.start
        totalSkipped += span
        footerLimit++
        hasFooterCue = true
        seenRealFooter = true
        continue
      }
      if (
        end >= 2 &&
        !l.includes('❯') &&
        !menuLine.test(l) &&
        !lines[end - 2].includes('❯') &&
        !menuLine.test(lines[end - 2])
      ) {
        const prev = lines[end - 2].trim()
        const cur = l.trim()
        if (
          prev &&
          cur &&
          !isAskKeyHintLine(prev) &&
          (isCompleteFooter(`${prev} ${cur}`) || isStrictMenuKeyHintLine(`${prev} ${cur}`) || isStrictMenuKeyHintLine(`${prev}${cur}`))
        ) {
          hasFooterCue = true
          seenRealFooter = true
          end -= 2
          totalSkipped += 2
          footerLimit++
          continue
        }
      }
    }
    if (!isDecorativeLine(l) && !isStatusFooterLine(l) && !hintLine.test(l) && !isStrictMenuKeyHintLine(l) && !isPreviewCutLine(l)) break
    if (isStrictMenuKeyHintLine(l)) {
      hasFooterCue = true
      seenRealFooter = true
    } else if (describes.test(l) || askFooterCueRe.test(l) || isAskKeyHintLine(l.trim())) {
      hasFooterCue = true
    }
    end--
    totalSkipped++
    footerLimit++
  }
  const footer = rawFooter ?? lines.slice(end).join(' ')
  const useDigits = forceDigits || footerSupportsDigitKeys(footer)
  const rows: { key: string; label: string; rawLabel: string; wrappedLabel: string; exactLabel: string; desc?: string; selected: boolean; submit?: boolean; truncated?: boolean }[] = []
  let marked = 0
  let top = -1
  let more: { text: string; softWrap: boolean; rawCols: number }[] = [] // (lines going on from the choice above them)
  let seenSubmit = false
  let optDigitCol = findMenuAnchorOptDigitCol(lines, end, codex)
  for (let i = end - 1; i >= 0; i--) {
    let m = menuLine.exec(lines[i])
    if (m && !m[1] && !scrolledRowRe.test(lines[i]) && optDigitCol >= 0) {
      const col = menuRowDigitCol(lines[i])
      if (col >= 0 && col >= optDigitCol + 2) {
        m = null
      }
    }
    if (!m) {
      if (!codex && hasAskFooter && !seenSubmit && !more.length) {
        const sm = submitRowRe.exec(lines[i])
        if (sm && (rows.length === 0 || (rows.length === 1 && !rows[0].submit && chatFooterRe.test(rows[0].rawLabel)))) {
          const selected = !!sm[1]
          if (selected) marked++
          const lbl = sm[2]
          rows.unshift({ key: '↵', label: lbl, rawLabel: lbl, wrappedLabel: lbl, exactLabel: lbl, selected, submit: true })
          seenSubmit = true
          continue
        }
      }
      if (goesOn(lines, i, beside, codex)) {
        more.unshift({ text: moreLine.exec(lines[i])![1], softWrap: false, rawCols: textCols(lines[i].trimEnd()) })
        continue
      }
      if (!told && rows.length > 0 && !rows[0].submit && goesBetween(lines, i, Number(rows[0].key))) {
        const rawLine = lines[i]
        const prevRaw = i > 0 ? lines[i - 1] : ''
        const softWrap = rawLine.length > 0 && rawLine[0] !== ' ' && rawLine[0] !== '\t' && !prevRaw.endsWith(' ') && !prevRaw.endsWith('\t')
        more.unshift({ text: rawLine.trim(), softWrap, rawCols: textCols(rawLine.trimEnd()) })
        continue
      }
      if (!told && rows.length === 0 && goesAfterLast(lines, i, hasFooterCue)) {
        more.unshift({ text: lines[i].trim(), softWrap: true, rawCols: textCols(lines[i].trimEnd()) })
        continue
      }
      // (A blank or a rule with more choices above it: still the menu.)
      if (told && rows.length && !more.length && between.test(lines[i])) {
        let j = i - 1
        while (j >= 0 && i - j <= 3 && between.test(lines[j])) j--
        if (j >= 0 && i - j <= 3 && (menuLine.test(lines[j]) || (hasAskFooter && submitRowRe.test(lines[j])) || goesOn(lines, j, beside, codex))) {
          i = j + 1
          continue
        }
      }
      break
    }
    if (optDigitCol < 0) {
      const col = menuRowDigitCol(lines[i])
      if (col >= 0) optDigitCol = col
    }
    const most = codex || wideLabel ? maxCodexLabel : maxLabel
    const clipped = (s: string) => (s.length > most ? s.slice(0, most - 1) + '…' : s)
    let label: string
    const wrappedLines = [m[3].trim()]
    let prevCols = textCols(lines[i].trimEnd())
    if (told && !beside) {
      label = m[3]
    } else if (codex) {
      label = m[3]
      let prevPart = m[3]
      for (const p of more) {
        wrappedLines.push(p.text.trim())
        if (p.softWrap && isSoftWrappedPathJoin(label, p.text)) {
          label += p.text
        } else {
          label = joinWrappedCodex(label, prevPart, p.text, prevCols, maxLineCols)
        }
        prevPart = p.text
        prevCols = p.rawCols
      }
    } else {
      label = m[3]
      for (const p of more) {
        wrappedLines.push(p.text.trim())
        if ((p.softWrap && isSoftWrappedPathJoin(label, p.text)) || isCJKWrapJoin(label, p.text, prevCols, maxLineCols)) {
          label += p.text
        } else {
          label += ' ' + p.text
        }
        prevCols = p.rawCols
      }
    }
    const desc = told && !beside && more.length ? clipped(more.map((p) => p.text).join(' ')) : undefined
    more = []
    top = i
    const selected = !!m[1]
    const normCodexLabel = (s: string) => {
      const trimmed = s.trim()
      if (!trimmed.includes('`')) return trimmed.replace(/\s+/g, ' ')
      let out = ''
      let inTick = false
      let inSpace = false
      for (const ch of trimmed) {
        if (ch === '`') {
          if (inSpace && out) {
            out += ' '
            inSpace = false
          }
          inTick = !inTick
          out += ch
          continue
        }
        if (inTick) {
          out += ch
          continue
        }
        if (/\s/.test(ch)) {
          inSpace = true
          continue
        }
        if (inSpace && out) out += ' '
        inSpace = false
        out += ch
      }
      return out
    }
    const fullLabel = codex ? normCodexLabel(label) : label.replace(/\s+/g, ' ').trim()
    rows.unshift({ key: m[2], label: clipped(fullLabel), rawLabel: fullLabel, wrappedLabel: wrappedLines.join('\n'), exactLabel: label.trim(), ...(desc ? { desc } : {}), selected })
    if (selected) marked++
  }
  if (top > 0) {
    for (let k = top - 1; k >= 0 && top - k <= 4; k--) {
      if (isScrollHint(lines[k]) || (codex && isCodexScrollArrow(lines[k]))) {
        hasScrollCue = true
      }
    }
  }
  if (codex && rows.length >= 2) {
    const hasOpt1Shortcut = codexYesProceedEndRe.test(rows[0].rawLabel)
    const last = rows[rows.length - 1]
    if (codexOptionTruncated(last.rawLabel, hasOpt1Shortcut)) {
      if (!last.rawLabel.endsWith('…')) {
        last.rawLabel += '…'
        const most = maxCodexLabel
        last.label = last.rawLabel.length > most ? last.rawLabel.slice(0, most - 1) + '…' : last.rawLabel
      }
      if (!last.wrappedLabel.endsWith('…')) {
        last.wrappedLabel += '…'
      }
      if (!last.exactLabel.endsWith('…')) {
        last.exactLabel += '…'
      }
      last.truncated = true
      hasScrollCue = true
    } else if (hasOpt1Shortcut && codexDontAskStartRe.test(last.rawLabel)) {
      hasScrollCue = true
    }
  }
  let numCount = 0
  let hasCheckbox = false
  let submitIdx = -1
  let startNum = 0
  let prevNum = 0
  let inOrder = true
  for (let i = 0; i < rows.length; i++) {
    const r = rows[i]
    if (r.submit) {
      if (submitIdx >= 0 || numCount < 2) {
        inOrder = false
        break
      }
      submitIdx = i
      continue
    }
    const num = Number(r.key)
    if (numCount === 0) {
      startNum = num
    } else if (num !== prevNum + 1) {
      inOrder = false
      break
    }
    prevNum = num
    numCount++
    if (checkboxPrefixRe.test(r.rawLabel)) hasCheckbox = true
  }
  if (submitIdx >= 0 && !hasCheckbox && !rows[submitIdx].selected) inOrder = false
  if (startNum > 1 && !hasScrollCue && !hasFooterCue && !hasCheckbox && submitIdx < 0) inOrder = false
  if (requireFooter && !seenRealFooter) return { out: [], top: -1, scrolled: false, selected: -1 }
  if (rows.length < 2 || !inOrder || marked !== 1) return { out: [], top: -1, scrolled: false, selected: -1 }
  if (top > 0 && hasEarlierCursorMenu(lines, top)) return { out: [], top: -1, scrolled: false, selected: -1 }
  const at = rows.findIndex((r) => r.selected)
  const out: Choice[] = rows.map((r, k) => ({
    key: r.key,
    label: r.label,
    rawLabel: r.rawLabel,
    wrappedLabel: r.wrappedLabel,
    exactLabel: r.exactLabel,
    ...(r.desc ? { desc: r.desc } : {}),
    ...(r.truncated ? { truncated: true } : {}),
    ...(!useDigits || r.submit ? { keys: [...Array<string>(Math.abs(k - at)).fill(k > at ? 'down' : 'up'), 'enter'] } : {}),
  }))
  return { out, top, scrolled: startNum > 1 || hasScrollCue, selected: at }
}

const agyQuestionHdrRe = /^(?:─+\s*)?Question\s+(\d+)\s*\/\s*(\d+)(?:\s*─+)?(?:\s*[:：]\s*(.*))?$/i
const agyQuestionPrefixRe = /^(?:─+\s*)?(?:Q(?:u(?:e(?:s(?:t(?:i(?:o(?:n)?)?)?)?)?)?)?|Question(?:\s+\d*(?:\s*\/\s*\d*)?)?)$/i
const agyQuestionParenHintRe = /^[(（].*[)）]$/

function matchAgyQuestionHeader(lines: string[], top: number): { question: string; index: number; total: number } | null {
  if (top <= 0 || !lines.length) return null
  const floor = agyDialogFloor(lines, top)
  const minIdx = Math.max(floor, top - 16)
  const turnBoundaryRe = /^(?:● |⏺ |• |■ |⎿ )/
  const isStopLine = (raw: string) =>
    turnBoundaryRe.test(raw) || menuLine.test(raw) || isStrictMenuKeyHintLine(raw)

  let matched: RegExpExecArray | null = null
  let hdrEnd = -1
  for (let i = top - 1; i >= minIdx; i--) {
    const raw = lines[i]
    if (isStopLine(raw) || matchAgyDialogHeaderAt(lines, i)) break
    const cur = stripAgyBoxSides(raw).trim()
    if (!cur) continue
    const m = agyQuestionHdrRe.exec(cur)
    if (m) {
      matched = m
      hdrEnd = i
      break
    }
    // Support 2-line hard/soft wrapped header prefix at narrow 36-col panes
    // (e.g. "Question" on i-1 + "1/2: ..." on i, or "── Question 1/" + "2 ──").
    if (i - 1 >= minIdx) {
      const prevRaw = lines[i - 1]
      if (!isStopLine(prevRaw) && !isDecorativeLine(prevRaw) && !isRuleLine(prevRaw)) {
        const prev = stripAgyBoxSides(prevRaw).trim()
        if (prev && !agyQuestionHdrRe.test(prev) && agyQuestionPrefixRe.test(prev)) {
          const m2 = agyQuestionHdrRe.exec(`${prev} ${cur}`) ?? agyQuestionHdrRe.exec(`${prev}${cur}`)
          if (m2) {
            matched = m2
            hdrEnd = i
            break
          }
        }
      }
    }
  }
  if (!matched || hdrEnd < 0) return null
  const index = Number(matched[1])
  const total = Number(matched[2])
  if (!Number.isFinite(index) || !Number.isFinite(total) || index < 1 || total < 1 || index > total) return null

  const parts: string[] = []
  const inline = (matched[3] ?? '').replace(/\s+/g, ' ').trim()
  if (inline) parts.push(inline)
  for (let k = hdrEnd + 1; k < top; k++) {
    const raw = lines[k]
    if (isDecorativeLine(raw) || isRuleLine(raw)) continue
    const t = stripAgyBoxSides(raw).replace(/\s+/g, ' ').trim()
    if (!t || agyQuestionParenHintRe.test(t)) continue
    parts.push(t)
  }
  if (!parts.length) return null
  const cjk = /[\u3000-\u9fff\uff00-\uffef]/
  const qText = parts
    .reduce((a, b) => (cjk.test(a.slice(-1)) || cjk.test(b[0]) ? a + b : a + ' ' + b))
    .replace(/\s+/g, ' ')
    .trim()
  if (!qText) return null
  return { question: qText, index, total }
}

// asksQuestion: the menu is a question of Claude Code's (AskUserQuestion) or
// Antigravity's (AskQuestionModel), its choices all there is to it: no command
// or edit to be shown first.
export function asksQuestion(text: string): boolean {
  const rawLines = text.replace(/\r/g, '').split('\n')
  const m = menuAt(rawLines)
  if (m.top >= 0 && m.asks) return true
  const isAgy = hasAgyTrailingFooter(rawLines)
  const lines = isAgy ? trimAgyActiveItemsFooter(rawLines) : rawLines
  if (
    isAgySubagentOrAgentView(lines) ||
    isAgySubagentOrAgentView(rawLines) ||
    hasAgyExpandedView(lines) ||
    hasAgyExpandedView(rawLines) ||
    hasAgyAmendInputBelowOptions(lines) ||
    hasAgyAmendInputBelowOptions(rawLines) ||
    hasAgyWriteInOpen(lines) ||
    hasAgyWriteInOpen(rawLines)
  ) {
    return false
  }
  const ma = menuAt(lines, false, true, undefined, false, true, true, true)
  if (ma.top > 0 && ma.out.length >= 2 && matchAgyQuestionHeader(lines, ma.top) !== null) {
    return true
  }
  if (isAgy && lines.length < rawLines.length) {
    const maRaw = menuAt(rawLines, false, true, undefined, false, true, true, true)
    if (maRaw.top > 0 && maRaw.out.length >= 2 && matchAgyQuestionHeader(rawLines, maRaw.top) !== null) {
      return true
    }
  }
  return false
}

export function codexMenu(text: string): { out: Choice[]; top: number; scrolled: boolean } {
  const cx = codexLinesWithFooter(text)
  if (!cx) return { out: [], top: -1, scrolled: false }
  const m = menuAt(cx.lines, true, false, cx.footer, cx.scrolled)
  return { out: m.out, top: m.top, scrolled: m.scrolled }
}

// OpenCode horizontal permission bar parser (exact parity with Go
// parseOpenCodeHorizontalMenu in internal/convo/menu_enter.go).
const ocHorizHintTailRe = /\s{2,}(?:ctrl\+\S|⇆|←|→|enter\s+confirm\b|esc\s+dismiss\b)/i
const ocHorizHintCueRe = /\benter\s+confirm\b|⇆\s*select|\besc\s+dismiss\b/i
const ocPermHeaderRe = /(?:^|[\s┃│])(?:△\s*)?permission\s+required\b/i
const ocLeftBarStripRe = /^[ \t]*[┃│][ \t]?/
const ocActionLabelRe = /^(?:allow\s+once|always\s+allow|allow\s+always|reject|deny|allow|once|always)$/i

function isOpenCodePathFooter(s: string): boolean {
  if (s === '~' || s.startsWith('~/') || s.startsWith('/')) return true
  return /^[A-Za-z]:[\\/]/.test(s)
}

interface OcAnsiStyle {
  bg: string
  fg: string
  rev: boolean
  bold: boolean
  dim: boolean
}

function parseOcAnsiStyles(rawLine: string): OcAnsiStyle[] | null {
  if (!rawLine.includes('\x1b[')) return null
  const styles: OcAnsiStyle[] = []
  let cur: OcAnsiStyle = { bg: '', fg: '', rev: false, bold: false, dim: false }
  for (let i = 0; i < rawLine.length; ) {
    if (rawLine[i] === '\x1b' && rawLine[i + 1] === '[') {
      let j = i + 2
      while (j < rawLine.length && ((rawLine[j] >= '0' && rawLine[j] <= '9') || rawLine[j] === ';' || rawLine[j] === ':')) j++
      if (j < rawLine.length && rawLine[j] === 'm') {
        const params = rawLine.slice(i + 2, j)
        if (!params) {
          cur = { bg: '', fg: '', rev: false, bold: false, dim: false }
        } else {
          const parts = params.split(';')
          for (let p = 0; p < parts.length; p++) {
            const code = parts[p]
            if (!code || code === '0') {
              cur = { bg: '', fg: '', rev: false, bold: false, dim: false }
              continue
            }
            if (code === '1') cur = { ...cur, bold: true }
            else if (code === '2') cur = { ...cur, dim: true }
            else if (code === '7') cur = { ...cur, rev: true }
            else if (code === '22') cur = { ...cur, bold: false, dim: false }
            else if (code === '27') cur = { ...cur, rev: false }
            else if (code === '39') cur = { ...cur, fg: '' }
            else if (code === '49') cur = { ...cur, bg: '' }
            else if (code === '38') {
              if (p + 2 < parts.length && parts[p + 1] === '5') {
                cur = { ...cur, fg: `38;5;${parts[p + 2]}` }
                p += 2
              } else if (p + 4 < parts.length && parts[p + 1] === '2') {
                cur = { ...cur, fg: parts.slice(p, p + 5).join(';') }
                p += 4
              }
            } else if (code === '48') {
              if (p + 2 < parts.length && parts[p + 1] === '5') {
                cur = { ...cur, bg: `48;5;${parts[p + 2]}` }
                p += 2
              } else if (p + 4 < parts.length && parts[p + 1] === '2') {
                cur = { ...cur, bg: parts.slice(p, p + 5).join(';') }
                p += 4
              }
            } else {
              const n = Number(code)
              if ((n >= 30 && n <= 37) || (n >= 90 && n <= 97)) cur = { ...cur, fg: code }
              else if ((n >= 40 && n <= 47) || (n >= 100 && n <= 107)) cur = { ...cur, bg: code }
            }
          }
        }
        i = j + 1
        continue
      }
    }
    const cp = rawLine.codePointAt(i)
    const step = cp !== undefined && cp > 0xffff ? 2 : 1
    styles.push(cur)
    i += step
  }
  return styles
}

function detectOcAnsiSelection(rawLine: string, plainLine: string, spans: [number, number][]): { sel: number; found: boolean; ambig: boolean } {
  const styles = parseOcAnsiStyles(rawLine)
  if (!styles || spans.length < 2) return { sel: -1, found: false, ambig: false }
  const plainChars = [...plainLine]
  const optStyles = spans.map(([start, end]) => {
    const counts = new Map<string, { st: OcAnsiStyle; n: number }>()
    let best: OcAnsiStyle = { bg: '', fg: '', rev: false, bold: false, dim: false }
    let bestN = 0
    for (let col = start; col < end && col < styles.length && col < plainChars.length; col++) {
      if (/^\s$/.test(plainChars[col])) continue
      const st = styles[col]
      const k = `${st.bg}|${st.fg}|${st.rev ? 1 : 0}|${st.bold ? 1 : 0}|${st.dim ? 1 : 0}`
      const cur = (counts.get(k)?.n ?? 0) + 1
      counts.set(k, { st, n: cur })
      if (cur > bestN) {
        bestN = cur
        best = st
      }
    }
    return best
  })
  const nonSelectedUniform = (selIdx: number): boolean => {
    if (selIdx < 0 || selIdx >= optStyles.length) return false
    let otherBg: string | null = null
    let otherFg = ''
    let otherDim = false
    for (let i = 0; i < optStyles.length; i++) {
      if (i === selIdx) continue
      const st = optStyles[i]
      if (st.rev) return false
      if (otherBg === null) {
        otherBg = st.bg
        otherFg = st.fg
        otherDim = st.dim
      } else {
        if (st.bg !== otherBg) return false
        if (st.fg !== otherFg && ((!st.dim && !!st.fg) || (!otherDim && !!otherFg))) return false
      }
    }
    if (optStyles.length === 2 && otherBg !== null) {
      if (otherBg && !optStyles[selIdx].bg) return false
      if (!otherDim && otherFg && !optStyles[selIdx].fg) return false
    }
    return true
  }

  // Step 1: Explicit reverse video (SGR 7). >= 2 reversed buttons => ambiguous
  // fail-closed immediately. If 1 button is reversed, require all non-selected
  // buttons to share uniform bg and non-dim fg (no cross-channel conflict).
  const revIdxs = optStyles.map((s, i) => (s.rev ? i : -1)).filter((i) => i >= 0)
  if (revIdxs.length >= 2) return { sel: -1, found: false, ambig: true }
  if (revIdxs.length === 1) {
    if (!nonSelectedUniform(revIdxs[0])) return { sel: -1, found: false, ambig: true }
    return { sel: revIdxs[0], found: true, ambig: false }
  }

  // Step 2: Explicit background color distinction (only when revCount === 0).
  const bgCounts = new Map<string, number>()
  for (const s of optStyles) bgCounts.set(s.bg, (bgCounts.get(s.bg) ?? 0) + 1)
  if (bgCounts.size > 1) {
    if ((bgCounts.get('') ?? 0) > 0) {
      const activeBg = optStyles.map((s, i) => (s.bg ? i : -1)).filter((i) => i >= 0)
      if (activeBg.length === 1 && nonSelectedUniform(activeBg[0])) {
        return { sel: activeBg[0], found: true, ambig: false }
      }
      return { sel: -1, found: false, ambig: true }
    }
    if (optStyles.length >= 3 && bgCounts.size === 2) {
      const uniq = optStyles.map((s, i) => (bgCounts.get(s.bg) === 1 ? i : -1)).filter((i) => i >= 0)
      if (uniq.length === 1 && nonSelectedUniform(uniq[0])) {
        return { sel: uniq[0], found: true, ambig: false }
      }
    }
    return { sel: -1, found: false, ambig: true }
  }

  // Step 3: Distinct non-dim foreground accent color (only when revCount === 0
  // and all bg identical). Bold-only styling without reverse video or color
  // distinction is never accepted as focus.
  const fgCounts = new Map<string, number>()
  for (const s of optStyles) fgCounts.set(s.fg, (fgCounts.get(s.fg) ?? 0) + 1)
  if (fgCounts.size > 1) {
    if (optStyles.length >= 3 && fgCounts.size === 2) {
      const uniq = optStyles
        .map((s, i) => (fgCounts.get(s.fg) === 1 && !s.dim && !!s.fg ? i : -1))
        .filter((i) => i >= 0)
      if (uniq.length === 1 && nonSelectedUniform(uniq[0])) {
        return { sel: uniq[0], found: true, ambig: false }
      }
    }
    return { sel: -1, found: false, ambig: true }
  }
  return { sel: -1, found: false, ambig: false }
}

function openCodeHorizontalMenu(text: string): { out: Choice[]; subject: string; selected: number } | null {
  const cleanRaw = text.replace(/\x00/g, '').replace(/\r/g, '').replace(/\n+$/, '')
  const rawLines = cleanRaw.split('\n')
  const plainLines = cleanRaw.replace(/\x1b\[[0-9;:]*m/g, '').split('\n')
  let end = plainLines.length
  while (end > 0 && !plainLines[end - 1].trim()) end--
  if (end <= 0) return null
  const minRow = Math.max(0, end - 14)
  for (let rowIdx = end - 1; rowIdx >= minRow; rowIdx--) {
    const plainLine = plainLines[rowIdx]
    if (!plainLine.trim()) continue
    if (plainLine.trimStart().startsWith('╹▀')) return null
    const barM = ocLeftBarStripRe.exec(plainLine)
    const contentStart = barM ? barM[0].length : 0
    const content = plainLine.slice(contentStart)
    const hintLoc = ocHorizHintTailRe.exec(content)
    let optSeg = content
    let hasRowHint = false
    if (hintLoc) {
      optSeg = content.slice(0, hintLoc.index)
      hasRowHint = ocHorizHintCueRe.test(content.slice(hintLoc.index))
    }
    const leadTrim = optSeg.length - optSeg.trimStart().length
    const trimmedOptSeg = optSeg.trim()
    if (!trimmedOptSeg) continue
    const baseOffset = contentStart + leadTrim
    const cands: { label: string; span: [number, number] }[] = []
    let pos = 0
    const addPart = (s: number, e: number) => {
      const tok = trimmedOptSeg.slice(s, e).trim()
      if (!tok) return
      const lbl = tok.replace(/\s+/g, ' ').trim()
      const startRune = [...plainLine.slice(0, baseOffset + s)].length
      const endRune = [...plainLine.slice(0, baseOffset + e)].length
      cands.push({ label: lbl, span: [startRune, endRune] })
    }
    for (const sep of trimmedOptSeg.matchAll(/\s{2,}/g)) {
      if (sep.index !== undefined) {
        addPart(pos, sep.index)
        pos = sep.index + sep[0].length
      }
    }
    addPart(pos, trimmedOptSeg.length)
    if (cands.length < 2 || cands.length > 4) continue
    const actionHits = cands.filter((c) => ocActionLabelRe.test(c.label)).length
    if (actionHits < 2) continue
    // Reject stale bars buried under post-approval output or followed by an incomplete newer card.
    // Within the same card, allow at most 1 blank sidebar row ("  ┃") before the trailing path line
    // when nothing non-blank follows below that path footer or a true blank line.
    let blankSidebarRows = 0
    let sawTrueBlank = false
    let sawPathFooter = false
    let sawBelowHintLine = false
    for (let k = rowIdx + 1; k < end; k++) {
      const rawBelow = plainLines[k]
      const bk = rawBelow.trim()
      if (!bk) {
        sawTrueBlank = true
        continue
      }
      if (sawTrueBlank || sawPathFooter) return null
      if (ocPermHeaderRe.test(rawBelow)) return null
      const hasLeftBar = ocLeftBarStripRe.test(rawBelow)
      const inner = hasLeftBar ? rawBelow.replace(ocLeftBarStripRe, '').trim() : bk
      if (hasLeftBar && !inner) {
        blankSidebarRows++
        if (blankSidebarRows > 1) return null
        continue
      }
      if (
        inner.startsWith('$ ') ||
        inner.startsWith('╹▀') ||
        inner.startsWith('✓ ') ||
        inner.startsWith('✗ ') ||
        /^(?:● |⏺ |• |■ |❯ |› |⎿ )/.test(rawBelow) ||
        /^(?:● |⏺ |• |■ |❯ |› |⎿ )/.test(inner)
      ) {
        return null
      }
      if (isOpenCodePathFooter(inner)) {
        sawPathFooter = true
        continue
      }
      if (isDecorativeLine(rawBelow)) continue
      if (!hasRowHint && !sawBelowHintLine && blankSidebarRows === 0 && (ocHorizHintCueRe.test(bk) || ocHorizHintCueRe.test(inner))) {
        sawBelowHintLine = true
        continue
      }
      return null
    }
    if (blankSidebarRows > 0 && !sawPathFooter) return null
    const hasBelowHint = hasRowHint || sawBelowHintLine
    let hasPermHeader = false
    let permHeaderIdx = -1
    const hdrMin = Math.max(0, rowIdx - 30)
    for (let k = rowIdx - 1; k >= hdrMin; k--) {
      if (plainLines[k].trimStart().startsWith('╹▀')) break
      if (ocPermHeaderRe.test(plainLines[k])) {
        hasPermHeader = true
        permHeaderIdx = k
        break
      }
    }
    if (!hasBelowHint && !hasPermHeader) continue
    // Horizontal button focus MUST require a unique explicit ANSI SGR highlight
    // (never plain-text "[Reject]" brackets or a default of 0).
    let selIdx = -1
    if (rowIdx < rawLines.length) {
      const res = detectOcAnsiSelection(rawLines[rowIdx], plainLine, cands.map((c) => c.span))
      if (res.ambig || !res.found) return null
      selIdx = res.sel
    }
    if (selIdx < 0) return null
    const out: Choice[] = cands.map((c, i) => ({
      key: String(i + 1),
      label: c.label,
      rawLabel: c.label,
      keys: [...Array<string>(Math.abs(i - selIdx)).fill(i > selIdx ? 'right' : 'left'), 'enter'],
    }))
    let subject = ''
    if (rowIdx > 0) {
      if (permHeaderIdx >= 0) {
        subject = plainLines
          .slice(permHeaderIdx, rowIdx)
          .map((l) => l.replace(ocLeftBarStripRe, '').trim())
          .filter(Boolean)
          .join('\n')
      } else {
        const strippedAbove = plainLines.slice(0, rowIdx).map((l) => l.replace(ocLeftBarStripRe, ''))
        subject = menuSubjectOf(strippedAbove, rowIdx, false)
      }
    }
    return { out, subject, selected: selIdx }
  }
  return null
}

const ocFooterTokenRe =
  /^(?:↑↓|↓↑|⇆|←→|tab|space|enter|esc|ctrl\+[a-z0-9])\s+(?:select|submit|confirm|dismiss|cancel|toggle|switch|fullscreen|navigate|choose|next|continue|back)(?:\s+\w+)?$/i

function isOpenCodeKeyHintFooter(s: string): boolean {
  const t = s.trim()
  if (!t || t.includes('❯')) return false
  const parts = t.split(/ {2,}/)
  if (!parts.length) return false
  let hasSubmitOrEsc = false
  for (const raw of parts) {
    const p = raw.trim()
    if (!p) continue
    if (!ocFooterTokenRe.test(p)) return false
    const low = p.toLowerCase()
    if (low.startsWith('enter ') || low.startsWith('esc ')) hasSubmitOrEsc = true
  }
  return hasSubmitOrEsc
}

// extractOpenCodeBottomSidebarCard mirrors Go's extractOpenCodeBottomSidebarCard:
// returns ONLY the bottommost contiguous ┃/│-prefixed card block at the foot of
// lines so a trailing blank gap followed by a newly-starting "┃" card never
// falls back to an earlier completed dialog above it.
function extractOpenCodeBottomSidebarCard(lines: string[]): string[] | null {
  let end = lines.length
  while (end > 0 && !lines[end - 1].trim()) end--
  if (end === 0 || !ocLeftBarStripRe.test(lines[end - 1])) return null
  let start = end - 1
  while (start > 0 && ocLeftBarStripRe.test(lines[start - 1])) start--
  const block: string[] = []
  for (let i = start; i < end; i++) {
    block.push(lines[i].replace(ocLeftBarStripRe, ''))
  }
  return block
}

function isOpenCodeStandardEscFooter(s: string): boolean {
  const low = s.trim().toLowerCase()
  return (
    low === 'esc to cancel' ||
    low === 'enter to confirm · esc to cancel' ||
    low === 'enter to select · esc to cancel'
  )
}

function isOpenCodeSidebarPathLine(s: string): boolean {
  return s.startsWith('~/') || s.startsWith('/')
}

// openCodeNumberedMenu mirrors Go's parseOpenCodeNumberedMenu for OpenCode's
// ┃-framed numbered question/choice menus.
function openCodeNumberedMenu(
  lines: string[],
  requireFooter: boolean,
): { out: Choice[]; selected: number; subject: string } | null {
  let end = lines.length
  while (end > 0 && !lines[end - 1].trim()) end--
  if (end === 0) return null
  const slice = lines.slice(0, end)
  const block = extractOpenCodeBottomSidebarCard(slice)
  if (block !== null) {
    let bEnd = block.length
    if (bEnd === 0 || !block[bEnd - 1].trim()) return null
    if (block[bEnd - 1].trimStart().startsWith('╹▀')) return null
    if (isOpenCodeSidebarPathLine(block[bEnd - 1].trim())) {
      bEnd--
      if (bEnd > 0 && !block[bEnd - 1].trim()) bEnd--
      if (bEnd === 0 || !block[bEnd - 1].trim()) return null
    }
    const footerTrim = block[bEnd - 1].trim()
    const isKeyHint = isOpenCodeKeyHintFooter(footerTrim)
    if (!isKeyHint && !isOpenCodeStandardEscFooter(footerTrim)) return null
    let lastOptIdx = -1
    for (let i = bEnd - 2; i >= 0; i--) {
      if (choiceHeadNum.test(block[i])) {
        lastOptIdx = i
        break
      }
    }
    if (lastOptIdx < 0) return null
    for (let i = lastOptIdx + 1; i < bEnd - 1; i++) {
      const midTrim = block[i].trim()
      if (!midTrim) continue
      if (isOpenCodeKeyHintFooter(midTrim) || isOpenCodeStandardEscFooter(midTrim) || isStrictMenuKeyHintLine(midTrim)) {
        return null
      }
    }
    const work = block.slice(0, bEnd)
    if (isKeyHint) {
      work[bEnd - 1] = 'Enter to select · Esc to cancel'
    }
    const m = menuAt(work, false, false, undefined, false, true, false)
    if (m.top < 0 || m.out.length < 2 || m.selected < 0) return null
    return { out: m.out, selected: m.selected, subject: menuSubjectOf(work, m.top, false) }
  }
  const work = slice.slice()
  const tailTrim = work[end - 1].trim()
  let footerIdx = -1
  if (isOpenCodeKeyHintFooter(tailTrim)) {
    footerIdx = end - 1
    work[end - 1] = 'Enter to select · Esc to cancel'
  } else if (isOpenCodeStandardEscFooter(tailTrim) || isStrictMenuKeyHintLine(tailTrim)) {
    footerIdx = end - 1
  }
  if (footerIdx > 0) {
    let lastOptIdx = -1
    for (let i = footerIdx - 1; i >= 0; i--) {
      if (choiceHeadNum.test(work[i])) {
        lastOptIdx = i
        break
      }
    }
    if (lastOptIdx >= 0) {
      for (let i = lastOptIdx + 1; i < footerIdx; i++) {
        const midTrim = work[i].trim()
        if (!midTrim) continue
        if (isOpenCodeKeyHintFooter(midTrim) || isOpenCodeStandardEscFooter(midTrim) || isStrictMenuKeyHintLine(midTrim)) {
          return null
        }
      }
    }
  }
  const m = menuAt(work, false, false, undefined, false, requireFooter, false)
  if (m.top < 0 || m.out.length < 2 || m.selected < 0) return null
  return { out: m.out, selected: m.selected, subject: menuSubjectOf(work, m.top, false) }
}

// choices: the menu's, as the agent whose screen it is draws it (agent:
// claude, codex…; Codex's own hint lines and wrapping known).
export function choices(text: string, agent?: string): Choice[] {
  if (agent === 'devin') return devinAsk(text)?.options ?? []
  if (agent === 'opencode') {
    const oc = openCodeHorizontalMenu(text)
    if (oc) return oc.out
    const plain = text.replace(/\x00/g, '').replace(/\r/g, '').replace(/\x1b\[[0-9;:]*m/g, '')
    const num = openCodeNumberedMenu(plain.split('\n'), true)
    return num ? num.out : []
  }
  if (agent === 'agy') {
    const rawLines = text.replace(/\r/g, '').split('\n')
    const trimmed = trimAgyActiveItemsFooter(rawLines)
    if (
      isAgySubagentOrAgentView(trimmed) ||
      isAgySubagentOrAgentView(rawLines) ||
      hasAgyExpandedView(trimmed) ||
      hasAgyExpandedView(rawLines) ||
      hasAgyAmendInputBelowOptions(trimmed) ||
      hasAgyAmendInputBelowOptions(rawLines) ||
      hasAgyWriteInOpen(trimmed) ||
      hasAgyWriteInOpen(rawLines)
    ) {
      return []
    }
    const out = menuAt(trimmed, false, true, undefined, false, true, true, true).out
    if (out.length) return out
    if (trimmed.length < rawLines.length) {
      return menuAt(rawLines, false, true, undefined, false, true, true, true).out
    }
    return []
  }
  if (agent !== 'codex') {
    const out = menuAt(text.split('\n'), false, false, undefined, false, false).out
    return out.length ? out : (devinAsk(text)?.options ?? [])
  }
  return codexMenu(text).out
}

// Devin CLI approval menu parser (wide and narrow terminals):
//   ● Running command
//   └ $ echo hello > a.txt
//
//   ❭ Allow  Write(~/projects/demo)
//     Accept edits mode
//     Bypass mode
//     Deny
//
//   ↑↓ select · e edit · ↵ confirm · esc cancel
export interface DevinAsk {
  kind: 'exec' | 'edit' | 'tool'
  title: string
  lines: string[]
  options: Choice[]
  selected: number
  canEdit: boolean
  hasScopeSelector?: boolean
}

const dvSelectedOpt = /^[ \t]?❭[ \t]+(\S.*?)[ \t]*$/
const dvPlainOpt = /^  (\S.*?)[ \t]*$/
const dvOptCont = /^ {4,}(\S.*?)[ \t]*$/
const dvTreeLine = /^[ \t]*[│└](?: (.*)|$)/
const dvToolHead = /^[ \t]*●[ \t]+(.+?)[ \t]*$/
const dvScopeBar = /^←[ \t]*[◼◻■□]+[ \t]*→[ \t]*(\S+)(?:[ \t]+(.*))?$/
const dvChrome = /^[●│└✓✗─✱↓]/

function isDevinModelPicker(lines: string[]): boolean {
  let footerIdx = -1
  let seen = 0
  for (let i = lines.length - 1; i >= 0 && seen < 4; i--) {
    const t = lines[i].trim()
    if (!t) continue
    seen++
    const low = t.toLowerCase()
    if (low.includes('↑↓ select') && low.includes('↵ confirm') && (low.includes('esc cancel') || low.includes('esc clear search'))) {
      if (low.includes('tab fast mode') || low.includes('←→ reasoning effort') || low.includes('alt+p pin')) return true
      if (low.includes('e edit') || low.includes('1-4 scope') || low.includes('scope')) return false
      footerIdx = i
      break
    }
  }
  if (footerIdx < 3) return false
  // Check for Devin's /model search bar framed by two equal-width full rules above footerIdx.
  for (let i = footerIdx - 1; i >= 2 && footerIdx - i <= 36; i--) {
    if (dvToolHead.test(lines[i]) || dvTreeLine.test(lines[i])) break
    const bot = lines[i].replace(/[ \t]+$/, '')
    const top = lines[i - 2].replace(/[ \t]+$/, '')
    if (!/^─{12,}$/.test(bot) || bot !== top) continue
    if (lines[i - 1].trim().startsWith('/')) return true
  }
  return false
}

const dvApprovalSegRe = /^(?:↑\/?↓ select|←\/?→ (?:1-4 )?scope|e edit|↵ confirm|esc cancel)$/
const dvNonFooterLeadRe = /^[✓✗●│└✱❭❯›$]/

function isDevinApprovalFooter(line: string): boolean {
  const l = line.trim().toLowerCase()
  if (!l || /^[·•]|[·•]$/.test(l)) return false
  const parts = l.split(/\s*[·•]\s*/)
  if (parts.length < 3) return false
  let hasSelect = false
  let hasConfirm = false
  let hasCancel = false
  for (const p of parts) {
    const seg = p.replace(/\s+/g, ' ').trim()
    if (!dvApprovalSegRe.test(seg)) return false
    if (seg.endsWith('select')) hasSelect = true
    else if (seg.endsWith('confirm')) hasConfirm = true
    else if (seg === 'esc cancel') hasCancel = true
  }
  return hasSelect && hasConfirm && hasCancel
}

function splitDevinScope(body: string): { label: string; scope?: string; rawScope?: string; scopeLevel?: string; scopeRule?: string } {
  const sp = /  +/.exec(body)
  const ar = /[ \t]+←/.exec(body)
  let splitAt = -1
  let scopeStart = -1
  if (sp) {
    splitAt = sp.index
    scopeStart = sp.index + sp[0].length
  }
  if (ar && (splitAt < 0 || ar.index < splitAt)) {
    splitAt = ar.index
    scopeStart = body.indexOf('←', ar.index)
  }
  if (splitAt < 0) return { label: body }
  const label = body.slice(0, splitAt).trim()
  const rawScope = body.slice(scopeStart).trim()
  const normRawScope = rawScope.replace(/\s+/g, ' ').trim()
  const bar = dvScopeBar.exec(rawScope)
  if (bar) {
    const scopeLevel = bar[1].trim()
    const scopeRule = (bar[2] ?? '').trim()
    const desc = scopeLevel && scopeRule ? `${scopeLevel} · ${scopeRule}` : scopeRule || scopeLevel
    return { label, scope: desc || undefined, rawScope: normRawScope || undefined, scopeLevel, ...(scopeRule ? { scopeRule } : {}) }
  }
  return { label, ...(rawScope ? { scope: rawScope, rawScope: normRawScope, scopeRule: rawScope } : {}) }
}

export function devinAsk(text: string): DevinAsk | null {
  const lines = text.replace(/\r/g, '').replace(/\x1b\[[0-9;:]*m/g, '').split('\n')
  if (isDevinModelPicker(lines)) return null
  let footerIdx = -1
  let footerText = ''
  let seen = 0
  for (let i = lines.length - 1; i >= 0 && seen < 4; i--) {
    const cur = lines[i].trim()
    if (!cur) continue
    seen++
    if (isDevinApprovalFooter(cur)) {
      footerIdx = i
      footerText = cur
      break
    }
    if (i > 0 && !dvNonFooterLeadRe.test(cur)) {
      const prev = lines[i - 1].trim()
      if (prev && !isDevinApprovalFooter(prev) && isDevinApprovalFooter(`${prev} ${cur}`)) {
        footerIdx = i - 1
        footerText = `${prev} ${cur}`
        break
      }
    }
    if (!isRuleLine(lines[i]) && !isBoxLine(lines[i])) break
  }
  if (footerIdx < 0) return null
  const lowFooter = footerText.toLowerCase()
  const canEdit = lowFooter.includes('e edit')
  let hasScopeSelector = lowFooter.includes('1-4 scope') || (lowFooter.includes('←→') && lowFooter.includes('scope'))
  let optEnd = footerIdx - 1
  while (optEnd >= 0 && !lines[optEnd].trim()) optEnd--
  if (optEnd < 0) return null

  const rows: { label: string; scope?: string; rawScope?: string; scopeLevel?: string; selected: boolean }[] = []
  let cont: string[] = []
  let optStart = optEnd
  let marked = 0
  for (let i = optEnd; i >= 0 && rows.length < 8; i--) {
    const raw = lines[i].replace(/[ \t]+$/, '')
    if (!raw) break
    let body = ''
    let selected = false
    const sm = dvSelectedOpt.exec(raw)
    if (sm) {
      body = sm[1]
      selected = true
      marked++
    } else {
      const pm = dvPlainOpt.exec(raw)
      if (pm && !dvChrome.test(pm[1])) {
        body = pm[1]
      } else {
        const cm = dvOptCont.exec(raw)
        if (cm && !dvChrome.test(cm[1]) && cont.length < 2) {
          cont.unshift(cm[1])
          continue
        }
        break
      }
    }
    if (cont.length) {
      body = `${body}  ${cont.join(' ')}`
      cont = []
    }
    const parsed = splitDevinScope(body)
    if (parsed.scopeLevel) hasScopeSelector = true
    rows.unshift({ label: parsed.label, ...(parsed.scope ? { scope: parsed.scope } : {}), ...(parsed.rawScope ? { rawScope: parsed.rawScope } : {}), ...(parsed.scopeLevel ? { scopeLevel: parsed.scopeLevel } : {}), selected })
    optStart = i
  }
  if (rows.length < 2 || marked !== 1) return null
  const hasAllowOrDeny = rows.some((r) => /^(?:allow(?:\s|$)|deny$)/i.test(r.label))
  if (!hasAllowOrDeny) return null
  const at = rows.findIndex((r) => r.selected)
  if (at < 0) return null

  let blockEnd = optStart - 1
  while (blockEnd >= 0 && !lines[blockEnd].trim()) blockEnd--
  const bodyLines: string[] = []
  let i = blockEnd
  for (; i >= 0 && bodyLines.length < 60; i--) {
    const raw = lines[i].replace(/[ \t]+$/, '')
    const tm = dvTreeLine.exec(raw)
    if (!tm) break
    bodyLines.unshift(tm[1] ?? '')
  }
  let title = ''
  if (i >= 0) {
    const hm = dvToolHead.exec(lines[i])
    if (hm) title = hm[1].trim()
  }
  const lowTitle = title.toLowerCase()
  const kind: DevinAsk['kind'] =
    lowTitle.startsWith('running command') || (bodyLines.length > 0 && bodyLines[0].trim().startsWith('$ '))
      ? 'exec'
      : lowTitle.startsWith('editing ') || lowTitle.startsWith('writing ') || lowTitle.startsWith('creating ')
        ? 'edit'
        : 'tool'

  const options: Choice[] = rows.map((r, k) => {
    let rawLabel = r.label
    if (/^allow$/i.test(rawLabel)) {
      if (r.scopeLevel && !/^once$/i.test(r.scopeLevel)) {
        rawLabel = `Allow (${r.scopeLevel})`
      } else if (
        !r.scopeLevel &&
        r.scope &&
        /\b(always|permanent|session|workspace|project|directory|forever)\b/i.test(r.scope) &&
        !/^once\b/i.test(r.scope)
      ) {
        rawLabel = `Allow (${r.scope})`
      }
    }
    return {
      key: String(k + 1),
      label: rawLabel.length > maxLabel ? rawLabel.slice(0, maxLabel - 1) + '…' : rawLabel,
      rawLabel: r.rawScope ? `${r.label}\t${r.rawScope}` : r.label,
      ...(r.scope ? { desc: r.scope } : {}),
      keys: [...Array<string>(Math.abs(k - at)).fill(k > at ? 'down' : 'up'), 'enter'],
    }
  })
  return { kind, title, lines: bodyLines, options, selected: at, canEdit, ...(hasScopeSelector ? { hasScopeSelector: true } : {}) }
}

// codexLines: the screen's lines without what Codex draws under its menu:
// its key hints ("tab to add notes | enter to submit answer | ←/→ to
// navigate questions", "esc to interrupt"; "Press enter to confirm or esc
// to cancel"), wrapped to however many lines the pane's width makes them.
// Anything else under the menu: null, no menu at the end (not even by the
// looser hint rule others' menus are read by).
function codexLinesWithFooter(text: string): { lines: string[]; footer: string; scrolled: boolean } | null {
  const lines = text.replace(/\r/g, '').replace(/\x1b\[[0-9;:]*m/g, '').replace(/\n+$/, '').split('\n')
  let last = -1
  const scanLimit = maxContLines + 6
  for (let i = lines.length - 1; i >= 0 && lines.length - i <= scanLimit; i--) {
    if (menuLine.test(lines[i])) {
      last = i
      break
    }
  }
  if (last < 0) return { lines, footer: '', scrolled: false }
  let end = last + 1
  while (end < lines.length && goesOn(lines, end, false, true)) end++
  const tailParts: string[] = []
  let scrolled = false
  for (const l of lines.slice(end)) {
    const t = l.trim()
    if (!t) continue
    if (isCodexScrollArrow(t)) {
      scrolled = true
      continue
    }
    tailParts.push(t)
  }
  const tail = tailParts.join(' ')
  // (Only its own phrases, between "|" and "or": anything else left over is no hint.)
  const rest = tail.replace(codexHint, ' ').replace(/[|·\s]+|\bor\b/gi, '')
  if (rest) return null
  return { lines: lines.slice(0, end), footer: isValidCodexFooter(tail) ? tail : '', scrolled }
}

const codexActionHintRe = /(?:press\s+)?(?:enter|esc|\^c|ctrl\+[a-z])\s+(?:to\s+)?(?:confirm|submit(?:\s+(?:all|answer))?|select|continue|cancel|skip|quit|exit|dismiss|go\s+back|back|interrupt)\b/i
const codexDanglingSepRe = /^[|·•]|[|·•]$|(?:^|\s)or$/i

function isValidCodexFooter(tail: string): boolean {
  const t = tail.trim()
  if (!t || codexDanglingSepRe.test(t)) return false
  if (t.replace(codexHint, ' ').replace(/[|·\s]+|\bor\b/gi, '')) return false
  return codexActionHintRe.test(t)
}

function codexLines(text: string): string[] | null {
  return codexLinesWithFooter(text)?.lines ?? null
}
// (0.167's: "enter select · esc back", 0.172's: "enter continue · esc back", "enter continue · esc skip", 0.177's: "enter continue · esc back · ^c quit".)
const codexHint = /(?:press\s+)?(?:tab|enter|esc|space|\^c|ctrl\+[a-z]|←\/→|↑\/↓)\s+(?:to\s+)?(?:add\s+notes|submit(?:\s+(?:all|answer))?|navigate(?:\s+questions)?|interrupt|confirm|continue|cancel|skip|quit|exit|dismiss|go\s+back|back|select(?:\s+(?!or\b)(?!esc\b)[a-z]+){0,3})\b/gi

// The question asked over a menu on the screen: the line above it that
// asks (ends in a question mark), else "".
//
// A question of Claude Code's is its quoted block ("│ …" lines, a blank
// one among them too) whole, its context with it (its end, if very long);
// such a question's line wrapped is taken with the lines it goes on from.
// Another menu's question is its own line and what it goes on from wrapped
// (not a permission's words above it).
const trustQuestionRe = /^(?:Do you trust (?:the contents of this project|the files in this folder|this folder|this workspace)\?|Trust this folder\?)/i
const trustChoiceOptRe = /\btrust\s+(?:this\s+folder|this\s+project|this\s+workspace|and\s+continue)\b|^yes,\s*i\s+trust\b|信任此文件夹/i
const exitChoiceOptRe = /^(?:no,\s*)?(?:exit|quit)\b|^back\s+to\s+agent\s+command\s+center\b|不信任.*退出|退出/i
const trustCapabilityLineRe = /(?:will be able to|['’]ll be able to|can read,\s*edit|requires permission to)/i
const updateHeadRe = /^(?:[✨⚡⬆]\s*)?(Update available(?:\s*[·!:]\s*\S.*|\s*!)?)$/i
const updateOptRe = /^(?:update now\b|skip(?:\s+until\s+next\s+version)?$)/i
const loginHeadRe = /(?:^|\s)(?:please\s+(?:sign|log)\s+in(?:\s+again)?|sign\s+in\s+(?:to\s+(?:continue|claude|codex|antigravity)|required|expired)|log\s+in\s+(?:to\s+(?:continue|claude|codex|antigravity)|again|required)|re-?authenticate(?:\s+to\s+continue)?|your\s+session\s+has\s+expired|session\s+expired|authentication\s+(?:expired|required|failed)|invalid\s+api\s+key|oauth\s+token\s+(?:expired|revoked)|(?:select|choose)\s+(?:a\s+)?login\s+method)\b|^\s*sign\s+in\s+with\s+(?:chatgpt|openai|claude|anthropic|google|api\s+key|device\s+code|browser)\b|请重新登录|需要重新登录|登录已失效|会话已过期/i
const askTabHeaderRe = /^[←\s]*[☐☑✔]\s/
const codexPlanOptRe = /^(?:yes,?\s+implement\s+this\s+plan|no,?\s+stay\s+in\s+plan\s+mode)\b/i
const planHeadLineRe = /^(?:implement\s+this\s+plan\?|ready\s+to\s+code\?|exit\s+plan\s+mode\?)$/i

function isAskOption(o: Choice): boolean {
  const raw = o.rawLabel ?? o.label
  return ownAnswer.test(o.label) || ownAnswer.test(raw) || checkboxPrefixRe.test(raw) || o.label === 'Submit' || o.label === 'Next'
}
const exitHeadRe = /^(?:are you sure you want to (?:exit|quit|leave)(?:\s+\w+(?:\s+\w+)?)?\??|(?:exit|quit|leave)\s+claude(?:\s+code)?\??)$/i
const exitConfirmOptRe = /^(?:yes(?:,\s*(?:exit|quit|leave))?|exit|quit|leave)\b/i
const onboardingHeadRe = /^(?:let['’]s get started|choose the text style|select a theme|welcome to claude)\b/i
const codexMigrationHeadRe = /(?:codex\s+just\s+got\s+an\s+upgrade|model\s+migration|new\s+model\s+available|introducing\s+\S.*\bmodel\b)/i
const codexMigrationOptRe = /^(?:try\s+new\s+model\b|use\s+existing\s+model\b|keep\s+current\s+model\b|switch\s+to\b)/i
const terminalReloginRe = /(?:paste\s+(?:the\s+)?(?:auth(?:entication)?\s+)?code\s+here|open\s+this\s+(?:link|url)\s+in\s+your\s+browser|visit\s+https?:\/\/\S+|devin\s+auth\s+login|oauth|please\s+(?:sign|log)\s+in|sign\s+in\s+to\s+(?:continue|claude|codex|antigravity)|authentication\s+(?:expired|required|failed)|session\s+(?:has\s+)?expired|请重新登录|登录已失效)/i
const terminalSetupRe = /(?:connect\s+a\s+provider|select\s+(?:a\s+)?provider|enter\s+your\s+api\s+key|configure\s+(?:your\s+)?api\s+key)/i

export function question(text: string): string {
  let lines = text.replace(/\r/g, '').split('\n')
  let { out: opts, top, asks } = menuAt(lines)
  if (top < 0 || hasAgyTrailingFooter(lines)) {
    const trimmed = trimAgyActiveItemsFooter(lines)
    if (trimmed.length < lines.length) {
      const m2 = menuAt(trimmed, false, true)
      if (m2.top >= 0) {
        lines = trimmed
        opts = m2.out
        top = m2.top
        asks = m2.asks
      }
    }
  }
  if (top > 0) {
    const agyQ = matchAgyQuestionHeader(lines, top)
    if (agyQ) {
      const formatted = agyQ.total > 1 ? `Question ${agyQ.index}/${agyQ.total}: ${agyQ.question}` : agyQ.question
      return formatted.length <= 600 ? formatted : '…' + formatted.slice(-599)
    }
  }
  const strip = (l: string) => l.replace(/^[\s│|╭╮╰╯─━┌┐└┘├┤]+|[\s│|╭╮╰╯─━┌┐└┘├┤]+$/g, '')
  for (let i = top - 1, n = 0; top > 0 && i >= 0 && n < 6; i--, n++) {
    const l = strip(lines[i])
    if (!l || (asks && /^[(（].*[)）]$/.test(l))) continue // (a question's "(Choose one)" under it)
    if (i > 0) {
      const wrappedHdr = matchAgyDialogHeaderAt(lines, i - 1)
      if (wrappedHdr && wrappedHdr.span === 2 && /[?？]$/.test(wrappedHdr.canonical)) {
        return wrappedHdr.canonical
      }
    }
    const singleHdr = matchAgyDialogHeaderAt(lines, i)
    if (singleHdr && /[?？]$/.test(singleHdr.canonical)) {
      return singleHdr.canonical
    }
    if (!/[?？]$/.test(l)) {
      // Allow explanation lines or wrapped/structural trust & startup headers above the menu.
      const tb = trustPromptBlock(lines, top, opts) ?? nonToolStartupBlock(lines, top, opts, asks)
      if (tb?.question) return tb.question
      for (let k = i - 1; k >= 0 && i - k <= 6; k--) {
        const hdr = matchAgyDialogHeaderAt(lines, k)
        if (hdr && hdr.cat === 'workspace_trust') return hdr.canonical
        const above = strip(lines[k])
        if (!above) continue
        const tm = trustQuestionRe.exec(above)
        if (tm) return tm[0]
      }
      return ''
    }
    const quoted = asks && /^\s*│/.test(lines[i])
    const parts = [l]
    // (cut: the lines it may take taken, and more of it above them.)
    let j = i - 1
    for (; j >= 0 && i - j <= (quoted ? 24 : 3); j--) {
      if (quoted ? !/^\s*│/.test(lines[j]) : !strip(lines[j]) || dashedRule.test(lines[j]) || (asks && (isRuleLine(lines[j]) || isAskTabBoundaryAt(lines, j)))) break
      const above = strip(lines[j])
      // (Another menu's: only what it goes on from, wrapped: a line not
      // ended, the next going on in lower case, Chinese, or an uppercase acronym/token like "URL?".)
      if (!asks && (/[.。!！?？:：]$/.test(above) || !/^(?:[a-z\u3000-\u9fff]|[A-Z]{2,}(?:\b|[?？]))/.test(parts[0]))) break
      if (above) parts.unshift(above)
    }
    const cut = asks && j >= 0 && i - j > (quoted ? 24 : 3) && (quoted ? /^\s*│/.test(lines[j]) : !!strip(lines[j]))
    const cjk = /[\u3000-\u9fff\uff00-\uffef]/
    const all = parts.reduce((a, b) => (cjk.test(a.slice(-1)) || cjk.test(b[0]) ? a + b : a + ' ' + b))
    if (cut) return '…' + (all.length <= 599 ? all : all.slice(-598))
    return all.length <= 600 ? all : '…' + all.slice(-599)
  }
  if (top > 0) {
    const tb = trustPromptBlock(lines, top, opts) ?? nonToolStartupBlock(lines, top, opts, asks)
    if (tb?.question) return tb.question
  }
  return ''
}

// What a permission prompt asks to be allowed, as the screen shows it: the
// lines between the rule Claude Code draws over the prompt and its question,
// its head ("Bash command", "Edit file") first. Only the screen says what is
// being approved (the agent's log may be behind it, or of another call), and
// it is kept as it is: the dashed rules too (dimmed when shown), with only
// the hint over the content ("Tip: ...", before the first dashed rule) and
// the line under it ("This command requires approval", after the last) left
// out. Null when there is no menu, no rule over its question near enough, or
// what follows the rule is no head: then the screen itself is to be shown.
export const dashedRule = /^[\s╌┄┈]*[╌┄┈]{8,}[\s╌┄┈]*$/
// The heads Claude Code puts on its permission prompts (any other line after
// a rule may be a command's own).
const promptHead = /^(?:Bash command|Edit file|Create file|Write file|Overwrite file|Read file|Edit notebook|Fetch|Web fetch|Web search|Requesting permission for:?)$/i
// (A subagent's prompt names it after the head: "Bash command · from the
// general-purpose agent" in Claude Code 2.1.334.)
const subagentSuffix = /\s+·\s+from the (.+?) agent$/i
const agyReqHead = /^Requesting permission for:?$/i
const agyReasonHead = /^(?:Reason|Safety check|Warning):/i
const trustWorkspaceHead = /^(?:Accessing workspace:?|Folder access:?)$/i
const permOptYesRe = /^(?:Yes\b|Allow\b|Approve\b|Proceed\b|Accept\b|Run\b|Continue\b)/i
const permOptNoRe = /^(?:No\b|Deny\b|Reject\b|Cancel\b|Decline\b|Block\b|Don['’]t\b|Do not\b)/i
const permQuestionRe = /^Do you want to (?:proceed|make this edit|create|overwrite|write|read|edit|run|allow|fetch|search)\b.*[?？]\s*$/i
const upScrollHintRe = /^↑\s+\d+\s+more\s+lines?$/i
const claudeParseWarnRe = /Claude(?:[^\S\n]+|[^\S\n]*\n[^\S\n]*)Code(?:[^\S\n]+|[^\S\n]*\n[^\S\n]*)can['’]t(?:[^\S\n]+|[^\S\n]*\n[^\S\n]*)be(?:[^\S\n]+|[^\S\n]*\n[^\S\n]*)sure\b/i
const cdWS = '(?:[^\\S\\n]+|[^\\S\\n]*\\n[^\\S\\n]*)'
const cdWS0 = '(?:[^\\S\\n]*|[^\\S\\n]*\\n[^\\S\\n]*)'
const cdTime = `(?:\\d+(?::\\d\\d)+|\\d+[^\\S\\n]*[hms](?:${cdWS0}\\d+[^\\S\\n]*[hms])*|about${cdWS}\\d+${cdWS}(?:minute|second)s?)`
const claudeCountdownCueRe = new RegExp(
  `(?:^|\\n)[^\\S\\n]*(?:⚠[^\\S\\n]*)?Claude${cdWS}Code${cdWS}will${cdWS}automatically${cdWS}(?:deny|block)${cdWS}this${cdWS}request${cdWS}in${cdWS}${cdTime},${cdWS}to${cdWS}avoid${cdWS}(?:blocking${cdWS}progress${cdWS}on|holding${cdWS}up)${cdWS}an${cdWS}unattended${cdWS}session\\.?[^\\S\\n]*(?:\\n|$)`,
)
const commandGutterRe = /^(\s*)│ ?/
const permNoteLineRe = /^(?:⚠|This command requires approval\b|Claude Code will automatically (?:deny|block) this request\b|Claude Code can['’]t be sure it read this command\b)/i
const isUnindentedDashedRule = (l: string) => !/^(?:  |\t)/.test(l) && dashedRule.test(l)

export type NonToolPromptKind = 'trust' | 'update' | 'relogin' | 'exit' | 'onboarding' | 'migration' | 'notice'

export interface PromptBlock {
  head: string
  lines: string[]
  promptBody: string
  promptNote?: string
  desc?: string[]
  notes?: string[]
  reason?: string
  agent?: string
  clipped?: boolean
  commandClipped?: boolean
  question?: string
  nonToolKind?: NonToolPromptKind
}

export interface AskedBlockParts {
  desc: string[]
  main: string[]
  notes: string[]
  commandClipped: boolean
}

function joinNoteParagraphs(rawLines: string[]): string[] {
  const notes: string[] = []
  let gap = true
  let barred = false
  for (const raw of rawLines) {
    const bar = commandGutterRe.test(raw)
    const l = raw.replace(commandGutterRe, '').trim()
    if (!l) {
      gap = true
      continue
    }
    if (gap || l.startsWith('⚠') || bar !== barred || !notes.length) notes.push(l)
    else notes[notes.length - 1] += (/[\u3000-\u9fff]$/.test(notes[notes.length - 1]) ? '' : ' ') + l
    gap = false
    barred = bar
  }
  return notes
}

function dedentCommandLines(rawLines: string[]): string[] {
  const nonBlank = rawLines.filter((l) => l.trim().length > 0)
  const allGutter = nonBlank.length > 0 && nonBlank.every((l) => commandGutterRe.test(l))
  const stripped = rawLines.map((l) => (allGutter ? l.replace(/^\s*│ ?/, '') : l).replace(/[ \t]+$/, ''))
  while (stripped.length && !stripped[0].trim()) stripped.shift()
  while (stripped.length && !stripped[stripped.length - 1].trim()) stripped.pop()
  const words = stripped.filter((l) => l.trim().length > 0)
  if (!words.length) return []
  const indent = Math.min(...words.map((l) => /^ */.exec(l)![0].length))
  return stripped.map((l) => (l.trim() ? l.slice(indent) : ''))
}

function extractPromptParts(
  rawLines: string[],
  head: string,
  clipped: boolean,
): { lines: string[]; promptBody: string; desc: string[]; notes: string[]; promptNote: string; commandClipped: boolean } {
  const rules = rawLines.flatMap((l, i) => (isUnindentedDashedRule(l) ? [i] : []))
  const isDiffHead = /^(?:Edit|Create|Overwrite) file$/i.test(head)
  let descRaw: string[]
  let cmdRaw: string[]
  let noteRaw: string[]
  let commandClipped = false
  if (rules.length >= 2) {
    const first = rules[0]
    const last = rules[rules.length - 1]
    descRaw = rawLines.slice(0, first).filter((l) => !/^\s*(?:└\s*)?Tip:\s/i.test(l))
    cmdRaw = rawLines.slice(first + 1, last).filter((l) => !isUnindentedDashedRule(l))
    noteRaw = rawLines.slice(last + 1).filter((l) => !/^\s*This command requires approval\s*$/.test(l))
  } else if (clipped && rules.length === 1) {
    descRaw = []
    cmdRaw = rawLines.slice(0, rules[0])
    noteRaw = rawLines.slice(rules[0] + 1).filter((l) => !/^\s*This command requires approval\s*$/.test(l))
    commandClipped = true
  } else if (clipped && !isDiffHead) {
    descRaw = []
    cmdRaw = []
    noteRaw = rawLines.filter((l) => !isUnindentedDashedRule(l) && !/^\s*This command requires approval\s*$/.test(l))
    commandClipped = true
  } else {
    commandClipped = clipped
    descRaw = []
    cmdRaw = []
    noteRaw = []
    const isClaudeHead = !agyReqHead.test(head)
    const hasCountdown = isClaudeHead && claudeCountdownCueRe.test(rawLines.join('\n'))
    let inWarnBlock = false
    let inCountdownWrap = false
    for (const l of rawLines) {
      if (isUnindentedDashedRule(l)) {
        inWarnBlock = false
        inCountdownWrap = false
        continue
      }
      if (isClaudeHead && /^\s*(?:└\s*)?Tip:\s/i.test(l)) {
        inWarnBlock = false
        inCountdownWrap = false
        continue
      }
      if (hasCountdown && isUnindentedSolidPureRule(l)) {
        inWarnBlock = false
        inCountdownWrap = false
        continue
      }
      if (isClaudeHead) {
        const trimmed = l.trim()
        const unbarred = l.replace(commandGutterRe, '').trim()
        if (!trimmed) {
          inWarnBlock = false
          inCountdownWrap = false
          cmdRaw.push(l)
          continue
        }
        if (inCountdownWrap) {
          noteRaw.push(l)
          if (/\bunattended\s+session\.?$/i.test(trimmed)) inCountdownWrap = false
          continue
        }
        if (permNoteLineRe.test(trimmed) || permNoteLineRe.test(unbarred)) {
          if (/^claude code can['’]t\b/i.test(unbarred)) inWarnBlock = true
          if (
            /Claude\s+Code\s+will\s+automatically\s+(?:deny|block)\s+this\s+request\b/i.test(trimmed) &&
            !/\bunattended\s+session\.?$/i.test(trimmed)
          ) {
            inCountdownWrap = true
          }
          if (!/^\s*This command requires approval\s*$/.test(trimmed)) noteRaw.push(l)
          continue
        }
        if (inWarnBlock && commandGutterRe.test(l)) {
          noteRaw.push(l)
          continue
        }
        inWarnBlock = false
      }
      cmdRaw.push(l)
    }
  }
  const lines = dedentCommandLines(cmdRaw)
  const desc = descRaw.map((l) => l.replace(commandGutterRe, '').trim()).filter(Boolean)
  const notes = joinNoteParagraphs(noteRaw)
  const noteOrigLines = [
    ...desc,
    ...noteRaw.map((l) => l.replace(commandGutterRe, '').trim()).filter(Boolean),
  ]
  return {
    lines,
    promptBody: lines.join('\n'),
    desc,
    notes,
    promptNote: noteOrigLines.join('\n'),
    commandClipped,
  }
}

// Assemble display sections for Asked (in ReplyDialog) from either a parsed
// PromptBlock or a plain Codex/Devin block ({ lines, reason }).
export function splitAskedBlock(input: {
  lines: string[]
  reason?: string
  desc?: string[]
  notes?: string[]
  promptNote?: string
  commandClipped?: boolean
}): AskedBlockParts {
  const desc = [...(input.reason ? [input.reason] : []), ...(input.desc ?? [])]
  const main = input.lines
  const notes =
    input.notes !== undefined
      ? input.notes
      : input.desc === undefined && input.promptNote
        ? joinNoteParagraphs(input.promptNote.split('\n'))
        : []
  return { desc, main, notes, commandClipped: !!input.commandClipped }
}

function clippedClaudePermBlock(
  lines: string[],
  top: number,
  q: number,
  opts: Choice[],
  asks: boolean,
): PromptBlock | null {
  if (asks || opts.length < 2) return null
  if (!permOptYesRe.test(opts[0].label) || !permOptNoRe.test(opts[opts.length - 1].label)) return null
  const qText = lines[q].trim()
  if (!permQuestionRe.test(qText)) return null
  for (let i = 0; i < q; i++) {
    if (/^(?:● |⏺ |❯ |⎿ )/.test(lines[i]) || isUnindentedSolidPureRule(lines[i])) return null
  }
  let lastOpt = top
  for (let i = lines.length - 1; i >= top; i--) {
    if (menuLine.test(lines[i])) {
      lastOpt = i
      break
    }
  }
  while (lastOpt + 1 < lines.length && goesOn(lines, lastOpt + 1)) lastOpt++
  const footerLines = lines.slice(lastOpt + 1, lastOpt + 6)
  const hasUpScroll = footerLines.some((l) => upScrollHintRe.test(l.replace(/^\s*│\s?/, '').trim()))
  const hasAmendFooter = footerLines.some((l) => /\bTab to amend\b/i.test(l))
  const above = lines.slice(0, q)
  let lastDashed = -1
  for (let i = above.length - 1; i >= 0; i--) {
    if (isUnindentedDashedRule(above[i])) {
      lastDashed = i
      break
    }
  }
  const hasDashed = lastDashed >= 0
  const noteLines = hasDashed ? above.slice(lastDashed + 1) : above
  const noteUnbarred = noteLines.map((l) => l.replace(commandGutterRe, '')).join('\n')
  const hasParseWarn = claudeParseWarnRe.test(noteUnbarred)
  const hasCountdown = claudeCountdownCueRe.test(noteLines.join('\n'))
  const hasGutter = above.some((l) => commandGutterRe.test(l))
  if (!hasUpScroll && !hasAmendFooter && !hasParseWarn && !hasCountdown) return null

  let head = ''
  const qLow = qText.toLowerCase()
  if (qLow.startsWith('do you want to make this edit')) head = 'Edit file'
  else if (qLow.startsWith('do you want to create')) head = 'Create file'
  else if (qLow.startsWith('do you want to overwrite')) head = 'Overwrite file'
  else if (qLow === 'do you want to proceed?' && (hasDashed || hasGutter || hasParseWarn || hasCountdown || hasAmendFooter)) head = 'Bash command'
  if (!head) return null

  const body = above.map((l) => l.replace(/\s+$/, ''))
  while (body.length && !body[0].trim()) body.shift()
  while (body.length && !body[body.length - 1].trim()) body.pop()
  if (!body.length) return null
  const parts = extractPromptParts(body, head, true)
  return {
    head,
    lines: parts.lines,
    promptBody: parts.promptBody,
    ...(parts.promptNote ? { promptNote: parts.promptNote } : {}),
    ...(parts.desc.length ? { desc: parts.desc } : {}),
    ...(parts.notes.length ? { notes: parts.notes } : {}),
    clipped: true,
    ...(parts.commandClipped ? { commandClipped: true } : {}),
  }
}

function stripBoxLine(l: string): string {
  return l.replace(/^[\s│|╭╮╰╯─━┌┐└┘├┤]+|[\s│|╭╮╰╯─━┌┐└┘├┤]+$/g, '')
}

function collectHeaderEntries(lines: string[], top: number, maxLines = 24): { idx: number; text: string; blank: boolean }[] {
  const out: { idx: number; text: string; blank: boolean }[] = []
  for (let i = top - 1; i >= 0 && top - i <= maxLines; i--) {
    const raw = lines[i]
    if (/^(?:● |⏺ |❯ |⎿ )/.test(raw)) break
    if (!/^(?:  |\t)/.test(raw) && isSolidRuleLine(raw)) break
    if (/^\s*[╭┌][─━]+[╮┐]\s*$/.test(raw)) break
    const text = stripBoxLine(raw)
    out.unshift({ idx: i, text, blank: !text })
  }
  while (out.length && out[0].blank) out.shift()
  while (out.length && out[out.length - 1].blank) out.pop()
  return out
}

function hasTrustAndExitChoices(opts: Choice[]): boolean {
  if (opts.length < 2 || opts.length > 4) return false
  const labels = opts.map((o) => o.rawLabel ?? o.label)
  return labels.some((l) => trustChoiceOptRe.test(l)) && labels.some((l) => exitChoiceOptRe.test(l))
}

function trustPromptBlock(lines: string[], top: number, opts: Choice[] = [], asks = false): PromptBlock | null {
  if (asks || opts.some(isAskOption) || opts.some((o) => codexPlanOptRe.test((o.rawLabel ?? o.label).trim()))) return null
  const entries = collectHeaderEntries(lines, top, 24)
  if (!entries.length) return null
  // Reject any block containing tool-approval headers/cues, plan headers, or AskUserQuestion tab headers.
  if (entries.some((e) => !e.blank && (promptHead.test(e.text) || permQuestionRe.test(e.text) || planHeadLineRe.test(e.text) || askTabHeaderRe.test(e.text)))) return null
  const nonEmpty = entries.filter((e) => !e.blank)
  if (!nonEmpty.length) return null

  let headEntryIdx = -1
  let head = 'Accessing workspace'
  for (let i = 0; i < nonEmpty.length; i++) {
    if (trustWorkspaceHead.test(nonEmpty[i].text)) {
      headEntryIdx = i
      head = nonEmpty[i].text.replace(/:$/, '')
      break
    }
  }

  // Look for an explicit trust question (single line OR wrapped across two consecutive lines).
  let qStart = -1
  let qEnd = -1
  let qText = ''
  let qRest = ''
  for (let i = 0; i < nonEmpty.length; i++) {
    const m = trustQuestionRe.exec(nonEmpty[i].text)
    if (m) {
      qStart = i
      qEnd = i
      qText = m[0]
      qRest = nonEmpty[i].text.slice(m[0].length).trim()
      break
    }
    if (i + 1 < nonEmpty.length) {
      const pair = `${nonEmpty[i].text} ${nonEmpty[i + 1].text}`
      const pm = trustQuestionRe.exec(pair)
      if (pm) {
        qStart = i
        qEnd = i + 1
        qText = pm[0]
        qRest = pair.slice(pm[0].length).trim()
        break
      }
    }
  }

  if (qStart >= 0) {
    const pathLines =
      headEntryIdx >= 0 && headEntryIdx < qStart
        ? nonEmpty.slice(headEntryIdx + 1, qStart).map((e) => e.text)
        : []
    const reasonParts: string[] = []
    if (qRest) reasonParts.push(qRest)
    for (let i = qEnd + 1; i < nonEmpty.length; i++) {
      if (/^security guide$/i.test(nonEmpty[i].text)) continue
      reasonParts.push(nonEmpty[i].text)
    }
    const reason = reasonParts.join(' ')
    return {
      head,
      lines: pathLines,
      promptBody: pathLines.join('\n'),
      ...(reason ? { reason } : {}),
      question: qText,
      nonToolKind: 'trust',
    }
  }

  // Structural workspace trust prompt (e.g. Claude Code 2.1.346:
  // "Accessing workspace:" + path + safety explanation + "No, exit" / "Yes, I trust this folder").
  if (headEntryIdx >= 0 && hasTrustAndExitChoices(opts)) {
    const headRawIdx = nonEmpty[headEntryIdx].idx
    const afterHead = entries.filter((e) => e.idx > headRawIdx)
    const pathLines: string[] = []
    let bodyStart = 0
    // Skip blank lines directly beneath "Accessing workspace:".
    while (bodyStart < afterHead.length && afterHead[bodyStart].blank) bodyStart++
    while (bodyStart < afterHead.length && !afterHead[bodyStart].blank) {
      const t = afterHead[bodyStart].text
      if (pathLines.length > 0 && !/^(?:\/|~\/|\.\.?\/|[A-Za-z]:\\)/.test(t)) break
      pathLines.push(t)
      bodyStart++
    }
    const bodyNonEmpty = afterHead
      .slice(bodyStart)
      .filter((e) => !e.blank && !/^security guide$/i.test(e.text))
      .map((e) => e.text)
    // Prefer a concise single capability sentence (e.g. "Claude Code'll be able to read, edit, and execute files here.").
    let reason = bodyNonEmpty.find((l) => trustCapabilityLineRe.test(l)) ?? ''
    if (!reason && bodyNonEmpty.length > 0) {
      reason = bodyNonEmpty[0]
    }
    return {
      head,
      lines: pathLines,
      promptBody: pathLines.join('\n'),
      ...(reason ? { reason } : {}),
      question: 'Trust this folder?',
      nonToolKind: 'trust',
    }
  }

  return null
}

function nonToolStartupBlock(lines: string[], top: number, opts: Choice[], asks: boolean): PromptBlock | null {
  if (asks || opts.length < 2 || opts.some(isAskOption)) return null
  const entries = collectHeaderEntries(lines, top, 16)
  const nonEmpty = entries.filter((e) => !e.blank).map((e) => e.text)
  if (!nonEmpty.length) return null
  if (nonEmpty.some((l) => promptHead.test(l) || permQuestionRe.test(l) || planHeadLineRe.test(l) || askTabHeaderRe.test(l))) return null
  const optLabels = opts.map((o) => o.rawLabel ?? o.label)
  if (optLabels.some((l) => codexPlanOptRe.test(l.trim()) || /\b(?:always allow|don['’]t ask again|allow all edits)\b/i.test(l))) return null

  const first = nonEmpty[0]
  const rest = nonEmpty.slice(1).join(' ')
  if (updateHeadRe.test(first) && optLabels.some((l) => updateOptRe.test(l))) {
    const m = updateHeadRe.exec(first)
    return {
      head: 'Update available',
      lines: [],
      promptBody: '',
      ...(rest ? { reason: rest } : {}),
      question: m ? m[1].trim() : first,
      nonToolKind: 'update',
    }
  }
  const loginLine = nonEmpty.find((l) => !/^(?:\d+[.)]|[-*•])\s/.test(l) && loginHeadRe.test(l))
  if (loginLine) {
    const extra = nonEmpty.filter((l) => l !== loginLine).join(' ')
    return {
      head: 'Sign in',
      lines: [],
      promptBody: '',
      ...(extra ? { reason: extra } : {}),
      question: loginLine,
      nonToolKind: 'relogin',
    }
  }
  const exitLine = nonEmpty.find((l) => exitHeadRe.test(l))
  if (exitLine && optLabels.some((l) => exitConfirmOptRe.test(l))) {
    const extra = nonEmpty.filter((l) => l !== exitLine).join(' ')
    return {
      head: 'Exit',
      lines: [],
      promptBody: '',
      ...(extra ? { reason: extra } : {}),
      question: exitLine,
      nonToolKind: 'exit',
    }
  }
  if (onboardingHeadRe.test(first)) {
    return {
      head: first,
      lines: [],
      promptBody: '',
      ...(rest ? { reason: rest } : {}),
      question: first,
      nonToolKind: 'onboarding',
    }
  }
  return null
}

const heredocOpenRe = /<<-?\s*(?:'([A-Za-z0-9_.-]+)'|"([A-Za-z0-9_.-]+)"|\\?([A-Za-z0-9_.-]+))/g

function isRuleInsideHeredoc(lines: string[], ruleIdx: number, endIdx: number, floor: number): boolean {
  if (ruleIdx <= floor || ruleIdx >= endIdx || endIdx > lines.length) return false
  const scanMin = Math.max(floor, ruleIdx - 60)
  for (let op = ruleIdx - 1; op >= scanMin; op--) {
    const raw = lines[op]
    if (!/^(?:  |\t)/.test(raw) && /^(?:● |⏺ |❯ |› |⎿ )/.test(raw)) break
    const clean = stripBoxLine(raw)
    for (const m of clean.matchAll(heredocOpenRe)) {
      const tag = m[1] || m[2] || m[3] || ''
      if (!tag) continue
      let closedBefore = false
      for (let k = op + 1; k < ruleIdx; k++) {
        if (stripBoxLine(lines[k]).replace(/^\s*│ ?/, '').trim() === tag) {
          closedBefore = true
          break
        }
      }
      if (closedBefore) continue
      for (let k = ruleIdx + 1; k < endIdx; k++) {
        if (stripBoxLine(lines[k]).replace(/^\s*│ ?/, '').trim() === tag) return true
      }
    }
  }
  return false
}

function agyPromptBlock(lines: string[], top: number): PromptBlock | null {
  if (top <= 0) return null
  // Locate a ToolConfirmationModel header (1-2 lines, soft or hard wrapped)
  // directly above the menu options.
  let hdrIdx = -1
  let hdrSpan = 0
  let hdrCanonical = ''
  let hdrCat: (typeof agyConfirmHeaderTable)[number]['cat'] | '' = ''
  for (let i = top - 1, nonBlank = 0; i >= 0 && nonBlank < 6; i--) {
    const t = stripAgyBoxSides(lines[i]).trim()
    if (!t || isDecorativeLine(lines[i])) continue
    nonBlank++
    if (i > 0) {
      const m2 = matchAgyDialogHeaderAt(lines, i - 1)
      if (m2 && m2.span === 2 && m2.cat !== 'workspace_trust' && m2.cat !== 'generic') {
        hdrIdx = i - 1
        hdrSpan = 2
        hdrCanonical = m2.canonical
        hdrCat = m2.cat
        break
      }
    }
    const m1 = matchAgyDialogHeaderAt(lines, i)
    if (m1 && m1.cat !== 'workspace_trust' && m1.cat !== 'generic') {
      hdrIdx = i
      hdrSpan = 1
      hdrCanonical = m1.canonical
      hdrCat = m1.cat
      break
    }
    if (!/Confirm the command is safe/i.test(t) && !/^Reason:/i.test(t)) {
      break
    }
  }
  if (hdrIdx < 0 || !hdrCat) return null

  const bound = agyDialogFloor(lines, top)
  const above = lines.slice(bound, hdrIdx).map((l) => stripAgyBoxSides(l).replace(/\s+$/, ''))
  const below = lines.slice(hdrIdx + hdrSpan, top).map((l) => stripAgyBoxSides(l).replace(/\s+$/, ''))
  const previewRaw = [...above, ...below]
  const bodyLines: string[] = []
  const reasonParts: string[] = []
  const noteParts: string[] = []
  for (let i = 0; i < previewRaw.length; i++) {
    const raw = previewRaw[i]
    const t = raw.trim()
    if (!t || isDecorativeLine(raw)) continue
    if (/^Requesting permission for:?$/i.test(t)) continue
    if (/^(?:Reason|Safety check|Warning):/i.test(t)) {
      reasonParts.push(t)
      continue
    }
    if (/^Confirm the command is safe to run outside the sandbox\.?$/i.test(t)) {
      noteParts.push(t)
      continue
    }
    if (
      i + 1 < previewRaw.length &&
      /^Confirm the command is safe to run outside the sandbox\.?$/i.test(`${t} ${previewRaw[i + 1].trim()}`)
    ) {
      noteParts.push(`${t} ${previewRaw[i + 1].trim()}`)
      i++
      continue
    }
    bodyLines.push(raw.replace(/^ {2}/, ''))
  }
  if (bodyLines.length === 0 && reasonParts.length === 0 && noteParts.length === 0) {
    return null
  }
  const head = hdrCanonical
  const reason = reasonParts.join(' ').trim()
  const promptNote = noteParts.join(' ').trim()
  return {
    head,
    lines: bodyLines,
    promptBody: bodyLines.join('\n'),
    question: hdrCanonical,
    ...(promptNote ? { promptNote } : {}),
    ...(reason ? { reason } : {}),
  }
}

export function promptBlock(text: string): PromptBlock | null {
  const rawLines = text.replace(/\r/g, '').split('\n')
  const trimmed = hasAgyTrailingFooter(rawLines) ? trimAgyActiveItemsFooter(rawLines) : rawLines
  let lines = trimmed
  let { out: opts, top, asks } = menuAt(lines)
  if (top < 0 && trimmed.length < rawLines.length) {
    lines = rawLines
    ;({ out: opts, top, asks } = menuAt(lines))
  }
  if (top < 0) return null
  let q = top - 1
  while (q >= 0 && !lines[q].trim()) q--
  if (q < 1 || !/[?？]\s*$/.test(lines[q])) {
    return agyPromptBlock(lines, top) ?? trustPromptBlock(lines, top, opts, asks) ?? nonToolStartupBlock(lines, top, opts, asks)
  }
  const isPermHeadLine = (raw: string): boolean => {
    if (/^(?:  |\t)/.test(raw)) return false
    const t = raw.trim()
    if (!t) return false
    if (agyReasonHead.test(t) || promptHead.test(t)) return true
    const m = subagentSuffix.exec(t)
    return !!m && promptHead.test(t.slice(0, m.index))
  }
  let start = -1
  let headStart = -1
  const scanFloor = Math.max(0, q - 200)
  for (let i = q - 1; i >= scanFloor; i--) {
    const l = lines[i]
    const tl = l.trim()
    if (/^(?:● |⏺ |❯ |⎿ )/.test(l)) break
    if (
      headStart >= 0 &&
      (menuLine.test(l) ||
        isAskKeyHintLine(tl) ||
        isStrictMenuKeyHintLine(tl) ||
        /^(?:do you want to|would you like to|allow\s+\S|run\s+(?:this\s+)?command\??$)\b.*[?？]\s*$/i.test(tl))
    ) {
      if (isRuleInsideHeredoc(lines, i, q, scanFloor)) continue
      break
    }
    if (isUnindentedSolidPureRule(l)) {
      if (isRuleInsideHeredoc(lines, i, q, scanFloor)) continue
      let firstNonBlank = i + 1
      while (firstNonBlank < q && !lines[firstNonBlank].trim()) firstNonBlank++
      if (firstNonBlank < q && isPermHeadLine(lines[firstNonBlank])) {
        headStart = i + 1
        break
      } else if (start < 0 && firstNonBlank < q && !/^(?:  |\t)/.test(lines[firstNonBlank])) {
        start = i + 1
      }
    }
  }
  if (headStart >= 0) start = headStart
  // (Antigravity CLI's permission prompt may have its top rule scrolled off the
  // viewport — or escalated by Auto mode with a "Reason: ..." block right above
  // "Requesting permission for:". Anchor on that line when no rule is above q.)
  if (start < 0) {
    for (let i = q - 1; i >= 0 && q - i <= 40; i--) {
      if (agyReqHead.test(lines[i].trim())) {
        start = i
        // Include a contiguous Reason: block directly above "Requesting permission for:".
        for (let r = i - 1; r >= 0 && i - r <= 12; r--) {
          if (!lines[r].trim()) break
          if (agyReasonHead.test(lines[r].trim())) {
            start = r
            break
          }
        }
        break
      }
    }
  }
  if (start < 0) {
    return (
      agyPromptBlock(lines, top) ??
      clippedClaudePermBlock(lines, top, q, opts, asks) ??
      trustPromptBlock(lines, top, opts, asks) ??
      nonToolStartupBlock(lines, top, opts, asks)
    )
  }
  let body = lines.slice(start, q).map((l) => l.replace(/\s+$/, ''))
  while (body.length && !body[0].trim()) body.shift()
  while (body.length && !body[body.length - 1].trim()) body.pop()
  let reason = ''
  if (body.length >= 3 && agyReasonHead.test(body[0].trim())) {
    const reqIdx = body.findIndex((l, i) => i > 0 && i <= 12 && agyReqHead.test(l.trim()))
    if (reqIdx > 0) {
      reason = body
        .slice(0, reqIdx)
        .map((l) => l.trim())
        .filter(Boolean)
        .join(' ')
      body = body.slice(reqIdx)
    }
  }
  let agent = ''
  if (body.length >= 2) {
    const m = subagentSuffix.exec(body[0].trim())
    if (m && promptHead.test(body[0].trim().slice(0, m.index))) {
      agent = m[1]
      body[0] = body[0].trim().slice(0, m.index)
    }
  }
  if (body.length < 2 || !promptHead.test(body[0].trim())) {
    return agyPromptBlock(lines, top) ?? trustPromptBlock(lines, top, opts, asks) ?? nonToolStartupBlock(lines, top, opts, asks)
  }
  const head = body[0].trim()
  const parts = extractPromptParts(body.slice(1), head, false)
  return {
    head,
    lines: parts.lines,
    promptBody: parts.promptBody,
    ...(parts.promptNote ? { promptNote: parts.promptNote } : {}),
    ...(parts.desc.length ? { desc: parts.desc } : {}),
    ...(parts.notes.length ? { notes: parts.notes } : {}),
    ...(reason ? { reason } : {}),
    ...(agent ? { agent } : {}),
  }
}

// What Codex (0.164) asks over the menu at the end of the screen: a command
// to be run or edits to be made (its question, then what it says of them
// down to the menu: Reason, $ command; Description, Destination — the
// edits themselves are above, in the conversation), or a question of
// request_user_input's ("Question i/n", its words). Looked for only within
// the menu's own block: a line of the conversation above it ("• …", the
// person's "› …") ends the search. Null: not told apart.
export type CodexAsk =
  | { kind: 'run' | 'edits' | 'trust' | 'update' | 'migration' | 'relogin' | 'notice'; question: string; lines: string[]; reason?: string; scrolled?: boolean; commandClipped?: boolean }
  | { kind: 'question'; question: string; index: number; total: number; scrolled?: boolean }
export function codexAsk(text: string): CodexAsk | null {
  const cx = codexLinesWithFooter(text)
  if (!cx) return null
  const lines = cx.lines
  const { out: opts, top, scrolled } = menuAt(lines, true, false, cx.footer, cx.scrolled)
  if (top < 0) return null
  let bodyEnd = top
  while (bodyEnd > 0 && isCodexScrollArrow(lines[bodyEnd - 1])) bodyEnd--
  const body = (from: number) => {
    const out = lines.slice(from, bodyEnd).map((l) => l.replace(/\s+$/, ''))
    while (out.length && !out[0].trim()) out.shift()
    while (out.length && !out[out.length - 1].trim()) out.pop()
    return out.filter((l, i) => l.trim() || out[i - 1]?.trim()) // (one blank line between, at most)
  }
  const optLabels = opts.map((o) => o.rawLabel ?? o.label)
  // Codex plan confirmation ("Implement this plan?"): never scan upward into
  // the proposed plan body where user/plan prose might mention "Sign in..." or
  // "Update available".
  if (optLabels.some((lbl) => codexPlanOptRe.test(lbl.trim()))) return null
  // (The topmost such line of the block: the same words further down are a
  // command's or a file's own, under its title. An earlier Questions X/Y in
  // chat history never supersedes a bottom Questions N/M, and an indented
  // "› 1. ..." line inside a command preview does not cut off its outer
  // "Would you like to run/make..." header.)
  let found: CodexAsk | null = null
  let sawBodyAboveFound = false
  let sawBlankSinceFound = false
  for (let i = bodyEnd - 1; i >= 0 && bodyEnd - i <= 60; i--) {
    if (!/^(?:  |\t)/.test(lines[i]) && isSolidRuleLine(lines[i])) break
    if (/^(?:• |■ |● |⏺ |⎿ )/.test(lines[i]) || (/^(?:❯ |› )/.test(lines[i]) && !menuLine.test(lines[i]))) break
    if (found) {
      if (isCodexMenuFooterLine(lines[i])) break
      if (
        /^[\s│|]*(?:[↑↓]\s*)?[❯›](?:\s*[↑↓])?\s*[1-9][0-9]?[.)]\s+\S/.test(lines[i]) &&
        !codexHasBodyAndApprovalAbove(lines, i)
      ) {
        break
      }
    }
    const l = lines[i].trim()
    if (!l) {
      if (found) sawBlankSinceFound = true
      continue
    }
    if (found && codexBodyFieldRe.test(stripBoxLine(lines[i]))) {
      sawBodyAboveFound = true
    }
    if (/^Implement this plan\?$/i.test(l)) return null
    let m = /^Would you like to (run the following command|make the following edits)\?$/.exec(l)
    let matchedQ = l
    let bodyFrom = i + 1
    let headerIdx = i
    if (!m && i > 0 && !/^[•■›]\s/.test(lines[i - 1])) {
      const prev = lines[i - 1].trim()
      if (prev) {
        const pair = `${prev} ${l}`
        const pm = /^Would you like to (run the following command|make the following edits)\?$/.exec(pair)
        if (pm) {
          m = pm
          matchedQ = pair
          bodyFrom = i + 1
          headerIdx = i - 1
        }
      }
    }
    if (m) {
      if (!codexLineAttachedToTurnBullet(lines, headerIdx) && (found?.kind !== 'question' || sawBodyAboveFound)) {
        const run = m[1].startsWith('run')
        const said = body(bodyFrom).map((x) => x.replace(/^ {2}/, ''))
        const commandClipped = said.some((x) => codexElideRe.test(x))
        found = {
          kind: run ? 'run' : 'edits',
          question: matchedQ,
          lines: said,
          ...(scrolled ? { scrolled: true } : {}),
          ...(commandClipped ? { commandClipped: true } : {}),
        }
        sawBodyAboveFound = false
        sawBlankSinceFound = false
      }
      continue
    }
    const q = codexQuestionHeaderLineRe.exec(l)
    if (q) {
      const qIdx = +q[1]
      const qTotal = +q[2]
      if (
        !found ||
        (found.kind === 'question' &&
          !codexLineAttachedToTurnBullet(lines, i) &&
          !(codexHasTurnBulletAbove(lines, i) && (sawBlankSinceFound || (qTotal === found.total && qIdx < found.index))))
      ) {
        const words = body(i + 1).map((x) => x.trim()).filter(Boolean).join(' ')
        if (words) {
          found = { kind: 'question', question: words, index: qIdx, total: qTotal, ...(scrolled ? { scrolled: true } : {}) }
          sawBodyAboveFound = false
          sawBlankSinceFound = false
        }
      }
      continue
    }
    // Codex 0.172 / 0.177 folder trust dialog (including wrapped "Trust this\nfolder?"):
    //   Folder access
    //   <path>
    //   Trust this folder? Codex can read, edit, and run files here…
    const tr = /^(Trust this folder\?)(?:\s+(.*))?$/i.exec(l)
    if (tr) {
      const after = [tr[2]?.trim() ?? '', ...body(i + 1).map((x) => x.trim())].filter(Boolean).join(' ')
      const pathLines: string[] = []
      for (let k = i - 1; k >= 0 && i - k <= 8; k--) {
        const above = lines[k].trim()
        if (!above) continue
        if (/^Folder access:?$/i.test(above)) break
        if (/^[•■›]\s/.test(lines[k])) break
        pathLines.unshift(above)
      }
      found = { kind: 'trust', question: tr[1], lines: pathLines, ...(after ? { reason: after } : {}) }
      continue
    }
    if (i > 0 && /^folder\?(?:\s+(.*))?$/i.test(l) && /^Trust this$/i.test(lines[i - 1].trim())) {
      const tailMatch = /^folder\?(?:\s+(.*))?$/i.exec(l)
      const after = [tailMatch?.[1]?.trim() ?? '', ...body(i + 1).map((x) => x.trim())].filter(Boolean).join(' ')
      const pathLines: string[] = []
      for (let k = i - 2; k >= 0 && i - k <= 9; k--) {
        const above = lines[k].trim()
        if (!above) continue
        if (/^Folder access:?$/i.test(above)) break
        if (/^[•■›]\s/.test(lines[k])) break
        pathLines.unshift(above)
      }
      found = { kind: 'trust', question: 'Trust this folder?', lines: pathLines, ...(after ? { reason: after } : {}) }
      continue
    }
    // Codex startup update dialog:
    //   Update available · 0.172.0 → 0.173.0
    //   › 1. Update now (runs `npm install -g @openai/codex`)
    //     2. Skip
    //     3. Skip until next version
    const up = /^(?:[✨⚡⬆]\s*)?(Update available(?:\s*(?:[·!:]\s*\S.*))?)$/i.exec(l)
    if (up) {
      const extra = body(i + 1).map((x) => x.trim()).filter(Boolean)
      found = { kind: 'update', question: up[1].trim(), lines: extra }
      continue
    }
    // Codex model migration / upgrade announcement prompt:
    if (codexMigrationHeadRe.test(l) && optLabels.some((lbl) => codexMigrationOptRe.test(lbl))) {
      const extra = body(i + 1).map((x) => x.trim()).filter(Boolean).join(' ')
      found = { kind: 'migration', question: l.replace(/^[✨⚡⬆]\s*/, ''), lines: [], ...(extra ? { reason: extra } : {}) }
      continue
    }
    // Codex login / authentication method picker (only close to the menu and
    // never from numbered/bulleted plan/prose items or overriding a match below):
    if (!found && top - i <= 12 && !/^(?:\d+[.)]|[-*•])\s/.test(l) && loginHeadRe.test(l)) {
      const extra = body(i + 1).map((x) => x.trim()).filter(Boolean).join(' ')
      found = { kind: 'relogin', question: l, lines: [], ...(extra ? { reason: extra } : {}) }
    }
  }
  if (found && scrolled && !found.scrolled) {
    found = { ...found, scrolled: true }
  }
  return found
}

// isNonToolStartupMenu reports whether text shows a non-tool startup/system
// menu (folder trust, update, login, exit confirmation, onboarding, or model
// migration) where a free-text input box is meaningless and could mis-trigger.
// Tool approvals and AskUserQuestion ALWAYS return false.
export function isNonToolStartupMenu(text: string, agent?: string): boolean {
  if (!text || !text.trim()) return false
  if (asksQuestion(text)) return false
  const opts = choices(text, agent)
  if (opts.some(isAskOption)) return false
  if (agent === 'codex') {
    const cx = codexAsk(text)
    if (cx) return cx.kind === 'trust' || cx.kind === 'update' || cx.kind === 'migration' || cx.kind === 'relogin' || cx.kind === 'notice'
  }
  const pb = promptBlock(text)
  if (pb?.nonToolKind) return true
  if (opts.length === 0 && terminalOnlyStartupReason(text) !== null) return true
  return false
}

// terminalOnlyStartupReason identifies non-menu startup screens (e.g. OAuth
// browser login URL/code prompt or initial provider/API-key setup) that cannot
// be answered with card buttons and require opening the terminal.
export function terminalOnlyStartupReason(text: string): 'relogin' | 'setup' | null {
  if (!text || !text.trim()) return null
  if (terminalReloginRe.test(text)) return 'relogin'
  if (terminalSetupRe.test(text)) return 'setup'
  return null
}

// escActionOf infers the semantic action of the Esc key from the menu footer so
// cards never mislabel "esc back", "esc skip", or "esc later" as "Press Esc to refuse".
export type EscAction = 'back' | 'skip' | 'later' | 'cancel' | 'dismiss' | 'reject' | 'none'
export function escActionOf(text: string, agent?: string): EscAction {
  const rawLines = text.replace(/\r/g, '').split('\n')
  const isAgy = agent === 'agy' || hasAgyTrailingFooter(rawLines)
  const trimmed = isAgy ? trimAgyActiveItemsFooter(rawLines) : rawLines
  // Scope file-edit Esc-disabled detection strictly to the current active
  // bottom dialog block so historical file-edit approvals in scrollback never
  // override the current dialog's footer (e.g. "Esc Later").
  let activeLines: string[]
  const activeMenu = menuAt(trimmed, false, isAgy)
  if (activeMenu.top >= 0) {
    const floor = isAgy ? agyDialogFloor(trimmed, activeMenu.top) : activeDialogFloor(trimmed, activeMenu.top)
    activeLines = trimmed.slice(floor)
  } else {
    const pr = promptRegion(text, agent)
    activeLines = pr.found ? pr.lines : trimmed.slice(-12)
  }
  const activeNonEmpty = activeLines.filter((l) => l.trim().length > 0)
  for (let i = 0; i < activeNonEmpty.length; i++) {
    if (matchWrappedAgyEscDisabledFooter(activeNonEmpty, i)) return 'none'
    const hdr = matchAgyDialogHeaderAt(activeNonEmpty, i)
    if (hdr && hdr.cat === 'file_edit' && /^Accept this file edit\?$/i.test(hdr.canonical)) return 'none'
  }
  const lines = activeLines
    .map((l) => stripBoxLine(l))
    .filter(Boolean)
  const tailLines = lines.slice(-4)
  const tailSoft = tailLines.join(' ')
  const tailCandidates = [tailSoft]
  for (let i = 0; i + 1 < tailLines.length; i++) {
    tailCandidates.push(`${tailLines[i]}${tailLines[i + 1]}`)
  }
  const tailMatches = (re: RegExp) => tailCandidates.some((s) => re.test(s))
  if (tailMatches(/\besc\s+(?:to\s+)?(?:go\s+)?back\b/i)) return 'back'
  if (tailMatches(/\besc\s+(?:to\s+)?skip\b/i)) return 'skip'
  if (tailMatches(/\besc\s+(?:to\s+)?later\b/i)) return 'later'
  if (tailMatches(/\besc\s+(?:to\s+)?dismiss\b/i)) return 'dismiss'
  if (tailMatches(/\besc\s+(?:to\s+)?(?:cancel|close|interrupt)\b/i)) return 'cancel'
  if (tailMatches(/(?:↑\/↓|↑↓)\s+navigate\s*·\s*enter\s+confirm\b/i) && !tailMatches(/\besc\b/i)) return 'none'
  return 'reject'
}

// codexCursor: the choice a Codex question's cursor is on ("› 2. Blue"),
// within its menu's own block; undefined where not told apart.
export function codexCursor(text: string): number | undefined {
  const lines = codexLines(text)
  if (!lines) return undefined
  const { top } = menuAt(lines, true)
  if (top < 0) return undefined
  let n: number | undefined
  for (const l of lines.slice(top)) {
    const m = /^\s*›\s*(\d+)\.\s/.exec(l)
    if (m) {
      if (n !== undefined) return undefined // (two marked: not told apart)
      n = +m[1]
    }
  }
  return n
}

// codexQuestionKey: a Codex question as drawn — its words, which of how
// many, and its choices (normalizing only wrap points the same way Codex menu
// joining does, while preserving in-line whitespace so options like
// "release candidate", "release  candidate", and "releasecandidate" stay
// distinct): one question told from another of the same words. Null: not a
// question told apart.
export function codexQuestionKey(text: string): string | null {
  const a = codexAsk(text)
  if (!a || a.kind !== 'question') return null
  const m = codexMenu(text)
  if (m.top < 0 || !m.out.length) return null
  return [
    a.question.trim(),
    a.index,
    a.total,
    m.out.length,
    ...m.out.map((o) => `${o.key}:${o.exactLabel ?? o.rawLabel ?? o.label}`),
  ].join('\n')
}

// codexSameQuestion reports whether screens a and b show the same Codex
// request_user_input question, tolerating wrap-point differences (including
// mid-word wraps) via menuPromptSame/sameWrappedText while keeping index/total,
// option keys/truncation, and all in-line whitespace strict.
export function codexSameQuestion(a: string, b: string): boolean {
  const qa = codexAsk(a)
  const qb = codexAsk(b)
  if (!qa || !qb || qa.kind !== 'question' || qb.kind !== 'question') return false
  if (qa.index !== qb.index || qa.total !== qb.total) return false
  return menuPromptSame(a, b, 'codex')
}

// isSoftWrapNewline mirrors internal/convo/menu_enter.go: a '\n' that could
// have been introduced by terminal soft-wrapping (not part of a blank line
// '\n\n' and not followed by leading indentation on the next line).
function isSoftWrapNewline(s: string, idx: number): boolean {
  if (idx <= 0 || idx >= s.length - 1 || s[idx] !== '\n') return false
  if (s[idx - 1] === '\n' || s[idx + 1] === '\n') return false
  if (s[idx + 1] === ' ' || s[idx + 1] === '\t') return false
  return true
}

// sameWrappedText mirrors internal/convo/menu_enter.go: a soft-wrap '\n' in
// one multi-line text may match '' or a single ASCII space ' ' in the other,
// while blank lines, leading indentation, and in-line whitespace must match
// strictly.
function sameWrappedText(a: string, b: string): boolean {
  if (a === b) return true
  if (!a || !b) return false
  const visited = new Set<number>()
  const stride = b.length + 1
  const stack: [number, number][] = [[0, 0]]
  while (stack.length) {
    if (visited.size >= 20000) return false
    let [i, j] = stack.pop()!
    while (i < a.length && j < b.length && a[i] !== '\n' && b[j] !== '\n') {
      if (a[i] !== b[j]) break
      i++
      j++
    }
    if (i === a.length && j === b.length) return true
    const key = i * stride + j
    if (visited.has(key)) continue
    visited.add(key)
    if (i < a.length && j < b.length && a[i] === '\n' && b[j] === '\n') {
      stack.push([i + 1, j + 1])
      continue
    }
    if (i < a.length && j < b.length && a[i] === b[j]) stack.push([i + 1, j + 1])
    if (isSoftWrapNewline(a, i)) {
      stack.push([i + 1, j])
      if (j < b.length && b[j] === ' ') {
        stack.push([i + 1, j + 1])
      }
    }
    if (isSoftWrapNewline(b, j)) {
      stack.push([i, j + 1])
      if (i < a.length && a[i] === ' ') {
        stack.push([i + 1, j + 1])
      }
    }
  }
  return false
}

const promptHeaderRe =
  /^(?:(?:allow\s+)?(?:running\s+|run\s+|execute\s+)?this\s+command\??$|run\s+command\??$|would\s+you\s+like\s+to\s+(?:run|make|apply|execute|allow|delete|edit|create|modify|write|read|fetch|search)\b|(?:△\s*)?permission\s+required\b|do\s+you\s+trust\b|accessing\s+workspace:?$|folder\s+access:?$|update\s+available\b|ready\s+to\s+code\?$|exit\s+plan\s+mode\?$|review\s+your\s+answers$|bash\s+command$|(?:edit|write|create|read|delete|update|patch|overwrite)\s+file\b|web(?:fetch|search)\b|mcp\s+tool\b|tool\s+call\b|command\s+approval\b|allow\s+\S+.*\?$)/i

const codexKnownHeaderRe =
  /^(?:would\s+you\s+like\s+to\s+(?:run\s+the\s+following\s+command|make\s+the\s+following\s+edits|proceed|allow\s+.+|grant\s+.+|apply\s+.+)\?$|questions?\s+\d+\/\d+(?:\s+\(\d+\s+unanswered\))?$|folder\s+access:?$|trust\s+this\s+folder\?(?:\s|$)|(?:[✨⚡⬆]\s*)?update\s+available\b|(?:[✨⚡⬆]\s*)?(?:codex\s+just\s+got\s+an\s+upgrade|model\s+migration|new\s+model\s+available|introducing\s+\S.*\bmodel\b)|(?:please\s+(?:sign|log)\s+in(?:\s+again)?|sign\s+in\s+(?:to\s+(?:continue|codex)|with\s+(?:chatgpt|openai|api\s+key|device\s+code|browser)|required|expired)|log\s+in\s+(?:to\s+(?:continue|codex)|again|required)|(?:select|choose)\s+(?:a\s+)?login\s+method)\b)/i

const codexBodyFieldRe = /^(?:\$ |(?:Environment|Reason|Permission rule|Description|Destination):|diff --git |\*\*\* Begin Patch|--- |\+\+\+ )/

const codexQuestionHeaderLineRe = /^questions?\s+(\d+)\/(\d+)(?:\s+\(\d+\s+unanswered\))?\s*$/i
const codexApprovalHeaderRe = /^would\s+you\s+like\s+to\s+(?:run\s+the\s+following\s+command|make\s+the\s+following\s+edits|proceed|allow\s+.+|grant\s+.+|apply\s+.+)\?$/i

function codexLineAttachedToTurnBullet(lines: string[], idx: number): boolean {
  for (let k = idx - 1; k >= 0; k--) {
    const lk = lines[k]
    if (!lk.trim()) return false
    if (!/^(?:  |\t)/.test(lk) && isSolidRuleLine(lk)) return false
    if (isCodexMenuFooterLine(lk) || /^[\s│|]*(?:[↑↓]\s*)?[❯›](?:\s*[↑↓])?\s*[1-9][0-9]?[.)]\s+\S/.test(lk)) return false
    if (/^(?:• |■ |● |⏺ |⎿ )/.test(lk) || (/^(?:❯ |› )/.test(lk) && !menuLine.test(lk))) {
      return true
    }
  }
  return false
}

function codexHasTurnBulletAbove(lines: string[], idx: number): boolean {
  const lim = Math.max(0, idx - 20)
  for (let k = idx - 1; k >= lim; k--) {
    const lk = lines[k]
    if (!lk.trim()) continue
    if (!/^(?:  |\t)/.test(lk) && isSolidRuleLine(lk)) return false
    if (isCodexMenuFooterLine(lk) || /^[\s│|]*(?:[↑↓]\s*)?[❯›](?:\s*[↑↓])?\s*[1-9][0-9]?[.)]\s+\S/.test(lk)) return false
    if (/^(?:• |■ |● |⏺ |⎿ )/.test(lk) || (/^(?:❯ |› )/.test(lk) && !menuLine.test(lk))) {
      return true
    }
    if (!/^(?:  |\t)/.test(lk)) return false
  }
  return false
}

function codexHasBodyAndApprovalAbove(lines: string[], beforeIdx: number): boolean {
  const lim = Math.max(0, beforeIdx - 40)
  let sawBody = false
  for (let j = beforeIdx - 1; j >= lim; j--) {
    const lj = lines[j]
    if (!/^(?:  |\t)/.test(lj) && isSolidRuleLine(lj)) break
    if (/^(?:• |■ |● |⏺ |⎿ |› |❯ )/.test(lj) || isCodexMenuFooterLine(lj)) break
    const clean = stripBoxLine(lj)
    if (!clean) continue
    if (codexBodyFieldRe.test(clean)) {
      sawBody = true
      continue
    }
    if (sawBody) {
      if (codexApprovalHeaderRe.test(clean)) return true
      if (j + 1 < beforeIdx) {
        const nextClean = stripBoxLine(lines[j + 1])
        if (nextClean && codexApprovalHeaderRe.test(`${clean} ${nextClean}`)) return true
      }
    }
  }
  return false
}

function menuSubjectOf(lines: string[], top: number, codex: boolean): string {
  let end = top
  if (codex) {
    while (end > 0 && isCodexScrollArrow(lines[end - 1])) end--
    let turnBound = 0
    let topHeader = -1
    let topHeaderIsQuestion = false
    let topHeaderQIdx = 0
    let topHeaderQTotal = 0
    let sawBodyAboveTopHeader = false
    let sawBlankSinceTopHeader = false
    for (let i = end - 1; i >= 0; i--) {
      const l = lines[i]
      const trimmed = l.trim()
      if (!/^(?:  |\t)/.test(l) && isSolidRuleLine(l)) {
        turnBound = i + 1
        break
      }
      if (/^(?:• |■ |● |⏺ |⎿ )/.test(l) || (/^(?:❯ |› )/.test(l) && !menuLine.test(l))) {
        turnBound = i + 1
        break
      }
      if (topHeader >= 0) {
        if (isCodexMenuFooterLine(l) || /^(?:› |❯ )/.test(l)) {
          turnBound = i + 1
          break
        }
        if (
          /^[\s│|]*(?:[↑↓]\s*)?[❯›](?:\s*[↑↓])?\s*[1-9][0-9]?[.)]\s+\S/.test(l) &&
          !codexHasBodyAndApprovalAbove(lines, i)
        ) {
          turnBound = i + 1
          break
        }
      }
      if (!trimmed) {
        if (topHeader >= 0) sawBlankSinceTopHeader = true
        continue
      }
      if (isDecorativeLine(l)) continue
      const clean = stripBoxLine(l)
      if (/^implement\s+this\s+plan\?$/i.test(clean)) {
        turnBound = 0
        topHeader = -1
        break
      }
      if (topHeader >= 0 && codexBodyFieldRe.test(clean)) {
        sawBodyAboveTopHeader = true
      }
      let matchedHeader = false
      let isQ = false
      let qIdx = 0
      let qTotal = 0
      if (codexKnownHeaderRe.test(clean)) {
        matchedHeader = true
        const qm = codexQuestionHeaderLineRe.exec(clean)
        if (qm) {
          isQ = true
          qIdx = +qm[1]
          qTotal = +qm[2]
        }
      } else if (i + 1 < end) {
        const nextClean = stripBoxLine(lines[i + 1])
        if (nextClean && codexKnownHeaderRe.test(`${clean} ${nextClean}`)) {
          matchedHeader = true
          const qm = codexQuestionHeaderLineRe.exec(`${clean} ${nextClean}`)
          if (qm) {
            isQ = true
            qIdx = +qm[1]
            qTotal = +qm[2]
          }
        }
      }
      if (matchedHeader) {
        if (topHeader < 0) {
          topHeader = i
          topHeaderIsQuestion = isQ
          topHeaderQIdx = qIdx
          topHeaderQTotal = qTotal
          sawBodyAboveTopHeader = false
          sawBlankSinceTopHeader = false
        } else if (
          isQ &&
          topHeaderIsQuestion &&
          !codexLineAttachedToTurnBullet(lines, i) &&
          !(codexHasTurnBulletAbove(lines, i) && (sawBlankSinceTopHeader || (qTotal === topHeaderQTotal && qIdx < topHeaderQIdx)))
        ) {
          topHeader = i
          topHeaderQIdx = qIdx
          topHeaderQTotal = qTotal
          sawBodyAboveTopHeader = false
          sawBlankSinceTopHeader = false
        } else if (!isQ && !codexLineAttachedToTurnBullet(lines, i) && (!topHeaderIsQuestion || sawBodyAboveTopHeader)) {
          topHeader = i
          topHeaderIsQuestion = false
          topHeaderQIdx = 0
          topHeaderQTotal = 0
          sawBodyAboveTopHeader = false
          sawBlankSinceTopHeader = false
        }
      }
    }
    let start = turnBound
    if (topHeader >= 0) {
      let bodyAbove = false
      for (let j = turnBound; j < topHeader; j++) {
        if (codexBodyFieldRe.test(stripBoxLine(lines[j]))) {
          bodyAbove = true
          break
        }
      }
      if (!bodyAbove) start = topHeader
    }
    const stripBoxSides = (l: string): string => {
      const m = /^[ \t]*│(.*?)│[ \t]*$/.exec(l)
      return m ? m[1] : l
    }
    const leadingSpaces = (s: string): number => {
      let n = 0
      while (n < s.length && s[n] === ' ') n++
      return n
    }
    const stripUpToSpaces = (s: string, n: number): string => {
      let k = 0
      while (k < s.length && k < n && s[k] === ' ') k++
      return s.slice(k)
    }
    const out: string[] = []
    let inCmdBody = false
    let cmdMargin = 0
    let pendingBlanks = 0
    for (const l of lines.slice(start, end)) {
      const t = l.trim()
      if (inCmdBody) {
        if (codexElideRe.test(t)) {
          inCmdBody = false
          pendingBlanks = 0
          out.push(t)
          continue
        }
        if (!t) {
          pendingBlanks++
          continue
        }
        if (isDecorativeLine(l)) continue
        while (pendingBlanks > 0) {
          out.push('')
          pendingBlanks--
        }
        const raw = stripBoxSides(l)
        out.push(stripUpToSpaces(raw, cmdMargin).replace(/[ \t]+$/, ''))
        continue
      }
      if (!t || isDecorativeLine(l)) continue
      const raw = stripBoxSides(l)
      const clean = stripBoxLine(l)
      if (!clean) continue
      if (clean.startsWith('$ ')) {
        inCmdBody = true
        cmdMargin = leadingSpaces(raw)
        pendingBlanks = 0
        out.push(stripUpToSpaces(raw, cmdMargin).replace(/[ \t]+$/, ''))
      } else {
        out.push(clean)
      }
    }
    return out.join('\n')
  }
  let bound = 0
  let permHeadBound = -1
  let seenContent = false
  for (let i = end - 1; i >= 0; i--) {
    const l = lines[i]
    const trimmed = l.trim()
    if (/^(?:● |⏺ |⎿ )/.test(l) || (/^(?:❯ |› )/.test(l) && !menuLine.test(l))) {
      if (seenContent) {
        bound = i + 1
        break
      }
      continue
    }
    if (
      permHeadBound >= 0 &&
      (menuLine.test(l) ||
        isAskKeyHintLine(trimmed) ||
        isCompleteFooter(trimmed) ||
        /^(?:do you want to|would you like to|allow\s+\S|run\s+(?:this\s+)?command\??$)\b.*[?？]\s*$/i.test(trimmed))
    ) {
      if (isRuleInsideHeredoc(lines, i, end, 0)) continue
      bound = i + 1
      break
    }
    if (!/^(?:  |\t)/.test(l) && isSolidRuleLine(l)) {
      if (seenContent) {
        if (isRuleInsideHeredoc(lines, i, end, 0)) continue
        bound = i + 1
        break
      }
      continue
    }
    if (!trimmed || isDecorativeLine(l)) continue
    seenContent = true
    const clean = stripBoxLine(l)
    const leadSpaces = /^ */.exec(l)![0].length
    if (leadSpaces <= 1 && /^implement\s+this\s+plan\?$/i.test(clean)) {
      bound = 0
      permHeadBound = -1
      break
    }
    if (leadSpaces <= 1 && promptHeaderRe.test(clean)) {
      if (isRuleInsideHeredoc(lines, i, end, 0)) continue
      permHeadBound = i
      continue
    }
  }
  if (permHeadBound >= 0 && permHeadBound >= bound) bound = permHeadBound
  return lines
    .slice(bound, end)
    .filter((l) => {
      const t = l.trim()
      return t && !isDecorativeLine(l)
    })
    .map((l) => stripBoxLine(l))
    .filter(Boolean)
    .join('\n')
}

function agyDialogFloor(lines: string[], top: number): number {
  if (top <= 0 || !lines.length) return 0
  let bound = 0
  let hasRuleBound = false
  let permHeadIdx = -1
  let hasPreviewBelowHead = false
  let boxDepth = 0
  let seenContent = false
  for (let i = top - 1; i >= 0; i--) {
    const l = lines[i]
    const trimmed = l.trim()
    if (/^[ \t]*[╰└][─━]/.test(l)) {
      boxDepth++
      continue
    }
    if (/^[ \t]*[╭┌][─━]/.test(l)) {
      if (boxDepth > 0) {
        boxDepth--
        continue
      }
      bound = i
      hasRuleBound = true
      break
    }
    if (boxDepth > 0) continue
    const indented = /^(?:  |\t)/.test(l)
    if (/^(?:● |⏺ |⎿ )/.test(l) || (/^(?:❯ |› )/.test(l) && !menuLine.test(l))) {
      if (seenContent) {
        bound = i + 1
        break
      }
      continue
    }
    if (/^[ \t]*(?:─+[ \t]*)?Question(?:[ \t]+\d+\s*\/\s*\d+)?(?:[ \t]*─+|[ \t]*[:：].*)?[ \t]*$/i.test(trimmed)) {
      seenContent = true
      continue
    }
    if (!indented && isSolidRuleLine(l)) {
      if (seenContent) {
        if (isRuleInsideHeredoc(lines, i, top, 0)) continue
        bound = i + 1
        hasRuleBound = true
        break
      }
      continue
    }
    if (seenContent && (menuLine.test(l) || submitRowRe.test(l) || isAgyCompleteFooter(trimmed) || isAskKeyHintLine(trimmed) || isCompleteFooter(trimmed))) {
      if (!isRuleInsideHeredoc(lines, i, top, 0)) {
        bound = i + 1
        break
      }
    }
    if (!trimmed || isDecorativeLine(l) || isBoxLine(l)) continue
    const unboxed = stripAgyBoxSides(l)
    const clean = unboxed.trim()
    const leadSpaces = /^ */.exec(unboxed)![0].length
    if (permHeadIdx < 0 && leadSpaces <= 1 && !isRuleInsideHeredoc(lines, i, top, 0)) {
      const m = matchAgyDialogHeaderAt(lines.slice(0, top), i)
      if (m) {
        permHeadIdx = i
        hasPreviewBelowHead = seenContent && m.span === 1
        seenContent = true
        continue
      }
    }
    if (!/^Confirm the command is safe to run outside the sandbox\.?$/i.test(clean)) {
      seenContent = true
    }
  }
  if (!hasRuleBound && permHeadIdx >= bound && hasPreviewBelowHead) {
    return permHeadIdx
  }
  return bound
}

// agySubjectOf extracts an agy dialog's subject WITHOUT truncating away the
// command/file/URL preview sitting above "Run this command?" or other headers.
function agySubjectOf(lines: string[], top: number): string {
  const bound = agyDialogFloor(lines, top)
  return lines
    .slice(bound, top)
    .filter((l) => {
      const t = l.trim()
      return t && !isDecorativeLine(l) && !isBoxLine(l)
    })
    .map((l) => stripBoxLine(l))
    .filter(Boolean)
    .join('\n')
}

// menuPromptSame mirrors Go's MenuPromptSameFor: compares two screens of the
// same agent's menu allowing whitespace differences ONLY at '\n' wrap points
// (both subject and option labels), while staying strict on option count,
// option numbers, truncation state, and all in-line whitespace.
export function menuPromptSame(a: string, b: string, agent?: string): boolean {
  const codex = agent === 'codex'
  const parse = (text: string) => {
    if (agent === 'opencode') {
      const oc = openCodeHorizontalMenu(text)
      if (oc) return { opts: oc.out, subject: oc.subject }
      const lines = text.replace(/\x00/g, '').replace(/\r/g, '').replace(/\x1b\[[0-9;:]*m/g, '').replace(/\n+$/, '').split('\n')
      const m = openCodeNumberedMenu(lines, true)
      if (!m) return null
      return { opts: m.out, subject: m.subject }
    }
    if (codex) {
      const cx = codexLinesWithFooter(text)
      if (!cx) return null
      const m = menuAt(cx.lines, true, false, cx.footer, cx.scrolled)
      if (m.top < 0 || !m.out.length) return null
      return { opts: m.out, subject: menuSubjectOf(cx.lines, m.top, true) }
    }
    if (agent === 'agy') {
      const rawLines = text.replace(/\x00/g, '').replace(/\r/g, '').replace(/\x1b\[[0-9;:]*m/g, '').replace(/\n+$/, '').split('\n')
      const trimmed = trimAgyActiveItemsFooter(rawLines)
      const tryLines = (ls: string[]) => {
        if (isAgySubagentOrAgentView(ls) || hasAgyExpandedView(ls) || hasAgyAmendInputBelowOptions(ls)) return null
        const m = menuAt(ls, false, true, undefined, false, true)
        if (m.top < 0 || !m.out.length) return null
        return { opts: m.out, subject: agySubjectOf(ls, m.top) }
      }
      if (trimmed.length < rawLines.length) {
        if (isAgySubagentOrAgentView(trimmed) || hasAgyExpandedView(trimmed) || hasAgyAmendInputBelowOptions(trimmed)) return null
        const res = tryLines(trimmed)
        if (res) return res
      }
      return tryLines(rawLines)
    }
    const lines = text.replace(/\r/g, '').replace(/\x1b\[[0-9;:]*m/g, '').replace(/\n+$/, '').split('\n')
    const m = menuAt(lines, false, false, undefined, false, false)
    if (m.top < 0 || !m.out.length) return null
    return { opts: m.out, subject: menuSubjectOf(lines, m.top, false) }
  }
  const pa = parse(a)
  const pb = parse(b)
  if (!pa || !pb || pa.opts.length !== pb.opts.length) return false
  for (let i = 0; i < pa.opts.length; i++) {
    if (pa.opts[i].key !== pb.opts[i].key) return false
    if (!!pa.opts[i].truncated !== !!pb.opts[i].truncated) return false
    const la = pa.opts[i].wrappedLabel ?? pa.opts[i].rawLabel ?? pa.opts[i].label
    const lb = pb.opts[i].wrappedLabel ?? pb.opts[i].rawLabel ?? pb.opts[i].label
    if (!la || !sameWrappedText(la, lb)) return false
  }
  return sameWrappedText(pa.subject, pb.subject)
}

// A Codex question's choices: each one's label and description, drawn in
// two columns, the descriptions all at one column (the longest label's end
// and two spaces): the column where every choice with two parts has a run
// of spaces ending, else each split at its first run of two or more.
export function codexOptions(labels: string[]): { label: string; desc?: string }[] {
  // (Columns as the terminal draws them: a wide character, Chinese say, takes two.)
  const ends = (s: string) => {
    const out = new Map<number, number>() // column → index in s, where a run of two or more spaces ends
    let col = 0
    let run = 0
    let i = 0
    for (const ch of s) {
      if (ch === ' ') run++
      else {
        if (run >= 2 && col > run) out.set(col, i)
        run = 0
      }
      col += cols(ch)
      i += ch.length
    }
    return out
  }
  const all = labels.map(ends)
  const two = all.filter((e) => e.size)
  let col = -1
  if (two.length > 1) for (const c of two[0].keys()) if (two.every((e) => e.has(c))) col = Math.max(col, c)
  return labels.map((s, k) => {
    const at = col > 0 ? all[k].get(col) : undefined
    if (at !== undefined) return { label: s.slice(0, at).trimEnd(), desc: s.slice(at) }
    const m = /^(.*?\S)\s{2,}(\S.*)$/.exec(s)
    return m ? { label: m[1], desc: m[2] } : { label: s }
  })
}

// cols: the columns a terminal draws a character in: two for East Asian
// wide and full-width ones and emoji shown as pictures (a flag, two in
// all), none for a mark put on the one before (not one beside it), else one.
function cols(ch: string): number {
  const c = ch.codePointAt(0)!
  if (c < 0x20 || (c >= 0x7f && c <= 0x9f) || c === 0xad) return 0
  if (/[\p{Mn}\p{Me}]/u.test(ch)) return 0 // (not a spacing mark, Mc: that takes its column)
  if (/[\u200b-\u200f\u2060\ufeff]/u.test(ch)) return 0 // (zero-width space, joiners, marks)
  if (c >= 0x1f1e6 && c <= 0x1f1ff) return 1 // (a flag's two halves, two columns between them)
  if (/\p{Emoji_Presentation}/u.test(ch)) return 2
  return (c >= 0x1100 && c <= 0x115f) || (c >= 0x2e80 && c <= 0x303e) || (c >= 0x3041 && c <= 0x33ff) || (c >= 0x3400 && c <= 0x4dbf) ||
    (c >= 0x4e00 && c <= 0x9fff) || (c >= 0xa000 && c <= 0xa4cf) || (c >= 0xac00 && c <= 0xd7a3) || (c >= 0xf900 && c <= 0xfaff) ||
    (c >= 0xfe30 && c <= 0xfe4f) || (c >= 0xff00 && c <= 0xff60) || (c >= 0xffe0 && c <= 0xffe6) || (c >= 0x20000 && c <= 0x3fffd)
    ? 2
    : 1
}

// The lines of the question an agent is asking, as its screen draws them: from
// the rule over the prompt to its key hints, without the conversation above it
// or the input box and status bar under it. Shown in an answer card when the
// prompt could not be told apart: the person reads the prompt, not the whole
// pane. With no menu found, only Claude Code's input box and status bar at the
// bottom are dropped.
export function promptRegionLines(text: string): string[] {
  return promptRegion(text).lines
}

// promptRegion is promptRegionLines, and whether a prompt was found in the
// screen at all (when not, lines is the whole screen).
export function promptRegion(text: string, agent?: string): { lines: string[]; found: boolean } {
  const rawAll = text.replace(/\r/g, '').split('\n')
  const all = agent === 'agy' || hasAgyTrailingFooter(rawAll) ? trimAgyActiveItemsFooter(rawAll) : rawAll
  // The prompt ends at its key hints: the last such line on the screen, so a
  // hint-like line in a command or an option above it does not end it early,
  // and what is under it (the input box, the status bar) is dropped without
  // reading it, so a "❯" or a rule there cannot be taken for the prompt's.
  const f = lastFooter(all)
  if (f === -1) {
    const lines = withoutInputBox(all)
    const { top } = menuAt(lines)
    if (top < 0) return { lines, found: false }
    return { lines: lines.slice(ruleAbove(lines, top)), found: true }
  }
  const lines = all.slice(0, f.end)
  const { top } = menuAt(lines)
  return { lines: lines.slice(top >= 0 ? ruleAbove(lines, top) : Math.max(0, f.end - 1 - 40)), found: top >= 0 }
}

// ruleAbove is where a prompt whose menu starts at top begins: the rule above
// it drawn across the whole screen (a rule inside a command is drawn inside
// its box, so it is narrower), or the top of the screen when that scrolled off.
function ruleAbove(lines: string[], top: number): number {
  let widest = 0
  for (const l of lines) widest = Math.max(widest, textCols(l.trimEnd()))
  let sawAgyCue = false
  let firstAgyRule = -1
  for (let i = top - 1; i >= 0 && top - i <= 200; i--) {
    const l = lines[i]
    if (agyConfirmCueRe.test(l)) sawAgyCue = true
    if (isUnindentedSolidPureRule(l)) {
      if (textCols(l.trimEnd()) >= widest) return i
      if (sawAgyCue && firstAgyRule < 0 && textCols(l.trimEnd()) >= 12) {
        firstAgyRule = i
        break
      }
    }
    if (sawAgyCue && (/^(?:● |⏺ |• |■ )/.test(l) || menuLine.test(l) || isAgyCompleteFooter(l.trim()))) {
      break
    }
  }
  if (firstAgyRule >= 0) return firstAgyRule
  return activeDialogFloor(lines, top)
}

function isAgyCompleteFooter(t: string): boolean {
  if (!t || t.includes('❯') || t.includes('›')) return false
  if (isAgyEscDisabledFooter(t)) return true
  return isStrictMenuKeyHintLine(t) && /\b(?:esc|enter)\b/i.test(t)
}

// A key hint: "esc to cancel", "Tab to amend", "↑/↓ to navigate",
// "shift+tab to cycle", "Tab/Arrow keys to navigate", "ctrl+x r to report
// unwanted prompt": a key, a "/" alternative and "keys", or a chord's second
// key, then "to" and what it does ("enter the room to see" is not one). A footer line is made of these
// alone, joined by "·".
const footerKey = String.raw`(?:esc|enter|tab|space|shift\+tab|ctrl\+\w+|alt\+\w+|[↑↓←→]+(?:\/[↑↓←→]+)?)`
const footerAction = String.raw`(?:cancel|close|skip|later|go\s+back|back|dismiss|interrupt|exit|quit|select|confirm|continue|submit(?:\s+(?:all|answer))?|choose|pick|navigate(?:\s+questions)?|switch(?:\s+questions)?|move|amend|add\s+notes|toggle(?:\s+[\w-]+)?|cycle(?:\s+[\w-]+)?|approve(?:\s+with\s+this\s+feedback)?|edit(?:\s+in\s+vim)?|expand|hide|view(?:\s+all)?|report(?:\s+unwanted\s+prompt)?|manage)`
const footerHint = new RegExp(String.raw`^(?:${footerKey}(?:\/[\w↑↓←→]+)?(?:\s+(?:keys|[a-z]|\w+\+\w+))?|n)\s+to\s+${footerAction}$`, 'i')

function isCompleteFooter(s: string): boolean {
  const t = s.trim()
  if (!t || t.includes('❯') || /^[·•]|[·•]$/.test(t)) return false
  const segs = t.split(/\s*[·•]\s*/)
  return segs.length > 0 && segs.every((seg) => footerHint.test(seg)) && segs.some((seg) => /^(?:esc|enter)\s/i.test(seg))
}

// lastFooter finds the last footer line (a wrapped one's continuation lines
// included) and returns the line after it.
function lastFooter(lines: string[]): { end: number } | -1 {
  // A footer wraps only when its next word does not fit on the row, so a
  // short line under a footer that has room to spare ("Working tree clean")
  // is not more of it. The screen is as wide as its rules (drawn across it),
  // or, with none, at least its widest line.
  let widest = 0
  let ruleCols = 0
  for (const l of lines) {
    const w = textCols(l.trimEnd())
    widest = Math.max(widest, w)
    if (/^─{8,}$/.test(l.trim())) ruleCols = Math.max(ruleCols, w)
  }
  if (ruleCols > 0) widest = ruleCols
  for (let i = lines.length - 1; i >= 0; i--) {
    const t = lines[i].trim()
    if (!t) continue
    if (isCompleteFooter(t) || isAgyCompleteFooter(t)) return { end: i + 1 }
    if (lines[i].includes('❯') || menuLine.test(lines[i])) continue
    if (matchWrappedAgyEscDisabledFooter(lines, i)) return { end: i + 1 }
    const wrappedAsk = joinWrappedAskHintEnd(lines, i)
    if (wrappedAsk && wrappedAsk.start < i) return { end: i + 1 }
    // "Esc to cancel · ctrl+x r to report" / "unwanted prompt":
    // a footer wrapped onto a second line on a narrow screen.
    if (i > 0 && !lines[i - 1].includes('❯') && !menuLine.test(lines[i - 1])) {
      const prev = lines[i - 1].trim()
      if (prev) {
        const joined = `${prev} ${t}`
        if (
          !isAskKeyHintLine(prev) &&
          isCompleteFooter(joined) &&
          (!isCompleteFooter(prev) ||
            (/^[\w-]+(?:\s+[\w-]+)*$/.test(t) && textCols(lines[i - 1].trimEnd()) + 1 + textCols(t.split(/\s+/)[0]) > widest))
        ) {
          return { end: i + 1 }
        }
      }
    }
  }
  return -1
}

// withoutInputBox drops Claude Code's input box (a "❯" line between two rules)
// and the status lines under it from the bottom of a screen with no key hints,
// so its "❯" is not taken for a menu cursor and the status bar never reaches the card.
function withoutInputBox(lines: string[]): string[] {
  let widest = 0
  for (const l of lines) widest = Math.max(widest, textCols(l.trimEnd()))
  const fullRule = (l: string) => isUnindentedSolidPureRule(l) && textCols(l.trimEnd()) >= widest
  let last = lines.length - 1
  while (last >= 0 && lines[last].trim() === '') last--
  for (let i = last; i >= 1 && last - i <= 12; i--) {
    // (Its rules start at the left edge and span the screen; a rule drawn in a
    // command is indented or narrower, so a "❯" line between those is the
    // command's text, not the input box.)
    if (/^\s*❯/.test(lines[i]) && fullRule(lines[i - 1]) && lines.slice(i + 1, i + 4).some(fullRule)) {
      let cut = i - 1
      while (cut > 0 && lines[cut - 1].trim() === '') cut--
      return lines.slice(0, cut)
    }
  }
  return lines
}

export interface DialogReadiness {
  ready: boolean
  reason?: string
  choices: Choice[]
  selected: number
  subject?: string
}

// checkDialogReady mirrors Go's convo.CheckDialogReady(agent, rawScreen):
// strict fail-closed dialog readiness verification across the 5 supported agents.
// Empty or unknown agent names fail closed with reason='unsupported_agent'.
export function checkDialogReady(agent: string, rawScreen: string): DialogReadiness {
  const notReady = (reason: string): DialogReadiness => ({ ready: false, reason, choices: [], selected: -1 })
  const ag = (agent ?? '').trim().toLowerCase()
  if (ag !== 'claude' && ag !== 'codex' && ag !== 'opencode' && ag !== 'agy' && ag !== 'devin') {
    return notReady('unsupported_agent')
  }
  const cleanRaw = rawScreen.replace(/\x00/g, '').replace(/\r/g, '')
  const plain = cleanRaw.replace(/\x1b\[[0-9;:]*m/g, '')
  if (!plain.trim()) return notReady('empty_screen')
  const lines = plain.replace(/\n+$/, '').split('\n')

  if (ag === 'codex') {
    const cx = codexLinesWithFooter(plain)
    if (!cx) return notReady('codex_invalid_tail')
    if (!cx.footer.trim()) return notReady('codex_missing_footer')
    const m = menuAt(cx.lines, true, false, cx.footer, cx.scrolled, true)
    if (m.top < 0 || m.out.length < 2 || m.selected < 0) return notReady('codex_menu_unreadable')
    const subject = menuSubjectOf(cx.lines, m.top, true)
    if (!subject.trim()) return notReady('codex_missing_subject')
    return {
      ready: true,
      choices: m.out,
      selected: m.selected,
      subject,
    }
  }

  if (ag === 'claude') {
    const m = menuAt(lines, false, false, undefined, false, true)
    if (m.top < 0 || m.out.length < 2 || m.selected < 0) {
      const loose = menuAt(lines, false, false, undefined, false, false)
      if (loose.top >= 0 && loose.out.length >= 2) return notReady('claude_missing_footer')
      return notReady('claude_dialog_not_ready')
    }
    return {
      ready: true,
      choices: m.out,
      selected: m.selected,
      subject: menuSubjectOf(lines, m.top, false),
    }
  }

  if (ag === 'opencode') {
    const oc = openCodeHorizontalMenu(cleanRaw)
    if (oc && oc.out.length >= 2 && oc.selected >= 0) {
      return { ready: true, choices: oc.out, selected: oc.selected, subject: oc.subject }
    }
    const m = openCodeNumberedMenu(lines, true)
    if (m) {
      return {
        ready: true,
        choices: m.out,
        selected: m.selected,
        subject: m.subject,
      }
    }
    return notReady('opencode_dialog_not_ready')
  }

  if (ag === 'agy') {
    const trimmed = trimAgyActiveItemsFooter(lines)
    const checkLines = (ls: string[]): DialogReadiness | null => {
      if (isAgySubagentOrAgentView(ls)) return notReady('agy_subagent_view')
      if (hasAgyExpandedView(ls)) return notReady('agy_expanded_view')
      if (hasAgyAmendInputBelowOptions(ls)) return notReady('agy_amend_active')
      const m = menuAt(ls, false, true, undefined, false, true)
      if (m.top < 0 || m.out.length < 2 || m.selected < 0) return null
      return {
        ready: true,
        choices: m.out,
        selected: m.selected,
        subject: agySubjectOf(ls, m.top),
      }
    }
    if (trimmed.length < lines.length) {
      const res = checkLines(trimmed)
      if (res) return res
    }
    const res = checkLines(lines)
    if (res) return res
    return notReady('agy_dialog_not_ready')
  }

  const dv = devinAsk(plain)
  if (!dv || dv.options.length < 2 || dv.selected < 0) return notReady('devin_dialog_not_ready')
  return {
    ready: true,
    choices: dv.options,
    selected: dv.selected,
    subject: [dv.kind, dv.title, ...dv.lines].filter(Boolean).join('\n'),
  }
}

// textCols: the columns a terminal draws a line of text in.
// A character sequence a terminal draws as one emoji: two joined by a
// zero-width joiner, or one ended by the emoji variation selector or a skin
// tone. It takes two columns, not the sum of its parts. A joiner joins only
// when an emoji follows it: "☀" and a stray joiner, or a joiner and an accent,
// is still one column.
const emojiCluster = /\u200d\p{Extended_Pictographic}|\ufe0f|[\u{1f3fb}-\u{1f3ff}]/u
const graphemes: Intl.Segmenter | null = typeof Intl !== 'undefined' && 'Segmenter' in Intl ? new Intl.Segmenter(undefined, { granularity: 'grapheme' }) : null

export function textCols(s: string): number {
  let n = 0
  if (graphemes && /[\u200d\ufe0f\u{1f3fb}-\u{1f3ff}]/u.test(s)) {
    for (const { segment } of graphemes.segment(s)) {
      if (emojiCluster.test(segment) && /\p{Extended_Pictographic}/u.test(segment)) n += 2
      else for (const ch of segment) n += cols(ch)
    }
    return n
  }
  for (const ch of s) n += cols(ch)
  return n
}
