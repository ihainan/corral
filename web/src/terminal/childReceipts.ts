// Pure logic for Change 07:
// 1. Parent/child running state decoupling (never lock a completed/idle parent
//    into `working` just because an independent herdr-child pane is still active).
// 2. Compact receipt extraction for confirmed herdr-child subagents from
//    already-cached memory entries (zero extra background polling).

export interface ReceiptConvoPart {
  kind?: string
  text?: string
}

export interface ReceiptConvoEntry {
  role?: string
  gone?: boolean
  parts?: readonly ReceiptConvoPart[]
}

export interface ChildReceiptInput {
  key: string
  title: string
  status: string
  where?: string
  hostName?: string
  cwd?: string
  program?: string
  lost?: boolean
  waitKind?: string
  waitSummary?: string
  lineageSource?: string
  cachedSummary?: string | null
}

export interface ChildReceiptItem {
  key: string
  title: string
  status: string
  lost?: boolean
  waitKind?: string
  summary: string
  fallbackKind?: 'blocked' | 'working' | 'done' | 'started'
  fromCache: boolean
}

export interface ParentChildStatusSummary {
  parentState: 'done' | 'idle'
  workingCount: number
  blockedCount: number
  doneCount: number
  totalChildren: number
}

// Only confirmed independent herdr-child subagent panes belong in the parent's
// timeline receipts and decoupled status pill. CLI in-process native subagent
// tool calls are already rendered inline in the conversation stream.
export function isConfirmedHerdrChild(child: Pick<ChildReceiptInput, 'lineageSource'>): boolean {
  return !child.lineageSource || child.lineageSource === 'herdr'
}

