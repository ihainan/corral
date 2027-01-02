import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

function loadTS(rel, transforms = []) {
  let src = readSrc(rel)
  for (const [from, to] of transforms) src = src.replace(from, to)
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

const policy = await loadTS('../src/terminal/newAgentPolicy.ts')
const accessHint = await loadTS('../src/terminal/accessHint.ts')
const agentOrder = await loadTS('../src/terminal/agentOrder.ts')

// ============================================================================
// C01 & C02: Empty-state herdr CTA & multi-host plain reopen helpers
// ============================================================================
{
  const hInstalled1 = { id: 1, name: 'alpha', capabilities: { herdr: 'installed' } }
  const hInstalled2 = { id: 2, name: 'beta', capabilities: { herdr: 'installed' } }
  const hMissing = { id: 3, name: 'gamma', capabilities: { herdr: 'missing' } }
  const hUnknown = { id: 4, name: 'delta', capabilities: { herdr: 'unknown' } }

  // All hosts installed -> pickInstallHerdrTarget MUST return null (never fall back to hosts[0]).
  assert.deepEqual(accessHint.pickHerdrReadyHosts([hInstalled1, hInstalled2]), [hInstalled1, hInstalled2])
  assert.equal(accessHint.pickInstallHerdrTarget([hInstalled1, hInstalled2], []), null)
  assert.equal(accessHint.pickInstallHerdrTarget([hInstalled1], [{ host_id: 1, persistence: 'none' }]), null)

  // Mix of installed and missing -> prefers plain-session host only if it lacks herdr.
  assert.equal(accessHint.pickInstallHerdrTarget([hInstalled1, hMissing], [{ host_id: 1 }]), hMissing)
  assert.equal(accessHint.pickInstallHerdrTarget([hUnknown, hMissing], [{ host_id: 3 }]), hMissing)

  // C02: multi-host plain session IDs are deduplicated in order.
  assert.deepEqual(
    accessHint.pickPlainSessionHostIds([
      { host_id: 2, persistence: 'none' },
      { host_id: 5, persistence: 'none' },
      { host_id: 2, persistence: 'none' },
      { host_id: 0, persistence: 'none' },
    ]),
    [2, 5],
  )
}

// ============================================================================
// C03: Session readiness classification (loading vs reconnecting vs none)
// ============================================================================
{
  const loadingHerdr = { id: 's1', host_id: 1, persistence: 'herdr', state: 'running', meta: null }
  const lostHerdr = { id: 's2', host_id: 1, persistence: 'herdr', state: 'running', meta: { t: 'herdr', lost: true, workspaces: [] } }
  const reconnectingHerdr = { id: 's3', host_id: 1, persistence: 'herdr', state: 'reconnecting', meta: null }
  const readyHerdr = { id: 's4', host_id: 1, persistence: 'herdr', state: 'running', meta: { t: 'herdr', workspaces: [] } }
  const tmuxSess = { id: 's5', host_id: 2, persistence: 'tmux', state: 'running', meta: null }

  assert.deepEqual(policy.classifyNewAgentSessions([loadingHerdr]), { ready: [], pendingState: 'loading' })
  assert.deepEqual(policy.classifyNewAgentSessions([lostHerdr]), { ready: [], pendingState: 'reconnecting' })
  assert.deepEqual(policy.classifyNewAgentSessions([reconnectingHerdr]), { ready: [], pendingState: 'reconnecting' })
  assert.deepEqual(policy.classifyNewAgentSessions([readyHerdr]), { ready: [readyHerdr], pendingState: 'none' })
  assert.deepEqual(policy.classifyNewAgentSessions([tmuxSess]), { ready: [tmuxSess], pendingState: 'none' })
  assert.deepEqual(policy.classifyNewAgentSessions([]), { ready: [], pendingState: 'none' })
  assert.deepEqual(policy.classifyNewAgentSessions([loadingHerdr, tmuxSess], { hostLock: 1 }), {
    ready: [],
    pendingState: 'loading',
  })
}

// ============================================================================
// C05: Separate "Needs you" (waiting) vs "Unseen" (finished unread) predicates
// ============================================================================
{
  const liveKeys = new Set(['p1', 'sub1', 'done1', 'blocked1', 'stale1'])
  const blocked = { key: 'blocked1', status: 'blocked', liveStatus: 'blocked' }
  const staleBlocked = { key: 'stale1', status: 'unknown', lost: true, lastStatus: 'blocked' }
  const doneTop = { key: 'done1', status: 'done' }
  const doneSub = { key: 'sub1', status: 'done', parentKey: 'p1' }
  const working = { key: 'p1', status: 'working' }

  assert.equal(agentOrder.isWaitingForUserRow(blocked), true)
  assert.equal(agentOrder.isWaitingForUserRow(staleBlocked), true)
  assert.equal(agentOrder.isWaitingForUserRow(doneTop), false, 'finished task must not count as waiting')
  assert.equal(agentOrder.isWaitingForUserRow(working), false)

  assert.equal(agentOrder.isUnseenDoneRow(doneTop, liveKeys), true)
  assert.equal(agentOrder.isUnseenDoneRow(doneSub, liveKeys), false, 'live nested subagent stays under parent')
  assert.equal(agentOrder.isUnseenDoneRow(blocked, liveKeys), false)
}

// ============================================================================
// C08 & C09: Per-host recent dirs & path format validation
// ============================================================================
{
  const mem = new Map()
  const store = { get: (k) => mem.get(k) ?? null, set: (k, v) => mem.set(k, v) }
  policy.writeRecentDirForHost(store, 10, '/srv/host10-app')
  policy.writeRecentDirForHost(store, 20, '/srv/host20-app')
  assert.deepEqual(policy.readRecentDirsForHost(store, 10), ['/srv/host10-app'])
  assert.deepEqual(policy.readRecentDirsForHost(store, 20), ['/srv/host20-app'])
  assert.deepEqual(policy.readRecentDirsForHost(store, 30), [])

  const sess10 = { id: 's10', host_id: 10, persistence: 'herdr', meta: { t: 'herdr', workspaces: [] } }
  const sess20 = { id: 's20', host_id: 20, persistence: 'tmux', meta: { t: 'tmux', workspaces: [{ agents: [{ pane_id: '%1', cwd: '/work/tmux-proj' }] }] } }
  const sess25 = { id: 's25', host_id: 25, persistence: 'tmux', meta: { t: 'tmux', workspaces: [{ agents: [{ pane_id: '%2', cwd: '/work/tmux-only' }] }] } }
  const sess30 = { id: 's30', host_id: 30, persistence: 'herdr', meta: { t: 'herdr', workspaces: [] } }
  assert.equal(policy.computeHostDefaultDir(sess10, store), '/srv/host10-app')
  assert.equal(policy.computeHostDefaultDir(sess20, store), '/srv/host20-app', 'last-used folder on host must take priority over running agent folder')
  assert.equal(policy.computeHostDefaultDir(sess25, store), '/work/tmux-only', 'falls back to running agent folder when host has no recent folders')
  assert.equal(policy.computeHostDefaultDir(sess30, store), '~/')

  // C08 fallback: legacy corral.newAgentDirs has no host ownership — it stays
  // available at the end of the recent-folders menu as a manual choice, but
  // NEVER becomes a host's default folder (neither ahead of a running agent's
  // folder nor replacing ~/ when the host has no history of its own).
  store.set(policy.LEGACY_RECENT_DIRS_KEY, JSON.stringify(['/legacy/repo-1', '/legacy/repo-2']))
  assert.deepEqual(policy.readRecentDirsForHost(store, 30), ['/legacy/repo-1', '/legacy/repo-2'])
  assert.deepEqual(policy.readRecentDirsForHost(store, 10), ['/srv/host10-app'])
  assert.equal(policy.computeHostDefaultDir(sess25, store), '/work/tmux-only', 'running agent dir on host must beat legacy global dir')
  assert.deepEqual(policy.computeHostDirs(sess25, store), ['/work/tmux-only', '/legacy/repo-1', '/legacy/repo-2'], 'legacy global dirs belong at the end of recent menu')
  assert.equal(policy.computeHostDefaultDir(sess30, store), '~/', 'legacy global dir must never be used as default dir for a host without owned history')
  assert.deepEqual(policy.computeHostDirs(sess30, store), ['/legacy/repo-1', '/legacy/repo-2'], 'legacy global dirs remain selectable in recent menu')
  policy.writeRecentDirForHost(store, 30, '/srv/host30-fresh')
  assert.deepEqual(policy.readRecentDirsForHost(store, 30), ['/srv/host30-fresh'])
  assert.equal(policy.computeHostDefaultDir(sess30, store), '/srv/host30-fresh')

  // C09 path format check
  for (const ok of ['~', '~/', '~/repo', '/srv/app', '/']) {
    assert.equal(policy.isValidAgentDir(ok), true, `should accept ${ok}`)
  }
  for (const bad of ['', '   ', 'repo', './repo', '../repo', 'src/app', '/bad\x00path']) {
    assert.equal(policy.isValidAgentDir(bad), false, `should reject ${bad}`)
  }
  assert.equal(policy.isBadFolderFormatError('relative/dir'), true)
  assert.equal(policy.isBadFolderFormatError('/srv/missing', { code: 'bad_folder', message: 'no such folder', extra: { reason: 'not_found' } }), false)
  assert.equal(policy.isBadFolderFormatError('/srv/x', { code: 'bad_folder', message: "a folder's full path (or one under ~/) is required" }), true)
}

// ============================================================================
// C16 & C17: Arriving tmux pane matching + non-hijacking focus policy
// ============================================================================
{
  const tmuxSess = { id: 's-tmux', host_id: 7, persistence: 'tmux', mux_session: 'claude-abc' }
  const arriving = {
    s: tmuxSess,
    pane: '',
    key: 'tmux:7:claude-abc',
    until: Date.now() + 30000,
    openInSplit: false,
  }
  const bareTmuxEntry = { key: 'tmux:7:claude-abc', s: tmuxSess }
  const paneEntry = { key: '7|tmux|/tmp/tmux#12|$5|%1', s: tmuxSess, pane: '%1' }

  // Bare tmux fallback (no pane yet) does NOT prematurely resolve arriving.
  assert.equal(policy.findArrivingEntry([bareTmuxEntry], arriving), undefined)
  // Once agent pane row appears under agentKey, findArrivingEntry matches it!
  assert.equal(policy.findArrivingEntry([paneEntry], arriving), paneEntry)

  // C17 socket-safe & Corral-ID-first pane matching:
  const sockASess = { id: 's-sock-a', host_id: 7, persistence: 'tmux', mux_session: 'shared', tmux_socket: '/tmp/sock-a' }
  const sockBSess = { id: 's-sock-b', host_id: 7, persistence: 'tmux', mux_session: 'shared', tmux_socket: '/tmp/sock-b' }
  const sockAPane = { key: '7|tmux|/tmp/sock-a|$1|%1', s: sockASess, pane: '%1' }
  const sockBPane = { key: '7|tmux|/tmp/sock-b|$1|%1', s: sockBSess, pane: '%1' }
  const arrivingSockB = { s: sockBSess, pane: '', key: '7|tmux|shared', until: Date.now() + 30000 }
  // When only socket A's pane is in entries, arriving socket B MUST NOT match it!
  assert.equal(policy.findArrivingEntry([sockAPane], arrivingSockB), undefined)
  // Even when socket A appears first, exact Corral session ID matches socket B!
  assert.equal(policy.findArrivingEntry([sockAPane, sockBPane], arrivingSockB), sockBPane)

  // Multi-entry Map support in resolveProvisionalEntry (second launch does not overwrite first):
  const arrivingMap = new Map([
    ['req-1', { reqId: 'req-1', s: { id: 's1', host_id: 1, persistence: 'herdr' }, pane: 'w1:p1', key: 'k1', until: Date.now() + 30000 }],
    ['req-2', { reqId: 'req-2', s: { id: 's2', host_id: 1, persistence: 'herdr' }, pane: 'w2:p1', key: 'k2', until: Date.now() + 30000 }],
  ])
  assert.equal(policy.resolveProvisionalEntry({ s: 's1', pane: 'w1:p1', key: 'k1' }, undefined, arrivingMap)?.key, 'k1')
  assert.equal(policy.resolveProvisionalEntry({ s: 's2', pane: 'w2:p1', key: 'k2' }, undefined, arrivingMap)?.key, 'k2')

  // C16: started() focus guard (forStarted=true) prevents hijacking if user switched conversation or went back to list during request:
  assert.equal(
    policy.shouldAutoFocusArriving({
      arrivingKey: 'new-key',
      focusedKey: 'conv-a',
      onPhoneList: false,
      originFocusedKey: 'conv-a',
      originOnPhoneList: false,
      forStarted: true,
    }),
    true,
  )
  assert.equal(
    policy.shouldAutoFocusArriving({
      arrivingKey: 'new-key',
      focusedKey: 'conv-b',
      onPhoneList: false,
      originFocusedKey: 'conv-a',
      originOnPhoneList: false,
      forStarted: true,
    }),
    false,
  )
  assert.equal(
    policy.shouldAutoFocusArriving({
      arrivingKey: 'new-key',
      focusedKey: 'conv-a',
      onPhoneList: true,
      originFocusedKey: 'conv-a',
      originOnPhoneList: false,
      forStarted: true,
    }),
    false,
  )
  assert.equal(
    policy.shouldAutoFocusArriving({
      arrivingKey: 'new-key',
      focusedKey: null,
      onPhoneList: true,
      originFocusedKey: null,
      originOnPhoneList: true,
      forStarted: true,
    }),
    true,
  )
  assert.equal(
    policy.shouldAutoFocusArriving({
      arrivingKey: 'new-key',
      focusedKey: 'conv-b',
      onPhoneList: false,
      originFocusedKey: null,
      originOnPhoneList: true,
      forStarted: true,
    }),
    false,
  )

  // C16: auto-focus only when user is still on the arriving provisional tab (or parent for split).
  assert.equal(
    policy.shouldAutoFocusArriving({ arrivingKey: arriving.key, focusedKey: arriving.key, onPhoneList: false }),
    true,
  )
  assert.equal(
    policy.shouldAutoFocusArriving({ arrivingKey: arriving.key, focusedKey: 'other-agent-key', onPhoneList: false }),
    false,
  )
  assert.equal(
    policy.shouldAutoFocusArriving({ arrivingKey: arriving.key, focusedKey: arriving.key, onPhoneList: true }),
    false,
  )
  assert.equal(
    policy.shouldAutoFocusArriving({ arrivingKey: arriving.key, openInSplit: true, parentKey: 'parent-key', focusedKey: 'parent-key' }),
    true,
  )
  assert.equal(
    policy.shouldAutoFocusArriving({ arrivingKey: arriving.key, openInSplit: true, parentKey: 'parent-key', focusedKey: 'someone-else' }),
    false,
  )
}

// ============================================================================
// C58: collectRunningAgentSessions covers BOTH herdr and tmux
// ============================================================================
{
  const hSess = {
    id: 'sh',
    host_id: 1,
    persistence: 'herdr',
    meta: { t: 'herdr', workspaces: [{ agents: [{ pane_id: 'w1:p1', session: 'herdr-conv-1' }] }] },
  }
  const tSess = {
    id: 'st',
    host_id: 1,
    persistence: 'tmux',
    meta: { t: 'tmux', workspaces: [{ agents: [{ pane_id: '%9', session: 'tmux-conv-2' }] }] },
  }
  const otherHost = {
    id: 'so',
    host_id: 2,
    persistence: 'tmux',
    meta: { t: 'tmux', workspaces: [{ agents: [{ pane_id: '%2', session: 'other-host-conv' }] }] },
  }
  const running = policy.collectRunningAgentSessions([hSess, tSess, otherHost], 1)
  assert.equal(running.get('herdr-conv-1')?.pane, 'w1:p1')
  assert.equal(running.get('tmux-conv-2')?.pane, '%9')
  assert.equal(running.has('other-host-conv'), false)

  // OpenCode running-by-dir detection when tmux pane has empty or all-zero session ID:
  const ocTmuxEmpty = {
    id: 'st-oc1',
    host_id: 1,
    persistence: 'tmux',
    meta: { t: 'tmux', workspaces: [{ agents: [{ pane_id: '%3', agent: 'opencode', cwd: '/srv/oc-app/', session: '' }] }] },
  }
  const ocTmuxZero = {
    id: 'st-oc2',
    host_id: 1,
    persistence: 'tmux',
    meta: { t: 'tmux', workspaces: [{ agents: [{ pane_id: '%4', agent: 'OpenCode', cwd: '/srv/oc-zero', session: policy.ZERO_SESSION_ID }] }] },
  }
  const exactWithZero = policy.collectRunningAgentSessions([ocTmuxEmpty, ocTmuxZero], 1)
  assert.equal(exactWithZero.has(policy.ZERO_SESSION_ID), false, 'all-zero session ID must not be indexed as exact running ID')
  const ocDirs = policy.collectRunningOpenCodeDirs([ocTmuxEmpty, ocTmuxZero], 1)
  assert.equal(ocDirs.get('/srv/oc-app')?.pane, '%3')
  assert.equal(ocDirs.get('/srv/oc-zero')?.pane, '%4')
  const mPossible = policy.matchRunningAgentSession({ id: 'ses_abc', kind: 'opencode', dir: '/srv/oc-app' }, exactWithZero, ocDirs)
  assert.equal(mPossible?.match, 'possible')
  assert.equal(mPossible?.pane, '%3')
  const mOtherKind = policy.matchRunningAgentSession({ id: '11111111-1111-4111-8111-111111111111', kind: 'claude', dir: '/srv/oc-app' }, exactWithZero, ocDirs)
  assert.equal(mOtherKind, undefined, 'OpenCode dir fallback must not match non-opencode history')
}

// ============================================================================
// Behavioral NewAgentDialog component tests (C03, C06, C07, C08, C09, C10,
// C11, C12, C13, C14, C15, C58, C60, C62, D31, D32)
// ============================================================================
class FakeApiError extends Error {
  constructor(code, message, extra = {}) {
    super(message || code)
    this.code = code
    this.extra = extra
  }
}

const memStorage = new Map()
globalThis.__uxLocal = {
  get: (k) => memStorage.get(k) ?? null,
  set: (k, v) => memStorage.set(k, v),
}
globalThis.__uxApiError = FakeApiError
globalThis.__uxPolicy = policy
globalThis.__uxAccessHint = accessHint
globalThis.__uxWorktrees = async () => null

const newAgentTsx = readSrc('../src/terminal/newAgent.tsx')
const patchedNewAgent = newAgentTsx
  .replace(
    /^import \{[^}]+\} from 'react'\r?\n/m,
    'const useCallback = (f) => f, useEffect = (...a) => globalThis.__uxReact.useEffect(...a), useMemo = (...a) => globalThis.__uxReact.useMemo(...a), useRef = (...a) => globalThis.__uxReact.useRef(...a), useState = (...a) => globalThis.__uxReact.useState(...a);\n',
  )
  .replace(/^import \{ createPortal \} from 'react-dom'\r?\n/m, 'const createPortal = (node) => node;\n')
  .replace(
    /^import \{[^}]+\} from 'lucide-react'\r?\n/m,
    'const ArrowLeft = () => null, Bot = () => null, Check = () => null, ChevronDown = () => null, Copy = () => null, Download = () => null, Folder = () => null, FolderPlus = () => null, Gauge = () => null, GitBranch = () => null, GitFork = () => null, History = () => null, Lightbulb = () => null, Loader2 = () => null, Monitor = () => null, MoreHorizontal = () => null, Paperclip = () => null, Plus = () => null, RefreshCw = () => null, RotateCw = () => null, Search = () => null, Shield = () => null, Square = () => null, X = () => null;\n',
  )
  .replace(
    /^import \{[^}]+\} from '\.\.\/api'\r?\n/m,
    'const api = (...a) => globalThis.__uxApi(...a), ApiError = globalThis.__uxApiError, authGen = () => 0, errorText = (e) => e?.message || String(e);\n',
  )
  .replace(/^import \{ createMuxSession \} from '\.\.\/connect'\r?\n/m, 'const createMuxSession = async () => ({});\n')
  .replace(/^import \{[^}]+\} from '\.\.\/i18n'\r?\n/m, 'const effortName = (e) => e, formatShortDate = (ms) => String(ms), t = (k, p) => p ? `${k}:${JSON.stringify(p)}` : k;\n')
  .replace(
    /^import \{[^}]+\} from '\.\.\/components\/ui'\r?\n/m,
    'const Confirm = (p) => React.createElement("div", { "data-confirm": true, ...p }), copyText = async () => true, Dialog = (p) => React.createElement("div", { role: "dialog", "data-guard": !!p.guard, onClose: p.onClose, onGuardedClose: p.onGuardedClose }, p.children), isCoarse = () => false, Menu = ({ button, items }) => React.createElement("div", { "data-menu": true, "data-items": items }, button(false, () => {})), MenuLayer = () => null, useToast = () => () => {};\n',
  )
  .replace(/^import \{ CorralMascot[^}]*\} from '\.\.\/components\/CorralMascot'\r?\n/m, 'const CorralMascot = () => null;\n')
  .replace(/^import \{ HerdrInstallDialog \} from '\.\.\/components\/HerdrInstallDialog'\r?\n/m, 'const HerdrInstallDialog = () => null;\n')
  .replace(/^import \{ ListboxSelect[^}]*\} from '\.\.\/components\/ListboxSelect'\r?\n/m, 'const ListboxSelect = (p) => React.createElement("div", { "data-listbox": true, ...p }, p.triggerContent ?? null);\n')
  .replace(/^import \{ LlmProviderIcon \} from '\.\.\/components\/LlmProviderIcon'\r?\n/m, 'const LlmProviderIcon = () => null;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/lib\/llmProviders'\r?\n/m, 'const inferModelProvider = () => null, resolveModelProvider = () => null;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/storage'\r?\n/m, 'const local = globalThis.__uxLocal, storageUser = () => 1;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/prefs'\r?\n/m, 'const isDark = () => false, usePrefs = () => ({ composerEnter: "send" });\n')
  .replace(/^import \{ AgentGlyph, ModelGlyph \} from '\.\/agentIcons'\r?\n/m, 'const AgentGlyph = () => null, ModelGlyph = () => null;\n')
  .replace(/^import \{ NewAgentHarnessModelPicker[^}]*\} from '\.\/NewAgentHarnessModelPicker'\r?\n/m, 'const NewAgentHarnessModelPicker = (p) => React.createElement("button", { id: "new-agent-model-select", "data-hm-picker": true, ...p }, p.closedModelText ?? null);\n')
  .replace(/^import \{ SafeMarkdown \} from '\.\/markdown'\r?\n/m, 'const SafeMarkdown = () => null;\n')
  .replace(/^import \{ paneName \} from '\.\/agents'\r?\n/m, 'const paneName = () => "";\n')
  .replace(/^import \{[^}]*SessionOptionRow[^}]*\} from '\.\/muxIcons'\r?\n/m, 'const MuxBadge = () => null, MuxIcon = () => null, SessionOptionRow = ({ session, hostOnly }) => React.createElement("span", { "data-mux": session.persistence }, [session.host_name, !hostOnly && (session.display_name || session.mux_session), session.persistence].filter(Boolean).join(" · "));\n')
  .replace(/^import \{ sessionOptionLabel(?:,\s*sessionOptionParts)? \} from '\.\/sessionName'\r?\n/m, 'const sessionOptionParts = (s) => { const mux = s.persistence === "tmux" || s.persistence === "herdr" ? s.persistence : undefined; const host = s.host_name || ""; const name = s.display_name || s.mux_session || ""; return { mux, host, name, fullText: [host, name, mux].filter(Boolean).join(" · ") }; }; const sessionOptionLabel = (s) => sessionOptionParts(s).fullText;\n')
  .replace(/^import \{[^}]+\} from '\.\/openPickerLogic'\r?\n/m, 'const hostMuxAvailability = () => ({ herdr: false, tmux: false, unknown: false }), resolveHostNewMuxOptions = () => [];\n')
  .replace(/^import \{[^}]+\} from '\.\/sessionRenamePolicy'\r?\n/m, 'const isDuplicateMuxName = () => false, newSessionNameErrorKey = () => "", tmuxNormalizedPreview = () => null;\n')
  .replace(/^import \{ LazyDialogSlot, lazyRetry \} from '\.\.\/components\/lazyDialog'\r?\n/m, 'const LazyDialogSlot = ({ children }) => children, lazyRetry = () => { const C = () => null; C.reset = () => {}; return C; };\n')
  .replace(/^import \{ RemoteDirPickerDialog \} from '\.\/RemoteDirPickerDialog'\r?\n/m, 'const RemoteDirPickerDialog = () => null;\n')
  .replace(/^import \{ WorktreePickerDialog \} from '\.\/WorktreePickerDialog'\r?\n/m, 'const WorktreePickerDialog = () => null;\n')
  .replace(/^import \{[^}]+\} from '\.\/attach'\r?\n/m, 'const ATTACH_LABEL = /$^/, AttachStrip = () => null, takeOut = (d) => d;\n')
  .replace(/^import \{[^}]+\} from '\.\/autosize'\r?\n/m, 'const useComposerFit = () => {};\n')
  .replace(/^import \{[^}]+\} from '\.\/conversationSend'\r?\n/m, 'const prepareConversationSendText = ({ rawText }) => ({ ok: true, text: rawText, shown: rawText });\n')
  .replace(/^import \{[^}]+\} from '\.\/drafts'\r?\n/m, 'const attachedIn = () => [], keepPaste = (s) => s, unsendable = () => null;\n')
  .replace(/^import \{[^}]+\} from '\.\/fileDragPayload'\r?\n/m, 'const CORRAL_FILE_DRAG_MIME = "x", decodeCorralFileDrag = () => null, hasCorralFileDrag = () => false;\n')
  .replace(/^import \{[^}]+\} from '\.\/paths'\r?\n/m, 'const geminiPath = (p) => "@" + p, shellPath = (p) => p;\n')
  .replace(/^import \{[^}]+\} from '\.\/useComposerUploads'\r?\n/m, 'const DRAFT_PASTE_CHARS = 2000, DRAFT_PASTE_LINES = 12, extractClipboardFiles = () => [], resolveDraftUploadTarget = () => null, useDraftUploads = () => ({ items: [], inFlightCount: 0, hasInFlight: false, enqueue: () => {}, retry: () => {}, cancel: () => {} });\n')
  .replace(/^import \{[^}]+\} from '\.\.\/speech\/DictationBar'\r?\n/m, 'const DictationBar = () => null;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/speech\/logic'\r?\n/m, 'const hasUnsavedDictation = () => false, isDictationShortcut = () => false;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/speech\/MicButton'\r?\n/m, 'const MicButton = () => null;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/speech\/NoticeDialog'\r?\n/m, 'const SpeechNoticeDialog = () => null;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/speech\/useDictation'\r?\n/m, 'const useDictation = () => ({ visible: false, busy: false, state: { phase: "idle" }, toggle: () => {}, handleEscape: () => false });\n')
  .replace(
    /^import \{[^}]+\} from '\.\/worktreeCache'\r?\n/m,
    'const fetchHostWorktrees = (...a) => globalThis.__uxWorktrees(...a), getCachedWorktreeForDir = () => null, getWorktreeCacheVersion = () => 0, peekCachedWorktrees = () => null, recordCreatedWorktree = () => {}, subscribeWorktreeCache = () => () => {};\n',
  )
  .replace(
    /^import \{[^}]+\} from '\.\/worktreeLogic'\r?\n/m,
    'const computeScopeDirs = (dir, wt) => (wt?.repo && wt.worktrees?.length ? wt.worktrees.map((w) => w.path) : [dir]);\n',
  )
  .replace(
    /^import \{[^}]*\} from '\.\/newAgentPolicy'\r?\n/m,
    'const { AGENT_INSTALL_GUIDES, agentModelFlightKey, AgentModelFlightTracker, agentSupportsStartupModel, agyAcpReasonI18nKey, agyCorraldSetupActionForReason, agyCorraldSetupCtaI18nKey, buildDiscoveredShellOpenChoice, canForkHistoryKind, classifyNewAgentSessions, collectRunningAgentSessions, collectRunningOpenCodeDirs, computeHostDefaultDir, computeHostDirs, computeHistoryTimeBounds, decideHistoryEnterAction, dedupeHostDirs, discoveredShellOptionValue, extractRepoBasename, filterAttachableDiscoveredShells, findCrossHostMatchingDirs, findExistingSessionForDiscoveredShell, findMatchingDiscoveredShellForName, formatClaudeModelDisplay, formatDisplayDir, formatHistoryProjectParts, formatShortDir, historyRowKey, isAgentModelCacheStale, isBadFolderFormatError, isDiscoveredShellChoice, isHostAcpEntryEligible, isInteractiveEnterTarget, isPrePaneCreateStage, isPrePaneUnknownNewAgentError, isReadyHerdrMeta, isUncertainNewAgentError, isValidAgentDir, isValidStartupEffort, isValidStartupModel, localDayKey, matchRunningAgentSession, mergePreflightAgents, modelRefreshErrorKey, newAgentRequestSig, normalizeComparableTmuxSocket, normalizeLaunchDir, normalizeLaunchInfoResponse, openCodeDisplayModelName, openCodeGroupInfo, pickDefaultAgentKind, readLastKindForHost, reconcileUncertainNewAgent, resolveAgyAcpAvailability, resolveClaudeAliasModel, resolveEffortState, resolveHistorySearchRow, resolveHistorySelection, resolveHostAgentKinds, resolveHostOptionDirHint, resolveNewAgentBrowseTarget, resolveNewAgentDraft, resolveNewAgentLaunchParams, resolveNewAgentLaunchStages, shouldAutoFetchAgentModels, shouldPreserveNewAgentKey, splitHighlightSegments, STARTABLE_AGENT_KINDS, writeLastKindForHost, writeRecentDirForHost } = globalThis.__uxPolicy;\n',
  )
  .replace(/^export \{[^}]*\} from '\.\/newAgentIntent'\r?\n/m, '')
  .replace(/^import type \{[^}]*\} from '\.\/newAgentIntent'\r?\n/m, '')
  .replace(/^import \{ pickInstallHerdrTarget \} from '\.\/accessHint'\r?\n/m, 'const { pickInstallHerdrTarget } = globalThis.__uxAccessHint;\n')
  .replace(/^import \{[^}]+\} from '\.\/sendText'\r?\n/m, 'const MAX_SEND_TEXT = 102400, needsPasteNormalize = () => false, normalizeSendText = (s) => s;\n')
  .replace(
    /^import \{ resolveInitialAgentSession \} from '\.\.\/paletteLogic'\r?\n/m,
    'const resolveInitialAgentSession = (opts) => ({ sid: opts?.herdrs?.[0]?.id || "" });\n',
  )
  .replace(
    /^import \{[^}]*\} from '\.\/draftTabPolicy'\r?\n/m,
    `import { decideDraftComposerEnterAction, getCliDraftCapabilities, hasSubstantialDraftInput, resetHighRiskPermissionOnContextChange, resolveLaunchButtonCopyKey, resolveLaunchIntentRecoveryUi } from 'data:text/javascript;base64,${Buffer.from(ts.transpileModule(readFileSync(fileURLToPath(new URL('../src/terminal/draftTabPolicy.ts', import.meta.url)), 'utf8'), { compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 } }).outputText).toString('base64')}';\n`,
  )

