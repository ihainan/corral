import type { Terminal } from '@xterm/xterm'

// Re-measures xterm.js character cell widths once the bundled JetBrains Mono
// webfont finishes loading. Without this, embedded terminals (PaneTerminal,
// Recordings) opened before the font arrives measure cells with the fallback
// monospace font and then paint JetBrains Mono glyphs into mismatched cell
// widths, producing broken spacing ("Accessi ng workspace", "/home/i hai nan").
export function remeasureTerminalOnFontLoad(
  term: Terminal,
  fontStack: string,
  fontSize: number,
  isAlive: () => boolean,
  onRemeasured: () => void,
): () => void {
  const fonts = typeof document !== 'undefined' ? document.fonts : undefined
  if (!fonts) return () => {}
  let cancelled = false
  let toggle = false

  const apply = () => {
    if (cancelled || !isAlive()) return
    try {
      // Changing the fontFamily string (not re-assigning an identical string)
      // ensures xterm's OptionsService triggers a fresh char-size measurement.
      toggle = !toggle
      term.options.fontFamily = toggle ? fontStack + ', monospace' : fontStack
      term.clearTextureAtlas()
      if (term.rows > 0) term.refresh(0, term.rows - 1)
      onRemeasured()
    } catch {
      /* terminal disposed */
    }
  }

  void Promise.all([
    fonts.load(`${fontSize}px "JetBrains Mono"`),
    fonts.load(`bold ${fontSize}px "JetBrains Mono"`),
    fonts.ready,
  ])
    .then(() => {
      apply()
    })
    .catch(() => {})

  const onLoadingDone = () => apply()
  fonts.addEventListener?.('loadingdone', onLoadingDone)
  return () => {
    cancelled = true
    fonts.removeEventListener?.('loadingdone', onLoadingDone)
  }
}
