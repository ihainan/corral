import type { AnchorHTMLAttributes, MouseEvent } from 'react'
import {
  classifyLink,
  iosStandaloneSafariBreakoutUrl,
  isPlainPrimaryClick,
  linkTargetProps,
  type ClickLike,
  type StandaloneNavEnv,
} from '../linkPolicy'
import { navigate } from '../router'

export interface AppLinkProps extends Omit<AnchorHTMLAttributes<HTMLAnchorElement>, 'href'> {
  href: string
  /** Force opening in a new tab with rel="noopener noreferrer" (e.g. standalone static docs or external apps). */
  newTab?: boolean
  /** Disable SPA interception for same-origin non-SPA endpoints (e.g. OIDC redirect or file downloads). */
  native?: boolean
}

export function getStandaloneNavEnv(): StandaloneNavEnv {
  if (typeof window === 'undefined') return {}
  const nav = (window.navigator ?? (typeof navigator !== 'undefined' ? navigator : undefined)) as
    | (Navigator & { standalone?: boolean })
    | undefined
  if (!nav) return {}
  return {
    standalone: nav.standalone === true,
    userAgent: typeof nav.userAgent === 'string' ? nav.userAgent : '',
    maxTouchPoints: typeof nav.maxTouchPoints === 'number' ? nav.maxTouchPoints : 0,
  }
}

// Unified link component for Corral:
// - Cross-origin http(s) links (and explicit newTab links) open in a new tab with rel="noopener noreferrer".
// - On iOS/iPadOS 17+ standalone Home-Screen PWAs, plain clicks break out to full Safari via x-safari-http(s)://
//   while keeping the clean https:// href in the DOM for long-press Copy Link / Share.
// - Same-origin Corral SPA routes stay in the current window on plain left-click while preserving native
//   Cmd/Ctrl+click and middle-click to open in a new tab.
// - External OS schemes (mailto:, tel:) keep default browser handling without spawning a stray blank tab.
export function AppLink({ href, newTab = false, native = false, target, rel, onClick, children, ...rest }: AppLinkProps) {
  const baseUrl = typeof window !== 'undefined' && window.location?.href ? window.location.href : 'http://localhost/'
  const info = classifyLink(href, baseUrl)
  if (!info.safe || info.normalizedHref === undefined) {
    // Rejected by link policy (e.g. unsafe scheme or control characters):
    // never emit `<a href>`; render the label as plain text.
    return (
      <span className={rest.className} title={rest.title} style={rest.style} aria-label={rest['aria-label']}>
        {children}
      </span>
    )
  }
  const safeHref = info.normalizedHref
  const policyAttrs = linkTargetProps(safeHref, baseUrl, newTab)
  const finalTarget = target ?? policyAttrs.target
  const finalRel = rel ?? policyAttrs.rel

  const handleClick = (e: MouseEvent<HTMLAnchorElement>) => {
    onClick?.(e)
    if (e.defaultPrevented) return
    if (!native && isPlainPrimaryClick(e)) {
      const breakout = iosStandaloneSafariBreakoutUrl(
        safeHref,
        baseUrl,
        newTab || target === '_blank',
        getStandaloneNavEnv(),
      )
      if (breakout) {
        e.preventDefault()
        window.location.assign(breakout)
        return
      }
    }
    if (finalTarget === '_blank' || native) return
    if (info.kind === 'internal-app' && info.spaPath && isPlainPrimaryClick(e)) {
      e.preventDefault()
      navigate(info.spaPath)
    }
  }

  return (
    <a {...rest} href={safeHref} target={finalTarget} rel={finalRel} onClick={handleClick}>
      {children}
    </a>
  )
}

// Opens a validated http(s) or same-origin URL in a new tab with noopener,noreferrer.
export function openInNewTab(href: string): Window | null {
  const info = classifyLink(href, window.location.href)
  if (!info.safe || info.kind === 'external-scheme' || !info.normalizedHref) return null
  const breakout = iosStandaloneSafariBreakoutUrl(href, window.location.href, true, getStandaloneNavEnv())
  if (breakout) {
    window.location.assign(breakout)
    return null
  }
  return window.open(info.normalizedHref, '_blank', 'noopener,noreferrer')
}

// Unified handler for terminal links (WebLinksAddon and OSC 8 linkHandler):
// - Only allows http(s) URLs.
// - External URLs always open in a new tab with noopener,noreferrer (or break out to Safari in iOS standalone PWA).
// - Same-origin Corral SPA URLs navigate in-place on a plain click, or open in a new tab on Cmd/Ctrl/middle click.
export function openTerminalLink(uri: string, e?: ClickLike): void {
  if (!/^https?:\/\//i.test(uri.trim())) return
  const info = classifyLink(uri, window.location.href)
  if (!info.safe || !info.normalizedHref) return
  if (info.kind === 'internal-app' && info.spaPath && (!e || isPlainPrimaryClick(e))) {
    navigate(info.spaPath)
    return
  }
  if (!e || isPlainPrimaryClick(e)) {
    const breakout = iosStandaloneSafariBreakoutUrl(uri, window.location.href, true, getStandaloneNavEnv())
    if (breakout) {
      window.location.assign(breakout)
      return
    }
  }
  window.open(info.normalizedHref, '_blank', 'noopener,noreferrer')
}
