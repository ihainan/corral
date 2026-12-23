// Pure A/B/C three-tier slash command classifier and approval UI helpers for
// Antigravity CLI (`agy`) Chat Mode.

export type AgyRunsKind = 'ctx' | 'model' | 'effort' | 'mode' | 'side'

export type AgySlashRoute =
  | { tier: 'A'; action: 'open_runs'; kind: AgyRunsKind }
  | { tier: 'A'; action: 'pick_model'; model: string }
  | { tier: 'A'; action: 'pick_effort'; effort: 'none' | 'low' | 'medium' | 'high' | 'xhigh' | 'max' }
  | { tier: 'A'; action: 'invalid_effort'; rawArg: string }
  | { tier: 'A'; action: 'pick_mode'; mode: 'auto' | 'plan' | 'default' | 'acceptEdits' }
  | { tier: 'A'; action: 'invalid_mode'; rawArg: string }
  | { tier: 'A'; action: 'host_history' }
  | { tier: 'A'; action: 'rewind_hint' }
  | { tier: 'B'; command: string; commandName: '/clear' | '/new' | '/compact' | '/rename'; rebindAfter: boolean }
  | { tier: 'C' }
  | { tier: 'passthrough' }

const VALID_AGY_EFFORTS = new Set(['none', 'low', 'medium', 'high', 'xhigh', 'max'] as const)

const AGY_MODE_MAP: Record<string, 'auto' | 'plan' | 'default' | 'acceptEdits'> = {
  auto: 'auto',
  plan: 'plan',
  default: 'default',
  'accept-edits': 'acceptEdits',
  acceptedits: 'acceptEdits',
}

const TIER_A_CTX_COMMANDS = new Set(['/usage', '/credits', '/quota', '/context', '/stats', '/status'])
const TIER_A_SIDE_COMMANDS = new Set(['/tasks', '/agents'])

export function classifyAgySlashCommand(rawText: string): AgySlashRoute {
  const trimmed = rawText.trim()
  if (!trimmed.startsWith('/')) {
    return { tier: 'passthrough' }
  }
  // Multi-line text is never a pure slash command.
  if (trimmed.includes('\n') || trimmed.includes('\r')) {
    return { tier: 'passthrough' }
  }
  const spaceIdx = trimmed.search(/\s/)
  const cmd = (spaceIdx < 0 ? trimmed : trimmed.slice(0, spaceIdx)).toLowerCase()
  const arg = spaceIdx < 0 ? '' : trimmed.slice(spaceIdx).trim()

  if (cmd === '/model' || cmd === '/switch') {
    if (!arg) return { tier: 'A', action: 'open_runs', kind: 'model' }
    return { tier: 'A', action: 'pick_model', model: arg }
  }

  if (cmd === '/effort' || cmd === '/thinking') {
    if (!arg) return { tier: 'A', action: 'open_runs', kind: 'effort' }
    const norm = arg.toLowerCase()
    if (VALID_AGY_EFFORTS.has(norm as 'none' | 'low' | 'medium' | 'high' | 'xhigh' | 'max')) {
      return {
        tier: 'A',
        action: 'pick_effort',
        effort: norm as 'none' | 'low' | 'medium' | 'high' | 'xhigh' | 'max',
      }
    }
    return { tier: 'A', action: 'invalid_effort', rawArg: arg }
  }

  if (cmd === '/mode') {
    if (!arg) return { tier: 'A', action: 'open_runs', kind: 'mode' }
    const mapped = AGY_MODE_MAP[arg.toLowerCase()]
    if (mapped) {
      return { tier: 'A', action: 'pick_mode', mode: mapped }
    }
    return { tier: 'A', action: 'invalid_mode', rawArg: arg }
  }

  if (cmd === '/plan') {
    // Bare `/plan` switches mode; `/plan <task description>` passes through as a normal prompt.
    if (!arg) return { tier: 'A', action: 'pick_mode', mode: 'plan' }
    return { tier: 'passthrough' }
  }

  if (!arg && cmd === '/auto') {
    return { tier: 'A', action: 'pick_mode', mode: 'auto' }
  }

  if (!arg && cmd === '/default') {
    return { tier: 'A', action: 'pick_mode', mode: 'default' }
  }

  if (!arg && cmd === '/accept-edits') {
    return { tier: 'A', action: 'pick_mode', mode: 'acceptEdits' }
  }

  if (!arg && TIER_A_CTX_COMMANDS.has(cmd)) {
    return { tier: 'A', action: 'open_runs', kind: 'ctx' }
  }

  if (!arg && TIER_A_SIDE_COMMANDS.has(cmd)) {
    return { tier: 'A', action: 'open_runs', kind: 'side' }
  }

  if (!arg && (cmd === '/resume' || cmd === '/conversations')) {
    return { tier: 'A', action: 'host_history' }
  }

  if (!arg && cmd === '/undo') {
    return { tier: 'A', action: 'rewind_hint' }
  }

  // Tier B: Headless command + immediate session rebind for /clear and /new.
  if (!arg && (cmd === '/clear' || cmd === '/new' || cmd === '/compact')) {
    return {
      tier: 'B',
      command: cmd,
      commandName: cmd,
      rebindAfter: cmd === '/clear' || cmd === '/new',
    }
  }
  if (cmd === '/rename' && arg.length > 0) {
    return {
      tier: 'B',
      command: `/rename ${arg}`,
      commandName: '/rename',
      rebindAfter: false,
    }
  }

  return { tier: 'C' }
}

