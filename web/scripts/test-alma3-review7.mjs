// Behavioral reproduction tests for Alma Batch 3 — Round 7 (5 remaining items in .brief/review3.txt).
// Loads REAL QuickNewOverlay.tsx, NewAgentDialog (newAgent.tsx), connect.tsx, OpenPicker.tsx rememberChoice,
// quickNewPolicy.ts, newAgentPolicy.ts, paletteLogic.ts, openPickerLogic.ts — zero source-code regex assertions.
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { dirname, resolve } from 'node:path'
import ts from 'typescript-api'

const here = dirname(fileURLToPath(import.meta.url))
const readSrc = (rel) => readFileSync(resolve(here, rel), 'utf8')

function transpileDataUrl(src, jsx = false) {
  const out = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(jsx ? { jsx: ts.JsxEmit.React } : {}),
    },
  }).outputText
  return `data:text/javascript;base64,${Buffer.from(out).toString('base64')}`
}

const Fragment = Symbol('Fragment')
globalThis.React = {
  Fragment,
  createElement(type, props, ...children) {
    return { type, props: { ...(props || {}), children: children.length <= 1 ? children[0] : children } }
  },
}

const storageMap = new Map()
const env = {
  authGeneration: 1,
  authListeners: new Set(),
  storage: storageMap,
  runningSessions: [],
  navigated: [],
  toasts: [],
  api: async () => {
    throw new Error('api stub not configured')
  },
  createMuxSession: async () => {
    throw new Error('createMuxSession stub not configured')
  },
  react: null,
}
globalThis.__r7 = env
globalThis.__r7Local = {
  get: (k) => (env.storage.has(k) ? env.storage.get(k) : null),
  set: (k, v) => env.storage.set(k, String(v)),
  del: (k) => env.storage.delete(k),
}
globalThis.window = {
  innerWidth: 1440,
  innerHeight: 900,
  addEventListener: () => {},
  removeEventListener: () => {},
  dispatchEvent: () => true,
  setTimeout,
  clearTimeout,
  matchMedia: () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }),
}
globalThis.document = { activeElement: null }
globalThis.CustomEvent = class CustomEvent {
  constructor(type, init) {
    this.type = type
    this.detail = init?.detail
  }
}

class StubApiError extends Error {
  constructor(status, code, message, extra = {}) {
    super(message || code)
    this.status = status
    this.code = code
    this.human = message || code
    this.extra = extra
  }
}
globalThis.__r7ApiError = StubApiError

// Load real policy modules
const quickPolicyMod = await import(transpileDataUrl(readSrc('../src/terminal/quickNewPolicy.ts')))
const newAgentPolicyMod = await import(transpileDataUrl(readSrc('../src/terminal/newAgentPolicy.ts')))
const sideStateUrl = transpileDataUrl(readSrc('../src/terminal/sideState.ts'))
const paletteLogicMod = await import(
  transpileDataUrl(readSrc('../src/paletteLogic.ts').replace(/from\s+['"]\.\/terminal\/sideState['"]/, `from '${sideStateUrl}'`)),
)
const openPickerLogicMod = await import(transpileDataUrl(readSrc('../src/terminal/openPickerLogic.ts')))
const accessHintMod = await import(transpileDataUrl(readSrc('../src/terminal/accessHint.ts')))

globalThis.__r7QuickPolicy = quickPolicyMod
globalThis.__r7NewAgentPolicy = newAgentPolicyMod
globalThis.__r7PaletteLogic = paletteLogicMod
globalThis.__r7OpenPickerLogic = openPickerLogicMod
globalThis.__r7AccessHint = accessHintMod

// Compile real rememberChoice from OpenPicker.tsx
const openPickerSrc = readSrc('../src/pages/OpenPicker.tsx')
const rememberMatch = openPickerSrc.match(/const lastKey =[\s\S]*?export function rememberChoice[\s\S]*?\n\}/)
assert.ok(rememberMatch, 'extract rememberChoice from OpenPicker.tsx')
const openPickerStub = `const local = globalThis.__r7Local;\n${rememberMatch[0]}\n`
const openPickerMod = await import(transpileDataUrl(openPickerStub))
globalThis.__r7RememberChoice = openPickerMod.rememberChoice

// Compile real connect.tsx (createMuxSession)
const patchedConnect = readSrc('../src/connect.tsx')
  .replace(
    /^import \{[^}]+\} from 'react'\r?\n/m,
    'const useEffect = () => {}, useRef = (v) => ({ current: v }), useState = (v) => [v, () => {}];\n',
  )
  .replace(/^import \{[^}]+\} from 'lucide-react'\r?\n/m, 'const Lock = () => null;\n')
  .replace(
    /^import \{[^}]+\} from '\.\/api'\r?\n/m,
    `const api = (...a) => globalThis.__r7.api(...a), ApiError = globalThis.__r7ApiError, authGen = () => globalThis.__r7.authGeneration, errorText = (e) => e?.message || String(e), choiceOf = (s) => { if (s?.persistence === 'tmux' && s?.mux_session) return { kind: 'tmux', name: s.mux_session }; if (s?.persistence === 'herdr' && s?.mux_session) return { kind: 'herdr', name: s.mux_session }; return null; };\n`,
  )
  .replace(/^import \{[^}]+\} from '\.\/i18n'\r?\n/m, 'const hasKey = () => false, t = (k) => k;\n')
  .replace(/^import \{[^}]+\} from '\.\/router'\r?\n/m, 'const navigate = () => {};\n')
  .replace(/^import \{[^}]+\} from '\.\/components\/ui'\r?\n/m, 'const Dialog = () => null, Field = () => null, useToast = () => () => {};\n')
  .replace(/^import \{[^}]+\} from '\.\/components\/HostKeyDialog'\r?\n/m, 'const HostKeyDialog = () => null;\n')
  .replace(/^import \{[^}]+\} from '\.\/pages\/OpenPicker'\r?\n/m, 'const OpenPicker = () => null, rememberChoice = (...a) => globalThis.__r7RememberChoice(...a);\n')
  .replace(/^import \{[^}]+\} from '\.\/connectLogic'\r?\n/m, 'const resolveHostKeyConfirmResult = () => null, resolveSessionListChanged = () => null;\n')
  .replace(/^import \{[^}]+\} from '\.\/terminal\/accessHint'\r?\n/m, 'const installHintSyncSeq = () => 0;\n')

