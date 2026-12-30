// Pure state transitions for agent tabs (tested directly in web/scripts).

export const AGENT_TAB_COLORS = ['blue', 'emerald', 'amber', 'rose', 'violet', 'cyan'] as const
export type AgentTabColor = (typeof AGENT_TAB_COLORS)[number]

const AGENT_TAB_COLOR_SET: ReadonlySet<string> = new Set(AGENT_TAB_COLORS)
const AGENT_TAB_CUSTOM_TITLE_MAX = 80

export function isValidAgentTabColor(v: unknown): v is AgentTabColor {
  return typeof v === 'string' && AGENT_TAB_COLOR_SET.has(v)
}

export type AgentTabLike = {
  id: string
  key: string
  s: string
  pane?: string
  split?: string
  focus?: 'primary' | 'secondary'
  title?: string
  program?: string
  // True for the single preview (unpinned) tab; omitted for normal/pinned tabs.
  preview?: boolean
  // True for desktop left-locked pinned tabs (distinct from non-preview normal tabs).
  pinned?: boolean
  // User-renamed tab title override (trimmed, max 80 chars).
  customTitle?: string
  // Optional 6-color tag for visual grouping.
  color?: AgentTabColor
}

export type OpenAgentTabTarget = {
  key: string
  s: string
  pane?: string
}

export type OpenAgentTabResult<T extends AgentTabLike> = {
  tabs: T[]
  front: string
  focus?: 'primary' | 'secondary'
  // Set when the target was already open in an existing tab (primary or split).
  existing: T | null
  changed: boolean
}

function withoutPreview<T extends AgentTabLike>(tab: T): T {
  if (!('preview' in tab)) return tab
  const next = { ...tab }
  delete next.preview
  return next
}

function sanitizeCustomTitle(raw: unknown): string | undefined {
  if (typeof raw !== 'string') return undefined
  const cleaned = raw.replace(/[\r\n\t]+/g, ' ').trim().slice(0, AGENT_TAB_CUSTOM_TITLE_MAX).trim()
  return cleaned.length > 0 ? cleaned : undefined
}

function sanitizeAgentTabMeta<T extends AgentTabLike>(tab: T): T {
  const isDraft = typeof tab.key === 'string' && tab.key.startsWith('draft:')
  const keepPinned = tab.pinned === true && !isDraft
  const nextCustomTitle = sanitizeCustomTitle(tab.customTitle)
  const keepColor = isValidAgentTabColor(tab.color) ? tab.color : undefined

  const pinnedNeedsFix = keepPinned ? tab.pinned !== true : 'pinned' in tab
  const previewNeedsFix = keepPinned && 'preview' in tab
  const titleNeedsFix =
    nextCustomTitle !== undefined ? tab.customTitle !== nextCustomTitle : 'customTitle' in tab
  const colorNeedsFix = keepColor !== undefined ? tab.color !== keepColor : 'color' in tab

  if (!pinnedNeedsFix && !previewNeedsFix && !titleNeedsFix && !colorNeedsFix) {
    return tab
  }
  const next = { ...tab }
  if (keepPinned) {
    next.pinned = true
    delete next.preview
  } else {
    delete next.pinned
  }
  if (nextCustomTitle !== undefined) {
    next.customTitle = nextCustomTitle
  } else {
    delete next.customTitle
  }
  if (keepColor !== undefined) {
    next.color = keepColor
  } else {
    delete next.color
  }
  return next
}

// Sanitize persisted tabs so:
// - `pinned: true` is kept only on non-draft tabs (stripping `preview`).
// - `customTitle` is trimmed/sanitized (<= 80 chars) and `color` is validated.
// - All `pinned: true` tabs sit contiguously at the left front, preserving
//   relative order within pinned and within unpinned tabs.
// - Only explicit `preview: true` is kept on unpinned tabs and at most one
//   preview tab exists (keeping the last one).
export function normalizeAgentTabs<T extends AgentTabLike>(tabs: readonly T[]): T[] {
  const pinnedTabs: T[] = []
  const unpinnedTabs: T[] = []
  for (const raw of tabs) {
    const clean = sanitizeAgentTabMeta(raw)
    if (clean.pinned === true) {
      pinnedTabs.push(clean)
    } else {
      unpinnedTabs.push(clean)
    }
  }
  let lastPreview = -1
  for (let i = 0; i < unpinnedTabs.length; i++) {
    if (unpinnedTabs[i].preview === true) lastPreview = i
  }
  const cleanUnpinned = unpinnedTabs.map((tab, i) => {
    if (i === lastPreview) return tab.preview === true ? tab : { ...tab, preview: true }
    if ('preview' in tab) return withoutPreview(tab)
    return tab
  })
  return [...pinnedTabs, ...cleanUnpinned]
}

// Open or focus a conversation in the tab bar following VSCode's preview-tab
// semantics:
// - If already open as a tab's primary agent (or live split pane), focus that
//   tab; if mode === 'pinned' and that tab is preview, promote it to normal.
// - Otherwise, in 'preview' mode, reuse the single existing unpinned preview
//   tab in place (if any) or insert a new preview tab right after the front
//   tab (never splitting the left-pinned cluster).
// - In 'pinned' mode, insert a new normal (non-preview) tab right after the
//   front tab (never splitting the left-pinned cluster).
export function openAgentTab<T extends AgentTabLike>(
  tabs: readonly T[],
  front: string | null,
  target: OpenAgentTabTarget,
  mode: 'preview' | 'pinned',
  makeId: () => string,
  liveKeys?: ReadonlySet<string>,
): OpenAgentTabResult<T> {
  const openIdx = tabs.findIndex((x) => x.key === target.key)
  if (openIdx >= 0) {
    const open = tabs[openIdx]
    const needSync = open.s !== target.s || (open.pane ?? '') !== (target.pane ?? '')
    const needPin = mode === 'pinned' && !!open.preview
    if (!needSync && !needPin) {
      return { tabs: [...tabs], front: open.id, existing: open, changed: false }
    }
    const updatedBase: T = needSync ? { ...open, s: target.s, pane: target.pane } : { ...open }
    const updated = needPin ? withoutPreview(updatedBase) : updatedBase
    const next = tabs.map((x, i) => (i === openIdx ? updated : x))
    return { tabs: next, front: updated.id, existing: updated, changed: true }
  }

  const besideIdx = tabs.findIndex((x) => x.split === target.key && (!liveKeys || liveKeys.has(x.key)))
  if (besideIdx >= 0) {
    const beside = tabs[besideIdx]
    if (mode === 'pinned' && beside.preview) {
      const updated = withoutPreview(beside)
      const next = tabs.map((x, i) => (i === besideIdx ? updated : x))
      return { tabs: next, front: updated.id, focus: 'secondary', existing: updated, changed: true }
    }
    return { tabs: [...tabs], front: beside.id, focus: 'secondary', existing: beside, changed: false }
  }

  if (mode === 'preview') {
    const previewIdx = tabs.findIndex((x) => x.preview === true && !x.pinned)
    if (previewIdx >= 0) {
      const prev = tabs[previewIdx]
      const replaced: T = {
        ...prev,
        key: target.key,
        s: target.s,
        pane: target.pane,
        split: undefined,
        focus: undefined,
        title: undefined,
        program: undefined,
        preview: true,
      }
      delete replaced.customTitle
      delete replaced.color
      const next = tabs.map((x, i) => (i === previewIdx ? replaced : x))
      return { tabs: next, front: replaced.id, existing: null, changed: true }
    }
  }

  const created = {
    id: makeId(),
    key: target.key,
    s: target.s,
    ...(target.pane !== undefined ? { pane: target.pane } : {}),
    ...(mode === 'preview' ? { preview: true } : {}),
  } as T
  const next = [...tabs]
  const pinnedCount = next.filter((x) => x.pinned === true).length
  const frontIdx = front ? next.findIndex((x) => x.id === front) : -1
  const insertAt = Math.max(pinnedCount, frontIdx >= 0 ? frontIdx + 1 : next.length)
  next.splice(insertAt, 0, created)
  return { tabs: next, front: created.id, existing: null, changed: true }
}

// Promote a preview tab to a normal (pinned) tab by tab id.
export function pinAgentTab<T extends AgentTabLike>(
  tabs: readonly T[],
  id: string | null,
): { tabs: T[]; changed: boolean } {
  if (!id) return { tabs: [...tabs], changed: false }
  const idx = tabs.findIndex((x) => x.id === id)
  if (idx < 0 || !tabs[idx].preview) return { tabs: [...tabs], changed: false }
  const next = tabs.map((x, i) => (i === idx ? withoutPreview(x) : x))
  return { tabs: next, changed: true }
}

// Turn a normal (non-pinned) tab back into the single preview (unpinned) tab,
// promoting any other preview tab so the at-most-one-preview invariant holds.
// True left-pinned tabs (`pinned: true`) cannot be demoted to preview.
export function unpinAgentTab<T extends AgentTabLike>(
  tabs: readonly T[],
  id: string | null,
): { tabs: T[]; changed: boolean } {
  if (!id) return { tabs: [...tabs], changed: false }
  const idx = tabs.findIndex((x) => x.id === id)
  if (idx < 0 || tabs[idx].preview || tabs[idx].pinned === true) return { tabs: [...tabs], changed: false }
  const next = tabs.map((x, i) => (i === idx ? { ...x, preview: true } : x.preview ? withoutPreview(x) : x))
  return { tabs: next, changed: true }
}

// Toggle a tab's true left-locked pinned state (distinct from preview/normal).
// Draft tabs cannot be true-pinned. Pinning moves the tab to the end of the
// pinned cluster and strips `preview`; unpinning moves it to the start of the
// unpinned cluster right after remaining pinned tabs.
export function toggleTruePinAgentTab<T extends AgentTabLike>(
  tabs: readonly T[],
  id: string | null,
): { tabs: T[]; changed: boolean } {
  if (!id) return { tabs: [...tabs], changed: false }
  const idx = tabs.findIndex((x) => x.id === id)
  if (idx < 0) return { tabs: [...tabs], changed: false }
  const tab = tabs[idx]
  if (tab.key.startsWith('draft:')) return { tabs: [...tabs], changed: false }

  const remaining = tabs.filter((_, i) => i !== idx)
  const remainingPinnedCount = remaining.filter((x) => x.pinned === true).length
  let updated: T
  if (tab.pinned === true) {
    updated = { ...tab }
    delete updated.pinned
  } else {
    updated = { ...withoutPreview(tab), pinned: true }
  }
  const next = [...remaining]
  next.splice(remainingPinnedCount, 0, updated)
  return { tabs: next, changed: true }
}