const naOut = ts.transpileModule(patchedNewAgent, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.React },
}).outputText

globalThis.React = {
  createElement: (type, props, ...children) => {
    const flat = children.flat()
    if (typeof type === 'function') return type({ ...(props ?? {}), children: flat })
    return { type, props: props ?? {}, children: flat }
  },
  Fragment: Symbol('Fragment'),
}
globalThis.window = {
  setTimeout: (fn, _ms) => {
    const id = setTimeout(fn, 0)
    return id
  },
  clearTimeout: (id) => clearTimeout(id),
}
globalThis.requestAnimationFrame = (fn) => fn()

const { NewAgentDialog } = await import(`data:text/javascript;base64,${Buffer.from(naOut).toString('base64')}`)

function textOf(node) {
  if (node == null || typeof node === 'boolean') return ''
  if (typeof node === 'string' || typeof node === 'number') return String(node)
  if (Array.isArray(node)) return node.map(textOf).join('')
  if (typeof node === 'object') return textOf(node.props?.children) + textOf(node.children)
  return ''
}

function findEl(node, pred) {
  if (!node || typeof node !== 'object') return null
  if (Array.isArray(node)) {
    for (const x of node) {
      const hit = findEl(x, pred)
      if (hit) return hit
    }
    return null
  }
  if (pred(node)) return node
  return findEl(node.props?.children, pred) || findEl(node.children, pred)
}

