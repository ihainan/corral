import type { ConvoEntry, ConvoShell } from './conversation'

// A Claude Code "!" shell command card: pairs the user's <bash-input> entry
// with the following shell output note, formats collapsed (last 12 lines) vs
// expanded output, and normalizes Claude Code's "(Bash completed with no
// output)" sentinel. Pure TS (no React, no DOM) for direct unit testing.

export const SHELL_PREVIEW_LINES = 12
export const NO_OUTPUT_SENTINEL = '(Bash completed with no output)'

export interface BangCardData {
  cmd: string
  shell?: ConvoShell
  running: boolean
}

export interface ShellOutputLabels {
  omitted: string
  omittedLines: (n: number) => string
  cut: string
}

export interface ShellOutputView {
  isEmpty: boolean
  canCollapse: boolean
  totalLines: number
  showStdout: boolean
  stdoutHead: string
  stdoutGap: string
  stdoutTail: string
  stdoutCut: string
  showStderr: boolean
  stderrText: string
  stderrCut: string
  copyText: string
  exitCode?: number
}

// Only Claude Code's "!" shell commands use the terminal command card; other
// agents (Codex, OpenCode, Antigravity, Devin, Pi) remain unchanged.
export function isClaudeAgent(bindAgent?: string, program?: string): boolean {
  if (bindAgent) return bindAgent.trim().toLowerCase() === 'claude'
  if (program) return /claude/i.test(program)
  return false
}

// Logged Claude Code <bash-input> entries are parsed by internal/convo/claude.go
// as RoleUser with text "! <cmd>". Entries carrying images are normal prompts.
export function parseLoggedBangCommand(entry: ConvoEntry): string | null {
  if (entry.role !== 'user' || entry.gone) return null
  if (entry.parts.some((p) => p.kind === 'image')) return null
  const text = entry.parts
    .filter((p) => p.kind === 'text')
    .map((p) => p.text ?? '')
    .join('\n')
  const m = /^! (\S[\s\S]*)$/.exec(text)
  return m ? m[1] : null
}

// Pending / queued sent messages typed by the person in chat may omit the
// space after "!" (e.g. "!ls" or "! ls"). Bare "!" is not a runnable command.
export function parsePendingBangCommand(text: string): string | null {
  const m = /^!\s*(\S[\s\S]*)$/.exec(text)
  return m ? m[1] : null
}

export function isNoOutputStdout(out?: string, outTail?: string): boolean {
  if (outTail && outTail.trim() !== '') return false
  const trimmed = (out ?? '').trim()
  return trimmed === '' || trimmed === NO_OUTPUT_SENTINEL
}

export function shellSearchTexts(sh: ConvoShell): string[] {
  const out: string[] = []
  if (!isNoOutputStdout(sh.out, sh.out_tail)) {
    if (sh.out) out.push(sh.out)
    if (sh.out_tail) out.push(sh.out_tail)
  }
  if (sh.err) out.push(sh.err)
  return out
}

const stripSingleTrailingNewline = (s: string) => (s.endsWith('\n') ? s.slice(0, -1) : s)