// Set or clear a tab's custom user-defined title (trimmed, max 80 chars).
// Setting a non-empty title also promotes a preview tab to normal.
export function setAgentTabCustomTitle<T extends AgentTabLike>(
  tabs: readonly T[],
  id: string | null,
  customTitle: string | null | undefined,
): { tabs: T[]; changed: boolean } {
  if (!id) return { tabs: [...tabs], changed: false }
  const idx = tabs.findIndex((x) => x.id === id)
  if (idx < 0) return { tabs: [...tabs], changed: false }
  const tab = tabs[idx]
  const cleaned = sanitizeCustomTitle(customTitle)
  if (cleaned !== undefined) {
    if (tab.customTitle === cleaned && !tab.preview) {
      return { tabs: [...tabs], changed: false }
    }
    const updated: T = { ...withoutPreview(tab), customTitle: cleaned }
    return { tabs: tabs.map((x, i) => (i === idx ? updated : x)), changed: true }
  }
  if (!('customTitle' in tab)) {
    return { tabs: [...tabs], changed: false }
  }
  const updated = { ...tab }
  delete updated.customTitle
  return { tabs: tabs.map((x, i) => (i === idx ? updated : x)), changed: true }
}

// Set or clear a tab's 6-color tag. Setting a valid color also promotes a
// preview tab to normal.
export function setAgentTabColor<T extends AgentTabLike>(
  tabs: readonly T[],
  id: string | null,
  color: AgentTabColor | null | undefined,
): { tabs: T[]; changed: boolean } {
  if (!id) return { tabs: [...tabs], changed: false }
  const idx = tabs.findIndex((x) => x.id === id)
  if (idx < 0) return { tabs: [...tabs], changed: false }
  const tab = tabs[idx]
  const validColor = isValidAgentTabColor(color) ? color : undefined
  if (validColor !== undefined) {
    if (tab.color === validColor && !tab.preview) {
      return { tabs: [...tabs], changed: false }
    }
    const updated: T = { ...withoutPreview(tab), color: validColor }
    return { tabs: tabs.map((x, i) => (i === idx ? updated : x)), changed: true }
  }
  if (!('color' in tab)) {
    return { tabs: [...tabs], changed: false }
  }
  const updated = { ...tab }
  delete updated.color
  return { tabs: tabs.map((x, i) => (i === idx ? updated : x)), changed: true }
}

// Promote any preview tab hosting `key` (as primary or split pane) to a normal tab.
export function pinAgentTabByKey<T extends AgentTabLike>(
  tabs: readonly T[],
  key: string,
): { tabs: T[]; changed: boolean } {
  if (!key) return { tabs: [...tabs], changed: false }
  let changed = false
  const next = tabs.map((x) => {
    if (!x.preview || (x.key !== key && x.split !== key)) return x
    changed = true
    return withoutPreview(x)
  })
  return { tabs: next, changed }
}

// Reorder a tab in the tab bar; moving a preview tab also pins it (matches VSCode).
// Clamps destination within the tab's partition (pinned tabs stay within the
// left-pinned cluster; unpinned tabs stay to the right of pinned tabs).
export function moveAgentTab<T extends AgentTabLike>(
  tabs: readonly T[],
  id: string,
  to: number,
): { tabs: T[]; changed: boolean } {
  const from = tabs.findIndex((x) => x.id === id)
  if (from < 0 || to < 0 || to >= tabs.length) {
    return { tabs: [...tabs], changed: false }
  }
  const pinnedCount = tabs.filter((x) => x.pinned === true).length
  const clampedTo =
    tabs[from].pinned === true
      ? Math.max(0, Math.min(pinnedCount - 1, to))
      : Math.max(pinnedCount, Math.min(tabs.length - 1, to))
  if (clampedTo === from) {
    return { tabs: [...tabs], changed: false }
  }
  const next = [...tabs]
  const [moved] = next.splice(from, 1)
  next.splice(clampedTo, 0, withoutPreview(moved))
  return { tabs: next, changed: true }
}

// Expand the secondary split pane of the front tab into its own independent
// pinned tab: clears `split`/`focus` on the front tab first so opening the
// expanded target cannot match the old split reference and restore the split.
export function expandSplitAgentTab<T extends AgentTabLike>(
  tabs: readonly T[],
  front: string | null,
  target: OpenAgentTabTarget,
  makeId: () => string,
  liveKeys?: ReadonlySet<string>,
): OpenAgentTabResult<T> {
  let clearedChanged = false
  const cleared = tabs.map((x) => {
    if (x.id !== front || (x.split === undefined && x.focus === undefined)) return x
    clearedChanged = true
    const next = { ...x }
    delete next.split
    delete next.focus
    return next
  })
  const res = openAgentTab(cleared, front, target, 'pinned', makeId, liveKeys)
  return {
    ...res,
    changed: clearedChanged || res.changed,
  }
}

export type CloseAgentTabsResult<T extends AgentTabLike> = {
  tabs: T[]
  front: string | null
  nextTab: T | null
  closedFront: boolean
  changed: boolean
}

// Close all tabs whose primary agent matches closedKey (user actively closed
// that agent in Corral) and clear split references to closedKey in any other
// tab. If the front tab is closed, pick the adjacent tab (next to the right,
// else closest to the left, else null) — identical to clicking × on the tab.
export function closeAgentTabs<T extends AgentTabLike>(
  tabs: readonly T[],
  front: string | null,
  closedKey: string,
): CloseAgentTabsResult<T> {
  const closedIds = new Set(tabs.filter((x) => x.key === closedKey).map((x) => x.id))
  const at = front ? tabs.findIndex((x) => x.id === front) : -1
  let changed = closedIds.size > 0
  const remaining: T[] = []
  for (const tab of tabs) {
    if (closedIds.has(tab.id)) continue
    if (tab.split === closedKey) {
      changed = true
      remaining.push({ ...tab, split: undefined, focus: undefined })
    } else {
      remaining.push(tab)
    }
  }
  const closedFront = !!front && closedIds.has(front)
  if (!closedFront) {
    return { tabs: remaining, front, nextTab: null, closedFront: false, changed }
  }
  const nextTab =
    (at >= 0 ? tabs.slice(at + 1).find((x) => !closedIds.has(x.id)) : undefined) ??
    (at > 0 ? [...tabs.slice(0, at)].reverse().find((x) => !closedIds.has(x.id)) : undefined) ??
    null
  const resolvedNext = nextTab ? (remaining.find((x) => x.id === nextTab.id) ?? null) : null
  return {
    tabs: remaining,
    front: resolvedNext?.id ?? null,
    nextTab: resolvedNext,
    closedFront: true,
    changed: true,
  }
}

// Migrate agent tab keys when a tmux session is renamed so open tabs keep
// pointing at the renamed tmux session instead of appearing ended.
export function migrateAgentTabsKey<T extends AgentTabLike>(
  tabs: readonly T[],
  oldKey: string,
  newKey: string,
): { tabs: T[]; changed: boolean } {
  if (!oldKey || !newKey || oldKey === newKey) return { tabs: [...tabs], changed: false }
  let changed = false
  const next = tabs.map((tab) => {
    const keyHit = tab.key === oldKey
    const splitHit = tab.split === oldKey
    if (!keyHit && !splitHit) return tab
    changed = true
    return {
      ...tab,
      ...(keyHit ? { key: newKey } : {}),
      ...(splitHit ? { split: newKey } : {}),
    }
  })
  return { tabs: next, changed }
}

// Event dispatched when the user actively closes an agent pane from another
// surface (e.g. Terminal's close_pane shortcut) so AgentsChat closes its tab
// instead of treating it as an unexpected exit.
export const AGENT_CLOSED_EVENT = 'corral:agent-closed'

export function notifyAgentClosed(key: string) {
  if (typeof window === 'undefined' || !key) return
  window.dispatchEvent(new CustomEvent<{ key: string }>(AGENT_CLOSED_EVENT, { detail: { key } }))
}

// ============================================================================
// VS Code-style Editor Group Workspace Model (Phase 1: up to 2 groups, row/col)
// ============================================================================

export type SplitDirection = 'row' | 'col'

export type AgentTabGroup<T extends AgentTabLike = AgentTabLike> = {
  id: string
  tabs: T[]
  front: string | null
}

export type AgentWorkspaceState<T extends AgentTabLike = AgentTabLike> = {
  groups: AgentTabGroup<T>[]
  focusedGroupId: string
  direction: SplitDirection
  ratioRow: number
  ratioCol: number
}

export type ViewportInfo = {
  width: number
  height: number
  isPhone?: boolean
  isCoarse?: boolean
}

export type TabDropTarget =
  | { kind: 'split'; direction: SplitDirection }
  | { kind: 'move'; targetGroupId: string; insertIndex?: number }
  | null

export type PersistedWorkspaceV2<T extends AgentTabLike = AgentTabLike> = {
  v: 2
  user: number
  groups: AgentTabGroup<T>[]
  focusedGroupId: string
  direction: SplitDirection
  ratioRow: number
  ratioCol: number
}

export type LegacyWorkspaceHints = {
  frontId?: string | null
  splitDir?: string | null
  splitPctRow?: string | number | null
  splitPctCol?: string | number | null
  // Per-window view state from sessionStorage (only applied for v2 loads).
  windowFocusedGroupId?: string | null
  windowGroupFronts?: Record<string, string | null> | null
}

