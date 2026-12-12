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
  const sess30 = { id: 's30', host_id: 30, persistence: 'herdr', meta: { t: 'herdr', workspaces: [] } }
  assert.equal(policy.computeHostDefaultDir(sess10, store), '/srv/host10-app')
  assert.equal(policy.computeHostDefaultDir(sess20, store), '/work/tmux-proj')
  assert.equal(policy.computeHostDefaultDir(sess30, store), '~/')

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
    'const useEffect = (...a) => globalThis.__uxReact.useEffect(...a), useMemo = (...a) => globalThis.__uxReact.useMemo(...a), useRef = (...a) => globalThis.__uxReact.useRef(...a), useState = (...a) => globalThis.__uxReact.useState(...a);\n',
  )
  .replace(
    /^import \{[^}]+\} from 'lucide-react'\r?\n/m,
    'const Bot = () => null, Check = () => null, ChevronDown = () => null, Copy = () => null, Download = () => null, Folder = () => null, GitFork = () => null, History = () => null, RefreshCw = () => null, RotateCw = () => null, Search = () => null, X = () => null;\n',
  )
  .replace(
    /^import \{[^}]+\} from '\.\.\/api'\r?\n/m,
    'const api = (...a) => globalThis.__uxApi(...a), ApiError = globalThis.__uxApiError, errorText = (e) => e?.message || String(e);\n',
  )
  .replace(/^import \{[^}]+\} from '\.\.\/i18n'\r?\n/m, 'const formatShortDate = (ms) => String(ms), t = (k, p) => p ? `${k}:${JSON.stringify(p)}` : k;\n')
  .replace(
    /^import \{[^}]+\} from '\.\.\/components\/ui'\r?\n/m,
    'const Confirm = (p) => React.createElement("div", { "data-confirm": true, ...p }), copyText = async () => true, Dialog = (p) => React.createElement("div", { role: "dialog", "data-guard": !!p.guard, onClose: p.onClose }, p.children), Menu = ({ button, items }) => React.createElement("div", { "data-menu": true, "data-items": items }, button(false, () => {}));\n',
  )
  .replace(/^import \{ HerdrInstallDialog \} from '\.\.\/components\/HerdrInstallDialog'\r?\n/m, 'const HerdrInstallDialog = () => null;\n')
  .replace(/^import \{ LlmProviderIcon \} from '\.\.\/components\/LlmProviderIcon'\r?\n/m, 'const LlmProviderIcon = () => null;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/lib\/llmProviders'\r?\n/m, 'const inferModelProvider = () => null, resolveModelProvider = () => null;\n')
  .replace(/^import \{ local \} from '\.\.\/storage'\r?\n/m, 'const local = globalThis.__uxLocal;\n')
  .replace(/^import \{ AgentGlyph \} from '\.\/agentIcons'\r?\n/m, 'const AgentGlyph = () => null;\n')
  .replace(/^import \{ paneName \} from '\.\/agents'\r?\n/m, 'const paneName = () => "";\n')
  .replace(/^import \{ RemoteDirPickerDialog \} from '\.\/RemoteDirPickerDialog'\r?\n/m, 'const RemoteDirPickerDialog = () => null;\n')
  .replace(/^import \{ WorktreePickerDialog \} from '\.\/WorktreePickerDialog'\r?\n/m, 'const WorktreePickerDialog = () => null;\n')
  .replace(
    /^import \{[^}]+\} from '\.\/worktreeCache'\r?\n/m,
    'const fetchHostWorktrees = (...a) => globalThis.__uxWorktrees(...a), recordCreatedWorktree = () => {};\n',
  )
  .replace(
    /^import \{[^}]+\} from '\.\/worktreeLogic'\r?\n/m,
    'const computeScopeDirs = (dir, wt) => (wt?.repo && wt.worktrees?.length ? wt.worktrees.map((w) => w.path) : [dir]);\n',
  )
  .replace(
    /^import \{[\s\S]*?\} from '\.\/newAgentPolicy'\r?\n/m,
    'const { AGENT_INSTALL_GUIDES, agentModelFlightKey, AgentModelFlightTracker, agentSupportsStartupModel, classifyNewAgentSessions, collectRunningAgentSessions, computeHostDefaultDir, computeHostDirs, isBadFolderFormatError, isReadyHerdrMeta, isValidAgentDir, isValidStartupModel, modelRefreshErrorKey, pickDefaultAgentKind, readLastKindForHost, resolveHostAgentKinds, shouldAutoFetchAgentModels, STARTABLE_AGENT_KINDS, writeLastKindForHost, writeRecentDirForHost } = globalThis.__uxPolicy;\n',
  )
  .replace(/^import \{ pickInstallHerdrTarget \} from '\.\/accessHint'\r?\n/m, 'const { pickInstallHerdrTarget } = globalThis.__uxAccessHint;\n')
  .replace(/^import \{ normalizeSendText \} from '\.\/sendText'\r?\n/m, 'const normalizeSendText = (s) => s;\n')
  .replace(
    /^import \{ resolveInitialAgentSession \} from '\.\.\/paletteLogic'\r?\n/m,
    'const resolveInitialAgentSession = (opts) => ({ sid: opts?.herdrs?.[0]?.id || "" });\n',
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
  assert.equal(textOf(staticBox), 'gpu-node')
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
  const sel = findEl(dlg.getTree(), (n) => n.type === 'select')
  assert.ok(sel)
  sel.props.onChange({ target: { value: 's-12' } })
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
  const selAfter = findEl(dlg.getTree(), (n) => n.type === 'select')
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
  const menu = findEl(dlg.getTree(), (n) => n.props?.['data-menu'] === true)
  const customItem = menu.props['data-items']().find((it) => it.label === 'newAgent.modelCustom')
  customItem.onSelect()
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
  assert.ok(retryBtn && textOf(retryBtn).includes('newAgent.modelRetry'), 'must keep retry button visible on load failure')

  // Click Retry -> succeeds and loads Opus!
  retryBtn.props.onClick()
  dlg.render()
  await flush()
  dlg.render()
  const menuItems1 = findEl(dlg.getTree(), (n) => n.props?.['data-menu'] === true).props['data-items']()
  const opusItem = menuItems1.find((it) => it.label === 'Opus')
  assert.ok(opusItem, 'retry must load Claude models')
  opusItem.onSelect()
  dlg.render()

  // C14: switch to Resume tab and back to New tab -> Opus stays selected!
  const resumeTab = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.role === 'tab' && textOf(n) === 'newAgent.tab.resume')
  const newTab = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.role === 'tab' && textOf(n) === 'newAgent.tab.new')
  resumeTab.props.onClick()
  dlg.render()
  newTab.props.onClick()
  dlg.render()
  const triggerAfterTab = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.id === 'new-agent-model-select')
  assert.ok(textOf(triggerAfterTab).includes('Opus'), 'switching to Resume and back must preserve selected model')

  // C11: switch kind to codex while codex fetch is pending -> Opus is cleared immediately & trigger shows fetching!
  const codexBtn = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.title === 'newAgent.kind.codex')
  codexBtn.props.onClick()
  dlg.render()
  const triggerPending = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.id === 'new-agent-model-select')
  assert.equal(textOf(triggerPending), 'newAgent.modelFetching')
  const pendingMenuLabels = findEl(dlg.getTree(), (n) => n.props?.['data-menu'] === true).props['data-items']().map((it) => it.label)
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

  // Switch to Resume tab
  const resumeTab = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.role === 'tab' && textOf(n) === 'newAgent.tab.resume')
  resumeTab.props.onClick()
  dlg.render()
  await flush()
  dlg.render()

  // C58: With closedOnly=true, Active tmux task MUST be excluded!
  let rows = findAll(dlg.getTree(), (n) => n.type === 'button' && n.props?.role === 'option')
  assert.equal(rows.length, 1)
  assert.ok(textOf(rows[0]).includes('Closed task'))

  // Uncheck closedOnly -> Active tmux task appears; double-clicking opens its tmux pane via onOpen!
  const closedCb = findEl(dlg.getTree(), (n) => n.type === 'input' && n.props?.type === 'checkbox')
  closedCb.props.onChange({ target: { checked: false } })
  dlg.render()
  rows = findAll(dlg.getTree(), (n) => n.type === 'button' && n.props?.role === 'option')
  assert.equal(rows.length, 2)
  await rows[0].props.onDoubleClick()
  assert.deepEqual(openedPane, { sid: 's-t58', pane: '%7' })

  // C60: Toggle scope from All folders -> multi-worktree repo shows newAgent.scopeRepo!
  const scopeBtn = findEl(dlg.getTree(), (n) => n.type === 'button' && textOf(n).includes('newAgent.scopeAll'))
  scopeBtn.props.onClick()
  dlg.render()
  await flush()
  dlg.render()
  assert.ok(textOf(dlg.getTree()).includes('newAgent.scopeRepo'), 'multi-worktree scope chip must say Current repo')

  // C62 (a): no_python3 shows install hint instead of noClosed!
  searchMode = 'no_python3'
  const scopeBtn2 = findEl(dlg.getTree(), (n) => n.type === 'button' && textOf(n).includes('newAgent.scopeRepo'))
  scopeBtn2.props.onClick()
  dlg.render()
  await flush()
  dlg.render()
  const txtNoPy = textOf(dlg.getTree())
  assert.ok(txtNoPy.includes('newAgent.searchNoPython3'), 'missing python3 must show explicit error')
  assert.ok(txtNoPy.includes('apt install python3'), 'missing python3 must show install command')
  assert.ok(!txtNoPy.includes('newAgent.noClosed'), 'must not claim no closed conversations when python3 is missing')

  // C62 (b): DB read warning shows warning banner and does NOT claim noClosed!
  searchMode = 'warn'
  const retrySearchBtn = findEl(dlg.getTree(), (n) => n.type === 'button' && textOf(n) === 'common.retry')
  retrySearchBtn.props.onClick()
  dlg.render()
  await flush()
  dlg.render()
  const txtWarn = textOf(dlg.getTree())
  assert.ok(txtWarn.includes('newAgent.searchWarnDb'), 'DB read error must show warning')
  assert.ok(txtWarn.includes('newAgent.searchNoClosedWithWarn'), 'empty list with DB warning must not say noClosed')
  assert.ok(!txtWarn.includes('newAgent.noClosed'))
  dlg.unmount()
}

// ============================================================================
// Static wiring & i18n checks (C01, C02, C04, C05, C16, C17, C59, C61)
// ============================================================================
{
  const chatSrc = readSrc('../src/pages/AgentsChat.tsx')
  const i18nSrc = readSrc('../src/i18n.ts')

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

  // C16 & C17 arriving matching, draft migration & non-hijacking toast
  assert.match(chatSrc, /findArrivingEntry\(entries, arriving\)/)
  assert.match(chatSrc, /shouldAutoFocusArriving\(/)
  assert.match(chatSrc, /newAgent\.arrivedToast/)
  assert.match(chatSrc, /newAgent\.arrivedGo/)

  // C59 & C61 accurate zh + en copy
  assert.match(i18nSrc, /'newAgent\.open': '已在运行，选中后点下方按钮切过去'/)
  assert.match(i18nSrc, /'newAgent\.open': 'Running · select to switch'/)
  assert.match(i18nSrc, /'newAgent\.searchPlaceholder': '搜索标题、首条消息、目录、智能体或对话 ID'/)
  assert.match(i18nSrc, /'newAgent\.searchPlaceholder': 'Search title, first message, folder, agent, or ID…'/)
}

console.log('ux12 first-agent (all 24 items): all tests passed')
