import { packTokens, type PackedHighlights } from './highlight'

export type HighlightReq = { id: number; code: string; lang: string; maxChars: number }
export type HighlightRes =
  | { id: number; ok: true; packed: PackedHighlights | null }
  | { id: number; ok: false }

const scope = self as unknown as {
  onmessage: ((ev: MessageEvent<HighlightReq>) => void) | null
  postMessage: (msg: HighlightRes, transfer?: Transferable[]) => void
}

scope.onmessage = (ev: MessageEvent<HighlightReq>) => {
  const { id, code, lang, maxChars } = ev.data
  try {
    const packed = packTokens(code, lang, maxChars)
    if (packed) {
      scope.postMessage({ id, ok: true, packed }, [
        packed.lineOffsets.buffer,
        packed.lineTokStart.buffer,
        packed.tokens.buffer,
      ])
    } else {
      scope.postMessage({ id, ok: true, packed: null })
    }
  } catch {
    scope.postMessage({ id, ok: false })
  }
}