const AGY_SEC_WARN_RES = [
  /^(?:(?:🔓|⚠)\uFE0F?\s*)?Allow sandbox bypass for command execution\?$/i,
  /^(?:(?:🔓|⚠)\uFE0F?\s*)?Confirm the command is safe to run outside the sandbox\.?$/i,
  /^(?:(?:🔓|⚠)\uFE0F?\s*)?Reason:\s*outside workspace\b/i,
  /^(?:(?:🔓|⚠)\uFE0F?\s*)?Allow administrator elevation\?$/i,
]

function isAgySecWarnCandidate(raw: string): string | null {
  if (/^(?:● |⏺ |• |■ |⎿ )/.test(raw)) return null
  if (AGY_WRITEIN_NUM_ROW_RE.test(raw) || AGY_WRITEIN_SUBMIT_ROW_RE.test(raw) || AGY_WRITEIN_YOUR_ANSWER_RE.test(raw)) return null
  if (AGY_WRITEIN_DECOR_RE.test(raw) || AGY_FOOTER_RULE_RE.test(raw)) return null
  const clean = raw.replace(/^[\s│|]+|[\s│|]+$/g, '').replace(/\s+/g, ' ').trim()
  if (!clean) return null
  if (clean.startsWith('```') || clean.startsWith('~~~')) return null
  if (/^(?:>|!|❯|›)(?:\s|$)/.test(clean)) return null
  return clean
}

function matchAgySecWarnText(s: string): boolean {
  return AGY_SEC_WARN_RES.some((re) => re.test(s))
}

// Client-side fallback for extracting prominent ToolConfirmationModel security
// warnings from screen.text when the server did not include security_warning.
// Supports 1-2 line soft (" ") and mid-word hard ("") wrapping on 36-48 col
// terminals without crossing numbered options, input lines, code fences, or
// turn boundaries.
export function extractAgySecurityWarning(text: string | undefined): string {
  if (!text) return ''
  const lines = extractAgyActiveDialogLines(text.replace(/\r/g, ''))
  const out: string[] = []
  const seen = new Set<string>()
  const add = (s: string) => {
    const norm = s.replace(/\s+/g, ' ').trim()
    if (!norm) return
    const k = norm.toLowerCase()
    if (!seen.has(k)) {
      seen.add(k)
      out.push(norm)
    }
  }
  for (let i = 0; i < lines.length; i++) {
    const a = isAgySecWarnCandidate(lines[i])
    if (!a) continue
    if (matchAgySecWarnText(a)) {
      add(a)
      continue
    }
    if (i + 1 < lines.length) {
      const b = isAgySecWarnCandidate(lines[i + 1])
      if (b && !matchAgySecWarnText(b)) {
        if (matchAgySecWarnText(`${a} ${b}`)) {
          add(`${a} ${b}`)
          i++
          continue
        }
        if (matchAgySecWarnText(`${a}${b}`)) {
          add(`${a}${b}`)
          i++
          continue
        }
      }
    }
  }
  return out.join('\n')
}

