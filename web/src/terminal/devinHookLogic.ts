// Pure, DOM-independent state & view-model helpers for the host-level
// Devin command approval hook toggle (v4 §3 二.6.3, task §1).

export interface DevinHookCapabilities {
  native_id: boolean
  structured_approval: boolean
  delivery_ack: boolean
  execution_result: boolean
  rejection_adoption: boolean
  decision_adoption: boolean
}

export interface DevinHookInfo {
  enabled: boolean
  state: 'off' | 'on' | 'partial' | 'invalid'
  cannot?: string
  parse_error?: string
  file: string
  os_user?: string
  seen: string
  snippet?: string
  corrald_supported: boolean
  bin_path?: string
  devin_version?: string
  version_whitelisted: boolean
  admission_allowed: boolean
  admission_reason?: string
  allow_permitted: boolean
  capabilities?: DevinHookCapabilities
  has_orca_hook?: boolean
  has_other_permission_hooks?: boolean
  circuit_broken?: boolean
  circuit_reason?: string
  circuit_gen?: number
}

export interface DevinHookRowModel {
  isOn: boolean
  canToggleOn: boolean
  canToggleOff: boolean
  canResetBreaker: boolean
  statusKind:
    | 'loading'
    | 'on'
    | 'on_allow_disabled'
    | 'off'
    | 'partial'
    | 'invalid_config'
    | 'circuit_broken'
    | 'version_unsupported'
    | 'capability_degraded'
    | 'corrald_required'
    | 'cannot'
}

export function deriveDevinHookRowModel(info: DevinHookInfo | null): DevinHookRowModel {
  if (!info) {
    return {
      isOn: false,
      canToggleOn: false,
      canToggleOff: false,
      canResetBreaker: false,
      statusKind: 'loading',
    }
  }
  const isOn = info.enabled && info.state === 'on'
  if (info.cannot === 'invalid' || info.state === 'invalid') {
    return {
      isOn: false,
      canToggleOn: false,
      canToggleOff: false,
      canResetBreaker: !!info.circuit_broken,
      statusKind: 'invalid_config',
    }
  }
  if (info.cannot) {
    return {
      isOn,
      canToggleOn: false,
      canToggleOff: false,
      canResetBreaker: !!info.circuit_broken,
      statusKind: 'cannot',
    }
  }
  if (info.circuit_broken) {
    return {
      isOn,
      canToggleOn: false,
      canToggleOff: info.state === 'on' || info.state === 'partial' || info.enabled,
      canResetBreaker: true,
      statusKind: 'circuit_broken',
    }
  }
  if (!info.corrald_supported && !isOn) {
    return {
      isOn: false,
      canToggleOn: false,
      canToggleOff: info.state === 'on' || info.state === 'partial',
      canResetBreaker: false,
      statusKind: 'corrald_required',
    }
  }
  if (isOn) {
    if (info.admission_reason === 'version_not_whitelisted' || info.admission_reason === 'version_unknown') {
      return {
        isOn: true,
        canToggleOn: false,
        canToggleOff: true,
        canResetBreaker: false,
        statusKind: 'version_unsupported',
      }
    }
    if (info.admission_reason === 'capability_degraded') {
      return {
        isOn: true,
        canToggleOn: false,
        canToggleOff: true,
        canResetBreaker: false,
        statusKind: 'capability_degraded',
      }
    }
    if (info.has_other_permission_hooks || !info.allow_permitted) {
      return {
        isOn: true,
        canToggleOn: false,
        canToggleOff: true,
        canResetBreaker: false,
        statusKind: 'on_allow_disabled',
      }
    }
    return {
      isOn: true,
      canToggleOn: false,
      canToggleOff: true,
      canResetBreaker: false,
      statusKind: 'on',
    }
  }
  if (info.state === 'partial') {
    return {
      isOn: false,
      canToggleOn: info.corrald_supported,
      canToggleOff: true,
      canResetBreaker: false,
      statusKind: 'partial',
    }
  }
  return {
    isOn: false,
    canToggleOn: info.corrald_supported,
    canToggleOff: false,
    canResetBreaker: false,
    statusKind: 'off',
  }
}