const connectMod = await import(transpileDataUrl(patchedConnect, true))

// Compile real QuickNewOverlay.tsx
const patchedQuickNew = readSrc('../src/terminal/QuickNewOverlay.tsx')
  .replace(
    /^import \{[^}]+\} from 'react'\r?\n/m,
    'const useCallback = (...a) => globalThis.__r7.react.useCallback(...a), useEffect = (...a) => globalThis.__r7.react.useEffect(...a), useMemo = (...a) => globalThis.__r7.react.useMemo(...a), useRef = (...a) => globalThis.__r7.react.useRef(...a), useState = (...a) => globalThis.__r7.react.useState(...a);\n',
  )
  .replace(/^import \{[^}]+\} from 'lucide-react'\r?\n/m, 'const AlertTriangle=()=>null, Check=()=>null, ChevronLeft=()=>null, ChevronRight=()=>null, Copy=()=>null, SlidersHorizontal=()=>null, SquareTerminal=()=>null, X=()=>null;\n')
  .replace(
    /^import \{[^}]+\} from '\.\.\/api'\r?\n/m,
    'const api = (...a) => globalThis.__r7.api(...a), ApiError = globalThis.__r7ApiError, authGen = () => globalThis.__r7.authGeneration, errorText = (e) => e?.message || String(e), onAuthChange = (f) => { globalThis.__r7.authListeners.add(f); return () => globalThis.__r7.authListeners.delete(f); };\n',
  )
  .replace(
    /^import \{[^}]+\} from '\.\.\/connect'\r?\n/m,
    'const createMuxSession = (...a) => globalThis.__r7.createMuxSession(...a), estimateSize = () => ({ cols: 120, rows: 36 });\n',
  )
  .replace(/^import \{[^}]+\} from '\.\.\/i18n'\r?\n/m, 'const t = (k, p) => p ? `${k}:${JSON.stringify(p)}` : k;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/router'\r?\n/m, 'const navigate = (p) => globalThis.__r7.navigated.push(p), usePath = () => "/agents";\n')
  .replace(
    /^import \{[^}]+\} from '\.\.\/components\/ui'\r?\n/m,
    'const copyText = async () => true, Dialog = (p) => React.createElement("div", { role: "dialog", ...p }, p.children), keysInUse = () => true, useMedia = () => false, useToast = () => (m) => globalThis.__r7.toasts.push(m);\n',
  )
  .replace(/^import \{[^}]+\} from '\.\.\/prefs'\r?\n/m, 'const getPrefs = () => ({ keysFirst: "terminal" });\n')
  .replace(/^import \{[^}]+\} from '\.\.\/shown'\r?\n/m, 'const modalShown = () => false;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/storage'\r?\n/m, 'const local = globalThis.__r7Local;\n')
  .replace(/^import \{[^}]+\} from '\.\/agentIcons'\r?\n/m, 'const AgentGlyph = () => null;\n')
  .replace(/^import \{[^}]+\} from '\.\/agents'\r?\n/m, 'const useRunningSessions = () => ({ sessions: globalThis.__r7.runningSessions });\n')
  .replace(/^import \{[^}]+\} from '\.\/pageKeys'\r?\n/m, 'const onMac = () => false, takenFromTerminal = () => {};\n')
  .replace(/^import \{[^}]+\} from '\.\/openPickerLogic'\r?\n/m, 'const { resolveHostNewMuxOptions } = globalThis.__r7OpenPickerLogic;\n')
  .replace(
    /^import \{[\s\S]*?\} from '\.\/newAgentPolicy'\r?\n/m,
    'const { isBadFolderFormatError, isReadyHerdrMeta, isUncertainNewAgentError, isValidAgentDir, readLastKindForHost, shouldPreserveNewAgentKey, writeLastKindForHost, writeRecentDirForHost } = globalThis.__r7NewAgentPolicy; const reconcileUncertainNewAgent = (...a) => globalThis.__r7NewAgentPolicy.reconcileUncertainNewAgent(...a);\n',
  )
  .replace(
    /^import \{[\s\S]*?\} from '\.\/quickNewPolicy'\r?\n/m,
    'const { buildQuickNewItems, buildQuickNewTargets, classifyLaunchDirError, decideQuickNewKey, formatQuickNewModel, formatShortQuickDir, isQuickNewDirBlocked, isQuickNewRowBlocked, pickInitialQuickNewItem, quickNewAriaKeyshortcuts, quickNewShortcutLabel, recordQuickNewTarget, resolveTerminalNoMuxPlan, stepQuickNewItem, stepQuickNewTarget } = globalThis.__r7QuickPolicy;\n',
  )