const AGY_WRITEIN_YOUR_ANSWER_RE = /^[ \t]*(?:[│|][ \t]*)?Your answer:[ \t]*$/i
const AGY_WRITEIN_NUM_ROW_RE = /^[ \t│|]*(?:[❯›>][ \t]*)?[1-9][.)][ \t]+\S/
const AGY_WRITEIN_SUBMIT_ROW_RE = /^[ \t│|]*(?:[❯›>][ \t]*)?(?:Submit(?:\s+All)?|Next)[ \t│|]*$/i
const AGY_WRITEIN_PROMPT_LINE_RE = /^[ \t]*(?:[│|][ \t]*)?[>❯›](?:[ \t].*)?$/
const AGY_WRITEIN_DECOR_RE = /^[ \t]*[│|╭╮╰╯─━┌┐└┘├┤═-]+[ \t]*$/
const AGY_WRITEIN_TURN_BOUNDARY_RE = /^(?:● |⏺ |• |■ )/
const AGY_FOOTER_RULE_RE = /^[ \t]*─{12,}[ \t]*$/
const AGY_FOOTER_CTX_DIV_RE = /^[ \t]*─{2,}[ \t]+[0-9]{1,3}%(?:[ \t]*·[ \t]*[0-9]+(?:\.[0-9]+)?[kKmM]?\/[0-9]+(?:\.[0-9]+)?[kKmM]?)?(?:[ \t]+ctx)?[ \t]+─{2,}[ \t]*$/
const AGY_FOOTER_ACTIVE_ROW_RE = /^[ \t]*[●◐○◌▸►▶][ \t]+(?:\[\d{1,2}:\d{2}(?::\d{2})?\]|.*(?:\b(?:running|working|queued|in progress)\b|\(running\)|\(working\)))/i
const AGY_FOOTER_ACTIVE_SUM_RE = /^[ \t]*(?:·[ \t]*)?(?:\d+[ \t]+(?:background[ \t]+tasks?|task\(s\)|subagents?)\b|[↑↓][ \t]+\d+[ \t]+more(?:[ \t]+(?:background[ \t]+tasks?|tasks?|items?|subagents?|agents?))?[ \t]*$)/i
const AGY_FOOTER_STATUS_RE = /(?:^\s*\? for shortcuts\b|^\s*esc to cancel\s{2,}\S|\b(?:press (?:up|↑) to edit queued messages|alt\+m to send immediately)\b|(?:^|\s{2,})(?:auto|plan|accept[- ]edits|default)\s+·|⚑\s+\d+\s+needs\s+you\b|\balt\+\[\s+agents\b|\bAI(?:\s+Credits)?:\s*[0-9][0-9,.\s%kKmM]*\b|^[ \t]*·[ \t]*(?:low|medium|high|xhigh|max|none|\/agents|\? for shortcuts|AI(?:\s+Credits)?:\s*\S+)(?:[ \t]*·[ \t]*\S.*)?[ \t]*$)/i
const AGY_FOOTER_KEY_HINT_RE = /\b(?:enter\s+(?:to\s+)?(?:submit|confirm|select|continue)|esc\s+(?:to\s+)?(?:cancel|skip|later|back|dismiss)|space\s+(?:to\s+)?toggle|tab\s+(?:to\s+)?amend|navigate|shortcuts)\b/i
const AGY_SUBAGENT_VIEW_CUE_RE = /\b(?:read-only trajectory view|use\s+\/bots\s+to\s+return)\b|^(?:(?:🔓|⚠|●|◉|▸|►|▶)\uFE0F?\s*)?viewing subagent\b/i
const AGY_EXPANDED_VIEW_CUE_RE = /\b(?:expanded tool permission editor|requested permission \(editable\):|scroll full command)\b/i

function stripAgyBoxEdge(l: string): string {
  const m = /^[ \t]*│(.*?)│[ \t]*$/.exec(l)
  return (m ? m[1] : l).trim()
}

function isAgyTrailingFooterOrStatusLine(l: string): boolean {
  const t = stripAgyBoxEdge(l)
  if (!t) return true
  if (
    AGY_WRITEIN_NUM_ROW_RE.test(l) ||
    AGY_WRITEIN_SUBMIT_ROW_RE.test(l) ||
    AGY_WRITEIN_YOUR_ANSWER_RE.test(l) ||
    AGY_WRITEIN_PROMPT_LINE_RE.test(l)
  ) {
    return false
  }
  return (
    AGY_FOOTER_RULE_RE.test(l) ||
    AGY_FOOTER_CTX_DIV_RE.test(l) ||
    AGY_FOOTER_ACTIVE_ROW_RE.test(l) ||
    AGY_FOOTER_ACTIVE_SUM_RE.test(l) ||
    AGY_FOOTER_STATUS_RE.test(l) ||
    AGY_FOOTER_KEY_HINT_RE.test(t) ||
    AGY_WRITEIN_DECOR_RE.test(l)
  )
}

// Extracts only the live active bottom dialog block from an Antigravity CLI
// screen (stripping trailing ActiveItemsModel / status bars and stopping at
// the active dialog's top divider rule or turn boundary) so historical
// scrollback never pollutes question headers, checkboxes, or warnings.
function extractAgyActiveDialogLines(normText: string): string[] {
  const lines = normText.split('\n')
  let end = lines.length
  let skipped = 0
  while (end > 0 && skipped < 36) {
    const l = lines[end - 1]
    if (!l.trim()) {
      end--
      continue
    }
    if (
      AGY_FOOTER_RULE_RE.test(l) ||
      AGY_FOOTER_CTX_DIV_RE.test(l) ||
      AGY_FOOTER_ACTIVE_ROW_RE.test(l) ||
      AGY_FOOTER_ACTIVE_SUM_RE.test(l) ||
      AGY_FOOTER_STATUS_RE.test(l)
    ) {
      end--
      skipped++
      continue
    }
    break
  }
  if (end <= 0) return []
  const floorLimit = Math.max(0, end - 45)
  let bound = floorLimit
  let seenMenuOrBody = false
  for (let i = end - 1; i >= floorLimit; i--) {
    const l = lines[i]
    const trimmed = l.trim()
    if (!trimmed) continue
    if (AGY_WRITEIN_TURN_BOUNDARY_RE.test(l)) {
      if (seenMenuOrBody) {
        bound = i + 1
        break
      }
      continue
    }
    if (
      !/^(?:  |\t)/.test(l) &&
      AGY_FOOTER_RULE_RE.test(l) &&
      !/Question/i.test(trimmed)
    ) {
      if (seenMenuOrBody) {
        bound = i + 1
        break
      }
      continue
    }
    if (!AGY_WRITEIN_DECOR_RE.test(l)) {
      seenMenuOrBody = true
    }
  }
  return lines.slice(bound, end)
}

// Reports whether an Antigravity AskQuestionModel Write-in `Your answer:` input
// is currently open at the bottom of the screen (anchored at bottom, ignoring
// stale scrollback).
export function isAgyWriteInOpen(text: string | undefined): boolean {
  if (!text) return false
  const lines = text.replace(/\r/g, '').split('\n')
  const activeSlice = extractAgyActiveDialogLines(text.replace(/\r/g, ''))
  for (const al of activeSlice.slice(-14)) {
    const clean = stripAgyBoxEdge(al)
    if (AGY_SUBAGENT_VIEW_CUE_RE.test(clean) || AGY_EXPANDED_VIEW_CUE_RE.test(clean)) {
      return false
    }
  }
  let end = lines.length
  let skipped = 0
  while (end > 0 && skipped < 36) {
    const l = lines[end - 1]
    if (!l.trim()) {
      end--
      continue
    }
    if (isAgyTrailingFooterOrStatusLine(l)) {
      end--
      skipped++
      continue
    }
    break
  }
  if (end <= 1) return false
  const limit = Math.max(0, end - 14)
  for (let i = end - 1; i >= limit; i--) {
    const l = lines[i]
    if (AGY_WRITEIN_YOUR_ANSWER_RE.test(l)) {
      for (let j = i + 1; j < end; j++) {
        if (
          AGY_WRITEIN_NUM_ROW_RE.test(lines[j]) ||
          AGY_WRITEIN_SUBMIT_ROW_RE.test(lines[j]) ||
          AGY_WRITEIN_TURN_BOUNDARY_RE.test(lines[j])
        ) {
          return false
        }
      }
      let nonBlank = 0
      for (let j = i - 1; j >= 0 && nonBlank < 6; j--) {
        const clean = stripAgyBoxEdge(lines[j])
        if (!clean || AGY_WRITEIN_DECOR_RE.test(lines[j])) continue
        if (AGY_WRITEIN_NUM_ROW_RE.test(lines[j]) || AGY_WRITEIN_SUBMIT_ROW_RE.test(lines[j])) {
          return true
        }
        nonBlank++
      }
      return false
    }
    if (AGY_WRITEIN_NUM_ROW_RE.test(l) || AGY_WRITEIN_SUBMIT_ROW_RE.test(l)) {
      return false
    }
  }
  return false
}

// Reports whether an Antigravity permission option label is a steering denial
// ("No, and tell Antigravity CLI what to do differently") that returns agy to
// the main composer.
export function isAgySteerChoice(label: string | undefined): boolean {
  if (!label) return false
  const bare = label.trim().replace(/^[1-9][.)]\s+/, '').trim()
  return /^No,\s+and\s+tell\b/i.test(bare)
}