export const DEFAULT_GROUP_ID = 'g1'
export const MIN_SPLIT_WIDTH = 900
// Minimum height per top/bottom pane: tab bar (~44) + header (~48) + >=120px thread + full composer (~108) + headroom.
export const MIN_SPLIT_COL_PANE_HEIGHT = 340
// Minimum viewport height to allow top/bottom split (2 panes + workbench status bar).
export const MIN_SPLIT_COL_HEIGHT = 720
// Minimum width per left/right pane when resizing the splitter.
export const MIN_SPLIT_ROW_PANE_WIDTH = 340
// Auto-fold the left agent sidebar on split below this width (covers 1180px landscape tablets).
export const SPLIT_AUTO_FOLD_SIDE_WIDTH = 1280
export const SPLIT_RATIO_MIN = 25
export const SPLIT_RATIO_MAX = 75
export const SPLIT_RATIO_DEFAULT = 50

export function clampSplitRatio(v: unknown, fallback = SPLIT_RATIO_DEFAULT): number {
  const n = typeof v === 'number' ? v : typeof v === 'string' && v.trim() !== '' ? Number(v) : NaN
  if (!Number.isFinite(n)) return fallback
  const clamped = Math.min(SPLIT_RATIO_MAX, Math.max(SPLIT_RATIO_MIN, n))
  return Math.round(clamped * 10) / 10
}

// Clamp split ratio so neither pane shrinks below minPanePx inside a container of spanPx.
export function clampSplitRatioForSpan(
  v: unknown,
  spanPx: number,
  minPanePx: number,
  fallback = SPLIT_RATIO_DEFAULT,
): number {
  const base = clampSplitRatio(v, fallback)
  if (!Number.isFinite(spanPx) || spanPx <= 0 || !Number.isFinite(minPanePx) || minPanePx <= 0) {
    return base
  }
  if (spanPx <= minPanePx * 2) return SPLIT_RATIO_DEFAULT
  const minPct = Math.max(SPLIT_RATIO_MIN, (minPanePx / spanPx) * 100)
  const maxPct = Math.min(SPLIT_RATIO_MAX, 100 - minPct)
  if (minPct >= maxPct) return SPLIT_RATIO_DEFAULT
  const clamped = Math.min(maxPct, Math.max(minPct, base))
  return Math.round(clamped * 10) / 10
}

// Split is available only on desktops and landscape tablets (wide, non-phone,
// and not portrait touch tablets). Narrow/portrait screens degrade gracefully.
export function canSplitViewport(vp: ViewportInfo): boolean {
  if (vp.isPhone) return false
  if (!Number.isFinite(vp.width) || vp.width < MIN_SPLIT_WIDTH) return false
  if (vp.isCoarse && Number.isFinite(vp.height) && vp.height > vp.width) return false
  return true
}

// Top/bottom split additionally requires enough vertical space for two panes
// each fitting header + >=120px conversation body + full composer.
export function canSplitColViewport(vp: ViewportInfo): boolean {
  if (!canSplitViewport(vp)) return false
  return Number.isFinite(vp.height) && vp.height >= MIN_SPLIT_COL_HEIGHT
}

export function effectiveSplitDirection(direction: SplitDirection, vp: ViewportInfo): SplitDirection {
  if (direction === 'col' && !canSplitColViewport(vp)) return 'row'
  return direction
}

export type SplitAutoFoldDecision = {
  fold: boolean
  nextAutoFolded: boolean
  nextUserExpanded: boolean
}

// Decide whether to auto-fold the left sidebar while a 2-pane split exists:
// - Exiting split (groups < 2) resets the session flags.
// - Once the user manually expands the sidebar during a split session, never
//   auto-fold again across rotations or resizes.
// - Otherwise, when split is visible at width < SPLIT_AUTO_FOLD_SIDE_WIDTH and
//   we have not auto-folded for this split session yet (covers entering split,
//   restoring a split on load, and shrinking a wide split below 1280px), fold once.
export function decideSplitAutoFoldSide(params: {
  hasSplitGroups: boolean
  isSplitVisible: boolean
  width: number
  autoFolded: boolean
  userExpanded: boolean
}): SplitAutoFoldDecision {
  if (!params.hasSplitGroups) {
    return { fold: false, nextAutoFolded: false, nextUserExpanded: false }
  }
  if (params.userExpanded) {
    return { fold: false, nextAutoFolded: params.autoFolded, nextUserExpanded: true }
  }
  if (params.isSplitVisible && Number.isFinite(params.width) && params.width < SPLIT_AUTO_FOLD_SIDE_WIDTH && !params.autoFolded) {
    return { fold: true, nextAutoFolded: true, nextUserExpanded: false }
  }
  return { fold: false, nextAutoFolded: params.autoFolded, nextUserExpanded: false }
}

function stripLegacySplit<T extends AgentTabLike>(tab: T): T {
  if (!('split' in tab) && !('focus' in tab)) return tab
  const next = { ...tab }
  delete next.split
  delete next.focus
  return next
}

function pickAdjacentTabId<T extends AgentTabLike>(
  originalTabs: readonly T[],
  removedIds: ReadonlySet<string>,
  frontId: string | null,
): string | null {
  if (!frontId || !removedIds.has(frontId)) {
    const kept = originalTabs.find((x) => x.id === frontId && !removedIds.has(x.id))
    return kept ? kept.id : (originalTabs.find((x) => !removedIds.has(x.id))?.id ?? null)
  }
  const at = originalTabs.findIndex((x) => x.id === frontId)
  const right = at >= 0 ? originalTabs.slice(at + 1).find((x) => !removedIds.has(x.id)) : undefined
  if (right) return right.id
  const left = at > 0 ? [...originalTabs.slice(0, at)].reverse().find((x) => !removedIds.has(x.id)) : undefined
  if (left) return left.id
  return originalTabs.find((x) => !removedIds.has(x.id))?.id ?? null
}

export function createEmptyWorkspace<T extends AgentTabLike>(groupId = DEFAULT_GROUP_ID): AgentWorkspaceState<T> {
  return {
    groups: [{ id: groupId, tabs: [], front: null }],
    focusedGroupId: groupId,
    direction: 'row',
    ratioRow: SPLIT_RATIO_DEFAULT,
    ratioCol: SPLIT_RATIO_DEFAULT,
  }
}

// Enforce workspace invariants:
// - 1 or 2 groups max (never >2 in Phase 1).
// - When 2 groups exist, both are non-empty (empty group collapses back to 1).
// - Each agent key and tab id appears at most once across all groups.
// - At most one preview tab per group; legacy `split`/`focus` fields stripped.
// - Each group's `front` is a valid tab id in that group (or null if empty).
// - `focusedGroupId` always points to an existing group.
export function normalizeWorkspace<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
): AgentWorkspaceState<T> {
  const seenKeys = new Set<string>()
  const seenIds = new Set<string>()
  const seenGroupIds = new Set<string>()
  const rawGroups = Array.isArray(state.groups) ? state.groups.slice(0, 2) : []
  const cleanedGroups: AgentTabGroup<T>[] = []

  for (let i = 0; i < rawGroups.length; i++) {
    const g = rawGroups[i]
    if (!g || typeof g.id !== 'string' || !g.id || seenGroupIds.has(g.id)) continue
    seenGroupIds.add(g.id)
    const validTabs: T[] = []
    if (Array.isArray(g.tabs)) {
      for (const tab of g.tabs) {
        if (!tab || typeof tab.id !== 'string' || !tab.id || typeof tab.key !== 'string' || !tab.key || typeof tab.s !== 'string') continue
        if (seenKeys.has(tab.key) || seenIds.has(tab.id)) continue
        seenKeys.add(tab.key)
        seenIds.add(tab.id)
        validTabs.push(stripLegacySplit(tab))
      }
    }
    const normalizedTabs = normalizeAgentTabs(validTabs)
    const front =
      g.front && normalizedTabs.some((x) => x.id === g.front)
        ? g.front
        : (normalizedTabs[0]?.id ?? null)
    cleanedGroups.push({ id: g.id, tabs: normalizedTabs, front })
  }

  let groups: AgentTabGroup<T>[]
  if (cleanedGroups.length === 0) {
    groups = [{ id: DEFAULT_GROUP_ID, tabs: [], front: null }]
  } else if (cleanedGroups.length === 2) {
    const nonEmpty = cleanedGroups.filter((g) => g.tabs.length > 0)
    if (nonEmpty.length === 2) {
      groups = nonEmpty
    } else if (nonEmpty.length === 1) {
      groups = nonEmpty
    } else {
      groups = [{ id: cleanedGroups[0].id, tabs: [], front: null }]
    }
  } else {
    groups = cleanedGroups
  }

  const focusedGroupId = groups.some((g) => g.id === state.focusedGroupId)
    ? state.focusedGroupId
    : groups[0].id
  const direction: SplitDirection = state.direction === 'col' ? 'col' : 'row'
  const ratioRow = clampSplitRatio(state.ratioRow)
  const ratioCol = clampSplitRatio(state.ratioCol)

  return { groups, focusedGroupId, direction, ratioRow, ratioCol }
}

export function getFocusedGroup<T extends AgentTabLike>(state: AgentWorkspaceState<T>): AgentTabGroup<T> {
  return state.groups.find((g) => g.id === state.focusedGroupId) ?? state.groups[0]
}

export function getFocusedTab<T extends AgentTabLike>(state: AgentWorkspaceState<T>): T | null {
  const g = getFocusedGroup(state)
  if (!g) return null
  return g.tabs.find((x) => x.id === g.front) ?? g.tabs[0] ?? null
}

// On narrow/phone/portrait-tablet viewports, degrade to showing only the
// focused group while preserving all groups and tabs in state.
export function getVisibleGroups<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  canSplit: boolean,
): AgentTabGroup<T>[] {
  if (canSplit || state.groups.length <= 1) return state.groups
  return [getFocusedGroup(state)]
}

export function flattenWorkspaceTabs<T extends AgentTabLike>(state: AgentWorkspaceState<T>): T[] {
  const out: T[] = []
  for (const g of state.groups) out.push(...g.tabs)
  return out
}