function findAll(node, pred, out = []) {
  if (!node || typeof node !== 'object') return out
  if (Array.isArray(node)) {
    for (const x of node) findAll(x, pred, out)
    return out
  }
  if (pred(node)) out.push(node)
  findAll(node.props?.children, pred, out)
  findAll(node.children, pred, out)
  return out
}

async function flush() {
  for (let i = 0; i < 8; i++) await new Promise((r) => setTimeout(r, 0))
}

function deferred() {
  let resolve, reject
  const promise = new Promise((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function mount(initialProps, apiHandler) {
  let props = initialProps
  const slots = []
  let cursor = 0
  let pendingEffects = []
  let tree = null
  const sameDeps = (a, b) => a && b && a.length === b.length && a.every((v, i) => Object.is(v, b[i]))
  globalThis.__uxApi = apiHandler
  globalThis.__uxReact = {
    useState: (init) => {
      const i = cursor++
      if (!slots[i]) slots[i] = { kind: 'state', value: typeof init === 'function' ? init() : init }
      return [
        slots[i].value,
        (next) => {
          slots[i].value = typeof next === 'function' ? next(slots[i].value) : next
        },
      ]
    },
    useRef: (init) => {
      const i = cursor++
      if (!slots[i]) slots[i] = { kind: 'ref', value: { current: init } }
      return slots[i].value
    },
    useMemo: (fn, deps) => {
      const i = cursor++
      const prev = slots[i]
      if (!prev || !sameDeps(prev.deps, deps)) slots[i] = { kind: 'memo', deps, value: fn() }
      return slots[i].value
    },
    useEffect: (fn, deps) => {
      const i = cursor++
      const prev = slots[i]
      if (!prev || !deps || !sameDeps(prev.deps, deps)) {
        pendingEffects.push({ i, fn, deps, cleanup: prev?.cleanup })
        slots[i] = { kind: 'effect', deps, cleanup: prev?.cleanup }
      }
    },
  }
  const render = (nextProps) => {
    if (nextProps) props = nextProps
    for (let pass = 0; pass < 4; pass++) {
      cursor = 0
      pendingEffects = []
      tree = NewAgentDialog(props)
      const effects = pendingEffects
      pendingEffects = []
      if (effects.length === 0) break
      for (const eff of effects) {
        if (typeof eff.cleanup === 'function') eff.cleanup()
        const cleanup = eff.fn()
        slots[eff.i].cleanup = typeof cleanup === 'function' ? cleanup : undefined
      }
    }
    return tree
  }
  const unmount = () => {
    for (const s of slots) if (s?.kind === 'effect' && typeof s.cleanup === 'function') s.cleanup()
  }
  render()
  return { render, unmount, getTree: () => tree }
}

// --- Test 1: C03 loading herdr summary does NOT show "noHerdr" / install button ---
{
  const dlg = mount(
    {
      sessions: [{ id: 's-loading', host_id: 1, host_name: 'devbox', state: 'running', persistence: 'herdr', meta: null }],
      onDone: () => {},
      onOpen: () => {},
      onClose: () => {},
    },
    async () => [],
  )
  await flush()
  dlg.render()
  const txt = textOf(dlg.getTree())
  assert.ok(txt.includes('newAgent.loadingSessions'), 'pending herdr summary must show loading state')
  assert.ok(!txt.includes('newAgent.noHerdr'), 'must not falsely say no sessions')
  assert.ok(!txt.includes('herdrInstall.btn'), 'must not show install herdr while loading')
  dlg.unmount()
}

// --- Test 2: C06 & C07 single tmux session shows host read-only with tmux label ---
{
  const dlg = mount(
    {
      sessions: [{ id: 's-tm', host_id: 2, host_name: 'gpu-node', state: 'running', persistence: 'tmux', mux_session: 'work', meta: null }],
      onDone: () => {},
      onOpen: () => {},
      onClose: () => {},
    },
    async (_m, p) => (p === '/api/hosts' ? [] : { models: [], source: 'none', can_refresh: false }),
  )
  await flush()
  dlg.render()
  const txt = textOf(dlg.getTree())
  assert.ok(txt.includes('newAgent.whereTmux'), 'tmux session must use whereTmux label')
  const staticBox = findEl(dlg.getTree(), (n) => n.props?.className === 'new-agent-session-static')
  assert.ok(staticBox, 'single session must render read-only host display')
  assert.equal(textOf(staticBox), 'gpu-node · tmux')
  dlg.unmount()
}

// --- Test 3: C08 switch host recalculates default dir; C15 session disappears disables Start & warns ---
{
  memStorage.clear()
  policy.writeRecentDirForHost(globalThis.__uxLocal, 11, '/srv/alpha-repo')
  policy.writeRecentDirForHost(globalThis.__uxLocal, 12, '/srv/beta-repo')
  const s1 = { id: 's-11', host_id: 11, host_name: 'host-a', state: 'running', persistence: 'herdr', meta: { t: 'herdr', workspaces: [] } }
  const s2 = { id: 's-12', host_id: 12, host_name: 'host-b', state: 'running', persistence: 'herdr', meta: { t: 'herdr', workspaces: [] } }
  const baseProps = { sessions: [s1, s2], onDone: () => {}, onOpen: () => {}, onClose: () => {} }
  const dlg = mount(baseProps, async (_m, p) => (p === '/api/hosts' ? [] : { models: [], source: 'none', can_refresh: false }))
  await flush()
  dlg.render()

  const dirInput = () => findEl(dlg.getTree(), (n) => n.type === 'input' && n.props?.id === 'new-agent-dir-input')
  assert.equal(dirInput().props.value, '/srv/alpha-repo')

  // Switch session to host 12 -> dir recalculates to /srv/beta-repo!
  const sel = findEl(dlg.getTree(), (n) => n.props?.['data-listbox'] === true)
  assert.ok(sel)
  sel.props.onChange('s-12')
  dlg.render()
  await flush()
  dlg.render()
  assert.equal(dirInput().props.value, '/srv/beta-repo', 'switching host must recalculate dir for new host')

  // C15: now s2 disappears mid-form while s1 remains!
  dlg.render({ ...baseProps, sessions: [s1] })
  const txt = textOf(dlg.getTree())
  assert.ok(txt.includes('newAgent.sessionGone'), 'missing selected session must show sessionGone alert')
  const submitBtn = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.type === 'submit')
  assert.equal(submitBtn.props.disabled, true, 'Start button must be disabled when selected session disappeared')
  const selAfter = findEl(dlg.getTree(), (n) => n.props?.['data-listbox'] === true)
  assert.ok(selAfter, 'session select must stay visible so user can re-pick')
  dlg.unmount()
}

// --- Test 4: C09 relative path error, C10 unchecked kind badge, C13 invalid custom model, D31 Devin hint, D32 guard+confirm ---
{
  let closed = false
  const s1 = { id: 's-c10', host_id: 31, host_name: 'dev', state: 'running', persistence: 'herdr', meta: { t: 'herdr', workspaces: [] } }
  const dlg = mount(
    { sessions: [s1], onDone: () => {}, onOpen: () => {}, onClose: () => (closed = true) },
    async (_m, p) => {
      if (p === '/api/hosts') {
        return [{ id: 31, name: 'dev', capabilities: { agents: { codex: 'installed', opencode: 'missing', devin: 'installed', claude: 'unknown', agy: 'unknown' } } }]
      }
      return { models: [{ value: 'gpt-5', label: 'GPT-5' }], source: 'detected', can_refresh: false }
    },
  )
  await flush()
  dlg.render()

  // C10: claude & agy are unchecked (still shown with unchecked badge!)
  const uncheckedBadges = findAll(dlg.getTree(), (n) => n.props?.className === 'new-agent-kind-unchecked')
  assert.equal(uncheckedBadges.length, 2, 'claude and agy should display unchecked badge')

  // C13: choose custom model and type invalid string with spaces -> inline error shown immediately
  const modelLb = findEl(dlg.getTree(), (n) => n.props?.['data-listbox'] === true && n.props?.id === 'new-agent-model-select')
  const customOpt = modelLb.props.options.find((it) => it.text === 'newAgent.modelCustom')
  modelLb.props.onChange(customOpt.value)
  dlg.render()
  const customInput = findEl(dlg.getTree(), (n) => n.type === 'input' && n.props?.className?.includes('new-agent-model-custom'))
  customInput.props.onChange({ target: { value: 'bad model name' } })
  dlg.render()
  const modelErr = findEl(dlg.getTree(), (n) => n.props?.id === 'new-agent-model-error')
  assert.ok(modelErr && textOf(modelErr).includes('newAgent.invalidModelHint'), 'invalid custom model must render inline error')
  const submitBtn = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.type === 'submit')
  assert.equal(submitBtn.props.disabled, true)

  // Reset custom model to valid
  const customInput2 = findEl(dlg.getTree(), (n) => n.type === 'input' && n.props?.className?.includes('new-agent-model-custom'))
  customInput2.props.onChange({ target: { value: '' } })
  dlg.render()

  // C09: enter relative path and submit -> worktree.err.badFolder (not newAgent.badFolder)
  const dirInput = findEl(dlg.getTree(), (n) => n.type === 'input' && n.props?.id === 'new-agent-dir-input')
  dirInput.props.onChange({ target: { value: 'relative/path' } })
  dlg.render()
  const form = findEl(dlg.getTree(), (n) => n.type === 'form')
  await form.props.onSubmit({ preventDefault: () => {} })
  dlg.render()
  assert.ok(textOf(dlg.getTree()).includes('worktree.err.badFolder'), 'relative path must show format error')
  assert.ok(!textOf(dlg.getTree()).includes('newAgent.badFolder'), 'relative path must not claim folder missing')

  // D31: select Devin -> firstHintDevin shown
  const devinBtn = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.title === 'newAgent.kind.devin')
  devinBtn.props.onClick()
  dlg.render()
  await flush()
  dlg.render()
  assert.ok(textOf(dlg.getTree()).includes('newAgent.firstHintDevin'), 'Devin must show auto-send hint')

  // D32: type first message -> Dialog has guard=true, and clicking Close opens Confirm instead of closing!
  const ta = findEl(dlg.getTree(), (n) => n.type === 'textarea')
  ta.props.onChange({ target: { value: 'Refactor the auth middleware carefully' } })
  dlg.render()
  const dlgNode = findEl(dlg.getTree(), (n) => n.props?.role === 'dialog')
  assert.equal(dlgNode.props['data-guard'], true, 'Dialog must set guard=true when user typed first message')
  dlgNode.props.onClose()
  dlg.render()
  assert.equal(closed, false, 'Close with unsaved input must not close immediately')
  const confirmEl = findEl(dlg.getTree(), (n) => n.props?.['data-confirm'] === true)
  assert.ok(confirmEl && confirmEl.props.title === 'newAgent.discardTitle', 'must show discard confirmation')
  confirmEl.props.onConfirm()
  assert.equal(closed, true)
  dlg.unmount()
}

