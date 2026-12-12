// Pure state and copy helpers for the unified herdr one-click installer flow.
// Kept free of React and DOM imports so Node unit tests can import it directly.

export const HERDR_MIN_VERSION = '0.9.5'

export type HerdrInstallView =
  | 'loading'
  | 'load_error'
  | 'unavailable'
  | 'confirm'
  | 'running'
  | 'conflict'
  | 'unsupported'
  | 'hostkey'
  | 'error'
  | 'succeeded'

export interface HerdrInstallStatusLike {
  available: boolean
  bundled_version?: string
  target?: string
  version?: number
  state: 'idle' | 'running' | 'succeeded' | 'failed'
  step?: string
  op_id?: string
  installed_version?: string
  installed_path?: string
  error?: string
  detail?: string
  os?: string
  arch?: string
  machine?: string
  distro?: string
  existing_version?: string
  can_replace?: boolean
  expected?: string
  got?: string
  corrald_enabled?: boolean
}

export function classifyHerdrInstallView(
  status: HerdrInstallStatusLike | null,
  opts?: { forceConfirm?: boolean; loadFailed?: boolean },
): HerdrInstallView {
  if (!status) return opts?.loadFailed ? 'load_error' : 'loading'
  if (status.state === 'running') return 'running'
  if (status.state === 'succeeded') return 'succeeded'
  if (!status.available) return 'unavailable'
  if (opts?.forceConfirm) return 'confirm'
  if (status.state === 'failed') {
    if (status.error === 'existing_binary' && status.can_replace) return 'conflict'
    if (status.error === 'unsupported_platform' || status.error === 'unknown_platform') return 'unsupported'
    if (status.error === 'host_key_changed' && status.expected && status.got) return 'hostkey'
    if (status.error === 'host_key_unknown' && status.got) return 'hostkey'
    return 'error'
  }
  return 'confirm'
}

// Show an inline progress-polling warning after 3 consecutive failed status
// polls while an installation is running so transient network hiccups do not
// flash, while sustained failures are clearly surfaced (B46).
export function shouldShowHerdrPollWarning(consecutiveFailures: number): boolean {
  return consecutiveFailures >= 3
}

export type HerdrStepKey =
  | 'herdrInstall.step.connecting'
  | 'herdrInstall.step.probing'
  | 'herdrInstall.step.uploading'
  | 'herdrInstall.step.verifying'
  | 'herdrInstall.step.refreshing'
  | 'herdrInstall.step.working'

export function herdrStepLabelKey(step?: string): HerdrStepKey {
  switch ((step ?? '').trim().toLowerCase()) {
    case 'connecting':
      return 'herdrInstall.step.connecting'
    case 'probing':
      return 'herdrInstall.step.probing'
    case 'uploading':
      return 'herdrInstall.step.uploading'
    case 'verifying':
      return 'herdrInstall.step.verifying'
    case 'refreshing':
      return 'herdrInstall.step.refreshing'
    default:
      return 'herdrInstall.step.working'
  }
}

export function herdrStepIndex(step?: string): { current: number; total: number } {
  const order = ['connecting', 'probing', 'uploading', 'verifying', 'refreshing']
  const idx = order.indexOf((step ?? '').trim().toLowerCase())
  return { current: idx >= 0 ? idx + 1 : 1, total: order.length }
}

export type HerdrErrorKey =
  | 'herdrInstall.err.unavailable'
  | 'herdrInstall.err.unknownPlatform'
  | 'herdrInstall.err.unsupportedPlatform'
  | 'herdrInstall.err.existingBinary'
  | 'herdrInstall.err.homeReadonly'
  | 'herdrInstall.err.targetInvalid'
  | 'herdrInstall.err.noSpace'
  | 'herdrInstall.err.checksumMismatch'
  | 'herdrInstall.err.versionCheckFailed'
  | 'herdrInstall.err.placeFailed'
  | 'herdrInstall.err.disconnected'
  | 'herdrInstall.err.authFailed'
  | 'herdrInstall.err.authNotOffered'
  | 'herdrInstall.err.authInteractive'
  | 'herdrInstall.err.inProgress'
  | 'herdrInstall.err.credentialMissing'
  | 'herdrInstall.err.credentialUnreadable'
  | 'herdrInstall.err.targetForbidden'
  | 'herdrInstall.err.jumpFailed'
  | 'herdrInstall.err.sftpUnavailable'
  | 'herdrInstall.err.generic'

