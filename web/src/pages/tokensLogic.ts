// Pure helpers for Personal Access Tokens settings and admin pages.
// Kept React-free so web/scripts/test-tokens.mjs can test every rule directly in Node.
import type { I18nKey } from '../i18n'
import type { AdminPersonalAccessToken, PersonalAccessToken, TokenScope, TokenStatus } from '../api'

export const TOKEN_MAX_NAME_LEN = 64
export const TOKEN_MAX_ACTIVE = 20
export const TOKEN_EXPIRY_OPTIONS = [30, 90, 365, 0] as const
export type TokenExpiryDays = (typeof TOKEN_EXPIRY_OPTIONS)[number]

export function validateTokenName(raw: string): { ok: true; value: string } | { ok: false; errorKey: I18nKey } {
  const value = raw.trim()
  if (!value) return { ok: false, errorKey: 'tokens.nameEmpty' }
  if ([...value].length > TOKEN_MAX_NAME_LEN) return { ok: false, errorKey: 'tokens.nameTooLong' }
  if (/[\x00-\x1f\x7f-\x9f]/.test(value)) return { ok: false, errorKey: 'tokens.nameInvalid' }
  return { ok: true, value }
}

export function isValidExpiryDays(v: number): v is TokenExpiryDays {
  return v === 30 || v === 90 || v === 365 || v === 0
}

export function countActiveTokens(tokens: readonly Pick<PersonalAccessToken, 'status'>[]): number {
  let n = 0
  for (const tok of tokens) {
    if (tok.status === 'active') n++
  }
  return n
}

export function canCreateToken(
  tokens: readonly Pick<PersonalAccessToken, 'status'>[] | null,
  enabled: boolean,
): { ok: boolean; reasonKey?: I18nKey } {
  if (!enabled) return { ok: false, reasonKey: 'tokens.disabledNotice' }
  if (tokens && countActiveTokens(tokens) >= TOKEN_MAX_ACTIVE) {
    return { ok: false, reasonKey: 'tokens.limitReached' }
  }
  return { ok: true }
}

export function tokenStatusLabelKey(status: TokenStatus): I18nKey {
  switch (status) {
    case 'active':
      return 'tokens.status.active'
    case 'expired':
      return 'tokens.status.expired'
    case 'revoked':
      return 'tokens.status.revoked'
  }
}

export function tokenScopeLabelKey(scope: TokenScope): I18nKey {
  return scope === 'write' ? 'tokens.scope.write' : 'tokens.scope.read'
}

export function tokenExpiryOptionKey(days: TokenExpiryDays): I18nKey {
  switch (days) {
    case 30:
      return 'tokens.expiry.30'
    case 90:
      return 'tokens.expiry.90'
    case 365:
      return 'tokens.expiry.365'
    case 0:
      return 'tokens.expiry.0'
  }
}

export function filterAdminTokens(
  tokens: readonly AdminPersonalAccessToken[],
  showAll: boolean,
): AdminPersonalAccessToken[] {
  if (showAll) return [...tokens]
  return tokens.filter((tok) => tok.status === 'active')
}