// --- Test 5: C11 clear stale models on switch, C12 load failure + retry, C14 preserve model across tab switch ---
{
  const dCodex = deferred()
  let claudeAttempt = 0
  const s1 = { id: 's-m', host_id: 41, host_name: 'dev', state: 'running', persistence: 'herdr', meta: { t: 'herdr', workspaces: [] } }
  const dlg = mount(
    { sessions: [s1], onDone: () => {}, onOpen: () => {}, onClose: () => {} },
    async (_m, p) => {
      if (p === '/api/hosts') return []
      if (p.includes('kind=claude')) {
        claudeAttempt++
        if (claudeAttempt === 1) throw new FakeApiError('network', 'offline')
        return { models: [{ value: 'opus', label: 'Opus' }], source: 'detected', can_refresh: false }
      }
      if (p.includes('kind=codex')) return dCodex.promise
      return { models: [], source: 'none', can_refresh: false }
    },
  )
  await flush()
  dlg.render()

  // C12: initial load failed -> shows modelLoadFailed (NOT modelHintNoCache) and Retry button!
  const txtFail = textOf(dlg.getTree())
  assert.ok(txtFail.includes('newAgent.modelLoadFailed'), 'must report model load failure')
  assert.ok(!txtFail.includes('newAgent.modelHintNoCache'), 'must not misreport load failure as uncached')
  const retryBtn = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.className === 'new-agent-model-refresh')
  assert.ok(retryBtn && retryBtn.props?.['aria-label'] === 'newAgent.modelRetry' && retryBtn.props?.title === 'newAgent.modelRetry', 'must keep icon-only retry button with aria-label and title on load failure')

  // Click Retry -> succeeds and loads Opus!
  retryBtn.props.onClick()
  dlg.render()
  await flush()
  dlg.render()
  const modelLb1 = findEl(dlg.getTree(), (n) => n.props?.['data-listbox'] === true && n.props?.id === 'new-agent-model-select')
  const opusItem = modelLb1.props.options.find((it) => it.text === 'Opus')
  assert.ok(opusItem, 'retry must load Claude models')
  modelLb1.props.onChange(opusItem.value)
  dlg.render()

  // C14: switch to Resume tab and back to New tab -> Opus stays selected!
  const resumeTab = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.role === 'tab' && textOf(n) === 'newAgent.tab.resume')
  const newTab = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.role === 'tab' && textOf(n) === 'newAgent.tab.new')
  resumeTab.props.onClick()
  dlg.render()
  newTab.props.onClick()
  dlg.render()
  const triggerAfterTab = findEl(dlg.getTree(), (n) => n.props?.['data-listbox'] === true && n.props?.id === 'new-agent-model-select')
  assert.ok(textOf(triggerAfterTab).includes('Opus'), 'switching to Resume and back must preserve selected model')

  // C11: switch kind to codex while codex fetch is pending -> Opus is cleared immediately & trigger shows fetching!
  const codexBtn = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.title === 'newAgent.kind.codex')
  codexBtn.props.onClick()
  dlg.render()
  const triggerPending = findEl(dlg.getTree(), (n) => n.props?.['data-listbox'] === true && n.props?.id === 'new-agent-model-select')
  assert.equal(textOf(triggerPending), 'newAgent.modelFetching')
  const pendingMenuLabels = triggerPending.props.options.map((it) => it.text)
  assert.ok(!pendingMenuLabels.includes('Opus'), 'previous agent models must be cleared immediately on switch')

  dCodex.resolve({ models: [{ value: 'gpt-5.3-codex', label: 'GPT-5.3 Codex' }], source: 'detected', can_refresh: true })
  await flush()
  dlg.render()
  dlg.unmount()
}

