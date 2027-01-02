import { formatScopeItem as formatScopeItemLogic } from '../corraldLogic'
import { hasKey, t, type I18nKey } from '../i18n'

// Human-readable label for a manifest scope item (reads/actions/writes/egress/budget/optional).
export function formatScopeItem(item: string): string {
  return formatScopeItemLogic(item, (key, params) => (hasKey(key) ? t(key as I18nKey, params) : null))
}

export function formatCapName(cap: string): string {
  const key = 'corrald.cap.' + cap
  if (hasKey(key)) return t(key as I18nKey)
  return cap
}
