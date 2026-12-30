// Pure logic for Antigravity ACP <-> Terminal-hosted bidirectional conversion
// eligibility and atomic in-place tab migration. Zero runtime React/DOM imports
// so pure-Node tests can verify every branch directly.

import { agyAcpReasonI18nKey, ZERO_SESSION_ID } from './newAgentPolicy'

export interface AgyConvertEligibility {
  visible: boolean
  enabled: boolean
  targetMode?: 'acp' | 'terminal'
  reasonKey?: string
  rawReason?: string
  needsFirstTurn?: boolean
}

export function isAcpSessionLike(
  s?: { persistence?: string } | null,
  bind?: { transport?: 'terminal' | 'acp' } | null,
): boolean {
  return s?.persistence === 'acp' || bind?.transport === 'acp'
}

const COMMITTED_UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

export function isCommittedSessionId(sid?: string | null): boolean {
  const clean = (sid ?? '').trim()
  if (!clean || clean === ZERO_SESSION_ID || clean === '__no_session__') return false
  return COMMITTED_UUID_RE.test(clean)
}

export function evaluateAgyModeConversion(opts: {
  persistence?: string
  bindTransport?: 'terminal' | 'acp'
  agent?: string
  sessionId?: string
  hostAcpAvailable?: boolean
  hostAcpReason?: string
  lost?: boolean
  reconnecting?: boolean
  exited?: boolean
  standaloneExited?: boolean
}): AgyConvertEligibility {
  if (opts.lost || opts.reconnecting || opts.exited || opts.standaloneExited) {
    return { visible: false, enabled: false }
  }
  const inAcp = opts.persistence === 'acp' || opts.bindTransport === 'acp'
  if (inAcp) {
    if (!isCommittedSessionId(opts.sessionId)) {
      return {
        visible: true,
        enabled: false,
        targetMode: 'terminal',
        reasonKey: 'convo.acp.convertNeedsFirstTurn',
        needsFirstTurn: true,
      }
    }
    return {
      visible: true,
      enabled: true,
      targetMode: 'terminal',
    }
  }
  const isAgyProg = Boolean(opts.agent && /^(?:agy|antigravity)/i.test(opts.agent.trim()))
  const isMux = opts.persistence === 'herdr' || opts.persistence === 'tmux'
  if (!isAgyProg || !isMux) {
    return { visible: false, enabled: false }
  }
  const hostReason = (opts.hostAcpReason ?? '').trim()
  if (opts.hostAcpAvailable === false || (opts.hostAcpAvailable === undefined && hostReason !== '')) {
    return {
      visible: true,
      enabled: false,
      targetMode: 'acp',
      reasonKey: agyAcpReasonI18nKey(hostReason),
      rawReason: hostReason || undefined,
    }
  }
  if (!isCommittedSessionId(opts.sessionId)) {
    return {
      visible: true,
      enabled: false,
      targetMode: 'acp',
      reasonKey: 'convo.acp.convertNeedsFirstTurn',
      needsFirstTurn: true,
    }
  }
  return {
    visible: true,
    enabled: true,
    targetMode: 'acp',
  }
}

export interface MigratableTab {
  id: string
  key: string
  s: string
  pane?: string
  pinned?: boolean
  split?: string
}

export interface MigratableGroup<T extends MigratableTab> {
  id: string
  tabs: T[]
  front: string | null
}

export interface MigratableWorkspace<T extends MigratableTab> {
  focusedGroupId: string
  groups: MigratableGroup<T>[]
}

// Atomically migrates any tab referencing `fromKey` (in place, preserving its
// tab ID, tab-bar position, pin state, split-pane slot, and focus) to the new
// `(key, s, pane)` produced by `POST /api/sessions/{id}/agents/convert-mode`.
export function migrateWorkspaceTabInPlace<
  T extends MigratableTab,
  W extends MigratableWorkspace<T>,
>(
  workspace: W,
  fromKey: string,
  target: { key: string; s: string; pane: string },
): { state: W; changed: boolean; migratedTabId: string | null } {
  if (!fromKey || !target.key || fromKey === target.key) {
    let changed = false
    let migratedTabId: string | null = null
    const groups = workspace.groups.map((g) => {
      let gChanged = false
      const tabs = g.tabs.map((tab) => {
        if (tab.key !== fromKey) return tab
        if (tab.s === target.s && (tab.pane ?? '') === target.pane) return tab
        gChanged = true
        changed = true
        if (!migratedTabId) migratedTabId = tab.id
        return { ...tab, s: target.s, pane: target.pane }
      })
      return gChanged ? { ...g, tabs } : g
    })
    return { state: changed ? ({ ...workspace, groups } as W) : workspace, changed, migratedTabId }
  }

  let changed = false
  let migratedTabId: string | null = null
  const groups = workspace.groups.map((g) => {
    const hasFrom = g.tabs.some((tab) => tab.key === fromKey || tab.split === fromKey)
    if (!hasFrom) return g
    const nextTabs: T[] = []
    let nextFront = g.front
    const seenKeys = new Set<string>()
    for (const tab of g.tabs) {
      let nextTab = tab
      if (tab.key === fromKey) {
        nextTab = { ...tab, key: target.key, s: target.s, pane: target.pane }
        if (!migratedTabId) migratedTabId = tab.id
        changed = true
      }
      if (nextTab.split === fromKey) {
        nextTab = { ...nextTab, split: target.key }
        changed = true
      }
      if (seenKeys.has(nextTab.key)) {
        // Avoid duplicate tabs for the same target key inside a single group,
        // keeping the migrated slot's front focus intact.
        if (nextFront === nextTab.id) {
          const kept = nextTabs.find((x) => x.key === nextTab.key)
          if (kept) nextFront = kept.id
        }
        changed = true
        continue
      }
      seenKeys.add(nextTab.key)
      nextTabs.push(nextTab)
    }
    return { ...g, tabs: nextTabs, front: nextFront }
  })

  return {
    state: changed ? ({ ...workspace, groups } as W) : workspace,
    changed,
    migratedTabId,
  }
}