const quickNewMod = await import(transpileDataUrl(patchedQuickNew, true))

// Compile real NewAgentDialog (newAgent.tsx)
const patchedNewAgent = readSrc('../src/terminal/newAgent.tsx')
  .replace(
    /^import \{[^}]+\} from 'react'\r?\n/m,
    'const useEffect = (...a) => globalThis.__r7.react.useEffect(...a), useMemo = (...a) => globalThis.__r7.react.useMemo(...a), useRef = (...a) => globalThis.__r7.react.useRef(...a), useState = (...a) => globalThis.__r7.react.useState(...a);\n',
  )
  .replace(/^import \{[^}]+\} from 'lucide-react'\r?\n/m, 'const Bot=()=>null, Check=()=>null, ChevronDown=()=>null, Copy=()=>null, Download=()=>null, Folder=()=>null, GitFork=()=>null, History=()=>null, Plus=()=>null, RefreshCw=()=>null, RotateCw=()=>null, Search=()=>null, X=()=>null;\n')
  .replace(
    /^import \{[^}]+\} from '\.\.\/api'\r?\n/m,
    'const api = (...a) => globalThis.__r7.api(...a), ApiError = globalThis.__r7ApiError, authGen = () => globalThis.__r7.authGeneration, errorText = (e) => e?.message || String(e);\n',
  )
  .replace(/^import \{[^}]+\} from '\.\.\/connect'\r?\n/m, 'const createMuxSession = (...a) => globalThis.__r7.createMuxSession(...a);\n')
  .replace(/^import \{[^}]+\} from '\.\.\/i18n'\r?\n/m, 'const formatShortDate = (ms) => String(ms), t = (k, p) => p ? `${k}:${JSON.stringify(p)}` : k;\n')
  .replace(
    /^import \{[^}]+\} from '\.\.\/components\/ui'\r?\n/m,
    'const Confirm = (p) => React.createElement("div", { "data-confirm": true, ...p }), copyText = async () => true, Dialog = (p) => React.createElement("div", { role: "dialog", ...p }, p.children), Menu = ({ button, items }) => React.createElement("div", { "data-menu": true, "data-items": items }, button(false, () => {})), useToast = () => (m) => globalThis.__r7.toasts.push(m);\n',
  )
  .replace(/^import \{ HerdrInstallDialog \} from '\.\.\/components\/HerdrInstallDialog'\r?\n/m, 'const HerdrInstallDialog = () => null;\n')
  .replace(/^import \{ ListboxSelect[^}]*\} from '\.\.\/components\/ListboxSelect'\r?\n/m, 'const ListboxSelect = (p) => React.createElement("div", { "data-listbox": true, ...p });\n')
  .replace(/^import \{ LlmProviderIcon \} from '\.\.\/components\/LlmProviderIcon'\r?\n/m, 'const LlmProviderIcon = () => null;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/lib\/llmProviders'\r?\n/m, 'const inferModelProvider = () => null, resolveModelProvider = () => null;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/storage'\r?\n/m, 'const local = globalThis.__r7Local;\n')
  .replace(/^import \{ AgentGlyph \} from '\.\/agentIcons'\r?\n/m, 'const AgentGlyph = () => null;\n')
  .replace(/^import \{ paneName \} from '\.\/agents'\r?\n/m, 'const paneName = () => "";\n')
  .replace(/^import \{[^}]+\} from '\.\/muxIcons'\r?\n/m, 'const MuxBadge = () => null, SessionOptionRow = () => null;\n')
  .replace(/^import \{ sessionOptionLabel \} from '\.\/sessionName'\r?\n/m, 'const sessionOptionLabel = (s) => [s.host_name, s.display_name || s.mux_session, s.persistence].filter(Boolean).join(" · ");\n')
  .replace(/^import \{[^}]+\} from '\.\/openPickerLogic'\r?\n/m, 'const { hostMuxAvailability, resolveHostNewMuxOptions } = globalThis.__r7OpenPickerLogic;\n')
  .replace(/^import \{[^}]+\} from '\.\/sessionRenamePolicy'\r?\n/m, 'const isDuplicateMuxName = () => false, newSessionNameErrorKey = () => "", tmuxNormalizedPreview = () => null;\n')
  .replace(/^import \{ RemoteDirPickerDialog \} from '\.\/RemoteDirPickerDialog'\r?\n/m, 'const RemoteDirPickerDialog = () => null;\n')
  .replace(/^import \{ WorktreePickerDialog \} from '\.\/WorktreePickerDialog'\r?\n/m, 'const WorktreePickerDialog = () => null;\n')
  .replace(/^import \{[^}]+\} from '\.\/worktreeCache'\r?\n/m, 'const fetchHostWorktrees = async () => null, recordCreatedWorktree = () => {};\n')
  .replace(/^import \{[^}]+\} from '\.\/worktreeLogic'\r?\n/m, 'const computeScopeDirs = (dir) => [dir];\n')
  .replace(
    /^import \{[\s\S]*?\} from '\.\/newAgentPolicy'\r?\n/m,
    'const { AGENT_INSTALL_GUIDES, agentModelFlightKey, AgentModelFlightTracker, agentSupportsStartupModel, classifyNewAgentSessions, collectRunningAgentSessions, collectRunningOpenCodeDirs, computeHostDefaultDir, computeHostDirs, isBadFolderFormatError, isReadyHerdrMeta, isUncertainNewAgentError, isValidAgentDir, isValidStartupModel, matchRunningAgentSession, modelRefreshErrorKey, pickDefaultAgentKind, readLastKindForHost, reconcileUncertainNewAgent, resolveHostAgentKinds, resolveNewAgentDraft, shouldAutoFetchAgentModels, shouldPreserveNewAgentKey, STARTABLE_AGENT_KINDS, writeLastKindForHost, writeRecentDirForHost } = globalThis.__r7NewAgentPolicy;\n',
  )
  .replace(/^import \{ pickInstallHerdrTarget \} from '\.\/accessHint'\r?\n/m, 'const { pickInstallHerdrTarget } = globalThis.__r7AccessHint;\n')
  .replace(/^import \{ normalizeSendText \} from '\.\/sendText'\r?\n/m, 'const normalizeSendText = (s) => s;\n')
  .replace(/^import \{ resolveInitialAgentSession \} from '\.\.\/paletteLogic'\r?\n/m, 'const { resolveInitialAgentSession } = globalThis.__r7PaletteLogic;\n')
  .replace(
    /^import \{[^}]+\} from '\.\/quickNewPolicy'\r?\n/m,
    'const { formatQuickNewModel, formatShortQuickDir, mergePreflightAgents, recordQuickNewTarget } = globalThis.__r7QuickPolicy;\n',
  )
  .replace(/^import type \{[^}]+\} from '\.\/QuickNewOverlay'\r?\n/m, '')

