// Model A Desktop PWA Multi-Window Independent Workspace regression suite:
// 1. All 5 Web Locks boot modes:
//    - Case 1: Explicit new window (?new_win=1 empty without 'last' fallback + ?s=... deep link + URL param stripping)
//    - Case 2: F5 reload (re-acquires Web Lock including 50ms retry + restores full workspace & draft tabs)
//    - Case 3: Browser Duplicate Tab (live lock contention -> forks fresh winId + clones workspace + strips activeIntentId/pendingReqKey/launchRecovery)
//    - Case 4: Fresh window while Window 1 is live (heldCount > 0 -> clean empty workspace, does NOT resurrect older closed window)
//    - Case 5: Cold restart (heldCount === 0 -> restores MRU saved window by lastFocusedAt, one-time legacy corral.agentTabs migration, 8-inactive-window MRU pruning)
//    - Logout / stale accountGen guard & BFCache pagehide/pageshow lock release/re-acquire
// 2. Move to New Window ACK handshake (BroadcastChannel + localStorage fallback):
//    - Closes source tab ONLY on valid matching (uid, xferId, tabKey, targetWinId !== sourceWinId) ACK
//    - Retains source tab on timeout / blocked popup / mismatched UID / same winId / mismatched tabKey / repurposed tabId
// 3. Smart Service Worker notification click routing (sw.js + notifyopen.ts):
//    - Ranks /agents windows: rank 3 (visible pane) > rank 2 (background tab) > rank 1 (ready /agents) > rank 0 (modal/login)
//    - Tie-breaks by clients.matchAll() order; preserves onlyAnswerErr and 220ms probe timeout fallback
// 4. Per-window sidebar auto-fold isolation (<1280px split auto-fold writes ONLY sessionStorage, never global localStorage)
// 5. Atomic cross-window chime deduplication via navigator.locks('corral:chime')

import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import vm from 'node:vm'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const transpile = (src) =>
  ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
const toDataUrl = (js) => `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`

function makeMockStorage(initial = {}) {
  const map = new Map(Object.entries(initial))
  return {
    _map: map,
    get length() {
      return map.size
    },
    key(i) {
      return [...map.keys()][i] ?? null
    },
    getItem(k) {
      return map.has(k) ? map.get(k) : null
    },
    setItem(k, v) {
      map.set(k, String(v))
    },
    removeItem(k) {
      map.delete(k)
    },
    clear() {
      map.clear()
    },
  }
}

// Simulated shared browser Web Locks manager across multiple windows.
function createMockLocks() {
  const held = new Map() // name -> { release }
  const waiters = new Map() // name -> Array<() => void>
  const requestCounts = new Map()

  const releaseName = (name) => {
    held.delete(name)
    const q = waiters.get(name)
    if (q && q.length > 0) {
      const next = q.shift()
      next()
    }
  }

  return {
    held,
    requestCounts,
    async request(name, optsOrCb, maybeCb) {
      requestCounts.set(name, (requestCounts.get(name) ?? 0) + 1)
      const opts = typeof optsOrCb === 'function' ? {} : (optsOrCb ?? {})
      const cb = typeof optsOrCb === 'function' ? optsOrCb : maybeCb
      if (opts.ifAvailable && held.has(name)) {
        return await cb(null)
      }
      if (held.has(name)) {
        await new Promise((resolve) => {
          if (!waiters.has(name)) waiters.set(name, [])
          waiters.get(name).push(resolve)
        })
      }
      held.set(name, { name, mode: 'exclusive' })
      try {
        return await cb({ name, mode: 'exclusive' })
      } finally {
        releaseName(name)
      }
    },
    async query() {
      return {
        held: [...held.values()],
        pending: [],
      }
    },
  }
}

// Simulated BroadcastChannel hub shared across windows in one origin.
function createMockBroadcastHub() {
  const channels = new Map() // name -> Set<instance>
  class MockBroadcastChannel {
    constructor(name) {
      this.name = name
      this.onmessage = null
      this.closed = false
      if (!channels.has(name)) channels.set(name, new Set())
      channels.get(name).add(this)
    }
    postMessage(data) {
      if (this.closed) return
      for (const peer of [...(channels.get(this.name) ?? [])]) {
        if (peer === this || peer.closed) continue
        peer.onmessage?.({ data })
      }
    }
    close() {
      this.closed = true
      channels.get(this.name)?.delete(this)
    }
  }
  return { MockBroadcastChannel, channels }
}

// Load real storage.ts, agentTabPolicy.ts, draftTabPolicy.ts, and agentWindow.ts
// with controllable authGen / onAuthChange stubs.
let currentAuthGen = 1
const authListeners = new Set()
globalThis.__mwAuth = {
  authGen: () => currentAuthGen,
  onAuthChange: (fn) => {
    authListeners.add(fn)
    return () => authListeners.delete(fn)
  },
  bump() {
    currentAuthGen++
    for (const fn of [...authListeners]) fn()
  },
}

const ls = makeMockStorage()
let ss = makeMockStorage()
let mockLocks = createMockLocks()
const bcHub = createMockBroadcastHub()
const winListeners = new Map()
let curLocation = {
  origin: 'https://corral.local',
  pathname: '/agents',
  search: '',
  hash: '',
  get href() {
    return this.origin + this.pathname + this.search + this.hash
  },
}
const historyCalls = []

globalThis.localStorage = ls
globalThis.sessionStorage = ss
globalThis.location = curLocation
globalThis.history = {
  state: null,
  replaceState(_st, _title, url) {
    historyCalls.push(url)
    const u = new URL(url, curLocation.origin)
    curLocation.pathname = u.pathname
    curLocation.search = u.search
    curLocation.hash = u.hash
  },
}
globalThis.window = {
  get localStorage() {
    return ls
  },
  get sessionStorage() {
    return ss
  },
  BroadcastChannel: bcHub.MockBroadcastChannel,
  addEventListener(type, fn) {
    if (!winListeners.has(type)) winListeners.set(type, new Set())
    winListeners.get(type).add(fn)
  },
  removeEventListener(type, fn) {
    winListeners.get(type)?.delete(fn)
  },
  dispatchEvent(ev) {
    for (const fn of [...(winListeners.get(ev.type) ?? [])]) fn(ev)
    return true
  },
}
Object.defineProperty(globalThis, 'navigator', {
  configurable: true,
  get: () => ({ locks: mockLocks }),
})

const storageUrl = toDataUrl(transpile(readSrc('../src/storage.ts')))
const policyUrl = toDataUrl(transpile(readSrc('../src/terminal/agentTabPolicy.ts')))
const draftUrl = toDataUrl(transpile(readSrc('../src/terminal/draftTabPolicy.ts')))
const apiStubUrl = toDataUrl(
  `export const authGen = () => globalThis.__mwAuth.authGen();\nexport const onAuthChange = (fn) => globalThis.__mwAuth.onAuthChange(fn);\n`,
)

