// Normalization of user text sent to an agent's terminal pane.
// Rules must stay identical to internal/web/conversation.go:normalizeSendText
// (verified against internal/web/testdata/send_text_cases.json in both suites):
//   - U+2028, U+2029, \v (0x0B), \f (0x0C), U+0085 (NEL), \r\n, \r -> \n
//   - remaining C0 control chars (other than \t and \n) and 0x7F–0x9F are
//     removed so no control key or escape sequence (including ESC 0x1B)
//     reaches the terminal.

export const MAX_SEND_TEXT = 100 << 10

const utf8Encoder = new TextEncoder()

export function utf8ByteLength(s: string): number {
  return utf8Encoder.encode(s).length
}

export function normalizeSendText(s: string): string {
  return s
    .replace(/\r\n/g, '\n')
    .replace(/[\r\v\f\u0085\u2028\u2029]/g, '\n')
    .replace(/[\u0000-\u0008\u000e-\u001f\u007f-\u009f]/g, '')
}

// Expand labels from `labels` inside `s`, applying `normalizeSendText` across
// chunk boundaries (including a trailing '\r' paired with a leading '\n' in
// the next chunk) and enforcing `maxBytes` strictly on the normalized UTF-8
// byte length (matching Go's maxSendText check). Returns null if the
// normalized UTF-8 byte length exceeds `maxBytes`.
export function expandLabelsNormalized(s: string, labels: ReadonlyMap<string, string>, maxBytes: number): string | null {
  let out = ''
  let bytes = 0
  let prevEndedWithCR = false
  let rest = s
  const append = (chunk: string): boolean => {
    if (!chunk) return true
    if (prevEndedWithCR && chunk.charCodeAt(0) === 0x0a) {
      chunk = chunk.slice(1)
      prevEndedWithCR = false
      if (!chunk) return true
    }
    prevEndedWithCR = chunk.charCodeAt(chunk.length - 1) === 0x0d
    const clean = normalizeSendText(chunk)
    if (!clean) return true
    bytes += utf8ByteLength(clean)
    if (bytes > maxBytes) return false
    out += clean
    return true
  }
  for (;;) {
    let at = -1
    let label = ''
    for (const l of labels.keys()) {
      const i = rest.indexOf(l)
      if (i >= 0 && (at < 0 || i < at)) [at, label] = [i, l]
    }
    if (at < 0) break
    if (!append(rest.slice(0, at))) return null
    if (!append(labels.get(label)!)) return null
    rest = rest.slice(at + label.length)
  }
  if (!append(rest)) return null
  return out
}

// Single-line variant for prompt rows (reply / fill) that cannot hold line
// breaks or tabs: applies the same normalization, then collapses line breaks
// and tabs to spaces.
export function normalizeInlineText(s: string): string {
  return normalizeSendText(s).replace(/[\n\t]+/g, ' ')
}

// Whether pasted plain text contains characters that normalizeSendText changes
// beyond ordinary CR/CRLF line breaks (which <textarea> already normalizes).
export function needsPasteNormalize(raw: string): boolean {
  return /[\v\f\u0085\u2028\u2029\u0000-\u0008\u000e-\u001f\u007f-\u009f]/.test(raw)
}