export function findAgentInWorkspace<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  key: string,
): { group: AgentTabGroup<T>; groupIndex: number; tab: T; tabIndex: number } | null {
  for (let gi = 0; gi < state.groups.length; gi++) {
    const group = state.groups[gi]
    const tabIndex = group.tabs.findIndex((t) => t.key === key)
    if (tabIndex >= 0) return { group, groupIndex: gi, tab: group.tabs[tabIndex], tabIndex }
  }
  return null
}

export function findTabInWorkspace<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  tabId: string,
): { group: AgentTabGroup<T>; groupIndex: number; tab: T; tabIndex: number } | null {
  for (let gi = 0; gi < state.groups.length; gi++) {
    const group = state.groups[gi]
    const tabIndex = group.tabs.findIndex((t) => t.id === tabId)
    if (tabIndex >= 0) return { group, groupIndex: gi, tab: group.tabs[tabIndex], tabIndex }
  }
  return null
}

export function getActiveSplitRatio<T extends AgentTabLike>(state: AgentWorkspaceState<T>): number {
  return state.direction === 'col' ? state.ratioCol : state.ratioRow
}

export type OpenInWorkspaceResult<T extends AgentTabLike> = {
  state: AgentWorkspaceState<T>
  groupId: string
  tabId: string
  existing: T | null
  changed: boolean
}

// Open or focus an agent in the workspace:
// - If already open in ANY group (focused or other), switch focus to that group
//   and activate its tab rather than opening a duplicate.
// - Otherwise open in `targetGroupId` (or the focused group) using VS Code
//   preview/pinned tab semantics.
export function openAgentInWorkspace<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  target: OpenAgentTabTarget,
  mode: 'preview' | 'pinned',
  makeId: () => string,
  targetGroupId?: string,
): OpenInWorkspaceResult<T> {
  const found = findAgentInWorkspace(state, target.key)
  if (found) {
    const { group, tab, tabIndex } = found
    const needSync = tab.s !== target.s || (tab.pane ?? '') !== (target.pane ?? '')
    const needPin = mode === 'pinned' && !!tab.preview
    const needFront = group.front !== tab.id
    const needFocus = state.focusedGroupId !== group.id
    if (!needSync && !needPin && !needFront && !needFocus) {
      return { state, groupId: group.id, tabId: tab.id, existing: tab, changed: false }
    }
    const updatedBase: T = needSync ? { ...tab, s: target.s, pane: target.pane } : tab
    const updatedTab: T = needPin ? withoutPreview(updatedBase) : updatedBase
    const nextGroups = state.groups.map((g) => {
      if (g.id !== group.id) return g
      const nextTabs = updatedTab === tab ? g.tabs : g.tabs.map((x, i) => (i === tabIndex ? updatedTab : x))
      return { ...g, tabs: nextTabs, front: updatedTab.id }
    })
    return {
      state: { ...state, groups: nextGroups, focusedGroupId: group.id },
      groupId: group.id,
      tabId: updatedTab.id,
      existing: updatedTab,
      changed: true,
    }
  }

  const dest =
    (targetGroupId ? state.groups.find((g) => g.id === targetGroupId) : undefined) ??
    getFocusedGroup(state)
  const res = openAgentTab(dest.tabs, dest.front, target, mode, makeId)
  const nextGroups = state.groups.map((g) =>
    g.id === dest.id ? { ...g, tabs: res.tabs, front: res.front } : g,
  )
  return {
    state: { ...state, groups: nextGroups, focusedGroupId: dest.id },
    groupId: dest.id,
    tabId: res.front,
    existing: null,
    changed: true,
  }
}

// Split a tab from the single group into a new second group in `direction`
// ('row' = split right, 'col' = split down). Moves the tab (pinned) into the
// new group and focuses the new group. Requires at least 2 tabs in the group
// so the original group does not become empty.
export function splitAgentTab<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  tabId: string,
  direction: SplitDirection,
  makeGroupId: () => string,
): { state: AgentWorkspaceState<T>; changed: boolean } {
  if (state.groups.length !== 1) return { state, changed: false }
  const g0 = state.groups[0]
  if (g0.tabs.length < 2) return { state, changed: false }
  const idx = g0.tabs.findIndex((x) => x.id === tabId)
  if (idx < 0) return { state, changed: false }

  const moved = withoutPreview(stripLegacySplit(g0.tabs[idx]))
  const removedIds = new Set([tabId])
  const remainingTabs = g0.tabs.filter((x) => x.id !== tabId)
  const nextFront0 = pickAdjacentTabId(g0.tabs, removedIds, g0.front)

  let newGroupId = makeGroupId()
  if (!newGroupId || newGroupId === g0.id) newGroupId = g0.id === 'g1' ? 'g2' : 'g1'

  const nextGroups: AgentTabGroup<T>[] = [
    { ...g0, tabs: remainingTabs, front: nextFront0 },
    { id: newGroupId, tabs: [moved], front: moved.id },
  ]
  return {
    state: {
      ...state,
      groups: nextGroups,
      focusedGroupId: newGroupId,
      direction,
    },
    changed: true,
  }
}

// Open an agent directly in a split pane (used by Alt+click, sidebar "Open in
// split view", lineage split, and auto-split for newly spawned subagents).
export function openAgentInSplit<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  target: OpenAgentTabTarget,
  direction: SplitDirection,
  makeId: () => string,
  makeGroupId: () => string,
): { state: AgentWorkspaceState<T>; groupId: string; tabId: string; changed: boolean } {
  if (state.groups.length === 1) {
    const g0 = state.groups[0]
    if (g0.tabs.length === 0) {
      const opened = openAgentInWorkspace(state, target, 'pinned', makeId, g0.id)
      return { state: opened.state, groupId: opened.groupId, tabId: opened.tabId, changed: opened.changed }
    }
    const existingIdx = g0.tabs.findIndex((x) => x.key === target.key)
    if (existingIdx >= 0) {
      const existing = g0.tabs[existingIdx]
      if (g0.tabs.length < 2) {
        const opened = openAgentInWorkspace(state, target, 'pinned', makeId, g0.id)
        return { state: opened.state, groupId: opened.groupId, tabId: opened.tabId, changed: opened.changed }
      }
      const syncedTabs = g0.tabs.map((x, i) =>
        i === existingIdx ? { ...x, s: target.s, pane: target.pane } : x,
      )
      const syncedState: AgentWorkspaceState<T> = {
        ...state,
        groups: [{ ...g0, tabs: syncedTabs }],
      }
      const splitRes = splitAgentTab(syncedState, existing.id, direction, makeGroupId)
      const g1 = splitRes.state.groups[1] ?? splitRes.state.groups[0]
      return { state: splitRes.state, groupId: g1.id, tabId: existing.id, changed: true }
    }

    // Not open yet: pin current front tab in group 0, create group 1 with target.
    const pinnedG0Tabs = g0.tabs.map((x) => (x.id === g0.front && x.preview ? withoutPreview(x) : x))
    const created = {
      id: makeId(),
      key: target.key,
      s: target.s,
      ...(target.pane !== undefined ? { pane: target.pane } : {}),
    } as T
    let newGroupId = makeGroupId()
    if (!newGroupId || newGroupId === g0.id) newGroupId = g0.id === 'g1' ? 'g2' : 'g1'
    return {
      state: {
        ...state,
        groups: [
          { ...g0, tabs: pinnedG0Tabs },
          { id: newGroupId, tabs: [created], front: created.id },
        ],
        focusedGroupId: newGroupId,
        direction,
      },
      groupId: newGroupId,
      tabId: created.id,
      changed: true,
    }
  }

  // Already 2 groups: target the non-focused group unless already open there.
  const focused = getFocusedGroup(state)
  const other = state.groups.find((g) => g.id !== focused.id)!
  const inOther = other.tabs.find((x) => x.key === target.key)
  if (inOther) {
    const opened = openAgentInWorkspace(state, target, 'pinned', makeId, other.id)
    return { state: opened.state, groupId: opened.groupId, tabId: opened.tabId, changed: opened.changed }
  }
  const inFocused = focused.tabs.find((x) => x.key === target.key)
  if (inFocused) {
    // If it's the only tab in the focused group, moving it would collapse the split; just focus it.
    if (focused.tabs.length < 2) {
      const opened = openAgentInWorkspace(state, target, 'pinned', makeId, focused.id)
      return { state: opened.state, groupId: opened.groupId, tabId: opened.tabId, changed: opened.changed }
    }
    const syncedGroups = state.groups.map((g) =>
      g.id === focused.id
        ? { ...g, tabs: g.tabs.map((x) => (x.id === inFocused.id ? { ...x, s: target.s, pane: target.pane } : x)) }
        : g,
    )
    const moved = moveTabInWorkspace({ ...state, groups: syncedGroups }, inFocused.id, other.id)
    return { state: moved.state, groupId: other.id, tabId: inFocused.id, changed: moved.changed }
  }
  const opened = openAgentInWorkspace(state, target, 'pinned', makeId, other.id)
  return { state: opened.state, groupId: opened.groupId, tabId: opened.tabId, changed: opened.changed }
}

