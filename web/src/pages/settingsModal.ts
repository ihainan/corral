import { navigate } from '../router'
import { buildSettingsPath, type SettingsCatId, type SettingsSubId } from './settingsNav'

// Settings modal event: opens the two-column native-style Settings dialog over
// the current workspace (preserving live agents & terminals) when the viewport
// has room in both dimensions (>= 820px wide and >= 600px tall); narrow screens
// and landscape phones (e.g. 844x390) stay on the full page.
export const OPEN_SETTINGS = 'corral.openSettings'
const DESKTOP_SETTINGS_MQ = '(min-width: 820px) and (min-height: 600px)'

export function isDesktopSettings(): boolean {
  return window.matchMedia(DESKTOP_SETTINGS_MQ).matches
}

export interface OpenSettingsOptions {
  via?: string
}

export function openSettingsModal(cat?: SettingsCatId, opts?: OpenSettingsOptions): void
export function openSettingsModal(cat?: SettingsCatId, sub?: SettingsSubId | null, focusItem?: string | null): void
export function openSettingsModal(
  cat?: SettingsCatId,
  subOrOpts?: SettingsSubId | OpenSettingsOptions | null,
  focusItem?: string | null,
) {
  const isOpts = typeof subOrOpts === 'object' && subOrOpts !== null
  const sub: SettingsSubId | null = isOpts ? null : (subOrOpts ?? null)
  const via = isOpts ? subOrOpts.via?.trim() || undefined : undefined
  const focus = isOpts ? null : (focusItem ?? null)
  const onFullSettingsPage =
    location.pathname === '/settings' || location.pathname.startsWith('/settings/')
  if (isDesktopSettings() && !onFullSettingsPage) {
    window.dispatchEvent(new CustomEvent(OPEN_SETTINGS, { detail: { cat, sub, focusItem: focus, via } }))
  } else if (cat === 'subscriptions' && !sub && !onFullSettingsPage) {
    navigate(via ? '/subscriptions?via=' + encodeURIComponent(via) : '/subscriptions')
  } else {
    const base = cat ? buildSettingsPath(cat, sub) : '/settings'
    const dest = focus ? base + '?focus=' + encodeURIComponent(focus) : base
    navigate(dest)
  }
}

export type { SettingsCatId, SettingsSubId }