// --- Test 6: C58 tmux running exclusion, C60 scopeRepo chip, C62 no_python3 & warnings ---
{
  let openedPane = null
  const tSess = {
    id: 's-t58',
    host_id: 51,
    host_name: 'tmux-host',
    state: 'running',
    persistence: 'tmux',
    mux_session: 'main',
    meta: { t: 'tmux', workspaces: [{ agents: [{ pane_id: '%7', session: '11111111-1111-4111-8111-111111111111', cwd: '/srv/repo' }] }] },
  }
  let searchMode = 'ok'
  globalThis.__uxWorktrees = async () => ({
    repo: true,
    worktrees: [{ path: '/srv/repo' }, { path: '/srv/repo-wt2' }],
  })
  const dlg = mount(
    {
      sessions: [tSess],
      onDone: () => {
        throw new Error('must not start duplicate process for running tmux session')
      },
      onOpen: (s, pane) => {
        openedPane = { sid: s.id, pane }
      },
      onClose: () => {},
    },
    async (_m, p) => {
      if (p === '/api/hosts') return []
      if (p.includes('/agent-models')) return { models: [], source: 'none', can_refresh: false }
      if (p.includes('/agent-sessions')) {
        if (searchMode === 'no_python3') throw new FakeApiError('no_python3', 'python3 missing')
        if (searchMode === 'warn') return { sessions: [], warnings: [{ kind: 'codex', code: 'db_error' }] }
        return {
          sessions: [
            { id: '11111111-1111-4111-8111-111111111111', kind: 'claude', dir: '/srv/repo', modified: Date.now(), title: 'Active tmux task' },
            { id: '22222222-2222-4222-8222-222222222222', kind: 'claude', dir: '/srv/repo', modified: Date.now() - 60000, title: 'Closed task' },
          ],
        }
      }
      return {}
    },
  )
  await flush()
  dlg.render()

  // Switch to History tab
  const resumeTab = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.role === 'tab' && textOf(n) === 'newAgent.tab.resume')
  resumeTab.props.onClick()
  dlg.render()
  await flush()
  dlg.render()

  // Running conversations stay in the list marked "Running"; selecting & submitting opens its pane directly via onOpen!
  let rows = findAll(dlg.getTree(), (n) => n.type === 'button' && n.props?.role === 'option')
  assert.equal(rows.length, 2)
  assert.ok(textOf(rows[0]).includes('Active tmux task'))
  assert.ok(textOf(rows[0]).includes('newAgent.history.runningPill'))
  rows[0].props.onClick()
  dlg.render()
  await findEl(dlg.getTree(), (n) => n.type === 'form').props.onSubmit({ preventDefault: () => {} })
  assert.deepEqual(openedPane, { sid: 's-t58', pane: '%7' })

  // C62 (a): no_python3 shows install hint instead of noClosed!
  searchMode = 'no_python3'
  const searchBox = findEl(dlg.getTree(), (n) => n.type === 'input' && n.props?.type === 'text')
  searchBox.props.onChange({ target: { value: 'probe' } })
  dlg.render()
  await new Promise((r) => setTimeout(r, 260))
  await flush()
  dlg.render()
  const txtNoPy = textOf(dlg.getTree())
  assert.ok(txtNoPy.includes('newAgent.searchNoPython3'), 'missing python3 must show explicit error')
  assert.ok(txtNoPy.includes('apt install python3'), 'missing python3 must show install command')
  assert.ok(!txtNoPy.includes('newAgent.noClosed'), 'must not claim no closed conversations when python3 is missing')

  // C62 (b): DB read warning shows warning banner and does NOT claim noClosed!
  searchMode = 'warn'
  searchBox.props.onChange({ target: { value: '' } })
  dlg.render()
  await flush()
  dlg.render()
  const txtWarn = textOf(dlg.getTree())
  assert.ok(txtWarn.includes('newAgent.searchWarnDb'), 'DB read error must show warning')
  assert.ok(txtWarn.includes('newAgent.searchNoClosedWithWarn'), 'empty list with DB warning must not say noClosed')
  assert.ok(!txtWarn.includes('newAgent.noClosed'))
  dlg.unmount()
}

