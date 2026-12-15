// Behavioral reproduction & verification tests for all 13 frontend findings
// from the second Codex review (.brief/review2.txt):
// P2-1, P2-2, P2-3, P2-4, P2-5, P2-6, P2-7, P2-8, P2-9, P3-1, P3-2, P3-3, P3-4.
//
// Loads real TypeScript policy modules AND real React components
// (QuickNewOverlay, NewAgentDialog) with a real hook runner — zero source-code
// regex assertions.

import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

function transpileDataUrl(src, jsx = false) {
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(jsx ? { jsx: ts.JsxEmit.React } : {}),
    },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

// Load real pure modules
const quickPolicy = await import(transpileDataUrl(readSrc('../src/terminal/quickNewPolicy.ts')))
const newAgentPolicy = await import(transpileDataUrl(readSrc('../src/terminal/newAgentPolicy.ts')))
const sideStateUrl = transpileDataUrl(readSrc('../src/terminal/sideState.ts'))
const paletteLogic = await import(
  transpileDataUrl(readSrc('../src/paletteLogic.ts').replace(/from\s+['"]\.\/terminal\/sideState['"]/, `from '${sideStateUrl}'`)),
)
const openPickerLogic = await import(transpileDataUrl(readSrc('../src/terminal/openPickerLogic.ts')))
const accessHint = await import(transpileDataUrl(readSrc('../src/terminal/accessHint.ts')))

class FakeApiError extends Error {
  constructor(code, message, extra = {}, status = 400) {
    super(message || code)
    this.code = code
    this.human = message || code
    this.extra = extra
    this.status = status
  }
}

// Shared controllable runtime environment for mounted components
const env = {
  authGeneration: 1,
  authListeners: new Set(),
  storage: new Map(),
  api: async () => ({}),
  createMuxSession: async () => ({}),
  runningSessions: [],
  navigated: [],
  toasts: [],
  events: [],
  react: null,
}

globalThis.__r6 = env
globalThis.__r6ApiError = FakeApiError
globalThis.__r6QuickPolicy = quickPolicy
const fastReconcile = (opts) => newAgentPolicy.reconcileUncertainNewAgent({ ...opts, delayMs: 1 })
globalThis.__r6NewAgentPolicy = { ...newAgentPolicy, reconcileUncertainNewAgent: fastReconcile }
globalThis.__r6PaletteLogic = paletteLogic
globalThis.__r6OpenPickerLogic = openPickerLogic
globalThis.__r6AccessHint = accessHint
globalThis.__r6Local = {
  get: (k) => env.storage.get(k) ?? null,
  set: (k, v) => env.storage.set(k, String(v)),
  del: (k) => env.storage.delete(k),
}
globalThis.React = {
  createElement: (type, props, ...children) => {
    const flat = children.flat(Infinity)
    if (typeof type === 'function') return type({ ...(props ?? {}), children: flat })
    return { type, props: props ?? {}, children: flat }
  },
  Fragment: Symbol('Fragment'),
}
const winListeners = new Map()
globalThis.window = {
  setTimeout: (fn, ms) => setTimeout(fn, Math.min(Number(ms) || 0, 5)),
  clearTimeout: (id) => clearTimeout(id),
  addEventListener: (t, fn) => {
    if (!winListeners.has(t)) winListeners.set(t, new Set())
    winListeners.get(t).add(fn)
  },
  removeEventListener: (t, fn) => winListeners.get(t)?.delete(fn),
  dispatchEvent: (ev) => {
    env.events.push(ev?.type || String(ev))
    const set = winListeners.get(ev?.type)
    if (set) for (const fn of [...set]) fn(ev)
    return true
  },
  matchMedia: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
}
globalThis.requestAnimationFrame = (fn) => fn()
globalThis.document = { activeElement: null, body: {}, documentElement: {} }
if (!globalThis.Event) {
  globalThis.Event = class Event {
    constructor(type) { this.type = type }
  }
}

// Compile real QuickNewOverlay.tsx
const patchedQuickNew = readSrc('../src/terminal/QuickNewOverlay.tsx')
  .replace(
    /^import \{[^}]+\} from 'react'\r?\n/m,
    'const useCallback = (...a) => globalThis.__r6.react.useCallback(...a), useEffect = (...a) => globalThis.__r6.react.useEffect(...a), useMemo = (...a) => globalThis.__r6.react.useMemo(...a), useRef = (...a) => globalThis.__r6.react.useRef(...a), useState = (...a) => globalThis.__r6.react.useState(...a);\n',
  )
  .replace(/^import \{[^}]+\} from 'lucide-react'\r?\n/m, 'const AlertTriangle=()=>null, Check=()=>null, ChevronLeft=()=>null, ChevronRight=()=>null, Copy=()=>null, SlidersHorizontal=()=>null, SquareTerminal=()=>null, X=()=>null;\n')
  .replace(
    /^import \{[^}]+\} from '\.\.\/api'\r?\n/m,
    'const api = (...a) => globalThis.__r6.api(...a), ApiError = globalThis.__r6ApiError, authGen = () => globalThis.__r6.authGeneration, errorText = (e) => e?.message || String(e), onAuthChange = (f) => { globalThis.__r6.authListeners.add(f); return () => globalThis.__r6.authListeners.delete(f); };\n',
  )
  .replace(
    /^import \{[^}]+\} from '\.\.\/connect'\r?\n/m,
    'const createMuxSession = (...a) => globalThis.__r6.createMuxSession(...a), estimateSize = () => ({ cols: 120, rows: 36 });\n',
  )
  .replace(/^import \{[^}]+\} from '\.\.\/i18n'\r?\n/m, 'const t = (k, p) => p ? `${k}:${JSON.stringify(p)}` : k;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/router'\r?\n/m, 'const navigate = (p) => globalThis.__r6.navigated.push(p), usePath = () => "/agents";\n')
  .replace(
    /^import \{[^}]+\} from '\.\.\/components\/ui'\r?\n/m,
    'const copyText = async () => true, Dialog = (p) => React.createElement("div", { role: "dialog", ...p }, p.children), keysInUse = () => true, useMedia = () => false, useToast = () => (m) => globalThis.__r6.toasts.push(m);\n',
  )
  .replace(/^import \{[^}]+\} from '\.\.\/prefs'\r?\n/m, 'const getPrefs = () => ({ keysFirst: "terminal" });\n')
  .replace(/^import \{[^}]+\} from '\.\.\/shown'\r?\n/m, 'const modalShown = () => false;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/storage'\r?\n/m, 'const local = globalThis.__r6Local;\n')
  .replace(/^import \{[^}]+\} from '\.\/agentIcons'\r?\n/m, 'const AgentGlyph = () => null;\n')
  .replace(/^import \{[^}]+\} from '\.\/agents'\r?\n/m, 'const useRunningSessions = () => ({ sessions: globalThis.__r6.runningSessions });\n')
  .replace(/^import \{[^}]+\} from '\.\/pageKeys'\r?\n/m, 'const onMac = () => false, takenFromTerminal = () => {};\n')
  .replace(/^import \{[^}]+\} from '\.\/openPickerLogic'\r?\n/m, 'const { resolveHostNewMuxOptions } = globalThis.__r6OpenPickerLogic;\n')
  .replace(
    /^import \{[\s\S]*?\} from '\.\/newAgentPolicy'\r?\n/m,
    'const { isBadFolderFormatError, isReadyHerdrMeta, isUncertainNewAgentError, isValidAgentDir, readLastKindForHost, reconcileUncertainNewAgent, shouldPreserveNewAgentKey, writeLastKindForHost, writeRecentDirForHost } = globalThis.__r6NewAgentPolicy;\n',
  )
  .replace(
    /^import \{[\s\S]*?\} from '\.\/quickNewPolicy'\r?\n/m,
    'const { buildQuickNewItems, buildQuickNewTargets, classifyLaunchDirError, decideQuickNewKey, formatQuickNewModel, formatShortQuickDir, isQuickNewDirBlocked, isQuickNewRowBlocked, pickInitialQuickNewItem, quickNewAriaKeyshortcuts, quickNewShortcutLabel, recordQuickNewTarget, resolveTerminalNoMuxPlan, stepQuickNewItem, stepQuickNewTarget } = globalThis.__r6QuickPolicy;\n',
  )