const newAgentMod = await import(transpileDataUrl(patchedNewAgent, true))

// Minimal React hook runner
function sameDeps(a, b) {
  if (!a || !b || a.length !== b.length) return false
  for (let i = 0; i < a.length; i++) if (!Object.is(a[i], b[i])) return false
  return true
}
function findAll(node, pred, out = []) {
  if (!node || typeof node !== 'object') return out
  if (Array.isArray(node)) {
    for (const c of node) findAll(c, pred, out)
    return out
  }
  if (pred(node)) out.push(node)
  if (node.props && 'children' in node.props) findAll(node.props.children, pred, out)
  return out
}
function findEl(node, pred) {
  return findAll(node, pred)[0] ?? null
}
function textOf(node) {
  if (node == null || typeof node === 'boolean') return ''
  if (typeof node === 'string' || typeof node === 'number') return String(node)
  if (Array.isArray(node)) return node.map(textOf).join('')
  if (typeof node === 'object' && node.props && 'children' in node.props) return textOf(node.props.children)
  return ''
}
const flush = async (n = 8) => {
  for (let i = 0; i < n; i++) await Promise.resolve()
}
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

function mount(Component, initialProps) {
  const slots = []
  let cursor = 0
  let props = initialProps
  let pendingEffects = []
  let tree = null
  let unmounted = false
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
  env.api = async () => {
    throw new Error('api stub not configured')
  }
  env.createMuxSession = async () => {
    throw new Error('createMuxSession stub not configured')
  }
  quickNewMod.setQuickNewContext(null)
  quickNewMod.takeFullNewAgentDialogRequest()
}

