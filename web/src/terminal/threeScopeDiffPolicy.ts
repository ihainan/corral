// Pure policy helpers for the Phase 3 Right Context Panel's 3-scope diff
// (turn | work | base) and quiet statusbar QuotaChip remaining-% formatting.
// Zero runtime imports (import type only) so pure-Node tests can load directly.

import type { ConvoHunk } from './conversation'

export type ThreeScopeAgainst = 'turn' | 'work' | 'base'

export interface TurnDiffToolEdit {
  id?: string
  name?: string
  path?: string
  old?: string
  new?: string
  patch?: ConvoHunk[]
  patch_cut?: boolean
  same?: boolean
  deleted?: boolean
}

export interface TurnDiffFile {
  path: string
  add: number
  del: number
  deleted?: boolean
  uncounted?: boolean
  tools: TurnDiffToolEdit[]
}

export interface TurnDiffSourceEdits {
  files: TurnDiffFile[]
  add: number
  del: number
  more?: number
}

export interface TurnDiffItemLike {
  kind: string
  key?: string
  edits?: TurnDiffSourceEdits | null
}

export interface TurnDiffBundle {
  turnKey: string
  files: TurnDiffFile[]
  add: number
  del: number
  totalFiles: number
  missingRequestedTurn?: boolean
}

// Extracts ALL files modified in the requested turn (or the latest turn with
// edits if preferredTurnKey is omitted). Never truncates to top-3; when a
// non-empty preferredTurnKey is explicitly requested but absent from items,
// returns a `missingRequestedTurn: true` bundle instead of silently falling
// back to a different turn's edits.
export function extractAllTurnEdits(
  items: readonly TurnDiffItemLike[] | null | undefined,
  preferredTurnKey?: string | null,
): TurnDiffBundle | null {
  const wantedKey = typeof preferredTurnKey === 'string' && preferredTurnKey.length > 0 ? preferredTurnKey : ''
  if (!items || items.length === 0) {
    return wantedKey ? { turnKey: wantedKey, files: [], add: 0, del: 0, totalFiles: 0, missingRequestedTurn: true } : null
  }
  let hit: TurnDiffItemLike | undefined
  if (wantedKey) {
    hit = items.find(
      (it) => (it.kind === 'answer' || it.kind === 'turnFooter') && it.key === wantedKey && !!it.edits && it.edits.files.length > 0,
    )
    if (!hit) {
      return {
        turnKey: wantedKey,
        files: [],
        add: 0,
        del: 0,
        totalFiles: 0,
        missingRequestedTurn: true,
      }
    }
  } else {
    for (let i = items.length - 1; i >= 0; i--) {
      const it = items[i]
      if ((it.kind === 'answer' || it.kind === 'turnFooter') && it.edits && it.edits.files.length > 0) {
        hit = it
        break
      }
    }
  }
  if (!hit?.edits || hit.edits.files.length === 0) return null
  const files = hit.edits.files.map((f) => ({ ...f }))
  const totalFiles = files.length + (hit.edits.more ?? 0)
  return {
    turnKey: hit.key ?? '',
    files,
    add: hit.edits.add,
    del: hit.edits.del,
    totalFiles,
  }
}

export function resolveAvailableDiffScopes(opts: { hasBase: boolean }): readonly ThreeScopeAgainst[] {
  return opts.hasBase ? (['turn', 'work', 'base'] as const) : (['turn', 'work'] as const)
}

export function normalizeDiffScope(
  scope: unknown,
  opts: { hasBase: boolean },
): ThreeScopeAgainst {
  if (scope === 'turn') return 'turn'
  if (scope === 'base' && opts.hasBase) return 'base'
  return 'work'
}

export function resolveInitialDiffScope(opts: {
  requested?: ThreeScopeAgainst | null
  remembered?: ThreeScopeAgainst | null
  hasTurnEdits: boolean
  hasBase: boolean
}): ThreeScopeAgainst {
  if (opts.requested) return normalizeDiffScope(opts.requested, { hasBase: opts.hasBase })
  if (opts.remembered) return normalizeDiffScope(opts.remembered, { hasBase: opts.hasBase })
  return opts.hasTurnEdits ? 'turn' : 'work'
}

export interface QuietQuotaSummary {
  windowKind: 'five_hour' | 'weekly'
  usedPct: number
  remainingPct: number
  expired: boolean
}

// Computes the quiet resting QuotaChip percentage: 100 - clamp(round(used), 0, 100).
// Prefers the 5-hour window when present, falling back to weekly.
export function computeQuietQuotaRemaining(opts: {
  fiveHour?: { used: number; expired: boolean } | null
  weekly?: { used: number; expired: boolean } | null
}): QuietQuotaSummary | null {
  const chosen: { kind: 'five_hour' | 'weekly'; data: { used: number; expired: boolean } } | null = opts.fiveHour
    ? { kind: 'five_hour', data: opts.fiveHour }
    : opts.weekly
      ? { kind: 'weekly', data: opts.weekly }
      : null
  if (!chosen) return null
  if (chosen.data.expired) {
    return {
      windowKind: chosen.kind,
      usedPct: 0,
      remainingPct: 100,
      expired: true,
    }
  }
  const raw = Number.isFinite(chosen.data.used) ? Math.round(chosen.data.used) : 0
  const usedPct = Math.max(0, Math.min(100, raw))
  return {
    windowKind: chosen.kind,
    usedPct,
    remainingPct: 100 - usedPct,
    expired: false,
  }
}