const quickNewMod = await import(transpileDataUrl(patchedQuickNew, true))

// Compile real NewAgentDialog (newAgent.tsx)
const patchedNewAgent = readSrc('../src/terminal/newAgent.tsx')
  .replace(
    /^import \{[^}]+\} from 'react'\r?\n/m,
    'const useEffect = (...a) => globalThis.__r6.react.useEffect(...a), useMemo = (...a) => globalThis.__r6.react.useMemo(...a), useRef = (...a) => globalThis.__r6.react.useRef(...a), useState = (...a) => globalThis.__r6.react.useState(...a);\n',
  )
  .replace(/^import \{[^}]+\} from 'lucide-react'\r?\n/m, 'const Bot=()=>null, Check=()=>null, ChevronDown=()=>null, Copy=()=>null, Download=()=>null, Folder=()=>null, GitFork=()=>null, History=()=>null, Plus=()=>null, RefreshCw=()=>null, RotateCw=()=>null, Search=()=>null, X=()=>null;\n')
  .replace(
    /^import \{[^}]+\} from '\.\.\/api'\r?\n/m,
    'const api = (...a) => globalThis.__r6.api(...a), ApiError = globalThis.__r6ApiError, authGen = () => globalThis.__r6.authGeneration, errorText = (e) => e?.message || String(e);\n',
  )
  .replace(/^import \{[^}]+\} from '\.\.\/connect'\r?\n/m, 'const createMuxSession = (...a) => globalThis.__r6.createMuxSession(...a);\n')
  .replace(/^import \{[^}]+\} from '\.\.\/i18n'\r?\n/m, 'const formatShortDate = (ms) => String(ms), t = (k, p) => p ? `${k}:${JSON.stringify(p)}` : k;\n')
  .replace(
    /^import \{[^}]+\} from '\.\.\/components\/ui'\r?\n/m,
    'const Confirm = (p) => React.createElement("div", { "data-confirm": true, ...p }), copyText = async () => true, Dialog = (p) => React.createElement("div", { role: "dialog", ...p }, p.children), Menu = ({ button, items }) => React.createElement("div", { "data-menu": true, "data-items": items }, button(false, () => {})), useToast = () => (m) => globalThis.__r6.toasts.push(m);\n',
  )
  .replace(/^import \{ HerdrInstallDialog \} from '\.\.\/components\/HerdrInstallDialog'\r?\n/m, 'const HerdrInstallDialog = () => null;\n')
  .replace(/^import \{ ListboxSelect[^}]*\} from '\.\.\/components\/ListboxSelect'\r?\n/m, 'const ListboxSelect = (p) => React.createElement("div", { "data-listbox": true, ...p });\n')
  .replace(/^import \{ LlmProviderIcon \} from '\.\.\/components\/LlmProviderIcon'\r?\n/m, 'const LlmProviderIcon = () => null;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/lib\/llmProviders'\r?\n/m, 'const inferModelProvider = () => null, resolveModelProvider = () => null;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/storage'\r?\n/m, 'const local = globalThis.__r6Local;\n')
  .replace(/^import \{ AgentGlyph \} from '\.\/agentIcons'\r?\n/m, 'const AgentGlyph = () => null;\n')
  .replace(/^import \{ paneName \} from '\.\/agents'\r?\n/m, 'const paneName = () => "";\n')
  .replace(/^import \{[^}]+\} from '\.\/muxIcons'\r?\n/m, 'const MuxBadge = () => null, SessionOptionRow = () => null;\n')
  .replace(/^import \{ sessionOptionLabel \} from '\.\/sessionName'\r?\n/m, 'const sessionOptionLabel = (s) => [s.host_name, s.display_name || s.mux_session, s.persistence].filter(Boolean).join(" · ");\n')
  .replace(/^import \{[^}]+\} from '\.\/openPickerLogic'\r?\n/m, 'const { hostMuxAvailability, resolveHostNewMuxOptions } = globalThis.__r6OpenPickerLogic;\n')
  .replace(/^import \{[^}]+\} from '\.\/sessionRenamePolicy'\r?\n/m, 'const isDuplicateMuxName = () => false, newSessionNameErrorKey = () => "", tmuxNormalizedPreview = () => null;\n')
  .replace(/^import \{ RemoteDirPickerDialog \} from '\.\/RemoteDirPickerDialog'\r?\n/m, 'const RemoteDirPickerDialog = () => null;\n')
  .replace(/^import \{ WorktreePickerDialog \} from '\.\/WorktreePickerDialog'\r?\n/m, 'const WorktreePickerDialog = () => null;\n')
  .replace(/^import \{[^}]+\} from '\.\/worktreeCache'\r?\n/m, 'const fetchHostWorktrees = async () => null, recordCreatedWorktree = () => {};\n')
  .replace(/^import \{[^}]+\} from '\.\/worktreeLogic'\r?\n/m, 'const computeScopeDirs = (dir) => [dir];\n')
  .replace(
    /^import \{[\s\S]*?\} from '\.\/newAgentPolicy'\r?\n/m,
    'const { AGENT_INSTALL_GUIDES, agentModelFlightKey, AgentModelFlightTracker, agentSupportsStartupModel, classifyNewAgentSessions, collectRunningAgentSessions, collectRunningOpenCodeDirs, computeHostDefaultDir, computeHostDirs, isBadFolderFormatError, isReadyHerdrMeta, isUncertainNewAgentError, isValidAgentDir, isValidStartupModel, matchRunningAgentSession, modelRefreshErrorKey, pickDefaultAgentKind, readLastKindForHost, reconcileUncertainNewAgent, resolveHostAgentKinds, resolveNewAgentDraft, shouldAutoFetchAgentModels, shouldPreserveNewAgentKey, STARTABLE_AGENT_KINDS, writeLastKindForHost, writeRecentDirForHost } = globalThis.__r6NewAgentPolicy;\n',
  )
  .replace(/^import \{ pickInstallHerdrTarget \} from '\.\/accessHint'\r?\n/m, 'const { pickInstallHerdrTarget } = globalThis.__r6AccessHint;\n')
  .replace(/^import \{ normalizeSendText \} from '\.\/sendText'\r?\n/m, 'const normalizeSendText = (s) => s;\n')
  .replace(/^import \{ resolveInitialAgentSession \} from '\.\.\/paletteLogic'\r?\n/m, 'const { resolveInitialAgentSession } = globalThis.__r6PaletteLogic;\n')
  .replace(
    /^import \{[^}]+\} from '\.\/quickNewPolicy'\r?\n/m,
    'const { formatQuickNewModel, formatShortQuickDir, mergePreflightAgents, recordQuickNewTarget } = globalThis.__r6QuickPolicy;\n',
  )
  .replace(/^import type \{[^}]+\} from '\.\/QuickNewOverlay'\r?\n/m, '')

