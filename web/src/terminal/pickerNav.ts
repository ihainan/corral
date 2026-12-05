// Pure keyboard highlight/navigation helpers for the ⌘P / Ctrl+P quick switcher
// (convo-picker) and sidebar list search.

export function initialPickerHighlight(
  shownKeys: readonly string[],
  currentKey: string | null | undefined,
  query: string,
): string | null {
  if (!shownKeys.length) return null
  if (query.trim()) return shownKeys[0] ?? null
  if (currentKey && shownKeys.includes(currentKey)) return currentKey
  return null
}

export function nextPickerHighlight(
  shownKeys: readonly string[],
  currentHi: string | null,
  dir: 1 | -1,
): string | null {
  if (!shownKeys.length) return null
  const at = currentHi ? shownKeys.indexOf(currentHi) : -1
  if (dir === 1) {
    return shownKeys[(at + 1) % shownKeys.length] ?? null
  }
  return shownKeys[at <= 0 ? shownKeys.length - 1 : at - 1] ?? null
}

export interface SearchRankRowLike {
  title: string
  where?: string
  program?: string
}

// Lower score = stronger match: exact title match -> title prefix -> title substring
// -> subtitle/where match -> other fields (such as agent program name).
export function searchMatchRank(row: SearchRankRowLike, query: string): number {
  const q = query.trim().toLowerCase()
  if (!q) return 0
  const title = (row.title ?? '').trim().toLowerCase()
  if (title === q) return 0
  if (title.startsWith(q)) return 1
  if (title.includes(q)) return 2
  const where = (row.where ?? '').trim().toLowerCase()
  if (where && where.includes(q)) return 3
  return 4
}

export function rankSearchMatches<T extends SearchRankRowLike>(rows: readonly T[], query: string): T[] {
  if (!query.trim()) return [...rows]
  return rows
    .map((row, idx) => ({ row, idx, rank: searchMatchRank(row, query) }))
    .sort((a, b) => a.rank - b.rank || a.idx - b.idx)
    .map((x) => x.row)
}
