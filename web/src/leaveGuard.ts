// Leave-page confirmation (beforeunload): guards against closing the tab or
// installed-app window by mistake (e.g. Ctrl+W / Cmd+W) while a terminal
// session is open or an input box holds unsent text. Self-initiated reloads
// and redirects call allowLeave() / reloadPage() so they are never blocked.

export interface LeaveGuardInput {
  enabled: boolean
  bypassUntil: number
  now: number
  openTerminals: number
  hasDrafts: boolean
  hasMandatoryDrafts?: boolean
}

export interface DraftCheckOptions {
  // Always guard page refresh/tab close regardless of the confirmLeave preference
  // (which only governs terminal sessions and composer drafts).
  alwaysConfirm?: boolean
}

const ACTIVE_TERMINAL_STATUSES = new Set(['connecting', 'open', 'reconnecting', 'offline'])

export function isActiveTerminalStatus(status: string): boolean {
  return ACTIVE_TERMINAL_STATUSES.has(status)
}

export function shouldConfirmLeave(input: LeaveGuardInput): boolean {
  if (input.now < input.bypassUntil) return false
  if (input.hasMandatoryDrafts) return true
  if (!input.enabled) return false
  return input.openTerminals > 0 || input.hasDrafts
}

export type ReloadBlockerKind = 'plain-terminal' | 'transfer' | 'dictation'

const activeTerminals = new Set<symbol>()
const draftChecks = new Set<() => boolean>()
const mandatoryDraftChecks = new Set<() => boolean>()
const reloadBlockers = new Set<{ kind: ReloadBlockerKind; check: () => boolean }>()
let bypassUntil = 0

export function setLeaveGuardTerminal(token: symbol, active: boolean) {
  if (active) activeTerminals.add(token)
  else activeTerminals.delete(token)
}

export function registerDraftCheck(check: () => boolean, opts?: DraftCheckOptions): () => void {
  const target = opts?.alwaysConfirm ? mandatoryDraftChecks : draftChecks
  target.add(check)
  return () => target.delete(check)
}

export function hasTrackedDrafts(): boolean {
  for (const check of draftChecks) if (check()) return true
  for (const check of mandatoryDraftChecks) if (check()) return true
  return false
}

export function hasMandatoryDrafts(): boolean {
  for (const check of mandatoryDraftChecks) if (check()) return true
  return false
}

// Register an active non-recoverable connection or operation that would be lost
// on an automatic page reload (unpersisted plain shell, active file upload/download
// or transfer queue, active dictation/recording).
export function registerReloadBlocker(kind: ReloadBlockerKind, check: () => boolean): () => void {
  const entry = { kind, check }
  reloadBlockers.add(entry)
  return () => {
    reloadBlockers.delete(entry)
  }
}

export function activeReloadBlocker(): ReloadBlockerKind | null {
  for (const entry of reloadBlockers) {
    if (entry.check()) return entry.kind
  }
  return null
}

export function hasReloadBlockers(): boolean {
  return activeReloadBlocker() !== null
}

// Mark an intentional page reload or navigation so beforeunload does not prompt.
// Expires automatically if the browser aborts or ignores the navigation.
export function allowLeave(windowMs = 5000) {
  bypassUntil = Date.now() + windowMs
}

export function reloadPage() {
  allowLeave()
  location.reload()
}

export function installLeaveGuard(isEnabled: () => boolean): () => void {
  const onBeforeUnload = (e: BeforeUnloadEvent) => {
    if (
      !shouldConfirmLeave({
        enabled: isEnabled(),
        bypassUntil,
        now: Date.now(),
        openTerminals: activeTerminals.size,
        hasDrafts: hasTrackedDrafts(),
        hasMandatoryDrafts: hasMandatoryDrafts(),
      })
    )
      return
    e.preventDefault()
    e.returnValue = ''
  }
  window.addEventListener('beforeunload', onBeforeUnload)
  return () => window.removeEventListener('beforeunload', onBeforeUnload)
}