const nowSec = Math.floor(Date.now() / 1000)
let failures = 0
async function test(name, fn) {
  resetEnv()
  try {
    await fn()
    console.log(`PASS: ${name}`)
  } catch (err) {
    failures++
    console.error(`FAIL: ${name}: ${err?.stack || err}`)
  }
}

// ============================================================================
// 1. P2-1: Auto-created tmux retry AFTER session list refresh keeps in_session=true and same key
// ============================================================================
await test('P2-1: QuickNewOverlay retry after session list refresh preserves targetSess, in_session=true, and idempotency key (Codex & Terminal)', async () => {
  for (const itemId of ['codex', 'terminal']) {
    resetEnv()
    const host = {
      id: 1,
      name: 'box-tmux',
      capabilities: { herdr: 'missing', tmux: 'installed', agents: { codex: 'installed', claude: 'installed' }, checked_at: nowSec },
    }
    const made1 = {
      id: 'made1',
      host_id: 1,
      host_name: 'box-tmux',
      state: 'running',
      persistence: 'tmux',
      mux_session: 'main',
    }
    let createdCount = 0
    const agentCalls = []
    env.createMuxSession = async () => {
      createdCount++
      return made1
    }
    env.api = async (method, url, body) => {
      if (method === 'GET' && url === '/api/hosts') return [host]
      if (method === 'GET' && url.includes('/agent-launch-info')) {
        return { preflight: { dir_ok: true, backend_ok: true, agents: { codex: 'installed', claude: 'installed' } }, models: {} }
      }
      if (method === 'POST' && url.endsWith('/agents')) {
        agentCalls.push({ url, body })
        throw new StubApiError(502, 'unknown', 'connection lost')
      }
      if (method === 'POST' && url.endsWith('/agents/check')) {
        return { status: 'not_found' }
      }
      throw new Error(`unexpected api ${method} ${url}`)
    }
    // Speed up reconcile delay
    const origReconcile = globalThis.__r7NewAgentPolicy.reconcileUncertainNewAgent
    globalThis.__r7NewAgentPolicy = {
      ...globalThis.__r7NewAgentPolicy,
      reconcileUncertainNewAgent: (o) => origReconcile({ ...o, delayMs: 1 }),
    }

    const ov = mount(quickNewMod.QuickNewOverlay, { onClose: () => {} })
    await flush()
    ov.render()

    // First launch: no running mux -> auto-creates made1 -> POST /agents with in_session: true -> 502 uncertain
    const btn1 = findEl(ov.getTree(), (n) => n.type === 'button' && n.props?.id === `qn-opt-${itemId}`)
    assert.ok(btn1, `${itemId} button present`)
    await btn1.props.onClick()
    await sleep(30)
    await flush()
    ov.render()
    assert.equal(createdCount, 1, `${itemId}: first attempt creates made1`)
    assert.equal(agentCalls.length, 1, `${itemId}: first attempt posts /agents`)
    assert.equal(agentCalls[0].url, '/api/sessions/made1/agents')
    assert.equal(agentCalls[0].body.in_session, true, `${itemId}: first attempt sends in_session: true`)

    // NOW session list refreshes and made1 appears as activeSession!
    env.runningSessions = [made1]
    ov.render()
    await flush()
    ov.render()

    // Retry clicking the SAME item after session list refresh
    const btn2 = findEl(ov.getTree(), (n) => n.type === 'button' && n.props?.id === `qn-opt-${itemId}`)
    await btn2.props.onClick()
    await sleep(30)
    await flush()
    ov.render()

    assert.equal(createdCount, 1, `${itemId}: retry must NOT create a second mux session`)
    assert.equal(agentCalls.length, 2, `${itemId}: retry posts /agents a second time`)
    assert.equal(agentCalls[1].url, '/api/sessions/made1/agents', `${itemId}: retry targets made1`)
    assert.equal(agentCalls[1].body.in_session, true, `${itemId}: retry after session refresh MUST still send in_session: true`)
    assert.equal(agentCalls[1].body.key, agentCalls[0].body.key, `${itemId}: retry after session refresh MUST reuse exact idempotency key`)
    ov.unmount()
  }
})

