// Pure OSC 52 remote clipboard policy, parsing, and preview formatting.
// Kept free of React/DOM imports so Node unit tests can import it directly.

export type RemoteClipboardMode = 'off' | 'ask' | 'allow'
export type RemoteClipboardDecision = 'deny' | 'ask' | 'write'

// REMOTE_COPY_LIMIT bounds the text a program on the host may copy (in base64
// characters: about 750 KB of text).
export const REMOTE_COPY_LIMIT = 1 << 20

// isOsc52ReadRequest reports whether an OSC 52 payload ("<targets>;<payload>")
// is asking to read the local clipboard ("?"). Read requests are always denied.
export function isOsc52ReadRequest(data: string): boolean {
  const i = data.indexOf(';')
  if (i < 0) return false
  return data.slice(i + 1).trim() === '?'
}

// parseOsc52Write decodes the text of an OSC 52 "set the clipboard" request
// ("<targets>;<base64>"), or returns null for anything else: a request to read
// the clipboard ("?"), to clear it, one too large, invalid base64, or invalid UTF-8.
export function parseOsc52Write(data: string): string | null {
  const i = data.indexOf(';')
  if (i < 0) return null
  const b64 = data.slice(i + 1)
  if (b64 === '' || b64.trim() === '?' || b64.length > REMOTE_COPY_LIMIT) return null
  try {
    const bin = atob(b64)
    return new TextDecoder('utf-8', { fatal: true }).decode(Uint8Array.from(bin, (c) => c.charCodeAt(0))) || null
  } catch {
    return null
  }
}

// decideRemoteClipboard resolves what to do when a live foreground terminal
// receives a valid OSC 52 write request.
// Switching the global setting to 'off' always takes precedence over a prior
// per-session "allow for this session" grant.
export function decideRemoteClipboard(mode: RemoteClipboardMode, sessionAllowed: boolean): RemoteClipboardDecision {
  if (mode === 'off') return 'deny'
  if (mode === 'allow') return 'write'
  return sessionAllowed ? 'write' : 'ask'
}

export interface RemoteClipboardSummary {
  preview: string
  charCount: number
  lineCount: number
  hasNewline: boolean
  truncated: boolean
}

function visibleControlChar(ch: string): string {
  const code = ch.charCodeAt(0)
  if (code === 0x09) return ' ' // tab -> single space in inline preview
  if (code >= 0x00 && code <= 0x1f) return String.fromCharCode(0x2400 + code) // Unicode Control Pictures (e.g. ESC -> ␛)
  if (code === 0x7f) return '␡'
  return ch
}

// summarizeRemoteClipboard builds a safe, single-line preview and line/newline
// metadata for the "ask each time" confirmation bar.
export function summarizeRemoteClipboard(text: string, maxChars = 80): RemoteClipboardSummary {
  const charCount = [...text].length
  const normalized = text.replace(/\r\n|\r/g, '\n')
  const hasNewline = normalized.includes('\n')
  const rawLines = normalized.split('\n')
  const lineCount =
    rawLines.length > 1 && rawLines[rawLines.length - 1] === ''
      ? rawLines.length - 1
      : rawLines.length

  const sanitized = normalized
    .replace(/\n/g, ' ↵ ')
    .replace(/[\x00-\x1f\x7f]/g, visibleControlChar)
  const chars = [...sanitized]
  const limit = Math.max(1, maxChars)
  const truncated = chars.length > limit
  const preview = truncated ? chars.slice(0, limit).join('') + '…' : sanitized

  return {
    preview,
    charCount,
    lineCount,
    hasNewline,
    truncated,
  }
}