export function buildShellOutputView(
  sh: ConvoShell | undefined,
  expanded: boolean,
  labels: ShellOutputLabels,
): ShellOutputView {
  if (!sh) {
    return {
      isEmpty: true,
      canCollapse: false,
      totalLines: 0,
      showStdout: false,
      stdoutHead: '',
      stdoutGap: '',
      stdoutTail: '',
      stdoutCut: '',
      showStderr: false,
      stderrText: '',
      stderrCut: '',
      copyText: '',
    }
  }

  const noStdout = isNoOutputStdout(sh.out, sh.out_tail)
  const hasStdout = !noStdout
  const headRaw = hasStdout ? stripSingleTrailingNewline(sh.out ?? '') : ''
  const hasTail = hasStdout && sh.out_tail !== undefined && sh.out_tail !== ''
  const tailRaw = hasTail ? stripSingleTrailingNewline(sh.out_tail!) : ''
  const headLines = hasStdout && headRaw !== '' ? headRaw.split('\n') : []
  const tailLines = hasTail && tailRaw !== '' ? tailRaw.split('\n') : []
  const omitted = hasTail ? (sh.omitted ?? 0) : 0
  const gap = hasTail ? (omitted > 0 ? labels.omittedLines(omitted) : labels.omitted) : ''
  const stdoutCutEnd = hasStdout && Boolean(sh.truncated && !hasTail)

  const errRaw = stripSingleTrailingNewline(sh.err ?? '')
  const hasStderr = errRaw.trim() !== ''
  const errLines = hasStderr ? errRaw.split('\n') : []
  const errCut = hasStderr && Boolean(sh.err_cut)

  if (!hasStdout && !hasStderr) {
    return {
      isEmpty: true,
      canCollapse: false,
      totalLines: 0,
      showStdout: false,
      stdoutHead: '',
      stdoutGap: '',
      stdoutTail: '',
      stdoutCut: '',
      showStderr: false,
      stderrText: '',
      stderrCut: '',
      copyText: '',
      exitCode: sh.exit_code,
    }
  }

  const keptTotalLines = headLines.length + tailLines.length + errLines.length
  const totalLines = keptTotalLines + omitted
  const canCollapse = keptTotalLines > SHELL_PREVIEW_LINES

  const rawOut = sh.out ?? ''
  const stdoutCopy = !hasStdout
    ? ''
    : hasTail
      ? rawOut + (rawOut && !rawOut.endsWith('\n') ? '\n' : '') + gap + '\n' + sh.out_tail!
      : rawOut + (stdoutCutEnd ? '\n' + labels.cut : '')
  const stderrCopy = !hasStderr ? '' : sh.err! + (errCut ? '\n' + labels.cut : '')
  const copyText = [stdoutCopy, stderrCopy].filter(Boolean).join('\n')

  if (expanded || !canCollapse) {
    return {
      isEmpty: false,
      canCollapse,
      totalLines,
      showStdout: hasStdout,
      stdoutHead: headRaw,
      stdoutGap: gap,
      stdoutTail: tailRaw,
      stdoutCut: stdoutCutEnd ? labels.cut : '',
      showStderr: hasStderr,
      stderrText: errRaw,
      stderrCut: errCut ? labels.cut : '',
      copyText,
      exitCode: sh.exit_code,
    }
  }

  // Collapsed: show the last SHELL_PREVIEW_LINES (12) lines, prioritizing the
  // trailing stderr and then the tail of stdout.
  let remaining = SHELL_PREVIEW_LINES
  let showStderr = false
  let stderrText = ''
  let stderrCutText = ''

  if (hasStderr) {
    showStderr = true
    stderrCutText = errCut ? labels.cut : ''
    if (errLines.length >= remaining) {
      stderrText = errLines.slice(-remaining).join('\n')
      remaining = 0
    } else {
      stderrText = errRaw
      remaining -= errLines.length
    }
  }

  let showStdout = false
  let stdoutHead = ''
  let stdoutGap = ''
  let stdoutTail = ''
  let stdoutCut = ''

  if (hasStdout && remaining > 0) {
    showStdout = true
    if (hasTail) {
      stdoutGap = gap
      if (tailLines.length >= remaining) {
        stdoutTail = tailLines.slice(-remaining).join('\n')
      } else {
        const needHead = remaining - tailLines.length
        stdoutHead = headLines.slice(-needHead).join('\n')
        stdoutTail = tailRaw
      }
    } else {
      stdoutHead = headLines.slice(-remaining).join('\n')
      stdoutCut = stdoutCutEnd ? labels.cut : ''
    }
  }

  return {
    isEmpty: false,
    canCollapse,
    totalLines,
    showStdout,
    stdoutHead,
    stdoutGap,
    stdoutTail,
    stdoutCut,
    showStderr,
    stderrText,
    stderrCut: stderrCutText,
    copyText,
    exitCode: sh.exit_code,
  }
}