// Move a tab either within its own group (reorder) or to the other group at
// `targetIndex` (appending when omitted). Moving a preview tab pins it.
// If moving empties the source group, that group disappears (back to 1 group).
export function moveTabInWorkspace<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  tabId: string,
  targetGroupId: string,
  targetIndex?: number,
): { state: AgentWorkspaceState<T>; changed: boolean } {
  const found = findTabInWorkspace(state, tabId)
  if (!found) return { state, changed: false }
  const { group: sourceGroup, tab } = found
  const destGroup = state.groups.find((g) => g.id === targetGroupId)
  if (!destGroup) return { state, changed: false }

  if (sourceGroup.id === destGroup.id) {
    const rawTo = targetIndex ?? sourceGroup.tabs.length - 1
    const clampedTo = Math.max(0, Math.min(sourceGroup.tabs.length - 1, rawTo))
    const reordered = moveAgentTab(sourceGroup.tabs, tabId, clampedTo)
    if (!reordered.changed) return { state, changed: false }
    return {
      state: {
        ...state,
        groups: state.groups.map((g) => (g.id === sourceGroup.id ? { ...g, tabs: reordered.tabs } : g)),
      },
      changed: true,
    }
  }

  const movedTab = withoutPreview(stripLegacySplit(tab))
  const removedIds = new Set([tabId])
  const remainingSourceTabs = sourceGroup.tabs.filter((x) => x.id !== tabId)
  const nextSourceFront = pickAdjacentTabId(sourceGroup.tabs, removedIds, sourceGroup.front)

  const destTabs = [...destGroup.tabs]
  const destPinnedCount = destTabs.filter((x) => x.pinned === true).length
  const minIdx = movedTab.pinned === true ? 0 : destPinnedCount
  const maxIdx = movedTab.pinned === true ? destPinnedCount : destTabs.length
  const clampedIdx =
    targetIndex === undefined
      ? maxIdx
      : Math.max(minIdx, Math.min(maxIdx, targetIndex))
  destTabs.splice(clampedIdx, 0, movedTab)

  const updatedDest: AgentTabGroup<T> = {
    ...destGroup,
    tabs: destTabs,
    front: movedTab.id,
  }

  if (remainingSourceTabs.length === 0) {
    return {
      state: {
        ...state,
        groups: [updatedDest],
        focusedGroupId: updatedDest.id,
      },
      changed: true,
    }
  }

  const updatedSource: AgentTabGroup<T> = {
    ...sourceGroup,
    tabs: remainingSourceTabs,
    front: nextSourceFront,
  }
  const nextGroups = state.groups.map((g) =>
    g.id === sourceGroup.id ? updatedSource : g.id === destGroup.id ? updatedDest : g,
  )
  return {
    state: {
      ...state,
      groups: nextGroups,
      focusedGroupId: updatedDest.id,
    },
    changed: true,
  }
}

export function moveTabToOtherGroup<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  tabId: string,
): { state: AgentWorkspaceState<T>; changed: boolean } {
  if (state.groups.length !== 2) return { state, changed: false }
  const found = findTabInWorkspace(state, tabId)
  if (!found) return { state, changed: false }
  const other = state.groups.find((g) => g.id !== found.group.id)
  if (!other) return { state, changed: false }
  return moveTabInWorkspace(state, tabId, other.id)
}

// Close one or more tabs by id. If a group becomes empty while another group
// still has tabs, the empty group disappears and focus moves to the surviving
// group. If all tabs across all groups are closed, a single empty group remains.
export function closeTabsInWorkspace<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  tabIds: ReadonlySet<string>,
): { state: AgentWorkspaceState<T>; changed: boolean } {
  if (tabIds.size === 0) return { state, changed: false }
  let changed = false
  const updatedGroups = state.groups.map((g) => {
    const hasAny = g.tabs.some((x) => tabIds.has(x.id))
    if (!hasAny) return g
    changed = true
    const remaining = g.tabs.filter((x) => !tabIds.has(x.id))
    const nextFront = pickAdjacentTabId(g.tabs, tabIds, g.front)
    return { ...g, tabs: remaining, front: nextFront }
  })
  if (!changed) return { state, changed: false }

  if (updatedGroups.length === 2) {
    const nonEmpty = updatedGroups.filter((g) => g.tabs.length > 0)
    if (nonEmpty.length === 1) {
      return {
        state: {
          ...state,
          groups: nonEmpty,
          focusedGroupId: nonEmpty[0].id,
        },
        changed: true,
      }
    }
    if (nonEmpty.length === 0) {
      return {
        state: {
          ...state,
          groups: [{ id: updatedGroups[0].id, tabs: [], front: null }],
          focusedGroupId: updatedGroups[0].id,
        },
        changed: true,
      }
    }
  }

  return {
    state: {
      ...state,
      groups: updatedGroups,
    },
    changed: true,
  }
}

export function closeAgentInWorkspace<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  closedKey: string,
): { state: AgentWorkspaceState<T>; changed: boolean } {
  const ids = new Set<string>()
  for (const g of state.groups) {
    for (const tab of g.tabs) {
      if (tab.key === closedKey) ids.add(tab.id)
    }
  }
  return closeTabsInWorkspace(state, ids)
}

export function focusGroupInWorkspace<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  groupId: string,
): { state: AgentWorkspaceState<T>; changed: boolean } {
  if (state.focusedGroupId === groupId || !state.groups.some((g) => g.id === groupId)) {
    return { state, changed: false }
  }
  return { state: { ...state, focusedGroupId: groupId }, changed: true }
}

export function activateTabInWorkspace<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  groupId: string,
  tabId: string,
): { state: AgentWorkspaceState<T>; changed: boolean } {
  const group = state.groups.find((g) => g.id === groupId)
  if (!group || !group.tabs.some((x) => x.id === tabId)) return { state, changed: false }
  if (group.front === tabId && state.focusedGroupId === groupId) return { state, changed: false }
  return {
    state: {
      ...state,
      groups: state.groups.map((g) => (g.id === groupId ? { ...g, front: tabId } : g)),
      focusedGroupId: groupId,
    },
    changed: true,
  }
}

export function pinTabInWorkspace<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  tabId: string | null,
): { state: AgentWorkspaceState<T>; changed: boolean } {
  if (!tabId) return { state, changed: false }
  let changed = false
  const nextGroups = state.groups.map((g) => {
    const res = pinAgentTab(g.tabs, tabId)
    if (!res.changed) return g
    changed = true
    return { ...g, tabs: res.tabs }
  })
  return changed ? { state: { ...state, groups: nextGroups }, changed: true } : { state, changed: false }
}

export function unpinTabInWorkspace<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  tabId: string | null,
): { state: AgentWorkspaceState<T>; changed: boolean } {
  if (!tabId) return { state, changed: false }
  let changed = false
  const nextGroups = state.groups.map((g) => {
    const res = unpinAgentTab(g.tabs, tabId)
    if (!res.changed) return g
    changed = true
    return { ...g, tabs: res.tabs }
  })
  return changed ? { state: { ...state, groups: nextGroups }, changed: true } : { state, changed: false }
}

export function toggleTruePinInWorkspace<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  tabId: string,
): { state: AgentWorkspaceState<T>; changed: boolean } {
  if (!tabId) return { state, changed: false }
  let changed = false
  const nextGroups = state.groups.map((g) => {
    const res = toggleTruePinAgentTab(g.tabs, tabId)
    if (!res.changed) return g
    changed = true
    return { ...g, tabs: res.tabs }
  })
  return changed ? { state: { ...state, groups: nextGroups }, changed: true } : { state, changed: false }
}

export function renameTabInWorkspace<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  tabId: string,
  customTitle: string | null | undefined,
): { state: AgentWorkspaceState<T>; changed: boolean } {
  if (!tabId) return { state, changed: false }
  let changed = false
  const nextGroups = state.groups.map((g) => {
    const res = setAgentTabCustomTitle(g.tabs, tabId, customTitle)
    if (!res.changed) return g
    changed = true
    return { ...g, tabs: res.tabs }
  })
  return changed ? { state: { ...state, groups: nextGroups }, changed: true } : { state, changed: false }
}

export function setTabColorInWorkspace<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  tabId: string,
  color: AgentTabColor | null | undefined,
): { state: AgentWorkspaceState<T>; changed: boolean } {
  if (!tabId) return { state, changed: false }
  let changed = false
  const nextGroups = state.groups.map((g) => {
    const res = setAgentTabColor(g.tabs, tabId, color)
    if (!res.changed) return g
    changed = true
    return { ...g, tabs: res.tabs }
  })
  return changed ? { state: { ...state, groups: nextGroups }, changed: true } : { state, changed: false }
}

export function pinTabByKeyInWorkspace<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  key: string,
): { state: AgentWorkspaceState<T>; changed: boolean } {
  if (!key) return { state, changed: false }
  let changed = false
  const nextGroups = state.groups.map((g) => {
    const res = pinAgentTabByKey(g.tabs, key)
    if (!res.changed) return g
    changed = true
    return { ...g, tabs: res.tabs }
  })
  return changed ? { state: { ...state, groups: nextGroups }, changed: true } : { state, changed: false }
}

export function setSplitDirectionInWorkspace<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  direction: SplitDirection,
): { state: AgentWorkspaceState<T>; changed: boolean } {
  if (state.direction === direction) return { state, changed: false }
  return { state: { ...state, direction }, changed: true }
}

export function setSplitRatioInWorkspace<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  ratio: number,
  direction: SplitDirection = state.direction,
): { state: AgentWorkspaceState<T>; changed: boolean } {
  const clamped = clampSplitRatio(ratio)
  if (direction === 'col') {
    if (state.ratioCol === clamped) return { state, changed: false }
    return { state: { ...state, ratioCol: clamped }, changed: true }
  }
  if (state.ratioRow === clamped) return { state, changed: false }
  return { state: { ...state, ratioRow: clamped }, changed: true }
}

export function swapGroupsInWorkspace<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
): { state: AgentWorkspaceState<T>; changed: boolean } {
  if (state.groups.length !== 2) return { state, changed: false }
  return {
    state: { ...state, groups: [state.groups[1], state.groups[0]] },
    changed: true,
  }
}

// Merge two groups back into one group without losing any tabs, focusing
// `focusTabId` (or the currently focused tab) and promoting it if preview.
export function mergeGroupsInWorkspace<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  focusTabId?: string | null,
): { state: AgentWorkspaceState<T>; changed: boolean } {
  if (state.groups.length <= 1) return { state, changed: false }
  const [g0, g1] = state.groups
  const merged = normalizeAgentTabs([...g0.tabs, ...g1.tabs])
  const targetFront =
    (focusTabId && merged.some((x) => x.id === focusTabId) ? focusTabId : null) ??
    getFocusedTab(state)?.id ??
    merged[0]?.id ??
    null
  const finalTabs = targetFront
    ? merged.map((x) => (x.id === targetFront && x.preview ? withoutPreview(x) : x))
    : merged
  return {
    state: {
      ...state,
      groups: [{ id: g0.id, tabs: finalTabs, front: targetFront }],
      focusedGroupId: g0.id,
    },
    changed: true,
  }
}