const newAgentMod = await import(transpileDataUrl(patchedNewAgent, true))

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

function deferred() {
  let resolve, reject
  const promise = new Promise((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

async function flush(n = 12) {
  for (let i = 0; i < n; i++) await new Promise((r) => setTimeout(r, 4))
}

function mount(Component, initialProps) {
  let props = initialProps
  const slots = []
  let cursor = 0
  let pendingEffects = []
  let tree = null
  let unmounted = false
  const sameDeps = (a, b) => a && b && a.length === b.length && a.every((v, i) => Object.is(v, b[i]))
  const hooks = {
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
    useCallback: (fn, deps) => {
      const i = cursor++
      const prev = slots[i]
      if (!prev || !sameDeps(prev.deps, deps)) slots[i] = { kind: 'cb', deps, value: fn }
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
    if (unmounted) return tree
    if (nextProps) props = nextProps
    env.react = hooks
    for (let pass = 0; pass < 6; pass++) {
      cursor = 0
      pendingEffects = []
      tree = Component(props)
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
    unmounted = true
    for (const s of slots) if (s?.kind === 'effect' && typeof s.cleanup === 'function') s.cleanup()
  }
  render()
  return { render, unmount, getTree: () => tree }
}

function resetEnv() {
  env.authGeneration++
  env.storage.clear()
  env.runningSessions = []
  env.navigated.length = 0
  env.toasts.length = 0
  env.events.length = 0
  quickNewMod.clearQuickNewMemory()
  env.api = async () => ({})
  env.createMuxSession = async () => ({})
}

const failures = []
async function test(name, fn) {
  resetEnv()
  try {
    await fn()
    console.log(`PASS: ${name}`)
  } catch (err) {
    failures.push(`${name}: ${err?.message || err}`)
    console.log(`FAIL: ${name}: ${err?.message || err}`)
  }
}

const nowSec = Math.floor(Date.now() / 1000)

// ============================================================================
// P2-1: Retry after uncertain auto-created mux launch must reuse session + key
// ============================================================================
await test('P2-1: QuickNewOverlay reuses auto-created mux session and idempotency key on retry', async () => {
  const host = {
    id: 10,
    name: 'tmux-auto',
    capabilities: { tmux: 'installed', herdr: 'missing', agents: { codex: 'installed', claude: 'installed' }, checked_at: nowSec },
  }
  env.runningSessions = []
  let createdCount = 0
  const agentCalls = []
  env.createMuxSession = async () => {
    createdCount++
    return { id: `made${createdCount}`, host_id: 10, host_name: 'tmux-auto', state: 'running', persistence: 'tmux', mux_session: `corral-${createdCount}` }
  }
  env.api = async (method, url, body) => {
    if (method === 'GET' && url === '/api/hosts') return [host]
    if (method === 'POST' && url.endsWith('/agents')) {
      agentCalls.push({ url, body })
      if (agentCalls.length === 1) throw new FakeApiError('timeout', 'network timeout')
      return { pane: '%2', in_session: true }
    }
    if (method === 'POST' && url.endsWith('/agents/check')) {
      return { status: 'not_found' }
    }
    return {}
  }

  const ov = mount(quickNewMod.QuickNewOverlay, { onClose: () => {} })
  await flush()
  ov.render()

  // First click on Codex -> creates made1, /agents times out, auto-check returns not_found
  const codexBtn1 = findEl(ov.getTree(), (n) => n.type === 'button' && n.props?.id === 'qn-opt-codex')
  await codexBtn1.props.onClick()
  await flush()
  ov.render()
  assert.equal(createdCount, 1, 'first attempt creates made1')
  assert.equal(agentCalls.length, 1, 'first attempt calls /agents once')

  // Retry clicking Codex before session list refreshes -> MUST reuse made1 and SAME key!
  const codexBtn2 = findEl(ov.getTree(), (n) => n.type === 'button' && n.props?.id === 'qn-opt-codex')
  await codexBtn2.props.onClick()
  await flush()
  ov.render()
  assert.equal(createdCount, 1, `must NOT call createMuxSession a second time (got ${createdCount})`)
  assert.equal(agentCalls.length, 2, 'second attempt retries /agents')
  assert.equal(agentCalls[1].url, '/api/sessions/made1/agents', `retry must target made1, got ${agentCalls[1].url}`)
  assert.equal(agentCalls[1].body.key, agentCalls[0].body.key, 'retry must reuse the exact same idempotency key')
  ov.unmount()

  // Same retry reuse check for Terminal (6) on a host with no running mux
  createdCount = 0
  agentCalls.length = 0
  const ov2 = mount(quickNewMod.QuickNewOverlay, { onClose: () => {} })
  await flush()
  ov2.render()
  const termBtn1 = findEl(ov2.getTree(), (n) => n.type === 'button' && n.props?.id === 'qn-opt-terminal')
  await termBtn1.props.onClick()
  await flush()
  ov2.render()
  assert.equal(createdCount, 1, 'terminal first attempt creates made1')
  const termBtn2 = findEl(ov2.getTree(), (n) => n.type === 'button' && n.props?.id === 'qn-opt-terminal')
  await termBtn2.props.onClick()
  await flush()
  ov2.render()
  assert.equal(createdCount, 1, `terminal retry must NOT call createMuxSession a second time (got ${createdCount})`)
  assert.equal(agentCalls.length, 2, 'terminal retry calls /agents twice on same session')
  assert.equal(agentCalls[1].url, '/api/sessions/made1/agents')
  assert.equal(agentCalls[1].body.key, agentCalls[0].body.key, 'terminal retry must reuse same idempotency key')
  ov2.unmount()
})

// ============================================================================
// P2-2: More options must NOT carry Host B's directory onto Host A's session
// ============================================================================
await test('P2-2: More options from Host B (/project, no running mux) does not launch on Host A session', async () => {
  const hostA = {
    id: 1,
    name: 'host-a',
    capabilities: { herdr: 'installed', tmux: 'installed', agents: { claude: 'installed' }, checked_at: nowSec },
  }
  const hostB = {
    id: 2,
    name: 'host-b',
    capabilities: { herdr: 'missing', tmux: 'installed', agents: { claude: 'installed' }, checked_at: nowSec },
  }
  const sessA = {
    id: 's1',
    host_id: 1,
    host_name: 'host-a',
    state: 'running',
    persistence: 'herdr',
    meta: { t: 'herdr', workspaces: [] },
  }
  env.runningSessions = [sessA]
  quickPolicy.recordQuickNewTarget(globalThis.__r6Local, { hostId: 2, hostName: 'host-b', dir: '/project' }, 5000)

  const createdMuxHosts = []
  const launchedOn = []
  env.createMuxSession = async (opts) => {
    createdMuxHosts.push(opts.hostId)
    return { id: 's-b-new', host_id: opts.hostId, host_name: 'host-b', state: 'running', persistence: 'tmux', mux_session: 'work' }
  }
  env.api = async (method, url, body) => {
    if (method === 'GET' && url === '/api/hosts') return [hostA, hostB]
    if (method === 'POST' && url.endsWith('/agents')) {
      launchedOn.push({ url, body })
      return { pane: '%5', in_session: true }
    }
    return {}
  }

  // Open Quick-New (targets[0] is hostB /project because MRU is hostB and no currentCtx)
  const ov = mount(quickNewMod.QuickNewOverlay, { onClose: () => {} })
  await flush()
  ov.render()
  const moreBtn = findEl(ov.getTree(), (n) => n.type === 'button' && String(n.props?.className || '').includes('quick-new-more'))
  moreBtn.props.onClick()
  ov.unmount()

  const req = quickNewMod.takeFullNewAgentDialogRequest()
  assert.ok(req, 'More options must produce full dialog request')
  assert.equal(req.hostId, 2)
  assert.equal(req.dir, '/project')

  // Mount real NewAgentDialog with handed-off props
  const dlg = mount(newAgentMod.NewAgentDialog, {
    sessions: [sessA],
    initialHostId: req.hostId,
    initialHostName: req.hostName,
    initialSessionId: req.sessionId,
    initialDir: req.dir,
    initialKind: req.kind,
    lockHost: req.lockHost,
    initialLaunchInfo: req.launchInfo,
    onDone: () => {},
    onOpen: () => {},
    onClose: () => {},
  })
  await flush()
  dlg.render()

  // Submit form -> MUST create tmux on hostB (id 2), NEVER launch /project on hostA's s1!
  const form = findEl(dlg.getTree(), (n) => n.type === 'form')
  await form.props.onSubmit({ preventDefault() {} })
  await flush()
  assert.equal(launchedOn.length, 1, 'should launch 1 agent')
  assert.notEqual(launchedOn[0].url, '/api/sessions/s1/agents', 'must NEVER launch Host B dir /project on Host A session s1')
  assert.deepEqual(createdMuxHosts, [2], 'must create mux session on Host B (id 2)')
  assert.equal(launchedOn[0].body.dir, '/project')
  dlg.unmount()
})

// ============================================================================
// P2-3: Manually selected Codex from Quick-New must NOT be overwritten to Claude by stale host cache
// ============================================================================
await test('P2-3: More options preserves selected Codex despite stale host cache missing Codex', async () => {
  const staleAt = nowSec - 600
  const host = {
    id: 1,
    name: 'devbox',
    capabilities: { herdr: 'installed', agents: { claude: 'installed', codex: 'missing' }, checked_at: staleAt },
  }
  const sess = {
    id: 's1',
    host_id: 1,
    host_name: 'devbox',
    state: 'running',
    persistence: 'herdr',
    meta: { t: 'herdr', workspaces: [] },
  }
  env.runningSessions = [sess]
  const launchInfoDeferred = deferred()
  const launched = []
  let launchInfoCalls = 0
  env.api = async (method, url, body) => {
    if (method === 'GET' && url === '/api/hosts') return [host]
    if (method === 'GET' && url.includes('/agent-launch-info')) {
      launchInfoCalls++
      if (launchInfoCalls === 1) {
        // Quick-New live preflight confirms codex IS installed
        return {
          inferred_from_config: true,
          preflight: { dir_ok: true, backend: 'herdr', backend_ok: true, agents: { claude: 'installed', codex: 'installed' }, checked_at: nowSec },
        }
      }
      // NewAgentDialog delayed preflight
      return launchInfoDeferred.promise
    }
    if (method === 'POST' && url.endsWith('/agents')) {
      launched.push(body)
      return { workspace: 'w1', pane: 'w1:p2' }
    }
    return {}
  }

  const ov = mount(quickNewMod.QuickNewOverlay, { onClose: () => {} })
  await flush()
  ov.render()
  // Hover/select Codex in Quick-New, then click More options
  const codexBtn = findEl(ov.getTree(), (n) => n.type === 'button' && n.props?.id === 'qn-opt-codex')
  codexBtn.props.onMouseEnter()
  ov.render()
  const moreBtn = findEl(ov.getTree(), (n) => n.type === 'button' && String(n.props?.className || '').includes('quick-new-more'))
  moreBtn.props.onClick()
  ov.unmount()

  const req = quickNewMod.takeFullNewAgentDialogRequest()
  assert.equal(req.kind, 'codex', 'Quick-New must pass kind=codex to More options')

  const dlg = mount(newAgentMod.NewAgentDialog, {
    sessions: [sess],
    initialHostId: req.hostId,
    initialHostName: req.hostName,
    initialSessionId: req.sessionId,
    initialDir: req.dir,
    initialKind: req.kind,
    lockHost: req.lockHost,
    initialLaunchInfo: req.launchInfo,
    onDone: () => {},
    onOpen: () => {},
    onClose: () => {},
  })
  await flush()
  dlg.render()
  // Now resolve NewAgentDialog's delayed preflight confirming codex installed
  launchInfoDeferred.resolve({
    inferred_from_config: true,
    preflight: { dir_ok: true, backend: 'herdr', backend_ok: true, agents: { claude: 'installed', codex: 'installed' }, checked_at: nowSec + 1 },
  })
  await flush()
  dlg.render()

  const form = findEl(dlg.getTree(), (n) => n.type === 'form')
  await form.props.onSubmit({ preventDefault() {} })
  await flush()
  assert.equal(launched.length, 1)
  assert.equal(launched[0].kind, 'codex', `selected Codex must NOT be overwritten to Claude, got ${launched[0].kind}`)
  dlg.unmount()
})

// ============================================================================
// P2-4: Check again hands found pane to the originating session, NOT activeSession
// ============================================================================
await test('P2-4: recheckUncertain hands checked pane to originating session made1 even after herdrB arrives', async () => {
  const host = {
    id: 1,
    name: 'dual-box',
    capabilities: { herdr: 'installed', tmux: 'installed', agents: { codex: 'installed' }, checked_at: nowSec },
  }
  const tmuxA = { id: 'made1', host_id: 1, host_name: 'dual-box', state: 'running', persistence: 'tmux', mux_session: 'work' }
  const herdrB = { id: 'herdrB', host_id: 1, host_name: 'dual-box', state: 'running', persistence: 'herdr', meta: { t: 'herdr', workspaces: [] } }
  env.runningSessions = [tmuxA]
  let foundYet = false
  env.api = async (method, url) => {
    if (method === 'GET' && url === '/api/hosts') return [host]
    if (method === 'GET' && url.includes('/agent-launch-info')) {
      return { preflight: { dir_ok: true, backend: 'tmux', backend_ok: true, agents: { codex: 'installed' }, checked_at: nowSec } }
    }
    if (method === 'POST' && url === '/api/sessions/made1/agents') {
      throw new FakeApiError('timeout', 'response lost')
    }
    if (method === 'POST' && url === '/api/sessions/made1/agents/check') {
      if (!foundYet) return { status: 'not_found' }
      return { status: 'found', pane: '%5', in_session: true }
    }
    return {}
  }

  const ov = mount(quickNewMod.QuickNewOverlay, { onClose: () => {} })
  await flush()
  ov.render()
  const codexBtn = findEl(ov.getTree(), (n) => n.type === 'button' && n.props?.id === 'qn-opt-codex')
  await codexBtn.props.onClick()
  await flush()
  ov.render()

  // While user sees "Check again", higher-priority herdrB becomes ready in running sessions!
  env.runningSessions = [herdrB, tmuxA]
  foundYet = true
  ov.render()

  const recheckBtn = findEl(ov.getTree(), (n) => n.type === 'button' && textOf(n).includes('newAgent.checkAgain'))
  assert.ok(recheckBtn, 'Check again button must be visible')
  await recheckBtn.props.onClick()
  await flush()

  const started = quickNewMod.takeQuickNewStarted()
  assert.ok(started, 'recheckUncertain must dispatch started payload')
  assert.equal(started.s.id, 'made1', `must deliver pane to originating session made1, NOT activeSession ${started.s.id}`)
  assert.equal(started.pane, '%5')
  ov.unmount()
})

// ============================================================================
// P2-5: Full NewAgentDialog passes r.pane for tmux in_session: true so arrival matches %5 not %4
// ============================================================================
await test('P2-5: NewAgentDialog passes returned pane on tmux in_session launch and matches exact pane %5', async () => {
  const host = {
    id: 1,
    name: 'tmux-box',
    capabilities: { herdr: 'missing', tmux: 'installed', agents: { codex: 'installed' }, checked_at: nowSec },
  }
  const createdSess = { id: 's-new-tmux', host_id: 1, host_name: 'tmux-box', state: 'running', persistence: 'tmux', mux_session: 'work', tmux_session_id: '$1' }
  env.createMuxSession = async () => createdSess
  env.api = async (method, url) => {
    if (method === 'GET' && url === '/api/hosts') return [host]
    if (method === 'POST' && url === '/api/sessions/s-new-tmux/agents') {
      return { tmux: 'work', tmux_session_id: '$1', in_session: true, pane: '%5' }
    }
    return {}
  }

  let doneCall = null
  const dlg = mount(newAgentMod.NewAgentDialog, {
    sessions: [],
    onDone: (s, pane, first, parent, meta) => {
      doneCall = { s, pane, first, parent, meta }
    },
    onOpen: () => {},
    onClose: () => {},
  })
  await flush()
  dlg.render()
  const form = findEl(dlg.getTree(), (n) => n.type === 'form')
  await form.props.onSubmit({ preventDefault() {} })
  await flush()
  assert.ok(doneCall, 'onDone must be called')
  assert.equal(doneCall.pane, '%5', `NewAgentDialog must forward pane "%5", got ${JSON.stringify(doneCall.pane)}`)

  // Verify findArrivingEntry matches %5 instead of pre-existing %4 in the same tmux session
  const entries = [
    { s: createdSess, pane: '%4', key: 's-new-tmux\0%4' },
    { s: createdSess, pane: '%5', key: 's-new-tmux\0%5' },
  ]
  const matched = newAgentPolicy.findArrivingEntry(entries, {
    reqId: 'r1',
    s: createdSess,
    pane: doneCall.pane,
    key: `s-new-tmux\0${doneCall.pane}`,
    until: Date.now() + 30000,
    openInSplit: false,
    notified: false,
  })
  assert.equal(matched?.pane, '%5', `arrival must match pane %5, not %4 (got ${matched?.pane})`)
  dlg.unmount()
})

// ============================================================================
// P2-6: No running mux + stale (>5m) missing cache must NOT permanently block launch
// ============================================================================
await test('P2-6: Stale (>5m) missing host caps without running mux must not block Quick-New launch', async () => {
  const staleAt = nowSec - 600
  const items = quickPolicy.buildQuickNewItems({
    hostAgents: { claude: 'installed', codex: 'missing' },
    hostCapsCheckedAt: staleAt,
    preflightFailed: false,
    nowSec,
  })
  const codexRow = items.find((x) => x.id === 'codex')
  assert.equal(codexRow.installed, true, 'stale (>5m) missing cache without live preflight must not mark codex uninstalled')

  // Behavioral QuickNewOverlay check: clicking Codex on host with no running mux auto-creates tmux and launches
  const host = {
    id: 3,
    name: 'stale-box',
    capabilities: { tmux: 'installed', herdr: 'missing', agents: { claude: 'installed', codex: 'missing' }, checked_at: staleAt },
  }
  env.runningSessions = []
  let created = 0
  let launchedKind = ''
  env.createMuxSession = async () => {
    created++
    return { id: 's-auto-3', host_id: 3, host_name: 'stale-box', state: 'running', persistence: 'tmux', mux_session: 'work' }
  }
  env.api = async (method, url, body) => {
    if (method === 'GET' && url === '/api/hosts') return [host]
    if (method === 'POST' && url === '/api/sessions/s-auto-3/agents') {
      launchedKind = body.kind
      return { pane: '%2', in_session: true }
    }
    return {}
  }
  const ov = mount(quickNewMod.QuickNewOverlay, { onClose: () => {} })
  await flush()
  ov.render()
  const codexBtn = findEl(ov.getTree(), (n) => n.type === 'button' && n.props?.id === 'qn-opt-codex')
  await codexBtn.props.onClick()
  await flush()
  assert.equal(created, 1, 'clicking Codex with stale cache and no mux must create mux session')
  assert.equal(launchedKind, 'codex', 'must launch codex instead of expanding install guide')
  ov.unmount()
})

// ============================================================================
// P2-7: Pressing Terminal (6) while /api/hosts is still loading must not drop dir into plain shell
// ============================================================================
await test('P2-7: Terminal launch waits for in-flight /api/hosts before deciding plain shell vs mux', async () => {
  const hostsDeferred = deferred()
  const host = {
    id: 4,
    name: 'slow-host',
    capabilities: { tmux: 'installed', herdr: 'missing', agents: { claude: 'installed' }, checked_at: nowSec },
  }
  env.runningSessions = []
  quickPolicy.recordQuickNewTarget(globalThis.__r6Local, { hostId: 4, hostName: 'slow-host', dir: '/work/project' }, 5000)

  const sessionPosts = []
  const agentPosts = []
  env.createMuxSession = async (opts) => {
    return { id: 's-mux-4', host_id: opts.hostId, host_name: 'slow-host', state: 'running', persistence: 'tmux', mux_session: 'work' }
  }
  env.api = async (method, url, body) => {
    if (method === 'GET' && url === '/api/hosts') return hostsDeferred.promise
    if (method === 'POST' && url === '/api/sessions') {
      sessionPosts.push(body)
      return { id: 's-plain', host_id: body.host_id, host_name: 'slow-host', state: 'running', persistence: 'none' }
    }
    if (method === 'POST' && url.endsWith('/agents')) {
      agentPosts.push({ url, body })
      return { pane: '%1', in_session: true, terminal: true }
    }
    return {}
  }

  const ov = mount(quickNewMod.QuickNewOverlay, { onClose: () => {} })
  ov.render()
  // /api/hosts is STILL pending; click Terminal (6)
  const termBtn = findEl(ov.getTree(), (n) => n.type === 'button' && n.props?.id === 'qn-opt-terminal')
  const clickPromise = termBtn.props.onClick()
  // Resolve /api/hosts shortly after
  hostsDeferred.resolve([host])
  await clickPromise
  await flush()

  assert.equal(
    sessionPosts.some((b) => b?.open?.kind === 'shell'),
    false,
    'must NOT fall back to plain shell while /api/hosts is still loading',
  )
  assert.equal(agentPosts.length, 1, 'must create mux and launch terminal via /agents')
  assert.equal(agentPosts[0].body.kind, 'terminal')
  assert.equal(agentPosts[0].body.dir, '/work/project')
  ov.unmount()
})

// ============================================================================
// P2-8: Recheck probe in NewAgentDialog overrides stale preflight missing and re-enables Start
// ============================================================================
await test('P2-8: Recheck host probe overrides older missing preflight and enables Submit', async () => {
  const t0 = nowSec - 20
  const tProbe = nowSec + 5
  const initialHost = {
    id: 1,
    name: 'box',
    capabilities: { herdr: 'installed', agents: { claude: 'missing', codex: 'missing', devin: 'missing', opencode: 'missing', agy: 'missing' }, checked_at: t0 },
  }
  const probedHost = {
    id: 1,
    name: 'box',
    capabilities: { herdr: 'installed', agents: { claude: 'missing', codex: 'installed', devin: 'missing', opencode: 'missing', agy: 'missing' }, checked_at: tProbe },
  }
  const sess = { id: 's1', host_id: 1, host_name: 'box', state: 'running', persistence: 'herdr', meta: { t: 'herdr', workspaces: [] } }

  let probed = false
  let launchInfoReqs = []
  env.api = async (method, url) => {
    if (method === 'GET' && url === '/api/hosts') return [initialHost]
    if (method === 'POST' && url === '/api/hosts/1/probe') {
      probed = true
      return { ok: true, host: probedHost }
    }
    if (method === 'GET' && url.includes('/agent-launch-info')) {
      launchInfoReqs.push(url)
      return {
        inferred_from_config: true,
        preflight: {
          dir_ok: true,
          backend: 'herdr',
          backend_ok: true,
          agents: probed
            ? { claude: 'missing', codex: 'installed', devin: 'missing', opencode: 'missing', agy: 'missing' }
            : { claude: 'missing', codex: 'missing', devin: 'missing', opencode: 'missing', agy: 'missing' },
          checked_at: probed ? tProbe : t0,
        },
      }
    }
    return {}
  }

  const dlg = mount(newAgentMod.NewAgentDialog, {
    sessions: [sess],
    onDone: () => {},
    onOpen: () => {},
    onClose: () => {},
  })
  // Wait > 180ms debounce so initial /agent-launch-info returns all-missing
  await new Promise((r) => setTimeout(r, 240))
  await flush()
  dlg.render()
  // Initially all CLIs missing -> install box + Recheck button shown, Submit disabled
  const recheckBtn = findEl(dlg.getTree(), (n) => n.type === 'button' && textOf(n).includes('newAgent.recheck'))
  assert.ok(recheckBtn, 'expected Recheck button when all CLIs missing')

  await recheckBtn.props.onClick()
  await new Promise((r) => setTimeout(r, 240))
  await flush()
  dlg.render()

  const submitBtn = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.type === 'submit')
  assert.ok(submitBtn, 'Submit button present')
  assert.equal(submitBtn.props.disabled, false, 'Submit must be enabled after Recheck probe finds codex installed')
  const noneBox = findEl(dlg.getTree(), (n) => String(n.props?.className || '').includes('new-agent-none-box'))
  assert.equal(noneBox, null, 'install guide box must disappear after Recheck finds codex')
  dlg.unmount()
})

// ============================================================================
// P2-9: Late success after sign-out/unmount must NOT write storage or dispatch events
// ============================================================================
await test('P2-9: Late launch responses after auth change/unmount write zero storage keys in QuickNewOverlay & NewAgentDialog', async () => {
  // (a) QuickNewOverlay tmux attach response resolving after logout + unmount
  const host = { id: 1, name: 'box', capabilities: { tmux: 'installed', agents: { codex: 'installed' }, checked_at: nowSec } }
  const sess = { id: 's1', host_id: 1, host_name: 'box', state: 'running', persistence: 'tmux', mux_session: 'main' }
  env.runningSessions = [sess]
  const attachDef = deferred()
  env.api = async (method, url) => {
    if (method === 'GET' && url === '/api/hosts') return [host]
    if (method === 'GET' && url.includes('/agent-launch-info')) {
      return { preflight: { dir_ok: true, backend: 'tmux', backend_ok: true, agents: { codex: 'installed' }, checked_at: nowSec } }
    }
    if (method === 'POST' && url === '/api/sessions/s1/agents') {
      return { tmux: 'corral-codex-1', in_session: false }
    }
    if (method === 'POST' && url === '/api/sessions') {
      return attachDef.promise
    }
    return {}
  }

  const ov = mount(quickNewMod.QuickNewOverlay, { onClose: () => {} })
  await flush()
  ov.render()
  const codexBtn = findEl(ov.getTree(), (n) => n.type === 'button' && n.props?.id === 'qn-opt-codex')
  const launchP = codexBtn.props.onClick()
  await flush(4)

  // Simulate sign-out + storage clear + unmount while POST /api/sessions is still in flight
  env.authGeneration++
  ov.unmount()
  env.storage.clear()
  quickNewMod.clearQuickNewMemory()

  // Now late attach resolves!
  attachDef.resolve({ id: 's-opened', host_id: 1, host_name: 'box', state: 'running', persistence: 'tmux' })
  await launchP
  await flush()
  assert.equal(env.storage.size, 0, `QuickNewOverlay late attach wrote storage after logout: ${JSON.stringify([...env.storage.entries()])}`)
  assert.equal(quickNewMod.takeQuickNewStarted(), null, 'QuickNewOverlay late attach must not dispatch pending started event')

  // (b) NewAgentDialog POST /agents response resolving after logout + unmount
  resetEnv()
  const startDef = deferred()
  env.api = async (method, url) => {
    if (method === 'GET' && url === '/api/hosts') return [host]
    if (method === 'POST' && url === '/api/sessions/s1/agents') return startDef.promise
    return {}
  }
  let doneCalled = false
  const dlg = mount(newAgentMod.NewAgentDialog, {
    sessions: [sess],
    onDone: () => { doneCalled = true },
    onOpen: () => {},
    onClose: () => {},
  })
  await flush()
  dlg.render()
  const form = findEl(dlg.getTree(), (n) => n.type === 'form')
  const subP = form.props.onSubmit({ preventDefault() {} })
  await flush(4)

  // Logout + unmount + clear storage while /agents is in flight
  env.authGeneration++
  dlg.unmount()
  env.storage.clear()

  startDef.resolve({ pane: '%2', in_session: true })
  await subP
  await flush()
  assert.equal(env.storage.size, 0, `NewAgentDialog late start wrote storage after logout: ${JSON.stringify([...env.storage.entries()])}`)
  assert.equal(doneCalled, false, 'NewAgentDialog must not call onDone after logout/unmount')
})

// ============================================================================
// P3-1: buildQuickNewTargets skips reconnecting tmux in favor of running tmux
// ============================================================================
await test('P3-1: buildQuickNewTargets skips reconnecting tmux session when a running tmux session exists', async () => {
  const targets = quickPolicy.buildQuickNewTargets({
    hosts: [{ id: 1, name: 'box' }],
    sessions: [
      { id: 's-reconn', host_id: 1, host_name: 'box', state: 'reconnecting', persistence: 'tmux' },
      { id: 's-run', host_id: 1, host_name: 'box', state: 'running', persistence: 'tmux' },
    ],
    store: globalThis.__r6Local,
  })
  assert.equal(targets[0].sessionId, 's-run', `expected running session s-run, got ${targets[0].sessionId}`)
})

// ============================================================================
// P3-2: More options preserves active session B when host has multiple sessions [A, B]
// ============================================================================
await test('P3-2: More options preserves current session B on a host with multiple mux sessions', async () => {
  const host = { id: 1, name: 'multi-box', capabilities: { herdr: 'installed', agents: { claude: 'installed' }, checked_at: nowSec } }
  const sessA = { id: 's-a', host_id: 1, host_name: 'multi-box', state: 'running', persistence: 'herdr', meta: { t: 'herdr', workspaces: [] } }
  const sessB = { id: 's-b', host_id: 1, host_name: 'multi-box', state: 'running', persistence: 'herdr', meta: { t: 'herdr', workspaces: [] } }
  env.runningSessions = [sessA, sessB]
  quickNewMod.setQuickNewContext({ hostId: 1, hostName: 'multi-box', dir: '/work/b', sessionId: 's-b' })
  env.api = async (method, url) => (method === 'GET' && url === '/api/hosts' ? [host] : {})

  const ov = mount(quickNewMod.QuickNewOverlay, { onClose: () => {} })
  await flush()
  ov.render()
  const moreBtn = findEl(ov.getTree(), (n) => n.type === 'button' && String(n.props?.className || '').includes('quick-new-more'))
  moreBtn.props.onClick()
  ov.unmount()

  const req = quickNewMod.takeFullNewAgentDialogRequest()
  assert.equal(req.sessionId, 's-b', `More options must pass sessionId="s-b", got ${req.sessionId}`)

  const resolved = paletteLogic.resolveInitialAgentSession({
    herdrs: [sessA, sessB],
    initialHostId: req.hostId,
    initialSessionId: req.sessionId,
  })
  assert.equal(resolved.sid, 's-b', `resolveInitialAgentSession must keep s-b, got ${resolved.sid}`)
})

// ============================================================================
// P3-3: lockHost=true strictly restricts existing session list to Host A only
// ============================================================================
await test('P3-3: NewAgentDialog with lockHost=true only lists sessions belonging to locked Host A', async () => {
  const hostA = { id: 1, name: 'host-a', capabilities: { herdr: 'installed', tmux: 'installed', agents: { claude: 'installed' }, checked_at: nowSec } }
  const hostB = { id: 2, name: 'host-b', capabilities: { herdr: 'installed', tmux: 'installed', agents: { claude: 'installed' }, checked_at: nowSec } }
  const sessA = { id: 's-a', host_id: 1, host_name: 'host-a', state: 'running', persistence: 'herdr', meta: { t: 'herdr', workspaces: [] } }
  const sessB = { id: 's-b', host_id: 2, host_name: 'host-b', state: 'running', persistence: 'herdr', meta: { t: 'herdr', workspaces: [] } }
  env.api = async (method, url) => (method === 'GET' && url === '/api/hosts' ? [hostA, hostB] : {})

  const dlg = mount(newAgentMod.NewAgentDialog, {
    sessions: [sessA, sessB],
    initialHostId: 1,
    initialHostName: 'host-a',
    lockHost: true,
    onDone: () => {},
    onOpen: () => {},
    onClose: () => {},
  })
  await flush()
  dlg.render()
  const lb = findEl(dlg.getTree(), (n) => n.props?.id === 'new-agent-session-select')
  assert.ok(lb, 'session ListboxSelect present')
  const optValues = (lb.props.options || []).map((o) => o.value)
  assert.ok(optValues.includes('s-a'), 'locked Host A session s-a must be present')
  assert.equal(optValues.includes('s-b'), false, `locked Host A dialog must NOT expose Host B session s-b (options: ${JSON.stringify(optValues)})`)
  dlg.unmount()
})

// ============================================================================
// P3-4: Immediate submit block after Quick-New missing-dir handoff + bad_format blocking
// ============================================================================
await test('P3-4: NewAgentDialog blocks submit immediately on handed-off missing dir AND on bad_format', async () => {
  const host = { id: 1, name: 'box', capabilities: { herdr: 'installed', agents: { claude: 'installed' }, checked_at: nowSec } }
  const sess = { id: 's1', host_id: 1, host_name: 'box', state: 'running', persistence: 'herdr', meta: { t: 'herdr', workspaces: [] } }
  env.runningSessions = [sess]
  const slowPreflight = deferred()
  let launchInfoCount = 0
  let agentStarts = 0
  env.api = async (method, url) => {
    if (method === 'GET' && url === '/api/hosts') return [host]
    if (method === 'GET' && url.includes('/agent-launch-info')) {
      launchInfoCount++
      if (launchInfoCount === 1) {
        return { preflight: { dir_ok: false, dir_error: 'not_found', backend: 'herdr', backend_ok: true, agents: { claude: 'installed' }, checked_at: nowSec } }
      }
      return slowPreflight.promise
    }
    if (method === 'POST' && url.endsWith('/agents')) {
      agentStarts++
      return { workspace: 'w1', pane: 'w1:p1' }
    }
    return {}
  }

  // (a) Quick-New already confirmed dir_ok: false -> More options -> submit immediately BEFORE debounced preflight returns
  const ov = mount(quickNewMod.QuickNewOverlay, { onClose: () => {} })
  await flush()
  ov.render()
  const moreBtn = findEl(ov.getTree(), (n) => n.type === 'button' && String(n.props?.className || '').includes('quick-new-more'))
  moreBtn.props.onClick()
  ov.unmount()
  const req = quickNewMod.takeFullNewAgentDialogRequest()

  const dlg1 = mount(newAgentMod.NewAgentDialog, {
    sessions: [sess],
    initialHostId: req.hostId,
    initialSessionId: req.sessionId,
    initialDir: req.dir,
    initialKind: req.kind,
    lockHost: req.lockHost,
    initialLaunchInfo: req.launchInfo,
    onDone: () => {},
    onOpen: () => {},
    onClose: () => {},
  })
  // Submit immediately on frame 0 (before debounced fetch resolves!)
  const submit1 = findEl(dlg1.getTree(), (n) => n.type === 'button' && n.props?.type === 'submit')
  assert.equal(submit1.props.disabled, true, 'Submit must be disabled immediately on handoff when Quick-New confirmed missing dir')
  const form1 = findEl(dlg1.getTree(), (n) => n.type === 'form')
  await form1.props.onSubmit({ preventDefault() {} })
  assert.equal(agentStarts, 0, 'immediate submit must not call POST /agents when dir is already confirmed missing')
  dlg1.unmount()

  // (b) bad_format from preflight (e.g. >1024-byte path) must also disable submit and block submission
  resetEnv()
  const longDir = '/' + 'a'.repeat(1100)
  env.api = async (method, url) => {
    if (method === 'GET' && url === '/api/hosts') return [host]
    if (method === 'GET' && url.includes('/agent-launch-info')) {
      return { preflight: { dir_ok: false, dir_error: 'bad_format', backend: 'herdr', backend_ok: true, agents: { claude: 'installed' }, checked_at: nowSec } }
    }
    if (method === 'POST' && url.endsWith('/agents')) {
      agentStarts++
      return { workspace: 'w1', pane: 'w1:p1' }
    }
    return {}
  }
  const dlg2 = mount(newAgentMod.NewAgentDialog, {
    sessions: [sess],
    initialDir: longDir,
    onDone: () => {},
    onOpen: () => {},
    onClose: () => {},
  })
  // Wait > 180ms debounce so preflight dir_error=bad_format arrives
  await new Promise((r) => setTimeout(r, 240))
  await flush()
  dlg2.render()
  const submit2 = findEl(dlg2.getTree(), (n) => n.type === 'button' && n.props?.type === 'submit')
  assert.equal(submit2.props.disabled, true, 'Submit must be disabled on preflight dir_error=bad_format')
  const form2 = findEl(dlg2.getTree(), (n) => n.type === 'form')
  await form2.props.onSubmit({ preventDefault() {} })
  assert.equal(agentStarts, 0, 'bad_format must block POST /agents')
  dlg2.unmount()
})

if (failures.length > 0) {
  console.error(`\n${failures.length} review6 frontend checks failed`)
  process.exit(1)
}
console.log('\nall 13 review6 frontend behavioral checks passed')
