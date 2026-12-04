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