export function migrateWorkspaceKey<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  oldKey: string,
  newKey: string,
): { state: AgentWorkspaceState<T>; changed: boolean } {
  if (!oldKey || !newKey || oldKey === newKey) return { state, changed: false }
  const existingNew = findAgentInWorkspace(state, newKey)
  if (!existingNew) {
    let changed = false
    const nextGroups = state.groups.map((g) => {
      const res = migrateAgentTabsKey(g.tabs, oldKey, newKey)
      if (!res.changed) return g
      changed = true
      return { ...g, tabs: res.tabs }
    })
    return changed ? { state: { ...state, groups: nextGroups }, changed: true } : { state, changed: false }
  }

  // `newKey` already exists in the workspace: deduplicate while preserving
  // pinned status and redirecting `front` if the dropped duplicate was active.
  let changed = false
  let promoteExistingNew = false
  const nextGroups = state.groups.map((g) => {
    const oldIdx = g.tabs.findIndex((t) => t.key === oldKey)
    const newIdx = g.tabs.findIndex((t) => t.key === newKey)
    const hasSplitRef = g.tabs.some((t) => t.split === oldKey)
    if (oldIdx < 0 && !hasSplitRef) return g

    changed = true
    let nextFront = g.front
    let nextTabs: T[]

    if (oldIdx >= 0 && newIdx >= 0) {
      const oldTab = g.tabs[oldIdx]
      const newTab = g.tabs[newIdx]
      if (!oldTab.preview && newTab.preview) {
        const upgraded: T = withoutPreview({
          ...oldTab,
          key: newKey,
          s: newTab.s || oldTab.s,
          pane: newTab.pane ?? oldTab.pane,
          ...(oldTab.split === oldKey ? { split: newKey } : {}),
        })
        nextTabs = g.tabs
          .filter((_, i) => i !== newIdx)
          .map((t) => {
            if (t.id === oldTab.id) return upgraded
            return t.split === oldKey ? { ...t, split: newKey } : t
          })
        if (nextFront === newTab.id) nextFront = oldTab.id
      } else {
        nextTabs = g.tabs
          .filter((_, i) => i !== oldIdx)
          .map((t) => (t.split === oldKey ? { ...t, split: newKey } : t))
        if (nextFront === oldTab.id) nextFront = newTab.id
      }
    } else if (oldIdx >= 0) {
      const oldTab = g.tabs[oldIdx]
      if (!oldTab.preview && existingNew.tab.preview) promoteExistingNew = true
      nextTabs = g.tabs
        .filter((_, i) => i !== oldIdx)
        .map((t) => (t.split === oldKey ? { ...t, split: newKey } : t))
      if (nextFront === oldTab.id) {
        const fallback = nextTabs[Math.min(oldIdx, nextTabs.length - 1)] ?? null
        nextFront = fallback?.id ?? null
      }
    } else {
      nextTabs = g.tabs.map((t) => (t.split === oldKey ? { ...t, split: newKey } : t))
    }

    return { ...g, tabs: nextTabs, front: nextFront }
  })

  if (!changed) return { state, changed: false }

  const promotedGroups = promoteExistingNew
    ? nextGroups.map((g) =>
        g.id === existingNew.group.id
          ? { ...g, tabs: g.tabs.map((t) => (t.id === existingNew.tab.id && t.preview ? withoutPreview(t) : t)) }
          : g,
      )
    : nextGroups

  const nonEmpty = promotedGroups.length > 1 ? promotedGroups.filter((g) => g.tabs.length > 0) : promotedGroups
  const finalGroups = nonEmpty.length > 0 ? nonEmpty : [promotedGroups[0]]
  const focusedGroupId = finalGroups.some((g) => g.id === state.focusedGroupId) ? state.focusedGroupId : finalGroups[0].id

  return {
    state: {
      ...state,
      groups: finalGroups,
      focusedGroupId,
    },
    changed: true,
  }
}

export function mapWorkspaceTabs<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  fn: (tab: T) => T,
): { state: AgentWorkspaceState<T>; changed: boolean } {
  let changed = false
  const nextGroups = state.groups.map((g) => {
    let gChanged = false
    const nextTabs = g.tabs.map((tab) => {
      const updated = fn(tab)
      if (updated !== tab) {
        gChanged = true
        changed = true
      }
      return updated
    })
    return gChanged ? { ...g, tabs: nextTabs } : g
  })
  return changed ? { state: { ...state, groups: nextGroups }, changed: true } : { state, changed: false }
}

// Determine if a pointer coordinate inside a content rect hits the right edge
// ('row' split) or bottom edge ('col' split). In the bottom-right overlap,
// whichever edge is proportionally closer wins.
export function resolveSplitEdgeZone(
  point: { x: number; y: number },
  rect: { left: number; top: number; width: number; height: number },
  allowCol = true,
): SplitDirection | null {
  if (rect.width <= 0 || rect.height <= 0) return null
  const right = rect.left + rect.width
  const bottom = rect.top + rect.height
  if (point.x < rect.left || point.x > right || point.y < rect.top || point.y > bottom) {
    return null
  }
  const rightBand = Math.min(rect.width * 0.35, Math.max(120, rect.width * 0.28))
  const bottomBand = Math.min(rect.height * 0.35, Math.max(100, rect.height * 0.28))
  const distRight = right - point.x
  const distBottom = bottom - point.y
  const inRight = distRight <= rightBand
  const inBottom = allowCol && distBottom <= bottomBand
  if (!inRight && !inBottom) return null
  if (inRight && !inBottom) return 'row'
  if (!inRight && inBottom) return 'col'
  return distRight / rightBand <= distBottom / bottomBand ? 'row' : 'col'
}

export function serializeWorkspace<T extends AgentTabLike>(
  user: number,
  state: AgentWorkspaceState<T>,
): PersistedWorkspaceV2<T> {
  const clean = normalizeWorkspace(state)
  return {
    v: 2,
    user,
    groups: clean.groups,
    focusedGroupId: clean.focusedGroupId,
    direction: clean.direction,
    ratioRow: clean.ratioRow,
    ratioCol: clean.ratioCol,
  }
}

// Canonical signature of the cross-window shared workspace state. Excludes
// window-local view state (`focusedGroupId` and per-group active `front` tab)
// so two windows viewing different groups/tabs never ping-pong localStorage.
export function sharedWorkspaceSignature<T extends AgentTabLike>(
  user: number,
  state: AgentWorkspaceState<T>,
): string {
  const clean = normalizeWorkspace(state)
  return JSON.stringify({
    v: 2,
    user,
    groups: clean.groups.map((g) => ({ id: g.id, tabs: g.tabs })),
    direction: clean.direction,
    ratioRow: clean.ratioRow,
    ratioCol: clean.ratioCol,
  })
}

// Merge an incoming workspace update from another browser window while keeping
// this window's focused group and each group's active tab when still present.
export function mergeRemoteWorkspace<T extends AgentTabLike>(
  localState: AgentWorkspaceState<T>,
  remoteState: AgentWorkspaceState<T>,
): AgentWorkspaceState<T> {
  const cleanRemote = normalizeWorkspace(remoteState)
  const mergedGroups = cleanRemote.groups.map((g) => {
    const prev = localState.groups.find((x) => x.id === g.id)
    const keptFront = prev?.front && g.tabs.some((t) => t.id === prev.front) ? prev.front : g.front
    return { ...g, front: keptFront }
  })
  const keptFocus = mergedGroups.some((g) => g.id === localState.focusedGroupId)
    ? localState.focusedGroupId
    : cleanRemote.focusedGroupId
  return {
    ...cleanRemote,
    groups: mergedGroups,
    focusedGroupId: keptFocus,
  }
}

// Decide whether a workspace state transition should write to shared
// localStorage: remote storage updates never echo back, and local updates that
// do not change the shared payload (e.g. switching focused group or active tab)
// skip writing altogether.
export function shouldPersistWorkspace<T extends AgentTabLike>(
  lastSharedSig: string | null,
  user: number,
  nextState: AgentWorkspaceState<T>,
  fromRemote: boolean,
): { write: boolean; nextSharedSig: string } {
  const nextSharedSig = sharedWorkspaceSignature(user, nextState)
  if (fromRemote || lastSharedSig === nextSharedSig) {
    return { write: false, nextSharedSig }
  }
  return { write: true, nextSharedSig }
}

// Guard for React capture-phase focus/pointer handlers on an editor group:
// portaled subtrees (e.g. shared sidebar in .wb-side-slot, ⌘P picker/dialogs)
// bubble synthetic React events through their logical React parent even though
// their DOM nodes live outside the group element. Only switch focused group
// when the event target is actually contained inside the group's DOM element.
export function shouldFocusGroupOnEvent(
  groupEl: { contains(node: unknown): boolean } | null,
  target: unknown,
): boolean {
  if (!groupEl || !target || typeof target !== 'object') return false
  return groupEl.contains(target)
}

// Resolve the sidebar row representing THIS pane's own agent for header title,
// tooltip, and lineage display. When `selfKey` is provided, NEVER fall back to
// `rows.find(r => r.current)`, because `r.current` reflects the globally focused
// group in the shared sidebar and may belong to the other split pane when this
// pane's session summary is temporarily missing.
export function resolvePaneSelfRow<R extends { key: string; current?: boolean }>(opts: {
  selfRow?: R
  selfKey?: string
  rows?: readonly R[]
}): R | undefined {
  if (opts.selfRow) return opts.selfRow
  if (opts.selfKey) return opts.rows?.find((r) => r.key === opts.selfKey)
  return opts.rows?.find((r) => r.current)
}

// Resolve a pane's own header identity (title, subtitle/where, program icon).
// Priority: this pane's sidebar row (via resolvePaneSelfRow, NEVER global
// `r.current` when `selfKey` is provided) -> this tab's persisted title/program
// (used when the session summary is temporarily missing) -> this pane's agent.
export function resolvePaneHeader<
  R extends { key: string; title: string; where?: string; program?: string; current?: boolean },
