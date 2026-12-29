// Pure quota display mode ("used" vs "remaining") math & progressive multi-provider
// status-bar overflow collapse policy (P1). Zero runtime imports.

export type QuotaDisplayMode = 'used' | 'remaining'
export type QuotaTone = 'normal' | 'warn' | 'danger'

export const QUOTA_DISPLAY_MODE_KEY = 'corral.quotaDisplayMode'
export const DEFAULT_QUOTA_DISPLAY_MODE: QuotaDisplayMode = 'used'
export const QUOTA_WARN_THRESHOLD = 80
export const QUOTA_DANGER_THRESHOLD = 95

export interface FormattedQuotaPercent {
  text: string
  usedRounded: number | null
  shownPct: number | null
  tone: QuotaTone
}

export interface StatusQuotaProviderLike {
  provider: string
  usedPct: number | null | undefined
  limited?: boolean
  tone?: QuotaTone | '' | 'stale'
}

export interface VisibleStatusProvidersResult<T extends StatusQuotaProviderLike> {
  visible: T[]
  overflow: T[]
  overflowCount: number
  hasUrgentOverflow: boolean
}

export function parseQuotaDisplayMode(raw: unknown): QuotaDisplayMode {
  return raw === 'remaining' ? 'remaining' : 'used'
}

export function toggleQuotaDisplayMode(mode: QuotaDisplayMode): QuotaDisplayMode {
  return mode === 'used' ? 'remaining' : 'used'
}

export function readQuotaDisplayMode(storage?: Pick<Storage, 'getItem'> | null): QuotaDisplayMode {
  try {
    const store = storage ?? (typeof localStorage !== 'undefined' ? localStorage : null)
    if (!store) return DEFAULT_QUOTA_DISPLAY_MODE
    return parseQuotaDisplayMode(store.getItem(QUOTA_DISPLAY_MODE_KEY))
  } catch {
    return DEFAULT_QUOTA_DISPLAY_MODE
  }
}

export function writeQuotaDisplayMode(
  mode: QuotaDisplayMode,
  storage?: Pick<Storage, 'setItem'> | null,
): void {
  try {
    const store = storage ?? (typeof localStorage !== 'undefined' ? localStorage : null)
    if (!store) return
    store.setItem(QUOTA_DISPLAY_MODE_KEY, parseQuotaDisplayMode(mode))
  } catch {
    /* ignore storage failures */
  }
}

// Formats a quota percentage in either "used" or "remaining" mode.
// - Non-finite / null / undefined NEVER fabricate "100%" remaining; returns "—".
// - Warning (>=80%) and danger (>=95% or limited) tones ALWAYS derive from used
//   percentage, never flipped when viewing remaining percentage.
export function formatQuotaPercent(
  rawUsed: number | null | undefined,
  mode: QuotaDisplayMode = DEFAULT_QUOTA_DISPLAY_MODE,
  opts?: { limited?: boolean },
): FormattedQuotaPercent {
  if (typeof rawUsed !== 'number' || !Number.isFinite(rawUsed)) {
    return {
      text: '—',
      usedRounded: null,
      shownPct: null,
      tone: opts?.limited ? 'danger' : 'normal',
    }
  }
  const usedRounded = Math.round(Math.min(100, Math.max(0, rawUsed)))
  const shownPct = mode === 'remaining' ? 100 - usedRounded : usedRounded
  const tone: QuotaTone =
    opts?.limited || usedRounded >= QUOTA_DANGER_THRESHOLD
      ? 'danger'
      : usedRounded >= QUOTA_WARN_THRESHOLD
        ? 'warn'
        : 'normal'

  return {
    text: `${shownPct}%`,
    usedRounded,
    shownPct,
    tone,
  }
}

export function isUrgentQuotaProvider(p: StatusQuotaProviderLike): boolean {
  if (p.limited || p.tone === 'danger' || p.tone === 'warn') return true
  if (typeof p.usedPct === 'number' && Number.isFinite(p.usedPct)) {
    const used = Math.round(Math.min(100, Math.max(0, p.usedPct)))
    return used >= QUOTA_WARN_THRESHOLD
  }
  return false
}

// Progressive status-bar provider collapse: when space is tight (providers.length > maxSlots),
// drops non-urgent (<80% used) trailing providers into the +N overflow bucket first so
// urgent (>=80% used or limited) providers ALWAYS stay visible in their original order.
export function selectVisibleStatusProviders<T extends StatusQuotaProviderLike>(
  providers: readonly T[],
  maxSlots: number,
): VisibleStatusProvidersResult<T> {
  const limit = Number.isFinite(maxSlots) ? Math.max(0, Math.trunc(maxSlots)) : providers.length
  if (providers.length === 0) {
    return { visible: [], overflow: [], overflowCount: 0, hasUrgentOverflow: false }
  }
  if (limit === 0) {
    const urgent = providers.filter(isUrgentQuotaProvider)
    if (urgent.length === 0) {
      return {
        visible: [],
        overflow: [...providers],
        overflowCount: providers.length,
        hasUrgentOverflow: false,
      }
    }
    const nonUrgent = providers.filter((p) => !isUrgentQuotaProvider(p))
    return {
      visible: urgent,
      overflow: nonUrgent,
      overflowCount: nonUrgent.length,
      hasUrgentOverflow: false,
    }
  }
  if (providers.length <= limit) {
    return { visible: [...providers], overflow: [], overflowCount: 0, hasUrgentOverflow: false }
  }

  const kept = new Set<number>(providers.map((_, i) => i))
  while (kept.size > limit) {
    let dropIdx = -1
    for (let i = providers.length - 1; i >= 0; i--) {
      if (kept.has(i) && !isUrgentQuotaProvider(providers[i])) {
        dropIdx = i
        break
      }
    }
    if (dropIdx === -1) break
    kept.delete(dropIdx)
  }

  const visible: T[] = []
  const overflow: T[] = []
  for (let i = 0; i < providers.length; i++) {
    if (kept.has(i)) visible.push(providers[i])
    else overflow.push(providers[i])
  }

  return {
    visible,
    overflow,
    overflowCount: overflow.length,
    hasUrgentOverflow: overflow.some(isUrgentQuotaProvider),
  }
}
