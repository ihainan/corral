// Pure formatting helpers for the session context & estimated usage popover.

export function formatCostAmount(n: number, lang?: string): string {
  if (!Number.isFinite(n) || n < 0) return '0'
  if (Number.isInteger(n)) return n.toLocaleString(lang)
  return n.toLocaleString(lang, { maximumFractionDigits: 2 })
}

export function formatDevinCostParts(
  cost: { acu?: number; credits?: number },
  lang?: string,
  labels?: { acu?: (amt: string) => string; credits?: (amt: string) => string },
): { acu?: string; credits?: string; summary: string } {
  const fmtAcu = labels?.acu ?? ((amt: string) => `${amt} ACU`)
  const fmtCredits = labels?.credits ?? ((amt: string) => `${amt} credits`)
  const acu = cost.acu !== undefined ? fmtAcu(formatCostAmount(cost.acu, lang)) : undefined
  const credits = cost.credits !== undefined ? fmtCredits(formatCostAmount(cost.credits, lang)) : undefined
  const summary = [acu, credits].filter(Boolean).join(' · ')
  return { acu, credits, summary }
}

export function baseModelLabel(id: string, formatName: (s: string) => string): string {
  const m = /claude-[a-z]+-\d+(?:-\d+)*(?:\[1m\])?/i.exec(id)
  return formatName(m ? m[0] : id.slice(id.lastIndexOf('/') + 1))
}

function modelDiffTag(id: string): string {
  const bracket = /\[([^\]]+)\]/.exec(id)
  if (bracket) return bracket[1].toUpperCase()
  const date = /-(\d{8})(?:$|\[)/.exec(id)
  if (date) return date[1]
  const slash = id.lastIndexOf('/')
  if (slash > 0) return id.slice(0, slash)
  const effort = /-(low|medium|high|xhigh|max)$/i.exec(id)
  if (effort) return effort[1].toLowerCase()
  const prefix = /^([^/]+?)-claude-/i.exec(id)
  if (prefix) return prefix[1]
  return ''
}

function commonPrefixLen(list: string[]): number {
  if (!list.length) return 0
  let n = list[0].length
  for (let i = 1; i < list.length; i++) {
    n = Math.min(n, list[i].length)
    for (let j = 0; j < n; j++) {
      if (list[0][j] !== list[i][j]) {
        n = j
        break
      }
    }
  }
  return n
}

function commonSuffixLen(list: string[], minStart: number): number {
  if (!list.length) return 0
  let n = list[0].length - minStart
  for (let i = 1; i < list.length; i++) {
    n = Math.min(n, list[i].length - minStart)
    for (let j = 0; j < n; j++) {
      if (list[0][list[0].length - 1 - j] !== list[i][list[i].length - 1 - j]) {
        n = j
        break
      }
    }
  }
  return n
}

// Disambiguate model labels when multiple entries in cost.models collapse to
// the same short name (e.g. "claude-opus-5-5" and "claude-opus-5-5[1m]" ->
// "Opus 5.5" and "Opus 5.5 (1M)").
export function disambiguateCostModels(
  ids: readonly string[],
  formatName: (s: string) => string,
  formatTagged: (name: string, tag: string) => string,
): string[] {
  const bases = ids.map((id) => baseModelLabel(id, formatName))
  const groups = new Map<string, number[]>()
  bases.forEach((b, idx) => {
    const arr = groups.get(b)
    if (arr) arr.push(idx)
    else groups.set(b, [idx])
  })
  const out = [...bases]
  for (const [base, idxs] of groups) {
    if (idxs.length < 2) continue
    const groupIds = idxs.map((i) => ids[i])
    let tags = groupIds.map((id) => modelDiffTag(id))
    const unique = new Set(tags)
    if (unique.size < idxs.length) {
      const pre = commonPrefixLen(groupIds)
      const suf = commonSuffixLen(groupIds, pre)
      tags = groupIds.map((id) => {
        const diff = id.slice(pre, id.length - suf).replace(/^[-_/[\]]+|[-_/[\]]+$/g, '')
        return diff || modelDiffTag(id) || id
      })
      if (new Set(tags).size < idxs.length) {
        tags = groupIds
      }
    }
    idxs.forEach((origIdx, k) => {
      const tag = tags[k]
      out[origIdx] = tag ? formatTagged(base, tag) : base
    })
  }
  return out
}
