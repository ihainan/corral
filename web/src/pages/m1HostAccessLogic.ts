// Standalone zero-runtime-import pure logic for M1 Sustainable SSH Identity:
// - 3-dimensional host access state presentation & jump-host downstream impact
// - Password onboarding mode choices (auto_key vs save_password)
// - P0 host-key-changed explicit corrald choice gate
// - Ephemeral /t session exclusion from workbench agent discovery
// - Client operation_id generation for idempotent install-key
import type { Host, SessionInfo } from '../api'

export type PasswordFlowMode = 'auto_key' | 'save_password'

export type HostAccessState =
  | 'ready'
  | 'needs_credential'
  | 'legacy_ask'
  | 'credential_unreadable'
  | 'host_key_unverified'
  | 'jump_unavailable'

export interface HostAccessBadgeModel {
  state: HostAccessState
  needsRepair: boolean
  downstreamCount: number
  repairKind: 'switch_key' | 'reenter_cred' | 'repair_jump' | 'none'
  jumpHostId: number | null
}

export function resolveHostAccessState(h: Pick<Host, 'auth' | 'access_state' | 'access_reason' | 'credential_id' | 'credential_unreadable' | 'host_key_trusted'>): HostAccessState {
  if (h.access_state) return h.access_state
  if (h.auth === 'ask') {
    return h.access_reason ? 'needs_credential' : 'legacy_ask'
  }
  if (h.credential_id == null) return 'needs_credential'
  if (h.credential_unreadable) return 'credential_unreadable'
  if (h.host_key_trusted === false) return 'host_key_unverified'
  return 'ready'
}

export function countDownstreamHosts(hostId: number, hosts: readonly Pick<Host, 'id' | 'jump_host_id'>[]): number {
  const byParent = new Map<number, number[]>()
  for (const h of hosts) {
    if (h.jump_host_id != null) {
      const list = byParent.get(h.jump_host_id) ?? []
      list.push(h.id)
      byParent.set(h.jump_host_id, list)
    }
  }
  const seen = new Set<number>([hostId])
  const queue = [hostId]
  let count = 0
  while (queue.length > 0) {
    const cur = queue.shift()!
    for (const child of byParent.get(cur) ?? []) {
      if (!seen.has(child)) {
        seen.add(child)
        count++
        queue.push(child)
      }
    }
  }
  return count
}

export function computeHostAccessBadge(
  host: Pick<Host, 'id' | 'auth' | 'access_state' | 'access_reason' | 'credential_id' | 'credential_unreadable' | 'host_key_trusted' | 'jump_host_id'>,
  allHosts: readonly Pick<Host, 'id' | 'jump_host_id'>[],
): HostAccessBadgeModel {
  const state = resolveHostAccessState(host)
  const downstreamCount = countDownstreamHosts(host.id, allHosts)
  switch (state) {
    case 'needs_credential':
    case 'legacy_ask':
      return { state, needsRepair: true, downstreamCount, repairKind: 'switch_key', jumpHostId: host.jump_host_id }
    case 'credential_unreadable':
      return { state, needsRepair: true, downstreamCount, repairKind: 'reenter_cred', jumpHostId: host.jump_host_id }
    case 'jump_unavailable':
      return { state, needsRepair: true, downstreamCount, repairKind: 'repair_jump', jumpHostId: host.jump_host_id }
    default:
      return { state, needsRepair: false, downstreamCount, repairKind: 'none', jumpHostId: host.jump_host_id }
  }
}

export function isHostKeyConfirmEnabled(opts: {
  mode: 'first' | 'changed'
  corraldEnabled?: boolean
  keepCorrald?: boolean | null
  busy?: boolean
  confirmDisabled?: boolean
}): boolean {
  if (opts.busy || opts.confirmDisabled) return false
  if (opts.mode === 'changed' && opts.corraldEnabled && opts.keepCorrald === null) return false
  if (opts.mode === 'changed' && opts.corraldEnabled && opts.keepCorrald === undefined) return false
  return true
}

export function isEphemeralSession(s: Pick<SessionInfo, 'host_id' | 'ephemeral'> | null | undefined): boolean {
  return !!s && (s.ephemeral === true || s.host_id === 0)
}

export function filterWorkbenchSessions<T extends Pick<SessionInfo, 'host_id' | 'ephemeral'>>(sessions: readonly T[]): T[] {
  return sessions.filter((s) => !isEphemeralSession(s))
}

export function makeInstallKeyOperationId(): string {
  const g = globalThis as { crypto?: { randomUUID?: () => string; getRandomValues?: (a: Uint8Array) => Uint8Array } }
  if (typeof g.crypto?.randomUUID === 'function') {
    return 'ik_' + g.crypto.randomUUID().replace(/-/g, '')
  }
  const bytes = new Uint8Array(16)
  if (typeof g.crypto?.getRandomValues === 'function') {
    g.crypto.getRandomValues(bytes)
  } else {
    for (let i = 0; i < bytes.length; i++) bytes[i] = Math.floor(Math.random() * 256)
  }
  return 'ik_' + Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
}