export function herdrErrorKey(code?: string): HerdrErrorKey {
  switch (code) {
    case 'sftp_unavailable':
      return 'herdrInstall.err.sftpUnavailable'
    case 'herdr_unavailable':
      return 'herdrInstall.err.unavailable'
    case 'unknown_platform':
      return 'herdrInstall.err.unknownPlatform'
    case 'unsupported_platform':
      return 'herdrInstall.err.unsupportedPlatform'
    case 'existing_binary':
      return 'herdrInstall.err.existingBinary'
    case 'home_readonly':
      return 'herdrInstall.err.homeReadonly'
    case 'target_invalid':
      return 'herdrInstall.err.targetInvalid'
    case 'no_space':
      return 'herdrInstall.err.noSpace'
    case 'checksum_mismatch':
      return 'herdrInstall.err.checksumMismatch'
    case 'version_check_failed':
      return 'herdrInstall.err.versionCheckFailed'
    case 'place_failed':
      return 'herdrInstall.err.placeFailed'
    case 'disconnected':
      return 'herdrInstall.err.disconnected'
    case 'auth_failed':
      return 'herdrInstall.err.authFailed'
    case 'auth_not_offered':
      return 'herdrInstall.err.authNotOffered'
    case 'auth_interactive_required':
      return 'herdrInstall.err.authInteractive'
    case 'install_in_progress':
      return 'herdrInstall.err.inProgress'
    case 'credential_missing':
      return 'herdrInstall.err.credentialMissing'
    case 'credential_unreadable':
      return 'herdrInstall.err.credentialUnreadable'
    case 'target_forbidden':
      return 'herdrInstall.err.targetForbidden'
    case 'jump_failed':
      return 'herdrInstall.err.jumpFailed'
    default:
      return 'herdrInstall.err.generic'
  }
}

export function parseSemverParts(raw?: string): [number, number, number] | null {
  if (!raw) return null
  const m = /\bv?(\d+)\.(\d+)(?:\.(\d+))?/.exec(raw.trim())
  if (!m) return null
  return [Number(m[1]), Number(m[2]), m[3] ? Number(m[3]) : 0]
}

export function isHerdrVersionSupported(raw?: string, min = HERDR_MIN_VERSION): boolean {
  const a = parseSemverParts(raw)
  const b = parseSemverParts(min)
  if (!a || !b) return false
  for (let i = 0; i < 3; i++) {
    if (a[i] !== b[i]) return a[i] > b[i]
  }
  return true
}

export function shouldOfferHerdrInstall(
  caps?: { herdr?: string; herdr_version?: string } | null,
  opts?: { gatewayAvailable?: boolean; diagHerdrInstallStatus?: string } | null,
): boolean {
  if (!caps) return false
  if (opts?.gatewayAvailable === false) return false
  if (opts?.diagHerdrInstallStatus === 'not_configured') return false
  if (caps.herdr === 'missing' || caps.herdr === 'broken') return true
  if (caps.herdr === 'installed' && !!caps.herdr_version && !isHerdrVersionSupported(caps.herdr_version)) return true
  return false
}

// Format a known allowlisted platform label ("Linux · riscv64"), returning ""
// when OS or architecture is missing or "other" so the UI shows a generic
// unsupported-OS message instead of raw remote strings or "other".
export function formatHerdrPlatform(
  status?: Pick<HerdrInstallStatusLike, 'os' | 'arch' | 'machine'> | null,
): string {
  const os = status?.os && status.os !== 'other' ? status.os : ''
  const arch = status?.arch && status.arch !== 'other' ? status.arch : ''
  const machine = status?.machine && status.machine !== 'other' ? status.machine : ''
  if (!os || (!arch && !machine)) return ''
  return `${os} · ${arch || machine}`
}

// Clear temporary password state unconditionally as soon as a POST request is
// dispatched, so network failures or API errors never retain the password in
// component state or the input field.
export async function submitHerdrInstallRequest<T>(opts: {
  password: string
  replace?: boolean
  acceptFingerprint?: string
  verifyFirstUse?: boolean
  keepCorrald?: boolean
  clearPassword: () => void
  post: (body: Record<string, unknown>) => Promise<T>
}): Promise<T> {
  const body: Record<string, unknown> = {}
  if (opts.password) body.password = opts.password
  if (opts.replace) body.replace = true
  if (opts.acceptFingerprint) body.accept_fingerprint = opts.acceptFingerprint
  if (opts.verifyFirstUse) body.verify_first_use = true
  if (opts.keepCorrald !== undefined) body.keep_corrald = opts.keepCorrald
  opts.clearPassword()
  return opts.post(body)
}
