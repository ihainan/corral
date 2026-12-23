// Pure URL classification and click-handling policy for Corral links.
// Kept free of DOM/browser globals so unit tests in web/scripts/ can run it directly.

export type LinkKind =
  | 'hash' // '#section' or empty — same document
  | 'internal-app' // same-origin Corral SPA route ('/', '/agents', '/t/abc', ...)
  | 'same-origin-other' // same-origin non-SPA endpoint ('/api/...', '/THIRD-PARTY-NOTICES.txt')
  | 'external-http' // cross-origin http(s) URL — always opens in a new tab
  | 'external-scheme' // mailto:, tel:, sms: — external protocol, handled by OS without spawning a blank tab
  | 'unsafe' // javascript:, data:, vbscript:, file:, malformed — never opened programmatically

export interface LinkInfo {
  kind: LinkKind
  /** True when the link points outside Corral (cross-origin http(s) or external protocol like mailto:/tel:). */
  external: boolean
  /** True when clicking should default to a new tab/window with rel="noopener noreferrer". */
  openInNewTab: boolean
  /** True for links safe to open. False for javascript:, data:, vbscript:, file:, or invalid URLs. */
  safe: boolean
  /** Canonical normalized href to write into `<a href>` when safe === true. */
  normalizedHref?: string
  /** Path+search+hash for in-app SPA navigation when kind === 'internal-app'. */
  spaPath?: string
}

export interface ClickLike {
  metaKey: boolean
  ctrlKey: boolean
  shiftKey: boolean
  altKey?: boolean
  button: number
  defaultPrevented?: boolean
}

const EXTERNAL_OS_SCHEMES = new Set(['mailto:', 'tel:', 'sms:'])
const HTTP_SCHEMES = new Set(['http:', 'https:'])
const SCHEME_RE = /^([a-zA-Z][a-zA-Z\d+.-]*):/

// Matches Corral's client-side SPA routes (see web/src/app.tsx route()).
export function isAppRoutePath(pathname: string): boolean {
  const p = pathname.length > 1 && pathname.endsWith('/') ? pathname.slice(0, -1) : pathname
  if (
    p === '/' ||
    p === '/hosts' ||
    p === '/hosts/new' ||
    p === '/agents' ||
    p === '/t' ||
    p === '/keys' ||
    p === '/settings' ||
    p === '/recordings' ||
    p === '/admin/users' ||
    p === '/admin/audit' ||
    p === '/admin/settings' ||
    p === '/login' ||
    p === '/setup'
  ) {
    return true
  }
  if (/^\/hosts\/[^/]+\/edit$/.test(p)) return true
  if (/^\/settings\/[^/]+(?:\/[^/]+)?$/.test(p)) return true
  if (/^\/[tw]\/[^/]+$/.test(p)) return true
  if (/^\/recordings\/[^/]+$/.test(p)) return true
  if (/^\/invite\/[^/]+$/.test(p)) return true
  return false
}

export function classifyLink(href: string, baseUrl: string): LinkInfo {
  if (/[\x00-\x1f\x7f]/.test(href)) {
    return { kind: 'unsafe', external: false, openInNewTab: false, safe: false }
  }
  const raw = href.trim()
  if (!raw || raw.startsWith('#')) {
    return { kind: 'hash', external: false, openInNewTab: false, safe: true, normalizedHref: raw }
  }
  const schemeMatch = SCHEME_RE.exec(raw)
  if (schemeMatch) {
    const scheme = schemeMatch[1].toLowerCase() + ':'
    if (EXTERNAL_OS_SCHEMES.has(scheme)) {
      const normalizedHref = scheme + raw.slice(schemeMatch[0].length)
      return { kind: 'external-scheme', external: true, openInNewTab: false, safe: true, normalizedHref }
    }
    if (!HTTP_SCHEMES.has(scheme)) {
      return { kind: 'unsafe', external: false, openInNewTab: false, safe: false }
    }
  }
  let base: URL
  let parsed: URL
  try {
    base = new URL(baseUrl)
    parsed = new URL(raw, base)
  } catch {
    return { kind: 'unsafe', external: false, openInNewTab: false, safe: false }
  }
  if (!HTTP_SCHEMES.has(parsed.protocol)) {
    return { kind: 'unsafe', external: false, openInNewTab: false, safe: false }
  }
  if (parsed.origin !== base.origin) {
    return {
      kind: 'external-http',
      external: true,
      openInNewTab: true,
      safe: true,
      normalizedHref: parsed.href,
    }
  }
  const sameOriginPath = parsed.pathname + parsed.search + parsed.hash
  if (isAppRoutePath(parsed.pathname)) {
    return {
      kind: 'internal-app',
      external: false,
      openInNewTab: false,
      safe: true,
      normalizedHref: sameOriginPath,
      spaPath: sameOriginPath,
    }
  }
  return {
    kind: 'same-origin-other',
    external: false,
    openInNewTab: false,
    safe: true,
    normalizedHref: sameOriginPath,
  }
}

