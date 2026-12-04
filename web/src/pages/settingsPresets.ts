import type { I18nKey } from '../i18n'

// Common terminal font sizes offered alongside the stepper.
export const FONT_SIZE_PRESETS = [12, 13, 14, 16, 18] as const

// Bark push preset (Corral POSTs JSON {title, body, url} which Bark accepts directly).
export const BARK_PRESET_PREFIX = 'https://api.day.app/'
export const BARK_PRESET_TEMPLATE = 'https://api.day.app/'

const UPPER_HEX = '0123456789ABCDEF'
const UTF8_ENCODER = new TextEncoder()

function isHexDigit(code: number): boolean {
  return (
    (code >= 0x30 && code <= 0x39) || // 0-9
    (code >= 0x41 && code <= 0x46) || // A-F
    (code >= 0x61 && code <= 0x66) // a-f
  )
}

function unhex(code: number): number {
  if (code >= 0x30 && code <= 0x39) return code - 0x30
  if (code >= 0x41 && code <= 0x46) return code - 0x41 + 10
  return code - 0x61 + 10
}

/**
 * Mirrors Go net/url.shouldEscape(c, encodePath) for URL path bytes.
 * Any non-ASCII byte (>= 0x80) is escaped.
 */
function shouldEscapePathByte(c: number): boolean {
  if ((c >= 0x41 && c <= 0x5a) || (c >= 0x61 && c <= 0x7a) || (c >= 0x30 && c <= 0x39)) {
    return false
  }
  switch (c) {
    case 0x2d: // '-'
    case 0x5f: // '_'
    case 0x2e: // '.'
    case 0x7e: // '~'
    case 0x24: // '$'
    case 0x26: // '&'
    case 0x2b: // '+'
    case 0x2c: // ','
    case 0x2f: // '/'
    case 0x3a: // ':'
    case 0x3b: // ';'
    case 0x3d: // '='
    case 0x40: // '@'
      return false
    default:
      return true
  }
}

/**
 * Mirrors Go net/url.validEncoded(s, encodePath).
 * Returns false if rawPath contains any non-ASCII byte or unescaped character
 * that Go's encodePath rejects.
 */
function validEncodedPath(rawBytes: Uint8Array): boolean {
  for (let i = 0; i < rawBytes.length; i++) {
    const b = rawBytes[i]
    switch (b) {
      case 0x21: // '!'
      case 0x24: // '$'
      case 0x26: // '&'
      case 0x27: // '\''
      case 0x28: // '('
      case 0x29: // ')'
      case 0x2a: // '*'
      case 0x2b: // '+'
      case 0x2c: // ','
      case 0x3b: // ';'
      case 0x3d: // '='
      case 0x3a: // ':'
      case 0x40: // '@'
      case 0x5b: // '['
      case 0x5d: // ']'
      case 0x25: // '%'
        continue
      default:
        if (shouldEscapePathByte(b)) return false
    }
  }
  return true
}

/**
 * Mirrors Go net/url.unescape(s, encodePath) on raw UTF-8 bytes.
 * Returns null if any '%' is not followed by two hex digits.
 */
function goUnescapePathBytes(rawBytes: Uint8Array): Uint8Array | null {
  const out: number[] = []
  for (let i = 0; i < rawBytes.length; i++) {
    const b = rawBytes[i]
    if (b === 0x25) {
      if (i + 2 >= rawBytes.length || !isHexDigit(rawBytes[i + 1]) || !isHexDigit(rawBytes[i + 2])) {
        return null
      }
      out.push((unhex(rawBytes[i + 1]) << 4) | unhex(rawBytes[i + 2]))
      i += 2
    } else {
      out.push(b)
    }
  }
  return new Uint8Array(out)
}

/**
 * Mirrors Go net/url.escape(u.Path, encodePath) on decoded path bytes.
 */
function goEscapePathBytes(decodedBytes: Uint8Array): string {
  let out = ''
  for (let i = 0; i < decodedBytes.length; i++) {
    const b = decodedBytes[i]
    if (shouldEscapePathByte(b)) {
      out += '%' + UPPER_HEX[b >> 4] + UPPER_HEX[b & 0x0f]
    } else {
      out += String.fromCharCode(b)
    }
  }
  return out
}

/**
 * Mirrors internal/notify.hasDotSegment(u.Path) on decoded path bytes.
 */