export function stripMarkdownForSummary(raw: string): string {
  if (!raw) return ''
  let text = raw.replace(/\r\n?/g, '\n')
  // Drop fenced code blocks (keep surrounding prose; if only code exists we fall back cleanly).
  text = text.replace(/```[\s\S]*?```/g, ' ')
  // Convert markdown links [label](url) -> label.
  text = text.replace(/!?\[([^\]]*)\]\([^)]*\)/g, '$1')
  // Strip inline code ticks while keeping content.
  text = text.replace(/`([^`]+)`/g, '$1')
  // Strip heading hashes, blockquotes, and list bullets at line starts.
  text = text.replace(/^[ \t]*(?:#{1,6}[ \t]+|>[ \t]*|[-*+][ \t]+|\d+\.[ \t]+)/gm, '')
  // Strip emphasis markers.
  text = text.replace(/(\*\*|__)(.*?)\1/g, '$2')
  text = text.replace(/(\*|_)(.*?)\1/g, '$2')
  // Collapse whitespace into single spaces.
  text = text.replace(/\s+/g, ' ').trim()
  return text
}

export function clipReceiptText(text: string, maxLen = 140): string {
  const clean = text.replace(/\s+/g, ' ').trim()
  if (!clean) return ''
  if (clean.length <= maxLen) return clean
  const limit = Math.max(1, maxLen - 1)
  return clean.slice(0, limit).trimEnd() + '…'
}

function firstCleanSentence(cleaned: string, maxLen: number): string {
  if (!cleaned) return ''
  if (cleaned.length <= maxLen) return cleaned
  // Prefer stopping at a natural sentence boundary within [24, maxLen].
  const window = cleaned.slice(0, maxLen)
  const sentRe = /[。！？.!?](?:\s|$)/g
  let lastEnd = -1
  let m: RegExpExecArray | null
  while ((m = sentRe.exec(window)) !== null) {
    const end = m.index + 1
    if (end >= 24) lastEnd = end
  }
  if (lastEnd >= 24) return cleaned.slice(0, lastEnd).trim()
  return clipReceiptText(cleaned, maxLen)
}

export function extractChildReceiptSummary(
  entries: readonly ReceiptConvoEntry[] | null | undefined,
  maxLen = 140,
): string | null {
  if (!entries || !entries.length) return null
  for (let i = entries.length - 1; i >= 0; i--) {
    const e = entries[i]
    if (!e || e.gone || e.role !== 'assistant' || !e.parts?.length) continue
    for (let j = e.parts.length - 1; j >= 0; j--) {
      const part = e.parts[j]
      if (!part || part.kind !== 'text' || !part.text) continue
      const cleaned = stripMarkdownForSummary(part.text)
      if (!cleaned) continue
      return firstCleanSentence(cleaned, maxLen)
    }
  }
  return null
}

// Summarizes decoupled parent/child status when the parent's own turn has
// already finished (`done` or `idle`) while independent herdr-child panes are
// still `working` or `blocked`. Never forces the parent into `working`.
export function summarizeParentChildStatus(
  parentStatus: string | undefined,
  children: readonly ChildReceiptInput[],
): ParentChildStatusSummary | null {
  if (parentStatus !== 'done' && parentStatus !== 'idle') return null
  const eligible = children.filter((c) => !c.lost && isConfirmedHerdrChild(c))
  if (!eligible.length) return null
  let workingCount = 0
  let blockedCount = 0
  let doneCount = 0
  for (const c of eligible) {
    if (c.status === 'working') workingCount++
    else if (c.status === 'blocked') blockedCount++
    else if (c.status === 'done') doneCount++
  }
  if (workingCount === 0 && blockedCount === 0) return null
  return {
    parentState: parentStatus,
    workingCount,
    blockedCount,
    doneCount,
    totalChildren: eligible.length,
  }
}

const RECEIPT_STATUS_RANK: Record<string, number> = {
  blocked: 0,
  working: 1,
  done: 2,
  idle: 3,
}

const AGENT_BRAND_NOISE = new Set([
  'claude',
  'claude code',
  'codex',
  'antigravity',
  'agy',
  'opencode',
  'open code',
  'devin',
  'pi',
])

function basenameOfDir(dir: string | undefined): string {
  const cleaned = (dir ?? '').trim().replace(/\/+$/, '')
  if (!cleaned || cleaned === '~' || cleaned === '/') return ''
  const idx = cleaned.lastIndexOf('/')
  return idx >= 0 ? cleaned.slice(idx + 1) : cleaned
}

// Strips metadata noise (host name, directory / basename, agent brand name, or
// duplicate child title) from `child.where` so raw hostnames like `gpu-node-01`
// are never printed as if they were a subagent conclusion.
export function cleanChildWhereFallback(
  where: string | undefined,
  ctx?: { hostName?: string; cwd?: string; title?: string; program?: string },
): string {
  const raw = (where ?? '').trim()
  if (!raw) return ''
  const noise = new Set<string>(AGENT_BRAND_NOISE)
  const addNoise = (val: string | undefined) => {
    const s = (val ?? '').trim().toLowerCase()
    if (s) noise.add(s)
  }
  addNoise(ctx?.hostName)
  addNoise(ctx?.title)
  addNoise(ctx?.program)
  const normCwd = (ctx?.cwd ?? '').trim().replace(/\/+$/, '')
  if (normCwd) {
    addNoise(normCwd)
    addNoise(basenameOfDir(normCwd))
    const tildeTail = normCwd.replace(/^\/(?:home|Users)\/[^/]+/, '~')
    if (tildeTail !== normCwd) addNoise(tildeTail)
  }

  const kept: string[] = []
  for (const part of raw.split(/\s*(?:·|—|\|)\s*/)) {
    const seg = part.trim()
    if (!seg) continue
    const lower = seg.toLowerCase()
    if (noise.has(lower)) continue
    if (normCwd && (lower === normCwd.toLowerCase() || lower.replace(/\/+$/, '') === normCwd.toLowerCase())) {
      continue
    }
    kept.push(seg)
  }
  return kept.join(' · ')
}

export function buildChildReceipts(
  children: readonly ChildReceiptInput[],
  maxLen = 140,
): ChildReceiptItem[] {
  const eligible = children.filter((c) => isConfirmedHerdrChild(c))
  if (!eligible.length) return []
  const mapped = eligible.map((c, idx) => {
    const cached = c.cachedSummary ? clipReceiptText(c.cachedSummary, maxLen) : ''
    const cleanedWhere = cleanChildWhereFallback(c.where, {
      hostName: c.hostName,
      cwd: c.cwd,
      title: c.title,
      program: c.program,
    })
    const where = cleanedWhere ? clipReceiptText(cleanedWhere, maxLen) : ''
    const waitSum = c.waitSummary ? clipReceiptText(c.waitSummary, maxLen) : ''

    let summary = ''
    let fallbackKind: ChildReceiptItem['fallbackKind']
    let fromCache = false

    if (c.status === 'blocked') {
      if (waitSum) {
        summary = waitSum
      } else if (where) {
        summary = where
      } else {
        fallbackKind = 'blocked'
      }
    } else if (c.status === 'working') {
      if (where) {
        summary = where
      } else {
        fallbackKind = 'working'
      }
    } else if (cached) {
      summary = cached
      fromCache = true
    } else if (where) {
      summary = where
    } else if (c.status === 'done') {
      fallbackKind = 'done'
    } else {
      fallbackKind = 'started'
    }

    const item: ChildReceiptItem = {
      key: c.key,
      title: c.title,
      status: c.status,
      lost: c.lost,
      waitKind: c.waitKind,
      summary,
      fallbackKind,
      fromCache,
    }
    return { item, idx }
  })

  mapped.sort((a, b) => {
    const ra = RECEIPT_STATUS_RANK[a.item.status] ?? 4
    const rb = RECEIPT_STATUS_RANK[b.item.status] ?? 4
    if (ra !== rb) return ra - rb
    return a.idx - b.idx
  })
  return mapped.map((m) => m.item)
}