const AGY_QUESTION_FRAC_RE = /^[ \t]*(?:[│|][ \t]*)?(?:─+[ \t]+)?Question[ \t]+(\d+)\s*\/\s*(\d+)\b/im
const AGY_MULTISELECT_CB_RE = /^[ \t]*(?:[│|][ \t]*)?(?:[❯›>][ \t]*)?[1-9][.)][ \t]+\[[ ✔✓xX]\][ \t]+\S/m

// Reports whether executing action on an agy screen is an intermediate step
// (Write-in open, multi-select checkbox toggle, Question k/N with k < N, or
// Esc closing Write-in) so the UI immediately re-reads the next screen state
// instead of prematurely collapsing to "Answered here" or closing ReplyDialog.
export function isAgyIntermediateReply(
  screenText: string | undefined,
  action: { keys?: string[]; choice?: string; text?: string },
): boolean {
  if (!screenText) return false
  const norm = screenText.replace(/\r/g, '')
  const activeBlock = extractAgyActiveDialogLines(norm).join('\n')
  const writeInOpen = isAgyWriteInOpen(norm)
  const isMultiSelect = AGY_MULTISELECT_CB_RE.test(activeBlock)
  const fracMatch = AGY_QUESTION_FRAC_RE.exec(activeBlock)
  const isIntermediateQ = !!fracMatch && Number(fracMatch[1]) >= 1 && Number(fracMatch[2]) > 1 && Number(fracMatch[1]) < Number(fracMatch[2])

  if (action.text && action.text.trim()) {
    return isIntermediateQ
  }
  const keys = action.keys ?? []
  if (keys.length === 1 && keys[0] === 'esc') {
    return writeInOpen
  }
  const isDigit = keys.length === 1 && /^[1-9]$/.test(keys[0])
  if (isDigit && isMultiSelect) {
    return true
  }
  if (action.choice) {
    const bare = action.choice.trim().replace(/^[1-9][.)]\s+/, '').replace(/^\[[ ✔✓xX]\]\s+/, '').trim()
    if (/^Write-in(?:\.\.\.|…)?$/i.test(bare)) {
      return true
    }
  }
  if (isIntermediateQ) {
    return true
  }
  return false
}
