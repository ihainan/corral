import type { I18nKey } from '../i18n'

// Common terminal font sizes offered alongside the stepper.
export const FONT_SIZE_PRESETS = [12, 13, 14, 16, 18] as const

// Bark push preset (Corral POSTs JSON {title, body, url} which Bark accepts directly).
export const BARK_PRESET_PREFIX = 'https://api.day.app/'
export const BARK_PRESET_TEMPLATE = 'https://api.day.app/'

function normalizePrefix(raw: string): { scheme: string; host: string; path: string } | null {
  try {
    const u = new URL(raw.trim())
    if (u.protocol !== 'https:' && u.protocol !== 'http:') return null
    if (!u.host) return null
    let path = u.pathname || '/'
    if (!path.endsWith('/')) path += '/'
    return { scheme: u.protocol, host: u.host.toLowerCase(), path }
  } catch {
    return null
  }
}

/**
 * Matches a candidate webhook URL against an administrator-allowed prefix using
 * the same scheme/host/whole-segment path rules as internal/notify.CheckWebhook.
 */
export function matchesWebhookPrefix(candidateUrl: string, prefixRaw: string): boolean {
  const prefix = normalizePrefix(prefixRaw)
  if (!prefix) return false
  try {
    const u = new URL(candidateUrl.trim())
    if (u.protocol !== prefix.scheme) return false
    if (u.host.toLowerCase() !== prefix.host) return false
    const path = u.pathname || '/'
    return path + '/' === prefix.path || path.startsWith(prefix.path)
  } catch {
    return false
  }
}

/**
 * Returns true when at least one allowed webhook prefix permits sending to
 * Bark's official endpoint (https://api.day.app/<device_key>).
 */
export function isBarkWebhookAllowed(prefixes: readonly string[] | null | undefined): boolean {
  if (!prefixes || prefixes.length === 0) return false
  return prefixes.some((p) => matchesWebhookPrefix('https://api.day.app/device-key', p))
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
