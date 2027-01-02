// Pure lifecycle decisions and peer-claim coordination for the conversation's
// main terminal view (UI 14, Ctrl+`), keeping an already-connected terminal
// mounted and hidden across quick Chat <-> Terminal toggles while yielding the
// backend's single direct pane-ws slot whenever another panel on the same pane
// needs it.

export interface TermKeepInput {
  keptKey: string | null
  currentKey: string | null
  canTermView: boolean
  termShown: boolean
  peerNeedsPane: boolean
}

export interface TermKeepDecision {
  keptKey: string | null
  mounted: boolean
  visible: boolean
}

export function resolveTermViewKeep(input: TermKeepInput): TermKeepDecision {
  const { keptKey, currentKey, canTermView, termShown, peerNeedsPane } = input
  if (!canTermView || !currentKey) {
    return { keptKey: null, mounted: false, visible: false }
  }
  if (termShown) {
    return { keptKey: currentKey, mounted: true, visible: true }
  }
  if (peerNeedsPane) {
    return { keptKey: null, mounted: false, visible: false }
  }
  const keep = keptKey === currentKey
  return { keptKey: keep ? currentKey : null, mounted: keep, visible: false }
}

export interface TermDims {
  cols: number
  rows: number
}

export interface PtyBufferView {
  baseY: number
  viewportY: number
  cursorY: number
  getLine: (y: number) => { translateToString: (trimRight?: boolean) => string } | undefined
}

export interface PtyBlankTrim {
  topRows: number
  bottomRows: number
}

// Counts continuous visually-blank rows at the top and bottom of an embedded
// PTY viewport so the container can clip leading/trailing blank rows visually
// without resizing the PTY or shifting terminal cursor row numbers. Internal
// blank lines and the cursor's own row are never hidden.
export function measurePtyBlankTrim(buf: PtyBufferView | null | undefined, rows: number): PtyBlankTrim {
  if (!buf || rows <= 1) return { topRows: 0, bottomRows: 0 }
  if (buf.viewportY !== buf.baseY) return { topRows: 0, bottomRows: 0 }
  const isBlank = (r: number) => {
    const line = buf.getLine(buf.viewportY + r)
    return !line || !line.translateToString(true).trim()
  }
  let firstContent = -1
  let lastContent = -1
  for (let r = 0; r < rows; r++) {
    if (!isBlank(r)) {
      if (firstContent < 0) firstContent = r
      lastContent = r
    }
  }
  if (firstContent < 0) return { topRows: 0, bottomRows: 0 }
  const cursorRow = Math.max(0, Math.min(rows - 1, buf.cursorY))
  const topRows = Math.min(firstContent, cursorRow)
  const keepUntil = Math.max(lastContent, cursorRow)
  const bottomRows = Math.max(0, rows - 1 - keepUntil)
  return { topRows, bottomRows }
}

export function shouldResizePty(lastSent: TermDims | null, next: TermDims | null): boolean {
  if (!next || next.cols <= 0 || next.rows <= 0) return false
  if (!lastSent) return true
  return lastSent.cols !== next.cols || lastSent.rows !== next.rows
}

// Explicit layout visibility gates for PaneTerminal (decoupled from keyboard
// focus `active` so an unfocused split side with `visible === true` still fits
// smoothly on split drag while hidden terminals skip ResizeObserver work).
export function shouldFitOnResize(visible: boolean): boolean {
  return visible
}

export function shouldCompensateFitOnVisible(wasVisible: boolean, visible: boolean): boolean {
  return !wasVisible && visible
}

export interface PaneFocusInput {
  active: boolean
  wasActive: boolean
  coarse: boolean
  isLive: boolean
  isMain: boolean
  modalOpen: boolean
  hasFocus: boolean
}

export function paneFocusAction(input: PaneFocusInput): 'focus' | 'blur' | 'none' {
  if (!input.active) {
    return input.hasFocus ? 'blur' : 'none'
  }
  if (input.wasActive) return 'none'
  if (input.coarse || input.modalOpen) return 'none'
  if (input.isLive && !input.isMain) return 'none'
  return 'focus'
}

// Coordination for backend's single pane-ws attach slot per (session, pane):
// when any non-main PanelWindow (inline reply, dock terminal, composer panel)
// becomes active for a pane, any hidden kept main terminal for that same pane
// unmounts immediately to release the slot.
const paneClaimListeners = new Map<string, Set<() => void>>()

const paneClaimKey = (sid: string, pane: string) => `${sid}\0${pane}`

export function onPaneTerminalClaim(sid: string, pane: string, onClaim: () => void): () => void {
  const key = paneClaimKey(sid, pane)
  let set = paneClaimListeners.get(key)
  if (!set) {
    set = new Set()
    paneClaimListeners.set(key, set)
  }
  set.add(onClaim)
  return () => {
    const cur = paneClaimListeners.get(key)
    if (!cur) return
    cur.delete(onClaim)
    if (cur.size === 0) paneClaimListeners.delete(key)
  }
}

export function claimPaneTerminal(sid: string, pane: string): void {
  if (!sid || !pane) return
  const set = paneClaimListeners.get(paneClaimKey(sid, pane))
  if (!set) return
  for (const fn of [...set]) fn()
}

