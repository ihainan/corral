import { tokensByLine, type FlatToken } from './highlight'

export type HighlightReq = { id: number; code: string; lang: string; maxChars: number }
export type HighlightRes = { id: number; lines: FlatToken[][] | null }

const scope = self as unknown as {
  onmessage: ((ev: MessageEvent<HighlightReq>) => void) | null
  postMessage: (msg: HighlightRes) => void
}

scope.onmessage = (ev: MessageEvent<HighlightReq>) => {
  const { id, code, lang, maxChars } = ev.data
  const lines = tokensByLine(code, lang, maxChars)
  scope.postMessage({ id, lines })
}
