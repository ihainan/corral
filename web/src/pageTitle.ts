// Unified document.title coordinator so waiting-agent counts (agents.ts) and
// background in-page alert prefixes (InPageAlerts.tsx) never overwrite each
// other when updating or restoring the page title.

export interface PageTitleState {
  baseTitle: string
  waitingCount: number
  alertPrefix: string
}

export function composePageTitle(state: PageTitleState): string {
  const base = state.baseTitle || 'Corral'
  if (state.alertPrefix) return `${state.alertPrefix}${base}`
  return state.waitingCount > 0 ? `(${state.waitingCount}) ${base}` : base
}

const current: PageTitleState = {
  baseTitle: 'Corral',
  waitingCount: 0,
  alertPrefix: '',
}

function applyDocumentTitle() {
  if (typeof document !== 'undefined') {
    document.title = composePageTitle(current)
  }
}

export function setBasePageTitle(title: string) {
  const next = title || 'Corral'
  if (current.baseTitle === next) return
  current.baseTitle = next
  applyDocumentTitle()
}

export function setWaitingPageTitle(n: number | null) {
  const next = n && n > 0 ? Math.floor(n) : 0
  current.waitingCount = next
  applyDocumentTitle()
}

export function setAlertTitlePrefix(prefix: string) {
  if (current.alertPrefix === prefix) return
  current.alertPrefix = prefix
  applyDocumentTitle()
}

export function getComposedPageTitle(): string {
  return composePageTitle(current)
}