// Short-lived gate pairing xterm keyboard events (`keydown` / `keypress`) with
// the synchronous `term.onData` emission they produce. The gate disarms at the
// end of the event turn (microtask), so keys xterm handles locally without
// emitting PTY data (e.g. Shift+PageUp/PageDown, Ctrl+Insert, ⌘C, bare
// modifiers) never pin, while any key that actually emits data (including
// Shift+F3, Mac Option+N under macOptionIsMeta, Command+Backspace, and
// uppercase A-Z via keypress) pins immediately without maintaining a key list.
export function createTerminalKeyGate() {
  let armed = false
  let gen = 0
  return {
    arm(e: { type?: string }): void {
      if (e.type !== 'keydown' && e.type !== 'keypress') return
      armed = true
      const cur = ++gen
      queueMicrotask(() => {
        if (gen === cur) armed = false
      })
    },
    consume(): boolean {
      if (!armed) return false
      armed = false
      gen++
      return true
    },
    reset(): void {
      armed = false
      gen++
    },
  }
}

// Whether a `beforeinput` event on xterm's helper textarea represents a real
// user edit (e.g. mobile soft keyboard insert/delete or paste), excluding
// in-progress IME composition previews (which commit via `compositionend`).
export function isTerminalBeforeInput(e: { inputType?: string; data?: string | null }): boolean {
  const inputType = e.inputType ?? ''
  if (inputType === 'insertCompositionText' || inputType === 'deleteCompositionText') return false
  return !!e.data || inputType.startsWith('insert') || inputType.startsWith('delete')
}

const SGR_MOUSE_SINGLE_RE = /^\x1b\[<(\d+);(\d+);(\d+)M$/
const SGR_MOUSE_MULTI_RE = /^(?:\x1b\[<\d+;\d+;\d+[Mm])+$/
const X10_MOUSE_RE = /^\x1b\[M[\s\S]{3}$/
const URXVT_MOUSE_RE = /^\x1b\[\d+;\d+;\d+M$/
const FOCUS_REPORT_RE = /^\x1b\[[IO]$/

// Returns true iff `data` is a single SGR mouse motion report with no button
// held (`0x20` motion bit set, low 2 bits === 3 for no button, `0x40` wheel bit
// unset; Shift/Alt/Ctrl modifier bits 0x04/0x08/0x10 are allowed).
// Clicks (0..2, m/M), drags (32..34 + modifiers), and wheel (64..67) return false.
export function isNoButtonHoverMouseReport(data: string): boolean {
  const m = SGR_MOUSE_SINGLE_RE.exec(data)
  if (!m) return false
  const btn = Number(m[1])
  return (btn & 0x63) === 0x23
}

// Returns true for SGR mouse reports (single or concatenated), X10 mouse
// reports, URXVT mouse reports, or xterm focus in/out reports (`\x1b[I` / `\x1b[O`).
export function isTerminalMouseOrFocusReport(data: string): boolean {
  if (!data || data.charCodeAt(0) !== 0x1b) return false
  return (
    SGR_MOUSE_MULTI_RE.test(data) ||
    X10_MOUSE_RE.test(data) ||
    URXVT_MOUSE_RE.test(data) ||
    FOCUS_REPORT_RE.test(data)
  )
}

export interface HoverMouseCoalescer {
  pushHover: (data: string) => void
  flushBeforeNonHover: () => void
  dispose: () => void
}

// Throttles no-button hover mouse motion to at most one report per `intervalMs`
// (~20 Hz at default 48ms), sending the first move immediately and coalescing
// intermediate cells to the latest coordinate. Drops any queued hover right
// before a real click/key (`flushBeforeNonHover`) or on teardown (`dispose`).
export function createHoverMouseCoalescer(
  send: (data: string) => void,
  intervalMs = 48,
  nowFn: () => number = Date.now,
): HoverMouseCoalescer {
  let lastSentAt = -Infinity
  let lastSentData = ''
  let pending: string | null = null
  let timer: ReturnType<typeof setTimeout> | undefined

  const cancelTimer = () => {
    if (timer !== undefined) {
      clearTimeout(timer)
      timer = undefined
    }
  }

  const emit = (data: string, now: number) => {
    lastSentAt = now
    lastSentData = data
    send(data)
  }

  const pushHover = (data: string) => {
    const now = nowFn()
    if (timer === undefined && now - lastSentAt >= intervalMs) {
      if (data === lastSentData) return
      emit(data, now)
      return
    }
    pending = data
    if (timer === undefined) {
      const wait = Math.max(0, intervalMs - (now - lastSentAt))
      timer = setTimeout(() => {
        timer = undefined
        const next = pending
        pending = null
        if (next !== null && next !== lastSentData) {
          emit(next, nowFn())
        }
      }, wait)
    }
  }

  const flushBeforeNonHover = () => {
    cancelTimer()
    pending = null
    lastSentData = ''
  }

  const dispose = () => {
    cancelTimer()
    pending = null
    lastSentData = ''
  }

  return { pushHover, flushBeforeNonHover, dispose }
}
