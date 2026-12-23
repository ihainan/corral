import { getDraft } from './drafts'

/**
 * Imperative controller exposed by `<ComposerBox>` to its parent (`AgentChat`)
 * so high-frequency typing, IME composition, history browsing, completion,
 * voice dictation, and upload progress remain strictly isolated inside
 * `<ComposerBox>` without forcing `AgentChat` or `ConversationView` to re-render.
 */
export interface ComposerController {
  /** Read the live visible text in the composer (textarea value if mounted, else stored/history draft). */
  getLatestDraft: () => string
  /** Overwrite the draft and dismiss any active history-browsing overlay. */
  setDraft: (text: string) => void
  /** Overwrite the draft, dismiss history overlay, and focus the textarea at the end. */
  setDraftAndFocusEnd: (text: string) => void
  /** Show a sent-history entry over the composer (`null` restores the stashed draft). */
  showSent: (h: string | null) => void
  /** Dismiss any active ↑/↓ history-browsing overlay while keeping the stored draft. */
  clearHistoryOverlay: () => void
  /** Dismiss the history overlay only if it matches `forKey` and is blank (used on failed Tier-B op rollback). */
  clearEmptyHistoryOverlay: (forKey: string) => void
  /** Currently displayed history entry, or `null` when editing the live draft. */
  getHistoryPos: () => string | null
  /** Focus the composer textarea if mounted. */
  focus: (opts?: FocusOptions) => void
  /** Focus the composer textarea and place the caret at `pos` (optionally gated by `expectedKey`). */
  focusAt: (pos: number, expectedKey?: string) => void
  /** Focus the composer textarea and move the caret to the end of its current value. */
  focusAtEnd: () => void
  /** Restore focus to the composer textarea only if focus has not moved to another control. */
  focusIfUnfocused: () => void
  /** True when the composer textarea currently holds document focus. */
  isFocused: () => boolean
  /** Insert text at the current cursor position (or end when not focused). */
  insert: (text: string) => void
  /** Queue dropped or picked files for upload into the current draft. */
  uploadFiles: (files: File[]) => void
  /** True while at least one file upload is queued or in flight. */
  hasActiveUpload: () => boolean
  /** True while voice dictation is starting, recording, or transcribing. */
  isDictationBusy: () => boolean
  /** Monotonic mutation sequence incremented on every draft, history-overlay, or draftKey change. */
  getDraftMutationSeq: () => number
}

/**
 * Low-frequency boolean snapshot for `AgentChat`: only flips on empty <-> non-empty
 * transitions so typing characters 2..N causes zero parent re-renders.
 */
export function resolveComposerNonEmpty(draftKey: string): boolean {
  return getDraft(draftKey).trim().length > 0
}

/**
 * Whether a tmux pane-less -> concrete pane row transition on the same mounted
 * AgentChat represents the SAME pane identity (matching `shouldCarryConvo`)
 * and may safely migrate the unsent draft across the changing `baseKey`.
 */
export function canUpgradePaneLessDraftKey(opts: {
  prevSid: string
  nextSid: string
  prevPane: string | undefined
  nextPane: string | undefined
  prevBoundPane: string | undefined
}): boolean {
  const { prevSid, nextSid, prevPane, nextPane, prevBoundPane } = opts
  return prevSid === nextSid && prevPane === undefined && nextPane !== undefined && (!prevBoundPane || prevBoundPane === nextPane)
}

/**
 * Migrate an unsent draft when a tmux conversation upgrades from its pane-less
 * `baseKey` to a concrete `draftKey` (or switches keys), also stripping any
 * auto-inserted `/` command prefix left on the previous key.
 */
export function migrateDraftOnKeyChange(opts: {
  prevKey: string
  nextKey: string
  baseKey: string
  prevBaseKey?: string
  allowBaseKeyUpgrade?: boolean
  read: (k: string) => string
  write: (k: string, text: string) => void
  clearSlash?: (text: string) => string | null
  hadSlashPut?: boolean
}): boolean {
  const { prevKey, nextKey, baseKey, prevBaseKey, allowBaseKeyUpgrade, read, write, clearSlash, hadSlashPut } = opts
  if (prevKey === nextKey) return false
  if (hadSlashPut && clearSlash) {
    const left = clearSlash(read(prevKey))
    if (left !== null) write(prevKey, left)
  }
  if (nextKey !== baseKey && !read(nextKey) && read(baseKey)) {
    write(nextKey, read(baseKey))
    write(baseKey, '')
    return true
  }
  if (prevKey === baseKey && !read(nextKey) && read(prevKey)) {
    write(nextKey, read(prevKey))
    write(prevKey, '')
    return true
  }
  // Same mounted AgentChat carried across a tmux pane-less -> concrete pane
  // upgrade (convoCarry / nextViewIdentity) where both baseKey and draftKey
  // advance simultaneously.
  if (allowBaseKeyUpgrade && prevBaseKey && prevBaseKey !== baseKey && !read(nextKey)) {
    const srcKey = read(prevKey) ? prevKey : read(prevBaseKey) ? prevBaseKey : ''
    if (srcKey) {
      write(nextKey, read(srcKey))
      write(srcKey, '')
      return true
    }
  }
  return false
}

export interface PrefetchCandidateLike {
  key: string
  mark: string
  eligible: boolean
}

/**
 * Select at most `limit` top-priority prefetch candidates FIRST, then filter
 * out items already recorded in `prefetched`. This prevents the waterfall bug
 * where completing the first `limit` prefetches triggers a re-render that
 * immediately schedules the next `limit` items until the whole list is drained.
 * Also pauses background prefetching while the active focused conversation is
 * streaming (`focusedWorking === true`).
 */
export function selectPrefetchTargets<T>(opts: {
  active: boolean
  sessionsLoaded: boolean
  focusedWorking: boolean
  entries: readonly T[]
  isEligible: (e: T) => boolean
  markOf: (e: T) => string
  prefetched: ReadonlySet<string>
  limit: number
}): T[] {
  const { active, sessionsLoaded, focusedWorking, entries, isEligible, markOf, prefetched, limit } = opts
  if (!active || !sessionsLoaded || focusedWorking || limit <= 0) return []
  const top: T[] = []
  for (let i = 0; i < entries.length; i++) {
    const e = entries[i]
    if (!isEligible(e)) continue
    top.push(e)
    if (top.length >= limit) break
  }
  return top.filter((e) => !prefetched.has(markOf(e)))
}