export function isExternalLink(href: string, baseUrl: string): boolean {
  return classifyLink(href, baseUrl).external
}

export function shouldOpenInNewTab(href: string, baseUrl: string, forceNewTab = false): boolean {
  const info = classifyLink(href, baseUrl)
  if (!info.safe) return false
  if (info.openInNewTab) return true
  return forceNewTab && info.kind !== 'external-scheme'
}

export function linkTargetProps(
  href: string,
  baseUrl: string,
  forceNewTab = false,
): { target?: '_blank'; rel?: 'noopener noreferrer' } {
  return shouldOpenInNewTab(href, baseUrl, forceNewTab) ? { target: '_blank', rel: 'noopener noreferrer' } : {}
}

// Plain primary-button click with no modifiers: handled by in-app SPA routing.
// Cmd/Ctrl/Shift/Alt+click or middle-click returns false so the browser opens a new tab natively.
export function isPlainPrimaryClick(e: ClickLike): boolean {
  return !e.defaultPrevented && e.button === 0 && !e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey
}

export interface StandaloneNavEnv {
  standalone?: boolean
  userAgent?: string
  maxTouchPoints?: number
}

// On iOS/iPadOS 17+ standalone Home-Screen PWAs (navigator.standalone === true),
// cross-origin target="_blank" and window.open() are trapped inside an in-PWA modal
// SFSafariViewController sheet. Navigating to x-safari-http(s):// hands the URL
// directly to the external Safari browser app.
export function isIosStandaloneSafariBreakoutSupported(env?: StandaloneNavEnv): boolean {
  if (env?.standalone !== true) return false
  const ua = env.userAgent ?? ''
  if (/Android|Windows|Linux/i.test(ua)) return false
  if (/(?:iPhone|iPad|iPod)/i.test(ua)) {
    const m = /\bOS (\d+)[_.]/.exec(ua)
    return m !== null && Number(m[1]) >= 17
  }
  if (/Macintosh/i.test(ua) && (env.maxTouchPoints ?? 0) > 1) {
    const m = /\bVersion\/(\d+)\./.exec(ua) ?? /\bOS (\d+)[_.]/.exec(ua)
    return m === null || Number(m[1]) >= 17
  }
  return false
}

export function iosStandaloneSafariBreakoutUrl(
  href: string,
  baseUrl: string,
  forceNewTab = false,
  env?: StandaloneNavEnv,
): string | null {
  if (!isIosStandaloneSafariBreakoutSupported(env)) return null
  const info = classifyLink(href, baseUrl)
  if (!info.safe || !info.normalizedHref || info.kind === 'hash' || !shouldOpenInNewTab(href, baseUrl, forceNewTab)) {
    return null
  }
  let abs: string
  try {
    abs = new URL(info.normalizedHref, baseUrl).href
  } catch {
    return null
  }
  if (!/^https?:\/\//i.test(abs)) return null
  return abs.replace(/^http(s?):\/\//i, (_, s: string) => 'x-safari-http' + s.toLowerCase() + '://')
}