>(opts: {
  selfRow?: R
  selfKey?: string
  rows?: readonly R[]
  tabTitle?: string
  tabProgram?: string
  agent?: { title?: string; where?: string; program?: string } | null
}): { row?: R; title: string; where: string; program?: string } {
  const row = resolvePaneSelfRow({ selfRow: opts.selfRow, selfKey: opts.selfKey, rows: opts.rows })
  if (row) {
    return {
      row,
      title: row.title,
      where: row.where ?? '',
      program: opts.agent?.program ?? row.program ?? opts.tabProgram,
    }
  }
  const tabTitle = (typeof opts.tabTitle === 'string' ? opts.tabTitle.trim() : '') || ''
  const tabProgram = (typeof opts.tabProgram === 'string' ? opts.tabProgram.trim() : '') || undefined
  if (tabTitle || tabProgram) {
    const title = tabTitle || opts.agent?.title || ''
    const rawWhere = opts.agent?.where ?? ''
    return {
      title,
      where: rawWhere && rawWhere !== title ? rawWhere : '',
      program: tabProgram ?? opts.agent?.program,
    }
  }
  if (opts.agent) {
    return {
      title: opts.agent.title ?? '',
      where: opts.agent.where ?? '',
      program: opts.agent.program,
    }
  }
  return { title: '', where: '' }
}

// During v1 -> v2 migration, if the browser URL still points to a session/pane
// (e.g. primary pane A while legacy v1 had focus='secondary' on B), activate
// that tab inside its own group WITHOUT overriding the migrated focusedGroupId.
export function reconcileMigratedUrlPick<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  urlPick: { s: string; pane?: string },
): { state: AgentWorkspaceState<T>; matched: boolean; matchedGroupId?: string; matchedTabId?: string } {
  for (const g of state.groups) {
    const hit = g.tabs.find(
      (t) =>
        t.s === urlPick.s &&
        (urlPick.pane === undefined ? true : (t.pane ?? '') === urlPick.pane),
    )
    if (hit) {
      if (g.front === hit.id) {
        return { state, matched: true, matchedGroupId: g.id, matchedTabId: hit.id }
      }
      const nextGroups = state.groups.map((grp) =>
        grp.id === g.id ? { ...grp, front: hit.id } : grp,
      )
      return {
        state: { ...state, groups: nextGroups },
        matched: true,
        matchedGroupId: g.id,
        matchedTabId: hit.id,
      }
    }
  }
  return { state, matched: false }
}

// Once sessions load after a v1 -> v2 migration with an unresolved URL pick:
// - If the URL target is already open in some group, sync its metadata and
//   activate it inside that group WITHOUT changing the migrated focusedGroupId.
// - Otherwise (truly not open anywhere), open it in the migrated focused group.
export function reconcileMigratedUrlTarget<T extends AgentTabLike>(
  state: AgentWorkspaceState<T>,
  target: OpenAgentTabTarget,
  makeId: () => string,
): { state: AgentWorkspaceState<T>; matchedExisting: boolean; changed: boolean } {
  const found = findAgentInWorkspace(state, target.key)
  if (found) {
    const { group, tab, tabIndex } = found
    const needSync = tab.s !== target.s || (tab.pane ?? '') !== (target.pane ?? '')
    const needFront = group.front !== tab.id
    if (!needSync && !needFront) {
      return { state, matchedExisting: true, changed: false }
    }
    const updatedTab: T = needSync ? { ...tab, s: target.s, pane: target.pane } : tab
    const nextGroups = state.groups.map((g) => {
      if (g.id !== group.id) return g
      const nextTabs = updatedTab === tab ? g.tabs : g.tabs.map((x, i) => (i === tabIndex ? updatedTab : x))
      return { ...g, tabs: nextTabs, front: updatedTab.id }
    })
    return {
      state: { ...state, groups: nextGroups },
      matchedExisting: true,
      changed: true,
    }
  }
  const opened = openAgentInWorkspace(state, target, 'preview', makeId)
  return { state: opened.state, matchedExisting: false, changed: opened.changed }
}

function inferSplitTabMeta<T extends AgentTabLike>(
  owner: T,
  splitKey: string,
  makeId: () => string,
): T {
  // Herdr keys look like `${hostId}|${mux}|${pane}`. If the split target shares
  // the same host+mux prefix as its owner, we can infer its session & pane
  // immediately; otherwise leave `s: ''` and let entry resolution sync it once
  // sessions load.
  const ownerParts = owner.key.split('|')
  const splitParts = splitKey.split('|')
  let inferredS = ''
  let inferredPane: string | undefined
  if (
    ownerParts.length === 3 &&
    splitParts.length === 3 &&
    splitParts[1] !== 'tmux' &&
    ownerParts[0] === splitParts[0] &&
    ownerParts[1] === splitParts[1]
  ) {
    inferredS = owner.s
    inferredPane = splitParts[2] || undefined
  }
  return {
    id: makeId(),
    key: splitKey,
    s: inferredS,
    ...(inferredPane !== undefined ? { pane: inferredPane } : {}),
  } as T
}

export function deserializeWorkspace<T extends AgentTabLike>(
  raw: unknown,
  user: number,
  legacy: LegacyWorkspaceHints = {},
  makeId: () => string = () => Math.random().toString(36).slice(2, 10),
): { state: AgentWorkspaceState<T>; migrated: boolean } | null {
  let parsed: unknown = raw
  if (typeof raw === 'string') {
    try {
      parsed = JSON.parse(raw)
    } catch {
      return null
    }
  }
  if (!parsed || typeof parsed !== 'object') return null
  const obj = parsed as Record<string, unknown>
  if (obj.user !== user) return null

  // V2 editor-group format
  if (obj.v === 2 && Array.isArray(obj.groups)) {
    const rawGroups = (obj.groups as AgentTabGroup<T>[]).map((g) => {
      if (!g || typeof g !== 'object' || typeof g.id !== 'string') return g
      const winFront = legacy.windowGroupFronts?.[g.id]
      if (
        typeof winFront === 'string' &&
        winFront &&
        Array.isArray(g.tabs) &&
        g.tabs.some(
          (t) =>
            !!t &&
            typeof t === 'object' &&
            (t as AgentTabLike).id === winFront &&
            typeof (t as AgentTabLike).key === 'string' &&
            (t as AgentTabLike).key.length > 0 &&
            typeof (t as AgentTabLike).s === 'string',
        )
      ) {
        return { ...g, front: winFront }
      }
      return g
    })
    const preferredFocus =
      typeof legacy.windowFocusedGroupId === 'string' && legacy.windowFocusedGroupId
        ? legacy.windowFocusedGroupId
        : typeof obj.focusedGroupId === 'string'
          ? obj.focusedGroupId
          : DEFAULT_GROUP_ID
    const state = normalizeWorkspace<T>({
      groups: rawGroups,
      focusedGroupId: preferredFocus,
      direction: obj.direction === 'col' ? 'col' : 'row',
      ratioRow: clampSplitRatio(obj.ratioRow ?? legacy.splitPctRow),
      ratioCol: clampSplitRatio(obj.ratioCol ?? legacy.splitPctCol),
    })
    return { state, migrated: false }
  }

  // Legacy V1 flat tabs format: `{ user, tabs: AgentTab[] }` where tabs may
  // carry per-tab `split` and `focus` fields (including chained splits A->B->C).
  if (!Array.isArray(obj.tabs)) return null
  const validLegacy = (obj.tabs as unknown[]).filter(
    (x): x is T =>
      !!x &&
      typeof x === 'object' &&
      typeof (x as AgentTabLike).id === 'string' &&
      (x as AgentTabLike).id.length > 0 &&
      typeof (x as AgentTabLike).key === 'string' &&
      (x as AgentTabLike).key.length > 0 &&
      typeof (x as AgentTabLike).s === 'string',
  )

  const direction: SplitDirection = legacy.splitDir === 'col' ? 'col' : 'row'
  const ratioRow = clampSplitRatio(legacy.splitPctRow)
  const ratioCol = clampSplitRatio(legacy.splitPctCol)

  if (validLegacy.length === 0) {
    return {
      state: {
        groups: [{ id: DEFAULT_GROUP_ID, tabs: [], front: null }],
        focusedGroupId: DEFAULT_GROUP_ID,
        direction,
        ratioRow,
        ratioCol,
      },
      migrated: true,
    }
  }

  const usedIds = new Set<string>(validLegacy.map((x) => x.id))
  let fallbackSeq = 0
  const safeMakeId = (): string => {
    for (let attempt = 0; attempt < 8; attempt++) {
      const candidate = makeId()
      if (candidate && !usedIds.has(candidate)) {
        usedIds.add(candidate)
        return candidate
      }
    }
    let candidate = `mig-${++fallbackSeq}`
    while (usedIds.has(candidate)) candidate = `mig-${++fallbackSeq}`
    usedIds.add(candidate)
    return candidate
  }

  const byKey = new Map<string, T>()
  for (const tab of validLegacy) {
    if (!byKey.has(tab.key)) byKey.set(tab.key, tab)
  }

  const frontTab =
    (legacy.frontId ? validLegacy.find((x) => x.id === legacy.frontId) : undefined) ?? validLegacy[0]
  const activeSplitKey =
    typeof frontTab.split === 'string' && frontTab.split && frontTab.split !== frontTab.key
      ? frontTab.split
      : null

  if (activeSplitKey) {
    // Active front tab was split: walk the foreground split chain (e.g. A->B->C)
    // into group 2 so the chain stays together on the split side, put all other
    // independent tabs into group 1, and append any remaining unrepresented
    // split targets from background tabs to the end of group 1.
    // Guarantee: afterKeys === union(tab.key, tab.split) with zero duplicates.
    const g1Tabs: T[] = []
    const g2Tabs: T[] = []
    const placedKeys = new Set<string>()
    const g2Keys = new Set<string>()

    let chainOwner: T = frontTab
    let nextKey: string | undefined = activeSplitKey
    while (nextKey && nextKey !== frontTab.key && !g2Keys.has(nextKey)) {
      g2Keys.add(nextKey)
      placedKeys.add(nextKey)
      const existing = byKey.get(nextKey)
      if (existing) {
        g2Tabs.push(stripLegacySplit(existing))
        chainOwner = existing
        nextKey =
          typeof existing.split === 'string' && existing.split && existing.split !== existing.key
            ? existing.split
            : undefined
      } else {
        g2Tabs.push(inferSplitTabMeta(chainOwner, nextKey, safeMakeId))
        break
      }
    }

    for (const tab of validLegacy) {
      if (!placedKeys.has(tab.key)) {
        g1Tabs.push(stripLegacySplit(tab))
        placedKeys.add(tab.key)
      }
    }

    for (const tab of validLegacy) {
      if (typeof tab.split === 'string' && tab.split && !placedKeys.has(tab.split)) {
        g1Tabs.push(inferSplitTabMeta(tab, tab.split, safeMakeId))
        placedKeys.add(tab.split)
      }
    }

    const g1Id = DEFAULT_GROUP_ID
    const g2Id = 'g2'
    const focusedGroupId = frontTab.focus === 'secondary' ? g2Id : g1Id
    const state = normalizeWorkspace<T>({
      groups: [
        { id: g1Id, tabs: g1Tabs, front: frontTab.id },
        { id: g2Id, tabs: g2Tabs, front: g2Tabs[0]?.id ?? null },
      ],
      focusedGroupId,
      direction,
      ratioRow,
      ratioCol,
    })
    return { state, migrated: true }
  }

  // Front tab was not split: migrate to 1 group, preserving all independent
  // tabs first and appending any split-only targets (including chains) at the
  // end of group 1 so zero keys are ever lost.
  const g1Tabs: T[] = []
  const placedKeys = new Set<string>()
  for (const tab of validLegacy) {
    if (!placedKeys.has(tab.key)) {
      g1Tabs.push(stripLegacySplit(tab))
      placedKeys.add(tab.key)
    }
  }
  for (const tab of validLegacy) {
    if (typeof tab.split === 'string' && tab.split && !placedKeys.has(tab.split)) {
      g1Tabs.push(inferSplitTabMeta(tab, tab.split, safeMakeId))
      placedKeys.add(tab.split)
    }
  }
  const state = normalizeWorkspace<T>({
    groups: [{ id: DEFAULT_GROUP_ID, tabs: g1Tabs, front: frontTab.id }],
    focusedGroupId: DEFAULT_GROUP_ID,
    direction,
    ratioRow,
    ratioCol,
  })
  return { state, migrated: true }
}