const agentWindowSrc = readSrc('../src/terminal/agentWindow.ts')
  .replace(/from\s+['"]\.\.\/api['"]/, `from '${apiStubUrl}'`)
  .replace(/from\s+['"]\.\.\/storage['"]/, `from '${storageUrl}'`)
  .replace(/from\s+['"]\.\/agentTabPolicy['"]/, `from '${policyUrl}'`)
  .replace(/from\s+['"]\.\/draftTabPolicy['"]/, `from '${draftUrl}'`)

const storageMod = await import(storageUrl)
const policyMod = await import(policyUrl)
const winMod = await import(toDataUrl(transpile(agentWindowSrc)))

const UID = 42
storageMod.setStorageUser(UID)

const makeWs = (tabs, focusedGroupId = 'g1') => ({
  groups: [{ id: 'g1', tabs, front: tabs[0]?.id ?? null }],
  focusedGroupId,
  direction: 'row',
  ratioRow: 50,
  ratioCol: 50,
})

// ============================================================================
// 1. Case 1: Explicit New Window (?new_win=1 empty & with target + URL stripping)
// ============================================================================
{
  ls.clear()
  ss = makeMockStorage()
  mockLocks = createMockLocks()
  historyCalls.length = 0
  winMod.releaseAgentWindowOwnership()

  // Seed legacy 'last' pick and an existing saved window to prove ?new_win=1 ignores BOTH.
  storageMod.local.set('corral.agentsPick', JSON.stringify({ s: 'old-sess', key: '1||old' }))
  curLocation.pathname = '/agents'
  curLocation.search = '?new_win=1'
  curLocation.hash = ''

  const boot = await winMod.ensureAgentWindowOwnership(UID, currentAuthGen)
  assert.ok(boot)
  assert.equal(boot.bootMode, 'new')
  assert.equal(boot.suppressLastPickFallback, true, 'empty ?new_win=1 must suppress corral.agentsPick last fallback')
  assert.equal(boot.ever, true)
  assert.equal(policyMod.flattenWorkspaceTabs(boot.workspace).length, 0, 'empty ?new_win=1 starts with zero tabs')
  assert.equal(curLocation.search, '', '?new_win=1 must be stripped from URL via history.replaceState')
  assert.equal(mockLocks.held.has(`corral:win:${UID}:${boot.winId}`), true, 'new window holds its own Web Lock')

  // Case 1b: ?s=s1&pane=p1&new_win=1&win_xfer=xf99 strips new_win & win_xfer while keeping ?s=s1&pane=p1.
  winMod.releaseAgentWindowOwnership()
  ss = makeMockStorage()
  curLocation.search = '?s=s1&pane=p1&new_win=1&win_xfer=xf99'
  const bootTarget = await winMod.ensureAgentWindowOwnership(UID, currentAuthGen)
  assert.ok(bootTarget)
  assert.equal(bootTarget.bootMode, 'new')
  assert.equal(bootTarget.pendingXferId, 'xf99')
  assert.equal(curLocation.search, '?s=s1&pane=p1', 'only new_win and win_xfer are stripped; target deep link stays')
  assert.notEqual(bootTarget.winId, boot.winId)
  winMod.releaseAgentWindowOwnership()
  console.log('PASS 1: Case 1 (Explicit New Window ?new_win=1 + URL stripping)')
}

// ============================================================================
// 2. Case 2: F5 Reload (re-acquires lock including 50ms retry + restores draft form)
// ============================================================================
{
  ls.clear()
  ss = makeMockStorage()
  mockLocks = createMockLocks()
  curLocation.search = ''
  winMod.releaseAgentWindowOwnership()

  const wsWithDraft = makeWs([
    { id: 't1', key: '1||p1', s: 's1', pane: 'p1', title: 'Agent 1' },
    { id: 't2', key: 'draft:d1', s: '' },
  ])
  const draftTabs = {
    'draft:d1': {
      tabMode: 'resume',
      cwd: '/srv/app',
      hostId: 3,
      sessionId: 'sess-3',
      newSessionName: 'work-new',
      userPickedSession: true,
      inSessionTargetIds: ['sess-tmux-1'],
      program: 'agy',
      model: 'opus',
      customModel: 'custom-opus',
      effort: 'high',
      mode: 'auto',
      worktree: true,
      worktreeBranch: 'feat/wt',
      agySandbox: true,
      label: 'My Draft',
      promptText: 'Draft prompt kept across F5',
      historyHostScope: 'all',
      // R1 P1-5: Same-window F5 reload MUST preserve launch-intent recovery fields!
      activeIntentId: 'intent-reload-1',
      pendingReqKey: 'req-reload-1',
      pendingReqSig: 'sig-reload-1',
      launchRecovery: {
        lockResend: true,
        canAutoRetry: false,
        showReconcilingBanner: true,
        bannerKey: 'newAgent.intentReconcilingPrompt',
      },
    },
  }
  storageMod.session.set('corral.agentWinId', 'w-reload-1')
  storageMod.session.set(
    'corral.agentWindow',
    JSON.stringify({
      v: 1,
      user: UID,
      winId: 'w-reload-1',
      workspace: policyMod.serializeWorkspace(UID, wsWithDraft),
      draftTabs,
    }),
  )

  // Simulate previous page unload releasing the lock 20ms into reload (tests the 50ms retry!).
  const lockKey = `corral:win:${UID}:w-reload-1`
  mockLocks.held.set(lockKey, { name: lockKey, mode: 'exclusive' })
  setTimeout(() => mockLocks.held.delete(lockKey), 20)

  const reloaded = await winMod.ensureAgentWindowOwnership(UID, currentAuthGen)
  assert.ok(reloaded)
  assert.equal(reloaded.bootMode, 'reload')
  assert.equal(reloaded.winId, 'w-reload-1', 'F5 reload keeps same winId after 50ms retry')
  assert.deepEqual(
    policyMod.flattenWorkspaceTabs(reloaded.workspace).map((t) => t.key),
    ['1||p1', 'draft:d1'],
    'F5 reload preserves both regular and draft tabs',
  )
  const reloadedSnap = winMod.draftFormToSnapshot(reloaded.draftTabs['draft:d1'], { forDuplicate: false })
  assert.equal(reloadedSnap.dir, '/srv/app')
  assert.equal(reloadedSnap.first, 'Draft prompt kept across F5')
  assert.equal(reloadedSnap.tabMode, 'resume')
  assert.equal(reloadedSnap.newSessionName, 'work-new')
  assert.equal(reloadedSnap.userPickedSession, true)
  assert.deepEqual(reloadedSnap.inSessionTargetIds, ['sess-tmux-1'], 'R2 P1-3: F5 reload must preserve inSessionTargetIds')
  // Round-trip via snapshotToDraftForm -> draftFormToSnapshot also preserves inSessionTargetIds.
  assert.deepEqual(
    winMod.draftFormToSnapshot(winMod.snapshotToDraftForm(reloadedSnap)).inSessionTargetIds,
    ['sess-tmux-1'],
    'R2 P1-3: snapshotToDraftForm preserves inSessionTargetIds',
  )
  assert.equal(reloadedSnap.customModel, 'custom-opus')
  assert.equal(reloadedSnap.label, 'My Draft')
  assert.equal(reloadedSnap.historyHostScope, 'all')
  assert.equal(reloadedSnap.worktree, true, 'R1 P1-1: F5 reload must preserve worktree isolation flag')
  assert.equal(reloadedSnap.worktreeBranch, 'feat/wt', 'R1 P1-1: F5 reload must preserve worktreeBranch')
  assert.equal(reloadedSnap.agySandbox, true, 'R1 P1-1: F5 reload must preserve agySandbox flag')
  assert.equal(reloadedSnap.permissionMode, 'auto', 'R1 P1-1: F5 reload preserves permissionMode together with isolation flags')
  assert.equal(reloadedSnap.activeIntentId, 'intent-reload-1', 'R1 P1-5: F5 reload must preserve activeIntentId')
  assert.equal(reloadedSnap.pendingReqKey, 'req-reload-1', 'R1 P1-5: F5 reload must preserve pendingReqKey')
  assert.equal(reloadedSnap.pendingReqSig, 'sig-reload-1', 'R1 P1-5: F5 reload must preserve pendingReqSig')
  assert.equal(reloadedSnap.launchRecovery?.lockResend, true, 'R1 P1-5: F5 reload must preserve launchRecovery')
  assert.equal(reloadedSnap.launchRecovery?.bannerKey, 'newAgent.intentReconcilingPrompt')

  // Durable localStorage key strips draft tabs while keeping durable tabs.
  const localSaved = winMod.readLocalWindow(UID, 'w-reload-1')
  assert.ok(localSaved)
  assert.deepEqual(
    policyMod.flattenWorkspaceTabs(localSaved.state).map((t) => t.key),
    ['1||p1'],
    'localStorage window payload strips ephemeral draft tabs',
  )
  winMod.releaseAgentWindowOwnership()
  console.log('PASS 2: Case 2 (F5 Reload with 50ms lock retry + draft form preservation)')
}

// ============================================================================
// 3. Case 3: Browser Duplicate Tab (live lock held -> forks winId + strips locks)
// ============================================================================
{
  ls.clear()
  ss = makeMockStorage()
  mockLocks = createMockLocks()
  curLocation.search = ''
  winMod.releaseAgentWindowOwnership()

  // Window 1 actively holds corral:win:42:w-live-1.
  const lockKey = `corral:win:${UID}:w-live-1`
  mockLocks.held.set(lockKey, { name: lockKey, mode: 'exclusive' })

  // Duplicated browser tab inherits Window 1's sessionStorage snapshot.
  const ws = makeWs([
    { id: 't1', key: '1||p1', s: 's1', pane: 'p1' },
    { id: 'td', key: 'draft:d2', s: '' },
  ])
  storageMod.session.set('corral.agentWinId', 'w-live-1')
  storageMod.session.set(
    'corral.agentWindow',
    JSON.stringify({
      v: 1,
      user: UID,
      winId: 'w-live-1',
      workspace: policyMod.serializeWorkspace(UID, ws),
      draftTabs: {
        'draft:d2': {
          cwd: '/work/proj',
          hostId: 5,
          sessionId: 's5',
          program: 'agy',
          model: 'neon',
          effort: 'high',
          mode: 'auto',
          worktree: true,
          worktreeBranch: 'feat/dup',
          agySandbox: true,
          promptText: 'Continue audit',
          activeIntentId: 'in-flight-intent-1',
          pendingReqKey: 'req-key-1',
          pendingReqSig: 'sig-1',
          launchRecovery: {
            lockResend: true,
            canAutoRetry: false,
            showReconcilingBanner: true,
            bannerKey: 'newAgent.intentChecking',
          },
        },
      },
    }),
  )

  const dup = await winMod.ensureAgentWindowOwnership(UID, currentAuthGen)
  assert.ok(dup)
  assert.equal(dup.bootMode, 'duplicate')
  assert.notEqual(dup.winId, 'w-live-1', 'Duplicate Tab must mint a distinct winId')
  assert.equal(mockLocks.held.has(`corral:win:${UID}:${dup.winId}`), true, 'Duplicate Tab holds its own Web Lock')
  assert.equal(mockLocks.held.has(lockKey), true, 'Window 1 lock stays intact')
  assert.deepEqual(
    policyMod.flattenWorkspaceTabs(dup.workspace).map((t) => t.key),
    ['1||p1', 'draft:d2'],
    'Duplicate Tab clones tabs from Window 1',
  )
  assert.equal('activeIntentId' in dup.draftTabs['draft:d2'], false, 'Duplicate Tab strips activeIntentId in sessionStorage')
  assert.equal('pendingReqKey' in dup.draftTabs['draft:d2'], false, 'Duplicate Tab strips pendingReqKey in sessionStorage')
  assert.equal('launchRecovery' in dup.draftTabs['draft:d2'], false, 'Duplicate Tab strips launchRecovery in sessionStorage')
  assert.equal(dup.draftTabs['draft:d2'].mode, 'default', 'R1 P1-5: Duplicate Tab resets elevated permissionMode to safe default')
  const clonedDraft = winMod.draftFormToSnapshot(dup.draftTabs['draft:d2'], { forDuplicate: true })
  assert.equal(clonedDraft.dir, '/work/proj')
  assert.equal(clonedDraft.hostId, 5)
  assert.equal(clonedDraft.kind, 'agy')
  assert.equal(clonedDraft.worktree, true, 'Duplicate Tab preserves worktree isolation flag')
  assert.equal(clonedDraft.worktreeBranch, 'feat/dup')
  assert.equal(clonedDraft.agySandbox, true, 'Duplicate Tab preserves agySandbox isolation flag')
  assert.equal(clonedDraft.permissionMode, 'default', 'Duplicate Tab must reset permissionMode to safe default')
  assert.equal(clonedDraft.first, 'Continue audit')
  assert.equal(clonedDraft.activeIntentId, undefined, 'Duplicate Tab must NEVER copy activeIntentId')
  assert.equal(clonedDraft.pendingReqKey, undefined, 'Duplicate Tab must NEVER copy pendingReqKey')
  assert.equal(clonedDraft.pendingReqSig, undefined, 'Duplicate Tab must NEVER copy pendingReqSig')
  assert.equal(clonedDraft.launchRecovery, null, 'Duplicate Tab must NEVER copy launchRecovery')

  // R2 P1-1: After Duplicate Tab boots (stripping inherited intent), a BRAND-NEW launch
  // started inside the duplicated window must survive remount (readCurrentWindowWorkspace -> draftFormToSnapshot)!
  winMod.writeCurrentWindowDraftTabs(UID, dup.workspace, {
    'draft:d2': {
      ...dup.draftTabs['draft:d2'],
      activeIntentId: 'new-dup-intent-2',
      pendingReqKey: 'new-dup-req-2',
      launchRecovery: {
        lockResend: true,
        canAutoRetry: false,
        showReconcilingBanner: true,
        bannerKey: 'newAgent.intentChecking',
      },
    },
  })
  const remountRead = winMod.readCurrentWindowWorkspace(UID)
  assert.ok(remountRead)
  const remountSnap = winMod.draftFormToSnapshot(remountRead.draftTabs['draft:d2'])
  assert.equal(remountSnap.activeIntentId, 'new-dup-intent-2', 'R2 P1-1: new launch intent in duplicated window survives AgentsChat remount')
  assert.equal(remountSnap.pendingReqKey, 'new-dup-req-2', 'R2 P1-1: new pendingReqKey in duplicated window survives AgentsChat remount')
  assert.equal(remountSnap.launchRecovery?.lockResend, true, 'R2 P1-1: new launchRecovery in duplicated window survives AgentsChat remount')
  const agentsChatSrcCheck = readSrc('../src/pages/AgentsChat.tsx')
  assert.equal(agentsChatSrcCheck.includes('forDuplicate'), false, 'R2 P1-1: AgentsChat must not re-apply forDuplicate on every mount')

  winMod.releaseAgentWindowOwnership()
  console.log('PASS 3: Case 3 (Browser Duplicate Tab forks winId & strips in-flight launch locks)')
}

// ============================================================================
// 4. Case 4: Fresh window while Window 1 is live (heldCount > 0 -> clean window)
// ============================================================================
{
  ls.clear()
  ss = makeMockStorage()
  mockLocks = createMockLocks()
  curLocation.search = ''
  winMod.releaseAgentWindowOwnership()

  // Historical closed Window B exists in localStorage, while Window A is currently live.
  storageMod.local.set(
    'corral.agentWindows',
    JSON.stringify({
      v: 1,
      order: [
        { id: 'w-live-A', lastFocusedAt: 2000, updatedAt: 2000 },
        { id: 'w-closed-B', lastFocusedAt: 1500, updatedAt: 1500 },
      ],
    }),
  )
  storageMod.local.set(
    'corral.agentWindow.w-closed-B',
    JSON.stringify({
      v: 1,
      user: UID,
      winId: 'w-closed-B',
      workspace: policyMod.serializeWorkspace(UID, makeWs([{ id: 'tb', key: '1||oldB', s: 'sB' }])),
      savedAt: 1500,
    }),
  )
  mockLocks.held.set(`corral:win:${UID}:w-live-A`, { name: `corral:win:${UID}:w-live-A`, mode: 'exclusive' })

  const fresh = await winMod.ensureAgentWindowOwnership(UID, currentAuthGen)
  assert.ok(fresh)
  assert.equal(fresh.bootMode, 'fresh-alongside')
  assert.equal(fresh.suppressLastPickFallback, true)
  assert.notEqual(fresh.winId, 'w-closed-B', 'must NOT resurrect older closed Window B while Window A is live')
  assert.equal(policyMod.flattenWorkspaceTabs(fresh.workspace).length, 0, 'fresh window alongside live window starts clean')

  winMod.releaseAgentWindowOwnership()
  console.log('PASS 4: Case 4 (Fresh window alongside live Window 1 starts clean, never resurrects closed window)')
}

// ============================================================================
// 5. Case 5: Cold restart (MRU restore + legacy migration + 8-inactive pruning + focus MRU)
// ============================================================================
{
  ls.clear()
  ss = makeMockStorage()
  mockLocks = createMockLocks()
  curLocation.search = ''
  winMod.releaseAgentWindowOwnership()

  // 5a. Cold restart adopts highest lastFocusedAt window.
  storageMod.local.set(
    'corral.agentWindows',
    JSON.stringify({
      v: 1,
      order: [
        { id: 'w-older', lastFocusedAt: 1000, updatedAt: 5000 }, // background-saved later, focused earlier!
        { id: 'w-mru', lastFocusedAt: 3000, updatedAt: 3000 },
      ],
    }),
  )
  storageMod.local.set(
    'corral.agentWindow.w-older',
    JSON.stringify({
      v: 1,
      user: UID,
      winId: 'w-older',
      workspace: policyMod.serializeWorkspace(UID, makeWs([{ id: 't1', key: '1||older', s: 's1' }])),
      savedAt: 5000,
    }),
  )
  storageMod.local.set(
    'corral.agentWindow.w-mru',
    JSON.stringify({
      v: 1,
      user: UID,
      winId: 'w-mru',
      workspace: policyMod.serializeWorkspace(UID, makeWs([{ id: 't2', key: '1||mru', s: 's2' }])),
      savedAt: 3000,
    }),
  )

  const cold = await winMod.ensureAgentWindowOwnership(UID, currentAuthGen)
  assert.ok(cold)
  assert.equal(cold.bootMode, 'cold-restore')
  assert.equal(cold.winId, 'w-mru', 'cold restart adopts MRU window by lastFocusedAt, not background updatedAt')
  assert.deepEqual(policyMod.flattenWorkspaceTabs(cold.workspace).map((t) => t.key), ['1||mru'])

  // Background save must NOT overwrite lastFocusedAt on w-older when saving.
  const beforeReg = winMod.readWindowRegistry()
  const focusBefore = beforeReg.order.find((e) => e.id === 'w-mru').lastFocusedAt
  await winMod.updateWindowRegistry(UID, 'w-mru', { touchFocus: false, now: focusBefore + 9999 })
  const afterReg = winMod.readWindowRegistry()
  assert.equal(
    afterReg.order.find((e) => e.id === 'w-mru').lastFocusedAt,
    focusBefore,
    'background save must NOT bump lastFocusedAt',
  )
  winMod.releaseAgentWindowOwnership()

  // 5b. One-time migration from legacy corral.agentTabs v2 (deletes legacy key on migrate)
  //     + R1 P1-4: empty-boot savedWinId migrates planted legacy key, while an active window
  //       with valid sessionWin is NEVER overwritten on F5 reload if a legacy tab writes corral.agentTabs!
  ls.clear()
  ss = makeMockStorage()
  mockLocks = createMockLocks()
  storageMod.local.set(
    'corral.agentTabs',
    JSON.stringify(policyMod.serializeWorkspace(UID, makeWs([{ id: 'tL', key: '1||legacy', s: 'sL' }]))),
  )
  const mig = await winMod.ensureAgentWindowOwnership(UID, currentAuthGen)
  assert.ok(mig)
  assert.equal(mig.bootMode, 'cold-migrate')
  assert.deepEqual(policyMod.flattenWorkspaceTabs(mig.workspace).map((t) => t.key), ['1||legacy'])
  assert.equal(storageMod.local.get('corral.agentTabs'), null, 'legacy corral.agentTabs must be deleted after migration')
  assert.ok(winMod.readLocalWindow(UID, mig.winId), 'migrated workspace written to corral.agentWindow.<winId>')
  assert.equal(winMod.readWindowRegistry().order[0]?.id, mig.winId)

  // R1 P1-4a: Active window already has valid sessionWin tabs + drafts -> legacy corral.agentTabs
  // written by an un-upgraded tab MUST NOT overwrite sessionWin on F5 reload!
  winMod.writeCurrentWindowWorkspace(
    UID,
    makeWs([
      { id: 'tOwn', key: '1||own-tab', s: 'sOwn' },
      { id: 'tDraft', key: 'draft:own', s: '' },
    ]),
    { 'draft:own': { cwd: '/own/repo', promptText: 'keep me' } },
  )
  winMod.releaseAgentWindowOwnership()
  await Promise.resolve()
  await Promise.resolve()
  storageMod.local.set(
    'corral.agentTabs',
    JSON.stringify(policyMod.serializeWorkspace(UID, makeWs([{ id: 'tStale', key: '1||stale-legacy', s: 'sStale' }]))),
  )
  const keptOnReload = await winMod.ensureAgentWindowOwnership(UID, currentAuthGen)
  assert.ok(keptOnReload)
  assert.equal(keptOnReload.bootMode, 'reload', 'R1 P1-4: valid sessionWin takes precedence over legacy corral.agentTabs')
  assert.equal(keptOnReload.winId, mig.winId)
  assert.deepEqual(
    policyMod.flattenWorkspaceTabs(keptOnReload.workspace).map((t) => t.key),
    ['1||own-tab', 'draft:own'],
    'R1 P1-4: active window tabs & draft tabs must NOT be clobbered by legacy corral.agentTabs',
  )
  assert.equal(keptOnReload.draftTabs['draft:own']?.promptText, 'keep me')
  winMod.releaseAgentWindowOwnership()
  await Promise.resolve()
  await Promise.resolve()

  // R1 P1-4b: Empty-boot savedWinId (no sessionWin and no localWindow yet, as in mobile/fixture seed)
  // migrates planted corral.agentTabs cleanly and deletes the legacy key.
  ls.clear()
  ss = makeMockStorage()
  mockLocks = createMockLocks()
  const emptyBoot = await winMod.ensureAgentWindowOwnership(UID, currentAuthGen)
  assert.ok(emptyBoot)
  assert.equal(emptyBoot.ever, false)
  assert.equal(emptyBoot.workspace, null)
  winMod.releaseAgentWindowOwnership()
  await Promise.resolve()
  await Promise.resolve()
  storageMod.local.set(
    'corral.agentTabs',
    JSON.stringify(policyMod.serializeWorkspace(UID, makeWs([{ id: 'tFix', key: '1||fixture', s: 'sFix' }]))),
  )
  const migEmpty = await winMod.ensureAgentWindowOwnership(UID, currentAuthGen)
  assert.ok(migEmpty)
  assert.equal(migEmpty.bootMode, 'cold-migrate')
  assert.equal(migEmpty.winId, emptyBoot.winId, 'empty-boot savedWinId adopts migrated legacy fixture workspace')
  assert.deepEqual(policyMod.flattenWorkspaceTabs(migEmpty.workspace).map((t) => t.key), ['1||fixture'])
  assert.equal(storageMod.local.get('corral.agentTabs'), null, 'legacy corral.agentTabs deleted after empty-boot migration')
  winMod.releaseAgentWindowOwnership()
  await Promise.resolve()
  await Promise.resolve()

  // 5c. MRU pruning: keep ALL active windows + at most 8 inactive historical windows, deleting pruned keys.
  ls.clear()
  ss = makeMockStorage()
  mockLocks = createMockLocks()
  const seedOrder = []
  // 2 active windows + 10 inactive windows (oldest 2 inactive should be pruned!).
  for (let i = 1; i <= 12; i++) {
    const id = `w-${i}`
    const ts = i * 100
    seedOrder.push({ id, lastFocusedAt: ts, updatedAt: ts })
    storageMod.local.set(
      `corral.agentWindow.${id}`,
      JSON.stringify({ v: 1, user: UID, winId: id, workspace: policyMod.serializeWorkspace(UID, makeWs([])), savedAt: ts }),
    )
  }
  storageMod.local.set('corral.agentWindows', JSON.stringify({ v: 1, order: seedOrder }))
  // Mark w-1 and w-2 (the oldest!) as LIVE active windows -> must be kept even though oldest!
  mockLocks.held.set(`corral:win:${UID}:w-1`, { name: `corral:win:${UID}:w-1`, mode: 'exclusive' })
  mockLocks.held.set(`corral:win:${UID}:w-2`, { name: `corral:win:${UID}:w-2`, mode: 'exclusive' })

  // Touch w-12 (also active during updateWindowRegistry call) -> remaining 9 inactive are w-11..w-3 -> w-3 must be pruned!
  await winMod.updateWindowRegistry(UID, 'w-12', { touchFocus: true, now: 9999 })
  const prunedReg = winMod.readWindowRegistry()
  const keptIds = new Set(prunedReg.order.map((e) => e.id))
  assert.equal(keptIds.has('w-1'), true, 'active window w-1 must never be pruned')
  assert.equal(keptIds.has('w-2'), true, 'active window w-2 must never be pruned')
  assert.equal(keptIds.has('w-12'), true, 'current active window w-12 kept')
  assert.equal(keptIds.has('w-4'), true, '8th most recent inactive window w-4 kept')
  assert.equal(keptIds.has('w-3'), false, '9th inactive window w-3 pruned from registry')
  assert.equal(storageMod.local.get('corral.agentWindow.w-3'), null, 'pruned inactive window key deleted from localStorage')
  assert.ok(storageMod.local.get('corral.agentWindow.w-4'), 'retained inactive window key stays in localStorage')
  assert.equal(prunedReg.order.length, 11, '3 active + 8 inactive = 11 retained entries')

  // 5d. Stale accountGen guard after logout: writing after authGen bump is refused!
  ls.clear()
  ss = makeMockStorage()
  mockLocks = createMockLocks()
  const activeBoot = await winMod.ensureAgentWindowOwnership(UID, currentAuthGen)
  assert.ok(activeBoot)
  globalThis.__mwAuth.bump() // simulates logout / account switch
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(winMod.isAgentWindowReady(UID), false, 'ownership released immediately on authChange')
  assert.equal(mockLocks.held.size, 0, 'Web Lock released on logout')

  // 5e. BFCache pagehide(persisted=true) releases lock & blocks writes until pageshow(persisted=true) re-acquires;
  //     R1 P1-3: if another window took the old winId while in BFCache, pageshow forks nextId AND re-persists
  //     corral.agentWindow & corral.agentWindow.<nextId> so an immediate F5 reload loses zero tabs/drafts!
  const bfBoot = await winMod.ensureAgentWindowOwnership(UID, currentAuthGen)
  assert.ok(bfBoot)
  winMod.writeCurrentWindowWorkspace(
    UID,
    makeWs([
      { id: 'tBf', key: '1||bf-tab', s: 'sBf' },
      { id: 'tBfD', key: 'draft:bf', s: '' },
    ]),
    { 'draft:bf': { cwd: '/bf/repo', promptText: 'bf draft' } },
  )
  assert.equal(mockLocks.held.has(`corral:win:${UID}:${bfBoot.winId}`), true)
  globalThis.window.dispatchEvent({ type: 'pagehide', persisted: true })
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(mockLocks.held.has(`corral:win:${UID}:${bfBoot.winId}`), false, 'BFCache pagehide releases lock')
  assert.equal(winMod.isAgentWindowReady(UID), false, 'writes blocked while in BFCache')
  const wroteDuringBf = winMod.writeCurrentWindowWorkspace(UID, makeWs([{ id: 'tx', key: '1||bf', s: 'sX' }]))
  assert.equal(wroteDuringBf, false, 'cannot write storage before BFCache lock is re-acquired')

  // Simulate Window B cold-restoring bfBoot.winId while Window A is in BFCache!
  const stolenLockName = `corral:win:${UID}:${bfBoot.winId}`
  mockLocks.held.set(stolenLockName, { name: stolenLockName, mode: 'exclusive' })

  globalThis.window.dispatchEvent({ type: 'pageshow', persisted: true })
  await new Promise((r) => setTimeout(r, 20))
  assert.equal(winMod.isAgentWindowReady(UID), true, 'pageshow forks & re-acquires a fresh lock')
  const forkedId = winMod.getCurrentWindowId(UID)
  assert.ok(forkedId && forkedId !== bfBoot.winId, 'R1 P1-3: pageshow conflict forks a distinct winId')
  assert.equal(storageMod.session.get('corral.agentWinId'), forkedId)
  const sessAfterFork = winMod.readSessionWindow(UID)
  assert.equal(sessAfterFork?.winId, forkedId, 'R1 P1-3: sessionStorage corral.agentWindow rewritten with forked winId')
  assert.deepEqual(
    policyMod.flattenWorkspaceTabs(sessAfterFork.state).map((t) => t.key),
    ['1||bf-tab', 'draft:bf'],
    'R1 P1-3: tabs preserved in sessionStorage after BFCache winId fork',
  )
  assert.equal(sessAfterFork.draftTabs['draft:bf']?.promptText, 'bf draft', 'R1 P1-3: draft tabs preserved after BFCache winId fork')
  assert.ok(winMod.readLocalWindow(UID, forkedId), 'R1 P1-3: localStorage corral.agentWindow.<forkedId> persisted')

  // Immediate F5 reload after BFCache return must restore ALL tabs and drafts!
  winMod.releaseAgentWindowOwnership()
  await Promise.resolve()
  await Promise.resolve()
  const afterBfReload = await winMod.ensureAgentWindowOwnership(UID, currentAuthGen)
  assert.ok(afterBfReload)
  assert.equal(afterBfReload.bootMode, 'reload')
  assert.equal(afterBfReload.winId, forkedId)
  assert.deepEqual(
    policyMod.flattenWorkspaceTabs(afterBfReload.workspace).map((t) => t.key),
    ['1||bf-tab', 'draft:bf'],
    'R1 P1-3: immediate F5 after BFCache conflict restores all tabs & drafts',
  )
  winMod.releaseAgentWindowOwnership()

  console.log('PASS 5: Case 5 (Cold MRU restore, legacy migration, 8-inactive pruning, logout & BFCache guards)')
}

// ============================================================================
// 6. Move to New Window ACK Handshake (BroadcastChannel + localStorage fallback)
// ============================================================================
{
  ls.clear()
  ss = makeMockStorage()
  let workspace = makeWs([
    { id: 'tab-1', key: '1||p1', s: 's1', pane: 'p1' },
    { id: 'tab-2', key: '1||p2', s: 's1', pane: 'p2' },
  ])

  const startMove = (tabId, tabKey, opts = {}) => {
    let closedIds = []
    const xfer = winMod.startWindowTabTransfer({
      uid: UID,
      tabId,
      tabKey,
      sourceWinId: 'w-src',
      timeoutMs: opts.timeoutMs ?? 8000,
      onValidAck: () => {
        const cur = policyMod.findTabInWorkspace(workspace, tabId)?.tab
        if (cur && cur.key === tabKey) {
          closedIds.push(tabId)
          workspace = policyMod.closeTabsInWorkspace(workspace, new Set([tabId])).state
        }
      },
    })
    return { xfer, closedIds }
  }

  // 6a. Invalid ACKs (wrong uid, same sourceWinId, wrong xferId, wrong tabKey) must NOT close tab.
  const m1 = startMove('tab-1', '1||p1')
  const peerCh = new bcHub.MockBroadcastChannel(winMod.XFER_CHANNEL_NAME)
  peerCh.postMessage({ t: 'win-xfer-ack', xferId: m1.xfer.xferId, uid: 999, tabKey: '1||p1', targetWinId: 'w-dst' })
  peerCh.postMessage({ t: 'win-xfer-ack', xferId: m1.xfer.xferId, uid: UID, tabKey: '1||p1', targetWinId: 'w-src' })
  peerCh.postMessage({ t: 'win-xfer-ack', xferId: 'wrong-id', uid: UID, tabKey: '1||p1', targetWinId: 'w-dst' })
  peerCh.postMessage({ t: 'win-xfer-ack', xferId: m1.xfer.xferId, uid: UID, tabKey: '1||other', targetWinId: 'w-dst' })
  assert.deepEqual(m1.closedIds, [], 'invalid ACKs must never close source tab')
  assert.equal(policyMod.findTabInWorkspace(workspace, 'tab-1')?.tab.key, '1||p1')

  // Valid ACK from distinct targetWinId via BroadcastChannel closes tab-1!
  winMod.emitWindowTabTransferAck({ xferId: m1.xfer.xferId, uid: UID, tabKey: '1||p1', targetWinId: 'w-dst' })
  assert.deepEqual(m1.closedIds, ['tab-1'], 'valid BroadcastChannel ACK closes source tab')
  assert.equal(policyMod.findTabInWorkspace(workspace, 'tab-1'), null)
  assert.equal(policyMod.findTabInWorkspace(workspace, 'tab-2')?.tab.key, '1||p2')

  // 6b. Timeout / blocked popup retains source tab safely!
  const m2 = startMove('tab-2', '1||p2', { timeoutMs: 25 })
  await new Promise((r) => setTimeout(r, 45))
  winMod.emitWindowTabTransferAck({ xferId: m2.xfer.xferId, uid: UID, tabKey: '1||p2', targetWinId: 'w-dst2' })
  assert.deepEqual(m2.closedIds, [], 'expired/blocked transfer must retain source tab')
  assert.equal(policyMod.findTabInWorkspace(workspace, 'tab-2')?.tab.key, '1||p2')

  // 6c. Repurposed tabId (same id, different agent key before ACK) must NOT close tab!
  const m3 = startMove('tab-2', '1||p2')
  workspace = policyMod.mapWorkspaceTabs(workspace, (t) => (t.id === 'tab-2' ? { ...t, key: '1||repurposed' } : t)).state
  winMod.emitWindowTabTransferAck({ xferId: m3.xfer.xferId, uid: UID, tabKey: '1||p2', targetWinId: 'w-dst3' })
  assert.deepEqual(m3.closedIds, [], 'repurposed tabId with different key must NOT be closed')
  assert.equal(policyMod.findTabInWorkspace(workspace, 'tab-2')?.tab.key, '1||repurposed')

  // 6d. localStorage `storage` event fallback when BroadcastChannel is absent.
  const origBC = globalThis.window.BroadcastChannel
  globalThis.window.BroadcastChannel = undefined
  try {
    const m4 = startMove('tab-2', '1||repurposed')
    const ackKey = storageMod.userStorageKey('corral.winXferAck.' + m4.xfer.xferId, UID)
    const ackRaw = JSON.stringify({
      t: 'win-xfer-ack',
      xferId: m4.xfer.xferId,
      uid: UID,
      tabKey: '1||repurposed',
      targetWinId: 'w-dst4',
    })
    globalThis.window.dispatchEvent({ type: 'storage', key: ackKey, newValue: ackRaw })
    assert.deepEqual(m4.closedIds, ['tab-2'], 'localStorage storage event fallback closes source tab')
  } finally {
    globalThis.window.BroadcastChannel = origBC
  }
  peerCh.close()
  console.log('PASS 6: Move to New Window ACK handshake (BroadcastChannel + storage fallback + all rejection guards)')
}

// ============================================================================
// 7. Smart Service Worker notification click ranking (sw.js + notifyopen.ts)
// ============================================================================
{
  const swSrc = readSrc('../public/sw.js')
  const swListeners = {}
  const makeClient = (id, url, rankHandler) => {
    const posted = []
    let focused = 0
    return {
      id,
      url,
      posted,
      get focused() {
        return focused
      },
      postMessage(msg, transfer) {
        if (msg?.t === 'probe-agent' && transfer?.[0]) {
          if (rankHandler) {
            const ans = rankHandler(msg.url)
            if (ans !== 'hang') {
              transfer[0].postMessage(ans)
              transfer[0].close?.()
            } else {
              transfer[0].unref?.()
            }
          }
          return
        }
        posted.push(msg)
      },
      focus() {
        focused++
        return Promise.resolve(this)
      },
    }
  }

  let activeClients = []
  const openedWindows = []
  const sandbox = {
    URL,
    URLSearchParams,
    MessageChannel,
    Promise,
    Set,
    Map,
    Array,
    Number,
    String,
    Object,
    Date,
    Math,
    JSON,
    encodeURIComponent,
    setTimeout,
    clearTimeout,
    location: { origin: 'https://corral.local' },
    self: {
      location: { origin: 'https://corral.local' },
      navigator: { language: 'en', userAgent: 'Chrome/130' },
      clients: {
        matchAll: async () => activeClients,
        openWindow: async (u) => {
          openedWindows.push(u)
          return null
        },
        claim: async () => {},
      },
      registration: {
        showNotification: async () => {},
        getNotifications: async () => [],
      },
      skipWaiting: async () => {},
      addEventListener(type, fn) {
        swListeners[type] = fn
      },
    },
    caches: {
      open: async () => ({ match: async () => null, put: async () => {}, keys: async () => [], delete: async () => true }),
      keys: async () => [],
      delete: async () => true,
    },
  }
  vm.runInNewContext(swSrc, sandbox, { filename: 'sw.js' })

  const clickNotification = async (url) => {
    let waited = Promise.resolve()
    swListeners.notificationclick({
      notification: { close() {}, data: { url }, tag: '', title: '' },
      waitUntil(p) {
        waited = p
      },
    })
    await waited
  }

  // 7a. rank 3 (visible pane) beats rank 2 (background tab) and rank 1 (ready /agents) even if listed last!
  const c1 = makeClient('w1', 'https://corral.local/agents', () => ({ rank: 1 }))
  const c2 = makeClient('w2', 'https://corral.local/agents', () => ({ rank: 2 }))
  const c3 = makeClient('w3', 'https://corral.local/agents', () => ({ rank: 3 }))
  activeClients = [c1, c2, c3]
  await clickNotification('/agents?s=s9&pane=p9')
  assert.equal(c3.focused, 1, 'rank 3 client must be focused')
  assert.equal(c3.posted.length, 1)
  assert.equal(c3.posted[0].t, 'open')
  assert.equal(c1.focused, 0)
  assert.equal(c2.focused, 0)
  assert.equal(c1.posted.length, 0)
  assert.equal(c2.posted.length, 0)

  // 7b. rank 2 beats rank 1 and rank 0 (modal/unready).
  const cModal = makeClient('wm', 'https://corral.local/agents', () => ({ rank: 0 }))
  const cReady = makeClient('wr', 'https://corral.local/agents', () => ({ rank: 1 }))
  const cBgTab = makeClient('wb', 'https://corral.local/agents', () => ({ rank: 2 }))
  activeClients = [cModal, cReady, cBgTab]
  await clickNotification('/agents?s=s2&pane=p2')
  assert.equal(cBgTab.focused, 1, 'rank 2 client beats rank 1 and rank 0')
  assert.equal(cModal.focused, 0)
  assert.equal(cReady.focused, 0)

  // 7c. Tie-break by clients.matchAll() order (MRU focused first) + 220ms hang timeout degrades to rank 0.
  const cHang = makeClient('wh', 'https://corral.local/agents', () => 'hang')
  const cTieFirst = makeClient('wt1', 'https://corral.local/agents', () => ({ rank: 1 }))
  const cTieSecond = makeClient('wt2', 'https://corral.local/agents', () => ({ rank: 1 }))
  activeClients = [cHang, cTieFirst, cTieSecond]
  await clickNotification('/agents?s=s3&pane=p3')
  assert.equal(cTieFirst.focused, 1, 'first highest-ranked client wins tie-break over later tie and timed-out client')
  assert.equal(cHang.focused, 0)
  assert.equal(cTieSecond.focused, 0)

  // 7d. onlyAnswerErr preserved on winning window.
  const cErr1 = makeClient('we1', 'https://corral.local/agents', () => ({ rank: 1 }))
  const cErr2 = makeClient('we2', 'https://corral.local/agents', () => ({ rank: 1 }))
  activeClients = [cErr1, cErr2]
  await clickNotification('/agents?answer_err=already_answered')
  assert.equal(cErr1.focused, 1)
  assert.deepEqual(JSON.parse(JSON.stringify(cErr1.posted)), [{ t: 'answer_err', code: 'already_answered' }])

  // 7e. Verify real notifyopen.ts probeAgentsWindow ranks 0 when modalShown() or /login, and delegates to registered probe.
  const notifySrc = readSrc('../src/notifyopen.ts')
    .replace(/from\s+['"]\.\/shown['"]/, `from '${toDataUrl('export let m = false; export const modalShown = () => m; export const setM = (v) => { m = v };')}'`)
    .replace(/from\s+['"]\.\/router['"]/, `from '${toDataUrl('export const navigate = () => {};')}'`)
  const notifyMod = await import(toDataUrl(transpile(notifySrc)))
  notifyMod.setAgentsWindowProbe((u) => ({ rank: u.searchParams.get('s') === 'hit' ? 3 : 1 }))
  curLocation.pathname = '/agents'
  assert.deepEqual(notifyMod.probeAgentsWindow('https://corral.local/agents?s=hit'), { rank: 3 })
  assert.deepEqual(notifyMod.probeAgentsWindow('https://corral.local/agents?s=other'), { rank: 1 })
  curLocation.pathname = '/login'
  assert.deepEqual(notifyMod.probeAgentsWindow('https://corral.local/agents?s=hit'), { rank: 0 }, '/login always ranks 0')
  curLocation.pathname = '/agents'
  notifyMod.setAgentsWindowProbe(null)

  console.log('PASS 7: Smart SW notification click target ranking (sw.js + notifyopen.ts)')
}

// ============================================================================
// 8. Per-window sidebar auto-fold isolation & atomic chime Web Lock check
// ============================================================================
{
  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  const agentsChatSrc = readSrc('../src/pages/AgentsChat.tsx')
  assert.ok(convoSrc.includes('export function readConvoSideFolded()'), 'Conversation exports readConvoSideFolded')
  assert.ok(convoSrc.includes('export function writeConvoSideFolded('), 'Conversation exports writeConvoSideFolded')
  assert.ok(
    agentsChatSrc.includes('writeConvoSideFolded(true, { windowOnly: true })'),
    'AgentsChat <1280px split auto-fold must write ONLY sessionStorage (windowOnly: true), never global localStorage',
  )

  // Execute the real readConvoSideFolded / writeConvoSideFolded / readConvoSideWidth / writeConvoSideWidth logic!
  const fnBlockMatch = convoSrc.match(
    /function readWinSessionPref[\s\S]*?export function writeConvoSideWidth[\s\S]*?\n\}/,
  )
  assert.ok(fnBlockMatch, 'expected per-window sidebar pref helpers in Conversation.tsx')
  const sideHelperSrc =
    `const SIDE_KEY = 'corral.convoSide';\nconst SIDE_W_KEY = 'corral.convoSideWidth';\nconst SIDE_W = 260;\nconst SIDE_CHANGE_EVENT = 'corral:convo-side';\nimport { local } from '${storageUrl}';\n` +
    fnBlockMatch[0]
  const sideMod = await import(toDataUrl(transpile(sideHelperSrc)))

  ls.clear()
  ss = makeMockStorage()
  // Global default is unfolded ('1').
  storageMod.local.set('corral.convoSide', '1')
  assert.equal(sideMod.readConvoSideFolded(), false)

  // Window 2 auto-folds due to <1280px split -> ONLY sessionStorage becomes '0'; global localStorage stays '1'!
  sideMod.writeConvoSideFolded(true, { windowOnly: true })
  assert.equal(sideMod.readConvoSideFolded(), true, 'Window 2 sees folded sidebar')
  assert.equal(ls.getItem('corral.convoSide'), '1', 'global localStorage corral.convoSide MUST remain 1 so wide Window 1 stays unfolded')

  // Simulate Window 1 (its own clean sessionStorage) reading the sidebar state:
  const savedWin2Session = ss
  ss = makeMockStorage()
  assert.equal(sideMod.readConvoSideFolded(), false, 'wide Window 1 remains unfolded!')

  // Explicit user fold in Window 1 writes BOTH sessionStorage and localStorage (default for future windows).
  sideMod.writeConvoSideFolded(true)
  assert.equal(ls.getItem('corral.convoSide'), '0', 'explicit user fold updates default in localStorage')
  assert.equal(ss.getItem('corral.convoSide'), '0', 'explicit user fold updates sessionStorage')
  ss = savedWin2Session

  // Check atomic cross-window chime lock in chime.ts.
  const chimeSrc = readSrc('../src/terminal/chime.ts')
  assert.ok(
    chimeSrc.includes("navigator.locks") && chimeSrc.includes("'corral:chime'"),
    'chime.ts must serialize cross-window chime deduplication under Web Lock corral:chime',
  )

  console.log('PASS 8: Per-window sidebar isolation & atomic chime Web Lock')
}

console.log('multi-window-workspace: all tests passed')