// Pair each Claude Code "!" user entry with the next non-gone note/shell entry
// before any other user message. Consumed shell-only notes are marked in
// `consumed` so they are not rendered again on their own; notes that also hold
// non-shell parts have only their paired shell part stripped in `entries`.
export function pairClaudeShells(
  entriesIn: ConvoEntry[],
  moving: boolean,
): {
  entries: ConvoEntry[]
  bangByEntry: WeakMap<ConvoEntry, BangCardData>
  consumed: Set<ConvoEntry>
} {
  let entries = entriesIn
  const bangByEntry = new WeakMap<ConvoEntry, BangCardData>()
  const consumed = new Set<ConvoEntry>()
  const pairedNoteIndices = new Set<number>()

  for (let i = 0; i < entries.length; i++) {
    const e = entries[i]
    const cmd = parseLoggedBangCommand(e)
    if (cmd === null) continue

    let shell: ConvoShell | undefined
    for (let j = i + 1; j < entries.length; j++) {
      const next = entries[j]
      if (next.gone) continue
      if (next.role === 'user') break
      if (next.role !== 'note' || pairedNoteIndices.has(j)) continue
      const shellIdx = next.parts.findIndex((p) => p.kind === 'shell' && p.shell)
      if (shellIdx < 0) continue

      shell = next.parts[shellIdx].shell
      pairedNoteIndices.add(j)
      const rest = next.parts.filter((_, idx) => idx !== shellIdx)
      if (rest.length === 0) {
        consumed.add(next)
      } else {
        if (entries === entriesIn) entries = [...entriesIn]
        entries[j] = { ...next, parts: rest }
      }
      break
    }

    let hasLaterActivity = false
    if (!shell && moving) {
      for (let j = i + 1; j < entries.length; j++) {
        const next = entries[j]
        if (next.gone) continue
        if (next.role === 'user' || next.role === 'assistant' || next.role === 'summary') {
          hasLaterActivity = true
          break
        }
      }
    }

    bangByEntry.set(e, {
      cmd,
      shell,
      running: !shell && moving && !hasLaterActivity,
    })
  }

  return { entries, bangByEntry, consumed }
}

export const FAILURE_DRAFT_MAX_LINES = 25
export const FAILURE_DRAFT_MAX_CHARS = 1800

const SECRET_TRIVIAL_LITERALS = new Set(['', 'null', 'true', 'false', 'undefined', '***'])

function maskQuotedOrBareSecret(
  full: string,
  prefix: string,
  rawVal: string,
  escDqVal?: string,
  dqVal?: string,
  sqVal?: string,
  bareVal?: string,
): string {
  const inner = escDqVal ?? dqVal ?? sqVal ?? bareVal ?? ''
  const lower = inner.trim().toLowerCase()
  if (SECRET_TRIVIAL_LITERALS.has(lower)) return full
  if (bareVal !== undefined && (lower === 'bearer' || lower === 'basic')) return full
  if (rawVal.startsWith('\\"') && rawVal.endsWith('\\"')) return `${prefix}\\"***\\"`
  if (rawVal.startsWith('"')) return `${prefix}"***"`
  if (rawVal.startsWith("'")) return `${prefix}'***'`
  return `${prefix}***`
}