// ============================================================================
// 2. P2-3 (regression): No running mux -> More options preserves handed-off Codex
// ============================================================================
await test('P2-3: More options from Quick-New with no running mux preserves handed-off Codex over default Claude', async () => {
  const host = {
    id: 1,
    name: 'box-no-mux',
    capabilities: {
      herdr: 'missing',
      tmux: 'installed',
      agents: { claude: 'installed', codex: 'installed' },
      checked_at: nowSec,
    },
  }
  const madeTmux = {
    id: 'made-tmux-1',
    host_id: 1,
    host_name: 'box-no-mux',
    state: 'running',
    persistence: 'tmux',
    mux_session: 'main',
  }
  let resolveHosts
  const hostsPromise = new Promise((r) => {
    resolveHosts = r
  })
  const agentCalls = []
  env.createMuxSession = async () => madeTmux
  env.api = async (method, url, body) => {
    if (method === 'GET' && url === '/api/hosts') return hostsPromise
    if (method === 'GET' && url.includes('/agent-launch-info')) {
      return { preflight: { dir_ok: true, backend_ok: true, agents: { claude: 'installed', codex: 'installed' } }, models: {} }
    }
    if (method === 'POST' && url.endsWith('/agents')) {
      agentCalls.push({ url, body })
      return { tmux: 'main', tmux_session_id: '$1', in_session: true, pane: '%2' }
    }
    throw new Error(`unexpected api ${method} ${url}`)
  }

  const dlg = mount(newAgentMod.NewAgentDialog, {
    sessions: [],
    initialHostId: 1,
    initialHostName: 'box-no-mux',
    initialDir: '/work/repo',
    initialKind: 'codex',
    onDone: () => {},
    onOpen: () => {},
    onClose: () => {},
  })
  // First render ran while /api/hosts was still pending (activeHostId === 0)
  await flush()
  dlg.render()

  // Now /api/hosts resolves
  resolveHosts([host])
  await flush()
  dlg.render()

  // Submit form -> MUST submit kind: 'codex', NOT 'claude'!
  const form = findEl(dlg.getTree(), (n) => n.type === 'form')
  assert.ok(form, 'form rendered')
  await form.props.onSubmit({ preventDefault: () => {} })
  await flush()
  assert.equal(agentCalls.length, 1, 'submitted once')
  assert.equal(agentCalls[0].body.kind, 'codex', `expected handed-off codex, got ${agentCalls[0].body.kind}`)
  dlg.unmount()
})

// ============================================================================
// 3. P3 (recheck window): Recheck confirms claude missing & codex installed ->
//    BEFORE forced preflight returns, Submit MUST stay disabled (cannot submit claude)
// ============================================================================
await test('P3 (recheck window): Submit stays disabled for missing handed-off Claude after Recheck before refreshed preflight returns', async () => {
  const hostInitial = {
    id: 1,
    name: 'box-recheck',
    capabilities: {
      herdr: 'installed',
      tmux: 'installed',
      agents: { claude: 'missing', codex: 'missing', devin: 'missing', opencode: 'missing', agy: 'missing' },
      checked_at: nowSec - 60,
    },
  }
  const hostAfterProbe = {
    id: 1,
    name: 'box-recheck',
    capabilities: {
      herdr: 'installed',
      tmux: 'installed',
      agents: { claude: 'missing', codex: 'installed', devin: 'missing', opencode: 'missing', agy: 'missing' },
      checked_at: nowSec + 10,
    },
  }
  const sess = {
    id: 's-recheck',
    host_id: 1,
    host_name: 'box-recheck',
    state: 'running',
    persistence: 'herdr',
    meta: { t: 'herdr', workspaces: [] },
  }
  let resolveRefreshPreflight
  const agentCalls = []
  env.api = async (method, url, body) => {
    if (method === 'GET' && url === '/api/hosts') return [hostInitial]
    if (method === 'POST' && url === '/api/hosts/1/probe') return { ok: true, host: hostAfterProbe }
    if (method === 'GET' && url.includes('/agent-launch-info')) {
      if (url.includes('refresh=1')) {
        return new Promise((r) => {
          resolveRefreshPreflight = r
        })
      }
      return {
        preflight: {
          dir_ok: true,
          backend_ok: true,
          agents: { claude: 'missing', codex: 'missing', devin: 'missing', opencode: 'missing', agy: 'missing' },
          checked_at: nowSec - 30,
        },
        models: {},
      }
    }
    if (method === 'GET' && url.includes('/agent-models')) {
      return { models: [], source: 'none', can_refresh: false }
    }
    if (method === 'POST' && url.endsWith('/agents')) {
      agentCalls.push({ url, body })
      return { pane: 'p9', workspace: 'w1' }
    }
    throw new Error(`unexpected api ${method} ${url}`)
  }

  const dlg = mount(newAgentMod.NewAgentDialog, {
    sessions: [sess],
    currentSessionId: 's-recheck',
    initialHostId: 1,
    initialSessionId: 's-recheck',
    initialDir: '/work',
    initialKind: 'claude',
    onDone: () => {},
    onOpen: () => {},
    onClose: () => {},
  })
  await sleep(220)
  await flush()
  dlg.render()

  // Click Recheck button -> probe returns only codex installed; refresh=1 preflight stays pending
  const recheckBtn = findEl(dlg.getTree(), (n) => n.type === 'button' && textOf(n).includes('newAgent.recheck'))
  assert.ok(recheckBtn, 'recheck button rendered when all CLIs missing')
  await recheckBtn.props.onClick()
  await flush()
  dlg.render()

  // BEFORE refresh=1 preflight resolves: Submit MUST be disabled AND submitting MUST NOT post kind: "claude"!
  const submitBtn = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.type === 'submit')
  assert.ok(submitBtn, 'submit button present')
  assert.equal(submitBtn.props.disabled, true, 'Submit button MUST be disabled when selected kind (claude) is confirmed missing by fresh probe')

  const form = findEl(dlg.getTree(), (n) => n.type === 'form')
  await form.props.onSubmit({ preventDefault: () => {} })
  await flush()
  assert.equal(agentCalls.length, 0, `must NOT submit missing claude during recheck window (got ${JSON.stringify(agentCalls)})`)

  // Once user explicitly clicks the visible Codex chip, Submit becomes enabled and launches codex!
  const codexRadio = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.role === 'radio' && textOf(n).includes('newAgent.kind.codex'))
  assert.ok(codexRadio, 'Codex radio chip visible after probe')
  codexRadio.props.onClick()
  dlg.render()
  const submitBtn2 = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.type === 'submit')
  assert.equal(submitBtn2.props.disabled, false, 'Submit enabled after user selects installed Codex')
  const form2 = findEl(dlg.getTree(), (n) => n.type === 'form')
  await form2.props.onSubmit({ preventDefault: () => {} })
  await flush()
  assert.equal(agentCalls.length, 1)
  assert.equal(agentCalls[0].body.kind, 'codex')
  resolveRefreshPreflight?.({
    preflight: { dir_ok: true, backend_ok: true, agents: { claude: 'missing', codex: 'installed' }, checked_at: nowSec + 11 },
    models: {},
  })
  dlg.unmount()
})