// --- Test 7: Review rework behavioral tests (items 3, 4, 6, 9) ---
{
  memStorage.clear()
  policy.writeRecentDirForHost(globalThis.__uxLocal, 61, '/srv/host-a')
  policy.writeRecentDirForHost(globalThis.__uxLocal, 62, '/srv/host-b')
  const sA = {
    id: 's-61',
    host_id: 61,
    host_name: 'host-a',
    state: 'running',
    persistence: 'herdr',
    meta: { t: 'herdr', workspaces: [] },
  }
  const sB = {
    id: 's-62',
    host_id: 62,
    host_name: 'host-b',
    state: 'running',
    persistence: 'herdr',
    meta: { t: 'herdr', workspaces: [] },
  }

  // (a) Item 3: unsaved input includes modified dir, preset model, worktree, fork; onGuardedClose opens Confirm;
  //     and herdr transitioning to reconnecting still enforces the same discard confirm!
  {
    let closed = false
    const props = { sessions: [sA], onDone: () => {}, onOpen: () => {}, onClose: () => (closed = true) }
    const dlg = mount(props, async (_m, p) => {
      if (p === '/api/hosts') return []
      if (p.includes('/agent-models')) return { models: [{ value: 'opus', label: 'Opus' }], source: 'detected', can_refresh: false }
      return { sessions: [] }
    })
    await flush()
    dlg.render()

    // Clean initial state -> guard is false.
    assert.equal(findEl(dlg.getTree(), (n) => n.props?.role === 'dialog').props['data-guard'], false)

    // 1. Modified dir -> guard=true & onGuardedClose opens Confirm!
    findEl(dlg.getTree(), (n) => n.type === 'input' && n.props?.id === 'new-agent-dir-input').props.onChange({ target: { value: '/srv/custom-dir' } })
    dlg.render()
    const dlgAfterDir = findEl(dlg.getTree(), (n) => n.props?.role === 'dialog')
    assert.equal(dlgAfterDir.props['data-guard'], true, 'editing directory must enable close guard')
    assert.equal(typeof dlgAfterDir.props.onGuardedClose, 'function', 'Dialog must wire onGuardedClose')
    dlgAfterDir.props.onGuardedClose()
    dlg.render()
    assert.equal(closed, false)
    assert.ok(findEl(dlg.getTree(), (n) => n.props?.['data-confirm'] === true), 'onGuardedClose must open Confirm')
    findEl(dlg.getTree(), (n) => n.props?.['data-confirm'] === true).props.onClose()
    dlg.render()

    // Reset dir back -> guard=false again.
    findEl(dlg.getTree(), (n) => n.type === 'input' && n.props?.id === 'new-agent-dir-input').props.onChange({ target: { value: '/srv/host-a' } })
    dlg.render()
    assert.equal(findEl(dlg.getTree(), (n) => n.props?.role === 'dialog').props['data-guard'], false)

    // 2. Selecting preset model -> guard=true.
    const modelLb = () => findEl(dlg.getTree(), (n) => n.props?.['data-listbox'] === true && n.props?.id === 'new-agent-model-select')
    const opusItem = modelLb().props.options.find((it) => it.text === 'Opus')
    modelLb().props.onChange(opusItem.value)
    dlg.render()
    assert.equal(findEl(dlg.getTree(), (n) => n.props?.role === 'dialog').props['data-guard'], true, 'preset model selection must enable close guard')
    const defaultItem = modelLb().props.options.find((it) => it.value === '')
    modelLb().props.onChange(defaultItem.value)
    dlg.render()
    assert.equal(findEl(dlg.getTree(), (n) => n.props?.role === 'dialog').props['data-guard'], false)

    // 3. Checking worktree -> guard=true.
    const wtCb = findEl(dlg.getTree(), (n) => n.type === 'input' && n.props?.type === 'checkbox')
    wtCb.props.onChange({ target: { checked: true } })
    dlg.render()
    assert.equal(findEl(dlg.getTree(), (n) => n.props?.role === 'dialog').props['data-guard'], true, 'checking worktree must enable close guard')

    // 4. Sole herdr session enters reconnecting while user has unsaved input -> waiting dialog STILL guards & confirms!
    const sAReconnecting = { ...sA, state: 'reconnecting', meta: { t: 'herdr', lost: true, workspaces: [] } }
    dlg.render({ ...props, sessions: [sAReconnecting] })
    assert.ok(textOf(dlg.getTree()).includes('newAgent.herdrReconnecting'))
    const waitDlg = findEl(dlg.getTree(), (n) => n.props?.role === 'dialog')
    assert.equal(waitDlg.props['data-guard'], true, 'reconnecting wait dialog must preserve close guard')
    waitDlg.props.onGuardedClose()
    dlg.render()
    assert.equal(closed, false)
    assert.ok(findEl(dlg.getTree(), (n) => n.props?.['data-confirm'] === true), 'reconnecting wait dialog must show Confirm on close')
    dlg.unmount()
  }

  // (b) Item 4: switching host resets fork, worktree, worktreeBranch, picked, dir; KEEPS first & label!
  {
    const dlg = mount(
      { sessions: [sA, sB], onDone: () => {}, onOpen: () => {}, onClose: () => {} },
      async (_m, p) => {
        if (p === '/api/hosts') return []
        if (p.includes('/agent-models')) return { models: [], source: 'none', can_refresh: false }
        if (p.includes('/agent-sessions')) {
          return {
            sessions: [
              { id: '11111111-1111-4111-8111-111111111111', kind: 'claude', dir: '/srv/host-a', modified: Date.now(), title: 'Host A conv' },
            ],
          }
        }
        return {}
      },
    )
    await flush()
    dlg.render()

    // Enter label, worktree, worktreeBranch, first message on host A.
    const labelInput = findEl(dlg.getTree(), (n) => n.type === 'input' && n.props?.maxLength === 40)
    labelInput.props.onChange({ target: { value: 'My Task Name' } })
    const wtCb = findEl(dlg.getTree(), (n) => n.type === 'input' && n.props?.type === 'checkbox')
    wtCb.props.onChange({ target: { checked: true } })
    dlg.render()
    const wtBranch = findEl(dlg.getTree(), (n) => n.type === 'input' && n.props?.maxLength === 120)
    wtBranch.props.onChange({ target: { value: 'feat/host-a' } })
    const ta = findEl(dlg.getTree(), (n) => n.type === 'textarea')
    ta.props.onChange({ target: { value: 'Keep this first prompt' } })
    dlg.render()

    // Switch to History tab, pick a conversation, and click Copy & resume!
    findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.role === 'tab' && textOf(n) === 'newAgent.tab.resume').props.onClick()
    dlg.render()
    await flush()
    dlg.render()
    const row = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.role === 'option')
    row.props.onClick()
    dlg.render()
    const copyBtn = findEl(dlg.getTree(), (n) => n.type === 'button' && textOf(n) === 'newAgent.history.copyResume')
    copyBtn.props.onClick()
    dlg.render()
    assert.equal(findEl(dlg.getTree(), (n) => n.props?.role === 'dialog').props['data-guard'], true, 'entering copy & resume must enable close guard')

    // Switch target session via footer target Menu to host B (s-62)!
    const targetMenu = findAll(dlg.getTree(), (n) => n.props?.['data-menu'] === true).at(-1)
    const menuItems = targetMenu.props['data-items']()
    menuItems.find((it) => it.label.includes('host-b')).onSelect()
    dlg.render()
    await flush()
    dlg.render()

    // Fork mode must be reset on host switch (copyResume button is back, copyStart is not active)!
    assert.ok(findEl(dlg.getTree(), (n) => n.type === 'button' && textOf(n) === 'newAgent.history.copyResume'), 'fork must reset when switching host')

    // Switch back to New tab: worktree unchecked, dir reset to host B, label & first PRESERVED!
    findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.role === 'tab' && textOf(n) === 'newAgent.tab.new').props.onClick()
    dlg.render()
    assert.equal(findEl(dlg.getTree(), (n) => n.type === 'input' && n.props?.id === 'new-agent-dir-input').props.value, '/srv/host-b')
    assert.equal(findEl(dlg.getTree(), (n) => n.type === 'input' && n.props?.type === 'checkbox').props.checked, false, 'worktree must reset when switching host')
    assert.equal(findEl(dlg.getTree(), (n) => n.type === 'input' && n.props?.maxLength === 40).props.value, 'My Task Name', 'label must be preserved across host switch')
    assert.equal(findEl(dlg.getTree(), (n) => n.type === 'textarea').props.value, 'Keep this first prompt', 'first message must be preserved across host switch')
    dlg.unmount()
  }

  // (c) Item 6: transient search failure (ssh_channels_busy) preserves existing pool & picked selection!
  {
    let failNext = false
    let returnNew = false
    const dlg = mount(
      { sessions: [sA], onDone: () => {}, onOpen: () => {}, onClose: () => {} },
      async (_m, p) => {
        if (p === '/api/hosts') return []
        if (p.includes('/agent-models')) return { models: [], source: 'none', can_refresh: false }
        if (p.includes('/agent-sessions')) {
          if (failNext) throw new FakeApiError('ssh_channels_busy', 'busy')
          if (returnNew) {
            return {
              sessions: [
                { id: '33333333-3333-4333-8333-333333333333', kind: 'claude', dir: '/srv/host-a', modified: Date.now(), title: 'Refreshed conv' },
              ],
            }
          }
          return {
            sessions: [
              { id: '11111111-1111-4111-8111-111111111111', kind: 'claude', dir: '/srv/host-a', modified: Date.now(), title: 'Kept conv' },
            ],
            warnings: [{ kind: 'codex', code: 'timeout' }],
          }
        }
        return {}
      },
    )
    await flush()
    dlg.render()
    findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.role === 'tab' && textOf(n) === 'newAgent.tab.resume').props.onClick()
    dlg.render()
    await flush()
    dlg.render()

    // Select the first conversation.
    const row1 = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.role === 'option')
    row1.props.onClick()
    dlg.render()
    assert.equal(findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.role === 'option').props['aria-selected'], true)

    // The same list read again, and failing with ssh_channels_busy: list and selection stay, with the error shown.
    failNext = true
    findEl(dlg.getTree(), (n) => n.type === 'button' && textOf(n) === 'newAgent.history.reloadWarn').props.onClick()
    dlg.render()
    await new Promise((r) => setTimeout(r, 30))
    await flush()
    dlg.render()
    assert.ok(textOf(dlg.getTree()).includes('newAgent.searchFailed'), 'transient failure must show error notice')
    const keptRow = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.role === 'option')
    assert.ok(keptRow && textOf(keptRow).includes('Kept conv'), 'transient failure must preserve the list')
    assert.equal(keptRow.props['aria-selected'], true, 'transient failure must preserve selected conversation')

    // Another search that fails: what was found before is not shown as its matches.
    const searchInputEl = findEl(dlg.getTree(), (n) => n.type === 'input' && n.props?.type === 'text')
    searchInputEl.props.onChange({ target: { value: 'conv' } })
    dlg.render()
    await new Promise((r) => setTimeout(r, 260))
    await flush()
    dlg.render()
    assert.ok(textOf(dlg.getTree()).includes('newAgent.searchFailed'), 'failed search must show error notice')
    assert.ok(!textOf(dlg.getTree()).includes('Kept conv'), 'failed search must not show the previous list as its matches')
    assert.ok(!textOf(dlg.getTree()).includes('newAgent.noMatch'), 'failed search must not say there is no match')

    // Click Retry and succeed -> list updates to new results!
    failNext = false
    returnNew = true
    findEl(dlg.getTree(), (n) => n.type === 'button' && textOf(n) === 'common.retry').props.onClick()
    dlg.render()
    await new Promise((r) => setTimeout(r, 260))
    await flush()
    dlg.render()
    const newRow = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.role === 'option')
    assert.ok(newRow && textOf(newRow).includes('Refreshed conv'), 'successful refresh must update list')
    dlg.unmount()
  }

  // (d) Item 9: OpenCode tmux pane with empty session ID flags same-dir history as maybeRunning and does NOT auto-jump to a possibly wrong pane!
  {
    let opened = null
    let resumedPayload = null
    const ocTmux = {
      id: 's-oc-tmux',
      host_id: 71,
      host_name: 'oc-box',
      state: 'running',
      persistence: 'tmux',
      mux_session: 'oc-work',
      meta: {
        t: 'tmux',
        workspaces: [{ agents: [{ pane_id: '%5', agent: 'opencode', cwd: '/srv/oc-repo', session: '' }] }],
      },
    }
    const dlg = mount(
      {
        sessions: [ocTmux],
        onDone: () => {},
        onOpen: (s, pane) => {
          opened = { sid: s.id, pane }
        },
        onClose: () => {},
      },
      async (m, p, body) => {
        if (p === '/api/hosts') return []
        if (p.includes('/agent-models')) return { models: [], source: 'none', can_refresh: false }
        if (p.includes('/agent-sessions/preview')) {
          return { found: true, id: 'ses_e79a6b922ffefvqldnQZeW0t7K', kind: 'opencode', dir: '/srv/oc-repo', dir_exists: true, tail: [] }
        }
        if (p.includes('/agent-sessions')) {
          return {
            sessions: [
              { id: 'ses_e79a6b922ffefvqldnQZeW0t7K', kind: 'opencode', dir: '/srv/oc-repo', modified: Date.now(), title: 'OpenCode active task' },
            ],
          }
        }
        if (m === 'POST' && p.endsWith('/agents')) {
          resumedPayload = body
          return { tmux: 'oc-resumed', pane: '%9' }
        }
        if (m === 'POST' && p === '/api/sessions') return { id: 's-new-oc', host_id: 71, persistence: 'tmux', mux_session: 'oc-resumed' }
        return {}
      },
    )
    await flush()
    dlg.render()
    findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.role === 'tab' && textOf(n) === 'newAgent.tab.resume').props.onClick()
    dlg.render()
    await flush()
    dlg.render()

    const ocRow = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.role === 'option')
    assert.ok(ocRow, 'same-dir OpenCode history should stay visible with maybeRunning badge')
    assert.ok(textOf(ocRow).includes('newAgent.maybeRunning'), 'must label same-dir OpenCode as maybeRunning')
    ocRow.props.onClick()
    dlg.render()
    assert.ok(textOf(dlg.getTree()).includes('newAgent.maybeRunningHint'), 'selecting maybeRunning OpenCode must show explanation hint')
    const submitBtn = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.type === 'submit')
    assert.ok(textOf(submitBtn).includes('newAgent.resume'), 'uncertain OpenCode match must NOT pretend to open exact pane')
    await findEl(dlg.getTree(), (n) => n.type === 'form').props.onSubmit({ preventDefault: () => {} })
    assert.equal(opened, null, 'must NOT blindly jump to uncertain OpenCode pane')
    // (It may be the one running: asked first, so that one conversation is not run twice unknowingly.)
    assert.equal(resumedPayload, null, 'must ask before resuming a conversation that may be running')
    dlg.render()
    const goOn = findEl(dlg.getTree(), (n) => n.type === 'button' && textOf(n) === 'newAgent.history.continueAnyway')
    assert.ok(goOn, 'must offer to continue anyway')
    goOn.props.onClick()
    await flush()
    assert.equal(opened, null, 'continuing must not jump to the uncertain pane either')
    assert.equal(resumedPayload?.resume, 'ses_e79a6b922ffefvqldnQZeW0t7K', 'must resume the selected conversation instead of jumping to wrong pane')
    dlg.unmount()
  }
}