// Masks common credential/token shapes before placing shell command output into
// a troubleshooting draft so secrets are never pasted verbatim into chat.
export function maskFailureSecrets(text: string): string {
  if (!text) return ''
  return text
    .replace(/\bsk-(?:proj-|ant-|live-|test-)?[A-Za-z0-9_-]{16,}\b/g, 'sk-***')
    .replace(/\b(gh[pousr]_|github_pat_)[A-Za-z0-9_]{16,}\b/g, '$1***')
    .replace(/\bAKIA[0-9A-Z]{16}\b/g, 'AKIA***')
    .replace(/\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b/g, 'eyJ***')
    .replace(/\b((?:Bearer|Basic)\s+)[A-Za-z0-9._~+/=-]{8,}/gi, '$1***')
    .replace(
      /((?:^|\s)(?:-u\s+|--user(?:\s+|=)))(?:(\\"[^:"\\]*:)(?:\\.|[^"\\])*(\\")|("[^:"\\]*:)(?:\\.|[^"\\])*(")|('[^:'\\]*:)(?:\\.|[^'\\])*(')|([^:\s"'`]+:)([^\s"'`]+))/g,
      (full, flag: string, eUser?: string, eEnd?: string, dqUser?: string, dqEnd?: string, sqUser?: string, sqEnd?: string, bareUser?: string) => {
        if (eUser && eEnd) return `${flag}${eUser}***${eEnd}`
        if (dqUser && dqEnd) return `${flag}${dqUser}***${dqEnd}`
        if (sqUser && sqEnd) return `${flag}${sqUser}***${sqEnd}`
        if (bareUser) return `${flag}${bareUser}***`
        return full
      },
    )
    .replace(
      /([?&](?:access_token|refresh_token|id_token|token|api_key|apikey|secret|password|client_secret|sig|signature)=)[^&\s"'`<>]+/gi,
      '$1***',
    )
    .replace(
      /((?:^|\s)--(?:access-token|refresh-token|id-token|auth-token|token|api-key|apikey|password|passwd|client-secret|secret|access-key|private-key|auth-key)\s+)(\\"((?:\\.|[^"\\])*)\\"|"(?:((?:\\.|[^"\\])*))"|'(?:((?:\\.|[^'\\])*))'|(?!-)([^\s"'`;,)]+))/gi,
      maskQuotedOrBareSecret,
    )
    .replace(
      /((?:\\?["'])?[A-Za-z0-9_-]*?(?:token|password|passwd|secret|api[-_]?key|private[-_]?key|access[-_]?key|client[-_]?secret|auth[-_]?key|session[-_]?id|cookie|authorization)(?:\\?["'])?\s*[=:]\s*)(\\"((?:\\.|[^"\\])*)\\"|"(?:((?:\\.|[^"\\])*))"|'(?:((?:\\.|[^'\\])*))'|([^\s"'`,}\];)&\\]+))/gi,
      maskQuotedOrBareSecret,
    )
    .replace(/(https?:\/\/[^/\s:@]+:)([^/\s@]+)(@)/g, '$1***$3')
}

function collapseConsecutiveLines(rawLines: readonly string[]): string[] {
  const out: string[] = []
  let i = 0
  while (i < rawLines.length) {
    const line = rawLines[i]
    let run = 1
    while (i + run < rawLines.length && rawLines[i + run] === line) {
      run++
    }
    out.push(line)
    if (run >= 3) {
      out.push(`… (repeated ${run - 1} more times)`)
    } else if (run === 2) {
      out.push(line)
    }
    i += run
  }
  return out
}

export interface FailureFixDraftInput {
  cmd: string
  exitCode: number
  stdout?: string
  stderr?: string
}

// Builds a structured, secret-masked troubleshooting draft for a failed shell
// command (non-zero exit code). Prioritizes stderr tail, deduplicates repeated
// lines, and caps excerpt size to ~25 lines / 1800 chars.
export function buildFailureFixDraft(opts: FailureFixDraftInput): string {
  const safeCmd = maskFailureSecrets((opts.cmd ?? '').trim())
  const exitCode = Number.isFinite(opts.exitCode) ? Math.trunc(opts.exitCode) : 1
  const errClean = (opts.stderr ?? '').replace(/\r\n?/g, '\n').trim()
  const outClean = (opts.stdout ?? '').replace(/\r\n?/g, '\n').trim()
  const rawCombined =
    errClean && outClean
      ? `${outClean}\n${errClean}`
      : errClean || outClean

  let excerpt = ''
  let truncated = false
  if (rawCombined) {
    const masked = maskFailureSecrets(rawCombined)
    const collapsed = collapseConsecutiveLines(masked.split('\n'))
    let tailLines = collapsed
    if (tailLines.length > FAILURE_DRAFT_MAX_LINES) {
      tailLines = tailLines.slice(-FAILURE_DRAFT_MAX_LINES)
      truncated = true
    }
    excerpt = tailLines.join('\n')
    if (excerpt.length > FAILURE_DRAFT_MAX_CHARS) {
      excerpt = excerpt.slice(-FAILURE_DRAFT_MAX_CHARS)
      const firstNl = excerpt.indexOf('\n')
      if (firstNl > 0 && firstNl < 160) {
        excerpt = excerpt.slice(firstNl + 1)
      }
      truncated = true
    }
  }

  const parts: string[] = [
    `请帮我排查这条失败的命令（退出码 ${exitCode}）：`,
    '',
    '```bash',
    safeCmd || '(command unavailable)',
    '```',
  ]
  if (excerpt) {
    parts.push('', truncated ? '报错输出尾部（已截断，仅保留最后片段）：' : '报错输出：', '```text', excerpt, '```')
  }
  return parts.join('\n')
}