function hasDotSegmentBytes(decodedBytes: Uint8Array): boolean {
  let segStart = 0
  for (let i = 0; i <= decodedBytes.length; i++) {
    if (i === decodedBytes.length || decodedBytes[i] === 0x2f) {
      const len = i - segStart
      if (len === 1 && decodedBytes[segStart] === 0x2e) return true
      if (len === 2 && decodedBytes[segStart] === 0x2e && decodedBytes[segStart + 1] === 0x2e) return true
      segStart = i + 1
    }
  }
  return false
}

interface ParsedWebhookURL {
  scheme: 'http' | 'https'
  host: string // lowercased host including explicit port (even :443 / :80), matching Go net/url.URL.Host
  escapedPath: string // matches Go net/url.URL.EscapedPath()
  hasQuery: boolean
  hasFragment: boolean
}

/**
 * Parses an http(s) URL preserving raw host (including explicit default ports
 * like :443 or :80) and computing Go net/url.URL.EscapedPath() (including
 * percent-encoding of non-ASCII path segments), matching internal/notify/notify.go.
 */
function parseRawWebhookURL(raw: string): ParsedWebhookURL | null {
  if (!raw || /[\s\x00-\x1f\x7f]/.test(raw)) return null
  const m = /^([a-zA-Z][a-zA-Z0-9+.-]*):\/\/([^/?#]*)([^?#]*)(\?[^#]*)?(#.*)?$/.exec(raw)
  if (!m) return null
  const scheme = m[1].toLowerCase()
  if (scheme !== 'http' && scheme !== 'https') return null
  const authority = m[2]
  if (!authority || authority.includes('@')) return null
  // Validate overall URL syntax (e.g. port bounds, IPv6 brackets) via URL parser
  // while keeping our raw authority so default ports (:443 / :80) are NOT stripped.
  try {
    const check = new URL(raw)
    if (check.username || check.password) return null
  } catch {
    return null
  }
  const rawPath = m[3] || ''
  const rawPathBytes = UTF8_ENCODER.encode(rawPath)
  const decodedBytes = goUnescapePathBytes(rawPathBytes)
  if (!decodedBytes) return null
  if (hasDotSegmentBytes(decodedBytes)) return null

  // Exact Go (*url.URL).EscapedPath() semantics:
  // preserve rawPath when it is validEncoded(encodePath); otherwise escape(u.Path, encodePath).
  let escapedPath: string
  if (rawPath !== '' && validEncodedPath(rawPathBytes)) {
    escapedPath = rawPath
  } else if (decodedBytes.length === 1 && decodedBytes[0] === 0x2a) {
    escapedPath = '*'
  } else {
    escapedPath = goEscapePathBytes(decodedBytes)
  }

  return {
    scheme,
    host: authority.toLowerCase(),
    escapedPath,
    hasQuery: m[4] !== undefined,
    hasFragment: m[5] !== undefined,
  }
}

export interface NormalizedWebhookPrefix {
  scheme: 'http' | 'https'
  host: string
  path: string // always ends with '/'
}

/**
 * Parses an administrator-configured webhook prefix using the exact same rules
 * as internal/notify.parseWebhookPrefixes.
 */
export function parseWebhookPrefix(raw: string): NormalizedWebhookPrefix | null {
  const u = parseRawWebhookURL(raw)
  if (!u || u.hasQuery || u.hasFragment) return null
  const path = u.escapedPath.endsWith('/') ? u.escapedPath : u.escapedPath + '/'
  return { scheme: u.scheme, host: u.host, path }
}

/**
 * Matches a candidate webhook URL against an administrator-allowed prefix using
 * the exact same scheme, host (with explicit port), and whole-segment path
 * rules as internal/notify.CheckWebhook.
 */
export function matchesWebhookPrefix(candidateUrl: string, prefixRaw: string): boolean {
  const prefix = parseWebhookPrefix(prefixRaw)
  if (!prefix) return false
  const u = parseRawWebhookURL(candidateUrl)
  if (!u) return false
  const path = u.escapedPath === '' ? '/' : u.escapedPath
  return u.scheme === prefix.scheme && u.host === prefix.host && (path + '/' === prefix.path || path.startsWith(prefix.path))
}

export function matchesAnyWebhookPrefix(candidateUrl: string, prefixes: readonly string[] | null | undefined): boolean {
  if (!prefixes || prefixes.length === 0) return false
  return prefixes.some((p) => matchesWebhookPrefix(candidateUrl, p))
}

export type BarkPresetResolution =
  | {
      available: false
      mode: 'unavailable'
      fillUrl: null
      matchedPrefix: null
    }
  | {
      available: true
      mode: 'template' | 'exact'
      fillUrl: string
      matchedPrefix: string
    }

/**
 * Resolves whether the Bark preset is usable under the administrator's allowed
 * webhook prefixes.
 *
 * - Whole-domain prefix (`https://api.day.app` / `https://api.day.app/`):
 *   returns mode='template' and fillUrl='https://api.day.app/'.
 * - Specific device path under `https://api.day.app/` (e.g.
 *   `https://api.day.app/my-real-device-key` with or without trailing slash):
 *   returns mode='exact' and fillUrl='https://api.day.app/my-real-device-key'
 *   (which passes Go CheckWebhook and works directly with Bark POST /:key).
 * - Explicit non-matching port (e.g. `https://api.day.app:443/`):
 *   unavailable because Go CheckWebhook compares raw Host including port.
 */
export function resolveBarkWebhookPreset(prefixes: readonly string[] | null | undefined): BarkPresetResolution {
  if (!prefixes || prefixes.length === 0) {
    return { available: false, mode: 'unavailable', fillUrl: null, matchedPrefix: null }
  }
  let exactMatch: BarkPresetResolution | null = null
  for (const raw of prefixes) {
    const p = parseWebhookPrefix(raw)
    if (!p) continue
    if (p.scheme !== 'https' || p.host !== 'api.day.app') continue
    const normalized = `${p.scheme}://${p.host}${p.path}`
    if (p.path === '/') {
      return {
        available: true,
        mode: 'template',
        fillUrl: BARK_PRESET_TEMPLATE,
        matchedPrefix: normalized,
      }
    }
    if (!exactMatch) {
      // Strip trailing slash for Bark POST https://api.day.app/<device_key>
      const directUrl = `https://api.day.app${p.path.slice(0, -1)}`
      if (matchesWebhookPrefix(directUrl, raw)) {
        exactMatch = {
          available: true,
          mode: 'exact',
          fillUrl: directUrl,
          matchedPrefix: normalized,
        }
      }
    }
  }
  return exactMatch ?? { available: false, mode: 'unavailable', fillUrl: null, matchedPrefix: null }
}

/**
 * Convenience boolean wrapper over resolveBarkWebhookPreset.
 */
export function isBarkWebhookAllowed(prefixes: readonly string[] | null | undefined): boolean {
  return resolveBarkWebhookPreset(prefixes).available
}

export interface CustomKeyPreset {
  id: string
  nameKey: I18nKey
  labelKey: I18nKey
  keys: string
}

// Verified against web/src/terminal/macro.ts parseMacro().
export const CUSTOM_KEY_PRESETS: CustomKeyPreset[] = [
  { id: 'tmux-new', nameKey: 'customKeys.preset.tmuxNew', labelKey: 'customKeys.preset.tmuxNewLabel', keys: 'C-b c' },
  { id: 'tmux-detach', nameKey: 'customKeys.preset.tmuxDetach', labelKey: 'customKeys.preset.tmuxDetachLabel', keys: 'C-b d' },
  { id: 'tmux-next', nameKey: 'customKeys.preset.tmuxNext', labelKey: 'customKeys.preset.tmuxNextLabel', keys: 'C-b n' },
  { id: 'tmux-prev', nameKey: 'customKeys.preset.tmuxPrev', labelKey: 'customKeys.preset.tmuxPrevLabel', keys: 'C-b p' },
  { id: 'interrupt', nameKey: 'customKeys.preset.interrupt', labelKey: 'customKeys.preset.interruptLabel', keys: 'C-c' },
  { id: 'double-esc', nameKey: 'customKeys.preset.doubleEsc', labelKey: 'customKeys.preset.doubleEscLabel', keys: 'Esc Esc' },
  { id: 'shift-tab', nameKey: 'customKeys.preset.shiftTab', labelKey: 'customKeys.preset.shiftTabLabel', keys: 'S-Tab' },
  { id: 'clear', nameKey: 'customKeys.preset.clear', labelKey: 'customKeys.preset.clearLabel', keys: '"/clear" Enter' },
  { id: 'git-status', nameKey: 'customKeys.preset.gitStatus', labelKey: 'customKeys.preset.gitStatusLabel', keys: '"git status" Enter' },
  { id: 'search-hist', nameKey: 'customKeys.preset.searchHist', labelKey: 'customKeys.preset.searchHistLabel', keys: 'C-r' },
  { id: 'repeat-last', nameKey: 'customKeys.preset.repeatLast', labelKey: 'customKeys.preset.repeatLastLabel', keys: 'Up Enter' },
]
