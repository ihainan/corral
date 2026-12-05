// Non-macOS Ctrl+Shift+C terminal selection copy helper.
// When the terminal has a non-empty selection on non-macOS, Ctrl+Shift+C copies
// the selection to the clipboard and consumes the key event so nothing is sent
// to the PTY (nor does the browser open DevTools Inspector). Without a
// selection, or on macOS (which keeps Cmd+C/Cmd+V), the event passes through
// unchanged. Ctrl+C without Shift always keeps sending SIGINT.

export interface CopyShortcutKeyEvent {
  type: string
  key: string
  code?: string
  ctrlKey: boolean
  shiftKey: boolean
  altKey: boolean
  metaKey: boolean
  isComposing?: boolean
  keyCode?: number
  preventDefault(): void
  stopPropagation?(): void
}

export interface SelectionSource {
  hasSelection(): boolean
  getSelection(): string
}

export function isTerminalCopyShortcut(e: CopyShortcutKeyEvent, isMac: boolean): boolean {
  if (isMac) return false
  if (e.type !== 'keydown') return false
  if (e.isComposing || e.keyCode === 229) return false
  if (!e.ctrlKey || !e.shiftKey || e.altKey || e.metaKey) return false
  const k = e.key.toLowerCase()
  return k === 'c' || (!/^[a-z]$/.test(k) && e.code === 'KeyC')
}

export function handleTerminalCopyShortcut(
  e: CopyShortcutKeyEvent,
  opts: {
    isMac: boolean
    term: SelectionSource
    copy: (text: string) => Promise<boolean>
    onResult?: (ok: boolean) => void
    stopPropagation?: boolean
  },
): boolean {
  if (!isTerminalCopyShortcut(e, opts.isMac)) return false
  if (!opts.term.hasSelection()) return false
  const selected = opts.term.getSelection()
  if (!selected) return false
  e.preventDefault()
  if (opts.stopPropagation) e.stopPropagation?.()
  void opts.copy(selected).then(
    (ok) => opts.onResult?.(ok),
    () => opts.onResult?.(false),
  )
  return true
}