// ============================================================================
// Static wiring & i18n checks (C01, C02, C04, C05, C16, C17, C59, C61)
// ============================================================================
{
  const chatSrc = readSrc('../src/pages/AgentsChat.tsx')
  const uiSrc = readSrc('../src/components/ui.tsx')
  const i18nSrc = readSrc('../src/i18n.ts')

  // Item 3: Dialog onGuardedClose wired to Esc, backdrop, and spring-back sheet drag
  assert.match(uiSrc, /onGuardedClose\?: \(\) => void/)
  assert.match(uiSrc, /if \(props\.guard\) \{\s*props\.onGuardedClose\?\.\(\)/)
  assert.match(uiSrc, /if \(springRef\.current\) \{\s*back\(\)\s*closeRef\.current\(\)/)

  // C01 & C02 wiring
  assert.match(chatSrc, /pickHerdrReadyHosts/)
  assert.match(chatSrc, /agents\.openHerdr/)
  assert.match(chatSrc, /agents\.reopenFailed/)
  assert.match(chatSrc, /agents\.pickReopenHostTitle/)

  // C04 mobile empty-tmux CTA wiring
  assert.match(chatSrc, /agents-phone-no-agents/)
  assert.match(chatSrc, /const hasAnyAgent = useMemo\(\(\) => entries\.some\(\(e\) => !!e\.row\), \[entries\]\)/)

  // C05 separate waiting vs unseen pills in PhoneList
  assert.match(chatSrc, /agents\.unseenCount/)
  assert.match(chatSrc, /agents\.unseenAria/)

  // C16 & C17 arriving Map, started() focus guard, ForkDialog origin, draft migration & non-hijacking toast
  assert.match(chatSrc, /useState<Map<string, ArrivingAgentState<SessionInfo>>>\(\(\) => new Map\(\)\)/)
  assert.match(chatSrc, /forStarted: true/)
  assert.match(chatSrc, /originFocusedKey: f\.key/)
  assert.match(chatSrc, /findArrivingEntry\(entries, item\)/)
  assert.match(chatSrc, /shouldAutoFocusArriving\(/)
  assert.match(chatSrc, /newAgent\.arrivedToast/)
  assert.match(chatSrc, /newAgent\.arrivedGo/)

  // C59, C61 & Item 9 accurate zh + en copy
  assert.match(i18nSrc, /'newAgent\.open': '已在运行，选中后点下方按钮切过去'/)
  assert.match(i18nSrc, /'newAgent\.open': 'Running · select to switch'/)
  assert.match(i18nSrc, /'newAgent\.maybeRunning': '可能运行中'/)
  assert.match(i18nSrc, /'newAgent\.maybeRunning': 'May be running'/)
  assert.match(i18nSrc, /'newAgent\.searchPlaceholder': '搜索标题、消息、目录或编号'/)
  assert.match(i18nSrc, /'newAgent\.searchPlaceholder': 'Search title, messages, folder, or ID'/)
}

console.log('ux12 first-agent (all 24 items): all tests passed')
