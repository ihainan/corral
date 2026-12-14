// Pure display helpers for subscription tier labels in the quota popover and
// status bar tooltip: normalize provider plan names, omit unknown/placeholder
// strings so the UI never displays "Unknown" / "未知", and compose the heading
// tooltip text.

const PLACEHOLDER_PLANS = new Set(['unknown', 'none', 'null', 'n/a', 'unspecified', '未知'])

export function quotaPlanLabel(plan?: string | null): string | undefined {
  if (typeof plan !== 'string') return undefined
  if (/[\u0000-\u001f\u007f]/.test(plan)) return undefined
  const clean = plan.trim().replace(/\s+/g, ' ')
  if (!clean || clean.length > 80) return undefined
  if (PLACEHOLDER_PLANS.has(clean.toLowerCase())) return undefined
  return clean
}

export function pickQuotaPlan(shown?: { plan?: string } | null, fallback?: string | null): string | undefined {
  return quotaPlanLabel(shown?.plan) ?? quotaPlanLabel(fallback)
}

export function quotaTitleText(title: string, plan?: string | null): string {
  const tier = quotaPlanLabel(plan)
  return tier ? `${title} · ${tier}` : title
}

export interface QuotaWindowLike {
  used: number
  resets_at: number
  at?: number
}

// Picks the quota window to display from multiple model-family groups:
// 1. Highest effective usage (expired windows count as 0%).
// 2. Still-active windows (resets_at > now) always beat already-expired ones so
//    an active 0% window keeps its live reset countdown instead of flipping to "reset".
// 3. Deterministic tie-break: among active windows, soonest resets_at first;
//    among expired windows, most recently reset first; then fresher capture `at`.
export function pickMostUsedQuotaWindow<G, W extends QuotaWindowLike>(
  groups: readonly G[] | undefined,
  pick: (g: G) => W | undefined,
  now: number,
): W | undefined {
  if (!groups || groups.length === 0) return undefined
  const wins = groups.map(pick).filter((w): w is W => !!w)
  if (wins.length === 0) return undefined
  wins.sort((a, b) => {
    const aValid = a.resets_at > now
    const bValid = b.resets_at > now
    const aUsed = aValid ? a.used : 0
    const bUsed = bValid ? b.used : 0
    if (bUsed !== aUsed) return bUsed - aUsed
    if (aValid !== bValid) return aValid ? -1 : 1
    if (a.resets_at !== b.resets_at) return aValid ? a.resets_at - b.resets_at : b.resets_at - a.resets_at
    return (b.at ?? 0) - (a.at ?? 0)
  })
  return wins[0]
}
