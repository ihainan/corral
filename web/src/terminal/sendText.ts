// Normalization of user text sent to an agent's terminal pane.
// Rules must stay identical to internal/web/conversation.go:normalizeSendText
// (verified against internal/web/testdata/send_text_cases.json in both suites):
//   - U+2028, U+2029, \v (0x0B), \f (0x0C), U+0085 (NEL), \r\n, \r -> \n
//   - remaining C0 control chars (other than \t and \n) and 0x7F–0x9F are
//     removed so no control key or escape sequence (including ESC 0x1B)
//     reaches the terminal.

export const MAX_SEND_TEXT = 100 << 10

export function normalizeSendText(s: string): string {
  return s
    .replace(/\r\n/g, '\n')
    .replace(/[\r\v\f\u0085\u2028\u2029]/g, '\n')
    .replace(/[\u0000-\u0008\u000e-\u001f\u007f-\u009f]/g, '')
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
