import type { I18nKey } from '../i18n'

// Common terminal font sizes offered alongside the stepper.
export const FONT_SIZE_PRESETS = [12, 13, 14, 16, 18] as const

// Bark push preset (Corral POSTs JSON {title, body, url} which Bark accepts directly).
export const BARK_PRESET_PREFIX = 'https://api.day.app/'
export const BARK_PRESET_TEMPLATE = 'https://api.day.app/'

interface ParsedWebhookURL {
  scheme: 'http' | 'https'
  host: string // lowercased host including explicit port (even :443 / :80), matching Go net/url.URL.Host
  escapedPath: string
  decodedPath: string
  hasQuery: boolean
  hasFragment: boolean
}

function hasDotSegment(path: string): boolean {
  for (const seg of path.split('/')) {
    if (seg === '.' || seg === '..') return true
  }
  return false
}

/**
 * Parses an http(s) URL preserving raw host (including explicit default ports
 * like :443 or :80) and raw path segments before dot-segment normalization,
 * matching Go's net/url.Parse as used by internal/notify/notify.go.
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
  const escapedPath = m[3] || ''
  let decodedPath: string
  try {
    decodedPath = decodeURIComponent(escapedPath)
  } catch {
    return null
  }
  if (hasDotSegment(escapedPath) || hasDotSegment(decodedPath)) return null
  return {
    scheme,
    host: authority.toLowerCase(),
    escapedPath,
    decodedPath,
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