// ============================================================================
// 4. P3 (late mux creation after logout): createMuxSession must NOT call rememberChoice
// ============================================================================
await test('P3 (late mux creation): createMuxSession does not write corral.lastOpen.<hostId> when authGen changes mid-flight', async () => {
  let resolvePost
  env.api = async (method, url) => {
    if (method === 'POST' && url === '/api/sessions') {
      return new Promise((r) => {
        resolvePost = r
      })
    }
    throw new Error(`unexpected api ${method} ${url}`)
  }

  // Case 1: Logout happens while createMuxSession is in flight
  const p1 = connectMod.createMuxSession({ hostId: 1, kind: 'tmux_new', name: 'dev' })
  await flush()
  // Simulate auth expiry / sign-out: bump authGen and wipe local storage
  env.authGeneration++
  env.storage.clear()
  resolvePost({ id: 'sess-late', host_id: 1, host_name: 'box', persistence: 'tmux', mux_session: 'dev', state: 'running' })
  await p1
  assert.equal(
    env.storage.get('corral.lastOpen.1'),
    undefined,
    `createMuxSession wrote corral.lastOpen.1 after logout: ${env.storage.get('corral.lastOpen.1')}`,
  )

  // Case 2: Normal launch without auth change DOES remember choice
  env.storage.clear()
  const p2 = connectMod.createMuxSession({ hostId: 2, kind: 'tmux_new', name: 'work' })
  await flush()
  resolvePost({ id: 'sess-ok', host_id: 2, host_name: 'box2', persistence: 'tmux', mux_session: 'work', state: 'running' })
  await p2
  assert.ok(env.storage.get('corral.lastOpen.2'), 'normal createMuxSession still writes corral.lastOpen.2')
})