// ============================================================================
// Batch Close Selector, Smart Tab Disambiguation & MRU Order Helpers
// ============================================================================

export type BatchCloseTabMode = 'others' | 'right' | 'left' | 'idle' | 'ended'

export type ClosableTabDescriptor = {
  id: string
  key: string
  pinned?: boolean
  ended?: boolean
  mark?: string
  status?: string
  hasUnsavedDraft?: boolean
  active?: boolean
}

// Select tab IDs eligible for batch closing under `mode`.
// True left-pinned tabs (`pinned: true`) and unsaved draft tabs
// (`hasUnsavedDraft: true`) are NEVER returned under any mode; `'idle'` and
// `'ended'` also never close the group's active tab (`active: true`).
export function selectBatchClosableTabIds(
  tabs: readonly ClosableTabDescriptor[],
  mode: BatchCloseTabMode,
  anchorId?: string | null,
): string[] {
  if (mode === 'others') {
    if (!anchorId) return []
    return tabs.filter((x) => !x.pinned && !x.hasUnsavedDraft && x.id !== anchorId).map((x) => x.id)
  }
  if (mode === 'right') {
    if (!anchorId) return []
    const at = tabs.findIndex((x) => x.id === anchorId)
    if (at < 0) return []
    return tabs
      .slice(at + 1)
      .filter((x) => !x.pinned && !x.hasUnsavedDraft)
      .map((x) => x.id)
  }
  if (mode === 'left') {
    if (!anchorId) return []
    const at = tabs.findIndex((x) => x.id === anchorId)
    if (at <= 0) return []
    return tabs
      .slice(0, at)
      .filter((x) => !x.pinned && !x.hasUnsavedDraft)
      .map((x) => x.id)
  }
  if (mode === 'ended') {
    return tabs
      .filter((x) => !x.pinned && !x.hasUnsavedDraft && !x.active && !x.key.startsWith('draft:') && Boolean(x.ended))
      .map((x) => x.id)
  }
  // 'idle'
  return tabs
    .filter(
      (x) =>
        !x.pinned &&
        !x.hasUnsavedDraft &&
        !x.active &&
        !x.ended &&
        !x.key.startsWith('draft:') &&
        (!x.mark || x.mark === '') &&
        (x.status === 'idle' || x.status === 'done'),
    )
    .map((x) => x.id)
}

export type TabLabelCandidate = {
  id: string
  customTitle?: string
  primary: string
  topic?: string
  branch?: string
  cwdDir?: string
  hostName?: string
  isDraft?: boolean
}

export type ResolvedTabLabel = {
  primary: string
  subtitle: string
  hasCollision: boolean
}

function cleanLabelSegment(raw?: string): string {
  if (typeof raw !== 'string') return ''
  return raw.replace(/[\r\n\t]+/g, ' ').trim()
}

type DisambigField = 'topic' | 'branch' | 'cwdDir' | 'hostName'
const DISAMBIG_FIELDS: readonly DisambigField[] = ['topic', 'branch', 'cwdDir', 'hostName']

// Resolve each tab's primary label + optional subtitle and disambiguate
// duplicate non-draft primary titles by topic/branch/cwdDir/hostName, falling
// back to 1-based `#1`/`#2` numbering when identical (primary, subtitle) pairs
// remain.
export function resolveDisambiguatedTabLabels(
  items: readonly TabLabelCandidate[],
): Map<string, ResolvedTabLabel> {
  type Entry = {
    item: TabLabelCandidate
    primary: string
    subtitle: string
    hasCollision: boolean
    isDraft: boolean
  }

  const entries: Entry[] = items.map((item) => {
    const cleanPrimary = cleanLabelSegment(item.primary)
    if (item.isDraft) {
      return { item, primary: cleanPrimary, subtitle: '', hasCollision: false, isDraft: true }
    }
    const cleanCustom = cleanLabelSegment(item.customTitle)
    if (cleanCustom) {
      return { item, primary: cleanCustom, subtitle: '', hasCollision: false, isDraft: false }
    }
    const cleanTopic = cleanLabelSegment(item.topic)
    const subtitle = cleanTopic && cleanTopic !== cleanPrimary ? cleanTopic : ''
    return { item, primary: cleanPrimary, subtitle, hasCollision: false, isDraft: false }
  })

  const groups = new Map<string, Entry[]>()
  for (const entry of entries) {
    if (entry.isDraft) continue
    const key = entry.primary.toLowerCase()
    const list = groups.get(key)
    if (list) {
      list.push(entry)
    } else {
      groups.set(key, [entry])
    }
  }

  const fieldValue = (entry: Entry, field: DisambigField): string => {
    const v = cleanLabelSegment(entry.item[field])
    return v && v !== entry.primary ? v : ''
  }

  for (const group of groups.values()) {
    if (group.length < 2) continue
    for (const entry of group) entry.hasCollision = true

    // Determine which candidate fields actually vary across the colliding group.
    const varyingFields = new Set<DisambigField>()
    for (const field of DISAMBIG_FIELDS) {
      const distinct = new Set<string>()
      for (const entry of group) {
        distinct.add(fieldValue(entry, field).toLowerCase())
      }
      if (distinct.size >= 2) varyingFields.add(field)
    }

    for (const entry of group) {
      if (entry.subtitle !== '') continue
      let picked = ''
      for (const field of DISAMBIG_FIELDS) {
        if (!varyingFields.has(field)) continue
        const val = fieldValue(entry, field)
        if (val) {
          picked = val
          break
        }
      }
      if (!picked) {
        // Secondary check: if other entries already have non-empty subtitles
        // (e.g. from topic), pick a non-empty candidate that differs from them.
        const existingOtherSubs = new Set(
          group.filter((o) => o !== entry && o.subtitle !== '').map((o) => o.subtitle.toLowerCase()),
        )
        if (existingOtherSubs.size > 0) {
          for (const field of DISAMBIG_FIELDS) {
            const val = fieldValue(entry, field)
            if (val && !existingOtherSubs.has(val.toLowerCase())) {
              picked = val
              break
            }
          }
        }
      }
      if (picked) entry.subtitle = picked
    }

    // Final disambiguation pass: append #1, #2, ... for any remaining
    // identical (primary, subtitle) pairs in tab order.
    const bySub = new Map<string, Entry[]>()
    for (const entry of group) {
      const subKey = entry.subtitle.toLowerCase()
      const list = bySub.get(subKey)
      if (list) {
        list.push(entry)
      } else {
        bySub.set(subKey, [entry])
      }
    }
    for (const dupes of bySub.values()) {
      if (dupes.length < 2) continue
      for (let i = 0; i < dupes.length; i++) {
        const suffix = `#${i + 1}`
        dupes[i].subtitle = dupes[i].subtitle ? `${dupes[i].subtitle} · ${suffix}` : suffix
      }
    }
  }

  const out = new Map<string, ResolvedTabLabel>()
  for (const entry of entries) {
    out.set(entry.item.id, {
      primary: entry.primary,
      subtitle: entry.subtitle,
      hasCollision: entry.hasCollision,
    })
  }
  return out
}

// Update MRU tab order: place `activeId` (if valid) at index 0, preserve
// existing order of remaining valid IDs without duplicates, and append any
// remaining valid IDs not yet present.
export function updateMruTabOrder(
  order: readonly string[],
  activeId: string | null | undefined,
  validIds: ReadonlySet<string>,
): string[] {
  const out: string[] = []
  const seen = new Set<string>()
  if (activeId && validIds.has(activeId)) {
    out.push(activeId)
    seen.add(activeId)
  }
  for (const id of order) {
    if (id && validIds.has(id) && !seen.has(id)) {
      out.push(id)
      seen.add(id)
    }
  }
  for (const id of validIds) {
    if (id && !seen.has(id)) {
      out.push(id)
      seen.add(id)
    }
  }
  return out
}