// ============================================================================
// 5. P3-4: Backend bad_folder in Quick-New carries over to More options and blocks submit
// ============================================================================
await test('P3-4: Backend bad_folder in Quick-New carries over to More options and blocks submit (with & without running mux)', async () => {
  for (const withRunningMux of [true, false]) {
    resetEnv()
    const host = {
      id: 1,
      name: 'box-dir',
      capabilities: { herdr: 'missing', tmux: 'installed', agents: { claude: 'installed', codex: 'installed' }, checked_at: nowSec },
    }
    const existingSess = {
      id: 'sess-dir',
      host_id: 1,
      host_name: 'box-dir',
      state: 'running',
      persistence: 'tmux',
      mux_session: 'main',
    }
    env.runningSessions = withRunningMux ? [existingSess] : []
    quickNewMod.setQuickNewContext({ hostId: 1, hostName: 'box-dir', dir: '/gone/dir', sessionId: withRunningMux ? 'sess-dir' : undefined })

    let muxCreated = 0
    let agentPosts = 0
    env.createMuxSession = async () => {
      muxCreated++
      return existingSess
    }
    env.api = async (method, url) => {
      if (method === 'GET' && url === '/api/hosts') return [host]
      if (method === 'GET' && url.includes('/agent-launch-info')) {
        // Simulate stale 60s cached preflight returning dir_ok: true unless refresh=1 is requested!
        if (url.includes('refresh=1')) {
          return { preflight: { dir_ok: false, dir_error: 'not_found', backend_ok: true, agents: { claude: 'installed' } }, models: {} }
        }
        return { preflight: { dir_ok: true, backend_ok: true, agents: { claude: 'installed' } }, models: {} }
      }
      if (method === 'POST' && url.endsWith('/agents')) {
        agentPosts++
        throw new StubApiError(400, 'bad_folder', 'folder does not exist', { reason: 'not_found' })
      }
      throw new Error(`unexpected api ${method} ${url}`)
    }

    const ov = mount(quickNewMod.QuickNewOverlay, { onClose: () => {} })
    await flush()
    ov.render()

    // Click Claude in Quick-New -> backend returns 400 bad_folder (not_found)
    const claudeBtn = findEl(ov.getTree(), (n) => n.type === 'button' && n.props?.id === 'qn-opt-claude')
    await claudeBtn.props.onClick()
    await flush()
    ov.render()
    assert.equal(agentPosts, 1, `withRunningMux=${withRunningMux}: initial launch hit backend bad_folder`)

    // Click More options…
    const moreBtn = findEl(ov.getTree(), (n) => n.type === 'button' && textOf(n).includes('quickNew.moreOptions'))
    assert.ok(moreBtn, 'More options button present')
    moreBtn.props.onClick()
    ov.unmount()

    const handoff = quickNewMod.takeFullNewAgentDialogRequest()
    assert.ok(handoff, 'handoff opts dispatched')

    // Mount NewAgentDialog with the exact handoff props AgentsChat passes
    const prevMuxCreated = muxCreated
    const prevAgentPosts = agentPosts
    const dlg = mount(newAgentMod.NewAgentDialog, {
      sessions: withRunningMux ? [existingSess] : [],
      currentSessionId: withRunningMux ? 'sess-dir' : undefined,
      initialHostId: handoff.hostId,
      initialHostName: handoff.hostName,
      initialSessionId: handoff.sessionId,
      initialDir: handoff.dir,
      initialKind: handoff.kind,
      lockHost: handoff.lockHost,
      initialLaunchInfo: handoff.launchInfo,
      initialDirError: handoff.dirError,
      onDone: () => {},
      onOpen: () => {},
      onClose: () => {},
    })
    await flush()
    dlg.render()

    // Immediately (before any debounce) Submit MUST be disabled and submitting MUST do nothing!
    const submitBtn = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.type === 'submit')
    assert.ok(submitBtn, `withRunningMux=${withRunningMux}: submit button rendered`)
    assert.equal(
      submitBtn.props.disabled,
      true,
      `withRunningMux=${withRunningMux}: Submit MUST be disabled after backend bad_folder handoff`,
    )

    const form = findEl(dlg.getTree(), (n) => n.type === 'form')
    await form.props.onSubmit({ preventDefault: () => {} })
    await flush()
    assert.equal(muxCreated, prevMuxCreated, `withRunningMux=${withRunningMux}: must NOT create another mux session`)
    assert.equal(agentPosts, prevAgentPosts, `withRunningMux=${withRunningMux}: must NOT re-post /agents for known bad_folder`)

    // Even after 220ms debounce, Submit must STILL stay disabled (cached preflight must not clear bad_folder)
    await sleep(220)
    await flush()
    dlg.render()
    const submitBtnAfter = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.type === 'submit')
    assert.equal(submitBtnAfter.props.disabled, true, `withRunningMux=${withRunningMux}: Submit stays disabled after debounce`)

    // Once user changes the directory to a valid folder, Submit re-enables!
    const dirInput = findEl(dlg.getTree(), (n) => n.type === 'input' && n.props?.value === '/gone/dir')
    assert.ok(dirInput, 'dir input present')
    dirInput.props.onChange({ target: { value: '/valid/dir' } })
    dlg.render()
    const submitBtnEdited = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.type === 'submit')
    assert.equal(submitBtnEdited.props.disabled, false, `withRunningMux=${withRunningMux}: Submit re-enables once user changes dir`)
    dlg.unmount()
  }
})

if (failures > 0) {
  console.error(`\n${failures} review7 checks failed`)
  process.exit(1)
}
console.log('\nall 5 review7 behavioral checks passed')
